import { Link, Outlet, useLocation } from 'react-router';
import { Bell, Cloud, FileCode2, Globe, Server, Shield } from 'lucide-react';
import { cn } from '@/lib/utils';

export const settingsNavItems = [
  { to: '/settings/emby', label: 'Emby 与播放', icon: Server },
  { to: '/settings/strm', label: 'STRM 与直链', icon: FileCode2 },
  { to: '/settings/pan115', label: '115 与上传', icon: Cloud },
  { to: '/settings/notify', label: '消息通知', icon: Bell },
  { to: '/settings/network', label: '网络与代理', icon: Globe },
  { to: '/settings/system', label: '外观与安全', icon: Shield },
];

export default function SettingsLayout() {
  const location = useLocation();
  return (
    <div className="flex flex-col gap-5">
      <nav aria-label="设置分类" className="no-scrollbar flex gap-1.5 overflow-x-auto border-b pb-3">
        {settingsNavItems.map((item) => {
          const active = location.pathname.startsWith(item.to);
          return (
            <Link
              key={item.to}
              to={item.to}
              className={cn(
                'inline-flex shrink-0 items-center gap-1.5 rounded-lg px-3 py-1.5 text-sm font-medium transition-colors',
                active
                  ? 'bg-primary text-primary-foreground'
                  : 'text-muted-foreground hover:bg-accent hover:text-foreground',
              )}
            >
              <item.icon className="size-4" />
              <span>{item.label}</span>
            </Link>
          );
        })}
      </nav>
      <Outlet />
    </div>
  );
}
