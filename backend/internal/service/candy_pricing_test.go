package service

import (
	"context"
	"math"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyPriceSnapshotAndMetering(t *testing.T) {
	// Binary fractions keep the upper bound and the rounding test exact.
	const unit = 1.0 / 65536
	billing := NewBillingService(nil, nil)
	model := "probe-test"
	price := &ModelPricing{InputPricePerToken: unit, OutputPricePerToken: 2 * unit,
		CacheCreationPricePerToken: 4 * unit, CacheReadPricePerToken: unit / 2,
		ReasoningEffortMultipliers: map[string]float64{"high": 2}}
	billing.fallbackPrices[model] = price
	s := &candyResolver{gateway: &OpenAIGatewayService{billingService: billing}}
	cfg := candy.ProbeSettings{Settings: candy.Defaults(), Model: model, Group: 3, Protocol: "responses", Output: 128}
	body, err := candyBody(model, cfg, false)
	require.NoError(t, err)
	rate := 0.25
	account := &Account{ID: 2, RateMultiplier: &rate}
	quote, err := s.priceCandy(context.Background(), account, cfg, model, body)
	require.NoError(t, err)
	require.NotEmpty(t, quote.Version)
	require.Equal(t, int64(math.Ceil((4*candyInputLimit+2*128)*unit*2*1e6)), quote.Reserve)

	same, err := s.priceCandy(context.Background(), account, cfg, model, body)
	require.NoError(t, err)
	require.Equal(t, quote.Version, same.Version)
	price.ReasoningEffortMultipliers["high"] = 3
	price.OutputPricePerToken = unit
	rate = 1
	updated, err := s.priceCandy(context.Background(), account, cfg, model, body)
	require.NoError(t, err)
	require.NotEqual(t, quote.Version, updated.Version)

	usage := candy.ProbeUsage{Input: 10, Output: 9, Reasoning: 8, CacheRead: 4, CacheWrite: 3, Model: model}
	expected := (10 + 9*2 + 4*0.5 + 3*4) * unit * 2
	for tier, factor := range map[string]float64{"": 1, "priority": 1, "flex": 0.5} {
		usage.Tier = tier
		charge, estimate := quote.Settle(usage)
		require.Equal(t, int64(math.Ceil(expected*factor*1e6)), charge)
		require.NotNil(t, estimate)
		require.Equal(t, int64(math.Ceil(expected*factor*0.25*1e6)), *estimate)
	}
	for _, invalid := range []candy.ProbeUsage{
		{Input: 1, Output: 1, Model: "different"},
		{Input: 1, Output: 1, Model: model, Tier: "untrusted"},
		{Input: 1, Output: 2, Model: model, Reasoning: 3},
		{Input: 1, Output: 0, Model: model},
		{Input: 1, Output: 1, Model: model, CacheRead: -1},
		{Input: math.MaxInt, Output: 1, Model: model, CacheWrite: 3},
		{Input: 1, Output: 129, Model: model},
	} {
		charge, estimate := quote.Settle(invalid)
		require.Zero(t, charge)
		require.Nil(t, estimate)
	}
	actual, _ := quote.Settle(candy.ProbeUsage{Input: 1, Output: 8192, Model: model})
	require.Greater(t, actual, quote.Reserve)
}

func TestCandyPriceRejectsUnidentifiedAndInvalidRates(t *testing.T) {
	billing := NewBillingService(nil, nil)
	s := &candyResolver{gateway: &OpenAIGatewayService{billingService: billing}}
	billing.fallbackPrices["zero"] = &ModelPricing{InputPricePerToken: 1e-6}
	billing.fallbackPrices["negative"] = &ModelPricing{InputPricePerToken: 1e-6, OutputPricePerToken: 1e-6, CacheReadPricePerToken: -1}
	billing.fallbackPrices["invalid"] = &ModelPricing{InputPricePerToken: math.NaN(), OutputPricePerToken: 1e-6}
	billing.fallbackPrices["overflow"] = &ModelPricing{InputPricePerToken: math.MaxFloat64, OutputPricePerToken: 1e-6}
	cfg := candy.ProbeSettings{Settings: candy.Defaults(), Group: 4, Protocol: "responses", Output: 4096}
	for _, model := range []string{"unknown-claude-opus-typo", "zero", "negative", "invalid", "overflow"} {
		_, err := s.priceCandy(context.Background(), &Account{}, cfg, model, []byte("{}"))
		require.ErrorIs(t, err, ErrModelPricingUnavailable, model)
	}
	for _, model := range []string{"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6-luna"} {
		body, err := candyBody(model, cfg, true)
		require.NoError(t, err)
		quote, err := s.priceCandy(context.Background(), &Account{}, cfg, model, body)
		require.NoError(t, err)
		charge, _ := quote.Settle(candy.ProbeUsage{Model: model, Input: 100, Output: 40})
		require.Positive(t, charge)
		require.LessOrEqual(t, charge, quote.Reserve)
	}
	require.Nil(t, candyMicros(math.Inf(1)))
	require.Nil(t, candyMicros(math.MaxFloat64))
}

func TestCandyAccountPriceRulesDoNotChangeModelBudget(t *testing.T) {
	billing := NewBillingService(nil, nil)
	channels := &ChannelService{}
	s := &candyResolver{gateway: &OpenAIGatewayService{billingService: billing, channelService: channels}}
	const model = "gpt-6.2-sol"
	cfg := candy.ProbeSettings{Settings: candy.Defaults(), Model: model, Group: 4, Protocol: "responses", Output: 1024}
	perRequest := 0.25
	ch := Channel{ID: 1, GroupIDs: []int64{4}, Status: StatusActive, ApplyPricingToAccountStats: true,
		AccountStatsPricingRules: []AccountStatsPricingRule{{
			AccountIDs: []int64{3},
			Pricing:    []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: &perRequest}},
		}}}
	channels.cache.Store(populateChannelCache([]Channel{ch}, map[int64]string{4: PlatformOpenAI}))
	rate := 0.5
	quote, err := s.priceCandy(context.Background(), &Account{ID: 3, RateMultiplier: &rate}, cfg, model, []byte("{}"))
	require.NoError(t, err)
	usage := candy.ProbeUsage{Model: model, Input: 10, Output: 9}
	amount, account := quote.Settle(usage)
	require.NotNil(t, account)
	require.EqualValues(t, 125000, *account)
	require.Less(t, amount, *account)
	free := 0.0
	other, err := s.priceCandy(context.Background(), &Account{ID: 4, RateMultiplier: &free}, cfg, model, []byte("{}"))
	require.NoError(t, err)
	amount2, account2 := other.Settle(usage)
	require.Equal(t, amount, amount2)
	require.NotNil(t, account2)
	require.Zero(t, *account2)
}
