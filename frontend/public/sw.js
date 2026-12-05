const CACHE_NAME = 'stacklab-v2';
const SHELL_ASSETS = [
  '/', '/manifest.webmanifest', '/favicon.svg', '/icons/icon-192.png', '/icons/icon-512.png',
];

function appPath(path) {
  return /^\/(?:stacks(?:\/[a-zA-Z0-9._~-]+(?:\/(?:editor|files|logs|stats|terminal|audit|backups))?)?|host|config(?:\/remote)?|maintenance|docker|backups|audit|settings(?:\/(?:security|notifications|automation|updates|about))?|login)?$/.test(path);
}

function notificationURL(value) {
  const fallback = '/settings/notifications';
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//') || /[\\\u0000-\u0020]/.test(value)) return fallback;
  try {
    const url = new URL(value, self.location.origin);
    if (url.origin !== self.location.origin || !appPath(url.pathname)) return fallback;
    return url.pathname + url.search;
  } catch { return fallback; }
}

self.addEventListener('install', (event) => {
  event.waitUntil(caches.open(CACHE_NAME).then((cache) => cache.addAll(SHELL_ASSETS)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', (event) => {
  event.waitUntil(caches.keys().then((keys) => Promise.all(
    keys.filter((key) => key.startsWith('stacklab-') && key !== CACHE_NAME).map((key) => caches.delete(key)),
  )).then(() => self.clients.claim()));
});

self.addEventListener('fetch', (event) => {
  const { request } = event;
  if (request.method !== 'GET') return;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin) return;
  const shell = SHELL_ASSETS.includes(url.pathname);
  const asset = /^\/assets\/[^/]+\.(?:js|css|woff2?|ttf|otf|svg|png|webp)$/.test(url.pathname);
  const navigation = request.mode === 'navigate' && appPath(url.pathname);
  // Only application shell and compiled assets belong in the offline cache.
  // API data, logs, downloads and diagnostics must never be cached here.
  if (!shell && !asset && !navigation) return;
  event.respondWith(fetch(request).then((response) => {
    if (response.ok && !response.headers.get('Cache-Control')?.includes('no-store')) {
      const clone = response.clone();
      event.waitUntil(caches.open(CACHE_NAME).then((cache) => cache.put(request, clone)));
    }
    return response;
  }).catch(async () => {
    const cached = await caches.match(request);
    if (cached) return cached;
    if (navigation) {
      const index = await caches.match('/');
      if (index) return index;
    }
    return Response.error();
  }));
});

self.addEventListener('push', (event) => {
  let payload = {};
  try { payload = event.data?.json() ?? {}; } catch { /* Always show a safe fallback. */ }
  if (!payload || typeof payload !== 'object') payload = {};
  const title = typeof payload.title === 'string' && payload.title.trim() ? payload.title.slice(0, 120) : 'Stacklab';
  const body = typeof payload.body === 'string' && payload.body.trim() ? payload.body.slice(0, 512) : 'Stacklab needs attention. Open the app for details.';
  const options = {
    body, icon: '/icons/icon-192.png', badge: '/icons/icon-192.png',
    data: { url: notificationURL(payload.url) },
  };
  if (typeof payload.tag === 'string' && payload.tag) options.tag = payload.tag.slice(0, 128);
  event.waitUntil(self.registration.showNotification(title, options));
});

self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const path = notificationURL(event.notification.data?.url);
  const target = new URL(path, self.location.origin).href;
  event.waitUntil(self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then(async (clients) => {
    for (const client of clients) {
      if (new URL(client.url).origin !== self.location.origin || !('navigate' in client)) continue;
      try {
        const navigated = await client.navigate(target);
        if (navigated) return navigated.focus();
      } catch { /* A closed or unavailable tab should not prevent opening details. */ }
    }
    return self.clients.openWindow(target);
  }));
});
