package postgresql

import (
	"testing"

	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

// Start with a legacy table rather than pre-migrating the new model so the test
// sees old IDs, precision, name uniqueness and a live price binding.
func TestTierPricingMigrationPreservesLedger(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.Exec(`CREATE TABLE model_prices(
		id bigserial PRIMARY KEY, name varchar(128) NOT NULL UNIQUE, currency varchar(16) NOT NULL DEFAULT 'USD',
		status varchar(32) NOT NULL DEFAULT 'active',input_price numeric(20,8) NOT NULL DEFAULT 0,
		output_price numeric(20,8) NOT NULL DEFAULT 0,cached_input_price numeric(20,8) NOT NULL DEFAULT 0,
		cache_creation_price numeric(20,8) NOT NULL DEFAULT 0,created_at timestamptz,updated_at timestamptz);
		INSERT INTO model_prices(id,name,output_price) VALUES (100,'legacy',2.12345678)`).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := migrateLedgerSchema(db, false); err != nil {
			t.Fatal(err)
		}
	}
	fields := map[string][]string{
		"model_prices":    {"tier_min_input_tokens", "service_mode", "mode_multiplier", "cache_write_short_price", "cache_write_long_price"},
		"request_logs":    {"requested_mode", "reported_mode", "cache_write_short_tokens", "cache_write_long_tokens", "cache_write_unclassified_tokens"},
		"billing_records": {"billing_mode", "reconciliation_result", "cache_write_short_tokens", "cache_write_long_tokens", "cache_write_unclassified_tokens", "cache_write_short_price", "cache_write_long_price"},
	}
	for table, want := range fields {
		var n int64
		if err := db.Table("information_schema.columns").Where("table_schema=current_schema() AND table_name=? AND column_name IN ?", table, want).Count(&n).Error; err != nil || int(n) != len(want) {
			t.Fatalf("%s migration created %d of %d columns: %v", table, n, len(want), err)
		}
	}
	var base model.ModelPrice
	if err := db.Take(&base, 100).Error; err != nil {
		t.Fatal(err)
	}
	if base.Name != "legacy" || base.TierMinInputTokens != 0 || base.ServiceMode != "standard" || base.OutputPrice.String() != "2.12345678" || base.ModeMultiplier.String() != "1" {
		t.Fatalf("legacy row changed: %+v", base)
	}
	if err := db.Exec("INSERT INTO model_prices (name,tier_min_input_tokens) VALUES ('legacy',101)").Error; err == nil {
		t.Fatal("legacy name uniqueness lost before cutover")
	}
	b := model.ModelPriceBinding{ModelID: 42, ModelPriceID: 100}
	if err := db.Create(&b).Error; err != nil {
		t.Fatal(err)
	}
	// Simulate an old node posting a request after expansion and before cutover.
	const oldRequestID = "old-writer-usage"
	oldUnit := model.MoneyFromFloat(1.23456789)
	oldAmount := model.MoneyFromFloat(0.12345679)
	entry := model.RequestLog{RequestID: oldRequestID, Model: "legacy", LogType: model.LogTypeConsumption,
		Status: model.LogStatusSuccess, UsageSource: model.UsageSourceUpstream, InputTokens: 100000, CacheCreationTokens: 100000, TotalCost: oldAmount}
	record := model.BillingRecord{RequestID: oldRequestID, Model: "legacy", UserID: 1, Currency: model.CurrencyCNY,
		InputTokens: 100000, CacheCreationTokens: 100000, CacheCreationPrice: oldUnit, TotalCost: oldAmount, SettleCost: oldAmount}
	if err := db.Create(&entry).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateLedgerSchema(db, true); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO model_prices (name,tier_min_input_tokens,service_mode,mode_multiplier,input_price,output_price,cached_input_price,cache_creation_price) VALUES ('legacy',0,'fast',0,NULL,NULL,NULL,NULL)").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateLedgerSchema(db, false); err != nil {
		t.Fatal(err)
	}
	if err := db.Take(&b, b.ID).Error; err != nil || b.ModelPriceID != 100 {
		t.Fatalf("binding changed: %+v, %v", b, err)
	}
	var history model.BillingRecord
	if err := db.Take(&history, record.ID).Error; err != nil || history.CacheCreationTokens != 100000 ||
		!history.CacheCreationPrice.Equal(oldUnit.Decimal) || !history.SettleCost.Equal(oldAmount.Decimal) ||
		history.BillingMode != nil || history.ReconciliationResult != nil || history.CacheWriteShortPrice != nil ||
		history.CacheWriteLongPrice != nil || history.CacheWriteShortTokens != nil || history.CacheWriteLongTokens != nil || history.CacheWriteUnclassifiedTokens != nil {
		t.Fatalf("historical bill changed at cutover: %+v, %v", history, err)
	}
	var log model.RequestLog
	if err := db.Take(&log, entry.ID).Error; err != nil || log.CacheCreationTokens != 100000 || !log.TotalCost.Equal(oldAmount.Decimal) ||
		log.RequestedMode != nil || log.ReportedMode != nil || log.CacheWriteShortTokens != nil || log.CacheWriteLongTokens != nil || log.CacheWriteUnclassifiedTokens != nil {
		t.Fatalf("historical metering changed at cutover: %+v, %v", log, err)
	}
	var scale int
	if err := db.Raw("SELECT numeric_scale FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='billing_records' AND column_name='input_price'").Scan(&scale).Error; err != nil || scale != 12 {
		t.Fatalf("precision = %d, %v", scale, err)
	}
	if err := db.Exec("INSERT INTO model_prices (name,tier_min_input_tokens) VALUES ('legacy',0)").Error; err == nil {
		t.Fatal("duplicate anchor allowed")
	}
	targetType, requestID := "billing_request", "req_x"
	for _, action := range []string{"registered", "reconciliation_closed", "late_evidence"} {
		if err := db.Create(&model.AuditLog{TargetType: &targetType, TargetID: &requestID, Action: action, Result: "success"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.AuditLog{TargetType: &targetType, TargetID: &requestID, Action: "reconciliation_closed", Result: "success"}).Error; err == nil {
		t.Fatal("duplicate final audit allowed")
	}
}
