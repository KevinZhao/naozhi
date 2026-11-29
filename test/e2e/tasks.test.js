// E2E: the tasks of GET /api/tasks on the Planner page (tasks.js, planner
// RFC §15.4, D85, §15.7) are three folds of the left column's 其他 (§15.24
// ③) — 会话 (the sessions on no line of work, 等你 and 失败 first),
// 你的待办与提醒 (the promises) and 已完成 — each counted on the folded 其他
// line and on its own heading, and folded until asked for; each card's
// state said once (its badge) with who set it only when not the default (the
// Planner's judgment and its reason); the card's "⋯" marks a task done as yours
// through POST /api/tasks/state, a done one reopens, and a dispatched
// session's title opens it in the middle column, whose header has 停止
// while it is in progress. A session's "⋯ → 原始记录" and 看原始记录 › under
// its expanded digest open it on its raw record, tool calls and all, at
// the latest, also when it is open already; the title still opens it on its
// milestones (D124). A promise has no 原始记录.
const { test, expect } = require('@playwright/test');
const { startMockServer } = require('./mock-server');
const { waitForWs } = require('./shim_wait');
const { openOther } = require('./planner_left');

const PLANNER = 'planner:main';
const TASK = 'task:ab12cd34ef56';
const now = Date.now();
const iso = (ms) => new Date(ms).toISOString();

function tasks() {
  return {
    tasks: [
      { id: TASK, kind: 'session', title: 'iso 写 hello', state: 'waiting', by: 'health', at: iso(now - 5 * 60000), created: iso(now - 3600000), health: 'waiting', digest: true },
      { id: 'pr_cond', kind: 'promise', title: 'iso CI 绿了告诉你', state: 'doing', at: iso(now - 7200000), created: iso(now - 7200000), close_when: 'master CI 绿' },
      { id: 'pr_later', kind: 'promise', title: 'iso 明早提醒你看压测结果', state: 'remind', at: iso(now - 600000), created: iso(now - 600000), due: iso(now + 20 * 3600000) },
      { id: 'task:done1', kind: 'session', title: 'iso 跑测试', state: 'done', by: 'planner', why: '它汇报测试全部通过', at: iso(now - 1800000), created: iso(now - 7200000) },
    ],
  };
}

for (const [name, viewport] of [['desktop', { width: 1280, height: 800 }], ['mobile', { width: 390, height: 844 }]]) {
  test(`任务 on the Planner page (${name})`, async ({ browser }) => {
    const ctx = await browser.newContext({ viewport });
    const page = await ctx.newPage();
    const data = tasks();
    const mock = await startMockServer({
      ws: true, tasks: data, plannerEvents: [], inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } },
      planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
      // Enough of a record that the stream overflows: where it lands is
      // then something to check.
      keyEvents: { [TASK]: [
        ...Array.from({ length: 30 }, (_, i) => ({ type: 'text', detail: 'iso 进度 ' + i + '：检查了一遍目录结构，确认 hello.md 应该写在仓库根下。', time: now - 600000 + i * 1000, uuid: 'tk-f' + i })),
        { type: 'tool_use', tool: 'Write', summary: 'Write hello.md', time: now - 90000, uuid: 'tk-tu1' },
        { type: 'text', detail: 'iso hello.md 写好了', time: now - 60000, uuid: 'tk-t1' },
      ] },
      digests: { [TASK]: '# iso 写 hello\n\n## 目标\n\n写 hello.md。\n' },
    });
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-planner');
      if (name === 'mobile') {
        // The folded block counts what waits on you and the lines of work,
        // not the tasks.
        await expect(page.locator('#pl-left-toggle')).toHaveText('要你处理 0 · 事 0');
        await page.click('#pl-left-toggle');
      }
      const group = page.locator('#pl-task');
      // 其他 is one line that counts what it holds; its folds show only
      // once it is unfolded, after what waits on you and the lines of work,
      // as on a desktop.
      await expect(page.locator('#pl-other-toggle')).toHaveText('其他 会话 1 · 待办 2 · 已完成 1');
      await expect(page.locator('#pl-other-toggle')).toHaveAttribute('aria-expanded', 'false');
      await expect(page.locator('#pl-other')).toBeHidden();
      await openOther(page);
      const [tk, wait, things] = await Promise.all([group.boundingBox(), page.locator('#pl-wait').boundingBox(), page.locator('#pl-front').boundingBox()]);
      expect(wait.y).toBeLessThan(things.y);
      expect(things.y).toBeLessThan(tk.y);
      // Each fold counts its own, and lists nothing until unfolded.
      await expect(group.locator('.tk-sec > .tk-sec-h')).toHaveText(['会话 1', '你的待办与提醒 2', '已完成 1']);
      await expect(group.locator('.tk-card')).toHaveCount(0);
      await openOther(page, 'sess', 'promise');
      // 会话 is the sessions on no line of work; the promises, the one to
      // do and the one to remind you, are a fold of their own.
      const doing = group.locator('.tk-sec-sess .tk-card');
      await expect(doing.locator('.tk-title')).toHaveText(['iso 写 hello']);
      const promises = group.locator('.tk-sec-promise .tk-card');
      await expect(promises.locator('.tk-title')).toHaveText(['iso CI 绿了告诉你', 'iso 明早提醒你看压测结果']);
      // The state is the badge's, said once; the default source goes unsaid.
      await expect(doing.locator('.tk-badge')).toHaveText(['等你']);
      await expect(promises.locator('.tk-badge')).toHaveText(['进行中', '待提醒']);
      await expect(doing.nth(0).locator('.tk-open')).toHaveCount(1);
      await expect(doing.nth(0)).not.toContainText('按健康状态');
      await expect(promises.locator('.tk-open')).toHaveCount(0);
      await expect(promises.nth(0).locator('.tk-now')).toHaveText('完成条件：master CI 绿');
      // No control shows until "⋯" opens the card's row.
      await expect(group.locator('.tk-act, select')).toHaveCount(0);
      // A point in time reads M/D HH:mm, as everywhere on the page (D92).
      await expect(promises.nth(1).locator('.tk-now')).toHaveText(/到点提醒 \d{1,2}\/\d{1,2} \d\d:\d\d/);
      // 已完成 is folded; unfolded, the Planner's judgment and its reason.
      await expect(group.locator('.tk-sec-done .tk-card')).toHaveCount(0);
      await openOther(page, 'done');
      const done = group.locator('.tk-sec-done .tk-card');
      await expect(done.locator('.tk-now')).toHaveText('Planner 判断：它汇报测试全部通过');
      await expect(done.locator('.tk-badge')).toHaveText('已完成');
      await done.locator('.tk-more').click();
      await expect(done.locator('.tk-more')).toHaveAttribute('aria-expanded', 'true');
      await expect(done.locator('.tk-act')).toHaveText(['重新打开', '原始记录']);
      await page.screenshot({ path: test.info().outputPath(`tasks-${name}.png`) });

      // Marking the promise done from its "⋯": yours, and folded away.
      await promises.nth(0).locator('.tk-more').click();
      // One card's row is open at a time.
      await expect(group.locator('.tk-acts')).toHaveCount(1);
      await expect(promises.nth(0).locator('.tk-act')).toHaveText(['标为已完成']);
      await promises.nth(0).locator('.tk-done').click();
      await expect.poll(() => mock.tasksCalls).toEqual([{ id: 'pr_cond', state: 'done' }]);
      await expect(group.locator('.tk-sec-promise > .tk-sec-h')).toHaveText('你的待办与提醒 1');
      // A repaint leaves the folds as they were.
      await expect(group.locator('[data-action="tasks-fold"]')).toHaveText(['会话 1', '你的待办与提醒 1', '已完成 2']);
      await expect(group.locator('[data-action="tasks-fold"][aria-expanded="true"]')).toHaveCount(3);
      await expect(page.locator('#pl-other-toggle')).toHaveText('其他 会话 1 · 待办 1 · 已完成 2');
      await expect(group.locator('.tk-sec-done .tk-card[data-id="pr_cond"] .tk-now')).toHaveText('你标记');
      await expect(group.locator('.tk-acts')).toHaveCount(0);
      // Reopening the session the Planner judged done.
      const done1 = group.locator('.tk-card[data-id="task:done1"]');
      await done1.locator('.tk-more').click();
      await done1.locator('.tk-reopen').click();
      await expect.poll(() => mock.tasksCalls.length).toBe(2);
      expect(mock.tasksCalls[1]).toEqual({ id: 'task:done1', state: 'doing' });
      await expect(group.locator('.tk-sec-sess .tk-card[data-id="task:done1"]')).toBeVisible();
      // The session waiting on you, marked back in progress from its "⋯",
      // which offers 停止 too while it runs.
      const waiting = group.locator('.tk-card[data-id="' + TASK + '"]');
      await waiting.locator('.tk-more').click();
      await expect(waiting.locator('.tk-act')).toHaveText(['停止', '标为进行中', '标为已完成', '原始记录']);
      await waiting.locator('.tk-doing').click();
      await expect.poll(() => mock.tasksCalls.length).toBe(3);
      expect(mock.tasksCalls[2]).toEqual({ id: TASK, state: 'doing' });
      await expect(waiting.locator('.tk-badge')).toHaveText('进行中');
      await expect(waiting.locator('.tk-meta')).toContainText('你标记');

      // "⋯ → 原始记录" opens it in the middle column on its raw record, tool
      // calls and all, scrolled to the latest; the header offers 只看里程碑.
      const sess = page.locator('#pl-sess-stream');
      const rawBtn = page.locator('#pl-sess-raw');
      const unfold = async () => { if (name === 'mobile') await page.click('#pl-left-toggle'); };
      await waiting.locator('.tk-more').click();
      await expect(waiting.locator('.tk-raw')).toHaveAttribute('title', '打开这个会话，连工具调用一起看');
      await waiting.locator('.tk-raw').click();
      await expect(page.locator('#planner-main')).toHaveClass(/pl-sess-open/);
      await expect(sess.locator('.event.tool_use')).toHaveCount(1);
      await expect(sess).toContainText('iso hello.md 写好了');
      await expect(rawBtn).toHaveText('只看里程碑');
      await expect(rawBtn).toHaveAttribute('aria-pressed', 'true');
      const events = page.locator('#pl-sess-events');
      const fromBottom = () => events.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
      expect(await events.evaluate((el) => el.scrollHeight - el.clientHeight)).toBeGreaterThan(200);
      await expect.poll(fromBottom).toBeLessThan(41);
      // The "⋯" it was picked from folded.
      await expect(group.locator('.tk-acts')).toHaveCount(0);
      await page.screenshot({ path: test.info().outputPath(`tasks-raw-${name}.png`) });
      // Back on its milestones, the session open: 原始记录 switches it to raw.
      await rawBtn.click();
      await expect(sess.locator('.event.tool_use')).toHaveCount(0);
      await expect(rawBtn).toHaveText('原始记录');
      await unfold();
      await waiting.locator('.tk-more').click();
      await waiting.locator('.tk-raw').click();
      await expect(sess.locator('.event.tool_use')).toHaveCount(1);
      await expect(rawBtn).toHaveText('只看里程碑');
      // So does 看原始记录 › under its expanded digest.
      await rawBtn.click();
      await expect(sess.locator('.event.tool_use')).toHaveCount(0);
      await unfold();
      await waiting.locator('.tk-expand').click();
      await expect(waiting.locator('.tk-digest .md-h2')).toHaveText('目标');
      const digestRaw = waiting.locator('.tk-digest-raw .pl-link');
      await expect(digestRaw).toHaveText('看原始记录 ›');
      await digestRaw.click();
      await expect(sess.locator('.event.tool_use')).toHaveCount(1);
      await expect(rawBtn).toHaveText('只看里程碑');
      // Read up on its raw record, either entry lands on the latest again.
      for (const entry of ['digest', 'acts']) {
        await events.evaluate((el) => { el.scrollTop = 0; });
        await expect.poll(fromBottom).toBeGreaterThan(200);
        await unfold();
        if (entry === 'acts') await waiting.locator('.tk-more').click();
        await (entry === 'acts' ? waiting.locator('.tk-raw') : digestRaw).click();
        await expect.poll(fromBottom).toBeLessThan(41);
        await expect(rawBtn).toHaveText('只看里程碑');
      }
      // Back to the Planner: the switch is not remembered, the title opens
      // it on its milestones.
      await page.click('.pl-crumb [data-action="planner-close-session"]');
      await expect(page.locator('#planner-main')).not.toHaveClass(/pl-sess-open/);
      await unfold();
      // The "⋯"'s 原始记录 and 看原始记录 › share an action and a key: a
      // repaint (the list refetched on a turn's frame) keeps the focus on
      // the one it was on.
      await waiting.locator('.tk-more').click();
      await waiting.locator('.tk-raw').focus();
      data.tasks[0].title = 'iso 写 hello 改';
      for (const c of mock.wsConnections) c.send({ type: 'session_state', key: TASK, state: 'ready' });
      await expect(waiting.locator('.tk-title')).toHaveText('iso 写 hello 改');
      await expect(waiting.locator('.tk-digest-raw .pl-link')).toHaveCount(1);
      await expect(waiting.locator('.tk-raw')).toBeFocused();
      await waiting.locator('.tk-more').click();

      // A dispatched session's title opens it in the middle column, whose
      // header stops it while it is in progress.
      await group.locator('.tk-card[data-id="' + TASK + '"] .tk-open').click();
      await expect(page.locator('#planner-main')).toHaveClass(/pl-sess-open/);
      await expect(page.locator('#pl-sess-stream')).toContainText('iso hello.md 写好了');
      await expect(sess.locator('.event.tool_use')).toHaveCount(0);
      await expect(rawBtn).toHaveText('原始记录');
      const stop = page.locator('#pl-sess-stop');
      await expect(stop).toBeVisible();
      await page.screenshot({ path: test.info().outputPath(`tasks-session-${name}.png`) });
      await stop.click();
      await expect.poll(() => mock.taskStopCalls).toEqual([{ id: TASK }]);
      await expect(stop).toBeHidden();
    } finally {
      await ctx.close();
      mock.server.close();
    }
  });
}

// 会话 lists the sessions the Planner dispatched before the ones you
// opened, which are marked 你开的; the promises are a fold of their own, and
// with nothing in it 其他 takes no room.
test('会话 lists the dispatched sessions before yours; the promises are their own fold', async ({ browser }) => {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 } });
  const page = await ctx.newPage();
  const promise = (id, title, extra) => ({ id, kind: 'promise', title, state: 'doing', at: iso(now - 3600000), created: iso(now - 7200000), ...extra });
  const data = {
    tasks: [
      promise('pr_a', 'iso 会后把结论发给大家', { close_when: '你确认发出' }),
      promise('pr_b', 'iso 周五前交自评'),
      { id: 'dashboard:direct:u1:general', kind: 'session', group: 'yours', title: 'iso 你开的一个会话', state: 'doing', by: 'health', health: 'idle', at: iso(now - 600000), created: iso(now - 3600000) },
      promise('pr_c', 'iso 明早提醒你看压测结果', { state: 'remind', due: iso(now + 20 * 3600000) }),
    ],
  };
  const mock = await startMockServer({
    ws: true, tasks: data, plannerEvents: [], inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } },
    planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
  });
  try {
    await page.goto(mock.url + '/dashboard');
    await waitForWs(page, 'CONNECTED');
    await page.click('#abnav-planner');
    const toggle = page.locator('#pl-left-toggle');
    await expect(toggle).toHaveText('要你处理 0 · 事 0');
    await toggle.click();
    const group = page.locator('#pl-task');
    await expect(page.locator('#pl-other-toggle')).toHaveText('其他 会话 1 · 待办 3');
    await openOther(page, 'sess', 'promise');
    await expect(group.locator('.tk-sec > .tk-sec-h')).toHaveText(['会话 1', '你的待办与提醒 3']);
    await expect(group.locator('.tk-sec-sess .tk-card .tk-yours')).toHaveText('你开的');
    await expect(group.locator('.tk-sec-promise .tk-title')).toHaveText(['iso 会后把结论发给大家', 'iso 周五前交自评', 'iso 明早提醒你看压测结果']);

    // A session dispatched since lists before the one you opened; the
    // folded block still counts the lines of work, of which there is none.
    data.tasks.push({ id: TASK, kind: 'session', title: 'iso 写 hello', state: 'doing', by: 'health', health: 'active', at: iso(now), created: iso(now) });
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: TASK, state: 'running' });
    await expect(group.locator('.tk-sec > .tk-sec-h')).toHaveText(['会话 2', '你的待办与提醒 3']);
    await expect(group.locator('.tk-sec-sess .tk-title')).toHaveText(['iso 写 hello', 'iso 你开的一个会话']);
    await expect(group.locator('.tk-sec-sess .tk-card').nth(0).locator('.tk-yours')).toHaveCount(0);
    await expect(toggle).toHaveText('要你处理 0 · 事 0');

    // Nothing left to list: 其他 takes no room.
    data.tasks.length = 0;
    for (const c of mock.wsConnections) c.send({ type: 'session_state', key: TASK, state: 'ready' });
    await expect(page.locator('.pl-g-other')).toBeHidden();
  } finally {
    await ctx.close();
    mock.server.close();
  }
});

// A done dispatched session is put away only once it has been idle 2 hours
// (D105): while that alone holds it, its status line says about when
// (reap_at) next to who marked it done, and its card says nothing more;
// held by anything else it says what; once put away, that it was.
const SHOTS = process.env.NZ_SHOTS_DIR || '';
for (const [name, opts] of [['desktop', { viewport: { width: 1440, height: 900 } }], ['phone', { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true }]]) {
  test(`a done task says about when it is put away (${name})`, async ({ browser }) => {
    const ctx = await browser.newContext(opts);
    const page = await ctx.newPage();
    // The countdown rounds up to a minute: each reap_at sits 20s short of
    // a whole one, read from this test's own clock.
    const now = Date.now();
    const done = (id, title, extra) => ({ id, kind: 'session', title, state: 'done', by: 'planner', why: 'PR 已合并', at: iso(now - 30 * 60000), created: iso(now - 7200000), ...extra });
    const data = {
      tasks: [
        done('task:idle1', 'iso 修 reap', { reap_wait: '空闲不到 2 小时', reap_at: iso(now + 90 * 60000 - 20000) }),
        done('task:soon1', 'iso 补文档', { reap_wait: '空闲不到 2 小时', reap_at: iso(now + 12 * 60000 - 20000) }),
        done('task:ask1', 'iso 跑基准', { reap_wait: '有提问没回答' }),
        // Stopped by you: 你停的 in place of who judged it done.
        done('task:stop1', 'iso 停掉的', { by: 'user', why: '已停止', reap_wait: '空闲不到 2 小时', reap_at: iso(now + 45 * 60000 - 20000) }),
        // reap_at passed, the next look not run yet: never 0 or less.
        done('task:late1', 'iso 到点了', { reap_wait: '空闲不到 2 小时', reap_at: iso(now - 5 * 60000) }),
        done('task:gone1', 'iso 改配置', { reap: { at: iso(now - 60000), by: 'planner', session_id: 's1', worktrees: [] }, retired: iso(now - 60000) }),
      ],
    };
    const mock = await startMockServer({
      ws: true, tasks: data, plannerEvents: [], inbox: { open: [], closed: [], counts: { open: 0, badge: 0 } },
      planner: { enabled: true, stopped: false, key: PLANNER, alive: true },
    });
    try {
      await page.goto(mock.url + '/dashboard');
      await waitForWs(page, 'CONNECTED');
      await page.click('#abnav-planner');
      if (name === 'phone') await page.click('#pl-left-toggle');
      const group = page.locator('#pl-task');
      await openOther(page, 'done');
      const card = (id) => group.locator('.tk-card[data-id="' + id + '"]');
      await expect(card('task:idle1').locator('.tk-badge')).toHaveText('已完成');
      await expect(card('task:idle1').locator('.tk-now')).toHaveText('约 1 小时 30 分后收起 · Planner 判断：PR 已合并');
      await expect(card('task:soon1').locator('.tk-now')).toHaveText('约 12 分钟后收起 · Planner 判断：PR 已合并');
      await expect(card('task:stop1').locator('.tk-badge')).toHaveText('已停止');
      await expect(card('task:stop1').locator('.tk-now')).toHaveText('约 45 分钟后收起 · 你停的');
      await expect(card('task:late1').locator('.tk-now')).toHaveText('约 1 分钟后收起 · Planner 判断：PR 已合并');
      // Said once: not again as 等收起 under it.
      await expect(card('task:idle1')).not.toContainText('等收起');
      await expect(card('task:idle1').locator('.tk-meta')).toHaveCount(0);
      // Held by something more specific: what holds it, no time.
      await expect(card('task:ask1').locator('.tk-now')).toHaveText('Planner 判断：PR 已合并');
      await expect(card('task:ask1').locator('.tk-meta')).toHaveText('等收起：有提问没回答');
      await expect(card('task:gone1').locator('.tk-meta')).toHaveText('会话已收起');
      await expect(card('task:gone1')).not.toContainText('后收起');
      await card('task:idle1').scrollIntoViewIfNeeded();
      const shot = SHOTS ? `${SHOTS}/tasks_reap_eta_${name}.png` : test.info().outputPath(`tasks-reap-eta-${name}.png`);
      await page.screenshot({ path: shot });
    } finally {
      await ctx.close();
      mock.server.close();
    }
  });
}
