package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"Xin-api/internal/testutil"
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

func (r *priceTestLogs) CreateWithBilling(_ context.Context, log *model.RequestLog, bill *model.BillingRecord, _ *model.RequestPayload) error {
	r.log, r.billing = log, bill
	return nil
}

func offlinePriceTestCache(t *testing.T) *redis.Client {
	t.Helper()
	cache := redis.NewClient(&redis.Options{MaxRetries: -1, DialerRetries: 1, Dialer: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("cache offline")
	}})
	t.Cleanup(func() { _ = cache.Close() })
	return cache
}

type priceTestRates struct {
	postgresql.ExchangeRateRepo
	rate *model.ExchangeRate
	err  error
}

func (r *priceTestRates) Get(context.Context, string, string) (*model.ExchangeRate, error) {
	return r.rate, r.err
}

func TestChatPricingBeforeForward(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name         string
		pricingError error
		rates        *priceTestRates
		retry        bool
		wantStatus   int
		wantCalls    int32
		wantChannels []int64
		wantCost     string
	}{
		{name: "unavailable price stops before upstream", pricingError: errors.New("pricing unavailable"), wantStatus: 503, wantChannels: []int64{1}},
		{name: "exchange lookup timeout stops before upstream", rates: &priceTestRates{err: context.DeadlineExceeded}, wantStatus: 503, wantChannels: []int64{1}},
		{name: "missing exchange rate stops before upstream", rates: &priceTestRates{}, wantStatus: 503, wantChannels: []int64{1}},
		{name: "USD snapshots exchange rate at forwarding", rates: &priceTestRates{rate: &model.ExchangeRate{Rate: model.MoneyFromFloat(7.25)}}, wantStatus: 200, wantCalls: 1, wantChannels: []int64{1}, wantCost: "14.5"},
		{name: "unbound model retains zero price", wantStatus: 200, wantCalls: 1, wantChannels: []int64{1}, wantCost: "0"},
		{name: "retry from USD to CNY takes successful channel price", retry: true, rates: &priceTestRates{rate: &model.ExchangeRate{Rate: model.MoneyFromFloat(7.25)}}, wantStatus: 200, wantCalls: 2, wantChannels: []int64{1, 2}, wantCost: "4"},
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
			if tc.rates != nil {
				logs.priceByChannel = map[int64]*model.PriceSnapshot{1: {Currency: model.CurrencyUSD, OutputPrice: model.MoneyFromFloat(2), Ratio: 1}}
			}
			if tc.retry {
				logs.priceByChannel = map[int64]*model.PriceSnapshot{
					1: {Currency: model.CurrencyUSD, OutputPrice: model.MoneyFromFloat(9), Ratio: 1},
					2: {Currency: model.CurrencyCNY, OutputPrice: model.MoneyFromFloat(4), Ratio: 1},
				}
			}
			cache := offlinePriceTestCache(t)
			adapters := adapter.NewRegistry()
			adapters.Register(adapter.NewOpenAIAdapter)
			h := NewChatHandler(priceTestChannels{channels: []model.Channel{primary, backup}}, cache, time.Minute,
				routing.NewWeightedRouter(nil, nil), priceTestBreaker{}, service.NewStreamProxy(time.Second, 0, 0),
				adapters, inbound.NewRegistry(), logs, priceTestUser{}, tc.rates, "", false, false)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
			c.Set(middleware.CtxUserIDKey, int64(10))
			c.Set(middleware.CtxAPIKeyIDKey, int64(20))
			h.HandleDataPlane(c)

			if w.Code != tc.wantStatus || calls.Load() != tc.wantCalls || !slices.Equal(logs.lookups, tc.wantChannels) {
				t.Fatalf("status=%d upstream calls=%d priced channels=%v, body=%s", w.Code, calls.Load(), logs.lookups, w.Body.String())
			}
			if tc.wantStatus == http.StatusServiceUnavailable {
				if logs.billing != nil || logs.log == nil || logs.log.ErrorType == nil || *logs.log.ErrorType != "price_unavailable" {
					t.Fatalf("unexpected billing=%+v or log=%+v", logs.billing, logs.log)
				}
				return
			}
			if logs.billing == nil || logs.billing.Status != model.BillingStatusSettled || logs.billing.SettleCost.String() != tc.wantCost {
				t.Fatalf("billing=%+v, want settled cost %s", logs.billing, tc.wantCost)
			}
			if tc.retry && logs.billing.ExchangeRate != nil {
				t.Fatalf("CNY retry retained the previous channel's USD rate: %+v", logs.billing)
			}
			if !tc.retry && tc.rates != nil && (logs.billing.ExchangeRate == nil || logs.billing.ExchangeRate.String() != "7.25") {
				t.Fatalf("missing USD settlement rate snapshot: %+v", logs.billing)
			}
		})
	}
}

func TestPostgresChatChargesRoutedModel(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{},
		&model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.PendingSettlement{}); err != nil {
		t.Fatal(err)
	}
	create := func(row any) {
		t.Helper()
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	user := model.User{Username: "pricing-user", Password: "unused", Balance: model.MoneyFromFloat(50)}
	create(&user)
	forwarded := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		forwarded <- req.Model
		_, _ = io.WriteString(w, `{"usage":{"completion_tokens":1000000}}`)
	}))
	defer upstream.Close()
	primary := model.Channel{Name: "primary", Provider: "openai", BaseURL: upstream.URL, Protocol: model.StringArray{"chat"}, Priority: 1}
	backup := model.Channel{Name: "backup", Provider: "openai", BaseURL: upstream.URL, Protocol: model.StringArray{"chat"}}
	create(&primary)
	create(&backup)
	standard := model.ModelPrice{Name: "standard", OutputPrice: model.MoneyFromFloat(1), Currency: model.CurrencyCNY}
	expensive := model.ModelPrice{Name: "expensive", OutputPrice: model.MoneyFromFloat(5), Currency: model.CurrencyCNY}
	create(&standard)
	create(&expensive)
	channelRepo := postgresql.NewChannelRepo(db)
	register := func(channelID int64, name, upstream string, ratio float64, priceID *int64) {
		t.Helper()
		m := model.Model{ChannelID: channelID, Name: name, UpstreamModel: upstream, Ratio: ratio}
		if err := channelRepo.CreateModelWithBinding(context.Background(), &m, priceID); err != nil {
			t.Fatal(err)
		}
	}
	register(primary.ID, "ModelA", "up-ModelA", 1, &standard.ID)
	register(primary.ID, "modela", "up-modela", 2, &expensive.ID)
	register(backup.ID, "ModelA", "backup-A", 4, &expensive.ID)
	register(primary.ID, "Shared", "up-shared", 3, nil)
	register(backup.ID, "Shared", "backup-shared", 4, &standard.ID)
	register(backup.ID, "SHARED", "backup-uppercase", 5, &expensive.ID)
	register(primary.ID, "Unbound", "up-free", 2, nil)
	register(primary.ID, "Alias", "Unbound", 5, &expensive.ID)

	adapters := adapter.NewRegistry()
	adapters.Register(adapter.NewOpenAIAdapter)
	h := NewChatHandler(channelRepo, offlinePriceTestCache(t), time.Minute, routing.NewWeightedRouter(nil, nil),
		priceTestBreaker{}, service.NewStreamProxy(time.Second, 0, 0), adapters, inbound.NewRegistry(),
		postgresql.NewLogRepo(db, nil), postgresql.NewUserRepo(db), nil, "", false, false)
	for _, tc := range []struct {
		name, upstream, price, cost, balance string
		ratio                                float64
	}{
		{"ModelA", "up-ModelA", "1", "1", "49", 1},
		{"modela", "up-modela", "5", "10", "39", 2},
		{"Shared", "up-shared", "1", "3", "36", 3},
		{"Unbound", "up-free", "0", "0", "36", 1},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, tc.name)))
		c.Set(middleware.CtxUserIDKey, int64(user.ID))
		c.Set(middleware.CtxAPIKeyIDKey, int64(20))
		h.HandleDataPlane(c)
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", tc.name, w.Code, w.Body.String())
		}
		select {
		case got := <-forwarded:
			if got != tc.upstream {
				t.Fatalf("%s routed to %s, want %s", tc.name, got, tc.upstream)
			}
		default:
			t.Fatalf("%s was not forwarded", tc.name)
		}
		var bill model.BillingRecord
		if err := db.Where("model = ?", tc.name).Take(&bill).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.First(&user, user.ID).Error; err != nil {
			t.Fatal(err)
		}
		if bill.ChannelID == nil || *bill.ChannelID != primary.ID {
			t.Fatalf("%s: charge is missing the routed channel %d", tc.name, primary.ID)
		}
		if bill.OutputPrice.String() != tc.price || bill.Ratio != tc.ratio ||
			bill.SettleCost.String() != tc.cost || user.Balance.String() != tc.balance {
			t.Fatalf("%s: output price=%s ratio=%v cost=%s balance=%s", tc.name,
				bill.OutputPrice, bill.Ratio, bill.SettleCost, user.Balance)
		}
	}
}

func TestResolveChargeLegacyCurrency(t *testing.T) {
	const channelID = 1
	h := &ChatHandler{
		logRepo:          &priceTestLogs{priceByChannel: map[int64]*model.PriceSnapshot{channelID: {OutputPrice: model.MoneyFromFloat(2), Ratio: 1}}},
		exchangeRateRepo: &priceTestRates{rate: &model.ExchangeRate{Rate: model.MoneyFromFloat(7.25)}},
	}
	for _, userCurrency := range []string{"", model.CurrencyUSD, model.CurrencyCNY} {
		price, rate, err := h.resolveCharge(context.Background(), channelID, "legacy", userCurrency)
		if err != nil || price == nil {
			t.Fatalf("user currency %q: price=%v err=%v", userCurrency, price, err)
		}
		if userCurrency == model.CurrencyCNY {
			if rate != nil {
				t.Fatalf("unexpected CNY rate %v", rate)
			}
		} else if rate == nil || rate.String() != "7.25" {
			t.Fatalf("user currency %q: missing USD rate %v", userCurrency, rate)
		}
	}

	// 已切换至另一渠道且未绑定价格，不能沿用上次的汇率，也不依赖汇率服务。
	h.exchangeRateRepo = nil
	if price, rate, err := h.resolveCharge(context.Background(), 2, "unbound", model.CurrencyUSD); price != nil || rate != nil || err != nil {
		t.Fatalf("unbound retry: price=%v rate=%v err=%v", price, rate, err)
	}
}
