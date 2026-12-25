// File Transfers on the desktop page: the agents' requests waiting for you and your shared folders,
// read from the desktop platform (GET /desk-api/transfers), with uploads, downloads, single
// files or one streamed ZIP, Complete or Done for requests, Unmount and Mount again for managed
// folders, and Delete after a confirmation. desktop.html carries this script inline, as it does
// the others; the tests in testdata/ run it under Node.
//
// The browser never names a session or a path on the machine: it creates a transfer from a
// title, a kind, an access and a lifetime, and the server places its files. Files are never
// previewed, extracted or overwritten here; names and every other text from the server are
// shown with textContent only.
(function (root, factory) {
  var api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskTransfers = api;
})(this, function () {
  "use strict";

  var BASE = "/desk-api/transfers";
  // Every call that changes something carries this header; the server refuses it otherwise,
  // and checks that the request's Origin is this site.
  var CSRF_HEADER = "X-Desk-Request";
  var ID_RE = /^[0-9a-f]{32}$/;
  // A request takes at most this many files unless it says otherwise, and at most this many
  // are picked at once: more go in one archive.
  var DEFAULT_MAX = 50, BULK_LIMIT = 50;
  // Downloading more than this many files one by one suggests a ZIP; more than BULK_LIMIT
  // takes one.
  var ZIP_SUGGEST = 10;
  var MAX_TTL = 336, SENSITIVE_TTL = 24;
  var TTL_CHOICES = [1, 4, 12, 24, 72, 168, 336];

  var KIND = { mount: "Shared folder", upload: "Upload", download: "Download" };
  var ACCESS = { both: "Upload and download", upload: "Upload only", download: "Download only" };
  var STATUS = { active: "Active", completed: "Completed", unmounted: "Unmounted" };

  // ---- pure helpers --------------------------------------------------------------------

  function isId(s) { return typeof s === "string" && ID_RE.test(s); }
  function transferLink(id) { return "/desktop?transfer=" + id; }
  // The absolute link to one transfer on this site, with no other query, or "" when the origin
  // is not an http(s) origin or the id is not a transfer id.
  function transferURL(origin, id) {
    if (!isId(id) || typeof origin !== "string" || !/^https?:\/\/[^\/?#\s]+$/.test(origin)) return "";
    return origin + transferLink(id);
  }
  // Where a shared folder's files are on this machine, or "" for anything else: the server's
  // absolute shared_path, or, from an older server that does not send it, the folder its id
  // names. Only a transfer you made by hand (no session) has one.
  var INBOX_DIR = "~/.local/share/remote-dev-desktop/transfers/inbox/";
  function isPersonal(t) { return !!t && !t.session_id; }
  function cleanAbs(p) {
    return typeof p === "string" && p.charAt(0) === "/" && p.length > 1 && !/[\u0000-\u001f\u007f]/.test(p) &&
      !/(^|\/)\.\.?(\/|$)/.test(p) ? p.replace(/\/+$/, "") : "";
  }
  function folderPath(t) {
    if (!isPersonal(t) || !isId(t.id) || (t.status !== "active" && t.status !== "completed")) return "";
    if (t.shared_path !== undefined && t.shared_path !== null && t.shared_path !== "") return cleanAbs(t.shared_path);
    return INBOX_DIR + t.id;
  }
  // The older name, kept for callers that still use it.
  var inboxPath = folderPath;
  // Where one file of a shared folder is on this machine, or "": the server's own path for it
  // when it sends one, otherwise the folder's path and the name the server stored.
  function filePath(t, f) {
    var dir = folderPath(t);
    if (!dir || !f || nameProblem(f.name)) return "";
    var own = f.shared_path || f.path;
    if (typeof own === "string" && own) {
      own = cleanAbs(own);
      return own && own.slice(own.lastIndexOf("/") + 1) === f.name ? own : "";
    }
    return dir + "/" + f.name;
  }
  // The transfer a link of this site opens (/desktop?transfer=<id>), or "".
  function linkTarget(href, origin) {
    if (typeof href !== "string" || !href) return "";
    try {
      var u = new URL(href, origin);
      if (u.origin !== origin || u.pathname !== "/desktop") return "";
      var id = u.searchParams.get("transfer");
      return isId(id) ? id : "";
    } catch (e) { return ""; }
  }
  // Transfer links in the dashboard (an agent's link in a conversation) open the panel.
  var watchedDocs = typeof WeakSet === "function" ? new WeakSet() : null;
  function plainClick(e) { return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey; }
  function interceptTransferLinks(doc, origin, open) {
    if (!doc || !watchedDocs || watchedDocs.has(doc)) return false;
    watchedDocs.add(doc);
    doc.addEventListener("click", function (e) {
      if (e.defaultPrevented || !plainClick(e)) return;
      var a = e.target && e.target.closest ? e.target.closest("a[href]") : null;
      if (!a) return;
      var id = linkTarget(typeof a.href === "string" ? a.href : a.getAttribute("href"), origin);
      if (!id) return;
      e.preventDefault();
      e.stopPropagation();
      open(id, a);
    }, true);
    return true;
  }

  function fileURL(id, name) { return BASE + "/" + id + "/files/" + encodeURIComponent(name); }
  // The streamed ZIP of some files, or of all of them when names is empty.
  function zipURL(id, names) {
    var q = (names || []).map(function (n) { return "name=" + encodeURIComponent(n); }).join("&");
    return BASE + "/" + id + "/zip" + (q ? "?" + q : "");
  }

  function files(t) { return t && Array.isArray(t.files) ? t.files.filter(function (f) { return f && typeof f.name === "string"; }) : []; }
  function exts(t) {
    return t && Array.isArray(t.extensions) ? t.extensions.filter(function (x) { return typeof x === "string" && x; })
      .map(function (x) { x = x.toLowerCase(); return x.charAt(0) === "." ? x : "." + x; }) : [];
  }
  function allowedName(name, list) {
    if (!list.length) return true;
    var low = String(name).toLowerCase();
    // >= so an extension also allows the dotfile of exactly that name (.env), as the gateway does.
    return list.some(function (x) { return low.length >= x.length && low.slice(-x.length) === x; });
  }
  // What is wrong with a file name, or "": a flat name the server can store as given.
  function nameProblem(name) {
    if (typeof name !== "string" || !name) return "has no name";
    if (name === "." || name === "..") return "is not a file name";
    if (/[\/\\]/.test(name)) return "has a folder in its name";
    if (/[\u0000-\u001f\u007f]/.test(name)) return "has control characters in its name";
    if (name.trim() !== name) return "starts or ends with a space";
    if (byteLength(name) > 255) return "has a name longer than 255 bytes";
    return "";
  }

  function byteLength(s) {
    if (typeof TextEncoder === "function") return new TextEncoder().encode(s).length;
    return encodeURIComponent(s).replace(/%[0-9A-F]{2}/gi, "x").length;
  }

  function isRequest(t) { return !!(t && t.session_id) && (t.kind === "upload" || t.kind === "download"); }
  function isPending(t) { return isRequest(t) && t.status === "active"; }
  function canUpload(t) { return !!t && t.status === "active" && t.kind !== "download" && (t.access === "upload" || t.access === "both"); }
  function canDownload(t) {
    return !!t && (t.access === "download" || t.access === "both") && (t.status === "active" || t.status === "completed");
  }
  // Files leave an active upload or folder before it completes; a download snapshot stays as published.
  function canRemoveFile(t) { return canUpload(t); }
  function canComplete(t) { return !!t && t.status === "active" && (t.kind === "upload" || t.kind === "download"); }

  // A transfer's file count rules: min and max files, and the allowed extensions. cap is how
  // many files the gateway actually holds: an upload request takes at most BULK_LIMIT, so
  // one with max_files above that (bulk) is also met by one .zip archive, never extracted.
  // When even min_files is above the cap (zipOnly), only that single .zip can complete it.
  function limits(t) {
    var upload = t && t.kind === "upload", mount = t && t.kind === "mount", list = exts(t);
    var min = t && typeof t.min_files === "number" && t.min_files > 0 ? t.min_files : upload ? 1 : 0;
    // A shared folder holds at most DEFAULT_MAX files, as the gateway enforces.
    var max = t && typeof t.max_files === "number" && t.max_files > 0 ? t.max_files :
      upload ? Math.max(DEFAULT_MAX, min) : mount ? DEFAULT_MAX : Infinity;
    var cap = upload ? Math.min(max, BULK_LIMIT) : max;
    var bulk = !!upload && max > BULK_LIMIT && allowedName("x.zip", list);
    return { min: min, max: max, cap: cap, bulk: bulk, zipOnly: bulk && min > cap, exts: list };
  }
  function plural(n, one, many) { return n + " " + (n === 1 ? one : many || one + "s"); }
  function isZip(name) { return allowedName(name, [".zip"]); }
  function countText(min, max) {
    return min === max ? "exactly " + plural(max, "file") : min > 1 ? min + " to " + max + " files" : "up to " + plural(max, "file");
  }
  function rulesText(t) {
    var l = limits(t), parts = [];
    if (l.zipOnly) parts.push("one .zip archive holding " + countText(l.min, l.max) + " (more than " + BULK_LIMIT + " files go only in a .zip)");
    else if (l.bulk) parts.push(countText(l.min, l.cap) + ", or one .zip archive holding up to " + plural(l.max, "file"));
    else if (l.max !== Infinity) parts.push(countText(l.min, l.max));
    else if (l.min > 1) parts.push("at least " + l.min + " files");
    if (l.exts.length) parts.push(l.exts.join(", ") + " only");
    return parts.join(" · ");
  }
  // Whether one .zip uploaded now, with queued more files waiting, would meet the request:
  // as the whole answer of a bulk request, or as one more file within its count.
  function zipAllowed(t, queued) {
    var l = limits(t), n = files(t).length + (queued || 0);
    if (!allowedName("x.zip", l.exts)) return false;
    if (l.bulk && n === 0) return true;
    return !l.zipOnly && n + 1 <= l.cap && n + 1 >= l.min;
  }

  // Sorts picked files into those to upload and those refused, by name, type and count.
  // queued: names already waiting or uploading. Nothing on the server is overwritten.
  // suggest: a ZIP suggestion when many files go and one .zip would do; hint: the drop zone's text.
  function planUpload(t, picked, queued) {
    picked = picked || [];
    var l = limits(t), have = Object.create(null), q = queued || [];
    var out = { ok: [], refused: [], blocked: "", archive: "", suggest: "", hint: dropHint(t, q.length) };
    files(t).forEach(function (f) { have[f.name] = "is already there; files are never overwritten"; });
    q.forEach(function (n) { have[n] = "is already in the upload list"; });
    if (!canUpload(t)) { out.blocked = "This transfer takes no uploads."; return out; }
    if (picked.length > BULK_LIMIT) {
      out.blocked = "That is " + picked.length + " files; at most " + BULK_LIMIT + " go at once.";
      out.archive = archiveHint(t, q.length);
      return out;
    }
    picked.forEach(function (f) {
      var name = f && f.name, why = nameProblem(name);
      if (!why && f.folder) why = "is a folder; send its files, or one archive of it";
      if (!why && !allowedName(name, l.exts)) why = "is not an allowed type (" + l.exts.join(", ") + ")";
      if (!why && l.zipOnly && !isZip(name)) why = "is not a .zip archive; this request takes one .zip holding " + countText(l.min, l.max);
      if (!why && have[name]) why = have[name];
      if (why) { out.refused.push({ name: String(name || "(no name)"), reason: why }); return; }
      have[name] = "is picked twice";
      out.ok.push(f);
    });
    var after = files(t).length + q.length + out.ok.length;
    if (l.zipOnly && after > 1) {
      out.blocked = "This request takes one .zip archive only; with these it would have " + after + " files.";
      out.ok = [];
    } else if (after > l.cap) {
      out.blocked = (l.bulk ? "This takes at most " + plural(l.cap, "file") + ", or one .zip archive holding up to " + plural(l.max, "file") :
        "This takes at most " + plural(l.cap, "file")) + "; with these it would have " + after + ".";
      out.archive = archiveHint(t, q.length);
      out.ok = [];
    } else if (out.ok.length > ZIP_SUGGEST && zipAllowed(t, q.length)) {
      out.suggest = "More than " + ZIP_SUGGEST + " files go more easily as one .zip archive. It is stored as it is, never extracted.";
    }
    return out;
  }
  function archiveHint(t, queued) {
    var bulkWithFiles = limits(t).bulk && files(t).length + (queued || 0) > 0;
    return bulkWithFiles ? "Put all the files in one .zip archive: it meets this request when it is the only file, so remove the others first. It is never extracted." :
      zipAllowed(t, queued) ? "For many files, put them in one .zip archive and upload that. It is stored as it is, never extracted." :
      "This transfer does not take a single .zip in their place; pick fewer files.";
  }
  // The drop zone's text: how many files go, and when one .zip goes instead.
  function dropHint(t, queued) {
    var l = limits(t), n = files(t).length + (queued || 0), room = l.cap === Infinity ? "" : " · room for " + Math.max(0, l.cap - n) + " more";
    var same = " Files with the same name as one already here are refused, never overwritten.";
    if (l.zipOnly) return "This request needs one .zip archive holding " + countText(l.min, l.max) + "; other files are refused. It is stored as it is, never extracted." + same;
    var s = "Up to " + plural(Math.min(l.cap, BULK_LIMIT), "file") + " at a time" + room + ".";
    if (l.bulk) s += " Or send everything, up to " + plural(l.max, "file") + ", as one .zip archive on its own; it is never extracted.";
    else if (zipAllowed(t, queued)) s += " More than " + ZIP_SUGGEST + " files go more easily as one .zip archive; it is never extracted.";
    return s + same;
  }
  // Why a request cannot be completed yet, or "".
  function completeProblem(t) {
    if (!canComplete(t)) return "This transfer cannot be completed.";
    if (t.kind !== "upload") return "";
    var l = limits(t), list = files(t), n = list.length;
    var oneZip = l.bulk && n === 1 && isZip(list[0].name);
    if (l.zipOnly && !oneZip) return "It needs one .zip archive holding " + countText(l.min, l.max) + "; it has " + plural(n, "file") + (n > 1 ? ". Remove the others first." : ".");
    if (!oneZip) {
      var or = l.bulk ? ", or one .zip archive" : "";
      if (n < l.min) return (l.min === l.cap ? "It needs exactly " : "It needs at least ") + plural(l.min, "file") + or + "; it has " + n + ".";
      if (n > l.cap) return "It takes at most " + plural(l.cap, "file") + or + "; it has " + n + ". Remove some first.";
    }
    var bad = list.filter(function (f) { return !allowedName(f.name, l.exts); });
    if (bad.length) return bad[0].name + " is not an allowed type (" + l.exts.join(", ") + ").";
    return "";
  }
  // Whether the gateway serves this transfer's files only as a ZIP: an agent's download
  // snapshot with more than BULK_LIMIT files, whatever the selection.
  function zipOnlyDownload(t) { return !!t && t.kind === "download" && files(t).length > BULK_LIMIT; }
  // How a selection of n files downloads: one file, files one by one, files with a ZIP
  // suggested, or only as one ZIP (always, for a zipOnly transfer).
  function downloadPlan(n, zipOnly) {
    if (n <= 0) return "none";
    if (zipOnly) return "zip-only";
    if (n === 1) return "single";
    if (n <= ZIP_SUGGEST) return "files";
    if (n <= BULK_LIMIT) return "suggest-zip";
    return "zip-only";
  }

  // The transfers the browser shows: never an agent's snapshot still being staged.
  function visible(list) {
    return (list || []).filter(function (t) { return t && isId(t.id) && t.status !== "staging"; });
  }
  // What the list shows: the agents' requests waiting for the user, and the user's own shared
  // folders. A session's other transfers (its mounts, requests already answered) open only
  // from their links.
  function listed(list) { return visible(list).filter(function (t) { return isPending(t) || (isPersonal(t) && t.status !== "unmounted"); }); }
  // The Files button's counts, over the listed transfers only: active ones, the user's active
  // shared folders, and the requests waiting, newest first.
  function summarize(list) {
    var v = listed(list), pending = v.filter(isPending).sort(function (a, b) { return transferTime(b) - transferTime(a); });
    var act = v.filter(function (t) { return t.status === "active"; });
    return { total: v.length, active: act.length, folders: act.filter(isPersonal).length, pending: pending };
  }
  // One group: the user's shared folders, newest first. Kept as a list of groups for callers.
  function groups(list) {
    var items = visible(list).filter(isPersonal).sort(function (a, b) { return (b.created_at || 0) - (a.created_at || 0); });
    return [{ key: "shared", title: "Shared folders", session: false,
      items: items.filter(function (t) { return t.status !== "unmounted"; }),
      unmounted: items.filter(function (t) { return t.status === "unmounted"; }) }];
  }

  function fmtSize(n) {
    if (typeof n !== "number" || !isFinite(n) || n < 0) return "";
    if (n < 1024) return n + " B";
    var u = ["KiB", "MiB", "GiB", "TiB"], i = -1;
    do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
    return (n < 10 ? n.toFixed(1) : Math.round(n)) + " " + u[i];
  }
  function fmtLeft(at, now) {
    if (typeof at !== "number") return "";
    var m = Math.round((at - now) / 60000);
    if (m <= 0) return "expired";
    if (m < 60) return "expires in " + m + " min";
    var h = Math.round(m / 60);
    if (h < 48) return "expires in " + h + " h";
    return "expires in " + Math.round(h / 24) + " days";
  }
  function transferTime(t) {
    return (t.kind === "download" && t.published_at) || t.created_at || 0;
  }
  var localDate = new Intl.DateTimeFormat(undefined, {
    year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit", timeZoneName: "short"
  });
  function timeLine(t) {
    var at = transferTime(t);
    if (!Number.isFinite(at) || at <= 0 || !Number.isFinite(new Date(at).getTime())) return "";
    var label = t.kind === "download" && t.published_at ? "Published" : isRequest(t) && t.kind === "upload" ? "Requested" : "Created";
    return label + " " + localDate.format(at);
  }
  function sessionLine(doc, t) {
    if (!isPending(t)) return null;
    var name = (t.session_title || "").trim() || String(t.session_id).slice(0, 8);
    return add(el(doc, "span", "xsession"), el(doc, "span", null, "Session "), el(doc, "strong", null, name));
  }
  function ttlChoices(sensitive) {
    var cap = sensitive ? SENSITIVE_TTL : MAX_TTL;
    return TTL_CHOICES.filter(function (h) { return h <= cap; });
  }
  function ttlLabel(h) { return h < 24 ? plural(h, "hour") : h === 24 ? "1 day" : h % 168 === 0 ? plural(h / 168, "week") : plural(h / 24, "day"); }
  function titleOf(t) { return typeof t.title === "string" && t.title.trim() ? t.title.trim() : t.kind === "mount" ? "Untitled folder" : "Untitled transfer"; }
  function kindLine(t) {
    if (isRequest(t)) return t.kind === "upload" ? "Upload requested" : "Files to download";
    return KIND[t.kind] || "Transfer";
  }

  // ---- DOM helpers ---------------------------------------------------------------------

  function el(doc, tag, cls, text) {
    var e = doc.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }
  function add(parent) {
    for (var i = 1; i < arguments.length; i++) if (arguments[i]) parent.appendChild(arguments[i]);
    return parent;
  }
  function button(doc, cls, text) {
    var b = el(doc, "button", cls, text);
    b.type = "button";
    return b;
  }
  function setText(e, text) { if (e.textContent !== text) e.textContent = text; }

  // The Files dropdown: File Workspaces, File Transfers with its counts, and the requests waiting.
  // h.workspaces(e) and h.transfers(id, e) open the panels.
  function renderFilesMenu(doc, box, s, h) {
    var head = el(doc, "h2", "fmtitle", "Files");
    head.id = "filesTitle";
    var ws = button(doc, "fmitem", null);
    ws.setAttribute("data-open", "workspaces");
    add(ws, el(doc, "b", null, "File Workspaces"), el(doc, "small", null, "The code of the sessions active in the last hour, read-only"));
    ws.addEventListener("click", function (e) { e.stopPropagation(); h.workspaces(e); });
    var tr = button(doc, "fmitem", null);
    tr.setAttribute("data-open", "transfers");
    var sub = s ? (s.pending.length ? plural(s.pending.length, "request") + " waiting · " : "") + plural(s.folders || 0, "shared folder") :
      "Upload files to shared folders, and answer the agents' requests";
    var b = el(doc, "b", null, "File Transfers");
    if (s && s.pending.length) {
      var badge = el(doc, "span", "fbadge", String(s.pending.length));
      badge.setAttribute("aria-hidden", "true");
      b.appendChild(badge);
    }
    add(tr, b, el(doc, "small", null, sub));
    tr.addEventListener("click", function (e) { e.stopPropagation(); h.transfers("", e); });
    var nodes = [head, ws, tr];
    if (s && s.pending.length) {
      var sec = el(doc, "div", "fmpend");
      sec.appendChild(el(doc, "h3", null, "Waiting for you"));
      s.pending.slice(0, 4).forEach(function (t, i) {
        var c = button(doc, "fmreq", null);
        c.setAttribute("data-transfer", t.id);
        add(c, el(doc, "b", null, titleOf(t)), sessionLine(doc, t),
          el(doc, "small", null, kindLine(t) + (!i && s.pending.length > 1 && timeLine(t) ? " · Latest" : "")),
          el(doc, "small", "xtime", timeLine(t)));
        c.addEventListener("click", function (e) { e.stopPropagation(); h.transfers(t.id, e); });
        sec.appendChild(c);
      });
      if (s.pending.length > 4) sec.appendChild(el(doc, "p", "fmmore", "and " + (s.pending.length - 4) + " more in File Transfers"));
      nodes.push(sec);
    }
    box.replaceChildren.apply(box, nodes);
  }

  // ---- the panel -----------------------------------------------------------------------

  // createTransferPanel shows File Transfers in o.container. o.fetch is the window's fetch;
  // o.xhr() makes an XMLHttpRequest for uploads (they report progress); o.now() is the time;
  // o.download(url, name) starts a download; o.signedOut() is called when the sign-in has
  // expired; o.onClose() by the Close button; o.onSummary(summary) after every read.
  function createTransferPanel(o) {
    var doc = o.doc, box = o.container;
    var now = o.now || function () { return Date.now(); };
    var data = null, state = "idle", message = "", gen = 0, isOpen = false, selected = "", missing = "";
    var ui = {}; // per transfer: the search text and the selected names
    var queue = []; // uploads, one at a time: {tid, file, name, size, status, loaded, error, xhr, row}
    var cleared = Object.create(null); // per transfer: uploads that succeeded and left the queue, for its summary
    var v = null, d = null, confirms = [];
    var checking = Object.create(null), completing = Object.create(null);
    var showUnmounted = false;
    var mounting = Object.create(null); // One outstanding mount change per folder across both views.

    function ask(url, init) { return new Promise(function (resolve) { resolve(o.fetch(url, init)); }); }
    function body(r) {
      return new Promise(function (resolve) { resolve(r.json()); }).then(function (j) { return j || {}; }, function () { return {}; });
    }
    function uiOf(id) { return ui[id] || (ui[id] = { query: "", picked: Object.create(null) }); }
    function find(id) { return (data || []).filter(function (t) { return t.id === id; })[0] || null; }
    function put(t) {
      if (!data) data = [];
      var i = data.findIndex(function (x) { return x.id === t.id; });
      if (i < 0) data.push(t); else data[i] = t;
    }
    function valid(t) { return !!t && isId(t.id) && typeof t.kind === "string"; }

    // A change: method, URL and JSON body. Resolves to {ok, status, j} or {ok:false, net:true}.
    function change(method, url, json) {
      var headers = {};
      headers[CSRF_HEADER] = "1";
      if (json !== undefined) headers["Content-Type"] = "application/json";
      return ask(url, { method: method, credentials: "same-origin", cache: "no-store", headers: headers,
        body: json === undefined ? undefined : JSON.stringify(json) }).then(function (r) {
        if (r.status === 401 && o.signedOut) o.signedOut();
        return body(r).then(function (j) { return { ok: r.ok, status: r.status, j: j }; });
      }, function () { return { ok: false, net: true, status: 0, j: {} }; });
    }
    function failText(what, res) {
      if (res.net) return "Could not reach the desktop platform; " + what + " did not happen.";
      if (res.status === 401) return "The sign-in has expired.";
      return "Could not " + what + ": " + (res.j && res.j.error ? res.j.error : "HTTP " + res.status) + ".";
    }

    // ---- skeleton ----
    function build() {
      v = {};
      var head = el(doc, "div", "xhdr");
      var title = el(doc, "h2", null, "File Transfers");
      title.id = "xferTitle";
      v.status = el(doc, "span", "xstatus");
      v.status.setAttribute("role", "status");
      v.create = button(doc, "btn xnew", "New folder");
      v.create.title = "Create a shared folder";
      v.create.setAttribute("aria-expanded", "false");
      v.create.addEventListener("click", function () { toggleCreate(); });
      v.refresh = button(doc, "btn", "Refresh");
      v.refresh.title = "Read the transfers again";
      v.refresh.addEventListener("click", function () { load(); });
      v.close = button(doc, "btn", "Close");
      v.close.title = "Close File Transfers (Esc)";
      v.close.addEventListener("click", function () { if (o.onClose) o.onClose(); });
      add(head, title, v.status, add(el(doc, "div", "xhbtns"), v.create, v.refresh, v.close));
      v.form = buildForm();
      v.form.hidden = true;
      v.state = el(doc, "div", "xstate");
      v.msg = el(doc, "p", "xmsg");
      v.sub = el(doc, "p", "xsub");
      v.retry = button(doc, "btn", "Retry");
      v.retry.addEventListener("click", function () { load(); });
      add(v.state, v.msg, v.sub, v.retry);
      v.list = el(doc, "div", "xlist");
      v.quick = buildQuick();
      v.recover = button(doc, "btn xrecover", "Show unmounted folders");
      v.recover.addEventListener("click", function () {
        showUnmounted = !showUnmounted;
        renderList();
      });
      v.detail = el(doc, "div", "xdetail");
      v.detail.hidden = true;
      box.replaceChildren(head, v.form, v.state, v.list, v.detail);
      // Escape with a confirmation open cancels it and leaves the panel open.
      box.addEventListener("keydown", function (e) {
        if (e.key !== "Escape") return;
        confirms = confirms.filter(function (x) { return x.box.isConnected; });
        var c = confirms.filter(function (x) { return !x.box.hidden; })[0];
        if (!c) return;
        e.preventDefault();
        e.stopPropagation();
        c.cancel();
      });
    }

    // An inline confirmation under a button: the question, then Yes and Cancel. onYes() returns
    // a promise of what went wrong, or of nothing.
    function confirmer(trigger, text, yesText, busyText, onYes, err) {
      var c = el(doc, "div", "xconfirm");
      c.setAttribute("role", "group");
      c.setAttribute("aria-label", text);
      c.hidden = true;
      var yes = button(doc, "btn danger solid", yesText), no = button(doc, "btn", "Cancel");
      add(c, el(doc, "p", "xq", text), add(el(doc, "div", "xqbtns"), yes, no));
      var rec = { box: c, cancel: cancel };
      confirms.push(rec);
      function cancel() { c.hidden = true; trigger.hidden = false; yes.disabled = no.disabled = false; yes.textContent = yesText; if (trigger.isConnected) trigger.focus(); }
      trigger.addEventListener("click", function () { if (err) err.hidden = true; trigger.hidden = true; c.hidden = false; no.focus(); });
      no.addEventListener("click", cancel);
      yes.addEventListener("click", function () {
        if (yes.disabled) return;
        yes.disabled = no.disabled = true;
        yes.textContent = busyText;
        onYes().then(function (fail) {
          if (!fail) return;
          cancel();
          if (err) { err.textContent = fail; err.hidden = false; }
        });
      });
      return c;
    }

    // ---- New shared folder ----
    function buildForm() {
      var f = el(doc, "form", "xform");
      f.setAttribute("aria-labelledby", "xferNewTitle");
      f.setAttribute("novalidate", "");
      var h = el(doc, "h3", null, "New shared folder");
      h.id = "xferNewTitle";
      var tl = el(doc, "label", "xfield"), ti = el(doc, "input", "xinput");
      ti.type = "text";
      ti.name = "title";
      ti.setAttribute("maxlength", "120");
      ti.setAttribute("placeholder", "Optional, e.g. Server logs");
      ti.setAttribute("autocomplete", "off");
      add(tl, el(doc, "span", null, "Title"), ti);
      var al = el(doc, "label", "xfield"), access = el(doc, "select", "xinput");
      access.name = "access";
      add(al, el(doc, "span", null, "Access from the web"), access);
      var sl = el(doc, "label", "xcheck"), sens = el(doc, "input");
      sens.type = "checkbox";
      sens.name = "sensitive";
      sens.addEventListener("change", sync);
      add(sl, sens, add(el(doc, "span", null), el(doc, "b", null, "Sensitive"), el(doc, "small", null, "Expires in at most 24 hours")));
      var ll = el(doc, "label", "xfield"), ttl = el(doc, "select", "xinput");
      ttl.name = "ttl_hours";
      // Until the lifetime is picked by hand it follows the default: 14 days, or 24 hours
      // when sensitive.
      var ttlTouched = false;
      ttl.addEventListener("change", function () { ttlTouched = true; });
      add(ll, el(doc, "span", null, "Expires in"), ttl);
      var err = el(doc, "p", "xerr");
      err.hidden = true;
      err.setAttribute("role", "alert");
      var go = button(doc, "btn prime", "Create folder"), cancel = button(doc, "btn", "Cancel");
      go.type = "submit";
      cancel.addEventListener("click", function () { toggleCreate(false); });
      add(f, h, tl, add(el(doc, "div", "xrow"), al, ll), sl, err, add(el(doc, "div", "xqbtns"), go, cancel));
      function options(sel, list, keep, last) {
        var was = keep && sel.value;
        sel.replaceChildren.apply(sel, list.map(function (x) {
          var op = el(doc, "option", null, x[1]);
          op.value = String(x[0]);
          return op;
        }));
        var vals = list.map(function (x) { return String(x[0]); });
        // A choice made by hand stays while it is allowed; otherwise the first, or for the
        // lifetime the longest allowed (336 hours, or 24 when sensitive).
        var def = last ? vals[vals.length - 1] : vals[0];
        sel.value = vals.indexOf(was) >= 0 ? was : def;
      }
      function sync() {
        options(access, [["both", ACCESS.both], ["upload", ACCESS.upload], ["download", ACCESS.download]], true, false);
        options(ttl, ttlChoices(sens.checked).map(function (hh) { return [hh, ttlLabel(hh)]; }), ttlTouched, true);
      }
      sync();
      f.addEventListener("submit", function (e) {
        e.preventDefault();
        if (go.disabled) return;
        var hours = parseInt(ttl.value, 10), cap = sens.checked ? SENSITIVE_TTL : MAX_TTL;
        if (!(hours > 0 && hours <= cap)) { err.textContent = "Pick when it expires: in at most " + cap + " hours."; err.hidden = false; return; }
        // The server needs a title; a blank one gets a default.
        var title = ti.value.trim() || "Shared folder";
        var req = { title: title, kind: "mount", access: access.value, sensitive: !!sens.checked, ttl_hours: hours };
        go.disabled = true;
        go.textContent = "Creating…";
        err.hidden = true;
        change("POST", BASE, req).then(function (res) {
          go.disabled = false;
          go.textContent = "Create folder";
          if (!res.ok || !valid(res.j)) { err.textContent = res.ok ? "The server did not return the new folder." : failText("create the folder", res); err.hidden = false; return; }
          put(res.j);
          ti.value = "";
          toggleCreate(false, true);
          notify(titleOf(res.j) + " is ready.");
          select(res.j.id);
          summary();
        });
      });
      f._title = ti;
      f._err = err;
      return f;
    }
    // ---- Upload files: one new shared folder per batch, created only once files are picked ----
    function stamp(at) {
      var t = new Date(at), p = function (n) { return (n < 10 ? "0" : "") + n; };
      return t.getFullYear() + "-" + p(t.getMonth() + 1) + "-" + p(t.getDate()) + " " + p(t.getHours()) + ":" + p(t.getMinutes());
    }
    function quickTitle(ok) {
      if (ok.length === 1 && ok[0].name.length <= 120) return ok[0].name;
      return plural(ok.length, "file") + ", " + stamp(now());
    }
    function buildQuick() {
      var q = el(doc, "div", "xquick");
      q.go = button(doc, "btn prime xup", "Upload files");
      q.go.title = "Pick files; they go to a new shared folder";
      q.input = el(doc, "input", "xpick");
      q.input.type = "file";
      q.input.setAttribute("multiple", "");
      q.input.setAttribute("tabindex", "-1");
      q.input.setAttribute("aria-hidden", "true");
      var sl = el(doc, "label", "xcheck xqsens");
      q.sens = el(doc, "input");
      q.sens.type = "checkbox";
      q.sens.name = "quick_sensitive";
      add(sl, q.sens, add(el(doc, "span", null), el(doc, "b", null, "Sensitive"), el(doc, "small", null, "Expires in 24 hours")));
      q.err = el(doc, "div", "xerr");
      q.err.setAttribute("role", "alert");
      q.err.hidden = true;
      add(q, q.input, add(el(doc, "div", "xqrow"), q.go, sl), q.err);
      q.go.addEventListener("click", function () { if (!q.go.disabled) { q.err.hidden = true; q.input.click(); } });
      q.input.addEventListener("change", function () {
        var list = Array.prototype.slice.call(q.input.files || []);
        q.input.value = "";
        if (list.length) quickUpload(q, list);
      });
      return q;
    }
    function quickUpload(q, list) {
      // Checked first against an empty folder, so a batch that would upload nothing creates nothing.
      var plan = planUpload({ kind: "mount", status: "active", access: "both", files: [] }, list, []);
      if (!plan.ok.length) {
        var lines = [];
        if (plan.blocked) lines.push(plan.blocked + (plan.archive ? " " + plan.archive : ""));
        plan.refused.forEach(function (r) { lines.push(r.name + " " + r.reason + "."); });
        q.err.replaceChildren.apply(q.err, lines.map(function (s) { return el(doc, "p", null, s); }));
        q.err.hidden = !lines.length;
        return;
      }
      var sens = !!q.sens.checked;
      var req = { title: quickTitle(plan.ok), kind: "mount", access: "both", sensitive: sens, ttl_hours: sens ? SENSITIVE_TTL : MAX_TTL };
      q.go.disabled = true;
      setText(q.go, "Creating folder…");
      change("POST", BASE, req).then(function (res) {
        q.go.disabled = false;
        setText(q.go, "Upload files");
        if (!res.ok || !valid(res.j)) {
          q.err.replaceChildren(el(doc, "p", null, res.ok ? "The server did not return the new folder." : failText("create the folder", res)));
          q.err.hidden = false;
          return;
        }
        q.sens.checked = false;
        put(res.j);
        select(res.j.id);
        pick(list);
        summary();
      });
    }

    function toggleCreate(on, quiet) {
      if (on === undefined) on = v.form.hidden;
      v.form.hidden = !on;
      v.create.setAttribute("aria-expanded", String(on));
      if (on) { if (selected) back(true); notify(""); v.form._err.hidden = true; v.form._title.focus(); }
      else if (!quiet) v.create.focus();
    }

    function notify(text) { message = text; if (v) setText(v.status, text); }

    // ---- the list ----
    function render() {
      if (!v) return;
      v.refresh.disabled = state === "loading";
      if (!data) {
        v.state.hidden = false;
        v.list.hidden = true;
        v.detail.hidden = true;
        v.retry.hidden = state !== "error" && state !== "offline";
        v.state.className = "xstate" + (state === "error" || state === "offline" ? " bad" : "");
        var m = state === "loading" ? ["Reading the transfers…", ""] : state === "offline" ?
          ["File Transfers is not running.", "Transfers come back when the desktop's file service runs again."] :
          ["Could not read the transfers.", message || "The desktop platform did not answer."];
        v.msg.textContent = m[0];
        v.sub.textContent = m[1];
        v.sub.hidden = !m[1];
        return;
      }
      v.state.hidden = true;
      if (selected) { v.list.hidden = true; v.detail.hidden = false; renderDetail(); }
      else { v.detail.hidden = true; v.list.hidden = false; renderList(); }
    }

    function renderList() {
      var focused = doc.activeElement && v.list.contains(doc.activeElement) && doc.activeElement;
      var focusId = focused && focused.getAttribute("data-transfer");
      var focusAction = focused && focused.getAttribute("data-unmount");
      var nodes = [], s = summarize(data);
      if (s.pending.length) {
        var pend = el(doc, "section", "xsec xpend");
        pend.setAttribute("aria-label", "Waiting for you");
        pend.appendChild(el(doc, "h3", null, "Waiting for you"));
        s.pending.forEach(function (t, i) { pend.appendChild(card(t, true, !i && s.pending.length > 1)); });
        nodes.push(pend);
      }
      var g = groups(data)[0];
      var sec = el(doc, "section", "xsec xshared");
      sec.setAttribute("aria-label", g.title);
      add(sec, el(doc, "h3", null, g.title), v.quick);
      g.items.forEach(function (t) {
        var open = card(t, false);
        if (t.kind !== "mount" || t.status !== "active") { sec.appendChild(open); return; }
        var stop = unmountButton(t.id);
        stop.setAttribute("data-unmount", t.id);
        stop.setAttribute("aria-label", "Unmount " + titleOf(t));
        sec.appendChild(add(el(doc, "div", "xfolder"), open, stop));
      });
      if (!g.items.length) sec.appendChild(el(doc, "p", "xempty", "Files you upload go to a shared folder on this machine. No agent is told about it; copy a path to give it to one."));
      nodes.push(sec);
      if (!g.unmounted.length) showUnmounted = false;
      if (g.unmounted.length) {
        setText(v.recover, showUnmounted ? "Hide unmounted folders" : "Show unmounted folders");
        v.recover.setAttribute("aria-expanded", String(showUnmounted));
        var recovery = el(doc, "section", "xsec xrecovery");
        recovery.setAttribute("aria-label", "Unmounted folders");
        recovery.appendChild(v.recover);
        if (showUnmounted) g.unmounted.forEach(function (t) { recovery.appendChild(card(t, false)); });
        nodes.push(recovery);
      }
      var quickFocus = focused && (focused === v.recover || v.quick.contains(focused)) ? focused : null;
      if (missing) nodes.unshift(el(doc, "p", "xerr xgone", missing));
      v.list.replaceChildren.apply(v.list, nodes);
      if (quickFocus && quickFocus !== doc.activeElement) quickFocus.focus();
      if (focusId || focusAction) {
        var again = focusAction && v.list.querySelector('[data-unmount="' + focusAction + '"]');
        if (!again || again.disabled) again = v.list.querySelector('[data-transfer="' + (focusId || focusAction) + '"]');
        if (again) again.focus();
        else if (v.recover.isConnected) v.recover.focus();
      }
    }

    function card(t, pending, latest) {
      var c = button(doc, "xcard" + (pending ? " pending" : "") + (t.status !== "active" ? " done" : ""), null);
      c.setAttribute("data-transfer", t.id);
      var n = files(t).length, t1 = el(doc, "span", "xctop");
      add(t1, el(doc, "b", "xctitle", titleOf(t)), badge(kindLine(t), "k-" + t.kind), latest && timeLine(t) ? badge("Latest", "k-download") : null, t.sensitive ? badge("Sensitive", "sens") : null,
        t.status !== "active" ? badge(STATUS[t.status] || t.status, "st") : null);
      var meta = [plural(n, "file")];
      if (t.kind === "upload" && t.status === "active" && rulesText(t)) meta.push(rulesText(t));
      var left = fmtLeft(t.expires_at, now());
      if (left) meta.push(left);
      add(c, t1, sessionLine(doc, t), el(doc, "small", "xcmeta xtime", timeLine(t)), el(doc, "small", "xcmeta", meta.join(" · ")));
      if (pending && typeof t.message === "string" && t.message) c.appendChild(el(doc, "span", "xcmsg", t.message));
      c.addEventListener("click", function () { select(t.id); });
      return c;
    }
    function badge(text, cls) { return el(doc, "span", "xbadge " + cls, text); }

    // ---- one transfer ----
    function select(id) {
      selected = id;
      missing = "";
      if (!v.form.hidden) toggleCreate(false, true);
      if (!d || d.id !== id) buildDetail(id);
      render();
      if (d && d.head) d.head.focus({ preventScroll: false });
    }
    function back(quiet) {
      var was = selected;
      selected = "";
      d = null;
      v.detail.replaceChildren();
      render();
      if (!quiet) {
        var c = v.list.querySelector('[data-transfer="' + was + '"]');
        (c || v.create).focus();
      }
    }

    function buildDetail(id) {
      d = { id: id, rows: Object.create(null) };
      var back1 = button(doc, "btn xback", "← All transfers");
      back1.addEventListener("click", function () { back(); });
      d.head = el(doc, "h3", "xdtitle");
      d.head.setAttribute("tabindex", "-1");
      d.badges = el(doc, "div", "xbadges");
      d.meta = el(doc, "p", "xdmeta");
      d.msg = el(doc, "p", "xdmsg");
      d.rules = el(doc, "p", "xrules");
      d.err = el(doc, "p", "xerr");
      d.err.setAttribute("role", "alert");
      d.err.hidden = true;
      // Actions: Complete or Done, Unmount or Mount again, Delete.
      d.acts = el(doc, "div", "xacts");
      d.complete = button(doc, "btn prime", "Complete");
      d.complete.addEventListener("click", function () { complete(id); });
      d.why = el(doc, "span", "xwhy");
      d.unmount = unmountButton(id);
      d.remount = button(doc, "btn", "Mount again");
      d.remount.title = "Share this folder again under a new link; old links stop working";
      d.remount.addEventListener("click", function () { mount(id, true); });
      d.del = button(doc, "btn danger", "Delete");
      d.delAsk = confirmer(d.del, "Delete this transfer and all its files? This cannot be undone.", "Delete", "Deleting…", removeTransfer, d.err);
      d.copyLink = button(doc, "btn", "Copy link");
      d.copyLink.title = "Copy this transfer's desktop link";
      d.copyLink.addEventListener("click", function () {
        var t = find(id);
        if (t && t.status === "active") copy(transferURL(origin(), t.id), "Link", d.copyLink);
      });
      add(d.acts, d.complete, d.unmount, d.remount, d.copyLink, d.del, d.why);
      // A shared folder's place on this machine, to give to an agent by hand.
      d.where = el(doc, "div", "xwhere");
      d.whereNote = el(doc, "p", "xwnote");
      d.path = el(doc, "code", "xpath");
      d.copyPath = button(doc, "btn", "Copy folder path");
      d.copyPath.addEventListener("click", function () {
        var p = folderPath(find(id));
        if (p) copy(p, "Folder path", d.copyPath);
      });
      add(d.where, d.whereNote, add(el(doc, "div", "xwrow"), d.path, d.copyPath));
      // When the clipboard refuses, the text to copy by hand, selected.
      d.manual = el(doc, "div", "xmanual");
      d.manualLabel = el(doc, "label", "xmlabel");
      d.manualText = el(doc, "input", "xinput xmtext");
      d.manualText.type = "text";
      d.manualText.readOnly = true;
      d.manualText.setAttribute("readonly", "");
      d.manualText.setAttribute("spellcheck", "false");
      d.manualText.addEventListener("focus", function () { selectAll(d.manualText); });
      d.manualText.addEventListener("click", function () { selectAll(d.manualText); });
      d.manualText.id = "xferManual";
      d.manualLabel.setAttribute("for", "xferManual");
      d.manualClose = button(doc, "btn", "Hide");
      d.manualClose.addEventListener("click", function () { d.manual.hidden = true; if (d.manualFrom && d.manualFrom.isConnected) d.manualFrom.focus(); });
      add(d.manual, d.manualLabel, add(el(doc, "div", "xwrow"), d.manualText, d.manualClose));
      d.manual.hidden = true;
      // Uploads: a picker (several files at once, on iPhone too) and a drop zone.
      d.drop = el(doc, "div", "xdrop");
      d.input = el(doc, "input", "xpick");
      d.input.type = "file";
      d.input.setAttribute("multiple", "");
      d.input.setAttribute("tabindex", "-1");
      d.input.setAttribute("aria-hidden", "true");
      d.input.addEventListener("change", function () {
        var list = Array.prototype.slice.call(d.input.files || []);
        d.input.value = "";
        if (list.length) pick(list);
      });
      d.choose = button(doc, "btn prime", "Choose files");
      d.choose.addEventListener("click", function () { d.input.click(); });
      d.dropText = el(doc, "span", "xdroptext", "or drop files here");
      d.dropHint = el(doc, "p", "xdrophint");
      add(d.drop, d.input, add(el(doc, "div", "xdroprow"), d.choose, d.dropText), d.dropHint);
      d.drop.addEventListener("dragover", function (e) { if (!canUpload(find(id))) return; e.preventDefault(); d.drop.classList.add("over"); });
      d.drop.addEventListener("dragleave", function () { d.drop.classList.remove("over"); });
      d.drop.addEventListener("drop", function (e) {
        e.preventDefault();
        d.drop.classList.remove("over");
        if (!canUpload(find(id))) return;
        pick(dropped(e.dataTransfer));
      });
      d.refused = el(doc, "div", "xrefused");
      d.refused.hidden = true;
      d.suggest = el(doc, "p", "xnote");
      d.suggest.setAttribute("role", "status");
      d.suggest.hidden = true;
      d.queue = el(doc, "div", "xqueue");
      d.queue.setAttribute("aria-label", "Uploads");
      d.queueBar = el(doc, "div", "xqbar");
      d.queueText = el(doc, "span", "xqtext");
      d.queueText.setAttribute("role", "status");
      d.cancelAll = button(doc, "btn", "Cancel uploads");
      d.cancelAll.addEventListener("click", function () { cancelAll(id); });
      add(d.queueBar, d.queueText, d.cancelAll);
      d.queueList = el(doc, "ul", "xqlist");
      add(d.queue, d.queueBar, d.queueList);
      // Files: search, select, download one by one or as one ZIP.
      d.files = el(doc, "div", "xfiles");
      var tools = el(doc, "div", "xtools");
      d.search = el(doc, "input", "xinput xsearch");
      d.search.type = "search";
      d.search.setAttribute("placeholder", "Search file names");
      d.search.setAttribute("aria-label", "Search file names");
      d.search.value = uiOf(id).query;
      d.search.addEventListener("input", function () { uiOf(id).query = d.search.value; renderFiles(find(id)); });
      var allLab = el(doc, "label", "xcheck xall");
      d.all = el(doc, "input");
      d.all.type = "checkbox";
      d.all.addEventListener("change", function () { selectShown(d.all.checked); });
      d.allText = el(doc, "span", null, "Select all");
      add(allLab, d.all, d.allText);
      d.getSel = button(doc, "btn", "Download selected");
      d.getSel.addEventListener("click", function () { downloadSelected(); });
      d.getZip = button(doc, "btn prime", "Download ZIP");
      d.getZip.addEventListener("click", function () { downloadZip(); });
      add(tools, d.search, allLab, add(el(doc, "div", "xdl"), d.getSel, d.getZip));
      d.plan = el(doc, "p", "xplan");
      d.plan.setAttribute("aria-live", "polite");
      d.fileList = el(doc, "ul", "xflist");
      d.fileList.setAttribute("aria-label", "Files");
      d.noFiles = el(doc, "p", "xempty");
      d.noWeb = el(doc, "p", "xnote");
      add(d.files, tools, d.plan, d.noWeb, d.fileList, d.noFiles);
      v.detail.replaceChildren(back1, add(el(doc, "div", "xdhead"), d.head, d.badges), d.meta, d.msg, d.where, d.rules, d.acts, d.manual, d.delAsk, d.err,
        d.drop, d.refused, d.suggest, d.queue, d.files);
    }

    function origin() {
      var w = doc.defaultView;
      return o.origin || (w && w.location && w.location.origin) || "";
    }
    function selectAll(input) { try { input.select(); input.setSelectionRange(0, input.value.length); } catch (e) {} }
    // Copies text to the clipboard; when that fails, shows it selected for copying by hand.
    function copy(text, what, from) {
      if (!text || !d) return;
      var mine = d, w = doc.defaultView, clip = o.clipboard || (w && w.navigator && w.navigator.clipboard);
      function manual() {
        if (d !== mine) return;
        setText(mine.manualLabel, what + " (the clipboard is not available; copy it from here)");
        mine.manualText.value = text;
        mine.manualFrom = from;
        mine.manual.hidden = false;
        mine.manualText.focus();
        selectAll(mine.manualText);
        notify("Could not copy the " + what.toLowerCase() + "; it is selected below to copy by hand.");
      }
      var p;
      try { p = clip && typeof clip.writeText === "function" ? clip.writeText(text) : null; } catch (e) { p = null; }
      if (!p || typeof p.then !== "function") { manual(); return; }
      p.then(function () {
        if (d !== mine) return;
        mine.manual.hidden = true;
        notify(what + " copied.");
      }, manual);
    }

    // The files a drop brings; folders are marked so they are refused, not uploaded as empty files.
    function dropped(dt) {
      if (!dt) return [];
      var list = Array.prototype.slice.call(dt.files || []), items = dt.items ? Array.prototype.slice.call(dt.items) : [];
      items.forEach(function (it, i) {
        var en = it && typeof it.webkitGetAsEntry === "function" ? it.webkitGetAsEntry() : null;
        if (en && en.isDirectory && list[i]) list[i] = { name: list[i].name, size: 0, folder: true };
      });
      return list;
    }

    function renderDetail() {
      var t = find(selected);
      if (!t) { back(true); return; }
      if (d.id !== t.id) buildDetail(t.id);
      setText(d.head, titleOf(t));
      d.badges.replaceChildren();
      add(d.badges, badge(kindLine(t), "k-" + t.kind), badge(ACCESS[t.access] || String(t.access), "acc"),
        t.sensitive ? badge("Sensitive", "sens") : null, badge(STATUS[t.status] || String(t.status), "st st-" + t.status));
      var meta = [];
      // The session is named only while its request waits for the user.
      if (timeLine(t)) meta.push(timeLine(t));
      var left = fmtLeft(t.expires_at, now());
      if (left) meta.push(t.kind === "mount" && t.status === "active" ? "mounted until it is unmounted, " + left : left);
      d.meta.replaceChildren();
      add(d.meta, sessionLine(doc, t), el(doc, "span", "xtime", meta.join(" · ")));
      setText(d.msg, typeof t.message === "string" ? t.message : "");
      d.msg.hidden = !d.msg.textContent;
      var rules = rulesText(t);
      setText(d.rules, rules ? "Accepts " + rules + "." : "");
      d.rules.hidden = !rules || !canUpload(t);
      // actions
      d.complete.hidden = !canComplete(t);
      setText(d.complete, t.kind === "download" ? "Done" : "Complete");
      d.complete.title = t.kind === "download" ? "Tell the agent you have the files" :
        isPersonal(t) ? "Make the files read-only; no agent receives them" : "Hand the files to the agent; they become read-only";
      var why = canComplete(t) ? completeProblem(t) : "";
      var busy = queue.some(function (q) { return q.tid === t.id && (q.status === "waiting" || q.status === "uploading"); });
      if (!why && busy) why = "Wait for the uploads to finish.";
      d.complete.disabled = !!why || !!completing[t.id];
      if (!why && t.kind === "download" && isPending(t)) why = "Downloads clear automatically after all files are sent. Done confirms receipt manually.";
      setText(d.why, why);
      d.why.hidden = !why || d.complete.hidden;
      d.unmount.hidden = !(t.kind === "mount" && t.status === "active");
      d.remount.hidden = !(t.kind === "mount" && t.status === "unmounted");
      d.unmount.disabled = d.remount.disabled = !!mounting[t.id];
      setText(d.unmount, mounting[t.id] ? "Unmounting…" : "Unmount");
      setText(d.remount, mounting[t.id] ? "Mounting…" : "Mount again");
      d.copyLink.hidden = t.status !== "active" || !transferURL(origin(), t.id);
      var path = folderPath(t);
      d.where.hidden = !path;
      d.copyPath.hidden = !path;
      if (!path && d.manualFrom === d.copyPath) d.manual.hidden = true;
      if (d.copyLink.hidden && d.manualFrom === d.copyLink) d.manual.hidden = true;
      setText(d.path, path);
      setText(d.whereNote, t.status === "completed" ? "Read-only on this machine. No agent is told about it; give an agent a path to share the files." :
        "On this machine. No agent is told about it; give an agent a path to share the files.");
      if (t.status === "completed") {
        setText(d.why, t.kind !== "upload" ? "Done." : isPersonal(t) ? "Completed: the files are read-only." :
          "Completed: the agent has the files, read-only.");
        d.why.hidden = false;
      }
      // uploads
      d.drop.hidden = !canUpload(t);
      setText(d.dropHint, dropHint(t, queue.filter(function (q) { return q.tid === t.id && (q.status === "waiting" || q.status === "uploading"); }).length));
      renderQueue(t.id);
      renderFiles(t);
    }

    function renderFiles(t) {
      if (!t || !d) return;
      var u = uiOf(t.id), list = files(t), q = u.query.trim().toLowerCase(), dl = canDownload(t), rm = canRemoveFile(t), zipOnly = zipOnlyDownload(t);
      Object.keys(u.picked).forEach(function (n) { if (!list.some(function (f) { return f.name === n; })) delete u.picked[n]; });
      var shown = list.filter(function (f) { return !q || f.name.toLowerCase().indexOf(q) >= 0; });
      var keep = Object.create(null), focus = doc.activeElement;
      shown.forEach(function (f) {
        var r = d.rows[f.name];
        if (!r) r = d.rows[f.name] = fileRow(t.id, f);
        keep[f.name] = true;
        r.cb.checked = !!u.picked[f.name];
        r.cb.hidden = !dl;
        r.get.hidden = !dl || zipOnly;
        r.rm.hidden = !rm || !r.ask.hidden;
        if (!rm) r.ask.hidden = true;
        setText(r.size, fmtSize(f.size));
        var fp = filePath(t, f);
        setText(r.where, fp);
        r.where.hidden = r.cp.hidden = !fp;
        if (!fp && d.manualFrom === r.cp) d.manual.hidden = true;
      });
      Object.keys(d.rows).forEach(function (n) { if (!keep[n]) { d.rows[n].li.remove(); if (!list.some(function (f) { return f.name === n; })) delete d.rows[n]; } });
      shown.forEach(function (f) { d.fileList.appendChild(d.rows[f.name].li); }); // in order; moving keeps each row's state
      if (focus && focus !== doc.activeElement && focus.isConnected) focus.focus();
      d.fileList.hidden = !shown.length;
      d.noFiles.hidden = !!shown.length;
      setText(d.noFiles, list.length ? "No file names match." : t.kind === "upload" && t.status === "active" ? "No files yet: choose or drop the files to send." : "No files.");
      d.noWeb.hidden = dl || !list.length;
      setText(d.noWeb, t.access === "upload" ? "Upload only: these files cannot be downloaded from the web." : "These files cannot be downloaded now.");
      d.search.parentNode.hidden = !list.length;
      var picked = list.filter(function (f) { return u.picked[f.name]; }).length;
      d.all.checked = shown.length > 0 && shown.every(function (f) { return u.picked[f.name]; });
      d.all.hidden = !dl;
      d.allText.parentNode.hidden = !dl;
      setText(d.allText, picked ? plural(picked, "file") + " selected" : "Select all");
      var plan = downloadPlan(picked, zipOnly);
      d.getSel.hidden = d.getZip.hidden = !dl;
      d.getSel.disabled = !picked || plan === "zip-only";
      setText(d.getSel, picked > 1 ? "Download " + picked + " files" : "Download selected");
      d.getZip.disabled = !list.length;
      setText(d.getZip, picked && picked < list.length ? "Download " + picked + " as ZIP" : "Download all as ZIP");
      var hint = !dl ? "" : zipOnly ? "This download has more than " + BULK_LIMIT + " files, so they download only as one ZIP: select files for it, or download all." :
        plan === "zip-only" ? "More than " + BULK_LIMIT + " files: download them as one ZIP." :
        plan === "suggest-zip" ? "More than " + ZIP_SUGGEST + " files download more easily as one ZIP." : "";
      setText(d.plan, hint);
      d.plan.hidden = !hint;
    }

    function fileRow(tid, f) {
      var li = el(doc, "li", "xfile"), name = f.name;
      li.setAttribute("data-name", name);
      var lab = el(doc, "label", "xfname"), cb = el(doc, "input");
      cb.type = "checkbox";
      cb.setAttribute("aria-label", "Select " + name);
      cb.addEventListener("change", function () {
        var u = uiOf(tid);
        if (cb.checked) u.picked[name] = true; else delete u.picked[name];
        renderFiles(find(tid));
      });
      var size = el(doc, "span", "xfsize");
      add(lab, cb, el(doc, "span", "xfn", name));
      var get = el(doc, "a", "btn xget", "Download");
      get.href = fileURL(tid, name);
      get.setAttribute("download", name);
      get.setAttribute("aria-label", "Download " + name);
      // A download manager can take over the click and prevent the browser's
      // default action. The proxy still verifies every byte before Done.
      get.addEventListener("click", function () { watchDownload(tid); });
      var rm = button(doc, "btn danger", "Remove");
      rm.setAttribute("aria-label", "Remove " + name);
      // A shared folder's file: its full path on this machine, and Copy path.
      var where = el(doc, "code", "xfpath"), cp = button(doc, "btn", "Copy path");
      cp.setAttribute("aria-label", "Copy the path of " + name);
      cp.hidden = where.hidden = true;
      cp.addEventListener("click", function () {
        var t = find(tid), p = filePath(t, files(t).filter(function (x) { return x.name === name; })[0]);
        if (p) copy(p, "File path", cp);
      });
      var err = el(doc, "p", "xerr");
      err.hidden = true;
      var ask = confirmer(rm, "Remove " + name + " from this transfer?", "Remove", "Removing…", function () {
        return change("DELETE", fileURL(tid, name)).then(function (res) {
          if (!res.ok || !valid(res.j)) return res.ok ? "The server did not confirm the removal." : failText("remove " + name, res);
          put(res.j);
          delete uiOf(tid).picked[name];
          notify(name + " is removed.");
          render();
          if (d && !box.contains(doc.activeElement)) d.head.focus();
          return "";
        });
      }, err);
      add(li, lab, size, add(el(doc, "span", "xfacts"), cp, get, rm), where, ask, err);
      return { li: li, cb: cb, size: size, get: get, rm: rm, ask: ask, where: where, cp: cp };
    }

    function selectShown(on) {
      var t = find(selected);
      if (!t) return;
      var u = uiOf(t.id), q = u.query.trim().toLowerCase();
      files(t).forEach(function (f) {
        if (q && f.name.toLowerCase().indexOf(q) < 0) return;
        if (on) u.picked[f.name] = true; else delete u.picked[f.name];
      });
      renderFiles(t);
    }
    function pickedNames(t) { var u = uiOf(t.id); return files(t).filter(function (f) { return u.picked[f.name]; }).map(function (f) { return f.name; }); }
    function start(url, name) {
      if (o.download) { o.download(url, name); return; }
      var a = el(doc, "a");
      a.href = url;
      if (name) a.setAttribute("download", name);
      a.hidden = true;
      box.appendChild(a);
      a.click();
      a.remove();
    }
    function downloadSelected() {
      var t = find(selected);
      if (!t || !canDownload(t)) return;
      var names = pickedNames(t), plan = downloadPlan(names.length, zipOnlyDownload(t));
      if (plan === "none" || plan === "zip-only") return;
      // One at a time, a moment apart, so the browser takes each.
      names.forEach(function (n, i) { setTimeout(function () { start(fileURL(t.id, n), n); }, i * 400); });
      watchDownload(t.id);
      notify("Downloading " + plural(names.length, "file") + "…");
    }
    function downloadZip() {
      var t = find(selected);
      if (!t || !canDownload(t)) return;
      var names = pickedNames(t), all = !names.length || names.length === files(t).length;
      start(zipURL(t.id, all ? [] : names), "");
      watchDownload(t.id);
      notify("Downloading " + (all ? "all files" : plural(names.length, "file")) + " as one ZIP…");
    }

    // ---- uploads ----
    function pick(list) {
      var t = find(selected);
      if (!t) return;
      var queued = queue.filter(function (q) { return q.tid === t.id && (q.status === "waiting" || q.status === "uploading"); }).map(function (q) { return q.name; });
      var plan = planUpload(t, list, queued);
      var lines = [];
      if (plan.blocked) lines.push(plan.blocked + (plan.archive ? " " + plan.archive : ""));
      plan.refused.forEach(function (r) { lines.push(r.name + " " + r.reason + "."); });
      d.refused.replaceChildren.apply(d.refused, lines.map(function (s) { return el(doc, "p", null, s); }));
      d.refused.hidden = !lines.length;
      if (lines.length) d.refused.setAttribute("role", "alert");
      // A ZIP suggestion is advice, not an error: shown apart from the refusals.
      d.suggest.textContent = plan.suggest || "";
      d.suggest.hidden = !plan.suggest;
      plan.ok.forEach(function (f) { queue.push({ tid: t.id, file: f, name: f.name, size: f.size, status: "waiting", loaded: 0, error: "" }); });
      renderQueue(t.id);
      pump();
    }
    function pump() {
      if (queue.some(function (q) { return q.status === "uploading"; })) return;
      var next = queue.filter(function (q) { return q.status === "waiting"; })[0];
      if (!next) return;
      send(next);
    }
    function send(item) {
      var x = o.xhr();
      item.xhr = x;
      item.status = "uploading";
      item.loaded = 0;
      item.error = "";
      x.open("PUT", fileURL(item.tid, item.name));
      x.setRequestHeader(CSRF_HEADER, "1");
      x.setRequestHeader("Content-Type", "application/octet-stream");
      if (x.upload) x.upload.onprogress = function (e) { if (e && e.lengthComputable !== false) { item.loaded = e.loaded; paintItem(item); } };
      x.onload = function () {
        var j = null;
        try { j = JSON.parse(x.responseText || "null"); } catch (e) { j = null; }
        if (x.status >= 200 && x.status < 300 && valid(j) && j.id === item.tid && files(j).some(function (f) { return f.name === item.name; })) {
          item.status = "done";
          item.loaded = item.size;
          item.file = null; // the server has it; keep no copy in the browser
          put(j);
        } else {
          item.status = "failed";
          if (x.status === 401 && o.signedOut) o.signedOut();
          item.error = x.status === 401 ? "The sign-in has expired." : x.status >= 200 && x.status < 300 ? "The server did not confirm the file." :
            (j && j.error ? j.error : "HTTP " + x.status);
        }
        finish(item);
      };
      x.onerror = function () { item.status = "failed"; item.error = "The connection failed."; finish(item); };
      x.onabort = function () { if (item.status === "uploading") item.status = "cancelled"; finish(item); };
      paintItem(item);
      x.send(item.file);
    }
    function finish(item) {
      item.xhr = null;
      var tid = item.tid;
      var left = queue.filter(function (q) { return q.tid === tid && (q.status === "waiting" || q.status === "uploading"); }).length;
      var note = "";
      if (!left) {
        var done = queue.filter(function (q) { return q.tid === tid && q.status === "done"; }).length + (cleared[tid] || 0);
        var failed = queue.filter(function (q) { return q.tid === tid && q.status === "failed"; }).length;
        note = failed ? plural(failed, "upload") + " failed; retry or remove " + (failed === 1 ? "it" : "them") + "." : done ? plural(done, "file") + " uploaded." : "Uploads cancelled.";
        clearDone(tid);
      }
      if (d && d.id === tid) render(); else renderQueue(tid);
      if (note && v) notify(note);
      pump();
    }
    // The batch is over: the uploaded files are in the file list, so their rows and file
    // references leave the queue. Failed and cancelled ones stay for Retry; their count of
    // uploaded files stays in the queue's summary while they do.
    function clearDone(tid) {
      queue.forEach(function (q) {
        if (q.tid !== tid || q.status !== "done") return;
        cleared[tid] = (cleared[tid] || 0) + 1;
        q.file = null;
        if (q.row) q.row.li.remove();
        q.row = null;
      });
      queue = queue.filter(function (q) { return !(q.tid === tid && q.status === "done"); });
      if (!queue.some(function (q) { return q.tid === tid; })) delete cleared[tid];
    }
    function cancel(item) {
      if (item.status === "uploading" && item.xhr) { item.status = "cancelled"; item.xhr.abort(); return; }
      if (item.status === "waiting") { item.status = "cancelled"; renderQueue(item.tid); }
    }
    function cancelAll(tid) {
      queue.filter(function (q) { return q.tid === tid && q.status === "waiting"; }).forEach(function (q) { q.status = "cancelled"; });
      queue.filter(function (q) { return q.tid === tid && q.status === "uploading"; }).forEach(cancel);
      renderQueue(tid);
    }
    function retry(item) {
      var t = find(item.tid);
      if (!t || !canUpload(t)) return;
      if (files(t).some(function (f) { return f.name === item.name; })) { item.status = "failed"; item.error = "It is already there; files are never overwritten."; renderQueue(item.tid); return; }
      item.status = "waiting";
      item.error = "";
      renderQueue(item.tid);
      pump();
    }
    function dismiss(item) {
      item.file = null;
      queue = queue.filter(function (q) { return q !== item; });
      if (!queue.some(function (q) { return q.tid === item.tid; })) delete cleared[item.tid];
      renderQueue(item.tid);
    }

    function renderQueue(tid) {
      if (!d || d.id !== tid) return;
      var mine = queue.filter(function (q) { return q.tid === tid; });
      d.queue.hidden = !mine.length;
      var active = mine.filter(function (q) { return q.status === "waiting" || q.status === "uploading"; });
      var doneN = mine.filter(function (q) { return q.status === "done"; }).length + (cleared[tid] || 0);
      var notN = mine.filter(function (q) { return q.status === "failed" || q.status === "cancelled"; }).length;
      setText(d.queueText, active.length ? "Uploading " + (doneN + 1) + " of " + (doneN + active.length) + "…" :
        plural(doneN, "file") + " uploaded" + (notN ? ", " + notN + " not" : ""));
      d.cancelAll.hidden = !active.length;
      mine.forEach(function (q) {
        if (!q.row) q.row = queueRow(q);
        paintItem(q);
        if (q.row.li.parentNode !== d.queueList) d.queueList.appendChild(q.row.li);
      });
      Array.prototype.slice.call(d.queueList.children).forEach(function (li) { if (!mine.some(function (q) { return q.row.li === li; })) li.remove(); });
    }
    function queueRow(q) {
      var li = el(doc, "li", "xqitem"), bar = el(doc, "progress", "xprog");
      bar.setAttribute("max", "100");
      bar.setAttribute("aria-label", "Upload of " + q.name);
      var st = el(doc, "span", "xqst"), retryB = button(doc, "btn", "Retry"), cancelB = button(doc, "btn", "Cancel"), clear = button(doc, "btn", "Dismiss");
      retryB.addEventListener("click", function () { retry(q); });
      cancelB.addEventListener("click", function () { cancel(q); });
      clear.addEventListener("click", function () { dismiss(q); });
      retryB.setAttribute("aria-label", "Retry " + q.name);
      cancelB.setAttribute("aria-label", "Cancel " + q.name);
      clear.setAttribute("aria-label", "Dismiss " + q.name);
      add(li, add(el(doc, "span", "xqname"), el(doc, "b", null, q.name), el(doc, "small", null, fmtSize(q.size))), bar, st,
        add(el(doc, "span", "xqacts"), retryB, cancelB, clear));
      return { li: li, bar: bar, st: st, retry: retryB, cancel: cancelB, clear: clear };
    }
    function paintItem(q) {
      if (!q.row) return;
      var pct = q.status === "done" ? 100 : q.size > 0 ? Math.min(100, Math.floor(q.loaded * 100 / q.size)) : 0;
      q.row.bar.value = pct;
      q.row.bar.setAttribute("value", String(pct));
      q.row.li.setAttribute("data-status", q.status);
      setText(q.row.st, q.status === "uploading" ? pct + "%" : q.status === "waiting" ? "Waiting" : q.status === "done" ? "Uploaded" :
        q.status === "cancelled" ? "Cancelled" : "Failed: " + q.error);
      q.row.retry.hidden = q.status !== "failed" && q.status !== "cancelled";
      q.row.cancel.hidden = q.status !== "waiting" && q.status !== "uploading";
      q.row.clear.hidden = q.status === "waiting" || q.status === "uploading";
    }

    // ---- changes to a transfer ----
    // A list request started before a successful change can still contain the old status.
    function discardStaleRead() {
      if (reading) { gen++; state = "ok"; }
    }
    // Native attachment downloads can outlive the page that started them.
    // A click starts prompt checks. Each list refresh also checks once, so a
    // new tab or a failed Done can recover without a second download.
    function watchDownload(id, once) {
      var t = find(id);
      if (!isPending(t) || t.kind !== "download" || completing[id] || (once && checking[id])) return;
      var check = { delay: 500, until: now() + 60 * 60 * 1000 };
      checking[id] = check;
      function retry() {
        if (checking[id] !== check) return;
        if (once || now() >= check.until) { delete checking[id]; return; }
        (o.schedule || setTimeout)(poll, check.delay);
        check.delay = Math.min(check.delay * 2, 15000);
      }
      function poll() {
        if (checking[id] !== check) return;
        if (!isPending(find(id))) { delete checking[id]; return; }
        ask(BASE + "/" + id + "/delivery", { cache: "no-store", credentials: "same-origin" }).then(function (r) {
          if (!r.ok) {
            if (r.status === 401 && o.signedOut) o.signedOut();
            if (r.status >= 500) retry();
            else if (checking[id] === check) delete checking[id];
            return;
          }
          return body(r).then(function (j) {
            if (checking[id] !== check) return;
            if (j.served !== true) { retry(); return; }
            delete checking[id];
            if (isPending(find(id))) complete(id);
          });
        }, retry);
      }
      if (once) (o.schedule || setTimeout)(poll, 0);
      else retry();
    }

    function complete(id) {
      var t = find(id);
      if (!canComplete(t) || completing[id] || (d && selected === id && d.complete.disabled)) return;
      var why = completeProblem(t);
      if (why) { if (d && selected === id) showErr(why); return; }
      delete checking[id];
      completing[id] = true;
      if (d && selected === id) {
        d.complete.disabled = true;
        setText(d.complete, t.kind === "download" ? "Finishing…" : "Completing…");
      }
      change("POST", BASE + "/" + t.id + "/complete").then(function (res) {
        delete completing[id];
        // Another open desktop may have acknowledged the same receipt first.
        if (t.kind === "download" && res.status === 409) { load(); return; }
        if (!res.ok || !valid(res.j) || res.j.id !== t.id || res.j.status !== "completed") {
          var error = res.ok ? "The server did not confirm it is complete." : failText(t.kind === "download" ? "mark it done" : "complete it", res);
          if (d && selected === t.id) showErr(error); else notify(error);
          render();
          return;
        }
        discardStaleRead();
        put(res.j);
        notify(titleOf(res.j) + (res.j.kind === "download" ? " is done." : isPersonal(res.j) ? " is complete; its files are read-only." :
          " is complete; the agent has the files."));
        render();
        summary(); // it leaves Waiting for you at once
        if (d && selected === id && !box.contains(doc.activeElement)) d.head.focus();
      });
    }
    function unmountButton(id) {
      var stop = button(doc, "btn", mounting[id] ? "Unmounting…" : "Unmount");
      stop.title = "Stop sharing this folder and keep its files until expiry";
      stop.disabled = !!mounting[id];
      stop.addEventListener("click", function () { mount(id, false); });
      return stop;
    }

    function mount(id, on) {
      var t = find(id);
      if (!t || t.kind !== "mount" || t.status !== (on ? "unmounted" : "active") || mounting[id]) return;
      if (queue.some(function (q) { return q.tid === id && (q.status === "waiting" || q.status === "uploading"); })) {
        notify("Wait for the uploads to finish before changing this folder.");
        return;
      }
      if (d && d.id === id) d.err.hidden = true;
      mounting[id] = true;
      render();
      change("POST", BASE + "/" + id + (on ? "/mount" : "/unmount")).then(function (res) {
        delete mounting[id];
        var want = on ? "active" : "unmounted";
        if (!res.ok || !valid(res.j) || res.j.kind !== "mount" || res.j.status !== want || (on ? res.j.id === id : res.j.id !== id)) {
          render();
          var error = res.ok ? "The server did not confirm it." : failText(on ? "mount it again" : "unmount it", res);
          if (selected === id && d) showErr(error); else notify(error);
          return;
        }
        discardStaleRead();
        if (on) {
          // Mounted again under a new link: the old one never works again.
          data = (data || []).filter(function (x) { return x.id !== id; });
          if (ui[id]) { ui[res.j.id] = ui[id]; delete ui[id]; }
          if (o.onMoved) o.onMoved(id, res.j.id);
        }
        put(res.j);
        if (!on && isPersonal(t)) showUnmounted = false;
        if (on && selected === id) select(res.j.id);
        else if (!on && selected === id && isPersonal(t)) back();
        else render();
        notify(on ? titleOf(res.j) + " is mounted again under a new link. Old links no longer work." :
          "Folder unmounted. Files stay until expiry.");
        if (!on && selected === id && d) d.remount.focus();
        summary();
      });
    }
    function removeTransfer() {
      var t = find(selected);
      if (!t) return Promise.resolve("");
      return change("DELETE", BASE + "/" + t.id).then(function (res) {
        if (!res.ok || !res.j || res.j.ok !== true) return res.ok ? "The server did not confirm the deletion." : failText("delete it", res);
        data = data.filter(function (x) { return x.id !== t.id; });
        delete ui[t.id];
        // Detach the whole transfer's queue before aborting anything: an abort's handlers
        // would otherwise pump the next waiting file of a transfer that no longer exists.
        var gone = queue.filter(function (q) { return q.tid === t.id; });
        queue = queue.filter(function (q) { return q.tid !== t.id; });
        delete cleared[t.id];
        gone.forEach(function (q) { q.status = "cancelled"; q.file = null; });
        gone.forEach(function (q) {
          var x = q.xhr;
          q.xhr = null;
          if (!x) return;
          x.onload = x.onerror = x.onabort = null;
          if (x.upload) x.upload.onprogress = null;
          x.abort();
        });
        back(true);
        notify(titleOf(t) + " is deleted.");
        v.create.focus();
        summary();
        pump(); // other transfers' waiting uploads go on
        return "";
      });
    }
    function showErr(text) { d.err.textContent = text; d.err.hidden = false; }

    function summary() { if (o.onSummary && data) o.onSummary(summarize(data)); }

    // ---- reading ----
    // Reads the list; quiet reads (polls) keep what is shown when they fail.
    var reading = null;
    function load(quiet) {
      // A poll while a read is out waits for that read instead of replacing it.
      if (quiet && reading) return reading;
      var mine = ++gen;
      if (!quiet) { state = "loading"; if (v) setText(v.status, data ? "Updating…" : ""); render(); }
      var p = ask(BASE, { cache: "no-store", credentials: "same-origin" }).then(function (r) {
        if (r.status === 401) { if (o.signedOut) o.signedOut(); throw { text: "The sign-in has expired." }; }
        return body(r).then(function (j) {
          if (r.status === 502 || r.status === 503 || r.status === 404) throw { state: "offline" };
          if (!r.ok) throw { text: j.error || "HTTP " + r.status };
          if (!Array.isArray(j.transfers)) throw { text: "The answer was not a list of transfers." };
          return j.transfers;
        });
      }).then(function (list) {
        if (mine !== gen) return;
        data = visible(list);
        data.forEach(function (t) {
          if (t.kind === "download" && isPending(t)) watchDownload(t.id, true);
        });
        state = "ok";
        if (v && !quiet) setText(v.status, message);
        render();
        summary();
      }, function (e) {
        if (mine !== gen) return;
        if (quiet && data) { if (v) setText(v.status, "Could not refresh; showing the last list."); return; }
        state = e && e.state === "offline" ? "offline" : "error";
        message = e && e.text ? String(e.text) : "Could not reach the desktop platform.";
        data = quiet ? data : null;
        render();
      }).then(function () { if (reading === p) reading = null; });
      reading = p;
      return p;
    }
    // A transfer a link names, when the list does not have it.
    function loadOne(id) {
      return ask(BASE + "/" + id, { cache: "no-store", credentials: "same-origin" }).then(function (r) {
        if (r.status === 401 && o.signedOut) o.signedOut();
        return body(r).then(function (j) { return r.ok && valid(j) && j.id === id && j.status !== "staging" ? j : null; });
      }, function () { return null; });
    }

    // Opens the panel, at one transfer when id names it.
    function open(id) {
      isOpen = true;
      showUnmounted = false;
      if (!v) build();
      message = "";
      var want = isId(id) ? id : "";
      // Opened without a link (the menu, the button), it shows the list, never a detail left from before.
      selected = ""; d = null; v.detail.replaceChildren(); missing = "";
      return load().then(function () {
        if (!want || !data) return;
        if (find(want)) { select(want); return; }
        return loadOne(want).then(function (t) {
          if (t) { put(t); select(want); return; }
          missing = "This transfer link no longer works: the transfer was deleted, expired, or mounted again under a new link.";
          render();
        });
      });
    }
    function close() { isOpen = false; }

    return {
      open: open, close: close, isOpen: function () { return isOpen; },
      reload: function () { return load(); }, refresh: function () { return load(true); },
      selected: function () { return selected; },
      uploading: function () { return queue.some(function (q) { return q.status === "uploading" || q.status === "waiting"; }); }
    };
  }

  return {
    BASE: BASE, CSRF_HEADER: CSRF_HEADER, BULK_LIMIT: BULK_LIMIT, ZIP_SUGGEST: ZIP_SUGGEST, MAX_TTL: MAX_TTL, SENSITIVE_TTL: SENSITIVE_TTL,
    isId: isId, transferLink: transferLink, transferURL: transferURL, inboxPath: inboxPath, folderPath: folderPath, filePath: filePath, linkTarget: linkTarget, interceptTransferLinks: interceptTransferLinks,
    fileURL: fileURL, zipURL: zipURL, nameProblem: nameProblem, allowedName: allowedName, limits: limits, rulesText: rulesText,
    canUpload: canUpload, canDownload: canDownload, canComplete: canComplete, isPending: isPending, zipAllowed: zipAllowed,
    planUpload: planUpload, completeProblem: completeProblem, downloadPlan: downloadPlan, zipOnlyDownload: zipOnlyDownload, summarize: summarize, groups: groups, listed: listed,
    fmtSize: fmtSize, fmtLeft: fmtLeft, ttlChoices: ttlChoices,
    renderFilesMenu: renderFilesMenu, createTransferPanel: createTransferPanel
  };
});
