package model

import (
	"strings"

	"github.com/shopspring/decimal"
)

// Decimal strings retain the complete effective unit price in JavaScript clients.
type BillingBreakdown struct {
	ChargedItems                 *string `json:"charged_items,omitempty"`
	PlatformItems                *string `json:"platform_items,omitempty"`
	BillingMode                  *string `json:"billing_mode,omitempty"`
	ReconciliationResult         *string `json:"reconciliation_result,omitempty"`
	PricingBasis                 string  `gorm:"-" json:"pricing_basis,omitempty"`
	CacheWriteShortTokens        *int64  `json:"cache_write_short_tokens,omitempty"`
	CacheWriteLongTokens         *int64  `json:"cache_write_long_tokens,omitempty"`
	CacheWriteUnclassifiedTokens *int64  `json:"cache_write_unclassified_tokens,omitempty"`
	InputPriceExact              string  `json:"input_price_exact,omitempty"`
	OutputPriceExact             string  `json:"output_price_exact,omitempty"`
	CachedInputPriceExact        string  `json:"cached_input_price_exact,omitempty"`
	CacheWriteShortPrice         *string `json:"cache_write_short_price,omitempty"`
	CacheWriteLongPrice          *string `json:"cache_write_long_price,omitempty"`
	CacheWriteShortCost          *string `gorm:"-" json:"cache_write_short_cost,omitempty"`
	CacheWriteLongCost           *string `gorm:"-" json:"cache_write_long_cost,omitempty"`
	CacheWriteUnclassifiedCost   *string `gorm:"-" json:"cache_write_unclassified_cost,omitempty"`
}

func (b *BillingBreakdown) Explain(logPresent bool, provider, reported, summary *string) {
	raw := ""
	if reported != nil {
		raw = strings.TrimSpace(*reported)
	}
	switch {
	case b.ReconciliationResult != nil && summary != nil && *summary != "":
		b.PricingBasis = *summary
	case b.ReconciliationResult != nil || !logPresent || b.BillingMode == nil:
		b.PricingBasis = "未记录"
	case raw == "" || (provider != nil && *provider != "anthropic" && raw == "auto"):
		b.PricingBasis = "未记录"
		if *b.BillingMode == "standard" {
			b.PricingBasis = "上游未报实际模式，按标准价计费"
		}
	default:
		b.PricingBasis = "上游回报 " + *reported + "，按 " + *b.BillingMode + " 计费"
	}
	b.CacheWriteShortCost = writeSubtotal(b.CacheWriteShortTokens, b.CacheWriteShortPrice)
	b.CacheWriteLongCost = writeSubtotal(b.CacheWriteLongTokens, b.CacheWriteLongPrice)
	b.CacheWriteUnclassifiedCost = writeSubtotal(b.CacheWriteUnclassifiedTokens, b.CacheWriteShortPrice)
}

func writeSubtotal(tokens *int64, price *string) *string {
	if tokens == nil || price == nil {
		return nil
	}
	rate, err := decimal.NewFromString(*price)
	if err != nil {
		return nil
	}
	text := rate.Mul(decimal.NewFromInt(*tokens)).Shift(-6).String()
	return &text
}
