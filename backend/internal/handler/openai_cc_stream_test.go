//go:build unit

package handler

import (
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

const ccPartial = `data: {"id":"chatcmpl_cc","choices":[{"index":0,"delta":{"content":"partial"}}]}` + "\n\n"
const ccStop = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"

func TestOpenAICCHeartbeatBeforeFailover(t *testing.T) {
	for _, path := range goIngressPaths {
		reader, writer := io.Pipe()
		cfg := &config.Config{}
		cfg.Gateway.StreamKeepaliveInterval = 1
		upstream := &goIngressUpstream{respond: func(call int) *http.Response {
			if call == 1 {
				return preContentSSEResponse(reader)
			}
			return preContentSSEResponse(io.NopCloser(strings.NewReader(ccPartial + ccStop)))
		}}
		router := goIngressRouter(t, goIngressAccounts(2), upstream, cfg, nil, goIngressCache())
		notify := make(chan struct{})
		inner := gin.New()
		inner.POST(path, func(c *gin.Context) {
			router.ServeHTTP(&openAIPassthroughKeepaliveWriter{ResponseWriter: c.Writer, notify: notify}, c.Request)
		})
		rec := httptest.NewRecorder()
		finished := make(chan struct{})
		go func() { defer close(finished); inner.ServeHTTP(rec, goIngressRequest(path, true)) }()
		select {
		case <-notify:
		case <-time.After(3 * time.Second):
			_ = writer.Close()
			t.Fatal("no heartbeat")
		}
		require.NoError(t, writer.Close())
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Fatal("reader did not exit")
		}
		require.Equal(t, []int64{9201, 9202}, upstream.hits)
		require.True(t, strings.HasPrefix(rec.Body.String(), ": keepalive\n\n"))
		require.Contains(t, rec.Body.String(), "partial")
		require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	}
}

func TestOpenAICCTruncation(t *testing.T) {
	for _, path := range goIngressPaths {
		for _, scenario := range []string{"partial", "empty", "json", "exhaust"} {
			t.Run(path+"/"+scenario, func(t *testing.T) {
				upstream := &goIngressUpstream{respond: func(call int) *http.Response {
					if scenario == "json" {
						resp := goIngressResponse(200, goIngressSuccess)
						if call == 1 {
							resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(`{"private":`), unexpectedEOFReader{}))
						}
						return resp
					}
					body := ccPartial + ccStop
					if scenario == "partial" {
						body = ccPartial
					}
					if scenario == "exhaust" || (scenario == "empty" && call == 1) {
						body = ": comment\n\n"
					}
					return preContentSSEResponse(io.NopCloser(strings.NewReader(body)))
				}}
				rec := httptest.NewRecorder()
				router := goIngressRouter(t, goIngressAccounts(2), upstream, &config.Config{}, nil, goIngressCache())
				router.ServeHTTP(rec, goIngressRequest(path, scenario != "json"))
				wire := rec.Body.String()
				if scenario == "partial" {
					require.Len(t, upstream.hits, 1)
					require.Contains(t, wire, "partial")
					require.NotContains(t, wire, "[DONE]")
					require.NotContains(t, wire, "message_stop")
					require.NotContains(t, wire, "response.completed")
					event := "event: error"
					if path == "/v1/responses" {
						event = "event: response.failed"
					}
					require.Equal(t, 1, strings.Count(wire, event), wire)
				} else {
					require.Equal(t, []int64{9201, 9202}, upstream.hits)
					switch scenario {
					case "json":
						require.NotContains(t, wire, "private")
						require.Contains(t, wire, "accepted")
					case "empty":
						require.Contains(t, wire, "partial")
					case "exhaust":
						require.Contains(t, wire, "error")
						require.NotContains(t, wire, "[DONE]")
					}
				}
			})
		}
	}
}

func TestOpenAICCBufferBoundary(t *testing.T) {
	for _, size := range []int{65535, 65536, 65537} {
		upstream := &goIngressUpstream{respond: func(call int) *http.Response {
			body := ccStop
			if call > 1 {
				body = ccPartial + body
			}
			return preContentSSEResponse(io.NopCloser(strings.NewReader(body)))
		}}
		router := goIngressRouter(t, goIngressAccounts(2), upstream, &config.Config{}, nil, goIngressCache())
		req := goIngressRequest(goIngressPaths[0], true)
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		prefix := string(body[:len(body)-1]) + `,"padding":"`
		req = httptest.NewRequest("POST", goIngressPaths[0], strings.NewReader(prefix+strings.Repeat("x", size-len(prefix)-2)+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, size >= 65536, len(upstream.hits) == 2)
		require.Equal(t, size >= 65536, strings.Contains(rec.Body.String(), "partial"))
	}
}

func TestOpenAICCHeartbeatExhaustWireError(t *testing.T) {
	for _, path := range goIngressPaths {
		t.Run(path, func(t *testing.T) {
			reader, writer := io.Pipe()
			cfg := &config.Config{}
			cfg.Gateway.StreamKeepaliveInterval = 1
			upstream := &goIngressUpstream{respond: func(call int) *http.Response {
				if call == 1 {
					return preContentSSEResponse(reader)
				}
				return preContentSSEResponse(io.NopCloser(strings.NewReader("")))
			}}
			router := goIngressRouter(t, goIngressAccounts(2), upstream, cfg, nil, goIngressCache())
			notify := make(chan struct{})
			inner := gin.New()
			inner.POST(path, func(c *gin.Context) {
				router.ServeHTTP(&openAIPassthroughKeepaliveWriter{ResponseWriter: c.Writer, notify: notify}, c.Request)
			})
			rec := httptest.NewRecorder()
			finished := make(chan struct{})
			go func() { defer close(finished); inner.ServeHTTP(rec, goIngressRequest(path, true)) }()
			select {
			case <-notify:
			case <-time.After(3 * time.Second):
				_ = writer.Close()
				t.Fatal("no heartbeat")
			}
			require.NoError(t, writer.Close())
			select {
			case <-finished:
			case <-time.After(3 * time.Second):
				t.Fatal("reader did not exit")
			}
			require.Equal(t, []int64{9201, 9202}, upstream.hits)
			wire := rec.Body.String()
			require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
			require.True(t, strings.HasPrefix(wire, ": keepalive\n\n"), wire)
			afterBeat := strings.TrimLeft(strings.TrimPrefix(wire, ": keepalive\n\n"), "\n")
			require.False(t, strings.HasPrefix(afterBeat, "{"), "must not mix raw JSON error body after SSE keepalive: %s", wire)
			expectedEvent := "event: error"
			if path == "/v1/responses" {
				expectedEvent = "event: response.failed"
			}
			require.Equal(t, 1, strings.Count(wire, expectedEvent), wire)
			require.NotContains(t, wire, "[DONE]")
			require.NotContains(t, wire, "response.completed")
			require.NotContains(t, wire, "message_stop")
		})
	}
}
