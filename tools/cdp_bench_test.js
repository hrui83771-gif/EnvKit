// 拆解台真实渲染探针：直接开 web/docs.html（静态产物），验结构 + 交互 + 截图。
// 判据全部落在用户能看见的东西上：并排画板真的一张一帧、标注字号真的读得出来、
// 一形态表情真的在、弃用帧真的没被灰掉。改坏必红——旧版「全部帧 28% 叠一张画板」
// 就是被第 4、5 条抓到的。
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
  // 按元素裁剪截图：整页视口截图只能拍到折叠线以上，弃用帧区在下面，
  // 上一版 06-rejects.png 和 01 字节完全相同——判据全绿，视觉零覆盖。
  const shotEl = async (sel, name) => {
    const box = await evalJS(`(function(){
      var e=document.querySelector(${JSON.stringify(sel)}); if(!e) return null;
      e.scrollIntoView({block:'center',behavior:'instant'});
      var q=e.getBoundingClientRect();
      return {x:q.left+window.scrollX, y:q.top+window.scrollY, w:q.width, h:q.height};
    })()`);
    if (!box || box.w < 1 || box.h < 1) return false;
    const r = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true,
      clip: { x: box.x, y: box.y, width: box.w, height: box.h, scale: 1 } });
    fs.writeFileSync(path.join(OUT, name), Buffer.from(r.result.data, 'base64'));
    return true;
  };

  await send('Page.enable'); await send('Runtime.enable');
  await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 1600, deviceScaleFactor: 2, mobile: false });
  // CDP 假绿①：同 URL 只改 hash 是 same-document，脚本不重跑 → 先 about:blank
  await send('Page.navigate', { url: 'about:blank' });
  await sleep(300);
  await send('Page.navigate', { url: `http://127.0.0.1:${PORT}/docs.html#doc-petdesign` });
  await sleep(2500);

  let ok = true;
  const check = (name, cond, extra) => { console.log((cond ? 'OK  ' : 'BAD ') + name + (extra ? '  ' + extra : '')); if (!cond) ok = false; };

  // 1. 展板渲染 + 五个分区
  check('bench rendered', (await evalJS(`!!document.querySelector('.bn')`)) === true);
  const secs = await evalJS(`[].slice.call(document.querySelectorAll('.bn .bn-sec .bn-h b')).map(function(e){return e.textContent;})`);
  check('five numbered sections', Array.isArray(secs) && secs.length === 5, JSON.stringify(secs));

  // 2. 并排画板：默认待机 3 帧 → 3 张画板，每张恰好一帧
  const sheet = await evalJS(`(function(){
    var b=[].slice.call(document.querySelectorAll('.bn .bn-board'));
    return {boards:b.length, per:b.map(function(x){return x.querySelectorAll('svg .bn-frame').length;}),
            cv:b.map(function(x){var r=x.querySelector('.bn-cv').getBoundingClientRect();return [Math.round(r.width),Math.round(r.height)];})};
  })()`);
  check('contact sheet: one board per frame', sheet.boards === 3 && sheet.per.every(n => n === 1), JSON.stringify(sheet.per));
  check('artboards are 1:1 (140x150)', sheet.cv.every(c => c[0] === 140 && c[1] === 150), JSON.stringify(sheet.cv));

  // 2b. 源图对照在并排视图下也必须有可见效果。这层默认开着，如果它只在聚焦
  //     面板生效，用户在并排视图点它就毫无反应——会以为开关坏了。
  const srcOn = await evalJS(`document.querySelectorAll('.bn-sheet .bn-cs').length`);
  check('source layer visible in contact sheet', srcOn === sheet.boards, 'n=' + srcOn);
  await evalJS(`document.querySelector('[data-bn-layer="src"]').click()`);
  await sleep(300);
  const srcOff = await evalJS(`document.querySelectorAll('.bn-sheet .bn-cs').length`);
  check('source layer toggle changes contact sheet', srcOff === 0, 'n=' + srcOff);
  await evalJS(`document.querySelector('[data-bn-layer="src"]').click()`);
  await sleep(300);

  // 3. 灰蒙蒙门禁：任何帧图都不得半透明
  const op = await evalJS(`[].slice.call(document.querySelectorAll('.bn .bn-frame')).map(function(e){return +getComputedStyle(e).opacity;})`);
  check('no translucent frames', op.length > 0 && op.every(v => v > 0.99), JSON.stringify(op));

  // 4. 标注字号读得出来（SVG 里 3.4 单位的字只有 6.8px，必须 >=9px）
  const fs2 = await evalJS(`[].slice.call(document.querySelectorAll('.bn .bn-cv .bn-d')).map(function(e){return parseFloat(getComputedStyle(e).fontSize);})`);
  check('annotations readable (>=9px)', fs2.length > 0 && fs2.every(v => v >= 9), JSON.stringify(fs2));

  // 4b. 标注必须落在画板内部：head/foot 线的 y 正好是 0 和 150，
  //     按线位置往外摆就会压到 caption 上（第二版踩过）。
  const spill = await evalJS(`(function(){
    var bad=[];
    [].slice.call(document.querySelectorAll('.bn .bn-cv')).forEach(function(cv){
      var r=cv.getBoundingClientRect();
      [].slice.call(cv.querySelectorAll('.bn-d')).forEach(function(d){
        var q=d.getBoundingClientRect();
        if(q.left < r.left-1 || q.right > r.right+1 || q.top < r.top-1 || q.bottom > r.bottom+1)
          bad.push(d.className+':'+d.textContent);
      });
    });
    return bad;
  })()`);
  check('annotations stay inside artboard', Array.isArray(spill) && spill.length === 0, JSON.stringify(spill).slice(0, 200));

  // 5. 资源全加载
  const loaded = await evalJS(`(async function(){
    var urls=[].slice.call(document.querySelectorAll('.bn img')).map(function(i){return i.src;})
      .concat([].slice.call(document.querySelectorAll('.bn svg image')).map(function(e){
        return new URL(e.getAttribute('href'), location.href).href; }));
    var bad=[];
    for(var i=0;i<urls.length;i++){
      try{ var r=await fetch(urls[i]); if(!r.ok) bad.push(urls[i]+' '+r.status); }
      catch(e){ bad.push(urls[i]+' '+e.message); }
    }
    return {n:urls.length, bad:bad};
  })()`);
  check('all bench assets load', loaded && loaded.bad && loaded.bad.length === 0, loaded ? `n=${loaded.n} bad=${JSON.stringify(loaded.bad).slice(0,200)}` : '');

  await shot('01-idle-whale-sheet.png');

  // 6. 点画板 → 聚焦单帧出现，母版/慢摆只在这里
  check('no focus panel before click', (await evalJS(`!document.querySelector('.bn-fcv')`)) === true);
  await evalJS(`document.querySelector('[data-bn-step="1"]').click()`);
  await sleep(500);
  const focus = await evalJS(`(function(){
    var f=document.querySelector('.bn-fcv');
    return {on:!!f, frames:f?f.querySelectorAll('svg .bn-frame').length:0,
            read:document.querySelector('.bn-read')?document.querySelector('.bn-read').textContent.slice(0,60):''};
  })()`);
  check('board click opens focus panel', focus.on === true && focus.frames === 1, JSON.stringify(focus));
  await shot('02-focus-step2.png');

  // 7. 图层：关容器框 → .bn-box 消失；开母版 → 聚焦画板出现 .bn-master
  await evalJS(`document.querySelector('[data-bn-layer="box"]').click()`);
  await sleep(300);
  check('layer toggle removes box', (await evalJS(`!document.querySelector('.bn-box')`)) === true);
  await evalJS(`document.querySelector('[data-bn-layer="master"]').click()`);
  await sleep(300);
  const master = await evalJS(`(function(){
    var m=document.querySelector('.bn-master');
    return {on:!!m, op:m?+getComputedStyle(m).opacity:0, sat:m?getComputedStyle(m).filter:'none'};
  })()`);
  check('master overlay is not greyed out', master.on === true && master.op >= 0.45 && !/saturate/.test(master.sat), JSON.stringify(master));
  // 母版只许出现在聚焦画板：并排小画板也垫母版会各叠出一个半透明人形，
  // 就是上一版「多帧 28% 叠一张画板」的灰雾换个形式回来。
  const leak = await evalJS(`document.querySelectorAll('.bn-sheet .bn-master').length`);
  check('master never leaks into contact sheet', leak === 0, 'sheet masters=' + leak);
  await shot('03-master-overlay.png');
  await evalJS(`document.querySelector('[data-bn-layer="box"]').click()`);
  await evalJS(`document.querySelector('[data-bn-layer="master"]').click()`);
  await sleep(300);

  // 8. 形态切换：切一形态，并排画板帧全变 fish-*
  //    只查 .bn-sheet：形态卡片的缩略图也是 .bn-frame，但它是母版、跟当前形态无关，
  //    混进来会把这条判据变成「永远红」。
  await evalJS(`document.querySelector('[data-bn-form="fish"]').click()`);
  await sleep(600);
  const fishFrames = await evalJS(`[].slice.call(document.querySelectorAll('.bn .bn-sheet .bn-frame')).map(function(e){return e.getAttribute('href');})`);
  check('form switch to fish', Array.isArray(fishFrames) && fishFrames.length > 0 && fishFrames.every(h => /fish-/.test(h)), JSON.stringify(fishFrames).slice(0, 160));
  // 形态卡片缩略图：两形态各一张，且二形态立绘（210 高）真的被 150 画板裁掉
  const thumbs = await evalJS(`(function(){
    return [].slice.call(document.querySelectorAll('.bn-fcard')).map(function(c){
      var s=c.querySelector('.bn-fpic svg'); if(!s) return null;
      var im=s.querySelector('image'); var cv=c.querySelector('.bn-fpic').getBoundingClientRect();
      return {src:im?im.getAttribute('href'):'', h:im?+im.getAttribute('height'):0, box:Math.round(cv.height)};
    });
  })()`);
  check('form cards render real artboard thumbs',
    thumbs.length === 2 && thumbs.every(t => t && /fish-happy|whale-front/.test(t.src)),
    JSON.stringify(thumbs));
  check('form II thumb is clipped by its artboard',
    thumbs[1] && thumbs[1].h > thumbs[1].box / 90 * 150 - 1, JSON.stringify(thumbs[1]));
  await shot('04-fish-idle-sheet.png');

  // 9. 动作切换：唤醒 6 帧 → 6 张画板（v5.1 在「起身」与「伸懒腰」之间加了「半睁迷糊」）
  await evalJS(`document.querySelector('[data-bn-act="wake"]').click()`);
  await sleep(600);
  const wakeN = await evalJS(`document.querySelectorAll('.bn .bn-board').length`);
  check('wake act has 6 boards', wakeN === 6, 'n=' + wakeN);
  await shot('05-fish-wake-sheet.png');

  // 10. 新增动作组：drag / sleep 两形态各 1 帧
  const ds = await evalJS(`(async function(){
    var out={};
    for(var a of ['drag','sleep','doze','read']){
      document.querySelector('[data-bn-act="'+a+'"]').click();
      await new Promise(function(r){setTimeout(r,400);});
      var b=[].slice.call(document.querySelectorAll('.bn .bn-board'));
      out[a]={boards:b.length, src:b.map(function(x){var i=x.querySelector('svg .bn-frame');return i?i.getAttribute('href'):'';})};
    }
    return out;
  })()`);
  check('drag act exists for both forms', ds.drag && ds.drag.boards === 1 && /fish-drag/.test(ds.drag.src[0] || ''), JSON.stringify(ds.drag));
  check('sleep act exists for both forms', ds.sleep && ds.sleep.boards === 1 && /fish-sleep/.test(ds.sleep.src[0] || ''), JSON.stringify(ds.sleep));
  // 入睡两拍必须换成新素材：只判板数会漏掉「板还在但图退回 sleep」这种情况
  check('doze act has yawn then slump',
    ds.doze && ds.doze.boards === 2 && /fish-yawn/.test(ds.doze.src[0] || '') && /fish-dozesit/.test(ds.doze.src[1] || ''),
    JSON.stringify(ds.doze));
  check('read act has read then flip',
    ds.read && ds.read.boards === 2 && /fish-read/.test(ds.read.src[0] || '') && /fish-flip/.test(ds.read.src[1] || ''),
    JSON.stringify(ds.read));

  // 11. 弃用帧：切回二形态待机，两张都在，且没被灰度
  await evalJS(`document.querySelector('[data-bn-form="whale"]').click()`);
  await sleep(400);
  await evalJS(`document.querySelector('[data-bn-act="idle"]').click()`);
  await sleep(600);
  const rej = await evalJS(`[].slice.call(document.querySelectorAll('.bn-rej img')).map(function(i){
    return {src:i.src.split('/').pop(), filter:getComputedStyle(i).filter}; })`);
  check('rejected frames shown', Array.isArray(rej) && rej.length === 2, JSON.stringify(rej.map(r => r.src)));
  check('rejected frames keep colour', rej.every(r => !/grayscale/.test(r.filter)), JSON.stringify(rej.map(r => r.filter)));
  const rejShot = await shotEl('.bn-rej', '06-rejects.png');
  check('rejected section captured', rejShot === true);
  // 独立事实判据：滚完之后这一区必须真的落在视口里。只靠「字节不同」太窄——
  // 页面状态一变字节就不同，判据照样绿，但拍到的可能还是别的区。
  const rejVis = await evalJS(`(function(){
    var e=document.querySelector('.bn-rej'); if(!e) return null;
    e.scrollIntoView({block:'center',behavior:'instant'});
    var q=e.getBoundingClientRect();
    return {top:Math.round(q.top), bottom:Math.round(q.bottom), vh:window.innerHeight};
  })()`);
  check('rejected section inside viewport after scroll',
    !!rejVis && rejVis.top >= 0 && rejVis.bottom <= rejVis.vh, JSON.stringify(rejVis));
  // 上一版这两张图字节完全相同（都拍到了页面顶部），判据却全绿。
  // 字节相同 = 拍的不是这一区，必须红。
  const same = fs.readFileSync(path.join(OUT, '01-idle-whale-sheet.png'))
    .equals(fs.readFileSync(path.join(OUT, '06-rejects.png')));
  check('rejects shot differs from sheet shot', same === false, same ? 'IDENTICAL BYTES' : '');

  // 12. 播放：逐帧推进（聚焦画板跟着换），结束后回到并排
  await evalJS(`document.querySelector('[data-bn-play]').click()`);
  await sleep(700);
  const playing = await evalJS(`(function(){var f=document.querySelector('.bn-fcv');return f?f.querySelectorAll('svg .bn-frame').length:0;})()`);
  check('play drives focus panel', playing === 1, 'n=' + playing);
  await sleep(6000);
  const afterPlay = await evalJS(`(function(){return {boards:document.querySelectorAll('.bn .bn-board').length, focus:!!document.querySelector('.bn-fcv')};})()`);
  check('play returns to contact sheet', afterPlay.boards === 3 && afterPlay.focus === false, JSON.stringify(afterPlay));

  // 13. 表情：一形态整身八格 + 二形态头像八格，逐行对照
  const faces = await evalJS(`(function(){
    var fish=[].slice.call(document.querySelectorAll('.bn-fc.fish i')).map(function(e){return getComputedStyle(e).backgroundImage;});
    var whale=[].slice.call(document.querySelectorAll('.bn-fc.whale i')).map(function(e){return getComputedStyle(e).backgroundImage;});
    var diff=document.querySelectorAll('.bn-fi.diff').length;
    return {fish:fish.length, whale:whale.length, fishSrc:fish[0]||'', whaleSrc:whale[0]||'', diff:diff};
  })()`);
  check('form I has 8 body expressions', faces.fish === 8 && /fish-frames\.webp/.test(faces.fishSrc), JSON.stringify(faces).slice(0, 200));
  check('form II has 8 avatar expressions', faces.whale === 8 && /whale-face-8\.webp/.test(faces.whaleSrc), JSON.stringify(faces).slice(0, 200));
  // 两套 sprite 索引只有 idle 相同（fish 0 / whale 0），其余 7 行必须标差异
  check('sprite index mismatch marked', faces.diff === 7, 'diff rows=' + faces.diff);

  // 14. 点表情 → 大图预览真的换格（两形态都换）
  const before = await evalJS(`[].slice.call(document.querySelectorAll('.bn-fbig i')).map(function(e){return getComputedStyle(e).backgroundPosition;})`);
  await evalJS(`document.querySelector('.bn-fc.fish[data-bn-face="error"]').click()`);
  await sleep(400);
  const after = await evalJS(`[].slice.call(document.querySelectorAll('.bn-fbig i')).map(function(e){return getComputedStyle(e).backgroundPosition;})`);
  check('face click moves both previews', before.length === 2 && before[0] !== after[0] && before[1] !== after[1],
    JSON.stringify(before) + ' -> ' + JSON.stringify(after));
  // 14b. 预览必须真的在表格右边。CSS 注释写着「横向并排而不是上下叠」，
  //      但 flex-wrap 一挤就掉到下面，注释和实际不符——这条把它钉住。
  const expr = await evalJS(`(function(){
    var a=document.querySelector('.bn-faces').getBoundingClientRect();
    var b=document.querySelector('.bn-fbig').getBoundingClientRect();
    return {facesW:Math.round(a.width), facesTop:Math.round(a.top), bigW:Math.round(b.width), bigTop:Math.round(b.top)};
  })()`);
  check('expression preview sits beside the table',
    !!expr && expr.bigTop < expr.facesTop + 40, JSON.stringify(expr));

  await shotEl('.bn-expr', '07-faces.png');

  // 15. 整身差分帧：happy / puff 只有一形态有，二形态必须是「无对应帧」空位
  const diffs = await evalJS(`(function(){
    var d=[].slice.call(document.querySelectorAll('.bn-df'));
    return d.map(function(x){return {t:x.querySelector('h4').textContent, img:x.querySelectorAll('img').length, none:x.querySelectorAll('.bn-dfc.none').length};});
  })()`);
  check('whole-body diff frames: form II has none', diffs.length === 2 && diffs.every(d => d.img === 1 && d.none === 1), JSON.stringify(diffs));

  // 16. 时间轴两层都在
  const tl = await evalJS(`(function(){ return {js:!!document.querySelector('.bn-tl-js i'), css:!!document.querySelector('.bn-tl-css i'), lab:document.querySelector('.bn-tl-lab').textContent}; })()`);
  check('timeline has both layers', tl.js && tl.css, tl.lab);

  // 17. 暗色（先滚回展板顶部：上面 shotEl 把页面滚到了表情区）
  await evalJS(`document.querySelector('.bn').scrollIntoView({block:'start',behavior:'instant'})`);
  await sleep(200);
  await evalJS(`document.getElementById('theme').click()`);
  await sleep(500);
  await shot('08-dark.png');

  // 18. 窄屏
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
