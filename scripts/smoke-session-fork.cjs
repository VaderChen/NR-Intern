// 以合成回應驗證對話分支的操作流程，不啟動 APP、不連線到使用者後端。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const assets = path.join(__dirname, '../src/web/console/assets');
const source = fs.readFileSync(path.join(assets, 'app.js'), 'utf8');
const calls = [], toasts = [];
let running = false, answer = async () => ({ id: 'forked' });
const context = vm.createContext({
  state: { session: { id: 'session 1' }, forkingSession: false },
  translate: (text) => text,
  toast: (text) => toasts.push(text),
  selectedSessionIsRunning: () => running,
  selectSession: async (session) => { calls.push(['select', session.id]); },
  loadSessions: async () => { calls.push(['list']); },
  request: async (url, options) => { calls.push([options.method, url, options.body]); return answer(); },
});
const begin = source.indexOf('async function forkSession('), end = source.indexOf('function splitTaggedThinkingContent(', begin);
assert.ok(begin >= 0 && end > begin);
vm.runInContext(source.slice(begin, end), context);
const post = ['POST', '/api/v1/sessions/session%201/fork', '{"message_id":"msg_1"}'];
(async () => {
  await context.forkSession('msg_1');
  assert.deepEqual(calls, [post, ['select', 'forked'], ['list']]);
  assert.ok(toasts.at(-1).includes('原本的對話不受影響'));

  calls.length = 0;
  await context.forkSession('');
  running = true;
  await context.forkSession('msg_1');
  assert.deepEqual(calls, [], '沒有訊息 ID 或工作進行中時不可送出');
  assert.ok(toasts.at(-1).includes('結束後才能'));
  running = false;

  // 連按兩次只建立一個；等待期間切換到其他對話時，不把畫面拉走。
  let finish; answer = () => new Promise((resolve) => { finish = resolve; });
  const first = context.forkSession('msg_1');
  await context.forkSession('msg_1');
  context.state.session = { id: 'session 2' };
  finish({ id: 'forked' });
  await first;
  assert.deepEqual(calls, [post, ['list']]);

  // 失敗後可以再試一次。
  context.state.session = { id: 'session 1' }; calls.length = 0;
  answer = async () => { throw new Error('衝突'); };
  await context.forkSession('msg_1');
  assert.equal(toasts.at(-1), '衝突');
  answer = async () => ({ id: 'forked' });
  await context.forkSession('msg_1');
  assert.equal(calls.filter(([method]) => method === 'select').length, 1);

  const catalogs = ['en', 'ja', 'ko'].map((language) => JSON.parse(fs.readFileSync(path.join(assets, 'i18n', `${language}.json`), 'utf8')));
  for (const [, text] of source.slice(begin, end).matchAll(/translate\("([^"]+)"\)/g)) assert.ok(catalogs.every((catalog) => catalog[text]), `缺少翻譯：${text}`);
  console.log('PASS: 對話分支建立後切換、連按與執行中不重複建立、切換對話時不拉走畫面、失敗可重試');
})().catch(error => { console.error(error); process.exitCode = 1; });
