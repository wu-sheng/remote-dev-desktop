// Tests of the File Transfers panel's upload rules (../desktop-transfers.js) for bulk requests:
// the gateway holds at most 50 files per upload request, so a request with max_files above 50
// is also met by one .zip archive, and one with min_files above 50 only by that .zip. Also the
// ZIP suggestion above 10 files, and file names that are Object.prototype properties.
// Pure helpers only: nothing is fetched. Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const X = require("../desktop-transfers.js");

function req(o) {
  return Object.assign({ id: "a".repeat(32), kind: "upload", session_id: "s1", status: "active", access: "upload", files: [] }, o);
}
function named(n, prefix, ext) {
  return Array.from({ length: n }, (_, i) => ({ name: (prefix || "f") + i + (ext || ".txt"), size: 1 }));
}

test("limits caps upload requests at 50 and marks bulk and zip-only requests", () => {
  assert.deepEqual(X.limits(req({ max_files: 20 })), { min: 1, max: 20, cap: 20, bulk: false, zipOnly: false, exts: [] });
  const b = X.limits(req({ max_files: 200 }));
  assert.equal(b.cap, 50); assert.equal(b.bulk, true); assert.equal(b.zipOnly, false);
  const z = X.limits(req({ min_files: 60, max_files: 200 }));
  assert.equal(z.cap, 50); assert.equal(z.zipOnly, true);
  // A request that does not take .zip gets no relaxation.
  assert.equal(X.limits(req({ max_files: 200, extensions: ["csv"] })).bulk, false);
  // No max_files: the gateway's default, raised to min_files.
  assert.equal(X.limits(req({ min_files: 60 })).max, 60);
  assert.equal(X.limits(req({ min_files: 60 })).zipOnly, true);
});

test("rulesText shows the counts and the ZIP requirement", () => {
  assert.equal(X.rulesText(req({ max_files: 20 })), "up to 20 files");
  assert.equal(X.rulesText(req({ min_files: 5, max_files: 200 })), "5 to 50 files, or one .zip archive holding up to 200 files");
  assert.equal(X.rulesText(req({ min_files: 60, max_files: 200 })), "one .zip archive holding 60 to 200 files (more than 50 files go only in a .zip)");
  assert.equal(X.rulesText(req({ min_files: 100, max_files: 100, extensions: ["zip", "csv"] })),
    "one .zip archive holding exactly 100 files (more than 50 files go only in a .zip) · .zip, .csv only");
});

test("zipAllowed follows the gateway's count rules", () => {
  assert.equal(X.zipAllowed(req({ max_files: 200 })), true);
  assert.equal(X.zipAllowed(req({ min_files: 60, max_files: 200 })), true);
  assert.equal(X.zipAllowed(req({ min_files: 60, max_files: 200, files: named(1) })), false);
  assert.equal(X.zipAllowed(req({ min_files: 60, max_files: 200 }), 1), false, "a queued file counts");
  // max_files <= 50: a .zip is one file, so it must fit min..max as one.
  assert.equal(X.zipAllowed(req({ min_files: 3, max_files: 20 })), false);
  assert.equal(X.zipAllowed(req({ min_files: 3, max_files: 20, files: named(2) })), true);
  assert.equal(X.zipAllowed(req({ max_files: 20, files: named(20) })), false);
  assert.equal(X.zipAllowed(req({ max_files: 200, extensions: ["csv"] })), false);
});

test("planUpload caps a bulk request at 50 entries and points to one .zip", () => {
  const t = req({ max_files: 200, files: named(45, "old") });
  const p = X.planUpload(t, named(10));
  assert.equal(p.ok.length, 0);
  assert.match(p.blocked, /at most 50 files, or one \.zip archive holding up to 200 files; with these it would have 55/);
  assert.match(p.archive, /only file/);
  assert.equal(X.planUpload(req({ max_files: 200 }), named(51)).blocked, "That is 51 files; at most 50 go at once.");
  assert.match(X.planUpload(req({ max_files: 200 }), named(51)).archive, /one \.zip archive/);
});

test("planUpload takes only a single .zip when min_files is above 50", () => {
  const t = req({ min_files: 60, max_files: 200 });
  const p = X.planUpload(t, [{ name: "a.csv" }, { name: "all.ZIP" }]);
  assert.deepEqual(p.ok.map((f) => f.name), ["all.ZIP"]);
  assert.equal(p.refused.length, 1);
  assert.match(p.refused[0].reason, /not a \.zip archive; this request takes one \.zip holding 60 to 200 files/);
  const two = X.planUpload(t, [{ name: "a.zip" }, { name: "b.zip" }]);
  assert.equal(two.ok.length, 0);
  assert.match(two.blocked, /one \.zip archive only/);
  assert.match(X.planUpload(t, [{ name: "b.zip" }], ["a.zip"]).blocked, /one \.zip archive only/);
  assert.match(X.planUpload(t, []).hint, /needs one \.zip archive holding 60 to 200 files; other files are refused/);
});

test("max_files of 50 or less gets no ZIP relaxation", () => {
  const t = req({ max_files: 20, files: named(15, "old") });
  const p = X.planUpload(t, named(6));
  assert.equal(p.ok.length, 0);
  assert.match(p.blocked, /^This takes at most 20 files; with these it would have 21\./);
  assert.equal(X.completeProblem(req({ min_files: 5, max_files: 20, files: [{ name: "all.zip" }] })), "It needs at least 5 files; it has 1.");
});

test("planUpload suggests a ZIP above 10 files when one would do", () => {
  assert.match(X.planUpload(req({ max_files: 200 }), named(11)).suggest, /one \.zip archive/);
  assert.equal(X.planUpload(req({ max_files: 200 }), named(10)).suggest, "");
  assert.equal(X.planUpload(req({ max_files: 50, extensions: ["txt"] }), named(11)).suggest, "", "no .zip allowed");
  assert.equal(X.planUpload(req({ max_files: 200 }), named(11)).ok.length, 11, "the files still go");
  assert.match(X.planUpload(req({ max_files: 50, files: named(1) }), []).hint, /More than 10 files go more easily as one \.zip/);
  assert.doesNotMatch(X.planUpload(req({ max_files: 50, extensions: ["txt"] }), []).hint, /\.zip/);
});

test("drop hint gives the room and the bulk ZIP option", () => {
  const h = X.planUpload(req({ max_files: 200, files: named(5) }), [], ["q.txt"]).hint;
  assert.match(h, /^Up to 50 files at a time · room for 44 more\. Or send everything, up to 200 files, as one \.zip archive on its own/);
  assert.match(X.planUpload(req({ max_files: 20 }), []).hint, /^Up to 20 files at a time · room for 20 more\./);
});

test("a shared folder holds at most 50 files by default and shows the room left", () => {
  const m = (o) => req(Object.assign({ kind: "mount", session_id: "", access: "both" }, o));
  assert.equal(X.limits(m({})).max, 50);
  assert.equal(X.limits(m({})).cap, 50);
  assert.match(X.planUpload(m({ files: named(45) }), []).hint, /^Up to 50 files at a time · room for 5 more\./);
  const p = X.planUpload(m({ files: named(45) }), named(6, "g"));
  assert.match(p.blocked, /at most 50 files; with these it would have 51/);
  assert.equal(p.ok.length, 0);
  assert.equal(X.planUpload(m({ files: named(45) }), named(5, "g")).ok.length, 5);
});

test("completeProblem accepts one .zip for bulk requests only", () => {
  assert.equal(X.completeProblem(req({ min_files: 60, max_files: 200, files: [{ name: "all.zip" }] })), "");
  assert.equal(X.completeProblem(req({ min_files: 60, max_files: 200, files: named(55) })),
    "It needs one .zip archive holding 60 to 200 files; it has 55 files. Remove the others first.");
  assert.equal(X.completeProblem(req({ min_files: 60, max_files: 200, files: [{ name: "a.csv" }] })),
    "It needs one .zip archive holding 60 to 200 files; it has 1 file.");
  assert.equal(X.completeProblem(req({ min_files: 5, max_files: 200, files: [{ name: "all.zip" }] })), "");
  assert.equal(X.completeProblem(req({ min_files: 5, max_files: 200, files: named(3) })), "It needs at least 5 files, or one .zip archive; it has 3.");
  assert.equal(X.completeProblem(req({ min_files: 5, max_files: 200, files: named(20) })), "");
});

test("file names like __proto__ and constructor are compared as names", () => {
  const p = X.planUpload(req({}), [{ name: "constructor" }, { name: "__proto__" }, { name: "toString" }, { name: "hasOwnProperty" }]);
  assert.deepEqual(p.refused, []);
  assert.equal(p.ok.length, 4);
  const again = X.planUpload(req({ files: [{ name: "__proto__" }] }), [{ name: "__proto__" }, { name: "constructor" }, { name: "constructor" }]);
  assert.deepEqual(again.refused.map((r) => r.reason), ["is already there; files are never overwritten", "is picked twice"]);
  assert.deepEqual(again.ok.map((f) => f.name), ["constructor"]);
  assert.deepEqual(X.planUpload(req({}), [{ name: "valueOf" }], ["valueOf"]).refused[0].reason, "is already in the upload list");
});

test("a download snapshot of more than 50 files downloads only as a ZIP, even one file", () => {
  const snap = (n) => req({ kind: "download", access: "download", files: named(n) });
  assert.equal(X.zipOnlyDownload(snap(51)), true);
  assert.equal(X.zipOnlyDownload(snap(50)), false);
  assert.equal(X.zipOnlyDownload(req({ kind: "mount", access: "both", files: named(60) })), false);
  assert.equal(X.zipOnlyDownload(req({ kind: "upload", files: named(60) })), false);
  assert.equal(X.downloadPlan(1, X.zipOnlyDownload(snap(51))), "zip-only");
  assert.equal(X.downloadPlan(0, true), "none");
  assert.equal(X.downloadPlan(1, X.zipOnlyDownload(snap(50))), "single");
  assert.equal(X.downloadPlan(1), "single");
  assert.equal(X.downloadPlan(11), "suggest-zip");
  assert.equal(X.downloadPlan(51), "zip-only");
});
