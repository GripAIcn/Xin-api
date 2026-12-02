package handler

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"Xin-api/internal/adapter"
	"Xin-api/internal/inbound"
	"Xin-api/internal/middleware"
	"Xin-api/internal/model"
	"Xin-api/internal/routing"
	"Xin-api/internal/service"
	"Xin-api/internal/store/postgresql"
)

type priceTestChannels struct {
	postgresql.ChannelRepo
	channels []model.Channel
}

func (r priceTestChannels) ListActiveByModel(context.Context, string) ([]model.Channel, error) {
	return r.channels, nil
}

func (r priceTestChannels) GetUpstreamModel(context.Context, int64, string) (string, error) {
	return "", nil
}

type priceTestUser struct{ postgresql.UserRepo }

func (priceTestUser) GetByID(context.Context, uint) (*model.User, error) {
	return &model.User{Status: model.UserStatusActive, Balance: model.MoneyFromFloat(50), Currency: model.CurrencyCNY}, nil
}

type priceTestBreaker struct{ service.ChannelBreaker }

func (priceTestBreaker) Record(context.Context, int64, error) {}

type priceTestLogs struct {
	postgresql.LogRepo
	priceByChannel map[int64]*model.PriceSnapshot
	err            error
	lookups        []int64
	log            *model.RequestLog
	billing        *model.BillingRecord
}

func (r *priceTestLogs) ResolvePrice(_ context.Context, channel int64, _ string) (*model.PriceSnapshot, error) {
	r.lookups = append(r.lookups, channel)
	return r.priceByChannel[channel], r.err
}

func (r *priceTestLogs) Create(_ context.Context, log *model.RequestLog) error {
	r.log = log
	return nil
}

func (r *priceTestLogs) CreateWithBilling(_ context.Context, log *model.RequestLog, bill *model.BillingRecord) error {
	r.log, r.billing = log, bill
	return nil
}

func TestChatPricingBeforeForward(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name         string
		pricingError error
		retry        bool
		wantStatus   int
		wantCalls    int32
		wantChannels []int64
		wantCost     string
	}{
		{name: "unavailable price stops before upstream", pricingError: errors.New("pricing unavailable"), wantStatus: 503, wantChannels: []int64{1}},
		{name: "unbound model retains zero price", wantStatus: 200, wantCalls: 1, wantChannels: []int64{1}, wantCost: "0"},
		{name: "retry takes successful channel price", retry: true, wantStatus: 200, wantCalls: 2, wantChannels: []int64{1, 2}, wantCost: "4"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 && tc.retry {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = io.WriteString(w, `{"model":"m","usage":{"completion_tokens":1000000}}`)
			}))
			defer upstream.Close()
			primary := model.Channel{ID: 1, Provider: "openai", BaseURL: upstream.URL, Weight: 1, Priority: 1, MaxRetries: 1}
			backup := primary
			backup.ID, backup.Priority = 2, 0
			logs := &priceTestLogs{err: tc.pricingError}
			if tc.retry {
				logs.priceByChannel = map[int64]*model.PriceSnapshot{
					1: {Currency: model.CurrencyCNY, OutputPrice: model.MoneyFromFloat(9), Ratio: 1},
					2: {Currency: model.CurrencyCNY, OutputPrice: model.MoneyFromFloat(4), Ratio: 1},
				}
			}
			cache := redis.NewClient(&redis.Options{MaxRetries: -1, DialerRetries: 1, Dialer: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("cache offline")
			}})
			defer cache.Close()
			adapters := adapter.NewRegistry()
			adapters.Register(adapter.NewOpenAIAdapter)
			h := NewChatHandler(priceTestChannels{channels: []model.Channel{primary, backup}}, cache, time.Minute,
				routing.NewWeightedRouter(nil, nil), priceTestBreaker{}, service.NewStreamProxy(time.Second, 0, 0),
				adapters, inbound.NewRegistry(), logs, priceTestUser{}, nil, "", false, false)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
			c.Set(middleware.CtxUserIDKey, int64(10))
			c.Set(middleware.CtxAPIKeyIDKey, int64(20))
			h.HandleDataPlane(c)

			if w.Code != tc.wantStatus || calls.Load() != tc.wantCalls || !slices.Equal(logs.lookups, tc.wantChannels) {
				t.Fatalf("status=%d upstream calls=%d priced channels=%v, body=%s", w.Code, calls.Load(), logs.lookups, w.Body.String())
			}
			if tc.pricingError != nil {
				if logs.billing != nil || logs.log == nil || logs.log.ErrorType == nil || *logs.log.ErrorType != "price_unavailable" {
					t.Fatalf("unexpected billing=%+v or log=%+v", logs.billing, logs.log)
				}
				return
			}
			if logs.billing == nil || logs.billing.Status != model.BillingStatusSettled || logs.billing.SettleCost.String() != tc.wantCost {
				t.Fatalf("billing=%+v, want settled cost %s", logs.billing, tc.wantCost)
			}
		})
	}
}
