package middleware

import (
	"net/http"
	"net/netip"
	"regexp"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const ingressHeader = "X-Sub2api-Diag-Id"

var ingressPattern = regexp.MustCompile("^[0-9a-f]{32}$")

// Accept only the configured direct peer, never a forwarded IP or client ID.
func takeIngressID(r *http.Request, trusted netip.Addr) string {
	values := r.Header.Values(ingressHeader)
	r.Header.Del(ingressHeader)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !trusted.IsValid() || peer.Addr().Unmap() != trusted.Unmap() || len(values) != 1 || !ingressPattern.MatchString(values[0]) {
		return ""
	}
	return values[0]
}

// RequestDiagnostics runs before any body reader. The outer RequestLogger
// assigns the correlation ID itself, independently of all client headers.
func RequestDiagnostics(shape bool, largeRate float64, peer string) gin.HandlerFunc {
	trusted, _ := netip.ParseAddr(peer)
	return func(c *gin.Context) {
		visitors := c.Request.Header.Values("X-Sub2api-Visitor")
		c.Request.Header.Del("X-Sub2api-Visitor")
		ingress := takeIngressID(c.Request, trusted)
		if ingress != "" {
			c.Set(ingressHeader, ingress)
		}
		if c.Request.Method != http.MethodPost {
			c.Next()
			return
		}
		switch c.FullPath() {
		case "/v1/responses", "/responses", "/backend-api/codex/responses":
		default:
			if ingress != "" && c.Request.Body != nil && c.Request.Body != http.NoBody {
				measureInferenceUpload(c)
			} else {
				c.Next()
			}
			return
		}
		if trusted.IsValid() {
			// A configured ingress owns metadata resolution. Missing or malformed
			// attribution must not re-enable caller-controlled forwarding headers.
			ip.SetUsageVisitor(c, "")
		}
		if ingress != "" && len(visitors) == 1 {
			addr, err := netip.ParseAddr(visitors[0])
			addr = addr.Unmap()
			if err == nil && addr.Zone() == "" && addr.IsGlobalUnicast() && !addr.IsPrivate() {
				ip.SetUsageVisitor(c, addr.String())
			}
		}
		encoding := httputil.RequestContentEncodingCategory(c.GetHeader("Content-Encoding"))
		ctx, diag := requestdiag.Begin(c.Request.Context(), encoding, shape, largeRate)
		diag.DeclareLength(c.Request.ContentLength)
		c.Request = c.Request.WithContext(ctx)
		original := c.Writer
		c.Writer = &diagnosticWriter{ResponseWriter: original, diag: diag}
		defer func() { c.Writer = original }()
		finished := false
		defer func() {
			status := original.Status()
			if !finished && !original.Written() {
				status = http.StatusInternalServerError
			}
			finalAccount, _ := c.Request.Context().Value(ctxkey.AccountID).(int64)
			report, keep := diag.FinishForAccount(status, ctx.Err() != nil, finalAccount)
			if p := report.Progress; ingress != "" && p != nil {
				c.Set(uploadTimingKey, uploadTiming{
					bytes: p.ReceivedBytes, complete: p.Complete,
					ms: report.Durations["body_read"],
				})
			}
			if !finished {
				keep = true
			}
			// Retain one timing per successful upload independently of slow-event
			// sampling. A zero millisecond read has no measurable speed.
			id, _ := ctx.Value(ctxkey.RequestID).(string)
			if !keep {
				p := report.Progress
				ms, timed := report.Durations["body_read"]
				fields := []zap.Field{
					zap.Bool("single_send_account_verified", report.SingleSendMatches(finalAccount)),
					zap.Bool(logger.OpsSystemLogSkipField, true),
					zap.String("join_id", id),
					zap.String("ingress_id", ingress),
					zap.Int("status", status),
					zap.Any("lifecycle", report.Compact()),
				}
				if status == http.StatusOK && timed && p != nil && p.Complete && p.ReceivedBytes > 0 {
					fields = append(fields, zap.Int64("upload_ms", ms))
					if ms > 0 {
						fields = append(fields, zap.Int64("upload_kBps", p.ReceivedBytes/ms))
					}
				}
				logger.L().Info("gateway.responses_upload", fields...)
				return
			}
			// The scoped logger also has client-provided fields. Use the base logger.
			logger.L().Info("gateway.responses_diagnostics",
				zap.Bool("single_send_account_verified", report.SingleSendMatches(finalAccount)),
				zap.Bool(logger.OpsSystemLogSkipField, true),
				zap.String("join_id", id),
				zap.String("ingress_id", ingress),
				zap.Int("status", status),
				zap.Int("http_major", c.Request.ProtoMajor),
				zap.Any("diagnostics", report))
		}()
		c.Next()
		finished = true
	}
}

type diagnosticWriter struct {
	gin.ResponseWriter
	diag           *requestdiag.Trace
	wrote, flushed sync.Once
}

func (w *diagnosticWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *diagnosticWriter) Write(b []byte) (int, error) {
	start := time.Now()
	n, err := w.ResponseWriter.Write(b)
	w.diag.Downstream(start, n == len(b) && (string(b) == ":\n\n" || string(b) == ": keepalive\n\n"), err != nil)
	w.record(n)
	return n, err
}

func (w *diagnosticWriter) WriteString(s string) (int, error) {
	start := time.Now()
	n, err := w.ResponseWriter.WriteString(s)
	w.diag.Downstream(start, n == len(s) && (s == ":\n\n" || s == ": keepalive\n\n"), err != nil)
	w.record(n)
	return n, err
}

func (w *diagnosticWriter) record(n int) {
	if n > 0 {
		w.wrote.Do(func() { w.diag.Mark("first_write") })
	}
}

func (w *diagnosticWriter) Flush() {
	start := time.Now()
	w.ResponseWriter.Flush()
	w.diag.Downstream(start, false, false)
	w.flushed.Do(func() { w.diag.Mark("first_flush") })
}
