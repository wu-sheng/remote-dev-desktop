// Tests of the System panel's chart pointer (../desktop-system.js): pointing at a chart picks
// the nearest actual sample and shows its time and exact values with a cursor; leaving, gaps,
// no data, Escape, closing and refreshes take it away or keep it on its sample. Also the CPU
// scale notes. Fake DOM, nothing fetched. Run: node --test web/testdata/system-hover.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const S = require("../desktop-system.js");
const { Window, makeEvent, tick } = require("./fakedom.js");

const KiB = 1024, MiB = 1024 * KiB, GiB = 1024 * MiB;
const T0 = Date.parse("2026-12-12T00:00:00Z");
const hms = (ms) => { const d = new Date(ms), p = (n) => String(n).padStart(2, "0"); return p(d.getHours()) + ":" + p(d.getMinutes()) + ":" + p(d.getSeconds()); };

function sample(seq, t, o) {
  return Object.assign({
    seq, t,
    cpu: { used: 10 + seq + 0.3456, iowait: 1.254, steal: 0 },
    memory: { total: 64 * GiB, available: 40 * GiB, used: 24 * GiB + 123456789, swap_total: 0, swap_used: 0 },
    disk: { read: 176312, write: 512 },
    net: { receive: 100 * KiB, transmit: 50 * KiB },
    fs: { "/": 17.123, "/boot": 9.3 },
  }, o || {});
}
function report(samples, o) {
  return Object.assign({
    run: "r1", every_seconds: 5, window_seconds: 900, now: samples[samples.length - 1].t,
    host: { cpus: 16, load: [0.77, 0.6, 0.89], uptime_seconds: 1000 },
    counted: { disks: ["sda"], interfaces: ["ens4"] },
    filesystems: [{ mount: "/", type: "ext4", source: "/dev/root", size: 969 * GiB, used: 160 * GiB, free: 806 * GiB }],
    samples,
  }, o);
}

function setup() {
  const win = new Window({ path: "/desktop" }), doc = win.document, box = doc.createElement("div");
  doc.body.appendChild(box);
  const c = { pending: new Map(), next: 1, now: T0 };
  c.setTimeout = (fn, ms) => { const id = c.next++; c.pending.set(id, { fn, ms }); return id; };
  c.clearTimeout = (id) => { c.pending.delete(id); };
  c.fire = () => { const [id, tm] = [...c.pending.entries()][0]; c.pending.delete(id); c.now += tm.ms; tm.fn(); };
  const t = { win, doc, box, c, reqs: [] };
  t.panel = S.createSystemPanel({
    doc, container: box, getJSON: (url) => new Promise((resolve) => { t.reqs.push({ url, resolve }); }),
    now: () => c.now, hidden: () => false, setTimeout: c.setTimeout, clearTimeout: c.clearTimeout,
  });
  t.answer = async (body) => { t.reqs.shift().resolve(body); await tick(); };
  t.card = (id) => box.querySelector(`[data-card="${id}"]`);
  // Each plot is laid out 900 px wide, so on the 15-minute axis one pixel is one second.
  t.plot = (id) => { const p = t.card(id).querySelector(".sysplot"); p._rect = { left: 0, top: 0, width: 900, height: 120 }; return p; };
  t.tip = (id) => t.card(id).querySelector(".systip");
  t.cursor = (id) => t.card(id).querySelector(".syscursor");
  t.move = (id, x, type) => t.plot(id).dispatchEvent(makeEvent("pointermove", { clientX: x, pointerType: type || "mouse" }));
  t.ev = (id, type, init) => t.plot(id).dispatchEvent(makeEvent(type, Object.assign({ pointerType: "mouse" }, init)));
  t.key = (id, key) => { const e = makeEvent("keydown", { key }); t.plot(id).dispatchEvent(e); return e; };
  t.rows = (id) => t.tip(id).querySelectorAll("li").map((li) => li.textContent);
  return t;
}
// Samples at T0, +5 s, +10 s and +15 s (now): on the plot, x = 885, 890, 895 and 900.
async function opened() {
  const t = setup();
  t.panel.open();
  await t.answer(report([sample(1, T0), sample(2, T0 + 5000), sample(3, T0 + 10000), sample(4, T0 + 15000)]));
  return t;
}

test("exact values: percentages to 2 decimals, sizes and rates with their whole bytes", () => {
  assert.deepEqual(S.exactPercent(12.3456), ["12.35%", ""]);
  assert.deepEqual(S.exactPercent(0), ["0%", ""]);
  assert.deepEqual(S.exactPercent(null), ["—", ""]);
  assert.deepEqual(S.exactBytes(512, "/s"), ["512 B/s", ""]);
  assert.deepEqual(S.exactBytes(176312, "/s"), ["172.18 KiB/s", "176,312 B/s"]);
  assert.deepEqual(S.exactBytes(1000 * KiB, ""), ["1000.00 KiB", "1,024,000 B"], "the exact unit, not rounded up");
  assert.deepEqual(S.exactBytes(-1, ""), ["—", ""]);
  assert.equal(S.cpuScaleNote(16), "100% = all 16 vCPUs");
  assert.equal(S.cpuScaleNote(1), "100% = 1 vCPU");
  for (const bad of [undefined, null, 0, NaN, "16"]) assert.equal(S.cpuScaleNote(bad), "100% = all vCPUs", String(bad));
});

test("the CPU chart says what 100% is; top processes say 100% is one vCPU", async () => {
  const t = await opened();
  assert.equal(t.card("cpu").querySelector(".sysmeta").textContent, "100% = all 16 vCPUs · load 0.77 0.60 0.89");
  t.c.fire();
  await t.answer(report([sample(5, T0 + 20000)], { host: {} }));
  assert.equal(t.card("cpu").querySelector(".sysmeta").textContent, "100% = all vCPUs", "no CPU count: a safe fallback");
  const p = t.card("processes");
  assert.equal(p.querySelector(".sysmeta").textContent, "by CPU or memory, on demand · CPU 100% = 1 vCPU");
  assert.equal(p.querySelectorAll("th")[1].title, "100% = 1 vCPU");
});

test("hovering picks the nearest actual sample: its time, exact values and a cursor", async () => {
  const t = await opened();
  assert.equal(t.tip("cpu").hidden, true);
  assert.equal(t.cursor("cpu").getAttribute("display"), "none");
  assert.equal(t.plot("cpu").getAttribute("tabindex"), "0");
  t.move("cpu", 891.4); // nearest is the sample at +5 s, not a value between samples
  assert.equal(t.tip("cpu").hidden, false);
  assert.equal(t.tip("cpu").getAttribute("aria-hidden"), "true");
  assert.equal(t.tip("cpu").querySelector(".systiph").textContent, hms(T0 + 5000) + "100% = all 16 vCPUs");
  assert.deepEqual(t.rows("cpu"), ["Used12.35%", "I/O wait1.25%", "Steal0%"]);
  assert.equal(t.cursor("cpu").getAttribute("x1"), String(Math.round(890 / 900 * 300 * 100) / 100));
  assert.equal(t.cursor("cpu").getAttribute("display"), null);
  // Every chart reads, in its units.
  t.move("disk", 900);
  assert.deepEqual(t.rows("disk"), ["Read172.18 KiB/s176,312 B/s", "Write512 B/s"]);
  assert.equal(t.tip("cpu").hidden, true, "one chart's pick at a time");
  t.move("memory", 885);
  assert.deepEqual(t.rows("memory"), ["Used24.11 GiB25,893,260,565 B"]);
  t.move("net", 885);
  assert.deepEqual(t.rows("net"), ["Receive100.00 KiB/s102,400 B/s", "Transmit50.00 KiB/s51,200 B/s"]);
  t.move("fs", 885);
  assert.deepEqual(t.rows("fs"), ["/17.12%"]);
  // The mouse leaving takes it away.
  t.ev("fs", "pointerleave");
  assert.equal(t.tip("fs").hidden, true);
  assert.equal(t.tip("fs").childNodes.length, 0);
  assert.equal(t.cursor("fs").getAttribute("display"), "none");
  assert.equal(t.reqs.length, 0, "pointing reads nothing");
});

test("nothing is picked in a gap, before the first sample, or without data", async () => {
  const t = setup();
  t.panel.open();
  // A stall: nothing between +5 s and +60 s.
  await t.answer(report([sample(1, T0), sample(2, T0 + 5000), sample(3, T0 + 60000), sample(4, T0 + 65000, { cpu: null })]));
  // Now is +65 s: x = 900 - (65 - t) s.
  t.move("cpu", 843);
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0 + 5000), "near the sample at +5 s");
  t.move("cpu", 860);
  assert.equal(t.tip("cpu").hidden, true, "in the gap");
  t.move("cpu", 100);
  assert.equal(t.tip("cpu").hidden, true, "before the server's first sample");
  t.move("cpu", 899);
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0 + 60000), "a sample without CPU values is not picked");
  t.move("disk", 899);
  assert.equal(t.tip("disk").querySelector("b").textContent, hms(T0 + 65000), "but other charts have it");

  const e = setup();
  e.panel.open();
  await e.answer(report([sample(1, T0, { cpu: null })]));
  e.move("cpu", 900);
  assert.equal(e.tip("cpu").hidden, true, "no data");
  e.key("cpu", "ArrowLeft");
  assert.equal(e.tip("cpu").hidden, true);
});

test("touch: a tap or sideways drag reads and stays; a scroll the browser takes over hides it", async () => {
  const t = await opened();
  t.ev("cpu", "pointerdown", { clientX: 885, pointerType: "touch" });
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0));
  t.move("cpu", 895, "touch");
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0 + 10000));
  t.ev("cpu", "pointerup", { pointerType: "touch" });
  t.ev("cpu", "pointerleave", { pointerType: "touch" });
  assert.equal(t.tip("cpu").hidden, false, "a tap stays to be read");
  const down = makeEvent("pointerdown", { clientX: 885, pointerType: "touch" });
  t.plot("cpu").dispatchEvent(down);
  assert.equal(down.defaultPrevented, false, "the page can still scroll");
  t.ev("cpu", "pointercancel", { pointerType: "touch" });
  assert.equal(t.tip("cpu").hidden, true);
  t.move("cpu", 885, "touch");
  t.ev("cpu", "blur");
  assert.equal(t.tip("cpu").hidden, true, "tapping elsewhere takes it away");
});

test("keys: arrows step through the samples and announce them; Escape hides before closing the panel", async () => {
  const t = await opened();
  let e = t.key("cpu", "ArrowLeft");
  assert.equal(e.defaultPrevented, true);
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0 + 15000), "the newest first");
  t.key("cpu", "ArrowLeft");
  t.key("cpu", "ArrowLeft");
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0 + 5000));
  const said = t.card("cpu").querySelector(".sysplot [role=\"status\"]");
  assert.equal(said.textContent, "CPU at " + hms(T0 + 5000) + ": Used 12.35%, I/O wait 1.25%, Steal 0%");
  t.key("cpu", "Home");
  t.key("cpu", "ArrowLeft");
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0), "stays at the oldest");
  t.key("cpu", "End");
  t.key("cpu", "ArrowRight");
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0 + 15000), "stays at the newest");
  let page = 0;
  t.doc.addEventListener("keydown", (k) => { if (k.key === "Escape") page++; });
  e = t.key("cpu", "Escape");
  assert.equal(t.tip("cpu").hidden, true);
  assert.equal(said.textContent, "");
  assert.equal(page, 0, "the first Escape only hides the pick");
  t.key("cpu", "Escape");
  assert.equal(page, 1, "the next one reaches the page, which closes the panel");
  assert.equal(t.key("cpu", "a").defaultPrevented, false, "other keys are left alone");
});

test("a refresh keeps the pick on its sample, drops it when the sample leaves; closing hides it", async () => {
  const t = await opened();
  t.move("cpu", 890);
  t.c.fire();
  await t.answer(report([sample(5, T0 + 20000)]));
  // Now is +20 s: the same sample moved 5 s to the left, and the cursor with it.
  assert.equal(t.tip("cpu").querySelector("b").textContent, hms(T0 + 5000));
  assert.equal(t.cursor("cpu").getAttribute("x1"), String(Math.round(885 / 900 * 300 * 100) / 100));
  // The server restarted: the sample is gone, and so is the pick.
  t.c.fire();
  await t.answer(report([sample(1, T0 + 25000)], { run: "r2" }));
  assert.equal(t.tip("cpu").hidden, true);
  assert.equal(t.cursor("cpu").getAttribute("display"), "none");
  // Closing the panel takes any pick away.
  t.move("disk", 900);
  assert.equal(t.tip("disk").hidden, false);
  t.panel.close();
  assert.equal(t.tip("disk").hidden, true);
  assert.equal(t.c.pending.size, 0);
  // The rolling window: a sample older than 15 minutes is gone, and so is its pick.
  t.panel.open();
  await t.answer(report([sample(2, T0 + 30000)], { run: "r2" }));
  t.move("cpu", 900);
  assert.equal(t.tip("cpu").hidden, false);
  t.c.fire();
  await t.answer(report([sample(3, T0 + 30000 + 901000)], { run: "r2" }));
  assert.equal(t.tip("cpu").hidden, true);
});
