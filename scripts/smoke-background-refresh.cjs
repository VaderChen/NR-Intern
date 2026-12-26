// 側邊欄定時更新驗證：內容沒變不重建，視窗隱藏時不抓取；合成資料，不連後端。
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const assert = require('node:assert/strict');
const source = fs.readFileSync(path.join(__dirname, '../src/web/console/assets/app.js'), 'utf8');
const cut = (from, to) => { const start = source.indexOf(from); assert.ok(start >= 0, from); return source.slice(start, source.indexOf(to, start)); };
const nodes = new Map();
let rebuilds = 0;
function node() {
  const value = { textContent: '', children: [], dataset: {}, open: false, disabled: false, value: '', checked: false,
    classList: { list: new Set(), add(k) { this.list.add(k); }, toggle(k, on) { on ? this.list.add(k) : this.list.delete(k); }, contains(k) { return this.list.has(k); } },
    setAttribute() {}, addEventListener() {}, querySelector() { return null; }, append(...v) { this.children.push(...v); }, replaceChildren(...v) { this.children = v; rebuilds += 1; } };
  return value;
}
const $ = (id) => { if (!nodes.has(id)) nodes.set(id, node()); return nodes.get(id); };
const answers = { schedules: [{ id: 's1', name: '日報', enabled: true }], notifications: [{ id: 'n1', title: '完成', read: false }], proxy: { running: true, connected: true } };
const requests = [];
const state = { schedules: [], notifications: [], workspace: { id: 'w' }, backendHealthy: true, reverseProxy: null };
let proxyRenders = 0;
const document = { hidden: false, createElement: node };
const ctx = vm.createContext({ state, $, document, Date, JSON, Map, encodeURIComponent, translate: (v) => v, notificationCenterEnabled: () => true,
  scheduleNode: node, loadSessions: async () => {}, toast() {}, countProxyRender() { proxyRenders += 1; },
  request: async (url) => { requests.push(url); return structuredClone(url.includes('schedules') ? answers.schedules : url.includes('reverse-proxy') ? answers.proxy : answers.notifications); } });
vm.runInContext([
  cut('async function loadSchedules(', '\n}\n') + '\n}\n',
  cut('function renderedListKey(', 'function scheduleNode('),
  cut('async function loadNotifications(', '\n}\n') + '\n}\n',
  cut('function renderNotifications(', 'async function loadGlobalSearch('),
  cut('async function loadReverseProxyStatus(', '\n}\n') + '\n}\n',
  'function renderReverseProxyStatus() { countProxyRender(); }',
  cut('function refreshReverseProxyInBackground(', '\n}\n') + '\n}\n',
  cut('function refreshSidebarInBackground(', '\n}\n') + '\n}\n',
  cut('const statusTexts = new Map();', 'async function refreshBackend('),
  cut('function scheduleBackendRefresh(', '\n}\n') + '\n}\n',
  cut('function appendSummary(', '\n}\n') + '\n}\n',
  cut('function renderAboutVersionInfo(', '\n}\n') + '\n}\n',
  'var backendRefreshTimer = 0, backendFastPollUntil = 0, delays = [];',
  'var backendStartupRefreshIntervalMilliseconds = 200, backendRefreshIntervalMilliseconds = 4000, backendHiddenRefreshIntervalMilliseconds = 30000;',
  'var refreshBackend = () => {}, clearTimeout = () => {}, window = { setTimeout: (_, delay) => delays.push(delay) };',
].join('\n'), ctx);
const settle = () => new Promise((resolve) => setTimeout(resolve, 5));

(async () => {
  ctx.refreshSidebarInBackground();
  await settle();
  assert.equal($('scheduleList').children.length, 1);
  assert.equal($('notificationList').children.length, 1);
  const first = rebuilds;
  const row = $('scheduleList').children[0];
  for (let index = 0; index < 5; index += 1) { ctx.refreshSidebarInBackground(); await settle(); }
  assert.equal(rebuilds, first, '內容相同時不可重建清單');
  assert.equal($('scheduleList').children[0], row, '原本的列必須保留，焦點才不會消失');

  answers.schedules = [...answers.schedules, { id: 's2', name: '週報', enabled: true }];
  answers.notifications = [{ ...answers.notifications[0], read: true }];
  ctx.refreshSidebarInBackground();
  await settle();
  assert.equal($('scheduleList').children.length, 2);
  assert.ok($('notificationBadge').classList.contains('hidden'), '已讀後角標要更新');

  // 其他流程先清空畫面後，即使後端回傳與先前相同的內容也必須重建。
  state.schedules = [];
  ctx.renderSchedules();
  ctx.refreshSidebarInBackground();
  await settle();
  assert.equal($('scheduleList').children.length, 2);
  const before = rebuilds;
  await ctx.loadSchedules();
  assert.ok(rebuilds > before, '使用者操作後的更新一律重建');

  document.hidden = true;
  const sent = requests.length;
  ctx.refreshSidebarInBackground();
  ctx.refreshReverseProxyInBackground();
  await settle();
  assert.equal(requests.length, sent, '視窗隱藏時不抓取');
  document.hidden = false;

  $('managementPanel').classList.add('hidden');
  await ctx.loadReverseProxyStatus();
  const rendered = proxyRenders;
  ctx.refreshReverseProxyInBackground();
  await settle();
  assert.equal(proxyRenders, rendered, '狀態相同時不重畫');
  await ctx.loadReverseProxyStatus({ silent: true });
  assert.ok(proxyRenders > rendered, '啟動失敗後的靜默更新必須恢復按鈕');
  answers.proxy = { running: true, connected: false };
  const changed = proxyRenders;
  ctx.refreshReverseProxyInBackground();
  await settle();
  assert.ok(proxyRenders > changed, '狀態改變時要重畫');

  // 後端狀態：翻譯改寫過的文字不可被相同狀態蓋回原文。
  ctx.setStatusText('backendState', '後端執行中');
  $('backendState').textContent = 'Backend running';
  ctx.setStatusText('backendState', '後端執行中');
  assert.equal($('backendState').textContent, 'Backend running');
  ctx.setStatusText('backendState', '後端未啟動');
  assert.equal($('backendState').textContent, '後端未啟動');
  state.backendStatus = { version: '1' };
  ctx.renderAboutVersionInfo();
  const about = rebuilds;
  ctx.renderAboutVersionInfo();
  assert.equal(rebuilds, about, '版本資訊相同時不重建');
  state.backendStatus = { version: '2' };
  ctx.renderAboutVersionInfo();
  assert.ok(rebuilds > about);
  for (const [hidden, healthy, want] of [[false, true, 4000], [true, true, 30000], [true, false, 4000]]) {
    document.hidden = hidden;
    state.backendHealthy = healthy;
    ctx.scheduleBackendRefresh();
    assert.equal(ctx.delays.at(-1), want, `隱藏=${hidden} 正常=${healthy}`);
  }
  console.log('background refresh smoke passed');
})().catch((error) => { console.error(error); process.exit(1); });
