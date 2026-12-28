import { useEffect, useState, type FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Copy, RefreshCw, Save, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Spinner } from '@/components/ui/spinner';
import { api } from '../../api';
import { queryClient } from '../../query';
import { InfoTip, LinesSkeleton, PageHeading, Section } from '../../components/common';
import { PasswordInput } from '../../components/PasswordInput';

export default function EmbySettingsPage() {
  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });
  const embyStatus = useQuery({ queryKey: ['emby-status'], queryFn: api.embyStatus });

  const [embyURL, setEmbyURL] = useState('');
  const [embyAPIKey, setEmbyAPIKey] = useState('');
  const [embyMappings, setEmbyMappings] = useState('');
  const [embyDeleteMode, setEmbyDeleteMode] = useState<'off' | 'cloud'>('off');
  const [webhookSecret, setWebhookSecret] = useState('');
  const [cacheTTL, setCacheTTL] = useState('600');
  const [copyRetention, setCopyRetention] = useState('30');
  const [saving, setSaving] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);

  useEffect(() => {
    const s = bootstrap.data?.settings;
    if (s) {
      setEmbyURL(s.emby_url || '');
      setEmbyMappings(s.emby_delete_mappings || '');
      setEmbyDeleteMode(s.emby_delete_mode === 'cloud' ? 'cloud' : 'off');
      setCacheTTL(String(s.direct_link_cache_ttl_seconds ?? 600));
      setCopyRetention(String(s.playback_copy_retention_minutes ?? 30));
    }
  }, [bootstrap.data?.settings]);

  const savedWebhookSecret = bootstrap.data?.settings?.emby_webhook_secret || '';
  const webhookBaseURL = `${typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:3005'}/api/webhooks/emby`;
  const webhookURL = savedWebhookSecret
    ? `${webhookBaseURL}?secret=${encodeURIComponent(savedWebhookSecret)}`
    : webhookBaseURL;

  async function save(e: FormEvent) {
    e.preventDefault();
    setSaving(true);
    try {
      await api.saveSettings({
        emby_url: embyURL.trim(),
        emby_delete_mappings: embyMappings.trim(),
        emby_delete_mode: embyDeleteMode,
        direct_link_cache_ttl_seconds: Number(cacheTTL) || 600,
        playback_copy_retention_minutes: Number(copyRetention) || 30,
        ...(embyAPIKey.trim() ? { emby_api_key: embyAPIKey.trim() } : {}),
        ...(webhookSecret.trim() ? { emby_webhook_secret: webhookSecret.trim() } : {}),
      });
      setEmbyAPIKey('');
      setWebhookSecret('');
      toast.success('已保存');
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['bootstrap'] }),
        queryClient.invalidateQueries({ queryKey: ['emby-status'] }),
      ]);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败');
    } finally {
      setSaving(false);
    }
  }

  async function clearKey(field: 'clear_emby_api_key' | 'clear_emby_webhook_secret') {
    setSaving(true);
    try {
      await api.saveSettings({ [field]: true });
      toast.success('已清除');
      await queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '操作失败');
    } finally {
      setSaving(false);
    }
  }

  async function runAction(action: 'refresh' | 'copies') {
    setBusy(action);
    try {
      if (action === 'refresh') {
        const res = await api.refreshEmbyLibrary();
        toast.success(`已触发刷新（${res.mode}）`);
      } else {
        const res = await api.cleanupPlaybackCopies();
        toast.success(`已清理 ${res.deleted} 个副本${res.failed ? `，失败 ${res.failed}` : ''}`);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '操作失败');
    } finally {
      setBusy(null);
    }
  }

  if (bootstrap.isLoading) {
    return (
      <>
        <PageHeading title="Emby 与播放" />
        <LinesSkeleton rows={5} />
      </>
    );
  }

  return (
    <>
      <PageHeading title="Emby 与播放">
        <Badge variant={embyStatus.data?.available ? 'secondary' : 'outline'}>
          {embyStatus.data?.available ? `在线${embyStatus.data.version ? ` v${embyStatus.data.version}` : ''}` : '离线'}
        </Badge>
        {embyStatus.data?.api_key_valid === true && <Badge variant="secondary">Key 有效</Badge>}
        {embyStatus.data?.api_key_valid === false && <Badge variant="destructive">Key 无效</Badge>}
      </PageHeading>

      <form onSubmit={save} className="flex flex-col gap-4">
        <Section id="emby-conn" title="连接配置" tip="保存后立即热更新 :8090 反向代理上游，无需重启。">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="emby-url" className="flex items-center gap-1.5">
                Emby 地址
                <InfoTip content="上游 Emby 实际地址，如 http://10.0.0.10:8096。" />
              </Label>
              <Input
                id="emby-url"
                placeholder="http://172.17.0.1:8096"
                value={embyURL}
                onChange={(e) => setEmbyURL(e.target.value)}
                className="font-mono text-xs"
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="emby-key" className="flex items-center gap-1.5">
                API Key
                <InfoTip content="用于验证连接、播放条目解析、DeviceId 反查用户及自动刷新媒体库。留空保留原值。" />
                {bootstrap.data?.configured_secrets?.emby_api_key && (
                  <Badge variant="outline" className="ml-1 text-[10px]">已配置</Badge>
                )}
              </Label>
              <div className="flex gap-2">
                <div className="flex-1">
                  <PasswordInput
                    id="emby-key"
                    placeholder={bootstrap.data?.configured_secrets?.emby_api_key ? '留空保持不变' : '输入 API Key'}
                    value={embyAPIKey}
                    onChange={(e) => setEmbyAPIKey(e.target.value)}
                  />
                </div>
                {bootstrap.data?.configured_secrets?.emby_api_key && (
                  <Button type="button" variant="outline" size="icon" aria-label="清除 API Key" onClick={() => void clearKey('clear_emby_api_key')}>
                    <Trash2 />
                  </Button>
                )}
              </div>
            </div>
          </div>
        </Section>

        <Section id="emby-delete" title="删除联动 Webhook" tip="Emby 删除条目时会自行删除本地 .strm；开启后根据映射路径同步删除 115 网盘文件并清理索引。">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="emby-del-mode">联动模式</Label>
              <Select value={embyDeleteMode} onValueChange={(v) => setEmbyDeleteMode(v as 'off' | 'cloud')}>
                <SelectTrigger id="emby-del-mode">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="off">关闭</SelectItem>
                  <SelectItem value="cloud">联动删除 115 文件</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="emby-del-map" className="flex items-center gap-1.5">
                删除路径映射
                <InfoTip content="格式：Emby路径=115网盘路径（多条用逗号/分号/换行分隔），如 /strm=/CloudMedia/媒体库。" />
              </Label>
              <Input
                id="emby-del-map"
                placeholder="/strm=/CloudMedia/媒体库"
                value={embyMappings}
                onChange={(e) => setEmbyMappings(e.target.value)}
                className="font-mono text-xs"
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="emby-wh-secret" className="flex items-center gap-1.5">
                Webhook 密钥
                <InfoTip content="可选。配置后需在请求头 X-MiniSTRM-Webhook-Secret 或 ?secret= 中携带。" />
                {bootstrap.data?.configured_secrets?.emby_webhook_secret && (
                  <Badge variant="outline" className="ml-1 text-[10px]">已配置</Badge>
                )}
              </Label>
              <div className="flex gap-2">
                <div className="flex-1">
                  <PasswordInput
                    id="emby-wh-secret"
                    placeholder={bootstrap.data?.configured_secrets?.emby_webhook_secret ? '留空保持不变' : '可选'}
                    value={webhookSecret}
                    onChange={(e) => setWebhookSecret(e.target.value)}
                  />
                </div>
                {bootstrap.data?.configured_secrets?.emby_webhook_secret && (
                  <Button type="button" variant="outline" size="icon" aria-label="清除密钥" onClick={() => void clearKey('clear_emby_webhook_secret')}>
                    <Trash2 />
                  </Button>
                )}
              </div>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label>Webhook 地址</Label>
              <div className="flex gap-2">
                <Input readOnly value={webhookURL} className="bg-muted/40 font-mono text-xs" />
                <Button
                  type="button"
                  variant="outline"
                  size="icon"
                  aria-label="复制 Webhook 地址"
                  onClick={() => {
                    void navigator.clipboard.writeText(webhookURL);
                    toast.success('已复制');
                  }}
                >
                  <Copy />
                </Button>
              </div>
            </div>
          </div>
        </Section>

        <Section id="emby-playback" title="播放参数" tip="缓存与副本保留参数保存后，重启容器对全部 worker 生效。">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="pb-ttl" className="flex items-center gap-1.5">
                直链缓存（秒）
                <InfoTip content="115 直链在内存中的缓存有效期，建议 300~900 秒。" />
              </Label>
              <Input id="pb-ttl" type="number" min={1} max={86400} value={cacheTTL} onChange={(e) => setCacheTTL(e.target.value)} />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="pb-retention" className="flex items-center gap-1.5">
                播放副本保留（分钟）
                <InfoTip content="主账号多端并发播放创建的临时副本闲置多久后自动清理。" />
              </Label>
              <Input id="pb-retention" type="number" min={1} max={10080} value={copyRetention} onChange={(e) => setCopyRetention(e.target.value)} />
            </div>
          </div>
        </Section>

        <div className="flex flex-wrap items-center gap-2">
          <Button type="submit" disabled={saving}>
            {saving ? <Spinner /> : <Save />}
            保存
          </Button>
          <Button type="button" variant="outline" disabled={busy !== null} onClick={() => void runAction('refresh')}>
            {busy === 'refresh' ? <Spinner /> : <RefreshCw />}
            刷新媒体库
          </Button>
          <Button type="button" variant="outline" disabled={busy !== null} onClick={() => void runAction('copies')}>
            {busy === 'copies' ? <Spinner /> : <Trash2 />}
            清理临时副本
          </Button>
        </div>
      </form>
    </>
  );
}
