package postgresql

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/internal/model"
)

type ChannelRepo interface {
	// Create 创建上游渠道
	Create(ctx context.Context, channel *model.Channel) error
	// DeleteSoft 软删除上游渠道
	DeleteSoft(ctx context.Context, id int64) error
	// Update 完整更新渠道信息（常用于管理后台编辑页面整体提交）
	Update(ctx context.Context, channel *model.Channel) error
	OpenCircuit(ctx context.Context, id int64) error
	RecoverCircuits(ctx context.Context, cooldown time.Duration) error
	// GetByID 根据 ID 查询渠道详情
	GetByID(ctx context.Context, id int64) (*model.Channel, error)
	// GetByName 按名称查询未软删的渠道（大小写不敏感），用于判重；不存在返回 (nil, nil)
	GetByName(ctx context.Context, name string) (*model.Channel, error)
	// ListAll 获取所有渠道（包含关闭和熔断的，供管理后台列表展示）
	ListAll(ctx context.Context) ([]model.Channel, error)
	// ListActiveByModel ⚡️核心流量方法：根据请求的模型，捞出所有当前可用的物理渠道（状态为 active）
	ListActiveByModel(ctx context.Context, modelName string) ([]model.Channel, error)
	// ListModelsByChannel 获取指定渠道下可用的模型（渠道 × 模型，来自 models 表）
	ListModelsByChannel(ctx context.Context, channelID int64) ([]model.Model, error)
	// ListModelsByChannelAll 获取指定渠道下全部模型（含 disabled，不含软删），并带出当前价格方案绑定
	ListModelsByChannelAll(ctx context.Context, channelID int64) ([]model.ChannelModelView, error)
	// GetModelByID 根据模型 ID 查询渠道模型记录（软删记录不返回）
	GetModelByID(ctx context.Context, id int64) (*model.Model, error)
	// GetModelByName 按 (channel_id, name) 查询渠道模型记录（软删记录不返回），用于判重
	GetModelByName(ctx context.Context, channelID int64, name string) (*model.Model, error)
	// ResolveModelRoute 在同一快照中读取可用渠道、模型映射、单价及倍率。
	ResolveModelRoute(ctx context.Context, channelID int64, name string) (*model.ModelRoute, error)
	// CreateModel 为渠道新增模型（渠道 × 模型）
	CreateModel(ctx context.Context, m *model.Model) error
	// CreateModelWithBinding 为渠道新增模型，并在同一事务内维护价格方案绑定
	// modelPriceID：nil 或 <=0 时不写入绑定；>0 时绑定到该价格方案
	CreateModelWithBinding(ctx context.Context, m *model.Model, modelPriceID *int64) error
	// UpdateModel 更新模型（整体保存）
	UpdateModel(ctx context.Context, m *model.Model) error
	// UpdateModelWithBinding 更新模型，并在同一事务内维护价格方案绑定
	// modelPriceID：nil=不改绑定；0=解绑；>0=切换到该价格方案
	UpdateModelWithBinding(ctx context.Context, m *model.Model, modelPriceID *int64) error
	// UpdateModelStatus 修改模型状态（active/disabled）
	UpdateModelStatus(ctx context.Context, id int64, status string) error
	// DeleteModelSoft 软删除模型
	DeleteModelSoft(ctx context.Context, id int64) error
	// DeleteModelSoftWithBinding 软删除指定渠道下的模型，并在同一事务内软删其价格方案绑定
	DeleteModelSoftWithBinding(ctx context.Context, channelID, modelID int64) error
	// ListModelChannelRows 查询全部「渠道 × 模型」明细行（JOIN 渠道信息），供模型管理页按逻辑模型名聚合
	ListModelChannelRows(ctx context.Context) ([]model.ModelChannelEntry, error)
	// ListEnabledModels 查询对外可用的逻辑模型名（模型与渠道均 active 且未软删），按名称去重
	ListEnabledModels(ctx context.Context) ([]model.EnabledModelInfo, error)
}

type channelRepo struct {
	db *gorm.DB
}

// NewChannelRepo 创建上游渠道仓储
func NewChannelRepo(db *gorm.DB) ChannelRepo {
	return &channelRepo{db: db}
}

func (r *channelRepo) Create(ctx context.Context, channel *model.Channel) error {
	return gorm.G[model.Channel](r.db).Create(ctx, channel)
}

// DeleteSoft 软删除渠道，并在同一事务内链式软删其名下全部 models 及其价格方案绑定，避免孤儿数据
func (r *channelRepo) DeleteSoft(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 模型写入持有渠道的共享行锁。先删除渠道，再读取已提交的全部子记录。
		if err := tx.Where("id = ?", id).Delete(&model.Channel{}).Error; err != nil {
			return err
		}
		if err := tx.Where("channel_id = ?", id).Delete(&model.Model{}).Error; err != nil {
			return err
		}
		modelIDs := tx.Unscoped().Model(&model.Model{}).Select("id").Where("channel_id = ?", id)
		return tx.Where("model_id IN (?)", modelIDs).Delete(&model.ModelPriceBinding{}).Error
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func (r *channelRepo) Update(ctx context.Context, channel *model.Channel) error {
	result := r.db.WithContext(ctx).Model(channel).Select("*").Omit("id", "created_at", "deleted_at").Updates(channel)
	if result.Error == nil && result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

func (r *channelRepo) OpenCircuit(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Model(&model.Channel{}).
		Where("id = ? AND status = ?", id, model.ChannelStatusActive).
		Updates(map[string]any{"status": model.ChannelStatusCircuitOpen, "circuit_opened_at": gorm.Expr("CURRENT_TIMESTAMP")}).Error
}

func (r *channelRepo) RecoverCircuits(ctx context.Context, cooldown time.Duration) error {
	return r.db.WithContext(ctx).Model(&model.Channel{}).
		Where("status = ? AND COALESCE(circuit_opened_at, updated_at) <= CURRENT_TIMESTAMP - (? * interval '1 millisecond')",
			model.ChannelStatusCircuitOpen, cooldown.Milliseconds()).
		Updates(map[string]any{"status": model.ChannelStatusActive, "circuit_opened_at": nil}).Error
}

func (r *channelRepo) GetByID(ctx context.Context, id int64) (*model.Channel, error) {
	channel, err := gorm.G[model.Channel](r.db).Where("id = ?", id).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &channel, nil
}

func (r *channelRepo) GetByName(ctx context.Context, name string) (*model.Channel, error) {
	channel, err := gorm.G[model.Channel](r.db).Where("lower(name) = lower(?)", name).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &channel, nil
}

func (r *channelRepo) ListAll(ctx context.Context) ([]model.Channel, error) {
	channels, err := gorm.G[model.Channel](r.db).Find(ctx)
	return channels, err
}

// ListActiveByModel 根据模型选出支持该模型的可用渠道
// 模型支持关系由 models 表（渠道 × 模型）行式表达，按对外模型名精确匹配。
func (r *channelRepo) ListActiveByModel(ctx context.Context, modelName string) ([]model.Channel, error) {
	var channels []model.Channel
	err := r.db.WithContext(ctx).
		Model(&model.Channel{}).
		Select("channels.*").
		Joins("JOIN models ON models.channel_id = channels.id AND models.deleted_at IS NULL AND models.status = ?", model.ModelStatusActive).
		Where("channels.status = ?", model.ChannelStatusActive).
		Where("models.name = ?", modelName).
		Order("channels.priority DESC, channels.weight DESC").
		Find(&channels).Error
	if err != nil {
		return nil, err
	}

	// 未登记模型不再回退到全部活跃渠道：兜底透传会让未登记的模型名也能
	// 调用成功，但计价侧按模型名匹配不到价格方案，导致零成本调用。
	// 统一返回空列表，由上层按 model_not_found 拒绝。
	return channels, nil
}

func (r *channelRepo) ListModelsByChannel(ctx context.Context, channelID int64) ([]model.Model, error) {
	models, err := gorm.G[model.Model](r.db).
		Where("channel_id = ? AND status = ?", channelID, model.ModelStatusActive).
		Find(ctx)
	return models, err
}

// ListModelsByChannelAll 获取指定渠道下全部模型（含 disabled，不含软删），
// 并补充当前绑定的 model_price_id / price_name，供渠道管理页展示与编辑预选。
// 说明：分两步查询——模型本体走 GORM Find（保证 capabilities 数组正确解码），绑定信息单独聚合后合并。
func (r *channelRepo) ListModelsByChannelAll(ctx context.Context, channelID int64) ([]model.ChannelModelView, error) {
	models, err := gorm.G[model.Model](r.db).
		Where("channel_id = ?", channelID).
		Order("id ASC").
		Find(ctx)
	if err != nil {
		return nil, err
	}

	views := make([]model.ChannelModelView, 0, len(models))
	if len(models) == 0 {
		return views, nil
	}

	ids := make([]int64, 0, len(models))
	for i := range models {
		ids = append(ids, models[i].ID)
	}

	// 该渠道下全部有效绑定的模型 id → 价格方案
	var binds []struct {
		ModelID      int64   `gorm:"column:model_id"`
		ModelPriceID int64   `gorm:"column:model_price_id"`
		PriceName    *string `gorm:"column:price_name"`
	}
	if err := r.db.WithContext(ctx).
		Table("model_price_bindings AS bindings").
		Select("bindings.model_id AS model_id, bindings.model_price_id AS model_price_id, prices.name AS price_name").
		Joins("LEFT JOIN model_prices prices ON prices.id = bindings.model_price_id").
		Where("bindings.model_id IN ? AND bindings.deleted_at IS NULL", ids).
		Scan(&binds).Error; err != nil {
		return nil, err
	}

	bindByModelID := make(map[int64]*int64, len(binds))
	nameByModelID := make(map[int64]*string, len(binds))
	for _, b := range binds {
		priceID := b.ModelPriceID
		bindByModelID[b.ModelID] = &priceID
		nameByModelID[b.ModelID] = b.PriceName
	}

	for i := range models {
		m := models[i]
		views = append(views, model.ChannelModelView{
			ID:              m.ID,
			ChannelID:       m.ChannelID,
			Name:            m.Name,
			UpstreamModel:   m.UpstreamModel,
			ContextLength:   m.ContextLength,
			MaxOutputTokens: m.MaxOutputTokens,
			Capabilities:    m.Capabilities,
			Status:          m.Status,
			Ratio:           m.Ratio,
			ModelPriceID:    bindByModelID[m.ID],
			PriceName:       nameByModelID[m.ID],
			CreatedAt:       m.CreatedAt,
			UpdatedAt:       m.UpdatedAt,
		})
	}

	return views, nil
}

// GetModelByID 根据模型 ID 查询渠道模型记录
func (r *channelRepo) GetModelByID(ctx context.Context, id int64) (*model.Model, error) {
	m, err := gorm.G[model.Model](r.db).Where("id = ?", id).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// GetModelByName 按 (channel_id, name) 查询渠道模型记录
func (r *channelRepo) GetModelByName(ctx context.Context, channelID int64, name string) (*model.Model, error) {
	m, err := gorm.G[model.Model](r.db).
		Where("channel_id = ? AND name = ?", channelID, name).
		First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// 找到当前渠道的直接绑定，或借用完全同名模型的最新启用方案。
// 没有启用方案时保留失效的绑定，使调用方能区分配置出错与真正的免费模型。
const modelRouteFrom = `FROM models routed
	JOIN channels ch ON ch.id = routed.channel_id AND ch.deleted_at IS NULL AND ch.status = 'active'
	LEFT JOIN model_price_bindings binding ON binding.id = COALESCE(
		(SELECT b.id FROM model_price_bindings b WHERE b.model_id = routed.id AND b.deleted_at IS NULL),
		(SELECT b.id FROM models m
		 JOIN channels owner ON owner.id = m.channel_id AND owner.deleted_at IS NULL
		 JOIN model_price_bindings b ON b.model_id = m.id AND b.deleted_at IS NULL
		 LEFT JOIN model_prices p ON p.id = b.model_price_id
		 WHERE m.name = routed.name AND m.deleted_at IS NULL
		 ORDER BY CASE WHEN p.status = 'active' THEN 0 ELSE 1 END, b.id DESC LIMIT 1)
	)
	LEFT JOIN model_prices price ON price.id = binding.model_price_id
	WHERE routed.status = 'active' AND routed.deleted_at IS NULL`

// ResolveModelRoute 在同一份数据库快照中验证候选渠道并读取映射、倍率和单价。
func (r *channelRepo) ResolveModelRoute(ctx context.Context, channelID int64, name string) (*model.ModelRoute, error) {
	var row struct {
		model.Channel
		model.PriceSnapshot
		UpstreamModel string
		BindingID     *int64
		PriceStatus   *string
	}
	result := r.db.WithContext(ctx).Raw(`
		SELECT ch.*, routed.upstream_model, binding.id AS binding_id, price.status AS price_status,
		       price.input_price, price.output_price, price.cached_input_price, price.cache_creation_price,
		       price.currency, CASE WHEN routed.ratio > 0 THEN routed.ratio ELSE 1 END AS ratio
		`+modelRouteFrom+` AND routed.channel_id = ? AND routed.name = ?`, channelID, name).Scan(&row)
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	route := &model.ModelRoute{Channel: row.Channel, UpstreamModel: row.UpstreamModel}
	if row.BindingID != nil {
		if row.PriceStatus == nil || *row.PriceStatus != model.ModelPriceStatusActive {
			return nil, ErrPriceUnavailable
		}
		route.Price = &row.PriceSnapshot
	}
	return route, nil
}

// CreateModel 为渠道新增模型
func (r *channelRepo) CreateModel(ctx context.Context, m *model.Model) error {
	return r.CreateModelWithBinding(ctx, m, nil)
}

func lockModelChannel(tx *gorm.DB, id int64) error {
	return tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id").Take(&model.Channel{}, id).Error
}

// CreateModelWithBinding 为渠道新增模型，并在同一事务内写入价格方案绑定
func (r *channelRepo) CreateModelWithBinding(ctx context.Context, m *model.Model, modelPriceID *int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockModelChannel(tx, m.ChannelID); err != nil {
			return err
		}
		if err := tx.Create(m).Error; err != nil {
			return err
		}
		return setModelPrice(tx, m.ID, modelPriceID)
	})
}

// UpdateModel 更新模型（整体保存，允许清空价格等可空字段）
func (r *channelRepo) UpdateModel(ctx context.Context, m *model.Model) error {
	return r.UpdateModelWithBinding(ctx, m, nil)
}

// UpdateModelWithBinding 更新模型，并在同一事务内维护价格方案绑定
func (r *channelRepo) UpdateModelWithBinding(ctx context.Context, m *model.Model, modelPriceID *int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockModelChannel(tx, m.ChannelID); err != nil {
			return err
		}
		result := tx.Model(m).Where("channel_id = ?", m.ChannelID).
			Select("*").Omit("id", "channel_id", "created_at", "deleted_at").Updates(m)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return setModelPrice(tx, m.ID, modelPriceID)
	})
}

// 调用方事务已写入并锁定模型。绑定期间共享锁保护方案状态；删价事务先取同一行的排他锁。
func setModelPrice(tx *gorm.DB, modelID int64, priceID *int64) error {
	if priceID == nil {
		return nil
	}
	var current int64
	if err := tx.Model(&model.ModelPriceBinding{}).Where("model_id = ?", modelID).Pluck("model_price_id", &current).Error; err != nil {
		return err
	}
	if *priceID > 0 {
		var plan model.ModelPrice
		err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("status").Take(&plan, *priceID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrPriceUnavailable
		}
		if err != nil {
			return err
		}
		if current != *priceID && plan.Status != model.ModelPriceStatusActive {
			return ErrPriceUnavailable
		}
	}
	if current == *priceID {
		return nil
	}
	if current != 0 {
		if err := tx.Where("model_id = ?", modelID).Delete(&model.ModelPriceBinding{}).Error; err != nil {
			return err
		}
	}
	if *priceID > 0 {
		return tx.Create(&model.ModelPriceBinding{ModelID: modelID, ModelPriceID: *priceID}).Error
	}
	return nil
}

// UpdateModelStatus 修改模型状态
func (r *channelRepo) UpdateModelStatus(ctx context.Context, id int64, status string) error {
	rows, err := gorm.G[model.Model](r.db).Where("id = ?", id).Update(ctx, "status", status)
	if err != nil || rows == 0 {
		return err
	}
	return nil
}

// DeleteModelSoft 软删除模型
func (r *channelRepo) DeleteModelSoft(ctx context.Context, id int64) error {
	rows, err := gorm.G[model.Model](r.db).Where("id = ?", id).Delete(ctx)
	if err != nil || rows == 0 {
		return err
	}
	return nil
}

// DeleteModelSoftWithBinding 软删除指定渠道下的模型，并在同一事务内软删其价格方案绑定
func (r *channelRepo) DeleteModelSoftWithBinding(ctx context.Context, channelID, modelID int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("id = ? AND channel_id = ?", modelID, channelID).Delete(&model.Model{}).Error; err != nil {
			return err
		}
		return tx.Where("model_id = ?", modelID).Delete(&model.ModelPriceBinding{}).Error
	})
}

const routableModelsFrom = modelRouteFrom + ` AND (binding.id IS NULL OR price.status = 'active')`

// ListModelChannelRows 查询全部「渠道 × 模型」明细行（JOIN 渠道信息），供模型管理页按逻辑模型名聚合
// 说明：以 models 为主表，GORM 自动追加 models.deleted_at IS NULL；从表 channels 的软删条件写在 JOIN 内；
// 价格信息通过 LEFT JOIN 绑定表与价格方案表补充 model_price_id / price_name。
func (r *channelRepo) ListModelChannelRows(ctx context.Context) ([]model.ModelChannelEntry, error) {
	var rows []model.ModelChannelEntry
	err := r.db.WithContext(ctx).
		Model(&model.Model{}).
		Select("models.name AS name, models.id AS model_id, models.channel_id AS channel_id, " +
			"channels.name AS channel_name, channels.provider AS channel_provider, channels.status AS channel_status, " +
			"models.upstream_model AS upstream_model, models.status AS status, " +
			"models.id IN (SELECT routed.id " + routableModelsFrom + ") AS routable, " +
			"models.context_length AS context_length, models.max_output_tokens AS max_output_tokens, " +
			"models.capabilities AS capabilities, models.ratio AS ratio, " +
			"bindings.model_price_id AS model_price_id, prices.name AS price_name").
		Joins("JOIN channels ON channels.id = models.channel_id AND channels.deleted_at IS NULL").
		Joins("LEFT JOIN model_price_bindings bindings ON bindings.model_id = models.id AND bindings.deleted_at IS NULL").
		Joins("LEFT JOIN model_prices prices ON prices.id = bindings.model_price_id").
		Order("models.name ASC, channels.priority DESC, channels.weight DESC").
		Scan(&rows).Error
	return rows, err
}

// ListEnabledModels 查询对外可用的逻辑模型名（按名称去重），供数据面 GET /v1/models 使用。
// 只列出至少有一条可用路由的模型，失效或缺失的绑定阻止该渠道转发。
// 说明：按 createdAt 升序取出全部可用「渠道 × 模型」行后在 Go 内按名称去重，
// 首条即该逻辑模型的最早创建时间；避免 MIN(created_at) 聚合结果在不同数据库驱动下类型不一致。
func (r *channelRepo) ListEnabledModels(ctx context.Context) ([]model.EnabledModelInfo, error) {
	rows := make([]model.EnabledModelInfo, 0)
	err := r.db.WithContext(ctx).Raw(`SELECT routed.name, routed.created_at ` + routableModelsFrom + `
		ORDER BY routed.name ASC, routed.created_at ASC`).Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	// 同名模型跨渠道去重：排序后相邻同名只保留首条（created_at 最早）
	deduped := make([]model.EnabledModelInfo, 0, len(rows))
	for _, row := range rows {
		if len(deduped) > 0 && deduped[len(deduped)-1].Name == row.Name {
			continue
		}
		deduped = append(deduped, row)
	}
	return deduped, nil
}
