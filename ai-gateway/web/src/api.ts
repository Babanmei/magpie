import { AuthClient } from '@supabase/auth-js';

export type Site = {
  supabase_url: string;
  supabase_key: string;
  public_signup: boolean;
  models: { model: string; display_name: string; provider: string }[];
};
export type Profile = {
  id: string; email: string; display_name: string; role: 'admin' | 'member' | 'contributor'; is_active: boolean;
  monthly_token_limit: number; tokens_used_month: number; balance_cny_fen: number; is_owner: boolean;
};
export type Model = {
  model: string; provider: string; upstream_model: string | null; display_name: string;
  supports_image: boolean; supports_pdf: boolean; supports_tools: boolean;
  context_window: number; max_output_tokens: number;
  input_cny_fen_per_1m: number | null; output_cny_fen_per_1m: number | null;
  cache_read_cny_fen_per_1m: number | null; cache_write_cny_fen_per_1m: number | null;
  pricing_configured: boolean;
  credit_multiplier: number; sort_order: number; is_enabled: boolean;
};
export type ProviderKey = {
  id: string; provider: string; label: string; key_hint: string; base_url: string | null; proxy_url: string | null;
  openai_api: string; priority: number; weight: number; rpm_limit: number | null;
  status: 'active' | 'disabled' | 'exhausted'; cooldown_until: string | null; last_error: string | null; last_used_at: string | null;
  owner_id: string; owner_email: string; allowed_models: string[] | null;
  monthly_token_limit: number | null; revenue_share_bp: number;
  tokens_used_month: number; charge_cny_fen: number;
  revenue_pending_cny_fen: number; revenue_paid_cny_fen: number;
};
export type ApiKey = {
  id: string; user_email: string; name: string; key_hint: string; allowed_models: string[] | null;
  monthly_token_limit: number | null; rpm_limit: number | null; is_active: boolean; disabled_by_admin: boolean;
  expires_at: string | null; last_used_at: string | null; created_at: string; tokens_used_month: number;
};
export type UsageRow = {
  key: string; requests: number; input_tokens: number; output_tokens: number;
  cache_read_tokens: number; cache_creation_tokens: number; charged_tokens: number;
  cost_micro_usd: number; cost_cny_fen: number;
};
export type MyUsage = { monthly_token_limit: number; tokens_used_month: number; tokens_reserved: number; total: UsageRow[]; by_model: UsageRow[] };
export type AdminUsage = Record<'total' | 'by_user' | 'by_model' | 'by_provider' | 'by_key' | 'by_api_key' | 'by_day', UsageRow[]>;
export type Invitation = {
  email: string; role: string; monthly_token_limit: number; invited_by: string; created_at: string; accepted: boolean;
};
export type AuditLog = { id: number; admin_email: string; action: string; target: string; detail: Record<string, unknown>; created_at: string };
export type Wallet = { balance_cny_fen: number; available_cny_fen: number; reserved_cny_fen: number; currency: 'CNY' };
export type WalletTransaction = {
  id: number; request_id: string | null; order_id: string | null; kind: 'recharge' | 'usage' | 'adjustment';
  amount_cny_fen: number; balance_after_cny_fen: number; note: string; created_at: string;
};
export type ContributionKey = {
  id: string; provider: string; label: string; key_hint: string; status: string;
  owner_id: string; owner_email: string; allowed_models: string[] | null; monthly_token_limit: number | null; revenue_share_bp: number;
  base_url: string | null; openai_api: string;
  tokens_used_month: number; charge_cny_fen: number; pending_cny_fen: number; paid_cny_fen: number;
};
export type ContributionUser = {
  user_id: string; email: string; requests: number; charged_tokens: number;
  charge_cny_fen: number; revenue_share_cny_fen: number;
};
export type ContributionUserTotal = {
  user_id: string; email: string; total_charged_tokens: number; total_charge_cny_fen: number;
};
export type Contributions = { keys: ContributionKey[]; users: ContributionUser[]; total_users: ContributionUserTotal[] };
export type RevenueSummary = {
  owner_id: string; owner_email: string; billing_month: string; pending_cny_fen: number; paid_cny_fen: number;
};
export type PaymentOrder = {
  id: string; user_id: string; user_email: string; provider: string; amount_cny_fen: number; currency: string;
  status: 'pending' | 'paid' | 'cancelled'; created_at: string; paid_at: string | null; updated_at: string;
};

export class ApiError extends Error {
  constructor(public code: string, message: string) {
    super(message);
  }
}

export let site: Site;
export let auth: InstanceType<typeof AuthClient>;

/** 邮件链接会把登录信息放在地址的 # 之后；客户端初始化时会清掉它，所以要先记下来源。 */
export const needsPassword = /type=(invite|recovery)/.test(location.hash);

export async function init() {
  const res = await fetch('/site/config');
  if (!res.ok) throw new Error('暂时无法连接服务，请稍后刷新重试');
  site = await res.json();
  auth = new AuthClient({
    url: `${site.supabase_url}/auth/v1`,
    headers: { apikey: site.supabase_key },
    storageKey: 'magpie-auth',
    detectSessionInUrl: true,
    persistSession: true,
    autoRefreshToken: true,
  });
}

export async function request(path: string, method = 'GET', body?: unknown): Promise<Response> {
  const { data } = await auth.getSession();
  let res: Response;
  try {
    res = await fetch(`/v1${path}`, {
      method,
      headers: { Authorization: `Bearer ${data.session?.access_token ?? ''}`, ...(body ? { 'Content-Type': 'application/json' } : {}) },
      body: body ? JSON.stringify(body) : undefined,
    });
  } catch {
    throw new ApiError('network', '网络连接失败，请检查网络后重试');
  }
  if (res.ok) return res;
  const err = await res.json().catch(() => ({}));
  if (res.status === 401) await auth.signOut({ scope: 'local' });
  throw new ApiError(err.code ?? 'unknown', err.message ?? `请求失败（${res.status}）`);
}

export async function api<T>(path: string, method = 'GET', body?: unknown): Promise<T> {
  const res = await request(path, method, body);
  return res.status === 204 ? (undefined as T) : res.json();
}

const authMessages: Record<string, string> = {
  invalid_credentials: '邮箱或密码不正确',
  email_not_confirmed: '邮箱尚未验证，请先点击验证邮件中的链接',
  user_already_exists: '该邮箱已注册，请直接登录',
  weak_password: '密码强度不够，请换一个更复杂的密码',
  same_password: '新密码不能与原密码相同',
  over_email_send_rate_limit: '邮件发送过于频繁，请稍后再试',
  over_request_rate_limit: '操作过于频繁，请稍后再试',
  otp_expired: '链接已失效，请联系管理员重新邀请',
  signup_disabled: '目前未开放注册，请联系管理员邀请',
  unexpected_failure: '目前未开放注册，请联系管理员邀请',
};
export const authMessage = (e: { code?: string; message: string }) => authMessages[e.code ?? ''] ?? e.message;

export const num = (n: number) => n.toLocaleString('zh-CN');
export const cny = (fen: number) => `¥${(fen / 100).toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
export const time = (s: string | null) =>
  s ? new Date(s).toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }) : '—';
export const vendor: Record<string, string> = { anthropic: 'Anthropic', openai: 'OpenAI', google: 'Google' };
export const thisMonth = () => new Date().toISOString().slice(0, 7);
