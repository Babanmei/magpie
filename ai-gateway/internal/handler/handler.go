// Package handler 实现对外 HTTP 接口。
package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Babanmei/magpie/ai-gateway/internal/config"
	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/keypool"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
	"github.com/Babanmei/magpie/ai-gateway/internal/middleware"
	"github.com/Babanmei/magpie/ai-gateway/internal/storage"
)

type Server struct {
	cfg       config.Config
	store     *db.Store
	pool      *keypool.Pool
	files     *storage.Client
	providers map[string]llm.LLMProvider
	runs      *runs
}

func New(cfg config.Config, store *db.Store, pool *keypool.Pool) *Server {
	return &Server{cfg: cfg, store: store, pool: pool, files: storage.New(cfg.SupabaseURL, cfg.ServiceRoleKey),
		providers: llm.Providers(), runs: newRuns()}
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

	v1 := r.Group("/v1", middleware.Auth(middleware.NewVerifier(s.cfg.SupabaseURL, s.cfg.JWTSecret)), s.requireActive)
	v1.GET("/models", s.listModels)
	v1.GET("/me/usage", s.myUsage)
	v1.POST("/chat/stream", s.chatStream)
	v1.POST("/chat/requests/:id/cancel", s.cancelChat)

	a := v1.Group("/admin", requireAdmin)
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
	return r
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
	if err != nil || !p.IsActive {
		fail(c, http.StatusForbidden, "account_inactive", "账号尚未开通，请联系管理员")
		return
	}
	c.Set(profileKey, p)
}

func requireAdmin(c *gin.Context) {
	if profile(c).Role != "admin" {
		fail(c, http.StatusForbidden, "forbidden", "需要管理员权限")
	}
}
