package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"Xin-api/internal/model"
	"Xin-api/internal/store/postgresql"
	"Xin-api/internal/testutil"
	"Xin-api/pkg/response"
)

func TestAdminModelEditRejectsStalePriceFields(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelPrice{}, &model.ModelPriceBinding{}, &model.ExchangeRate{}); err != nil {
		t.Fatal(err)
	}
	ch := model.Channel{Name: "test", Provider: "openai", Protocol: model.StringArray{"chat"}}
	plan := model.ModelPrice{Name: "paid", OutputPrice: model.MoneyFromFloat(5)}
	if err := db.Create(&ch).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	repo := postgresql.NewChannelRepo(db)
	m := model.Model{ChannelID: ch.ID, Name: "m", UpstreamModel: "paid", Ratio: 2}
	if err := repo.CreateModelWithBinding(t.Context(), &m, &plan.ID); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.PUT("/channels/:id/models/:modelId", NewChannelHandler(repo, nil, "").UpdateChannelModel)
	edit := func(fields string, want int) {
		t.Helper()
		url := fmt.Sprintf("/channels/%d/models/%d", ch.ID, m.ID)
		body := `{"name":"m","upstream_model":"paid","context_length":8192` + fields + "}"
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		var result struct{ Code int }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Code != want {
			t.Fatalf("edit %s: want %d, got %s", fields, want, w.Body)
		}
	}
	// Old tabs echo zero and the multiplier they saw before a concurrent bind.
	edit(`,"model_price_id":0,"ratio":1`, response.Conflict)
	edit("", response.Success)
	edit(fmt.Sprintf(`,"model_price_id":%d,"ratio":2`, plan.ID), response.Success)
	edit(`,"model_price_id":0,"expected_pricing":{"model_price_id":0,"ratio":1}`, response.Conflict)
	route, err := repo.ResolveModelRoute(t.Context(), ch.ID, m.Name, "")
	if err != nil || route.Price == nil || route.Price.OutputPrice.String() != "5" || route.Price.Ratio != 2 {
		t.Fatalf("stale form altered plan: %+v %v", route, err)
	}
	edit(fmt.Sprintf(`,"model_price_id":0,"expected_pricing":{"model_price_id":%d,"ratio":2}`, plan.ID), response.Success)
	route, err = repo.ResolveModelRoute(t.Context(), ch.ID, m.Name, "")
	if err != nil || route.Price != nil {
		t.Fatalf("confirmed unbind failed: %+v %v", route, err)
	}
}
