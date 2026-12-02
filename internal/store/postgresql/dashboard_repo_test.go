package postgresql

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"Xin-api/internal/form"
	"Xin-api/internal/model"
)

// dashboardSQLMatcher 依据期望标记校验实际 SQL：
// 费用聚合查询必须关联计费流水与汇率表，并使用结算快照 / 失败不计数 / 历史兜底的表达式。
func dashboardSQLMatcher(expectedSQL, actualSQL string) error {
	var required []string
	switch expectedSQL {
	case "overview":
		required = append(required,
			"LEFT JOIN billing_records b ON b.request_id = l.request_id",
			"LEFT JOIN exchange_rates er ON er.from_currency = l.currency AND er.to_currency = 'CNY'",
			"WHEN b.status = 'failed' THEN 0",
			"NULLIF(b.settle_cost, 0)",
			"l.total_cost * er.rate",
			"COALESCE(AVG(l.ttft_ms), 0)::float8 AS avg_ttft_ms",
			"COUNT(l.ttft_ms) AS ttft_sample_count",
		)
	case "trend":
		required = append(required,
			"LEFT JOIN billing_records b ON b.request_id = l.request_id",
			"NULLIF(b.settle_cost, 0)",
			"GROUP BY to_timestamp(floor(extract(epoch FROM l.created_at)",
		)
	case "models":
		required = append(required,
			"LEFT JOIN billing_records b ON b.request_id = l.request_id",
			"NULLIF(b.settle_cost, 0)",
			"GROUP BY l.model ORDER BY request_count DESC LIMIT 5",
		)
	case "channels":
		required = append(required,
			"COALESCE(AVG(l.latency_ms), 0)::float8 AS avg_latency_ms",
			"AVG(l.ttft_ms)::float8 AS avg_ttft_ms",
			"LEFT JOIN channels ch ON ch.id = l.channel_id",
			"GROUP BY l.channel_id, ch.name",
		)
	case "errors":
		required = append(required,
			"FROM request_logs WHERE log_type = 'error'",
			"GROUP BY COALESCE(error_type, 'unknown')",
		)
	default:
		return fmt.Errorf("未知的期望标记: %q", expectedSQL)
	}

	for _, fragment := range required {
		if !strings.Contains(actualSQL, fragment) {
			return fmt.Errorf("SQL 缺少片段 %q，实际 SQL: %s", fragment, actualSQL)
		}
	}
	if (expectedSQL == "overview" || expectedSQL == "trend") && !strings.Contains(actualSQL, dashboardTokenDetails) {
		return fmt.Errorf("%s 缺少缓存和推理用量统计", expectedSQL)
	}
	return nil
}

func TestDashboardTokenDetailsPerRequest(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	// Run the same aggregate used by both queries against mixed generations of logs.
	const sample = `WITH logs(cached_input_tokens, cache_creation_tokens, cache_write_short_tokens,
		cache_write_long_tokens, cache_write_unclassified_tokens, reasoning_tokens, output_tokens) AS (VALUES
		(5,  12, 3,    7,    2,    8,  9),  -- complete split
		(10,  7, NULL, NULL, NULL, 3,  3),  -- legacy total only
		(0,   8, 2,    NULL, NULL, 1,  4),  -- partially classified
		(1,   4, 3,    5,    NULL, 17, 12), -- conflicting durations and excess reasoning
		(0,   0, 1,    NULL, NULL, -1, 20), -- provisional detail without a valid total
		(3,   4, 2,    NULL, 3,    0,  1)   -- explicit unclassified count conflicts too
	) SELECT ` + dashboardTokenDetails + ` FROM logs l`
	for _, tc := range []struct {
		name, where string
		want        model.DashboardTokenDetails
	}{
		{"mixed", "", model.DashboardTokenDetails{CachedInputTokens: 19, CacheCreationTokens: 35,
			CacheWriteShortTokens: 5, CacheWriteLongTokens: 7, CacheWriteUnclassifiedTokens: 23, ReasoningTokens: 12}},
		{"empty", " WHERE 1=0", model.DashboardTokenDetails{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got model.DashboardTokenDetails
			if err := db.Raw(sample + tc.where).Scan(&got).Error; err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("token details = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func newDashboardTestRepo(t *testing.T) (DashboardRepo, sqlmock.Sqlmock) {
	t.Helper()

	sqlDB, mock, err := sqlmock.New(
		sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(dashboardSQLMatcher)),
	)
	if err != nil {
		t.Fatalf("创建 sqlmock 失败: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 sqlDB,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		Logger:               logger.Default.LogMode(logger.Silent),
		DisableAutomaticPing: true,
	})
	if err != nil {
		t.Fatalf("打开 GORM 失败: %v", err)
	}
	return NewDashboardRepo(db), mock
}

func TestDashboardRepoStatsUsesCNYSettlement(t *testing.T) {
	repo, mock := newDashboardTestRepo(t)
	now := time.Now()

	mock.ExpectQuery("overview").WillReturnRows(sqlmock.NewRows([]string{
		"request_count", "success_count", "error_count", "success_rate",
		"input_tokens", "output_tokens", "total_tokens", "total_cost",
		"cached_input_tokens", "cache_creation_tokens", "cache_write_short_tokens", "cache_write_long_tokens", "cache_write_unclassified_tokens", "reasoning_tokens",
		"avg_latency_ms", "avg_ttft_ms", "ttft_sample_count",
	}).AddRow(int64(10), int64(9), int64(1), 0.9, int64(100), int64(200), int64(300), "72.50000000", 27, 18, 2, 7, 9, 13, 120.5, 30.2, int64(6)))

	mock.ExpectQuery("trend").WillReturnRows(sqlmock.NewRows([]string{
		"bucket_start", "request_count", "success_count", "error_count",
		"input_tokens", "output_tokens", "total_tokens", "total_cost",
		"cached_input_tokens", "cache_creation_tokens", "cache_write_short_tokens", "cache_write_long_tokens", "cache_write_unclassified_tokens", "reasoning_tokens",
	}).AddRow(now, int64(10), int64(9), int64(1), int64(100), int64(200), int64(300), "72.50000000", 27, 18, 2, 7, 9, 13))

	mock.ExpectQuery("models").WillReturnRows(sqlmock.NewRows([]string{
		"model", "request_count", "total_tokens", "total_cost",
	}).AddRow("gpt-4o", int64(6), int64(180), "62.25000000"))

	mock.ExpectQuery("channels").WillReturnRows(sqlmock.NewRows([]string{
		"channel_id", "channel_name", "request_count", "success_rate", "avg_latency_ms", "avg_ttft_ms",
	}).AddRow(int64(3), "主力渠道", int64(8), 0.875, 100.0, 45.3).
		AddRow(int64(4), "无首字样本", int64(1), 1.0, 95.0, nil).
		AddRow(int64(5), "首字耗时为零", int64(1), 1.0, 42.0, 0.0))

	mock.ExpectQuery("errors").WillReturnRows(sqlmock.NewRows([]string{
		"error_type", "count",
	}).AddRow("timeout", int64(2)))

	stats, err := repo.Stats(context.Background(), form.DashboardQuery{}, nil)
	if err != nil {
		t.Fatalf("Stats 返回错误: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("SQL 期望未满足: %v", err)
	}

	if stats.Range != "today" {
		t.Fatalf("Range = %s, 期望 today", stats.Range)
	}
	if stats.Overview.Currency != model.CurrencyCNY {
		t.Fatalf("币种 = %s, 期望 CNY", stats.Overview.Currency)
	}
	requireMoney(t, stats.Overview.TotalCost, "72.5")
	if stats.Overview.AvgTTFTMs != 30.2 || stats.Overview.TTFTSampleCount != 6 {
		t.Fatalf("概览首字耗时 = %v ms，样本数 = %d，期望 30.2 ms、6 个样本", stats.Overview.AvgTTFTMs, stats.Overview.TTFTSampleCount)
	}
	if len(stats.Trend) != 1 {
		t.Fatalf("趋势点数 = %d, 期望 1", len(stats.Trend))
	}
	requireMoney(t, stats.Trend[0].TotalCost, "72.5")
	wantDetails := model.DashboardTokenDetails{CachedInputTokens: 27, CacheCreationTokens: 18,
		CacheWriteShortTokens: 2, CacheWriteLongTokens: 7, CacheWriteUnclassifiedTokens: 9, ReasoningTokens: 13}
	if stats.Overview.DashboardTokenDetails != wantDetails || stats.Trend[0].DashboardTokenDetails != wantDetails {
		t.Fatalf("token details not mapped: overview=%+v trend=%+v", stats.Overview.DashboardTokenDetails, stats.Trend[0].DashboardTokenDetails)
	}
	if len(stats.TopModels) != 1 {
		t.Fatalf("模型排行数 = %d, 期望 1", len(stats.TopModels))
	}
	requireMoney(t, stats.TopModels[0].TotalCost, "62.25")
	if len(stats.TopChannels) != 3 || stats.TopChannels[0].ChannelName == nil || *stats.TopChannels[0].ChannelName != "主力渠道" {
		t.Fatalf("渠道排行 = %+v, 期望包含主力渠道", stats.TopChannels)
	}
	measured, missing, zero := stats.TopChannels[0], stats.TopChannels[1], stats.TopChannels[2]
	if measured.AvgLatencyMs != 100 || measured.AvgTTFTMs == nil || *measured.AvgTTFTMs != 45.3 {
		t.Fatalf("主力渠道 = %+v，期望平均延迟 100 ms、平均首字耗时 45.3 ms", measured)
	}
	if missing.AvgTTFTMs != nil {
		t.Fatalf("无首字样本的渠道平均首字耗时 = %v，期望 nil", *missing.AvgTTFTMs)
	}
	if zero.AvgTTFTMs == nil || *zero.AvgTTFTMs != 0 {
		t.Fatalf("零耗时渠道 = %+v，期望平均首字耗时 0 ms", zero)
	}
	if len(stats.TopErrors) != 1 || stats.TopErrors[0].ErrorType != "timeout" {
		t.Fatalf("错误排行 = %+v, 期望 timeout", stats.TopErrors)
	}
}

func TestDashboardRepoStatsQueryError(t *testing.T) {
	repo, mock := newDashboardTestRepo(t)

	mock.ExpectQuery("overview").WillReturnRows(sqlmock.NewRows([]string{
		"request_count", "success_count", "error_count", "success_rate",
		"input_tokens", "output_tokens", "total_tokens", "total_cost",
		"avg_latency_ms", "avg_ttft_ms", "ttft_sample_count",
	}).AddRow(int64(0), int64(0), int64(0), 0.0, int64(0), int64(0), int64(0), "0", 0.0, 0.0, int64(0)))
	mock.ExpectQuery("trend").WillReturnError(errors.New("查询趋势失败"))

	stats, err := repo.Stats(context.Background(), form.DashboardQuery{Range: "7d"}, nil)
	if err == nil {
		t.Fatal("期望返回错误, 实际为 nil")
	}
	if stats != nil {
		t.Fatalf("stats = %+v, 期望 nil", stats)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("SQL 期望未满足: %v", err)
	}
}

func TestDashboardRepoStatsScopeUser(t *testing.T) {
	repo, mock := newDashboardTestRepo(t)
	userID := int64(42)

	// 用户范围查询应在每个聚合 SQL 中带上 user_id 过滤参数
	mock.ExpectQuery("overview").WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), userID).WillReturnRows(sqlmock.NewRows([]string{
		"request_count", "success_count", "error_count", "success_rate",
		"input_tokens", "output_tokens", "total_tokens", "total_cost",
		"avg_latency_ms", "avg_ttft_ms", "ttft_sample_count",
	}).AddRow(int64(1), int64(1), int64(0), 1.0, int64(10), int64(20), int64(30), "7.20000000", 88.0, 0.0, int64(0)))
	mock.ExpectQuery("trend").WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), userID).WillReturnRows(sqlmock.NewRows([]string{
		"bucket_start", "request_count", "success_count", "error_count",
		"input_tokens", "output_tokens", "total_tokens", "total_cost",
	}))
	mock.ExpectQuery("models").WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), userID).WillReturnRows(sqlmock.NewRows([]string{
		"model", "request_count", "total_tokens", "total_cost",
	}))
	// 非管理员不查询渠道排行（渠道属于上游资源，不对普通用户暴露）
	mock.ExpectQuery("errors").WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), userID).WillReturnRows(sqlmock.NewRows([]string{
		"error_type", "count",
	}))

	stats, err := repo.Stats(context.Background(), form.DashboardQuery{Range: "30d"}, &userID)
	if err != nil {
		t.Fatalf("Stats 返回错误: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("SQL 期望未满足: %v", err)
	}
	if stats.Overview.Currency != model.CurrencyCNY {
		t.Fatalf("币种 = %s, 期望 CNY", stats.Overview.Currency)
	}
	requireMoney(t, stats.Overview.TotalCost, "7.2")
	if stats.Overview.AvgTTFTMs != 0 || stats.Overview.TTFTSampleCount != 0 {
		t.Fatalf("无首字样本的概览 = %+v，期望首字耗时与样本数均为零", stats.Overview)
	}
	if len(stats.TopChannels) != 0 {
		t.Fatalf("渠道排行 = %+v, 期望普通用户为空", stats.TopChannels)
	}
}
