// The Published Demos menu on the desktop page: the web apps agents published with their
// demo_publish tool, each at an https link of its own, listed by project, AoE session and
// worktree (GET /desk-api/demos), and unpublished from here after a confirmation (DELETE
// /desk-api/demos/{id}). desktop.html carries this script inline, as it does the others; the
// tests in testdata/ run it under Node.
//
// The list is read each time the menu opens, and again after an unpublish. Nothing is
// published from here. A demo opens in a new tab at its own address; visitors sign in to the
// desktop first, and the app then asks for its own login as before.
(function (root, factory) {
  var api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskDemos = api;
})(this, function () {
  "use strict";

  var DEMOS_URL = "/desk-api/demos";
  // Every call that changes something carries this header; the server refuses it otherwise,
  // and checks that the request's Origin is this site.
  var CSRF_HEADER = "X-Desk-Request";

  function el(doc, tag, cls, text) {
    var e = doc.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }
  function add(parent) {
    for (var i = 1; i < arguments.length; i++) if (arguments[i]) parent.appendChild(arguments[i]);
    return parent;
  }
  function button(doc, cls, text) {
    var b = el(doc, "button", cls, text);
    b.type = "button";
    return b;
  }
  function plural(n, one, many) { return n + " " + (n === 1 ? one : many || one + "s"); }

  // A demo's link, only when it is https: the server checks it is the gateway's /demo/ link.
  function safeURL(u) {
    if (typeof u !== "string" || !u) return "";
    try { return new URL(u).protocol === "https:" ? u : ""; } catch (e) { return ""; }
  }

  // The demos as the menu shows them: projects, each with its AoE sessions, each with the
  // worktrees its demos run from, in the server's order (by project, session and worktree).
  // A demo without an id is left out: it could not be unpublished.
  function groupDemos(list) {
    var projects = [], byProject = {};
    (Array.isArray(list) ? list : []).forEach(function (d) {
      if (!d || typeof d.id !== "string" || !d.id) return;
      var pk = String(d.project || d.worktree || "Other");
      var p = byProject[pk];
      if (!p) { p = byProject[pk] = { name: pk, sessions: [], bySession: {} }; projects.push(p); }
      var sk = String(d.session || "");
      var s = p.bySession[sk];
      if (!s) {
        s = p.bySession[sk] = { id: sk, title: String(d.session_title || d.session || "Unknown session"), group: String(d.group || ""),
          state: d.session_state === "archived" || d.session_state === "gone" ? d.session_state : "live", worktrees: [], byRoot: {} };
        p.sessions.push(s);
      }
      var rk = String(d.root || "");
      var w = s.byRoot[rk];
      if (!w) {
        w = s.byRoot[rk] = { name: String(d.worktree || rk || "?"), path: rk, branch: d.branch ? String(d.branch) : "",
          detached: !!d.detached, git: !!d.git, gone: !!d.root_gone, demos: [] };
        s.worktrees.push(w);
      }
      w.demos.push(d);
    });
    projects.forEach(function (p) {
      delete p.bySession;
      p.sessions.forEach(function (s) { delete s.byRoot; });
    });
    return projects;
  }

  var STATUS = {
    running: { cls: "run", text: "Running", title: "The app answers on its port" },
    offline: { cls: "off", text: "App not answering", title: "The gateway cannot reach the app on its port: its link shows an error until the app runs again" }
  };

  // createDemoPanel shows the menu in o.container. o.fetch(url, init) is the window's fetch;
  // o.signedOut() is called when the sign-in has expired; o.onClose() by the Close button;
  // o.rootIcon(doc, {git, detached}, size), when given, draws a worktree's icon.
  function createDemoPanel(o) {
    var doc = o.doc, box = o.container;
    var data = null, state = "idle", message = "", gen = 0, isOpen = false;
    var v = null;

    function ask(url, init) {
      return new Promise(function (resolve) { resolve(o.fetch(url, init)); });
    }
    // The JSON body of a response, {} when there is none.
    function body(r) {
      return new Promise(function (resolve) { resolve(r.json()); }).then(function (j) { return j || {}; }, function () { return {}; });
    }

    function build() {
      v = {};
      var head = el(doc, "div", "dhdr");
      var title = el(doc, "h2", null, "Published Demos");
      title.id = "demoTitle";
      v.count = el(doc, "span", "dcount");
      v.status = el(doc, "span", "dstatus");
      v.status.setAttribute("role", "status");
      v.refresh = button(doc, "btn", "Refresh");
      v.refresh.title = "Read the list again";
      v.refresh.addEventListener("click", function () { load(); });
      v.close = button(doc, "btn", "Close");
      v.close.title = "Close Published Demos (Esc)";
      v.close.addEventListener("click", function () { if (o.onClose) o.onClose(); });
      // Refresh and Close stay together on the right; on phones the counts go under the title.
      add(head, title, v.count, v.status, add(el(doc, "div", "dhbtns"), v.refresh, v.close));
      var note = el(doc, "p", "dnote", "Demos open in a new tab. Sign in to the desktop first, then to the app if required.");
      v.state = el(doc, "div", "dstate");
      v.msg = el(doc, "p", "dmsg");
      v.sub = el(doc, "p", "dsub");
      v.retry = button(doc, "btn", "Retry");
      v.retry.addEventListener("click", function () { load(); });
      add(v.state, v.msg, v.sub, v.retry);
      v.list = el(doc, "div", "dlist");
      box.replaceChildren(head, note, v.state, v.list);
      // Escape with a confirmation open cancels it, and leaves the menu open.
      box.addEventListener("keydown", function (e) {
        if (e.key !== "Escape") return;
        var c = Array.prototype.filter.call(box.querySelectorAll(".dconfirm"), function (x) { return !x.hidden; })[0];
        if (!c) return;
        e.preventDefault();
        e.stopPropagation();
        c._cancel();
      });
    }

    function setStatus(text, bad) {
      if (v.status.textContent !== text) v.status.textContent = text;
      v.status.classList.toggle("bad", !!bad);
    }

    // The list, or the state that stands in for it: loading, empty, gateway offline, error.
    function render() {
      if (!v) return;
      var showList = !!(data && data.length) && (state === "ok" || state === "loading");
      v.list.hidden = !showList;
      v.state.hidden = showList;
      v.retry.hidden = state !== "offline" && state !== "error";
      v.state.className = "dstate" + (state === "offline" || state === "error" ? " bad" : "");
      v.refresh.disabled = state === "loading";
      var running = (data || []).filter(function (d) { return d.status === "running"; }).length;
      v.count.textContent = data && state !== "offline" && state !== "error" ?
        plural(data.length, "demo") + (data.length ? " · " + running + " running" : "") : "";
      if (state === "loading") setStatus(data ? "Updating…" : "", false);
      else if (state === "ok") setStatus(message, false);
      else setStatus("", false);
      if (!showList) {
        var m = ["", ""];
        if (state === "loading") m = ["Reading the published demos…", ""];
        else if (state === "offline") m = ["The demo gateway is not running.", "Demo links do not open until it runs again. The apps themselves are not affected."];
        else if (state === "error") m = ["Could not read the published demos.", message || "The desktop platform did not answer."];
        else m = ["No published demos.", "When you ask an agent to share a running web app, it publishes it with demo_publish and its link shows here."];
        v.msg.textContent = m[0];
        v.sub.textContent = m[1];
        v.sub.hidden = !m[1];
      }
    }

    function renderList() {
      v.list.replaceChildren();
      groupDemos(data).forEach(function (p) {
        var sec = el(doc, "section", "dproj"), h = el(doc, "h3", null, p.name);
        h.title = "Project " + p.name;
        sec.appendChild(h);
        p.sessions.forEach(function (s) {
          var ss = el(doc, "div", "dsess"), sh = el(doc, "h4");
          sh.appendChild(el(doc, "span", "dstitle", s.title));
          if (s.group) sh.appendChild(el(doc, "small", null, s.group));
          if (s.state === "archived") sh.appendChild(el(doc, "span", "dtag", "archived"));
          if (s.state === "gone") sh.appendChild(el(doc, "span", "dtag", "session removed"));
          sh.title = "AoE session " + s.title + (s.group ? " · " + s.group : "");
          ss.appendChild(sh);
          s.worktrees.forEach(function (w) {
            var wt = el(doc, "div", "dwt");
            if (o.rootIcon) wt.appendChild(o.rootIcon(doc, { git: w.git, detached: w.detached }, 14));
            var main = el(doc, "span", "cmain"), head = el(doc, "span", "chead");
            head.appendChild(el(doc, "span", "cname", w.name));
            if (w.branch && (w.detached || w.branch !== w.name)) {
              var br = el(doc, "span", "br", w.detached ? "detached at " + w.branch : w.branch);
              br.title = w.detached ? "Detached HEAD at commit " + w.branch : "Branch " + w.branch;
              head.appendChild(br);
            }
            if (w.gone) head.appendChild(el(doc, "span", "dtag", "removed"));
            add(main, head, w.path ? el(doc, "span", "cpath", w.path) : null);
            wt.appendChild(main);
            ss.appendChild(wt);
            w.demos.forEach(function (d) { ss.appendChild(demoRow(d)); });
          });
          sec.appendChild(ss);
        });
        v.list.appendChild(sec);
      });
    }

    // One demo: its link, whether its app answers, its port, and Unpublish with its confirmation.
    function demoRow(d) {
      var row = el(doc, "div", "demo"), info = el(doc, "div", "dinfo"), url = safeURL(d.url), name = String(d.name || d.id);
      row.setAttribute("data-demo", d.id);
      if (url) {
        // The link's address, with its id, is in its title; a long press or right-click copies it.
        var a = el(doc, "a", "dlink", name);
        a.href = url;
        a.target = "_blank";
        a.rel = "noopener noreferrer";
        a.title = "Open " + name + " in a new tab: " + url;
        var ext = el(doc, "span", "dext", "↗");
        ext.setAttribute("aria-hidden", "true");
        a.appendChild(ext);
        info.appendChild(a);
      } else {
        add(info, el(doc, "span", "dname", name), el(doc, "span", "dnolink", "No usable link from the gateway"));
      }
      var meta = el(doc, "div", "dmeta"), st = STATUS[d.status] || { cls: "unk", text: "Status unknown", title: "" };
      var stat = el(doc, "span", "dstat " + st.cls);
      add(stat, el(doc, "i"), el(doc, "span", null, st.text));
      if (st.title) stat.title = st.title;
      meta.appendChild(stat);
      if (d.port) meta.appendChild(el(doc, "span", "dport", "app on 127.0.0.1:" + d.port));
      info.appendChild(meta);

      var acts = el(doc, "div", "dacts");
      var un = button(doc, "btn danger", "Unpublish");
      un.setAttribute("aria-label", "Unpublish " + name);
      un.title = "End public access to " + name + "; the app keeps running";
      var confirm = el(doc, "div", "dconfirm");
      confirm.setAttribute("role", "group");
      confirm.setAttribute("aria-label", "Confirm unpublishing " + name);
      confirm.hidden = true;
      var q = el(doc, "p", "dq", "Unpublish " + name + "? Its link stops working for everyone at once. The app is not stopped" +
        (d.port ? ": it keeps running on 127.0.0.1:" + d.port + "." : "."));
      var yes = button(doc, "btn danger solid", "Unpublish"), no = button(doc, "btn", "Cancel");
      yes.setAttribute("aria-label", "Yes, unpublish " + name);
      add(confirm, q, add(el(doc, "div", "dqbtns"), yes, no));
      var err = el(doc, "p", "derr");
      err.hidden = true;
      add(acts, un);
      add(row, info, acts, confirm, err);

      function ask() { err.hidden = true; un.hidden = true; confirm.hidden = false; no.focus(); }
      function cancel() { confirm.hidden = true; un.hidden = false; yes.disabled = no.disabled = false; yes.textContent = "Unpublish"; un.focus(); }
      confirm._cancel = cancel;
      un.addEventListener("click", ask);
      no.addEventListener("click", cancel);
      yes.addEventListener("click", function () {
        if (yes.disabled) return;
        yes.disabled = no.disabled = true;
        yes.textContent = "Unpublishing…";
        unpublish(d, name).then(function (fail) {
          if (!fail) return;
          cancel();
          err.textContent = fail;
          err.hidden = false;
        });
      });
      return row;
    }

    // Ends a demo's public access. Resolves to nothing when it is gone, or to what went wrong.
    function unpublish(d, name) {
      var inside = box.contains(doc.activeElement);
      return ask(DEMOS_URL + "/" + encodeURIComponent(d.id), {
        method: "DELETE", credentials: "same-origin", cache: "no-store", headers: { "X-Desk-Request": "1" }
      }).then(function (r) {
        if (r.status === 401) { if (o.signedOut) o.signedOut(); return "The sign-in has expired."; }
        if (r.status === 204 || r.status === 200) return done(name + " is unpublished; its app keeps running.");
        if (r.status === 404) return done(name + " was already unpublished.");
        return body(r).then(function (j) {
          if (r.status === 503) return "The demo gateway is not running; nothing was unpublished.";
          return "Could not unpublish " + name + ": " + (j.error || "HTTP " + r.status) + ".";
        });
      }, function () {
        return "Could not reach the desktop platform; nothing was unpublished.";
      });
      function done(text) {
        message = text;
        // The row goes with the next list; the focus stays in the menu.
        return load(text).then(function () { if (inside && isOpen && !box.contains(doc.activeElement)) box.focus({ preventScroll: true }); });
      }
    }

    // Reads the list; after.message is announced once it is in.
    function load(after) {
      var mine = ++gen;
      state = "loading";
      if (typeof after !== "string") message = "";
      render();
      return ask(DEMOS_URL, { cache: "no-store", credentials: "same-origin" }).then(function (r) {
        if (r.status === 401) { if (o.signedOut) o.signedOut(); throw { state: "error", text: "The sign-in has expired." }; }
        return body(r).then(function (j) {
          if (r.status === 503 || j.state === "offline") throw { state: "offline" };
          if (!r.ok) throw { state: "error", text: j.error || "HTTP " + r.status };
          if (!Array.isArray(j.demos)) throw { state: "error", text: "The answer was not a list of demos." };
          return j.demos;
        });
      }).then(function (list) {
        if (mine !== gen) return;
        data = list.filter(function (d) { return d && typeof d.id === "string" && d.id; });
        state = "ok";
        renderList();
        render();
      }, function (e) {
        if (mine !== gen) return;
        data = null;
        state = e && e.state === "offline" ? "offline" : "error";
        message = e && e.text ? String(e.text) : "Could not reach the desktop platform.";
        v.list.replaceChildren();
        render();
      });
    }

    function open() {
      isOpen = true;
      if (!v) build();
      return load();
    }
    function close() { isOpen = false; }

    return { open: open, close: close, isOpen: function () { return isOpen; }, reload: function () { return load(); } };
  }

  return {
    DEMOS_URL: DEMOS_URL,
    CSRF_HEADER: CSRF_HEADER,
    safeURL: safeURL,
    groupDemos: groupDemos,
    createDemoPanel: createDemoPanel
  };
});
