// push.js — Web Push on this browser (docs/rfc/web-push.md §3.6): turning it
// on and off, the settings page's 通知 section, and keeping the subscription
// registered. sw.js shows what arrives.
//
// WANTED records that the user turned it on here. The subscription is
// registered again at every start and sign-in while it is set: iOS and the
// push services end subscriptions on their own, and a sign-out ends the
// server's side of one.

import { NZ_CONTRACT } from './contract.js';
import { lsGet, lsRemove, lsSet } from './platform.js';
import { esc, nzBus, showToast } from './nz_util.js';

const API = NZ_CONTRACT.API;
const WANTED = 'push';
const READY_MS = 5000;
const WEBKIT = /AppleWebKit/.test(navigator.userAgent) && !/Chrome\//.test(navigator.userAgent);

// on: this browser's subscription is registered, so a push may follow each of
// this node's notify frames.
let on = false;
export const pushOn = () => on;

// showFrame shows a notify frame as sw.js shows its push: under one tag, so
// the two are one notification whichever comes first, and there is one even
// when the push does not come. False when it could not.
export async function showFrame({ title, body, id, url }) {
  try {
    const reg = await workerReady();
    // WebKit stacks notifications of one tag (sw.js does the same).
    if (WEBKIT) (await reg.getNotifications({ tag: id })).forEach((n) => n.close());
    await reg.showNotification(title, { body, tag: id, icon: '/icons/icon-192.png', data: { url } });
    return true;
  } catch {
    return false;
  }
}

const wanted = () => lsGet(WANTED) === '1';
const supported = () => !!navigator.serviceWorker && 'PushManager' in window && 'Notification' in window;
const NOT_KEPT = '推送需要保持登录：登出后重新登录，并勾选“保持登录”';
const permission = () => ('Notification' in window ? Notification.permission : 'default');

// call answers the parsed body, or throws an Error saying what the server did.
async function call(method, url, body) {
  const r = await fetch(url, {
    method, credentials: 'same-origin',
    ...(body && { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }),
  });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || 'HTTP ' + r.status);
  return j;
}

// wire is a PushSubscription as the API takes it.
function wire(sub) {
  const { endpoint, keys } = sub.toJSON();
  return { endpoint, p256dh: keys.p256dh, auth: keys.auth };
}

const b64url = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const bytes = (s) => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0));

function workerReady() {
  return Promise.race([
    navigator.serviceWorker.ready,
    new Promise((_, no) => setTimeout(() => no(new Error('service worker 没有启动')), READY_MS)),
  ]);
}

// ready is what subscribing needs: {manager, key}, null until prepare.
let ready = null;

// prepare fetches it ahead of the click, which has to call subscribe itself:
// iOS asks for permission only straight from one. Answers whether this login
// may subscribe.
async function prepare() {
  const [reg, st] = await Promise.all([workerReady(), call('GET', API.push)]);
  const sub = await reg.pushManager.getSubscription();
  // One made for another key (a new data directory) gets nothing any more and
  // blocks a new one.
  const key = sub && sub.options && sub.options.applicationServerKey;
  if (key && b64url(key) !== st.key) await sub.unsubscribe();
  ready = st.eligible ? { manager: reg.pushManager, key: bytes(st.key) } : null;
  return st.eligible;
}

async function subscribe() {
  const sub = await ready.manager.subscribe({ userVisibleOnly: true, applicationServerKey: ready.key });
  // Before the server is asked: should it not answer, the next start tries again.
  lsSet(WANTED, '1');
  await call('PUT', API.push_subscription, wire(sub));
  on = true;
}

// sync registers the subscription again if the user turned push on here.
// Quiet: the settings page shows when it did not work; refusal says why.
let syncing = null;
let refusal = '';
function sync() {
  if (!wanted() || !supported() || permission() !== 'granted') { on = false; return Promise.resolve(); }
  syncing = syncing || (async () => {
    try {
      on = false;
      refusal = '';
      if (await prepare()) await subscribe();
      else refusal = NOT_KEPT;
    } catch (e) {
      refusal = String((e && e.message) || e);
      console.warn('push: not registered:', e);
    } finally {
      syncing = null;
    }
  })();
  return syncing;
}

// allowNotifications is the Planner page's 允许浏览器通知: Web Push where this
// browser and login can have it, the page's own notifications otherwise. Call
// it straight from the click. preparePush readies it.
export async function allowNotifications() {
  let why = '';
  try {
    if (ready) { await subscribe(); return; }
    if (!('Notification' in window) || await Notification.requestPermission() !== 'granted' || !supported()) return;
    lsSet(WANTED, '1');
    await sync();
    why = refusal;
  } catch (e) {
    why = String((e && e.message) || e);
  }
  if (why && permission() !== 'denied') showToast('页面关着时收不到通知：' + why + '（设置 → 通知）', 'error', 8000);
}

let prepared = null;
export function preparePush() {
  if (supported() && !prepared) prepared = prepare().catch(() => { prepared = null; });
}

async function turnOff() {
  const reg = await workerReady();
  const sub = await reg.pushManager.getSubscription();
  lsRemove(WANTED);
  on = false;
  if (!sub) return;
  // The browser's goes even when the server does not answer: the server drops
  // its own once a push finds nobody.
  try { await call('DELETE', API.push_subscription, wire(sub)); } finally { await sub.unsubscribe(); }
}

// ---- the settings page's 通知 section ----

const isIOS = () => /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
const installed = () => navigator.standalone === true || matchMedia('(display-mode: standalone)').matches;

const button = (act, label) => '<button type="button" class="sa-btn" data-push="' + act + '">' + esc(label) + '</button>';

// state is {text, buttons} for the section.
async function state() {
  if (isIOS() && !installed()) return { text: '先把本页添加到主屏幕，再从图标打开，就能开启推送。' };
  if (!supported()) return { text: window.isSecureContext ? '这个浏览器不支持推送。' : '推送需要用 https 打开本页。' };
  if (permission() === 'denied') return { text: '通知被系统关闭，请到系统设置的“通知”里打开。' };
  try {
    await sync();
    if (on) return { text: '本设备已开启。有事等你处理时会通知，关着也能收到。', buttons: button('test', '发送测试通知') + button('off', '关闭') };
    if (!await prepare()) return { text: NOT_KEPT + '。' };
  } catch (e) {
    return { text: '暂时无法开启推送：' + String((e && e.message) || e) };
  }
  return { text: '有事等你处理时通知这台设备，关着也能收到。', buttons: button('on', '开启推送') };
}

let paints = 0;
async function paint() {
  const el = document.getElementById('settings-push');
  if (!el) return;
  const mine = ++paints;
  const st = await state();
  if (mine !== paints || !el.isConnected) return;
  el.hidden = false;
  el.innerHTML = '<h2>通知</h2><div class="sa-row"><div class="sa-main"><div class="sa-name">推送</div><div class="sa-sub">' +
    esc(st.text) + '</div></div>' + (st.buttons || '') + '</div>';
  el.querySelectorAll('[data-push]').forEach((b) => b.addEventListener('click', () => act(b)));
}

const ACTS = {
  on: [subscribe, '开启失败'],
  off: [turnOff, '关闭失败'],
  test: [async () => {
    const sub = await ready.manager.getSubscription();
    if (!sub) throw new Error('订阅已失效，请重新开启');
    await call('POST', API.push_test, wire(sub));
    showToast('已发送，几秒内应收到', 'success', 3000);
  }, '测试失败'],
};

async function act(b) {
  const [run, failed] = ACTS[b.dataset.push];
  b.disabled = true;
  try {
    await run();
  } catch (e) {
    // Refused in the system's dialog: the repainted section says so.
    if (permission() !== 'denied') showToast(failed + '：' + String((e && e.message) || e), 'error', 6000);
  }
  paint();
}

// clearBadge takes the number off the icon: signed out, nothing updates it.
export function clearBadge() { setBadge(0); }

// setBadge puts the count of what waits on the user on the app's icon.
export function setBadge(n) {
  if (!navigator.setAppBadge) return;
  (n > 0 ? navigator.setAppBadge(n) : navigator.clearAppBadge()).catch(() => { /* not installed, or not allowed */ });
}

nzBus.addEventListener('settings:rendered', paint);
nzBus.addEventListener('auth:login', sync);
sync();
