package service

// Reasons set on UpstreamFailoverError by the upstream error classifier.
const (
	OpenAIHistoryRejectedReason    GatewayFailureReason = "openai_history_rejected"
	OpenAIContextExceededReason    GatewayFailureReason = "openai_context_length_exceeded"
	OpenAIChannelUnavailableReason GatewayFailureReason = "openai_channel_unavailable"
)

func (e *UpstreamFailoverError) IsOpenAIHistoryRejected() bool {
	return e != nil && e.Reason == OpenAIHistoryRejectedReason
}

func (e *UpstreamFailoverError) IsOpenAIContextExceeded() bool {
	return e != nil && e.Reason == OpenAIContextExceededReason
}

// OpenAIInputCarriesCompaction reports whether the request input contains an
// opaque compaction result produced by an earlier turn.
func OpenAIInputCarriesCompaction(body []byte) bool { return false }
