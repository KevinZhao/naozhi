// node --test scripts/unacked-sends.test.mjs
// unacked_sends.js is a leaf: which logged user message confirms which send,
// against the forms the server logs one in (process_send.go buildUserEntry,
// turn/coalesce.go).
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { ackHeld, confirmHeld, echoes, forgetHeld, heldSends, holdSend, loseHeld, lostOf, settleHeld } from '../internal/server/static/unacked_sends.js';

const S = 'k\tlocal';
const user = (detail, time) => ({ type: 'user', detail, time });
const merged = (...texts) => '[以下是用户在你处理上一条消息期间追加发送的内容]\n' + texts.map((t) => '\n[09:05] ' + t + '\n').join('');
const ids = (list) => list.map((d) => d.id);

beforeEach(() => { forgetHeld(S); forgetHeld('k\tpc'); });

test('a logged message is its text trimmed, without /urgent, cut to 2000 characters', () => {
  assert.equal(echoes('修一下', '  修一下\n'), true);
  assert.equal(echoes('现在停', '/urgent 现在停'), true);
  assert.equal(echoes('/urgent\n现在停', '/urgent\n现在停'), true);
  assert.equal(echoes('继续做第二步', '继续'), false);
  assert.equal(echoes('继续', '继续做第二步'), false);
  const long = '字😀'.repeat(1500);
  assert.equal(echoes(Array.from(long).slice(0, 2000).join('') + '...', long), true);
  assert.equal(echoes(undefined, 'x'), false);
});

test('a merged message holds each of its texts, whole lines only', () => {
  const d = merged('第一条\n两行', '继续做第二步') + '\n[系统] 已省略 2 条\n';
  assert.equal(echoes(d, '第一条\n两行'), true);
  assert.equal(echoes(d, '继续做第二步'), true);
  assert.equal(echoes(d, '继续'), false);
});

test('only a message newer than what the page had confirms, and only one send of two alike', () => {
  holdSend('a', S, '继续', 100);
  holdSend('b', S, '继续', 100);
  loseHeld();
  assert.deepEqual(confirmHeld(S, [user('继续', 100)]), [], 'the last event the page had is an older 继续');
  const e = user('继续', 200);
  assert.deepEqual(ids(confirmHeld(S, [e])), ['a']);
  assert.deepEqual(confirmHeld(S, [e]), [], 'the same message, repainted');
  assert.deepEqual(ids(confirmHeld(S, [user('继续', 300)])), ['b']);
});

test('one merged message confirms two alike', () => {
  holdSend('a', S, '继续', 0);
  holdSend('b', S, '继续', 0);
  assert.deepEqual(ids(confirmHeld(S, [user(merged('继续', '继续'), 5)])), ['a', 'b']);
});

test('a merged message the log cut leaves a lost send at maybe', () => {
  holdSend('a', S, '尾巴', 0);
  loseHeld();
  const long = Array.from(merged('长'.repeat(3000), '尾巴')).slice(0, 2000).join('') + '...';
  assert.deepEqual(confirmHeld(S, [user(long, 5)]), []);
  assert.equal(lostOf(S)[0].maybe, true);
});

test('sends are kept per session; an ack before the loss settles one', () => {
  holdSend('a', S, 'x', 0);
  holdSend('b', 'k\tpc', 'x', 0);
  holdSend('c', S, 'y', 0);
  assert.equal(settleHeld('a').text, 'x');
  assert.equal(settleHeld('a'), undefined);
  loseHeld();
  assert.deepEqual(confirmHeld(S, [user('x', 5), { type: 'text', detail: 'y', time: 6 }]), []);
  assert.deepEqual(ids(lostOf(S)), ['c']);
  forgetHeld(S);
  assert.deepEqual(ids(heldSends()), ['b']);
  assert.deepEqual(lostOf(S), []);
});

test('sent before the history came: an equal text in it may be an older one', () => {
  holdSend('a', S, '继续', null);
  loseHeld();
  assert.deepEqual(confirmHeld(S, [user('继续', 100)]), []);
  assert.equal(lostOf(S)[0].maybe, true);
  // Acked, the text found is taken as it, whichever came first.
  ackHeld('a');
  assert.equal(settleHeld('a'), undefined);
  holdSend('b', S, '继续', null);
  ackHeld('b');
  confirmHeld(S, [user('继续', 100)]);
  assert.equal(settleHeld('b'), undefined);
});

test('an acked send is not at risk, takes its own echo, and gives its text back if refused later', () => {
  holdSend('a', S, '继续', 0);
  assert.equal(ackHeld('a').id, 'a');
  holdSend('b', S, '继续', 0);
  loseHeld();
  assert.deepEqual(ids(heldSends()), ['b']);
  assert.deepEqual(ids(confirmHeld(S, [user('继续', 5)])), ['a'], 'b is still lost');
  assert.deepEqual(ids(lostOf(S)), ['b']);
  holdSend('c', S, 'x', 0);
  ackHeld('c');
  assert.equal(settleHeld('c').text, 'x');
  assert.equal(ackHeld('gone'), undefined);
});

test('a retry keeps the time of the first try; only one id can be lost alone', () => {
  holdSend('a', S, 'x', 10);
  holdSend('b', S, 'y', 10);
  loseHeld('a');
  assert.deepEqual(ids(lostOf(S)), ['a']);
  holdSend('a', S, 'x', 99);
  assert.deepEqual(lostOf(S), []);
  assert.deepEqual(ids(confirmHeld(S, [user('x', 50)])), ['a']);
});
