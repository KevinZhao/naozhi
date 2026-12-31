// session_stream.js — the selected session's subscription (S18, #3024): the
// key and node the server streams to this tab, the subscribe in flight, and
// the event cursor a resubscribe resumes after. event_stream.js's sessionFrames
// and session_list.js's frame handlers keep it current. A leaf like
// ws_manager.js: it imports contract.js, state.js and ws_manager.js only.
import { NZ_CONTRACT } from './contract.js';
import { selection, timers, transcript } from './state.js';
import { WS_STATES, wsm } from './ws_manager.js';

// INITIAL_HISTORY_LIMIT caps how many events the server sends on a fresh
// subscribe / first fetch. Keeps big sessions snappy on first paint; older
// pages load lazily via the "load earlier" button. Server caps at 500
// regardless (maxEventsPageLimit) so 100-500 is the effective window.
export const INITIAL_HISTORY_LIMIT = 100;

// CATCH_UP_CAP is how many events a catch-up can bring at most: the size of
// the server's in-memory log (ring.EventLog), and of a relayed frame.
const CATCH_UP_CAP = 500;

// leavesGap says whether events, what came from the cursor `after` on, lack
// some in between: a full log that no longer reaches back to the event at the
// cursor, which every catch-up brings again. Appended, they would read as if
// nothing were missing; the caller takes an opening page instead.
export function leavesGap(events, after) {
  return after > 0 && events.length >= CATCH_UP_CAP && events[0].time > after;
}

export const sessionStream = {
  subscribedKey: null,
  subscribedNode: null,
  lastEventTimeWs: 0,
  _initialSubscribe: false,
  _pendingSubscribeKey: null,
  _pendingSubscribeNode: null,
  _subscriptionSuspended: false,
  // since is when the last subscription was dropped: a state pushed before it
  // may be long over.
  since: 0,

  subscribe(key, node) {
    node = node || 'local';
    this._pendingSubscribeKey = key;
    this._pendingSubscribeNode = node;
    const msg = { type: NZ_CONTRACT.WS.subscribe, key: key };
    if (node && node !== 'local') msg.node = node;
    this._initialSubscribe = (this.lastEventTimeWs === 0);
    if (this.lastEventTimeWs > 0) {
      msg.after = this.lastEventTimeWs;
    } else {
      // Initial subscribe: ask for only the last INITIAL_HISTORY_LIMIT events.
      // Keeps the first frame fast on large sessions; older events are fetched
      // on demand via the "load earlier" button that calls GET
      // /api/sessions/events?before=..&limit=..
      msg.limit = INITIAL_HISTORY_LIMIT;
    }
    wsm.send(msg);
  },

  isSubscribed(key, node) { return !!key && this.subscribedKey === key && (this.subscribedNode || 'local') === (node || 'local'); },
  isPending(key, node) { return !!key && this._pendingSubscribeKey === key && (this._pendingSubscribeNode || 'local') === (node || 'local'); },
  // covers says whether key on node is subscribed or about to be.
  covers(key, node) { return this.isSubscribed(key, node) || this.isPending(key, node); },

  // onSubscribed books the server's subscribed frame when it answers the
  // subscribe in flight: a quick switch leaves the answer for the session left
  // still to come, and it must not pass for the one opened. With none in
  // flight, one about the open session counts too: a remote node's is fanned
  // out to every tab on the key as its link is rebuilt.
  onSubscribed(msg) {
    const node = msg.node || 'local';
    const answer = this.isPending(msg.key, node);
    if (!answer && (this._pendingSubscribeKey || msg.key !== selection.key || node !== selection.node)) return;
    this.subscribedKey = msg.key;
    this.subscribedNode = node;
    this._pendingSubscribeKey = null;
    this._pendingSubscribeNode = null;
    // Track whether the server started an eventPushLoop for this subscription.
    // "suspended" means the session had no process — no live events will arrive
    // until the process starts, at which point onSessionState triggers re-subscribe.
    this._subscriptionSuspended = (msg.reason === 'suspended');
  },

  // unsubscribe drops the subscription and the subscribe in flight, which the
  // server has taken or will: left alone it would stream to this tab unseen.
  unsubscribe() {
    const drop = (key, node) => {
      if (!key) return;
      const msg = { type: NZ_CONTRACT.WS.unsubscribe, key };
      if (node && node !== 'local') msg.node = node;
      wsm.send(msg);
    };
    drop(this.subscribedKey, this.subscribedNode);
    if (!this.isSubscribed(this._pendingSubscribeKey, this._pendingSubscribeNode)) drop(this._pendingSubscribeKey, this._pendingSubscribeNode);
    this.reset();
    this.lastEventTimeWs = 0;
  },

  // reset forgets the subscription and any subscribe in flight; the cursor
  // stays, so a later subscribe resumes after it.
  reset() {
    this.subscribedKey = null;
    this.subscribedNode = null;
    this._pendingSubscribeKey = null;
    this._pendingSubscribeNode = null;
    this.since = Date.now();
  },
};

// A fresh socket carries no subscription: resume the selected session's
// stream after the last event this tab holds, else from an initial page.
wsm.onReady(() => {
  if (timers.events) { clearInterval(timers.events); timers.events = null; }
  // The last socket's subscription would pass for this one's: a subscribe its
  // node is not back for yet is refused, and sessions_update must see none.
  sessionStream.reset();
  if (selection.key) {
    if (transcript.lastEventTime > 0 && sessionStream.lastEventTimeWs === 0) {
      sessionStream.lastEventTimeWs = transcript.lastEventTime;
    }
    sessionStream.subscribe(selection.key, selection.node);
  }
});
// wsm.disconnect() (a token change) ends in OFF: the server dropped both.
wsm.onStateChange((s) => { if (s === WS_STATES.OFF) sessionStream.reset(); });
