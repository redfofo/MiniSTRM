import type { ReactNode } from 'react';
import { cn } from '@/lib/utils';
import type { SyncRunResult } from '../api';

export function RecordRow({
  title,
  meta,
  detail,
  error,
  errorTone = 'error',
  aside,
  actions,
  className,
}: {
  title: ReactNode;
  meta?: ReactNode;
  detail?: ReactNode;
  error?: ReactNode;
  errorTone?: 'error' | 'warning';
  aside?: ReactNode;
  actions?: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={cn(
        'flex flex-col gap-2 rounded-lg border bg-card/50 p-3 transition-colors hover:bg-muted/20 sm:flex-row sm:items-start sm:justify-between sm:gap-4',
        className,
      )}
    >
      <div className="min-w-0 flex-1 space-y-1">
        <div className="flex flex-wrap items-center gap-1.5 text-sm font-medium">{title}</div>
        {meta && <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">{meta}</div>}
        {detail && <div className="min-w-0 space-y-0.5 text-xs text-muted-foreground">{detail}</div>}
        {error && (
          <div
            className={cn(
              'mt-1 rounded-md border px-2.5 py-1.5 text-xs [overflow-wrap:anywhere]',
              errorTone === 'error'
                ? 'border-destructive/20 bg-destructive/5 text-destructive'
                : 'border-amber-500/25 bg-amber-500/5 text-amber-700 dark:text-amber-300',
            )}
          >
            {error}
          </div>
        )}
      </div>
      {(aside || actions) && (
        <div className="flex shrink-0 items-center justify-between gap-2 sm:justify-end sm:pt-0.5">
          {aside && <div className="flex items-center gap-2 text-xs text-muted-foreground tabular-nums">{aside}</div>}
          {actions && <div className="flex shrink-0 items-center gap-1">{actions}</div>}
        </div>
      )}
    </div>
  );
}

export function SyncSummaryMetrics({
  run,
}: {
  run: Pick<SyncRunResult, 'scanned' | 'created' | 'updated' | 'skipped' | 'deleted' | 'subtitles' | 'failed'>;
}) {
  const items: Array<{ label: string; value: number; className?: string }> = [];
  if (run.scanned > 0) items.push({ label: '扫描', value: run.scanned });
  if (run.created > 0) items.push({ label: '新增', value: run.created, className: 'font-medium text-emerald-600 dark:text-emerald-400' });
  if (run.updated > 0) items.push({ label: '更新', value: run.updated, className: 'font-medium text-sky-600 dark:text-sky-400' });
  if ((run.deleted ?? 0) > 0) items.push({ label: '删除', value: run.deleted ?? 0 });
  if (run.skipped > 0) items.push({ label: '跳过', value: run.skipped });
  if ((run.subtitles ?? 0) > 0) items.push({ label: '字幕', value: run.subtitles ?? 0, className: 'text-emerald-600 dark:text-emerald-400' });
  if (run.failed > 0) items.push({ label: '失败', value: run.failed, className: 'font-medium text-destructive' });

  if (items.length === 0) {
    return <span>无变动</span>;
  }

  return (
    <>
      {items.map((item) => (
        <span key={item.label} className={cn('inline-flex items-center gap-1 tabular-nums', item.className)}>
          <span className="opacity-80">{item.label}</span>
          <span>{item.value}</span>
        </span>
      ))}
    </>
  );
}
