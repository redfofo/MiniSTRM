import { useEffect, useState } from 'react';
import { ArrowUp, Check, Folder, RefreshCw } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Spinner } from '@/components/ui/spinner';
import { api, type CD2FolderItem, type CloudFolderItem, type LocalFolderItem } from '../api';
import { EmptyState, Notice } from './common';

export interface CloudPickerSelection {
  id: string;
  path: string;
}

export function CloudFolderPicker({
  open,
  onOpenChange,
  title = '选择 115 云盘目录',
  onSelect,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title?: string;
  onSelect: (sel: CloudPickerSelection) => void;
}) {
  const [stack, setStack] = useState<CloudPickerSelection[]>([{ id: '0', path: '/' }]);
  const [items, setItems] = useState<CloudFolderItem[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  const current = stack[stack.length - 1] ?? { id: '0', path: '/' };

  async function load(cid: string) {
    setLoading(true);
    setError('');
    try {
      const res = await api.cloudFolders(cid);
      setItems(res.items);
    } catch (err) {
      setError(err instanceof Error ? err.message : '读取云盘目录失败');
      setItems([]);
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    if (open) {
      setStack([{ id: '0', path: '/' }]);
      void load('0');
    }
  }, [open]);

  function enter(item: CloudFolderItem) {
    const nextPath = current.path === '/' ? `/${item.name}` : `${current.path}/${item.name}`;
    setStack((prev) => [...prev, { id: item.id, path: nextPath }]);
    void load(item.id);
  }

  function goUp() {
    if (stack.length <= 1) return;
    const next = stack.slice(0, -1);
    setStack(next);
    void load(next[next.length - 1]!.id);
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(36rem,calc(100dvh-2rem))] flex-col gap-3 overflow-hidden sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription className="font-mono text-xs break-all">当前路径：{current.path}</DialogDescription>
        </DialogHeader>

        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" disabled={stack.length <= 1 || loading} onClick={goUp}>
            <ArrowUp /> 上级
          </Button>
          <Button variant="outline" size="sm" disabled={loading} onClick={() => void load(current.id)}>
            {loading ? <Spinner /> : <RefreshCw />} 刷新
          </Button>
        </div>

        <div className="min-h-[14rem] flex-1 overflow-y-auto rounded-lg border bg-muted/20 p-2">
          {error && <Notice title={error} className="mb-2" />}
          {loading ? (
            <div className="flex items-center justify-center py-10 text-sm text-muted-foreground">
              <Spinner className="mr-2" /> 正在读取 115 目录…
            </div>
          ) : items.length === 0 ? (
            <EmptyState description="当前目录下没有子文件夹，可直接选择当前目录。" />
          ) : (
            <div className="flex flex-col gap-1">
              {items.map((item) => (
                <Button
                  key={item.id}
                  type="button"
                  variant="ghost"
                  onClick={() => enter(item)}
                  className="h-auto w-full justify-start gap-2.5 rounded-lg border border-transparent px-3 py-2 text-left text-sm font-normal hover:border-border hover:bg-accent"
                >
                  <Folder className="size-4 shrink-0 text-muted-foreground" />
                  <span className="min-w-0 flex-1 truncate">{item.name}</span>
                </Button>
              ))}
            </div>
          )}
        </div>

        <DialogFooter className="border-t pt-3">
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            className="max-w-full min-w-0"
            onClick={() => {
              onSelect(current);
              onOpenChange(false);
            }}
          >
            <Check className="shrink-0" /> <span className="truncate">选择 {current.path}</span>
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function CD2FolderPicker({
  open,
  onOpenChange,
  title = '选择 CloudDrive2 目标目录',
  onSelect,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title?: string;
  onSelect: (path: string) => void;
}) {
  const [stack, setStack] = useState<string[]>(['/']);
  const [items, setItems] = useState<CD2FolderItem[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  const current = stack[stack.length - 1] ?? '/';

  async function load(targetPath: string, refresh = false) {
    setLoading(true);
    setError('');
    try {
      const res = await api.cd2Folders(targetPath, refresh);
      setItems(res.items);
    } catch (err) {
      setError(err instanceof Error ? err.message : '读取 CloudDrive2 目录失败');
      setItems([]);
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    if (open) {
      setStack(['/']);
      void load('/');
    }
  }, [open]);

  function enter(item: CD2FolderItem) {
    const nextPath = item.path || (current === '/' ? `/${item.name}` : `${current}/${item.name}`);
    setStack((prev) => [...prev, nextPath]);
    void load(nextPath);
  }

  function goUp() {
    if (stack.length <= 1) return;
    const next = stack.slice(0, -1);
    setStack(next);
    void load(next[next.length - 1]!);
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(36rem,calc(100dvh-2rem))] flex-col gap-3 overflow-hidden sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription className="font-mono text-xs break-all">当前路径：{current}</DialogDescription>
        </DialogHeader>

        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" disabled={stack.length <= 1 || loading} onClick={goUp}>
            <ArrowUp /> 上级
          </Button>
          <Button variant="outline" size="sm" disabled={loading} onClick={() => void load(current, true)}>
            {loading ? <Spinner /> : <RefreshCw />} 刷新
          </Button>
        </div>

        <div className="min-h-[14rem] flex-1 overflow-y-auto rounded-lg border bg-muted/20 p-2">
          {error && <Notice title={error} className="mb-2" />}
          {loading ? (
            <div className="flex items-center justify-center py-10 text-sm text-muted-foreground">
              <Spinner className="mr-2" /> 正在读取 CloudDrive2 目录…
            </div>
          ) : items.length === 0 ? (
            <EmptyState description="当前目录下没有子文件夹，可直接选择当前目录。" />
          ) : (
            <div className="flex flex-col gap-1">
              {items.map((item) => (
                <Button
                  key={item.path}
                  type="button"
                  variant="ghost"
                  onClick={() => enter(item)}
                  className="h-auto w-full justify-start gap-2.5 rounded-lg border border-transparent px-3 py-2 text-left text-sm font-normal hover:border-border hover:bg-accent"
                >
                  <Folder className="size-4 shrink-0 text-muted-foreground" />
                  <span className="min-w-0 flex-1 truncate">{item.name}</span>
                </Button>
              ))}
            </div>
          )}
        </div>

        <DialogFooter className="border-t pt-3">
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            className="max-w-full min-w-0"
            disabled={current === '/'}
            onClick={() => {
              onSelect(current);
              onOpenChange(false);
            }}
          >
            <Check className="shrink-0" /> <span className="truncate">选择 {current}</span>
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function LocalFolderPicker({
  open,
  onOpenChange,
  title = '选择本地目录',
  onSelect,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title?: string;
  onSelect: (path: string) => void;
}) {
  const [currentPath, setCurrentPath] = useState('');
  const [parentPath, setParentPath] = useState('');
  const [draft, setDraft] = useState('');
  const [items, setItems] = useState<LocalFolderItem[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  async function load(targetPath: string) {
    setLoading(true);
    setError('');
    try {
      const res = await api.localFolders(targetPath);
      setCurrentPath(res.path);
      setParentPath(res.parent);
      if (res.path) setDraft(res.path);
      setItems(res.items);
    } catch (err) {
      setError(err instanceof Error ? err.message : '读取本地目录失败');
      setItems([]);
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    if (open) {
      setCurrentPath('');
      setParentPath('');
      setDraft('');
      void load('');
    }
  }, [open]);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(36rem,calc(100dvh-2rem))] flex-col gap-3 overflow-hidden sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription className="text-xs">可浏览容器挂载目录（如 /link、/strm）或直接输入路径。</DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-2">
          <div className="flex gap-2">
            <Input
              placeholder="/link 或 /strm/Movies"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              className="font-mono text-xs"
            />
            <Button variant="outline" size="sm" onClick={() => void load(draft.trim())}>
              跳转
            </Button>
          </div>
          <div className="flex items-center gap-2">
            <Button variant="outline" size="sm" disabled={!currentPath || loading} onClick={() => void load(parentPath)}>
              <ArrowUp /> 上级
            </Button>
            <Button variant="outline" size="sm" disabled={loading} onClick={() => void load(currentPath)}>
              {loading ? <Spinner /> : <RefreshCw />} 刷新
            </Button>
          </div>
        </div>

        <div className="min-h-[14rem] flex-1 overflow-y-auto rounded-lg border bg-muted/20 p-2">
          {error && <Notice title={error} className="mb-2" />}
          {loading ? (
            <div className="flex items-center justify-center py-10 text-sm text-muted-foreground">
              <Spinner className="mr-2" /> 正在读取本地目录…
            </div>
          ) : items.length === 0 ? (
            <EmptyState description="当前目录下没有子文件夹，可点击下方按钮使用该路径。" />
          ) : (
            <div className="flex flex-col gap-1">
              {items.map((item) => (
                <Button
                  key={item.path}
                  type="button"
                  variant="ghost"
                  onClick={() => void load(item.path)}
                  className="h-auto w-full justify-start gap-2.5 rounded-lg border border-transparent px-3 py-2 text-left text-sm font-normal hover:border-border hover:bg-accent"
                >
                  <Folder className="size-4 shrink-0 text-muted-foreground" />
                  <span className="min-w-0 flex-1 truncate">{item.name}</span>
                  <span className="hidden truncate font-mono text-xs text-muted-foreground sm:inline">{item.path}</span>
                </Button>
              ))}
            </div>
          )}
        </div>

        <DialogFooter className="border-t pt-3">
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            disabled={!draft.trim() && !currentPath}
            onClick={() => {
              onSelect((draft.trim() || currentPath).trim());
              onOpenChange(false);
            }}
          >
            <Check /> 确定
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
