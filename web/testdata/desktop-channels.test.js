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
  const win = new Window({ path: "/desktop" }), doc = win.document;
  const intervals = [];
  win.setInterval = (fn, ms) => { intervals.push({ fn, ms, on: true }); return intervals.length; };
  win.clearInterval = (n) => { if (intervals[n - 1]) intervals[n - 1].on = false; };
  const timeouts = [];
  win.setTimeout = (fn, ms) => { timeouts.push({ fn, ms, on: true }); return timeouts.length; };
  win.clearTimeout = (n) => { if (timeouts[n - 1]) timeouts[n - 1].on = false; };
  win.crypto = { getRandomValues: (a) => { for (let i = 0; i < a.length; i++) a[i] = (i * 37 + 11) & 255; return a; } };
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
  const t = { win, doc, group, status, hint, offline, conn: [], frame, intervals, timeouts, reqs: [], clock: 1000, signedOut: 0 };
  t.ctl = C.createSlackMode({
    win, group, status, hint, offline, onConnected: (c) => { t.conn.push(c); }, frame: () => frame, now: () => t.clock, signedOut: () => { t.signedOut++; },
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
  // field is a textarea in the dashboard frame's current document.
  t.field = () => {
    const d = frame.contentDocument, f = d.createElement("textarea");
    d.body.appendChild(f);
    return f;
  };
  return t;
}
function trusted(type, init) { return makeEvent(type, Object.assign({ isTrusted: true }, init || {})); }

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
  t.frame.contentDocument.body.dispatchEvent(trusted("submit"));
  await tick();
  assert.equal(t.active().length, 3, "the new document's input counts, once");
  t.ctl.stop();
});

test("in the frame, a press on a control or Enter in a field counts; a link, text or other key does not", async () => {
  const t = setup();
  t.ctl.start();
  await tick();
  const d = t.frame.contentDocument;
  const link = d.createElement("a"), text = d.createElement("p"), send = d.createElement("button");
  link.setAttribute("href", "/session/x");
  [link, text, send].forEach((n) => d.body.appendChild(n));
  const field = t.field();
  link.dispatchEvent(trusted("click"));
  text.dispatchEvent(trusted("click"));
  field.dispatchEvent(trusted("keydown", { key: "s" }));
  await tick();
  assert.equal(t.active().length, 0, "reading is not activity");
  send.dispatchEvent(trusted("click"));
  await tick();
  assert.equal(t.active().length, 1, "a button press is");
  t.clock += C.ACTIVE_MS;
  field.dispatchEvent(trusted("keydown", { key: "Enter" }));
  await tick();
  assert.equal(t.active().length, 2, "Enter in a field is");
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
