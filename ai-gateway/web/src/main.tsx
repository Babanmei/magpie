import type { Session } from '@supabase/auth-js';
import { StrictMode, useEffect, useState } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter, Navigate, Route, Routes, useLocation } from 'react-router';
import { auth, init, needsPassword } from './api';
import { Login, SetPassword } from './pages/auth';
import { Console } from './pages/console';
import { Docs, Home } from './pages/site';
import './style.css';

function App({ initial }: { initial: Session | null }) {
  const [session, setSession] = useState(initial);
  const { pathname } = useLocation();
  useEffect(() => {
    const { data } = auth.onAuthStateChange((_, s) => setSession(s));
    return () => data.subscription.unsubscribe();
  }, []);
  useEffect(() => { window.scrollTo(0, 0); }, [pathname]);
  return (
    <Routes>
      <Route path="/" element={needsPassword && session ? <Navigate to="/set-password" replace /> : <Home signedIn={!!session} />} />
      <Route path="/docs" element={<Docs signedIn={!!session} />} />
      <Route path="/login" element={session ? <Navigate to="/console" replace /> : <Login />} />
      <Route path="/invite" element={<SetPassword session={session} invite />} />
      <Route path="/set-password" element={<SetPassword session={session} />} />
      <Route path="/console/*" element={session ? <Console key={session.user.id} /> : <Navigate to="/login" replace />} />
      <Route path="*" element={<Navigate to="/" replace />} />
    </Routes>
  );
}

const root = createRoot(document.getElementById('root')!);
try {
  await init();
  const { data } = await auth.getSession();
  root.render(<StrictMode><BrowserRouter><App initial={data.session} /></BrowserRouter></StrictMode>);
} catch (e) {
  root.render(<main className="state full"><p>{(e as Error).message}</p><button onClick={() => location.reload()}>刷新</button></main>);
}
