package postgresql

import (
	_ "embed"

	"gorm.io/gorm"

	"Xin-api/internal/model"
)

// While old binaries can still start, preserve their unique name and numeric scale.
// The final check constraint records cutover permanently in each individual ledger.
type compatiblePrice struct {
	model.ModelPrice
	Name               string      `gorm:"type:varchar(128);not null;unique"`
	InputPrice         model.Money `gorm:"type:numeric(20,8);not null;default:0"`
	OutputPrice        model.Money `gorm:"type:numeric(20,8);not null;default:0"`
	CachedInputPrice   model.Money `gorm:"type:numeric(20,8);not null;default:0"`
	CacheCreationPrice model.Money `gorm:"type:numeric(20,8);not null;default:0"`
}

func (compatiblePrice) TableName() string { return "model_prices" }

type compatibleBill struct {
	model.BillingRecord
	InputPrice         model.Money `gorm:"type:numeric(20,8);not null"`
	OutputPrice        model.Money `gorm:"type:numeric(20,8);not null"`
	CachedInputPrice   model.Money `gorm:"type:numeric(20,8);not null"`
	CacheCreationPrice model.Money `gorm:"type:numeric(20,8);not null"`
}

func (compatibleBill) TableName() string { return "billing_records" }

//go:embed price_plan_enable.sql
var enablePricePlanSQL string

func pricePlansEnabled(tx *gorm.DB) (bool, error) {
	var enabled bool
	err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM pg_constraint
		WHERE conrelid = to_regclass('model_prices') AND conname = 'chk_model_prices_plan_row')`).Scan(&enabled).Error
	return enabled, err
}

func migrateLedgerSchema(db *gorm.DB, enablePlans bool) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(current_schema()), hashtext('context_cache_mode_pricing_v1'))").Error; err != nil {
			return err
		}
		fresh := !tx.Migrator().HasTable(&model.ModelPrice{})
		enabled, err := pricePlansEnabled(tx)
		if err != nil {
			return err
		}
		var price, bill any = &compatiblePrice{}, &compatibleBill{}
		if enabled || fresh {
			price, bill = &model.ModelPrice{}, &model.BillingRecord{}
		}
		if err := tx.AutoMigrate(&model.User{}, &model.Channel{}, &model.ApiKey{}, &model.Model{},
			price, &model.ModelPriceBinding{}, &model.RequestLog{}, &model.RequestPayload{},
			bill, &model.PendingSettlement{}, &model.SettlementLedger{}, &model.ChannelMetric{},
			&model.AuditLog{}, &model.ExchangeRate{}); err != nil {
			return err
		}
		if err := tx.Exec(`
CREATE UNIQUE INDEX IF NOT EXISTS uq_model_prices_name_tier_mode
 ON model_prices(name COLLATE "C", tier_min_input_tokens, service_mode);
CREATE UNIQUE INDEX IF NOT EXISTS uq_model_prices_one_long_standard
 ON model_prices(name COLLATE "C") WHERE service_mode = 'standard' AND tier_min_input_tokens > 0;
CREATE INDEX IF NOT EXISTS idx_pending_pricing_request
 ON pending_settlements(ledger_id,request_id) WHERE last_error IN ('pending_priced_v1','awaiting_reconciliation');
CREATE UNIQUE INDEX IF NOT EXISTS uq_audit_logs_billing_request_closed
 ON audit_logs(target_id) WHERE target_type = 'billing_request' AND action = 'reconciliation_closed' AND result = 'success';`).Error; err != nil {
			return err
		}
		if !enabled && (enablePlans || fresh) {
			return tx.Exec(enablePricePlanSQL).Error
		}
		return nil
	})
}
