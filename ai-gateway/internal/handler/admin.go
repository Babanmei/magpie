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
	Provider  string  `json:"provider" binding:"required,oneof=anthropic openai google"`
	Label     string  `json:"label" binding:"required,max=100"`
	APIKey    string  `json:"api_key" binding:"required,max=2000"`
	BaseURL   *string `json:"base_url"`
	ProxyURL  *string `json:"proxy_url"`
	OpenAIAPI string  `json:"openai_api" binding:"omitempty,oneof=responses chat_completions"`
	Priority  *int    `json:"priority"`
	Weight    *int    `json:"weight" binding:"omitempty,min=1,max=1000"`
	RPMLimit  *int    `json:"rpm_limit" binding:"omitempty,min=1"`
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
	secret := strings.TrimSpace(r.APIKey)
	k := db.KeyInfo{ID: uuid.NewString(), Provider: r.Provider, Label: r.Label, BaseURL: blankToNil(r.BaseURL), ProxyURL: blankToNil(r.ProxyURL),
		OpenAIAPI: "responses", Priority: 10, Weight: 1, RPMLimit: r.RPMLimit, Status: "active"}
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
	s.reloadPool(c)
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
	k, err := s.store.PatchKey(c.Request.Context(), id, r)
	if err != nil {
		failErr(c, err)
		return
	}
	if r.ProxyURL != nil { // 代理地址可能带密码
		r.ProxyURL = maskKey(k).ProxyURL
	}
	s.audit(c, "key.update", k.Provider+" / "+k.Label, r)
	s.reloadPool(c)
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
	s.reloadPool(c)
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
func (s *Server) reloadPool(c *gin.Context) {
	if err := s.pool.Refresh(c.Request.Context(), true); err != nil {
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
	c.JSON(http.StatusOK, gin.H{"users": ps})
}

func (s *Server) patchUser(c *gin.Context) {
	id, ok := pathID(c)
	var r db.ProfilePatch
	if !ok || !bind(c, &r) {
		return
	}
	if id == profile(c).ID && ((r.IsActive != nil && !*r.IsActive) || (r.Role != nil && *r.Role != "admin")) {
		fail(c, http.StatusBadRequest, "self_lockout", "不能停用自己或取消自己的管理员权限")
		return
	}
	p, err := s.store.PatchProfile(c.Request.Context(), id, r)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "user.update", p.Email, r)
	c.JSON(http.StatusOK, p)
}

func (s *Server) adminModels(c *gin.Context) {
	ms, err := s.store.Models(c.Request.Context(), true)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"models": ms})
}

func (s *Server) putModel(c *gin.Context) {
	var m db.Model
	if !bind(c, &m) {
		return
	}
	m.Model = strings.Trim(c.Param("model"), "/")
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
