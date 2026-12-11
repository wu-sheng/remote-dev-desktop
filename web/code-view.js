// The code view page (/code-view/{id}): a lazy file tree, colored source with line numbers,
// and links to a file and line (?file=<path>&line=<n>). Everything from the server is shown
// with textContent or as text nodes; nothing is parsed as markup.
(function () {
  "use strict";
  var m = location.pathname.match(/^\/code-view\/([a-z2-7]{16})$/);
  if (!m) return;
  var id = m[1], api = "/desk-api/code-view/roots/" + id;
  var RECENT = "desk.codeRecent", WRAP = "desk.codeWrap";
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
