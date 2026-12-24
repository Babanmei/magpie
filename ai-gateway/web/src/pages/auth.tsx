import type { Session } from '@supabase/auth-js';
import { useEffect, useState, type FormEvent, type ReactNode } from 'react';
import { Link, useNavigate } from 'react-router';
import { auth, authMessage, site } from '../api';
import { Bird, Field, State } from '../ui';

function Card({ title, children }: { title: string; children: ReactNode }) {
  useEffect(() => { document.title = `${title} · Magpie`; }, [title]);
  return <div className="auth"><Link to="/" className="brand"><Bird /><b>Magpie</b></Link><main><h1>{title}</h1>{children}</main></div>;
}

/** 提交按钮、忙碌状态与提示信息的公共处理。 */
function useSubmit(fn: (f: FormData) => Promise<string | void>) {
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<{ text: string; bad: boolean }>();
  const onSubmit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const data = new FormData(e.currentTarget);
    setBusy(true);
    setMsg(undefined);
    try {
      const ok = await fn(data);
      if (ok) setMsg({ text: ok, bad: false });
    } catch (err) {
      setMsg({ text: authMessage(err as Error), bad: true });
    }
    setBusy(false);
  };
  return { busy, onSubmit, note: msg && <p className={msg.bad ? 'error' : 'notice'} role="alert">{msg.text}</p> };
}

const titles = { login: '登录', signup: '注册', forgot: '重设密码' };

export function Login() {
  const [mode, setMode] = useState<keyof typeof titles>('login');
  const { busy, onSubmit, note } = useSubmit(async (f) => {
    const email = String(f.get('email')).trim();
    const password = String(f.get('password') ?? '');
    if (mode === 'forgot') {
      const { error } = await auth.resetPasswordForEmail(email, { redirectTo: `${location.origin}/set-password` });
      if (error) throw error;
      return '如果该邮箱已注册，你会收到一封重设密码的邮件。';
    }
    if (mode === 'signup') {
      const { data, error } = await auth.signUp({ email, password, options: { emailRedirectTo: location.origin } });
      if (error) throw error;
      return data.session ? undefined : '注册成功。请点击验证邮件中的链接，然后等待管理员开通。';
    }
    const { error } = await auth.signInWithPassword({ email, password });
    if (error) throw error;
  });
  if (!site.supabase_key) return <Card title="登录"><State>登录功能尚未配置。请管理员为网关设置 SUPABASE_PUBLISHABLE_KEY。</State></Card>;
  return (
    <Card title={titles[mode]}>
      <form onSubmit={onSubmit} key={mode}>
        <Field label="邮箱"><input name="email" type="email" autoComplete="email" required autoFocus /></Field>
        {mode !== 'forgot' && (
          <Field label="密码" hint={mode === 'signup' ? '至少 8 位' : undefined}>
            <input name="password" type="password" autoComplete={mode === 'signup' ? 'new-password' : 'current-password'} minLength={mode === 'signup' ? 8 : undefined} required />
          </Field>
        )}
        {note}
        <button className="primary" disabled={busy}>{busy ? '请稍候…' : mode === 'forgot' ? '发送邮件' : titles[mode]}</button>
      </form>
      <div className="auth-links">
        {mode !== 'login' && <button className="link" onClick={() => setMode('login')}>返回登录</button>}
        {mode === 'login' && <button className="link" onClick={() => setMode('forgot')}>忘记密码</button>}
        {mode === 'login' && (site.public_signup
          ? <button className="link" onClick={() => setMode('signup')}>注册账号</button>
          : <span>目前仅限受邀成员使用</span>)}
      </div>
    </Card>
  );
}

/** 接受邀请与重设密码。邀请凭证放在 # 之后，不会出现在服务器日志里；点击后才使用，避免被聊天软件的链接预览提前消耗。 */
export function SetPassword({ session, invite }: { session: Session | null; invite?: boolean }) {
  const go = useNavigate();
  const [token] = useState(() => new URLSearchParams(location.hash.slice(1)).get('token'));
  const [accepted, setAccepted] = useState(false);
  const accept = useSubmit(async () => {
    await auth.signOut({ scope: 'local' }); // 邀请链接可能在管理员自己的浏览器里打开
    const { error } = await auth.verifyOtp({ token_hash: token!, type: 'invite' });
    if (error) throw error;
    history.replaceState(null, '', '/invite');
    setAccepted(true);
  });
  const save = useSubmit(async (f) => {
    if (f.get('password') !== f.get('again')) throw new Error('两次输入的密码不一致');
    const { error } = await auth.updateUser({ password: String(f.get('password')) });
    if (error) throw error;
    go('/console', { replace: true });
  });
  if (invite && token && !accepted) {
    return (
      <Card title="加入 Magpie">
        <p>管理员邀请你使用团队的大模型网关。接受后设置密码即可登录。</p>
        <form onSubmit={accept.onSubmit}>{accept.note}<button className="primary" disabled={accept.busy}>{accept.busy ? '请稍候…' : '接受邀请'}</button></form>
      </Card>
    );
  }
  if (!session) return <Card title="链接已失效"><p>请联系管理员重新邀请，或在登录页重设密码。</p><Link className="button" to="/login">前往登录</Link></Card>;
  return (
    <Card title="设置密码">
      <p>{session.user.email}</p>
      <form onSubmit={save.onSubmit}>
        <Field label="新密码" hint="至少 8 位"><input name="password" type="password" autoComplete="new-password" minLength={8} required autoFocus /></Field>
        <Field label="再输入一次"><input name="again" type="password" autoComplete="new-password" required /></Field>
        {save.note}
        <button className="primary" disabled={save.busy}>{save.busy ? '请稍候…' : '保存并进入'}</button>
      </form>
    </Card>
  );
}
