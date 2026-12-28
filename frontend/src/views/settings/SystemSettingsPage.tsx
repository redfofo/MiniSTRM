import { useEffect, useState, type FormEvent } from 'react';
import { useLocation } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Label } from '@/components/ui/label';
import { Spinner } from '@/components/ui/spinner';
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group';
import { api } from '../../api';
import { useAuth } from '../../auth';
import { usePreferences, type ThemeMode } from '../../preferences';
import { queryClient } from '../../query';
import { Notice, PageHeading, Section, SettingRow } from '../../components/common';
import { PasswordInput } from '../../components/PasswordInput';

const themeOptions: { value: ThemeMode; label: string }[] = [
  { value: 'system', label: '跟随系统' },
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
];

export default function SystemSettingsPage() {
  const { hash } = useLocation();
  const theme = usePreferences((state) => state.theme);
  const setTheme = usePreferences((state) => state.setTheme);
  const cacheStatus = useQuery({ queryKey: ['cache-status'], queryFn: api.cacheStatus });

  useEffect(() => {
    if (!hash) return;
    const id = hash.slice(1);
    const el = document.getElementById(id);
    if (!el) return;
    const target = el.closest('[role="region"]') ?? el;
    const raf = requestAnimationFrame(() => {
      target.scrollIntoView({ block: 'start' });
    });
    return () => cancelAnimationFrame(raf);
  }, [hash]);

  const [currentPassword, setCurrentPassword] = useState('');
  const [newPassword, setNewPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [pwError, setPwError] = useState('');
  const [pwBusy, setPwBusy] = useState(false);
  const [clearing, setClearing] = useState(false);

  async function clearCaches() {
    setClearing(true);
    try {
      const res = await api.clearCache();
      toast.success(`已清空直链缓存 ${res.direct_link_cleared} 条、Emby 缓存 ${res.emby_cache_cleared} 条`);
      void queryClient.invalidateQueries({ queryKey: ['cache-status'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清空失败');
    } finally {
      setClearing(false);
    }
  }

  async function submitPassword(event: FormEvent) {
    event.preventDefault();
    setPwError('');
    if (!currentPassword || !newPassword) {
      setPwError('请输入当前密码和新密码');
      return;
    }
    if (newPassword.length < 10) {
      setPwError('新密码至少 10 位');
      return;
    }
    if (newPassword !== confirmPassword) {
      setPwError('两次输入的新密码不一致');
      return;
    }
    setPwBusy(true);
    try {
      await api.changePassword(currentPassword, newPassword);
      toast.success('密码已修改，请重新登录');
      useAuth.getState().markLoggedOut();
    } catch (err) {
      setPwError(err instanceof Error ? err.message : '修改失败');
    } finally {
      setPwBusy(false);
    }
  }

  return (
    <>
      <PageHeading title="外观与安全" />

      <Section id="sys-theme" title="外观">
        <SettingRow label="界面主题">
          <ToggleGroup
            type="single"
            variant="outline"
            size="sm"
            value={theme}
            onValueChange={(value) => value && setTheme(value as ThemeMode)}
          >
            {themeOptions.map((opt) => (
              <ToggleGroupItem key={opt.value} value={opt.value}>
                {opt.label}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </SettingRow>
      </Section>

      <Section id="sys-cache" title="运行缓存">
        <div className="grid gap-3 sm:grid-cols-3">
          <SettingRow label="直链缓存">
            <Badge variant="secondary">{cacheStatus.data?.direct_link_entries ?? 0} 条</Badge>
          </SettingRow>
          <SettingRow label="Emby 条目缓存">
            <Badge variant="secondary">{cacheStatus.data?.pickcode_entries ?? 0} 条</Badge>
          </SettingRow>
          <SettingRow label="设备用户缓存">
            <Badge variant="secondary">{cacheStatus.data?.device_user_entries ?? 0} 条</Badge>
          </SettingRow>
        </div>
        <div>
          <Button variant="outline" disabled={clearing} onClick={() => void clearCaches()}>
            {clearing ? <Spinner /> : <Trash2 />}
            清空全部缓存
          </Button>
        </div>
      </Section>

      <Section
        id="sys-password"
        title="修改管理员密码"
        tip="修改后所有已登录会话会立即失效。"
        className="scroll-mt-[calc(var(--header-height)+1rem)]"
      >
        <form onSubmit={submitPassword} className="flex max-w-md flex-col gap-3">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="pw-current">当前密码</Label>
            <PasswordInput id="pw-current" autoComplete="current-password" value={currentPassword} onChange={(e) => setCurrentPassword(e.target.value)} />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="pw-new">新密码（至少 10 位）</Label>
            <PasswordInput id="pw-new" autoComplete="new-password" value={newPassword} onChange={(e) => setNewPassword(e.target.value)} />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="pw-confirm">确认新密码</Label>
            <PasswordInput id="pw-confirm" autoComplete="new-password" value={confirmPassword} onChange={(e) => setConfirmPassword(e.target.value)} />
          </div>
          {pwError && <Notice title={pwError} />}
          <div>
            <Button type="submit" disabled={pwBusy}>
              {pwBusy && <Spinner />}
              更新密码
            </Button>
          </div>
        </form>
      </Section>
    </>
  );
}
