// 视觉验收：把入睡三拍、醒来七拍、读书两拍逐个定格截图，拼成对照板。
// 这些帧的真实观感只能靠图看，DOM 探针看不出来"看起来是不是同一个人 / 有没有飘起来"。
const { spawn } = require('child_process');
const fs = require('fs');
const http = require('http');
const path = require('path');

const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe';
const REPO = path.resolve(__dirname, '..');
const PORT = 18827;
const URL_ = 'http://127.0.0.1:' + PORT + '/';
const DBG = 9377;
const OUT = path.join(REPO, '.gotmp', 'petframes');
const EXE = path.join(REPO, 'tools', '_petframes', 'EnvKit_f.exe');
const DIR = path.dirname(EXE);

const getJSON = url => new Promise((res, rej) => {
  http.get(url, r => { let d = ''; r.on('data', c => d += c); r.on('end', () => { try { res(JSON.parse(d)); } catch (e) { res(d); } }); }).on('error', rej);
});
const sleep = ms => new Promise(r => setTimeout(r, ms));

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  fs.mkdirSync(DIR, { recursive: true });
  fs.copyFileSync(path.join(REPO, 'EnvKit.exe'), EXE);
  fs.writeFileSync(path.join(DIR, 'config.json'), JSON.stringify({
    dev: { server_port: PORT }, missions: { enabled: false, inbound_hook: false, briefing_at: 'off' },
  }, null, 2), 'utf8');

  const envkit = spawn(EXE, [], { cwd: DIR, env: Object.assign({}, process.env, { ENVKIT_INSTANCE_TAG: 'petframes' }), stdio: 'ignore' });
  let ready = false;
  for (let i = 0; i < 60; i++) { try { await getJSON(URL_); ready = true; break; } catch (e) { await sleep(500); } }
  if (!ready) { envkit.kill(); process.exit(1); console.log('not ready'); }

  const chrome = spawn(CHROME, ['--headless=new', '--disable-gpu', '--no-proxy-server', '--disable-extensions',
    '--remote-debugging-port=' + DBG, '--user-data-dir=' + path.join(REPO, 'tools', '_cdptmp_petframes'),
    '--window-size=520,420', '--no-first-run', 'about:blank'], { stdio: 'ignore' });
  await sleep(2500);

  let ws = null;
  try {
    let targets = null;
    for (let i = 0; i < 10; i++) { try { targets = await getJSON('http://127.0.0.1:' + DBG + '/json/list'); break; } catch (e) { await sleep(800); } }
    const page = targets.find(t => t.type === 'page');
    ws = new WebSocket(page.webSocketDebuggerUrl);
    await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
    let mid = 0; const pending = new Map();
    ws.onmessage = ev => { const m = JSON.parse(ev.data); if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); } };
    const send = (method, params) => new Promise(res => { const id = ++mid; pending.set(id, res); ws.send(JSON.stringify({ id, method, params })); });
    const evalJS = async expr => {
      const r = await send('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true });
      return r.result && r.result.result ? r.result.result.value : undefined;
    };
    await send('Runtime.enable', {}); await send('Page.enable', {});
    await send('Page.navigate', { url: URL_ });
    await sleep(4000);

    // 放大桌宠，方便看清
    await evalJS(`(function(){ var p=document.getElementById('pet'); p.style.transform='scale(2.2)'; p.style.transformOrigin='bottom right'; return true; })()`);
    await sleep(400);

    const shotPet = async name => {
      const r = await send('Page.captureScreenshot', {
        format: 'png',
        clip: await evalJS(`(function(){ var r=document.getElementById('pet').getBoundingClientRect();
          return JSON.stringify({x:Math.round(r.left-16), y:Math.round(r.top-70), width:Math.round(r.width+32), height:Math.round(r.height+86), scale:1}); })()`).then(v => JSON.parse(v)),
      });
      fs.writeFileSync(path.join(OUT, name), Buffer.from(r.result.data, 'base64'));
    };

    // 强制加类定格截图（等价于真实时序某一拍）
    // 注意：waking-* 拍在真实流程里 data-st 仍是 sleep（finishWake 才回 idle），
    // 所以这里也必须保持 sleep —— 上一版把它改成 idle，站立帧规则回来了，
    // 于是截图里出现"两个她叠在一起"，看起来像实现有 bug，实际是脚本造出来的假象。
    const lock = async (cls, name, stPage) => {
      await evalJS(`(function(){ var p=document.getElementById('pet');
        p.className = p.className.replace(/\\b(drowsy-yawn|drowsy-sit|waking|waking-open|waking-sit|waking-rub|waking-rise|waking-groggy|wake-stretch|idle-read|rd1|rd2|sleep|dozing)\\b/g,'').trim();
        p.dataset.st = ${JSON.stringify(stPage || 'idle')};
        ${cls ? `p.classList.add(${cls.split(' ').map(c => "'" + c + "'").join(',')});` : ''}
        return p.className; })()`);
      await sleep(320);
      await shotPet(name);
    };

    const WAKING_PAGE = 'sleep';   // 唤醒各拍：页面仍处于 sleep 态
    const AWAKE_PAGE = 'idle';     // 站立/读书/坐地：idle 态

    // 一形态：入睡三拍 + 醒来各拍 + 读书两拍
    await evalJS(`(function(){ document.getElementById('pet').dataset.form='fish'; return true; })()`);
    await lock('', '01-fish-idle.png', AWAKE_PAGE);
    await lock('drowsy-yawn', '02-fish-yawn.png', AWAKE_PAGE);
    await lock('drowsy-sit', '03-fish-dozesit.png', AWAKE_PAGE);
    await lock('sleep', '04-fish-sleep.png', WAKING_PAGE);
    await lock('waking-open', '05-fish-open.png', WAKING_PAGE);
    await lock('waking-sit', '06-fish-sit.png', WAKING_PAGE);
    await lock('waking-rub', '07-fish-rub.png', WAKING_PAGE);
    await lock('waking-rise', '08-fish-rise.png', WAKING_PAGE);
    await lock('waking-groggy', '09-fish-groggy.png', AWAKE_PAGE);
    await lock('wake-stretch', '10-fish-stretch.png', AWAKE_PAGE);
    await lock('idle-read rd1', '11-fish-read.png', AWAKE_PAGE);
    await lock('idle-read rd2', '12-fish-flip.png', AWAKE_PAGE);

    // 二形态
    await evalJS(`(function(){ document.getElementById('pet').dataset.form='whale'; return true; })()`);
    await lock('', '13-whale-idle.png', AWAKE_PAGE);
    await lock('drowsy-yawn', '14-whale-yawn.png', AWAKE_PAGE);
    await lock('drowsy-sit', '15-whale-dozesit.png', AWAKE_PAGE);
    await lock('sleep', '16-whale-sleep.png', WAKING_PAGE);
    await lock('waking-open', '17-whale-open.png', WAKING_PAGE);
    await lock('waking-sit', '18-whale-sit.png', WAKING_PAGE);
    await lock('waking-rub', '19-whale-rub.png', WAKING_PAGE);
    await lock('waking-rise', '20-whale-rise.png', WAKING_PAGE);
    await lock('waking-groggy', '21-whale-groggy.png', AWAKE_PAGE);
    await lock('wake-stretch', '22-whale-stretch.png', AWAKE_PAGE);
    await lock('idle-read rd1', '23-whale-read.png', AWAKE_PAGE);
    await lock('idle-read rd2', '24-whale-flip.png', AWAKE_PAGE);

    console.log('shots ->', OUT);
  } catch (e) {
    console.log('ERROR', e.message);
  }
  try { ws && ws.close(); } catch (e) {}
  try { chrome.kill(); } catch (e) {}
  try { envkit.kill(); } catch (e) {}
  process.exit(0);
})();
