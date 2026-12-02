package postgresql

import (
	"errors"
	"slices"
	"testing"

	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

func TestTieredPriceGroupAndInheritedRoute(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := migrateLedgerSchema(db, false); err != nil {
		t.Fatal(err)
	}
	if err := migratePriceBindingGuard(db); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	pRepo := NewModelPriceRepo(db)
	chRepo := NewChannelRepo(db)
	zero, one, two := model.MoneyFromFloat(0), model.MoneyFromFloat(1), model.MoneyFromFloat(2)
	base := model.PriceRule{ServiceMode: "standard", ModeMultiplier: one, InputPrice: &zero, OutputPrice: &zero, CachedInputPrice: &zero, CacheWriteShortPrice: &zero, CacheWriteLongPrice: &zero}
	long := base
	long.TierMinInputTokens = 11
	long.CacheWriteLongPrice = &two
	fast := model.PriceRule{ServiceMode: "anthropic_fast", ModeMultiplier: zero}
	fastLong := fast
	fastLong.TierMinInputTokens = 11
	fastLong.ModeMultiplier = two
	plan := model.ModelPrice{Name: "shared", Currency: "USD", Status: "active", Rules: []model.PriceRule{long, fastLong, base, fast}}
	if err := pRepo.Create(ctx, &plan); err != nil {
		t.Fatal(err)
	}
	var channels [2]model.Channel
	for i, name := range []string{"owner", "borrower"} {
		channels[i] = model.Channel{Name: name, Provider: "anthropic", Protocol: model.StringArray{"chat"}}
		if err := db.Create(&channels[i]).Error; err != nil {
			t.Fatal(err)
		}
		m := model.Model{Name: "Public", UpstreamModel: "actual", ChannelID: channels[i].ID}
		var price *int64
		if i == 0 {
			price = &plan.ID
		} else {
			m.Capabilities = model.StringArray{model.CapabilityCacheWrite30m12h}
		}
		if err := chRepo.CreateModelWithBinding(ctx, &m, price); err != nil {
			t.Fatal(err)
		}
	}
	var detailID int64
	if err := db.Model(&model.ModelPrice{}).Where("tier_min_input_tokens > 0").Limit(1).Pluck("id", &detailID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ModelPriceBinding{ModelID: 999, ModelPriceID: detailID}).Error; err == nil {
		t.Fatal("detail row bound")
	}
	list, err := pRepo.List(ctx)
	if err != nil || len(list) != 1 || list[0].BoundCount != 1 || len(list[0].Rules) != 4 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	affected, err := pRepo.ListBoundModels(ctx, plan.ID, true)
	if err != nil || len(affected) != 2 {
		t.Fatalf("affected: %+v, %v", affected, err)
	}
	catalog, err := chRepo.ListModelCatalog(ctx)
	if err != nil || len(catalog) != 1 || catalog[0].HasFreeRoute {
		t.Fatalf("paid long context hidden: %+v, %v", catalog, err)
	}
	route, err := chRepo.ResolveModelRoute(ctx, channels[1].ID, "Public", "")
	if err != nil || route == nil || len(route.Price.Rules) != 4 {
		t.Fatalf("inherited snapshot: %+v, %v", route, err)
	}
	if !route.ExchangeRateChecked || route.ExchangeRate != nil || !slices.Contains(route.Capabilities, model.CapabilityCacheWrite30m12h) {
		t.Fatalf("borrower did not snapshot missing FX and its own capabilities: %+v", route)
	}
	fx := model.ExchangeRate{FromCurrency: "USD", ToCurrency: "CNY", Rate: model.MoneyFromFloat(7.25)}
	if err := db.Create(&fx).Error; err != nil {
		t.Fatal(err)
	}
	owner, err := chRepo.ResolveModelRoute(ctx, channels[0].ID, "Public", model.CurrencyCNY)
	if err != nil || !owner.ExchangeRateChecked || owner.ExchangeRate == nil || owner.ExchangeRate.String() != "7.25" || slices.Contains(owner.Capabilities, model.CapabilityCacheWrite30m12h) {
		t.Fatalf("owner did not capture its own capabilities and plan currency FX: %+v %v", owner, err)
	}
	p, err := pRepo.GetByID(ctx, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	expected := model.PricePlanState{Name: p.Name, Currency: p.Currency, Status: p.Status, Rules: p.Rules}
	p.Expected = &expected
	p.Name = "renamed"
	if err := pRepo.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := pRepo.UpdateStatus(ctx, p.ID, "disabled", &expected); !errors.Is(err, ErrPriceChanged) {
		t.Fatalf("stale status: %v", err)
	}
	if err := pRepo.Delete(ctx, p.ID, &expected); !errors.Is(err, ErrPriceChanged) {
		t.Fatalf("stale delete: %v", err)
	}
	if err := pRepo.Update(ctx, p); !errors.Is(err, ErrPriceChanged) {
		t.Fatalf("stale edit: %v", err)
	}
	if err := pRepo.Update(ctx, &model.ModelPrice{ID: p.ID, Name: "old form"}); !errors.Is(err, ErrPriceChanged) {
		t.Fatalf("legacy edit overwrote rules: %v", err)
	}
	if err := pRepo.Delete(ctx, p.ID); !errors.Is(err, ErrPriceInUse) {
		t.Fatalf("live binding not protected: %v", err)
	}
	if got, err := chRepo.ResolveModelRoute(ctx, channels[1].ID, "Public", ""); err != nil || len(got.Price.Rules) != 4 {
		t.Fatalf("rename lost rules: %+v, %v", got, err)
	}
}
