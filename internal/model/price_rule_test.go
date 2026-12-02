package model

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

func TestPriceRulesRejectMissingOrAmbiguousRates(t *testing.T) {
	var row PriceRule
	for _, body := range []string{
		`{"tier_min_input_tokens":0,"service_mode":"fast"}`,
		`{"tier_min_input_tokens":0,"service_mode":"fast","mode_multiplier":null}`,
		`{"tier_min_input_tokens":0,"service_mode":"fast","mode_multiplier":""}`,
		`{"service_mode":"fast","mode_multiplier":0}`,
	} {
		if err := json.Unmarshal([]byte(body), &row); err == nil {
			t.Fatalf("accepted incomplete rule %s", body)
		}
	}
	if err := json.Unmarshal([]byte(`{"tier_min_input_tokens":0,"service_mode":"fast","mode_multiplier":0}`), &row); err != nil {
		t.Fatal(err)
	}
	one, zero := MoneyFromFloat(1), MoneyFromFloat(0)
	standard := PriceRule{ServiceMode: "standard", ModeMultiplier: one, InputPrice: &one, OutputPrice: &one, CachedInputPrice: &one, CacheWriteShortPrice: &zero, CacheWriteLongPrice: &one}
	long := standard
	long.TierMinInputTokens = 100001
	fastLong := row
	fastLong.TierMinInputTokens = long.TierMinInputTokens
	if err := ValidatePriceRules([]PriceRule{standard, row, long, fastLong}); err != nil {
		t.Fatal(err)
	}
	third := standard
	third.TierMinInputTokens = 200001
	explicitPrice := row
	explicitPrice.InputPrice = &zero
	missingHalf := standard
	missingHalf.CacheWriteLongPrice = nil
	for _, bad := range [][]PriceRule{
		{standard, standard}, {row}, {long}, {standard, row, long}, {standard, long, third},
		{standard, explicitPrice}, {missingHalf},
	} {
		if ValidatePriceRules(bad) == nil {
			t.Fatalf("accepted invalid rules %+v", bad)
		}
	}
	exact := NewMoney(decimal.RequireFromString("999999999999.12345678"))
	standard.InputPrice = &exact
	b, err := json.Marshal(standard)
	if err != nil || !strings.Contains(string(b), `"999999999999.12345678"`) {
		t.Fatalf("exact decimal lost: %s, %v", b, err)
	}
}
