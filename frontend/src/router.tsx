import { lazy } from 'react';
import { createBrowserRouter, Navigate } from 'react-router';
import { AppShell } from './components/AppShell';
import { RouteErrorFallback } from './components/RouteErrorFallback';

const OverviewView = lazy(() => import('./views/OverviewView'));
const RulesView = lazy(() => import('./views/RulesView'));
const AccountsView = lazy(() => import('./views/AccountsView'));
const RecordsView = lazy(() => import('./views/RecordsView'));
const LogsView = lazy(() => import('./views/LogsView'));
const SettingsLayout = lazy(() => import('./views/settings/SettingsLayout'));
const EmbySettingsPage = lazy(() => import('./views/settings/EmbySettingsPage'));
const StrmSettingsPage = lazy(() => import('./views/settings/StrmSettingsPage'));
const Pan115SettingsPage = lazy(() => import('./views/settings/Pan115SettingsPage'));
const NotifySettingsPage = lazy(() => import('./views/settings/NotifySettingsPage'));
const NetworkSettingsPage = lazy(() => import('./views/settings/NetworkSettingsPage'));
const SystemSettingsPage = lazy(() => import('./views/settings/SystemSettingsPage'));

export interface RouteHandle {
  title: string;
}

export const router = createBrowserRouter([
  {
    path: '/',
    element: <AppShell />,
    errorElement: <RouteErrorFallback />,
    children: [
      { id: 'overview', index: true, element: <OverviewView />, handle: { title: '运行概览' } satisfies RouteHandle },
      { id: 'rules', path: 'rules', element: <RulesView />, handle: { title: '任务管理' } satisfies RouteHandle },
      { id: 'accounts', path: 'accounts', element: <AccountsView />, handle: { title: '账号管理' } satisfies RouteHandle },
      { id: 'records', path: 'records', element: <RecordsView />, handle: { title: '记录中心' } satisfies RouteHandle },
      { path: 'records/sync-runs', element: <RecordsView defaultTab="runs" />, handle: { title: '同步记录' } satisfies RouteHandle },
      { path: 'records/playback', element: <RecordsView defaultTab="playback" />, handle: { title: '播放记录' } satisfies RouteHandle },
      { path: 'records/strm', element: <RecordsView defaultTab="media" />, handle: { title: '媒体文件' } satisfies RouteHandle },
      { id: 'logs', path: 'logs', element: <LogsView />, handle: { title: '实时日志' } satisfies RouteHandle },
      {
        id: 'settings',
        path: 'settings',
        element: <SettingsLayout />,
        handle: { title: '系统设置' } satisfies RouteHandle,
        children: [
          { index: true, element: <Navigate to="/settings/emby" replace /> },
          { path: 'emby', element: <EmbySettingsPage />, handle: { title: 'Emby 与播放' } satisfies RouteHandle },
          { path: 'strm', element: <StrmSettingsPage />, handle: { title: 'STRM 与直链' } satisfies RouteHandle },
          { path: 'pan115', element: <Pan115SettingsPage />, handle: { title: '115 与上传' } satisfies RouteHandle },
          { path: 'notify', element: <NotifySettingsPage />, handle: { title: '消息通知' } satisfies RouteHandle },
          { path: 'network', element: <NetworkSettingsPage />, handle: { title: '网络与代理' } satisfies RouteHandle },
          { path: 'system', element: <SystemSettingsPage />, handle: { title: '外观与安全' } satisfies RouteHandle },
        ],
      },
    ],
  },
]);
