import { useState } from 'react';
import { Link } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { ArrowRight, Cloud, Cpu, Database, Film, HardDrive, Play, RefreshCw, Server, Trash2, Upload, Zap } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Spinner } from '@/components/ui/spinner';
import { cn } from '@/lib/utils';
import { api, formatBytes, formatDuration, formatTime } from '../api';
import { queryClient } from '../query';
import {
  PlaybackSessionCard,
  StrmProgressCard,
  UploadProgressCard,
  useActivity,
} from '../components/ActivityCards';
import { AuthStrategyBadge, CredentialStatusBadge } from '../components/AccountAuthBadges';
import { EmptyState, LinesSkeleton, PageHeading, Section, StatePanel } from '../components/common';

function UsageBar({ percent }: { percent: number }) {
  const pct = Math.max(0, Math.min(100, percent));
  const tone = pct >= 90 ? 'bg-destructive' : pct >= 75 ? 'bg-amber-500' : 'bg-[#FF5A36]';
  return (
    <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
      <div className={cn('h-full rounded-full transition-all', tone)} style={{ width: `${pct}%` }} />
    </div>
  );
}

function formatUptime(sec?: number): string {
  const s = Math.max(0, Math.floor(sec || 0));
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (d > 0) return `${d} 天 ${h} 小时`;
  if (h > 0) return `${h} 小时 ${m} 分钟`;
  return formatDuration(s);
}

export default function OverviewView() {
  const [runningMode, setRunningMode] = useState<'full' | null>(null);
  const [clearingCache, setClearingCache] = useState(false);
  const bootstrap = useQuery({ queryKey: ['bootstrap'], queryFn: api.bootstrap });
  const emby = useQuery({ queryKey: ['emby-status'], queryFn: api.embyStatus });
  const accountHealth = useQuery({
    queryKey: ['accounts-health'],
    queryFn: () => api.accountsHealth(false),
    staleTime: 60_000,
  });
  const activity = useActivity();
  const stats = useQuery({
    queryKey: ['system-stats'],
    queryFn: api.systemStats,
    refetchInterval: 10000,
  });

  async function triggerFullSync() {
    setRunningMode('full');
    try {
      const syncPromise = api.runSync('full');
      window.setTimeout(() => void queryClient.invalidateQueries({ queryKey: ['activity'] }), 150);
      const res = await syncPromise;
      toast.success(`全量同步完成：扫描 ${res.scanned}，新增 ${res.created}，更新 ${res.updated}`);
      void queryClient.invalidateQueries({ queryKey: ['bootstrap'] });
      void queryClient.invalidateQueries({ queryKey: ['system-stats'] });
      void queryClient.invalidateQueries({ queryKey: ['activity'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '同步失败');
    } finally {
      setRunningMode(null);
    }
  }

  async function clearCaches() {
    setClearingCache(true);
    try {
      const res = await api.clearCache();
      toast.success(`已清空直链缓存 ${res.direct_link_cleared} 条、Emby 缓存 ${res.emby_cache_cleared} 条`);
      void queryClient.invalidateQueries({ queryKey: ['system-stats'] });
      void queryClient.invalidateQueries({ queryKey: ['cache-status'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清空缓存失败');
    } finally {
      setClearingCache(false);
    }
  }

  function refreshAll() {
    void bootstrap.refetch();
    void emby.refetch();
    void stats.refetch();
    void activity.refetch();
    void queryClient.fetchQuery({
      queryKey: ['accounts-health'],
      queryFn: () => api.accountsHealth(true),
      staleTime: 0,
    });
  }

  if (bootstrap.isLoading) {
    return (
      <>
        <PageHeading title="概览" />
        <LinesSkeleton rows={6} />
      </>
    );
  }

  if (bootstrap.isError || !bootstrap.data) {
    return (
      <>
        <PageHeading title="概览" />
        <StatePanel message={bootstrap.error instanceof Error ? bootstrap.error.message : '加载概览失败'}>
          <Button variant="outline" size="sm" onClick={() => void bootstrap.refetch()}>
            重试
          </Button>
        </StatePanel>
      </>
    );
  }

  const data = bootstrap.data;
  const st = stats.data;
  const mainAccount = data.accounts.find((a) => a.role === 'main');
  const mainHealth = mainAccount ? accountHealth.data?.items.find((h) => h.id === mainAccount.id) : undefined;
  const subCount = data.accounts.filter((a) => a.role === 'sub').length;
  const lastRun = data.status.last_run || data.runs[0];
  const counts = emby.data?.item_counts;
  const sessions = activity.data?.sessions ?? [];
  const uploads = activity.data?.uploads ?? [];
  const syncRunning = Boolean(activity.data?.sync?.running || data.status.running);
  const syncStatus = activity.data?.sync?.status;
  const hasLiveActivity = sessions.length > 0 || syncRunning || uploads.length > 0;

  return (
    <>
      <PageHeading title="概览">
        {syncRunning && <Badge variant="outline">STRM 同步中</Badge>}
        {uploads.length > 0 && <Badge variant="outline">{uploads.length} 上传中</Badge>}
        <Button variant="outline" size="sm" onClick={refreshAll}>
          <RefreshCw className={cn(stats.isFetching && 'animate-spin')} />
          刷新
        </Button>
        <Button variant="outline" size="sm" disabled={runningMode !== null || syncRunning} onClick={() => void triggerFullSync()}>
          {runningMode === 'full' ? <Spinner /> : <RefreshCw />}
          全量同步
        </Button>
      </PageHeading>

      <div className="grid grid-cols-2 gap-2.5 sm:gap-3 lg:grid-cols-4">
        <Card size="sm" className="col-span-2 gap-2 py-2.5 sm:col-span-1 sm:gap-3 sm:py-3">
          <CardHeader className="flex flex-row items-center justify-between gap-2 sm:grid sm:items-start sm:gap-1">
            <CardDescription className="flex shrink-0 items-center gap-1.5 text-xs sm:text-sm">
              <Cloud className="size-3.5 sm:size-4" />
              115 网盘
            </CardDescription>
            <CardTitle className="flex min-w-0 items-center gap-1.5 text-sm font-semibold sm:text-lg">
              {mainAccount ? (
                <Link to="/accounts" className="truncate hover:underline underline-offset-4">
                  {mainAccount.name}
                </Link>
              ) : (
                <span>未配置</span>
              )}
              {subCount > 0 && (
                <span className="shrink-0 text-xs font-normal text-muted-foreground">+{subCount} 子</span>
              )}
            </CardTitle>
          </CardHeader>
          <CardContent className="flex flex-wrap items-center gap-1.5">
            {mainAccount ? (
              <>
                <AuthStrategyBadge mode={mainAccount.auth_mode} />
                <CredentialStatusBadge
                  label="Cookie"
                  configured={mainAccount.has_cookie}
                  status={mainHealth?.cookie_status}
                  loading={accountHealth.isLoading || accountHealth.isFetching}
                  message={mainHealth?.cookie_message}
                />
                <CredentialStatusBadge
                  label="OpenAPI"
                  configured={mainAccount.has_open}
                  status={mainHealth?.open_status}
                  loading={accountHealth.isLoading || accountHealth.isFetching}
                  message={mainHealth?.open_message}
                />
              </>
            ) : (
              <Link to="/accounts" className="text-xs text-muted-foreground underline underline-offset-4">
                前往添加账号
              </Link>
            )}
          </CardContent>
        </Card>

        <Card size="sm" className="col-span-2 gap-1.5 py-2.5 sm:col-span-1 sm:gap-3 sm:py-3">
          <CardHeader className="flex flex-row items-center justify-between gap-2 sm:grid sm:items-start sm:gap-1">
            <CardDescription className="flex shrink-0 items-center gap-1.5 text-xs sm:text-sm">
              <Server className="size-3.5 sm:size-4" />
              Emby 服务
            </CardDescription>
            <CardTitle className="flex min-w-0 items-center gap-1.5 text-sm font-semibold sm:text-lg">
              {emby.data?.available && (
                <span aria-hidden="true" className="size-1.5 shrink-0 rounded-full bg-emerald-500 sm:size-2" />
              )}
              {!emby.data?.available && emby.data?.configured && (
                <span aria-hidden="true" className="size-1.5 shrink-0 rounded-full bg-destructive sm:size-2" />
              )}
              <span className="truncate">
                {emby.data?.available ? `在线${emby.data.version ? ` v${emby.data.version}` : ''}` : emby.data?.configured ? '不可达' : '未配置'}
              </span>
            </CardTitle>
          </CardHeader>
          <CardContent>
            <p className="truncate text-xs text-muted-foreground">{data.settings.emby_url || '未配置'}</p>
          </CardContent>
        </Card>

        <Card size="sm" className="gap-1.5 py-2.5 sm:gap-3 sm:py-3">
          <CardHeader className="gap-0.5 sm:gap-1">
            <CardDescription className="flex items-center gap-1.5 text-xs sm:text-sm">
              <Play className="size-3.5 sm:size-4" />
              活跃播放
            </CardDescription>
            <CardTitle className="text-base tabular-nums sm:text-lg">{sessions.length} 会话</CardTitle>
          </CardHeader>
          <CardContent>
            <p className="truncate text-xs text-muted-foreground">
              {sessions.length > 0 ? sessions.map((s) => s.title).slice(0, 2).join(' · ') : '当前无播放会话'}
            </p>
          </CardContent>
        </Card>

        <Card size="sm" className="gap-1.5 py-2.5 sm:gap-3 sm:py-3">
          <CardHeader className="gap-0.5 sm:gap-1">
            <CardDescription className="flex items-center gap-1.5 text-xs sm:text-sm">
              <Film className="size-3.5 sm:size-4" />
              媒体索引
            </CardDescription>
            <CardTitle className="text-base tabular-nums sm:text-lg">{st?.counts.media_files ?? data.media.length}</CardTitle>
          </CardHeader>
          <CardContent>
            <p className="truncate text-xs text-muted-foreground">
              {lastRun ? `新增 ${lastRun.created} · 更新 ${lastRun.updated}` : data.settings.strm_dir}
            </p>
          </CardContent>
        </Card>
      </div>

      {hasLiveActivity && (
        <Section id="overview-live" title="实时动态" tip="展示正在播放的 Emby 会话、STRM 同步进度及上传任务。">
          {sessions.length > 0 && (
            <div className="flex flex-col gap-2">
              <div className="flex items-center gap-2 text-xs font-medium text-muted-foreground">
                <span>正在播放</span>
                <Badge variant="secondary" className="font-mono text-[11px]">{sessions.length}</Badge>
              </div>
              <div
                className={cn(
                  'grid gap-3',
                  sessions.length === 1
                    ? 'grid-cols-1'
                    : sessions.length === 2
                      ? 'grid-cols-1 lg:grid-cols-2'
                      : 'grid-cols-[repeat(auto-fit,minmax(320px,1fr))]',
                )}
              >
                {sessions.map((s) => (
                  <PlaybackSessionCard key={s.id} session={s} />
                ))}
              </div>
            </div>
          )}
          {syncRunning && syncStatus && <StrmProgressCard running={true} status={syncStatus} />}
          {uploads.length > 0 && (
            <div className="flex flex-col gap-2">
              <div className="flex items-center gap-2 text-xs font-medium text-muted-foreground">
                <span>上传与秒传校验</span>
                <Badge variant="secondary" className="font-mono text-[11px]">{uploads.length}</Badge>
              </div>
              <div className={cn('grid gap-3', uploads.length >= 2 ? 'grid-cols-1 lg:grid-cols-2' : 'grid-cols-1')}>
                {uploads.map((u) => (
                  <UploadProgressCard key={u.key} upload={u} />
                ))}
              </div>
            </div>
          )}
        </Section>
      )}

      <div className="grid gap-3 sm:gap-4 lg:grid-cols-2">
        <Section id="overview-runtime" title="服务器资源" tip="展示 MiniSTRM 进程与宿主机/容器的实时资源数据，每 10 秒刷新。">
          {!st ? (
            <LinesSkeleton rows={3} />
          ) : (
            <div className="flex flex-col gap-2.5 sm:gap-3">
              <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3 sm:gap-3">
                <div className="rounded-lg border p-2.5 sm:p-3">
                  <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
                    <Cpu className="size-3.5" /> CPU / 协程
                  </div>
                  <div className="mt-1 text-sm font-semibold tabular-nums">
                    {st.cpu_cores} 核 · {st.goroutines} 协程
                  </div>
                </div>
                <div className="rounded-lg border p-2.5 sm:p-3">
                  <div className="text-xs text-muted-foreground">运行时间</div>
                  <div className="mt-1 text-sm font-semibold tabular-nums">{formatUptime(st.uptime_seconds)}</div>
                </div>
                <div className="col-span-2 rounded-lg border p-2.5 sm:col-span-1 sm:p-3">
                  <div className="text-xs text-muted-foreground">运行环境</div>
                  <div className="mt-1 truncate font-mono text-xs font-medium">
                    {st.go_version} · {st.os}/{st.arch}
                  </div>
                </div>
              </div>

              <div className="rounded-lg border p-2.5 sm:p-3">
                <div className="mb-1.5 flex items-center justify-between gap-2 text-xs">
                  <span className="font-medium">内存占用</span>
                  <span className="font-mono text-muted-foreground tabular-nums">
                    {st.memory.host_total > 0
                      ? `${formatBytes(st.memory.host_used)} / ${formatBytes(st.memory.host_total)} (${st.memory.percent.toFixed(1)}%)`
                      : `进程 ${formatBytes(st.memory.go_alloc)}`}
                  </span>
                </div>
                {st.memory.host_total > 0 && <UsageBar percent={st.memory.percent} />}
                <p className="mt-1.5 text-[11px] text-muted-foreground font-mono">
                  进程堆内存 {formatBytes(st.memory.go_alloc)} · 系统申请 {formatBytes(st.memory.go_sys)}
                </p>
              </div>

              {st.disks.map((d) => (
                <div key={d.path} className="rounded-lg border p-2.5 sm:p-3">
                  <div className="mb-1.5 flex items-center justify-between gap-2 text-xs">
                    <span className="flex items-center gap-1.5 font-medium font-mono">
                      <HardDrive className="size-3.5 text-muted-foreground" />
                      {d.path}
                    </span>
                    <span className="font-mono text-muted-foreground tabular-nums">
                      {formatBytes(d.used)} / {formatBytes(d.total)} ({d.percent.toFixed(1)}%)
                    </span>
                  </div>
                  <UsageBar percent={d.percent} />
                </div>
              ))}
            </div>
          )}
        </Section>

        <Section
          id="overview-data"
          title="服务与媒体库统计"
          action={
            <Button variant="ghost" size="sm" disabled={clearingCache} onClick={() => void clearCaches()}>
              {clearingCache ? <Spinner /> : <Trash2 />}
              清空缓存
            </Button>
          }
        >
          <div className="grid grid-cols-3 gap-2 sm:gap-3">
            <div className="rounded-lg border p-2.5 sm:p-3">
              <div className="text-xs text-muted-foreground">Emby 电影</div>
              <div className="mt-1 text-base font-semibold tabular-nums sm:text-lg">{counts?.MovieCount ?? '—'}</div>
            </div>
            <div className="rounded-lg border p-2.5 sm:p-3">
              <div className="text-xs text-muted-foreground">Emby 剧集</div>
              <div className="mt-1 text-base font-semibold tabular-nums sm:text-lg">{counts?.SeriesCount ?? '—'}</div>
            </div>
            <div className="rounded-lg border p-2.5 sm:p-3">
              <div className="text-xs text-muted-foreground">Emby 单集</div>
              <div className="mt-1 text-base font-semibold tabular-nums sm:text-lg">{counts?.EpisodeCount ?? '—'}</div>
            </div>
            <div className="rounded-lg border p-2.5 sm:p-3">
              <div className="flex items-center gap-1 text-xs text-muted-foreground">
                <Database className="size-3" /> 上传规则
              </div>
              <div className="mt-1 text-base font-semibold tabular-nums sm:text-lg">{st?.counts.upload_rules ?? '—'}</div>
            </div>
            <div className="rounded-lg border p-2.5 sm:p-3">
              <div className="text-xs text-muted-foreground">STRM 规则</div>
              <div className="mt-1 text-base font-semibold tabular-nums sm:text-lg">{st?.counts.strm_rules ?? '—'}</div>
            </div>
            <div className="rounded-lg border p-2.5 sm:p-3">
              <div className="text-xs text-muted-foreground">启用账号</div>
              <div className="mt-1 text-base font-semibold tabular-nums sm:text-lg">{st?.counts.accounts ?? data.accounts.length}</div>
            </div>
          </div>

          <div className="grid grid-cols-3 gap-2 rounded-lg border bg-muted/30 p-3 text-center">
            <div>
              <div className="flex items-center justify-center gap-1 text-[11px] text-muted-foreground">
                <Zap className="size-3 text-amber-500" />
                今日秒传
              </div>
              <div className="font-mono text-sm font-semibold tabular-nums">{st?.upload_stats?.today_rapid ?? 0}</div>
              <div className="text-[10px] text-muted-foreground tabular-nums">累计 {st?.upload_stats?.total_rapid ?? 0}</div>
            </div>
            <div>
              <div className="flex items-center justify-center gap-1 text-[11px] text-muted-foreground">
                <Upload className="size-3 text-sky-500" />
                今日上传
              </div>
              <div className="font-mono text-sm font-semibold tabular-nums">{st?.upload_stats?.today_upload ?? 0}</div>
              <div className="text-[10px] text-muted-foreground tabular-nums">累计 {st?.upload_stats?.total_upload ?? 0}</div>
            </div>
            <div>
              <div className="text-[11px] text-muted-foreground">
                今日合计{st?.upload_stats?.date ? ` (${st.upload_stats.date.slice(5)})` : ''}
              </div>
              <div className="font-mono text-sm font-semibold tabular-nums">{st?.upload_stats?.today_total ?? 0}</div>
              <div className="text-[10px] text-muted-foreground tabular-nums">累计 {st?.upload_stats?.total_completed ?? 0}</div>
            </div>
          </div>

          <div className="grid grid-cols-3 gap-2 rounded-lg border bg-muted/30 p-3 text-center">
            <div>
              <div className="text-[11px] text-muted-foreground">直链缓存</div>
              <div className="font-mono text-sm font-semibold tabular-nums">{st?.cache.direct_link_entries ?? 0}</div>
            </div>
            <div>
              <div className="text-[11px] text-muted-foreground">条目缓存</div>
              <div className="font-mono text-sm font-semibold tabular-nums">{st?.cache.pickcode_entries ?? 0}</div>
            </div>
            <div>
              <div className="text-[11px] text-muted-foreground">设备用户缓存</div>
              <div className="font-mono text-sm font-semibold tabular-nums">{st?.cache.device_user_entries ?? 0}</div>
            </div>
          </div>

          <div className="grid grid-cols-2 gap-2 text-xs text-muted-foreground sm:grid-cols-3">
            <span>同步记录：{st?.counts.sync_runs ?? data.runs.length}</span>
            <span>上传记录：{st?.counts.upload_jobs ?? '—'}</span>
            <span>播放记录：{st?.counts.playback_records ?? '—'}</span>
          </div>
        </Section>
      </div>

      <div className="grid gap-3 sm:gap-4 lg:grid-cols-2">
        <Section
          id="overview-runs"
          title="最近同步任务"
          action={
            <Button variant="ghost" size="sm" asChild>
              <Link to="/records/sync-runs">
                查看全部 <ArrowRight />
              </Link>
            </Button>
          }
        >
          {data.runs.length === 0 ? (
            <EmptyState description="还没有同步记录。" />
          ) : (
            <div className="flex flex-col gap-2">
              {data.runs.slice(0, 5).map((run, idx) => (
                <div key={run.id || run.run_id || idx} className="flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 text-sm font-medium">
                      <Badge variant={run.status === 'failed' ? 'destructive' : run.status === 'completed' ? 'secondary' : 'outline'}>
                        {run.status}
                      </Badge>
                      <span>{run.mode}</span>
                    </div>
                    <p className="mt-1 text-xs text-muted-foreground">
                      扫描 {run.scanned} · 新增 {run.created} · 更新 {run.updated} · 跳过 {run.skipped}
                      {run.failed > 0 ? ` · 失败 ${run.failed}` : ''}
                    </p>
                  </div>
                  <span className="text-xs text-muted-foreground tabular-nums">{formatTime(run.started_at)}</span>
                </div>
              ))}
            </div>
          )}
        </Section>

        <Section
          id="overview-media"
          title="最近入库媒体"
          action={
            <Button variant="ghost" size="sm" asChild>
              <Link to="/records/strm">
                查看全部 <ArrowRight />
              </Link>
            </Button>
          }
        >
          {data.media.length === 0 ? (
            <EmptyState description="暂无已索引媒体文件。" />
          ) : (
            <div className="flex flex-col gap-2">
              {data.media.slice(0, 5).map((item) => (
                <div key={`${item.account_id}-${item.file_id}`} className="flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3">
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-medium">{item.source_name}</div>
                    <div className="truncate text-xs text-muted-foreground">{item.remote_path}</div>
                  </div>
                  <span className="shrink-0 text-xs text-muted-foreground tabular-nums">{formatBytes(item.size)}</span>
                </div>
              ))}
            </div>
          )}
        </Section>
      </div>
    </>
  );
}
