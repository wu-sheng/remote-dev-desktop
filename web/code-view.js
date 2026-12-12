// The code view page (/code-view/{id}): a lazy file tree, colored source with line numbers,
// and links to a file and line (?file=<path>&line=<n>). Everything from the server is shown
// with textContent or as text nodes; nothing is parsed as markup.
(function () {
  "use strict";
  var m = location.pathname.match(/^\/code-view\/([a-z2-7]{16})$/);
  if (!m) return;
  var id = m[1], api = "/desk-api/code-view/roots/" + id;
  var RECENT = "desk.codeRecent", WRAP = "desk.codeWrap", LAYOUT = "desk.codeChangesLayout";
  var baseTitle = document.title.replace(/^Code · /, "");
  function $(x) { return document.getElementById(x); }
  var tree = $("tree"), code = $("code"), msg = $("msg"), head = $("fileHead"), scroller = $("scroller");
  var narrow = matchMedia("(max-width:760px)");
  var info = null, cur = "", sel = 0, nodes = Object.create(null), seq = 0;

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  // ---- links -------------------------------------------------------------------------
  function escPath(p) { return p.split("/").map(encodeURIComponent).join("/"); }
  function href(file, line) {
    var q = [];
    if (file) q.push("file=" + escPath(file));
    if (file && line) q.push("line=" + line);
    return "/code-view/" + id + (q.length ? "?" + q.join("&") : "");
  }
  function wanted() {
    var p = new URLSearchParams(location.search), f = (p.get("file") || "").replace(/^\/+|\/+$/g, "");
    var anchor = /^#L([1-9][0-9]*)$/.exec(location.hash);
    var n = parseInt(p.get("line") || (anchor && anchor[1]), 10);
    return { file: f, line: n > 0 ? n : 0 };
  }
  function join(dir, name) { return dir ? dir + "/" + name : name; }
  function base(p) { return p.slice(p.lastIndexOf("/") + 1); }
  function parent(p) { var i = p.lastIndexOf("/"); return i < 0 ? "" : p.slice(0, i); }
  // A plain left click stays on this page; others (new tab, new window) keep the link's default.
  function plainClick(e) { return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey; }

  // In the desktop's code panel (an iframe the desktop marks data-code-panel) this page moves
  // between files in its one history entry, so the browser's Back closes the panel.
  var panelHost = null;
  try {
    var fe = window.frameElement;
    if (fe && fe.hasAttribute("data-code-panel") && window.parent.location.pathname === "/desktop") panelHost = window.parent;
  } catch (e) {}
  function go(url) {
    if (panelHost) history.replaceState(null, "", url);
    else history.pushState(null, "", url);
  }

  function get(url) {
    return fetch(url, { credentials: "same-origin", cache: "no-store" }).then(function (r) {
      if (r.status === 401) {
        location.replace("/login?next=" + encodeURIComponent(location.pathname + location.search));
        throw new Error("Signed out");
      }
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (r.ok) return j;
        var e = new Error(j.error || "HTTP " + r.status);
        e.status = r.status; e.state = j.state;
        throw e;
      });
    });
  }

  // Remember what is shown in this browser's recent code (the desktop's File Workspaces Recent):
  // one entry per root and file (file "" for the root at no file), at the line last shown, the
  // newest first; no root-only entry once the root has files; at most RECENT_PER_ROOT entries
  // per root and RECENT_MAX in all. The desktop keeps the list by the same rules
  // (desktop-workspaces.js, addRecent; testdata/ checks they agree). Pages from before kept one
  // entry per root, and other pages on this site can write the storage: entries are checked.
  var RECENT_MAX = 30, RECENT_PER_ROOT = 5, ROOT_ID = /^[a-z2-7]{16}$/;
  function recentEntry(x) {
    if (!x || typeof x !== "object" || typeof x.id !== "string" || !ROOT_ID.test(x.id)) return null;
    var file = typeof x.file === "string" ? x.file.replace(/^\/+|\/+$/g, "") : "", at = +x.at;
    if (file.length > 4096) return null;
    return { id: x.id, name: typeof x.name === "string" && x.name ? x.name : x.id,
      branch: typeof x.branch === "string" ? x.branch : "", file: file,
      line: file && x.line > 0 ? Math.floor(x.line) : 0, at: at > 0 && at < 8.64e15 ? at : 0 };
  }
  function cleanRecent(list) {
    var all = [], hasFiles = {}, seen = {}, per = {}, out = [];
    list.forEach(function (x, i) { var e = recentEntry(x); if (e) all.push({ e: e, i: i }); });
    all.sort(function (a, b) { return b.e.at - a.e.at || a.i - b.i; });
    all.forEach(function (p) { if (p.e.file) hasFiles[p.e.id] = true; });
    all.forEach(function (p) {
      var e = p.e, key = e.id + "\n" + e.file, n = per[e.id] || 0;
      if (seen[key] || (!e.file && hasFiles[e.id]) || n >= RECENT_PER_ROOT || out.length >= RECENT_MAX) return;
      seen[key] = true;
      per[e.id] = n + 1;
      out.push(e);
    });
    return out;
  }
  function remember() {
    if (!info) return;
    try {
      var list = JSON.parse(localStorage.getItem(RECENT) || "[]");
      if (!Array.isArray(list)) list = [];
      var e = recentEntry({ id: id, name: info.name, branch: info.branch || "", file: cur, line: cur ? sel : 0, at: Date.now() });
      list = [e].concat(list.filter(function (y) { return !(y && y.id === e.id && (y.file || "") === e.file); }));
      localStorage.setItem(RECENT, JSON.stringify(cleanRecent(list)));
    } catch (err) {}
  }

  function setTitle() {
    document.title = (cur ? base(cur) + " · " : "") + (info ? info.name + " · " : "") + "Code · " + baseTitle;
  }

  // ---- tree ----------------------------------------------------------------------------
  // nodes maps a directory path ("" for the root) to {li, ul, loaded, open}.
  function loadDir(path) {
    var n = nodes[path];
    if (n.loaded) return n.loaded;
    n.loaded = get(api + "/tree?path=" + encodeURIComponent(path)).then(function (d) {
      n.ul.textContent = "";
      d.entries.forEach(function (e) { n.ul.appendChild(entry(path, e)); });
      if (!d.entries.length) n.ul.appendChild(el("li", "more", "(empty)"));
      if (d.truncated) n.ul.appendChild(el("li", "more", "… more entries not listed"));
      markCurrent();
    }, function (err) {
      n.loaded = null;
      n.ul.textContent = "";
      n.ul.appendChild(el("li", "more", err.message));
      throw err;
    });
    return n.loaded;
  }

  function entry(dir, e) {
    var li = el("li"), path = join(dir, e.name);
    var isDir = e.type === "dir" || (e.type === "link" && e.target === "dir");
    var isFile = e.type === "file" || (e.type === "link" && e.target === "file");
    if (!isDir && !isFile) {
      var off = el("span", "off");
      off.appendChild(el("span", "caret", ""));
      off.appendChild(el("span", "ico"));
      off.appendChild(document.createTextNode(e.name));
      off.title = e.type === "link" ? (e.target === "outside" ? "Link to outside this root: not shown" : "Broken link") :
        "Special file (FIFO, socket or device): not read";
      li.appendChild(off);
      return li;
    }
    var a = el("a", isDir ? "dir" : "file");
    a.href = href(path, 0);
    a.setAttribute("data-path", path);
    a.appendChild(el("span", "caret", isDir ? "▸" : ""));
    a.appendChild(el("span", "ico"));
    a.appendChild(document.createTextNode(e.name));
    if (e.type === "link") a.appendChild(el("span", "lnk", "→"));
    a.title = path + (isFile && e.size != null ? " · " + size(e.size) : "");
    li.appendChild(a);
    if (isDir) {
      var ul = el("ul");
      ul.hidden = true;
      li.appendChild(ul);
      nodes[path] = { li: li, ul: ul, loaded: null, open: false };
      a.addEventListener("click", function (ev) {
        if (!plainClick(ev)) return;
        ev.preventDefault();
        toggle(path);
      });
    } else {
      a.addEventListener("click", function (ev) {
        if (!plainClick(ev)) return;
        ev.preventDefault();
        go(href(path, 0));
        openFile(path, 0);
      });
    }
    return li;
  }

  function toggle(path, open) {
    var n = nodes[path];
    if (!n) return Promise.resolve();
    n.open = open == null ? !n.open : open;
    n.ul.hidden = !n.open;
    if (n.li) n.li.classList.toggle("open", n.open);
    return n.open ? loadDir(path) : Promise.resolve();
  }

  // Open every directory down to path, loading each on the way.
  function reveal(path) {
    var parts = path ? path.split("/") : [], p = loadDir(""), acc = "";
    parts.forEach(function (part) {
      acc = join(acc, part);
      var d = acc;
      p = p.then(function () { if (nodes[d]) return toggle(d, true); });
    });
    return p;
  }

  function markCurrent() {
    Array.prototype.forEach.call(tree.querySelectorAll("a.cur"), function (a) { a.classList.remove("cur"); });
    if (!cur) return;
    var a = tree.querySelector('a[data-path="' + CSS.escape(cur) + '"]');
    if (a) a.classList.add("cur");
  }

  // ---- file view -------------------------------------------------------------------------
  function size(n) {
    if (n >= 1048576) return (n / 1048576).toFixed(1) + " MB";
    if (n >= 1024) return (n / 1024).toFixed(n >= 10240 ? 0 : 1) + " KB";
    return n + " B";
  }

  function crumbs(path) {
    var c = $("crumbs");
    c.textContent = "";
    if (!path) return;
    var dir = parent(path);
    // The container is right-to-left so a long path keeps its end; this mark keeps the text in order.
    c.appendChild(document.createTextNode("\u200e" + (dir ? dir + "/" : "")));
    c.appendChild(el("b", null, base(path)));
  }

  function showMessage(text, isErr) {
    msg.textContent = text || "";
    msg.classList.toggle("err", !!isErr);
  }

  function openFile(path, line) {
    var mine = ++seq;
    showFileView();
    cur = path; sel = line || 0;
    crumbs(path); setTitle(); markCurrent();
    if (narrow.matches) document.body.classList.toggle("files", !path); // the files drawer, on small screens
    if (!path) { clearFile(); showMessage("Pick a file on the left."); remember(); return; }
    showMessage("Loading…");
    return reveal(parent(path)).catch(function () {}).then(function () {
      markCurrent();
      return get(api + "/file?path=" + encodeURIComponent(path));
    }).then(function (f) {
      if (mine !== seq) return;
      renderFile(f);
      remember();
    }, function (err) {
      if (mine !== seq) return;
      clearFile();
      if (err.status === 400 && /directory/.test(err.message)) { // a directory link: open it in the tree
        if (narrow.matches) document.body.classList.add("files");
        reveal(path).catch(function () {});
        showMessage("Pick a file in " + path + ".");
        remember();
        return;
      }
      showMessage(err.message, true);
    });
  }

  function clearFile() { code.textContent = ""; head.textContent = ""; }

  function renderFile(f) {
    clearFile();
    showMessage("");
    var h = [f.lang || "Plain text", f.lines + (f.lines === 1 ? " line" : " lines"), size(f.size)];
    head.appendChild(el("b", null, f.path));
    h.forEach(function (x) { head.appendChild(el("span", null, x)); });
    if (f.truncated) head.appendChild(el("span", "warn", "Showing the first " + size(f.text.length) + " only"));
    if (f.plain) head.appendChild(el("span", "warn", "No colors: " + f.plain));
    if (f.binary) { showMessage("Binary file: not shown."); return; }
    if (!f.text) { showMessage("Empty file."); return; }
    code.appendChild(rows(f.text, f.tokens || [], f.kinds || []));
    select(sel, true);
  }

  // One table row per line: a line number link, then the line's text, colored by the
  // server's token ranges ([start, length, kind] in UTF-16 units) as text nodes in spans.
  function rows(text, tok, kinds) {
    var body = document.createElement("tbody"), pos = 0, t = 0, n = 0, len = text.length;
    for (;;) {
      var nl = text.indexOf("\n", pos), le = nl < 0 ? len : nl, show = le;
      if (show > pos && text.charCodeAt(show - 1) === 13) show--; // CRLF: leave the CR out
      n++;
      var tr = document.createElement("tr"), tn = document.createElement("td"), tc = document.createElement("td");
      tr.id = "L" + n;
      tn.className = "n"; tc.className = "c";
      var a = document.createElement("a");
      a.href = href(cur, n);
      a.setAttribute("data-n", String(n));
      a.setAttribute("aria-label", "Line " + n);
      tn.appendChild(a);
      var at = pos;
      while (t < tok.length && tok[t] < show) {
        var ts = tok[t], te = ts + tok[t + 1];
        if (te <= at) { t += 3; continue; }
        var s = Math.max(ts, at), e = Math.min(te, show);
        if (s > at) tc.appendChild(document.createTextNode(text.slice(at, s)));
        var span = document.createElement("span");
        span.className = "t-" + (kinds[tok[t + 2]] || "x");
        span.textContent = text.slice(s, e);
        tc.appendChild(span);
        at = e;
        if (te > show) break; // the token goes on to the next line
        t += 3;
      }
      if (at < show) tc.appendChild(document.createTextNode(text.slice(at, show)));
      tr.appendChild(tn); tr.appendChild(tc); body.appendChild(tr);
      if (nl < 0) break;
      pos = nl + 1;
      if (pos === len) break;
    }
    return body;
  }

  function select(line, scroll) {
    var old = code.querySelector("tr.sel");
    if (old) old.classList.remove("sel");
    sel = line || 0;
    if (!sel) { if (scroll) scroller.scrollTop = 0; return; }
    var tr = $("L" + sel);
    if (!tr) return;
    tr.classList.add("sel");
    if (scroll) tr.scrollIntoView({ block: "center" });
  }

  code.addEventListener("click", function (e) {
    var a = e.target.closest && e.target.closest("td.n a");
    if (!a || !plainClick(e)) return;
    e.preventDefault();
    var n = parseInt(a.getAttribute("data-n"), 10);
    if (n === sel) n = 0; // a second click clears the selection
    select(n, false);
    history.replaceState(null, "", href(cur, n));
    remember();
  });

  // ---- header controls -----------------------------------------------------------------
  $("filesBtn").addEventListener("click", function () {
    var c = narrow.matches ? "files" : "nofiles", on = document.body.classList.toggle(c);
    this.setAttribute("aria-expanded", String(narrow.matches ? on : !on));
  });
  function setWrap(on) {
    code.classList.toggle("wrap", on);
    $("wrapBtn").setAttribute("aria-pressed", String(on));
  }
  $("wrapBtn").addEventListener("click", function () {
    var on = !code.classList.contains("wrap");
    setWrap(on);
    try { localStorage.setItem(WRAP, on ? "1" : ""); } catch (e) {}
  });
  try { setWrap(localStorage.getItem(WRAP) === "1"); } catch (e) {}
  $("copyBtn").addEventListener("click", function () {
    var b = this, link = location.origin + href(cur, sel), label = b.querySelector(".wide");
    function done(ok) {
      b.title = ok ? "Copied: " + link : link;
      if (label) { label.textContent = ok ? "Copied" : "Copy failed"; setTimeout(function () { label.textContent = "Copy link"; }, 1500); }
    }
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(link).then(function () { done(true); }, function () { done(false); });
    else done(false);
  });
  $("rootName").addEventListener("click", function (e) {
    if (!plainClick(e)) return;
    e.preventDefault();
    go(href("", 0));
    openFile("", 0);
  });

  // The home button opens the desktop. In the desktop's code panel it, and Escape, close the
  // panel instead of loading a second desktop over the first; in any other frame on this site
  // it opens the desktop in a new tab, so the page around this one stays.
  var home = $("home");
  function closePanel() { panelHost.postMessage({ type: "desk-code-panel-close" }, location.origin); }
  if (panelHost) {
    home.title = "Close the code view";
    home.addEventListener("click", function (e) {
      if (!plainClick(e)) return;
      e.preventDefault();
      closePanel();
    });
    addEventListener("keydown", function (e) {
      if (e.key === "Escape" && !e.defaultPrevented) closePanel();
    });
  } else if (window.top !== window) {
    home.target = "_blank";
    home.rel = "noopener";
  }

  addEventListener("popstate", function () { var w = wanted(); if (w.file !== cur) openFile(w.file, w.line); else select(w.line, true); });

  // ---- Files / Changes, filename search, and the diff view -------------------------------
  // The side panel has two tabs: Files (the tree, or search results) and Changes (the working
  // tree's changes, or the commits compared with main). The search box filters file names:
  // across the whole tree in Files, within the changed files in Changes. Clicking a change
  // opens its read-only diff in the main pane; the file's current contents stay one click away.
  // Changes shows the files in their folders (Tree, the default) or as one list of paths (List);
  // the choice is kept in this browser.
  var sTabFiles = $("tabFiles"), sTabChanges = $("tabChanges"), sSearch = $("search"),
    sSearchClear = $("searchClear"), sScopes = $("scopes"), sScopeWork = $("scopeWork"),
    sScopeMain = $("scopeMain"), sFilesPane = $("filesPane"), sChangesPane = $("changesPane"),
    sResults = $("results"), sChanges = $("changes"), sDiff = $("diff"),
    sLayoutTree = $("layoutTree"), sLayoutList = $("layoutList");
  var mode = "files", scope = "worktree", searchTimer = 0, findSeq = 0, diffSeq = 0, changesSeq = 0;
  var changesCache = { worktree: null, main: null }, curChange = "";
  var layout = "tree";
  try { if (localStorage.getItem(LAYOUT) === "list") layout = "list"; } catch (e) {}
  // The folders closed in the tree, by scope, section and folder: kept while the page is open,
  // across rereads. While a filter is typed every folder with a match is open, and a folder
  // closed then is closed for that filter only, so clearing it brings the folders back as they
  // were.
  var closed = Object.create(null), filterClosed = Object.create(null), filterText = "";

  function showFileView() { document.body.classList.remove("diffing"); sDiff.hidden = true; curChange = ""; }
  function showDiffView() { document.body.classList.add("diffing"); sDiff.hidden = false; }

  function setMode(m) {
    mode = m;
    var files = m === "files";
    sTabFiles.setAttribute("aria-selected", String(files));
    sTabChanges.setAttribute("aria-selected", String(!files));
    sFilesPane.hidden = !files;
    sChangesPane.hidden = files;
    sScopes.hidden = files;
    sSearch.setAttribute("placeholder", files ? "Search files by name" : "Filter changed files");
    if (sSearch.value) { sSearch.value = ""; sSearchClear.hidden = true; }
    if (files) { applySearch(); } else { loadChanges(scope, true); }
  }

  sTabFiles.addEventListener("click", function () { if (mode !== "files") setMode("files"); });
  sTabChanges.addEventListener("click", function () { if (mode !== "changes") setMode("changes"); });
  tabKeys(sTabFiles, sTabChanges);
  tabKeys(sScopeWork, sScopeMain);
  function tabKeys(a, b) {
    [a, b].forEach(function (t) {
      t.addEventListener("keydown", function (e) {
        if (e.key === "ArrowRight" || e.key === "ArrowLeft") { e.preventDefault(); (t === a ? b : a).focus(); (t === a ? b : a).click(); }
      });
    });
  }

  function setScope(s) {
    if (scope === s && mode === "changes") return;
    scope = s;
    sScopeWork.setAttribute("aria-selected", String(s === "worktree"));
    sScopeMain.setAttribute("aria-selected", String(s === "main"));
    loadChanges(scope, true);
  }
  sScopeWork.addEventListener("click", function () { setScope("worktree"); });
  sScopeMain.addEventListener("click", function () { setScope("main"); });

  sSearch.addEventListener("input", function () {
    sSearchClear.hidden = !sSearch.value;
    clearTimeout(searchTimer);
    searchTimer = setTimeout(applySearch, 130);
  });
  sSearch.addEventListener("keydown", function (e) {
    if (e.key === "Escape" && sSearch.value) { e.stopPropagation(); sSearch.value = ""; sSearchClear.hidden = true; applySearch(); return; }
    if (e.key === "Enter") {
      e.preventDefault();
      var first = mode === "files" ? sResults.querySelector("a") :
        Array.prototype.filter.call(sChanges.querySelectorAll(".centry"), function (x) { return x.getClientRects().length > 0; })[0];
      if (first) first.click();
    }
  });
  sSearchClear.addEventListener("click", function () { sSearch.value = ""; sSearchClear.hidden = true; applySearch(); sSearch.focus(); });

  function applySearch() {
    var q = (sSearch.value || "").trim();
    if (mode === "files") {
      if (!q) { sResults.hidden = true; tree.hidden = false; sResults.textContent = ""; return; }
      runFind(q);
    } else {
      renderChanges(changesCache[scope], q);
    }
  }

  // Files search: the server ranks file names across the whole tree (Git-tracked and untracked
  // when the root is a Git tree, every file otherwise). Results replace the tree until cleared.
  function runFind(q) {
    var mine = ++findSeq;
    tree.hidden = true;
    sResults.hidden = false;
    sResults.textContent = "";
    sResults.appendChild(el("div", "more", "Searching…"));
    get(api + "/find?scope=all&q=" + encodeURIComponent(q)).then(function (v) {
      if (mine !== findSeq) return;
      renderResults(v);
    }, function () {
      if (mine !== findSeq) return;
      sResults.textContent = "";
      sResults.appendChild(el("div", "more", "Search failed."));
    });
  }
  function renderResults(v) {
    sResults.textContent = "";
    if (!v.results.length) { sResults.appendChild(el("div", "more", "No files match.")); return; }
    v.results.forEach(function (x) {
      var a = el("a", "rfile");
      a.href = href(x.path, 0);
      a.setAttribute("data-path", x.path);
      a.appendChild(el("b", null, x.name));
      if (x.dir) a.appendChild(el("small", null, x.dir));
      a.addEventListener("click", function (ev) {
        if (!plainClick(ev)) return;
        ev.preventDefault();
        go(href(x.path, 0));
        openFile(x.path, 0);
      });
      sResults.appendChild(a);
    });
    if (v.truncated || v.total > v.results.length) sResults.appendChild(el("div", "more", "Showing the first " + v.results.length + "."));
  }

  // Changes: fetch a scope's list (agents edit the worktree while it stays open, so entering
  // the tab or switching scope refetches), then filter it in place as the user types.
  function loadChanges(sc, force) {
    var mine = ++changesSeq;
    if (!force && changesCache[sc]) { renderChanges(changesCache[sc], (sSearch.value || "").trim()); return; }
    sChanges.textContent = "";
    sChanges.appendChild(el("div", "cstate", "Loading changes…"));
    get(api + "/changes?scope=" + sc).then(function (v) {
      if (mine !== changesSeq) return;
      changesCache[sc] = v;
      renderChanges(v, (sSearch.value || "").trim());
    }, function () {
      if (mine !== changesSeq) return;
      sChanges.textContent = "";
      sChanges.appendChild(el("div", "cstate", "Could not load changes."));
    });
  }

  function changeStateText(v) {
    switch (v.state) {
      case "no-git": return "This root is not a Git working tree.";
      case "clean": return v.scope === "main" ? "No commits ahead of main." : "No uncommitted changes.";
      case "same-tree": return (v.ahead ? v.ahead + " commit" + (v.ahead === 1 ? "" : "s") + " ahead of main, but no file differences." : "No file differences from main.");
      case "unborn": return "This branch has no commits yet.";
      case "no-main": return "No local main branch to compare with (looked for main, then origin/main).";
      case "no-base": return "No common history with main to compare.";
    }
    return "";
  }

  function setLayout(l) {
    layout = l;
    sLayoutTree.setAttribute("aria-pressed", String(l === "tree"));
    sLayoutList.setAttribute("aria-pressed", String(l === "list"));
    try { localStorage.setItem(LAYOUT, l); } catch (e) {}
    renderChanges(changesCache[scope], (sSearch.value || "").trim());
  }
  sLayoutTree.addEventListener("click", function () { if (layout !== "tree") setLayout("tree"); });
  sLayoutList.addEventListener("click", function () { if (layout !== "list") setLayout("list"); });
  sLayoutTree.setAttribute("aria-pressed", String(layout === "tree"));
  sLayoutList.setAttribute("aria-pressed", String(layout === "list"));

  function renderChanges(v, q) {
    sChanges.textContent = "";
    if (!v) return;
    var st = changeStateText(v);
    if (st) { sChanges.appendChild(el("div", "cstate", st)); return; }
    var ql = (q || "").toLowerCase();
    if (ql !== filterText) { filterText = ql; filterClosed = Object.create(null); }
    var list = v.changes.filter(function (c) {
      return !ql || c.path.toLowerCase().indexOf(ql) >= 0 || (c.orig && c.orig.toLowerCase().indexOf(ql) >= 0);
    });
    if (v.scope === "main" && v.base) {
      var h = el("div", "cgrouphead", "vs " + v.base + (v.ahead ? " · " + v.ahead + " commit" + (v.ahead === 1 ? "" : "s") + " ahead" : ""));
      sChanges.appendChild(h);
    }
    if (!list.length) { sChanges.appendChild(el("div", "cstate", v.changes.length ? "No changed files match." : "No changes.")); return; }
    if (v.scope === "worktree") {
      section("Staged", "staged", list.filter(function (c) { return c.staged; }), "staged");
      section("Unstaged", "unstaged", list.filter(function (c) { return c.unstaged && !c.untracked; }), "unstaged");
      section("Untracked", "untracked", list.filter(function (c) { return c.untracked; }), "unstaged");
    } else {
      section("", "main", list, "");
    }
    if (v.truncated) sChanges.appendChild(el("div", "cstate", "Some changed files are not listed (too many)."));
    // A section's changes, in folders or as a list. side is the diff each change opens.
    function section(title, name, items, side) {
      if (!items.length) return;
      if (title) sChanges.appendChild(el("div", "cgrouphead", title));
      var at = { scope: v.scope, section: name, side: side, shut: ql ? filterClosed : closed };
      if (layout === "list") {
        var box = el("div", "clist");
        items.forEach(function (c) { box.appendChild(changeEntry(c, at, false)); });
        sChanges.appendChild(box);
      } else {
        sChanges.appendChild(folderList(folders(items), at));
      }
    }
  }

  // A changed path as folder names and a file name: no empty parts, as Git never gives.
  function parts(p) { return p.split("/").filter(Boolean); }
  // The folders of a section's changes: each folder with its subfolders, its files and how
  // many changed files it holds in all.
  function folders(items) {
    var top = { path: "", dirs: Object.create(null), files: [], count: 0 };
    items.forEach(function (c) {
      var names = parts(c.path), n = top;
      for (var i = 0; i < names.length - 1; i++) {
        var d = n.dirs[names[i]];
        if (!d) d = n.dirs[names[i]] = { name: names[i], path: join(n.path, names[i]), dirs: Object.create(null), files: [], count: 0 };
        d.count++;
        n = d;
      }
      n.files.push(c);
    });
    return top;
  }
  function byName(a, b) { var x = a.toLowerCase(), y = b.toLowerCase(); return x < y ? -1 : x > y ? 1 : a < b ? -1 : a > b ? 1 : 0; }
  // One folder's list: its subfolders first, then its files, each by name. A folder holding one
  // folder and no file shows as one row with both names (src/pkg), as editors show them.
  function folderList(n, at) {
    var ul = el("ul", "ctree");
    Object.keys(n.dirs).sort(byName).forEach(function (k) {
      var d = n.dirs[k], label = d.name;
      for (var only = Object.keys(d.dirs); !d.files.length && only.length === 1; only = Object.keys(d.dirs)) {
        d = d.dirs[only[0]];
        label += "/" + d.name;
      }
      ul.appendChild(folderRow(d, label, at));
    });
    n.files.sort(function (a, b) { return byName(base(a.path), base(b.path)); }).forEach(function (c) {
      var li = el("li");
      li.appendChild(changeEntry(c, at, true));
      ul.appendChild(li);
    });
    return ul;
  }
  // A folder: a button that opens and closes it (Enter or Space from the keyboard), and its list.
  function folderRow(d, label, at) {
    var li = el("li", "cdir"), key = at.scope + "\n" + at.section + "\n" + d.path, kids = folderList(d, at);
    var b = el("button", "cfolder");
    b.type = "button";
    b.title = d.path + "/";
    b.setAttribute("aria-label", label + ", " + d.count + (d.count === 1 ? " changed file" : " changed files"));
    b.appendChild(el("span", "caret", "▸"));
    b.appendChild(el("span", "ico"));
    b.appendChild(el("span", "cfname", label));
    b.appendChild(el("span", "ccount", String(d.count)));
    function show(open) {
      b.setAttribute("aria-expanded", String(open));
      kids.hidden = !open;
    }
    show(!at.shut[key]);
    b.addEventListener("click", function () {
      var open = b.getAttribute("aria-expanded") !== "true";
      if (open) delete at.shut[key];
      else at.shut[key] = true;
      show(open);
    });
    li.appendChild(b);
    li.appendChild(kids);
    return li;
  }

  function badgeClass(short) {
    var c = (short || "M")[0];
    return "cb-" + ("MADRCUT".indexOf(c) >= 0 ? c : "x");
  }
  // A change's row: in the tree its file name, with where a renamed file came from; in the list
  // its whole path. Either opens the change's diff in its scope and side.
  function changeEntry(c, at, inTree) {
    var key = at.scope + "\n" + at.side + "\n" + c.path;
    var b = el("button", "centry");
    b.type = "button";
    b.setAttribute("data-path", c.path);
    b.setAttribute("data-side", at.side);
    b.appendChild(el("span", "cbadge " + badgeClass(c.short), c.short || "M"));
    var p = el("span", "cpath"), names = parts(c.path), name = names[names.length - 1] || c.path;
    if (inTree) {
      p.appendChild(document.createTextNode(name));
      if (c.orig) {
        p.appendChild(document.createTextNode(" "));
        p.appendChild(el("small", "cren", "from " + (parent(c.orig) === parent(c.path) ? base(c.orig) : c.orig)));
      }
    } else {
      if (c.orig) p.appendChild(el("span", "cren", c.orig + " → "));
      var dir = names.slice(0, -1).join("/");
      if (dir) p.appendChild(el("span", "cdir", dir + "/"));
      p.appendChild(document.createTextNode(name));
    }
    b.appendChild(p);
    b.title = (c.status || "") + ": " + c.path + (c.orig ? " (from " + c.orig + ")" : "");
    if (key === curChange) { b.classList.add("cur"); b.setAttribute("aria-current", "true"); }
    b.addEventListener("click", function () {
      Array.prototype.forEach.call(sChanges.querySelectorAll(".centry.cur"), function (e) {
        e.classList.remove("cur");
        e.removeAttribute("aria-current");
      });
      b.classList.add("cur");
      b.setAttribute("aria-current", "true");
      curChange = key;
      if (narrow.matches) document.body.classList.remove("files");
      openDiff(at.scope, c, at.side);
    });
    return b;
  }

  // openDiff fetches and shows one change's read-only diff in the main pane.
  function openDiff(sc, c, side) {
    var mine = ++diffSeq;
    showDiffView();
    sDiff.textContent = "";
    sDiff.appendChild(el("div", "dnote", "Loading diff…"));
    var url = api + "/diff?scope=" + sc + "&path=" + encodeURIComponent(c.path);
    if (side) url += "&side=" + side;
    get(url).then(function (v) {
      if (mine !== diffSeq) return;
      renderDiff(v, c);
    }, function (err) {
      if (mine !== diffSeq) return;
      sDiff.textContent = "";
      sDiff.appendChild(el("div", "dnote", err.message || "Could not load the diff."));
    });
  }

  function diffStateNote(v) {
    switch (v.state) {
      case "binary": return "Binary file — not shown.";
      case "identical": return "No textual changes.";
      case "renamed": return "Renamed — no content change.";
      case "copied": return "Copied — no content change.";
      case "empty": return "Empty file.";
      case "no-git": return "This root is not a Git working tree.";
      case "no-main": return "No local main branch to compare with.";
      case "no-base": return "No common history with main.";
      case "unborn": return "This branch has no commits yet.";
    }
    return "";
  }
  function renderDiff(v, c) {
    sDiff.textContent = "";
    var head = el("div", "dhead");
    var title = el("b");
    if (v.orig) title.appendChild(el("span", "cren", v.orig + " → "));
    title.appendChild(document.createTextNode(v.path));
    head.appendChild(title);
    if (v.status) head.appendChild(el("span", "dstat", v.status));
    if (v.left && v.right) head.appendChild(el("span", "dsides", v.left.label + " → " + v.right.label));
    sDiff.appendChild(head);
    // A way back to the file's current contents, when there is a file to show.
    if (v.state !== "deleted" && !(v.right && v.right.empty)) {
      var open = el("button", "btn");
      open.type = "button";
      open.textContent = "Open file";
      open.style.margin = "8px 16px";
      open.addEventListener("click", function () { setMode("files"); go(href(v.path, 0)); openFile(v.path, 0); });
      head.appendChild(open);
    }
    var note = diffStateNote(v);
    if (note) { sDiff.appendChild(el("div", "dnote", note)); }
    if (!v.diff || !v.diff.hunks || !v.diff.hunks.length) {
      if (!note) sDiff.appendChild(el("div", "dnote", "No changes to show."));
      return;
    }
    if ((v.left && v.left.truncated) || (v.right && v.right.truncated) || v.diff.truncated) {
      sDiff.appendChild(el("div", "dnote", "The file is large; only part of it is shown."));
    }
    v.diff.hunks.forEach(function (h) {
      var box = el("div", "dhunk");
      box.appendChild(el("div", "dhunk-head", "@@ -" + h.oldStart + "," + h.oldLines + " +" + h.newStart + "," + h.newLines + " @@"));
      h.lines.forEach(function (ln) {
        var row = el("div", "drow" + (ln.op === "+" ? " add" : ln.op === "-" ? " del" : ""));
        row.appendChild(el("span", "dn", ln.old ? String(ln.old) : ""));
        row.appendChild(el("span", "dn", ln.new ? String(ln.new) : ""));
        row.appendChild(el("span", "dsign", ln.op === " " ? "" : ln.op));
        var t = el("span", "dtext");
        t.appendChild(document.createTextNode(ln.text));
        if (ln.noNL) t.appendChild(el("span", "dnonl", " ↵ no newline"));
        row.appendChild(t);
        box.appendChild(row);
      });
      sDiff.appendChild(box);
    });
  }

  // ---- start -----------------------------------------------------------------------------
  get(api).then(function (r) {
    info = r;
    var rn = $("rootName");
    rn.textContent = r.name;
    rn.href = href("", 0);
    rn.title = r.name + (r.branch ? " · " + r.branch : "");
    $("branch").textContent = r.branch || "";
    nodes[""] = { li: null, ul: tree, loaded: null, open: true };
    var w = wanted();
    loadDir("").catch(function () {});
    openFile(w.file, w.line);
  }, function (err) {
    document.body.classList.add("nofiles");
    var text = err.state === "replaced" ? "The checkout this link pointed at was replaced by another one at the same place, " +
      "so the link no longer opens. Ask the agent for a new link." :
      err.state === "gone" ? "The directory this link pointed at no longer exists." :
      err.state === "unknown" ? "This code view link is not known on this machine." : err.message;
    showMessage(text, true);
  });
})();
