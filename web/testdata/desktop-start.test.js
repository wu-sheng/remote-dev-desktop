// Tests of where the desktop page (../desktop.html) goes as it starts. HAProxy sends a browser
// that opens "/" to "/desktop#/". Browser tabs and installed Windows apps stay there. Other installed apps go
// on to the plain dashboard, at "/?plain", without a cookie. The page's own code runs on a fake
// location, history and media query. Nothing is fetched. Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const T = require("../desktop-transfers.js");

const ORIGIN = "https://desk.example";
const html = fs.readFileSync(path.join(__dirname, "..", "desktop.html"), "utf8");
// The page's script from its dashboard path helpers to the frame's first address.
const src = html.match(/\n( {2}function enc\(p\)[\s\S]*?\n {2}unframe\.href = bare\(start\);\n)/)[1];

// Opens the page at href. o.app is an installed app (display-mode: standalone), o.ios an iPhone
// home-screen app (navigator.standalone), o.cookie what document.cookie holds.
function open(href, o) {
  o = o || {};
  const u = new URL(href);
  const replaced = [], cookies = [];
  const location = { href: u.href, origin: u.origin, pathname: u.pathname, search: u.search, hash: u.hash,
    replace(to) { replaced.push(to); } };
  const history = { state: null, replaceState() {} };
  const navigator = { standalone: o.ios === true ? true : undefined, ...o.navigator };
  const matchMedia = (q) => ({ matches: q === "(display-mode: standalone)" && o.app === true });
  const document = { get cookie() { return o.cookie || ""; }, set cookie(v) { cookies.push(v); } };
  const frame = {}, unframe = {};
  new Function("location", "history", "navigator", "matchMedia", "document", "T", "frame", "unframe", src)(
    location, history, navigator, matchMedia, document, T, frame, unframe);
  return { replaced, cookies, frame: frame.src, unframe: unframe.href };
}

test("a browser tab at the site's root stays on the desktop, with Full screen at /?plain", () => {
  for (const cookie of ["", "desk_plain=1", "aoe_sess=x; desk_plain=1"]) {
    const r = open(ORIGIN + "/desktop#/", { cookie });
    assert.deepEqual(r.replaced, [], cookie);
    assert.equal(r.frame, ORIGIN + "/", cookie);
    assert.equal(r.unframe, ORIGIN + "/?plain", cookie);
    assert.deepEqual(r.cookies, [], cookie);
  }
});

test("Windows Open in app keeps the desktop toolbar and leaves plain mode to Full screen", () => {
  for (const navigator of [
    { userAgentData: { platform: "Windows" } },
    { platform: "Win32" },
    { userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/143.0" },
  ]) {
    const r = open(ORIGIN + "/desktop#/", { app: true, navigator, cookie: "desk_plain=1" });
    assert.deepEqual(r.replaced, []);
    assert.equal(r.frame, ORIGIN + "/");
    assert.equal(r.unframe, ORIGIN + "/?plain");
    assert.deepEqual(r.cookies, []);
  }
});

test("other installed apps keep the plain dashboard at /?plain and set no cookie", () => {
  for (const o of [{ app: true, navigator: { userAgentData: { platform: "Android" } } }, { ios: true }, { app: true, cookie: "desk_plain=1" }]) {
    const r = open(ORIGIN + "/desktop#/", o);
    assert.deepEqual(r.replaced, [ORIGIN + "/?plain"], JSON.stringify(o));
    assert.deepEqual(r.cookies, [], JSON.stringify(o));
    assert.equal(r.frame, undefined, "the page leaves before it loads the frame");
  }
});

test("in the installed app, other dashboard pages and transfer links stay in the desktop", () => {
  const session = ORIGIN + "/session/a1a1a1a1a1a1a1a1";
  for (const [href, frame, unframe] of [
    [ORIGIN + "/desktop#/session/a1a1a1a1a1a1a1a1", session, session],
    [ORIGIN + "/desktop", ORIGIN + "/", ORIGIN + "/?plain"],
    [ORIGIN + "/desktop?transfer=" + "c".repeat(32) + "#/", ORIGIN + "/", ORIGIN + "/?plain"],
  ]) {
    const r = open(href, { app: true });
    assert.deepEqual(r.replaced, [], href);
    assert.deepEqual(r.cookies, [], href);
    assert.equal(r.frame, frame, href);
    assert.equal(r.unframe, unframe, href);
  }
});

test("desktop.html neither sets nor reads a cookie", () => {
  assert.doesNotMatch(html, /document\.cookie|desk_plain/);
});

// Run the login page's actual return logic with a browser-style redirect URL.
const login = fs.readFileSync(path.join(__dirname, "..", "login.html"), "utf8");
const target = login.match(/  function target\(\) \{[\s\S]*?\n  \}/)[0];
function afterLogin(path) {
  const location = new URL(path, ORIGIN);
  return new Function("location", "params", target + "\nreturn target();")(location, location.searchParams);
}

test("sign-in restores the desktop fragment carried by a redirect or provided in next", () => {
  const hash = "#/session/a1a1a1a1a1a1a1a1?tab=a%2520b";
  const dest = "/desktop" + hash;
  assert.equal(afterLogin("/login?next=%2Fdesktop" + hash), ORIGIN + dest);
  assert.equal(afterLogin("/login?next=" + encodeURIComponent(dest) + "#/session/other"), ORIGIN + dest);
  assert.equal(afterLogin("/login?next=%2F"), ORIGIN + "/desktop#/");
  assert.equal(afterLogin("/login?next=%2F%3Fplain"), ORIGIN + "/?plain");
  assert.equal(afterLogin("/login?next=%2Fdemo%2Fsite%2Fid" + hash), ORIGIN + "/demo/site/id");
  for (const bad of ["https://other.example/session", "//other.example", "/login", "/logout"]) {
    assert.equal(afterLogin("/login?next=" + encodeURIComponent(bad) + hash), ORIGIN + "/desktop#/");
  }
});
