package service

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const relayErrorBody = `{"error":{"type":"new_api_error","code":"one_api_error","param":"channel_83","message":"余额不足 relay.example 分组 83","extra":"private"},"usage":{}}`

func TestOpenAIPublicErrors(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, body := range []string{
		relayErrorBody,
		`{"error":{"type":"invalid_request_error","code":"invalid_value","param":"input","message":"无可用渠道 relay.example"}}`,
		`{"error":{"type":"invalid_request_error","code":"private","param":"channel_83","message":"bad request"}}`,
		`{"error":{"code":"cyber_policy","message":"relay.example","details":"private"}}`,
	} {
		for _, path := range []string{"native", "compat", "passthrough"} {
			t.Run(path, func(t *testing.T) {
				c, w := newOpenAIUpstreamErrorTestContext(t)
				resp := newOpenAIUpstreamErrorResponse(400, body)
				account := newOpenAIUpstreamErrorTestAccount()
				var err error
				switch path {
				case "native":
					_, err = svc.handleErrorResponse(context.Background(), resp, c, account, nil)
				case "compat":
					_, err = svc.handleCompatErrorResponse(resp, c, account, writeChatCompletionsError)
				case "passthrough":
					err = svc.handleErrorResponsePassthrough(context.Background(), resp, c, account, nil, []byte(body))
				}
				require.Error(t, err)
				require.Equal(t, 400, w.Code)
				require.NotEmpty(t, gjson.Get(w.Body.String(), "error.message").String())
				require.NotRegexp(t, "relay|余额|渠道|private|new_api|one_api|channel_83|invalid_value", w.Body.String())
				if strings.Contains(body, "cyber_policy") {
					require.Contains(t, GetOpsCyberPolicy(c).Body, "private")
				}
			})
		}
	}
	for _, code := range []string{"context_length_exceeded", "content_policy_violation", "invalid_value"} {
		c, w := newOpenAIUpstreamErrorTestContext(t)
		body := `{"error":{"type":"invalid_request_error","code":"` + code + `","param":"input","message":"Invalid input"}}`
		writeOpenAIUpstreamClientError(c, 400, []byte(body), "Invalid input")
		require.Equal(t, code, gjson.Get(w.Body.String(), "error.code").String())
		require.Equal(t, "input", gjson.Get(w.Body.String(), "error.param").String())
	}
}

func TestOpenAIPublicRuleFallback(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		c, _ := newOpenAIUpstreamErrorTestContext(t)
		rule := newNonFailoverPassthroughRule(400, "relay.example", 400, "")
		rule.CustomMessage = nil
		rule.PassthroughBody = passthrough
		rules := &ErrorPassthroughService{}
		rules.setLocalCache([]*model.ErrorPassthroughRule{rule})
		BindErrorPassthroughService(c, rules)
		for _, platform := range []string{PlatformOpenAI, PlatformGrok, PlatformZhipu} {
			_, _, msg, matched := applyErrorPassthroughRule(c, platform, 400, []byte(relayErrorBody), 502, "upstream_error", "Request failed")
			require.True(t, matched)
			require.NotEmpty(t, msg)
			require.NotContains(t, msg, "relay.example")
		}
	}
}

func TestOpenAIPublicStreamErrors(t *testing.T) {
	for _, kind := range []string{"response.failed", "error"} {
		payload := []byte(`{"type":"` + kind + `","message":"relay.example","response":` + relayErrorBody + `}`)
		clean, changed := sanitizeOpenAIResponseFailedEventForClient(payload, kind, true)
		require.True(t, changed)
		require.NotRegexp(t, "relay|余额|private|new_api|one_api|channel_83", string(clean))
		require.NotRegexp(t, "relay|余额|private|new_api|one_api|channel_83", buildOpenAIResponseFailedSSE("resp_x", "public", 1, payload, "relay.example"))
	}
}

func TestOpenAIPublicResponseJSON(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, path := range []string{"native", "passthrough", "raw"} {
		for _, body := range []string{relayErrorBody, `{"model":"vendor-snapshot","instructions":"private","usage":{"input_tokens":1},"output":[]}`} {
			t.Run(path, func(t *testing.T) {
				c, w := newOpenAIUpstreamErrorTestContext(t)
				rememberOpenAIResponsesClientInstructions(c, []byte(`{"model":"public"}`))
				resp := newOpenAIUpstreamErrorResponse(200, body)
				account := newOpenAIUpstreamErrorTestAccount()
				var err error
				switch path {
				case "native":
					_, err = svc.handleNonStreamingResponse(context.Background(), resp, c, account, "public", "public")
				case "passthrough":
					_, err = svc.handleNonStreamingResponsePassthrough(context.Background(), resp, c, account, "public", "public")
				case "raw":
					_, err = svc.bufferRawChatCompletions(c, resp, account, "public", "public", "public", nil, nil, time.Now())
				}
				if body == relayErrorBody {
					require.Error(t, err)
					require.Equal(t, http.StatusBadGateway, w.Code)
					require.NotEmpty(t, gjson.Get(w.Body.String(), "error.message").String())
				} else {
					require.NoError(t, err)
					require.Equal(t, "public", gjson.Get(w.Body.String(), "model").String())
					require.Equal(t, "vendor-snapshot", observedUpstreamResponseModel(c))
				}
				require.NotRegexp(t, "relay|余额|private|new_api|one_api|channel_83|vendor-snapshot", w.Body.String())
			})
		}
	}
}

func TestOpenAIPublicModelBeforeChannelMapping(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	c, w := newOpenAIUpstreamErrorTestContext(t)
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Model, "client-model"))
	resp := newOpenAIUpstreamErrorResponse(200, `{"model":"provider-snapshot","usage":{"input_tokens":1},"output":[]}`)
	_, err := svc.handleNonStreamingResponse(context.Background(), resp, c, newOpenAIUpstreamErrorTestAccount(), "channel-model", "mapped-model")
	require.NoError(t, err)
	require.Equal(t, "client-model", gjson.Get(w.Body.String(), "model").String())
	require.Equal(t, "provider-snapshot", observedUpstreamResponseModel(c))
}

func TestOpenAIPublicStreams(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, path := range []string{"native", "passthrough", "raw"} {
		t.Run(path, func(t *testing.T) {
			c, w := newOpenAIUpstreamErrorTestContext(t)
			rememberOpenAIResponsesClientInstructions(c, []byte(`{"model":"public"}`))
			w.Header().Set("X-Request-ID", "local")
			body := ": relay.example\n\ndata: " + `{"type":"response.completed","response":{"id":"resp_1","model":"vendor-snapshot","instructions":"private","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"
			if path == "raw" {
				body = ": relay.example\n\ndata: " + `{"model":"vendor-snapshot","choices":[{"delta":{"content":"hello"}}]}` + "\n\ndata: " + relayErrorBody + "\n\ndata: [DONE]\n\n"
			}
			resp := newOpenAIUpstreamErrorResponse(200, body)
			resp.Header.Set("X-Request-ID", "upstream")
			resp.Header.Set("X-Codex-Turn-State", "private")
			resp.Header.Set("X-Codex-Primary-Used-Percent", "42")
			account := newOpenAIUpstreamErrorTestAccount()
			switch path {
			case "native":
				_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "public", "public")
				require.NoError(t, err)
			case "passthrough":
				_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "public", "public")
				require.NoError(t, err)
			case "raw":
				_, err := svc.streamRawChatCompletions(c, resp, account, "public", "public", "public", nil, nil, time.Now(), 1)
				require.Error(t, err)
				require.Contains(t, w.Body.String(), `"error"`)
			}
			require.Contains(t, w.Body.String(), `"model":"public"`)
			require.Equal(t, "vendor-snapshot", observedUpstreamResponseModel(c))
			require.NotRegexp(t, "relay|余额|private|new_api|one_api|channel_83|vendor-snapshot", w.Body.String())
			require.Equal(t, []string{"local"}, w.Result().Header.Values("X-Request-ID"))
			require.Empty(t, w.Result().Header.Get("X-Codex-Turn-State"))
			require.Empty(t, w.Result().Header.Get("X-Codex-Primary-Used-Percent"))
		})
	}
}

func TestOpenAIPublicUnexpectedErrorFrames(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, frame := range []string{
		relayErrorBody,
		"event: error\ndata: relay.example",
		"data: " + `{"type":"error","code":"new_api_error","message":"relay.example"}`,
	} {
		c, w := newOpenAIUpstreamErrorTestContext(t)
		resp := newOpenAIUpstreamErrorResponse(200, frame+"\n\n")
		_, err := svc.streamRawChatCompletions(c, resp, newOpenAIUpstreamErrorTestAccount(), "public", "public", "public", nil, nil, time.Now(), 1)
		require.Error(t, err)
		require.Contains(t, w.Body.String(), openAIServiceErrorMessage)
		require.NotRegexp(t, "relay|余额|new_api|one_api|channel_83", w.Body.String())
		require.Equal(t, 1, strings.Count(w.Body.String(), "[DONE]"))
	}
}

func TestOpenAIPublicChatFallbackErrorJSON(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	c, w := newOpenAIUpstreamErrorTestContext(t)
	resp := newOpenAIUpstreamErrorResponse(200, relayErrorBody)
	_, _, err := svc.readCCUpstreamJSONResponse(c, resp, newOpenAIUpstreamErrorTestAccount(), "public", writeOpenAIResponsesFallbackError)
	require.Error(t, err)
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Contains(t, w.Body.String(), openAIServiceErrorMessage)
	require.NotContains(t, w.Body.String(), "relay.example")
}

func TestOpenAIPublicImageErrors(t *testing.T) {
	c, w := newOpenAIUpstreamErrorTestContext(t)
	upstream := openAIImagesUpstreamErrorFromHTTP(400, nil, []byte(relayErrorBody))
	require.True(t, writeOpenAIImagesUpstreamErrorResponse(c, upstream))
	require.NotRegexp(t, "relay|余额|new_api|one_api|channel_83", w.Body.String())
	require.NotRegexp(t, "relay|余额|new_api|one_api|channel_83", string(buildOpenAIImagesStreamErrorBodyFromUpstream(upstream)))
	require.Contains(t, upstream.Message, "relay.example")
}

func TestOpenAIPublicWSFrame(t *testing.T) {
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	rememberOpenAIResponsesClientInstructions(c, []byte(`{"instructions":"client"}`))
	message := []byte(`{"type":"response.completed","response":{"model":"vendor","instructions":"private","output":[{"text":"vendor"}]}}`)
	out := publicOpenAIWSEvent(c, message, "response.completed", "public")
	require.Equal(t, "public", gjson.GetBytes(out, "response.model").String())
	require.Equal(t, "client", gjson.GetBytes(out, "response.instructions").String())
	require.Equal(t, "vendor", gjson.GetBytes(out, "response.output.0.text").String())
	require.Contains(t, string(message), "private")
}
