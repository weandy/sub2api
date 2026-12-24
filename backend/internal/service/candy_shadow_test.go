package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCandyShadowCandidateProjection(t *testing.T) {
	account := &Account{ID: 42, Concurrency: 7, UpdatedAt: time.Now()}
	load := &AccountLoadInfo{AccountID: 42, CurrentConcurrency: 3, WaitingCount: 1}
	scored := scoredShadowOrder([]openAIAccountCandidateScore{{account: account, loadInfo: load, loadKnown: true}})
	legacy := legacyShadowOrder([]*Account{account}, map[int64]*AccountLoadInfo{42: load})
	require.Equal(t, scored.Candidates, legacy.Candidates)
	require.True(t, legacy.Candidates[0].Known)
	require.False(t, legacyShadowOrder([]*Account{account}, nil).Candidates[0].Known)
	require.False(t, scoredShadowOrder([]openAIAccountCandidateScore{{account: account, loadInfo: load}}).Candidates[0].Known)
	account.ID = 73
	load.WaitingCount = 9
	require.EqualValues(t, 42, scored.Candidates[0].Account)
	require.Equal(t, 1, legacy.Candidates[0].Waiting)
}

func TestCandyShadowStrongOwnership(t *testing.T) {
	ctx := context.Background()
	for _, raw := range []string{
		`{"previous_response_id":"previous","input":"x"}`,
		`{"input":[{"type":"function_call_output"}]}`,
		`{"input":[{"type":"reasoning","encrypted_content":"x"}]}`,
		`{"input":[{"role":"user","content":[{"type":"input_image"}]}]}`,
		`{"conversation":"bound","input":"x"}`,
		`{"input":"x","store":true}`,
	} {
		require.True(t, shadowBound(ctx, []byte(raw), "responses"))
	}
	for _, raw := range []string{
		`{"messages":[{"role":"assistant","function_call":{},"content":"x"}]}`,
		`{"messages":[{"role":"tool","content":"x"}]}`,
		`{"messages":[{"role":"user","content":"x"}],"tools":[]}`,
	} {
		require.True(t, shadowBound(ctx, []byte(raw), "chat"))
	}
	require.False(t, shadowBound(ctx, []byte(`{"input":"x"}`), "responses"))
	require.False(t, shadowBound(ctx, []byte(`{"messages":[{"role":"user","content":"x"}]}`), "chat"))
	pinned := context.WithValue(ctx, openAIModelStickyKey{}, &openAISessionRoute{pinned: true})
	require.True(t, shadowBound(pinned, []byte(`{"input":"x"}`), "responses"))
}
