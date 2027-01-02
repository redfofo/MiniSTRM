export type AuthStrategy = 'cookie' | 'open' | 'cookie_first' | 'open_first';

export interface AuthStatus {
  authenticated: boolean;
  username?: string;
  must_change: boolean;
  initial_password_hint?: boolean;
}

export interface AccountItem {
  id: number;
  name: string;
  client_type: string;
  role: 'main' | 'sub';
  temp_folder_path: string;
  enabled: boolean;
  auth_mode: AuthStrategy | string;
  has_cookie: boolean;
  has_open: boolean;
  created_at?: string;
  updated_at?: string;
}

export type AccountCredentialStatus = 'valid' | 'invalid' | 'unconfigured' | 'unknown';

export interface AccountHealthItem {
  id: number;
  has_cookie: boolean;
  has_open: boolean;
  cookie_status: AccountCredentialStatus;
  cookie_message?: string;
  open_status: AccountCredentialStatus;
  open_message?: string;
  open_expires_at?: number;
  checked_at: string;
}

export interface EmbyBinding {
  emby_user_id: string;
  account_id: number;
  name: string;
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

export interface QRClientOption {
  value: string;
  label: string;
}

export interface SyncRunResult {
  run_id?: string;
  id?: string;
  mode: string;
  status: string;
  phase?: string;
  rule_id?: number;
  rule_name?: string;
  remote_path?: string;
  local_dir?: string;
  current_file?: string;
  current_path?: string;
  scanned: number;
  created: number;
  updated: number;
  skipped: number;
  deleted?: number;
  subtitles?: number;
  failed: number;
  started_at?: string;
  finished_at?: string;
  elapsed_seconds?: number;
  rate_per_min?: number;
  last_updated_at?: string;
  last_checked_at?: string;
  message: string;
}

export function syncStatusLabel(status?: string): string {
  switch (status) {
    case 'completed':
      return '完成';
    case 'failed':
      return '失败';
    case 'running':
      return '运行中';
    default:
      return status || '—';
  }
}

export function syncModeParts(mode?: string): { kind: string; target?: string } {
  if (!mode) return { kind: '同步' };
  if (mode === 'incremental') return { kind: '增量' };
  if (mode.startsWith('strm:')) return { kind: 'STRM', target: mode.slice(5) };
  return { kind: mode };
}

export function syncModeLabel(mode?: string): string {
  const parts = syncModeParts(mode);
  return parts.target ? `${parts.kind} · ${parts.target}` : parts.kind;
}

export function uploadStateLabel(state?: string): string {
  switch (state) {
    case 'completed':
      return '已完成';
    case 'failed':
      return '失败';
    case 'uploading':
      return '上传中';
    case 'pending':
      return '等待秒传';
    case 'skipped':
      return '已跳过';
    case 'hashing':
      return '校验中';
    case 'checking':
      return '检测中';
    case 'completing':
      return '合并中';
    case 'strm':
      return '生成 STRM';
    default:
      return state || '—';
  }
}

export function splitPath(path?: string): { name: string; dir: string } {
  if (!path) return { name: '', dir: '' };
  const trimmed = path.replace(/[\\/]+$/, '');
  const idx = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf('\\'));
  if (idx < 0) return { name: trimmed, dir: '' };
  return {
    name: trimmed.slice(idx + 1) || trimmed,
    dir: trimmed.slice(0, idx) || '/',
  };
}

export function formatSyncSummary(run: Pick<SyncRunResult, 'scanned' | 'created' | 'updated' | 'skipped' | 'deleted' | 'subtitles' | 'failed'>): string {
  const parts: string[] = [];
  if (run.scanned > 0) parts.push(`扫描 ${run.scanned}`);
  if (run.created > 0) parts.push(`新增 ${run.created}`);
  if (run.updated > 0) parts.push(`更新 ${run.updated}`);
  if ((run.deleted ?? 0) > 0) parts.push(`删除 ${run.deleted}`);
  if (run.skipped > 0) parts.push(`跳过 ${run.skipped}`);
  if ((run.subtitles ?? 0) > 0) parts.push(`字幕 ${run.subtitles}`);
  if (run.failed > 0) parts.push(`失败 ${run.failed}`);
  return parts.length > 0 ? parts.join(' · ') : '无变动';
}

export interface ActiveUpload {
  key: string;
  job_id: number;
  file_name: string;
  local_path: string;
  remote_path: string;
  rule_name: string;
  target_type?: '115' | 'cd2' | string;
  phase: 'hashing' | 'checking' | 'rapid_hit' | 'uploading' | 'completing' | 'strm' | 'completed' | 'failed' | string;
  bytes_done: number;
  bytes_total: number;
  speed_bps: number;
  percent: number;
  eta_seconds: number;
  instant_hit: boolean;
  started_at: string;
  elapsed_seconds: number;
  error?: string;
}

export interface ActiveSession {
  id: string;
  item_id: string;
  title: string;
  subtitle: string;
  item_type: string;
  media_path: string;
  is_strm: boolean;
  transfer_mode?:
    | 'cdn_redirect'
    | 'ministrm_proxy'
    | 'emby_transcode'
    | 'emby'
    | 'proxy_only'
    | 'direct_origin'
    | 'pending';
  client: string;
  device_name: string;
  user_id?: string;
  user_name: string;
  user_avatar_tag?: string;
  remote_ip: string;
  is_local: boolean;
  is_paused: boolean;
  position_seconds: number;
  duration_seconds: number;
  percent: number;
  bitrate: number;
  video_codec: string;
  video_resolution: string;
  audio_codec: string;
  audio_language: string;
  audio_channels: string;
  play_method: string;
  container: string;
  has_poster: boolean;
  poster_item_id: string;
  poster_tag: string;
  backdrop_item_id?: string;
  backdrop_tag?: string;
  backdrop_type?: 'Primary' | 'Backdrop' | string;
}

export interface ActivitySnapshot {
  sync: { running: boolean; status: SyncRunResult };
  uploads: ActiveUpload[];
  sessions: ActiveSession[];
}

export interface MediaFileItem {
  account_id: number;
  file_id: string;
  pick_code: string;
  source_name: string;
  remote_path: string;
  strm_path: string;
  size: number;
  status: string;
  updated_at: string;
}

export interface STRMTemplatePreset {
  id: string;
  label: string;
  description: string;
  template: string;
  example: string;
}

export interface BootstrapSettings {
  strm_dir: string;
  public_url: string;
  strm_base_url: string;
  strm_content_encoded: boolean;
  strm_url_template: string;
  min_video_size_mb?: string;
  video_extensions?: string;
  subtitle_extensions?: string;
  emby_url: string;
  emby_delete_mappings?: string;
  emby_delete_mode?: 'off' | 'cloud';
  emby_webhook_secret?: string;
  temp_folder_path: string;
  playback_copy_retention_minutes: number;
  direct_link_cache_ttl_seconds: number;
  sync_enabled?: boolean;
  sync_interval_seconds?: number;
  upload_stable_seconds?: number;
  upload_poll_seconds?: number;
  upload_chunk_size_mb?: number;
  cd2_api_url?: string;
  cd2_upload_immediately?: boolean;
  telegram_enabled?: boolean;
  telegram_chat_id?: string;
  telegram_thread_id?: number;
  telegram_api_base_url?: string;
  telegram_batch_seconds?: number;
  telegram_silent?: boolean;
  trusted_proxy_ips: string;
  system_proxy_enabled: boolean;
  system_proxy: string;
  request_timeout_seconds?: number;
  pan115_auth_strategy: string;
  pan115_upload_auth: string;
  pan115_download_auth: string;
  pan115_file_auth: string;
}

export interface BootstrapData {
  version: string;
  accounts: AccountItem[];
  emby_bindings: EmbyBinding[] | null;
  qr_clients: QRClientOption[];
  strm_template_presets?: STRMTemplatePreset[];
  settings: BootstrapSettings;
  configured_secrets: {
    emby_api_key: boolean;
    emby_webhook_secret?: boolean;
    cd2_api_token?: boolean;
    telegram_bot_token?: boolean;
  };
  status: { running: boolean; last_run: SyncRunResult };
  runs: SyncRunResult[];
  media: MediaFileItem[];
}

export interface EmbyStatus {
  configured: boolean;
  available: boolean;
  version: string;
  api_key_valid?: boolean | null;
  user_count?: number | null;
  item_counts?: {
    MovieCount?: number;
    SeriesCount?: number;
    EpisodeCount?: number;
    ItemCount?: number;
  } | null;
}

export interface SystemStats {
  uptime_seconds: number;
  go_version: string;
  os: string;
  arch: string;
  cpu_cores: number;
  cpu_percent?: number;
  goroutines: number;
  memory: {
    go_alloc: number;
    go_sys: number;
    go_rss?: number;
    host_total: number;
    host_used: number;
    host_avail: number;
    percent: number;
  };
  disks: {
    path: string;
    total: number;
    used: number;
    available: number;
    percent: number;
  }[];
  counts: {
    media_files: number;
    upload_rules: number;
    strm_rules: number;
    upload_jobs: number;
    playback_records: number;
    sync_runs: number;
    accounts: number;
  };
  cache: {
    direct_link_entries: number;
    pickcode_entries: number;
    device_user_entries: number;
  };
  upload_stats?: UploadStats;
}

export interface UploadStats {
  date: string;
  today_total: number;
  today_rapid: number;
  today_upload: number;
  today_total_bytes: number;
  today_rapid_bytes: number;
  today_upload_bytes: number;
  total_completed: number;
  total_rapid: number;
  total_upload: number;
  total_completed_bytes: number;
  total_rapid_bytes: number;
  total_upload_bytes: number;
  total_failed: number;
}

export interface UploadJob {
  id: number;
  account_id: number;
  target_type?: '115' | 'cd2' | string;
  local_path: string;
  remote_root: string;
  remote_path: string;
  size: number;
  sha1: string;
  mtime: number;
  state: string;
  upload_mode?: 'rapid' | 'upload' | '' | string;
  attempt: number;
  rapid_checks?: number;
  delay_max_checks?: number;
  next_check_at?: string;
  local_strm_path?: string;
  file_id: string;
  pick_code: string;
  last_error: string;
  completed_at?: string;
  created_at: string;
  updated_at: string;
}

export interface PlaybackRecord {
  id: number;
  pick_code: string;
  file_path: string;
  client: string;
  mode: string;
  status: string;
  resolve_ms?: number;
  reuse_count: number;
  emby_user_id?: string;
  user_name?: string;
  client_ip?: string;
  device_name?: string;
  device_id?: string;
  user_agent?: string;
  account_name?: string;
  file_size?: number;
  via_proxy?: boolean;
  delivery_mode?: 'cdn_redirect' | 'ministrm_proxy' | 'emby_fetch' | '';
  created_at: string;
  last_played_at: string;
}

export interface QRStartResponse {
  token: string;
  uid: string;
  app?: string;
  app_id?: string;
  qr_url: string;
  status: string;
  role: 'main' | 'sub';
  expires_at: string;
}

export interface QRPollResponse {
  token: string;
  status: string;
  app?: string;
  app_id?: string;
  role: string;
  authorized: boolean;
  account_id?: number;
  auth_mode?: string;
  has_cookie?: boolean;
  has_open?: boolean;
}

export interface LogEntry {
  id: number;
  time: string;
  level: string;
  logger: string;
  message: string;
}

export interface UploadRule {
  id: number;
  name: string;
  local_dir: string;
  target_type?: '115' | 'cd2';
  remote_path: string;
  strm_dir: string;
  delete_local: boolean;
  generate_strm: boolean;
  include_exts: string;
  ignore_patterns: string;
  delay_upload_enabled?: boolean;
  delay_interval_minutes?: number;
  delay_max_checks?: number;
  delay_fallback_policy?: 'upload' | 'fail' | 'skip';
  enabled: boolean;
  created_at?: string;
  updated_at?: string;
}

export interface STRMRule {
  id: number;
  name: string;
  remote_path: string;
  remote_folder_id: string;
  local_dir: string;
  overwrite_policy: 'overwrite' | 'skip';
  enabled: boolean;
  created_at?: string;
  updated_at?: string;
}

export interface LifeEventRule {
  id: number;
  name: string;
  remote_path: string;
  remote_folder_id: string;
  local_dir: string;
  enabled: boolean;
  created_at?: string;
  updated_at?: string;
}

export interface CloudFolderItem {
  id: string;
  name: string;
}

export interface CD2FolderItem {
  id: string;
  name: string;
  path: string;
}

export interface CD2TestResult {
  success: boolean;
  is_login: boolean;
  system_ready: boolean;
  user_name: string;
  full_user_name?: string;
  system_message?: string;
  has_error?: boolean;
}

export interface LocalFolderItem {
  name: string;
  path: string;
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    credentials: 'same-origin',
    headers: {
      ...(init?.body ? { 'Content-Type': 'application/json' } : {}),
      ...init?.headers,
    },
    ...init,
  });
  if (!res.ok) {
    let msg = `${res.status} ${res.statusText}`;
    try {
      const data = (await res.json()) as { detail?: string; error?: string };
      if (data.detail) msg = data.detail;
      else if (data.error) msg = data.error;
    } catch {
      // keep status text
    }
    throw new ApiError(res.status, msg);
  }
  if (res.status === 204 || res.headers.get('content-length') === '0') {
    return {} as T;
  }
  const text = await res.text();
  if (!text.trim()) {
    return {} as T;
  }
  return JSON.parse(text) as T;
}

export const api = {
  authStatus: () => request<AuthStatus>('/api/auth/status'),
  login: (username: string, password: string) =>
    request<AuthStatus>('/api/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  logout: () => request<{ success: boolean }>('/api/auth/logout', { method: 'POST' }),
  changePassword: (current_password: string, new_password: string) =>
    request<{ success: boolean }>('/api/auth/password', {
      method: 'POST',
      body: JSON.stringify({ current_password, new_password }),
    }),

  bootstrap: () => request<BootstrapData>('/api/bootstrap'),
  embyStatus: () => request<EmbyStatus>('/api/emby/status'),
  accounts: () => request<{ items: AccountItem[] }>('/api/accounts'),
  accountsHealth: (refresh = false) =>
    request<{ items: AccountHealthItem[] }>(`/api/accounts/health${refresh ? '?refresh=1' : ''}`),
  createAccount: (body: {
    name: string;
    client_type: string;
    cookie: string;
    role: 'main' | 'sub';
    auth_mode?: AuthStrategy;
    temp_folder_path?: string;
    switch_account?: boolean;
  }) => request<{ id: number; name: string; role: string; switched?: boolean }>('/api/accounts', { method: 'POST', body: JSON.stringify(body) }),
  updateAccountStrategy: (id: number, auth_mode: AuthStrategy) =>
    request<{ id: number; auth_mode: AuthStrategy; has_cookie: boolean; has_open: boolean }>(
      `/api/accounts/${id}/strategy`,
      { method: 'PUT', body: JSON.stringify({ auth_mode }) },
    ),

  startCookieQR: (body: { app: string; account_name: string; role: 'main' | 'sub'; temp_folder_path?: string }) =>
    request<QRStartResponse>('/api/accounts/qr/start', { method: 'POST', body: JSON.stringify(body) }),
  pollCookieQR: (token: string) => request<QRPollResponse>(`/api/accounts/qr/${encodeURIComponent(token)}/poll`),
  cookieQRImageURL: (token: string) => `/api/accounts/qr/${encodeURIComponent(token)}/image?t=${Date.now()}`,

  startOpenQR: (body: { app_id: string; account_name: string; role: 'main' | 'sub'; temp_folder_path?: string }) =>
    request<QRStartResponse>('/api/accounts/open/start', { method: 'POST', body: JSON.stringify(body) }),
  pollOpenQR: (token: string) => request<QRPollResponse>(`/api/accounts/open/${encodeURIComponent(token)}/poll`),
  openQRImageURL: (token: string) => `/api/accounts/open/${encodeURIComponent(token)}/image?t=${Date.now()}`,

  bindings: () => request<{ items: EmbyBinding[] }>('/api/emby-bindings'),
  createBinding: (emby_user_id: string, account_id: number) =>
    request<EmbyBinding>('/api/emby-bindings', {
      method: 'POST',
      body: JSON.stringify({ emby_user_id, account_id }),
    }),
  deleteBinding: (embyUserID: string) =>
    request<{ success: boolean }>(`/api/emby-bindings/${encodeURIComponent(embyUserID)}`, { method: 'DELETE' }),

  syncStatus: () => request<{ running: boolean; last: SyncRunResult }>('/api/sync/status'),
  runSync: (mode: 'incremental' = 'incremental') =>
    request<SyncRunResult>(`/api/sync/run?mode=${mode}`, { method: 'POST' }),
  activity: () => request<ActivitySnapshot>('/api/activity'),
  systemStats: () => request<SystemStats>('/api/system/stats'),
  embyPosterURL: (itemId: string, tag?: string, type?: 'Primary' | 'Backdrop' | string) => {
    const q = new URLSearchParams();
    if (tag) q.set('tag', tag);
    if (type && type.toLowerCase() === 'backdrop') q.set('type', 'Backdrop');
    const qs = q.toString();
    return `/api/emby/items/${encodeURIComponent(itemId)}/poster${qs ? `?${qs}` : ''}`;
  },
  embyUserAvatarURL: (userId: string, tag?: string) => {
    const qs = tag ? `?tag=${encodeURIComponent(tag)}` : '';
    return `/api/emby/users/${encodeURIComponent(userId)}/avatar${qs}`;
  },

  uploadJobs: (limit = 100, opts?: { state?: string; q?: string; offset?: number }) => {
    const params = new URLSearchParams({ limit: String(limit) });
    if (opts?.state) params.set('state', opts.state);
    if (opts?.q) params.set('q', opts.q);
    if (opts?.offset) params.set('offset', String(opts.offset));
    return request<{ items: UploadJob[]; total?: number; stats?: UploadStats }>(`/api/upload/jobs?${params.toString()}`);
  },
  retryAllFailedUploads: () =>
    request<{ ok: boolean; total: number; accepted: number; skipped: number; failed: number }>('/api/upload/jobs/retry-failed', {
      method: 'POST',
    }),
  retryUploadJob: (id: number, force = false) =>
    request<Record<string, unknown>>(`/api/upload/jobs/${id}/retry`, {
      method: 'POST',
      ...(force ? { body: JSON.stringify({ force: true }) } : {}),
    }),
  deleteUploadJob: (id: number) =>
    request<{ ok: boolean; deleted: number }>(`/api/upload/jobs/${id}`, { method: 'DELETE' }),
  clearUploadJobs: (scope: 'failed' | 'completed' | 'skipped' | 'all') =>
    request<{ ok: boolean; deleted: number }>('/api/upload/jobs/clear', {
      method: 'POST',
      body: JSON.stringify({ scope }),
    }),

  deleteSyncRun: (id: string) =>
    request<{ ok: boolean; deleted: number }>(`/api/sync/runs/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  clearSyncRuns: () =>
    request<{ ok: boolean; deleted: number }>('/api/sync/runs/clear', { method: 'POST' }),

  playbackRecords: (limit = 100) => request<{ items: PlaybackRecord[] }>(`/api/playback/records?limit=${limit}`),
  deletePlaybackRecord: (id: number) =>
    request<{ ok: boolean; deleted: number }>(`/api/playback/records/${id}`, { method: 'DELETE' }),
  clearPlaybackRecords: () =>
    request<{ ok: boolean; deleted: number }>('/api/playback/records/clear', { method: 'POST' }),

  clearLogs: () => request<{ success: boolean }>('/api/logs/clear', { method: 'POST' }),

  cloudFolders: (cid = '0', accountId?: number) =>
    request<{ account_id: number; cid: string; items: CloudFolderItem[] }>(
      `/api/cloud/folders?cid=${encodeURIComponent(cid)}${accountId ? `&account_id=${accountId}` : ''}`,
    ),
  cd2Folders: (path = '/', refresh = false) =>
    request<{ path: string; items: CD2FolderItem[] }>(
      `/api/cd2/folders?path=${encodeURIComponent(path)}${refresh ? '&refresh=1' : ''}`,
    ),
  testCD2: (body?: { api_url?: string; api_token?: string }) =>
    request<CD2TestResult>('/api/cd2/test', {
      method: 'POST',
      body: JSON.stringify(body ?? {}),
    }),
  localFolders: (path = '') =>
    request<{ path: string; parent: string; items: LocalFolderItem[] }>(
      `/api/local/folders${path ? `?path=${encodeURIComponent(path)}` : ''}`,
    ),

  uploadRules: () => request<{ items: UploadRule[] }>('/api/upload/rules'),
  createUploadRule: (body: Omit<UploadRule, 'id' | 'created_at' | 'updated_at'>) =>
    request<{ id: number }>('/api/upload/rules', { method: 'POST', body: JSON.stringify(body) }),
  updateUploadRule: (id: number, body: Omit<UploadRule, 'id' | 'created_at' | 'updated_at'>) =>
    request<{ success: boolean }>(`/api/upload/rules/${id}`, { method: 'PUT', body: JSON.stringify(body) }),
  deleteUploadRule: (id: number) =>
    request<{ success: boolean }>(`/api/upload/rules/${id}`, { method: 'DELETE' }),

  strmRules: () => request<{ items: STRMRule[] }>('/api/strm/rules'),
  createSTRMRule: (body: Omit<STRMRule, 'id' | 'created_at' | 'updated_at'>) =>
    request<{ id: number }>('/api/strm/rules', { method: 'POST', body: JSON.stringify(body) }),
  updateSTRMRule: (id: number, body: Omit<STRMRule, 'id' | 'created_at' | 'updated_at'>) =>
    request<{ success: boolean }>(`/api/strm/rules/${id}`, { method: 'PUT', body: JSON.stringify(body) }),
  deleteSTRMRule: (id: number) =>
    request<{ success: boolean }>(`/api/strm/rules/${id}`, { method: 'DELETE' }),
  runSTRMRule: (id: number) => request<SyncRunResult>(`/api/strm/rules/${id}/run`, { method: 'POST' }),

  lifeEventRules: () => request<{ items: LifeEventRule[] }>('/api/life-event/rules'),
  createLifeEventRule: (body: Omit<LifeEventRule, 'id' | 'created_at' | 'updated_at'>) =>
    request<{ id: number }>('/api/life-event/rules', { method: 'POST', body: JSON.stringify(body) }),
  updateLifeEventRule: (id: number, body: Omit<LifeEventRule, 'id' | 'created_at' | 'updated_at'>) =>
    request<{ success: boolean }>(`/api/life-event/rules/${id}`, { method: 'PUT', body: JSON.stringify(body) }),
  deleteLifeEventRule: (id: number) =>
    request<{ success: boolean }>(`/api/life-event/rules/${id}`, { method: 'DELETE' }),

  saveSettings: (values: Record<string, string | number | boolean>) =>
    request<Record<string, unknown>>('/api/settings', { method: 'PUT', body: JSON.stringify({ values }) }),

  cacheStatus: () =>
    request<{ direct_link_entries: number; pickcode_entries: number; device_user_entries: number }>('/api/cache/status'),
  clearCache: () =>
    request<{ success: boolean; direct_link_cleared: number; emby_cache_cleared: number }>('/api/cache/clear', {
      method: 'POST',
    }),
  refreshSTRMURLs: () =>
    request<{ success: boolean; updated: number }>('/api/strm/refresh-urls', { method: 'POST' }),
  cleanupPlaybackCopies: () =>
    request<{ success: boolean; deleted: number; failed: number }>('/api/playback/cleanup', { method: 'POST' }),
  refreshEmbyLibrary: () =>
    request<{ success: boolean; mode: string }>('/api/emby/refresh', { method: 'POST' }),
  testTelegramNotify: (body?: {
    bot_token?: string;
    chat_id?: string;
    thread_id?: number;
    api_base_url?: string;
    silent?: boolean;
  }) =>
    request<{ success: boolean }>('/api/notify/telegram/test', {
      method: 'POST',
      body: JSON.stringify(body ?? {}),
    }),
};

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  const exp = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
  const val = bytes / Math.pow(1024, exp);
  return `${val >= 100 || exp === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[exp]}`;
}

export function formatTime(iso?: string): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString('zh-CN', { hour12: false });
}

export function formatCompactTime(iso?: string): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, '0');
  const now = new Date();
  const datePart = d.getFullYear() === now.getFullYear()
    ? `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
    : `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  return `${datePart} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function formatLatency(ms?: number): string {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return '—';
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)} s`;
  return `${Math.round(ms)} ms`;
}

export function formatDuration(seconds?: number): string {
  const s = Math.max(0, Math.floor(seconds || 0));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  const mm = String(m).padStart(2, '0');
  const ss = String(sec).padStart(2, '0');
  return h > 0 ? `${h}:${mm}:${ss}` : `${mm}:${ss}`;
}

export function formatBitrate(bps?: number): string {
  if (!bps || bps <= 0) return '';
  return `${(bps / 1_000_000).toFixed(1)} Mbps`;
}
