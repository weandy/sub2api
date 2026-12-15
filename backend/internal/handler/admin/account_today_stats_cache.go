package admin

import (
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var accountTodayStatsBatchCache = newSnapshotCache(30 * time.Second)

type accountTodayStatsSnapshot struct {
	Stats    map[int64]*service.WindowStats `json:"stats"`
	dayStart time.Time
}

func (snapshot accountTodayStatsSnapshot) cacheable(ids []int64, todayStart time.Time) bool {
	if !snapshot.dayStart.Equal(todayStart) {
		return false
	}
	for _, id := range ids {
		if stats := snapshot.Stats[id]; stats == nil || stats.CacheRate == nil {
			return false
		}
	}
	return true
}

func getAccountTodayStatsSnapshot(key string, todayStart time.Time) (snapshotCacheEntry, bool) {
	entry, ok := accountTodayStatsBatchCache.Get(key)
	snapshot, valid := entry.Payload.(accountTodayStatsSnapshot)
	return entry, ok && valid && snapshot.dayStart.Equal(todayStart)
}

func buildAccountTodayStatsBatchCacheKey(accountIDs []int64) string {
	if len(accountIDs) == 0 {
		return "accounts_today_stats_empty"
	}
	var b strings.Builder
	b.Grow(len(accountIDs) * 6)
	_, _ = b.WriteString("accounts_today_stats:")
	for i, id := range accountIDs {
		if i > 0 {
			_ = b.WriteByte(',')
		}
		_, _ = b.WriteString(strconv.FormatInt(id, 10))
	}
	return b.String()
}
