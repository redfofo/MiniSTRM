import { useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { RefreshCw, RotateCcw, Search, Upload, Zap } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Spinner } from '@/components/ui/spinner';
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group';
import { api, formatBytes, formatLatency, formatTime } from '../api';
import { queryClient } from '../query';
import { UploadProgressCard, useActivity } from '../components/ActivityCards';
import { EmptyState, LinesSkeleton, PageHeading, Section } from '../components/common';

type TabKey = 'runs' | 'uploads' | 'playback' | 'media';
type UploadFilter = 'all' | 'rapid' | 'upload' | 'failed' | 'uploading' | 'completed';

export default function RecordsView({ defaultTab = 'runs' }: { defaultTab?: TabKey }) {
  const [tab, setTab] = useState<TabKey>(defaultTab);
  const [uploadFilter, setUploadFilter] = useState<UploadFilter>('all');
  const [search, setSearch] = useState('');
  const [retryingId, setRetryingId] = useState<number | null>(null);
  const [retryingAll, setRetryingAll] = useState(false);

  useEffect(() => {
    setTab(defaultTab);
  }, [defaultTab]);

  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });
  const uploads = useQuery({
    queryKey: ['upload-jobs'],
    queryFn: () => api.uploadJobs(100),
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

  const filteredUploads = useMemo(() => {
    const q = search.trim().toLowerCase();
    return (uploads.data?.items ?? []).filter((job) => {
      if (uploadFilter === 'rapid' && (job.state !== 'completed' || job.upload_mode !== 'rapid')) return false;
      if (uploadFilter === 'upload' && (job.state !== 'completed' || job.upload_mode !== 'upload')) return false;
      if (uploadFilter === 'failed' && job.state !== 'failed') return false;
      if (uploadFilter === 'completed' && job.state !== 'completed') return false;
      if (uploadFilter === 'uploading' && (job.state === 'failed' || job.state === 'completed')) return false;
      if (!q) return true;
      return `${job.remote_path} ${job.local_path} ${job.last_error || ''}`.toLowerCase().includes(q);
    });
  }, [uploads.data?.items, uploadFilter, search]);

  const uploadStats = uploads.data?.stats;

  const filteredPlayback = useMemo(() => {
    const q = search.trim().toLowerCase();
    return (playback.data?.items ?? []).filter((rec) => {
      if (!q) return true;
      return `${rec.file_path || ''} ${rec.pick_code} ${rec.client || ''} ${rec.mode}`.toLowerCase().includes(q);
    });
  }, [playback.data?.items, search]);

  const filteredMedia = useMemo(() => {
    const q = search.trim().toLowerCase();
    return (bootstrap.data?.media ?? []).filter((m) => {
      if (!q) return true;
      return `${m.source_name} ${m.remote_path} ${m.strm_path}`.toLowerCase().includes(q);
    });
  }, [bootstrap.data?.media, search]);

  async function retryJob(id: number) {
    setRetryingId(id);
    try {
      await api.retryUploadJob(id);
      toast.success(`上传任务 #${id} 重试成功`);
      void queryClient.invalidateQueries({ queryKey: ['upload-jobs'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '重试失败');
    } finally {
      setRetryingId(null);
    }
  }

  async function retryAllFailed() {
    if (failedUploads.length === 0 || retryingAll) return;
    setRetryingAll(true);
    let ok = 0;
    let fail = 0;
    for (const job of failedUploads) {
      try {
        await api.retryUploadJob(job.id);
        ok++;
      } catch {
        fail++;
      }
    }
    setRetryingAll(false);
    toast.success(`批量重试完成：成功 ${ok}${fail > 0 ? `，失败 ${fail}` : ''}`);
    void queryClient.invalidateQueries({ queryKey: ['upload-jobs'] });
  }

  function refreshCurrent() {
    if (tab === 'uploads') void uploads.refetch();
    else if (tab === 'playback') void playback.refetch();
    else void bootstrap.refetch();
  }

  return (
    <>
      <PageHeading title="记录中心">
        <Button variant="outline" size="sm" onClick={refreshCurrent}>
          <RefreshCw /> 刷新
        </Button>
      </PageHeading>

      <div className="flex flex-wrap items-center justify-between gap-2">
        <ToggleGroup
          type="single"
          variant="outline"
          value={tab}
          onValueChange={(v) => v && setTab(v as TabKey)}
        >
          <ToggleGroupItem value="runs">同步记录</ToggleGroupItem>
          <ToggleGroupItem value="uploads">上传任务</ToggleGroupItem>
          <ToggleGroupItem value="playback">播放记录</ToggleGroupItem>
          <ToggleGroupItem value="media">媒体文件</ToggleGroupItem>
        </ToggleGroup>
        {tab !== 'runs' && (
          <div className="relative w-full sm:w-64">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              placeholder="筛选关键字…"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="h-8 pl-8 text-xs"
            />
          </div>
        )}
      </div>

      {tab === 'runs' && (
        <Section id="records-runs" title="同步历史">
          {bootstrap.isLoading ? (
            <LinesSkeleton />
          ) : !bootstrap.data?.runs.length ? (
            <EmptyState description="暂无同步记录。" />
          ) : (
            <div className="flex flex-col gap-2">
              {bootstrap.data.runs.map((run, idx) => (
                <div key={run.id || run.run_id || idx} className="flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2 text-sm font-medium">
                      <Badge variant={run.status === 'failed' ? 'destructive' : run.status === 'completed' ? 'secondary' : 'outline'}>
                        {run.status}
                      </Badge>
                      <span>{run.mode}</span>
                    </div>
                    <p className="mt-1 text-xs text-muted-foreground">
                      扫描 {run.scanned} · 新增 {run.created} · 更新 {run.updated} · 跳过 {run.skipped} · 失败 {run.failed}
                    </p>
                    {run.message && <p className="mt-1 text-xs text-destructive [overflow-wrap:anywhere]">{run.message}</p>}
                  </div>
                  <span className="text-xs text-muted-foreground tabular-nums">{formatTime(run.started_at)}</span>
                </div>
              ))}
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
          <Section
            id="records-uploads"
            title="上传任务"
            action={
              <div className="flex flex-wrap items-center gap-2">
                <ToggleGroup
                  type="single"
                  variant="outline"
                  size="sm"
                  value={uploadFilter}
                  onValueChange={(v) => v && setUploadFilter(v as UploadFilter)}
                >
                  <ToggleGroupItem value="all">全部</ToggleGroupItem>
                  <ToggleGroupItem value="rapid">秒传</ToggleGroupItem>
                  <ToggleGroupItem value="upload">上传</ToggleGroupItem>
                  <ToggleGroupItem value="failed">失败 ({failedUploads.length})</ToggleGroupItem>
                  <ToggleGroupItem value="uploading">进行中</ToggleGroupItem>
                  <ToggleGroupItem value="completed">已完成</ToggleGroupItem>
                </ToggleGroup>
                {failedUploads.length > 0 && (
                  <Button variant="outline" size="sm" disabled={retryingAll} onClick={() => void retryAllFailed()}>
                    {retryingAll ? <Spinner /> : <RotateCcw />}
                    重试全部失败
                  </Button>
                )}
              </div>
            }
          >
          {uploadStats && (
            <div className="mb-3 grid grid-cols-2 gap-2 rounded-lg border bg-muted/30 p-3 sm:grid-cols-4">
              <div>
                <div className="text-[11px] text-muted-foreground">今日秒传（{uploadStats.date}）</div>
                <div className="mt-0.5 flex items-center gap-1 font-mono text-sm font-semibold tabular-nums">
                  <Zap className="size-3.5 text-amber-500" />
                  {uploadStats.today_rapid}
                </div>
              </div>
              <div>
                <div className="text-[11px] text-muted-foreground">今日上传（{uploadStats.date}）</div>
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
            <EmptyState description={uploads.data?.items.length ? '没有符合筛选条件的上传任务。' : '暂无本地监控上传任务。'} />
          ) : (
            <div className="flex flex-col gap-2">
              {filteredUploads.map((job) => (
                <div key={job.id} className="flex flex-wrap items-center justify-between gap-3 rounded-lg border p-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2 text-sm font-medium">
                      <Badge variant={job.state === 'failed' ? 'destructive' : job.state === 'completed' ? 'secondary' : 'outline'}>
                        {job.state}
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
                      {job.target_type === 'cd2' && <Badge variant="secondary">CD2</Badge>}
                      <span className="truncate">{job.remote_path}</span>
                    </div>
                    <p className="mt-1 truncate text-xs text-muted-foreground">
                      {job.local_path} · {formatBytes(job.size)} · 第 {job.attempt} 次
                    </p>
                    {job.last_error && <p className="mt-1 text-xs text-destructive [overflow-wrap:anywhere]">{job.last_error}</p>}
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <span className="hidden text-xs text-muted-foreground tabular-nums sm:inline">
                      {formatTime(job.updated_at)}
                    </span>
                    {job.state === 'failed' && (
                      <Button variant="outline" size="sm" disabled={retryingId === job.id || retryingAll} onClick={() => void retryJob(job.id)}>
                        {retryingId === job.id ? <Spinner /> : <RotateCcw />}
                        重试
                      </Button>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </Section>
        </>
      )}

      {tab === 'playback' && (
        <Section id="records-playback" title="播放直链记录">
          {playback.isLoading ? (
            <LinesSkeleton />
          ) : !filteredPlayback.length ? (
            <EmptyState description={playback.data?.items.length ? '没有匹配的播放记录。' : '暂无播放解析记录。'} />
          ) : (
            <div className="flex flex-col gap-2">
              {filteredPlayback.map((rec) => (
                <div key={rec.id} className="flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2 text-sm font-medium">
                      <Badge variant="secondary">{rec.mode}</Badge>
                      <Badge variant="outline" className="font-mono text-[11px] tabular-nums">
                        {formatLatency(rec.resolve_ms)}
                      </Badge>
                      <span className="truncate">{rec.file_path || rec.pick_code}</span>
                    </div>
                    <p className="mt-1 text-xs text-muted-foreground">
                      客户端 {rec.client || '未知'} · pickcode {rec.pick_code} · 复用 {rec.reuse_count} 次
                    </p>
                  </div>
                  <span className="text-xs text-muted-foreground tabular-nums">{formatTime(rec.last_played_at)}</span>
                </div>
              ))}
            </div>
          )}
        </Section>
      )}

      {tab === 'media' && (
        <Section id="records-media" title="媒体文件索引" tip="展示最近更新的 100 条媒体记录。">
          {bootstrap.isLoading ? (
            <LinesSkeleton />
          ) : !filteredMedia.length ? (
            <EmptyState description={bootstrap.data?.media.length ? '没有匹配的媒体记录。' : '暂无媒体索引记录。'} />
          ) : (
            <div className="flex flex-col gap-2">
              {filteredMedia.map((m) => (
                <div key={`${m.account_id}-${m.file_id}`} className="flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3">
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-medium">{m.source_name}</div>
                    <p className="truncate text-xs text-muted-foreground">
                      {m.remote_path} → {m.strm_path}
                    </p>
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <Badge variant="outline">{formatBytes(m.size)}</Badge>
                    <span className="hidden text-xs text-muted-foreground tabular-nums md:inline">
                      {formatTime(m.updated_at)}
                    </span>
                  </div>
                </div>
              ))}
            </div>
          )}
        </Section>
      )}
    </>
  );
}
