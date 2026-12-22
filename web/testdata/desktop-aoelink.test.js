// Tests of the dashboard session connection watch (DeskAoeLink, inline in ../desktop.html):
// which of AoE's reconnect buttons count, which one Reconnect presses, and how it follows the
// frame's documents. Fake frames and elements; nothing is fetched.
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const html = fs.readFileSync(path.join(__dirname, "..", "desktop.html"), "utf8");
const src = html.match(/<script>\n(\/\/ ---- DeskAoeLink[\s\S]*?)<\/script>/)[1];
const L = (() => { const m = { exports: {} }; new Function("module", src)(m); return m.exports; })();

// A small element tree: enough for querySelectorAll, closest, parentNode and layout.
function el(attrs, parent) {
  const e = {
    attrs: Object.assign({}, attrs), parentNode: parent || null, isConnected: true, disabled: false,
    shown: true, clicks: 0, children: [],
    getAttribute(n) { return n in this.attrs ? this.attrs[n] : null; },
    getClientRects() { return this.shown ? [{}] : []; },
    closest(sel) {
      for (let x = this; x; x = x.parentNode) {
        if ("hidden" in x.attrs || x.attrs["aria-hidden"] === "true" || "inert" in x.attrs) {
          if (sel.includes("[hidden]")) return x;
        }
      }
      return null;
    },
    click() { this.clicks++; }
  };
  if (parent) parent.children.push(e);
  return e;
}
function all(root) { const out = []; (function walk(x) { out.push(x); x.children.forEach(walk); })(root); return out; }
function makeDoc() {
  const root = el({});
  const doc = {
    documentElement: root, activeElement: null,
    querySelectorAll(sel) {
      if (sel === '[data-testid="live-updates-status"], [role="alert"] > span') {
        return all(root).filter((x) => x.attrs["data-testid"] === "live-updates-status" ||
          (x.attrs.tag === "span" && x.parentNode.attrs.role === "alert"));
      }
      assert.strictEqual(sel, 'button[data-testid="acp-reconnect"]');
      return all(root).filter((x) => x.attrs.tag === "button" && x.attrs["data-testid"] === "acp-reconnect");
    }
  };
  return doc;
}
function setup() {
  const observers = [];
  const timers = [];
  const win = { location: { origin: "https://d.example" }, setTimeout(fn) { timers.push(fn); } };
  function fwinFor() {
    return {
      location: { origin: "https://d.example" },
      getComputedStyle: (e) => ({ visibility: e.attrs.vis || "visible", display: "block" }),
      MutationObserver: function (cb) { this.cb = cb; this.on = false; this.observe = () => { this.on = true; observers.push(this); }; this.disconnect = () => { this.on = false; }; }
    };
  }
  const frame = { contentDocument: makeDoc(), contentWindow: fwinFor() };
  const changes = [];
  const link = L.createAoeLink({ win, frame: () => frame, onChange: (s) => changes.push(s) });
  const flush = () => { while (timers.length) timers.shift()(); };
  return { frame, link, changes, observers, flush, fwinFor, win };
}
const btn = (parent, extra) => el(Object.assign({ tag: "button", "data-testid": "acp-reconnect" }, extra), parent);

test("no button: not lost; a visible AoE reconnect button: lost", () => {
  const t = setup();
  assert.deepStrictEqual(t.link.check(), { lost: false, count: 0, busy: false, delayed: false });
  const b = btn(t.frame.contentDocument.documentElement);
  t.observers[0].cb(); t.flush();
  assert.strictEqual(t.link.state().lost, true);
  assert.strictEqual(t.changes.length, 2);
  b.isConnected = false; t.observers[0].cb(); t.flush();
  assert.strictEqual(t.link.state().lost, false);
});

test("hidden, unlaid-out or other buttons do not count", () => {
  const t = setup(), r = t.frame.contentDocument.documentElement;
  btn(el({ hidden: "" }, r));
  btn(r).shown = false;
  btn(r, { vis: "hidden" });
  el({ tag: "button", "data-testid": "other" }, r);
  el({ tag: "button", text: "Reconnect" }, r);
  assert.strictEqual(t.link.check().lost, false);
});

test("mutations are batched into one check", () => {
  const t = setup();
  t.link.check();
  const n = t.changes.length;
  btn(t.frame.contentDocument.documentElement);
  for (let i = 0; i < 20; i++) t.observers[0].cb();
  t.flush();
  assert.strictEqual(t.changes.length, n + 1);
});

test("reconnect presses exactly the one button on screen, found anew", () => {
  const t = setup(), r = t.frame.contentDocument.documentElement;
  const hidden = btn(r); hidden.shown = false;
  const b = btn(r);
  assert.strictEqual(t.link.reconnect(), true);
  assert.strictEqual(b.clicks, 1);
  assert.strictEqual(hidden.clicks, 0);
  b.isConnected = false;
  assert.strictEqual(t.link.reconnect(), false);
  assert.strictEqual(b.clicks, 1);
});

test("a disabled button shows busy and is not pressed", () => {
  const t = setup(), b = btn(t.frame.contentDocument.documentElement);
  b.disabled = true;
  assert.deepStrictEqual(t.link.check(), { lost: true, count: 1, busy: true, delayed: false });
  assert.strictEqual(t.link.reconnect(), false);
  assert.strictEqual(b.clicks, 0);
});

test("several visible buttons: lost, but nothing is pressed", () => {
  const t = setup(), d = t.frame.contentDocument, r = d.documentElement;
  const p1 = el({}, r), p2 = el({}, r);
  const b1 = btn(p1), b2 = btn(p2);
  d.activeElement = el({ tag: "textarea" }, p2);
  assert.deepStrictEqual(t.link.check(), { lost: true, count: 2, busy: false, delayed: false });
  assert.strictEqual(t.link.reconnect(), false);
  assert.deepStrictEqual([b1.clicks, b2.clicks], [0, 0]);
  b1.shown = false;
  assert.strictEqual(t.link.reconnect(), true);
  assert.deepStrictEqual([b1.clicks, b2.clicks], [0, 1]);
});

test("the observer ignores style and class churn", () => {
  const t = setup();
  t.link.check();
  assert.doesNotMatch(src, /"style"|"class"/);
});

test("a new document in the frame is watched instead of the old one", () => {
  const t = setup();
  btn(t.frame.contentDocument.documentElement);
  assert.strictEqual(t.link.check().lost, true);
  const old = t.observers[0];
  t.frame.contentDocument = makeDoc(); t.frame.contentWindow = t.fwinFor();
  assert.strictEqual(t.link.check().lost, false);
  assert.strictEqual(old.on, false);
  assert.strictEqual(t.observers[1].on, true);
});

test("a missing, empty or other-site frame is not lost and never throws", () => {
  const t = setup();
  t.frame.contentDocument = null;
  assert.strictEqual(t.link.check().lost, false);
  t.frame.contentDocument = makeDoc();
  t.frame.contentWindow = { get location() { throw new Error("cross-origin"); } };
  assert.strictEqual(t.link.check().lost, false);
  assert.strictEqual(t.link.reconnect(), false);
});

test("desktop.html: the shortcut sits in the connection popover under its details", () => {
  assert.strictEqual((html.match(/id="aoeLost"/g) || []).length, 1);
  const pop = html.match(/<div id="connpanel"[\s\S]*?<div id="profilepanel"/)[0];
  assert.ok(pop.indexOf('id="aoeLost"') > pop.indexOf("</dl>"), "shortcut not below the details");
  assert.ok(pop.indexOf('id="aoeLost"') < pop.indexOf('class="plabel"'), "shortcut not in the first section");
  assert.doesNotMatch(html, /class="aoelost"/);
  assert.match(html, /<p class="vh" id="aoeLive" role="status"><\/p>/);
  assert.match(html, /\.conn\[data-state="warn"\]/);
  assert.match(html, /<dt>AoE session<\/dt><dd id="connAoe">/);
  assert.match(html, /Use Reconnect in the affected pane/);
  assert.equal(L.SELECTOR, 'button[data-testid="acp-reconnect"]');
  assert.doesNotMatch(src, /fetch\(|reload\(|setInterval|location\.(href|assign|replace)|activeElement/);
});

test("dashboard notices prompt even without a session reconnect button", () => {
  const t = setup(), root = t.frame.contentDocument.documentElement;
  const notice = el({ "data-testid": "live-updates-status" }, root);
  assert.equal(t.link.check().delayed, true);
  assert.equal(t.link.reconnect(), false);
  notice.shown = false;
  const msg = el({ tag: "span" }, el({ role: "alert" }, root));
  msg.textContent = "Failed to save";
  assert.equal(t.link.check().delayed, false);
  msg.textContent = "Daemon unreachable. Reconnecting…";
  assert.equal(t.link.check().delayed, true);
  msg.isConnected = false;
  assert.equal(t.link.check().delayed, false);
});

test("short drops stay quiet and a dismissed reminder stays away until recovery", () => {
  const shown = [], pending = new Set();
  const reminder = L.createReminder({
    setTimeout(fn, ms) { assert.equal(ms, 8000); pending.add(fn); return fn; },
    clearTimeout(fn) { pending.delete(fn); }
  }, (issue) => shown.push(issue));
  function expire() { for (const fn of pending) { pending.delete(fn); fn(); } }
  reminder.update("session");
  reminder.update("");
  expire();
  assert.deepEqual(shown.filter(Boolean), []);
  reminder.update("session");
  const first = [...pending][0];
  reminder.update("session");
  reminder.update("offline");
  assert.deepEqual([...pending], [first]);
  expire();
  assert.equal(shown.at(-1), "offline");
  reminder.update("session");
  assert.equal(shown.at(-1), "session");
  reminder.dismiss();
  reminder.update("offline");
  expire();
  assert.equal(shown.at(-1), "");
  reminder.update("");
  reminder.update("session");
  expire();
  assert.equal(shown.at(-1), "session");
  reminder.update("");
  assert.equal(shown.at(-1), "");
});

test("AoE expiry signal and early token form reach the desktop only from its current frame", () => {
  const t = setup();
  let expired = 0;
  const link = L.createAoeLink({win: t.win, frame: () => t.frame, onExpired: () => expired++});
  const input = el({});
  input.shown = false;
  function replaceFrame(origin) {
    const doc = makeDoc(), win = Object.assign(new EventTarget(), t.fwinFor());
    win.location.origin = origin;
    doc.querySelector = selector => {
      assert.equal(selector, 'form input#token[placeholder="Paste token or URL"]');
      return input;
    };
    t.frame.contentDocument = doc;
    t.frame.contentWindow = win;
    link.check();
    return win;
  }
  const original = replaceFrame(t.win.location.origin);
  assert.equal(expired, 0);
  original.dispatchEvent(new Event("aoe:token-expired"));
  assert.equal(expired, 1);
  input.shown = true;
  const foreign = replaceFrame("https://elsewhere.example");
  original.dispatchEvent(new Event("aoe:token-expired"));
  foreign.dispatchEvent(new Event("aoe:token-expired"));
  assert.equal(expired, 1);
  const current = replaceFrame(t.win.location.origin);
  assert.equal(expired, 2);
  link.stop();
  current.dispatchEvent(new Event("aoe:token-expired"));
  assert.equal(expired, 2);
});
