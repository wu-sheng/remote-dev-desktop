// The phone Send message bar on the desktop page. desktop.html carries this script inline (the
// page's policy runs inline script only); testdata/desktop-sendbar.test.js runs it under Node.
//
// On a phone, the send button of the dashboard's structured chat composer is small. The bar puts
// a large, labeled button under the dashboard, outside its frame, and a tap on it presses that
// same native button once: what is sent, queued, cleared and kept stays AoE's to decide, and the
// bar sends nothing anywhere itself. It stands for the one action the composer offers:
//
//   - with no turn running, AoE's Send message: the bar says "Send message";
//   - while a turn runs, the button beside Stop: "Send message into the current turn" (agents
//     that take a message mid-turn; the bar says "Send message"), or "Queue follow-up message"
//     (sent when the turn ends; the bar says "Queue message").
//
// Stop is never pressed, nor anything else. The bar shows:
//
//   - on phones only (a touch screen with no mouse or trackpad, at most PHONE_MAX px on its
//     short side), in portrait and in landscape; tablets and desktops keep the composer as is;
//   - for the composer of the session open in the dashboard, a page of this site, while that
//     composer has exactly one of those buttons: not while an approval or a question from the
//     agent waits, a dialog is open in the dashboard, a sent message is being edited, or a
//     panel or menu of the desktop is open;
//   - when the dashboard keeps at least MIN_ROOM px of height beside it.
//
// It shows its action as unavailable while the draft is empty or AoE cannot take the message:
// the composer is blocked, or the session is not connected (AoE's button would then hold the
// message until it is). It reads the composer's controls only (which buttons there are, their
// names and whether they are disabled), never the draft. With an on-screen keyboard up for the
// dashboard, the page is fitted to the visual viewport, so the bar sits on the keyboard under
// the composer.
//
// The bar's press on AoE's button is a script's click (isTrusted false), so the dashboard's own
// input listeners cannot take it for a person's. When a trusted tap or key press on the bar
// does press the native button, the bar reports it once through o.onSent(mode), right after the
// press; a tap the bar ignores (unavailable, still waiting, the composer changed) and a script's
// click on the bar report nothing.
(function (root, factory) {
  var api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskSendBar = api;
})(this, function () {
  "use strict";

  // AoE v1.27.0's composer (StructuredView's composer and its send buttons):
  //   div#conversation-composer-<session> > … > div[data-session-composer] >
  //     form[data-aui-composer-type="thread"] > … > div[data-testid="composer-actions"] >
  //       button[data-testid="plugin-composer-action"] …       plugins' actions, then either
  //       button[type="button"][aria-label="Send message"]     with no turn running, or
  //       button[aria-label="Stop"] and
  //       button[type="button"][data-tour="acp-queue-send"]    while a turn runs.
  // AoE v1.28.0 renders the same composer without the button's data-tour mark: while a turn
  // runs, composer-actions holds, besides the plugins' actions, a button[type="button"] named
  // Stop and one button[type="button"] named as one of TURN_NAMES (or, offline, TURN_OFFLINE).
  // Unmarked, that button counts only in exactly that pair.
  // Inactive session views and a collapsed composer are inert; approvals and the agent's
  // questions are alert dialogs; AoE's dialogs are aria-modal.
  var STOP_LABEL = "Stop", QUEUE_TOUR = "acp-queue-send", PLUGIN_ACTION = "plugin-composer-action";
  // The native buttons the bar stands for, by their exact names. ready is the title the button
  // has while it can take the message now; offline names are those it has while the session is
  // not connected. A name that is not here hides the bar.
  var SEND = { mode: "send", label: "Send message", verb: "send" };
  var STEER = { mode: "steer", label: "Send message", verb: "send" };
  var QUEUE = { mode: "queue", label: "Queue message", verb: "queue", ready: "Queue follow-up (sent when current turn ends), Enter" };
  var IDLE_NAMES = { "Send message": SEND };
  var IDLE_OFFLINE = /^(Pending until .+ is ready|Send while disconnected|Queue message until session resumes)$/;
  var TURN_NAMES = { "Send message into the current turn": STEER, "Queue follow-up message": QUEUE };
  var TURN_OFFLINE = /^(Pending until .+ is ready|Queue follow-up while disconnected, Enter)$/;
  var SESSION_PATH = /^\/session\/([^\/?#]+)/;
  var HIDDEN = '[inert], [aria-hidden="true"], [hidden]';
  // What takes the conversation from the composer: a dialog, an approval or a question from the
  // agent, or another composer (a sent message being edited).
  var ELSEWHERE = '[aria-modal="true"], [role="alertdialog"], form[data-aui-composer-type]';
  var TOASTS = '[data-testid="toast-list"]';

  var PHONE_MAX = 500;    // a phone's short side at most, CSS px; small tablets start at 600
  var MIN_ROOM = 220;     // the height the dashboard keeps at least, with the bar under it
  var BAR_GUESS = 64;     // the bar's height until it has been measured
  var KEYBOARD_MIN = 120; // what an on-screen keyboard takes off the visual viewport at least
  var SETTLE_MS = 1300;   // AoE holds an autocorrect replacement back from its draft for 1200 ms
  var IME_MS = 500;       // how long an input method gets to finish after the composer lets go
  var HOLD_MS = 2000;     // after a tap, how long the bar waits for AoE to take the message
  // What an unavailable action says (screen readers read it with the button), by its verb.
  var NOTE = {
    send: { empty: "Type a message to send", blocked: "Sending is unavailable right now",
      offline: "Sending is unavailable while the session is not connected", busy: "Sending…" },
    queue: { empty: "Type a message to queue", blocked: "Queuing is unavailable right now",
      offline: "Queuing is unavailable while the session is not connected", busy: "Queuing…" }
  };

  function media(win, q) {
    try { return !!(win.matchMedia && win.matchMedia(q).matches); } catch (e) { return false; }
  }
  // A phone: a touch screen with no fine pointer (AoE's own test for a phone's composer) whose
  // short side is at most PHONE_MAX px, so a phone turned to landscape still is one and a
  // tablet is not.
  function isPhone(win) {
    if (!media(win, "(pointer: coarse)") || media(win, "(any-pointer: fine)")) return false;
    var s = win.screen || {}, w = +s.width || 0, h = +s.height || 0;
    var side = w > 0 && h > 0 ? Math.min(w, h) : Math.min(+win.innerWidth || 0, +win.innerHeight || 0);
    return side > 0 && side <= PHONE_MAX;
  }

  function sessionOf(path) {
    var m = SESSION_PATH.exec(path || "");
    if (!m) return null;
    try { return decodeURIComponent(m[1]); } catch (e) { return null; }
  }

  // Laid out, not hidden by style, and not under inert, aria-hidden or hidden.
  function visible(el) {
    if (el.closest(HIDDEN) || !el.getClientRects().length) return false;
    var view = el.ownerDocument.defaultView, st = view && view.getComputedStyle ? view.getComputedStyle(el) : null;
    return !st || (st.visibility !== "hidden" && st.display !== "none");
  }
  // What a tap at the button's middle reaches is the button; the dashboard's toasts may pass over it.
  function onTop(el) {
    var doc = el.ownerDocument, r = el.getBoundingClientRect();
    if (!(r.width > 0 && r.height > 0) || typeof doc.elementFromPoint !== "function") return false;
    var hit = doc.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return !!hit && (hit === el || el.contains(hit) || !!(hit.closest && hit.closest(TOASTS)));
  }
  function isOff(b) { return b.disabled === true || b.getAttribute("aria-disabled") === "true"; }

  // The native button the composer offers now, with what it does: {button, action, offline},
  // or null when the composer's buttons are not one of AoE's sets (Send alone; v1.27.0's marked
  // button, beside Stop; v1.28.0's Stop and one unmarked button beside it) or the button has a
  // name the bar does not know.
  function nativeAction(actions) {
    // AoE 1.31 can put Dictate and the Send options dropdown alongside
    // the native action. Ignore only their idle controls. An open dropdown,
    // active dictation or any unfamiliar action still suppresses the bar.
    var options = false, dictate = false;
    var buttons = actions.querySelectorAll("button"), stops = [], turn = [], other = [], i;
    for (i = 0; i < buttons.length; i++) {
      var b = buttons[i];
      if (b.getAttribute("data-testid") === PLUGIN_ACTION) continue;
      if (b.getAttribute("type") === "button" && !b.hasAttribute("data-tour")) {
        var label = b.getAttribute("aria-label");
        if (label === "Send options" && b.getAttribute("aria-expanded") === "false" && !options) {
          options = true;
          continue;
        }
        if (label === "Dictate" && b.hasAttribute("data-main") && b.getAttribute("title") === "Dictate" && !dictate) {
          dictate = true;
          continue;
        }
      }
      if (b.getAttribute("data-tour") === QUEUE_TOUR) turn.push(b);
      else if ((b.getAttribute("aria-label") || "") === STOP_LABEL) stops.push(b);
      else other.push(b);
    }
    var button, name;
    if (!turn.length && !stops.length && other.length === 1) {
      button = other[0];
      name = button.getAttribute("aria-label") || "";
      if (IDLE_NAMES.hasOwnProperty(name)) return { button: button, action: IDLE_NAMES[name], offline: false };
      if (IDLE_OFFLINE.test(name)) return { button: button, action: SEND, offline: true };
      return null;
    }
    if (turn.length === 1 && stops.length <= 1 && !other.length) button = turn[0]; // v1.27.0
    else if (!turn.length && stops.length === 1 && other.length === 1 && stops[0].getAttribute("type") === "button" &&
      visible(stops[0])) button = other[0]; // v1.28.0: the one button beside a Stop on screen
    else return null;
    name = button.getAttribute("aria-label") || "";
    if (TURN_NAMES.hasOwnProperty(name)) {
      var action = TURN_NAMES[name];
      // AoE names its queue button the same while the session is not connected; only its
      // title then tells, and only while there is something to queue.
      return { button: button, action: action,
        offline: !!action.ready && !isOff(button) && button.getAttribute("title") !== action.ready };
    }
    if (TURN_OFFLINE.test(name)) return { button: button, action: QUEUE, offline: true };
    return null;
  }

  // The native action of a session's composer in the dashboard's document, as {composer, button,
  // action, kind, note}: composer is the session's chat composer when it is the one in use,
  // button the native button the bar may stand for, action what it does ({mode, label, verb}),
  // kind "ready" (it takes the message now), "empty" (no draft, or the composer is blocked) or
  // "offline" (the session is not connected), and note what an unavailable action says.
  function findSend(doc, session) {
    var out = { composer: null, button: null, action: null, kind: "", note: "" };
    var box = session ? doc.getElementById("conversation-composer-" + session) : null;
    if (!box) return out;
    var forms = box.querySelectorAll('form[data-aui-composer-type="thread"]');
    if (forms.length !== 1) return out;
    var form = forms[0], i;
    if (!form.closest("[data-session-composer]") || !visible(form)) return out;
    var elsewhere = doc.querySelectorAll(ELSEWHERE);
    for (i = 0; i < elsewhere.length; i++) if (elsewhere[i] !== form && visible(elsewhere[i])) return out;
    out.composer = form;
    var actions = form.querySelector('[data-testid="composer-actions"]');
    var found = actions ? nativeAction(actions) : null;
    if (!found) return out;
    var b = found.button, notes = NOTE[found.action.verb];
    if (b.getAttribute("type") !== "button" || !visible(b) || !onTop(b)) return out;
    if (found.offline) {
      out.kind = "offline";
      out.note = notes.offline;
    } else if (isOff(b)) {
      var input = form.querySelector("textarea");
      out.kind = "empty";
      out.note = input && input.disabled ? notes.blocked : notes.empty;
    } else out.kind = "ready";
    out.button = b;
    out.action = found.action;
    return out;
  }

  function editable(el) {
    if (!el || el.disabled === true) return false;
    if (el.isContentEditable === true || el.localName === "textarea") return true;
    return el.localName === "input" && !/^(button|checkbox|color|file|hidden|image|radio|range|reset|submit)$/i.test(el.getAttribute("type") || "");
  }
  // The visual viewport as {top, height} while an on-screen keyboard takes part of it for a
  // field in the dashboard's frame, else null. Pinch zoom shrinks it too; a zoomed page is left be.
  function keyboardBox(win, doc, frame, fdoc) {
    var vv = win.visualViewport;
    if (!vv || !(vv.height > 0) || Math.abs((+vv.scale || 1) - 1) > 0.01) return null;
    if ((+win.innerHeight || 0) - vv.height < KEYBOARD_MIN) return null;
    if (doc.activeElement !== frame || !editable(fdoc.activeElement)) return null;
    return { top: Math.max(0, Math.round(+vv.offsetTop || 0)), height: Math.floor(vv.height) };
  }

  function hiddenState(path) {
    return { show: false, enabled: false, note: "", fit: null, button: null, mode: "", label: SEND.label, verb: SEND.verb, path: path || "" };
  }

  // The bar's controller. o: {win, doc} (the desktop page), frame() (the dashboard's iframe),
  // stage (what holds it), bar, button, label and note (the bar's elements: label is the
  // button's text), blocked() (true while the desktop's own panels or menus are open), onSent(mode)
  // (a person's tap or key press on the bar pressed AoE's button: mode is "send", "steer" or
  // "queue") and now() (the clock, for tests).
  function createSendBar(o) {
    var win = o.win, doc = o.doc, bar = o.bar, btn = o.button, label = o.label, note = o.note;
    var now = o.now || function () { return Date.now(); };
    var state = hiddenState(), pending = null, settling = false, fitted = false, barHeight = 0;
    var watched = null, composing = null, replacedAt = 0, soonQueued = false, laterQueued = false;

    function frameDelay(fn) {
      if (typeof win.requestAnimationFrame === "function") win.requestAnimationFrame(fn);
      else win.setTimeout(fn, 16);
    }
    function soon() { if (!soonQueued) { soonQueued = true; frameDelay(function () { soonQueued = false; sync(); }); } }
    function later() { if (!laterQueued) { laterQueued = true; win.setTimeout(function () { laterQueued = false; sync(); }, 120); } }

    // The dashboard's document: when its controls change, and how its input methods are doing.
    // Only the kind of input is noted (an input method composing, an autocorrect replacement),
    // never what is typed.
    function watch(fdoc, fwin) {
      if (watched && watched.doc === fdoc) return;
      unwatch();
      var offs = [];
      function on(type, fn) {
        fdoc.addEventListener(type, fn, true);
        offs.push(function () { fdoc.removeEventListener(type, fn, true); });
      }
      on("compositionstart", function (e) { composing = e.target || fdoc; });
      on("compositionend", function () { composing = null; });
      // AoE keeps an autocorrect replacement out of its draft until the next input, a blur or
      // 1200 ms have passed.
      on("beforeinput", function (e) { replacedAt = e.inputType === "insertReplacementText" ? now() : 0; });
      on("focusout", function () { composing = null; replacedAt = 0; soon(); });
      on("focusin", soon);
      on("input", later);
      var mo = null;
      if (fwin && typeof fwin.MutationObserver === "function") {
        mo = new fwin.MutationObserver(later);
        mo.observe(fdoc.documentElement, { subtree: true, childList: true, attributes: true,
          attributeFilter: ["disabled", "aria-disabled", "aria-label", "title", "aria-expanded", "data-main", "aria-hidden", "aria-modal", "inert", "hidden", "role", "type", "data-tour"] });
      }
      watched = { doc: fdoc, offs: offs, mo: mo };
    }
    function unwatch() {
      if (!watched) return;
      watched.offs.forEach(function (off) { try { off(); } catch (e) {} });
      if (watched.mo) watched.mo.disconnect();
      watched = null; composing = null; replacedAt = 0;
    }

    // What the bar is to show now: {show, enabled, note, fit, button, mode, label, verb, path}.
    function read() {
      var s = hiddenState();
      if (!isPhone(win)) { unwatch(); return s; }
      var frame = o.frame(), fwin, fdoc;
      try {
        fwin = frame && frame.contentWindow;
        fdoc = frame && frame.contentDocument;
        if (!fwin || !fdoc || !fdoc.documentElement || fwin.location.origin !== win.location.origin) { unwatch(); return s; }
        s.path = fwin.location.pathname;
      } catch (e) { unwatch(); return s; } // a page of another site
      watch(fdoc, fwin);
      if (o.blocked && o.blocked()) return s;
      var found = findSend(fdoc, sessionOf(s.path));
      if (!found.composer) return s;
      var kb = keyboardBox(win, doc, frame, fdoc), top = o.stage ? +o.stage.offsetTop || 0 : 0;
      if ((kb ? kb.height : +win.innerHeight || 0) - top - (barHeight || BAR_GUESS) < MIN_ROOM) return s;
      s.fit = kb;
      if (!found.button) return s;
      s.show = true; s.button = found.button; s.enabled = found.kind === "ready"; s.note = found.note;
      s.mode = found.action.mode; s.label = found.action.label; s.verb = found.action.verb;
      return s;
    }

    // While the keyboard is up, the page takes the visual viewport (desktop.html, html.desk-kb):
    // the top bar, the dashboard and the bar on the keyboard, the composer between them.
    function fit(box) {
      var root = doc.documentElement;
      if (box) {
        root.style.setProperty("--desk-kb-top", box.top + "px");
        root.style.setProperty("--desk-kb-h", box.height + "px");
        if (!fitted) { fitted = true; root.classList.add("desk-kb"); }
      } else if (fitted) {
        fitted = false;
        root.classList.remove("desk-kb");
        root.style.removeProperty("--desk-kb-top");
        root.style.removeProperty("--desk-kb-h");
        if (win.scrollY && typeof win.scrollTo === "function") win.scrollTo(0, 0);
      }
    }

    function apply(s) {
      // A tap is done once AoE has taken the message (its button went off or away) or the wait is over.
      if (pending && (!s.show || s.button !== pending.button || !s.enabled || now() >= pending.until)) pending = null;
      var hadFocus = doc.activeElement === btn, busy = !!pending || settling, ready = s.show && s.enabled && !busy;
      state = s;
      fit(s.fit);
      if (bar.hidden !== !s.show) bar.hidden = !s.show;
      if (s.show && bar.offsetHeight > 0) barHeight = bar.offsetHeight;
      if (ready) { if (btn.hasAttribute("aria-disabled")) btn.removeAttribute("aria-disabled"); }
      else if (btn.getAttribute("aria-disabled") !== "true") btn.setAttribute("aria-disabled", "true");
      if (s.show && label && label.textContent !== s.label) label.textContent = s.label;
      var text = s.show && busy ? NOTE[s.verb].busy : s.note || "";
      if (note.textContent !== text) note.textContent = text;
      // A bar that goes while its button has the focus hands the focus to the dashboard.
      if (hadFocus && !s.show) {
        try { o.frame().focus({ preventScroll: true }); } catch (e) {}
      }
    }

    function sync() {
      var s;
      try { s = read(); } catch (e) { s = hiddenState(); }
      apply(s);
      return s;
    }

    // The same native action, ready, in the same session.
    function same(a, b) { return a.show && a.enabled && b.show && b.enabled && a.button === b.button && a.mode === b.mode && a.path === b.path; }

    // A tap or a key press on the bar's button: once the dashboard has taken in what was typed,
    // AoE's own button is pressed once, if it is still what the bar showed: the same session's
    // button, for the same action, ready. trusted says the press came from a person.
    function activate(trusted) {
      if (pending || settling) return;
      var shown = state, s = sync();
      if (!same(shown, s)) return;
      var send = s.button, form = send.closest("form"), fdoc = send.ownerDocument;
      settling = true;
      apply(s);
      // A tap on AoE's own button takes the focus from the composer, which ends an input
      // method's composition, so the word being composed is part of the message. The bar
      // leaves the focus be, except then.
      var ime = !!(composing && form && form.contains(composing));
      if (ime) {
        var active = fdoc.activeElement;
        if (active && form.contains(active) && typeof active.blur === "function") active.blur();
      }
      var start = now();
      (function wait() {
        var t = now();
        if ((ime && composing && t - start < IME_MS) || (replacedAt && t - replacedAt < SETTLE_MS)) {
          win.setTimeout(wait, 50);
          return;
        }
        frameDelay(function () {
          win.setTimeout(function () {
            settling = false;
            var cur = sync();
            if (!same(s, cur)) return;
            pending = { button: send, until: now() + HOLD_MS };
            apply(cur);
            send.click(); // AoE's own button, once
            if (trusted && typeof o.onSent === "function") {
              try { o.onSent(cur.mode); } catch (e) {}
            }
            later();
          }, 0);
        });
      })();
    }

    // A tap leaves the focus where it is: in the composer, with the keyboard up.
    btn.addEventListener("mousedown", function (e) { e.preventDefault(); });
    btn.addEventListener("click", function (e) {
      e.preventDefault();
      if (btn.getAttribute("aria-disabled") !== "true") activate(e.isTrusted === true);
    });
    win.addEventListener("resize", soon);
    win.addEventListener("orientationchange", soon);
    win.addEventListener("popstate", later);
    if (win.visualViewport && typeof win.visualViewport.addEventListener === "function") {
      win.visualViewport.addEventListener("resize", soon);
      win.visualViewport.addEventListener("scroll", soon);
    }
    // The desktop's panels and menus open and close on clicks and keys.
    doc.addEventListener("click", later, true);
    doc.addEventListener("keydown", later, true);
    ["(pointer: coarse)", "(any-pointer: fine)"].forEach(function (q) {
      try {
        var m = win.matchMedia && win.matchMedia(q);
        if (m && typeof m.addEventListener === "function") m.addEventListener("change", soon);
      } catch (e) {}
    });

    return { sync: sync, state: function () { return state; } };
  }

  return {
    PHONE_MAX: PHONE_MAX,
    MIN_ROOM: MIN_ROOM,
    SETTLE_MS: SETTLE_MS,
    HOLD_MS: HOLD_MS,
    NOTE: NOTE,
    isPhone: isPhone,
    sessionOf: sessionOf,
    findSend: findSend,
    keyboardBox: keyboardBox,
    createSendBar: createSendBar
  };
});
