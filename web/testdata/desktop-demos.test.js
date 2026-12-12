// Tests of the desktop's Published Sites menu (../desktop-demos.js): how demos are grouped by
// project, AoE session and worktree, the menu's loading, empty, offline and error states, that it
// reads the list on every open, the demo links, and Unpublish: its confirmation, the DELETE it
// sends (with the desktop's CSRF header) and what it says after. Everything runs on fixtures and
// a fake DOM: nothing is fetched. Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const D = require("../desktop-demos.js");
const W = require("../desktop-workspaces.js");
const { Window, makeEvent, tick } = require("./fakedom.js");

const MAIN = "/home/u/src/monitor", INSTALL = "/home/u/wt/monitor-install";
function demo(o) {
  return Object.assign({ id: "aa1", name: "dashboard", url: "https://remotedev.ws/demo/dashboard/aa1", status: "running", port: 3000,
    session: "0123456789abcdef", session_title: "AI agent monitoring", group: "tetrate/ai", session_state: "live",
    root: MAIN, project: "monitor", worktree: "monitor", branch: "main", git: true }, o);
}
// The list as the server orders it: by project, session, worktree.
function fixture() {
  return [
    demo({}),
    demo({ id: "bb2", name: "install", url: "https://remotedev.ws/demo/install/bb2", status: "offline", port: 3001,
      root: INSTALL, worktree: "monitor-install", branch: "installation" }),
    demo({ id: "cc3", name: "old", url: "https://remotedev.ws/demo/old/cc3", session: "aaaaaaaaaaaaaaaa", session_title: "Old work",
      group: "", session_state: "archived", port: 4001 }),
    demo({ id: "dd4", name: "notes", url: "https://remotedev.ws/demo/notes/dd4", session: "bbbbbbbbbbbbbbbb", session_title: "Scratch",
      group: "", root: "/home/u/scratch", project: "scratch", worktree: "scratch", branch: "", git: false, port: 5000 }),
  ];
}

// Elements are compared by identity and named by scalars only (see fakedom.js).
function is(actual, expected, msg) { assert.ok(actual === expected, msg || "not the expected element"); }

// The menu in a fake page; every request waits for the test to answer it.
function setup() {
  const win = new Window({ path: "/desktop" }), doc = win.document, box = doc.createElement("div");
  box.setAttribute("tabindex", "-1");
  doc.body.appendChild(box);
  const t = { win, doc, box, reqs: [], signedOut: 0, closed: 0 };
  t.panel = D.createDemoPanel({
    doc, container: box, rootIcon: W.rootIcon,
    fetch: (url, init) => new Promise((resolve, reject) => { t.reqs.push({ url, init: init || {}, resolve, reject }); }),
    signedOut: () => { t.signedOut++; }, onClose: () => { t.closed++; },
  });
  // Answers the oldest open request with a status and a JSON body.
  t.answer = async (status, body) => {
    const r = t.reqs.shift();
    assert.ok(r, "a request is waiting");
    r.resolve({ status, ok: status >= 200 && status < 300, json: () => body === undefined ? Promise.reject(new Error("no body")) : Promise.resolve(body) });
    await tick(6);
    return r;
  };
  t.down = async () => { const r = t.reqs.shift(); r.reject(new TypeError("Failed to fetch")); await tick(6); return r; };
  t.q = (sel) => box.querySelector(sel);
  t.qa = (sel) => box.querySelectorAll(sel);
  t.text = (sel) => t.q(sel).textContent;
  t.row = (id) => box.querySelector(`[data-demo="${id}"]`);
  t.state = () => (t.q(".dstate").hidden ? "list" : t.text(".dmsg"));
  return t;
}

// ---- grouping and links --------------------------------------------------------------------

test("demos group by project, then AoE session, then worktree, in the server's order", () => {
  const g = D.groupDemos(fixture().concat([{ name: "no id" }, null, demo({ id: "" })]));
  assert.deepEqual(g.map((p) => p.name), ["monitor", "scratch"]);
  const mon = g[0];
  assert.deepEqual(mon.sessions.map((s) => [s.title, s.group, s.state]), [["AI agent monitoring", "tetrate/ai", "live"], ["Old work", "", "archived"]]);
  // One session working in two worktrees of the repository: both, each with its branch.
  assert.deepEqual(mon.sessions[0].worktrees.map((w) => [w.name, w.path, w.branch, w.git, w.demos.map((d) => d.id)]),
    [["monitor", MAIN, "main", true, ["aa1"]], ["monitor-install", INSTALL, "installation", true, ["bb2"]]]);
  assert.deepEqual(g[1].sessions[0].worktrees.map((w) => [w.name, w.git, w.branch]), [["scratch", false, ""]]);
  // What the gateway alone knows: the session's name as published, the root's folder.
  const bare = D.groupDemos([{ id: "x1", session: "s", root: "/a/b" }, { id: "x2", session_state: "gone", session: "t", session_title: "T" }]);
  assert.deepEqual(bare.map((p) => p.name), ["Other"]);
  assert.deepEqual(bare[0].sessions.map((s) => [s.title, s.state]), [["s", "live"], ["T", "gone"]]);
  assert.deepEqual(D.groupDemos(undefined), []);
});

test("only https links are shown as links", () => {
  assert.equal(D.safeURL("https://remotedev.ws/demo/a/b"), "https://remotedev.ws/demo/a/b");
  for (const bad of ["javascript:alert(1)", "http://remotedev.ws/demo/a/b", "data:text/html,x", "/demo/a/b", "", null, 3]) {
    assert.equal(D.safeURL(bad), "", String(bad));
  }
  assert.equal(D.DEMOS_URL, "/desk-api/demos");
  assert.equal(D.CSRF_HEADER, "X-Desk-Request");
});

// ---- the menu ------------------------------------------------------------------------------

test("each open reads the list: loading, then the demos by project, session and worktree", async () => {
  const t = setup();
  t.panel.open();
  assert.equal(t.panel.isOpen(), true);
  assert.equal(t.reqs.length, 1);
  assert.equal(t.reqs[0].url, "/desk-api/demos");
  assert.equal(t.reqs[0].init.credentials, "same-origin");
  assert.equal(t.reqs[0].init.cache, "no-store");
  assert.equal(t.reqs[0].init.method, undefined, "a GET");
  assert.equal(t.state(), "Reading the published sites…");
  assert.equal(t.q(".dhdr button").disabled, true, "Refresh waits for the read");
  assert.equal(t.q("h2").id, "demoTitle");
  assert.equal(t.text(".dnote"), "Sites open in a new tab. Sign in to the desktop first, then to the app if required.");
  assert.doesNotMatch(t.text(".dnote"), /demo_publish/, "the agents' tool is named in the empty state only");
  // The header: title, counts, then Refresh and Close together; the status line after them.
  const head = t.q(".dhdr");
  assert.deepEqual(head.children.map((c) => c.className || c.localName), ["h2", "dcount", "dstatus", "dhbtns"]);
  assert.deepEqual(t.q(".dhbtns").children.map((b) => b.textContent), ["Refresh", "Close"]);
  await t.answer(200, { demos: fixture() });
  assert.equal(t.state(), "list");
  assert.equal(t.text(".dcount"), "4 sites · 3 running");
  assert.deepEqual(t.qa(".dproj h3").map((h) => h.textContent), ["monitor", "scratch"]);
  assert.deepEqual(t.qa(".dsess h4").map((h) => h.textContent), ["AI agent monitoring" + "tetrate/ai", "Old work" + "archived", "Scratch"]);
  const wts = t.qa(".dwt");
  assert.deepEqual(wts.map((w) => w.querySelector(".cname").textContent), ["monitor", "monitor-install", "monitor", "scratch"]);
  assert.deepEqual(wts.map((w) => (w.querySelector(".br") || { textContent: "" }).textContent), ["main", "installation", "main", ""]);
  assert.equal(wts[1].querySelector(".cpath").textContent, INSTALL);
  assert.deepEqual(wts.map((w) => w.querySelector("svg").getAttribute("aria-label")),
    ["Git worktree", "Git worktree", "Git worktree", "Directory, not Git"]);
  // Each demo opens its own origin in a new tab, never in this page.
  const link = t.row("aa1").querySelector("a.dlink");
  assert.equal(link.getAttribute("href"), "https://remotedev.ws/demo/dashboard/aa1");
  assert.equal(link.getAttribute("target"), "_blank");
  assert.equal(link.getAttribute("rel"), "noopener noreferrer");
  // The address, with its id, is the link's title, not text beside it.
  assert.equal(link.textContent, "dashboard↗");
  assert.equal(link.getAttribute("title"), "Open dashboard in a new tab: https://remotedev.ws/demo/dashboard/aa1");
  assert.doesNotMatch(t.row("aa1").textContent, /remotedev\.ws|aa1/);
  assert.equal(t.row("aa1").querySelector(".dmeta").textContent, "Runningapp on 127.0.0.1:3000");
  assert.equal(t.row("aa1").querySelector(".dstat").textContent, "Running");
  assert.equal(t.row("bb2").querySelector(".dstat").textContent, "App not answering");
  assert.equal(t.row("bb2").querySelector(".dport").textContent, "app on 127.0.0.1:3001");

  // Closed and opened again: read again, with the last list on show meanwhile.
  t.panel.close();
  assert.equal(t.panel.isOpen(), false);
  t.panel.open();
  assert.equal(t.reqs.length, 1, "read again on open");
  assert.equal(t.state(), "list");
  assert.equal(t.text(".dstatus"), "Updating…");
  await t.answer(200, { demos: fixture().slice(0, 1) });
  assert.equal(t.text(".dcount"), "1 site · 1 running");
  assert.equal(t.qa(".demo").length, 1);
  assert.equal(t.text(".dstatus"), "");
  // Refresh reads too; Close asks the page to close the menu.
  t.q(".dhbtns button").click();
  assert.equal(t.reqs.length, 1);
  await t.answer(200, { demos: [] });
  t.qa(".dhbtns button")[1].click();
  assert.equal(t.closed, 1);
});

test("a demo without a usable link is listed, not linked", async () => {
  const t = setup();
  t.panel.open();
  await t.answer(200, { demos: [demo({ url: "javascript:alert(1)", status: "unknown", port: 0 })] });
  const row = t.row("aa1");
  assert.equal(row.querySelector("a"), null);
  assert.equal(row.querySelector(".dname").textContent, "dashboard");
  assert.equal(row.querySelector(".dnolink").textContent, "No usable link from the gateway");
  assert.equal(row.querySelector(".dstat").textContent, "Status unknown");
  assert.equal(row.querySelector(".dport"), null);
});

test("empty, offline and error states say what is going on and offer Retry", async () => {
  const t = setup();
  t.panel.open();
  await t.answer(200, { demos: [] });
  assert.equal(t.state(), "No published sites.");
  assert.match(t.text(".dsub"), /demo_publish/);
  assert.equal(t.q(".dstate button").hidden, true, "nothing to retry");
  assert.equal(t.text(".dcount"), "0 sites");

  t.panel.reload();
  await t.answer(503, { state: "offline", error: "The demo gateway is not running." });
  assert.equal(t.state(), "The demo gateway is not running.");
  assert.equal(t.text(".dsub"), "Site links do not open until it runs again. The apps themselves are not affected.");
  assert.equal(t.q(".dstate").classList.contains("bad"), true);
  assert.equal(t.text(".dcount"), "");
  const retry = t.q(".dstate button");
  assert.equal(retry.hidden, false);
  assert.equal(retry.textContent, "Retry");
  retry.click();
  assert.equal(t.reqs.length, 1, "Retry reads at once");
  assert.equal(t.state(), "Reading the published sites…");
  await t.answer(502, { state: "error", error: "the demo gateway answered HTTP 500: disk full" });
  assert.equal(t.state(), "Could not read the published sites.");
  assert.equal(t.text(".dsub"), "the demo gateway answered HTTP 500: disk full");
  assert.equal(t.q(".dstate button").hidden, false);

  t.panel.reload();
  await t.down();
  assert.equal(t.state(), "Could not read the published sites.");
  assert.equal(t.text(".dsub"), "Could not reach the desktop platform.");
  t.panel.reload();
  await t.answer(200, { not: "a list" });
  assert.equal(t.text(".dsub"), "The answer was not a list of sites.");
  t.panel.reload();
  await t.answer(500);
  assert.equal(t.text(".dsub"), "HTTP 500");
  // After an error the list comes back.
  t.panel.reload();
  await t.answer(200, { demos: fixture() });
  assert.equal(t.state(), "list");
  assert.equal(t.qa(".demo").length, 4);
});

test("an expired sign-in goes to the sign-in page", async () => {
  const t = setup();
  t.panel.open();
  await t.answer(401, {});
  assert.equal(t.signedOut, 1);
  assert.equal(t.state(), "Could not read the published sites.");
});

test("only the latest read shows", async () => {
  const t = setup();
  t.panel.open();
  t.panel.reload();
  assert.equal(t.reqs.length, 2);
  const first = t.reqs.shift();
  await t.answer(200, { demos: fixture().slice(0, 2) });
  first.resolve({ status: 200, ok: true, json: () => Promise.resolve({ demos: fixture() }) });
  await tick(6);
  assert.equal(t.qa(".demo").length, 2, "the older answer, arriving later, is dropped");
});

// ---- Unpublish -----------------------------------------------------------------------------

async function listed() {
  const t = setup();
  t.panel.open();
  await t.answer(200, { demos: fixture() });
  return t;
}
function parts(row) {
  const btns = row.querySelectorAll("button");
  return { un: btns[0], yes: btns[1], no: btns[2], confirm: row.querySelector(".dconfirm"), err: row.querySelector(".derr") };
}

test("Unpublish asks first, says the app keeps running, and Cancel or Escape changes nothing", async () => {
  const t = await listed();
  const p = parts(t.row("bb2"));
  assert.equal(p.un.textContent, "Unpublish");
  assert.equal(p.un.getAttribute("aria-label"), "Unpublish install");
  assert.equal(p.confirm.hidden, true);
  p.un.click();
  assert.equal(t.reqs.length, 0, "nothing is sent before the confirmation");
  assert.equal(p.confirm.hidden, false);
  assert.equal(p.un.hidden, true);
  assert.equal(p.confirm.getAttribute("role"), "group");
  assert.equal(p.confirm.querySelector(".dq").textContent,
    "Unpublish install? Its link stops working for everyone at once. The app is not stopped: it keeps running on 127.0.0.1:3001.");
  assert.equal(p.yes.getAttribute("aria-label"), "Yes, unpublish install");
  is(t.doc.activeElement, p.no, "the focus is on Cancel, the safe choice");
  p.no.click();
  assert.equal(p.confirm.hidden, true);
  assert.equal(p.un.hidden, false);
  is(t.doc.activeElement, p.un, "the focus goes back to Unpublish");

  // Escape cancels the confirmation and goes no further: the menu stays open.
  p.un.click();
  const esc = makeEvent("keydown", { key: "Escape" });
  let reachedPage = false;
  t.doc.addEventListener("keydown", () => { reachedPage = true; });
  p.no.dispatchEvent(esc);
  assert.equal(p.confirm.hidden, true);
  assert.equal(esc.defaultPrevented, true);
  assert.equal(reachedPage, false);
  // With no confirmation open, Escape is left to the page (which closes the menu).
  p.un.dispatchEvent(makeEvent("keydown", { key: "Escape" }));
  assert.equal(reachedPage, true);
  assert.equal(t.reqs.length, 0);
});

test("a confirmed Unpublish sends DELETE with the CSRF header and reads the list again", async () => {
  const t = await listed();
  const p = parts(t.row("aa1"));
  p.un.click();
  p.yes.click();
  p.yes.click(); // a second click while it runs sends nothing more
  assert.equal(t.reqs.length, 1);
  const r = t.reqs[0];
  assert.equal(r.url, "/desk-api/demos/aa1");
  assert.equal(r.init.method, "DELETE");
  assert.equal(r.init.credentials, "same-origin");
  assert.deepEqual(r.init.headers, { "X-Desk-Request": "1" });
  assert.equal(r.init.body, undefined);
  assert.equal(p.yes.textContent, "Unpublishing…");
  assert.equal(p.yes.disabled && p.no.disabled, true);
  await t.answer(204);
  assert.equal(t.reqs.length, 1, "the list is read again");
  assert.equal(t.reqs[0].url, "/desk-api/demos");
  await t.answer(200, { demos: fixture().slice(1) });
  assert.equal(t.row("aa1"), null);
  assert.equal(t.qa(".demo").length, 3);
  assert.equal(t.text(".dstatus"), "dashboard is unpublished; its app keeps running.");
  assert.equal(t.q(".dstatus").getAttribute("role"), "status");
  // An id is put in the address escaped.
  const u = setup();
  u.panel.open();
  await u.answer(200, { demos: [demo({ id: "a/b?c" })] });
  const q = parts(u.row("a/b?c"));
  q.un.click(); q.yes.click();
  assert.equal(u.reqs[0].url, "/desk-api/demos/a%2Fb%3Fc");
});

test("Unpublish keeps the focus in the menu when its row goes", async () => {
  const t = await listed();
  const p = parts(t.row("aa1"));
  p.un.click();
  p.yes.focus();
  p.yes.click();
  await t.answer(204);
  await t.answer(200, { demos: fixture().slice(1) });
  assert.ok(t.box.contains(t.doc.activeElement), "the focus stays in the menu");
});

test("a demo already gone is reported as such; failures keep the demo listed and say why", async () => {
  const t = await listed();
  let p = parts(t.row("cc3"));
  p.un.click(); p.yes.click();
  await t.answer(404, { error: "This demo is no longer published." });
  await t.answer(200, { demos: fixture().filter((d) => d.id !== "cc3") });
  assert.equal(t.text(".dstatus"), "old was already unpublished.");

  for (const [status, body, want] of [
    [503, { state: "offline" }, "The demo gateway is not running; nothing was unpublished."],
    [502, { state: "error", error: "the demo gateway answered HTTP 500: boom" }, "Could not unpublish install: the demo gateway answered HTTP 500: boom."],
    [403, { error: "refused: the request comes from another site" }, "Could not unpublish install: refused: the request comes from another site."],
    [500, undefined, "Could not unpublish install: HTTP 500."],
  ]) {
    p = parts(t.row("bb2"));
    p.un.click(); p.yes.click();
    await t.answer(status, body);
    assert.equal(t.reqs.length, 0, "no reread after a failure");
    assert.equal(p.err.hidden, false);
    assert.equal(p.err.textContent, want);
    assert.equal(p.confirm.hidden, true);
    assert.equal(p.un.hidden, false);
    assert.equal(p.yes.disabled, false);
    assert.equal(p.yes.textContent, "Unpublish");
    assert.ok(t.row("bb2"), "still listed");
  }
  // Asking again clears the error.
  p = parts(t.row("bb2"));
  p.un.click();
  assert.equal(p.err.hidden, true);
  p.yes.click();
  const r = t.reqs.shift();
  r.reject(new TypeError("Failed to fetch"));
  await tick(6);
  assert.equal(p.err.textContent, "Could not reach the desktop platform; nothing was unpublished.");
  // An expired sign-in.
  p.un.click(); p.yes.click();
  await t.answer(401, {});
  assert.equal(t.signedOut, 1);
  assert.equal(p.err.textContent, "The sign-in has expired.");
});

// ---- where it opens ----------------------------------------------------------------------

// desktop.html places the menu with W.placeMenu under its button, or on phones under the Menu
// button (the button is in the Menu dropdown, which closes as the menu opens), up to 640 px wide.
test("the menu opens under its control, inside the window and its safe areas", () => {
  const wide = W.placeMenu({ left: 953, bottom: 36 }, { width: 1440, height: 900 }, { maxWidth: 640 });
  assert.deepEqual(wide, { left: 792, top: 42, width: 640, maxHeight: 850 }, "moved left until it fits");
  assert.deepEqual(W.placeMenu({ left: 300, bottom: 36 }, { width: 1440, height: 900 }, { maxWidth: 640 }),
    { left: 300, top: 42, width: 640, maxHeight: 850 }, "its left edge on the button's");
  // An iPhone upright: under the Menu button, the window's width less the margins.
  const phone = W.placeMenu({ left: 269, bottom: 84 }, { width: 390, height: 844, insets: { top: 47, bottom: 34 } }, { maxWidth: 640 });
  assert.deepEqual(phone, { left: 8, top: 90, width: 374, maxHeight: 712 });
  // Turned to landscape, with the notch's insets.
  const land = W.placeMenu({ left: 700, bottom: 44 }, { width: 844, height: 390, insets: { left: 47, right: 47, bottom: 21 } }, { maxWidth: 640 });
  assert.equal(land.left + land.width <= 844 - 47 - 8, true);
  assert.equal(land.left >= 47 + 8, true);
});
