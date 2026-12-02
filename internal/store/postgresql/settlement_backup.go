package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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
	if count, err := client.HLen(ctx, legacySettlementKey).Result(); err == nil && count > 0 {
		log.Printf("[billing] %d legacy Redis settlements have no ledger ID; see the deployment guide before claiming them", count)
	}
	return &SettlementBackup{client: client, ledgerID: ledger.LedgerID, key: legacySettlementKey + ":" + ledger.LedgerID}, nil
}

func (b *SettlementBackup) store(ctx context.Context, snapshot *settlementSnapshot, pgErr error) error {
	if b == nil {
		return fmt.Errorf("persist settlement: %w", pgErr)
	}
	// 备用存储仅保留账务数据与日志元信息，请求和响应原文可能包含敏感信息。
	data, err := json.Marshal(settlementSnapshot{Log: snapshot.Log, Billing: snapshot.Billing})
	if err == nil {
		data, err = json.Marshal(backupEntry{LedgerID: b.ledgerID, Snapshot: data})
	}
	if err == nil {
		// 首次写入可能已经耗尽前台超时，Redis 交接有自己的期限。
		backupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = b.client.HSetNX(backupCtx, b.key, snapshot.Log.RequestID, data).Err()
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
	if b == nil {
		return nil
	}
	var cursor uint64
	var invalid error
	for {
		entries, next, err := b.client.HScan(ctx, b.key, cursor, "", 64).Result()
		if err != nil {
			return err
		}
		jobs := make([]model.PendingSettlement, 0, len(entries)/2)
		args := make([]any, 0, len(entries))
		for i := 0; i < len(entries); i += 2 {
			var entry backupEntry
			if err := json.Unmarshal([]byte(entries[i+1]), &entry); err != nil || entry.LedgerID != b.ledgerID || !matchesSettlementRequest(entry.Snapshot, entries[i]) {
				invalid = fmt.Errorf("invalid settlement or ledger ID for %q; kept in Redis", entries[i])
				continue
			}
			jobs = append(jobs, model.PendingSettlement{RequestID: entries[i], Snapshot: entry.Snapshot})
			args = append(args, entries[i], entries[i+1])
		}
		if len(jobs) > 0 {
			if err := b.transfer(ctx, db, jobs); err != nil {
				return err
			}
			if err := acknowledgeSettlements.Run(ctx, b.client, []string{b.key}, args...).Err(); err != nil {
				return err
			}
		}
		if next == 0 {
			return invalid
		}
		cursor = next
	}
}

// Validate the live PostgreSQL target in the same transaction that accepts the jobs.
func (b *SettlementBackup) transfer(ctx context.Context, db *gorm.DB, jobs []model.PendingSettlement) error {
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return db.WithContext(writeCtx).Transaction(func(tx *gorm.DB) error {
		var ledger model.SettlementLedger
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Where("slot = 1 AND ledger_id = ?", b.ledgerID).Take(&ledger).Error; err != nil {
			return fmt.Errorf("verify settlement target ledger: %w", err)
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&jobs).Error
	})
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

// ClaimLegacySettlement transfers one operator-verified request. Old snapshots
// have no ledger identity, so even a matching user ID cannot establish ownership.
func (b *SettlementBackup) ClaimLegacySettlement(ctx context.Context, ledgerID, requestID string) error {
	if ledgerID != b.ledgerID {
		return errors.New("ledger UUID does not match the connected PostgreSQL ledger")
	}
	data, err := b.client.HGet(ctx, legacySettlementKey, requestID).Bytes()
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
	moved, err := claimLegacyEntry.Run(ctx, b.client, []string{legacySettlementKey, b.key}, requestID, data, entry).Int()
	if err == nil && moved != 1 {
		return errors.New("legacy request already moved or its snapshot conflicts")
	}
	return err
}
