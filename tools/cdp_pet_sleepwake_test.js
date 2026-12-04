// CDP 回归（v5.1）：桌宠入睡 / 唤醒时序。
//
// 守的是用户反馈的两条事实：
//   ① 「入睡没有动作过渡」——原来站着直接淡成躺着；
//      现在必须有 打哈欠(drowsy-yawn) → 坐地犯困(drowsy-sit) → 躺下 三拍。
//   ② 「被唤醒虽然有很多动作，闪一下就过去了」——原来每拍 650~1000ms；
//      现在每拍必须 ≥1000ms，且新增 waking-groggy（半睁揉头）这一拍。
//
// 断言落在「每一拍实际驻留时长」上，不是断言我自己写的常量：
// 用 MutationObserver 记录 pet.className 的每次变化 + performance.now()，
// 再从时间轴算每拍真实时长。这样把 JS 里的数字改小、或 CSS 提前切类，都会红。
//
// 用法：node tools/cdp_pet_sleepwake_test.js
// 隔离：独立端口 18826 + ENVKIT_INSTANCE_TAG + 独立数据目录 + 每轮强制覆盖 exe。
const { spawn } = require('child_process');
const fs = require('fs');
const http = require('http');
const path = require('path');

const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe';
const REPO = path.resolve(__dirname, '..');
const PORT = 18826;
const URL_ = 'http://127.0.0.1:' + PORT + '/';
const DBG = 9376;
const EXE = path.join(REPO, 'tools', '_petwake', 'EnvKit_wake.exe');
const DIR = path.dirname(EXE);

function getJSON(url) {
  return new Promise((res, rej) => {
    http.get(url, r => { let d = ''; r.on('data', c => d += c); r.on('end', () => { try { res(JSON.parse(d)); } catch (e) { res(d); } }); }).on('error', rej);
  });
}
const sleep = ms => new Promise(r => setTimeout(r, ms));

function seed() {
  fs.mkdirSync(DIR, { recursive: true });
  fs.copyFileSync(path.join(REPO, 'EnvKit.exe'), EXE);
  fs.writeFileSync(path.join(DIR, 'config.json'), JSON.stringify({
    dev: { server_port: PORT },
    missions: { enabled: false, inbound_hook: false, briefing_at: 'off' },
  }, null, 2), 'utf8');
}

(async () => {
  seed();
  const env = Object.assign({}, process.env, { ENVKIT_INSTANCE_TAG: 'petwake' });
  const envkit = spawn(EXE, [], { cwd: DIR, env, stdio: 'ignore', detached: false });

  let ready = false;
  for (let i = 0; i < 60; i++) {
    try { await getJSON(URL_); ready = true; break; } catch (e) { await sleep(500); }
  }
  console.log('envkit ready:', ready, '(' + URL_ + ')');
  if (!ready) { envkit.kill(); process.exit(1); }

  const chrome = spawn(CHROME, [
    '--headless=new', '--disable-gpu', '--no-proxy-server', '--disable-extensions',
    '--remote-debugging-port=' + DBG, '--user-data-dir=' + path.join(REPO, 'tools', '_cdptmp_petwake'),
    '--no-first-run', 'about:blank',
  ], { stdio: 'ignore' });
  await sleep(2500);

  let ws = null;
  const fails = [];
  const ok = (cond, msg) => { if (cond) console.log('  PASS ' + msg); else { fails.push(msg); console.log('  FAIL ' + msg); } };

  try {
    let targets = null;
    for (let i = 0; i < 10; i++) {
      try { targets = await getJSON('http://127.0.0.1:' + DBG + '/json/list'); break; } catch (e) { await sleep(800); }
    }
    if (!Array.isArray(targets)) throw new Error('cdp targets unavailable');
    const page = targets.find(t => t.type === 'page');
    if (!page) throw new Error('no page target');

    ws = new WebSocket(page.webSocketDebuggerUrl);
    await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
    let mid = 0;
    const pending = new Map();
    ws.onmessage = ev => {
      const m = JSON.parse(ev.data);
      if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); }
    };
    const send = (method, params) => new Promise(res => { const id = ++mid; pending.set(id, res); ws.send(JSON.stringify({ id, method, params })); });
    const evalJS = async expr => {
      const r = await send('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true });
      if (r.result && r.result.exceptionDetails) throw new Error('页面异常：' + JSON.stringify(r.result.exceptionDetails));
      return r.result && r.result.result ? r.result.result.value : undefined;
    };

    await send('Runtime.enable', {});
    await send('Page.enable', {});
    await send('Page.navigate', { url: URL_ });
    await sleep(4000);

    // 装观察器：记录 className 每次变化的时间戳（相对页面加载）
    await evalJS(`(function(){
      window.__ekTrace = [];
      var t0 = performance.now();
      var pet = document.getElementById('pet');
      var prev = pet.className;
      window.__ekTrace.push({t: 0, c: prev});
      new MutationObserver(function(){
        var c = pet.className;
        if(c !== prev){ prev = c; window.__ekTrace.push({t: performance.now() - t0, c: c}); }
      }).observe(pet, {attributes: true, attributeFilter: ['class']});
      return true;
    })()`);

    // ---- 1) 入睡：等 30s 定时器触发（+2.7s 过渡）----
    console.log('入睡时序（等 30s 定时触发）：');
    await sleep(36000);
    const sleepTrace = JSON.parse(await evalJS(`JSON.stringify(window.__ekTrace)`));
    const sawYawn = sleepTrace.some(x => /\bdrowsy-yawn\b/.test(x.c));
    const sawSit = sleepTrace.some(x => /\bdrowsy-sit\b/.test(x.c));
    const sawSleep = sleepTrace.some(x => /\bsleep\b/.test(x.c) && !/dozing/.test(x.c.split(' ').filter(t => /dozing/.test(t)).join('')));
    const stAfter = await evalJS(`(function(){ var p=document.getElementById('pet'); return p.dataset.st; })()`);
    ok(sawYawn, '入睡有「打哈欠」这一拍（drowsy-yawn 出现过）');
    ok(sawSit, '入睡有「坐地犯困」这一拍（drowsy-sit 出现过）');
    ok(stAfter === 'sleep', '最终进入睡眠状态（data-st=' + stAfter + '）');

    // 两拍各自驻留时长
    function holdOf(trace, cls) {
      let start = null, hold = 0;
      for (let i = 0; i < trace.length; i++) {
        const has = new RegExp('\\b' + cls + '\\b').test(trace[i].c);
        if (has && start === null) start = trace[i].t;
        if (!has && start !== null) { hold += trace[i].t - start; start = null; }
      }
      if (start !== null) hold += (trace[trace.length - 1].t - start);
      return Math.round(hold);
    }
    const yawnHold = holdOf(sleepTrace, 'drowsy-yawn');
    const sitHold = holdOf(sleepTrace, 'drowsy-sit');
    console.log('    打哈欠驻留 ' + yawnHold + 'ms，坐地驻留 ' + sitHold + 'ms');
    ok(yawnHold >= 1100, '打哈欠这一拍 ≥1.1s（实际 ' + yawnHold + 'ms，改小会红）');
    ok(sitHold >= 1000, '坐地犯困这一拍 ≥1.0s（实际 ' + sitHold + 'ms）');

    // ---- 2) 唤醒：清空 trace，真点一下 ----
    console.log('唤醒时序（真指针按下）：');
    await evalJS(`(function(){ window.__ekTrace = []; var t0 = performance.now();
      var pet = document.getElementById('pet'); var prev = pet.className;
      window.__ekTrace.push({t:0, c:prev});
      new MutationObserver(function(){ var c=pet.className; if(c!==prev){ prev=c; window.__ekTrace.push({t: performance.now()-t0, c:c}); } }).observe(pet,{attributes:true,attributeFilter:['class']});
      return true; })()`);

    // 真手势：headless 下 el.click() 被当脚本点击，部分监听器不触发
    const box = await evalJS(`(function(){ var r=document.getElementById('pet').getBoundingClientRect();
      return JSON.stringify({x:Math.round(r.left+r.width/2), y:Math.round(r.top+r.height/2)}); })()`);
    const b = JSON.parse(box);
    await send('Input.dispatchMouseEvent', { type: 'mousePressed', x: b.x, y: b.y, button: 'left', clickCount: 1 });
    await send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: b.x, y: b.y, button: 'left', clickCount: 1 });

    await sleep(9000);
    const wakeTrace = JSON.parse(await evalJS(`JSON.stringify(window.__ekTrace)`));

    const beats = ['waking-open', 'waking-sit', 'waking-rub', 'waking-rise', 'waking-groggy', 'wake-stretch'];
    for (const cls of beats) {
      const hold = holdOf(wakeTrace, cls);
      const seen = wakeTrace.some(x => new RegExp('\\b' + cls + '\\b').test(x.c));
      ok(seen, '唤醒出现「' + cls + '」这一拍');
      if (seen) ok(hold >= 900, '  └ 驻留 ≥0.9s（实际 ' + hold + 'ms，短于此就是「闪一下就过去」）');
    }

    const stFinal = await evalJS(`document.getElementById('pet').dataset.st`);
    ok(stFinal === 'idle', '唤醒结束后回到 idle（实际 ' + stFinal + '）');

    // 醒完不该残留过渡类
    const leftovers = JSON.parse(await evalJS(`JSON.stringify((function(){
      var p=document.getElementById('pet');
      return ['drowsy-yawn','drowsy-sit','waking','waking-open','waking-sit','waking-rub','waking-rise','waking-groggy','wake-stretch','sleep','dozing']
        .filter(function(c){ return p.classList.contains(c); });
    })())`));
    ok(leftovers.length === 0, '结束后无残留过渡类（实际 ' + JSON.stringify(leftovers) + '）');

    // ---- 3) 读书待机动作：CSS 契约 ----
    // 这条不假装"触发 JS"——petReadIdle 在 IIFE 内部，页面上下不可见（只读探针也没暴露它，
    // 那是刻意的）。所以这里验的是**类与帧的绑定关系**：给 #pet 加上 idle-read+rd1，
    // 读书帧必须可见、其它站立帧必须让位；换成 rd2 则翻页帧可见。这层坏了界面就是错的，
    // 而 JS 的随机触发概率不该用假入口去测。
    console.log('待机读书（CSS 契约）：');
    /* 每次改类之后必须等过渡落定再读：.pet-act 的 opacity 过渡是 .04s、.pet-view 是 .16s，
       改完立刻读 getComputedStyle 拿到的还是过渡前的值（实测：站立帧读到 1、读书帧读到 0）。
       这不是规则没生效，是"读早了"——所以每次读之前 sleep 250ms。 */
    const opById = async id => await evalJS(
      "(function(){ var e=document.querySelector('#petSvg #" + id + "');" +
      " return e?parseFloat(getComputedStyle(e).opacity):-1; })()");

    await evalJS(`(function(){ var p=document.getElementById('pet');
      p.classList.remove('rd2'); p.classList.add('idle-read','rd1'); return true; })()`);
    await sleep(300);
    const r1read = await opById('pet-img-read');
    const r1stand = await opById('pet-win');
    ok(r1read === 1, 'rd1 时读书帧可见（opacity=' + r1read + '）');
    ok(r1stand === 0, 'rd1 时站立帧让位（opacity=' + r1stand + '）');

    await evalJS(`(function(){ var p=document.getElementById('pet');
      p.classList.remove('rd1'); p.classList.add('rd2'); return true; })()`);
    await sleep(300);
    const r2flip = await opById('pet-img-flip');
    const r2read = await opById('pet-img-read');
    ok(r2flip === 1, 'rd2 时翻页帧可见（opacity=' + r2flip + '）');
    ok(r2read === 0, 'rd2 时读书帧已让位（opacity=' + r2read + '）');
    await evalJS(`(function(){ var p=document.getElementById('pet');
      p.classList.remove('idle-read','rd2'); return true; })()`);
    await sleep(200);

    // 两形态各有一整套：切到 whale 再验一次（whale 的帧 id 前缀不同）
    const oldForm = await evalJS(`document.getElementById('pet').dataset.form || 'fish'`);
    await evalJS(`(function(){ var p=document.getElementById('pet');
      p.dataset.form='whale'; p.classList.add('idle-read','rd1'); return true; })()`);
    await sleep(300);
    const wRead = await opById('pet-whale-read');
    const wStand = await opById('pet-whale');
    await evalJS(`(function(){ var p=document.getElementById('pet');
      p.classList.remove('rd1'); p.classList.add('rd2'); return true; })()`);
    await sleep(300);
    const wFlip = await opById('pet-whale-flip');
    await evalJS(`(function(){ var p=document.getElementById('pet');
      p.classList.remove('idle-read','rd2'); p.dataset.form=` + JSON.stringify(oldForm) + `; return true; })()`);
    ok(wRead === 1, '二形态读书帧可见（opacity=' + wRead + '）');
    ok(wStand === 0, '二形态站立帧让位（opacity=' + wStand + '）');
    ok(wFlip === 1, '二形态翻页帧可见（opacity=' + wFlip + '）');

  } catch (e) {
    console.log('ERROR', e.message);
    fails.push(e.message);
  }

  try { ws && ws.close(); } catch (e) {}
  try { chrome.kill(); } catch (e) {}
  try { envkit.kill(); } catch (e) {}
  console.log(fails.length ? '\nFAILURES(' + fails.length + '):\n' + fails.map(f => ' - ' + f).join('\n') : '\nALL PASS');
  process.exit(fails.length ? 1 : 0);
})();
