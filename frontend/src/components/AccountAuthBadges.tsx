import { Badge } from '@/components/ui/badge';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { cn } from '@/lib/utils';
import type { AccountCredentialStatus } from '../api';

export const strategyLabels: Record<string, string> = {
  auto: '跟随账号',
  cookie: '仅 Cookie',
  open: '仅 OpenAPI',
  cookie_first: 'Cookie 优先',
  open_first: 'OpenAPI 优先',
};

export function AuthStrategyBadge({ mode, className }: { mode: string; className?: string }) {
  return (
    <Badge
      variant="outline"
      className={cn(
        'border-sky-500/30 bg-sky-500/10 text-sky-700 dark:border-sky-400/30 dark:bg-sky-400/10 dark:text-sky-300',
        className,
      )}
    >
      {strategyLabels[mode] || mode}
    </Badge>
  );
}

const statusStyles: Record<
  AccountCredentialStatus | 'loading',
  { badge: string; dot: string; text: string }
> = {
  valid: {
    badge: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:border-emerald-400/30 dark:bg-emerald-400/10 dark:text-emerald-300',
    dot: 'bg-emerald-500 dark:bg-emerald-400',
    text: '有效',
  },
  invalid: {
    badge: 'border-destructive/35 bg-destructive/10 text-destructive dark:border-destructive/40 dark:bg-destructive/15',
    dot: 'bg-destructive',
    text: '失效或过期',
  },
  unknown: {
    badge: 'border-amber-500/35 bg-amber-500/10 text-amber-700 dark:border-amber-400/30 dark:bg-amber-400/10 dark:text-amber-300',
    dot: 'bg-amber-500 dark:bg-amber-400',
    text: '待确认',
  },
  unconfigured: {
    badge: 'border-border bg-muted/40 text-muted-foreground opacity-65',
    dot: 'bg-muted-foreground/50',
    text: '未配置',
  },
  loading: {
    badge: 'border-border bg-muted/30 text-muted-foreground',
    dot: 'animate-pulse bg-muted-foreground/60',
    text: '检测中',
  },
};

export function CredentialStatusBadge({
  label,
  configured,
  status,
  loading = false,
  message,
  className,
}: {
  label: string;
  configured: boolean;
  status?: AccountCredentialStatus;
  loading?: boolean;
  message?: string;
  className?: string;
}) {
  const effective: AccountCredentialStatus | 'loading' = !configured
    ? 'unconfigured'
    : status ?? (loading ? 'loading' : 'unknown');
  const style = statusStyles[effective];

  return (
    <Tooltip delayDuration={150}>
      <TooltipTrigger asChild>
        <Badge
          variant="outline"
          tabIndex={0}
          className={cn('cursor-default gap-1.5', style.badge, className)}
        >
          <span aria-hidden="true" className={cn('size-1.5 shrink-0 rounded-full', style.dot)} />
          <span>{label}</span>
          <span className="sr-only">：{style.text}</span>
        </Badge>
      </TooltipTrigger>
      <TooltipContent side="top" className="max-w-xs text-xs leading-relaxed">
        <div className="font-medium">
          {label}：{style.text}
        </div>
        {message && <div className="mt-0.5 break-all opacity-85">{message}</div>}
      </TooltipContent>
    </Tooltip>
  );
}
