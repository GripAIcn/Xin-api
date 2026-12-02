package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"Xin-api/config"
	"Xin-api/internal/model"
	"Xin-api/internal/store/postgresql"
	"Xin-api/internal/testutil"
)

func TestChannelFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"success", nil, false},
		{"bad request", &UpstreamError{StatusCode: 400}, false},
		{"validation", fmt.Errorf("forward: %w", &UpstreamError{StatusCode: 422}), false},
		{"client cancelled", fmt.Errorf("request: %w", context.Canceled), false},
		{"channel credential", &UpstreamError{StatusCode: 401}, true},
		{"revoked channel credential", &UpstreamError{StatusCode: 403, Body: []byte(`{"error":{"code":"api_key_revoked"}}`)}, true},
		{"disabled account", &UpstreamError{StatusCode: 403, Body: []byte(`{"error":{"type":"account_deactivated"}}`)}, true},
		{"disabled Google service", &UpstreamError{StatusCode: 403, Body: []byte(`{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"reason":"SERVICE_DISABLED"}]}}`)}, true},
		{"specific model denied", &UpstreamError{StatusCode: 403, Body: []byte(`{"error":{"code":"model_access_denied","type":"permission_error"}}`)}, false},
		{"unspecified forbidden", &UpstreamError{StatusCode: 403}, false},
		{"rate limited", &UpstreamError{StatusCode: 429}, true},
		{"upstream timeout", &UpstreamError{StatusCode: 408}, true},
		{"unavailable", &UpstreamError{StatusCode: 503}, true},
		{"network", errors.New("connection reset"), true},
		{"body timeout", &ErrUpstreamTimeout{Stage: "body", Err: context.DeadlineExceeded}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isChannelFailure(tc.err); got != tc.want {
				t.Fatalf("isChannelFailure(%v) = %v, want %v", tc.err, got, tc.want)
			}
			if tc.err != nil && !tc.want {
				// Ignored errors must leave Redis and the channel's current streak untouched.
				new(CircuitBreaker).Record(context.Background(), 1, tc.err)
			}
		})
	}
}

func TestBreakersIsolateSharedRedisAndRecoverLegacyOpenChannels(t *testing.T) {
	addr := os.Getenv("XIN_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set XIN_TEST_REDIS_ADDR for breaker integration tests")
	}
	ctx := context.Background()
	cache := redis.NewClient(&redis.Options{Addr: addr})
	defer cache.Close()
	cfg := config.CircuitBreakerConfig{FailureThreshold: 2, RecoveryInterval: time.Minute}
	makeBreaker := func() (*CircuitBreaker, *gorm.DB) {
		t.Helper()
		db := testutil.NewIsolatedPostgres(t)
		if err := db.AutoMigrate(&model.Channel{}, &model.SettlementLedger{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.Channel{ID: 1, Name: "primary", Provider: "openai", Protocol: model.StringArray{"chat"}}).Error; err != nil {
			t.Fatal(err)
		}
		ledger := model.SettlementLedger{Slot: 1, LedgerID: uuid.NewString()}
		if err := db.Create(&ledger).Error; err != nil {
			t.Fatal(err)
		}
		return NewCircuitBreaker(cache, postgresql.NewChannelRepo(db), cfg, ledger.LedgerID), db
	}
	a, dbA := makeBreaker()
	b, _ := makeBreaker()
	failure := &UpstreamError{StatusCode: 503}
	a.Record(ctx, 1, failure)
	b.Record(ctx, 1, failure)
	b.Record(ctx, 1, nil)
	a.Record(ctx, 1, failure)
	for _, tc := range []struct {
		cb      *CircuitBreaker
		healthy bool
	}{{a, false}, {b, true}} {
		if healthy, err := tc.cb.IsHealthy(ctx, 1); err != nil || healthy != tc.healthy {
			t.Fatalf("healthy=%t want %t (%v)", healthy, tc.healthy, err)
		}
	}
	a.recover(ctx)
	if healthy, _ := a.IsHealthy(ctx, 1); healthy {
		t.Fatal("recovered before cooldown")
	}
	// Before ledger-scoped Redis keys, only status and updated_at were persisted.
	if err := dbA.Model(&model.Channel{}).Where("id = 1").UpdateColumns(map[string]any{
		"circuit_opened_at": nil, "updated_at": time.Now().Add(-2 * time.Minute),
	}).Error; err != nil {
		t.Fatal(err)
	}
	b.recover(ctx)
	// An instance still bound to B whose PostgreSQL endpoint now reaches A.
	stale := NewCircuitBreaker(cache, postgresql.NewChannelRepo(dbA), cfg, b.ledgerID)
	stale.recover(ctx)
	if healthy, _ := a.IsHealthy(ctx, 1); healthy {
		t.Fatal("other ledger recovered A")
	}
	a.recover(ctx)
	if healthy, err := a.IsHealthy(ctx, 1); err != nil || !healthy {
		t.Fatalf("legacy circuit stayed open: %v", err)
	}
}
