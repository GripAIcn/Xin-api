package handler

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"Xin-api/internal/model"
)

func TestChannelCacheAndInvalidationAreLedgerScoped(t *testing.T) {
	addr := os.Getenv("XIN_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set XIN_TEST_REDIS_ADDR to run Redis cache isolation tests")
	}
	ctx := context.Background()
	cache := redis.NewClient(&redis.Options{Addr: addr})
	defer cache.Close()
	modelName := fmt.Sprintf("cache-isolation-%d", time.Now().UnixNano())
	a := &ChatHandler{redis: cache, ledgerID: modelName + "-a", cacheExpire: time.Minute,
		channelRepo: &priceTestChannels{channels: []model.Channel{{ID: 1}}}}
	b := &ChatHandler{redis: cache, ledgerID: modelName + "-b", cacheExpire: time.Minute,
		channelRepo: &priceTestChannels{channels: []model.Channel{{ID: 2}}}}
	defer cache.Del(ctx, activeChannelKey(a.ledgerID, modelName), activeChannelKey(b.ledgerID, modelName))
	for i, h := range []*ChatHandler{a, b} {
		got, err := h.getChannelsWithCache(ctx, modelName)
		if err != nil || len(got) != 1 || got[0].ID != int64(i+1) {
			t.Fatalf("ledger %s got %v: %v", h.ledgerID, got, err)
		}
	}
	(&ChannelHandler{redis: cache, ledgerID: a.ledgerID}).invalidateChannelCache(ctx)
	for _, tc := range []struct {
		h    *ChatHandler
		want int64
	}{{a, 0}, {b, 1}} {
		got, err := cache.Exists(ctx, activeChannelKey(tc.h.ledgerID, modelName)).Result()
		if err != nil || got != tc.want {
			t.Fatalf("cached keys remaining for %s: %d (%v)", tc.h.ledgerID, got, err)
		}
	}
}
