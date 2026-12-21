package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountCacheReadBillingMultiplier(t *testing.T) {
	tests := []struct {
		name    string
		account *Account
		want    float64
	}{
		{name: "nil account defaults to 1", account: nil, want: 1.0},
		{name: "nil extra defaults to 1", account: &Account{Type: AccountTypeOAuth}, want: 1.0},
		{name: "unset defaults to 1", account: &Account{Type: AccountTypeAPIKey, Extra: map[string]any{}}, want: 1.0},
		{name: "float64 2.0", account: &Account{Type: AccountTypeOAuth, Extra: map[string]any{CacheReadBillingMultiplierExtraKey: 2.0}}, want: 2.0},
		{name: "int 2", account: &Account{Type: AccountTypeOAuth, Extra: map[string]any{CacheReadBillingMultiplierExtraKey: 2}}, want: 2.0},
		{name: "json.Number 1.5", account: &Account{Type: AccountTypeOAuth, Extra: map[string]any{CacheReadBillingMultiplierExtraKey: json.Number("1.5")}}, want: 1.5},
		{name: "zero falls back to 1", account: &Account{Type: AccountTypeOAuth, Extra: map[string]any{CacheReadBillingMultiplierExtraKey: 0.0}}, want: 1.0},
		{name: "negative falls back to 1", account: &Account{Type: AccountTypeOAuth, Extra: map[string]any{CacheReadBillingMultiplierExtraKey: -2.0}}, want: 1.0},
		{name: "string falls back to 1", account: &Account{Type: AccountTypeOAuth, Extra: map[string]any{CacheReadBillingMultiplierExtraKey: "2"}}, want: 1.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.InDelta(t, tt.want, tt.account.CacheReadBillingMultiplier(), 1e-9)
		})
	}
}

func TestNormalizeCacheReadBillingMultiplierExtra(t *testing.T) {
	extra, err := normalizeCacheReadBillingMultiplierExtra(map[string]any{CacheReadBillingMultiplierExtraKey: 2.0})
	require.NoError(t, err)
	require.Equal(t, 2.0, extra[CacheReadBillingMultiplierExtraKey])

	// 1.0 and nil are normalized away to keep Extra clean.
	extra, err = normalizeCacheReadBillingMultiplierExtra(map[string]any{CacheReadBillingMultiplierExtraKey: 1.0})
	require.NoError(t, err)
	_, exists := extra[CacheReadBillingMultiplierExtraKey]
	require.False(t, exists)

	extra, err = normalizeCacheReadBillingMultiplierExtra(map[string]any{CacheReadBillingMultiplierExtraKey: nil})
	require.NoError(t, err)
	_, exists = extra[CacheReadBillingMultiplierExtraKey]
	require.False(t, exists)

	// Invalid values are rejected.
	for _, bad := range []any{0.0, -1.0, 101.0, "2", true} {
		_, err := normalizeCacheReadBillingMultiplierExtra(map[string]any{CacheReadBillingMultiplierExtraKey: bad})
		require.Error(t, err, "expected error for %#v", bad)
	}
}

func TestBillingService_CacheReadMultiplier(t *testing.T) {
	bs := NewBillingService(nil, &PricingService{})
	tokens := UsageTokens{
		InputTokens:         10_000,
		CacheReadTokens:     100_000,
		CacheCreationTokens: 5_000,
		OutputTokens:        2_000,
	}

	base, err := bs.CalculateCostUnified(CostInput{
		Ctx:            context.Background(),
		Model:          "claude-sonnet-4",
		Tokens:         tokens,
		RateMultiplier: 1.0,
	})
	require.NoError(t, err)
	require.Greater(t, base.CacheReadCost, 0.0)

	// OAuth account configured with 2x cache-read billing multiplier.
	oauth2x, err := bs.CalculateCostUnified(CostInput{
		Ctx:                 context.Background(),
		Model:               "claude-sonnet-4",
		Tokens:              tokens,
		RateMultiplier:      1.0,
		CacheReadMultiplier: 2.0,
	})
	require.NoError(t, err)
	require.InDelta(t, base.InputCost, oauth2x.InputCost, 1e-12)
	require.InDelta(t, base.OutputCost, oauth2x.OutputCost, 1e-12)
	require.InDelta(t, base.CacheCreationCost, oauth2x.CacheCreationCost, 1e-12)
	require.InDelta(t, base.CacheReadCost*2.0, oauth2x.CacheReadCost, 1e-12)
	require.InDelta(t, base.TotalCost+base.CacheReadCost, oauth2x.TotalCost, 1e-12)
	require.InDelta(t, oauth2x.TotalCost, oauth2x.ActualCost, 1e-12)

	// CalculateTokenCostForRequest (used by Claude / Gemini / Antigravity gateway) must also apply CacheReadMultiplier even without Resolver/Group.
	viaReq, err := bs.CalculateTokenCostForRequest(TokenCostRequest{
		Ctx:                 context.Background(),
		Model:               "claude-sonnet-4",
		Tokens:              tokens,
		RateMultiplier:      1.0,
		CacheReadMultiplier: 2.0,
	})
	require.NoError(t, err)
	require.InDelta(t, oauth2x.CacheReadCost, viaReq.CacheReadCost, 1e-12)
	require.InDelta(t, oauth2x.ActualCost, viaReq.ActualCost, 1e-12)
}

func TestBillingService_CacheReadMultiplier_LongContextTakesMaxNoDoubleStack(t *testing.T) {
	ps := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-5.4": {
				InputCostPerToken:              2.5e-6,
				OutputCostPerToken:             15e-6,
				CacheReadInputTokenCost:        0.25e-6,
				LongContextInputTokenThreshold:  272_000,
				LongContextInputCostMultiplier:  2.0,
				LongContextOutputCostMultiplier: 1.5,
			},
		},
	}
	bs := NewBillingService(nil, ps)
	longTokens := UsageTokens{
		InputTokens:     50_000,
		CacheReadTokens: 250_000, // total = 300,000 > 272,000 threshold
		OutputTokens:    1_000,
	}
	enabled := true

	lcOnly, err := bs.CalculateCostUnified(CostInput{
		Ctx:                       context.Background(),
		Model:                     "gpt-5.4",
		Tokens:                    longTokens,
		RateMultiplier:            1.0,
		LongContextBillingEnabled: &enabled,
	})
	require.NoError(t, err)
	require.True(t, lcOnly.LongContextBillingApplied)

	// Long context is 2x input/cache_read; account cache_read multiplier is also 2x -> max(2, 2) = 2x, NOT 4x.
	lcAnd2x, err := bs.CalculateCostUnified(CostInput{
		Ctx:                       context.Background(),
		Model:                     "gpt-5.4",
		Tokens:                    longTokens,
		RateMultiplier:            1.0,
		LongContextBillingEnabled: &enabled,
		CacheReadMultiplier:       2.0,
	})
	require.NoError(t, err)
	require.InDelta(t, lcOnly.CacheReadCost, lcAnd2x.CacheReadCost, 1e-12)
	require.InDelta(t, lcOnly.ActualCost, lcAnd2x.ActualCost, 1e-12)

	// If account cache_read multiplier is 3x (> 2x long context), max(2, 3) = 3x applies.
	lcAnd3x, err := bs.CalculateCostUnified(CostInput{
		Ctx:                       context.Background(),
		Model:                     "gpt-5.4",
		Tokens:                    longTokens,
		RateMultiplier:            1.0,
		LongContextBillingEnabled: &enabled,
		CacheReadMultiplier:       3.0,
	})
	require.NoError(t, err)
	require.InDelta(t, lcOnly.CacheReadCost*1.5, lcAnd3x.CacheReadCost, 1e-12)
}

func TestAccountCacheReadBillingMultiplierForModel(t *testing.T) {
	oauthAll := &Account{
		Type: AccountTypeOAuth,
		Extra: map[string]any{
			CacheReadBillingMultiplierExtraKey: 2.0,
		},
	}
	require.InDelta(t, 2.0, oauthAll.CacheReadBillingMultiplierForModel("gpt-6.3-astra"), 1e-9)
	require.InDelta(t, 2.0, oauthAll.CacheReadBillingMultiplierForModel("gpt-5.6-sol"), 1e-9)

	oauthGPT6Only := &Account{
		Type: AccountTypeOAuth,
		Extra: map[string]any{
			CacheReadBillingMultiplierExtraKey: 2.0,
			CacheReadBillingModelsExtraKey:     []any{"gpt-6*"},
		},
	}
	for _, matched := range []string{
		"gpt-6-astra",
		"gpt-6-sol",
		"gpt-6-luna",
		"gpt-6.1-sol",
		"gpt-6.2-sol",
		"gpt-6.2-astra",
		"gpt-6.3-astra",
		"GPT-6.3-ASTRA",
	} {
		require.InDelta(t, 2.0, oauthGPT6Only.CacheReadBillingMultiplierForModel(matched), 1e-9, "expected 2x for %s", matched)
	}
	for _, unmatched := range []string{
		"gpt-5.6-sol",
		"gpt-5.6-luna",
		"gpt-5.4",
		"claude-sonnet-4-5",
		"",
	} {
		require.InDelta(t, 1.0, oauthGPT6Only.CacheReadBillingMultiplierForModel(unmatched), 1e-9, "expected 1x for %s", unmatched)
	}

	// Empty slice clears model restriction and applies to all models (bulk-update compatibility).
	oauthClearedModels := &Account{
		Type: AccountTypeOAuth,
		Extra: map[string]any{
			CacheReadBillingMultiplierExtraKey: 2.0,
			CacheReadBillingModelsExtraKey:     []string{},
		},
	}
	require.InDelta(t, 2.0, oauthClearedModels.CacheReadBillingMultiplierForModel("gpt-5.6-sol"), 1e-9)

	// Multiple patterns including exact and middle wildcard.
	oauthMulti := &Account{
		Type: AccountTypeOAuth,
		Extra: map[string]any{
			CacheReadBillingMultiplierExtraKey: 1.5,
			CacheReadBillingModelsExtraKey:     "gpt-6*, claude-opus-4-6, *-astra",
		},
	}
	require.InDelta(t, 1.5, oauthMulti.CacheReadBillingMultiplierForModel("gpt-6.2-sol"), 1e-9)
	require.InDelta(t, 1.5, oauthMulti.CacheReadBillingMultiplierForModel("claude-opus-4-6"), 1e-9)
	require.InDelta(t, 1.5, oauthMulti.CacheReadBillingMultiplierForModel("custom-astra"), 1e-9)
	require.InDelta(t, 1.0, oauthMulti.CacheReadBillingMultiplierForModel("claude-sonnet-4-6"), 1e-9)
}

func TestNormalizeCacheReadBillingModelsExtra(t *testing.T) {
	// Array input is trimmed, lowercased, deduplicated.
	extra, err := normalizeCacheReadBillingMultiplierExtra(map[string]any{
		CacheReadBillingMultiplierExtraKey: 2.0,
		CacheReadBillingModelsExtraKey:     []any{" GPT-6* ", "gpt-6*", "gpt-6.3-astra", ""},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-6*", "gpt-6.3-astra"}, extra[CacheReadBillingModelsExtraKey])

	// Comma/newline separated string input is also normalized to []string.
	extra, err = normalizeCacheReadBillingMultiplierExtra(map[string]any{
		CacheReadBillingMultiplierExtraKey: 2.0,
		CacheReadBillingModelsExtraKey:     "gpt-6*,\n claude-opus-4*",
	})
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-6*", "claude-opus-4*"}, extra[CacheReadBillingModelsExtraKey])

	// Empty array / empty string / nil removes the key to keep Extra clean.
	for _, emptyVal := range []any{nil, "", " , ", []string{}, []any{"  "}} {
		normalized, err := normalizeCacheReadBillingMultiplierExtra(map[string]any{
			CacheReadBillingMultiplierExtraKey: 2.0,
			CacheReadBillingModelsExtraKey:     emptyVal,
		})
		require.NoError(t, err)
		_, exists := normalized[CacheReadBillingModelsExtraKey]
		require.False(t, exists, "expected key removed for %#v", emptyVal)
	}

	// Invalid types rejected.
	for _, bad := range []any{123, true, map[string]any{"a": 1}, []any{123}} {
		_, err := normalizeCacheReadBillingMultiplierExtra(map[string]any{
			CacheReadBillingModelsExtraKey: bad,
		})
		require.Error(t, err, "expected error for %#v", bad)
	}
}
