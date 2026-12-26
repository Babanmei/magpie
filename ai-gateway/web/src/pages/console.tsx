import { useEffect, useState } from 'react';
import { Link, Navigate, NavLink, Route, Routes, useLocation } from 'react-router';
import { api, ApiError, auth, cny, num, site, time, type ApiKey, type MyUsage, type Profile } from '../api';
import { Bird, Check, Code, Copy, Dialog, Field, Meter, optNum, Page, State, Table, Tag, useLoad } from '../ui';
import { Audit, AllApiKeys, Members, Models, Overview, ProviderKeys, Reports } from './admin';
import { AdminContributions, MyContributions, Payments, WalletPage } from './wallet';

export function Console() {
  const { pathname } = useLocation();
  const { data: me, error, reload } = useLoad(async () => {
    try {
      return await api<Profile>('/me');
    } catch (e) {
      if (e instanceof ApiError && e.code === 'account_inactive') return null;
      throw e;
    }
  });
  // 窄屏下导航可以横向滚动，确保当前页可见
  useEffect(() => { document.querySelector('.console aside a.active')?.scrollIntoView({ block: 'nearest', inline: 'center' }); }, [pathname, !!me]);
  const signOut = <button className="link" onClick={() => auth.signOut({ scope: 'local' })}>退出登录</button>;
  if (error) return <main className="full"><State error={error} retry={reload} />{signOut}</main>;
  if (me === undefined) return <main className="full"><State /></main>;
  if (me === null) {
    return <main className="full"><Bird className="big-bird" /><h1>等待管理员开通</h1><p>你的账号已注册成功。请联系管理员开通，之后刷新本页即可使用。</p><button onClick={reload}>刷新</button>{signOut}</main>;
  }
  return (
    <div className="console">
      <aside>
        <Link to="/" className="brand"><Bird /><b>Magpie</b></Link>
        <nav aria-label="控制台">
          <NavLink end to="/console">我的用量</NavLink>
          <NavLink to="/console/keys">我的 API Key</NavLink>
          <NavLink to="/console/wallet">我的 RMB 钱包</NavLink>
          <NavLink to="/console/contributions">我的贡献</NavLink>
          <Link to="/docs">接入文档</Link>
          {me.role === 'admin' && <>
            <h2>管理</h2>
            <NavLink to="/console/admin" end>团队总览</NavLink>
            <NavLink to="/console/admin/members">成员与邀请</NavLink>
            <NavLink to="/console/admin/provider-keys">厂商 Key</NavLink>
            <NavLink to="/console/admin/models">模型与定价</NavLink>
            <NavLink to="/console/admin/reports">用量报表</NavLink>
            <NavLink to="/console/admin/contributions">贡献与分成</NavLink>
            {me.is_owner && <NavLink to="/console/admin/payments">mock 充值</NavLink>}
            <NavLink to="/console/admin/api-keys">全员 API Key</NavLink>
            <NavLink to="/console/admin/audit">操作日志</NavLink>
          </>}
        </nav>
        <div className="who"><span title={me.email}>{me.email}</span>{signOut}</div>
      </aside>
      <main>
        <Routes>
          <Route index element={<Usage />} />
          <Route path="keys" element={<Keys />} />
          <Route path="wallet" element={<WalletPage />} />
          <Route path="contributions" element={<MyContributions />} />
          {me.role === 'admin' && <Route path="admin">
            <Route index element={<Overview />} />
            <Route path="members" element={<Members me={me} />} />
            <Route path="provider-keys" element={<ProviderKeys />} />
            <Route path="models" element={<Models />} />
            <Route path="reports" element={<Reports />} />
            <Route path="contributions" element={<AdminContributions me={me} />} />
            {me.is_owner && <Route path="payments" element={<Payments />} />}
            <Route path="api-keys" element={<AllApiKeys />} />
            <Route path="audit" element={<Audit />} />
          </Route>}
          <Route path="*" element={<Navigate to="/console" replace />} />
        </Routes>
      </main>
    </div>
  );
}

function Usage() {
  const { data, error, reload } = useLoad(() => api<MyUsage>('/me/usage'));
  if (!data) return <State error={error} retry={reload} />;
  const left = Math.max(0, data.monthly_token_limit - data.tokens_used_month - data.tokens_reserved);
  const t = data.total[0];
  return (
    <Page title="我的用量" note="额度按 UTC 自然月重置，对话与 API 调用共用。">
      <section className="quota">
        <div><strong>{num(left)}</strong><span>本月剩余 Token</span></div>
        <Meter value={data.tokens_used_month} max={data.monthly_token_limit} label="本月额度使用比例" />
        <p>已用 {num(data.tokens_used_month)}，共 {num(data.monthly_token_limit)}{data.tokens_reserved > 0 && `，进行中的请求预占 ${num(data.tokens_reserved)}`}</p>
      </section>
      <h2>按模型</h2>
      <Table head={['模型', '请求', '输入', '输出', '计费 Token', '费用']} empty={<>本月还没有调用。<Link to="/console/keys">创建一把 API Key</Link> 开始使用。</>}>
        {data.by_model.map((r) => <tr key={r.key}><td>{r.key}</td><td>{num(r.requests)}</td><td>{num(r.input_tokens + r.cache_read_tokens + r.cache_creation_tokens)}</td><td>{num(r.output_tokens)}</td><td>{num(r.charged_tokens)}</td><td>{cny(r.cost_cny_fen)}</td></tr>)}
      </Table>
      {t && <p className="sum">合计 {num(t.requests)} 次请求，{cny(t.cost_cny_fen)}</p>}
    </Page>
  );
}

export function KeyStatus({ k }: { k: ApiKey }) {
  if (k.disabled_by_admin) return <Tag tone="bad">管理员已停用</Tag>;
  if (k.expires_at && new Date(k.expires_at) < new Date()) return <Tag tone="warn">已过期</Tag>;
  return k.is_active ? <Tag tone="ok">可用</Tag> : <Tag>已停用</Tag>;
}

export const keyLimits = (k: ApiKey) =>
  [k.allowed_models && `${k.allowed_models.length} 个模型`, k.rpm_limit && `${k.rpm_limit} 次/分`, k.expires_at && `${time(k.expires_at).slice(0, 10)} 到期`].filter(Boolean).join('，') || '无限制';

function Keys() {
  const { data, error, reload } = useLoad(() => api<{ api_keys: ApiKey[] }>('/me/api-keys'));
  const [edit, setEdit] = useState<ApiKey | 'new'>();
  const [del, setDel] = useState<ApiKey>();
  const [secret, setSecret] = useState('');
  if (!data) return <State error={error} retry={reload} />;
  const base = `${location.origin}/v1`;
  return (
    <Page title="我的 API Key" note={<>用于其他软件和代码，接口地址为 <code>{base}</code></>} actions={<button className="primary" onClick={() => setEdit('new')}>创建 API Key</button>}>
      {error && <p className="error">{error}</p>}
      <Table head={['名称', 'Key', '状态', '本月用量', '限制', '最近使用', '']} empty="还没有 API Key。每个软件单独创建一把，之后可以分别停用和统计。">
        {data.api_keys.map((k) => (
          <tr key={k.id}>
            <td><b>{k.name}</b></td><td><code>sk-magpie-…{k.key_hint}</code></td><td><KeyStatus k={k} /></td>
            <td>{num(k.tokens_used_month)}{k.monthly_token_limit && <> / {num(k.monthly_token_limit)}</>}</td>
            <td>{keyLimits(k)}</td><td>{time(k.last_used_at)}</td>
            <td className="row-actions"><button onClick={() => setEdit(k)}>编辑</button><button onClick={() => setDel(k)}>删除</button></td>
          </tr>
        ))}
      </Table>
      {edit && <KeyDialog k={edit === 'new' ? undefined : edit} onClose={() => setEdit(undefined)} onSaved={(s) => { setEdit(undefined); setSecret(s ?? ''); reload(); }} />}
      {del && (
        <Dialog title={`删除“${del.name}”？`} submit="删除" danger onClose={() => setDel(undefined)} onSubmit={async () => { await api(`/me/api-keys/${del.id}`, 'DELETE'); setDel(undefined); reload(); }}>
          <p>正在使用这把 Key 的软件会立即无法调用，删除后不能恢复。用量记录会保留。</p>
        </Dialog>
      )}
      {secret && (
        <Dialog title="API Key 已创建" submit="我已保存" onClose={() => setSecret('')}>
          <p>完整的 Key 只显示这一次，请现在复制保存。</p>
          <Code>{secret}</Code>
          <p className="inline">接口地址 <code>{base}</code><Copy text={base} /></p>
        </Dialog>
      )}
    </Page>
  );
}

const localInput = (s: string | null) => {
  if (!s) return '';
  const d = new Date(s);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
};

function KeyDialog({ k, onClose, onSaved }: { k?: ApiKey; onClose: () => void; onSaved: (secret?: string) => void }) {
  const [limited, setLimited] = useState(!!k?.allowed_models);
  return (
    <Dialog title={k ? '编辑 API Key' : '创建 API Key'} submit={k ? '保存' : '创建'} onClose={onClose} onSubmit={async (f) => {
      const models = limited ? f.getAll('models') : [];
      if (limited && !models.length) throw new Error('请至少选择一个模型');
      const body = {
        name: f.get('name'), allowed_models: models, monthly_token_limit: optNum(f.get('limit')), rpm_limit: optNum(f.get('rpm')),
        expires_at: f.get('expires') ? new Date(String(f.get('expires'))).toISOString() : null, ...(k && { is_active: f.get('active') === 'on' }),
      };
      if (k) await api(`/me/api-keys/${k.id}`, 'PUT', body).then(() => onSaved());
      else onSaved((await api<{ secret: string }>('/me/api-keys', 'POST', body)).secret);
    }}>
      <Field label="名称" hint="例如使用它的软件或设备"><input name="name" defaultValue={k?.name} maxLength={100} required autoFocus /></Field>
      {k && <Check name="active" label="启用" defaultChecked={k.is_active} disabled={k.disabled_by_admin} />}
      <div className="two">
        <Field label="每月 Token 上限" hint="留空则只受个人额度限制"><input name="limit" type="number" min={1} defaultValue={k?.monthly_token_limit ?? ''} /></Field>
        <Field label="每分钟请求数" hint="留空表示不限"><input name="rpm" type="number" min={1} defaultValue={k?.rpm_limit ?? ''} /></Field>
      </div>
      <Field label="有效期至" hint="留空表示长期有效"><input name="expires" type="datetime-local" defaultValue={localInput(k?.expires_at ?? null)} /></Field>
      <Check label="只允许使用指定模型" checked={limited} onChange={(e) => setLimited(e.target.checked)} />
      {limited && <div className="checks">{site.models.map((m) => <Check key={m.model} name="models" value={m.model} label={m.display_name} defaultChecked={k?.allowed_models?.includes(m.model)} />)}</div>}
    </Dialog>
  );
}
