package dto

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIPublicUsagePrivacy(t *testing.T) {
	model := "vendor-snapshot"
	row := &service.UsageLog{AccountID: 42, RequestedModel: "public", UpstreamResponseModel: &model}
	user, err := json.Marshal(UsageLogFromService(row))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(user, "account_id").Exists())
	require.False(t, gjson.GetBytes(user, "response_model").Exists())
	require.NotContains(t, string(user), model)
	admin, err := json.Marshal(UsageLogFromServiceAdmin(row))
	require.NoError(t, err)
	require.Equal(t, int64(42), gjson.GetBytes(admin, "account_id").Int())
	require.Equal(t, model, gjson.GetBytes(admin, "upstream_response_model").String())
}
