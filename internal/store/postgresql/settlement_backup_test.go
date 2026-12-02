package postgresql

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

func settlementTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	addr := os.Getenv("XIN_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set XIN_TEST_REDIS_ADDR to run Redis settlement recovery test")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func openTestBackup(t *testing.T, db *gorm.DB, client *redis.Client) *SettlementBackup {
	t.Helper()
	backup, err := OpenSettlementBackup(db, client)
	if err != nil {
		t.Fatal(err)
	}
	return backup
}

func backupTestLedger(t *testing.T, client *redis.Client) *logRepo {
	t.Helper()
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.PendingSettlement{}, &model.RequestLog{}, &model.BillingRecord{}, &model.User{}, &model.SettlementLedger{}); err != nil {
		t.Fatal(err)
	}
	backup := openTestBackup(t, db, client)
	t.Cleanup(func() { _ = client.Del(context.Background(), backup.key).Err() })
	return &logRepo{db: db, backup: backup}
}

func TestPostgresInitialSettlementTimeoutRecoversFromRedis(t *testing.T) {
	ctx := context.Background()
	client := settlementTestRedis(t)
	repo := backupTestLedger(t, client)
	db, key := repo.db, repo.backup.key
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
	restarted := &logRepo{db: db, backup: openTestBackup(t, db, client)}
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

func TestRedisSettlementsBelongToOnePostgresLedger(t *testing.T) {
	ctx := context.Background()
	client := settlementTestRedis(t)
	a, b := backupTestLedger(t, client), backupTestLedger(t, client)
	if a.backup.ledgerID == b.backup.ledgerID {
		t.Fatal("independent PostgreSQL schemas received the same ledger ID")
	}
	for _, repo := range []*logRepo{a, b} {
		user := model.User{ID: 1, Username: "same-user", Password: "unused", Balance: model.MoneyFromFloat(10)}
		if err := repo.db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	userID := int64(1)
	requestID := uuid.NewString()
	snapshot := settlementSnapshot{
		Log:     model.RequestLog{RequestID: requestID, UserID: &userID, Model: "test", LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess},
		Billing: model.BillingRecord{RequestID: requestID, UserID: userID, Model: "test", Currency: model.CurrencyCNY, SettleCost: model.MoneyFromFloat(1.25)},
	}
	_ = a.backup.store(ctx, &snapshot, errors.New("unavailable"))
	if err := b.backup.restore(ctx, b.db); err != nil {
		t.Fatal(err)
	}
	if err := a.backup.restore(ctx, b.db); err == nil {
		t.Fatal("restored into wrong PostgreSQL ledger")
	}
	entry, err := client.HGet(ctx, a.backup.key, requestID).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	// Even an envelope accidentally copied into B's hash cannot be acknowledged.
	if err := client.HSet(ctx, b.backup.key, requestID, entry).Err(); err != nil {
		t.Fatal(err)
	}
	if err := b.backup.restore(ctx, b.db); err == nil {
		t.Fatal("accepted foreign envelope")
	}
	if exists, err := client.HExists(ctx, b.backup.key, requestID).Result(); err != nil || !exists {
		t.Fatalf("foreign envelope removed: exists=%v err=%v", exists, err)
	}

	restarted := openTestBackup(t, a.db, client)
	if err := restarted.restore(ctx, a.db); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []*logRepo{a, b} {
		if err := repo.retrySettlements(ctx); err != nil {
			t.Fatal(err)
		}
		var user model.User
		if err := repo.db.First(&user, userID).Error; err != nil {
			t.Fatal(err)
		}
		balance := "8.75"
		if repo == b {
			balance = "10"
		}
		requireMoney(t, user.Balance, balance)
	}
}

func TestRedisLegacySettlementRequiresExplicitLedgerAndRequest(t *testing.T) {
	client := settlementTestRedis(t)
	a, b := backupTestLedger(t, client), backupTestLedger(t, client)
	ctx := context.Background()
	requestID := uuid.NewString()
	old := settlementSnapshot{Log: model.RequestLog{RequestID: requestID}, Billing: model.BillingRecord{RequestID: requestID}}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.HDel(ctx, legacySettlementKey, requestID).Err() })
	if err := client.HSet(ctx, legacySettlementKey, requestID, data).Err(); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []*logRepo{a, b} {
		if err := repo.backup.restore(ctx, repo.db); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.backup.ClaimLegacySettlement(ctx, a.backup.ledgerID, requestID); err == nil {
		t.Fatal("claimed legacy settlement with mismatched target ledger")
	}
	if err := a.backup.ClaimLegacySettlement(ctx, a.backup.ledgerID, requestID); err != nil {
		t.Fatal(err)
	}
	if err := b.backup.ClaimLegacySettlement(ctx, b.backup.ledgerID, requestID); !errors.Is(err, redis.Nil) {
		t.Fatalf("legacy request could be claimed twice: %v", err)
	}
	if err := a.backup.restore(ctx, a.db); err != nil {
		t.Fatal(err)
	}
	var job model.PendingSettlement
	if err := a.db.First(&job, "request_id = ?", requestID).Error; err != nil || !bytes.Equal(job.Snapshot, data) {
		t.Fatalf("original snapshot not preserved: err=%v", err)
	}
}
