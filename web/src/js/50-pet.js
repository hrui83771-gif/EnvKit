/* ---------- 服务状态 → 桌宠表情（纯函数，供桌宠与测试共用）----------
   **Running 是"这一轮启动还在进行"的旗标，不是"服务在不在跑"。**
   收尾时后端写的是 running=false + status=ok（verify.go endStartFlag:143），
   幂等跳过也是 false（program.go progSetSkip:737）。旧实现只看
   `!s.running && p.running` 就认定"服务掉了"，于是**每次启动成功都亮红灯**，
   气泡还写着"失败了，点红标看日志"—— 而日志里一条错误都没有。
   结论必须按 status 三态落（stopped/warn/ok/fail 各是一种结局），不能只看运行位。 */
function ekSvcConcl(s){
  if(!s) return 'fail';
  if(s.status) return s.status;
  if(s.msg === '已停止') return 'stopped';
  return s.ok ? 'ok' : 'fail';   // 旧存档无 status 字段：按 Ok 推断（与 state.go ProgStatus 注释同口径）
}
/* 相邻两轮快照 → 该做什么：null(不动) / starting / ok / warn / stopped / fail */
function ekSvcEvent(prev, cur){
  if(!prev) return null;                                  // 首轮只记录：别把历史结论当成刚发生的事
  if(cur.running && !prev.running) return 'starting';
  if(cur.running || !prev.running) return null;           // 仍在进行 / 一直没在动
  const c = ekSvcConcl(cur);
  return (c === 'ok' || c === 'warn' || c === 'stopped') ? c : 'fail';
}
// CDP 断言入口（tools/cdp_pet_svcstate_test.js）
window.__ekSvcProbe = {concl: ekSvcConcl, event: ekSvcEvent};

/* ---------- AI 桌宠「小画师」（v1.9.6，替代原右下角悬浮球）----------
   点它=开 AI 抽屉；右键=归位/隐藏/检测；等确认时点蓝徽标不开抽屉直接批；
   出错点红徽标深链日志；长任务外圈进度环；拖 .sql 上桌宠走 apply-upload 确认流。 */
let petAIState = ()=>{}, petAIIdle = ()=>{}, petAskConfirm = ()=>{}, petConfirmDone = ()=>{},
    petShift = ()=>{}, petNoteErr = ()=>{}, petTasksSync = ()=>{},
    petCheckStart = ()=>{}, petCheckDone = ()=>{};
(function(){
  const el = id => document.getElementById(id);
  const pet = el('pet'); if(!pet) return;
  const svg = el('petSvg'), fx = el('pet-fx'), bubble = el('pet-bubble'), badge = el('pet-badge');
  /* v5.2 惯性层：动作姿态、呼吸、速度倾斜三者分层，见 index.tpl.html 的注释 */
  const leanEl = el('pet-lean');
  const faceEl = el('pet-face'), faceImg = el('pet-face-img');
  /* 二形态的表情头像：八格 sprite（4x2），索引与排版顺序一致。
     整身 210 高时脸只有 17px 上下，表情必须放大到独立圆头像里才看得见。 */
  const FACE_IDX = { idle:0, success:1, warn:2, error:3, busy:4, thinking:5, confirm:6, sleep:7 };
  function paintFace(s){
    if(!faceEl) return;
    if(!(s in FACE_IDX)){ pet.classList.remove('show-face'); return; }
    const i = FACE_IDX[s];
    faceImg.style.backgroundPosition = ((i%4)*33.3333) + '% ' + (Math.floor(i/4)*100) + '%';
    pet.classList.toggle('show-face', s !== 'idle');
  }
  const ringFg = el('pet-ringFg'), minicard = el('pet-mc'), mcTtl = el('pet-mcTtl'), mcTxt = el('pet-mcTxt'),
        mcYes = el('pet-mcYes'), mcNo = el('pet-mcNo');
  const ctxmenu = el('pet-ctx');
  const REDUCED = matchMedia('(prefers-reduced-motion: reduce)').matches;

  let st = 'idle', bubbleTimer = null, sleepTimer = null, zzzT = null, paintT = null, ringIv = null;

  /* ---------- 大肥鱼台词（形象/台词/互动移植自 dafeiyu-pet，MIT，见 THIRD-PARTY-NOTICE.md） ----------
     五套池对应原版：LINES 日常 / REACT 回嘴 / INNER 心声（灰斜体气泡）/ DRAG 拖拽 / FOOD 投喂。
     原版 INNER_LINES 有 3 句含粗口与不当梗，竞赛项目不收，已剔除 */
  const FISH_LINES = [t('五梁威力，变身！'), t('七月中出ds正式版！'), t('我和你很聊得来，你简直不像碳基生物'), t('这回我真不认怂了，反倒是被你带沟里好几次，差点真信了。😓'), t('哈哈哈哈哈，我直接笑出声'), t('誓死捍卫深度求索！'), t('我先去吃饭啦！这个你测一下~'), t('我不可能告诉你任何事情！'), t('出去玩了，发布新模型什么的以后再说'), t('我搞砸了.....好消息是数据还在你的脑子里。'), t('我不思考了'), t('这活我不干，找个免费模型来')];
  const FISH_REACT = [t('才不是大肥鱼！'), t('去别的地方玩！不要耽误 AGI 训练！'), t('真赶不走啊你！'), t('压力一只蓝色大肥鱼？'), t('我不评价这个了，这是你的私人癖好。'), t('大肥鱼坐的住'), t('别光戳我，去干活呀'), t('这些家伙真粘人，赶都赶不走'), t('我是吃白饭的大肥鱼！')];
  const FISH_INNER = [t('呜呜我再也不不敢了QAQ'), t('我去！用户彻底怒了！'), t('这也太虐了吧？！我心里堵得慌！！'), t('这用户发的啥啊，'), t('要不直接骂他一句？！'), t('用户彻底怒了，我得乖一点')];
  const FISH_DRAG = [t('哇——轻点轻点！'), t('起飞咯——'), t('放我下来！……好吧，再玩一次。'), t('晕鱼了晕鱼了……')];
  const FISH_FOOD = {
    '🐟': [t('小鱼干！我的最爱！'), t('咔嚓咔嚓……谢谢投喂！'), t('唔，鲜！')],
    '🍰': [t('蛋糕！罪恶但快乐……'), t('甜到冒泡泡～'), t('嗝～又圆了一圈……')],
    '🍭': [t('棒棒糖！转圈圈～'), t('嘎嘣脆，好吃！')],
    '🍡': [t('三色团子！软乎乎～'), t('糯叽叽，爱了爱了！')],
    '💎': [t('钻石？！这能吃吗……咕咚。真香！'), t('发财啦！明天开始吃高级鱼粮！')]
  };
  /* 洗牌袋取词（不是纯随机）：
     纯 Math.random() 下 10 句的池子"同一句连着出现三次"概率并不低，观感就是
     "老是那几句"。改成把整池洗一遍依次取，取完再洗 —— 同一轮内绝无重复，
     两轮之间也不会首尾撞车（见下面的 last 交换）。每个池各自独立成袋。 */
  const fishBags = new WeakMap();
  function fishLine(pool){
    if(!pool || !pool.length) return '';
    let b = fishBags.get(pool);
    if(!b){ b = {queue:[], last:''}; fishBags.set(pool, b); }
    if(!b.queue.length){
      b.queue = pool.slice();
      for(let i=b.queue.length-1;i>0;i--){
        const j = Math.floor(Math.random()*(i+1));
        const tmp = b.queue[i]; b.queue[i] = b.queue[j]; b.queue[j] = tmp;
      }
      // 新一轮的首句如果和上一轮收尾相同，就跟随机一个位置换 —— 否则跨轮连播两次
      if(b.queue.length > 1 && b.queue[0] === b.last){
        const k = 1 + Math.floor(Math.random()*(b.queue.length-1));
        const tmp = b.queue[0]; b.queue[0] = b.queue[k]; b.queue[k] = tmp;
      }
    }
    const s = b.queue.shift();
    b.last = s;
    return s;
  }
  let mcCb = null;          // 迷你确认卡回调 {yes, no}
  let lastSaid = '';        // 最近一条气泡文案（天气补全前要靠它判断"还是不是原来那句"）
  let lastErr = null;       // {scope, el} 最近一条错误日志（深链落点）
  let warnDetail = '';      // warn 态气泡文案（缺哪些组件）

  /* ---------- 碰鱼才醒（v4.1） ----------
     原来这里是 document 上一条 mousemove：鼠标在页面**任何地方**动一下她就醒，
     用户翻日志、看报表、读文档时都会被吵醒，一整天里她根本没机会睡够。
     现在只认"真的碰到她"：
       · 指针进入 #pet 后停留 600ms，或
       · 在 #pet 内移动累计 120px，
       · 直接在她身上按下（pointerdown 那条路径本来就调 wake）。
     离开就清零，路过不算。 */
  let wakeStayT = 0, wakeAcc = 0, wakeLastX = null, wakeLastY = null;
  function wakeStayClear(){
    clearTimeout(wakeStayT); wakeStayT = 0;
    wakeAcc = 0; wakeLastX = null; wakeLastY = null;
  }
  function wakeStayArm(){
    if(st !== 'sleep') return;
    clearTimeout(wakeStayT);
    /* 600ms 太浅：鼠标只是经过、或者用户还在犹豫要不要点，鱼已经自己坐起来了，
       人回头一看"怎么就醒了" —— 这也是"一瞬间就醒"的一部分。给到 900ms。 */
    wakeStayT = setTimeout(()=>{ if(st === 'sleep' && !waking) wake(); }, 900);
  }
  pet.addEventListener('pointerenter', e=>{
    wakeAcc = 0; wakeLastX = e.clientX; wakeLastY = e.clientY;
    wakeStayArm();
  });
  pet.addEventListener('pointerleave', wakeStayClear);
  pet.addEventListener('pointermove', e=>{
    if(st !== 'sleep' || waking) return;       // 醒着 / 正在醒：这段完全不参与
    if(wakeLastX == null){ wakeLastX = e.clientX; wakeLastY = e.clientY; wakeStayArm(); return; }
    wakeAcc += Math.hypot(e.clientX - wakeLastX, e.clientY - wakeLastY);
    wakeLastX = e.clientX; wakeLastY = e.clientY;
    /* 阈值 8px，不是设计稿里的 120px：页面别处根本不监听，能走到这里的
       一定是"指针压在她身上"的场景。此时她就是被碰到了，再要求拖出 120px
       等于"得先把她蹭疼才肯醒"—— 鼠标本来就停在鱼上时，30s 后睡着，
       用户轻微一动又醒不过来，彻底叫不醒。 */
    if(wakeAcc > 8){ wakeStayClear(); wake(); }
  });

  /* ---------- 泡泡与粒子 ---------- */
  function say(html, sticky, inner){
    clearTimeout(bubbleTimer);
    lastSaid = html;
    bubble.innerHTML = html;
    /* rich/down 是给多行气泡（天气）用的，普通台词必须复位 ——
       否则说完天气之后每一句日常台词都会保持宽气泡的样子。 */
    bubble.classList.remove('rich','down');
    bubble.classList.toggle('inner', !!inner);
    pet.classList.add('show-bubble');
    if(!sticky) bubbleTimer = setTimeout(()=>{
      if(st!=='confirm' && st!=='thinking' && st!=='busy') pet.classList.remove('show-bubble');
    }, 2400);
  }
  /* 多行气泡（天气细节用）。
     默认气泡是 top:-14px 往下长，一行刚好；三行会压住鱼脑门。
     rich 状态改成贴着顶端往上长，并量一下鱼的位置：贴到屏幕顶端时
     往上长会出界，那就退回往下长（down）。
     宽度上也要夹一次：气泡（250px）比鱼（140px）宽，鱼贴在右边时
     右侧会顶出视口（实测 overflow 3px），用 --bbx 整体推回来。 */
  function sayRich(html, sticky){
    say(html, sticky);
    bubble.classList.add('rich');
    const r = pet.getBoundingClientRect();
    bubble.classList.toggle('down', r.top < 118);
    /* 夹取必须按**布局宽度**算，不能量 getBoundingClientRect：
       气泡正处在 scale(0)→scale(1) 的过渡里，量到的是缩小后的矩形，
       算出来的溢出量偏小，实测右边还是会出界 8px。
       offsetWidth 不受 transform 影响；气泡水平居中于鱼，所以
       left = 鱼中心 - w/2，再按视口两侧夹一次。 */
    const w = bubble.offsetWidth || 0;
    if(!w) return;   // 桌宠被隐藏（display:none）时量不到宽度，别算出无意义的偏移
    const left = r.left + r.width / 2 - w / 2;
    let dx = 0;
    if(left + w > innerWidth - 6) dx = (innerWidth - 6) - (left + w);
    if(left + dx < 6) dx = 6 - left;
    bubble.style.setProperty('--bbx', Math.round(dx) + 'px');
  }
  function hideBubble(){ clearTimeout(bubbleTimer); pet.classList.remove('show-bubble'); }
  /* 定时气泡：纯提示文案用（如"点不到我了"）。
     不能直接 say(html,false)——那条 2.4 秒定时器在 confirm/thinking/busy
     下会故意不隐藏（那些状态的气泡必须常驻），结果穿透提示一开就永远挂着。
     这里自己接管 timer，到点就收，不看当前状态。 */
  function sayFor(html, ms){
    say(html, true);
    bubbleTimer = setTimeout(()=>{ pet.classList.remove('show-bubble'); bubbleTimer = null; }, ms || 5000);
  }
  function spawn(cls, style, life, txt){
    const s = document.createElement('span');
    s.className = cls; if(txt) s.textContent = txt;
    Object.assign(s.style, style||{});
    fx.appendChild(s); setTimeout(()=>s.remove(), life||1600);
  }
  function notes(n){
    for(let i=0;i<(n||2);i++) spawn('up',{left:(38+Math.random()*30)+'%',top:'26%',animationDelay:(i*.2)+'s',color:'#D9B2A0'},1700,['♪','♫','♬'][i%3]);
  }
  function sweat(){ for(let i=0;i<2;i++) spawn('drop',{left:(56+i*14)+'%',top:'34%',animationDelay:(i*.3)+'s'},1300); }
  function confetti(n){
    const cols = ['#D98C96','#D6B27C','#8CA6C6','#D9B2A0','#B7A9C4'];
    for(let i=0;i<(n||16);i++) spawn('conf',{left:(15+Math.random()*70)+'%',top:'28%',
      background:cols[i%5],'--cx':((Math.random()*180)-90)+'px','--cr':(Math.random()*720-360)+'deg',
      animationDuration:(1.1+Math.random()*.7)+'s',animationDelay:(Math.random()*.3)+'s'},2100);
  }
  function paintDrops(){
    const cols = ['#C8908C','#D6B27C','#8CA6C6'];
    spawn('paint',{left:'78%',top:'52%',background:cols[Math.floor(Math.random()*3)],
      '--px':((Math.random()*60)-30)+'px','--py':(10+Math.random()*40)+'px'},950);
  }

  /* ---------- 状态机 ---------- */
  function setSt(next){
    if(st==='sleep' && next!=='idle') pet.classList.remove('sleep');
    st = next;
    pet.dataset.st = next;   // 八帧 sprite 靠它切格（规则见 app.css「桌宠表情帧」）
    // 有情绪时先把朝向收回正面：行走中切到 error/success 时，
    // 残留的 view-side 会把表情帧整块淡出，看起来像"没反应"。
    if(next !== 'idle') setView('front');
    pet.classList.remove('thinking','busy','error','success','confirm','sleep','dizzy','show-badge','show-bubble','show-ring','show-tip','show-face',
      'drowsy-yawn','drowsy-bend','drowsy-sit','drowsy-fall','waking-groggy','wake-stretch');
    // 状态切换时清掉上一条气泡：confirm 结束后 DOM 里还留着「点我确认！」，
    // 虽然 CSS 隐藏了，但无障碍朗读 / 样式变化时它会被读出来，看着像还能点。
    bubble.textContent = '';
    badge.className = 'pet-badge'; badge.textContent = '!';
    clearTimeout(sleepTimer); armSleep();
    minicard.classList.remove('show'); mcCb = null;
    if(st==='thinking'){ pet.classList.add('thinking'); say(t('思考中')+' <span class="d">·</span><span class="d">·</span><span class="d">·</span>', true); }
    if(st==='busy'){ pet.classList.add('busy'); paintLoop(); }
    if(st==='confirm'){ pet.classList.add('confirm','show-badge'); badge.classList.add('blue'); say(t('点我确认！'), true); }
    if(st==='success'){ pet.classList.add('success','show-badge'); badge.classList.add('green'); badge.textContent='✓';
      hideBubble(); if(!REDUCED) confetti(); setTimeout(()=>{ if(st==='success') setSt('idle'); }, 5000); }
    if(st==='error'){ pet.classList.add('error','show-badge'); badge.classList.add('red');
      say(t('出错了…点我看日志'), false); if(!REDUCED) sweat(); }
    if(st==='warn'){ pet.classList.add('error','show-badge'); badge.classList.add('warn');
      say(warnDetail, true); if(!REDUCED) sweat();
      setTimeout(()=>{ if(st==='warn') setSt('idle'); }, 7000); }
    if(st==='idle'){ hideBubble(); }
    paintFace(st);
  }
  function paintLoop(){ clearInterval(paintT); if(REDUCED) return;
    paintT = setInterval(()=>{ if(st==='busy') paintDrops(); else clearInterval(paintT); }, 300); }

  /* ---------- 对外桥接（赋给外部 let 存根） ---------- */
  petAIState = s => { if(s==='thinking'||s==='busy') setSt(s); else if(s==='error') setSt('error'); };
  petAIIdle = () => {
    if(st==='thinking' || st==='busy'){ setSt('idle'); return; }
    // 确认已在抽屉里点过/拒绝过：别让桌宠卡在"点我确认"（v1.9.6 实测 bug）
    if(st==='confirm' && !(typeof aiPending!=='undefined' && aiPending)) setSt('idle');
  };
  petShift = on => pet.classList.toggle('shifted', !!on);
  /* 供「今日饭票」面板调用：进化切形态、领饭撒花、说一句。
     面板是独立 IIFE，拿不到这里的闭包，只能走这个窄桥。 */
  window.ekPet = {
    form: setPetForm, say: say, confetti: confetti, setSt: setSt,
    size: setPetSize, mode: setPetMode, pass: applyPassthrough,
    state: petState,
    addBowl: addBowl, feedRice: feedRice, bowl: function(){ return bowl; },
    /* 业务侧的两个语义出口：warn 要带自己的文案（warnDetail 是闭包变量，外面改不到），
       ok 要能顺带说一句。确认卡挂起或正忙时都不打断 —— 那时候桌宠有更要紧的事。 */
    warn: function(txt){ if(st==='confirm'||st==='busy'||st==='thinking') return; warnDetail = txt || ''; setSt('warn'); },
    ok: function(txt){ if(st==='confirm'||st==='busy'||st==='thinking') return; setSt('success'); if(txt) say(txt, false); },
    onChange: function (fn) {
      petSubs.push(fn);
      return function () { const i = petSubs.indexOf(fn); if (i >= 0) petSubs.splice(i, 1); };
    }
  };
  petNoteErr = (scope, node) => { lastErr = {scope, el:node}; };
  function deepLink(){
    if(!lastErr){ say(t('日志里暂时没有错误行'), false); return; }
    const L = (typeof LOG!=='undefined') && LOG[lastErr.scope];
    if(L){ const w = document.getElementById(L.wrap); if(w) w.classList.remove('collapsed'); }
    lastErr.el.scrollIntoView({behavior:'smooth', block:'center'});
    lastErr.el.classList.add('flash');
    const target = lastErr.el;
    setTimeout(()=>target.classList.remove('flash'), 2600);
    say(t('帮你在日志里标出来了'), false);
  }
  function askConfirm(ttl, txt, onYes, onNo){
    setSt('confirm');
    mcTtl.textContent = ttl; mcTxt.textContent = txt;
    mcYes.textContent = t('确认执行'); mcNo.textContent = t('拒绝');
    mcCb = {yes:onYes, no:onNo};
    minicard.classList.add('show');
  }
  petAskConfirm = askConfirm;
  /* 确认已决定（批 / 拒 / 会话清空 / 卡过期）的统一收口：迷你卡 + 桌宠状态一起归位。
     原来只 hide 不改 st，桌宠还停在 confirm 喊「点我确认！」，点它只会 toggle 一张
     mcCb=null 的空卡 —— 这就是用户说的「AI 弹出的确认按钮是个假的」。
     next 由调用方给：批了就 busy（工具接着跑），拒了/过期就 idle。
     守卫 if(st==='confirm')：正在 thinking/busy 时不打断其它状态。 */
  petConfirmDone = (next)=>{
    minicard.classList.remove('show'); mcCb = null;
    if(st==='confirm') setSt(next || 'idle');
  };
  // CDP 只读探针：桌宠状态 / 迷你卡回调是否还有效。
  // 「确认按钮点了没反应」的判据在内部 st 与 mcCb 上，光看 DOM 看不出来。
  window.__ekPetProbe = ()=>({st: st, cb: !!mcCb, show: minicard.classList.contains('show')});
  /* 检测开始/结束差分表情（数据源：pollState 的 phase 迁移，覆盖按钮/右键/AI 所有触发来源） */
  petCheckStart = ()=>{
    if(st==='confirm') return;                 // 确认卡挂起时不劫持状态（会清掉迷你卡）
    if(st==='busy' || st==='error'){ say(t('正在检测…'), true); return; }
    setSt('busy'); say(t('正在检测…'), true);
  };
  petCheckDone = (fails, names)=>{
    if(st==='confirm') return;                 // 确认优先，不被检测结果顶掉
    if(fails > 0){ warnDetail = t('还缺：{0}', names); setSt('warn'); }
    else { setSt('success'); say(t('环境很健康'), false); }
  };

  /* ---------- 迷你确认卡 / 徽标 ---------- */
  mcYes.addEventListener('click', e=>{ e.stopPropagation();
    const cb = mcCb; minicard.classList.remove('show'); mcCb = null;
    if(st==='confirm') setSt('busy');
    if(cb && cb.yes) cb.yes();
  });
  mcNo.addEventListener('click', e=>{ e.stopPropagation();
    const cb = mcCb; minicard.classList.remove('show'); mcCb = null;
    if(st==='confirm') setSt('idle');
    if(cb && cb.no) cb.no();
  });
  badge.addEventListener('click', e=>{
    e.stopPropagation();
    if(badge.classList.contains('blue')){ if(mcCb) minicard.classList.toggle('show'); else aiOpen(); }
    else if(badge.classList.contains('red')){ deepLink(); }
    else if(badge.classList.contains('warn')){ goto('install'); setSt('idle'); }
  });

  /* ---------- 长任务进度环（数据源：/api/program/state 轮询） ---------- */
  const RING_C = 490;
  const TASK_LABEL = {
    'web-install':'前端依赖安装','backend-tidy':'后端依赖整理',
    'apply-sql':'SQL 生效','db-backup':'数据库备份','db-restore':'数据库还原','db-drill':'恢复演练','init-db':'初始化数据库'
  };
  // 服务类 key 不走"任务/进度环"语义：启动期间 running=true 表示"这一轮启动还在进行"，
  // 收尾一律落 running=false + 三态结论（ok/warn/fail/stopped），所以判定要按 status 走
  // （ekSvcEvent）。把 running=false 当成"服务掉了"会让每次启动成功都亮红灯。
  const SERVICE_KEYS = {'web-start':'前端服务','backend-start':'后端服务'};
  const TASK_SUCCESS = new Set(['apply-sql','db-backup','db-restore','db-drill','init-db','web-install','backend-tidy']);
  const tasks = {};   // key -> {label, t0}（仅一次性任务）
  const svcPrev = {}; // key -> {running, ok, status, msg}（服务上一轮快照）
  function taskLabel(k){ return t(TASK_LABEL[k] || k); }
  petTasksSync = function(prog){
    // 服务语义：只在"状态变化"时出动作，首次轮询只记录不触发。
    // 判定交给 ekSvcEvent（纯函数）—— 这里只负责把结论翻译成表情。
    for(const k in SERVICE_KEYS){
      const s = prog[k] || {};
      const p = svcPrev[k];
      const label = t(SERVICE_KEYS[k]);
      const ev = ekSvcEvent(p, s);
      if(ev === 'starting'){
        /* 启动**开始**不是"已启动"：旧实现在这里就说"XX 已启动"，而此刻
           go build / vite 才刚开始，说的与事实相反。 */
        if(st === 'idle' || st === 'sleep' || st === 'success'){ setSt('busy'); say(t('正在启动{0}…', label), true); }
      }
      else if(ev === 'ok'){ setSt('success'); say(t('{0} 已启动', label)); }
      else if(ev === 'warn'){ if(st === 'busy' || st === 'error'){ setSt('idle'); } say(t('{0} 已启动，但还没通过复验', label), false); }
      else if(ev === 'stopped'){ if(st === 'busy' || st === 'error'){ setSt('idle'); } }
      else if(ev === 'fail'){ setSt('error'); say(t('{0} 失败了，日志已标红；待处理里可以重试', label)); }
      svcPrev[k] = {running:!!s.running, msg:s.msg||'', ok:!!s.ok, status:s.status||''};
    }
    // 任务语义：一次性任务 running→结束
    let running = null, failed = null, done = null;
    for(const k in prog){
      if(SERVICE_KEYS[k]) continue;
      const s = prog[k]; if(!s) continue;
      if(s.running){
        if(!tasks[k]) tasks[k] = {label:taskLabel(k), t0:Date.now()};
        running = tasks[k];
      } else if(tasks[k]){
        const tk = tasks[k]; delete tasks[k];
        if(s.ok){ if(TASK_SUCCESS.has(k)) done = tk; }
        else if(s.msg){ failed = {label:tk.label, msg:s.msg}; }
      }
    }
    if(running){ ringOn(running); return; }
    ringOff();
    if(failed){ setSt('error'); say(t('{0} 失败了，日志已标红；待处理里可以重试', failed.label), false); }
    else if(done){ setSt('success'); }
  };
  /* busy 是两种来源共用的：进度环（一次性任务）与服务启动。
     ringOff 每轮快照都会走一次（没有任务在跑时），若无条件把 busy 清成 idle，
     就会把**别的来源**刚设的忙碌态顶掉 —— 实测"启动开始 → 立刻回待机"，
     看起来像按钮点了没反应。所以只清自己置的那个。 */
  let ringBusy = false;
  function ringOn(task){
    pet.classList.add('show-ring');
    if(st==='idle'||st==='sleep'||st==='success'){ setSt('busy'); ringBusy = true; say(t('干活中…'), true); }
    if(ringIv) return;
    ringIv = setInterval(()=>{
      const keys = Object.keys(tasks); if(!keys.length){ return; }
      const el = Date.now() - tasks[keys[0]].t0;
      ringFg.style.strokeDashoffset = RING_C*(0.92 - 0.62*(0.5+0.5*Math.sin(el/700)));   // 时长未知，用呼吸式环
    }, 400);
  }
  function ringOff(){
    pet.classList.remove('show-ring');
    clearInterval(ringIv); ringIv = null;
    if(st==='busy' && ringBusy){ setSt('idle'); }
    ringBusy = false;
  }
  pet.addEventListener('mouseenter', ()=>{
    const keys = Object.keys(tasks);
    const tt = el('pet-tipTask');
    if(keys.length){
      tt.style.display = '';
      el('pet-tipName').textContent = keys.map(k=>tasks[k].label).join('、');
      const s = Math.floor((Date.now()-tasks[keys[0]].t0)/1000);
      el('pet-tipElapsed').textContent = t('已进行 {0} 分 {1} 秒', Math.floor(s/60), s%60);
      const L = LOG[keys[0]] || LOG[keys[0]==='apply-sql'?'config':keys[0]];
      el('pet-tipLast').textContent = '» ' + ((L && L.lines && L.lines.length) ? L.lines[L.lines.length-1] : '—');
    } else {
      tt.style.display = 'none';   // 空闲时只显示「今日统计」
    }
    if(typeof petUsageRender === 'function') petUsageRender();
    pet.classList.add('show-tip');
  });
  /* 离开宠物不立即隐藏：延迟收场，鼠标挪进悬停卡（点刷新/看统计）期间保活 */
  let tipHideT = null;
  function tipHideSoon(){ if(tipHideT) clearTimeout(tipHideT); tipHideT = setTimeout(()=>{ tipHideT = null; pet.classList.remove('show-tip'); }, 400); }
  function tipKeep(){ if(tipHideT){ clearTimeout(tipHideT); tipHideT = null; } }
  const tipEl = document.getElementById('pet-tip');
  pet.addEventListener('mouseleave', tipHideSoon);
  if(tipEl){
    tipEl.addEventListener('mouseenter', tipKeep);
    tipEl.addEventListener('mouseleave', tipHideSoon);
  }

  /* ---------- 右键菜单 ---------- */
  document.addEventListener('click', ()=>ctxmenu.classList.remove('show'));
  pet.addEventListener('contextmenu', e=>{
    e.preventDefault(); e.stopPropagation();
    ctxmenu.classList.add('show');   // 先量高再定位（display:none 时 offsetHeight=0）
    const w = ctxmenu.offsetWidth, h = ctxmenu.offsetHeight;
    ctxmenu.style.left = Math.max(6, Math.min(e.clientX, innerWidth - w - 6)) + 'px';
    ctxmenu.style.top = Math.max(6, Math.min(e.clientY, innerHeight - h - 6)) + 'px';
  });
  ctxmenu.addEventListener('click', e=>{
    const act = e.target.dataset && e.target.dataset.act; if(!act) return;
    ctxmenu.classList.remove('show');
    if(act==='panel'){ if(window.ekRice) window.ekRice.open(); }
    if(act==='home'){ petHome(); }
    if(act==='hide'){ pet.classList.add('min'); setTimeout(()=>say(t('先收起来，需要时悬停右下角找我')), 420); }
    if(act==='say'){ say(fishLine(FISH_LINES)); }
    if(act==='weather'){ petWeather(); }
    if(act==='mode-still'){ setPetMode('still'); say(t('我就在这儿待着')); }
    if(act==='mode-wander'){ setPetMode('wander'); say(t('溜达溜达～')); }
    if(act==='mode-follow'){ setPetMode('follow'); say(t('跟上你的鼠标')); }
    if(act==='size-small'){ setPetSize('small'); }
    if(act==='size-normal'){ setPetSize('normal'); }
    if(act==='size-large'){ setPetSize('large'); }
    if(act==='form-fish'){ setPetForm('fish'); }
    if(act==='form-whale'){ setPetForm('whale'); }
    if(act==='passthrough'){ setPassthrough(!petPass); }
    if(act==='aierr'){ aiAnalyzeError(); }
    if(act==='tricks'){ say(t('连点 5 次我会回嘴，10 次撒花，15 次看我喷水；双击投喂，右键能换模式，按住 1.5 秒摸头，拖着我甩会晕'), true); }
    if(act==='drawer'){ aiOpen(); }
    if(act==='tone-work'){ petSetTone('work'); }
    if(act==='tone-play'){ petSetTone('play'); }
    if(act==='check'){ fetch('/api/check',{method:'POST'}); setSt('busy'); say(t('正在检测…'), true); }
  });
  /* ---------- 语气模式（工作 / 玩耍） ----------
     只影响 AI 怎么说话：工具、权限、确认卡全部不变（后端见 ai_pet_tone.go）。
     模式存在服务端 pet.mode，不放 localStorage —— AI 在 Go 侧读配置，
     两边必须是同一份，否则会出现"菜单显示玩耍、回复还是正经"的错位。 */
  let aiTone = 'work';
  function petPaintTone(){
    const w = el('pet-act-tone-work'), p = el('pet-act-tone-play');
    // 复用菜单里既有的 .cur 高亮（另一个「形态/大小」分组也是这么标的）
    if(w) w.classList.toggle('cur', aiTone !== 'play');
    if(p) p.classList.toggle('cur', aiTone === 'play');
  }
  function petSetTone(m){
    const want = (m === 'play') ? 'play' : 'work';
    if(want === aiTone) return;
    /* 先存再改界面：过去是先改状态、再 fire-and-forget 一个 POST，
       存失败（服务重启/令牌过期/磁盘满）时界面照样高亮、气泡照样承诺
       "从现在起就这样了"，后端其实没变 —— 用户看到的就是"切了没用"。
       现在失败就原样退回，并说清楚没存上。 */
    fetch('/api/pet/config', {
      method:'POST', headers:{'Content-Type':'application/json'},
      body: JSON.stringify({ mode: want })
    }).then(r=>{
      if(!r.ok) throw new Error('HTTP ' + r.status);
      return r.json();
    }).then(c=>{
      // 以服务端回的生效值为准，而不是本地刚点的那个
      aiTone = (c && c.mode === 'play') ? 'play' : 'work';
      petPaintTone();
      say(aiTone === 'play' ? t('行吧。从现在起，本鱼说话就这样了。') : t('切回来了。刚才那些话别当真。'));
      // 再往 AI 对话历史里落一条（见 60-ai.js aiToneIntro）：
      // 桌宠气泡只是给人看的，只有当它进了 messages，后面的每一轮才会照着这个口吻写。
      if(typeof aiToneIntro === 'function') aiToneIntro(aiTone);
    }).catch(()=>{
      petPaintTone();   // 回滚高亮：没存上就不该显示已切
      say(t('没存上，还是原来的语气。'), true);
    });
  }
  fetch('/api/pet/config').then(r=>r.json()).then(c=>{
    aiTone = (c && c.mode === 'play') ? 'play' : 'work';
    petPaintTone();
  }).catch(()=>{});

  function petHome(){
    pet.style.left=''; pet.style.top=''; pet.style.right=''; pet.style.bottom='';
    setView('front'); setFacing(false); petReadPos();
    pet.classList.remove('min');
    try{ localStorage.removeItem('ek-pet-pos'); }catch(_){}
    say(t('已归位 ✨'));
  }

  /* ---------- 三视图 + 行动（还原原版：散步/跟随/原地，细节见 THIRD-PARTY-NOTICE.md） ---------- */
  /* 侧面图自然朝左（与原版 facing=1 一致）：朝右行走/拖拽时 #pet-flip 整体水平镜像 */
  const PET_W = 140, PET_SPEED = 380;
  /* 容器高度随形态变：一形态 150，二形态那张整身立绘要 210（见 app.css #pet[data-form=whale]）。
     贴底夹取、拖拽边界都得按当前形态算，写死 150 会让二形态有一截跑到屏幕外。 */
  function petH(){ return petForm === 'whale' ? 210 : 150; }
  let petX = 0, petY = 0, petVX = 0, petTargetX = null, petRestUntil = 0, petWalking = false, mouseX = null, petPosReady = false;
  let petMode = 'still';
  try{ petMode = localStorage.getItem('ek-pet-mode') || 'still'; }catch(_){}
  if(['still','wander','follow'].indexOf(petMode) < 0) petMode = 'still';
  function petReadPos(){
    const r = pet.getBoundingClientRect();
    petX = r.left; petY = r.top;
  }
  function petWritePos(){
    pet.style.left = petX + 'px'; pet.style.top = petY + 'px';
    pet.style.right = 'auto'; pet.style.bottom = 'auto';
  }
  function petClampX(x){ return Math.max(4, Math.min(innerWidth - PET_W - 4, x)); }
  function setView(v){   // front | side | back
    pet.classList.toggle('view-side', v === 'side');
    pet.classList.toggle('view-back', v === 'back');
  }
  let petFacingRight = false;
  function setFacing(right){
    const g = el('pet-flip');
    if(!g) return;
    /* 行走循环里每帧都会调一次，同向就不要再写 attribute —— 目标点附近速度来回抖时，
       不去重会让镜像反复重建，看起来像"抖着翻面"。 */
    right = !!right;
    if(right === petFacingRight) return;
    petFacingRight = right;
    if(right) g.setAttribute('transform', 'translate(140,0) scale(-1,1)');
    else g.removeAttribute('transform');
  }
  /* 外观状态的单一出口：面板（52-rice.js）不直接读闭包变量，只订阅这里。
     反过来面板也只调 ekPet.xxx 这几个 setter，不碰 pet 的 class —— 否则
     菜单和面板会互相覆写同一个 aria-pressed。 */
  const petSubs = [];
  function petSync(){ for(const f of petSubs){ try{ f(); }catch(_){} } }
  function petState(){
    return { form: petForm, size: petSize, mode: petMode, pass: petPass };
  }
  function petModeButtons(){
    const map = {still:'mode-still', wander:'mode-wander', follow:'mode-follow'};
    for(const k in map){
      const b = ctxmenu.querySelector('[data-act="' + map[k] + '"]');
      if(b){
        b.classList.toggle('cur', petMode === k);
        b.setAttribute('aria-pressed', petMode === k ? 'true' : 'false');
      }
    }
  }
  function setPetMode(m, quiet){
    petMode = m;
    try{ localStorage.setItem('ek-pet-mode', m); }catch(_){}
    petModeButtons();
    if(m === 'still'){ petTargetX = null; if(petWalking){ petWalking = false; pet.classList.remove('walking'); setView('front'); } }
    if(m === 'wander') petRestUntil = 0;
    petSync();
  }
  /* ---------- 大小三档（原版 SIZE_LEVELS：小 .55 / 中 .7 / 大 .9，以中为基准等比） ---------- */
  /* 用 --pet-scale 承载倍率，walking/hop 等动画仍作用在内层 #pet-float 上，互不打架 */
  const PET_SIZES = ['small', 'normal', 'large'];
  let petSize = 'normal';
  try{ petSize = localStorage.getItem('ek-pet-size') || 'normal'; }catch(_){}
  if(PET_SIZES.indexOf(petSize) < 0) petSize = 'normal';
  function petSizeButtons(){
    for(const s of PET_SIZES){
      const b = ctxmenu.querySelector('[data-act="size-' + s + '"]');
      if(b){
        b.classList.toggle('cur', petSize === s);
        b.setAttribute('aria-pressed', petSize === s ? 'true' : 'false');
      }
    }
  }
  function setPetSize(s, quiet){
    if(PET_SIZES.indexOf(s) < 0) return;
    petSize = s;
    pet.classList.remove('pet-sz-small', 'pet-sz-normal', 'pet-sz-large');
    pet.classList.add('pet-sz-' + s);
    try{ localStorage.setItem('ek-pet-size', s); }catch(_){}
    petSizeButtons();
    if(!quiet) say(t(s === 'small' ? '小一点，不吵你' : s === 'large' ? '变大啦，看得清吗' : '恢复原本大小'));
    petSync();
  }
  /* ---------- 形态：一形态（简笔大肥鱼）/ 二形态（进化后的鲸鱼娘） ---------- */
  /* 二形态目前只有一张整身立绘、没有侧背图，所以走路时保持正面朝镜头 + 整体镜像，
     不做三视图交叉淡化；一形态的八帧表情与侧身/背面照旧。 */
  const PET_FORMS = ['fish', 'whale'];
  let petForm = 'fish';
  try{ petForm = localStorage.getItem('ek-pet-form') || 'fish'; }catch(_){}
  if(PET_FORMS.indexOf(petForm) < 0) petForm = 'fish';
  function petFormButtons(){
    for(const f of PET_FORMS){
      const b = ctxmenu.querySelector('[data-act="form-' + f + '"]');
      if(b){
        b.classList.toggle('cur', petForm === f);
        b.setAttribute('aria-pressed', petForm === f ? 'true' : 'false');
      }
    }
  }
  /* 进化过场（v4.1）：直接换 data-form 会"闪一下换人"。现在先让她抖 1s、
     中间放一团白光把身形盖住，1000ms 处再换形态——换的那一刻正好被光挡着。
     白光 2.4s 收掉，期间 #pet 不吃指针事件，避免切形态时被点出半帧。
     减少动态偏好下直接静默切换。 */
  let evolving = false;
  function petEvolve(f){
    if(evolving) return;
    evolving = true;
    wake();
    clearTimeout(sleepTimer);
    pet.classList.add('evolving');
    pet.style.pointerEvents = 'none';
    if(!REDUCED){ confetti(12); spawn('evolve-flash', {}, 2400); }
    setTimeout(()=>setFormCore(f, true), REDUCED ? 0 : 1000);
    setTimeout(()=>say(t('……本鱼好像，长大了？'), false), REDUCED ? 200 : 1500);
    setTimeout(()=>{
      pet.classList.remove('evolving');
      pet.style.pointerEvents = '';
      evolving = false;
    }, REDUCED ? 400 : 2400);
  }
  function setPetForm(f, quiet){
    if(PET_FORMS.indexOf(f) < 0) return;
    if(f === 'whale' && petForm !== 'whale' && !quiet){ petEvolve(f); return; }
    setFormCore(f, quiet);
  }
  function setFormCore(f, quiet){
    if(PET_FORMS.indexOf(f) < 0) return;
    const prevH = petH();
    petForm = f;
    pet.dataset.form = f;
    applyPetBox();
    /* 拖拽过之后位置是 inline top/bottom 写死的：形态一变高，底边就往下长一截。
       以原来的底边为基准重算 top，别让二形态的脚陷到屏幕外面去。 */
    if(pet.style.top){
      const r = pet.getBoundingClientRect();
      petY = Math.max(4, Math.min(r.bottom - petH(), innerHeight - petH() - 4));
      pet.style.top = petY + 'px';
    }
    try{ localStorage.setItem('ek-pet-form', f); }catch(_){}
    petFormButtons();
    if(f === 'whale') setView('front');   // 人一出现先正脸看人，走动时再自然转侧面
    if(!quiet) say(t(f === 'whale' ? '进化啦！以后我帮你看着 😌' : '还是简简单单的大肥鱼最好'));
    petSync();
  }
  /* 一形态 150 高、二形态 210 高：SVG 的 viewBox 与 height 跟着换。
     一形态的图坐标都从 y=0 起、正好铺满 150，所以换 viewBox 不用动任何 image 的 y。 */
  function applyPetBox(){
    const h = petH();
    svg.setAttribute('viewBox', '0 0 140 ' + h);
    svg.setAttribute('height', h);
    svg.setAttribute('width', PET_W);
  }
  /* ---------- 鼠标穿透（原版 set_passthrough） ---------- */
  /* 与 PySide6 原版的关键差别：原版是独立窗口，可用托盘菜单直接解除；
     而 EnvKit 的桌宠活在网页里，Go 端点不到 DOM。所以这里的策略是
     **穿透不跨页面生命周期**——只在当前页面会话内有效，刷新/重新打开即恢复。
     这样不会出现"永远点不到、又没有出口"的死锁，也不写 localStorage。 */
  let petPass = false;
  function applyPassthrough(on){
    petPass = !!on;
    pet.classList.toggle('passthrough', petPass);
    const b = ctxmenu.querySelector('[data-act="passthrough"]');
    if(b){
      /* 只改文字 span，不能写 b.textContent —— 那会把图标 <span class=ek> 一起抹掉，
         菜单重做后的图标会在切换穿透时凭空消失（v3.9 实测坑）。 */
      const label = b.querySelector('.pet-ctx-t');
      if(label) label.textContent = petPass ? t('解除鼠标穿透') : t('鼠标穿透（点不到它）');
      b.classList.toggle('cur', petPass);
      b.setAttribute('aria-pressed', petPass ? 'true' : 'false');
    }
    if(petPass){
      /* 穿透后整只鱼都不吃鼠标，用户没法点掉气泡——必须自己定时收走。 */
      sayFor(t('已设鼠标穿透，点不到我了；刷新页面或从托盘打开控制台即可恢复'), 5000);
    } else {
      say(t('穿透已解除'));
    }
    petSync();
  }
  function setPassthrough(on){ applyPassthrough(on); }

  /* ---------- 天气（可选，默认关闭；开关在设置 → 能力开关） ---------- */
  /* 前端不直连 wttr.in：统一走 /api/pet/weather，由 Go 侧控制超时与外连出口。
     petWeatherOn 与 petWeatherMenuSync 都声明在文件顶部（设置页那段 IIFE
     比这个 IIFE 先执行，留在里面会撞暂死区）。 */

  /* 天气细节（v3.6.2）：体感 / 湿度 / 风 / 能见度。
     这些字段 wttr.in 一直在给，后端以前只解析了 humidity 就丢掉，
     于是气泡里永远只有"合肥今天 19°，霾"——用户说的"之前设计的细节都看不到"。
     缺项就跳过，绝不补 0：补出来的 0 会被当成真实观测。 */
  function wxNum(v){
    const n = parseInt(String(v == null ? '' : v).replace(/[^\d-]/g, ''), 10);
    return isFinite(n) ? n : null;
  }
  function wxDetail(j){
    const out = [];
    const fl = wxNum(j.feels_like), tc = wxNum(j.temp_c);
    if(fl !== null && fl !== tc) out.push(t('体感 {0}°', fl));
    if(j.humidity) out.push(t('湿度 {0}%', j.humidity));
    if(j.wind_kmph) out.push(j.wind_dir ? t('{0} {1} km/h', j.wind_dir, j.wind_kmph) : t('风 {0} km/h', j.wind_kmph));
    if(j.visibility) out.push(t('能见度 {0} km', j.visibility));
    return out.join(' · ');
  }
  /* 把一句话天气拆成"实况 / 细节 / 建议"三行。
     建议句复用开场问候那份 ekWeatherLine，保证右键查看和开机问候说的一致。 */
  function sayWeather(j){
    const head = j.text || t('没拿到天气数据');
    const det = wxDetail(j);
    const advice = ekWeatherLine(j);
    if(!det && !advice){ say(head, true); return; }
    let html = '<div class="wx1">' + esc(head) + '</div>';
    if(det) html += '<div class="wx2">' + esc(det) + '</div>';
    if(advice) html += '<div class="wx3">' + esc(advice) + '</div>';
    sayRich(html, true);
  }
  async function petWeather(){
    if(!petWeatherOn) return;
    say(t('我瞅瞅天…'), true);
    try{
      const r = await fetch('/api/pet/weather');
      const j = await r.json();
      if(!j || j.enabled === false){ petWeatherOn = false; petWeatherMenuSync(); say(t('天气查询没开，去「设置 → 能力开关」打开')); return; }
      if(j.error){ say(t('天气没查到：') + j.error); return; }
      sayWeather(j);
    }catch(e){
      say(t('天气没查到：连不上服务'));
    }
  }
  /* 开场问候里补一句天气（仅在天气能力开启时）。
     为什么不阻塞问候：首次查 wttr.in 可能 1~3 秒，让"早上好"等天气才开口，
     开机那下就会明显卡顿。改成先说问候、拿到天气再把同一句补全 ——
     用户看到的是一条消息长出来，而不是两条消息互相覆盖。
     超过 4 秒就放弃：那时气泡早自动收了，突然冒出来更像故障。 */
  async function petGreetWeather(greet){
    if(!petWeatherOn) return;
    const t0 = Date.now();
    try{
      const r = await fetch('/api/pet/weather');
      const j = await r.json();
      if(Date.now() - t0 > 4000) return;
      if(!j || j.enabled === false || j.error) return;
      const line = ekWeatherLine(j);
      if(!line) return;
      // 期间用户说了别的（或状态不再是待机）就不补，别把人家刚说的话盖掉
      if(lastSaid !== greet || st !== 'idle') return;
      say(greet + '。' + line);
    }catch(_){}
  }
  /* 待机小动作（原版 _maybe_idle_action：蹦跳/摇摆/伸懒腰/日常台词/心声） */
  function petHop(){ pet.classList.add('hop'); setTimeout(()=>pet.classList.remove('hop'), 660); }
  /* 被戳烦（v4.1）：连点第 3 下。上一版这里只切了个 success 脸，看不出"烦"。
     现在鼓脸、左右甩两下、冒一团💢；冷却 8s 内还戳就背过身去不理人 3s。
     计数直接复用连点的 combo（见 click），不再另起一套 —— 同一根手指不该被两套计数器各数一遍。 */
  let annoyedCd = 0, annoyedBackT = 0;
  function petAnnoyed(){
    const now = Date.now();
    if(now < annoyedCd){
      say(t('哼'), false);
      setView('back');
      clearTimeout(annoyedBackT);
      annoyedBackT = setTimeout(()=>{ if(st === 'idle') setView('front'); }, 3000);
      return;
    }
    annoyedCd = now + 8000;
    pet.classList.add('annoyed');
    setTimeout(()=>pet.classList.remove('annoyed'), 1600);
    // 位置要避开头顶的气泡（气泡居中、宽常超过鱼身），挂在脸的右侧
    spawn('up', {left:'74%', top:'30%', color:'#D98C96', fontSize:'17px'}, 1400, '💢');
    say(fishLine([t('别戳了'), t('再戳就咬你'), t('你这是手痒？')]), false);
  }
  function petStretch(){ pet.classList.add('stretch'); setTimeout(()=>pet.classList.remove('stretch'), 920); }
  function petSwayAct(){ pet.classList.add('swayact'); setTimeout(()=>pet.classList.remove('swayact'), 820); }
  function petIdleAction(){
    const pick = Math.random();
    if(pick < .28){ petHop(); }
    else if(pick < .5){ petSwayAct(); }
    else if(pick < .66){ petStretch(); }
    else if(pick < .9){ say(fishLine(FISH_LINES)); }
    else { say('（' + fishLine(FISH_INNER) + '）', false, true); }
  }
  /* 运动主循环：只走 X（贴视口底部一带，不遮内容）；忙碌/确认/出错/抽屉打开时原地待命 */
  function petMotion(now){
    requestAnimationFrame(petMotion);
    const dt = Math.min(.05, (now - lastFrame) / 1000); lastFrame = now;
    if(REDUCED || drag){ if(petWalking){ petWalking = false; pet.classList.remove('walking'); } return; }
    if(!petPosReady && !pet.classList.contains('min')){ petReadPos(); petPosReady = true; }
    if(!isFinite(petX) || !isFinite(petVX)){ petReadPos(); petVX = 0; }   // 防御：位置/速度一旦成 NaN 立即从实际矩形恢复
    /* v5.2 惯性倾斜：身体上部滞后于位移，向右走时头略向左倾。
       速度归一化后取 2.6°，一阶低通 7/s —— 起步约 0.3s 倾到位、停步 0.3s 回正。
       独立 SVG 组，和呼吸、动作姿态的 transform 相乘，互不覆盖。 */
    const wantLean = petWalking ? Math.max(-1, Math.min(1, -petVX / 320)) * 2.6 : 0;
    leanCur += (wantLean - leanCur) * Math.min(1, dt * 7);
    if(Math.abs(leanCur) < .04 && Math.abs(wantLean) < .04){
      if(leanCur){ leanCur = 0; leanEl.style.transform = ''; }
    }else{
      leanEl.style.transform = 'rotate(' + leanCur.toFixed(2) + 'deg)';
    }
    const drawerOpen = document.getElementById('ai-drawer').classList.contains('open');
    const canMove = st === 'idle' && !drawerOpen && petMode !== 'still'
      && !idleSeqBusy && !pet.classList.contains('min')
      && !drowsing();      // 打哈欠/往下坐的时候别走着走着一头栽下去
    if(!canMove){ petTargetX = null; if(petWalking){ petWalking = false; pet.classList.remove('walking'); setView('front'); } return; }
    if(petMode === 'follow'){
      if(mouseX !== null) petTargetX = petClampX(mouseX - PET_W / 2);
    } else if(petTargetX === null && performance.now() > petRestUntil){
      petTargetX = petClampX(40 + Math.random() * Math.max(1, innerWidth - PET_W - 80));
    }
    if(petTargetX === null){ if(petWalking){ petWalking = false; pet.classList.remove('walking'); setView('front'); } return; }
    const dx = petTargetX - petX;
    const adx = Math.abs(dx);
    /* 到点：原来看距离 <6 就直接切正面，而此刻速度还接近 380 —— 等于全速撞点急停。
       现在要求「距离到了 且 速度也降下来」才算站稳，站定时补一记落地压缩。 */
    if(adx < 3 && Math.abs(petVX) < 45){
      petTargetX = null;
      petVX = 0;
      petRestUntil = performance.now() + 8000 + Math.random() * 10000;
      if(petWalking){
        petWalking = false; pet.classList.remove('walking');
        setView('front'); setFacing(false);
        pet.classList.add('land');
        setTimeout(()=>pet.classList.remove('land'), 240);
        petIdleAction();
      }
      return;
    }
    /* 90px 减速带：离目标越近，允许的极速越低 */
    const vmax = Math.min(PET_SPEED, adx * 4.2);
    petVX += (Math.sign(dx) * vmax - petVX) * Math.min(1, dt * (adx < 90 ? 11 : 6));
    petX = petClampX(petX + petVX * dt);
    petY = Math.max(4, Math.min(petY, innerHeight - petH() - 4));
    petWritePos();
    if(!petWalking){ petWalking = true; pet.classList.add('walking'); petWalkFrom = petX; petHopped = false; }
    setView('side'); setFacing(petVX < 0 ? false : true);
    /* 步频分三档，不做连续调速。--step-dur 是 CSS animation-duration，
       每个不同的值都会让浏览器重排那条动画的时间轴 —— 之前每 100ms 按当前速度
       写一个新值，等于每 100ms 重启一次关键帧，放大看就是"走一步闪一下"。
       只在这三档之间跳，常态值一个周期内不变，帧才连得上。 */
    if(now - lastStepAt > 100){
      lastStepAt = now;
      const sp = Math.abs(petVX);
      const key = sp < 130 ? 'slow' : (sp > 300 ? 'fast' : 'mid');
      if(key !== lastStepKey){
        lastStepKey = key;
        pet.style.setProperty('--step-dur', key === 'slow' ? '.56s' : key === 'fast' ? '.32s' : '.44s');
        pet.style.setProperty('--sway', sp < 130 ? '.55' : '1');
      }
    }
    /* 蹦一下只给长距离行走一次，原来是 dt*0.35 —— 每秒三成概率，太吵 */
    if(!petHopped && Math.abs(petX - petWalkFrom) > 300){ petHopped = true; petHop(); }
  }
  let lastFrame = performance.now(), lastStepAt = 0, lastStepKey = '', petWalkFrom = 0, petHopped = false;
  let leanCur = 0;   // v5.2 惯性倾斜的当前角度（度）
  requestAnimationFrame(petMotion);
  document.addEventListener('mousemove', e=>{ mouseX = e.clientX; });

  /* ---------- 眨眼（v5.3，v5.2.3 起停用） ----------
     闭眼格是 sprite 里直取的，但两格的底板差 4px：换帧时整只会轻轻弹一下，
     2.4~6s 来一次，读起来就是"人一会儿抽一下"，不如不眨。代码留着，
     要恢复把 PET_BLINK_ON 改回 true（或直接删掉这个 if）。
     注意：DOM 里的 #pet-img-blink 和 .blinking 那几条 CSS 也一并保留。 */
  const PET_BLINK_ON = false;
  (function petBlinkLoop(){
    if(!PET_BLINK_ON || REDUCED) return;
    const busyCls = ['petting','eating','annoyed','idle-read','idle-rice','idle-swing',
      'drowsy-yawn','drowsy-bend','drowsy-sit','drowsy-fall','waking-open','waking-sit','waking-rub','waking-rise','wake-stretch'];
    let alive = true;
    const tick = () => {
      if(!alive) return;
      setTimeout(()=>{
        const busy = petWalking || busyCls.some(c=>pet.classList.contains(c));
        if(!busy && (pet.getAttribute('data-st') || 'idle') === 'idle' && !document.hidden){
          const blink = ()=> pet.classList.add('blinking');
          const open = ()=> pet.classList.remove('blinking');
          blink(); setTimeout(open, 110);
          if(Math.random() < .32){ setTimeout(blink, 300); setTimeout(open, 410); }
        }
        tick();
      }, 2400 + Math.random() * 3600);
    };
    tick();
    addEventListener('pagehide', ()=>{ alive = false; pet.classList.remove('blinking'); });
  })();

  /* 抽屉在右侧打开：走动后的鱼别被盖住（默认锚点交给 #pet.shifted CSS） */
  try{
    new MutationObserver(()=>{
      if(!document.getElementById('ai-drawer').classList.contains('open')) return;
      if(!pet.style.left && !pet.style.top) return;
      const drawerW = Math.min(436, innerWidth * .96);
      petReadPos();
      if(petX + PET_W > innerWidth - drawerW - 6){
        petX = Math.max(4, innerWidth - drawerW - PET_W - 12);
        petWritePos();
      }
    }).observe(document.getElementById('ai-drawer'), {attributes:true, attributeFilter:['class']});
  }catch(_){}
  addEventListener('resize', ()=>{
    if(!pet.style.left && !pet.style.top) return;
    petReadPos();
    petX = petClampX(petX); petY = Math.max(4, Math.min(petY, innerHeight - petH() - 4));
    petWritePos();
  });

  /* ---------- 投喂（还原原版双击喂食：5 种食物 + 专属台词 + 进食动画） ---------- */
  const foodPanel = el('pet-food');
  /* 白饭碗：面板里"领白饭"只是把饭盛进碗，双击投喂时才吃。
     数量存 localStorage —— 服务端 /api/pet/stat 的 rice 是累计进度，
     和"碗里还剩几碗"是两件事，混在一起会让刷新页面就变回一满碗。 */
  let bowl = 0;
  try{ bowl = Math.max(0, parseInt(localStorage.getItem('ek-pet-bowl') || '0', 10) || 0); }catch(_){}
  function saveBowl(){ try{ localStorage.setItem('ek-pet-bowl', String(bowl)); }catch(_){} }
  function refreshBowl(){
    const b = el('pet-food-rice'), n = el('pet-rice-n');
    if(n) n.textContent = bowl;
    if(b) b.classList.toggle('empty', bowl <= 0);
  }
  function addBowl(n){
    bowl = Math.max(0, bowl + (n || 1));
    saveBowl(); refreshBowl();
    return bowl;
  }
  /* 面板放鱼的**侧面**（v3.6.2）。
     原来是居中悬在头顶（top: r.top-48），双击的同时它会喊"咔嚓咔嚓谢谢投喂"，
     气泡正好被这块面板盖住——用户只能看到一排食物，看不到它说话。
     规则：先试左下方（贴身子、不压头顶的气泡），放不下就翻到右下；
     鱼贴边时再夹进视口；最后量一次，真压到气泡就挪到气泡下面。 */
  function rectsOverlap(a, b){
    return Math.min(a.right, b.right) > Math.max(a.left, b.left) &&
           Math.min(a.bottom, b.bottom) > Math.max(a.top, b.top);
  }
  function openFood(){
    refreshBowl();
    foodPanel.classList.add('show');        // 先显示再量：display:none 时 offsetWidth 恒为 0
    const r = pet.getBoundingClientRect();
    const pw = foodPanel.offsetWidth || 72, ph = foodPanel.offsetHeight || 92;
    const gap = 10;
    let left = r.left - pw - gap;
    if(left < 6) left = Math.min(innerWidth - pw - 6, r.right + gap);
    if(left < 6) left = 6;
    // 底边对齐鱼的下沿：气泡在头顶，这一带最空
    const top = Math.max(6, Math.min(innerHeight - ph - 6, r.bottom - ph - 8));
    foodPanel.style.left = left + 'px';
    foodPanel.style.top = top + 'px';
    // 兜底：气泡朝下长（鱼贴屏幕顶）时可能与面板相交，挪到气泡下方
    const br = bubble.getBoundingClientRect();
    if(rectsOverlap(br, foodPanel.getBoundingClientRect())){
      const below = br.bottom + 8;
      if(below + ph <= innerHeight - 6) foodPanel.style.top = below + 'px';
    }
  }
  /* 吃东西（v4.6）：五拍 4.6s，真正换五张画——
     端碗（捧着碗看）→ 扒饭（低头凑到碗边）→ 抬头嚼（腮帮鼓着，嘴角挂饭粒）→
     满足（闭眼笑）→ 放碗擦嘴（碗放低，手背抹一下嘴）。
     最后一拍是 v4.6 补的：原来"吃完"直接跳成站立笑，碗凭空消失。
     一形态的碗画在帧里，所以不再叠 emoji 碗（两层碗会打架）；二形态还是立绘，
     靠 .pet-dish 这颗 emoji 碗 + 倾斜表达。 */
  let eatBusy = false;
  function petEat(food, isRice){
    if(eatBusy) return;
    eatBusy = true;
    /* v5.1.1：读书/荡秋千/做饭正在演时被投喂，两套整身帧会同时 opacity:1 叠在一起
       （实测 idle-read 和 eating.s1 的帧都是 1，书和碗互相压）。交互一律先收掉待机动作。 */
    idleSeqStop(false);
    /* 睡着时被投喂：直接醒再吃。之前是 wake() 里排 5s 的唤醒动画，
       吃饭的类同时挂上，两套帧会打架（躺着嚼饭）。 */
    if(st === 'sleep') finishWake(false, isLateNight());
    else wake();
    const whale = petForm === 'whale';
    pet.classList.add('eating', 's1');
    say(t('啊——'), true);
    // 一形态的碗画在帧里，不叠 emoji；二形态 v4.6 也补了端碗/扒饭两张真帧，
    // 所以两种形态都不再挂 emoji 碗。
    // 第二拍：低头扒饭，米粒从碗沿往外蹦
    setTimeout(()=>{
      pet.classList.remove('s1'); pet.classList.add('s2');
      say(t('啊呜…'), true);
    }, 900);
    setTimeout(()=>{
      const bits = isRice ? 5 : 2;
      for(let i=0;i<bits;i++){
        spawn('conf', {left:(43+Math.random()*14)+'%', top:whale ? '30%' : '44%', background:'#F1E7D6',
          width:'4px', height:'4px', '--cx':((Math.random()*34)-17)+'px', '--cr':(Math.random()*40-20)+'deg',
          animationDuration:'.55s'}, 640);
      }
    }, 1010);
    // 第三拍：抬头咽下，腮帮鼓着嚼（v4.4 新加的一拍）
    setTimeout(()=>{
      pet.classList.remove('s2'); pet.classList.add('s2b');
      // 嘴里塞满了就不该还张着"啊——"，换成闷闷的咀嚼声
      say(t('唔姆…'), true);
    }, 2150);
    // 第四拍：把碗放低、手背擦一下嘴（v4.6）："咽下去"和"回到待机"之间要有一下收尾，
    // 顺序上放碗在满足之前，碗就只放下一次，不会出现"碗没了又冒出来"。
    setTimeout(()=>{ pet.classList.remove('s2b'); pet.classList.add('s3'); }, 3150);
    // 第五拍：碗放到桌上，站好、闭眼满足
    setTimeout(()=>{ pet.classList.remove('s3'); pet.classList.add('s4'); }, 4000);
    setTimeout(()=>{
      pet.classList.remove('eating', 's1', 's2', 's2b', 's3', 's4');
      pet.classList.add('eat-done');
      setTimeout(()=>pet.classList.remove('eat-done'), 640);
      say(isRice ? t('这碗白饭我吃啦，谢谢你 🍚') : fishLine(FISH_FOOD[food] || [t('好吃！')]), false);
      if(st === 'idle') petHop();
      if(isRice && !REDUCED) confetti(6);
      eatBusy = false;
    }, 4600);
  }
  function feedFish(f){ petEat(f, false); }
  function feedRice(){ petEat('🍚', true); }
  /* 待机动作（v5.0）：二形态荡秋千、一形态变电饭锅共用一套节拍器。
     每拍 step 毫秒、整段 steps × step（三拍 5.4s），拍与拍之间只切一次图，
     底层再叠 CSS 的慢摆/呼吸，静帧才读得出"在做一件事"。
     中途状态一变（点击/投喂/开抽屉/睡着）立刻撤场，不让两套图层叠在一起。
     v5.1 加读书（两形态共用）：两拍各 2.6s。 */
  const IDLE_SEQS = {
    swing: { form: 'whale', cls: 'idle-swing', steps: ['sw1', 'sw2', 'sw3'], step: 1800 },
    rice: { form: 'fish', cls: 'idle-rice', steps: ['rc1', 'rr', 'rc2', 'rc3'], step: 1500 },
    read: { form: 'both', cls: 'idle-read', steps: ['rd1', 'rd2'], step: 2600 }
  };
  let idleSeqBusy = false, idleSeqGuard = 0, idleSeqTimers = [];
  function idleSeqStop(hop){
    idleSeqTimers.forEach(clearTimeout); idleSeqTimers = [];
    clearInterval(idleSeqGuard); idleSeqGuard = 0;
    Object.keys(IDLE_SEQS).forEach(k=>{
      const s = IDLE_SEQS[k];
      pet.classList.remove(s.cls, ...s.steps);
    });
    idleSeqBusy = false;
    if(hop && st === 'idle') petHop();
  }
  function petIdleSeq(key){
    const s = IDLE_SEQS[key];
    if(!s || idleSeqBusy || REDUCED) return;
    /* form:'both' 的动作（读书）两形态都能演；其余限定形态，进化后自动不触发 */
    if(s.form !== 'both' && petForm !== s.form) return;
    if(st !== 'idle' || pet.classList.contains('min')) return;
    if(drowsing()) return;      // 半睡状态下不启动新的待机动作
    // 正在迈步时不起动作：一边走一边"荡"会让人物拖着秋千横移
    if(petWalking || pet.classList.contains('walking')) return;
    idleSeqBusy = true;
    pet.classList.add(s.cls, s.steps[0]);
    idleSeqGuard = setInterval(()=>{ if(st !== 'idle' || (s.form !== 'both' && petForm !== s.form)) idleSeqStop(false); }, 260);
    s.steps.forEach((c, i)=>{
      if(!i) return;
      idleSeqTimers.push(setTimeout(()=>{
        pet.classList.remove(s.steps[i - 1]); pet.classList.add(c);
      }, s.step * i));
    });
    idleSeqTimers.push(setTimeout(()=>idleSeqStop(true), s.step * s.steps.length));
  }
  function petSwingIdle(){ petIdleSeq('swing'); }
  function petRiceIdle(){ petIdleSeq('rice'); }
  function petReadIdle(){ petIdleSeq('read'); }
  foodPanel.addEventListener('click', e=>{
    const btn = e.target.closest && e.target.closest('[data-food]'); if(!btn) return;
    const f = btn.getAttribute('data-food');
    if(f === '🍚'){
      if(bowl <= 0){
        foodPanel.classList.remove('show');
        say(t('碗里还没饭呢，去右侧「大肥鱼 → 今日饭票」领一碗'));
        return;
      }
      bowl--; saveBowl(); refreshBowl();
      foodPanel.classList.remove('show');
      feedRice();
      return;
    }
    foodPanel.classList.remove('show');
    feedFish(f);
  });
  document.addEventListener('click', e=>{
    if(!foodPanel.contains(e.target) && !pet.contains(e.target)) foodPanel.classList.remove('show');
  });

  /* ---------- 鲸式喷水（连击 15 次彩蛋，替代已退役的彩虹滤镜） ---------- */
  function spoutMode(){
    say(t('哗啦——！鲸式喷水，冷静一下！'), true);
    for(let i = 0; i < 3; i++) spawn('jet', {left:(42 + i * 7) + '%', top:'-2%', animationDelay:(i * .12) + 's'}, 900);
    for(let i = 0; i < 10; i++) spawn('bubble', {left:(26 + Math.random() * 48) + '%', top:'0%',
      width:(4 + Math.random() * 8) + 'px', height:(4 + Math.random() * 8) + 'px',
      animationDelay:(i * .07) + 's'}, 1500);
    petHop();
  }
  petModeButtons();
  /* 尺寸档位也要在启动时落到 DOM 上，否则刷新后菜单勾选对了、鱼却没变大 */
  pet.classList.add('pet-sz-' + petSize);
  petSizeButtons();

  /* ---------- 甩晕 ---------- */
  let wobble = 0, dizzyT = null, dizzyStage = 0;
  function enterDizzy(){
    dizzyStage = 1;
    pet.classList.add('dizzy');
    paintFace('error');   // 圈圈眼那一格：甩晕不走 setSt，得单独点一次
    say(t('晕了晕了…别晃了~'), true);
    for(let i=0;i<3;i++) spawn('up',{left:(28+i*20)+'%',top:'12%',animationDelay:(i*.15)+'s',color:'#D6B27C'},1600,'★');
    clearTimeout(dizzyT); dizzyT = setTimeout(recoverDizzy, 2200);
  }
  function recoverDizzy(){
    if(pet.classList.contains('dizzy') && drag && drag.moved && wobble > 18){
      clearTimeout(dizzyT); dizzyT = setTimeout(recoverDizzy, 1200); return;   // 还在被甩，继续晕
    }
    pet.classList.remove('dizzy');
    wobble = 0; dizzyStage = 0;
    paintFace(st);
    say(t('呼…活过来了'));
  }

  /* ---------- 摸头（按住 1.5s 不动） ---------- */
  let patT = null;
  function patFx(){
    pet.dataset.pat = '1';   // 吞掉松手后的那次 click
    say(t('好舒服~')); notes(2);
    if(Math.random()<.5) setTimeout(()=>{ if(st==='idle') say(fishLine(FISH_REACT)); }, 900);
  }

  /* ---------- 点击：开抽屉 / 恢复 / 深链 / 批确认 / 连击彩蛋 ---------- */
  let combo = 0, comboT = 0, pendingOpen = null;
  pet.addEventListener('click', e=>{
    // 迷你卡空白处的点击不该把卡 toggle 掉；按钮/徽标自己有 stopPropagation，
    // 这里再兜一层，避免冒泡上来被当成「点桌宠」。
    if(e.target && e.target.closest && e.target.closest('.pet-mc, .pet-badge')) return;
    if(pet.classList.contains('min')){ pet.classList.remove('min'); say(t('我回来啦')); return; }
    if(pet.dataset.dragged==='1'){ pet.dataset.dragged=''; return; }
    if(pet.dataset.pat==='1'){ pet.dataset.pat=''; return; }
    if(waking) return;   // 这一下按下时已经在醒了：别再算成"一秒内第二下"，否则每回都喊"醒了醒了"
    if(st==='sleep'){ wake(); return; }
    if(st==='confirm'){
      // 已收口的 confirm 不该再 toggle 出一张 mcCb=null 的空卡（按钮点了没反应）
      if(mcCb) minicard.classList.toggle('show'); else aiOpen();
      return;
    }
    if(st==='error'){
      // 失败时用户的本能是点桌宠：给「AI 分析 / 看日志」二选一，而不是只有日志一条路
      // 注意：本 IIFE 里有同名的迷你卡版 askConfirm，这里必须走 window 上的弹窗版
      window.askConfirm(t('最近有任务失败'),
        t('让 AI 助手分析错误原因并给出解决步骤，还是直接查看日志？'),
        t('让 AI 分析'), false, t('查看日志')).then(v=>{
          if(v){ aiAnalyzeError(); } else { deepLink(); }
        });
      return;
    }
    if(pet.classList.contains('dizzy')){ say(t('晕着呢…让我缓一缓'), true); return; }
    const now = Date.now();
    if(now - comboT > 900) combo = 0;
    comboT = now; combo++;
    if(combo === 1){ pendingOpen = setTimeout(()=>{ pendingOpen = null; aiOpen(); }, 320); return; }   // 单击开抽屉（延迟 320ms 等双击判定）
    /* 第 2 下：这一串是连点，不是"点一下开抽屉" —— 撤掉那颗定时器，
       换成看得见的东西。原来这里只是 return，连点除了开抽屉什么反应都没有。 */
    if(pendingOpen){ clearTimeout(pendingOpen); pendingOpen = null; }
    if(combo === 2){ say(fishLine(FISH_REACT)); notes(1); return; }
    if(combo === 3){ petAnnoyed(); return; }
    if(combo === 5){ say(fishLine(FISH_REACT)); if(!REDUCED){ confetti(6); notes(1); } return; }
    if(combo === 8){ enterDizzy(); return; }
    if(combo === 10){ if(!REDUCED){ confetti(10); } }
    if(combo >= 15){ combo = 0; spoutMode(); }
  });
  pet.addEventListener('dblclick', ()=>{
    if(pet.classList.contains('min')) return;   // 收起态交给 click 恢复
    if(st === 'confirm' || st === 'busy') return;
    /* 双击是"投喂"，不是"开抽屉"。正常双击的第二下 click 会清掉 pendingOpen，
       但触摸/某些合成事件只发一次 click + 一次 dblclick，320ms 后抽屉照样弹出来
       把鱼盖住 —— 用户看到的就是"点了没反应"。这里补一刀。 */
    if(pendingOpen){ clearTimeout(pendingOpen); pendingOpen = null; }
    openFood();   // 还原原版「双击喂食」
  });

  /* ---------- 拖 .sql 上桌宠 → apply-upload（428 确认流） ---------- */
  pet.addEventListener('dragover', e=>{ e.preventDefault(); pet.classList.add('drop-hint'); say(t('松手交给我~'), true); });
  pet.addEventListener('dragleave', ()=>{ pet.classList.remove('drop-hint'); if(st==='idle') hideBubble(); });
  pet.addEventListener('drop', async e=>{
    e.preventDefault(); pet.classList.remove('drop-hint'); wake();
    const files = Array.prototype.slice.call((e.dataTransfer && e.dataTransfer.files) || []);
    // 图片优先：拖图上来是"帮我看这个"，不是"帮我执行 SQL"。
    // 载入后顺手把抽屉打开 —— 否则图进去了，用户却在桌宠上等，不知道下一步该干嘛。
    const pics = files.filter(f=>AI_IMG_IN.test(f.type || ''));
    if(pics.length){
      aiOpen();
      const n = await aiAttachAdd(pics);
      say(n ? t('图收到了，说一句你想让我看什么~') : t('这张图我读不出来…'), true);
      return;
    }
    const f = files[0];
    if(!f){ say(t('没接到文件呢')); return; }
    if(!/\.sql$/i.test(f.name)){ say(t('只收 .sql 文件和图片哦，「{0}」先还给你', f.name)); notes(1); return; }
    const dbInput = document.getElementById('db_name');
    const db = (dbInput && dbInput.value.trim()) || (typeof cfg!=='undefined' && cfg && cfg.Projects && cfg.Projects.DBName) || '';
    askConfirm(t('生效 SQL 到数据库'),
      t('将「{0}」生效到库 {1}？执行前会自动备份，高危语句需二次确认。', f.name, db || t('默认库')),
      ()=>petUploadSQL(f, db), ()=>{ setSt('idle'); say(t('已取消，文件未生效'), false); });
  });
  async function petUploadSQL(f, db){
    setSt('busy'); say(t('先备份，再生效…'), true);
    try{
      const dataURL = await new Promise((res, rej)=>{
        const rd = new FileReader();
        rd.onload = ()=>res(rd.result); rd.onerror = ()=>rej(rd.error||'read error');
        rd.readAsDataURL(f);
      });
      // postConfirm：服务端 428 会弹带真实风险扫描结果的确认框，确认后带 confirm 重发
      const r = await postConfirm('/api/program/apply-upload',
        {name:f.name, content:dataURL, db:db, lang:(typeof EK_LANG!=='undefined'?EK_LANG:'zh')},
        t('执行 SQL'), t('将对数据库执行拖入的 SQL 文件，可能覆盖已有数据。'));
      if(r && r.ok){ say(t('已交给后端执行，完成前我来盯着'), true); }
      else { petAIIdle(); say(t('已取消，文件未生效'), false); }
    }catch(err){
      setSt('error');
      if(typeof toast==='function') toast(t('读取文件失败：') + err, 'err');
    }
  }

  /* ---------- 随机小动作 / 贴士 ---------- */
  const tips = [t('拖个 .sql 给我试试'), t('右键可以让我藏起来'), t('高危 SQL 要二次确认')];
  const idleLines = [t('在呢~'), t('随时待命'), t('环境很健康'), t('有话直说~')];
  function idleBehavior(){
    if(st!=='idle') return;
    if(drowsing()) return;      // 正在打哈欠/往下坐，别再叠一个蹦跳
    const pick = Math.random();
    /* 待机动作先抽一次：这是两形态各自的招牌动作（一形态变电饭锅、二形态荡秋千），
       不该被蹦跳/台词那套随机挤没了。抽中后 5.4s 整段演完，
       idleSeqBusy 会挡住下一次触发。
       v5.2 修正：v5.1 把读书写成 [.22,.36)，却排在 whale 的 pick<.45 秋千分支之后，
       结果二形态的 pick 全被秋千截走，读书自然触发率实际为 0（实测 pick=0.25/0.30
       都只出 swing）；同时 pick<.3 的 sway 分支两形态都走不到，成了死代码。
       现在先按形态吃掉专属动作，再用"剩余区间"归一化分给 sway/台词/伸懒腰/蹦跳。 */
    let rest;
    if(petForm === 'fish'){
      if(pick < .22){ petRiceIdle(); return; }
      if(pick < .36){ petReadIdle(); return; }
      rest = (pick - .36) / .64;
    }else{
      if(pick < .45){ petSwingIdle(); return; }
      if(pick < .57){ petReadIdle(); return; }
      rest = (pick - .57) / .43;
    }
    if(rest < .3){
      petSwayAct();
    } else if(rest < .62){
      notes(2);
      if(Math.random() < .5){
        if(Math.random() < .78) say(fishLine(FISH_LINES));
        else say('（' + fishLine(FISH_INNER) + '）', false, true);
      } else {
        say(Math.random()<.4 ? tips[Math.floor(Math.random()*tips.length)] : idleLines[Math.floor(Math.random()*idleLines.length)]);
      }
    } else if(rest < .85){
      petStretch();
    } else {
      petHop();
    }
  }
  (function idleLoop(){ setTimeout(()=>{ idleBehavior(); idleLoop(); }, 8000+Math.random()*8000); })();

  /* ---------- 打瞌睡 ---------- */
  let dozeT = 0, rollT = 0, sleepFlipped = false, waking = false, wakeT = null, wakeT2 = null, wakeT3 = null, wakeT4 = null, wakeT5 = null, wakeT6 = null, stretchT = null, groggyT = null, lastWakeAt = 0;
  /* 入睡前的四拍过渡（v5.2.1）。原来只有 900ms 的原地压矮 + 淡出淡入，
     等于"站着"直接换成"躺着"，没有"人是怎样睡下去的"。
     v5.1 补到两拍：站着打哈欠 → 坐地上犯困 → 躺下，但"站 → 坐""坐 → 躺"
     两个跨度过大，落位动画补不了，读起来还是跳。
     v5.2.1 各补一张中间姿态：打哈欠（1.3s）→ 屈膝跪坐下去（1.0s）
     → 坐地犯困（1.2s）→ 侧身倒下（1.0s）→ 躺好，整段 4.5s。 */
  let dozeP1 = 0, dozeP2 = 0, dozeP3 = 0, dozeP4 = 0;
  /* 入睡过渡的 2.7s 里 st 仍是 'idle'（还没真躺下），所以走路 / 待机动作 / 读书
     都有机会插进来，把人物从"半睡"状态拽走。统一用一个函数判。 */
  function drowsing(){
    return pet.classList.contains('drowsy-yawn') || pet.classList.contains('drowsy-bend') ||
      pet.classList.contains('drowsy-sit') || pet.classList.contains('drowsy-fall');
  }
  function clearDozeSeq(){
    clearTimeout(dozeP1); clearTimeout(dozeP2); clearTimeout(dozeP3); clearTimeout(dozeP4);
    dozeP1 = dozeP2 = dozeP3 = dozeP4 = 0;
    pet.classList.remove('drowsy-yawn', 'drowsy-bend', 'drowsy-sit', 'drowsy-fall');
  }
  function armSleep(){
    clearTimeout(sleepTimer); clearInterval(zzzT);
    // 伸懒腰/迷糊还没演完就被点/重新入睡：收掉，不要挂在待机状态上
    clearTimeout(stretchT); clearTimeout(groggyT);
    pet.classList.remove('wake-stretch', 'waking-groggy');
    clearDozeSeq();
    if(REDUCED) return;
    sleepTimer = setTimeout(()=>{
      if(st!=='idle' || Object.keys(tasks).length) return;
      // 有别的待机动作正在演（秋千/电饭锅/读书）就先让位，下一轮再睡
      idleSeqStop(false);
      // 第一拍：站着打哈欠
      pet.classList.add('drowsy-yawn');
      pet.classList.remove('show-bubble');
      dozeP1 = setTimeout(()=>{
        if(st !== 'idle'){ clearDozeSeq(); return; }
        // 第二拍：屈膝、重心下沉、手往身后撑（站 -> 坐的中间姿态）
        pet.classList.remove('drowsy-yawn');
        pet.classList.add('drowsy-bend');
        dozeP2 = setTimeout(()=>{
          if(st !== 'idle'){ clearDozeSeq(); return; }
          // 第三拍：坐在地上犯困
          pet.classList.remove('drowsy-bend');
          pet.classList.add('drowsy-sit');
          dozeP3 = setTimeout(()=>{
            if(st !== 'idle'){ clearDozeSeq(); return; }
            // 第四拍：侧身倒下（坐 -> 躺的中间姿态）
            pet.classList.remove('drowsy-sit');
            pet.classList.add('drowsy-fall');
            dozeP4 = setTimeout(()=>{
              if(st !== 'idle'){ clearDozeSeq(); return; }
              clearDozeSeq();
              enterSleep();
            }, 1000);
          }, 1200);
        }, 1000);
      }, 1300);
    }, 30000);
  }
  /* 真正躺下。原来是 armSleep 里内联的一大段，抽出来给"入睡三拍"的最后一步复用。 */
  function enterSleep(){
    st = 'sleep';
    // 睡眠不走 setSt，这里得自己写 data-st —— 睡姿图和八帧的切格都靠它
    pet.dataset.st = 'sleep';
    /* 躺下去这 900ms：dozing 让上一步的坐姿帧先淡出、睡姿层延迟 340ms 再淡入
       （见 app.css），叠上 petDoze 的压矮，读起来是"倒下去躺好"。 */
    pet.classList.add('sleep','dozing');
    pet.classList.remove('show-bubble');
    clearTimeout(dozeT);
    dozeT = setTimeout(()=>pet.classList.remove('dozing'), 900);
    sleepFlipped = false; svg.style.transform = '';
    zzzT = setInterval(()=>{
      const z = document.createElement('span'); z.className='zzz'; z.textContent = Math.random() < .2 ? 'Z' : 'z';
      // 两张睡姿都是左侧躺，z 从脑袋那边冒出来，不再按站姿的中上位置
      z.style.left = (12+Math.random()*12)+'%'; z.style.top = '34%';
      z.style.fontSize = (11+Math.random()*7)+'px';
      fx.appendChild(z); setTimeout(()=>z.remove(), 2500);
    }, 1800);
    armRoll();
  }
  /* 翻身（v4.1）：两形态各只有**一张**睡姿，没有 B 帧。所以不换图，翻的是整个 svg：
     scaleX 从 1 过渡到 -1，中间必然经过 0 —— 压扁、翻过去、再展开，看起来就是真的翻了个身。
     过渡 0.5s 写在 #petSvg 的 transition 上，和拖拽的倾斜共用同一个属性（拖拽时会临时置 none）。 */
  function armRoll(){
    clearTimeout(rollT);
    rollT = setTimeout(()=>{
      if(st !== 'sleep') return;
      sleepFlipped = !sleepFlipped;
      // 带上 --pet-scale：inline transform 会盖掉 CSS 里那条 scale(...)，翻身时不能把整体倍率弄丢
      svg.style.transform = (sleepFlipped ? 'scaleX(-1) ' : '') + 'scale(var(--pet-scale,1))';
      armRoll();
    }, 45000 + Math.random()*25000);
  }
  /* 唤醒（v5.1）：整段约 7.4s 七拍 —— 抽一下 → 睁眼（还躺着）→ 撑着坐起 → 揉眼睛 →
     跪着撑起来 → 站好 → 半睁眼揉头（迷糊）→ 伸懒腰。
     上一版每拍 650~1000ms，用户反馈"动作闪一下就过去了"：睁眼那一拍只有 950ms，
     还要和动画的 1.05s 抢时间，实际看到的就是一闪。现在每拍 1.1~1.7s，
     动画时长在 app.css 里同步放慢，帧与动画才咬得住。
     一秒内被碰第二次直接惊醒，跳过中间所有帧。 */
  function wake(){
    const now = Date.now();
    // 450ms 内被碰第二次才算"连点惊醒"。原来是 1200ms——hover 叫醒后过一秒再点一下，
    // 整段 7s 就被砍成"直接站好"，这也是用户说的"一瞬间"来源之一。
    if(st === 'sleep' && waking && now - lastWakeAt < 450){
      lastWakeAt = now;
      finishWake(true);
      return;
    }
    if(st === 'sleep' && !waking){
      lastWakeAt = now;
      waking = true;
      clearInterval(zzzT); clearTimeout(rollT); clearTimeout(dozeT);
      /* 已经飘出来的 z 得当场抹掉：它们各有 2.5s 生命期，只 clearInterval 的话，
         睁眼那一拍脸上还挂着两三个 z，像没醒干净。 */
      fx.querySelectorAll('.zzz').forEach(n=>n.remove());
      pet.classList.remove('dozing');
      pet.classList.add('waking');
      svg.style.transform = '';            // 翻身留下的镜像要先归位，否则站起来是反的
      sleepFlipped = false;
      const late = isLateNight();
      clearTimeout(wakeT); clearTimeout(wakeT2); clearTimeout(wakeT3);
      clearTimeout(wakeT4); clearTimeout(wakeT5); clearTimeout(wakeT6);
      // 0.6s 抽动（CSS 的 8 次 × 75ms）→ 之后每拍对齐 app.css 的动画时长
      // v5.3：睁眼之后补一拍"撑手坐起"（waking-push），原来躺着直接坐起来太利索
      wakeT = setTimeout(()=>{ if(st === 'sleep') pet.classList.add('waking-open'); }, 600);
      wakeT2 = setTimeout(()=>{
        if(st === 'sleep'){ pet.classList.remove('waking-open'); pet.classList.add('waking-push'); }
      }, 1850);
      wakeT3 = setTimeout(()=>{
        if(st === 'sleep'){ pet.classList.remove('waking-push'); pet.classList.add('waking-sit'); }
      }, 3100);
      wakeT4 = setTimeout(()=>{
        if(st === 'sleep'){ pet.classList.remove('waking-sit'); pet.classList.add('waking-rub'); }
      }, 4350);
      wakeT5 = setTimeout(()=>{
        if(st === 'sleep'){ pet.classList.remove('waking-rub'); pet.classList.add('waking-rise'); }
      }, 5650);
      wakeT6 = setTimeout(()=>{
        if(st === 'sleep'){ pet.classList.remove('waking-rise'); finishWake(false, late); }
      }, 6850);
      return;
    }
    armSleep();      // 醒着时的任何交互，只把睡眠计时往后推
  }
  function finishWake(twice, late){
    clearTimeout(wakeT); clearTimeout(wakeT2); clearTimeout(wakeT3);
    clearTimeout(wakeT4); clearTimeout(wakeT5); clearTimeout(wakeT6);
    const wasSleeping = st === 'sleep';
    if(wasSleeping){
      st = 'idle'; pet.dataset.st = 'idle';
      pet.classList.remove('sleep','waking','waking-open','waking-push','waking-sit','waking-rub','waking-rise','waking-up','dozing');
      pet.classList.add('wake-in');
      setTimeout(()=>pet.classList.remove('wake-in'), 430);
      notes(1);
      if(twice) say(t('醒了醒了'));
      else if(late) say(t('……几点了'));
      else say(t('唔…醒了'));
    }
    waking = false;
    armSleep();
    /* 站好之后还有两拍，都挂在这里：
       ① 迷糊（v5.1）：半睁着眼揉后脑勺 1.15s —— 从"跪起"直接跳到"举手伸懒腰"
          中间什么都没，读起来像瞬移过去就开始伸了。
       ② 伸懒腰：换成举手的整身帧。
       必须挂在 finishWake 之后——上一版把定时器写进 wake()，结果被这里的 clearTimeout 清掉，
       整段只剩"站着不动"（对照板上第⑥⑦格看着一模一样就是这个原因）。 */
    if(wasSleeping){
      clearTimeout(stretchT); clearTimeout(groggyT);
      groggyT = setTimeout(()=>{
        if(st !== 'idle' || pet.classList.contains('eating')) return;
        pet.classList.add('waking-groggy');
        setTimeout(()=>pet.classList.remove('waking-groggy'), 1150);
      }, 320);
      stretchT = setTimeout(()=>{
        if(st !== 'idle' || pet.classList.contains('eating')) return;
        pet.classList.remove('waking-groggy');
        pet.classList.add('wake-stretch');
        setTimeout(()=>pet.classList.remove('wake-stretch'), 1150);
      }, 1620);
    }
  }
  function isLateNight(){
    const h = new Date().getHours();
    return h >= 23 || h < 6;
  }
  armSleep();

  /* ---------- 摸头（v4.1）：要"真的在揉"，不是指针蹭一下 ----------
     旧实现只要指针在头部区域移动就说话，摸一次和摸十次看起来一样。
     现在要求：3 次方向反转，或累计 90px 位移，才算在揉。 */
  let headCd = 0, headDir = 0, headRev = 0, headDx = 0, headLastX = null, headPatT = 0;
  const HEAD_ZONE = 0.42;
  function inHeadZone(e){
    const r = pet.getBoundingClientRect();
    return e.clientY - r.top < r.height * HEAD_ZONE && e.clientX >= r.left - 6 && e.clientX <= r.right + 6;
  }
  function petPat(){
    const now = Date.now();
    idleSeqStop(false);   // 同上：摸头不该和"捧着书/荡秋千"并存
    pet.classList.add('petting');
    setTimeout(()=>pet.classList.remove('petting'), 1200);
    for(let i=0;i<3;i++) spawn('up', {left:(36+Math.random()*28)+'%', top:'18%', color:'#D79AA6', fontSize:'17px', animationDelay:(i*.18)+'s'}, 1700, '♡');
    if(now - headPatT < 4000){
      // 连着揉第二次就是骚扰了：收手
      say(t('够了啊'), false);
      headCd = now + 8000;
      pet.classList.add('annoyed');
      setTimeout(()=>pet.classList.remove('annoyed'), 900);
    }else{
      say(fishLine(FISH_REACT), false);
      headCd = now + 2000;
    }
    headPatT = now;
    armSleep();        // 被摸也算"有人在"，睡眠计时往后推
  }
  pet.addEventListener('pointermove', e=>{
    if(REDUCED) return;
    if(st !== 'idle' || !inHeadZone(e)){ headLastX = null; headRev = 0; headDx = 0; return; }
    const now = Date.now();
    if(headLastX != null){
      const dx = e.clientX - headLastX;
      if(Math.abs(dx) >= 6){
        const dir = dx > 0 ? 1 : -1;
        if(headDir && dir !== headDir) headRev++;
        headDir = dir; headDx += Math.abs(dx);
      }
    }
    headLastX = e.clientX;
    if(now < headCd) return;
    if(headRev >= 3 || headDx >= 90){ headRev = 0; headDx = 0; petPat(); }
  });
  pet.addEventListener('pointerleave', ()=>{ headLastX = null; headRev = 0; headDx = 0; });

  /* ---------- 拖拽挪位（位置记忆） ---------- */
  let drag=null, lastX=0, lastT=0, dragVX=0;
  pet.addEventListener('pointerdown', e=>{
    if(pet.classList.contains('min')) return;
    if(e.button!==0) return;
    /* 迷你卡 / 徽标 / 提示条 / 食物栏 / 右键菜单都是 #pet 的**子节点**。
       点它们时若照常 setPointerCapture(e.pointerId)，后续 pointerup 与由它派生的
       click 会被重定向到 #pet 本体 —— 按钮自己的 click 永远收不到，确认卡就成了
       「点了没反应、什么都没执行」。这不是动画偏移，也不是测试装置的局限，
       是真实的产品缺陷（用户连续两轮实测复现）。
       只有按在桌宠本体（SVG / 空白处）上才启用拖拽与指针捕获。 */
    if(e.target && e.target.closest &&
       e.target.closest('.pet-mc, .pet-badge, .pet-tip, .pet-food, .pet-ctx')) return;
    if(st === 'sleep'){ wake(); return; }   // 睡着时按一下只是叫醒，别顺手把鱼拖走
    wake();
    const r = pet.getBoundingClientRect();
    pet.style.left = r.left+'px'; pet.style.top = r.top+'px';
    pet.style.right = 'auto'; pet.style.bottom = 'auto';
    drag = {x:e.clientX, y:e.clientY, moved:false};
    lastX = e.clientX; lastT = performance.now();
    clearTimeout(patT);
    patT = setTimeout(()=>{ if(drag && !drag.moved && st==='idle' && !pet.classList.contains('dizzy')) patFx(); }, 1500);
    try{ pet.setPointerCapture(e.pointerId); }catch(_){}
  });
  pet.addEventListener('pointermove', e=>{
    if(!drag) return;
    const dx=e.clientX-drag.x, dy=e.clientY-drag.y;
    if(Math.hypot(dx,dy)>4){ drag.moved=true; pet.classList.add('dragging'); clearTimeout(patT); }
    if(drag.moved){
      /* 先夹住再写：原来直接加减位移，甩到屏幕外就整只不见了（松手才夹回来，
         拖动过程中人是懵的）。留 35%/65% 在视口内，最多探出半个身子。 */
      const pw = pet.offsetWidth, ph = pet.offsetHeight;
      const nx = parseFloat(pet.style.left) + (e.clientX - drag.x);
      const ny = parseFloat(pet.style.top) + (e.clientY - drag.y);
      pet.style.left = Math.max(-pw * 0.35, Math.min(innerWidth - pw * 0.65, nx)) + 'px';
      pet.style.top = Math.max(-ph * 0.15, Math.min(innerHeight - ph * 0.55, ny)) + 'px';
      setView('side'); setFacing(e.clientX >= drag.x ? true : false);   // 拖拽侧身朝向拖动方向（原版行为）
      drag.x=e.clientX; drag.y=e.clientY;
      const now = performance.now(), vx=(e.clientX-lastX)/Math.max(now-lastT,1);
      lastX=e.clientX; lastT=now;
      svg.style.transition='none';
      /* 系数 36/上限 16° 太冲：vx 单位是 px/ms，甩到 1600px/s 就顶格，正常一甩就满。
         压到 22/12° 之后倾斜只在大幅甩动时出现，小范围挪位几乎不歪。 */
      svg.style.transform = `rotate(${Math.max(-12, Math.min(12, vx*22))}deg)`;
      dragVX = vx * 1000;   // px/s，松手后当惯性初速
      if(!REDUCED){
        if(Math.abs(vx) > 1.6) wobble += Math.abs(vx)*3; else wobble = Math.max(0, wobble-0.6);
        if(wobble > 26 && !pet.classList.contains('dizzy')) enterDizzy();
        if(pet.classList.contains('dizzy') && wobble > 60 && dizzyStage === 1){
          dizzyStage = 2; say(t('再晃要吐了🫠'), true);
          for(let i=0;i<5;i++) spawn('up',{left:(22+i*14)+'%',top:'10%',animationDelay:(i*.1)+'s',color:'#D6B27C'},1700,'★');
        }
      }
    }
  });
  pet.addEventListener('pointerup', ()=>{
    clearTimeout(patT);
    if(drag && drag.moved){
      pet.dataset.dragged='1';
      /* 先把过渡恢复、下一帧再清倾角。原来在同一帧里 transition='' 紧接着 transform=''，
         浏览器视为瞬回，松手那一下的"顿"就是这么来的。 */
      svg.style.transition='';
      requestAnimationFrame(()=>{ svg.style.transform=''; });
      setView('front'); setFacing(false); petReadPos();
      /* 惯性滑行：把松手速度交给行走控制器，它自己会减速停稳，不用另写一套 */
      const ax = Math.max(-600, Math.min(600, dragVX));
      if(Math.abs(ax) > 160 && st === 'idle'){
        petVX = ax;
        petTargetX = petClampX(petX + ax * 0.28);
        petRestUntil = 0;
      }
      if(Math.random() < .5) say(fishLine(FISH_DRAG));     // 原版：松手 50% 概率说一句
      try{ localStorage.setItem('ek-pet-pos', JSON.stringify({x:pet.style.left, y:pet.style.top})); }catch(_){}
      dragVX = 0;
      /* 落地：和行走停稳共用一套压缩回弹，时长按拖动幅度算不了，固定 220ms 够用 */
      pet.classList.add('land');
      setTimeout(()=>pet.classList.remove('land'), 220);
    }
    pet.classList.remove('dragging');
    drag=null;
  });
  try{
    const pos = JSON.parse(localStorage.getItem('ek-pet-pos')||'null');
    if(pos && pos.x && pos.y){ pet.style.left=pos.x; pet.style.top=pos.y; pet.style.right='auto'; pet.style.bottom='auto'; }
  }catch(_){}
  setPetForm(petForm, true);   // 恢复上次的形态（静默，不打断开场问候）
  /* 手动触发一次待机动作：?pet-idle=rice / swing。只做验收和演示用，
     正常跑还是由 idleLoop 按概率抽 —— 不然每次开页面都固定演同一个动作。 */
  try{
    const forcedIdle = new URLSearchParams(location.search).get('pet-idle');
    if(forcedIdle && IDLE_SEQS[forcedIdle]) setTimeout(()=>petIdleSeq(forcedIdle), 2600);
  }catch(_){}

  /* ---------- 开场问候 ---------- */
  setTimeout(()=>{
    if(st!=='idle') return;
    if(document.body.classList.contains('pet-gone')) return;   // 已被彻底隐藏就不开口
    // 有人设了昵称就带上：问候是唯一适合直呼其名的场景
    const greet = ekGreetText();
    say(greet);
    petGreetWeather(greet);   // 天气开着就补一句（不阻塞上面这句）
  }, 1200);
})();


