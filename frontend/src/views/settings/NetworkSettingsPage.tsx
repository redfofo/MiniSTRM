import { useEffect, useState, type FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Save } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { api } from '../../api';
import { queryClient } from '../../query';
import { InfoTip, LinesSkeleton, PageHeading, Section, SettingRow } from '../../components/common';

export default function NetworkSettingsPage() {
  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });

  const [proxyEnabled, setProxyEnabled] = useState(false);
  const [proxyURL, setProxyURL] = useState('');
  const [trustedIPs, setTrustedIPs] = useState('');
  const [timeoutSec, setTimeoutSec] = useState('30');
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    const s = bootstrap.data?.settings;
    if (s) {
      setProxyEnabled(Boolean(s.system_proxy_enabled));
      setProxyURL(s.system_proxy || '');
      setTrustedIPs(s.trusted_proxy_ips || '');
      setTimeoutSec(String(s.request_timeout_seconds ?? 30));
    }
  }, [bootstrap.data?.settings]);

  async function save(e: FormEvent) {
    e.preventDefault();
    setSaving(true);
    try {
      await api.saveSettings({
        system_proxy_enabled: proxyEnabled,
        system_proxy: proxyURL.trim(),
        trusted_proxy_ips: trustedIPs.trim(),
        request_timeout_seconds: Number(timeoutSec) || 30,
      });
      toast.success('已保存（重启容器后生效）');
      await queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败');
    } finally {
      setSaving(false);
    }
  }

  if (bootstrap.isLoading) {
    return (
      <>
        <PageHeading title="网络与代理" />
        <LinesSkeleton rows={3} />
      </>
    );
  }

  return (
    <>
      <PageHeading title="网络与代理" />

      <form onSubmit={save} className="flex flex-col gap-4">
        <Section id="net-proxy" title="出站代理" tip="仅作用于 115 等外部请求；内网 Emby 直连不受影响。修改后重启容器生效。">
          <SettingRow label="启用系统代理">
            <Switch checked={proxyEnabled} onCheckedChange={setProxyEnabled} />
          </SettingRow>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="sys-proxy" className="flex items-center gap-1.5">
              代理地址
              <InfoTip content="支持 http:// 或 socks5://，例如 http://127.0.0.1:7890。" />
            </Label>
            <Input
              id="sys-proxy"
              placeholder="http://127.0.0.1:7890"
              value={proxyURL}
              onChange={(e) => setProxyURL(e.target.value)}
              className="font-mono text-xs"
            />
          </div>
        </Section>

        <Section id="net-misc" title="反代与超时" tip="修改后重启容器生效。">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="trusted-ips" className="flex items-center gap-1.5">
                可信反向代理 IP / CIDR
                <InfoTip content="多个值用逗号分隔；仅信任这些来源传入的 X-Forwarded-For / X-Real-IP。" />
              </Label>
              <Input
                id="trusted-ips"
                placeholder="10.0.0.0/8,172.17.0.1"
                value={trustedIPs}
                onChange={(e) => setTrustedIPs(e.target.value)}
                className="font-mono text-xs"
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="req-timeout">请求超时（秒）</Label>
              <Input id="req-timeout" type="number" min={5} max={300} value={timeoutSec} onChange={(e) => setTimeoutSec(e.target.value)} />
            </div>
          </div>
        </Section>

        <div>
          <Button type="submit" disabled={saving}>
            {saving ? <Spinner /> : <Save />}
            保存
          </Button>
        </div>
      </form>
    </>
  );
}
