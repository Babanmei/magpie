import { useState } from 'react';
import { Link } from 'react-router';
import {
  api, cny, num, request, site, thisMonth, time, vendor,
  type AdminUsage, type ApiKey, type AuditLog, type Invitation, type Model, type Profile, type ProviderKey, type UsageRow,
} from '../api';
import { Check, Code, Dialog, Field, Meter, optNum, Page, State, Table, Tag, useLoad } from '../ui';
import { keyLimits, KeyStatus } from './console';

const cooling = (k: ProviderKey) => k.status === 'active' && !!k.cooldown_until && new Date(k.cooldown_until) > new Date();

// ---- 总览 ----

export function Overview() {
  const { data, error, reload } = useLoad(async () => {
    const [u, k, p] = await Promise.all([api<AdminUsage>('/admin/usage'), api<{ keys: ProviderKey[] }>('/admin/keys'), api<{ users: Profile[] }>('/admin/users')]);
    return { u, keys: k.keys, users: p.users };
  });
  if (!data) return <State error={error} retry={reload} />;
  const t = data.u.total[0];
  const bad = data.keys.filter((k) => k.status === 'exhausted' || cooling(k));
  const waiting = data.users.filter((u) => !u.is_active).length;
  return (
    <Page title="团队总览" note={`${thisMonth()}，按 UTC 统计`}>
      {(bad.length > 0 || waiting > 0 || data.keys.length === 0) && (
        <ul className="todo">
          {data.keys.length === 0 && <li><Link to="provider-keys">还没有厂商 Key，添加后成员才能使用</Link></li>}
          {bad.map((k) => <li key={k.id}><Link to="provider-keys">{vendor[k.provider]} / {k.label} {k.status === 'exhausted' ? '余额已耗尽' : '正在冷却'}</Link></li>)}
          {waiting > 0 && <li><Link to="members">{waiting} 个账号未开通</Link></li>}
        </ul>
      )}
      <dl className="figures">
        <div><dt>费用</dt><dd>{cny(t?.cost_cny_fen ?? 0)}</dd></div>
        <div><dt>计费 Token</dt><dd>{num(t?.charged_tokens ?? 0)}</dd></div>
        <div><dt>请求</dt><dd>{num(t?.requests ?? 0)}</dd></div>
        <div><dt>使用过的成员</dt><dd>{data.u.by_user.length}</dd></div>
      </dl>
      <h2>每日费用</h2>
      <Days rows={data.u.by_day} />
      <h2>费用最高的成员</h2>
      <UsageTable rows={data.u.by_user.slice(0, 5)} name="成员" />
    </Page>
  );
}

function Days({ rows }: { rows: UsageRow[] }) {
  if (!rows.length) return <State>本月还没有调用</State>;
  const max = Math.max(...rows.map((r) => r.cost_cny_fen), 1);
  const month = rows[0].key.slice(0, 7);
  const count = new Date(Number(month.slice(0, 4)), Number(month.slice(5)), 0).getDate();
  const by = new Map(rows.map((r) => [r.key, r]));
  return (
    <div className="days" role="img" aria-label={`每日费用，最高 ${cny(max)}`}>
      {Array.from({ length: count }, (_, i) => {
        const key = `${month}-${String(i + 1).padStart(2, '0')}`;
        const r = by.get(key);
        return <div key={key} title={`${key}　${cny(r?.cost_cny_fen ?? 0)}　${num(r?.requests ?? 0)} 次`}><i style={{ height: `${((r?.cost_cny_fen ?? 0) / max) * 100}%` }} /><span>{i % 5 === 0 ? i + 1 : ''}</span></div>;
      })}
    </div>
  );
}

function UsageTable({ rows, name }: { rows: UsageRow[]; name: string }) {
  return (
    <Table head={[name, '请求', '输入', '输出', '缓存读取', '缓存写入', '计费 Token', '费用']} empty="没有记录">
      {rows.map((r) => <tr key={r.key}><td>{r.key}</td><td>{num(r.requests)}</td><td>{num(r.input_tokens)}</td><td>{num(r.output_tokens)}</td><td>{num(r.cache_read_tokens)}</td><td>{num(r.cache_creation_tokens)}</td><td>{num(r.charged_tokens)}</td><td>{cny(r.cost_cny_fen)}</td></tr>)}
    </Table>
  );
}

// ---- 成员 ----

export function Members({ me }: { me: Profile }) {
  const { data, error, reload } = useLoad(async () => {
    const [u, i, s] = await Promise.all([api<{ users: Profile[] }>('/admin/users'), api<{ invitations: Invitation[] }>('/admin/invitations'), api<{ public_signup: boolean }>('/admin/settings')]);
    const pending = i.invitations.filter((x) => !x.accepted);
    const emails = new Set(pending.map((x) => x.email));
    return { users: u.users.filter((x) => !emails.has(x.email.toLowerCase())), pending, signup: s.public_signup };
  });
  const [edit, setEdit] = useState<Profile>();
  const [inviting, setInviting] = useState<Partial<Invitation>>();
  const [link, setLink] = useState<{ email: string; url?: string }>();
  const [revoke, setRevoke] = useState<Invitation>();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState('');
  if (!data) return <State error={error} retry={reload} />;
  const toggle = async (on: boolean) => {
    setBusy(true);
    setFailed('');
    try {
      await api('/admin/settings', 'PATCH', { public_signup: on });
      site.public_signup = on;
      await reload();
    } catch (e) {
      setFailed((e as Error).message);
    }
    setBusy(false);
  };
  return (
    <Page title="成员与邀请" actions={<button className="primary" onClick={() => setInviting({})}>邀请成员</button>}>
      <section className="setting">
        <div><h2>公开注册</h2><p>{data.signup ? '任何人都可以注册，但需要你开通后才能使用。' : '只有你邀请的人可以创建账号。'}</p>{failed && <p className="error" role="alert">{failed}</p>}</div>
        <label className="switch"><input type="checkbox" role="switch" aria-label="公开注册" checked={data.signup} disabled={busy} onChange={(e) => toggle(e.target.checked)} /><i /></label>
      </section>
      {data.pending.length > 0 && <>
        <h2>等待接受的邀请</h2>
        <Table head={['邮箱', '角色', '额度', '邀请人', '邀请时间', '']} empty="">
          {data.pending.map((i) => (
            <tr key={i.email}><td>{i.email}</td><td>成员</td><td>{num(i.monthly_token_limit)}</td><td>{i.invited_by}</td><td>{time(i.created_at)}</td>
              <td className="row-actions"><button onClick={() => setInviting(i)}>重新邀请</button><button onClick={() => setRevoke(i)}>撤销</button></td></tr>
          ))}
        </Table>
      </>}
      <h2>成员</h2>
      <Table head={['成员', '角色', '状态', '本月用量', '']} empty="还没有成员">
        {data.users.map((u) => (
          <tr key={u.id}>
            <td><b>{u.display_name || u.email}</b><small>{u.email}</small></td>
            <td>{u.is_owner ? '超级管理员' : u.role === 'contributor' ? '限定贡献者' : '成员'}</td>
            <td>{u.is_active ? <Tag tone="ok">已开通</Tag> : <Tag tone="warn">未开通</Tag>}</td>
            <td><Meter value={u.tokens_used_month} max={u.monthly_token_limit} label={`${u.email} 的额度使用比例`} /><small>{num(u.tokens_used_month)} / {num(u.monthly_token_limit)}</small></td>
            <td className="row-actions"><button onClick={() => setEdit(u)}>{u.is_active ? '编辑' : '开通'}</button></td>
          </tr>
        ))}
      </Table>
      {edit && (
        <Dialog title={edit.email} submit="保存" onClose={() => setEdit(undefined)} onSubmit={async (f) => {
          const role = String(f.get('role') ?? '');
          await api(`/admin/users/${edit.id}`, 'PATCH', {
            monthly_token_limit: Number(f.get('limit')), ...(edit.id !== me.id && {
              is_active: f.get('active') === 'on', ...(role === edit.role ? {} : { role }),
            }),
          });
          setEdit(undefined);
          reload();
        }}>
          <Check name="active" label="允许使用" defaultChecked disabled={edit.id === me.id} />
          <Field label="角色"><select name="role" defaultValue={edit.role} disabled={edit.id === me.id}>
            {edit.is_owner && <option value={edit.role}>{edit.role === 'admin' ? '超级管理员' : '超级管理员（环境配置）'}</option>}
            <option value="member">成员</option><option value="contributor">限定贡献者</option>
          </select></Field>
          <Field label="每月 Token 额度"><input name="limit" type="number" min={0} defaultValue={edit.monthly_token_limit} required /></Field>
          {edit.id === me.id && <p className="hint">不能停用自己或修改自己的角色；超级管理员角色由环境配置。</p>}
        </Dialog>
      )}
      {inviting && (
        <Dialog title="邀请成员" submit="邀请" onClose={() => setInviting(undefined)} onSubmit={async (f) => {
          const send = f.get('send') === 'on';
          const r = await api<{ email: string; token_hash: string }>('/admin/invitations', 'POST', { email: f.get('email'), role: f.get('role'), monthly_token_limit: Number(f.get('limit')), send_email: send });
          setInviting(undefined);
          setLink({ email: r.email, url: send ? undefined : `${location.origin}/invite#token=${r.token_hash}` });
          reload();
        }}>
          <Field label="邮箱"><input name="email" type="email" defaultValue={inviting.email} readOnly={!!inviting.email} required autoFocus /></Field>
          <div className="two">
            <Field label="角色"><select name="role" defaultValue={inviting.role === 'admin' ? 'member' : inviting.role ?? 'member'}><option value="member">成员</option></select></Field>
            <Field label="每月 Token 额度"><input name="limit" type="number" min={0} defaultValue={inviting.monthly_token_limit ?? 5_000_000} required /></Field>
          </div>
          <Check name="send" label="由 Supabase 发送邀请邮件" />
          <p className="hint">不勾选时会生成邀请链接，由你自己发给对方。对方接受后自动开通。</p>
        </Dialog>
      )}
      {link && (
        <Dialog title={link.url ? '邀请链接已生成' : '邀请邮件已发送'} onClose={() => setLink(undefined)}>
          {link.url
            ? <><p>把链接发给 {link.email}。链接只能使用一次，离开此页后无法再次查看，过期或丢失时可重新邀请。</p><Code>{link.url}</Code></>
            : <p>已发送到 {link.email}。如果对方没有收到，可以重新邀请并改用链接。</p>}
        </Dialog>
      )}
      {revoke && (
        <Dialog title={`撤销对 ${revoke.email} 的邀请？`} submit="撤销邀请" danger onClose={() => setRevoke(undefined)} onSubmit={async () => { await api(`/admin/invitations/${encodeURIComponent(revoke.email)}`, 'DELETE'); setRevoke(undefined); reload(); }}>
          <p>已发出的链接会立即失效。</p>
        </Dialog>
      )}
    </Page>
  );
}

// ---- 厂商 Key ----

export function ProviderKeys() {
  const { data, error, reload } = useLoad(async () => {
    const [k, u, m] = await Promise.all([api<{ keys: ProviderKey[] }>('/admin/keys'), api<{ users: Profile[] }>('/admin/users'), api<{ models: Model[] }>('/admin/models')]);
    return { keys: k.keys, users: u.users, models: m.models };
  });
  const [edit, setEdit] = useState<ProviderKey | 'new'>();
  const [del, setDel] = useState<ProviderKey>();
  if (!data) return <State error={error} retry={reload} />;
  return (
    <Page title="厂商 Key" note="平台 Key 服务对应厂商的全部模型；贡献者 Key 只服务所选模型，并独立统计月 Token、扣款和分成。" actions={<button className="primary" onClick={() => setEdit('new')}>添加 Key</button>}>
      <Table head={['厂商 / 名称', 'Key', '归属 / 模型', '状态', '优先级 / 权重', '月 Token / 分成', '最近使用', '']} empty="还没有厂商 Key。添加后，成员就能使用对应厂商的模型。">
        {data.keys.map((k) => (
          <tr key={k.id}>
            <td><b>{vendor[k.provider]}</b><small>{k.label}</small></td><td><code>…{k.key_hint}</code></td>
            <td>{k.owner_email || '平台 Key'}<small>{k.allowed_models?.length ? `${k.allowed_models.length} 个模型` : '全部模型'}</small></td>
            <td>{k.status === 'disabled' ? <Tag>已停用</Tag> : k.status === 'exhausted' ? <Tag tone="bad">余额耗尽</Tag> : cooling(k) ? <Tag tone="warn">冷却至 {time(k.cooldown_until).slice(-5)}</Tag> : <Tag tone="ok">可用</Tag>}
              {k.last_error && (k.status === 'exhausted' || cooling(k)) && <small className="clip" title={k.last_error}>{k.last_error}</small>}</td>
            <td>{k.priority} / {k.weight}<small>{k.rpm_limit ?? '不限'} 次/分</small></td>
            <td>{k.monthly_token_limit == null ? '不限' : `${num(k.tokens_used_month)} / ${num(k.monthly_token_limit)}`}<small>分成 {(k.revenue_share_bp / 100).toFixed(2)}%</small></td>
            <td>{time(k.last_used_at)}</td>
            <td className="row-actions"><button onClick={() => setEdit(k)}>编辑</button><button onClick={() => setDel(k)}>删除</button></td>
          </tr>
        ))}
      </Table>
      {edit && <ProviderKeyDialog k={edit === 'new' ? undefined : edit} users={data.users} models={data.models} onClose={() => setEdit(undefined)} onSaved={() => { setEdit(undefined); reload(); }} />}
      {del && (
        <Dialog title={`删除 ${vendor[del.provider]} / ${del.label}？`} submit="删除" danger onClose={() => setDel(undefined)} onSubmit={async () => { await api(`/admin/keys/${del.id}`, 'DELETE'); setDel(undefined); reload(); }}>
          <p>删除后不能恢复，历史账目会保留。只想暂停使用时，可以改为停用。</p>
        </Dialog>
      )}
    </Page>
  );
}

function ProviderKeyDialog({ k, users, models, onClose, onSaved }: { k?: ProviderKey; users: Profile[]; models: Model[]; onClose: () => void; onSaved: () => void }) {
  const [provider, setProvider] = useState(k?.provider ?? 'anthropic');
  const [contributor, setContributor] = useState(!!k?.owner_id);
  const [owner, setOwner] = useState(k?.owner_id ?? '');
  return (
    <Dialog title={k ? `编辑 ${vendor[k.provider]} / ${k.label}` : '添加厂商 Key'} submit={k ? '保存' : '添加'} onClose={onClose} onSubmit={async (f) => {
      const proxy = String(f.get('proxy') ?? '');
      const common = { label: f.get('label'), base_url: f.get('base'), priority: Number(f.get('priority')), weight: Number(f.get('weight')), ...(provider === 'openai' && { openai_api: f.get('openai_api') }) };
      const allowedModels = contributor ? f.getAll('models').map(String) : [];
      const monthly = contributor ? Number(f.get('limit')) : 0;
      const share = Number(f.get('share') ?? 0) * 100;
      if (contributor) {
        if (!owner) throw new Error('请选择贡献者');
        if (!allowedModels.length) throw new Error('请至少选择一个模型');
        if (!Number.isInteger(monthly) || monthly <= 0) throw new Error('贡献者 Key 必须填写正整数月 Token 上限');
        if (!Number.isFinite(share) || share < 0 || share > 10000) throw new Error('分成比例必须在 0–100% 之间');
      }
      const assignment = { owner_id: contributor ? owner : '', allowed_models: allowedModels, revenue_share_bp: contributor ? Math.round(share) : 0,
        ...(contributor ? { monthly_token_limit: monthly } : k ? { monthly_token_limit: 0 } : {}) };
      if (k) {
        const on = f.get('active') === 'on';
        // 只有状态真的改变，或管理员要求恢复时才提交 status：提交 active 会清除冷却
        const status = on !== (k.status !== 'disabled') || f.get('reset') === 'on' ? { status: on ? 'active' : 'disabled' } : {};
        await api(`/admin/keys/${k.id}`, 'PATCH', { ...common, ...assignment, ...status, rpm_limit: optNum(f.get('rpm')) ?? 0, ...(proxy !== (k.proxy_url ?? '') && { proxy_url: proxy }) });
      } else {
        await api('/admin/keys', 'POST', { ...common, ...assignment, provider, api_key: f.get('key'), proxy_url: proxy, rpm_limit: optNum(f.get('rpm')) });
      }
      onSaved();
    }}>
      {!k && <div className="two">
        <Field label="厂商"><select value={provider} onChange={(e) => setProvider(e.target.value)}>{Object.entries(vendor).map(([v, n]) => <option key={v} value={v}>{n}</option>)}</select></Field>
        <Field label="名称"><input name="label" required maxLength={100} autoFocus /></Field>
      </div>}
      {k ? <Field label="名称"><input name="label" defaultValue={k.label} required maxLength={100} /></Field>
        : <Field label="API Key" hint="加密保存，之后只显示末 4 位"><input name="key" type="password" autoComplete="off" required /></Field>}
      <Check name="contributor" label="作为贡献者 Key（由成员共享收益）" checked={contributor} onChange={(e) => setContributor(e.target.checked)} />
      {contributor && <>
        <Field label="贡献者"><select value={owner} onChange={(e) => setOwner(e.target.value)} required><option value="">请选择已开通成员</option>{users.filter((u) => u.is_active).map((u) => <option key={u.id} value={u.id}>{u.email}</option>)}</select></Field>
        <div className="two">
          <Field label="独立月 Token 上限"><input name="limit" type="number" min={1} step={1} defaultValue={k?.monthly_token_limit ?? ''} required /></Field>
          <Field label="收益分成（%）" hint="例如 20 表示 20%"><input name="share" type="number" min={0} max={100} step="0.01" defaultValue={(k?.revenue_share_bp ?? 0) / 100} required /></Field>
        </div>
        <fieldset><legend>允许使用的模型</legend><div className="checks">{models.filter((m) => m.is_enabled).map((m) => <Check key={m.model} name="models" value={m.model} label={m.display_name} defaultChecked={k?.allowed_models?.includes(m.model) ?? false} />)}</div></fieldset>
      </>}
      {k && <Check name="active" label="启用" defaultChecked={k.status !== 'disabled'} />}
      {k && (k.status === 'exhausted' || cooling(k)) && <Check name="reset" label="问题已解决，立即恢复使用" />}
      <div className="three">
        <Field label="优先级"><input name="priority" type="number" defaultValue={k?.priority ?? 10} required /></Field>
        <Field label="权重"><input name="weight" type="number" min={1} max={1000} defaultValue={k?.weight ?? 1} required /></Field>
        <Field label="每分钟上限"><input name="rpm" type="number" min={1} defaultValue={k?.rpm_limit ?? ''} placeholder="不限" /></Field>
      </div>
      <Field label="接口地址" hint="使用官方接口时留空"><input name="base" type="url" defaultValue={k?.base_url ?? ''} placeholder="https://" /></Field>
      {provider === 'openai' && <Field label="接口类型" hint="多数中转服务只支持 Chat Completions"><select name="openai_api" defaultValue={k?.openai_api ?? 'responses'}><option value="responses">Responses</option><option value="chat_completions">Chat Completions</option></select></Field>}
      <Field label="代理" hint="支持 http、https 和 socks5"><input name="proxy" defaultValue={k?.proxy_url ?? ''} placeholder="留空表示直连" /></Field>
    </Dialog>
  );
}

// ---- 模型 ----

export function Models() {
  const { data, error, reload } = useLoad(() => api<{ models: Model[] }>('/admin/models'));
  const [edit, setEdit] = useState<Model | 'new'>();
  if (!data) return <State error={error} retry={reload} />;
  const price = (n: number | null) => n == null ? '未配置' : `${num(n)} 分 / 1M`;
  return (
    <Page title="模型与定价" note="人民币价格以“分 / 1M Token”保存，由管理员按厂商报价填写；四项都留空表示未配置，此时不能调用。" actions={<button className="primary" onClick={() => setEdit('new')}>添加模型</button>}>
      <Table head={['模型', '厂商', '状态', '输入 / 输出', '缓存读 / 写', '倍率', '能力', '']} empty="还没有模型">
        {data.models.map((m) => (
          <tr key={m.model}>
            <td><b>{m.display_name}</b><small><code>{m.model}</code></small></td><td>{vendor[m.provider]}</td>
            <td>{m.is_enabled ? <Tag tone="ok">已启用</Tag> : <Tag>已停用</Tag>}{!m.pricing_configured && <Tag tone="warn">价格待填</Tag>}</td>
            <td>{price(m.input_cny_fen_per_1m)} / {price(m.output_cny_fen_per_1m)}</td><td>{price(m.cache_read_cny_fen_per_1m)} / {price(m.cache_write_cny_fen_per_1m)}</td>
            <td>{m.credit_multiplier}</td><td>{[m.supports_image && '图片', m.supports_pdf && 'PDF', m.supports_tools && '工具'].filter(Boolean).join('、') || '仅文本'}</td>
            <td className="row-actions"><button onClick={() => setEdit(m)}>编辑</button></td>
          </tr>
        ))}
      </Table>
      {edit && <ModelDialog m={edit === 'new' ? undefined : edit} exists={data.models.map((m) => m.model)} onClose={() => setEdit(undefined)} onSaved={() => { setEdit(undefined); reload(); }} />}
    </Page>
  );
}

const modelPrices = [
  { key: 'input', label: '输入', field: 'input_cny_fen_per_1m' },
  { key: 'output', label: '输出', field: 'output_cny_fen_per_1m' },
  { key: 'cache_read', label: '缓存读取', field: 'cache_read_cny_fen_per_1m' },
  { key: 'cache_write', label: '缓存写入', field: 'cache_write_cny_fen_per_1m' },
] as const;
type ModelPriceField = typeof modelPrices[number]['field'];

function ModelDialog({ m, exists, onClose, onSaved }: { m?: Model; exists: string[]; onClose: () => void; onSaved: () => void }) {
  const initialPrice = (field: ModelPriceField) => {
    const value = m?.[field];
    return value == null ? '' : value / 100;
  };
  return (
    <Dialog title={m ? `编辑 ${m.display_name}` : '添加模型'} submit="保存" onClose={onClose} onSubmit={async (f) => {
      const id = m?.model ?? String(f.get('model')).trim();
      if (!m && exists.includes(id)) throw new Error('已有同名模型，请直接编辑它');
      const n = (k: string) => Number(f.get(k));
      const on = (k: string) => f.get(k) === 'on';
      const rawPrices = modelPrices.map((p) => String(f.get(p.key) ?? '').trim());
      const filled = rawPrices.filter((v) => v !== '').length;
      if (filled !== 0 && filled !== modelPrices.length) throw new Error('四项人民币价格要么全部填写，要么全部留空；留空表示未配置');
      const priceValues = rawPrices.map((v) => {
        if (v === '') return null;
        const yuan = Number(v);
        if (!Number.isFinite(yuan) || yuan < 0) throw new Error('价格必须是大于或等于 0 的数字');
        return Math.round(yuan * 100);
      });
      await api(`/admin/models/${id.split('/').map(encodeURIComponent).join('/')}`, 'PUT', {
        provider: f.get('provider'), upstream_model: f.get('upstream'), display_name: f.get('display'),
        supports_image: on('image'), supports_pdf: on('pdf'), supports_tools: on('tools'), is_enabled: on('enabled'),
        context_window: n('context'), max_output_tokens: n('output_max'), credit_multiplier: n('multiplier'), sort_order: n('sort'),
        ...Object.fromEntries(modelPrices.map((p, i) => [p.field, priceValues[i]])),
      });
      site.models = (await fetch('/site/config').then((r) => r.json()).catch(() => site)).models;
      onSaved();
    }}>
      <div className="two">
        <Field label="模型名" hint="调用时填写的名字"><input name="model" defaultValue={m?.model} readOnly={!!m} required autoFocus={!m} /></Field>
        <Field label="显示名称"><input name="display" defaultValue={m?.display_name} required /></Field>
        <Field label="厂商"><select name="provider" defaultValue={m?.provider ?? 'anthropic'}>{Object.entries(vendor).map(([v, n]) => <option key={v} value={v}>{n}</option>)}</select></Field>
        <Field label="厂商侧模型名" hint="与模型名相同时留空"><input name="upstream" defaultValue={m?.upstream_model ?? ''} /></Field>
        <Field label="上下文窗口"><input name="context" type="number" min={1} defaultValue={m?.context_window ?? 200_000} required /></Field>
        <Field label="最大输出 Token"><input name="output_max" type="number" min={1} defaultValue={m?.max_output_tokens ?? 8192} required /></Field>
      </div>
      <fieldset><legend>人民币价格（元 / 百万 Token）</legend>
        <p className="hint">四项全部留空可先保存为草稿，但不会允许调用。不要根据美元价格自行换算。</p><div className="four">
        {modelPrices.map((p) => <Field key={p.key} label={p.label}><input name={p.key} type="number" min={0} step="0.01" defaultValue={initialPrice(p.field)} /></Field>)}
      </div></fieldset>
      <div className="two">
        <Field label="额度倍率" hint="实际 Token 乘以它后计入额度"><input name="multiplier" type="number" min={0} max={9999} step="0.01" defaultValue={m?.credit_multiplier ?? 1} required /></Field>
        <Field label="排序" hint="数字小的在前"><input name="sort" type="number" defaultValue={m?.sort_order ?? 100} required /></Field>
      </div>
      <div className="checks">
        <Check name="enabled" label="启用" defaultChecked={m?.is_enabled ?? true} /><Check name="image" label="支持图片" defaultChecked={m?.supports_image ?? true} />
        <Check name="pdf" label="支持 PDF" defaultChecked={m?.supports_pdf ?? true} /><Check name="tools" label="支持工具" defaultChecked={m?.supports_tools ?? true} />
      </div>
    </Dialog>
  );
}

// ---- 报表 ----

const dims = { by_user: '成员', by_model: '模型', by_provider: '厂商', by_api_key: 'API Key', by_key: '厂商 Key', by_day: '日期' } as const;

export function Reports() {
  const [month, setMonth] = useState(thisMonth);
  const [dim, setDim] = useState<keyof typeof dims>('by_user');
  const [failed, setFailed] = useState('');
  const { data, error, reload } = useLoad(() => api<AdminUsage>(`/admin/usage?month=${month}`), [month]);
  const download = async () => {
    setFailed('');
    try {
      const url = URL.createObjectURL(await (await request(`/admin/usage/export?month=${month}`)).blob());
      const a = Object.assign(document.createElement('a'), { href: url, download: `magpie-usage-${month}.csv` });
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 10_000);
    } catch (e) {
      setFailed((e as Error).message);
    }
  };
  const rows = data && (dim === 'by_day' ? [...data.by_day].sort((a, b) => a.key.localeCompare(b.key)) : data[dim]);
  const t = data?.total[0];
  return (
    <Page title="用量报表" actions={<><input type="month" aria-label="月份" value={month} max={thisMonth()} onChange={(e) => e.target.value && setMonth(e.target.value)} /><button onClick={download}>导出 CSV</button></>}>
      {failed && <p className="error" role="alert">{failed}</p>}
      <div className="tabs" role="tablist">{Object.entries(dims).map(([k, n]) => <button key={k} role="tab" aria-selected={dim === k} onClick={() => setDim(k as keyof typeof dims)}>{n}</button>)}</div>
      {rows && !error ? <UsageTable rows={rows} name={dims[dim]} /> : <State error={error} retry={reload} />}
      {t && <p className="sum">合计 {num(t.requests)} 次请求，{num(t.charged_tokens)} 计费 Token，{cny(t.cost_cny_fen)}</p>}
    </Page>
  );
}

// ---- 全员 API Key ----

export function AllApiKeys() {
  const { data, error, reload } = useLoad(() => api<{ api_keys: ApiKey[] }>('/admin/api-keys'));
  const [target, setTarget] = useState<ApiKey>();
  if (!data) return <State error={error} retry={reload} />;
  return (
    <Page title="全员 API Key" note="你可以停用任何一把 Key，停用后成员不能自行恢复。这里看不到完整的 Key。">
      <Table head={['成员', '名称', 'Key', '状态', '本月用量', '限制', '最近使用', '']} empty="还没有成员创建 API Key">
        {data.api_keys.map((k) => (
          <tr key={k.id}><td>{k.user_email}</td><td>{k.name}</td><td><code>…{k.key_hint}</code></td><td><KeyStatus k={k} /></td>
            <td>{num(k.tokens_used_month)}{k.monthly_token_limit && <> / {num(k.monthly_token_limit)}</>}</td><td>{keyLimits(k)}</td><td>{time(k.last_used_at)}</td>
            <td className="row-actions"><button onClick={() => setTarget(k)}>{k.disabled_by_admin ? '恢复' : '停用'}</button></td></tr>
        ))}
      </Table>
      {target && (
        <Dialog title={`${target.disabled_by_admin ? '恢复' : '停用'}“${target.name}”？`} submit={target.disabled_by_admin ? '恢复' : '停用'} danger={!target.disabled_by_admin} onClose={() => setTarget(undefined)}
          onSubmit={async () => { await api(`/admin/api-keys/${target.id}`, 'PATCH', { disabled: !target.disabled_by_admin }); setTarget(undefined); reload(); }}>
          <p>{target.disabled_by_admin ? `${target.user_email} 可以重新使用这把 Key。` : `${target.user_email} 正在使用它的软件会立即无法调用。`}</p>
        </Dialog>
      )}
    </Page>
  );
}

// ---- 操作日志 ----

const actions: Record<string, string> = {
  'key.create': '添加厂商 Key', 'key.update': '修改厂商 Key', 'key.delete': '删除厂商 Key', 'user.update': '修改成员', 'user.invite': '邀请成员',
  'user.invite_revoke': '撤销邀请', 'model.put': '保存模型', 'api_key.update': '停用或恢复 API Key', 'settings.update': '修改设置',
};

export function Audit() {
  const { data, error, reload } = useLoad(() => api<{ logs: AuditLog[] }>('/admin/audit-logs'));
  const [more, setMore] = useState<AuditLog[]>([]);
  const [end, setEnd] = useState(false);
  const [failed, setFailed] = useState('');
  if (!data) return <State error={error} retry={reload} />;
  const logs = [...data.logs, ...more];
  const older = async () => {
    try {
      const r = await api<{ logs: AuditLog[] }>(`/admin/audit-logs?before=${logs[logs.length - 1].id}`);
      setMore([...more, ...r.logs]);
      setEnd(r.logs.length < 50);
      setFailed('');
    } catch (e) {
      setFailed((e as Error).message);
    }
  };
  return (
    <Page title="操作日志" note="记录管理员的修改，不包含任何密钥。">
      <Table head={['时间', '管理员', '操作', '对象', '内容']} empty="还没有操作记录">
        {logs.map((l) => (
          <tr key={l.id}><td>{time(l.created_at)}</td><td>{l.admin_email}</td><td>{actions[l.action] ?? l.action}</td><td>{l.target}</td>
            <td>{Object.keys(l.detail).length > 0 && <details><summary>查看</summary><pre>{JSON.stringify(l.detail, null, 2)}</pre></details>}</td></tr>
        ))}
      </Table>
      {failed && <p className="error" role="alert">{failed}</p>}
      {data.logs.length === 50 && !end && <button onClick={older}>加载更早的记录</button>}
    </Page>
  );
}
