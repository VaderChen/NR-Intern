// 以合成回應驗證還原檔案的確認流程，不啟動 APP、不連線到使用者後端。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const source = fs.readFileSync(path.join(__dirname, '../src/web/console/assets/app.js'), 'utf8');
const calls = [], messages = [], toasts = [];
let answer = 'confirm', force = '', files = [], result = [];
const context = vm.createContext({
  state: { session: { id: 'session 1' }, fileRestores: new Map() },
  translate: (text) => text,
  toast: (text) => toasts.push(text),
  confirmChoice: async (message, { forceLabel }) => { messages.push(message); force = forceLabel; return typeof answer === 'function' ? answer() : answer; },
  request: async (url, options = {}) => {
    calls.push([options.method || 'GET', url, options.body]);
    return options.method === 'POST' ? { restore_id: 'restore_1', files: result } : { files };
  },
});
const begin = source.indexOf('async function restoreRunFiles('), end = source.indexOf('function outputIcon(', begin);
assert.ok(begin >= 0 && end > begin);
vm.runInContext(source.slice(begin, end), context);
const file = (name, action, state) => ({ path: `/work/${name}`, action, state });
(async () => {
  const url = '/api/v1/sessions/session%201/runs/run_1/file-restore';
  files = [file('a', 'restore', 'ready'), file('b', 'delete', 'ready'), file('c', 'restore', 'changed'), file('d', 'restore', 'unavailable'), file('e', 'restore', 'unchanged')];
  answer = 'cancel';
  await context.restoreRunFiles('run_1');
  assert.deepEqual(calls, [['GET', url, undefined]], '取消時不可還原');
  for (const text of ['寫回先前的內容：\n• /work/a', '移除當時新建的檔案：\n• /work/b', '預設不還原：\n• /work/c', '無法還原：\n• /work/d']) assert.ok(messages[0].includes(text), text);
  assert.ok(!messages[0].includes('/work/e'), '沒有改變的檔案不必列出');
  assert.equal(force, '連同改過的檔案一起還原');

  answer = 'confirm'; result = [file('a', 'restore', 'done'), file('b', 'delete', 'failed'), file('c', 'restore', 'changed')];
  await context.restoreRunFiles('run_1');
  assert.deepEqual(calls.at(-1), ['POST', url, '{"include_changed":false}']);
  assert.equal(context.state.fileRestores.get('run_1'), 'restore_1');
  assert.ok(toasts.at(-1).includes('已還原的檔案：1') && toasts.at(-1).includes('還原失敗：1'));

  // 再按一次是取消還原；沒有改過的檔案時不提供強制還原。
  files = [file('a', 'restore', 'ready')]; result = [file('a', 'restore', 'done')];
  await context.restoreRunFiles('run_1');
  assert.deepEqual(calls.at(-1).slice(0, 2), ['POST', url.replace('run_1', 'restore_1')]);
  assert.equal(force, '');
  assert.equal(context.state.fileRestores.size, 0);

  files = [file('c', 'restore', 'changed')]; answer = 'force'; result = [file('c', 'restore', 'changed')];
  await context.restoreRunFiles('run_1');
  assert.equal(calls.at(-1)[2], '{"include_changed":true}');
  assert.equal(context.state.fileRestores.size, 0, '沒有還原任何檔案時不可顯示為已還原');

  for (const [state, text] of [['unavailable', '無法還原'], ['unchanged', '已經是還原後的內容']]) {
    const asked = messages.length; files = [file('a', 'restore', state)];
    await context.restoreRunFiles('run_1');
    assert.equal(messages.length, asked, '沒有可還原的檔案時不必詢問');
    assert.ok(toasts.at(-1).includes(text));
  }

  // 確認期間切換到其他對話時不可還原。
  files = [file('a', 'restore', 'ready')]; const before = calls.length;
  answer = () => { context.state.session = { id: 'session 2' }; return 'confirm'; };
  await context.restoreRunFiles('run_1');
  assert.equal(calls.length, before + 1);
  console.log('PASS: 還原前列出檔案、取消與切換對話不還原、改過的檔案需另外同意、可取消還原');
})().catch(error => { console.error(error); process.exitCode = 1; });
