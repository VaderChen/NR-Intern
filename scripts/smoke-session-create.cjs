// 合成原生下拉選單遺失 pointerup，以及建立中的非同步狀態。
const fs = require('node:fs');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const path = require('node:path');
const source = fs.readFileSync(path.join(__dirname, '../src/web/console/assets/app.js'), 'utf8');
const listeners = new Map();
const dialog = { addEventListener() {} };
let controlTarget = false;
const target = { closest: selector => selector === 'dialog[open]' ? dialog : controlTarget ? target : null };
const gesture = {};
const ctx = vm.createContext({
  dialogPointerGesture: gesture, state: {},
  document: {
    addEventListener(type, fn) { listeners.set(type, fn); },
    querySelectorAll() { return [dialog]; },
  },
  window: { addEventListener() {}, setTimeout() {} },
});
vm.runInContext(source.slice(source.indexOf('function installDialogDragGuards()'), source.indexOf('function hasSystemShortcutModifier(')), ctx);
ctx.installDialogDragGuards();
function event(type, x, y) {
  const e = { target, button: 0, pointerId: 1, clientX: x, clientY: y,
    prevented: false, preventDefault() { this.prevented = true; }, stopImmediatePropagation() {},
  };
  listeners.get(type)(e);
  return e;
}
// 選單沒有傳回 pointerup，下一次點擊仍須正常生效。
event('pointerdown', 10, 10);
event('pointermove', 200, 200);
event('pointerdown', 100, 100);
event('mousedown', 100, 100);
event('pointerup', 100, 100);
event('mouseup', 100, 100);
assert.equal(event('click', 100, 100).prevented, false);
// 真正的拖曳仍攔截尾端 click，相容 mousedown 不得重設手勢。
event('pointerdown', 10, 10);
event('mousedown', 10, 10);
event('pointermove', 40, 40);
event('pointerup', 40, 40);
assert.equal(event('click', 40, 40).prevented, true);
event('pointerdown', 50, 50);
event('pointerup', 50, 50);
assert.equal(event('click', 50, 50).prevented, false);
// 在按鈕內移動數個像素仍是有效 click，不能被文字拖曳門檻吞掉。
controlTarget = true;
event('pointerdown', 10, 10);
event('pointermove', 16, 10);
event('pointerup', 16, 10);
assert.equal(event('click', 16, 10).prevented, false);
controlTarget = false;
// 純滑鼠事件環境也能恢復遺失 mouseup 的狀態。
event('mousedown', 10, 10);
event('mousemove', 40, 40);
event('mousedown', 50, 50);
event('mouseup', 50, 50);
assert.equal(event('click', 50, 50).prevented, false);

(async () => {
  const elements = new Map();
  const $ = id => {
    if (!elements.has(id)) elements.set(id, { value: '', checked: false, disabled: false, close() {}, reset() {} });
    return elements.get(id);
  };
  let requests = 0, release;
  const selected = [], errors = [];
  const state = { agent: { id: 'a' }, workspace: { id: 'w' } };
  const context = vm.createContext({ $, state, defaultSessionTitle: () => '測試',
    request: async () => { requests++; await new Promise(resolve => { release = resolve; }); return { id: 'created' }; },
    selectSession: async session => { selected.push(session.id); },
    loadSessions: async () => { throw new Error('側欄重新整理失敗'); },
    toast: text => errors.push(text),
  });
  vm.runInContext(source.slice(source.indexOf('async function createSession(event)'), source.indexOf('async function createDefaultProjectSession(')), context);
  const first = context.createSession({ preventDefault() {} });
  await context.createSession({ preventDefault() {} });
  assert.equal(requests, 1);
  assert.equal($('createSession').disabled, true);
  release(); await first;
  assert.deepEqual(selected, ['created'], '即使側欄刷新失敗仍先開啟對話');
  assert.equal(state.creatingSession, false);
  assert.equal($('createSession').disabled, false);
  assert.deepEqual(errors, ['側欄重新整理失敗']);
  // 建立 API 失敗後，按鈕可重新操作。
  context.request = async () => { throw new Error('建立失敗'); };
  await context.createSession({ preventDefault() {} });
  assert.equal(state.creatingSession, false);
  assert.equal($('createSession').disabled, false);
  assert.equal(selected.length, 1);
  console.log('PASS: 單次建立點擊、原生選單手勢殘留、拖曳保護、防重複送出與失敗復原');
})().catch(error => { console.error(error); process.exitCode = 1; });
