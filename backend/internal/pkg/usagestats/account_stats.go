package usagestats

type CacheRateStats struct {
	N                   int64    `json:"n"`
	AvgPct              *float64 `json:"avg_pct"`
	WeightedPct         *float64 `json:"weighted_pct"`
	CacheReadTokens     int64    `json:"cache_read_tokens"`
	CacheCreationTokens int64    `json:"cache_creation_tokens"`
	InputTokens         int64    `json:"input_tokens"`
}

type AccountCacheRate struct {
	Last60m CacheRateStats  `json:"last_60m"`
	Today   CacheRateStats  `json:"today"`
	Period  *CacheRateStats `json:"period,omitempty"`
}

// AccountStats 账号使用统计
//
// cost: 账号口径费用（使用 total_cost * account_rate_multiplier）
// standard_cost: 标准费用（使用 total_cost，不含倍率）
// user_cost: 用户/API Key 口径费用（使用 actual_cost，受分组倍率影响）
type AccountStats struct {
	Requests     int64   `json:"requests"`
	Tokens       int64   `json:"tokens"`
	Cost         float64 `json:"cost"`
	StandardCost float64 `json:"standard_cost"`
	UserCost     float64 `json:"user_cost"`

	CacheRate *AccountCacheRate `json:"cache_rate,omitempty"`
}
