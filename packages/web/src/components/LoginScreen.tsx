import { useState, type FormEvent } from 'react';
import { api, ApiError } from '../api';
import { cn } from '../lib/utils';
import { Button } from './Button';
import { AlertIcon, EyeIcon, EyeOffIcon } from './Icons';
import { Logo } from './Logo';

export interface LoginScreenProps {
  onSuccess: () => void;
}

/** 未登录：居中的密码登录卡片。 */
export function LoginScreen({ onSuccess }: LoginScreenProps) {
  const [password, setPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);

  const handleSubmit = async (event: FormEvent) => {
    event.preventDefault();
    if (submitting) return;

    if (!password) {
      setError('请输入管理员密码');
      return;
    }

    setSubmitting(true);
    setError(null);
    try {
      await api.login(password);
      onSuccess();
    } catch (submitError) {
      if (submitError instanceof ApiError && submitError.status === 401) {
        setError('密码错误，请重试');
      } else if (submitError instanceof ApiError && submitError.code === 'network_error') {
        setError(submitError.message);
      } else {
        setError('登录失败，请稍后重试');
      }
      setSubmitting(false);
    }
  };

  return (
    <main className="flex min-h-dvh flex-col items-center justify-center px-4 py-12">
      <div className="w-full max-w-[360px]">
        <div className="mb-6 flex flex-col items-center text-center">
          <Logo size={40} />
          <h1 className="mt-4 text-[17px] font-semibold tracking-tight text-fg">Gaubee Devices</h1>
          <p className="mt-1 text-[13px] text-fg-muted">登录以管理你的设备</p>
        </div>

        <div className="rounded-2xl border border-border bg-surface p-6">
          <form onSubmit={handleSubmit} noValidate className="space-y-4">
            <div>
              <label
                htmlFor="admin-password"
                className="mb-1.5 block text-[12.5px] font-medium text-fg"
              >
                管理员密码
              </label>
              <div className="relative">
                <input
                  id="admin-password"
                  name="password"
                  type={showPassword ? 'text' : 'password'}
                  autoComplete="current-password"
                  autoFocus
                  value={password}
                  onChange={(event) => {
                    setPassword(event.target.value);
                    if (error) setError(null);
                  }}
                  placeholder="输入管理员密码"
                  disabled={submitting}
                  aria-invalid={error ? true : undefined}
                  aria-describedby={error ? 'login-error' : undefined}
                  className={cn(
                    'h-10 w-full rounded-lg border bg-canvas px-3 pr-10 text-sm text-fg transition-colors placeholder:text-fg-subtle focus:ring-2 focus:ring-accent/15 disabled:opacity-60',
                    error
                      ? 'border-danger focus:border-danger'
                      : 'border-border hover:border-border-strong focus:border-accent',
                  )}
                />
                <button
                  type="button"
                  onClick={() => setShowPassword((current) => !current)}
                  aria-label={showPassword ? '隐藏密码' : '显示密码'}
                  className="absolute right-1 top-1 inline-flex size-8 items-center justify-center rounded-md text-fg-subtle transition-colors hover:bg-muted hover:text-fg"
                >
                  {showPassword ? <EyeOffIcon size={15} /> : <EyeIcon size={15} />}
                </button>
              </div>
              {error ? (
                <p
                  id="login-error"
                  role="alert"
                  className="mt-2 flex items-start gap-1.5 text-[12.5px] leading-5 text-danger"
                >
                  <AlertIcon size={13} className="mt-0.5 shrink-0" />
                  {error}
                </p>
              ) : null}
            </div>

            <Button
              type="submit"
              variant="primary"
              size="md"
              fullWidth
              loading={submitting}
              className="h-10"
            >
              {submitting ? '登录中…' : '登录'}
            </Button>
          </form>
        </div>

        <p className="mt-6 text-center text-[12px] leading-5 text-fg-subtle">
          仅限授权访问 · 会话通过 HttpOnly Cookie 保持
        </p>
      </div>
    </main>
  );
}
