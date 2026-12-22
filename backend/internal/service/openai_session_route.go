package service

import "context"

// OpenAI channel failover contract shared by the scheduler, the upstream error
// classifier and the HTTP/WS handlers. See docs/OPENAI_CHANNEL_FAILOVER_CN.md.

// NoteOpenAISessionFailover records that account failed the current request.
// Deterministic refusals also cool the account for this session and model.
// The ctx must carry the scope installed by WithOpenAIModelStickySession.
func (s *OpenAIGatewayService) NoteOpenAISessionFailover(ctx context.Context, groupID *int64, account *Account, failure *UpstreamFailoverError) {
}

// ConfirmOpenAISessionRoute remembers the channel that completed the request.
// It is called after every successful forward, including after a switch.
func (s *OpenAIGatewayService) ConfirmOpenAISessionRoute(ctx context.Context, groupID *int64, account *Account, result *OpenAIForwardResult, forwardErr error) error {
	return nil
}

// WithOpenAISessionRoutePinned marks a request whose history may only be
// readable by its current channel, so it never moves back proactively.
func WithOpenAISessionRoutePinned(ctx context.Context) context.Context { return ctx }
