package postgresql

import (
	"context"
	"testing"

	"Xin-api/internal/model"
)

// A result can arrive after the client has gone away. Replaying the same result must
// return the original ledger entry, with one debit and one payload for that request.
func TestPostgresStreamSettlementReplay(t *testing.T) {
	db := newIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.RequestPayload{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "stream-user", Password: "unused", Balance: model.MoneyFromFloat(10), Currency: model.CurrencyCNY}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := NewLogRepo(db)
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
		if err := repo.CreateWithBilling(ctx, &log, &bill); err != nil {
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
