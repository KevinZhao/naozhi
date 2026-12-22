// node --test scripts/draft-store.test.mjs
// draft_store.js is a leaf: each test imports it afresh (a page load) over a
// localStorage stub that outlives the page, and Date.now is the test's clock.
import { test, beforeEach, afterEach } from 'node:test';
import assert from 'node:assert/strict';

const DAY = 24 * 3600 * 1000;
const realNow = Date.now;
let clock;
let disk;
let full;
let writes;
let n = 0;

beforeEach(() => {
  clock = 100 * DAY;
  Date.now = () => clock;
  disk = {};
  full = false;
  writes = 0;
  globalThis.localStorage = {
    getItem: (k) => (k in disk ? disk[k] : null),
    setItem(k, v) { if (full) throw new Error('QuotaExceededError'); writes++; disk[k] = String(v); },
    removeItem(k) { delete disk[k]; },
  };
});
afterEach(() => { Date.now = realNow; });

// open is a page with one chat box holding box ({target: text}).
async function open(box = {}) {
  const m = await import('../internal/server/static/draft_store.js?page=' + (++n));
  const page = { m, box, holds: false };
  page.loaded = m.registerDrafts('chat', {
    texts: () => Object.entries(page.box),
    holds: () => page.holds,
    adopt(k, t) { if (k === page.onScreen) return false; if (t) page.box[k] = t; else delete page.box[k]; return true; },
    forget: (key, node) => { delete page.box[key + '\t' + node]; },
  });
  Object.assign(page.box, Object.fromEntries(page.loaded));
  return page;
}
const stored = () => Object.fromEntries(Object.entries(JSON.parse(disk['nz:drafts'] || '{}')).map(([k, d]) => [k, d.t]));

test('a draft comes back on the next page, for its own domain only', async () => {
  const a = await open({ 'k\tlocal': 'x\n y' });
  assert.equal(a.m.saveDrafts(), 0);
  const b = await open();
  assert.deepEqual(b.loaded, [['k\tlocal', 'x\n y']]);
  assert.deepEqual(b.m.registerDrafts('planner', { texts: () => [], holds: () => false, forget() {}, adopt: () => true }), []);
});

test('a sent or emptied draft leaves the store, blank text never enters it', async () => {
  const a = await open({ k: 'one', blank: '  \n' });
  a.m.saveDrafts();
  assert.deepEqual(stored(), { 'chat k': 'one' });
  delete a.box.k;
  a.m.saveDrafts();
  assert.deepEqual(stored(), {});
});

test('two tabs: neither erases the other, and a draft one sent is not written back', async () => {
  const a = await open({ shared: 'v1' });
  a.m.saveDrafts();
  const b = await open();
  b.box.mine = 'b';
  b.m.saveDrafts();
  a.box.other = 'a';
  a.m.saveDrafts();
  assert.deepEqual(stored(), { 'chat shared': 'v1', 'chat mine': 'b', 'chat other': 'a' });
  delete a.box.shared;
  a.m.saveDrafts();
  b.box.mine = 'b2';
  b.m.saveDrafts();
  assert.deepEqual(stored(), { 'chat mine': 'b2', 'chat other': 'a' });
});

test('another tab\'s save: what it sent or edited follows, but not over this page\'s own', async () => {
  const a = await open({ sent: 's', edited: 'e', mine: 'm', shown: 'o' });
  a.m.saveDrafts();
  const b = await open();
  b.onScreen = 'shown';
  b.box.mine = 'm, edited here';
  delete a.box.sent;
  Object.assign(a.box, { edited: 'e2', mine: 'm2', shown: 'o2', fresh: 'f' });
  a.m.saveDrafts();
  b.m.adoptDrafts();
  assert.deepEqual(b.box, { edited: 'e2', mine: 'm, edited here', shown: 'o', fresh: 'f' });
  b.m.saveDrafts();
  assert.deepEqual(stored(), { 'chat edited': 'e2', 'chat mine': 'm, edited here', 'chat shown': 'o2', 'chat fresh': 'f' });
});

test('a draft taken over from another tab keeps its mark', async () => {
  const a = await open({ k: 'x' });
  a.m.noteMaybe('chat', 'k', 'x');
  const b = await open();
  a.m.saveDrafts();
  b.m.adoptDrafts();
  b.box.other = 'y';
  b.m.saveDrafts();
  const c = await open();
  assert.equal(c.m.takeMaybe('chat', 'k', 'x'), true);
});

test('old drafts are dropped, and only the newest 30 are kept', async () => {
  const a = await open({ old: 'x' });
  a.m.saveDrafts();
  clock += 8 * DAY;
  assert.deepEqual((await open()).loaded, []);
  const c = await open();
  for (let i = 0; i < 31; i++) { clock++; c.box['k' + i] = 't'; assert.equal(c.m.saveDrafts(), i < 30 ? 0 : 1); }
  assert.equal(Object.keys(stored()).length, 30);
  assert.equal(stored()['chat k0'], undefined);
});

test('what could not be stored is counted until it is', async () => {
  const a = await open({ long: 'x'.repeat(50001), k: 'short' });
  assert.equal(a.m.saveDrafts(), 1);
  assert.deepEqual(stored(), { 'chat k': 'short' });
  a.box = { k: 'edited' };
  full = true;
  assert.equal(a.m.saveDrafts(), 1);
  assert.deepEqual(stored(), { 'chat k': 'short' });
  full = false;
  assert.equal(a.m.saveDrafts(), 0);
  assert.deepEqual(stored(), { 'chat k': 'edited' });
  const before = writes;
  a.m.saveDrafts();
  assert.equal(writes, before, 'nothing changed, nothing written');
});

test('a draft whose send has no outcome says so once, on the page that shows it', async () => {
  const a = await open({ k: 'going' });
  a.m.noteMaybe('chat', 'k', 'going');
  a.m.saveDrafts();
  const b = await open();
  b.m.saveDrafts();
  const c = await open();
  assert.equal(c.m.takeMaybe('chat', 'k'), true, 'a page that never showed it kept the mark');
  assert.equal(c.m.takeMaybe('chat', 'k'), false);
  c.m.saveDrafts();
  assert.equal((await open()).m.takeMaybe('chat', 'k'), false);
});

test('the mark goes with a known outcome, or once the text is another', async () => {
  const a = await open({ k: 'one', j: 'two' });
  for (const [k, t] of Object.entries(a.box)) a.m.noteMaybe('chat', k, t);
  a.m.saveDrafts();
  a.m.takeMaybe('chat', 'k');
  a.box.j = 'something else';
  a.m.saveDrafts();
  const b = await open();
  assert.deepEqual(b.box, { k: 'one', j: 'something else' });
  assert.equal(b.m.takeMaybe('chat', 'k'), false);
  assert.equal(b.m.takeMaybe('chat', 'j'), false);
});

test('the mark is about whole lines: 继续 says nothing of 继续做第二步', async () => {
  const a = await open({ k: '继续' });
  a.m.noteMaybe('chat', 'k', '继续');
  a.box.k = '继续\n还有这句';
  a.m.saveDrafts();
  assert.equal(a.m.takeMaybe('chat', 'k', a.box.k), true);
  a.m.noteMaybe('chat', 'k', '继续');
  assert.equal(a.m.takeMaybe('chat', 'k', '继续做第二步'), false);
  a.m.noteMaybe('chat', 'k', '继续');
  delete a.box.k;
  a.m.saveDrafts();
  a.box.k = '继续';
  assert.equal(a.m.takeMaybe('chat', 'k', a.box.k), false, 'dropped with its text');
});

test('a removed session takes its draft with it; holds is any source\'s', async () => {
  const a = await open({ 'k\tlocal': 'x', 'k\tn2': 'y' });
  a.m.saveDrafts();
  a.m.forgetDrafts('k', 'local');
  assert.deepEqual(stored(), { 'chat k\tn2': 'y' });
  assert.equal(a.m.draftsHeld(), false);
  a.holds = true;
  assert.equal(a.m.draftsHeld(), true);
});

test('garbage in the store is an empty store', async () => {
  for (const v of ['nope', '[1]', '{"chat k":5}', '{"chat k":{"t":7,"at":1}}', 'null']) {
    disk['nz:drafts'] = v;
    assert.deepEqual((await open()).loaded, []);
  }
});
