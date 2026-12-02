package postgresql

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

func TestPostgresInitialSettlementTimeoutRecoversFromRedis(t *testing.T) {
	addr := os.Getenv("XIN_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set XIN_TEST_REDIS_ADDR to run Redis settlement recovery test")
	}
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.PendingSettlement{}, &model.RequestLog{}, &model.BillingRecord{}, &model.User{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = client.Close() })
	key := "xin:test:pending_settlements:" + uuid.NewString()
	t.Cleanup(func() { _ = client.Del(ctx, key).Err() })
	repo := &logRepo{db: db, backup: &settlementBackup{client: client, key: key}}
	user := model.User{Username: "redis-recovery-user", Password: "unused", Balance: model.MoneyFromFloat(10)}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	userID := int64(user.ID)
	entry := model.RequestLog{RequestID: "initial-pg-timeout", LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess,
		Model: "priced", UserID: &userID, InputTokens: 5, OutputTokens: 42}
	bill := model.BillingRecord{RequestID: entry.RequestID, Model: entry.Model, UserID: userID, Currency: model.CurrencyCNY,
		InputTokens: entry.InputTokens, OutputTokens: entry.OutputTokens, SettleCost: model.MoneyFromFloat(1.25)}
	body := "private request body"
	payload := &model.RequestPayload{RequestID: entry.RequestID, RequestBody: &body, ResponseBody: &body}

	// 阻塞的就是持久化快照的第一次 INSERT，而非后续余额更新。
	lock := db.Begin()
	defer lock.Rollback()
	if err := lock.Exec("LOCK TABLE pending_settlements IN ACCESS EXCLUSIVE MODE").Error; err != nil {
		t.Fatal(err)
	}
	timeout, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	err := repo.CreateWithBilling(timeout, &entry, &bill, payload)
	cancel()
	if err == nil || timeout.Err() != context.DeadlineExceeded {
		t.Fatalf("expected initial PG write to time out, got %v", err)
	}
	snapshot, err := client.HGet(ctx, key, entry.RequestID).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(snapshot, []byte(body)) {
		t.Fatal("Redis backup contains diagnostic request/response bodies")
	}
	if err := lock.Rollback().Error; err != nil {
		t.Fatal(err)
	}

	// 新实例先接手 Redis 快照，然后沿用 PG 的幂等扣款流程。
	restarted := &logRepo{db: db, backup: &settlementBackup{client: client, key: key}}
	for attempt := 0; attempt < 2; attempt++ {
		if attempt == 1 {
			// 模拟 PG 已提交，而前一实例在清除备用副本之前失联。
			if err := client.HSet(ctx, key, entry.RequestID, snapshot).Err(); err != nil {
				t.Fatal(err)
			}
		}
		if err := restarted.backup.restore(ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := restarted.retrySettlements(ctx); err != nil {
			t.Fatal(err)
		}
		var applied model.BillingRecord
		if err := db.Where("request_id = ?", entry.RequestID).Take(&applied).Error; err != nil {
			t.Fatal(err)
		}
		if applied.InputTokens != entry.InputTokens || applied.OutputTokens != entry.OutputTokens {
			t.Fatalf("lost recovered usage: %+v", applied)
		}
		if err := db.First(&user, user.ID).Error; err != nil {
			t.Fatal(err)
		}
		requireMoney(t, user.Balance, "8.75")
		if pending, err := client.HLen(ctx, key).Result(); pending != 0 || err != nil {
			t.Fatalf("Redis pending count=%d, err=%v", pending, err)
		}
	}
}
