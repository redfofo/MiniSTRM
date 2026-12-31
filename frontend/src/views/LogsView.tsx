import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ArrowDown, Download, Pause, Play, Search, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group';
import { cn } from '@/lib/utils';
import { api, type LogEntry } from '../api';
import { EmptyState, Section } from '../components/common';

const levelColors: Record<string, string> = {
  ERROR: 'text-destructive',
  WARN: 'text-warning',
  INFO: 'text-foreground',
  DEBUG: 'text-muted-foreground',
};

function formatLogTime(raw?: string): string {
  if (!raw) return '--:--:--';
  const match = raw.match(/T(\d{2}:\d{2}:\d{2})(?:\.\d+)?([+-]\d{2}:\d{2})$/);
  if (match) return match[1];
  const d = new Date(raw);
  return !Number.isNaN(d.getTime()) ? d.toLocaleTimeString('zh-CN', { hour12: false }) : '--:--:--';
}

export default function LogsView() {
  const [entries, setEntries] = useState<LogEntry[]>([]);
  const [connected, setConnected] = useState(false);
  const [paused, setPaused] = useState(false);
  const [hideAccess, setHideAccess] = useState(false);
  const [level, setLevel] = useState('ALL');
  const [query, setQuery] = useState('');
  const [atBottom, setAtBottom] = useState(true);
  const scrollContainerRef = useRef<HTMLDivElement>(null);
  const endRef = useRef<HTMLDivElement>(null);
  const pausedRef = useRef(false);
  const stickToBottomRef = useRef(true);
  pausedRef.current = paused;

  const handleScroll = useCallback(() => {
    const el = scrollContainerRef.current;
    if (!el) return;
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 48;
    stickToBottomRef.current = nearBottom;
    setAtBottom((prev) => (prev === nearBottom ? prev : nearBottom));
  }, []);

  const scrollToBottom = useCallback(() => {
    stickToBottomRef.current = true;
    setAtBottom(true);
    endRef.current?.scrollIntoView({ behavior: 'auto' });
  }, []);

  useEffect(() => {
    const es = new EventSource('/api/logs/stream?tail=200', { withCredentials: true });
    es.onopen = () => setConnected(true);
    es.onerror = () => setConnected(false);
    es.onmessage = (ev) => {
      if (pausedRef.current) return;
      try {
        const entry = JSON.parse(ev.data) as LogEntry;
        setEntries((prev) => {
          if (prev.some((p) => p.id === entry.id)) return prev;
          const next = [...prev, entry];
          return next.length > 800 ? next.slice(next.length - 800) : next;
        });
      } catch {
        // ignore keep-alive or malformed lines
      }
    };
    return () => {
      es.close();
    };
  }, []);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return entries.filter((e) => {
      if (hideAccess && e.logger === 'ministrm.emby_access') return false;
      if (level !== 'ALL' && e.level.toUpperCase() !== level) return false;
      if (!q) return true;
      return `${e.message || ''} ${e.logger || ''}`.toLowerCase().includes(q);
    });
  }, [entries, hideAccess, level, query]);

  const lastEntryKey = filtered.length > 0 ? filtered[filtered.length - 1]?.id : '';

  useEffect(() => {
    // Track the latest entry id instead of entries.length so auto-scroll keeps working
    // after the buffer reaches its 800-item cap and trims old rows.
    if (!paused && stickToBottomRef.current && lastEntryKey !== '') {
      endRef.current?.scrollIntoView({ behavior: 'auto' });
    }
  }, [lastEntryKey, paused]);

  async function handleClear() {
    try {
      await api.clearLogs();
      setEntries([]);
      toast.success('实时日志缓冲已清空');
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清空失败');
    }
  }

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Badge variant={connected ? 'secondary' : 'outline'}>{connected ? '已连接' : '连接中…'}</Badge>
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => setPaused((p) => !p)}>
            {paused ? <Play /> : <Pause />}
            {paused ? '继续滚动' : '暂停'}
          </Button>
          <Button variant="outline" size="sm" asChild>
            <a href="/api/logs/download">
              <Download /> 诊断包
            </a>
          </Button>
          <Button variant="outline" size="sm" onClick={() => void handleClear()}>
            <Trash2 /> 清空
          </Button>
        </div>
      </div>

      <div className="flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center sm:gap-3">
        <div className="relative w-full min-w-0 flex-1 sm:min-w-52">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            placeholder="过滤日志内容或模块…"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            className="pl-8"
          />
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <ToggleGroup type="single" variant="outline" size="sm" value={level} onValueChange={(v) => v && setLevel(v)}>
            <ToggleGroupItem value="ALL">全部</ToggleGroupItem>
            <ToggleGroupItem value="INFO">INFO</ToggleGroupItem>
            <ToggleGroupItem value="WARN">WARN</ToggleGroupItem>
            <ToggleGroupItem value="ERROR">ERROR</ToggleGroupItem>
          </ToggleGroup>
          <Button
            type="button"
            variant={hideAccess ? 'secondary' : 'outline'}
            size="sm"
            onClick={() => setHideAccess((v) => !v)}
          >
            {hideAccess ? '已隐藏访问日志' : '隐藏访问日志'}
          </Button>
        </div>
      </div>

      <Section
        id="logs-stream"
        title={`日志输出（${filtered.length}）`}
        action={
          !atBottom && filtered.length > 0 ? (
            <Button variant="outline" size="sm" onClick={scrollToBottom}>
              <ArrowDown /> 回到底部
            </Button>
          ) : undefined
        }
      >
        {filtered.length === 0 ? (
          <EmptyState description="当前筛选条件下暂无日志。" />
        ) : (
          <div
            ref={scrollContainerRef}
            onScroll={handleScroll}
            className="h-[calc(100dvh-21rem)] min-h-72 overflow-auto rounded-lg border bg-muted/30 p-2 font-mono text-xs leading-relaxed sm:h-[64dvh] sm:p-3"
          >
            {filtered.map((entry) => {
              const timeText = formatLogTime(entry.time);
              const lvl = entry.level.toUpperCase();
              return (
                <div
                  key={entry.id}
                  className="flex flex-col gap-0.5 border-b border-border/50 px-1 py-1.5 last:border-b-0 xl:grid xl:grid-cols-[62px_46px_auto_minmax(0,1fr)] xl:items-baseline xl:gap-x-2.5 xl:gap-y-0 xl:py-1"
                >
                  <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] xl:contents xl:text-xs">
                    <span className="shrink-0 text-muted-foreground tabular-nums">{timeText}</span>
                    <span className={cn('shrink-0 font-semibold', levelColors[lvl] || 'text-foreground')}>
                      {lvl}
                    </span>
                    {entry.logger ? (
                      <span className="max-w-full truncate text-muted-foreground xl:max-w-[180px]" title={entry.logger}>
                        [{entry.logger.replace(/^ministrm\./, '')}]
                      </span>
                    ) : (
                      <span className="hidden xl:block" />
                    )}
                  </div>
                  <div className="min-w-0 whitespace-pre-wrap text-[11px] leading-5 text-foreground/95 [overflow-wrap:anywhere] sm:text-xs">
                    {entry.message}
                  </div>
                </div>
              );
            })}
            <div ref={endRef} />
          </div>
        )}
      </Section>
    </>
  );
}
