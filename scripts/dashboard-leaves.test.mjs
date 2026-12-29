// node --test scripts/dashboard-leaves.test.mjs
// The dashboard's pure leaf helpers: file_ref_parse.js, nz_util.js,
// cron_format.js and session_ident.js. They load in node with
// window, a MutationObserver and a bare document stubbed before the import.
// TZ is pinned to a zone with DST so the calendar-day and clock-time cases
// are the same on every machine; Date.now is replaced per test where a
// formatter reads it.
import { test, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

process.env.TZ = 'America/New_York';
globalThis.window = globalThis;
globalThis.MutationObserver = class { observe() {} disconnect() {} };
globalThis.document = { documentElement: {}, addEventListener() {}, getElementById: () => null };

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const STATIC = '../internal/server/static/';
const { FILE_REF_HAS_EXT, fencedPathList, fileRefCode, isFileRefCandidate, splitPathLine } = await import(STATIC + 'file_ref_parse.js');
const nzu = await import(STATIC + 'nz_util.js');
const cf = await import(STATIC + 'cron_format.js');
const si = await import(STATIC + 'session_ident.js');
const { cronJobCostCache } = await import(STATIC + 'cron_state.js');
const { sessionList } = await import(STATIC + 'state.js');
const { wsm, WS_STATES } = await import(STATIC + 'ws_manager.js');
const { NZ_CONTRACT } = await import(STATIC + 'contract.js');

const realNow = Date.now;
afterEach(() => { Date.now = realNow; });
const at = (y, mo, d, h = 0, mi = 0, s = 0) => new Date(y, mo - 1, d, h, mi, s).getTime();
const freeze = (ms) => { Date.now = () => ms; };
const MIN = 60 * 1000, HOUR = 60 * MIN;

// goConsts returns [name, value] for every `Name Type = "value"` constant in a
// Go source file, so a wire value added on the backend reaches these tables.
function goConsts(rel, type) {
  const src = fs.readFileSync(path.join(ROOT, rel), 'utf8');
  const out = [...src.matchAll(new RegExp('^\\s*(\\w+)\\s+' + type + '\\s*=\\s*"([^"]*)"', 'gm'))].map((m) => [m[1], m[2]]);
  assert.ok(out.length >= 5, `found only ${out.length} ${type} constants in ${rel}: the scan lost the file`);
  return out;
}

// --- file_ref_parse.js ---

test('isFileRefCandidate takes slash paths and bare names with a line suffix', () => {
  for (const s of ['src/foo.go', './a/b.ts:42', '../x/y.js', '/abs/p.go', 'manifests/ec2nodeclass.yaml:9',
    'a/b.go:10-20', 'a/b.go:10:5', 'option_install_gpu_nodegroups.sh:1838-1883', 'foo.go:12:3', '语文/诊断.md']) {
    assert.equal(isFileRefCandidate(s), true, s);
  }
  for (const s of ['', 'foo.go', 'word', 'http://x/y', 'https://x/y.go', 'a b/c.go', 'a/b.go:', 'foo.go:abc',
    'a/b:c/d.go', 'a/b.go:1-2-3', 'Makefile:12']) {
    assert.equal(isFileRefCandidate(s), false, s);
  }
});

test('splitPathLine keeps a line or range and drops a trailing column', () => {
  assert.deepEqual(splitPathLine('a/b.go:42'), { path: 'a/b.go', line: '42' });
  assert.deepEqual(splitPathLine('a/b.go:10-20'), { path: 'a/b.go', line: '10-20' });
  assert.deepEqual(splitPathLine('a/b.go:10:5'), { path: 'a/b.go', line: '10' });
  assert.deepEqual(splitPathLine('a/b.go'), { path: 'a/b.go', line: '' });
  assert.deepEqual(splitPathLine('a/b.go:x'), { path: 'a/b.go:x', line: '' });
});

test('FILE_REF_HAS_EXT wants a dot and an alphanumeric tail', () => {
  for (const s of ['a.go', 'index.html', '.bashrc', 'x.H2']) assert.equal(FILE_REF_HAS_EXT.test(s), true, s);
  for (const s of ['Makefile', 'a.', 'a.go~', 'v1']) assert.equal(FILE_REF_HAS_EXT.test(s), false, s);
});

test('fencedPathList returns rows only when every line is a path with an extension', () => {
  assert.deepEqual(fencedPathList('src/a.go\n\n  docs/b.md:12  \n'), [
    { path: 'src/a.go', note: '' }, { path: 'docs/b.md:12', note: '' },
  ]);
  assert.deepEqual(fencedPathList('语文/诊断.md   ← 待生成\nbar/q.html  # 答案'), [
    { path: '语文/诊断.md', note: '← 待生成' }, { path: 'bar/q.html', note: '# 答案' },
  ]);
  assert.deepEqual(fencedPathList('only/one.ts'), [{ path: 'only/one.ts', note: '' }]);
  for (const code of ['', '\n  \n', 'src/a.go\nfunc main() {}', '@angular/core', 'github.com/gin-gonic/gin',
    '/api/v1/users', '2024/01/02', '1/2', 'src/a.go\nsrc/Makefile', 'a/' + 'x'.repeat(512) + '.go']) {
    assert.equal(fencedPathList(code), null, JSON.stringify(code.slice(0, 40)));
  }
});

test('fileRefCode wraps without escaping, md-code by default and bare for an empty class', () => {
  assert.equal(fileRefCode('a/b.go'), '<code class="md-code">a/b.go</code>');
  assert.equal(fileRefCode('a/b.go', ''), '<code>a/b.go</code>');
  assert.equal(fileRefCode('a/b.go', 'x'), '<code class="x">a/b.go</code>');
  assert.equal(fileRefCode('&lt;b&gt;'), '<code class="md-code">&lt;b&gt;</code>');
});

// --- nz_util.js ---

test('esc escapes &, < and > only; escAttr adds both quotes without double-escaping', () => {
  assert.equal(nzu.esc('<a href="x" title=\'y\'>&amp;</a>'), '&lt;a href="x" title=\'y\'&gt;&amp;amp;&lt;/a&gt;');
  assert.equal(nzu.escAttr('"\'<&>'), '&quot;&#39;&lt;&amp;&gt;');
  for (const v of [undefined, null, '', 0]) {
    assert.equal(nzu.esc(v), '');
    assert.equal(nzu.escAttr(v), '');
  }
  assert.equal(nzu.esc(42), '42');
});

test('formatCostUSD shows four decimals under a cent and nothing for no spend', () => {
  for (const v of [undefined, 0, -1]) assert.equal(nzu.formatCostUSD(v), '');
  assert.equal(nzu.formatCostUSD(0.0044), '$0.0044');
  assert.equal(nzu.formatCostUSD(0.0001), '$0.0001');
  assert.equal(nzu.formatCostUSD(0.01), '$0.01');
  assert.equal(nzu.formatCostUSD(12.3), '$12.30');
});

test('formatDurationShort switches unit at each boundary and pads the second field', () => {
  const cases = [
    [undefined, '—'], [0, '—'], [-5, '—'], [850, '850ms'], [1000, '1.0s'], [9500, '9.5s'], [10000, '10s'],
    [59000, '59s'], [60000, '1m 00s'], [65000, '1m 05s'], [195000, '3m 15s'], [3599000, '59m 59s'],
    [3600000, '1h 00m'], [3720000, '1h 02m'], [36000000 + 15 * MIN, '10h 15m'],
  ];
  for (const [ms, want] of cases) assert.equal(nzu.formatDurationShort(ms), want, String(ms));
});

// 119.6s rounds to 120s: 2 minutes, not "1m 60s".
test('formatDurationShort and formatRunDuration carry a rounded-up second into the minute', () => {
  assert.equal(nzu.formatDurationShort(119600), '2m 00s');
  assert.equal(nzu.formatDurationShort(3599600), '1h 00m');
  assert.equal(nzu.formatRunDuration(119600), '2m 0s');
  assert.equal(nzu.formatRunDuration(179700), '3m 0s');
});

// The unit is picked off the rounded value (#3634): a duration that rounds
// up to the next unit's first value is shown in that unit.
test('formatters pick the unit after rounding, not before', () => {
  const short = [[999.4, '999ms'], [999.6, '1.0s'], [9949, '9.9s'], [9960, '10s'], [59400, '59s'], [59600, '1m 00s']];
  for (const [ms, want] of short) assert.equal(nzu.formatDurationShort(ms), want, String(ms));
  const run = [[999.6, '1s'], [59940, '59.9s'], [59960, '1m 0s']];
  for (const [ms, want] of run) assert.equal(nzu.formatRunDuration(ms), want, String(ms));
  const bytes = [[1048575, '1 MiB'], [1073741823, '1.0 GiB'], [(1 << 20) - 600, '1023 KiB']];
  for (const [n, want] of bytes) assert.equal(nzu.formatBytes(n), want, String(n));
});

test('formatRunDuration drops a .0 and has no unit past minutes', () => {
  const cases = [
    [undefined, ''], [0, ''], [-1, ''], [999, '999ms'], [1000, '1s'], [1500, '1.5s'], [59900, '59.9s'],
    [60000, '1m 0s'], [61000, '1m 1s'], [7200000, '120m 0s'],
  ];
  for (const [ms, want] of cases) assert.equal(nzu.formatRunDuration(ms), want, String(ms));
});

test('formatBytes picks the largest unit the count reaches', () => {
  const cases = [
    [undefined, ''], [0, ''], [-1, ''], [1, '1 B'], [1023, '1023 B'], [1024, '1 KiB'], [1536, '2 KiB'],
    [1 << 20, '1 MiB'], [5.4 * (1 << 20), '5 MiB'], [1 << 30, '1.0 GiB'], [1.5 * (1 << 30), '1.5 GiB'],
    [4 * (1 << 30), '4.0 GiB'],
  ];
  for (const [n, want] of cases) assert.equal(nzu.formatBytes(n), want, String(n));
});

test('isCronSessionKey is a case-sensitive cron: prefix on a string', () => {
  assert.equal(nzu.isCronSessionKey('cron:job1'), true);
  assert.equal(nzu.isCronSessionKey('cron:'), true);
  for (const k of ['xcron:job', 'CRON:job', 'cron', '', null, undefined, 42]) assert.equal(nzu.isCronSessionKey(k), false, String(k));
});

test('every backend RunState and running has its own dot and label', () => {
  const states = goConsts('internal/runtelemetry/state.go', 'RunState').map(([, v]) => v).concat('running');
  const dots = states.map(nzu.runStateDot), labels = states.map(nzu.runStateLabel);
  for (const [i, s] of states.entries()) {
    assert.notEqual(dots[i], 'unk', `RunState ${s} has no dot`);
    assert.notEqual(labels[i], s, `RunState ${s} has no label`);
  }
  assert.equal(new Set(dots).size, states.length, 'two states share a dot');
  assert.equal(new Set(labels).size, states.length, 'two states share a label');
  assert.equal(nzu.runStateDot('weird'), 'unk');
  assert.equal(nzu.runStateLabel('weird'), 'weird');
  assert.equal(nzu.runStateLabel(''), '未知');
});

test('sessionExit is null for a live session and names every contract death_reason', () => {
  for (const st of NZ_CONTRACT.ENUMS.SESSION_STATE.filter((s) => s !== 'dead')) {
    assert.equal(nzu.sessionExit({ state: st, death_reason: 'cli_exited' }), null, st);
  }
  const reclaimed = ['evicted', 'idle_timeout', 'released', 'stopped'];
  for (const r of NZ_CONTRACT.ENUMS.DEATH_REASON) {
    const x = nzu.sessionExit({ state: 'dead', death_reason: r });
    assert.ok(!x.text.startsWith('进程已退出'), `death_reason ${r} has no wording`);
    assert.equal(x.crashed, !reclaimed.includes(r), r);
  }
});

test('sessionExit reads an exit code or signal off cli_exited and falls back to the raw reason', () => {
  const { CODE, SIGNAL } = NZ_CONTRACT.DEATH_REASON_PREFIX;
  const text = (r) => nzu.sessionExit({ state: 'dead', death_reason: r }).text;
  assert.equal(text(CODE + '-1'), 'CLI 进程被信号终止');
  assert.equal(text(CODE + '2'), 'CLI 进程异常退出（退出码 2）');
  assert.equal(text(SIGNAL + 'SIGKILL'), 'CLI 进程被信号 SIGKILL 终止');
  assert.equal(text(CODE + 'x'), '进程已退出（' + CODE + 'x）');
  assert.equal(text(SIGNAL), '进程已退出（' + SIGNAL + '）');
  assert.equal(text('__proto__'), '进程已退出（__proto__）');
  assert.equal(text('toString'), '进程已退出（toString）');
  assert.equal(text(''), '进程已退出');
  assert.equal(nzu.sessionExit({ state: 'dead', death_reason: CODE + '137' }).crashed, true);
});

test('sessionExit\'s title says what the next send does for each startup_failure class', () => {
  const title = (f, detail) => nzu.sessionExit({ state: 'dead', death_reason: 'cli_exited', death_detail: detail, startup_failure: f }).title;
  const head = 'CLI 进程退出，';
  const operator = { auth: '后端认证失败', mcp_config: 'CLI 配置错误', missing_runtime: 'CLI 运行环境缺失' };
  const automatic = ['unknown', 'resume_not_found'];
  assert.deepEqual([...NZ_CONTRACT.ENUMS.STARTUP_FAILURE_CLASS].sort(), [...Object.keys(operator), ...automatic].sort(),
    'a startup_failure class was added: decide whether it needs an operator');
  for (const [cls, cause] of Object.entries(operator)) assert.equal(title({ class: cls }), head + cause + '，需管理员修复后重试');
  for (const cls of [...automatic, '__proto__', 'toString', undefined]) assert.equal(title({ class: cls }), head + '下次发送时自动恢复', String(cls));
  assert.equal(title(undefined), head + '下次发送时自动恢复');
  assert.equal(title({ class: 'auth', new_session: true }), head + '下次发送将开启新会话（上次会话无法恢复）');
  assert.equal(title(undefined, 'exit status 1'), head + '下次发送时自动恢复\nexit status 1');
  freeze(at(2026, 6, 15, 10, 0));
  const retry = { class: 'auth', streak: 3, retry_at: at(2026, 6, 15, 10, 5, 7) };
  assert.equal(title(retry), head + 'CLI 连续启动失败（3 次），已暂停自动重试；10:05:07 后可重试，或发送 /new 立即重试');
  assert.equal(title({ ...retry, retry_at: Date.now() }), head + '后端认证失败，需管理员修复后重试');
});

test('sessionExitChipHtml marks a crash only and escapes the title', () => {
  assert.equal(nzu.sessionExitChipHtml({ state: 'ready', death_reason: 'killed' }), '');
  assert.equal(nzu.sessionExitChipHtml({ state: 'dead', death_reason: 'killed', death_detail: '"<x>' }),
    '<span class="sc-exit" title="进程被终止，下次发送时自动恢复\n&quot;&lt;x&gt;">⚠ 异常退出</span>');
  assert.equal(nzu.sessionExitChipHtml({ state: 'dead', death_reason: 'evicted' }), '');
});

// Q19: a session that failed before a restart comes back reading ready with
// no death_reason; its health still says failed, and the dot and the chip
// keep saying so until a send moves past the verdict.
test('sessionDot and the exit chip read a failure off the health verdict', () => {
  const CODE = NZ_CONTRACT.DEATH_REASON_PREFIX.CODE;
  const failed = { state: 'failed', since: 2000, death_reason: CODE + '-1', error_class: 'other' };
  const cases = [
    ['failed before a restart', { state: 'ready', last_active: 1000, health: failed }, 'dot-failed', '失败：CLI 进程被信号终止', true],
    ['a send since the verdict', { state: 'ready', last_active: 3000, health: failed }, 'dot-ready', '空闲', false],
    ['running', { state: 'running', last_active: 1000, health: failed }, 'dot-running', '在跑', false],
    ['dead, crashed', { state: 'dead', death_reason: 'killed' }, 'dot-failed', '失败：进程被终止', true],
    ['dead, reclaimed', { state: 'dead', death_reason: 'idle_timeout' }, 'dot-ready', '空闲', false],
    ['failed without a death', { state: 'ready', last_active: 1000, health: { state: 'failed', since: 2000, error_class: 'auth' } }, 'dot-failed', '失败：凭证 / 权限拒绝', false],
    ['failed, then reclaimed', { state: 'dead', death_reason: 'idle_timeout', last_active: 1000, health: { state: 'failed', since: 2000, error_class: 'auth' } }, 'dot-failed', '失败：凭证 / 权限拒绝', false],
    ['active past its turn', { state: 'ready', last_active: 1000, health: { state: 'active', since: 2000 } }, 'dot-ready', '空闲', false],
    ['waiting', { state: 'ready', last_active: 1000, health: { state: 'waiting', since: 2000 } }, 'dot-warn', '等你', false],
    ['unknown', { state: 'ready', health: { state: 'unknown', since: 2000 } }, 'dot-ready', '空闲', false],
    ['new', { state: 'new' }, 'dot-new', '新会话', false],
  ];
  for (const [name, s, cls, title, chip] of cases) {
    assert.deepEqual(nzu.sessionDot(s), { cls, title }, name);
    assert.equal(nzu.sessionExitChipHtml(s) !== '', chip, name);
  }
});

// UX review 3: a row that waits on you says its state in a word beside the
// dot, amber as the dot; 失败 is said on its status line, so no chip.
test('sessionStateChipHtml says 等你 / 停滞 / 失联 and nothing else', () => {
  const at = (state) => ({ state: 'ready', last_active: 1000, health: { state, since: 2000 } });
  assert.equal(nzu.sessionStateChipHtml(at('waiting')), '<span class="sc-state warn">等你</span>');
  assert.equal(nzu.sessionStateChipHtml(at('stalled')), '<span class="sc-state warn">停滞</span>');
  assert.equal(nzu.sessionStateChipHtml(at('lost')), '<span class="sc-state warn">失联</span>');
  for (const s of [at('failed'), at('idle'), { state: 'running' }, { state: 'new' }]) assert.equal(nzu.sessionStateChipHtml(s), '');
  // One table: 等你 is never 失败's red.
  assert.notEqual(nzu.HEALTH_STATES.waiting.cls, nzu.HEALTH_STATES.failed.cls);
});

// Q19: a name made from a prompt is its first sentence, without code, about
// 20 characters; the name you gave a session wins.
test('autoTitle takes the first sentence without code; sessionTitleText prefers your name', () => {
  for (const [text, want] of [
    ['修一下登录页的样式。然后跑测试', '修一下登录页的样式'],
    ['第一行\n第二行', '第一行'],
    ['  \n  第二行才有字', '第二行才有字'],
    ['跑 `go test ./...` 看看', '跑 看看'],
    ['先看这段：\n```\nls -la\n```', '先看这段：'],
    ['```\nls -la\n```', 'ls -la'],
    ['这是一个非常非常长的提示词需要被截断因为超过二十个字了吧', '这是一个非常非常长的提示词需要被截断因为…'],
    ['Run the tests and fix the failures in internal/cli please', 'Run the tests and fix the failures in in…'],
    ['短', '短'],
    ['', ''],
  ]) assert.equal(nzu.autoTitle(text), want, JSON.stringify(text));
  assert.equal(nzu.sessionTitleText({ user_label: 'iso 我起的名。', last_prompt: '继续' }), 'iso 我起的名。');
  assert.equal(nzu.sessionTitleText({ last_prompt: '继续。再看看' }), '继续');
  assert.equal(nzu.sessionTitleText(null), '');
});

test('failureText names a death reason or an error class, never "other"', () => {
  const CODE = NZ_CONTRACT.DEATH_REASON_PREFIX.CODE;
  for (const [reason, cls, want] of [
    [CODE + '-1', 'other', 'CLI 进程被信号终止'],
    ['weird', 'auth', '凭证 / 权限拒绝'],
    ['', 'network', '网络断了'],
    ['weird', 'other', ''],
    ['', '', ''],
    ['', '__proto__', ''],
  ]) assert.equal(nzu.failureText(reason, cls), want, reason + '/' + cls);
});

// A failure custody retried in vain keeps its since; the verdict that saw
// the retry still holds, one older than a send does not.
test('sessionHealthState keeps a verdict that took in the last activity', () => {
  const row = (seen) => ({ state: 'ready', last_active: 3000, health: { state: 'failed', since: 1000, seen } });
  for (const [seen, want] of [[3000, 'failed'], [2000, 'idle'], [undefined, 'idle']]) {
    assert.equal(nzu.sessionHealthState(row(seen)), want, String(seen));
  }
  assert.equal(nzu.sessionHealthState({ state: 'ready', last_active: 1000, health: { state: 'failed', since: 1000 } }), 'failed');
});

// Q11: a tooltip says a death in words, never as death_reason=….
test('evidenceCause and evidenceText put a health evidence in words', () => {
  const CODE = NZ_CONTRACT.DEATH_REASON_PREFIX.CODE;
  for (const [ev, cls, cause, text] of [
    [nzu.DEATH_EVIDENCE + CODE + '-1', 'other', 'CLI 进程被信号终止', 'CLI 进程被信号终止'],
    [nzu.DEATH_EVIDENCE + 'weird', '', '', nzu.DEATH_EVIDENCE + 'weird'],
    ['api error 403', 'auth', '凭证 / 权限拒绝', '凭证 / 权限拒绝 · api error 403'],
    ['turn in progress', '', '', 'turn in progress'],
    [undefined, undefined, '', ''],
  ]) {
    assert.equal(nzu.evidenceCause(ev, cls), cause, ev + '/' + cls);
    assert.equal(nzu.evidenceText(ev, cls), text, ev + '/' + cls);
  }
});

// --- cron_format.js ---

test('firstNonEmptyLine trims to the first non-blank line and cuts by code point', () => {
  for (const v of [undefined, null, '', '  \n\t\n']) assert.equal(cf.firstNonEmptyLine(v), '');
  assert.equal(cf.firstNonEmptyLine('\n   \n  hi there  \nnext'), 'hi there');
  assert.equal(cf.firstNonEmptyLine(123), '123');
  assert.equal(cf.firstNonEmptyLine('a'.repeat(60)), 'a'.repeat(60));
  assert.equal(cf.firstNonEmptyLine('a'.repeat(61)), 'a'.repeat(60) + '…');
  assert.equal(cf.firstNonEmptyLine('abcdef', 0), 'abcdef');
  assert.equal(cf.firstNonEmptyLine('😀😀😀', 2), '😀😀…');
  assert.equal(cf.firstNonEmptyLine('😀😀', 2), '😀😀');
});

test('calendarDayDelta counts local midnights, across a DST change too', () => {
  assert.equal(cf.calendarDayDelta(at(2026, 6, 14, 23, 59), at(2026, 6, 15, 0, 1)), 1);
  assert.equal(cf.calendarDayDelta(at(2026, 6, 15, 0, 1), at(2026, 6, 15, 23, 59)), 0);
  assert.equal(cf.calendarDayDelta(at(2026, 6, 15, 1), at(2026, 6, 15, 1) - 26 * HOUR), -2);
  assert.equal(cf.calendarDayDelta(at(2026, 12, 31, 22), at(2027, 1, 1, 2)), 1);
  // 2026-03-08 is a 23-hour day in New York and 2026-11-01 a 25-hour one.
  assert.equal(at(2026, 3, 9) - at(2026, 3, 8), 23 * HOUR, 'TZ did not take effect');
  assert.equal(cf.calendarDayDelta(at(2026, 3, 8), at(2026, 3, 9)), 1);
  assert.equal(cf.calendarDayDelta(at(2026, 3, 7, 12), at(2026, 3, 9, 12)), 2);
  assert.equal(cf.calendarDayDelta(at(2026, 11, 1), at(2026, 11, 2)), 1);
  assert.equal(cf.calendarDayDelta(at(2026, 10, 31, 12), at(2026, 11, 2, 12)), 2);
});

test('formatWhenColloquial buckets a future time from minutes to days', () => {
  const now = at(2026, 6, 15, 10, 0);
  freeze(now);
  const cases = [
    [0, '—', false], [now - 1, '即将', true], [now + 30 * 1000, '片刻后', true], [now + MIN, '1 分钟后', true],
    [now + 10 * MIN - 1, '9 分钟后', true], [now + 10 * MIN, '10 分钟后', false], [now + 59 * MIN, '59 分钟后', false],
    [now + HOUR, '约 1 小时后', false], [at(2026, 6, 15, 23, 59), '约 13 小时后', false],
    [at(2026, 6, 16, 0, 0), '明早 00:00', false], [at(2026, 6, 16, 11, 59), '明早 11:59', false],
    [at(2026, 6, 16, 12, 0), '明日 12:00', false], [at(2026, 6, 18, 2, 5), '3 天后 · 02:05', false],
  ];
  for (const [ms, label, imminent] of cases) assert.deepEqual(cf.formatWhenColloquial(ms), { label, imminent }, label);
});

test('formatAgoColloquial says yesterday by calendar date, not by 24 hours', () => {
  const now = at(2026, 6, 15, 1, 0);
  freeze(now);
  const cases = [
    [0, ''], [now - 59 * 1000, '刚刚'], [now - MIN, '1 分钟前'], [now - 59 * MIN, '59 分钟前'],
    [now - HOUR, '1 小时前'], [now - HOUR - MIN, '昨天 23:59'], [now - 25 * HOUR, '昨天 00:00'],
    [now - 25 * HOUR - MIN, '2 天前'], [at(2026, 6, 8, 12), '7 天前'],
  ];
  for (const [ms, want] of cases) assert.equal(cf.formatAgoColloquial(ms), want, want);
});

test('formatRunningElapsed counts up from the start and wraps at minutes and hours', () => {
  const now = at(2026, 6, 15, 10, 0);
  freeze(now);
  const cases = [
    [0, '正在运行'], [now + 1000, '正在运行'], [now, '运行中 0s'], [now - 59999, '运行中 59s'],
    [now - 60000, '运行中 1m 0s'], [now - 61000, '运行中 1m 1s'], [now - HOUR + 1000, '运行中 59m 59s'], [now - HOUR - 2 * MIN, '运行中 1h 2m'],
  ];
  for (const [startedAt, want] of cases) assert.equal(cf.formatRunningElapsed(startedAt), want, want);
});

test('cronErrorClassLabel names every cron error class and passes others through', () => {
  const classes = goConsts('internal/runtelemetry/state.go', 'ErrorClass')
    .filter(([name, v]) => v !== '' && !name.startsWith('ErrClassSysession'));
  for (const [name, v] of classes) assert.notEqual(cf.cronErrorClassLabel(v), v, `${name} (${v}) has no label`);
  assert.equal(cf.cronErrorClassLabel('turn_failed'), '后端报错');
  for (const v of ['brand_new', 'constructor', 'toString', '__proto__']) assert.equal(cf.cronErrorClassLabel(v), v);
  for (const v of ['', undefined, null]) assert.equal(cf.cronErrorClassLabel(v), '');
});

test('cronJobLedgerCostHtml renders the 30-day figure and notes dropped entries', () => {
  delete cronJobCostCache.j1;
  assert.equal(cf.cronJobLedgerCostHtml('j1'), '');
  cronJobCostCache.j1 = { usd: 0, entries: 0, dropped: 0 };
  assert.equal(cf.cronJobLedgerCostHtml('j1'), '');
  cronJobCostCache.j1 = { usd: 1.5, entries: 4, dropped: 0 };
  const plain = cf.cronJobLedgerCostHtml('j1');
  assert.match(plain, /^<span class="ct-cost-ledger" title="近 30 天账本合计：4 条账本记录[^"]*">30 天 \$1\.50<\/span>$/);
  assert.doesNotMatch(plain, /丢弃/);
  cronJobCostCache.j1 = { usd: 0.002, entries: 4, dropped: 2 };
  assert.match(cf.cronJobLedgerCostHtml('j1'), /；账本曾丢弃 2 条，可能偏低">30 天 \$0\.0020</);
  delete cronJobCostCache.j1;
});

// --- session_ident.js ---

test('sid and discoveredKey default the node to local; the pid round-trips', () => {
  assert.equal(si.sid('k', undefined), 'k\tlocal');
  assert.equal(si.sid('k', 'n1'), 'k\tn1');
  for (const [pid, node] of [[123, undefined], [1, 'local'], [98765, 'n:with:colons'], [7, '']]) {
    const key = si.discoveredKey(pid, node);
    assert.equal(si.isDiscoveredKey(key), true, key);
    assert.equal(si.parseDiscoveredPid(key), pid, key);
  }
  assert.equal(si.discoveredKey(5), '_discovered:5:local');
  for (const k of ['x_discovered:1', 'local:1', '', null, 42]) assert.equal(si.isDiscoveredKey(k), false, String(k));
});

test('discovered items are found and dropped by pid and node together', () => {
  sessionList.discoveredItems = [{ pid: 1 }, { pid: 1, node: 'n1' }, { pid: 2, node: 'local' }];
  assert.equal(si.sameDiscovered({ pid: 2 }, 2, 'local'), true);
  assert.equal(si.sameDiscovered({ pid: 2, node: 'n1' }, 2), false);
  assert.equal(si.findDiscovered(1, 'n1').node, 'n1');
  assert.equal(si.findDiscovered(2), sessionList.discoveredItems[2]);
  assert.equal(si.findDiscovered(3), null);
  si.dropDiscovered(1, 'local');
  assert.deepEqual(sessionList.discoveredItems, [{ pid: 1, node: 'n1' }, { pid: 2, node: 'local' }]);
  sessionList.discoveredItems = [];
});

test('nodeColor is the same palette entry for an id on every load', () => {
  const cases = [['', '#1f6feb'], ['a', '#0550ae'], ['local', '#0550ae'], ['node-eu-west-1', '#0550ae'],
    ['macbook-pro.internal.example.com', '#1f6feb'], ['香港节点', '#6e40c9']];
  for (const [id, want] of cases) assert.equal(si.nodeColor(id), want, id);
});

test('isMultiNode is true once any remote node is known', () => {
  const cases = [[{}, false], [{ local: {} }, false], [{ n1: {} }, true], [{ local: {}, n1: {} }, true]];
  for (const [nodes, want] of cases) {
    sessionList.nodesData = nodes;
    assert.equal(si.isMultiNode(), want, JSON.stringify(nodes));
  }
  sessionList.nodesData = {};
});

test('projectDisplayLabel prefers a trimmed display_name; the prefix carries its own space', () => {
  assert.equal(si.projectDisplayLabel(null), '');
  assert.equal(si.projectDisplayLabel({ name: 'dir', config: { display_name: '  Shown  ' } }), 'Shown');
  assert.equal(si.projectDisplayLabel({ name: 'dir', config: { display_name: '   ' } }), 'dir');
  assert.equal(si.projectDisplayLabel({ name: '<b>' }), '<b>');
  assert.equal(si.projectDisplayLabel({}), '');
  assert.equal(si.projectDisplayPrefix(null), '');
  assert.equal(si.projectDisplayPrefix({ config: { emoji: ' 🚀 ' } }), '🚀 ');
  assert.equal(si.projectDisplayPrefix({ config: { emoji: ' ' } }), '');
  assert.equal(si.projectDisplayPrefix({ name: 'x' }), '');
});

test('matchProject takes the longest project path that contains the workspace', () => {
  sessionList.projectsData = [];
  assert.equal(si.matchProject('/w/a'), '');
  sessionList.projectsData = [{ name: 'wa', path: '/w/a/' }, { name: 'w', path: '/w' }, { name: 'wab', path: '/w/ab' }];
  assert.equal(si.matchProject('/w/a/x'), 'wa');
  assert.equal(si.matchProject('/w/a'), 'wa');
  assert.equal(si.matchProject('/w/abc'), 'w');
  assert.equal(si.matchProject('/w/ab/'), 'wab');
  assert.equal(si.matchProject('/other'), '');
  assert.equal(si.matchProject(''), '');
  sessionList.projectsData = [];
});

test('sessionTypeTag escapes the label and defaults to CLI', () => {
  assert.equal(si.sessionTypeTag(''), '<span class="sc-type-tag">CLI</span>');
  assert.equal(si.sessionTypeTag('<Kiro>'), '<span class="sc-type-tag">&lt;Kiro&gt;</span>');
});

test('node name and status: local follows the WS state, a remote its snapshot', () => {
  sessionList.nodesData = { n1: { display_name: 'Tokyo', status: 'unreachable' }, n2: {} };
  assert.equal(si.getNodeDisplayName(undefined), '本地');
  assert.equal(si.getNodeDisplayName('local'), '本地');
  assert.equal(si.getNodeDisplayName('n1'), 'Tokyo');
  assert.equal(si.getNodeDisplayName('n2'), 'n2');
  assert.equal(si.getNodeDisplayName('n3'), 'n3');
  const wsCases = [[WS_STATES.CONNECTED, 'ok'], [WS_STATES.CONNECTING, 'connecting'], [WS_STATES.AUTH, 'connecting'],
    [WS_STATES.OFF, 'offline'], [WS_STATES.DISCONNECTED, 'offline']];
  const saved = wsm.state;
  for (const [st, want] of wsCases) {
    wsm.state = st;
    assert.equal(si.getNodeStatus('local'), want, st);
    assert.equal(si.getNodeStatus(''), want, st);
  }
  wsm.state = saved;
  assert.equal(si.getNodeStatus('n1'), 'unreachable');
  assert.equal(si.getNodeStatus('n2'), 'offline');
  assert.equal(si.getNodeStatus('n3'), 'offline');
  sessionList.nodesData = {};
  assert.equal(si.statusLabelForNode('ok'), 'connected');
  assert.equal(si.statusLabelForNode('authenticating'), 'authenticating');
  assert.equal(si.statusLabelForNode('weird'), 'weird');
});

test('nodeServesFiles: local always, a remote node only with the files capability', () => {
  sessionList.nodesData = { n1: { caps: ['files', 'gemini'] }, n2: { caps: ['gemini'] }, n3: {} };
  for (const [id, want] of [[undefined, true], ['local', true], ['n1', true], ['n2', false], ['n3', false], ['n4', false]]) {
    assert.equal(si.nodeServesFiles(id), want, String(id));
  }
  sessionList.nodesData = {};
});

test('isInternalEvent hides exactly the contract\'s internal event types', () => {
  const internal = new Set(NZ_CONTRACT.ENUMS.EVENT_TYPE_INTERNAL);
  for (const t of NZ_CONTRACT.ENUMS.EVENT_TYPE) assert.equal(si.isInternalEvent({ type: t }), internal.has(t), t);
  assert.equal(si.isInternalEvent(null), false);
  assert.equal(si.isInternalEvent({ type: 'brand_new' }), false);
});

test('backgroundTasksText counts the open tasks and names the first two', () => {
  assert.equal(nzu.backgroundTasksText(0, ['x']), '');
  assert.equal(nzu.backgroundTasksText(undefined, []), '');
  assert.equal(nzu.backgroundTasksText(1, ['ssh bench ./run.sh']), '1 个任务 · ssh bench ./run.sh');
  assert.equal(nzu.backgroundTasksText(3, ['a', ' b\n c ', 'd']), '3 个任务 · a、b c 等');
  assert.equal(nzu.backgroundTasksText(2, []), '2 个任务');
  assert.equal(nzu.backgroundTasksText(1, ['x'.repeat(50)]), '1 个任务 · ' + 'x'.repeat(40) + '…');
});

test('fetchJSON: cond asks by the last tag and a 304 gives the last answer afresh', async () => {
  const real = globalThis.fetch;
  const asked = [];
  let body = '{"items":[1]}', tag = 'W/"a"';
  globalThis.fetch = async (url, opts) => {
    const inm = (opts.headers || {})['If-None-Match'];
    asked.push([url, inm]);
    return inm === tag ? new Response(null, { status: 304 }) : new Response(body, { headers: { ETag: tag } });
  };
  try {
    const first = await nzu.fetchJSON('/x', { cond: true });
    first.items.push(2); // the caller's own copy
    assert.deepEqual(await nzu.fetchJSON('/x', { cond: true }), { items: [1] });
    await nzu.fetchJSON('/other', { cond: true });
    await nzu.fetchJSON('/x');
    assert.deepEqual(asked, [['/x', undefined], ['/x', 'W/"a"'], ['/other', undefined], ['/x', undefined]]);
    body = '{"items":[]}';
    tag = 'W/"b"';
    assert.deepEqual(await nzu.fetchJSON('/x', { cond: true }), { items: [] });
    assert.equal((await nzu.fetchJSON('/x', { cond: true })).items.length, 0);
  } finally { globalThis.fetch = real; }
});
