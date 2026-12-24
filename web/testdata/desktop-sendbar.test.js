// Tests of the desktop's phone Send message bar (../desktop-sendbar.js): when it shows, which of
// AoE's composer buttons it stands for and how it labels them, and that a tap presses that native
// button once. The dashboard is a fake DOM shaped like AoE v1.27.0's and v1.28.0's structured
// views; nothing is fetched or sent, and the draft is never read (reading it throws).
// Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const S = require("../desktop-sendbar.js");
const { Window, makeEvent, tick } = require("./fakedom.js");

const ORIGIN = "https://desk.example";
const SID = "a1b2c3d4e5f60718", OTHER = "0f1e2d3c4b5a6978";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const settle = () => tick(6);

// Elements are compared by identity and named by scalars only. A failed assert.equal on two
// fake elements makes Node inspect them 1000 levels deep, and their links to parents,
// documents, windows and frames turn that into a walk that runs out of memory.
function named(x) {
  if (x === null || x === undefined) return String(x);
  if (x.nodeType === 9) return "#document";
  if (x.nodeType !== 1) return typeof x;
  const id = x.getAttribute("id"), label = x.getAttribute("aria-label"), tour = x.getAttribute("data-tour");
  return "<" + x.localName + (id ? "#" + id : "") + (label ? ' aria-label="' + label + '"' : "") + (tour ? ' data-tour="' + tour + '"' : "") + ">";
}
function is(actual, expected, msg) {
  assert.ok(actual === expected, (msg ? msg + ": " : "") + named(actual) + " is not " + named(expected));
}
function isNot(actual, other, msg) {
  assert.ok(actual !== other, (msg ? msg + ": " : "") + "still " + named(actual));
}

function mk(doc, tag, attrs, parent) {
  const e = doc.createElement(tag);
  Object.entries(attrs || {}).forEach(([k, v]) => e.setAttribute(k, v));
  if (parent) parent.appendChild(e);
  return e;
}

// The desktop page on a device: matchMedia, the screen, the viewport and the page's elements.
function desk(opt) {
  opt = Object.assign({ coarse: true, fine: false, screen: [390, 844], inner: [390, 844] }, opt);
  const win = new Window({ origin: ORIGIN, path: "/desktop" });
  const queries = { "(pointer: coarse)": () => opt.coarse, "(any-pointer: fine)": () => opt.fine };
  win.matchMedia = (q) => ({ matches: queries[q] ? queries[q]() : false, addEventListener() {} });
  win.screen = { width: opt.screen[0], height: opt.screen[1] };
  win.innerWidth = opt.inner[0];
  win.innerHeight = opt.inner[1];
  win.visualViewport = { height: opt.inner[1], offsetTop: 0, scale: 1, addEventListener() {} };
  win.requestAnimationFrame = (fn) => setTimeout(fn, 0);
  const doc = win.document;
  const stage = mk(doc, "div", { id: "stage" }, doc.body);
  stage.offsetTop = 91; // the top bar, with an iPhone's safe area
  const frame = mk(doc, "iframe", { id: "app" }, stage);
  const bar = mk(doc, "div", { id: "sendBar", role: "toolbar", hidden: "" }, doc.body);
  bar.offsetHeight = 64;
  const btn = mk(doc, "button", { id: "sendBarBtn", type: "button", "aria-disabled": "true", "aria-describedby": "sendBarNote" }, bar);
  const label = mk(doc, "span", { id: "sendBarLabel" }, btn);
  label.textContent = "Send message";
  const note = mk(doc, "span", { id: "sendBarNote" }, bar);
  let blocked = false, t = 1000;
  const sent = []; // what onSent reported, in order
  const sb = S.createSendBar({ win, doc, frame: () => doc.getElementById("app"), stage, bar, button: btn, label, note,
    blocked: () => blocked, now: () => t, onSent: "onSent" in opt ? opt.onSent : (mode) => sent.push(mode) });
  return { win, doc, opt, stage, frame, bar, btn, label, note, sb, sent,
    block(v) { blocked = v; }, advance(ms) { t += ms; },
    fwin() { return doc.getElementById("app").contentWindow; }, fdoc() { return doc.getElementById("app").contentDocument; },
    go(p) { doc.getElementById("app").contentWindow._setURL(ORIGIN + p); } };
}

// A session's structured view in the dashboard, as AoE v1.27.0 renders it: the session's view
// (inert and aria-hidden when another session's is shown), its composer box, the composer form
// with its textarea and, in composer-actions, plugin actions and either Send message (idle) or
// Stop and the button beside it (busy). With marked: false, as v1.28.0 renders it: the button
// beside Stop has no data-tour mark. Clicking a native button counts, and, as AoE does once it
// has taken the message, empties the draft (its button goes off).
function aoe(fdoc, sid, opt) {
  opt = Object.assign({ busy: false, marked: true, label: null, title: null, disabled: false, blocked: false, plugins: 0,
    collapsed: false, inactive: false, clears: true }, opt);
  const view = mk(fdoc, "div", {}, fdoc.body);
  setActive(view, !opt.inactive);
  const box = mk(fdoc, "div", { id: "conversation-composer-" + sid }, view);
  const inner = mk(fdoc, "div", opt.collapsed ? { inert: "" } : {}, box);
  const sc = mk(fdoc, "div", { "data-session-composer": "true", "data-tour": "acp-composer" }, inner);
  const form = mk(fdoc, "form", { "data-aui-composer-type": "thread" }, sc);
  const ta = mk(fdoc, "textarea", { name: "input", rows: "2" }, form);
  if (opt.blocked) ta.disabled = true;
  const draft = { reads: 0 };
  Object.defineProperty(ta, "value", {
    get() { draft.reads++; throw new Error("the draft was read"); },
    set() { draft.reads++; throw new Error("the draft was written"); },
  });
  const footer = mk(fdoc, "div", { "data-testid": "composer-footer" }, form);
  const actions = mk(fdoc, "div", { "data-testid": "composer-actions" }, footer);
  const clicks = { send: 0, stop: 0, plugin: 0 };
  for (let i = 0; i < opt.plugins; i++) {
    const p = mk(fdoc, "button", { type: "button", "aria-label": "Plugin " + i, "data-testid": "plugin-composer-action" }, actions);
    p._rect = { left: 100 + 50 * i, top: 700, width: 40, height: 32 };
    p.addEventListener("click", () => clicks.plugin++);
  }
  let stop = null, send;
  if (opt.busy) {
    stop = mk(fdoc, "button", { type: "button", "aria-label": "Stop", title: "Stop the agent" }, actions);
    stop._rect = { left: 250, top: 700, width: 70, height: 32 };
    stop.addEventListener("click", () => clicks.stop++);
    send = mk(fdoc, "button", Object.assign({ type: "button", "aria-label": opt.label || "Queue follow-up message",
      title: opt.title || (opt.disabled ? "Type a message to queue" : "Queue follow-up (sent when current turn ends), Enter") },
    opt.marked ? { "data-tour": "acp-queue-send" } : {}), actions);
  } else {
    send = mk(fdoc, "button", { type: "button", "aria-label": opt.label || "Send message",
      title: opt.title || (opt.disabled ? "Type a message to send" : "Send, Enter") }, actions);
  }
  send._rect = { left: 330, top: 700, width: 40, height: 32 };
  send.disabled = opt.disabled;
  send.addEventListener("click", () => { clicks.send++; if (opt.clears) send.disabled = true; });
  return { view, box, inner, form, ta, actions, send, stop, clicks, draft };
}
// AoE shows one session's view and keeps the others in the background, as oF renders them.
function setActive(view, on) {
  if (on) {
    view.removeAttribute("aria-hidden"); view.removeAttribute("inert");
    view.style.visibility = ""; view.style.pointerEvents = "";
  } else {
    view.setAttribute("aria-hidden", "true"); view.setAttribute("inert", "");
    view.style.visibility = "hidden"; view.style.pointerEvents = "none";
  }
}

// The desktop page with the session open in the dashboard.
function open(opt, deskOpt) {
  const d = desk(deskOpt);
  d.go("/session/" + SID);
  const c = aoe(d.fdoc(), SID, opt);
  d.sb.sync();
  return Object.assign(d, { c });
}
function shown(d) { return !d.bar.hidden; }
function enabled(d) { return d.btn.getAttribute("aria-disabled") !== "true"; }
function tap(d) {
  const down = makeEvent("mousedown");
  d.btn.dispatchEvent(down);
  d.btn.click();
  return down;
}

// A person's tap: a trusted mousedown and click, as a finger on the bar's button gives.
function touch(d) {
  d.btn.dispatchEvent(makeEvent("mousedown", { isTrusted: true }));
  d.btn.dispatchEvent(makeEvent("click", { isTrusted: true, detail: 1 }));
}
// A person's Enter or Space on the focused button: a trusted click with no pointer.
function key(d) {
  d.btn.focus();
  d.btn.dispatchEvent(makeEvent("click", { isTrusted: true, detail: 0 }));
}

// ---- phones, tablets, desktops ------------------------------------------------------------

test("phones only: touch with no fine pointer, short side at most 500 px, either way up", () => {
  const w = (coarse, fine, screen, inner) => {
    const win = { matchMedia: (q) => ({ matches: q === "(pointer: coarse)" ? coarse : q === "(any-pointer: fine)" ? fine : false }),
      screen: screen && { width: screen[0], height: screen[1] }, innerWidth: inner[0], innerHeight: inner[1] };
    return S.isPhone(win);
  };
  assert.equal(w(true, false, [390, 844], [390, 844]), true, "iPhone, portrait");
  assert.equal(w(true, false, [390, 844], [844, 390]), true, "iPhone, landscape");
  assert.equal(w(true, false, [932, 430], [932, 430]), true, "a screen reported landscape");
  assert.equal(w(true, false, [412, 915], [412, 915]), true, "Android phone");
  assert.equal(w(true, false, null, [375, 667]), true, "no screen: the viewport");
  assert.equal(w(true, false, [744, 1133], [744, 1133]), false, "iPad mini");
  assert.equal(w(true, false, [820, 1180], [1180, 820]), false, "iPad, landscape");
  assert.equal(w(true, true, [390, 844], [390, 844]), false, "a phone-sized window with a mouse");
  assert.equal(w(false, true, [1920, 1080], [400, 800]), false, "a narrow desktop window");
  assert.equal(w(true, true, [1366, 768], [1366, 768]), false, "a touch screen laptop");
  assert.equal(S.isPhone({}), false, "no matchMedia");
});

test("tablets and desktops keep the native composer: no bar", () => {
  for (const o of [{ fine: true }, { coarse: false, fine: true, screen: [1920, 1080], inner: [420, 900] }, { screen: [820, 1180], inner: [820, 1180] }]) {
    const d = open({}, o);
    assert.equal(shown(d), false, JSON.stringify(o));
    assert.equal(d.doc.documentElement.classList.contains("desk-kb"), false);
  }
});

test("session paths", () => {
  assert.equal(S.sessionOf("/session/" + SID), SID);
  assert.equal(S.sessionOf("/session/a%2Fb/diff"), "a/b");
  assert.equal(S.sessionOf("/session/%E0%A4%A"), null);
  assert.equal(S.sessionOf("/"), null);
  assert.equal(S.sessionOf("/settings/session/x"), null);
});

// ---- which native button, and how the bar names it ----------------------------------------

test("idle: AoE's Send message, ready or empty or blocked", () => {
  const win = new Window({ origin: ORIGIN });
  const fdoc = win.document;
  let c = aoe(fdoc, SID, { plugins: 2 });
  let f = S.findSend(fdoc, SID);
  is(f.button, c.send);
  assert.deepEqual([f.kind, f.action.mode, f.action.label, f.note], ["ready", "send", "Send message", ""]);
  c.send.disabled = true;
  f = S.findSend(fdoc, SID);
  assert.deepEqual([f.kind, f.note], ["empty", "Type a message to send"]);
  c.ta.disabled = true; // blocked: AoE disables the textarea and its button
  assert.deepEqual([S.findSend(fdoc, SID).kind, S.findSend(fdoc, SID).note], ["empty", "Sending is unavailable right now"]);
  c.view.remove();
  c = aoe(fdoc, SID, { disabled: true });
  c.send.removeAttribute("disabled");
  c.send.setAttribute("aria-disabled", "true");
  assert.equal(S.findSend(fdoc, SID).kind, "empty", "aria-disabled counts as off");
});

test("idle while the session is not connected: shown unavailable, never pressed", () => {
  for (const label of ["Queue message until session resumes", "Send while disconnected", "Pending until Claude is ready"]) {
    const win = new Window({ origin: ORIGIN });
    aoe(win.document, SID, { label });
    const f = S.findSend(win.document, SID);
    assert.deepEqual([f.kind, f.action.label, f.note], ["offline", "Send message", "Sending is unavailable while the session is not connected"], label);
  }
});

test("busy: the queue button beside Stop is Queue message, never Stop", () => {
  const win = new Window({ origin: ORIGIN });
  const fdoc = win.document;
  let c = aoe(fdoc, SID, { busy: true, plugins: 1 });
  let f = S.findSend(fdoc, SID);
  is(f.button, c.send);
  isNot(f.button, c.stop, "Stop");
  assert.deepEqual([f.kind, f.action.mode, f.action.label], ["ready", "queue", "Queue message"]);
  c.send.disabled = true;
  c.send.setAttribute("title", "Type a message to queue");
  f = S.findSend(fdoc, SID);
  assert.deepEqual([f.kind, f.note], ["empty", "Type a message to queue"]);
  // Disconnected, AoE keeps the name and says it in the title: it would hold the message.
  c.send.disabled = false;
  c.send.setAttribute("title", "Queue follow-up, will send on resume, Enter");
  f = S.findSend(fdoc, SID);
  assert.deepEqual([f.kind, f.note], ["offline", "Queuing is unavailable while the session is not connected"]);
  c.send.setAttribute("title", "Something else");
  assert.equal(S.findSend(fdoc, SID).kind, "offline", "a title the bar does not know is not ready");
  for (const label of ["Pending until Codex is ready", "Queue follow-up while disconnected, Enter"]) {
    c.view.remove();
    c = aoe(fdoc, SID, { busy: true, label, title: label });
    f = S.findSend(fdoc, SID);
    assert.deepEqual([f.kind, f.action.label], ["offline", "Queue message"], label);
  }
});

test("busy: Send message into the current turn is Send message", () => {
  const win = new Window({ origin: ORIGIN });
  const c = aoe(win.document, SID, { busy: true, label: "Send message into the current turn", title: "Send into the current turn, Enter" });
  const f = S.findSend(win.document, SID);
  is(f.button, c.send);
  assert.deepEqual([f.kind, f.action.mode, f.action.label], ["ready", "steer", "Send message"]);
  c.send.disabled = true;
  assert.deepEqual([S.findSend(win.document, SID).kind, S.findSend(win.document, SID).note], ["empty", "Type a message to send"]);
});

test("any other set of composer buttons is left alone", () => {
  const cases = {
    "Stop alone": (c) => c.send.remove(),
    "two Stops": (c) => mk(c.form.ownerDocument, "button", { type: "button", "aria-label": "Stop" }, c.actions),
    "an unknown button beside them": (c) => mk(c.form.ownerDocument, "button", { type: "button", "aria-label": "Retry" }, c.actions),
    "an unknown name on the queue button": (c) => c.send.setAttribute("aria-label", "Queue follow-up"),
    "a submit button": (c) => c.send.setAttribute("type", "submit"),
    "Stop marked as the queue button": (c) => { c.send.remove(); c.stop.setAttribute("data-tour", "acp-queue-send"); },
  };
  for (const [name, change] of Object.entries(cases)) {
    const win = new Window({ origin: ORIGIN });
    const c = aoe(win.document, SID, { busy: true });
    change(c);
    is(S.findSend(win.document, SID).button, null, name);
  }
  const idle = {
    "idle Send renamed": (c) => c.send.setAttribute("aria-label", "Send"),
    "idle Send with the tour mark and no Stop is the queue button": (c) => c.send.setAttribute("data-tour", "acp-queue-send"),
    "two idle buttons": (c) => mk(c.form.ownerDocument, "button", { type: "button", "aria-label": "Send message" }, c.actions),
    "no actions": (c) => c.actions.remove(),
  };
  for (const [name, change] of Object.entries(idle)) {
    const win = new Window({ origin: ORIGIN });
    const c = aoe(win.document, SID);
    change(c);
    is(S.findSend(win.document, SID).button, null, name);
  }
});

const MIDTURN = [["Queue follow-up message", "queue", "Queue message", "Queue follow-up (sent when current turn ends), Enter", "Type a message to queue"],
  ["Send message into the current turn", "steer", "Send message", "Send into the current turn, Enter", "Type a message to send"]];

test("busy on AoE v1.28.0: the unmarked button paired with Stop, ready or empty", () => {
  for (const [label, mode, barLabel, title, emptyNote] of MIDTURN) {
    for (const plugins of [0, 2]) {
      const name = label + ", " + plugins + " plugins";
      const win = new Window({ origin: ORIGIN });
      const fdoc = win.document;
      const c = aoe(fdoc, SID, { busy: true, marked: false, label, title, plugins });
      assert.equal(c.send.hasAttribute("data-tour"), false, name);
      let f = S.findSend(fdoc, SID);
      is(f.button, c.send, name);
      isNot(f.button, c.stop, name + ": Stop");
      assert.deepEqual([f.kind, f.action.mode, f.action.label, f.note], ["ready", mode, barLabel, ""], name);
      c.send.disabled = true;
      f = S.findSend(fdoc, SID);
      is(f.button, c.send, name + ", empty");
      assert.deepEqual([f.kind, f.note], ["empty", emptyNote], name);
      c.ta.disabled = true;
      assert.equal(S.findSend(fdoc, SID).kind, "empty", name + ", blocked");
    }
  }
  // Stop listed after the button pairs as well.
  const win = new Window({ origin: ORIGIN });
  const c = aoe(win.document, SID, { busy: true, marked: false });
  c.actions.appendChild(c.stop);
  is(S.findSend(win.document, SID).button, c.send, "Stop after the button");
});

test("busy on AoE v1.28.0 while the session is not connected: shown unavailable", () => {
  const win = new Window({ origin: ORIGIN });
  const fdoc = win.document;
  let c = aoe(fdoc, SID, { busy: true, marked: false, title: "Queue follow-up, will send on resume, Enter" });
  let f = S.findSend(fdoc, SID);
  is(f.button, c.send);
  assert.deepEqual([f.kind, f.action.label, f.note], ["offline", "Queue message", "Queuing is unavailable while the session is not connected"]);
  c.send.setAttribute("title", "Something else");
  assert.equal(S.findSend(fdoc, SID).kind, "offline", "a title the bar does not know is not ready");
  for (const label of ["Pending until Codex is ready", "Pending until Kiro is ready", "Queue follow-up while disconnected, Enter"]) {
    c.view.remove();
    c = aoe(fdoc, SID, { busy: true, marked: false, label, title: label });
    f = S.findSend(fdoc, SID);
    is(f.button, c.send, label);
    assert.deepEqual([f.kind, f.action.label], ["offline", "Queue message"], label);
  }
});

test("busy on AoE v1.28.0: any other set of unmarked buttons is left alone", () => {
  const add = (c, attrs) => mk(c.form.ownerDocument, "button", Object.assign({ type: "button" }, attrs), c.actions);
  const cases = {
    "Stop alone": (c) => c.send.remove(),
    "no Stop": (c) => c.stop.remove(),
    "two Stops": (c) => add(c, { "aria-label": "Stop" }),
    "the other mid-turn button too": (c) => add(c, { "aria-label": c.send.getAttribute("aria-label") === "Queue follow-up message" ?
      "Send message into the current turn" : "Queue follow-up message" }),
    "the same mid-turn button twice": (c) => add(c, { "aria-label": c.send.getAttribute("aria-label") }),
    "an idle Send beside them": (c) => add(c, { "aria-label": "Send message" }),
    "an unknown button beside them": (c) => add(c, { "aria-label": "Retry" }),
    "a nameless button beside them": (c) => add(c, {}),
    "a marked queue button beside them": (c) => add(c, { "aria-label": "Queue follow-up message", "data-tour": "acp-queue-send" }),
    "idle Send beside Stop": (c) => c.send.setAttribute("aria-label", "Send message"),
    "a shortened name": (c) => c.send.setAttribute("aria-label", "Queue follow-up"),
    "a name in another case": (c) => c.send.setAttribute("aria-label", c.send.getAttribute("aria-label").toLowerCase()),
    "a name with a trailing space": (c) => c.send.setAttribute("aria-label", c.send.getAttribute("aria-label") + " "),
    "a name with a period": (c) => c.send.setAttribute("aria-label", c.send.getAttribute("aria-label") + "."),
    "no name, only the title": (c) => c.send.removeAttribute("aria-label"),
    "the mid-turn button is a plugin action": (c) => c.send.setAttribute("data-testid", "plugin-composer-action"),
    "a plugin action named Stop is no Stop": (c) => c.stop.setAttribute("data-testid", "plugin-composer-action"),
    "Stop named in its title only": (c) => c.stop.removeAttribute("aria-label"),
    "Stop renamed": (c) => c.stop.setAttribute("aria-label", "Stop the agent"),
    "a submit Stop": (c) => c.stop.setAttribute("type", "submit"),
    "Stop with no type": (c) => c.stop.removeAttribute("type"),
    "Stop hidden": (c) => c.stop.setAttribute("hidden", ""),
    "Stop not laid out": (c) => { c.stop.style.display = "none"; },
    "Stop invisible": (c) => { c.stop.style.visibility = "hidden"; },
    "Stop aria-hidden": (c) => c.stop.setAttribute("aria-hidden", "true"),
    "a submit mid-turn button": (c) => c.send.setAttribute("type", "submit"),
    "the mid-turn button not laid out": (c) => { c.send.style.display = "none"; },
    "Stop marked as the queue button": (c) => { c.send.remove(); c.stop.setAttribute("data-tour", "acp-queue-send"); },
    "the mid-turn button named Stop": (c) => c.send.setAttribute("aria-label", "Stop"),
  };
  for (const [label] of MIDTURN) {
    for (const [name, change] of Object.entries(cases)) {
      const win = new Window({ origin: ORIGIN });
      const c = aoe(win.document, SID, { busy: true, marked: false, label, plugins: 1 });
      is(S.findSend(win.document, SID).button, c.send, label + ", before: " + name);
      change(c);
      const f = S.findSend(win.document, SID);
      is(f.button, null, label + ": " + name);
      isNot(f.button, c.stop, label + ": " + name + ": Stop");
    }
  }
});

test("only the open session's composer, in use and on screen", () => {
  const win = new Window({ origin: ORIGIN });
  const fdoc = win.document;
  const other = aoe(fdoc, OTHER, { inactive: true });
  is(S.findSend(fdoc, SID).composer, null, "the open session has no composer (a terminal session)");
  is(S.findSend(fdoc, OTHER).composer, null, "a session kept in the background");
  is(S.findSend(fdoc, null).composer, null, "no session open");
  other.view.remove();
  const c = aoe(fdoc, SID);
  is(S.findSend(fdoc, SID).button, c.send);
  c.inner.setAttribute("inert", ""); // the composer collapsed
  is(S.findSend(fdoc, SID).composer, null, "collapsed");
  c.inner.removeAttribute("inert");
  c.view.style.visibility = "hidden"; // a phone's other tab (AoE's invisible)
  is(S.findSend(fdoc, SID).composer, null, "another tab");
  c.view.style.visibility = "";
  c.view.style.display = "none";
  is(S.findSend(fdoc, SID).composer, null, "not laid out");
  c.view.style.display = "";
  is(S.findSend(fdoc, SID).button, c.send);
});

test("approvals, the agent's questions, dialogs and message edits take over: no bar", () => {
  for (const [name, attrs] of [["approval", { role: "alertdialog", "aria-label": "Approval needed: Bash" }],
    ["question", { role: "alertdialog", "aria-label": "Question from the agent" }],
    ["dialog", { role: "dialog", "aria-modal": "true" }],
    ["edit", { "data-aui-composer-type": "edit" }]]) {
    const win = new Window({ origin: ORIGIN });
    const fdoc = win.document;
    const c = aoe(fdoc, SID);
    const e = mk(fdoc, name === "edit" ? "form" : "div", attrs, c.view);
    is(S.findSend(fdoc, SID).composer, null, name);
    e.setAttribute("hidden", "");
    is(S.findSend(fdoc, SID).button, c.send, name + " gone");
  }
  // One waiting in a session kept in the background says nothing about this one.
  const win = new Window({ origin: ORIGIN });
  const bg = aoe(win.document, OTHER, { inactive: true });
  mk(win.document, "div", { role: "alertdialog" }, bg.view);
  const c = aoe(win.document, SID);
  is(S.findSend(win.document, SID).button, c.send, "an approval in the background");
});

test("a button something else covers is not stood for; the dashboard's toasts may pass over it", () => {
  const win = new Window({ origin: ORIGIN });
  const fdoc = win.document;
  const c = aoe(fdoc, SID);
  const toasts = mk(fdoc, "div", { "data-testid": "toast-list" }, fdoc.body);
  const toast = mk(fdoc, "div", { role: "status" }, toasts);
  toast._rect = { left: 200, top: 680, width: 190, height: 60 };
  is(S.findSend(fdoc, SID).button, c.send, "under a toast");
  const sheet = mk(fdoc, "div", {}, fdoc.body);
  sheet._rect = { left: 0, top: 500, width: 390, height: 344 };
  const f = S.findSend(fdoc, SID);
  is(f.button, null, "under a sheet");
  is(f.composer, c.form, "the composer is still the one in use");
  sheet.remove();
  c.send._rect = null;
  is(S.findSend(fdoc, SID).button, null, "not laid out");
});

// ---- the bar --------------------------------------------------------------------------------

test("the bar shows the composer's action under the dashboard, labeled, and follows it", async () => {
  const d = open({ disabled: true });
  assert.equal(shown(d), true);
  assert.equal(enabled(d), false, "an empty draft");
  assert.equal(d.label.textContent, "Send message");
  assert.equal(d.note.textContent, "Type a message to send");
  d.c.send.disabled = false; // typed
  d.sb.sync();
  assert.equal(enabled(d), true);
  assert.equal(d.note.textContent, "");
  // A turn starts: AoE swaps Send for Stop and Queue follow-up.
  d.c.view.remove();
  const busy = aoe(d.fdoc(), SID, { busy: true });
  d.sb.sync();
  assert.deepEqual([shown(d), enabled(d), d.label.textContent], [true, true, "Queue message"]);
  busy.send.setAttribute("aria-label", "Send message into the current turn");
  d.sb.sync();
  assert.equal(d.label.textContent, "Send message");
  busy.send.setAttribute("aria-label", "Queue follow-up message");
  busy.send.setAttribute("title", "Queue follow-up, will send on resume, Enter");
  d.sb.sync();
  assert.deepEqual([shown(d), enabled(d), d.label.textContent, d.note.textContent],
    [true, false, "Queue message", "Queuing is unavailable while the session is not connected"]);
  // The frame changes on its own: the bar follows without being asked.
  busy.send.setAttribute("aria-label", "Bogus");
  d.win.dispatchEvent(makeEvent("resize"));
  await settle();
  assert.equal(shown(d), false);
});

test("a tap presses the native button once, and the focus stays in the composer", async () => {
  const d = open();
  d.frame.focus();
  d.c.ta.focus();
  const down = tap(d);
  assert.equal(down.defaultPrevented, true, "the bar's button does not take the focus");
  assert.equal(d.c.clicks.send, 0, "not before the dashboard has taken in what was typed");
  assert.equal(d.note.textContent, "Sending…");
  await settle();
  assert.deepEqual(d.c.clicks, { send: 1, stop: 0, plugin: 0 });
  is(d.doc.activeElement, d.frame, "the desktop's focus");
  is(d.fdoc().activeElement, d.c.ta, "the dashboard's focus");
  assert.equal(d.c.draft.reads, 0, "the draft is never read");
  d.sb.sync();
  assert.equal(enabled(d), false, "AoE emptied the draft");
  tap(d);
  await settle();
  assert.equal(d.c.clicks.send, 1, "nothing to send");
  d.c.send.disabled = false; // typed again
  d.sb.sync();
  tap(d);
  await settle();
  assert.equal(d.c.clicks.send, 2);
});

test("taps in a row press once; a key press works like a tap", async () => {
  const d = open({ clears: false }); // AoE has not taken the message yet
  tap(d); tap(d); tap(d);
  await settle();
  assert.equal(d.c.clicks.send, 1);
  tap(d);
  await settle();
  assert.equal(d.c.clicks.send, 1, "the first tap is still waiting for AoE");
  d.advance(S.HOLD_MS);
  d.sb.sync();
  d.btn.focus();
  d.btn.dispatchEvent(makeEvent("click", { detail: 0 })); // Enter or Space on the focused button
  await settle();
  assert.equal(d.c.clicks.send, 2);
});

test("busy: a tap queues through AoE's own queue button and never presses Stop", async () => {
  for (const marked of [true, false]) {
    for (const [label, , barLabel] of MIDTURN) {
      const name = label + (marked ? ", v1.27.0" : ", v1.28.0");
      const d = open({ busy: true, marked, label, plugins: 1 });
      assert.deepEqual([shown(d), enabled(d), d.label.textContent], [true, true, barLabel], name);
      tap(d); tap(d);
      await settle();
      assert.deepEqual(d.c.clicks, { send: 1, stop: 0, plugin: 0 }, name);
      tap(d);
      await settle();
      assert.deepEqual(d.c.clicks, { send: 1, stop: 0, plugin: 0 }, name + ": AoE emptied the draft");
    }
  }
});

test("busy on AoE v1.28.0: dialogs, approvals, edits and overlays take over; nothing is pressed", async () => {
  const takeovers = {
    approval: (c) => mk(c.form.ownerDocument, "div", { role: "alertdialog", "aria-label": "Approval needed: Bash" }, c.view),
    question: (c) => mk(c.form.ownerDocument, "div", { role: "alertdialog", "aria-label": "Question from the agent" }, c.view),
    dialog: (c) => mk(c.form.ownerDocument, "div", { role: "dialog", "aria-modal": "true" }, c.view),
    edit: (c) => mk(c.form.ownerDocument, "form", { "data-aui-composer-type": "edit" }, c.view),
    sheet: (c) => { mk(c.form.ownerDocument, "div", {}, c.form.ownerDocument.body)._rect = { left: 0, top: 500, width: 390, height: 344 }; },
    "a desktop panel": (c, d) => d.block(true),
  };
  for (const [label] of MIDTURN) {
    for (const [name, take] of Object.entries(takeovers)) {
      const d = open({ busy: true, marked: false, label });
      assert.equal(shown(d), true, label + ", before: " + name);
      take(d.c, d);
      d.sb.sync();
      assert.equal(shown(d), false, label + ": " + name);
      tap(d);
      await settle();
      assert.deepEqual(d.c.clicks, { send: 0, stop: 0, plugin: 0 }, label + ": " + name);
    }
  }
});

test("an unavailable action is never pressed", async () => {
  const cases = [[{ disabled: true }, "empty"], [{ blocked: true, disabled: true }, "blocked"],
    [{ label: "Queue message until session resumes" }, "idle, disconnected"],
    [{ busy: true, title: "Queue follow-up, will send on resume, Enter" }, "busy, disconnected"],
    [{ busy: true, label: "Pending until Claude is ready", title: "Pending until Claude is ready" }, "busy, pending"],
    [{ busy: true, marked: false, disabled: true }, "v1.28.0, empty"],
    [{ busy: true, marked: false, label: "Send message into the current turn", disabled: true }, "v1.28.0, mid-turn send, empty"],
    [{ busy: true, marked: false, title: "Queue follow-up, will send on resume, Enter" }, "v1.28.0, disconnected"],
    [{ busy: true, marked: false, label: "Pending until Codex is ready", title: "Pending until Codex is ready" }, "v1.28.0, pending"],
    [{ busy: true, marked: false, label: "Queue follow-up while disconnected, Enter", title: "Queue follow-up while disconnected, Enter" }, "v1.28.0, queue while disconnected"]];
  for (const [opt, name] of cases) {
    const d = open(opt);
    assert.equal(shown(d), true, name);
    assert.equal(enabled(d), false, name);
    tap(d);
    await settle();
    assert.deepEqual(d.c.clicks, { send: 0, stop: 0, plugin: 0 }, name);
  }
});

test("if the composer changes between the tap and the press, nothing is pressed", async () => {
  // A turn starts.
  let d = open();
  tap(d);
  d.c.view.remove();
  const busy = aoe(d.fdoc(), SID, { busy: true });
  await settle();
  assert.deepEqual([d.c.clicks.send, busy.clicks.send, busy.clicks.stop], [0, 0, 0]);
  // The queue button becomes the mid-turn send.
  d = open({ busy: true });
  tap(d);
  d.c.send.setAttribute("aria-label", "Send message into the current turn");
  await settle();
  assert.equal(d.c.clicks.send, 0);
  // The dashboard moves to another session.
  d = open();
  aoe(d.fdoc(), OTHER, { inactive: true });
  tap(d);
  d.go("/session/" + OTHER);
  await settle();
  assert.equal(d.c.clicks.send, 0);
  // A desktop panel opens.
  d = open();
  tap(d);
  d.block(true);
  await settle();
  assert.equal(d.c.clicks.send, 0);
  // On v1.28.0, the unmarked button is renamed, loses its pairing, or the turn ends.
  const changes = {
    "renamed to the mid-turn send": (c) => c.send.setAttribute("aria-label", "Send message into the current turn"),
    "renamed to something else": (c) => c.send.setAttribute("aria-label", "Retry"),
    "a second Stop": (c) => mk(c.form.ownerDocument, "button", { type: "button", "aria-label": "Stop" }, c.actions),
    "Stop goes away": (c) => c.stop.remove(),
    "an unknown button": (c) => mk(c.form.ownerDocument, "button", { type: "button", "aria-label": "Retry" }, c.actions),
  };
  for (const [name, change] of Object.entries(changes)) {
    d = open({ busy: true, marked: false });
    tap(d);
    change(d.c);
    await settle();
    assert.deepEqual(d.c.clicks, { send: 0, stop: 0, plugin: 0 }, name);
  }
  d = open({ busy: true, marked: false });
  tap(d);
  d.c.view.remove();
  const idle = aoe(d.fdoc(), SID);
  await settle();
  assert.deepEqual([d.c.clicks.send, d.c.clicks.stop, idle.clicks.send], [0, 0, 0], "the turn ends");
});

test("an autocorrect replacement is let into the draft before the press", async () => {
  const d = open();
  d.c.ta.dispatchEvent(makeEvent("beforeinput", { inputType: "insertReplacementText" }));
  tap(d);
  await sleep(80);
  assert.equal(d.c.clicks.send, 0, "AoE still holds the replacement back");
  d.advance(S.SETTLE_MS);
  await sleep(80);
  await settle();
  assert.equal(d.c.clicks.send, 1);
  // Typing on after the replacement lets it in at once.
  d.c.send.disabled = false;
  d.sb.sync();
  d.c.ta.dispatchEvent(makeEvent("beforeinput", { inputType: "insertReplacementText" }));
  d.c.ta.dispatchEvent(makeEvent("beforeinput", { inputType: "insertText" }));
  tap(d);
  await settle();
  assert.equal(d.c.clicks.send, 2);
});

test("an input method's word in progress is finished before the press", async () => {
  const d = open();
  d.frame.focus();
  d.c.ta.focus();
  d.c.ta.dispatchEvent(makeEvent("compositionstart"));
  tap(d);
  isNot(d.fdoc().activeElement, d.c.ta, "the composer lets go, as a tap on AoE's own button does");
  await sleep(80);
  assert.equal(d.c.clicks.send, 0, "the word is not in yet");
  d.c.ta.dispatchEvent(makeEvent("compositionend"));
  await sleep(80);
  await settle();
  assert.equal(d.c.clicks.send, 1);
  // An input method that never says it finished gets IME_MS.
  d.c.send.disabled = false;
  d.sb.sync();
  d.c.ta.focus();
  d.c.ta.dispatchEvent(makeEvent("compositionstart"));
  tap(d);
  await sleep(80);
  assert.equal(d.c.clicks.send, 1);
  d.advance(600);
  await sleep(80);
  await settle();
  assert.equal(d.c.clicks.send, 2);
});

test("the bar follows the dashboard to another session and away from sessions", () => {
  const d = desk();
  d.go("/session/" + SID);
  const a = aoe(d.fdoc(), SID), b = aoe(d.fdoc(), OTHER, { inactive: true, busy: true });
  d.sb.sync();
  is(d.sb.state().button, a.send, "the open session's Send, over the background session's button");
  // AoE shows the other session's view and keeps this one's in the background.
  d.go("/session/" + OTHER);
  setActive(a.view, false);
  setActive(b.view, true);
  d.sb.sync();
  is(d.sb.state().button, b.send, "the other session's queue button");
  assert.equal(d.label.textContent, "Queue message");
  d.go("/");
  d.sb.sync();
  assert.equal(shown(d), false, "the dashboard's home");
  d.go("/session/" + SID + "/terminal");
  d.sb.sync();
  assert.equal(shown(d), false, "a session whose view is not shown");
});

test("the bar follows a reloaded or replaced frame, and only pages of this site", async () => {
  const d = open();
  const observed = [];
  class MO {
    constructor(fn) { this.fn = fn; }
    observe(target, opt) { this.target = target; observed.push(this); assert.equal(opt.subtree, true); }
    disconnect() { this.off = true; }
  }
  // A reload: a new document in the same frame.
  d.frame._window = null;
  d.fwin().MutationObserver = MO;
  d.sb.sync();
  assert.equal(shown(d), false, "the new page has no composer yet");
  d.go("/session/" + SID);
  const c2 = aoe(d.fdoc(), SID);
  d.sb.sync();
  is(d.sb.state().button, c2.send, "the reloaded page's Send");
  assert.equal(observed.length, 1);
  is(observed[0].target, d.fdoc().documentElement, "the watched document");
  tap(d);
  await settle();
  assert.deepEqual([d.c.clicks.send, c2.clicks.send], [0, 1], "the old page's button is gone");
  // A replaced frame element.
  const fresh = d.doc.createElement("iframe");
  d.frame.remove();
  fresh.id = "app";
  d.stage.appendChild(fresh);
  fresh.contentWindow._setURL(ORIGIN + "/session/" + SID);
  const c3 = aoe(fresh.contentDocument, SID);
  d.sb.sync();
  is(d.sb.state().button, c3.send, "the new frame's Send");
  assert.equal(observed[0].off, true, "the old page is no longer watched");
  // Another site in the frame, or one the page cannot look into.
  fresh.contentWindow._setURL("https://elsewhere.example/session/" + SID);
  d.sb.sync();
  assert.equal(shown(d), false);
  fresh.contentWindow._setURL(ORIGIN + "/session/" + SID);
  Object.defineProperty(fresh.contentWindow, "location", { get() { throw new Error("SecurityError"); } });
  d.sb.sync();
  assert.equal(shown(d), false);
});

test("the desktop's own panels and menus hide the bar; its focus goes back to the dashboard", () => {
  const d = open();
  d.btn.focus();
  d.block(true);
  d.sb.sync();
  assert.equal(shown(d), false);
  is(d.doc.activeElement, d.frame, "the focus goes to the dashboard");
  d.block(false);
  d.sb.sync();
  assert.equal(shown(d), true);
});

test("with the keyboard up the page fits the visual viewport, when the dashboard keeps room", async () => {
  const d = open();
  const root = d.doc.documentElement;
  d.frame.focus();
  d.c.ta.focus();
  Object.assign(d.win.visualViewport, { height: 452, offsetTop: 18 });
  d.sb.sync();
  assert.equal(shown(d), true);
  assert.equal(root.classList.contains("desk-kb"), true);
  assert.deepEqual([root.style.getPropertyValue("--desk-kb-top"), root.style.getPropertyValue("--desk-kb-h")], ["18px", "452px"]);
  // Turned to landscape, the keyboard leaves too little: the bar goes, the page is let be.
  Object.assign(d.win, { innerWidth: 844, innerHeight: 390 });
  Object.assign(d.win.visualViewport, { height: 180, offsetTop: 0 });
  d.win.dispatchEvent(makeEvent("orientationchange"));
  await settle();
  assert.equal(shown(d), false);
  assert.equal(root.classList.contains("desk-kb"), false);
  assert.equal(root.style.getPropertyValue("--desk-kb-h"), "");
  // Keyboard down in landscape: room again.
  d.win.visualViewport.height = 390;
  d.win.dispatchEvent(makeEvent("resize"));
  await settle();
  assert.equal(shown(d), true);
  // Pinch zoom also shrinks the visual viewport; it is not a keyboard.
  Object.assign(d.win, { innerWidth: 390, innerHeight: 844 });
  Object.assign(d.win.visualViewport, { height: 422, scale: 2 });
  d.sb.sync();
  assert.equal(root.classList.contains("desk-kb"), false);
  // Nor is a keyboard for a field outside the dashboard.
  Object.assign(d.win.visualViewport, { scale: 1 });
  d.c.ta.blur();
  d.sb.sync();
  assert.equal(root.classList.contains("desk-kb"), false);
});

// ---- reporting a person's send as dashboard input -----------------------------------------

test("a person's tap that sends reports it once, right after AoE's button is pressed", async () => {
  const d = open();
  let at = -1;
  d.c.send.addEventListener("click", () => { at = d.sent.length; });
  touch(d);
  assert.deepEqual(d.sent, [], "not before the press");
  await settle();
  assert.equal(d.c.clicks.send, 1);
  assert.equal(at, 0, "AoE's button was pressed before the report");
  assert.deepEqual(d.sent, ["send"]);
  d.sb.sync(); // AoE took the message
  d.c.send.disabled = false; // typed again
  d.sb.sync();
  key(d);
  await settle();
  assert.equal(d.c.clicks.send, 2, "a key press sends");
  assert.deepEqual(d.sent, ["send", "send"], "and reports, as a tap does");
});

test("a person's queue or send into the current turn reports its action", async () => {
  for (const marked of [true, false]) {
    for (const [label, mode] of MIDTURN) {
      const name = label + (marked ? ", v1.27.0" : ", v1.28.0");
      const d = open({ busy: true, marked, label, plugins: 1 });
      touch(d);
      await settle();
      assert.deepEqual(d.c.clicks, { send: 1, stop: 0, plugin: 0 }, name);
      assert.deepEqual(d.sent, [mode], name);
    }
  }
});

test("a script's click on the bar still presses but is not reported as a person's", async () => {
  const d = open();
  d.btn.click(); // isTrusted false
  await settle();
  assert.equal(d.c.clicks.send, 1);
  assert.deepEqual(d.sent, []);
  d.sb.sync();
  d.c.send.disabled = false;
  d.sb.sync();
  d.btn.dispatchEvent(makeEvent("click", { detail: 0 })); // an untrusted key-like click
  await settle();
  assert.equal(d.c.clicks.send, 2);
  assert.deepEqual(d.sent, []);
});

test("taps that send nothing report nothing", async () => {
  // Unavailable actions: empty, blocked, the session not connected.
  for (const opt of [{ disabled: true }, { blocked: true, disabled: true }, { label: "Queue message until session resumes" },
    { busy: true, title: "Queue follow-up, will send on resume, Enter" }, { busy: true, marked: false, disabled: true }]) {
    const d = open(opt);
    touch(d); key(d);
    await settle();
    assert.deepEqual([d.c.clicks.send, d.sent.length], [0, 0], JSON.stringify(opt));
  }
  // Taps while the first still waits for AoE: one press, one report.
  let d = open({ clears: false });
  touch(d); touch(d); key(d);
  await settle();
  touch(d);
  await settle();
  assert.deepEqual([d.c.clicks.send, d.sent], [1, ["send"]]);
  // The composer changes between the tap and the press.
  d = open({ busy: true });
  touch(d);
  d.c.send.setAttribute("aria-label", "Send message into the current turn");
  await settle();
  assert.deepEqual([d.c.clicks.send, d.sent.length], [0, 0], "the action changed");
  d = open();
  touch(d);
  d.block(true); // a desktop panel opens
  await settle();
  assert.deepEqual([d.c.clicks.send, d.sent.length], [0, 0], "a panel opened");
  // A bar that is not shown (no composer), a mousedown alone, and clicks elsewhere on the desktop.
  d = open();
  d.btn.dispatchEvent(makeEvent("mousedown", { isTrusted: true }));
  d.doc.body.dispatchEvent(makeEvent("click", { isTrusted: true }));
  d.bar.dispatchEvent(makeEvent("click", { isTrusted: true }));
  d.frame.dispatchEvent(makeEvent("click", { isTrusted: true }));
  await settle();
  assert.deepEqual([d.c.clicks.send, d.sent.length], [0, 0], "only the bar's button counts");
  d = desk();
  d.go("/");
  d.sb.sync();
  touch(d);
  await settle();
  assert.deepEqual(d.sent, [], "no composer");
});

test("onSent is optional, and a throwing one does not break the bar", async () => {
  for (const [name, onSent] of [["none", undefined], ["throws", () => { throw new Error("boom"); }]]) {
    const d = open({}, { onSent });
    touch(d);
    await settle();
    assert.equal(d.c.clicks.send, 1, name);
    d.sb.sync();
    d.c.send.disabled = false;
    d.sb.sync();
    assert.equal(enabled(d), true, name + ": the bar still works");
    touch(d);
    await settle();
    assert.equal(d.c.clicks.send, 2, name);
  }
});

test("desktop.html hands a person's send to the Slack mode as dashboard input, and only that", () => {
  const html = fs.readFileSync(path.join(__dirname, "..", "desktop.html"), "utf8");
  const m = html.match(/onSent:\s*function\s*\(\)\s*\{([^}]*)\}/);
  assert.ok(m, "createSendBar gets onSent");
  assert.match(m[1], /slack\.recordInput\(\)/);
  assert.match(m[1], /typeof slack\.recordInput === "function"/, "guarded until desktop-channels.js has it");
  assert.doesNotMatch(m[1], /fetch|setMode|BEAT_URL|MODE_URL/, "no request or mode change of its own");
});

test("the script reads no draft, sends nothing itself and presses in one place", () => {
  const src = fs.readFileSync(path.join(__dirname, "..", "desktop-sendbar.js"), "utf8");
  for (const bad of [/\.value\b/, /console\./, /\bfetch\(/, /XMLHttpRequest|WebSocket|EventSource|sendBeacon/, /postMessage/,
    /localStorage|sessionStorage|indexedDB/, /innerHTML|outerHTML|insertAdjacentHTML/, /dispatchEvent|new\s+\w*Event\(/, /\.submit\(|requestSubmit/]) {
    assert.ok(!bad.test(src), "the script has " + bad);
  }
  assert.equal(src.match(/\.click\(\)/g).length, 1, "one native press");
});

test("AoE 1.31 Send options and idle Dictate leave the correct phone action available", async () => {
  for (const [opt, label] of [[{}, "Send message"], [{busy:true,marked:false}, "Queue message"],
    [{busy:true,marked:false,label:"Send message into the current turn"}, "Send message"]]) {
    const d = open(opt);
    const extra = name => mk(d.fdoc(), "div", {class:name}, d.c.actions);
    const menu = mk(d.fdoc(), "button", {type:"button", "aria-label":"Send options", "aria-expanded":"false"}, extra("options"));
    const mic = mk(d.fdoc(), "button", {type:"button", "aria-label":"Dictate", "data-main":"true", title:"Dictate"}, extra("voice"));
    let wrong = 0;
    for (const b of [menu, mic]) b.addEventListener("click", () => wrong++);
    d.sb.sync();
    assert.deepEqual([shown(d), enabled(d), d.label.textContent], [true,true,label]);
    menu.setAttribute("aria-expanded", "true");
    d.sb.sync();
    assert.equal(shown(d), false);
    menu.setAttribute("aria-expanded", "false");
    mic.setAttribute("aria-label", "Stop dictating");
    d.sb.sync();
    assert.equal(shown(d), false);
    mic.setAttribute("aria-label", "Dictate");
    d.sb.sync();
    tap(d);
    await settle();
    assert.equal(wrong, 0);
    assert.deepEqual(d.c.clicks, {send:1,stop:0,plugin:0});
  }
});
