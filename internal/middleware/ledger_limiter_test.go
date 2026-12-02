package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestLoginQuotaIsPerLedgerAndSharedByItsGateways(t *testing.T) {
	addr := os.Getenv("XIN_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set XIN_TEST_REDIS_ADDR to run login limiter integration")
	}
	cache := redis.NewClient(&redis.Options{Addr: addr})
	defer cache.Close()
	a, b := uuid.NewString(), uuid.NewString()
	const ip = "192.0.2.5"
	for _, tc := range []struct {
		ledger  string
		allowed bool
	}{{a, true}, {b, true}, {a, false}, {b, false}} {
		dl := NewDistributedLimiter(cache, tc.ledger)
		defer cache.Del(context.Background(), dl.keyPrefix+"login:"+ip)
		r := gin.New()
		r.POST("/login", dl.LoginRateLimit(1, 0, 1), func(c *gin.Context) { c.Status(http.StatusNoContent) })
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.RemoteAddr = ip + ":22001"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if (w.Code == http.StatusNoContent) != tc.allowed {
			t.Fatalf("ledger %s allowed=%t: status %d body %s", tc.ledger, tc.allowed, w.Code, w.Body)
		}
	}
}
