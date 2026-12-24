package handler

import (
	"encoding/csv"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/gotrue"
)

// siteConfig 返回官网运行所需的公开信息。
func (s *Server) siteConfig(c *gin.Context) {
	on, err := s.store.PublicSignup(c.Request.Context())
	if err != nil {
		failErr(c, err)
		return
	}
	ms, err := s.store.Models(c.Request.Context(), false)
	if err != nil {
		failErr(c, err)
		return
	}
	models := []gin.H{}
	for _, m := range ms {
		models = append(models, gin.H{"model": m.Model, "display_name": m.DisplayName, "provider": m.Provider})
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"supabase_url": s.cfg.SupabaseURL, "supabase_key": s.cfg.PublishableKey, "public_signup": on, "models": models})
}

// ---- 本人的 API Key ----

func (s *Server) myAPIKeys(c *gin.Context) { s.writeAPIKeys(c, profile(c).ID) }

func (s *Server) writeAPIKeys(c *gin.Context, userID string) {
	ks, err := s.store.APIKeys(c.Request.Context(), userID)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(200, gin.H{"api_keys": ks})
}

func (s *Server) bindAPIKey(c *gin.Context) (r db.APIKeySettings, ok bool) {
	if !bind(c, &r) {
		return r, false
	}
	if r.Name = strings.TrimSpace(r.Name); r.Name == "" {
		fail(c, 400, "invalid_request", "请填写名称")
		return r, false
	}
	if len(r.AllowedModels) == 0 {
		r.AllowedModels = nil
	}
	for _, m := range r.AllowedModels {
		if _, err := s.store.Model(c.Request.Context(), m); errors.Is(err, db.ErrNotFound) {
			fail(c, 400, "model_unavailable", "模型不存在或已停用: "+m)
			return r, false
		} else if err != nil {
			failErr(c, err)
			return r, false
		}
	}
	return r, true
}

func (s *Server) createAPIKey(c *gin.Context) {
	r, ok := s.bindAPIKey(c)
	if !ok {
		return
	}
	if r.ExpiresAt != nil && r.ExpiresAt.Before(time.Now()) {
		fail(c, 400, "invalid_request", "有效期必须晚于当前时间")
		return
	}
	secret, hash, hint := newAPIKey()
	k, err := s.store.CreateAPIKey(c.Request.Context(), db.APIKey{UserID: profile(c).ID, Name: r.Name, KeyHint: hint, AllowedModels: r.AllowedModels,
		MonthlyLimit: r.MonthlyLimit, RPMLimit: r.RPMLimit, ExpiresAt: r.ExpiresAt}, hash)
	if errors.Is(err, db.ErrTooManyKeys) {
		fail(c, 409, "too_many_keys", err.Error())
		return
	}
	if err != nil {
		failErr(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(201, gin.H{"api_key": k, "secret": secret}) // 完整 Key 只在这里出现一次
}

func (s *Server) updateAPIKey(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	r, ok := s.bindAPIKey(c)
	if !ok {
		return
	}
	k, err := s.store.UpdateAPIKey(c.Request.Context(), profile(c).ID, id, r)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(200, k)
}

func (s *Server) deleteAPIKey(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := s.store.DeleteAPIKey(c.Request.Context(), profile(c).ID, id); err != nil {
		failErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ---- 管理员 ----

func (s *Server) allAPIKeys(c *gin.Context) { s.writeAPIKeys(c, "") }

func (s *Server) adminPatchAPIKey(c *gin.Context) {
	id, ok := pathID(c)
	var r struct {
		Disabled *bool `json:"disabled" binding:"required"`
	}
	if !ok || !bind(c, &r) {
		return
	}
	k, err := s.store.SetAPIKeyAdminDisabled(c.Request.Context(), id, *r.Disabled)
	if err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "api_key.update", k.UserEmail+" / "+k.Name, r)
	c.JSON(200, k)
}

func (s *Server) getSettings(c *gin.Context) {
	on, err := s.store.PublicSignup(c.Request.Context())
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(200, gin.H{"public_signup": on})
}

func (s *Server) patchSettings(c *gin.Context) {
	var r struct {
		PublicSignup *bool `json:"public_signup" binding:"required"`
	}
	if !bind(c, &r) {
		return
	}
	if err := s.store.SetPublicSignup(c.Request.Context(), *r.PublicSignup); err != nil {
		failErr(c, err)
		return
	}
	s.audit(c, "settings.update", "公开注册", r)
	c.JSON(200, gin.H{"public_signup": *r.PublicSignup})
}

func (s *Server) listInvitations(c *gin.Context) {
	is, err := s.store.Invitations(c.Request.Context())
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(200, gin.H{"invitations": is})
}

func (s *Server) invite(c *gin.Context) {
	var r struct {
		Email     string `json:"email" binding:"required"`
		Role      string `json:"role" binding:"required,oneof=admin member"`
		Limit     *int64 `json:"monthly_token_limit" binding:"required,min=0"`
		SendEmail bool   `json:"send_email"`
	}
	if !bind(c, &r) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.Email))
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
		fail(c, 400, "invalid_request", "邮箱格式不正确")
		return
	}
	ctx := c.Request.Context()
	err := s.store.OpenInvitation(ctx, db.Invitation{Email: email, Role: r.Role, Limit: *r.Limit, InvitedBy: profile(c).Email})
	if errors.Is(err, db.ErrConflict) {
		fail(c, 409, "already_registered", "该邮箱已注册，请直接在成员列表中开通")
		return
	}
	if err != nil {
		failErr(c, err)
		return
	}
	var u gotrue.Invited
	if r.SendEmail {
		redirect := ""
		if s.cfg.PublicURL != "" {
			redirect = s.cfg.PublicURL + "/invite"
		}
		u, err = s.auth.InviteEmail(ctx, email, redirect)
	} else {
		u, err = s.auth.InviteLink(ctx, email)
	}
	if err == nil {
		err = s.store.CompleteInvitation(ctx, email, u.ID)
	}
	if err != nil {
		if e := s.store.AbortInvitation(ctx, email); e != nil {
			slog.Error("关闭邀请窗口失败", "err", e)
		}
		slog.Error("邀请失败", "err", err)
		msg := "邀请失败，请稍后重试"
		var ae *gotrue.Error
		if errors.As(err, &ae) {
			msg = "Supabase 拒绝了邀请：" + ae.Message
			if r.SendEmail && ae.Status == 429 {
				msg = "邮件发送过于频繁，请改用邀请链接，或在 Supabase 配置 SMTP"
			}
		}
		fail(c, 502, "invite_failed", msg)
		return
	}
	s.audit(c, "user.invite", email, gin.H{"role": r.Role, "monthly_token_limit": *r.Limit, "send_email": r.SendEmail})
	c.Header("Cache-Control", "no-store")
	c.JSON(201, gin.H{"email": email, "token_hash": u.TokenHash})
}

// revokeInvitation 删除尚未激活的账号；已激活的成员应在成员列表停用。
func (s *Server) revokeInvitation(c *gin.Context) {
	email := strings.ToLower(c.Param("email"))
	id, err := s.store.PendingInvitee(c.Request.Context(), email)
	if err != nil {
		failErr(c, err)
		return
	}
	if err := s.auth.DeleteUser(c.Request.Context(), id); err != nil {
		slog.Error("撤销邀请失败", "err", err)
		fail(c, 502, "revoke_failed", "撤销失败，请稍后重试")
		return
	}
	s.audit(c, "user.invite_revoke", email, nil)
	c.Status(http.StatusNoContent)
}

func (s *Server) auditLogs(c *gin.Context) {
	before, _ := strconv.ParseInt(c.Query("before"), 10, 64)
	ls, err := s.store.AuditLogs(c.Request.Context(), before, 50)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(200, gin.H{"logs": ls})
}

func (s *Server) exportUsage(c *gin.Context) {
	month := c.Query("month")
	if month == "" {
		month = time.Now().UTC().Format("2006-01")
	}
	if !monthRe.MatchString(month) {
		fail(c, 400, "invalid_month", "month 格式应为 YYYY-MM")
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", `attachment; filename="magpie-usage-`+month+`.csv"`)
	c.Writer.WriteString("\ufeff") // 让 Excel 按 UTF-8 打开
	w := csv.NewWriter(c.Writer)
	w.Write([]string{"时间(UTC)", "成员", "API Key", "厂商", "模型", "厂商 Key", "输入", "输出", "缓存读取", "缓存写入", "计费 Token", "成本(USD)", "估算"})
	n := func(v int64) string { return strconv.FormatInt(v, 10) }
	err := s.store.EachUsageLog(c.Request.Context(), month, func(l db.UsageLog) error {
		return w.Write([]string{l.CreatedAt.UTC().Format("2006-01-02 15:04:05"), csvSafe(l.Email), csvSafe(l.APIKey), l.Provider, csvSafe(l.Model), csvSafe(l.ProviderKey),
			n(l.Input), n(l.Output), n(l.CacheRead), n(l.CacheCreate), n(l.Charged), fmt.Sprintf("%.6f", float64(l.Cost)/1e6), strconv.FormatBool(l.Estimated)})
	})
	if err != nil {
		slog.Error("导出用量失败", "err", err)
		w.Write([]string{"导出中断，文件不完整，请重试"})
	}
	w.Flush()
}

// csvSafe 防止成员自定义的名称在 Excel 中被当作公式执行。
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
