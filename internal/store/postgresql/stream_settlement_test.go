package postgresql

import (
	"context"
	"errors"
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
	if err := db.AutoMigrate(&model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.RequestPayload{}, &model.PendingSettlement{}); err != nil {
		t.Fatal(err)
	}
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
			if err := db.AutoMigrate(&model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.RequestPayload{}, &model.PendingSettlement{}); err != nil {
				t.Fatal(err)
			}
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
