import type { ReactNode } from 'react';
import { CircleAlert, HelpCircle, Info, TriangleAlert } from 'lucide-react';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Empty, EmptyContent, EmptyDescription, EmptyHeader } from '@/components/ui/empty';
import { Skeleton } from '@/components/ui/skeleton';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { cn } from '@/lib/utils';

/** Compact hover-only question-mark tooltip to keep forms uncluttered. */
export function InfoTip({ content, className }: { content: ReactNode; className?: string }) {
  return (
    <Tooltip delayDuration={120}>
      <TooltipTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          size="icon-xs"
          tabIndex={-1}
          aria-label="说明"
          className={cn(
            'size-4 shrink-0 rounded-full text-muted-foreground hover:text-foreground',
            className,
          )}
        >
          <HelpCircle className="size-3.5" />
        </Button>
      </TooltipTrigger>
      <TooltipContent side="top" className="max-w-xs text-xs leading-relaxed">
        {content}
      </TooltipContent>
    </Tooltip>
  );
}

export function PageHeading({
  id,
  title,
  description,
  children,
  className,
}: {
  id?: string;
  title: ReactNode;
  description?: ReactNode;
  children?: ReactNode;
  className?: string;
}) {
  return (
    <div className={cn('flex flex-wrap items-end justify-between gap-3', className)}>
      <div className="min-w-0">
        <h1 id={id} className="text-xl font-semibold tracking-tight">
          {title}
        </h1>
        {description && <p className="text-sm text-muted-foreground">{description}</p>}
      </div>
      {children && <div className="flex w-full flex-wrap items-center gap-2 sm:w-auto">{children}</div>}
    </div>
  );
}

export function Section({
  id,
  title,
  description,
  tip,
  action,
  children,
  className,
  busy,
}: {
  id: string;
  title: string;
  description?: ReactNode;
  tip?: ReactNode;
  action?: ReactNode;
  children?: ReactNode;
  className?: string;
  busy?: boolean;
}) {
  return (
    <Card role="region" aria-labelledby={id} aria-busy={busy || undefined} className={className}>
      <CardHeader>
        <CardTitle id={id} role="heading" aria-level={2} className="flex items-center gap-1.5">
          <span>{title}</span>
          {tip && <InfoTip content={tip} />}
        </CardTitle>
        {description && <CardDescription>{description}</CardDescription>}
        {action && <CardAction>{action}</CardAction>}
      </CardHeader>
      {children && <CardContent className="flex flex-col gap-3">{children}</CardContent>}
    </Card>
  );
}

export function SettingRow({
  label,
  help,
  tip,
  children,
}: {
  label: ReactNode;
  help?: ReactNode;
  tip?: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border p-3">
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5 text-sm font-medium">
          <span>{label}</span>
          {tip && <InfoTip content={tip} />}
        </div>
        {help && <p className="text-xs text-muted-foreground [overflow-wrap:anywhere]">{help}</p>}
      </div>
      <div className="shrink-0">{children}</div>
    </div>
  );
}

const noticeIcons = { error: CircleAlert, warning: TriangleAlert, info: Info };

export function Notice({
  tone = 'error',
  title,
  children,
  className,
  id,
}: {
  tone?: 'error' | 'warning' | 'info';
  title: ReactNode;
  children?: ReactNode;
  className?: string;
  id?: string;
}) {
  const Icon = noticeIcons[tone];
  return (
    <Alert
      id={id}
      role={tone === 'error' ? 'alert' : 'status'}
      variant={tone === 'error' ? 'destructive' : 'default'}
      className={cn(
        '[overflow-wrap:anywhere]',
        tone === 'warning' && 'border-warning/40 text-warning',
        tone === 'info' && 'text-muted-foreground',
        className,
      )}
    >
      <Icon />
      <AlertTitle className="font-normal whitespace-pre-line">{title}</AlertTitle>
      {children && <AlertDescription className="mt-1 flex flex-wrap items-center gap-3">{children}</AlertDescription>}
    </Alert>
  );
}

export function StatePanel({ message, children }: { message: string; children?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-center gap-3" role="alert">
      <Notice title={message} className="w-full" />
      {children}
    </div>
  );
}

export function EmptyState({ description, children }: { description: ReactNode; children?: ReactNode }) {
  return (
    <Empty className="border py-12">
      <EmptyHeader>
        <EmptyDescription>{description}</EmptyDescription>
      </EmptyHeader>
      {children && <EmptyContent>{children}</EmptyContent>}
    </Empty>
  );
}

export function LinesSkeleton({ rows = 4 }: { rows?: number }) {
  return (
    <div className="flex flex-col gap-3 py-2" aria-hidden="true">
      <Skeleton className="h-4 w-2/5" />
      {Array.from({ length: rows }, (_, index) => (
        <Skeleton key={index} className={cn('h-4', index === rows - 1 ? 'w-3/5' : 'w-full')} />
      ))}
    </div>
  );
}

export function FieldError({ id, children }: { id: string; children: ReactNode }) {
  return (
    <p id={id} className="text-sm text-destructive" role="alert">
      {children}
    </p>
  );
}
