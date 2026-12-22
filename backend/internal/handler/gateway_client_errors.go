package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/googleapi"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	gatewayLocalErrorKey     = "gateway_local_error"
	gatewayRewrittenErrorKey = "gateway_rewritten_error"

	maxForwardedRetryAfter = 24 * time.Hour
)

// The token counts let Anthropic clients trim just enough history.
var anthropicPromptTooLong = regexp.MustCompile(`(?i)prompt is too long(?:: [0-9]+ tokens > [0-9]+ maximum)?`)

// Routes that return a task or batch, whose own status is a business result.
var gatewayTaskRoute = regexp.MustCompile(`/(?:videos|images/tasks|images/batches|contents/generations/tasks|custom-voices)(?:/|$)`)

// markGatewayLocalError marks a 4xx the gateway decided itself after an account
// had been selected, so it is not mistaken for an upstream error.
func markGatewayLocalError(c *gin.Context) { c.Set(gatewayLocalErrorKey, true) }

type gatewayClientWriter struct {
	gin.ResponseWriter
	ctx          *gin.Context
	initial      http.Header
	finished     bool
	pending      []byte
	failureEvent string
}

func GatewayClientErrors(next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		original := c.Writer
		writer := &gatewayClientWriter{ResponseWriter: original, ctx: c, initial: original.Header().Clone()}
		c.Writer = writer
		defer func() { c.Writer = original }()
		next(c)
		if !writer.finished && len(writer.pending) > 0 {
			_, _ = writer.writeLine(writer.pending)
		}
	}
}

func (w *gatewayClientWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *gatewayClientWriter) upstreamFailure() bool {
	status := w.Status()
	if status < 400 || status >= 500 {
		return status >= 500
	}
	upstream := hasOpsUpstreamErrorContext(w.ctx)
	if w.ctx.GetBool(gatewayLocalErrorKey) || (!upstream && service.HasOpsClientBusinessLimited(w.ctx)) {
		return false
	}
	return upstream || w.ctx.GetInt64(opsAccountIDKey) > 0
}

func (w *gatewayClientWriter) google() bool {
	return strings.Contains(w.ctx.Request.URL.Path, "/v1beta/")
}

func (w *gatewayClientWriter) resetErrorHeaders() {
	if w.Written() {
		return
	}
	headers := w.Header()
	retryAfter := headers.Get("Retry-After")
	clear(headers)
	for name, values := range w.initial {
		headers[name] = values
	}
	headers.Set("Content-Type", "application/json; charset=utf-8")
	headers.Set("Cache-Control", "no-store")
	switch w.Status() {
	case http.StatusConflict:
		if w.ctx.GetBool(conversationConflictKey) {
			headers.Set("X-Should-Retry", "false")
		}
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		if validRetryAfter(retryAfter) {
			headers.Set("Retry-After", retryAfter)
		}
	}
}

func validRetryAfter(value string) bool {
	if seconds, err := strconv.Atoi(value); err == nil {
		return seconds >= 0 && seconds <= int(maxForwardedRetryAfter/time.Second)
	}
	at, err := http.ParseTime(value)
	return err == nil && time.Until(at) <= maxForwardedRetryAfter
}

func (w *gatewayClientWriter) WriteHeaderNow() {
	if w.upstreamFailure() {
		w.resetErrorHeaders()
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *gatewayClientWriter) Flush() {
	if w.upstreamFailure() {
		w.resetErrorHeaders()
	}
	w.ResponseWriter.Flush()
}

func (w *gatewayClientWriter) errorBody(payload []byte, status int, event string) []byte {
	sequence, responseID := gjson.GetBytes(payload, "sequence_number").Int(), gjson.GetBytes(payload, "response.id").Str
	failure := gjson.GetBytes(payload, "response.error")
	if !failure.IsObject() {
		failure = gjson.GetBytes(payload, "error")
	}
	messages := strings.Contains(w.ctx.Request.URL.Path, "/messages")
	publicStatus, tooLong := status, ""
	if messages {
		tooLong = anthropicPromptTooLong.FindString(failure.Get("message").Str)
	}
	switch code := failure.Get("code").Str; {
	case code == "context_length_exceeded" || code == "context_too_large" || tooLong != "":
		publicStatus, payload = http.StatusBadRequest, openAIContextExceededBody
	case event != "" && w.ctx.GetBool(conversationConflictKey):
		publicStatus = http.StatusConflict
	}
	public := service.PublicGatewayError(w.ctx, publicStatus, payload)
	if messages && public.Code == "context_length_exceeded" {
		if tooLong == "" {
			tooLong = anthropicContextMessage(public.Message)
		}
		public.Message = tooLong
	}
	envelope := gin.H{"error": public}
	switch {
	case w.google():
		envelope["error"] = gin.H{"code": status, "status": googleapi.HTTPStatusToGoogleStatus(status), "message": public.Message}
	case event == "response.failed":
		// Strict clients reject a terminal event without these fields.
		if !strings.HasPrefix(responseID, "resp_") {
			responseID = synthesizeResponseID(w.ctx)
		}
		envelope = gin.H{"type": event, "sequence_number": sequence, "response": gin.H{
			"id": responseID, "object": "response", "created_at": time.Now().Unix(), "model": requestModel(w.ctx),
			"status": "failed", "output": []any{}, "error": public,
		}}
	case event == "error" || messages:
		envelope["type"] = "error"
	}
	encoded, _ := json.Marshal(envelope)
	return encoded
}

func (w *gatewayClientWriter) WriteString(value string) (int, error) {
	return w.Write([]byte(value))
}

func (w *gatewayClientWriter) Write(data []byte) (int, error) {
	size := len(data)
	if w.finished || size == 0 {
		return size, nil
	}
	if w.upstreamFailure() {
		if !w.Written() && w.ctx.GetBool(openAIContextExceededKey) && service.GetOpsCyberPolicy(w.ctx) == nil {
			// An earlier channel refused the request as too long; that is what the
			// client can act on, whatever stopped the last channel.
			w.WriteHeader(http.StatusBadRequest)
			data = openAIContextExceededBody
		}
		body := w.errorBody(data, w.Status(), "")
		if !w.Written() && gjson.GetBytes(body, "error.code").Str == "context_length_exceeded" {
			// Codex compacts the conversation only on HTTP 400 with this code.
			w.WriteHeader(http.StatusBadRequest)
		}
		w.resetErrorHeaders()
		w.finished = true
		_, err := w.ResponseWriter.Write(body)
		return size, err
	}
	if strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		return w.writeStream(data)
	}
	if w.Status() < 400 && bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) && service.GatewayResponseIsError(data) {
		if status := gjson.GetBytes(data, "status"); status.Type == gjson.String {
			if gjson.GetBytes(data, "object").Str == "response" {
				_, err := w.ResponseWriter.Write(w.failedResponse(data))
				return size, err
			}
			if gatewayTaskRoute.MatchString(w.ctx.Request.URL.Path) {
				return w.ResponseWriter.Write(data)
			}
		}
		w.ctx.Set(gatewayRewrittenErrorKey, bytes.Clone(data[:min(size, opsCaptureWriterLimit)]))
		if !w.Written() {
			w.WriteHeader(http.StatusBadGateway)
			w.resetErrorHeaders()
		}
		w.finished = true
		_, err := w.ResponseWriter.Write(w.errorBody(data, http.StatusBadGateway, ""))
		return size, err
	}
	return w.ResponseWriter.Write(data)
}

// failedResponse keeps a failed Responses object as it is, except for the
// upstream error text.
func (w *gatewayClientWriter) failedResponse(data []byte) []byte {
	failure := gjson.GetBytes(data, "error")
	public := gjson.GetBytes(w.errorBody(data, http.StatusBadGateway, ""), "error")
	service.MarkOpsStreamErrorValue(w.ctx, service.OpsStreamError{
		ErrType: public.Get("type").Str, Code: public.Get("code").Str, Message: failure.Get("message").Str,
		IntendedStatus: http.StatusBadGateway, NonStream: true,
	})
	if !failure.IsObject() {
		return data
	}
	clean, err := sjson.SetBytes(data, "error", gin.H{"code": public.Get("code").Str, "message": public.Get("message").Str})
	if err != nil {
		return w.errorBody(data, http.StatusBadGateway, "")
	}
	return clean
}

func (w *gatewayClientWriter) writeStream(data []byte) (int, error) {
	size := len(data)
	for len(data) > 0 && !w.finished {
		end := bytes.IndexByte(data, '\n') + 1
		if end == 0 {
			if len(w.pending)+len(data) > 16<<20 {
				w.finished = true
				return 0, http.ErrContentLength
			}
			w.pending = append(w.pending, data...)
			break
		}
		line := data[:end]
		if len(w.pending) > 0 {
			line = append(w.pending, line...)
			w.pending = nil
		}
		if _, err := w.writeLine(line); err != nil {
			return size - len(data), err
		}
		data = data[end:]
	}
	return size, nil
}

func (w *gatewayClientWriter) writeLine(line []byte) (int, error) {
	trimmed := bytes.TrimSpace(line)
	if bytes.HasPrefix(trimmed, []byte("event:")) {
		event := strings.TrimSpace(string(trimmed[len("event:"):]))
		if event == "error" || event == "response.failed" {
			w.failureEvent = event
			return len(line), nil
		}
	}
	payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
	if w.failureEvent == "" && !service.GatewayResponseIsError(payload) {
		return w.ResponseWriter.Write(line)
	}
	event := w.failureEvent
	if event == "" {
		switch gjson.GetBytes(payload, "type").Str {
		case "response.failed":
			event = "response.failed"
		case "error":
			event = "error"
		}
	}
	var frame bytes.Buffer
	if event != "" {
		frame.WriteString("event: " + event + "\n")
	}
	frame.WriteString("data: ")
	frame.Write(w.errorBody(payload, http.StatusBadGateway, event))
	frame.WriteString("\n\n")
	w.finished = true
	return w.ResponseWriter.Write(frame.Bytes())
}
