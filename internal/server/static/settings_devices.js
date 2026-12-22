// settings_devices.js — the settings page's 已登录的设备 section: the login
// sessions of this gateway, each signed out on its own. Hidden when no
// dashboard token is configured, since nobody signs in then.

import { NZ_CONTRACT } from './contract.js';
import { esc, escAttr, fetchJSON, nzBus, showToast } from './nz_util.js';
import { confirmDialog } from './utilities.js';
import { formatAgoColloquial } from './cron_format.js';
import { clearBadge } from './push.js';

const API = NZ_CONTRACT.API;

function rowHtml(d) {
  const used = d.current ? '正在使用' : formatAgoColloquial(Date.parse(d.last_seen)) + '用过';
  return '<div class="sa-row"><div class="sa-main"><div class="sa-name">' + esc(d.name) +
    (d.current ? ' <span class="sa-tag">本机</span>' : '') + '</div>' +
    '<div class="sa-sub">' + esc(used + ' · ' + formatAgoColloquial(Date.parse(d.created)) + '登录' +
      (d.remember ? ' · 保持登录' : '')) + '</div></div>' +
    '<button type="button" class="sa-btn sa-danger" data-id="' + escAttr(d.id) + '"' +
    (d.current ? ' data-current="1"' : '') + '>登出</button></div>';
}

async function paint() {
  const el = document.getElementById('settings-devices');
  if (!el) return;
  let devices;
  try {
    const r = await fetchJSON(API.auth_devices, { credentials: 'same-origin' });
    if (!r.enabled) { el.hidden = true; return; }
    devices = r.devices || [];
  } catch (e) {
    el.hidden = false;
    el.innerHTML = '<h2>已登录的设备</h2><div class="sa-sub">加载失败：' + esc(String((e && e.message) || e)) + '</div>';
    return;
  }
  el.hidden = false;
  el.innerHTML = '<h2>已登录的设备</h2>' + devices.map(rowHtml).join('') +
    (devices.some((d) => !d.current) ? '<button type="button" class="sa-btn sa-danger sa-add" data-others="1">登出其他设备</button>' : '') +
    '<div class="sa-hint">登出后该设备立即断开，要重新输入 token。没勾“保持登录”的，一小时不用就会登出。</div>';
  el.querySelectorAll('button').forEach((b) => b.addEventListener('click', () => signOut(b)));
}

async function signOut(b) {
  const own = b.dataset.current === '1';
  const others = b.dataset.others === '1';
  if (own || others) {
    const yes = await confirmDialog({
      title: own ? '登出本机？' : '登出其他设备？',
      message: own ? '再次使用要重新输入 token。' : '除本机外都会立即断开，要重新输入 token。',
      confirmText: '登出',
    });
    if (!yes) return;
  }
  b.disabled = true;
  try {
    const url = others ? API.auth_devices_revoke_others : API.auth_devices_id.replace('{id}', encodeURIComponent(b.dataset.id));
    const r = await fetch(url, { method: others ? 'POST' : 'DELETE', credentials: 'same-origin' });
    // 404: signed out meanwhile. 500: signed out, but not saved; the body says so.
    if (!r.ok && r.status !== 404) {
      const why = await r.json().then((j) => j.error, () => '');
      showToast(why || '登出失败（HTTP ' + r.status + '）', 'error', 6000);
      // Signed out all the same: the list would only answer 401.
      if (own) {
        clearBadge();
        setTimeout(() => location.replace('/dashboard'), 6000);
        return;
      }
    } else if (own) {
      clearBadge();
      location.replace('/dashboard');
      return;
    }
  } catch (e) {
    showToast('登出失败：' + String((e && e.message) || e), 'error', 5000);
  }
  paint();
}

nzBus.addEventListener('settings:rendered', paint);
