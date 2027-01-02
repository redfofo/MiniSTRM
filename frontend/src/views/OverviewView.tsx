import { lazy, Suspense, useEffect, useState } from 'react';
import { Link } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { AnimatePresence } from 'motion/react';
import * as m from 'motion/react-m';
import { ArrowRight, Clock, Cloud, Cpu, Database, Film, HardDrive, MemoryStick, Play, Server, Trash2, Upload, Users, Zap } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Progress } from '@/components/ui/progress';
import { Spinner } from '@/components/ui/spinner';
import { cn } from '@/lib/utils';
import {
  api,
  formatBytes,
  formatCompactTime,
  formatDuration,
  formatTime,
  syncModeParts,
  syncStatusLabel,
} from '../api';
import { queryClient } from '../query';
import { useStatsHistory } from '../lib/stats-history';
import {
  PlaybackSessionCard,
  StrmProgressCard,
  UploadProgressCard,
  useActivity,
} from '../components/ActivityCards';
import { AuthStrategyBadge, CredentialStatusBadge } from '../components/AccountAuthBadges';
import { EmptyState, LinesSkeleton, Section, StatePanel } from '../components/common';
import { Skeleton } from '@/components/ui/skeleton';
import { NumberTicker } from '../components/NumberTicker';
import { RecordRow, SyncSummaryMetrics } from '../components/RecordRow';

const ResourceTrendChart = lazy(() =>
  import('../components/OverviewCharts').then((mod) => ({ default: mod.ResourceTrendChart })),
);
const BreakdownDonutCard = lazy(() =>
  import('../components/OverviewCharts').then((mod) => ({ default: mod.BreakdownDonutCard })),
);

function UsageBar({ percent }: { percent: number }) {
  const pct = Math.max(0, Math.min(100, percent));
  const tone = pct >= 90 ? 'bg-destructive' : pct >= 75 ? 'bg-amber-500' : 'bg-brand';
  return <Progress value={pct} className="h-1.5" indicatorClassName={tone} />;
}

function formatUptime(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (d > 0) return `${d}天 ${h}小时`;
  if (h > 0) return `${h}小时 ${m}分`;
  if (m > 0) return `${m}分钟`;
  return `${s}秒`;
}

export default function OverviewView() {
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
  const samples = useStatsHistory((state) => state.samples);
  const recordSample = useStatsHistory((state) => state.record);

  useEffect(() => {
    if (!stats.data) return;
    const cpu = stats.data.cpu_percent ?? 0;
    const mem = stats.data.memory.host_total > 0 ? stats.data.memory.percent : null;
    recordSample(cpu, mem, stats.dataUpdatedAt || Date.now());
  }, [stats.data, stats.dataUpdatedAt, recordSample]);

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

  if (bootstrap.isLoading) {
    return <LinesSkeleton rows={6} />;
  }

  if (bootstrap.isError || !bootstrap.data) {
    return (
      <StatePanel message={bootstrap.error instanceof Error ? bootstrap.error.message : '加载概览失败'}>
        <Button variant="outline" size="sm" onClick={() => void bootstrap.refetch()}>
          重试
        </Button>
      </StatePanel>
    );
  }

  const data = bootstrap.data;
  const st = stats.data;
  const mainAccount = data.accounts.find((a) => a.role === 'main');
  const mainHealth = mainAccount ? accountHealth.data?.items.find((h) => h.id === mainAccount.id) : undefined;
  const subCount = data.accounts.filter((a) => a.role === 'sub').length;
  const lastRun = data.status.last_run?.run_id ? data.status.last_run : data.runs[0];
  const counts = emby.data?.item_counts;
  const sessions = activity.data?.sessions ?? [];
  const uploads = activity.data?.uploads ?? [];
  const syncRunning = Boolean(activity.data?.sync?.running || data.status.running);
  const syncStatus = activity.data?.sync?.status;
  const hasLiveActivity = sessions.length > 0 || syncRunning || uploads.length > 0;
  const movieCount = counts?.MovieCount ?? 0;
  const seriesCount = counts?.SeriesCount ?? 0;
  const episodeCount = counts?.EpisodeCount ?? 0;
  const libraryTotal = movieCount + seriesCount + episodeCount;
  const uploadStats = st?.upload_stats;
  const totalRapid = uploadStats?.total_rapid ?? 0;
  const totalUpload = uploadStats?.total_upload ?? 0;
  const uploadTotal = totalRapid + totalUpload;
  const rapidRate = uploadTotal > 0 ? Math.round((totalRapid / uploadTotal) * 100) : 0;

  return (
    <>
      <div className="grid grid-cols-2 gap-2.5 sm:gap-3 lg:grid-cols-4">
        <Card size="sm" className="col-span-2 gap-2 py-2.5 sm:col-span-1 sm:gap-3 sm:py-3">
          <CardHeader className="flex flex-row items-center justify-between gap-2 sm:grid sm:items-start sm:gap-1">
            <div className="flex min-w-0 items-center justify-between gap-1.5">
              <CardDescription className="flex shrink-0 items-center gap-1.5 text-xs sm:text-sm">
                <Cloud className="size-3.5 sm:size-4" />
                115 网盘
              </CardDescription>
              {mainAccount && (
                <AuthStrategyBadge mode={mainAccount.auth_mode} className="hidden h-5 px-1.5 text-[10px] sm:inline-flex" />
              )}
            </div>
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
                <AuthStrategyBadge mode={mainAccount.auth_mode} className="h-5 px-1.5 text-[10px] sm:hidden" />
                <CredentialStatusBadge
                  label="Cookie"
                  configured={mainAccount.has_cookie}
                  status={mainHealth?.cookie_status}
                  loading={accountHealth.isLoading || accountHealth.isFetching}
                  message={mainHealth?.cookie_message}
                  className="h-5 gap-1 px-1.5 text-[11px]"
                />
                <CredentialStatusBadge
                  label="OpenAPI"
                  configured={mainAccount.has_open}
                  status={mainHealth?.open_status}
                  loading={accountHealth.isLoading || accountHealth.isFetching}
                  message={mainHealth?.open_message}
                  className="h-5 gap-1 px-1.5 text-[11px]"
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
            <CardTitle className="text-base tabular-nums sm:text-lg">
              <NumberTicker value={sessions.length} /> 会话
            </CardTitle>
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
            <CardTitle className="text-base tabular-nums sm:text-lg">
              <NumberTicker value={st?.counts.media_files ?? data.media.length} />
            </CardTitle>
          </CardHeader>
          <CardContent>
            <p className="truncate text-xs text-muted-foreground">
              {lastRun ? `新增 ${lastRun.created} · 更新 ${lastRun.updated}` : data.settings.strm_dir}
            </p>
          </CardContent>
        </Card>
      </div>

      <AnimatePresence initial={false}>
        {hasLiveActivity && (
          <m.div
            key="overview-live-wrapper"
            initial={{ opacity: 0, y: 8 }}
            animate={{ opacity: 1, y: 0 }}
            exit={{ opacity: 0, y: -6 }}
            transition={{ duration: 0.22, ease: [0.22, 1, 0.36, 1] }}
          >
            <Section id="overview-live" title="实时动态">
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
                    <AnimatePresence initial={false}>
                      {sessions.map((s) => (
                        <m.div
                          key={s.id}
                          layout
                          initial={{ opacity: 0, scale: 0.98 }}
                          animate={{ opacity: 1, scale: 1 }}
                          exit={{ opacity: 0, scale: 0.98 }}
                          transition={{ duration: 0.2 }}
                          className="h-full"
                        >
                          <PlaybackSessionCard session={s} />
                        </m.div>
                      ))}
                    </AnimatePresence>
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
                    <AnimatePresence initial={false}>
                      {uploads.map((u) => (
                        <m.div
                          key={u.key}
                          layout
                          initial={{ opacity: 0, scale: 0.98 }}
                          animate={{ opacity: 1, scale: 1 }}
                          exit={{ opacity: 0, scale: 0.98 }}
                          transition={{ duration: 0.2 }}
                          className="h-full"
                        >
                          <UploadProgressCard upload={u} />
                        </m.div>
                      ))}
                    </AnimatePresence>
                  </div>
                </div>
              )}
            </Section>
          </m.div>
        )}
      </AnimatePresence>

      <div className="grid gap-3 sm:gap-4 lg:grid-cols-2">
        <Section id="overview-runtime" title="服务器资源">
          {!st ? (
            <LinesSkeleton rows={2} />
          ) : (
            <div className="flex flex-col gap-2.5 sm:gap-3">
              <div className="rounded-lg border p-2.5 sm:p-3">
                <div className="mb-1.5 flex items-center justify-between gap-2 text-xs">
                  <span className="flex items-center gap-1.5 font-medium">
                    <Cpu className="size-3.5 text-muted-foreground" />
                    CPU 占用
                  </span>
                  <span className="font-mono text-muted-foreground tabular-nums">
                    {(st.cpu_percent ?? 0).toFixed(1)}% · {st.cpu_cores} 核
                  </span>
                </div>
                <UsageBar percent={st.cpu_percent ?? 0} />
              </div>

              <div className="rounded-lg border p-2.5 sm:p-3">
                <div className="mb-1.5 flex items-center justify-between gap-2 text-xs">
                  <span className="flex items-center gap-1.5 font-medium">
                    <MemoryStick className="size-3.5 text-muted-foreground" />
                    {st.memory.host_total > 0 ? '宿主机内存' : '内存占用'}
                  </span>
                  <span className="font-mono text-muted-foreground tabular-nums">
                    {st.memory.host_total > 0
                      ? `${st.memory.percent.toFixed(1)}% · ${formatBytes(st.memory.host_used)} / ${formatBytes(st.memory.host_total)}`
                      : formatBytes(st.memory.go_rss || st.memory.go_sys || st.memory.go_alloc)}
                  </span>
                </div>
                {st.memory.host_total > 0 && <UsageBar percent={st.memory.percent} />}
                <p className="mt-1.5 font-mono text-[11px] text-muted-foreground tabular-nums">
                  进程 {formatBytes(st.memory.go_rss || st.memory.go_sys || st.memory.go_alloc)} · 堆 {formatBytes(st.memory.go_alloc)} · 预留 {formatBytes(st.memory.go_sys)}
                </p>
              </div>

              {(() => {
                const seen = new Set<string>();
                const disks = (st.disks ?? []).filter((d) => {
                  const key = `${d.total}:${d.used}`;
                  if (seen.has(key)) return false;
                  seen.add(key);
                  return true;
                });
                if (!disks.length) return null;
                return (
                  <div className="flex flex-col gap-2.5 rounded-lg border p-2.5 sm:p-3">
                    {disks.slice(0, 3).map((d) => (
                      <div key={d.path} className="flex flex-col gap-1.5">
                        <div className="flex items-center justify-between gap-2 text-xs">
                          <span className="flex min-w-0 items-center gap-1.5 font-medium">
                            <HardDrive className="size-3.5 shrink-0 text-muted-foreground" />
                            <span className="truncate font-mono">{d.path}</span>
                          </span>
                          <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular-nums">
                            {d.percent.toFixed(1)}% · 可用 {formatBytes(d.available)}
                          </span>
                        </div>
                        <UsageBar percent={d.percent} />
                      </div>
                    ))}
                  </div>
                );
              })()}

              <div className="grid grid-cols-3 gap-2 rounded-lg border bg-muted/30 p-3 text-center">
                <div>
                  <div className="flex items-center justify-center gap-1 text-[11px] text-muted-foreground">
                    <Clock className="size-3" />
                    运行时长
                  </div>
                  <div className="mt-0.5 font-mono text-xs font-semibold tabular-nums sm:text-sm">
                    {formatUptime(st.uptime_seconds)}
                  </div>
                </div>
                <div>
                  <div className="text-[11px] text-muted-foreground">协程数</div>
                  <div className="mt-0.5 font-mono text-xs font-semibold tabular-nums sm:text-sm">
                    {st.goroutines}
                  </div>
                </div>
                <div>
                  <div className="text-[11px] text-muted-foreground">运行环境</div>
                  <div className="mt-0.5 truncate font-mono text-xs font-semibold tabular-nums sm:text-sm">
                    {st.os}/{st.arch}
                  </div>
                </div>
              </div>
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                <span>启用账号：{st.counts.accounts}</span>
                <span className="font-mono">{st.go_version}</span>
              </div>

              {samples.length > 0 && (
                <Suspense fallback={<Skeleton className="h-[186px] w-full rounded-lg" />}>
                  <ResourceTrendChart samples={samples} showMemory={st.memory.host_total > 0} />
                </Suspense>
              )}
            </div>
          )}
        </Section>

        <Section
          id="overview-data"
          className="@container"
          title="服务与媒体库统计"
          action={
            <Button variant="ghost" size="sm" disabled={clearingCache} onClick={() => void clearCaches()}>
              {clearingCache ? <Spinner /> : <Trash2 />}
              清空缓存
            </Button>
          }
        >
          <div className="grid grid-cols-2 gap-2 @min-[23rem]:grid-cols-3 sm:gap-3">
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
              <div className="flex items-center gap-1 text-xs text-muted-foreground">
                <Users className="size-3" /> Emby 用户
              </div>
              <div className="mt-1 text-base font-semibold tabular-nums sm:text-lg">{emby.data?.user_count ?? '—'}</div>
            </div>
          </div>

          <div className="@container grid grid-cols-3 gap-2 rounded-lg border bg-muted/30 p-2.5 text-center tabular-nums sm:p-3">
            {[
              {
                label: '今日秒传',
                icon: <Zap className="size-3 text-amber-500" />,
                today: uploadStats?.today_rapid,
                todayBytes: uploadStats?.today_rapid_bytes,
                total: totalRapid,
                totalBytes: uploadStats?.total_rapid_bytes,
              },
              {
                label: '今日上传',
                icon: <Upload className="size-3 text-sky-500" />,
                today: uploadStats?.today_upload,
                todayBytes: uploadStats?.today_upload_bytes,
                total: totalUpload,
                totalBytes: uploadStats?.total_upload_bytes,
              },
              {
                label: '今日合计',
                date: uploadStats?.date,
                today: uploadStats?.today_total,
                todayBytes: uploadStats?.today_total_bytes,
                total: uploadStats?.total_completed,
                totalBytes: uploadStats?.total_completed_bytes,
              },
            ].map((stat) => (
              <div key={stat.label} className="min-w-0 space-y-1 text-[11px] text-muted-foreground">
                <div className="flex items-center justify-center gap-1">
                  {stat.icon}
                  {stat.label}
                  {stat.date && <span className="hidden @min-[19rem]:inline">({stat.date.slice(5)})</span>}
                </div>
                <div className="flex flex-col items-center justify-center gap-x-1.5 @min-[28rem]:flex-row @min-[28rem]:flex-wrap">
                  <NumberTicker className="font-mono text-sm font-semibold text-foreground" value={stat.today ?? 0} />
                  <span>{stat.todayBytes == null ? '—' : formatBytes(stat.todayBytes)}</span>
                </div>
                <div className="flex flex-col justify-center gap-x-1.5 border-t pt-1 @min-[28rem]:flex-row @min-[28rem]:flex-wrap">
                  <span>累计 {stat.total ?? 0}</span>
                  <span>{stat.totalBytes == null ? '—' : formatBytes(stat.totalBytes)}</span>
                </div>
              </div>
            ))}
          </div>

          <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,13rem),1fr))] gap-2.5 sm:gap-3">
            <Suspense fallback={<Skeleton className="h-[138px] w-full rounded-lg" />}>
              <BreakdownDonutCard
                title="Emby 媒体库构成"
                centerValue={libraryTotal > 0 ? String(libraryTotal) : '—'}
                centerLabel="总条目"
                slices={[
                  { name: '电影', value: movieCount, colorKey: 'chart-1' },
                  { name: '剧集', value: seriesCount, colorKey: 'chart-2' },
                  { name: '单集', value: episodeCount, colorKey: 'chart-3' },
                ]}
              />
            </Suspense>
            <Suspense fallback={<Skeleton className="h-[138px] w-full rounded-lg" />}>
              <BreakdownDonutCard
                title="累计上传方式"
                centerValue={uploadTotal > 0 ? `${rapidRate}%` : '—'}
                centerLabel="秒传率"
                slices={[
                  { name: '秒传', value: totalRapid, bytes: uploadStats?.total_rapid_bytes, colorKey: 'chart-4' },
                  { name: '普通上传', value: totalUpload, bytes: uploadStats?.total_upload_bytes, colorKey: 'chart-2' },
                ]}
              />
            </Suspense>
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
            <EmptyState
              description={
                syncStatus?.last_checked_at
                  ? `暂无变动记录 · 上次检查 ${formatTime(syncStatus.last_checked_at)}`
                  : '暂无同步记录。'
              }
            />
          ) : (
            <div className="flex flex-col gap-2">
              {data.runs.slice(0, 5).map((run, idx) => {
                const mode = syncModeParts(run.mode);
                return (
                  <RecordRow
                    key={run.id || run.run_id || idx}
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
                  />
                );
              })}
              {syncStatus?.last_checked_at && (
                <p className="text-right text-[11px] text-muted-foreground tabular-nums">
                  上次增量检查 {formatTime(syncStatus.last_checked_at)}
                </p>
              )}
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
                <RecordRow
                  key={`${item.account_id}-${item.file_id}`}
                  title={
                    <span className="min-w-0 truncate" title={item.source_name}>
                      {item.source_name}
                    </span>
                  }
                  detail={
                    <div className="truncate font-mono text-[11px]" title={item.remote_path}>
                      {item.remote_path}
                    </div>
                  }
                  aside={<span>{formatBytes(item.size)}</span>}
                />
              ))}
            </div>
          )}
        </Section>
      </div>
    </>
  );
}
