--人民币钱包、贡献 Key、 monthly 分成与会话内容加密。
-- 本迁移只新增对象；已应用的早期迁移不修改。历史聊天数据按用户授权清除，
-- 账号、厂商 Key、成员 API Key、请求与用量账单保留。
begin;

-- 清除历史聊天内容及附件，避免旧明文继续留在数据库或 Storage。
-- DELETE 而非 TRUNCATE：usage_logs/chat_requests 的外键会置空，账单保留。
update public.chat_requests
set status = 'interrupted', finished_at = now()
where status = 'running';
delete from storage.objects where bucket_id = 'chat-attachments';
delete from public.messages;
delete from public.conversations;

-- 旧版可能把厂商原始报文写入 last_error；清空历史值，之后只保存类别与 HTTP 状态。
update public.provider_keys set last_error = null;

-- 1. 人民币价格。单位是“分 / 1M Token”，NULL 表示尚未配置；不做美元换算。
-- 旧 USD 列仅保留给历史账单，不再用于新请求计价。
alter table public.model_pricing
  add column input_cny_fen_per_1m bigint check (input_cny_fen_per_1m >= 0),
  add column output_cny_fen_per_1m bigint check (output_cny_fen_per_1m >= 0),
  add column cache_read_cny_fen_per_1m bigint check (cache_read_cny_fen_per_1m >= 0),
  add column cache_write_cny_fen_per_1m bigint check (cache_write_cny_fen_per_1m >= 0),
  add column pricing_configured boolean not null default false,
  add constraint model_pricing_cny_prices_complete check (
    not pricing_configured or (
      input_cny_fen_per_1m is not null and output_cny_fen_per_1m is not null
      and cache_read_cny_fen_per_1m is not null and cache_write_cny_fen_per_1m is not null
    )
  );

-- 2. 用户 RMB 余额。balance 是已经结算后的余额；进行中的预占单独记录在 chat_requests。
alter table public.profiles
  add column balance_cny_fen bigint not null default 0 check (balance_cny_fen >= 0);

-- 3. CONTRIBUTOR Key。owner_id 为空表示平台 Key；贡献者 Key 必须显式指定可用模型。
alter table public.provider_keys
  add column owner_id uuid references public.profiles(id) on delete set null,
  add column allowed_models text[],
  add column monthly_token_limit bigint check (monthly_token_limit > 0),
  add column revenue_share_bp integer not null default 0 check (revenue_share_bp between 0 and 10000),
  add constraint provider_keys_contributor_models check (owner_id is null or coalesce(cardinality(allowed_models), 0) > 0),
  add constraint provider_keys_contributor_limit check (owner_id is null or monthly_token_limit is not null);
create index idx_provider_keys_owner on public.provider_keys(owner_id) where owner_id is not null;

-- 4. 请求同时预占用户 Token、用户 RMB 和贡献 Key 的月 Token。
alter table public.chat_requests
  add column provider_key_id uuid references public.provider_keys(id) on delete set null,
  add column provider_reserved_tokens bigint not null default 0 check (provider_reserved_tokens >= 0),
  add column reserved_cny_fen bigint not null default 0 check (reserved_cny_fen >= 0);
create index idx_chat_requests_provider_month on public.chat_requests(provider_key_id, created_at) where provider_key_id is not null;

-- 5. 流水保存人民币实际扣款与分成快照；旧 USD 字段仅供历史对账。
alter table public.usage_logs
  add column charge_cny_fen bigint not null default 0 check (charge_cny_fen >= 0),
  add column revenue_share_cny_fen bigint not null default 0 check (revenue_share_cny_fen >= 0),
  add column revenue_share_bp integer not null default 0 check (revenue_share_bp between 0 and 10000);
create index idx_usage_logs_provider_month on public.usage_logs(provider_key_id, billing_month) where provider_key_id is not null;

-- 6. 微信 RMB mock 订单。不接真实收款，也不实现真实回调。
create table public.payment_orders (
  id uuid primary key default gen_random_uuid(),
  user_id uuid not null references public.profiles(id) on delete cascade,
  provider text not null default 'wechat_pay_mock' check (provider = 'wechat_pay_mock'),
  amount_cny_fen bigint not null check (amount_cny_fen > 0),
  currency text not null default 'CNY' check (currency = 'CNY'),
  status text not null default 'pending' check (status in ('pending', 'paid', 'cancelled')),
  idempotency_key text not null unique,
  created_at timestamptz not null default now(),
  paid_at timestamptz,
  updated_at timestamptz not null default now()
);
create index idx_payment_orders_user on public.payment_orders(user_id, created_at desc);
create index idx_payment_orders_status on public.payment_orders(status, created_at);

-- 7. 钱包台账。amount 为正表示入账，为负表示出账；请求级唯一索引防止重复扣款。
create table public.wallet_transactions (
  id bigint generated always as identity primary key,
  user_id uuid not null references public.profiles(id) on delete cascade,
  request_id uuid references public.chat_requests(id) on delete set null,
  order_id uuid references public.payment_orders(id) on delete set null,
  kind text not null check (kind in ('recharge', 'usage', 'adjustment')),
  amount_cny_fen bigint not null,
  balance_after_cny_fen bigint not null check (balance_after_cny_fen >= 0),
  note text not null default '',
  created_at timestamptz not null default now()
);
create unique index idx_wallet_transaction_request on public.wallet_transactions(request_id)
  where request_id is not null and kind = 'usage';
create unique index idx_wallet_transaction_order on public.wallet_transactions(order_id)
  where order_id is not null and kind = 'recharge';
create index idx_wallet_transactions_user on public.wallet_transactions(user_id, id desc);

-- 8. 分成只在月末由总管理员记录结算，不自动伪造银行转账。
create table public.revenue_shares (
  id bigint generated always as identity primary key,
  usage_log_id bigint not null unique references public.usage_logs(id) on delete cascade,
  provider_key_id uuid references public.provider_keys(id) on delete set null,
  owner_id uuid references public.profiles(id) on delete set null,
  user_id uuid references public.profiles(id) on delete set null,
  amount_cny_fen bigint not null check (amount_cny_fen > 0),
  billing_month text not null default public.current_billing_month(),
  status text not null default 'pending' check (status in ('pending', 'paid')),
  created_at timestamptz not null default now(),
  paid_at timestamptz
);
create index idx_revenue_shares_owner_month on public.revenue_shares(owner_id, billing_month, status);
create index idx_revenue_shares_key_month on public.revenue_shares(provider_key_id, billing_month);

-- 9. 会话与消息的敏感字段使用 AES-GCM 密文；旧明文字段清空并由 CHECK 约束阻止新写入。
alter table public.conversations
  add column title_encrypted text,
  add column system_prompt_encrypted text;
alter table public.conversations alter column title set default '';
alter table public.conversations
  add constraint conversations_plaintext_cleared check (title = '' and system_prompt is null);

alter table public.messages
  add column content_encrypted text,
  add column attachments_encrypted text,
  add column tool_calls_encrypted text,
  add column tool_results_encrypted text;
alter table public.messages
  add constraint messages_plaintext_cleared check (
    content_text = '' and attachments = '[]'::jsonb and tool_calls = '[]'::jsonb and tool_results = '[]'::jsonb
  );

-- 10. 敏感表和附件只能经网关访问；客户端不能绕过网关写明文。
alter table public.payment_orders enable row level security;
alter table public.wallet_transactions enable row level security;
alter table public.revenue_shares enable row level security;
revoke all on public.payment_orders, public.wallet_transactions, public.revenue_shares from anon, authenticated;
revoke all on public.conversations, public.messages from anon, authenticated;
revoke all on storage.objects from anon, authenticated;

commit;
