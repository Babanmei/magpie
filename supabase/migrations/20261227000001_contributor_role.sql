-- 限定贡献者角色：只能通过网关管理本人贡献的 Key，不能获得完整 admin 权限。
-- 邀请只接受 member；contributor 不开放邀请，可由贡献创建或超级管理员指定。
alter table public.profiles
  drop constraint if exists profiles_role_check,
  add constraint profiles_role_check check (role in ('admin', 'member', 'contributor'));
