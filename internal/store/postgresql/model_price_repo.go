package postgresql

import (
	"context"
	"database/sql"
	"errors"

	"gorm.io/gorm"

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
	UpdateStatus(ctx context.Context, id int64, status string, expected ...*model.PricePlanState) error
	// Delete 删除尚无有效绑定的价格方案
	Delete(ctx context.Context, id int64, expected ...*model.PricePlanState) error
	// ListBoundModels 查询绑定到指定价格方案的全部「渠道 × 模型」明细
	ListBoundModels(ctx context.Context, priceID int64, includeInherited ...bool) ([]model.PriceBoundModelEntry, error)
}

type modelPriceRepo struct {
	db *gorm.DB
}

// NewModelPriceRepo 创建价格方案仓储
func NewModelPriceRepo(db *gorm.DB) ModelPriceRepo {
	return &modelPriceRepo{db: db}
}

func (r *modelPriceRepo) Create(ctx context.Context, p *model.ModelPrice) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := preparePlan(tx, p); err != nil {
			return err
		}
		if err := tx.Create(p).Error; err != nil {
			return err
		}
		return writePlanDetails(tx, p)
	})
}

func livePriceBindings(db *gorm.DB) *gorm.DB {
	return db.Model(&model.ModelPriceBinding{}).
		Joins("JOIN models ON models.id = model_price_bindings.model_id AND models.deleted_at IS NULL").
		Joins("JOIN channels ON channels.id = models.channel_id AND channels.deleted_at IS NULL")
}

func (r *modelPriceRepo) List(ctx context.Context) ([]model.ModelPriceWithCount, error) {
	rows := []model.ModelPriceWithCount{}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bindings := livePriceBindings(tx).Select("model_price_bindings.id, model_price_bindings.model_price_id")
		if err := tx.Model(&model.ModelPrice{}).Select("model_prices.*, COUNT(DISTINCT b.id) AS bound_count").
			Where(priceAnchor).Joins("LEFT JOIN (?) b ON b.model_price_id = model_prices.id", bindings).
			Group("model_prices.id").Order("model_prices.id DESC").Scan(&rows).Error; err != nil {
			return err
		}
		var all []struct {
			Name string
			model.PriceRule
		}
		if err := tx.Table("model_prices").Order("name,tier_min_input_tokens,service_mode").Find(&all).Error; err != nil {
			return err
		}
		byName := map[string][]model.PriceRule{}
		for _, row := range all {
			byName[row.Name] = append(byName[row.Name], row.PriceRule)
		}
		for i := range rows {
			rows[i].Rules = byName[rows[i].Name]
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return rows, err
}

func (r *modelPriceRepo) GetByID(ctx context.Context, id int64) (*model.ModelPrice, error) {
	var p model.ModelPrice
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where(priceAnchor).Take(&p, id).Error; err != nil {
			return err
		}
		var err error
		p.Rules, err = planRules(tx, p.Name)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *modelPriceRepo) GetByName(ctx context.Context, name string) (*model.ModelPrice, error) {
	p, err := gorm.G[model.ModelPrice](r.db).Where(priceAnchor).Where(priceGroupColumn(r.db, "name")+" = ?", name).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

func (r *modelPriceRepo) Update(ctx context.Context, p *model.ModelPrice) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cur, err := lockPriceAnchor(tx, p.ID)
		if err != nil {
			return err
		}
		if err := checkExpectedPlan(tx, cur, p.Expected); err != nil {
			return err
		}
		if p.Rules == nil {
			if p.Expected != nil || p.Name != cur.Name || p.Status != cur.Status || p.Currency != cur.Currency ||
				!p.InputPrice.Equal(cur.InputPrice.Decimal) || !p.OutputPrice.Equal(cur.OutputPrice.Decimal) ||
				!p.CachedInputPrice.Equal(cur.CachedInputPrice.Decimal) || !p.CacheCreationPrice.Equal(cur.CacheCreationPrice.Decimal) {
				return ErrPriceChanged
			}
			return nil
		}
		if p.Expected == nil {
			return ErrPriceChanged
		}
		if err := preparePlan(tx, p); err != nil {
			return err
		}
		if err := tx.Where(priceGroupColumn(tx, "name")+" = ? AND id <> ?", cur.Name, p.ID).Delete(&model.ModelPrice{}).Error; err != nil {
			return err
		}
		result := tx.Model(cur).Select("name", "input_price", "output_price", "cached_input_price", "cache_creation_price",
			"cache_write_short_price", "cache_write_long_price", "currency", "status", "updated_at").Updates(p)
		if result.Error != nil {
			return result.Error
		}
		return writePlanDetails(tx, p)
	})
}

func (r *modelPriceRepo) UpdateStatus(ctx context.Context, id int64, status string, expected ...*model.PricePlanState) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		p, err := lockPriceAnchor(tx, id)
		if err != nil {
			return err
		}
		if len(expected) > 0 {
			if expected[0] == nil {
				if p.Status == status {
					return nil
				}
				return ErrPriceChanged
			}
			if err := checkExpectedPlan(tx, p, expected[0]); err != nil {
				return err
			}
		}
		return tx.Model(&model.ModelPrice{}).Where(priceGroupColumn(tx, "name")+" = ?", p.Name).Update("status", status).Error
	})
}

// Delete 与绑定使用同一行锁。READ COMMITTED 让锁后的检查能看到刚完成的绑定。
func (r *modelPriceRepo) Delete(ctx context.Context, id int64, expected ...*model.PricePlanState) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		plan, err := lockPriceAnchor(tx, id)
		if err != nil {
			return err
		}
		if len(expected) > 0 {
			if expected[0] == nil {
				return ErrPriceChanged
			}
			if err := checkExpectedPlan(tx, plan, expected[0]); err != nil {
				return err
			}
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
		err = tx.Where(priceGroupColumn(tx, "name")+" = ?", plan.Name).Delete(&model.ModelPrice{}).Error
		if errors.Is(err, gorm.ErrForeignKeyViolated) {
			return ErrPriceInUse
		}
		return err
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

// ListBoundModels 查询绑定到指定价格方案的全部「渠道 × 模型」明细
// 说明：以 model_price_bindings 为主表，GORM 自动追加其 deleted_at IS NULL；
// models / channels 的软删条件写在 JOIN 内。
func (r *modelPriceRepo) ListBoundModels(ctx context.Context, priceID int64, includeInherited ...bool) ([]model.PriceBoundModelEntry, error) {
	rows := []model.PriceBoundModelEntry{}
	direct := " AND routed.id = binding.model_id"
	if len(includeInherited) > 0 && includeInherited[0] {
		direct = ""
	}
	err := r.db.WithContext(ctx).Raw(`SELECT binding.id AS binding_id,routed.id AS model_id,ch.id AS channel_id,ch.name AS channel_name,
        ch.provider AS channel_provider,routed.name AS model_name,routed.upstream_model,routed.status AS model_status,
        ch.status AS channel_status,routed.ratio,CASE WHEN binding.model_id = routed.id THEN 'direct' ELSE 'inherited' END AS price_source`+
		modelPricingFrom+` WHERE routed.deleted_at IS NULL AND binding.model_price_id = ?`+direct+
		` ORDER BY ch.priority DESC,ch.weight DESC,routed.name ASC`, priceID).Scan(&rows).Error
	return rows, err
}
