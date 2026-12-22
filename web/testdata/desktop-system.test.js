// Tests of the desktop's System panel script (../desktop-system.js): units and scales, the
// samples the charts are drawn from, the charts and their legends, and the panel: when it
// reads, how it pauses, its loading, empty and error states, and the top processes on demand
// (Load, Refresh, Retry and Hide, and when they are read).
// Everything runs on fixtures and a fake DOM: nothing is fetched. Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const S = require("../desktop-system.js");
const { Window, tick } = require("./fakedom.js");

const KiB = 1024, MiB = 1024 * KiB, GiB = 1024 * MiB;
const T0 = Date.parse("2026-12-12T00:00:00Z");

// ---- units and scales ---------------------------------------------------------------------

test("sizes and rates are in binary units with three significant digits", () => {
  assert.equal(S.formatBytes(0), "0 B");
  assert.equal(S.formatBytes(1023), "1023 B");
  assert.equal(S.formatBytes(1024), "1.00 KiB");
  assert.equal(S.formatBytes(1536), "1.50 KiB");
  assert.equal(S.formatBytes(999 * KiB), "999 KiB");
  assert.equal(S.formatBytes(1000 * KiB), "0.98 MiB", "never four digits of a unit");
  assert.equal(S.formatBytes(67415592960), "62.8 GiB");
  assert.equal(S.formatBytes(1040318562304), "969 GiB");
  assert.equal(S.formatBytes(3 * 1024 * GiB), "3.00 TiB");
  for (const bad of [null, undefined, NaN, -1, "12"]) assert.equal(S.formatBytes(bad), "—", String(bad));
  assert.equal(S.formatRate(176312), "172 KiB/s");
  assert.equal(S.formatRate(null), "—");
  assert.equal(S.formatPercent(0), "0%");
  assert.equal(S.formatPercent(0.05), "0.1%");
  assert.equal(S.formatPercent(9.94), "9.9%");
  assert.equal(S.formatPercent(12.79), "13%");
  assert.equal(S.formatPercent(null), "—");
  assert.equal(S.formatDuration(164368), "1 d 21 h");
  assert.equal(S.formatDuration(3 * 3600 + 5 * 60 + 9), "3 h 5 min");
  assert.equal(S.formatDuration(59), "0 min");
  assert.equal(S.spanLabel(5 * 60000), "5 min");
  assert.equal(S.spanLabel(2.5 * 60000), "2.5 min");
  assert.equal(S.spanLabel(30000), "30 s");
});

test("scales round up to 1, 2 or 5 of a unit, at least 1 KiB/s for rates", () => {
  assert.deepEqual([0.3, 1, 1.2, 3, 7, 10, 11, 4500].map(S.niceCeil).map((x) => +x.toFixed(6)), [0.5, 1, 2, 5, 10, 10, 20, 5000]);
  assert.deepEqual(S.rateScale(0), { max: 1024, top: "1 KiB/s", mid: "0.5 KiB/s" }, "an idle machine");
  assert.deepEqual(S.rateScale(176312), { max: 200 * KiB, top: "200 KiB/s", mid: "100 KiB/s" });
  assert.deepEqual(S.rateScale(950 * KiB), { max: MiB, top: "1 MiB/s", mid: "0.5 MiB/s" }, "not 1000 KiB/s");
  assert.deepEqual(S.rateScale(3.2 * MiB), { max: 5 * MiB, top: "5 MiB/s", mid: "2.5 MiB/s" });
  assert.deepEqual(S.rateScale(1.5 * GiB), { max: 2 * GiB, top: "2 GiB/s", mid: "1 GiB/s" });
  assert.deepEqual(S.bytesScale(64 * GiB), { max: 64 * GiB, top: "64.0 GiB", mid: "32.0 GiB" });
  assert.equal(S.usedPercent({ used: 170, free: 830, size: 1050 }), 17);
  assert.equal(S.usedPercent({ used: 0, free: 0, size: 0 }), 0);
  assert.deepEqual([50, 80, 89.9, 90].map(S.spaceLevel), ["lv-ok", "lv-warn", "lv-warn", "lv-bad"]);
});

// ---- samples ------------------------------------------------------------------------------

function sample(seq, t, o) {
  o = o || {};
  return Object.assign({
    seq, t,
    cpu: { used: 10 + seq, iowait: 1, steal: 0 },
    memory: { total: 64 * GiB, available: 40 * GiB, used: 24 * GiB, swap_total: 0, swap_used: 0 },
    disk: { read: seq * MiB, write: 2 * MiB },
    net: { receive: 100 * KiB, transmit: 50 * KiB },
    fs: { "/": 17, "/boot": 9.3 },
  }, o);
}
// A sample that starts a run: gauges, no rates.
function startSample(seq, t) { return sample(seq, t, { start: true, cpu: null, disk: null, net: null }); }

function report(samples, o) {
  return Object.assign({
    run: "r1", every_seconds: 5, window_seconds: 900, now: samples.length && samples[samples.length - 1] ? samples[samples.length - 1].t : T0,
    host: { cpus: 16, load: [0.77, 0.6, 0.89], uptime_seconds: 164368 },
    counted: { disks: ["sda"], interfaces: ["ens4"] },
    filesystems: [
      { mount: "/", type: "ext4", source: "/dev/root", size: 969 * GiB, used: 160 * GiB, free: 806 * GiB },
      { mount: "/boot", type: "ext4", source: "/dev/sda13", size: 988 * MiB, used: 89 * MiB, free: 836 * MiB },
    ],
    samples,
  }, o);
}

test("samples merge by number, a new run replaces them, and the window rolls", () => {
  let got = S.mergeSamples("", [], report([startSample(1, T0), sample(2, T0 + 1000)]));
  assert.deepEqual(got.map((s) => s.seq), [1, 2]);
  // The same run: only samples after the last one are added (a repeat is not).
  got = S.mergeSamples("r1", got, report([sample(2, T0 + 1000), sample(3, T0 + 6000), { seq: 4 }, null], { now: T0 + 6000 }));
  assert.deepEqual(got.map((s) => s.seq), [1, 2, 3], "repeats and malformed samples are left out");
  // Another run (the server restarted): its samples replace the ones of the old run.
  got = S.mergeSamples("r1", got, report([startSample(1, T0 + 7000)], { run: "r2" }));
  assert.deepEqual(got.map((s) => [s.seq, s.t]), [[1, T0 + 7000]]);
  // Samples older than the window go; one exactly on its edge stays, as on the server.
  const old = [sample(1, T0), sample(2, T0 + 5000), sample(3, T0 + 10000)];
  got = S.mergeSamples("r1", old, report([sample(4, T0 + 905000)]));
  assert.deepEqual(got.map((s) => s.seq), [2, 3, 4]);
  got = S.mergeSamples("r1", old, report([sample(4, T0 + 905001)]));
  assert.deepEqual(got.map((s) => s.seq), [3, 4]);
});

test("a series breaks where values are missing or time is", () => {
  const v = (s) => s.v;
  const pts = [{ t: 0, v: 0 }, { t: 30, v: 50 }, { t: 60, v: null }, { t: 90, v: 100 }, { t: 120, v: 150 }, { t: 500, v: 25 }];
  const segs = S.segments(pts, v, 0, 600, 100, 100);
  // Box 300 x 100: x = t / 600 * 300; y = 100 - v / 100 * 100, clamped to the box.
  assert.deepEqual(segs, [[[0, 100], [15, 50]], [[45, 0], [60, 0]], [[250, 75]]]);
  assert.equal(S.linePath(segs), "M0,100L15,50M45,0L60,0M250,75h0.01", "a lone point is a dot");
  assert.equal(S.areaPath(segs), "M0,100L0,100L15,50L15,100ZM45,100L45,0L60,0L60,100Z");
  assert.deepEqual(S.segments([], v, 0, 600, 100, 100), []);
});

// ---- the panel ----------------------------------------------------------------------------

// Timers the test runs by hand.
function clock() {
  const c = { pending: new Map(), next: 1, now: T0 };
  c.setTimeout = (fn, ms) => { const id = c.next++; c.pending.set(id, { fn, ms }); return id; };
  c.clearTimeout = (id) => { c.pending.delete(id); };
  c.delays = () => [...c.pending.values()].map((t) => t.ms);
  c.fire = () => {
    assert.equal(c.pending.size, 1, "exactly one timer is set");
    const [id, t] = [...c.pending.entries()][0];
    c.pending.delete(id);
    c.now += t.ms;
    t.fn();
  };
  return c;
}

// The panel in a fake page; every request waits for the test to answer it.
function setup(o) {
  const win = new Window({ path: "/desktop" }), doc = win.document, box = doc.createElement("div");
  doc.body.appendChild(box);
  const c = clock(), t = { win, doc, box, c, reqs: [], hidden: false, closed: 0 };
  t.getJSON = (url) => new Promise((resolve, reject) => { t.reqs.push({ url, resolve, reject }); });
  t.panel = S.createSystemPanel(Object.assign({
    doc, container: box, getJSON: (u) => t.getJSON(u), now: () => c.now, hidden: () => t.hidden,
    setTimeout: c.setTimeout, clearTimeout: c.clearTimeout, onClose: () => { t.closed++; },
  }, o));
  // Answers the oldest open request.
  t.answer = async (body) => { const r = t.reqs.shift(); assert.ok(r, "a request is waiting"); r.resolve(body); await tick(); return r.url; };
  t.fail = async (status) => { const r = t.reqs.shift(); const e = new Error("HTTP " + status); e.status = status; r.reject(e); await tick(); return r.url; };
  t.q = (sel) => box.querySelector(sel);
  t.qa = (sel) => box.querySelectorAll(sel);
  t.card = (id) => box.querySelector(`[data-card="${id}"]`);
  t.legend = (id) => t.card(id).querySelector(".syslegend").textContent;
  t.status = () => t.q(".sysstatus").textContent;
  return t;
}

test("folded toolbar shares incremental samples with the panel and pauses in hidden tabs", async () => {
  let values;
  const t = setup({ onSummary: v => { values = v; } });
  assert.equal(t.reqs.length, 1);
  await t.answer(report([startSample(1, T0)]));
  assert.deepEqual(values, {cpu: "—%", memory: "26/69GB"});
  assert.equal(t.card("cpu"), null, "no charts built for the folded button");
  t.c.fire();
  t.panel.open();
  assert.equal(t.reqs.length, 1, "opening during a read shares the request");
  assert.equal(await t.answer(report([sample(2, T0 + 5000)])), "/desk-api/system?run=r1&since=1");
  assert.deepEqual(values, {cpu: "12%", memory: "26/69GB"});
  t.card("processes").querySelector(".sysload").click();
  await t.fail(503);
  t.panel.close();
  t.c.fire();
  await t.answer(report([sample(3, T0 + 10000, { cpu: {used: 0}, memory: {used: 5600000000, total: 16000000000} })]));
  assert.deepEqual(values, {cpu: "0%", memory: "6/16GB"});
  assert.equal(t.reqs.length, 0, "folded panel does not read processes");
  t.hidden = true;
  t.panel.visibility();
  assert.equal(t.c.pending.size, 0);
  t.hidden = false;
  t.panel.visibility();
  await t.fail(503);
  assert.deepEqual(values, {cpu: "—%", memory: "—/—GB"});
  t.c.fire();
  await t.answer(report([sample(1, T0 + 15000, { cpu: {used: 99.9}, memory: null })], { run: "r2" }));
  assert.deepEqual(values, {cpu: "100%", memory: "—/—GB"});
});

test("opening reads at once, then every 5 seconds", async () => {
  const t = setup();
  t.panel.open();
  assert.equal(t.status(), "Loading…");
  assert.equal(t.q(".sysstate").textContent, "Reading this machine…");
  assert.equal(t.q(".sysgrid").hidden, true);
  assert.equal(t.reqs.length, 1);
  assert.equal(await t.answer(report([startSample(1, T0)])), "/desk-api/system", "the first read asks for everything");
  // The snapshot: gauges now, rates measuring.
  assert.equal(t.q(".sysgrid").hidden, false);
  assert.equal(t.q(".sysstate").hidden, true);
  assert.equal(t.status(), "Live · every 5 s");
  assert.match(t.q(".sysinfo").textContent, /^Up 1 d 21 h · updated \d\d:\d\d:\d\d$/);
  assert.equal(t.legend("memory"), "Used 24.0 GiB");
  assert.equal(t.legend("cpu"), "Used —I/O wait —Steal —");
  assert.equal(t.card("disk").querySelector(".sysempty").textContent, "Measuring…");
  assert.deepEqual(t.c.delays(), [5000], "no early read for the first rates: the server samples on its own");

  t.c.fire();
  assert.equal(await t.answer(report([sample(2, T0 + 5000)])), "/desk-api/system?run=r1&since=1");
  assert.equal(t.legend("cpu"), "Used 12%I/O wait 1.0%Steal 0%");
  assert.equal(t.legend("disk"), "Read 2.00 MiB/sWrite 2.00 MiB/s");
  assert.equal(t.legend("net"), "Receive 100 KiB/sTransmit 50.0 KiB/s");
  assert.equal(t.card("disk").querySelector(".sysempty").hidden, true);
  assert.deepEqual(t.c.delays(), [5000]);

  t.c.fire();
  assert.equal(await t.answer(report([sample(3, T0 + 10000)])), "/desk-api/system?run=r1&since=2");
  assert.deepEqual(t.c.delays(), [5000]);
  assert.equal(t.panel.samples().length, 3);
  // A poll that brings nothing new (the server's next sample is not in yet) changes nothing.
  t.c.fire();
  assert.equal(await t.answer(report([], { now: T0 + 14000 })), "/desk-api/system?run=r1&since=3");
  assert.equal(t.panel.samples().length, 3);
  assert.deepEqual(t.c.delays(), [5000]);
});

test("closing stops the reads; reopening goes on from the last sample", async () => {
  const t = setup();
  t.panel.open();
  await t.answer(report([startSample(1, T0)]));
  t.panel.close();
  assert.equal(t.c.pending.size, 0, "no timer while closed");
  // Reopening shows what it had and reads at once, from where it stopped: the server sampled
  // on meanwhile, so the minute closed is there too, without a gap.
  t.c.now += 60000;
  t.panel.open();
  assert.equal(t.status(), "Updating…", "the numbers shown are old");
  assert.equal(t.reqs.length, 1);
  const meanwhile = Array.from({ length: 12 }, (_, i) => sample(i + 2, T0 + (i + 1) * 5000));
  assert.equal(await t.answer(report(meanwhile)), "/desk-api/system?run=r1&since=1");
  assert.equal(t.status(), "Live · every 5 s");
  assert.deepEqual(t.panel.samples().map((s) => s.seq), [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13]);
  assert.match(t.card("cpu").querySelector("path.sysline").getAttribute("d"), /^M[^M]*$/, "one unbroken line");
  // A read still out when the panel closes sets no timer when it comes back.
  t.c.fire();
  t.panel.close();
  await t.answer(report([sample(14, T0 + 65000)]));
  assert.equal(t.c.pending.size, 0);
  assert.equal(t.reqs.length, 0);
});

test("a hidden page reads nothing and reads at once when shown again", async () => {
  const t = setup();
  t.panel.open();
  await t.answer(report([startSample(1, T0)]));
  t.hidden = true;
  t.panel.visibility();
  assert.equal(t.c.pending.size, 0);
  assert.equal(t.status(), "Paused");
  t.panel.visibility();
  assert.equal(t.reqs.length, 0);
  t.hidden = false;
  t.panel.visibility();
  assert.equal(t.reqs.length, 1);
  // Shown again while a read is out: still one read, one timer.
  t.panel.visibility();
  t.panel.open();
  assert.equal(t.reqs.length, 1);
  await t.answer(report([sample(2, T0 + 1000)]));
  assert.equal(t.c.pending.size, 1);
  // Opened while hidden: nothing is read until the page shows.
  const h = setup();
  h.hidden = true;
  h.panel.open();
  assert.equal(h.reqs.length, 0);
  assert.equal(h.c.pending.size, 0);
  // A closed panel ignores visibility.
  h.panel.close();
  h.hidden = false;
  h.panel.visibility();
  assert.equal(h.reqs.length, 0);
});

test("errors: a retry before any numbers, the last numbers kept after, and longer waits", async () => {
  const t = setup();
  t.panel.open();
  await t.fail(502);
  assert.equal(t.status(), "Not answering");
  assert.equal(t.q(".sysstatus").classList.contains("bad"), true);
  assert.match(t.q(".sysstate").textContent, /Could not reach the desktop platform/);
  const retry = t.q(".sysstate button");
  assert.equal(retry.textContent, "Retry");
  assert.deepEqual(t.c.delays(), [5000]);
  retry.click();
  assert.equal(t.reqs.length, 1, "Retry reads at once");
  assert.equal(t.c.pending.size, 0, "and the timer waits for it");
  await t.answer(report([startSample(1, T0)]));
  assert.equal(t.q(".sysstate").hidden, true);

  // After numbers came in, a failure keeps them on show.
  const waits = [];
  for (let i = 0; i < 7; i++) {
    t.c.fire();
    await t.answer({ not: "a report" });
    waits.push(t.c.delays()[0]);
  }
  assert.deepEqual(waits, [5000, 5000, 15000, 15000, 15000, 30000, 30000]);
  assert.equal(t.status(), "Not answering · showing the last numbers");
  assert.equal(t.q(".sysgrid").hidden, false);
  assert.equal(t.legend("memory"), "Used 24.0 GiB");
  t.c.fire();
  await t.answer(report([sample(2, T0 + 1000)]));
  assert.equal(t.status(), "Live · every 5 s");
  assert.equal(t.q(".sysstatus").classList.contains("bad"), false);
});

test("a source the server could not read says so; missing devices show as empty", async () => {
  const t = setup();
  t.panel.open();
  const s = startSample(1, T0, {});
  s.memory = null;
  s.fs = {};
  await t.answer(report([s], { errors: { memory: "open /proc/meminfo: permission denied", filesystems: "no mountinfo" },
    counted: { disks: [], interfaces: [] }, filesystems: [] }));
  const mem = t.card("memory");
  assert.equal(mem.querySelector(".syserr").hidden, false);
  assert.equal(mem.querySelector(".syserr").textContent, "Unavailable: open /proc/meminfo: permission denied");
  assert.equal(mem.querySelector(".sysempty").textContent, "Unavailable");
  assert.equal(t.legend("memory"), "Used —");
  assert.equal(t.card("cpu").querySelector(".syserr").hidden, true);
  assert.equal(t.card("disk").querySelector(".sysempty").textContent, "No physical disks found");
  assert.equal(t.card("net").querySelector(".sysempty").textContent, "No physical interfaces found");
  assert.equal(t.card("fs").querySelector(".sysempty").textContent, "Unavailable");
  assert.equal(t.card("fs").querySelector(".sysfslist").textContent, "");
  assert.match(t.card("fs").querySelector("svg").getAttribute("aria-label"), /^Disk space over the last 15 min: Unavailable$/);
});

test("the charts: a series per line, legends as drawn, a summary for screen readers", async () => {
  const t = setup();
  t.panel.open();
  await t.answer(report([startSample(1, T0), sample(2, T0 + 5000), sample(3, T0 + 10000), sample(4, T0 + 15000)], { now: T0 + 15000 }));
  const cpu = t.card("cpu");
  assert.equal(cpu.getAttribute("aria-labelledby"), "sys-h-cpu");
  assert.equal(cpu.querySelector("h3").id, "sys-h-cpu");
  assert.equal(cpu.querySelector(".sysmeta").textContent, "100% = all 16 vCPUs · load 0.77 0.60 0.89");
  const svg = cpu.querySelector("svg");
  assert.equal(svg.getAttribute("role"), "img");
  assert.equal(svg.getAttribute("aria-label"),
    "CPU over the last 15 min: Used 14% now, peak 14%; I/O wait 1.0% now, peak 1.0%; Steal 0% now, peak 0%");
  // Used has its area under the line; the second and third lines are dashed and dotted, and
  // their legend swatches show them so.
  const lines = cpu.querySelectorAll("path.sysline"), areas = cpu.querySelectorAll("path.sysarea");
  assert.equal(lines.length, 3);
  assert.equal(areas.length, 1);
  assert.deepEqual(lines.map((l) => l.getAttribute("stroke-dasharray")), [null, "6 4", "1.5 3.5"]);
  assert.deepEqual(cpu.querySelectorAll(".sysswatch").map((s) => [s.className, s.style.borderTopColor, s.getAttribute("aria-hidden")]),
    [["sysswatch sw-solid", lines[0].getAttribute("stroke"), "true"], ["sysswatch sw-dashed", lines[1].getAttribute("stroke"), "true"],
      ["sysswatch sw-dotted", lines[2].getAttribute("stroke"), "true"]]);
  // The start sample has no CPU share: the line starts at the second sample, 10 s before now
  // on the 15-minute axis (x = 890/900 of 300), and ends at the right edge.
  assert.equal(lines[0].getAttribute("d"), "M296.67,88L298.33,87L300,86");
  assert.equal(cpu.querySelector(".systop").textContent, "100%");
  assert.equal(cpu.querySelector(".sysx").textContent, "15 min ago7.5 min agonow");
  // Rates scale to their peak: reads went up to 4 MiB/s.
  assert.equal(t.card("disk").querySelector(".systop").textContent, "5 MiB/s");
  assert.equal(t.card("disk").querySelector(".sysmeta").textContent, "Physical disks: sda");
  assert.equal(t.card("memory").querySelector(".systop").textContent, "64.0 GiB");
  assert.equal(t.card("memory").querySelector(".sysmeta").textContent, "40.0 GiB available of 64.0 GiB · no swap");
  // Disk space: a line per filesystem, then each one's free space and a bar.
  assert.equal(t.legend("fs"), "/ 17%/boot 9.3%");
  const rows = t.card("fs").querySelectorAll(".sysfs");
  assert.deepEqual(rows.map((r) => r.querySelector(".sysfsh").textContent), ["/806 GiB free of 969 GiB", "/boot836 MiB free of 988 MiB"]);
  assert.equal(rows[0].querySelector("small").textContent, "17% used · ext4 · /dev/root");
  assert.equal(rows[0].querySelector(".bar").getAttribute("aria-hidden"), "true");
  assert.equal(rows[0].querySelector(".bar div").style.width, "16.6%");
  assert.equal(rows[0].querySelector(".bar div").className, "lv-ok");

  // Swap shows once the machine has some; the chart keeps its other elements.
  t.c.fire();
  const swap = sample(5, T0 + 16000);
  swap.memory = { total: 64 * GiB, available: 40 * GiB, used: 24 * GiB, swap_total: 8 * GiB, swap_used: GiB };
  await t.answer(report([swap]));
  assert.equal(t.legend("memory"), "Used 24.0 GiBSwap used 1.00 GiB");
  assert.equal(t.card("memory").querySelector(".sysmeta").textContent, "40.0 GiB available of 64.0 GiB · swap 1.00 GiB of 8.00 GiB");
});

test("a history shorter than the window is drawn on the whole 15-minute axis, gaps as gaps", async () => {
  const t = setup();
  t.panel.open();
  // The server started 3 minutes ago and stalled for almost 2 minutes after its third sample.
  const now = T0 + 900000;
  await t.answer(report([startSample(1, now - 180000), sample(2, now - 175000), sample(3, now - 170000),
    sample(4, now - 60000), sample(5, now - 55000)], { now }));
  const cpu = t.card("cpu");
  assert.equal(cpu.querySelector(".sysx").textContent, "15 min ago7.5 min agonow");
  // x = (t - (now - 15 min)) / 15 min * 300: the line begins 3 minutes before now, breaks over
  // the stall, and ends where the last sample is, short of the right edge.
  assert.equal(cpu.querySelector("path.sysline").getAttribute("d"), "M241.67,88L243.33,87M280,86L281.67,85");
  // Memory has a value from the first sample on.
  assert.equal(t.card("memory").querySelector("path.sysline").getAttribute("d"), "M240,62.5L241.67,62.5L243.33,62.5M280,62.5L281.67,62.5");
  assert.match(cpu.querySelector("svg").getAttribute("aria-label"), /^CPU over the last 15 min: Used 15% now, peak 15%/);
});

test("a server restart starts the charts over, with nothing from before it", async () => {
  const t = setup();
  t.panel.open();
  await t.answer(report([startSample(1, T0), sample(2, T0 + 5000), sample(3, T0 + 10000)]));
  t.c.fire();
  assert.equal(await t.answer(report([startSample(1, T0 + 15000)], { run: "r2" })), "/desk-api/system?run=r1&since=3");
  assert.deepEqual(t.panel.samples().map((s) => s.seq), [1]);
  assert.equal(t.card("cpu").querySelector("path.sysline").getAttribute("d"), "", "no CPU share yet, and none carried over");
  assert.equal(t.card("cpu").querySelector(".sysx").textContent, "15 min ago7.5 min agonow");
  assert.deepEqual(t.c.delays(), [5000]);
  t.c.fire();
  assert.equal(t.reqs[0].url, "/desk-api/system?run=r2&since=1");
});

function processes(sort, names, o) {
  return Object.assign({ sort, at: T0, interval_seconds: 5, total: 456, processes: names.map((n, i) => ({
    pid: 100 + i, name: n, user: i ? "root" : "me", state: "S", threads: i + 1, cpu: 50 / (i + 1), memory: (10 - i) * MiB })) }, o);
}
// The local time as the panel shows it.
function hms(ms) {
  const d = new Date(ms);
  return [d.getHours(), d.getMinutes(), d.getSeconds()].map((n) => String(n).padStart(2, "0")).join(":");
}
// The panel open with its first samples in, and the processes card's controls.
async function withProcesses() {
  const t = setup();
  t.panel.open();
  await t.answer(report([startSample(1, T0)]));
  const card = t.card("processes");
  Object.assign(t, {
    pcard: card, load: card.querySelector(".sysload"), hide: card.querySelectorAll(".sysprocbar button")[1],
    at: card.querySelector(".sysprocat"), pstate: card.querySelector(".procstate"), body: card.querySelector("#sys-procs-list"),
    sorts: card.querySelectorAll(".systools button"),
  });
  t.procReqs = () => t.reqs.filter((r) => r.url.startsWith("/desk-api/system/processes"));
  t.rows = () => card.querySelectorAll("tbody tr b").map((b) => b.textContent);
  return t;
}

test("top processes: a visible Load button shows and reads them at once; nothing is read before", async () => {
  const t = await withProcesses();
  assert.equal(t.pcard.querySelector("details"), null, "no disclosure to open first");
  assert.equal(t.pcard.querySelector("h3").textContent, "Top processes");
  assert.equal(t.load.textContent, "Load processes");
  assert.equal(t.load.getAttribute("type"), "button");
  assert.equal(t.load.getAttribute("aria-controls"), "sys-procs-list");
  assert.equal(t.load.getAttribute("aria-disabled"), null);
  assert.equal(t.body.hidden, true);
  assert.equal(t.hide.hidden, true);
  assert.equal(t.at.hidden, true);
  assert.equal(t.pstate.getAttribute("role"), "status");
  assert.equal(t.pstate.textContent, "");
  assert.equal(t.reqs.length, 0, "nothing is read before Load");
  t.c.fire();
  await t.answer(report([sample(2, T0 + 5000)]));
  assert.equal(t.reqs.length, 0, "nor with the charts");

  // One click shows the list and reads it.
  t.load.click();
  assert.equal(t.reqs.length, 1);
  assert.equal(t.reqs[0].url, "/desk-api/system/processes?sort=cpu&limit=10");
  assert.equal(t.body.hidden, false);
  assert.equal(t.body.getAttribute("aria-busy"), "true");
  assert.equal(t.load.textContent, "Loading…");
  assert.equal(t.load.getAttribute("aria-disabled"), "true");
  assert.equal(t.hide.hidden, false);
  assert.equal(t.at.hidden, true, "no time before there is a list");
  assert.equal(t.pstate.textContent, "Measuring CPU use for a second…");
  assert.equal(t.pcard.querySelector(".systable").hidden, true);
  t.load.click();
  assert.equal(t.reqs.length, 1, "a second click while it reads reads nothing more");

  t.c.now += 1000;
  await t.answer(processes("cpu", ["node", "claude"]));
  assert.equal(t.load.textContent, "Refresh processes");
  assert.equal(t.load.getAttribute("aria-disabled"), null);
  assert.equal(t.body.getAttribute("aria-busy"), "false");
  assert.equal(t.at.hidden, false);
  assert.equal(t.at.textContent, "Updated " + hms(t.c.now));
  assert.equal(t.pstate.className, "vh procstate", "the announcement is for screen readers only");
  assert.equal(t.pstate.textContent, "Top processes by CPU, updated " + hms(t.c.now));
  const table = t.pcard.querySelector(".systable");
  assert.equal(table.hidden, false);
  assert.equal(table.querySelector("caption").textContent, "Top processes by CPU");
  assert.deepEqual(table.querySelectorAll("th").map((h) => [h.textContent, h.getAttribute("scope")]), [["Process", "col"], ["CPU", "col"], ["Memory", "col"]]);
  assert.deepEqual(table.querySelectorAll("tbody tr").map((r) => r.textContent), ["nodeme · pid 10050%10.0 MiB", "clauderoot · pid 101 · 2 threads25%9.00 MiB"]);
  assert.match(t.pcard.querySelector(".procnote").textContent, /share of one CPU over the last 5 s: 100% is one CPU.*456 processes in all; only their names are read/);
});

test("top processes: Refresh reads at once, keeps the rows until the answer, and is not read twice", async () => {
  const t = await withProcesses();
  t.load.click();
  await t.answer(processes("cpu", ["node"]));
  const first = t.at.textContent;

  // Refresh: an immediate read; the rows stay while it reads.
  t.c.now += 3000;
  t.load.click();
  assert.equal(t.procReqs().length, 1);
  assert.equal(t.load.textContent, "Refreshing…");
  assert.equal(t.load.getAttribute("aria-disabled"), "true");
  assert.deepEqual(t.rows(), ["node"]);
  assert.equal(t.at.textContent, first, "the time is the shown list's");
  t.load.click();
  assert.equal(t.reqs.length, 1, "no second read while one is out");
  await t.answer(processes("cpu", ["make"]));
  assert.deepEqual(t.rows(), ["make"]);
  assert.equal(t.at.textContent, "Updated " + hms(t.c.now));
  assert.equal(t.pstate.textContent, "Top processes by CPU, updated " + hms(t.c.now));

  // The charts' read right after (the page shown again, the panel reopened) does not read the
  // list again: the server would answer from the same reading.
  t.hidden = true;
  t.panel.visibility();
  t.hidden = false;
  t.panel.visibility();
  await t.answer(report([sample(2, T0 + 5000)]));
  assert.equal(t.reqs.length, 0);
  t.panel.close();
  t.panel.open();
  await t.answer(report([sample(3, T0 + 6000)]));
  assert.equal(t.reqs.length, 0, "a list under 2 seconds old is not read again");

  // Later, each new sample refreshes the shown list, without the button's busy state and
  // without an announcement.
  t.c.fire();
  await t.answer(report([sample(4, T0 + 11000)]));
  assert.equal(t.procReqs().length, 1);
  assert.equal(t.load.textContent, "Refresh processes");
  assert.equal(t.load.getAttribute("aria-disabled"), null);
  // Refresh pressed while that read is out takes its answer, and that answer is announced.
  t.load.click();
  assert.equal(t.reqs.length, 1);
  assert.equal(t.load.textContent, "Refreshing…");
  await t.answer(processes("cpu", ["java"]));
  assert.equal(t.pstate.textContent, "Top processes by CPU, updated " + hms(t.c.now));
  t.c.fire();
  await t.answer(report([sample(5, T0 + 16000)]));
  await t.answer(processes("cpu", ["go"]));
  assert.deepEqual(t.rows(), ["go"]);
  assert.equal(t.at.textContent, "Updated " + hms(t.c.now));
  assert.equal(t.pstate.textContent, "", "a list refreshed with the charts is not announced");
});

test("top processes: Hide stops the reads and gives the focus to Load; Load shows them again", async () => {
  const t = await withProcesses();
  t.load.click();
  await t.answer(processes("cpu", ["node"]));
  t.hide.focus();
  t.hide.click();
  assert.equal(t.body.hidden, true);
  assert.equal(t.hide.hidden, true);
  assert.equal(t.at.hidden, true);
  assert.equal(t.load.textContent, "Load processes");
  assert.equal(t.pstate.textContent, "");
  assert.ok(t.doc.activeElement === t.load, "the focus goes to Load, not to the body");
  for (let i = 0; i < 3; i++) {
    t.c.fire();
    await t.answer(report([sample(2 + i, T0 + 5000 * (i + 1))]));
  }
  assert.equal(t.reqs.length, 0, "a hidden list is not read with the charts");

  // Loaded again: shown at once with the last rows, and read now.
  t.load.click();
  assert.equal(t.body.hidden, false);
  assert.deepEqual(t.rows(), ["node"]);
  assert.equal(t.load.textContent, "Refreshing…");
  assert.equal(t.procReqs().length, 1);
  // Hidden and loaded again while that read is out: still one read.
  t.hide.click();
  t.load.click();
  assert.equal(t.reqs.length, 1);
  await t.answer(processes("cpu", ["make"]));
  assert.deepEqual(t.rows(), ["make"]);
  // Hidden while a read is out: its answer shows nothing and nothing follows it.
  t.c.fire();
  await t.answer(report([sample(5, T0 + 20000)]));
  assert.equal(t.procReqs().length, 1);
  t.hide.click();
  await t.answer(processes("cpu", ["late"]));
  assert.equal(t.body.hidden, true);
  assert.equal(t.pstate.textContent, "");
  assert.equal(t.reqs.length, 0);
});

test("top processes: sorted by CPU or memory, the last sort's list wins", async () => {
  const t = await withProcesses();
  t.load.click();
  await t.answer(processes("cpu", ["node", "claude"]));
  const sorts = t.sorts;
  assert.equal(t.pcard.querySelector(".systools").getAttribute("aria-label"), "Sort processes by");
  assert.deepEqual(sorts.map((b) => [b.textContent, b.getAttribute("aria-pressed")]), [["CPU", "true"], ["Memory", "false"]]);
  // Sorting by memory reads again at once; the rows shown stay until the answer is in.
  sorts[1].click();
  assert.deepEqual(sorts.map((b) => b.getAttribute("aria-pressed")), ["false", "true"]);
  assert.equal(t.pcard.querySelector("caption").textContent, "Top processes by memory");
  assert.equal(t.load.textContent, "Refreshing…");
  assert.equal(t.rows().length, 2);
  // A click while that read is out does not read twice; the answer for the old sort is
  // followed by a read for the new one.
  sorts[0].click();
  assert.equal(t.reqs.length, 1);
  assert.equal(await t.answer(processes("memory", ["java"])), "/desk-api/system/processes?sort=memory&limit=10");
  assert.equal(t.reqs.length, 1);
  assert.equal(await t.answer(processes("cpu", ["make"])), "/desk-api/system/processes?sort=cpu&limit=10");
  assert.deepEqual(t.rows(), ["make"]);
  assert.equal(t.pstate.textContent, "Top processes by CPU, updated " + hms(t.c.now));
  // Refresh keeps the sort.
  sorts[1].click();
  await t.answer(processes("memory", ["java"]));
  t.c.now += 3000;
  t.load.click();
  assert.equal(t.reqs[0].url, "/desk-api/system/processes?sort=memory&limit=10");
});

test("top processes that cannot be read offer Retry and say so; the next sample tries again", async () => {
  const t = await withProcesses();
  t.load.click();
  await t.fail(503);
  assert.equal(t.load.textContent, "Retry");
  assert.equal(t.load.getAttribute("aria-disabled"), null);
  assert.equal(t.pstate.className, "syserr procstate");
  assert.equal(t.pstate.textContent, "Could not read the processes; trying again shortly.");
  assert.equal(t.pcard.querySelector(".systable").hidden, true);
  // Retry reads at once.
  t.load.click();
  assert.equal(t.reqs.length, 1);
  assert.equal(t.load.textContent, "Loading…");
  assert.equal(t.pstate.textContent, "Measuring CPU use for a second…");
  await t.answer({ not: "a list" });
  assert.equal(t.load.textContent, "Retry");
  // The next sample tries again by itself.
  t.c.fire();
  await t.answer(report([sample(2, T0 + 5000)]));
  assert.equal(t.reqs[0].url, "/desk-api/system/processes?sort=cpu&limit=10");
  await t.answer(processes("cpu", ["make"]));
  assert.equal(t.load.textContent, "Refresh processes");
  assert.equal(t.pstate.textContent, "");

  // A failed refresh keeps the rows and their time, says so, and offers Retry; while the
  // charts' read tries again, the message stays.
  const at = t.at.textContent;
  t.c.now += 3000;
  t.load.click();
  await t.fail(503);
  assert.deepEqual(t.rows(), ["make"]);
  assert.equal(t.at.textContent, at);
  assert.equal(t.load.textContent, "Retry");
  assert.equal(t.pstate.textContent, "Could not refresh the list; it shows the last one read.");
  t.c.fire();
  await t.answer(report([sample(3, T0 + 10000)]));
  assert.equal(t.procReqs().length, 1);
  assert.equal(t.load.textContent, "Retry");
  assert.equal(t.pstate.textContent, "Could not refresh the list; it shows the last one read.");
  await t.answer(processes("cpu", ["go"]));
  assert.deepEqual(t.rows(), ["go"]);
  assert.equal(t.pstate.textContent, "");
});

test("top processes: closing the panel or hiding the page stops their reads; shown again, they go on", async () => {
  const t = await withProcesses();
  t.load.click();
  await t.answer(processes("cpu", ["node"]));
  t.panel.close();
  assert.equal(t.c.pending.size, 0);
  assert.equal(t.reqs.length, 0);
  // Reopened, the list is still shown and refreshes with the charts.
  t.c.now += 60000;
  t.panel.open();
  assert.equal(t.body.hidden, false);
  assert.equal(t.reqs.length, 1);
  await t.answer(report([sample(2, T0 + 5000)]));
  assert.equal(t.procReqs().length, 1);
  await t.answer(processes("cpu", ["make"]));
  // A hidden page reads neither.
  t.hidden = true;
  t.panel.visibility();
  assert.equal(t.c.pending.size, 0);
  assert.equal(t.reqs.length, 0);
  t.hidden = false;
  t.c.now += 10000;
  t.panel.visibility();
  await t.answer(report([sample(3, T0 + 15000)]));
  assert.equal(t.procReqs().length, 1);
  await t.answer(processes("cpu", ["go"]));
  // Refresh pressed, then the panel closed before the answer: the list is kept, and it is
  // not announced when the panel opens again.
  t.c.now += 3000;
  t.load.click();
  assert.equal(t.procReqs().length, 1);
  t.panel.close();
  await t.answer(processes("cpu", ["late"]));
  t.panel.open();
  assert.deepEqual(t.rows(), ["late"]);
  assert.equal(t.load.textContent, "Refresh processes");
  assert.equal(t.pstate.textContent, "");
  await t.answer(report([sample(4, T0 + 20000)]));
  assert.equal(t.reqs.length, 0, "a list that just came in is not read again");
});

test("the panel's Close button asks the page to close it; the panel names itself", async () => {
  const t = setup();
  t.panel.open();
  const close = t.q(".syshdr button");
  assert.equal(close.textContent, "Close");
  assert.equal(close.getAttribute("type"), "button");
  close.click();
  assert.equal(t.closed, 1);
  assert.equal(t.q("h2").id, "sysTitle");
  assert.equal(t.q(".sysstatus").getAttribute("role"), "status");
  // Opening twice builds the panel once and reads once.
  t.panel.open();
  assert.equal(t.qa(".syshdr").length, 1);
  assert.equal(t.reqs.length, 1);
});
