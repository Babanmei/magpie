// Package config 从环境变量加载配置。
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Babanmei/magpie/ai-gateway/internal/crypto"
)

type Config struct {
	Port                 string
	MasterKey            []byte
	SupabaseURL          string
	ServiceRoleKey       string
	JWTSecret            string // 旧版 HS256 密钥；使用非对称签名的项目留空
	DatabaseURL          string
	AllowedOrigins       []string
	MaxHistoryMessages   int
	KeyCooldown          time.Duration
	GenerationTimeout    time.Duration
	MaxConcurrentPerUser int
	// API 调用单独计数，不与 App 对话争抢并发
	MaxAPIConcurrentPerUser int
	PublishableKey          string // 提供给官网登录使用，可公开
	PublicURL               string // 官网地址，用于邀请邮件的跳转；为空时使用 Supabase 的 site_url
	AllowInsecureURLs       bool   // 允许 http:// 的 base_url，仅限本地开发
	OwnerEmail              string // 唯一超级管理员邮箱；为空时完整管理功能关闭，不修改数据库角色
}

func Load() (Config, error) {
	if err := loadDotEnv(); err != nil {
		return Config{}, fmt.Errorf("读取 .env 失败: %w", err)
	}
	var errs []error
	req := func(k string) string {
		v := os.Getenv(k)
		if v == "" {
			errs = append(errs, fmt.Errorf("缺少环境变量 %s", k))
		}
		return v
	}
	num := func(k string, def int) int {
		v := os.Getenv(k)
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			errs = append(errs, fmt.Errorf("%s 必须是正整数", k))
		}
		return n
	}
	c := Config{
		Port:                    os.Getenv("PORT"),
		SupabaseURL:             strings.TrimRight(req("SUPABASE_URL"), "/"),
		ServiceRoleKey:          req("SUPABASE_SERVICE_ROLE_KEY"),
		JWTSecret:               os.Getenv("SUPABASE_JWT_SECRET"),
		DatabaseURL:             req("DATABASE_URL"),
		MaxHistoryMessages:      num("MAX_HISTORY_MESSAGES", 20),
		KeyCooldown:             time.Duration(num("KEY_COOLDOWN_SECONDS", 60)) * time.Second,
		GenerationTimeout:       time.Duration(num("GENERATION_TIMEOUT_SECONDS", 600)) * time.Second,
		MaxConcurrentPerUser:    num("MAX_CONCURRENT_PER_USER", 3),
		MaxAPIConcurrentPerUser: num("MAX_API_CONCURRENT_PER_USER", 10),
		PublishableKey:          os.Getenv("SUPABASE_PUBLISHABLE_KEY"),
		PublicURL:               strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		AllowInsecureURLs:       os.Getenv("ALLOW_INSECURE_UPSTREAM") == "true",
		OwnerEmail:              strings.ToLower(strings.TrimSpace(os.Getenv("OWNER_EMAIL"))),
	}
	if c.Port == "" {
		c.Port = "8080"
	}
	for _, o := range strings.Split(os.Getenv("ALLOWED_ORIGINS"), ",") {
		if o = strings.TrimRight(strings.TrimSpace(o), "/"); o != "" {
			c.AllowedOrigins = append(c.AllowedOrigins, o)
		}
	}
	if raw := req("KEY_ENCRYPTION_MASTER_KEY"); raw != "" {
		k, err := crypto.ParseKey(raw)
		if err != nil {
			errs = append(errs, err)
		}
		c.MasterKey = k
	}
	return c, errors.Join(errs...)
}
