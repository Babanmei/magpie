// Package db 封装 PostgreSQL 读写。连接角色会绕过 RLS，所有按用户的查询都必须显式带 user_id。
package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Babanmei/magpie/ai-gateway/internal/keypool"
)

type Store struct {
	pool   *pgxpool.Pool
	master []byte
}

func Open(ctx context.Context, url string, master ...[]byte) (*Store, error) {
	p, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, fmt.Errorf("连接数据库失败: %w", err)
	}
	s := &Store{pool: p}
	if len(master) > 0 {
		s.master = master[0]
	}
	return s, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

var ErrNotFound = errors.New("记录不存在")
var ErrConflict = errors.New("记录冲突")

func mapErr(err error) error {
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pg) && pg.Code == "23505":
		return ErrConflict
	}
	return err
}

// ---- 成员 ----

type Profile struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	IsActive    bool   `json:"is_active"`
	Limit       int64  `json:"monthly_token_limit"`
	Used        int64  `json:"tokens_used_month"`
	Balance     int64  `json:"balance_cny_fen"`
	IsOwner     bool   `json:"is_owner"` // 由网关根据 OWNER_EMAIL设置，不改数据库角色
}

const profileCols = `id::text, email, display_name, role, is_active, monthly_token_limit,
	case when billing_month = public.current_billing_month() then tokens_used_month else 0 end, balance_cny_fen`

func scanProfile(r pgx.CollectableRow) (p Profile, err error) {
	err = r.Scan(&p.ID, &p.Email, &p.DisplayName, &p.Role, &p.IsActive, &p.Limit, &p.Used, &p.Balance)
	return
}

func (s *Store) Profile(ctx context.Context, id string) (Profile, error) {
	rows, _ := s.pool.Query(ctx, `select `+profileCols+` from public.profiles where id = $1`, id)
	p, err := pgx.CollectExactlyOneRow(rows, scanProfile)
	return p, mapErr(err)
}

func (s *Store) Profiles(ctx context.Context) ([]Profile, error) {
	rows, _ := s.pool.Query(ctx, `select `+profileCols+` from public.profiles order by created_at`)
	return pgx.CollectRows(rows, scanProfile)
}

type ProfilePatch struct {
	IsActive *bool   `json:"is_active"`
	Role     *string `json:"role" binding:"omitempty,oneof=member contributor"`
	Limit    *int64  `json:"monthly_token_limit" binding:"omitempty,min=0"`
}

func (s *Store) PatchProfile(ctx context.Context, id string, p ProfilePatch) (Profile, error) {
	rows, _ := s.pool.Query(ctx, `update public.profiles set
		is_active = coalesce($2, is_active), role = coalesce($3, role),
		monthly_token_limit = coalesce($4, monthly_token_limit)
		where id = $1 returning `+profileCols, id, p.IsActive, p.Role, p.Limit)
	out, err := pgx.CollectExactlyOneRow(rows, scanProfile)
	return out, mapErr(err)
}

// ---- 模型 ----

type Model struct {
	Model           string  `json:"model"`
	Provider        string  `json:"provider"`
	UpstreamModel   *string `json:"upstream_model"`
	DisplayName     string  `json:"display_name"`
	SupportsImage   bool    `json:"supports_image"`
	SupportsPDF     bool    `json:"supports_pdf"`
	SupportsTools   bool    `json:"supports_tools"`
	ContextWindow   int     `json:"context_window"`
	MaxOutputTokens int     `json:"max_output_tokens"`
	// CNY 价格单位是“分 / 1M Token”。PricingConfigured 为 false 时不能调用或扣款。
	InputPrice        *int64  `json:"input_cny_fen_per_1m"`
	OutputPrice       *int64  `json:"output_cny_fen_per_1m"`
	CacheReadPrice    *int64  `json:"cache_read_cny_fen_per_1m"`
	CacheWritePrice   *int64  `json:"cache_write_cny_fen_per_1m"`
	PricingConfigured bool    `json:"pricing_configured"`
	Multiplier        float64 `json:"credit_multiplier"`
	SortOrder         int     `json:"sort_order"`
	IsEnabled         bool    `json:"is_enabled"`
}

const modelCols = `model, provider, upstream_model, display_name, supports_image, supports_pdf, supports_tools,
	context_window, max_output_tokens, input_cny_fen_per_1m, output_cny_fen_per_1m,
	cache_read_cny_fen_per_1m, cache_write_cny_fen_per_1m, pricing_configured,
	credit_multiplier::float8, sort_order, is_enabled`

func (s *Store) Models(ctx context.Context, all bool) ([]Model, error) {
	rows, _ := s.pool.Query(ctx, `select `+modelCols+` from public.model_pricing where is_enabled or $1 order by sort_order, model`, all)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Model])
}

func (s *Store) Model(ctx context.Context, name string) (Model, error) {
	rows, _ := s.pool.Query(ctx, `select `+modelCols+` from public.model_pricing where model = $1 and is_enabled`, name)
	m, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Model])
	return m, mapErr(err)
}

func (s *Store) UpsertModel(ctx context.Context, m Model) error {
	_, err := s.pool.Exec(ctx, `insert into public.model_pricing (model, provider, upstream_model, display_name,
		supports_image, supports_pdf, supports_tools, context_window, max_output_tokens,
		input_cny_fen_per_1m, output_cny_fen_per_1m, cache_read_cny_fen_per_1m, cache_write_cny_fen_per_1m,
		pricing_configured, credit_multiplier, sort_order, is_enabled)
		values ($1,$2,nullif($3,''),$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15::float8,$16,$17)
		on conflict (model) do update set provider=excluded.provider, upstream_model=excluded.upstream_model,
		display_name=excluded.display_name, supports_image=excluded.supports_image, supports_pdf=excluded.supports_pdf,
		supports_tools=excluded.supports_tools, context_window=excluded.context_window, max_output_tokens=excluded.max_output_tokens,
		input_cny_fen_per_1m=excluded.input_cny_fen_per_1m, output_cny_fen_per_1m=excluded.output_cny_fen_per_1m,
		cache_read_cny_fen_per_1m=excluded.cache_read_cny_fen_per_1m, cache_write_cny_fen_per_1m=excluded.cache_write_cny_fen_per_1m,
		pricing_configured=excluded.pricing_configured, credit_multiplier=excluded.credit_multiplier,
		sort_order=excluded.sort_order, is_enabled=excluded.is_enabled`,
		m.Model, m.Provider, m.UpstreamModel, m.DisplayName, m.SupportsImage, m.SupportsPDF, m.SupportsTools, m.ContextWindow,
		m.MaxOutputTokens, m.InputPrice, m.OutputPrice, m.CacheReadPrice, m.CacheWritePrice, m.PricingConfigured,
		m.Multiplier, m.SortOrder, m.IsEnabled)
	return err
}

// ---- Key 池 ----

func (s *Store) ActiveKeys(ctx context.Context) ([]keypool.Record, error) {
	rows, _ := s.pool.Query(ctx, `select k.id::text, k.provider, k.label, k.api_key_encrypted, coalesce(k.base_url,''), coalesce(k.proxy_url,''),
		k.openai_api, k.priority, k.weight, coalesce(k.rpm_limit,0), k.cooldown_until, coalesce(k.owner_id::text,''), k.allowed_models,
		k.monthly_token_limit, k.revenue_share_bp
		from public.provider_keys k where k.status = 'active' and (k.owner_id is null or exists (
			select 1 from public.profiles p where p.id = k.owner_id and p.is_active))`)
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (k keypool.Record, err error) {
		var cd *time.Time
		err = r.Scan(&k.ID, &k.Provider, &k.Label, &k.Encrypted, &k.BaseURL, &k.ProxyURL, &k.OpenAIAPI, &k.Priority, &k.Weight,
			&k.RPMLimit, &cd, &k.OwnerID, &k.AllowedModels, &k.MonthlyTokenLimit, &k.RevenueShareBP)
		if cd != nil {
			k.CooldownUntil = *cd
		}
		return
	})
}

func (s *Store) ReportKeyFailure(ctx context.Context, id string, until time.Time, exhausted bool, lastErr string) error {
	_, err := s.pool.Exec(ctx, `update public.provider_keys set
		cooldown_until = greatest(cooldown_until, $2), last_error = left($3, 1000),
		status = case when $4 and status = 'active' then 'exhausted' else status end where id = $1`, id, until, lastErr, exhausted)
	return err
}

// KeyInfo 是管理界面可见的信息，不含明文或密文。
type KeyInfo struct {
	ID                string     `json:"id"`
	Provider          string     `json:"provider"`
	Label             string     `json:"label"`
	KeyHint           string     `json:"key_hint"`
	BaseURL           *string    `json:"base_url"`
	ProxyURL          *string    `json:"proxy_url"`
	OpenAIAPI         string     `json:"openai_api"`
	Priority          int        `json:"priority"`
	Weight            int        `json:"weight"`
	RPMLimit          *int       `json:"rpm_limit"`
	Status            string     `json:"status"`
	CooldownUntil     *time.Time `json:"cooldown_until"`
	LastError         *string    `json:"last_error"`
	LastUsedAt        *time.Time `json:"last_used_at"`
	OwnerID           string     `json:"owner_id"`
	OwnerEmail        string     `json:"owner_email"`
	AllowedModels     []string   `json:"allowed_models"`
	MonthlyTokenLimit *int64     `json:"monthly_token_limit"`
	RevenueShareBP    int        `json:"revenue_share_bp"`
	TokensUsedMonth   int64      `json:"tokens_used_month"`
	ChargeCNY         int64      `json:"charge_cny_fen"`
	RevenuePending    int64      `json:"revenue_pending_cny_fen"`
	RevenuePaid       int64      `json:"revenue_paid_cny_fen"`
}

const keyCols = `k.id::text, k.provider, k.label, k.key_hint, k.base_url, k.proxy_url, k.openai_api, k.priority, k.weight, k.rpm_limit,
	k.status, k.cooldown_until, k.last_error, k.last_used_at, coalesce(k.owner_id::text,''),
	coalesce((select email from public.profiles p where p.id = k.owner_id),''), k.allowed_models, k.monthly_token_limit, k.revenue_share_bp,
	(select coalesce(sum(u.charged_tokens),0)::bigint from public.usage_logs u
		where u.provider_key_id = k.id and u.billing_month = public.current_billing_month()),
	(select coalesce(sum(u.charge_cny_fen),0)::bigint from public.usage_logs u
		where u.provider_key_id = k.id and u.billing_month = public.current_billing_month()),
	(select coalesce(sum(r.amount_cny_fen),0)::bigint from public.revenue_shares r
		where r.provider_key_id = k.id and r.status = 'pending'),
	(select coalesce(sum(r.amount_cny_fen),0)::bigint from public.revenue_shares r
		where r.provider_key_id = k.id and r.status = 'paid')`

func (s *Store) Keys(ctx context.Context) ([]KeyInfo, error) {
	rows, _ := s.pool.Query(ctx, `select `+keyCols+` from public.provider_keys k order by k.provider, k.priority, k.label`)
	return nonNil(pgx.CollectRows(rows, pgx.RowToStructByPos[KeyInfo]))
}

func (s *Store) KeyByID(ctx context.Context, id string) (KeyInfo, error) {
	rows, _ := s.pool.Query(ctx, `select `+keyCols+` from public.provider_keys k where k.id = $1`, id)
	k, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[KeyInfo])
	return k, mapErr(err)
}

func (s *Store) CreateKey(ctx context.Context, k KeyInfo, encrypted string) error {
	_, err := s.pool.Exec(ctx, `insert into public.provider_keys
		(id, provider, label, api_key_encrypted, key_hint, base_url, proxy_url, openai_api, priority, weight, rpm_limit,
		 owner_id, allowed_models, monthly_token_limit, revenue_share_bp)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,nullif($12,'')::uuid,$13,$14,$15)`,
		k.ID, k.Provider, k.Label, encrypted, k.KeyHint, k.BaseURL, k.ProxyURL, k.OpenAIAPI, k.Priority, k.Weight, k.RPMLimit,
		k.OwnerID, k.AllowedModels, k.MonthlyTokenLimit, k.RevenueShareBP)
	return mapErr(err)
}

// KeyPatch 中 nil 表示不修改；OwnerID 为空串表示转为平台 Key，MonthlyTokenLimit 为 0 表示不限。
type KeyPatch struct {
	Label             *string   `json:"label" binding:"omitempty,min=1,max=100"`
	Status            *string   `json:"status" binding:"omitempty,oneof=active disabled"`
	BaseURL           *string   `json:"base_url"`
	ProxyURL          *string   `json:"proxy_url"`
	OpenAIAPI         *string   `json:"openai_api" binding:"omitempty,oneof=responses chat_completions"`
	Priority          *int      `json:"priority"`
	Weight            *int      `json:"weight" binding:"omitempty,min=1,max=1000"`
	RPMLimit          *int      `json:"rpm_limit" binding:"omitempty,min=0"`
	OwnerID           *string   `json:"owner_id"`
	AllowedModels     *[]string `json:"allowed_models"`
	MonthlyTokenLimit *int64    `json:"monthly_token_limit" binding:"omitempty,min=0"`
	RevenueShareBP    *int      `json:"revenue_share_bp" binding:"omitempty,min=0,max=10000"`
}

// PatchKey 将状态设为 active 时同时清除冷却和错误。
func (s *Store) PatchKey(ctx context.Context, id string, p KeyPatch) (KeyInfo, error) {
	var owner any
	if p.OwnerID != nil {
		owner = *p.OwnerID
	}
	var models any
	if p.AllowedModels != nil {
		models = *p.AllowedModels
	}
	rows, _ := s.pool.Query(ctx, `update public.provider_keys k set
		label = coalesce($2, k.label), status = coalesce($3, k.status),
		base_url = case when $4::text is null then k.base_url else nullif($4, '') end,
		proxy_url = case when $5::text is null then k.proxy_url else nullif($5, '') end,
		openai_api = coalesce($6, k.openai_api), priority = coalesce($7, k.priority), weight = coalesce($8, k.weight),
		rpm_limit = case when $9::int is null then k.rpm_limit else nullif($9, 0) end,
		owner_id = case when $10::text is null then k.owner_id else nullif($10, '')::uuid end,
		allowed_models = case when $11::text[] is null then k.allowed_models else $11::text[] end,
		monthly_token_limit = case when $12::bigint is null then k.monthly_token_limit else nullif($12, 0) end,
		revenue_share_bp = coalesce($13, k.revenue_share_bp),
		cooldown_until = case when $3 = 'active' then null else k.cooldown_until end,
		last_error = case when $3 = 'active' then null else k.last_error end
		where k.id = $1 returning `+keyCols,
		id, p.Label, p.Status, p.BaseURL, p.ProxyURL, p.OpenAIAPI, p.Priority, p.Weight, p.RPMLimit,
		owner, models, p.MonthlyTokenLimit, p.RevenueShareBP)
	k, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[KeyInfo])
	return k, mapErr(err)
}

// DeleteKey 返回被删除 Key 的名称，供操作日志使用。
func (s *Store) DeleteKey(ctx context.Context, id string) (name string, err error) {
	err = s.pool.QueryRow(ctx, `delete from public.provider_keys where id = $1 returning provider || ' / ' || label`, id).Scan(&name)
	return name, mapErr(err)
}

// ---- 用量 ----

type UsageRow struct {
	Key           string `json:"key"`
	Requests      int64  `json:"requests"`
	Input         int64  `json:"input_tokens"`
	Output        int64  `json:"output_tokens"`
	CacheRead     int64  `json:"cache_read_tokens"`
	CacheCreation int64  `json:"cache_creation_tokens"`
	Charged       int64  `json:"charged_tokens"`
	Cost          int64  `json:"cost_micro_usd"` // 仅旧历史账单；新请求为 0
	CostCNY       int64  `json:"cost_cny_fen"`
}

var usageDims = map[string]string{
	"user": "user_email", "model": "model", "provider": "provider",
	"key": "provider || ' / ' || provider_key_label", "total": "'total'",
	"day":     "to_char(created_at at time zone 'UTC', 'YYYY-MM-DD')",
	"api_key": "case when api_key_name = '' then '（客户端对话）' else user_email || ' / ' || api_key_name end",
}

// Usage 按维度汇总；userID 为空表示全队，month 为空表示当月。
func (s *Store) Usage(ctx context.Context, dim, month, userID string) ([]UsageRow, error) {
	rows, _ := s.pool.Query(ctx, `select `+usageDims[dim]+` as k, count(*), coalesce(sum(input_tokens),0)::bigint,
		coalesce(sum(output_tokens),0)::bigint, coalesce(sum(cache_read_tokens),0)::bigint, coalesce(sum(cache_creation_tokens),0)::bigint,
		coalesce(sum(charged_tokens),0)::bigint, coalesce(sum(cost_micro_usd),0)::bigint, coalesce(sum(charge_cny_fen),0)::bigint
		from public.usage_logs where billing_month = coalesce(nullif($1,''), public.current_billing_month())
		and ($2 = '' or user_id = nullif($2,'')::uuid) group by k order by 9 desc, k`, month, userID)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[UsageRow])
	if out == nil {
		out = []UsageRow{}
	}
	return out, err
}
