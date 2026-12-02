package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"Xin-api/internal/adapter"
	"Xin-api/internal/inbound"
	"Xin-api/internal/middleware"
	"Xin-api/internal/model"
	"Xin-api/internal/routing"
	"Xin-api/internal/service"
	"Xin-api/internal/store/postgresql"
)

// 列举候选时主渠道仍是 Gemini，取转发快照时管理员已经切换了供应商。
type changedGeminiProvider struct{ *priceTestChannels }

func (r changedGeminiProvider) ListActiveByModel(ctx context.Context, name string) ([]model.Channel, error) {
	rows, err := r.priceTestChannels.ListActiveByModel(ctx, name)
	rows = slices.Clone(rows)
	rows[0].Provider = "gemini"
	return rows, err
}

func TestGeminiThinkingConfigControlsUpstreamUsage(t *testing.T) {
	wrongProvider := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("thinkingConfig forwarded to an incompatible channel")
	}))
	defer wrongProvider.Close()
	for _, tc := range []struct {
		action           string
		budget           int
		onlyIncompatible bool
		providerChanged  bool
	}{
		{action: "generateContent"}, {action: "streamGenerateContent"},
		{action: "generateContent", budget: 64}, {action: "streamGenerateContent", budget: 64},
		{action: "generateContent", onlyIncompatible: true},
		{action: "generateContent", providerChanged: true},
	} {
		t.Run(fmt.Sprintf("%s/%d/incompatible=%t/changed=%t", tc.action, tc.budget, tc.onlyIncompatible, tc.providerChanged), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Config struct {
						Thinking struct {
							Budget  *int  `json:"thinkingBudget"`
							Include *bool `json:"includeThoughts"`
						} `json:"thinkingConfig"`
					} `json:"generationConfig"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				budget := body.Config.Thinking.Budget
				if budget == nil || *budget != tc.budget || body.Config.Thinking.Include == nil || *body.Config.Thinking.Include {
					t.Errorf("lost thinking configuration: %+v", body)
					return
				}
				thoughts := min(*budget, 12)
				result := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"thoughtsTokenCount":%d,"totalTokenCount":%d}}`, thoughts, 5+thoughts)
				if tc.action == "streamGenerateContent" {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: %s\n\n", result)
				} else {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, result)
				}
			}))
			defer upstream.Close()
			channels := []model.Channel{{ID: 1, Provider: "openai", Priority: 5, Weight: 1, BaseURL: wrongProvider.URL}}
			if !tc.onlyIncompatible {
				channels = append(channels, model.Channel{ID: 2, Provider: "gemini", Weight: 1, BaseURL: upstream.URL})
			}
			adapters := adapter.NewRegistry()
			adapters.Register(adapter.NewOpenAIAdapter)
			adapters.Register(adapter.NewGeminiAdapter)
			logs := &priceTestLogs{}
			price := &model.PriceSnapshot{OutputPrice: model.MoneyFromFloat(1_000_000), Currency: model.CurrencyCNY, Ratio: 1}
			current := &priceTestChannels{channels: channels, priceByChannel: map[int64]*model.PriceSnapshot{2: price}}
			var repo postgresql.ChannelRepo = current
			if tc.providerChanged {
				repo = changedGeminiProvider{current}
			}
			h := NewChatHandler(repo, offlinePriceTestCache(t), "test-ledger", time.Minute,
				routing.NewWeightedRouter(nil, nil), priceTestBreaker{}, service.NewStreamProxy(time.Second, 0, time.Second), adapters, inbound.NewRegistry(), logs, priceTestUser{}, nil, "", false, false)
			w := streamTestWriter{httptest.NewRecorder()}
			c, _ := gin.CreateTestContext(w)
			c.Params = gin.Params{{Key: "model", Value: "m:" + tc.action}}
			request := fmt.Sprintf(`{"contents":[{"parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":%d,"includeThoughts":false}}}`, tc.budget)
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(request))
			c.Set(middleware.CtxUserIDKey, int64(10))
			c.Set(middleware.CtxAPIKeyIDKey, int64(20))
			h.HandleGemini(c)
			if tc.onlyIncompatible {
				if w.Code != http.StatusServiceUnavailable || logs.billing != nil {
					t.Fatalf("status %d, billed %+v", w.Code, logs.billing)
				}
				return
			}
			want := 3 + min(tc.budget, 12)
			if w.Code != http.StatusOK || logs.billing == nil || logs.billing.OutputTokens != int64(want) || logs.billing.SettleCost.String() != fmt.Sprint(want) {
				t.Fatalf("status %d, billed %+v, want %d", w.Code, logs.billing, want)
			}
		})
	}
}
