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
	partialData  []byte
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
		if !writer.finished && (len(writer.partialData) > 0 || writer.failureEvent != "") {
			_, _ = writer.writeLine([]byte("\n"))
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
	} else {
		w.prepareStreamHeaders()
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *gatewayClientWriter) Flush() {
	if w.upstreamFailure() {
		w.resetErrorHeaders()
	} else {
		w.prepareStreamHeaders()
	}
	w.ResponseWriter.Flush()
}

func (w *gatewayClientWriter) errorBody(payload []byte, status int, event string) []byte {
	sequence := gjson.GetBytes(payload, "sequence_number").Int()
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
		responseID := synthesizeResponseID(w.ctx)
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
	if w.isEventStream() {
		w.prepareStreamHeaders()
		return w.writeStream(data)
	}
	if w.Status() < 400 && bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) && service.GatewayResponseIsError(data) {
		if status := gjson.GetBytes(data, "status"); status.Type == gjson.String {
			if gjson.GetBytes(data, "object").Str == "response" {
				w.resetErrorHeaders()
				w.finished = true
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

// A failed Responses object can contain private fields alongside error,
// including the mapped model, metadata, partial output and provider IDs.
func (w *gatewayClientWriter) failedResponse(data []byte) []byte {
	public := service.PublicGatewayError(w.ctx, http.StatusBadGateway, data)
	service.MarkOpsStreamErrorValue(w.ctx, service.OpsStreamError{
		ErrType: public.Type, Code: public.Code, Message: public.Message,
		IntendedStatus: http.StatusBadGateway, NonStream: true,
	})
	response := gin.H{
		"id": synthesizeResponseID(w.ctx), "object": "response", "created_at": time.Now().Unix(),
		"model": requestModel(w.ctx), "status": "failed", "output": []any{}, "error": public,
	}
	usage := make(map[string]int64)
	for _, key := range []string{"input_tokens", "output_tokens", "total_tokens"} {
		if value := gjson.GetBytes(data, "usage."+key); value.Type == gjson.Number && value.Int() >= 0 {
			usage[key] = value.Int()
		}
	}
	if len(usage) > 0 {
		response["usage"] = usage
	}
	clean, _ := json.Marshal(response)
	return clean
}

func (w *gatewayClientWriter) isEventStream() bool {
	return strings.HasPrefix(strings.ToLower(w.Header().Get("Content-Type")), "text/event-stream")
}

// An SSE stream may commit headers long before a failed terminal arrives.
func (w *gatewayClientWriter) prepareStreamHeaders() {
	if w.Written() || !w.isEventStream() {
		return
	}
	headers := w.Header()
	reasoning := headers.Get("X-Reasoning-Included")
	clear(headers)
	for name, values := range w.initial {
		headers[name] = values
	}
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("X-Accel-Buffering", "no")
	if reasoning == "1" || reasoning == "true" {
		headers.Set("X-Reasoning-Included", reasoning)
	}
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

// Never forward arbitrary upstream SSE fields (including diagnostic comments,
// event names, retry metadata and IDs). Data lines may split a JSON document.
var publicSSEEvent = regexp.MustCompile(`^(?:ping|message_(?:start|delta|stop)|content_block_(?:start|delta|stop)|response\.(?:created|queued|in_progress|completed|incomplete|cancelled|(?:output_item|content_part|reasoning_summary_part)\.(?:added|done)|(?:output_text|refusal|reasoning_text|reasoning_summary_text|function_call_arguments|custom_tool_call_input|audio|audio_transcript|mcp_call_arguments)\.(?:delta|done)|output_text\.annotation\.added|(?:web_search_call|file_search_call|image_generation_call|code_interpreter_call|mcp_call|mcp_list_tools)\.(?:in_progress|searching|generating|partial_image|interpreting|completed|failed)))$`)

func (w *gatewayClientWriter) writeLine(line []byte) (int, error) {
	trimmed := bytes.TrimSpace(line)
	if bytes.HasPrefix(trimmed, []byte(":")) {
		if string(trimmed) == ": keepalive" || string(trimmed) == ": ping" {
			return w.ResponseWriter.Write(line)
		}
		return w.ResponseWriter.Write([]byte(":\n"))
	}
	if bytes.HasPrefix(trimmed, []byte("event:")) {
		event := strings.TrimSpace(string(trimmed[len("event:"):]))
		if event == "error" || event == "response.failed" {
			w.failureEvent = event
		} else if publicSSEEvent.MatchString(event) && w.failureEvent == "" {
			return w.ResponseWriter.Write([]byte("event: " + event + "\n"))
		}
		return len(line), nil
	}
	var payload []byte
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		payload = bytes.TrimSpace(trimmed[len("data:"):])
		if w.failureEvent == "" && len(w.partialData) == 0 && (bytes.Equal(payload, []byte("[DONE]")) || (bytes.HasPrefix(payload, []byte("{")) && json.Valid(payload))) {
			if !service.GatewayResponseIsError(payload) {
				return w.ResponseWriter.Write(line)
			}
		} else if w.failureEvent == "" {
			if len(w.partialData)+len(payload)+1 > 16<<20 {
				w.finished = true
				return 0, http.ErrContentLength
			}
			w.partialData = append(w.partialData, payload...)
			w.partialData = append(w.partialData, '\n')
			return len(line), nil
		}
	} else if len(trimmed) != 0 {
		if !bytes.HasPrefix(trimmed, []byte("{")) || !service.GatewayResponseIsError(trimmed) {
			return len(line), nil
		}
		payload = trimmed
	} else if len(w.partialData) > 0 {
		payload = w.partialData
		w.partialData = nil
		if bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) && json.Valid(payload) && !service.GatewayResponseIsError(payload) {
			var compact bytes.Buffer
			compact.WriteString("data: ")
			_ = json.Compact(&compact, payload)
			compact.WriteString("\n\n")
			return w.ResponseWriter.Write(compact.Bytes())
		}
	} else if w.failureEvent == "" {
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
