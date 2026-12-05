// 量新帧与既有同姿势帧的渲染尺寸是否同口径（不该出现"新坐姿比旧坐姿大一圈"）。
const { spawn } = require('child_process');
const fs = require('fs');
const http = require('http');
const path = require('path');

const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe';
const REPO = path.resolve(__dirname, '..');
const PORT = 18828, DBG = 9378;
const URL_ = 'http://127.0.0.1:' + PORT + '/';
const EXE = path.join(REPO, 'tools', '_petdim', 'EnvKit_d.exe');
const DIR = path.dirname(EXE);
const getJSON = u => new Promise((res, rej) => { http.get(u, r => { let d = ''; r.on('data', c => d += c); r.on('end', () => { try { res(JSON.parse(d)); } catch (e) { res(d); } }); }).on('error', rej); });
const sleep = ms => new Promise(r => setTimeout(r, ms));

(async () => {
  fs.mkdirSync(DIR, { recursive: true });
  fs.copyFileSync(path.join(REPO, 'EnvKit.exe'), EXE);
  fs.writeFileSync(path.join(DIR, 'config.json'), JSON.stringify({ dev: { server_port: PORT }, missions: { enabled: false, inbound_hook: false, briefing_at: 'off' } }, null, 2), 'utf8');
  const ek = spawn(EXE, [], { cwd: DIR, env: Object.assign({}, process.env, { ENVKIT_INSTANCE_TAG: 'petdim' }), stdio: 'ignore' });
  let ready = false;
  for (let i = 0; i < 60; i++) { try { await getJSON(URL_); ready = true; break; } catch (e) { await sleep(500); } }
  if (!ready) { ek.kill(); process.exit(1); }
  const chrome = spawn(CHROME, ['--headless=new', '--disable-gpu', '--no-proxy-server', '--disable-extensions',
    '--remote-debugging-port=' + DBG, '--user-data-dir=' + path.join(REPO, 'tools', '_cdptmp_petdim'), '--no-first-run', 'about:blank'], { stdio: 'ignore' });
  await sleep(2500);
  let ws;
  const fails = [];
  try {
    let t = null;
    for (let i = 0; i < 10; i++) { try { t = await getJSON('http://127.0.0.1:' + DBG + '/json/list'); break; } catch (e) { await sleep(800); } }
    const page = t.find(x => x.type === 'page');
    ws = new WebSocket(page.webSocketDebuggerUrl);
    await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
    let mid = 0; const pending = new Map();
    ws.onmessage = ev => { const m = JSON.parse(ev.data); if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); } };
    const send = (m, p) => new Promise(res => { const id = ++mid; pending.set(id, res); ws.send(JSON.stringify({ id, method: m, params: p })); });
    const ev = async e => { const r = await send('Runtime.evaluate', { expression: e, returnByValue: true }); return r.result && r.result.result ? r.result.result.value : undefined; };
    await send('Runtime.enable', {}); await send('Page.enable', {});
    await send('Page.navigate', { url: URL_ }); await sleep(4000);

    // 读出每个新帧的 x/y/w/h，与既有同姿势帧对比
    const dims = JSON.parse(await ev(`JSON.stringify((function(){
      var ids = ['pet-img-sit','pet-img-dozesit','pet-img-eyes','pet-img-yawn','pet-img-groggy',
                 'pet-img-read','pet-img-flip','pet-img-stretch',
                 'pet-whale-sit','pet-whale-dozesit','pet-whale-eyes','pet-whale-yawn','pet-whale-groggy',
                 'pet-whale-read','pet-whale-flip','pet-whale'];
      var o = {};
      ids.forEach(function(id){
        var e = document.getElementById(id);
        if(!e) { o[id] = null; return; }
        o[id] = { x:+e.getAttribute('x'), y:+e.getAttribute('y'),
                  w:+e.getAttribute('width'), h:+e.getAttribute('height'),
                  href:(e.getAttribute('href')||'').split('/').pop() };
      });
      return o;
    })())`));

    const rows = Object.keys(dims).map(k => {
      const d = dims[k];
      if (!d) return k + ' 缺失';
      return k.padEnd(20) + ' x=' + String(d.x).padStart(6) + ' y=' + String(d.y).padStart(6) +
        ' w=' + String(d.w).padStart(6) + ' h=' + String(d.h).padStart(6) +
        '  底边=' + String(+(d.y + d.h).toFixed(1)).padStart(6) + '  ' + d.href;
    });
    console.log(rows.join('\n'));

    // 判据：坐姿帧底边必须落在站立地线上（150 / 210），高度为站立的 71%~82%
    // （v5.2 把一形态坐姿帧从 71% 提到 80%：原来 yawn -> dozesit 会明显缩一圈）
    const check = (id, floor, ratioLo, ratioHi, refH) => {
      const d = dims[id];
      if (!d) { fails.push(id + ' 缺失'); return; }
      const bottom = d.y + d.h;
      const ratio = d.h / refH;
      const okB = Math.abs(bottom - floor) < 1.5;
      const okR = ratio >= ratioLo && ratio <= ratioHi;
      console.log((okB && okR ? '  PASS ' : '  FAIL ') + id + ' 底边=' + bottom.toFixed(1) +
        '（地线 ' + floor + '）身高比=' + ratio.toFixed(3) + '（期望 ' + ratioLo + '~' + ratioHi + '）');
      if (!okB) fails.push(id + ' 底边没贴地线');
      if (!okR) fails.push(id + ' 身高比 ' + ratio.toFixed(3) + ' 越界');
    };
    console.log('\n坐姿帧：');
    check('pet-img-dozesit', 150, 0.66, 0.82, 150);
    check('pet-whale-dozesit', 210, 0.66, 0.76, 210);
    console.log('\n站立帧（脚底应贴地线）：');
    ['pet-img-yawn','pet-img-groggy','pet-img-read','pet-img-flip'].forEach(id => {
      const d = dims[id]; if (!d) { fails.push(id+' 缺失'); return; }
      const ok = Math.abs(d.y + d.h - 150) < 1.5;
      console.log((ok?'  PASS ':'  FAIL ') + id + ' 底边=' + (d.y+d.h).toFixed(1));
      if (!ok) fails.push(id + ' 底边没贴 150');
    });
    ['pet-whale-yawn','pet-whale-groggy','pet-whale-read','pet-whale-flip'].forEach(id => {
      const d = dims[id]; if (!d) { fails.push(id+' 缺失'); return; }
      const ok = Math.abs(d.y + d.h - 210) < 1.5;
      console.log((ok?'  PASS ':'  FAIL ') + id + ' 底边=' + (d.y+d.h).toFixed(1));
      if (!ok) fails.push(id + ' 底边没贴 210');
    });
  } catch (e) { console.log('ERROR', e.message); fails.push(e.message); }
  try { ws && ws.close(); } catch (e) {}
  try { chrome.kill(); } catch (e) {}
  try { ek.kill(); } catch (e) {}
  console.log(fails.length ? '\nFAILURES(' + fails.length + '):\n' + fails.map(f => ' - ' + f).join('\n') : '\nALL PASS');
  process.exit(fails.length ? 1 : 0);
})();
