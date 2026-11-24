/* Task Crumb service worker: caches the app shell so the window opens even if
   the local server is restarting. Data (/api/*) is never cached — SQLite on disk
   is the single source of truth. */
const CACHE = 'taskcrumb-shell-v1';
const SHELL = [
  '/', '/index.html', '/app.css', '/app.js', '/manifest.webmanifest',
  '/icons/icon.svg', '/icons/icon-192.png', '/icons/icon-512.png',
  '/fonts/inter-var.woff2', '/fonts/jbm-400.woff2', '/fonts/jbm-700.woff2', '/fonts/oswald-700.woff2',
];

self.addEventListener('install', event => {
  event.waitUntil(
    caches.open(CACHE).then(cache =>
      // Fonts/PNGs may be absent (offline install) — cache what exists.
      Promise.allSettled(SHELL.map(url => cache.add(url)))
    ).then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', event => {
  event.waitUntil(
    caches.keys()
      .then(keys => Promise.all(keys.filter(k => k !== CACHE).map(k => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', event => {
  const req = event.request;
  const url = new URL(req.url);
  if (req.method !== 'GET' || url.origin !== self.location.origin || url.pathname.startsWith('/api/')) return;
  // Network-first so updates land immediately; cache is the fallback.
  event.respondWith(
    fetch(req)
      .then(res => {
        if (res.ok) {
          const copy = res.clone();
          caches.open(CACHE).then(cache => cache.put(req, copy));
        }
        return res;
      })
      .catch(() => caches.match(req, { ignoreSearch: true }).then(hit => hit || caches.match('/index.html')))
  );
});
