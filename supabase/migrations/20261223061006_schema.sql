-- 表结构。设计说明见 README.md 第 2 节。

create or replace function public.current_billing_month()
returns text language sql stable set search_path = '' as $$
  select to_char(now() at time zone 'UTC', 'YYYY-MM');
$$;

create or replace function public.touch_updated_at()
returns trigger language plpgsql set search_path = '' as $$
begin
  new.updated_at := now();
  return new;
end;
$$;

-- 1. 成员档案与配额
create table public.profiles (
  id uuid primary key references auth.users(id) on delete cascade,
  email text not null,
  display_name text not null default '',
  role text not null default 'member' check (role in ('admin', 'member')),
  -- 单位是"计费 Token" = 实际 Token × 模型倍率
  monthly_token_limit bigint not null default 5000000 check (monthly_token_limit >= 0),
  tokens_used_month bigint not null default 0 check (tokens_used_month >= 0),
  -- tokens_used_month 所属月份；与当前月不一致时视为 0，由网关记账时惰性重置
  billing_month text not null default public.current_billing_month(),
  -- 默认未开通：即使误开了公开注册，陌生人也不能消耗额度
  is_active boolean not null default false,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);

create or replace function public.handle_new_user()
returns trigger language plpgsql security definer set search_path = '' as $$
begin
  insert into public.profiles (id, email, display_name)
  values (
    new.id,
    coalesce(new.email, ''),
    left(coalesce(new.raw_user_meta_data->>'display_name', split_part(coalesce(new.email, ''), '@', 1)), 100)
  );
  return new;
end;
$$;
revoke execute on function public.handle_new_user() from public;

drop trigger if exists on_auth_user_created on auth.users;
create trigger on_auth_user_created
  after insert on auth.users
  for each row execute function public.handle_new_user();

-- 2. 模型注册与定价
create table public.model_pricing (
  model text primary key,
  provider text not null check (provider in ('anthropic', 'openai', 'google')),
  upstream_model text, -- 厂商侧真实模型名；空则与 model 相同
  display_name text not null,
  supports_image boolean not null default true,
  supports_pdf boolean not null default true,
  supports_tools boolean not null default true,
  context_window integer not null default 128000 check (context_window > 0),
  max_output_tokens integer not null default 8192 check (max_output_tokens > 0),
  -- 微美元 / 1M Tokens (1 USD = 1,000,000 micro_usd)
  input_micro_usd_per_1m bigint not null default 0 check (input_micro_usd_per_1m >= 0),
  output_micro_usd_per_1m bigint not null default 0 check (output_micro_usd_per_1m >= 0),
  cache_read_micro_usd_per_1m bigint not null default 0 check (cache_read_micro_usd_per_1m >= 0),
  cache_write_micro_usd_per_1m bigint not null default 0 check (cache_write_micro_usd_per_1m >= 0),
  credit_multiplier numeric(6,2) not null default 1.00 check (credit_multiplier >= 0),
  sort_order integer not null default 100,
  is_enabled boolean not null default true,
  updated_at timestamptz not null default now()
);

-- 3. 厂商 Key 池（仅服务端）
create table public.provider_keys (
  id uuid primary key, -- 由网关生成：id 同时是 AES-GCM 的附加认证数据
  provider text not null check (provider in ('anthropic', 'openai', 'google')),
  label text not null,
  api_key_encrypted text not null,
  key_hint text not null default '', -- 末 4 位，供管理界面辨认
  base_url text,
  proxy_url text,
  -- 仅 openai 使用：多数中转只兼容 chat_completions
  openai_api text not null default 'responses' check (openai_api in ('responses', 'chat_completions')),
  priority integer not null default 10,
  weight integer not null default 1 check (weight between 1 and 1000),
  rpm_limit integer check (rpm_limit > 0),
  status text not null default 'active' check (status in ('active', 'disabled', 'exhausted')),
  cooldown_until timestamptz,
  last_error text,
  last_used_at timestamptz,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  unique (provider, label)
);

-- 4. 会话
create table public.conversations (
  id uuid primary key default gen_random_uuid(),
  user_id uuid not null references public.profiles(id) on delete cascade,
  title text not null default '新对话' check (char_length(title) <= 200),
  model text not null references public.model_pricing(model) on update cascade,
  system_prompt text check (char_length(system_prompt) <= 20000),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
create index idx_conversations_user_updated on public.conversations(user_id, updated_at desc);

-- 5. 消息
create table public.messages (
  id uuid primary key default gen_random_uuid(),
  -- 同一事务内 now() 相同，created_at 不能决定先后，排序一律用 seq
  seq bigint generated always as identity unique,
  conversation_id uuid not null references public.conversations(id) on delete cascade,
  user_id uuid not null references public.profiles(id) on delete cascade,
  request_id uuid,
  role text not null check (role in ('user', 'assistant', 'tool')),
  model text,
  status text not null default 'completed' check (status in ('completed', 'cancelled', 'interrupted')),
  content_text text not null default '',
  -- [{"path":"uid/cid/a.png","mime_type":"image/png","name":"a.png","kind":"image"}]
  attachments jsonb not null default '[]'::jsonb,
  -- assistant: [{"id","name","arguments","provider_meta"}]
  tool_calls jsonb not null default '[]'::jsonb,
  -- tool: [{"tool_call_id","name","content","is_error"}]
  tool_results jsonb not null default '[]'::jsonb,
  input_tokens integer not null default 0,
  output_tokens integer not null default 0,
  cache_read_tokens integer not null default 0,
  cache_creation_tokens integer not null default 0,
  created_at timestamptz not null default now()
);
create index idx_messages_conv_seq on public.messages(conversation_id, seq);

-- 6. 生成请求：幂等键 + 会话互斥锁 + 配额预占
create table public.chat_requests (
  id uuid primary key,
  user_id uuid not null references public.profiles(id) on delete cascade,
  conversation_id uuid references public.conversations(id) on delete set null,
  model text not null,
  status text not null default 'running'
    check (status in ('running', 'completed', 'failed', 'cancelled', 'interrupted')),
  reserved_tokens bigint not null default 0,
  error_code text,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null, -- 进程崩溃后，过期的 running 不再占用配额和锁
  finished_at timestamptz
);
create unique index idx_chat_requests_one_running
  on public.chat_requests(conversation_id) where status = 'running';
create index idx_chat_requests_user_running
  on public.chat_requests(user_id) where status = 'running';

-- 7. 计费流水。成员 / Key 被删除后账目仍需保留，因此外键置空并保存快照
create table public.usage_logs (
  id bigint generated always as identity primary key,
  request_id uuid not null unique, -- 保证同一请求只记一次账
  user_id uuid references public.profiles(id) on delete set null,
  user_email text not null,
  conversation_id uuid references public.conversations(id) on delete set null,
  message_id uuid references public.messages(id) on delete set null,
  provider text not null,
  model text not null,
  provider_key_id uuid references public.provider_keys(id) on delete set null,
  provider_key_label text not null default '',
  -- 四项互不重叠：input_tokens 不含缓存命中 / 写入部分
  input_tokens integer not null default 0,
  output_tokens integer not null default 0,
  cache_read_tokens integer not null default 0,
  cache_creation_tokens integer not null default 0,
  charged_tokens bigint not null default 0,
  cost_micro_usd bigint not null default 0,
  is_estimated boolean not null default false, -- 中断且厂商未返回 usage 时为估算值
  billing_month text not null default public.current_billing_month(),
  created_at timestamptz not null default now()
);
create index idx_usage_logs_month on public.usage_logs(billing_month);
create index idx_usage_logs_user_month on public.usage_logs(user_id, billing_month);

create trigger touch_profiles before update on public.profiles
  for each row execute function public.touch_updated_at();
create trigger touch_model_pricing before update on public.model_pricing
  for each row execute function public.touch_updated_at();
create trigger touch_provider_keys before update on public.provider_keys
  for each row execute function public.touch_updated_at();
create trigger touch_conversations before update on public.conversations
  for each row execute function public.touch_updated_at();
