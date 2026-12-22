// unacked_sends.js — text sent over the socket and not yet acknowledged
// (docs/rfc/mobile-pwa-basics.md B5). A frame written into a socket whose
// network is gone leaves no trace, and its text already left the box: until
// the ack comes the text is held here, as data, so a repaint or a session
// switch loses nothing. A connection lost first makes it "lost": unconfirmed,
// until the session's log shows it. Nothing is sent again by itself, as the
// server does not dedup a local send.
// A leaf, so node tests can import it.

// MAX_RUNES and COALESCED mirror how the server logs a user message
// (clievent.EventDetailMaxRunes, turn/coalesce.go): cut with "...", and
// several queued ones as one, each under its "[HH:MM] ".
const MAX_RUNES = 2000;
const COALESCED = '[以下是用户在你处理上一条消息期间追加发送的内容]';
const SEGMENT = /\n\[\d\d:\d\d\] /;

// sends: send id -> {id, s, text, after, lost, maybe}, oldest first. s is the
// session's sid; after the server time of the last event the page had by then,
// never the phone's clock; maybe: the log cannot tell.
const sends = new Map();

export function holdSend(id, s, text, after) {
  sends.set(id, { id, s, text, after: after || 0, lost: false, maybe: false });
}

// settleHeld forgets send id and returns it, undefined when not held.
export function settleHeld(id) {
  const d = sends.get(id);
  sends.delete(id);
  return d;
}

export const forgetHeld = (s) => { for (const d of heldOf(s)) sends.delete(d.id); };
export const heldOf = (s) => [...sends.values()].filter((d) => d.s === s);
export const heldSends = () => [...sends.values()];
export const lostOf = (s) => heldOf(s).filter((d) => d.lost);
export function loseHeld() { for (const d of sends.values()) d.lost = true; }

const cut = (t) => { const r = Array.from(t); return r.length > MAX_RUNES ? r.slice(0, MAX_RUNES).join('') + '...' : t; };
const plain = (t) => t.trim().replace(/^\/urgent\s+/i, '');

// logged splits a logged user message into the texts sent; short says the log
// cut some of them off.
function logged(detail) {
  const d = String(detail || '');
  if (!d.startsWith(COALESCED)) return { texts: [d.trim()], short: false };
  const texts = d.split(SEGMENT).slice(1).map((t) => t.replace(/\n\[系统\] [^\n]*\n?$/, '').trim());
  return { texts, short: Array.from(d).length > MAX_RUNES && d.endsWith('...') };
}

// echoes says whether text is among what a logged user message holds. Equal,
// not contained: a later "继续做第二步" is not a lost "继续".
export const echoes = (detail, text) => logged(detail).texts.includes(cut(plain(text)).trim());

// confirmHeld takes session s's events and forgets the held sends its logged
// user messages show, returning those: an echo can come before its ack, and
// tells as much. One text confirms one send, the oldest: of two alike, the
// second waits for its own.
export function confirmHeld(s, events) {
  const found = [];
  for (const e of events) {
    if (e.type !== 'user') continue;
    const { texts, short } = logged(e.detail);
    const open = () => heldOf(s).filter((d) => e.time > d.after);
    for (const t of texts) {
      const d = open().find((o) => cut(plain(o.text)).trim() === t);
      if (!d) continue;
      sends.delete(d.id);
      found.push(d);
    }
    // A repaint brings e again: it has said what it had to say of these.
    for (const o of open()) {
      if (found.some((d) => plain(d.text) === plain(o.text))) o.after = e.time;
      else if (short && o.lost) o.maybe = true;
    }
  }
  return found;
}
