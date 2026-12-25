package service

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const opsIsolatedUpgradeKey = "ops_openai_isolated_upgrade"
const opsOpenAIAttemptKey = "ops_openai_attempt"

// One per upstream send. Stream snapshots share the attempt only while
// synchronous request processing is in progress. The Ops queue freezes a copy.
type OpsOpenAIAttempt struct {
	ToolTransform       string `json:"tool_transform,omitempty"`
	accountID           int64
	snapshot            *OpsErrorSnapshot
	provisionalSnapshot bool
	snapshotStatus      int
	responseHeaders     map[string]string
	pendingRelaySeen    bool
	reason              GatewayFailureReason
	scope               GatewayFailureScope
	stage               GatewayFailureStage
	Turn                int    `json:"turn"`
	Number              int    `json:"number"`
	Model               string `json:"model,omitempty"`
	Execution           string `json:"execution,omitempty"`
	Health              string `json:"health,omitempty"`
	Rule                string `json:"rule,omitempty"`
	RetryAfterMS        int64  `json:"retry_after_ms,omitempty"`
	RetryAfterSource    string `json:"retry_after_source,omitempty"`
	Action              string `json:"action,omitempty"`
	Outcome             string `json:"outcome,omitempty"`
	FinalAccountID      int64  `json:"final_account_id,omitempty"`
	Sends               int    `json:"sends,omitempty"`
	Output              bool   `json:"output_observed,omitempty"`
}

func currentOpsOpenAIAttempt(c *gin.Context) *OpsOpenAIAttempt {
	if c == nil {
		return nil
	}
	value, _ := c.Get(opsOpenAIAttemptKey)
	a, _ := value.(*OpsOpenAIAttempt)
	return a
}

func beginOpsOpenAIAttempt(c *gin.Context, account *Account, model string) *OpsOpenAIAttempt {
	if c == nil || account == nil || !account.IsOpenAI() {
		return nil
	}
	a := &OpsOpenAIAttempt{
		accountID: account.ID, Turn: max(1, c.GetInt(OpsStreamTurnKey)), Number: 1,
		Model: truncateString(strings.TrimSpace(model), 128), Health: "unknown",
	}
	if prev := currentOpsOpenAIAttempt(c); prev != nil && prev.Turn == a.Turn {
		prev.ensureSnapshotEvent(c)
		a.Number = prev.Number + 1
		prev.Action = "switch"
		if prev.accountID == account.ID {
			prev.Action = "retry_same"
		}
		prev.Outcome = ""
		prev.FinalAccountID = 0
		prev.Sends = 0
	}
	c.Set(opsOpenAIAttemptKey, a)
	return a
}

func (a *OpsOpenAIAttempt) classifyRelay(account *Account, status int, headers http.Header, body []byte) {
	reason := isolatedRelayReason(account, status, body)
	if reason == "" {
		return
	}
	a.reason = reason
	a.scope = GatewayFailureScopeRequest
	a.Health = "skipped"
	a.Rule = "request"
	if reason == OpenAIRouteCircuitOpenReason {
		delay, source := relayRetryAfter(headers, body)
		a.RetryAfterMS = delay.Milliseconds()
		a.RetryAfterSource = source
	}
}

// A provisional error is not a rejection proof. Even a later, different
// terminal must not make this attempt eligible for replay.
func markProvisionalRelayError(c *gin.Context) {
	if a := currentOpsOpenAIAttempt(c); a != nil {
		a.pendingRelaySeen = true
	}
}

func sawProvisionalRelayError(c *gin.Context) bool {
	a := currentOpsOpenAIAttempt(c)
	return a != nil && a.pendingRelaySeen
}

// A later terminal may supersede the provisional reason. Keep its text
// out of every Ops snapshot without attributing the first error to it.
func (a *OpsOpenAIAttempt) safeRelayMessage() string {
	if a == nil {
		return ""
	}
	if a.reason.isolatesRelayAttempt() {
		return string(a.reason)
	}
	if a.pendingRelaySeen || a.snapshot != nil {
		return "upstream_error"
	}
	return ""
}

func IsolatedOpenAIAttempt(c *gin.Context) bool {
	a := currentOpsOpenAIAttempt(c)
	return c != nil && c.GetBool(opsIsolatedUpgradeKey) || a != nil && a.reason.isolatesRelayAttempt()
}

func (p *openAIPurchase) finishOpsAttempt(failure *UpstreamFailoverError, result *OpenAIForwardResult, err error) {
	a := p.attempt
	a.Execution = string(p.state)
	a.Output = p.meter.visibleBytes() > 0 || p.meter.outputEvent
	if failure != nil {
		a.stage = failure.Stage
		if failure.Reason != "" {
			a.reason = failure.Reason
		}
		if failure.Scope != "" {
			a.scope = failure.Scope
		}
		if !failure.ShouldReportAccountScheduleFailure() {
			a.Health = "skipped"
		}
		if failure.operatorRule {
			a.Rule = "operator"
		}
		if failure.RetryAfterSource != "" {
			a.RetryAfterMS = failure.UpstreamRetryAfter.Milliseconds()
			a.RetryAfterSource = failure.RetryAfterSource
		}
	}
	if a.Action == "" {
		a.Action = "stop"
	}
	if p.c == nil {
		return
	}
	a.ensureSnapshotEvent(p.c)
	events, _ := p.c.Value(OpsUpstreamErrorsKey).([]*OpsUpstreamErrorEvent)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i] == nil || events[i].Attempt == nil {
			continue
		}
		last := events[i].Attempt
		if last.Turn != a.Turn {
			return
		}
		last.Sends = a.Number
		last.FinalAccountID = a.accountID
		switch {
		case result != nil && result.ClientDisconnect || p.c.Request != nil && p.c.Request.Context().Err() != nil:
			last.Outcome = "canceled"
		case err == nil && result != nil && result.SucceededForScheduling():
			last.Outcome = "success"
		case p.state == openAIUnknown:
			last.Outcome = "unknown"
		default:
			last.Outcome = "failed"
		}
		return
	}
}

func (ev *OpsUpstreamErrorEvent) freezeAttempt() {
	ev.ShapeStatus = opsEnum(ev.ShapeStatus, "ok", "disabled", "changed", "busy", "size", "timeout", "id_limit", "pair_limit", "item_limit", "invalid", "depth", "unsampled")
	if ev.ShapeStatus != "ok" {
		ev.Structure = nil
	} else {
		if ev.Structure != nil {
			ev.Structure = ev.Structure.Snapshot()
		}
		if ev.Structure == nil {
			ev.ShapeStatus = "invalid"
		}
	}
	if ev.Attempt == nil {
		return
	}
	a := *ev.Attempt
	if a.snapshot != nil {
		ev.Snapshot = a.snapshot
		ev.Message = a.safeRelayMessage()
		ev.Detail, ev.UpstreamResponseBody = "", ""
		ev.UpstreamRequestID = a.snapshot.Headers["X-Request-Id"]
	}
	a.snapshot, a.responseHeaders = nil, nil
	ev.Attempt = &a
	if a.reason != "" {
		ev.Reason = string(a.reason)
	}
	if a.scope != "" {
		ev.Scope = string(a.scope)
	}
	if a.stage != "" {
		ev.Stage = string(a.stage)
	} else if ev.Stage == "" {
		ev.Stage = string(GatewayFailureStageInference)
	}
	a.Model = truncateString(strings.TrimSpace(a.Model), 128)
	a.Number = max(0, a.Number)
	a.Turn = max(0, a.Turn)
	if a.FinalAccountID < 0 {
		a.FinalAccountID = 0
	}
	a.Sends = max(0, a.Sends)
	if a.RetryAfterMS < 0 {
		a.RetryAfterMS = 0
	}
	a.ToolTransform = opsEnum(a.ToolTransform, "checked", "rewritten")
	a.Execution = opsEnum(a.Execution, "accepted", "rejected", "not_sent", "unknown")
	a.Health = opsEnum(a.Health, "unknown", "skipped", "counted", "tripped", "write_failed")
	a.Rule = opsEnum(a.Rule, "request", "operator")
	a.RetryAfterSource = opsEnum(a.RetryAfterSource, "header", "body_header", "error.retry_after", "response.error.retry_after", "retry_after")
	a.Action = opsEnum(a.Action, "switch", "retry_same", "stop")
	a.Outcome = opsEnum(a.Outcome, "success", "failed", "canceled", "unknown")
}

func opsEnum(value string, allowed ...string) string {
	for _, v := range allowed {
		if v == value {
			return value
		}
	}
	return ""
}

// The breaker runs synchronously after the purchase guard, before Ops enqueues
// the request. Never keep a pointer back to the request or the error body.
func (e *UpstreamFailoverError) recordHealth(state string) {
	if e != nil && e.attempt != nil {
		e.attempt.Health = state
	}
}
