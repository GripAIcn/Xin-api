package postgresql

import (
	"context"
	"database/sql"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/internal/model"
)

var (
	ErrPriceInUse       = errors.New("price plan is bound to a model")
	ErrPriceUnavailable = errors.New("price plan is missing or disabled")
)

type ModelPriceRepo interface {
	// Create 新增价格方案
	Create(ctx context.Context, p *model.ModelPrice) error
	// List 获取全部价格方案（含所属渠道和模型仍存在的绑定数 bound_count）
	List(ctx context.Context) ([]model.ModelPriceWithCount, error)
	// GetByID 根据 ID 查询价格方案；未找到返回 (nil, nil)
	GetByID(ctx context.Context, id int64) (*model.ModelPrice, error)
	// GetByName 根据名称查询价格方案；未找到返回 (nil, nil)
	GetByName(ctx context.Context, name string) (*model.ModelPrice, error)
	// Update 整体更新价格方案
	Update(ctx context.Context, p *model.ModelPrice) error
	// UpdateStatus 修改价格方案状态（active/disabled）
	UpdateStatus(ctx context.Context, id int64, status string) error
	// Delete 删除尚无有效绑定的价格方案
	Delete(ctx context.Context, id int64) error
	// ListBoundModels 查询绑定到指定价格方案的全部「渠道 × 模型」明细
	ListBoundModels(ctx context.Context, priceID int64) ([]model.PriceBoundModelEntry, error)
}

type modelPriceRepo struct {
	db *gorm.DB
}

// NewModelPriceRepo 创建价格方案仓储
func NewModelPriceRepo(db *gorm.DB) ModelPriceRepo {
	return &modelPriceRepo{db: db}
}

func (r *modelPriceRepo) Create(ctx context.Context, p *model.ModelPrice) error {
	return gorm.G[model.ModelPrice](r.db).Create(ctx, p)
}

func livePriceBindings(db *gorm.DB) *gorm.DB {
	return db.Model(&model.ModelPriceBinding{}).
		Joins("JOIN models ON models.id = model_price_bindings.model_id AND models.deleted_at IS NULL").
		Joins("JOIN channels ON channels.id = models.channel_id AND channels.deleted_at IS NULL")
}

func (r *modelPriceRepo) List(ctx context.Context) ([]model.ModelPriceWithCount, error) {
	var rows []model.ModelPriceWithCount
	bindings := livePriceBindings(r.db).Select("model_price_bindings.id, model_price_bindings.model_price_id")
	err := r.db.WithContext(ctx).
		Model(&model.ModelPrice{}).
		Select("model_prices.id AS id, model_prices.name AS name, model_prices.input_price AS input_price, "+
			"model_prices.output_price AS output_price, model_prices.cached_input_price AS cached_input_price, "+
			"model_prices.cache_creation_price AS cache_creation_price, model_prices.currency AS currency, "+
			"model_prices.status AS status, model_prices.created_at AS created_at, model_prices.updated_at AS updated_at, "+
			"COUNT(b.id) AS bound_count").
		Joins("LEFT JOIN (?) b ON b.model_price_id = model_prices.id", bindings).
		Group("model_prices.id").
		Order("model_prices.id DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return []model.ModelPriceWithCount{}, nil
	}
	return rows, nil
}

func (r *modelPriceRepo) GetByID(ctx context.Context, id int64) (*model.ModelPrice, error) {
	p, err := gorm.G[model.ModelPrice](r.db).Where("id = ?", id).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

func (r *modelPriceRepo) GetByName(ctx context.Context, name string) (*model.ModelPrice, error) {
	p, err := gorm.G[model.ModelPrice](r.db).Where("name = ?", name).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

func (r *modelPriceRepo) Update(ctx context.Context, p *model.ModelPrice) error {
	// Save 的 upsert 会把并发删除的方案重新插入。
	result := r.db.WithContext(ctx).Model(p).
		Select("name", "input_price", "output_price", "cached_input_price", "cache_creation_price", "currency", "status", "updated_at").
		Updates(p)
	if result.Error == nil && result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

func (r *modelPriceRepo) UpdateStatus(ctx context.Context, id int64, status string) error {
	rows, err := gorm.G[model.ModelPrice](r.db).Where("id = ?", id).Update(ctx, "status", status)
	if err == nil && rows == 0 {
		return gorm.ErrRecordNotFound
	}
	return err
}

// Delete 与绑定使用同一行锁。READ COMMITTED 让锁后的检查能看到刚完成的绑定。
func (r *modelPriceRepo) Delete(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var plan model.ModelPrice
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Take(&plan, id).Error; err != nil {
			return err
		}
		var bound int64
		if err := livePriceBindings(tx).Where("model_price_bindings.model_price_id = ?", id).Count(&bound).Error; err != nil {
			return err
		}
		if bound != 0 {
			return ErrPriceInUse
		}
		// Clean only orphaned references; old writers may have bound a valid model since Count.
		owners := tx.Model(&model.Model{}).Select("models.id").
			Joins("JOIN channels ON channels.id = models.channel_id AND channels.deleted_at IS NULL")
		if err := tx.Where("model_price_id = ? AND model_id NOT IN (?)", id, owners).Delete(&model.ModelPriceBinding{}).Error; err != nil {
			return err
		}
		err := tx.Delete(&plan).Error
		if errors.Is(err, gorm.ErrForeignKeyViolated) {
			return ErrPriceInUse
		}
		return err
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

// ListBoundModels 查询绑定到指定价格方案的全部「渠道 × 模型」明细
// 说明：以 model_price_bindings 为主表，GORM 自动追加其 deleted_at IS NULL；
// models / channels 的软删条件写在 JOIN 内。
func (r *modelPriceRepo) ListBoundModels(ctx context.Context, priceID int64) ([]model.PriceBoundModelEntry, error) {
	var rows []model.PriceBoundModelEntry
	err := livePriceBindings(r.db.WithContext(ctx)).
		Select("model_price_bindings.id AS binding_id, models.id AS model_id, models.channel_id AS channel_id, "+
			"channels.name AS channel_name, channels.provider AS channel_provider, models.name AS model_name, "+
			"models.upstream_model AS upstream_model, models.status AS model_status, channels.status AS channel_status, "+
			"models.ratio AS ratio").
		Where("model_price_bindings.model_price_id = ?", priceID).
		Order("channels.priority DESC, channels.weight DESC, models.name ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return []model.PriceBoundModelEntry{}, nil
	}
	return rows, nil
}
