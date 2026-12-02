package model

import "time"

// ModelPricing identifies the price settings the editor originally displayed.
type ModelPricing struct {
	ModelPriceID int64   `json:"model_price_id" validate:"gte=0"`
	Ratio        float64 `json:"ratio" validate:"gt=0,lte=100"`
}

// EffectiveModelPrice describes the plan chosen by route pricing, including inheritance.
type EffectiveModelPrice struct {
	PriceSource          string  `json:"price_source"`
	EffectivePriceID     *int64  `json:"effective_price_id,omitempty"`
	EffectivePriceName   *string `json:"effective_price_name,omitempty"`
	EffectivePriceStatus *string `json:"effective_price_status,omitempty"`
}

// ModelChannelEntry 「渠道 × 模型」明细行（JOIN 渠道信息），供模型管理页按逻辑模型名聚合展示。
// 说明：Name 为对外（逻辑）模型名，仅用于上层按名分组，不单独序列化到明细中（分组结果见 ModelGroup.Name）。
type ModelChannelEntry struct {
	EffectiveModelPrice `gorm:"embedded"`

	Name            string      `gorm:"column:name" json:"-"`
	ModelID         int64       `gorm:"column:model_id" json:"model_id"`
	ChannelID       int64       `gorm:"column:channel_id" json:"channel_id"`
	ChannelName     string      `gorm:"column:channel_name" json:"channel_name"`
	ChannelProvider string      `gorm:"column:channel_provider" json:"channel_provider"`
	ChannelStatus   string      `gorm:"column:channel_status" json:"channel_status"`
	UpstreamModel   string      `gorm:"column:upstream_model" json:"upstream_model"`
	Status          string      `gorm:"column:status" json:"status"`
	Routable        bool        `gorm:"column:routable" json:"routable"`
	ContextLength   *int        `gorm:"column:context_length" json:"context_length,omitempty"`
	MaxOutputTokens *int        `gorm:"column:max_output_tokens" json:"max_output_tokens,omitempty"`
	Capabilities    StringArray `gorm:"column:capabilities;type:text[]" json:"capabilities"`
	Ratio           float64     `gorm:"column:ratio" json:"ratio"`
	ModelPriceID    *int64      `gorm:"column:model_price_id" json:"model_price_id,omitempty"`
	PriceName       *string     `gorm:"column:price_name" json:"price_name,omitempty"`
}

// ChannelModelView 渠道下的模型明细（LEFT JOIN 价格方案绑定）。
// 字段与 models 表一致，额外带出当前绑定的 model_price_id / price_name，供渠道管理页展示与编辑预选。
type ChannelModelView struct {
	EffectiveModelPrice `gorm:"embedded"`

	ID              int64       `gorm:"column:id" json:"id"`
	ChannelID       int64       `gorm:"column:channel_id" json:"channel_id"`
	Name            string      `gorm:"column:name" json:"name"`
	UpstreamModel   string      `gorm:"column:upstream_model" json:"upstream_model"`
	ContextLength   *int        `gorm:"column:context_length" json:"context_length,omitempty"`
	MaxOutputTokens *int        `gorm:"column:max_output_tokens" json:"max_output_tokens,omitempty"`
	Capabilities    StringArray `gorm:"column:capabilities;type:text[]" json:"capabilities"`
	Status          string      `gorm:"column:status" json:"status"`
	Ratio           float64     `gorm:"column:ratio" json:"ratio"`
	ModelPriceID    *int64      `gorm:"column:model_price_id" json:"model_price_id,omitempty"`
	PriceName       *string     `gorm:"column:price_name" json:"price_name,omitempty"`
	CreatedAt       time.Time   `gorm:"column:created_at" json:"created_at"`
	UpdatedAt       time.Time   `gorm:"column:updated_at" json:"updated_at"`
}

// ModelGroup 按逻辑模型名聚合后的分组（同一 name 下的全部渠道明细）
type ModelGroup struct {
	Name         string              `json:"name"`
	ChannelCount int                 `json:"channel_count"`
	ActiveCount  int                 `json:"active_count"`
	Channels     []ModelChannelEntry `json:"channels"`
}

// EnabledModelInfo 对外可用的逻辑模型（按名称去重），供数据面 GET /v1/models 使用。
// CreatedAt 取该逻辑模型在所有可用渠道中的最早创建时间。
type EnabledModelInfo struct {
	Name      string    `gorm:"column:name"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

// ModelCatalogItem 只公开用户可调用的模型名和可能采用的计费倍率。
type ModelCatalogItem struct {
	ID           string   `json:"id"`
	PaidRatios   []string `json:"paid_ratios"`
	HasFreeRoute bool     `json:"has_free_route"`
}
