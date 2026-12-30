import { Link, Outlet, useLocation } from 'react-router';
import * as m from 'motion/react-m';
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
              aria-current={active ? 'page' : undefined}
              className={cn(
                'relative inline-flex shrink-0 items-center gap-1.5 rounded-lg px-3 py-1.5 text-sm font-medium transition-colors',
                active ? 'text-primary-foreground' : 'text-muted-foreground hover:bg-accent hover:text-foreground',
              )}
            >
              {active && (
                <m.span
                  layoutId="settings-nav-active"
                  className="absolute inset-0 rounded-lg bg-primary"
                  transition={{ type: 'spring', stiffness: 500, damping: 40 }}
                />
              )}
              <item.icon className="relative z-10 size-4" />
              <span className="relative z-10">{item.label}</span>
            </Link>
          );
        })}
      </nav>
      <Outlet />
    </div>
  );
}
