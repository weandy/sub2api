package service

import "context"

type OpsUsageBucket struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int64  `json:"count"`
}

type OpsUsageInsights struct {
	RawTotal    int64            `json:"raw_total"`
	ByErrorType []OpsUsageBucket `json:"by_error_type"`
	ByAccount   []OpsUsageBucket `json:"by_account"`
	ByGroup     []OpsUsageBucket `json:"by_group"`
	ByModel     []OpsUsageBucket `json:"by_model"`
}

func NewEmptyOpsUsageInsights() *OpsUsageInsights {
	return &OpsUsageInsights{
		ByErrorType: []OpsUsageBucket{}, ByAccount: []OpsUsageBucket{},
		ByGroup: []OpsUsageBucket{}, ByModel: []OpsUsageBucket{},
	}
}

func (s *OpsService) usageErrorFilter(ctx context.Context, filter *OpsErrorLogFilter) (*OpsErrorLogFilter, error) {
	if filter == nil || !filter.UsageInsights {
		return filter, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	copy := *filter
	copy.BalanceMode = ErrorRequestsBalanceHide
	if s.settingRepo != nil {
		value, err := s.settingRepo.GetValue(ctx, SettingKeyErrorRequestsBalanceMode)
		if err == nil {
			copy.BalanceMode = parseErrorRequestsBalanceMode(value)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &copy, nil
}
