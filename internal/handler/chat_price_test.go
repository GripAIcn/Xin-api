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
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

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
	channels       []model.Channel
	priceByChannel map[int64]*model.PriceSnapshot
	err            error
	lookups        []int64
}

func (r priceTestChannels) ListActiveByModel(context.Context, string) ([]model.Channel, error) {
	return r.channels, nil
}

func (r *priceTestChannels) ListRoutableChannelIDs(_ context.Context, _ string) ([]int64, error) {
	ids := make([]int64, 0, len(r.channels))
	for _, channel := range r.channels {
		ids = append(ids, channel.ID)
	}
	return ids, nil
}

func (r *priceTestChannels) ResolveModelRoute(_ context.Context, channelID int64, _, _ string) (*model.ModelRoute, error) {
	r.lookups = append(r.lookups, channelID)
	if r.err != nil {
		return nil, r.err
	}
	for _, ch := range r.channels {
		if ch.ID == channelID {
			return &model.ModelRoute{Channel: ch, Price: r.priceByChannel[channelID]}, nil
		}
	}
	return nil, errors.New("unknown channel")
}

type priceTestUser struct{ postgresql.UserRepo }

func (priceTestUser) GetByID(context.Context, uint) (*model.User, error) {
	return &model.User{Status: model.UserStatusActive, Balance: model.MoneyFromFloat(50), Currency: model.CurrencyCNY}, nil
}

type priceTestBreaker struct{ service.ChannelBreaker }

func (priceTestBreaker) Record(context.Context, int64, error) {}

type priceTestLogs struct {
	postgresql.LogRepo
	log     *model.RequestLog
	billing *model.BillingRecord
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
		name           string
		pricingError   error
		rates          *priceTestRates
		freeUSD        bool
		retry          bool
		preflightRetry bool
		stalledError   bool
		wantStatus     int
		wantCalls      int32
		wantChannels   []int64
		wantCost       string
	}{
		{name: "unavailable price stops before upstream", pricingError: errors.New("pricing unavailable"), wantStatus: 503, wantChannels: []int64{1}},
		{name: "exchange lookup timeout stops before upstream", rates: &priceTestRates{err: context.DeadlineExceeded}, wantStatus: 503, wantChannels: []int64{1}},
		{name: "missing exchange rate stops before upstream", rates: &priceTestRates{}, wantStatus: 503, wantChannels: []int64{1}},
		{name: "USD snapshots exchange rate at forwarding", rates: &priceTestRates{rate: &model.ExchangeRate{Rate: model.MoneyFromFloat(7.25)}}, wantStatus: 200, wantCalls: 1, wantChannels: []int64{1}, wantCost: "14.5"},
		{name: "missing USD rate falls back to priced CNY channel", retry: true, preflightRetry: true, rates: &priceTestRates{}, wantStatus: 200, wantCalls: 1, wantChannels: []int64{1, 2}, wantCost: "4"},
		{name: "unbound model retains zero price", wantStatus: 200, wantCalls: 1, wantChannels: []int64{1}, wantCost: "0"},
		{name: "explicit zero USD price needs no exchange rate", freeUSD: true, wantStatus: 200, wantCalls: 1, wantChannels: []int64{1}, wantCost: "0"},
		{name: "retry from USD to CNY takes successful channel price", retry: true, rates: &priceTestRates{rate: &model.ExchangeRate{Rate: model.MoneyFromFloat(7.25)}}, wantStatus: 200, wantCalls: 2, wantChannels: []int64{1, 2}, wantCost: "4"},
		{name: "stalled 503 body still retries and charges the successful channel", retry: true, stalledError: true, rates: &priceTestRates{rate: &model.ExchangeRate{Rate: model.MoneyFromFloat(7)}}, wantStatus: 200, wantCalls: 2, wantChannels: []int64{1, 2}, wantCost: "4"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 && tc.retry && !tc.preflightRetry {
					w.WriteHeader(http.StatusServiceUnavailable)
					if tc.stalledError {
						w.(http.Flusher).Flush()
						<-r.Context().Done()
					}
					return
				}
				_, _ = io.WriteString(w, `{"model":"m","usage":{"completion_tokens":1000000}}`)
			}))
			defer upstream.Close()
			primary := model.Channel{ID: 1, Provider: "openai", BaseURL: upstream.URL, Weight: 1, Priority: 1, MaxRetries: 1}
			backup := primary
			backup.ID, backup.Priority = 2, 0
			logs := &priceTestLogs{}
			channels := &priceTestChannels{channels: []model.Channel{primary, backup}, err: tc.pricingError}
			if !tc.retry {
				channels.channels[0].MaxRetries = 0
			}
			if tc.rates != nil {
				channels.priceByChannel = map[int64]*model.PriceSnapshot{1: {Currency: model.CurrencyUSD, OutputPrice: model.MoneyFromFloat(2), Ratio: 1}}
			}
			if tc.freeUSD {
				channels.priceByChannel = map[int64]*model.PriceSnapshot{1: {Currency: model.CurrencyUSD, Ratio: 1}}
			}
			if tc.retry {
				channels.priceByChannel = map[int64]*model.PriceSnapshot{
					1: {Currency: model.CurrencyUSD, OutputPrice: model.MoneyFromFloat(9), Ratio: 1},
					2: {Currency: model.CurrencyCNY, OutputPrice: model.MoneyFromFloat(4), Ratio: 1},
				}
			}
			cache := offlinePriceTestCache(t)
			adapters := adapter.NewRegistry()
			adapters.Register(adapter.NewOpenAIAdapter)
			h := NewChatHandler(channels, cache, "test-ledger", time.Minute,
				routing.NewWeightedRouter(nil), priceTestBreaker{}, service.NewStreamProxy(time.Second, 0, 0),
				adapters, inbound.NewRegistry(), logs, priceTestUser{}, tc.rates, "", false, false)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
			ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
			defer cancel()
			c.Request = c.Request.WithContext(ctx)
			c.Set(middleware.CtxUserIDKey, int64(10))
			c.Set(middleware.CtxAPIKeyIDKey, int64(20))
			h.HandleDataPlane(c)

			if w.Code != tc.wantStatus || calls.Load() != tc.wantCalls || !slices.Equal(channels.lookups, tc.wantChannels) {
				t.Fatalf("status=%d upstream calls=%d priced channels=%v, body=%s", w.Code, calls.Load(), channels.lookups, w.Body.String())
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
			if tc.freeUSD && (logs.billing.Currency != model.CurrencyUSD || logs.billing.ExchangeRate != nil) {
				t.Fatalf("incorrect snapshot for zero USD price: %+v", logs.billing)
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

// 暂停在已选上游模型、即将构造请求处，复现此刻管理员事务切换映射和定价的情况。
type pausedPriceAdapter struct {
	adapter.ProviderAdapter
	entered chan<- struct{}
	resume  <-chan struct{}
}

func (a *pausedPriceAdapter) BuildUpstreamRequest(body []byte, name, key string) (*adapter.UpstreamRequest, error) {
	a.entered <- struct{}{}
	<-a.resume
	return a.ProviderAdapter.BuildUpstreamRequest(body, name, key)
}

type countingRouteRepo struct {
	afterRead func()

	postgresql.ChannelRepo
	candidateReads int
	snapshotReads  int
}

func (r *countingRouteRepo) ListRoutableChannelIDs(ctx context.Context, name string) ([]int64, error) {
	r.candidateReads++
	return r.ChannelRepo.ListRoutableChannelIDs(ctx, name)
}

func (r *countingRouteRepo) ResolveModelRoute(ctx context.Context, id int64, name, currency string) (*model.ModelRoute, error) {
	r.snapshotReads++
	route, err := r.ChannelRepo.ResolveModelRoute(ctx, id, name, currency)
	if err == nil && r.afterRead != nil {
		r.afterRead()
	}
	return route, err
}

func TestPostgresChatChargesRoutedModel(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{},
		&model.ExchangeRate{}, &model.User{}, &model.RequestLog{}, &model.BillingRecord{}, &model.PendingSettlement{}, &model.SettlementLedger{}); err != nil {
		t.Fatal(err)
	}
	if _, err := postgresql.OpenSettlementBackup(db, nil); err != nil {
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
	register := func(channelID int64, name, upstream string, ratio float64, priceID *int64) *model.Model {
		t.Helper()
		m := model.Model{ChannelID: channelID, Name: name, UpstreamModel: upstream, Ratio: ratio}
		if err := channelRepo.CreateModelWithBinding(context.Background(), &m, priceID); err != nil {
			t.Fatal(err)
		}
		return &m
	}
	register(primary.ID, "ModelA", "up-ModelA", 1, &standard.ID)
	register(primary.ID, "modela", "up-modela", 2, &expensive.ID)
	register(backup.ID, "ModelA", "backup-A", 4, &expensive.ID)
	register(primary.ID, "Shared", "up-shared", 3, nil)
	register(backup.ID, "Shared", "backup-shared", 4, &standard.ID)
	register(backup.ID, "SHARED", "backup-uppercase", 5, &expensive.ID)
	register(primary.ID, "Unbound", "up-free", 2, nil)
	register(primary.ID, "Alias", "Unbound", 5, &expensive.ID)

	makeHandler := func(factory adapter.AdapterFactory) *ChatHandler {
		adapters := adapter.NewRegistry()
		adapters.Register(factory)
		return NewChatHandler(channelRepo, offlinePriceTestCache(t), "test-ledger", time.Minute, routing.NewWeightedRouter(nil),
			priceTestBreaker{}, service.NewStreamProxy(time.Second, 0, 0), adapters, inbound.NewRegistry(), postgresql.NewLogRepo(db, nil), postgresql.NewUserRepo(db), nil, "", false, false)
	}
	call := func(h *ChatHandler, name string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q}`, name)))
		c.Set(middleware.CtxUserIDKey, int64(user.ID))
		c.Set(middleware.CtxAPIKeyIDKey, int64(20))
		h.HandleDataPlane(c)
		return w
	}
	assertForwarded := func(t *testing.T, want string) {
		t.Helper()
		select {
		case got := <-forwarded:
			if got != want {
				t.Fatalf("forwarded to %s, want %s", got, want)
			}
		default:
			t.Fatalf("expected upstream call to %s", want)
		}
	}
	h := makeHandler(adapter.NewOpenAIAdapter)
	for _, tc := range []struct {
		name, upstream, price, cost, balance string
		ratio                                float64
	}{
		{"ModelA", "up-ModelA", "1", "1", "49", 1},
		{"modela", "up-modela", "5", "10", "39", 2},
		{"Shared", "up-shared", "1", "3", "36", 3},
		{"Unbound", "up-free", "0", "0", "36", 1},
	} {
		w := call(h, tc.name)
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", tc.name, w.Code, w.Body.String())
		}
		assertForwarded(t, tc.upstream)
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

	t.Run("model switch during request construction", func(t *testing.T) {
		m := register(primary.ID, "switch", "switch-old", 1, &standard.ID)
		entered := make(chan struct{}, 1)
		resume := make(chan struct{})
		paused := makeHandler(func() adapter.ProviderAdapter {
			return &pausedPriceAdapter{ProviderAdapter: adapter.NewOpenAIAdapter(), entered: entered, resume: resume}
		})
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() { result <- call(paused, m.Name) }()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(resume)
			t.Fatal("request never reached the upstream request builder")
		}
		m.UpstreamModel, m.Ratio = "switch-new", 2
		err := channelRepo.UpdateModelWithBinding(context.Background(), m, &expensive.ID)
		close(resume)
		if err != nil {
			t.Fatal(err)
		}
		check := func(w *httptest.ResponseRecorder, wantUpstream, wantCost string) {
			t.Helper()
			if w.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			assertForwarded(t, wantUpstream)
			var bill model.BillingRecord
			if err := db.Where("model = ?", m.Name).Order("id DESC").Take(&bill).Error; err != nil {
				t.Fatal(err)
			}
			if bill.SettleCost.String() != wantCost {
				t.Fatalf("forwarded to %s but charged %s, want %s", wantUpstream, bill.SettleCost, wantCost)
			}
		}
		check(<-result, "switch-old", "1")
		check(call(h, m.Name), "switch-new", "10")
	})

	t.Run("disabled direct binding cannot silently charge another plan or become free", func(t *testing.T) {
		off := model.ModelPrice{Name: "off", OutputPrice: model.MoneyFromFloat(10), Currency: model.CurrencyCNY}
		create(&off)
		register(primary.ID, "disabled-price", "disabled-direct", 1, &off.ID)

		if err := postgresql.NewModelPriceRepo(db).UpdateStatus(context.Background(), off.ID, model.ModelPriceStatusDisabled); err != nil {
			t.Fatal(err)
		}
		if w := call(h, "disabled-price"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("disabled plan returned %d: %s", w.Code, w.Body.String())
		}
		if len(forwarded) > 0 {
			t.Fatal("disabled channel was forwarded")
		}
		var count int64
		if err := db.Model(&model.BillingRecord{}).Where("model = ?", "disabled-price").Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("unexpected charge: count=%d err=%v", count, err)
		}
		register(backup.ID, "disabled-price", "backup-priced", 1, &standard.ID)
		if w := call(h, "disabled-price"); w.Code != http.StatusOK {
			t.Fatalf("backup channel returned %d: %s", w.Code, w.Body.String())
		}
		assertForwarded(t, "backup-priced")
		var bill model.BillingRecord
		if err := db.Where("model = ?", "disabled-price").Take(&bill).Error; err != nil {
			t.Fatal(err)
		}
		if bill.ChannelID == nil || *bill.ChannelID != backup.ID || bill.SettleCost.String() != "1" {
			t.Fatalf("wrong backup channel charge: %+v", bill)
		}
	})

	t.Run("disabled prices are filtered together before routing", func(t *testing.T) {
		plan := model.ModelPrice{Name: "batch", Currency: model.CurrencyCNY, OutputPrice: model.MoneyFromFloat(1)}
		create(&plan)
		const name = "batch-routes"
		for i := 0; i < 4; i++ {
			channel := model.Channel{Name: fmt.Sprintf("batch-%d", i), Provider: "openai", BaseURL: upstream.URL, Protocol: model.StringArray{"chat"}}
			create(&channel)
			register(channel.ID, name, name, 1, &plan.ID)
		}
		if err := postgresql.NewModelPriceRepo(db).UpdateStatus(context.Background(), plan.ID, model.ModelPriceStatusDisabled); err != nil {
			t.Fatal(err)
		}
		handler := makeHandler(adapter.NewOpenAIAdapter)
		repo := &countingRouteRepo{ChannelRepo: channelRepo}
		handler.channelRepo = repo
		if w := call(handler, name); w.Code != http.StatusServiceUnavailable || repo.candidateReads != 1 || repo.snapshotReads != 0 || len(forwarded) != 0 {
			t.Fatalf("status=%d candidate reads=%d snapshot reads=%d calls=%d", w.Code, repo.candidateReads, repo.snapshotReads, len(forwarded))
		}
		register(backup.ID, name, "backup-batch", 1, &standard.ID)
		if w := call(handler, name); w.Code != http.StatusOK || repo.candidateReads != 2 || repo.snapshotReads != 1 {
			t.Fatalf("status=%d candidate reads=%d snapshot reads=%d", w.Code, repo.candidateReads, repo.snapshotReads)
		}
		assertForwarded(t, "backup-batch")
	})

	t.Run("stale Redis mapping and channel data cannot override the route snapshot", func(t *testing.T) {
		addr := os.Getenv("XIN_TEST_REDIS_ADDR")
		if addr == "" {
			t.Skip("XIN_TEST_REDIS_ADDR is not set")
		}
		ctx := context.Background()
		cache := redis.NewClient(&redis.Options{Addr: addr})
		defer cache.Close()
		name := fmt.Sprintf("cached-route-%d", time.Now().UnixNano())
		register(primary.ID, name, "current-upstream", 2, &expensive.ID)
		stale := primary
		stale.Provider = "retired-provider"
		data, err := json.Marshal([]model.Channel{stale})
		if err != nil {
			t.Fatal(err)
		}
		channelsKey, mappingKey := activeChannelKey("test-ledger", name), fmt.Sprintf("xin:modelmap:%d:%s", primary.ID, name)
		defer cache.Del(ctx, channelsKey, mappingKey)
		if err := cache.Set(ctx, channelsKey, data, time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
		if err := cache.Set(ctx, mappingKey, "retired-upstream", time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
		cached := makeHandler(adapter.NewOpenAIAdapter)
		cached.redis = cache
		if w := call(cached, name); w.Code != http.StatusOK {
			t.Fatalf("stale cache prevented forwarding: %d %s", w.Code, w.Body.String())
		}
		assertForwarded(t, "current-upstream")
		var bill model.BillingRecord
		if err := db.Where("model = ?", name).Take(&bill).Error; err != nil {
			t.Fatal(err)
		}
		if bill.SettleCost.String() != "10" {
			t.Fatalf("charged %s after cache hit", bill.SettleCost)
		}
	})

	t.Run("zero price in a posted bill stays zero after new binding", func(t *testing.T) {
		free, err := channelRepo.GetModelByName(context.Background(), primary.ID, "Unbound")
		if err != nil {
			t.Fatal(err)
		}
		if err := channelRepo.UpdateModelWithBinding(context.Background(), free, &standard.ID); err != nil {
			t.Fatal(err)
		}
		var entry model.RequestLog
		if err := db.Where("model = ?", free.Name).Take(&entry).Error; err != nil {
			t.Fatal(err)
		}
		detail, err := postgresql.NewLogRepo(db, nil).GetByID(context.Background(), entry.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Billing == nil || !detail.Billing.Price.OutputPrice.IsZero() || !detail.Billing.SettleCost.IsZero() {
			t.Fatalf("historical price changed: %+v", detail.Billing)
		}
	})

	t.Run("snapshot missing FX and atomic price and FX changes", func(t *testing.T) {
		const name = "atomic-fx"
		plan := model.ModelPrice{Name: name, Currency: model.CurrencyUSD, OutputPrice: model.MoneyFromFloat(0.01)}
		create(&plan)
		register(primary.ID, name, name, 1, &plan.ID)
		fx := model.ExchangeRate{FromCurrency: model.CurrencyUSD, ToCurrency: model.CurrencyCNY, Rate: model.MoneyFromFloat(7)}
		handler := makeHandler(adapter.NewOpenAIAdapter)
		repo := &countingRouteRepo{ChannelRepo: channelRepo}
		handler.channelRepo = repo
		handler.exchangeRateRepo = postgresql.NewExchangeRateRepo(db)
		repo.afterRead = func() { create(&fx) }
		if w := call(handler, name); w.Code != http.StatusServiceUnavailable || len(forwarded) != 0 {
			t.Fatalf("picked up a rate inserted after the price read: status %d calls %d", w.Code, len(forwarded))
		}
		repo.afterRead = func() {
			err := db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(&plan).Update("output_price", 0.02).Error; err != nil {
					return err
				}
				return tx.Model(&fx).Update("rate", 8).Error
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, want := range []struct{ unit, rate, debit string }{{"0.01", "7", "0.07"}, {"0.02", "8", "0.16"}} {
			if w := call(handler, name); w.Code != http.StatusOK {
				t.Fatalf("failed to forward: status %d body %s", w.Code, w.Body.String())
			}
			assertForwarded(t, name)
			var bill model.BillingRecord
			if err := db.Where("model=?", name).Order("id DESC").Take(&bill).Error; err != nil {
				t.Fatal(err)
			}
			if bill.OutputPrice.String() != want.unit || bill.ExchangeRate == nil || bill.ExchangeRate.String() != want.rate || bill.SettleCost.String() != want.debit {
				t.Fatalf("mixed snapshots for %s: %+v", name, bill)
			}
			repo.afterRead = nil
		}
	})
}

func TestResolveChargeLegacyCurrency(t *testing.T) {
	h := &ChatHandler{exchangeRateRepo: &priceTestRates{rate: &model.ExchangeRate{Rate: model.MoneyFromFloat(7.25)}}}
	price := &model.PriceSnapshot{OutputPrice: model.MoneyFromFloat(2), Ratio: 1}
	for _, userCurrency := range []string{"", model.CurrencyUSD, model.CurrencyCNY} {
		rate, err := h.settlementRate(context.Background(), &model.ModelRoute{Price: price}, userCurrency)
		if err != nil {
			t.Fatal(err)
		}
		if userCurrency == model.CurrencyCNY {
			if rate != nil {
				t.Fatalf("unexpected CNY rate %v", rate)
			}
		} else if rate == nil || rate.String() != "7.25" {
			t.Fatalf("user currency %q: missing USD rate %v", userCurrency, rate)
		}
	}

	// 即使没有可用的汇率服务，未绑定及四项单价全零的 USD 方案也应正常转发。
	h.exchangeRateRepo = nil
	for _, free := range []*model.PriceSnapshot{nil, {Ratio: 1, Currency: model.CurrencyUSD}} {
		if rate, err := h.settlementRate(context.Background(), &model.ModelRoute{Price: free}, model.CurrencyUSD); rate != nil || err != nil {
			t.Fatalf("free model: rate=%v err=%v", rate, err)
		}
	}
}
