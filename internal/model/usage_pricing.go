package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/shopspring/decimal"
)

// UsageCounts carries only verified quantities. A nil counter is unknown.
type UsageCounts struct {
	Input          *int64 `json:"input_tokens,omitempty"`
	Output         *int64 `json:"output_tokens,omitempty"`
	Cached         *int64 `json:"cached_input_tokens,omitempty"`
	Short          *int64 `json:"cache_write_short_tokens,omitempty"`
	Long           *int64 `json:"cache_write_long_tokens,omitempty"`
	Unclassified   *int64 `json:"cache_write_unclassified_tokens,omitempty"`
	WriteTotal     *int64 `json:"cache_write_total_tokens,omitempty"`
	writesComplete bool
}

func (p *PriceSnapshot) HasTieredPricing() bool {
	return p != nil && (len(p.Rules) > 1 || len(p.Rules) == 1 && p.Rules[0].CacheWriteShortPrice != nil)
}

func (p *PriceSnapshot) HasPaidRates() bool {
	if p == nil {
		return false
	}
	if len(p.Rules) == 0 {
		return !p.InputPrice.IsZero() || !p.OutputPrice.IsZero() || !p.CachedInputPrice.IsZero() || !p.CacheCreationPrice.IsZero()
	}
	for _, r := range p.Rules {
		if r.ServiceMode != "standard" {
			continue
		}
		short, long := r.CacheWriteShortPrice, r.CacheWriteLongPrice
		if short == nil {
			short, long = r.CacheCreationPrice, r.CacheCreationPrice
		}
		for _, v := range []*Money{r.InputPrice, r.OutputPrice, r.CachedInputPrice, short, long} {
			if v != nil && !v.IsZero() {
				return true
			}
		}
	}
	return false
}

func (p *PriceSnapshot) supportsMode(mode string) bool {
	if mode == "standard" {
		return true
	}
	if p != nil {
		for _, rule := range p.Rules {
			if rule.ServiceMode == mode {
				return true
			}
		}
	}
	return false
}

func normalizedMode(provider, raw string, requested bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "standard" {
		return "standard", nil
	}
	if provider == "anthropic" {
		if raw == "fast" {
			return "anthropic_fast", nil
		}
	} else {
		switch raw {
		case "default", "auto":
			return "standard", nil
		case "priority":
			return "openai_priority", nil
		case "flex":
			return "openai_flex", nil
		case "ultrafast":
			return "openai_ultrafast", nil
		case "fast":
			if requested {
				return "openai_priority", nil
			}
		}
	}
	return "", fmt.Errorf("unknown service mode %q", raw)
}

func (p *PriceSnapshot) CheckRequestedMode(provider string, requested *string) error {
	if requested == nil {
		return nil
	}
	mode, err := normalizedMode(provider, *requested, true)
	if err != nil {
		return err
	}
	if !p.supportsMode(mode) {
		return fmt.Errorf("service mode %q is not configured", *requested)
	}
	return nil
}

// ReviewMode retains an undisputed mode for independent usage items at closure.
// Missing actual mode on a confirmed response uses the ordinary standard fallback.
func (p *PriceSnapshot) ReviewMode(provider string, raw *string) *string {
	value := "standard"
	if raw != nil && strings.TrimSpace(*raw) != "" {
		value = *raw
	}
	mode, err := normalizedMode(provider, value, false)
	if err != nil || !p.supportsMode(mode) {
		return nil
	}
	return &value
}

const (
	ordinaryUnit = iota
	outputUnit
	cachedUnit
	shortUnit
	longUnit
	unitCount
)

type unitPrices [unitCount]*Money

func (p *PriceSnapshot) rulesForCharge() []PriceRule {
	if p != nil && len(p.Rules) > 0 {
		return p.Rules
	}
	if p == nil {
		p = &PriceSnapshot{}
	}
	return []PriceRule{{ServiceMode: "standard", ModeMultiplier: NewMoney(decimal.NewFromInt(1)), InputPrice: &p.InputPrice, OutputPrice: &p.OutputPrice, CachedInputPrice: &p.CachedInputPrice, CacheCreationPrice: &p.CacheCreationPrice}}
}

// Candidate tiers/modes with different rates leave the corresponding unit price unknown.
// Equal rates across candidates allow verified individual items to be charged at period close.
func (p *PriceSnapshot) candidatePrices(qty UsageCounts, mode *string) (unitPrices, error) {
	rules := p.rulesForCharge()
	if err := ValidatePriceRules(rules); err != nil {
		return unitPrices{}, err
	}
	// Even without a total, verified cached reads and writes provide a lower bound.
	lower, err := tokenSum(qty.Cached, qty.Short, qty.Long, qty.Unclassified)
	if err != nil {
		return unitPrices{}, err
	}
	if qty.Input != nil {
		if *qty.Input < lower {
			return unitPrices{}, errors.New("input is smaller than verified cache usage")
		}
		lower = *qty.Input
	}
	minInput := int64(0)
	for _, row := range rules {
		if row.TierMinInputTokens <= lower && row.TierMinInputTokens > minInput {
			minInput = row.TierMinInputTokens
		}
	}

	var prices unitPrices
	found := false
	for _, base := range rules {
		if base.ServiceMode != "standard" || base.TierMinInputTokens < minInput || qty.Input != nil && base.TierMinInputTokens != minInput {
			continue
		}
		short, long := base.CacheWriteShortPrice, base.CacheWriteLongPrice
		if short == nil {
			short, long = base.CacheCreationPrice, base.CacheCreationPrice
		}
		for _, row := range rules {
			if row.TierMinInputTokens != base.TierMinInputTokens || mode != nil && row.ServiceMode != *mode {
				continue
			}
			for i, rate := range (unitPrices{base.InputPrice, base.OutputPrice, base.CachedInputPrice, short, long}) {
				effective := NewMoney(rate.Mul(row.ModeMultiplier.Decimal))
				if !found {
					prices[i] = &effective
				} else if prices[i] != nil && !prices[i].Equal(effective.Decimal) {
					prices[i] = nil
				}
			}
			found = true
		}
	}
	if !found {
		return prices, errors.New("no matching service mode in price snapshot")
	}
	return prices, nil
}

func tokenSum(counts ...*int64) (int64, error) {
	var total int64
	for _, n := range counts {
		if n == nil {
			continue
		}
		if *n < 0 || *n > math.MaxInt64-total {
			return 0, errors.New("invalid token count")
		}
		total += *n
	}
	return total, nil
}

func rateValue(p *Money) Money {
	if p == nil {
		return Money{}
	}
	return *p
}

var errNoVerifiableUsage = errors.New("no verifiable usage with a known price")

// CompleteWrites reports whether ordinary input can be derived without treating an
// unverified cache category as zero. A fully verified statement attests completeness.
func (e ReviewEvidence) CompleteWrites() bool {
	if e.CacheWriteTotalTokens != nil {
		return true
	}
	both := e.CacheWriteShortTokens != nil && e.CacheWriteLongTokens != nil
	if e.Result == "verified" {
		return both || e.CacheWriteUnclassifiedTokens != nil
	}
	return both && e.CacheWriteUnclassifiedTokens != nil
}

func (e ReviewEvidence) ConfirmedUsage() (UsageCounts, error) {
	q := UsageCounts{Input: e.InputTokens, Output: e.OutputTokens, Cached: e.CachedInputTokens, Short: e.CacheWriteShortTokens,
		Long: e.CacheWriteLongTokens, Unclassified: e.CacheWriteUnclassifiedTokens, WriteTotal: e.CacheWriteTotalTokens, writesComplete: e.CompleteWrites()}
	known, err := tokenSum(q.Short, q.Long)
	if err != nil {
		return q, err
	}
	if q.WriteTotal != nil {
		if *q.WriteTotal < known {
			return q, errors.New("confirmed write total is below classified writes")
		}
		remainder := *q.WriteTotal - known
		if q.Unclassified != nil && *q.Unclassified != remainder || q.Unclassified == nil && q.Short != nil && q.Long != nil && remainder != 0 {
			return q, errors.New("confirmed write breakdown disagrees with total")
		}
		q.Unclassified = &remainder
	}
	return q, nil
}

// Only independent, uncontested counters from the completed upstream response
// are defaults. A statement may explicitly correct them, including to zero.
func (r SettlementReview) WithKnownUsage(e ReviewEvidence) ReviewEvidence {
	k := r.KnownUsage
	if e.ReportedMode == nil || strings.TrimSpace(*e.ReportedMode) == "" {
		e.ReportedMode = r.KnownMode
	}
	if e.InputTokens == nil {
		e.InputTokens = k.Input
	}
	if e.OutputTokens == nil {
		e.OutputTokens = k.Output
	}
	if e.CachedInputTokens == nil {
		e.CachedInputTokens = k.Cached
	}
	// An explicit complete split may correct a historical total. An aggregate
	// alone cannot erase a known long-TTL component and reprice it as short.
	fullSplit := e.CacheWriteShortTokens != nil && e.CacheWriteLongTokens != nil && (e.Result == "verified" || e.CacheWriteUnclassifiedTokens != nil)
	if e.CacheWriteTotalTokens == nil && !fullSplit {
		e.CacheWriteTotalTokens = k.WriteTotal
	}
	if e.CacheWriteShortTokens == nil {
		e.CacheWriteShortTokens = k.Short
	}
	if e.CacheWriteLongTokens == nil {
		e.CacheWriteLongTokens = k.Long
	}
	if e.CacheWriteUnclassifiedTokens == nil && e.CacheWriteTotalTokens == nil && !fullSplit {
		e.CacheWriteUnclassifiedTokens = k.Unclassified
	}

	return e
}

func applyCharge(bill BillingRecord, qty UsageCounts, rates unitPrices, mode *string, partial bool) (BillingRecord, error) {
	knownInput, err := tokenSum(qty.Cached, qty.Short, qty.Long, qty.Unclassified)
	if err != nil {
		return bill, err
	}
	if qty.Input != nil && *qty.Input < knownInput {
		return bill, errors.New("input is smaller than verified cache usage")
	}
	if _, err := tokenSum(qty.Input, qty.Output); err != nil {
		return bill, err
	}
	var normal *int64
	if qty.Input != nil && (!partial || qty.Cached != nil && qty.writesComplete) {
		n := *qty.Input - knownInput
		normal = &n
	}
	// Preserve NULL for unreported TTL classes, even when a known aggregate is charged.
	tokens := [...]*int64{normal, qty.Output, qty.Cached, qty.Short, qty.Long, qty.Unclassified}
	units := [...]int{ordinaryUnit, outputUnit, cachedUnit, shortUnit, longUnit, shortUnit}
	var costs [6]decimal.Decimal
	var charged [6]int64
	counted := false
	for i, n := range tokens {
		if n == nil {
			continue
		}
		price := rates[units[i]]
		if price == nil {
			if !partial && *n != 0 {
				return bill, errors.New("unit price not determined")
			}
			tokens[i] = nil
			continue
		}
		counted = counted || *n > 0
		charged[i] = *n
		costs[i] = price.Mul(decimal.NewFromInt(*n)).Shift(-6)
	}
	if partial && !counted {
		return bill, errNoVerifiableUsage
	}
	bill.BillingMode = mode
	bill.InputPrice, bill.OutputPrice, bill.CachedInputPrice = rateValue(rates[ordinaryUnit]), rateValue(rates[outputUnit]), rateValue(rates[cachedUnit])
	bill.CacheWriteShortPrice, bill.CacheWriteLongPrice = rates[shortUnit], rates[longUnit]
	bill.CacheWriteShortTokens, bill.CacheWriteLongTokens, bill.CacheWriteUnclassifiedTokens = tokens[3], tokens[4], tokens[5]
	bill.OutputTokens, bill.CachedInputTokens = charged[1], charged[2]
	bill.CacheCreationTokens = charged[3] + charged[4] + charged[5]
	bill.InputTokens = charged[0] + charged[2] + bill.CacheCreationTokens
	if _, err := tokenSum(&bill.InputTokens, &bill.OutputTokens); err != nil {
		return bill, err
	}
	bill.CacheCreationPrice = rateValue(rates[shortUnit])
	writes := costs[3].Add(costs[4]).Add(costs[5])
	if bill.CacheCreationTokens > 0 {
		bill.CacheCreationPrice = NewMoney(writes.Shift(6).DivRound(decimal.NewFromInt(bill.CacheCreationTokens), 12))
	}
	input := costs[0].Add(costs[2]).Add(writes)
	total := input.Add(costs[1]).Mul(decimal.NewFromFloat(bill.Ratio))
	settle := total
	if bill.ExchangeRate != nil {
		settle = total.Mul(bill.ExchangeRate.Decimal)
	} else if !strings.EqualFold(bill.Currency, CurrencyCNY) && !total.IsZero() {
		return bill, errors.New("missing exchange rate snapshot")
	}
	bill.CacheCreationCost, bill.CachedInputCost = NewMoney(writes.Round(8)), NewMoney(costs[2].Round(8))
	bill.InputCost, bill.OutputCost = NewMoney(input.Round(8)), NewMoney(costs[1].Round(8))
	bill.TotalCost, bill.SettleCost = NewMoney(total.Round(8)), NewMoney(settle.Round(8))
	return bill, nil
}

func PriceUsage(bill BillingRecord, price *PriceSnapshot, provider string, reported *string, qty UsageCounts) (BillingRecord, error) {
	raw := ""
	if reported != nil {
		raw = *reported
	}
	mode, err := normalizedMode(provider, raw, false)
	if err != nil {
		return bill, err
	}
	rates, err := price.candidatePrices(qty, &mode)
	if err != nil {
		return bill, err
	}
	return applyCharge(bill, qty, rates, &mode, false)
}

// CalculateReviewedBill uses the request-time prices, corroborated upstream
// evidence, and any corrections from the administrator's statement.
func CalculateReviewedBill(bill BillingRecord, review SettlementReview, evidence ReviewEvidence) (BillingRecord, error) {
	var price *PriceSnapshot
	if err := json.Unmarshal(review.Pricing, &price); err != nil {
		return bill, err
	}
	result := evidence.Result
	bill.ReconciliationResult = &result
	evidence = review.WithKnownUsage(evidence)
	qty, err := evidence.ConfirmedUsage()
	if err != nil {
		return bill, err
	}
	var mode *string
	if evidence.ReportedMode != nil && strings.TrimSpace(*evidence.ReportedMode) != "" {
		m, err := normalizedMode(review.Provider, *evidence.ReportedMode, false)
		if err != nil {
			return bill, err
		}
		mode = &m
	}
	rates, err := price.candidatePrices(qty, mode)
	if err != nil {
		return bill, err
	}
	switch result {
	case "zero_charge":
		// The same attested evidence must not support both collecting an item and writing it off.
		if _, check := applyCharge(bill, qty, rates, mode, true); !errors.Is(check, errNoVerifiableUsage) {
			if check != nil {
				return bill, check
			}
			return bill, errors.New("verified usage is chargeable; use a verified or partial closure")
		}
		return applyCharge(bill, UsageCounts{}, unitPrices{}, nil, false)
	case "partial_charge":
		return applyCharge(bill, qty, rates, mode, true)
	case "verified":
		if qty.Input == nil || qty.Output == nil || (qty.Cached == nil || !qty.writesComplete) {
			return bill, errors.New("fully verified closure requires complete input, output and cache evidence")
		}
		return applyCharge(bill, qty, rates, mode, false)
	default:
		return bill, errors.New("invalid reconciliation result")
	}
}
