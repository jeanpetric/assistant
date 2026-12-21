// The Channels app's service worker: it only makes the app installable; every request goes to the
// network as without it (nothing is cached, so the app never runs stale code).
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', e => e.waitUntil(self.clients.claim()));
self.addEventListener('fetch', () => {});
