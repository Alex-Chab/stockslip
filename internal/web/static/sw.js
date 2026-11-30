const CACHE_NAME = 'stockslip-pwa-v14';
const STATIC_ASSETS = [
  '/static/css/app.css?v=10',
  '/static/js/pwa-db.js?v=5',
  '/static/js/scanner.js?v=7',
  '/static/icons/apple-touch-icon.png?v=7',
  '/static/icons/icon-192.png?v=7',
  '/static/icons/icon-512.png?v=7',
  '/static/icons/icon-192.svg?v=7',
  '/static/icons/icon-512.svg?v=7'
];

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches.open(CACHE_NAME).then((cache) => cache.addAll(STATIC_ASSETS)).then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys().then((keys) =>
      Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k)))
    ).then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') return;

  const url = new URL(req.url);

  // Never cache JSON sync endpoints in Cache API (IndexedDB owns structured catalog data)
  if (url.pathname.includes('/pwa/api/')) {
    return;
  }

  // Static assets: network-first with cache fallback
  if (url.pathname.startsWith('/static/')) {
    event.respondWith(
      fetch(req).then((res) => {
        if (res && res.ok) {
          const clone = res.clone();
          caches.open(CACHE_NAME).then((c) => c.put(req, clone));
        }
        return res;
      }).catch(() => caches.match(req))
    );
    return;
  }

  // PWA app shell (/a/{slug}/pwa): network-first and cache for offline boot
  if (/^\/a\/[^/]+\/pwa\/?$/.test(url.pathname)) {
    event.respondWith(
      fetch(req).then((res) => {
        if (res && res.ok) {
          const clone = res.clone();
          caches.open(CACHE_NAME).then((c) => c.put(req, clone));
        }
        return res;
      }).catch(() => caches.match(req).then((cached) => cached || new Response(
        '<html><body style="background:#0f172a;color:#fff;font-family:sans-serif;padding:24px;"><h2>Offline</h2><p>Open the PWA once while online to cache the scanner shell and product catalog.</p></body></html>',
        { headers: { 'Content-Type': 'text/html' } }
      )))
    );
    return;
  }

  event.respondWith(
    fetch(req).catch(() => caches.match(req).then((cached) => cached || new Response(
      '<html><body style="background:#0f172a;color:#fff;font-family:sans-serif;padding:24px;"><h2>Offline</h2><p>Reconnect to sync barcode scans with your inventory account.</p></body></html>',
      { headers: { 'Content-Type': 'text/html' } }
    )))
  );
});
