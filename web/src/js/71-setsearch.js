/* ---------- 设置页页内搜索（v4.0.0） ----------
 *
 * 为什么要有：设置页 130+ 个输入框、14 张卡，用户要改「HTTP 代理」得先记住它在
 * 「构建与网络」里——记不住就只能一张张卡翻。搜索解决的不是"找字"，是"找地方"。
 *
 * 三条实现纪律：
 *  1. **匹配对象是"当前 tab 已渲染的 DOM 文本"**，不维护第二份字段清单。
 *     清单会漂移，DOM 不会：新加的字段天生可搜。
 *  2. **过滤只切 hidden 属性，不改结构**。这些控件都带着事件绑定与 id，
 *     重排/重建 DOM 迟早把绑定弄丢（设置页的保存链路尤其怕这个）。
 *  3. **高亮用 CSS Custom Highlight API**（Edge 105+），不插 <mark>：
 *     插标签会切断文本节点，而这里的高亮对象是 escape 过的说明文字与标签。
 *
 * 模糊匹配交给 fuzzysort（vendor 3.0.0 UMD）。它不在时退回子串匹配——
 * 少一点"输入 '代理' 命中 'HTTP 代理'"的聪明劲，但不会把搜索框变成坏的。
 */
(function(){
  var DEBOUNCE = 120;
  var MAX_RANGES = 400;          // 高亮上限：再多也不看了，还会拖慢输入
  var HL_NAME = 'ekfind';

  var input = null, nEl = null, clearBtn = null;
  var timer = 0;
  var cards = [];                // [{el, text}]，切 tab 时重建

  function paneEl(){
    return document.querySelector('.cfg-pane.show[data-set-pane]');
  }

  /* 卡片可搜文本 = 正文 + 占位符 + title/aria-label。
     占位符是必带的：像"代理地址"这种字段，label 只写「地址」，
     真正区分它的是 placeholder。 */
  function cardText(card){
    var s = card.textContent || '';
    var fs = card.querySelectorAll('input,select,textarea');
    for(var i = 0; i < fs.length; i++){
      var el = fs[i];
      s += ' ' + (el.getAttribute('placeholder') || '') +
           ' ' + (el.getAttribute('title') || '') +
           ' ' + (el.getAttribute('aria-label') || '');
    }
    return s.replace(/\s+/g, ' ');
  }

  function rebuild(){
    cards = [];
    var pane = paneEl();
    paneName = pane ? (pane.getAttribute('data-set-pane') || '') : '';
    if(!pane) return;
    var list = pane.querySelectorAll('.set-card');
    for(var i = 0; i < list.length; i++){
      cards.push({el: list[i], text: cardText(list[i])});
    }
  }

  /* ---- 高亮 ---- */
  function clearHL(){
    if(window.CSS && CSS.highlights) {
      try{ CSS.highlights.delete(HL_NAME); }catch(e){}
    }
  }

  function highlightIn(root, q){
    if(!q) return 0;
    if(!window.CSS || !CSS.highlights || typeof Highlight !== 'function') return 0;
    var ranges = [];
    var walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, null);
    var node;
    while((node = walker.nextNode())){
      if(ranges.length >= MAX_RANGES) break;
      var v = node.nodeValue;
      if(!v) continue;
      var p = node.parentNode;
      if(p && (p.nodeName === 'SCRIPT' || p.nodeName === 'STYLE' || p.nodeName === 'MARK')) continue;
      var lower = v.toLowerCase(), from = 0, at;
      while((at = lower.indexOf(q, from)) >= 0){
        var r = document.createRange();
        r.setStart(node, at);
        r.setEnd(node, at + q.length);
        ranges.push(r);
        from = at + q.length;
        if(ranges.length >= MAX_RANGES) break;
      }
    }
    if(ranges.length) CSS.highlights.set(HL_NAME, new Highlight(...ranges));
    return ranges.length;
  }

  /* ---- 过滤 ---- */
  function match(q){
    if(!q) return cards.slice();
    if(window.fuzzysort && typeof fuzzysort.go === 'function'){
      var res = fuzzysort.go(q, cards, {key: 'text', limit: 60, threshold: -10000});
      return res.map(function(r){ return r.obj; });
    }
    // 退回子串：fuzzysort 没加载上时不能让搜索框变成摆设
    return cards.filter(function(c){ return c.text.toLowerCase().indexOf(q) >= 0; });
  }

  function apply(){
    if(!input) return;
    var raw = (input.value || '').trim();
    var q = raw.toLowerCase();
    if(!cards.length) rebuild();

    clearHL();
    var hits = match(q);
    var hitSet = new Set(hits.map(function(c){ return c.el; }));

    cards.forEach(function(c){ c.el.hidden = !!q && !hitSet.has(c.el); });

    if(!q){
      if(nEl) nEl.textContent = '';
      return;
    }

    // 命中的卡里若有折叠区，先展开——否则"搜到了但看不见"
    hits.forEach(function(c){
      c.el.querySelectorAll('details:not([open])').forEach(function(d){ d.open = true; });
      highlightIn(c.el, q);
    });

    if(nEl){
      nEl.textContent = hits.length
        ? t('命中 {0} / {1} 张卡', hits.length, cards.length)
        : t('没有匹配的设置项');
    }

    // 只在"命中卡不在视野里"时滚动，避免每敲一个字页面就跳一下
    var first = hits[0] && hits[0].el;
    if(first){
      var r = first.getBoundingClientRect();
      if(r.top < 0 || r.bottom > (window.innerHeight || 800)){
        if(first.scrollIntoView) first.scrollIntoView({block: 'center', behavior: 'smooth'});
      }
    }
  }

  function clear(){
    if(timer){ clearTimeout(timer); timer = 0; }
    if(input) input.value = '';
    clearHL();
    cards.forEach(function(c){ c.el.hidden = false; });
    if(nEl) nEl.textContent = '';
  }

  function bind(){
    input = document.getElementById('set-find');
    if(!input) return;
    nEl = document.getElementById('set-find-n');
    clearBtn = document.getElementById('set-find-clear');

    input.addEventListener('input', function(){
      if(timer) clearTimeout(timer);
      timer = setTimeout(function(){ timer = 0; apply(); }, DEBOUNCE);
    });
    // 回车/ESC 立即生效，不等防抖
    input.addEventListener('keydown', function(ev){
      if(ev.key === 'Enter'){
        if(timer){ clearTimeout(timer); timer = 0; }
        apply();
      } else if(ev.key === 'Escape'){
        ev.stopPropagation();    // 别让 ESC 顺手把命令面板/抽屉也关了
        clear();
      }
    });
    if(clearBtn) clearBtn.addEventListener('click', clear);

    // 切 tab 必须重置：搜索只作用于当前 tab，留着会把用户丢到一个看不见的 pane。
    // 顺序是「先按旧卡恢复，再清空 cards」——反过来的话旧 pane 的卡会一直 hidden，
    // 切回来是一片空白。
    var tabs = document.getElementById('set-tabs');
    if(tabs) tabs.addEventListener('click', function(ev){
      if(ev.target.closest('.cfg-tab')){ clear(); cards = []; }
    });
  }

  if(document.readyState === 'loading'){
    document.addEventListener('DOMContentLoaded', bind);
  } else {
    bind();
  }
})();
