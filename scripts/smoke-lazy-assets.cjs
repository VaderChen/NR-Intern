// 數學式引擎與翻譯檔只在需要時載入：以最小 DOM 執行 rich-text.js 與 i18n.js。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const assets = path.join(__dirname, '../src/web/console/assets');
const read = name => fs.readFileSync(path.join(assets, name), 'utf8');
const settle = () => new Promise(resolve => setImmediate(resolve));

class Text { constructor(data, parent) { this.nodeType = 3; this.data = data; this.parentElement = parent; } get nodeValue() { return this.data; } set nodeValue(value) { this.data = value; } }

async function math() {
  // 以「標籤:文字」描述內容；同一元素內的相鄰片段是相鄰的文字節點。
  const element = (...parts) => {
    const nodes = [];
    for (const part of parts) {
      const [tag, ...pieces] = part;
      const parent = { closest: selector => (selector.includes('.katex') || selector.split(',').includes(tag) ? parent : null) };
      pieces.forEach((piece, index) => { const node = new Text(piece, parent); node.previousSibling = index ? nodes.at(-1) : null; nodes.push(node); });
    }
    return { isConnected: true, nodes, set innerHTML(_) {}, get textContent() { return nodes.map(node => node.data).join(''); }, querySelectorAll: () => [] };
  };
  const requested = [], typeset = [], events = [];
  let respond = 'load';
  const window = { marked: { parse: value => value }, DOMPurify: { sanitize: value => value }, dispatchEvent: event => events.push(event.type) };
  const context = vm.createContext({
    window, Node: { TEXT_NODE: 3 }, NodeFilter: { SHOW_TEXT: 4 }, CustomEvent: class { constructor(type) { this.type = type; } },
    requestAnimationFrame: callback => { callback(); return 1; }, cancelAnimationFrame() {},
    document: {
      createTreeWalker: root => { let at = 0; return { nextNode: () => root.nodes[at++] || null }; },
      createElement: () => { const handlers = {}; return { addEventListener: (type, handler) => { handlers[type] = handler; }, remove() {}, handlers }; },
      head: { append(script) {
        requested.push(script.src);
        const result = respond;
        setImmediate(() => {
          if (result === 'load' && script.src.endsWith('/katex.min.js')) window.katex = {};
          if (result === 'load' && script.src.endsWith('/auto-render.min.js')) window.renderMathInElement = target => typeset.push(target);
          script.handlers[result]();
        });
      } },
    },
  });
  vm.runInContext(read('rich-text.js'), context);
  // 連結處理與這項測試無關，替身讓它略過所有文字（它的選擇器含有 .katex）。
  const render = target => window.RichTextRenderer.render(target, target.textContent);
  const wait = async () => { for (let i = 0; i < 6; i += 1) await settle(); };

  for (const plain of [element(['p', '沒有公式']), element(['p', '只有一個 $ 符號']), element(['code', '$HOME 與 $PATH']), element(['pre', 'echo $A $B']), element(['p', '$5'], ['p', '$6']), element(['p', '反斜線 \\ 本身'])]) render(plain);
  await wait();
  assert.deepEqual(requested, [], '沒有數學式時不可載入引擎');

  respond = 'error';
  const first = element(['p', '質能 $E=mc^2$']), gone = element(['p', '$x$']);
  render(first); render(gone);
  gone.isConnected = false;
  await wait();
  assert.equal(requested.length, 1, '同時出現多個數學式只載入一次');
  assert.deepEqual([typeset.length, events.length], [0, 0]);

  respond = 'load';
  const second = element(['p', '分成 $a', '+b$ 兩段']), third = element(['p', '\\[ z \\]']);
  render(second); render(third);
  await wait();
  assert.deepEqual(requested.slice(1), ['/vendor/katex/katex.min.js', '/vendor/katex/auto-render.min.js']);
  assert.deepEqual(typeset, [first, second, third], '重試成功後一併處理先前仍在畫面上的內容');
  assert.deepEqual(events, ['nr-intern-math-rendered']);

  const later = element(['p', '沒有公式']);
  render(later);
  assert.equal(typeset.at(-1), later, '載入後直接處理');
  assert.equal(requested.length, 3);
}

async function languages() {
  const catalogs = Object.fromEntries(['en', 'ja', 'ko'].map(language => [language, JSON.parse(read(`i18n/${language}.json`))]));
  for (const [language, catalog] of Object.entries(catalogs)) {
    assert.ok(Object.keys(catalog).length > 600 && Object.values(catalog).every(value => typeof value === 'string' && value), `${language} 翻譯檔不完整`);
  }
  assert.deepEqual(Object.keys(catalogs.en).sort(), Object.keys(catalogs.ko).sort());

  const text = '系統管理', attribute = '工作進行中，結束後才能手動壓縮';
  assert.ok(catalogs.en[text] && catalogs.en[attribute]);
  const requested = [];
  let available = true, observe = null;
  const create = (preference, browser) => {
    requested.length = 0;
    const attributes = new Map([['title', '']]);
    const element = { nodeType: 1, closest: () => null, hasAttribute: name => attributes.has(name), getAttribute: name => attributes.get(name), setAttribute: (name, value) => { attributes.set(name, value); observe([{ type: 'attributes', target: element, attributeName: name }]); } };
    const node = new Text(text, element);
    const body = { nodeType: 1, closest: () => null, hasAttribute: () => false, querySelectorAll: () => [element] };
    const events = [];
    const window = { addEventListener() {}, dispatchEvent: event => events.push(event.type) };
    vm.runInContext(read('i18n.js'), vm.createContext({
      window, navigator: { languages: [browser] }, Node: { TEXT_NODE: 3, ELEMENT_NODE: 1, DOCUMENT_NODE: 9 }, NodeFilter: { SHOW_TEXT: 4 },
      CustomEvent: class { constructor(type) { this.type = type; } },
      MutationObserver: class { constructor(callback) { observe = callback; } observe() {} },
      document: { body, documentElement: { dataset: { uiLanguage: preference } }, createTreeWalker: () => { let done = false; return { nextNode: () => (done ? null : (done = true, node)) }; } },
      fetch: async url => { requested.push(url); await settle(); return { ok: available, status: 404, json: async () => JSON.parse(read(url.slice(1))) }; },
    }));
    return { api: window.NRInternI18n, node, element, events };
  };

  const chinese = create('auto', 'zh-TW');
  await chinese.api.ready;
  assert.deepEqual([requested.length, chinese.api.language, chinese.node.data], [0, 'zh-TW', text], '中文介面不需要翻譯檔');

  const english = create('auto', 'en-US');
  // 啟動時介面程式也會套用一次語言，兩者必須共用同一次載入。
  const again = english.api.setLanguage('auto');
  await Promise.all([english.api.ready, again]);
  assert.deepEqual(requested, ['/i18n/en.json']);
  assert.equal(english.node.data, catalogs.en[text]);
  assert.equal(english.api.t(text), catalogs.en[text]);

  // 提示文字清空或換成其他內容之後，不可再換回先前的文字。
  english.element.setAttribute('title', attribute);
  assert.equal(english.element.getAttribute('title'), catalogs.en[attribute]);
  await english.api.setLanguage('ja');
  assert.equal(english.element.getAttribute('title'), catalogs.ja[attribute]);
  for (const value of ['', '檔名.txt']) {
    english.element.setAttribute('title', value);
    assert.equal(english.element.getAttribute('title'), value);
    await english.api.setLanguage('en');
    assert.equal(english.element.getAttribute('title'), value);
    english.element.setAttribute('title', attribute);
  }
  await english.api.setLanguage('zh-TW');
  assert.deepEqual([english.node.data, english.element.getAttribute('title')], [text, attribute]);

  // 載入期間又切換語言，以最後一次為準。
  const count = english.events.length;
  await Promise.all([english.api.setLanguage('ko'), english.api.setLanguage('zh-TW')]);
  assert.deepEqual([english.api.language, english.node.data, english.events.length], ['zh-TW', text, count + 1]);

  available = false;
  const missing = create('ja', 'ja');
  await missing.api.ready;
  assert.deepEqual([missing.api.language, missing.node.data], ['zh-TW', text], '讀不到翻譯檔時仍以原文啟動');
  available = true;
  await missing.api.setLanguage('ja');
  assert.deepEqual([missing.api.language, missing.node.data], ['ja', catalogs.ja[text]]);
}

(async () => {
  const page = read('index.html');
  assert.ok(!/<script[^>]+katex/.test(page) && page.includes('katex.min.css'));
  await math();
  await languages();
  console.log('PASS: 數學式引擎與翻譯檔只在需要時載入，失敗可重試，提示文字清空後不會還原');
})().catch(error => { console.error(error); process.exitCode = 1; });
