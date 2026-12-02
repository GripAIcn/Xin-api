package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"Xin-api/config"
	"Xin-api/internal/model"
	"Xin-api/internal/testutil"
)

func TestClaimRejectsWrongLedgerWithoutInitializingDatabase(t *testing.T) {
	db := testutil.NewIsolatedPostgres(t)
	if err := db.AutoMigrate(&model.User{}, &model.SettlementLedger{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.SettlementLedger{Slot: 1}).Error; err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "old-user", Password: "unused", Balance: model.MoneyFromFloat(10), Currency: model.CurrencyUSD}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}

	// Exercise the CLI dispatch against this schema, including its normal connection setup.
	var schema string
	if err := db.Raw("SELECT current_schema()").Scan(&schema).Error; err != nil {
		t.Fatal(err)
	}
	pg, err := pgx.ParseConfig(os.Getenv("XIN_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	service := filepath.Join(t.TempDir(), "pg_service.conf")
	if err := os.WriteFile(service, []byte("[claim]\nsearch_path="+pgx.Identifier{schema}.Sanitize()+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGSERVICE", "claim")
	t.Setenv("PGSERVICEFILE", service)
	t.Setenv("POSTGRES_HOST", pg.Host)
	t.Setenv("POSTGRES_PORT", fmt.Sprint(pg.Port))
	t.Setenv("POSTGRES_DB", pg.Database)
	t.Setenv("POSTGRES_USER", pg.User)
	t.Setenv("POSTGRES_PASSWORD", pg.Password)
	cfg := &config.Config{Redis: config.RedisConfig{Host: "127.0.0.1", Port: "1"}}
	for _, cmd := range []string{"claim-legacy-settlement", "claim-legacy-pg-settlement"} {
		if err := run(cfg, []string{cmd, uuid.NewString(), "req"}); err == nil || !strings.Contains(err.Error(), "ledger UUID") {
			t.Fatalf("%s did not reject the target before touching Redis or the queue: %v", cmd, err)
		}
		if err := run(cfg, []string{cmd}); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Fatalf("%s accepted invalid args: %v", cmd, err)
		}
	}
	if db.Migrator().HasTable(&model.PendingSettlement{}) {
		t.Fatal("rejected claim created the pending table")
	}
	var users []model.User
	if err := db.Find(&users).Error; err != nil || len(users) != 1 || users[0].Currency != model.CurrencyUSD ||
		users[0].Balance.String() != "10" || users[0].Username != "old-user" {
		t.Fatalf("rejected claim modified existing users: %+v, err=%v", users, err)
	}
}
