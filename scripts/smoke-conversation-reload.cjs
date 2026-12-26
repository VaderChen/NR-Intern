// Run 結束後只重建最後一段：結果必須與整份重建相同，前提不成立時必須退回整份重建。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const app = fs.readFileSync(path.join(__dirname, '../src/web/console/assets/app.js'), 'utf8');
const finish = app.slice(app.indexOf('async function finishActiveRun('), app.indexOf('function syncSessionUI('));
assert.match(finish, /async function reloadUnsettledMessages/);
const from = app.indexOf('// settledConversation 回傳畫面上可以沿用的部分');
const until = app.indexOf('// removeMessagesFrom 移除指定訊息與其後的所有節點', from);
assert.ok(from >= 0 && until > from);

let seed = 20261226;
const random = (limit) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % limit; };

// 後端紀錄只會往後增加；每個 Run 由多則訊息與一筆結束紀錄組成。
function makeTranscript() {
  const entries = [];
  let runs = 0;
  const add = (type, extra) => entries.push({ type, sequence: entries.length + 1, created_at: '2026-12-26T00:00:00Z', ...extra });
  return {
    entries,
    run({ retract = '' } = {}) {
      const id = `run-${++runs}`;
      if (retract) add('messages_retracted', { data: { from_message_id: retract } });
      add('message', { message: { id: `${id}-user`, role: 'user', content: '問題' } });
      add('operation_started', { data: { operation_id: id } });
      for (let step = random(4); step > 0; step -= 1) {
        add('message', { message: { id: `${id}-step${step}`, role: 'assistant', content: '步驟', tool_calls: [{}], usage: { input_tokens: random(1000) } } });
        if (random(2)) add('message', { message: { id: `${id}-tool${step}`, role: 'tool', metadata: { produced_paths: [`/out/${id}-${step}`] } } });
      }
      const status = ['completed', 'completed', 'failed', 'canceled'][random(4)];
      if (status === 'completed') add('message', { message: { id: `${id}-answer`, role: 'assistant', content: '回答', usage: { input_tokens: random(1000) } } });
      add('operation_finished', { data: { operation_id: id, status, duration_ms: 5 } });
      return id;
    },
  };
}

function makeConsole(transcript, { pageSize = 1000 } = {}) {
  const children = [];
  const node = (id) => ({ id, outputs: 0, remove() { const index = children.indexOf(this); if (index >= 0) children.splice(index, 1); } });
  const container = {
    children, classList: { toggle() {} },
    get lastElementChild() { return children.at(-1) || null; },
    get childElementCount() { return children.length; },
    replaceChildren() { children.length = 0; },
  };
  const log = { requests: [], built: 0, scrolls: [], duringRequest: null, running: null, waits: [], onWait: null };
  const context = vm.createContext({
    window: { NRInternI18n: { language: 'zh-TW' } },
    $: () => ({ messages: container }.messages),
    state: { session: { id: 'session-1' }, producedFiles: new Map(), fileRestores: new Map(), loadedConversation: null, contextUsage: null },
    request: async (url) => {
      const query = new URL(url, 'http://localhost').searchParams;
      const after = Number(query.get('after_sequence'));
      log.requests.push(after);
      const hook = log.duringRequest; log.duringRequest = null; hook?.();
      const rest = transcript.entries.filter((entry) => entry.sequence > after);
      const items = rest.slice(0, pageSize);
      return { items, has_more: rest.length > pageSize, next_after_sequence: items.at(-1)?.sequence || after };
    },
    appendMessage: (message) => { if (message.role === 'tool') return null; log.built += 1; const value = node(message.id); children.push(value); return value; },
    appendRunOutcome: (outcome) => { const value = node(`outcome-${outcome.id}`); children.push(value); return value; },
    producedPathsFrom: (metadata) => metadata?.produced_paths || [],
    rememberProducedFiles: (id, paths) => { if (!paths.length) return false; context.state.producedFiles.set(id, [...(context.state.producedFiles.get(id) || []), ...paths]); return true; },
    renderProducedFiles: (id) => { const host = children.findLast((value) => value.id.includes(`${id}-`) || value.id === `outcome-${id}`); if (host) host.outputs = context.state.producedFiles.get(id).length; },
    hasContextUsage: (usage) => Number.isFinite(usage?.input_tokens),
    recordContextUsage: (usage) => { context.state.contextUsage = usage.input_tokens; },
    activeContextIdentity: () => ({ providerID: 'p', model: 'm' }),
    removeMessagesFrom: (_, id) => { const index = children.findIndex((value) => value.id === id); return index < 0 ? 0 : children.splice(index).length; },
    finalizeReasoningGroup() {}, renderContextUsage() {}, syncReaskButton() {}, renderMessageMilestones() {},
    scrollMessages: (options) => log.scrolls.push(Boolean(options?.force)),
  });
  Object.assign(context, {
    activeRunFor: () => log.running, removeActiveRun: () => true, hasLaunchablePromptQueue: () => false,
    setContextCompactionState() {}, setAgentProcessing() {}, syncRunStateAliases() {}, syncSelectedRunUI() {}, renderNavigation() {}, loadSessions: async () => {},
    delay: async (wait) => { log.waits.push(wait); log.onWait?.(log.waits.length); },
  });
  Object.assign(context.state, { lastRunDuration: new Map([['session-1', 1]]), runStartedAt: new Map() });
  vm.runInContext(finish, context);
  vm.runInContext(app.slice(from, until), context);
  const view = () => JSON.stringify([children.map((value) => [value.id, value.outputs]), [...context.state.producedFiles], context.state.contextUsage]);
  return { context, log, children, view, load: (options) => context.loadMessages(options) };
}

async function expected(transcript) {
  const fresh = makeConsole(transcript);
  await fresh.load();
  return fresh.view();
}

(async () => {
  let partial = 0;
  for (let round = 0; round < 60; round += 1) {
    const transcript = makeTranscript();
    for (let count = 1 + random(5); count > 0; count -= 1) transcript.run();
    const page = makeConsole(transcript, { pageSize: 1 + random(6) });
    await page.load();
    for (let count = 0; count < 5; count += 1) {
      const settled = page.children.slice();
      const boundary = transcript.entries.length;
      const id = transcript.run();
      // 執行期間畫面上已有即時產生的節點與檔案。
      page.context.appendMessage({ id: `live-${id}`, role: 'assistant' });
      page.context.state.producedFiles.set(id, ['/live']);
      page.log.requests.length = 0;
      page.log.built = 0;
      await page.load({ continued: true });
      assert.equal(page.view(), await expected(transcript));
      assert.equal(page.log.requests[0], boundary);
      assert.ok(settled.every((value, index) => page.children[index] === value), '較早的節點必須保留');
      assert.equal(page.log.scrolls.at(-1), false, '不可把正在往上閱讀的使用者拉回底部');
      partial += 1;
    }
  }
  console.log(`PASS: ${partial} 次只重建最後一段，結果與整份重建相同`);

  const fallbacks = {
    撤回先前內容: (page, transcript) => { transcript.run({ retract: 'run-2-user' }); },
    切換語言: (page) => { page.context.window.NRInternI18n.language = 'en'; },
    還有可取消的檔案還原: (page) => { page.context.state.fileRestores.set('run-1', 'restore'); },
    畫面已被清空: (page) => { page.children.length = 0; },
    先前的節點已被移除: (page) => { page.children[0].remove(); },
    紀錄屬於另一個對話: (page) => { page.context.state.loadedConversation.sessionID = 'other'; },
    讀取期間畫面被重建: (page) => { page.log.duringRequest = () => { page.children.length = 0; page.context.state.loadedConversation = null; }; },
  };
  for (const [name, change] of Object.entries(fallbacks)) {
    const transcript = makeTranscript();
    for (let count = 0; count < 3; count += 1) transcript.run();
    const page = makeConsole(transcript);
    await page.load();
    change(page, transcript);
    transcript.run();
    await page.load({ continued: true });
    assert.equal(page.log.requests.at(-1), 0, `${name}：必須整份重建`);
    assert.equal(page.view(), await expected(transcript), name);
  }
  console.log(`PASS: ${Object.keys(fallbacks).length} 種前提不成立的情況都退回整份重建`);

  // 尚未結束的 Run 不能當成已定稿；下一次必須從它開始重讀。
  const transcript = makeTranscript();
  transcript.run();
  const boundary = transcript.entries.length;
  transcript.entries.push({ type: 'operation_started', sequence: boundary + 1, data: { operation_id: 'run-x' } });
  transcript.entries.push({ type: 'message', sequence: boundary + 2, message: { id: 'run-x-step', role: 'assistant', content: '處理中' } });
  const page = makeConsole(transcript);
  await page.load();
  transcript.entries.push({ type: 'message', sequence: boundary + 3, message: { id: 'run-x-answer', role: 'assistant', content: '回答' } });
  transcript.entries.push({ type: 'operation_finished', sequence: boundary + 4, data: { operation_id: 'run-x', status: 'completed' } });
  await page.load({ continued: true });
  assert.equal(page.log.requests.at(-1), boundary);
  assert.equal(page.view(), await expected(transcript));

  // 前一個 Run 的結束紀錄可能重複寫入，而且落在下一個 Run 開始之後；不可據此把執行中的 Run 當成已定稿。
  const late = makeTranscript();
  late.run();
  const start = late.entries.length;
  const add = (type, extra) => late.entries.push({ type, sequence: late.entries.length + 1, ...extra });
  add('operation_started', { data: { operation_id: 'run-z' } });
  add('message', { message: { id: 'run-z-step', role: 'assistant', content: '處理中' } });
  add('operation_finished', { data: { operation_id: 'run-1', status: 'completed' } });
  const lateView = makeConsole(late);
  await lateView.load();
  add('message', { message: { id: 'run-z-tool', role: 'tool', metadata: { produced_paths: ['/out/z'] } } });
  add('operation_finished', { data: { operation_id: 'run-z', status: 'completed' } });
  await lateView.load({ continued: true });
  assert.equal(lateView.log.requests.at(-1), start);
  assert.equal(lateView.view(), await expected(late));
  console.log('PASS: 未結束的 Run 會重新讀取');

  // 取消事件先於結束紀錄送達：稍後補讀，直到出現「已取消」。
  const settle = () => new Promise((resolve) => setImmediate(resolve));
  const cancel = async ({ writtenAfter, startNext = false }) => {
    const records = makeTranscript();
    records.run();
    const view = makeConsole(records);
    await view.load();
    const last = records.entries.length;
    records.entries.push({ type: 'message', sequence: last + 1, message: { id: 'run-y-user', role: 'user', content: '問題' } });
    records.entries.push({ type: 'operation_started', sequence: last + 2, data: { operation_id: 'run-y' } });
    view.log.onWait = (count) => {
      if (startNext) { view.log.running = {}; view.context.appendMessage({ id: 'live-next', role: 'assistant' }); }
      if (count === writtenAfter) records.entries.push({ type: 'operation_finished', sequence: last + 3, data: { operation_id: 'run-y', status: 'canceled' } });
    };
    await view.context.finishActiveRun({ sessionId: 'session-1', runId: 'run-y', terminal: true });
    for (let count = 0; count < 40; count += 1) await settle();
    return { view, records };
  };
  let { view, records } = await cancel({ writtenAfter: 2 });
  assert.equal(view.children.at(-1).id, 'outcome-run-y');
  assert.equal(view.view(), await expected(records));
  assert.equal(view.log.waits.length, 2, '讀到結束紀錄後必須停止');
  ({ view, records } = await cancel({ writtenAfter: 0 }));
  assert.equal(view.log.waits.length, 4, '補讀次數必須有上限');
  ({ view, records } = await cancel({ writtenAfter: 1, startNext: true }));
  assert.equal(view.children.at(-1).id, 'live-next', '不可清掉下一個 Run 的即時內容');
  assert.equal(view.log.waits.length, 1);

  // 讀取期間才開始的 Run 也一樣。
  const busy = makeTranscript();
  busy.run();
  const live = makeConsole(busy);
  await live.load();
  busy.run();
  live.log.duringRequest = () => { live.log.running = {}; live.context.appendMessage({ id: 'live-next', role: 'assistant' }); };
  await live.load({ continued: true });
  assert.equal(live.children.at(-1).id, 'live-next');
  live.log.running = null;
  await live.load({ continued: true });
  assert.equal(live.view(), await expected(busy));
  console.log('PASS: 結束紀錄較晚寫入時會補讀，且不影響下一個 Run');
})().catch((error) => { console.error(error); process.exit(1); });
