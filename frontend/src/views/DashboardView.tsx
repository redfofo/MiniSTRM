import { RefreshCw } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import {
  PlaybackSessionCard,
  StrmProgressCard,
  UploadProgressCard,
  useActivity,
} from '../components/ActivityCards';
import { EmptyState, PageHeading } from '../components/common';

export default function DashboardView() {
  const activity = useActivity();
  const data = activity.data;
  const syncRunning = Boolean(data?.sync?.running);
  const syncStatus = data?.sync?.status;
  const uploads = data?.uploads ?? [];
  const sessions = data?.sessions ?? [];

  return (
    <>
      <PageHeading title="仪表盘">
        {sessions.length > 0 && <Badge variant="secondary">{sessions.length} 播放中</Badge>}
        {syncRunning && <Badge variant="outline">STRM 生成中</Badge>}
        {uploads.length > 0 && <Badge variant="outline">{uploads.length} 上传任务</Badge>}
        <Button variant="outline" size="sm" onClick={() => void activity.refetch()}>
          <RefreshCw className={cn(activity.isFetching && 'animate-spin')} />
          刷新
        </Button>
      </PageHeading>

      <section className="flex flex-col gap-3">
        <div className="flex items-center gap-2">
          <h2 className="text-base font-semibold tracking-tight">正在播放</h2>
          <Badge variant="secondary" className="font-mono text-xs">{sessions.length}</Badge>
        </div>
        {sessions.length === 0 ? (
          <EmptyState description="当前没有正在播放的 Emby 会话。" />
        ) : (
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
      </section>

      <section className="flex flex-col gap-3">
        <div className="flex items-center gap-2">
          <h2 className="text-base font-semibold tracking-tight">STRM 生成</h2>
          {syncRunning && <Badge variant="outline" className="text-xs">运行中</Badge>}
        </div>
        {syncRunning && syncStatus ? (
          <StrmProgressCard running={true} status={syncStatus} />
        ) : syncStatus?.run_id ? (
          <StrmProgressCard running={false} status={syncStatus} />
        ) : (
          <EmptyState description="暂无正在进行的 STRM 生成任务。" />
        )}
      </section>

      <section className="flex flex-col gap-3">
        <div className="flex items-center gap-2">
          <h2 className="text-base font-semibold tracking-tight">上传与秒传校验</h2>
          <Badge variant="secondary" className="font-mono text-xs">{uploads.length}</Badge>
        </div>
        {uploads.length === 0 ? (
          <EmptyState description="当前没有正在进行或刚完成的上传任务。" />
        ) : (
          <div className={cn('grid gap-3', uploads.length >= 2 ? 'grid-cols-1 lg:grid-cols-2' : 'grid-cols-1')}>
            {uploads.map((u) => (
              <UploadProgressCard key={u.key} upload={u} />
            ))}
          </div>
        )}
      </section>
    </>
  );
}
