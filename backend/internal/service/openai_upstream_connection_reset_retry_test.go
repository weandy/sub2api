package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// An established connection may reset after the provider accepted a billable request.
const openAIResetRetryCompletedStream = "event: response.created\n" +
	`data: {"type":"response.created","response":{"id":"resp_reset_retry","status":"in_progress"}}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","delta":"recovered","output_index":0}` + "\n\n" +
	"event: response.completed\n" +
	`data: {"type":"response.completed","response":{"id":"resp_reset_retry","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"recovered"}]}],"usage":{"input_tokens":5,"output_tokens":2}}}` + "\n\n"

// openAIResetRetryUpstream scripts one upstream outcome per attempt and records
// the request bodies so a replay can be compared with the original attempt.
type openAIResetRetryUpstream struct {
	responses []*http.Response
	errors    []error
	// clearGetBody simulates a one-shot request body: after the first send the
	// request can no longer be recreated from GetBody.
	clearGetBody bool

	requests []*http.Request
	bodies   [][]byte
}

func (u *openAIResetRetryUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	attempt := len(u.requests)
	u.requests = append(u.requests, req)
	if req.Body != nil {
		body, readErr := io.ReadAll(req.Body)
		if readErr == nil {
			u.bodies = append(u.bodies, append([]byte(nil), body...))
			_ = req.Body.Close()
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
	}
	if u.clearGetBody {
		req.GetBody = nil
	}
	if attempt < len(u.errors) && u.errors[attempt] != nil {
		return nil, u.errors[attempt]
	}
	if attempt < len(u.responses) {
		return u.responses[attempt], nil
	}
	return nil, errors.New("unexpected upstream attempt")
}

func (u *openAIResetRetryUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func newOpenAIResetRetryForward(t *testing.T, upstream HTTPUpstream, ctx context.Context) (*gin.Context, *httptest.ResponseRecorder, []byte, *OpenAIGatewayService) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5.5","stream":true,"input":[{"type":"message","role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	if ctx == nil {
		ctx = context.Background()
	}
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)).WithContext(ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec, body, &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
}

func newOpenAIResetRetryAccount() *Account {
	return &Account{
		ID:          8933,
		Name:        "openai-oauth",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-account"},
		Status:      StatusActive,
		Schedulable: true,
	}
}

func openAIResetRetryStreamResponse(requestID string, body io.ReadCloser) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{requestID}},
		Body:       body,
	}
}

func TestOpenAIForwardNeverReplaysReset(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		resp *http.Response
	}{
		{"before_headers", syscall.ECONNRESET, nil},
		{"http2_ping", errors.New("http2: client connection lost"), nil},
		{"eof", io.EOF, nil},
		{"cloudflare_524", nil, &http.Response{StatusCode: 524, Body: io.NopCloser(strings.NewReader("timeout"))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAIResetRetryUpstream{errors: []error{tc.err}, responses: []*http.Response{tc.resp}}
			c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
			result, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)
			require.Error(t, err)
			require.Nil(t, result)
			var failover *UpstreamFailoverError
			require.False(t, errors.As(err, &failover))
			require.Len(t, upstream.requests, 1)
			require.NotContains(t, rec.Body.String(), "response.completed")
		})
	}
}

func TestOpenAIForwardPreOutputResetPolicy(t *testing.T) {
	for _, relay := range []bool{false, true} {
		account := newOpenAIResetRetryAccount()
		if relay {
			account.Type = AccountTypeAPIKey
			account.Credentials = map[string]any{"api_key": "test", "base_url": "https://relay.example.test"}
			account.Extra = map[string]any{"openai_responses_supported": true}
		}
		upstream := &openAIResetRetryUpstream{responses: []*http.Response{
			openAIResetRetryStreamResponse("rid", &openAIStreamReadThenErrorCloser{reader: strings.NewReader(""), err: syscall.ECONNRESET}),
		}}
		c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
		result, err := svc.Forward(c.Request.Context(), c, account, body)
		require.Nil(t, result)
		var failure *UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.True(t, failure.ConnectionResetBeforeOutput)
		require.Equal(t, OpenAIUpstreamStreamReadErrorCode, failure.StreamReadErrorCode)
		require.Equal(t, !relay, failure.ShouldRetryNextAccount())
		require.Len(t, upstream.requests, 1)
		require.Empty(t, rec.Body.String())
	}
}

// 已经向客户端写出字节后再重置：SSE 无法续传，不得重放（回归）。
func TestOpenAIForwardDoesNotRetryConnectionResetAfterClientOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &openAIResetRetryUpstream{
		responses: []*http.Response{
			openAIResetRetryStreamResponse("rid-reset-after-output", &openAIStreamReadThenErrorCloser{
				reader: strings.NewReader("event: response.output_text.delta\n" +
					`data: {"type":"response.output_text.delta","delta":"partial","output_index":0}` + "\n\n"),
				err: syscall.ECONNRESET,
			}),
		},
	}
	c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

	_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)

	require.Error(t, err)
	require.Contains(t, err.Error(), "stream read error")
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "a post-output reset cannot be replayed")
	require.Len(t, upstream.requests, 1, "no replay once bytes reached the client")
	require.Contains(t, rec.Body.String(), "partial")
}

// 超时 / 客户端取消不是共享连接被重置，不得重放。
func TestOpenAIForwardDoesNotRetryConnectionResetOnTimeoutOrCancel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	timeoutErr := &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: &net.OpError{
		Op: "read", Net: "tcp", Err: openAIResetRetryTimeoutError{},
	}}
	for _, tc := range []struct {
		name string
		err  error
		ctx  context.Context
	}{
		{name: "deadline_exceeded", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: context.DeadlineExceeded}},
		{name: "network_timeout", err: timeoutErr},
		{name: "client_canceled", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: syscall.ECONNRESET}, ctx: canceledOpenAIResetRetryContext()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAIResetRetryUpstream{
				errors: []error{tc.err},
				responses: []*http.Response{
					openAIResetRetryStreamResponse("rid-unused", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
				},
			}
			c, _, body, svc := newOpenAIResetRetryForward(t, upstream, tc.ctx)

			_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)

			require.Error(t, err)
			require.Len(t, upstream.requests, 1, "timeout/cancel must not be replayed")
		})
	}
}

// body 不可重放（GetBody 为空）时放弃重放，返回原错误。
func TestOpenAIForwardDoesNotRetryConnectionResetWhenBodyIsNotReplayable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &openAIResetRetryUpstream{
		clearGetBody: true,
		errors:       []error{syscall.ECONNRESET},
		responses: []*http.Response{
			openAIResetRetryStreamResponse("rid-unused", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
		},
	}
	c, _, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

	_, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.Len(t, upstream.requests, 1, "a body that cannot be recreated must not be replayed")
}

func TestOpenAIUpstreamConnectionResetClassifier(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "econnreset", err: syscall.ECONNRESET, want: true},
		{name: "wrapped_econnreset", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: &net.OpError{
			Op: "read", Net: "tcp", Err: syscall.ECONNRESET,
		}}, want: true},
		{name: "unexpected_eof", err: io.ErrUnexpectedEOF, want: true},
		{name: "http2_connection_lost", err: errors.New("http2: client connection lost"), want: true},
		{name: "http2_goaway", err: errors.New("http2: server sent GOAWAY and closed the connection; LastStreamID=3"), want: true},
		{name: "http2_stream_error", err: errors.New("stream error: stream ID 5; INTERNAL_ERROR"), want: true},
		{name: "context_canceled", err: context.Canceled, want: false},
		{name: "deadline_exceeded", err: context.DeadlineExceeded, want: false},
		{name: "timeout_text", err: errors.New("http2: timeout awaiting response headers"), want: false},
		{name: "connection_refused", err: errors.New("dial tcp 192.0.2.1:443: connect: connection refused"), want: false},
		{name: "dial_reset", err: &url.Error{Op: "Post", URL: "https://upstream.example/v1/responses", Err: &net.OpError{
			Op: "dial", Net: "tcp", Err: syscall.ECONNRESET,
		}}, want: false},
		{name: "dns", err: errors.New(`lookup upstream.example: no such host`), want: false},
		{name: "unrelated", err: errors.New("boom"), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOpenAIUpstreamConnectionResetError(tc.err))
		})
	}
}

type openAIResetRetryTimeoutError struct{}

func (openAIResetRetryTimeoutError) Error() string   { return "i/o timeout" }
func (openAIResetRetryTimeoutError) Timeout() bool   { return true }
func (openAIResetRetryTimeoutError) Temporary() bool { return true }

func canceledOpenAIResetRetryContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// 仅将首字前的连接重置或意外 EOF 标为 reset，购买守卫再判断能否切号。
func TestOpenAIStreamReadErrorMarksConnectionResetOnlyBeforeOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		payload   string
		err       error
		wantReset bool
	}{
		{name: "reset_before_output", payload: "", err: syscall.ECONNRESET, wantReset: true},
		{name: "unexpected_eof_before_output", payload: "", err: io.ErrUnexpectedEOF, wantReset: true},
		{name: "other_read_error", payload: "", err: errors.New("boom"), wantReset: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
			resp := openAIResetRetryStreamResponse("rid-stream-reset", &openAIStreamReadThenErrorCloser{
				reader: strings.NewReader(tc.payload),
				err:    tc.err,
			})

			_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, newOpenAIResetRetryAccount(), time.Now(), "gpt-5.5", "gpt-5.5")

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, tc.wantReset, failoverErr.ConnectionResetBeforeOutput)
			require.False(t, c.Writer.Written(), "no client-visible byte before the first output")
		})
	}
}
