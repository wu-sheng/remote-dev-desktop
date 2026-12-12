// Tests of the code view page's script (../code-view.js) in the desktop's code panel and
// elsewhere: what its home button, Escape and moving between files do, and its Files and
// Changes tabs, with Changes in Tree and List, filtered, and opening each change's diff. The
// script runs in a VM context on the fake DOM, with the API answered from fixtures.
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
  ["/desk-api/code-view/roots/" + ROOT + "/find?scope=all&q=main"]: { query: "main", scope: "all", git: true, total: 1, results: [{ path: "src/main.go", name: "main.go", dir: "src" }] },
  ["/desk-api/code-view/roots/" + ROOT + "/changes?scope=worktree"]: { scope: "worktree", branch: "feat", changes: [
    { path: "a.txt", status: "modified", short: "MM", staged: true, unstaged: true },
    { path: "b.txt", orig: "old.txt", status: "renamed", short: "R", staged: true },
    { path: "docs/guide/intro.md", status: "untracked", short: "??", unstaged: true, untracked: true },
    { path: "new.txt", status: "untracked", short: "??", unstaged: true, untracked: true },
    { path: "src/pkg/new/name.go", orig: "src/old/name.go", status: "renamed", short: "R", staged: true },
    { path: "src/pkg/util.go", status: "modified", short: "M", unstaged: true },
  ] },
  ["/desk-api/code-view/roots/" + ROOT + "/changes?scope=main"]: { scope: "main", base: "main", ahead: 1, changes: [
    { path: "a.txt", status: "modified", short: "M" },
    { path: "ui/web/src/api/client.ts", status: "added", short: "A" },
    { path: "ui/web/src/pages/Pass.vue", status: "modified", short: "M" },
  ] },
  ["/desk-api/code-view/roots/" + ROOT + "/diff?scope=worktree&path=src%2Fpkg%2Fnew%2Fname.go&side=staged"]: { scope: "worktree", path: "src/pkg/new/name.go",
    orig: "src/old/name.go", side: "staged", status: "renamed", left: { label: "HEAD" }, right: { label: "index (staged)" },
    diff: { added: 1, removed: 1, hunks: [{ oldStart: 1, oldLines: 1, newStart: 1, newLines: 1, lines: [{ op: "-", old: 1, text: "package old" }, { op: "+", new: 1, text: "package new" }] }] } },
  ["/desk-api/code-view/roots/" + ROOT + "/diff?scope=worktree&path=docs%2Fguide%2Fintro.md&side=unstaged"]: { scope: "worktree", path: "docs/guide/intro.md", side: "unstaged",
    status: "untracked", state: "added", left: { label: "nothing", empty: true }, right: { label: "working tree" },
    diff: { added: 1, removed: 0, hunks: [{ oldStart: 0, oldLines: 0, newStart: 1, newLines: 1, lines: [{ op: "+", new: 1, text: "# Intro" }] }] } },
  ["/desk-api/code-view/roots/" + ROOT + "/diff?scope=main&path=ui%2Fweb%2Fsrc%2Fpages%2FPass.vue"]: { scope: "main", path: "ui/web/src/pages/Pass.vue", status: "modified",
    left: { label: "main" }, right: { label: "this branch" },
    diff: { added: 1, removed: 0, hunks: [{ oldStart: 1, oldLines: 0, newStart: 1, newLines: 1, lines: [{ op: "+", new: 1, text: "<template/>" }] }] } },
  ["/desk-api/code-view/roots/" + ROOT + "/diff?scope=worktree&path=a.txt&side=unstaged"]: { scope: "worktree", path: "a.txt", side: "unstaged", status: "modified", lang: "Plain text",
    left: { label: "index" }, right: { label: "working tree" },
    diff: { added: 1, removed: 1, hunks: [{ oldStart: 1, oldLines: 1, newStart: 1, newLines: 1, lines: [{ op: "-", old: 1, text: "one" }, { op: "+", new: 1, text: "ONE" }] }] } },
  ["/desk-api/code-view/roots/" + ROOT + "/diff?scope=worktree&path=b.txt&side=staged"]: { scope: "worktree", path: "b.txt", orig: "old.txt", side: "staged", status: "renamed", state: "renamed",
    left: { label: "HEAD", path: "old.txt" }, right: { label: "index (staged)", path: "b.txt" } },
  ["/desk-api/code-view/roots/" + ROOT + "/diff?scope=main&path=a.txt"]: { scope: "main", path: "a.txt", status: "modified", left: { label: "main" }, right: { label: "this branch" },
    diff: { added: 1, removed: 0, hunks: [{ oldStart: 1, oldLines: 0, newStart: 1, newLines: 1, lines: [{ op: "+", new: 1, text: "added on branch" }] }] } },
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
  const side = add(main, "nav", "side");
  const tabs = add(side, "div", null, { class: "sidetabs" });
  add(tabs, "button", "tabFiles");
  add(tabs, "button", "tabChanges");
  const search = add(side, "div", null, { class: "search" });
  add(search, "input", "search");
  const clear = add(search, "button", "searchClear");
  clear.hidden = true;
  const scopes = add(side, "div", "scopes");
  scopes.hidden = true;
  add(scopes, "button", "scopeWork");
  add(scopes, "button", "scopeMain");
  const fp = add(side, "div", "filesPane");
  add(fp, "ul", "tree");
  const results = add(fp, "div", "results");
  results.hidden = true;
  const cp = add(side, "div", "changesPane");
  cp.hidden = true;
  const layout = add(add(cp, "div", null, { class: "ctools" }), "div", null, { class: "clayout", role: "group" });
  add(layout, "button", "layoutTree", { type: "button", "aria-pressed": "true" });
  add(layout, "button", "layoutList", { type: "button", "aria-pressed": "false" });
  add(cp, "div", "changes");
  const view = add(main, "section", "view");
  add(view, "div", "fileHead");
  add(view, "div", "msg");
  add(add(view, "div", "scroller"), "table", "code");
  const diff = add(view, "div", "diff");
  diff.hidden = true;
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

// ---- Files / Changes, filename search and diffs --------------------------------------------

function standalone() {
  const win = run(new Window({ origin: ORIGIN }));
  return win;
}
const all = (win, sel) => $(win, sel ? sel : "changes");

test("the Files and Changes tabs switch the side panel", async () => {
  const win = standalone();
  await tick();
  assert.equal($(win, "filesPane").hidden, false);
  assert.equal($(win, "changesPane").hidden, true);
  assert.equal($(win, "scopes").hidden, true);
  $(win, "tabChanges").click();
  await tick(5);
  assert.equal($(win, "tabChanges").getAttribute("aria-selected"), "true");
  assert.equal($(win, "filesPane").hidden, true);
  assert.equal($(win, "changesPane").hidden, false);
  assert.equal($(win, "scopes").hidden, false, "the scope tabs show in Changes");
  $(win, "tabFiles").click();
  await tick(5);
  assert.equal($(win, "filesPane").hidden, false);
});

// A change's row by its path and the side its diff opens (staged, unstaged, or "" for main).
const change = (win, p, side) => $(win, "changes").querySelector('.centry[data-path="' + p + '"][data-side="' + (side || "") + '"]');
// A section's tree as folders ("name (count)", "closed" when closed) and file rows.
function shape(ul) {
  return ul.children.map((li) => {
    const [b, kids] = li.children;
    if (!b.classList.contains("cfolder")) return b.querySelector(".cpath").textContent;
    const open = b.getAttribute("aria-expanded") === "true";
    assert.equal(kids.hidden, !open, "a folder's list shows when it is open");
    return [b.querySelector(".cfname").textContent + " (" + b.querySelector(".ccount").textContent + ")" + (open ? "" : " closed"), shape(kids)];
  });
}
// Each section of the Changes pane: its heading and its tree.
const sections = (win) => {
  const out = [], kids = $(win, "changes").children;
  kids.forEach((e, i) => { if (e.classList.contains("cgrouphead") && kids[i + 1] && kids[i + 1].classList.contains("ctree")) out.push([e.textContent, shape(kids[i + 1])]); });
  return out;
};
const typeFilter = async (win, text) => {
  $(win, "search").value = text;
  $(win, "search").dispatchEvent(makeEvent("input"));
  await new Promise((r) => setTimeout(r, 170)); // past the input debounce
};

test("Changes shows each of the staged, unstaged and untracked groups in folders", async () => {
  const win = standalone();
  await tick();
  $(win, "tabChanges").click();
  await tick(5);
  assert.equal($(win, "layoutTree").getAttribute("aria-pressed"), "true", "the tree to start with");
  assert.equal($(win, "layoutList").getAttribute("aria-pressed"), "false");
  // Folders first, then files, each by name; a folder holding one folder and no file is one row.
  assert.deepEqual(sections(win), [
    ["Staged", [["src/pkg/new (1)", ["name.go from src/old/name.go"]], "a.txt", "b.txt from old.txt"]],
    ["Unstaged", [["src/pkg (1)", ["util.go"]], "a.txt"]],
    ["Untracked", [["docs/guide (1)", ["intro.md"]], "new.txt"]],
  ]);
  const folder = $(win, "changes").querySelector(".cfolder");
  assert.equal(folder.localName, "button", "a folder is a button: Enter and Space open and close it");
  assert.equal(folder.type, "button");
  assert.equal(folder.getAttribute("aria-label"), "src/pkg/new, 1 changed file");
  assert.equal(folder.title, "src/pkg/new/");
});

test("List shows each change's whole path, as before, and the choice is kept in this browser", async () => {
  const win = standalone();
  await tick();
  $(win, "tabChanges").click();
  await tick(5);
  $(win, "layoutList").click();
  await tick();
  assert.equal($(win, "layoutList").getAttribute("aria-pressed"), "true");
  assert.equal($(win, "layoutTree").getAttribute("aria-pressed"), "false");
  assert.equal(win.store.get("desk.codeChangesLayout"), "list");
  const box = $(win, "changes");
  assert.deepEqual(box.querySelectorAll(".cgrouphead").map((h) => h.textContent), ["Staged", "Unstaged", "Untracked"]);
  assert.equal(box.querySelectorAll(".cfolder").length, 0, "no folders");
  // In the server's order, a.txt both staged and unstaged.
  assert.deepEqual(box.querySelectorAll(".centry").map((e) => e.getAttribute("data-side") + " " + e.querySelector(".cpath").textContent), [
    "staged a.txt", "staged old.txt → b.txt", "staged src/old/name.go → src/pkg/new/name.go",
    "unstaged a.txt", "unstaged src/pkg/util.go", "unstaged docs/guide/intro.md", "unstaged new.txt",
  ]);
  assert.equal(change(win, "src/pkg/util.go", "unstaged").querySelector(".cdir").textContent, "src/pkg/");

  // A page opened later starts with List.
  const again = run(new Window({ origin: ORIGIN }), "", { "desk.codeChangesLayout": "list" });
  await tick();
  $(again, "tabChanges").click();
  await tick(5);
  assert.equal($(again, "layoutList").getAttribute("aria-pressed"), "true");
  assert.equal($(again, "changes").querySelectorAll(".cfolder").length, 0);
  $(again, "layoutTree").click();
  await tick();
  assert.equal(again.store.get("desk.codeChangesLayout"), "tree");
  assert.ok($(again, "changes").querySelectorAll(".cfolder").length > 0);
});

test("clicking a changed file shows its diff hunks, with line numbers", async () => {
  const win = standalone();
  await tick();
  $(win, "tabChanges").click();
  await tick(5);
  change(win, "a.txt", "unstaged").click();
  await tick(5);
  assert.ok(win.document.body.className.includes("diffing"), "the main pane shows the diff");
  const diff = $(win, "diff");
  const adds = diff.querySelectorAll(".drow.add"), dels = diff.querySelectorAll(".drow.del");
  assert.equal(adds.length, 1);
  assert.equal(dels.length, 1);
  assert.ok(adds[0].textContent.includes("ONE"));
  assert.ok(dels[0].textContent.includes("one"));
  assert.ok(diff.textContent.includes("index → working tree"), "the two sides are labeled");
  // The current file's contents stay reachable.
  assert.ok(diff.querySelectorAll("button").some((b) => b.textContent === "Open file"));
});

test("a pure rename says no content change and shows no hunks", async () => {
  const win = standalone();
  await tick();
  $(win, "tabChanges").click();
  await tick(5);
  change(win, "b.txt", "staged").click(); // the staged rename with no edit
  await tick(5);
  const diff = $(win, "diff");
  assert.ok(diff.textContent.includes("Renamed"), "it is labeled a rename");
  assert.equal(diff.querySelectorAll(".drow").length, 0, "no diff rows for a pure rename");
});

test("filename search lists matches that link to the file", async () => {
  const win = standalone();
  await tick();
  $(win, "search").value = "main";
  $(win, "search").dispatchEvent(makeEvent("input"));
  await new Promise((r) => setTimeout(r, 170)); // past the input debounce
  const res = $(win, "results");
  assert.equal(res.hidden, false);
  const rows = res.querySelectorAll(".rfile");
  assert.equal(rows.length, 1);
  assert.ok(rows[0].textContent.includes("main.go"));
  assert.equal(rows[0].getAttribute("href"), "/code-view/" + ROOT + "?file=src/main.go");
});

test("the main scope shows commits ahead, and re-entering Changes refetches", async () => {
  const win = standalone();
  await tick();
  const worktreeFetches = () => win.fetched.filter((u) => u.endsWith("/changes?scope=worktree")).length;
  $(win, "tabChanges").click();
  await tick(5);
  assert.equal(worktreeFetches(), 1);

  $(win, "scopeMain").click();
  await tick(5);
  const box = $(win, "changes");
  assert.ok(box.textContent.includes("vs main"));
  assert.ok(box.textContent.includes("1 commit ahead"));
  assert.ok(box.querySelectorAll(".centry").some((e) => e.textContent.includes("a.txt")));

  // Returning to the Files tab and back refetches the current scope (agents edit meanwhile).
  const before = win.fetched.filter((u) => u.indexOf("/changes?scope=") >= 0).length;
  $(win, "tabFiles").click();
  await tick(5);
  $(win, "tabChanges").click();
  await tick(5);
  const after = win.fetched.filter((u) => u.indexOf("/changes?scope=") >= 0).length;
  assert.ok(after > before, "Changes refetched on re-entry");
});

test("nested files and renames open their own diff, side and scope, from the tree and the list", async () => {
  const win = standalone();
  await tick();
  $(win, "tabChanges").click();
  await tick(5);
  const diffURL = () => win.fetched.filter((u) => u.indexOf("/diff?") >= 0).pop();
  change(win, "src/pkg/new/name.go", "staged").click();
  await tick(5);
  assert.equal(diffURL(), "/desk-api/code-view/roots/" + ROOT + "/diff?scope=worktree&path=src%2Fpkg%2Fnew%2Fname.go&side=staged");
  assert.ok($(win, "diff").textContent.includes("src/old/name.go → src/pkg/new/name.go"), "the rename's two names");
  assert.ok($(win, "diff").textContent.includes("package new"), "an edited rename shows its hunks");
  change(win, "docs/guide/intro.md", "unstaged").click();
  await tick(5);
  assert.equal(diffURL(), "/desk-api/code-view/roots/" + ROOT + "/diff?scope=worktree&path=docs%2Fguide%2Fintro.md&side=unstaged", "untracked opens the working tree side");

  // The open change stays marked when the layout changes.
  $(win, "layoutList").click();
  await tick();
  assert.equal(change(win, "docs/guide/intro.md", "unstaged").getAttribute("aria-current"), "true");
  assert.equal($(win, "changes").querySelectorAll(".centry.cur").length, 1);
  change(win, "src/pkg/new/name.go", "staged").click();
  await tick(5);
  assert.equal(diffURL(), "/desk-api/code-view/roots/" + ROOT + "/diff?scope=worktree&path=src%2Fpkg%2Fnew%2Fname.go&side=staged");
  $(win, "layoutTree").click();
  await tick();
  assert.equal(change(win, "src/pkg/new/name.go", "staged").getAttribute("aria-current"), "true");

  // Compared with main: one tree of the branch's changes, and its own scope.
  $(win, "scopeMain").click();
  await tick(5);
  assert.deepEqual(shape($(win, "changes").querySelector(".ctree")),
    [["ui/web/src (2)", [["api (1)", ["client.ts"]], ["pages (1)", ["Pass.vue"]]]], "a.txt"]);
  change(win, "ui/web/src/pages/Pass.vue", "").click();
  await tick(5);
  assert.equal(diffURL(), "/desk-api/code-view/roots/" + ROOT + "/diff?scope=main&path=ui%2Fweb%2Fsrc%2Fpages%2FPass.vue");
  assert.ok($(win, "diff").textContent.includes("main → this branch"));
});

test("a filter shows the matching files in open folders, and clearing it brings the folders back as they were", async () => {
  const win = standalone();
  await tick();
  $(win, "tabChanges").click();
  await tick(5);
  const folder = (label) => $(win, "changes").querySelectorAll(".cfolder").find((b) => b.querySelector(".cfname").textContent === label);
  folder("src/pkg").click(); // closed by hand
  folder("docs/guide").click();
  assert.deepEqual(sections(win)[1], ["Unstaged", [["src/pkg (1) closed", ["util.go"]], "a.txt"]]);
  assert.equal(change(win, "src/pkg/util.go", "unstaged").getClientRects().length, 0, "hidden in its closed folder");

  // Matching the path, the closed folder is open for the filter; folder names match too.
  await typeFilter(win, "util");
  assert.deepEqual(sections(win), [["Unstaged", [["src/pkg (1)", ["util.go"]]]]]);
  assert.equal(change(win, "src/pkg/util.go", "unstaged").getClientRects().length, 1);
  await typeFilter(win, "src/");
  assert.deepEqual(sections(win), [
    ["Staged", [["src/pkg/new (1)", ["name.go from src/old/name.go"]]]],
    ["Unstaged", [["src/pkg (1)", ["util.go"]]]],
  ]);
  // A rename matches by the name it had, too.
  await typeFilter(win, "old.txt");
  assert.deepEqual(sections(win), [["Staged", ["b.txt from old.txt"]]]);
  // Enter opens the first match.
  await typeFilter(win, "intro");
  $(win, "search").dispatchEvent(makeEvent("keydown", { key: "Enter" }));
  await tick(5);
  assert.ok(win.fetched.pop().includes("path=docs%2Fguide%2Fintro.md"));
  // A folder closed while filtering is closed for that filter only.
  folder("docs/guide").click();
  assert.deepEqual(sections(win), [["Untracked", [["docs/guide (1) closed", ["intro.md"]]]]]);

  $(win, "searchClear").click();
  assert.deepEqual(sections(win), [
    ["Staged", [["src/pkg/new (1)", ["name.go from src/old/name.go"]], "a.txt", "b.txt from old.txt"]],
    ["Unstaged", [["src/pkg (1) closed", ["util.go"]], "a.txt"]],
    ["Untracked", [["docs/guide (1) closed", ["intro.md"]], "new.txt"]],
  ]);
  // The folders stay as they were when the list is read again, and in List the filter applies too.
  $(win, "tabFiles").click();
  await tick(5);
  $(win, "tabChanges").click();
  await tick(5);
  assert.equal(sections(win)[1][1][0][0], "src/pkg (1) closed");
  $(win, "layoutList").click();
  await typeFilter(win, "util");
  assert.deepEqual($(win, "changes").querySelectorAll(".centry").map((e) => e.getAttribute("data-path")), ["src/pkg/util.go"]);
});
