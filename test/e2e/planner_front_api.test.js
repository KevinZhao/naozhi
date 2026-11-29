// E2E: the mock's stand-ins for the conversation of a line of work (planner
// RFC §15.24 ②) answer as the gateway's routes do — the page of a later
// change is written against them: GET /api/planner/fronts with each line's
// sessions, GET /api/planner/fronts/talk paged by one cursor back and one
// mark forward, POST /api/planner/fronts/send saying where the words went.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');

const TASK = 'task:0a1b2c3d4e5f';
const YOURS = 'dashboard:direct:u:general';

function fixture() {
  const t0 = Date.now() - 3600e3;
  const ev = (time, type, text, extra) => ({ uuid: type + time, time, type, summary: text, detail: text, ...extra });
  const sessions = [
    { key: TASK, title: '更新并分析', live: true, status: 'running', task: 'doing', last_active: new Date(t0 + 50e3).toISOString() },
    { key: YOURS, title: '查账单', live: true, status: 'waiting', task: 'waiting', last_active: new Date(t0 + 20e3).toISOString() },
  ];
  return {
    t0,
    fronts: {
      writable: true,
      fronts: [{ id: 'cost', name: '费用跟踪', state: '十月账单已出', sessions: [YOURS], members: sessions,
        created: new Date(t0).toISOString(), updated: new Date(t0).toISOString() }],
      items: [],
      loose: [{ key: 'task:ffffffffffff', title: '修 lint', live: true, status: 'idle', task: 'doing', finding: 'f1' }],
    },
    frontTalk: {
      cost: {
        front: { id: 'cost', name: '费用跟踪' },
        sessions,
        entries: [
          { key: TASK, title: '更新并分析', kind: 'brief', time: t0, event: ev(t0, 'user', '更新十月账单并分析', { source: 'planner' }) },
          { key: TASK, title: '更新并分析', kind: 'reply', time: t0 + 10e3, event: ev(t0 + 10e3, 'text', '十月比九月多三成') },
          { key: YOURS, title: '查账单', kind: 'user', time: t0 + 20e3, event: ev(t0 + 20e3, 'user', '账单在哪看') },
          { key: TASK, title: '更新并分析', kind: 'note', time: t0 + 30e3, note: { id: 'n1', key: TASK, kind: 'planner', text: '增量来自新开的三台' } },
          { key: TASK, title: '更新并分析', kind: 'report', time: t0 + 40e3, event: ev(t0 + 40e3, 'text', '分析完了'), report: { state: 'done', summary: '分析完了' } },
        ],
      },
    },
    frontSend: {},
  };
}

test('the mock serves a line\'s sessions, its conversation by pages, and what is said to it', async ({ request }) => {
  const fx = fixture();
  const mock = await startMockServer({ fronts: fx.fronts, frontTalk: fx.frontTalk, frontSend: fx.frontSend });
  const get = async (path) => {
    const r = await request.get(mock.url + path);
    return { code: r.status(), body: r.status() === 200 ? await r.json() : null };
  };
  const post = async (data) => {
    const r = await request.post(mock.url + '/api/planner/fronts/send', { data });
    return { code: r.status(), body: await r.json() };
  };

  // The ledger with each line's sessions and the ones on no line.
  const led = (await get('/api/planner/fronts')).body;
  expect(led.fronts[0].members.map(s => s.key + ' ' + s.status)).toEqual([TASK + ' running', YOURS + ' waiting']);
  expect(led.loose.map(s => s.key)).toEqual(['task:ffffffffffff']);

  // The latest page, then back by the cursor until none remains.
  let page = (await get('/api/planner/fronts/talk?id=cost&limit=2')).body;
  expect(page.entries.map(e => e.kind)).toEqual(['note', 'report']);
  expect(page.has_more).toBe(true);
  expect(page.mark).toBe(fx.t0 + 40e3);
  const mark = page.mark;
  const kinds = page.entries.map(e => e.kind);
  while (page.has_more) {
    page = (await get('/api/planner/fronts/talk?id=cost&limit=2&before=' + page.before)).body;
    kinds.unshift(...page.entries.map(e => e.kind));
    expect(page.mark).toBeUndefined();
  }
  expect(kinds).toEqual(['brief', 'reply', 'user', 'note', 'report']);
  expect(page.sessions.map(s => s.key)).toEqual([TASK, YOURS]);
  expect((await get('/api/planner/fronts/talk?id=nope')).code).toBe(404);

  // What you say goes to the line's latest session and shows in the news
  // from the mark on.
  let sent = await post({ id: 'cost', text: '那几台还在吗' });
  expect(sent).toEqual({ code: 202, body: { status: 'accepted', route: 'sent', key: TASK } });
  const news = (await get('/api/planner/fronts/talk?id=cost&after=' + mark + '&hold=' + (fx.t0 + 5e3))).body;
  expect(news.entries.map(e => e.kind + ':' + (e.event.summary))).toEqual(['report:分析完了', 'user:那几台还在吗']);
  expect(news.mark).toBeGreaterThan(mark);
  // As the gateway answers news: no sessions (the ledger's read has them),
  // and a mark of 0 is no way to read from the start.
  expect(news.sessions).toBeUndefined();
  expect((await get('/api/planner/fronts/talk?id=cost&after=0')).code).toBe(400);

  // Handed to the Planner; to one session by key; refused.
  fx.frontSend.route = 'handed';
  sent = await post({ id: 'cost', text: '接着做' });
  expect(sent.body).toEqual({ status: 'accepted', route: 'handed', key: 'planner:main' });
  fx.frontSend.route = 'reopened';
  sent = await post({ key: YOURS, text: '看主账号' });
  expect(sent.body).toEqual({ status: 'accepted', route: 'reopened', key: YOURS });
  fx.frontSend.fail = { status: 409, error: '这个会话已经不在了，消息送不到' };
  sent = await post({ key: YOURS, text: 'x' });
  expect(sent).toEqual({ code: 409, body: { error: '这个会话已经不在了，消息送不到' } });
  delete fx.frontSend.fail;
  fx.fronts.writable = false;
  sent = await post({ id: 'cost', text: 'x' });
  expect(sent).toEqual({ code: 403, body: { error: 'fronts_readonly_remote' } });

  expect(mock.frontSendCalls.map(c => c.id || c.key)).toEqual(['cost', 'cost', YOURS, YOURS, 'cost']);
  expect(mock.frontTalkCalls[0]).toEqual({ id: 'cost', before: 0, after: null, hold: null, limit: 2 });
  expect(mock.frontTalkCalls.find(c => c.after === mark).hold).toBe(fx.t0 + 5e3);
  mock.server.close();
});
