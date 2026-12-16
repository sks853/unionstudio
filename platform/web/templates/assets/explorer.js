/* 资源管理器：平台的基础能力面板。
 *
 * 它是一块可以嵌进任何页面的树，而不是一个只能弹一次的对话框；选择器
 * （USPicker）就是把它以 pick 模式放进弹层里用的，产品的工程树则以 manage
 * 模式直接挂进页面。
 *
 * 三个互不绑定的旋钮：
 *   root     —— 导航范围。传了就只能在它下面走；不传就能浏览整台机器。
 *   writable —— 是否给写操作（新建/重命名/删除/移动）。选择器只读。
 *   accept   —— 只影响"选中这一项能不能确认"，不影响浏览。
 *
 * 用法：
 *   var ex = USExplorer.mount(host, {
 *     adapter, mode, root, writable, multiple, select, accept, start,
 *     title, addressBar, onOpen, onSelect, onError
 *   });
 *   ex.reload(); ex.selection(); ex.destroy();
 *
 * adapter 是数据来源，平台默认实现走 /api/fs 与 /api/fs/op；产品可以传自己的
 * （Designer 的工程树走 /api/designer/tree）。约定：
 *   adapter.list(path)        -> Promise<{path, parent, roots, entries, truncated}>
 *   adapter.op(action, data)  -> Promise<any>
 * entry：{name, path, dir, size, mod}
 */
(function () {
  'use strict';

  var T = function (k, d) {
    try {
      var v = window.t ? window.t(k) : '';
      return v && v !== k ? v : d;
    } catch (_) { return d; }
  };

  function el(tag, cls, txt) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (txt != null) n.textContent = txt;
    return n;
  }

  function joinPath(dir, name) {
    if (!dir) return name;
    var sep = dir.indexOf('\\') >= 0 && dir.indexOf('/') < 0 ? '\\' : '/';
    return dir.replace(/[\\/]+$/, '') + sep + name;
  }

  function baseName(p) {
    if (!p) return '';
    var parts = String(p).split(/[\\/]/).filter(Boolean);
    return parts.length ? parts[parts.length - 1] : p;
  }

  // 服务端的错误体是 {error:{code,message}}，直接 String 出来只会得到
  // "[object Object]"；统一在这里拆成一句人话。
  function errMsg(e, fallback) {
    if (!e) return fallback || '无法访问';
    if (typeof e === 'string') return e;
    var m = e.message;
    if (m == null && e.error) m = typeof e.error === 'string' ? e.error : (e.error.message || e.error.code);
    if (m == null) m = e.code;
    if (m && typeof m === 'object') m = m.message || m.code;
    return (typeof m === 'string' && m) ? m : (fallback || '无法访问');
  }

  // ---------- 图标 ----------
//
// 按类型给一页纸/一个文件夹上色，和编辑器里的资源管理器一个套路：一眼能分出
// 目录、源码、配置、文档、图片、包。图形全是内联 SVG，不引外部图集、不依赖字体。

var SVG_DIR = '<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M1.6 3.6c0-.7.6-1.3 1.3-1.3h3l1.3 1.6h5.2c.7 0 1.3.6 1.3 1.3v7.2c0 .7-.6 1.3-1.3 1.3H2.9c-.7 0-1.3-.6-1.3-1.3z"/></svg>';
  var SVG_DIR_OPEN = '<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M1.6 3.6c0-.7.6-1.3 1.3-1.3h3l1.3 1.6h5.2c.7 0 1.3.6 1.3 1.3v7.2c0 .7-.6 1.3-1.3 1.3H2.9c-.7 0-1.3-.6-1.3-1.3z"/><path class="fold" d="M1.6 3.9h12.1v1.2H1.6z"/></svg>';
  var SVG_PAGE = '<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M3.4 1.7h5.2l3.9 3.9v8.3c0 .6-.5 1.1-1.1 1.1H3.4c-.6 0-1.1-.5-1.1-1.1V2.8c0-.6.5-1.1 1.1-1.1z"/><path class="fold" d="M8.6 1.7l3.9 3.9H9.2c-.3 0-.6-.3-.6-.6z"/></svg>';

  // 工具栏用的线条图标：和目录/文件的实心图标分开，避免在按钮里显得太重。
  var SVG_HOME = '<svg class="ln" viewBox="0 0 16 16" aria-hidden="true"><path d="M2.8 7.3L8 2.9l5.2 4.4"/><path d="M4.4 6.9v6.2h7.2V6.9"/></svg>';
  var SVG_UP = '<svg class="ln" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 12.8V4.4"/><path d="M4.3 7.9L8 4.2l3.7 3.7"/></svg>';
  var SVG_REFRESH = '<svg class="ln" viewBox="0 0 16 16" aria-hidden="true"><path d="M12.9 8a4.9 4.9 0 1 1-1.5-3.5"/><path d="M13.1 2.7v3.2H9.9"/></svg>';
  // 「从我的电脑」：托盘 + 向上箭头，表示把本机的东西送过来（上传）。
  var SVG_UPLOAD = '<svg class="ln" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 10.4V3.2"/><path d="M5.3 5.9L8 3.2l2.7 2.7"/><path d="M3.2 10.7v2.3h9.6v-2.3"/></svg>';

  function toolBtn(kind, title, svg) {
    var b = el('button', 'us-ex-ico us-ex-ico-' + kind);
    b.type = 'button';
    b.title = title;
    b.setAttribute('aria-label', title);
    b.innerHTML = svg;
    return b;
  }

  // 文件类型 → 类别（决定颜色）。只认常见后缀，认不出就给中性色。
  var EXT_KIND = {
    go: 'code', c: 'code', h: 'code', hpp: 'code', cpp: 'code', cc: 'code', cs: 'code',
    java: 'code', kt: 'code', py: 'code', rs: 'code', rb: 'code', php: 'code', lua: 'code',
    js: 'code', mjs: 'code', ts: 'code', tsx: 'code', jsx: 'code',
    json: 'config', yaml: 'config', yml: 'config', toml: 'config', ini: 'config', conf: 'config',
    xml: 'config', env: 'config', mod: 'config', sum: 'config', uspp: 'config',
    md: 'doc', txt: 'doc', rst: 'doc', pdf: 'doc', doc: 'doc', docx: 'doc',
    html: 'web', htm: 'web', css: 'web', scss: 'web', vue: 'web',
    png: 'image', jpg: 'image', jpeg: 'image', gif: 'image', svg: 'image', webp: 'image', ico: 'image',
    usp: 'pack', zip: 'pack', '7z': 'pack', rar: 'pack', gz: 'pack', tar: 'pack',
    exe: 'bin', dll: 'bin', so: 'bin', bat: 'bin', cmd: 'bin', sh: 'bin', ps1: 'bin'
  };

  function kindOf(name) {
    var base = String(name || '').toLowerCase();
    if (base === '.gitignore' || base === '.gitattributes' || base === 'dockerfile' || base === 'makefile') return 'config';
    var ext = base.indexOf('.') >= 0 ? base.split('.').pop() : '';
    return EXT_KIND[ext] || 'file';
  }

  function iconHtml(name, isDir, open) {
    var kind = isDir ? (open ? 'dir-open' : 'dir') : kindOf(name);
    var body = isDir ? (open ? SVG_DIR_OPEN : SVG_DIR) : SVG_PAGE;
    return '<span class="us-ic us-ic-' + kind + '">' + body + '</span>';
  }

  // 供产品页面复用（设计器的工程树也用这一套图标，避免两处画得不一样）。
  window.USIcons = { html: iconHtml, kindOf: kindOf };

  function iconOf(e) {
    if (e.dir) return '▸';
    var ext = (e.name.split('.').pop() || '').toLowerCase();
    if (ext === 'go') return '◆';
    if (ext === 'json') return '{}';
    if (ext === 'md') return '≡';
    if (ext === 'exe' || ext === 'bat' || ext === 'sh') return '▶';
    return '·';
  }

  // 平台默认数据源：浏览本机文件系统。
  function platformAdapter() {
    function call(url, opt) {
      opt = opt || {};
      opt.credentials = 'same-origin';
      return fetch(url, opt).then(function (r) {
        return r.text().then(function (txt) {
          var d = null;
          try { d = txt ? JSON.parse(txt) : null; } catch (_) { d = { raw: txt }; }
          if (!r.ok) throw new Error(errMsg(d, 'HTTP ' + r.status));
          return d;
        });
      });
    }
    return {
      list: function (path, o) {
        var q = ['path=' + encodeURIComponent(path || '')];
        q.push('mode=' + encodeURIComponent((o && o.mode) || 'both'));
        q.push('limit=2000');
        if (o && o.hidden) q.push('hidden=1');
        return call('/api/fs?' + q.join('&'));
      },
      op: function (action, data) {
        return call('/api/fs/op', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(Object.assign({ op: action }, data || {}))
        });
      }
    };
  }

  var seq = 0;

  function mount(host, opts) {
    opts = opts || {};
    var uid = 'us-ex-' + (++seq);
    var adapter = opts.adapter || platformAdapter();
    var S = {
      opts: opts,
      nodes: Object.create(null), // path -> {entry, open, loaded, children:[], loading, err}
      roots: [],
      cur: '',
      parent: '',
      sel: [],
      anchor: null,
      edit: null,                 // {kind:'new'|'mkdir'|'rename', parent, path?}
      pickMode: (opts.mode || 'manage') === 'pick',
      // 选择器的树以盘符为根，逐级展开——和编辑器的打开对话框一个形态。
      // 指定了 root 的产品树不这样：它的根就是工程，不需要跨盘。
      pickTree: (opts.mode || 'manage') === 'pick' && !opts.root,
      drives: [],
      home: '',
      homed: false,
      destroyed: false
    };

    // 「主目录」的去处：调用方给了就用它的（已打开的工程、产品根），
    // 没给就回落到服务端认定的家（平台壳是配置目录，设计器是自己的 projects）。
    function homeTarget() {
      return S.opts.home || S.home || '';
    }

    host.classList.add('us-ex');
    host.innerHTML = '';
    host.tabIndex = 0;

    // 选择器模式下不要把标题再画一遍：弹层头已经写了标题，这里只留树本体。
    var head = null;
    var more = null;
    if (opts.head !== false) {
      head = el('div', 'us-ex-head');
      head.appendChild(el('b', 'us-ex-title', opts.title || T('explorer.title', '文件')));
      more = el('button', 'us-ex-more');
      more.type = 'button';
      more.textContent = '⋯';
      more.title = T('explorer.more', '更多操作');
      head.appendChild(more);
    }

    var bar = el('div', 'us-ex-bar');
    bar.hidden = !(S.pickMode || opts.addressBar);
    // 一排图标按钮（主目录/上一级/刷新）+ 可编辑路径栏，顺序与编辑器一致。
    var tools = el('div', 'us-ex-tools');
    var home = toolBtn('home', T('explorer.home', '主目录'), SVG_HOME);
    var up = toolBtn('up', T('explorer.up', '上一级'), SVG_UP);
    var refresh = toolBtn('refresh', T('explorer.reload', '刷新'), SVG_REFRESH);
    // 只在调用方给了 onRemote 时出现：浏览的是服务端这台机器，
    // 想挑访问者自己电脑上的东西就走这个入口（上传后落到服务端）。
    var remote = opts.onRemote ? toolBtn('remote', T('explorer.remote', '从我的电脑选择…'), SVG_UPLOAD) : null;
    home.hidden = !!opts.root;
    tools.appendChild(home);
    tools.appendChild(up);
    tools.appendChild(refresh);
    if (remote) tools.appendChild(remote);
    var pathWrap = el('div', 'us-ex-pw');
    var pathIn = el('input', 'us-ex-path mono');
    pathIn.spellcheck = false;
    pathIn.autocomplete = 'off';
    var tips = el('div', 'us-ex-tips');
    tips.hidden = true;
    pathWrap.appendChild(pathIn);
    pathWrap.appendChild(tips);
    var go = el('button', 'us-ex-go');
    go.type = 'button';
    go.textContent = T('explorer.go', '转到');
    bar.appendChild(tools);
    bar.appendChild(pathWrap);
    bar.appendChild(go);

    var rootsBox = el('div', 'us-ex-roots');
    var tree = el('div', 'us-ex-tree');
    var foot = el('div', 'us-ex-foot');
    var hint = el('span', 'us-ex-hint');
    foot.appendChild(hint);
    // 选择器要一对按钮：取消、确定。取消由使用方决定（它才知道弹层怎么关），
    // 面板只负责画在右边，别让弹层自己再画一套页脚。
    var cancel = null;
    if (opts.onCancel) {
      cancel = el('button', 'us-ex-cancel', T('explorer.cancel', '取消'));
      cancel.type = 'button';
      foot.appendChild(cancel);
    }
    var ok = el('button', 'us-ex-ok primary');
    ok.type = 'button';
    ok.textContent = T('explorer.ok', '确定');
    ok.hidden = !S.pickMode;
    foot.appendChild(ok);

    var menu = el('div', 'us-ex-menu');
    menu.hidden = true;

    if (head) host.appendChild(head);
    host.appendChild(bar);
    host.appendChild(rootsBox);
    host.appendChild(tree);
    host.appendChild(foot);
    host.appendChild(menu);

    function node(path) {
      var n = S.nodes[path];
      if (!n) {
        n = S.nodes[path] = { entry: null, open: false, loaded: false, children: [], loading: false, err: '' };
      }
      return n;
    }

    function load(path, silent) {
      if (S.pickTree) return loadPick(path);
      return loadFlat(path, silent);
    }

    // 平铺模式：当前目录的子项排成一层，根由 root 决定（产品自己的工程树）。
    function loadFlat(path, silent) {
      return adapter.list(path || '', { mode: S.opts.mode === 'pick' && S.opts.select === 'dir' ? 'dir' : 'both' })
        .then(function (d) {
          if (S.destroyed) return d;
          // 没有指定起点、也没有范围时，直接进用户主目录：一排盘符不是"文件浏览器"，
          // 主目录才是人真正想开始的地方；盘符仍可通过「上一级」找到。
          if (!path && !S.opts.root && !S.opts.start && d.home) {
            return navigate(d.home);
          }
          var p = d.path || '';
          S.cur = p;
          S.parent = d.parent || '';
          S.roots = d.roots || [];
          pathIn.value = p;
          var n = node(p);
          n.entry = n.entry || { name: baseName(p) || p, path: p, dir: true };
          n.loaded = true;
          n.err = '';
          n.children = (d.entries || []).map(function (e) {
            var c = node(e.path);
            c.entry = e;
            return e.path;
          });
          render();
          return d;
        })
        .catch(function (e) {
          if (S.destroyed) return;
          tree.textContent = '';
          tree.appendChild(el('div', 'us-ex-warn', errMsg(e)));
          // 没走成：路径栏回到真正所在的目录，别显示一个没打开成功的路径，
          // 否则"确定"交出的和路径栏写的对不上。
          syncAddress();
          if (opts.onError) opts.onError(errMsg(e));
        });
    }

    function loadKids(path) {
      var n = node(path);
      if (n.loading || !n.entry || !n.entry.dir) return Promise.resolve();
      n.loading = true;
      renderNodeName(path);
      return adapter.list(path, { mode: 'both' })
        .then(function (d) {
          n.loaded = true;
          n.loading = false;
          n.children = (d.entries || []).map(function (e) {
            var c = node(e.path);
            c.entry = e;
            return e.path;
          });
          render();
        })
        .catch(function (e) {
          n.loading = false;
          n.err = errMsg(e);
          render();
        });
    }

    // ---------- 选择器的树：盘符为根，按路径逐级展开 ----------

    // 'D:\code\demo' → ['D:\', 'D:\code', 'D:\code\demo']
    function chainOf(p) {
      var s = String(p || '');
      if (!s) return [];
      var parts = s.split(/[\\/]+/).filter(Boolean);
      var out = [];
      if (parts.length && /^[A-Za-z]:$/.test(parts[0])) {
        var acc = parts[0] + '\\';
        out.push(acc);
        for (var i = 1; i < parts.length; i++) {
          acc = acc.replace(/[\\/]+$/, '') + '\\' + parts[i];
          out.push(acc);
        }
        return out;
      }
      if (s.charAt(0) === '/') {
        var cur = '';
        parts.forEach(function (x) { cur += '/' + x; out.push(cur); });
        return out;
      }
      return [];
    }

    function ensureDrives() {
      if (S.drives.length) return Promise.resolve();
      return adapter.list('', { mode: 'both' }).then(function (d) {
        if (S.destroyed) return;
        S.home = d.home || '';
        S.drives = (d.roots || []).map(function (r) {
          var n = node(r.path);
          n.entry = { name: /[\\/]$/.test(r.path) ? r.path : (r.name || r.path), path: r.path, dir: true };
          return n.entry;
        });
        render();
      });
    }

    function ensureDir(path) {
      var n = node(path);
      if (n.loaded || n.loading) return Promise.resolve();
      n.loading = true;
      return adapter.list(path, { mode: 'both' })
        .then(function (d) {
          n.loading = false;
          n.loaded = true;
          n.err = '';
          n.entry = n.entry || { name: baseName(path) || path, path: path, dir: true };
          n.children = (d.entries || []).map(function (e) {
            var c = node(e.path);
            c.entry = e;
            return e.path;
          });
        })
        .catch(function (e) {
          n.loading = false;
          n.err = errMsg(e);
        });
    }

    function loadPick(path) {
      var raw = String(path || '').trim();
      var prevCur = S.cur;
      if (raw) S.homed = true;
      if (!raw) {
        return ensureDrives().then(function () {
          if (S.destroyed) return;
          // 第一次没有起点时落主目录（和编辑器一致）；之后再走到这里就是"上一级
          // 到顶了"，这时才把盘符铺出来。
          if (!S.homed && homeTarget()) { S.homed = true; return loadPick(homeTarget()); }
          S.cur = '';
          S.parent = '';
          pathIn.value = '';
          render();
        });
      }
      var chain = chainOf(raw);
      if (!chain.length) return loadPick('');
      var jobs = [ensureDrives()];
      chain.forEach(function (p) { jobs.push(ensureDir(p)); });
      return Promise.all(jobs).then(function () {
        if (S.destroyed) return;
        S.cur = chain[chain.length - 1];
        S.parent = chain.length > 1 ? chain[chain.length - 2] : '';
        pathIn.value = S.cur;
        chain.forEach(function (p) {
          var n = node(p);
          if (n.entry && n.entry.dir) n.open = true;
        });
        S.drives.forEach(function (e) { node(e.path).open = true; });
        // 换目录就把选择交回当前位置：文件模式下清空，目录模式下选当前目录。
        S.sel = S.opts.select === 'dir' ? [S.cur] : [];
        render();
        // 只是重新载入同一个目录（刷新、过滤条件重挂）就别挪视口：
        // 真换了目录才把当前位置带到眼前。
        if (S.cur !== prevCur) scrollCur();
      }).catch(function (e) {
        if (S.destroyed) return;
        tree.textContent = '';
        tree.appendChild(el('div', 'us-ex-warn', errMsg(e)));
        syncAddress();
        if (opts.onError) opts.onError(errMsg(e));
      });
    }

    function scrollCur() {
      var r = tree.querySelector('[data-path="' + cssEsc(S.cur) + '"]');
      // 居中而不是贴边：当前目录自己的子项要在下面露出来。
      if (r) r.scrollIntoView({ block: 'center' });
    }

    // ---------- 渲染 ----------

    function visibleRows() {
      var out = [];
      if (S.pickTree) {
        (function walk(paths, depth) {
          paths.forEach(function (p) {
            var n = node(p);
            if (!n.entry) return;
            out.push({ entry: n.entry, depth: depth, node: n });
            if (n.entry.dir && n.open && n.loaded) walk(n.children, depth + 1);
          });
        })(S.drives.map(function (e) { return e.path; }), 0);
        return out;
      }
      (function walk(paths, depth) {
        paths.forEach(function (p) {
          var n = node(p);
          if (!n.entry) return;
          out.push({ entry: n.entry, depth: depth, node: n });
          if (n.entry.dir && n.open && n.loaded) walk(n.children, depth + 1);
        });
      })(node(S.cur).children, 0);
      return out;
    }

    // 重画整棵树会把滚动位置带回顶部：展开/收起、刷新、改名都走这里，
    // 人在树中间操作时界面会"自己跳走"。滚动位置属于界面状态，重画要接着用。
    function render() {
      var top = tree.scrollTop;
      paintTree();
      tree.scrollTop = top;
      // 树重画后高亮和路径栏都按 S.sel 重新落一遍，别让两处口径分离。
      paintSelection();
    }

    function paintTree() {
      tree.textContent = '';
      rootsBox.textContent = '';
      rootsBox.hidden = S.pickTree || !(!S.opts.root && S.roots.length);

      if (S.pickTree) {
        if (!S.drives.length) {
          tree.appendChild(el('div', 'us-ex-empty', T('explorer.roots', '选一个位置开始浏览')));
          paintHint();
          return;
        }
        var shown = visibleRows();
        shown.forEach(function (r) {
          tree.appendChild(row(r.entry, r.depth, r.node));
        });
        // 展开后是空的：补一行淡字，别让人以为还没加载。
        // 只选文件夹时列表本来就把文件滤掉了，"空"不代表真没有东西，这行反而误导。
        shown.forEach(function (r) {
          if (S.opts.select === 'dir') return;
          if (!r.entry.dir || !r.node.open || !r.node.loaded || r.node.children.length) return;
          var anchor = tree.querySelector('[data-path="' + cssEsc(r.entry.path) + '"]');
          if (!anchor) return;
          var ph = el('div', 'us-ex-row ghost');
          var ind = el('span', 'us-ex-ind');
          for (var i = 0; i <= r.depth; i++) ind.appendChild(el('i'));
          ph.appendChild(ind);
          ph.appendChild(el('span', 'us-ex-nm', T('explorer.emptydir', '（空目录）')));
          anchor.after(ph);
        });
        paintHint();
        return;
      }

      if (rootsBox.hidden === false) {
        S.roots.forEach(function (r) {
          var b = el('button', 'us-ex-root', r.name || baseName(r.path));
          b.type = 'button';
          b.addEventListener('click', function () { S.roots = []; navigate(r.path); });
          rootsBox.appendChild(b);
        });
      }

      if (!S.opts.root && !S.cur) {
        tree.appendChild(el('div', 'us-ex-empty', T('explorer.roots', '选一个位置开始浏览')));
        paintHint();
        return;
      }

      var rows = visibleRows();
      var cur = node(S.cur);
      if (!cur.entry) {
        tree.appendChild(el('div', 'us-ex-empty', T('explorer.empty', '此目录是空的')));
        paintHint();
        return;
      }
      if (!cur.children.length && cur.loaded && !cur.loading) {
        tree.appendChild(el('div', 'us-ex-empty', T('explorer.empty', '此目录是空的')));
      }

      // 新建/重命名的行内输入插在对应位置。
      if (S.edit && S.edit.kind !== 'rename') {
        var parentNode = node(S.edit.parent);
        if (S.edit.parent === S.cur) tree.prepend(editRow(S.edit.parent, 0));
        else if (parentNode) {
          // 找到父行再插到它后面：用 data-path 定位。
          var anchorRow = tree.querySelector('[data-path="' + cssEsc(S.edit.parent) + '"]');
          if (anchorRow) anchorRow.after(editRow(S.edit.parent, 1));
        }
      }

      rows.forEach(function (r) {
        tree.appendChild(row(r.entry, r.depth, r.node));
      });
      paintHint();
    }

    function cssEsc(s) {
      // 反斜杠在属性选择器里也是转义符：Windows 路径不转义就永远选不中，
      // 滚动定位、改名定位都会静默失效。
      return String(s).replace(/\\/g, '\\\\').replace(/"/g, '\\"');
    }

    function renderNodeName(path) {
      var rowEl = tree.querySelector('[data-path="' + cssEsc(path) + '"]');
      if (!rowEl) return;
      var g = rowEl.querySelector('.us-ex-spin');
      if (g) g.textContent = node(path).loading ? '…' : '';
    }

    function row(e, depth, n) {
      var r = el('div', 'us-ex-row');
      r.dataset.path = e.path;
      r.dataset.dir = e.dir ? '1' : '0';
      var ind = el('span', 'us-ex-ind');
      for (var i = 0; i < depth; i++) ind.appendChild(el('i'));
      r.appendChild(ind);
      if (S.pickTree && S.cur && e.path === S.cur) r.classList.add('cur');
      if (S.sel.indexOf(e.path) >= 0) r.classList.add('on');

      var arrow = el('span', 'us-ex-arrow' + (n.open ? ' open' : ''), e.dir ? '' : '');
      if (e.dir) arrow.innerHTML = '<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M6 3.5l4.6 4.5L6 12.5"/></svg>';
      var ico = el('span', 'us-ex-ic');
      ico.innerHTML = iconHtml(e.name, e.dir, n.open);
      var nm = el('span', 'us-ex-nm', e.name);

      r.appendChild(arrow);
      r.appendChild(ico);
      r.appendChild(nm);

      if (S.edit && S.edit.kind === 'rename' && S.edit.path === e.path) {
        r.classList.add('editing');
        var inp = el('input', 'us-ex-name');
        inp.value = e.name;
        r.replaceChild(inp, nm);
        setTimeout(function () { inp.focus(); inp.select(); }, 0);
        bindEditInput(inp, e.path, e.dir);
      }
      if (n.loading) r.appendChild(el('span', 'us-ex-spin', '…'));
      // 打不开的目录：给一个能读的短原因，完整报错挂提示里；点它就地重试。
      if (n.err) {
        var warn = el('span', 'us-ex-err', '⚠ ' + errShort(n.err));
        warn.title = n.err + '\n（点一下重试）';
        warn.addEventListener('click', function (ev) {
          ev.stopPropagation();
          var nn = node(e.path);
          nn.err = '';
          nn.loaded = false;
          nn.loading = false;
          nn.open = true;
          loadKids(e.path);
          render();
        });
        r.appendChild(warn);
      }
      return r;
    }

    // errShort 把服务端/浏览器的错误折成一句人话：整句铺在行上会把树挤歪，
    // 只留 ⚠ 又等于没说，取中间。
    function errShort(text) {
      var s = String(text || '');
      if (/denied|拒绝访问|eacces|eperm|权限/i.test(s)) return T('explorer.err.denied', '没有权限');
      if (/failed to fetch|fetch failed|networkerror|load failed|network|连不上/i.test(s)) {
        return T('explorer.err.offline', '连不上平台服务');
      }
      if (/not exist|找不到|no such file|enoent/i.test(s)) return T('explorer.err.gone', '已经不存在');
      if (/不是目录|not a directory/i.test(s)) return T('explorer.err.notdir', '不是目录');
      return T('explorer.err.generic', '读不出来');
    }

    function editRow(dirPath, depth) {
      var r = el('div', 'us-ex-row editing');
      var ind = el('span', 'us-ex-ind');
      for (var i = 0; i < depth; i++) ind.appendChild(el('i'));
      r.appendChild(ind);
      r.appendChild(el('span', 'us-ex-arrow', ''));
      var ico = el('span', 'us-ex-ic');
      ico.innerHTML = iconHtml('', S.edit.kind === 'mkdir', false);
      r.appendChild(ico);
      var inp = el('input', 'us-ex-name');
      inp.placeholder = S.edit.kind === 'mkdir' ? T('explorer.name.dir', '文件夹名') : T('explorer.name.file', '文件名');
      r.appendChild(inp);
      setTimeout(function () { inp.focus(); }, 0);
      bindEditInput(inp, dirPath, true);
      return r;
    }

    function bindEditInput(inp, target, isDir) {
      var done = false;
      function cancel() {
        if (done) return;
        done = true;
        S.edit = null;
        render();
      }
      function commit() {
        if (done) return;
        var name = inp.value.trim();
        if (!name) return cancel();
        done = true;
        var e = S.edit;
        var p;
        if (e.kind === 'rename') p = adapter.op('rename', { path: e.path, name: name, scope: S.opts.root || '' });
        else p = adapter.op(e.kind === 'mkdir' ? 'mkdir' : 'new', { path: target, name: name, scope: S.opts.root || '' });
        p.then(function () {
          S.edit = null;
          var parent = e.kind === 'rename' ? dirOf(e.path) : target;
          // 改名后路径就换了：选中项和当前目录都得跟着换，否则路径栏还指着旧名字，
          // 确定会交出一个已经不存在的路径。
          if (e.kind === 'rename') {
            var np = joinPath(parent, name);
            S.sel = S.sel.map(function (x) { return x === e.path ? np : x; });
            if (S.anchor === e.path) S.anchor = np;
            if (S.cur === e.path) {
              S.cur = np;
              S.parent = parent;
            }
          }
          return reloadDir(parent).then(function () {
            if (opts.onChange) opts.onChange();
          });
        }).catch(function (err) {
          S.edit = null;
          render();
          say(errMsg(err), true);
        });
      }
      inp.addEventListener('keydown', function (ev) {
        if (ev.key === 'Enter') { ev.preventDefault(); commit(); }
        else if (ev.key === 'Escape') { ev.preventDefault(); cancel(); }
        ev.stopPropagation();
      });
      inp.addEventListener('blur', function () { setTimeout(commit, 120); });
    }

    function dirOf(p) {
      var i = Math.max(p.lastIndexOf('/'), p.lastIndexOf('\\'));
      return i > 0 ? p.slice(0, i) : '';
    }

    function reloadDir(path) {
      if (!path) return load(S.cur);
      var n = node(path);
      n.loaded = false;
      return adapter.list(path, { mode: 'both' }).then(function (d) {
        n.loaded = true;
        n.children = (d.entries || []).map(function (e) {
          var c = node(e.path);
          c.entry = e;
          return e.path;
        });
        render();
      });
    }

    function navigate(path) {
      S.sel = [];
      S.anchor = null;
      S.edit = null;
      return load(path);
    }

    // ---------- 选择 ----------

    // 底栏不常驻解释：选中行、路径栏已经说明"要哪一个 / 现在在哪"，人会用。
    // 这里只决定「确定」能不能按；提示行留给出错时的临时消息（say）。
    function paintHint() {
      var only = S.sel.length === 1 ? node(S.sel[0]).entry : null;
      // 选文件模式下点到文件夹：它不是结果，确定不给按。
      var folderOnly = !!(S.pickMode && only && S.opts.needFile && only.dir);
      // 选文件模式下没有选中项就等于没东西可交（当前目录是文件夹，本来也不能选），
      // 确定不该亮着让人按了才发现不行。
      var noFile = !!(S.pickMode && S.opts.needFile && !S.sel.length);
      hint.textContent = '';
      if (ok) {
        ok.disabled = folderOnly || noFile || (S.pickMode && !S.sel.length && !(S.opts.select !== 'file' && S.cur));
      }
    }

    function select(path, ev) {
      var entry = node(path).entry;
      if (!entry) return;
      var i = S.sel.indexOf(path);
      if (ev && ev.ctrlKey) {
        if (i >= 0) S.sel.splice(i, 1);
        else if (S.opts.multiple !== false) S.sel.push(path);
        S.anchor = path;
      } else if (ev && ev.shiftKey && S.anchor) {
        var rows = visibleRows();
        var a = rows.findIndex(function (x) { return x.entry.path === S.anchor; });
        var b = rows.findIndex(function (x) { return x.entry.path === path; });
        if (a >= 0 && b >= 0) {
          // 只允许同一层连选：跨层多选在树里语义不清。
          var lo = Math.min(a, b), hi = Math.max(a, b);
          var depth = rows[a].depth;
          var same = rows.slice(lo, hi + 1).filter(function (x) { return x.depth === depth; });
          S.sel = same.map(function (x) { return x.entry.path; });
        }
      } else {
        S.sel = [path];
        S.anchor = path;
      }
      // 只改高亮，不重画整棵树：重画会把行元素换掉，双击的第二下就落空，
      // 用户感觉"双击文件夹没反应"。
      paintSelection();
      // 方向键走到视口外时把选中行带进来，否则"选中了却看不见"。
      var rowEl = tree.querySelector('[data-path="' + cssEsc(path) + '"]');
      if (rowEl) rowEl.scrollIntoView({ block: 'nearest' });
      if (opts.onSelect) opts.onSelect(S.sel.slice(), entry);
    }

    function paintSelection() {
      var rows = tree.querySelectorAll('.us-ex-row');
      for (var i = 0; i < rows.length; i++) {
        rows[i].classList.toggle('on', S.sel.indexOf(rows[i].dataset.path) >= 0);
      }
      syncAddress();
      paintHint();
    }

    // 路径栏 = 现在的焦点：单击选中哪一项，路径栏就显示哪一项；没有选中时
    // 回落到当前目录。否则"路径栏说 run、底栏说 config"两套口径，用户没法判断
    // 点确定到底交出去什么。
    function syncAddress() {
      var v = S.sel.length ? S.sel[S.sel.length - 1] : S.cur;
      if (v && pathIn.value !== v) pathIn.value = v;
    }

    // ---------- 打开 / 展开 ----------

    function open(path) {
      var n = node(path);
      if (!n.entry) return;
      if (n.entry.dir) {
        // 选择器的树里"打开一个目录"就是走进去：展开并把它变成当前目录。
        if (S.pickTree) { loadPick(path); return; }
        n.open = !n.open;
        if (n.open && !n.loaded) loadKids(path);
        render();
        return;
      }
      if (opts.onOpen) opts.onOpen(n.entry);
    }

    function toggleDir(path) {
      var n = node(path);
      if (!n.entry || !n.entry.dir) return;
      n.open = !n.open;
      if (n.open && !n.loaded) loadKids(path);
      // 收起时焦点不能留在一个已经看不见的子项上：路径栏会指着一个树里没有的东西，
      // 确定还会把它交出去。跟设计器的做法一致，焦点落到被收起的目录自己身上。
      if (!n.open && S.sel.some(function (p) { return p !== path && p.indexOf(path.replace(/[\\/]+$/, '') + sepOf(path)) === 0; })) {
        S.sel = [path];
        S.anchor = path;
      }
      render();
    }

    // ---------- 右键菜单 ----------

    function openMenu(x, y, targetPath) {
      menu.textContent = '';
      menu.hidden = false;
      var entry = targetPath ? node(targetPath).entry : null;
      var dirPath = entry ? (entry.dir ? entry.path : dirOf(entry.path)) : (S.cur || S.opts.root || '');
      var writable = !!S.opts.writable;

      function item(label, fn, disabled) {
        var b = el('button', 'us-ex-mi', label);
        b.type = 'button';
        if (disabled) b.disabled = true;
        b.addEventListener('click', function () { menu.hidden = true; fn(); });
        menu.appendChild(b);
      }

      if (writable) {
        item(T('explorer.menu.newFile', '新建文件'), function () { startEdit('new', dirPath); });
        item(T('explorer.menu.newDir', '新建文件夹'), function () { startEdit('mkdir', dirPath); });
        item(T('explorer.menu.rename', '重命名'), function () {
          if (targetPath) startEdit('rename', dirPath, targetPath);
        }, !targetPath || targetPath === S.opts.root);
        item(T('explorer.menu.delete', '删除'), function () { removeSelection(targetPath ? [targetPath] : S.sel); },
          !(targetPath && targetPath !== S.opts.root) && !S.sel.length);
      }
      item(T('explorer.menu.copy', '复制路径'), function () {
        var paths = targetPath ? [targetPath] : S.sel;
        if (!paths.length) return;
        var text = paths.join('\n');
        if (navigator.clipboard) navigator.clipboard.writeText(text);
        say(T('explorer.copied', '路径已复制'));
      }, !targetPath && !S.sel.length);

      menu.style.left = x + 'px';
      menu.style.top = y + 'px';
    }

    function startEdit(kind, parent, path) {
      S.edit = { kind: kind, parent: parent, path: path };
      render();
    }

    function removeSelection(paths) {
      paths = (paths || []).filter(function (p) { return p && p !== S.opts.root; });
      if (!paths.length) return;
      var label = paths.length === 1 ? baseName(paths[0]) : (paths.length + ' 项');
      if (!window.confirm(T('explorer.confirmDel', '删除') + ' ' + label + '？')) return;
      var chain = Promise.resolve();
      paths.forEach(function (p) {
        chain = chain.then(function () { return adapter.op('delete', { path: p, scope: S.opts.root || '' }); });
      });
      chain.then(function () {
        var parents = {};
        paths.forEach(function (p) { parents[dirOf(p)] = true; });
        S.sel = [];
        var jobs = Object.keys(parents).map(function (d) { return reloadDir(d); });
        return Promise.all(jobs);
      }).then(function () {
        if (opts.onChange) opts.onChange();
      }).catch(function (e) {
        say(errMsg(e), true);
      });
    }

    function say(msg, bad) {
      hint.textContent = msg;
      hint.classList.toggle('bad', !!bad);
      setTimeout(function () { hint.classList.remove('bad'); paintHint(); }, 4000);
    }

    // ---------- 路径栏补全 ----------
    // 边打字边给候选：列的是"当前输入目录"的子项，前缀匹配，Tab 或点击补全。
    // 不猜绝对路径的剩余部分——文件系统的目录列表就是最准的候选来源。

    var tipCache = Object.create(null);
    var tipList = [];
    var tipOn = -1;
    var tipMuted = false;
    var tipTimer = 0;

    function hideTips() {
      tips.hidden = true;
      tips.textContent = '';
      tipList = [];
      tipOn = -1;
    }

    function listFor(dir) {
      var k = dir.toLowerCase();
      if (!tipCache[k]) {
        tipCache[k] = adapter.list(dir, { mode: 'both' }).then(function (d) {
          return d.entries || [];
        }, function () { return []; });
      }
      return tipCache[k];
    }

    function splitInput(v) {
      var i = Math.max(v.lastIndexOf('\\'), v.lastIndexOf('/'));
      if (i < 0) return { dir: '', frag: v };
      return { dir: v.slice(0, i + 1), frag: v.slice(i + 1) };
    }

    function sepOf(p) { return p.indexOf('\\') >= 0 ? '\\' : '/'; }

    function paintTips(entries, frag, typed) {
      var f = frag.toLowerCase();
      var hits = entries.filter(function (e) { return !f || e.name.toLowerCase().indexOf(f) === 0; });
      hits.sort(function (a, b) {
        if (!!a.dir !== !!b.dir) return a.dir ? -1 : 1;
        return a.name.localeCompare(b.name);
      });
      hits = hits.slice(0, 8);
      tips.textContent = '';
      if (!hits.length || pathIn.value !== typed) { hideTips(); return; }
      tipList = hits;
      tipOn = -1;
      hits.forEach(function (e, i) {
        var b = el('button', 'us-ex-tip');
        b.type = 'button';
        b.innerHTML = iconHtml(e.name, e.dir, false);
        b.appendChild(el('span', 'nm', e.name));
        // mousedown 先拦一下，否则输入框先失焦，候选框被点空。
        b.addEventListener('mousedown', function (ev) { ev.preventDefault(); });
        b.addEventListener('click', function () { pickTip(i); });
        tips.appendChild(b);
      });
      tips.hidden = false;
    }

    function updateTips() {
      if (tipMuted) return hideTips();
      var v = pathIn.value;
      var sp = splitInput(v);
      if (!sp.dir) { hideTips(); return; }
      listFor(sp.dir).then(function (entries) {
        if (tipMuted || pathIn.value !== v) return;
        paintTips(entries, sp.frag, v);
      });
    }

    function paintTipOn() {
      Array.prototype.forEach.call(tips.children, function (b, i) {
        b.classList.toggle('on', i === tipOn);
      });
    }

    function pickTip(i) {
      var e = tipList[i];
      if (!e) return;
      var full = e.path + (e.dir ? (/[\\/]$/.test(e.path) ? '' : sepOf(e.path)) : '');
      pathIn.value = full;
      hideTips();
      if (e.dir) {
        navigate(full).then(function () { tipMuted = false; pathIn.focus(); updateTips(); });
      } else {
        navigate(dirOf(full)).then(function () {
          var n = node(e.path);
          if (!n.entry) return;
          S.sel = [e.path];
          render();
          if (opts.onSelect) opts.onSelect(S.sel.slice(), n.entry);
        });
      }
    }

    // ---------- 事件 ----------

    tree.addEventListener('click', function (ev) {
      var r = ev.target.closest('.us-ex-row');
      if (!r || r.classList.contains('editing')) return;
      var path = r.dataset.path;
      // 三角是个 SVG，点中的是里面的 path，不是 span 本身；用 closest 兜住，
      // 整个三角区（含留白）都算展开/收起。
      if (r.dataset.dir === '1' && ev.target.closest('.us-ex-arrow')) {
        toggleDir(path);
        return;
      }
      select(path, ev);
    });

    tree.addEventListener('dblclick', function (ev) {
      var r = ev.target.closest('.us-ex-row');
      if (!r) return;
      open(r.dataset.path);
    });

    tree.addEventListener('contextmenu', function (ev) {
      ev.preventDefault();
      var r = ev.target.closest('.us-ex-row');
      if (r) select(r.dataset.path, null);
      openMenu(ev.clientX, ev.clientY, r ? r.dataset.path : '');
    });

    if (more) more.addEventListener('click', function (ev) {
      ev.stopPropagation();
      var box = host.getBoundingClientRect();
      openMenu(box.left + 8, box.top + 32, S.sel.length === 1 ? S.sel[0] : '');
    });

    document.addEventListener('click', function (ev) {
      if (!menu.hidden && !menu.contains(ev.target)) menu.hidden = true;
      if (!tips.hidden && !pathWrap.contains(ev.target)) hideTips();
    });

    host.addEventListener('keydown', function (ev) {
      if (S.edit) return;
      var rows = visibleRows();
      if (!rows.length) return;
      var i = rows.findIndex(function (x) { return S.sel.indexOf(x.entry.path) >= 0; });
      if (ev.key === 'ArrowDown') {
        ev.preventDefault();
        select(rows[Math.min(i + 1, rows.length - 1)].entry.path, null);
      } else if (ev.key === 'ArrowUp') {
        ev.preventDefault();
        select(rows[Math.max(i - 1, 0)].entry.path, null);
      } else if (ev.key === 'Enter' && i >= 0) {
        ev.preventDefault();
        open(rows[i].entry.path);
      } else if (ev.key === 'ArrowRight' && i >= 0) {
        var n = node(rows[i].entry.path);
        if (n.entry.dir && !n.open) toggleDir(n.entry.path);
      } else if (ev.key === 'ArrowLeft' && i >= 0) {
        var m = node(rows[i].entry.path);
        if (m.entry.dir && m.open) toggleDir(m.entry.path);
      } else if (ev.key === 'F2' && i >= 0 && S.opts.writable) {
        ev.preventDefault();
        startEdit('rename', dirOf(rows[i].entry.path), rows[i].entry.path);
      } else if (ev.key === 'Delete' && S.sel.length && S.opts.writable) {
        ev.preventDefault();
        removeSelection(S.sel.slice());
      }
    });

    up.addEventListener('click', function () {
      hideTips();
      if (S.parent) navigate(S.parent);
    });
    home.addEventListener('click', function () {
      hideTips();
      var t = homeTarget();
      if (S.pickTree) return loadPick(t);
      return navigate(t);
    });
    refresh.addEventListener('click', function () {
      hideTips();
      tipCache = Object.create(null);
      // 刷新不是换目录：当前选中项还在这个目录里就该留着，
      // 否则路径栏会退回上一次双击的目录，看着像被"跳回"了。
      var keep = S.sel.slice();
      // 刷新不该动视口：记下当前滚动位置，重新加载后放回去。
      var viewTop = tree.scrollTop;
      var job;
      if (S.pickTree) {
        if (S.cur) {
          var n = node(S.cur);
          n.loaded = false;
          n.loading = false;
        }
        job = loadPick(S.cur);
      } else {
        job = reloadDir(S.cur);
      }
      return Promise.resolve(job).then(function () {
        var still = keep.filter(function (p) { var x = node(p); return x && x.entry; });
        S.sel = still;
        S.anchor = still.length ? still[still.length - 1] : null;
        paintSelection();
        tree.scrollTop = viewTop;
      });
    });
    if (remote) remote.addEventListener('click', function () {
      hideTips();
      if (opts.onRemote) opts.onRemote();
    });
    go.addEventListener('mousedown', function (ev) {
      // 点「转到」时别让路径栏先失焦：失焦会把手打的路径撤回，转到就转了个旧地址。
      ev.preventDefault();
    });
    go.addEventListener('click', function () {
      hideTips();
      navigate(pathIn.value.trim());
    });

    pathIn.addEventListener('focus', function () {
      pathIn.select();
      tipMuted = false;
      updateTips();
    });
    pathIn.addEventListener('blur', function () {
      setTimeout(function () {
        hideTips();
        // 手打了一串路径却没回车、也没点「转到」就离开了：这串字没生效，
        // 路径栏要退回实际焦点，不能摆着一个"看着像地址"的假路径。
        if (!S.destroyed && document.activeElement !== pathIn) syncAddress();
      }, 120);
    });
    pathIn.addEventListener('input', function () {
      tipMuted = false;
      clearTimeout(tipTimer);
      tipTimer = setTimeout(updateTips, 80);
    });
    pathIn.addEventListener('keydown', function (ev) {
      if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
        if (!tipList.length) return;
        ev.preventDefault();
        tipOn = ev.key === 'ArrowDown'
          ? (tipOn + 1) % tipList.length
          : (tipOn <= 0 ? tipList.length - 1 : tipOn - 1);
        paintTipOn();
        return;
      }
      if (ev.key === 'Tab') {
        if (!tipList.length) return;
        ev.preventDefault();
        pickTip(tipOn >= 0 ? tipOn : 0);
        return;
      }
      if (ev.key === 'Enter') {
        ev.preventDefault();
        if (tipOn >= 0) { pickTip(tipOn); return; }
        hideTips();
        navigate(pathIn.value.trim());
        return;
      }
      if (ev.key === 'Escape') {
        ev.preventDefault();
        tipMuted = true;
        hideTips();
        // Esc 只撤回手打的那串字：路径栏回到"当前焦点"，与单击选中一致。
        pathIn.value = S.sel.length ? S.sel[S.sel.length - 1] : (S.cur || '');
        ev.stopPropagation();
        return;
      }
      ev.stopPropagation();
    });

    if (cancel) cancel.addEventListener('click', function () {
      if (opts.onCancel) opts.onCancel();
    });

    ok.addEventListener('click', function () {
      var paths = S.sel.slice();
      // 没选中任何一项时：只选文件夹、或「文件或目录」模式都取当前所在目录。
      if (!paths.length && S.opts.select !== 'file' && S.cur) paths = [S.cur];
      if (!paths.length) return;
      var entries = paths.map(function (p) { return node(p).entry; });
      if (opts.accept) {
        var bad = null;
        entries.forEach(function (e) {
          var v = opts.accept(e);
          if (v && v.ok === false && !bad) bad = v.msg || T('explorer.reject', '这一项不能选');
        });
        if (bad) { say(bad, true); return; }
      }
      if (opts.onPick) opts.onPick(entries);
    });

    // ---------- 对外 ----------

    var start = opts.start || opts.home || opts.root || '';
    if (opts.root && start === '') start = opts.root;
    var first = load(start);
    // 重挂（例如只换了扩展名过滤）时把原来的滚动位置放回去：
    // 人还站在原地，界面不该自己滑到别处。
    if (opts.scrollTop) {
      Promise.resolve(first).then(function () {
        if (!S.destroyed) tree.scrollTop = opts.scrollTop;
      });
    }
    // 打开就能用方向键走树：焦点先给面板本身，别停在页面别处。
    setTimeout(function () {
      try { host.focus({ preventScroll: true }); } catch (_) { /* 老浏览器忽略 */ }
    }, 0);

    return {
      reload: function () { return load(S.cur || start); },
      // 当前所在目录：换过滤条件这类"重挂"要回到这里，而不是回到起点。
      path: function () { return S.cur; },
      // 当前滚动位置：重挂前后要接上，否则树会滑回目录所在的那一段。
      view: function () { return tree.scrollTop; },
      // 重挂之后把还在列表里的旧选中项捡回来：只换过滤条件，选择不该被抹掉。
      reselect: function (paths) {
        var keep = (paths || []).filter(function (p) { var n = node(p); return n && n.entry; });
        S.sel = keep;
        S.anchor = keep.length ? keep[keep.length - 1] : null;
        paintSelection();
        paintHint();
        // 重挂后树是逐级展开的：选中项可能在视口外，带进来看一眼。
        if (keep.length) {
          var r = tree.querySelector('[data-path="' + cssEsc(keep[keep.length - 1]) + '"]');
          if (r) r.scrollIntoView({ block: 'nearest' });
        }
        return keep.length;
      },
      navigate: navigate,
      selection: function () { return S.sel.map(function (p) { return node(p).entry; }); },
      setWritable: function (v) { S.opts.writable = !!v; },
      destroy: function () {
        S.destroyed = true;
        host.innerHTML = '';
        host.classList.remove('us-ex');
      }
    };
  }

  window.USExplorer = { mount: mount, platformAdapter: platformAdapter };
})();