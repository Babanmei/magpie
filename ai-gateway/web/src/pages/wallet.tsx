import { useState } from 'react';
import {
  api, cny, num, time, vendor,
  type Contributions, type PaymentOrder, type Profile, type RevenueSummary, type Wallet as WalletInfo, type WalletTransaction,
} from '../api';
import { Dialog, Field, Page, State, Table, Tag, useLoad } from '../ui';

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

function ContributionTables({ data, admin = false }: { data: Contributions; admin?: boolean }) {
  return <>
    <h2>{admin ? '贡献者 Key' : '我贡献的 Key'}</h2>
    <Table head={['Key', '归属', '模型', '本月 Token / 上限', '本月扣款', '待结算 / 已结算']} empty="还没有贡献者 Key">
      {data.keys.map((k) => <tr key={k.id}><td><b>{vendor[k.provider]} / {k.label}</b><small>…{k.key_hint}</small></td>
        <td>{admin ? k.owner_email : '我'}</td><td>{k.allowed_models?.join('、') || '—'}</td>
        <td>{num(k.tokens_used_month)} / {k.monthly_token_limit == null ? '不限' : num(k.monthly_token_limit)}</td><td>{cny(k.charge_cny_fen)}</td>
        <td>{cny(k.pending_cny_fen)} / {cny(k.paid_cny_fen)}<small>分成 {(k.revenue_share_bp / 100).toFixed(2)}%</small></td></tr>)}
    </Table>
    <h2>{admin ? '成员贡献汇总' : '我的贡献汇总'}</h2>
    <Table head={['成员', '请求', '计费 Token', '扣款', '应得分成']} empty="本月还没有贡献用量">
      {data.users.map((u) => <tr key={u.user_id || u.email}><td>{admin ? u.email : '我'}</td><td>{num(u.requests)}</td><td>{num(u.charged_tokens)}</td><td>{cny(u.charge_cny_fen)}</td><td>{cny(u.revenue_share_cny_fen)}</td></tr>)}
    </Table>
  </>;
}

export function MyContributions() {
  const { data, error, reload } = useLoad(() => api<Contributions>('/me/contributions'));
  if (!data) return <State error={error} retry={reload} />;
  return <Page title="我的贡献" note="贡献 Key 的完整密钥不会显示或导出；月 Token 上限和分成由管理员设置。" ><ContributionTables data={data} /></Page>;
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
