import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Plus, QrCode, RefreshCw, ShieldCheck, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Spinner } from '@/components/ui/spinner';
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group';
import { cn } from '@/lib/utils';
import { api, type AccountItem, type AuthStrategy, type QRStartResponse } from '../api';
import { queryClient } from '../query';
import { CredentialStatusBadge } from '../components/AccountAuthBadges';
import { EmptyState, LinesSkeleton, Notice, Section, SettingRow } from '../components/common';

const strategyOptions: { value: AuthStrategy; label: string; desc: string }[] = [
  { value: 'cookie', label: '仅 Cookie', desc: '只走 Cookie 接口' },
  { value: 'open', label: '仅 OpenAPI', desc: '只走官方 OpenAPI' },
  { value: 'cookie_first', label: 'Cookie 优先', desc: '失败自动回退 OpenAPI' },
  { value: 'open_first', label: 'OpenAPI 优先', desc: '失败自动回退 Cookie' },
];

type AddTab = 'cookie-qr' | 'open-qr' | 'cookie-manual';

export default function AccountsView() {
  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });
  const accountsQuery = useQuery({ queryKey: ['accounts'], queryFn: api.accounts });
  const healthQuery = useQuery({
    queryKey: ['accounts-health'],
    queryFn: () => api.accountsHealth(false),
    staleTime: 60_000,
  });
  const bindingsQuery = useQuery({ queryKey: ['bindings'], queryFn: api.bindings });

  const [tab, setTab] = useState<AddTab>('cookie-qr');
  const [updatingId, setUpdatingId] = useState<number | null>(null);

  // Manual Cookie form
  const [manualName, setManualName] = useState('115 主账号');
  const [manualRole, setManualRole] = useState<'main' | 'sub'>('main');
  const [manualClient, setManualClient] = useState('web');
  const [manualCookie, setManualCookie] = useState('');
  const [manualBusy, setManualBusy] = useState(false);

  // QR Login state (shared UI for Cookie QR and Open API QR)
  const [qrRole, setQrRole] = useState<'main' | 'sub'>('main');
  const [qrName, setQrName] = useState('');
  const [qrApp, setQrApp] = useState('web');
  const [openAppID, setOpenAppID] = useState('');
  const [qrKind, setQrKind] = useState<'cookie' | 'open' | null>(null);
  const [qrSession, setQrSession] = useState<QRStartResponse | null>(null);
  const [qrImgURL, setQrImgURL] = useState('');
  const [qrStatus, setQrStatus] = useState('');
  const [qrStarting, setQrStarting] = useState(false);
  const pollTimer = useRef<number | null>(null);

  // Emby binding form
  const [embyUserID, setEmbyUserID] = useState('');
  const [bindAccountID, setBindAccountID] = useState('');
  const [bindBusy, setBindBusy] = useState(false);

  useEffect(() => {
    return () => {
      if (pollTimer.current) window.clearInterval(pollTimer.current);
    };
  }, []);

  function stopPolling() {
    if (pollTimer.current) {
      window.clearInterval(pollTimer.current);
      pollTimer.current = null;
    }
  }

  function refreshAll() {
    void queryClient.invalidateQueries({ queryKey: ['accounts'] });
    void queryClient.invalidateQueries({ queryKey: ['accounts-health'] });
    void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    void queryClient.invalidateQueries({ queryKey: ['bindings'] });
  }

  async function recheckHealth() {
    try {
      await queryClient.fetchQuery({
        queryKey: ['accounts-health'],
        queryFn: () => api.accountsHealth(true),
        staleTime: 0,
      });
      toast.success('已完成凭据有效性检测');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '凭据检测失败');
    }
  }

  async function handleStrategyChange(account: AccountItem, next: AuthStrategy) {
    setUpdatingId(account.id);
    try {
      await api.updateAccountStrategy(account.id, next);
      toast.success(`已将「${account.name}」策略切换为 ${strategyOptions.find((o) => o.value === next)?.label || next}`);
      refreshAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '策略更新失败');
    } finally {
      setUpdatingId(null);
    }
  }

  async function handleStartQR(kind: 'cookie' | 'open') {
    if (kind === 'open' && !openAppID.trim()) {
      toast.error('请先填写 115 开放平台 AppID');
      return;
    }
    stopPolling();
    setQrStarting(true);
    setQrStatus('');
    try {
      const sess =
        kind === 'cookie'
          ? await api.startCookieQR({ app: qrApp, account_name: qrName.trim(), role: qrRole })
          : await api.startOpenQR({ app_id: openAppID.trim(), account_name: qrName.trim(), role: qrRole });
      setQrKind(kind);
      setQrSession(sess);
      setQrImgURL(kind === 'cookie' ? api.cookieQRImageURL(sess.token) : api.openQRImageURL(sess.token));
      setQrStatus('pending');

      pollTimer.current = window.setInterval(async () => {
        try {
          const poll = kind === 'cookie' ? await api.pollCookieQR(sess.token) : await api.pollOpenQR(sess.token);
          setQrStatus(poll.status);
          if (poll.status === 'claimed' && (poll as { account_id?: number }).account_id) {
            stopPolling();
            toast.success(kind === 'cookie' ? 'Cookie 扫码登录成功并已入库' : 'OpenAPI 授权成功并已入库');
            refreshAll();
          } else if (poll.status === 'claimed') {
            stopPolling();
            toast.warning('授权已被认领，请刷新账号列表确认入库状态');
            refreshAll();
          } else if (poll.status === 'expired') {
            stopPolling();
            toast.error('二维码已过期，请重新生成');
          }
        } catch (err) {
          const msg = err instanceof Error ? err.message : '轮询扫码状态失败';
          // Stop polling on explicit conflicts or server persistence errors so user sees the real cause.
          if (msg.includes('UID') || msg.includes('不一致') || msg.includes('失败') || msg.includes('409') || msg.includes('500')) {
            stopPolling();
            toast.error(msg);
          }
        }
      }, 2000);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '生成二维码失败');
    } finally {
      setQrStarting(false);
    }
  }

  async function handleManualSubmit(event: FormEvent) {
    event.preventDefault();
    if (!manualCookie.trim()) {
      toast.error('请填写 Cookie');
      return;
    }
    const payload = {
      name: manualName.trim() || (manualRole === 'main' ? '115 主账号' : '115 子账号'),
      client_type: manualClient,
      role: manualRole,
      cookie: manualCookie.trim(),
    };
    setManualBusy(true);
    try {
      await api.createAccount(payload);
      toast.success('账号 Cookie 已保存');
      setManualCookie('');
      refreshAll();
    } catch (err) {
      const msg = err instanceof Error ? err.message : '保存失败';
      if (manualRole === 'main' && (msg.includes('UID') || msg.includes('不一致'))) {
        if (window.confirm(`${msg}\n\n是否确认切换主账号？（将清空旧 OpenAPI 凭据、目录缓存、增量游标，并将旧播放副本标记清理）`)) {
          try {
            await api.createAccount({ ...payload, switch_account: true });
            toast.success('已切换主账号并清理旧账号缓存');
            setManualCookie('');
            refreshAll();
          } catch (switchErr) {
            toast.error(switchErr instanceof Error ? switchErr.message : '切换主账号失败');
          }
          return;
        }
      }
      toast.error(msg);
    } finally {
      setManualBusy(false);
    }
  }

  async function handleCreateBinding(event: FormEvent) {
    event.preventDefault();
    if (!embyUserID.trim() || !bindAccountID) {
      toast.error('请填写 Emby User ID 并选择子账号');
      return;
    }
    setBindBusy(true);
    try {
      await api.createBinding(embyUserID.trim(), Number(bindAccountID));
      toast.success('Emby 用户绑定已保存');
      setEmbyUserID('');
      refreshAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '绑定失败');
    } finally {
      setBindBusy(false);
    }
  }

  async function handleDeleteBinding(id: string) {
    try {
      await api.deleteBinding(id);
      toast.success('已解除绑定');
      refreshAll();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '解绑失败');
    }
  }

  const accounts = accountsQuery.data?.items ?? [];
  const subAccounts = accounts.filter((a) => a.role === 'sub');
  const bindings = bindingsQuery.data?.items ?? [];
  const qrClients = bootstrap.data?.qr_clients ?? [{ value: 'web', label: '网页版' }];

  const qrStatusText: Record<string, string> = {
    pending: '等待扫码…',
    scanned: '已扫码，请在 115 App 中确认授权',
    authorized: '授权成功，正在入库…',
    claimed: '授权成功并已写入账号表',
    expired: '二维码已过期',
  };

  return (
    <>
      <Section
        id="accounts-list"
        title="已接入账号"
        tip="支持同时保存 Cookie 与 OpenAPI。"
        action={
          <Button
            variant="outline"
            size="sm"
            disabled={healthQuery.isFetching}
            onClick={() => void recheckHealth()}
          >
            <RefreshCw className={cn(healthQuery.isFetching && 'animate-spin')} />
            检测状态
          </Button>
        }
      >
        {accountsQuery.isLoading ? (
          <LinesSkeleton rows={3} />
        ) : accounts.length === 0 ? (
          <EmptyState description="暂无 115 账号。" />
        ) : (
          <div className="flex flex-col gap-3">
            {accounts.map((acc) => {
              const health = healthQuery.data?.items.find((h) => h.id === acc.id);
              return (
              <SettingRow
                key={acc.id}
                label={
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span>{acc.name}</span>
                    <Badge variant={acc.role === 'main' ? 'default' : 'secondary'}>
                      {acc.role === 'main' ? '主账号' : '子账号'}
                    </Badge>
                    <CredentialStatusBadge
                      label="Cookie"
                      configured={acc.has_cookie}
                      status={health?.cookie_status}
                      loading={healthQuery.isLoading || healthQuery.isFetching}
                      message={health?.cookie_message}
                    />
                    <CredentialStatusBadge
                      label="OpenAPI"
                      configured={acc.has_open}
                      status={health?.open_status}
                      loading={healthQuery.isLoading || healthQuery.isFetching}
                      message={health?.open_message}
                    />
                  </div>
                }
                help={`ID #${acc.id} · 客户端 ${acc.client_type} · 临时目录 ${acc.temp_folder_path}`}
              >
                <Select
                  value={acc.auth_mode}
                  disabled={updatingId === acc.id}
                  onValueChange={(value) => void handleStrategyChange(acc, value as AuthStrategy)}
                >
                  <SelectTrigger className="w-40" aria-label={`切换 ${acc.name} 的鉴权策略`}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {strategyOptions.map((opt) => (
                      <SelectItem
                        key={opt.value}
                        value={opt.value}
                        disabled={
                          (opt.value === 'cookie' && !acc.has_cookie) ||
                          (opt.value === 'open' && !acc.has_open)
                        }
                      >
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </SettingRow>
              );
            })}
          </div>
        )}
      </Section>

      <Section
        id="accounts-add"
        title="添加或更新凭据"
        tip="重扫主账号会保留原有 OpenAPI Token。"
        action={
          <ToggleGroup
            type="single"
            variant="outline"
            size="sm"
            value={tab}
            onValueChange={(val) => val && setTab(val as AddTab)}
          >
            <ToggleGroupItem value="cookie-qr">Cookie 扫码</ToggleGroupItem>
            <ToggleGroupItem value="open-qr">OpenAPI 扫码</ToggleGroupItem>
            <ToggleGroupItem value="cookie-manual">手动 Cookie</ToggleGroupItem>
          </ToggleGroup>
        }
      >
        {(tab === 'cookie-qr' || tab === 'open-qr') && (
          <div className="grid gap-4 md:grid-cols-[1fr_220px]">
            <div className="flex flex-col gap-3">
              <div className="grid gap-3 sm:grid-cols-2">
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="qr-role">账号角色</Label>
                  <Select value={qrRole} onValueChange={(v) => setQrRole(v as 'main' | 'sub')}>
                    <SelectTrigger id="qr-role">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="main">主账号（唯一）</SelectItem>
                      <SelectItem value="sub">子账号（转存播放）</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="qr-name">账号备注名（可选）</Label>
                  <Input
                    id="qr-name"
                    placeholder={qrRole === 'main' ? '115 主账号' : '115 子账号'}
                    value={qrName}
                    onChange={(e) => setQrName(e.target.value)}
                  />
                </div>
              </div>

              {tab === 'cookie-qr' ? (
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="qr-app">模拟客户端</Label>
                  <Select value={qrApp} onValueChange={setQrApp}>
                    <SelectTrigger id="qr-app">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {qrClients.map((c) => (
                        <SelectItem key={c.value} value={c.value}>
                          {c.label} ({c.value})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              ) : (
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="open-app-id">115 开放平台 AppID</Label>
                  <Input
                    id="open-app-id"
                    placeholder="例如：100195125"
                    value={openAppID}
                    onChange={(e) => setOpenAppID(e.target.value)}
                  />
                </div>
              )}

              <div>
                <Button
                  type="button"
                  disabled={qrStarting}
                  onClick={() => void handleStartQR(tab === 'cookie-qr' ? 'cookie' : 'open')}
                >
                  {qrStarting ? <Spinner /> : <QrCode />}
                  生成{tab === 'cookie-qr' ? ' Cookie ' : ' OpenAPI '}二维码
                </Button>
              </div>

              {qrStatus && (
                <Notice
                  tone={qrStatus === 'expired' ? 'error' : qrStatus === 'claimed' || qrStatus === 'authorized' ? 'info' : 'warning'}
                  title={qrStatusText[qrStatus] || qrStatus}
                />
              )}
            </div>

            <div className="flex min-h-[200px] flex-col items-center justify-center rounded-xl border bg-muted/30 p-3">
              {qrSession && qrImgURL && qrKind === (tab === 'cookie-qr' ? 'cookie' : 'open') ? (
                <img src={qrImgURL} alt="115 登录二维码" className="size-44 rounded-lg bg-white p-2" />
              ) : (
                <span className="text-center text-xs text-muted-foreground">点击左侧按钮获取二维码</span>
              )}
            </div>
          </div>
        )}

        {tab === 'cookie-manual' && (
          <form onSubmit={handleManualSubmit} className="flex flex-col gap-3">
            <div className="grid gap-3 sm:grid-cols-3">
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="manual-role">角色</Label>
                <Select value={manualRole} onValueChange={(v) => setManualRole(v as 'main' | 'sub')}>
                  <SelectTrigger id="manual-role">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="main">主账号</SelectItem>
                    <SelectItem value="sub">子账号</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="manual-client">客户端类型</Label>
                <Input id="manual-client" value={manualClient} onChange={(e) => setManualClient(e.target.value)} />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="manual-name">备注名称</Label>
                <Input id="manual-name" value={manualName} onChange={(e) => setManualName(e.target.value)} />
              </div>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="manual-cookie">Cookie</Label>
              <Input
                id="manual-cookie"
                placeholder="UID=...; CID=...; SEID=..."
                value={manualCookie}
                onChange={(e) => setManualCookie(e.target.value)}
              />
            </div>
            <div>
              <Button type="submit" disabled={manualBusy}>
                {manualBusy ? <Spinner /> : <ShieldCheck />}
                保存 Cookie
              </Button>
            </div>
          </form>
        )}
      </Section>

      <Section id="emby-bindings" title="Emby 用户绑定" tip="绑定后播放自动秒传转存至子账号。">
        <form onSubmit={handleCreateBinding} className="flex flex-wrap items-end gap-3">
          <div className="flex min-w-48 flex-1 flex-col gap-1.5">
            <Label htmlFor="emby-user-id">Emby User ID</Label>
            <Input
              id="emby-user-id"
              placeholder="输入 Emby 用户 ID"
              value={embyUserID}
              onChange={(e) => setEmbyUserID(e.target.value)}
            />
          </div>
          <div className="flex w-48 flex-col gap-1.5">
            <Label htmlFor="bind-account">目标子账号</Label>
            <Select value={bindAccountID} onValueChange={setBindAccountID}>
              <SelectTrigger id="bind-account">
                <SelectValue placeholder={subAccounts.length ? '选择子账号' : '无可用子账号'} />
              </SelectTrigger>
              <SelectContent>
                {subAccounts.map((acc) => (
                  <SelectItem key={acc.id} value={String(acc.id)}>
                    {acc.name} (#{acc.id})
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <Button type="submit" disabled={bindBusy || subAccounts.length === 0}>
            {bindBusy ? <Spinner /> : <Plus />}
            绑定
          </Button>
        </form>

        {bindings.length === 0 ? (
          <EmptyState description="暂无绑定。" />
        ) : (
          <div className="flex flex-col gap-2">
            {bindings.map((b) => (
              <SettingRow
                key={b.emby_user_id}
                label={
                  <span className="font-mono text-sm">
                    {b.emby_user_id}
                  </span>
                }
                help={`绑定账号：${b.name} (#${b.account_id})`}
              >
                <Button variant="outline" size="icon-sm" aria-label="解除绑定" onClick={() => void handleDeleteBinding(b.emby_user_id)}>
                  <Trash2 />
                </Button>
              </SettingRow>
            ))}
          </div>
        )}
      </Section>
    </>
  );
}
