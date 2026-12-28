import { createBrowserRouter, Navigate } from 'react-router';
import { AppShell } from './components/AppShell';
import AccountsView from './views/AccountsView';
import LogsView from './views/LogsView';
import OverviewView from './views/OverviewView';
import RecordsView from './views/RecordsView';
import RulesView from './views/RulesView';
import EmbySettingsPage from './views/settings/EmbySettingsPage';
import NetworkSettingsPage from './views/settings/NetworkSettingsPage';
import NotifySettingsPage from './views/settings/NotifySettingsPage';
import Pan115SettingsPage from './views/settings/Pan115SettingsPage';
import SettingsLayout from './views/settings/SettingsLayout';
import StrmSettingsPage from './views/settings/StrmSettingsPage';
import SystemSettingsPage from './views/settings/SystemSettingsPage';

export interface RouteHandle {
  title: string;
}

export const router = createBrowserRouter([
  {
    path: '/',
    element: <AppShell />,
    children: [
      { id: 'overview', index: true, element: <OverviewView />, handle: { title: '概览' } satisfies RouteHandle },
      { path: 'overview', element: <Navigate to="/" replace /> },
      { path: 'dashboard', element: <Navigate to="/" replace /> },
      { id: 'rules', path: 'rules', element: <RulesView />, handle: { title: '上传与 STRM' } satisfies RouteHandle },
      { id: 'accounts', path: 'accounts', element: <AccountsView />, handle: { title: '115 账号与策略' } satisfies RouteHandle },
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
          { path: 'accounts', element: <Navigate to="/accounts" replace /> },
          { path: 'system', element: <SystemSettingsPage />, handle: { title: '外观与安全' } satisfies RouteHandle },
        ],
      },
    ],
  },
]);
