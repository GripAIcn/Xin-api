package postgresql

import (
	"testing"

	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

func TestModelChannelRowsExposeRoutableSeparatelyFromModelSwitch(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}); err != nil {
		t.Fatal(err)
	}
	chs := []model.Channel{
		{Name: "a", Protocol: model.StringArray{"chat"}},
		{Name: "b", Protocol: model.StringArray{"chat"}},
		{Name: "c", Protocol: model.StringArray{"chat"}, Status: model.ChannelStatusDisabled},
		{Name: "d", Protocol: model.StringArray{"chat"}, Status: model.ChannelStatusCircuitOpen},
	}
	if err := db.Create(&chs).Error; err != nil {
		t.Fatal(err)
	}
	models := []model.Model{
		{Name: "shared", ChannelID: chs[0].ID},
		{Name: "shared", ChannelID: chs[1].ID},
		{Name: "shared", ChannelID: chs[2].ID},
		{Name: "shared", ChannelID: chs[3].ID},
		{Name: "off", ChannelID: chs[0].ID, Status: model.ModelStatusDisabled},
		{Name: "free", ChannelID: chs[0].ID},
	}
	if err := db.Create(&models).Error; err != nil {
		t.Fatal(err)
	}
	p := model.ModelPrice{Name: "shared plan", Status: model.ModelPriceStatusDisabled}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ModelPriceBinding{ModelID: models[0].ID, ModelPriceID: p.ID}).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewChannelRepo(db)
	for _, priceEnabled := range []bool{false, true} {
		if priceEnabled {
			if err := NewModelPriceRepo(db).UpdateStatus(t.Context(), p.ID, model.ModelPriceStatusActive); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := repo.ListModelChannelRows(t.Context())
		if err != nil || len(rows) != len(models) {
			t.Fatalf("admin model list contains %d rows: %v", len(rows), err)
		}
		for _, row := range rows {
			want := row.Name == "free" || (priceEnabled && row.Name == "shared" && row.ChannelStatus == model.ChannelStatusActive)
			if row.Routable != want || (row.Status == model.ModelStatusActive) != (row.Name != "off") {
				t.Fatalf("price enabled=%t: route %+v, want routable=%t", priceEnabled, row, want)
			}
		}
	}
}
