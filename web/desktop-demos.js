// The Published Sites menu on the desktop page: the web apps agents published with their
// demo_publish tool, each at an https link of its own, one row per site with the AoE session it
// came from when aoe still has it (GET /desk-api/demos), and unpublished from here after a
// confirmation (DELETE /desk-api/demos/{id}). desktop.html carries this script inline, as it does the others; the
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

  // A demo's link, only when it is https: the server sends the demo's own origin,
  // https://<id>.demo.<host>/ or a static environment's https://<environment>.demo.<host>/,
  // made from the gateway's checked /demo/ link.
  function safeURL(u) {
    if (typeof u !== "string" || !u) return "";
    try { return new URL(u).protocol === "https:" ? u : ""; } catch (e) { return ""; }
  }

  // A site's status: a dot, and in words when the site is not running.
  var STATUS = {
    running: { cls: "run", text: "Running" },
    offline: { cls: "off", text: "App not answering" }
  };

  // createDemoPanel shows the menu in o.container. o.fetch(url, init) is the window's fetch;
  // o.signedOut() is called when the sign-in has expired; o.onClose() by the Close button.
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
      var title = el(doc, "h2", null, "Published Sites");
      title.id = "demoTitle";
      v.status = el(doc, "span", "dstatus");
      v.status.setAttribute("role", "status");
      v.refresh = button(doc, "btn", "Refresh");
      v.refresh.title = "Read the list again";
      v.refresh.addEventListener("click", function () { load(); });
      v.close = button(doc, "btn", "Close");
      v.close.title = "Close Published Sites (Esc)";
      v.close.addEventListener("click", function () { if (o.onClose) o.onClose(); });
      // Refresh and Close stay together on the right.
      add(head, title, v.status, add(el(doc, "div", "dhbtns"), v.refresh, v.close));
      v.state = el(doc, "div", "dstate");
      v.msg = el(doc, "p", "dmsg");
      v.sub = el(doc, "p", "dsub");
      v.retry = button(doc, "btn", "Retry");
      v.retry.addEventListener("click", function () { load(); });
      add(v.state, v.msg, v.sub, v.retry);
      v.list = el(doc, "div", "dlist");
      box.replaceChildren(head, v.state, v.list);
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
      if (state === "loading") setStatus(data ? "Updating…" : "", false);
      else if (state === "ok") setStatus(message, false);
      else setStatus("", false);
      if (!showList) {
        var m = ["", ""];
        if (state === "loading") m = ["Reading the published sites…", ""];
        else if (state === "offline") m = ["The demo gateway is not running.", "Site links do not open until it runs again. The apps themselves are not affected."];
        else if (state === "error") m = ["Could not read the published sites.", message || "The desktop platform did not answer."];
        else m = ["No published sites.", "When you ask an agent to share a running web app, it publishes it with demo_publish and its link shows here. " +
          "Sites open in a new tab: sign in to the desktop first, then to the app if required."];
        v.msg.textContent = m[0];
        v.sub.textContent = m[1];
        v.sub.hidden = !m[1];
      }
    }

    // One row per site, in the server's order (by name).
    function renderList() {
      v.list.replaceChildren();
      (data || []).forEach(function (d) { v.list.appendChild(demoRow(d)); });
    }

    // One site: a status dot, its name as the link, "From <session title>" when aoe still has the
    // session that published it, and Unpublish with its confirmation.
    function demoRow(d) {
      var row = el(doc, "div", "demo"), info = el(doc, "div", "dinfo"), url = safeURL(d.url), name = String(d.name || d.id);
      row.setAttribute("data-demo", d.id);
      var st = STATUS[d.status] || { cls: "unk", text: "Status unknown" };
      var dot = el(doc, "i", "ddot " + st.cls);
      dot.setAttribute("aria-hidden", "true");
      dot.title = st.text;
      if (url) {
        // The link's address is in its title; a long press or right-click copies it.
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
      if (typeof d.session_title === "string" && d.session_title) info.appendChild(el(doc, "span", "dfrom", "From " + d.session_title));
      // The dot is decoration; a site that is not running says so in words.
      if (d.status !== "running") info.appendChild(el(doc, "span", "doff", st.text));

      var acts = el(doc, "div", "dacts");
      var un = button(doc, "btn danger", "Unpublish");
      un.setAttribute("aria-label", "Unpublish " + name);
      un.title = "End public access to " + name + "; the app keeps running";
      var confirm = el(doc, "div", "dconfirm");
      confirm.setAttribute("role", "group");
      confirm.setAttribute("aria-label", "Confirm unpublishing " + name);
      confirm.hidden = true;
      var q = el(doc, "p", "dq", "Unpublish " + name + "? Its link stops working for everyone at once. The app is not stopped: it keeps running.");
      var yes = button(doc, "btn danger solid", "Unpublish"), no = button(doc, "btn", "Cancel");
      yes.setAttribute("aria-label", "Yes, unpublish " + name);
      add(confirm, q, add(el(doc, "div", "dqbtns"), yes, no));
      var err = el(doc, "p", "derr");
      err.hidden = true;
      add(acts, un);
      add(row, dot, info, acts, confirm, err);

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

    // Background reads keep the last good count on failure. They never remove a
    // confirmation or steal focus, and an interactive request takes priority.
    var counting = false;
    function refreshCount() {
      if (counting || state === "loading") return;
      counting = true;
      return readList(true).finally(function () { counting = false; });
    }

    function load(after) {
      ++gen;
      state = "loading";
      if (typeof after !== "string") message = "";
      render();
      return readList(false);
    }

    function readList(background) {
      var mine = gen;
      return ask(DEMOS_URL, { cache: "no-store", credentials: "same-origin" }).then(function (r) {
        if (r.status === 401) { if (o.signedOut) o.signedOut(); throw { state: "error", text: "The sign-in has expired." }; }
        return body(r).then(function (j) {
          if (r.status === 503 || j.state === "offline") throw { state: "offline" };
          if (!r.ok) throw { state: "error", text: j.error || "HTTP " + r.status };
          if (!Array.isArray(j.demos)) throw { state: "error", text: "The answer was not a list of sites." };
          return j.demos;
        });
      }).then(function (list) {
        if (mine !== gen) return;
        list = list.filter(function (d) { return d && typeof d.id === "string" && d.id; });
        if (o.onCount) o.onCount(list.length);
        if (background && (!isOpen || v.list.contains(doc.activeElement) ||
            Array.prototype.some.call(v.list.querySelectorAll(".dconfirm"), function (c) { return !c.hidden; }) ||
            JSON.stringify(list) === JSON.stringify(data))) return;
        data = list;
        state = "ok";
        renderList();
        render();
      }, function (e) {
        if (background || mine !== gen) return;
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

    return { open: open, close: close, refreshCount: refreshCount, isOpen: function () { return isOpen; }, reload: function () { return load(); } };
  }

  return {
    DEMOS_URL: DEMOS_URL,
    CSRF_HEADER: CSRF_HEADER,
    safeURL: safeURL,
    createDemoPanel: createDemoPanel
  };
});
