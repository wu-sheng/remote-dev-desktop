// The global Slack mode on the desktop page (Auto or Leaving), for the AoE Channels plugin, and
// this window's web presence. desktop.html carries this script inline, as it does the others;
// testdata/desktop-channels.test.js runs it under Node.
//
// The mode is the server's (POST /desk-api/channels/mode), shared by every tab and device and
// kept across restarts. Each window sends a heartbeat (POST /desk-api/channels/heartbeat) with a
// random id every 10 seconds, hidden or not, and a last one with keepalive on pagehide; the
// server drops a window it has not heard from in 75 seconds. An active heartbeat switches a
// Leaving mode back to Auto on the server, so a heartbeat marks "active" only after trusted
// human input inside the AoE dashboard frame that means work: typing or dictating into a field
// (input, also voice and iOS), a paste, a form submitted (a chat message sent), Enter in a
// field, or a press on a button-like control (Send, an approval, an option answer). A click on
// a plain link or on text (reading a session), and anything on the desktop's own top bar (the
// mode, menus, the connection popover), is not activity; nor is loading a page. Only the fact
// of the input is sent, never its keys, text or target, and at most once every ACTIVE_MS.
// Choosing Leaving here, or taking Leaving from the server, drops a queued active heartbeat
// and resets the throttle. Every answer carries the mode and a revision that grows with each
// change, so an older answer never undoes a newer choice.
//
// Every answer also says whether the plugin is connected (connected: true). Until one says so,
// and whenever one says otherwise, has no such field, is not a valid {mode, rev} answer, or a
// heartbeat fails, the switch and its hint are hidden and o.offline ("Slack Not Connected")
// shows instead; the server refuses a mode change then, and so does this page. The next answer
// with connected: true brings the switch back, whatever its mode and revision. The revision
// changes only with the mode, so it cannot order connection reports: every request (heartbeat
// or mode change) takes a sequence number when it is sent, and the connection follows only the
// answer or failure of the newest request heard back from. An older request that comes back
// later still gives a newer mode revision, but never its connection. Losing or regaining the
// connection keeps queued activity: input counts whether or not Slack is connected. The
// heartbeat is the only poll.
(function (root, factory) {
  var api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskChannels = api;
})(this, function () {
  "use strict";

  var MODE_URL = "/desk-api/channels/mode", BEAT_URL = "/desk-api/channels/heartbeat";
  var BEAT_MS = 10000, ACTIVE_MS = 5000;
  var MODES = ["auto", "leaving"];
  var INPUTS = ["input", "paste", "submit", "keydown", "click"];
  // Controls whose press answers or sends: buttons and the roles AoE uses for options.
  var PRESS = 'button,input[type="submit"],input[type="button"],input[type="checkbox"],input[type="radio"],' +
    '[role="button"],[role="option"],[role="radio"],[role="checkbox"],[role="menuitem"],[role="menuitemradio"],[role="switch"]';

  function editable(t) {
    if (!t || t.nodeType !== 1) return false;
    if (t.isContentEditable) return true;
    var n = (t.tagName || "").toLowerCase();
    return n === "textarea" || (n === "input" && !/^(button|submit|checkbox|radio|reset|image|file|range|color)$/i.test(t.type || ""));
  }
  function closest(t, sel) {
    while (t && t.nodeType !== 1) t = t.parentNode;
    try { return t && t.closest ? t.closest(sel) : null; } catch (e) { return null; }
  }
  // meaningful says whether a trusted event is work in the dashboard, from its type and target
  // only; nothing of the content is read.
  function meaningful(e) {
    switch (e.type) {
      case "input": case "paste": case "submit": return true;
      case "keydown":
        // Enter in a field sends; Enter or Space on a control presses it. Other keys reach the
        // field as input events, which count by themselves.
        if (e.key !== "Enter" && e.key !== " ") return false;
        return editable(e.target) || !!closest(e.target, PRESS);
      case "click": {
        var c = closest(e.target, PRESS + ",a[href]");
        return !!c && !(c.matches && c.matches("a[href]"));
      }
    }
    return false;
  }

  function randomID(win) {
    var a = new Uint8Array(16), s = "";
    try { win.crypto.getRandomValues(a); } catch (e) { for (var j = 0; j < a.length; j++) a[j] = Math.floor(Math.random() * 256); }
    for (var i = 0; i < a.length; i++) s += (a[i] < 16 ? "0" : "") + a[i].toString(16);
    return s;
  }

  // createSlackMode runs the control in o.group (a radiogroup of buttons with data-mode) and
  // the heartbeats. o.win is the window, o.fetch its fetch, o.frame() the dashboard iframe,
  // o.status a live region for failures, o.signedOut() for an expired sign-in.
  function createSlackMode(o) {
    var win = o.win, doc = win.document, group = o.group;
    var id = randomID(win);
    var best = null;     // the newest {mode, rev} the server gave
    var want = null;     // the mode chosen here while its POST is out
    var posting = 0;
    var lastActive = -Infinity, activeTimer = 0, pendingActive = false;
    var timer = 0, gone = false, frameDoc = null;
    var bc = null;
    var connected = false;
    var seq = 0;         // the number of the last request sent
    var connSeq = 0;     // the number of the request the connection was last taken from
    var modeSeq = 0;     // the number of the latest mode change sent
    var latestOk = false;
    var buttons = Array.prototype.slice.call(group.querySelectorAll("[data-mode]"));

    function now() { return o.now ? o.now() : Date.now(); }
    function shown() { return want || (best && best.mode) || "auto"; }

    // renderConnection shows the switch or the offline note. Focus inside the hidden switch moves
    // to the note, so it is never lost.
    function renderConnection() {
      var had = !connected && group.contains && group.contains(doc.activeElement);
      group.hidden = !connected;
      if (o.hint) o.hint.hidden = !connected;
      if (o.offline) o.offline.hidden = connected;
      if (had && o.offline) o.offline.focus();
      if (o.onConnected) o.onConnected(connected, shown());
    }
    function setConnected(c) {
      c = c === true;
      if (c === connected) return;
      connected = c;
      renderConnection();
    }

    function render() {
      var m = shown();
      group.setAttribute("data-mode", m);
      buttons.forEach(function (b) {
        var on = b.getAttribute("data-mode") === m;
        b.setAttribute("aria-checked", String(on));
        b.tabIndex = on ? 0 : -1;
      });
      group.setAttribute("aria-busy", String(posting > 0));
      if (o.onMode) o.onMode(m);
    }
    // dropActive cancels a queued active heartbeat and resets the throttle, so input from
    // before Leaving cannot switch it back.
    function dropActive() {
      if (activeTimer) win.clearTimeout(activeTimer);
      activeTimer = 0; pendingActive = false; lastActive = -Infinity;
    }
    function say(text) { if (o.status && o.status.textContent !== text) o.status.textContent = text; }

    function valid(v) {
      return !!v && typeof v === "object" && MODES.indexOf(v.mode) >= 0 &&
        typeof v.rev === "number" && isFinite(v.rev);
    }
    // connection takes the connection from the answer to (or failure of) request n, unless a
    // newer request was heard back from already.
    function connection(n, c) {
      if (n < connSeq) return;
      connSeq = n;
      setConnected(c);
    }
    // take keeps a mode only if it is not older than what this page has. A message from another
    // tab carries only the mode.
    function take(v) {
      if (!valid(v)) return false;
      if (best && v.rev < best.rev) return false;
      var changed = !best || best.mode !== v.mode;
      best = { mode: v.mode, rev: v.rev };
      if (changed && v.mode === "leaving") dropActive();
      if (changed) render();
      return true;
    }
    // answer takes the server's answer to request n: its mode by revision, its connection by
    // sequence. An answer that is not a valid {mode, rev} means not connected.
    function answer(n, v) {
      if (!valid(v)) { connection(n, false); return false; }
      var kept = take(v);
      connection(n, v.connected === true);
      return kept;
    }

    function post(url, body, keepalive) {
      return Promise.resolve().then(function () {
        return o.fetch(url, {
          method: "POST", credentials: "same-origin", cache: "no-store", keepalive: !!keepalive,
          headers: { "Content-Type": "application/json", "X-Desk-Request": "1" }, body: JSON.stringify(body)
        });
      });
    }
    function json(r) { return r.json().catch(function () { return null; }); }

    function beat(active) {
      if (gone) return Promise.resolve();
      watchFrame();
      var n = ++seq;
      return post(BEAT_URL, active ? { id: id, active: true } : { id: id }).then(function (r) {
        if (!r.ok) { connection(n, false); return; }
        return json(r).then(function (v) { answer(n, v); });
      }, function () { connection(n, false); });
    }

    function setMode(m) {
      if (!connected || MODES.indexOf(m) < 0 || m === shown()) return Promise.resolve();
      if (m === "leaving") dropActive();
      var n = ++seq;
      modeSeq = n; want = m; posting++;
      say("");
      render();
      return post(MODE_URL, { mode: m }).then(function (r) {
        if (r.status === 401 && o.signedOut) o.signedOut();
        return json(r).then(function (v) {
          if (r.ok) return answer(n, v) && v.mode === m;
          // A refusal still says whether the plugin is connected, and may carry the mode.
          if (valid(v)) answer(n, v);
          else if (v && typeof v === "object" && v.connected === false) connection(n, false);
          return false;
        });
      }, function () { return false; }).then(function (ok) {
        posting--;
        if (ok && bc) try { bc.postMessage(best); } catch (e) {}
        // Only the latest choice speaks: an earlier one answered after it is not a failure.
        if (n === modeSeq) { want = null; latestOk = ok; }
        if (!connected) say("");
        else if (posting === 0) {
          say(latestOk ? "Slack mode: " + label(shown()) + "." : "Could not change the Slack mode; it is still " + label(shown()) + ".");
        }
        render();
      });
    }
    function label(m) { return m === "leaving" ? "Leaving" : "Auto"; }

    // recordInput marks a known human action on the desktop itself (the phone's Send, Queue or
    // Steer): an active heartbeat at once, offline too, replacing a queued one.
    function recordInput() {
      if (gone) return Promise.resolve();
      if (activeTimer) win.clearTimeout(activeTimer);
      activeTimer = 0; pendingActive = false; lastActive = now();
      return beat(true);
    }
    // Trusted input: an active heartbeat at once, then at most one more per ACTIVE_MS.
    function onInput(e) {
      if (!e || e.isTrusted !== true || gone || !meaningful(e)) return;
      var t = now(), wait = lastActive + ACTIVE_MS - t;
      if (wait <= 0) {
        if (activeTimer) win.clearTimeout(activeTimer);
        activeTimer = 0; pendingActive = false; lastActive = t;
        beat(true);
        return;
      }
      if (!pendingActive) {
        pendingActive = true;
        activeTimer = win.setTimeout(function () { pendingActive = false; activeTimer = 0; lastActive = now(); beat(true); }, wait);
      }
    }
    function listen(d) {
      INPUTS.forEach(function (type) { d.addEventListener(type, onInput, { capture: true, passive: true }); });
    }
    // The dashboard frame gets a new document on every navigation; listen in each one.
    function watchFrame() {
      var d = null;
      try { var f = o.frame && o.frame(); d = f && f.contentDocument; } catch (e) {}
      if (d && d !== frameDoc) { frameDoc = d; listen(d); }
    }

    function start() {
      gone = false;
      if (timer) win.clearInterval(timer);
      timer = win.setInterval(function () { beat(false); }, BEAT_MS);
      return beat(false);
    }
    function stop() {
      if (gone) return;
      gone = true;
      if (timer) win.clearInterval(timer);
      if (activeTimer) win.clearTimeout(activeTimer);
      timer = activeTimer = 0; pendingActive = false;
      post(BEAT_URL, { id: id, gone: true }, true).catch(function () {});
    }

    buttons.forEach(function (b) {
      b.addEventListener("click", function () { setMode(b.getAttribute("data-mode")); });
    });
    // Arrow keys, Home and End move the choice, as in any radio group.
    group.addEventListener("keydown", function (e) {
      if (!connected) return;
      var i = MODES.indexOf(shown()), n = i;
      if (e.key === "ArrowRight" || e.key === "ArrowDown") n = Math.min(i + 1, MODES.length - 1);
      else if (e.key === "ArrowLeft" || e.key === "ArrowUp") n = Math.max(i - 1, 0);
      else if (e.key === "Home") n = 0;
      else if (e.key === "End") n = MODES.length - 1;
      else return;
      e.preventDefault();
      setMode(MODES[n]);
      var b = buttons.filter(function (x) { return x.getAttribute("data-mode") === MODES[n]; })[0];
      if (b) b.focus();
    });

    // Only the dashboard frame is listened to: the desktop's own controls are not activity.
    if (o.frame) { var f = o.frame(); if (f) f.addEventListener("load", watchFrame); }
    win.addEventListener("pagehide", stop);
    // Back from the back-forward cache: the window is open again.
    win.addEventListener("pageshow", function (e) { if (e.persisted || gone) start(); });
    // Shown again: catch up on the mode at once.
    doc.addEventListener("visibilitychange", function () { if (doc.visibilityState === "visible") beat(false); });
    try {
      bc = new win.BroadcastChannel("desk-channels");
      bc.onmessage = function (e) { take(e.data); };
    } catch (e) { bc = null; }
    render();
    renderConnection();

    return {
      start: start, stop: stop, setMode: setMode, mode: shown, id: function () { return id; },
      connected: function () { return connected; },
      watchFrame: watchFrame,
      recordInput: recordInput
    };
  }

  return { MODE_URL: MODE_URL, BEAT_URL: BEAT_URL, BEAT_MS: BEAT_MS, ACTIVE_MS: ACTIVE_MS, createSlackMode: createSlackMode };
});
