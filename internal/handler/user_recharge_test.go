package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"Xin-api/config"
	"Xin-api/internal/model"
	"Xin-api/internal/router"
	"Xin-api/internal/testutil"
	"Xin-api/pkg/response"
)

func TestPostgresRechargeStatusAndAudit(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.User{}, &model.RequestLog{}, &model.AuditLog{}); err != nil {
		t.Fatal(err)
	}
	users := []model.User{
		{ID: 1, Username: "operator", Role: model.UserRoleAdmin, Balance: model.MoneyFromFloat(3.5)},
		{ID: 2, Username: "client", Role: model.UserRoleUser, Balance: model.MoneyFromFloat(10)},
	}
	if err := db.Create(&users).Error; err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{JWT: config.JWTConfig{Secret: "recharge-test"}}
	engine := gin.New()
	router.SetupRouter(engine, db, cfg, nil, nil, nil, nil)
	request := func(method, path string, actor uint, body string, wantCode int) json.RawMessage {
		t.Helper()
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": actor}).SignedString([]byte(cfg.JWT.Secret))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		var got response.AdminResponse[json.RawMessage]
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.Code != wantCode {
			t.Fatalf("%s %s: HTTP %d, body %s, error %v", method, path, w.Code, w.Body, err)
		}
		if method == http.MethodGet && got.Code == response.Success && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("recharge status may be cached: %v", w.Header())
		}
		return got.Data
	}

	const operation = "abcdef1234567890abcdef1234567890"
	const body = `{"amount":1.25,"operation_id":"` + operation + `"}`
	const credited = "/v1/users/2/recharges/" + operation
	const other = "/v1/users/1/recharges/" + operation
	checkStatus := func(path string, wantPosted bool, wantBalance string) {
		t.Helper()
		data := request(http.MethodGet, path, 1, "", response.Success)
		var status model.RechargeStatus
		if err := json.Unmarshal(data, &status); err != nil || status.Posted != wantPosted || status.Balance.String() != wantBalance {
			t.Fatalf("status for %s = %s, want posted %t and balance %s (error %v)", path, data, wantPosted, wantBalance, err)
		}
		if (status.Amount != nil) != wantPosted || (wantPosted && status.Amount.String() != "1.25") {
			t.Fatalf("incorrect posted amount in %s", data)
		}
	}

	checkStatus(credited, false, "10")
	request(http.MethodPost, "/v1/users/2/recharge", 1, body, response.Success)
	request(http.MethodPost, "/v1/users/1/recharge", 1, body, response.Conflict)
	checkStatus("/v1/users/2/recharges/"+strings.ToUpper(operation), true, "11.25")
	checkStatus(other, false, "3.5")
	if got := request(http.MethodGet, other, 2, "", response.Forbidden); len(got) != 0 {
		t.Fatalf("unauthorized response exposed status: %s", got)
	}
	request(http.MethodGet, "/v1/users/3/recharges/"+operation, 1, "", response.NotFound)
	request(http.MethodGet, "/v1/users/2/recharges/invalid", 1, "", response.InvalidParams)

	var audits []model.AuditLog
	if err := db.Where("action = ?", "recharge_balance").Order("id").Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if len(audits) != 2 || audits[0].Result != model.AuditResultSuccess || audits[1].Result != model.AuditResultFailure {
		t.Fatalf("expected a successful recharge and a failed conflict in audit log, got %+v", audits)
	}
}
