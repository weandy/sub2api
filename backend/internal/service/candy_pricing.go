package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/candy"
)

// A fixed single text turn, no tools or previous response. Require the
// entire UTF-8 wire body to fit half this limit, leaving the other half
// for framing. A provider can still inject content: never clip an overrun.
const candyInputLimit = 2048

func (s *candyResolver) priceCandy(ctx context.Context, a *Account, cfg candy.ProbeSettings, mapped string, body []byte) (*candy.ProbeQuote, error) {
	if s.gateway == nil || s.gateway.billingService == nil || a == nil || len(body) == 0 ||
		len(body) > candyInputLimit/2 || cfg.Output <= 0 || cfg.Output > 4096 {
		return nil, ErrModelPricingUnavailable
	}
	billing := s.gateway.billingService
	at := time.Now()
	// Do not let fuzzy family matching price an unknown upstream alias.
	price, err := billing.getModelPricingAtOnce(mapped, at, true)
	if err != nil || price == nil || !validCost(price.InputPricePerToken) || !validCost(price.OutputPricePerToken) ||
		price.CacheReadPricePerToken < 0 || price.CacheCreationPricePerToken < 0 {
		return nil, ErrModelPricingUnavailable
	}
	snapshot := *price
	snapshot.ReasoningEffortMultipliers = maps.Clone(price.ReasoningEffortMultipliers)
	base := CostInput{
		Model: mapped, PricingAt: at, RateMultiplier: 1, ReasoningEffort: cfg.Effort,
		Resolver: NewModelPricingResolver(nil, billing),
		Resolved: &ResolvedPricing{
			Mode: BillingModeToken, Source: PricingSourceLiteLLM,
			BasePricing: &snapshot, longContextPricingEnabled: true,
		},
	}
	reserve, err := candyReserve(billing, base, cfg.Output)
	if err != nil {
		return nil, err
	}
	// Hash effective catalog data, not the dispatch timestamp. Include
	// time-dependent peak pricing even when rounded reservations coincide.
	peak := 1.0
	if isDeepSeekModel(mapped) {
		peak = deepseekPeakMultiplierAt(at)
	}
	raw, err := json.Marshal([]any{"model-usd-v1", mapped, snapshot, peak, cfg.Effort, candyInputLimit, cfg.Output, reserve})
	if err != nil {
		return nil, ErrModelPricingUnavailable
	}

	estimate := s.candyAccountEstimate(ctx, a, cfg, base)
	quote := &candy.ProbeQuote{Version: fmt.Sprintf("%x", sha256.Sum256(raw)), Reserve: reserve}
	quote.Settle = func(u candy.ProbeUsage) (int64, *int64) {
		// Bound each number before summing, even for a malformed upstream.
		const maxReported = 1 << 24
		if u.Model != mapped || u.Input < 0 || u.CacheRead < 0 || u.CacheWrite < 0 ||
			u.Input > maxReported || u.CacheRead > maxReported || u.CacheWrite > maxReported || u.Output > maxReported ||
			u.Input+u.CacheRead+u.CacheWrite == 0 || u.Output <= 0 || u.Reasoning < 0 || u.Reasoning > u.Output {
			return 0, nil
		}
		if _, known := serviceTierCostRank(u.Tier); !known {
			return 0, nil
		}
		in := base
		// candyBody requests the default tier. As in normal OpenAI billing,
		// an unsolicited premium tier cannot increase the requested rate.
		in.ServiceTier = ResolveOpenAIServiceTierBilling(a, "", u.Tier).Billing
		in.Tokens = UsageTokens{InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: u.CacheRead, CacheCreationTokens: u.CacheWrite}
		cost, err := billing.CalculateCostUnified(in)
		if err != nil || cost == nil || !validCost(cost.TotalCost) ||
			u.CacheRead > 0 && cost.CacheReadCost <= 0 ||
			u.CacheWrite > 0 && cost.CacheCreationCost <= 0 && !snapshot.CacheCreationPriceExplicit {
			return 0, nil
		}
		charge := candyMicros(cost.TotalCost)
		if charge == nil || *charge == 0 {
			return 0, nil
		}
		// If an upstream broke the token contract, report an observable
		// monetary overrun, otherwise conservatively retain the full hold.
		if (u.Input+u.CacheRead+u.CacheWrite > candyInputLimit || u.Output > cfg.Output) && *charge <= reserve {
			return 0, nil
		}
		return *charge, estimate(in.Tokens, in.ServiceTier)
	}
	return quote, nil
}

// At any given context length the three mutually exclusive input buckets
// enter linearly. Maximize across the vertices of each context tier, with
// full output including reasoning. No expected cache discount is assumed.
func candyReserve(billing *BillingService, in CostInput, output int) (int64, error) {
	lengths := []int{candyInputLimit}
	price := in.Resolved.BasePricing
	threshold := price.LongContextInputThreshold
	if price.LongContextThresholdInclusive && threshold > 0 {
		threshold--
	}
	if threshold > 0 && threshold < candyInputLimit {
		lengths = append(lengths, threshold)
	}
	var highest float64
	for _, n := range lengths {
		for _, tier := range []string{"", "flex"} {
			in.ServiceTier = tier
			for _, tok := range []UsageTokens{{InputTokens: n}, {CacheReadTokens: n}, {CacheCreationTokens: n}} {
				tok.OutputTokens = output
				in.Tokens = tok
				cost, err := billing.CalculateCostUnified(in)
				if err != nil || cost == nil || !validCost(cost.TotalCost) || !validCost(cost.OutputCost) ||
					cost.CacheCreationCost < 0 || cost.CacheReadCost < 0 {
					return 0, ErrModelPricingUnavailable
				}
				highest = math.Max(highest, cost.TotalCost)
			}
		}
	}
	reserve := candyMicros(highest)
	if reserve == nil || *reserve <= 0 || *reserve > 10_000_000 {
		return 0, ErrModelPricingUnavailable
	}
	return *reserve, nil
}

// The estimate never authorizes spending. Capture account rules before
// dispatch; settlement must not refresh a price, access SQL or bill a user.
func (s *candyResolver) candyAccountEstimate(ctx context.Context, a *Account, cfg candy.ProbeSettings, base CostInput) func(UsageTokens, string) *int64 {
	billing, channels := s.gateway.billingService, s.gateway.channelService
	id, rate := a.ID, a.BillingRateMultiplier()
	var channel *Channel
	var err error
	if channels != nil {
		channel, err = channels.GetChannelForGroupStrict(ctx, cfg.Group)
	}
	if err != nil {
		return func(UsageTokens, string) *int64 { return nil }
	}

	account := base
	if channel != nil && channel.ApplyPricingToAccountStats {
		// Account reporting can explicitly opt into channel prices. These
		// rates never affect the independent standard-price budget.
		mapping := channels.ResolveChannelMapping(ctx, cfg.Group, cfg.Model)
		switch mapping.BillingModelSource {
		case BillingModelSourceRequested:
			account.Model = cfg.Model
		case BillingModelSourceChannelMapped:
			account.Model = mapping.MappedModel
		}
		account.Resolver = NewModelPricingResolver(channels, billing)
		account.Resolved = account.Resolver.Resolve(ctx, PricingInput{GroupID: &cfg.Group, Model: account.Model})
	} else if channel != nil {
		resolved := *base.Resolved
		resolved.longContextPricingEnabled = accountStatsLongContextPricingEnabled(openAILongContextBillingGate(a)) &&
			!openAISubscriptionLongContextExempt(a, &OpenAIForwardResult{UpstreamModel: base.Model})
		account.Resolved = &resolved
	}

	return func(tokens UsageTokens, tier string) *int64 {
		if channel != nil {
			if cost := tryCustomRules(channel, id, cfg.Group, PlatformOpenAI, base.Model, tokens, 1, cfg.Effort); cost != nil {
				return candyMicros(*cost * rate)
			}
		}
		in := account
		in.Tokens, in.ServiceTier = tokens, tier
		cost, err := billing.CalculateCostUnified(in)
		if err != nil || cost == nil || !validCost(cost.TotalCost) {
			return nil
		}
		return candyMicros(cost.TotalCost * rate)
	}
}

func candyMicros(usd float64) *int64 {
	amount := math.Ceil(usd * 1_000_000)
	if usd < 0 || math.IsNaN(amount) || amount >= float64(math.MaxInt64) {
		return nil
	}
	micros := int64(amount)
	return &micros
}
