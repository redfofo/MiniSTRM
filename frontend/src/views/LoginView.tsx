import { useRef, useState, type FormEvent } from 'react';
import * as m from 'motion/react-m';
import { ArrowRight, KeyRound, LockKeyhole, UserRound } from 'lucide-react';
import logoUrl from '@/assets/logo.svg';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Spinner } from '@/components/ui/spinner';
import { useAuth } from '../auth';
import { FieldError, Notice } from '../components/common';
import { PasswordInput } from '../components/PasswordInput';

export default function LoginView() {
  const initialPasswordHint = useAuth((state) => state.initialPasswordHint);
  const [username, setUsername] = useState('admin');
  const [password, setPassword] = useState('');
  const [usernameError, setUsernameError] = useState('');
  const [passwordError, setPasswordError] = useState('');
  const [error, setError] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const usernameInput = useRef<HTMLInputElement>(null);
  const passwordInput = useRef<HTMLInputElement>(null);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (submitting) return;
    setError('');
    const nameError = username.trim() ? '' : '请输入用户名。';
    const secretError = password ? '' : '请输入密码。';
    setUsernameError(nameError);
    setPasswordError(secretError);
    if (nameError || secretError) {
      (nameError ? usernameInput : passwordInput).current?.focus();
      return;
    }
    setSubmitting(true);
    try {
      await useAuth.getState().login(username.trim(), password);
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : '登录失败，请重试。');
      setSubmitting(false);
    }
  }

  return (
    <m.div
      initial={{ y: 10 }}
      animate={{ y: 0 }}
      transition={{ duration: 0.3, ease: [0.22, 1, 0.36, 1] }}
      className="flex w-full flex-col items-center gap-5"
    >
      <Card
        role="region"
        aria-labelledby="login-title"
        className="relative w-full gap-0 rounded-2xl border border-border/70 bg-card/85 py-0 shadow-[0_20px_50px_-24px_rgb(0_0_0_/_0.18),0_2px_8px_-2px_rgb(0_0_0_/_0.06)] ring-0 backdrop-blur-xl dark:border-white/10 dark:bg-card/75 dark:shadow-[0_24px_60px_-24px_rgb(0_0_0_/_0.75)]"
      >
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-x-0 top-0 h-px bg-gradient-to-r from-sky-400/35 via-transparent to-orange-400/35"
        />

        <CardHeader className="flex flex-col items-center gap-3 px-6 pt-8 pb-6 text-center">
          <div className="relative">
            <img
              src={logoUrl}
              alt=""
              aria-hidden="true"
              draggable={false}
              className="size-14 rounded-[14px] shadow-[0_10px_24px_-6px_rgba(255,90,54,0.28),0_6px_16px_-6px_rgba(56,189,248,0.25)]"
            />
          </div>
          <div className="flex flex-col gap-1">
            <CardTitle id="login-title" role="heading" aria-level={1} className="text-[22px] font-semibold tracking-tight">
              MiniSTRM
            </CardTitle>
            <CardDescription className="text-sm text-muted-foreground">
              115 网盘同步与 Emby 直链管理
            </CardDescription>
          </div>
        </CardHeader>

        <CardContent className="px-6 pb-7">
          <form method="post" autoComplete="on" noValidate aria-busy={submitting} onSubmit={submit} className="flex flex-col gap-4">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="login-username" className="text-xs font-medium text-muted-foreground">
                用户名
              </Label>
              <div className="relative">
                <UserRound
                  aria-hidden="true"
                  className="pointer-events-none absolute top-1/2 left-3 z-10 size-4 -translate-y-1/2 text-muted-foreground/75"
                />
                <Input
                  id="login-username"
                  ref={usernameInput}
                  type="text"
                  name="username"
                  autoComplete="username"
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  placeholder="请输入用户名"
                  disabled={submitting}
                  value={username}
                  aria-invalid={!!usernameError}
                  aria-describedby={usernameError ? 'login-username-error' : undefined}
                  className="h-10 bg-background/60 pl-9 dark:bg-input/25"
                  onChange={(event) => {
                    setUsername(event.target.value);
                    setUsernameError('');
                    setError('');
                  }}
                />
              </div>
              {usernameError && <FieldError id="login-username-error">{usernameError}</FieldError>}
            </div>

            <div className="flex flex-col gap-1.5">
              <Label htmlFor="login-password" className="text-xs font-medium text-muted-foreground">
                密码
              </Label>
              <div className="relative">
                <LockKeyhole
                  aria-hidden="true"
                  className="pointer-events-none absolute top-1/2 left-3 z-10 size-4 -translate-y-1/2 text-muted-foreground/75"
                />
                <PasswordInput
                  id="login-password"
                  ref={passwordInput}
                  name="password"
                  autoComplete="current-password"
                  autoFocus
                  disabled={submitting}
                  value={password}
                  placeholder="请输入管理员密码"
                  aria-invalid={!!passwordError}
                  aria-describedby={passwordError ? 'login-password-error' : undefined}
                  className="h-10 bg-background/60 pl-9 dark:bg-input/25"
                  onChange={(event) => {
                    setPassword(event.target.value);
                    setPasswordError('');
                    setError('');
                  }}
                />
              </div>
              {passwordError && <FieldError id="login-password-error">{passwordError}</FieldError>}
            </div>

            {error && <Notice title={error} />}

            <Button type="submit" disabled={submitting} className="group mt-1 h-10 w-full rounded-lg font-medium shadow-sm">
              {submitting ? (
                <Spinner />
              ) : (
                <>
                  <span>登录控制台</span>
                  <ArrowRight className="size-4 transition-transform duration-200 group-hover:translate-x-0.5" />
                </>
              )}
            </Button>
          </form>
        </CardContent>

        {initialPasswordHint && (
          <CardFooter className="items-start gap-2.5 rounded-b-2xl border-t border-warning/25 bg-warning/[0.06] px-6 py-4 text-xs leading-relaxed text-muted-foreground dark:bg-warning/[0.08]">
            <KeyRound className="mt-0.5 size-3.5 shrink-0 text-warning" aria-hidden="true" />
            <p className="[overflow-wrap:anywhere]">
              首次启动初始密码位于配置目录的{' '}
              <code className="rounded bg-background/80 px-1.5 py-0.5 font-mono text-[11px] font-medium text-foreground ring-1 ring-border/70">
                initial_admin_password
              </code>{' '}
              文件中，登录后请及时修改。
            </p>
          </CardFooter>
        )}
      </Card>

      <p className="text-[11px] tracking-[0.14em] text-muted-foreground/65 uppercase select-none">
        115 · STRM · 302 Direct Link
      </p>
    </m.div>
  );
}
