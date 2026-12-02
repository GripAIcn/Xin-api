package postgresql

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"Xin-api/internal/model"
)

type UserRepo interface {
	// Create 新增用户（返回 user_id）
	Create(ctx context.Context, user *model.User) error
	// UpdatePassword 修改密码（通过 user_id）
	UpdatePassword(ctx context.Context, userID uint, newPasswordHash string) error
	// SetMustChangePassword 设置/清除「登录后必须修改密码」标记
	SetMustChangePassword(ctx context.Context, userID uint, must bool) error
	// GetIdByUsername 根据用户名查询用户（用于登录验证）
	GetIdByUsername(ctx context.Context, username string) (*model.User, error)
	// GetByID 根据主键查询用户详情
	GetByID(ctx context.Context, id uint) (*model.User, error)
	// GetByEmail 根据邮箱查询用户
	GetByEmail(ctx context.Context, email string) (*model.User, error)
	// ListAll 获取全部用户列表
	ListAll(ctx context.Context) ([]model.User, error)
	// UpdateProfile 更新用户资料（仅更新提供的邮箱与手机号）
	UpdateProfile(ctx context.Context, id uint, email *string, phone *string) error
	// UpdateStatus 更新用户状态
	UpdateStatus(ctx context.Context, id uint, status string) error
	// RechargeBalance 同一事务写入充值流水并增加余额，重复操作返回当前用户。
	RechargeBalance(ctx context.Context, id int64, recharge Recharge) (*model.User, error)
	RechargeStatus(ctx context.Context, id int64, operationID string) (*model.RechargeStatus, error)
}

type userRepo struct {
	db *gorm.DB
}

func (r *userRepo) RechargeStatus(ctx context.Context, id int64, operationID string) (*model.RechargeStatus, error) {
	var status model.RechargeStatus
	err := r.db.WithContext(ctx).Model(&model.User{}).
		Select(`users.balance, (SELECT total_cost FROM request_logs
			WHERE user_id = users.id AND recharge_operation_id = ? AND log_type = ? AND status = ?) AS amount`,
			operationID, model.LogTypeRecharge, model.LogStatusSuccess).
		Where("users.id = ?", id).Take(&status).Error
	status.Posted = status.Amount != nil
	return &status, err
}

// NewUserRepo 创建用户仓储
func NewUserRepo(db *gorm.DB) UserRepo {
	return &userRepo{db: db}
}

func (r *userRepo) Create(ctx context.Context, user *model.User) error {
	return gorm.G[model.User](r.db).Create(ctx, user)
}

func (r *userRepo) UpdatePassword(ctx context.Context, userID uint, newPasswordHash string) error {
	rows, err := gorm.G[model.User](r.db).Where("id = ?", userID).Update(ctx, "password", newPasswordHash)
	if err != nil || rows == 0 {
		return err
	}
	return nil
}

func (r *userRepo) SetMustChangePassword(ctx context.Context, userID uint, must bool) error {
	_, err := gorm.G[model.User](r.db).Where("id = ?", userID).Update(ctx, "must_change_password", must)
	return err
}

func (r *userRepo) GetIdByUsername(ctx context.Context, username string) (*model.User, error) {
	user, err := gorm.G[model.User](r.db).Where("username = ?", username).First(ctx)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		return nil, nil
	}
	return &user, nil
}

func (r *userRepo) GetByID(ctx context.Context, id uint) (*model.User, error) {
	var user model.User
	err := requestRows(ctx, r.db).First(&user, id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &user, nil
}

func (r *userRepo) GetByEmail(ctx context.Context, email string) (*model.User, error) {
	user, err := gorm.G[model.User](r.db).Where("email = ?", email).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &user, nil
}

func (r *userRepo) ListAll(ctx context.Context) ([]model.User, error) {
	users, err := gorm.G[model.User](r.db).Find(ctx)
	return users, err
}

func (r *userRepo) UpdateProfile(ctx context.Context, id uint, email *string, phone *string) error {
	updates := map[string]any{}
	if email != nil {
		updates["email"] = *email
	}
	if phone != nil {
		updates["phone"] = *phone
	}
	if len(updates) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", id).Updates(updates).Error
}

func (r *userRepo) UpdateStatus(ctx context.Context, id uint, status string) error {
	rows, err := gorm.G[model.User](r.db).Where("id = ?", id).Update(ctx, "status", status)
	if err != nil || rows == 0 {
		return err
	}
	return nil
}

// Recharge 描述单笔管理员充值。OperationID 为空时兼容未传操作标识的客户端。
type Recharge struct {
	Amount      model.Money
	RequestID   string
	OperationID *string
	ClientIP    *string
	StartedAt   time.Time
}

var ErrRechargeConflict = errors.New("recharge operation already used with different parameters")

func (r *userRepo) RechargeBalance(ctx context.Context, id int64, recharge Recharge) (*model.User, error) {
	var user model.User
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		entry := model.RequestLog{
			RequestID:           recharge.RequestID,
			RechargeOperationID: recharge.OperationID,
			UserID:              &id,
			LogType:             model.LogTypeRecharge,
			Status:              model.LogStatusSuccess,
			UsageSource:         model.UsageSourceUpstream,
			TotalCost:           recharge.Amount,
			Currency:            model.CurrencyCNY,
			ClientIP:            recharge.ClientIP,
			StartedAt:           &recharge.StartedAt,
		}
		insert := tx.Select("RequestID", "RechargeOperationID", "UserID", "Model", "LogType", "Status",
			"UsageSource", "TotalCost", "Currency", "ClientIP", "StartedAt", "CompletedAt", "CreatedAt")
		if recharge.OperationID != nil {
			insert = insert.Clauses(clause.OnConflict{
				Columns:     []clause.Column{{Name: "recharge_operation_id"}},
				TargetWhere: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "recharge_operation_id IS NOT NULL"}}},
				DoNothing:   true,
			})
		}
		inserted := insert.Create(&entry)
		if inserted.Error != nil {
			return inserted.Error
		}
		if recharge.OperationID != nil && inserted.RowsAffected == 0 {
			var existing model.RequestLog
			if err := tx.Select("user_id", "total_cost").Where("recharge_operation_id = ?", *recharge.OperationID).Take(&existing).Error; err != nil {
				return err
			}
			if existing.UserID == nil || *existing.UserID != id || !existing.TotalCost.Equal(recharge.Amount.Decimal) {
				return ErrRechargeConflict
			}
			return tx.First(&user, id).Error
		}
		updated := tx.Model(&user).Clauses(clause.Returning{}).Where("id = ?", id).
			Update("balance", gorm.Expr("balance + ?", recharge.Amount))
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		// The idempotency claim can wait on another debit's balance lock. Date the
		// committed credit after its balance update, using the ledger's clock.
		postedAt := gorm.Expr("statement_timestamp()")
		return tx.Model(&entry).Updates(map[string]any{"created_at": postedAt, "completed_at": postedAt}).Error
	})
	if err != nil {
		return nil, err
	}
	return &user, nil
}
