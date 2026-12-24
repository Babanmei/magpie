package handler

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

// API Key 是 256 位随机数，数据库只存 SHA-256。
const apiKeyPrefix = "sk-magpie-"

func newAPIKey() (secret string, hash []byte, hint string) {
	b := make([]byte, 32)
	rand.Read(b)
	secret = apiKeyPrefix + hex.EncodeToString(b)
	h := sha256.Sum256([]byte(secret))
	return secret, h[:], secret[len(secret)-4:]
}

func bearer(c *gin.Context) string {
	v, _ := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	return strings.TrimSpace(v)
}

const apiKeyCtx = "api_key"

// openAIAuth 校验 API Key。成员停用后其 Key 立即失效。
func (s *Server) openAIAuth(c *gin.Context) {
	raw := bearer(c)
	if !strings.HasPrefix(raw, apiKeyPrefix) {
		oaFail(c, 401, "invalid_api_key", "缺少有效的 API Key，请使用官网创建的 "+apiKeyPrefix+" 开头的 Key")
		return
	}
	h := sha256.Sum256([]byte(raw))
	k, err := s.store.APIKeyByHash(c.Request.Context(), h[:])
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		oaErr(c, err)
		return
	}
	if err != nil || !k.Usable() {
		oaFail(c, 401, "invalid_api_key", "API Key 无效、已停用或已过期")
		return
	}
	p, err := s.store.Profile(c.Request.Context(), k.UserID)
	if err != nil {
		oaErr(c, err)
		return
	}
	if !p.IsActive {
		oaFail(c, 403, "account_inactive", "该 API Key 所属的账号已停用")
		return
	}
	if k.RPMLimit != nil && c.Request.Method == http.MethodPost {
		if wait := s.rpm.take(k.ID, *k.RPMLimit); wait > 0 {
			c.Header("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			oaFail(c, 429, "rate_limit_exceeded", "超过该 API Key 的每分钟请求数上限")
			return
		}
	}
	c.Set(apiKeyCtx, k)
}

func apiKey(c *gin.Context) db.APIKey { return c.MustGet(apiKeyCtx).(db.APIKey) }

func keyAllows(k db.APIKey, model string) bool {
	return len(k.AllowedModels) == 0 || slices.Contains(k.AllowedModels, model)
}

// rpmLimiter 是按 Key 的一分钟滑动窗口，只在本实例内有效。
type rpmLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *rpmLimiter) take(id string, limit int) (wait time.Duration) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.hits[id]
	for len(h) > 0 && now.Sub(h[0]) >= time.Minute {
		h = h[1:]
	}
	if len(h) >= limit {
		l.hits[id] = h
		return time.Minute - now.Sub(h[len(h)-limit])
	}
	l.hits[id] = append(h, now)
	return 0
}

// signatures 暂存工具调用的厂商签名（Gemini thoughtSignature）。
// OpenAI 协议没有字段可以携带它，下一轮请求按调用 ID 找回；丢失时适配器会使用官方占位值。
type signatures struct {
	mu    sync.Mutex
	m     map[string]*llm.ProviderMeta
	order []string
}

func (s *signatures) put(id string, meta *llm.ProviderMeta) {
	if meta == nil || meta.ThoughtSignature == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[id] = meta
	if s.order = append(s.order, id); len(s.order) > 5000 {
		delete(s.m, s.order[0])
		s.order = s.order[1:]
	}
}

func (s *signatures) get(id string) *llm.ProviderMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[id]
}
