// draft_store.js — unsent text kept on this device (docs/rfc/
// mobile-pwa-basics.md B3): a phone kills a page in the background, and what
// was typed must be there when it comes back. Each input box that keeps
// drafts registers a source; text is stored, attachments are not.
// A leaf: only platform.js, so node tests can import it.
import { lsGet, lsSet } from './platform.js';

const LS_KEY = 'drafts';
const MAX_AGE_MS = 7 * 24 * 3600 * 1000;
const MAX_DRAFTS = 30;
const MAX_CHARS = 50000;

// MAYBE_SENT is said as a draft whose send was out when the page went away
// comes back.
export const MAYBE_SENT = '上次离开时这条正在发送，可能已经发出，请先看对话再发';

const sources = new Map();
const idOf = (domain, target) => domain + ' ' + target;
// says reports whether mark is some whole lines of text.
export const says = (text, mark) => ('\n' + text + '\n').includes('\n' + mark + '\n');

// readStore returns the stored drafts still in date: id -> {t, at, maybe?}.
function readStore() {
  const raw = lsGet(LS_KEY, {});
  const out = {};
  if (!raw || typeof raw !== 'object') return out;
  for (const [id, d] of Object.entries(raw)) {
    if (d && typeof d.t === 'string' && Date.now() - d.at < MAX_AGE_MS) out[id] = d;
  }
  return out;
}

// synced is what this page last read or wrote, per id. A save touches only
// what differs from it, so two tabs do not undo each other: a draft one tab
// sent is not written back by the other, which still holds it.
let synced = new Map(Object.entries(readStore()));

// maybes: id -> text of a send whose outcome is not known, on this page or the
// one before. An unload aborts a send still out, and that leaves it here too.
const maybes = new Map([...synced].filter(([, d]) => d.maybe).map(([id, d]) => [id, d.t]));

// registerDrafts adds an input box and returns its stored drafts, [target,
// text] each. src: texts() yields [target, text] for every draft held, a send
// still out included, leaving the box as it is; holds() whether a reload would
// lose what is not stored, attachments or a send under way; forget(key, node)
// drops a removed session's; adopt(target, text, was) takes over what another tab
// left of was ('' for nothing), false for a target in the box on screen.
export function registerDrafts(domain, src) {
  sources.set(domain, src);
  const prefix = idOf(domain, '');
  return [...synced].filter(([id]) => id.startsWith(prefix)).map(([id, d]) => [id.slice(prefix.length), d.t]);
}

// noteMaybe marks text as on its way to target, until takeMaybe.
export function noteMaybe(domain, target, text) { if (text) maybes.set(idOf(domain, target), text); }

// takeMaybe clears the mark, as the outcome is known or the user is told, and
// reports whether there was one, about text when given.
export function takeMaybe(domain, target, text) {
  const mark = maybes.get(idOf(domain, target));
  maybes.delete(idOf(domain, target));
  return mark !== undefined && (text === undefined || says(text, mark));
}

// heldDrafts reads every source: id -> text, blank ones left out.
function heldDrafts() {
  const held = new Map();
  for (const [domain, src] of sources) {
    for (const [target, t] of src.texts()) if (t && t.trim()) held.set(idOf(domain, target), t);
  }
  return held;
}

// adoptDrafts follows another tab's save: a draft it sent or edited changes
// here too, unless this page edited it as well or has it on screen.
export function adoptDrafts() {
  const stored = readStore();
  const held = heldDrafts();
  for (const id of new Set([...synced.keys(), ...Object.keys(stored)])) {
    const was = synced.get(id)?.t || '';
    const now = stored[id]?.t || '';
    if (was === now || (held.get(id) || '') !== was) continue;
    const at = id.indexOf(' ');
    if (!sources.get(id.slice(0, at))?.adopt(id.slice(at + 1), now, was)) continue;
    if (now) synced.set(id, stored[id]);
    else synced.delete(id);
    if (stored[id]?.maybe) maybes.set(id, now);
    else maybes.delete(id);
  }
}

// saveDrafts writes every source's drafts and returns how many are not
// stored: too long, over MAX_DRAFTS, or storage refused.
export function saveDrafts() {
  const texts = heldDrafts();
  // Another text by now: the mark is not about it.
  for (const [id, mark] of maybes) if (!says(texts.get(id) || '', mark)) maybes.delete(id);
  const held = new Map([...texts].map(([id, t]) => [id, { t, maybe: maybes.has(id) }]));
  const same = (id, d, from) => { const s = from.get(id); return !!s && s.t === d.t && !!s.maybe === d.maybe; };
  const stored = readStore();
  const next = new Map(synced);
  for (const id of synced.keys()) if (!held.has(id)) { delete stored[id]; next.delete(id); }
  for (const [id, d] of held) {
    if (same(id, d, synced)) continue;
    delete stored[id];
    next.delete(id);
    if (d.t.length > MAX_CHARS) continue;
    stored[id] = d.maybe ? { t: d.t, at: Date.now(), maybe: true } : { t: d.t, at: Date.now() };
    next.set(id, stored[id]);
  }
  const over = Object.keys(stored).sort((a, b) => stored[b].at - stored[a].at).slice(MAX_DRAFTS);
  for (const id of over) { delete stored[id]; next.delete(id); }
  const changed = next.size !== synced.size || [...next].some(([id, d]) => synced.get(id) !== d);
  if (changed && lsSet(LS_KEY, stored)) synced = next;
  return [...held].filter(([id, d]) => !same(id, d, synced)).length;
}

// draftsHeld reports whether a reload would lose what no save can keep.
export const draftsHeld = () => [...sources.values()].some((src) => src.holds());

// forgetDrafts drops the drafts of a removed session.
export function forgetDrafts(key, node) {
  for (const src of sources.values()) src.forget(key, node);
  saveDrafts();
}
