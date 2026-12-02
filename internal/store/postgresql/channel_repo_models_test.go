package postgresql

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"Xin-api/internal/model"
)

// 测试用最小表结构：SQLite 不支持 PG 的 text[] / varchar[] 数组类型，
// 因此仅映射 ListEnabledModels 涉及到的列，避免直接 AutoMigrate 生产模型。
type testChannel struct {
	ID        int64          `gorm:"column:id;primaryKey;autoIncrement"`
	Name      string         `gorm:"column:name"`
	Status    string         `gorm:"column:status"`
	CreatedAt time.Time      `gorm:"column:created_at"`
	UpdatedAt time.Time      `gorm:"column:updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"column:deleted_at;index"`
}

func (testChannel) TableName() string { return "channels" }

type testModel struct {
	ID        int64          `gorm:"column:id;primaryKey;autoIncrement"`
	ChannelID int64          `gorm:"column:channel_id"`
	Ratio     float64        `gorm:"column:ratio;type:numeric(12,4)"`
	Name      string         `gorm:"column:name"`
	Status    string         `gorm:"column:status"`
	CreatedAt time.Time      `gorm:"column:created_at"`
	UpdatedAt time.Time      `gorm:"column:updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"column:deleted_at;index"`
}

func (testModel) TableName() string { return "models" }

// newChannelModelsTestDB 使用内存 SQLite 构建渠道/模型测试库
func newChannelModelsTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开内存数据库失败: %v", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取底层连接失败: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.AutoMigrate(&testChannel{}, &testModel{}, &model.ModelPriceBinding{}, &model.ModelPrice{}); err != nil {
		t.Fatalf("迁移渠道/模型表失败: %v", err)
	}
	return db
}

// TestChannelRepoListEnabledModels 验证仅返回「模型 active + 渠道 active + 双方未软删」的逻辑模型，
// 且同名模型跨渠道去重，created_at 取最早时间。
func TestChannelRepoListEnabledModels(t *testing.T) {
	ctx := context.Background()
	db := newChannelModelsTestDB(t)
	repo := NewChannelRepo(db)

	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	newChannel := func(name, status string) *testChannel {
		ch := &testChannel{Name: name, Status: status}
		if err := db.Create(ch).Error; err != nil {
			t.Fatalf("写入渠道 %s 失败: %v", name, err)
		}
		return ch
	}

	activeA := newChannel("active-a", model.ChannelStatusActive)
	disabledB := newChannel("disabled-b", model.ChannelStatusDisabled)
	circuitC := newChannel("circuit-c", model.ChannelStatusCircuitOpen)
	activeD := newChannel("active-d", model.ChannelStatusActive)
	deletedE := newChannel("deleted-e", model.ChannelStatusActive)
	if err := db.Delete(&testChannel{}, deletedE.ID).Error; err != nil {
		t.Fatalf("软删渠道失败: %v", err)
	}

	createModel := func(channelID int64, name, status string, createdAt time.Time) *testModel {
		m := &testModel{
			ChannelID: channelID,
			Name:      name,
			Status:    status,
			CreatedAt: createdAt,
		}
		if err := db.Create(m).Error; err != nil {
			t.Fatalf("写入模型 %s 失败: %v", name, err)
		}
		return m
	}

	// 同名模型在两个可用渠道：应去重，created_at 取最早
	createModel(activeA.ID, "gpt-4o", model.ModelStatusActive, base.Add(2*time.Hour))
	createModel(activeD.ID, "gpt-4o", model.ModelStatusActive, base.Add(1*time.Hour))
	// 渠道不可用：不应出现
	createModel(disabledB.ID, "gpt-4o-mini", model.ModelStatusActive, base)
	createModel(circuitC.ID, "claude-3", model.ModelStatusActive, base)
	createModel(deletedE.ID, "gemini-pro", model.ModelStatusActive, base)
	// 模型自身 disabled：不应出现
	createModel(activeA.ID, "deepseek-chat", model.ModelStatusDisabled, base)
	// 模型软删：不应出现
	deletedModel := createModel(activeA.ID, "kimi", model.ModelStatusActive, base)
	if err := db.Delete(&testModel{}, deletedModel.ID).Error; err != nil {
		t.Fatalf("软删模型失败: %v", err)
	}

	rows, err := repo.ListEnabledModels(ctx)
	if err != nil {
		t.Fatalf("ListEnabledModels 返回错误: %v", err)
	}

	if len(rows) != 1 {
		t.Fatalf("模型数量 = %d, 期望 1，实际 %+v", len(rows), rows)
	}
	if rows[0].Name != "gpt-4o" {
		t.Fatalf("模型名 = %q, 期望 gpt-4o", rows[0].Name)
	}
	if !rows[0].CreatedAt.Equal(base.Add(time.Hour)) {
		t.Fatalf("created_at = %s, 期望 %s", rows[0].CreatedAt, base.Add(time.Hour))
	}
	catalog, err := repo.ListModelCatalog(ctx)
	if err != nil || len(catalog) != 1 || catalog[0].ID != rows[0].Name {
		t.Fatalf("模型目录与数据面可用模型不一致: %+v, %v", catalog, err)
	}
}

func TestModelCatalogPrices(t *testing.T) {
	db := newChannelModelsTestDB(t)
	repo := NewChannelRepo(db)
	ctx := context.Background()
	for _, stmt := range []string{
		`INSERT INTO channels (id, status) VALUES (1,'active'), (2,'active'), (3,'active'),
			(4,'active'), (5,'active'), (6,'active'), (7,'active'), (8,'active')`,
		`INSERT INTO model_prices (id, name, status, input_price, output_price, cached_input_price, cache_creation_price)
			VALUES (1,'zero','active',0,0,0,0), (2,'write','active',0,0,0,0.00000001),
				(3,'read','active',0,0,1,0), (4,'disabled','disabled',1,0,0,0)`,
		`INSERT INTO models (id, channel_id, name, status, ratio) VALUES
			(1,1,'mixed','active',15), (2,2,'mixed','active',10), (3,3,'mixed','active',0.8125),
			(4,4,'mixed','active',0), (5,5,'mixed','active',2), (6,6,'mixed','active',10),
			(7,7,'mixed','active',30), (8,8,'mixed','active',20),
			(9,1,'Mixed','active',42), (10,1,'orphaned','active',3), (11,1,'zero','active',7)`,
		// 模型 3 借用同名最新的有效方案，4 使用历史非正倍率的默认值 1。
		// 7、8 均有无效的直接绑定，不能借用其他渠道的有效方案。
		`INSERT INTO model_price_bindings (model_id, model_price_id) VALUES
			(1,1), (2,2), (4,2), (5,2), (6,3), (7,4), (8,99), (10,99), (11,1)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	check := func(want []model.ModelCatalogItem) {
		t.Helper()
		items, err := repo.ListModelCatalog(ctx)
		if err != nil || !reflect.DeepEqual(items, want) {
			t.Fatalf("catalog = %+v, want %+v, err = %v", items, want, err)
		}
		list, err := repo.ListEnabledModels(ctx)
		if err != nil || len(list) != len(items) {
			t.Fatalf("data-plane models = %+v, err = %v", list, err)
		}
		for i, item := range items {
			if item.ID != list[i].Name {
				t.Fatalf("catalog model %q, data-plane model %q", item.ID, list[i].Name)
			}
		}
	}
	want := []model.ModelCatalogItem{
		{ID: "Mixed", PaidRatios: []string{}, HasFreeRoute: true},
		{ID: "mixed", PaidRatios: []string{"0.8125", "1", "2", "10"}, HasFreeRoute: true},
		{ID: "zero", PaidRatios: []string{}, HasFreeRoute: true},
	}
	check(want)

	if err := db.Exec("UPDATE model_prices SET status = 'disabled' WHERE id = 1").Error; err != nil {
		t.Fatal(err)
	}
	want[1].HasFreeRoute = false
	check(want[:2])
}

// TestChannelRepoListEnabledModelsEmpty 验证无可用模型时返回空切片而非 nil
func TestChannelRepoListEnabledModelsEmpty(t *testing.T) {
	db := newChannelModelsTestDB(t)
	repo := NewChannelRepo(db)

	rows, err := repo.ListEnabledModels(context.Background())
	if err != nil {
		t.Fatalf("ListEnabledModels 返回错误: %v", err)
	}
	if rows == nil {
		t.Fatal("期望返回空切片, 实际为 nil")
	}
	if len(rows) != 0 {
		t.Fatalf("模型数量 = %d, 期望 0", len(rows))
	}
}
