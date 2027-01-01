import { useState, type FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { FolderOpen, Pencil, Play, Plus, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group';
import { api, type LifeEventRule, type STRMRule, type UploadRule } from '../api';
import { queryClient } from '../query';
import { StrmProgressCard, UploadProgressCard, useActivity } from '../components/ActivityCards';
import { EmptyState, LinesSkeleton, Section, SettingRow } from '../components/common';
import { CD2FolderPicker, CloudFolderPicker, LocalFolderPicker } from '../components/FolderPickerDialog';

type RuleTab = 'upload' | 'strm' | 'life';

type PickerTarget =
  | null
  | { kind: 'local'; field: 'upload_local' | 'upload_strm' | 'strm_local' | 'life_local' }
  | { kind: 'cloud'; field: 'upload_remote' | 'strm_remote' | 'life_remote' }
  | { kind: 'cd2'; field: 'upload_remote' };

export default function RulesView({ defaultTab = 'upload' }: { defaultTab?: RuleTab }) {
  const [tab, setTab] = useState<RuleTab>(defaultTab);
  const [picker, setPicker] = useState<PickerTarget>(null);
  const [deleteConfirm, setDeleteConfirm] = useState<{ kind: RuleTab; id: number; label: string } | null>(null);

  const uploadRulesQuery = useQuery({ queryKey: ['upload-rules'], queryFn: api.uploadRules });
  const strmRulesQuery = useQuery({ queryKey: ['strm-rules'], queryFn: api.strmRules });
  const lifeRulesQuery = useQuery({ queryKey: ['life-event-rules'], queryFn: api.lifeEventRules });
  const activity = useActivity();

  // Upload rule form state
  const [upDrawerOpen, setUpDrawerOpen] = useState(false);
  const [upEditId, setUpEditId] = useState<number | null>(null);
  const [upName, setUpName] = useState('');
  const [upLocal, setUpLocal] = useState('/link');
  const [upTargetType, setUpTargetType] = useState<'115' | 'cd2'>('115');
  const [upRemote, setUpRemote] = useState('/CloudMedia');
  const [upSTRMDir, setUpSTRMDir] = useState('');
  const [upGenSTRM, setUpGenSTRM] = useState(true);
  const [upDeleteLocal, setUpDeleteLocal] = useState(false);
  const [upExts, setUpExts] = useState('');
  const [upIgnore, setUpIgnore] = useState('');
  const [upDelayEnabled, setUpDelayEnabled] = useState(false);
  const [upDelayInterval, setUpDelayInterval] = useState('15');
  const [upDelayMaxChecks, setUpDelayMaxChecks] = useState('4');
  const [upDelayFallback, setUpDelayFallback] = useState<'upload' | 'fail' | 'skip'>('upload');
  const [upEnabled, setUpEnabled] = useState(true);
  const [upSaving, setUpSaving] = useState(false);

  // STRM rule form state
  const [strmDrawerOpen, setStrmDrawerOpen] = useState(false);
  const [strmEditId, setStrmEditId] = useState<number | null>(null);
  const [strmName, setStrmName] = useState('');
  const [strmRemote, setStrmRemote] = useState('/CloudMedia');
  const [strmFolderId, setStrmFolderId] = useState('');
  const [strmLocal, setStrmLocal] = useState('/strm');
  const [strmPolicy, setStrmPolicy] = useState<'overwrite' | 'skip'>('overwrite');
  const [strmEnabled, setStrmEnabled] = useState(true);
  const [strmSaving, setStrmSaving] = useState(false);
  const [runningRuleId, setRunningRuleId] = useState<number | null>(null);

  // Life-event watch rule form state
  const [lifeDrawerOpen, setLifeDrawerOpen] = useState(false);
  const [lifeEditId, setLifeEditId] = useState<number | null>(null);
  const [lifeName, setLifeName] = useState('');
  const [lifeRemote, setLifeRemote] = useState('/CloudMedia');
  const [lifeFolderId, setLifeFolderId] = useState('');
  const [lifeLocal, setLifeLocal] = useState('/strm');
  const [lifeEnabled, setLifeEnabled] = useState(true);
  const [lifeSaving, setLifeSaving] = useState(false);

  function resetUploadForm() {
    setUpEditId(null);
    setUpName('');
    setUpLocal('/link');
    setUpTargetType('115');
    setUpRemote('/CloudMedia');
    setUpSTRMDir('');
    setUpGenSTRM(true);
    setUpDeleteLocal(false);
    setUpExts('');
    setUpIgnore('');
    setUpDelayEnabled(false);
    setUpDelayInterval('15');
    setUpDelayMaxChecks('4');
    setUpDelayFallback('upload');
    setUpEnabled(true);
  }

  function openNewUploadRule() {
    resetUploadForm();
    setUpDrawerOpen(true);
  }

  function editUploadRule(rule: UploadRule) {
    setUpEditId(rule.id);
    setUpName(rule.name);
    setUpLocal(rule.local_dir);
    setUpTargetType(rule.target_type === 'cd2' ? 'cd2' : '115');
    setUpRemote(rule.remote_path);
    setUpSTRMDir(rule.strm_dir);
    setUpGenSTRM(rule.generate_strm);
    setUpDeleteLocal(rule.delete_local);
    setUpExts(rule.include_exts);
    setUpIgnore(rule.ignore_patterns);
    setUpDelayEnabled(Boolean(rule.delay_upload_enabled));
    setUpDelayInterval(String(rule.delay_interval_minutes ?? 15));
    setUpDelayMaxChecks(String(rule.delay_max_checks ?? 4));
    setUpDelayFallback(
      rule.delay_fallback_policy === 'fail' || rule.delay_fallback_policy === 'skip'
        ? rule.delay_fallback_policy
        : 'upload',
    );
    setUpEnabled(rule.enabled);
    setTab('upload');
    setUpDrawerOpen(true);
  }

  async function submitUploadRule(e: FormEvent) {
    e.preventDefault();
    if (!upLocal.trim()) {
      toast.error('请填写监控本地目录');
      return;
    }
    setUpSaving(true);
    const payload = {
      name: upName.trim() || `${upLocal.trim()} → ${upTargetType === 'cd2' ? 'CD2:' : '115:'}${upRemote.trim() || '/'}`,
      local_dir: upLocal.trim(),
      target_type: upTargetType,
      remote_path: upRemote.trim() || '/',
      strm_dir: upTargetType === 'cd2' ? '' : upSTRMDir.trim(),
      generate_strm: upTargetType === 'cd2' ? false : upGenSTRM,
      delete_local: upDeleteLocal,
      include_exts: upExts.trim(),
      ignore_patterns: upIgnore.trim(),
      delay_upload_enabled: upTargetType === 'cd2' ? false : upDelayEnabled,
      delay_interval_minutes: Math.max(1, Number.parseInt(upDelayInterval, 10) || 15),
      delay_max_checks: Math.max(1, Number.parseInt(upDelayMaxChecks, 10) || 4),
      delay_fallback_policy: upDelayFallback,
      enabled: upEnabled,
    };
    try {
      if (upEditId) {
        await api.updateUploadRule(upEditId, payload);
        toast.success('上传监控规则已更新并热重载');
      } else {
        await api.createUploadRule(payload);
        toast.success('上传监控规则已添加并开始监控');
      }
      resetUploadForm();
      setUpDrawerOpen(false);
      void queryClient.invalidateQueries({ queryKey: ['upload-rules'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败');
    } finally {
      setUpSaving(false);
    }
  }

  async function toggleUploadRule(rule: UploadRule, enabled: boolean) {
    try {
      await api.updateUploadRule(rule.id, { ...rule, enabled });
      void queryClient.invalidateQueries({ queryKey: ['upload-rules'] });
      toast.success(enabled ? '已启用该规则' : '已暂停该规则');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '操作失败');
    }
  }

  async function removeUploadRule(id: number) {
    try {
      await api.deleteUploadRule(id);
      if (upEditId === id) resetUploadForm();
      void queryClient.invalidateQueries({ queryKey: ['upload-rules'] });
      toast.success('规则已删除');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '删除失败');
    }
  }

  function resetSTRMForm() {
    setStrmEditId(null);
    setStrmName('');
    setStrmRemote('/CloudMedia');
    setStrmFolderId('');
    setStrmLocal('/strm');
    setStrmPolicy('overwrite');
    setStrmEnabled(true);
  }

  function openNewSTRMRule() {
    resetSTRMForm();
    setStrmDrawerOpen(true);
  }

  function editSTRMRule(rule: STRMRule) {
    setStrmEditId(rule.id);
    setStrmName(rule.name);
    setStrmRemote(rule.remote_path);
    setStrmFolderId(rule.remote_folder_id);
    setStrmLocal(rule.local_dir);
    setStrmPolicy(rule.overwrite_policy);
    setStrmEnabled(rule.enabled);
    setTab('strm');
    setStrmDrawerOpen(true);
  }

  async function submitSTRMRule(e: FormEvent) {
    e.preventDefault();
    if (!strmLocal.trim()) {
      toast.error('请填写目标本地 STRM 目录');
      return;
    }
    setStrmSaving(true);
    const payload = {
      name: strmName.trim() || `${strmRemote.trim() || '/'} → ${strmLocal.trim()}`,
      remote_path: strmRemote.trim() || '/',
      remote_folder_id: strmFolderId.trim(),
      local_dir: strmLocal.trim(),
      overwrite_policy: strmPolicy,
      enabled: strmEnabled,
    };
    try {
      if (strmEditId) {
        await api.updateSTRMRule(strmEditId, payload);
        toast.success('STRM 生成规则已更新');
      } else {
        await api.createSTRMRule(payload);
        toast.success('STRM 生成规则已添加');
      }
      resetSTRMForm();
      setStrmDrawerOpen(false);
      void queryClient.invalidateQueries({ queryKey: ['strm-rules'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败');
    } finally {
      setStrmSaving(false);
    }
  }

  async function runSTRMRule(rule: STRMRule) {
    setRunningRuleId(rule.id);
    try {
      const res = await api.runSTRMRule(rule.id);
      if (res.status === 'running') {
        toast.success(`已在后台启动「${rule.name || rule.remote_path}」扫描，可在活动面板查看实时进度`);
      } else {
        const subCount = res.subtitles ?? 0;
        toast.success(
          `生成完成：扫描 ${res.scanned}，新增 ${res.created}，更新 ${res.updated}，跳过 ${res.skipped}${subCount > 0 ? `，下载字幕 ${subCount}` : ''}`,
        );
      }
      void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
      void queryClient.invalidateQueries({ queryKey: ['activity'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '执行失败');
      void queryClient.invalidateQueries({ queryKey: ['activity'] });
    } finally {
      setRunningRuleId(null);
    }
  }

  async function toggleSTRMRule(rule: STRMRule, enabled: boolean) {
    try {
      await api.updateSTRMRule(rule.id, { ...rule, enabled });
      void queryClient.invalidateQueries({ queryKey: ['strm-rules'] });
      toast.success(enabled ? '已启用该 STRM 规则' : '已暂停该 STRM 规则');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '操作失败');
    }
  }

  async function removeSTRMRule(id: number) {
    try {
      await api.deleteSTRMRule(id);
      if (strmEditId === id) resetSTRMForm();
      void queryClient.invalidateQueries({ queryKey: ['strm-rules'] });
      toast.success('STRM 规则已删除');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '删除失败');
    }
  }

  function resetLifeForm() {
    setLifeEditId(null);
    setLifeName('');
    setLifeRemote('/CloudMedia');
    setLifeFolderId('');
    setLifeLocal('/strm');
    setLifeEnabled(true);
  }

  function openNewLifeRule() {
    resetLifeForm();
    setLifeDrawerOpen(true);
  }

  function editLifeRule(rule: LifeEventRule) {
    setLifeEditId(rule.id);
    setLifeName(rule.name);
    setLifeRemote(rule.remote_path);
    setLifeFolderId(rule.remote_folder_id);
    setLifeLocal(rule.local_dir);
    setLifeEnabled(rule.enabled);
    setTab('life');
    setLifeDrawerOpen(true);
  }

  async function submitLifeRule(e: FormEvent) {
    e.preventDefault();
    if (!lifeLocal.trim()) {
      toast.error('请填写目标本地 STRM 目录');
      return;
    }
    setLifeSaving(true);
    const payload = {
      name: lifeName.trim() || `${lifeRemote.trim() || '/'} → ${lifeLocal.trim()}`,
      remote_path: lifeRemote.trim() || '/',
      remote_folder_id: lifeFolderId.trim(),
      local_dir: lifeLocal.trim(),
      enabled: lifeEnabled,
    };
    try {
      if (lifeEditId) {
        await api.updateLifeEventRule(lifeEditId, payload);
        toast.success('生活事件监控目录已更新');
      } else {
        await api.createLifeEventRule(payload);
        toast.success('生活事件监控目录已添加');
      }
      resetLifeForm();
      setLifeDrawerOpen(false);
      void queryClient.invalidateQueries({ queryKey: ['life-event-rules'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存失败');
    } finally {
      setLifeSaving(false);
    }
  }

  async function toggleLifeRule(rule: LifeEventRule, enabled: boolean) {
    try {
      await api.updateLifeEventRule(rule.id, { ...rule, enabled });
      void queryClient.invalidateQueries({ queryKey: ['life-event-rules'] });
      toast.success(enabled ? '已启用该监控目录' : '已暂停该监控目录');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '操作失败');
    }
  }

  async function removeLifeRule(id: number) {
    try {
      await api.deleteLifeEventRule(id);
      if (lifeEditId === id) resetLifeForm();
      void queryClient.invalidateQueries({ queryKey: ['life-event-rules'] });
      toast.success('监控目录已删除');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '删除失败');
    }
  }

  const uploadRules = uploadRulesQuery.data?.items ?? [];
  const strmRules = strmRulesQuery.data?.items ?? [];
  const lifeRules = lifeRulesQuery.data?.items ?? [];

  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        <ToggleGroup type="single" variant="outline" value={tab} onValueChange={(v) => v && setTab(v as RuleTab)}>
          <ToggleGroupItem value="upload">监控上传 ({uploadRules.length})</ToggleGroupItem>
          <ToggleGroupItem value="strm">STRM 生成 ({strmRules.length})</ToggleGroupItem>
          <ToggleGroupItem value="life">生活事件 ({lifeRules.length})</ToggleGroupItem>
        </ToggleGroup>
      </div>

      {tab === 'upload' && (
        <>
          {(activity.data?.uploads ?? []).length > 0 && (
            <div className={(activity.data?.uploads ?? []).length >= 2 ? 'grid grid-cols-1 gap-3 lg:grid-cols-2' : 'grid grid-cols-1 gap-3'}>
              {(activity.data?.uploads ?? []).map((u) => (
                <UploadProgressCard key={u.key} upload={u} />
              ))}
            </div>
          )}
          <Section
            id="upload-rules-list"
            title="已配置的监控上传规则"
            tip="保存后自动热重载。"
            action={
              <Button size="sm" onClick={openNewUploadRule}>
                <Plus /> 新建规则
              </Button>
            }
          >
            {uploadRulesQuery.isLoading ? (
              <LinesSkeleton rows={3} />
            ) : uploadRules.length === 0 ? (
              <EmptyState description="暂无上传规则。" />
            ) : (
              <div className="flex flex-col gap-3">
                {uploadRules.map((rule) => (
                  <SettingRow
                    key={rule.id}
                    label={
                      <div className="flex flex-wrap items-center gap-2">
                        <span>{rule.name || `规则 #${rule.id}`}</span>
                        {rule.target_type === 'cd2' && <Badge variant="secondary">CD2 API</Badge>}
                        {rule.target_type !== 'cd2' && rule.generate_strm && <Badge variant="secondary">自动生成 STRM</Badge>}
                        {rule.target_type !== 'cd2' && rule.delay_upload_enabled && (
                          <Badge variant="outline">
                            延迟秒传 · {rule.delay_interval_minutes ?? 15}m×{rule.delay_max_checks ?? 4}
                            {rule.delay_fallback_policy === 'fail'
                              ? ' · 失败'
                              : rule.delay_fallback_policy === 'skip'
                                ? ' · 跳过'
                                : ' · 常规上传'}
                          </Badge>
                        )}
                        {rule.delete_local && <Badge variant="outline">上传后删本地</Badge>}
                      </div>
                    }
                    help={
                      <span className="font-mono text-xs">
                        {rule.local_dir} → {rule.target_type === 'cd2' ? 'CD2' : '115'}:{rule.remote_path}
                        {rule.target_type !== 'cd2' && rule.strm_dir ? ` · STRM:${rule.strm_dir}` : ''}
                      </span>
                    }
                  >
                    <div className="flex items-center gap-2">
                      <Switch
                        checked={rule.enabled}
                        aria-label={`启用 ${rule.name}`}
                        onCheckedChange={(checked) => void toggleUploadRule(rule, checked)}
                      />
                      <Button variant="outline" size="icon-sm" aria-label="编辑" onClick={() => editUploadRule(rule)}>
                        <Pencil />
                      </Button>
                      <Button variant="outline" size="icon-sm" aria-label="删除" onClick={() => setDeleteConfirm({ kind: 'upload', id: rule.id, label: rule.name || `规则 #${rule.id}` })}>
                        <Trash2 />
                      </Button>
                    </div>
                  </SettingRow>
                ))}
              </div>
            )}
          </Section>

          <Dialog
            open={upDrawerOpen}
            onOpenChange={(open) => {
              if (!open && upSaving) return;
              setUpDrawerOpen(open);
              if (!open) resetUploadForm();
            }}
          >
            <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
              <DialogHeader>
                <DialogTitle>{upEditId ? `编辑监控规则 #${upEditId}` : '新建监控上传规则'}</DialogTitle>
                <DialogDescription>
                  115 目标走 SHA1 秒传与 OSS 分片；CD2 API 目标走 gRPC 流式上传。
                </DialogDescription>
              </DialogHeader>
              <form onSubmit={submitUploadRule} className="flex flex-col gap-4">
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="up-name">规则名称（可选）</Label>
                  <Input id="up-name" placeholder="例如：电影下载监控" value={upName} onChange={(e) => setUpName(e.target.value)} />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="up-target">上传目的类型</Label>
                  <Select value={upTargetType} onValueChange={(v) => setUpTargetType(v as '115' | 'cd2')}>
                    <SelectTrigger id="up-target">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="115">115 网盘</SelectItem>
                      <SelectItem value="cd2">CloudDrive2 API</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="up-local">本地监控目录</Label>
                  <div className="flex gap-2">
                    <Input
                      id="up-local"
                      placeholder="/link"
                      value={upLocal}
                      onChange={(e) => setUpLocal(e.target.value)}
                      className="font-mono text-xs"
                    />
                    <Button type="button" variant="outline" onClick={() => setPicker({ kind: 'local', field: 'upload_local' })}>
                      <FolderOpen /> 选择
                    </Button>
                  </div>
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="up-remote">{upTargetType === 'cd2' ? 'CloudDrive2 目标目录' : '115 目标云盘目录'}</Label>
                  <div className="flex gap-2">
                    <Input
                      id="up-remote"
                      placeholder={upTargetType === 'cd2' ? '/115open/CloudMedia' : '/CloudMedia'}
                      value={upRemote}
                      onChange={(e) => setUpRemote(e.target.value)}
                      className="font-mono text-xs"
                    />
                    <Button
                      type="button"
                      variant="outline"
                      onClick={() =>
                        setPicker(upTargetType === 'cd2' ? { kind: 'cd2', field: 'upload_remote' } : { kind: 'cloud', field: 'upload_remote' })
                      }
                    >
                      <FolderOpen /> {upTargetType === 'cd2' ? 'CD2' : '云盘'}
                    </Button>
                  </div>
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="up-strm-dir">
                    {upTargetType === 'cd2' ? 'STRM 输出目录（由 115 生活事件自动生成）' : 'STRM 输出本地目录（留空则用全局默认）'}
                  </Label>
                  <div className="flex gap-2">
                    <Input
                      id="up-strm-dir"
                      disabled={upTargetType === 'cd2'}
                      placeholder={upTargetType === 'cd2' ? '由对应生活事件监控 / STRM 规则的本地目录决定' : '留空则写入全局 STRM 目录'}
                      value={upSTRMDir}
                      onChange={(e) => setUpSTRMDir(e.target.value)}
                      className="font-mono text-xs"
                    />
                    <Button
                      type="button"
                      variant="outline"
                      disabled={upTargetType === 'cd2'}
                      onClick={() => setPicker({ kind: 'local', field: 'upload_strm' })}
                    >
                      <FolderOpen /> 选择
                    </Button>
                  </div>
                  {upTargetType === 'cd2' && (
                    <p className="text-xs text-muted-foreground">
                      CD2 上传完成后不直接生成 STRM；请确保对应 115 真实目录已加入「生活事件监控」或「STRM 生成规则」，并已开启 Cookie 定时生活事件同步。
                    </p>
                  )}
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="up-exts">包含后缀（逗号分隔，留空默认视频；开启生成 STRM 时自动包含字幕）</Label>
                  <Input id="up-exts" placeholder=".mkv,.mp4,.iso" value={upExts} onChange={(e) => setUpExts(e.target.value)} />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="up-ignore">忽略通配符（逗号分隔）</Label>
                  <Input id="up-ignore" placeholder="*sample*,*.nfo" value={upIgnore} onChange={(e) => setUpIgnore(e.target.value)} />
                </div>
                <div className="flex flex-col gap-2 rounded-lg border p-3">
                  <SettingRow label="自动生成 STRM">
                    <Switch checked={upTargetType === 'cd2' ? false : upGenSTRM} disabled={upTargetType === 'cd2'} onCheckedChange={setUpGenSTRM} />
                  </SettingRow>
                  <SettingRow label="上传后删本地文件">
                    <Switch checked={upDeleteLocal} onCheckedChange={setUpDeleteLocal} />
                  </SettingRow>
                  <SettingRow label="启用规则">
                    <Switch checked={upEnabled} onCheckedChange={setUpEnabled} />
                  </SettingRow>
                </div>
                {upTargetType !== 'cd2' && (
                  <div className="flex flex-col gap-3 rounded-lg border p-3">
                    <SettingRow
                      label="延迟上传（秒传间隔检测）"
                      help="首次立即检测秒传；未命中时先生成本地路径 STRM（若开启），间隔复检直至命中或执行兜底。≤10 MB 及字幕文件直接上传。"
                    >
                      <Switch checked={upDelayEnabled} onCheckedChange={setUpDelayEnabled} />
                    </SettingRow>
                    {upDelayEnabled && (
                      <div className="grid gap-3 border-t pt-3 sm:grid-cols-3">
                        <div className="flex flex-col gap-1.5">
                          <Label htmlFor="up-delay-interval">检测间隔（分钟）</Label>
                          <Input
                            id="up-delay-interval"
                            type="number"
                            min={1}
                            value={upDelayInterval}
                            onChange={(e) => setUpDelayInterval(e.target.value)}
                          />
                        </div>
                        <div className="flex flex-col gap-1.5">
                          <Label htmlFor="up-delay-max">总检测次数（含首次）</Label>
                          <Input
                            id="up-delay-max"
                            type="number"
                            min={1}
                            value={upDelayMaxChecks}
                            onChange={(e) => setUpDelayMaxChecks(e.target.value)}
                          />
                        </div>
                        <div className="flex flex-col gap-1.5">
                          <Label htmlFor="up-delay-fallback">兜底策略</Label>
                          <Select
                            value={upDelayFallback}
                            onValueChange={(v) => setUpDelayFallback(v as 'upload' | 'fail' | 'skip')}
                          >
                            <SelectTrigger id="up-delay-fallback">
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value="upload">常规上传</SelectItem>
                              <SelectItem value="fail">标记失败</SelectItem>
                              <SelectItem value="skip">跳过保留本地</SelectItem>
                            </SelectContent>
                          </Select>
                        </div>
                      </div>
                    )}
                  </div>
                )}
                <div className="flex items-center gap-2 pt-2">
                  <Button type="submit" disabled={upSaving} className="flex-1">
                    {upSaving ? <Spinner /> : <Plus />}
                    {upEditId ? '保存修改' : '添加规则'}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    onClick={() => {
                      setUpDrawerOpen(false);
                      resetUploadForm();
                    }}
                  >
                    取消
                  </Button>
                </div>
              </form>
            </DialogContent>
          </Dialog>
        </>
      )}

      {tab === 'strm' && (
        <>
          {activity.data?.sync?.status?.run_id &&
            (activity.data.sync.running || runningRuleId !== null || activity.data.sync.status.mode?.startsWith('strm:')) && (
              <StrmProgressCard running={activity.data.sync.running} status={activity.data.sync.status} />
            )}
          <Section
            id="strm-rules-list"
            title="已配置的 STRM 生成规则"
            tip="将 115 目录映射到本地 STRM。"
            action={
              <Button size="sm" onClick={openNewSTRMRule}>
                <Plus /> 新建规则
              </Button>
            }
          >
            {strmRulesQuery.isLoading ? (
              <LinesSkeleton rows={3} />
            ) : strmRules.length === 0 ? (
              <EmptyState description="暂无 STRM 规则。" />
            ) : (
              <div className="flex flex-col gap-3">
                {strmRules.map((rule) => (
                  <SettingRow
                    key={rule.id}
                    label={
                      <div className="flex flex-wrap items-center gap-2">
                        <span>{rule.name || `STRM 规则 #${rule.id}`}</span>
                        <Badge variant="outline">{rule.overwrite_policy === 'skip' ? '跳过已存在' : '覆盖已有'}</Badge>
                      </div>
                    }
                    help={
                      <span className="font-mono text-xs">
                        115:{rule.remote_path}
                        {rule.remote_folder_id ? ` (cid:${rule.remote_folder_id})` : ''} → {rule.local_dir}
                      </span>
                    }
                  >
                    <div className="flex items-center gap-2">
                      <Switch
                        checked={rule.enabled}
                        aria-label={`启用 ${rule.name}`}
                        onCheckedChange={(checked) => void toggleSTRMRule(rule, checked)}
                      />
                      <Button
                        size="sm"
                        disabled={runningRuleId !== null}
                        onClick={() => void runSTRMRule(rule)}
                      >
                        {runningRuleId === rule.id ? <Spinner /> : <Play />}
                        立即生成
                      </Button>
                      <Button variant="outline" size="icon-sm" aria-label="编辑" onClick={() => editSTRMRule(rule)}>
                        <Pencil />
                      </Button>
                      <Button variant="outline" size="icon-sm" aria-label="删除" onClick={() => setDeleteConfirm({ kind: 'strm', id: rule.id, label: rule.name || `STRM 规则 #${rule.id}` })}>
                        <Trash2 />
                      </Button>
                    </div>
                  </SettingRow>
                ))}
              </div>
            )}
          </Section>

          <Dialog
            open={strmDrawerOpen}
            onOpenChange={(open) => {
              if (!open && strmSaving) return;
              setStrmDrawerOpen(open);
              if (!open) resetSTRMForm();
            }}
          >
            <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
              <DialogHeader>
                <DialogTitle>{strmEditId ? `编辑 STRM 规则 #${strmEditId}` : '新建 STRM 生成规则'}</DialogTitle>
                <DialogDescription>选择云盘源目录时会自动记录目录 ID，生成时保留其下级文件夹结构。</DialogDescription>
              </DialogHeader>
              <form onSubmit={submitSTRMRule} className="flex flex-col gap-4">
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="strm-name">规则名称（可选）</Label>
                  <Input id="strm-name" placeholder="例如：电影库 STRM" value={strmName} onChange={(e) => setStrmName(e.target.value)} />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="strm-policy">已存在文件策略</Label>
                  <Select value={strmPolicy} onValueChange={(v) => setStrmPolicy(v as 'overwrite' | 'skip')}>
                    <SelectTrigger id="strm-policy">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="overwrite">覆盖已有 .strm</SelectItem>
                      <SelectItem value="skip">跳过已有 .strm</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="strm-remote">115 云盘源目录</Label>
                  <div className="flex gap-2">
                    <Input
                      id="strm-remote"
                      placeholder="/CloudMedia/Movies"
                      value={strmRemote}
                      onChange={(e) => {
                        setStrmRemote(e.target.value);
                        setStrmFolderId('');
                      }}
                      className="font-mono text-xs"
                    />
                    <Button type="button" variant="outline" onClick={() => setPicker({ kind: 'cloud', field: 'strm_remote' })}>
                      <FolderOpen /> 云盘
                    </Button>
                  </div>
                  {strmFolderId && (
                    <span className="font-mono text-[11px] text-muted-foreground">已选目录 ID: {strmFolderId}</span>
                  )}
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="strm-local">目标本地 STRM 目录</Label>
                  <div className="flex gap-2">
                    <Input
                      id="strm-local"
                      placeholder="/strm/Movies"
                      value={strmLocal}
                      onChange={(e) => setStrmLocal(e.target.value)}
                      className="font-mono text-xs"
                    />
                    <Button type="button" variant="outline" onClick={() => setPicker({ kind: 'local', field: 'strm_local' })}>
                      <FolderOpen /> 选择
                    </Button>
                  </div>
                </div>
                <SettingRow label="启用规则">
                  <Switch checked={strmEnabled} onCheckedChange={setStrmEnabled} />
                </SettingRow>
                <div className="flex items-center gap-2 pt-2">
                  <Button type="submit" disabled={strmSaving} className="flex-1">
                    {strmSaving ? <Spinner /> : <Plus />}
                    {strmEditId ? '保存修改' : '添加规则'}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    onClick={() => {
                      setStrmDrawerOpen(false);
                      resetSTRMForm();
                    }}
                  >
                    取消
                  </Button>
                </div>
              </form>
            </DialogContent>
          </Dialog>
        </>
      )}

      {tab === 'life' && (
        <>
          <Section
            id="life-rules-list"
            title="生活事件监控目录"
            tip="未配置时默认沿用已启用的 STRM 规则。"
            action={
              <Button size="sm" onClick={openNewLifeRule}>
                <Plus /> 添加监控目录
              </Button>
            }
          >
            {lifeRulesQuery.isLoading ? (
              <LinesSkeleton rows={3} />
            ) : lifeRules.length === 0 ? (
              <EmptyState description="未配置独立监控目录，默认沿用 STRM 规则。" />
            ) : (
              <div className="flex flex-col gap-3">
                {lifeRules.map((rule) => (
                  <SettingRow
                    key={rule.id}
                    label={
                      <div className="flex flex-wrap items-center gap-2">
                        <span>{rule.name || `监控目录 #${rule.id}`}</span>
                        <Badge variant={rule.enabled ? 'secondary' : 'outline'}>
                          {rule.enabled ? '监控中' : '已暂停'}
                        </Badge>
                      </div>
                    }
                    help={
                      <span className="font-mono text-xs">
                        115:{rule.remote_path}
                        {rule.remote_folder_id ? ` (cid:${rule.remote_folder_id})` : ''} → {rule.local_dir}
                      </span>
                    }
                  >
                    <div className="flex items-center gap-2">
                      <Switch
                        checked={rule.enabled}
                        onCheckedChange={(checked) => void toggleLifeRule(rule, checked)}
                      />
                      <Button variant="outline" size="icon-sm" aria-label="编辑" onClick={() => editLifeRule(rule)}>
                        <Pencil />
                      </Button>
                      <Button variant="outline" size="icon-sm" aria-label="删除" onClick={() => setDeleteConfirm({ kind: 'life', id: rule.id, label: rule.name || `监控目录 #${rule.id}` })}>
                        <Trash2 />
                      </Button>
                    </div>
                  </SettingRow>
                ))}
              </div>
            )}
          </Section>

          <Dialog
            open={lifeDrawerOpen}
            onOpenChange={(open) => {
              if (!open && lifeSaving) return;
              setLifeDrawerOpen(open);
              if (!open) resetLifeForm();
            }}
          >
            <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
              <DialogHeader>
                <DialogTitle>{lifeEditId ? `编辑监控目录 #${lifeEditId}` : '添加生活事件监控目录'}</DialogTitle>
                <DialogDescription>配置后仅处理该 115 目录及其子目录内的生活事件（新增、移动、重命名、删除），无需先执行全量同步。</DialogDescription>
              </DialogHeader>
              <form onSubmit={submitLifeRule} className="flex flex-col gap-4">
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="life-name">规则名称（可选）</Label>
                  <Input id="life-name" placeholder="例如：电影库事件监控" value={lifeName} onChange={(e) => setLifeName(e.target.value)} />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="life-remote">115 云盘监控目录</Label>
                  <div className="flex gap-2">
                    <Input
                      id="life-remote"
                      placeholder="/CloudMedia/Movies"
                      value={lifeRemote}
                      onChange={(e) => {
                        setLifeRemote(e.target.value);
                        setLifeFolderId('');
                      }}
                      className="font-mono text-xs"
                    />
                    <Button type="button" variant="outline" onClick={() => setPicker({ kind: 'cloud', field: 'life_remote' })}>
                      <FolderOpen /> 云盘
                    </Button>
                  </div>
                  {lifeFolderId && (
                    <span className="font-mono text-[11px] text-muted-foreground">已选目录 ID: {lifeFolderId}</span>
                  )}
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="life-local">对应本地 STRM 目录</Label>
                  <div className="flex gap-2">
                    <Input
                      id="life-local"
                      placeholder="/strm/Movies"
                      value={lifeLocal}
                      onChange={(e) => setLifeLocal(e.target.value)}
                      className="font-mono text-xs"
                    />
                    <Button type="button" variant="outline" onClick={() => setPicker({ kind: 'local', field: 'life_local' })}>
                      <FolderOpen /> 选择
                    </Button>
                  </div>
                </div>
                <SettingRow label="启用监控">
                  <Switch checked={lifeEnabled} onCheckedChange={setLifeEnabled} />
                </SettingRow>
                <div className="flex items-center gap-2 pt-2">
                  <Button type="submit" disabled={lifeSaving} className="flex-1">
                    {lifeSaving ? <Spinner /> : <Plus />}
                    {lifeEditId ? '保存修改' : '添加监控目录'}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    onClick={() => {
                      setLifeDrawerOpen(false);
                      resetLifeForm();
                    }}
                  >
                    取消
                  </Button>
                </div>
              </form>
            </DialogContent>
          </Dialog>
        </>
      )}

      <CloudFolderPicker
        open={picker?.kind === 'cloud'}
        onOpenChange={(open) => !open && setPicker(null)}
        title={
          picker?.kind === 'cloud' && picker.field === 'upload_remote'
            ? '选择 115 目标上传目录'
            : picker?.kind === 'cloud' && picker.field === 'life_remote'
              ? '选择 115 生活事件监控目录'
              : '选择 115 源媒体目录'
        }
        onSelect={(sel) => {
          if (picker?.kind !== 'cloud') return;
          if (picker.field === 'upload_remote') {
            setUpRemote(sel.path);
          } else if (picker.field === 'life_remote') {
            setLifeRemote(sel.path);
            setLifeFolderId(sel.id);
          } else {
            setStrmRemote(sel.path);
            setStrmFolderId(sel.id);
          }
        }}
      />

      <CD2FolderPicker
        open={picker?.kind === 'cd2'}
        onOpenChange={(open) => !open && setPicker(null)}
        title="选择 CloudDrive2 目标上传目录"
        onSelect={(path) => {
          setUpRemote(path);
        }}
      />

      <LocalFolderPicker
        open={picker?.kind === 'local'}
        onOpenChange={(open) => !open && setPicker(null)}
        title={picker?.kind === 'local' && picker.field === 'upload_local' ? '选择本地监控目录' : '选择目标本地 STRM 目录'}
        onSelect={(path) => {
          if (picker?.kind !== 'local') return;
          if (picker.field === 'upload_local') setUpLocal(path);
          else if (picker.field === 'upload_strm') setUpSTRMDir(path);
          else if (picker.field === 'life_local') setLifeLocal(path);
          else setStrmLocal(path);
        }}
      />

      <AlertDialog open={Boolean(deleteConfirm)} onOpenChange={(open) => !open && setDeleteConfirm(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>确认删除「{deleteConfirm?.label}」？</AlertDialogTitle>
            <AlertDialogDescription>删除后将立即停止匹配该规则，不会删除云盘或本地已有文件。</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
              onClick={() => {
                if (!deleteConfirm) return;
                const target = deleteConfirm;
                setDeleteConfirm(null);
                if (target.kind === 'upload') void removeUploadRule(target.id);
                else if (target.kind === 'strm') void removeSTRMRule(target.id);
                else void removeLifeRule(target.id);
              }}
            >
              删除
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}
