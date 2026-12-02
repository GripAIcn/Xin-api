package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"Xin-api/config"
	"Xin-api/internal/adapter"
	"Xin-api/internal/model"
	"Xin-api/internal/store/postgresql"
)

// ChannelBreaker 熔断器接口
type ChannelBreaker interface {
	IsHealthy(ctx context.Context, channelID int64) (bool, error)
	Record(ctx context.Context, channelID int64, err error)
}

// CircuitBreaker Redis 支持的被动式熔断器
type CircuitBreaker struct {
	rdb         *redis.Client
	channelRepo postgresql.ChannelRepo
	cfg         config.CircuitBreakerConfig
	ledgerID    string
}

// NewCircuitBreaker 创建熔断器
func NewCircuitBreaker(rdb *redis.Client, channelRepo postgresql.ChannelRepo, cfg config.CircuitBreakerConfig, ledgerID string) *CircuitBreaker {
	return &CircuitBreaker{
		rdb:         rdb,
		channelRepo: channelRepo,
		cfg:         cfg,
		ledgerID:    ledgerID,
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
// 成功：重置本账库渠道的连续失败计数
// 渠道故障递增失败计数；客户端参数错误与请求取消保持原计数。
func (cb *CircuitBreaker) Record(ctx context.Context, channelID int64, err error) {
	if ctx.Err() != nil {
		return
	}
	failKey := fmt.Sprintf("xin:ledger:%s:cb:%d:fail_count", cb.ledgerID, channelID)
	if err == nil {
		cb.rdb.Del(ctx, failKey)
		return
	}
	if !isChannelFailure(err) {
		return
	}

	count, redisErr := cb.rdb.Incr(ctx, failKey).Result()
	if redisErr != nil {
		log.Printf("[CB] count failures for channel %d: %v", channelID, redisErr)
		return
	}
	log.Printf("[CB] channel %d fail count: %d", channelID, count)

	if count >= int64(cb.cfg.FailureThreshold) {
		log.Printf("[CB] channel %d failure threshold reached, opening circuit", channelID)
		if updateErr := cb.channelRepo.OpenCircuit(ctx, channelID); updateErr != nil {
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
	var stream *adapter.StreamError
	var status int
	if errors.As(err, &upstream) {
		status = upstream.StatusCode
		if status == http.StatusForbidden {
			return forbiddenCredentialFailure(upstream.Body)
		}
	} else if errors.As(err, &stream) {
		status = stream.Status
	} else {
		return err != nil
	}
	return status == http.StatusUnauthorized || status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests || status >= 500
}

// 403 也可能仅拒绝本次模型或内容；识别明确指向渠道密钥、账号或项目的错误码。
func forbiddenCredentialFailure(body []byte) bool {
	var payload struct {
		Error struct {
			Code    json.RawMessage `json:"code"`
			Type    string          `json:"type"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return false
	}
	credentialCode := func(code string) bool {
		switch strings.ToLower(code) {
		case "invalid_api_key", "api_key_invalid", "api_key_revoked", "api_key_expired",
			"authentication_error", "account_deactivated", "organization_deactivated",
			"consumer_suspended", "service_disabled":
			return true
		}
		return false
	}
	var code string
	_ = json.Unmarshal(payload.Error.Code, &code) // Google 的顶层 code 为 HTTP 状态数字
	if credentialCode(code) || credentialCode(payload.Error.Type) {
		return true
	}
	for _, detail := range payload.Error.Details {
		if credentialCode(detail.Reason) {
			return true
		}
	}
	return false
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

// 恢复以账库中的熔断时间为准，也能接手升级前只写入旧 Redis 键的已熔断渠道。
func (cb *CircuitBreaker) recover(ctx context.Context) {
	if err := cb.channelRepo.RecoverCircuits(postgresql.WithRequestLedger(ctx, cb.ledgerID), cb.cfg.RecoveryInterval); err != nil && ctx.Err() == nil {
		log.Printf("[CB] recover open circuits: %v", err)
	}
}
