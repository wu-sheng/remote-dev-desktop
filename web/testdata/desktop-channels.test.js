// Tests of the desktop's Slack mode switch and web presence (../desktop-channels.js): the
// switch's state and keys, that an older answer never undoes a newer choice, a failed change,
// the heartbeats (period, pagehide with keepalive, pageshow), that only trusted work in the
// dashboard frame marks activity, throttled and without its content, and that Leaving drops a
// queued active heartbeat.
// Everything runs on a fake DOM and fake timers: nothing is fetched.
// Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const C = require("../desktop-channels.js");
const { Window, makeEvent, tick } = require("./fakedom.js");

// A page with the switch and a dashboard frame; every request waits for the test to answer it.
function setup(opt) {
  opt = opt || {};
  let t = null;
  const win = new Window({ path: "/desktop" }), doc = win.document;
  const intervals = [];
  win.setInterval = (fn, ms) => { intervals.push({ fn, ms, on: true }); return intervals.length; };
  win.clearInterval = (n) => { if (intervals[n - 1]) intervals[n - 1].on = false; };
  const timeouts = [];
  // Each timeout records when it is due, on the test's clock (t.clock, set below).
  win.setTimeout = (fn, ms) => { timeouts.push({ fn, ms, on: true, at: (t ? t.clock : 0) + ms }); return timeouts.length; };
  win.clearTimeout = (n) => { if (timeouts[n - 1]) timeouts[n - 1].on = false; };
  win.crypto = { getRandomValues: (a) => { for (let i = 0; i < a.length; i++) a[i] = (i * 37 + 11) & 255; return a; } };
  if (opt.bus) {
    // A BroadcastChannel shared by the pages set up with the same bus; delivery waits for tick.
    win.BroadcastChannel = function (name) {
      this.name = name;
      opt.bus.push(this);
      this.postMessage = (data) => {
        const copy = JSON.parse(JSON.stringify(data));
        opt.bus.filter((c) => c !== this && c.name === name).forEach((c) => setTimeout(() => c.onmessage && c.onmessage({ data: copy }), 0));
      };
    };
  }
  const group = doc.createElement("div"), status = doc.createElement("span");
  const hint = doc.createElement("p"), offline = doc.createElement("p");
  ["auto", "leaving"].forEach((m) => {
    const b = doc.createElement("button");
    b.setAttribute("data-mode", m);
    group.appendChild(b);
  });
  doc.body.appendChild(group);
  doc.body.appendChild(status);
  doc.body.appendChild(hint);
  doc.body.appendChild(offline);
  const frame = doc.createElement("iframe");
  doc.body.appendChild(frame);
  t = { win, doc, group, status, hint, offline, conn: [], frame, intervals, timeouts, reqs: [], clock: 1000, signedOut: 0, seen: [] };
  t.ctl = C.createSlackMode({
    win, group, status, hint, offline, onConnected: (c) => { t.conn.push(c); }, frame: () => frame, now: () => t.clock, signedOut: () => { t.signedOut++; },
    onCountdown: (s) => { t.seen.push(s); },
    fetch: (url, init) => new Promise((resolve, reject) => {
      t.reqs.push({ url, init, body: JSON.parse(init.body), resolve, reject });
    })
  });
  t.btn = (m) => group.querySelector('[data-mode="' + m + '"]');
  t.answer = (req, status, body) => req.resolve({ ok: status >= 200 && status < 300, status, json: () => Promise.resolve(body) });
  t.beats = () => t.reqs.filter((r) => r.url === C.BEAT_URL);
  t.active = () => t.beats().filter((r) => r.body.active === true);
  // connect starts the heartbeats and answers the first: the plugin is connected, on Auto.
  t.connect = async () => {
    t.ctl.start();
    await tick();
    t.answer(t.beats()[0], 200, { mode: "auto", rev: 0, connected: true });
    await tick();
  };
  t.shows = () => (t.group.hidden ? "offline" : "switch");
  t.pending = () => t.timeouts.filter((x) => x.on);
  // runTimeouts fires the queued timeouts, as the browser would once their time has come.
  t.runTimeouts = () => { for (const x of t.pending()) { x.on = false; x.fn(); } };
  // field is the chat composer's textarea in the dashboard frame's current document.
  t.field = () => aoe(frame.contentDocument).field;
  t.aoe = () => aoe(frame.contentDocument);
  return t;
}
function trusted(type, init) { return makeEvent(type, Object.assign({ isTrusted: true }, init || {})); }

// aoe builds, in document d, the parts of AoE v1.27's dashboard the activity rules look at, as
// Composer.tsx, ComposerControls.tsx, ApprovalCard.tsx, AskUserQuestionCard.tsx,
// UrlElicitationCard.tsx and the sidebar render them.
function aoe(d) {
  const el = (tag, attrs, parent) => {
    const n = d.createElement(tag);
    Object.keys(attrs || {}).forEach((k) => n.setAttribute(k, attrs[k]));
    (parent || d.body).appendChild(n);
    return n;
  };
  const o = {};
  // The sidebar: a session row button, a link, a search field and a menu item.
  const side = el("nav", { "aria-label": "Sessions" });
  o.search = el("input", { type: "search", placeholder: "Search sessions" }, el("form", { role: "search" }, side));
  o.row = el("button", { type: "button" }, side);
  o.rowText = el("span", {}, o.row);
  o.rowText.textContent = "remote-dev-desktop";
  o.link = el("a", { href: "/session/x" }, side);
  o.menuItem = el("div", { role: "menuitem" }, side);
  // The conversation: a message to read and a tool card's expander.
  const view = el("div", { "data-testid": "acp-viewport" });
  o.message = el("p", {}, view);
  o.message.textContent = "the agent's reply";
  o.expander = el("button", { type: "button", "aria-expanded": "false" }, view);
  o.copy = el("button", { type: "button", "aria-label": "Copy message" }, view);
  // The composer.
  const wrap = el("div", { "data-session-composer": "" }, el("div", { id: "conversation-composer-x" }));
  o.form = el("form", { "data-aui-composer-type": "thread" }, wrap);
  o.field = el("textarea", { rows: "2" }, o.form);
  const footer = el("div", { "data-testid": "composer-footer" }, o.form);
  o.tool = el("button", { type: "button", "aria-label": "Add file context (@)" }, footer);
  o.file = el("input", { type: "file" }, footer);
  const actions = el("div", { "data-testid": "composer-actions" }, footer);
  o.plugin = el("button", { type: "button", "data-testid": "plugin-composer-action" }, actions);
  o.stop = el("button", { type: "button", "aria-label": "Stop" }, actions);
  o.queue = el("button", { type: "button", "aria-label": "Queue follow-up message" }, actions);
  o.queueIcon = el("svg", { "aria-hidden": "true" }, o.queue);
  // An approval card: header expander, View plan, Allow, Always, Deny.
  o.approval = el("div", { role: "alertdialog", "aria-label": "Approval needed: Bash" }, view);
  o.approvalHeader = el("button", { type: "button", "aria-expanded": "false" }, o.approval);
  o.viewPlan = el("button", { type: "button", class: "w-full" }, el("div", { class: "px-2 pt-2" }, o.approval));
  const row = el("div", { class: "flex items-stretch gap-1.5 p-2" }, o.approval);
  o.allow = el("button", { type: "button" }, row);
  o.always = el("button", { type: "button" }, row);
  o.deny = el("button", { type: "button" }, row);
  // A question card: a radio answer with a Preview, a free-text answer, Submit.
  o.question = el("form", { role: "alertdialog", "aria-label": "Question from the agent" }, view);
  const label = el("label", {}, el("div", {}, el("fieldset", {}, o.question)));
  o.radio = el("input", { type: "radio", name: "elicit-q" }, label);
  o.summary = el("summary", {}, el("details", {}, label.parentNode));
  o.answer = el("textarea", { rows: "3" }, o.question);
  o.submit = el("button", { type: "submit" }, el("div", { class: "flex items-stretch gap-1.5 border-t border-surface-700/40 p-2" }, o.question));
  // A link card: the link itself and Open link.
  o.urlCard = el("div", { role: "alertdialog", "aria-label": "Link requested by the agent" }, view);
  o.urlLink = el("a", { href: "https://example.com/", target: "_blank" }, o.urlCard);
  o.openLink = el("button", { type: "button" }, el("div", { class: "flex items-stretch gap-1.5 border-t border-surface-700/40 p-2" }, o.urlCard));
  // Unrelated: a Confirm stop alertdialog and a modal with a button and a field.
  o.confirmStop = el("button", { type: "button" }, el("div", { role: "alertdialog", "aria-label": "Confirm stop" }, view));
  const modal = el("div", { role: "dialog", "aria-modal": "true" });
  o.modalButton = el("button", { type: "button" }, modal);
  o.modalField = el("input", { type: "text" }, modal);
  return o;
}

test("starts on Auto and follows the server's mode from heartbeats", async () => {
  const t = setup();
  assert.equal(t.btn("auto").getAttribute("aria-checked"), "true");
  assert.equal(t.btn("leaving").tabIndex, -1);
  t.ctl.start();
  await tick();
  const b = t.beats()[0];
  assert.equal(b.init.method, "POST");
  assert.equal(b.init.headers["X-Desk-Request"], "1");
  assert.equal(b.init.headers["Content-Type"], "application/json");
  assert.match(b.body.id, /^[0-9a-f]{32}$/);
  assert.equal(b.body.active, undefined, "a load alone is not activity");
  t.answer(b, 200, { mode: "leaving", rev: 5, connected: true });
  await tick();
  assert.equal(t.group.getAttribute("data-mode"), "leaving");
  assert.equal(t.btn("leaving").getAttribute("aria-checked"), "true");
  assert.equal(t.intervals.filter((i) => i.on && i.ms === C.BEAT_MS).length, 1, "one heartbeat timer, hidden or not");
});

test("an older answer never undoes a newer choice", async () => {
  const t = setup();
  await t.connect();
  t.intervals[0].fn();
  await tick();
  const early = t.beats()[1];
  t.btn("leaving").dispatchEvent(makeEvent("click"));
  await tick();
  const set = t.reqs.find((r) => r.url === C.MODE_URL);
  assert.deepEqual(set.body, { mode: "leaving" });
  assert.equal(t.group.getAttribute("data-mode"), "leaving", "the choice shows at once");
  t.answer(set, 200, { mode: "leaving", rev: 7, connected: true });
  await tick();
  t.answer(early, 200, { mode: "auto", rev: 6, connected: true }); // sent before the change, answered after
  await tick();
  assert.equal(t.ctl.mode(), "leaving");
  assert.match(t.status.textContent, /Leaving/);
  // Another device's later change comes in with the next heartbeat.
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[2], 200, { mode: "auto", rev: 8, connected: true });
  await tick();
  assert.equal(t.ctl.mode(), "auto");
});

test("a failed change goes back and says so", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "auto", rev: 1, connected: true });
  await tick();
  t.ctl.setMode("leaving");
  await tick();
  t.answer(t.reqs.find((r) => r.url === C.MODE_URL), 500, { error: "x" });
  await tick();
  assert.equal(t.ctl.mode(), "auto");
  assert.equal(t.group.getAttribute("aria-busy"), "false");
  assert.match(t.status.textContent, /Could not change.*Auto/);
  t.ctl.setMode("leaving");
  await tick();
  t.answer(t.reqs.filter((r) => r.url === C.MODE_URL)[1], 401, {});
  await tick();
  assert.equal(t.signedOut, 1);
});

test("arrow keys move the choice", async () => {
  const t = setup();
  await t.connect();
  t.group.dispatchEvent(makeEvent("keydown", { key: "ArrowRight" }));
  await tick();
  assert.equal(t.ctl.mode(), "leaving");
  assert.ok(t.doc.activeElement === t.btn("leaving"), "focus follows the choice");
  assert.equal(t.btn("leaving").tabIndex, 0);
});

test("trusted input in the frame is activity, throttled, without content", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  const field = t.field();
  field.dispatchEvent(makeEvent("input")); // synthetic: not trusted
  await tick();
  assert.equal(t.beats().length, 1);
  field.dispatchEvent(trusted("input", { data: "s" }));
  await tick();
  const act = t.beats()[1];
  assert.deepEqual(Object.keys(act.body).sort(), ["active", "id"], "no keys or text are sent");
  assert.equal(act.body.active, true);
  // Rapid input: one more active heartbeat after the throttle, not one per key.
  for (let i = 0; i < 20; i++) field.dispatchEvent(trusted("paste"));
  await tick();
  assert.equal(t.beats().length, 2);
  assert.equal(t.pending().length, 1, "one queued active heartbeat");
  assert.equal(t.pending()[0].ms, C.ACTIVE_MS);
  t.clock += C.ACTIVE_MS;
  t.runTimeouts();
  await tick();
  assert.equal(t.active().length, 2, "the queued one is sent once");
  // A new document in the frame (navigation) is listened to as well.
  t.frame.contentWindow.document = new Window({ path: "/session/y" }).document;
  t.frame.dispatchEvent(makeEvent("load", { bubbles: false }));
  t.clock += C.ACTIVE_MS;
  t.field().dispatchEvent(trusted("input", { inputType: "insertFromDictation" }));
  await tick();
  assert.equal(t.active().length, 3, "the new document's composer input counts, once");
  t.ctl.stop();
});

test("in the frame, Send, Queue or Steer and Enter in the composer count; a link, text, a bare button or other key does not", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  const a = t.aoe();
  const bare = t.frame.contentDocument.createElement("button");
  t.frame.contentDocument.body.appendChild(bare);
  a.link.dispatchEvent(trusted("click"));
  a.message.dispatchEvent(trusted("click"));
  bare.dispatchEvent(trusted("click"));
  a.field.dispatchEvent(trusted("keydown", { key: "s" }));
  a.field.dispatchEvent(trusted("keydown", { key: " " }));
  a.field.dispatchEvent(trusted("keydown", { key: "Enter", isComposing: true }));
  await tick();
  assert.equal(t.active().length, 0, "reading, a bare button and bare keys are not activity");
  a.queueIcon.dispatchEvent(trusted("click"));
  await tick();
  assert.equal(t.active().length, 1, "a press on Queue (on its icon) is");
  t.clock += C.ACTIVE_MS;
  a.field.dispatchEvent(trusted("keydown", { key: "Enter" }));
  await tick();
  assert.equal(t.active().length, 2, "Enter in the composer is");
  t.clock += C.ACTIVE_MS;
  a.queue.setAttribute("aria-label", "Send message into the current turn");
  a.queue.dispatchEvent(trusted("keydown", { key: " " }));
  await tick();
  assert.equal(t.active().length, 3, "Space on Steer is");
});

// passiveAll fires every passive action a person takes while reading in the dashboard.
function passiveAll(t, a) {
  const d = t.frame.contentDocument;
  const fire = (n, type, init) => n.dispatchEvent(trusted(type, init));
  // Session navigation and reading, by mouse and keyboard.
  [a.row, a.rowText, a.link, a.menuItem, a.message, d.body].forEach((n) => fire(n, "click"));
  [a.row, a.link, a.menuItem].forEach((n) => { fire(n, "keydown", { key: "Enter" }); fire(n, "keydown", { key: " " }); });
  ["ArrowDown", "ArrowUp", "Tab", "Escape", "PageDown", "j"].forEach((key) => fire(a.row, "keydown", { key }));
  // Search and filter fields.
  fire(a.search, "input", { inputType: "insertText", data: "x" });
  fire(a.search, "paste");
  fire(a.search, "keydown", { key: "Enter" });
  fire(a.search, "keydown", { key: " " });
  fire(a.search.parentNode, "submit");
  // Focus, scrolling, copying, expanding, previews, the composer's toolbar and Stop, plugin
  // actions, a file picked, View plan, other dialogs.
  ["focus", "focusin", "scroll", "wheel", "copy", "keyup", "pointerdown", "mousedown", "touchstart"].forEach((type) => fire(a.message, type));
  fire(a.field, "focus");
  fire(a.field, "copy");
  [a.expander, a.copy, a.approvalHeader, a.viewPlan, a.summary, a.urlLink, a.tool, a.stop, a.plugin,
    a.confirmStop, a.modalButton].forEach((n) => { fire(n, "click"); fire(n, "keydown", { key: "Enter" }); fire(n, "keydown", { key: " " }); });
  fire(a.file, "input");
  fire(a.modalField, "input");
  fire(a.modalField, "keydown", { key: "Enter" });
  fire(a.form.parentNode, "input"); // an input event whose target is no field
}

test("Leaving: trusted navigation, reading, Enter/Space on rows and search edits never switch it back", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "leaving", rev: 3, connected: true });
  await tick();
  const a = t.aoe();
  passiveAll(t, a);
  // A navigation to another session: the new document's passive actions are passive too.
  t.frame.contentWindow.document = new Window({ path: "/session/y" }).document;
  t.frame.dispatchEvent(makeEvent("load", { bubbles: false }));
  passiveAll(t, t.aoe());
  await tick();
  assert.equal(t.active().length, 0, "nothing passive is activity");
  assert.equal(t.pending().length, 0, "nor is anything queued");
  assert.equal(t.ctl.mode(), "leaving");
  // Real input to the agent after it does count.
  t.field().dispatchEvent(trusted("input", { inputType: "insertText" }));
  await tick();
  assert.equal(t.active().length, 1);
});

test("Auto's countdown: navigation and reading keep it; only input to an agent resets it", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "auto", rev: 1, connected: true, autoInMs: 60000 });
  await tick();
  assert.equal(t.ctl.countdown(), 60);
  passiveAll(t, t.aoe());
  await tick();
  assert.equal(t.active().length, 0, "no active heartbeat could reset the countdown");
  assert.equal(t.pending().filter((x) => x.ms > 1005).length, 0, "and none is queued");
  t.aoe().field.dispatchEvent(trusted("paste"));
  await tick();
  assert.equal(t.active().length, 1, "a paste into the composer is input");
});

test("the agent's cards: answers, answer radios, typed answers and their submit count; synthetic presses do not", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  const a = t.aoe();
  const press = [
    [a.allow, "click"], [a.always, "click"], [a.deny, "keydown", { key: "Enter" }],
    [a.radio, "click"], [a.radio, "input"], [a.answer, "input", { inputType: "insertText" }],
    [a.answer, "keydown", { key: "Enter" }], [a.question, "submit"], [a.submit, "click"],
    [a.openLink, "click"], [a.openLink, "keydown", { key: " " }],
    [a.field, "input", { inputType: "insertText" }], [a.field, "paste"], [a.queue, "click"]
  ];
  for (const [n, type, init] of press) {
    n.dispatchEvent(makeEvent(type, init)); // a script's: not trusted
    await tick();
    assert.equal(t.active().length, 0, "an untrusted " + type + " is not activity");
  }
  let want = 0;
  for (const [n, type, init] of press) {
    t.clock += C.ACTIVE_MS;
    n.dispatchEvent(trusted(type, init));
    await tick();
    assert.equal(t.active().length, ++want, "a trusted " + type + " on an answer or the composer is activity");
  }
  // A disabled answer (an answer in flight) is not.
  t.clock += C.ACTIVE_MS;
  a.allow.disabled = true;
  a.allow.dispatchEvent(trusted("keydown", { key: "Enter" }));
  await tick();
  assert.equal(t.active().length, want);
});

// planCard builds, in document d, an answer-list ApprovalCard as ApprovalCard.tsx renders it,
// with its arguments, its options and, open, its PlanModal through Dialog.tsx.
function planCard(d) {
  const el = (tag, attrs, parent) => {
    const n = d.createElement(tag);
    Object.keys(attrs || {}).forEach((k) => n.setAttribute(k, attrs[k]));
    (parent || d.body).appendChild(n);
    return n;
  };
  const o = {};
  o.card = el("div", { role: "alertdialog", "aria-label": "Question: Plan" });
  el("button", { type: "button", "aria-expanded": "true" }, o.card);
  const args = el("dl", { class: "grid" }, o.card);
  o.argsCopy = el("button", { type: "button", "aria-label": "Copy" }, el("dd", {}, args));
  o.argsPre = el("pre", {}, el("dd", {}, args));
  o.viewPlan = el("button", { type: "button" }, el("div", { class: "px-2 pt-2" }, o.card));
  const modal = el("div", { role: "dialog", "aria-modal": "true", "aria-labelledby": "plan-modal-title", "data-testid": "plan-modal" }, o.card);
  const panel = el("div", { class: "relative w-full" }, modal);
  el("div", { class: "md:hidden", "aria-hidden": "true" }, panel);
  o.headerTitle = el("h2", { id: "plan-modal-title" }, el("div", { class: "flex" }, panel));
  const body = el("div", { id: "plan-modal-desc", class: "min-h-0 flex-1" }, panel);
  const tabs = el("div", { role: "tablist", "aria-label": "Plan view" }, body);
  o.tab = el("button", { type: "button", role: "tab", id: "plan-tab-raw" }, tabs);
  o.copyPlan = el("button", { type: "button", "aria-label": "Copy plan" }, tabs);
  o.planText = el("pre", {}, el("div", { id: "plan-panel", role: "tabpanel" }, body));
  const footer = el("div", { class: "flex flex-wrap items-center justify-end gap-2" }, panel);
  o.close = el("button", { type: "button" }, footer);
  o.pick = el("button", { type: "button" }, footer);
  o.pickText = el("span", {}, o.pick);
  o.dismiss = el("button", { type: "button" }, footer);
  const options = el("div", { class: "flex flex-col gap-1.5 p-2" }, o.card);
  o.option = el("button", { type: "button" }, options);
  o.optionText = el("span", { class: "relative z-10" }, o.option);
  o.optionCopy = el("button", { type: "button", "aria-label": "Copy" }, el("div", { class: "p-2" }, o.option.parentNode));
  const row = el("div", { class: "flex items-stretch gap-1.5 p-2 pt-0" }, o.card);
  o.cardDismiss = el("button", { type: "button" }, row);
  // The same dialog shape, but not the plan modal, and a plan modal outside any agent card.
  const other = el("div", { role: "dialog", "aria-modal": "true", "data-testid": "switch-agent" }, o.card);
  const op = el("div", {}, other);
  el("div", { id: "plan-modal-desc" }, op);
  const of = el("div", {}, op);
  el("button", { type: "button" }, of);
  o.otherSecond = el("button", { type: "button" }, of);
  const loose = el("div", { role: "dialog", "aria-modal": "true", "data-testid": "plan-modal" });
  const lp = el("div", {}, loose);
  el("div", { id: "plan-modal-desc" }, lp);
  const lf = el("div", {}, lp);
  el("button", { type: "button" }, lf);
  o.looseSecond = el("button", { type: "button" }, lf);
  return o;
}

test("the plan modal's decisions and a card's options count; Close, tabs, copy, arguments and other dialogs do not", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  const p = planCard(t.frame.contentDocument);
  let want = 0;
  const fire = (n, type, init) => { t.clock += C.ACTIVE_MS; n.dispatchEvent(trusted(type, init)); };
  for (const [n, type, init] of [
    [p.pick, "click"], [p.pickText, "click"], [p.dismiss, "click"], [p.pick, "keydown", { key: "Enter" }],
    [p.dismiss, "keydown", { key: " " }], [p.option, "click"], [p.optionText, "click"], [p.cardDismiss, "click"]
  ]) {
    fire(n, type, init);
    await tick();
    assert.equal(t.active().length, ++want, "a decision is activity");
  }
  for (const n of [p.close, p.tab, p.copyPlan, p.planText, p.headerTitle, p.viewPlan, p.argsCopy, p.argsPre,
    p.optionCopy, p.otherSecond, p.looseSecond]) {
    fire(n, "click");
    fire(n, "keydown", { key: "Enter" });
    fire(n, "keydown", { key: " " });
    await tick();
    assert.equal(t.active().length, want, "an inspection control or unrelated dialog is not activity");
  }
  fire(p.pick, "keydown", { key: "a" });
  fire(p.pick, "keydown", { key: "Enter", isComposing: true });
  p.pick.dispatchEvent(makeEvent("click"));
  p.dismiss.disabled = true;
  fire(p.dismiss, "click");
  await tick();
  assert.equal(t.active().length, want, "other keys, untrusted or disabled decisions are not activity");
});

test("trusted clicks outside the frame never switch Leaving back", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "leaving", rev: 3, connected: true });
  await tick();
  const bar = t.doc.createElement("button");
  t.doc.body.appendChild(bar);
  bar.dispatchEvent(trusted("click"));
  t.doc.body.dispatchEvent(trusted("click"));
  t.btn("leaving").dispatchEvent(trusted("click"));
  t.doc.body.dispatchEvent(trusted("input"));
  await tick();
  assert.equal(t.active().length, 0, "the desktop's own controls are not activity");
  assert.equal(t.reqs.filter((r) => r.url === C.MODE_URL).length, 0);
  assert.equal(t.ctl.mode(), "leaving");
  assert.equal(t.pending().length, 0);
});

test("choosing Leaving drops a queued active heartbeat and resets the throttle", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "auto", rev: 1, connected: true });
  await tick();
  const field = t.field();
  field.dispatchEvent(trusted("input"));
  field.dispatchEvent(trusted("input"));
  await tick();
  assert.equal(t.active().length, 1);
  assert.equal(t.pending().length, 1, "an active heartbeat is queued");
  t.btn("leaving").dispatchEvent(makeEvent("click"));
  await tick();
  assert.equal(t.pending().length, 0, "Leaving cancels it");
  t.clock += C.ACTIVE_MS;
  t.runTimeouts();
  await tick();
  assert.equal(t.active().length, 1, "input from before Leaving is not sent");
  t.answer(t.reqs.find((r) => r.url === C.MODE_URL), 200, { mode: "leaving", rev: 2, connected: true });
  await tick();
  assert.equal(t.ctl.mode(), "leaving");
  // New input after Leaving is sent at once: the throttle starts over.
  field.dispatchEvent(trusted("input"));
  await tick();
  assert.equal(t.active().length, 2);
  assert.equal(t.pending().length, 0);
});

test("Leaving from a heartbeat answer drops a queued active heartbeat", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "auto", rev: 1, connected: true });
  await tick();
  const field = t.field();
  field.dispatchEvent(trusted("input"));
  field.dispatchEvent(trusted("input"));
  await tick();
  assert.equal(t.pending().length, 1);
  t.intervals[0].fn(); // the periodic heartbeat
  await tick();
  const periodic = t.beats()[t.beats().length - 1];
  assert.equal(periodic.body.active, undefined);
  t.answer(periodic, 200, { mode: "leaving", rev: 2, connected: true }); // chosen on another device
  await tick();
  assert.equal(t.ctl.mode(), "leaving");
  assert.equal(t.pending().length, 0, "the server's Leaving cancels it");
  t.clock += C.ACTIVE_MS;
  t.runTimeouts();
  await tick();
  assert.equal(t.active().length, 1);
});

test("pagehide says goodbye with keepalive; pageshow comes back", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.win.dispatchEvent(makeEvent("pagehide", { bubbles: false }));
  await tick();
  const bye = t.beats()[1];
  assert.equal(bye.body.gone, true);
  assert.equal(bye.init.keepalive, true);
  assert.ok(t.intervals.every((i) => !i.on), "no heartbeats after pagehide");
  t.doc.body.dispatchEvent(trusted("click"));
  await tick();
  assert.equal(t.beats().length, 2, "no activity after pagehide");
  t.win.dispatchEvent(makeEvent("pageshow", { bubbles: false, persisted: true }));
  await tick();
  assert.equal(t.beats().length, 3);
  assert.equal(t.beats()[2].body.gone, undefined);
  assert.equal(t.beats()[2].body.id, bye.body.id, "the same window id");
  assert.equal(t.intervals.filter((i) => i.on).length, 1);
});

test("starts not connected: the switch and hint are hidden, the note shows", async () => {
  const t = setup();
  assert.equal(t.ctl.connected(), false);
  assert.equal(t.group.hidden, true);
  assert.equal(t.hint.hidden, true);
  assert.equal(t.offline.hidden, false);
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "auto", rev: 1 }); // no connected field
  await tick();
  assert.equal(t.shows(), "offline", "a missing connected field is not connected");
  t.ctl.setMode("leaving");
  t.group.dispatchEvent(makeEvent("keydown", { key: "ArrowRight" }));
  await tick();
  assert.equal(t.reqs.filter((r) => r.url === C.MODE_URL).length, 0, "no mode change while not connected");
  assert.equal(t.ctl.mode(), "auto");
});

test("connected: true shows the switch, even with mode and revision unchanged", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "auto", rev: 4, connected: false });
  await tick();
  assert.equal(t.shows(), "offline");
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[1], 200, { mode: "auto", rev: 4, connected: true });
  await tick();
  assert.equal(t.shows(), "switch");
  assert.equal(t.hint.hidden, false);
  assert.equal(t.offline.hidden, true);
  assert.equal(t.conn[t.conn.length - 1], true);
  // And back off with the same mode and revision.
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[2], 200, { mode: "auto", rev: 4, connected: false });
  await tick();
  assert.equal(t.shows(), "offline");
  assert.equal(t.conn[t.conn.length - 1], false);
  assert.equal(t.intervals.filter((i) => i.on).length, 1, "no extra polling");
});

test("a failed heartbeat means not connected; the next good one reconnects", async () => {
  const t = setup();
  await t.connect();
  assert.equal(t.shows(), "switch");
  t.intervals[0].fn();
  await tick();
  t.beats()[1].reject(new Error("offline"));
  await tick();
  assert.equal(t.shows(), "offline", "a network failure");
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[2], 200, { mode: "leaving", rev: 2, connected: true });
  await tick();
  assert.equal(t.shows(), "switch");
  assert.equal(t.ctl.mode(), "leaving");
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[3], 502, {});
  await tick();
  assert.equal(t.shows(), "offline", "an error status");
});

test("focus in the switch moves to the note when it hides", async () => {
  const t = setup();
  await t.connect();
  t.btn("auto").focus();
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[1], 200, { mode: "auto", rev: 0, connected: false });
  await tick();
  assert.ok(t.doc.activeElement === t.offline);
});

test("a refused change while disconnected hides the switch and says nothing", async () => {
  const t = setup();
  await t.connect();
  t.ctl.setMode("leaving");
  await tick();
  t.answer(t.reqs.find((r) => r.url === C.MODE_URL), 409, { mode: "auto", rev: 0, connected: false });
  await tick();
  assert.equal(t.shows(), "offline");
  assert.equal(t.ctl.mode(), "auto");
  assert.equal(t.status.textContent, "");
});

test("an older heartbeat answered late never restores the connection or hides a newer answer", async () => {
  const t = setup();
  await t.connect();
  t.intervals[0].fn();
  t.intervals[0].fn();
  await tick();
  const [, older, newer] = t.beats();
  t.answer(newer, 200, { mode: "auto", rev: 0, connected: false });
  await tick();
  assert.equal(t.shows(), "offline");
  t.answer(older, 200, { mode: "auto", rev: 0, connected: true }); // sent first, same revision
  await tick();
  assert.equal(t.shows(), "offline", "the late answer's connection is stale");
  assert.equal(t.ctl.connected(), false);
  // And the other way: a newer connected answer, then an older one saying not connected.
  t.intervals[0].fn();
  t.intervals[0].fn();
  await tick();
  const [a, b] = t.beats().slice(3);
  t.answer(b, 200, { mode: "auto", rev: 0, connected: true });
  await tick();
  assert.equal(t.shows(), "switch");
  t.answer(a, 200, { mode: "auto", rev: 0, connected: false });
  await tick();
  assert.equal(t.shows(), "switch", "a late not-connected answer does not hide the newer one");
});

test("an older request's failure never overwrites a newer answer, nor an older answer a newer failure", async () => {
  const t = setup();
  await t.connect();
  t.intervals[0].fn();
  t.intervals[0].fn();
  await tick();
  let [, a, b] = t.beats();
  t.answer(b, 200, { mode: "auto", rev: 0, connected: true });
  await tick();
  a.reject(new Error("timed out"));
  await tick();
  assert.equal(t.shows(), "switch", "a stale network failure");
  t.intervals[0].fn();
  t.intervals[0].fn();
  await tick();
  [a, b] = t.beats().slice(3);
  t.answer(b, 503, {});
  await tick();
  assert.equal(t.shows(), "offline");
  t.answer(a, 200, { mode: "auto", rev: 0, connected: true });
  await tick();
  assert.equal(t.shows(), "offline", "a stale success does not undo a newer failure");
});

test("a late answer with a newer revision still gives the mode, not the connection", async () => {
  const t = setup();
  await t.connect();
  t.intervals[0].fn();
  t.intervals[0].fn();
  await tick();
  const [, older, newer] = t.beats();
  t.answer(newer, 200, { mode: "auto", rev: 0, connected: false });
  await tick();
  t.answer(older, 200, { mode: "leaving", rev: 3, connected: true });
  await tick();
  assert.equal(t.ctl.mode(), "leaving", "the newer revision counts");
  assert.equal(t.group.getAttribute("data-mode"), "leaving");
  assert.equal(t.shows(), "offline", "its connection does not");
  // A mode change answered after a newer heartbeat said not connected: the same.
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[3], 200, { mode: "leaving", rev: 3, connected: true });
  await tick();
  assert.equal(t.shows(), "switch");
  t.ctl.setMode("auto");
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[4], 200, { mode: "leaving", rev: 3, connected: false });
  await tick();
  t.answer(t.reqs.find((r) => r.url === C.MODE_URL), 200, { mode: "auto", rev: 4, connected: true });
  await tick();
  assert.equal(t.ctl.mode(), "auto");
  assert.equal(t.shows(), "offline");
  assert.equal(t.group.getAttribute("aria-busy"), "false");
  assert.equal(t.status.textContent, "");
});

test("valid, then malformed answers, then a valid one: only valid answers enable the switch", async () => {
  const t = setup();
  await t.connect();
  assert.equal(t.shows(), "switch");
  const bad = [
    { mode: "auto", rev: "0", connected: true },
    { mode: "away", rev: 1, connected: true },
    { mode: "auto", rev: NaN, connected: true },
    { connected: true },
    "connected",
    null,
  ];
  for (const body of bad) {
    t.intervals[0].fn();
    await tick();
    t.answer(t.beats()[t.beats().length - 1], 200, body);
    await tick();
    assert.equal(t.shows(), "offline", "2xx " + JSON.stringify(body));
  }
  t.intervals[0].fn();
  await tick();
  t.beats()[t.beats().length - 1].resolve({ ok: true, status: 200, json: () => Promise.reject(new SyntaxError("bad json")) });
  await tick();
  assert.equal(t.shows(), "offline", "a body that is not JSON");
  t.ctl.setMode("leaving");
  await tick();
  assert.equal(t.reqs.filter((r) => r.url === C.MODE_URL).length, 0);
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[t.beats().length - 1], 200, { mode: "auto", rev: 0, connected: true });
  await tick();
  assert.equal(t.shows(), "switch", "reconnects");
  assert.equal(t.ctl.mode(), "auto");
  // A malformed 2xx answer to a mode change hides the switch too.
  t.ctl.setMode("leaving");
  await tick();
  t.answer(t.reqs.find((r) => r.url === C.MODE_URL), 200, { mode: "leaving", connected: true });
  await tick();
  assert.equal(t.shows(), "offline");
  assert.equal(t.ctl.mode(), "auto");
});

test("input counts offline: losing or regaining the connection keeps a queued active heartbeat", async () => {
  const t = setup();
  await t.connect();
  const field = t.field();
  field.dispatchEvent(trusted("input"));
  field.dispatchEvent(trusted("input"));
  await tick();
  assert.equal(t.active().length, 1);
  assert.equal(t.pending().length, 1);
  t.intervals[0].fn();
  await tick();
  t.beats()[t.beats().length - 1].reject(new Error("offline"));
  await tick();
  assert.equal(t.shows(), "offline");
  assert.equal(t.pending().length, 1, "going offline keeps it");
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[t.beats().length - 1], 200, { mode: "auto", rev: 0, connected: true });
  await tick();
  assert.equal(t.shows(), "switch");
  assert.equal(t.pending().length, 1, "coming back keeps it");
  t.clock += C.ACTIVE_MS;
  t.runTimeouts();
  await tick();
  assert.equal(t.active().length, 2, "the queued input is sent");
  // Input while offline is sent too.
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[t.beats().length - 1], 502, {});
  await tick();
  assert.equal(t.shows(), "offline");
  t.clock += C.ACTIVE_MS;
  field.dispatchEvent(trusted("input"));
  await tick();
  assert.equal(t.active().length, 3);
});

test("two quick choices answered out of order: the latest choice decides, without a false failure", async () => {
  const t = setup();
  await t.connect();
  t.btn("leaving").dispatchEvent(makeEvent("click"));
  t.btn("auto").dispatchEvent(makeEvent("click"));
  await tick();
  const [first, second] = t.reqs.filter((r) => r.url === C.MODE_URL);
  assert.deepEqual(first.body, { mode: "leaving" });
  assert.deepEqual(second.body, { mode: "auto" });
  assert.equal(t.ctl.mode(), "auto", "the latest choice shows");
  t.answer(second, 200, { mode: "auto", rev: 2, connected: true });
  await tick();
  assert.equal(t.ctl.mode(), "auto");
  assert.equal(t.group.getAttribute("aria-busy"), "true", "the first is still out");
  t.answer(first, 200, { mode: "leaving", rev: 1, connected: true }); // processed first, answered last
  await tick();
  assert.equal(t.ctl.mode(), "auto");
  assert.equal(t.group.getAttribute("aria-busy"), "false");
  assert.equal(t.status.textContent, "Slack mode: Auto.");
  // The latest choice fails while the earlier one goes through: the page shows the server's mode.
  t.btn("leaving").dispatchEvent(makeEvent("click"));
  t.btn("auto").dispatchEvent(makeEvent("click"));
  await tick();
  const [third, fourth] = t.reqs.filter((r) => r.url === C.MODE_URL).slice(2);
  t.answer(fourth, 500, { error: "x" });
  await tick();
  assert.equal(t.status.textContent, "", "nothing said while the earlier one is out");
  t.answer(third, 200, { mode: "leaving", rev: 3, connected: true });
  await tick();
  assert.equal(t.ctl.mode(), "leaving");
  assert.equal(t.status.textContent, "Could not change the Slack mode; it is still Leaving.");
});

test("a change made here reaches other tabs; their message carries no connection", async () => {
  const bus = [];
  const t = setup({ bus }), other = setup({ bus });
  await t.connect();
  await other.connect();
  t.ctl.setMode("leaving");
  await tick();
  t.answer(t.reqs.find((r) => r.url === C.MODE_URL), 200, { mode: "leaving", rev: 1, connected: true });
  await tick();
  assert.equal(other.ctl.mode(), "leaving");
  assert.equal(other.reqs.filter((r) => r.url === C.MODE_URL).length, 0);
  // A disconnected tab takes the mode but stays disconnected.
  other.intervals[0].fn();
  await tick();
  other.answer(other.beats()[1], 200, { mode: "leaving", rev: 1, connected: false });
  await tick();
  t.ctl.setMode("auto");
  await tick();
  t.answer(t.reqs.filter((r) => r.url === C.MODE_URL)[1], 200, { mode: "auto", rev: 2, connected: true });
  await tick();
  assert.equal(other.ctl.mode(), "auto");
  assert.equal(other.shows(), "offline");
  // An older or malformed message changes nothing.
  bus[0].postMessage({ mode: "leaving", rev: 1 });
  bus[0].postMessage({ mode: "leaving", rev: "9" });
  await tick();
  assert.equal(other.ctl.mode(), "auto");
});

test("recordInput sends an active heartbeat at once, replacing a queued one, offline too, never after pagehide", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  t.answer(t.beats()[0], 200, { mode: "leaving", rev: 1, connected: true });
  await tick();
  assert.equal(t.ctl.mode(), "leaving");
  // Frame input sends one active heartbeat and queues the next within the throttle.
  const f = t.field();
  f.dispatchEvent(trusted("input"));
  await tick();
  t.clock += 1000;
  f.dispatchEvent(trusted("input"));
  await tick();
  assert.equal(t.active().length, 1);
  assert.equal(t.pending().length, 1, "a throttled active heartbeat is queued");
  // recordInput sends at once and drops the queued one.
  t.clock += 500;
  const p = t.ctl.recordInput();
  assert.equal(typeof p.then, "function", "it returns a promise");
  await tick();
  assert.equal(t.active().length, 2);
  assert.deepEqual(Object.keys(t.active()[1].body).sort(), ["active", "id"]);
  assert.equal(t.pending().length, 0, "the queued heartbeat is cleared");
  t.runTimeouts();
  await tick();
  assert.equal(t.active().length, 2, "no second heartbeat from the cleared timer");
  // The server switches Leaving back to Auto on the active heartbeat.
  t.answer(t.active()[1], 200, { mode: "auto", rev: 2, connected: true });
  await p;
  await tick();
  assert.equal(t.ctl.mode(), "auto");
  // Offline still sends.
  t.intervals[0].fn();
  await tick();
  t.answer(t.beats()[t.beats().length - 1], 200, { mode: "auto", rev: 2, connected: false });
  await tick();
  assert.equal(t.shows(), "offline");
  t.ctl.recordInput();
  await tick();
  assert.equal(t.active().length, 3, "sent while not connected");
  // After pagehide nothing more is posted.
  t.win.dispatchEvent(makeEvent("pagehide", { bubbles: false }));
  await tick();
  const n = t.reqs.length;
  await t.ctl.recordInput();
  await tick();
  assert.equal(t.reqs.length, n, "no post after pagehide");
});

// ---- Auto's countdown (autoInMs) ------------------------------------------------------------

// countdownSetup is a page whose t.seen records what onCountdown reported. t.ticks() are the
// countdown's own pending timers; t.advance(ms) moves the clock and fires those that are due.
function countdownSetup(opt) {
  const t = setup(opt);
  t.ticks = () => t.pending().filter((x) => x.ms <= 1005);
  t.advance = (ms) => {
    const end = t.clock + ms;
    for (;;) {
      const next = t.ticks()[0];
      if (!next || next.at > end) break;
      t.clock = next.at;
      next.on = false;
      next.fn();
    }
    t.clock = end;
  };
  t.beat = async (body) => {
    t.intervals[t.intervals.length - 1].fn();
    await tick();
    t.answer(t.beats()[t.beats().length - 1], 200, body);
    await tick();
  };
  t.start = async (body) => {
    t.ctl.start();
    await tick();
    t.answer(t.beats()[t.beats().length - 1], 200, body);
    await tick();
  };
  return t;
}

test("clock and profileView: m:ss with ceil seconds, Leave (Auto) at zero, labels that do not tick", () => {
  assert.equal(C.clock(1799), "29:59");
  assert.equal(C.clock(60), "1:00");
  assert.equal(C.clock(9), "0:09");
  assert.equal(C.clock(3600), "1:00:00");
  assert.equal(C.clock(-3), "0:00");
  const a = C.profileView(true, "auto", 1799), b = C.profileView(true, "auto", 1798);
  assert.equal(a.state, "timer");
  assert.equal(a.mode, "Auto");
  assert.equal(a.time, "29:59");
  assert.equal(a.note, "Slack forwarding in 29:59");
  assert.equal(a.label, b.label, "the accessible name does not change each second");
  assert.equal(a.title, b.title);
  assert.doesNotMatch(a.label, /\d/);
  const z = C.profileView(true, "auto", 0);
  assert.equal(z.state, "auto-leave");
  assert.equal(z.mode, "Leave (Auto)");
  assert.equal(z.time, "");
  assert.equal(z.note, "Leave (Auto) · Forwarding questions to Slack");
  const l = C.profileView(true, "leaving", 0);
  assert.equal(l.state, "leaving", "manual Leaving stays distinct, whatever the countdown");
  assert.equal(l.mode, "Leaving");
  assert.equal(l.note, "");
  assert.deepEqual([C.profileView(true, "auto", null).state, C.profileView(true, "auto", null).mode, C.profileView(true, "auto", null).time], ["auto", "Auto", ""]);
  const off = C.profileView(false, "auto", 120);
  assert.equal(off.state, "off");
  assert.equal(off.label, "Profile");
  assert.equal(off.note, "");
});

test("autoInMs counts down in ceil seconds from a local deadline, one timer, no extra calls", async () => {
  const t = countdownSetup();
  await t.start({ mode: "auto", rev: 1, connected: true, autoInMs: 1799000 });
  assert.equal(t.ctl.countdown(), 1799);
  assert.equal(t.seen[t.seen.length - 1], 1799);
  assert.equal(t.ticks().length, 1, "one per-second timer");
  t.advance(1);
  assert.equal(t.ctl.countdown(), 1799, "1798.999 s left shows 29:59 (ceil)");
  t.advance(999);
  assert.equal(t.ctl.countdown(), 1798);
  const calls = t.reqs.length;
  t.advance(60000);
  assert.equal(t.ctl.countdown(), 1738);
  assert.equal(t.reqs.length, calls, "the countdown makes no API calls");
  assert.equal(t.ticks().length, 1);
  // Each second is reported once.
  const reported = t.seen.filter((s) => s === 1750);
  assert.equal(reported.length, 1);
  assert.equal(t.reqs.filter((r) => r.url === C.MODE_URL).length, 0);
});

test("boundaries: 1 ms is 1 s, 1000 ms is 1 s, 1001 ms is 2 s; zero is Leave (Auto) and stays Auto", async () => {
  const t = countdownSetup();
  await t.start({ mode: "auto", rev: 1, connected: true, autoInMs: 1001 });
  assert.equal(t.ctl.countdown(), 2);
  t.advance(1);
  assert.equal(t.ctl.countdown(), 1, "exactly 1000 ms left");
  t.advance(999);
  assert.equal(t.ctl.countdown(), 1, "1 ms left");
  t.advance(1);
  assert.equal(t.ctl.countdown(), 0);
  t.advance(10); // the tick fires just after the second turns
  assert.equal(t.seen[t.seen.length - 1], 0);
  assert.equal(t.ticks().length, 0, "the timer stops at zero");
  assert.equal(t.ctl.mode(), "auto", "the actual mode is still Auto");
  assert.equal(t.btn("auto").getAttribute("aria-checked"), "true");
  assert.equal(t.reqs.filter((r) => r.url === C.MODE_URL).length, 0, "no write on the timer");
  t.advance(600000);
  assert.equal(t.ctl.countdown(), 0, "never below zero");
  // autoInMs: 0 from the server is Leave (Auto) at once.
  const z = countdownSetup();
  await z.start({ mode: "auto", rev: 1, connected: true, autoInMs: 0 });
  assert.equal(z.ctl.countdown(), 0);
  assert.equal(z.ticks().length, 0);
  assert.equal(z.ctl.mode(), "auto");
  // A negative or fractional value is clamped and rounded.
  await z.beat({ mode: "auto", rev: 1, connected: true, autoInMs: -50 });
  assert.equal(z.ctl.countdown(), 0);
  await z.beat({ mode: "auto", rev: 1, connected: true, autoInMs: 1500.4 });
  assert.equal(z.ctl.countdown(), 2);
});

test("legacy answers without autoInMs, manual Leaving and a disconnect show no timer", async () => {
  const t = countdownSetup();
  await t.start({ mode: "auto", rev: 1, connected: true });
  assert.equal(t.ctl.countdown(), null, "no autoInMs: plain Auto");
  assert.equal(t.ticks().length, 0);
  for (const bad of ["600000", null, NaN, Infinity, true]) {
    await t.beat({ mode: "auto", rev: 1, connected: true, autoInMs: bad });
    assert.equal(t.ctl.countdown(), null, "autoInMs " + String(bad));
  }
  await t.beat({ mode: "auto", rev: 1, connected: true, autoInMs: 60000 });
  assert.equal(t.ctl.countdown(), 60);
  await t.beat({ mode: "auto", rev: 1, connected: true });
  assert.equal(t.ctl.countdown(), null, "an answer without it drops the timer");
  assert.equal(t.ticks().length, 0);
  await t.beat({ mode: "leaving", rev: 2, connected: true, autoInMs: 60000 });
  assert.equal(t.ctl.countdown(), null, "Leaving carries no timer, even if one is sent");
  assert.equal(t.ctl.mode(), "leaving");
  await t.beat({ mode: "auto", rev: 3, connected: true, autoInMs: 60000 });
  assert.equal(t.ctl.countdown(), 60);
  await t.beat({ mode: "auto", rev: 3, connected: false, autoInMs: 60000 });
  assert.equal(t.ctl.countdown(), null, "not connected: no timer");
  assert.equal(t.seen[t.seen.length - 1], null);
  assert.equal(t.ticks().length, 0);
  await t.beat({ mode: "auto", rev: 3, connected: true, autoInMs: 30000 });
  assert.equal(t.ctl.countdown(), 30, "reconnecting brings it back");
  t.intervals[t.intervals.length - 1].fn();
  await tick();
  t.beats()[t.beats().length - 1].reject(new Error("offline"));
  await tick();
  assert.equal(t.ctl.countdown(), null, "a failed heartbeat drops it");
});

test("a reset to a later deadline is taken; latency jitter does not jump the digits back", async () => {
  const t = countdownSetup();
  await t.start({ mode: "auto", rev: 1, connected: true, autoInMs: 600000 });
  t.advance(10000);
  assert.equal(t.ctl.countdown(), 590);
  // The next answer says 590.3 s left: 300 ms of extra latency. The digits stay.
  await t.beat({ mode: "auto", rev: 1, connected: true, autoInMs: 590300 });
  assert.equal(t.ctl.countdown(), 590);
  t.advance(1);
  assert.equal(t.ctl.countdown(), 590, "the earlier deadline is kept");
  // An earlier deadline (the server is ahead) is taken.
  await t.beat({ mode: "auto", rev: 1, connected: true, autoInMs: 500000 });
  assert.equal(t.ctl.countdown(), 500);
  // Activity on another device resets the timer: much later, taken.
  await t.beat({ mode: "auto", rev: 1, connected: true, autoInMs: 1800000 });
  assert.equal(t.ctl.countdown(), 1800);
  // From Leave (Auto) back to a fresh timer.
  await t.beat({ mode: "auto", rev: 1, connected: true, autoInMs: 0 });
  assert.equal(t.ctl.countdown(), 0);
  await t.beat({ mode: "auto", rev: 1, connected: true, autoInMs: 400 });
  assert.equal(t.ctl.countdown(), 1, "a new short timer after zero");
  assert.equal(t.ticks().length, 1);
});

test("late or skipped timers never drift: the countdown follows the deadline and the local clock", async () => {
  const t = countdownSetup();
  await t.start({ mode: "auto", rev: 1, connected: true, autoInMs: 120000 });
  // The browser throttles the page: the tick fires 37 s late.
  const tk = t.ticks()[0];
  t.clock += 37000;
  tk.on = false; tk.fn();
  assert.equal(t.ctl.countdown(), 83);
  // Each next tick is set for the next whole second of the deadline, not a fixed 1000 ms.
  const next = t.ticks()[0];
  assert.equal(next.ms, 1005, "83.000 s left: the next whole second, plus a margin");
  t.clock += 400;
  next.on = false; next.fn();
  assert.equal(t.ticks()[0].ms, 605, "82.6 s left: due at 82.0, not a fixed 1000 ms");
  // The server's clock is irrelevant: only the relative autoInMs and the local clock count,
  // even after the local clock jumps.
  t.clock = 5e12;
  await t.beat({ mode: "auto", rev: 1, connected: true, autoInMs: 42000, serverTime: 1 });
  assert.equal(t.ctl.countdown(), 42);
});

test("pagehide pauses the tick and pageshow resyncs; hidden pages do not tick", async () => {
  const t = countdownSetup();
  t.doc.visibilityState = "visible";
  await t.start({ mode: "auto", rev: 1, connected: true, autoInMs: 300000 });
  assert.equal(t.ticks().length, 1);
  t.win.dispatchEvent(makeEvent("pagehide", { bubbles: false }));
  assert.equal(t.ticks().length, 0, "no tick after pagehide");
  t.clock += 100000; // suspended in the back-forward cache
  t.win.dispatchEvent(makeEvent("pageshow", { bubbles: false, persisted: true }));
  assert.equal(t.ctl.countdown(), 200, "from the deadline at once");
  assert.equal(t.ticks().length, 1);
  await tick();
  // The heartbeat sent on pageshow resyncs it.
  t.answer(t.beats()[t.beats().length - 1], 200, { mode: "auto", rev: 1, connected: true, autoInMs: 1800000 });
  await tick();
  assert.equal(t.ctl.countdown(), 1800);
  // Hidden: the tick stops; shown: it goes on, and a heartbeat asks the server.
  t.doc.visibilityState = "hidden";
  t.doc.dispatchEvent(makeEvent("visibilitychange", { bubbles: false }));
  assert.equal(t.ticks().length, 0);
  t.clock += 60000;
  const before = t.beats().length;
  t.doc.visibilityState = "visible";
  t.doc.dispatchEvent(makeEvent("visibilitychange", { bubbles: false }));
  assert.equal(t.ctl.countdown(), 1740);
  assert.equal(t.ticks().length, 1);
  await tick();
  assert.equal(t.beats().length, before + 1);
});

test("stale and out-of-order answers do not regress the countdown", async () => {
  const t = countdownSetup();
  await t.start({ mode: "auto", rev: 1, connected: true, autoInMs: 1800000 });
  const iv = t.intervals[t.intervals.length - 1];
  iv.fn(); iv.fn();
  await tick();
  const [older, newer] = t.beats().slice(-2);
  t.answer(newer, 200, { mode: "auto", rev: 1, connected: true, autoInMs: 1200000 });
  await tick();
  assert.equal(t.ctl.countdown(), 1200);
  t.answer(older, 200, { mode: "auto", rev: 1, connected: true, autoInMs: 5000 }); // sent first
  await tick();
  assert.equal(t.ctl.countdown(), 1200, "an older request's timer is stale");
  // An older request's failure does not drop a newer timer.
  iv.fn(); iv.fn();
  await tick();
  const [a, b] = t.beats().slice(-2);
  t.answer(b, 200, { mode: "auto", rev: 1, connected: true, autoInMs: 900000 });
  await tick();
  a.reject(new Error("timed out"));
  await tick();
  assert.equal(t.ctl.countdown(), 900);
  // An older answer with an older revision on another mode changes nothing.
  iv.fn(); iv.fn();
  await tick();
  const [c, d] = t.beats().slice(-2);
  t.answer(d, 200, { mode: "auto", rev: 5, connected: true, autoInMs: 600000 });
  await tick();
  t.answer(c, 200, { mode: "leaving", rev: 4, connected: true });
  await tick();
  assert.equal(t.ctl.mode(), "auto");
  assert.equal(t.ctl.countdown(), 600);
});

test("a mode change hides the timer while it is out; the answer gives the new one", async () => {
  const t = countdownSetup();
  await t.start({ mode: "auto", rev: 1, connected: true, autoInMs: 0 });
  assert.equal(t.ctl.countdown(), 0);
  t.btn("leaving").dispatchEvent(makeEvent("click"));
  await tick();
  assert.equal(t.ctl.countdown(), null, "Leaving chosen: no Leave (Auto)");
  t.answer(t.reqs.find((r) => r.url === C.MODE_URL), 200, { mode: "leaving", rev: 2, connected: true });
  await tick();
  assert.equal(t.ctl.countdown(), null);
  t.btn("auto").dispatchEvent(makeEvent("click"));
  await tick();
  assert.equal(t.ctl.countdown(), null, "nothing until the server answers");
  t.answer(t.reqs.filter((r) => r.url === C.MODE_URL)[1], 200, { mode: "auto", rev: 3, connected: true, autoInMs: 1800000 });
  await tick();
  assert.equal(t.ctl.countdown(), 1800);
});

test("BroadcastChannel: a change carries the timer; an older or same-mode message does not regress it", async () => {
  const bus = [];
  const t = countdownSetup({ bus }), other = countdownSetup({ bus });
  await t.start({ mode: "leaving", rev: 1, connected: true });
  await other.start({ mode: "leaving", rev: 1, connected: true });
  t.ctl.setMode("auto");
  await tick();
  t.answer(t.reqs.find((r) => r.url === C.MODE_URL), 200, { mode: "auto", rev: 2, connected: true, autoInMs: 1800000 });
  await tick();
  assert.equal(other.ctl.mode(), "auto");
  assert.equal(other.ctl.countdown(), 1800, "the other tab shows the timer at once");
  other.advance(100000);
  assert.equal(other.ctl.countdown(), 1700);
  // A stale message (older revision) and a same-mode one leave the countdown alone.
  const sender = bus[0]; // t's channel
  sender.postMessage({ mode: "leaving", rev: 1 });
  sender.postMessage({ mode: "auto", rev: 2, autoInMs: 0 });
  await tick();
  assert.equal(other.ctl.mode(), "auto");
  assert.equal(other.ctl.countdown(), 1700);
  assert.equal(other.reqs.filter((r) => r.url === C.MODE_URL).length, 0);
});

test("desktop.html: the badge's digits are aria-hidden, the dropdown status is not a live region", () => {
  const fs = require("node:fs"), path = require("node:path");
  const html = fs.readFileSync(path.join(__dirname, "..", "desktop.html"), "utf8");
  assert.match(html, /<span class="ptime" id="profileTime" hidden aria-hidden="true"><\/span>/);
  const p = html.match(/<p class="ptimer" id="slackTimer"[^>]*>/);
  assert.ok(p, "the dropdown status line");
  assert.doesNotMatch(p[0], /aria-live|role="status"|role="alert"/);
  assert.match(html, /onCountdown:/);
  assert.match(html, /font-variant-numeric:tabular-nums/);
});
