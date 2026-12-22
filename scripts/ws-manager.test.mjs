// node --test scripts/ws-manager.test.mjs
// ws_manager.js is a leaf, so node imports it as is;
// only WebSocket and location are stubbed, before the import (CI does not pin
// a node version, and a newer one ships its own WebSocket). Each test takes a
// fresh module instance, so registrations and state do not leak between them.
import { test, mock } from 'node:test';
import assert from 'node:assert/strict';

const sockets = [];
class FakeSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  constructor(url) { this.url = url; this.readyState = FakeSocket.CONNECTING; this.sent = []; this.closed = false; sockets.push(this); }
  send(data) { this.sent.push(JSON.parse(data)); }
  close() { this.closed = true; }
}
globalThis.WebSocket = FakeSocket;
globalThis.location = { protocol: 'http:', host: 'nz.test' };

let seq = 0;
const fresh = async () => (await import('../internal/server/static/ws_manager.js?i=' + (++seq)));
const open = (wsm) => { wsm.conn = new FakeSocket('ws://x'); wsm.conn.readyState = FakeSocket.OPEN; return wsm.conn; };

test('claims run in registration order, the first match wins, and claims go before the fallback', async () => {
  const { wsm } = await fresh();
  const got = [];
  wsm.on('history', (msg) => got.push('fallback:' + msg.key));
  wsm.on('history', (msg) => got.push('first:' + msg.key), (msg) => msg.key.startsWith('cron:'));
  wsm.on('history', (msg) => got.push('second:' + msg.key), () => true);
  wsm.onMessage({ type: 'history', key: 'cron:1' });
  wsm.onMessage({ type: 'history', key: 'plain' });
  assert.deepEqual(got, ['first:cron:1', 'second:plain']);
});

test('the fallback runs when no claim matches', async () => {
  const { wsm } = await fresh();
  const got = [];
  wsm.on('event', (msg) => got.push('claim'), () => false);
  wsm.on('event', (msg) => got.push('fallback:' + msg.key));
  wsm.onMessage({ type: 'event', key: 'k' });
  assert.deepEqual(got, ['fallback:k']);
});

test('a second fallback for a type throws; claims may be many', async () => {
  const { wsm } = await fresh();
  wsm.on('event', () => {});
  wsm.on('event', () => {}, () => true);
  wsm.on('event', () => {}, () => true);
  assert.throws(() => wsm.on('event', () => {}), /event already has a handler/);
});

test('an unknown frame type throws at registration', async () => {
  const { wsm } = await fresh();
  assert.throws(() => wsm.on('no_such_frame', () => {}), /unknown frame type no_such_frame/);
});

test('an unregistered type, or one no handler takes, is dropped', async () => {
  const { wsm } = await fresh();
  wsm.on('event', () => { throw new Error('must not run'); }, () => false);
  assert.doesNotThrow(() => wsm.onMessage({ type: 'history' }));
  assert.doesNotThrow(() => wsm.onMessage({ type: 'no_such_frame' }));
  assert.doesNotThrow(() => wsm.onMessage({ type: 'event' }));
});

test('auth_ok: CONNECTED, backoff reset and ping before the onReady callbacks, which run in order and see the frame', async () => {
  const { wsm, WS_STATES } = await fresh();
  open(wsm);
  wsm.backoff = 16000;
  const got = [];
  wsm.onStateChange((s, prev) => got.push(`state ${prev}->${s} ever=${wsm._everConnected}`));
  wsm.onReady(() => got.push(`ready1 ${wsm.state} backoff=${wsm.backoff} ping=${wsm.pingTimer !== null}`));
  wsm.onReady((msg) => got.push('ready2 ' + msg.asset_version));
  try {
    wsm.onMessage({ type: 'auth_ok', asset_version: 'v1' });
  } finally {
    wsm.cleanup(); // the ping interval would keep node alive past a failure
  }
  assert.deepEqual(got, ['state off->connected ever=false', 'ready1 connected backoff=1000 ping=true', 'ready2 v1']);
  assert.equal(wsm.state, WS_STATES.CONNECTED);
  assert.equal(wsm._everConnected, true, 'set after the CONNECTED listeners ran');
});

test('auth_fail: the onAuthFail callbacks see the frame before the socket closes', async () => {
  const { wsm } = await fresh();
  const conn = open(wsm);
  const got = [];
  wsm.onAuthFail((msg) => got.push(`${msg.error} closed=${conn.closed}`));
  wsm.onMessage({ type: 'auth_fail', error: 'too many attempts' });
  assert.deepEqual(got, ['too many attempts closed=false']);
  assert.equal(conn.closed, true);
});

test('setState stamps _disconnectedSince on leaving CONNECTED and on a cold start, never for OFF, and clears it on CONNECTED', async () => {
  const { wsm, WS_STATES } = await fresh();
  mock.timers.enable({ apis: ['Date'], now: 1000 });
  try {
    wsm.setState(WS_STATES.OFF);
    assert.equal(wsm._disconnectedSince, 0, 'OFF is pre-boot, not an outage');
    wsm.setState(WS_STATES.CONNECTING);
    assert.equal(wsm._disconnectedSince, 1000, 'cold start arms from the first attempt');
    mock.timers.tick(500);
    wsm.setState(WS_STATES.AUTH);
    assert.equal(wsm._disconnectedSince, 1000, 'an outage in progress keeps its start');
    wsm.setState(WS_STATES.CONNECTED);
    assert.equal(wsm._disconnectedSince, 0);
    mock.timers.tick(500);
    wsm.setState(WS_STATES.DISCONNECTED);
    assert.equal(wsm._disconnectedSince, 2000, 'leaving CONNECTED stamps the clock');
  } finally {
    mock.timers.reset();
  }
});

test('while the auth block holds, connect does not dial and the reconnect waits out the deadline', async () => {
  const { wsm } = await fresh();
  mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 10000 });
  try {
    const before = sockets.length;
    wsm._authBlockUntil = 15000;
    wsm.connect();
    assert.equal(sockets.length, before, 'no dial inside the lockout');
    assert.notEqual(wsm.reconnectTimer, null);
    mock.timers.tick(4999);
    assert.equal(sockets.length, before, 'no dial before the deadline, whatever the backoff');
    mock.timers.tick(501); // the deadline plus the largest jitter
    assert.equal(sockets.length, before + 1, 'dials once the block has passed');
    assert.equal(sockets[sockets.length - 1].url, 'ws://nz.test/ws');
  } finally {
    mock.timers.reset();
  }
});

test('disconnect cancels the reconnect, closes the socket and ends OFF', async () => {
  const { wsm, WS_STATES } = await fresh();
  const conn = open(wsm);
  wsm.reconnectTimer = setTimeout(() => assert.fail('reconnect must be cancelled'), 1);
  const got = [];
  wsm.onStateChange((s) => got.push(s));
  wsm.disconnect();
  assert.equal(conn.closed, true);
  assert.equal(wsm.conn, null);
  assert.equal(wsm.reconnectTimer, null);
  assert.deepEqual(got, [WS_STATES.OFF]);
});

test('after disconnect()+connect(), the old socket\'s late close leaves the new connection alone', async () => {
  const { wsm, WS_STATES } = await fresh();
  try {
    wsm.connect();
    const old = sockets[sockets.length - 1];
    old.readyState = FakeSocket.OPEN;
    old.onopen();
    wsm.onMessage({ type: 'auth_ok' });
    // saveToken: re-dial with the new token while the old socket is still open.
    wsm.disconnect();
    wsm.connect();
    const cur = sockets[sockets.length - 1];
    assert.notEqual(cur, old);
    cur.readyState = FakeSocket.OPEN;
    cur.onopen();
    cur.onmessage({ data: JSON.stringify({ type: 'auth_ok' }) });
    assert.equal(wsm.state, WS_STATES.CONNECTED);
    const ping = wsm.pingTimer;
    assert.notEqual(ping, null);
    // The old socket's close lands only now, after the new auth_ok.
    old.onclose();
    assert.equal(wsm.state, WS_STATES.CONNECTED, 'a stale close must not mark a live connection DISCONNECTED');
    assert.equal(wsm.pingTimer, ping, 'a stale close must not stop the new connection\'s ping');
    assert.equal(wsm.reconnectTimer, null, 'a stale close must not schedule a reconnect');
    // And a stale frame from the old socket is not dispatched.
    const got = [];
    wsm.on('event', (msg) => got.push(msg.key));
    old.onmessage({ data: JSON.stringify({ type: 'event', key: 'stale' }) });
    assert.deepEqual(got, []);
  } finally {
    wsm.cleanup();
    if (wsm.reconnectTimer) clearTimeout(wsm.reconnectTimer);
  }
});

// --- liveness: check / wake / settled ---

const CLOCK = { apis: ['Date', 'setTimeout', 'setInterval'], now: 100000 };
const last = () => sockets[sockets.length - 1];
const pings = (ws) => ws.sent.filter((m) => m.type === 'ping').length;
const reply = (ws, msg) => ws.onmessage({ data: JSON.stringify(msg) });

// clocked runs fn on a fresh wsm under a fake clock; up() dials it through to
// CONNECTED. The page's own console.warn on a redial is expected here.
async function clocked(fn) {
  const { wsm, WS_STATES } = await fresh();
  mock.timers.enable(CLOCK);
  const warn = mock.method(console, 'warn', () => {});
  const up = () => {
    wsm.connect();
    const ws = last();
    ws.readyState = FakeSocket.OPEN;
    ws.onopen();
    reply(ws, { type: 'auth_ok' });
    assert.equal(wsm.state, WS_STATES.CONNECTED);
    return ws;
  };
  try {
    await fn({ wsm, WS_STATES, up, tick: (ms) => mock.timers.tick(ms) });
  } finally {
    wsm.disconnect();
    warn.mock.restore();
    mock.timers.reset();
  }
}
const resolved = async (p) => {
  let done = false;
  p.then(() => { done = true; });
  await Promise.resolve(); await Promise.resolve();
  return done;
};

test('wake: any frame within the deadline keeps the socket, even one answering only the second ping', async () => {
  await clocked(async ({ wsm, up, tick }) => {
    const ws = up();
    wsm.wake();
    assert.equal(pings(ws), 1);
    tick(2000);
    assert.equal(pings(ws), 2, 'the first may have been dropped by the send limiter');
    reply(ws, { type: 'event', key: 'k' });
    tick(20000);
    assert.equal(wsm.conn, ws);
    assert.equal(ws.closed, false);
  });
});

test('wake: a silent socket is replaced at once, and its late events touch nothing', async () => {
  await clocked(async ({ wsm, WS_STATES, up, tick }) => {
    const ws = up();
    const states = [];
    wsm.onStateChange((s) => states.push(s));
    wsm.wake();
    tick(3999);
    assert.equal(wsm.conn, ws);
    tick(1);
    assert.equal(ws.closed, true);
    assert.notEqual(last(), ws);
    assert.equal(wsm.conn, last());
    assert.deepEqual(states, [WS_STATES.DISCONNECTED, WS_STATES.CONNECTING]);
    ws.onclose();
    assert.equal(wsm.state, WS_STATES.CONNECTING);
    assert.equal(wsm.reconnectTimer, null);
  });
});

test('the periodic ping replaces a socket that stops answering', async () => {
  await clocked(async ({ wsm, up, tick }) => {
    const ws = up();
    tick(30000);
    assert.equal(pings(ws), 1);
    reply(ws, { type: 'pong' });
    tick(30000);
    assert.equal(wsm.conn, ws, 'answered: kept');
    tick(10000);
    assert.notEqual(wsm.conn, ws, 'silent: replaced');
  });
});

test('a deadline that fires late, after a suspension, checks again instead of redialing', async () => {
  await clocked(async ({ wsm, up, tick }) => {
    const ws = up();
    wsm.wake();
    const waiting = wsm.settled();
    // The page was frozen past the deadline: the clock is far ahead when the timer runs.
    const real = Date.now;
    Date.now = () => real() + 60000;
    try { tick(4000); } finally { Date.now = real; }
    assert.equal(wsm.conn, ws);
    assert.equal(await resolved(waiting), false, 'still no verdict');
    reply(ws, { type: 'pong' });
    assert.equal(await resolved(waiting), true);
    tick(10000);
    assert.equal(wsm.conn, ws);
  });
});

test('a dial that hangs, before or after it opens, is given up and retried by the backoff', async () => {
  await clocked(async ({ wsm, WS_STATES, tick }) => {
    for (const opens of [false, true]) {
      wsm.disconnect();
      wsm.backoff = 2000;
      wsm.connect();
      const ws = last();
      if (opens) { ws.readyState = FakeSocket.OPEN; ws.onopen(); }
      tick(10000);
      assert.equal(ws.closed, true);
      assert.equal(wsm.state, WS_STATES.DISCONNECTED);
      assert.equal(last(), ws, 'no tight redial loop');
      tick(2500); // the backoff plus the largest jitter
      assert.notEqual(last(), ws);
    }
  });
});

test('wake dials at once during a backoff, replaces an old dial, leaves a fresh one and a lockout alone', async () => {
  await clocked(async ({ wsm, up, tick }) => {
    const ws = up();
    wsm.backoff = 30000;
    ws.readyState = 3;
    ws.onclose();
    assert.notEqual(wsm.reconnectTimer, null);
    wsm.wake();
    const second = last();
    assert.notEqual(second, ws);
    assert.equal(wsm.reconnectTimer, null);
    assert.equal(wsm.backoff, 1000);
    tick(1000);
    wsm.wake();
    assert.equal(last(), second, 'a dial 1s old goes on');
    tick(2500);
    wsm.wake();
    assert.notEqual(last(), second, 'a dial over 3s old is replaced');
    assert.equal(second.closed, true);

    const third = last();
    wsm._authBlockUntil = Date.now() + 60000;
    tick(5000);
    wsm.wake();
    assert.equal(last(), third, 'no dial inside the lockout');
  });
});

test('wake before the first dial, or after disconnect(), does nothing', async () => {
  await clocked(async ({ wsm }) => {
    const n = sockets.length;
    wsm.wake();
    assert.equal(sockets.length, n);
  });
});

test('rest: a send waiting for the check finds no socket to write to; one is dialed again', async () => {
  await clocked(async ({ wsm, up, tick }) => {
    const ws = up();
    wsm.wake();
    const sent = wsm.settled().then(() => wsm.isConnected() || wsm.send({ type: 'send' }));
    wsm.rest();
    assert.equal(await sent, false);
    assert.equal(ws.sent.some((m) => m.type === 'send'), false);
    tick(1500);
    assert.notEqual(wsm.conn, ws);
    assert.ok(wsm.conn);
  });
});

test('rest keeps a socket nothing waits on, without pings, and leaves a dial its deadline', async () => {
  await clocked(async ({ wsm, up, tick }) => {
    const ws = up();
    wsm.wake();
    wsm.rest();
    const n = pings(ws);
    tick(120000);
    assert.equal(wsm.conn, ws);
    assert.equal(pings(ws), n);
    ws.readyState = 3; // CLOSED
    ws.onclose();
    tick(1500);
    const dial = last();
    assert.notEqual(dial, ws);
    wsm.rest();
    wsm.wake();
    tick(10000);
    tick(3000);
    assert.notEqual(last(), dial, 'the hung dial was given up');
  });
});

test('settled resolves at once with no waking check, and on every end of one', async () => {
  await clocked(async ({ wsm, up, tick }) => {
    const ends = {
      frame: (ws) => reply(ws, { type: 'pong' }),
      abandoned: () => tick(4000),
      closed: (ws) => ws.onclose(),
      disconnected: () => wsm.disconnect(),
      hidden: () => wsm.rest(),
    };
    for (const [name, end] of Object.entries(ends)) {
      wsm.disconnect();
      const ws = up();
      assert.equal(await resolved(wsm.settled()), true, name + ': nothing to wait for');
      wsm.wake();
      const p = wsm.settled();
      assert.equal(await resolved(p), false, name + ': waits');
      end(ws);
      assert.equal(await resolved(p), true, name);
    }
  });
});
