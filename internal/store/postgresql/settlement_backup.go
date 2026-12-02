package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/internal/model"
)

const legacySettlementKey = "xin:billing:pending_settlements"

// SettlementBackup binds Redis handoff and recovery to the ledger that owns the charge.
type SettlementBackup struct {
	client   *redis.Client
	ledgerID string
	key      string
}

type backupEntry struct {
	LedgerID string          `json:"ledger_id"`
	Snapshot json.RawMessage `json:"snapshot"`
}

// OpenSettlementBackup reads the durable ledger ID before accepting requests so
// the handoff can still identify its owner while PostgreSQL is unavailable.
func OpenSettlementBackup(db *gorm.DB, client *redis.Client) (*SettlementBackup, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db = db.WithContext(ctx)
	ledger := model.SettlementLedger{Slot: 1}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&ledger).Error; err != nil {
		return nil, err
	}
	if err := db.First(&ledger, 1).Error; err != nil {
		return nil, err
	}
	var unowned int64
	inspection, stopInspection := context.WithTimeout(ctx, time.Second)
	err := db.WithContext(inspection).Model(&model.PendingSettlement{}).Where("ledger_id IS NULL").Count(&unowned).Error
	stopInspection()
	if err != nil {
		log.Printf("[billing] inspect legacy PostgreSQL settlements: %v", err)
	} else if unowned > 0 {
		log.Printf("[billing] %d PostgreSQL settlements have no ledger ID; see the deployment guide before claiming them", unowned)
	}
	if client != nil {
		if count, err := client.HLen(ctx, legacySettlementKey).Result(); err == nil && count > 0 {
			log.Printf("[billing] %d legacy Redis settlements have no ledger ID; see the deployment guide before claiming them", count)
		}
	}
	return &SettlementBackup{client: client, ledgerID: ledger.LedgerID, key: legacySettlementKey + ":" + ledger.LedgerID}, nil
}

// LedgerID returns the identity loaded at startup; PG-only callers can omit a Redis backup.
func (b *SettlementBackup) LedgerID() string {
	if b == nil {
		return ""
	}
	return b.ledgerID
}

func (b *SettlementBackup) store(ctx context.Context, snapshot *settlementSnapshot, pgErr error) error {
	if b == nil || b.client == nil {
		return fmt.Errorf("persist settlement: %w", pgErr)
	}
	// 备用存储仅保留账务数据与日志元信息，请求和响应原文可能包含敏感信息。
	copy := *snapshot
	copy.Payload = nil
	key := b.key
	if copy.Review != nil {
		// Older gateways must never interpret an unresolved snapshot as a priced bill.
		key += ":review:v1"
	} else if copy.Version != 0 {
		key += ":priced:v1"
	}
	data, err := json.Marshal(copy)
	if err == nil {
		data, err = json.Marshal(backupEntry{LedgerID: b.ledgerID, Snapshot: data})
	}
	if err == nil {
		// 首次写入可能已经耗尽前台超时，Redis 交接有自己的期限。
		backupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = b.client.HSetNX(backupCtx, key, snapshot.Log.RequestID, data).Err()
	}
	if err != nil {
		return fmt.Errorf("persist settlement failed in PostgreSQL and Redis: %w", errors.Join(pgErr, err))
	}
	return fmt.Errorf("settlement saved in Redis for retry: %w", pgErr)
}

// 在 PostgreSQL 提交之后，仅删除内容仍等于本次读取快照的字段。
var acknowledgeSettlements = redis.NewScript(`
	for i = 1, #ARGV, 2 do
		if redis.call("HGET", KEYS[1], ARGV[i]) == ARGV[i+1] then
			redis.call("HDEL", KEYS[1], ARGV[i])
		end
	end
	return 1`)

func (b *SettlementBackup) restore(ctx context.Context, db *gorm.DB) error {
	if b == nil || b.client == nil {
		return nil
	}
	return errors.Join(b.restoreKey(ctx, db, ""), b.restoreKey(ctx, db, ":priced:v1"), b.restoreKey(ctx, db, ":review:v1"))
}

func (b *SettlementBackup) restoreKey(ctx context.Context, db *gorm.DB, suffix string) error {
	key := b.key + suffix
	var cursor uint64
	var invalid error
	for {
		entries, next, err := b.client.HScan(ctx, key, cursor, "", 64).Result()
		if err != nil {
			return err
		}
		jobs := make([]model.PendingSettlement, 0, len(entries)/2)
		values := make([]string, 0, len(entries)/2)
		for i := 0; i < len(entries); i += 2 {
			var entry backupEntry
			if err := json.Unmarshal([]byte(entries[i+1]), &entry); err != nil || entry.LedgerID != b.ledgerID || !matchesSettlementRequest(entry.Snapshot, entries[i]) {
				invalid = fmt.Errorf("invalid settlement or ledger ID for %q; kept in Redis", entries[i])
				continue
			}
			job := model.PendingSettlement{RequestID: entries[i], Snapshot: entry.Snapshot}
			if suffix == ":priced:v1" {
				marker := pricedV1Marker
				job.LastError = &marker
			}
			jobs = append(jobs, job)
			values = append(values, entries[i+1])
		}
		if len(jobs) > 0 {
			writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			var conflicts []string
			var err error
			if suffix == ":review:v1" {
				for _, job := range jobs {
					if reviewErr := enqueueReview(writeCtx, db, b.ledgerID, job); reviewErr != nil {
						if errors.Is(reviewErr, ErrLedgerChanged) {
							err = reviewErr
							break
						}
						conflicts = append(conflicts, job.RequestID)
						invalid = fmt.Errorf("review %s retained for retry: %w", job.RequestID, reviewErr)
					}
				}
			} else {
				conflicts, err = enqueueSettlements(writeCtx, db, b.ledgerID, jobs)
			}
			cancel()
			if err != nil {
				return err
			}
			args := make([]any, 0, 2*len(jobs))
			for i, job := range jobs {
				if slices.Contains(conflicts, job.RequestID) {
					if suffix != ":review:v1" {
						invalid = fmt.Errorf("PG request %q has a foreign or unknown owner; kept in Redis", job.RequestID)
					}
					continue
				}
				args = append(args, job.RequestID, values[i])
			}
			if len(args) > 0 {
				if err := acknowledgeSettlements.Run(ctx, b.client, []string{key}, args...).Err(); err != nil {
					return err
				}
			}
		}
		if next == 0 {
			return invalid
		}
		cursor = next
	}
}

func matchesSettlementRequest(data []byte, requestID string) bool {
	var ids struct {
		Log, Billing struct {
			RequestID string `json:"request_id"`
		}
	}
	return requestID != "" && json.Unmarshal(data, &ids) == nil && ids.Log.RequestID == requestID && ids.Billing.RequestID == requestID
}

var claimLegacyEntry = redis.NewScript(`
	if redis.call("HGET", KEYS[1], ARGV[1]) ~= ARGV[2] then return 0 end
	local existing = redis.call("HGET", KEYS[2], ARGV[1])
	if existing and existing ~= ARGV[3] then return 0 end
	redis.call("HSET", KEYS[2], ARGV[1], ARGV[3])
	return redis.call("HDEL", KEYS[1], ARGV[1])`)

// ClaimLegacySettlement moves a verified Redis request while holding the destination ledger's identity stable.
func ClaimLegacySettlement(ctx context.Context, db *gorm.DB, client *redis.Client, ledgerID, requestID string) error {
	if ledgerID == "" {
		return errors.New("claim requires a ledger UUID")
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockSettlementLedger(tx, ledgerID); err != nil {
			return err
		}
		data, err := client.HGet(ctx, legacySettlementKey, requestID).Bytes()
		if err != nil {
			return err
		}
		if !matchesSettlementRequest(data, requestID) {
			return errors.New("legacy snapshot request IDs do not match the selected request")
		}
		entry, err := json.Marshal(backupEntry{LedgerID: ledgerID, Snapshot: data})
		if err != nil {
			return err
		}
		key := legacySettlementKey + ":" + ledgerID
		moved, err := claimLegacyEntry.Run(ctx, client, []string{legacySettlementKey, key}, requestID, data, entry).Int()
		if err == nil && moved != 1 {
			return errors.New("legacy request already moved or its snapshot conflicts")
		}
		return err
	})
}

// ClaimLegacyPGSettlement assigns one operator-verified legacy row. A foreign owner is immutable.
func ClaimLegacyPGSettlement(ctx context.Context, db *gorm.DB, ledgerID, requestID string) error {
	if ledgerID == "" {
		return errors.New("claim requires a ledger UUID")
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockSettlementLedger(tx, ledgerID); err != nil {
			return err
		}
		claim := tx.Model(&model.PendingSettlement{}).Where("request_id = ? AND ledger_id IS NULL", requestID).Update("ledger_id", ledgerID)
		if claim.Error != nil {
			return claim.Error
		}
		if claim.RowsAffected != 1 {
			return errors.New("no unclaimed PostgreSQL settlement with that request ID")
		}
		return nil
	})
}
