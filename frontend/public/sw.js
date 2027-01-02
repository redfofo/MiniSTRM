const CACHE_PREFIX = 'ministrm-pwa-';
const CACHE_NAME = `${CACHE_PREFIX}__CACHE_VERSION__`;

const PRECACHE_URLS = [
  '/manifest.webmanifest',
  '/pwa-192x192.png',
  '/pwa-512x512.png',
  '/apple-touch-icon.png',
];

const BYPASS_PREFIXES = [
  '/api/',
  '/redirect/',
  '/emby/',
  '/sessions/',
  '/videos/',
  '/items/',
];

const SPA_ROUTES = new Set([
  '/',
  '/accounts',
  '/rules',
  '/logs',
  '/records',
  '/records/sync-runs',
  '/records/playback',
  '/records/strm',
  '/settings',
  '/settings/emby',
  '/settings/strm',
  '/settings/pan115',
  '/settings/notify',
  '/settings/network',
  '/settings/system',
]);

const SWR_PATHS = new Set([
  '/manifest.webmanifest',
  '/pwa-192x192.png',
  '/pwa-512x512.png',
  '/pwa-maskable-512x512.png',
  '/apple-touch-icon.png',
  '/apple-touch-icon-precomposed.png',
  '/favicon.ico',
  '/app-assets/apple-touch-icon.png',
]);

function normalizePath(pathname) {
  if (pathname.length > 1 && pathname.endsWith('/')) {
    return pathname.slice(0, -1);
  }
  return pathname;
}

function isSpaRoute(pathname) {
  return SPA_ROUTES.has(normalizePath(pathname));
}

function shouldBypass(request, url) {
  if (request.method !== 'GET') return true;
  if (request.headers.has('range')) return true;
  if (url.origin !== self.location.origin) return true;
  if (request.headers.get('accept')?.includes('text/event-stream')) return true;
  const lower = url.pathname.toLowerCase();
  if (lower === '/sw.js') return true;
  return BYPASS_PREFIXES.some((prefix) => lower.startsWith(prefix));
}

function isCacheableResponse(response) {
  if (!response || response.status !== 200 || response.type !== 'basic' || response.redirected) {
    return false;
  }
  const cacheControl = (response.headers.get('cache-control') || '').toLowerCase();
  if (cacheControl.includes('no-store') || cacheControl.includes('private')) {
    return false;
  }
  return true;
}

async function safeOpenCache() {
  try {
    return await caches.open(CACHE_NAME);
  } catch {
    return null;
  }
}

async function safeCacheMatch(cache, request) {
  if (!cache) return undefined;
  try {
    return await cache.match(request);
  } catch {
    return undefined;
  }
}

async function safeCachePut(cache, request, response) {
  if (!cache || !isCacheableResponse(response)) return;
  try {
    await cache.put(request, response);
  } catch {
    // Ignore storage quota or private-browsing cache errors; never break live responses.
  }
}

function offlineResponse() {
  const html = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover" />
  <title>MiniSTRM · 离线</title>
  <style>
    :root { color-scheme: light dark; font-family: system-ui, -apple-system, sans-serif; }
    body { margin: 0; min-height: 100vh; display: grid; place-items: center; padding: 24px; text-align: center; }
    main { max-width: 360px; }
    h1 { font-size: 18px; margin: 0 0 8px; }
    p { font-size: 14px; opacity: 0.72; margin: 0 0 16px; line-height: 1.5; }
    button { padding: 8px 16px; border-radius: 8px; border: 1px solid currentColor; background: transparent; cursor: pointer; font: inherit; }
  </style>
</head>
<body>
  <main>
    <h1>暂时无法连接到 MiniSTRM</h1>
    <p>请检查网络连接或确认服务端正在运行后重试。</p>
    <button type="button" onclick="location.reload()">重新加载</button>
  </main>
</body>
</html>`;
  return new Response(html, {
    status: 503,
    headers: { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' },
  });
}

async function networkFirstNavigation(request) {
  try {
    return await fetch(request);
  } catch {
    return offlineResponse();
  }
}

async function cacheFirstAsset(event, request) {
  const cache = await safeOpenCache();
  const cached = await safeCacheMatch(cache, request);
  if (cached) return cached;
  const response = await fetch(request);
  if (isCacheableResponse(response)) {
    const clone = response.clone();
    event.waitUntil(safeCachePut(cache, request, clone));
  }
  return response;
}

async function staleWhileRevalidate(event, request) {
  const cache = await safeOpenCache();
  const cached = await safeCacheMatch(cache, request);
  const networkPromise = fetch(request)
    .then(async (response) => {
      if (isCacheableResponse(response)) {
        await safeCachePut(cache, request, response.clone());
      }
      return response;
    })
    .catch(() => undefined);

  if (cached) {
    event.waitUntil(networkPromise);
    return cached;
  }
  const networkResponse = await networkPromise;
  return networkResponse || Response.error();
}

self.addEventListener('install', (event) => {
  event.waitUntil(
    safeOpenCache()
      .then((cache) => {
        if (!cache) return undefined;
        return Promise.allSettled(PRECACHE_URLS.map((url) => cache.add(url)));
      })
      .then(() => self.skipWaiting()),
  );
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(
          keys
            .filter((key) => key.startsWith(CACHE_PREFIX) && key !== CACHE_NAME)
            .map((key) => caches.delete(key)),
        ),
      )
      .catch(() => undefined)
      .then(() => self.clients.claim()),
  );
});

self.addEventListener('message', (event) => {
  if (event.data?.type === 'SKIP_WAITING') {
    void self.skipWaiting();
  }
});

self.addEventListener('fetch', (event) => {
  const { request } = event;
  const url = new URL(request.url);
  if (shouldBypass(request, url)) return;

  if (request.mode === 'navigate') {
    if (!isSpaRoute(url.pathname)) return;
    event.respondWith(networkFirstNavigation(request));
    return;
  }

  if (url.pathname.startsWith('/app-assets/assets/')) {
    event.respondWith(cacheFirstAsset(event, request));
    return;
  }

  if (SWR_PATHS.has(url.pathname)) {
    event.respondWith(staleWhileRevalidate(event, request));
  }
});
