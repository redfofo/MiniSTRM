import { Suspense, useEffect, useState } from 'react';
import { Link, Outlet, ScrollRestoration, useLocation, useMatches } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import * as m from 'motion/react-m';
import { toast } from 'sonner';
import {
  Activity,
  Cloud,
  FileText,
  FolderSync,
  History,
  LayoutDashboard,
  LogOut,
  Monitor,
  Moon,
  RefreshCw,
  Search,
  Settings,
  Sun,
  Tag,
  UserRound,
  type LucideIcon,
} from 'lucide-react';
import { Button } from '@/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { Separator } from '@/components/ui/separator';
import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarRail,
  SidebarTrigger,
  useSidebar,
} from '@/components/ui/sidebar';
import { Toaster } from '@/components/ui/sonner';
import { TooltipProvider } from '@/components/ui/tooltip';
import { handleDirectionalNavigation } from '@/lib/directional-navigation';
import { cn } from '@/lib/utils';
import { api } from '../api';
import logoUrl from '@/assets/logo.svg';
import { useAuth } from '../auth';
import { isDark, usePreferences, type ThemeMode } from '../preferences';
import { queryClient } from '../query';
import type { RouteHandle } from '../router';
import LoginView from '../views/LoginView';
import { useActivity } from './ActivityCards';
import { CommandPalette } from './CommandPalette';
import { LinesSkeleton, Notice } from './common';
import { ThemeToggleIcon } from './ThemeToggleIcon';

interface NavigationItem {
  to: string;
  title: string;
  short: string;
  icon: LucideIcon;
  ids: string[];
}

const navigation: NavigationItem[] = [
  { to: '/', title: '运行概览', short: '概览', icon: LayoutDashboard, ids: ['overview'] },
  { to: '/rules', title: '任务管理', short: '任务', icon: FolderSync, ids: ['rules'] },
  { to: '/accounts', title: '账号管理', short: '账号', icon: Cloud, ids: ['accounts'] },
  { to: '/records', title: '记录中心', short: '记录', icon: History, ids: ['records'] },
  { to: '/settings', title: '系统设置', short: '设置', icon: Settings, ids: ['settings'] },
];

const sidebarOpen = () => typeof document === 'undefined' || !/(?:^|;\s*)sidebar_state=false/.test(document.cookie);

function LogoMark({ className }: { className?: string }) {
  return <img src={logoUrl} alt="" aria-hidden="true" draggable={false} className={className} />;
}

function Brand({ className }: { className?: string }) {
  return (
    <span className={cn('flex items-center gap-2', className)}>
      <LogoMark className="size-8 shrink-0" />
      <span className="grid flex-1 text-left leading-tight">
        <span className="font-semibold">MiniSTRM</span>
        <span className="truncate text-xs text-muted-foreground">115 · Emby 直链</span>
      </span>
    </span>
  );
}

function StandalonePage({ children, showBrand = true }: { children: React.ReactNode; showBrand?: boolean }) {
  const theme = usePreferences((state) => state.theme);
  const systemDark = usePreferences((state) => state.systemDark);
  const setTheme = usePreferences((state) => state.setTheme);
  const dark = isDark(theme, systemDark);

  return (
    <div className="relative flex min-h-dvh w-full items-center justify-center overflow-hidden bg-background">
      {/* Subtle dual-tone ambient glow using pure radial gradients (avoids expensive blur filters on mobile Safari). */}
      <div
        aria-hidden="true"
        className="pointer-events-none fixed inset-0 overflow-hidden bg-[radial-gradient(36rem_36rem_at_0%_0%,color-mix(in_oklch,var(--brand-secondary)_11%,transparent),transparent_70%),radial-gradient(34rem_34rem_at_100%_100%,color-mix(in_oklch,var(--brand)_10%,transparent),transparent_70%)] dark:bg-[radial-gradient(36rem_36rem_at_0%_0%,color-mix(in_oklch,var(--brand-secondary)_15%,transparent),transparent_70%),radial-gradient(34rem_34rem_at_100%_100%,color-mix(in_oklch,var(--brand)_14%,transparent),transparent_70%)]"
      />

      <Button
        type="button"
        variant="ghost"
        size="icon"
        aria-label={dark ? '切换到浅色主题' : '切换到深色主题'}
        onClick={() => setTheme(dark ? 'light' : 'dark')}
        className="fixed top-4 right-4 z-10 size-9 rounded-full text-muted-foreground hover:bg-card/80 hover:text-foreground"
      >
        <ThemeToggleIcon dark={dark} />
      </Button>

      <main
        id="main-content"
        tabIndex={-1}
        className="relative z-10 mx-auto flex w-full max-w-[424px] flex-col items-center justify-center gap-6 px-4 py-10 outline-none"
      >
        {showBrand && <Brand className="self-center" />}
        <div className="w-full">{children}</div>
        <Toaster position="top-center" />
      </main>
    </div>
  );
}

const themeModeOptions: { value: ThemeMode; label: string; icon: LucideIcon }[] = [
  { value: 'light', label: '浅色', icon: Sun },
  { value: 'dark', label: '深色', icon: Moon },
  { value: 'system', label: '跟随系统', icon: Monitor },
];

function AccountMenu() {
  const username = useAuth((state) => state.username);
  const theme = usePreferences((state) => state.theme);
  const setTheme = usePreferences((state) => state.setTheme);
  const [loggingOut, setLoggingOut] = useState(false);
  const bootstrap = useQuery({
    queryKey: ['bootstrap'],
    queryFn: api.bootstrap,
    enabled: false,
  });
  const version = bootstrap.data?.version || '0.2.9';

  async function signOut() {
    if (loggingOut) return;
    setLoggingOut(true);
    try {
      await useAuth.getState().logout();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '退出失败，请重试');
      setLoggingOut(false);
    }
  }

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="ghost"
          size="icon"
          aria-label="账号菜单"
          className="ml-0.5 size-8 rounded-full p-0"
        >
          <span
            aria-hidden="true"
            className="flex size-8 items-center justify-center rounded-full bg-accent text-foreground ring-1 ring-border transition-colors hover:bg-accent/80"
          >
            <UserRound className="size-4" />
          </span>
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-52">
        <DropdownMenuLabel className="flex flex-col gap-0.5">
          <span className="truncate text-sm font-medium">{username || 'admin'}</span>
          <span className="text-xs font-normal text-muted-foreground">管理员</span>
        </DropdownMenuLabel>
        <DropdownMenuSeparator />
        <div className="flex items-center justify-between px-2 py-1.5 text-sm text-muted-foreground">
          <span className="flex items-center gap-2">
            <Tag className="size-4" />
            版本号
          </span>
          <span className="font-mono text-xs tabular-nums text-foreground">v{version}</span>
        </div>
        <div className="px-2 py-1.5">
          <div
            role="radiogroup"
            aria-label="界面主题"
            className="grid grid-cols-3 gap-1 rounded-lg bg-muted/60 p-1"
          >
            {themeModeOptions.map(({ value, label, icon: Icon }) => {
              const active = theme === value;
              return (
                <button
                  key={value}
                  type="button"
                  role="radio"
                  aria-checked={active}
                  aria-label={label}
                  title={label}
                  onClick={() => setTheme(value)}
                  className={cn(
                    'flex h-7 items-center justify-center rounded-md transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring',
                    active
                      ? 'bg-background text-foreground shadow-xs ring-1 ring-border/60'
                      : 'text-muted-foreground hover:bg-background/50 hover:text-foreground',
                  )}
                >
                  <Icon className="size-4" />
                </button>
              );
            })}
          </div>
        </div>
        <DropdownMenuSeparator />
        <DropdownMenuItem variant="destructive" disabled={loggingOut} onSelect={() => void signOut()}>
          <LogOut />
          <span>{loggingOut ? '正在退出…' : '退出登录'}</span>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function AppSidebar({ routeIds }: { routeIds: string[] }) {
  const location = useLocation();
  const { isMobile, setOpenMobile } = useSidebar();

  useEffect(() => {
    if (isMobile) setOpenMobile(false);
  }, [location.pathname, location.search, isMobile, setOpenMobile]);

  return (
    <Sidebar collapsible="icon">
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton asChild size="lg" tooltip="MiniSTRM 运行概览">
              <Link to="/" aria-label="MiniSTRM 运行概览">
                <Brand />
              </Link>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup>
          <SidebarGroupLabel>导航</SidebarGroupLabel>
          <SidebarGroupContent>
            <nav aria-label="主导航">
              <SidebarMenu>
                {navigation.map((item) => {
                  const active = item.ids.some((id) => routeIds.includes(id));
                  return (
                    <SidebarMenuItem key={item.to}>
                      <SidebarMenuButton asChild isActive={active} tooltip={item.title}>
                        <Link to={item.to} aria-current={active ? 'page' : undefined}>
                          <item.icon />
                          <span>{item.title}</span>
                        </Link>
                      </SidebarMenuButton>
                    </SidebarMenuItem>
                  );
                })}
              </SidebarMenu>
            </nav>
          </SidebarGroupContent>
        </SidebarGroup>
      </SidebarContent>
      <SidebarRail />
    </Sidebar>
  );
}

export function AppShell() {
  const matches = useMatches();
  const leaf = matches[matches.length - 1];
  const routeIds = matches.map((m) => m.id).filter(Boolean);
  const title = (leaf?.handle as RouteHandle | undefined)?.title;

  const ready = useAuth((state) => state.ready);
  const authenticated = useAuth((state) => state.authenticated);
  const mustChange = useAuth((state) => state.mustChange);
  const authError = useAuth((state) => state.error);
  const [syncing, setSyncing] = useState(false);
  const [commandOpen, setCommandOpen] = useState(false);
  const activity = useActivity(authenticated);
  const syncActive = syncing || Boolean(activity.data?.sync?.running);

  useEffect(() => {
    void useAuth.getState().load().catch(() => {});
  }, []);

  useEffect(() => {
    document.title = title ? `${title} · MiniSTRM` : 'MiniSTRM · 控制台';
  }, [title]);

  useEffect(() => {
    window.addEventListener('keydown', handleDirectionalNavigation);
    return () => window.removeEventListener('keydown', handleDirectionalNavigation);
  }, []);

  async function quickSync() {
    if (syncing) return;
    setSyncing(true);
    try {
      const res = await api.runSync('incremental');
      toast.success(`同步完成（${res.mode}）：新增 ${res.created} / 更新 ${res.updated}`);
      void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
      void queryClient.invalidateQueries({ queryKey: ['sync-status'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '同步失败');
    } finally {
      setSyncing(false);
    }
  }

  if (!ready) {
    return (
      <StandalonePage>
        <p role="status" className="text-center text-sm text-muted-foreground">
          正在读取登录状态…
        </p>
      </StandalonePage>
    );
  }

  if (authError && !authenticated) {
    return (
      <StandalonePage>
        <Notice title={authError}>
          <Button variant="outline" size="sm" onClick={() => void useAuth.getState().load()}>
            重试
          </Button>
        </Notice>
      </StandalonePage>
    );
  }

  if (!authenticated) {
    return (
      <StandalonePage showBrand={false}>
        <LoginView />
      </StandalonePage>
    );
  }

  return (
    <TooltipProvider>
      <SidebarProvider defaultOpen={sidebarOpen()}>
        <AppSidebar routeIds={routeIds} />
        <SidebarInset className="min-w-0">
          <header className="sticky top-0 z-20 flex h-(--header-height) shrink-0 items-center gap-2 border-b bg-card/90 px-3 backdrop-blur">
            <SidebarTrigger />
            <Separator orientation="vertical" className="mr-1 h-4 data-vertical:self-center" />
            <div className="flex min-w-0 flex-1 items-center gap-2">
              <span className="truncate text-sm font-medium">{title || '控制台'}</span>
            </div>
            <div className="flex items-center gap-1">
              <Button
                variant="outline"
                size="sm"
                onClick={() => setCommandOpen(true)}
                aria-label="打开命令面板"
                className="h-8 gap-1.5 px-2 text-muted-foreground sm:px-2.5"
              >
                <Search className="size-3.5" />
                <span className="hidden text-xs sm:inline">搜索</span>
                <kbd className="pointer-events-none hidden rounded border bg-muted px-1 py-px font-mono text-[10px] text-muted-foreground sm:inline-block">
                  ⌘K
                </kbd>
              </Button>
              <Button variant={syncActive ? 'secondary' : 'ghost'} size="sm" disabled={syncing} onClick={quickSync}>
                <RefreshCw className={cn(syncActive && 'animate-spin')} />
                <span className="hidden sm:inline">{syncActive ? '同步中' : '同步'}</span>
              </Button>
              <Button
                variant={routeIds.includes('logs') ? 'secondary' : 'ghost'}
                size="sm"
                asChild
              >
                <Link to="/logs" aria-label="实时日志" aria-current={routeIds.includes('logs') ? 'page' : undefined}>
                  <FileText />
                  <span className="hidden sm:inline">日志</span>
                </Link>
              </Button>
              <AccountMenu />
            </div>
          </header>

          <main
            id="main-content"
            tabIndex={-1}
            className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-4 px-3 pt-4 pb-[calc(1rem+var(--bottom-nav-height))] outline-none sm:gap-6 sm:px-6 sm:pt-5 sm:pb-[calc(1.5rem+var(--bottom-nav-height))]"
          >
            {mustChange && (
              <Notice tone="warning" title="你正在使用首次启动生成的随机密码，请尽快前往系统设置修改。">
                <Link to="/settings/system#sys-password" className="text-sm underline underline-offset-4">
                  前往修改密码
                </Link>
              </Notice>
            )}
            <Suspense fallback={<LinesSkeleton rows={6} />}>
              <Outlet />
            </Suspense>
          </main>
        </SidebarInset>
      </SidebarProvider>

      <CommandPalette open={commandOpen} onOpenChange={setCommandOpen} onQuickSync={() => void quickSync()} />

      <nav
        aria-label="底部导航"
        className="fixed inset-x-0 bottom-0 z-30 flex h-(--bottom-nav-height) items-stretch border-t bg-background/95 pb-[env(safe-area-inset-bottom)] backdrop-blur sm:hidden"
      >
        {navigation.map((item) => {
          const active = item.ids.some((id) => routeIds.includes(id));
          return (
            <Link
              key={item.to}
              to={item.to}
              aria-current={active ? 'page' : undefined}
              className={cn(
                'relative flex flex-1 flex-col items-center justify-center gap-0.5 text-[10px] font-medium transition-colors',
                active ? 'text-foreground' : 'text-muted-foreground',
              )}
            >
              {active && (
                <m.span
                  layoutId="bottom-nav-active"
                  className="absolute top-0 h-0.5 w-8 rounded-full bg-foreground"
                  transition={{ type: 'spring', stiffness: 500, damping: 40 }}
                />
              )}
              <item.icon className="size-5" />
              <span>{item.short}</span>
            </Link>
          );
        })}
      </nav>
      <Toaster position="top-center" />
      <ScrollRestoration />
    </TooltipProvider>
  );
}

export function StatusDot({ ok, className }: { ok: boolean; className?: string }) {
  return (
    <Activity
      className={cn('size-3.5', ok ? 'text-success' : 'text-muted-foreground', className)}
      aria-hidden="true"
    />
  );
}
