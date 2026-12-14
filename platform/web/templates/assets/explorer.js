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
          if (!r.ok) throw new Error((d && (d.message || d.error || d.code)) || ('HTTP ' + r.status));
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
      destroyed: false
    };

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
    var up = el('button', 'us-ex-ico');
    up.type = 'button';
    up.textContent = '↑';
    up.title = T('explorer.up', '上一级');
    var pathIn = el('input', 'us-ex-path mono');
    pathIn.spellcheck = false;
    pathIn.autocomplete = 'off';
    var go = el('button', 'us-ex-go');
    go.type = 'button';
    go.textContent = T('explorer.go', '转到');
    bar.appendChild(up);
    bar.appendChild(pathIn);
    bar.appendChild(go);

    var rootsBox = el('div', 'us-ex-roots');
    var tree = el('div', 'us-ex-tree');
    var foot = el('div', 'us-ex-foot');
    var hint = el('span', 'us-ex-hint');
    foot.appendChild(hint);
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
      return adapter.list(path || '', { mode: S.opts.mode === 'pick' && S.opts.select === 'dir' ? 'dir' : 'both' })
        .then(function (d) {
          if (S.destroyed) return d;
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
          tree.appendChild(el('div', 'us-ex-warn', String(e.message || e)));
          if (opts.onError) opts.onError(String(e.message || e));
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
          n.err = String(e.message || e);
          render();
        });
    }

    // ---------- 渲染 ----------

    function visibleRows() {
      var out = [];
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

    function render() {
      tree.textContent = '';
      rootsBox.textContent = '';
      rootsBox.hidden = !(!S.opts.root && S.roots.length);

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
      return String(s).replace(/"/g, '\\"');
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
      r.style.paddingLeft = (6 + depth * 14) + 'px';
      if (S.sel.indexOf(e.path) >= 0) r.classList.add('on');

      var arrow = el('span', 'us-ex-arrow', e.dir ? (n.open ? '▾' : '▸') : '');
      var ico = el('span', 'us-ex-ic', iconOf(e));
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
      if (n.err) r.appendChild(el('span', 'us-ex-err', n.err));
      return r;
    }

    function editRow(dirPath, depth) {
      var r = el('div', 'us-ex-row editing');
      r.style.paddingLeft = (6 + depth * 14) + 'px';
      r.appendChild(el('span', 'us-ex-arrow', ''));
      r.appendChild(el('span', 'us-ex-ic', S.edit.kind === 'mkdir' ? '▸' : '·'));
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
          return reloadDir(parent).then(function () {
            if (opts.onChange) opts.onChange();
          });
        }).catch(function (err) {
          S.edit = null;
          render();
          say(String(err.message || err), true);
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

    function paintHint() {
      var cur = node(S.cur).entry;
      if (S.sel.length) {
        hint.textContent = T('explorer.selected', '已选') + ' ' + S.sel.length +
          (S.sel.length === 1 ? ' · ' + baseName(S.sel[0]) : '');
      } else {
        hint.textContent = cur ? (S.sel.length === 0 && S.pickMode && S.opts.select === 'dir'
          ? T('explorer.hint.dir', '未选时取当前目录')
          : T('explorer.hint.none', '未选择')) : '';
      }
      if (ok) ok.disabled = S.pickMode && !S.sel.length && !(S.opts.select === 'dir' && S.cur);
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
      render();
      if (opts.onSelect) opts.onSelect(S.sel.slice(), entry);
    }

    // ---------- 打开 / 展开 ----------

    function open(path) {
      var n = node(path);
      if (!n.entry) return;
      if (n.entry.dir) {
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
        say(String(e.message || e), true);
      });
    }

    function say(msg, bad) {
      hint.textContent = msg;
      hint.classList.toggle('bad', !!bad);
      setTimeout(function () { hint.classList.remove('bad'); paintHint(); }, 4000);
    }

    // ---------- 事件 ----------

    tree.addEventListener('click', function (ev) {
      var r = ev.target.closest('.us-ex-row');
      if (!r || r.classList.contains('editing')) return;
      var path = r.dataset.path;
      if (ev.target.classList.contains('us-ex-arrow') && r.dataset.dir === '1') {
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
      if (S.parent) navigate(S.parent);
    });
    go.addEventListener('click', function () { navigate(pathIn.value.trim()); });
    pathIn.addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter') { ev.preventDefault(); navigate(pathIn.value.trim()); }
      if (ev.key === 'Escape') { ev.preventDefault(); paintHint(); }
      ev.stopPropagation();
    });

    ok.addEventListener('click', function () {
      var paths = S.sel.slice();
      if (!paths.length && S.opts.select === 'dir' && S.cur) paths = [S.cur];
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

    var start = opts.start || opts.root || '';
    if (opts.root && start === '') start = opts.root;
    load(start);

    return {
      reload: function () { return load(S.cur || start); },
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