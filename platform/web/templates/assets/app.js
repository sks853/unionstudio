/*
 * 平台控制台前端脚本。
 * 设计要点：
 *  1. 全站只有一个 /api/status 轮询入口，状态变化后派发 status 事件，各页面自行监听刷新，
 *     避免每个页面各开一个定时器堆叠；
 *  2. 所有写操作走统一 api() 封装，后端错误体 {error:{message}} 被还原成 Error，
 *     由调用方显示在操作位置附近；
 *  3. 文案全部走 i18n，静态文案用 data-i18n 在启动时填充，动态文案用 t() 取。
 */
(function () {
  'use strict';

  var lang = window.__lang || 'zh';

  // 取文案：字典缺键时返回键名本身，便于在界面上发现漏翻，而不是静默空白。
  // vars 用于 {占位符} 插值，例如 t('plugins.protocol', {ver: 2})。
  function t(key, vars) {
    // __i18n 是后端按当前语言合并好的一层扁平字典（缺项已用中文补齐），不再按语言分层。
    var dict = window.__i18n || {};
    var s = dict[key] != null ? dict[key] : key;
    if (vars) {
      Object.keys(vars).forEach(function (k) {
        s = s.replace(new RegExp('\\{' + k + '\\}', 'g'), String(vars[k]));
      });
    }
    return s;
  }

  // 把 root 子树里所有 data-i18n 元素的文案填充一遍；动态渲染完 DOM 后调用。
  function applyI18n(root) {
    var scope = root || document;
    var nodes = scope.querySelectorAll('[data-i18n]');
    for (var i = 0; i < nodes.length; i++) {
      nodes[i].textContent = t(nodes[i].getAttribute('data-i18n'));
    }
  }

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
      // 保留后端错误码（not_available / check_failed / verify_failed 等），供页面区分处理。
      err.code = body && body.error && body.error.code ? body.error.code : '';
      throw err;
    }
    return body;
  }

  // ---------- 弹层 ----------

  var lastTrigger = null;
  var activeModal = null;

  // openModal 返回弹层对话框元素；调用方往 .modal-body 里填内容、往 .modal-actions 里加按钮。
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
    closeBtn.className = 'mini';
    closeBtn.textContent = t('common.close');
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

    // 焦点落到弹层内第一个可聚焦元素；关闭后还给触发按钮。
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

  // Esc 关闭弹层；焦点回到触发按钮。
  document.addEventListener('keydown', function (e) {
    if (e.key === 'Escape' && activeModal) {
      e.preventDefault();
      closeModal();
    }
  });

  // ---------- 帮助气泡 ----------

  // 说明一律收敛到问号弹层：正文不铺长句。help.xxx 是标题；help.protected_text 这类后缀键作正文。
  function openHelp(btn) {
    var key = btn.getAttribute('data-help');
    var title = t(key);
    var bodyKey = key + '_text';
    var dict = window.__i18n || {};
    var body = dict[bodyKey] || title;
    openModal({ title: title, body: body });
  }

  document.addEventListener('click', function (e) {
    var btn = e.target.closest ? e.target.closest('[data-help]') : null;
    if (btn) openHelp(btn);
  });

  // ---------- 状态轮询（全站唯一入口） ----------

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
      renderWarning(data && data.warning);
      // 各页面通过 status 事件刷新自己那块，不在这里直接操作页面 DOM。
      window.dispatchEvent(new CustomEvent('status', { detail: data }));
    } catch (_) {
      // 轮询失败不打断页面渲染；下一轮继续，告警条保留上一次状态。
    }
  }

  setInterval(pollStatus, 2000);
  pollStatus();

  // ---------- 通用小工具 ----------

  function setText(id, value) {
    var el = document.getElementById(id);
    if (el) el.textContent = value == null ? '-' : String(value);
  }

  // 表单控件要写 value，写 textContent 不会显示。
  function setValue(id, value) {
    var el = document.getElementById(id);
    if (el) el.value = value == null ? '' : String(value);
  }

  function setChecked(id, checked) {
    var el = document.getElementById(id);
    if (el) el.checked = !!checked;
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text != null) node.textContent = text;
    return node;
  }

  // 运行时长：秒 -> "Xd Xh Xm Xs"，不足一天不显示天。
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

  // 空列表只给一行“暂无”，不写欢迎语或引导话术。
  function renderEmpty(tbody, emptyId) {
    var empty = document.getElementById(emptyId);
    var rows = tbody.querySelectorAll('tr');
    var has = rows.length > 0;
    if (empty) empty.hidden = has;
    return !has;
  }

  // 片段可能在 DOM 就绪后才插入；bootPage 统一判断就绪状态。
  function bootPage(fn) {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', fn);
    } else {
      fn();
    }
  }

  // ================= 概览页 =================

  function initOverview() {
    function render(st) {
      setText('ov-version', st.version);
      setText('ov-commit', st.commit);
      setText('ov-built', st.built);
      setText('ov-uptime', formatUptime(st.uptime_sec));

      var p = st.plugins || {};
      setText('ov-plug-total', p.total);
      setText('ov-plug-enabled', p.enabled);
      setText('ov-plug-protected', p.protected);
      setText('ov-plug-failed', p.failed);

      var d = st.downloads || {};
      setText('ov-dl-active', (d.total || 0) - (d.done || 0) - (d.failed || 0));
      setText('ov-dl-done', d.done);
      setText('ov-dl-failed', d.failed);

      setChecked('ov-service-on', !!st.service_on);
      setText('ov-service-addr', st.service_listen);
      setText('ov-console-addr', st.admin_listen);
      setText('ov-config-path', st.config_path);
      setText('ov-protected-count', st.protected && st.protected.count);
    }

    async function refreshNotices() {
      var ul = document.getElementById('ov-notices');
      if (!ul) return;
      ul.innerHTML = '';
      var data;
      try {
        data = await api('/api/plugins');
      } catch (e) {
        var liErr = el('li', 'notice-text', e.message);
        ul.appendChild(liErr);
        return;
      }
      var items = (data && data.items) || [];
      var notices = [];
      items.forEach(function (p) {
        (p.notices || []).forEach(function (n) {
          notices.push({ name: p.name, level: n.level, text: n.text, at: n.at });
        });
      });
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

    // 对外服务开关：POST /api/listen，on 为布尔值。
    var sw = document.getElementById('ov-service-on');
    if (sw) {
      sw.addEventListener('change', async function () {
        try {
          await api('/api/listen', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ on: sw.checked })
          });
        } catch (e) {
          // 失败回退开关状态，并把后端原文留在旁边可见。
          sw.checked = !sw.checked;
          var banner = document.getElementById('warning-banner');
          if (banner) {
            banner.textContent = e.message;
            banner.hidden = false;
          }
        }
      });
    }

    window.addEventListener('status', function (e) {
      render(e.detail);
      refreshNotices();
    });
    pollStatus();
  }

  // ================= 插件页 =================

  function initPlugins() {
    var tbody = document.getElementById('pl-tbody');
    var errorBox = document.getElementById('pl-error');

    function showError(msg) {
      errorBox.textContent = msg;
      errorBox.hidden = false;
    }

    function hideError() {
      errorBox.hidden = true;
      errorBox.textContent = '';
    }

    // 状态判定顺序：加载错误 > 未加载 > 离线 > 停用 > 已加载。
    // error / offline_msg 原文直接铺在状态副行，不塞进 title。
    function statusOf(p) {
      if (p.error) {
        return { cls: 'err', main: t('plugins.st.unloaded'), sub: p.error };
      }
      if (!p.loaded) {
        return { cls: '', main: t('plugins.st.unloaded'), sub: p.offline_msg || '' };
      }
      if (p.offline) {
        return { cls: '', main: t('plugins.st.offline'), sub: p.offline_msg || '' };
      }
      if (!p.enabled) {
        return { cls: '', main: t('plugins.st.disabled'), sub: '' };
      }
      return { cls: '', main: t('plugins.st.loaded'), sub: '' };
    }

    // 形态标签：oneshot 一次性，service 常驻。
    function kindLabel(kind) {
      return kind === 'service' ? t('plugins.kind_service') : t('plugins.kind_oneshot');
    }

    // 常驻服务状态：healthy===false 直接标「未响应」；其余按 state 映射。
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

    function renderRows(items) {
      tbody.innerHTML = '';
      items.forEach(function (p) {
        var tr = document.createElement('tr');

        var tdId = el('td', 'mono', p.id);
        var tdName = el('td');

        // 名称行：名称 + 形态标签（一次性 / 常驻）。
        var nameLine = el('div', '');
        nameLine.appendChild(el('span', 'plug-name', p.name || ''));
        nameLine.appendChild(el('span', 'chip-tag', kindLabel(p.kind)));
        tdName.appendChild(nameLine);

        // 协议行：mode 与协议版本合并成一条「协议 v{ver} · {形态}」。
        var protoLine = el('div', 'st-sub');
        protoLine.textContent = t('plugins.protocol', { ver: p.protocol_version || 1, kind: kindLabel(p.kind) });
        tdName.appendChild(protoLine);

        // 反代入口：mounts 每条一个可点链接，并标注对外可达 / 仅控制台。
        var mountList = el('div', 'mount-list');
        (p.mounts || []).forEach(function (m) {
          var wrap = el('div', 'mount-item');
          var link = el('a', 'mount-link', m.path);
          link.href = m.path;
          link.title = m.public ? t('plugins.mount_public') : t('plugins.mount_admin');
          var note = el('span', 'st-sub', '（' + (m.public ? t('plugins.mount_public') : t('plugins.mount_admin')) + '）');
          wrap.appendChild(link);
          wrap.appendChild(note);
          mountList.appendChild(wrap);
        });
        // 运行中再补一条根入口 /plugin/<id>/。
        if (p.service && p.service.state === 'running') {
          var rootWrap = el('div', 'mount-item');
          var rootLink = el('a', 'mount-link', '/plugin/' + p.id + '/');
          rootLink.href = '/plugin/' + p.id + '/';
          rootWrap.appendChild(rootLink);
          mountList.appendChild(rootWrap);
        }
        tdName.appendChild(mountList);

        // 常驻运行态：状态、PID、运行时长、重启次数、连接数；last_error 原文直铺，不折叠。
        if (p.service) {
          var svc = p.service;
          var svcLine = el('div', 'svc-meta');
          svcLine.appendChild(el('span', 'svc-state', serviceStateLabel(svc)));
          var meta = [];
          if (svc.pid != null) meta.push(t('plugins.svc_pid') + ' ' + svc.pid);
          meta.push(t('plugins.svc_uptime', { v: formatUptime(svc.uptime_sec) }));
          meta.push(t('plugins.svc_restarts', { v: svc.restarts }));
          meta.push(t('plugins.svc_conns', { v: svc.connections }));
          svcLine.appendChild(el('span', 'st-sub', meta.join(' · ')));
          tdName.appendChild(svcLine);
          if (svc.last_error) {
            tdName.appendChild(el('div', 'svc-error st-sub', svc.last_error));
          }
        }

        // 状态列：常驻显示服务状态；oneshot 回退到加载/停用等旧状态。
        var tdStatus = el('td');
        if (p.service) {
          tdStatus.appendChild(el('div', 'status', serviceStateLabel(p.service)));
        } else {
          var st = statusOf(p);
          var statusBox = el('div', 'status ' + st.cls);
          statusBox.appendChild(el('div', 'st-main', st.main));
          if (st.sub) statusBox.appendChild(el('div', 'st-sub', st.sub));
          tdStatus.appendChild(statusBox);
        }

        var tdCap = el('td');
        var capList = el('div', 'capable-list');
        (p.capable || []).forEach(function (c) {
          capList.appendChild(el('span', 'chip-tag', c));
        });
        tdCap.appendChild(capList);

        var tdAct = el('td');
        var actRow = el('div', 'row-actions');
        var locked = !!p.protected;
        var lockTitle = t('plugins.locked_title');

        // 参数按钮始终可用。
        var btnCfg = document.createElement('button');
        btnCfg.type = 'button';
        btnCfg.setAttribute('aria-label', t('plugins.act.config') + ' ' + p.id);
        btnCfg.textContent = t('plugins.act.config');
        btnCfg.addEventListener('click', function () { openConfig(p); });
        actRow.appendChild(btnCfg);

        // 纯页面插件：oneshot 且没有 entry，不显示试跑与启停/移除，只留参数。
        var isPageOnly = p.kind !== 'service' && !p.entry;

        if (!isPageOnly) {
          // 试跑：未加载不可试跑。
          var btnRun = document.createElement('button');
          btnRun.type = 'button';
          btnRun.setAttribute('aria-label', t('plugins.act.run') + ' ' + p.id);
          btnRun.textContent = t('plugins.act.run');
          btnRun.disabled = !p.loaded;
          btnRun.addEventListener('click', function () { openRun(p); });
          actRow.appendChild(btnRun);

          // 常驻启停 / 重启：受保护只锁停用与移除，不锁启停重启。
          if (p.kind === 'service') {
            var state = p.service ? p.service.state : '';
            var btnStart = document.createElement('button');
            btnStart.type = 'button';
            btnStart.setAttribute('aria-label', t('plugins.svc_start') + ' ' + p.id);
            btnStart.textContent = t('plugins.svc_start');
            btnStart.disabled = state === 'running';
            btnStart.addEventListener('click', function () { svcAction(p, 'start'); });
            actRow.appendChild(btnStart);

            var btnStop = document.createElement('button');
            btnStop.type = 'button';
            btnStop.setAttribute('aria-label', t('plugins.svc_stop') + ' ' + p.id);
            btnStop.textContent = t('plugins.svc_stop');
            btnStop.disabled = state === 'stopped';
            btnStop.addEventListener('click', function () { svcAction(p, 'stop'); });
            actRow.appendChild(btnStop);

            var btnRestart = document.createElement('button');
            btnRestart.type = 'button';
            btnRestart.setAttribute('aria-label', t('plugins.svc_restart') + ' ' + p.id);
            btnRestart.textContent = t('plugins.svc_restart');
            btnRestart.addEventListener('click', function () { svcAction(p, 'restart'); });
            actRow.appendChild(btnRestart);
          }

          // 停用 / 启用：受保护项禁用，title 给出原因。
          var btnToggle = document.createElement('button');
          btnToggle.type = 'button';
          btnToggle.setAttribute('aria-label', (p.enabled ? t('plugins.act.disable') : t('plugins.act.enable')) + ' ' + p.id);
          btnToggle.textContent = p.enabled ? t('plugins.act.disable') : t('plugins.act.enable');
          btnToggle.disabled = locked;
          if (locked) btnToggle.title = lockTitle;
          btnToggle.addEventListener('click', async function () {
            try {
              await api('/api/plugins/' + encodeURIComponent(p.id) + '/toggle', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ enabled: !p.enabled })
              });
              hideError();
              refresh();
            } catch (e) { showError(e.message); }
          });
          actRow.appendChild(btnToggle);

          // 移除：受保护项禁用。
          var btnRemove = document.createElement('button');
          btnRemove.type = 'button';
          btnRemove.className = 'danger';
          btnRemove.setAttribute('aria-label', t('plugins.act.remove') + ' ' + p.id);
          btnRemove.textContent = t('plugins.act.remove');
          btnRemove.disabled = locked;
          if (locked) btnRemove.title = lockTitle;
          btnRemove.addEventListener('click', async function () {
            try {
              await api('/api/plugins/' + encodeURIComponent(p.id), { method: 'DELETE' });
              hideError();
              refresh();
            } catch (e) { showError(e.message); }
          });
          actRow.appendChild(btnRemove);
        }

        tdAct.appendChild(actRow);

        // 受保护行：锁标记 + protected_note 直接可见。
        if (locked) {
          var lockLine = el('div', 'badge-lock');
          lockLine.appendChild(el('span', '', '🔒'));
          lockLine.appendChild(el('span', '', t('plugins.protected_badge')));
          if (p.protected_note) lockLine.appendChild(el('span', 'st-sub', p.protected_note));
          tdName.appendChild(lockLine);
        }

        tr.appendChild(tdId);
        tr.appendChild(tdName);
        tr.appendChild(tdStatus);
        tr.appendChild(tdCap);
        tr.appendChild(tdAct);
        tbody.appendChild(tr);
      });
      renderEmpty(tbody, 'pl-empty');
    }

    // 常驻服务动作：start / stop / restart，失败把后端 message 原文留在工具栏错误条。
    async function svcAction(plugin, action) {
      try {
        await api('/api/plugins/' + encodeURIComponent(plugin.id) + '/service', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ action: action })
        });
        hideError();
        refresh();
      } catch (e) { showError(e.message); }
    }

    async function refresh() {
      try {
        var data = await api('/api/plugins');
        renderRows((data && data.items) || []);
      } catch (e) {
        showError(e.message);
      }
    }

    // ---------- 参数面板 ----------

    // 渲染单个参数；返回节点与输入框下方的错误槽位，端口占用等后端原文写进槽位。
    function renderField(plugin, f) {
      var field = el('div', 'field');
      var label = el('div', 'field-label');
      label.appendChild(el('span', '', f.label || f.key));
      if (f.required) label.appendChild(el('span', 'field-required', t('common.required_mark')));

      // hint 收敛成问号：title 承载原文，需要时点问号可再次查看。
      if (f.hint) {
        var hintBtn = document.createElement('button');
        hintBtn.type = 'button';
        hintBtn.className = 'field-help';
        hintBtn.title = f.hint;
        hintBtn.setAttribute('aria-label', f.label || f.key);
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

      // 端口类字段（scope=instance, type=number, key=port_*）归「本实例」组，其余归「共享」。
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
        // 清掉上一轮的字段错误。
        fieldErrors.forEach(function (elx) { elx.hidden = true; elx.textContent = ''; });

        var values = {};
        var inputs = body.querySelectorAll('input, select');
        for (var i = 0; i < inputs.length; i++) {
          var inp = inputs[i];
          var key = inp.dataset.key;
          var type = inp.dataset.type;
          if (type === 'bool') {
            values[key] = inp.checked ? 'true' : 'false';
          } else {
            var v = inp.value.trim();
            // 空值=沿用原值，不上送空串覆盖凭据回显。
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
          // 后端 message 原文不改写，写在参数输入框下方。
          if (fieldErrors.length) {
            fieldErrors[0].hidden = false;
            fieldErrors[0].textContent = e.message;
          }
        }
      });

      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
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
      opInput.placeholder = '';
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
          if (params == null || typeof params !== 'object' || Array.isArray(params)) {
            throw new Error('object');
          }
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
          // 失败也要把插件返回的 error 原文显示出来。
          result.hidden = false;
          result.textContent = e.message;
        }
      });

      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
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
        } catch (e) {
          showError(e.message);
        }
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

  // ================= 下载页 =================

  function initDownloads() {
    var tbody = document.getElementById('dl-tbody');
    var form = document.getElementById('dl-form');
    var errorBox = document.getElementById('dl-error');

    function showError(msg) {
      errorBox.textContent = msg;
      errorBox.hidden = false;
    }
    function hideError() {
      errorBox.hidden = true;
      errorBox.textContent = '';
    }

    function stateLabel(state) {
      return t('downloads.st.' + (state || 'queued'));
    }

    function progressText(j) {
      if (j.total && j.total > 0) return j.done + ' / ' + j.total;
      return t('downloads.bytes') + ' ' + j.done;
    }

    function renderRows(items) {
      tbody.innerHTML = '';
      items.forEach(function (j) {
        var tr = document.createElement('tr');

        tr.appendChild(el('td', 'mono', j.id));
        tr.appendChild(el('td', 'mono', j.dest || ''));

        var tdProg = el('td');
        tdProg.appendChild(el('div', '', progressText(j)));
        tdProg.appendChild(el('div', 'st-sub', j.url || ''));
        tr.appendChild(tdProg);

        tr.appendChild(el('td', '', stateLabel(j.state)));

        var tdErr = el('td');
        if (j.err) tdErr.appendChild(el('div', 'st-sub', j.err));
        tr.appendChild(tdErr);

        var tdAct = el('td');
        var actRow = el('div', 'row-actions');

        // 排队 / 进行中可取消；其余状态可删除记录。
        var cancellable = j.state === 'queued' || j.state === 'running';
        if (cancellable) {
          var btnCancel = document.createElement('button');
          btnCancel.type = 'button';
          btnCancel.setAttribute('aria-label', t('downloads.act.cancel') + ' ' + j.id);
          btnCancel.textContent = t('downloads.act.cancel');
          btnCancel.addEventListener('click', async function () {
            try {
              await api('/api/downloads/' + encodeURIComponent(j.id) + '/cancel', { method: 'POST' });
              hideError();
              refresh();
            } catch (e) { showError(e.message); }
          });
          actRow.appendChild(btnCancel);
        } else {
          var btnDel = document.createElement('button');
          btnDel.type = 'button';
          btnDel.className = 'danger';
          btnDel.setAttribute('aria-label', t('downloads.act.delete') + ' ' + j.id);
          btnDel.textContent = t('downloads.act.delete');
          btnDel.addEventListener('click', async function () {
            try {
              await api('/api/downloads/' + encodeURIComponent(j.id), { method: 'DELETE' });
              hideError();
              refresh();
            } catch (e) { showError(e.message); }
          });
          actRow.appendChild(btnDel);
        }
        tdAct.appendChild(actRow);
        tr.appendChild(tdAct);

        tbody.appendChild(tr);
      });
      renderEmpty(tbody, 'dl-empty');
    }

    async function refresh() {
      try {
        var data = await api('/api/downloads');
        renderRows((data && data.items) || []);
      } catch (e) {
        showError(e.message);
      }
    }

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
          hideError();
          form.reset();
          refresh();
        } catch (err) { showError(err.message); }
      });
    }

    // 进行中的行随全站 status 事件自动刷新，不另开定时器。
    window.addEventListener('status', refresh);
    refresh();
  }

  // ================= 设置页 =================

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
      setText('st-admin', cfg.admin_listen);
      setText('st-service', cfg.listen);
      setChecked('st-log-enabled', !!(cfg.log && cfg.log.enabled));
      setValue('st-log-dir', cfg.log && cfg.log.dir);
      setValue('st-log-size', cfg.log && cfg.log.max_size_mb);
      setValue('st-log-days', cfg.log && cfg.log.keep_days);
      setValue('st-dl-dir', cfg.download && cfg.download.dir);
      setValue('st-dl-parallel', cfg.download && cfg.download.parallel);
    }

    async function load() {
      try {
        var cfg = await api('/api/config');
        fillForm(cfg);
      } catch (e) { showError(e.message); }
    }

    // 把界面上的编辑项组装回完整配置；以加载到的配置为基线，只覆盖界面上真正可编辑的字段。
    // 共享根、更新源这些不在此页编辑的段落必须原样带回去，否则保存一次就把它们清空。
    function collectConfig() {
      var num = function (id, fallback) {
        var v = parseInt(document.getElementById(id).value, 10);
        return isNaN(v) ? fallback : v;
      };
      var next = JSON.parse(JSON.stringify(draft || {}));
      next.listen = draft.listen;
      next.admin_listen = draft.admin_listen;
      next.log = {
        enabled: document.getElementById('st-log-enabled').checked,
        dir: document.getElementById('st-log-dir').value.trim(),
        max_size_mb: num('st-log-size', 0),
        keep_days: num('st-log-days', 0)
      };
      next.download = {
        dir: document.getElementById('st-dl-dir').value.trim(),
        parallel: num('st-dl-parallel', 2)
      };
      next.plugins = draft.plugins || [];
      return next;
    }

    // 监听地址弹层：kind=admin 改 admin_listen，kind=service 改 listen。
    function openListenModal(kind) {
      var current = kind === 'admin' ? draft.admin_listen : draft.listen;
      var dlg = openModal({ title: t('settings.modal_listen') });
      var body = dlg.querySelector('.modal-body');
      var actions = dlg.querySelector('.modal-actions');

      var label = el('label');
      label.appendChild(el('span', '', kind === 'admin' ? t('settings.admin_listen') : t('settings.service_listen')));
      var input = document.createElement('input');
      input.type = 'text';
      input.value = current || '';
      label.appendChild(input);
      body.appendChild(label);

      var errBox = el('div', 'field-error');
      body.appendChild(errBox);

      var saveBtn = document.createElement('button');
      saveBtn.type = 'button';
      saveBtn.className = 'primary';
      saveBtn.textContent = t('common.save');
      saveBtn.addEventListener('click', function () {
        var v = input.value.trim();
        if (!v) { errBox.textContent = t('common.required'); return; }
        if (kind === 'admin') draft.admin_listen = v; else draft.listen = v;
        setText(kind === 'admin' ? 'st-admin' : 'st-service', v);
        closeModal();
      });
      var cancelBtn = document.createElement('button');
      cancelBtn.type = 'button';
      cancelBtn.textContent = t('common.cancel');
      cancelBtn.addEventListener('click', closeModal);
      actions.appendChild(cancelBtn);
      actions.appendChild(saveBtn);
    }

    document.querySelectorAll('[data-edit]').forEach(function (btn) {
      btn.addEventListener('click', function () { openListenModal(btn.getAttribute('data-edit')); });
    });

    var saveBtn = document.getElementById('st-save');
    if (saveBtn) {
      saveBtn.addEventListener('click', async function () {
        try {
          await api('/api/config', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(collectConfig())
          });
          hideError();
          load();
        } catch (e) { showError(e.message); }
      });
    }

    // 导出：后端以附件形式返回，浏览器直接跳转下载。
    var exportBtn = document.getElementById('st-export');
    if (exportBtn) {
      exportBtn.addEventListener('click', function () {
        window.location.href = '/api/config/export';
      });
    }

    // 导入：选文件后读全文，按 JSON 文本体上送。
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
          load();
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
        // 停止属不可逆操作，二次确认后再发请求。
        if (!window.confirm(t('settings.stop_confirm'))) return;
        api('/api/stop', { method: 'POST' }).catch(function (e) { showError(e.message); });
      });
    }

    // shared_dir 来自状态快照，随 status 事件刷新；只读展示，不进配置提交。
    window.addEventListener('status', function (e) {
      if (e.detail) setText('st-shared-dir', e.detail.shared_dir);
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

    // 只有存在下载任务时才 1 秒轮询；空闲不挂定时器。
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

      setText('about-current', (window.__product || '') + ' ' + (snap.current || ''));
      setText('about-channel', t('about.channel', { v: snap.channel || '' }));
      setText('about-checked', snap.checked_at
        ? t('about.checked_at', { v: snap.checked_at })
        : t('about.checked_never'));

      var dl = snap.download || {};
      var active = isDlActive(dl);

      if (snap.insecure) {
        aboutBody.appendChild(el('div', 'update-note', t('update.insecure')));
      }

      var resultRow = el('div', 'update-result');
      if (snap.available) {
        if (snap.downgrade) {
          resultRow.appendChild(el('div', '', t('update.downgrade_hint', { latest: snap.latest || '' })));
        } else {
          resultRow.appendChild(el('div', '', t('update.new_version', { v: snap.latest || '' })));
          if (snap.release && snap.release.date) {
            resultRow.appendChild(el('div', 'st-sub', t('update.date', { v: snap.release.date })));
          }
          if (snap.asset && snap.asset.size != null) {
            resultRow.appendChild(el('div', 'st-sub', t('update.size', { v: fmtSizeMB(snap.asset.size) })));
          }
          if (snap.release && snap.release.notes) {
            resultRow.appendChild(el('div', 'update-notes', snap.release.notes));
          }
        }
      } else if (snap.latest) {
        resultRow.appendChild(el('div', '', t('update.latest')));
      } else if (snap.last_error) {
        resultRow.appendChild(el('div', 'update-error', snap.last_error));
      }
      aboutBody.appendChild(resultRow);

      var actionRow = el('div', 'row-actions');

      if (active) {
        // 下载中：进度条 + done/total + 百分比。
        var pct = dl.total > 0 ? Math.round(dl.done / dl.total * 100) : 0;
        var bar = el('div', 'progress-bar');
        var fill = el('div', 'progress-fill');
        fill.style.width = pct + '%';
        bar.appendChild(fill);
        actionRow.appendChild(bar);
        actionRow.appendChild(el('span', 'st-sub', t('update.downloading') + ' ' + dl.done + '/' + dl.total + ' (' + pct + '%)'));

        var btnCancel = document.createElement('button');
        btnCancel.type = 'button';
        btnCancel.textContent = t('update.cancel');
        btnCancel.addEventListener('click', doCancel);
        actionRow.appendChild(btnCancel);
      } else if (dl.state === 'done') {
        var btnInstall = document.createElement('button');
        btnInstall.type = 'button';
        btnInstall.className = 'primary';
        btnInstall.textContent = t('update.install');
        btnInstall.addEventListener('click', doInstall);
        actionRow.appendChild(btnInstall);
      } else if (dl.state === 'failed') {
        aboutBody.appendChild(el('div', 'update-error', dl.err || ''));
        var btnRetry = document.createElement('button');
        btnRetry.type = 'button';
        btnRetry.textContent = t('update.retry');
        btnRetry.addEventListener('click', doCheck);
        actionRow.appendChild(btnRetry);
      } else if (snap.available) {
        // 下载前的主按钮；下载中由上方进度条取代。
        var btnDl = document.createElement('button');
        btnDl.type = 'button';
        btnDl.className = 'primary';
        btnDl.textContent = snap.downgrade ? t('update.downgrade') : t('update.download');
        btnDl.addEventListener('click', function () {
          // 降级安装二次确认；说明收进问号弹层。
          if (snap.downgrade && !window.confirm(t('update.downgrade_help'))) return;
          doDownload(snap.latest);
        });
        actionRow.appendChild(btnDl);

        var helpBtn = document.createElement('button');
        helpBtn.type = 'button';
        helpBtn.className = 'help';
        helpBtn.setAttribute('data-help', 'update.downgrade_help');
        helpBtn.setAttribute('aria-label', '?');
        helpBtn.textContent = '?';
        actionRow.appendChild(helpBtn);
      }

      aboutBody.appendChild(actionRow);
      scheduleUpdatePoll();
    }

    function renderUpdateError(err) {
      aboutBody.innerHTML = '';
      aboutBody.appendChild(el('div', 'update-error', err.message));
      var row = el('div', 'row-actions');
      var btnRetry = document.createElement('button');
      btnRetry.type = 'button';
      btnRetry.textContent = t('update.retry');
      btnRetry.addEventListener('click', doCheck);
      row.appendChild(btnRetry);
      aboutBody.appendChild(row);
    }

    async function loadUpdate() {
      try {
        var snap = await api('/api/update');
        renderUpdate(snap);
      } catch (e) {
        if (e.code === 'not_available') {
          // 能力未启用：整块只显示后端原文，不给按钮，也不轮询。
          updateSnapshot = null;
          aboutBody.innerHTML = '';
          aboutBody.appendChild(el('div', 'update-note', e.message));
          stopUpdatePoll();
        } else {
          renderUpdateError(e);
        }
      }
    }

    async function doCheck() {
      // 检查中禁用按钮并切换文案，避免重复点击。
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
      // 先提示页面会断开再发 apply；进程重启后请求可能不返回。
      aboutBody.appendChild(el('div', 'update-note', t('update.installing')));
      try {
        await api('/api/update/apply', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ version: version })
        });
      } catch (e) {
        // 断开导致的错误也保留在页面上。
        aboutBody.appendChild(el('div', 'update-error', e.message));
      }
    }

    if (aboutCheckBtn) {
      aboutCheckBtn.addEventListener('click', doCheck);
    }

    loadUpdate();
    // 表单回填要显式拉一次配置：只靠 status 事件拿不到 log/download 这些段落。
    load();
  }

  // ================= 固化保护页 =================

  function initProtected() {
    var compiled = document.getElementById('pr-compiled');
    var pinsBody = document.getElementById('pr-pins');
    var rejBody = document.getElementById('pr-rejected');

    function emptyList(ul) {
      ul.innerHTML = '';
      ul.appendChild(el('li', '', t('common.empty')));
    }

    // 空表也保留表头，表体给一行“暂无”，不留下空白块。
    function emptyRow(body, cols) {
      var tr = document.createElement('tr');
      var td = el('td', 'empty-line', t('common.empty'));
      td.setAttribute('colspan', String(cols));
      tr.appendChild(td);
      body.appendChild(tr);
    }

    function renderPins(items) {
      pinsBody.innerHTML = '';
      if (!items.length) { emptyRow(pinsBody, 5); return; }
      items.forEach(function (p) {
        var tr = document.createElement('tr');
        tr.appendChild(el('td', 'mono', p.id));
        tr.appendChild(el('td', '', p.kind || ''));
        tr.appendChild(el('td', '', p.name || ''));
        tr.appendChild(el('td', '', p.note || ''));
        // 摘要只展示前 12 位，完整值在后端清单里。
        var sha = p.sha256 || '';
        tr.appendChild(el('td', 'mono', sha.slice(0, 12)));
        pinsBody.appendChild(tr);
      });
    }

    function renderRejected(items) {
      rejBody.innerHTML = '';
      if (!items.length) { emptyRow(rejBody, 2); return; }
      items.forEach(function (r) {
        var tr = document.createElement('tr');
        tr.appendChild(el('td', 'mono', r.id));
        tr.appendChild(el('td', 'st-sub', r.reason || ''));
        rejBody.appendChild(tr);
      });
    }

    async function load() {
      try {
        var data = await api('/api/protected');
        var compiledIds = (data && data.compiled) || [];
        if (compiledIds.length) {
          compiled.innerHTML = '';
          compiledIds.forEach(function (id) { compiled.appendChild(el('li', '', id)); });
        } else {
          emptyList(compiled);
        }
        renderPins((data && data.pins) || []);
        renderRejected((data && data.rejected) || []);
      } catch (e) {
        compiled.innerHTML = '';
        compiled.appendChild(el('li', 'notice-text', e.message));
      }
    }

    window.addEventListener('status', load);
    load();
  }

  // ---------- 启动 ----------

  bootPage(function () {
    applyI18n(document);
    if (document.getElementById('page-overview')) initOverview();
    if (document.getElementById('page-plugins')) initPlugins();
    if (document.getElementById('page-downloads')) initDownloads();
    if (document.getElementById('page-settings')) initSettings();
    if (document.getElementById('page-protected')) initProtected();
  });

  // 暴露给页面片段使用。
  window.US = {
    t: t,
    api: api,
    openModal: openModal,
    closeModal: closeModal,
    applyI18n: applyI18n,
    bootPage: bootPage,
    formatUptime: formatUptime
  };
})();
