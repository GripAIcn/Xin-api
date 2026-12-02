package handler

import (
	"errors"
	"strconv"
	"strings"

	"github.com/bytedance/gopkg/util/logger"
	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"gorm.io/gorm"

	"Xin-api/internal/form"
	"Xin-api/internal/model"
	"Xin-api/internal/store/postgresql"
	"Xin-api/pkg/response"
)

// ModelPriceHandler 价格方案管理处理器（仅管理员，权限由路由中间件保证）
type ModelPriceHandler struct {
	priceRepo postgresql.ModelPriceRepo
	validate  *validator.Validate
}

// NewModelPriceHandler 创建价格方案处理器
func NewModelPriceHandler(repo postgresql.ModelPriceRepo) *ModelPriceHandler {
	return &ModelPriceHandler{
		priceRepo: repo,
		validate:  validator.New(),
	}
}

// CreatePrice 新增价格方案
func (h *ModelPriceHandler) CreatePrice(c *gin.Context) {
	var req form.CreateModelPriceReq
	if !h.bindAndValidate(c, &req) {
		return
	}
	if !pricesNonNegative(req.InputPrice, req.OutputPrice, req.CachedInputPrice, req.CacheCreationPrice) {
		response.AdminFail(c, response.InvalidParams)
		return
	}
	// 币种仅支持 USD/CNY（大小写不敏感，统一存为大写）
	currency := normalizeCurrency(req.Currency)
	if currency == "" {
		currency = model.CurrencyUSD
	}
	if currency != model.CurrencyUSD && currency != model.CurrencyCNY {
		response.AdminFail(c, response.InvalidParams)
		return
	}
	ctx := c.Request.Context()

	// 方案名判重
	existing, err := h.priceRepo.GetByName(ctx, req.Name)
	if err != nil {
		logger.Error(ctx, "check duplicate model price failed: %v", err)
		response.AdminFail(c, response.InternalError)
		return
	}
	if existing != nil {
		response.AdminFail(c, response.Conflict)
		return
	}

	p := &model.ModelPrice{
		Rules:              req.Rules,
		Name:               req.Name,
		InputPrice:         req.InputPrice,
		OutputPrice:        req.OutputPrice,
		CachedInputPrice:   req.CachedInputPrice,
		CacheCreationPrice: req.CacheCreationPrice,
		Currency:           currency,
		Status:             model.ModelPriceStatusActive,
	}

	if err := h.priceRepo.Create(ctx, p); err != nil {
		h.priceWriteError(c, err)
		return
	}

	response.AdminSuccess(c, p)
}

// ListPrices 获取全部价格方案（含绑定模型数）
func (h *ModelPriceHandler) ListPrices(c *gin.Context) {
	prices, err := h.priceRepo.List(c.Request.Context())
	if err != nil {
		logger.Error(c.Request.Context(), "list model prices failed: %v", err)
		response.AdminFail(c, response.InternalError)
		return
	}
	response.AdminSuccess(c, prices)
}

// GetPrice 获取价格方案详情
func (h *ModelPriceHandler) GetPrice(c *gin.Context) {
	id, ok := h.parsePathInt64(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()

	p, err := h.priceRepo.GetByID(ctx, id)
	if err != nil {
		logger.Error(ctx, "get model price failed: %v", err)
		response.AdminFail(c, response.InternalError)
		return
	}
	if p == nil {
		response.AdminFail(c, response.NotFound)
		return
	}

	response.AdminSuccess(c, p)
}

// UpdatePrice 整体更新价格方案
func (h *ModelPriceHandler) UpdatePrice(c *gin.Context) {
	id, ok := h.parsePathInt64(c, "id")
	if !ok {
		return
	}

	var req form.UpdateModelPriceReq
	if !h.bindAndValidate(c, &req) {
		return
	}
	if !pricesNonNegative(req.InputPrice, req.OutputPrice, req.CachedInputPrice, req.CacheCreationPrice) {
		response.AdminFail(c, response.InvalidParams)
		return
	}
	// 币种仅支持 USD/CNY（大小写不敏感，统一存为大写）
	currency := normalizeCurrency(req.Currency)
	if currency != model.CurrencyUSD && currency != model.CurrencyCNY {
		response.AdminFail(c, response.InvalidParams)
		return
	}

	ctx := c.Request.Context()
	p, err := h.priceRepo.GetByID(ctx, id)
	if err != nil {
		logger.Error(ctx, "get model price failed: %v", err)
		response.AdminFail(c, response.InternalError)
		return
	}
	if p == nil {
		response.AdminFail(c, response.NotFound)
		return
	}

	// 改名时需保证方案名全局唯一
	if req.Name != p.Name {
		dup, err := h.priceRepo.GetByName(ctx, req.Name)
		if err != nil {
			logger.Error(ctx, "check duplicate model price failed: %v", err)
			response.AdminFail(c, response.InternalError)
			return
		}
		if dup != nil && dup.ID != id {
			response.AdminFail(c, response.Conflict)
			return
		}
	}

	p.Rules, p.Expected = req.Rules, req.Expected
	p.Name = req.Name
	p.InputPrice = req.InputPrice
	p.OutputPrice = req.OutputPrice
	p.CachedInputPrice = req.CachedInputPrice
	p.CacheCreationPrice = req.CacheCreationPrice
	p.Currency = currency
	if req.Status != "" {
		p.Status = req.Status
	}

	if err := h.priceRepo.Update(ctx, p); err != nil {
		h.priceWriteError(c, err)
		return
	}

	response.AdminSuccess(c, p)
}

// UpdatePriceStatus 启用/禁用价格方案
func (h *ModelPriceHandler) UpdatePriceStatus(c *gin.Context) {
	id, ok := h.parsePathInt64(c, "id")
	if !ok {
		return
	}

	var req form.UpdateModelPriceStatusReq
	if !h.bindAndValidate(c, &req) {
		return
	}

	ctx := c.Request.Context()
	p, err := h.priceRepo.GetByID(ctx, id)
	if err != nil {
		logger.Error(ctx, "get model price failed: %v", err)
		response.AdminFail(c, response.InternalError)
		return
	}
	if p == nil {
		response.AdminFail(c, response.NotFound)
		return
	}

	if err := h.priceRepo.UpdateStatus(ctx, id, req.Status, req.Expected); err != nil {
		h.priceWriteError(c, err)
		return
	}
	p.Status = req.Status
	response.AdminSuccess(c, p)
}

// DeletePrice 删除价格方案
func (h *ModelPriceHandler) DeletePrice(c *gin.Context) {
	id, ok := h.parsePathInt64(c, "id")
	if !ok {
		return
	}

	ctx := c.Request.Context()
	var req struct {
		Expected *model.PricePlanState `json:"expected"`
	}
	if c.Request.ContentLength != 0 && !h.bindAndValidate(c, &req) {
		return
	}
	if err := h.priceRepo.Delete(ctx, id, req.Expected); err != nil {
		switch {
		case errors.Is(err, postgresql.ErrPriceChanged):
			h.priceWriteError(c, err)
		case errors.Is(err, postgresql.ErrPriceInUse):
			response.AdminFailMsg(c, response.Conflict, "请先更换或解除模型的价格绑定")
		case errors.Is(err, gorm.ErrRecordNotFound):
			response.AdminFail(c, response.NotFound)
		default:
			logger.Error(ctx, "delete model price failed: %v", err)
			response.AdminFail(c, response.InternalError)
		}
		return
	}

	response.AdminSuccessMsg(c, "价格方案删除成功")
}

// ListPriceModels 查询绑定到指定价格方案的「渠道 × 模型」明细
func (h *ModelPriceHandler) ListPriceModels(c *gin.Context) {
	id, ok := h.parsePathInt64(c, "id")
	if !ok {
		return
	}

	ctx := c.Request.Context()
	p, err := h.priceRepo.GetByID(ctx, id)
	if err != nil {
		logger.Error(ctx, "get model price failed: %v", err)
		response.AdminFail(c, response.InternalError)
		return
	}
	if p == nil {
		response.AdminFail(c, response.NotFound)
		return
	}

	entries, err := h.priceRepo.ListBoundModels(ctx, id, c.Query("include_inherited") == "true")
	if err != nil {
		logger.Error(ctx, "list price bound models failed: %v", err)
		response.AdminFail(c, response.InternalError)
		return
	}
	if entries == nil {
		entries = []model.PriceBoundModelEntry{}
	}

	response.AdminSuccess(c, entries)
}

// parsePathInt64 解析路径中的整型参数
func (h *ModelPriceHandler) parsePathInt64(c *gin.Context, name string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(name), 10, 64)
	if err != nil {
		response.AdminFail(c, response.InvalidParams)
		return 0, false
	}
	return id, true
}

// normalizeCurrency 统一币种代码格式（去空格并转大写）
func normalizeCurrency(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

// pricesNonNegative 校验价格均非负（Money 为结构体，validator 的 gte=0 不适用）
func pricesNonNegative(prices ...model.Money) bool {
	for _, p := range prices {
		if p.IsNegative() {
			return false
		}
	}
	return true
}

// bindAndValidate 参数校验辅助方法
func (h *ModelPriceHandler) bindAndValidate(c *gin.Context, req interface{}) bool {
	if err := c.ShouldBindJSON(req); err != nil {
		logger.Error(c.Request.Context(), "bind request failed: %v", err)
		response.AdminFail(c, response.InvalidParams)
		return false
	}
	if err := h.validate.Struct(req); err != nil {
		logger.Warn(c.Request.Context(), "validate fields failed: %v", err)
		response.AdminFail(c, response.InvalidParams)
		return false
	}
	return true
}

func (h *ModelPriceHandler) priceWriteError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.AdminFail(c, response.NotFound)
	case errors.Is(err, model.ErrInvalidPriceRules):
		response.AdminFailMsg(c, response.InvalidParams, "请核对各上下文档的标准单价和服务模式倍率")
	case errors.Is(err, postgresql.ErrPriceChanged), errors.Is(err, gorm.ErrDuplicatedKey):
		response.AdminFailMsg(c, response.Conflict, "价格方案已更改或名称已被使用，请刷新")
	case errors.Is(err, postgresql.ErrPlanMigrationPending):
		response.AdminFailMsg(c, response.Conflict, "账库仍在兼容期，请完成分档迁移后再启用规则")
	default:
		logger.Error(c.Request.Context(), "save model price failed: %v", err)
		response.AdminFail(c, response.InternalError)
	}
}
