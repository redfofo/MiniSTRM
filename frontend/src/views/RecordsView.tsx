import { useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ChevronDown, Clock, RefreshCw, RotateCcw, Search, Trash2, Upload, Zap } from 'lucide-react';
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
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { Input } from '@/components/ui/input';
import { Spinner } from '@/components/ui/spinner';
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group';
import {
  api,
  formatBytes,
  formatCompactTime,
  formatDuration,
  formatLatency,
  formatTime,
  splitPath,
  syncModeParts,
  syncStatusLabel,
  uploadStateLabel,
  type PlaybackRecord,
} from '../api';
import { queryClient } from '../query';
import { UploadProgressCard, useActivity } from '../components/ActivityCards';
import { EmptyState, LinesSkeleton, Section } from '../components/common';
import { RecordRow, SyncSummaryMetrics } from '../components/RecordRow';

type TabKey = 'runs' | 'uploads' | 'playback' | 'media';
type UploadFilter = 'all' | 'waiting' | 'rapid' | 'upload' | 'failed' | 'uploading' | 'completed' | 'skipped';
type ConfirmAction =
  | { kind: 'clear-uploads'; scope: 'failed' | 'completed' | 'skipped' | 'all'; title: string; description: string }
  | { kind: 'clear-runs'; title: string; description: string }
  | { kind: 'clear-playback'; title: string; description: string };

function playbackModeLabel(mode: string, deliveryMode?: string) {
  if (deliveryMode === 'cdn_redirect') return 'CDN 直连';
  if (deliveryMode === 'ministrm_proxy') return 'MiniSTRM 中转';
  if (deliveryMode === 'emby_fetch') return '主端口拉取';
  if (mode === '115直连') return '115 直链解析';
  if (mode === '复制播放') return '副本直链解析';
  return mode;
}

function PlaybackRecordRow({
  rec,
  deleting,
  disabled,
  onDelete,
}: {
  rec: PlaybackRecord;
  deleting: boolean;
  disabled: boolean;
  onDelete: (id: number) => void;
}) {
  const [avatarFailed, setAvatarFailed] = useState(false);
  const file = splitPath(rec.file_path);
  const modeLabel = playbackModeLabel(rec.mode, rec.delivery_mode);
  const badgeVariant = rec.delivery_mode === 'emby_fetch' ? 'outline' : 'secondary';
  const showUser = Boolean(rec.user_name);
  const avatarURL = rec.emby_user_id ? api.embyUserAvatarURL(rec.emby_user_id) : '';
  const showAvatar = Boolean(avatarURL && !avatarFailed);
  const clientLabel = rec.client || '未知客户端';
  const showDevice = Boolean(rec.device_name && rec.device_name.toLowerCase() !== clientLabel.toLowerCase());
  const clientDisplay = showDevice ? `${clientLabel} · ${rec.device_name}` : clientLabel;

  return (
    <RecordRow
      title={
        <span className="min-w-0 truncate" title={rec.file_path || rec.pick_code}>
          {file.name || rec.pick_code}
        </span>
      }
      meta={
        <>
          <Badge variant={badgeVariant} className="font-normal">
            {modeLabel}
          </Badge>
          {showUser && (
            <span className="inline-flex items-center gap-1 text-foreground/90" title={rec.emby_user_id ? `Emby 用户 ID: ${rec.emby_user_id}` : undefined}>
              {showAvatar && (
                <img
                  src={avatarURL}
                  alt=""
                  aria-hidden="true"
                  decoding="async"
                  className="size-4 shrink-0 rounded-full object-cover ring-1 ring-border/60"
                  onError={() => setAvatarFailed(true)}
                />
              )}
              <span>{rec.user_name}</span>
            </span>
          )}
          <span title={rec.user_agent || undefined}>{clientDisplay}</span>
          {rec.client_ip && <span className="font-mono text-[11px] tabular-nums">{rec.client_ip}</span>}
          <span className="font-mono text-[11px] tabular-nums">{formatLatency(rec.resolve_ms)}</span>
          {rec.reuse_count > 0 && <span className="tabular-nums">复用 {rec.reuse_count} 次</span>}
        </>
      }
      detail={
        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[11px]">
          {file.dir && file.dir !== '/' && (
            <span className="min-w-0 truncate" title={rec.file_path}>
              {file.dir}
            </span>
          )}
          {(rec.file_size ?? 0) > 0 && <span className="shrink-0 tabular-nums">{formatBytes(rec.file_size ?? 0)}</span>}
          {rec.account_name && <span className="shrink-0 font-sans">{rec.account_name}</span>}
          <span className="shrink-0 text-muted-foreground/70" title={`pickcode: ${rec.pick_code}`}>
            #{rec.pick_code}
          </span>
        </div>
      }
      aside={<span title={formatTime(rec.last_played_at)}>{formatCompactTime(rec.last_played_at)}</span>}
      actions={
        <Button
          variant="ghost"
          size="icon-sm"
          title="删除记录"
          disabled={disabled}
          onClick={() => onDelete(rec.id)}
        >
          {deleting ? <Spinner /> : <Trash2 className="size-3.5 text-muted-foreground" />}
        </Button>
      }
    />
  );
}

export default function RecordsView({ defaultTab = 'uploads' }: { defaultTab?: TabKey }) {
  const UPLOAD_PAGE_SIZE = 50;
  const [tab, setTab] = useState<TabKey>(defaultTab);
  const [uploadFilter, setUploadFilter] = useState<UploadFilter>('all');
  const [uploadPage, setUploadPage] = useState(0);
  const [search, setSearch] = useState('');
  const [debouncedSearch, setDebouncedSearch] = useState('');
  const [retryingId, setRetryingId] = useState<number | null>(null);
  const [retryingAll, setRetryingAll] = useState(false);
  const [deletingKey, setDeletingKey] = useState<string | null>(null);
  const [clearing, setClearing] = useState(false);
  const [confirmAction, setConfirmAction] = useState<ConfirmAction | null>(null);

  useEffect(() => {
    setTab(defaultTab);
  }, [defaultTab]);

  useEffect(() => {
    const t = window.setTimeout(() => {
      setDebouncedSearch(search.trim());
      setUploadPage(0);
    }, 250);
    return () => window.clearTimeout(t);
  }, [search]);

  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });
  const uploadStateParam = uploadFilter === 'all' ? undefined : uploadFilter;
  const uploads = useQuery({
    queryKey: ['upload-jobs', uploadStateParam ?? 'all', debouncedSearch, uploadPage],
    queryFn: () =>
      api.uploadJobs(UPLOAD_PAGE_SIZE, {
        state: uploadStateParam,
        q: debouncedSearch || undefined,
        offset: uploadPage * UPLOAD_PAGE_SIZE,
      }),
    enabled: tab === 'uploads',
  });
  const activity = useActivity(tab === 'uploads');
  const playback = useQuery({
    queryKey: ['playback-records'],
    queryFn: () => api.playbackRecords(100),
    enabled: tab === 'playback',
  });

  const failedUploads = useMemo(
    () => (uploads.data?.items ?? []).filter((j) => j.state === 'failed'),
    [uploads.data?.items],
  );
  const completedUploads = useMemo(
    () => (uploads.data?.items ?? []).filter((j) => j.state === 'completed'),
    [uploads.data?.items],
  );
  const waitingUploads = useMemo(
    () => (uploads.data?.items ?? []).filter((j) => j.state === 'pending'),
    [uploads.data?.items],
  );
  const skippedUploads = useMemo(
    () => (uploads.data?.items ?? []).filter((j) => j.state === 'skipped'),
    [uploads.data?.items],
  );
  const clearableRunsCount = useMemo(
    () => (bootstrap.data?.runs ?? []).filter((r) => r.status !== 'running').length,
    [bootstrap.data?.runs],
  );

  const uploadTotal = uploads.data?.total ?? (uploads.data?.items?.length ?? 0);
  const totalUploadPages = Math.max(1, Math.ceil(uploadTotal / UPLOAD_PAGE_SIZE));
  const filteredUploads = uploads.data?.items ?? [];

  const uploadStats = uploads.data?.stats;

  const filteredPlayback = useMemo(() => {
    const q = search.trim().toLowerCase();
    return (playback.data?.items ?? []).filter((rec) => {
      if (!q) return true;
      return `${rec.file_path || ''} ${rec.pick_code} ${rec.client || ''} ${rec.device_name || ''} ${rec.user_name || ''} ${rec.emby_user_id || ''} ${rec.client_ip || ''} ${rec.account_name || ''} ${rec.mode} ${rec.delivery_mode || ''} ${playbackModeLabel(rec.mode, rec.delivery_mode)}`
        .toLowerCase()
        .includes(q);
    });
  }, [playback.data?.items, search]);

  const filteredMedia = useMemo(() => {
    const q = search.trim().toLowerCase();
    return (bootstrap.data?.media ?? []).filter((m) => {
      if (!q) return true;
      return `${m.source_name} ${m.remote_path} ${m.strm_path}`.toLowerCase().includes(q);
    });
  }, [bootstrap.data?.media, search]);

  async function retryJob(id: number, force = false) {
    setRetryingId(id);
    try {
      await api.retryUploadJob(id, force);
      toast.success(force ? `已跳过延迟检测，上传任务 #${id} 已开始立即上传` : `上传任务 #${id} 重试成功`);
      void queryClient.invalidateQueries({ queryKey: ['upload-jobs'] });
      void queryClient.invalidateQueries({ queryKey: ['activity'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : force ? '触发立即上传失败' : '重试失败');
    } finally {
      setRetryingId(null);
    }
  }

  async function retryAllFailed() {
    const totalFailed = uploadStats?.total_failed ?? failedUploads.length;
    if (totalFailed === 0 || retryingAll) return;
    setRetryingAll(true);
    try {
      const res = await api.retryAllFailedUploads();
      if (res.accepted === 0 && res.failed > 0) {
        toast.error(`批量重试提交失败：共 ${res.failed} 条无法入队`);
      } else if (res.skipped > 0 || res.failed > 0) {
        toast.warning(`已入队 ${res.accepted} 条失败任务（跳过 ${res.skipped}，未入队 ${res.failed}）`);
      } else {
        toast.success(`已后台入队全部 ${res.accepted} 条失败任务`);
      }
      void queryClient.invalidateQueries({ queryKey: ['upload-jobs'] });
      void queryClient.invalidateQueries({ queryKey: ['activity'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '批量重试失败');
    } finally {
      setRetryingAll(false);
    }
  }

  async function deleteUploadJob(id: number) {
    const key = `upload:${id}`;
    setDeletingKey(key);
    try {
      await api.deleteUploadJob(id);
      toast.success(`已清理上传任务 #${id}`);
      void queryClient.invalidateQueries({ queryKey: ['upload-jobs'] });
      void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清理失败');
    } finally {
      setDeletingKey(null);
    }
  }

  async function deleteSyncRun(id: string) {
    const key = `run:${id}`;
    setDeletingKey(key);
    try {
      await api.deleteSyncRun(id);
      toast.success('已删除该条同步记录');
      void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '删除失败');
    } finally {
      setDeletingKey(null);
    }
  }

  async function deletePlaybackRecord(id: number) {
    const key = `playback:${id}`;
    setDeletingKey(key);
    try {
      await api.deletePlaybackRecord(id);
      toast.success('已删除该条播放记录');
      void queryClient.invalidateQueries({ queryKey: ['playback-records'] });
      void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '删除失败');
    } finally {
      setDeletingKey(null);
    }
  }

  async function executeConfirmAction() {
    if (!confirmAction || clearing) return;
    setClearing(true);
    try {
      if (confirmAction.kind === 'clear-uploads') {
        const res = await api.clearUploadJobs(confirmAction.scope);
        toast.success(`已清理 ${res.deleted} 条上传记录`);
        void queryClient.invalidateQueries({ queryKey: ['upload-jobs'] });
        void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
      } else if (confirmAction.kind === 'clear-runs') {
        const res = await api.clearSyncRuns();
        toast.success(`已清空 ${res.deleted} 条同步记录`);
        void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
      } else if (confirmAction.kind === 'clear-playback') {
        const res = await api.clearPlaybackRecords();
        toast.success(`已清空 ${res.deleted} 条播放记录`);
        void queryClient.invalidateQueries({ queryKey: ['playback-records'] });
        void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
      }
      setConfirmAction(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清理失败');
    } finally {
      setClearing(false);
    }
  }

  function refreshCurrent() {
    if (tab === 'uploads') void uploads.refetch();
    else if (tab === 'playback') void playback.refetch();
    else void bootstrap.refetch();
  }

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <ToggleGroup
          type="single"
          variant="outline"
          className="grid w-full grid-cols-4 gap-1 max-sm:*:px-1 max-sm:*:text-xs sm:flex sm:w-fit sm:gap-2"
          value={tab}
          onValueChange={(v) => {
            if (!v) return;
            const next = v as TabKey;
            setTab(next);
            if (next === 'runs') setSearch('');
          }}
        >
          <ToggleGroupItem value="uploads">上传任务</ToggleGroupItem>
          <ToggleGroupItem value="playback">播放记录</ToggleGroupItem>
          <ToggleGroupItem value="media">媒体文件</ToggleGroupItem>
          <ToggleGroupItem value="runs">同步记录</ToggleGroupItem>
        </ToggleGroup>
        <div className="flex w-full items-center gap-2 sm:w-auto">
          {tab !== 'runs' && (
            <div className="relative min-w-0 flex-1 sm:w-64 sm:flex-none">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                placeholder="筛选关键字…"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                className="h-8 pl-8 text-xs"
              />
            </div>
          )}
          <Button variant="outline" size="sm" onClick={refreshCurrent}>
            <RefreshCw /> 刷新
          </Button>
        </div>
      </div>

      {tab === 'runs' && (
        <Section
          id="records-runs"
          title="同步历史"
          action={
            clearableRunsCount > 0 ? (
              <Button
                variant="outline"
                size="sm"
                disabled={clearing}
                onClick={() =>
                  setConfirmAction({
                    kind: 'clear-runs',
                    title: '清空同步记录？',
                    description: '将删除所有已结束的历史同步记录（运行中的同步不会被删除），此操作无法恢复。',
                  })
                }
              >
                <Trash2 /> 清空记录
              </Button>
            ) : undefined
          }
        >
          {bootstrap.isLoading ? (
            <LinesSkeleton />
          ) : !bootstrap.data?.runs.length ? (
            <EmptyState description="暂无同步记录。" />
          ) : (
            <div className="flex flex-col gap-2">
              {bootstrap.data.runs.map((run, idx) => {
                const runId = run.id || run.run_id || '';
                const canDelete = Boolean(runId) && run.status !== 'running';
                const mode = syncModeParts(run.mode);
                return (
                  <RecordRow
                    key={runId || idx}
                    title={
                      <>
                        <Badge variant={run.status === 'failed' ? 'destructive' : run.status === 'completed' ? 'secondary' : 'outline'}>
                          {syncStatusLabel(run.status)}
                        </Badge>
                        <Badge variant="outline" className="font-normal">
                          {mode.kind}
                        </Badge>
                        {mode.target && (
                          <span className="min-w-0 truncate font-normal text-foreground/90" title={mode.target}>
                            {mode.target}
                          </span>
                        )}
                      </>
                    }
                    meta={<SyncSummaryMetrics run={run} />}
                    error={run.message || undefined}
                    errorTone={run.status === 'failed' ? 'error' : 'warning'}
                    aside={
                      <>
                        {(run.elapsed_seconds ?? 0) > 0 && (
                          <span className="font-mono text-[11px]">{formatDuration(run.elapsed_seconds)}</span>
                        )}
                        <span title={formatTime(run.started_at)}>{formatCompactTime(run.started_at)}</span>
                      </>
                    }
                    actions={
                      canDelete ? (
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          title="删除记录"
                          disabled={deletingKey === `run:${runId}` || clearing}
                          onClick={() => void deleteSyncRun(runId)}
                        >
                          {deletingKey === `run:${runId}` ? <Spinner /> : <Trash2 className="size-3.5 text-muted-foreground" />}
                        </Button>
                      ) : undefined
                    }
                  />
                );
              })}
            </div>
          )}
        </Section>
      )}

      {tab === 'uploads' && (
        <>
          {(activity.data?.uploads ?? []).length > 0 && (
            <div className={(activity.data?.uploads ?? []).length >= 2 ? 'grid grid-cols-1 gap-3 lg:grid-cols-2' : 'grid grid-cols-1 gap-3'}>
              {(activity.data?.uploads ?? []).map((u) => (
                <UploadProgressCard key={u.key} upload={u} />
              ))}
            </div>
          )}
          <Section id="records-uploads" title="上传任务">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <ToggleGroup
                type="single"
                variant="outline"
                size="sm"
                className="max-w-full flex-wrap"
                value={uploadFilter}
                onValueChange={(v) => {
                  if (v) {
                    setUploadFilter(v as UploadFilter);
                    setUploadPage(0);
                  }
                }}
              >
                <ToggleGroupItem value="all">全部</ToggleGroupItem>
                <ToggleGroupItem value="waiting">等待秒传 ({waitingUploads.length})</ToggleGroupItem>
                <ToggleGroupItem value="rapid">秒传</ToggleGroupItem>
                <ToggleGroupItem value="upload">上传</ToggleGroupItem>
                <ToggleGroupItem value="failed">失败 ({uploadStats?.total_failed ?? failedUploads.length})</ToggleGroupItem>
                <ToggleGroupItem value="uploading">进行中</ToggleGroupItem>
                <ToggleGroupItem value="completed">已完成</ToggleGroupItem>
                {skippedUploads.length > 0 && <ToggleGroupItem value="skipped">已跳过 ({skippedUploads.length})</ToggleGroupItem>}
              </ToggleGroup>
              {(uploadStats?.total_failed ?? failedUploads.length) > 0 && (
                <Button variant="outline" size="sm" disabled={retryingAll || clearing} onClick={() => void retryAllFailed()}>
                  {retryingAll ? <Spinner /> : <RotateCcw />}
                  重试全部失败 ({uploadStats?.total_failed ?? failedUploads.length})
                </Button>
              )}
              {(failedUploads.length > 0 || completedUploads.length > 0 || skippedUploads.length > 0) && (
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <Button variant="outline" size="sm" disabled={retryingAll || clearing}>
                      <Trash2 />
                      清理记录
                      <ChevronDown className="size-3.5 opacity-70" />
                    </Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end">
                    <DropdownMenuItem
                      disabled={failedUploads.length === 0}
                      onClick={() =>
                        setConfirmAction({
                          kind: 'clear-uploads',
                          scope: 'failed',
                          title: '清理所有失败任务？',
                          description: `将从上传任务列表中移除全部失败记录（当前页可见 ${failedUploads.length} 条），不会影响云盘或本地已上传的文件。`,
                        })
                      }
                    >
                      清理失败任务 ({failedUploads.length})
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      disabled={completedUploads.length === 0}
                      onClick={() =>
                        setConfirmAction({
                          kind: 'clear-uploads',
                          scope: 'completed',
                          title: '清理所有已完成记录？',
                          description: '仅隐藏已完成的历史记录（统计数据会同步减少），不会影响云盘/STRM 文件，也不会让未变化的本地文件重新上传。',
                        })
                      }
                    >
                      清理已完成记录 ({completedUploads.length})
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      disabled={skippedUploads.length === 0}
                      onClick={() =>
                        setConfirmAction({
                          kind: 'clear-uploads',
                          scope: 'skipped',
                          title: '清理所有已跳过记录？',
                          description: '将删除所有因秒传检测达上限而跳过的记录，不会删除本地文件。',
                        })
                      }
                    >
                      清理已跳过记录 ({skippedUploads.length})
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      variant="destructive"
                      onClick={() =>
                        setConfirmAction({
                          kind: 'clear-uploads',
                          scope: 'all',
                          title: '清理全部已结束任务？',
                          description: '将删除所有失败、已跳过和已完成的上传任务记录（进行中与等待中的任务保留），不会影响云盘或 STRM 文件。',
                        })
                      }
                    >
                      清理全部已结束
                    </DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
              )}
            </div>
          {uploadStats && (
            <div className="mb-3 grid grid-cols-2 gap-2 rounded-lg border bg-muted/30 p-3 sm:grid-cols-4">
              <div>
                <div className="text-[11px] text-muted-foreground">今日秒传</div>
                <div className="mt-0.5 flex items-center gap-1 font-mono text-sm font-semibold tabular-nums">
                  <Zap className="size-3.5 text-amber-500" />
                  {uploadStats.today_rapid}
                </div>
              </div>
              <div>
                <div className="text-[11px] text-muted-foreground">今日上传</div>
                <div className="mt-0.5 flex items-center gap-1 font-mono text-sm font-semibold tabular-nums">
                  <Upload className="size-3.5 text-sky-500" />
                  {uploadStats.today_upload}
                </div>
              </div>
              <div>
                <div className="text-[11px] text-muted-foreground">累计秒传</div>
                <div className="mt-0.5 font-mono text-sm font-semibold tabular-nums">{uploadStats.total_rapid}</div>
              </div>
              <div>
                <div className="text-[11px] text-muted-foreground">累计上传</div>
                <div className="mt-0.5 font-mono text-sm font-semibold tabular-nums">{uploadStats.total_upload}</div>
              </div>
            </div>
          )}
          {uploads.isLoading ? (
            <LinesSkeleton />
          ) : !filteredUploads.length ? (
            <EmptyState description={(uploads.data?.items?.length ?? 0) > 0 ? '没有符合筛选条件的上传任务。' : '暂无本地监控上传任务。'} />
          ) : (
            <div className="flex flex-col gap-2">
              {filteredUploads.map((job) => {
                const remote = splitPath(job.remote_path);
                const local = splitPath(job.local_path);
                const showAttempt = job.attempt > 1 || job.state === 'failed';
                return (
                  <RecordRow
                    key={job.id}
                    title={
                      <>
                        <span className="min-w-0 truncate" title={job.remote_path}>
                          {remote.name || job.remote_path}
                        </span>
                        <Badge variant={job.state === 'failed' ? 'destructive' : job.state === 'completed' ? 'secondary' : 'outline'} className={job.state === 'pending' ? 'gap-1 border-amber-500/40 text-amber-700 dark:text-amber-300' : undefined}>
                          {job.state === 'pending' && <Clock className="size-3" />}
                          {uploadStateLabel(job.state)}
                        </Badge>
                        {job.state === 'completed' && job.upload_mode === 'rapid' && (
                          <Badge variant="secondary" className="gap-1">
                            <Zap className="size-3 text-amber-500" />
                            秒传
                          </Badge>
                        )}
                        {job.state === 'completed' && job.upload_mode === 'upload' && (
                          <Badge variant="outline" className="gap-1">
                            <Upload className="size-3 text-sky-500" />
                            上传
                          </Badge>
                        )}
                        {job.state === 'pending' && job.local_strm_path && (
                          <Badge variant="secondary" className="font-normal">
                            本地 STRM
                          </Badge>
                        )}
                        {job.target_type === 'cd2' && <Badge variant="outline">CD2</Badge>}
                      </>
                    }
                    meta={
                      <>
                        <span className="tabular-nums">{formatBytes(job.size)}</span>
                        {(job.delay_max_checks ?? 0) > 0 && (
                          <span className="tabular-nums">
                            检测 {job.rapid_checks ?? 0}/{job.delay_max_checks}
                          </span>
                        )}
                        {job.state === 'pending' && job.next_check_at && (
                          <span title={formatTime(job.next_check_at)}>
                            下次检测 {formatCompactTime(job.next_check_at)}
                          </span>
                        )}
                        {showAttempt && job.state !== 'pending' && (
                          <span className={job.state === 'failed' ? 'text-destructive/90' : undefined}>
                            第 {job.attempt} 次
                          </span>
                        )}
                      </>
                    }
                    detail={
                      <div className="flex flex-col gap-0.5 font-mono text-[11px]">
                        <div className="truncate" title={`${job.local_path} → ${job.remote_path}`}>
                          <span className="mr-1.5 font-sans text-muted-foreground/70">云端</span>
                          {remote.dir || job.remote_path}
                        </div>
                        {local.dir && (
                          <div className="truncate text-muted-foreground/80" title={job.local_path}>
                            <span className="mr-1.5 font-sans text-muted-foreground/70">本地</span>
                            {local.dir}
                          </div>
                        )}
                      </div>
                    }
                    error={job.last_error || undefined}
                    errorTone={job.state === 'skipped' ? 'warning' : 'error'}
                    aside={<span title={formatTime(job.updated_at)}>{formatCompactTime(job.updated_at)}</span>}
                    actions={
                      <>
                        {(job.state === 'pending' || job.state === 'skipped') && (
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={retryingId === job.id || retryingAll || deletingKey === `upload:${job.id}`}
                            onClick={() => void retryJob(job.id, true)}
                          >
                            {retryingId === job.id ? <Spinner /> : <Upload />}
                            立即上传
                          </Button>
                        )}
                        {job.state === 'failed' && (
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={retryingId === job.id || retryingAll || deletingKey === `upload:${job.id}`}
                            onClick={() => void retryJob(job.id, false)}
                          >
                            {retryingId === job.id ? <Spinner /> : <RotateCcw />}
                            重试
                          </Button>
                        )}
                        {(job.state === 'failed' || job.state === 'completed' || job.state === 'skipped') && (
                          <Button
                            variant="ghost"
                            size="icon-sm"
                            title="清理该任务"
                            disabled={deletingKey === `upload:${job.id}` || retryingId === job.id || retryingAll || clearing}
                            onClick={() => void deleteUploadJob(job.id)}
                          >
                            {deletingKey === `upload:${job.id}` ? <Spinner /> : <Trash2 className="size-3.5 text-muted-foreground" />}
                          </Button>
                        )}
                      </>
                    }
                  />
                );
              })}
              {uploadTotal > UPLOAD_PAGE_SIZE && (
                <div className="mt-2 flex items-center justify-between border-t pt-2 text-xs text-muted-foreground">
                  <span>
                    共 {uploadTotal} 条 · 第 {uploadPage + 1} / {totalUploadPages} 页
                  </span>
                  <div className="flex items-center gap-2">
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={uploadPage === 0 || uploads.isFetching}
                      onClick={() => setUploadPage((p) => Math.max(0, p - 1))}
                    >
                      上一页
                    </Button>
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={uploadPage + 1 >= totalUploadPages || uploads.isFetching}
                      onClick={() => setUploadPage((p) => p + 1)}
                    >
                      下一页
                    </Button>
                  </div>
                </div>
              )}
            </div>
          )}
        </Section>
        </>
      )}

      {tab === 'playback' && (
        <Section
          id="records-playback"
          title="播放直链记录"
          tip="新记录会区分反代端口（CDN 直连 / MiniSTRM 中转）与主端口拉取；历史旧记录保留原解析标签。"
          action={
            (playback.data?.items?.length ?? 0) > 0 ? (
              <Button
                variant="outline"
                size="sm"
                disabled={clearing}
                onClick={() =>
                  setConfirmAction({
                    kind: 'clear-playback',
                    title: '清空播放记录？',
                    description: '将删除所有播放直链历史记录，不会影响正常播放或直链缓存，此操作无法恢复。',
                  })
                }
              >
                <Trash2 /> 清空记录
              </Button>
            ) : undefined
          }
        >
          {playback.isLoading ? (
            <LinesSkeleton />
          ) : !filteredPlayback.length ? (
            <EmptyState description={(playback.data?.items?.length ?? 0) > 0 ? '没有匹配的播放记录。' : '暂无播放解析记录。'} />
          ) : (
            <div className="flex flex-col gap-2">
              {filteredPlayback.map((rec) => (
                <PlaybackRecordRow
                  key={rec.id}
                  rec={rec}
                  deleting={deletingKey === `playback:${rec.id}`}
                  disabled={deletingKey === `playback:${rec.id}` || clearing}
                  onDelete={(id) => void deletePlaybackRecord(id)}
                />
              ))}
            </div>
          )}
        </Section>
      )}

      {tab === 'media' && (
        <Section id="records-media" title="媒体文件索引">
          {bootstrap.isLoading ? (
            <LinesSkeleton />
          ) : !filteredMedia.length ? (
            <EmptyState description={bootstrap.data?.media.length ? '没有匹配的媒体记录。' : '暂无媒体索引记录。'} />
          ) : (
            <div className="flex flex-col gap-2">
              {filteredMedia.map((m) => (
                <RecordRow
                  key={`${m.account_id}-${m.file_id}`}
                  title={
                    <span className="min-w-0 truncate" title={m.source_name}>
                      {m.source_name}
                    </span>
                  }
                  detail={
                    <div className="flex flex-col gap-0.5 font-mono text-[11px]">
                      <div className="truncate" title={m.remote_path}>
                        <span className="mr-1.5 font-sans text-muted-foreground/70">云端</span>
                        {m.remote_path}
                      </div>
                      <div className="truncate text-muted-foreground/80" title={m.strm_path}>
                        <span className="mr-1.5 font-sans text-muted-foreground/70">STRM</span>
                        {m.strm_path}
                      </div>
                    </div>
                  }
                  aside={
                    <>
                      <span>{formatBytes(m.size)}</span>
                      <span className="text-muted-foreground/50">·</span>
                      <span title={formatTime(m.updated_at)}>{formatCompactTime(m.updated_at)}</span>
                    </>
                  }
                />
              ))}
            </div>
          )}
        </Section>
      )}

      <AlertDialog open={confirmAction !== null} onOpenChange={(open) => !open && !clearing && setConfirmAction(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{confirmAction?.title}</AlertDialogTitle>
            <AlertDialogDescription>{confirmAction?.description}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={clearing}>取消</AlertDialogCancel>
            <AlertDialogAction variant="destructive" disabled={clearing} onClick={() => void executeConfirmAction()}>
              {clearing ? <Spinner /> : null}
              确认清理
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}
