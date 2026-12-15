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
	Param   string
	Code    string
	Type    string
	Value   string
	Message string
}

type persistentProbeStreamHeader struct {
	Type     string          `json:"type"`
	Error    json.RawMessage `json:"error"`
	Response json.RawMessage `json:"response"`
}

type persistentProbeResponseObj struct {
	Status            string          `json:"status"`
	Error             json.RawMessage `json:"error"`
	IncompleteDetails json.RawMessage `json:"incomplete_details"`
}

func classifyPersistentProbe(actualModel string, status int, contentType string, body io.Reader) (string, string) {
	verdict, reason, _, _ := classifyPersistentProbeWithDiag(actualModel, status, contentType, body)
	return verdict, reason
}

func classifyPersistentProbeWithDiag(actualModel string, status int, contentType string, body io.Reader) (string, string, string, string) {
	switch status {
	case http.StatusOK:
		limit := &io.LimitedReader{R: body, N: persistentProbeResponseLimit + 1}
		ct := strings.TrimSpace(contentType)
		if ct == "" {
			return classifyPersistentProbe200Auto(actualModel, limit)
		}
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil {
			return persistentInconclusive, "invalid_response", "invalid_content_type", ""
		}
		switch {
		case mediaType == "text/event-stream":
			return classifyPersistentProbeStream(actualModel, bufio.NewReader(limit), limit)
		case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
			return classifyPersistentProbe200JSON(actualModel, limit, limit)
		default:
			return persistentInconclusive, "invalid_response", "unexpected_content_type", mediaType
		}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return classifyPersistentProbeErrorJSON(actualModel, &io.LimitedReader{R: body, N: persistentProbeResponseLimit + 1})
	default:
		return persistentInconclusive, "upstream_http", "http_status", ""
	}
}

func classifyPersistentProbe200Auto(actualModel string, limit *io.LimitedReader) (string, string, string, string) {
	reader := bufio.NewReader(limit)
	for {
		b, err := reader.ReadByte()
		if limit.N == 0 {
			return persistentInconclusive, "response_too_large", "auto_too_large", ""
		}
		if err != nil {
			return persistentInconclusive, "stream_incomplete", "auto_eof", ""
		}
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		_ = reader.UnreadByte()
		if b == '{' {
			return classifyPersistentProbe200JSON(actualModel, reader, limit)
		}
		return classifyPersistentProbeStream(actualModel, reader, limit)
	}
}

func classifyPersistentProbe200JSON(actualModel string, r io.Reader, limit *io.LimitedReader) (string, string, string, string) {
	data, err := io.ReadAll(r)
	if limit.N == 0 {
		return persistentInconclusive, "response_too_large", "json_too_large", ""
	}
	if err != nil {
		return persistentInconclusive, "stream_incomplete", "json_read_error", ""
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil || root == nil {
		return persistentInconclusive, "invalid_response", "json_decode_error", ""
	}
	if apiError := extractPersistentProbeJSONError(data, root); apiError != nil {
		if matchesPersistentDisabledError(actualModel, *apiError) {
			return persistentRejected, "disabled_unsupported", "json_200_rejected", ""
		}
		return persistentInconclusive, "stream_error", "json_200_other_error", ""
	}
	var respObj persistentProbeResponseObj
	if json.Unmarshal(data, &respObj) == nil && respObj.Status == "completed" &&
		persistentProbeEmptyField(respObj.Error) && persistentProbeEmptyField(respObj.IncompleteDetails) {
		return persistentAccepted, "completed", "json_200_completed", ""
	}
	return persistentInconclusive, "invalid_response", "json_200_unrecognized", ""
}

func classifyPersistentProbeErrorJSON(actualModel string, limit *io.LimitedReader) (string, string, string, string) {
	data, err := io.ReadAll(limit)
	if limit.N == 0 {
		return persistentInconclusive, "response_too_large", "error_json_too_large", ""
	}
	if err != nil {
		return persistentInconclusive, "stream_incomplete", "error_json_read_error", ""
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil || root == nil {
		return persistentInconclusive, "invalid_response", "error_json_decode_error", ""
	}
	apiError := extractPersistentProbeJSONError(data, root)
	if apiError == nil {
		return persistentInconclusive, "invalid_response", "error_json_missing_fields", ""
	}
	if matchesPersistentDisabledError(actualModel, *apiError) {
		return persistentRejected, "disabled_unsupported", "http_error_rejected", ""
	}
	return persistentInconclusive, "upstream_http", "http_error_other", ""
}

func extractPersistentProbeJSONError(raw []byte, root map[string]json.RawMessage) *persistentProbeAPIError {
	if errRaw, ok := root["error"]; ok && !persistentProbeEmptyField(errRaw) {
		return decodePersistentProbeError(errRaw)
	}
	if _, hasErr := root["error"]; !hasErr || persistentProbeEmptyField(root["error"]) {
		fields := decodePersistentProbeError(raw)
		if fields != nil && fields.Param != "" && (fields.Type != "" || fields.Code != "" || fields.Message != "") {
			return fields
		}
	}
	return nil
}

func classifyPersistentProbeStream(actualModel string, reader *bufio.Reader, limit *io.LimitedReader) (string, string, string, string) {
	var data strings.Builder
	var event string
	for {
		line, err := reader.ReadString('\n')
		if limit.N == 0 {
			return persistentInconclusive, "response_too_large", "stream_too_large", ""
		}
		if err != nil {
			return persistentInconclusive, "stream_incomplete", "stream_eof", event
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if data.Len() != 0 {
				verdict, reason, stage, ev := classifyPersistentProbeDataPayload(actualModel, event, strings.TrimSuffix(data.String(), "\n"))
				if verdict != "" {
					return verdict, reason, stage, ev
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
			trimmed := strings.TrimSpace(value)
			if event != "" && event != trimmed {
				return persistentInconclusive, "invalid_response", "duplicate_event_header", trimmed
			}
			event = trimmed
		}
	}
}

func classifyPersistentProbeDataPayload(actualModel, event, data string) (string, string, string, string) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return "", "", "", ""
	}
	if trimmed == "[DONE]" {
		return persistentInconclusive, "stream_incomplete", "done_without_completed", ""
	}
	if docs, split := splitOpenAIConcatenatedJSONDocuments([]byte(trimmed)); split {
		for i, doc := range docs {
			frameEvent := event
			if i > 0 {
				frameEvent = ""
			}
			verdict, reason, stage, ev := classifyPersistentProbeFrame(actualModel, frameEvent, string(doc))
			if verdict != "" {
				return verdict, reason, stage, ev
			}
		}
		return "", "", "", ""
	}
	return classifyPersistentProbeFrame(actualModel, event, trimmed)
}

func classifyPersistentProbeFrame(actualModel, event, data string) (string, string, string, string) {
	var rawObj map[string]json.RawMessage
	if json.Unmarshal([]byte(data), &rawObj) != nil || rawObj == nil {
		return persistentInconclusive, "invalid_response", "sse_json_decode_error", event
	}
	var header persistentProbeStreamHeader
	if json.Unmarshal([]byte(data), &header) != nil {
		// 仅提取安全的顶层字段，避免未知非字符串 type 字段导致误报。
		header.Type = decodeJSONScalarString(rawObj["type"])
		header.Error = rawObj["error"]
		header.Response = rawObj["response"]
	}
	eventType := strings.TrimSpace(header.Type)
	if eventType == "" {
		if event == "error" {
			if apiErr := decodePersistentProbeError(header.Error); apiErr != nil {
				eventType = "error"
			} else if flat := decodePersistentProbeError([]byte(data)); flat != nil && (flat.Message != "" || flat.Param != "") {
				eventType = "error"
			}
		}
		if eventType == "" {
			switch event {
			case "error", "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
				return persistentInconclusive, "invalid_response", "sse_missing_type", event
			default:
				return "", "", "", ""
			}
		}
	}
	if event != "" && event != "message" && event != eventType {
		return persistentInconclusive, "invalid_response", "sse_event_mismatch", event + "!=" + eventType
	}
	switch eventType {
	case "response.completed", "response.done":
		var respObj persistentProbeResponseObj
		if len(header.Response) > 0 && json.Unmarshal(header.Response, &respObj) == nil &&
			respObj.Status == "completed" &&
			persistentProbeEmptyField(header.Error) &&
			persistentProbeEmptyField(respObj.Error) &&
			persistentProbeEmptyField(respObj.IncompleteDetails) {
			return persistentAccepted, "completed", "sse_completed", eventType
		}
		return persistentInconclusive, "stream_incomplete", "sse_completed_unverified", eventType
	case "response.incomplete", "response.cancelled", "response.canceled":
		return persistentInconclusive, "stream_incomplete", "sse_terminal_incomplete", eventType
	case "error", "response.failed":
		var apiError *persistentProbeAPIError
		if eventType == "error" {
			apiError = decodePersistentProbeError(header.Error)
			if apiError == nil && persistentProbeEmptyField(header.Error) {
				if flat := decodePersistentProbeError([]byte(data)); flat != nil {
					flat.Type = ""
					apiError = flat
				}
			}
		} else if len(header.Response) > 0 && persistentProbeEmptyField(header.Error) {
			var respObj persistentProbeResponseObj
			if json.Unmarshal(header.Response, &respObj) == nil && (respObj.Status == "" || respObj.Status == "failed") {
				apiError = decodePersistentProbeError(respObj.Error)
			}
		}
		if apiError != nil && matchesPersistentDisabledError(actualModel, *apiError) {
			return persistentRejected, "disabled_unsupported", "sse_rejected", eventType
		}
		return persistentInconclusive, "stream_error", "sse_other_error", eventType
	default:
		return "", "", "", ""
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

func decodeJSONScalarString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return s
	}
	return ""
}

func decodePersistentProbeError(raw json.RawMessage) *persistentProbeAPIError {
	if persistentProbeEmptyField(raw) {
		return nil
	}
	var fieldsMap map[string]json.RawMessage
	if json.Unmarshal(raw, &fieldsMap) != nil || fieldsMap == nil {
		return nil
	}
	return &persistentProbeAPIError{
		Param:   decodeJSONScalarString(fieldsMap["param"]),
		Code:    decodeJSONScalarString(fieldsMap["code"]),
		Type:    decodeJSONScalarString(fieldsMap["type"]),
		Value:   decodeJSONScalarString(fieldsMap["value"]),
		Message: decodeJSONScalarString(fieldsMap["message"]),
	}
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
