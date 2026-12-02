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

// Keep the first operation uncommitted in an outer transaction. Observe the
// second PostgreSQL session waiting on it before letting either request finish.
func waitPriceOperationBlocked(t *testing.T, ctx context.Context, db, tx *gorm.DB, done <-chan error) {
	t.Helper()
	var pid int
	if err := tx.Raw("SELECT pg_backend_pid()").Scan(&pid).Error; err != nil {
		t.Fatal(err)
	}
	for {
		var blocked bool
		if err := db.WithContext(ctx).Raw("SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid)))", pid).Scan(&blocked).Error; err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("second operation returned before first commit: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestPostgresPriceBindingSerializesWithDeletion(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}); err != nil {
		t.Fatal(err)
	}
	channel := model.Channel{Name: "primary", Provider: "openai", Protocol: model.StringArray{"chat"}}
	if err := db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	newPrice := func(t *testing.T) model.ModelPrice {
		t.Helper()
		p := model.ModelPrice{Name: t.Name(), OutputPrice: model.MoneyFromFloat(5)}
		if err := db.Create(&p).Error; err != nil {
			t.Fatal(err)
		}
		return p
	}
	newModel := func(name string) model.Model {
		return model.Model{ChannelID: channel.ID, Name: name, UpstreamModel: "paid-upstream"}
	}
	t.Run("bind wins and delete cannot unprice it", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		price := newPrice(t)
		tx := db.WithContext(ctx).Begin()
		defer tx.Rollback()
		m := newModel("bound")
		if err := NewChannelRepo(tx).CreateModelWithBinding(ctx, &m, &price.ID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- NewModelPriceRepo(db).Delete(ctx, price.ID) }()
		waitPriceOperationBlocked(t, ctx, db, tx, done)
		if err := tx.Commit().Error; err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, ErrPriceInUse) {
			t.Fatalf("delete bound price: got %v", err)
		}
		route, err := NewChannelRepo(db).ResolveModelRoute(ctx, channel.ID, m.Name, "")
		if err != nil || route.Price == nil || route.Price.OutputPrice.String() != "5" {
			t.Fatalf("bound route=%+v err=%v", route, err)
		}
	})
	for _, edit := range []bool{false, true} {
		name := "delete wins before create"
		if edit {
			name = "delete wins before update"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			price := newPrice(t)
			m := newModel("new-model")
			repo := NewChannelRepo(db)
			if edit {
				m.Name = "edited-model"
				if err := repo.CreateModelWithBinding(ctx, &m, nil); err != nil {
					t.Fatal(err)
				}
				m.UpstreamModel = "changed-upstream"
			}
			tx := db.WithContext(ctx).Begin()
			defer tx.Rollback()
			if err := NewModelPriceRepo(tx).Delete(ctx, price.ID); err != nil {
				t.Fatal(err)
			}
			save := repo.CreateModelWithBinding
			if edit {
				save = repo.UpdateModelWithBinding
			}
			done := make(chan error, 1)
			go func() { done <- save(ctx, &m, &price.ID) }()
			waitPriceOperationBlocked(t, ctx, db, tx, done)
			if err := tx.Commit().Error; err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, ErrPriceUnavailable) {
				t.Fatalf("save with deleted plan: got %v", err)
			}
			prices := NewModelPriceRepo(db)
			if err := prices.Update(ctx, &price); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("stale edit recreated deleted plan: %v", err)
			}
			if err := prices.UpdateStatus(ctx, price.ID, model.ModelPriceStatusActive); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("stale status update succeeded: %v", err)
			}
			saved, err := repo.GetModelByName(ctx, channel.ID, m.Name)
			if err != nil || (edit && (saved == nil || saved.UpstreamModel != "paid-upstream")) || (!edit && saved != nil) {
				t.Fatalf("failed save leaked model changes: %+v, %v", saved, err)
			}
		})
	}
}

func TestPostgresPriceBindingAvailability(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := NewChannelRepo(db)
	channels := []model.Channel{
		{Name: "a", Provider: "openai", Protocol: model.StringArray{"chat"}},
		{Name: "b", Provider: "openai", Protocol: model.StringArray{"chat"}},
	}
	if err := db.Create(&channels).Error; err != nil {
		t.Fatal(err)
	}
	plan := model.ModelPrice{Name: "premium", OutputPrice: model.MoneyFromFloat(7)}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	bound := model.Model{Name: "shared", ChannelID: channels[0].ID, UpstreamModel: "paid"}
	unbound := model.Model{Name: "shared", ChannelID: channels[1].ID, UpstreamModel: "fallback"}
	free := model.Model{Name: "free", ChannelID: channels[1].ID, UpstreamModel: "gratis"}
	if err := repo.CreateModelWithBinding(ctx, &bound, &plan.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateModelWithBinding(ctx, &unbound, nil); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateModelWithBinding(ctx, &free, nil); err != nil {
		t.Fatal(err)
	}
	prices := NewModelPriceRepo(db)
	if err := prices.UpdateStatus(ctx, plan.ID, model.ModelPriceStatusDisabled); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateModelWithBinding(ctx, &bound, &plan.ID); err != nil {
		t.Fatalf("unchanged disabled binding: %v", err)
	}
	if err := repo.UpdateModelWithBinding(ctx, &unbound, &plan.ID); !errors.Is(err, ErrPriceUnavailable) {
		t.Fatalf("new disabled binding: %v", err)
	}

	// An orphan left by an older release is also unavailable, including for borrowing.
	for _, state := range []string{"disabled", "orphaned"} {
		if state == "orphaned" {
			if err := db.Delete(&plan).Error; err != nil {
				t.Fatal(err)
			}
		}
		found, err := repo.ListEnabledModels(ctx)
		if err != nil || len(found) != 1 || found[0].Name != free.Name {
			t.Fatalf("%s listed %+v, err=%v", state, found, err)
		}
		for _, ch := range channels {
			if route, err := repo.ResolveModelRoute(ctx, ch.ID, bound.Name, ""); !errors.Is(err, ErrPriceUnavailable) || route != nil {
				t.Fatalf("%s returned route %+v, err=%v", state, route, err)
			}
		}
	}
	alt := model.ModelPrice{Name: "backup", OutputPrice: model.MoneyFromFloat(3)}
	if err := db.Create(&alt).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateModelWithBinding(ctx, &unbound, &alt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ResolveModelRoute(ctx, channels[0].ID, bound.Name, ""); !errors.Is(err, ErrPriceUnavailable) {
		t.Fatalf("dangling direct binding borrowed another price: %v", err)
	}
	route, err := repo.ResolveModelRoute(ctx, channels[1].ID, bound.Name, "")
	if err != nil || route.Price == nil || route.Price.OutputPrice.String() != "3" {
		t.Fatalf("working fallback route=%+v err=%v", route, err)
	}
	listed, err := repo.ListEnabledModels(ctx)
	if err != nil || len(listed) != 2 || listed[1].Name != bound.Name {
		t.Fatalf("available fallback was not discoverable: %+v, %v", listed, err)
	}
}

func TestPostgresPriceBindingIgnoresDeletedOwners(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo, prices := NewChannelRepo(db), NewModelPriceRepo(db)
	channels := []model.Channel{
		{Name: "route", Provider: "openai", Protocol: model.StringArray{"chat"}},
		{Name: "owner", Provider: "openai", Protocol: model.StringArray{"chat"}, Status: model.ChannelStatusDisabled},
		{Name: "deleted channel", Provider: "openai", Protocol: model.StringArray{"chat"}},
		{Name: "deleted model", Provider: "openai", Protocol: model.StringArray{"chat"}},
	}
	if err := db.Create(&channels).Error; err != nil {
		t.Fatal(err)
	}
	plans := []model.ModelPrice{
		{Name: "current", OutputPrice: model.MoneyFromFloat(7)},
		{Name: "obsolete", OutputPrice: model.MoneyFromFloat(3)},
	}
	if err := db.Create(&plans).Error; err != nil {
		t.Fatal(err)
	}
	models := make([]model.Model, len(channels))
	for i := range channels {
		m := &models[i]
		*m = model.Model{Name: "shared", ChannelID: channels[i].ID, UpstreamModel: "upstream"}
		var id *int64
		if i == 1 {
			id = &plans[0].ID
		} else if i > 1 {
			id = &plans[1].ID
		}
		if err := repo.CreateModelWithBinding(ctx, m, id); err != nil {
			t.Fatal(err)
		}
	}
	// Historical rows left live bindings when their model or its parent channel
	// was soft-deleted. These are the newest bindings and would win inheritance.
	if err := db.Delete(&channels[2]).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(&models[3]).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.Update(ctx, &channels[2]); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("stale channel edit: %v", err)
	}
	if err := repo.UpdateModelWithBinding(ctx, &models[3], &plans[1].ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("stale model edit: %v", err)
	}
	route, err := repo.ResolveModelRoute(ctx, channels[0].ID, models[0].Name, "")
	if err != nil || route.Price == nil || route.Price.OutputPrice.String() != "7" {
		t.Fatalf("inherited route=%+v err=%v", route, err)
	}
	list, err := prices.List(ctx)
	if err != nil || len(list) != 2 || list[0].ID != plans[1].ID || list[0].BoundCount != 0 || list[1].BoundCount != 1 {
		t.Fatalf("price counts=%+v err=%v", list, err)
	}
	for _, plan := range list {
		entries, err := prices.ListBoundModels(ctx, plan.ID)
		if err != nil || int64(len(entries)) != plan.BoundCount {
			t.Fatalf("plan %s count=%d details=%+v err=%v", plan.Name, plan.BoundCount, entries, err)
		}
	}
	if err := prices.Delete(ctx, plans[0].ID); !errors.Is(err, ErrPriceInUse) {
		t.Fatalf("deleted a plan with a live but disabled owner: %v", err)
	}
	if err := prices.Delete(ctx, plans[1].ID); err != nil {
		t.Fatalf("delete price with only obsolete bindings: %v", err)
	}
	var leftover int64
	if err := db.Model(&model.ModelPriceBinding{}).Where("model_price_id = ?", plans[1].ID).Count(&leftover).Error; err != nil || leftover != 0 {
		t.Fatalf("obsolete bindings remaining=%d err=%v", leftover, err)
	}
}

func TestPostgresPriceBindingSerializesWithChannelDeletion(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}); err != nil {
		t.Fatal(err)
	}
	plan := model.ModelPrice{Name: "paid"}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	for _, first := range []string{"create", "delete"} {
		t.Run(first+" first", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ch := model.Channel{Name: first, Provider: "openai", Protocol: model.StringArray{"chat"}}
			if err := db.Create(&ch).Error; err != nil {
				t.Fatal(err)
			}
			m := model.Model{Name: "shared", ChannelID: ch.ID, UpstreamModel: "upstream"}
			tx := db.WithContext(ctx).Begin()
			defer tx.Rollback()
			createModel := func(conn *gorm.DB) error {
				return NewChannelRepo(conn).CreateModelWithBinding(ctx, &m, &plan.ID)
			}
			deleteChannel := func(conn *gorm.DB) error { return NewChannelRepo(conn).DeleteSoft(ctx, ch.ID) }
			firstOp, secondOp := createModel, deleteChannel
			if first == "delete" {
				firstOp, secondOp = deleteChannel, createModel
			}
			if err := firstOp(tx); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- secondOp(db) }()
			waitPriceOperationBlocked(t, ctx, db, tx, done)
			if err := tx.Commit().Error; err != nil {
				t.Fatal(err)
			}
			err := <-done
			if (first == "create" && err != nil) || (first == "delete" && !errors.Is(err, gorm.ErrRecordNotFound)) {
				t.Fatalf("second operation: %v", err)
			}
			var count int64
			if err := db.Model(&model.Model{}).Where("channel_id = ?", ch.ID).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("models remaining=%d err=%v", count, err)
			}
			if err := db.Model(&model.ModelPriceBinding{}).Where("model_price_id = ?", plan.ID).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("bindings remaining=%d err=%v", count, err)
			}
		})
	}
}
