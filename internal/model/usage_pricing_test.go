package model

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/shopspring/decimal"
)

func unit(s string) *Money {
	m := NewMoney(decimal.RequireFromString(s))
	return &m
}
func integer(n int64) *int64    { return &n }
func modeName(m string) *string { return &m }

func standardTier(bound int64, input, output, short, long string) PriceRule {
	return PriceRule{TierMinInputTokens: bound, ServiceMode: "standard", ModeMultiplier: *unit("1"), InputPrice: unit(input), OutputPrice: unit(output), CachedInputPrice: unit("0.1"), CacheWriteShortPrice: unit(short), CacheWriteLongPrice: unit(long)}
}

func TestPriceUsageCrossesTierBeforeApplyingModeAndChannelMultipliers(t *testing.T) {
	rules := []PriceRule{standardTier(0, "0.5", "3", "1.25", "2"), standardTier(100001, "1", "6", "2.5", "4"),
		{ServiceMode: "openai_priority", ModeMultiplier: *unit("2")}, {TierMinInputTokens: 100001, ServiceMode: "openai_priority", ModeMultiplier: *unit("2")}}
	price := &PriceSnapshot{Rules: rules}
	bill := BillingRecord{Currency: CurrencyUSD, ExchangeRate: unit("7"), Ratio: 1.2}
	for _, tc := range []struct {
		input                 int64
		mode                  *string
		finalMode, rate, cost string
	}{
		{100000, modeName("priority"), "openai_priority", "2.5", "1.1424"},
		{100001, modeName("priority"), "openai_priority", "5", "2.2848168"},
		{100001, nil, "standard", "2.5", "1.1424084"},
		{100001, modeName("auto"), "standard", "2.5", "1.1424084"},
	} {
		b, err := PriceUsage(bill, price, "openai_responses", tc.mode, UsageCounts{Input: integer(tc.input), Output: integer(1000), Unclassified: integer(20000)})
		if err != nil || *b.BillingMode != tc.finalMode || b.CacheWriteShortPrice.String() != tc.rate || b.SettleCost.String() != tc.cost || b.CacheWriteShortTokens != nil || b.CacheCreationTokens != 20000 {
			t.Fatalf("input=%d: %+v %v", tc.input, b, err)
		}
	}
}

func TestPriceUsageCachesPrecisionAndExplicitFree(t *testing.T) {
	r := standardTier(0, "0", "0", "0.003", "0.004")
	r.CacheCreationPrice = unit("9")
	req := BillingRecord{Currency: CurrencyCNY, Ratio: 1}
	qty := UsageCounts{Input: integer(2), Output: integer(0), Short: integer(1), Long: integer(1)}
	b, err := PriceUsage(req, &PriceSnapshot{Rules: []PriceRule{r}}, "anthropic", nil, qty)
	if err != nil || b.SettleCost.String() != "0.00000001" || b.CacheCreationPrice.String() != "0.0035" {
		t.Fatalf("rounded too early: %+v %v", b, err)
	}
	r.InputPrice = unit("0.12345679")
	rules := []PriceRule{r, {ServiceMode: "anthropic_fast", ModeMultiplier: *unit("1.2345")}}
	b, err = PriceUsage(req, &PriceSnapshot{Rules: rules}, "anthropic", modeName("fast"), UsageCounts{Input: integer(2000000), Output: integer(0)})
	if err != nil || b.InputPrice.String() != "0.152407407255" || b.SettleCost.String() != "0.30481481" {
		t.Fatalf("lost precision: %+v %v", b, err)
	}
	zero := standardTier(0, "0", "0", "0", "0")
	zero.CachedInputPrice, zero.CacheCreationPrice = unit("0"), unit("9")
	p := &PriceSnapshot{Rules: []PriceRule{zero}, CacheCreationPrice: *unit("9")}
	if p.HasPaidRates() {
		t.Fatal("legacy write price overrode explicit free rates")
	}
	p.Rules = append(p.Rules, standardTier(101, "1", "0", "0", "0"))
	if !p.HasPaidRates() {
		t.Fatal("paid long context missed by FX preflight")
	}
}

func TestReconciliationChargesOnlyKnownQuantitiesAndRates(t *testing.T) {
	base, long := standardTier(0, "1", "10", "2", "3"), standardTier(100001, "2", "10", "4", "5")
	p := PriceSnapshot{Rules: []PriceRule{base, long}}
	snapshot, err := json.Marshal(&p)
	if err != nil {
		t.Fatal(err)
	}
	review := SettlementReview{Pricing: snapshot, Provider: "openai"}
	req := BillingRecord{Currency: CurrencyUSD, ExchangeRate: unit("7"), Ratio: 1}
	// Input is unknown. Output has the same unit price in every candidate tier.
	e := ReviewEvidence{Result: "partial_charge", OutputTokens: integer(1000), CacheWriteShortTokens: integer(99)}
	b, err := CalculateReviewedBill(req, review, e)
	if err != nil || b.SettleCost.String() != "0.07" || b.InputTokens != 0 || b.CacheWriteShortTokens != nil || b.CacheWriteShortPrice != nil || b.BillingMode != nil {
		t.Fatalf("partial: %+v %v", b, err)
	}
	e.Result = "zero_charge"
	if _, err := CalculateReviewedBill(req, review, e); err == nil {
		t.Fatal("discarded verified output")
	}
	e.OutputTokens = nil
	b, err = CalculateReviewedBill(req, review, e)
	if err != nil || !b.SettleCost.IsZero() || b.InputTokens != 0 || b.OutputTokens != 0 {
		t.Fatalf("zero: %+v %v", b, err)
	}
	e.Result = "verified"
	if _, err := CalculateReviewedBill(req, review, e); err == nil {
		t.Fatal("missing input was silently set to zero")
	}
	e = ReviewEvidence{Result: "verified", InputTokens: integer(100), OutputTokens: integer(1), CacheWriteUnclassifiedTokens: integer(50), CachedInputTokens: integer(0), ReportedMode: modeName("default")}
	b, err = CalculateReviewedBill(req, review, e)
	if err != nil || b.CacheCreationTokens != 50 || b.CacheWriteLongTokens != nil || b.SettleCost.String() != "0.00112" {
		t.Fatalf("verified aggregate: %+v %v", b, err)
	}
}

func TestPriceUsageRejectsImpossibleCountsAndUnknownModes(t *testing.T) {
	bill := BillingRecord{Currency: CurrencyCNY, Ratio: 1}
	price := &PriceSnapshot{Rules: []PriceRule{standardTier(0, "1", "1", "2", "5")}}
	for _, q := range []UsageCounts{
		{Input: integer(9), Cached: integer(7), Long: integer(3)},
		{Short: integer(-1)},
		{Cached: integer(math.MaxInt64), Unclassified: integer(1)},
		{Input: integer(math.MaxInt64), Output: integer(1)},
	} {
		if _, err := PriceUsage(bill, price, "anthropic", nil, q); err == nil {
			t.Fatalf("accepted impossible counts %+v", q)
		}
	}
	if err := price.CheckRequestedMode("openai", modeName("fast")); err == nil {
		t.Fatal("unsupported explicit mode allowed")
	}
	if _, err := PriceUsage(bill, price, "openai", modeName("unknown"), UsageCounts{}); err == nil {
		t.Fatal("unknown reported mode billed as standard")
	}
}

func reviewWithRules(t *testing.T, rules ...PriceRule) SettlementReview {
	t.Helper()
	snapshot, err := json.Marshal(PriceSnapshot{Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	return SettlementReview{Pricing: snapshot, Provider: "openai"}
}

func TestReviewedBillUsesOnlyConfirmedMutuallyExclusiveInput(t *testing.T) {
	review := reviewWithRules(t, standardTier(0, "1", "10", "2", "3"))
	bill := BillingRecord{Currency: CurrencyCNY, Ratio: 1}
	e := ReviewEvidence{Result: "partial_charge", InputTokens: integer(100), CachedInputTokens: integer(0), CacheWriteShortTokens: integer(10)}
	got, err := CalculateReviewedBill(bill, review, e)
	if err != nil || got.InputTokens != 10 || got.SettleCost.String() != "0.00002" {
		t.Fatalf("charged unverified ordinary input: %+v, %v", got, err)
	}
	e.CacheWriteTotalTokens = integer(20)
	got, err = CalculateReviewedBill(bill, review, e)
	if err != nil || got.InputTokens != 100 || got.CacheWriteUnclassifiedTokens == nil || *got.CacheWriteUnclassifiedTokens != 10 || got.SettleCost.String() != "0.00012" {
		t.Fatalf("confirmed write aggregate did not reconcile: %+v, %v", got, err)
	}
	e.CacheWriteUnclassifiedTokens = integer(9)
	if _, err := CalculateReviewedBill(bill, review, e); err == nil {
		t.Fatal("accepted an inconsistent residual")
	}
	e.CacheWriteTotalTokens = integer(-1)
	if _, err := CalculateReviewedBill(bill, review, e); err == nil {
		t.Fatal("accepted a negative total")
	}
}

func TestReviewUsesConfirmedLowerBoundForTier(t *testing.T) {
	review := reviewWithRules(t, standardTier(0, "1", "10", "2", "3"), standardTier(101, "1", "10", "4", "5"))
	review.KnownUsage.Short = integer(101)
	e := ReviewEvidence{Result: "partial_charge"}
	bill := BillingRecord{Currency: CurrencyCNY, Ratio: 1}
	got, err := CalculateReviewedBill(bill, review, e)
	if err != nil || got.InputTokens != 101 || got.SettleCost.String() != "0.000404" {
		t.Fatalf("confirmed writes alone determine the long tier: %+v, %v", got, err)
	}
	e.InputTokens = integer(100)
	if _, err := CalculateReviewedBill(bill, review, e); err == nil {
		t.Fatal("accepted input below the confirmed lower bound")
	}
}

func TestReviewKeepsReliableQuantitiesAndModeUnlessStatementCorrectsThem(t *testing.T) {
	rules := []PriceRule{standardTier(0, "1", "10", "2", "3"), {ServiceMode: "openai_priority", ModeMultiplier: *unit("2")}}
	review := reviewWithRules(t, rules...)
	prices := PriceSnapshot{Rules: rules}
	review.KnownMode = prices.ReviewMode("openai", modeName("priority"))
	review.KnownUsage.Output = integer(1000)
	bill := BillingRecord{Currency: CurrencyCNY, Ratio: 1}
	if _, err := CalculateReviewedBill(bill, review, ReviewEvidence{Result: "zero_charge", ReportedMode: modeName(" ")}); err == nil {
		t.Fatal("blank evidence erased confirmed output or mode")
	}
	got, err := CalculateReviewedBill(bill, review, ReviewEvidence{Result: "partial_charge"})
	if err != nil || got.SettleCost.String() != "0.02" || got.BillingMode == nil || *got.BillingMode != "openai_priority" {
		t.Fatalf("lost confirmed output or mode: %+v, %v", got, err)
	}
	got, err = CalculateReviewedBill(bill, review, ReviewEvidence{Result: "zero_charge", OutputTokens: integer(0)})
	if err != nil || !got.SettleCost.IsZero() {
		t.Fatalf("failed to apply statement correction: %+v, %v", got, err)
	}
	review.KnownUsage = UsageCounts{Long: integer(10), WriteTotal: integer(10)}
	got, err = CalculateReviewedBill(bill, review, ReviewEvidence{Result: "partial_charge", CacheWriteTotalTokens: integer(20)})
	if err != nil || got.CacheWriteLongTokens == nil || *got.CacheWriteLongTokens != 10 || got.SettleCost.String() != "0.0001" {
		t.Fatalf("repriced confirmed long writes as unclassified: %+v, %v", got, err)
	}
	if mode := prices.ReviewMode("openai", nil); mode == nil || *mode != "standard" || prices.ReviewMode("openai", modeName("unexpected")) != nil || prices.ReviewMode("openai", modeName("flex")) != nil {
		t.Fatal("review persisted an incorrect default or unconfigured mode")
	}
}
