package postgresql

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/config"
	"Xin-api/internal/form"
	"Xin-api/internal/model"
	"Xin-api/pkg/response"
)

type LogRepo interface {
	ReadClosure(context.Context, string) (*model.ClosureDetail, error)
	QueueReview(context.Context, *model.RequestLog, *model.BillingRecord, *model.RequestPayload, *model.SettlementReview) error
	ListReviews(context.Context, string, int64, string) (*model.ReviewPage, error)
	RegisterStatement(context.Context, model.StatementEvidence, int64, string) (int64, error)
	ReviewDecision(context.Context, string, model.ReviewDecision, int64, string, bool) (*model.ReviewPosting, error)
	// Create 写入一条请求日志（用于登录/充值等仅日志场景）
	Create(ctx context.Context, log *model.RequestLog) error
	// CreateWithBilling 先持久化用量快照，再尝试写入日志、扣款和计费流水。
	CreateWithBilling(ctx context.Context, log *model.RequestLog, billing *model.BillingRecord, payload *model.RequestPayload) error
	// CreatePayload 写入请求/响应原文（需先写入对应 request_logs 行）
	CreatePayload(ctx context.Context, payload *model.RequestPayload) error
	// CreateAudit 写入一条控制面审计日志
	CreateAudit(ctx context.Context, audit *model.AuditLog) error
	// List 分页查询日志列表；scopeUserID 非空时强制限定该用户
	List(ctx context.Context, q form.LogListQuery, scopeUserID *int64) (*response.PageData[model.LogListItem], error)
	// ListBilling 分页查询账单流水（消费 billing_records + 充值/退款 request_logs 合并）；scopeUserID 非空时强制限定该用户
	ListBilling(ctx context.Context, q form.BillingLogQuery, scopeUserID *int64) (*response.PageData[model.BillingLogItem], error)
	// GetByID 查询日志详情（含渠道名/用户名与计费明细）；未找到返回 (nil, nil)
	GetByID(ctx context.Context, id int64) (*model.LogDetail, error)
}

type logRepo struct {
	db      *gorm.DB
	backup  *SettlementBackup
	periods config.BillingPeriods
}

// NewLogRepo 创建日志仓储
func NewLogRepo(db *gorm.DB, backup *SettlementBackup) LogRepo {
	return NewLogRepoWithBillingPeriods(db, backup, nil)
}

func NewLogRepoWithBillingPeriods(db *gorm.DB, backup *SettlementBackup, periods config.BillingPeriods) LogRepo {
	return &logRepo{db: db, backup: backup, periods: periods}
}

func (r *logRepo) Create(ctx context.Context, log *model.RequestLog) error {
	return onRequestLedger(ctx, r.db, func(tx *gorm.DB) error { return tx.Create(log).Error })
}

func (r *logRepo) CreatePayload(ctx context.Context, payload *model.RequestPayload) error {
	return onRequestLedger(ctx, r.db, func(tx *gorm.DB) error {
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "request_id"}, {Name: "created_at"}},
			DoNothing: true,
		}).Create(payload).Error
	})
}

func (r *logRepo) CreateAudit(ctx context.Context, audit *model.AuditLog) error {
	return r.db.WithContext(ctx).Create(audit).Error
}

// List 分页查询日志列表
func (r *logRepo) List(ctx context.Context, q form.LogListQuery, scopeUserID *int64) (*response.PageData[model.LogListItem], error) {
	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	// 不过滤 deleted_at，保证软删父表也不丢失日志行
	base := r.db.WithContext(ctx).
		Model(&model.RequestLog{}).
		Joins("LEFT JOIN channels ON channels.id = request_logs.channel_id").
		Joins("LEFT JOIN users ON users.id = request_logs.user_id")

	// 用户范围：scopeUserID 优先于入参 user_id
	if scopeUserID != nil {
		base = base.Where("request_logs.user_id = ?", *scopeUserID)
	} else if q.UserID != nil {
		base = base.Where("request_logs.user_id = ?", *q.UserID)
	}
	if q.LogType != "" {
		base = base.Where("request_logs.log_type = ?", q.LogType)
	}
	if q.Model != "" {
		base = base.Where("request_logs.model = ?", q.Model)
	}
	if q.ChannelID != nil {
		base = base.Where("request_logs.channel_id = ?", *q.ChannelID)
	}
	if q.APIKeyID != nil {
		base = base.Where("request_logs.api_key_id = ?", *q.APIKeyID)
	}
	if q.RequestID != "" {
		base = base.Where("request_logs.request_id = ?", q.RequestID)
	}
	if q.UpstreamReqID != "" {
		base = base.Where("request_logs.upstream_req_id = ?", q.UpstreamReqID)
	}
	if q.Provider != "" {
		base = base.Where("request_logs.provider = ?", q.Provider)
	}
	if q.Protocol != "" {
		base = base.Where("request_logs.protocol = ?", q.Protocol)
	}
	if q.IsStream != nil {
		base = base.Where("request_logs.is_stream = ?", *q.IsStream)
	}
	if q.Status != "" {
		base = base.Where("request_logs.status = ?", q.Status)
	}
	if start := parseTimeParam(q.StartTime); start != nil {
		base = base.Where("request_logs.created_at >= ?", *start)
	}
	if end := parseTimeParam(q.EndTime); end != nil {
		base = base.Where("request_logs.created_at <= ?", *end)
	}

	var total int64
	if err := base.Count(&total).Error; err != nil {
		return nil, err
	}

	var rows []model.LogListItem
	err := base.
		Select("request_logs.id AS id, request_logs.request_id AS request_id, " +
			"request_logs.upstream_req_id AS upstream_req_id, request_logs.log_type AS log_type, " +
			"request_logs.status AS status, request_logs.model AS model, request_logs.channel_id AS channel_id, " +
			"channels.name AS channel_name, request_logs.api_key_id AS api_key_id, request_logs.user_id AS user_id, " +
			"users.username AS user_name, request_logs.input_tokens AS input_tokens, " +
			"request_logs.output_tokens AS output_tokens, request_logs.total_tokens AS total_tokens, " +
			"request_logs.cached_input_tokens, request_logs.cache_creation_tokens, " +
			"request_logs.cache_write_short_tokens, request_logs.cache_write_long_tokens, " +
			"request_logs.cache_write_unclassified_tokens, request_logs.reasoning_tokens, " +
			"request_logs.total_cost AS total_cost, request_logs.currency AS currency, " +
			"request_logs.latency_ms AS latency_ms, request_logs.created_at AS created_at").
		Order("request_logs.created_at DESC").
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []model.LogListItem{}
	}

	return &response.PageData[model.LogListItem]{
		List:     rows,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// ListBilling 分页查询账单流水：将「消费」（billing_records）与「充值/退款」（request_logs）
// 在 SQL 层用 UNION ALL 合并为统一流水行，外层按 created_at 倒序分页；COUNT 对同一子查询。
// 全程只读，不改任何表结构（total_tokens 为生成列，仅 SELECT 读取）。
func (r *logRepo) ListBilling(ctx context.Context, q form.BillingLogQuery, scopeUserID *int64) (*response.PageData[model.BillingLogItem], error) {
	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	// 用户范围：scopeUserID（普通用户强制本人）优先于入参 user_id
	scope := scopeUserID
	if scope == nil {
		scope = q.UserID
	}
	start := parseTimeParam(q.StartTime)
	end := parseTimeParam(q.EndTime)

	// 按 source 决定参与合并的分支：consumption 仅消费；recharge/refund 仅入账；缺省两分支并存
	includeConsumption := q.Source != model.BillingSourceRecharge && q.Source != model.BillingSourceRefund
	includeEntry := q.Source != model.BillingSourceConsumption

	selects := make([]string, 0, 2)
	args := make([]any, 0, 12)

	if includeConsumption {
		conds := make([]string, 0, 5)
		if scope != nil {
			conds = append(conds, "b.user_id = ?")
			args = append(args, *scope)
		}
		if q.Model != "" {
			conds = append(conds, "b.model = ?")
			args = append(args, q.Model)
		}
		if q.RequestID != "" {
			conds = append(conds, "b.request_id = ?")
			args = append(args, q.RequestID)
		}
		if start != nil {
			conds = append(conds, "b.created_at >= ?")
			args = append(args, *start)
		}
		if end != nil {
			conds = append(conds, "b.created_at <= ?")
			args = append(args, *end)
		}
		where := ""
		if len(conds) > 0 {
			where = " WHERE " + strings.Join(conds, " AND ")
		}
		selects = append(selects, billingConsumptionSelect+where)
	}

	if includeEntry {
		// 入账分支固定只取充值/退款；source 精确时收窄到单类型
		conds := make([]string, 0, 6)
		switch q.Source {
		case model.BillingSourceRecharge:
			conds = append(conds, "r.log_type = 'recharge'")
		case model.BillingSourceRefund:
			conds = append(conds, "r.log_type = 'refund'")
		default:
			conds = append(conds, "r.log_type IN ('recharge', 'refund')")
		}
		if scope != nil {
			conds = append(conds, "r.user_id = ?")
			args = append(args, *scope)
		}
		if q.Model != "" {
			conds = append(conds, "r.model = ?")
			args = append(args, q.Model)
		}
		if q.RequestID != "" {
			conds = append(conds, "r.request_id = ?")
			args = append(args, q.RequestID)
		}
		if start != nil {
			conds = append(conds, "r.created_at >= ?")
			args = append(args, *start)
		}
		if end != nil {
			conds = append(conds, "r.created_at <= ?")
			args = append(args, *end)
		}
		selects = append(selects, billingEntrySelect+" WHERE "+strings.Join(conds, " AND "))
	}

	union := strings.Join(selects, " UNION ALL ")

	var total int64
	if err := r.db.WithContext(ctx).
		Raw("SELECT COUNT(*) FROM ("+union+") t", args...).
		Scan(&total).Error; err != nil {
		return nil, err
	}

	listArgs := make([]any, 0, len(args)+2)
	listArgs = append(listArgs, args...)
	listArgs = append(listArgs, pageSize, (page-1)*pageSize)

	var rows []model.BillingLogItem
	if err := r.db.WithContext(ctx).
		Raw("SELECT * FROM ("+union+") t ORDER BY created_at DESC LIMIT ? OFFSET ?", listArgs...).
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		row := &rows[i]
		if row.Source == model.BillingSourceConsumption {
			row.Explain(row.EvidenceLogID != nil, row.EvidenceProvider, row.EvidenceMode, row.EvidenceSummary)
		}
	}
	if rows == nil {
		rows = []model.BillingLogItem{}
	}

	return &response.PageData[model.BillingLogItem]{
		List:     rows,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

// GetByID 查询日志详情
func (r *logRepo) GetByID(ctx context.Context, id int64) (*model.LogDetail, error) {
	var detail *model.LogDetail
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if expected := r.backup.LedgerID(); expected != "" {
			if _, err := lockSettlementLedger(tx, expected); err != nil {
				return err
			}
		}
		var err error
		detail, err = (&logRepo{db: tx}).getLogDetail(ctx, id)
		return err
	})
	return detail, err
}

func (r *logRepo) getLogDetail(ctx context.Context, id int64) (*model.LogDetail, error) {
	var log model.RequestLog
	if err := r.db.WithContext(ctx).First(&log, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}

	detail := &model.LogDetail{
		RequestedMode: log.RequestedMode, ReportedMode: log.ReportedMode,
		LogListItem: model.LogListItem{
			ID:            log.ID,
			RequestID:     log.RequestID,
			UpstreamReqID: log.UpstreamReqID,
			LogType:       log.LogType,
			Status:        log.Status,
			Model:         log.Model,
			ChannelID:     log.ChannelID,
			APIKeyID:      log.APIKeyID,
			UserID:        log.UserID,
			InputTokens:   log.InputTokens,
			OutputTokens:  log.OutputTokens,
			TotalTokens:   log.TotalTokens,
			TotalCost:     log.TotalCost,
			Currency:      log.Currency,
			LatencyMs:     log.LatencyMs,
			CreatedAt:     log.CreatedAt,

			CachedInputTokens:            log.CachedInputTokens,
			CacheCreationTokens:          log.CacheCreationTokens,
			CacheWriteShortTokens:        log.CacheWriteShortTokens,
			CacheWriteLongTokens:         log.CacheWriteLongTokens,
			CacheWriteUnclassifiedTokens: log.CacheWriteUnclassifiedTokens,
			ReasoningTokens:              log.ReasoningTokens,
		},
		UpstreamModel: log.UpstreamModel,
		Provider:      log.Provider,
		Protocol:      log.Protocol,
		StatusCode:    log.StatusCode,
		FinishReason:  log.FinishReason,
		IsStream:      log.IsStream,
		IsCancelled:   log.IsCancelled,
		CancelledBy:   log.CancelledBy,
		RetryCount:    log.RetryCount,
		RetryChannels: []int64(log.RetryChannels),
		UsageSource:   log.UsageSource,
		RouteStrategy: log.RouteStrategy,
		RouteWeight:   log.RouteWeight,
		TTFTMs:        log.TTFTMs,
		GenerationMs:  log.GenerationMs,
		ErrorStage:    log.ErrorStage,
		ErrorType:     log.ErrorType,
		ErrorCode:     log.ErrorCode,
		ErrorMessage:  log.ErrorMessage,
		ClientIP:      log.ClientIP,
		GatewayNode:   log.GatewayNode,
		StartedAt:     log.StartedAt,
		CompletedAt:   log.CompletedAt,
	}

	// 补全渠道名 / 用户名（缺失保持 nil）
	type nameRow struct {
		ChannelName *string `gorm:"column:channel_name"`
		UserName    *string `gorm:"column:user_name"`
	}
	var nr nameRow
	if err := r.db.WithContext(ctx).
		Model(&model.RequestLog{}).
		Select("channels.name AS channel_name, users.username AS user_name").
		Joins("LEFT JOIN channels ON channels.id = request_logs.channel_id").
		Joins("LEFT JOIN users ON users.id = request_logs.user_id").
		Where("request_logs.id = ?", id).
		Scan(&nr).Error; err != nil {
		return nil, err
	}
	detail.ChannelName = nr.ChannelName
	detail.UserName = nr.UserName

	// 计费明细（缺失不报错）
	var b model.BillingRecord
	if err := r.db.WithContext(ctx).Where("request_id = ?", log.RequestID).First(&b).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if log.LogType == model.LogTypeConsumption {
				var pending int64
				err := r.db.WithContext(ctx).Model(&model.PendingSettlement{}).Where("request_id=? AND last_error=? AND ledger_id=(SELECT ledger_id FROM settlement_ledgers WHERE slot=1)", log.RequestID, awaitingReview).Count(&pending).Error
				if err != nil {
					return nil, err
				}
				detail.AwaitingReconciliation = pending != 0
			}
			return detail, nil
		}
		return nil, err
	}
	detail.Billing = toBillingDetail(&b)
	var audit struct{ Summary, ChargedItems, PlatformItems *string }
	if b.ReconciliationResult != nil {
		err := r.db.WithContext(ctx).Table("audit_logs").Select("after->>'summary' AS summary, after->>'charged_items' AS charged_items, after->>'platform_items' AS platform_items").Where("target_type='billing_request' AND action='reconciliation_closed' AND result='success' AND target_id=?", b.RequestID).Scan(&audit).Error
		if err != nil {
			return nil, err
		}
	}
	detail.Billing.ChargedItems, detail.Billing.PlatformItems = audit.ChargedItems, audit.PlatformItems
	detail.Billing.Explain(true, log.Provider, log.ReportedMode, audit.Summary)

	return detail, nil
}

// toBillingDetail 将计费流水映射为对外计费明细视图
func toBillingDetail(b *model.BillingRecord) *model.BillingDetail {
	priceText := func(p *model.Money) *string {
		if p == nil {
			return nil
		}
		text := p.String()
		return &text
	}
	return &model.BillingDetail{
		BillingBreakdown: model.BillingBreakdown{BillingMode: b.BillingMode, ReconciliationResult: b.ReconciliationResult,
			CacheWriteShortTokens: b.CacheWriteShortTokens, CacheWriteLongTokens: b.CacheWriteLongTokens,
			CacheWriteUnclassifiedTokens: b.CacheWriteUnclassifiedTokens, CacheWriteShortPrice: priceText(b.CacheWriteShortPrice),
			CacheWriteLongPrice: priceText(b.CacheWriteLongPrice), InputPriceExact: b.InputPrice.String(),
			OutputPriceExact: b.OutputPrice.String(), CachedInputPriceExact: b.CachedInputPrice.String()},
		ID:                  b.ID,
		RequestID:           b.RequestID,
		Model:               b.Model,
		ChannelID:           b.ChannelID,
		InputTokens:         b.InputTokens,
		OutputTokens:        b.OutputTokens,
		TotalTokens:         b.TotalTokens,
		CachedInputTokens:   b.CachedInputTokens,
		CacheCreationTokens: b.CacheCreationTokens,
		Price: model.PriceSnapshot{
			InputPrice:         b.InputPrice,
			OutputPrice:        b.OutputPrice,
			CachedInputPrice:   b.CachedInputPrice,
			CacheCreationPrice: b.CacheCreationPrice,
			Ratio:              b.Ratio,
			Currency:           b.Currency,
		},
		InputCost:         b.InputCost,
		OutputCost:        b.OutputCost,
		CachedInputCost:   b.CachedInputCost,
		CacheCreationCost: b.CacheCreationCost,
		TotalCost:         b.TotalCost,
		SettleCurrency:    b.SettleCurrency,
		SettleCost:        b.SettleCost,
		ExchangeRate:      b.ExchangeRate,
		BalanceBefore:     b.BalanceBefore,
		BalanceAfter:      b.BalanceAfter,
		Status:            b.Status,
		CreatedAt:         b.CreatedAt,
	}
}

// billingConsumptionSelect 账单「消费」分支（来源 billing_records，出账）。
// 列别名必须在第一个 SELECT 中显式命名（UNION 的列名取第一分支），且与 BillingLogItem 的
// gorm column 名一一对应；amount 取负（-total_cost）表示资金减少。
const billingConsumptionSelect = `SELECT
	'consumption' AS source,
	b.id AS id,
	b.request_id AS request_id,
	b.user_id AS user_id,
	u.username AS user_name,
	b.model AS model,
	b.currency AS currency,
	b.settle_currency AS settle_currency,
	b.settle_cost AS settle_cost,
	b.exchange_rate AS exchange_rate,
	(-1) * b.total_cost AS amount,
	b.balance_before AS balance_before,
	b.balance_after AS balance_after,
	b.status AS status,
	b.input_tokens AS input_tokens,
	b.output_tokens AS output_tokens,
	b.total_tokens AS total_tokens,
	b.cached_input_tokens AS cached_input_tokens,
	b.cache_creation_tokens AS cache_creation_tokens,
	b.input_price AS input_price,
	b.output_price AS output_price,
	b.cached_input_price AS cached_input_price,
	b.cache_creation_price AS cache_creation_price,
	b.ratio AS ratio,
	b.input_cost AS input_cost,
	b.output_cost AS output_cost,
	b.cached_input_cost AS cached_input_cost,
	b.cache_creation_cost AS cache_creation_cost,
	b.billing_mode AS billing_mode,
	b.reconciliation_result AS reconciliation_result,
	b.cache_write_short_tokens AS cache_write_short_tokens,
	b.cache_write_long_tokens AS cache_write_long_tokens,
	b.cache_write_unclassified_tokens AS cache_write_unclassified_tokens,
	b.input_price::text AS input_price_exact,
	b.output_price::text AS output_price_exact,
	b.cached_input_price::text AS cached_input_price_exact,
	b.cache_write_short_price::text AS cache_write_short_price,
	b.cache_write_long_price::text AS cache_write_long_price,
	l.id AS evidence_log_id,
	l.provider AS evidence_provider,
	l.reported_mode AS evidence_mode,
	a.after->>'summary' AS evidence_summary,
	a.after->>'charged_items' AS charged_items,
	a.after->>'platform_items' AS platform_items,
	b.created_at AS created_at
FROM billing_records b
LEFT JOIN request_logs l ON l.request_id=b.request_id AND l.user_id=b.user_id
LEFT JOIN audit_logs a ON b.reconciliation_result IS NOT NULL AND a.target_id=b.request_id AND a.target_type='billing_request' AND a.action='reconciliation_closed' AND a.result='success'
LEFT JOIN users u ON u.id = b.user_id`

// billingEntrySelect 账单「充值 / 退款」分支（来源 request_logs，入账）。
// 金额为正；request_logs 无余额快照与计价列，故 balance_* 取 NULL::numeric，
// tokens 取 0::bigint、单价与成本取 0::numeric、ratio 取 1::numeric（保持 UNION 各列类型一致）。
// 调用方需自行拼接 WHERE（其中必须包含 r.log_type 过滤）。
const billingEntrySelect = `SELECT
	r.log_type AS source,
	r.id AS id,
	r.request_id AS request_id,
	r.user_id AS user_id,
	u.username AS user_name,
	r.model AS model,
	r.currency AS currency,
	'CNY' AS settle_currency,
	r.total_cost AS settle_cost,
	1::numeric AS exchange_rate,
	r.total_cost AS amount,
	NULL::numeric AS balance_before,
	NULL::numeric AS balance_after,
	r.status AS status,
	0::bigint AS input_tokens,
	0::bigint AS output_tokens,
	0::bigint AS total_tokens,
	0::bigint AS cached_input_tokens,
	0::bigint AS cache_creation_tokens,
	0::numeric AS input_price,
	0::numeric AS output_price,
	0::numeric AS cached_input_price,
	0::numeric AS cache_creation_price,
	1::numeric AS ratio,
	0::numeric AS input_cost,
	0::numeric AS output_cost,
	0::numeric AS cached_input_cost,
	0::numeric AS cache_creation_cost,
	NULL::text AS billing_mode,
	NULL::text AS reconciliation_result,
	NULL::bigint AS cache_write_short_tokens,
	NULL::bigint AS cache_write_long_tokens,
	NULL::bigint AS cache_write_unclassified_tokens,
	NULL::text AS input_price_exact,
	NULL::text AS output_price_exact,
	NULL::text AS cached_input_price_exact,
	NULL::text AS cache_write_short_price,
	NULL::text AS cache_write_long_price,
	NULL::bigint AS evidence_log_id,
	NULL::text AS evidence_provider,
	NULL::text AS evidence_mode,
	NULL::text AS evidence_summary,
	NULL::text AS charged_items,
	NULL::text AS platform_items,
	r.created_at AS created_at
FROM request_logs r
LEFT JOIN users u ON u.id = r.user_id`

// parseTimeParam 依次尝试多种时间布局，解析失败返回 nil（忽略该条件）
func parseTimeParam(s *string) *time.Time {
	if s == nil || *s == "" {
		return nil
	}
	layouts := []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, *s); err == nil {
			return &t
		}
	}
	return nil
}
