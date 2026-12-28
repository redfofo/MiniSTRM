import { Link } from 'react-router';
import { ChevronRight, Cloud, FileCode2, Globe, Server, Shield } from 'lucide-react';
import { Card, CardHeader, CardTitle } from '@/components/ui/card';
import { PageHeading } from '../../components/common';

const categories = [
  { to: '/settings/emby', title: 'Emby 与播放', icon: Server },
  { to: '/settings/strm', title: 'STRM 与直链', icon: FileCode2 },
  { to: '/settings/pan115', title: '115 与上传', icon: Cloud },
  { to: '/settings/network', title: '网络与代理', icon: Globe },
  { to: '/settings/system', title: '外观与安全', icon: Shield },
];

export default function SettingsHomePage() {
  return (
    <>
      <PageHeading title="系统设置" />
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
        {categories.map((cat) => (
          <Link key={cat.to} to={cat.to} className="group outline-none">
            <Card size="sm" className="transition-colors group-hover:bg-accent/60 group-focus-visible:ring-2 group-focus-visible:ring-ring">
              <CardHeader className="flex flex-row items-center justify-between gap-3 py-1">
                <div className="flex items-center gap-2.5">
                  <span className="flex size-8 items-center justify-center rounded-lg bg-muted text-foreground">
                    <cat.icon className="size-4" />
                  </span>
                  <CardTitle className="text-sm font-medium">{cat.title}</CardTitle>
                </div>
                <ChevronRight className="size-4 text-muted-foreground transition-transform group-hover:translate-x-0.5" />
              </CardHeader>
            </Card>
          </Link>
        ))}
      </div>
    </>
  );
}
