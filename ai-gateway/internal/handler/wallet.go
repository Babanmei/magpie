package handler

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Babanmei/magpie/ai-gateway/internal/db"
)

func (s *Server) requireOwner(c *gin.Context) {
	if s.cfg.OwnerEmail == "" || !strings.EqualFold(profile(c).Email, s.cfg.OwnerEmail) {
		fail(c, http.StatusForbidden, "owner_required", "只有环境变量指定的总管理员可以执行此操作")
	}
}

func (s *Server) myWallet(c *gin.Context) {
	uid := profile(c).ID
	wallet, err := s.store.Wallet(c.Request.Context(), uid)
	if err != nil {
		failErr(c, err)
		return
	}
	transactions, err := s.store.WalletTransactions(c.Request.Context(), uid, 100)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"wallet": wallet, "transactions": transactions})
}

func (s *Server) myContributions(c *gin.Context) {
	out, err := s.store.Contributions(c.Request.Context(), profile(c).ID)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) adminContributions(c *gin.Context) {
	ownerID := c.Query("owner_id")
	if ownerID != "" {
		parsed, err := uuid.Parse(ownerID)
		if err != nil {
			fail(c, http.StatusBadRequest, "invalid_request", "owner_id 必须是 UUID")
			return
		}
		ownerID = parsed.String()
	}
	out, err := s.store.Contributions(c.Request.Context(), ownerID)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) adminRevenue(c *gin.Context) {
	out, err := s.store.RevenueSummaries(c.Request.Context())
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"revenue": out})
}

func (s *Server) settleRevenue(c *gin.Context) {
	var r struct {
		OwnerID string `json:"owner_id" binding:"required"`
		Month   string `json:"billing_month" binding:"required"`
	}
	if !bind(c, &r) {
		return
	}
	if _, err := uuid.Parse(r.OwnerID); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", "owner_id 必须是 UUID")
		return
	}
	if !monthRe.MatchString(r.Month) {
		fail(c, http.StatusBadRequest, "invalid_month", "billing_month 格式应为 YYYY-MM")
		return
	}
	if _, err := time.Parse("2006-01", r.Month); err != nil {
		fail(c, http.StatusBadRequest, "invalid_month", "billing_month 不是有效月份")
		return
	}
	if r.Month >= time.Now().UTC().Format("2006-01") {
		fail(c, http.StatusBadRequest, "month_not_closed", "只能结算已经结束的 UTC 自然月")
		return
	}
	total, err := s.store.SettleRevenue(c.Request.Context(), r.OwnerID, r.Month)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"settled_cny_fen": total})
}

func (s *Server) adminPayments(c *gin.Context) {
	orders, err := s.store.Payments(c.Request.Context())
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"orders": orders})
}

func (s *Server) createPayment(c *gin.Context) {
	var r struct {
		UserID string `json:"user_id" binding:"required"`
		Amount int64  `json:"amount_cny_fen" binding:"required,min=1"`
	}
	if !bind(c, &r) {
		return
	}
	if _, err := uuid.Parse(r.UserID); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", "user_id 必须是 UUID")
		return
	}
	order, err := s.store.CreatePaymentOrder(c.Request.Context(), r.UserID, r.Amount)
	if errors.Is(err, db.ErrNotFound) {
		fail(c, http.StatusBadRequest, "invalid_request", "成员不存在")
		return
	}
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "payment.mock_create", order.UserEmail, gin.H{"order_id": order.ID, "amount_cny_fen": order.Amount})
	c.JSON(http.StatusCreated, order)
}

func (s *Server) completePayment(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := s.store.CompletePayment(c.Request.Context(), id); err != nil {
		if errors.Is(err, db.ErrConflict) {
			fail(c, http.StatusConflict, "payment_conflict", "订单状态不能完成")
		} else {
			failErr(c, err)
		}
		return
	}
	order, err := s.store.PaymentOrderByID(c.Request.Context(), id)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "payment.mock_complete", order.UserEmail, gin.H{"order_id": order.ID, "amount_cny_fen": order.Amount})
	c.JSON(http.StatusOK, order)
}

func (s *Server) cancelPayment(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := s.store.CancelPayment(c.Request.Context(), id); err != nil {
		failErr(c, err)
		return
	}
	order, err := s.store.PaymentOrderByID(c.Request.Context(), id)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "payment.mock_cancel", order.UserEmail, gin.H{"order_id": order.ID})
	c.JSON(http.StatusOK, order)
}
