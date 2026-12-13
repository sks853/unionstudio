/* 路径选择器：平台的通用基础能力，插件与产品页面都调它，不各自造弹窗。
 *
 * 两种目标：
 *   local  —— 浏览"服务端这台机器"。目录由后端 /api/fs 列，前端只负责画。
 *   remote —— 浏览"访问者自己的这台机器"。浏览器的安全模型不允许读到绝对路径，
 *             所以只能用原生文件选择框；需要内容时上传回服务端拿绝对路径。
 *
 * 统一入口：
 *   USPicker.open({target:'local'|'remote', mode:'file'|'dir'|'any', multiple, filters,
 *                  start, upload, title}) -> Promise<result|null>
 *   USPicker.pickFile(opts) / USPicker.pickDir(opts) 是上面两个常用组合的简写。
 *
 * 返回：
 *   local  {target:'local', mode, paths:[绝对路径...], entries:[...]}
 *   remote {target:'remote', mode, files:[{name,size,rel,path?}], dir?}
 *   取消   null
 */
(function () {
  'use strict';

  var T = function (k, d) {
    try {
      var v = window.t ? window.t(k) : '';
      return v && v !== k ? v : d;
    } catch (_) { return d; }
  };

  function fmtSize(n) {
    if (!n && n !== 0) return '';
    if (n < 1024) return n + ' B';
    var u = ['KB', 'MB', 'GB', 'TB'], i = -1, v = n;
    do { v /= 1024; i++; } while (v >= 1024 && i < u.length - 1);
    return (v >= 100 ? v.toFixed(0) : v.toFixed(1)) + ' ' + u[i];
  }

  function api(url, opt) {
    opt = opt || {};
    opt.credentials = 'same-origin';
    return fetch(url, opt).then(function (r) {
      return r.text().then(function (txt) {
        var d = null;
        try { d = txt ? JSON.parse(txt) : null; } catch (_) { d = { raw: txt }; }
        if (!r.ok) {
          var msg = (d && (d.message || d.error || d.code)) || ('HTTP ' + r.status);
          throw new Error(msg);
        }
        return d;
      });
    });
  }

  function el(tag, cls, txt) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (txt != null) n.textContent = txt;
    return n;
  }

  // ---------- 本地选择器 ----------

  var box = null;   // 懒建的弹层
  var st = null;    // 当前会话状态
  var keyHandler = null;

  function build() {
    var root = el('div', 'us-pk');
    root.hidden = true;
    root.innerHTML =
      '<div class="us-pk-box" role="dialog" aria-modal="true">' +
      '  <div class="us-pk-head"><b id="us-pk-title"></b><span class="spacer"></span>' +
      '    <button type="button" class="mini ghost" data-act="close" aria-label="close">✕</button></div>' +
      '  <div class="us-pk-bar">' +
      '    <button type="button" class="mini ghost" data-act="up" title="↑">↑</button>' +
      '    <input class="us-pk-path mono" spellcheck="false" autocomplete="off">' +
      '    <button type="button" class="mini ghost" data-act="go"></button>' +
      '    <select class="us-pk-filter" hidden></select>' +
      '  </div>' +
      '  <div class="us-pk-list"></div>' +
      '  <div class="us-pk-foot"><span class="us-pk-sel"></span><span class="spacer"></span>' +
      '    <button type="button" class="mini ghost" data-act="cancel"></button>' +
      '    <button type="button" class="mini primary" data-act="ok"></button></div>' +
      '</div>';
    document.body.appendChild(root);

    root.addEventListener('click', function (ev) {
      var t = ev.target;
      var act = t.getAttribute && t.getAttribute('data-act');
      if (act) { onAct(act, ev); return; }
      if (t === root) close(null);
    });
    root.querySelector('.us-pk-path').addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter') { ev.preventDefault(); load(this.value.trim()); }
      if (ev.key === 'Escape') { ev.preventDefault(); close(null); }
    });
    root.querySelector('.us-pk-filter').addEventListener('change', function () { load(st.path); });
    return root;
  }

  function ui() {
    if (!box) box = build();
    return {
      root: box,
      title: box.querySelector('#us-pk-title'),
      path: box.querySelector('.us-pk-path'),
      filter: box.querySelector('.us-pk-filter'),
      list: box.querySelector('.us-pk-list'),
      sel: box.querySelector('.us-pk-sel'),
      up: box.querySelector('[data-act="up"]'),
      go: box.querySelector('[data-act="go"]'),
      ok: box.querySelector('[data-act="ok"]'),
      cancel: box.querySelector('[data-act="cancel"]')
    };
  }

  function onAct(act, ev) {
    if (!st) return;
    if (act === 'close' || act === 'cancel') return close(null);
    if (act === 'ok') return commit();
    if (act === 'up') return st.parent ? load(st.parent) : load('');
    if (act === 'go') return load(ui().path.value.trim());
    if (act === 'enter') {
      var row = ev.target.closest ? ev.target.closest('.us-pk-row') : null;
      if (row && row.dataset.dir === '1') load(row.dataset.path);
      return;
    }
  }

  function load(path) {
    if (!st) return Promise.resolve();
    var u = ui();
    var q = ['path=' + encodeURIComponent(path || '')];
    // 只选目录时让后端直接过滤掉文件，前端不必再筛一遍。
    q.push('mode=' + (st.opts.mode === 'dir' ? 'dir' : 'both'));
    if (st.ext) q.push('ext=' + encodeURIComponent(st.ext));
    q.push('limit=2000');

    u.list.textContent = '';
    u.list.appendChild(el('div', 'us-pk-empty', T('picker.loading', '正在读取…')));

    return api('/api/fs?' + q.join('&')).then(function (d) {
      if (!st) return;
      st.path = d.path || '';
      st.parent = d.parent || '';
      st.roots = d.roots || [];
      st.entries = d.entries || [];
      u.path.value = st.path;
      render(d);
    }).catch(function (e) {
      u.list.textContent = '';
      u.list.appendChild(el('div', 'us-pk-warn', String(e.message || e)));
    });
  }

  function render(d) {
    var u = ui();
    var list = u.list;
    list.textContent = '';

    if (st.roots.length) {
      var rw = el('div', 'us-pk-roots');
      st.roots.forEach(function (r) {
        var b = el('button', 'us-pk-root', r.name || r.path);
        b.type = 'button';
        b.addEventListener('click', function () { load(r.path); });
        rw.appendChild(b);
      });
      list.appendChild(rw);
    }

    if (!st.entries.length && !st.roots.length) {
      list.appendChild(el('div', 'us-pk-empty', T('picker.empty', '此目录没有可选项')));
    }

    st.entries.forEach(function (e) {
      var row = el('div', 'us-pk-row');
      row.dataset.path = e.path;
      row.dataset.dir = e.dir ? '1' : '0';
      if (st.sel.has(e.path)) row.classList.add('on');

      var ico = el('span', 'ico', e.dir ? '▸' : '·');
      var nm = el('span', 'nm', e.name);
      var sz = el('span', 'sz', e.dir ? '' : fmtSize(e.size));
      row.appendChild(ico);
      row.appendChild(nm);
      row.appendChild(sz);
      if (e.dir) {
        var go = el('span', 'go', '›');
        go.setAttribute('data-act', 'enter');
        row.appendChild(go);
      }

      row.addEventListener('click', function (ev) {
        if (ev.target.getAttribute && ev.target.getAttribute('data-act') === 'enter') return;
        toggle(e);
      });
      if (e.dir) {
        row.addEventListener('dblclick', function () { load(e.path); });
      } else {
        row.addEventListener('dblclick', function () { toggle(e); commit(); });
      }
      list.appendChild(row);
    });

    if (d.truncated) {
      list.appendChild(el('div', 'us-pk-warn', T('picker.truncated', '条目过多，只显示前 2000 项')));
    }
    paintSel();
  }

  function toggle(e) {
    if (!st.multiple) st.sel.clear();
    if (st.sel.has(e.path)) st.sel.delete(e.path);
    else st.sel.set(e.path, e);
    // 单选时用点选直接替换，视觉上不需要再逐个取消。
    Array.prototype.forEach.call(ui().list.querySelectorAll('.us-pk-row'), function (r) {
      r.classList.toggle('on', st.sel.has(r.dataset.path));
    });
    paintSel();
  }

  function paintSel() {
    var u = ui();
    var n = st.sel.size;
    u.sel.innerHTML = '';
    if (!n) {
      u.sel.textContent = st.opts.mode === 'dir'
        ? T('picker.hint.current', '未选择时取当前目录')
        : T('picker.hint.none', '未选择');
      return;
    }
    var one = n === 1 ? Array.from(st.sel.values())[0] : null;
    u.sel.innerHTML = '<span>' + T('picker.selected', '已选') + ' <b>' + n + '</b>' +
      (one ? ' · ' + escapeHtml(one.name) : '') + '</span>';
  }

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }

  function commit() {
    if (!st) return;
    var paths = Array.from(st.sel.keys());
    if (!paths.length) {
      // 选目录：没点具体目录就取当前目录，符合"进到哪儿就是哪儿"的直觉。
      if (st.opts.mode === 'dir' && st.path) paths = [st.path];
      else return;
    }
    var entries = paths.map(function (p) { return st.sel.get(p) || { path: p, name: p, dir: true }; });
    close({ target: 'local', mode: st.opts.mode, paths: paths, entries: entries });
  }

  function close(result) {
    if (!st) return;
    var done = st.resolve;
    st = null;
    if (box) box.hidden = true;
    if (keyHandler) { document.removeEventListener('keydown', keyHandler, true); keyHandler = null; }
    if (done) done(result);
  }

  function openLocal(opts) {
    var u = ui();
    st = {
      opts: opts,
      multiple: !!opts.multiple,
      ext: '',
      path: '',
      parent: '',
      roots: [],
      entries: [],
      sel: new Map(),
      resolve: null
    };
    u.title.textContent = opts.title || (opts.mode === 'dir'
      ? T('picker.title.dir', '选择文件夹')
      : T('picker.title.file', '选择文件'));
    u.go.textContent = T('picker.go', '转到');
    u.cancel.textContent = T('picker.cancel', '取消');
    u.ok.textContent = T('picker.ok', '确定');
    u.up.disabled = false;

    // 扩展名过滤：filters 里每项 {name, ext:[...]}，合成一个下拉，改变时重查。
    if (opts.filters && opts.filters.length) {
      u.filter.hidden = false;
      u.filter.textContent = '';
      var all = el('option', null, T('picker.all', '全部'));
      all.value = '';
      u.filter.appendChild(all);
      opts.filters.forEach(function (f, i) {
        var o = el('option', null, f.name || (f.ext || []).join(','));
        o.value = String(i);
        u.filter.appendChild(o);
      });
      u.filter.value = '';
      u.filter.onchange = function () {
        var i = u.filter.value;
        st.ext = i === '' ? '' : ((opts.filters[+i].ext || []).join(','));
        load(st.path);
      };
    } else {
      u.filter.hidden = true;
    }

    box.hidden = false;
    keyHandler = function (ev) {
      if (!st) return;
      if (ev.key === 'Escape') { ev.preventDefault(); close(null); }
      else if (ev.key === 'Enter' && document.activeElement !== u.path) { ev.preventDefault(); commit(); }
    };
    document.addEventListener('keydown', keyHandler, true);

    return new Promise(function (res) {
      st.resolve = res;
      load(opts.start || '');
    });
  }

  // ---------- 远端选择器 ----------

  function inputFor(opts) {
    var inp = document.createElement('input');
    inp.type = 'file';
    if (opts.multiple) inp.multiple = true;
    else inp.multiple = false;
    if (opts.mode === 'dir') {
      inp.webkitdirectory = true;
      inp.directory = true;
    } else if (opts.accept) {
      inp.accept = opts.accept;
    }
    inp.style.display = 'none';
    document.body.appendChild(inp);
    return inp;
  }

  function openRemote(opts) {
    return new Promise(function (res) {
      var inp = inputFor(opts);
      var done = false;
      function finish(v) {
        if (done) return;
        done = true;
        try { inp.remove(); } catch (_) { /* 忽略 */ }
        res(v);
      }
      inp.addEventListener('change', function () {
        var files = Array.prototype.slice.call(inp.files || []);
        if (!files.length) return finish(null);
        var meta = files.map(function (f) {
          return {
            name: f.name,
            size: f.size,
            rel: f.webkitRelativePath || f.name,
            dir: opts.mode === 'dir'
          };
        });
        if (!opts.upload) return finish({ target: 'remote', mode: opts.mode, files: meta });
        uploadAll(files, meta, opts).then(function (out) {
          finish({ target: 'remote', mode: opts.mode, files: out, dir: out[0] && out[0].dirpath });
        }, function (e) {
          finish({ target: 'remote', mode: opts.mode, files: meta, error: String(e.message || e) });
        });
      });
      inp.addEventListener('cancel', function () { finish(null); });
      inp.click();
    });
  }

  // 上传：给插件一份服务端可用的绝对路径。进度用同一套弹层显示。
  function uploadAll(files, meta, opts) {
    var fd = new FormData();
    files.forEach(function (f) { fd.append('files', f, f.name); });

    var u = ui();
    var keep = box.hidden;
    box.hidden = false;
    box.querySelector('.us-pk-list').textContent = '';
    box.querySelector('.us-pk-list').innerHTML =
      '<div class="us-pk-prog"><span class="us-pk-sel" style="min-width:64px">' +
      escapeHtml(T('picker.uploading', '上传中')) + '</span>' +
      '<div class="bar"><i></i></div><span class="pct">0%</span></div>';
    u.title.textContent = opts.title || T('picker.uploading', '上传中');
    u.path.value = '';
    u.filter.hidden = true;
    u.ok.disabled = true;
    u.cancel.textContent = T('picker.cancel', '取消');

    var bar = box.querySelector('.us-pk-prog .bar i');
    var pct = box.querySelector('.us-pk-prog .pct');

    return new Promise(function (res, rej) {
      var xhr = new XMLHttpRequest();
      xhr.open('POST', opts.uploadUrl || '/api/fs/upload');
      xhr.withCredentials = true;
      xhr.upload.onprogress = function (ev) {
        if (!ev.lengthComputable) return;
        var p = Math.round(ev.loaded / ev.total * 100);
        bar.style.width = p + '%';
        pct.textContent = p + '%';
      };
      xhr.onload = function () {
        box.hidden = keep;
        u.ok.disabled = false;
        var d = null;
        try { d = JSON.parse(xhr.responseText || '{}'); } catch (_) { /* 忽略 */ }
        if (xhr.status < 200 || xhr.status >= 300) {
          return rej(new Error((d && (d.message || d.error)) || ('HTTP ' + xhr.status)));
        }
        var out = (d && d.files) || [];
        out.forEach(function (f) { f.dir = opts.mode === 'dir'; f.dirpath = d && d.dir; });
        res(out);
      };
      xhr.onerror = function () {
        box.hidden = keep;
        u.ok.disabled = false;
        rej(new Error('network'));
      };
      xhr.send(fd);
    });
  }

  // ---------- 统一入口 ----------

  window.USPicker = {
    open: function (opts) {
      opts = opts || {};
      var target = opts.target || 'local';
      if (target === 'remote') return openRemote(opts);
      return openLocal(opts);
    },
    local: function (opts) { return openLocal(Object.assign({ target: 'local' }, opts || {})); },
    remote: function (opts) { return openRemote(Object.assign({ target: 'remote' }, opts || {})); },
    pickFile: function (opts) {
      opts = Object.assign({ mode: 'file', multiple: false }, opts || {});
      return window.USPicker.open(opts);
    },
    pickDir: function (opts) {
      opts = Object.assign({ mode: 'dir', multiple: false }, opts || {});
      return window.USPicker.open(opts);
    }
  };
})();