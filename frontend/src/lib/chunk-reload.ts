const RELOAD_KEY = 'ministrm-chunk-reload-at';
const RELOAD_COOLDOWN_MS = 15_000;

const CHUNK_ERROR_PATTERNS = [
  'importing a module script failed',
  'failed to fetch dynamically imported module',
  'error loading dynamically imported module',
  'loading chunk',
  'loading css chunk',
  'unable to preload css',
];

export function getErrorMessage(error: unknown): string {
  if (error instanceof Error) return error.message;
  if (typeof error === 'string') return error;
  if (error && typeof error === 'object' && 'message' in error && typeof error.message === 'string') {
    return error.message;
  }
  return '';
}

export function isChunkLoadError(error: unknown): boolean {
  const msg = getErrorMessage(error).toLowerCase();
  if (!msg) return false;
  return CHUNK_ERROR_PATTERNS.some((pattern) => msg.includes(pattern));
}

export function tryReloadForChunkError(): boolean {
  if (typeof window === 'undefined') return false;
  try {
    const raw = window.sessionStorage.getItem(RELOAD_KEY);
    const last = raw ? Number(raw) : 0;
    const now = Date.now();
    if (Number.isFinite(last) && last > 0 && now - last < RELOAD_COOLDOWN_MS) {
      return false;
    }
    window.sessionStorage.setItem(RELOAD_KEY, String(now));
  } catch {
    // Ignore storage errors (e.g. restricted private browsing) and still attempt one reload?
    // Return false to avoid risking an infinite reload loop when storage is unavailable.
    return false;
  }
  window.location.reload();
  return true;
}

export function clearChunkReloadGuard(): void {
  if (typeof window === 'undefined') return;
  try {
    window.sessionStorage.removeItem(RELOAD_KEY);
  } catch {
    // ignore
  }
}
