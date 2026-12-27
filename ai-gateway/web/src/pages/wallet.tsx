import { useState } from 'react';
import {
  api, cny, num, site, time, vendor,
  type ContributionKey, type Contributions, type PaymentOrder, type Profile, type RevenueSummary, type Wallet as WalletInfo, type WalletTransaction,
} from '../api';
import { Check, Dialog, Field, Page, State, Table, Tag, useLoad } from '../ui';

const kindName: Record<WalletTransaction['kind'], string> = { recharge: '手动 mock 充值', usage: '模型实际用量', adjustment: '调整' };

export function WalletPage() {
  const { data, error, reload } = useLoad(async () => {
    const r = await api<{ wallet: WalletInfo; transactions: WalletTransaction[] }>('/me/wallet');
    return r;
  });
  if (!data) return <State error={error} retry={reload} />;
  const w = data.wallet;
  return (
    <Page title="我的 RMB 钱包" note="只有总管理员可以手动 mock 充值；真实支付和回调不在此实现。可用余额 = 已结算余额 − 进行中请求预占，不允许透支。">
      <dl className="figures">
        <div><dt>可用余额</dt><dd>{cny(w.available_cny_fen)}</dd></div>
        <div><dt>已结算余额</dt><dd>{cny(w.balance_cny_fen)}</dd></div>
        <div><dt>进行中预占</dt><dd>{cny(w.reserved_cny_fen)}</dd></div>
      </dl>
      <h2>钱包流水</h2>
      <Table head={['时间', '类型', '金额', '余额后', '说明']} empty="还没有钱包流水">
        {data.transactions.map((t) => <tr key={t.id}><td>{time(t.created_at)}</td><td>{kindName[t.kind]}</td><td>{t.amount_cny_fen > 0 ? '+' : ''}{cny(t.amount_cny_fen)}</td><td>{cny(t.balance_after_cny_fen)}</td><td>{t.note}</td></tr>)}
      </Table>
    </Page>
  );
}

function ContributionTables({ data, admin = false, onEdit, onDelete }: {
  data: Contributions; admin?: boolean; onEdit?: (k: ContributionKey) => void; onDelete?: (k: ContributionKey) => void;
}) {
  return <>
    <h2>{admin ? '贡献者 Key' : '我贡献的 Key'}</h2>
    <Table head={admin ? ['Key', '归属', '模型', '本月 Token / 上限', '本月扣款', '待结算 / 已结算'] : ['Key', '状态', '模型', '本月 Token / 上限', '本月扣款', '操作']} empty="还没有贡献者 Key">
      {data.keys.map((k) => <tr key={k.id}>
        <td><b>{vendor[k.provider]} / {k.label}</b><small>…{k.key_hint}</small></td>
        {admin ? <>
          <td>{k.owner_email}</td><td>{k.allowed_models?.join('、') || '—'}</td>
          <td>{num(k.tokens_used_month)} / {k.monthly_token_limit == null ? '不限' : num(k.monthly_token_limit)}</td><td>{cny(k.charge_cny_fen)}</td>
          <td>{cny(k.pending_cny_fen)} / {cny(k.paid_cny_fen)}<small>分成 {(k.revenue_share_bp / 100).toFixed(2)}%</small></td>
        </> : <>
          <td>{k.status === 'active' ? <Tag tone="ok">启用</Tag> : k.status === 'exhausted' ? <Tag tone="bad">余额耗尽</Tag> : <Tag>已停用</Tag>}</td>
          <td>{k.allowed_models?.join('、') || '—'}</td>
          <td>{num(k.tokens_used_month)} / {k.monthly_token_limit == null ? '不限' : num(k.monthly_token_limit)}</td><td>{cny(k.charge_cny_fen)}</td>
          <td className="row-actions"><button onClick={() => onEdit?.(k)}>编辑</button><button onClick={() => onDelete?.(k)}>删除</button></td>
        </>}
      </tr>)}
    </Table>
    <h2>{admin ? '成员贡献汇总' : '使用成员汇总'}</h2>
    <Table head={admin ? ['成员', '本月请求', '本月计费 Token', '本月扣款', '本月应得分成'] : ['成员', '累计计费 Token', '累计费用']} empty="还没有贡献用量">
      {admin ? data.users.map((u) => <tr key={u.user_id || u.email}>
        <td>{u.email || u.user_id}</td><td>{num(u.requests)}</td><td>{num(u.charged_tokens)}</td><td>{cny(u.charge_cny_fen)}</td><td>{cny(u.revenue_share_cny_fen)}</td>
      </tr>) : (data.total_users ?? []).map((u) => <tr key={u.user_id || u.email}>
        <td>{u.email || u.user_id}</td><td>{num(u.total_charged_tokens)}</td><td>{cny(u.total_charge_cny_fen)}</td>
      </tr>)}
    </Table>
  </>;
}

export function MyContributions() {
  const { data, error, reload } = useLoad(() => api<Contributions>('/me/contributions'));
  const [edit, setEdit] = useState<ContributionKey | 'new'>();
  const [del, setDel] = useState<ContributionKey>();
  if (!data) return <State error={error} retry={reload} />;
  return <Page title="我要贡献 Tokens" note="贡献你自己的上游 API Key，并设置每个 Key 的月 Token 上限。只有本人可以管理这些 Key；使用成员、总计费 Token 和费用为只读聚合统计。完整密钥不会显示或导出，分成比例由管理员维护。" actions={<button className="primary" onClick={() => setEdit('new')}>添加贡献 Key</button>}>
    {error && <p className="error" role="alert">{error}</p>}
    <ContributionTables data={data} onEdit={setEdit} onDelete={setDel} />
    {edit && <ContributionDialog k={edit === 'new' ? undefined : edit} onClose={() => setEdit(undefined)} onSaved={async () => { setEdit(undefined); await reload(); }} />}
    {del && <Dialog title={`删除“${del.label}”？`} submit="删除" danger onClose={() => setDel(undefined)} onSubmit={async () => {
      await api(`/me/contributions/${del.id}`, 'DELETE');
      setDel(undefined);
      await reload();
    }}>
      <p>删除后不能恢复，正在使用这把 Key 的请求会无法继续。历史账目仍由管理员保留；只想暂时暂停时，可以先编辑并停用。</p>
    </Dialog>}
  </Page>;
}

function ContributionDialog({ k, onClose, onSaved }: { k?: ContributionKey; onClose: () => void; onSaved: () => Promise<void> }) {
  const [provider, setProvider] = useState(k?.provider ?? 'anthropic');
  const [active, setActive] = useState(k?.status === 'active');
  const models = site.models.filter((m) => m.provider === provider);
  return <Dialog title={k ? `编辑 ${vendor[k.provider]} / ${k.label}` : '添加贡献 Key'} submit={k ? '保存' : '贡献'} onClose={onClose} onSubmit={async (f) => {
    const allowedModels = f.getAll('models').map(String);
    const monthly = Number(f.get('limit'));
    if (!allowedModels.length) throw new Error('请至少选择一个与所选厂商匹配的模型');
    if (!Number.isSafeInteger(monthly) || monthly <= 0) throw new Error('月 Token 上限必须是正整数');
    const body: Record<string, unknown> = {
      label: f.get('label'), allowed_models: allowedModels, monthly_token_limit: monthly,
    };
    if (!k) {
      body.provider = provider;
      body.api_key = f.get('key');
      body.base_url = String(f.get('base') ?? '').trim();
    } else if (String(f.get('key') ?? '').trim()) {
      body.api_key = f.get('key');
    }
    if (provider === 'openai') body.openai_api = f.get('openai_api') ?? 'responses';
    if (k && active !== (k.status === 'active')) body.status = active ? 'active' : 'disabled';
    await api(k ? `/me/contributions/${k.id}` : '/me/contributions', k ? 'PATCH' : 'POST', body);
    await onSaved();
  }}>
    {!k && <div className="two">
      <Field label="厂商"><select value={provider} onChange={(e) => setProvider(e.target.value)}>{Object.entries(vendor).map(([value, name]) => <option key={value} value={value}>{name}</option>)}</select></Field>
      <Field label="名称"><input name="label" required maxLength={100} autoFocus /></Field>
    </div>}
    {k && <Field label="名称"><input name="label" defaultValue={k.label} required maxLength={100} autoFocus /></Field>}
    <Field label={k ? '替换 API Key（可选）' : 'API Key'} hint={k ? '留空表示保持原 Key；完整密钥只加密保存，之后只显示末 4 位' : '加密保存，之后只显示末 4 位'}>
      <input name="key" type="password" autoComplete="off" required={!k} />
    </Field>
    {!k && <Field label="接口地址" hint="使用官方接口时留空；代理地址由管理员维护"><input name="base" type="url" placeholder="https://" /></Field>}
    {provider === 'openai' && <Field label="接口类型" hint="多数中转服务只支持 Chat Completions"><select name="openai_api" defaultValue={k?.openai_api ?? 'responses'}><option value="responses">Responses</option><option value="chat_completions">Chat Completions</option></select></Field>}
    <Field label="每月 Token 上限" hint="按 UTC 自然月统计，必须大于 0"><input name="limit" type="number" min={1} step={1} defaultValue={k?.monthly_token_limit ?? ''} required /></Field>
    <fieldset><legend>允许使用的模型</legend><div className="checks">{models.map((m) => <Check key={m.model} name="models" value={m.model} label={m.display_name} defaultChecked={k?.allowed_models?.includes(m.model) ?? false} />)}</div>{!models.length && <p className="hint">该厂商暂无可用模型。</p>}</fieldset>
    {k && <Check name="active" label="启用（保存后立即生效）" checked={active} onChange={(e) => setActive(e.target.checked)} />}
    <p className="hint">贡献后你的角色仅变为限定贡献者；不能管理全站成员、平台 Key、模型、设置或审计日志。</p>
  </Dialog>;
}

export function AdminContributions({ me }: { me: Profile }) {
  const { data, error, reload } = useLoad(async () => {
    const [c, r] = await Promise.all([api<Contributions>('/admin/contributions'), api<{ revenue: RevenueSummary[] }>('/admin/revenue')]);
    return { ...c, revenue: r.revenue };
  });
  const [busy, setBusy] = useState('');
  const [failed, setFailed] = useState('');
  if (!data) return <State error={error} retry={reload} />;
  const settle = async (ownerID: string, month: string) => {
    setBusy(ownerID + month); setFailed('');
    try { await api('/admin/revenue/settle', 'POST', { owner_id: ownerID, billing_month: month }); await reload(); }
    catch (e) { setFailed((e as Error).message); }
    setBusy('');
  };
  return <Page title="贡献与月末分成" note="月末按 UTC 自然月统计；总管理员记录已结算，不自动伪造银行转账。">
    {failed && <p className="error" role="alert">{failed}</p>}
    <ContributionTables data={data} admin />
    <h2>分成结算</h2>
    <Table head={['贡献者', '账月', '待结算', '已结算', '操作']} empty="还没有分成记录">
      {data.revenue.map((r) => <tr key={`${r.owner_id}-${r.billing_month}`}><td>{r.owner_email}</td><td>{r.billing_month}</td><td>{cny(r.pending_cny_fen)}</td><td>{cny(r.paid_cny_fen)}</td>
        <td>{me.is_owner && r.pending_cny_fen > 0 && r.billing_month < new Date().toISOString().slice(0, 7) ? <button disabled={busy === r.owner_id + r.billing_month} onClick={() => settle(r.owner_id, r.billing_month)}>{busy === r.owner_id + r.billing_month ? '结算中…' : '记录已结算'}</button> : '—'}</td></tr>)}
    </Table>
  </Page>;
}

export function Payments() {
  const { data, error, reload } = useLoad(async () => {
    const [o, u] = await Promise.all([api<{ orders: PaymentOrder[] }>('/admin/payments'), api<{ users: Profile[] }>('/admin/users')]);
    return { orders: o.orders, users: u.users };
  });
  const [create, setCreate] = useState(false);
  const [busy, setBusy] = useState('');
  const [failed, setFailed] = useState('');
  if (!data) return <State error={error} retry={reload} />;
  const act = async (id: string, action: 'complete' | 'cancel') => {
    setBusy(id + action); setFailed('');
    try { await api(`/admin/payments/${id}/${action}`, 'POST'); await reload(); }
    catch (e) { setFailed((e as Error).message); }
    setBusy('');
  };
  return <Page title="微信 RMB mock 充值" note="仅供测试：总管理员手动创建、完成或取消 mock 订单；不会调用微信支付，也不实现真实回调。" actions={<button className="primary" onClick={() => setCreate(true)}>新建 mock 订单</button>}>
    {failed && <p className="error" role="alert">{failed}</p>}
    <Table head={['成员', '金额', '状态', '创建时间', '操作']} empty="还没有 mock 订单">
      {data.orders.map((o) => <tr key={o.id}><td>{o.user_email || o.user_id}</td><td>{cny(o.amount_cny_fen)}</td><td><Tag tone={o.status === 'paid' ? 'ok' : o.status === 'pending' ? 'warn' : 'plain'}>{o.status === 'paid' ? '已入账' : o.status === 'pending' ? '待处理' : '已取消'}</Tag></td><td>{time(o.created_at)}</td>
        <td className="row-actions">{o.status === 'pending' && <><button disabled={!!busy} onClick={() => act(o.id, 'complete')}>完成并入账</button><button disabled={!!busy} onClick={() => act(o.id, 'cancel')}>取消</button></>}</td></tr>)}
    </Table>
    {create && <Dialog title="新建微信 RMB mock 订单" submit="创建订单" onClose={() => setCreate(false)} onSubmit={async (f) => {
      const amount = Number(f.get('amount'));
      if (!Number.isFinite(amount) || amount <= 0) throw new Error('金额必须大于 0');
      await api('/admin/payments', 'POST', { user_id: f.get('user'), amount_cny_fen: Math.round(amount * 100) });
      setCreate(false); await reload();
    }}>
      <Field label="成员"><select name="user" required><option value="">请选择成员</option>{data.users.map((u) => <option key={u.id} value={u.id}>{u.email}</option>)}</select></Field>
      <Field label="人民币金额（元）" hint="系统将按 1 元 = 100 分入账"><input name="amount" type="number" min="0.01" step="0.01" required /></Field>
      <p className="hint">创建后仍需手动完成并入账；重复完成不会重复充值。</p>
    </Dialog>}
  </Page>;
}
