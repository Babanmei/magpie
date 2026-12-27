package handler

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Babanmei/magpie/ai-gateway/internal/crypto"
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

func maskContributionKey(k db.ContributionKey) db.ContributionKey {
	if k.BaseURL != nil {
		if u, err := url.Parse(*k.BaseURL); err == nil {
			redacted := u.Redacted()
			k.BaseURL = &redacted
		}
	}
	return k
}

func (s *Server) myContributions(c *gin.Context) {
	out, err := s.store.Contributions(c.Request.Context(), profile(c).ID)
	if err != nil {
		failErr(c, err)
		return
	}
	for i := range out.Keys {
		out.Keys[i] = maskContributionKey(out.Keys[i])
	}
	c.JSON(http.StatusOK, out)
}

type contributionKeyCreateReq struct {
	Provider          string   `json:"provider" binding:"required,oneof=anthropic openai google"`
	Label             string   `json:"label" binding:"required,max=100"`
	APIKey            string   `json:"api_key" binding:"required,max=2000"`
	BaseURL           *string  `json:"base_url"`
	OpenAIAPI         string   `json:"openai_api" binding:"omitempty,oneof=responses chat_completions"`
	AllowedModels     []string `json:"allowed_models"`
	MonthlyTokenLimit *int64   `json:"monthly_token_limit" binding:"required,min=1"`
}

type contributionKeyUpdateReq struct {
	Label             *string   `json:"label" binding:"omitempty,min=1,max=100"`
	APIKey            *string   `json:"api_key" binding:"omitempty,max=2000"`
	BaseURL           *string   `json:"base_url"`
	OpenAIAPI         *string   `json:"openai_api" binding:"omitempty,oneof=responses chat_completions"`
	Status            *string   `json:"status" binding:"omitempty,oneof=active disabled"`
	AllowedModels     *[]string `json:"allowed_models"`
	MonthlyTokenLimit *int64    `json:"monthly_token_limit" binding:"omitempty,min=1"`
}

// checkContributionKey 同时校验模型可用、厂商匹配和独立月额度。
func (s *Server) checkContributionKey(ctx context.Context, provider string, models []string, limit *int64) error {
	if len(models) == 0 {
		return errors.New("贡献 Key 必须至少指定一个模型")
	}
	if limit == nil || *limit <= 0 {
		return errors.New("贡献 Key 必须设置正整数的月 Token 上限")
	}
	seen := map[string]bool{}
	for _, name := range models {
		if seen[name] {
			return errors.New("模型不能重复选择")
		}
		seen[name] = true
		m, err := s.store.Model(ctx, name)
		if err != nil || m.Provider != provider {
			return errors.New("allowed_models 包含不可用或与厂商不匹配的模型")
		}
	}
	return nil
}

func (s *Server) createContribution(c *gin.Context) {
	var r contributionKeyCreateReq
	if !bind(c, &r) {
		return
	}
	r.Label = strings.TrimSpace(r.Label)
	secret := strings.TrimSpace(r.APIKey)
	if r.Label == "" || secret == "" {
		fail(c, http.StatusBadRequest, "invalid_request", "请填写名称和 API Key")
		return
	}
	if r.BaseURL != nil {
		v := strings.TrimSpace(*r.BaseURL)
		r.BaseURL = &v
	}
	if err := s.checkURLs(r.BaseURL, nil); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := s.checkContributionKey(c.Request.Context(), r.Provider, r.AllowedModels, r.MonthlyTokenLimit); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	id := uuid.NewString()
	k := db.KeyInfo{ID: id, Provider: r.Provider, Label: r.Label, BaseURL: blankToNil(r.BaseURL), OpenAIAPI: "responses",
		Priority: 10, Weight: 1, Status: "active", OwnerID: profile(c).ID, AllowedModels: r.AllowedModels,
		MonthlyTokenLimit: r.MonthlyTokenLimit, RevenueShareBP: 0}
	if r.OpenAIAPI != "" {
		k.OpenAIAPI = r.OpenAIAPI
	}
	if len(secret) >= 4 {
		k.KeyHint = secret[len(secret)-4:]
	}
	encrypted, err := crypto.Encrypt(s.cfg.MasterKey, secret, id)
	if err != nil {
		failErr(c, err)
		return
	}
	out, err := s.store.CreateContributionKey(c.Request.Context(), k, encrypted)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "contribution.create", k.Provider+" / "+k.Label, gin.H{"id": id})
	s.reloadPool(c, false)
	c.JSON(http.StatusCreated, maskContributionKey(out))
}

func (s *Server) updateContribution(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var r contributionKeyUpdateReq
	if !bind(c, &r) {
		return
	}
	ownerID := profile(c).ID
	current, err := s.store.ContributionKeyByID(c.Request.Context(), ownerID, id)
	if err != nil {
		failErr(c, err)
		return
	}
	p := db.ContributionKeyPatch{}
	if r.Label != nil {
		label := strings.TrimSpace(*r.Label)
		if label == "" {
			fail(c, http.StatusBadRequest, "invalid_request", "名称不能为空")
			return
		}
		p.Label = &label
	}
	if r.BaseURL != nil {
		v := strings.TrimSpace(*r.BaseURL)
		r.BaseURL = &v
		if err := s.checkURLs(r.BaseURL, nil); err != nil {
			fail(c, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		p.BaseURL = r.BaseURL
	}
	if r.OpenAIAPI != nil {
		p.OpenAIAPI = r.OpenAIAPI
	}
	if r.Status != nil {
		p.Status = r.Status
	}
	models := current.AllowedModels
	if r.AllowedModels != nil {
		models = *r.AllowedModels
		p.AllowedModels = r.AllowedModels
	}
	limit := current.MonthlyTokenLimit
	if r.MonthlyTokenLimit != nil {
		limit = r.MonthlyTokenLimit
		p.MonthlyTokenLimit = r.MonthlyTokenLimit
	}
	if err := s.checkContributionKey(c.Request.Context(), current.Provider, models, limit); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if r.APIKey != nil && strings.TrimSpace(*r.APIKey) != "" {
		secret := strings.TrimSpace(*r.APIKey)
		encrypted, err := crypto.Encrypt(s.cfg.MasterKey, secret, id)
		if err != nil {
			failErr(c, err)
			return
		}
		hint := ""
		if len(secret) >= 4 {
			hint = secret[len(secret)-4:]
		}
		p.Encrypted = &encrypted
		p.KeyHint = &hint
	}
	out, err := s.store.UpdateContributionKey(c.Request.Context(), ownerID, id, p)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "contribution.update", current.Provider+" / "+current.Label, gin.H{"id": id})
	// 更换密钥或显式恢复时立即刷新内存；无关编辑不清除自动冷却。
	s.reloadPool(c, (r.Status != nil && *r.Status == "active") || p.Encrypted != nil)
	c.JSON(http.StatusOK, maskContributionKey(out))
}

func (s *Server) deleteContribution(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	name, err := s.store.DeleteContributionKey(c.Request.Context(), profile(c).ID, id)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "contribution.delete", name, gin.H{"id": id})
	s.reloadPool(c, false)
	c.Status(http.StatusNoContent)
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
	for i := range out.Keys {
		out.Keys[i] = maskContributionKey(out.Keys[i])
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
