package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/internal/model"
)

// PostgreSQL 首次写入未获确认时，按请求 ID 将计费快照暂存在无 TTL 的 Redis 哈希。
type settlementBackup struct {
	client *redis.Client
	key    string
}

func newSettlementBackup(client *redis.Client) *settlementBackup {
	if client == nil {
		return nil
	}
	return &settlementBackup{client: client, key: "xin:billing:pending_settlements"}
}

func (b *settlementBackup) store(ctx context.Context, snapshot *settlementSnapshot, pgErr error) error {
	if b == nil {
		return fmt.Errorf("persist settlement: %w", pgErr)
	}
	// 备用存储仅保留账务数据与日志元信息，请求和响应原文可能包含敏感信息。
	data, err := json.Marshal(settlementSnapshot{Log: snapshot.Log, Billing: snapshot.Billing})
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

func (b *settlementBackup) restore(ctx context.Context, db *gorm.DB) error {
	if b == nil {
		return nil
	}
	var cursor uint64
	for {
		entries, next, err := b.client.HScan(ctx, b.key, cursor, "", 64).Result()
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			jobs := make([]model.PendingSettlement, 0, len(entries)/2)
			args := make([]any, 0, len(entries))
			for i := 0; i < len(entries); i += 2 {
				jobs = append(jobs, model.PendingSettlement{RequestID: entries[i], Snapshot: []byte(entries[i+1])})
				args = append(args, entries[i], entries[i+1])
			}
			writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := db.WithContext(writeCtx).Clauses(clause.OnConflict{DoNothing: true}).Create(&jobs).Error
			cancel()
			if err != nil {
				return err
			}
			if err := acknowledgeSettlements.Run(ctx, b.client, []string{b.key}, args...).Err(); err != nil {
				return err
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}
