// 合成文字／DOM 替身；不啟動 APP，也不載入使用者對話。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { performance } = require('node:perf_hooks');

const app = fs.readFileSync(path.join(__dirname, '../src/web/console/assets/app.js'), 'utf8');
const context = vm.createContext({});
const start = app.indexOf('function reasoningSegmentKey(');
const end = app.indexOf('function appendMessage(', start);
assert.ok(start >= 0 && end > start);
vm.runInContext(app.slice(start, end), context);
const blocks = Array.from({ length: 1200 }, (_, index) => `第 ${index} 段：合成的執行過程與狀態說明。`);
const input = blocks.join('\n\n');
const samples = [];
for (let run = 0; run < 3; run += 1) {
  const started = performance.now();
  assert.equal(context.dedupeRepeatedReasoningBlocks(input), input);
  samples.push(Number((performance.now() - started).toFixed(2)));
}
assert.equal(context.dedupeRepeatedReasoningBlocks('標題\n\n說明\n\n標題\n\n說明'), '標題\n\n說明');
assert.equal(context.dedupeRepeatedReasoningBlocks('A\n\nB\n\nA\n\nC'), 'A\n\nB\n\nA\n\nC');
assert.equal(context.dedupeRepeatedReasoningBlocks('相同  空白\n\n相同\t空白'), '相同  空白');
assert.equal(context.appendReasoningDelta('我', '我'), '我');
assert.equal(context.appendReasoningDelta('這是正常文字', '字'), '這是正常文字字');
console.log(`PASS: 思考內容去重相容性；1200 段合成資料耗時（ms）=${samples.join(', ')}`);

// 與原本的最長後綴比對逐項比較，包含不同長度的週期與相同空白正規化。
function referenceDedupe(value) {
  const blocks = String(value || '').trim().split(/\n{2,}/u).map(block => block.trim()).filter(Boolean);
  const result = [];
  for (let index = 0; index < blocks.length;) {
    let repeated = 0;
    for (let length = Math.min(result.length, blocks.length - index); length > 0; length -= 1) {
      if (Array.from({ length }, (_, offset) => offset).every(offset =>
        context.reasoningSegmentKey(result[result.length - length + offset]) === context.reasoningSegmentKey(blocks[index + offset]))) {
        repeated = length;
        break;
      }
    }
    if (repeated) index += repeated;
    else result.push(blocks[index++]);
  }
  return result.join('\n\n');
}
let seed = 123456;
const next = () => (seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0);
const words = ['A', 'B', 'C', '重複  空白', '重複\t空白', '不同段落', ''];
for (let sample = 0; sample < 400; sample += 1) {
  const text = Array.from({ length: next() % 100 }, () => words[next() % words.length]).join('\n\n');
  assert.equal(context.dedupeRepeatedReasoningBlocks(text), referenceDedupe(text));
}

const pending = new Map();
let frameID = 0, parseCalls = 0, sanitizeCalls = 0, mathCalls = 0;
const parser = text => { parseCalls += 1; return `<p>${text}</p>`; };
const rendererContext = vm.createContext({
  window: {
    marked: { parse: parser },
    DOMPurify: { sanitize: (html, options) => {
      sanitizeCalls += 1;
      assert.equal(options.ALLOW_DATA_ATTR, false);
      assert.ok(options.FORBID_TAGS.includes('script'));
      return html;
    } },
    renderMathInElement: () => { mathCalls += 1; },
  },
  document: { createTreeWalker: () => ({ nextNode: () => null }) },
  NodeFilter: { SHOW_TEXT: 4 },
  requestAnimationFrame: callback => { const id = ++frameID; pending.set(id, callback); return id; },
  cancelAnimationFrame: id => pending.delete(id),
});
vm.runInContext(fs.readFileSync(path.join(__dirname, '../src/web/console/assets/rich-text.js'), 'utf8'), rendererContext);
const renderer = rendererContext.window.RichTextRenderer;
const makeElement = () => ({ innerHTML: '', textContent: '', querySelectorAll: () => [] });
const flush = () => {
  const callbacks = [...pending.values()];
  pending.clear();
  callbacks.forEach(callback => callback());
};
const element = makeElement();
renderer.render(element, 'first');
assert.equal(parseCalls, 1);
renderer.render(element, 'first');
renderer.schedule(element, 'first');
assert.equal(parseCalls, 1);
assert.equal(pending.size, 0);
renderer.schedule(element, 'second');
renderer.schedule(element, 'third');
assert.equal(pending.size, 1);
assert.equal(renderer.source(element), 'third');
assert.equal(element.innerHTML, '<p>first</p>');
flush();
assert.equal(element.innerHTML, '<p>third</p>');
assert.equal(parseCalls, 2);
renderer.schedule(element, 'pending');
renderer.schedule(element, 'third');
assert.equal(pending.size, 0);
renderer.schedule(element, 'final');
renderer.render(element, 'final');
assert.equal(pending.size, 0);
assert.equal(element.innerHTML, '<p>final</p>');
assert.equal(parseCalls, sanitizeCalls);
assert.equal(parseCalls, mathCalls);
renderer.render(makeElement(), 'final');
assert.equal(parseCalls, 4, '不同節點不得共用已渲染標記');

// Markdown 暫時不可用時回退純文字，但後續仍能以相同來源重試。
rendererContext.window.marked.parse = () => { throw new Error('synthetic parser unavailable'); };
const fallback = makeElement();
renderer.render(fallback, 'fallback');
assert.equal(fallback.textContent, 'fallback');
rendererContext.window.marked.parse = parser;
renderer.render(fallback, 'fallback');
assert.equal(fallback.innerHTML, '<p>fallback</p>');

const reasoningElement = makeElement();
const block = { querySelector: () => reasoningElement, dataset: {}, classList: { remove() {} } };
const message = { querySelector: () => block, dataset: { operationId: 'synthetic' } };
Object.assign(context, {
  richContentSource: renderer.source,
  renderRichContent: renderer.render,
  scheduleRichContent: renderer.schedule,
  updateReasoningSummary() {}, updateLiveReasoningDuration() {},
});
const reasonStart = app.indexOf('const reasoningRenderInputs =');
const reasonEnd = app.indexOf('function mergeReasoningIntoPrevious(', reasonStart);
assert.ok(reasonStart >= 0 && reasonEnd > reasonStart);
vm.runInContext(app.slice(reasonStart, reasonEnd), context);
const beforeReasoning = parseCalls;
context.setMessageReasoning(message, '思考內容', false, true);
context.setMessageReasoning(message, '思考內容', false, true);
assert.equal(parseCalls, beforeReasoning);
assert.equal(pending.size, 1);
context.setMessageReasoning(message, '思考內容');
assert.equal(pending.size, 0, '收尾必須沖出尚未渲染的最後一幀');
assert.equal(reasoningElement.innerHTML, '<p>思考內容</p>');
assert.equal(parseCalls, beforeReasoning + 1);
context.setMessageReasoning(message, '另一階段', true);
flush();
assert.ok(reasoningElement.innerHTML.includes('另一階段'));
context.setMessageReasoning(message, '思考內容');
assert.equal(reasoningElement.innerHTML, '<p>思考內容</p>', '追加後必須使原始輸入快取失效');
context.reasoningElement = reasoningElement;
assert.equal(vm.runInContext('reasoningRenderInputs.has(reasoningElement)', context), false, '收尾後不得保留去重前的原始文字');
console.log('PASS: 400 組去重比對、重複內容略過渲染、同幀合併、收尾沖出、回退重試與追加快取失效');

// 串流分段繪製：使用專案內的 Markdown 解析器與最小 DOM，每一步都必須與整份解析相同。
const marked = require('../src/web/console/assets/vendor/marked/marked.umd.js');
let sanitizedChars = 0;
class FakeNode {
  constructor(html = '') { this.parentNode = null; this.childNodes = []; this.nodeHTML = html; }
  set innerHTML(html) { this.replaceChildren(...(html ? [new FakeNode(html)] : [])); }
  get innerHTML() { return this.childNodes.map(node => node.nodeHTML).join(''); }
  get textContent() { return this.innerHTML; }
  set textContent(text) { this.innerHTML = text; }
  querySelectorAll() { return []; }
  remove() { this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1); this.parentNode = null; }
  append(...nodes) { for (const node of nodes) { if (node.parentNode) node.remove(); node.parentNode = this; this.childNodes.push(node); } }
  replaceChildren(...nodes) { for (const node of [...this.childNodes]) node.remove(); this.append(...nodes); }
}
const streamFrames = [];
const streamContext = vm.createContext({
  window: { marked, DOMPurify: { sanitize: html => { sanitizedChars += html.length; return html; } } },
  document: { createTreeWalker: () => ({ nextNode: () => null }), createElement: () => new FakeNode() },
  NodeFilter: { SHOW_TEXT: 4 },
  requestAnimationFrame: callback => streamFrames.push(callback),
  cancelAnimationFrame: () => { streamFrames.length = 0; },
});
vm.runInContext(fs.readFileSync(path.join(__dirname, '../src/web/console/assets/rich-text.js'), 'utf8'), streamContext);
const stream = streamContext.window.RichTextRenderer;
const wholeHTML = value => marked.parse(value, { async: false, breaks: true, gfm: true });
const structure = html => html.replace(/\s+/gu, '');
function streamText(text, step) {
  const target = new FakeNode();
  for (let at = step; at < text.length + step; at += step) {
    stream.schedule(target, text.slice(0, at));
    streamFrames.splice(0).forEach(callback => callback());
    assert.equal(structure(target.innerHTML), structure(wholeHTML(text.slice(0, at))), `分段結果不同：${JSON.stringify(text.slice(0, at))}`);
    // 替身 DOM 不會自動補上結尾標籤，因此另外確認未關閉的標籤留在尾端一起重畫。
    assert.ok(target.childNodes.slice(0, -1).every(node => !node.nodeHTML.includes('<details>')), '跨區塊標籤不得單獨定稿');
  }
  const first = target.childNodes[0];
  stream.render(target, text);
  assert.equal(target.innerHTML, wholeHTML(text), '收尾必須與整份解析逐字相同');
  return target.childNodes[0] === first;
}
const section = index => `## 第 ${index} 節\n\n數量為 **${index}**，參考 [說明](https://example.com/${index})。\n\n- 甲\n- 乙\n\n  續段\n\n| a | b |\n|---|---|\n| 1<br>2 | 3 |\n\n\`\`\`go\nfunc a() {}\n\n// 結尾\n\`\`\`\n\n`;
const longAnswer = Array.from({ length: 40 }, (_, index) => section(index)).join('');
assert.ok(streamText(longAnswer, 40), '收尾結果相同時必須保留既有節點');
const wholeChars = Array.from({ length: Math.ceil(longAnswer.length / 40) }, (_, index) => wholeHTML(longAnswer.slice(0, (index + 1) * 40)).length).reduce((sum, value) => sum + value, 0);
assert.ok(sanitizedChars < wholeChars / 8, `已定稿內容不得重複清理：${sanitizedChars} / ${wholeChars}`);
// 稍後才出現、會改變前文的語法：底線式標題、連結定義、跨區塊標籤與 CRLF。
for (const text of [
  '說明\n\n[檔案](https://example.com)\n***\n標題\n---\n\n後文\n\n結尾',
  '看 [甲][ref]\n\n第二段\n\n第三段\n\n[ref]: https://example.com/x\n\n結尾',
  '前文\n\n<details>\n<summary>細節</summary>\n\n內容\n\n更多\n\n</details>\n\n後文\n\n結尾',
  '第一段\r\n第二行\r\n\r\n- 甲\r\n- 乙\r\n\r\n第三段\r\n\r\n結尾',
]) for (const step of [1, 7, 23]) streamText(text, step);
console.log(`PASS: 串流分段繪製與整份解析一致；清理字元數 ${wholeChars} → ${sanitizedChars}`);

// 段落刻度：一批提問只重建一次，目前段落與逐一量測的結果相同，且只讀取少數位置。
{
  const from = app.indexOf('let milestonesQueued = false;');
  const until = app.indexOf('function showMilestoneCard(', from);
  const activeFrom = app.indexOf('function syncMilestoneActive() {');
  const activeUntil = app.indexOf('// scrollMessageIntoView 把指定訊息捲到對話區頂端。', activeFrom);
  assert.ok(from >= 0 && until > from && activeFrom > until && activeUntil > activeFrom);
  let rectReads = 0, rebuilds = 0;
  const classes = () => { const set = new Set(); return { toggle: (name, on) => { if (on) set.add(name); else set.delete(name); }, contains: name => set.has(name) }; };
  const container = { scrollTop: 0, scrollHeight: 0, clientHeight: 600, getBoundingClientRect: () => ({ top: 80, height: 600 }) };
  const rail = { children: [], classList: classes(), replaceChildren() { this.children = []; rebuilds += 1; }, append(node) { this.children.push(node); } };
  let questions = [];
  const microtasks = [];
  const railContext = vm.createContext({
    $: id => (id === 'messages' ? container : rail), translate: value => value, hideMilestoneCard: () => {}, showMilestoneCard: () => {},
    queueMicrotask: callback => microtasks.push(callback), state: {}, scrollMessageIntoView: () => {},
    messageDistanceFromBottom: () => container.scrollHeight - container.scrollTop - container.clientHeight,
    document: {
      querySelectorAll: () => questions,
      createElement: () => ({ dataset: {}, classList: classes(), setAttribute() {}, addEventListener() {} }),
    },
  });
  vm.runInContext(app.slice(from, until) + app.slice(activeFrom, activeUntil), railContext);
  const makeQuestions = tops => tops.map(offset => ({
    isConnected: true, dataset: { messageId: String(offset) }, querySelector: () => ({ textContent: `提問 ${offset}` }),
    getBoundingClientRect: () => { rectReads += 1; return { top: 80 + offset - container.scrollTop }; },
  }));
  for (const count of [2, 3, 7, 250]) {
    let offset = 0;
    const tops = Array.from({ length: count }, () => (offset += 40 + next() % 900));
    questions = makeQuestions(tops);
    container.scrollHeight = offset + 700;
    container.scrollTop = 0;
    rebuilds = 0;
    questions.forEach(() => railContext.queueMessageMilestones());
    microtasks.splice(0).forEach(callback => callback());
    assert.equal(rebuilds, 1, '同一批提問只應重建一次');
    railContext.queueMessageMilestones();
    railContext.renderMessageMilestones();
    microtasks.splice(0).forEach(callback => callback());
    assert.equal(rebuilds, 2, '已經重建時，排程中的那次應略過');
    assert.equal(rail.children.length, count);
    for (let step = 0; step <= 60; step += 1) {
      container.scrollTop = Math.round((container.scrollHeight - container.clientHeight) * step / 60);
      const threshold = 80 + Math.min(600 * 0.6, 360);
      let expected = 0;
      tops.forEach((top, index) => { if (80 + top - container.scrollTop <= threshold) expected = index; });
      if (container.scrollHeight - container.scrollTop - container.clientHeight <= 8) expected = count - 1;
      else if (container.scrollTop <= 8) expected = 0;
      rectReads = 0;
      railContext.syncMilestoneActive();
      assert.ok(rectReads <= Math.ceil(Math.log2(count + 1)), `每次捲動讀取 ${rectReads} 個位置`);
      assert.deepEqual(rail.children.flatMap((tick, index) => (tick.classList.contains('active') ? [index] : [])), [expected]);
    }
  }
  console.log('PASS: 段落刻度合併重建，目前段落與逐一量測一致');
}

// 執行中的回覆分段保留高度：捲動高度只在跨過級距時改變，捲動位置始終對齊實際內容的底部。
{
  const from = app.indexOf('// messagesBottom 是捲到最新內容時的位置');
  const until = app.indexOf('// queueMessageMilestones 把同一批加入的提問合併成一次重建。', from);
  const scrollFrom = app.indexOf('function scrollMessages({ force = false } = {}) {');
  const scrollUntil = app.indexOf('function defaultSessionTitle(', scrollFrom);
  assert.ok(from >= 0 && until > from && scrollFrom > until && scrollUntil > scrollFrom);
  const before = 1000, view = 600, padding = 72;
  let content = 0;
  const reserved = message => Math.max(Number.parseInt(message.style.minHeight || '0', 10), content);
  const child = { get offsetHeight() { return content; }, getBoundingClientRect: () => ({ bottom: content }) };
  const footer = { offsetHeight: 0, previousElementSibling: child };
  const makeMessage = () => ({ style: {}, isConnected: true, lastElementChild: footer, getBoundingClientRect: () => ({ top: 0 }) });
  const live = makeMessage();
  let following = 0, scrollTop = 0;
  const messages = {
    clientHeight: view, lastElementChild: live,
    get scrollHeight() { return before + reserved(live) + following + padding; },
    get scrollTop() { return scrollTop; },
    set scrollTop(value) { scrollTop = Math.min(Math.max(0, value), this.scrollHeight - view); },
  };
  const frames = [];
  const context = vm.createContext({
    $: () => messages, state: { messageAutoScroll: true, liveMessage: live }, messageScrollFrame: 0,
    liveReserve: { message: null, slack: 0 }, liveMessageHeightStep: 96, messageAutoScrollThresholdRatio: 0.03,
    requestAnimationFrame: callback => frames.push(callback),
  });
  vm.runInContext(app.slice(from, until) + app.slice(scrollFrom, scrollUntil), context);
  const update = () => { context.scrollMessages(); context.scrollMessages(); assert.equal(frames.length, 1, '同一個 frame 只捲動一次'); frames.pop()(); };
  const actualBottom = () => before + content + following + padding - view;
  const heights = new Set();
  let updates = 0;
  for (; content < 2400; content += 1 + next() % 24, updates += 1) {
    update();
    heights.add(messages.scrollHeight);
    assert.equal(messages.scrollTop, actualBottom());
    context.updateMessageAutoScroll();
    assert.equal(context.state.messageAutoScroll, true);
    assert.equal(context.messageDistanceFromBottom(), 0);
  }
  assert.ok(heights.size <= 2400 / 96 + 1 && updates > heights.size * 4, `捲動高度改變 ${heights.size} 次／${updates} 次更新`);
  // 使用者往上捲之後不再跟隨，但高度仍分段增加。
  messages.scrollTop = 200;
  context.updateMessageAutoScroll();
  assert.equal(context.state.messageAutoScroll, false);
  content += 500;
  update();
  assert.equal(messages.scrollTop, 200);
  assert.equal(Number.parseInt(live.style.minHeight, 10), Math.ceil(content / 96) * 96);
  // 後面接了別的訊息，或執行結束，都要收回預留的空白。
  context.scrollMessages({ force: true });
  frames.pop()();
  following = 120;
  messages.lastElementChild = makeMessage();
  update();
  assert.equal(live.style.minHeight, '');
  assert.equal(messages.scrollTop, actualBottom());
  messages.lastElementChild = live;
  following = 0;
  update();
  const settled = messages.scrollTop;
  context.releaseLiveMessageHeight();
  assert.equal(live.style.minHeight, '');
  assert.equal(messages.scrollHeight - view, settled, '執行結束時畫面不跳動');
  assert.match(app, /state\.liveMessage = selected\?\.liveMessage \|\| null;\n  if \(!state\.liveMessage\) releaseLiveMessageHeight\(\);/);
  const styles = fs.readFileSync(path.join(__dirname, '../src/web/console/assets/styles.css'), 'utf8');
  const rule = styles.match(/^\.messages \{[^}]*\}/m)?.[0] || '';
  assert.match(rule, /contain: strict/);
  assert.doesNotMatch(rule, /[ ;{]scroll-behavior/);
  console.log(`PASS: 執行中的回覆更新 ${updates} 次，捲動高度只改變 ${heights.size} 次，位置始終對齊底部`);
}

// 執行中每次更新都會找目前的回覆：只看訊息這一層、由新到舊，成本不隨歷史長度增加，也不搜尋訊息內部。
{
  const slice = (from, until) => { const at = app.indexOf(from), to = app.indexOf(until, at); assert.ok(at >= 0 && to > at, from); return app.slice(at, to); };
  let visited = 0;
  const makeBlock = () => ({ dataset: {}, updates: 0 });
  const makeMessage = (id, operation, role = 'assistant') => {
    const block = makeBlock();
    return {
      block, id, role, previousElementSibling: null,
      classList: { contains: name => ['message', role].includes(name) },
      getAttribute: name => ({ 'data-message-id': id, 'data-operation-id': operation }[name] ?? null),
      matches: selector => { assert.equal(selector, '.message.assistant'); return role === 'assistant'; },
      querySelector: selector => { assert.match(selector, /message-reasoning/); return block; },
    };
  };
  const list = [];
  const messages = { get lastElementChild() { return list.at(-1) || null; }, querySelector: () => assert.fail('不應搜尋整段對話'), querySelectorAll: () => assert.fail('不應搜尋整段對話') };
  const add = node => { const previous = list.at(-1) || null; Object.defineProperty(node, 'previousElementSibling', { get() { visited += 1; return previous; } }); list.push(node); return node; };
  const context = vm.createContext({ $: () => messages, updateReasoningSummary: block => { block.updates += 1; } });
  vm.runInContext(slice('function assistantNodesForOperation(', 'function updateReasoningSummary(') + slice('function findMessage(', '\n}\n') + '\n}\n', context);
  for (let index = 0; index < 400; index += 1) { add(makeMessage(`q${index}`, `run${index}`, 'user')); add(makeMessage(`a${index}`, `run${index}`)); }
  const live = add(makeMessage('active-run-x', 'x'));
  visited = 0;
  for (let update = 0; update < 100; update += 1) { assert.equal(context.findMessage('active-run-x'), live); context.markLiveReasoning(live, 5); }
  assert.equal(visited, 0, '目前的回覆在最後，不必走訪較早的訊息');
  assert.equal(live.block.dataset.liveStartedAt, '5');
  assert.equal(live.block.updates, 1, '開始時間沒變就不重畫');
  assert.equal(context.findMessage('q7'), list[14]);
  assert.equal(context.findMessage('missing'), null);
  assert.equal(context.findMessage(''), null);
  // 同一個 Run 有多則回覆時依畫面順序回傳，不含提問。
  const second = add(makeMessage('active-run-x2', 'x'));
  assert.deepEqual([...context.assistantNodesForOperation('x')], [live, second]);
  assert.deepEqual([...context.assistantNodesForOperation('run3')], [list[7]]);
  assert.equal(context.assistantNodesForOperation('').length, 0);
  // 同一時間只有一個「正在處理」；換到下一段、結束或沒有草稿時都要清掉前一個。
  context.markLiveReasoning(second, 9);
  assert.equal('liveStartedAt' in live.block.dataset, false);
  assert.equal(second.block.dataset.liveStartedAt, '9');
  context.markLiveReasoning(second, null);
  assert.equal('liveStartedAt' in second.block.dataset, false);
  context.markLiveReasoning(live, 11);
  context.markLiveReasoning(null, null);
  assert.equal('liveStartedAt' in live.block.dataset, false);
  console.log('PASS: 執行中尋找目前的回覆不搜尋整段對話，「正在處理」只標在一個區塊');
}

// 逐字輸出時會反覆設定相同的狀態文字；只有第一次寫入。介面換成翻譯後仍以原文比對。
{
  const from = app.indexOf('const writtenTexts = new WeakMap();');
  const until = app.indexOf('function setAttributeIfChanged(', from);
  assert.ok(from >= 0 && until > from);
  const context = vm.createContext({});
  vm.runInContext(app.slice(from, until), context);
  let writes = 0, shown = '';
  const element = { get textContent() { return shown; }, set textContent(value) { writes += 1; shown = value; } };
  for (let index = 0; index < 50; index += 1) {
    context.setTextIfChanged(element, '正在等待模型');
    shown = 'Waiting for the model';
  }
  assert.equal(writes, 1);
  context.setTextIfChanged(element, '');
  assert.equal(shown, '');
  assert.equal(writes, 2);
  console.log('PASS: 相同的狀態文字只寫入一次');
}

// 回覆輸出時訊息區會自動捲動，不能因此關掉使用者正在操作的模型選單；其他捲動照舊關閉。
{
  const from = app.indexOf('document.addEventListener("scroll", (event) => {');
  const until = app.indexOf('}, true);', from) + '}, true);'.length;
  assert.ok(from >= 0 && until > from);
  const closed = [], messages = {};
  let listener;
  const close = name => () => closed.push(name);
  vm.runInContext(app.slice(from, until), vm.createContext({
    $: () => messages, document: { addEventListener: (_, callback) => { listener = callback; } },
    closeProjectContextMenu: close('project'), closeSessionContextMenu: close('session'),
    closeResourceContextMenu: close('resource'), closeModelPopover: close('model'),
  }));
  listener({ target: messages });
  assert.deepEqual(closed.splice(0), ['resource']);
  listener({ target: {} });
  assert.deepEqual(closed.sort(), ['model', 'project', 'resource', 'session']);
  console.log('PASS: 自動捲動不會關閉模型選單');
}
