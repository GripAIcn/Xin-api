package model

import "time"

// 价格方案状态枚举，对应 model_prices.status
const (
	ModelPriceStatusActive   = "active"   // 启用
	ModelPriceStatusDisabled = "disabled" // 禁用
)

// ModelPrice 全局价格方案，对应 model_prices 表
// 单位：currency / 1M tokens。
type ModelPrice struct {
	ID                   int64           `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	Name                 string          `gorm:"column:name;type:varchar(128);not null;comment:价格方案名" json:"name"`
	InputPrice           Money           `gorm:"column:input_price;type:numeric(20,8);default:0;comment:普通输入单价" json:"input_price"`
	OutputPrice          Money           `gorm:"column:output_price;type:numeric(20,8);default:0;comment:输出单价" json:"output_price"`
	CachedInputPrice     Money           `gorm:"column:cached_input_price;type:numeric(20,8);default:0;comment:输入缓存命中单价" json:"cached_input_price"`
	CacheCreationPrice   Money           `gorm:"column:cache_creation_price;type:numeric(20,8);default:0;comment:输入缓存创建单价" json:"cache_creation_price"`
	TierMinInputTokens   int64           `gorm:"column:tier_min_input_tokens;not null;default:0;check:chk_prices_tier_min,tier_min_input_tokens >= 0" json:"tier_min_input_tokens"`
	ServiceMode          string          `gorm:"column:service_mode;type:varchar(64);not null;default:standard" json:"service_mode"`
	ModeMultiplier       Money           `gorm:"column:mode_multiplier;type:numeric(12,4);not null;default:1;check:chk_prices_mode_multiplier,mode_multiplier >= 0 AND (service_mode <> 'standard' OR mode_multiplier = 1)" json:"mode_multiplier"`
	CacheWriteShortPrice *Money          `gorm:"column:cache_write_short_price;type:numeric(20,8);check:chk_prices_short_price,cache_write_short_price >= 0" json:"cache_write_short_price"`
	CacheWriteLongPrice  *Money          `gorm:"column:cache_write_long_price;type:numeric(20,8);check:chk_prices_long_price,cache_write_long_price >= 0" json:"cache_write_long_price"`
	Rules                []PriceRule     `gorm:"-" json:"rules,omitempty"`
	Expected             *PricePlanState `gorm:"-" json:"-"`
	Currency             string          `gorm:"column:currency;type:varchar(16);not null;default:USD;comment:币种" json:"currency"`
	Status               string          `gorm:"column:status;type:varchar(32);not null;default:active;check:chk_model_prices_status,status = 'active' OR status = 'disabled';comment:状态 active-启用 disabled-禁用" json:"status"`
	CreatedAt            time.Time       `gorm:"column:created_at;autoCreateTime" json:"created_at"`
	UpdatedAt            time.Time       `gorm:"column:updated_at;autoUpdateTime" json:"updated_at"`
}
