package db

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrProviderKeyUnavailable = errors.New("贡献 Key 不可用")

// Wallet.balance 是已结算余额；available 扣除所有进行中的 RMB 预占。
type Wallet struct {
	Balance   int64  `json:"balance_cny_fen"`
	Available int64  `json:"available_cny_fen"`
	Reserved  int64  `json:"reserved_cny_fen"`
	Currency  string `json:"currency"`
}

type WalletTransaction struct {
	ID           int64     `json:"id"`
	RequestID    *string   `json:"request_id"`
	OrderID      *string   `json:"order_id"`
	Kind         string    `json:"kind"`
	Amount       int64     `json:"amount_cny_fen"`
	BalanceAfter int64     `json:"balance_after_cny_fen"`
	Note         string    `json:"note"`
	CreatedAt    time.Time `json:"created_at"`
}

func (s *Store) Wallet(ctx context.Context, userID string) (Wallet, error) {
	var w Wallet
	err := s.pool.QueryRow(ctx, `select p.balance_cny_fen,
		coalesce((select sum(r.reserved_cny_fen) from public.chat_requests r
			where r.user_id = p.id and r.status = 'running' and r.expires_at > now()),0)::bigint
		from public.profiles p where p.id = $1`, userID).Scan(&w.Balance, &w.Reserved)
	w.Available = max(0, w.Balance-w.Reserved)
	w.Currency = "CNY"
	return w, mapErr(err)
}

func (s *Store) WalletTransactions(ctx context.Context, userID string, limit int) ([]WalletTransaction, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, _ := s.pool.Query(ctx, `select t.id, t.request_id::text, t.order_id::text, t.kind, t.amount_cny_fen,
		t.balance_after_cny_fen, t.note, t.created_at from public.wallet_transactions t
		where t.user_id = $1 order by t.id desc limit $2`, userID, limit)
	return nonNil(pgx.CollectRows(rows, pgx.RowToStructByPos[WalletTransaction]))
}

type PaymentOrder struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	UserEmail string     `json:"user_email"`
	Provider  string     `json:"provider"`
	Amount    int64      `json:"amount_cny_fen"`
	Currency  string     `json:"currency"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	PaidAt    *time.Time `json:"paid_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

const paymentOrderCols = `o.id::text, o.user_id::text, coalesce(p.email,''), o.provider, o.amount_cny_fen,
	o.currency, o.status, o.created_at, o.paid_at, o.updated_at`

func (s *Store) PaymentOrderByID(ctx context.Context, id string) (PaymentOrder, error) {
	rows, _ := s.pool.Query(ctx, `select `+paymentOrderCols+` from public.payment_orders o
		left join public.profiles p on p.id = o.user_id where o.id = $1`, id)
	o, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[PaymentOrder])
	return o, mapErr(err)
}

func (s *Store) Payments(ctx context.Context) ([]PaymentOrder, error) {
	rows, _ := s.pool.Query(ctx, `select `+paymentOrderCols+` from public.payment_orders o
		left join public.profiles p on p.id = o.user_id order by o.created_at desc limit 200`)
	return nonNil(pgx.CollectRows(rows, pgx.RowToStructByPos[PaymentOrder]))
}

func (s *Store) CreatePaymentOrder(ctx context.Context, userID string, amount int64) (PaymentOrder, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `select exists(select 1 from public.profiles where id = $1)`, userID).Scan(&exists); err != nil {
		return PaymentOrder{}, err
	}
	if !exists {
		return PaymentOrder{}, ErrNotFound
	}
	id := uuid.NewString()
	_, err := s.pool.Exec(ctx, `insert into public.payment_orders
		(id, user_id, amount_cny_fen, idempotency_key) values ($1,$2,$3,$4)`, id, userID, amount, uuid.NewString())
	if err != nil {
		return PaymentOrder{}, mapErr(err)
	}
	return s.PaymentOrderByID(ctx, id)
}

// CompletePayment 原子完成 mock 充值并入账；重复调用不会重复充值。
func (s *Store) CompletePayment(ctx context.Context, orderID string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var userID string
		var amount int64
		var status string
		if err := tx.QueryRow(ctx, `select user_id::text, amount_cny_fen, status from public.payment_orders where id = $1 for update`, orderID).
			Scan(&userID, &amount, &status); err != nil {
			return mapErr(err)
		}
		if status == "paid" {
			return nil
		}
		if status != "pending" {
			return ErrConflict
		}
		var balance int64
		if err := tx.QueryRow(ctx, `select balance_cny_fen from public.profiles where id = $1 for update`, userID).Scan(&balance); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		balance += amount
		if _, err := tx.Exec(ctx, `update public.profiles set balance_cny_fen = $2 where id = $1`, userID, balance); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into public.wallet_transactions
			(user_id, order_id, kind, amount_cny_fen, balance_after_cny_fen, note)
			values ($1,$2,'recharge',$3,$4,'总管理员手动完成微信 RMB mock 充值')`, userID, orderID, amount, balance); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update public.payment_orders set status = 'paid', paid_at = now(), updated_at = now() where id = $1`, orderID)
		return err
	})
}

func (s *Store) CancelPayment(ctx context.Context, orderID string) error {
	return s.execOne(ctx, `update public.payment_orders set status = 'cancelled', updated_at = now() where id = $1 and status = 'pending'`, orderID)
}

// ----.contribution 用量与分成 ----

type ContributionKey struct {
	ID                string   `json:"id"`
	Provider          string   `json:"provider"`
	Label             string   `json:"label"`
	KeyHint           string   `json:"key_hint"`
	Status            string   `json:"status"`
	OwnerID           string   `json:"owner_id"`
	OwnerEmail        string   `json:"owner_email"`
	AllowedModels     []string `json:"allowed_models"`
	MonthlyTokenLimit *int64   `json:"monthly_token_limit"`
	RevenueShareBP    int      `json:"revenue_share_bp"`
	BaseURL           *string  `json:"base_url"`
	OpenAIAPI         string   `json:"openai_api"`
	UsedTokens        int64    `json:"tokens_used_month"`
	ChargeCNY         int64    `json:"charge_cny_fen"`
	PendingCNY        int64    `json:"pending_cny_fen"`
	PaidCNY           int64    `json:"paid_cny_fen"`
}

type ContributionUser struct {
	UserID          string `json:"user_id"`
	Email           string `json:"email"`
	Requests        int64  `json:"requests"`
	ChargedTokens   int64  `json:"charged_tokens"`
	ChargeCNY       int64  `json:"charge_cny_fen"`
	RevenueShareCNY int64  `json:"revenue_share_cny_fen"`
}

// ContributionUserTotal 是跨账月的累计统计，独立于原有的本月 users 字段。
type ContributionUserTotal struct {
	UserID             string `json:"user_id"`
	Email              string `json:"email"`
	TotalChargedTokens int64  `json:"total_charged_tokens"`
	TotalChargeCNY     int64  `json:"total_charge_cny_fen"`
}

type Contributions struct {
	Keys       []ContributionKey       `json:"keys"`
	Users      []ContributionUser      `json:"users"`
	TotalUsers []ContributionUserTotal `json:"total_users"`
}

const contributionKeyCols = `k.id::text, k.provider, k.label, k.key_hint, k.status, coalesce(k.owner_id::text,''),
	coalesce((select email from public.profiles p where p.id = k.owner_id),''), k.allowed_models, k.monthly_token_limit, k.revenue_share_bp,
	k.base_url, k.openai_api,
	coalesce((select sum(u.charged_tokens) from public.usage_logs u
		where u.provider_key_id = k.id and u.billing_month = public.current_billing_month()),0)::bigint,
	coalesce((select sum(u.charge_cny_fen) from public.usage_logs u
		where u.provider_key_id = k.id and u.billing_month = public.current_billing_month()),0)::bigint,
	coalesce((select sum(r.amount_cny_fen) from public.revenue_shares r
		where r.provider_key_id = k.id and r.status = 'pending'),0)::bigint,
	coalesce((select sum(r.amount_cny_fen) from public.revenue_shares r
		where r.provider_key_id = k.id and r.status = 'paid'),0)::bigint`

// ContributionKeyByID 只返回归属给 ownerID 的 Key；其他用户的 Key 返回 ErrNotFound。
func (s *Store) ContributionKeyByID(ctx context.Context, ownerID, id string) (ContributionKey, error) {
	rows, _ := s.pool.Query(ctx, `select `+contributionKeyCols+` from public.provider_keys k
		where k.id = $1 and k.owner_id = $2::uuid`, id, ownerID)
	k, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[ContributionKey])
	return k, mapErr(err)
}

// Contributions ownerID 为空表示管理员查看全部贡献 Key。
func (s *Store) Contributions(ctx context.Context, ownerID string) (Contributions, error) {
	var out Contributions
	rows, _ := s.pool.Query(ctx, `select `+contributionKeyCols+` from public.provider_keys k
		where k.owner_id is not null and ($1 = '' or k.owner_id = $1::uuid)
		order by k.created_at desc`, ownerID)
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ContributionKey])
	if err != nil {
		return out, err
	}
	// users 保持原有“当前账月”语义，供管理员分成页面和旧客户端使用。
	rows, _ = s.pool.Query(ctx, `select coalesce(u.user_id::text,''), u.user_email, count(*),
		coalesce(sum(u.charged_tokens),0)::bigint, coalesce(sum(u.charge_cny_fen),0)::bigint,
		coalesce(sum(u.revenue_share_cny_fen),0)::bigint
		from public.usage_logs u join public.provider_keys k on k.id = u.provider_key_id
		where k.owner_id is not null and ($1 = '' or k.owner_id = $1::uuid)
		and u.billing_month = public.current_billing_month()
		group by u.user_id, u.user_email order by sum(u.charge_cny_fen) desc, u.user_email`, ownerID)
	users, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ContributionUser])
	if err != nil {
		return out, err
	}
	// total_users 额外提供跨账月的每用户累计 Token 和费用。
	rows, _ = s.pool.Query(ctx, `select coalesce(u.user_id::text,''), u.user_email,
		coalesce(sum(u.charged_tokens),0)::bigint, coalesce(sum(u.charge_cny_fen),0)::bigint
		from public.usage_logs u join public.provider_keys k on k.id = u.provider_key_id
		where k.owner_id is not null and ($1 = '' or k.owner_id = $1::uuid)
		group by u.user_id, u.user_email order by sum(u.charge_cny_fen) desc, u.user_email`, ownerID)
	totalUsers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ContributionUserTotal])
	if err != nil {
		return out, err
	}
	out.Keys = keys
	if out.Keys == nil {
		out.Keys = []ContributionKey{}
	}
	out.Users = users
	if out.Users == nil {
		out.Users = []ContributionUser{}
	}
	out.TotalUsers = totalUsers
	if out.TotalUsers == nil {
		out.TotalUsers = []ContributionUserTotal{}
	}
	return out, nil
}

// CreateContributionKey 在写入 Key 时自动把 member 升级为限定 contributor；
// 已有的 admin 角色不会被降低，其他角色字段也不会由客户端决定。
func (s *Store) CreateContributionKey(ctx context.Context, k KeyInfo, encrypted string) (ContributionKey, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `select role from public.profiles where id = $1 and is_active for update`, k.OwnerID).Scan(&role); err != nil {
			return mapErr(err)
		}
		_, err := tx.Exec(ctx, `insert into public.provider_keys
			(id, provider, label, api_key_encrypted, key_hint, base_url, proxy_url, openai_api, priority, weight, rpm_limit,
			 owner_id, allowed_models, monthly_token_limit, revenue_share_bp)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::uuid,$13,$14,$15)`,
			k.ID, k.Provider, k.Label, encrypted, k.KeyHint, k.BaseURL, k.ProxyURL, k.OpenAIAPI, k.Priority, k.Weight, k.RPMLimit,
			k.OwnerID, k.AllowedModels, k.MonthlyTokenLimit, k.RevenueShareBP)
		if err != nil {
			return mapErr(err)
		}
		if role == "member" {
			_, err = tx.Exec(ctx, `update public.profiles set role = 'contributor' where id = $1 and role = 'member'`, k.OwnerID)
		}
		return err
	})
	if err != nil {
		return ContributionKey{}, err
	}
	return s.ContributionKeyByID(ctx, k.OwnerID, k.ID)
}

// ContributionKeyPatch 只包含贡献者本人可以修改的字段；Encrypted 为 nil 表示保留原 Key。
type ContributionKeyPatch struct {
	Label             *string
	Status            *string
	AllowedModels     *[]string
	MonthlyTokenLimit *int64
	Encrypted         *string
	KeyHint           *string
	BaseURL           *string
	OpenAIAPI         *string
}

// UpdateContributionKey 的 WHERE 同时约束 id 和 owner_id，防止越权修改他人 Key。
func (s *Store) UpdateContributionKey(ctx context.Context, ownerID, id string, p ContributionKeyPatch) (ContributionKey, error) {
	var models any
	if p.AllowedModels != nil {
		models = *p.AllowedModels
	}
	var encrypted, hint any
	if p.Encrypted != nil {
		encrypted = *p.Encrypted
		if p.KeyHint != nil {
			hint = *p.KeyHint
		}
	}
	tag, err := s.pool.Exec(ctx, `update public.provider_keys k set
		label = coalesce($3, k.label), status = coalesce($4, k.status),
		allowed_models = case when $5::text[] is null then k.allowed_models else $5::text[] end,
		monthly_token_limit = case when $6::bigint is null then k.monthly_token_limit else $6::bigint end,
		api_key_encrypted = case when $7::text is null then k.api_key_encrypted else $7::text end,
		key_hint = case when $8::text is null then k.key_hint else $8::text end,
		base_url = case when $9::text is null then k.base_url else nullif($9, '') end,
		openai_api = coalesce($10, k.openai_api),
		cooldown_until = case when $4 = 'active' and (k.status <> 'active' or $7::text is not null) then null else k.cooldown_until end,
		last_error = case when $4 = 'active' and (k.status <> 'active' or $7::text is not null) then null else k.last_error end
		where k.id = $1 and k.owner_id = $2::uuid`, id, ownerID, p.Label, p.Status, models, p.MonthlyTokenLimit, encrypted, hint, p.BaseURL, p.OpenAIAPI)
	if err != nil {
		return ContributionKey{}, mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ContributionKey{}, ErrNotFound
	}
	return s.ContributionKeyByID(ctx, ownerID, id)
}

// DeleteContributionKey 删除本人 Key；最后一把贡献 Key 被删除后恢复 member，admin 保持不变。
func (s *Store) DeleteContributionKey(ctx context.Context, ownerID, id string) (name string, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `select role from public.profiles where id = $1 for update`, ownerID).Scan(&role); err != nil {
			return mapErr(err)
		}
		if err := tx.QueryRow(ctx, `delete from public.provider_keys where id = $1 and owner_id = $2::uuid
			returning provider || ' / ' || label`, id, ownerID).Scan(&name); err != nil {
			return mapErr(err)
		}
		if role == "contributor" {
			_, err := tx.Exec(ctx, `update public.profiles set role = 'member' where id = $1 and role = 'contributor'
				and not exists (select 1 from public.provider_keys k where k.owner_id = $1::uuid)`, ownerID)
			return err
		}
		return nil
	})
	return name, err
}

type RevenueSummary struct {
	OwnerID    string `json:"owner_id"`
	OwnerEmail string `json:"owner_email"`
	Month      string `json:"billing_month"`
	Pending    int64  `json:"pending_cny_fen"`
	Paid       int64  `json:"paid_cny_fen"`
}

func (s *Store) RevenueSummaries(ctx context.Context) ([]RevenueSummary, error) {
	rows, _ := s.pool.Query(ctx, `select coalesce(r.owner_id::text,''), coalesce(p.email,''), r.billing_month,
		coalesce(sum(r.amount_cny_fen) filter (where r.status = 'pending'),0)::bigint,
		coalesce(sum(r.amount_cny_fen) filter (where r.status = 'paid'),0)::bigint
		from public.revenue_shares r left join public.profiles p on p.id = r.owner_id
		where r.owner_id is not null group by r.owner_id, p.email, r.billing_month order by r.billing_month desc, p.email`)
	return nonNil(pgx.CollectRows(rows, pgx.RowToStructByPos[RevenueSummary]))
}

// SettleRevenue 将指定贡献者和账月的 pending 分成记录为 paid；不伪造真实转账。
func (s *Store) SettleRevenue(ctx context.Context, ownerID, month string) (int64, error) {
	var total int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, amount_cny_fen from public.revenue_shares
			where owner_id = $1 and billing_month = $2 and status = 'pending' order by id for update`, ownerID, month)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id, amount int64
			if err := rows.Scan(&id, &amount); err != nil {
				return err
			}
			ids = append(ids, id)
			total += amount
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		if len(ids) == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, `update public.revenue_shares set status = 'paid', paid_at = now()
			where owner_id = $1 and billing_month = $2 and status = 'pending'`, ownerID, month)
		return err
	})
	return total, err
}

// ReserveProviderKey 在上游调用前原子预占贡献 Key 的月 Token；换 Key 时替换当前请求的预占。
func (s *Store) ReserveProviderKey(ctx context.Context, requestID, keyID string, tokens int64) error {
	if tokens < 1 {
		tokens = 1
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var status, requestModel string
		if err := tx.QueryRow(ctx, `select status, model from public.chat_requests where id = $1 for update`, requestID).Scan(&status, &requestModel); err != nil {
			return mapErr(err)
		}
		if status != "running" {
			return ErrConflict
		}
		var keyStatus string
		var cooldown *time.Time
		var limit *int64
		var ownerActive bool
		var allowedModels []string
		if err := tx.QueryRow(ctx, `select k.status, k.cooldown_until, k.monthly_token_limit, k.allowed_models,
			coalesce((select p.is_active from public.profiles p where p.id = k.owner_id), true)
			from public.provider_keys k where k.id = $1 for update`, keyID).Scan(&keyStatus, &cooldown, &limit, &allowedModels, &ownerActive); err != nil {
			return mapErr(err)
		}
		if keyStatus != "active" || !ownerActive || (cooldown != nil && cooldown.After(time.Now())) ||
			(len(allowedModels) > 0 && !slices.Contains(allowedModels, requestModel)) {
			return ErrProviderKeyUnavailable
		}
		if limit != nil {
			var used int64
			if err := tx.QueryRow(ctx, `select (select coalesce(sum(charged_tokens),0) from public.usage_logs
				where provider_key_id = $1 and billing_month = public.current_billing_month())::bigint
				+ (select coalesce(sum(provider_reserved_tokens),0) from public.chat_requests
				where provider_key_id = $1 and status = 'running' and id <> $2 and expires_at > now())::bigint`, keyID, requestID).Scan(&used); err != nil {
				return err
			}
			if used+tokens > *limit {
				return ErrProviderKeyQuotaExceeded
			}
		}
		_, err := tx.Exec(ctx, `update public.chat_requests set provider_key_id = $2, provider_reserved_tokens = $3 where id = $1`, requestID, keyID, tokens)
		return err
	})
}
