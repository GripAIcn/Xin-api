package postgresql

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

type requestLedgerKey struct{}

// WithRequestLedger identifies the ledger whose credential authorizes this request.
// The data-plane middleware checks the API key in that ledger before dispatch.
func WithRequestLedger(ctx context.Context, ledgerID string) context.Context {
	return context.WithValue(ctx, requestLedgerKey{}, ledgerID)
}

func requestLedger(ctx context.Context) string {
	id, _ := ctx.Value(requestLedgerKey{}).(string)
	return id
}

var ErrLedgerChanged = errors.New("settlement ledger UUID changed")

// Evaluate the guard in the same database statement as the protected data. A
// separate check could borrow a different connection during a database cutover.
func ledgerCondition(ctx context.Context) (string, []any) {
	if id := requestLedger(ctx); id != "" {
		return "EXISTS (SELECT 1 FROM settlement_ledgers WHERE slot = 1 AND ledger_id = ?)", []any{id}
	}
	return "TRUE", nil
}

func requestRows(ctx context.Context, db *gorm.DB) *gorm.DB {
	condition, args := ledgerCondition(ctx)
	return db.WithContext(ctx).Where(condition, args...)
}

// Keep the identity stable through related writes or a multi-statement read.
func onRequestLedger(ctx context.Context, db *gorm.DB, work func(*gorm.DB) error) error {
	db = db.WithContext(ctx)
	if id := requestLedger(ctx); id != "" {
		return db.Transaction(func(tx *gorm.DB) error {
			if _, err := lockSettlementLedger(tx, id); err != nil {
				return err
			}
			return work(tx)
		})
	}
	return work(db)
}
