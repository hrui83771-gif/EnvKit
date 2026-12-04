// 拆解台真实渲染探针：直接开 web/docs.html（静态产物），验结构 + 交互 + 截图。
// 判据全部落在用户能看见的东西上：图真的加载出来、点按钮真的换帧、弃用帧真的在。
const { spawn } = require('child_process');
const path = require('path');
const fs = require('fs');
const http = require('http');

const ROOT = path.resolve(__dirname, '..');
const OUT = path.join(ROOT, '.gotmp', 'bench_shots');
const PORT = 18901;
const CDP = 19222;

function get(url) {
  return new Promise((res, rej) => {
    http.get(url, r => {
      let d = '';
      r.on('data', c => (d += c));
      r.on('end', () => res(d));
    }).on('error', rej);
  });
}
const sleep = ms => new Promise(r => setTimeout(r, ms));

// 极简静态服务器：docs.html + pet/ 都在 web/ 下
function serve() {
  const srv = http.createServer((req, res) => {
    let p = decodeURIComponent(req.url.split('?')[0]);
    if (p === '/' || p === '/docs.html') p = '/docs.html';
    const f = path.join(ROOT, 'web', p);
    if (!f.startsWith(path.join(ROOT, 'web')) || !fs.existsSync(f) || fs.statSync(f).isDirectory()) {
      res.writeHead(404); res.end('nf'); return;
    }
    const ext = path.extname(f);
    const ct = ext === '.webp' ? 'image/webp' : ext === '.json' ? 'application/json' : 'text/html; charset=utf-8';
    res.writeHead(200, { 'Content-Type': ct });
    fs.createReadStream(f).pipe(res);
  });
  return new Promise(r => srv.listen(PORT, '127.0.0.1', () => r(srv)));
}

async function main() {
  fs.mkdirSync(OUT, { recursive: true });
  const srv = await serve();
  const chrome = spawn('C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe', [
    '--headless=new', `--remote-debugging-port=${CDP}`, `--user-data-dir=${path.join(ROOT, '.gotmp', 'bnprofile')}`,
    '--no-first-run', '--disable-gpu', '--hide-scrollbars', `--window-size=1280,1600`, 'about:blank'
  ], { stdio: 'ignore' });

  let targets = null;
  for (let i = 0; i < 40 && !targets; i++) {
    await sleep(300);
    try { targets = JSON.parse(await get(`http://127.0.0.1:${CDP}/json`)); } catch (e) {}
  }
  const page = targets.find(t => t.type === 'page');
  const ws = new WebSocket(page.webSocketDebuggerUrl);
  await new Promise(r => ws.addEventListener('open', r));
  let id = 0; const pend = new Map(); const logs = [];
  ws.addEventListener('message', ev => {
    const m = JSON.parse(ev.data);
    if (m.id && pend.has(m.id)) { pend.get(m.id)(m); pend.delete(m.id); }
    if (m.method === 'Runtime.exceptionThrown') logs.push('EXC: ' + JSON.stringify(m.params.exceptionDetails).slice(0, 300));
    if (m.method === 'Runtime.consoleAPICalled' && m.params.type === 'error') logs.push('ERR: ' + m.params.args.map(a => a.value || a.description).join(' ').slice(0, 200));
  });
  const send = (method, params = {}) => new Promise(r => { const i = ++id; pend.set(i, r); ws.send(JSON.stringify({ id: i, method, params })); });
  const evalJS = async expr => {
    const r = await send('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true });
    if (r.result && r.result.exceptionDetails) return { __err: JSON.stringify(r.result.exceptionDetails).slice(0, 300) };
    return r.result.result.value;
  };
  const shot = async name => {
    const r = await send('Page.captureScreenshot', { format: 'png' });
    fs.writeFileSync(path.join(OUT, name), Buffer.from(r.result.data, 'base64'));
  };

  await send('Page.enable'); await send('Runtime.enable');
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 1600, deviceScaleFactor: 2, mobile: false });
  await send('Page.navigate', { url: `http://127.0.0.1:${PORT}/docs.html#doc-petdesign` });
  await sleep(2500);

  let ok = true;
  const check = (name, cond, extra) => { console.log((cond ? 'OK  ' : 'BAD ') + name + (extra ? '  ' + extra : '')); if (!cond) ok = false; };

  // 1. 拆解台渲染出来了
  const has = await evalJS(`!!document.querySelector('.bn')`);
  check('bench rendered', has === true);

  // 2. 舞台里的帧图真的加载成功（自然宽高 > 0），不是裂图
  const imgs = await evalJS(`(function(){
    var a=[].slice.call(document.querySelectorAll('.bn-stage image'));
    return a.map(function(e){ var h=e.getAttribute('href')||''; return {h:h, w:e.getBoundingClientRect().width, h2:e.getBoundingClientRect().height}; });
  })()`);
  check('stage has frames', Array.isArray(imgs) && imgs.length > 0, 'count=' + (imgs ? imgs.length : 0));

  const loaded = await evalJS(`(async function(){
    var urls=[].slice.call(document.querySelectorAll('.bn img')).map(function(i){return i.src;})
      .concat([].slice.call(document.querySelectorAll('.bn-stage image')).map(function(e){
        return new URL(e.getAttribute('href'), location.href).href; }));
    var bad=[];
    for(var i=0;i<urls.length;i++){
      try{ var r=await fetch(urls[i]); if(!r.ok) bad.push(urls[i]+' '+r.status); }
      catch(e){ bad.push(urls[i]+' '+e.message); }
    }
    return {n:urls.length, bad:bad};
  })()`);
  check('all bench assets load', loaded && loaded.bad && loaded.bad.length === 0, loaded ? `n=${loaded.n} bad=${JSON.stringify(loaded.bad).slice(0,200)}` : '');

  await shot('01-idle-whale.png');

  // 3. 拍序条：点第 2 拍，舞台应只剩一帧且标尺出现
  await evalJS(`document.querySelector('[data-bn-step="1"]').click()`);
  await sleep(500);
  const afterStep = await evalJS(`(function(){
    var fr=[].slice.call(document.querySelectorAll('.bn-stage .bn-frame'));
    return {n:fr.length, ruler:!!document.querySelector('.bn-ruler'), spec:document.querySelector('.bn-spec').textContent.slice(0,80)};
  })()`);
  check('step click isolates one frame', afterStep.n === 1, 'frames=' + afterStep.n);
  check('ruler appears on step', afterStep.ruler === true, afterStep.spec);
  await shot('02-step2-ruler.png');

  // 4. 图层开关：关掉容器框，.bn-box 应消失
  await evalJS(`document.querySelector('[data-bn-layer="box"]').click()`);
  await sleep(300);
  const boxOff = await evalJS(`!document.querySelector('.bn-box')`);
  check('layer toggle removes box', boxOff === true);
  // 母版叠层：打开后应出现 .bn-master
  await evalJS(`document.querySelector('[data-bn-layer="master"]').click()`);
  await sleep(300);
  const master = await evalJS(`!!document.querySelector('.bn-master')`);
  check('master layer shows overlay', master === true);
  await shot('03-master-overlay.png');
  // 复原
  await evalJS(`document.querySelector('[data-bn-layer="box"]').click()`);
  await evalJS(`document.querySelector('[data-bn-layer="master"]').click()`);
  await sleep(300);

  // 5. 形态切换：切一形态，舞台帧应换成 fish-*
  await evalJS(`document.querySelector('[data-bn-form="fish"]').click()`);
  await sleep(600);
  const fishFrames = await evalJS(`[].slice.call(document.querySelectorAll('.bn-stage .bn-frame')).map(function(e){return e.getAttribute('href');})`);
  check('form switch to fish', Array.isArray(fishFrames) && fishFrames.length > 0 && fishFrames.every(h => /fish-/.test(h)), JSON.stringify(fishFrames).slice(0, 160));
  await shot('04-fish-idle.png');

  // 6. 动作切换：切唤醒，应有 5 帧
  await evalJS(`document.querySelector('[data-bn-act="wake"]').click()`);
  await sleep(600);
  const wakeN = await evalJS(`document.querySelectorAll('.bn-stage .bn-frame').length`);
  check('wake act has 5 frames', wakeN === 5, 'n=' + wakeN);
  await shot('05-fish-wake.png');

  // 7. 弃用帧：切回二形态待机，应有两张 reject 图
  await evalJS(`document.querySelector('[data-bn-form="whale"]').click()`);
  await sleep(400);
  await evalJS(`document.querySelector('[data-bn-act="idle"]').click()`);
  await sleep(600);
  const rej = await evalJS(`[].slice.call(document.querySelectorAll('.bn-rej img')).map(function(i){return i.src.split('/').pop();})`);
  check('rejected frames shown', Array.isArray(rej) && rej.length === 2, JSON.stringify(rej));
  await shot('06-rejects.png');

  // 8. 播放：三拍应逐帧推进，结束后回到全帧
  await evalJS(`document.querySelector('[data-bn-play]').click()`);
  await sleep(700);
  const playing = await evalJS(`document.querySelectorAll('.bn-stage .bn-frame').length`);
  check('play isolates a frame', playing === 1, 'n=' + playing);
  await sleep(6000);
  const afterPlay = await evalJS(`document.querySelectorAll('.bn-stage .bn-frame').length`);
  check('play returns to all frames', afterPlay === 3, 'n=' + afterPlay);

  // 9. 表情八格：点第 4 格，大圆应换背景位置
  const before = await evalJS(`getComputedStyle(document.querySelector('.bn-facebig')).backgroundPosition`);
  await evalJS(`document.querySelector('[data-bn-face="error"]').click()`);
  await sleep(300);
  const after = await evalJS(`getComputedStyle(document.querySelector('.bn-facebig')).backgroundPosition`);
  check('face switch changes sprite position', before !== after, `${before} -> ${after}`);
  await shot('07-faces.png');

  // 10. 时间轴两层都在
  const tl = await evalJS(`(function(){ return {js:!!document.querySelector('.bn-tl-js i'), css:!!document.querySelector('.bn-tl-css i'), lab:document.querySelector('.bn-tl-lab').textContent}; })()`);
  check('timeline has both layers', tl.js && tl.css, tl.lab);

  // 11. 暗色主题下也不裂
  await evalJS(`document.getElementById('theme').click()`);
  await sleep(500);
  await shot('08-dark.png');

  // 12. 窄屏
  await send('Emulation.setDeviceMetricsOverride', { width: 390, height: 1400, deviceScaleFactor: 2, mobile: true });
  await sleep(600);
  await shot('09-mobile.png');

  if (logs.length) { console.log('--- console errors ---'); logs.slice(0, 8).forEach(l => console.log(l)); ok = false; }
  else console.log('OK   no console errors');

  console.log(ok ? '\nALL PASS' : '\nFAILURES PRESENT');
  ws.close(); chrome.kill(); srv.close();
  process.exit(ok ? 0 : 1);
}
main().catch(e => { console.error('FATAL', e); process.exit(2); });
