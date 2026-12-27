// Package handler 实现对外 HTTP 接口。
package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Babanmei/magpie/ai-gateway/internal/config"
	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/gotrue"
	"github.com/Babanmei/magpie/ai-gateway/internal/keypool"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
	"github.com/Babanmei/magpie/ai-gateway/internal/middleware"
	"github.com/Babanmei/magpie/ai-gateway/internal/storage"
	"github.com/Babanmei/magpie/ai-gateway/web"
)

type Server struct {
	cfg       config.Config
	store     *db.Store
	pool      *keypool.Pool
	files     *storage.Client
	providers map[string]llm.LLMProvider
	runs      *runs
	verifier  *middleware.Verifier
	auth      *gotrue.Client
	rpm       *rpmLimiter
	sigs      *signatures
}

func New(cfg config.Config, store *db.Store, pool *keypool.Pool) *Server {
	return &Server{cfg: cfg, store: store, pool: pool, files: storage.New(cfg.SupabaseURL, cfg.ServiceRoleKey, cfg.MasterKey),
		providers: llm.Providers(), runs: newRuns(), verifier: middleware.NewVerifier(cfg.SupabaseURL, cfg.JWTSecret),
		auth: gotrue.New(cfg.SupabaseURL, cfg.ServiceRoleKey),
		rpm:  &rpmLimiter{hits: map[string][]time.Time{}}, sigs: &signatures{m: map[string]*llm.ProviderMeta{}}}
}

func (s *Server) Router() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), middleware.CORS(s.cfg.AllowedOrigins))
	r.SetTrustedProxies([]string{"127.0.0.1", "::1"})
	r.GET("/health", func(c *gin.Context) {
		if err := s.store.Ping(c.Request.Context()); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "database_unavailable"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// OpenAI 兼容接口，使用 API Key
	oa := r.Group("/v1", openAICORS, s.openAIAuth)
	oa.POST("/chat/completions", s.chatCompletions)
	oa.POST("/responses", s.responses)
	oa.GET("/models/*model", s.oaGetModel)
	for _, p := range []string{"/v1/chat/completions", "/v1/responses", "/v1/models", "/v1/models/*model"} {
		r.OPTIONS(p, openAICORS)
	}

	jwt := middleware.Auth(s.verifier)
	// 同一路径按凭证类型返回两种格式：API Key 得到 OpenAI 格式，登录用户得到 App 使用的格式
	r.GET("/v1/models", openAICORS, func(c *gin.Context) {
		steps := []gin.HandlerFunc{jwt, s.requireActive, s.listModels}
		if strings.HasPrefix(bearer(c), apiKeyPrefix) {
			steps = []gin.HandlerFunc{s.openAIAuth, s.oaModels}
		}
		for _, f := range steps {
			if f(c); c.IsAborted() {
				return
			}
		}
	})

	v1 := r.Group("/v1", jwt, s.requireActive)
	v1.GET("/me", func(c *gin.Context) { c.JSON(http.StatusOK, profile(c)) })
	v1.GET("/me/api-keys", s.myAPIKeys)
	v1.POST("/me/api-keys", s.createAPIKey)
	v1.PUT("/me/api-keys/:id", s.updateAPIKey)
	v1.DELETE("/me/api-keys/:id", s.deleteAPIKey)
	v1.GET("/me/usage", s.myUsage)
	v1.GET("/me/wallet", s.myWallet)
	v1.GET("/me/contributions", s.myContributions)
	v1.POST("/me/contributions", s.createContribution)
	v1.PATCH("/me/contributions/:id", s.updateContribution)
	v1.DELETE("/me/contributions/:id", s.deleteContribution)
	v1.GET("/conversations", s.conversations)
	v1.POST("/conversations", s.createConversation)
	v1.GET("/conversations/:id/messages", s.conversationMessages)
	v1.GET("/conversations/:id/running", s.conversationRunning)
	v1.PATCH("/conversations/:id", s.updateConversation)
	v1.DELETE("/conversations/:id", s.deleteConversation)
	v1.POST("/conversations/:id/attachments", s.uploadAttachment)
	v1.POST("/chat/stream", s.chatStream)
	v1.POST("/chat/requests/:id/cancel", s.cancelChat)

	a := v1.Group("/admin", s.requireAdmin)
	a.GET("/usage", s.adminUsage)
	a.GET("/keys", s.listKeys)
	a.POST("/keys", s.createKey)
	a.POST("/keys/refresh", s.refreshKeys)
	a.PATCH("/keys/:id", s.patchKey)
	a.DELETE("/keys/:id", s.deleteKey)
	a.GET("/users", s.listUsers)
	a.PATCH("/users/:id", s.patchUser)
	a.GET("/models", s.adminModels)
	a.PUT("/models/*model", s.putModel)
	a.GET("/api-keys", s.allAPIKeys)
	a.PATCH("/api-keys/:id", s.adminPatchAPIKey)
	a.GET("/settings", s.getSettings)
	a.PATCH("/settings", s.patchSettings)
	a.GET("/invitations", s.listInvitations)
	a.POST("/invitations", s.invite)
	a.DELETE("/invitations/:email", s.revokeInvitation)
	a.GET("/audit-logs", s.auditLogs)
	a.GET("/usage/export", s.exportUsage)
	a.GET("/contributions", s.adminContributions)
	a.GET("/revenue", s.adminRevenue)

	owner := v1.Group("/admin", s.requireAdmin, s.requireOwner)
	owner.GET("/payments", s.adminPayments)
	owner.POST("/payments", s.createPayment)
	owner.POST("/payments/:id/complete", s.completePayment)
	owner.POST("/payments/:id/cancel", s.cancelPayment)
	owner.POST("/revenue/settle", s.settleRevenue)

	r.GET("/site/config", s.siteConfig)
	site := web.Handler(s.cfg.SupabaseURL)
	r.NoRoute(func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/v1/") {
			oaFail(c, http.StatusNotFound, "not_found", "接口不存在: "+c.Request.Method+" "+c.Request.URL.Path)
			return
		}
		site.ServeHTTP(c.Writer, c.Request)
	})
	return r
}

// openAICORS 允许网页版客户端直接调用。凭证是显式携带的 Bearer Key 而非 Cookie，放开来源不会带来跨站风险。
func openAICORS(c *gin.Context) {
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("Access-Control-Expose-Headers", "X-Request-Id, Retry-After")
	if c.Request.Method == http.MethodOptions {
		if h := c.GetHeader("Access-Control-Request-Headers"); h != "" {
			c.Header("Access-Control-Allow-Headers", h)
		}
		c.Header("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		c.AbortWithStatus(http.StatusNoContent)
	}
}

func fail(c *gin.Context, status int, code, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"code": code, "message": msg})
}

// failErr 处理数据库类错误；内部细节只写日志。
func failErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, db.ErrNotFound):
		fail(c, http.StatusNotFound, "not_found", "记录不存在")
	case errors.Is(err, db.ErrConflict):
		fail(c, http.StatusConflict, "conflict", "已存在同名记录")
	default:
		slog.Error("请求处理失败", "path", c.FullPath(), "err", err)
		fail(c, http.StatusInternalServerError, "internal", "服务内部错误，请稍后重试")
	}
}

const profileKey = "profile"

func profile(c *gin.Context) db.Profile { return c.MustGet(profileKey).(db.Profile) }

// requireActive 每次请求都查库，停用成员后其未过期的 JWT 立即失效。
func (s *Server) requireActive(c *gin.Context) {
	p, err := s.store.Profile(c.Request.Context(), middleware.UserID(c))
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		failErr(c, err)
		return
	}
	// /v1/me 是本人档案读取接口：未开通用户也需要它来显示等待开通提示，
	// 并获得服务端计算的 is_owner；其他接口仍必须要求账号已开通。
	if err != nil || (!p.IsActive && c.FullPath() != "/v1/me") {
		fail(c, http.StatusForbidden, "account_inactive", "账号尚未开通，请联系管理员")
		return
	}
	c.Set(profileKey, s.presentProfile(p))
}

// presentProfile 只由 OWNER_EMAIL 身份授予完整管理员；legacy role=admin 不再授权。
func (s *Server) presentProfile(p db.Profile) db.Profile {
	p.IsOwner = s.cfg.OwnerEmail != "" && strings.EqualFold(p.Email, s.cfg.OwnerEmail)
	if !p.IsOwner && p.Role == "admin" {
		p.Role = "member"
	}
	return p
}

func (s *Server) requireAdmin(c *gin.Context) {
	if !profile(c).IsOwner {
		fail(c, http.StatusForbidden, "forbidden", "只有 OWNER_EMAIL 指定的总管理员可以执行此操作")
	}
}
