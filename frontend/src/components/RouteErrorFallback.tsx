import { useEffect, useState } from 'react';
import { isRouteErrorResponse, useRouteError } from 'react-router';
import { RefreshCw } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { getErrorMessage, isChunkLoadError, tryReloadForChunkError } from '@/lib/chunk-reload';

export function RouteErrorFallback() {
  const error = useRouteError();
  const isChunkError = isChunkLoadError(error);
  const [reloading, setReloading] = useState(false);

  useEffect(() => {
    if (!isChunkError) return;
    if (tryReloadForChunkError()) {
      setReloading(true);
    }
  }, [isChunkError]);

  const detail = isRouteErrorResponse(error)
    ? `${error.status} ${error.statusText || '请求失败'}`
    : getErrorMessage(error) || '发生未知错误';

  const title = isChunkError ? (reloading ? '检测到版本更新，正在刷新…' : '页面资源已更新或加载中断') : '页面加载出错';
  const description = isChunkError
    ? '这通常发生在服务更新后仍停留在旧标签页，或 Safari 临时中断了脚本加载。'
    : '请刷新页面重试；如果问题持续出现，请查看实时日志。';

  return (
    <div className="flex min-h-dvh w-full items-center justify-center bg-background px-4 py-10">
      <Card className="w-full max-w-md">
        <CardHeader>
          <CardTitle className="text-base">{title}</CardTitle>
          <CardDescription>{description}</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {!isChunkError && (
            <p className="rounded-md border bg-muted/50 px-3 py-2 font-mono text-xs break-all text-muted-foreground">
              {detail}
            </p>
          )}
          <div className="flex flex-wrap items-center gap-2">
            <Button onClick={() => window.location.reload()} disabled={reloading}>
              <RefreshCw className={reloading ? 'animate-spin' : undefined} />
              {reloading ? '正在刷新…' : '刷新页面'}
            </Button>
            <Button
              variant="outline"
              onClick={() => {
                window.location.href = '/';
              }}
            >
              返回首页
            </Button>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}
