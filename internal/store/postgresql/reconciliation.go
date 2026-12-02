package postgresql

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/internal/model"
)

const awaitingReview = "awaiting_reconciliation"

var ErrInvalidReview = errors.New("对账资料无效")

func invalidReview(reason string) error { return fmt.Errorf("%w：%s", ErrInvalidReview, reason) }

func (r *logRepo) QueueReview(ctx context.Context, entry *model.RequestLog, bill *model.BillingRecord, payload *model.RequestPayload, review *model.SettlementReview) error {
	owner := requestLedger(ctx)
	if r.backup != nil && r.backup.LedgerID() != owner {
		return ErrLedgerChanged
	}
	if review == nil || strings.TrimSpace(review.Reason) == "" || !json.Valid(review.Pricing) || !json.Valid(review.Usage) {
		return invalidReview("缺少原始计量、价格快照或待核对原因")
	}
	reviewCopy := *review
	s := settlementSnapshot{Version: 1, Log: *entry, Billing: *bill, Review: &reviewCopy}
	if s.Log.CreatedAt.IsZero() {
		s.Log.CreatedAt = time.Now()
	}

	r.resolveReviewPeriod(owner, s)
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	job := model.PendingSettlement{RequestID: s.Log.RequestID, Snapshot: data}
	if err := enqueueReview(ctx, r.db, owner, job); err != nil {
		return r.backup.store(ctx, &s, err)
	}
	if payload != nil {
		copy := *payload
		copy.CreatedAt = s.Log.CreatedAt
		if err := r.CreatePayload(ctx, &copy); err != nil {
			log.Printf("[billing] write review payload %s: %v", entry.RequestID, err)
		}
	}
	return nil
}

func decodeReview(job model.PendingSettlement) (settlementSnapshot, error) {
	var s settlementSnapshot
	err := json.Unmarshal(job.Snapshot, &s)
	if err != nil || s.Version != 1 || s.Review == nil || strings.TrimSpace(job.RequestID) == "" ||
		s.Log.RequestID != job.RequestID || s.Billing.RequestID != job.RequestID || s.Log.UserID == nil ||
		s.Billing.UserID != *s.Log.UserID || s.Billing.Model != s.Log.Model || s.Log.ChannelID == nil ||
		s.Billing.ChannelID == nil || *s.Billing.ChannelID != *s.Log.ChannelID || s.Log.LogType != model.LogTypeConsumption {
		return s, errInvalidSnapshot
	}
	return s, nil
}

// Store a provisional log atomically with the quarantined job. The error marker
// also prevents older versions of the recovery worker from debiting this request.
func enqueueReview(ctx context.Context, db *gorm.DB, expected string, job model.PendingSettlement) error {
	s, err := decodeReview(job)
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		owner, err := lockSettlementLedger(tx, expected)
		if err != nil {
			return err
		}
		marker := awaitingReview
		job.LedgerID, job.LastError = &owner, &marker
		insertion := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&job)
		if insertion.Error != nil {
			return insertion.Error
		}
		if insertion.RowsAffected == 0 {
			var existing model.PendingSettlement
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id = ?", job.RequestID).Take(&existing).Error; err != nil {
				return err
			}
			old, err := decodeReview(existing)
			if err != nil || existing.LedgerID == nil || *existing.LedgerID != owner || existing.LastError == nil || *existing.LastError != marker || old.Billing.UserID != s.Billing.UserID || old.Billing.Model != s.Billing.Model || *old.Billing.ChannelID != *s.Billing.ChannelID {
				return invalidReview("请求 ID 已由其他待办占用")
			}
			return nil
		}
		log := s.Log
		normalizeSettlementDiagnostics(&log)
		for _, ptr := range []**int64{&log.CacheWriteShortTokens, &log.CacheWriteLongTokens, &log.CacheWriteUnclassifiedTokens} {
			if *ptr != nil && **ptr < 0 {
				*ptr = nil
			}
		}
		log.TotalCost = model.Money{}
		// Raw values including invalid aggregates remain in the immutable snapshot.
		if log.InputTokens < 0 || log.CachedInputTokens < 0 || log.CacheCreationTokens < 0 || log.CachedInputTokens > log.InputTokens || log.CacheCreationTokens > log.InputTokens-log.CachedInputTokens {
			log.InputTokens, log.CachedInputTokens, log.CacheCreationTokens = 0, 0, 0
		}
		if log.OutputTokens < 0 || log.OutputTokens > math.MaxInt64-log.InputTokens {
			log.OutputTokens = 0
		}
		insert := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "request_id"}}, DoNothing: true}).Create(&log)
		if insert.Error != nil {
			return insert.Error
		}
		if insert.RowsAffected == 0 {
			// A previous successful posting can race a delayed Redis handoff.
			if err := readSettled(tx, &s); err != nil {
				return err
			}
			if s.Billing.ChannelID == nil || *s.Billing.ChannelID != *log.ChannelID {
				return errInvalidSnapshot
			}
			return tx.Delete(&job).Error
		}
		return nil
	})
}

func (r *logRepo) ListReviews(ctx context.Context, cursor string, channel int64, period string) (*model.ReviewPage, error) {
	result := model.ReviewPage{Items: []model.ReviewItem{}}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		owner, err := lockSettlementLedger(tx, r.backup.LedgerID())
		if err != nil {
			return err
		}
		result.LedgerID = owner
		q := tx.Table("pending_settlements AS p").Select("p.*").Joins("JOIN request_logs l ON l.request_id=p.request_id").
			Where("p.last_error=? AND p.ledger_id=? AND p.request_id>?", awaitingReview, owner, cursor)
		if channel > 0 {
			q = q.Where("l.channel_id=?", channel)
		}
		if period != "" {
			// Operators enter the bounds printed on the statement, including offsets.
			start, end, err := parseReviewRange(period)
			if err != nil {
				return err
			}
			q = q.Where("COALESCE(l.started_at,l.created_at)>=? AND COALESCE(l.started_at,l.created_at)<?", start, end)
		}
		var jobs []model.PendingSettlement
		if err = q.Order("p.request_id").Limit(51).Find(&jobs).Error; err != nil {
			return err
		}
		if len(jobs) > 50 {
			result.Next = jobs[49].RequestID
			jobs = jobs[:50]
		}
		for _, job := range jobs {
			s, err := decodeReview(job)
			if err != nil {
				return err
			}
			r.resolveReviewPeriod(owner, s)
			result.Items = append(result.Items, model.ReviewItem{RequestID: job.RequestID, ChannelID: *s.Log.ChannelID, UserID: s.Billing.UserID, Model: s.Log.Model, CreatedAt: reviewTime(s), SettlementReview: *s.Review})
		}
		return nil
	})
	return &result, err
}

// Use the authenticated ledger and original request time. Legacy snapshots without
// bounds can be completed after the operator has configured the channel calendar.
func (r *logRepo) resolveReviewPeriod(ledger string, s settlementSnapshot) {
	v := s.Review
	if v.PeriodStart != nil || v.PeriodEnd != nil || s.Log.ChannelID == nil {
		return
	}
	p, ok := r.periods.At(ledger, *s.Log.ChannelID, reviewTime(s))
	if ok && (v.Period == "" || v.Period == p.Period) {
		v.Period, v.PeriodStart, v.PeriodEnd = p.Period, &p.Start, &p.End
	}
}

func parseReviewRange(value string) (time.Time, time.Time, error) {
	a, b, ok := strings.Cut(value, "/")
	start, err1 := time.Parse(time.RFC3339, a)
	end, err2 := time.Parse(time.RFC3339, b)
	if !ok || err1 != nil || err2 != nil || !end.After(start) {
		return start, end, invalidReview("账期须为含时区的起止时间")
	}
	return start, end, nil
}
func reviewTime(s settlementSnapshot) time.Time {
	if s.Log.StartedAt != nil {
		return *s.Log.StartedAt
	}
	return s.Log.CreatedAt
}

func (r *logRepo) reviewTx(ctx context.Context, ledger string, actor int64, f func(*gorm.DB) error) error {
	if ledger == "" || (r.backup != nil && r.backup.LedgerID() != ledger) {
		return ErrLedgerChanged
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockSettlementLedger(tx, ledger); err != nil {
			return err
		}
		// Recheck the principal in this ledger under the same transaction as the charge.
		var user model.User
		if err := tx.Select("id, role, status").Where("id=? AND role=? AND status=?", actor, model.UserRoleAdmin, model.UserStatusActive).Take(&user).Error; err != nil {
			return err
		}
		return f(tx)
	})
}

func (r *logRepo) RegisterStatement(ctx context.Context, doc model.StatementEvidence, actor int64, username string) (int64, error) {
	doc.Reference = strings.TrimSpace(doc.Reference)
	if doc.ChannelID <= 0 || doc.Reference == "" || len(doc.Reference) > 2048 || strings.ContainsRune(doc.Reference+doc.Period+doc.RequestID, 0) {
		return 0, invalidReview("需提供渠道和凭据引用")
	}
	switch doc.Scope {
	case "request":
		if strings.TrimSpace(doc.RequestID) == "" || len(doc.RequestID) > 64 {
			return 0, invalidReview("缺少请求 ID")
		}
	case "period":
		if doc.RequestID != "" || doc.End == nil || doc.Start == nil || !doc.End.After(*doc.Start) || doc.End.After(time.Now()) {
			return 0, invalidReview("须登记已结束的渠道账期")
		}
	default:
		return 0, invalidReview("无效的凭据范围")
	}
	var id int64
	err := r.reviewTx(ctx, doc.LedgerID, actor, func(tx *gorm.DB) error {
		action := "reconciliation_evidence"
		target := "billing_statement"
		key := fmt.Sprint(doc.ChannelID)
		if doc.Scope == "request" {
			key, target = doc.RequestID, "billing_request"
			var job model.PendingSettlement
			err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Where("request_id=? AND ledger_id=? AND last_error=?", doc.RequestID, doc.LedgerID, awaitingReview).Take(&job).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				var posted model.BillingRecord
				if err = tx.Where("request_id=? AND channel_id=? AND reconciliation_result IS NOT NULL", doc.RequestID, doc.ChannelID).Take(&posted).Error; err != nil {
					return err
				}
				action = "reconciliation_late_evidence"
			} else if err != nil {
				return err
			} else {
				s, err := decodeReview(job)
				if err != nil {
					return err
				}
				if *s.Log.ChannelID != doc.ChannelID {
					return invalidReview("单笔凭据的渠道不匹配")
				}
			}
		}
		data, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		audit := model.AuditLog{UserID: &actor, UserName: &username, Action: action, TargetType: &target, TargetID: &key, Result: model.AuditResultSuccess, After: data}
		if err := tx.Create(&audit).Error; err != nil {
			return err
		}
		id = audit.ID
		return nil
	})
	return id, err
}

func loadStatement(tx *gorm.DB, id int64, s settlementSnapshot, req model.ReviewDecision) (model.StatementEvidence, error) {
	var doc model.StatementEvidence
	var a model.AuditLog
	if err := tx.Where("id=? AND action='reconciliation_evidence' AND target_type IN ('billing_statement','billing_request') AND result='success'", id).Take(&a).Error; err != nil {
		return doc, err
	}
	if err := json.Unmarshal(a.After, &doc); err != nil {
		return doc, err
	}
	if doc.LedgerID != req.LedgerID || doc.ChannelID != *s.Log.ChannelID {
		return doc, invalidReview("凭据的账库、渠道或账期与待办不匹配")
	}
	if doc.Scope == "request" {
		if doc.RequestID != s.Log.RequestID || req.Result != "verified" {
			return doc, invalidReview("单笔凭据仅可用于核实该请求的全部金额")
		}
	} else {
		at := reviewTime(s)
		period := s.Review
		if period.PeriodStart == nil || period.PeriodEnd == nil || period.Period == "" {
			return doc, invalidReview("该请求尚无已配置的渠道账期，仅可凭单笔明细全部核实")
		}
		if doc.Scope != "period" || doc.Period != period.Period || doc.Start == nil || doc.End == nil ||
			!doc.Start.Equal(*period.PeriodStart) || !doc.End.Equal(*period.PeriodEnd) ||
			at.Before(*doc.Start) || !at.Before(*doc.End) || doc.End.After(time.Now()) {
			return doc, invalidReview("请求不属于已完成对账的渠道账期")
		}
	}
	return doc, nil
}

type closureAudit struct {
	StatementID   int64                   `json:"statement_id"`
	Statement     model.StatementEvidence `json:"statement"`
	Review        *model.SettlementReview `json:"review"`
	Evidence      model.ReviewEvidence    `json:"evidence"`
	Summary       string                  `json:"summary"`
	Charge        model.BillingRecord     `json:"charge"`
	ChargedItems  string                  `json:"charged_items"`
	PlatformItems string                  `json:"platform_items"`
}

func (r *logRepo) ReviewDecision(ctx context.Context, requestID string, decision model.ReviewDecision, actor int64, username string, post bool) (*model.ReviewPosting, error) {
	if strings.TrimSpace(requestID) == "" || len(requestID) > 64 || decision.EvidenceID <= 0 || strings.TrimSpace(decision.Reason) == "" || len(decision.Reason) > 2000 || strings.ContainsRune(decision.Reason, 0) {
		return nil, invalidReview("缺少凭据、请求 ID 或用户可见的选价及分项说明")
	}
	if decision.Result != "verified" && decision.Result != "partial_charge" && decision.Result != "zero_charge" {
		return nil, invalidReview("结案结果无效")
	}
	var posted model.ReviewPosting
	bill := &posted.BillingRecord
	err := r.reviewTx(ctx, decision.LedgerID, actor, func(tx *gorm.DB) error {
		var job model.PendingSettlement
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id=? AND ledger_id=? AND last_error=?", requestID, decision.LedgerID, awaitingReview).Take(&job).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Repeated confirmation returns the authoritative posted bill.
			if err := tx.Where("request_id=? AND reconciliation_result IS NOT NULL", requestID).Take(bill).Error; err != nil {
				return err
			}
			var parts struct{ ChargedItems, PlatformItems string }
			if err := tx.Table("audit_logs").Select("after->>'charged_items' AS charged_items, after->>'platform_items' AS platform_items").Where("target_id=? AND target_type='billing_request' AND action='reconciliation_closed' AND result='success'", requestID).Take(&parts).Error; err != nil {
				return err
			}
			posted.ChargedItems, posted.PlatformItems = parts.ChargedItems, parts.PlatformItems
			return nil
		}
		if err != nil {
			return err
		}
		s, err := decodeReview(job)
		if err != nil {
			return err
		}
		r.resolveReviewPeriod(decision.LedgerID, s)
		statement, err := loadStatement(tx, decision.EvidenceID, s, decision)
		if err != nil {
			return err
		}
		decision.Reference = statement.Reference
		decision.ReviewEvidence = s.Review.WithKnownUsage(decision.ReviewEvidence)
		*bill, err = model.CalculateReviewedBill(s.Billing, *s.Review, decision.ReviewEvidence)
		if err != nil {
			return invalidReview(err.Error())
		}
		bill.ReconciliationResult = &decision.Result
		bill.Status = model.BillingStatusSettled
		posted.ChargedItems, posted.PlatformItems = describeReviewItems(bill, decision.ReviewEvidence)
		if !post {
			return nil
		}
		// Keep the upstream counters together. The billed quantities belong to
		// the finalized ledger record and can differ from the original report.
		values := map[string]any{"total_cost": bill.TotalCost, "currency": bill.Currency}
		update := tx.Model(&model.RequestLog{}).Where("request_id=? AND user_id=? AND log_type=?", requestID, bill.UserID, model.LogTypeConsumption).Updates(values)
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return errInvalidSnapshot
		}
		if err := debitUser(tx, bill, clause.Locking{Strength: "UPDATE"}); err != nil {
			return err
		}
		record := closureAudit{StatementID: decision.EvidenceID, Statement: statement, Review: s.Review, Evidence: decision.ReviewEvidence, Summary: strings.TrimSpace(decision.Reason), Charge: *bill, ChargedItems: posted.ChargedItems, PlatformItems: posted.PlatformItems}
		data, err := marshalClosure(record)
		if err != nil {
			return err
		}
		target := "billing_request"
		audit := model.AuditLog{Action: "reconciliation_closed", TargetType: &target, TargetID: &requestID, UserID: &actor, UserName: &username, Result: model.AuditResultSuccess, After: data}
		if err := tx.Create(&audit).Error; err != nil {
			return err
		}
		return tx.Delete(&job).Error
	})
	if err != nil {
		return nil, err
	}
	return &posted, nil
}

// Derive the disposition of each component from the amounts actually accepted by
// the calculator. Free verified usage remains distinguishable from a waived item.
func describeReviewItems(b *model.BillingRecord, e model.ReviewEvidence) (string, string) {
	// The caller already validated the same evidence when pricing the bill.
	usage, _ := e.ConfirmedUsage()
	var ordinary *int64
	writesCovered := e.CompleteWrites()
	if usage.Input != nil && usage.Cached != nil && writesCovered {
		n := *usage.Input - *usage.Cached
		for _, cnt := range []*int64{usage.Short, usage.Long, usage.Unclassified} {
			if cnt != nil {
				n -= *cnt
			}
		}
		ordinary = &n
	}
	chargedInput := b.InputTokens - b.CachedInputTokens - b.CacheCreationTokens
	var charged, waived []string
	for i, item := range []struct {
		name             string
		observed, posted *int64
	}{
		{"普通输入", ordinary, &chargedInput}, {"输出", usage.Output, &b.OutputTokens}, {"缓存读取", usage.Cached, &b.CachedInputTokens},
		{"短时写入", usage.Short, b.CacheWriteShortTokens}, {"长时写入", usage.Long, b.CacheWriteLongTokens},
		{"未分类写入", usage.Unclassified, b.CacheWriteUnclassifiedTokens},
	} {
		if i >= 3 && item.observed == nil && writesCovered {
			continue
		}
		if e.Result != "zero_charge" && item.observed != nil && item.posted != nil && *item.posted == *item.observed {
			charged = append(charged, fmt.Sprintf("%s %d token", item.name, *item.posted))
		} else {
			waived = append(waived, item.name)
		}
	}
	return strings.Join(charged, "、"), strings.Join(waived, "、")
}

// PostgreSQL JSONB rejects U+0000. Keep the original encoded bytes as evidence
// when an upstream string requires a replacement in the searchable projection.
func marshalClosure(record closureAudit) ([]byte, error) {
	raw, err := json.Marshal(record)
	if err != nil || !bytes.Contains(raw, []byte(`\u0000`)) {
		return raw, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var obj map[string]any
	if err := decoder.Decode(&obj); err != nil {
		return nil, err
	}
	var sanitize func(any) any
	sanitize = func(value any) any {
		switch v := value.(type) {
		case string:
			return strings.ReplaceAll(v, "\x00", "�")
		case []any:
			for i := range v {
				v[i] = sanitize(v[i])
			}
		case map[string]any:
			clean := make(map[string]any, len(v))
			for k, child := range v {
				clean[strings.ReplaceAll(k, "\x00", "�")] = sanitize(child)
			}
			return clean
		}
		return value
	}
	obj = sanitize(obj).(map[string]any)
	obj["original_json_base64"] = raw
	return json.Marshal(obj)
}

func (r *logRepo) ReadClosure(ctx context.Context, requestID string) (*model.ClosureDetail, error) {
	var audit model.AuditLog
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockSettlementLedger(tx, r.backup.LedgerID()); err != nil {
			return err
		}
		return tx.Where("target_type='billing_request' AND action='reconciliation_closed' AND result='success' AND target_id=?", requestID).Take(&audit).Error
	})
	if err != nil {
		return nil, err
	}
	return &model.ClosureDetail{RequestID: requestID, AuditID: audit.ID, Actor: audit.UserName, ClosedAt: audit.CreatedAt, After: audit.After}, nil
}
