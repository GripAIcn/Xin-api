package handler

import (
	"context"
	"fmt"
	"io"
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
	"Xin-api/internal/routing"
	"Xin-api/internal/service"
)

type responsesReviewLogs struct {
	priceTestLogs
	review *model.SettlementReview
}

type responsesModelRepo struct {
	*priceTestChannels
	capabilities model.StringArray
}

func (r *responsesModelRepo) ResolveModelRoute(ctx context.Context, channelID int64, name, currency string) (*model.ModelRoute, error) {
	route, err := r.priceTestChannels.ResolveModelRoute(ctx, channelID, name, currency)
	if err == nil {
		route.Capabilities = r.capabilities
	}
	return route, err
}

func (r *responsesReviewLogs) QueueReview(_ context.Context, log *model.RequestLog, _ *model.BillingRecord, _ *model.RequestPayload, review *model.SettlementReview) error {
	r.log = log
	r.review = review
	return nil
}

func TestResponsesHTTPBillingAndLaunchBoundary(t *testing.T) {
	const good = `{"model":"m","input":"hi","service_tier":"default"}`
	for _, tc := range []struct {
		name, provider, body  string
		usageState            string
		stream                bool
		wantCalls, wantStatus int
	}{
		{"native", "openai_responses", good, "complete", false, 1, 200},
		{"native_stream", "openai_responses", `{"model":"m","input":"hi","service_tier":"default","stream":true}`, "complete", true, 1, 200},
		{"native_stream_only_provisional_usage", "openai_responses", `{"model":"m","input":"hi","service_tier":"default","stream":true}`, "provisional", true, 1, 200},
		{"native_unverified", "openai_responses", good, "complete", false, 1, 200},
		{"native_unverified_split_only", "openai_responses", good, "split_only", false, 1, 200},
		{"native_usage_missing", "openai_responses", good, "missing", false, 1, 200},
		{"native_http_200_interrupted", "openai_responses", good, "truncated", false, 1, 503},
		{"compat", "openai", good, "complete", false, 1, 200},
		{"compat_window", "openai", `{"model":"m","input":"hi","background_options":{"completion_window":"2h"}}`, "complete", false, 0, 400},
		{"native_built_in", "openai_responses", `{"model":"m","input":"hi","tool_choice":{"type":"file_search"}}`, "complete", false, 0, 400},
		{"native_continuation", "openai_responses", `{"model":"m","previous_response_id":"resp1"}`, "complete", false, 0, 400},
		{"unsupported_tier_across_protocols", "anthropic", good, "complete", false, 0, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				b, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(b), `"service_tier":"default"`) {
					t.Errorf("tier dropped from request: %s", b)
				}
				if tc.provider == "openai" {
					if r.URL.Path != "/v1/chat/completions" {
						t.Errorf("wrong endpoint: %s", r.URL)
					}
					fmt.Fprint(w, `{"id":"r","choices":[{"message":{"role":"assistant","content":"hello"}}],"service_tier":"default","usage":{"prompt_tokens":30,"completion_tokens":8}}`)
					return
				}
				if r.URL.Path != "/v1/responses" {
					t.Errorf("wrong native endpoint %s", r.URL)
				}
				const split = `"cache_write_tokens_details":{"ttl_30m_tokens":2,"ttl_12h_tokens":3}`
				usage := `{"input_tokens":30,"output_tokens":8,"input_tokens_details":{"cache_write_tokens":5,` + split + `}}`
				if tc.usageState == "truncated" {
					w.Header().Set("Content-Length", "4096")
					w.WriteHeader(http.StatusOK)
					return
				}
				if tc.usageState == "missing" {
					usage = `{"input_tokens":30}`
				}
				if tc.usageState == "split_only" {
					usage = `{"input_tokens":30,"output_tokens":8,"input_tokens_details":{` + split + `}}`
				}
				msg := fmt.Sprintf(`{"id":"r","status":"completed","model":"m","service_tier":"default","usage":%s,"output":[]}`, usage)
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					if tc.usageState == "provisional" {
						fmt.Fprintf(w, "data: {\"type\":\"response.in_progress\",\"response\":%s}\n\n", msg)
						msg = `{"id":"r","status":"completed","model":"m","service_tier":"default"}`
					}
					fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", msg)
				} else {
					fmt.Fprint(w, msg)
				}
			}))
			defer server.Close()
			channel := model.Channel{ID: 1, Provider: tc.provider, BaseURL: server.URL, Weight: 1, Priority: 1, MaxRetries: 1, Protocol: model.StringArray{"responses"}}
			price := &model.PriceSnapshot{OutputPrice: model.MoneyFromFloat(1_000_000), Currency: model.CurrencyCNY, Ratio: 1}
			backup := channel
			backup.ID, backup.Priority = 2, 0
			repo := &responsesModelRepo{priceTestChannels: &priceTestChannels{channels: []model.Channel{channel, backup}, priceByChannel: map[int64]*model.PriceSnapshot{1: price, 2: price}}}
			if tc.name == "native" || tc.name == "native_stream" {
				repo.capabilities = model.StringArray{model.CapabilityCacheWrite30m12h}
			}
			registry := adapter.NewRegistry()
			registry.Register(adapter.NewOpenAIAdapter)
			registry.Register(adapter.NewResponsesAdapter)
			registry.Register(adapter.NewAnthropicAdapter)
			logs := new(responsesReviewLogs)
			h := NewChatHandler(repo, offlinePriceTestCache(t), "test-ledger", time.Minute, routing.NewWeightedRouter(nil), priceTestBreaker{}, service.NewStreamProxy(time.Second, 0, time.Second), registry, inbound.NewRegistry(), logs, priceTestUser{}, nil, "", false, false)
			w := streamTestWriter{httptest.NewRecorder()}
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tc.body))
			c.Set(middleware.CtxUserIDKey, int64(10))
			c.Set(middleware.CtxAPIKeyIDKey, int64(20))
			h.HandleResponses(c)
			if int(calls.Load()) != tc.wantCalls || w.Code != tc.wantStatus {
				t.Fatalf("calls=%d status=%d body=%s", calls.Load(), w.Code, w.Body)
			}
			switch {
			case tc.wantCalls == 0:
				if logs.billing != nil || logs.review != nil {
					t.Fatalf("rejected request reached billing")
				}
				if tc.name == "unsupported_tier_across_protocols" && (logs.log == nil || logs.log.RequestedMode == nil || *logs.log.RequestedMode != "default") {
					t.Fatalf("missing requested mode on rejection: %+v", logs.log)
				}
			case tc.usageState != "complete":
				reason := "missing"
				if tc.usageState == "split_only" {
					reason = "unverified"
				}
				if logs.billing != nil || logs.review == nil || logs.log == nil || !strings.Contains(logs.review.Reason, reason) {
					t.Fatalf("missing usage must await review, bill=%+v review=%+v", logs.billing, logs.review)
				}
				if tc.usageState == "provisional" && logs.review.KnownUsage != (model.UsageCounts{}) {
					t.Fatalf("provisional amounts frozen for closure: %+v", logs.review.KnownUsage)
				}
			default:
				if logs.billing == nil || logs.billing.SettleCost.String() != "8" || logs.log.RequestedMode == nil || *logs.log.RequestedMode != "default" || logs.billing.BillingMode == nil || *logs.billing.BillingMode != "standard" {
					t.Fatalf("billing=%+v log=%+v", logs.billing, logs.log)
				}
				if tc.provider == "openai_responses" {
					if len(repo.capabilities) != 0 {
						if logs.billing.CacheWriteShortTokens == nil || *logs.billing.CacheWriteShortTokens != 2 || logs.billing.CacheWriteLongTokens == nil || *logs.billing.CacheWriteLongTokens != 3 {
							t.Fatalf("lost verified duration breakdown: %+v", logs.billing)
						}
					} else if logs.billing.CacheWriteShortTokens != nil || logs.billing.CacheWriteLongTokens != nil || logs.billing.CacheWriteUnclassifiedTokens == nil || *logs.billing.CacheWriteUnclassifiedTokens != 5 {
						t.Fatalf("unverified duration affected bill: %+v", logs.billing)
					}
				}
			}
		})
	}
}
