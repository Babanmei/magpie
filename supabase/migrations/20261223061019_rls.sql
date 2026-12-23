-- 行级安全 + 显式授权。不依赖 Supabase 项目的默认 GRANT 设置。

alter table public.profiles enable row level security;
alter table public.model_pricing enable row level security;
alter table public.provider_keys enable row level security;
alter table public.conversations enable row level security;
alter table public.messages enable row level security;
alter table public.chat_requests enable row level security;
alter table public.usage_logs enable row level security;

revoke all on public.profiles, public.model_pricing, public.provider_keys, public.conversations,
  public.messages, public.chat_requests, public.usage_logs from anon, authenticated;

grant select on public.profiles, public.model_pricing, public.conversations,
  public.messages, public.chat_requests, public.usage_logs to authenticated;
grant update (display_name) on public.profiles to authenticated;
grant insert (id, user_id, title, model, system_prompt), update (title, model, system_prompt), delete
  on public.conversations to authenticated;

create or replace function public.is_active_member()
returns boolean language sql stable security definer set search_path = '' as $$
  select exists (select 1 from public.profiles where id = auth.uid() and is_active);
$$;

create or replace function public.is_admin()
returns boolean language sql stable security definer set search_path = '' as $$
  select exists (select 1 from public.profiles where id = auth.uid() and role = 'admin' and is_active);
$$;

create policy "profiles_select_own_or_admin" on public.profiles for select to authenticated
  using (id = (select auth.uid()) or (select public.is_admin()));
-- 可更新的列由上面的列级 GRANT 限定为 display_name
create policy "profiles_update_own" on public.profiles for update to authenticated
  using (id = (select auth.uid())) with check (id = (select auth.uid()));

create policy "model_pricing_select_active" on public.model_pricing for select to authenticated
  using ((is_enabled and (select public.is_active_member())) or (select public.is_admin()));

-- provider_keys：无策略且无 GRANT，客户端完全不可访问

create policy "conversations_select_own" on public.conversations for select to authenticated
  using (user_id = (select auth.uid()));
create policy "conversations_insert_own" on public.conversations for insert to authenticated
  with check (user_id = (select auth.uid()) and (select public.is_active_member()));
create policy "conversations_update_own" on public.conversations for update to authenticated
  using (user_id = (select auth.uid())) with check (user_id = (select auth.uid()));
create policy "conversations_delete_own" on public.conversations for delete to authenticated
  using (user_id = (select auth.uid()));

-- 聊天内容只有本人可读；管理员对账只需要 usage_logs。
-- 不开放单条删除：删掉工具调用的一半会破坏上下文，要删就删整个会话。
create policy "messages_select_own" on public.messages for select to authenticated
  using (user_id = (select auth.uid()));

create policy "chat_requests_select_own" on public.chat_requests for select to authenticated
  using (user_id = (select auth.uid()));

create policy "usage_logs_select_own_or_admin" on public.usage_logs for select to authenticated
  using (user_id = (select auth.uid()) or (select public.is_admin()));
