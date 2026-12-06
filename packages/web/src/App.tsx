import { useCallback, useEffect, useRef, useState } from 'react';
import { api, setUnauthorizedHandler } from './api';
import { Dashboard } from './components/Dashboard';
import { LoginScreen } from './components/LoginScreen';
import { Logo } from './components/Logo';
import { Spinner } from './components/Spinner';
import { ToastProvider, useToast } from './components/Toast';

type AuthState = 'checking' | 'anonymous' | 'authenticated';

export default function App() {
  return (
    <ToastProvider>
      <AppShell />
    </ToastProvider>
  );
}

function AppShell() {
  const toast = useToast();
  const [authState, setAuthState] = useState<AuthState>('checking');
  const authStateRef = useRef<AuthState>('checking');
  authStateRef.current = authState;

  // 启动探测：GET /api/me 决定进入登录页还是仪表盘。
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const authenticated = await api.checkSession();
        if (!cancelled) setAuthState(authenticated ? 'authenticated' : 'anonymous');
      } catch {
        if (!cancelled) setAuthState('anonymous');
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  // 全局 401：会话过期时把任意页面切回登录态。
  useEffect(() => {
    setUnauthorizedHandler(() => {
      if (authStateRef.current !== 'authenticated') return;
      setAuthState('anonymous');
      toast.error('登录已过期', '请重新输入管理员密码');
    });
    return () => setUnauthorizedHandler(null);
  }, [toast]);

  const handleLoginSuccess = useCallback(() => {
    setAuthState('authenticated');
  }, []);

  const handleLogout = useCallback(async () => {
    try {
      await api.logout();
    } catch {
      // 即使请求失败也回到登录态：本地不再信任当前会话。
    } finally {
      setAuthState('anonymous');
    }
  }, []);

  if (authState === 'checking') {
    return <BootScreen />;
  }

  if (authState === 'anonymous') {
    return <LoginScreen onSuccess={handleLoginSuccess} />;
  }

  return <Dashboard onLogout={handleLogout} />;
}

function BootScreen() {
  return (
    <main
      className="flex min-h-dvh flex-col items-center justify-center gap-3 px-4"
      aria-busy="true"
      aria-live="polite"
    >
      <Logo size={36} />
      <div className="flex items-center gap-2 text-[13px] text-fg-muted">
        <Spinner size={14} />
        <span>正在检查登录状态…</span>
      </div>
    </main>
  );
}
