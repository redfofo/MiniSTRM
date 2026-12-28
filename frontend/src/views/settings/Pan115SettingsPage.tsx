import { useEffect, useState, type FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { PlugZap, Save, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { api } from '../../api';
import { queryClient } from '../../query';
import { InfoTip, LinesSkeleton, PageHeading, Section, SettingRow } from '../../components/common';
import { PasswordInput } from '../../components/PasswordInput';

const strategyOptions = [
  { value: 'auto', label: '跟随账号' },
  { value: 'cookie', label: '仅 Cookie' },
  { value: 'open', label: '仅 OpenAPI' },
  { value: 'cookie_first', label: 'Cookie 优先' },
  { value: 'open_first', label: 'OpenAPI 优先' },
];

export default function Pan115SettingsPage() {
  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });

  const [globalStrategy, setGlobalStrategy] = useState('auto');
  const [uploadAuth, setUploadAuth] = useState('auto');
  const [downloadAuth, setDownloadAuth] = useState('auto');
  const [fileAuth, setFileAuth] = useState('auto');
  const [tempFolder, setTempFolder] = useState('/ministrm/临时');
  const [syncEnabled, setSyncEnabled] = useState(false);
  const [syncInterval, setSyncInterval] = useState('60');
  const [stableSec, setStableSec] = useState('10');
  const [pollSec, setPollSec] = useState('30');
  const [chunkMB, setChunkMB] = useState('10');
  const [cd2URL, setCD2URL] = useState('');
  const [cd2Token, setCD2Token] = useState('');
  const [cd2Immediate, setCD2Immediate] = useState(false);
  const [cd2Testing, setCD2Testing] = useState(false);
  const [saving, setSaving] = useState(false);

  const cd2TokenConfigured = Boolean(bootstrap.data?.configured_secrets?.cd2_api_token);

  useEffect(() => {
    const s = bootstrap.data?.settings;
    if (s) {
      setGlobalStrategy(s.pan115_auth_strategy || 'auto');
      setUploadAuth(s.pan115_upload_auth || 'auto');
      setDownloadAuth(s.pan115_download_auth || 'auto');
      setFileAuth(s.pan115_file_auth || 'auto');
      setTempFolder(s.temp_folder_path || '/ministrm/临时');
      setSyncEnabled(Boolean(s.sync_enabled));
      setSyncInterval(String(s.sync_interval_seconds ?? 60));
      setStableSec(String(s.upload_stable_seconds ?? 10));
      setPollSec(String(s.upload_poll_seconds ?? 30));
      setChunkMB(String(s.upload_chunk_size_mb ?? 10));
      setCD2URL(s.cd2_api_url || '');
      setCD2Immediate(Boolean(s.cd2_upload_immediately));
    }
  }, [bootstrap.data?.settings]);

  async function testCD2Connection() {
    if (!cd2URL.trim()) {
      toast.error('请先填写 CloudDrive2 API 地址');
      return;
    }
    setCD2Testing(true);
    try {
      const res = await api.testCD2({
        api_url: cd2URL.trim(),
        ...(cd2Token.trim() ? { api_token: cd2Token.trim() } : {}),
      });
      const user = res.full_user_name || res.user_name || '未知用户';
      toast.success(`连接成功：${user}（${res.is_login ? '已登录' : '未登录'} · ${res.system_ready ? '就绪' : '初始化中'}）`);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '连接失败');
    } finally {
      setCD2Testing(false);
    }
  }

  async function clearCD2Token() {
    try {
      await api.saveSettings({ clear_cd2_api_token: true });
      setCD2Token('');
      toast.success('已清除 CloudDrive2 API Token');
      await queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清除失败');
    }
  }

  async function save(e: FormEvent) {
    e.preventDefault();
    setSaving(true);
    try {
      await api.saveSettings({
        pan115_auth_strategy: globalStrategy,
        pan115_upload_auth: uploadAuth,
        pan115_download_auth: downloadAuth,
        pan115_file_auth: fileAuth,
        temp_folder_path: tempFolder.trim() || '/ministrm/临时',
        sync_enabled: syncEnabled,
        sync_interval_seconds: Number(syncInterval) || 60,
        upload_stable_seconds: Number(stableSec) || 10,
        upload_poll_seconds: Number(pollSec) || 30,
        upload_chunk_size_mb: Number(chunkMB) || 10,
        cd2_api_url: cd2URL.trim(),
        cd2_api_token: cd2Token.trim(),
        cd2_upload_immediately: cd2Immediate,
      });
      setCD2Token('');
      toast.success('已保存（115 策略与 CD2 配置立即生效，定时同步与上传参数重启容器后生效）');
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
        <PageHeading title="115 与上传" />
        <LinesSkeleton rows={5} />
      </>
    );
  }

  return (
    <>
      <PageHeading title="115 与上传" />

      <form onSubmit={save} className="flex flex-col gap-4">
        <Section id="p115-strategy" title="接口策略" tip="优先策略在主通道失败时自动回退到备用通道，保存后立即生效。">
          <div className="grid gap-3 sm:grid-cols-2">
            {[
              { id: 'st-global', label: '全局默认', value: globalStrategy, set: setGlobalStrategy },
              { id: 'st-upload', label: '上传', value: uploadAuth, set: setUploadAuth },
              { id: 'st-down', label: '直链解析', value: downloadAuth, set: setDownloadAuth },
              { id: 'st-file', label: '文件读取 / 同步', value: fileAuth, set: setFileAuth },
            ].map((item) => (
              <div key={item.id} className="flex flex-col gap-1.5">
                <Label htmlFor={item.id}>{item.label}</Label>
                <Select value={item.value} onValueChange={item.set}>
                  <SelectTrigger id={item.id}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {strategyOptions.map((opt) => (
                      <SelectItem key={opt.value} value={opt.value}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            ))}
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="temp-folder" className="flex items-center gap-1.5">
              115 临时目录
              <InfoTip content="多端并发复制播放和子账号秒传转存使用的默认云盘目录。" />
            </Label>
            <Input id="temp-folder" value={tempFolder} onChange={(e) => setTempFolder(e.target.value)} className="font-mono text-xs" />
          </div>
        </Section>

        <Section id="p115-sync" title="同步与上传参数" tip="定时同步与上传参数修改后重启容器生效。">
          <SettingRow label="后台生活事件监控" tip="开启后仅按间隔拉取 115 生活事件（新增/移动/重命名/删除），不会自动触发全量扫描；监控目录在「上传与 STRM → 生活事件」中配置。">
            <Switch checked={syncEnabled} onCheckedChange={setSyncEnabled} />
          </SettingRow>
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="sync-int">同步间隔（秒）</Label>
              <Input id="sync-int" type="number" min={10} value={syncInterval} onChange={(e) => setSyncInterval(e.target.value)} />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="up-stable" className="flex items-center gap-1.5">
                稳定判定（秒）
                <InfoTip content="文件大小与修改时间保持不变多少秒后开始上传。" />
              </Label>
              <Input id="up-stable" type="number" min={1} value={stableSec} onChange={(e) => setStableSec(e.target.value)} />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="up-poll" className="flex items-center gap-1.5">
                轮询间隔（秒）
                <InfoTip content="网络挂载盘 fsnotify 漏事件时的兜底扫描间隔。" />
              </Label>
              <Input id="up-poll" type="number" min={5} value={pollSec} onChange={(e) => setPollSec(e.target.value)} />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="up-chunk">分片大小（MB）</Label>
              <Input id="up-chunk" type="number" min={1} max={100} value={chunkMB} onChange={(e) => setChunkMB(e.target.value)} />
            </div>
          </div>
        </Section>

        <Section
          id="cd2-api"
          title="CloudDrive2 API 上传"
          tip="可选通道。保存后立即生效，监控上传规则可选择将文件通过原生 gRPC 流式上传至 CloudDrive2（如挂载了多网盘）。API Token 需勾选创建文件夹、创建文件及写入权限。"
        >
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="cd2-url">CloudDrive2 API 地址</Label>
              <Input
                id="cd2-url"
                placeholder="http://127.0.0.1:19798"
                value={cd2URL}
                onChange={(e) => setCD2URL(e.target.value)}
                className="font-mono text-xs"
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="cd2-token" className="flex items-center gap-2">
                API Token
                {cd2TokenConfigured && <Badge variant="secondary">已配置</Badge>}
              </Label>
              <div className="flex gap-2">
                <div className="min-w-0 flex-1">
                  <PasswordInput
                    id="cd2-token"
                    placeholder={cd2TokenConfigured ? '留空保持现有 Token' : '在 CD2 后台 设置 → API 令牌 生成'}
                    value={cd2Token}
                    onChange={(e) => setCD2Token(e.target.value)}
                  />
                </div>
                {cd2TokenConfigured && (
                  <Button type="button" variant="outline" size="icon" aria-label="清除 Token" onClick={() => void clearCD2Token()}>
                    <Trash2 />
                  </Button>
                )}
              </div>
            </div>
          </div>

          <SettingRow
            label="立即上传（uploadImmediately）"
            tip="CloudDrive2 1.1.1+ 支持：关闭文件后跳过等待空闲上传槽位并置顶排队，适合需要即时同步的小文件。"
          >
            <Switch checked={cd2Immediate} onCheckedChange={setCD2Immediate} />
          </SettingRow>

          <div>
            <Button type="button" variant="outline" size="sm" disabled={cd2Testing} onClick={() => void testCD2Connection()}>
              {cd2Testing ? <Spinner /> : <PlugZap />}
              测试连接
            </Button>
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
