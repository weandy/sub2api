package middleware

import (
	"io"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const uploadTimingKey = "sub2api.upload_timing"

type uploadTiming struct {
	bytes    int64
	ms       int64
	complete bool
}

// Observe the original HTTP entity only. The body limit and preread/decode
// handlers run inside this middleware and may replace c.Request.Body.
type uploadReader struct {
	io.ReadCloser
	declared int64
	start    time.Time
	timing   uploadTiming
}

func (r *uploadReader) Read(p []byte) (int, error) {
	if r.start.IsZero() {
		r.start = time.Now()
	}
	n, err := r.ReadCloser.Read(p)
	if !r.timing.complete {
		r.timing.bytes += int64(n)
		r.timing.ms = time.Since(r.start).Milliseconds()
		r.timing.complete = err == io.EOF && (r.declared < 0 || r.declared == r.timing.bytes)
	}
	return n, err
}

func measureInferenceUpload(c *gin.Context) {
	switch c.FullPath() {
	case "/chat/completions", "/v1/chat/completions", "/embeddings", "/v1/embeddings",
		"/v1/messages", "/messages/count_tokens", "/v1/messages/count_tokens",
		"/antigravity/v1/messages", "/antigravity/v1/messages/count_tokens",
		"/v1beta/models/*modelAction", "/antigravity/v1beta/models/*modelAction",
		"/v1beta/interactions", "/v1beta/cachedContents",
		"/responses/*subpath", "/v1/responses/*subpath", "/backend-api/codex/responses/*subpath":
	default:
		c.Next()
		return
	}
	r := &uploadReader{ReadCloser: c.Request.Body, declared: c.Request.ContentLength}
	c.Request.Body = r
	c.Next()
	if !r.start.IsZero() {
		c.Set(uploadTimingKey, r.timing)
	}
}

func (u uploadTiming) fields() []zap.Field {
	fields := []zap.Field{
		zap.Int64("upload_bytes", u.bytes),
		zap.Int64("upload_ms", u.ms),
		zap.Bool("upload_complete", u.complete),
	}
	if u.complete && u.bytes > 0 && u.ms > 0 {
		fields = append(fields, zap.Int64("upload_Bps", u.bytes*1000/u.ms))
	}
	return fields
}
