/*
 * 平台控制台前端脚本。
 * 设计要点：
 *  1. 全站只有一个 /api/status 轮询入口（5 秒），状态变化后派发 status 事件；
 *  2. 需要实时感的时间（运行时长）在本地每秒走，不等轮询，避免整块数字跳动；
 *  3. 列表一律按内容签名做增量更新，签名不变就不重建 DOM，轮询不会让页面闪；
 *  4. 下载是一个全局浮层，任务队列与页面无关，任何页面都能打开；
 *  5. 皮肤（深色/浅色/跟随系统）存在本地，切换只改根节点属性，不刷新页面；
 *  6. 文案全部走 i18n，静态文案用 data-i18n / data-i18n-ph / data-i18n-title 填充。
 */
(function () {
  'use strict';

  var lang = window.__lang || 'zh';

  // 取文案：字典缺键时返回键名本身，便于在界面上发现漏翻，而不是静默空白。
  function t(key, vars) {
    var dict = window.__i18n || {};
    var s = dict[key] != null ? dict[key] : key;
    if (vars) {
      Object.keys(vars).forEach(function (k) {
        s = s.replace(new RegExp('\\{' + k + '\\}', 'g'), String(vars[k]));
      });
    }
    return s;
  }

  // 填充 data-i18n（文本）、data-i18n-ph（placeholder）、data-i18n-title（title）。
  // 字典缺键时不覆盖节点已有的内容：产品页面的文案可能由服务端或产品脚本写好，
  // 用一个查不到的键把它盖成键名是内核的错，不是产品的错。
  function applyI18n(root) {
    var scope = root || document;
    function fill(nodes, prop, attr) {
      for (var i = 0; i < nodes.length; i++) {
        var key = nodes[i].getAttribute(attr);
        var v = t(key);
        if (v === key) {
          var cur = prop ? (nodes[i][prop] || '') : (nodes[i].textContent || '');
          if (cur.trim()) continue;
        }
        if (prop) nodes[i][prop] = v;
        else nodes[i].textContent = v;
      }
    }
    fill(scope.querySelectorAll('[data-i18n]'), '', 'data-i18n');
    fill(scope.querySelectorAll('[data-i18n-ph]'), 'placeholder', 'data-i18n-ph');
    fill(scope.querySelectorAll('[data-i18n-title]'), 'title', 'data-i18n-title');
  }

  // ---------- 皮肤 ----------

  var THEME_KEY = 'us.theme';
  var themeMode = 'dark';
  var themeMQ = window.matchMedia ? window.matchMedia('(prefers-color-scheme: light)') : null;

  function resolveTheme(mode) {
    if (mode === 'system') return themeMQ && themeMQ.matches ? 'light' : 'dark';
    return mode === 'light' ? 'light' : 'dark';
  }

  function applyTheme(mode, persist) {
    themeMode = mode;
    document.documentElement.setAttribute('data-theme', resolveTheme(mode));
    var nodes = document.querySelectorAll('[data-theme-set]');
    for (var i = 0; i < nodes.length; i++) {
      nodes[i].classList.toggle('on', nodes[i].getAttribute('data-theme-set') === mode);
    }
    if (persist) {
      try { localStorage.setItem(THEME_KEY, mode); } catch (_) { /* 隐身模式忽略 */ }
    }
  }

  function initTheme() {
    var saved = 'dark';
    try { saved = localStorage.getItem(THEME_KEY) || 'dark'; } catch (_) { /* 忽略 */ }
    if (saved !== 'dark' && saved !== 'light' && saved !== 'system') saved = 'dark';
    // ?theme=light 只作用于本次渲染，方便分享固定配色的截图，不写回本地设置。
    try {
      var forced = new URLSearchParams(window.location.search).get('theme');
      if (forced === 'dark' || forced === 'light') saved = forced;
    } catch (_) { /* 忽略 */ }
    applyTheme(saved, false);
    document.addEventListener('click', function (e) {
      var btn = e.target.closest ? e.target.closest('[data-theme-set]') : null;
      if (btn) applyTheme(btn.getAttribute('data-theme-set'), true);
    });
    if (themeMQ) {
      var onChange = function () { if (themeMode === 'system') applyTheme('system', false); };
      if (themeMQ.addEventListener) themeMQ.addEventListener('change', onChange);
      else if (themeMQ.addListener) themeMQ.addListener(onChange);
    }
  }

  // 主题尽早生效，避免页面先白后黑。
  initTheme();

  // ---------- 通用请求封装 ----------

  // api() 统一处理：网络错误、非 JSON 响应、后端错误体都抛成带可读 message 的 Error。
  async function api(path, options) {
    var opts = Object.assign({ headers: {} }, options || {});
    var res;
    try {
      res = await fetch(path, opts);
    } catch (e) {
      throw new Error(e && e.message ? e.message : String(e));
    }
    var text = await res.text();
    var body = null;
    if (text) {
      try { body = JSON.parse(text); } catch (_) { body = { raw: text }; }
    }
    if (!res.ok) {
      var msg = body && body.error && body.error.message
        ? body.error.message
        : (body && body.raw ? body.raw : res.statusText);
      var err = new Error(msg);
      err.code = body && body.error && body.error.code ? body.error.code : '';
      throw err;
    }
    return body;
  }

  // ---------- 弹层 ----------

  var lastTrigger = null;
  var activeModal = null;

  function openModal(meta) {
    lastTrigger = document.activeElement;

    var overlay = document.createElement('div');
    overlay.className = 'modal';

    var dlg = document.createElement('div');
    dlg.className = 'sheet';
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');

    var head = document.createElement('h3');
    var title = document.createElement('span');
    title.textContent = meta.title || '';
    var closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'mini ghost';
    closeBtn.textContent = '✕';
    closeBtn.setAttribute('aria-label', t('common.close'));
    closeBtn.addEventListener('click', closeModal);
    head.appendChild(title);
    head.appendChild(closeBtn);

    var body = document.createElement('div');
    body.className = 'modal-body';

    var actions = document.createElement('div');
    actions.className = 'modal-actions';

    dlg.appendChild(head);
    dlg.appendChild(body);
    dlg.appendChild(actions);
    overlay.appendChild(dlg);
    document.body.appendChild(overlay);

    activeModal = { overlay: overlay, dlg: dlg };

    if (typeof meta.onMount === 'function') meta.onMount(dlg, body, actions);

    var first = dlg.querySelector('input, select, textarea, button, a[href]');
    if (first) first.focus();
    overlay.addEventListener('mousedown', function (e) {
      if (e.target === overlay) closeModal();
    });
    return dlg;
  }

  function closeModal() {
    if (!activeModal) return;
    activeModal.overlay.remove();
    activeModal = null;
    if (lastTrigger && typeof lastTrigger.focus === 'function') lastTrigger.focus();
  }

  document.addEventListener('keydown', function (e) {
    if (e.key === 'Escape' && activeModal) {
      e.preventDefault();
      closeModal();
    }
  });

  // ---------- 状态轮询 ----------

  var statusCache = null;

  function renderWarning(warning) {
    var banner = document.getElementById('warning-banner');
    if (!banner) return;
    if (warning) {
      banner.textContent = warning;
      banner.hidden = false;
    } else {
      banner.hidden = true;
      banner.textContent = '';
    }
  }

  async function pollStatus() {
    try {
      var data = await api('/api/status');
      statusCache = data;
      renderWarning(data && data.warning);
      window.dispatchEvent(new CustomEvent('status', { detail: data }));
    } catch (_) {
      // 轮询失败不打断页面；下一轮继续。
    }
  }

  function startStatusPolling() {
    pollStatus();
    setInterval(pollStatus, 5000);
  }

  // 顶部 chip 与插件卡片里的运行时长：本地每秒推进，轮询只负责校准基准。
  var uptimeBase = null;
  function startTopClock() {
    window.addEventListener('status', function (e) {
      var d = e.detail || {};
      uptimeBase = { sec: d.uptime_sec || 0, at: Date.now() };
    });
    setInterval(function () {
      if (!uptimeBase) return;
      var sec = uptimeBase.sec + Math.floor((Date.now() - uptimeBase.at) / 1000);
      var txt = formatUptime(sec);
      setText('chip-uptime', txt);
      // 插件卡片里的常驻运行时间：只改文本，不重建卡片。
      var svcNodes = document.querySelectorAll('.svc-uptime[data-base]');
      for (var i = 0; i < svcNodes.length; i++) {
        var node = svcNodes[i];
        var base = parseInt(node.getAttribute('data-base'), 10) || 0;
        var at = parseInt(node.getAttribute('data-at'), 10) || Date.now();
        node.textContent = t('plugins.svc_uptime', {
          v: formatUptime(base + Math.floor((Date.now() - at) / 1000))
        });
      }
    }, 1000);
  }

  // ---------- 通用小工具 ----------

  function setText(id, value) {
    var node = document.getElementById(id);
    if (node) node.textContent = value == null ? '-' : String(value);
  }

  function setValue(id, value) {
    var node = document.getElementById(id);
    if (node) node.value = value == null ? '' : String(value);
  }

  function setChecked(id, checked) {
    var node = document.getElementById(id);
    if (node) node.checked = !!checked;
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text != null) node.textContent = text;
    return node;
  }

  // 运行时长：秒 -> "Xd Xh Xm Xs"，不足一天不显示天。
  function fmtWhen(iso) {
    if (!iso) return '-';
    var d = new Date(iso);
    if (isNaN(d.getTime())) return iso;
    function p2(n) { return (n < 10 ? '0' : '') + n; }
    return d.getFullYear() + '-' + p2(d.getMonth() + 1) + '-' + p2(d.getDate()) + ' ' +
      p2(d.getHours()) + ':' + p2(d.getMinutes()) + ':' + p2(d.getSeconds());
  }

  // 运行时长按 USN 的写法压缩：43s / 5m3s / 1h1m，不补零、不显示天数。
  function formatUptime(sec) {
    if (sec == null || isNaN(sec)) return '-';
    sec = Math.floor(sec);
    if (sec < 60) return sec + 's';
    var m = Math.floor(sec / 60), h = Math.floor(m / 60);
    if (h) return h + 'h' + (m % 60) + 'm';
    return m + 'm' + (sec % 60) + 's';
  }

  function bootPage(fn) {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', fn);
    } else {
      fn();
    }
  }

  // ---------- 下载中心（全局） ----------

  function initDownloadCenter() {
    var pop = document.getElementById('dl-pop');
    var openBtn = document.getElementById('dl-open');
    var closeBtn = document.getElementById('dl-close');
    var queueList = document.getElementById('dl-queue');
    var historyList = document.getElementById('dl-history');
    var secQueue = document.getElementById('dl-sec-queue');
    var secHistory = document.getElementById('dl-sec-history');
    var body = pop ? pop.querySelector('.dl-pop-body') : null;
    var empty = document.getElementById('dl-empty');
    var badge = document.getElementById('dl-badge');
    var errBox = document.getElementById('dl-error');
    var allBox = document.getElementById('dl-all');
    var countBox = document.getElementById('dl-count');
    var bulkCancel = document.getElementById('dl-bulk-cancel');
    var bulkUnrecord = document.getElementById('dl-bulk-unrecord');
    var bulkDelete = document.getElementById('dl-bulk-delete');
    if (!pop || !openBtn) return;

    var timer = null;
    var open = false;
    var items = [];
    var picked = {};   // id -> true，只记选择，不重建行

    function showError(msg) {
      if (!errBox) return;
      errBox.textContent = msg || '';
      errBox.hidden = !msg;
    }

    function stateLabel(state) {
      return t('downloads.st.' + (state || 'queued'));
    }

    function stateClass(state) {
      if (state === 'done') return 'ok';
      if (state === 'failed' || state === 'canceled') return 'bad';
      return '';
    }

    function origin(j) {
      return j.origin === 'plugin' || j.origin === 'update' ? j.origin : 'user';
    }


    function findRow(id) {
      var boxes = [queueList, historyList];
      for (var b = 0; b < boxes.length; b++) {
        var box = boxes[b];
        if (!box) continue;
        for (var i = 0; i < box.children.length; i++) {
          if (box.children[i].getAttribute('data-dl-row') === id) return box.children[i];
        }
      }
      return null;
    }

    // 在跑的任务进「任务队列」，结束的进「已结束」：队列里带进度、百分比与取消。
    function isActive(j) {
      return j.state === 'queued' || j.state === 'running' || j.state === 'paused';
    }

    function fmtBytes(n) {
      n = n || 0;
      if (n < 1024) return n + ' B';
      if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
      if (n < 1073741824) return (n / 1048576).toFixed(1) + ' MB';
      return (n / 1073741824).toFixed(2) + ' GB';
    }

    function rowBtn(id, act, text, danger) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'mini ghost' + (danger ? ' danger' : '');
      b.setAttribute('data-dl-id', id);
      b.setAttribute('data-dl-act', act);
      b.textContent = text;
      return b;
    }

    function buildRow(j) {
      var row = el('div', 'dl-item');
      row.setAttribute('data-dl-row', j.id);

      var top = el('div', 'dl-item-head');
      var check = document.createElement('input');
      check.type = 'checkbox';
      check.className = 'dl-pick';
      check.setAttribute('data-dl-pick', j.id);
      top.appendChild(check);
      top.appendChild(el('span', 'dl-item-name', j.label || j.dest || j.url || j.id));
      var tag = el('span', 'dl-tag ' + origin(j), '');
      top.appendChild(tag);
      top.appendChild(el('div', 'spacer'));
      top.appendChild(el('span', 'dl-item-state', ''));
      var act = el('div', 'dl-item-act');
      top.appendChild(act);
      row.appendChild(top);

      var bar = el('div', 'bar');
      bar.appendChild(el('i'));
      row.appendChild(bar);

      var meta = el('div', 'dl-item-meta');
      meta.appendChild(el('span', 'mono pct', ''));
      row.appendChild(meta);

      var err = el('div', 'dl-item-err');
      err.hidden = true;
      row.appendChild(err);
      return row;
    }

    function updateRow(row, j) {
      var st = row.querySelector('.dl-item-state');
      st.textContent = stateLabel(j.state);
      st.className = 'dl-item-state ' + stateClass(j.state);

      var tag = row.querySelector('.dl-tag');
      var o = origin(j);
      tag.className = 'dl-tag ' + o;
      tag.textContent = t('dl.origin.' + o);

      var fill = row.querySelector('.bar i');
      var pct = 0;
      if (j.total && j.total > 0) pct = Math.min(100, Math.round(j.done / j.total * 100));
      else if (j.state === 'done') pct = 100;
      fill.style.width = pct + '%';
      fill.className = stateClass(j.state);

      row.querySelector('.pct').textContent = j.total > 0
        ? pct + '% · ' + fmtBytes(j.done) + ' / ' + fmtBytes(j.total)
        : (j.state === 'done' ? '100% · ' + fmtBytes(j.done) : fmtBytes(j.done));

      var err = row.querySelector('.dl-item-err');
      if (j.err) {
        err.textContent = j.err;
        err.hidden = false;
      } else {
        err.hidden = true;
      }

      // 队列里只给「取消」；「移除记录 / 删除文件」属于已结束的记录，避免同一行两个同义按钮。
      var act = row.querySelector('.dl-item-act');
      var want = [];
      if (j.state === 'queued' || j.state === 'running') want.push(['cancel', t('downloads.act.cancel'), false]);
      else want.push(['unrecord', t('dl.act.unrecord'), false]);
      if (j.state === 'done') want.push(['delete', t('dl.act.delete'), true]);
      var sig = want.map(function (w) { return w[0]; }).join(',');
      if (act.getAttribute('data-sig') !== sig) {
        act.textContent = '';
        want.forEach(function (w) { act.appendChild(rowBtn(j.id, w[0], w[1], w[2])); });
        act.setAttribute('data-sig', sig);
      }
    }

    function syncBulk() {
      var ids = Object.keys(picked);
      var n = 0;
      ids.forEach(function (id) {
        var alive = items.some(function (j) { return j.id === id; });
        if (!alive) delete picked[id];
        else n++;
      });
      if (countBox) countBox.textContent = n ? t('dl.selected', { n: n }) : '';
      if (allBox) {
        allBox.checked = items.length > 0 && n === items.length;
        allBox.indeterminate = n > 0 && n < items.length;
      }
      if (bulkCancel) bulkCancel.disabled = n === 0;
      if (bulkUnrecord) bulkUnrecord.disabled = n === 0;
      if (bulkDelete) bulkDelete.disabled = n === 0;
    }

    function render(next) {
      items = next || [];
      var seen = {};
      items.forEach(function (j) {
        seen[j.id] = true;
        var target = isActive(j) ? queueList : historyList;
        var row = findRow(j.id);
        if (!row) {
          row = buildRow(j);
          if (target) target.appendChild(row);
        } else if (target && row.parentNode !== target) {
          target.appendChild(row);   // 状态变化就换区，不重建节点
        }
        updateRow(row, j);
        var box = row.querySelector('[data-dl-pick]');
        if (box) box.checked = !!picked[j.id];
      });
      [queueList, historyList].forEach(function (box) {
        if (!box) return;
        Array.prototype.slice.call(box.children).forEach(function (child) {
          if (!seen[child.getAttribute('data-dl-row')]) child.remove();
        });
      });
      var qn = queueList ? queueList.children.length : 0;
      var hn = historyList ? historyList.children.length : 0;
      if (secQueue) secQueue.hidden = qn === 0;
      if (secHistory) secHistory.hidden = hn === 0;
      if (empty) empty.hidden = items.length > 0;
      // 没有任何任务时，批量工具条整排是死的，直接收起来。
      var tools = pop.querySelector('.dl-tools');
      if (tools) tools.hidden = items.length === 0;
      syncBulk();
    }

    async function refresh() {
      try {
        var data = await api('/api/downloads');
        render((data && data.items) || []);
      } catch (e) {
        showError(e.message);
      }
    }

    function openPop() {
      open = true;
      pop.hidden = false;
      openBtn.classList.add('active');
      refresh();
      if (timer) clearInterval(timer);
      timer = setInterval(refresh, 1500);
    }

    function closePop() {
      open = false;
      pop.hidden = true;
      openBtn.classList.remove('active');
      if (timer) { clearInterval(timer); timer = null; }
    }

    openBtn.addEventListener('click', function () {
      if (open) closePop(); else openPop();
    });
    if (closeBtn) closeBtn.addEventListener('click', closePop);

    // 浮层外点击关闭；点浮层内部不关。
    document.addEventListener('mousedown', function (e) {
      if (!open) return;
      if (pop.contains(e.target) || openBtn.contains(e.target)) return;
      closePop();
    });

    // 下载能力只对宿主/插件开放，界面不提供「新建下载」：谁的下载谁自己发起、自己渲染。
    if (body) body.addEventListener('change', function (e) {
      var box = e.target && e.target.getAttribute ? e.target : null;
      if (!box || !box.hasAttribute('data-dl-pick')) return;
      var id = box.getAttribute('data-dl-pick');
      if (box.checked) picked[id] = true; else delete picked[id];
      syncBulk();
    });

    if (allBox) {
      allBox.addEventListener('change', function () {
        picked = {};
        if (allBox.checked) items.forEach(function (j) { picked[j.id] = true; });
        render(items);
      });
    }

    async function act(id, what) {
      if (what === 'cancel') {
        await api('/api/downloads/' + encodeURIComponent(id) + '/cancel', { method: 'POST' });
        return;
      }
      var url = '/api/downloads/' + encodeURIComponent(id) + (what === 'delete' ? '?file=1' : '');
      await api(url, { method: 'DELETE' });
      delete picked[id];
    }

    if (body) body.addEventListener('click', async function (e) {
      var btn = e.target.closest ? e.target.closest('[data-dl-act]') : null;
      if (!btn) return;
      try {
        await act(btn.getAttribute('data-dl-id'), btn.getAttribute('data-dl-act'));
        showError('');
        refresh();
      } catch (err) { showError(err.message); }
    });

    async function bulk(what) {
      var ids = Object.keys(picked);
      if (!ids.length) return;
      var failed = [];
      for (var i = 0; i < ids.length; i++) {
        try { await act(ids[i], what); }
        catch (err) { failed.push(err.message); }
      }
      showError(failed.length ? failed.join('; ') : '');
      refresh();
    }

    if (bulkCancel) bulkCancel.addEventListener('click', function () { bulk('cancel'); });
    if (bulkUnrecord) bulkUnrecord.addEventListener('click', function () { bulk('unrecord'); });
    if (bulkDelete) {
      bulkDelete.addEventListener('click', function () {
        // 删文件不可撤销，先确认；移除记录不弹窗。
        if (!window.confirm(t('dl.confirm.delete', { n: Object.keys(picked).length }))) return;
        bulk('delete');
      });
    }

    // 角标跟着全站状态走，不用打开浮层也能看到有没有任务在跑。
    window.addEventListener('status', function (e) {
      var d = (e.detail && e.detail.downloads) || {};
      var active = (d.total || 0) - (d.done || 0) - (d.failed || 0);
      if (active < 0) active = 0;
      if (!badge) return;
      if (active > 0) {
        badge.textContent = String(active);
        badge.hidden = false;
      } else {
        badge.hidden = true;
      }
    });

    // ?dl=1 直接展开下载中心，便于从别处链到队列。
    try {
      if (new URLSearchParams(window.location.search).get('dl') === '1') openPop();
    } catch (_) { /* 忽略 */ }
  }

  // ================= 通知中心（全局） =================

  // 一条通知的时间不用绝对时刻：刚发生的说"刚刚"，当天只说时分，
  // 更早的才落到日期。翻历史时看到时间戳堆叠没有意义，看到"3 分钟前"才有。
  function fmtNoticeTime(iso) {
    if (!iso) return '';
    var d = new Date(iso);
    if (isNaN(d.getTime())) return '';
    var diff = Math.floor((Date.now() - d.getTime()) / 1000);
    function p2(n) { return (n < 10 ? '0' : '') + n; }
    if (diff < 45) return t('notify.just_now');
    if (diff < 3600) return t('notify.minutes_ago', { n: Math.max(1, Math.floor(diff / 60)) });
    var now = new Date();
    var hm = p2(d.getHours()) + ':' + p2(d.getMinutes());
    if (d.toDateString() === now.toDateString()) return t('notify.today', { time: hm });
    var y = new Date(now.getTime() - 86400000);
    if (d.toDateString() === y.toDateString()) return t('notify.yesterday', { time: hm });
    return d.getFullYear() + '-' + p2(d.getMonth() + 1) + '-' + p2(d.getDate()) + ' ' + hm;
  }

  function initNotificationCenter() {
    var openBtn = document.getElementById('nt-open');
    var pop = document.getElementById('nt-pop');
    if (!openBtn || !pop) return;
    var list = document.getElementById('nt-list');
    var badge = document.getElementById('nt-badge');
    var count = document.getElementById('nt-count');
    var errorBox = document.getElementById('nt-error');
    var readAllBtn = document.getElementById('nt-read-all');
    var clearBtn = document.getElementById('nt-clear');
    var closeBtn = document.getElementById('nt-close');

    var loading = false;
    var opened = false;

    function setBadge(unread) {
      var n = unread || 0;
      if (!badge) return;
      if (n > 0) {
        badge.textContent = n > 99 ? '99+' : String(n);
        badge.hidden = false;
      } else {
        badge.hidden = true;
      }
      openBtn.classList.toggle('has-unread', n > 0);
    }

    function showError(msg) {
      if (!errorBox) return;
      errorBox.textContent = msg || '';
      errorBox.hidden = !msg;
    }

    function itemNode(it) {
      var row = el('div', 'nt-item' + (it.read ? '' : ' unread') + ' lv-' + (it.level || 'info'));
      row.appendChild(el('span', 'nt-dot', ''));
      var box = el('div', 'nt-main');
      var head = el('div', 'nt-title', it.title || '');
      head.appendChild(el('span', 'nt-time', fmtNoticeTime(it.time)));
      box.appendChild(head);
      if (it.body) box.appendChild(el('div', 'nt-text', it.body));
      var meta = [];
      if (it.source) meta.push(it.source);
      var fields = it.fields || {};
      Object.keys(fields).forEach(function (k) {
        if (fields[k] != null && fields[k] !== '') meta.push(k + '=' + fields[k]);
      });
      if (meta.length) box.appendChild(el('div', 'nt-meta', meta.join(' · ')));
      row.appendChild(box);

      var del = el('button', 'nt-del');
      del.type = 'button';
      del.textContent = '✕';
      del.setAttribute('title', t('notify.delete'));
      del.setAttribute('aria-label', t('notify.delete'));
      del.addEventListener('click', async function (ev) {
        ev.stopPropagation();
        try {
          await api('/api/notifications/' + encodeURIComponent(it.id), { method: 'DELETE' });
          row.remove();
          load();
        } catch (e) { showError(e.message); }
      });
      row.appendChild(del);

      row.addEventListener('click', async function () {
        if (!it.read) {
          try { await api('/api/notifications/' + encodeURIComponent(it.id) + '/read', { method: 'POST' }); } catch (_) { /* 已读失败不挡跳转 */ }
          row.classList.remove('unread');
          it.read = true;
        }
        if (it.link) {
          closePop();
          window.location.href = it.link;
        }
      });
      return row;
    }

    function render(data) {
      var items = (data && data.items) || [];
      if (count) {
        var unread = (data && data.unread) || 0;
        // 0 条未读时不写字：右边的「全部已读」是动作，这里再写一遍就成了两个同义文案。
        count.textContent = unread > 0 ? t('notify.unread', { n: unread }) : '';
      }
      if (readAllBtn) readAllBtn.disabled = ((data && data.unread) || 0) === 0;
      if (clearBtn) clearBtn.disabled = items.length === 0;
      // 列表整体重建：通知量级小，保住滚动位置比省几次 DOM 创建更划算。
      var keepTop = list.scrollTop;
      list.textContent = '';
      if (!items.length) {
        list.appendChild(el('div', 'empty-line', t('notify.empty')));
        return;
      }
      items.forEach(function (it) { list.appendChild(itemNode(it)); });
      list.scrollTop = keepTop;
    }

    async function load() {
      if (loading) return;
      loading = true;
      try {
        var data = await api('/api/notifications?limit=100');
        render(data);
        setBadge(data && data.unread);
        showError('');
      } catch (e) {
        // 401/501 之类不该把浮层变成错误页：没有通知能力就当没有通知。
        if (e && e.code === 'notify_off') {
          render({ items: [], unread: 0 });
        } else {
          showError(e.message);
        }
      } finally {
        loading = false;
      }
    }

    function openPop() {
      if (!pop.hidden) return;
      pop.hidden = false;
      opened = true;
      openBtn.setAttribute('aria-expanded', 'true');
      load();
    }

    function closePop() {
      if (pop.hidden) return;
      pop.hidden = true;
      opened = false;
      openBtn.setAttribute('aria-expanded', 'false');
    }

    openBtn.addEventListener('click', function (ev) {
      ev.stopPropagation();
      if (pop.hidden) openPop(); else closePop();
    });
    if (closeBtn) closeBtn.addEventListener('click', closePop);

    document.addEventListener('click', function (ev) {
      if (pop.hidden) return;
      if (pop.contains(ev.target) || openBtn.contains(ev.target)) return;
      closePop();
    });
    document.addEventListener('keydown', function (ev) {
      if (ev.key === 'Escape' && !pop.hidden) closePop();
    });

    if (readAllBtn) {
      readAllBtn.addEventListener('click', async function () {
        try {
          await api('/api/notifications/read', { method: 'POST' });
          await load();
        } catch (e) { showError(e.message); }
      });
    }

    if (clearBtn) {
      clearBtn.addEventListener('click', async function () {
        if (!window.confirm(t('notify.clear_confirm'))) return;
        try {
          await api('/api/notifications/clear', { method: 'POST' });
          await load();
        } catch (e) { showError(e.message); }
      });
    }

    // 未读数随全站状态走：不打开浮层也能看到有没有新消息。
    window.addEventListener('status', function (e) {
      var n = (e.detail && e.detail.notifications) || {};
      setBadge(n.unread);
      // 浮层开着时顺带刷新列表，新通知不用等用户手动点刷新。
      if (opened) load();
    });

    load();
  }

  // ================= 概览页 =================

  function initOverview() {
    // 概览只回答两件事：插件有多少、下载在不在跑；其余运行细节属于文档，不占版面。
    function render(st) {
      var p = st.plugins || {};
      setText('ov-plug-total', p.total);
      setText('ov-plug-enabled', p.enabled);
      setText('ov-plug-failed', p.failed);

      var d = st.downloads || {};
      var active = (d.total || 0) - (d.done || 0) - (d.failed || 0);
      if (active < 0) active = 0;
      setText('ov-dl-active', active);
    }

    // 通知块按内容签名更新，轮询不会把它反复重建。
    function renderNotices(items) {
      var ul = document.getElementById('ov-notices');
      if (!ul) return;
      var notices = [];
      (items || []).forEach(function (p) {
        (p.notices || []).forEach(function (n) {
          notices.push({ name: p.name, level: n.level, text: n.text, at: n.at });
        });
      });
      var sig = JSON.stringify(notices);
      if (ul.__sig === sig) return;
      ul.__sig = sig;
      ul.innerHTML = '';
      // 没有通知就不留一个空面板占版面。
      var sec = document.getElementById('ov-notices-sec');
      if (sec) sec.hidden = notices.length === 0;
      if (!notices.length) return;
      notices.forEach(function (n) {
        var li = el('li', n.level || '');
        li.appendChild(el('span', 'notice-level', t('overview.lvl.' + (n.level || 'info'))));
        li.appendChild(el('span', 'notice-text', (n.name ? n.name + '：' : '') + (n.text || '')));
        li.appendChild(el('span', 'notice-time', n.at || ''));
        ul.appendChild(li);
      });
    }

    var loadingNotices = false;
    async function refreshNotices() {
      if (loadingNotices) return;
      loadingNotices = true;
      try {
        var data = await api('/api/plugins');
        renderNotices((data && data.items) || []);
      } catch (_) {
        // 插件接口失败时保持上一次的通知，不覆盖成错误行。
      } finally {
        loadingNotices = false;
      }
    }

    window.addEventListener('status', function (e) {
      render(e.detail);
      refreshNotices();
    });
    pollStatus();
  }

  // ================= 插件管理器 =================

  function initPlugins() {
    var list = document.getElementById('pl-list');
    var empty = document.getElementById('pl-empty');
    var errorBox = document.getElementById('pl-error');
    var countPill = document.getElementById('pl-count');
    var items = [];
    var lics = {};   // 插件 id → 授权状态（/api/licenses）

    function showError(msg) {
      errorBox.textContent = msg;
      errorBox.hidden = false;
    }
    function hideError() {
      errorBox.hidden = true;
      errorBox.textContent = '';
    }

    function statusOf(p) {
      if (p.error) return { cls: 'err', main: t('plugins.st.unloaded'), sub: p.error };
      if (!p.loaded) return { cls: '', main: t('plugins.st.unloaded'), sub: p.offline_msg || '' };
      if (p.offline) return { cls: '', main: t('plugins.st.offline'), sub: p.offline_msg || '' };
      if (!p.enabled) return { cls: '', main: t('plugins.st.disabled'), sub: '' };
      return { cls: '', main: t('plugins.st.loaded'), sub: '' };
    }

    function kindLabel(kind) {
      return kind === 'service' ? t('plugins.kind_service') : t('plugins.kind_oneshot');
    }

    function serviceStateLabel(svc) {
      if (!svc) return '';
      if (svc.healthy === false) return t('plugins.state_unhealthy');
      switch (svc.state) {
        case 'running': return t('plugins.state_running');
        case 'stopped': return t('plugins.state_stopped');
        case 'starting': return t('plugins.state_starting');
        case 'failed': return t('plugins.state_failed');
        default: return svc.state || '';
      }
    }

    function actionBtn(text, act, id, opts) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = (opts && opts.danger ? 'mini danger' : 'mini ghost');
      b.textContent = text;
      b.setAttribute('data-act', act);
      b.setAttribute('data-id', id);
      if (opts && opts.disabled) b.disabled = true;
      return b;
    }

    function buildRow(p) {
      var card = el('div', 'pcard');
      card.setAttribute('data-plug', p.id);

      var head = el('div', 'prow');
      head.appendChild(el('span', 'pname', p.name || p.id));
      if (p.version) head.appendChild(el('span', 'pver', 'v' + p.version));
      head.appendChild(el('span', 'tag', kindLabel(p.kind)));
      head.appendChild(el('span', 'spacer'));

      var stateText, bad;
      if (p.kind === 'service') {
        stateText = serviceStateLabel(p.service);
        bad = !!(p.service && (p.service.healthy === false || p.service.state === 'failed')) || !!p.error;
      } else {
        var st = statusOf(p);
        stateText = st.main;
        bad = st.cls === 'err';
      }
      head.appendChild(el('span', 'pill' + (bad ? ' bad' : ''), stateText));
      card.appendChild(head);

      var meta = el('div', 'pmeta');
      meta.appendChild(el('span', 'mono', p.id));
      card.appendChild(meta);

      // 授权状态只在「需要授权」或「已登记」时出现：免费插件不该多一行字。
      var ls = lics[p.id];
      var needLic = !!p.license_required || !!(ls && (ls.required || ls.kind !== 'free'));
      if (needLic && ls) {
        var lrow = el('div', 'pmeta');
        var kindTxt = ls.kind === 'paid' ? t('pl.license.paid')
          : (ls.kind === 'trial' ? t('pl.license.trial') : t('pl.license.free'));
        lrow.appendChild(el('span', 'tag', kindTxt));
        lrow.appendChild(el('span', 'pill' + (ls.authorized ? '' : ' bad'),
          ls.authorized ? t('pl.license.ok') : t('pl.license.missing')));
        if (ls.expires) lrow.appendChild(el('span', 'dim', t('pl.license.expires') + ' ' + ls.expires));
        card.appendChild(lrow);
      }

      // 挂载入口：只列真实可点的地址。挂载一律在控制台上，不区分对外可见性。
      var chips = el('div', 'pchips');
      var added = {};
      (p.mounts || []).forEach(function (m) {
        added[m.path.replace(/\/+$/, '')] = true;
        var a = el('a', 'cap-chip', m.path);
        a.href = m.path;
        chips.appendChild(a);
      });
      // 根地址与 mount 常指向同一处，重复的就不再列一遍。
      var rootPath = '/plugin/' + p.id;
      if (p.service && p.service.state === 'running' && !added[rootPath]) {
        var root = el('a', 'cap-chip', rootPath + '/');
        root.href = rootPath + '/';
        chips.appendChild(root);
      }
      if (chips.children.length) card.appendChild(chips);

      if (p.error) card.appendChild(el('div', 'perr', p.error));
      else if (p.offline && p.offline_msg) card.appendChild(el('div', 'perr', p.offline_msg));

      // 常驻运行态只报运行时长；重启次数、连接数属于排错细节，不进界面。
      if (p.service && p.kind === 'service') {
        var svc = p.service;
        var line = el('div', 'pmeta');
        var up = el('span', 'svc-uptime');
        up.setAttribute('data-base', String(svc.uptime_sec || 0));
        up.setAttribute('data-at', String(Date.now()));
        up.textContent = t('plugins.svc_uptime', { v: formatUptime(svc.uptime_sec || 0) });
        line.appendChild(up);
        card.appendChild(line);
        if (svc.last_error) card.appendChild(el('div', 'perr', svc.last_error));
      }

      var act = el('div', 'pacts');
      act.appendChild(actionBtn(t('plugins.act.config'), 'config', p.id));
      // 需要授权的插件才给入口；免费插件不为了「可能有」而占一个按钮。
      if (needLic) act.appendChild(actionBtn(t('pl.license.action'), 'license', p.id));

      // 服务型插件用页面入口操作，不提供「试跑」；启动/停止按当前状态二选一。
      if (p.kind === 'service') {
        var state = p.service ? p.service.state : '';
        if (state === 'running') {
          act.appendChild(actionBtn(t('plugins.svc_stop'), 'stop', p.id));
        } else {
          act.appendChild(actionBtn(t('plugins.svc_start'), 'start', p.id));
        }
        act.appendChild(actionBtn(t('plugins.svc_restart'), 'restart', p.id));
      } else if (p.entry) {
        act.appendChild(actionBtn(t('plugins.act.run'), 'run', p.id, { disabled: !p.loaded }));
      }
      act.appendChild(actionBtn(p.enabled ? t('plugins.act.disable') : t('plugins.act.enable'), 'toggle', p.id, {
        disabled: !!p.protected
      }));
      act.appendChild(actionBtn(t('plugins.act.remove'), 'remove', p.id, {
        danger: true,
        disabled: !!p.protected
      }));
      card.appendChild(act);
      return card;
    }

    // 签名只取会影响结构的字段；运行时长、连接数这类每秒都会变的值不进来。
    function stableKey(p) {
      var svc = p.service ? [p.service.state, p.service.healthy, p.service.restarts, p.service.pid, p.service.last_error].join('|') : '';
      var mounts = (p.mounts || []).map(function (m) { return m.path; }).join(',');
      return [
        p.id, p.name, p.version || '', p.enabled, p.loaded, p.kind, p.entry || '', p.protocol_version || 0,
        p.protected, p.error || '', p.offline || '', p.offline_msg || '',
        (p.capable || []).join(','), mounts, svc,
        p.license_required || '',
        lics[p.id] ? [lics[p.id].kind, lics[p.id].authorized, lics[p.id].expires, lics[p.id].reason].join('|') : ''
      ].join('~');
    }

    function renderRows(next) {
      items = next;
      var loaded = next.filter(function (p) { return p.loaded; }).length;
      var count = t('plugins.loaded_count', { n: loaded, m: next.length });
      var sig = next.map(stableKey).join('\n');
      if (list.__sig === sig) {
        if (countPill) countPill.textContent = count;
        return;
      }
      list.__sig = sig;
      list.innerHTML = '';
      next.forEach(function (p) { list.appendChild(buildRow(p)); });
      if (empty) empty.hidden = next.length > 0;
      if (countPill) countPill.textContent = count;
    }

    async function refresh() {
      try {
        var data = await api('/api/plugins');
        hideError();
        // 授权表与插件表一起取：分两次请求会出现「有插件没状态」的中间态。
        try {
          var l = await api('/api/licenses');
          lics = {};
          ((l && l.items) || []).forEach(function (it) { lics[it.id] = it; });
        } catch (_) { /* 授权模块不可用时按免费处理 */ }
        renderRows((data && data.items) || []);
      } catch (e) {
        showError(e.message);
      }
    }

    // 授权码：一个输入框 + 清除。校验在后端，前端不做格式判断，
    // 免得以后换发码规则时界面还得跟着改。
    function openLicense(id) {
      var cur = lics[id] || {};
      var dlg = openModal({ title: t('pl.license.enter') });
      var body = dlg.querySelector('.modal-body');
      var actions = dlg.querySelector('.modal-actions');
      var label = el('label');
      label.appendChild(el('span', '', id));
      var input = document.createElement('input');
      input.type = 'text';
      input.placeholder = 'US-XXXX-XXXX-XXXX-XXXX';
      input.value = cur.key || '';
      label.appendChild(input);
      body.appendChild(label);
      var errBox = el('div', 'field-error');
      body.appendChild(errBox);

      var saveBtn = document.createElement('button');
      saveBtn.type = 'button';
      saveBtn.className = 'primary';
      saveBtn.textContent = t('common.save');
      saveBtn.addEventListener('click', async function () {
        var v = input.value.trim();
        if (!v) { errBox.textContent = t('common.required'); return; }
        try {
          await api('/api/licenses/' + encodeURIComponent(id), {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ key: v })
          });
          closeModal();
          refresh();
        } catch (e) { errBox.textContent = e.message; }
      });

      if (cur.key) {
        var clearBtn = document.createElement('button');
        clearBtn.type = 'button';
        clearBtn.className = 'mini danger';
        clearBtn.textContent = t('pl.license.clear');
        clearBtn.addEventListener('click', async function () {
          try {
            await api('/api/licenses/' + encodeURIComponent(id), { method: 'DELETE' });
            closeModal();
            refresh();
          } catch (e) { errBox.textContent = e.message; }
        });
        actions.appendChild(clearBtn);
      }

      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
      cancelBtn.className = 'mini ghost';
      cancelBtn.textContent = t('common.cancel');
      cancelBtn.addEventListener('click', closeModal);
      actions.appendChild(cancelBtn);
      actions.appendChild(saveBtn);
    }

    list.addEventListener('click', async function (e) {
      var btn = e.target.closest ? e.target.closest('[data-act]') : null;
      if (!btn || btn.disabled) return;
      var act = btn.getAttribute('data-act');
      var id = btn.getAttribute('data-id');
      var p = null;
      for (var i = 0; i < items.length; i++) if (items[i].id === id) { p = items[i]; break; }
      if (!p) return;

      try {
        if (act === 'config') return openConfig(p);
        if (act === 'run') return openRun(p);
        if (act === 'license') return openLicense(id);
        if (act === 'start' || act === 'stop' || act === 'restart') {
          await api('/api/plugins/' + encodeURIComponent(id) + '/service', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ action: act })
          });
        } else if (act === 'toggle') {
          await api('/api/plugins/' + encodeURIComponent(id) + '/toggle', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ enabled: !p.enabled })
          });
        } else if (act === 'remove') {
          await api('/api/plugins/' + encodeURIComponent(id), { method: 'DELETE' });
        }
        hideError();
        refresh();
      } catch (err) { showError(err.message); }
    });

    // ---------- 参数面板 ----------

    function renderField(plugin, f) {
      var field = el('div', 'field');
      var label = el('div', 'field-label');
      label.appendChild(el('span', '', f.label || f.key));
      if (f.required) label.appendChild(el('span', 'field-required', t('common.required_mark')));
      if (f.hint) {
        var hintBtn = document.createElement('button');
        hintBtn.type = 'button';
        hintBtn.className = 'field-help';
        hintBtn.title = f.hint;
        hintBtn.textContent = '?';
        hintBtn.addEventListener('click', function () {
          openModal({ title: f.label || f.key, body: f.hint });
        });
        label.appendChild(hintBtn);
      }
      field.appendChild(label);

      var input;
      if (f.type === 'bool') {
        input = document.createElement('input');
        input.type = 'checkbox';
        input.checked = f.value === 'true' || f.value === '1';
      } else if (f.type === 'select') {
        input = document.createElement('select');
        (f.options || []).forEach(function (o) {
          var opt = document.createElement('option');
          opt.value = o.value;
          opt.textContent = o.label || o.value;
          if (f.value === o.value) opt.selected = true;
          input.appendChild(opt);
        });
      } else {
        input = document.createElement('input');
        input.type = f.type === 'password' ? 'password' : (f.type === 'number' ? 'number' : 'text');
        input.placeholder = f.placeholder || '';
        input.value = f.value != null ? f.value : (f.default || '');
        if (f.type === 'password') input.autocomplete = 'off';
      }
      input.dataset.key = f.key;
      input.dataset.type = f.type;
      field.appendChild(input);

      var errorEl = el('div', 'field-error');
      errorEl.hidden = true;
      field.appendChild(errorEl);
      return { node: field, errorEl: errorEl };
    }

    function openConfig(plugin) {
      var dlg = openModal({ title: t('plugins.cfg_title') });
      var body = dlg.querySelector('.modal-body');
      var actions = dlg.querySelector('.modal-actions');

      var allFields = plugin.fields || [];
      var sharedFields = allFields.filter(function (f) { return f.scope !== 'instance'; });
      var instanceFields = allFields.filter(function (f) { return f.scope === 'instance'; });
      var fieldErrors = [];

      function appendGroup(title, fields) {
        if (!fields.length) return;
        body.appendChild(el('div', 'field-group-head', title));
        fields.forEach(function (f) {
          var r = renderField(plugin, f);
          body.appendChild(r.node);
          fieldErrors.push(r.errorEl);
        });
      }

      appendGroup(t('plugins.scope_shared'), sharedFields);
      appendGroup(t('plugins.scope_instance'), instanceFields);

      var saveBtn = document.createElement('button');
      saveBtn.type = 'button';
      saveBtn.className = 'primary';
      saveBtn.textContent = t('plugins.cfg_save');
      saveBtn.addEventListener('click', async function () {
        fieldErrors.forEach(function (x) { x.hidden = true; x.textContent = ''; });

        var values = {};
        var inputs = body.querySelectorAll('input, select');
        for (var i = 0; i < inputs.length; i++) {
          var inp = inputs[i];
          var key = inp.dataset.key;
          var type = inp.dataset.type;
          if (type === 'bool') values[key] = inp.checked ? 'true' : 'false';
          else {
            var v = inp.value.trim();
            if (v !== '') values[key] = v;
          }
        }
        try {
          await api('/api/plugins/' + encodeURIComponent(plugin.id) + '/config', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ values: values })
          });
          closeModal();
          refresh();
        } catch (e) {
          if (fieldErrors.length) {
            fieldErrors[0].hidden = false;
            fieldErrors[0].textContent = e.message;
          }
        }
      });

      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
      cancelBtn.className = 'mini ghost';
      cancelBtn.textContent = t('common.cancel');
      cancelBtn.addEventListener('click', closeModal);
      actions.appendChild(cancelBtn);
      actions.appendChild(saveBtn);
    }

    // ---------- 试跑弹层 ----------

    function openRun(plugin) {
      var dlg = openModal({ title: t('plugins.run_title') });
      var body = dlg.querySelector('.modal-body');
      var actions = dlg.querySelector('.modal-actions');

      var opLabel = el('label');
      opLabel.appendChild(el('span', '', t('plugins.run_op')));
      var opInput = document.createElement('input');
      opInput.type = 'text';
      opInput.required = true;
      opLabel.appendChild(opInput);
      body.appendChild(opLabel);

      var argsLabel = el('label');
      argsLabel.appendChild(el('span', '', t('plugins.run_args')));
      var argsArea = document.createElement('textarea');
      argsArea.value = '{}';
      argsLabel.appendChild(argsArea);
      body.appendChild(argsLabel);

      var result = el('div', 'op-result');
      result.hidden = true;
      body.appendChild(result);

      var errBox = el('div', 'field-error');
      body.appendChild(errBox);

      var submitBtn = document.createElement('button');
      submitBtn.type = 'button';
      submitBtn.className = 'primary';
      submitBtn.textContent = t('plugins.run_submit');
      submitBtn.addEventListener('click', async function () {
        errBox.textContent = '';
        var op = opInput.value.trim();
        if (!op) { errBox.textContent = t('common.required'); return; }
        var params;
        try {
          params = JSON.parse(argsArea.value || '{}');
          if (params == null || typeof params !== 'object' || Array.isArray(params)) throw new Error('object');
        } catch (_) {
          errBox.textContent = t('plugins.run_args') + ': JSON';
          return;
        }
        var payload = Object.assign({ op: op }, params);
        try {
          var res = await api('/api/plugins/' + encodeURIComponent(plugin.id) + '/op', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(payload)
          });
          result.hidden = false;
          result.className = 'op-result';
          result.textContent = JSON.stringify(res, null, 2);
        } catch (e) {
          result.hidden = false;
          result.className = 'op-result err';
          result.textContent = e.message;
        }
      });

      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
      cancelBtn.className = 'mini ghost';
      cancelBtn.textContent = t('common.cancel');
      cancelBtn.addEventListener('click', closeModal);
      actions.appendChild(cancelBtn);
      actions.appendChild(submitBtn);
    }

    // ---------- 安装 / 扫描 ----------

    var installBtn = document.getElementById('pl-install-btn');
    var fileInput = document.getElementById('pl-install-file');
    if (installBtn && fileInput) {
      installBtn.addEventListener('click', function () { fileInput.click(); });
      // 空列表里的安装入口与工具栏那个是同一个动作。
      var emptyInstall = document.getElementById('pl-install-empty');
      if (emptyInstall) emptyInstall.addEventListener('click', function () { fileInput.click(); });
      fileInput.addEventListener('change', async function () {
        var file = fileInput.files && fileInput.files[0];
        if (!file) return;
        var fd = new FormData();
        fd.append('file', file);
        try {
          await api('/api/plugins/install', { method: 'POST', body: fd });
          hideError();
          refresh();
        } catch (e) { showError(e.message); }
        fileInput.value = '';
      });
    }

    var rescanBtn = document.getElementById('pl-rescan-btn');
    if (rescanBtn) {
      rescanBtn.addEventListener('click', async function () {
        try {
          await api('/api/plugins/rescan', { method: 'POST' });
          hideError();
          refresh();
        } catch (e) { showError(e.message); }
      });
    }

    window.addEventListener('status', function (e) {
      var p = (e.detail && e.detail.plugins) || {};
      if (p.root) setText('pl-dir', p.root);
      refresh();
    });
    refresh();
  }

  // ================= 平台设置 =================

  // ---------- 设置页：平台运行日志查看 ----------

  var LOG_LEVELS = ['debug', 'info', 'warn', 'error'];

  function initLogViewer() {
    var list = document.getElementById('lg-list');
    if (!list) return;
    var meta = document.getElementById('lg-meta');
    var levelSel = document.getElementById('lg-level');
    var fileSel = document.getElementById('lg-file');
    var limitSel = document.getElementById('lg-limit');
    var clearBtn = document.getElementById('lg-clear');
    // 日志页用自己的横幅，设置页用顶部那条：两处都可能承载错误提示。
    var errorBox = document.getElementById('lg-error') || document.getElementById('st-error');
    // 页面在可见时固定按这个节奏拉一次：没有人会每三秒点一次刷新。
    var AUTO_MS = 3000;

    function showError(msg) {
      if (!errorBox) return;
      errorBox.textContent = msg;
      errorBox.hidden = false;
    }

    // 时间取本地 HH:mm:ss.SSS，与日志条目里的纳秒/毫秒时间对齐显示。
    function fmtTime(iso) {
      if (!iso) return '-';
      var d = new Date(iso);
      if (isNaN(d.getTime())) return iso;
      function p2(n) { return (n < 10 ? '0' : '') + n; }
      var ms = d.getMilliseconds();
      return p2(d.getHours()) + ':' + p2(d.getMinutes()) + ':' + p2(d.getSeconds()) +
        '.' + (ms < 100 ? '0' : '') + (ms < 10 ? '0' : '') + ms;
    }

    // 文件清单回填下拉；空值选项代表读内存环形缓冲，已选文件在刷新后尽量保留。
    function fillFiles(files, active) {
      var keep = active != null ? active : fileSel.value;
      fileSel.textContent = '';
      var ring = document.createElement('option');
      ring.value = '';
      ring.textContent = t('settings.log.file_ring');
      fileSel.appendChild(ring);
      (files || []).forEach(function (f) {
        var o = document.createElement('option');
        o.value = f.name;
        o.textContent = f.name;
        fileSel.appendChild(o);
      });
      fileSel.value = keep || '';
    }

    function queryUrl() {
      var q = new URLSearchParams();
      q.set('limit', limitSel.value || '200');
      q.set('level', levelSel.value || 'debug');
      // 组件过滤界面未提供入口，固定空值，后端按不过滤处理。
      q.set('comp', '');
      var file = fileSel.value || '';
      if (file) q.set('file', file);
      return '/api/logs?' + q.toString();
    }

    // 一行：时间 级别 [组件] 消息 k=v…；只创建文本节点，不拼 HTML。
    function buildRow(entry) {
      var lv = entry.level || 'info';
      if (LOG_LEVELS.indexOf(lv) < 0) lv = 'info';
      var row = el('div', 'logrow');
      row.appendChild(el('span', 'logtime mono', fmtTime(entry.ts)));
      row.appendChild(el('span', 'lv-' + lv, lv.toUpperCase()));
      row.appendChild(el('span', 'logcomp', entry.comp ? '[' + entry.comp + ']' : ''));
      var msgBox = el('span', 'logmsg', entry.msg || '');
      var fields = entry.fields || {};
      Object.keys(fields).forEach(function (k) {
        var v = fields[k];
        msgBox.appendChild(document.createTextNode('  ' + k + '=' + (v == null ? '' : v)));
      });
      row.appendChild(msgBox);
      return row;
    }

    function render(data) {
      // 自动刷新每 3 秒重画一次，滚动位置要保住：否则正在翻旧记录的人
      // 每次都被弹回顶部。
      var keepTop = list.scrollTop;
      // 本来就停在底部的人是在追最新一条：重画后跟着滚到底，不用手动往下拖。
      var atBottom = list.scrollHeight - keepTop - list.clientHeight < 24;
      list.textContent = '';
      var entries = data.entries || [];
      if (!entries.length) {
        list.appendChild(el('div', 'empty-line', t('settings.log.empty')));
      } else {
        entries.forEach(function (e) { list.appendChild(buildRow(e)); });
      }
      list.scrollTop = atBottom ? list.scrollHeight : keepTop;
      if (meta) {
        meta.textContent = t('settings.log.meta', {
          n: entries.length,
          dir: data.dir || '-',
          level: data.level || (levelSel.value || '-')
        });
      }
      // 日志页底部那块只读状态：参数的真实来源是配置，这里只映出当前生效值。
      setText('lg-root', data.dir || '-');
      setText('lg-level-now', data.level || '-');
      setText('lg-size', data.max_size_mb == null ? '-' : data.max_size_mb);
      setText('lg-days', data.keep_days == null ? '-' : data.keep_days);
    }

    async function load() {
      // 后台标签页不发请求；切回可见时立刻补一次，再回到定时节奏。
      if (document.visibilityState !== 'visible') return;
      try {
        var data = await api(queryUrl());
        fillFiles(data.files, data.file || '');
        render(data);
      } catch (e) { showError(e.message); }
    }

    levelSel.addEventListener('change', load);
    fileSel.addEventListener('change', load);
    limitSel.addEventListener('change', load);

    clearBtn.addEventListener('click', async function () {
      if (!window.confirm(t('settings.log.clear_confirm'))) return;
      try {
        await api('/api/logs/clear', { method: 'POST' });
        load();
      } catch (e) { showError(e.message); }
    });

    var toSettings = document.getElementById('lg-to-settings');
    if (toSettings) {
      toSettings.addEventListener('click', function () { window.location.href = '/p/settings'; });
    }

    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'visible') load();
    });

    load();
    setInterval(load, AUTO_MS);
  }

  function initSettings() {
    var errorBox = document.getElementById('st-error');
    var draft = null;

    function showError(msg) {
      errorBox.textContent = msg;
      errorBox.hidden = false;
    }
    function hideError() {
      errorBox.hidden = true;
      errorBox.textContent = '';
    }

    function fillForm(cfg) {
      draft = cfg;
      setChecked('st-log-enabled', !!(cfg.log && cfg.log.enabled));
      setValue('st-log-size', cfg.log && cfg.log.max_size_mb);
      setValue('st-log-days', cfg.log && cfg.log.keep_days);
      // 级别缺省按 info：配置里空值在后端也会补成 info。
      setValue('st-log-level', (cfg.log && cfg.log.level) || 'info');
    }

    // 路径一律展示解析后的绝对路径：配置里存的是相对实例根的值，
    // 界面上不该只看到一个 downloads 让人猜它落在哪。
    function fillPaths(st) {
      if (!st) return;
      setText('st-admin', st.admin_listen);
      setText('st-log-root', st.log_root);
      setText('st-dl-root', (st.downloads && st.downloads.root) || '');
    }

    async function load() {
      try {
        var cfg = await api('/api/config');
        fillForm(cfg);
        hideError();
      } catch (e) { showError(e.message); }
      await loadAuth();
    }

    // 访问控制：账号不走 /api/config（那边是整份回写，凭据会被冲掉）。
    async function loadAuth() {
      if (!document.getElementById('st-auth-enabled')) return;
      try {
        var a = await api('/api/auth');
        authState = a;
        setChecked('st-auth-enabled', !!a.enabled);
        setValue('st-auth-user', a.user || '');
        setValue('st-auth-ttl', Math.round((a.session_ttl_sec || 0) / 60) || 720);
        var pass = document.getElementById('st-auth-pass');
        pass.value = '';
        pass.placeholder = a.has_password ? t('settings.auth.pass_set') : '';
        setText('st-auth-state', a.enabled ? t('settings.auth.on') : t('settings.auth.off'));
      } catch (_) { /* 登录模块缺失时整块静默：能力不在，不该在界面上留个红条 */ }
    }

    // 改动即保存：这两块不再有「保存」按钮。开关与下拉立刻提交；
    // 文本与数字等 change（失焦）后 400ms 再提交，避免把打到一半的值写进配置。
    var SAVE_DELAY = 400;
    var authState = { enabled: false, has_password: false };

    function debounce(fn, ms) {
      var timer = null;
      return function () {
        clearTimeout(timer);
        timer = setTimeout(fn, ms);
      };
    }

    // 登录这块的唯一提交口：所有字段的变化都走这里，保证不会出现
    // 「已启用但没有密码」这种半截配置。enable 且无可用密码时只展开输入区。
    async function saveAuthNow() {
      var enabledBox = document.getElementById('st-auth-enabled');
      if (!enabledBox) return;
      var passInput = document.getElementById('st-auth-pass');
      var pass = passInput ? passInput.value : '';
      if (enabledBox.checked && !authState.has_password && pass.length < 6) {
        if (!pass && passInput) passInput.focus();
        return;
      }
      var body = {
        enabled: enabledBox.checked,
        user: document.getElementById('st-auth-user').value.trim(),
        session_ttl_sec: Math.max(1, num('st-auth-ttl', 720)) * 60
      };
      if (pass.length >= 6) body.password = pass;
      try {
        var r = await api('/api/auth', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body)
        });
        hideError();
        if (r && r.auth) authState = r.auth;
        // 保存成功后密码框清空、占位改回「留空表示不修改」：密码不该停在页面上。
        await loadAuth();
        pollStatus();
      } catch (e) { showError(e.message); }
    }

    var saveAuthSoon = debounce(saveAuthNow, SAVE_DELAY);
    ['st-auth-enabled', 'st-auth-pass'].forEach(function (id) {
      var n = document.getElementById(id);
      if (n) n.addEventListener('change', saveAuthNow);
    });
    ['st-auth-user', 'st-auth-ttl'].forEach(function (id) {
      var n = document.getElementById(id);
      if (n) n.addEventListener('change', saveAuthSoon);
    });

    // 以加载到的配置为基线，只覆盖改动的段落；其余段落原样带回。
    function postConfig(patch) {
      var next = JSON.parse(JSON.stringify(draft || {}));
      if (patch.log) next.log = patch.log;
      if (patch.download) next.download = patch.download;
      if (patch.admin_listen) next.admin_listen = patch.admin_listen;
      if (patch.log_dir) next.log.dir = patch.log_dir;
      if (patch.dl_dir) next.download.dir = patch.dl_dir;
      return api('/api/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(next)
      });
    }

    function num(id, fallback) {
      var v = parseInt(document.getElementById(id).value, 10);
      return isNaN(v) ? fallback : v;
    }

    // 日志参数同样改动即保存：开关/级别立刻提交，数字失焦后防抖提交。
    async function saveLogNow() {
      var enabledBox = document.getElementById('st-log-enabled');
      // 基线还没拉回来时不要提交：整份回写会把别的段落冲成空值。
      if (!enabledBox || !draft) return;
      try {
        await postConfig({
          log: {
            enabled: enabledBox.checked,
            dir: (draft && draft.log && draft.log.dir) || 'logs',
            max_size_mb: num('st-log-size', 0),
            keep_days: num('st-log-days', 0),
            level: document.getElementById('st-log-level').value
          }
        });
        hideError();
        // 不重新拉整份配置：那会把用户正在编辑的其它字段冲掉，
        // 只把提交成功的这一段同步回基线，供下一次整份回写使用。
        if (draft && draft.log) {
          draft.log.enabled = enabledBox.checked;
          draft.log.max_size_mb = num('st-log-size', 0);
          draft.log.keep_days = num('st-log-days', 0);
          draft.log.level = document.getElementById('st-log-level').value;
        }
        pollStatus();
      } catch (e) { showError(e.message); }
    }

    var saveLogSoon = debounce(saveLogNow, SAVE_DELAY);
    ['st-log-enabled', 'st-log-level'].forEach(function (id) {
      var n = document.getElementById(id);
      if (n) n.addEventListener('change', saveLogNow);
    });
    ['st-log-size', 'st-log-days'].forEach(function (id) {
      var n = document.getElementById(id);
      if (n) n.addEventListener('change', saveLogSoon);
    });


    // 控制台地址与目录的编辑弹层：单项修改，确认后整份配置提交。
    function openEditModal(kind) {
      var titles = {
        admin: t('settings.modal_console'),
        logdir: t('settings.modal_dir'),
        dldir: t('settings.modal_dir')
      };
      var labels = {
        admin: t('settings.edit_console'),
        logdir: t('settings.log.dir'),
        dldir: t('settings.dl.dir')
      };
      var current = '';
      if (kind === 'admin') current = draft && draft.admin_listen;
      else if (kind === 'logdir') current = draft && draft.log && draft.log.dir;
      else current = draft && draft.download && draft.download.dir;

      var dlg = openModal({ title: titles[kind] });
      var body = dlg.querySelector('.modal-body');
      var actions = dlg.querySelector('.modal-actions');

      var label = el('label');
      label.appendChild(el('span', '', labels[kind]));
      var input = document.createElement('input');
      input.type = 'text';
      input.value = current || '';
      // 单项提交：目录选择器选完即走这里，手填的值由底部按钮确认。
      async function submitEdit(v) {
        if (!v) { errBox.textContent = t('common.required'); return; }
        var patch = {};
        if (kind === 'admin') patch.admin_listen = v;
        else if (kind === 'logdir') patch.log_dir = v;
        else patch.dl_dir = v;
        try {
          await postConfig(patch);
          closeModal();
          hideError();
          await load();
          pollStatus();
        } catch (e) {
          errBox.textContent = e.message;
        }
      }

      if (kind !== 'admin' && window.USPicker) {
        // 目录不靠手打：平台自带本机目录选择器，选中即回填并直接保存。
        var row = el('div', 'btnrow');
        row.style.justifyContent = 'space-between';
        row.style.gap = '10px';
        row.appendChild(input);
        var browse = document.createElement('button');
        browse.type = 'button';
        browse.className = 'mini ghost';
        browse.textContent = t('settings.browse');
        browse.addEventListener('click', async function () {
          var r = await window.USPicker.pickDir({ title: labels[kind], start: input.value.trim() });
          if (r && r.paths && r.paths.length) {
            input.value = r.paths[0];
            await submitEdit(r.paths[0].trim());
          }
        });
        row.appendChild(browse);
        label.appendChild(row);
      } else {
        label.appendChild(input);
      }
      body.appendChild(label);

      if (kind !== 'admin') {
        var hint = el('div', 'hint', t('settings.path_scope'));
        body.appendChild(hint);
      }

      var errBox = el('div', 'field-error');
      body.appendChild(errBox);

      var saveBtn = document.createElement('button');
      saveBtn.type = 'button';
      saveBtn.className = 'primary';
      saveBtn.textContent = t('common.ok');
      saveBtn.addEventListener('click', function () { submitEdit(input.value.trim()); });

      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
      cancelBtn.className = 'mini ghost';
      cancelBtn.textContent = t('common.cancel');
      cancelBtn.addEventListener('click', closeModal);
      actions.appendChild(cancelBtn);
      actions.appendChild(saveBtn);
    }

    document.querySelectorAll('[data-edit]').forEach(function (btn) {
      btn.addEventListener('click', function () { openEditModal(btn.getAttribute('data-edit')); });
    });

    var exportBtn = document.getElementById('st-export');
    if (exportBtn) {
      exportBtn.addEventListener('click', function () {
        window.location.href = '/api/config/export';
      });
    }

    // 日志查看器搬到了独立的日志页：这里只留一个入口，避免两处各有一份轮询。
    var openLogs = document.getElementById('st-open-logs');
    if (openLogs) {
      openLogs.addEventListener('click', function () { window.location.href = '/p/logs'; });
    }

    var importBtn = document.getElementById('st-import');
    var importFile = document.getElementById('st-import-file');
    if (importBtn && importFile) {
      importBtn.addEventListener('click', function () { importFile.click(); });
      importFile.addEventListener('change', async function () {
        var file = importFile.files && importFile.files[0];
        if (!file) return;
        var text = await file.text();
        try {
          await api('/api/config/import', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: text
          });
          hideError();
          await load();
          pollStatus();
        } catch (e) { showError(e.message); }
        importFile.value = '';
      });
    }

    var restartBtn = document.getElementById('st-restart');
    if (restartBtn) {
      restartBtn.addEventListener('click', async function () {
        try {
          await api('/api/restart', { method: 'POST' });
        } catch (e) { showError(e.message); }
      });
    }

    var stopBtn = document.getElementById('st-stop');
    if (stopBtn) {
      stopBtn.addEventListener('click', function () {
        if (!window.confirm(t('settings.stop_confirm'))) return;
        api('/api/stop', { method: 'POST' }).catch(function (e) { showError(e.message); });
      });
    }

    window.addEventListener('status', function (e) {
      if (e.detail) fillPaths(e.detail);
    });

    load();
  }

  // ---------- 偏好：皮肤与语言 ----------

  var LANGS = [['zh', '简体中文'], ['en', 'English'], ['ru', 'Русский'], ['fr', 'Français'], ['de', 'Deutsch'], ['ja', '日本語'], ['ko', '한국어']];

  function initPreferences() {
    var themeSel = document.getElementById('st-theme');
    if (themeSel) {
      themeSel.value = themeMode;
      themeSel.addEventListener('change', function () { applyTheme(themeSel.value, true); });
    }
    var langSel = document.getElementById('st-lang');
    if (langSel) {
      LANGS.forEach(function (it) {
        var o = document.createElement('option');
        o.value = it[0];
        o.textContent = it[1];
        if (it[0] === lang) o.selected = true;
        langSel.appendChild(o);
      });
      langSel.addEventListener('change', function () {
        try { localStorage.setItem('us.lang', langSel.value); } catch (_) { /* 忽略 */ }
        var u = new URL(location.href);
        u.searchParams.set('lang', langSel.value);
        location.href = u.toString();
      });
    }
  }

  // ---------- 启动 ----------

  // 顶部四个 chip 由全站状态统一填，任何页面都在。
  // 状态里没有的能力就不显示这个 chip：没有下载能力的产物不该顶一个「下载 0」。
  function toggleChip(id, present) {
    var node = document.getElementById(id);
    if (!node) return;
    var chip = node.closest('.chip');
    if (chip) chip.hidden = !present;
  }

  window.addEventListener('status', function (e) {
    var st = e.detail || {};
    var p = st.plugins || {};
    var d = st.downloads || {};
    if (st.version) setText('chip-version', 'v' + st.version);
    toggleChip('chip-uptime', st.uptime_sec != null);
    toggleChip('chip-plugins', !!st.plugins);
    toggleChip('chip-downloads', !!st.downloads);
    setText('chip-plugins', (p.enabled || 0) + '/' + (p.total || 0));
    setText('chip-downloads', d.running || 0);
    var conn = document.getElementById('conn');
    if (conn) {
      conn.className = 'pill ok';
      conn.textContent = t('chip.online');
    }
  });

  bootPage(function () {
    applyI18n(document);
    initPreferences();
    initDownloadCenter();
    initNotificationCenter();
    startTopClock();
    startStatusPolling();
    // 页面由产品自己渲染时（片段根节点标 data-ui="product"），平台只保留壳子能力，
    // 不再初始化平台自带的面板/插件/设置逻辑，避免抢同一批节点。
    var ownedByProduct = document.querySelector('[data-ui="product"]');
    if (!ownedByProduct) {
      if (document.getElementById('page-overview')) initOverview();
      if (document.getElementById('page-plugins')) initPlugins();
      if (document.getElementById('page-settings')) initSettings();
    }
    // 日志查看器跟着节点走：设置页不再内嵌它，日志页自己带一份。
    if (document.getElementById('lg-list')) initLogViewer();
  });

  window.US = {
    t: t,
    api: api,
    openModal: openModal,
    closeModal: closeModal,
    applyI18n: applyI18n,
    bootPage: bootPage,
    formatUptime: formatUptime,
    applyTheme: applyTheme
  };
})();
