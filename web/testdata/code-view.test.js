// Tests of the code view page's script (../code-view.js) in the desktop's code panel and
// elsewhere: what its home button, Escape and moving between files do. The script runs in a
// VM context on the fake DOM, with the API answered from fixtures.
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const W = require("../desktop-workspaces.js");
const { Window, makeEvent, tick } = require("./fakedom.js");

const ORIGIN = "https://desk.example", ROOT = "abcdefghijklmnop";
const SCRIPT = fs.readFileSync(path.join(__dirname, "..", "code-view.js"), "utf8");
const API = {
  ["/desk-api/code-view/roots/" + ROOT]: { id: ROOT, name: "api", branch: "feat/x", href: "/code-view/" + ROOT },
  ["/desk-api/code-view/roots/" + ROOT + "/tree?path="]: { path: "", entries: [{ name: "pkg", type: "dir" }, { name: "main.go", type: "file", size: 24 }] },
  ["/desk-api/code-view/roots/" + ROOT + "/file?path=main.go"]: { path: "main.go", size: 24, lang: "Go", text: "package main\n\nfunc main() {}\n", lines: 3, tokens: [0, 7, 0], kinds: ["k"] },
};

// The code view page's markup (code-view.html), built on the fake DOM.
function page(win) {
  const doc = win.document;
  const add = (parent, tag, id, attrs) => {
    const e = doc.createElement(tag);
    if (id) e.id = id;
    Object.entries(attrs || {}).forEach(([k, v]) => e.setAttribute(k, v));
    parent.appendChild(e);
    return e;
  };
  const header = add(doc.body, "header");
  add(header, "a", "home", { class: "home", href: "/desktop", target: "_top", title: "Open the desktop" });
  add(header, "button", "filesBtn");
  const where = add(header, "div");
  add(where, "a", "rootName", { href: "#" });
  add(where, "span", "branch");
  add(where, "span", "crumbs");
  add(header, "button", "wrapBtn");
  add(add(header, "button", "copyBtn"), "span", null, { class: "wide" });
  const main = add(doc.body, "main");
  add(add(main, "nav", "side"), "ul", "tree");
  const view = add(main, "section", "view");
  add(view, "div", "fileHead");
  add(view, "div", "msg");
  add(add(view, "div", "scroller"), "table", "code");
}

// Runs code-view.js in win, which shows /code-view/ROOT (at search), with this browser's
// storage holding seed (key to value) to start with.
function run(win, search, seed) {
  win._setURL(ORIGIN + "/code-view/" + ROOT + (search || ""));
  win.history.entries[0].url = win.location.href;
  page(win);
  const store = new Map(Object.entries(seed || {}));
  win.fetched = [];
  Object.assign(win, {
    addEventListener: win.addEventListener.bind(win),
    removeEventListener: win.removeEventListener.bind(win),
    dispatchEvent: win.dispatchEvent.bind(win),
    URL, URLSearchParams, setTimeout, clearTimeout, console,
    matchMedia: () => ({ matches: false }),
    CSS: { escape: (s) => String(s).replace(/["\\]/g, "\\$&") },
    localStorage: { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => store.set(k, String(v)) },
    navigator: {},
    fetch: (url) => {
      win.fetched.push(url);
      const body = API[url];
      if (!body) return Promise.resolve({ status: 404, ok: false, json: () => Promise.resolve({ error: "not found" }) });
      return Promise.resolve({ status: 200, ok: true, json: () => Promise.resolve(JSON.parse(JSON.stringify(body))) });
    },
  });
  vm.createContext(win);
  vm.runInContext(SCRIPT, win, { filename: "code-view.js" });
  win.store = store;
  return win;
}
const $ = (win, id) => win.document.getElementById(id);
const fileLink = (win, p) => $(win, "tree").querySelector('a[data-path="' + p + '"]');

// The desktop with its code panel, and the code view loaded in the panel's iframe. The code
// view's parent is the desktop as a page on this site sees it: its location, and postMessage
// that the desktop receives from the code view.
function inPanel(search) {
  const desk = new Window({ origin: ORIGIN, path: "/desktop#/" });
  const doc = desk.document, sheet = doc.createElement("section"), shade = doc.createElement("div"), app = doc.createElement("iframe");
  const title = doc.createElement("b"), link = doc.createElement("a"), closeBtn = doc.createElement("button");
  [app, shade, sheet].forEach((e) => doc.body.appendChild(e));
  [title, link, closeBtn].forEach((e) => sheet.appendChild(e));
  const panel = W.createCodePanel({ win: desk, doc, sheet, body: sheet, shade, title, link, closeBtn, inert: [app] });
  panel.open("/code-view/" + ROOT + (search || ""));
  const cw = panel.frame().contentWindow;
  cw.parent = cw.top = { location: desk.location, postMessage: (data, origin) => desk.receive(data, origin, cw) };
  run(cw, search);
  return { desk, panel, cw };
}

test("in the desktop's panel, the home button closes the panel instead of leaving", async () => {
  const { desk, panel, cw } = inPanel("?file=main.go&line=2");
  await tick();
  assert.equal($(cw, "home").title, "Close the code view");
  assert.equal($(cw, "home").click({ ctrlKey: true }), true, "a modified click keeps the link");
  assert.equal(panel.isOpen(), true);
  assert.equal($(cw, "home").click(), false, "no navigation");
  await tick();
  // (as JSON: the message was made in the page's realm)
  assert.equal(JSON.stringify(desk.posted), JSON.stringify([{ data: { type: W.CLOSE_MESSAGE }, targetOrigin: ORIGIN }]));
  assert.equal(panel.isOpen(), false);
  assert.equal(panel.frame(), null, "the iframe is released");
  await tick();
  assert.equal(desk.history.index, 0, "and its history entry");
});

test("in the desktop's panel, Escape closes the panel", async () => {
  const { panel, cw } = inPanel();
  await tick();
  const used = makeEvent("keydown", { key: "Escape" });
  used.preventDefault();
  $(cw, "tree").dispatchEvent(used);
  await tick();
  assert.equal(panel.isOpen(), true, "not when the page used the key");
  $(cw, "tree").dispatchEvent(makeEvent("keydown", { key: "Escape" }));
  await tick();
  assert.equal(panel.isOpen(), false);
});

test("in the desktop's panel, moving between files keeps one history entry", async () => {
  const { desk, cw } = inPanel();
  await tick();
  assert.equal(fileLink(cw, "main.go").click(), false);
  assert.equal(cw.location.search, "?file=main.go");
  assert.deepEqual(cw.history.calls.map((c) => c[0]), ["replace"]);
  await tick();
  assert.equal($(cw, "L1").localName, "tr", "the file is shown");
  $(cw, "rootName").click();
  assert.deepEqual(cw.history.calls.map((c) => c[0]), ["replace", "replace"]);
  assert.equal(cw.history.length, 1);
  assert.equal(desk.history.length, 2, "the desktop's entry for the panel only");
  // The viewer still records what was viewed for the desktop's Recent list.
  const recent = JSON.parse(cw.store.get("desk.codeRecent"));
  assert.equal(recent[0].id, ROOT);
});

test("on its own, the page keeps its links and its history", async () => {
  const win = run(new Window({ origin: ORIGIN }));
  await tick();
  assert.equal($(win, "home").title, "Open the desktop");
  assert.equal($(win, "home").target, "_top");
  assert.equal($(win, "home").click(), true, "the home button opens the desktop");
  assert.equal(fileLink(win, "main.go").click(), false);
  assert.deepEqual(win.history.calls.map((c) => c[0]), ["push"]);
  assert.equal(win.history.length, 2);
  win.document.body.dispatchEvent(makeEvent("keydown", { key: "Escape" }));
  assert.deepEqual(win.posted, []);
});

test("in another frame on this site, the home button opens the desktop in a new tab", async () => {
  const dash = new Window({ origin: ORIGIN, path: "/session/a1a1a1a1a1a1a1a1" });
  const f = dash.document.createElement("iframe");
  dash.document.body.appendChild(f);
  const win = run(f.contentWindow);
  await tick();
  assert.equal($(win, "home").target, "_blank");
  assert.equal($(win, "home").click(), true);
  assert.deepEqual(dash.posted, []);
  assert.equal(fileLink(win, "main.go").click(), false);
  assert.deepEqual(win.history.calls.map((c) => c[0]), ["push"]);
});

test("a code link in the dashboard opens in the panel, and the code view there closes it", async () => {
  // the desktop, its dashboard frame with a conversation link, and the panel
  const desk = new Window({ origin: ORIGIN, path: "/desktop#/session/a1a1a1a1a1a1a1a1" });
  const doc = desk.document, app = doc.createElement("iframe"), sheet = doc.createElement("section"), closeBtn = doc.createElement("button");
  doc.body.appendChild(app);
  doc.body.appendChild(sheet);
  sheet.appendChild(closeBtn);
  const panel = W.createCodePanel({ win: desk, doc, sheet, body: sheet, title: doc.createElement("b"), link: doc.createElement("a"), closeBtn, inert: [app] });
  const dash = app.contentWindow;
  dash._setURL(ORIGIN + "/session/a1a1a1a1a1a1a1a1");
  const a = dash.document.createElement("a");
  a.href = ORIGIN + "/code-view/" + ROOT + "?file=main.go&line=3";
  a.target = "_blank";
  dash.document.body.appendChild(a);
  W.interceptCodeLinks(dash.document, ORIGIN, (href, from) => panel.open(href, from));
  assert.equal(a.click(), false);
  assert.equal(app.inert, true);
  const cw = panel.frame().contentWindow;
  cw.parent = cw.top = { location: desk.location, postMessage: (data, origin) => desk.receive(data, origin, cw) };
  run(cw, "?file=main.go&line=3");
  await tick();
  assert.equal($(cw, "L3").classList.contains("sel"), true, "the link's line is selected");
  assert.ok(cw.fetched.includes("/desk-api/code-view/roots/" + ROOT + "/file?path=main.go"));
  $(cw, "home").click();
  await tick();
  assert.equal(panel.isOpen(), false);
  assert.equal(app.inert, false);
  assert.equal(dash.document.activeElement, a, "focus is back on the link");
  assert.equal(dash.location.pathname, "/session/a1a1a1a1a1a1a1a1", "the dashboard never moved");
});

// The code view and the desktop keep this browser's recent code by the same rules
// (desktop-workspaces.js, addRecent): one entry per root and file, newest first, no root-only
// entry once the root has files, bounded; lists older pages kept, one entry per root, are put
// in order on the first write.
test("the code view keeps recent code by the desktop's rules, from older lists too", async () => {
  const T = Date.now() - 60000, OTHER = "bbbbbbbbbbbbbbbb";
  const legacy = [
    { id: ROOT, name: "api-then", branch: "old", file: "main.go", line: 9, at: T - 1000 }, // the file opened again
    { id: OTHER, name: "web", branch: "main", file: "/src/app.js/", line: "3", at: T - 2000 },
    { id: ROOT, name: "api", branch: "feat/x", file: "", line: 0, at: T - 500 }, // the root, which has files
    { id: "NOT-AN-ID", name: "x", at: T }, null, "text",
  ];
  const win = run(new Window({ origin: ORIGIN }), "?file=main.go&line=2", { "desk.codeRecent": JSON.stringify(legacy) });
  await tick();
  const read = () => JSON.parse(win.store.get("desk.codeRecent"));
  let got = read();
  const x = (file, line) => ({ id: ROOT, name: "api", branch: "feat/x", file, line });
  assert.deepEqual(got, W.addRecent(legacy, x("main.go", 2), got[0].at));
  assert.deepEqual(got.map((e) => [e.id, e.file, e.line]), [[ROOT, "main.go", 2], [OTHER, "src/app.js", 3]]);
  assert.ok(got[0].at > T);

  // A line clicked: the same file's entry, at its new line.
  let before = got;
  $(win, "code").querySelector('a[data-n="3"]').click();
  got = read();
  assert.deepEqual(got, W.addRecent(before, x("main.go", 3), got[0].at));
  assert.equal(got.filter((e) => e.id === ROOT && e.file === "main.go").length, 1);

  // The root at no file: nothing new, the root has a file.
  before = got;
  $(win, "rootName").click();
  assert.deepEqual(read(), before);
});
