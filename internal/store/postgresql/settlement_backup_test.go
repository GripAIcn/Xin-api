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
	"gorm.io/gorm/clause"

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
	err := repo.CreateWithBilling(WithRequestLedger(timeout, repo.backup.LedgerID()), &entry, &bill, payload)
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
	if err := ClaimLegacySettlement(ctx, b.db, client, a.backup.ledgerID, requestID); err == nil {
		t.Fatal("claimed legacy settlement with mismatched target ledger")
	}
	if err := ClaimLegacySettlement(ctx, a.db, client, a.backup.ledgerID, requestID); err != nil {
		t.Fatal(err)
	}
	if err := ClaimLegacySettlement(ctx, b.db, client, b.backup.ledgerID, requestID); !errors.Is(err, redis.Nil) {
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

func TestClonedPendingSettlementsKeepTheirOriginalOwner(t *testing.T) {
	ctx := context.Background()
	client := settlementTestRedis(t)
	source := backupTestLedger(t, client)
	clone := backupTestLedger(t, client)
	userID := int64(1)
	for _, repo := range []*logRepo{source, clone} {
		user := model.User{ID: 1, Username: "subscriber", Password: "unused", Balance: model.MoneyFromFloat(10)}
		if err := repo.db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func(id string) settlementSnapshot {
		return settlementSnapshot{
			Log:     model.RequestLog{RequestID: id, UserID: &userID, Model: "m", LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess},
			Billing: model.BillingRecord{RequestID: id, UserID: userID, Model: "m", Currency: model.CurrencyCNY, SettleCost: model.MoneyFromFloat(1.25)},
		}
	}
	recovered := snapshot("redis-handoff")
	_ = source.backup.store(ctx, &recovered, errors.New("database temporarily unavailable"))
	if err := source.backup.restore(ctx, source.db); err != nil {
		t.Fatal(err)
	}
	// Block the balance update so a normal foreground request also leaves a PG job.
	lock := source.db.Begin()
	defer lock.Rollback()
	if err := lock.Exec("SELECT id FROM users FOR UPDATE").Error; err != nil {
		t.Fatal(err)
	}
	s := snapshot("foreground")
	limited, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	err := source.CreateWithBilling(WithRequestLedger(limited, source.backup.LedgerID()), &s.Log, &s.Billing, nil)
	cancel()
	if err == nil {
		t.Fatal("foreground debit should have timed out")
	}
	if err := lock.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	// Legacy writers omit the owner; this is also the representation after adding a nullable column.
	legacy := snapshot("unowned")
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.db.Exec("INSERT INTO pending_settlements(request_id,snapshot) VALUES (?,?)", legacy.Log.RequestID, raw).Error; err != nil {
		t.Fatal(err)
	}

	// A full clone includes the pending rows and the source ledger identity.
	var jobs []model.PendingSettlement
	if err := source.db.Find(&jobs).Error; err != nil || len(jobs) != 3 {
		t.Fatalf("pending=%v, err=%v", jobs, err)
	}
	if err := clone.db.Create(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	if err := clone.db.Exec("UPDATE settlement_ledgers SET ledger_id = ? WHERE slot=1", source.backup.LedgerID()).Error; err != nil {
		t.Fatal(err)
	}
	if err := clone.db.Exec("UPDATE settlement_ledgers SET ledger_id=gen_random_uuid() WHERE slot=1").Error; err != nil {
		t.Fatal(err)
	}
	clone.backup = openTestBackup(t, clone.db, client)
	if err := clone.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		// The debit transaction must still reject a stale recovery worker that already listed the job.
		if _, err := clone.applySettlement(ctx, job.RequestID, clause.Locking{Strength: "UPDATE"}); err == nil {
			t.Fatalf("clone accepted job %s", job.RequestID)
		}
	}

	checkBalance := func(repo *logRepo, want string) {
		t.Helper()
		var user model.User
		if err := repo.db.First(&user, userID).Error; err != nil {
			t.Fatal(err)
		}
		requireMoney(t, user.Balance, want)
	}
	checkBalance(clone, "10")
	if err := ClaimLegacyPGSettlement(ctx, clone.db, clone.backup.LedgerID(), recovered.Log.RequestID); err == nil {
		t.Fatal("claim reassigned an already-owned row")
	}
	if err := ClaimLegacyPGSettlement(ctx, clone.db, source.backup.LedgerID(), legacy.Log.RequestID); err == nil {
		t.Fatal("claimed an unowned row against the wrong ledger")
	}
	if err := source.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	checkBalance(source, "7.5")
	if err := ClaimLegacyPGSettlement(ctx, source.db, source.backup.LedgerID(), legacy.Log.RequestID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := source.retrySettlements(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkBalance(source, "6.25")

	// Local traffic still works in the independent copy while foreign and unowned jobs remain intact.
	local := snapshot("new-request")
	if err := clone.CreateWithBilling(WithRequestLedger(ctx, clone.backup.LedgerID()), &local.Log, &local.Billing, nil); err != nil {
		t.Fatal(err)
	}
	checkBalance(clone, "8.75")
	var kept int64
	if err := clone.db.Model(&model.PendingSettlement{}).Count(&kept).Error; err != nil || kept != 3 {
		t.Fatalf("retained jobs=%d err=%v", kept, err)
	}

	// A copied row and a local Redis job can share an ID. Keep that Redis job for
	// investigation while still transferring and acknowledging unrelated jobs.
	stored := snapshot("local-redis")
	_ = clone.backup.store(ctx, &stored, errors.New("unavailable"))
	_ = clone.backup.store(ctx, &recovered, errors.New("unavailable"))
	t.Cleanup(func() { _ = client.Del(ctx, clone.backup.key).Err() })
	if err := clone.backup.restore(ctx, clone.db); err == nil {
		t.Fatal("foreign PG request ID conflict was not reported")
	}
	if left, err := client.HKeys(ctx, clone.backup.key).Result(); err != nil || len(left) != 1 || left[0] != recovered.Log.RequestID {
		t.Fatalf("Redis retained %v after partial transfer, err=%v", left, err)
	}
	if err := clone.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	checkBalance(clone, "7.5")
}

func TestPostgresOwnerMigrationPreservesUnclaimedLegacyRows(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	// This is the table layout of the release immediately before ledger ownership.
	if err := db.Exec("CREATE TABLE pending_settlements(request_id varchar(64) PRIMARY KEY, snapshot bytea NOT NULL, last_error text)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO pending_settlements VALUES ('historical', ?, NULL)", []byte("{}")).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.SettlementLedger{}, &model.PendingSettlement{}); err != nil {
		t.Fatal(err)
	}
	openTestBackup(t, db, nil)
	if err := (&logRepo{db: db}).retrySettlements(context.Background()); err != nil {
		t.Fatal(err)
	}
	var job model.PendingSettlement
	if err := db.First(&job, "request_id = ?", "historical").Error; err != nil || job.LedgerID != nil || job.LastError != nil {
		t.Fatalf("migration assigned or processed a historical job: %+v, err=%v", job, err)
	}
}
