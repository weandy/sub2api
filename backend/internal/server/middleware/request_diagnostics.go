package middleware

import (
	"net/http"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// RequestDiagnostics runs before any body reader. The outer RequestLogger
// assigns the correlation ID itself, independently of all client headers.
func RequestDiagnostics(shape bool, largeRate float64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodPost {
			c.Next()
			return
		}
		switch c.FullPath() {
		case "/v1/responses", "/responses", "/backend-api/codex/responses":
		default:
			c.Next()
			return
		}
		encoding := httputil.RequestContentEncodingCategory(c.GetHeader("Content-Encoding"))
		ctx, diag := requestdiag.Begin(c.Request.Context(), encoding, shape, largeRate)
		diag.DeclareLength(c.Request.ContentLength)
		c.Request = c.Request.WithContext(ctx)
		original := c.Writer
		c.Writer = &diagnosticWriter{ResponseWriter: original, diag: diag}
		defer func() { c.Writer = original }()
		c.Next()
		report, keep := diag.Finish(original.Status(), ctx.Err() != nil)
		// Retain one timing per successful upload independently of slow-event
		// sampling. A zero millisecond read has no measurable speed.
		id, _ := ctx.Value(ctxkey.RequestID).(string)
		if !keep {
			p := report.Progress
			ms, timed := report.Durations["body_read"]
			if original.Status() == http.StatusOK && timed && p != nil && p.Complete && p.ReceivedBytes > 0 {
				fields := []zap.Field{
					zap.Bool(logger.OpsSystemLogSkipField, true),
					zap.String("join_id", id),
					zap.Int("status", http.StatusOK),
					zap.Int64("upload_ms", ms),
				}
				if ms > 0 {
					fields = append(fields, zap.Int64("upload_kBps", p.ReceivedBytes/ms))
				}
				logger.L().Info("gateway.responses_upload", fields...)
			}
			return
		}
		// The scoped logger also has client-provided fields. Use the base logger.
		finalAccount, _ := c.Request.Context().Value(ctxkey.AccountID).(int64)
		logger.L().Info("gateway.responses_diagnostics",
			zap.Bool("single_send_account_verified", report.SingleSendMatches(finalAccount)),
			zap.Bool(logger.OpsSystemLogSkipField, true),
			zap.String("join_id", id),
			zap.Int("status", original.Status()),
			zap.Int("http_major", c.Request.ProtoMajor),
			zap.Any("diagnostics", report))
	}
}

type diagnosticWriter struct {
	gin.ResponseWriter
	diag           *requestdiag.Trace
	wrote, flushed sync.Once
}

func (w *diagnosticWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *diagnosticWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.record(n)
	return n, err
}

func (w *diagnosticWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	w.record(n)
	return n, err
}

func (w *diagnosticWriter) record(n int) {
	if n > 0 {
		w.wrote.Do(func() { w.diag.Mark("first_write") })
	}
}

func (w *diagnosticWriter) Flush() {
	w.ResponseWriter.Flush()
	w.flushed.Do(func() { w.diag.Mark("first_flush") })
}
