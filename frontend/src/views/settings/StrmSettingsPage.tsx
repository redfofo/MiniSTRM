import { useEffect, useState, type FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { RefreshCw, Save } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { cn } from '@/lib/utils';
import { api } from '../../api';
import { queryClient } from '../../query';
import { InfoTip, LinesSkeleton, Section, SettingRow } from '../../components/common';

export default function StrmSettingsPage() {
  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });

  const [strmBaseURL, setStrmBaseURL] = useState('');
  const [strmDir, setStrmDir] = useState('');
  const [strmTemplate, setStrmTemplate] = useState('');
  const [strmEncoded, setStrmEncoded] = useState(false);
  const [minVideoMB, setMinVideoMB] = useState('0');
  const [videoExts, setVideoExts] = useState('');
  const [subtitleExts, setSubtitleExts] = useState('');
  const [saving, setSaving] = useState(false);
  const [rewriting, setRewriting] = useState(false);

  useEffect(() => {
    const s = bootstrap.data?.settings;
    if (s) {
      setStrmBaseURL(s.strm_base_url || s.public_url || 'http://127.0.0.1:3005');
      setStrmDir(s.strm_dir || '/strm');
      setStrmTemplate(s.strm_url_template || '');
      setStrmEncoded(Boolean(s.strm_content_encoded));
      setMinVideoMB(s.min_video_size_mb || '0');
      setVideoExts(s.video_extensions || '');
      setSubtitleExts(s.subtitle_extensions || '');
    }
  }, [bootstrap.data?.settings]);

  async function save(e: FormEvent) {
    e.preventDefault();
    setSaving(true);
    try {
      await api.saveSettings({
        strm_base_url: strmBaseURL.trim(),
        strm_dir: strmDir.trim(),
        strm_url_template: strmTemplate.trim(),
        strm_content_encoded: strmEncoded,
        min_video_size_mb: Number(minVideoMB) || 0,
        video_extensions: videoExts.trim(),
        subtitle_extensions: subtitleExts.trim(),
      });
      toast.success('已保存');
      await queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败');
    } finally {
      setSaving(false);
    }
  }

  async function rewriteExisting() {
    setRewriting(true);
    try {
      const res = await api.refreshSTRMURLs();
      toast.success(`已重写 ${res.updated} 个文件`);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '重写失败');
    } finally {
      setRewriting(false);
    }
  }

  if (bootstrap.isLoading) {
    return <LinesSkeleton rows={5} />;
  }

  return (
    <>
      <form onSubmit={save} className="flex flex-col gap-4">
        <Section id="strm-base" title="基础输出">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="strm-base-url" className="flex items-center gap-1.5">
                直链入口地址
                <InfoTip content=":3005 同时提供网页管理台与直链 302 解析，如 http://10.0.0.10:3005。" />
              </Label>
              <Input
                id="strm-base-url"
                placeholder="http://127.0.0.1:3005"
                value={strmBaseURL}
                onChange={(e) => setStrmBaseURL(e.target.value)}
                className="font-mono text-xs"
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="strm-default-dir" className="flex items-center gap-1.5">
                默认 STRM 目录
                <InfoTip content="未单独指定输出目录时使用的本地根路径。" />
              </Label>
              <Input
                id="strm-default-dir"
                placeholder="/strm"
                value={strmDir}
                onChange={(e) => setStrmDir(e.target.value)}
                className="font-mono text-xs"
              />
            </div>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="strm-min-mb" className="flex items-center gap-1.5">
                最小视频体积（MB）
                <InfoTip content="小于该体积的文件可被忽略，0 表示不限制。" />
              </Label>
              <Input id="strm-min-mb" type="number" min={0} value={minVideoMB} onChange={(e) => setMinVideoMB(e.target.value)} />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="strm-exts" className="flex items-center gap-1.5">
                视频后缀
                <InfoTip content="逗号分隔，如 .mkv,.mp4,.iso。" />
              </Label>
              <Input id="strm-exts" value={videoExts} onChange={(e) => setVideoExts(e.target.value)} className="font-mono text-xs" />
            </div>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="strm-sub-exts" className="flex items-center gap-1.5">
              字幕后缀
              <InfoTip content="逗号分隔，留空则使用默认列表（.srt,.ass,.ssa,.sub,.idx,.vtt,.sup,.lrc）。" />
            </Label>
            <Input
              id="strm-sub-exts"
              placeholder=".srt,.ass,.ssa,.sub,.idx,.vtt,.sup,.lrc"
              value={subtitleExts}
              onChange={(e) => setSubtitleExts(e.target.value)}
              className="font-mono text-xs"
            />
          </div>
        </Section>

        <Section id="strm-tpl" title="内容格式模板">
          <SettingRow label="默认 URL 编码" tip="仅在模板留空时生效。">
            <Switch checked={strmEncoded} onCheckedChange={setStrmEncoded} />
          </SettingRow>
          <Input
            id="strm-tpl-input"
            placeholder="{{redirect_base}}/redirect/p/{{pick_code}}/{{filename}}"
            value={strmTemplate}
            onChange={(e) => setStrmTemplate(e.target.value)}
            className="font-mono text-xs"
          />
          <div className="rounded-lg border bg-muted/40 px-3 py-2 font-mono text-xs break-all text-muted-foreground">
            {renderPreview(strmTemplate, strmBaseURL || 'http://10.0.0.10:3005', strmEncoded)}
          </div>
          <div className="flex flex-wrap gap-1.5 text-[11px] text-muted-foreground">
            {['{{redirect_base}}', '{{pick_code}}', '{{file_id}}', '{{filename}}', '{{encoded_filename}}', '{{cloud_path}}'].map((tok) => (
              <Button
                key={tok}
                type="button"
                variant="outline"
                size="xs"
                onClick={() => setStrmTemplate((prev) => prev + tok)}
                className="h-auto rounded px-1.5 py-0.5 font-mono text-[11px] font-normal"
              >
                {tok}
              </Button>
            ))}
          </div>
          {(bootstrap.data?.strm_template_presets ?? []).length > 0 && (
            <div className="grid gap-2 sm:grid-cols-2">
              {(bootstrap.data?.strm_template_presets ?? []).map((preset) => {
                const active = strmTemplate.trim() === preset.template || (strmTemplate.trim() === '' && preset.id === 'short_path');
                return (
                  <Button
                    key={preset.id}
                    type="button"
                    variant="outline"
                    onClick={() => setStrmTemplate(preset.id === 'short_path' ? '' : preset.template)}
                    className={cn(
                      'flex h-auto flex-col items-stretch justify-start gap-1 rounded-lg p-3 text-left font-normal whitespace-normal',
                      active && 'border-foreground bg-accent/50',
                    )}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-sm font-medium">{preset.label}</span>
                      {active && <Badge variant="secondary">当前</Badge>}
                    </div>
                    <code className="truncate rounded bg-muted px-1.5 py-0.5 font-mono text-[11px]">{preset.example}</code>
                  </Button>
                );
              })}
            </div>
          )}
        </Section>

        <div className="flex flex-wrap items-center gap-2">
          <Button type="submit" disabled={saving}>
            {saving ? <Spinner /> : <Save />}
            保存
          </Button>
          <Button type="button" variant="outline" disabled={rewriting} onClick={() => void rewriteExisting()}>
            {rewriting ? <Spinner /> : <RefreshCw />}
            重写存量 STRM
          </Button>
        </div>
      </form>
    </>
  );
}

function renderPreview(tpl: string, baseURL: string, encodeDefault: boolean): string {
  const base = baseURL.replace(/\/+$/, '');
  const cloudPath = '/Movies/Dune (2021).mkv';
  const fileName = 'Dune (2021).mkv';
  const encName = encodeURIComponent(fileName).replace(/\(/g, '%28').replace(/\)/g, '%29');
  const pick = 'abc123';
  const trimmed = tpl.trim();
  if (!trimmed) {
    return `${base}/redirect/p/${pick}/${encodeDefault ? encName : fileName}`;
  }
  return trimmed
    .replaceAll('{{redirect_base}}', base)
    .replaceAll('{{pick_code}}', pick)
    .replaceAll('{{file_id}}', '3536137016')
    .replaceAll('{{filename}}', fileName)
    .replaceAll('{{encoded_filename}}', encName)
    .replaceAll('{{cloud_path}}', cloudPath);
}
