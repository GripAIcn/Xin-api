package postgresql

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"

	"Xin-api/internal/model"
)

// The gateway can acquire connections to different databases across statements
// during a cutover. Both test ledgers deliberately have the same numeric IDs and
// credential, but different customers, endpoints and rates.
func TestCutoverKeepsAuthorizedUsageInItsOriginalLedger(t *testing.T) {
	ctx := context.Background()
	cache := settlementTestRedis(t)
	a, b := backupTestLedger(t, cache), backupTestLedger(t, cache)
	hash := model.HashApiKey("shared-test-credential")
	for _, tc := range []struct {
		repo *logRepo
		name string
		rate float64
	}{{a, "source", 7}, {b, "clone", 9}} {
		db := tc.repo.db
		if err := db.AutoMigrate(&model.ApiKey{}, &model.Channel{}, &model.Model{},
			&model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}); err != nil {
			t.Fatal(err)
		}
		for _, row := range []any{
			&model.User{ID: 1, Username: tc.name, Password: "unused", Balance: model.MoneyFromFloat(10)},
			&model.ApiKey{ID: 1, Name: tc.name, KeyHash: hash, UserID: 1},
			&model.Channel{ID: 1, Name: tc.name, Provider: "openai", Protocol: model.StringArray{"chat"}},
			&model.Model{ChannelID: 1, Name: "m", UpstreamModel: tc.name},
			&model.ExchangeRate{FromCurrency: "USD", ToCurrency: "CNY", Rate: model.MoneyFromFloat(tc.rate), Source: model.ExchangeRateSourceManual},
		} {
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	owner := WithRequestLedger(ctx, a.backup.LedgerID())
	key, err := NewApiKeyRepo(a.db).GetByKeyHash(owner, hash)
	if err != nil || key == nil || key.Name != "source" {
		t.Fatalf("valid credential: %+v %v", key, err)
	}
	key, err = NewApiKeyRepo(b.db).GetByKeyHash(owner, hash)
	if !errors.Is(err, ErrLedgerChanged) || key != nil {
		t.Fatalf("authenticated clone key: %+v %v", key, err)
	}
	// Cutover after authentication but before selecting an upstream must not
	// mix B's account, routing data or currency rate into A's request.
	customer, err := NewUserRepo(b.db).GetByID(owner, 1)
	if err != nil || customer != nil {
		t.Fatalf("read clone customer: %+v %v", customer, err)
	}
	channels := NewChannelRepo(b.db)
	list, err := channels.ListActiveByModel(owner, "m")
	if err != nil || len(list) != 0 {
		t.Fatalf("read clone channels: %+v %v", list, err)
	}
	route, err := channels.ResolveModelRoute(owner, 1, "m", "")
	if !errors.Is(err, gorm.ErrRecordNotFound) || route != nil {
		t.Fatalf("read clone route: %+v %v", route, err)
	}
	rate, err := NewExchangeRateRepo(b.db).Get(owner, "USD", "CNY")
	if err != nil || rate != nil {
		t.Fatalf("read clone rate: %+v %v", rate, err)
	}

	staleGateway := NewLogRepo(b.db, a.backup)
	userID := int64(1)
	entry := model.RequestLog{RequestID: "inflight", UserID: &userID, Model: "m", LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess}
	bill := model.BillingRecord{RequestID: entry.RequestID, UserID: userID, Model: "m", Currency: model.CurrencyCNY, SettleCost: model.MoneyFromFloat(1.25)}
	// A request without verified ownership, or one from another ledger, must
	// never create a pending charge in the startup ledger's fallback queue.
	for _, unverified := range []context.Context{ctx, WithRequestLedger(ctx, b.backup.LedgerID())} {
		if err := staleGateway.CreateWithBilling(unverified, &entry, &bill, nil); err == nil {
			t.Fatal("accepted foreign/unverified usage")
		}
	}
	if n, err := cache.HLen(ctx, a.backup.key).Result(); err != nil || n != 0 {
		t.Fatalf("A has %d unverified jobs: %v", n, err)
	}
	// Consumption which already went upstream on A must still enqueue for A
	// even when the first PG write lands on a live but different ledger.
	err = staleGateway.CreateWithBilling(owner, &entry, &bill, nil)
	if !errors.Is(err, ErrLedgerChanged) {
		t.Fatalf("expected mismatch and Redis handoff, got %v", err)
	}
	for range 2 {
		if err := a.backup.restore(ctx, a.db); err != nil {
			t.Fatal(err)
		}
		if err := a.retrySettlements(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		repo    *logRepo
		balance string
		bills   int64
	}{{a, "8.75", 1}, {b, "10", 0}} {
		var customer model.User
		if err := tc.repo.db.First(&customer, 1).Error; err != nil {
			t.Fatal(err)
		}
		requireMoney(t, customer.Balance, tc.balance)
		var n int64
		if err := tc.repo.db.Model(&model.BillingRecord{}).Count(&n).Error; err != nil || n != tc.bills {
			t.Fatalf("got %d bills, want %d: %v", n, tc.bills, err)
		}
	}
}
