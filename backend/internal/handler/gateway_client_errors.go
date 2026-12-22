package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/googleapi"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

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
	return status >= 400 && (status >= 500 || w.ctx.GetInt64(opsAccountIDKey) > 0 || hasOpsUpstreamErrorContext(w.ctx) || w.google())
}

func (w *gatewayClientWriter) google() bool {
	return strings.Contains(w.ctx.Request.URL.Path, "/v1beta/")
}

func (w *gatewayClientWriter) resetErrorHeaders() {
	if w.Written() {
		return
	}
	headers := w.Header()
	clear(headers)
	for name, values := range w.initial {
		headers[name] = values
	}
	headers.Set("Content-Type", "application/json; charset=utf-8")
	headers.Set("Cache-Control", "no-store")
	if w.Status() == http.StatusConflict && w.ctx.GetBool("conversation_conflict") {
		headers.Set("X-Should-Retry", "false")
	}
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
	public := service.PublicGatewayError(w.ctx, status, payload)
	envelope := gin.H{"error": public}
	switch {
	case w.google():
		envelope["error"] = gin.H{"code": status, "status": googleapi.HTTPStatusToGoogleStatus(status), "message": public.Message}
	case event == "response.failed":
		envelope = gin.H{"type": event, "response": gin.H{"object": "response", "status": "failed", "error": public}}
	case event == "error" || strings.Contains(w.ctx.Request.URL.Path, "/messages"):
		envelope["type"] = "error"
	}
	encoded, _ := json.Marshal(envelope)
	return encoded
}

func (w *gatewayClientWriter) WriteString(value string) (int, error) {
	return w.Write([]byte(value))
}

func (w *gatewayClientWriter) Write(data []byte) (int, error) {
	if w.finished || len(data) == 0 {
		return len(data), nil
	}
	if w.upstreamFailure() {
		w.resetErrorHeaders()
		w.finished = true
		_, err := w.ResponseWriter.Write(w.errorBody(data, w.Status(), ""))
		return len(data), err
	}
	if strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		return w.writeStream(data)
	}
	if w.Status() < 400 && bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) && service.GatewayResponseIsError(data) {
		if !w.Written() {
			w.WriteHeader(http.StatusBadGateway)
			w.resetErrorHeaders()
		}
		w.finished = true
		_, err := w.ResponseWriter.Write(w.errorBody(data, http.StatusBadGateway, ""))
		return len(data), err
	}
	return w.ResponseWriter.Write(data)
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
