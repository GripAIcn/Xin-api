package model

import "time"

// 计费流水状态枚举，对应 billing_records.status
const (
	BillingStatusSettled  = "settled"  // 已结算
	BillingStatusFailed   = "failed"   // 结算失败
	BillingStatusRefunded = "refunded" // 已退款
)

// BillingRecord 计费流水，对应 billing_records 表
// 说明：total_tokens 为数据库生成列（只读）；价格与倍率均为快照。
type BillingRecord struct {
	ID                           int64     `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	RequestID                    string    `gorm:"column:request_id;type:varchar(64);not null;unique;comment:Xin API 请求 ID" json:"request_id"`
	UserID                       int64     `gorm:"column:user_id;not null;index:idx_billing_records_user_id,priority:1;comment:所属用户" json:"user_id"`
	APIKeyID                     *int64    `gorm:"column:api_key_id;comment:所属 Key" json:"api_key_id,omitempty"`
	Model                        string    `gorm:"column:model;type:varchar(128);not null;index:idx_billing_records_model;comment:对外模型名快照" json:"model"`
	ChannelID                    *int64    `gorm:"column:channel_id;comment:渠道快照（不建外键）" json:"channel_id,omitempty"`
	CacheWriteShortTokens        *int64    `gorm:"column:cache_write_short_tokens;check:chk_billing_cache_write_short_tokens,cache_write_short_tokens >= 0" json:"cache_write_short_tokens,omitempty"`
	CacheWriteLongTokens         *int64    `gorm:"column:cache_write_long_tokens;check:chk_billing_cache_write_long_tokens,cache_write_long_tokens >= 0" json:"cache_write_long_tokens,omitempty"`
	CacheWriteUnclassifiedTokens *int64    `gorm:"column:cache_write_unclassified_tokens;check:chk_billing_cache_write_unclassified_tokens,cache_write_unclassified_tokens >= 0" json:"cache_write_unclassified_tokens,omitempty"`
	CacheWriteShortPrice         *Money    `gorm:"column:cache_write_short_price;type:numeric(32,12);check:chk_billing_cache_write_short_price,cache_write_short_price >= 0" json:"cache_write_short_price,omitempty"`
	CacheWriteLongPrice          *Money    `gorm:"column:cache_write_long_price;type:numeric(32,12);check:chk_billing_cache_write_long_price,cache_write_long_price >= 0" json:"cache_write_long_price,omitempty"`
	BillingMode                  *string   `gorm:"column:billing_mode;type:varchar(64)" json:"billing_mode,omitempty"`
	ReconciliationResult         *string   `gorm:"column:reconciliation_result;type:varchar(24);check:chk_billing_reconciliation,reconciliation_result IN ('verified','partial_charge','zero_charge') AND (reconciliation_result <> 'zero_charge' OR (total_cost = 0 AND settle_cost = 0))" json:"reconciliation_result,omitempty"`
	InputTokens                  int64     `gorm:"column:input_tokens;default:0;check:chk_billing_records_input_tokens,input_tokens >= cached_input_tokens + cache_creation_tokens;comment:总输入 tokens" json:"input_tokens"`
	OutputTokens                 int64     `gorm:"column:output_tokens;default:0;comment:输出 tokens" json:"output_tokens"`
	TotalTokens                  int64     `gorm:"column:total_tokens;type:bigint GENERATED ALWAYS AS (input_tokens + output_tokens) STORED;->;comment:总 tokens（生成列）" json:"total_tokens"`
	CachedInputTokens            int64     `gorm:"column:cached_input_tokens;default:0;comment:缓存命中输入 tokens" json:"cached_input_tokens"`
	CacheCreationTokens          int64     `gorm:"column:cache_creation_tokens;default:0;comment:缓存创建输入 tokens" json:"cache_creation_tokens"`
	Currency                     string    `gorm:"column:currency;type:varchar(16);not null;comment:币种快照" json:"currency"`
	InputPrice                   Money     `gorm:"column:input_price;type:numeric(32,12);not null;comment:普通输入单价快照" json:"input_price"`
	OutputPrice                  Money     `gorm:"column:output_price;type:numeric(32,12);not null;comment:输出单价快照" json:"output_price"`
	CachedInputPrice             Money     `gorm:"column:cached_input_price;type:numeric(32,12);not null;comment:输入缓存命中单价快照" json:"cached_input_price"`
	CacheCreationPrice           Money     `gorm:"column:cache_creation_price;type:numeric(32,12);not null;comment:输入缓存创建单价快照" json:"cache_creation_price"`
	Ratio                        float64   `gorm:"column:ratio;type:numeric(12,4);not null;default:1;comment:加价倍率快照" json:"ratio"`
	InputCost                    Money     `gorm:"column:input_cost;type:numeric(20,8);not null;comment:输入总成本" json:"input_cost"`
	OutputCost                   Money     `gorm:"column:output_cost;type:numeric(20,8);not null;comment:输出成本" json:"output_cost"`
	CachedInputCost              Money     `gorm:"column:cached_input_cost;type:numeric(20,8);not null;comment:输入缓存命中成本" json:"cached_input_cost"`
	CacheCreationCost            Money     `gorm:"column:cache_creation_cost;type:numeric(20,8);not null;comment:输入缓存创建成本" json:"cache_creation_cost"`
	TotalCost                    Money     `gorm:"column:total_cost;type:numeric(20,8);not null;comment:总成本" json:"total_cost"`
	SettleCurrency               string    `gorm:"column:settle_currency;type:varchar(16);not null;default:CNY;comment:结算币种" json:"settle_currency"`
	SettleCost                   Money     `gorm:"column:settle_cost;type:numeric(20,8);not null;default:0;comment:结算金额(CNY)" json:"settle_cost"`
	ExchangeRate                 *Money    `gorm:"column:exchange_rate;type:numeric(20,8);comment:结算汇率快照（CNY 定价为空或 1，按约定：仅 USD 定价写入）" json:"exchange_rate,omitempty"`
	BalanceBefore                *Money    `gorm:"column:balance_before;type:numeric(20,8);comment:结算前余额" json:"balance_before,omitempty"`
	BalanceAfter                 *Money    `gorm:"column:balance_after;type:numeric(20,8);comment:结算后余额" json:"balance_after,omitempty"`
	Status                       string    `gorm:"column:status;type:varchar(32);not null;default:settled;check:chk_billing_records_status,status = 'settled' OR status = 'failed' OR status = 'refunded';comment:状态 settled-已结算（余额允许为负） failed-结算失败（如汇率缺失） refunded-已退款" json:"status"`
	CreatedAt                    time.Time `gorm:"column:created_at;autoCreateTime;index:idx_billing_records_user_id,priority:2,sort:desc;index:idx_billing_records_created_at,sort:desc" json:"created_at"`
}
