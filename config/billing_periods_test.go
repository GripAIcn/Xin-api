package config

import (
	"strings"
	"testing"
	"time"
)

func TestStatementPeriodCalendar(t *testing.T) {
	const ledger = "b8b04cbb-12d1-453e-bbfc-51149c4586a5"
	const march = `{"ledger_id":"b8b04cbb-12d1-453e-bbfc-51149c4586a5","channel_id":7,"period":"March","start":"2025-03-01T00:00:00-05:00","end":"2025-04-01T00:00:00-04:00"}`
	const april = `{"ledger_id":"b8b04cbb-12d1-453e-bbfc-51149c4586a5","channel_id":7,"period":"April","start":"2025-04-01T04:00:00Z","end":"2025-05-01T04:00:00Z"}`
	p, err := ParseBillingPeriods("[" + april + "," + march + "]")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ at, period string }{
		{"2025-03-01T04:59:59Z", ""}, {"2025-03-01T05:00:00Z", "March"},
		{"2025-04-01T03:59:59Z", "March"}, {"2025-04-01T04:00:00Z", "April"}, {"2025-05-01T04:00:00Z", ""},
	} {
		at, _ := time.Parse(time.RFC3339, tc.at)
		got, ok := p.At(ledger, 7, at)
		if got.Period != tc.period || ok != (tc.period != "") {
			t.Fatalf("%s maps to %+v, %v", tc.at, got, ok)
		}
		if _, ok := p.At("another-ledger", 7, at); ok {
			t.Fatal("used a foreign ledger period")
		}
		if _, ok := p.At(ledger, 8, at); ok {
			t.Fatal("used a different channel period")
		}
	}
	for _, raw := range []string{
		"[" + march + "," + march + "]",
		"[" + march + "," + strings.Replace(april, "04-01T04", "04-01T03", 1) + "]",
		"[" + march + "," + strings.Replace(april, "April", "March", 1) + "]",
		"[" + strings.Replace(march, "-05:00", "", 1) + "]",
		"[" + strings.Replace(march, ledger, "unknown", 1) + "]",
		"[" + strings.Replace(march, "channel_id", "channel", 1) + "]",
		"[] trailing", "null",
	} {
		if _, err := ParseBillingPeriods(raw); err == nil {
			t.Fatalf("invalid calendar accepted: %s", raw)
		}
	}
}
