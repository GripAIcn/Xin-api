package postgresql

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

func TestPostgresModelPricingAcrossVersions(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}); err != nil {
		t.Fatal(err)
	}
	if err := migratePriceBindingGuard(db); err != nil {
		t.Fatal(err)
	}
	// A concurrently deployed older binary will AutoMigrate the original model.
	if err := db.AutoMigrate(&model.ModelPriceBinding{}); err != nil {
		t.Fatal(err)
	}
	if err := migratePriceBindingGuard(db); err != nil {
		t.Fatal(err)
	}
	ch := model.Channel{Name: "primary", Provider: "openai", Protocol: model.StringArray{"chat"}}
	if err := db.Create(&ch).Error; err != nil {
		t.Fatal(err)
	}
	// 5acd595 inserts the binding directly without taking a pricing row lock.
	legacyBind := func(tx *gorm.DB, m *model.Model, priceID int64) error {
		return tx.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(m).Error; err != nil {
				return err
			}
			return tx.Create(&model.ModelPriceBinding{ModelPriceID: priceID, ModelID: m.ID}).Error
		})
	}
	for _, first := range []string{"legacy bind", "new delete"} {
		t.Run(first+" first", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			plan := model.ModelPrice{Name: first, OutputPrice: model.MoneyFromFloat(5)}
			if err := db.Create(&plan).Error; err != nil {
				t.Fatal(err)
			}
			m := model.Model{ChannelID: ch.ID, Name: first, UpstreamModel: "paid"}
			tx := db.WithContext(ctx).Begin()
			defer tx.Rollback()
			bind := func(conn *gorm.DB) error { return legacyBind(conn.WithContext(ctx), &m, plan.ID) }
			del := func(conn *gorm.DB) error { return NewModelPriceRepo(conn).Delete(ctx, plan.ID) }
			op1, op2 := bind, del
			if first == "new delete" {
				op1, op2 = del, bind
			}
			if err := op1(tx); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- op2(db) }()
			waitPriceOperationBlocked(t, ctx, db, tx, done)
			if err := tx.Commit().Error; err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil || (first == "legacy bind" && !errors.Is(err, ErrPriceInUse)) {
				t.Fatalf("second operation: %v", err)
			}
			route, err := NewChannelRepo(db).ResolveModelRoute(ctx, ch.ID, m.Name, "")
			if first == "new delete" {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("failed legacy bind left route: %+v %v", route, err)
				}
				return
			}
			// Legacy deleter first soft-deletes all bindings then hard-deletes
			// the price. A rejected deletion has to roll its unbind back too.
			err = db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Where("model_price_id = ?", plan.ID).Delete(&model.ModelPriceBinding{}).Error; err != nil {
					return err
				}
				return tx.Delete(&plan).Error
			})
			if err == nil {
				t.Fatal("legacy delete implicitly unbound a live model")
			}
			route, err = NewChannelRepo(db).ResolveModelRoute(ctx, ch.ID, m.Name, "")
			if err != nil || route.Price == nil || route.Price.OutputPrice.String() != "5" {
				t.Fatalf("legacy writes left unpriced route: %+v %v", route, err)
			}
			// Explicit unbinding and deletion in distinct normal API transactions still work.
			zero := int64(0)
			if err := NewChannelRepo(db).UpdateModelWithBinding(ctx, &m, &zero); err != nil {
				t.Fatal(err)
			}
			if err := NewModelPriceRepo(db).Delete(ctx, plan.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPostgresStaleModelEditorPreservesPricing(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	ctx := context.Background()
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}); err != nil {
		t.Fatal(err)
	}
	ch := model.Channel{Name: "c", Provider: "openai", Protocol: model.StringArray{"chat"}}
	price := model.ModelPrice{Name: "paid", OutputPrice: model.MoneyFromFloat(5)}
	for _, rec := range []any{&ch, &price} {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
	}
	repo := NewChannelRepo(db)
	m := model.Model{ChannelID: ch.ID, Name: "model", UpstreamModel: "paid", Ratio: 1}
	if err := repo.CreateModelWithBinding(ctx, &m, nil); err != nil {
		t.Fatal(err)
	}
	stale := m
	old := model.ModelPricing{Ratio: 1}
	ratio := 2.0
	if err := repo.EditModel(ctx, &m, &price.ID, &ratio, &old); err != nil {
		t.Fatal(err)
	}
	length := 8192
	stale.ContextLength = &length
	if err := repo.EditModel(ctx, &stale, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	// A pre-upgrade browser serializes its old zero price and ratio as an explicit edit.
	staleRatio := 1.0
	if err := repo.EditModel(ctx, &stale, &zero, &staleRatio, nil); !errors.Is(err, ErrPriceChanged) {
		t.Fatalf("unversioned stale form got %v", err)
	}
	if err := repo.EditModel(ctx, &stale, &price.ID, &ratio, nil); err != nil {
		t.Fatalf("unversioned unchanged pricing: %v", err)
	}
	stale.UpstreamModel = "must-rollback"
	for _, baseline := range []model.ModelPricing{old, {ModelPriceID: price.ID, Ratio: 1}} {
		if err := repo.EditModel(ctx, &stale, &zero, nil, &baseline); !errors.Is(err, ErrPriceChanged) {
			t.Fatalf("stale change got %v", err)
		}
	}
	route, err := repo.ResolveModelRoute(ctx, ch.ID, m.Name, "")
	if err != nil || route.UpstreamModel != "paid" || route.Price == nil || route.Price.OutputPrice.String() != "5" || route.Price.Ratio != 2 {
		t.Fatalf("stale edit changed route: %+v %v", route, err)
	}
}
