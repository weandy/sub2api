package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const notificationResultPrefix = "admin_notifications:last:"

type notificationResultCache struct{ rdb *redis.Client }

type notificationLastResult struct {
	Version int64 `json:"version"`
	service.NotificationDeliveryResult
}

func NewNotificationResultCache(rdb *redis.Client) service.NotificationResultCache {
	return &notificationResultCache{rdb: rdb}
}

func (c *notificationResultCache) Save(ctx context.Context, id string, version int64, result service.NotificationDeliveryResult) error {
	data, err := json.Marshal(notificationLastResult{version, result})
	if err != nil {
		return err
	}
	return c.rdb.Set(ctx, notificationResultPrefix+id, data, 7*24*time.Hour).Err()
}

func (c *notificationResultCache) Latest(ctx context.Context, versions map[string]int64) (map[string]service.NotificationDeliveryResult, error) {
	results := make(map[string]service.NotificationDeliveryResult)
	if len(versions) == 0 {
		return results, nil
	}
	keys := make([]string, 0, len(versions))
	for id := range versions {
		keys = append(keys, notificationResultPrefix+id)
	}
	values, err := c.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for i, raw := range values {
		var last notificationLastResult
		id := keys[i][len(notificationResultPrefix):]
		if text, ok := raw.(string); ok && json.Unmarshal([]byte(text), &last) == nil && last.Version == versions[id] {
			results[id] = last.NotificationDeliveryResult
		}
	}
	return results, nil
}
