package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"Xin-api/config"
	"Xin-api/internal/form"
	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

func TestPostgresReconciliationScopeAtomicityAndAudit(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := migrateLedgerSchema(db, true); err != nil {
		t.Fatal(err)
	}
	repo := &logRepo{db: db, backup: openTestBackup(t, db, nil)}
	ledger := repo.backup.LedgerID()
	ctx := WithRequestLedger(context.Background(), ledger)
	user := model.User{Username: "payer", Role: model.UserRoleUser, Password: "unused", Balance: model.MoneyFromFloat(10)}
	admin := model.User{Username: "operator", Password: "unused", Role: model.UserRoleAdmin}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	uid, aid, channel := int64(user.ID), int64(admin.ID), int64(42)
	when := time.Date(2025, 1, 31, 20, 0, 0, 0, time.UTC)
	start, end := when.Add(-time.Hour), when.Add(time.Hour)
	period := config.BillingPeriod{LedgerID: ledger, ChannelID: channel, Period: "provider-cycle-A", Start: start, End: end}
	rawPeriods, err := json.Marshal([]config.BillingPeriod{period})
	if err != nil {
		t.Fatal(err)
	}
	calendar, err := config.ParseBillingPeriods(string(rawPeriods))
	if err != nil {
		t.Fatal(err)
	}
	repo.periods = calendar
	denom := model.MoneyFromFloat(7)
	price, err := json.Marshal(&model.PriceSnapshot{OutputPrice: model.MoneyFromFloat(10), Ratio: 1, Currency: model.CurrencyUSD})
	if err != nil {
		t.Fatal(err)
	}
	newJob := func(id string) model.RequestLog {
		l := model.RequestLog{RequestID: id, LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess, Model: "example", UserID: &uid, ChannelID: &channel, StartedAt: &when, CreatedAt: when}
		b := model.BillingRecord{RequestID: id, UserID: uid, Model: l.Model, ChannelID: &channel, Currency: model.CurrencyUSD, SettleCurrency: model.CurrencyCNY, Ratio: 1, ExchangeRate: &denom}
		negative := int64(-1)
		mode := "bad\x00" + strings.Repeat("速", 66)
		l.RequestedMode, l.ReportedMode = &mode, &mode
		l.CacheWriteShortTokens, l.CacheWriteLongTokens, l.CacheWriteUnclassifiedTokens = &negative, &negative, &negative
		l.InputTokens, l.OutputTokens = math.MaxInt64, 1
		review := model.SettlementReview{Provider: "openai", Reason: "矛盾的输入计量\x00", Usage: json.RawMessage(`{"input_tokens":2,"cached_tokens":3}`), Pricing: price}
		if err := repo.QueueReview(ctx, &l, &b, nil, &review); err != nil {
			t.Fatal(err)
		}
		l = model.RequestLog{}
		if err := db.Where("request_id=?", id).First(&l).Error; err != nil {
			t.Fatal(err)
		}
		return l
	}
	pending := newJob("review-1")
	newJob("review-zero")
	repo.periods = nil // Disabling or replacing the calendar must not change existing snapshots.
	if pending.CacheWriteShortTokens != nil || pending.CacheWriteLongTokens != nil || pending.CacheWriteUnclassifiedTokens != nil || pending.OutputTokens != 0 || pending.RequestedMode == nil || len([]rune(*pending.RequestedMode)) != 64 || strings.ContainsRune(*pending.RequestedMode, 0) {
		t.Fatalf("unsafe provisional log: %+v", pending)
	}
	if err := repo.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := repo.ListReviews(ctx, "", channel, "2025-02-01T00:00:00+08:00/2025-03-01T00:00:00+08:00")
	if err != nil || len(page.Items) != 2 || page.LedgerID != ledger {
		t.Fatalf("pending reviews: %+v, %v", page, err)
	}
	detail, err := repo.GetByID(ctx, pending.ID)
	if err != nil || !detail.AwaitingReconciliation || detail.Billing != nil {
		t.Fatalf("pending detail: %+v, %v", detail, err)
	}
	statement := model.StatementEvidence{LedgerID: ledger, ChannelID: channel, Scope: "period", Reference: "stmt/2025-02", Period: period.Period, Start: &start, End: &end}
	if _, err := repo.RegisterStatement(ctx, statement, uid, user.Username); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("non-admin: %v", err)
	}
	wrong := statement
	wrong.LedgerID = "cb1fb98b-42b6-4ede-a6aa-d623fb71ea22"
	if _, err := repo.RegisterStatement(ctx, wrong, aid, admin.Username); !errors.Is(err, ErrLedgerChanged) {
		t.Fatalf("foreign ledger: %v", err)
	}
	wrong = statement
	wrong.Reference = "  "
	if _, err := repo.RegisterStatement(ctx, wrong, aid, admin.Username); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("blank reference: %v", err)
	}
	qty := int64(1000)
	decision := model.ReviewDecision{LedgerID: ledger, ReviewEvidence: model.ReviewEvidence{Result: "partial_charge", Reason: "输出有渠道明细，输入由平台承担", OutputTokens: &qty}}
	register := func(doc model.StatementEvidence) int64 {
		id, err := repo.RegisterStatement(ctx, doc, aid, admin.Username)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	wrong = statement
	wrong.ChannelID++
	decision.EvidenceID = register(wrong)
	if _, err := repo.ReviewDecision(ctx, pending.RequestID, decision, aid, admin.Username, true); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("foreign channel: %v", err)
	}
	wrong = statement
	wrong.End = &when
	decision.EvidenceID = register(wrong)
	if _, err := repo.ReviewDecision(ctx, pending.RequestID, decision, aid, admin.Username, true); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("exclusive end: %v", err)
	}
	wrong = statement
	shortEnd := when.Add(time.Second)
	wrong.End = &shortEnd
	decision.EvidenceID = register(wrong)
	if _, err := repo.ReviewDecision(ctx, pending.RequestID, decision, aid, admin.Username, false); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("a self-declared subset cannot close the period: %v", err)
	}
	wrong = statement
	wrong.Period = "different"
	decision.EvidenceID = register(wrong)
	if _, err := repo.ReviewDecision(ctx, pending.RequestID, decision, aid, admin.Username, false); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("wrong statement ID: %v", err)
	}
	lateCalendar := newJob("historical-calendar")
	decision.EvidenceID = register(statement)
	if _, err := repo.ReviewDecision(ctx, lateCalendar.RequestID, decision, aid, admin.Username, true); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("unconfigured period: %v", err)
	}
	repo.periods = calendar
	if _, err := repo.ReviewDecision(ctx, lateCalendar.RequestID, decision, aid, admin.Username, false); err != nil {
		t.Fatalf("newly configured historical period: %v", err)
	}
	// A newly configured period may use posted zero evidence when nothing was attested.
	zeroHistory := decision
	zeroHistory.Result, zeroHistory.OutputTokens = "zero_charge", nil
	if _, err := repo.ReviewDecision(ctx, lateCalendar.RequestID, zeroHistory, aid, admin.Username, true); err != nil {
		t.Fatalf("close historical period: %v", err)
	}
	repo.periods = nil
	decision.EvidenceID = register(statement)
	preview, err := repo.ReviewDecision(ctx, pending.RequestID, decision, aid, admin.Username, false)
	if err != nil || preview.SettleCost.String() != "0.07" {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	checkBalance := func(want string) {
		var u model.User
		if err := db.Take(&u, uid).Error; err != nil || u.Balance.String() != want {
			t.Fatalf("balance: %s, want %s, %v", u.Balance.String(), want, err)
		}
	}
	checkBalance("10")
	// Force an error after the debit to verify that audit, debit, log and job are atomic.
	if err := db.Exec("ALTER TABLE audit_logs ADD CONSTRAINT fail_close CHECK (action <> 'reconciliation_closed') NOT VALID").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ReviewDecision(ctx, pending.RequestID, decision, aid, admin.Username, true); err == nil {
		t.Fatal("posted without audit")
	}
	checkBalance("10")
	if err := db.Exec("ALTER TABLE audit_logs DROP CONSTRAINT fail_close").Error; err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			row, err := repo.ReviewDecision(ctx, pending.RequestID, decision, aid, admin.Username, true)
			if err != nil || row.SettleCost.String() != "0.07" {
				t.Errorf("concurrent post: %+v, %v", row, err)
			}
		}()
	}
	wg.Wait()
	checkBalance("9.93")
	// A delayed source handoff cannot recreate a review after its final posting.
	newJob(pending.RequestID)
	zero := decision
	zero.Result = "zero_charge"
	zero.OutputTokens = nil
	zero.Reason = "无可核实用量"
	b, err := repo.ReviewDecision(ctx, "review-zero", zero, aid, admin.Username, true)
	if err != nil || !b.SettleCost.IsZero() || !b.BalanceBefore.Equal(b.BalanceAfter.Decimal) {
		t.Fatalf("zero close: %+v, %v", b, err)
	}
	late := model.StatementEvidence{LedgerID: ledger, Scope: "request", RequestID: pending.RequestID, ChannelID: channel, Reference: "late/detail"}
	register(late)
	audit, err := repo.ReadClosure(ctx, pending.RequestID)
	if err != nil || audit.Actor == nil || *audit.Actor != admin.Username || !strings.Contains(string(audit.After), "original_json_base64") || strings.Contains(string(audit.After), late.Reference) {
		t.Fatalf("wrong final evidence: %+v, %v", audit, err)
	}
	var remaining int64
	if err := db.Model(&model.PendingSettlement{}).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("remaining=%d: %v", remaining, err)
	}
	detail, err = repo.GetByID(ctx, pending.ID)
	if err != nil || detail.Billing == nil || detail.AwaitingReconciliation || detail.Billing.PricingBasis != decision.Reason {
		t.Fatalf("posted detail: %+v, %v", detail, err)
	}
	if detail.OutputTokens != pending.OutputTokens || detail.Billing.OutputTokens != qty || detail.OutputTokens == detail.Billing.OutputTokens {
		t.Fatalf("reported output %d, settled output %d", detail.OutputTokens, detail.Billing.OutputTokens)
	}
	items, err := repo.ListBilling(ctx, form.BillingLogQuery{RequestID: pending.RequestID}, &uid)
	if err != nil || items.Total != 1 || len(items.List) != 1 || items.List[0].PricingBasis != decision.Reason {
		t.Fatalf("billing detail: %+v, %v", items, err)
	}
	var n int64
	if err := db.Model(&model.AuditLog{}).Where("target_id=? AND action='reconciliation_closed' AND result='success'", pending.RequestID).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("closures=%d: %v", n, err)
	}
	checkBalance("9.93")
}

func TestReconciliationExplainsPartialWriteEvidence(t *testing.T) {
	input, zero, short, total, remainder := int64(100), int64(0), int64(5), int64(20), int64(15)
	e := model.ReviewEvidence{Result: "partial_charge", InputTokens: &input, CachedInputTokens: &zero, CacheWriteShortTokens: &short}
	b := model.BillingRecord{InputTokens: short, CacheCreationTokens: short, CacheWriteShortTokens: &short}
	charged, waived := describeReviewItems(&b, e)
	if strings.Contains(charged, "普通输入") || !strings.Contains(waived, "普通输入") || !strings.Contains(charged, "短时写入 5 token") {
		t.Fatalf("partial split charged=%q waived=%q", charged, waived)
	}
	e.CacheWriteTotalTokens = &total
	b.InputTokens, b.CacheCreationTokens, b.CacheWriteUnclassifiedTokens = input, total, &remainder
	charged, waived = describeReviewItems(&b, e)
	if !strings.Contains(charged, "普通输入 80 token") || !strings.Contains(charged, "未分类写入 15 token") || strings.Contains(waived, "普通输入") {
		t.Fatalf("confirmed total charged=%q waived=%q", charged, waived)
	}
}

func TestBillingLookupUsesRequestEvidenceAndDecimalStrings(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := migrateLedgerSchema(db, true); err != nil {
		t.Fatal(err)
	}
	repo := &logRepo{db: db, backup: openTestBackup(t, db, nil)}
	ctx := context.Background()
	uid := int64(42)
	standard, explicit, auto, provider := "standard", "default", "auto", "openai_responses"
	var price model.Money
	if err := price.Scan("0.152407407255"); err != nil {
		t.Fatal(err)
	}
	knownZero, unknown := int64(0), int64(20)
	for _, tc := range []struct {
		id             string
		mode, reported *string
		logged         bool
		want           string
	}{
		{"explicit", &standard, &explicit, true, "上游回报 default，按 standard 计费"},
		{"auto", &standard, &auto, true, "上游未报实际模式，按标准价计费"},
		{"missing", &standard, nil, true, "上游未报实际模式，按标准价计费"},
		{"deepseek-auto", &standard, &auto, true, "上游未报实际模式，按标准价计费"},
		{"no-log", &standard, nil, false, "未记录"},
		{"legacy", nil, nil, true, "未记录"},
	} {
		b := model.BillingRecord{RequestID: tc.id, UserID: uid, Model: "sample", Currency: model.CurrencyCNY, BillingMode: tc.mode,
			InputPrice: price, CacheWriteShortPrice: &price, CacheWriteShortTokens: &knownZero, CacheWriteUnclassifiedTokens: &unknown}
		if err := db.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
		if tc.logged {
			l := model.RequestLog{RequestID: tc.id, UserID: &uid, Model: b.Model, LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess, Provider: &provider, ReportedMode: tc.reported,
				InputTokens: 32, CachedInputTokens: 5, CacheCreationTokens: 20, OutputTokens: 8, ReasoningTokens: 3}
			if tc.id != "legacy" {
				l.CacheWriteLongTokens, l.CacheWriteUnclassifiedTokens = &knownZero, &unknown
			}
			if tc.id == "deepseek-auto" {
				deepseek := "deepseek"
				l.Provider = &deepseek
			}
			if err := db.Create(&l).Error; err != nil {
				t.Fatal(err)
			}
			d, err := repo.GetByID(ctx, l.ID)
			if err != nil || d.Billing.PricingBasis != tc.want {
				t.Fatalf("detail %s: %+v, %v", tc.id, d, err)
			}
			page, err := repo.List(ctx, form.LogListQuery{RequestID: tc.id}, &uid)
			if err != nil || len(page.List) != 1 {
				t.Fatalf("list %s: %+v, %v", tc.id, page, err)
			}
			for _, row := range []model.LogListItem{page.List[0], d.LogListItem} {
				if row.TotalTokens != 40 || row.CachedInputTokens != 5 || row.CacheCreationTokens != 20 || row.ReasoningTokens != 3 ||
					row.CacheWriteShortTokens != nil || !reflect.DeepEqual(row.CacheWriteLongTokens, l.CacheWriteLongTokens) ||
					!reflect.DeepEqual(row.CacheWriteUnclassifiedTokens, l.CacheWriteUnclassifiedTokens) {
					t.Fatalf("request usage %s: %+v", tc.id, row)
				}
			}
		}
		page, err := repo.ListBilling(ctx, form.BillingLogQuery{RequestID: tc.id}, &uid)
		if err != nil || len(page.List) != 1 {
			t.Fatalf("%s: %+v, %v", tc.id, page, err)
		}
		row := page.List[0]
		if row.PricingBasis != tc.want || row.InputPriceExact != "0.152407407255" || row.CacheWriteUnclassifiedCost == nil || *row.CacheWriteUnclassifiedCost != "0.0000030481481451" || row.CacheWriteShortCost == nil || *row.CacheWriteShortCost != "0" || row.CacheWriteLongCost != nil {
			t.Fatalf("breakdown %s: %+v", tc.id, row.BillingBreakdown)
		}
	}
}

func TestReviewUsesSeparateRedisQueueAndNeverAutoDebits(t *testing.T) {
	client := settlementTestRedis(t)
	source := backupTestLedger(t, client)
	foreign := backupTestLedger(t, client)
	ctx := context.Background()
	key := source.backup.key + ":review:v1"
	t.Cleanup(func() { _ = client.Del(ctx, key).Err() })
	ch, uid := int64(42), int64(43)
	now := time.Now()
	l := model.RequestLog{RequestID: "redis-review", ChannelID: &ch, UserID: &uid, Model: "sample", LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess, CreatedAt: now}
	b := model.BillingRecord{RequestID: l.RequestID, UserID: uid, Model: l.Model, ChannelID: &ch, Currency: model.CurrencyCNY}
	review := model.SettlementReview{Provider: "anthropic", Reason: "usage conflict", Pricing: json.RawMessage("{}"), Usage: json.RawMessage(`{"unexpected":"ttl"}`)}
	timed, cancel := context.WithCancel(WithRequestLedger(ctx, source.backup.LedgerID()))
	cancel()
	private := "private-test-payload"
	payload := model.RequestPayload{RequestID: l.RequestID, RequestBody: &private}
	if err := source.QueueReview(timed, &l, &b, &payload, &review); err == nil {
		t.Fatal("expected Redis handoff")
	}
	data, err := client.HGet(ctx, key, l.RequestID).Result()
	if err != nil || strings.Contains(data, private) {
		t.Fatalf("invalid Redis handoff: %v", err)
	}
	if legacy := client.HLen(ctx, source.backup.key).Val(); legacy != 0 {
		t.Fatal("review entered the automatic debit queue")
	}
	if err := source.backup.restore(ctx, foreign.db); !errors.Is(err, ErrLedgerChanged) {
		t.Fatalf("foreign restore: %v", err)
	}
	// Include a well-formed Redis envelope with a mismatched user in the
	// snapshot; one poison entry must not prevent neighboring jobs from draining.
	bad := settlementSnapshot{Version: 1, Review: &review, Log: l, Billing: b}
	bad.Log.RequestID, bad.Billing.RequestID = "bad", "bad"
	bad.Billing.UserID++
	raw, _ := json.Marshal(bad)
	envelope, _ := json.Marshal(backupEntry{LedgerID: source.backup.LedgerID(), Snapshot: raw})
	if err := client.HSet(ctx, key, "bad", envelope).Err(); err != nil {
		t.Fatal(err)
	}
	if err := source.backup.restore(ctx, source.db); err == nil {
		t.Fatal("invalid review should remain visible")
	}
	if client.HLen(ctx, key).Val() != 1 || !client.HExists(ctx, key, "bad").Val() {
		t.Fatal("handoff did not individually acknowledge the valid review")
	}
	if err := source.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	var pending model.PendingSettlement
	if err := source.db.Take(&pending, "request_id=?", l.RequestID).Error; err != nil || pending.LastError == nil || *pending.LastError != awaitingReview {
		t.Fatalf("review was not preserved: %+v, %v", pending, err)
	}
	var n int64
	if err := source.db.Model(&model.BillingRecord{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("unexpected debit: %d,%v", n, err)
	}
	if err := foreign.db.Model(&model.PendingSettlement{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("foreign queue mutated: %d,%v", n, err)
	}
}

func TestVersionedPricedHandoffSkipsLegacyWorkers(t *testing.T) {
	client := settlementTestRedis(t)
	repo := backupTestLedger(t, client)
	ctx := WithRequestLedger(context.Background(), repo.backup.LedgerID())
	key := repo.backup.key + ":priced:v1"
	t.Cleanup(func() { _ = client.Del(context.Background(), key).Err() })
	user := model.User{Username: "priced-user", Password: "unused", Balance: model.MoneyFromFloat(1)}
	if err := repo.db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	id := int64(user.ID)
	mode := "standard"
	var price model.Money
	if err := price.Scan("0.152407407255"); err != nil {
		t.Fatal(err)
	}
	l := model.RequestLog{RequestID: "priced-v1", UserID: &id, Model: "sample", LogType: model.LogTypeConsumption, Status: model.LogStatusSuccess}
	b := model.BillingRecord{RequestID: l.RequestID, UserID: id, Model: l.Model, Currency: model.CurrencyCNY, BillingMode: &mode,
		CacheWriteShortPrice: &price, SettleCost: model.MoneyFromFloat(0.12), TotalCost: model.MoneyFromFloat(0.12)}
	limit, cancel := context.WithCancel(ctx)
	cancel()
	if err := repo.CreateWithBilling(limit, &l, &b, nil); err == nil {
		t.Fatal("expected backup")
	}
	if client.HLen(ctx, key).Val() != 1 || client.HLen(ctx, repo.backup.key).Val() != 0 {
		t.Fatal("v1 handoff visible to legacy worker")
	}
	if err := repo.backup.restore(ctx, repo.db); err != nil {
		t.Fatal(err)
	}
	var visible int64
	if err := repo.db.Model(&model.PendingSettlement{}).Where("last_error IS NULL").Count(&visible).Error; err != nil || visible != 0 {
		t.Fatalf("legacy worker could replay v1 job: %d, %v", visible, err)
	}
	if err := repo.retrySettlements(ctx); err != nil {
		t.Fatal(err)
	}
	var posted model.BillingRecord
	if err := repo.db.Where("request_id=?", l.RequestID).Take(&posted).Error; err != nil || posted.BillingMode == nil || posted.CacheWriteShortPrice == nil || posted.CacheWriteShortPrice.String() != "0.152407407255" || posted.BalanceAfter.String() != "0.88" {
		t.Fatalf("lost effective pricing on replay: %+v, %v", posted, err)
	}
}
