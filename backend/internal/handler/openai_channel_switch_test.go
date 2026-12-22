//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func contextExceededFailure() *service.UpstreamFailoverError {
	return &service.UpstreamFailoverError{
		StatusCode: http.StatusRequestEntityTooLarge, ClientStatusCode: http.StatusBadRequest,
		Reason:       service.OpenAIContextExceededReason,
		ResponseBody: []byte(`{"error":{"message":"private detail"}}`),
	}
}

func historyRejectedFailure() *service.UpstreamFailoverError {
	return &service.UpstreamFailoverError{StatusCode: http.StatusConflict, Reason: service.OpenAIHistoryRejectedReason}
}

func TestOpenAIChannelSwitchClientError(t *testing.T) {
	contextFailure, history := contextExceededFailure(), historyRejectedFailure()
	limited := &service.UpstreamFailoverError{StatusCode: http.StatusTooManyRequests}
	down := &service.UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable}
	incompatible := &service.UpstreamFailoverError{StatusCode: 400, Stage: service.GatewayFailureStageRequestCompatibility}
	for _, tc := range []struct {
		name     string
		failures []*service.UpstreamFailoverError
		want     *service.UpstreamFailoverError
		stopAt   int // first failure after which no further channel is tried
	}{
		{"none", nil, nil, 0},
		{"only history", []*service.UpstreamFailoverError{history, history}, history, 0},
		{"history last", []*service.UpstreamFailoverError{limited, history}, limited, 0},
		{"last ordinary failure", []*service.UpstreamFailoverError{limited, down, history}, down, 0},
		{"incompatible last", []*service.UpstreamFailoverError{limited, incompatible}, limited, 0},
		{"context twice", []*service.UpstreamFailoverError{contextFailure, contextExceededFailure()}, contextFailure, 2},
		{"context then other", []*service.UpstreamFailoverError{contextFailure, down}, contextFailure, 2},
		{"other then context", []*service.UpstreamFailoverError{down, contextFailure, history}, contextFailure, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			switches := newOpenAIChannelSwitch(&service.OpenAIGatewayService{}, nil, zap.NewNop())
			stoppedAt := 0
			for i, failure := range tc.failures {
				if switches.fail(c, context.Background(), &service.Account{ID: int64(i + 1)}, failure) && stoppedAt == 0 {
					stoppedAt = i + 1
				}
			}
			require.Same(t, tc.want, switches.clientError())
			require.Equal(t, tc.stopAt, stoppedAt)
		})
	}
}

func TestOpenAIChannelSwitchLogs(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	switches := newOpenAIChannelSwitch(&service.OpenAIGatewayService{}, nil, zap.New(core))
	fail := func(id int64, failure *service.UpstreamFailoverError) {
		switches.fail(c, context.Background(), &service.Account{ID: id}, failure)
		switches.switched(id, failure)
	}
	fail(1, historyRejectedFailure())
	fail(2, &service.UpstreamFailoverError{StatusCode: 503})
	switches.succeed(&service.Account{ID: 3}, &service.OpenAIForwardResult{Usage: service.OpenAIUsage{InputTokens: 100, CacheReadInputTokens: 40}})
	switches.finish(false, nil)

	entries := logs.AllUntimed()
	require.Len(t, entries, 3)
	require.Equal(t, "openai.channel_switch", entries[0].Message)
	require.Equal(t, "openai_history_rejected", entries[0].ContextMap()["reason"])
	require.EqualValues(t, 2, entries[1].ContextMap()["switch_count"])
	require.Equal(t, "openai.channel_switch_result", entries[2].Message)
	fields := entries[2].ContextMap()
	require.Equal(t, true, fields["success"])
	require.EqualValues(t, 1, fields["from_account_id"])
	require.EqualValues(t, 3, fields["to_account_id"])
	require.EqualValues(t, 2, fields["switches"])
	require.EqualValues(t, 60, fields["input_uncached_tokens"])
	require.EqualValues(t, 40, fields["input_cached_tokens"])

	fail(1, contextExceededFailure())
	switches.finish(false, nil)
	last := logs.AllUntimed()[4]
	require.Equal(t, "openai.channel_switch_result", last.Message)
	require.Equal(t, false, last.ContextMap()["success"])
}

// refusalWire runs an exhausted failover behind the production middleware pair.
func refusalWire(t *testing.T, path string, keepalive bool, failure *service.UpstreamFailoverError) (*httptest.ResponseRecorder, *service.OpsInsertErrorLogInput) {
	t.Helper()
	setupOpsErrorLogTestQueue(t, 2)
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST(path, GatewayClientErrors(OpsErrorLoggerMiddleware(ops)), func(c *gin.Context) {
		setOpsSelectedAccount(c, 2)
		if keepalive {
			c.Header("Content-Type", "text/event-stream")
			_, _ = c.Writer.WriteString(": keepalive\n\n")
			c.Writer.Flush()
		}
		h := &OpenAIGatewayHandler{}
		if strings.HasSuffix(path, "/messages") {
			h.handleAnthropicFailoverExhausted(c, failure, keepalive)
			return
		}
		h.handleFailoverExhausted(c, failure, keepalive)
	})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, nil))
	require.EqualValues(t, 1, OpsErrorLogQueueLength(), "the client-visible error must be recorded once")
	require.NotContains(t, recorder.Body.String(), "private")
	return recorder, (<-opsErrorLogQueue).entry
}

func TestOpenAIContextExceededClientError(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/responses/compact", "/v1/chat/completions", "/v1/messages"} {
		for _, keepalive := range []bool{false, true} {
			recorder, entry := refusalWire(t, path, keepalive, contextExceededFailure())
			require.Equal(t, http.StatusBadRequest, entry.StatusCode)
			require.Equal(t, "invalid_request_error", entry.ErrorType)

			body := recorder.Body.String()
			field := "error"
			if keepalive {
				require.Equal(t, http.StatusOK, recorder.Code)
				event := "event: error\n"
				if strings.Contains(path, "/responses") {
					event, field = "event: response.failed\n", "response.error"
				}
				require.Equal(t, 1, strings.Count(body, event), body)
				body = body[strings.LastIndex(body, "data: ")+6:]
			} else {
				require.Equal(t, http.StatusBadRequest, recorder.Code)
			}
			require.Equal(t, "context_length_exceeded", gjson.Get(body, field+".code").Str, body)
			require.Equal(t, "invalid_request_error", gjson.Get(body, field+".type").Str, body)
			if path == "/v1/messages" {
				require.Equal(t, "error", gjson.Get(body, "type").Str)
				require.Equal(t, 1, strings.Count(gjson.Get(body, "error.message").Str, "prompt is too long"), body)
			}
		}
	}
}

func TestOpenAIConversationConflictClientError(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages"} {
		recorder, entry := refusalWire(t, path, false, historyRejectedFailure())
		require.Equal(t, http.StatusConflict, recorder.Code)
		require.Equal(t, http.StatusConflict, entry.StatusCode)
		require.Equal(t, "false", recorder.Header().Get("X-Should-Retry"))
		require.Equal(t, "conversation_conflict", gjson.Get(recorder.Body.String(), "error.code").Str)

		recorder, entry = refusalWire(t, path, true, historyRejectedFailure())
		require.Contains(t, recorder.Body.String(), `"conversation_conflict"`)
		require.GreaterOrEqual(t, entry.StatusCode, 400)
	}
}

func TestFailoverExhaustedKeepsUpstreamRetryAfterHeader(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/messages"} {
		recorder, _ := refusalWire(t, path, false, &service.UpstreamFailoverError{
			StatusCode: http.StatusTooManyRequests, ResponseHeaders: http.Header{"Retry-After": []string{"30"}},
		})
		require.Equal(t, http.StatusTooManyRequests, recorder.Code)
		require.Equal(t, "30", recorder.Header().Get("Retry-After"))
	}
}

func TestOpenAIWSRefusalSendsErrorEvent(t *testing.T) {
	for _, tc := range []struct {
		failure             *service.UpstreamFailoverError
		eventType, codePath string
		status              int
	}{
		{contextExceededFailure(), "response.failed", "response.error.code", http.StatusBadRequest},
		{historyRejectedFailure(), "error", "error.code", http.StatusConflict},
	} {
		marked := make(chan service.OpsStreamError, 1)
		router := gin.New()
		router.GET("/v1/responses", func(c *gin.Context) {
			setOpenAIClientTransportWS(c)
			conn, err := coderws.Accept(c.Writer, c.Request, nil)
			if err != nil {
				return
			}
			closeOpenAIWSFailoverExhausted(c, conn, tc.failure)
			streamErr, _ := service.GetOpsStreamError(c)
			marked <- streamErr
		})
		server := httptest.NewServer(router)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", nil)
		require.NoError(t, err)
		_, event, err := conn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, tc.eventType, gjson.GetBytes(event, "type").Str)
		code := gjson.GetBytes(event, tc.codePath).Str
		require.Contains(t, []string{"context_length_exceeded", "conversation_conflict"}, code)
		_, _, err = conn.Read(ctx)
		require.Error(t, err)
		streamErr := <-marked
		require.Equal(t, code, streamErr.Code)
		require.Equal(t, tc.status, streamErr.IntendedStatus)
		cancel()
		server.Close()
	}
}

func TestOpsRecoveredTurnSurvivesNextWebSocketTurn(t *testing.T) {
	setupOpsErrorLogTestQueue(t, 4)
	gin.SetMode(gin.TestMode)
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.GET("/v1/responses", func(c *gin.Context) {
		setOpenAIClientTransportWS(c)
		setOpsSelectedAccount(c, 2)
		c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{{UpstreamStatusCode: 409, AccountID: 1}})
		keepOpsRecoveredTurn(c)
		service.BeginOpsStreamTurn(c, 2)
		service.SetOpsUpstreamError(c, 503, "overloaded", "")
		c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{{UpstreamStatusCode: 503, AccountID: 2}})
		service.MarkOpsStreamFailure(c, "upstream_error", "x", "turn two failed", http.StatusBadGateway)
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/responses", nil))

	require.EqualValues(t, 2, OpsErrorLogQueueLength())
	recovered, failed := (<-opsErrorLogQueue).entry, (<-opsErrorLogQueue).entry
	require.Contains(t, recovered.ErrorMessage, "Recovered upstream error 409")
	require.Equal(t, "turn two failed", failed.ErrorMessage)
	require.EqualValues(t, 2, *failed.AccountID)
	require.Equal(t, 503, *failed.UpstreamStatusCode)
}

func TestOpsRecordsErrorRewrittenFromSuccessStatus(t *testing.T) {
	setupOpsErrorLogTestQueue(t, 2)
	gin.SetMode(gin.TestMode)
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.POST("/v1/responses", GatewayClientErrors(OpsErrorLoggerMiddleware(ops)), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"error": gin.H{"type": "api_error", "message": "upstream detail"}})
	})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	require.Equal(t, http.StatusBadGateway, recorder.Code)
	entry := (<-opsErrorLogQueue).entry
	require.Equal(t, http.StatusBadGateway, entry.StatusCode)
	require.Equal(t, "upstream detail", entry.ErrorMessage)
}
