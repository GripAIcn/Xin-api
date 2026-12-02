package postgresql

import (
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// newIsolatedPostgres 为单个测试提供独立的 schema，所需模型由调用方迁移。
func newIsolatedPostgres(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("XIN_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set XIN_TEST_POSTGRES_DSN to run PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "xin_test_" + uuid.New().String()
	schemaSQL := pgx.Identifier{schema}.Sanitize()
	control := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = control.Close() })
	if _, err := control.Exec("CREATE SCHEMA " + schemaSQL); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := control.Exec("DROP SCHEMA " + schemaSQL + " CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	cfg.RuntimeParams["search_path"] = schemaSQL
	conn := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = conn.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: conn}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	return db
}
