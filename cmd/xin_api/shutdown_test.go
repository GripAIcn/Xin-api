package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"Xin-api/config"
	"Xin-api/internal/model"
	"Xin-api/internal/store/postgresql"
	"Xin-api/internal/testutil"
)

func TestSIGTERMSettlesCompletedAndActiveStreams(t *testing.T) {
	if addr := os.Getenv("XIN_SHUTDOWN_TEST_LISTEN"); addr != "" {
		runGateway(config.Load(), addr)
		return
	}
	db := testutil.NewIsolatedPostgres(t)
	redisAddr := os.Getenv("XIN_TEST_REDIS_ADDR")
	if redisAddr == "" {
		t.Skip("set XIN_TEST_REDIS_ADDR to run the shutdown integration test")
	}
	pg, err := pgx.ParseConfig(os.Getenv("XIN_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := db.Raw("SELECT current_schema()").Scan(&schema).Error; err != nil {
		t.Fatal(err)
	}
	rhost, rport, err := net.SplitHostPort(redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()

	// Start the production router, signal handler, database migrations and workers in a child process.
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestSIGTERMSettlesCompletedAndActiveStreams$")
	serviceFile := filepath.Join(t.TempDir(), "pg_service.conf")
	if err := os.WriteFile(serviceFile, []byte("[shutdown_test]\nsearch_path="+pgx.Identifier{schema}.Sanitize()+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), "XIN_SHUTDOWN_TEST_LISTEN="+addr, "GIN_MODE=release",
		"JWT_SECRET=shutdown-integration-test-secret-only", "ADMIN_INIT_PASSWORD=shutdown-test-admin",
		"POSTGRES_HOST="+pg.Host, fmt.Sprintf("POSTGRES_PORT=%d", pg.Port), "POSTGRES_DB="+pg.Database,
		"POSTGRES_USER="+pg.User, "POSTGRES_PASSWORD="+pg.Password, "PGAPPNAME="+schema,
		"PGSERVICE=shutdown_test", "PGSERVICEFILE="+serviceFile,
		"REDIS_HOST="+rhost, "REDIS_PORT="+rport, "REDIS_PASSWORD=", "REDIS_DB=12")
	var output bytes.Buffer
	cmd.Stderr, cmd.Stdout = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var exitErr error
	go func() { exitErr = cmd.Wait(); close(exited) }()
	defer func() {
		cancel()
		<-exited
		if t.Failed() {
			t.Log(output.String())
		}
	}()
	for {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		select {
		case <-exited:
			t.Fatalf("gateway exited during startup: %v", exitErr)
		case <-time.After(25 * time.Millisecond):
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		body, _ := io.ReadAll(r.Body)
		io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":42}}\n\n")
		if bytes.Contains(body, []byte("keep-open")) {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	defer upstream.CloseClientConnections()
	create := func(row any) {
		t.Helper()
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	user := model.User{Username: "shutdown-test", Password: "unused", Balance: model.MoneyFromFloat(10)}
	create(&user)
	create(&model.ApiKey{KeyHash: model.HashApiKey(schema), UserID: int64(user.ID)})
	channel := model.Channel{Name: schema, Provider: "openai", Protocol: model.StringArray{"chat"}, BaseURL: upstream.URL, APIKey: "unused"}
	create(&channel)
	m := model.Model{ChannelID: channel.ID, Name: schema, UpstreamModel: "upstream"}
	create(&m)
	price := model.ModelPrice{Name: schema, OutputPrice: model.MoneyFromFloat(10000), Currency: model.CurrencyCNY}
	create(&price)
	create(&model.ModelPriceBinding{ModelID: m.ID, ModelPriceID: price.ID})
	lock := db.Begin()
	defer lock.Rollback()
	if err := lock.Exec("LOCK TABLE pending_settlements IN ACCESS EXCLUSIVE MODE").Error; err != nil {
		t.Fatal(err)
	}

	openStream := func(message, until string) string {
		t.Helper()
		body := fmt.Sprintf(`{"stream":true,"stream_options":{"include_usage":true},"model":%q,"messages":[{"role":"user","content":%q}]}`, schema, message)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/v1/chat/completions", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+schema)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			if strings.Contains(scanner.Text(), until) {
				return resp.Header.Get("X-Request-Id")
			}
		}
		t.Fatalf("stream did not reach %q: %s, %v", until, resp.Status, scanner.Err())
		return ""
	}
	completed := openStream("hello", "[DONE]")
	active := openStream("keep-open", "completion_tokens")
	for {
		var waiting bool
		err := db.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name = ?
			AND wait_event_type = 'Lock' AND query ILIKE 'INSERT INTO "pending_settlements"%')`, schema).Scan(&waiting).Error
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-exited
	if exitErr != nil {
		t.Fatalf("unclean gateway shutdown: %v", exitErr)
	}
	if err := lock.Rollback().Error; err != nil {
		t.Fatal(err)
	}

	client := redis.NewClient(&redis.Options{Addr: redisAddr, DB: 12})
	defer client.Close()
	var ledger model.SettlementLedger
	if err := db.First(&ledger).Error; err != nil {
		t.Fatal(err)
	}
	legacyKey := "xin:billing:pending_settlements:" + ledger.LedgerID
	key := legacyKey + ":priced:v1"
	defer client.HDel(context.Background(), key, completed, active)
	for _, id := range []string{completed, active} {
		if present, err := client.HExists(ctx, key, id).Result(); err != nil || !present {
			t.Fatalf("missing Redis handoff for stream %q: %v", id, err)
		}
		if present, err := client.HExists(ctx, legacyKey, id).Result(); err != nil || present {
			t.Fatalf("legacy worker can claim priced stream %q: %v", id, err)
		}
	}
	backup, err := postgresql.OpenSettlementBackup(db, client)
	if err != nil {
		t.Fatal(err)
	}
	worker, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); postgresql.RunSettlementRecovery(worker, db, backup) }()
	defer func() { stop(); <-done }()
	var bills []model.BillingRecord
	for {
		res := db.WithContext(ctx).Where("request_id IN ?", []string{completed, active}).Find(&bills)
		if res.Error != nil {
			t.Fatal(res.Error)
		}
		if len(bills) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, bill := range bills {
		if bill.InputTokens != 10 || bill.OutputTokens != 42 || bill.SettleCost.String() != "0.42" ||
			bill.BillingMode == nil || *bill.BillingMode != "standard" {
			t.Fatalf("unexpected recovered bill: %+v", bill)
		}
	}
	if err := db.First(&user, user.ID).Error; err != nil {
		t.Fatal(err)
	}
	if user.Balance.String() != "9.16" {
		t.Fatalf("final balance %s, want 9.16", user.Balance)
	}
}
