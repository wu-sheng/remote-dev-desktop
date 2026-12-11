// The File Workspaces menu's worktree reads: one scheduler, at most four in flight across
// close and reopen, one per session, results shown only in the generation that asked, and the
// rows and focus kept through a reread. Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const W = require("../desktop-workspaces.js");

// A small DOM: what createWorkspaceMenu uses. Removing an element that holds the focus moves
// the focus to the body, as browsers do.
class Elem {
  constructor(doc, tag) {
    this.doc = doc; this.tagName = tag.toUpperCase(); this.childNodes = []; this.parentNode = null;
    this.className = ""; this.title = ""; this.hidden = false; this.scrollTop = 0; this.attrs = new Map();
    this.listeners = new Map(); this.text = ""; this._open = false;
    const self = this;
    this.classList = { toggle(name, on) {
      const set = new Set(self.className.split(" ").filter(Boolean));
      if (on) set.add(name); else set.delete(name);
      self.className = [...set].join(" ");
    } };
  }
  get isConnected() { for (let e = this; e; e = e.parentNode) if (e === this.doc.body) return true; return false; }
  get textContent() { return this.text + this.childNodes.map((c) => c.textContent).join(""); }
  set textContent(t) { this.replaceChildren(); this.text = String(t); }
  get open() { return this._open; }
  set open(v) {
    v = !!v;
    if (v === this._open) return;
    this._open = v;
    queueMicrotask(() => (this.listeners.get("toggle") || []).forEach((f) => f({ target: this })));
  }
  contains(x) { for (let e = x; e; e = e.parentNode) if (e === this) return true; return false; }
  detach() {
    if (!this.parentNode) return;
    const p = this.parentNode;
    p.childNodes.splice(p.childNodes.indexOf(this), 1);
    this.parentNode = null;
    if (this.contains(this.doc.activeElement)) this.doc.activeElement = this.doc.body;
  }
  appendChild(c) { c.detach(); this.childNodes.push(c); c.parentNode = this; return c; }
  replaceChildren(...cs) { this.childNodes.slice().forEach((c) => c.detach()); this.text = ""; cs.forEach((c) => this.appendChild(c)); }
  setAttribute(k, v) { this.attrs.set(k, String(v)); }
  getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
  addEventListener(type, f) { if (!this.listeners.has(type)) this.listeners.set(type, []); this.listeners.get(type).push(f); }
  focus() { if (this.isConnected) this.doc.activeElement = this; }
  find(pred) {
    for (const c of this.childNodes) { if (pred(c)) return c; const d = c.find(pred); if (d) return d; }
    return null;
  }
}
function makeDoc() {
  const doc = { createElement: (tag) => new Elem(doc, tag) };
  doc.body = new Elem(doc, "body");
  doc.activeElement = doc.body;
  return doc;
}

const rid = (c) => c.repeat(16); // a root id
const flush = () => new Promise((r) => setImmediate(r));

// A menu over ten running sessions, s0 to s9, with s0 current; every worktree read waits for
// the test to answer it.
function setup() {
  const doc = makeDoc(), box = doc.createElement("div");
  doc.body.appendChild(box);
  const sessions = [];
  for (let i = 0; i < 10; i++) sessions.push({ id: "s" + i, title: "S" + i, status: "Running", project_path: "/p/r" + i });
  const t = { doc, box, reads: [], active: 0, max: 0, perSession: new Map(), overlap: false };
  t.getJSON = (url) => {
    if (url === W.SESSIONS_URL) return Promise.resolve({ sessions });
    const id = decodeURIComponent(url.split("/").pop());
    t.active++; t.max = Math.max(t.max, t.active);
    const n = (t.perSession.get(id) || 0) + 1;
    t.perSession.set(id, n);
    if (n > 1) t.overlap = true;
    let answer;
    const p = new Promise((resolve, reject) => { answer = { resolve, reject }; });
    const read = { id, settled: false };
    read.resolve = (j) => { settle(); answer.resolve(j); };
    read.reject = (e) => { settle(); answer.reject(e); };
    function settle() {
      assert.ok(!read.settled, "a read is answered once");
      read.settled = true; t.active--; t.perSession.set(id, t.perSession.get(id) - 1);
    }
    t.reads.push(read);
    return p;
  };
  t.item = (x) => {
    const a = doc.createElement("a");
    a.setAttribute("href", "/code-view/" + x.id);
    a.textContent = x.name;
    return a;
  };
  t.recentList = [];
  t.menu = W.createWorkspaceMenu({
    doc, container: box, getJSON: t.getJSON, item: t.item, recent: () => t.recentList,
    now: () => Date.now(), current: () => "s0",
  });
  t.pending = () => t.reads.filter((r) => !r.settled);
  t.pendingFor = (id) => t.pending().filter((r) => r.id === id);
  t.body = (id) => box.find((e) => e.getAttribute("data-session") === id).childNodes[1];
  t.link = (id) => box.find((e) => e.tagName === "A" && e.getAttribute("href") === "/code-view/" + id);
  return t;
}
const rootsOf = (...cs) => ({ roots: cs.map((c) => ({ id: rid(c), name: "wt-" + c, branch: "b-" + c })) });

test("at most four worktree reads, one per session, the opened session first", async () => {
  const t = setup();
  t.menu.open();
  await flush();
  assert.equal(t.pending().length, 4);
  assert.equal(t.reads[0].id, "s0");
  while (t.pending().length) { t.pending()[0].resolve(rootsOf("a")); await flush(); }
  assert.equal(t.reads.length, 10, "each listed session read once");
  assert.ok(t.max <= 4, "max in flight " + t.max);
  assert.ok(!t.overlap);
});

test("rereads from refresh() wait for a free slot and are not doubled", async () => {
  const t = setup();
  t.menu.open();
  await flush();
  t.pendingFor("s0")[0].resolve(rootsOf("a"));
  await flush(); // s0 is shown, s1 to s4 are in flight
  assert.equal(t.pending().length, 4);
  t.menu.refresh();
  t.menu.refresh();
  await flush();
  assert.equal(t.pending().length, 4, "the reread of s0 waits");
  assert.equal(t.pendingFor("s0").length, 0);
  while (t.pending().length) { t.pending()[0].resolve(rootsOf("a")); await flush(); }
  assert.equal(t.reads.filter((r) => r.id === "s0").length, 2, "s0 read, then reread once");
  assert.ok(t.max <= 4, "max in flight " + t.max);
  assert.ok(!t.overlap);
});

test("close and reopen: old reads still count, and only the new generation's results show", async () => {
  const t = setup();
  t.menu.open();
  await flush();
  const old = t.pending();
  assert.equal(old.length, 4);
  t.menu.close();
  t.menu.open();
  await flush();
  assert.equal(t.pending().length, 4, "the reopened menu waits for the closed one's reads");
  assert.match(t.body("s0").textContent, /Loading worktrees/);

  old.find((r) => r.id === "s0").resolve(rootsOf("x"));
  await flush();
  assert.equal(t.link(rid("x")), null, "a closed generation's result does not show");
  assert.match(t.body("s0").textContent, /Loading worktrees/);
  assert.equal(t.pendingFor("s0").length, 1, "the reopened menu reads s0 itself");
  assert.equal(t.pending().length, 4);

  old.forEach((r) => { if (!r.settled) r.reject(new Error("closed")); });
  await flush();
  assert.equal(t.pending().length, 4, "freed slots are used, and no more");
  t.pendingFor("s0")[0].resolve(rootsOf("y"));
  await flush();
  assert.ok(t.link(rid("y")), "the reopened menu shows its own result");
  while (t.pending().length) { t.pending()[0].resolve(rootsOf("a")); await flush(); }
  assert.equal(t.active, 0);
  assert.ok(t.max <= 4, "max in flight " + t.max);
  assert.ok(!t.overlap);

  // Closed with nothing reopened: late results do nothing and nothing new starts.
  t.menu.refresh();
  await flush();
  const before = t.reads.length;
  t.menu.close();
  t.pending().forEach((r) => r.resolve(rootsOf("z")));
  await flush();
  assert.equal(t.reads.length, before);
  assert.equal(t.link(rid("z")), null);
});

test("a reread keeps the rows and the focus on them", async () => {
  const t = setup();
  t.menu.open();
  await flush();
  t.pendingFor("s0")[0].resolve(rootsOf("a", "b"));
  await flush();
  while (t.pending().length) { t.pending()[0].resolve(rootsOf("c")); await flush(); }
  const a = t.link(rid("a"));
  a.focus();

  t.menu.refresh(); // nothing changed
  await flush();
  t.pendingFor("s0")[0].resolve(rootsOf("a", "b"));
  await flush();
  assert.equal(t.link(rid("a")), a, "the same row");
  assert.equal(t.doc.activeElement, a, "the focus stays");

  t.menu.refresh(); // a worktree added
  await flush();
  t.pendingFor("s0")[0].resolve(rootsOf("d", "a", "b"));
  await flush();
  assert.ok(t.link(rid("d")));
  assert.equal(t.link(rid("a")), a, "the same row after a change");
  assert.equal(t.doc.activeElement, a, "the focus stays after a change");

  t.menu.refresh(); // a failed reread keeps what is shown
  await flush();
  t.pendingFor("s0")[0].reject(new Error("down"));
  await flush();
  assert.equal(t.link(rid("a")), a);
  assert.equal(t.doc.activeElement, a);
});

test("the focus stays on a Recent row as the list is redrawn", async () => {
  const t = setup();
  t.recentList = [{ id: rid("a"), name: "wt-a", branch: "", file: "x.go", line: 3, at: 2 },
    { id: rid("a"), name: "wt-a", branch: "", file: "y.go", line: 0, at: 1 }];
  t.menu.open();
  await flush();
  t.pendingFor("s0")[0].resolve(rootsOf("a"));
  await flush();
  const recent = t.box.childNodes[0];
  assert.equal(recent.hidden, false);
  const group = recent.childNodes[1], files = group.childNodes[1];
  assert.equal(group.childNodes[0].tagName, "A", "the worktree, once");
  assert.equal(files.childNodes.length, 2, "and its two files");
  files.childNodes[1].focus();
  t.menu.showRecent();
  const now = t.doc.activeElement;
  assert.ok(recent.contains(now) && now.tagName === "A");
  assert.equal(now.parentNode.childNodes.indexOf(now), 1, "the same file's row");
  recent.childNodes[1].childNodes[0].focus(); // the worktree's row, as drawn now
  t.menu.showRecent();
  assert.equal(t.doc.activeElement, recent.childNodes[1].childNodes[0], "the worktree's row");
});

// The current session opens to "Loading worktrees…" and that resolves to its worktrees, also
// when the 30-second reread comes while the read is out; a session with none on record, or
// whose read fails, says so instead.
test("Loading worktrees resolves", async () => {
  const t = setup();
  t.menu.open();
  await flush();
  assert.match(t.body("s0").textContent, /Loading worktrees/);
  t.menu.refresh();
  await flush();
  assert.match(t.body("s0").textContent, /Loading worktrees/);
  assert.equal(t.pendingFor("s0").length, 1, "read once");
  t.pendingFor("s0")[0].resolve({ roots: [{ id: rid("a"), name: "wt-a", branch: "main", git: true, primary: true, path: "/p/r0" }] });
  await flush();
  assert.doesNotMatch(t.body("s0").textContent, /Loading/);
  assert.ok(t.link(rid("a")));

  const open = (id) => { t.box.find((e) => e.getAttribute("data-session") === id).open = true; };
  open("s1");
  open("s2");
  await flush();
  t.pendingFor("s1")[0].reject(Object.assign(new Error("HTTP 404"), { status: 404 }));
  t.pendingFor("s2")[0].reject(Object.assign(new Error("HTTP 502"), { status: 502 }));
  await flush();
  assert.match(t.body("s1").textContent, /no worktrees on record/);
  assert.match(t.body("s2").textContent, /Could not load worktrees/);
  while (t.pending().length) { t.pending()[0].resolve(rootsOf("c")); await flush(); }
  for (const id of ["s0", "s1", "s2"]) assert.doesNotMatch(t.body(id).textContent, /Loading/, id);
});

// The checkouts a session works in change as it works: closing and reopening its row reads its
// worktrees again, showing the old rows until the new answer replaces them.
test("reopening a session rereads its worktrees", async () => {
  const t = setup();
  t.menu.open();
  await flush();
  t.pendingFor("s0")[0].resolve(rootsOf("a"));
  await flush();
  while (t.pending().length) { t.pending()[0].resolve(rootsOf("c")); await flush(); }
  const d = t.box.find((e) => e.getAttribute("data-session") === "s0");
  d.open = false;
  await flush();
  d.open = true;
  await flush();
  assert.equal(t.pendingFor("s0").length, 1, "reopened, s0 is read again");
  assert.ok(t.link(rid("a")), "the rows shown stay until the answer");
  assert.doesNotMatch(t.body("s0").textContent, /Loading/);
  t.pendingFor("s0")[0].resolve(rootsOf("b", "a"));
  await flush();
  assert.ok(t.link(rid("b")), "the new worktree shows");
  assert.equal(t.reads.filter((r) => r.id === "s0").length, 2);
});
