//go:build unit

package admin

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type cacheRateHandlerRepo struct {
	service.UsageLogRepository
	calls int
	fail  bool
}

func (repo *cacheRateHandlerRepo) GetAccountTodayStatsBatch(_ context.Context, ids []int64, _ time.Time) (map[int64]*usagestats.AccountStats, error) {
	repo.calls++
	if repo.fail {
		return nil, errors.New("batch failure")
	}
	result := make(map[int64]*usagestats.AccountStats)
	for _, id := range ids {
		result[id] = &usagestats.AccountStats{CacheRate: &usagestats.AccountCacheRate{}}
	}
	return result, nil
}

func (*cacheRateHandlerRepo) GetAccountWindowStats(context.Context, int64, time.Time) (*usagestats.AccountStats, error) {
	return &usagestats.AccountStats{Requests: 1}, nil
}

func TestAccountTodayStatsCacheRateDayAndETag(t *testing.T) {
	original := accountTodayStatsBatchCache
	accountTodayStatsBatchCache = newSnapshotCache(30 * time.Second)
	t.Cleanup(func() { accountTodayStatsBatchCache = original })
	repo := &cacheRateHandlerRepo{}
	handler := &AccountHandler{accountUsageService: service.NewAccountUsageService(nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil)}
	router := gin.New()
	router.POST("/", handler.GetBatchTodayStats)
	call := func(ids, tag string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		request := httptest.NewRequest("POST", "/", strings.NewReader(`{"account_ids":`+ids+`}`))
		request.Header.Set("If-None-Match", tag)
		router.ServeHTTP(rec, request)
		return rec
	}
	ids := []int64{5, 7}
	key := buildAccountTodayStatsBatchCacheKey(ids)
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, timezone.Location())
	snapshot := accountTodayStatsSnapshot{dayStart: day, Stats: map[int64]*service.WindowStats{5: {CacheRate: &usagestats.AccountCacheRate{}}, 7: {CacheRate: &usagestats.AccountCacheRate{}}}}
	require.True(t, snapshot.cacheable(ids, day))
	require.False(t, snapshot.cacheable(ids, day.AddDate(0, 0, 1)))
	require.False(t, snapshot.cacheable([]int64{5, 8}, day))
	snapshot.dayStart = timezone.Today().AddDate(0, 0, -1)
	old := accountTodayStatsBatchCache.Set(key, snapshot)
	rec := call("[7,5,5]", old.ETag)
	require.Equal(t, 200, rec.Code)
	require.Equal(t, "miss", rec.Header().Get("X-Snapshot-Cache"))
	require.Equal(t, old.ETag, rec.Header().Get("ETag"))
	require.NotContains(t, rec.Body.String(), "dayStart")
	require.Contains(t, rec.Body.String(), `"avg_pct":null`)
	require.NotContains(t, rec.Body.String(), `"period"`)
	require.Equal(t, "hit", call("[5,7]", "").Header().Get("X-Snapshot-Cache"))
	require.Equal(t, 304, call("[7,5]", old.ETag).Code)
	require.Equal(t, 1, repo.calls)
	repo.fail = true
	for range 2 {
		rec = call("[9]", "")
		require.Equal(t, 200, rec.Code)
		require.Empty(t, rec.Header().Get("ETag"))
		require.NotContains(t, rec.Body.String(), "cache_rate")
	}
	require.Equal(t, 3, repo.calls)
}
