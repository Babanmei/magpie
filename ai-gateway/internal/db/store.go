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

type Store struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, url string) (*Store, error) {
	p, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, fmt.Errorf("连接数据库失败: %w", err)
	}
	return &Store{p}, nil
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
}

const profileCols = `id::text, email, display_name, role, is_active, monthly_token_limit,
	case when billing_month = public.current_billing_month() then tokens_used_month else 0 end`

func scanProfile(r pgx.CollectableRow) (p Profile, err error) {
	err = r.Scan(&p.ID, &p.Email, &p.DisplayName, &p.Role, &p.IsActive, &p.Limit, &p.Used)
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
	Role     *string `json:"role" binding:"omitempty,oneof=admin member"`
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
	Provider        string  `json:"provider" binding:"required,oneof=anthropic openai google"`
	UpstreamModel   *string `json:"upstream_model"`
	DisplayName     string  `json:"display_name" binding:"required"`
	SupportsImage   bool    `json:"supports_image"`
	SupportsPDF     bool    `json:"supports_pdf"`
	SupportsTools   bool    `json:"supports_tools"`
	ContextWindow   int     `json:"context_window" binding:"required,min=1"`
	MaxOutputTokens int     `json:"max_output_tokens" binding:"required,min=1"`
	InputPrice      int64   `json:"input_micro_usd_per_1m" binding:"min=0"`
	OutputPrice     int64   `json:"output_micro_usd_per_1m" binding:"min=0"`
	CacheReadPrice  int64   `json:"cache_read_micro_usd_per_1m" binding:"min=0"`
	CacheWritePrice int64   `json:"cache_write_micro_usd_per_1m" binding:"min=0"`
	Multiplier      float64 `json:"credit_multiplier" binding:"min=0,max=9999"`
	SortOrder       int     `json:"sort_order"`
	IsEnabled       bool    `json:"is_enabled"`
}

const modelCols = `model, provider, upstream_model, display_name, supports_image, supports_pdf, supports_tools,
	context_window, max_output_tokens, input_micro_usd_per_1m, output_micro_usd_per_1m,
	cache_read_micro_usd_per_1m, cache_write_micro_usd_per_1m, credit_multiplier::float8, sort_order, is_enabled`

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
		supports_image, supports_pdf, supports_tools, context_window, max_output_tokens, input_micro_usd_per_1m,
		output_micro_usd_per_1m, cache_read_micro_usd_per_1m, cache_write_micro_usd_per_1m, credit_multiplier, sort_order, is_enabled)
		values ($1,$2,nullif($3,''),$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::float8,$15,$16)
		on conflict (model) do update set provider=excluded.provider, upstream_model=excluded.upstream_model,
		display_name=excluded.display_name, supports_image=excluded.supports_image, supports_pdf=excluded.supports_pdf,
		supports_tools=excluded.supports_tools, context_window=excluded.context_window, max_output_tokens=excluded.max_output_tokens,
		input_micro_usd_per_1m=excluded.input_micro_usd_per_1m, output_micro_usd_per_1m=excluded.output_micro_usd_per_1m,
		cache_read_micro_usd_per_1m=excluded.cache_read_micro_usd_per_1m, cache_write_micro_usd_per_1m=excluded.cache_write_micro_usd_per_1m,
		credit_multiplier=excluded.credit_multiplier, sort_order=excluded.sort_order, is_enabled=excluded.is_enabled`,
		m.Model, m.Provider, m.UpstreamModel, m.DisplayName, m.SupportsImage, m.SupportsPDF, m.SupportsTools, m.ContextWindow,
		m.MaxOutputTokens, m.InputPrice, m.OutputPrice, m.CacheReadPrice, m.CacheWritePrice, m.Multiplier, m.SortOrder, m.IsEnabled)
	return err
}

// ---- Key 池 ----

func (s *Store) ActiveKeys(ctx context.Context) ([]keypool.Record, error) {
	rows, _ := s.pool.Query(ctx, `select id::text, provider, label, api_key_encrypted, coalesce(base_url,''), coalesce(proxy_url,''),
		openai_api, priority, weight, coalesce(rpm_limit,0), cooldown_until from public.provider_keys where status = 'active'`)
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (k keypool.Record, err error) {
		var cd *time.Time
		err = r.Scan(&k.ID, &k.Provider, &k.Label, &k.Encrypted, &k.BaseURL, &k.ProxyURL, &k.OpenAIAPI, &k.Priority, &k.Weight, &k.RPMLimit, &cd)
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
	ID            string     `json:"id"`
	Provider      string     `json:"provider"`
	Label         string     `json:"label"`
	KeyHint       string     `json:"key_hint"`
	BaseURL       *string    `json:"base_url"`
	ProxyURL      *string    `json:"proxy_url"`
	OpenAIAPI     string     `json:"openai_api"`
	Priority      int        `json:"priority"`
	Weight        int        `json:"weight"`
	RPMLimit      *int       `json:"rpm_limit"`
	Status        string     `json:"status"`
	CooldownUntil *time.Time `json:"cooldown_until"`
	LastError     *string    `json:"last_error"`
	LastUsedAt    *time.Time `json:"last_used_at"`
}

const keyCols = `id::text, provider, label, key_hint, base_url, proxy_url, openai_api, priority, weight, rpm_limit,
	status, cooldown_until, last_error, last_used_at`

func (s *Store) Keys(ctx context.Context) ([]KeyInfo, error) {
	rows, _ := s.pool.Query(ctx, `select `+keyCols+` from public.provider_keys order by provider, priority, label`)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[KeyInfo])
}

func (s *Store) CreateKey(ctx context.Context, k KeyInfo, encrypted string) error {
	_, err := s.pool.Exec(ctx, `insert into public.provider_keys
		(id, provider, label, api_key_encrypted, key_hint, base_url, proxy_url, openai_api, priority, weight, rpm_limit)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		k.ID, k.Provider, k.Label, encrypted, k.KeyHint, k.BaseURL, k.ProxyURL, k.OpenAIAPI, k.Priority, k.Weight, k.RPMLimit)
	return mapErr(err)
}

// KeyPatch 中 nil 表示不修改；BaseURL / ProxyURL 传空串、RPMLimit 传 0 表示清除。
type KeyPatch struct {
	Label     *string `json:"label" binding:"omitempty,min=1,max=100"`
	Status    *string `json:"status" binding:"omitempty,oneof=active disabled"`
	BaseURL   *string `json:"base_url"`
	ProxyURL  *string `json:"proxy_url"`
	OpenAIAPI *string `json:"openai_api" binding:"omitempty,oneof=responses chat_completions"`
	Priority  *int    `json:"priority"`
	Weight    *int    `json:"weight" binding:"omitempty,min=1,max=1000"`
	RPMLimit  *int    `json:"rpm_limit" binding:"omitempty,min=0"`
}

// PatchKey 将状态设为 active 时同时清除冷却和错误。
func (s *Store) PatchKey(ctx context.Context, id string, p KeyPatch) (KeyInfo, error) {
	rows, _ := s.pool.Query(ctx, `update public.provider_keys set
		label = coalesce($2, label), status = coalesce($3, status),
		base_url = case when $4::text is null then base_url else nullif($4, '') end,
		proxy_url = case when $5::text is null then proxy_url else nullif($5, '') end,
		openai_api = coalesce($6, openai_api), priority = coalesce($7, priority), weight = coalesce($8, weight),
		rpm_limit = case when $9::int is null then rpm_limit else nullif($9, 0) end,
		cooldown_until = case when $3 = 'active' then null else cooldown_until end,
		last_error = case when $3 = 'active' then null else last_error end
		where id = $1 returning `+keyCols, id, p.Label, p.Status, p.BaseURL, p.ProxyURL, p.OpenAIAPI, p.Priority, p.Weight, p.RPMLimit)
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
	Cost          int64  `json:"cost_micro_usd"`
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
		coalesce(sum(charged_tokens),0)::bigint, coalesce(sum(cost_micro_usd),0)::bigint
		from public.usage_logs where billing_month = coalesce(nullif($1,''), public.current_billing_month())
		and ($2 = '' or user_id = nullif($2,'')::uuid) group by k order by 8 desc, k`, month, userID)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[UsageRow])
	if out == nil {
		out = []UsageRow{}
	}
	return out, err
}
