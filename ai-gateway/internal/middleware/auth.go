// Package middleware 提供 JWT 鉴权与 CORS。
package middleware

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const userKey = "user_id"

func UserID(c *gin.Context) string { return c.GetString(userKey) }

// Verifier 同时支持 Supabase 的 JWKS 非对称签名与旧版 HS256 共享密钥。
type Verifier struct {
	issuer, jwksURL string
	secret          []byte
	client          *http.Client

	mu      sync.Mutex
	keys    map[string]any
	fetched time.Time
}

func NewVerifier(supabaseURL, hsSecret string) *Verifier {
	return &Verifier{
		issuer:  supabaseURL + "/auth/v1",
		jwksURL: supabaseURL + "/auth/v1/.well-known/jwks.json",
		secret:  []byte(hsSecret),
		client:  &http.Client{Timeout: 5 * time.Second},
	}
}

// Verify 返回 token 的 sub（即 auth.uid()）。
func (v *Verifier) Verify(ctx context.Context, raw string) (string, error) {
	var claims jwt.RegisteredClaims
	_, err := jwt.ParseWithClaims(raw, &claims, func(t *jwt.Token) (any, error) {
		// 密钥类型由算法决定，两类密钥绝不混用，避免算法混淆攻击
		if t.Method == jwt.SigningMethodHS256 {
			if len(v.secret) == 0 {
				return nil, errors.New("未配置 HS256 密钥")
			}
			return v.secret, nil
		}
		kid, _ := t.Header["kid"].(string)
		return v.publicKey(ctx, kid)
	}, jwt.WithValidMethods([]string{"HS256", "ES256", "RS256"}),
		jwt.WithIssuer(v.issuer), jwt.WithAudience("authenticated"),
		jwt.WithExpirationRequired(), jwt.WithLeeway(30*time.Second))
	if err != nil {
		return "", err
	}
	if _, err := uuid.Parse(claims.Subject); err != nil {
		return "", errors.New("sub 不是合法 UUID")
	}
	return claims.Subject, nil
}

func (v *Verifier) publicKey(ctx context.Context, kid string) (any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	k, ok := v.keys[kid]
	age := time.Since(v.fetched)
	if ok && age < 10*time.Minute {
		return k, nil
	}
	// 未知 kid 最多 30 秒触发一次拉取，防止伪造 token 打爆 JWKS 端点
	if age >= 30*time.Second {
		v.fetched = time.Now()
		if keys, err := v.fetch(context.WithoutCancel(ctx)); err == nil {
			v.keys = keys
		} else if !ok {
			return nil, err
		}
		k, ok = v.keys[kid]
	}
	if !ok {
		return nil, fmt.Errorf("未知的签名密钥 %q", kid)
	}
	return k, nil
}

func (v *Verifier) fetch(ctx context.Context) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := v.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("JWKS 返回 %d", res.StatusCode)
	}
	var doc struct {
		Keys []struct{ Kid, Kty, Crv, X, Y, N, E string }
	}
	if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
		return nil, err
	}
	num := func(s string) *big.Int {
		b, _ := base64.RawURLEncoding.DecodeString(s)
		return new(big.Int).SetBytes(b)
	}
	out := map[string]any{}
	for _, k := range doc.Keys {
		switch {
		case k.Kty == "EC" && k.Crv == "P-256":
			out[k.Kid] = &ecdsa.PublicKey{Curve: elliptic.P256(), X: num(k.X), Y: num(k.Y)}
		case k.Kty == "RSA":
			out[k.Kid] = &rsa.PublicKey{N: num(k.N), E: int(num(k.E).Int64())}
		}
	}
	return out, nil
}

func Auth(v *Verifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		if ok {
			if id, err := v.Verify(c.Request.Context(), raw); err == nil {
				c.Set(userKey, id)
				return
			}
		}
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": "unauthorized", "message": "登录已失效，请重新登录"})
	}
}

// CORS 只放行配置的来源。Flutter Web 需要它；原生客户端不受影响。
func CORS(origins []string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if o := c.GetHeader("Origin"); o != "" {
			c.Header("Vary", "Origin")
			if slices.Contains(origins, o) {
				c.Header("Access-Control-Allow-Origin", o)
				c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type")
				c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				c.Header("Access-Control-Max-Age", "600")
			}
		}
		// 有专门 OPTIONS 路由的路径（OpenAI 兼容接口）自行处理预检
		if c.Request.Method == http.MethodOptions && c.FullPath() == "" {
			c.AbortWithStatus(http.StatusNoContent)
		}
	}
}
