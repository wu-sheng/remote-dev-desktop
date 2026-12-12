// The global Slack mode on the desktop page (Auto or Leaving), for the AoE Channels plugin, and
// this window's web presence. desktop.html carries this script inline, as it does the others;
// testdata/desktop-channels.test.js runs it under Node.
//
// The mode is the server's (POST /desk-api/channels/mode), shared by every tab and device and
// kept across restarts. Each window sends a heartbeat (POST /desk-api/channels/heartbeat) with a
// random id every 10 seconds, hidden or not, and a last one with keepalive on pagehide; the
// server drops a window it has not heard from in 75 seconds. An active heartbeat switches a
// Leaving mode back to Auto on the server, so a heartbeat marks "active" only after trusted
// human input to an agent inside the AoE dashboard frame: typing, dictating or pasting into the
// chat composer (div[data-session-composer], or a form[data-aui-composer-type] editing a sent
// message) or into an answer field of the agent's approval, question or link card (the
// role="alertdialog" cards ApprovalCard, AskUserQuestionCard and UrlElicitationCard render),
// Enter in those fields, a press (click, Enter or Space) on the composer's Send, Queue or Steer
// button or on a card's answer (Allow, Always, Deny, an option, Submit, Skip, Cancel, Open link,
// Decline, an answer radio or checkbox), or such a card's form submitted. Everything else is
// passive: other clicks, buttons, links and menus, session switching and reading, keyboard
// navigation, search and filter fields, focus and scrolling, copying, the composer's toolbar,
// its Stop and plugin actions, a card's expander and View plan, a preview's details, dialogs
// (aria-modal), anything on the desktop's own top bar, and loading a page. Only the fact of the
// input is sent, never its keys, text or target, and at most once every ACTIVE_MS. Only event
// types, targets and AoE's fixed attributes are inspected, never a field's value.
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
//
// Auto's countdown. While connected and on Auto, an answer may carry autoInMs: the milliseconds
// until Auto starts forwarding questions to Slack by itself (0: it does now, "Leave (Auto)").
// The mode stays Auto either way; the page never writes on the timer. An answer without it (an
// older server) has no timer, plain Auto. The page turns the relative time into a deadline on
// its own clock when the answer arrives, so the server's clock never matters, and counts down
// to it once a second, from the deadline, so a late or suspended timer never drifts. Like the
// connection, the countdown follows only the newest request heard back from, and a failure or
// a not-connected answer drops it. A mode taken from an older answer drops it until the next
// answer; another tab's message carries its own when it changes the mode, and one that does not
// change the mode leaves the countdown alone. A new deadline later than the current one by less
// than DRIFT_MS keeps the current, so network latency does not make the digits jump back; an
// earlier one, or a reset (later by more), is taken. The tick stops on
// pagehide and while the page is hidden, and resumes from the deadline when shown; the
// heartbeat sent then resyncs it.
(function (root, factory) {
  var api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskChannels = api;
})(this, function () {
  "use strict";

  var MODE_URL = "/desk-api/channels/mode", BEAT_URL = "/desk-api/channels/heartbeat";
  var BEAT_MS = 10000, ACTIVE_MS = 5000, DRIFT_MS = 1000;
  var MODES = ["auto", "leaving"];
  var INPUTS = ["input", "paste", "submit", "keydown", "click"];
  // AoE v1.27's chat composer (Composer.tsx): div[data-session-composer] > form[data-aui-composer-type]
  // > textarea, and its div[data-testid="composer-actions"] with plugin actions, Stop and the
  // Send, Queue or Steer button. A sent message being edited is a form[data-aui-composer-type] too.
  var COMPOSER = "[data-session-composer],form[data-aui-composer-type]";
  var ACTIONS = '[data-testid="composer-actions"]', PLUGIN_ACTION = "plugin-composer-action", STOP_LABEL = "Stop";
  // The agent's cards are role="alertdialog", named by AoE: ApprovalCard "Approval needed: <tool>"
  // or "Question: <tool>", AskUserQuestionCard "Question from the agent", UrlElicitationCard "Link
  // requested by the agent". Other alertdialogs (Confirm stop, Turn on auto start) are not answers.
  var CARD_NAME = /^(Approval needed: |Question: |Question from the agent$|Link requested by the agent$)/;

  function editable(t) {
    if (!t || t.nodeType !== 1) return false;
    if (t.isContentEditable) return true;
    var n = (t.tagName || "").toLowerCase();
    return n === "textarea" || (n === "input" && !/^(button|submit|checkbox|radio|reset|image|file|range|color|hidden)$/i.test(t.type || ""));
  }
  function element(t) {
    while (t && t.nodeType !== 1) t = t.parentNode;
    return t || null;
  }
  function closest(t, sel) {
    t = element(t);
    try { return t && t.closest ? t.closest(sel) : null; } catch (e) { return null; }
  }
  function attr(t, k) { return (t && t.getAttribute && t.getAttribute(k)) || ""; }
  function inputType(t) { return (t && (t.tagName || "").toLowerCase() === "input" && String(t.type || attr(t, "type")).toLowerCase()) || ""; }
  function hasClass(t, k) { return !!(t && t.classList && t.classList.contains(k)); }
  // card is the agent's approval, question or link card holding t, or null.
  function card(t) {
    var c = closest(t, '[role="alertdialog"]');
    return c && CARD_NAME.test(attr(c, "aria-label")) ? c : null;
  }
  // answer says whether t is a control whose press sends to the agent or answers it.
  function answerControl(t) {
    var b = closest(t, "button,input");
    if (!b || b.disabled) return false;
    var it = inputType(b);
    if (it) return (it === "radio" || it === "checkbox" || it === "submit") && !!card(b);
    var actions = closest(b, ACTIONS);
    if (actions && closest(actions, COMPOSER)) {
      return attr(b, "data-testid") !== PLUGIN_ACTION && attr(b, "aria-label") !== STOP_LABEL;
    }
    var c = card(b);
    if (!c) return false;
    // The header that expands the arguments, and View plan (alone in its div.px-2.pt-2), open
    // details only.
    if (b.hasAttribute && b.hasAttribute("aria-expanded")) return false;
    var p = b.parentNode;
    if (hasClass(p, "px-2") && hasClass(p, "pt-2")) return false;
    // Answers sit in a card's own div.p-2 rows (options, then Allow/Deny or Submit); a button in
    // the arguments, a preview or any nested content (a copy button) is not one.
    return hasClass(p, "p-2") && p.parentNode === c;
  }
  // planDecision says whether t is an enabled decision in the footer of AoE's PlanModal, the
  // Dialog id="plan-modal" an approval card renders: root[role=dialog][data-testid=plan-modal]
  // > panel > footer (right after the body #plan-modal-desc) > Close, then the decisions.
  function planDecision(t, modal) {
    var b = closest(t, "button");
    if (!b || b.disabled || attr(modal, "role") !== "dialog" || attr(modal, "data-testid") !== "plan-modal") return false;
    if (closest(b, '[aria-modal="true"]') !== modal || !card(modal)) return false;
    var f = b.parentNode, panel = f && f.parentNode;
    if (!panel || panel.parentNode !== modal) return false;
    var kids = panel.children || [], at = Array.prototype.indexOf.call(kids, f);
    if (at < 1 || attr(kids[at - 1], "id") !== "plan-modal-desc") return false;
    return (f.children || [])[0] !== b; // the first is Close
  }
  // meaningful says whether a trusted event is input to an agent, from its type, its target and
  // AoE's fixed attributes only; no field's value or text is read.
  function meaningful(e) {
    var t = element(e.target);
    if (!t) return false;
    var modal = closest(t, '[aria-modal="true"]');
    if (modal) {
      var press = e.type === "click" || (e.type === "keydown" && !e.isComposing && (e.key === "Enter" || e.key === " "));
      return press && planDecision(t, modal);
    }
    var where = !!closest(t, COMPOSER) || !!card(t);
    switch (e.type) {
      case "input": case "paste":
        if (!where) return false;
        var it = inputType(t);
        return editable(t) || ((it === "radio" || it === "checkbox") && !!card(t));
      case "submit":
        return (t.tagName || "").toLowerCase() === "form" && where;
      case "keydown":
        // Enter in a field sends; Enter or Space on an answer presses it. Other keys reach the
        // field as input events, which count by themselves.
        if (e.isComposing || (e.key !== "Enter" && e.key !== " ")) return false;
        if (editable(t)) return e.key === "Enter" && where;
        return answerControl(t);
      case "click":
        return answerControl(t);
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
    var deadline = null; // the local time Auto starts forwarding to Slack, or null: no timer
    var timerSeq = 0;    // the number of the request the countdown was last taken from
    var tickTimer = 0, lastSecs;
    var buttons = Array.prototype.slice.call(group.querySelectorAll("[data-mode]"));

    function now() { return o.now ? o.now() : Date.now(); }
    function shown() { return want || (best && best.mode) || "auto"; }

    // renderConnection shows the switch or the offline note. Focus inside the hidden switch moves
    // to the note, so it is never lost.
    // countdown is the whole seconds left before Auto forwards to Slack (0: it does), or null
    // when there is no timer to show: not connected, not on Auto, a change in flight, or an
    // answer without autoInMs.
    function countdown() {
      if (!connected || deadline === null || want || !best || best.mode !== "auto") return null;
      return Math.max(0, Math.ceil((deadline - now()) / 1000));
    }
    function hiddenPage() { return doc.visibilityState === "hidden"; }
    // tick shows the countdown and sets the next tick for when the shown second changes.
    function tick() {
      if (tickTimer) win.clearTimeout(tickTimer);
      tickTimer = 0;
      var s = countdown();
      if (s !== lastSecs) { lastSecs = s; if (o.onCountdown) o.onCountdown(s); }
      if (s === null || s === 0 || gone || hiddenPage()) return;
      var wait = (deadline - now()) % 1000;
      tickTimer = win.setTimeout(tick, (wait > 0 ? wait : 1000) + 5);
    }
    // setDeadline takes a remaining time in ms; anything but a finite number means no timer.
    function setDeadline(ms) {
      var t = now(), d = null;
      if (typeof ms === "number" && isFinite(ms)) d = t + Math.max(0, Math.round(ms));
      // A slightly later deadline is the same one, measured after more latency: keep it.
      if (d !== null && deadline !== null && deadline > t && d > deadline && d - deadline < DRIFT_MS) d = deadline;
      deadline = d;
    }
    // timing takes the countdown from the answer to request n, unless a newer request was
    // heard back from already.
    function timing(n, v) {
      if (n < timerSeq) return;
      timerSeq = n;
      setDeadline(v && v.connected === true && v.mode === "auto" ? v.autoInMs : null);
    }

    function renderConnection() {
      var had = !connected && group.contains && group.contains(doc.activeElement);
      group.hidden = !connected;
      if (o.hint) o.hint.hidden = !connected;
      if (o.offline) o.offline.hidden = connected;
      if (had && o.offline) o.offline.focus();
      if (o.onConnected) o.onConnected(connected, shown());
      tick();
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
      tick();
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
      if (!c) timing(n, null);
      if (n < connSeq) return;
      connSeq = n;
      setConnected(c);
      tick();
    }
    // take keeps a mode only if it is not older than what this page has. A message from another
    // tab carries only the mode.
    // A changed mode drops the countdown, which belonged to the old one; timing, or the other
    // tab's message, gives the new one's.
    function take(v, fromTab) {
      if (!valid(v)) return false;
      if (best && v.rev < best.rev) return false;
      var changed = !best || best.mode !== v.mode;
      best = { mode: v.mode, rev: v.rev };
      if (changed && v.mode === "leaving") dropActive();
      if (changed) setDeadline(fromTab && v.mode === "auto" ? v.autoInMs : null);
      if (changed) render();
      return true;
    }
    // answer takes the server's answer to request n: its mode by revision, its connection by
    // sequence. An answer that is not a valid {mode, rev} means not connected.
    function answer(n, v) {
      if (!valid(v)) { connection(n, false); return false; }
      var kept = take(v);
      timing(n, v);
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
        if (ok && bc) try { bc.postMessage(message()); } catch (e) {}
        // Only the latest choice speaks: an earlier one answered after it is not a failure.
        if (n === modeSeq) { want = null; latestOk = ok; }
        if (!connected) say("");
        else if (posting === 0) {
          say(latestOk ? "Slack mode: " + label(shown()) + "." : "Could not change the Slack mode; it is still " + label(shown()) + ".");
        }
        render();
      });
    }
    // message is what other tabs get after a change made here: the mode, its revision and, on
    // Auto with a timer, the time left.
    function message() {
      var m = { mode: best.mode, rev: best.rev };
      if (best.mode === "auto" && deadline !== null) m.autoInMs = Math.max(0, deadline - now());
      return m;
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
      tick();
      if (timer) win.clearInterval(timer);
      timer = win.setInterval(function () { beat(false); }, BEAT_MS);
      return beat(false);
    }
    function stop() {
      if (gone) return;
      gone = true;
      if (timer) win.clearInterval(timer);
      if (activeTimer) win.clearTimeout(activeTimer);
      if (tickTimer) win.clearTimeout(tickTimer);
      timer = activeTimer = tickTimer = 0; pendingActive = false;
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
    // Hidden, the countdown's tick stops; shown, it goes on from the deadline.
    doc.addEventListener("visibilitychange", function () { tick(); if (doc.visibilityState === "visible") beat(false); });
    try {
      bc = new win.BroadcastChannel("desk-channels");
      bc.onmessage = function (e) { take(e.data, true); };
    } catch (e) { bc = null; }
    render();
    renderConnection();

    return {
      start: start, stop: stop, setMode: setMode, mode: shown, id: function () { return id; },
      connected: function () { return connected; },
      countdown: countdown,
      watchFrame: watchFrame,
      recordInput: recordInput
    };
  }

  // clock gives whole seconds as m:ss, or h:mm:ss from an hour.
  function clock(secs) {
    secs = Math.max(0, Math.floor(secs));
    var h = Math.floor(secs / 3600), m = Math.floor(secs / 60) % 60, s = secs % 60;
    var ss = (s < 10 ? "0" : "") + s;
    return h ? h + ":" + (m < 10 ? "0" : "") + m + ":" + ss : m + ":" + ss;
  }
  // profileView is what the profile button and its dropdown show for a connection, a mode and
  // a countdown (whole seconds, or null). state: "off" (not connected), "auto" (no timer),
  // "timer", "auto-leave" (the countdown reached zero; still Auto) or "leaving" (chosen).
  // label and title change with the state only, never each second, so screen readers are not
  // read the countdown over and over; note is the dropdown's visible status line, or "".
  function profileView(on, mode, secs) {
    if (!on) return { state: "off", mode: "", time: "", label: "Profile", title: "Profile", note: "" };
    if (mode === "leaving") {
      return { state: "leaving", mode: "Leaving", time: "", label: "Profile, Slack notifications: Leaving",
        title: "Profile · Slack notifications: Leaving · Log out", note: "" };
    }
    if (typeof secs === "number" && secs <= 0) {
      return { state: "auto-leave", mode: "Leave (Auto)", time: "", label: "Profile, Slack notifications: Auto, now forwarding questions to Slack",
        title: "Profile · Slack notifications: Leave (Auto), forwarding questions to Slack · Log out", note: "Leave (Auto) · Forwarding questions to Slack" };
    }
    if (typeof secs === "number") {
      return { state: "timer", mode: "Auto", time: clock(secs), label: "Profile, Slack notifications: Auto, Slack forwarding on a timer",
        title: "Profile · Slack notifications: Auto, forwarding to Slack when the timer ends · Log out", note: "Slack forwarding in " + clock(secs) };
    }
    return { state: "auto", mode: "Auto", time: "", label: "Profile, Slack notifications: Auto",
      title: "Profile · Slack notifications: Auto · Log out", note: "" };
  }

  return { clock: clock, profileView: profileView, DRIFT_MS: DRIFT_MS, MODE_URL: MODE_URL, BEAT_URL: BEAT_URL, BEAT_MS: BEAT_MS, ACTIVE_MS: ACTIVE_MS, createSlackMode: createSlackMode };
});
