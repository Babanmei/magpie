package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- 用户 API Key ----

type APIKey struct {
	ID            string     `json:"id"`
	UserID        string     `json:"user_id"`
	UserEmail     string     `json:"user_email"`
	Name          string     `json:"name"`
	KeyHint       string     `json:"key_hint"`
	AllowedModels []string   `json:"allowed_models"`
	MonthlyLimit  *int64     `json:"monthly_token_limit"`
	RPMLimit      *int       `json:"rpm_limit"`
	IsActive      bool       `json:"is_active"`
	AdminDisabled bool       `json:"disabled_by_admin"`
	ExpiresAt     *time.Time `json:"expires_at"`
	LastUsedAt    *time.Time `json:"last_used_at"`
	CreatedAt     time.Time  `json:"created_at"`
	Used          int64      `json:"tokens_used_month"`
}

func (k APIKey) Usable() bool {
	return k.IsActive && !k.AdminDisabled && (k.ExpiresAt == nil || k.ExpiresAt.After(time.Now()))
}

const maxAPIKeysPerUser = 50

var ErrTooManyKeys = errors.New("API Key 数量已达上限")

const apiKeySelect = `select k.id::text, k.user_id::text, p.email, k.name, k.key_hint, k.allowed_models, k.monthly_token_limit, k.rpm_limit,
	k.is_active, k.disabled_by_admin, k.expires_at, k.last_used_at, k.created_at,
	(select coalesce(sum(charged_tokens),0)::bigint from public.usage_logs u where u.api_key_id = k.id and u.billing_month = public.current_billing_month())
	from public.api_keys k join public.profiles p on p.id = k.user_id `

// APIKeys 列出 Key；userID 为空表示全员。
func (s *Store) APIKeys(ctx context.Context, userID string) ([]APIKey, error) {
	rows, _ := s.pool.Query(ctx, apiKeySelect+`where $1 = '' or k.user_id = nullif($1,'')::uuid order by k.created_at desc`, userID)
	return nonNil(pgx.CollectRows(rows, pgx.RowToStructByPos[APIKey]))
}

func (s *Store) apiKey(ctx context.Context, where string, arg any) (APIKey, error) {
	rows, _ := s.pool.Query(ctx, apiKeySelect+where, arg)
	k, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[APIKey])
	return k, mapErr(err)
}

// APIKeyByHash 用于鉴权，并顺带更新最近使用时间（最多每分钟写一次）。
func (s *Store) APIKeyByHash(ctx context.Context, hash []byte) (APIKey, error) {
	k, err := s.apiKey(ctx, `where k.key_hash = $1`, hash)
	if err == nil && (k.LastUsedAt == nil || time.Since(*k.LastUsedAt) > time.Minute) {
		_, err = s.pool.Exec(ctx, `update public.api_keys set last_used_at = now() where id = $1`, k.ID)
	}
	return k, err
}

func (s *Store) CreateAPIKey(ctx context.Context, k APIKey, hash []byte) (APIKey, error) {
	var id string
	err := s.pool.QueryRow(ctx, `insert into public.api_keys (user_id, name, key_hash, key_hint, allowed_models, monthly_token_limit, rpm_limit, expires_at)
		select $1::uuid,$2,$3,$4,$5,$6,$7,$8 where (select count(*) from public.api_keys where user_id = $1::uuid) < $9 returning id::text`,
		k.UserID, k.Name, hash, k.KeyHint, k.AllowedModels, k.MonthlyLimit, k.RPMLimit, k.ExpiresAt, maxAPIKeysPerUser).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return APIKey{}, ErrTooManyKeys
	}
	if err != nil {
		return APIKey{}, err
	}
	return s.apiKey(ctx, `where k.id = $1`, id)
}

// APIKeySettings 是本人可修改的全部字段，更新时整体覆盖。
type APIKeySettings struct {
	Name          string     `json:"name" binding:"required,max=100"`
	AllowedModels []string   `json:"allowed_models" binding:"max=200"`
	MonthlyLimit  *int64     `json:"monthly_token_limit" binding:"omitempty,min=1"`
	RPMLimit      *int       `json:"rpm_limit" binding:"omitempty,min=1,max=1000000"`
	IsActive      *bool      `json:"is_active"`
	ExpiresAt     *time.Time `json:"expires_at"`
}

func (s *Store) UpdateAPIKey(ctx context.Context, userID, id string, p APIKeySettings) (APIKey, error) {
	tag, err := s.pool.Exec(ctx, `update public.api_keys set name=$3, allowed_models=$4, monthly_token_limit=$5, rpm_limit=$6,
		is_active=coalesce($7, is_active), expires_at=$8 where id=$1 and user_id=$2`,
		id, userID, p.Name, p.AllowedModels, p.MonthlyLimit, p.RPMLimit, p.IsActive, p.ExpiresAt)
	if err != nil {
		return APIKey{}, err
	}
	if tag.RowsAffected() == 0 {
		return APIKey{}, ErrNotFound
	}
	return s.apiKey(ctx, `where k.id = $1`, id)
}

func (s *Store) DeleteAPIKey(ctx context.Context, userID, id string) error {
	return s.execOne(ctx, `delete from public.api_keys where id = $1 and user_id = $2`, id, userID)
}

func (s *Store) SetAPIKeyAdminDisabled(ctx context.Context, id string, disabled bool) (APIKey, error) {
	if err := s.execOne(ctx, `update public.api_keys set disabled_by_admin = $2 where id = $1`, id, disabled); err != nil {
		return APIKey{}, err
	}
	return s.apiKey(ctx, `where k.id = $1`, id)
}

func (s *Store) execOne(ctx context.Context, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// ---- 设置与邀请 ----

func (s *Store) PublicSignup(ctx context.Context) (on bool, err error) {
	err = s.pool.QueryRow(ctx, `select public_signup from public.app_settings`).Scan(&on)
	return
}

func (s *Store) SetPublicSignup(ctx context.Context, on bool) error {
	return s.execOne(ctx, `update public.app_settings set public_signup = $1, updated_at = now()`, on)
}

type Invitation struct {
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	Limit     int64     `json:"monthly_token_limit"`
	UserID    *string   `json:"user_id"`
	InvitedBy string    `json:"invited_by"`
	CreatedAt time.Time `json:"created_at"`
	Accepted  bool      `json:"accepted"`
}

func (s *Store) Invitations(ctx context.Context) ([]Invitation, error) {
	rows, _ := s.pool.Query(ctx, `select i.email, i.role, i.monthly_token_limit, i.user_id::text, i.invited_by, i.created_at,
		coalesce(u.email_confirmed_at is not null, false)
		from public.invitations i left join auth.users u on u.id = i.user_id where i.user_id is not null order by i.created_at desc`)
	return nonNil(pgx.CollectRows(rows, pgx.RowToStructByPos[Invitation]))
}

// OpenInvitation 登记邀请并打开一个短暂的建号窗口。
// 邮箱已被他人自行注册时返回 ErrConflict：对方可能预设了密码，不能把邀请直接套在那个账号上。
func (s *Store) OpenInvitation(ctx context.Context, i Invitation) error {
	tag, err := s.pool.Exec(ctx, `insert into public.invitations as i (email, role, monthly_token_limit, invited_by, expires_at)
		select $1,$2,$3,$4, now() + interval '2 minutes'
		where not exists (select 1 from public.profiles p where lower(p.email) = $1
			and not exists (select 1 from public.invitations x join auth.users u on u.id = x.user_id
				where x.user_id = p.id and u.email_confirmed_at is null))
		on conflict (email) do update set role=excluded.role, monthly_token_limit=excluded.monthly_token_limit,
			invited_by=excluded.invited_by, expires_at=excluded.expires_at, created_at=now()`, i.Email, i.Role, i.Limit, i.InvitedBy)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

// CompleteInvitation 在账号建好后绑定用户、按邀请内容开通，并关闭建号窗口。
func (s *Store) CompleteInvitation(ctx context.Context, email, userID string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var role string
		var limit int64
		if err := tx.QueryRow(ctx, `update public.invitations set user_id = $2, expires_at = now() where email = $1
			returning role, monthly_token_limit`, email, userID).Scan(&role, &limit); err != nil {
			return mapErr(err)
		}
		_, err := tx.Exec(ctx, `update public.profiles set is_active = true, role = $2, monthly_token_limit = $3 where id = $1`, userID, role, limit)
		return err
	})
}

// AbortInvitation 在建号失败时关闭窗口；已绑定账号的旧邀请保留。
func (s *Store) AbortInvitation(ctx context.Context, email string) error {
	_, err := s.pool.Exec(ctx, `with d as (delete from public.invitations where email = $1 and user_id is null)
		update public.invitations set expires_at = now() where email = $1 and user_id is not null`, email)
	return err
}

// PendingInvitee 返回尚未接受邀请的账号，供撤销使用。
func (s *Store) PendingInvitee(ctx context.Context, email string) (id string, err error) {
	err = s.pool.QueryRow(ctx, `select i.user_id::text from public.invitations i join auth.users u on u.id = i.user_id
		where i.email = $1 and u.email_confirmed_at is null`, email).Scan(&id)
	return id, mapErr(err)
}

// ---- 操作日志 ----

type AuditLog struct {
	ID        int64           `json:"id"`
	Admin     string          `json:"admin_email"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Detail    json.RawMessage `json:"detail"`
	CreatedAt time.Time       `json:"created_at"`
}

func (s *Store) AddAudit(ctx context.Context, adminID, email, action, target string, detail []byte) error {
	_, err := s.pool.Exec(ctx, `insert into public.audit_logs (admin_id, admin_email, action, target, detail) values ($1,$2,$3,$4,$5)`,
		adminID, email, action, target, detail)
	return err
}

// AuditLogs 按时间倒序分页；before 为 0 表示从最新开始。
func (s *Store) AuditLogs(ctx context.Context, before int64, limit int) ([]AuditLog, error) {
	rows, _ := s.pool.Query(ctx, `select id, admin_email, action, target, detail, created_at from public.audit_logs
		where $1 = 0 or id < $1 order by id desc limit $2`, before, limit)
	return nonNil(pgx.CollectRows(rows, pgx.RowToStructByPos[AuditLog]))
}

// ---- 流水导出 ----

type UsageLog struct {
	CreatedAt                             time.Time
	Email, APIKey                         string
	Provider, Model, ProviderKey          string
	Input, Output, CacheRead, CacheCreate int64
	Charged, Cost, CostCNY                int64
	Estimated                             bool
}

// EachUsageLog 逐行回调，避免把整月流水读进内存。
func (s *Store) EachUsageLog(ctx context.Context, month string, fn func(UsageLog) error) error {
	rows, _ := s.pool.Query(ctx, `select created_at, user_email, api_key_name, provider, model, provider_key_label, input_tokens::bigint,
		output_tokens::bigint, cache_read_tokens::bigint, cache_creation_tokens::bigint, charged_tokens, cost_micro_usd, charge_cny_fen, is_estimated
		from public.usage_logs where billing_month = coalesce(nullif($1,''), public.current_billing_month()) order by id`, month)
	defer rows.Close()
	for rows.Next() {
		l, err := pgx.RowToStructByPos[UsageLog](rows)
		if err != nil {
			return err
		}
		if err := fn(l); err != nil {
			return err
		}
	}
	return rows.Err()
}

func nonNil[T any](v []T, err error) ([]T, error) {
	if v == nil {
		v = []T{}
	}
	return v, err
}
