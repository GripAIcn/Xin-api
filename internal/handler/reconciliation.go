package handler

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"Xin-api/internal/middleware"
	"Xin-api/internal/model"
	"Xin-api/internal/store/postgresql"
	"Xin-api/pkg/response"
)

func reviewFailure(c *gin.Context, err error) {
	switch {
	case errors.Is(err, postgresql.ErrInvalidReview):
		response.AdminFailMsg(c, response.InvalidParams, err.Error())
	case errors.Is(err, postgresql.ErrLedgerChanged):
		response.AdminFailMsg(c, response.Conflict, "账库已变更，请刷新待核对列表")
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.AdminFail(c, response.NotFound)
	default:
		response.AdminFail(c, response.InternalError)
	}
}

func (h *LogHandler) Reviews(c *gin.Context) {
	var channel int64
	if raw := c.Query("channel_id"); raw != "" {
		var err error
		channel, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || channel <= 0 {
			response.AdminFail(c, response.InvalidParams)
			return
		}
	}
	result, err := h.logRepo.ListReviews(c.Request.Context(), c.Query("after"), channel, c.Query("period"))
	if err != nil {
		reviewFailure(c, err)
		return
	}
	response.AdminSuccess(c, result)
}

func (h *LogHandler) RegisterStatement(c *gin.Context) {
	var doc model.StatementEvidence
	uid, ok := currentUserID(c)
	if !ok || c.ShouldBindJSON(&doc) != nil {
		response.AdminFail(c, response.InvalidParams)
		return
	}
	id, err := h.logRepo.RegisterStatement(c.Request.Context(), doc, uid, c.GetString(middleware.CtxUsernameKey))
	if err != nil {
		reviewFailure(c, err)
		return
	}
	response.AdminSuccess(c, gin.H{"evidence_id": id})
}

func (h *LogHandler) ReviewDecision(post bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var decision model.ReviewDecision
		uid, ok := currentUserID(c)
		if !ok || c.ShouldBindJSON(&decision) != nil {
			response.AdminFail(c, response.InvalidParams)
			return
		}
		b, err := h.logRepo.ReviewDecision(c.Request.Context(), c.Param("requestID"), decision, uid, c.GetString(middleware.CtxUsernameKey), post)
		if err != nil {
			reviewFailure(c, err)
			return
		}
		response.AdminSuccess(c, b)
	}
}

func (h *LogHandler) ClosureAudit(c *gin.Context) {
	closure, err := h.logRepo.ReadClosure(c.Request.Context(), c.Param("requestID"))
	if err != nil {
		reviewFailure(c, err)
		return
	}
	response.AdminSuccess(c, closure)
}
