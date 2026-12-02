package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// BillingPeriod is the operator-configured interval printed on a channel's
// statement. Explicit offsets permit irregular periods and daylight-saving changes.
type BillingPeriod struct {
	LedgerID  string    `json:"ledger_id"`
	ChannelID int64     `json:"channel_id"`
	Period    string    `json:"period"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
}

type billingPeriodKey struct {
	ledger  string
	channel int64
}

type BillingPeriods map[billingPeriodKey][]BillingPeriod

func ParseBillingPeriods(raw string) (BillingPeriods, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var entries []BillingPeriod
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entries); err != nil {
		return nil, err
	}
	if decoder.Decode(new(any)) != io.EOF || entries == nil {
		return nil, errors.New("expected a JSON array of statement periods")
	}

	periods := make(BillingPeriods)
	for i, p := range entries {
		id, err := uuid.Parse(p.LedgerID)
		if err != nil || id == uuid.Nil || p.ChannelID <= 0 || p.Period == "" || strings.TrimSpace(p.Period) != p.Period ||
			len(p.Period) > 128 || strings.ContainsRune(p.Period, 0) || p.Start.IsZero() || !p.End.After(p.Start) {
			return nil, fmt.Errorf("invalid statement period at index %d", i)
		}
		key := billingPeriodKey{id.String(), p.ChannelID}
		periods[key] = append(periods[key], p)
	}
	for key, group := range periods {
		sort.Slice(group, func(i, j int) bool { return group[i].Start.Before(group[j].Start) })
		labels := map[string]bool{}
		for i, p := range group {
			if labels[p.Period] || (i > 0 && p.Start.Before(group[i-1].End)) {
				return nil, fmt.Errorf("overlapping or repeated statement period in ledger %s channel %d", key.ledger, key.channel)
			}
			labels[p.Period] = true
		}
	}
	return periods, nil
}

func (periods BillingPeriods) At(ledger string, channel int64, at time.Time) (BillingPeriod, bool) {
	group := periods[billingPeriodKey{ledger, channel}]
	i := sort.Search(len(group), func(i int) bool { return group[i].End.After(at) })
	if i == len(group) || at.Before(group[i].Start) {
		return BillingPeriod{}, false
	}
	return group[i], true
}
