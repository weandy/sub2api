package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestAdminNotificationResultCache(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := NewNotificationResultCache(client)
	event := service.NotificationDeliveryResult{Status: "accepted", Accepted: 1, At: time.Now().UTC()}
	require.NoError(t, cache.Save(ctx, "ch_a", 2, event))
	require.NoError(t, cache.Save(ctx, "ch_b", 3, event))
	event.Accepted = 2
	require.NoError(t, cache.Save(ctx, "ch_a", 2, event))
	require.Len(t, server.Keys(), 2)
	versions := map[string]int64{"ch_a": 2, "ch_b": 4, "ch_new": 1}
	view, err := cache.Latest(ctx, versions)
	require.NoError(t, err)
	require.Equal(t, map[string]service.NotificationDeliveryResult{"ch_a": event}, view)
	server.FastForward(7 * 24 * time.Hour)
	view, err = cache.Latest(ctx, versions)
	require.NoError(t, err)
	require.Empty(t, view)
}
