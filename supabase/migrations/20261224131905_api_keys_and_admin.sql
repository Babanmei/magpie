-- 用户 API Key、注册开关与邀请、操作日志。设计说明见 README.md 第 2 节。
-- 只新增对象和列，不改动现有数据；新表全部只由网关访问。

-- 1. 全局设置（单行表）
create table public.app_settings (
  id boolean primary key default true check (id),
  public_signup boolean not null default false,
  updated_at timestamptz not null default now()
);
insert into public.app_settings default values;

-- 2. 邀请。expires_at 只控制"允许创建账号"的时间窗，邀请链接本身的有效期由 Supabase Auth 决定
create table public.invitations (
  email text primary key check (email = lower(email)),
  role text not null default 'member' check (role in ('admin', 'member')),
  monthly_token_limit bigint not null check (monthly_token_limit >= 0),
  user_id uuid references public.profiles(id) on delete cascade,
  invited_by text not null,
  expires_at timestamptz not null,
  created_at timestamptz not null default now()
);

-- 注册开关必须在数据库生效：任何人都可以绕过网页直接调用 Supabase 注册接口。
-- 系统里还没有任何成员时放行，否则新部署无法注册首个管理员。
create or replace function public.handle_new_user()
returns trigger language plpgsql security definer set search_path = '' as $$
begin
  if not exists (select 1 from public.app_settings where public_signup)
     and not exists (select 1 from public.invitations where email = lower(new.email) and expires_at > now())
     and exists (select 1 from public.profiles) then
    raise exception 'signup_disabled';
  end if;
  insert into public.profiles (id, email, display_name)
  values (
    new.id,
    coalesce(new.email, ''),
    left(coalesce(new.raw_user_meta_data->>'display_name', split_part(coalesce(new.email, ''), '@', 1)), 100)
  );
  return new;
end;
$$;

-- 3. 用户 API Key（OpenAI 兼容接口）。只存 SHA-256：Key 是 256 位随机数，不需要慢哈希
create table public.api_keys (
  id uuid primary key default gen_random_uuid(),
  user_id uuid not null references public.profiles(id) on delete cascade,
  name text not null check (char_length(name) between 1 and 100),
  key_hash bytea not null unique,
  key_hint text not null,
  allowed_models text[], -- 空表示全部模型
  monthly_token_limit bigint check (monthly_token_limit > 0),
  rpm_limit integer check (rpm_limit > 0),
  is_active boolean not null default true,
  disabled_by_admin boolean not null default false, -- 管理员停用后，本人不能自行恢复
  expires_at timestamptz,
  last_used_at timestamptz,
  created_at timestamptz not null default now()
);
create index idx_api_keys_user on public.api_keys(user_id);

alter table public.chat_requests add column api_key_id uuid references public.api_keys(id) on delete set null;
alter table public.usage_logs
  add column api_key_id uuid references public.api_keys(id) on delete set null,
  add column api_key_name text not null default '';
create index idx_usage_logs_api_key_month on public.usage_logs(api_key_id, billing_month) where api_key_id is not null;

-- 4. 管理员操作日志
create table public.audit_logs (
  id bigint generated always as identity primary key,
  admin_id uuid references public.profiles(id) on delete set null,
  admin_email text not null,
  action text not null,
  target text not null,
  detail jsonb not null default '{}'::jsonb,
  created_at timestamptz not null default now()
);

alter table public.app_settings enable row level security;
alter table public.invitations enable row level security;
alter table public.api_keys enable row level security;
alter table public.audit_logs enable row level security;
revoke all on public.app_settings, public.invitations, public.api_keys, public.audit_logs from anon, authenticated;
