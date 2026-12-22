package handler

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	conversationConflictKey    = "conversation_conflict"
	openAIContextExceededKey   = "openai_context_exceeded_seen"
	anthropicPromptTooLongText = "prompt is too long"
)

// anthropicContextMessage gives a context error the wording by which Anthropic
// clients recognise an oversized prompt.
func anthropicContextMessage(message string) string {
	if strings.HasPrefix(message, anthropicPromptTooLongText) {
		return message
	}
	return anthropicPromptTooLongText + ": " + message
}

var openAIContextExceededBody = []byte(`{"error":{"type":"invalid_request_error","code":"context_length_exceeded"}}`)

// openAIChannelSwitch follows the failed attempts of one request (one turn on
// WebSocket) and decides which failure the client finally sees.
type openAIChannelSwitch struct {
	gateway *service.OpenAIGatewayService
	groupID *int64
	log     *zap.Logger

	contextFailure *service.UpstreamFailoverError // first one wins
	historyFailure *service.UpstreamFailoverError
	lastFailure    *service.UpstreamFailoverError

	switches      int
	fromAccountID int64
	toAccountID   int64
	reason        string
}

func newOpenAIChannelSwitch(gateway *service.OpenAIGatewayService, groupID *int64, log *zap.Logger) *openAIChannelSwitch {
	return &openAIChannelSwitch{gateway: gateway, groupID: groupID, log: log}
}

func (s *openAIChannelSwitch) remember(failure *service.UpstreamFailoverError) {
	switch {
	case failure == nil:
	case failure.IsOpenAIContextExceeded():
		if s.contextFailure == nil {
			s.contextFailure = failure
		}
	case failure.IsOpenAIHistoryRejected():
		s.historyFailure = failure
	case s.lastFailure == nil ||
		s.lastFailure.Stage == service.GatewayFailureStageRequestCompatibility ||
		failure.Stage != service.GatewayFailureStageRequestCompatibility:
		s.lastFailure = failure
	}
}

// fail records a failed attempt that is not retried on the same account. It
// reports true when an earlier context-exceeded failure already used the
// single extra channel such a request may try.
func (s *openAIChannelSwitch) fail(c *gin.Context, ctx context.Context, account *service.Account, failure *service.UpstreamFailoverError) bool {
	stop := s.contextFailure != nil
	s.remember(failure)
	s.toAccountID = account.ID
	if s.contextFailure != nil {
		c.Set(openAIContextExceededKey, true)
	}
	s.gateway.NoteOpenAISessionFailover(ctx, s.groupID, account, failure)
	return stop
}

// clientError returns the failure that helps the client most, or nil when no
// attempt failed.
func (s *openAIChannelSwitch) clientError() *service.UpstreamFailoverError {
	switch {
	case s.contextFailure != nil:
		return s.contextFailure
	case s.lastFailure != nil:
		return s.lastFailure
	default:
		return s.historyFailure
	}
}

// unansweredContextFailure returns the context failure to report when a later
// attempt failed without writing anything to the client.
func (s *openAIChannelSwitch) unansweredContextFailure(c *gin.Context, writerSizeBeforeForward int) *service.UpstreamFailoverError {
	if s.contextFailure == nil || failoverClientGone(c) || service.IsResponseCommitted(c) ||
		service.OpenAICompactKeepaliveAdjustedWrittenSize(c) != writerSizeBeforeForward {
		return nil
	}
	return s.contextFailure
}

func (s *openAIChannelSwitch) switched(accountID int64, failure *service.UpstreamFailoverError) {
	s.switches++
	s.reason = string(failure.Reason)
	if s.reason == "" {
		s.reason = "upstream_" + strconv.Itoa(failure.StatusCode)
	}
	if s.switches == 1 {
		s.fromAccountID = accountID
	}
	s.toAccountID = accountID
	s.log.Info("openai.channel_switch",
		zap.Int64("from_account_id", accountID),
		zap.Int("upstream_status", failure.StatusCode),
		zap.String("reason", s.reason),
		zap.Int("switch_count", s.switches),
	)
}

func (s *openAIChannelSwitch) succeed(account *service.Account, result *service.OpenAIForwardResult) {
	s.toAccountID = account.ID
	s.finish(true, result)
}

// finish logs how a request that changed channel ended and starts over, so a
// deferred call after succeed is a no-op.
func (s *openAIChannelSwitch) finish(success bool, result *service.OpenAIForwardResult) {
	if s.switches > 0 {
		var input, cached int
		if result != nil {
			input, cached = result.Usage.InputTokens, result.Usage.CacheReadInputTokens
		}
		s.log.Info("openai.channel_switch_result",
			zap.Bool("success", success),
			zap.Int64("from_account_id", s.fromAccountID),
			zap.Int64("to_account_id", s.toAccountID),
			zap.String("reason", s.reason),
			zap.Int("switches", s.switches),
			zap.Int("input_uncached_tokens", max(input-cached, 0)),
			zap.Int("input_cached_tokens", cached),
		)
	}
	*s = openAIChannelSwitch{gateway: s.gateway, groupID: s.groupID, log: s.log}
}

func withOpenAISessionRoute(ctx context.Context, platform, sessionHash, model, previousResponseID string, body []byte) context.Context {
	ctx = service.WithOpenAIModelStickySession(ctx, platform, sessionHash, model)
	if previousResponseID != "" || service.OpenAIInputCarriesCompaction(body) {
		ctx = service.WithOpenAISessionRoutePinned(ctx)
	}
	return ctx
}

type openAIRequestRefusal struct {
	status                 int
	errType, code, message string
}

// openAIRequestRefusalFor returns the fixed client error for refusals caused
// by the request itself, or nil for every other failure.
func openAIRequestRefusalFor(c *gin.Context, failure *service.UpstreamFailoverError) *openAIRequestRefusal {
	status := http.StatusBadRequest
	var body []byte
	switch {
	case failure.IsOpenAIContextExceeded():
		body = openAIContextExceededBody
	case failure.IsOpenAIHistoryRejected():
		status = http.StatusConflict
		c.Set(conversationConflictKey, true)
		if !service.StopOpenAICompactSSEKeepaliveCommitted(c) && !c.Writer.Written() {
			c.Header("X-Should-Retry", "false")
		}
	default:
		return nil
	}
	service.SetOpsUpstreamError(c, failure.StatusCode,
		service.SanitizeUpstreamErrorMessage(service.ExtractUpstreamErrorMessage(failure.ResponseBody)), "")
	service.MarkOpsRequestScopedError(c, "invalid_request_error")
	public := service.PublicGatewayError(c, status, body)
	return &openAIRequestRefusal{status: status, errType: public.Type, code: public.Code, message: public.Message}
}
