// The System panel on the desktop page: this machine's CPU, memory, disk space, and disk and
// network throughput over the last minutes, as charts of GET /desk-api/system, and the top
// processes on demand (GET /desk-api/system/processes). desktop.html carries this script
// inline, as it does desktop-workspaces.js; the tests in testdata/ run it under Node.
//
// The toolbar and charts share one incremental read every five seconds while visible.
// The server samples independently and keeps the last 15 minutes. Only an open panel
// draws charts or refreshes the optional process list.
(function (root, factory) {
  var api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskSystem = api;
})(this, function () {
  "use strict";

  var SYSTEM_URL = "/desk-api/system", PROCESSES_URL = "/desk-api/system/processes";
  var PROCESS_LIMIT = 10;
  // Lists asked for this close together share one reading on the server, so the refresh with
  // the charts skips a list that was asked for this recently (by Refresh, say).
  var PROCESS_SHARE_MS = 2000;
  var SVG_NS = "http://www.w3.org/2000/svg";
  var W = 300, H = 100; // a chart's drawing box; it stretches to the chart's size

  // ---- numbers and units -------------------------------------------------------------------
  // Sizes and rates are in binary units (KiB, MiB, GiB), as free -h and df -h show them.
  var UNITS = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];

  function isNum(v) { return typeof v === "number" && isFinite(v); }
  function formatBytes(n) {
    if (!isNum(n) || n < 0) return "—";
    var i = 0;
    while (i < UNITS.length - 1 && (i === 0 ? n >= 1024 : n >= 1000)) { n /= 1024; i++; }
    if (i === 0) return Math.round(n) + " B";
    return (n >= 100 ? n.toFixed(0) : n >= 10 ? n.toFixed(1) : n.toFixed(2)) + " " + UNITS[i];
  }
  function formatRate(n) { return isNum(n) ? formatBytes(n) + "/s" : "—"; }
  function formatPercent(p) {
    if (!isNum(p)) return "—";
    return (p === 0 ? "0" : p < 10 ? p.toFixed(1) : String(Math.round(p))) + "%";
  }
  // The toolbar uses whole percentages and decimal GB. Keep missing values distinct from zero.
  function summary(sample) {
    var cpu = sample && sample.cpu, mem = sample && sample.memory;
    return {
      cpu: cpu && isNum(cpu.used) ? Math.round(cpu.used) + "%" : "—%",
      memory: mem && isNum(mem.used) && isNum(mem.total) && mem.total > 0 ?
        Math.round(mem.used / 1e9) + "/" + Math.round(mem.total / 1e9) + "GB" : "—/—GB"
    };
  }
  // "1 d 21 h", "3 h 5 min", "12 min"
  function formatDuration(sec) {
    if (!isNum(sec) || sec < 0) return "";
    var m = Math.floor(sec / 60), h = Math.floor(m / 60), d = Math.floor(h / 24);
    if (d) return d + " d " + (h % 24) + " h";
    if (h) return h + " h " + (m % 60) + " min";
    return m + " min";
  }
  // A chart's time span: "5 min", "2.5 min", "30 s".
  function spanLabel(ms) {
    if (ms < 60000) return Math.round(ms / 1000) + " s";
    return String(Math.round(ms / 6000) / 10) + " min";
  }
  function pad(n) { return (n < 10 ? "0" : "") + n; }
  function formatClock(ms) {
    var d = new Date(ms);
    return pad(d.getHours()) + ":" + pad(d.getMinutes()) + ":" + pad(d.getSeconds());
  }
  function short(x) { return String(Math.round(x * 100) / 100); }
  // The exact values a chart's pointer reads: percentages to 2 decimals, sizes and rates to 2
  // decimals of their unit with the whole number of bytes beside them.
  function exactPercent(p) { return isNum(p) ? [short(p) + "%", ""] : ["—", ""]; }
  function grouped(n) { return String(Math.round(n)).replace(/\B(?=(\d{3})+(?!\d))/g, ","); }
  function exactBytes(n, per) {
    if (!isNum(n) || n < 0) return ["—", ""];
    var i = 0, v = n;
    while (i < UNITS.length - 1 && v >= 1024) { v /= 1024; i++; }
    if (i === 0) return [Math.round(n) + " B" + per, ""];
    return [v.toFixed(2) + " " + UNITS[i] + per, grouped(n) + " B" + per];
  }
  function exactOf(format) {
    if (format === formatPercent) return exactPercent;
    if (format === formatRate) return function (n) { return exactBytes(n, "/s"); };
    if (format === formatBytes) return function (n) { return exactBytes(n, ""); };
    return function (n) { return [format(n), ""]; };
  }
  // What 100% of the CPU chart is: all of the machine's CPUs.
  function cpuScaleNote(cpus) {
    if (!isNum(cpus) || cpus < 1) return "100% = all vCPUs";
    cpus = Math.round(cpus);
    return cpus === 1 ? "100% = 1 vCPU" : "100% = all " + cpus + " vCPUs";
  }

  // The least of 1, 2 and 5 times a power of ten that is at least v.
  function niceCeil(v) {
    if (!(v > 0)) return 1;
    var e = Math.pow(10, Math.floor(Math.log10(v))), f = v / e;
    return (f <= 1 ? 1 : f <= 2 ? 2 : f <= 5 ? 5 : 10) * e;
  }
  // A chart's vertical scale: its top value and the labels of its top and middle lines.
  var PERCENT = { max: 100, top: "100%", mid: "50%" };
  function bytesScale(max) { return { max: max > 0 ? max : 1, top: formatBytes(max), mid: formatBytes(max / 2) }; }
  // A rate's scale: a round number of a unit above the peak, and at least 1 KiB/s, so an idle
  // machine's few bytes do not fill the chart.
  function rateScale(peak) {
    var v = Math.max(isNum(peak) ? peak : 0, 1024), i = 0;
    while (i < UNITS.length - 1 && v / Math.pow(1024, i) >= 1000) i++;
    var unit = Math.pow(1024, i), nice = niceCeil(v / unit);
    if (nice >= 1000 && i < UNITS.length - 1) { i++; unit *= 1024; nice = niceCeil(v / unit); }
    return { max: nice * unit, top: short(nice) + " " + UNITS[i] + "/s", mid: short(nice / 2) + " " + UNITS[i] + "/s" };
  }

  // ---- samples -----------------------------------------------------------------------------
  // The samples the panel has, with the report's new ones added: a report of another run (the
  // server restarted) replaces them, and those older than the window are dropped.
  function mergeSamples(run, samples, report) {
    var out = report.run === run ? samples.slice() : [];
    var last = out.length ? out[out.length - 1].seq : 0;
    report.samples.forEach(function (s) {
      if (s && isNum(s.seq) && isNum(s.t) && s.seq > last) { out.push(s); last = s.seq; }
    });
    var from = report.now - report.window_seconds * 1000;
    while (out.length && out[0].t < from) out.shift();
    return out;
  }

  // A series as runs of points in the drawing box. A run breaks where a value is missing (a
  // rate the server could not take, after a restart, a stall or a counter reset) or where
  // samples are more than gap apart, so a chart never draws a line across missing time, and
  // the part of the window from before the server's first sample stays empty.
  function segments(samples, value, start, span, max, gap) {
    var out = [], cur = null, prevT = null;
    samples.forEach(function (s) {
      var v = value(s);
      if (!isNum(v) || (prevT != null && s.t - prevT > gap)) cur = null;
      prevT = s.t;
      if (!isNum(v)) return;
      if (!cur) { cur = []; out.push(cur); }
      var x = Math.min(W, Math.max(0, (s.t - start) / span * W)), y = H - Math.min(1, Math.max(0, v / max)) * H;
      cur.push([Math.round(x * 100) / 100, Math.round(y * 100) / 100]);
    });
    return out;
  }
  // A lone point is drawn as a dot (a round-capped line of no length).
  function linePath(segs) {
    return segs.map(function (seg) {
      return "M" + seg[0].join(",") + (seg.length === 1 ? "h0.01" : seg.slice(1).map(function (p) { return "L" + p.join(","); }).join(""));
    }).join("");
  }
  function areaPath(segs) {
    return segs.filter(function (seg) { return seg.length > 1; }).map(function (seg) {
      return "M" + seg[0][0] + "," + H + seg.map(function (p) { return "L" + p.join(","); }).join("") + "L" + seg[seg.length - 1][0] + "," + H + "Z";
    }).join("");
  }
  function lastValue(samples, value) {
    var v = samples.length ? value(samples[samples.length - 1]) : null;
    return isNum(v) ? v : null;
  }
  function peakValue(samples, value) {
    var best = null;
    samples.forEach(function (s) { var v = value(s); if (isNum(v) && (best == null || v > best)) best = v; });
    return best;
  }
  function latest(samples, part) {
    for (var i = samples.length - 1; i >= 0; i--) if (part(samples[i])) return part(samples[i]);
    return null;
  }
  // df's Use%: the blocks in use over what an unprivileged user could have.
  function usedPercent(f) { return f.used + f.free > 0 ? f.used / (f.used + f.free) * 100 : 0; }
  // Disk space: under 80% used is fine, 80% up to 90% a warning, 90% and more short.
  function spaceLevel(p) { return p >= 90 ? "lv-bad" : p >= 80 ? "lv-warn" : "lv-ok"; }

  // ---- the charts --------------------------------------------------------------------------
  // The desktop's colors; the second and third series of a chart are also dashed and dotted,
  // and the legend shows each line as drawn, so no series is told apart by color alone.
  var C = { amber: "#e3a447", blue: "#7fb2ff", teal: "#3fbfa9", purple: "#c9a0ff", red: "#f07a80", gray: "#aab1bf" };
  var DASH = { solid: "", dashed: "6 4", dotted: "1.5 3.5" };
  var FS_STYLES = [[C.amber, "solid"], [C.blue, "dashed"], [C.teal, "dotted"], [C.purple, "solid"], [C.red, "dashed"], [C.gray, "dotted"]];
  var FS_CHARTED = FS_STYLES.length;

  function el(doc, tag, cls, text) {
    var e = doc.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }
  function svgEl(doc, tag, attrs) {
    var e = doc.createElementNS(SVG_NS, tag);
    Object.keys(attrs || {}).forEach(function (k) { e.setAttribute(k, String(attrs[k])); });
    return e;
  }
  function add(parent) {
    for (var i = 1; i < arguments.length; i++) if (arguments[i]) parent.appendChild(arguments[i]);
    return parent;
  }
  function quiet(e) { e.setAttribute("aria-hidden", "true"); return e; }

  // A time-series chart with its scale, time axis and legend. The SVG carries a text summary
  // for screen readers; the legend gives each series' latest value as text.
  //
  // Pointing at the chart (a mouse, a tap or a sideways drag, or the arrow keys while it has
  // the focus) picks the sample nearest in time and shows its time and exact values, with a
  // cursor at it. Nothing is interpolated: in a gap, or with no data, nothing is picked. The
  // pick follows its sample across refreshes and goes when the sample leaves the window.
  // onShow(chart) is called when a pick shows, so the panel can hide the other charts' picks.
  function makeChart(doc, onShow) {
    var fig = el(doc, "figure", "syschart"), plot = el(doc, "div", "sysplot");
    var svg = svgEl(doc, "svg", { viewBox: "0 0 " + W + " " + H, preserveAspectRatio: "none", role: "img" });
    [0, H / 2, H].forEach(function (y) {
      svg.appendChild(svgEl(doc, "line", { "class": "sysgrid-line", x1: 0, x2: W, y1: y, y2: y, "vector-effect": "non-scaling-stroke" }));
    });
    var layer = svgEl(doc, "g", {});
    svg.appendChild(layer);
    var cursor = svgEl(doc, "line", { "class": "syscursor", x1: 0, x2: 0, y1: 0, y2: H, "vector-effect": "non-scaling-stroke", display: "none" });
    svg.appendChild(cursor);
    var top = quiet(el(doc, "span", "sysy systop")), mid = quiet(el(doc, "span", "sysy sysmid")), empty = quiet(el(doc, "span", "sysempty"));
    var tip = quiet(el(doc, "div", "systip")), said = el(doc, "span", "vh");
    tip.hidden = true;
    said.setAttribute("role", "status");
    plot.setAttribute("tabindex", "0");
    plot.setAttribute("role", "group");
    add(plot, svg, top, mid, empty, tip, said);
    var axis = quiet(el(doc, "div", "sysx")), xl = el(doc, "span"), xm = el(doc, "span"), xr = el(doc, "span", null, "now");
    add(axis, xl, xm, xr);
    var legend = el(doc, "ul", "syslegend");
    add(fig, plot, axis, legend);
    var sig = null, parts = [], last = null, pick = null, api;

    function build(series) {
      layer.replaceChildren();
      legend.replaceChildren();
      parts = series.map(function (s) {
        var area = s.area ? svgEl(doc, "path", { "class": "sysarea", fill: s.color }) : null;
        var line = svgEl(doc, "path", { "class": "sysline", fill: "none", stroke: s.color, "vector-effect": "non-scaling-stroke" });
        if (DASH[s.line]) line.setAttribute("stroke-dasharray", DASH[s.line]);
        add(layer, area, line);
        var li = el(doc, "li"), sw = quiet(el(doc, "i", "sysswatch sw-" + s.line)), val = el(doc, "b");
        sw.style.borderTopColor = s.color;
        add(legend, add(li, sw, el(doc, "span", null, s.label), doc.createTextNode(" "), val));
        return { area: area, line: line, val: val };
      });
    }

    // d: {title, series: [{key, label, color, line, area, value(sample), format(v)}], samples,
    // start, span, gap, scale: {max, top, mid}, empty: the text while there is nothing to draw}
    function update(d) {
      var key = d.series.map(function (s) { return [s.key, s.label, s.color, s.line, !!s.area].join(" "); }).join("|");
      if (key !== sig) { sig = key; build(d.series); }
      var drawn = false, summary = [];
      d.series.forEach(function (s, i) {
        var segs = segments(d.samples, s.value, d.start, d.span, d.scale.max, d.gap), p = parts[i];
        p.line.setAttribute("d", linePath(segs));
        if (p.area) p.area.setAttribute("d", areaPath(segs));
        var now = lastValue(d.samples, s.value);
        p.val.textContent = s.format(now);
        if (segs.length) drawn = true;
        if (now != null) summary.push(s.label + " " + s.format(now) + " now, peak " + s.format(peakValue(d.samples, s.value)));
      });
      top.textContent = d.scale.top;
      mid.textContent = d.scale.mid;
      xl.textContent = spanLabel(d.span) + " ago";
      xm.textContent = spanLabel(d.span / 2) + " ago";
      empty.textContent = drawn ? "" : d.empty;
      empty.hidden = drawn;
      svg.setAttribute("aria-label", d.title + " over the last " + spanLabel(d.span) + ": " +
        (summary.length ? summary.join("; ") : d.empty || "no data"));
      plot.setAttribute("aria-label", d.title + " chart; arrow keys read each sample");
      last = d;
      if (pick != null) { var keep = picks().filter(function (s) { return s.seq === pick; })[0]; if (keep) show(keep, false); else hide(); }
    }

    // The samples a pointer can pick: in the window, with a value for at least one series.
    function picks() {
      if (!last) return [];
      return last.samples.filter(function (s) {
        return s.t >= last.start && s.t <= last.start + last.span && last.series.some(function (x) { return isNum(x.value(s)); });
      });
    }
    // The sample nearest the time t, none farther than half a gap (in a gap, or with no data).
    function nearest(t) {
      var best = null;
      picks().forEach(function (s) { if (!best || Math.abs(s.t - t) < Math.abs(best.t - t)) best = s; });
      return best && Math.abs(best.t - t) <= last.gap / 2 ? best : null;
    }
    function show(s, announce) {
      pick = s.seq;
      var f = Math.min(1, Math.max(0, (s.t - last.start) / last.span)), x = Math.round(f * W * 100) / 100;
      cursor.setAttribute("x1", x); cursor.setAttribute("x2", x);
      cursor.removeAttribute("display");
      var head = el(doc, "div", "systiph"), list = el(doc, "ul"), text = [];
      add(head, el(doc, "b", null, formatClock(s.t)), last.note ? el(doc, "small", null, last.note) : null);
      last.series.forEach(function (x) {
        var v = exactOf(x.format)(x.value(s)), li = el(doc, "li"), sw = el(doc, "i", "sysswatch sw-" + x.line);
        sw.style.borderTopColor = x.color;
        add(list, add(li, sw, el(doc, "span", null, x.label), el(doc, "b", null, v[0]), v[1] ? el(doc, "small", null, v[1]) : null));
        text.push(x.label + " " + v[0]);
      });
      tip.replaceChildren(head, list);
      tip.hidden = false;
      // Beside the cursor, on whichever side it fits, and never outside the chart.
      var pw = plot.getBoundingClientRect().width, tw = tip.getBoundingClientRect().width;
      if (pw > 0 && tw > 0) {
        var px = f * pw, left = px + 10 + tw <= pw ? px + 10 : px - 10 - tw;
        tip.style.left = Math.round(Math.max(0, Math.min(pw - tw, left))) + "px";
      } else tip.style.left = f > 0.5 ? "0px" : Math.round(f * 100) + "%";
      if (announce) said.textContent = last.title + " at " + formatClock(s.t) + ": " + text.join(", ");
      if (onShow) onShow(api);
    }
    function hide() {
      if (pick == null && tip.hidden) return;
      pick = null;
      cursor.setAttribute("display", "none");
      tip.hidden = true;
      tip.replaceChildren();
      said.textContent = "";
    }
    function at(e) {
      var r = plot.getBoundingClientRect();
      if (!last || !(r.width > 0)) return null;
      return nearest(last.start + Math.min(1, Math.max(0, (e.clientX - r.left) / r.width)) * last.span);
    }
    function point(e) { var s = at(e); if (s) show(s, false); else hide(); }
    plot.addEventListener("pointermove", point);
    plot.addEventListener("pointerdown", point);
    // A tap stays to be read; a mouse leaving takes it away, and so does a touch the browser
    // takes over to scroll the page (touch-action: pan-y keeps vertical scrolling).
    plot.addEventListener("pointerleave", function (e) { if (e.pointerType !== "touch") hide(); });
    plot.addEventListener("pointercancel", hide);
    plot.addEventListener("blur", hide);
    plot.addEventListener("keydown", function (e) {
      if (e.key === "Escape") {
        if (pick == null) return;
        hide(); e.stopPropagation(); e.preventDefault();
        return;
      }
      var keys = { ArrowLeft: -1, ArrowRight: 1, Home: -Infinity, End: Infinity };
      if (!(e.key in keys) || e.altKey || e.ctrlKey || e.metaKey) return;
      var list = picks();
      e.preventDefault();
      if (!list.length) { hide(); return; }
      var i = -1;
      list.forEach(function (s, j) { if (s.seq === pick) i = j; });
      var step = keys[e.key];
      i = step === -Infinity ? 0 : step === Infinity || i < 0 ? list.length - 1 : Math.max(0, Math.min(list.length - 1, i + step));
      show(list[i], true);
    });
    api = { el: fig, svg: svg, legend: legend, update: update, hide: hide, picked: function () { return pick; } };
    return api;
  }

  // ---- the cards ---------------------------------------------------------------------------
  // Each card is a chart of one source, with a line of context under its title; view() says
  // what to draw from the report and the samples.
  function cpuOf(k) { return function (s) { return s.cpu ? s.cpu[k] : null; }; }
  function memOf(k) { return function (s) { return s.memory ? s.memory[k] : null; }; }
  function diskOf(k) { return function (s) { return s.disk ? s.disk[k] : null; }; }
  function netOf(k) { return function (s) { return s.net ? s.net[k] : null; }; }
  function fsOf(mount) { return function (s) { return s.fs && isNum(s.fs[mount]) ? s.fs[mount] : null; }; }
  function peakOf(samples, values) {
    var best = 0;
    values.forEach(function (v) { best = Math.max(best, peakValue(samples, v) || 0); });
    return best;
  }

  var CARDS = [
    { id: "cpu", title: "CPU", source: "cpu", view: function (rep) {
      var h = rep.host || {};
      var meta = [cpuScaleNote(h.cpus), Array.isArray(h.load) ? "load " + h.load.map(function (x) { return isNum(x) ? x.toFixed(2) : "?"; }).join(" ") : ""];
      return { meta: meta.filter(Boolean).join(" · "), note: cpuScaleNote(h.cpus), scale: PERCENT, empty: "Measuring…", series: [
        { key: "used", label: "Used", color: C.amber, line: "solid", area: true, value: cpuOf("used"), format: formatPercent },
        { key: "iowait", label: "I/O wait", color: C.blue, line: "dashed", value: cpuOf("iowait"), format: formatPercent },
        { key: "steal", label: "Steal", color: C.red, line: "dotted", value: cpuOf("steal"), format: formatPercent }
      ] };
    } },
    { id: "memory", title: "Memory", source: "memory", view: function (rep, samples) {
      var m = latest(samples, function (s) { return s.memory; });
      var series = [{ key: "used", label: "Used", color: C.teal, line: "solid", area: true, value: memOf("used"), format: formatBytes }];
      if (m && m.swap_total > 0) series.push({ key: "swap", label: "Swap used", color: C.purple, line: "dashed", value: memOf("swap_used"), format: formatBytes });
      var meta = m ? formatBytes(m.available) + " available of " + formatBytes(m.total) +
        (m.swap_total > 0 ? " · swap " + formatBytes(m.swap_used) + " of " + formatBytes(m.swap_total) : " · no swap") : "";
      return { meta: meta, scale: m ? bytesScale(Math.max(m.total, m.swap_total || 0)) : bytesScale(1), empty: "No data", series: series };
    } },
    { id: "disk", title: "Disk I/O", source: "disk", view: function (rep, samples) {
      var disks = (rep.counted && rep.counted.disks) || [], read = diskOf("read"), write = diskOf("write");
      return { meta: disks.length ? "Physical disks: " + disks.join(", ") : "", scale: rateScale(peakOf(samples, [read, write])),
        empty: disks.length || rep.errors && rep.errors.disk ? "Measuring…" : "No physical disks found", series: [
          { key: "read", label: "Read", color: C.blue, line: "solid", area: true, value: read, format: formatRate },
          { key: "write", label: "Write", color: C.amber, line: "dashed", value: write, format: formatRate }
        ] };
    } },
    { id: "net", title: "Network", source: "net", view: function (rep, samples) {
      var nics = (rep.counted && rep.counted.interfaces) || [], rx = netOf("receive"), tx = netOf("transmit");
      return { meta: nics.length ? "Interfaces: " + nics.join(", ") : "", scale: rateScale(peakOf(samples, [rx, tx])),
        empty: nics.length || rep.errors && rep.errors.net ? "Measuring…" : "No physical interfaces found", series: [
          { key: "rx", label: "Receive", color: C.teal, line: "solid", area: true, value: rx, format: formatRate },
          { key: "tx", label: "Transmit", color: C.purple, line: "dashed", value: tx, format: formatRate }
        ] };
    } },
    { id: "fs", title: "Disk space", source: "filesystems", view: function (rep) {
      var fss = rep.filesystems || [];
      return { meta: fss.length ? "Used space, as df shows it" : "", scale: PERCENT, empty: "No disk filesystems found",
        series: fss.slice(0, FS_CHARTED).map(function (f, i) {
          return { key: f.mount, label: f.mount, color: FS_STYLES[i][0], line: FS_STYLES[i][1], value: fsOf(f.mount), format: formatPercent };
        }) };
    } }
  ];

  // The disk filesystems' free space, one row and bar each.
  function fillFilesystems(doc, box, fss) {
    box.replaceChildren();
    fss.forEach(function (f) {
      var used = usedPercent(f), row = el(doc, "div", "sysfs"), head = el(doc, "div", "sysfsh");
      add(head, el(doc, "b", null, f.mount), el(doc, "span", null, formatBytes(f.free) + " free of " + formatBytes(f.size)));
      var bar = quiet(el(doc, "div", "bar")), fill = el(doc, "div", spaceLevel(used));
      fill.style.width = Math.min(100, used).toFixed(1) + "%";
      bar.appendChild(fill);
      add(box, add(row, head, bar, el(doc, "small", null, formatPercent(used) + " used · " + f.type + " · " + f.source)));
    });
  }

  // ---- the panel ---------------------------------------------------------------------------
  // createSystemPanel shows the panel in o.container. o.getJSON(url) answers a GET on this
  // site (a promise of the parsed body); o.hidden() says whether the page is hidden; o.now()
  // is the time; o.onClose() is called by the panel's Close button. o.setTimeout and
  // o.clearTimeout default to the window's.
  //
  // With o.onSummary the toolbar reads even when the panel is folded.
  // A hidden page stops the timer and visibility() resumes it immediately.
  function createSystemPanel(o) {
    var doc = o.doc, box = o.container;
    var setT = o.setTimeout || setTimeout, clearT = o.clearTimeout || clearTimeout;
    var isOpen = false, timer = null, inflight = false, failures = 0;
    var run = "", samples = [], report = null, receivedAt = 0;
    // The top processes: shown from Load until Hide; at is when the list shown came in; tell
    // asks for the next list to be announced (it was asked for by hand), told is that
    // announcement.
    var procs = { sort: "cpu", shown: false, inflight: false, list: null, at: 0, failed: false, tell: false, told: "" };
    var v = null; // the panel's elements, made on first open

    function hidden() { return !!(o.hidden && o.hidden()); }
    function every() { return report && report.every_seconds > 0 ? report.every_seconds : 5; }
    function stop() { if (timer != null) { clearT(timer); timer = null; } }
    function later(ms) {
      stop();
      if ((isOpen || o.onSummary) && !hidden()) timer = setT(function () { timer = null; poll(); }, ms);
    }
    // The next poll: every interval; after failures it waits longer, up to 30 seconds.
    function nextDelay() {
      if (failures) return failures <= 2 ? every() * 1000 : failures <= 5 ? 15000 : 30000;
      return every() * 1000;
    }
    function url() {
      if (!run) return SYSTEM_URL;
      return SYSTEM_URL + "?run=" + encodeURIComponent(run) + "&since=" + (samples.length ? samples[samples.length - 1].seq : 0);
    }
    function ask(u) { return new Promise(function (resolve) { resolve(o.getJSON(u)); }); }

    function poll() {
      if ((!isOpen && !o.onSummary) || hidden() || inflight) return;
      inflight = true;
      stop();
      ask(url()).then(function (rep) {
        if (!rep || typeof rep.run !== "string" || !Array.isArray(rep.samples) || !isNum(rep.now)) throw new Error("not a system report");
        return rep;
      }).then(function (rep) {
        samples = mergeSamples(run, samples, rep);
        run = rep.run; report = rep; receivedAt = o.now(); failures = 0;
      }, function () {
        failures++;
      }).then(function () {
        inflight = false;
        if (o.onSummary) o.onSummary(summary(failures ? null : samples[samples.length - 1]));
        later(nextDelay());
        if (!isOpen) return;
        render();
        if (!failures && !hidden() && procs.shown) loadProcesses(true);
      });
    }

    // Reads the top processes now: on Load, Refresh, Retry and a new sort, and with each new
    // sample while the list is shown (auto). One read at a time; the refresh with the charts
    // skips a list that came in under 2 seconds ago (after a Refresh, say).
    function loadProcesses(auto) {
      if (!isOpen || !procs.shown || procs.inflight) return;
      if (auto && procs.list && procs.list.sort === procs.sort && o.now() - procs.at < PROCESS_SHARE_MS) return;
      var sort = procs.sort;
      procs.inflight = true;
      renderProcesses();
      ask(PROCESSES_URL + "?sort=" + sort + "&limit=" + PROCESS_LIMIT).then(function (l) {
        if (!l || !Array.isArray(l.processes)) throw new Error("not a process list");
        return l;
      }).then(function (l) {
        procs.list = l; procs.at = o.now(); procs.failed = false;
      }, function () {
        procs.failed = true;
      }).then(function () {
        procs.inflight = false;
        if (isOpen && procs.shown && sort !== procs.sort) { loadProcesses(); return; } // the sort changed meanwhile
        // A list asked for by hand is announced; one refreshed with the charts is not.
        if (!procs.failed) procs.told = procs.tell && isOpen ? "Top processes by " + sortName(sort) + ", updated " + formatClock(procs.at) : "";
        procs.tell = false;
        if (isOpen) renderProcesses();
      });
    }
    function sortName(sort) { return sort === "memory" ? "memory" : "CPU"; }
    // Load, Refresh and Retry: show the list and read it now. With a read already out, that
    // read's answer is the one asked for, so nothing is read twice.
    function askProcesses() {
      procs.shown = true;
      procs.tell = true; procs.told = "";
      renderProcesses();
      loadProcesses();
    }
    // Hide: the list stops refreshing until it is loaded again.
    function hideProcesses() {
      procs.shown = false;
      procs.tell = false; procs.told = "";
      if (doc.activeElement === v.hide) v.load.focus();
      renderProcesses();
    }

    // ---- building ----
    function build() {
      v = { cards: [] };
      var head = el(doc, "div", "syshdr");
      v.title = el(doc, "h2", null, "System");
      v.title.id = "sysTitle";
      v.info = el(doc, "span", "sysinfo");
      v.status = el(doc, "span", "sysstatus");
      v.status.setAttribute("role", "status");
      v.close = el(doc, "button", "btn", "Close");
      v.close.type = "button";
      v.close.title = "Close System (Esc)";
      v.close.addEventListener("click", function () { if (o.onClose) o.onClose(); });
      add(head, v.title, v.info, v.status, v.close);

      v.state = el(doc, "div", "sysstate");
      v.grid = el(doc, "div", "sysgrid");
      CARDS.forEach(function (def) {
        var card = el(doc, "section", "syscard"), h = el(doc, "h3", null, def.title), meta = el(doc, "span", "sysmeta");
        h.id = "sys-h-" + def.id;
        card.setAttribute("aria-labelledby", h.id);
        card.setAttribute("data-card", def.id);
        var chart = makeChart(doc, function (shown) {
          v.cards.forEach(function (o) { if (o.chart !== shown) o.chart.hide(); });
        }), err = el(doc, "p", "syserr");
        err.hidden = true;
        add(card, add(el(doc, "div", "syscardh"), h, meta), chart.el, err);
        var c = { def: def, el: card, meta: meta, chart: chart, err: err };
        if (def.id === "fs") { c.list = el(doc, "div", "sysfslist"); card.appendChild(c.list); }
        v.cards.push(c);
        v.grid.appendChild(card);
      });
      v.grid.appendChild(buildProcesses());
      box.replaceChildren(head, v.state, v.grid);
    }

    // The top processes card: its title, then a Load button (Refresh once loaded, Retry after
    // a failure) with Hide and the time of the list, a status line screen readers hear, and
    // the list with its sort buttons, shown from Load until Hide.
    function buildProcesses() {
      var card = el(doc, "section", "syscard sysprocs");
      var h = el(doc, "h3", null, "Top processes");
      h.id = "sys-h-procs";
      card.setAttribute("aria-labelledby", h.id);
      card.setAttribute("data-card", "processes");
      var head = add(el(doc, "div", "syscardh"), h, el(doc, "span", "sysmeta", "by CPU or memory, on demand · CPU 100% = 1 vCPU"));
      var bar = el(doc, "div", "sysprocbar");
      v.load = el(doc, "button", "btn sysload", "Load processes");
      v.load.type = "button";
      v.load.setAttribute("aria-controls", "sys-procs-list");
      v.load.addEventListener("click", askProcesses);
      v.hide = el(doc, "button", "btn", "Hide");
      v.hide.type = "button";
      v.hide.setAttribute("aria-controls", "sys-procs-list");
      v.hide.addEventListener("click", hideProcesses);
      v.procAt = el(doc, "span", "sysprocat");
      add(bar, v.load, v.hide, v.procAt);
      v.procState = el(doc, "p", "sysnote procstate");
      v.procState.setAttribute("role", "status");
      v.procBody = el(doc, "div", "sysprocbody");
      v.procBody.id = "sys-procs-list";
      var tools = el(doc, "div", "systools");
      tools.setAttribute("role", "group");
      tools.setAttribute("aria-label", "Sort processes by");
      tools.appendChild(el(doc, "span", null, "Sort by"));
      v.sorts = [["cpu", "CPU"], ["memory", "Memory"]].map(function (s) {
        var b = el(doc, "button", "btn", s[1]);
        b.type = "button";
        b.setAttribute("data-sort", s[0]);
        b.addEventListener("click", function () {
          if (procs.sort === s[0]) return;
          procs.sort = s[0];
          procs.tell = true; procs.told = "";
          renderProcesses();
          loadProcesses();
        });
        tools.appendChild(b);
        return b;
      });
      v.table = el(doc, "table", "systable");
      v.caption = el(doc, "caption", "vh");
      var thead = el(doc, "thead"), tr = el(doc, "tr");
      [["Process", ""], ["CPU", "num"], ["Memory", "num"]].forEach(function (c) {
        var th = el(doc, "th", c[1], c[0]);
        th.setAttribute("scope", "col");
        if (c[0] === "CPU") th.title = "100% = 1 vCPU";
        tr.appendChild(th);
      });
      v.tbody = el(doc, "tbody");
      add(v.table, v.caption, add(thead, tr), v.tbody);
      v.procNote = el(doc, "p", "sysnote procnote");
      add(v.procBody, tools, v.table, v.procNote);
      add(card, head, bar, v.procState, v.procBody);
      return card;
    }

    // ---- rendering ----
    function setStatus(text, bad) {
      if (v.status.textContent !== text) v.status.textContent = text; // announced only on change
      v.status.classList.toggle("bad", !!bad);
    }

    function render() {
      if (!report) {
        setStatus(failures ? "Not answering" : "Loading…", failures > 0);
        v.info.textContent = "";
        v.grid.hidden = true;
        v.state.hidden = false;
        v.state.replaceChildren();
        if (!failures) { v.state.appendChild(el(doc, "p", "sysnote", "Reading this machine…")); return; }
        var retry = el(doc, "button", "btn", "Retry");
        retry.type = "button";
        retry.addEventListener("click", function () { poll(); });
        add(v.state, el(doc, "p", "syserr", "Could not reach the desktop platform for this machine's numbers."), retry);
        return;
      }
      v.state.hidden = true;
      v.grid.hidden = false;
      var stale = o.now() - receivedAt > 3 * every() * 1000;
      if (failures) setStatus("Not answering · showing the last numbers", true);
      else if (hidden()) setStatus("Paused", false);
      else if (stale) setStatus("Updating…", false);
      else setStatus("Live · every " + every() + " s", false);
      var up = report.host && report.host.uptime_seconds > 0 ? "Up " + formatDuration(report.host.uptime_seconds) + " · " : "";
      v.info.textContent = up + "updated " + formatClock(receivedAt);

      var now = report.now, span = report.window_seconds * 1000, errors = report.errors || {};
      v.cards.forEach(function (c) {
        var d = c.def.view(report, samples), err = errors[c.def.source];
        c.meta.textContent = d.meta;
        c.err.hidden = !err;
        c.err.textContent = err ? "Unavailable: " + err : "";
        c.chart.update({ title: c.def.title, series: d.series, samples: samples, start: now - span, span: span,
          gap: 3 * every() * 1000, scale: d.scale, note: d.note, empty: err ? "Unavailable" : d.empty });
        if (c.list) fillFilesystems(doc, c.list, report.filesystems || []);
      });
      renderProcesses();
    }

    function renderProcesses() {
      if (!v) return;
      var l = procs.list, shown = procs.shown;
      // A read asked for by hand, or the first one, shows on the button; a list refreshed with
      // the charts does not, so the button does not flicker every few seconds.
      var busy = shown && procs.inflight && (procs.tell || !l), failed = procs.failed && !busy;
      var label = "Load processes";
      if (busy) label = l ? "Refreshing…" : "Loading…";
      else if (shown && failed) label = "Retry";
      else if (shown && l) label = "Refresh processes";
      v.load.textContent = label;
      // aria-disabled rather than disabled, so the button keeps the focus while it reads
      if (busy) v.load.setAttribute("aria-disabled", "true"); else v.load.removeAttribute("aria-disabled");
      v.hide.hidden = !shown;
      v.procAt.hidden = !shown || !l;
      v.procAt.textContent = l ? "Updated " + formatClock(procs.at) : "";
      v.procBody.hidden = !shown;
      v.procBody.setAttribute("aria-busy", String(busy));
      // The status line: what is going on, or after a list asked for by hand, which list it
      // is (for screen readers only). It changes only when that does, so a list refreshed
      // with the charts is not announced.
      var msg = "", cls = "sysnote";
      if (shown && failed) {
        cls = "syserr";
        msg = l ? "Could not refresh the list; it shows the last one read." : "Could not read the processes; trying again shortly.";
      } else if (busy && !l) msg = "Measuring CPU use for a second…";
      else if (shown && procs.told) { cls = "vh"; msg = procs.told; }
      v.procState.className = cls + " procstate";
      if (v.procState.textContent !== msg) v.procState.textContent = msg;

      v.sorts.forEach(function (b) { b.setAttribute("aria-pressed", String(b.getAttribute("data-sort") === procs.sort)); });
      v.caption.textContent = "Top processes by " + sortName(procs.sort);
      if (!l) {
        v.table.hidden = true;
        v.procNote.textContent = "";
        return;
      }
      v.table.hidden = false;
      v.tbody.replaceChildren();
      l.processes.forEach(function (p) {
        var tr = el(doc, "tr"), name = el(doc, "td", "pname");
        add(name, el(doc, "b", null, p.name || "?"), el(doc, "small", null,
          [p.user, "pid " + p.pid, p.threads > 1 ? p.threads + " threads" : ""].filter(Boolean).join(" · ")));
        add(v.tbody, add(tr, name, el(doc, "td", "num", formatPercent(p.cpu)), el(doc, "td", "num", formatBytes(p.memory))));
      });
      v.procNote.textContent = "CPU is the share of one CPU over the last " + short(l.interval_seconds) +
        " s: 100% is one CPU, as top shows it. Memory is resident memory. " + l.total + (l.total === 1 ? " process" : " processes") +
        " in all; only their names are read, never their command lines or environments.";
    }

    function open() {
      isOpen = true;
      if (!v) build();
      render();
      poll();
    }
    function close() {
      isOpen = false;
      if (!o.onSummary) stop();
      if (v) v.cards.forEach(function (c) { c.chart.hide(); });
    }
    // The page was hidden or shown again.
    function visibility() {
      if (hidden()) { stop(); if (isOpen && report) render(); }
      else poll();
    }

    if (o.onSummary) poll();
    return { open: open, close: close, visibility: visibility, isOpen: function () { return isOpen; },
      samples: function () { return samples.slice(); } };
  }

  return {
    SYSTEM_URL: SYSTEM_URL,
    PROCESSES_URL: PROCESSES_URL,
    formatBytes: formatBytes,
    formatRate: formatRate,
    formatPercent: formatPercent,
    formatDuration: formatDuration,
    exactPercent: exactPercent,
    exactBytes: exactBytes,
    cpuScaleNote: cpuScaleNote,
    spanLabel: spanLabel,
    niceCeil: niceCeil,
    rateScale: rateScale,
    bytesScale: bytesScale,
    mergeSamples: mergeSamples,
    segments: segments,
    linePath: linePath,
    areaPath: areaPath,
    usedPercent: usedPercent,
    spaceLevel: spaceLevel,
    makeChart: makeChart,
    createSystemPanel: createSystemPanel
  };
});
