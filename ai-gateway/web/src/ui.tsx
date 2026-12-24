import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';

export function Bird({ className }: { className?: string }) {
  return (
    <svg className={className} viewBox="0 0 64 58" aria-hidden="true">
      <path className="bird-body" d="M2 19 11 14.5C13 8 19 5 25 7c6 2 9 7 10 13l27 32-7 3-25-15c-10 1-18-5-19-15Z" />
      <path className="bird-belly" d="M15 29c4 0 9-1 14 4l4 7c-9 1-17-3-18-11Z" />
      <path className="bird-wing" d="M24 21c7-1 13 4 20 14l-9 2c-7-2-11-8-11-16Z" />
      <circle className="bird-eye" cx="19" cy="15" r="1.9" />
    </svg>
  );
}

/** 加载数据；reload 用于保存后刷新，刷新期间保留旧数据，避免页面闪烁。 */
export function useLoad<T>(load: () => Promise<T>, deps: unknown[] = []) {
  const [data, setData] = useState<T>();
  const [error, setError] = useState('');
  const run = useCallback(async () => {
    try {
      const d = await load();
      setData(d);
      setError('');
    } catch (e) {
      setError((e as Error).message);
    }
  }, deps);
  useEffect(() => {
    let live = true;
    load().then((d) => live && (setData(d), setError('')), (e) => live && setError(e.message));
    return () => { live = false; };
  }, deps);
  return { data, error, reload: run };
}

export function State({ error, retry, children }: { error?: string; retry?: () => void; children?: ReactNode }) {
  if (error) return <div className="state" role="alert"><p>{error}</p>{retry && <button onClick={retry}>重试</button>}</div>;
  return <div className="state">{children ?? '正在加载…'}</div>;
}

export function Page({ title, note, actions, children }: { title: string; note?: ReactNode; actions?: ReactNode; children: ReactNode }) {
  useEffect(() => { document.title = `${title} · Magpie`; }, [title]);
  return (
    <>
      <header className="page-head">
        <div><h1>{title}</h1>{note && <p>{note}</p>}</div>
        {actions && <div className="actions">{actions}</div>}
      </header>
      {children}
    </>
  );
}

export function Table({ head, children, empty }: { head: ReactNode[]; children: ReactNode[]; empty: ReactNode }) {
  if (!children.length) return <State>{empty}</State>;
  return (
    <div className="table-wrap" tabIndex={0}>
      <table><thead><tr>{head.map((h, i) => <th key={i}>{h}</th>)}</tr></thead><tbody>{children}</tbody></table>
    </div>
  );
}

export function Tag({ tone = 'plain', children }: { tone?: 'ok' | 'warn' | 'bad' | 'plain'; children: ReactNode }) {
  return <span className={`tag ${tone}`}>{children}</span>;
}

export function Meter({ value, max, label }: { value: number; max: number; label: string }) {
  const pct = max > 0 ? Math.min(100, (value / max) * 100) : value > 0 ? 100 : 0;
  return (
    <div className={`meter ${pct >= 90 ? 'high' : ''}`} role="meter" aria-label={label} aria-valuenow={Math.round(pct)} aria-valuemin={0} aria-valuemax={100}>
      <i style={{ width: `${pct}%` }} />
    </div>
  );
}

export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
  return <label className="field"><span>{label}</span>{children}{hint && <small>{hint}</small>}</label>;
}

export function Check({ label, ...rest }: { label: string } & React.InputHTMLAttributes<HTMLInputElement>) {
  return <label className="check"><input type="checkbox" {...rest} /><span>{label}</span></label>;
}

/** 表单弹窗。onSubmit 抛出的错误显示在弹窗内，输入内容不会丢失。 */
export function Dialog({ title, submit, danger, onSubmit, onClose, children }: {
  title: string; submit?: string; danger?: boolean; onSubmit?: (f: FormData) => Promise<void>; onClose: () => void; children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  useEffect(() => { ref.current?.showModal(); }, []);
  const send = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!onSubmit) return onClose();
    const data = new FormData(e.currentTarget);
    setBusy(true);
    setError('');
    try {
      await onSubmit(data);
    } catch (err) {
      setError((err as Error).message);
      setBusy(false);
    }
  };
  return (
    <dialog ref={ref} aria-label={title} onCancel={(e) => { e.preventDefault(); if (!busy) onClose(); }}>
      <form onSubmit={send}>
        <h2>{title}</h2>
        <div className="dialog-body">{children}</div>
        {error && <p className="error" role="alert">{error}</p>}
        <footer>
          {onSubmit && <button type="button" onClick={onClose} disabled={busy}>取消</button>}
          <button className={danger ? 'danger' : 'primary'} disabled={busy}>{busy ? '正在处理…' : submit ?? '关闭'}</button>
        </footer>
      </form>
    </dialog>
  );
}

export function Copy({ text, label = '复制' }: { text: string; label?: string }) {
  const [state, setState] = useState('');
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setState('已复制');
    } catch {
      setState('请手动复制');
    }
    setTimeout(() => setState(''), 1600);
  };
  return <button type="button" className="copy" onClick={copy}><span aria-live="polite">{state || label}</span></button>;
}

export function Code({ children }: { children: string }) {
  return <div className="code"><Copy text={children} /><pre tabIndex={0}><code>{children}</code></pre></div>;
}

/** 空字符串转为 null，用于"留空表示不限"的数字输入。 */
export const optNum = (v: FormDataEntryValue | null) => (v ? Number(v) : null);
