// 合成表單與原始碼函式驗證，不讀取金鑰或存取 API。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const source = fs.readFileSync(path.join(__dirname, '../src/web/console/assets/app.js'), 'utf8');
const elements = new Map();
const $ = id => {
  if (!elements.has(id)) elements.set(id, { value: '', checked: false, disabled: false, classList: { toggle(k,v) { this[k]=v; } }, getAttribute() { return null; } });
  return elements.get(id);
};
const ctx = vm.createContext({$, URL});
for (const [start,end] of [['function providerOffersFastMode()', 'function renderProviderTypeFields('], ['function providerSettingFormValue()', 'function providerSettingsPayload(']]) {
  vm.runInContext(source.slice(source.indexOf(start),source.indexOf(end,source.indexOf(start))),ctx);
}
$('providerSettingType').value='claude-platform';
$('providerSettingUseResponses').checked=true;
$('providerSettingBaseURL').value='https://api.anthropic.com/v1';
ctx.renderProviderResponseFields();
assert.equal($('providerSettingUseResponses').checked,false);
assert.equal($('providerSettingUseResponses').disabled,true);
assert.equal($('providerSettingStreamUsageField').classList.hidden,true);
assert.equal($('providerSettingDeferToolLoadingField').classList.hidden,false);
assert.equal(ctx.providerSettingFormValue().openai_compatible.defer_tool_loading,false);
$('providerSettingDeferToolLoading').checked=true;
assert.equal(ctx.providerSettingFormValue().openai_compatible.defer_tool_loading,true);
assert.equal($('providerSettingFastModeField').classList.hidden,false);
assert.equal($('providerSettingFastModeHint').classList.hidden,false);
assert.equal(ctx.providerSettingFormValue().openai_compatible.fast_mode,false);
$('providerSettingFastMode').checked=true;
assert.equal(ctx.providerSettingFormValue().openai_compatible.fast_mode,true);
for (const [name,key] of [['MessageThreads','message_threads'],['WebSearch','web_search']]) {
  assert.equal($(`providerSetting${name}Field`).classList.hidden,false);
  assert.equal($(`providerSetting${name}Hint`).classList.hidden,false);
  assert.equal(ctx.providerSettingFormValue().openai_compatible[key],false);
  $(`providerSetting${name}`).checked=true;
  assert.equal(ctx.providerSettingFormValue().openai_compatible[key],true);
}
const value=ctx.providerSettingFormValue();
assert.equal(value.type,'openai-compatible');
assert.equal(value.openai_compatible.use_claude,true);
assert.equal(value.openai_compatible.use_responses,false);
assert.equal(value.openai_compatible.api_key,undefined);
$('providerSettingType').value='openai-compatible';ctx.renderProviderResponseFields();
assert.equal($('providerSettingUseResponses').disabled,false);
assert.equal(ctx.providerSettingFormValue().openai_compatible.use_claude,false);
assert.equal($('providerSettingDeferToolLoadingField').classList.hidden,true);
assert.equal(ctx.providerSettingFormValue().openai_compatible.defer_tool_loading,false);
// 快速模式只在官方網址提供；換成其他網址後，即使勾選過也不送出。
for (const [type,url,offered] of [['openai-compatible','https://api.openai.com/v1',true],['openai-compatible','https://api.openai.com/v1/responses',true],['openai-compatible','https://api.anthropic.com/v1',false],['claude-platform','https://proxy.example.com/v1',false],['openai-compatible','',false],['openai-codex-responses','https://api.openai.com/v1',false]]) {
  $('providerSettingType').value=type;$('providerSettingBaseURL').value=url;ctx.renderProviderResponseFields();
  assert.equal($('providerSettingFastModeField').classList.hidden,!offered,`${type} ${url}`);
  if(type!=='openai-codex-responses') assert.equal(ctx.providerSettingFormValue().openai_compatible.fast_mode,offered,`${type} ${url}`);
  // 訊息執行緒與網路搜尋只有 Claude 官方網址才有。
  assert.equal($('providerSettingMessageThreadsField').classList.hidden,true,`${type} ${url}`);
  assert.equal($('providerSettingWebSearchField').classList.hidden,true,`${type} ${url}`);
  if(type!=='openai-codex-responses') assert.deepEqual([ctx.providerSettingFormValue().openai_compatible.message_threads,ctx.providerSettingFormValue().openai_compatible.web_search],[false,false],`${type} ${url}`);
}
assert.ok(!source.includes('fast_mode: source.fast_mode'),'匯入的設定檔不應直接開啟較貴的模式');
assert.ok(!/(message_threads|web_search): source\./.test(source),'匯入的設定檔不應開啟暫存對話或另外計費的功能');
assert.ok(source.includes('use_claude: source.use_claude === true'));
assert.ok(source.includes('use_claude: item.use_claude === true'));
console.log('PASS: Claude 表單、協定互斥、金鑰保留、延後載入、快速模式、訊息執行緒與網路搜尋開關、匯入欄位');
