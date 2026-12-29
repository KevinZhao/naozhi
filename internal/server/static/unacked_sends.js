// unacked_sends.js — text sent and not yet acknowledged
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

// MAX_ACKED bounds the acked sends kept (a session never looked at again shows
// no echo), oldest dropped first.
const MAX_ACKED = 64;

// sends: send id -> {id, s, text, files, after, lost, maybe, acked}, oldest
// first. s is the session's sid; files says attachments went with it; after the server time of the last event the page had
// by then, never the phone's clock, null when it had not seen the history yet;
// maybe: the log cannot tell. An acked one is kept as the turn can still be
// refused (no process to spawn): not at risk, so not among heldSends.
const sends = new Map();

// holdSend holds a send; one sent again keeps its place and its time.
export function holdSend(id, s, text, after, files) {
  const was = sends.get(id);
  sends.set(id, { id, s, text, files: !!files, after: was ? was.after : after, lost: false, maybe: false, acked: false });
}

// settleHeld forgets send id and returns it, undefined when not held.
export function settleHeld(id) {
  const d = sends.get(id);
  sends.delete(id);
  return d;
}

// ackHeld notes send id's ack and returns it, undefined when not held. deaf:
// there is no socket to hear a refusal by, so it stays lost until logged.
export function ackHeld(id, deaf = false) {
  const d = sends.get(id);
  if (!d) return d;
  // The log shows its text already.
  if (d.maybe) { sends.delete(id); return d; }
  Object.assign(d, { acked: true, lost: deaf });
  const acked = [...sends.values()].filter((o) => o.acked);
  if (acked.length > MAX_ACKED) sends.delete(acked[0].id);
  return d;
}

const heldOf = (s) => [...sends.values()].filter((d) => d.s === s);
export const forgetHeld = (s) => { for (const d of heldOf(s)) sends.delete(d.id); };
export const heldSends = () => [...sends.values()].filter((d) => !d.acked);
export const lostOf = (s) => heldOf(s).filter((d) => d.lost);
// loseHeld marks what has no ack as lost, only send id when given.
export function loseHeld(id) { for (const d of heldSends()) if (!id || d.id === id) d.lost = true; }

const cut = (t) => { const r = Array.from(t); return r.length > MAX_RUNES ? r.slice(0, MAX_RUNES).join('') + '...' : t; };
const plain = (t) => t.trim().replace(/^\/urgent /i, '').trim();

// logged splits a logged user message into the texts sent; short says the log
// cut some of them off.
export function logged(detail) {
  const d = String(detail || '');
  if (!d.startsWith(COALESCED)) return { texts: [d.trim()], short: false };
  const texts = d.split(SEGMENT).slice(1).map((t) => t.replace(/\n\[系统\] [^\n]*\n?$/, '').trim());
  return { texts, short: Array.from(d).length > MAX_RUNES && d.endsWith('...') };
}

// asLogged is how the log writes text: what was sent is found by it among the
// texts of logged.
export const asLogged = (text) => cut(plain(text)).trim();

// echoes says whether text is among what a logged user message holds. Equal,
// not contained: a later "继续做第二步" is not a lost "继续".
export const echoes = (detail, text) => logged(detail).texts.includes(asLogged(text));

// confirmHeld takes session s's events and forgets the held sends its logged
// user messages show, returning those: an echo can come before its ack, and
// tells as much. One text confirms one send, the oldest: of two alike, the
// second waits for its own. For a send with no known time the text found may be
// an older one: that is enough for an acked one, any other turns to maybe.
export function confirmHeld(s, events) {
  const found = [];
  for (const e of events) {
    if (e.type !== 'user') continue;
    const { texts, short } = logged(e.detail);
    const open = () => heldOf(s).filter((d) => d.after !== null && e.time > d.after);
    for (const t of texts) {
      const same = (o) => cut(plain(o.text)).trim() === t;
      const d = open().find(same);
      if (!d) {
        heldOf(s).filter((o) => o.after === null && same(o)).forEach((o) => { if (o.acked) sends.delete(o.id); else o.maybe = true; });
        continue;
      }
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
