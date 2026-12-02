package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"

	"Xin-api/config"
	"Xin-api/internal/model"
	"Xin-api/internal/store/postgresql"
)

// ChannelBreaker 熔断器接口
type ChannelBreaker interface {
	IsHealthy(ctx context.Context, channelID int64) (bool, error)
	Record(ctx context.Context, channelID int64, err error)
}

const (
	cbFailCountKey   = "cb:%d:fail_count"
	cbLastFailKey    = "cb:%d:last_fail_time"
	cbLastSuccessKey = "cb:%d:last_success_time"
)

// CircuitBreaker Redis 支持的被动式熔断器
type CircuitBreaker struct {
	rdb         *redis.Client
	channelRepo postgresql.ChannelRepo
	cfg         config.CircuitBreakerConfig
}

// NewCircuitBreaker 创建熔断器
func NewCircuitBreaker(rdb *redis.Client, channelRepo postgresql.ChannelRepo, cfg config.CircuitBreakerConfig) *CircuitBreaker {
	return &CircuitBreaker{
		rdb:         rdb,
		channelRepo: channelRepo,
		cfg:         cfg,
	}
}

// IsHealthy 检查渠道是否健康（查 DB 中 status 是否为 active）
func (cb *CircuitBreaker) IsHealthy(ctx context.Context, channelID int64) (bool, error) {
	ch, err := cb.channelRepo.GetByID(ctx, channelID)
	if err != nil || ch == nil {
		return false, err
	}
	return ch.Status == model.ChannelStatusActive, nil
}

// Record 记录请求结果
// 成功：重置失败计数，更新最后成功时间
// 渠道故障递增失败计数；客户端参数错误与请求取消保持原计数。
func (cb *CircuitBreaker) Record(ctx context.Context, channelID int64, err error) {
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		cb.rdb.Del(ctx, fmt.Sprintf(cbFailCountKey, channelID))
		cb.rdb.Set(ctx, fmt.Sprintf(cbLastSuccessKey, channelID), time.Now().Unix(), 0)
		return
	}
	if !isChannelFailure(err) {
		return
	}

	failKey := fmt.Sprintf(cbFailCountKey, channelID)
	count := cb.rdb.Incr(ctx, failKey).Val()
	cb.rdb.Set(ctx, fmt.Sprintf(cbLastFailKey, channelID), time.Now().Unix(), 0)
	log.Printf("[CB] channel %d fail count: %d", channelID, count)

	if count >= int64(cb.cfg.FailureThreshold) {
		log.Printf("[CB] channel %d failure threshold reached, opening circuit", channelID)
		if updateErr := cb.channelRepo.UpdateStatus(ctx, channelID, model.ChannelStatusCircuitOpen); updateErr != nil {
			log.Printf("[CB] update channel %d status to circuit_open failed: %v", channelID, updateErr)
		} else {
			log.Printf("[CB] channel %d circuit opened (status=circuit_open)", channelID)
			cb.rdb.Del(ctx, failKey)
		}
	}
}

func isChannelFailure(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	var upstream *UpstreamError
	if errors.As(err, &upstream) {
		// 鉴权使用渠道凭证；超时、供应商限流、鉴权与服务端故障反映渠道状态。
		return upstream.StatusCode == http.StatusUnauthorized ||
			upstream.StatusCode == http.StatusRequestTimeout ||
			upstream.StatusCode == http.StatusTooManyRequests ||
			upstream.StatusCode >= 500
	}
	return err != nil
}

// RecoveryLoop 后台协程：定期扫描熔断渠道并尝试恢复
func (cb *CircuitBreaker) RecoveryLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Println("[CB] recovery loop stopped")
			return
		case <-ticker.C:
			cb.recover(ctx)
		}
	}
}

// recover 扫描 Redis 中记录的熔断渠道，冷却期到期后尝试恢复为 status=active
func (cb *CircuitBreaker) recover(ctx context.Context) {
	keys, err := cb.rdb.Keys(ctx, "cb:*:last_fail_time").Result()
	if err != nil {
		return
	}
	for _, key := range keys {
		var channelID int64
		fmt.Sscanf(key, "cb:%d:last_fail_time", &channelID)
		if channelID == 0 {
			continue
		}
		lastFailStr, err := cb.rdb.Get(ctx, key).Result()
		if err != nil {
			continue
		}
		var lastFailTime int64
		fmt.Sscanf(lastFailStr, "%d", &lastFailTime)
		since := time.Since(time.Unix(lastFailTime, 0))

		if since >= cb.cfg.RecoveryInterval {
			ch, err := cb.channelRepo.GetByID(ctx, channelID)
			if err != nil || ch == nil || ch.Status != model.ChannelStatusCircuitOpen {
				continue
			}
			if updateErr := cb.channelRepo.UpdateStatus(ctx, channelID, model.ChannelStatusActive); updateErr == nil {
				log.Printf("[CB] channel %d recovered (status=active)", channelID)
				cb.rdb.Del(ctx, fmt.Sprintf(cbFailCountKey, channelID))
				cb.rdb.Del(ctx, key)
			}
		}
	}
}
