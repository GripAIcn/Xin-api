package model

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/shopspring/decimal"
)

// PriceRule is a single context tier's standard rates or an alternate mode's multiplier.
// Decimal pointers preserve explicit free rates and distinguish unconfigured rates.
type PriceRule struct {
	TierMinInputTokens   int64  `json:"tier_min_input_tokens"`
	ServiceMode          string `json:"service_mode"`
	ModeMultiplier       Money  `json:"mode_multiplier"`
	InputPrice           *Money `json:"input_price"`
	OutputPrice          *Money `json:"output_price"`
	CachedInputPrice     *Money `json:"cached_input_price"`
	CacheCreationPrice   *Money `json:"cache_creation_price"`
	CacheWriteShortPrice *Money `json:"cache_write_short_price"`
	CacheWriteLongPrice  *Money `json:"cache_write_long_price"`
}

// The rules API and backup format carry rates as decimal strings. Require a
// mode multiplier on input so a missing value cannot silently create a free mode.
type priceRuleJSON struct {
	TierMinInputTokens   *int64           `json:"tier_min_input_tokens"`
	ServiceMode          string           `json:"service_mode"`
	ModeMultiplier       *decimal.Decimal `json:"mode_multiplier"`
	InputPrice           *decimal.Decimal `json:"input_price"`
	OutputPrice          *decimal.Decimal `json:"output_price"`
	CachedInputPrice     *decimal.Decimal `json:"cached_input_price"`
	CacheCreationPrice   *decimal.Decimal `json:"cache_creation_price"`
	CacheWriteShortPrice *decimal.Decimal `json:"cache_write_short_price"`
	CacheWriteLongPrice  *decimal.Decimal `json:"cache_write_long_price"`
}

func moneyDecimal(m *Money) *decimal.Decimal {
	if m == nil {
		return nil
	}
	return &m.Decimal
}
func decimalMoney(d *decimal.Decimal) *Money {
	if d == nil {
		return nil
	}
	return &Money{*d}
}
func (r PriceRule) MarshalJSON() ([]byte, error) {
	return json.Marshal(priceRuleJSON{TierMinInputTokens: &r.TierMinInputTokens, ServiceMode: r.ServiceMode,
		ModeMultiplier: &r.ModeMultiplier.Decimal, InputPrice: moneyDecimal(r.InputPrice), OutputPrice: moneyDecimal(r.OutputPrice),
		CachedInputPrice: moneyDecimal(r.CachedInputPrice), CacheCreationPrice: moneyDecimal(r.CacheCreationPrice),
		CacheWriteShortPrice: moneyDecimal(r.CacheWriteShortPrice), CacheWriteLongPrice: moneyDecimal(r.CacheWriteLongPrice)})
}
func (r *PriceRule) UnmarshalJSON(b []byte) error {
	var wire priceRuleJSON
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	if wire.ModeMultiplier == nil || wire.TierMinInputTokens == nil {
		return ErrInvalidPriceRules
	}
	*r = PriceRule{TierMinInputTokens: *wire.TierMinInputTokens, ServiceMode: wire.ServiceMode,
		ModeMultiplier: NewMoney(*wire.ModeMultiplier), InputPrice: decimalMoney(wire.InputPrice), OutputPrice: decimalMoney(wire.OutputPrice),
		CachedInputPrice: decimalMoney(wire.CachedInputPrice), CacheCreationPrice: decimalMoney(wire.CacheCreationPrice),
		CacheWriteShortPrice: decimalMoney(wire.CacheWriteShortPrice), CacheWriteLongPrice: decimalMoney(wire.CacheWriteLongPrice)}
	return nil
}

type PricePlanState struct {
	Name     string      `json:"name"`
	Status   string      `json:"status"`
	Currency string      `json:"currency"`
	Rules    []PriceRule `json:"rules"`
}

// ValidatePriceRules validates the entire plan before publishing or forwarding.
func ValidatePriceRules(rules []PriceRule) error {
	if len(rules) == 0 {
		return ErrInvalidPriceRules
	}
	tiers := map[int64]map[string]bool{}
	for _, r := range rules {
		if r.TierMinInputTokens < 0 || !serviceModeName.MatchString(r.ServiceMode) ||
			!validRate(&r.ModeMultiplier, 4, 8) {
			return ErrInvalidPriceRules
		}
		tier := tiers[r.TierMinInputTokens]
		if tier == nil {
			tier = map[string]bool{}
			tiers[r.TierMinInputTokens] = tier
		}
		if tier[r.ServiceMode] {
			return ErrInvalidPriceRules
		}
		tier[r.ServiceMode] = true
		if r.ServiceMode == "standard" {
			if !r.ModeMultiplier.Equal(decimal.NewFromInt(1)) || !validRate(r.InputPrice, 8, 12) ||
				!validRate(r.OutputPrice, 8, 12) || !validRate(r.CachedInputPrice, 8, 12) ||
				(r.CacheWriteShortPrice == nil) != (r.CacheWriteLongPrice == nil) {
				return ErrInvalidPriceRules
			}
			if r.CacheCreationPrice != nil && !validRate(r.CacheCreationPrice, 8, 12) {
				return ErrInvalidPriceRules
			}
			if r.CacheWriteShortPrice == nil {
				if len(rules) != 1 || !validRate(r.CacheCreationPrice, 8, 12) {
					return ErrInvalidPriceRules
				}
			} else if !validRate(r.CacheWriteShortPrice, 8, 12) || !validRate(r.CacheWriteLongPrice, 8, 12) {
				return ErrInvalidPriceRules
			}
		} else if r.InputPrice != nil || r.OutputPrice != nil || r.CachedInputPrice != nil || r.CacheCreationPrice != nil ||
			r.CacheWriteShortPrice != nil || r.CacheWriteLongPrice != nil {
			return ErrInvalidPriceRules
		}
	}
	base := tiers[0]
	if len(tiers) > 2 || !base["standard"] {
		return ErrInvalidPriceRules
	}
	for _, tier := range tiers {
		if len(tier) != len(base) {
			return ErrInvalidPriceRules
		}
		for mode := range base {
			if !tier[mode] {
				return ErrInvalidPriceRules
			}
		}
	}
	return nil
}

var ErrInvalidPriceRules = errors.New("invalid pricing rules")
var serviceModeName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func validRate(m *Money, scale, digits int32) bool {
	if m == nil || m.IsNegative() {
		return false
	}
	if m.IsZero() {
		return true
	}
	// Check representability without expanding an arbitrary input exponent.
	coeff := m.Coefficient().String()
	exponent := int64(m.Exponent())
	significant := strings.TrimRight(coeff, "0")
	return int64(len(coeff))+exponent <= int64(digits) &&
		exponent+int64(len(coeff)-len(significant)) >= -int64(scale)
}
