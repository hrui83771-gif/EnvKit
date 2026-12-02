/* 今日饭票：桌宠养成面板。
 *
 * 数据在服务端（/api/pet/stat）而不是 localStorage —— 手机端是另一个浏览器上下文，
 * 只有服务端才能让两端看到同一份进度。
 *
 * 埋点方式：不碰业务代码，只在 document 上做一次点击委托 + 鱼的双击。
 * 代价是「点下去即算完成」（请求失败也算），但每天上限 6 碗，刷不出更多。
 */
(function () {
  'use strict';

  var FIXED = [
    { id: 'check', name: '体检一次', hint: '点顶栏的「检测」跑一遍自检', sel: '#btn-check' },
    { id: 'boot', name: '启动一次', hint: '把前后端一键跑起来', sel: '#btn-quick-both' },
    { id: 'play', name: '陪它玩一次', hint: '双击右下角那只鱼', dbl: true }
  ];
  var POOL = [
    { id: 'docs', name: '翻一页文档', hint: '打开使用文档看一小节', sel: '[data-open-docs]' },
    { id: 'audit', name: '看一眼审计', hint: '打开「操作审计」', sel: '[data-panel="audit"]' },
    { id: 'heal', name: '看一眼自愈', hint: '打开「自愈态势」', sel: '[data-panel="heal"]' },
    { id: 'export', name: '导出一次配置', hint: '把当前配置存一份备份', sel: '#btn-cfg-export' },
    { id: 'update', name: '查一次更新', hint: '看看有没有新版本', sel: '#btn-s-upd-check' },
    { id: 'ai', name: '跟 AI 说句话', hint: '打开 AI 抽屉聊一句', sel: '[data-panel="ai"]' }
  ];

  var stat = { rice: 0, goal: 20, perDay: 6, today: 0, done: [], claimed: [], todayKey: '', canEvolve: false };
  var pushed = {};      // 本页已上报过的任务，避免重复 POST
  var panel, listEl, barEl;

  function $(id) { return document.getElementById(id); }

  /* 同一天刷新页面，抽到的三个随机任务必须不变 —— 用日期当种子洗牌。 */
  function pickDaily(pool, day, n) {
    var arr = pool.slice(), h = 0, i, j, tmp;
    for (i = 0; i < day.length; i++) h = (h * 31 + day.charCodeAt(i)) >>> 0;
    for (i = arr.length - 1; i > 0; i--) {
      h = (h * 1103515245 + 12345) >>> 0;
      j = h % (i + 1);
      tmp = arr[i]; arr[i] = arr[j]; arr[j] = tmp;
    }
    return arr.slice(0, n);
  }

  function dayKey() {
    var d = new Date();
    var m = String(d.getMonth() + 1), dd = String(d.getDate());
    return d.getFullYear() + '-' + (m.length < 2 ? '0' + m : m) + '-' + (dd.length < 2 ? '0' + dd : dd);
  }

  function tasks() {
    return FIXED.concat(pickDaily(POOL, dayKey(), 3));
  }

  function idxOf(arr, id) { return arr.indexOf(id); }

  function refreshSub() {
    var txt = '今天 ' + stat.today + '/' + stat.perDay + ' · 累计 ' + stat.rice + '/' + stat.goal;
    var a = $('btn-rice-sub');
    if (a) a.textContent = txt;
    var b = $('rice-sub');
    if (b) b.textContent = txt;
  }

  /* ---------- 页签 ---------- */
  var curTab = 'rice';
  function setTab(name) {
    curTab = name;
    var tabs = panel.querySelectorAll('[data-rtab]');
    for (var i = 0; i < tabs.length; i++) {
      var on = tabs[i].getAttribute('data-rtab') === name;
      tabs[i].classList.toggle('on', on);
      tabs[i].setAttribute('aria-selected', on ? 'true' : 'false');
    }
    var panes = panel.querySelectorAll('[data-rpane]');
    for (var j = 0; j < panes.length; j++) {
      panes[j].hidden = panes[j].getAttribute('data-rpane') !== name;
    }
    if (name === 'look') syncLook();
  }

  /* ---------- 外观页：只是桌宠状态的镜子，不自己存任何值 ---------- */
  function syncLook() {
    var pet = window.ekPet;
    if (!pet || !pet.state) return;
    var s = pet.state();

    var forms = panel.querySelectorAll('[data-rform]');
    for (var i = 0; i < forms.length; i++) {
      forms[i].classList.toggle('on', forms[i].getAttribute('data-rform') === s.form);
    }
    var sizes = panel.querySelectorAll('[data-rsize]');
    for (var j = 0; j < sizes.length; j++) {
      sizes[j].classList.toggle('on', sizes[j].getAttribute('data-rsize') === s.size);
    }
    var modes = panel.querySelectorAll('[data-rmode]');
    for (var k = 0; k < modes.length; k++) {
      modes[k].classList.toggle('on', modes[k].getAttribute('data-rmode') === s.mode);
    }
    var pass = $('rice-pass');
    if (pass) pass.checked = !!s.pass;

    // 没进化过就不给切，锁着；点一下不是没反应，而是跳回饭票页告诉他差多少
    var lock = $('rice-lock');
    if (lock) lock.hidden = !!stat.evolved;
    var wb = panel.querySelector('[data-rform="whale"]');
    if (wb) wb.classList.toggle('locked', !stat.evolved);
  }

  function nudgeRice() {
    setTab('rice');
    var hint = $('rice-hint');
    if (hint) {
      hint.textContent = '还差 ' + Math.max(0, stat.goal - stat.rice) + ' 碗就能解锁进化形态';
      hint.classList.add('rice-hint-hl');
      setTimeout(function () { hint.classList.remove('rice-hint-hl'); }, 2200);
    }
  }

  function render() {
    if (!panel) return;
    $('rice-today').textContent = stat.today;
    $('rice-total').textContent = stat.rice;
    $('rice-left').textContent = Math.max(0, stat.goal - stat.rice);

    if (barEl) {
      barEl.innerHTML = '';
      for (var i = 0; i < stat.goal; i++) {
        var g = document.createElement('i');
        g.className = 'rice-g' + (i < stat.rice ? ' on' : '');
        barEl.appendChild(g);
      }
    }

    var all = tasks();
    listEl.innerHTML = '';
    all.forEach(function (task, i) {
      var done = idxOf(stat.done, task.id) >= 0;
      var claimed = idxOf(stat.claimed, task.id) >= 0;
      var fixed = i < FIXED.length;

      var row = document.createElement('div');
      row.className = 'rice-item' + (fixed ? ' fixed' : '') + (claimed ? ' claimed' : '');

      var tag = document.createElement('span');
      tag.className = 'rice-tag';
      tag.textContent = claimed ? '✓' : String(i + 1);

      var info = document.createElement('div');
      info.className = 'rice-info';
      var b = document.createElement('b');
      b.textContent = task.name;
      var sp = document.createElement('span');
      sp.textContent = task.hint;
      info.appendChild(b); info.appendChild(sp);

      var act = document.createElement('button');
      act.className = 'rice-act' + (claimed ? ' done' : done ? ' ready' : '');
      if (claimed) {
        act.textContent = '已领';
        act.disabled = true;
      } else if (done) {
        act.textContent = '收进碗';
        act.addEventListener('click', function () { claim(task.id); });
      } else {
        act.textContent = '待完成';
        act.addEventListener('click', function () {
          var target = task.sel ? document.querySelector(task.sel) : null;
          if (target) { target.click(); }
          close();
        });
      }

      row.appendChild(tag); row.appendChild(info); row.appendChild(act);
      listEl.appendChild(row);
    });

    var hint = $('rice-hint'), evo = $('rice-evo');
    if (stat.rice >= stat.goal) {
      evo.hidden = false;
      hint.textContent = '攒够了，可以让它进化成鲸鱼娘';
    } else {
      evo.hidden = true;
      hint.textContent = '每天最多领 ' + stat.perDay + ' 碗，还差 ' + (stat.goal - stat.rice) + ' 碗';
    }
    refreshSub();
  }

  function apply(data) {
    if (!data) return;
    stat.rice = data.rice || 0;
    stat.goal = data.goal || 20;
    stat.perDay = data.perDay || 6;
    stat.today = data.today || 0;
    stat.done = data.done || [];
    stat.claimed = data.claimed || [];
    stat.canEvolve = !!data.canEvolve;
    render();
  }

  function load() {
    return fetch('/api/pet/stat', { credentials: 'same-origin' })
      .then(function (r) { return r.json(); })
      .then(apply)
      .catch(function () { render(); });
  }

  function post(body) {
    return fetch('/api/pet/stat', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body)
    }).then(function (r) { return r.json(); });
  }

  /* 任务完成：只上报一次，之后本页不再重复计数。 */
  function markDone(id) {
    if (!id || pushed[id]) return;
    if (idxOf(stat.done, id) >= 0) { pushed[id] = 1; return; }
    pushed[id] = 1;
    post({ action: 'done', id: id }).then(function (res) {
      if (res && res.done) apply(res);
      else if (res && res.stat) apply(res.stat);
      else load();
    }).catch(function () {});
  }

  function claim(id) {
    post({ action: 'claim', id: id }).then(function (res) {
      var s = res && res.stat ? res.stat : res;
      if (s && s.rice !== undefined) apply(s);
      if (res && res.error) { load(); return; }
      /* 领到的不直接吃：先盛进碗里，双击桌宠打开投喂面板、点🍚才真正吃。
         这样"领饭"和"喂饭"是两个动作，碗里剩多少也看得见。 */
      var pet = window.ekPet;
      if (pet && pet.addBowl) pet.addBowl(1);
      if (pet && pet.say) pet.say('给你盛碗里了，双击我点 🍚 喂我');
      if (pet && pet.confetti) pet.confetti();
    }).catch(function () {});
  }

  function evolve() {
    post({ action: 'evolve' }).then(function (res) {
      var s = res && res.stat ? res.stat : res;
      if (s && s.rice !== undefined) apply(s);
      var pet = window.ekPet;
      if (pet && pet.form) pet.form('whale');
      if (pet && pet.confetti) pet.confetti();
      if (pet && pet.say) pet.say('进化完成，以后换我帮你盯着');
    }).catch(function () {});
  }

  function open() {
    panel.hidden = false;
    document.body.style.overflow = 'hidden';
    load();
    if (curTab === 'look') syncLook();
  }

  function close() {
    panel.hidden = true;
    document.body.style.overflow = '';
  }

  function init() {
    panel = $('rice-panel');
    listEl = $('rice-list');
    barEl = $('rice-bar');
    if (!panel) return;

    var btn = $('btn-rice');
    if (btn) btn.addEventListener('click', function (e) { e.stopPropagation(); open(); });
    $('rice-close').addEventListener('click', close);
    panel.addEventListener('click', function (e) { if (e.target === panel) close(); });
    document.addEventListener('keydown', function (e) { if (e.key === 'Escape' && !panel.hidden) close(); });
    $('rice-evo').addEventListener('click', evolve);

    // 点击委托：业务代码一个字都不改，只在捕获阶段先记一笔
    document.addEventListener('click', function (e) {
      var all = tasks();
      for (var i = 0; i < all.length; i++) {
        var tk = all[i];
        if (!tk.sel) continue;
        if (e.target && e.target.closest && e.target.closest(tk.sel)) markDone(tk.id);
      }
    }, true);

    var petEl = $('pet');
    if (petEl) petEl.addEventListener('dblclick', function () { markDone('play'); });

    /* 页签 */
    panel.addEventListener('click', function (e) {
      var tb = e.target.closest && e.target.closest('[data-rtab]');
      if (tb) setTab(tb.getAttribute('data-rtab'));
    });

    /* 外观页三个分段 + 穿透开关。改动直接落到桌宠身上，面板不关。 */
    var formBox = $('rice-seg-form');
    if (formBox) formBox.addEventListener('click', function (e) {
      var b = e.target.closest && e.target.closest('button');
      if (!b) return;
      var f = b.getAttribute('data-rform');
      if (f === 'whale' && !stat.evolved) { nudgeRice(); return; }
      if (window.ekPet) window.ekPet.form(f, true);
      syncLook();
    });

    var sizeBox = $('rice-seg-size');
    if (sizeBox) sizeBox.addEventListener('click', function (e) {
      var b = e.target.closest && e.target.closest('button');
      if (!b) return;
      if (window.ekPet) window.ekPet.size(b.getAttribute('data-rsize'), true);
      syncLook();
    });

    var modeBox = $('rice-seg-mode');
    if (modeBox) modeBox.addEventListener('click', function (e) {
      var b = e.target.closest && e.target.closest('button');
      if (!b) return;
      if (window.ekPet) window.ekPet.mode(b.getAttribute('data-rmode'), true);
      syncLook();
    });

    var pass = $('rice-pass');
    if (pass) pass.addEventListener('change', function () {
      if (window.ekPet) window.ekPet.pass(pass.checked);
      syncLook();
    });

    // 桌宠那边状态一变（右键菜单、键盘、别处调用），面板跟着刷新
    if (window.ekPet && window.ekPet.onChange) window.ekPet.onChange(syncLook);

    load();
    setInterval(load, 60000);   // 跨天或换端领过之后，摘要还能自己追上
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();

  window.ekRice = { open: open, close: close, load: load, stat: function () { return stat; } };
})();
