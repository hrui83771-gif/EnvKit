/* ---------- Ctrl+K 命令面板：只索引真实存在的控件 ----------
   索引不是手写清单，是打开面板时现扫 DOM：主导航、带 id 的按钮、各面板的
   章节标题、以及 EKTour 的 11 步导览。因此条目数量会随界面真实变化，
   「搜到却点不到」在结构上不可能出现。

   执行动作只有两种：goto(panel) / el.click()。点的是页面上本来就在的控件，
   破坏性操作照样弹 postConfirm、照样吃服务端 428 —— 命令面板不是新的权限入口，
   也没有任何「按名字执行任意命令」的能力。AI 工具清单刻意不进索引。 */
(function(){
  var box = null, input = null, list = null, countEl = null;
  var all = [], filtered = [], sel = 0, keySource = 'none';

  function ic(n, s){ return typeof ekIcon === 'function' ? ekIcon(n, s) : ''; }
  function txt(el){ return (el.textContent || '').trim().replace(/\s+/g, ' ').slice(0, 60); }
  function panelOf(el){
    var p = el.closest ? el.closest('.panel') : null;
    return p && /^panel-/.test(p.id) ? p.id.slice(6) : '';
  }
  function excluded(el){
    if(el.closest('#onboard') || el.closest('#ek-cmd') || el.closest('#ek-cfgdiff')) return true;
    if(el.hasAttribute && el.hasAttribute('data-food')) return true;   // 桌宠投喂不是功能控件
    return false;
  }

  function collect(){
    var out = [];
    document.querySelectorAll('.nav[data-panel]').forEach(function(el){
      var s = txt(el); if(!s) return;
      var pn = el.getAttribute('data-panel');
      out.push({group:'page', glabel:t('页面'), text:s, hint:pn,
        sel:'.nav[data-panel="' + pn + '"]',
        icon:'chevron-right', act:function(){ goto(pn); }});
    });
    // 独立文档页入口：侧栏导航与关于按钮都带 data-open-docs。
    // 只收一次，避免同一个入口在「页面」和「操作」两组里重复出现。
    document.querySelectorAll('[data-open-docs]').forEach(function(el){
      var s = txt(el); if(!s) return;
      out.push({group:'page', glabel:t('页面'), text:s, hint:'docs',
        sel:'[data-open-docs]', icon:'chevron-right',
        act:function(){ if(window.ekOpenDocs) window.ekOpenDocs(); else el.click(); }});
    });
    document.querySelectorAll('button[id]').forEach(function(el){
      if(excluded(el) || el.disabled || el.hasAttribute('data-open-docs')) return;
      var s = txt(el);
      if(!s || !/[\u4e00-\u9fa5A-Za-z0-9]/.test(s)) return;
      var pn = panelOf(el);
      out.push({group:'act', glabel:t('操作'), text:s,
        hint:pn ? t('所在页面：{0}', pn) : el.id,
        sel:'#' + el.id,
        icon:'corner-down-left', act:function(){ if(pn) goto(pn); el.click(); }});
    });
    /* 设置项：这两类都不是「控件」，上面三次扫描都看不见它们——
       label[for] 是纯文本 + for 属性，.set-field 里的名字是个 <b>。
       所以 Ctrl+K 搜「端口」「日志保留」「摘要」永远零命中，用户只能
       自己点 tab 再滚到底。它们都指向真实输入框，索引进来不会出现
       「搜到却点不到」；跳转顺便切 tab、滚到可见、聚焦并闪一下。 */
    function focusField(host, pn, input){
      return function(){
        if(pn) goto(pn);
        var paneEl = host.closest ? host.closest('.cfg-pane') : null;
        var pane = paneEl ? paneEl.getAttribute('data-set-pane') : '';
        if(pane && typeof ekSetPane === 'function') ekSetPane(pane);
        try{ host.scrollIntoView({block:'center', behavior:'auto'}); }catch(e){}
        if(!input) return;
        try{ input.focus({preventScroll:true}); }catch(e){ try{ input.focus(); }catch(_){} }
        input.classList.add('flash');
        setTimeout(function(){ input.classList.remove('flash'); }, 1300);
      };
    }
    function fieldHint(pn, host){
      // 页面名取导航按钮上的现成文案：它已经过 i18n，不用再拼一份翻译表
      var navEl = document.querySelector('.nav[data-panel="' + pn + '"]');
      var page = navEl ? txt(navEl) : pn;
      var card = host.closest ? host.closest('.set-card') : null;
      var cardEl = card ? card.querySelector('.set-card-head .t') : null;
      var cardT = cardEl ? txt(cardEl) : '';
      return page + (cardT ? ' · ' + cardT : '');
    }
    document.querySelectorAll('.panel label[for]').forEach(function(el){
      var input = document.getElementById(el.getAttribute('for'));
      if(!input || excluded(el)) return;      // 指不到真实控件的标签不进索引
      var s = txt(el); if(!s) return;
      var pn = panelOf(el);
      if(!pn) return;
      out.push({group:'field', glabel:t('设置项'), text:s,
        hint: fieldHint(pn, el), sel:'#' + input.id,
        icon:'settings', act: focusField(el, pn, input)});
    });
    document.querySelectorAll('.panel .set-field').forEach(function(el){
      var b = el.querySelector('.set-flabel b'); if(!b) return;
      var input = el.querySelector('input,select,textarea'); if(!input) return;
      var s = txt(b); if(!s) return;
      var pn = panelOf(el);
      if(!pn) return;
      var it = {group:'field', glabel:t('设置项'), text:s,
        hint: fieldHint(pn, el), icon:'settings', act: focusField(el, pn, input)};
      if(input.id) it.sel = '#' + input.id;
      out.push(it);
    });
    document.querySelectorAll('.panel h2, .panel h3').forEach(function(el){
      var s = txt(el), pn = panelOf(el);
      if(!s || !pn || el.closest('#onboard')) return;
      out.push({group:'sec', glabel:t('章节'), text:s, hint:t('所在页面：{0}', pn),
        icon:'list', act:function(){ goto(pn); el.scrollIntoView({block:'center', behavior:'auto'}); }});
    });
    if(window.EKTour && Array.isArray(window.EKTour.STEPS)){
      out.push({group:'tour', glabel:t('导览'),
        text:t('跟着做一遍：{0} 步控件教学', window.EKTour.STEPS.length),
        hint:'EKTour', icon:'command',
        act:function(){ if(window.EKTour.start) window.EKTour.start(); }});
    }
    return out;
  }

  function build(){
    box = document.createElement('div');
    box.className = 'modal';
    box.id = 'ek-cmd';
    box.innerHTML =
      '<div class="mbox ekcp-box">' +
        '<div class="ekcp-search">' + ic('search', 18) +
          '<input id="ekcp-q" type="text" autocomplete="off" spellcheck="false" placeholder="' +
            esc(t('搜索页面、按钮、章节…')) + '" />' +
          '<kbd>Ctrl K</kbd>' +
        '</div>' +
        '<div class="ekcp-list" id="ekcp-list"></div>' +
        '<div class="mfoot ekcp-foot">' +
          '<span class="hint" id="ekcp-count"></span>' +
          '<span class="ekcp-keys">' + ic('corner-down-left', 14) + esc(t('打开')) +
            ' · ↑↓ ' + esc(t('选择')) + ' · Esc ' + esc(t('关闭')) + '</span>' +
        '</div>' +
      '</div>';
    document.body.appendChild(box);
    input = document.getElementById('ekcp-q');
    list = document.getElementById('ekcp-list');
    countEl = document.getElementById('ekcp-count');

    input.addEventListener('input', function(){ sel = 0; render(); });
    input.addEventListener('keydown', function(ev){
      if(ev.key === 'ArrowDown'){ ev.preventDefault(); sel = Math.min(sel + 1, filtered.length - 1); render(); }
      else if(ev.key === 'ArrowUp'){ ev.preventDefault(); sel = Math.max(sel - 1, 0); render(); }
      else if(ev.key === 'Enter'){ ev.preventDefault(); runIndex(sel); }
    });
    list.addEventListener('click', function(ev){
      var row = ev.target.closest && ev.target.closest('[data-i]');
      if(row) runIndex(Number(row.getAttribute('data-i')));
    });
    box.addEventListener('click', function(ev){ if(ev.target === box) close(); });
  }

  function render(){
    var q = (input.value || '').trim().toLowerCase();
    if(!q){
      filtered = all.slice(0, 60);
    } else if(window.fuzzysort && typeof fuzzysort.go === 'function'){
      /* 打分匹配，不是子串匹配：控件名和我们嘴里的叫法经常不是一个词序——
         「设代理」要能命中「HTTP 代理」，「思考」要能命中「推理强度」。
         子串匹配在这两例上都是空的，而用户只会得出「搜索坏了」的结论。 */
      filtered = fuzzysort.go(q, all, {keys: ['text', 'hint', 'glabel'], limit: 60})
                         .map(function(r){ return r.obj; });
    } else {
      // fuzzysort 没加载上时退回子串：少点聪明劲，但搜索框不能变成摆设
      filtered = all.filter(function(it){
        return (it.text + ' ' + it.hint + ' ' + it.glabel).toLowerCase().indexOf(q) >= 0;
      }).slice(0, 60);
    }
    if(sel >= filtered.length) sel = Math.max(0, filtered.length - 1);
    var html = '', lastGroup = '';
    filtered.forEach(function(it, i){
      if(it.group !== lastGroup){
        html += '<div class="ekcp-grp">' + esc(it.glabel) + '</div>';
        lastGroup = it.group;
      }
      html += '<div class="ekcp-row' + (i === sel ? ' on' : '') + '" data-i="' + i + '">' +
        '<span class="ekcp-ic">' + ic(it.icon, 16) + '</span>' +
        '<span class="ekcp-tx"><b>' + esc(it.text) + '</b><small>' + esc(it.hint) + '</small></span>' +
        '<span class="ekcp-go">' + ic('arrow-right', 14) + '</span></div>';
    });
    if(!filtered.length) html = '<div class="ekcp-empty">' + esc(t('没有匹配的控件')) + '</div>';
    list.innerHTML = html;
    countEl.textContent = t('共 {0} 项可跳转的控件', all.length);
    var on = list.querySelector('.ekcp-row.on');
    if(on && on.scrollIntoView) on.scrollIntoView({block:'nearest'});
  }

  function open(){
    if(!box) build();
    all = collect();
    filtered = all.slice();
    sel = 0;
    input.value = '';
    render();
    box.classList.add('show');
    setTimeout(function(){ try{ input.focus(); }catch(e){} }, 0);
  }
  function close(){ if(box) box.classList.remove('show'); }
  function toggle(){ if(box && box.classList.contains('show')) close(); else open(); }

  function runIndex(i){
    var it = filtered[i];
    if(!it) return;
    close();
    // 先收面板再执行：否则目标控件可能被自己的遮罩挡住（真实点不到）
    setTimeout(function(){ try{ it.act(); }catch(e){} }, 0);
  }

  function bindKeys(){
    if(!window.hotkeys) return false;
    // hotkeys-js 默认在输入框里不触发任何键；这里只放行带 Ctrl/Cmd 的组合键，
    // 保证在搜索框里按 Ctrl+K 也能重新聚焦，同时不抢普通输入。
    window.hotkeys.filter = function(ev){
      var el = ev.target || ev.srcElement, tag = el && el.tagName;
      if(tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (el && el.isContentEditable))
        return !!(ev.ctrlKey || ev.metaKey);
      return true;
    };
    window.hotkeys('ctrl+k, command+k', function(ev){
      ev.preventDefault(); toggle(); return false;
    });
    keySource = 'hotkeys';
    return true;
  }

  if(!bindKeys()){
    // 库没加载时保留最基本的可用性；CDP 会单独断言全局 hotkeys 必须存在，
    // 所以这条降级不会把「vendor 没嵌进 exe」掩盖过去。
    keySource = 'fallback';
    document.addEventListener('keydown', function(ev){
      if((ev.ctrlKey || ev.metaKey) && String(ev.key).toLowerCase() === 'k'){
        ev.preventDefault(); toggle();
      }
    });
  }

  // 顶栏那颗长得像搜索框的按钮只是本面板的可见入口；点它永远「打开」，
  // 不用 toggle，免得面板已开着时点一下反而关掉（键盘 Ctrl+K 仍是切换）。
  document.addEventListener('click', function(ev){
    var b = ev.target && ev.target.closest ? ev.target.closest('#btn-search') : null;
    if(b){ ev.preventDefault(); open(); }
  });

  window.EKCmd = {
    open: open, close: close, toggle: toggle, runIndex: runIndex,
    items: function(){ return all.slice(); },
    // sel 也回传：门禁要断言「点下去之后焦点就落在它指向的那个控件上」，
    // 少了这一项只能比 id 猜，跳错 pane 也看不出来。
    shown: function(){ return filtered.map(function(it){ return {text:it.text, group:it.group, hint:it.hint, sel:it.sel||''}; }); },
    collect: collect,
    state: function(){ return {
      open: !!(box && box.classList.contains('show')),
      total: all.length, shown: filtered.length, selected: sel,
      query: input ? input.value : '', keySource: keySource
    }; }
  };
})();
