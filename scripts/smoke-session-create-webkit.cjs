// 真實 WebKit 事件 Smoke；使用外部提供的 playwright-core，不改動專案相依套件。
// NR_PLAYWRIGHT_MODULE 可指定模組位置；NR_WEBKIT_EXECUTABLE 可指定已安裝的引擎。
const fs=require('fs');
const path=require('path');
const assert=require('node:assert/strict');
const root=path.join(__dirname,'..');
const {webkit}=require(process.env.NR_PLAYWRIGHT_MODULE || 'playwright-core');
(async()=>{
 const browser=await webkit.launch({headless:true,executablePath:process.env.NR_WEBKIT_EXECUTABLE || undefined});
 try {
 const page=await browser.newPage({viewport:{width:1000,height:900}});
 const source=fs.readFileSync(path.join(root,'src/web/console/assets/app.js'),'utf8');
 const html=fs.readFileSync(path.join(root,'src/web/console/assets/index.html'),'utf8');
 await page.setContent('<style>'+fs.readFileSync(path.join(root,'src/web/console/assets/styles.css'),'utf8')+'</style>'+html.slice(html.indexOf('  <dialog id="sessionDialog">'),html.indexOf('  <dialog id="renameSessionDialog">')), {waitUntil:'domcontentloaded'});
 await page.addScriptTag({content:`const $=id=>document.getElementById(id);const state={agent:{id:'a'},workspace:{id:'w'}};const dialogPointerGesture={};window.requests=0;window.events=[];const request=async()=>{requests++;return{id:'created'}};const selectSession=async()=>{};const loadSessions=async()=>{};const defaultSessionTitle=()=> '測試';const toast=console.error;`+source.slice(source.indexOf('function installDialogDragGuards()'),source.indexOf('function hasSystemShortcutModifier('))+source.slice(source.indexOf('async function createSession(event)'),source.indexOf('async function createDefaultProjectSession('))+`installDialogDragGuards();$('sessionForm').addEventListener('submit',createSession);for(const type of ['pointerdown','pointerup','click','submit'])document.addEventListener(type,e=>events.push({type,id:e.target.id,prevented:e.defaultPrevented}),true);$('newTitle').value='測試';$('sessionDialog').showModal();`});
 const box=await page.locator('#createSession').boundingBox();
 await page.mouse.move(box.x+box.width/2,box.y+box.height/2);
 await page.mouse.down();await page.mouse.move(box.x+box.width/2+6,box.y+box.height/2);await page.mouse.up();
 await page.waitForTimeout(100);
 const result=await page.evaluate(()=>({requests,open:document.querySelector('dialog').open,events}));
 assert.equal(result.requests,1);assert.equal(result.open,false);assert.ok(result.events.some(e=>e.type==='submit'));
 console.log('PASS: WebKit 按鈕內 6px 位移後單次 click／submit，只有一次建立請求');
 } finally {await browser.close()}
})().catch(e=>{console.error(e);process.exitCode=1});
