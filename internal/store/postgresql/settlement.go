package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/internal/model"
)

// Existing workers only claim jobs with last_error IS NULL. Keep versioned
// postings out of that queue until all nodes understand their price fields.
const pricedV1Marker = "pending_priced_v1"

type settlementSnapshot struct {
	Version int                     `json:",omitempty"`
	Review  *model.SettlementReview `json:",omitempty"`
	Log     model.RequestLog
	Billing model.BillingRecord
	Payload *model.RequestPayload
}

func (s settlementSnapshot) needsPricingV1() bool {
	b, l := s.Billing, s.Log
	if b.BillingMode != nil || b.ReconciliationResult != nil || b.CacheWriteShortPrice != nil || b.CacheWriteLongPrice != nil ||
		b.CacheWriteShortTokens != nil || b.CacheWriteLongTokens != nil || b.CacheWriteUnclassifiedTokens != nil ||
		l.RequestedMode != nil || l.ReportedMode != nil || l.CacheWriteShortTokens != nil || l.CacheWriteLongTokens != nil || l.CacheWriteUnclassifiedTokens != nil {
		return true
	}
	for _, p := range []model.Money{b.InputPrice, b.OutputPrice, b.CachedInputPrice, b.CacheCreationPrice} {
		if !p.Equal(p.Truncate(8)) {
			return true
		}
	}
	return false
}

// Lock the ledger row through commit so a rotation cannot race a handoff or a debit.
func lockSettlementLedger(tx *gorm.DB, expected string) (string, error) {
	var ledger model.SettlementLedger
	if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&ledger, 1).Error; err != nil {
		return "", err
	}
	if expected != "" && ledger.LedgerID != expected {
		return "", ErrLedgerChanged
	}
	return ledger.LedgerID, nil
}

func enqueueSettlements(ctx context.Context, db *gorm.DB, expected string, jobs []model.PendingSettlement) ([]string, error) {
	var conflicts []string
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		owner, err := lockSettlementLedger(tx, expected)
		if err != nil {
			return err
		}
		for i := range jobs {
			jobs[i].LedgerID = &owner
		}
		insert := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&jobs)
		if insert.Error != nil || insert.RowsAffected == int64(len(jobs)) {
			return insert.Error
		}
		// Only acknowledge a Redis handoff when conflicting pending IDs also belong to this ledger.
		ids := make([]string, len(jobs))
		for i := range jobs {
			ids[i] = jobs[i].RequestID
		}
		return tx.Model(&model.PendingSettlement{}).Where("request_id IN ? AND ledger_id IS DISTINCT FROM ?", ids, owner).
			Pluck("request_id", &conflicts).Error
	})
	return conflicts, err
}

// CreateWithBilling 在任何可能被余额行锁阻塞的操作之前单独提交快照。
// 快照以请求 ID 去重，多个服务实例和重启后的恢复任务共用同一入账事务。
func (r *logRepo) CreateWithBilling(ctx context.Context, entry *model.RequestLog, bill *model.BillingRecord, payload *model.RequestPayload) error {
	owner := requestLedger(ctx)
	// A Redis fallback needs a proven origin even when PostgreSQL is unreachable.
	if r.backup != nil && r.backup.LedgerID() != owner {
		return fmt.Errorf("consumption has no matching authenticated ledger: %w", ErrLedgerChanged)
	}
	now := time.Now()
	snapshot := settlementSnapshot{Log: *entry, Billing: *bill, Payload: payload}
	if snapshot.needsPricingV1() {
		snapshot.Version = 1
	}
	if snapshot.Log.CreatedAt.IsZero() {
		snapshot.Log.CreatedAt = now
	}
	normalizeSettlementDiagnostics(&snapshot.Log)
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	job := model.PendingSettlement{RequestID: entry.RequestID, Snapshot: data}
	if snapshot.Version == 1 {
		marker := pricedV1Marker
		job.LastError = &marker
	}
	conflicts, err := enqueueSettlements(ctx, r.db, owner, []model.PendingSettlement{job})
	if err != nil {
		return r.backup.store(ctx, &snapshot, err)
	}
	if len(conflicts) > 0 {
		return r.backup.store(ctx, &snapshot, errors.New("pending request ID belongs to a foreign or unclaimed settlement"))
	}

	settled, err := r.applySettlement(ctx, job.RequestID, clause.Locking{Strength: "UPDATE"})
	if err != nil {
		return fmt.Errorf("apply queued settlement: %w", err)
	}
	if settled == nil {
		// 恢复任务可能刚好在前台入队后完成扣款并删除了任务。
		settled = &snapshot
		if err := onRequestLedger(ctx, r.db, func(tx *gorm.DB) error { return readSettled(tx, settled) }); err != nil {
			return err
		}
	}
	if settled.Billing.UserID != bill.UserID || settled.Billing.Model != bill.Model {
		return errors.New("settlement request ID belongs to another model or user")
	}
	*entry, *bill = settled.Log, settled.Billing
	return nil
}

func readSettled(tx *gorm.DB, snapshot *settlementSnapshot) error {
	var entry model.RequestLog
	if err := tx.Where("request_id = ? AND log_type = ? AND user_id = ? AND model = ?",
		snapshot.Log.RequestID, model.LogTypeConsumption, snapshot.Billing.UserID, snapshot.Billing.Model).Take(&entry).Error; err != nil {
		return err
	}
	var bill model.BillingRecord
	if err := tx.Where("request_id = ? AND user_id = ?", entry.RequestID, snapshot.Billing.UserID).Take(&bill).Error; err != nil {
		return err
	}
	snapshot.Log, snapshot.Billing = entry, bill
	return nil
}

// These labels come from the upstream response or local node configuration.
// Historical queued snapshots pass through the same normalization during replay.
func normalizeSettlementDiagnostics(entry *model.RequestLog) {
	entry.RequestedMode = diagnosticText(entry.RequestedMode, 64)
	entry.ReportedMode = diagnosticText(entry.ReportedMode, 64)
	entry.UpstreamReqID = diagnosticText(entry.UpstreamReqID, 128)
	entry.FinishReason = diagnosticText(entry.FinishReason, 64)
	entry.GatewayNode = diagnosticText(entry.GatewayNode, 128)
	entry.ErrorType = diagnosticText(entry.ErrorType, 64)
	entry.ErrorCode = diagnosticText(entry.ErrorCode, 64)
	entry.ErrorMessage = diagnosticText(entry.ErrorMessage, 0)
}

func diagnosticText(value *string, maxChars int) *string {
	if value == nil {
		return nil
	}
	s := *value
	if maxChars > 0 {
		count := 0
		for index := range s {
			if count == maxChars {
				s = s[:index]
				break
			}
			count++
		}
	}
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\x00", "�")
	return &s
}

var errInvalidSnapshot = errors.New("invalid settlement snapshot")

func permanentSettlementError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, errInvalidSnapshot) || errors.Is(err, gorm.ErrRecordNotFound) ||
		errors.Is(err, gorm.ErrCheckConstraintViolated) || errors.Is(err, gorm.ErrDuplicatedKey) || errors.Is(err, gorm.ErrForeignKeyViolated) ||
		(errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")))
}

func (r *logRepo) applySettlement(ctx context.Context, requestID string, rowLock clause.Locking) (*settlementSnapshot, error) {
	var settled *settlementSnapshot
	var raw []byte
	var owner string
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		expected := requestLedger(ctx)
		if expected == "" {
			expected = r.backup.LedgerID()
		}
		owner, err = lockSettlementLedger(tx, expected)
		if err != nil {
			return err
		}
		var job model.PendingSettlement
		err = tx.Clauses(rowLock).Where("request_id = ?", requestID).Take(&job).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if job.LedgerID == nil || *job.LedgerID != owner {
			return errors.New("pending settlement does not belong to the connected ledger")
		}
		if job.LastError != nil && *job.LastError != pricedV1Marker {
			return fmt.Errorf("settlement needs manual repair: %s", *job.LastError)
		}
		raw = job.Snapshot
		var snapshot settlementSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			return fmt.Errorf("%w: %v", errInvalidSnapshot, err)
		}
		if snapshot.Log.RequestID != requestID || snapshot.Billing.RequestID != requestID ||
			snapshot.Log.UserID == nil || *snapshot.Log.UserID != snapshot.Billing.UserID ||
			snapshot.Log.Model != snapshot.Billing.Model {
			return fmt.Errorf("%w: request, user or model mismatch", errInvalidSnapshot)
		}
		if snapshot.Review != nil || snapshot.Version > 1 {
			return fmt.Errorf("%w: snapshot requires a different settlement path", errInvalidSnapshot)
		}
		normalizeSettlementDiagnostics(&snapshot.Log)
		insert := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "request_id"}}, DoNothing: true}).Create(&snapshot.Log)
		if insert.Error != nil {
			return insert.Error
		}
		if insert.RowsAffected == 0 {
			// 包括引入待结算表前已经完成的请求。
			if err := readSettled(tx, &snapshot); err != nil {
				return err
			}
		} else if err := debitUser(tx, &snapshot.Billing, rowLock); err != nil {
			return err
		}
		settled = &snapshot
		return tx.Delete(&job).Error
	})
	if err != nil {
		if raw != nil && permanentSettlementError(err) {
			mark := requestRows(WithRequestLedger(ctx, owner), r.db).Model(&model.PendingSettlement{}).
				Where("request_id = ? AND ledger_id = ? AND snapshot = ? AND (last_error IS NULL OR last_error = ?)", requestID, owner, raw, pricedV1Marker).Update("last_error", err.Error())
			if mark.Error != nil {
				return nil, errors.Join(err, mark.Error)
			}
			return nil, fmt.Errorf("settlement needs manual repair: %w", err)
		}
		return nil, err
	}
	if settled != nil && settled.Payload != nil {
		// Optional diagnostics may time out independently after the debit commits.
		settled.Payload.CreatedAt = settled.Log.CreatedAt
		if err := r.CreatePayload(WithRequestLedger(ctx, owner), settled.Payload); err != nil {
			log.Printf("[billing] write request payload %s: %v", requestID, err)
		}
	}
	return settled, nil
}

func debitUser(tx *gorm.DB, bill *model.BillingRecord, rowLock clause.Locking) error {
	if bill.SettleCurrency == "" {
		bill.SettleCurrency = model.CurrencyCNY
	}
	var user model.User
	if err := tx.Clauses(rowLock).
		Select("id", "balance").First(&user, bill.UserID).Error; err != nil {
		return err
	}
	// Stamp the posting after obtaining the balance lock, including older snapshots
	// that contain the request time in Billing.CreatedAt.
	if err := tx.Raw("SELECT clock_timestamp()").Scan(&bill.CreatedAt).Error; err != nil {
		return err
	}
	before := user.Balance
	bill.BalanceBefore = &before
	after := before
	if bill.Status != model.BillingStatusFailed {
		// 允许扣成负数；按余额列能表示的精度统一取整，再计算前后余额。
		bill.SettleCost = model.NewMoney(bill.SettleCost.Round(8))
		after = model.NewMoney(before.Sub(bill.SettleCost.Decimal))
		if err := tx.Model(&user).Update("balance", after).Error; err != nil {
			return err
		}
	}
	bill.BalanceAfter = &after
	return tx.Create(bill).Error
}

// RunSettlementRecovery 启动时立即恢复已持久化的请求，之后定期重试。
// 按主键游标遍历，每笔单独限时，持续被锁的账户不会挡住其他账户。
func RunSettlementRecovery(ctx context.Context, db *gorm.DB, backup *SettlementBackup) {
	repo := &logRepo{db: db, backup: backup}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := repo.backup.restore(ctx, db); err != nil && ctx.Err() == nil {
			log.Printf("[billing] transfer Redis settlements to PostgreSQL: %v", err)
		}
		if err := repo.retrySettlements(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[billing] list pending settlements: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *logRepo) retrySettlements(ctx context.Context) error {
	const batchSize = 100
	cursor := ""
	for {
		var ids []string
		if err := r.db.WithContext(ctx).Model(&model.PendingSettlement{}).
			Where("ledger_id = (SELECT ledger_id FROM settlement_ledgers WHERE slot = 1) AND request_id > ? AND (last_error IS NULL OR last_error = ?)", cursor, pricedV1Marker).Order("request_id").Limit(batchSize).Pluck("request_id", &ids).Error; err != nil {
			return err
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, err := r.applySettlement(attempt, id, clause.Locking{Strength: "UPDATE", Options: "NOWAIT"})
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Printf("[billing] retry settlement %s: %v", id, err)
			}
		}
		if len(ids) < batchSize {
			return nil
		}
		cursor = ids[len(ids)-1]
	}
}
