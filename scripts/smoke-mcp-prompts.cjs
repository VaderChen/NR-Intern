// 以合成回應驗證輸入框的 MCP 提示範本選單，不啟動 APP、不連線到使用者後端。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '../src/web/console/assets/app.js'), 'utf8');
const begin = source.indexOf('// MCP 提示範本：'), end = source.indexOf('async function sendPrompt(', begin);
assert.ok(begin >= 0 && end > begin);

class Element {
  constructor(tag) { Object.assign(this, { tag, children: [], dataset: {}, attributes: {}, value: '', textContent: '', open: false }); this.names = new Set(); }
  get classList() {
    const names = this.names;
    return { add: (name) => names.add(name), remove: (name) => names.delete(name), contains: (name) => names.has(name), toggle: (name, on) => (on ? names.add(name) : names.delete(name)) };
  }
  setAttribute(name, value) { this.attributes[name] = value; }
  removeAttribute(name) { delete this.attributes[name]; }
  append(...values) { this.children.push(...values); }
  replaceChildren(...values) { this.children = values; }
  querySelectorAll(tag) { return this.children.flatMap((child) => [...(child.tag === tag ? [child] : []), ...child.querySelectorAll(tag)]); }
  scrollIntoView() {} setSelectionRange(start) { this.caret = start; }
  focus() { page.document.activeElement = this; }
  showModal() { this.open = true; } close() { this.open = false; }
}
let page, prompts, calls, toasts, reply;
function open() {
  const elements = new Map();
  const $ = (id) => { if (!elements.has(id)) elements.set(id, new Element('div')); return elements.get(id); };
  calls = []; toasts = [];
  reply = async ({ name, arguments: values }) => ({ text: `${name}:${JSON.stringify(values)}` });
  prompts = [
    { server_id: 'line 1', server_name: '生產系統', name: 'daily', title: '每日檢查', description: '整理異常', arguments: [{ name: 'line', required: true }, { name: 'date', title: '日期', description: '預設今天' }] },
    { server_id: 'docs', server_name: 'Docs', name: 'summary' },
  ];
  page = vm.createContext({
    $, document: { createElement: (tag) => new Element(tag), activeElement: null }, state: { session: { id: 'session 1' } }, clock: 100_000,
    translate: (text) => text, toast: (text) => toasts.push(text),
    request: async (url, options = {}) => {
      calls.push([options.method || 'GET', url, options.body]);
      return options.method === 'POST' ? reply(JSON.parse(options.body)) : prompts;
    },
  });
  vm.runInContext('globalThis.Date = { now: () => clock }', page);
  vm.runInContext(source.slice(begin, end), page);
  $('promptMenu').classList.add('hidden');
  $('prompt').focus();
}
const $ = (id) => page.$(id);
const settle = () => new Promise((resolve) => setImmediate(resolve));
const type = async (value) => { $('prompt').value = value; await page.updatePromptMenu(); };
const names = () => ($('promptMenu').classList.contains('hidden') ? null : $('promptMenu').children.map((option) => option.children[0].textContent));
const press = async (key, extra = {}) => {
  let prevented = false;
  const handled = page.handlePromptMenuKey({ key, preventDefault: () => { prevented = true; }, ...extra });
  assert.equal(handled, prevented, '選單處理過的按鍵不可再觸發送出');
  await settle(); await settle();
  return handled;
};

(async () => {
  open();
  assert.equal(await press('Enter'), false, '選單關閉時按鍵照常處理');
  await type('先看 /'); await type('/ 說明'); await type('一般訊息');
  assert.equal(calls.length, 0, '不是範本指令時不可查詢');
  await type('/');
  assert.deepEqual(names(), ['每日檢查', 'summary']);
  assert.equal($('prompt').attributes['aria-activedescendant'], $('promptMenu').children[0].id);
  await type('／DOC'); assert.deepEqual(names(), ['summary'], '全形斜線與 Server 名稱都要能篩選');
  await type('/每日'); assert.deepEqual(names(), ['每日檢查']);
  await type('/Users/a.txt'); assert.equal(names(), null, '輸入路徑時不可擋住送出');
  assert.equal(calls.length, 1, '短時間內不重複查詢');
  page.clock += 31_000; await type('/'); assert.equal(calls.length, 2);

  await press('ArrowUp'); assert.equal($('promptMenu').children[1].attributes['aria-selected'], 'true');
  await press('ArrowDown'); assert.equal($('promptMenu').children[0].attributes['aria-selected'], 'true');
  assert.equal(await press('Enter', { shiftKey: true }), false);
  await press('Escape'); assert.equal(names(), null);
  await type('/'); assert.equal(names(), null, 'Escape 之後同樣的內容不可再跳出');
  await type('/s'); assert.deepEqual(names(), ['summary']);
  await press('Enter');
  assert.deepEqual(calls.at(-1), ['POST', '/api/v1/mcp/docs/prompts/get', '{"name":"summary","arguments":{}}']);
  assert.equal($('prompt').value, 'summary:{}'); assert.equal($('prompt').caret, $('prompt').value.length);
  console.log('PASS: 篩選、鍵盤操作與插入');

  open(); await type('/每日'); await press('Tab');
  const fields = $('mcpPromptFields').querySelectorAll('textarea');
  assert.ok($('mcpPromptDialog').open && calls.length === 1, '需要參數時先詢問，不可直接取得內容');
  assert.deepEqual(fields.map((field) => [field.name, field.required, field.placeholder || '', field.attributes['aria-describedby'] || '']), [['line', true, '', ''], ['date', false, '選填', 'mcpPromptArgument1']]);
  const submit = () => page.submitMCPPrompt({ preventDefault() {} });
  fields[0].value = 'bad'; reply = async () => { throw new Error('沒有這條產線'); };
  await submit();
  assert.ok($('mcpPromptDialog').open && $('mcpPromptError').textContent === '沒有這條產線' && $('prompt').value === '/每日', '失敗時保留對話框與已填的內容');
  fields[0].value = 'A 線'; reply = async ({ arguments: values }) => ({ text: JSON.stringify(values) });
  await submit();
  assert.equal($('prompt').value, '{"line":"A 線"}', '未填的選填參數不可送出空字串');
  assert.ok(!$('mcpPromptDialog').open && !$('insertMCPPrompt').disabled && $('mcpPromptError').textContent === '');
  assert.equal(calls.at(-1)[1], '/api/v1/mcp/line%201/prompts/get');
  console.log('PASS: 參數對話框');

  // 等待期間取消、切換對話或繼續輸入，都不可覆蓋使用者的內容。
  for (const [name, change, want] of [
    ['取消', () => $('mcpPromptDialog').close(), '/每日'],
    ['切換對話', () => { page.state.session = { id: 'session 2' }; }, '/每日'],
    ['已改寫', () => { $('prompt').value = '另一段 '; }, '另一段\n\n內容'],
  ]) {
    open(); await type('/每日'); await press('Enter');
    reply = async () => { change(); return { text: '內容' }; };
    await submit();
    assert.equal($('prompt').value, want, name);
  }
  open(); await type('/s'); reply = async () => { throw new Error('無法連線'); };
  await press('Enter');
  assert.deepEqual([toasts.at(-1), $('prompt').value], ['無法連線', '/s']);
  // 查詢期間離開輸入框：選單不可再打開。
  open(); $('prompt').value = '/'; const pending = page.updatePromptMenu(); page.document.activeElement = null; await pending;
  assert.equal(names(), null);
  open(); prompts = []; await type('/'); assert.equal(names(), null, '沒有範本時不顯示空的選單');
  assert.match(source, /if \(!composing && !\(enterKey && promptComposition\.suppressNextEnter\) && handlePromptMenuKey\(event\)\) return;/);
  console.log('PASS: 等待期間的變更與失敗');
})().catch((error) => { console.error(error); process.exit(1); });
