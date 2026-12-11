// Tests of the desktop's File Workspaces script (../desktop-workspaces.js): the last-hour
// filter, aoe's grouping, the File Workspaces menu and the code panel. Everything runs on
// fixtures and a fake DOM: nothing is fetched. Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const W = require("../desktop-workspaces.js");
const { Window, makeEvent, tick } = require("./fakedom.js");

const NOW = Date.parse("2026-12-11T12:00:00Z");
const ORIGIN = "https://desk.example";
function fixture() { return JSON.parse(fs.readFileSync(path.join(__dirname, "sessions.json"), "utf8")); }
function shape(list) {
  return list.groups.map((g) => [g.title, g.sections.map((s) => [s.title, s.sessions.map((x) => x.title)])]);
}

// ---- the last hour ------------------------------------------------------------------------

test("a session is listed when live or active at most an hour ago", () => {
  const at = (iso) => ({ status: "Idle", created_at: iso });
  assert.equal(W.recentlyActive(at("2026-12-11T11:00:00.000Z"), NOW), true, "exactly an hour ago");
  assert.equal(W.recentlyActive(at("2026-12-11T10:59:59.999Z"), NOW), false, "a millisecond more");
  assert.equal(W.recentlyActive(at("2026-12-11T12:05:00Z"), NOW), true, "a clock ahead of this one");
  assert.equal(W.recentlyActive({ status: "Idle", created_at: "2026-12-01T00:00:00Z", last_accessed_at: "2026-12-11T11:59:00Z" }, NOW), true);
  assert.equal(W.recentlyActive({ status: "Stopped", created_at: "2026-12-01T00:00:00Z", idle_entered_at: "2026-12-11T11:01:00Z" }, NOW), true);
  for (const status of ["Running", "Starting", "Waiting"]) {
    assert.equal(W.recentlyActive({ status, created_at: "2020-01-01T00:00:00Z" }, NOW), true, status);
  }
  for (const status of ["Idle", "Error", "Stopped", "Unknown"]) {
    assert.equal(W.recentlyActive({ status, created_at: "2020-01-01T00:00:00Z", last_accessed_at: null }, NOW), false, status);
  }
  assert.equal(W.recentlyActive({ status: "Idle", created_at: "not a time", last_accessed_at: "" }, NOW), false);
  assert.equal(W.recentlyActive({ status: "Idle" }, NOW), false);
});

test("the list keeps the sessions of the last hour, and the window rolls", () => {
  const ids = (now) => W.menuGroups(fixture(), now).groups.flatMap((g) => g.sections.flatMap((s) => s.sessions.map((x) => x.id)));
  const at12 = ids(NOW);
  assert.deepEqual(at12.slice().sort(), ["a1a1a1a1a1a1a1a1", "a2a2a2a2a2a2a2a2", "a4a4a4a4a4a4a4a4", "b5b5b5b5b5b5b5b5",
    "c6c6c6c6c6c6c6c6", "d7d7d7d7d7d7d7d7", "e8e8e8e8e8e8e8e8", "g0g0g0g0g0g0g0g0", "h1h1h1h1h1h1h1h1"]);
  // At 12:30 the edge session (idle since 11:00) and app main (accessed 11:10) have aged out;
  // API refactor, accessed at 11:30, is exactly on the line.
  const at1230 = ids(NOW + 30 * 60 * 1000);
  assert.ok(!at1230.includes("a4a4a4a4a4a4a4a4") && !at1230.includes("g0g0g0g0g0g0g0g0"));
  assert.ok(at1230.includes("a1a1a1a1a1a1a1a1") && at1230.includes("a2a2a2a2a2a2a2a2"));
});

test("activity labels say why a session is listed", () => {
  assert.equal(W.activityLabel({ status: "Running" }, NOW), "Running");
  assert.equal(W.activityLabel({ status: "Idle", last_accessed_at: "2026-12-11T11:48:00Z" }, NOW), "Idle · 12 min ago");
  assert.equal(W.activityLabel({ status: "Idle", created_at: "2026-12-11T11:59:45Z" }, NOW), "Idle · just now");
});

// ---- grouping -----------------------------------------------------------------------------

test("by group: aoe's Custom Group order with full nested paths, Ungrouped first", () => {
  const list = W.menuGroups(fixture(), NOW);
  assert.equal(list.groupBy, "group");
  assert.equal(list.sort, "custom");
  assert.deepEqual(shape(list), [
    ["Ungrouped", [[null, ["Notes"]]]],
    // pinned first; a workspace the Custom order lacks next; then the order's
    ["work", [[null, ["App feature", "Multi", "Edge"]]]],
    // "work/api/" is "work/api"; two sessions of one worktree stay together, in aoe's order
    ["work / api", [[null, ["API refactor", "API tests"]]]],
    ["work / web", [[null, ["Web"]]]],
    ["personal", [[null, ["Scratchpad"]]]],
    // a Group the order does not list goes after the listed ones; zeta has no recent session
    ["app", [[null, ["app main"]]]],
  ]);
  assert.equal(list.groups[2].hint, "work/api");
});

test("by group under Name: groups and rows A to Z", () => {
  const env = fixture();
  env.sidebar_view.sort = "name";
  assert.deepEqual(shape(W.menuGroups(env, NOW)).map((g) => g[0]), ["Ungrouped", "app", "personal", "work", "work / api", "work / web"]);
  assert.deepEqual(shape(W.menuGroups(env, NOW))[3][1][0][1], ["App feature", "Edge", "Multi"]);
});

test("by repository: repositories with their Groups, Multi-repo and Scratch last", () => {
  const env = fixture();
  env.sidebar_view.group_by = "project";
  assert.deepEqual(shape(W.menuGroups(env, NOW)), [
    // repositories the Custom order lacks come first, newest first; /home/u/src/old has no recent session
    ["notes", [[null, ["Notes"]]]],
    ["web", [["work / web", ["Web"]]]],
    // a Group named after its repository goes straight under the header, before the subgroups
    ["app", [[null, ["app main"]], ["work", ["App feature"]]]],
    ["api", [["work", ["Edge"]], ["work / api", ["API refactor", "API tests"]]]],
    // a session over several repositories is Multi-repo, in its Group
    ["Multi-repo", [["work", ["Multi"]]]],
    // Scratch sessions are never split into Groups
    ["Scratch", [[null, ["Scratchpad"]]]],
  ]);
  const api = W.menuGroups(env, NOW).groups[3];
  assert.equal(api.hint, "/home/u/src/api");
});

test("by repository under Newest first: headers by their newest session", () => {
  const env = fixture();
  env.sidebar_view = { group_by: "project", sort: "newest" };
  assert.deepEqual(shape(W.menuGroups(env, NOW)).map((g) => g[0]), ["notes", "app", "api", "web", "Multi-repo", "Scratch"]);
});

test("a list without a view is by repository in Custom order, and bad rows are dropped", () => {
  const env = fixture();
  delete env.sidebar_view;
  delete env.group_order;
  env.sessions.push({ id: "x".repeat(65), status: "Running" }, "text", { id: 42, status: "Running" });
  const list = W.menuGroups(env, NOW);
  assert.equal(list.groupBy, "project");
  assert.equal(list.sort, "custom");
  assert.equal(list.groups.flatMap((g) => g.sections.flatMap((s) => s.sessions)).length, 9);
  assert.deepEqual(W.menuGroups({}, NOW).groups, []);
});

test("aoe's group path helpers", () => {
  assert.deepEqual(W.mergeGroupOrder({ b: ["x", "y"], a: ["y", "z"], c: "bad" }), ["y", "z", "x"]);
  const cmp = W.groupPathComparator(["b", "a", "a/2", "a/1"]);
  assert.deepEqual(["a/1", "c", "a", "b", "a/2", "a/3"].sort(cmp), ["b", "a", "a/2", "a/1", "a/3", "c"]);
  const ws = W.buildWorkspaces([
    { id: "1", main_repo_path: "/r/", project_path: "/r/wt", branch: "f" },
    { id: "2", main_repo_path: null, project_path: "/r", branch: "f" },
    { id: "3", project_path: "/r", branch: null },
  ]);
  assert.deepEqual(ws.map((w) => [w.id, w.sessions.map((s) => s.id)]), [["/r::f", ["1", "2"]], ["/r::__session__::3", ["3"]]]);
});

// ---- the File Workspaces menu -------------------------------------------------------------

const ROOTS = {
  a1a1a1a1a1a1a1a1: { roots: [{ id: "aaaaaaaaaaaaaaaa", name: "feat-x", branch: "feat/x", primary: true },
    { id: "cccccccccccccccc", name: "shared", branch: "main" }] },
  // one worktree in two sessions
  a2a2a2a2a2a2a2a2: { roots: [{ id: "aaaaaaaaaaaaaaaa", name: "feat-x", branch: "feat/x", primary: true }] },
  e8e8e8e8e8e8e8e8: { roots: [{ id: "eeeeeeeeeeeeeeee", name: "api", branch: "multi", primary: true },
    { id: "ffffffffffffffff", name: "web", branch: "multi" }] },
  b5b5b5b5b5b5b5b5: { roots: [], note: "The session's directory no longer exists." },
};

function menuEnv(opts) {
  opts = opts || {};
  const win = new Window({ origin: ORIGIN, path: "/desktop" });
  const doc = win.document, box = doc.createElement("div");
  doc.body.appendChild(box);
  const calls = [];
  let env = fixture(), now = NOW, fail = opts.fail || (() => false);
  const getJSON = (url) => {
    calls.push(url);
    if (fail(url)) return Promise.reject(Object.assign(new Error("HTTP 502"), { status: 502 }));
    if (url === W.SESSIONS_URL) return Promise.resolve(JSON.parse(JSON.stringify(env)));
    const m = /^\/desk-api\/code-view\/sessions\/(.+)$/.exec(url);
    if (m && ROOTS[m[1]]) return Promise.resolve(JSON.parse(JSON.stringify(ROOTS[m[1]])));
    if (m) return Promise.reject(Object.assign(new Error("HTTP 404"), { status: 404 }));
    return Promise.reject(new Error("unexpected " + url));
  };
  const recent = [
    { id: "cccccccccccccccc", name: "shared", branch: "main", file: "x.go", line: 3, at: NOW - 1000 },
    { id: "zzzzzzzzzzzzzzzz", name: "gone", branch: "", file: "old.go", line: 1, at: NOW - 2000 },
    { id: "ffffffffffffffff", name: "web", branch: "multi", file: "", line: 0, at: NOW - 3000 },
  ];
  const item = (x) => {
    const a = doc.createElement("a");
    a.className = "codeitem";
    a.setAttribute("data-root", x.id);
    a.textContent = x.name + " {" + x.id + "}" + (x.file ? " " + x.file : "");
    return a;
  };
  const menu = W.createWorkspaceMenu({ doc, container: box, getJSON, item, recent: () => recent,
    now: () => now, current: () => opts.current || "a1a1a1a1a1a1a1a1" });
  return { win, doc, box, menu, calls, set env(v) { env = v; }, get env() { return env; }, set now(v) { now = v; },
    set fail(f) { fail = f; } };
}
const details = (box, id) => box.querySelector('details[data-session="' + id + '"]');
const headers = (box) => box.querySelectorAll("h3.cgroup").map((h) => h.textContent);
const recentRoots = (box) => box.children[0].hidden ? [] : box.children[0].querySelectorAll("a").map((a) => a.getAttribute("data-root"));

test("the menu lists the groups, opens the current session and keeps Recent to listed worktrees", async () => {
  const m = menuEnv();
  await m.menu.open();
  await tick(5);
  assert.deepEqual(headers(m.box), ["Ungrouped", "work", "work / api", "work / web", "personal", "app"]);
  assert.equal(m.box.querySelectorAll("details").length, 9);
  const cur = details(m.box, "a1a1a1a1a1a1a1a1");
  assert.equal(cur.open, true);
  assert.ok(cur.classList.contains("cur"));
  assert.deepEqual(cur.querySelectorAll("a").map((a) => a.textContent), ["feat-x {aaaaaaaaaaaaaaaa}", "shared {cccccccccccccccc}"]);
  assert.equal(details(m.box, "a2a2a2a2a2a2a2a2").open, false);
  // Every listed session's worktrees are read once; nothing else is fetched.
  assert.equal(m.calls[0], W.SESSIONS_URL);
  assert.equal(m.calls[1], "/desk-api/code-view/sessions/a1a1a1a1a1a1a1a1");
  assert.equal(m.calls.length, 10);
  assert.ok(m.calls.every((u) => u === W.SESSIONS_URL || u.startsWith("/desk-api/code-view/sessions/")));
  // Recent code only of worktrees the listed sessions have: the old one is not shown.
  assert.deepEqual(recentRoots(m.box), ["cccccccccccccccc", "ffffffffffffffff"]);
  // A session with no worktree says why; one aoe has but the code view does not know yet too.
  const b5 = details(m.box, "b5b5b5b5b5b5b5b5");
  b5.open = true;
  b5.dispatchEvent(makeEvent("toggle", { bubbles: false }));
  assert.match(b5.textContent, /no longer exists/);
  const c6 = details(m.box, "c6c6c6c6c6c6c6c6");
  c6.open = true;
  c6.dispatchEvent(makeEvent("toggle", { bubbles: false }));
  assert.match(c6.textContent, /no worktrees on record/);
});

test("Recent hides code of sessions that left the last hour", async () => {
  const m = menuEnv();
  const env = fixture();
  Object.assign(env.sessions.find((s) => s && s.id === "e8e8e8e8e8e8e8e8"), { status: "Idle" }); // last active Dec 9
  m.env = env;
  await m.menu.open();
  await tick(5);
  assert.deepEqual(recentRoots(m.box), ["cccccccccccccccc"]);
});

test("a refresh follows aoe's list and keeps open sessions open", async () => {
  const m = menuEnv();
  await m.menu.open();
  await tick(5);
  const cur = details(m.box, "a1a1a1a1a1a1a1a1"), web = details(m.box, "b5b5b5b5b5b5b5b5");
  web.open = true;
  web.dispatchEvent(makeEvent("toggle", { bubbles: false }));
  m.box.scrollTop = 120;
  const env = fixture();
  env.sessions.push({ id: "n2n2n2n2n2n2n2n2", title: "New one", group_path: "work", project_path: "/home/u/src/new",
    status: "Running", created_at: "2026-12-11T12:20:00Z" });
  m.env = env;
  m.now = NOW + 30 * 60 * 1000;
  const before = m.calls.length;
  await m.menu.refresh();
  await tick(5);
  assert.equal(details(m.box, "a1a1a1a1a1a1a1a1"), cur, "the same element");
  assert.equal(cur.open, true);
  assert.equal(details(m.box, "b5b5b5b5b5b5b5b5"), web);
  assert.equal(web.open, true);
  assert.match(cur.textContent, /feat-x/);
  assert.equal(m.box.scrollTop, 120);
  assert.equal(details(m.box, "a4a4a4a4a4a4a4a4"), null, "aged out");
  assert.ok(details(m.box, "n2n2n2n2n2n2n2n2"));
  assert.deepEqual(m.menu.expanded().sort(), ["a1a1a1a1a1a1a1a1", "b5b5b5b5b5b5b5b5"]);
  // The open sessions' worktrees are read again, and the new session's once.
  const again = m.calls.slice(before);
  assert.equal(again[0], W.SESSIONS_URL);
  assert.deepEqual(again.slice(1).sort(), ["/desk-api/code-view/sessions/a1a1a1a1a1a1a1a1",
    "/desk-api/code-view/sessions/b5b5b5b5b5b5b5b5", "/desk-api/code-view/sessions/n2n2n2n2n2n2n2n2"]);
});

test("a failed first read says so; a failed refresh keeps the list", async () => {
  const m = menuEnv({ fail: (u) => u === W.SESSIONS_URL });
  await m.menu.open();
  assert.match(m.box.textContent, /Could not load sessions/);
  m.fail = () => false;
  await m.menu.open();
  await tick(5);
  assert.equal(headers(m.box).length, 6);
  m.fail = (u) => u === W.SESSIONS_URL;
  await m.menu.refresh();
  assert.equal(headers(m.box).length, 6);
  assert.doesNotMatch(m.box.textContent, /Could not load/);
});

test("a worktree read that fails is retried when the session is opened again", async () => {
  let failing = true;
  const m = menuEnv({ fail: (u) => failing && u.endsWith("/a2a2a2a2a2a2a2a2") });
  await m.menu.open();
  await tick(5);
  const d = details(m.box, "a2a2a2a2a2a2a2a2");
  d.open = true;
  d.dispatchEvent(makeEvent("toggle", { bubbles: false }));
  await tick(3);
  assert.match(d.textContent, /Could not load worktrees/);
  failing = false;
  d.open = false;
  d.dispatchEvent(makeEvent("toggle", { bubbles: false }));
  d.open = true;
  d.dispatchEvent(makeEvent("toggle", { bubbles: false }));
  await tick(3);
  assert.match(d.textContent, /feat-x/);
});

// ---- code view links ----------------------------------------------------------------------

test("only code view pages on this site are code links", () => {
  assert.equal(W.codeTarget(ORIGIN + "/code-view/abcdefghijklmnop?file=a%20b.go&line=3", ORIGIN), "/code-view/abcdefghijklmnop?file=a%20b.go&line=3");
  assert.equal(W.codeTarget("/code-view/abcdefghijklmnop#L4", ORIGIN), "/code-view/abcdefghijklmnop#L4");
  for (const href of ["https://other.example/code-view/abcdefghijklmnop", "/code-view/ABCDEFGHIJKLMNOP", "/code-view/abcdefghijklmnop/x",
    "/code-view/-/code-view.js", "/session/abc", "javascript:alert(1)", "", null]) {
    assert.equal(W.codeTarget(href, ORIGIN), null, String(href));
  }
});

// ---- the code panel -----------------------------------------------------------------------

function desktop() {
  const win = new Window({ origin: ORIGIN, path: "/desktop#/session/a1a1a1a1a1a1a1a1" });
  const doc = win.document, $ = (tag, id, parent) => {
    const e = doc.createElement(tag);
    if (id) e.id = id;
    (parent || doc.body).appendChild(e);
    return e;
  };
  const menuBtn = $("button", "codeBtn"), stage = $("div", "stage");
  const app = $("iframe", "app", stage), shade = $("div", "viewerShade", stage), sheet = $("section", "viewer", stage);
  shade.hidden = sheet.hidden = true;
  const bar = $("div", null, sheet), title = $("b", "viewerTitle", bar), link = $("a", "viewerOpen", bar), closeBtn = $("button", "viewerClose", bar);
  const panel = W.createCodePanel({ win, doc, sheet, body: sheet, shade, title, link, closeBtn, inert: [app] });
  // the dashboard in the frame, showing a conversation with an agent's code link
  const dash = app.contentWindow;
  dash._setURL(ORIGIN + "/session/a1a1a1a1a1a1a1a1");
  const msg = dash.document.createElement("div"), a = dash.document.createElement("a"), label = dash.document.createElement("span");
  a.href = ORIGIN + "/code-view/abcdefghijklmnop?file=src/main.go&line=42";
  a.target = "_blank";
  label.textContent = "src/main.go:42";
  a.appendChild(label);
  msg.appendChild(a);
  dash.document.body.appendChild(msg);
  return { win, doc, app, shade, sheet, title, link, closeBtn, panel, menuBtn, dash, dashLink: a, dashLabel: label, dashMessage: msg };
}
const frames = (d) => d.sheet.querySelectorAll("iframe");

test("the panel opens the code over the dashboard and closes back to it", async () => {
  const d = desktop();
  d.menuBtn.focus();
  const length = d.win.history.length;
  d.panel.open("/code-view/abcdefghijklmnop?file=a.go&line=3", d.menuBtn);
  assert.equal(d.panel.isOpen(), true);
  const f = frames(d);
  assert.equal(f.length, 1);
  assert.equal(f[0].src, "/code-view/abcdefghijklmnop?file=a.go&line=3");
  assert.ok(f[0].hasAttribute("data-code-panel"));
  assert.equal(d.sheet.hidden, false);
  assert.equal(d.shade.hidden, false);
  assert.equal(d.app.inert, true, "the dashboard stays loaded, out of reach");
  assert.equal(d.link.href, "/code-view/abcdefghijklmnop?file=a.go&line=3", "a direct link to copy or open");
  assert.equal(d.doc.activeElement, d.closeBtn);
  assert.equal(d.win.history.length, length + 1);
  assert.equal(d.win.location.href, ORIGIN + "/desktop#/session/a1a1a1a1a1a1a1a1", "the address stays the desktop's");

  // Another link while open replaces the code view, not the history entry.
  d.panel.open("/code-view/bcdefghijklmnopq");
  assert.equal(frames(d).length, 1);
  assert.equal(frames(d)[0].src, "/code-view/bcdefghijklmnopq");
  assert.equal(f[0].parentNode, null, "the first iframe is gone");
  assert.equal(d.win.history.length, length + 1);

  d.closeBtn.click();
  assert.equal(d.panel.isOpen(), false);
  assert.equal(frames(d).length, 0, "the iframe is released");
  assert.equal(d.sheet.hidden, true);
  assert.equal(d.shade.hidden, true);
  assert.equal(d.app.inert, false);
  assert.equal(d.doc.activeElement, d.menuBtn, "focus goes back");
  await tick();
  assert.equal(d.win.history.index, 0, "its history entry is taken back");
});

test("Back closes the panel", async () => {
  const d = desktop();
  d.panel.open("/code-view/abcdefghijklmnop");
  d.win.history.back();
  await tick();
  assert.equal(d.panel.isOpen(), false);
  assert.equal(frames(d).length, 0);
  assert.deepEqual(d.win.history.calls.filter((c) => c[0] === "go"), [["go", -1]], "and goes back no further");
  assert.equal(d.win.history.length, 2, "Forward is still there");
});

test("Escape closes the panel unless the page used it", async () => {
  const d = desktop();
  d.panel.open("/code-view/abcdefghijklmnop");
  const used = makeEvent("keydown", { key: "Escape" });
  used.preventDefault();
  d.closeBtn.dispatchEvent(used);
  assert.equal(d.panel.isOpen(), true);
  d.closeBtn.dispatchEvent(makeEvent("keydown", { key: "Enter" }));
  assert.equal(d.panel.isOpen(), true);
  d.closeBtn.dispatchEvent(makeEvent("keydown", { key: "Escape" }));
  assert.equal(d.panel.isOpen(), false);
  await tick();
  assert.equal(d.win.history.index, 0);
});

test("the shade closes the panel", () => {
  const d = desktop();
  d.panel.open("/code-view/abcdefghijklmnop");
  d.shade.click();
  assert.equal(d.panel.isOpen(), false);
});

test("closing leaves history alone when the panel's entry is no longer the last", async () => {
  const d = desktop();
  d.panel.open("/code-view/abcdefghijklmnop");
  // The dashboard moved on its own: a frame's entry after the panel's in the joint history,
  // where the desktop's own entry and state stay the panel's.
  const h = d.win.history;
  h.entries.push({ state: h.state, url: d.win.location.href });
  h.index++;
  d.closeBtn.click();
  await tick();
  assert.equal(d.panel.isOpen(), false);
  assert.deepEqual(d.win.history.calls.filter((c) => c[0] === "go"), []);
});

test("the address bar follows the code view inside the panel", () => {
  const d = desktop();
  d.panel.open("/code-view/abcdefghijklmnop");
  const cw = frames(d)[0].contentWindow;
  cw._setURL(ORIGIN + "/code-view/abcdefghijklmnop?file=b.go&line=9");
  cw.document.title = "b.go · api · Code · Sheng's Remote Development Desktop";
  d.panel.sync();
  assert.equal(d.link.href, "/code-view/abcdefghijklmnop?file=b.go&line=9");
  assert.equal(d.title.textContent, "b.go · api");
  cw._setURL(ORIGIN + "/login?next=x");
  d.panel.sync();
  assert.equal(d.link.href, "/code-view/abcdefghijklmnop?file=b.go&line=9", "only code view pages");
});

// ---- across windows -----------------------------------------------------------------------

test("a code link in the dashboard opens in the panel on a plain click only", () => {
  const d = desktop();
  const opened = [];
  let reached = 0;
  d.dashMessage.addEventListener("click", () => { reached++; }); // the dashboard's own handler
  assert.equal(W.interceptCodeLinks(d.dash.document, ORIGIN, (href, a) => { opened.push([href, a]); d.panel.open(href, a); }), true);
  assert.equal(W.interceptCodeLinks(d.dash.document, ORIGIN, () => opened.push("twice")), false, "once per document");

  for (const init of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
    assert.equal(d.dashLabel.click(init), true, JSON.stringify(init) + " keeps the default");
  }
  assert.equal(reached, 5);
  assert.deepEqual(opened, []);

  assert.equal(d.dashLabel.click(), false, "a plain click does not open a tab");
  assert.equal(reached, 5, "the dashboard does not see it");
  assert.deepEqual(opened, [["/code-view/abcdefghijklmnop?file=src/main.go&line=42", d.dashLink]]);
  assert.equal(frames(d)[0].src, "/code-view/abcdefghijklmnop?file=src/main.go&line=42");

  // Other links in the conversation are the dashboard's.
  d.panel.close(true);
  for (const href of ["https://other.example/code-view/abcdefghijklmnop", ORIGIN + "/session/b5b5b5b5b5b5b5b5"]) {
    d.dashLink.href = href;
    assert.equal(d.dashLabel.click(), true, href);
  }
  d.dashLink.href = "/code-view/abcdefghijklmnop";
  d.dashLink.setAttribute("download", "");
  assert.equal(d.dashLabel.click(), true, "a download");
  assert.equal(opened.length, 1);
});

test("focus goes back to the dashboard link that opened the panel", () => {
  const d = desktop();
  W.interceptCodeLinks(d.dash.document, ORIGIN, (href, a) => d.panel.open(href, a));
  d.dashLabel.click();
  assert.equal(d.doc.activeElement, d.closeBtn);
  d.panel.close();
  assert.equal(d.dash.document.activeElement, d.dashLink);
});

test("the code view in the panel closes it by message; other windows cannot", async () => {
  const d = desktop();
  d.panel.open("/code-view/abcdefghijklmnop");
  const cw = frames(d)[0].contentWindow;
  cw._setURL(ORIGIN + "/code-view/abcdefghijklmnop");
  const other = new Window({ origin: ORIGIN, path: "/code-view/abcdefghijklmnop" });
  const foreign = new Window({ origin: "https://evil.example", path: "/" });
  d.win.receive({ type: W.CLOSE_MESSAGE }, ORIGIN, other);
  d.win.receive({ type: W.CLOSE_MESSAGE }, "*", foreign);
  d.win.receive({ type: "something else" }, ORIGIN, cw);
  await tick();
  assert.equal(d.panel.isOpen(), true);
  d.win.receive({ type: W.CLOSE_MESSAGE }, ORIGIN, cw);
  await tick();
  assert.equal(d.panel.isOpen(), false);
});
