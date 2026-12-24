package service

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func shadowCandidate(account *Account, load *AccountLoadInfo) candy.ShadowCandidate {
	c := candy.ShadowCandidate{Account: account.ID, Capacity: account.Concurrency, Updated: account.UpdatedAt}
	if load != nil && load.AccountID == account.ID {
		c.Known, c.Used, c.Waiting = true, load.CurrentConcurrency, load.WaitingCount
	}
	return c
}

func scoredShadowOrder(order []openAIAccountCandidateScore) *candy.ShadowOrder {
	out := &candy.ShadowOrder{Path: "scored", Remaining: len(order)}
	for _, item := range order[:min(len(order), candy.MaxShadowCandidates)] {
		if item.account == nil {
			continue
		}
		var load *AccountLoadInfo
		if item.loadKnown {
			load = item.loadInfo
		}
		out.Candidates = append(out.Candidates, shadowCandidate(item.account, load))
	}
	return out
}

func legacyShadowOrder(order []*Account, loads map[int64]*AccountLoadInfo) *candy.ShadowOrder {
	out := &candy.ShadowOrder{Path: "legacy", Remaining: len(order)}
	for _, acc := range order[:min(len(order), candy.MaxShadowCandidates)] {
		if acc != nil {
			out.Candidates = append(out.Candidates, shadowCandidate(acc, loads[acc.ID]))
		}
	}
	return out
}

type CandyTurn struct {
	attempt             *candy.ShadowAttempt
	entry, model, block string
}

func shadowBound(ctx context.Context, body []byte, entry string) bool {
	if openAIStatefulRequest(ctx) {
		return true
	}
	if route := openAISessionRouteFromContext(ctx); route != nil {
		route.mu.Lock()
		bound := route.pinned || route.binding != 0 || route.inherited || route.spillover
		route.mu.Unlock()
		if bound {
			return true
		}
	}
	// Only inspect the structure of sampled, bounded text requests.
	request := parseRawJSONView(body)
	if request.Get("store").Bool() {
		return true
	}
	for _, key := range []string{"previous_response_id", "conversation", "tools", "functions", "function_call", "tool_choice", "context_management", "modalities", "prompt"} {
		if request.Get(key).Exists() {
			return true
		}
	}
	items := request.Get("input")
	if entry == "chat" {
		items = request.Get("messages")
	}
	if entry == "responses" && items.Type == gjson.String {
		return false
	}
	if !items.IsArray() {
		return true
	}
	bound := false
	items.ForEach(func(_, item gjson.Result) bool {
		kind := item.Get("type").String()
		role := item.Get("role").String()
		bound = kind != "" && kind != "message" || role == "tool" || role == "function" ||
			item.Get("function_call").Exists() || item.Get("tool_calls").Exists() || item.Get("encrypted_content").Exists()
		content := item.Get("content")
		if content.IsArray() {
			content.ForEach(func(_, part gjson.Result) bool {
				partType := part.Get("type").String()
				if partType != "text" && partType != "input_text" && partType != "output_text" {
					bound = true
				}
				return !bound
			})
		} else if content.Type != gjson.String {
			bound = true
		}
		return !bound
	})
	return bound
}

func (s *OpenAIGatewayService) BeginCandyShadow(ctx context.Context, selection *AccountSelectionResult, decision OpenAIAccountScheduleDecision, group *int64, model, entry string, body []byte, special bool, userAgent string) *CandyTurn {
	if s.candyShadow == nil || selection == nil || selection.Account == nil || group == nil || strings.HasPrefix(strings.ToLower(userAgent), "upstream-ops") {
		return nil
	}
	acc := selection.Account
	var order candy.ShadowOrder
	if selection.shadowOrder != nil && entry != "ws" {
		order = *selection.shadowOrder
	}
	a := s.candyShadow.Begin(acc.ID, *group, acc.UpdatedAt, model, entry, order)
	if a == nil {
		return nil
	}
	turn := &CandyTurn{attempt: a, entry: entry, model: model}
	switch {
	case entry == "ws":
		turn.block = "websocket"
	case decision.StickyPreviousHit || decision.Layer == openAIAccountScheduleLayerGuardianParent:
		turn.block = "bound"
	case decision.StickySessionHit || selection.stickySessionHit || selection.stickyInitialAccountID != 0:
		turn.block = "sticky"
	case selection.WaitPlan != nil || !selection.Acquired:
		turn.block = "wait"
	case special || selection.OpenCodeGoBorrowed || len(body) > 256<<10:
		turn.block = "special"
	case shadowBound(ctx, body, entry):
		turn.block = "bound"
	}
	return turn
}

func (t *CandyTurn) FinishWS(model string, result *OpenAIForwardResult) {
	if t == nil {
		return
	}
	t.attempt.SetTurnModel(model)
	effort := ""
	if result != nil && result.ReasoningEffort != nil {
		effort = *result.ReasoningEffort
	}
	t.attempt.Submit("responses", effort, "", "websocket")
}

func (t *CandyTurn) Finish(c *gin.Context, result *OpenAIForwardResult, forwardErr error) {
	if t == nil {
		return
	}
	var protocol, effort, mapped string
	if result != nil {
		endpoint := result.UpstreamEndpoint
		if endpoint == "" {
			endpoint = GetActualOpenAIUpstreamEndpoint(c)
		}
		switch endpoint {
		case "/v1/responses":
			protocol = "responses"
		case "/v1/chat/completions":
			protocol = "chat"
		}
		if result.ReasoningEffort != nil {
			effort = *result.ReasoningEffort
		}
		mapped = result.UpstreamModel
		if mapped == "" {
			mapped = t.model
		}
	}
	if t.block == "" {
		switch {
		case forwardErr != nil || result == nil || result.ClientDisconnect || !result.SucceededForScheduling():
			t.block = "failed"
		case protocol != t.entry || effort == "" || result.UpstreamResponseModelConflict || len(result.TurnUsages) > 1:
			t.block = "protocol"
		}
	}
	t.attempt.Submit(protocol, effort, mapped, t.block)
}
