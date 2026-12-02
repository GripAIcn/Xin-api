package handler

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"Xin-api/internal/model"
	"Xin-api/internal/store/postgresql"
	"Xin-api/pkg/response"
)

func TestPricePlanHTTPFormAndStaleStatus(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sql, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sql.Close()
	sql.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.ModelPrice{}); err != nil {
		t.Fatal(err)
	}
	h := NewModelPriceHandler(postgresql.NewModelPriceRepo(db))
	r := gin.New()
	r.POST("/v1/prices", h.CreatePrice)
	r.PUT("/v1/prices/:id", h.UpdatePrice)
	r.PUT("/v1/prices/:id/status", h.UpdatePriceStatus)
	r.GET("/v1/prices/:id", h.GetPrice)
	call := func(method, path, body string, code int) json.RawMessage {
		t.Helper()
		rec := performRequest(t, r, method, path, body)
		var got response.AdminResponse[json.RawMessage]
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Code != code {
			t.Fatalf("%s %s: %s (%v)", method, path, rec.Body.String(), err)
		}
		return got.Data
	}
	const rules = `[{"tier_min_input_tokens":0,"service_mode":"standard","mode_multiplier":"1","input_price":"0.12345678","output_price":"1","cached_input_price":"0","cache_write_short_price":"0","cache_write_long_price":"2"},{"tier_min_input_tokens":0,"service_mode":"anthropic_fast","mode_multiplier":"0"}]`
	call("POST", "/v1/prices", `{"name":"test","currency":"CNY","rules":`+rules+`}`, response.Success)
	data := call("GET", "/v1/prices/1", "", response.Success)
	var expected model.PricePlanState
	if err = json.Unmarshal(data, &expected); err != nil || expected.Name != "test" || len(expected.Rules) != 2 {
		t.Fatalf("detail: %s, %v", data, err)
	}
	body := fmt.Sprintf(`{"name":"rename","currency":"CNY","status":"active","rules":%s,"expected":%s}`, rules, data)
	call("PUT", "/v1/prices/1", body, response.Success)
	call("PUT", "/v1/prices/1", body, response.Conflict)
	call("PUT", "/v1/prices/1/status", `{"status":"disabled","expected":`+string(data)+`}`, response.Conflict)
	call("PUT", "/v1/prices/1", `{"name":"old","currency":"USD","input_price":9}`, response.Conflict)
	call("POST", "/v1/prices", `{"name":"bad","currency":"CNY","rules":[{"tier_min_input_tokens":0,"service_mode":"fast"}]}`, response.InvalidParams)
}
