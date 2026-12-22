// Service worker: PWA installability, and Web Push (docs/rfc/web-push.md
// §3.5) — the only thing that runs while the installed app is closed.
// Bump SW_VERSION and drop stale nz-sw- caches if we ever add real caching,
// so existing users are never pinned on old UI.
//
// Deliberately no fetch listener: installability no longer needs one, and
// WebKit (iOS Safari / home-screen PWA) routes every subresource of a page
// controlled by a fetch-listening SW past its HTTP cache, re-downloading all
// immutable /static/ assets on each cold launch. Chromium skips an empty
// listener; WebKit does not.
const SW_VERSION = 'nz-sw-v1';

// ANSWER_MS is how long a clicked notification waits for the open page. The
// click lets us open or focus one window, for 2 seconds in WebKit.
const ANSWER_MS = 500;

self.addEventListener('install', (event) => {
  event.waitUntil(self.skipWaiting());
});

self.addEventListener('activate', (event) => {
  event.waitUntil((async () => {
    try {
      const names = await caches.keys();
      await Promise.all(
        names
          .filter((n) => n.startsWith('nz-sw-') && n !== SW_VERSION)
          .map((n) => caches.delete(n))
      );
    } catch (_) { /* caches unavailable — nothing to clean */ }
    await self.clients.claim();
  })());
});

self.addEventListener('push', (event) => {
  let m = null;
  try { m = event.data.json(); } catch (_) { /* told below */ }
  // Every push has to show something: iOS takes the subscription away after a
  // few that do not.
  if (!m || typeof m !== 'object' || !m.title) m = { title: '有新的通知', url: '/dashboard', keep_badge: true };
  event.waitUntil(Promise.all([show(m), setBadge(m)]));
});

const WEBKIT = /AppleWebKit/.test(self.navigator.userAgent) && !/Chrome\//.test(self.navigator.userAgent);

async function show(m) {
  try {
    // WebKit takes the tag but stacks them all the same (bug 258922). Others
    // replace quietly, and would alert again after a close.
    if (WEBKIT && m.id) (await self.registration.getNotifications({ tag: m.id })).forEach((n) => n.close());
  } catch (_) { /* two entries, then */ }
  try {
    await self.registration.showNotification(String(m.title), {
      body: String(m.body || ''),
      // A second push about the same item replaces the first.
      tag: m.id || undefined,
      icon: '/icons/icon-192.png',
      data: { url: m.url },
    });
  } catch (_) {
    await self.registration.showNotification('有新的通知');
  }
}

async function setBadge(m) {
  if (m.keep_badge || !self.navigator.setAppBadge) return;
  try {
    const n = Number(m.badge) || 0;
    await (n > 0 ? self.navigator.setAppBadge(n) : self.navigator.clearAppBadge());
  } catch (_) { /* the number is a hint; the notification is out */ }
}

self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  event.waitUntil(follow((event.notification.data || {}).url));
});

// follow brings the dashboard up on raw, a deep link into it. An open
// page is asked first and focused only once it answers: one the system froze
// never would, and focusing it uses up the click, so no window could be
// opened after.
async function follow(raw) {
  let url = new URL('/dashboard', self.location.origin);
  try {
    const u = new URL(raw, self.location.origin);
    if (u.origin === url.origin && u.pathname === url.pathname) url = u;
  } catch (_) { /* the dashboard itself */ }
  const open = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
  // Most recently focused first.
  const page = open.find((c) => new URL(c.url).pathname === '/dashboard');
  try {
    if (page && await answers(page, url.hash)) { await page.focus(); return; }
  } catch (_) { /* a window instead */ }
  try { await self.clients.openWindow(url.href); } catch (_) { /* refused: nothing left to try */ }
}

function answers(page, hash) {
  return new Promise((resolve) => {
    const ch = new MessageChannel();
    const done = (answered) => { clearTimeout(timer); ch.port1.close(); resolve(answered); };
    const timer = setTimeout(() => done(false), ANSWER_MS);
    ch.port1.onmessage = () => done(true);
    try { page.postMessage({ type: 'nz-open', hash }, [ch.port2]); } catch (_) { done(false); }
  });
}
