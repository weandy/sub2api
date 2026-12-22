package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
