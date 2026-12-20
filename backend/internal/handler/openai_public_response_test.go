package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIPublicFailoverExhausted(t *testing.T) {
	for _, reason := range []service.GatewayFailureReason{service.OpenAIHTTPContinuationUnsupportedReason, service.OpenAIAlphaSearchRejectedReason, service.OpenAIImagesInsufficientBalanceReason, ""} {
		for _, started := range []bool{false, true} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			h := &OpenAIGatewayHandler{gatewayService: &service.OpenAIGatewayService{}}
			h.handleFailoverExhausted(c, &service.UpstreamFailoverError{
				StatusCode: 400, Reason: reason, ClientMessage: "API-key account relay.example",
				ResponseBody: []byte(`{"error":{"code":"model_not_found","message":"渠道 relay.example"}}`),
			}, started)
			require.Contains(t, w.Body.String(), `"error"`)
			require.NotRegexp(t, "API-key|relay|渠道|model_not_found|balance", w.Body.String())
		}
	}
}
