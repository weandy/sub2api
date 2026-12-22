package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestOpenAIModelStickySessionSolLunaSol(t *testing.T) {
	const session = "test-session"
	const sol = "gpt-6.2-sol"
	const luna = "gpt-6-luna"
	account := func(id int64, priority int, model string) Account {
		return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
			Schedulable: true, Concurrency: 1, Priority: priority,
			Credentials: map[string]any{"model_mapping": map[string]any{model: model}}}
	}
	accounts := []Account{account(1, 1, sol), account(2, 2, sol), account(3, 1, luna)}
	cache := &schedulerTestGatewayCache{}
	svc := &OpenAIGatewayService{accountRepo: stubOpenAIAccountRepo{accounts: accounts}, cache: cache}
	selectModel := func(model string, excluded map[int64]struct{}, expected int64) context.Context {
		t.Helper()
		ctx := WithOpenAIModelStickySession(context.Background(), PlatformOpenAI, session, model)
		selected, err := svc.SelectAccountForModelWithExclusions(ctx, nil, session, model, excluded)
		require.NoError(t, err)
		require.Equal(t, expected, selected.ID)
		require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, nil, session, selected.ID))
		return ctx
	}
	solCtx := selectModel(sol, nil, 1)
	require.Empty(t, cache.sessionBindings)
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(solCtx, nil, 1, &OpenAIForwardResult{}, nil, 0))
	accounts[0].Priority = 3
	lunaCtx := selectModel(luna, nil, 3)
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(lunaCtx, nil, 3, &OpenAIForwardResult{}, nil, 0))
	selectModel(sol, nil, 1)
	backup := selectModel(sol, map[int64]struct{}{1: {}}, 2)
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(backup, nil, 2, &OpenAIForwardResult{}, nil, 1))
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(backup, nil, 2, &OpenAIForwardResult{}, nil, 0))
	require.NoError(t, svc.deleteStickySessionAccountID(backup, nil, session))
	selectModel(sol, nil, 1)
	selectModel(luna, nil, 3)
	require.Len(t, cache.sessionBindings, 2)
}

func TestOpenAIModelStickySessionFailedAttemptsAndMigration(t *testing.T) {
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:session": 10}}
	svc := &OpenAIGatewayService{cache: cache}
	ctx := WithOpenAIModelStickySession(context.Background(), PlatformOpenAI, "session", "model")
	previous, err := svc.getStickySessionAccountID(ctx, nil, "session")
	require.NoError(t, err)
	require.Equal(t, int64(10), previous)
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(ctx, nil, 20, nil, nil, 0))
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(ctx, nil, 20, &OpenAIForwardResult{}, context.Canceled, 0))
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(ctx, nil, 20, &OpenAIForwardResult{ClientDisconnect: true}, nil, 0))
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(ctx, nil, 20, &OpenAIForwardResult{UpstreamTerminalEvent: "response.failed"}, nil, 0))
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(ctx, nil, 20, &OpenAIForwardResult{}, nil, 1))
	require.Equal(t, map[string]int64{"openai:session": 10}, cache.sessionBindings)
	require.NoError(t, svc.ConfirmOpenAIModelStickySession(ctx, nil, 10, &OpenAIForwardResult{}, nil, 0))
	require.Len(t, cache.sessionBindings, 2)
}

func TestGetStickySessionAccountID_FallbackToLegacyKey(t *testing.T) {
	beforeFallbackTotal, beforeFallbackHit, _ := openAIStickyCompatStats()

	cache := &stubGatewayCache{
		sessionBindings: map[string]int64{
			"openai:legacy-hash": 42,
		},
	}
	svc := &OpenAIGatewayService{
		cache: cache,
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				OpenAIWS: config.GatewayOpenAIWSConfig{
					SessionHashReadOldFallback: true,
				},
			},
		},
	}

	ctx := withOpenAILegacySessionHash(context.Background(), "legacy-hash")
	accountID, err := svc.getStickySessionAccountID(ctx, nil, "new-hash")
	require.NoError(t, err)
	require.Equal(t, int64(42), accountID)

	afterFallbackTotal, afterFallbackHit, _ := openAIStickyCompatStats()
	require.Equal(t, beforeFallbackTotal+1, afterFallbackTotal)
	require.Equal(t, beforeFallbackHit+1, afterFallbackHit)
}

func TestSetStickySessionAccountID_DualWriteOldEnabled(t *testing.T) {
	_, _, beforeDualWriteTotal := openAIStickyCompatStats()

	cache := &stubGatewayCache{sessionBindings: map[string]int64{}}
	svc := &OpenAIGatewayService{
		cache: cache,
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				OpenAIWS: config.GatewayOpenAIWSConfig{
					SessionHashDualWriteOld: true,
				},
			},
		},
	}

	ctx := withOpenAILegacySessionHash(context.Background(), "legacy-hash")
	err := svc.setStickySessionAccountID(ctx, nil, "new-hash", 9, openaiStickySessionTTL)
	require.NoError(t, err)
	require.Equal(t, int64(9), cache.sessionBindings["openai:new-hash"])
	require.Equal(t, int64(9), cache.sessionBindings["openai:legacy-hash"])

	_, _, afterDualWriteTotal := openAIStickyCompatStats()
	require.Equal(t, beforeDualWriteTotal+1, afterDualWriteTotal)
}

func TestSetStickySessionAccountID_DualWriteOldDisabled(t *testing.T) {
	cache := &stubGatewayCache{sessionBindings: map[string]int64{}}
	svc := &OpenAIGatewayService{
		cache: cache,
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				OpenAIWS: config.GatewayOpenAIWSConfig{
					SessionHashDualWriteOld: false,
				},
			},
		},
	}

	ctx := withOpenAILegacySessionHash(context.Background(), "legacy-hash")
	err := svc.setStickySessionAccountID(ctx, nil, "new-hash", 9, openaiStickySessionTTL)
	require.NoError(t, err)
	require.Equal(t, int64(9), cache.sessionBindings["openai:new-hash"])
	_, exists := cache.sessionBindings["openai:legacy-hash"]
	require.False(t, exists)
}

func TestSnapshotOpenAICompatibilityFallbackMetrics(t *testing.T) {
	before := SnapshotOpenAICompatibilityFallbackMetrics()

	ctx := context.WithValue(context.Background(), ctxkey.ThinkingEnabled, true)
	_, _ = ThinkingEnabledFromContext(ctx)

	after := SnapshotOpenAICompatibilityFallbackMetrics()
	require.GreaterOrEqual(t, after.MetadataLegacyFallbackTotal, before.MetadataLegacyFallbackTotal+1)
	require.GreaterOrEqual(t, after.MetadataLegacyFallbackThinkingEnabledTotal, before.MetadataLegacyFallbackThinkingEnabledTotal+1)
}
