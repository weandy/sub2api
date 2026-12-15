//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type ccPanicReader struct{}

func (ccPanicReader) Read([]byte) (int, error) { panic("private") }

func TestCCStreamClocks(t *testing.T) {
	svc := &OpenAIGatewayService{}
	for _, idle := range []time.Duration{0, time.Second} {
		for _, heartbeat := range []time.Duration{0, time.Second} {
			var lines []string
			err := svc.runCCStream(io.NopCloser(strings.NewReader("data: [DONE]\n\ntrailing\n")), idle, heartbeat, ccStreamHooks{OnLine: func(line string) error { lines = append(lines, line); return nil }})
			require.NoError(t, err)
			require.Equal(t, []string{"data: [DONE]"}, lines)
		}
	}
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	beats := 0
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			if _, err := io.WriteString(writer, ": upstream\n\n"); err != nil {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	err := svc.runCCStream(reader, 120*time.Millisecond, 20*time.Millisecond, ccStreamHooks{Keepalive: func() error { beats++; return nil }})
	require.ErrorIs(t, err, errCCStreamIdle)
	require.GreaterOrEqual(t, beats, 2)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("reader not closed")
	}
	err = svc.runCCStream(io.NopCloser(ccPanicReader{}), time.Second, 0, ccStreamHooks{})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private")
	require.Error(t, svc.runCCStream(nil, 0, 0, ccStreamHooks{}))
	svc.cfg = &config.Config{}
	svc.cfg.Gateway.MaxLineSize = 1024
	require.Error(t, svc.runCCStream(io.NopCloser(strings.NewReader(strings.Repeat("x", 70000))), time.Second, 0, ccStreamHooks{}))
}

func TestCCStreamDataResetsIdleAndWriteFailureStopsBeats(t *testing.T) {
	reader, writer := io.Pipe()
	finished := make(chan error, 1)
	go func() {
		defer func() { _ = writer.Close() }()
		for range 4 {
			time.Sleep(45 * time.Millisecond)
			if _, err := io.WriteString(writer, "data: {\"usage\":{}}\n\n"); err != nil {
				finished <- err
				return
			}
		}
		_, err := io.WriteString(writer, "data: [DONE]\n\n")
		finished <- err
	}()
	beats := 0
	err := (&OpenAIGatewayService{}).runCCStream(reader, 140*time.Millisecond, 20*time.Millisecond, ccStreamHooks{Keepalive: func() error { beats++; return io.ErrClosedPipe }})
	require.NoError(t, err)
	require.NoError(t, <-finished)
	require.Equal(t, 1, beats)
}

func TestCCStreamTerminal(t *testing.T) {
	for _, payload := range []string{"", `{"usage":null}`, `{"usage":"bad"}`, `{"usage":{}`, `{"choices":[{"finish_reason":false}]}`, `{"choices":[{"delta":{"content":"partial"}}]}`} {
		var terminal openAIRawStreamTerminalState
		terminal.ObserveDataLine(payload)
		require.ErrorIs(t, ccStreamEndError(&terminal, nil, false), ErrOpenAIUpstreamStreamTruncated, payload)
	}
	for _, payload := range []string{"[DONE]", `{"usage":{}}`, `{"choices":[{"finish_reason":"length"}]}`} {
		var terminal openAIRawStreamTerminalState
		terminal.ObserveDataLine(payload)
		require.NoError(t, ccStreamEndError(&terminal, nil, true))
		require.NoError(t, ccStreamEndError(&terminal, errCCStreamIdle, true))
		if payload != "[DONE]" {
			require.ErrorIs(t, ccStreamEndError(&terminal, io.ErrUnexpectedEOF, true), io.ErrUnexpectedEOF)
		}
	}
}

func TestCCStreamRawOutput(t *testing.T) {
	for _, field := range []string{`"role":"assistant"`, `"content":""`, `"refusal":"no"`, `"reasoning":"yes"`, `"tool_calls":[{"index":0}]`} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("POST", "/", nil)
		body := "data: {\"choices\":[{\"delta\":{" + field + "}}]}\n\ndata: [DONE]\n\n"
		resp := &http.Response{Body: io.NopCloser(strings.NewReader(body))}
		result, err := (&OpenAIGatewayService{}).streamRawChatCompletions(c, resp, &Account{}, "model", "model", "model", nil, nil, time.Now(), 65536)
		require.NoError(t, err)
		require.Equal(t, !strings.Contains(field, "role") && !strings.Contains(field, "content"), result.FirstTokenMs != nil, field)
		require.Contains(t, rec.Body.String(), "[DONE]\n\n")
	}
}

func TestCCStreamRawUpstreamDeadlineExceededNotSwallowed(t *testing.T) {
	for _, withOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("output=%t", withOutput), func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			var payload []byte
			if withOutput {
				payload = []byte("data: {\"id\":\"chatcmpl_dl\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
			}
			resp := &http.Response{
				Header: http.Header{"Content-Type": []string{"text/event-stream"}},
				Body: &openAIChatStreamReadErrorCloser{
					payload: payload,
					err:     context.DeadlineExceeded,
				},
			}
			result, err := (&OpenAIGatewayService{}).streamRawChatCompletions(c, resp, &Account{ID: 7, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}, "model", "model", "model", nil, nil, time.Now(), 0)
			if withOutput {
				var readErr *openAIUpstreamStreamReadError
				require.ErrorAs(t, err, &readErr)
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.NotNil(t, result)
				require.False(t, result.ClientDisconnect)
			} else {
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Nil(t, result)
			}
		})
	}
}

func TestCCJSONReadFailover(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", nil)
	account := &Account{Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
	cause := fmt.Errorf("wrapped: %w", io.ErrUnexpectedEOF)
	require.Nil(t, ccJSONReadFailover(c, &Account{}, cause))
	require.Nil(t, ccJSONReadFailover(c, account, errors.Join(cause, ErrUpstreamResponseBodyTooLarge)))
	failure := ccJSONReadFailover(c, account, cause)
	require.NotNil(t, failure)
	require.Equal(t, 502, failure.StatusCode)
	require.False(t, failure.RetryableOnSameAccount)
	require.False(t, c.Writer.Written())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = c.Request.WithContext(ctx)
	require.Nil(t, ccJSONReadFailover(c, account, cause))
	c.Request = httptest.NewRequest("POST", "/", nil)
	c.Writer.WriteHeaderNow()
	require.Nil(t, ccJSONReadFailover(c, account, cause))
}
