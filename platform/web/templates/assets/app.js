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
  function applyI18n(root) {
    var scope = root || document;
    var nodes = scope.querySelectorAll('[data-i18n]');
    for (var i = 0; i < nodes.length; i++) nodes[i].textContent = t(nodes[i].getAttribute('data-i18n'));
    nodes = scope.querySelectorAll('[data-i18n-ph]');
    for (var j = 0; j < nodes.length; j++) nodes[j].placeholder = t(nodes[j].getAttribute('data-i18n-ph'));
    nodes = scope.querySelectorAll('[data-i18n-title]');
    for (var k = 0; k < nodes.length; k++) nodes[k].title = t(nodes[k].getAttribute('data-i18n-title'));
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
    overlay.className = 'modal-overlay';

    var dlg = document.createElement('div');
    dlg.className = 'modal';
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');

    var head = document.createElement('div');
    head.className = 'modal-head';
    var title = document.createElement('span');
    title.textContent = meta.title || '';
    var closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'sm ghost';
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

  // ---------- 帮助气泡 ----------

  function openHelp(btn) {
    var key = btn.getAttribute('data-help');
    var dict = window.__i18n || {};
    openModal({ title: t(key), body: dict[key + '_text'] || t(key) });
  }

  document.addEventListener('click', function (e) {
    var btn = e.target.closest ? e.target.closest('[data-help]') : null;
    if (btn) openHelp(btn);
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

  // 顶部状态与概览的运行时长：本地每秒推进，轮询只负责校准基准。
  var uptimeBase = null;
  function startTopClock() {
    window.addEventListener('status', function (e) {
      var d = e.detail || {};
      uptimeBase = { sec: d.uptime_sec || 0, at: Date.now() };
      var pill = document.getElementById('top-state');
      if (pill) pill.classList.remove('bad');
      var dot = document.getElementById('top-dot');
      if (dot) dot.className = 'dot ok';
    });
    setInterval(function () {
      if (!uptimeBase) return;
      var sec = uptimeBase.sec + Math.floor((Date.now() - uptimeBase.at) / 1000);
      var txt = formatUptime(sec);
      setText('top-state-text', txt);
      var ov = document.getElementById('ov-uptime');
      if (ov) ov.textContent = txt;
      // 插件行里的常驻运行时间：只改文本，不重建行。
      var svcNodes = document.querySelectorAll('.svc-uptime[data-base]');
      for (var i = 0; i < svcNodes.length; i++) {
        var node = svcNodes[i];
        var base = parseInt(node.getAttribute('data-base'), 10) || 0;
        var at = parseInt(node.getAttribute('data-at'), 10) || Date.now();
        svcNodes[i].textContent = t('plugins.svc_uptime', {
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

  function formatUptime(sec) {
    if (sec == null || isNaN(sec)) return '-';
    sec = Math.floor(sec);
    var d = Math.floor(sec / 86400);
    var h = Math.floor((sec % 86400) / 3600);
    var m = Math.floor((sec % 3600) / 60);
    var s = sec % 60;
    var parts = [];
    if (d) parts.push(d + 'd');
    parts.push(h + 'h', m + 'm', s + 's');
    return parts.join(' ');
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
    var newBtn = document.getElementById('dl-new');
    var form = document.getElementById('dl-form');
    var list = document.getElementById('dl-list');
    var empty = document.getElementById('dl-empty');
    var badge = document.getElementById('dl-badge');
    var errBox = document.getElementById('dl-error');
    if (!pop || !openBtn) return;

    var timer = null;
    var open = false;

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

    function findRow(id) {
      for (var i = 0; i < list.children.length; i++) {
        if (list.children[i].getAttribute('data-dl-row') === id) return list.children[i];
      }
      return null;
    }

    function buildRow(j) {
      var row = el('div', 'dl-item');
      row.setAttribute('data-dl-row', j.id);

      var top = el('div', 'dl-item-top');
      top.appendChild(el('span', 'dl-item-name', j.dest || j.url || j.id));
      top.appendChild(el('span', 'dl-item-state', ''));
      row.appendChild(top);

      var bar = el('div', 'dl-bar');
      bar.appendChild(el('i'));
      row.appendChild(bar);

      var meta = el('div', 'dl-item-meta');
      meta.appendChild(el('span', 'mono dl-progress', ''));
      meta.appendChild(el('span', 'spacer'));
      meta.appendChild(el('span', 'mono dl-url', j.url || ''));
      row.appendChild(meta);

      var err = el('div', 'dl-item-err');
      err.hidden = true;
      row.appendChild(err);

      var act = el('div', 'dl-item-act');
      var btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'sm';
      btn.setAttribute('data-dl-id', j.id);
      btn.setAttribute('data-dl-act', '');
      act.appendChild(btn);
      row.appendChild(act);
      return row;
    }

    function updateRow(row, j) {
      var st = row.querySelector('.dl-item-state');
      st.textContent = stateLabel(j.state);
      st.className = 'dl-item-state ' + stateClass(j.state);

      var fill = row.querySelector('.dl-bar i');
      var pct = 0;
      if (j.total && j.total > 0) pct = Math.min(100, Math.round(j.done / j.total * 100));
      else if (j.state === 'done') pct = 100;
      fill.style.width = pct + '%';

      var prog = row.querySelector('.dl-progress');
      prog.textContent = j.total && j.total > 0
        ? j.done + ' / ' + j.total
        : t('downloads.bytes') + ' ' + (j.done || 0);

      var url = row.querySelector('.dl-url');
      url.textContent = j.url || '';

      var err = row.querySelector('.dl-item-err');
      if (j.err) {
        err.textContent = j.err;
        err.hidden = false;
      } else {
        err.hidden = true;
      }

      var btn = row.querySelector('[data-dl-act]');
      var cancellable = j.state === 'queued' || j.state === 'running';
      btn.setAttribute('data-dl-act', cancellable ? 'cancel' : 'delete');
      btn.textContent = cancellable ? t('downloads.act.cancel') : t('downloads.act.delete');
      btn.classList.toggle('danger', !cancellable);
    }

    function render(items) {
      var seen = {};
      items.forEach(function (j) {
        seen[j.id] = true;
        var row = findRow(j.id);
        if (!row) {
          row = buildRow(j);
          list.appendChild(row);
        }
        updateRow(row, j);
      });
      Array.prototype.slice.call(list.children).forEach(function (child) {
        if (!seen[child.getAttribute('data-dl-row')]) child.remove();
      });
      if (empty) empty.hidden = items.length > 0;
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
    if (newBtn && form) {
      newBtn.addEventListener('click', function () {
        form.hidden = !form.hidden;
        if (!form.hidden) {
          var urlInput = form.querySelector('input[name="url"]');
          if (urlInput) urlInput.focus();
        }
      });
    }

    // 浮层外点击关闭；点浮层内部不关。
    document.addEventListener('mousedown', function (e) {
      if (!open) return;
      if (pop.contains(e.target) || openBtn.contains(e.target)) return;
      closePop();
    });

    if (form) {
      form.addEventListener('submit', async function (e) {
        e.preventDefault();
        var fd = new FormData(form);
        var sizeRaw = String(fd.get('size') || '').trim();
        var payload = {
          url: String(fd.get('url') || '').trim(),
          dest: String(fd.get('dest') || '').trim(),
          sha256: String(fd.get('sha256') || '').trim(),
          size: sizeRaw === '' ? 0 : parseInt(sizeRaw, 10)
        };
        try {
          await api('/api/downloads', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(payload)
          });
          showError('');
          form.reset();
          form.hidden = true;
          refresh();
        } catch (err) { showError(err.message); }
      });
    }

    list.addEventListener('click', async function (e) {
      var btn = e.target.closest ? e.target.closest('[data-dl-act]') : null;
      if (!btn) return;
      var id = btn.getAttribute('data-dl-id');
      var act = btn.getAttribute('data-dl-act');
      try {
        if (act === 'cancel') {
          await api('/api/downloads/' + encodeURIComponent(id) + '/cancel', { method: 'POST' });
        } else if (act === 'delete') {
          await api('/api/downloads/' + encodeURIComponent(id), { method: 'DELETE' });
        }
        showError('');
        refresh();
      } catch (err) { showError(err.message); }
    });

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

  // ================= 概览页 =================

  function initOverview() {
    function render(st) {
      setText('ov-version', st.version);
      setText('ov-commit', st.commit);
      setText('ov-built', fmtWhen(st.built));
      setText('ov-console-addr', st.admin_listen);
      setText('ov-config-path', st.config_path);
      setText('ov-instance-root', st.instance_root);
      setText('ov-shared-dir', st.shared_dir);

      var p = st.plugins || {};
      setText('ov-plug-total', p.total);
      setText('ov-plug-enabled', p.enabled);
      setText('ov-plug-failed', p.failed);

      var d = st.downloads || {};
      var active = (d.total || 0) - (d.done || 0) - (d.failed || 0);
      setText('ov-dl-active', active < 0 ? 0 : active);
      setText('ov-dl-done', d.done);
      setText('ov-dl-failed', d.failed);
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
      if (!notices.length) {
        ul.appendChild(el('li', 'notice-text', t('common.empty')));
        return;
      }
      notices.forEach(function (n) {
        var li = el('li');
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
      b.className = (opts && opts.danger ? 'danger ' : '') + 'sm';
      b.textContent = text;
      b.setAttribute('data-act', act);
      b.setAttribute('data-id', id);
      if (opts && opts.disabled) b.disabled = true;
      if (opts && opts.title) b.title = opts.title;
      return b;
    }

    function buildRow(p) {
      var row = el('div', 'plug-row');
      row.setAttribute('data-plug', p.id);

      var main = el('div', 'plug-main');
      var title = el('div', 'plug-title');
      title.appendChild(el('b', '', p.name || p.id));
      title.appendChild(el('span', 'tag', kindLabel(p.kind)));
      title.appendChild(el('span', 'mono', p.id));
      if (p.protected) title.appendChild(el('span', 'badge-lock', '🔒 ' + t('plugins.protected_badge')));
      main.appendChild(title);

      var meta = el('div', 'plug-meta');
      if (p.version) meta.appendChild(el('span', 'mono', 'v' + p.version));
      meta.appendChild(el('span', '', t('plugins.protocol', { ver: p.protocol_version || 1, kind: kindLabel(p.kind) })));
      main.appendChild(meta);

      // 反代入口
      if ((p.mounts && p.mounts.length) || (p.service && p.service.state === 'running')) {
        var mounts = el('div', 'mount-list');
        (p.mounts || []).forEach(function (m) {
          var wrap = el('div', 'mount-item');
          var link = el('a', 'mount-link', m.path);
          link.href = m.path;
          wrap.appendChild(link);
          wrap.appendChild(el('span', 'st-sub', m.public ? t('plugins.mount_public') : t('plugins.mount_admin')));
          mounts.appendChild(wrap);
        });
        if (p.service && p.service.state === 'running') {
          var rootWrap = el('div', 'mount-item');
          var rootLink = el('a', 'mount-link', '/plugin/' + p.id + '/');
          rootLink.href = '/plugin/' + p.id + '/';
          rootWrap.appendChild(rootLink);
          mounts.appendChild(rootWrap);
        }
        main.appendChild(mounts);
      }

      // 常驻运行态
      if (p.service && p.kind === 'service') {
        var svc = p.service;
        var line = el('div', 'svc-meta');
        line.appendChild(el('span', 'svc-state', serviceStateLabel(svc)));
        if (svc.pid != null) line.appendChild(el('span', '', t('plugins.svc_pid') + ' ' + svc.pid));
        var up = el('span', 'svc-uptime');
        up.setAttribute('data-base', String(svc.uptime_sec || 0));
        up.setAttribute('data-at', String(Date.now()));
        up.textContent = t('plugins.svc_uptime', { v: formatUptime(svc.uptime_sec || 0) });
        line.appendChild(up);
        line.appendChild(el('span', '', t('plugins.svc_restarts', { v: svc.restarts })));
        line.appendChild(el('span', '', t('plugins.svc_conns', { v: svc.connections })));
        main.appendChild(line);
        if (svc.last_error) main.appendChild(el('div', 'svc-error', svc.last_error));
      }

      row.appendChild(main);

      var side = el('div', 'plug-side');
      if (p.service && p.kind === 'service') {
        var sst = serviceStateLabel(p.service);
        var bad = p.service.healthy === false || p.service.state === 'failed';
        side.appendChild(el('span', 'pill ' + (bad ? 'bad' : ''), sst));
      } else {
        var st = statusOf(p);
        var pill = el('span', 'pill ' + (st.cls === 'err' ? 'bad' : ''), st.main);
        side.appendChild(pill);
      }

      var act = el('div', 'plug-act');
      act.appendChild(actionBtn(t('plugins.act.config'), 'config', p.id));

      var isPageOnly = p.kind !== 'service' && !p.entry;
      if (!isPageOnly) {
        act.appendChild(actionBtn(t('plugins.act.run'), 'run', p.id, { disabled: !p.loaded }));
        if (p.kind === 'service') {
          var state = p.service ? p.service.state : '';
          act.appendChild(actionBtn(t('plugins.svc_start'), 'start', p.id, { disabled: state === 'running' }));
          act.appendChild(actionBtn(t('plugins.svc_stop'), 'stop', p.id, { disabled: state === 'stopped' }));
          act.appendChild(actionBtn(t('plugins.svc_restart'), 'restart', p.id));
        }
      }
      act.appendChild(actionBtn(p.enabled ? t('plugins.act.disable') : t('plugins.act.enable'), 'toggle', p.id, {
        disabled: !!p.protected,
        title: p.protected ? t('plugins.locked_title') : ''
      }));
      act.appendChild(actionBtn(t('plugins.act.remove'), 'remove', p.id, {
        danger: true,
        disabled: !!p.protected,
        title: p.protected ? t('plugins.locked_title') : ''
      }));
      side.appendChild(act);
      row.appendChild(side);
      return row;
    }

    // 签名只取会影响结构的字段；运行时长、连接数这类每秒都会变的值不进来。
    function stableKey(p) {
      var svc = p.service ? [p.service.state, p.service.healthy, p.service.restarts, p.service.pid, p.service.last_error].join('|') : '';
      var mounts = (p.mounts || []).map(function (m) { return m.path + (m.public ? '+' : '-'); }).join(',');
      return [
        p.id, p.name, p.version || '', p.enabled, p.loaded, p.kind, p.entry || '', p.protocol_version || 0,
        p.protected, p.error || '', p.offline || '', p.offline_msg || '',
        (p.capable || []).join(','), mounts, svc
      ].join('~');
    }

    function renderRows(next) {
      items = next;
      var sig = next.map(stableKey).join('\n');
      if (list.__sig === sig) {
        if (countPill) countPill.textContent = String(next.length);
        return;
      }
      list.__sig = sig;
      list.innerHTML = '';
      next.forEach(function (p) { list.appendChild(buildRow(p)); });
      if (empty) empty.hidden = next.length > 0;
      if (countPill) countPill.textContent = String(next.length);
    }

    async function refresh() {
      try {
        var data = await api('/api/plugins');
        hideError();
        renderRows((data && data.items) || []);
      } catch (e) {
        showError(e.message);
      }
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
      cancelBtn.className = 'sm';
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

      var result = el('div', 'modal-result');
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
          result.textContent = JSON.stringify(res, null, 2);
        } catch (e) {
          result.hidden = false;
          result.textContent = e.message;
        }
      });

      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
      cancelBtn.className = 'sm';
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

    window.addEventListener('status', refresh);
    refresh();
  }

  // ================= 平台设置 =================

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
      setValue('st-dl-parallel', cfg.download && cfg.download.parallel);
    }

    // 路径一律展示解析后的绝对路径：配置里存的是相对实例根的值，
    // 界面上不该只看到一个 downloads 让人猜它落在哪。
    function fillPaths(st) {
      if (!st) return;
      setText('st-admin', st.admin_listen);
      setText('st-config-path', st.config_path);
      setText('st-instance-root', st.instance_root);
      setText('st-shared-dir', st.shared_dir);
      setText('st-log-root', st.log_root);
      setText('st-dl-root', (st.downloads && st.downloads.root) || '');
    }

    async function load() {
      try {
        var cfg = await api('/api/config');
        fillForm(cfg);
        hideError();
      } catch (e) { showError(e.message); }
    }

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

    var saveLog = document.getElementById('st-save-log');
    if (saveLog) {
      saveLog.addEventListener('click', async function () {
        try {
          await postConfig({
            log: {
              enabled: document.getElementById('st-log-enabled').checked,
              dir: (draft && draft.log && draft.log.dir) || 'logs',
              max_size_mb: num('st-log-size', 0),
              keep_days: num('st-log-days', 0)
            }
          });
          hideError();
          await load();
          pollStatus();
        } catch (e) { showError(e.message); }
      });
    }

    var saveDl = document.getElementById('st-save-dl');
    if (saveDl) {
      saveDl.addEventListener('click', async function () {
        try {
          await postConfig({
            download: {
              dir: (draft && draft.download && draft.download.dir) || 'downloads',
              parallel: num('st-dl-parallel', 2)
            }
          });
          hideError();
          await load();
          pollStatus();
        } catch (e) { showError(e.message); }
      });
    }

    // 监听与目录的编辑弹层：单项修改，确认后整份配置提交。
    function openEditModal(kind) {
      var titles = {
        admin: t('settings.modal_listen'),
        logdir: t('settings.modal_dir'),
        dldir: t('settings.modal_dir')
      };
      var labels = {
        admin: t('settings.console'),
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
      label.appendChild(input);
      body.appendChild(label);

      if (kind !== 'admin') {
        var hint = el('div', 'update-note', t('settings.path_scope'));
        body.appendChild(hint);
      }

      var errBox = el('div', 'field-error');
      body.appendChild(errBox);

      var saveBtn = document.createElement('button');
      saveBtn.type = 'button';
      saveBtn.className = 'primary';
      saveBtn.textContent = t('common.save');
      saveBtn.addEventListener('click', async function () {
        var v = input.value.trim();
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
      });

      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
      cancelBtn.className = 'sm';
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

    // ---------- 关于 / 更新 ----------

    var aboutBody = document.getElementById('about-body');
    var aboutCheckBtn = document.getElementById('about-check');
    var updateTimer = null;
    var updateSnapshot = null;

    function isDlActive(dl) {
      return dl && (dl.state === 'running' || dl.state === 'queued');
    }

    function stopUpdatePoll() {
      if (updateTimer) { clearInterval(updateTimer); updateTimer = null; }
    }

    function scheduleUpdatePoll() {
      stopUpdatePoll();
      if (isDlActive(updateSnapshot && updateSnapshot.download)) {
        updateTimer = setInterval(loadUpdate, 1000);
      }
    }

    function fmtSizeMB(bytes) {
      if (!bytes) return '0.0';
      return (bytes / (1024 * 1024)).toFixed(1);
    }

    function renderUpdate(snap) {
      updateSnapshot = snap;
      aboutBody.innerHTML = '';
      if (!snap) return;
      var meta = document.getElementById('about-meta');
      if (meta) meta.hidden = false;

      setText('about-current', (window.__product || '') + ' ' + (snap.current || ''));
      setText('about-channel', t('about.channel', { v: snap.channel || '' }));
      setText('about-checked', snap.checked_at
        ? t('about.checked_at', { v: snap.checked_at })
        : t('about.checked_never'));

      var dl = snap.download || {};
      var active = isDlActive(dl);

      if (snap.insecure) aboutBody.appendChild(el('div', 'update-note', t('update.insecure')));

      var resultRow = el('div', 'update-result');
      if (snap.available) {
        if (snap.downgrade) {
          resultRow.appendChild(el('div', '', t('update.downgrade_hint', { latest: snap.latest || '' })));
        } else {
          resultRow.appendChild(el('div', '', t('update.new_version', { v: snap.latest || '' })));
          if (snap.release && snap.release.date) resultRow.appendChild(el('div', 'st-sub', t('update.date', { v: snap.release.date })));
          if (snap.asset && snap.asset.size != null) resultRow.appendChild(el('div', 'st-sub', t('update.size', { v: fmtSizeMB(snap.asset.size) })));
          if (snap.release && snap.release.notes) resultRow.appendChild(el('div', 'update-notes', snap.release.notes));
        }
      } else if (snap.latest) {
        resultRow.appendChild(el('div', '', t('update.latest')));
      } else if (snap.last_error) {
        resultRow.appendChild(el('div', 'update-error', snap.last_error));
      }
      aboutBody.appendChild(resultRow);

      var actionRow = el('div', 'row-actions');

      if (active) {
        var pct = dl.total > 0 ? Math.round(dl.done / dl.total * 100) : 0;
        var bar = el('div', 'progress-bar');
        var fill = el('div', 'progress-fill');
        fill.style.width = pct + '%';
        bar.appendChild(fill);
        actionRow.appendChild(bar);
        actionRow.appendChild(el('span', 'st-sub', t('update.downloading') + ' ' + dl.done + '/' + dl.total + ' (' + pct + '%)'));

        var btnCancel = document.createElement('button');
        btnCancel.type = 'button';
        btnCancel.className = 'sm';
        btnCancel.textContent = t('update.cancel');
        btnCancel.addEventListener('click', doCancel);
        actionRow.appendChild(btnCancel);
      } else if (dl.state === 'done') {
        var btnInstall = document.createElement('button');
        btnInstall.type = 'button';
        btnInstall.className = 'primary sm';
        btnInstall.textContent = t('update.install');
        btnInstall.addEventListener('click', doInstall);
        actionRow.appendChild(btnInstall);
      } else if (dl.state === 'failed') {
        aboutBody.appendChild(el('div', 'update-error', dl.err || ''));
        var btnRetry = document.createElement('button');
        btnRetry.type = 'button';
        btnRetry.className = 'sm';
        btnRetry.textContent = t('update.retry');
        btnRetry.addEventListener('click', doCheck);
        actionRow.appendChild(btnRetry);
      } else if (snap.available) {
        var btnDl = document.createElement('button');
        btnDl.type = 'button';
        btnDl.className = 'primary sm';
        btnDl.textContent = snap.downgrade ? t('update.downgrade') : t('update.download');
        btnDl.addEventListener('click', function () {
          if (snap.downgrade && !window.confirm(t('update.downgrade_help'))) return;
          doDownload(snap.latest);
        });
        actionRow.appendChild(btnDl);
      }

      aboutBody.appendChild(actionRow);
      scheduleUpdatePoll();
    }

    function renderUpdateError(err) {
      if (err && err.code === 'not_available') { showNoFeed(); return; }
      aboutBody.innerHTML = '';
      aboutBody.appendChild(el('div', 'update-error', err.message));
      var row = el('div', 'row-actions');
      var btnRetry = document.createElement('button');
      btnRetry.type = 'button';
      btnRetry.className = 'sm';
      btnRetry.textContent = t('update.retry');
      btnRetry.addEventListener('click', doCheck);
      row.appendChild(btnRetry);
      aboutBody.appendChild(row);
    }

    function showNoFeed() {
      updateSnapshot = null;
      stopUpdatePoll();
      var meta = document.getElementById('about-meta');
      if (meta) meta.hidden = true;
      aboutBody.innerHTML = '';
      aboutBody.appendChild(el('div', 'update-note', t('update.no_feed')));
    }

    async function loadUpdate() {
      try {
        var snap = await api('/api/update');
        renderUpdate(snap);
      } catch (e) {
        if (e.code === 'not_available') {
          showNoFeed();
        } else {
          renderUpdateError(e);
        }
      }
    }

    async function doCheck() {
      aboutCheckBtn.disabled = true;
      aboutCheckBtn.textContent = t('update.checking');
      try {
        var snap = await api('/api/update/check', { method: 'POST' });
        renderUpdate(snap);
      } catch (e) { renderUpdateError(e); }
      finally {
        aboutCheckBtn.disabled = false;
        aboutCheckBtn.textContent = t('update.check');
      }
    }

    async function doDownload(version) {
      try {
        var snap = await api('/api/update/download', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ version: version })
        });
        renderUpdate(snap);
      } catch (e) { renderUpdateError(e); }
    }

    async function doCancel() {
      try {
        var snap = await api('/api/update/cancel', { method: 'POST' });
        renderUpdate(snap);
      } catch (e) { renderUpdateError(e); }
    }

    async function doInstall() {
      var version = updateSnapshot && updateSnapshot.latest;
      aboutBody.appendChild(el('div', 'update-note', t('update.installing')));
      try {
        await api('/api/update/apply', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ version: version })
        });
      } catch (e) {
        aboutBody.appendChild(el('div', 'update-error', e.message));
      }
    }

    if (aboutCheckBtn) aboutCheckBtn.addEventListener('click', doCheck);

    loadUpdate();
    load();
  }

  // ---------- 启动 ----------

  bootPage(function () {
    applyI18n(document);
    initDownloadCenter();
    startTopClock();
    startStatusPolling();
    if (document.getElementById('page-overview')) initOverview();
    if (document.getElementById('page-plugins')) initPlugins();
    if (document.getElementById('page-settings')) initSettings();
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