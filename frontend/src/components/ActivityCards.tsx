import { Fragment, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import * as m from 'motion/react-m';
import {
  CheckCircle2,
  Cloud,
  CloudUpload,
  FileCode2,
  Film,
  Home,
  Pause,
  Play,
  RefreshCw,
  ShieldCheck,
  Wifi,
  Zap,
  AlertCircle,
} from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card } from '@/components/ui/card';
import { Progress } from '@/components/ui/progress';
import { cn } from '@/lib/utils';
import {
  api,
  formatBitrate,
  formatBytes,
  formatDuration,
  type ActiveSession,
  type ActiveUpload,
  type ActivitySnapshot,
  type SyncRunResult,
} from '../api';
import { EmptyState } from './common';

export function useActivity(enabled = true) {
  return useQuery<ActivitySnapshot>({
    queryKey: ['activity'],
    queryFn: api.activity,
    enabled,
    refetchInterval: (query) => {
      const data = query.state.data;
      if (!data) return 3000;
      const hasTask = data.sync?.running || (data.uploads?.some((u) => u.phase !== 'completed' && u.phase !== 'failed') ?? false);
      if (hasTask) return 1000;
      if ((data.sessions?.length ?? 0) > 0) return 3000;
      return 5000;
    },
  });
}

function CardRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="grid grid-cols-[44px_minmax(0,1fr)] items-center gap-2 text-xs">
      <span className="text-muted-foreground">{label}</span>
      <div className="min-w-0 truncate text-foreground/90">{children}</div>
    </div>
  );
}

function ProgressFooter({
  left,
  right,
  percent,
  indeterminate,
  tone = 'accent',
}: {
  left: React.ReactNode;
  right: React.ReactNode;
  percent?: number;
  indeterminate?: boolean;
  tone?: 'accent' | 'success' | 'danger' | 'warning';
}) {
  const barColor =
    tone === 'success'
      ? 'bg-emerald-500'
      : tone === 'danger'
        ? 'bg-destructive'
        : tone === 'warning'
          ? 'bg-amber-500'
          : 'bg-brand';
  const pct = Math.max(0, Math.min(100, percent ?? 0));

  return (
    <div className="relative z-10 mt-3 border-t border-border/70 pt-2.5">
      <div className="mb-2 flex items-center justify-between gap-2 text-xs text-muted-foreground">
        <span className="flex min-w-0 items-center gap-1.5 truncate">{left}</span>
        <span className="shrink-0 font-mono text-[11px] tabular-nums">{right}</span>
      </div>
      <Progress value={indeterminate ? undefined : pct} className="h-1" indicatorClassName={barColor}>
        {indeterminate ? (
          <m.div
            className={cn('absolute inset-y-0 w-1/3 rounded-full', barColor)}
            initial={{ x: '-100%' }}
            animate={{ x: '320%' }}
            transition={{ repeat: Infinity, duration: 1.5, ease: 'easeInOut' }}
          />
        ) : undefined}
      </Progress>
    </div>
  );
}

const transferLabels = {
  cdn_redirect: 'CDN 直连',
  ministrm_proxy: 'MiniSTRM 中转',
  emby_transcode: 'Emby 转码',
  emby: '本地文件',
  proxy_only: '反代接入（未捕获流请求）',
  direct_origin: 'Emby 源端口',
  pending: '待确认',
};

const transferTips: Partial<Record<keyof typeof transferLabels, string>> = {
  proxy_only: '已在反代端口收到该会话的播放或进度请求，但未捕获到起播时的视频请求。',
  direct_origin: '未在反代端口观测到该会话的任何播放、进度或视频请求。',
  pending: '服务刚启动，等待下一次播放请求确认传输路径。',
};

export function PlaybackSessionCard({ session }: { session: ActiveSession }) {
  const [failedPosterURL, setFailedPosterURL] = useState('');
  const [failedBackdropURL, setFailedBackdropURL] = useState('');
  const [failedAvatarURL, setFailedAvatarURL] = useState('');
  const fileName = session.media_path ? session.media_path.split(/[/\\]/).pop() || session.media_path : '';
  const playLabel =
    session.play_method === 'Transcode'
      ? '转码播放'
      : session.play_method === 'DirectStream'
        ? '直接串流'
        : '直接播放';
  const transferMode = session.transfer_mode ?? (session.is_strm ? 'direct_origin' : 'emby');
  const videoParts = [session.video_resolution, session.video_codec ? `(${session.video_codec})` : ''].filter(Boolean).join(' ');
  const audioParts = [session.audio_language, [session.audio_codec, session.audio_channels].filter(Boolean).join(' ')]
    .filter(Boolean)
    .join(' ');
  const avatarURL = session.user_id ? api.embyUserAvatarURL(session.user_id, session.user_avatar_tag) : '';
  const showAvatar = Boolean(avatarURL && failedAvatarURL !== avatarURL);
  const metaSegments: React.ReactNode[] = [];
  if (session.client) metaSegments.push(session.client);
  if (session.device_name) metaSegments.push(session.device_name);
  if (session.user_name) {
    metaSegments.push(
      <span className="inline">
        {showAvatar && (
          <img
            src={avatarURL}
            alt=""
            aria-hidden="true"
            decoding="async"
            className="mr-1 inline-block size-4 -translate-y-px rounded-full object-cover align-middle ring-1 ring-border/60"
            onError={() => setFailedAvatarURL(avatarURL)}
          />
        )}
        {session.user_name}
      </span>,
    );
  }
  if (session.remote_ip) metaSegments.push(session.remote_ip);
  const bitrateLabel = formatBitrate(session.bitrate);
  if (bitrateLabel) metaSegments.push(bitrateLabel);

  const backdropURL =
    session.backdrop_item_id && session.backdrop_tag
      ? api.embyPosterURL(session.backdrop_item_id, session.backdrop_tag, session.backdrop_type)
      : '';
  const hasBackdrop = Boolean(backdropURL && failedBackdropURL !== backdropURL);
  const posterURL = session.has_poster
    ? api.embyPosterURL(session.poster_item_id || session.item_id, session.poster_tag)
    : '';
  const showPoster = Boolean(posterURL && failedPosterURL !== posterURL);

  return (
    <Card className="relative h-full min-w-0 justify-between gap-0 p-3 sm:p-4">
      {hasBackdrop && (
        <div aria-hidden="true" className="pointer-events-none absolute inset-0 overflow-hidden">
          <img
            src={backdropURL}
            alt=""
            decoding="async"
            className="size-full scale-105 transform-gpu object-cover object-center blur-[2px] opacity-85 dark:opacity-75"
            onError={() => setFailedBackdropURL(backdropURL)}
          />
          <div className="absolute inset-0 bg-gradient-to-r from-card/85 via-card/68 to-card/40 dark:from-card/85 dark:via-card/68 dark:to-card/38" />
        </div>
      )}

      <div className="relative z-10 flex gap-3 sm:gap-3.5">
        <div className="relative flex aspect-[2/3] w-16 shrink-0 self-start items-center justify-center overflow-hidden rounded-lg border bg-muted shadow-sm sm:w-20">
          {showPoster ? (
            <img
              src={posterURL}
              alt={session.title}
              className="size-full object-cover"
              onError={() => setFailedPosterURL(posterURL)}
            />
          ) : (
            <Film className="size-8 text-muted-foreground/60" />
          )}
        </div>

        <div className="flex min-w-0 flex-1 flex-col gap-1.5">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <h3 className="truncate text-base font-semibold leading-tight">{session.title}</h3>
              {session.subtitle && <p className="mt-0.5 truncate text-xs text-muted-foreground">{session.subtitle}</p>}
            </div>
            <Badge variant="outline" className="shrink-0 gap-1 bg-background/60 font-normal backdrop-blur-xs">
              {session.is_local ? <Home className="size-3" /> : <Wifi className="size-3" />}
              {session.is_local ? '在家' : '外网'}
            </Badge>
          </div>

          {metaSegments.length > 0 && (
            <p className="truncate text-xs leading-5 text-muted-foreground">
              {metaSegments.map((seg, idx) => (
                <Fragment key={idx}>
                  {idx > 0 && ' · '}
                  {seg}
                </Fragment>
              ))}
            </p>
          )}

          <div className="mt-1 flex flex-col gap-1">
            <CardRow label="版本">
              <span className="inline-flex max-w-full items-center gap-1.5">
                {session.is_strm && (
                  <Badge variant="secondary" className="h-4 shrink-0 gap-0.5 px-1.5 text-[10px] font-medium text-sky-600 dark:text-sky-400">
                    <Cloud className="size-2.5" /> STRM
                  </Badge>
                )}
                <span className="truncate font-mono text-[11px] text-muted-foreground">{fileName || session.container || '—'}</span>
              </span>
            </CardRow>
            <CardRow label="传输">
              <span title={transferTips[transferMode]}>
                {transferLabels[transferMode]}
              </span>
            </CardRow>
            <CardRow label="视频">{[videoParts, playLabel].filter(Boolean).join(' · ') || playLabel}</CardRow>
            <CardRow label="音频">{[audioParts, playLabel].filter(Boolean).join(' · ') || '—'}</CardRow>
          </div>
        </div>
      </div>

      <ProgressFooter
        left={
          <>
            {session.is_paused ? <Pause className="size-3.5 text-amber-500" /> : <Play className="size-3.5 text-brand" />}
            <span>{session.is_paused ? '已暂停' : '播放中'}</span>
          </>
        }
        right={`${formatDuration(session.position_seconds)} / ${formatDuration(session.duration_seconds)}`}
        percent={session.percent}
        tone={session.is_paused ? 'warning' : 'accent'}
      />
    </Card>
  );
}

export function StrmProgressCard({ running, status }: { running: boolean; status: SyncRunResult }) {
  const isDone = !running && status.status === 'completed';
  const isFail = !running && status.status === 'failed';
  const title = status.rule_name || (status.mode?.startsWith('strm:') ? `STRM 生成 (${status.remote_path || status.mode.slice(5)})` : `同步任务 (${status.mode})`);
  const phaseLabel = running
    ? status.phase === 'scanning'
      ? '正在扫描 115 目录…'
      : '正在生成 STRM…'
    : isFail
      ? '执行失败'
      : '已完成';

  return (
    <Card className="min-w-0 justify-between gap-0 p-3 sm:p-4">
      <div className="flex gap-3 sm:gap-3.5">
        <div className="flex aspect-[2/3] w-16 shrink-0 self-start flex-col items-center justify-center gap-1 rounded-lg border bg-muted/60 sm:w-20">
          <FileCode2 className={cn('size-7', isFail ? 'text-destructive' : isDone ? 'text-emerald-500' : 'text-brand')} />
          <span className="text-[10px] font-medium text-muted-foreground">STRM</span>
        </div>

        <div className="flex min-w-0 flex-1 flex-col gap-1.5">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <h3 className="truncate text-base font-semibold leading-tight">{title}</h3>
              <p className="mt-0.5 truncate font-mono text-xs text-muted-foreground">
                115:{status.remote_path || '/'} → {status.local_dir || '/strm'}
              </p>
            </div>
            <Badge
              variant={isFail ? 'destructive' : isDone ? 'secondary' : 'outline'}
              className="shrink-0 gap-1 font-normal"
            >
              {running ? <RefreshCw className="size-3 animate-spin" /> : isFail ? <AlertCircle className="size-3" /> : <CheckCircle2 className="size-3 text-emerald-500" />}
              {running ? '生成中' : isFail ? '失败' : '完成'}
            </Badge>
          </div>

          <div className="mt-1 flex flex-col gap-1">
            <CardRow label="当前">
              <span className="font-mono text-[11px]">{status.current_file || (running ? '正在枚举云端目录…' : '—')}</span>
            </CardRow>
            <CardRow label="统计">
              扫描 {status.scanned} · 新增 <span className="text-emerald-600 dark:text-emerald-400">{status.created}</span> · 更新 {status.updated} · 跳过 {status.skipped}
              {(status.subtitles ?? 0) > 0 && (
                <> · 字幕 <span className="text-emerald-600 dark:text-emerald-400">{status.subtitles}</span></>
              )}
              {status.failed > 0 && <span className="text-destructive"> · 失败 {status.failed}</span>}
            </CardRow>
            <CardRow label="速率">
              {status.rate_per_min && status.rate_per_min > 0 ? `${status.rate_per_min.toFixed(0)} 个/分钟` : running ? '计算中…' : '—'}
              {status.elapsed_seconds ? ` · 用时 ${formatDuration(status.elapsed_seconds)}` : ''}
            </CardRow>
            {status.message && (
              <CardRow label="提示">
                <span className={cn(isFail && 'text-destructive')}>{status.message}</span>
              </CardRow>
            )}
          </div>
        </div>
      </div>

      <ProgressFooter
        left={<span>{phaseLabel}</span>}
        right={`已扫 ${status.scanned} · 新增 ${status.created}${(status.subtitles ?? 0) > 0 ? ` · 字幕 ${status.subtitles}` : ''}${status.failed ? ` · 失败 ${status.failed}` : ''}`}
        indeterminate={running}
        percent={isDone || isFail ? 100 : 0}
        tone={isFail ? 'danger' : isDone ? 'success' : 'accent'}
      />
    </Card>
  );
}

const uploadPhaseMeta: Record<string, { label: string; badge: string; tone: 'accent' | 'success' | 'danger' | 'warning' }> = {
  hashing: { label: '秒传校验中', badge: '校验中', tone: 'warning' },
  checking: { label: '比对云端秒传特征', badge: '检测中', tone: 'warning' },
  rapid_hit: { label: '秒传命中', badge: '秒传', tone: 'success' },
  uploading: { label: '分片上传中', badge: '上传中', tone: 'accent' },
  completing: { label: '合并云端分片', badge: '合并中', tone: 'accent' },
  strm: { label: '生成 STRM 中', badge: '收尾', tone: 'accent' },
  completed: { label: '已完成', badge: '完成', tone: 'success' },
  failed: { label: '失败', badge: '失败', tone: 'danger' },
};

export function UploadProgressCard({ upload }: { upload: ActiveUpload }) {
  const meta = uploadPhaseMeta[upload.phase] || { label: upload.phase, badge: upload.phase, tone: 'accent' as const };
  const isHashing = upload.phase === 'hashing' || upload.phase === 'checking';
  const isDone = upload.phase === 'completed';
  const isFail = upload.phase === 'failed';
  const indeterminate = upload.phase === 'checking' || upload.phase === 'completing' || upload.phase === 'strm';
  const speedText = upload.speed_bps > 0 ? `${formatBytes(upload.speed_bps)}/s` : '—';
  const rightText = upload.instant_hit && isDone
    ? '秒传命中 · 100%'
    : isFail
      ? '失败'
      : `${upload.percent.toFixed(1)}%${upload.speed_bps > 0 ? ` · ${speedText}` : ''}`;

  return (
    <Card className="min-w-0 justify-between gap-0 p-3 sm:p-4">
      <div className="flex gap-3 sm:gap-3.5">
        <div className="flex aspect-[2/3] w-16 shrink-0 self-start flex-col items-center justify-center gap-1 rounded-lg border bg-muted/60 sm:w-20">
          {upload.instant_hit ? (
            <Zap className="size-7 text-emerald-500" />
          ) : isHashing ? (
            <ShieldCheck className="size-7 text-amber-500" />
          ) : isFail ? (
            <AlertCircle className="size-7 text-destructive" />
          ) : isDone ? (
            <CheckCircle2 className="size-7 text-emerald-500" />
          ) : (
            <CloudUpload className="size-7 text-brand" />
          )}
          <span className="text-[10px] font-medium text-muted-foreground">{upload.instant_hit ? '秒传' : isHashing ? 'SHA1' : '上传'}</span>
        </div>

        <div className="flex min-w-0 flex-1 flex-col gap-1.5">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <h3 className="truncate text-base font-semibold leading-tight">{upload.file_name}</h3>
              <p className="mt-0.5 truncate font-mono text-xs text-muted-foreground">
                {upload.target_type === 'cd2' ? 'CD2' : '115'}:{upload.remote_path}
              </p>
            </div>
            <Badge variant={isFail ? 'destructive' : isDone || upload.instant_hit ? 'secondary' : 'outline'} className="shrink-0 font-normal">
              {upload.instant_hit && isDone ? '秒传完成' : meta.badge}
            </Badge>
          </div>

          <div className="mt-1 flex flex-col gap-1">
            <CardRow label="阶段">{meta.label}{upload.rule_name ? ` · ${upload.rule_name}` : ''}</CardRow>
            <CardRow label="进度">
              {formatBytes(upload.bytes_done)} / {formatBytes(upload.bytes_total)}
            </CardRow>
            <CardRow label="速率">
              {upload.instant_hit && isDone ? '秒传免传' : speedText}
              {upload.eta_seconds > 0 && !isDone && !isFail ? ` · 预计剩余 ${formatDuration(upload.eta_seconds)}` : ''}
            </CardRow>
            {upload.error && (
              <CardRow label="错误">
                <span className="text-destructive">{upload.error}</span>
              </CardRow>
            )}
          </div>
        </div>
      </div>

      <ProgressFooter
        left={<span>{meta.label}</span>}
        right={rightText}
        percent={upload.percent}
        indeterminate={indeterminate}
        tone={meta.tone}
      />
    </Card>
  );
}

export function LiveActivitySection({ compact = false }: { compact?: boolean }) {
  const activity = useActivity();
  const data = activity.data;
  const syncRunning = Boolean(data?.sync?.running);
  const syncStatus = data?.sync?.status;
  const uploads = data?.uploads ?? [];
  const sessions = data?.sessions ?? [];
  const total = (syncRunning ? 1 : 0) + uploads.length + sessions.length;

  if (compact && total === 0) return null;

  return (
    <section className="flex flex-col gap-3">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <h2 className="text-base font-semibold tracking-tight">实时动态</h2>
          <Badge variant="secondary" className="font-mono text-xs">{total}</Badge>
        </div>
        <Button variant="outline" size="sm" onClick={() => void activity.refetch()}>
          <RefreshCw className={cn(activity.isFetching && 'animate-spin')} />
          刷新
        </Button>
      </div>

      {total === 0 ? (
        <EmptyState description="当前没有正在播放的会话、STRM 生成或上传任务。" />
      ) : (
        <div className="flex flex-col gap-3">
          {syncRunning && syncStatus && <StrmProgressCard running={true} status={syncStatus} />}
          {uploads.length > 0 && (
            <div className={cn('grid gap-3', uploads.length >= 2 ? 'grid-cols-1 lg:grid-cols-2' : 'grid-cols-1')}>
              {uploads.map((u) => (
                <UploadProgressCard key={u.key} upload={u} />
              ))}
            </div>
          )}
          {sessions.length > 0 && (
            <div
              className={cn(
                'grid gap-3',
                sessions.length === 1
                  ? 'grid-cols-1'
                  : sessions.length === 2
                    ? 'grid-cols-1 lg:grid-cols-2'
                    : 'grid-cols-[repeat(auto-fit,minmax(340px,1fr))]',
              )}
            >
              {sessions.map((s) => (
                <PlaybackSessionCard key={s.id} session={s} />
              ))}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
