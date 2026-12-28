package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
)

const relayCaptureKey = "openai_http_capture"
const relayCaptureLimit = 32 << 20

var relayCaptureSlots = make(chan struct{}, 4)
var relayCaptureName = regexp.MustCompile(`^[0-9]{13}-[0-9]+\.json\.gz$`)
var relayDisk struct {
	sync.Mutex
	root     string
	nextScan time.Time
	written  int64
}

type relayCapture struct {
	Started           time.Time              `json:"started"`
	RequestID         string                 `json:"request_id"`
	ClientRequestID   string                 `json:"client_request_id"`
	APIKeyID          int64                  `json:"api_key_id"`
	Path              string                 `json:"path"`
	Headers           http.Header            `json:"headers"`
	Inbound           string                 `json:"inbound"`
	InboundTruncated  bool                   `json:"inbound_truncated"`
	Attempts          []*relayCaptureAttempt `json:"attempts"`
	DownstreamStatus  int                    `json:"downstream_status"`
	DownstreamHeaders http.Header            `json:"downstream_headers"`
	DownstreamBytes   int                    `json:"downstream_bytes"`
	ElapsedMS         int64                  `json:"elapsed_ms"`
	mu                sync.Mutex
	frozen            bool
	remaining         int
	accounts          []int64
}

type relayCaptureAttempt struct {
	AccountID           int64             `json:"account_id"`
	Method              string            `json:"method"`
	Path                string            `json:"path"`
	RequestHeaders      http.Header       `json:"request_headers"`
	Outbound            string            `json:"outbound"`
	ResponseHeaders     http.Header       `json:"response_headers"`
	UpstreamStatus      int               `json:"upstream_status"`
	UpstreamRequestID   string            `json:"upstream_request_id"`
	Response            string            `json:"response"`
	Truncated           bool              `json:"truncated"`
	ReadError           string            `json:"read_error"`
	Failure             string            `json:"failure"`
	Execution           openAICommitment  `json:"execution"`
	SemanticOutput      bool              `json:"semantic_output"`
	StreamErrorCode     string            `json:"stream_error_code"`
	Started             time.Time         `json:"started"`
	HeaderMS            int64             `json:"header_ms"`
	FirstByteMS         *int64            `json:"first_byte_ms"`
	FirstTokenMS        *int              `json:"first_token_ms"`
	Usage               OpenAIUsage       `json:"usage"`
	TerminalEvent       string            `json:"terminal_event"`
	ClientDisconnect    bool              `json:"client_disconnect"`
	DownstreamCommitted bool              `json:"downstream_committed"`
	Attempt             *OpsOpenAIAttempt `json:"attempt"`
	readCanceled        bool
	response            bytes.Buffer
}

func (a *relayCaptureAttempt) failed() bool {
	if a.UpstreamStatus >= 400 || a.Failure != "" || a.ClientDisconnect ||
		a.TerminalEvent == "response.failed" || a.TerminalEvent == "error" {
		return true
	}
	// After a terminal success the gateway cancels the outstanding SSE read.
	// Keep that transport detail without counting it as a failed purchase.
	return a.ReadError != "" && !(a.readCanceled && a.TerminalEvent == "response.completed")
}

func relayProtocolHeaders(src http.Header) http.Header {
	h := make(http.Header)
	for key, values := range src {
		name := strings.ToLower(key)
		switch name {
		case "user-agent", "content-type", "accept", "content-encoding", "content-length",
			"session_id", "conversation_id", "session-id", "x-session-id", "originator",
			"x-request-id", "x-client-request-id", "x-oneapi-request-id", "openai-beta",
			"x-codex-beta-features", "x-codex-turn-metadata", "x-codex-turn-state",
			"x-codex-installation-id", "retry-after", "x-should-retry", "traceparent":
			h[key] = slices.Clone(values)
		}
	}
	return h
}

func (r *relayCapture) copyBody(body []byte) (string, bool) {
	size := min(r.remaining, len(body))
	r.remaining -= size
	return string(body[:size]), size != len(body)
}

// BeginOpenAIRelayCapture is opt-in. A record is published only if an
// explicitly selected account actually sent the request.
func BeginOpenAIRelayCapture(c *gin.Context, cfg *config.Config, body []byte) func() {
	if cfg == nil || cfg.Gateway.RelayCaptureDir == "" || len(cfg.Gateway.RelayCaptureAccounts) == 0 {
		return func() {}
	}
	select {
	case relayCaptureSlots <- struct{}{}:
	default:
		slog.Warn("openai.relay_capture_busy")
		return func() {}
	}
	ctx := c.Request.Context()
	r := &relayCapture{Started: time.Now(), APIKeyID: getAPIKeyIDFromContext(c), Path: c.Request.URL.Path,
		Headers: relayProtocolHeaders(c.Request.Header), remaining: relayCaptureLimit, accounts: cfg.Gateway.RelayCaptureAccounts}
	r.RequestID, _ = ctx.Value(ctxkey.RequestID).(string)
	r.ClientRequestID, _ = ctx.Value(ctxkey.ClientRequestID).(string)
	r.Inbound, r.InboundTruncated = r.copyBody(body)
	c.Set(relayCaptureKey, r)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.frozen = true
		if len(r.Attempts) == 0 {
			<-relayCaptureSlots
			return
		}
		r.DownstreamStatus = c.Writer.Status()
		r.DownstreamHeaders = relayProtocolHeaders(c.Writer.Header())
		r.DownstreamBytes = c.Writer.Size()
		r.ElapsedMS = time.Since(r.Started).Milliseconds()
		failed := r.DownstreamStatus >= 400
		for _, a := range r.Attempts {
			a.Response = a.response.String()
			a.response = bytes.Buffer{}
			if a.Attempt != nil {
				snapshot := *a.Attempt
				a.Attempt = &snapshot
			}
			failed = failed || a.failed()
		}
		go func(root string) {
			defer func() { <-relayCaptureSlots }()
			if err := r.persist(root, failed); err != nil {
				slog.Warn("openai.relay_capture_write", "error", err)
			}
		}(cfg.Gateway.RelayCaptureDir)
	}
}

func (p *openAIPurchase) captureHTTP(req *http.Request) func(*http.Response, error) {
	if p == nil || p.c == nil || p.account == nil {
		return nil
	}
	value, _ := p.c.Get(relayCaptureKey)
	r, ok := value.(*relayCapture)
	if !ok || !slices.Contains(r.accounts, p.account.ID) {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.frozen {
		return nil
	}
	a := &relayCaptureAttempt{AccountID: p.account.ID, Method: req.Method, Path: req.URL.Path,
		RequestHeaders: relayProtocolHeaders(req.Header), Attempt: p.attempt, Started: time.Now()}
	r.Attempts = append(r.Attempts, a)
	p.capture = a
	if req.GetBody != nil {
		if reader, err := req.GetBody(); err == nil {
			body, readErr := io.ReadAll(io.LimitReader(reader, int64(r.remaining)+1))
			_ = reader.Close()
			a.Outbound, a.Truncated = r.copyBody(body)
			a.Truncated = a.Truncated || readErr != nil
		} else {
			a.Truncated = true
		}
	} else {
		a.Truncated = true
	}
	return func(resp *http.Response, err error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.frozen {
			return
		}
		a.HeaderMS = time.Since(a.Started).Milliseconds()
		if err != nil {
			a.Failure = err.Error()
		}
		if resp == nil {
			return
		}
		a.UpstreamStatus = resp.StatusCode
		a.ResponseHeaders = relayProtocolHeaders(resp.Header)
		a.UpstreamRequestID = firstNonEmpty(resp.Header.Get("X-Oneapi-Request-Id"), resp.Header.Get("X-Request-Id"))
		if resp.Body != nil {
			resp.Body = &relayCaptureReader{ReadCloser: resp.Body, record: r, attempt: a}
		}
	}
}

// Observe only bytes consumed by the gateway. Never drain a live SSE stream or
// change its errors, cancellation semantics or close ownership.
type relayCaptureReader struct {
	io.ReadCloser
	record  *relayCapture
	attempt *relayCaptureAttempt
}

func (r *relayCaptureReader) Read(buf []byte) (int, error) {
	n, err := r.ReadCloser.Read(buf)
	r.record.mu.Lock()
	defer r.record.mu.Unlock()
	if r.record.frozen {
		return n, err
	}
	if n > 0 {
		if r.attempt.FirstByteMS == nil {
			ms := time.Since(r.attempt.Started).Milliseconds()
			r.attempt.FirstByteMS = &ms
		}
		size := min(n, r.record.remaining)
		r.record.remaining -= size
		r.attempt.response.Write(buf[:size])
		if size < n {
			r.attempt.Truncated = true
		}
	}
	if err != nil && !errors.Is(err, io.EOF) {
		r.attempt.ReadError = err.Error()
		r.attempt.readCanceled = errors.Is(err, context.Canceled)
	}
	return n, err
}

func (r *relayCapture) persist(root string, failed bool) error {
	kind := "normal"
	if failed {
		kind = "error"
	}
	dir := filepath.Join(root, kind, r.Started.Format(time.DateOnly))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".request-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	z := gzip.NewWriter(f)
	encodeErr := json.NewEncoder(z).Encode(r)
	if err = errors.Join(encodeErr, z.Close(), f.Close()); err != nil {
		return err
	}
	name := fmt.Sprintf("%d-%s.json.gz", r.Started.UnixMilli(), strings.TrimPrefix(filepath.Base(f.Name()), ".request-"))
	info, err := os.Stat(f.Name())
	if err != nil {
		return err
	}
	relayDisk.Lock()
	defer relayDisk.Unlock()
	now := time.Now()
	// Amortize the directory walk. Successful samples and failures have
	// separate budgets so routine traffic cannot displace failure evidence.
	if root != relayDisk.root || now.After(relayDisk.nextScan) || relayDisk.written >= 64<<20 {
		if err = pruneRelayCaptures(filepath.Join(root, "normal"), now.AddDate(0, 0, -7), 1<<30); err != nil {
			return err
		}
		if err = pruneRelayCaptures(filepath.Join(root, "error"), now.AddDate(0, 0, -30), 2<<30); err != nil {
			return err
		}
		relayDisk.root = root
		relayDisk.nextScan = now.Add(time.Hour)
		relayDisk.written = 0
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	relayDisk.written += info.Size()
	return nil
}

// ReadDir returns sorted date folders and epoch-prefixed filenames.
func pruneRelayCaptures(base string, cutoff time.Time, budget int64) error {
	folders, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, folder := range slices.Backward(folders) {
		if !folder.IsDir() {
			continue
		}
		if _, err := time.Parse(time.DateOnly, folder.Name()); err != nil {
			continue
		}
		dir := filepath.Join(base, folder.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range slices.Backward(entries) {
			if !entry.Type().IsRegular() || !relayCaptureName.MatchString(entry.Name()) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			budget -= info.Size()
			if budget < 0 || info.ModTime().Before(cutoff) {
				if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
					return err
				}
			}
		}
		if folder.Name() < cutoff.Format(time.DateOnly) {
			_ = os.Remove(dir)
		}
	}
	return nil
}
