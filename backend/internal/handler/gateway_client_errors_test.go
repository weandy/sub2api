package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func runGatewayErrorGuard(t *testing.T, path string, serve gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST(path, GatewayClientErrors(OpsErrorLoggerMiddleware(nil)), serve)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, nil))
	return recorder
}

func TestGatewayClientErrors(t *testing.T) {
	const private = `{"error":{"code":"vendor-private","message":"private detail","type":"private_failure","param":"private_field"},"debug":"private"}`
	for _, path := range []string{"/v1/responses", "/v1/messages", "/v1/chat/completions", "/v1beta/models"} {
		t.Run(path, func(t *testing.T) {
			for _, status := range []int{200, 400, 403, 409, 422, 429, 502, 503} {
				recorder := runGatewayErrorGuard(t, path, func(c *gin.Context) {
					c.Set(opsAccountIDKey, int64(2))
					c.Header("X-Vendor-Trace", "private")
					c.Header("X-Request-ID", "private")
					c.Data(status, "application/json", []byte(private))
					_, _ = c.Writer.WriteString("private tail")
				})
				require.GreaterOrEqual(t, recorder.Code, 400)
				require.NotContains(t, recorder.Body.String(), "private")
				require.NotContains(t, recorder.Result().Header, "X-Vendor-Trace")
				require.Empty(t, recorder.Result().Header.Get("X-Request-ID"))
				require.NotEmpty(t, gjson.Get(recorder.Body.String(), "error.message").Str)
				if path == "/v1/messages" {
					require.Equal(t, "error", gjson.Get(recorder.Body.String(), "type").Str)
				}
				if path == "/v1beta/models" {
					require.EqualValues(t, recorder.Code, gjson.Get(recorder.Body.String(), "error.code").Int())
				}
			}
		})
	}
}

func TestGatewayClientErrorsStreaming(t *testing.T) {
	const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"error message example\"}\n\n"
	for _, frame := range []string{
		"event: error\ndata: {\"message\":\"private\"}\n\n",
		"event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"private\",\"error\":{\"message\":\"private\"}}}\n\n",
		"data: {\"error\":{\"message\":\"private\"}}\n\n",
	} {
		recorder := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
			c.Header("Content-Type", "text/event-stream")
			_, _ = c.Writer.WriteString(delta)
			c.Writer.Flush()
			for _, value := range []byte(frame) {
				_, _ = c.Writer.Write([]byte{value})
			}
			_, _ = c.Writer.WriteString("private trailer")
		})
		require.True(t, strings.HasPrefix(recorder.Body.String(), delta))
		require.NotContains(t, recorder.Body.String(), "private")
		require.Contains(t, recorder.Body.String(), "Service temporarily unavailable")
	}
}

func TestGatewayClientErrorsPreserveSuccessAndLocalValidation(t *testing.T) {
	for _, status := range []int{200, 400} {
		const body = `{"output":"local error example","error":null}`
		recorder := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
			c.Data(status, "application/json", []byte(body))
		})
		require.Equal(t, status, recorder.Code)
		require.Equal(t, body, recorder.Body.String())
	}
}

func TestGatewayClientErrorsRetryAfter(t *testing.T) {
	httpDate := time.Now().Add(time.Minute).UTC().Format(http.TimeFormat)
	for _, tc := range []struct {
		status      int
		value, want string
	}{
		{429, "30", "30"}, {503, "7", "7"}, {503, httpDate, httpDate},
		{429, "private relay", ""}, {429, "-1", ""}, {429, "9999999", ""}, {502, "30", ""},
	} {
		recorder := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
			c.Set(opsAccountIDKey, int64(2))
			c.Header("Retry-After", tc.value)
			c.Header("X-Vendor-Trace", "private")
			c.Data(tc.status, "application/json", []byte(`{"error":{"message":"private"}}`))
		})
		require.Equal(t, tc.status, recorder.Code)
		require.Equal(t, tc.want, recorder.Header().Get("Retry-After"), "%d %s", tc.status, tc.value)
		require.Empty(t, recorder.Header().Get("X-Vendor-Trace"))
	}
}

func TestGatewayClientErrorsKeepTaskResults(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"/v1/videos/abc", `{"status":"failed","error":{"code":"moderation_blocked","message":"blocked"}}`},
		{"/v1/images/batches/b1", `{"id":"b1","status":"failed","fail_count":3,"success_count":7}`},
		{"/v1/images/tasks/t1", `{"id":"t1","object":"image.task","status":"failed","error":{"type":"api_error","message":"failed"}}`},
		{"/v3/contents/generations/tasks/t2", `{"id":"t2","status":"failed","error":{"code":"x","message":"failed"}}`},
	} {
		recorder := runGatewayErrorGuard(t, tc.path, func(c *gin.Context) {
			c.Set(opsAccountIDKey, int64(2))
			c.Header("X-Task", "kept")
			c.Data(http.StatusOK, "application/json", []byte(tc.body))
		})
		require.Equal(t, http.StatusOK, recorder.Code, tc.path)
		require.Equal(t, tc.body, recorder.Body.String())
		require.Equal(t, "kept", recorder.Header().Get("X-Task"))

		recorder = runGatewayErrorGuard(t, tc.path, func(c *gin.Context) {
			c.Data(http.StatusOK, "application/json", []byte(`{"error":{"message":"private"}}`))
		})
		require.Equal(t, http.StatusBadGateway, recorder.Code, "an error envelope is not a task")
		require.NotContains(t, recorder.Body.String(), "private")
	}
}

func TestGatewayClientErrorsKeepFailedResponseShape(t *testing.T) {
	recorder := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json", []byte(`{"id":"resp_1","object":"response","status":"failed","output":[],"error":{"code":"vendor","message":"private"},"usage":{"input_tokens":3}}`))
	})
	require.Equal(t, http.StatusOK, recorder.Code)
	body := recorder.Body.String()
	require.NotContains(t, body, "private")
	require.True(t, strings.HasPrefix(gjson.Get(body, "id").Str, "resp_"))
	require.NotEqual(t, "resp_1", gjson.Get(body, "id").Str)
	require.Equal(t, "failed", gjson.Get(body, "status").Str)
	require.EqualValues(t, 3, gjson.Get(body, "usage.input_tokens").Int())
	require.Equal(t, "server_error", gjson.Get(body, "error.code").Str)
}

func TestGatewayClientErrorsKeepContextOverflow(t *testing.T) {
	for _, message := range []string{"Your input exceeds the context window", "too long, see https://relay.example/quota"} {
		data := fmt.Sprintf(`{"type":"response.failed","sequence_number":7,"response":{"id":"resp_1","status":"failed","error":{"code":"context_length_exceeded","message":%q}}}`, message)
		recorder := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
			c.Header("Content-Type", "text/event-stream")
			_, _ = c.Writer.WriteString(": keepalive\n\nevent: response.failed\ndata: " + data + "\n\n")
		})
		wire := recorder.Body.String()
		require.True(t, strings.HasPrefix(wire, ": keepalive\n\nevent: response.failed\ndata: "), wire)
		event := wire[strings.LastIndex(wire, "data: ")+6:]
		require.Equal(t, "context_length_exceeded", gjson.Get(event, "response.error.code").Str)
		require.True(t, strings.HasPrefix(gjson.Get(event, "response.id").Str, "resp_"))
		require.NotEqual(t, "resp_1", gjson.Get(event, "response.id").Str)
		require.EqualValues(t, 7, gjson.Get(event, "sequence_number").Int())
		require.True(t, gjson.Get(event, "response.created_at").Exists())
		require.NotContains(t, event, "relay")
	}
}

func TestGatewayClientErrorsKeepAnthropicPromptTooLong(t *testing.T) {
	const message = "prompt is too long: 210000 tokens > 200000 maximum"
	for _, tc := range []struct{ body, want string }{
		{`{"type":"error","error":{"type":"invalid_request_error","message":"` + message + `"}}`, message},
		{`{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"x"}}`, "prompt is too long: "},
	} {
		recorder := runGatewayErrorGuard(t, "/v1/messages", func(c *gin.Context) {
			c.Set(opsAccountIDKey, int64(2))
			c.Data(http.StatusBadRequest, "application/json", []byte(tc.body))
		})
		require.Equal(t, http.StatusBadRequest, recorder.Code)
		require.Equal(t, "error", gjson.Get(recorder.Body.String(), "type").Str)
		require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), "error.type").Str)
		require.Contains(t, gjson.Get(recorder.Body.String(), "error.message").Str, tc.want)
	}
}

func TestGatewayClientErrorsKeepLocalRejections(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		status     int
		mark       func(*gin.Context)
	}{
		{"validation", "/v1/responses", 400, func(*gin.Context) {}},
		{"gemini auth", "/v1beta/models", 401, func(*gin.Context) {}},
		{"billing", "/v1/responses", 403, func(*gin.Context) {}},
		{"policy", "/v1/responses", 403, func(c *gin.Context) {
			c.Set(opsAccountIDKey, int64(2))
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		}},
		{"quota after switching", "/v1/responses", 429, func(c *gin.Context) {
			c.Set(opsAccountIDKey, int64(2))
			service.SetOpsUpstreamError(c, 503, "earlier attempt", "")
			markGatewayLocalError(c)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const body = `{"error":{"type":"billing_error","code":"DAILY_LIMIT","message":"Daily quota exhausted"}}`
			recorder := runGatewayErrorGuard(t, tc.path, func(c *gin.Context) {
				tc.mark(c)
				c.Header("Retry-After", "90000")
				c.Data(tc.status, "application/json", []byte(body))
			})
			require.Equal(t, tc.status, recorder.Code)
			require.Equal(t, body, recorder.Body.String())
			require.Equal(t, "90000", recorder.Header().Get("Retry-After"))
		})
	}
}

func TestGatewayClientErrorsPreferEarlierContextOverflow(t *testing.T) {
	recorder := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
		c.Set(opsAccountIDKey, int64(2))
		c.Set(openAIContextExceededKey, true)
		c.Data(http.StatusBadGateway, "application/json", []byte(`{"error":{"message":"private"}}`))
	})
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Equal(t, "context_length_exceeded", gjson.Get(recorder.Body.String(), "error.code").Str)
}

func TestOpsSnapshotNestedErrors(t *testing.T) {
	for _, body := range []string{
		`{"success":false,"data":{"error":{"message":"private-vendor"}}}`,
		`{"data":{"response":{"error":{"message":"private-vendor"}}}}`,
		`{"object":"chat.completion","choices":[{"finish_reason":"error","error":{"message":"private-vendor"}}]}`,
	} {
		for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages"} {
			rr := runGatewayErrorGuard(t, path, func(c *gin.Context) {
				c.Data(200, "application/json", []byte(body))
			})
			require.Equal(t, 502, rr.Code)
			require.NotContains(t, rr.Body.String(), "private-vendor")
		}
	}
}

func TestOpsSnapshotStreamBoundary(t *testing.T) {
	for _, body := range []string{
		"event: private-vendor\nid: private-vendor\nretry: private-vendor\n: private-vendor\ndata: {\ndata: \"error\":{\"message\":\"private-vendor\"}}\n\n",
		"data: private-vendor\n\n",
		"data: \"private-vendor\"\n\n",
		"data: {\"message\":\"private-vendor\",\"code\":\"provider_error\"}\n\n",
		"data: {\"type\":\"response.failed\",\"response\":{\"id\":\"private-vendor\",\"metadata\":\"private-vendor\",\"error\":{\"message\":\"private-vendor\"}}}\n\n",
	} {
		rr := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
			c.Header("Content-Type", "text/event-stream")
			c.Header("X-Provider-Trace", "private-vendor")
			c.Header("Server", "private-vendor")
			c.Writer.Flush()
			for _, b := range []byte(body) {
				_, _ = c.Writer.Write([]byte{b})
			}
		})
		require.NotContains(t, rr.Body.String(), "private-vendor")
		require.Contains(t, rr.Body.String(), "Service temporarily unavailable")
		require.Empty(t, rr.Result().Header.Get("Server"))
		require.Empty(t, rr.Result().Header.Get("X-Provider-Trace"))
	}
}

func TestGatewayClientErrorsStreamIsIncremental(t *testing.T) {
	const first = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"one\"}\n\n"
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	router := gin.New()
	router.POST("/v1/responses", GatewayClientErrors(func(c *gin.Context) { c.Next() }), func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		_, _ = c.Writer.WriteString(first)
		require.Equal(t, first, recorder.Body.String(), "a complete frame must reach the client at once")
		_, _ = c.Writer.WriteString(": keepalive\n\n")
		require.Equal(t, first+": keepalive\n\n", recorder.Body.String())
	})
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
}

func TestGatewayClientErrorsContextOverflowIsAlwaysBadRequest(t *testing.T) {
	for _, status := range []int{400, 413, 429, 500, 502, 503} {
		recorder := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
			c.Set(opsAccountIDKey, int64(2))
			c.Header("Retry-After", "5")
			c.Data(status, "application/json", []byte(`{"error":{"code":"context_length_exceeded","message":"private"}}`))
		})
		require.Equal(t, http.StatusBadRequest, recorder.Code)
		require.Empty(t, recorder.Header().Get("Retry-After"))
		require.Equal(t, "context_length_exceeded", gjson.Get(recorder.Body.String(), "error.code").Str)
	}
}

// Needs service.PublicGatewayError to keep an allow-listed param.
func TestGatewayClientErrorsKeepPublicParam(t *testing.T) {
	recorder := runGatewayErrorGuard(t, "/v1/responses", func(c *gin.Context) {
		c.Set(opsAccountIDKey, int64(2))
		c.Data(http.StatusBadRequest, "application/json", []byte(`{"error":{"type":"invalid_request_error","message":"Unsupported value","param":"reasoning.effort"}}`))
	})
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Equal(t, "reasoning.effort", gjson.Get(recorder.Body.String(), "error.param").Str)
}
