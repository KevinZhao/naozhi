// node --test scripts/sw.test.mjs
// sw.js against a stub of the service worker scope: what a push shows, and
// which window a clicked notification brings up.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

const SRC = fs.readFileSync(new URL('../internal/server/static/sw.js', import.meta.url), 'utf8');
const ORIGIN = 'https://nz.example';

// worker loads sw.js; over replaces parts of the scope. calls is what it did,
// in order.
function worker(over = {}) {
  const calls = [];
  const on = {};
  const self = {
    location: { origin: ORIGIN },
    addEventListener: (type, fn) => { on[type] = fn; },
    registration: {
      getNotifications: async ({ tag }) => [{ close: () => calls.push(['closed', tag]) }],
      showNotification: async (title, opts = {}) => {
        if (over.refuseShow && opts.tag) throw new Error('no');
        calls.push(['show', title, opts.body, opts.tag, opts.data && opts.data.url]);
      },
    },
    navigator: over.noBadge ? { userAgent: '' } : {
      userAgent: over.ua || 'Mozilla/5.0 AppleWebKit/537.36 Chrome/145.0.0.0 Safari/537.36',
      setAppBadge: async (n) => { if (over.refuseBadge) throw new Error('no'); calls.push(['badge', n]); },
      clearAppBadge: async () => { calls.push(['badge', 0]); },
    },
    clients: {
      matchAll: async () => over.pages || [],
      openWindow: async (url) => { calls.push(['open', url]); },
    },
  };
  vm.runInNewContext(SRC, { self, URL, MessageChannel, setTimeout, clearTimeout, caches: {}, console });
  const fire = async (type, event) => {
    let work;
    on[type]({ ...event, waitUntil: (p) => { work = p; } });
    await work;
  };
  return {
    on, calls,
    push: (data) => fire('push', { data }),
    click: (url) => fire('notificationclick', { notification: { data: { url }, close: () => calls.push(['close']) } }),
  };
}

const json = (v) => ({ json: () => JSON.parse(JSON.stringify(v)) });

// page is an open window; answer: it takes the message.
function page(calls, { url = ORIGIN + '/dashboard', answer = true, refuseFocus = false, broken = false } = {}) {
  return {
    url,
    postMessage: (m, [port]) => { if (broken) throw new Error('no'); calls.push(['ask', m.type, m.hash]); if (answer) port.postMessage(true); },
    focus: async () => { calls.push(['focus']); if (refuseFocus) throw new Error('no'); },
  };
}

test('a push shows its notification and sets the badge', async () => {
  const w = worker();
  await w.push(json({ id: 'in_1', title: '等你回答', body: '有提问', url: '/dashboard#planner&item=in_1', badge: 3 }));
  assert.deepEqual(w.calls, [['show', '等你回答', '有提问', 'in_1', '/dashboard#planner&item=in_1'], ['badge', 3]]);
  const none = worker();
  await none.push(json({ title: 'x', url: '/dashboard', badge: 0 }));
  assert.deepEqual(none.calls[1], ['badge', 0]);
  const keep = worker();
  await keep.push(json({ id: 'test', title: 'x', url: '/dashboard', badge: 0, keep_badge: true }));
  assert.equal(keep.calls.length, 1);
});

test('every push shows something', async () => {
  for (const data of [null, { json: () => { throw new SyntaxError('x'); } }, json(null), json('x'), json({ badge: 2 })]) {
    const w = worker();
    await w.push(data);
    assert.deepEqual(w.calls.map((c) => c.slice(0, 2)), [['show', '有新的通知']]);
  }
  const refused = worker({ refuseShow: true });
  await refused.push(json({ id: 'a', title: 't', badge: 1 }));
  assert.ok(refused.calls.some((c) => c[0] === 'show'));
  for (const over of [{ refuseBadge: true }, { noBadge: true }]) {
    const w = worker(over);
    await w.push(json({ title: 't', badge: 1 }));
    assert.deepEqual(w.calls.map((c) => c[0]), ['show']);
  }
});

test('a click goes to the open page once it answers', async () => {
  const pages = [];
  const w = worker({ pages });
  pages.push(page(w.calls, { url: ORIGIN + '/api/x' }), page(w.calls));
  await w.click('/dashboard#session=k&item=in_1');
  assert.deepEqual(w.calls, [['close'], ['ask', 'nz-open', '#session=k&item=in_1'], ['focus']]);
});

test('no answer, no page or no focus: a window, never a focus before it that worked', async () => {
  const url = ORIGIN + '/dashboard#planner';
  for (const [opts, want] of [
    [{ answer: false }, [['ask', 'nz-open', '#planner'], ['open', url]]],
    [{ refuseFocus: true }, [['ask', 'nz-open', '#planner'], ['focus'], ['open', url]]],
    [{ broken: true }, [['open', url]]],
    [null, [['open', url]]],
  ]) {
    const pages = [];
    const w = worker({ pages });
    if (opts) pages.push(page(w.calls, opts));
    const start = Date.now();
    await w.click('/dashboard#planner');
    assert.deepEqual(w.calls.slice(1), want);
    assert.ok(Date.now() - start < 1500);
  }
});

test('a link elsewhere opens the dashboard', async () => {
  for (const url of ['https://evil.example/x', '//evil.example/x', 'javascript:alert(1)', 'http://[', undefined]) {
    const w = worker();
    await w.click(url);
    assert.deepEqual(w.calls[1], ['open', ORIGIN + '/dashboard'], String(url));
  }
});

test('no fetch listener', () => {
  assert.deepEqual(Object.keys(worker().on).sort(), ['activate', 'install', 'notificationclick', 'push']);
});

test('WebKit does not replace by tag: the one shown before is closed', async () => {
  const push = json({ id: 'in_1', title: 't', url: '/dashboard', badge: 1 });
  const ios = worker({ ua: 'Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148' });
  await ios.push(push);
  assert.deepEqual(ios.calls.filter((c) => c[0] !== 'badge').map((c) => c[0]), ['closed', 'show']);
  const chrome = worker();
  await chrome.push(push);
  assert.ok(!chrome.calls.some((c) => c[0] === 'closed'));
});
