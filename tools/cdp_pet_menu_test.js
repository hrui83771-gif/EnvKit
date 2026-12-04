// CDP 回归（菜单 v4）：桌宠右键控制菜单——分组 / 图标 / 外观控件已迁到面板。
//
// 这条测试守的不是"看起来好看"，而是几个可验证的事实：
//   1) 四组之间的分隔线真的存在（标题取消后这就是唯一的分组表达）；
//   2) 每项 Lucide 图标真的注入了 DOM（ekIconFill 跑过），且**文字没被抹掉**
//      —— 旧代码 b.textContent=... 会把整个按钮内容覆盖，是 v3.9 修的真实缺陷；
//   3) 形态 / 大小 / 行为 / 穿透已整体搬进「大肥鱼」面板的外观页：三选一高亮
//      必须与真实状态同向，点另一项后状态整体迁移并写进 localStorage。
//
// 历史：本文件早期版本断言菜单里有 15 项、有 .pet-ctx-h 小标题、
// data-seg-item="mode" 三项、data-act="passthrough"。菜单重做后这些全搬走了，
// 旧选择器拿到 0 项、b.click() 抛 null，后面所有断言都跑不到 ——
// 看起来像"页面坏了"，实际是测试没跟着实现走。现已对齐到新家。
//
// 断言全部落在 DOM 事实与真实 localStorage 写入上，不看气泡措辞。
// 用法：node tools/cdp_pet_menu_test.js [--mut=no-icons|--mut=no-text|--mut=no-sep]
// 隔离：独立端口 18821 + ENVKIT_INSTANCE_TAG + 独立数据目录。
const { spawn } = require('child_process');
const fs = require('fs');
const http = require('http');
const path = require('path');

const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe';
const REPO = path.resolve(__dirname, '..');
const PORT = 18821;
const URL_ = 'http://127.0.0.1:' + PORT + '/';
const DBG = 9361;
const EXE = process.env.ENVKIT_EXE || path.join(REPO, 'tools', '_petmenu', 'EnvKit_menu.exe');
const DIR = path.dirname(EXE);
const MUT = process.argv.find(a => a.startsWith('--mut=')) || '--mut=none';

function getJSON(url) {
  return new Promise((res, rej) => {
    http.get(url, r => { let d = ''; r.on('data', c => d += c); r.on('end', () => { try { res(JSON.parse(d)); } catch (e) { res(d); } }); }).on('error', rej);
  });
}
function sleep(ms) { return new Promise(r => setTimeout(r, ms)); }

function seed() {
  fs.mkdirSync(DIR, { recursive: true });
  // 每轮强制覆盖 exe：embed 在二进制里，只在"不存在时复制"会让旧副本
  // 一直被测下去（本轮实测踩坑：重建了根 exe，副本还是上一版，假红 3 轮）。
  fs.copyFileSync(path.join(REPO, 'EnvKit.exe'), EXE);
  fs.writeFileSync(path.join(DIR, 'config.json'), JSON.stringify({
    dev: { server_port: PORT },
    missions: { enabled: false, inbound_hook: false, briefing_at: 'off' },
  }, null, 2), 'utf8');
}

(async () => {
  seed();
  const env = Object.assign({}, process.env, { ENVKIT_INSTANCE_TAG: 'petmenu' });
  const envkit = spawn(EXE, [], { cwd: DIR, env: env, stdio: 'ignore', detached: false });

  let ready = false;
  for (let i = 0; i < 60; i++) {
    try { await getJSON(URL_); ready = true; break; } catch (e) { await sleep(500); }
  }
  console.log('envkit ready:', ready, '(' + URL_ + ')');
  if (!ready) { envkit.kill(); process.exit(1); }

  const chrome = spawn(CHROME, [
    '--headless=new', '--disable-gpu', '--no-proxy-server', '--disable-extensions',
    '--remote-debugging-port=' + DBG, '--user-data-dir=' + path.join(REPO, 'tools', '_cdptmp_petmenu'),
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
    if (!targets || !Array.isArray(targets)) throw new Error('cdp targets unavailable');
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
    const evalJS = async (expr) => {
      const r = await send('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true });
      if (r.result && r.result.exceptionDetails) throw new Error('页面异常：' + JSON.stringify(r.result.exceptionDetails));
      return r.result && r.result.result ? r.result.result.value : undefined;
    };

    await send('Runtime.enable', {});
    await send('Page.enable', {});
    await send('Page.navigate', { url: URL_ });
    await sleep(4000);

    // 变异：数据层拦截——把图标 SVG 抹掉 / 把按钮文字写空 / 把组间分隔线去掉。
    // 故意放在页面加载后、断言前，红的是界面渲染断言而非提前 fatal。
    if (MUT === '--mut=no-icons') {
      await evalJS(`document.querySelectorAll('#pet-ctx .ek svg').forEach(function(s){ s.remove(); }); true`);
    }
    if (MUT === '--mut=no-text') {
      // 复现 v3.9 那个缺陷：整段 textContent 赋值会把图标 span 一起抹掉
      await evalJS(`(function(){ var b=document.querySelector('#pet-ctx [data-act="say"]'); b.textContent=''; return true; })()`);
    }
    if (MUT === '--mut=no-sep') {
      await evalJS(`document.querySelectorAll('#pet-ctx .pet-ctx-grp').forEach(function(g){ g.style.borderTopWidth='0px'; }); true`);
    }

    // ---- 1) 四组小标题齐全（分组是重做的骨架）----
    // 标题文本会被 i18n 按浏览器语言替换（动作→Action），所以不断言字面中文；
    // 断言「四组 + 每组一个标题 + 标题带图标」，这些是语言无关的 DOM 事实。
    console.log('分组结构：');
    /* 旧版每组还有一个 .pet-ctx-h 小标题，菜单重做后标题取消了，分组靠
       `.pet-ctx-grp+.pet-ctx-grp{border-top}` 表达。所以这里验的是「视觉上
       真的分开了」，而不是验一个已经不在模板里的小标题元素 —— 原先那两条
       断言（有标题 + 标题无图标）在当前 DOM 下前者必红、后者恒真。 */
    const groups = JSON.parse(await evalJS(`JSON.stringify((function(){
      return Array.from(document.querySelectorAll('#pet-ctx .pet-ctx-grp')).map(function(g){
        return { n: g.querySelectorAll('button').length,
                 sep: getComputedStyle(g).borderTopWidth };
      });
    })())`));
    ok(groups.length === 4, '菜单分成四组（实际 ' + groups.length + '）');
    ok(groups.every(g => g.n > 0), '每组至少一个动作（' + groups.map(g => g.n).join('/') + '）');
    ok(groups[0].sep === '0px' && groups.slice(1).every(g => parseFloat(g.sep) >= 1),
      '组间有分隔线、首组没有（' + groups.map(g => g.sep).join(',') + '）');

    // ---- 2) 图标注入：每项按钮都有 SVG，且 data-ek-icon 占位已被消费 ----
    console.log('图标注入：');
    const ico = JSON.parse(await evalJS(`JSON.stringify((function(){
      var bs = Array.from(document.querySelectorAll('#pet-ctx button'));
      return { total: bs.length,
        withSvg: bs.filter(function(b){ return b.querySelector('.ek svg'); }).length,
        // 图标是 innerHTML 替换占位注入的；写成 b.textContent=… 会把文字一起抹掉。
        // 直接数"有图标但没文字"的项，这才是那条 v3.9 缺陷的直接判据。
        noText: bs.filter(function(b){ return b.textContent.trim().length === 0; }).length,
        leftovers: document.querySelectorAll('#pet-ctx [data-ek-icon]').length };
    })())`));
    // 菜单只放动作项：形态 / 大小 / 行为 / 穿透这些**外观**控件已整体迁到
    // 「大肥鱼」面板的「外观」页（见下文），菜单基线因此是 9，不是旧版的 15。
    // 改这个数之前先确认：不是又把外观控件塞回菜单了。
    ok(ico.total === 9, '菜单保留 9 个动作项（实际 ' + ico.total + '）');
    ok(ico.withSvg === ico.total, '每项都注入了 Lucide SVG（' + ico.withSvg + '/' + ico.total + '）');
    ok(ico.leftovers === 0, 'data-ek-icon 占位已全部消费（残留 ' + ico.leftovers + '）');
    ok(ico.noText === 0, '每项都还有文字，图标注入没把它抹掉（空标签 ' + ico.noText + ' 个）');

    /* ---- 3) 外观控件在面板里，不在菜单里 ----
       旧版本这里断言菜单里的 data-seg-item="mode" 三项 + data-act="passthrough"。
       菜单重做后这两组整体搬进 #rice-panel 的外观页，旧选择器拿到 0 项，
       随后 b.click() 抛 null 异常 —— 后面所有断言都跑不到，看起来像"页面坏了"。
       现在直接验新家：页签能切、三项齐全、当前值有且只有一个、穿透是开关。 */
    console.log('外观控件（面板）：');
    await evalJS(`document.querySelector('#pet-ctx [data-act="panel"]').click(); true`);
    await sleep(600);
    const seg = JSON.parse(await evalJS(`JSON.stringify((function(){
      var tab = document.querySelector('#rice-panel [data-rtab="look"]');
      if(tab) tab.click();
      var pane = document.querySelector('#rice-panel [data-rpane="look"]');
      function vals(sel, attr){
        return Array.from(document.querySelectorAll(sel)).map(function(b){
          return {v:b.getAttribute(attr), on:b.classList.contains('on')};
        });
      }
      var st = (window.ekPet && window.ekPet.state) ? window.ekPet.state() : null;
      return {
        tabOn: !!tab && tab.classList.contains('on'),
        paneShown: !!pane && !pane.hidden,
        modes: vals('#rice-panel [data-rmode]', 'data-rmode'),
        sizes: vals('#rice-panel [data-rsize]', 'data-rsize'),
        hasPass: !!document.getElementById('rice-pass'),
        state: st
      };
    })())`));
    ok(seg.tabOn && seg.paneShown, '点「外观」页签真的切到外观页');
    ok(seg.modes.length === 3, '行为三选一（实际 ' + seg.modes.length + '）');
    // 「有且仅有一个 .on」之外还要跟真实状态同向：只有一个 on 但 on 的不是当前值，
    // 用户看到的仍是错的当前值。
    const onModes = seg.modes.filter(m => m.on).map(m => m.v);
    ok(onModes.length === 1 && seg.state && onModes[0] === seg.state.mode,
      '当前行为有且仅有一项高亮，且与真实状态同向（' + onModes.join(',') + ' / ' + (seg.state && seg.state.mode) + '）');
    ok(seg.sizes.length === 3, '大小三档（实际 ' + seg.sizes.length + '）');
    ok(seg.hasPass, '鼠标穿透是开关（不再占一个菜单项）');

    // 真点击"溜达"：状态必须整体迁移，且写进 localStorage（真实副作用）
    const moved = JSON.parse(await evalJS(`(function(){
      document.querySelector('#rice-panel [data-rmode="wander"]').click();
      var ms = Array.from(document.querySelectorAll('#rice-panel [data-rmode]'));
      return JSON.stringify({
        on: ms.map(function(b){ return b.classList.contains('on'); }),
        mode: localStorage.getItem('ek-pet-mode')
      });
    })()`));
    ok(moved.on.join(',') === 'false,true,false', '点溜达后高亮整体迁移（' + moved.on.join(',') + '）');
    ok(moved.mode === 'wander', '模式写入 localStorage（实际 ' + moved.mode + '）');

    // ---- 4) 穿透开关：状态真的生效，提示气泡必须自己收 ----
    // 穿透后整只鱼不吃鼠标，用户点不掉气泡；所以断言不能只看"出现了"，
    // 必须等到超时后 show-bubble 真的被摘掉。变异：把 sayFor 改回 say(...,true)，
    // 第一条仍绿、第二条必红。
    console.log('穿透开关：');
    const pass = JSON.parse(await evalJS(`(function(){
      var c = document.getElementById('rice-pass');
      var before = c.checked;
      c.click();
      return JSON.stringify({
        before: before, on: c.checked,
        cls: document.getElementById('pet').classList.contains('passthrough'),
        bubble: document.getElementById('pet').classList.contains('show-bubble'),
        txt: document.getElementById('pet-bubble').textContent
      });
    })()`));
    ok(pass.on !== pass.before, '点开关真的翻转（' + pass.before + ' → ' + pass.on + '）');
    ok(pass.cls === pass.on, '穿透类跟着开关同向（passthrough=' + pass.cls + '）');
    ok(pass.bubble && pass.txt.indexOf('穿透') >= 0, '开启时给出穿透提示气泡');
    await sleep(5500);
    const bub1 = await evalJS(`document.getElementById('pet').classList.contains('show-bubble')`);
    ok(bub1 === false, '约 5 秒后气泡自动收起（不再常驻）');
    // 复原：穿透不跨页面生命周期，但测试内部也别留着
    await evalJS(`(function(){ document.getElementById('rice-pass').click(); return true; })()`);
    await sleep(300);

    // ---- 5) 原有分发未破：菜单项一个都不能变成死按钮 ----
    // 列表必须与 index.tpl.html 里的真实 data-act 对得上。旧列表里的
    // drawer / tricks / passthrough 是菜单重做前的项，早就不在菜单里了。
    console.log('动作分发：');
    const acts = JSON.parse(await evalJS(`JSON.stringify(
      Array.from(document.querySelectorAll('#pet-ctx button')).map(function(b){ return b.dataset.act; }))`));
    for (const a of ['panel', 'home', 'hide', 'say', 'weather', 'tone-work', 'tone-play', 'check', 'aierr']) {
      ok(acts.indexOf(a) >= 0, '保留 data-act=' + a);
    }
    // 反例：外观类动作不得回流到菜单 —— 回流就会变成"菜单里点了没反应"
    // （applyPassthrough 之类只认面板，菜单里那半个分支是兼容遗留）。
    const leak = ['mode-still', 'mode-wander', 'mode-follow', 'size-small', 'size-normal', 'size-large', 'passthrough']
      .filter(a => acts.indexOf(a) >= 0);
    ok(leak.length === 0, '外观类动作没有回流到菜单（泄漏 ' + (leak.join(',') || '无') + '）');

    /* ---- 6) 「查看天气」的显隐只认服务端状态，且刷新后不丢 ----
       用户报的是：只有去设置页保存过一次，右键菜单里才会出现「查看天气」，
       过一会又没了。真因是启动那次 GET /api/pet/config 发得太早——它排在
       10-i18n.js 末尾，而统一加 X-EnvKit-Token 的 fetch 包装在 20-shell.js，
       请求先发出去、拿不到令牌 → 401，被 .catch 静默吞掉 → petWeatherOn 恒为 false。
       这里故意把 localStorage 写成 '0'（旧的错误缓存），再刷新：
       只有「真的读到了服务端值」才会显示，缓存说了不算。 */
    console.log('天气菜单项：');
    const wxPost = await evalJS(`fetch('/api/pet/config',{method:'POST',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({weather_enabled:true, weather_city:'合肥'})}).then(r=>r.status)`);
    ok(wxPost === 200, '服务端已开启天气（POST /api/pet/config → ' + wxPost + '）');
    await evalJS(`localStorage.setItem('ek-pet-weather','0'); true`);
    await send('Page.reload', {});
    await sleep(3500);
    const wx1 = JSON.parse(await evalJS(`JSON.stringify((function(){
      var b = document.getElementById('pet-act-weather');
      return { hidden: !!b.hidden, disp: b ? getComputedStyle(b).display : '',
               inMenu: !!document.querySelector('#pet-ctx #pet-act-weather'),
               cached: localStorage.getItem('ek-pet-weather') };
    })())`));
    ok(wx1.inMenu, '「查看天气」是右键菜单里的一项');
    ok(wx1.hidden === false && wx1.disp !== 'none',
      '刷新后菜单项仍在（服务端开着；缓存写的是 0 也不算数）→ ' + JSON.stringify(wx1));
    ok(wx1.cached === '1', '读到服务端值后把 ek-pet-weather 更正为 1');

    /* 反例：服务端关掉 + 重读设置页 → 菜单项必须跟着消失。
       少了 70-settings.js 里那次同步，设置页显示已关闭、右键菜单却还挂着，
       两个入口各说一套。 */
    await evalJS(`fetch('/api/pet/config',{method:'POST',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({weather_enabled:false})})`);
    await evalJS(`(async function(){ await ekSetLoadBase(true); })()`);
    await sleep(600);
    const wx2 = await evalJS(`document.getElementById('pet-act-weather').hidden`);
    ok(wx2 === true, '服务端关闭后重读设置页，菜单项同步收起');
  } catch (e) {
    fails.push('EXCEPTION: ' + e.message);
    console.log('EXCEPTION', e.message);
  } finally {
    if (ws) { try { ws.close(); } catch (e) {} }
    try { chrome.kill(); } catch (e) {}
    try { envkit.kill(); } catch (e) {}
  }

  console.log('\n==== ' + (fails.length ? 'FAIL ' + fails.length : 'ALL PASS') + ' (' + MUT + ') ====');
  process.exit(fails.length ? 1 : 0);
})().catch(e => { console.error('FATAL', e); process.exit(2); });
