package model

import (
	"encoding/json"
	"time"
)

// SettlementReview is part of the durable pending snapshot. Usage preserves missing
// or contradictory upstream counters even when they cannot be stored in request_logs.
type SettlementReview struct {
	KnownUsage  UsageCounts     `json:"known_usage"`
	KnownMode   *string         `json:"known_mode,omitempty"`
	Provider    string          `json:"provider"`
	Reason      string          `json:"reason"`
	Period      string          `json:"period,omitempty"`
	PeriodStart *time.Time      `json:"period_start,omitempty"`
	PeriodEnd   *time.Time      `json:"period_end,omitempty"`
	Pricing     json.RawMessage `json:"pricing"`
	Usage       json.RawMessage `json:"usage"`
}

type ReviewEvidence struct {
	CacheWriteTotalTokens        *int64  `json:"cache_write_total_tokens,omitempty"`
	Result                       string  `json:"result"`
	Reason                       string  `json:"reason"`
	Reference                    string  `json:"reference,omitempty"`
	ReportedMode                 *string `json:"reported_mode,omitempty"`
	InputTokens                  *int64  `json:"input_tokens,omitempty"`
	OutputTokens                 *int64  `json:"output_tokens,omitempty"`
	CachedInputTokens            *int64  `json:"cached_input_tokens,omitempty"`
	CacheWriteShortTokens        *int64  `json:"cache_write_short_tokens,omitempty"`
	CacheWriteLongTokens         *int64  `json:"cache_write_long_tokens,omitempty"`
	CacheWriteUnclassifiedTokens *int64  `json:"cache_write_unclassified_tokens,omitempty"`
}

// StatementEvidence identifies an attested request detail or the completed
// channel statement covering [Start, End). The timestamps include UTC offsets.
type StatementEvidence struct {
	LedgerID  string     `json:"ledger_id"`
	ChannelID int64      `json:"channel_id"`
	RequestID string     `json:"request_id,omitempty"`
	Period    string     `json:"period,omitempty"`
	Scope     string     `json:"scope"`
	Reference string     `json:"reference"`
	Start     *time.Time `json:"start,omitempty"`
	End       *time.Time `json:"end,omitempty"`
}

type ReviewDecision struct {
	LedgerID   string `json:"ledger_id"`
	EvidenceID int64  `json:"evidence_id"`
	ReviewEvidence
}

type ReviewItem struct {
	RequestID string    `json:"request_id"`
	ChannelID int64     `json:"channel_id"`
	Model     string    `json:"model"`
	UserID    int64     `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	SettlementReview
}

type ReviewPage struct {
	LedgerID string       `json:"ledger_id"`
	Items    []ReviewItem `json:"items"`
	Next     string       `json:"next,omitempty"`
}

type ReviewPosting struct {
	BillingRecord
	ChargedItems  string `json:"charged_items"`
	PlatformItems string `json:"platform_items"`
}

// ClosureDetail is the administrator's copy of the final immutable audit record.
type ClosureDetail struct {
	RequestID string          `json:"request_id"`
	AuditID   int64           `json:"audit_id"`
	Actor     *string         `json:"actor"`
	ClosedAt  time.Time       `json:"closed_at"`
	After     json.RawMessage `json:"after"`
}
