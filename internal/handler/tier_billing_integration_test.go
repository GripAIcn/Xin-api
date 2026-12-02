package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"Xin-api/internal/adapter"
	"Xin-api/internal/inbound"
	"Xin-api/internal/middleware"
	"Xin-api/internal/model"
	"Xin-api/internal/requestctx"
	"Xin-api/internal/routing"
	"Xin-api/internal/service"
	"Xin-api/internal/store/postgresql"
	"Xin-api/internal/testutil"
)

// The simulated channel changes the published price after the second request
// reaches it. Both HTTP shapes must still post exactly the original quote.
func TestTieredHTTPBillingAndAuditLookup(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}, &model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.SettlementLedger{}, &model.PendingSettlement{}, &model.AuditLog{})
	if err != nil {
		t.Fatal(err)
	}
	backup, err := postgresql.OpenSettlementBackup(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	ledger := backup.LedgerID()
	ctx := postgresql.WithRequestLedger(context.Background(), ledger)
	user := model.User{Username: "tier-customer", Password: "unused", Balance: model.MoneyFromFloat(20)}
	admin := model.User{Username: "tier-admin", Role: model.UserRoleAdmin, Password: "unused"}
	for _, u := range []*model.User{&user, &admin} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.ExchangeRate{FromCurrency: "USD", ToCurrency: "CNY", Rate: model.MoneyFromFloat(7)}).Error; err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model  string
			Stream bool
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "routed" {
			t.Errorf("invalid outbound request %+v %v", req, err)
		}
		call := calls.Add(1)
		if call == 2 {
			if err := db.Table("model_prices").Where("name=? AND tier_min_input_tokens=? AND service_mode=?", "example", 100001, "standard").Update("output_price", 100).Error; err != nil {
				t.Error(err)
			}
		}
		mode := "priority"
		if call == 3 {
			mode = "unrecognized"
		}
		body := fmt.Sprintf(`{"id":"resp_test","status":"completed","model":"routed","output":[],"service_tier":%q,"usage":{"input_tokens":100001,"output_tokens":1000,"input_tokens_details":{"cache_write_tokens":20000}}}`, mode)
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", body)
		} else {
			fmt.Fprint(w, body)
		}
	}))
	defer server.Close()
	ch := model.Channel{Name: "synthetic", Provider: "openai_responses", BaseURL: server.URL, Protocol: model.StringArray{"responses"}}
	if err := db.Create(&ch).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO model_prices
		(name,service_mode,tier_min_input_tokens,mode_multiplier,input_price,output_price,cached_input_price,cache_creation_price,cache_write_short_price,cache_write_long_price,currency)
		VALUES ('example','standard',0,1,0.5,3,0.1,1,1,3,'USD'),('example','standard',100001,1,1,6,0.1,2.5,2.5,4,'USD'),
		('example','openai_priority',0,2,NULL,NULL,NULL,NULL,NULL,NULL,'USD'),('example','openai_priority',100001,2,NULL,NULL,NULL,NULL,NULL,NULL,'USD')`).Error; err != nil {
		t.Fatal(err)
	}
	var anchor model.ModelPrice
	if err := db.Where("tier_min_input_tokens=0 AND service_mode='standard'").Take(&anchor).Error; err != nil {
		t.Fatal(err)
	}
	channels := postgresql.NewChannelRepo(db)
	m := model.Model{ChannelID: ch.ID, Name: "alias", UpstreamModel: "routed", Ratio: 1.2}
	if err := channels.CreateModelWithBinding(ctx, &m, &anchor.ID); err != nil {
		t.Fatal(err)
	}
	reg := adapter.NewRegistry()
	reg.Register(adapter.NewResponsesAdapter)
	reg.Register(adapter.NewOpenAIAdapter)
	logs := postgresql.NewLogRepo(db, backup)
	h := NewChatHandler(channels, nil, ledger, time.Minute, routing.NewWeightedRouter(nil), priceTestBreaker{}, service.NewStreamProxy(time.Second, 0, time.Second), reg, inbound.NewRegistry(), logs, postgresql.NewUserRepo(db), &priceTestRates{rate: &model.ExchangeRate{Rate: model.MoneyFromFloat(7)}}, "", false, false)
	call := func(id string, stream bool) {
		t.Helper()
		w := streamTestWriter{httptest.NewRecorder()}
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{"input":"hello","model":"alias","stream":%t,"service_tier":"fast"}`, stream)))
		c.Set(middleware.CtxUserIDKey, int64(user.ID))
		c.Set(middleware.CtxAPIKeyIDKey, int64(10))
		requestctx.Set(c, requestctx.New(id))
		h.HandleResponses(c)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d %s", w.Code, w.Body)
		}
	}
	for i, stream := range []bool{false, true} {
		id := fmt.Sprintf("tier-%d", i)
		call(id, stream)
		var b model.BillingRecord
		var l model.RequestLog
		if err := db.Where("request_id=?", id).Take(&b).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Where("request_id=?", id).Take(&l).Error; err != nil {
			t.Fatal(err)
		}
		if b.BillingMode == nil || *b.BillingMode != "openai_priority" || b.SettleCost.String() != "2.2848168" || b.OutputPrice.String() != "12" || b.CacheWriteShortPrice.String() != "5" || b.CacheWriteShortTokens != nil || b.CacheWriteUnclassifiedTokens == nil || *b.CacheWriteUnclassifiedTokens != 20000 || *l.RequestedMode != "fast" || *l.ReportedMode != "priority" {
			t.Fatalf("unmatched snapshot: %+v %+v", b, l)
		}
	}
	call("needs-evidence", false)
	var pending model.PendingSettlement
	if err := db.Where("request_id=? AND ledger_id=?", "needs-evidence", ledger).Take(&pending).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&user, user.ID).Error; err != nil || user.Balance.String() != "15.4303664" {
		t.Fatalf("unverified request charged: %s %v", user.Balance, err)
	}
	// The operator has a request-specific statement. Mutating current pricing
	// again cannot change either the preview or the subsequent posting.
	if err := db.Table("model_prices").Where("name=? AND tier_min_input_tokens=? AND service_mode=?", "example", 100001, "standard").Update("output_price", 999).Error; err != nil {
		t.Fatal(err)
	}
	statementID, err := logs.RegisterStatement(ctx, model.StatementEvidence{LedgerID: ledger, ChannelID: ch.ID, Scope: "request", RequestID: pending.RequestID, Reference: "test/third-party-detail"}, int64(admin.ID), admin.Username)
	if err != nil {
		t.Fatal(err)
	}
	decision := model.ReviewDecision{LedgerID: ledger, EvidenceID: statementID, ReviewEvidence: model.ReviewEvidence{
		Result: "verified", Reason: "Statement confirms Priority and aggregate writes", ReportedMode: strPtr("priority"),
		InputTokens: i64Ptr(100001), OutputTokens: i64Ptr(1000), CachedInputTokens: i64Ptr(0), CacheWriteUnclassifiedTokens: i64Ptr(20000),
	}}
	for _, post := range []bool{false, true, true} {
		b, err := logs.ReviewDecision(ctx, pending.RequestID, decision, int64(admin.ID), admin.Username, post)
		if err != nil || b.SettleCost.String() != "3.8640168" {
			t.Fatalf("snapshot closure post=%t: %+v %v", post, b, err)
		}
	}
	var l model.RequestLog
	if err := db.Where("request_id=?", pending.RequestID).Take(&l).Error; err != nil {
		t.Fatal(err)
	}
	detail, err := logs.GetByID(ctx, l.ID)
	if err != nil || detail.Billing == nil || detail.Billing.PricingBasis != decision.Reason || *detail.ReportedMode != "unrecognized" || *detail.Billing.BillingMode != "openai_priority" {
		t.Fatalf("closed audit selection: %+v %v", detail, err)
	}
	if err := db.First(&user, user.ID).Error; err != nil || user.Balance.String() != "11.5663496" {
		t.Fatalf("incorrect final balance: %s %v", user.Balance, err)
	}

}
