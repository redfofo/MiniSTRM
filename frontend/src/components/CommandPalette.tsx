import { useEffect } from 'react';
import { useNavigate } from 'react-router';
import {
  Bell,
  Cloud,
  FileCode2,
  FileText,
  Film,
  FolderSync,
  Globe,
  History,
  KeyRound,
  LayoutDashboard,
  LogOut,
  Monitor,
  Moon,
  Play,
  RefreshCw,
  Server,
  Shield,
  Sun,
  Trash2,
} from 'lucide-react';
import { toast } from 'sonner';
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
  CommandShortcut,
} from '@/components/ui/command';
import { api } from '../api';
import { useAuth } from '../auth';
import { usePreferences } from '../preferences';
import { queryClient } from '../query';

interface CommandPaletteProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onQuickSync: () => void;
}

export function CommandPalette({ open, onOpenChange, onQuickSync }: CommandPaletteProps) {
  const navigate = useNavigate();
  const theme = usePreferences((state) => state.theme);
  const setTheme = usePreferences((state) => state.setTheme);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.isComposing) return;
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault();
        onOpenChange(!open);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [open, onOpenChange]);

  const run = (action: () => void) => {
    onOpenChange(false);
    action();
  };

  const clearCaches = async () => {
    try {
      const res = await api.clearCache();
      toast.success(`已清空直链缓存 ${res.direct_link_cleared} 条、Emby 缓存 ${res.emby_cache_cleared} 条`);
      void queryClient.invalidateQueries({ queryKey: ['system-stats'] });
      void queryClient.invalidateQueries({ queryKey: ['cache-status'] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清空缓存失败');
    }
  };

  const signOut = async () => {
    try {
      await useAuth.getState().logout();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '退出失败，请重试');
    }
  };

  return (
    <CommandDialog open={open} onOpenChange={onOpenChange}>
      <CommandInput placeholder="搜索页面、设置或快捷操作…" />
      <CommandList>
        <CommandEmpty>未找到匹配的页面或操作</CommandEmpty>

        <CommandGroup heading="页面导航">
          <CommandItem value="运行概览 首页 overview home dashboard" onSelect={() => run(() => navigate('/'))}>
            <LayoutDashboard />
            <span>运行概览</span>
          </CommandItem>
          <CommandItem value="任务管理 规则 同步 上传 rules tasks" onSelect={() => run(() => navigate('/rules'))}>
            <FolderSync />
            <span>任务管理</span>
          </CommandItem>
          <CommandItem value="账号管理 115 cookie openapi accounts" onSelect={() => run(() => navigate('/accounts'))}>
            <Cloud />
            <span>账号管理</span>
          </CommandItem>
          <CommandItem value="记录中心 records" onSelect={() => run(() => navigate('/records'))}>
            <History />
            <span>记录中心</span>
          </CommandItem>
          <CommandItem value="播放记录 playback" onSelect={() => run(() => navigate('/records/playback'))}>
            <Play />
            <span>播放记录</span>
          </CommandItem>
          <CommandItem value="媒体文件 strm media" onSelect={() => run(() => navigate('/records/strm'))}>
            <Film />
            <span>媒体文件</span>
          </CommandItem>
          <CommandItem value="同步记录 sync runs" onSelect={() => run(() => navigate('/records/sync-runs'))}>
            <RefreshCw />
            <span>同步记录</span>
          </CommandItem>
          <CommandItem value="实时日志 logs stream" onSelect={() => run(() => navigate('/logs'))}>
            <FileText />
            <span>实时日志</span>
          </CommandItem>
        </CommandGroup>

        <CommandSeparator />

        <CommandGroup heading="系统设置">
          <CommandItem value="Emby 与播放 设置 emby" onSelect={() => run(() => navigate('/settings/emby'))}>
            <Server />
            <span>Emby 与播放</span>
          </CommandItem>
          <CommandItem value="STRM 与直链 设置 strm direct link" onSelect={() => run(() => navigate('/settings/strm'))}>
            <FileCode2 />
            <span>STRM 与直链</span>
          </CommandItem>
          <CommandItem value="115 与上传 设置 pan115 upload" onSelect={() => run(() => navigate('/settings/pan115'))}>
            <Cloud />
            <span>115 与上传</span>
          </CommandItem>
          <CommandItem value="消息通知 设置 notify telegram webhook" onSelect={() => run(() => navigate('/settings/notify'))}>
            <Bell />
            <span>消息通知</span>
          </CommandItem>
          <CommandItem value="网络与代理 设置 network proxy" onSelect={() => run(() => navigate('/settings/network'))}>
            <Globe />
            <span>网络与代理</span>
          </CommandItem>
          <CommandItem value="外观与安全 设置 system theme" onSelect={() => run(() => navigate('/settings/system'))}>
            <Shield />
            <span>外观与安全</span>
          </CommandItem>
          <CommandItem value="修改管理员密码 安全 password" onSelect={() => run(() => navigate('/settings/system#sys-password'))}>
            <KeyRound />
            <span>修改管理员密码</span>
          </CommandItem>
        </CommandGroup>

        <CommandSeparator />

        <CommandGroup heading="快捷操作">
          <CommandItem value="执行增量同步 同步 sync incremental" onSelect={() => run(onQuickSync)}>
            <RefreshCw />
            <span>执行增量同步</span>
          </CommandItem>
          <CommandItem value="清空全部缓存 cache clear" onSelect={() => run(() => void clearCaches())}>
            <Trash2 />
            <span>清空全部缓存</span>
          </CommandItem>
          <CommandItem value="切换到浅色主题 light theme" onSelect={() => run(() => setTheme('light'))}>
            <Sun />
            <span>切换到浅色主题</span>
            {theme === 'light' && <CommandShortcut>当前</CommandShortcut>}
          </CommandItem>
          <CommandItem value="切换到深色主题 dark theme" onSelect={() => run(() => setTheme('dark'))}>
            <Moon />
            <span>切换到深色主题</span>
            {theme === 'dark' && <CommandShortcut>当前</CommandShortcut>}
          </CommandItem>
          <CommandItem value="主题跟随系统 system theme" onSelect={() => run(() => setTheme('system'))}>
            <Monitor />
            <span>主题跟随系统</span>
            {theme === 'system' && <CommandShortcut>当前</CommandShortcut>}
          </CommandItem>
          <CommandItem value="退出登录 logout sign out" onSelect={() => run(() => void signOut())}>
            <LogOut />
            <span>退出登录</span>
          </CommandItem>
        </CommandGroup>
      </CommandList>
    </CommandDialog>
  );
}
