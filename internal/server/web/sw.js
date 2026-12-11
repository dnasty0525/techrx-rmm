// TechRx RMM service worker: makes the console installable and lets the
// app shell open offline. Network-first, so updates show immediately; live
// data (/api, websockets, portal, downloads) is never cached.
const CACHE = 'rmm-shell-v1';
const SHELL = ['/', '/index.html', '/app.css', '/app.js', '/manifest.webmanifest',
  '/icons/icon-192.png', '/icons/icon-512.png', '/icons/apple-touch-icon.png', '/offline.html'];

self.addEventListener('install', e => {
  e.waitUntil(caches.open(CACHE).then(c => c.addAll(SHELL)).then(() => self.skipWaiting()));
});
self.addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(keys => Promise.all(keys.filter(k => k !== CACHE).map(k => caches.delete(k))))
    .then(() => self.clients.claim()));
});
self.addEventListener('fetch', e => {
  const url = new URL(e.request.url);
  if (e.request.method !== 'GET' || url.origin !== location.origin) return;
  const shell = SHELL.includes(url.pathname) || url.pathname.startsWith('/icons/');
  if (!shell && e.request.mode !== 'navigate') return; // API, portal, downloads: straight to network
  e.respondWith(
    fetch(e.request).then(r => {
      if (r.ok && shell) { const copy = r.clone(); caches.open(CACHE).then(c => c.put(e.request, copy)); }
      return r;
    }).catch(async () => (await caches.match(e.request)) || (e.request.mode === 'navigate' ? caches.match('/offline.html') : Response.error()))
  );
});
