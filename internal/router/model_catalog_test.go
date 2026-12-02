package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/golang-jwt/jwt/v5"
	"gorm.io/gorm"

	"Xin-api/config"
	"Xin-api/internal/model"
	"Xin-api/pkg/response"
)

func TestModelCatalogSession(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := db.AutoMigrate(&model.ModelPrice{}, &model.ModelPriceBinding{}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT, role TEXT, status TEXT, must_change_password BOOLEAN)`,
		`INSERT INTO users VALUES (1,'member','user','active',false), (2,'admin','admin','active',false), (3,'reset','user','active',true)`,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, status TEXT, deleted_at DATETIME)`,
		`CREATE TABLE models (id INTEGER PRIMARY KEY, channel_id INTEGER, name TEXT, status TEXT, ratio NUMERIC, deleted_at DATETIME)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	cfg := config.Config{JWT: config.JWTConfig{Secret: "catalog-test-secret"}}
	SetupRouter(r, db, cfg, nil, nil, nil, nil)

	check := func(userID uint, wantCode int, wantData any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/model-catalog", nil)
		if userID != 0 {
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": userID}).SignedString([]byte(cfg.JWT.Secret))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var body response.AdminResponse[any]
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || body.Code != wantCode || !reflect.DeepEqual(body.Data, wantData) {
			t.Fatalf("user %d: HTTP %d, response %s; want code %d data %v", userID, w.Code, w.Body.String(), wantCode, wantData)
		}
	}
	check(0, response.Unauthorized, nil)
	check(3, response.PasswordChangeRequired, nil)
	check(1, response.Success, []any{})
	if err := db.Exec("INSERT INTO channels (id, status) VALUES (1, 'active')").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO models (channel_id, name, status) VALUES (1, 'demo', 'active')").Error; err != nil {
		t.Fatal(err)
	}
	freeModel := []any{map[string]any{"id": "demo", "paid_ratios": []any{}, "has_free_route": true}}
	check(1, response.Success, freeModel)
	check(2, response.Success, freeModel)
}
