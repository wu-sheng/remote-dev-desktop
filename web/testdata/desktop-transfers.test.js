// Tests of the desktop's Files menu and File Transfers panel (../desktop-transfers.js): transfer
// ids and links, file names, the count and type rules of a request, the upload plan, Complete,
// how a selection downloads, the list (the agents' requests waiting, labeled by session, and the
// sessionless Shared folders; an agent's other transfers only by link) and its counts, the Files
// menu, and the panel: what it reads and sends (every change with the desktop's CSRF header,
// never a session or a path), its states, New folder, the Upload files shortcut, folder and file
// paths to copy, uploads one at a time, confirmations, and that a repeated press sends nothing more.
// Everything runs on fixtures and a fake DOM: nothing is fetched. Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const T = require("../desktop-transfers.js");
const { Window, makeEvent, tick } = require("./fakedom.js");

const ORIGIN = "https://desk.example";
const NOW = Date.UTC(2026, 11, 13, 3, 0, 0);
const HOUR = 3600000;
const ID = { inbox: "a".repeat(32), folder: "b".repeat(32), req: "c".repeat(32), dl: "d".repeat(32), old: "e".repeat(32), stage: "f".repeat(32),
  req2: "1".repeat(32), moved: "2".repeat(32), amount: "3".repeat(32), adone: "4".repeat(32), made: "5".repeat(32), made2: "6".repeat(32) };
// Where the gateway says a browser-made folder is on this machine (shared_path), and the
// fallback the page builds from the id when an older gateway sends none.
const SHARED = "/home/u/.local/share/remote-dev-desktop/transfers/inbox/";
const INBOX = "~/.local/share/remote-dev-desktop/transfers/inbox/";

// Elements are compared by identity (see fakedom.js).
function is(actual, expected, msg) { assert.ok(actual === expected, msg || "not the expected element"); }

// A transfer as GET /desk-api/transfers gives it.
function xfer(o) {
  return Object.assign({ id: ID.inbox, title: "Tax documents", kind: "upload", access: "upload", sensitive: false, status: "active",
    created_at: NOW - HOUR, expires_at: NOW + 72 * HOUR, files: [] }, o);
}
// The list: a legacy personal upload (no shared_path, as an older gateway sends it), a shared
// folder made in the browser, an agent's two requests waiting, and a staging snapshot.
function fixture() {
  return [
    xfer({}),
    xfer({ id: ID.folder, title: "Scratch", kind: "mount", access: "both", created_at: NOW - 2 * HOUR, shared_path: SHARED + ID.folder,
      files: [{ name: "a.txt", size: 10 }, { name: "b.txt", size: 2048 }] }),
    xfer({ id: ID.req, title: "Q3 sales exports", session_id: "cd7e1d58e4ae4170", session_title: "billing", message: "The two CSV exports.",
      min_files: 2, max_files: 2, extensions: [".csv"], created_at: NOW - 3 * HOUR }),
    xfer({ id: ID.dl, title: "Build report", kind: "download", access: "download", session_id: "cd7e1d58e4ae4170", session_title: "billing",
      created_at: NOW - 4 * HOUR, files: [{ name: "report.html", size: 5000 }, { name: "summary.txt", size: 12 }] }),
    xfer({ id: ID.stage, title: "Staging", kind: "download", access: "download", status: "staging", session_id: "cd7e1d58e4ae4170" }),
  ];
}
// An agent's transfers that wait for nothing: its active shared folder and a completed request.
// The panel does not list them; their links still open them.
function agentOthers() {
  return [
    xfer({ id: ID.amount, title: "Agent scratch", kind: "mount", access: "both", session_id: "cd7e1d58e4ae4170", session_title: "billing",
      created_at: NOW - 30 * 60000, files: [{ name: "out.log", size: 40 }] }),
    xfer({ id: ID.adone, title: "Old exports", status: "completed", session_id: "0000aaaa0000aaaa", session_title: "api",
      created_at: NOW - 6 * HOUR, files: [{ name: "x.csv", size: 4 }] }),
  ];
}

// ---- ids, links and URLs -------------------------------------------------------------------

test("transfer ids are 32 lowercase hex characters", () => {
  assert.equal(T.isId(ID.inbox), true);
  for (const bad of ["A".repeat(32), "a".repeat(31), "a".repeat(33), "g".repeat(32), "../" + "a".repeat(29), "", null, 7]) {
    assert.equal(T.isId(bad), false, String(bad));
  }
});

test("a transfer link is /desktop?transfer=<id> of this site, with no fragment", () => {
  assert.equal(T.transferLink(ID.req), "/desktop?transfer=" + ID.req);
  assert.equal(T.transferURL(ORIGIN, ID.req), ORIGIN + "/desktop?transfer=" + ID.req);
  assert.equal(T.transferURL("http://127.0.0.1:8090", ID.req), "http://127.0.0.1:8090/desktop?transfer=" + ID.req);
  for (const [origin, id] of [[ORIGIN, "nope"], ["javascript:", ID.req], [ORIGIN + "/x", ID.req], ["null", ID.req], ["", ID.req], [null, ID.req]]) {
    assert.equal(T.transferURL(origin, id), "", String(origin) + " " + String(id));
  }
  assert.equal(T.linkTarget(ORIGIN + "/desktop?transfer=" + ID.req, ORIGIN), ID.req);
  assert.equal(T.linkTarget("/desktop?transfer=" + ID.req + "#/session/x", ORIGIN), ID.req, "a relative link with the dashboard's hash");
  for (const href of ["https://evil.example/desktop?transfer=" + ID.req, ORIGIN + "/desktop?transfer=" + ID.req.toUpperCase(),
    ORIGIN + "/desktop/?transfer=" + ID.req, ORIGIN + "/desk-api/transfers/" + ID.req, ORIGIN + "/desktop?transfer=x", ORIGIN + "/desktop",
    "javascript:alert(1)", "", null]) {
    assert.equal(T.linkTarget(href, ORIGIN), "", String(href));
  }
});

test("file and ZIP URLs name files with encodeURIComponent under the browser API", () => {
  assert.equal(T.BASE, "/desk-api/transfers");
  assert.equal(T.CSRF_HEADER, "X-Desk-Request");
  assert.equal(T.fileURL(ID.req, "a b&c?.csv"), "/desk-api/transfers/" + ID.req + "/files/a%20b%26c%3F.csv");
  assert.equal(T.fileURL(ID.req, "../x"), "/desk-api/transfers/" + ID.req + "/files/..%2Fx", "a slash cannot leave the transfer");
  assert.equal(T.zipURL(ID.dl), "/desk-api/transfers/" + ID.dl + "/zip");
  assert.equal(T.zipURL(ID.dl, []), "/desk-api/transfers/" + ID.dl + "/zip");
  assert.equal(T.zipURL(ID.dl, ["a.txt", "b&c.txt"]), "/desk-api/transfers/" + ID.dl + "/zip?name=a.txt&name=b%26c.txt");
});

test("a folder path is shown for a sessionless transfer only: the gateway's shared_path, or the inbox path from a valid id", () => {
  // A folder made in the browser: the absolute path the gateway gives.
  const mount = xfer({ id: ID.folder, kind: "mount", access: "both", shared_path: SHARED + ID.folder });
  assert.equal(T.inboxPath(mount), SHARED + ID.folder);
  assert.equal(T.inboxPath(Object.assign({}, mount, { status: "completed" })), SHARED + ID.folder);
  assert.equal(T.inboxPath(Object.assign({}, mount, { status: "unmounted" })), "", "an unmounted folder has no path");
  // A legacy upload, or a gateway that sends no shared_path: the inbox path from the id.
  const p = T.inboxPath(xfer({}));
  assert.equal(p, INBOX + ID.inbox);
  assert.equal(T.inboxPath(xfer({ status: "completed" })), p);
  assert.equal(T.inboxPath(xfer({ status: "unmounted" })), "");
  assert.equal(T.inboxPath(xfer({ kind: "mount", access: "both", shared_path: "" })), INBOX + ID.inbox, "an empty shared_path falls back");
  // Never for an agent's transfer, even if a path came with it.
  assert.equal(T.inboxPath(xfer({ session_id: "cd7e1d58e4ae4170" })), "", "an agent's transfer has no path in the browser");
  assert.equal(T.inboxPath(xfer({ session_id: "cd7e1d58e4ae4170", kind: "mount", access: "both", shared_path: "/srv/agent" })), "");
  assert.equal(T.inboxPath(xfer({ id: "../../etc" })), "");
  assert.equal(T.inboxPath(null), "");
});

// ---- names and rules ----------------------------------------------------------------------

test("only flat names the gateway can store are accepted", () => {
  for (const ok of ["report.csv", ".env", "Q3 sales (final).xlsx", "résumé.pdf", "a".repeat(255)]) assert.equal(T.nameProblem(ok), "", ok);
  for (const bad of ["", ".", "..", "a/b", "a\\b", "a\nb", "tab\t", "nul\u0000", "del\u007f", " lead", "trail ", "é".repeat(128), null, 3]) {
    assert.notEqual(T.nameProblem(bad), "", JSON.stringify(bad));
  }
});

test("extensions match case-insensitively, and a dotfile of exactly the extension", () => {
  assert.equal(T.allowedName("anything", []), true);
  assert.equal(T.allowedName("A.CSV", [".csv"]), true);
  assert.equal(T.allowedName(".env", [".env"]), true);
  assert.equal(T.allowedName("a.csv.exe", [".csv"]), false);
  assert.equal(T.allowedName("csv", [".csv"]), false);
});

test("limits: an upload takes 1 to 50 files by default; above 50 only with one .zip", () => {
  assert.deepEqual(pickLimits(T.limits(xfer({}))), { min: 1, max: 50, cap: 50, bulk: false, zipOnly: false, exts: [] });
  assert.deepEqual(pickLimits(T.limits(xfer({ min_files: 2, max_files: 2, extensions: ["CSV", ".Txt"] }))),
    { min: 2, max: 2, cap: 2, bulk: false, zipOnly: false, exts: [".csv", ".txt"] }, "extensions are normalized");
  const bulk = T.limits(xfer({ max_files: 200, extensions: [".zip", ".csv"] }));
  assert.equal(bulk.cap, 50);
  assert.equal(bulk.bulk, true);
  assert.equal(bulk.zipOnly, false);
  assert.equal(T.limits(xfer({ min_files: 120, max_files: 200, extensions: [".zip"] })).zipOnly, true);
  assert.equal(T.limits(xfer({ kind: "mount", access: "both" })).max, 50, "a shared folder holds at most 50");
  assert.equal(T.limits(xfer({ kind: "download", access: "download" })).max, Infinity);
  assert.match(T.rulesText(xfer({ min_files: 2, max_files: 2, extensions: [".csv"] })), /exactly 2 files.*\.csv only/);
});
function pickLimits(l) { return { min: l.min, max: l.max, cap: l.cap, bulk: l.bulk, zipOnly: l.zipOnly, exts: l.exts }; }

test("which transfers take uploads, downloads and Complete", () => {
  const up = xfer({}), folder = xfer({ kind: "mount", access: "both" }), dl = xfer({ kind: "download", access: "download" });
  assert.deepEqual([T.canUpload(up), T.canDownload(up), T.canComplete(up)], [true, false, true], "an upload-only request is never downloaded");
  assert.deepEqual([T.canUpload(folder), T.canDownload(folder), T.canComplete(folder)], [true, true, false]);
  assert.deepEqual([T.canUpload(dl), T.canDownload(dl), T.canComplete(dl)], [false, true, true], "a snapshot is never changed from the web");
  assert.equal(T.canUpload(xfer({ kind: "download", access: "both" })), false, "even with a wrong access");
  assert.equal(T.canUpload(xfer({ kind: "mount", access: "download" })), false);
  assert.equal(T.canUpload(xfer({ status: "completed" })), false);
  assert.equal(T.canDownload(xfer({ kind: "mount", access: "both", status: "unmounted" })), false);
  assert.equal(T.canComplete(xfer({ kind: "mount", access: "both" })), false);
  assert.equal(T.canUpload(null) || T.canDownload(null) || T.canComplete(null), false);
});

// ---- the upload plan -----------------------------------------------------------------------

const f = (name, size) => ({ name, size: size == null ? 100 : size });

test("the upload plan never overwrites: names there, queued or picked twice are refused", () => {
  const t = xfer({ files: [f("have.txt")] });
  const p = T.planUpload(t, [f("have.txt"), f("queued.txt"), f("new.txt"), f("new.txt"), f("a/b"), { name: "dir", size: 0, folder: true }], ["queued.txt"]);
  assert.deepEqual(p.ok.map((x) => x.name), ["new.txt"]);
  assert.deepEqual(p.refused.map((r) => r.name), ["have.txt", "queued.txt", "new.txt", "a/b", "dir"]);
  assert.match(p.refused[0].reason, /overwritten/);
  assert.equal(p.blocked, "");
});

test("the upload plan keeps a request's types and counts", () => {
  const csv = xfer({ min_files: 2, max_files: 2, extensions: [".csv"] });
  let p = T.planUpload(csv, [f("a.csv"), f("b.xlsx")]);
  assert.deepEqual(p.ok.map((x) => x.name), ["a.csv"]);
  assert.match(p.refused[0].reason, /not an allowed type/);
  p = T.planUpload(csv, [f("a.csv"), f("b.csv"), f("c.csv")]);
  assert.deepEqual(p.ok, [], "over the count uploads nothing");
  assert.match(p.blocked, /at most 2 files/);
  // More than 50 at once never starts.
  const many = Array.from({ length: 51 }, (_, i) => f("f" + i + ".txt"));
  p = T.planUpload(xfer({}), many);
  assert.deepEqual(p.ok, []);
  assert.match(p.blocked, /51 files; at most 50/);
  // Nothing goes to a transfer that takes no uploads.
  for (const t of [xfer({ kind: "download", access: "download" }), xfer({ status: "completed" })]) {
    p = T.planUpload(t, [f("x.txt")]);
    assert.deepEqual(p.ok, []);
    assert.notEqual(p.blocked, "");
  }
  // A zip-only request takes one .zip and nothing else.
  const zipOnly = xfer({ min_files: 120, max_files: 200, extensions: [".zip"] });
  p = T.planUpload(zipOnly, [f("all.zip")]);
  assert.deepEqual(p.ok.map((x) => x.name), ["all.zip"]);
  p = T.planUpload(zipOnly, [f("a.zip"), f("b.zip")]);
  assert.deepEqual(p.ok, []);
  assert.match(p.blocked, /one \.zip/);
});

test("many files suggest one .zip when a .zip would meet the request", () => {
  const eleven = Array.from({ length: 11 }, (_, i) => f("f" + i + ".txt"));
  const p = T.planUpload(xfer({}), eleven);
  assert.equal(p.ok.length, 11);
  assert.match(p.suggest, /\.zip/);
  assert.equal(T.planUpload(xfer({}), eleven.slice(0, 10)).suggest, "", "ten go without advice");
  assert.equal(T.planUpload(xfer({ extensions: [".txt"] }), eleven).suggest, "", "not when a .zip is refused");
});

test("Complete says what is missing first", () => {
  const csv = xfer({ min_files: 2, max_files: 2, extensions: [".csv"] });
  assert.match(T.completeProblem(csv), /exactly 2 files; it has 0/);
  assert.equal(T.completeProblem(Object.assign({}, csv, { files: [f("a.csv"), f("b.csv")] })), "");
  assert.match(T.completeProblem(Object.assign({}, csv, { files: [f("a.csv"), f("b.CSV"), f("c.csv")] })), /at most 2/);
  assert.match(T.completeProblem(Object.assign({}, csv, { files: [f("a.csv"), f("b.txt")] })), /b\.txt is not an allowed type/);
  // A bulk request is met by one .zip on its own.
  const bulk = xfer({ min_files: 60, max_files: 200, extensions: [".zip"] });
  assert.equal(T.completeProblem(Object.assign({}, bulk, { files: [f("all.zip")] })), "");
  assert.notEqual(T.completeProblem(Object.assign({}, bulk, { files: [f("a.zip"), f("b.zip")] })), "");
  assert.equal(T.completeProblem(xfer({ kind: "download", access: "download" })), "", "Done needs nothing");
  assert.notEqual(T.completeProblem(xfer({ kind: "mount", access: "both" })), "");
  assert.notEqual(T.completeProblem(xfer({ status: "completed", files: [f("a")] })), "");
});

test("a selection downloads one by one up to 50 files, as one ZIP above", () => {
  assert.deepEqual([0, 1, 2, 10, 11, 50, 51, 200].map((n) => T.downloadPlan(n)),
    ["none", "single", "files", "files", "suggest-zip", "suggest-zip", "zip-only", "zip-only"]);
  // A snapshot of more than 50 files downloads as one ZIP only, whatever is selected.
  assert.deepEqual([0, 1, 2].map((n) => T.downloadPlan(n, true)), ["none", "zip-only", "zip-only"]);
  const many = Array.from({ length: 51 }, (_, i) => f("f" + i));
  assert.equal(T.zipOnlyDownload(xfer({ kind: "download", access: "download", files: many })), true);
  assert.equal(T.zipOnlyDownload(xfer({ kind: "download", access: "download", files: many.slice(0, 50) })), false);
  assert.equal(T.zipOnlyDownload(xfer({ kind: "mount", access: "both", files: many })), false);
  assert.equal(T.BULK_LIMIT, 50);
  assert.equal(T.ZIP_SUGGEST, 10);
});

// ---- the list ------------------------------------------------------------------------------

test("staging snapshots, malformed entries and an agent's transfers that wait for nothing are never counted", () => {
  const list = fixture().concat(agentOthers(), [{ id: "nope", kind: "upload" }, null]);
  const s = T.summarize(list);
  assert.equal(s.total, 4, "the requests waiting and the Shared folders");
  assert.equal(s.active, 4, "an agent's active shared folder is not counted");
  assert.equal(s.folders, 2, "the active Shared folders");
  assert.deepEqual(s.pending.map((t) => t.id), [ID.req, ID.dl], "an agent's open requests, newest first");
  assert.equal(T.isPending(xfer({})), false, "a personal upload asks for nothing");
  assert.equal(T.isPending(xfer({ session_id: "x", kind: "mount", access: "both" })), false, "a shared folder is not a request");
  assert.equal(T.isPending(xfer({ session_id: "x", status: "completed" })), false);
});

test("groups: Shared folders only, newest first, with the browser's legacy uploads; no session groups", () => {
  const list = fixture().concat(agentOthers(), [
    xfer({ id: ID.old, title: "Old", session_id: "0000aaaa0000aaaa", session_title: "api", created_at: NOW - 9 * HOUR }),
    xfer({ id: ID.req2, title: "Older upload", created_at: NOW - 5 * HOUR }),
    xfer({ id: ID.moved, title: "Untitled", kind: "mount", access: "both", created_at: NOW }),
  ]);
  const g = T.groups(list);
  assert.deepEqual(g.map((x) => x.title), ["Shared folders"]);
  assert.deepEqual(g[0].items.map((t) => t.id), [ID.moved, ID.inbox, ID.folder, ID.req2], "newest first, legacy uploads included");
  assert.ok(g[0].items.every((t) => !t.session_id), "no agent's transfer");
  const empty = T.groups([]);
  assert.deepEqual(empty.map((x) => [x.title, x.items.length]), [["Shared folders", 0]], "Shared folders is always there");
});

test("sizes, lifetimes and expiry choices", () => {
  assert.deepEqual([0, 1023, 1024, 1536, 10 * 1024 * 1024, 5 * 1024 ** 3].map(T.fmtSize), ["0 B", "1023 B", "1.0 KiB", "1.5 KiB", "10 MiB", "5.0 GiB"]);
  assert.equal(T.fmtSize(-1), "");
  assert.equal(T.fmtSize(NaN), "");
  assert.equal(T.fmtLeft(NOW - 1, NOW), "expired");
  assert.equal(T.fmtLeft(NOW + 30 * 60000, NOW), "expires in 30 min");
  assert.equal(T.fmtLeft(NOW + 5 * HOUR, NOW), "expires in 5 h");
  assert.equal(T.fmtLeft(NOW + 72 * HOUR, NOW), "expires in 3 days");
  assert.equal(T.MAX_TTL, 336);
  assert.equal(T.SENSITIVE_TTL, 24);
  assert.equal(Math.max(...T.ttlChoices(false)), 336);
  assert.ok(T.ttlChoices(true).every((h) => h <= 24) && T.ttlChoices(true).includes(24), "a sensitive transfer is kept a day at most");
});

// ---- transfer links in the dashboard -------------------------------------------------------

test("a transfer link in the dashboard opens the panel on a plain click only", () => {
  const dash = new Window({ origin: ORIGIN, path: "/session/a1" }), doc = dash.document;
  const a = doc.createElement("a"), label = doc.createElement("span");
  a.href = ORIGIN + "/desktop?transfer=" + ID.req;
  a.appendChild(label);
  doc.body.appendChild(a);
  const opened = [];
  let reached = 0;
  doc.body.addEventListener("click", () => { reached++; });
  assert.equal(T.interceptTransferLinks(doc, ORIGIN, (id, el) => opened.push([id, el])), true);
  assert.equal(T.interceptTransferLinks(doc, ORIGIN, () => opened.push("twice")), false, "once per document");
  assert.equal(T.interceptTransferLinks(null, ORIGIN, () => {}), false);
  for (const init of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
    assert.equal(label.click(init), true, JSON.stringify(init) + " keeps the default");
  }
  assert.equal(opened.length, 0);
  assert.equal(reached, 5);
  assert.equal(label.click(), false, "a plain click stays in the desktop");
  assert.equal(reached, 5, "the dashboard does not see it");
  assert.equal(opened.length, 1);
  assert.equal(opened[0][0], ID.req);
  is(opened[0][1], a);
  for (const href of ["https://evil.example/desktop?transfer=" + ID.req, ORIGIN + "/desktop?transfer=nope", ORIGIN + "/session/b"]) {
    a.href = href;
    assert.equal(label.click(), true, href);
  }
  // A click the dashboard already handled is left alone.
  a.href = "/desktop?transfer=" + ID.req;
  const used = makeEvent("click");
  used.preventDefault();
  label.dispatchEvent(used);
  assert.equal(opened.length, 1);
});

// ---- the Files menu ------------------------------------------------------------------------

test("the Files menu opens File Workspaces, File Transfers and the requests waiting", () => {
  const win = new Window({ origin: ORIGIN, path: "/desktop" }), doc = win.document, box = doc.createElement("div");
  doc.body.appendChild(box);
  const calls = [];
  const h = { workspaces: (e) => calls.push(["workspaces", e.type]), transfers: (id, e) => calls.push(["transfers", id, e.type]) };
  T.renderFilesMenu(doc, box, null, h);
  assert.equal(box.querySelector("h2").id, "filesTitle");
  assert.deepEqual(box.querySelectorAll("button").map((b) => b.getAttribute("data-open")), ["workspaces", "transfers"]);
  assert.ok(box.querySelectorAll("button").every((b) => b.type === "button"));
  assert.equal(box.querySelector(".fmpend"), null, "nothing waiting before the first read");
  assert.equal(box.querySelector(".fbadge"), null);

  // Five requests waiting: the newest four, then a count of the rest. Titles stay text.
  const pending = [1, 2, 3, 4, 5].map((n) => xfer({ id: String(n).repeat(32), title: "<img src=x onerror=alert(" + n + ")>",
    session_id: "s" + n, session_title: "sess " + n }));
  T.renderFilesMenu(doc, box, { total: 7, active: 6, folders: 2, pending }, h);
  assert.equal(box.querySelectorAll("img").length, 0, "no markup from the server");
  const reqs = box.querySelectorAll(".fmreq");
  assert.deepEqual(reqs.map((b) => b.getAttribute("data-transfer")), ["1", "2", "3", "4"].map((n) => n.repeat(32)));
  assert.equal(reqs[0].querySelector("b").textContent, "<img src=x onerror=alert(1)>");
  assert.match(reqs[0].querySelector("small").textContent, /Upload requested/);
  assert.equal(reqs[0].querySelector(".xsession strong").textContent, "sess 1");
  assert.match(box.querySelector(".fmmore").textContent, /1 more/);
  const badge = box.querySelector("[data-open=\"transfers\"] .fbadge");
  assert.equal(badge.textContent, "5");
  assert.equal(badge.getAttribute("aria-hidden"), "true", "the count is in the text beside it");
  assert.match(box.querySelector("[data-open=\"transfers\"] small").textContent, /5 requests waiting · 2 shared folders/);
  assert.equal(box.querySelectorAll("h2").length, 1, "rendering again replaces the menu");

  // Clicks open the panels and stay in the menu (the page closes menus on clicks outside).
  let outside = 0;
  doc.body.addEventListener("click", () => { outside++; });
  box.querySelector("[data-open=\"workspaces\"]").click();
  box.querySelector("[data-open=\"transfers\"]").click();
  reqs[1].querySelector("b").click();
  assert.deepEqual(calls, [["workspaces", "click"], ["transfers", "", "click"], ["transfers", "2".repeat(32), "click"]]);
  assert.equal(outside, 0);

  // Counted from a list: an agent's transfers that wait for nothing count nowhere in the menu.
  T.renderFilesMenu(doc, box, T.summarize(fixture().concat(agentOthers())), h);
  assert.equal(box.querySelector("[data-open=\"transfers\"] .fbadge").textContent, "2");
  assert.match(box.querySelector("[data-open=\"transfers\"] small").textContent, /2 requests waiting · 2 shared folders/);
  assert.deepEqual(box.querySelectorAll(".fmreq").map((b) => b.getAttribute("data-transfer")), [ID.req, ID.dl]);
  assert.doesNotMatch(box.textContent, /Agent scratch|Old exports/);
});

// ---- the panel -----------------------------------------------------------------------------

// A stand-in for XMLHttpRequest: the test answers each upload.
function fakeXHR(t) {
  const x = { headers: {}, upload: {}, status: 0, responseText: "", aborted: false };
  x.open = (method, url) => { x.method = method; x.url = url; };
  x.setRequestHeader = (k, v) => { x.headers[k] = v; };
  x.send = (body) => { x.body = body; t.xhrs.push(x); };
  x.abort = () => { x.aborted = true; if (x.onabort) x.onabort(); };
  x.progress = (loaded) => x.upload.onprogress({ lengthComputable: true, loaded });
  x.reply = (status, body) => { x.status = status; x.responseText = body === undefined ? "" : JSON.stringify(body); x.onload(); };
  return x;
}

// The panel in a fake page; every request waits for the test to answer it.
function setup(opt) {
  opt = opt || {};
  const win = new Window({ origin: ORIGIN, path: "/desktop" }), doc = win.document, box = doc.createElement("div");
  box.setAttribute("tabindex", "-1");
  doc.body.appendChild(box);
  const t = { win, doc, box, reqs: [], xhrs: [], made: 0, signedOut: 0, closed: 0, downloads: [], summaries: [], moved: [], copied: [] };
  const clipboard = opt.clipboard === undefined ? { writeText: (s) => { t.copied.push(s); return Promise.resolve(); } } : opt.clipboard;
  t.panel = T.createTransferPanel({
    doc, container: box, now: () => NOW, origin: ORIGIN, clipboard, schedule: opt.schedule || (() => {}),
    fetch: (url, init) => new Promise((resolve, reject) => { t.reqs.push({ url, init: init || {}, resolve, reject }); }),
    xhr: () => { t.made++; return fakeXHR(t); },
    download: (url, name) => t.downloads.push([url, name]),
    signedOut: () => { t.signedOut++; }, onClose: () => { t.closed++; },
    onSummary: (s) => t.summaries.push(s), onMoved: (from, to) => t.moved.push([from, to]),
  });
  t.answer = async (status, body) => {
    const r = t.reqs.shift();
    assert.ok(r, "a request is waiting");
    r.resolve({ status, ok: status >= 200 && status < 300, json: () => body === undefined ? Promise.reject(new Error("no body")) : Promise.resolve(body) });
    await tick(8);
    return r;
  };
  t.down = async () => { const r = t.reqs.shift(); r.reject(new TypeError("Failed to fetch")); await tick(8); return r; };
  t.q = (sel) => box.querySelector(sel);
  t.qa = (sel) => box.querySelectorAll(sel);
  t.btn = (text, scope) => (scope || box).querySelectorAll("button").find((b) => b.textContent === text && !hiddenUp(b));
  t.card = (id) => t.q(`.xcard[data-transfer="${id}"]`);
  t.state = () => (t.q(".xstate").hidden ? "list" : t.q(".xmsg").textContent);
  // Opens the panel on the fixture (or a list given), at a transfer when id names it.
  t.openOn = async (list, id) => { const p = t.panel.open(id); await t.answer(200, { transfers: list || fixture() }); await p; await tick(4); };
  return t;
}
// A file's row in the detail view (the fake DOM's selectors take no spaces in values).
function fileRow(t, name) { return t.qa(".xfile").find((li) => li.getAttribute("data-name") === name); }
// The detail view's own error line or confirmation (rows have their own).
function detailPart(t, cls) { return t.q(".xdetail").children.find((c) => c.classList.contains(cls)); }
function hiddenUp(el) { for (let x = el; x && x.nodeType === 1; x = x.parentNode) if (x.hidden) return true; return false; }
// A change the panel sent: the CSRF header, same-origin credentials, and no session or path.
function assertChange(r, method, url) {
  assert.equal(r.init.method, method);
  assert.equal(r.url, url);
  assert.equal(r.init.headers["X-Desk-Request"], "1");
  assert.equal(r.init.credentials, "same-origin");
  for (const k of Object.keys(r.init.headers)) assert.doesNotMatch(k, /session|cookie|authorization/i);
}

test("open reads the list: loading, then the requests waiting with their sessions, and the Shared folders", async () => {
  const t = setup();
  const p = t.panel.open();
  assert.equal(t.panel.isOpen(), true);
  assert.equal(t.reqs.length, 1);
  assert.equal(t.reqs[0].url, "/desk-api/transfers");
  assert.equal(t.reqs[0].init.method, undefined, "a GET");
  assert.equal(t.reqs[0].init.credentials, "same-origin");
  assert.equal(t.reqs[0].init.cache, "no-store");
  assert.equal(t.state(), "Reading the transfers…");
  assert.equal(t.q("h2").id, "xferTitle");
  assert.equal(t.q(".xstatus").getAttribute("role"), "status");
  assert.ok(t.qa(".xhbtns button").find((b) => b.textContent === "Refresh").disabled, "Refresh waits for the read");
  await t.answer(200, { transfers: fixture().concat(agentOthers()) });
  await p;
  assert.equal(t.state(), "list");
  const secs = t.q(".xlist").children.filter((c) => c.localName === "section");
  assert.deepEqual(secs.map((s) => s.querySelector("h3").textContent), ["Waiting for you", "Shared folders"]);
  assert.deepEqual(secs[0].querySelectorAll(".xcard").map((c) => c.getAttribute("data-transfer")), [ID.req, ID.dl]);
  assert.deepEqual(secs[1].querySelectorAll(".xcard").map((c) => c.getAttribute("data-transfer")), [ID.inbox, ID.folder],
    "the browser's folders and legacy uploads, newest first");
  assert.equal(t.card(ID.stage), null, "a staging snapshot is never shown");
  assert.equal(t.card(ID.amount), null, "an agent's shared folder is not listed");
  assert.equal(t.card(ID.adone), null, "nor its completed request");
  assert.doesNotMatch(t.q(".xlist").textContent, /AoE session|Agent scratch|Old exports|\bapi\b/);
  assert.ok(t.qa(".xcard").every((c) => c.localName === "button" && c.type === "button"));
  assert.match(t.card(ID.req).textContent, /Session billing/);
  assert.match(t.card(ID.dl).textContent, /Session billing/);
  assert.match(t.card(ID.req).querySelector(".xcmsg").textContent, /The two CSV exports\./);
  for (const id of [ID.inbox, ID.folder]) assert.doesNotMatch(t.card(id).textContent, /From |billing/, "a shared folder has no session");
  // The page gets the counts after the read, without the agent's other transfers.
  assert.equal(t.summaries.length, 1);
  assert.equal(t.summaries[0].pending.length, 2);
  assert.equal(t.summaries[0].active, 4);
  // Close asks the page to close; closing keeps the panel's content.
  t.btn("Close").click();
  assert.equal(t.closed, 1);
  t.panel.close();
  assert.equal(t.panel.isOpen(), false);
});

test("an agent's transfer that waits for nothing opens from its link, without its session", async () => {
  for (const [id, title] of [[ID.amount, "Agent scratch"], [ID.adone, "Old exports"]]) {
    const t = setup();
    const p = t.panel.open(id);
    await t.answer(200, { transfers: fixture().concat(agentOthers()) });
    // The panel may read it alone, as it does for a transfer the list lacks.
    if (t.reqs.length) {
      assert.equal(t.reqs[0].url, "/desk-api/transfers/" + id);
      await t.answer(200, agentOthers().find((x) => x.id === id));
    }
    await p;
    await tick(4);
    assert.equal(t.panel.selected(), id, title);
    assert.equal(t.q(".xdtitle").textContent, title);
    assert.doesNotMatch(t.q(".xdmeta").textContent, /AoE session|billing|\bapi\b/, "no session label");
    assert.equal(t.q(".xwhere").hidden, true, "no folder path for an agent's transfer");
    assert.ok(t.qa("a.xget").length >= 1, "its files still download");
    assert.ok(t.qa(".xfile button").every((b) => b.textContent !== "Copy path" || hiddenUp(b)), "no file path either");
    // Back to the list: it is not listed there.
    t.btn("← All transfers").click();
    assert.equal(t.card(id), null);
    assert.deepEqual(t.q(".xlist").children.filter((c) => c.localName === "section").map((s) => s.querySelector("h3").textContent),
      ["Waiting for you", "Shared folders"]);
  }
});

test("empty Shared folders say how to start; text from the server is never markup", async () => {
  const t = setup();
  await t.openOn([xfer({ id: ID.req, title: "<script>alert(1)</script>", session_id: "s1", session_title: "<b>x</b>", message: "<img src=x>",
    files: [{ name: "<svg onload=1>.txt", size: 1 }] })]);
  assert.ok(t.q(".xempty"), "the Shared folders section explains itself");
  assert.match(t.q(".xempty").textContent, /shared folder.*No agent/);
  assert.equal(t.qa("script").length + t.qa("img").length + t.qa("svg").length + t.qa("b").filter((b) => b.textContent === "x").length, 0);
  assert.match(t.card(ID.req).textContent, /<script>alert\(1\)<\/script>/);
  t.card(ID.req).click();
  assert.equal(t.q(".xdtitle").textContent, "<script>alert(1)</script>");
  assert.equal(t.q(".xdmsg").textContent, "<img src=x>");
  assert.equal(t.qa("svg").length, 0);
});

test("the gateway not running, an error and an expired sign-in", async () => {
  let t = setup();
  t.panel.open();
  await t.answer(503, { error: "file gateway not running" });
  assert.equal(t.state(), "File Transfers is not running.");
  assert.ok(t.q(".xstate").classList.contains("bad"));
  const retry = t.btn("Retry", t.q(".xstate"));
  assert.ok(retry, "Retry is offered");
  retry.click();
  assert.equal(t.reqs.length, 1);
  await t.answer(200, { transfers: [] });
  assert.equal(t.state(), "list");

  t = setup();
  t.panel.open();
  await t.answer(500, { error: "boom" });
  assert.equal(t.state(), "Could not read the transfers.");
  assert.match(t.q(".xsub").textContent, /boom/);

  t = setup();
  t.panel.open();
  await t.answer(200, { transfers: "nope" });
  assert.equal(t.state(), "Could not read the transfers.");

  t = setup();
  t.panel.open();
  await t.down();
  assert.equal(t.state(), "Could not read the transfers.");

  t = setup();
  t.panel.open();
  await t.answer(401, {});
  assert.equal(t.signedOut, 1);
});

test("a poll that fails keeps the list on show; a poll while a read is out sends nothing more", async () => {
  const t = setup();
  await t.openOn();
  const p1 = t.panel.refresh(), p2 = t.panel.refresh();
  assert.equal(t.reqs.length, 1, "one read at a time");
  assert.ok(p1 === p2);
  await t.answer(502, {});
  assert.equal(t.state(), "list", "the last list stays");
  assert.match(t.q(".xstatus").textContent, /Could not refresh/);
  assert.ok(t.card(ID.inbox));
  // Before any list, a quiet read still fills the panel's counts.
  const u = setup();
  u.panel.refresh();
  await u.answer(200, { transfers: fixture() });
  assert.equal(u.summaries.length, 1);
});

test("an answer that arrives after a newer read is dropped", async () => {
  const t = setup();
  t.panel.open();
  t.panel.reload();
  assert.equal(t.reqs.length, 2);
  const late = t.reqs.shift();
  await t.answer(200, { transfers: [xfer({ id: ID.folder, title: "Fresh", kind: "mount", access: "both" })] });
  late.resolve({ status: 200, ok: true, json: () => Promise.resolve({ transfers: fixture() }) });
  await tick(8);
  assert.ok(t.card(ID.folder));
  assert.equal(t.card(ID.inbox), null);
});

// ---- New folder and Upload files -----------------------------------------------------------

test("New folder has no kind picker and always makes a sessionless mount: title, access and lifetime, never a session or a path", async () => {
  const t = setup();
  await t.openOn([]);
  const newBtn = t.btn("New folder");
  assert.ok(newBtn, "New folder is offered");
  assert.equal(newBtn.getAttribute("aria-expanded"), "false");
  newBtn.click();
  const form = t.q("form.xform");
  assert.equal(form.hidden, false);
  assert.equal(newBtn.getAttribute("aria-expanded"), "true");
  is(t.doc.activeElement, form.querySelector("input[name=\"title\"]"), "the title takes the focus");
  assert.equal(form.querySelectorAll("input[name=\"kind\"]").length, 0, "no kind picker");
  assert.equal(form.querySelectorAll("select[name=\"kind\"]").length, 0);
  const access = form.querySelector("select[name=\"access\"]"), ttl = form.querySelector("select[name=\"ttl_hours\"]");
  assert.deepEqual(access.querySelectorAll("option").map((o) => o.value), ["both", "upload", "download"]);
  assert.equal(access.value, "both", "upload and download by default");
  assert.equal(ttl.value, "336", "the longest allowed by default");
  // A sensitive folder is kept a day at most.
  const sens = form.querySelector("input[name=\"sensitive\"]");
  sens.checked = true;
  sens.dispatchEvent(makeEvent("change"));
  assert.ok(ttl.querySelectorAll("option").every((o) => Number(o.value) <= 24));
  assert.equal(ttl.value, "24", "the longest a sensitive transfer may be kept");

  form.querySelector("input[name=\"title\"]").value = "  Passport scan  ";
  access.value = "upload";
  form.dispatchEvent(makeEvent("submit"));
  form.dispatchEvent(makeEvent("submit")); // a second press while the first is out
  assert.equal(t.reqs.length, 1, "one POST");
  const r = t.reqs[0];
  assertChange(r, "POST", "/desk-api/transfers");
  assert.equal(r.init.headers["Content-Type"], "application/json");
  const sent = JSON.parse(r.init.body);
  assert.deepEqual(sent, { title: "Passport scan", kind: "mount", access: "upload", sensitive: true, ttl_hours: 24 });
  const made = xfer({ id: ID.made, title: "Passport scan", kind: "mount", access: "upload", sensitive: true, expires_at: NOW + 24 * HOUR,
    shared_path: SHARED + ID.made });
  await t.answer(201, made);
  assert.equal(form.hidden, true);
  assert.equal(t.panel.selected(), ID.made, "the new folder opens");
  assert.equal(t.q(".xdtitle").textContent, "Passport scan");
  assert.match(t.q(".xstatus").textContent, /Passport scan is ready/);
  assert.equal(t.q(".xpath").textContent, SHARED + ID.made, "its absolute path, as the gateway gives it");
});

test("a blank New folder title becomes Shared folder", async () => {
  const t = setup();
  await t.openOn([]);
  t.btn("New folder").click();
  const form = t.q("form.xform");
  form.querySelector("input[name=\"title\"]").value = "   ";
  form.dispatchEvent(makeEvent("submit"));
  const sent = JSON.parse(t.reqs[0].init.body);
  assert.deepEqual(sent, { title: "Shared folder", kind: "mount", access: "both", sensitive: false, ttl_hours: 336 });
});

test("a refused New folder says why and keeps the form", async () => {
  const t = setup();
  await t.openOn([]);
  t.btn("New folder").click();
  const form = t.q("form.xform");
  form.querySelector("input[name=\"title\"]").value = "x".repeat(200);
  form.dispatchEvent(makeEvent("submit"));
  await t.answer(400, { error: "title too long" });
  assert.equal(form.hidden, false);
  const err = form.querySelector(".xerr");
  assert.equal(err.hidden, false);
  assert.equal(err.getAttribute("role"), "alert");
  assert.match(err.textContent, /title too long/);
  // A lifetime the select does not offer is not sent.
  form.querySelector("select[name=\"ttl_hours\"]").value = "9999";
  form.dispatchEvent(makeEvent("submit"));
  assert.equal(t.reqs.length, 0);
  assert.match(err.textContent, /at most 336 hours/);
});

// The Upload files shortcut's picker: the panel's file input outside a transfer's detail.
function shortcutPicker(t) {
  const detail = t.q(".xdetail");
  return t.qa("input").find((i) => i.type === "file" && !(detail && detail.contains(i)));
}

test("Upload files makes one sessionless shared folder per batch, uploads into it and shows the paths to copy", async () => {
  const t = setup();
  await t.openOn(fixture());
  const up = t.btn("Upload files");
  assert.ok(up, "Upload files is offered");
  const input = shortcutPicker(t);
  assert.ok(input, "a file picker for the shortcut");
  assert.ok(input.hasAttribute("multiple"));
  let opened = 0;
  input.addEventListener("click", () => { opened++; });
  up.click();
  assert.equal(opened, 1, "the button opens the picker");
  assert.equal(t.reqs.length, 0, "nothing is made before files are picked");
  // An empty pick makes nothing.
  input.files = [];
  input.dispatchEvent(makeEvent("change"));
  assert.equal(t.reqs.length, 0);

  input.files = [f("a b.pdf", 1000), f("notes.txt", 20)];
  input.dispatchEvent(makeEvent("change"));
  assert.equal(input.value, "", "the picker is cleared for the next pick");
  assert.equal(t.reqs.length, 1, "one folder for the batch");
  const r = t.reqs[0];
  assertChange(r, "POST", "/desk-api/transfers");
  const sent = JSON.parse(r.init.body);
  assert.equal(sent.kind, "mount");
  assert.equal(sent.access, "both");
  assert.equal(typeof sent.title, "string");
  assert.ok(sent.title.trim(), "a default title");
  for (const k of Object.keys(sent)) assert.ok(["title", "kind", "access", "sensitive", "ttl_hours"].includes(k), "sends " + k);
  assert.notEqual(sent.sensitive, true);
  assert.equal(t.xhrs.length, 0, "no upload before the folder exists");
  const made = xfer({ id: ID.made, title: sent.title, kind: "mount", access: "both", shared_path: SHARED + ID.made });
  await t.answer(201, made);
  assert.equal(t.panel.selected(), ID.made, "the new folder opens");

  // The files go into the new folder one at a time.
  assert.equal(t.xhrs.length, 1);
  assert.equal(t.xhrs[0].method, "PUT");
  assert.equal(t.xhrs[0].url, "/desk-api/transfers/" + ID.made + "/files/a%20b.pdf");
  assert.equal(t.xhrs[0].headers["X-Desk-Request"], "1");
  t.xhrs[0].reply(200, Object.assign({}, made, { files: [f("a b.pdf", 1000)] }));
  await tick();
  assert.equal(t.xhrs.length, 2);
  assert.equal(t.xhrs[1].url, "/desk-api/transfers/" + ID.made + "/files/notes.txt");
  t.xhrs[1].reply(200, Object.assign({}, made, { files: [f("a b.pdf", 1000), f("notes.txt", 20)] }));
  await tick();
  assert.equal(t.panel.uploading(), false);
  assert.deepEqual(t.qa(".xfile").map((li) => li.getAttribute("data-name")), ["a b.pdf", "notes.txt"]);

  // The folder's absolute path and each file's, to give to an agent.
  assert.equal(t.q(".xwhere").hidden, false);
  assert.equal(t.q(".xpath").textContent, SHARED + ID.made);
  t.btn("Copy folder path").click();
  await tick();
  t.btn("Copy path", fileRow(t, "notes.txt")).click();
  await tick();
  t.btn("Copy path", fileRow(t, "a b.pdf")).click();
  await tick();
  assert.deepEqual(t.copied, [SHARED + ID.made, SHARED + ID.made + "/notes.txt", SHARED + ID.made + "/a b.pdf"], "paths are not URL-encoded");
  assert.match(t.q(".xstatus").textContent, /copied/);

  // The next batch gets a folder of its own.
  const again = shortcutPicker(t);
  again.files = [f("c.txt")];
  again.dispatchEvent(makeEvent("change"));
  assert.equal(t.reqs.length, 1, "a second folder");
  assertChange(t.reqs[0], "POST", "/desk-api/transfers");
  assert.equal(JSON.parse(t.reqs[0].init.body).kind, "mount");
  await t.answer(201, xfer({ id: ID.made2, title: sent.title, kind: "mount", access: "both", shared_path: SHARED + ID.made2 }));
  assert.equal(t.xhrs.length, 3);
  assert.equal(t.xhrs[2].url, "/desk-api/transfers/" + ID.made2 + "/files/c.txt");
  t.xhrs[2].reply(200, xfer({ id: ID.made2, title: sent.title, kind: "mount", access: "both", shared_path: SHARED + ID.made2, files: [f("c.txt")] }));
  await tick();
  // Both are in Shared folders, without any session.
  t.btn("← All transfers").click();
  const shared = t.q(".xlist").children.filter((c) => c.localName === "section").find((s) => s.querySelector("h3").textContent === "Shared folders");
  const ids = shared.querySelectorAll(".xcard").map((c) => c.getAttribute("data-transfer"));
  assert.ok(ids.includes(ID.made) && ids.includes(ID.made2), "both new folders are listed");
});

test("Upload files that cannot make its folder uploads nothing and says why", async () => {
  const t = setup();
  await t.openOn([]);
  const input = shortcutPicker(t);
  input.files = [f("a.txt")];
  input.dispatchEvent(makeEvent("change"));
  await t.answer(507, { error: "not enough free space" });
  assert.equal(t.made, 0, "no upload started");
  assert.equal(t.xhrs.length, 0);
  assert.match(t.box.textContent, /not enough free space/);
  assert.equal(t.panel.selected(), "");
  // An expired sign-in.
  input.files = [f("a.txt")];
  input.dispatchEvent(makeEvent("change"));
  await t.answer(401, {});
  assert.equal(t.signedOut, 1);
  assert.equal(t.xhrs.length, 0);
});

test("Upload files: a batch with nothing to upload makes no folder; titles and Sensitive", async () => {
  const t = setup();
  await t.openOn([]);
  const input = shortcutPicker(t);
  // Only refused files: nothing is created, and the reasons are shown.
  input.files = [{ name: "photos", size: 0, folder: true }, f("a/b")];
  input.dispatchEvent(makeEvent("change"));
  assert.equal(t.reqs.length, 0, "no empty folder");
  assert.match(t.box.textContent, /photos is a folder/);
  input.files = Array.from({ length: 51 }, (_, i) => f("f" + i + ".txt"));
  input.dispatchEvent(makeEvent("change"));
  assert.equal(t.reqs.length, 0, "more than 50 at once never starts");
  assert.match(t.box.textContent, /51 files; at most 50/);
  // Several files: a title from the count and the time.
  input.files = [f("a.txt"), f("b.txt")];
  input.dispatchEvent(makeEvent("change"));
  let sent = JSON.parse(t.reqs[0].init.body);
  assert.match(sent.title, /^2 files, \d{4}-\d\d-\d\d \d\d:\d\d$/);
  assert.deepEqual([sent.kind, sent.access, sent.sensitive, sent.ttl_hours], ["mount", "both", false, 336]);
  await t.answer(500, { error: "boom" });
  // One file names the folder; Sensitive keeps it a day at most.
  const sens = t.q("input[name=\"quick_sensitive\"]");
  assert.ok(sens, "a Sensitive choice for the batch");
  sens.checked = true;
  input.files = [f("passport.jpg")];
  input.dispatchEvent(makeEvent("change"));
  sent = JSON.parse(t.reqs[0].init.body);
  assert.deepEqual(sent, { title: "passport.jpg", kind: "mount", access: "both", sensitive: true, ttl_hours: 24 });
});

// ---- one transfer --------------------------------------------------------------------------

test("a link opens its transfer; one the list lacks is read alone; a gone one says so", async () => {
  let t = setup();
  await t.openOn(fixture(), ID.req);
  assert.equal(t.panel.selected(), ID.req);
  assert.equal(t.q(".xdetail").hidden, false);
  assert.equal(t.q(".xlist").hidden, true);
  is(t.doc.activeElement, t.q(".xdtitle"), "the title takes the focus");
  // Back to the list puts the focus on its card.
  t.btn("← All transfers").click();
  assert.equal(t.panel.selected(), "");
  is(t.doc.activeElement, t.card(ID.req));

  t = setup();
  let p = t.panel.open(ID.old);
  await t.answer(200, { transfers: fixture() });
  assert.equal(t.reqs[0].url, "/desk-api/transfers/" + ID.old);
  await t.answer(200, xfer({ id: ID.old, title: "Older", status: "completed" }));
  await p;
  assert.equal(t.panel.selected(), ID.old);

  t = setup();
  p = t.panel.open(ID.old);
  await t.answer(200, { transfers: fixture() });
  await t.answer(404, { error: "not found" });
  await p;
  assert.equal(t.panel.selected(), "");
  assert.match(t.q(".xgone").textContent, /no longer works/);

  // A staging snapshot named by a link is not shown either.
  t = setup();
  p = t.panel.open(ID.stage);
  await t.answer(200, { transfers: [] });
  await t.answer(200, xfer({ id: ID.stage, kind: "download", access: "download", status: "staging", session_id: "s" }));
  await p;
  assert.equal(t.panel.selected(), "");

  // A link that is not an id opens the list.
  t = setup();
  p = t.panel.open("../../etc/passwd");
  await t.answer(200, { transfers: fixture() });
  await p;
  assert.equal(t.reqs.length, 0);
  assert.equal(t.panel.selected(), "");
});

test("an agent's request: rules, Complete only once it is met, and the agent's session", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.req);
  assert.match(t.q(".xdmeta").textContent, /Session billing/, "a request waiting names its session");
  assert.match(t.q(".xrules").textContent, /exactly 2 files/);
  assert.equal(t.q(".xwhere").hidden, true, "no folder path for an agent's transfer");
  const complete = t.btn("Complete");
  assert.equal(complete.disabled, true);
  assert.match(t.q(".xwhy").textContent, /exactly 2 files; it has 0/);
  complete.click();
  assert.equal(t.reqs.length, 0, "a disabled Complete sends nothing");
  assert.equal(t.q(".xdrop").hidden, false);
  // No download from an upload-only request.
  assert.equal(t.q(".xget"), null);
});

test("uploads go one at a time with the CSRF header, show progress and land in the list", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.req);
  const input = t.q(".xdetail input.xpick");
  assert.equal(input.type, "file");
  assert.ok(input.hasAttribute("multiple"));
  input.files = [f("jul.csv", 1000), f("aug.csv", 2000), f("notes.txt", 5)];
  input.dispatchEvent(makeEvent("change"));
  assert.equal(input.value, "", "the picker is cleared for the next pick");
  assert.match(t.q(".xrefused").textContent, /notes\.txt is not an allowed type/);
  assert.equal(t.xhrs.length, 1, "one upload at a time");
  const x = t.xhrs[0];
  assert.equal(x.method, "PUT");
  assert.equal(x.url, "/desk-api/transfers/" + ID.req + "/files/jul.csv");
  assert.equal(x.headers["X-Desk-Request"], "1");
  assert.equal(x.body.name, "jul.csv");
  assert.ok(t.panel.uploading());
  const row = () => t.q(".xqitem[data-status=\"uploading\"]");
  x.progress(500);
  assert.equal(row().querySelector("progress").value, 50);
  assert.match(t.q(".xqtext").textContent, /Uploading 1 of 2/);
  assert.equal(t.btn("Complete").disabled, true);
  x.reply(200, Object.assign(fixture()[2], { files: [f("jul.csv", 1000)] }));
  await tick();
  assert.equal(t.xhrs.length, 2);
  assert.equal(t.xhrs[1].url, "/desk-api/transfers/" + ID.req + "/files/aug.csv");
  t.xhrs[1].reply(200, Object.assign(fixture()[2], { files: [f("jul.csv", 1000), f("aug.csv", 2000)] }));
  await tick();
  assert.equal(t.panel.uploading(), false);
  assert.match(t.q(".xstatus").textContent, /2 files uploaded/);
  assert.deepEqual(t.qa(".xfile").map((li) => li.getAttribute("data-name")), ["jul.csv", "aug.csv"]);
  // The same name again is refused before anything is sent.
  input.files = [f("jul.csv")];
  input.dispatchEvent(makeEvent("change"));
  assert.equal(t.xhrs.length, 2);
  assert.match(t.q(".xrefused").textContent, /never overwritten/);
  // Now Complete is met: one POST, however often it is pressed.
  const complete = t.btn("Complete");
  assert.equal(complete.disabled, false);
  complete.click();
  complete.click();
  assert.equal(t.reqs.length, 1);
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.req + "/complete");
  assert.equal(t.reqs[0].init.body, undefined);
  await t.answer(200, Object.assign(fixture()[2], { status: "completed", files: [f("jul.csv"), f("aug.csv")] }));
  assert.match(t.q(".xstatus").textContent, /complete/);
  assert.equal(t.q(".xdrop").hidden, true, "no uploads after Complete");
  assert.ok(t.qa(".xfile button").every((b) => hiddenUp(b) || b.textContent !== "Remove"), "files stay");
});

test("a failed upload can be retried; Cancel stops one; an upload the server does not confirm fails", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.inbox);
  const input = t.q(".xdetail input.xpick");
  input.files = [f("a.pdf", 10), f("b.pdf", 10), f("c.pdf", 10)];
  input.dispatchEvent(makeEvent("change"));
  t.xhrs[0].reply(507, { error: "not enough free space" });
  await tick();
  assert.match(t.q(".xqitem[data-status=\"failed\"]").textContent, /not enough free space/);
  // b.pdf is uploading now; cancel the waiting c.pdf, then b.pdf.
  assert.equal(t.xhrs.length, 2);
  const labelled = (label) => t.qa(".xqitem button").find((b) => b.getAttribute("aria-label") === label);
  labelled("Cancel c.pdf").click();
  labelled("Cancel b.pdf").click();
  await tick();
  assert.equal(t.xhrs[1].aborted, true);
  assert.equal(t.xhrs.length, 2, "a cancelled upload is not sent");
  assert.equal(t.panel.uploading(), false);
  // Retry a.pdf: the server answers 200 without the file, which is not success.
  t.qa(".xqitem button").find((b) => b.getAttribute("aria-label") === "Retry a.pdf").click();
  assert.equal(t.xhrs.length, 3);
  t.xhrs[2].reply(200, xfer({}));
  await tick();
  assert.match(t.q(".xqitem[data-status=\"failed\"]").textContent, /did not confirm/);
  // An expired sign-in while uploading.
  t.qa(".xqitem button").find((b) => b.getAttribute("aria-label") === "Retry a.pdf").click();
  t.xhrs[3].reply(401, {});
  await tick();
  assert.equal(t.signedOut, 1);
});

test("a folder dropped is refused, not uploaded as an empty file", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.inbox);
  const drop = t.q(".xdrop");
  const over = makeEvent("dragover");
  drop.dispatchEvent(over);
  assert.equal(over.defaultPrevented, true, "the drop zone takes drops");
  drop.dispatchEvent(makeEvent("drop", { dataTransfer: { files: [f("photos", 0), f("a.txt")],
    items: [{ webkitGetAsEntry: () => ({ isDirectory: true }) }, { webkitGetAsEntry: () => ({ isDirectory: false }) }] } }));
  assert.equal(t.xhrs.length, 1);
  assert.equal(t.xhrs[0].url, "/desk-api/transfers/" + ID.inbox + "/files/a.txt");
  assert.match(t.q(".xrefused").textContent, /photos is a folder/);
  // A download snapshot takes no drop.
  const u = setup();
  await u.openOn(fixture(), ID.dl);
  const ev = makeEvent("dragover");
  u.q(".xdrop").dispatchEvent(ev);
  assert.equal(ev.defaultPrevented, false);
  u.q(".xdrop").dispatchEvent(makeEvent("drop", { dataTransfer: { files: [f("x.txt")] } }));
  assert.equal(u.xhrs.length, 0);
});

test("large files have one native download link and no separate download button", async () => {
  const t = setup();
  const files = [{ name: "large file.bin", size: 8 * 1024 * 1024 }];
  await t.openOn([xfer({ id: ID.dl, kind: "download", access: "download", session_id: "s", files })], ID.dl);
  const row = fileRow(t, files[0].name);
  const links = row.querySelectorAll("a");
  assert.equal(links.length, 1);
  assert.equal(hiddenUp(links[0]), false);
  assert.equal(links[0].textContent, "Download");
  assert.equal(links[0].getAttribute("href"), "/desk-api/transfers/" + ID.dl + "/files/large%20file.bin");
  assert.equal(links[0].getAttribute("download"), files[0].name);
  assert.ok(row.querySelectorAll("button").every((b) => !/download/i.test(b.textContent)));
});

test("downloads: one file, several one by one, or one ZIP; Done tells the agent", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.dl);
  assert.equal(t.q(".xdrop").hidden, true, "a snapshot takes no uploads");
  const links = t.qa("a.xget");
  assert.deepEqual(links.map((a) => a.getAttribute("href")), ["/desk-api/transfers/" + ID.dl + "/files/report.html", "/desk-api/transfers/" + ID.dl + "/files/summary.txt"]);
  assert.deepEqual(links.map((a) => a.getAttribute("download")), ["report.html", "summary.txt"]);
  assert.ok(t.qa(".xfile button").every((b) => b.textContent !== "Remove" || hiddenUp(b)), "nothing is removed from a snapshot");
  // All as one ZIP, with no names.
  t.qa(".xdl button")[1].click();
  assert.deepEqual(t.downloads, [["/desk-api/transfers/" + ID.dl + "/zip", ""]]);
  // One picked: one file by its own URL, or a ZIP of it.
  const boxes = t.qa(".xfile input[type=\"checkbox\"]");
  boxes[1].checked = true;
  boxes[1].dispatchEvent(makeEvent("change"));
  t.qa(".xdl button")[1].click();
  assert.deepEqual(t.downloads[1], ["/desk-api/transfers/" + ID.dl + "/zip?name=summary.txt", ""]);
  t.qa(".xdl button")[0].click();
  await new Promise((r) => setTimeout(r, 10));
  assert.deepEqual(t.downloads[2], ["/desk-api/transfers/" + ID.dl + "/files/summary.txt", "summary.txt"]);
  // Search filters the rows; Select all picks the shown ones only.
  const search = t.q("input.xsearch");
  search.value = "REPORT";
  search.dispatchEvent(makeEvent("input"));
  assert.deepEqual(t.qa(".xfile").map((li) => li.getAttribute("data-name")), ["report.html"]);
  const all = t.q(".xall input");
  all.checked = true;
  all.dispatchEvent(makeEvent("change"));
  search.value = "";
  search.dispatchEvent(makeEvent("input"));
  assert.match(t.q(".xall span").textContent, /2 files selected/);
  // Done: one POST.
  const done = t.btn("Done");
  done.click();
  done.click();
  assert.equal(t.reqs.length, 1);
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.dl + "/complete");
  await t.answer(200, Object.assign(fixture()[3], { status: "completed" }));
  assert.equal(t.btn("Done"), undefined);
  assert.equal(t.qa("a.xget").length, 2, "files still download after Done");
});

test("a server that does not confirm Complete changes nothing", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.dl);
  t.btn("Done").click();
  await t.answer(200, Object.assign(fixture()[3], { status: "active" }));
  assert.equal(detailPart(t, "xerr").hidden, false);
  assert.ok(t.btn("Done"), "still to do");
  assert.equal(t.btn("Done").disabled, false, "and pressable again");
});

test("more than 50 files download as one ZIP only", async () => {
  const many = Array.from({ length: 60 }, (_, i) => f("f" + String(i).padStart(2, "0") + ".log"));
  const t = setup();
  await t.openOn([xfer({ id: ID.dl, kind: "download", access: "download", session_id: "s", files: many })], ID.dl);
  const all = t.q(".xall input");
  all.checked = true;
  all.dispatchEvent(makeEvent("change"));
  const [sel, zip] = t.qa(".xdl button");
  assert.equal(sel.disabled, true);
  assert.match(t.q(".xplan").textContent, /one ZIP/);
  sel.click();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(t.downloads.length, 0);
  zip.click();
  assert.deepEqual(t.downloads, [["/desk-api/transfers/" + ID.dl + "/zip", ""]]);
});

test("Delete asks first; Cancel and Escape send nothing; Yes sends one DELETE", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.folder);
  const del = t.btn("Delete", t.q(".xacts"));
  del.click();
  const ask = detailPart(t, "xconfirm");
  assert.equal(ask.hidden, false);
  assert.equal(del.hidden, true);
  is(t.doc.activeElement, ask.querySelectorAll("button")[1], "the focus goes to Cancel");
  ask.querySelectorAll("button")[1].click();
  assert.equal(ask.hidden, true);
  is(t.doc.activeElement, del);
  // Escape in the panel cancels the question and stops there: the panel stays open.
  del.click();
  let reachedPage = 0;
  t.doc.addEventListener("keydown", () => { reachedPage++; });
  const esc = makeEvent("keydown", { key: "Escape" });
  ask.querySelectorAll("button")[1].dispatchEvent(esc);
  assert.equal(ask.hidden, true);
  assert.equal(esc.defaultPrevented, true);
  assert.equal(reachedPage, 0);
  // Without a question open, Escape goes on to the page.
  t.q(".xdtitle").dispatchEvent(makeEvent("keydown", { key: "Escape" }));
  assert.equal(reachedPage, 1);
  assert.equal(t.reqs.length, 0);
  del.click();
  const yes = ask.querySelectorAll("button")[0];
  yes.click();
  yes.click();
  assert.equal(t.reqs.length, 1);
  assertChange(t.reqs[0], "DELETE", "/desk-api/transfers/" + ID.folder);
  assert.equal(yes.textContent, "Deleting…");
  await t.answer(200, { ok: true });
  assert.equal(t.panel.selected(), "");
  assert.equal(t.card(ID.folder), null);
  assert.match(t.q(".xstatus").textContent, /Scratch is deleted/);
});

test("a failed Delete keeps the transfer and says why", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.folder);
  t.btn("Delete", t.q(".xacts")).click();
  detailPart(t, "xconfirm").querySelectorAll("button")[0].click();
  await t.down();
  assert.equal(t.panel.selected(), ID.folder);
  assert.match(detailPart(t, "xerr").textContent, /Could not reach/);
  t.btn("Delete", t.q(".xacts")).click();
  detailPart(t, "xconfirm").querySelectorAll("button")[0].click();
  await t.answer(200, {});
  assert.equal(t.panel.selected(), ID.folder, "an answer without ok is not a deletion");
});

test("Remove takes a file out of a folder after asking", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.folder);
  const row = t.q(".xfile[data-name=\"a.txt\"]");
  const rm = row.querySelectorAll("button").find((b) => b.textContent === "Remove");
  rm.click();
  assert.equal(t.reqs.length, 0);
  row.querySelector(".xconfirm").querySelectorAll("button")[0].click();
  assertChange(t.reqs[0], "DELETE", "/desk-api/transfers/" + ID.folder + "/files/a.txt");
  await t.answer(200, Object.assign(fixture()[1], { files: [f("b.txt", 2048)] }));
  assert.deepEqual(t.qa(".xfile").map((li) => li.getAttribute("data-name")), ["b.txt"]);
});

test("unmounted folders are hidden on every open and recovery excludes agent folders", async () => {
  const t = setup();
  const hidden = Object.assign(fixture()[1], { status: "unmounted" });
  const list = [hidden, Object.assign(agentOthers()[0], { status: "unmounted" })];
  await t.openOn(list);
  assert.equal(t.card(ID.folder), null);
  assert.equal(t.summaries.at(-1).total, 0);
  assert.deepEqual(T.groups(list)[0].items, []);
  assert.ok(t.q(".xempty"));
  t.btn("Show unmounted folders").click();
  assert.ok(t.card(ID.folder));
  assert.equal(t.card(ID.amount), null);
  assert.equal(t.btn("Hide unmounted folders").getAttribute("aria-expanded"), "true");
  const poll = t.panel.refresh();
  await t.answer(200, { transfers: list });
  await poll;
  assert.ok(t.card(ID.folder));
  t.btn("Hide unmounted folders").click();
  assert.equal(t.card(ID.folder), null);
  t.btn("Show unmounted folders").click();
  t.panel.close();
  await t.openOn(list);
  assert.equal(t.card(ID.folder), null);
  assert.ok(t.btn("Show unmounted folders"));
});

test("Done clears the pending badge even when an older list arrives afterwards", async () => {
  const t = setup();
  const download = fixture()[3];
  await t.openOn([download], ID.dl);
  t.btn("Done").click();
  const poll = t.panel.refresh();
  await t.answer(200, { ...download, status: "completed" });
  await t.answer(200, { transfers: [download] });
  await poll;
  assert.equal(t.summaries.at(-1).pending.length, 0);
  t.btn("← All transfers").click();
  assert.equal(t.card(ID.dl), null);
});

test("Unmount hides the folder, keeps files for recovery and ignores a stale refresh", async () => {
  const t = setup();
  await t.openOn(fixture().concat(agentOthers()));
  const stop = t.btn("Unmount");
  assert.equal(t.qa("[data-unmount]").length, 1);
  assert.equal(stop.getAttribute("aria-label"), "Unmount Scratch");
  stop.focus();
  stop.click();
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.folder + "/unmount");
  assert.equal(t.btn("Unmounting…").disabled, true);
  stop.click();
  assert.equal(t.reqs.length, 1);
  const stale = t.panel.refresh();
  await t.answer(200, Object.assign(fixture()[1], { status: "unmounted", shared_path: undefined }));
  await t.answer(200, { transfers: fixture() });
  await stale;
  assert.equal(t.panel.selected(), "");
  assert.equal(t.btn("Unmount"), undefined);
  assert.equal(t.card(ID.folder), null);
  assert.doesNotMatch(t.q(".xlist").textContent, /Scratch/);
  assert.match(t.q(".xstatus").textContent, /Files stay until expiry/);
  assert.equal(t.summaries.at(-1).folders, 1, "only the legacy upload is still active");
  is(t.doc.activeElement, t.btn("Show unmounted folders"));
  t.btn("Show unmounted folders").click();
  assert.match(t.card(ID.folder).textContent, /Unmounted.*2 files/);
  t.card(ID.folder).click();
  assert.ok(t.btn("Mount again"));
  assert.equal(t.btn("Copy link"), undefined);
});

test("failed list unmount is retryable and opening another transfer does not redirect the action", async () => {
  const t = setup();
  await t.openOn(fixture());
  t.btn("Unmount").click();
  await t.answer(409, { error: "busy" });
  assert.match(t.q(".xstatus").textContent, /busy/);
  t.btn("Unmount").click();
  t.card(ID.inbox).click();
  await t.answer(200, Object.assign(fixture()[1], { status: "unmounted" }));
  assert.equal(t.panel.selected(), ID.inbox);
  t.btn("← All transfers").click();
  assert.equal(t.card(ID.folder), null);
  assert.doesNotMatch(t.card(ID.inbox).textContent, /Unmounted/);
});

test("list unmount leaves a folder with uploads in progress alone", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.folder);
  const input = t.q(".xdetail input.xpick");
  input.files = [f("c.txt", 10)];
  input.dispatchEvent(makeEvent("change"));
  t.btn("← All transfers").click();
  t.btn("Unmount").click();
  assert.equal(t.reqs.length, 0);
  assert.ok(t.panel.uploading());
  assert.match(t.q(".xstatus").textContent, /Wait for the uploads/);
});

test("Unmount, then Mount again under a new id; old links stop working", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.folder);
  t.btn("Unmount").click();
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.folder + "/unmount");
  await t.answer(200, Object.assign(fixture()[1], { status: "unmounted", shared_path: undefined }));
  assert.equal(t.panel.selected(), "");
  assert.equal(t.card(ID.folder), null);
  t.btn("Show unmounted folders").click();
  t.card(ID.folder).click();
  assert.equal(t.btn("Unmount"), undefined);
  assert.equal(t.q(".xdrop").hidden, true);
  assert.equal(t.btn("Copy link"), undefined, "no link to an unmounted folder");
  assert.equal(t.q(".xwhere").hidden, true, "no path to an unmounted folder");
  assert.ok(t.qa(".xfile button").every((b) => b.textContent !== "Copy path" || hiddenUp(b)), "nor to its files");
  t.btn("Mount again").click();
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.folder + "/mount");
  await t.answer(200, Object.assign(fixture()[1], { id: ID.moved, status: "active", shared_path: SHARED + ID.moved }));
  assert.deepEqual(t.moved, [[ID.folder, ID.moved]]);
  assert.equal(t.panel.selected(), ID.moved);
  assert.match(t.q(".xstatus").textContent, /new link/);
  assert.equal(t.q(".xpath").textContent, SHARED + ID.moved, "the new folder's path");
  t.btn("← All transfers").click();
  assert.equal(t.card(ID.folder), null);
  assert.ok(t.card(ID.moved));
});

test("Copy link, Copy folder path and Copy path use the clipboard, or show the text to copy by hand", async () => {
  let t = setup();
  // A legacy upload without shared_path: the inbox path from its id.
  await t.openOn(fixture().map((x) => x.id === ID.inbox ? Object.assign(x, { files: [f("tax.pdf", 9)] }) : x), ID.inbox);
  assert.equal(t.q(".xwhere").hidden, false);
  assert.equal(t.q(".xpath").textContent, INBOX + ID.inbox);
  t.btn("Copy folder path").click();
  t.btn("Copy link").click();
  t.btn("Copy path", t.q(".xfile[data-name=\"tax.pdf\"]")).click();
  await tick();
  assert.deepEqual(t.copied, [INBOX + ID.inbox, ORIGIN + "/desktop?transfer=" + ID.inbox, INBOX + ID.inbox + "/tax.pdf"]);
  assert.equal(t.q(".xmanual").hidden, true);
  // A shared folder: the absolute path the gateway gave, for the folder and each file.
  t.btn("← All transfers").click();
  t.card(ID.folder).click();
  assert.equal(t.q(".xpath").textContent, SHARED + ID.folder);
  t.btn("Copy folder path").click();
  t.btn("Copy path", t.q(".xfile[data-name=\"b.txt\"]")).click();
  await tick();
  assert.deepEqual(t.copied.slice(3), [SHARED + ID.folder, SHARED + ID.folder + "/b.txt"]);
  // An agent's transfer has a link but no path, for the transfer or its files.
  t.btn("← All transfers").click();
  t.card(ID.dl).click();
  assert.equal(t.q(".xwhere").hidden, true);
  assert.ok(t.btn("Copy link"));
  assert.ok(t.qa(".xfile button").every((b) => b.textContent !== "Copy path" || hiddenUp(b)));
  // A clipboard that refuses: the text is shown, read-only and focused.
  t = setup({ clipboard: { writeText: () => Promise.reject(new Error("denied")) } });
  await t.openOn(fixture(), ID.inbox);
  t.btn("Copy folder path").click();
  await tick();
  const manual = t.q(".xmanual");
  assert.equal(manual.hidden, false);
  const text = manual.querySelector("input");
  assert.equal(text.value, INBOX + ID.inbox);
  assert.ok(text.hasAttribute("readonly"));
  is(t.doc.activeElement, text);
  t.btn("Hide", manual).click();
  assert.equal(manual.hidden, true);
  is(t.doc.activeElement, t.btn("Copy folder path"));
  // A file's path too.
  t.btn("← All transfers").click();
  t.card(ID.folder).click();
  t.btn("Copy path", t.q(".xfile[data-name=\"a.txt\"]")).click();
  await tick();
  assert.equal(t.q(".xmanual").hidden, false);
  assert.equal(t.q(".xmanual input").value, SHARED + ID.folder + "/a.txt");
  // No clipboard at all.
  t = setup({ clipboard: null });
  await t.openOn(fixture(), ID.inbox);
  t.btn("Copy link").click();
  assert.equal(t.q(".xmanual").hidden, false);
});

test("a legacy personal upload is a Shared folder that still uploads and completes", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.inbox);
  assert.doesNotMatch(t.q(".xdmeta").textContent, /AoE session/);
  const input = t.q(".xdetail input.xpick");
  input.files = [f("w2.pdf", 10)];
  input.dispatchEvent(makeEvent("change"));
  assert.equal(t.xhrs[0].url, "/desk-api/transfers/" + ID.inbox + "/files/w2.pdf");
  t.xhrs[0].reply(200, xfer({ files: [f("w2.pdf", 10)] }));
  await tick();
  const complete = t.btn("Complete");
  assert.equal(complete.disabled, false);
  complete.click();
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.inbox + "/complete");
  await t.answer(200, xfer({ status: "completed", files: [f("w2.pdf", 10)] }));
  assert.match(t.q(".xstatus").textContent, /is complete; its files are read-only/);
  assert.equal(t.q(".xdrop").hidden, true);
  assert.equal(t.q(".xpath").textContent, INBOX + ID.inbox, "a completed folder keeps its path");
  assert.ok(t.btn("Copy path", t.q(".xfile[data-name=\"w2.pdf\"]")), "and its files theirs");
  // Still listed under Shared folders.
  t.btn("← All transfers").click();
  const shared = t.q(".xlist").children.filter((c) => c.localName === "section").find((s) => s.querySelector("h3").textContent === "Shared folders");
  assert.ok(shared.querySelector(`.xcard[data-transfer="${ID.inbox}"]`));
});

// A real XMLHttpRequest fires abort synchronously inside abort(), as the fake does.
test("Delete cancels the transfer's uploads", async () => {
  const t = setup();
  await t.openOn(fixture(), ID.inbox);
  const input = t.q(".xdetail input.xpick");
  input.files = [f("a.pdf"), f("b.pdf")];
  input.dispatchEvent(makeEvent("change"));
  assert.equal(t.panel.uploading(), true);
  t.btn("Delete", t.q(".xacts")).click();
  detailPart(t, "xconfirm").querySelectorAll("button")[0].click();
  await t.answer(200, { ok: true });
  assert.equal(t.xhrs[0].aborted, true);
  assert.equal(t.panel.uploading(), false);
  assert.equal(t.xhrs.length, 1, "the waiting one is never sent");
});

// ---- what the script may do ----------------------------------------------------------------

test("the script builds text only, keeps nothing in storage and names no session or path in a request", () => {
  const src = fs.readFileSync(path.join(__dirname, "..", "desktop-transfers.js"), "utf8");
  for (const bad of [/innerHTML|outerHTML|insertAdjacentHTML|document\.write/, /\beval\(|new Function\(/, /localStorage|sessionStorage|indexedDB/,
    /window\.confirm|\balert\(/, /X-File-Session/i, /\/control\//, /console\./, /postMessage/, /\.\.\/|file:\/\//]) {
    assert.ok(!bad.test(src), "the script has " + bad);
  }
  // Every change goes through change(), which sets the CSRF header; uploads set it on the XHR.
  assert.equal((src.match(/\bmethod:/g) || []).length, 1, "one place sends a method: change()");
  assert.ok((src.match(/change\("(POST|DELETE)"/g) || []).length >= 5);
  assert.match(src, /x\.setRequestHeader\(CSRF_HEADER, "1"\)/);
  assert.doesNotMatch(src, /(^|[^.\w])fetch\(|new XMLHttpRequest/, "requests go through the fetch and xhr the page gives");
  // The page inlines it in a <script>: nothing in it may close the element.
  assert.doesNotMatch(src.toLowerCase(), /<\/script|<!--/);
});

test("publication time takes precedence over staging time and labels the session", async () => {
  const items = fixture();
  const dl = items.find((t) => t.id === ID.dl);
  dl.published_at = NOW;
  assert.deepEqual(T.summarize(items).pending.map((x) => x.id), [ID.dl, ID.req]);
  const t = setup();
  await t.openOn(items);
  assert.match(t.card(ID.dl).textContent, /Latest/);
  assert.match(t.card(ID.dl).querySelector(".xtime").textContent, /^Published .+\d/);
  assert.equal(t.card(ID.dl).querySelector(".xsession strong").textContent, "billing");
  assert.match(t.card(ID.req).querySelector(".xtime").textContent, /^Requested /);
});

test("native download clears only its own badge after all bytes were served", async () => {
  const timers = [];
  const t = setup({ schedule: f => timers.push(f) });
  await t.openOn(fixture(), ID.dl);
  timers.shift()();
  await t.answer(200, { served: false });
  t.q("a.xget").click();
  assert.equal(t.reqs.length, 0);
  timers.shift()();
  assert.equal(t.reqs[0].url, "/desk-api/transfers/" + ID.dl + "/delivery");
  await t.answer(200, { served: false });
  assert.equal(t.reqs.length, 0);
  t.btn("← All transfers").click();
  t.card(ID.req).click();
  timers.shift()();
  await t.answer(200, { served: true });
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.dl + "/complete");
  await t.answer(200, Object.assign(fixture()[3], { status: "completed" }));
  assert.equal(t.panel.selected(), ID.req);
  assert.equal(t.summaries.at(-1).pending.length, 1);
  assert.equal(timers.length, 0);
});

test("manual Done supersedes outstanding ZIP checks and repeated clicks", async () => {
  const timers = [];
  const t = setup({ schedule: f => timers.push(f) });
  await t.openOn(fixture(), ID.dl);
  timers.shift()();
  await t.answer(200, { served: false });
  t.q("a.xget").click();
  t.qa(".xdl button")[1].click();
  timers.shift()();
  timers.shift()();
  assert.equal(t.reqs.length, 1);
  t.btn("Done").click();
  await t.answer(200, { served: true });
  assert.equal(t.reqs.length, 1);
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.dl + "/complete");
  await t.answer(200, Object.assign(fixture()[3], { status: "completed" }));
  t.q("a.xget").click();
  assert.equal(timers.length, 0);
});

test("shared folder downloads do not schedule Done", async () => {
  const timers = [];
  const t = setup({ schedule: f => timers.push(f) });
  await t.openOn([fixture()[1]], ID.folder);
  t.q("a.xget").click();
  assert.equal(timers.length, 0);
});

test("a fresh page reconciles a served download and retries a lost Done on refresh", async () => {
  const timers = [];
  const t = setup({ schedule: f => timers.push(f) });
  const list = fixture();
  await t.openOn(list);
  assert.equal(timers.length, 1, "only the active agent download is eligible");
  timers.shift()();
  assert.equal(t.reqs[0].url, "/desk-api/transfers/" + ID.dl + "/delivery");
  await t.answer(200, { served: true });
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.dl + "/complete");
  await t.down();
  assert.equal(t.summaries.at(-1).pending.length, 2, "the failed POST did not hide the request");
  t.panel.refresh();
  await t.answer(200, { transfers: list });
  timers.shift()();
  await t.answer(200, { served: true });
  assertChange(t.reqs[0], "POST", "/desk-api/transfers/" + ID.dl + "/complete");
  await t.answer(200, { ...list[3], status: "completed" });
  assert.deepEqual(t.summaries.at(-1).pending.map(x => x.id), [ID.req]);
  assert.equal(t.card(ID.dl), null);
  assert.equal(timers.length, 0);
});

test("a partial delivery waits without starting a polling loop on page load", async () => {
  const timers = [];
  const t = setup({ schedule: f => timers.push(f) });
  await t.openOn(fixture());
  timers.shift()();
  await t.answer(200, { served: false });
  assert.equal(t.reqs.length, 0);
  assert.equal(timers.length, 0);
  assert.ok(t.card(ID.dl));
});

test("two desktops reconciling the same receipt converge after a conflict", async () => {
  const timers = [];
  const t = setup({ schedule: f => timers.push(f) });
  await t.openOn(fixture(), ID.dl);
  timers.shift()();
  await t.answer(200, { served: true });
  await t.answer(409, { error: "transfer cannot be completed" });
  assert.equal(t.reqs[0].url, "/desk-api/transfers");
  const list = fixture();
  list[3].status = "completed";
  await t.answer(200, { transfers: list });
  assert.equal(t.btn("Done"), undefined);
  assert.equal(t.summaries.at(-1).pending.length, 1);
  assert.equal(timers.length, 0);
});

test("a toolbar refresh clears delivered requests before the panel has ever opened", async () => {
  const timers = [];
  const t = setup({ schedule: f => timers.push(f) });
  t.panel.refresh();
  await t.answer(200, { transfers: fixture() });
  timers.shift()();
  await t.answer(200, { served: true });
  await t.answer(200, { ...fixture()[3], status: "completed" });
  assert.equal(t.panel.isOpen(), false);
  assert.deepEqual(t.summaries.at(-1).pending.map(x => x.id), [ID.req]);
});
