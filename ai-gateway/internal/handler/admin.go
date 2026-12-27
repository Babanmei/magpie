package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Babanmei/magpie/ai-gateway/internal/crypto"
	"github.com/Babanmei/magpie/ai-gateway/internal/db"
)

func (s *Server) adminUsage(c *gin.Context) {
	month := c.Query("month")
	if month != "" && !monthRe.MatchString(month) {
		fail(c, http.StatusBadRequest, "invalid_month", "month 格式应为 YYYY-MM")
		return
	}
	out := gin.H{"month": month}
	for _, d := range []string{"total", "user", "model", "provider", "key", "api_key", "day"} {
		rows, err := s.store.Usage(c.Request.Context(), d, month, "")
		if err != nil {
			failErr(c, err)
			return
		}
		name := "by_" + d
		if d == "total" {
			name = d
		}
		out[name] = rows
	}
	c.JSON(http.StatusOK, out)
}

// ---- Key 池 ----

func (s *Server) checkURLs(base, proxy *string) error {
	if base != nil && *base != "" {
		u, err := url.Parse(*base)
		if err != nil || u.Host == "" || !(u.Scheme == "https" || (u.Scheme == "http" && s.cfg.AllowInsecureURLs)) {
			return errors.New("base_url 必须是 https 地址")
		}
	}
	if proxy != nil && *proxy != "" {
		u, err := url.Parse(*proxy)
		if err != nil || u.Host == "" || !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, u.Scheme) {
			return errors.New("proxy_url 必须是 http / https / socks5 地址")
		}
	}
	return nil
}

// maskKey 隐藏代理地址中的密码。
func maskKey(k db.KeyInfo) db.KeyInfo {
	if k.ProxyURL != nil {
		if u, err := url.Parse(*k.ProxyURL); err == nil {
			m := u.Redacted()
			k.ProxyURL = &m
		}
	}
	return k
}

func (s *Server) listKeys(c *gin.Context) {
	ks, err := s.store.Keys(c.Request.Context())
	if err != nil {
		failErr(c, err)
		return
	}
	out := []db.KeyInfo{}
	for _, k := range ks {
		out = append(out, maskKey(k))
	}
	c.JSON(http.StatusOK, gin.H{"keys": out})
}

type createKeyReq struct {
	Provider          string   `json:"provider" binding:"required,oneof=anthropic openai google"`
	Label             string   `json:"label" binding:"required,max=100"`
	APIKey            string   `json:"api_key" binding:"required,max=2000"`
	BaseURL           *string  `json:"base_url"`
	ProxyURL          *string  `json:"proxy_url"`
	OpenAIAPI         string   `json:"openai_api" binding:"omitempty,oneof=responses chat_completions"`
	Priority          *int     `json:"priority"`
	Weight            *int     `json:"weight" binding:"omitempty,min=1,max=1000"`
	RPMLimit          *int     `json:"rpm_limit" binding:"omitempty,min=1"`
	OwnerID           string   `json:"owner_id"`
	AllowedModels     []string `json:"allowed_models"`
	MonthlyTokenLimit *int64   `json:"monthly_token_limit" binding:"omitempty,min=1"`
	RevenueShareBP    int      `json:"revenue_share_bp" binding:"min=0,max=10000"`
}

func (s *Server) checkKeyAssignment(ctx context.Context, ownerID string, models []string, limit *int64) error {
	for _, model := range models {
		if _, err := s.store.Model(ctx, model); err != nil {
			return errors.New("allowed_models 包含不可用的模型")
		}
	}
	if ownerID == "" {
		return nil
	}
	if _, err := uuid.Parse(ownerID); err != nil {
		return errors.New("owner_id 必须是 UUID")
	}
	owner, err := s.store.Profile(ctx, ownerID)
	if err != nil || !owner.IsActive {
		return errors.New("贡献者不存在或尚未开通")
	}
	if len(models) == 0 {
		return errors.New("贡献者 Key 必须至少指定一个模型")
	}
	if limit == nil || *limit <= 0 {
		return errors.New("贡献者 Key 必须设置独立的月 Token 上限")
	}
	return nil
}

func (s *Server) createKey(c *gin.Context) {
	var r createKeyReq
	if !bind(c, &r) {
		return
	}
	if err := s.checkURLs(r.BaseURL, r.ProxyURL); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := s.checkKeyAssignment(c.Request.Context(), r.OwnerID, r.AllowedModels, r.MonthlyTokenLimit); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	secret := strings.TrimSpace(r.APIKey)
	k := db.KeyInfo{ID: uuid.NewString(), Provider: r.Provider, Label: r.Label, BaseURL: blankToNil(r.BaseURL), ProxyURL: blankToNil(r.ProxyURL),
		OpenAIAPI: "responses", Priority: 10, Weight: 1, RPMLimit: r.RPMLimit, Status: "active", OwnerID: r.OwnerID,
		AllowedModels: r.AllowedModels, MonthlyTokenLimit: r.MonthlyTokenLimit, RevenueShareBP: r.RevenueShareBP}
	if r.OpenAIAPI != "" {
		k.OpenAIAPI = r.OpenAIAPI
	}
	if r.Priority != nil {
		k.Priority = *r.Priority
	}
	if r.Weight != nil {
		k.Weight = *r.Weight
	}
	if len(secret) >= 12 {
		k.KeyHint = secret[len(secret)-4:]
	}
	enc, err := crypto.Encrypt(s.cfg.MasterKey, secret, k.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	if err := s.store.CreateKey(c.Request.Context(), k, enc); err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "key.create", k.Provider+" / "+k.Label, gin.H{"id": k.ID})
	s.reloadPool(c, false)
	c.JSON(http.StatusCreated, maskKey(k))
}

func (s *Server) patchKey(c *gin.Context) {
	id, ok := pathID(c)
	var r db.KeyPatch
	if !ok || !bind(c, &r) {
		return
	}
	if err := s.checkURLs(r.BaseURL, r.ProxyURL); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	current, err := s.store.KeyByID(c.Request.Context(), id)
	if err != nil {
		failErr(c, err)
		return
	}
	ownerID, models := current.OwnerID, current.AllowedModels
	if r.OwnerID != nil {
		ownerID = *r.OwnerID
	}
	if r.AllowedModels != nil {
		models = *r.AllowedModels
	}
	limit := current.MonthlyTokenLimit
	if r.MonthlyTokenLimit != nil {
		if *r.MonthlyTokenLimit == 0 {
			limit = nil
		} else {
			limit = r.MonthlyTokenLimit
		}
	}
	if err := s.checkKeyAssignment(c.Request.Context(), ownerID, models, limit); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	k, err := s.store.PatchKey(c.Request.Context(), id, r)
	if err != nil {
		failErr(c, err)
		return
	}
	if r.ProxyURL != nil { // 代理地址可能带密码
		r.ProxyURL = maskKey(k).ProxyURL
	}
	s.audit(c, "key.update", k.Provider+" / "+k.Label, r)
	// 显式把 Key 设为 active 是手动恢复，必须清除内存冷却；其他更新保留冷却。
	s.reloadPool(c, r.Status != nil && *r.Status == "active")
	c.JSON(http.StatusOK, maskKey(k))
}

func (s *Server) deleteKey(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	name, err := s.store.DeleteKey(c.Request.Context(), id)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "key.delete", name, nil)
	s.reloadPool(c, false)
	c.Status(http.StatusNoContent)
}

func (s *Server) refreshKeys(c *gin.Context) {
	if err := s.pool.Refresh(c.Request.Context(), true); err != nil {
		failErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// reloadPool 失败时不影响本次写入结果，定时刷新会补上。
// 普通 Key 管理操作不能清除内存中的失败冷却；显式手动恢复可以 force=true。
func (s *Server) reloadPool(c *gin.Context, force bool) {
	if err := s.pool.Refresh(c.Request.Context(), force); err != nil {
		slog.Error("刷新 Key 池失败", "err", err)
	}
}

// ---- 成员与模型 ----

func (s *Server) listUsers(c *gin.Context) {
	ps, err := s.store.Profiles(c.Request.Context())
	if err != nil {
		failErr(c, err)
		return
	}
	for i := range ps {
		ps[i] = s.presentProfile(ps[i])
	}
	c.JSON(http.StatusOK, gin.H{"users": ps})
}

func (s *Server) patchUser(c *gin.Context) {
	id, ok := pathID(c)
	var r db.ProfilePatch
	if !ok || !bind(c, &r) {
		return
	}
	if id == profile(c).ID && ((r.IsActive != nil && !*r.IsActive) || r.Role != nil) {
		fail(c, http.StatusBadRequest, "self_lockout", "不能停用自己或修改自己的角色")
		return
	}
	p, err := s.store.PatchProfile(c.Request.Context(), id, r)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "user.update", p.Email, r)
	c.JSON(http.StatusOK, s.presentProfile(p))
}

func (s *Server) adminModels(c *gin.Context) {
	ms, err := s.store.Models(c.Request.Context(), true)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"models": ms})
}

type modelReq struct {
	Provider        string  `json:"provider" binding:"required,oneof=anthropic openai google"`
	UpstreamModel   *string `json:"upstream_model"`
	DisplayName     string  `json:"display_name" binding:"required"`
	SupportsImage   bool    `json:"supports_image"`
	SupportsPDF     bool    `json:"supports_pdf"`
	SupportsTools   bool    `json:"supports_tools"`
	ContextWindow   int     `json:"context_window" binding:"required,min=1"`
	MaxOutputTokens int     `json:"max_output_tokens" binding:"required,min=1"`
	InputPrice      *int64  `json:"input_cny_fen_per_1m" binding:"omitempty,min=0"`
	OutputPrice     *int64  `json:"output_cny_fen_per_1m" binding:"omitempty,min=0"`
	CacheReadPrice  *int64  `json:"cache_read_cny_fen_per_1m" binding:"omitempty,min=0"`
	CacheWritePrice *int64  `json:"cache_write_cny_fen_per_1m" binding:"omitempty,min=0"`
	Multiplier      float64 `json:"credit_multiplier" binding:"min=0,max=9999"`
	SortOrder       int     `json:"sort_order"`
	IsEnabled       bool    `json:"is_enabled"`
}

func (r modelReq) model(name string) db.Model {
	m := db.Model{Model: name, Provider: r.Provider, UpstreamModel: r.UpstreamModel, DisplayName: r.DisplayName,
		SupportsImage: r.SupportsImage, SupportsPDF: r.SupportsPDF, SupportsTools: r.SupportsTools,
		ContextWindow: r.ContextWindow, MaxOutputTokens: r.MaxOutputTokens, Multiplier: r.Multiplier,
		SortOrder: r.SortOrder, IsEnabled: r.IsEnabled, InputPrice: r.InputPrice, OutputPrice: r.OutputPrice,
		CacheReadPrice: r.CacheReadPrice, CacheWritePrice: r.CacheWritePrice}
	m.PricingConfigured = r.InputPrice != nil && r.OutputPrice != nil && r.CacheReadPrice != nil && r.CacheWritePrice != nil
	return m
}

func (s *Server) putModel(c *gin.Context) {
	var r modelReq
	if !bind(c, &r) {
		return
	}
	m := r.model(strings.Trim(c.Param("model"), "/"))
	if m.Model == "" {
		fail(c, http.StatusBadRequest, "invalid_request", "缺少模型名")
		return
	}
	if m.MaxOutputTokens >= m.ContextWindow {
		fail(c, http.StatusBadRequest, "invalid_request", "max_output_tokens 必须小于 context_window")
		return
	}
	if err := s.store.UpsertModel(c.Request.Context(), m); err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "model.put", m.Model, m)
	c.JSON(http.StatusOK, m)
}

// ---- 辅助 ----

// audit 记录管理操作。detail 中的 null 字段表示未修改，会被去掉；不得包含密钥。
func (s *Server) audit(c *gin.Context, action, target string, detail any) {
	b, _ := json.Marshal(detail)
	var m map[string]any
	json.Unmarshal(b, &m)
	maps.DeleteFunc(m, func(_ string, v any) bool { return v == nil })
	if b, _ = json.Marshal(m); m == nil {
		b = []byte("{}")
	}
	p := profile(c)
	slog.Info("管理操作", "action", action, "target", target, "admin", p.Email)
	// 操作已经生效，客户端断开也要记下来
	if err := s.store.AddAudit(context.WithoutCancel(c.Request.Context()), p.ID, p.Email, action, target, b); err != nil {
		slog.Error("写入操作日志失败", "action", action, "target", target, "admin", p.Email, "err", err)
	}
}

func bind(c *gin.Context, dst any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
	if err := c.ShouldBindJSON(dst); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", "请求格式错误: "+err.Error())
		return false
	}
	return true
}

func pathID(c *gin.Context) (string, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_request", "id 必须是 UUID")
		return "", false
	}
	return id.String(), true
}

func blankToNil(s *string) *string {
	if s != nil && *s == "" {
		return nil
	}
	return s
}
