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

// ---- worktree rows ------------------------------------------------------------------------

const A = "a".repeat(16), B = "b".repeat(16), C = "c".repeat(16), Z = "z".repeat(16);

test("a session's roots are checked, with their kind and absolute path", () => {
  assert.deepEqual(W.cleanRoots({ roots: [
    { id: A, name: "api", branch: "main", git: true, primary: true, path: "/src/api", href: "/code-view/" + A, extra: 1 },
    { id: B, name: "pinned", branch: "1a2b3c4", git: true, detached: true, path: "/src/pinned" },
    { id: C, name: "notes", detached: true, path: "relative/notes" }, // detached means nothing without Git
    { id: Z, name: "z", git: "yes", branch: 7, path: 42 },
    { id: "NOT-AN-ID", name: "x" }, { id: A, name: 3 }, null, "text",
  ] }), [
    { id: A, name: "api", branch: "main", git: true, detached: false, primary: true, path: "/src/api" },
    { id: B, name: "pinned", branch: "1a2b3c4", git: true, detached: true, primary: false, path: "/src/pinned" },
    { id: C, name: "notes", branch: "", git: false, detached: false, primary: false, path: "" },
    { id: Z, name: "z", branch: "", git: false, detached: false, primary: false, path: "" },
  ]);
  assert.deepEqual(W.cleanRoots(null), []);
  assert.deepEqual(W.cleanRoots({ roots: "x" }), []);
});

test("code view links carry the root's id and a path inside it, never its directory", () => {
  assert.equal(W.codeHref(A), "/code-view/" + A);
  assert.equal(W.codeHref(A, "a b/c#d?.go", 3), "/code-view/" + A + "?file=a%20b/c%23d%3F.go&line=3");
  assert.equal(W.codeHref(A, "main.go", 0), "/code-view/" + A + "?file=main.go");
  assert.equal(W.codeHref(A, "", 9), "/code-view/" + A, "a line needs a file");
});

test("the recent list keeps one entry per root and file, newest first, also from older pages' lists", () => {
  // as desktop.html and code-view.js kept it before: one entry per root, any order, and
  // whatever else other pages on this site wrote
  const legacy = [
    { id: A, name: "api", branch: "main", file: "main.go", line: 4, at: 300 },
    { id: B, name: "web", branch: "", file: "", line: 0, at: 200 },
    { id: "NOT-AN-ID", name: "x", at: 900 }, null, "text", 42,
    { id: A, name: "api", file: "/main.go/", line: 9, at: 100 }, // the same file, older
    { id: B, file: "x".repeat(5000), at: 50 },
    { id: A, name: "", file: "doc.md", line: "2", at: "250" },
    { id: C, name: "c", file: "", line: 5, at: 1e20 }, // a line without a file; a time no Date holds
  ];
  assert.deepEqual(W.cleanRecent(legacy), [
    { id: A, name: "api", branch: "main", file: "main.go", line: 4, at: 300 },
    { id: A, name: A, branch: "", file: "doc.md", line: 2, at: 250 },
    { id: B, name: "web", branch: "", file: "", line: 0, at: 200 },
    { id: C, name: "c", branch: "", file: "", line: 0, at: 0 },
  ]);
  assert.deepEqual(W.cleanRecent({ not: "a list" }), []);

  // Reopening a file moves it up with its new line, once; the root at no file adds nothing
  // once it has files; a root with no files yet keeps its root-only entry until it has one.
  let list = W.addRecent(legacy, { id: A, name: "api", branch: "main", file: "main.go", line: 10 }, 1000);
  assert.deepEqual(list.map((x) => [x.id, x.file, x.line, x.at]), [[A, "main.go", 10, 1000], [A, "doc.md", 2, 250], [B, "", 0, 200], [C, "", 0, 0]]);
  assert.deepEqual(W.addRecent(list, { id: A, name: "api", file: "" }, 1100), list);
  list = W.addRecent(list, { id: B, name: "web", file: "index.html" }, 1200);
  assert.deepEqual(list.map((x) => [x.id, x.file]), [[B, "index.html"], [A, "main.go"], [A, "doc.md"], [C, ""]]);
  assert.deepEqual(W.addRecent([], { id: C, name: "c" }, 5), [{ id: C, name: "c", branch: "", file: "", line: 0, at: 5 }]);
  assert.deepEqual(W.addRecent(list, { id: "bad", name: "x", file: "y" }, 9), list, "a bad id adds nothing");

  // Bounded: per root, and in all.
  const many = [];
  for (let i = 0; i < 40; i++) many.push({ id: A, name: "api", file: "f" + i + ".go", at: i + 1 });
  assert.deepEqual(W.cleanRecent(many).map((x) => x.file), ["f39.go", "f38.go", "f37.go", "f36.go", "f35.go"]);
  assert.equal(W.RECENT_PER_ROOT, 5);
  const wide = [], letters = "abcdefghijklmnopqrstuvwxyz234567";
  for (let i = 0; i < 64; i++) wide.push({ id: letters[i % 32].repeat(16), file: "f" + i, at: i + 1 });
  const kept = W.cleanRecent(wide);
  assert.equal(kept.length, W.RECENT_MAX);
  assert.equal(kept[0].file, "f63");
  assert.ok(kept.every((x, i) => i === 0 || kept[i - 1].at > x.at), "newest first");
});

test("the recent list reads and writes this browser's storage, and survives one that fails", () => {
  const store = new Map(), storage = { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => store.set(k, String(v)) };
  assert.deepEqual(W.readRecent(storage), []);
  store.set(W.RECENT_KEY, "not json");
  assert.deepEqual(W.readRecent(storage), []);
  W.rememberRecent(storage, { id: A, name: "api", branch: "main", file: "a.go", line: 2 }, 10);
  W.rememberRecent(storage, { id: A, name: "api", branch: "main", file: "b.go", line: 0 }, 20);
  W.rememberRecent(storage, { id: A, name: "api", branch: "main", file: "a.go", line: 7 }, 30);
  assert.deepEqual(JSON.parse(store.get(W.RECENT_KEY)).map((x) => [x.file, x.line, x.at]), [["a.go", 7, 30], ["b.go", 0, 20]]);
  assert.ok(!store.get(W.RECENT_KEY).includes("path"), "no paths are kept");
  const broken = { getItem() { throw new Error("denied"); }, setItem() { throw new Error("full"); } };
  assert.deepEqual(W.readRecent(broken), []);
  assert.doesNotThrow(() => W.rememberRecent(broken, { id: A, name: "api" }, 1));
  assert.deepEqual(W.readRecent(null), []);
});

test("Recent groups the listed worktrees' entries by worktree, as their sessions list them now", () => {
  const roots = new Map([
    [A, { id: A, name: "api-now", branch: "feat", git: true, detached: false, primary: true, path: "/src/api", owners: ["API work", "API tests"] }],
    [B, { id: B, name: "notes", branch: "", git: false, detached: false, primary: false, path: "/notes" }],
  ]);
  const groups = W.recentGroups([
    { id: A, name: "api-then", branch: "old", file: "a.go", line: 3, at: 50 },
    { id: Z, name: "gone", file: "z.go", at: 100 },
    { id: B, name: "notes", file: "", at: 40 },
    { id: A, name: "api-then", file: "b.go", at: 30 },
    { id: A, name: "api-then", file: "", at: 60 },
  ], roots);
  const root = (x, at) => ({ id: x.id, name: x.name, branch: x.branch, git: x.git, detached: x.detached, path: x.path, file: "", line: 0, at });
  const file = (x, f, line, at) => Object.assign(root(x, at), { file: f, line });
  assert.deepEqual(groups, [
    { root: Object.assign(root(roots.get(A), 0), { owners: ["API work", "API tests"] }),
      files: [file(roots.get(A), "a.go", 3, 50), file(roots.get(A), "b.go", 0, 30)] },
    { root: Object.assign(root(roots.get(B), 40), { owners: [] }), files: [] },
  ]);
  assert.deepEqual(W.recentGroups([{ id: Z, file: "z.go", at: 1 }], roots), []);
});

test("a worktree row shows its kind, name, branch and full path, and no id", () => {
  const doc = new Window({ origin: ORIGIN }).document;
  const row = (x, when) => W.rootRow(doc, doc.createElement("a"), x, when);

  const git = row({ id: A, name: "feat-x", branch: "feat/x", git: true, path: "/home/u/src/api/.worktrees/feat-x" });
  const icon = git.children[0];
  assert.equal(icon.localName, "svg");
  assert.equal(icon.getAttribute("role"), "img");
  assert.equal(icon.getAttribute("aria-label"), "Git worktree");
  assert.equal(icon.querySelector("title").textContent, "Git worktree", "named on hover too");
  assert.ok(icon.classList.contains("ricon") && icon.classList.contains("git"));
  assert.equal(git.querySelector(".cname").textContent, "feat-x");
  assert.equal(git.querySelector(".br").textContent, "feat/x");
  assert.equal(git.querySelector(".br").title, "Branch feat/x");
  assert.equal(git.querySelector(".cpath").textContent, "/home/u/src/api/.worktrees/feat-x", "the full path, as is");
  assert.equal(git.querySelector(".cpath").querySelectorAll("wbr").length, 5, "it may wrap after each slash");
  assert.equal(git.querySelector(".when"), null);
  assert.ok(!git.textContent.includes(A) && !/[{}]/.test(git.textContent));

  const det = row({ id: B, name: "pinned", branch: "1a2b3c4", git: true, detached: true, path: "/w/pinned" }, "2 min ago");
  assert.equal(det.children[0].getAttribute("aria-label"), "Git worktree, detached HEAD");
  assert.ok(det.children[0].classList.contains("detached"));
  assert.equal(det.querySelector(".br").textContent, "detached at 1a2b3c4");
  assert.equal(det.querySelector(".when").textContent, "Viewed 2 min ago", "a viewing time, not a commit's");

  const dir = row({ id: C, name: "notes", branch: "", git: false, detached: true, path: "" });
  assert.equal(dir.children[0].getAttribute("aria-label"), "Directory, not Git");
  assert.ok(dir.children[0].classList.contains("dir"));
  assert.equal(dir.querySelector(".br"), null);
  assert.equal(dir.querySelector(".cpath"), null, "no path, no path line");
  assert.equal(W.rootKind({ git: true }), "Git worktree");
  // The three kinds draw three different shapes.
  const shapes = [git, det, dir].map((a) => a.children[0].querySelector("path").getAttribute("d"));
  assert.equal(new Set(shapes).size, 3);
});

test("a branch named like its worktree folder shows once; other labels stay", () => {
  const doc = new Window({ origin: ORIGIN }).document;
  const row = (x) => W.rootRow(doc, doc.createElement("a"), x, "");
  const same = row({ id: A, name: "eval-state", branch: "eval-state", git: true, path: "/w/ai/eval-state", owners: ["ai-agent-observability"] });
  assert.equal(same.querySelector(".chead").textContent, "eval-state", "the name once, no branch label");
  assert.equal(same.querySelector(".br"), null);
  assert.equal(same.children[0].getAttribute("aria-label"), "Git worktree");
  assert.equal(same.querySelector(".cowner").textContent, "AoE session: ai-agent-observability");
  assert.equal(same.querySelector(".cpath").textContent, "/w/ai/eval-state");

  const other = row({ id: B, name: "ai", branch: "main", git: true, path: "/w/ai", owners: ["ai-agent-observability"] });
  assert.equal(other.querySelector(".br").textContent, "main", "a different branch is shown");
  assert.equal(row({ id: B, name: "Eval-State", branch: "eval-state", git: true }).querySelector(".br").textContent, "eval-state",
    "only an exact match is left out");
  assert.equal(row({ id: B, name: "1a2b3c4", branch: "1a2b3c4", git: true, detached: true }).querySelector(".br").textContent,
    "detached at 1a2b3c4", "a detached commit always says so");
  const dir = row({ id: C, name: "notes", branch: "", git: false, path: "/w/notes" });
  assert.equal(dir.children[0].getAttribute("aria-label"), "Directory, not Git");
  assert.equal(dir.querySelector(".cpath").textContent, "/w/notes");
  assert.equal(dir.querySelector(".cowner"), null, "no owners given, no owner line");
});

test("a Recent file row shows the file in its worktree, at its line", () => {
  const doc = new Window({ origin: ORIGIN }).document;
  const a = W.fileRow(doc, doc.createElement("a"), { id: A, name: "api", file: "pkg/sub/y.go", line: 7 }, "2 min ago");
  assert.equal(a.querySelector(".fdir").textContent, "pkg/sub/");
  assert.equal(a.querySelector(".fbase").textContent, "y.go");
  assert.equal(a.querySelector(".fline").textContent, ":7");
  assert.equal(a.querySelector(".when").textContent, "Viewed 2 min ago");
  assert.equal(a.querySelector(".when").title, "Last viewed in this browser 2 min ago");
  const top = W.fileRow(doc, doc.createElement("a"), { id: A, name: "api", file: "main.go", line: 0 }, "");
  assert.equal(top.textContent, "main.go");
  assert.equal(top.querySelector(".fdir"), null);
  assert.ok(!a.textContent.includes(A));
});

// ---- where the menu opens -----------------------------------------------------------------

test("File Workspaces opens under its control, left edges aligned when it fits", () => {
  const view = { width: 1440, height: 900, insets: {} };
  assert.deepEqual(W.placeMenu({ left: 300, bottom: 40 }, view, { maxWidth: 880 }), { left: 300, top: 46, width: 880, maxHeight: 846 });
  // Near the right edge it moves left until it fits.
  const right = W.placeMenu({ left: 1200, bottom: 40 }, view, { maxWidth: 880 });
  assert.deepEqual(right, { left: 552, top: 46, width: 880, maxHeight: 846 });
  // A control partly off the left edge: the menu stays in.
  assert.equal(W.placeMenu({ left: -20, bottom: 40 }, view, { maxWidth: 880 }).left, 8);
  // A window narrower than the menu: as wide as the window less its margins.
  assert.deepEqual(W.placeMenu({ left: 500, bottom: 40 }, { width: 700, height: 500 }, { maxWidth: 880 }), { left: 8, top: 46, width: 684, maxHeight: 446 });
});

test("on a phone it opens under the Menu button, inside the safe areas, as it turns", () => {
  // portrait: a notch at the top and a home bar at the bottom
  const portrait = { width: 390, height: 844, insets: { top: 47, right: 0, bottom: 34, left: 0 } };
  assert.deepEqual(W.placeMenu({ left: 300, bottom: 84 }, portrait, { maxWidth: 880 }), { left: 8, top: 90, width: 374, maxHeight: 712 });
  // landscape: the notch on a side
  const landscape = { width: 844, height: 390, insets: { top: 0, right: 47, bottom: 21, left: 47 } };
  assert.deepEqual(W.placeMenu({ left: 700, bottom: 44 }, landscape, { maxWidth: 880 }), { left: 55, top: 50, width: 734, maxHeight: 311 });
  // never above the top inset, never a negative height
  assert.equal(W.placeMenu({ left: 0, bottom: 0 }, portrait).top, 55);
  assert.equal(W.placeMenu({ left: 0, bottom: 2000 }, portrait).maxHeight, 0);
});

test("the menu never reaches past the viewport, so nothing scrolls sideways", () => {
  for (let width = 240; width <= 2560; width += 37) {
    for (const inset of [0, 20, 47]) {
      for (const left of [-50, 0, width / 3, width - 40, width + 10]) {
        const p = W.placeMenu({ left, bottom: 44 }, { width, height: 800, insets: { left: inset, right: inset } }, { maxWidth: 880 });
        assert.ok(p.left >= 8 + inset, JSON.stringify([width, inset, left, p]));
        assert.ok(p.left + p.width <= width - 8 - inset, JSON.stringify([width, inset, left, p]));
        assert.ok(p.width <= 880 && p.width > 0);
      }
    }
  }
});

// ---- the File Workspaces menu -------------------------------------------------------------

// The code view's root lists for the fixture's sessions: Git worktrees on a branch, one with a
// detached HEAD, a directory without Git, and one worktree in two sessions.
const FEAT_X = { id: "aaaaaaaaaaaaaaaa", name: "feat-x", branch: "feat/x", git: true, primary: true, path: "/home/u/src/api/.worktrees/feat-x" };
const ROOTS = {
  a1a1a1a1a1a1a1a1: { roots: [FEAT_X, { id: "cccccccccccccccc", name: "shared", branch: "main", git: true, path: "/home/u/src/shared" }] },
  a2a2a2a2a2a2a2a2: { roots: [FEAT_X] },
  e8e8e8e8e8e8e8e8: { roots: [{ id: "eeeeeeeeeeeeeeee", name: "api", branch: "multi", git: true, primary: true, path: "/home/u/.agent-of-empires/workspaces/multi/api" },
    { id: "ffffffffffffffff", name: "web", branch: "1a2b3c4", git: true, detached: true, path: "/home/u/.agent-of-empires/workspaces/multi/web" }] },
  d7d7d7d7d7d7d7d7: { roots: [{ id: "dddddddddddddddd", name: "d7", primary: true, path: "/home/u/.agent-of-empires/scratch/d7" }] },
  b5b5b5b5b5b5b5b5: { roots: [], note: "The session's directory no longer exists." },
};

// This browser's recent code, as pages before this one kept it too: one entry per root, with
// the name and branch the root had then.
const RECENT = [
  { id: "cccccccccccccccc", name: "shared-then", branch: "old", file: "x.go", line: 3, at: NOW - 60000 },
  { id: "zzzzzzzzzzzzzzzz", name: "gone", branch: "", file: "old.go", line: 1, at: NOW - 120000 },
  { id: "ffffffffffffffff", name: "web", branch: "multi", file: "", line: 0, at: NOW - 180000 },
  { id: "cccccccccccccccc", name: "shared", branch: "main", file: "pkg/y.go", line: 0, at: NOW - 240000 },
  { id: "cccccccccccccccc", name: "shared", branch: "main", file: "", line: 0, at: NOW - 30000 }, // the root, which has files
  { id: "dddddddddddddddd", name: "d7", branch: "", file: "notes.md", line: 12, at: NOW - 300000 },
];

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
  // The page's rows (desktop.html, codeItem): a root, or in Recent a file in one.
  const item = (x) => {
    const a = doc.createElement("a"), when = x.at ? (NOW - x.at) / 60000 + " min ago" : "";
    a.className = "codeitem";
    a.href = W.codeHref(x.id, x.file, x.line);
    a.setAttribute("data-root", x.id);
    if (x.file) a.setAttribute("data-file", x.file);
    return x.file ? W.fileRow(doc, a, x, when) : W.rootRow(doc, a, x, when);
  };
  const menu = W.createWorkspaceMenu({ doc, container: box, getJSON, item, recent: () => opts.recent || RECENT,
    now: () => now, current: () => opts.current || "a1a1a1a1a1a1a1a1" });
  return { win, doc, box, menu, calls, set env(v) { env = v; }, get env() { return env; }, set now(v) { now = v; },
    set fail(f) { fail = f; } };
}
const details = (box, id) => box.querySelector('details[data-session="' + id + '"]');
const headers = (box) => box.querySelectorAll("h3.cgroup").map((h) => h.textContent);
// Recent as shown: per worktree, its root and the files under it.
const recentShape = (box) => box.children[0].hidden ? [] : box.children[0].querySelectorAll("div.rgroup").map((g) =>
  [g.children[0].getAttribute("data-root"), g.querySelectorAll("div.rfiles a").map((a) => a.getAttribute("data-file"))]);
const recentRoots = (box) => recentShape(box).map((g) => g[0]);
const kindOf = (a) => a.querySelector("svg").getAttribute("aria-label");

test("the menu lists the groups, opens the current session and keeps Recent to listed worktrees", async () => {
  const m = menuEnv();
  await m.menu.open();
  await tick(5);
  assert.deepEqual(headers(m.box), ["Ungrouped", "work", "work / api", "work / web", "personal", "app"]);
  assert.equal(m.box.querySelectorAll("details").length, 9);
  const cur = details(m.box, "a1a1a1a1a1a1a1a1");
  assert.equal(cur.open, true);
  assert.ok(cur.classList.contains("cur"));
  assert.doesNotMatch(cur.textContent, /Loading worktrees/, "the current session's worktrees are in");
  const rows = cur.querySelectorAll("a");
  assert.deepEqual(rows.map((a) => a.querySelector(".cname").textContent), ["feat-x", "shared"]);
  assert.deepEqual(rows.map((a) => a.querySelector(".cpath").textContent), ["/home/u/src/api/.worktrees/feat-x", "/home/u/src/shared"]);
  assert.deepEqual(rows.map((a) => a.getAttribute("href")), ["/code-view/aaaaaaaaaaaaaaaa", "/code-view/cccccccccccccccc"]);
  assert.equal(details(m.box, "a2a2a2a2a2a2a2a2").open, false);
  // Every listed session's worktrees are read once; nothing else is fetched.
  assert.equal(m.calls[0], W.SESSIONS_URL);
  assert.equal(m.calls[1], "/desk-api/code-view/sessions/a1a1a1a1a1a1a1a1");
  assert.equal(m.calls.length, 10);
  assert.ok(m.calls.every((u) => u === W.SESSIONS_URL || u.startsWith("/desk-api/code-view/sessions/")));
  // Recent comes first, by worktree, the one viewed last first, each worktree once with its
  // files under it: only worktrees the listed sessions have (not the old one), no root-only
  // row for a worktree with files, and a root-only row for one viewed at no file yet.
  assert.equal(m.box.children[0].querySelector("h3").textContent, "Recent");
  assert.deepEqual(recentShape(m.box), [
    ["cccccccccccccccc", ["x.go", "pkg/y.go"]],
    ["ffffffffffffffff", []],
    ["dddddddddddddddd", ["notes.md"]],
  ]);
  // A worktree shows as its session lists it now, not as the stored entry had it.
  const shared = m.box.children[0].querySelector("div.rgroup").children[0];
  assert.equal(shared.querySelector(".cname").textContent, "shared");
  assert.equal(shared.querySelector(".br").textContent, "main");
  assert.equal(shared.querySelector(".cpath").textContent, "/home/u/src/shared");
  assert.equal(kindOf(shared), "Git worktree");
  const groups = m.box.children[0].querySelectorAll("div.rgroup");
  assert.equal(groups[0].getAttribute("role"), "group");
  assert.equal(groups[0].getAttribute("aria-label"), "Recent in shared");
  assert.equal(kindOf(groups[1].children[0]), "Git worktree, detached HEAD");
  assert.equal(groups[1].children[0].querySelector(".br").textContent, "detached at 1a2b3c4");
  assert.equal(groups[1].children[0].querySelector(".when").textContent, "Viewed 3 min ago", "opened at no file: when");
  assert.equal(kindOf(groups[2].children[0]), "Directory, not Git");
  const file = groups[0].querySelector("div.rfiles a");
  assert.equal(file.getAttribute("href"), "/code-view/cccccccccccccccc?file=x.go&line=3");
  assert.equal(file.textContent, "x.go:3Viewed 1 min ago");
  assert.equal(file.querySelector(".when").title, "Last viewed in this browser 1 min ago");
  // Ids are in the links only: no row shows one.
  for (const id of ["aaaaaaaaaaaaaaaa", "cccccccccccccccc", "dddddddddddddddd", "ffffffffffffffff"]) assert.ok(!m.box.textContent.includes(id), id);
  assert.doesNotMatch(m.box.textContent, /[{}]/);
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
  assert.deepEqual(recentRoots(m.box), ["cccccccccccccccc", "dddddddddddddddd"]);
});

// Each Recent worktree says which listed AoE sessions it belongs to, from the session list and
// root lists read now: two checkouts of one session both name it, a checkout two sessions
// share names both, once each, and a rename or a session leaving the hour shows on the next read.
test("Recent names the AoE sessions each worktree belongs to, as listed now", async () => {
  const recent = [
    { id: "aaaaaaaaaaaaaaaa", name: "feat-x", file: "main.go", line: 4, at: NOW - 60000 },
    { id: "eeeeeeeeeeeeeeee", name: "api", file: "", at: NOW - 120000 }, // no file yet
    { id: "ffffffffffffffff", name: "web", file: "app.js", at: NOW - 180000 },
    { id: "cccccccccccccccc", name: "stale name", file: "x.go", at: NOW - 240000 },
  ];
  const m = menuEnv({ recent });
  await m.menu.open();
  await tick(5);
  const owners = () => m.box.children[0].querySelectorAll("div.rgroup").map((g) => {
    const o = g.children[0].querySelector(".cowner");
    return [g.children[0].getAttribute("data-root"), o ? o.textContent : null];
  });
  assert.deepEqual(owners(), [
    ["aaaaaaaaaaaaaaaa", "AoE sessions: API refactor, API tests"], // one checkout, two sessions
    ["eeeeeeeeeeeeeeee", "AoE session: Multi"], // two checkouts of one session
    ["ffffffffffffffff", "AoE session: Multi"],
    ["cccccccccccccccc", "AoE session: API refactor"],
  ]);
  const shared = m.box.children[0].querySelector("div.rgroup").children[0];
  assert.deepEqual(shared.querySelectorAll(".oname").map((e) => e.textContent), ["API refactor", "API tests"]);
  assert.equal(m.box.children[0].querySelectorAll("div.rfiles .cowner").length, 0, "once per group, on its heading");
  assert.equal(details(m.box, "a1a1a1a1a1a1a1a1").querySelector(".cowner"), null, "not under the sessions themselves");
  assert.ok(!/a1a1a1a1a1a1a1a1|a2a2a2a2a2a2a2a2|e8e8e8e8e8e8e8e8/.test(m.box.textContent), "titles, not ids");

  const env = fixture();
  env.sessions.find((s) => s && s.id === "a2a2a2a2a2a2a2a2").title = "API tests, renamed";
  env.sessions.find((s) => s && s.id === "e8e8e8e8e8e8e8e8").status = "Idle"; // last active Dec 9: out of the hour
  m.env = env;
  await m.menu.refresh();
  await tick(5);
  assert.deepEqual(owners(), [
    ["aaaaaaaaaaaaaaaa", "AoE sessions: API refactor, API tests, renamed"],
    ["cccccccccccccccc", "AoE session: API refactor"],
  ]);
});

test("a refresh follows aoe's list and keeps open sessions open", async () => {
  const m = menuEnv();
  await m.menu.open();
  await tick(5);
  const cur = details(m.box, "a1a1a1a1a1a1a1a1"), web = details(m.box, "b5b5b5b5b5b5b5b5");
  const opened = m.calls.length;
  web.open = true;
  web.dispatchEvent(makeEvent("toggle", { bubbles: false }));
  await tick(5);
  assert.deepEqual(m.calls.slice(opened), ["/desk-api/code-view/sessions/b5b5b5b5b5b5b5b5"], "opening a session rereads it");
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

test("browser access includes old idle sessions in AoE order and excludes archived or trashed sessions", () => {
  const env = fixture();
  const names = () => W.menuGroups(env, NOW, true).groups.flatMap(g => g.sections.flatMap(sec => sec.sessions.map(s => s.title)));
  const old = env.sessions.find(s => s && s.title === "Old idle");
  assert.ok(names().indexOf(old.title) >= 0 && names().indexOf(old.title) < names().indexOf("API refactor"));
  for (const key of ["archived_at", "trashed_at"]) {
    old[key] = new Date(NOW).toISOString();
    assert.ok(!names().includes(old.title));
    delete old[key];
  }
});
