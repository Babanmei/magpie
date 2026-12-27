-- 完整 admin 仅由网关的 OWNER_EMAIL 身份授予。客户端角色不能再绕过网关获得全站数据权限。
begin;

-- 旧邀请不能再授予 admin；contributor 由本人贡献 Key 自动赋予，不开放邀请。
update public.invitations set role = 'member' where role = 'admin';
alter table public.invitations drop constraint if exists invitations_role_check;
alter table public.invitations
  add constraint invitations_role_check check (role = 'member');

-- 直接 Supabase 客户端只读自己数据；完整管理统一经 service-role 网关访问。
drop policy if exists profiles_select_own_or_admin on public.profiles;
drop policy if exists profiles_select_own on public.profiles;
create policy "profiles_select_own" on public.profiles for select to authenticated
  using (id = (select auth.uid()));

drop policy if exists model_pricing_select_active on public.model_pricing;
create policy "model_pricing_select_active" on public.model_pricing for select to authenticated
  using (is_enabled and (select public.is_active_member()));

drop policy if exists usage_logs_select_own_or_admin on public.usage_logs;
drop policy if exists usage_logs_select_own on public.usage_logs;
create policy "usage_logs_select_own" on public.usage_logs for select to authenticated
  using (user_id = (select auth.uid()));

-- 该函数仅供早期 RLS 策略使用，已不再保留任何客户端 admin 旁路。
drop function if exists public.is_admin();

commit;
