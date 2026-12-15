/* 路径选择器：平台的通用基础能力，插件与产品页面都调它，不各自造弹窗。
 *
 * 两种目标：
 *   local  —— 浏览"服务端这台机器"。树本体是 USExplorer（资源管理器面板），
 *             选择器只负责把它放进弹层、加取消/确定与扩展名过滤。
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
          // 服务端错误体是 {error:{code,message}}，直接当字符串用只会得到
          // "[object Object]"，这里拆成人话。
          var e = d && (d.error || d.message || d.code);
          var msg = typeof e === 'string' ? e : (e && (e.message || e.code)) || '';
          if (!msg && d && typeof d.raw === 'string') msg = d.raw;
          throw new Error(msg || ('HTTP ' + r.status));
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

  var box = null;       // 懒建的弹层
  var st = null;        // 当前会话状态
  var keyHandler = null;
  var ex = null;        // 当前的资源管理器实例

  // 记住上次停在哪：下次打开直接从那里继续，不用每次从盘符重新点。
  var LAST_KEY = 'us.pick.dir';
  function lastDir() {
    try { return window.localStorage.getItem(LAST_KEY) || ''; } catch (_) { return ''; }
  }
  function saveDir(p) {
    if (!p) return;
    var i = Math.max(p.lastIndexOf('\\'), p.lastIndexOf('/'));
    if (i <= 0) return;
    try { window.localStorage.setItem(LAST_KEY, p.slice(0, i)); } catch (_) { /* 记不住就算了 */ }
  }

  function build() {
    var root = el('div', 'us-pk');
    root.hidden = true;
    root.innerHTML =
      '<div class="us-pk-box" role="dialog" aria-modal="true">' +
      '  <div class="us-pk-head"><b id="us-pk-title"></b><span class="spacer"></span>' +
      '    <select class="us-pk-filter" hidden></select>' +
      '    <button type="button" class="us-pk-x" data-act="close" title="关闭" aria-label="关闭">✕</button></div>' +
      '  <div class="us-pk-body"></div>' +
      '</div>';
    document.body.appendChild(root);

    root.addEventListener('click', function (ev) {
      var t = ev.target;
      var act = t.getAttribute && t.getAttribute('data-act');
      if (act) { onAct(act, ev); return; }
      if (t === root) close(null);
    });
    return root;
  }

  function ui() {
    if (!box) box = build();
    return {
      root: box,
      title: box.querySelector('#us-pk-title'),
      filter: box.querySelector('.us-pk-filter'),
      body: box.querySelector('.us-pk-body')
    };
  }

  function onAct(act) {
    if (!st) return;
    if (act === 'close' || act === 'cancel') return close(null);
  }

  // 选择器的数据源：平台资源管理器 + 选择器自己的扩展名/目录过滤。
  function pickAdapter(o) {
    return {
      list: function (path) {
        var q = ['path=' + encodeURIComponent(path || '')];
        q.push('mode=' + (o.mode === 'dir' ? 'dir' : 'both'));
        if (o.ext) q.push('ext=' + encodeURIComponent(o.ext));
        q.push('limit=2000');
        return api((o.fsUrl || '/api/fs') + '?' + q.join('&'));
      },
      op: function () { return Promise.reject(new Error(T('picker.readonly', '这里只读'))); }
    };
  }

  function openLocal(opts) {
    var u = ui();
    st = { opts: opts, ext: '', resolve: null };

    u.title.textContent = opts.title || (opts.mode === 'dir'
      ? T('picker.title.dir', '选择文件夹')
      : T('picker.title.file', '选择文件'));
    // 提示与「确定」都在树底部那一行（资源管理器自己的底栏），这里不再画第二套。

    // 扩展名过滤：filters 里每项 {name, ext:[...]}，合成一个下拉，改变时重挂树。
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
      // 只有一个过滤项时直接选中它：调用方既然指明了要什么，就别让用户再挑一次。
      if (opts.filters.length === 1) {
        u.filter.value = '0';
        st.ext = (opts.filters[0].ext || []).join(',');
      } else {
        u.filter.value = '';
      }
      u.filter.onchange = function () {
        var i = u.filter.value;
        st.ext = i === '' ? '' : ((opts.filters[+i].ext || []).join(','));
        // 只换过滤条件：人还站在刚才那个目录里，选中项和滚动位置也一并留着。
        var here = (ex && ex.path && ex.path()) || st.opts.start || '';
        var top = (ex && ex.view) ? ex.view() : 0;
        var keep = (ex && ex.selection) ? ex.selection().map(function (e) { return e.path; }) : [];
        mountExplorer(here, keep, top);
      };
    } else {
      u.filter.hidden = true;
    }

    box.hidden = false;
    keyHandler = function (ev) {
      if (!st) return;
      if (ev.key === 'Escape') {
        // 焦点在地址栏里时，Esc 交给地址栏自己撤回手打的那串路径，弹层不动。
        if (ev.target && ev.target.classList && ev.target.classList.contains('us-ex-path')) return;
        ev.preventDefault();
        close(null);
      }
    };
    document.addEventListener('keydown', keyHandler, true);

    var p = new Promise(function (res) { st.resolve = res; });
    mountExplorer(opts.start || lastDir());
    return p;
  }

  function mountExplorer(start, keepSel, scrollTop) {
    var u = ui();
    if (ex) { ex.destroy(); ex = null; }
    u.body.textContent = '';
    ex = window.USExplorer.mount(u.body, {
      adapter: pickAdapter({ mode: st.opts.mode, ext: st.ext, fsUrl: st.opts.fsUrl }),
      mode: 'pick',
      // 选择器不锁范围：它本来就要能挑到别的磁盘。
      select: st.opts.mode === 'dir' ? 'dir' : 'any',
      // 选文件模式下树里也能点目录看内容，但目录本身不能当结果，底栏要说明白。
      needFile: st.opts.mode === 'file',
      multiple: !!st.opts.multiple,
      writable: false,
      addressBar: true,
      // 标题与关闭在弹层头上，树不要再画一条同名标题。
      head: false,
      start: start || '',
      scrollTop: scrollTop || 0,
      // 「主目录」按钮的去处：调用方指定了（已打开的工程、产品根）就按它的，
      // 没指定就留给树自己回落到服务端给的 home。
      home: st.opts.home || '',
      title: T('picker.title.browse', '浏览'),
      // 选文件时不许把文件夹当结果交出去：单击只算"选中"，双击才是走进去。
      // 「文件或目录」模式（打开工程）要允许目录，所以按 mode 分别判定。
      accept: function (e) {
        if (st.opts.mode === 'file' && e.dir) {
          return { ok: false, msg: T('picker.need_file', '这是文件夹，双击进去再选文件') };
        }
        return { ok: true };
      },
      // 取消与确定都放在树底栏那一行，弹层不再画第二套页脚。
      onCancel: function () { close(null); },
      onSelect: function () { /* 已选提示由树底栏自己给 */ },
      onPick: function (entries) {
        var paths = entries.map(function (e) { return e.path; });
        if (!paths.length) return;
        saveDir(paths[0]);
        close({ target: 'local', mode: st.opts.mode, paths: paths, entries: entries });
      },
      onOpen: function (entry) {
        // 文件双击就是"选它并确定"，省一次点确定。
        if (st.opts.mode !== 'dir') {
          saveDir(entry.path);
          close({ target: 'local', mode: st.opts.mode, paths: [entry.path], entries: [entry] });
        }
      },
      // 「从我的电脑选择」：浏览器读不到绝对路径，只能把文件送到服务端，
      // 拿回上传后的绝对路径；结果形状与本地选择一致，调用方不用分两套。
      onRemote: function () {
        var mode = st.opts.mode;
        var acc = (st.ext || '').split(',').filter(Boolean).map(function (x) {
          return x.charAt(0) === '.' ? x : '.' + x;
        }).join(',');
        openRemote({
          mode: mode,
          multiple: !!st.opts.multiple,
          accept: mode === 'dir' ? '' : acc,
          upload: true,
          uploadUrl: '/api/fs/upload',
          title: st.opts.title
        }).then(function (r) {
          if (!r) return;
          if (r.error) { window.alert(r.error); return; }
          var paths = [], entries = [];
          if (mode === 'dir' && r.dir) {
            paths = [r.dir];
            entries = [{ name: r.dir.split(/[\\/]/).pop(), path: r.dir, dir: true }];
          } else {
            (r.files || []).forEach(function (f) {
              if (!f.path) return;
              paths.push(f.path);
              entries.push({ name: f.name, path: f.path, dir: false, size: f.size });
            });
          }
          if (!paths.length) return;
          close({ target: 'remote', mode: mode, paths: paths, entries: entries });
        });
      }
    });

    // 重挂后把旧选中项捡回来：树是异步逐级展开的，等它挂稳再选。
    if (keepSel && keepSel.length) {
      var mine = ex;
      [260, 700, 1400].forEach(function (ms) {
        setTimeout(function () {
          if (ex !== mine || !ex) return;
          ex.reselect(keepSel);
        }, ms);
      });
    }
  }

  function close(result) {
    if (!st) return;
    var done = st.resolve;
    st = null;
    if (ex) { ex.destroy(); ex = null; }
    if (box) box.hidden = true;
    if (keyHandler) { document.removeEventListener('keydown', keyHandler, true); keyHandler = null; }
    if (done) done(result);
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
    if (ex) { ex.destroy(); ex = null; }
    u.body.textContent = '';
    u.body.innerHTML =
      '<div class="us-pk-prog"><span class="us-pk-sel" style="min-width:64px">' +
      escapeHtml(T('picker.uploading', '上传中')) + '</span>' +
      '<div class="bar"><i></i></div><span class="pct">0%</span></div>';
    u.title.textContent = opts.title || T('picker.uploading', '上传中');
    u.filter.hidden = true;

    var bar = u.body.querySelector('.us-pk-prog .bar i');
    var pct = u.body.querySelector('.us-pk-prog .pct');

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
        rej(new Error('network'));
      };
      xhr.send(fd);
    });
  }

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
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