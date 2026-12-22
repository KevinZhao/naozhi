// ws_manager.js — the dashboard's WebSocket: dial, auth, backoff and
// reconnect, ping, send, and the receive dispatch table. Business state lives
// with its owner (session_stream.js, cron_live.js, dashboard.js), which
// registers frame handlers with wsm.on and lifecycle callbacks with onReady /
// onStateChange / onAuthFail. A leaf: it imports only contract.js, so any
// module and node can import it.
import { NZ_CONTRACT } from './contract.js';

export const WS_STATES = { OFF: 'off', CONNECTING: 'connecting', AUTH: 'authenticating', CONNECTED: 'connected', DISCONNECTED: 'disconnected' };

// How long a socket may stay silent before it is given up: from the dial to
// auth_ok, after the periodic ping, and after the page came back.
const DIAL_MS = 10000;
const PONG_MS = 10000;
const WAKE_MS = 4000;
const PING_EVERY_MS = 30000;
// A dial this old when the page wakes started on a network that may be gone.
const STALE_DIAL_MS = 3000;
// A deadline that fires this late means the page was suspended or blocked, and
// the answer may be queued behind the timer.
const LATE_MS = 1000;

export const wsm = {
  conn: null,
  state: WS_STATES.OFF,
  backoff: 1000,
  maxBackoff: 30000,
  reconnectTimer: null,
  pingTimer: null,
  // _everConnected tells the first handshake from a reconnect; setState sets
  // it after the CONNECTED listeners ran, so they see the old value.
  _everConnected: false,
  // _authBlockUntil is a unix-ms deadline set by startWSAuthRetryCountdown
  // from a rate-limited auth_fail's retry_after. Until then connect() skips
  // dialing and scheduleReconnect() waits for it, so the reconnect loop does
  // not keep hitting the same 429 and adding lockout events.
  _authBlockUntil: 0,
  // _disconnectedSince is the wall-clock ms the current outage began (0 while
  // connected), maintained by setState; updateStatusBar renders it as the
  // "已断开 N 秒/分" hint.
  _disconnectedSince: 0,
  _dialedAt: 0,
  // _check is the running liveness check {waking, retry, timer}, or null;
  // _waiters are the settled() promises a waking one holds.
  _check: null,
  _waiters: [],
  // Lifecycle callbacks, each run in registration order: _ready(msg) after
  // auth_ok's core, _stateChange(s, prev) on every setState, _authFail(msg)
  // before an auth_fail closes the socket.
  _ready: [],
  _stateChange: [],
  _authFail: [],

  connect() {
    if (this.conn && (this.conn.readyState === WebSocket.OPEN || this.conn.readyState === WebSocket.CONNECTING)) return;
    // Respect the auth rate-limit gate: skip the dial if we're still within
    // the lockout window. scheduleReconnect re-arms a timer pointing at the
    // deadline so we come back exactly when the server says we can.
    if (this._authBlockUntil > 0 && Date.now() < this._authBlockUntil) {
      this.scheduleReconnect();
      return;
    }

    this.setState(WS_STATES.CONNECTING);
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const ws = new WebSocket(proto + '//' + location.host + '/ws');
    this.conn = ws;
    this._dialedAt = Date.now();
    this.check(DIAL_MS);

    // Each handler first checks it still belongs to this.conn: after
    // disconnect()+connect() (a re-entered token) the old socket's close
    // arrives late — up to the browser's closing-handshake timeout on a dead
    // path — and must not clear the new connection's ping or leave the state
    // DISCONNECTED under a live, authenticated socket.
    ws.onopen = () => {
      if (this.conn !== ws) return;
      this.setState(WS_STATES.AUTH);
      ws.send(JSON.stringify({ type: NZ_CONTRACT.WS.auth }));
    };

    ws.onmessage = (evt) => {
      if (this.conn !== ws) return;
      this.endCheck();
      try { this.onMessage(JSON.parse(evt.data)); }
      catch (err) { console.error('ws parse error:', err); }
    };

    ws.onclose = () => {
      if (this.conn !== ws) return;
      this.cleanup();
      this.setState(WS_STATES.DISCONNECTED);
      this.scheduleReconnect();
    };

    ws.onerror = () => {};
  },

  cleanup() {
    if (this.pingTimer) { clearInterval(this.pingTimer); this.pingTimer = null; }
    this.endCheck();
  },

  // check gives the socket ms to deliver a frame, any frame, and abandons it
  // otherwise: a socket whose network went away still reports OPEN. It pings
  // twice, as the server drops a ping that finds the send limiter empty.
  check(ms, waking = false) {
    if (!this.conn || (this._check && this._check.waking)) return;
    this.endCheck();
    this.armCheck(ms, waking);
  },

  armCheck(ms, waking) {
    const ping = () => { if (this.isConnected()) this.send({ type: NZ_CONTRACT.WS.ping }); };
    const due = Date.now() + ms;
    ping();
    this._check = {
      waking,
      retry: setTimeout(ping, ms / 2),
      timer: setTimeout(() => {
        if (Date.now() - due > LATE_MS) this.armCheck(ms, waking);
        else this.abandon(ms);
      }, ms),
    };
  },

  // endCheck ends the running check, however it ended, and lets the sends that
  // waited for it go.
  endCheck() {
    if (this._check) { clearTimeout(this._check.retry); clearTimeout(this._check.timer); this._check = null; }
    this._waiters.splice(0).forEach((resolve) => resolve());
  },

  // settled resolves once a waking check has ended, at once with none running.
  // A frame written meanwhile may go into a dead socket and be lost.
  settled() {
    if (!this._check || !this._check.waking) return Promise.resolve();
    return new Promise((resolve) => this._waiters.push(resolve));
  },

  // drop lets go of the socket without waiting for its close, which a dead
  // network can hold back for a minute.
  drop() {
    const ws = this.conn;
    this.conn = null;
    this.cleanup();
    if (ws) ws.close();
    this.setState(WS_STATES.DISCONNECTED);
  },

  // rest is for a page going to the background: no ping wakes the radio, and
  // a dial keeps its deadline. A check that sends wait for has no verdict to
  // give them now, so the socket goes and they leave over HTTP.
  rest() {
    if (this.pingTimer) { clearInterval(this.pingTimer); this.pingTimer = null; }
    if (this._waiters.length) { this.drop(); this.scheduleReconnect(); }
    else if (this.isConnected()) this.endCheck();
  },

  // abandon replaces a silent socket: at once when it had been up, by the
  // backoff when it never got through its handshake.
  abandon(ms) {
    console.warn('ws: no frame in ' + ms + 'ms, redialing');
    const wasUp = this.isConnected();
    this.drop();
    if (!wasUp) { this.scheduleReconnect(); return; }
    this.backoff = 1000;
    this.connect();
  },

  // wake is for a page that came back (visible again, back online, 重连): it
  // checks a live socket and redials a lost one without waiting out the
  // backoff. In an auth lockout the pending timer dials at the deadline.
  wake() {
    if (this.state === WS_STATES.OFF) return;
    const ws = this.conn;
    const open = !!ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING);
    if (open && this.isConnected()) {
      if (!this.pingTimer) this.startPing();
      this.check(WAKE_MS, true);
      return;
    }
    if (Date.now() < this._authBlockUntil) return;
    if (open && Date.now() - this._dialedAt < STALE_DIAL_MS) return;
    if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
    if (open || this.isConnected()) this.drop();
    this.backoff = 1000;
    this.connect();
  },

  disconnect() {
    if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
    this.cleanup();
    if (this.conn) { this.conn.close(); this.conn = null; }
    this.setState(WS_STATES.OFF);
  },

  scheduleReconnect() {
    if (this.reconnectTimer) return;
    // The later of the backoff delay and the auth-block deadline: never dial
    // into an active rate-limit lockout.
    const now = Date.now();
    const authGap = Math.max(0, this._authBlockUntil - now);
    // 0-500ms of additive jitter, so tabs dropped by one server restart do
    // not redial on the same tick and swamp the upgrade limiter.
    const jitter = Math.floor(Math.random() * 500);
    const delay = Math.max(this.backoff, authGap) + jitter;
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delay);
    this.backoff = Math.min(this.backoff * 2, this.maxBackoff);
  },

  // _frames is the receive dispatch table: an outbound NZ_CONTRACT.WS type to
  // its claims (handlers with a `when`, tried in registration order, the first
  // match wins) and its one unconditional handler, run when no claim matches.
  // No match, or an unregistered type, drops the frame.
  _frames: new Map(),

  on(type, fn, when) {
    if (!Object.hasOwn(NZ_CONTRACT.WS, type)) throw new Error('wsm.on: unknown frame type ' + type);
    const t = this._frames.get(type) || { claims: [], fallback: null };
    if (when) t.claims.push({ fn, when });
    else if (t.fallback) throw new Error('wsm.on: ' + type + ' already has a handler');
    else t.fallback = fn;
    this._frames.set(type, t);
  },

  onReady(fn) { this._ready.push(fn); },
  onStateChange(fn) { this._stateChange.push(fn); },
  onAuthFail(fn) { this._authFail.push(fn); },

  onMessage(msg) {
    const t = this._frames.get(msg.type);
    if (!t) return;
    const c = t.claims.find((x) => x.when(msg));
    if (c) c.fn(msg);
    else if (t.fallback) t.fallback(msg);
  },

  startPing() {
    if (this.pingTimer) clearInterval(this.pingTimer);
    this.pingTimer = setInterval(() => this.check(PONG_MS), PING_EVERY_MS);
  },

  send(msg) {
    if (this.conn && this.conn.readyState === WebSocket.OPEN) {
      this.conn.send(JSON.stringify(msg));
      return true;
    }
    return false;
  },

  setState(s) {
    const prev = this.state;
    this.state = s;
    // Arm the outage clock on leaving CONNECTED, or on the first dial of a
    // page that never connected; `=== 0` keeps a backoff cycle from
    // restarting it. Entering CONNECTED clears it.
    if (s === WS_STATES.CONNECTED) {
      this._disconnectedSince = 0;
    } else if (prev === WS_STATES.CONNECTED && this._disconnectedSince === 0) {
      // Just left a healthy connection — stamp the wall clock.
      this._disconnectedSince = Date.now();
    } else if (this._disconnectedSince === 0 && s !== WS_STATES.OFF) {
      // Never connected: OFF, the synthetic initial state, is not an outage.
      this._disconnectedSince = Date.now();
    }
    this._stateChange.forEach((fn) => fn(s, prev));
    if (s === WS_STATES.CONNECTED) this._everConnected = true;
  },

  isConnected() { return this.state === WS_STATES.CONNECTED; }
};

wsm.on(NZ_CONTRACT.WS.auth_ok, (msg) => {
  wsm.setState(WS_STATES.CONNECTED);
  wsm.backoff = 1000;
  wsm.startPing();
  wsm._ready.forEach((fn) => fn(msg));
});
wsm.on(NZ_CONTRACT.WS.auth_fail, (msg) => {
  wsm._authFail.forEach((fn) => fn(msg));
  wsm.conn.close();
});
wsm.on(NZ_CONTRACT.WS.pong, () => {});
