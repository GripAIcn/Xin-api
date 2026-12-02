package postgresql

import (
	"context"
	"database/sql/driver"
	"errors"
	"sync"
	"testing"
	"time"

	sqlitedriver "github.com/glebarez/go-sqlite"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"Xin-api/internal/model"
	"Xin-api/internal/requestctx"
	"Xin-api/internal/testutil"
)

// Supply the PostgreSQL posting clock in the in-memory transaction tests.
func init() {
	sqlitedriver.MustRegisterScalarFunction("statement_timestamp", 0, func(*sqlitedriver.FunctionContext, []driver.Value) (driver.Value, error) {
		return time.Now().UTC().Format(time.RFC3339Nano), nil
	})
}

func TestRechargeTransaction(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	for _, ddl := range []string{
		"CREATE TABLE users (id INTEGER PRIMARY KEY, balance NUMERIC NOT NULL, updated_at DATETIME)",
		`CREATE TABLE request_logs (id INTEGER PRIMARY KEY, request_id TEXT NOT NULL UNIQUE, recharge_operation_id TEXT,
			user_id INTEGER, retry_channels TEXT, model TEXT NOT NULL, log_type TEXT NOT NULL, status TEXT NOT NULL, usage_source TEXT NOT NULL,
			total_cost NUMERIC NOT NULL, currency TEXT NOT NULL, client_ip TEXT, started_at DATETIME, completed_at DATETIME, created_at DATETIME)`,
		"CREATE UNIQUE INDEX uq_recharge_operation ON request_logs(recharge_operation_id) WHERE recharge_operation_id IS NOT NULL",
		"INSERT INTO users(id, balance) VALUES (1, 10), (2, 0)",
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
	}

	recharge := Recharge{Amount: model.MoneyFromFloat(1.25), StartedAt: time.Now()}
	operationID := "0123456789abcdef0123456789abcdef"
	recharge.OperationID = &operationID
	post := func(id int64) (*model.User, error) {
		recharge.RequestID = requestctx.NewRequestID()
		return NewUserRepo(db).RechargeBalance(context.Background(), id, recharge)
	}
	// 流水已插入后更新不存在的用户，事务必须连同幂等标识一起回滚。
	if _, err := post(3); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	for range 2 {
		user, err := post(1)
		if err != nil {
			t.Fatal(err)
		}
		requireMoney(t, user.Balance, "11.25")
	}
	if _, err := post(2); !errors.Is(err, ErrRechargeConflict) {
		t.Fatalf("key reused for another user: %v", err)
	}
	recharge.Amount = model.MoneyFromFloat(5)
	if _, err := post(1); !errors.Is(err, ErrRechargeConflict) {
		t.Fatalf("key reused for another amount: %v", err)
	}
	// 旧客户端不传操作标识，每次都是独立充值。
	recharge.OperationID = nil
	for _, want := range []string{"16.25", "21.25"} {
		user, err := post(1)
		if err != nil {
			t.Fatal(err)
		}
		requireMoney(t, user.Balance, want)
	}
	var entries int64
	if err := db.Model(&model.RequestLog{}).Count(&entries).Error; err != nil || entries != 3 {
		t.Fatalf("expected three committed entries, got %d: %v", entries, err)
	}
	for _, tc := range []struct {
		id      int64
		posted  bool
		balance string
	}{
		{1, true, "21.25"},
		{2, false, "0"},
	} {
		got, err := NewUserRepo(db).RechargeStatus(context.Background(), tc.id, operationID)
		if err != nil || got.Posted != tc.posted {
			t.Fatalf("status for user %d: %+v, error %v", tc.id, got, err)
		}
		requireMoney(t, got.Balance, tc.balance)
	}
}

func TestPostgresConcurrentRecharge(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.User{}, &model.RequestLog{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "tester", Password: "unused", Currency: model.CurrencyCNY}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewUserRepo(db)
	start := make(chan struct{})
	sharedKey := "11111111111111111111111111111111"
	var wg sync.WaitGroup
	for i := range 12 {
		key := sharedKey
		if i >= 6 {
			key = requestctx.NewRequestID()[len(requestctx.RequestIDPrefix):]
		}
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			<-start
			req := Recharge{Amount: model.MoneyFromFloat(1.25), RequestID: requestctx.NewRequestID(), OperationID: &key, StartedAt: time.Now()}
			if _, err := repo.RechargeBalance(context.Background(), int64(user.ID), req); err != nil {
				t.Errorf("concurrent credit: %v", err)
			}
		}(key)
	}
	close(start)
	wg.Wait()
	if err := db.First(&user, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	requireMoney(t, user.Balance, "8.75")
	var entries int64
	if err := db.Model(&model.RequestLog{}).Count(&entries).Error; err != nil || entries != 7 {
		t.Fatalf("expected seven committed entries, got %d: %v", entries, err)
	}
}

func TestPostgresRechargeAndDebitSortByPostingOrder(t *testing.T) {
	repo, charge := settlementFixture(t)
	db := repo.db
	userID := charge.Billing.UserID
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock := db.WithContext(ctx).Begin()
	defer lock.Rollback()
	var pid int
	if err := lock.Raw("SELECT pg_backend_pid() FROM users WHERE id = ? FOR UPDATE", userID).Scan(&pid).Error; err != nil {
		t.Fatal(err)
	}

	// Reserve the credit operation before the debit posts and make it wait on this account.
	credit := Recharge{RequestID: "blocked-credit", Amount: model.MoneyFromFloat(2), StartedAt: time.Now()}
	done := make(chan error, 1)
	go func() { _, err := NewUserRepo(db).RechargeBalance(ctx, userID, credit); done <- err }()
	for {
		var waiting bool
		if err := db.WithContext(ctx).Raw(`SELECT EXISTS(SELECT 1 FROM pg_stat_activity
			WHERE ? = ANY(pg_blocking_pids(pid)) AND query LIKE 'UPDATE "users"%')`, pid).Scan(&waiting).Error; err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := (&logRepo{db: lock}).CreateWithBilling(ctx, &charge.Log, &charge.Billing, nil); err != nil {
		t.Fatal(err)
	}
	if err := lock.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var entry model.RequestLog
	if err := db.Where("request_id = ?", credit.RequestID).Take(&entry).Error; err != nil {
		t.Fatal(err)
	}
	if !entry.CreatedAt.After(charge.Billing.CreatedAt) || entry.CompletedAt == nil || !entry.CompletedAt.Equal(entry.CreatedAt) {
		t.Fatalf("debit posted %s, credit posted %s (completed %v)", charge.Billing.CreatedAt, entry.CreatedAt, entry.CompletedAt)
	}
	var user model.User
	if err := db.First(&user, userID).Error; err != nil {
		t.Fatal(err)
	}
	requireMoney(t, *charge.Billing.BalanceAfter, "8.75")
	requireMoney(t, user.Balance, "10.75")
}
