package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

// A result can arrive after the client has gone away. Replaying the same result must
// return the original ledger entry, with one debit and one payload for that request.
func TestPostgresStreamSettlementReplay(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.RequestPayload{}, &model.PendingSettlement{}, &model.SettlementLedger{}); err != nil {
		t.Fatal(err)
	}
	openTestBackup(t, db, nil)
	user := model.User{Username: "stream-user", Password: "unused", Balance: model.MoneyFromFloat(10), Currency: model.CurrencyCNY}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := NewLogRepo(db, nil)
	userID := int64(user.ID)
	client := model.CancelledByClient
	var originalID int64
	for attempt := 0; attempt < 2; attempt++ {
		log := model.RequestLog{
			RequestID: "same-stream", Model: "test", UserID: &userID,
			LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess, IsStream: true,
			IsCancelled: true, CancelledBy: &client, InputTokens: 10, OutputTokens: 42,
		}
		bill := model.BillingRecord{
			RequestID: log.RequestID, Model: log.Model, UserID: userID,
			Currency: model.CurrencyCNY, SettleCost: model.MoneyFromFloat(1.25),
			InputTokens: log.InputTokens, OutputTokens: log.OutputTokens,
		}
		if err := repo.CreateWithBilling(ctx, &log, &bill, nil); err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			originalID = bill.ID
		}
		if bill.ID != originalID || bill.BalanceAfter == nil || bill.BalanceBefore == nil {
			t.Fatalf("missing original settlement on attempt %d: %+v", attempt+1, bill)
		}
		requireMoney(t, *bill.BalanceBefore, "10")
		requireMoney(t, *bill.BalanceAfter, "8.75")
		payload := model.RequestPayload{RequestID: log.RequestID, CreatedAt: log.CreatedAt}
		if err := repo.CreatePayload(ctx, &payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.First(&user, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	requireMoney(t, user.Balance, "8.75")
	for _, table := range []any{&model.RequestLog{}, &model.BillingRecord{}, &model.RequestPayload{}} {
		var count int64
		if err := db.Model(table).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("%T: want one row, got %d, error %v", table, count, err)
		}
	}
}

func TestPostgresSettlementRecoversAfterLockAndRestart(t *testing.T) {
	for _, tc := range []struct {
		name string
		lock string
	}{
		{"user balance row locked", "SELECT id FROM users FOR UPDATE"},
		{"ledger write exceeds deadline", "LOCK TABLE billing_records IN ACCESS EXCLUSIVE MODE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.NewIsolatedPostgres(t)
			if err := db.AutoMigrate(&model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.RequestPayload{}, &model.PendingSettlement{}, &model.SettlementLedger{}); err != nil {
				t.Fatal(err)
			}
			openTestBackup(t, db, nil)
			user := model.User{Username: "locked-user", Password: "unused", Balance: model.MoneyFromFloat(10)}
			if err := db.Create(&user).Error; err != nil {
				t.Fatal(err)
			}
			lock := db.Begin()
			defer lock.Rollback()
			if err := lock.Exec(tc.lock).Error; err != nil {
				t.Fatal(err)
			}

			requestID := "locked-stream"
			userID := int64(user.ID)
			entry := model.RequestLog{
				RequestID: requestID, Model: "test", UserID: &userID, LogType: model.LogTypeConsumption,
				Status: model.LogStatusSuccess, IsStream: true, InputTokens: 10, OutputTokens: 42,
			}
			bill := model.BillingRecord{
				RequestID: requestID, UserID: userID, Model: entry.Model, InputTokens: 10, OutputTokens: 42,
				Currency: model.CurrencyCNY, SettleCost: model.MoneyFromFloat(1.25),
			}
			body := "response"
			payload := &model.RequestPayload{RequestID: requestID, ResponseBody: &body}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			err := NewLogRepo(db, nil).CreateWithBilling(ctx, &entry, &bill, payload)
			timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
			cancel()
			if err == nil || !timedOut {
				t.Fatalf("expected foreground settlement to time out, got %v", err)
			}
			var pending int64
			if err := db.Model(&model.PendingSettlement{}).Count(&pending).Error; err != nil || pending != 1 {
				t.Fatalf("after foreground failure: %d pending settlements, err=%v", pending, err)
			}
			if err := lock.Rollback().Error; err != nil {
				t.Fatal(err)
			}

			// 两个新 worker 独立从数据库恢复，无需重放客户端请求。
			ctx, stop := context.WithCancel(context.Background())
			var workers sync.WaitGroup
			for range 2 {
				workers.Add(1)
				go func() {
					defer workers.Done()
					RunSettlementRecovery(ctx, db, nil)
				}()
			}
			defer func() { stop(); workers.Wait() }()
			deadline := time.Now().Add(3 * time.Second)
			for pending != 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
				if err := db.Model(&model.PendingSettlement{}).Count(&pending).Error; err != nil {
					t.Fatal(err)
				}
			}
			if pending != 0 {
				t.Fatal("worker did not recover persisted settlement on startup")
			}
			// Payloads commit after the ledger. Allow the recovery worker to finish that
			// optional write before checking the payload contents.
			var payloadCount int64
			for payloadCount == 0 && time.Now().Before(deadline) {
				if err := db.Model(&model.RequestPayload{}).Count(&payloadCount).Error; err != nil {
					t.Fatal(err)
				}
				if payloadCount == 0 {
					time.Sleep(10 * time.Millisecond)
				}
			}
			for _, table := range []any{&model.RequestLog{}, &model.BillingRecord{}, &model.RequestPayload{}} {
				var count int64
				if err := db.Model(table).Count(&count).Error; err != nil || count != 1 {
					t.Fatalf("after recovery: %T count=%d err=%v", table, count, err)
				}
			}
			if err := db.First(&user, user.ID).Error; err != nil {
				t.Fatal(err)
			}
			requireMoney(t, user.Balance, "8.75")
			var posted model.BillingRecord
			if err := db.Where("request_id = ?", requestID).Take(&posted).Error; err != nil {
				t.Fatal(err)
			}
			if posted.OutputTokens != 42 || posted.InputTokens != 10 || posted.Status != model.BillingStatusSettled {
				t.Fatalf("incorrect recovered billing: %+v", posted)
			}
			requireMoney(t, *posted.BalanceBefore, "10")
			requireMoney(t, *posted.BalanceAfter, "8.75")
			var saved model.RequestPayload
			if err := db.Where("request_id = ?", requestID).Take(&saved).Error; err != nil || saved.ResponseBody == nil || *saved.ResponseBody != body {
				t.Fatalf("recovered payload=%+v err=%v", saved, err)
			}
		})
	}
}

func settlementFixture(t *testing.T) (*logRepo, settlementSnapshot) {
	t.Helper()
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.PendingSettlement{}, &model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.RequestPayload{}, &model.SettlementLedger{}); err != nil {
		t.Fatal(err)
	}
	backup := openTestBackup(t, db, nil)
	user := model.User{Username: "paying-user", Password: "unused", Balance: model.MoneyFromFloat(10)}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	userID, channelID := int64(user.ID), int64(1)
	entry := model.RequestLog{RequestID: "queued", UserID: &userID, ChannelID: &channelID, Model: "m", LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess, Currency: model.CurrencyCNY}
	return &logRepo{db: db, backup: backup}, settlementSnapshot{Log: entry, Billing: model.BillingRecord{RequestID: entry.RequestID, UserID: userID, ChannelID: &channelID, Model: entry.Model, Currency: model.CurrencyCNY, SettleCost: model.MoneyFromFloat(1.25)}}
}

func TestPostgresDiagnosticLockCannotRollbackDebit(t *testing.T) {
	repo, s := settlementFixture(t)
	lock := repo.db.Begin()
	defer lock.Rollback()
	if err := lock.Exec("LOCK TABLE request_payloads IN ACCESS EXCLUSIVE MODE").Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := repo.CreateWithBilling(WithRequestLedger(ctx, repo.backup.LedgerID()), &s.Log, &s.Billing, &model.RequestPayload{RequestID: s.Log.RequestID}); err != nil {
		t.Fatal(err)
	}
	var bill model.BillingRecord
	if err := repo.db.Where("request_id = ?", s.Log.RequestID).Take(&bill).Error; err != nil {
		t.Fatal(err)
	}
	requireMoney(t, *bill.BalanceAfter, "8.75")
	var pending int64
	if err := repo.db.Model(&model.PendingSettlement{}).Count(&pending).Error; err != nil || pending != 0 {
		t.Fatalf("pending bills=%d, err=%v", pending, err)
	}
}

func TestPostgresLegacySnapshotRepairsLabelsAndHistoricalMetrics(t *testing.T) {
	repo, s := settlementFixture(t)
	db := repo.db
	if err := db.AutoMigrate(&model.Channel{}, &model.ChannelMetric{}, &model.ExchangeRate{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	old := time.Now().UTC().Truncate(time.Minute).Add(-20 * time.Minute)
	s.Log.CreatedAt, s.Billing.CreatedAt = old, old
	ref := "a\x00" + strings.Repeat("界", 140)
	s.Log.UpstreamReqID, s.Log.FinishReason = &ref, &ref
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PendingSettlement{RequestID: s.Log.RequestID, LedgerID: &repo.backup.ledgerID, Snapshot: data}).Error; err != nil {
		t.Fatal(err)
	}

	// A request already represented in the same historical bucket must survive the incremental reaggregation.
	peer := s
	peer.Log.RequestID, peer.Billing.RequestID = "posted-earlier", "posted-earlier"
	if err := repo.CreateWithBilling(WithRequestLedger(ctx, repo.backup.LedgerID()), &peer.Log, &peer.Billing, nil); err != nil {
		t.Fatal(err)
	}
	metrics := NewChannelMetricRepo(db)
	if _, err := metrics.AggregateRange(ctx, old, old.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := repo.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	var posted model.BillingRecord
	if err := db.Where("request_id = ?", s.Log.RequestID).Take(&posted).Error; err != nil {
		t.Fatal(err)
	}
	if !posted.CreatedAt.After(peer.Billing.CreatedAt) {
		t.Fatalf("late posting %s precedes prior debit %s", posted.CreatedAt, peer.Billing.CreatedAt)
	}
	requireMoney(t, *posted.BalanceBefore, "8.75")
	requireMoney(t, *posted.BalanceAfter, "7.5")
	var entry model.RequestLog
	if err := db.Where("request_id = ?", s.Log.RequestID).Take(&entry).Error; err != nil {
		t.Fatal(err)
	}
	if !entry.CreatedAt.Equal(old) || entry.UpstreamReqID == nil || *entry.UpstreamReqID != "a�"+strings.Repeat("界", 126) || entry.FinishReason == nil || *entry.FinishReason != "a�"+strings.Repeat("界", 62) {
		t.Fatalf("legacy snapshot labels or original time were not recovered: %+v", entry)
	}
	end := posted.CreatedAt.Truncate(time.Minute).Add(time.Minute)
	for range 2 {
		if _, err := metrics.AggregateRange(ctx, end.Add(-2*time.Minute), end); err != nil {
			t.Fatal(err)
		}
	}
	var bucket model.ChannelMetric
	if err := db.Where("window_start = ?", old).Take(&bucket).Error; err != nil {
		t.Fatal(err)
	}
	if bucket.RequestCount != 2 || bucket.TotalCost.String() != "2.5" {
		t.Fatalf("historical bucket count=%d cost=%s", bucket.RequestCount, bucket.TotalCost)
	}
}

func TestPostgresInvalidSettlementWaitsForManualRepair(t *testing.T) {
	repo, s := settlementFixture(t)
	ctx := context.Background()
	s.Billing.Status = "unrecognized"
	if err := repo.CreateWithBilling(WithRequestLedger(ctx, repo.backup.LedgerID()), &s.Log, &s.Billing, nil); err == nil {
		t.Fatal("expected rejected billing status")
	}
	var job model.PendingSettlement
	if err := repo.db.First(&job).Error; err != nil || job.LastError == nil {
		t.Fatalf("missing permanent failure detail, job=%+v err=%v", job, err)
	}
	s.Billing.Status = model.BillingStatusSettled
	repaired, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Model(&job).Update("snapshot", repaired).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := repo.db.Model(&model.BillingRecord{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("marked settlement retried automatically: %d, %v", count, err)
	}
	if err := repo.db.Model(&job).Update("last_error", nil).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Model(&model.BillingRecord{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("repaired settlement did not resume: %d, %v", count, err)
	}
}

func TestPostgresSettlementKeepsMismatchedSnapshotForRepair(t *testing.T) {
	repo, snapshot := settlementFixture(t)
	// A mismatched snapshot must never debit the existing account named by the billing row.
	otherUser := snapshot.Billing.UserID + 1
	snapshot.Log.UserID = &otherUser
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.db.Create(&model.PendingSettlement{RequestID: snapshot.Log.RequestID, LedgerID: &repo.backup.ledgerID, Snapshot: data}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.retrySettlements(context.Background()); err != nil {
		t.Fatal(err)
	}
	var job model.PendingSettlement
	if err := repo.db.First(&job).Error; err != nil || job.LastError == nil {
		t.Fatalf("mismatched snapshot was not retained for repair: %+v (%v)", job, err)
	}
	var user model.User
	if err := repo.db.First(&user, snapshot.Billing.UserID).Error; err != nil {
		t.Fatal(err)
	}
	requireMoney(t, user.Balance, "10")
}
