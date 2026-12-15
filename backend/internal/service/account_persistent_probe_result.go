package service

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
)

const persistentProbeResponseLimit = 1 << 20

const (
	persistentAccepted     = "accepted"
	persistentRejected     = "rejected"
	persistentInconclusive = "inconclusive"
)

type persistentProbeAPIError struct {
	Param   string `json:"param"`
	Code    string `json:"code"`
	Type    string `json:"type"`
	Value   string `json:"value"`
	Message string `json:"message"`
}

type persistentProbeEnvelope struct {
	persistentProbeAPIError
	Error    json.RawMessage `json:"error"`
	Response *struct {
		Status            string          `json:"status"`
		Error             json.RawMessage `json:"error"`
		IncompleteDetails json.RawMessage `json:"incomplete_details"`
	} `json:"response"`
}

func classifyPersistentProbe(actualModel string, status int, contentType string, body io.Reader) (string, string) {
	switch status {
	case http.StatusOK:
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "text/event-stream" {
			return persistentInconclusive, "invalid_response"
		}
		return classifyPersistentProbeStream(actualModel, &io.LimitedReader{R: body, N: persistentProbeResponseLimit + 1})
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return classifyPersistentProbeJSON(actualModel, &io.LimitedReader{R: body, N: persistentProbeResponseLimit + 1})
	default:
		return persistentInconclusive, "upstream_http"
	}
}

func classifyPersistentProbeJSON(actualModel string, limit *io.LimitedReader) (string, string) {
	data, err := io.ReadAll(limit)
	if limit.N == 0 {
		return persistentInconclusive, "response_too_large"
	}
	if err != nil {
		return persistentInconclusive, "stream_incomplete"
	}
	var envelope *persistentProbeEnvelope
	if json.Unmarshal(data, &envelope) != nil || envelope == nil {
		return persistentInconclusive, "invalid_response"
	}
	apiError := decodePersistentProbeError(envelope.Error)
	if apiError == nil && persistentProbeEmptyField(envelope.Error) && envelope.Param != "" &&
		(envelope.Type != "" || envelope.Code != "") {
		apiError = &envelope.persistentProbeAPIError
	}
	if apiError == nil {
		return persistentInconclusive, "invalid_response"
	}
	if matchesPersistentDisabledError(actualModel, *apiError) {
		return persistentRejected, "disabled_unsupported"
	}
	return persistentInconclusive, "upstream_http"
}

func classifyPersistentProbeStream(actualModel string, limit *io.LimitedReader) (string, string) {
	reader := bufio.NewReader(limit)
	var data strings.Builder
	var event string
	for {
		line, err := reader.ReadString('\n')
		if limit.N == 0 {
			return persistentInconclusive, "response_too_large"
		}
		if err != nil {
			return persistentInconclusive, "stream_incomplete"
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if data.Len() != 0 {
				verdict, reason := classifyPersistentProbeFrame(actualModel, event, strings.TrimSuffix(data.String(), "\n"))
				if verdict != "" {
					return verdict, reason
				}
			}
			data.Reset()
			event = ""
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "data":
			data.WriteString(value)
			data.WriteByte('\n')
		case "event":
			if event != "" && event != value {
				return persistentInconclusive, "invalid_response"
			}
			event = value
		}
	}
}

func classifyPersistentProbeFrame(actualModel, event, data string) (string, string) {
	if strings.TrimSpace(data) == "" {
		return "", ""
	}
	if strings.TrimSpace(data) == "[DONE]" {
		return persistentInconclusive, "stream_incomplete"
	}
	var envelope *persistentProbeEnvelope
	if json.Unmarshal([]byte(data), &envelope) != nil || envelope == nil {
		return persistentInconclusive, "invalid_response"
	}
	eventType := envelope.Type
	if eventType == "" && event == "error" && decodePersistentProbeError(envelope.Error) != nil {
		eventType = "error"
	}
	if eventType == "" || (event != "" && event != "message" && event != eventType) {
		return persistentInconclusive, "invalid_response"
	}
	switch eventType {
	case "response.completed", "response.done":
		if envelope.Response != nil && envelope.Response.Status == "completed" &&
			persistentProbeEmptyField(envelope.Error) && persistentProbeEmptyField(envelope.Response.Error) &&
			persistentProbeEmptyField(envelope.Response.IncompleteDetails) {
			return persistentAccepted, "completed"
		}
		return persistentInconclusive, "stream_incomplete"
	case "response.incomplete", "response.cancelled", "response.canceled":
		return persistentInconclusive, "stream_incomplete"
	case "error", "response.failed":
		var apiError *persistentProbeAPIError
		if eventType == "error" {
			apiError = decodePersistentProbeError(envelope.Error)
			if apiError == nil && persistentProbeEmptyField(envelope.Error) {
				fields := envelope.persistentProbeAPIError
				fields.Type = ""
				apiError = &fields
			}
		} else if envelope.Response != nil && (envelope.Response.Status == "" || envelope.Response.Status == "failed") &&
			persistentProbeEmptyField(envelope.Error) {
			apiError = decodePersistentProbeError(envelope.Response.Error)
		}
		if apiError != nil && matchesPersistentDisabledError(actualModel, *apiError) {
			return persistentRejected, "disabled_unsupported"
		}
		return persistentInconclusive, "stream_error"
	default:
		return "", ""
	}
}

func persistentProbeEmptyField(value json.RawMessage) bool {
	switch string(bytes.TrimSpace(value)) {
	case "", "null", "{}", `""`:
		return true
	default:
		return false
	}
}

func decodePersistentProbeError(raw json.RawMessage) *persistentProbeAPIError {
	var fields *persistentProbeAPIError
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

var persistentProbeQuotes = strings.NewReplacer("‘", "'", "’", "'", "“", "'", "”", "'", "\"", "'", "`", "'")

func normalizePersistentProbeErrorField(raw string) string {
	return strings.Join(strings.Fields(persistentProbeQuotes.Replace(strings.ToLower(raw))), " ")
}

func matchesPersistentDisabledError(actualModel string, fields persistentProbeAPIError) bool {
	param := normalizePersistentProbeErrorField(fields.Param)
	value := normalizePersistentProbeErrorField(fields.Value)
	code := normalizePersistentProbeErrorField(fields.Code)
	errorType := normalizePersistentProbeErrorField(fields.Type)
	switch code {
	case "", "unsupported_value", "invalid_value", "invalid_request_error":
	default:
		return false
	}
	switch errorType {
	case "", "invalid_request_error", "invalid_value", "unsupported_value":
	default:
		return false
	}
	if (param != "" && param != "reasoning.effort") || (value != "" && value != "disabled") {
		return false
	}
	if param == "reasoning.effort" && value == "disabled" && code == "unsupported_value" {
		return true
	}
	message := normalizePersistentProbeErrorField(fields.Message)
	for _, firstClause := range []string{
		"unsupported value: 'disabled' is not supported for 'reasoning.effort'",
		"'reasoning.effort' does not support 'disabled'",
		"invalid value for 'reasoning.effort': 'disabled' is not supported",
	} {
		if persistentProbeMessageMatches(message, firstClause) {
			return true
		}
	}
	if param == "reasoning.effort" && persistentProbeMessageMatches(message, "unsupported value: 'disabled' is not supported with this model") {
		return true
	}
	return actualModel != "" && persistentProbeMessageMatches(message,
		"unsupported value: 'disabled' is not supported with the '"+normalizePersistentProbeErrorField(actualModel)+"' model")
}

func persistentProbeMessageMatches(message, firstClause string) bool {
	return message == firstClause || message == firstClause+"." ||
		strings.HasPrefix(message, firstClause+". supported values are:")
}
