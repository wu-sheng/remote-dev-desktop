/*
Portions of this file are adapted from Agent of Empires v1.27.0
(https://github.com/agent-of-empires/agent-of-empires): the workspace list's grouping and
ordering, ported from web/src/hooks/useWorkspaces.ts, web/src/hooks/useRepoGroups.ts,
web/src/lib/sidebarGroups.ts, web/src/lib/sidebarSort.ts and web/src/lib/groupOrder.ts.
Those portions are used under the following license:

MIT License

Copyright (c) 2026 Nathan Brake

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
*/
// File Workspaces on the desktop page. desktop.html carries this script inline (the page's
// policy runs inline script only); the tests in testdata/ run it under Node. Its parts:
//
//   - The workspace list: aoe's live session list (GET /api/sessions?state=untrashed), grouped
//     and ordered as aoe's sidebar groups it, keeping the sessions active in the last hour. The
//     grouping is a port of aoe v1.27.0's web/src/hooks/useWorkspaces.ts, hooks/useRepoGroups.ts,
//     lib/sidebarGroups.ts, lib/sidebarSort.ts and lib/groupOrder.ts, without what the desktop
//     has no use for (plugin sorts, collapse state, registered projects).
//   - The worktree rows: a session's roots as the code view lists them, the recently viewed
//     code this browser keeps, and the row that shows a root with its kind and path.
//   - The File Workspaces menu that shows the list, and where it opens: each session opens to
//     its worktrees.
//   - The code panel: a code view link opens in a same-origin iframe over the dashboard.
(function (root, factory) {
  var api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskWorkspaces = api;
})(this, function () {
  "use strict";

  // ---- the workspace list ------------------------------------------------------------------
  var WINDOW_MS = 60 * 60 * 1000;
  var SESSIONS_URL = "/api/sessions?state=untrashed";
  var UNGROUPED = "__ungrouped__", MULTI_REPO = "__multi_repo__", SCRATCH = "__scratch__";
  var SESSION_ID = /^[A-Za-z0-9_-]{1,64}$/;

  function epochOr(ts) {
    if (!ts) return -Infinity;
    var n = Date.parse(ts);
    return isFinite(n) ? n : -Infinity;
  }
  function live(s) { return s.status === "Running" || s.status === "Waiting" || s.status === "Starting"; }
  // The newest of the times aoe records a session doing something: created, last accessed and
  // last entered Idle.
  function lastActivity(s) {
    return Math.max(epochOr(s.created_at), epochOr(s.last_accessed_at), epochOr(s.idle_entered_at));
  }
  // Active in the last hour: running, starting or waiting now, or created, accessed or gone idle
  // at most an hour before now.
  function recentlyActive(s, now) { return live(s) || lastActivity(s) >= now - WINDOW_MS; }

  function normalizePath(p) { return String(p == null ? "" : p).replace(/\/+$/, ""); }
  function repoPathOf(s) { return normalizePath(s.main_repo_path != null ? s.main_repo_path : s.project_path); }

  // useWorkspaces: worktree sessions (with a branch) of one repository share a workspace; any
  // other session is a workspace of its own.
  function buildWorkspaces(sessions) {
    var byKey = new Map();
    sessions.forEach(function (s) {
      var repo = repoPathOf(s);
      var key = s.branch ? repo + "::" + s.branch : repo + "::__session__::" + s.id;
      var list = byKey.get(key);
      if (list) list.push(s);
      else byKey.set(key, [s]);
    });
    var out = [];
    byKey.forEach(function (list, id) {
      out.push({ id: id, branch: list[0].branch || null, projectPath: repoPathOf(list[0]), sessions: list });
    });
    return out;
  }

  // sidebarSort
  function compareNames(a, b) { return a.toLowerCase().localeCompare(b.toLowerCase()); }
  function descending(a, b) { return a === b ? 0 : a > b ? -1 : 1; }
  function sessionsOf(workspaces) {
    var out = [];
    workspaces.forEach(function (ws) { out.push.apply(out, ws.sessions); });
    return out;
  }
  function workspacesNewestMs(workspaces) {
    var best = -Infinity;
    sessionsOf(workspaces).forEach(function (s) { best = Math.max(best, epochOr(s.created_at)); });
    return best;
  }
  function headerNewestMs(sessions) {
    var best = -Infinity;
    sessions.forEach(function (s) {
      if (s.archived_at == null && s.trashed_at == null) best = Math.max(best, epochOr(s.created_at));
    });
    return best;
  }
  function workspaceLabel(ws) {
    var title = ws.sessions[0] ? String(ws.sessions[0].title || "").trim() : "";
    return (ws.sessions.length === 1 ? title || ws.branch : ws.branch || title) || "default";
  }
  function isSunk(ws) {
    return ws.sessions.length > 0 && ws.sessions.every(function (s) {
      return s.archived_at != null || s.snoozed_until != null || s.trashed_at != null;
    });
  }
  function isPinned(ws) { return ws.sessions.some(function (s) { return s.pinned_at != null; }); }
  // Pinned first, archived and snoozed last.
  function tier(ws) { return isPinned(ws) ? 0 : isSunk(ws) ? 2 : 1; }
  function byNewest(a, b) {
    return tier(a) - tier(b) || descending(workspacesNewestMs([a]), workspacesNewestMs([b])) || a.id.localeCompare(b.id);
  }
  function byName(a, b) {
    return tier(a) - tier(b) || compareNames(workspaceLabel(a), workspaceLabel(b)) || a.id.localeCompare(b.id);
  }
  function rankOf(list) {
    var rank = new Map();
    list.forEach(function (x, i) { rank.set(x, i); });
    return rank;
  }
  // The shared Custom order; a workspace it does not list yet sits on top, newest first.
  function byCustomOrder(order) {
    var rank = rankOf(order);
    return function (a, b) {
      var t = tier(a) - tier(b);
      if (t !== 0) return t;
      var ar = rank.get(a.id), br = rank.get(b.id);
      if (ar === undefined || br === undefined) {
        if (ar !== br) return ar === undefined ? -1 : 1;
        return workspacesNewestMs([b]) - workspacesNewestMs([a]) || a.id.localeCompare(b.id);
      }
      return ar - br;
    };
  }
  function workspaceComparator(sort, order) {
    return sort === "name" ? byName : sort === "newest" ? byNewest : byCustomOrder(order);
  }

  // groupOrder
  function normalizeGroupPath(p) {
    var t = typeof p === "string" ? p.trim() : "";
    return t === "" ? "" : t.replace(/^\/+|\/+$/g, ""); // "feature" and "feature/" are one group
  }
  function groupDisplayName(p) { return p === "" ? "Ungrouped" : p.split("/").join(" / "); }
  function compareSegments(a, b) {
    var l = a.toLowerCase(), r = b.toLowerCase();
    if (l !== r) return l < r ? -1 : 1;
    return a === b ? 0 : a < b ? -1 : 1;
  }
  // One order for the Group headers of every profile: profiles by name, each path where first seen.
  function mergeGroupOrder(byProfile) {
    var seen = new Set(), out = [];
    Object.keys(byProfile || {}).sort().forEach(function (name) {
      (Array.isArray(byProfile[name]) ? byProfile[name] : []).forEach(function (p) {
        if (typeof p === "string" && !seen.has(p)) { seen.add(p); out.push(p); }
      });
    });
    return out;
  }
  // Group paths under Custom: a Group before its descendants, siblings in order, siblings the
  // order lacks after the listed ones, by name.
  function groupPathComparator(order) {
    var rank = rankOf(order);
    return function (a, b) {
      var left = a.split("/"), right = b.split("/");
      for (var i = 0; i < Math.min(left.length, right.length); i++) {
        if (left[i] === right[i]) continue;
        var l = rank.get(left.slice(0, i + 1).join("/")), r = rank.get(right.slice(0, i + 1).join("/"));
        if (l === undefined) l = Infinity;
        if (r === undefined) r = Infinity;
        if (l !== r) return l - r;
        return compareSegments(left[i], right[i]);
      }
      return left.length - right.length;
    };
  }
  // Group paths under Newest first: a Group before its descendants, siblings by the newest
  // session under them, then by name.
  function newestPathComparator(workspaces) {
    var members = new Map();
    sessionsOf(workspaces).forEach(function (s) {
      var parts = normalizeGroupPath(s.group_path).split("/");
      for (var i = 1; i <= parts.length; i++) {
        var prefix = parts.slice(0, i).join("/"), list = members.get(prefix);
        if (list) list.push(s);
        else members.set(prefix, [s]);
      }
    });
    var newest = new Map();
    members.forEach(function (list, p) { newest.set(p, headerNewestMs(list)); });
    return function (a, b) {
      var left = a.split("/"), right = b.split("/");
      for (var i = 0; i < Math.min(left.length, right.length); i++) {
        if (left[i] === right[i]) continue;
        var at = function (parts) {
          var v = newest.get(parts.slice(0, i + 1).join("/"));
          return v === undefined ? -Infinity : v;
        };
        return descending(at(left), at(right)) || compareNames(left[i], right[i]) || (left[i] < right[i] ? -1 : 1);
      }
      return left.length - right.length;
    };
  }

  // sidebarGroups.buildSessionGroups: workspaces split by each session's group_path; a workspace
  // whose sessions are in several Groups shows in each. Ungrouped leads.
  function sessionGroups(workspaces, compareWorkspace, comparePaths, ungrouped) {
    var cmpPaths = comparePaths === "newest" ? newestPathComparator(workspaces) : comparePaths;
    var byGroup = new Map(), order = [];
    workspaces.forEach(function (ws) {
      var byPath = new Map();
      ws.sessions.forEach(function (s) {
        var gp = ungrouped ? "" : normalizeGroupPath(s.group_path), list = byPath.get(gp);
        if (list) list.push(s);
        else byPath.set(gp, [s]);
      });
      byPath.forEach(function (sessions, gp) {
        var slice = { id: ws.id, branch: ws.branch, projectPath: ws.projectPath, sessions: sessions };
        var bucket = byGroup.get(gp);
        if (bucket) bucket.push(slice);
        else { byGroup.set(gp, [slice]); order.push(gp); }
      });
    });
    var groups = order.map(function (gp) {
      return { id: gp === "" ? UNGROUPED : gp, groupPath: gp, displayName: groupDisplayName(gp),
        workspaces: byGroup.get(gp).sort(compareWorkspace) };
    });
    groups.sort(function (a, b) {
      if (a.id === UNGROUPED) return -1;
      if (b.id === UNGROUPED) return 1;
      return cmpPaths ? cmpPaths(a.groupPath, b.groupPath) : compareNames(a.displayName, b.displayName);
    });
    return groups;
  }

  // useRepoGroups: one header per repository, then Multi-repo and Scratch at the bottom.
  function repoGroups(workspaces, sort, workspaceOrdering, repositoryOrder) {
    var compareWorkspace = workspaceComparator(sort, workspaceOrdering);
    var byRepo = new Map(), multi = [], scratch = [];
    workspaces.forEach(function (ws) {
      if (ws.sessions.some(function (s) { return s.scratch === true; })) { scratch.push(ws); return; }
      if (ws.sessions.some(function (s) { return Array.isArray(s.workspace_repos) && s.workspace_repos.length > 1; })) {
        multi.push(ws);
        return;
      }
      var list = byRepo.get(ws.projectPath);
      if (list) list.push(ws);
      else byRepo.set(ws.projectPath, [ws]);
    });
    function make(id, list, name) {
      return { id: id, repoPath: id, displayName: name, workspaces: list.slice().sort(compareWorkspace) };
    }
    var groups = [];
    byRepo.forEach(function (list, path) { groups.push(make(path, list, path.split("/").pop())); });
    if (multi.length) groups.push(make(MULTI_REPO, multi, "Multi-repo"));
    if (scratch.length) groups.push(make(SCRATCH, scratch, "Scratch"));
    var headerRank = rankOf(repositoryOrder);
    function newestFirst(a, b) {
      return workspacesNewestMs(b.workspaces) - workspacesNewestMs(a.workspaces) || a.repoPath.localeCompare(b.repoPath);
    }
    function compareHeaders(a, b) {
      if (sort === "name") return compareNames(a.displayName, b.displayName) || a.repoPath.localeCompare(b.repoPath);
      if (sort === "newest") {
        return descending(headerNewestMs(sessionsOf(a.workspaces)), headerNewestMs(sessionsOf(b.workspaces))) ||
          a.repoPath.localeCompare(b.repoPath);
      }
      var ar = headerRank.get(a.id), br = headerRank.get(b.id);
      if (ar === undefined || br === undefined) return ar === br ? newestFirst(a, b) : ar === undefined ? -1 : 1;
      return ar - br;
    }
    function syntheticRank(g) { return g.id === MULTI_REPO ? 1 : g.id === SCRATCH ? 2 : 0; }
    groups.sort(function (a, b) { return syntheticRank(a) - syntheticRank(b) || compareHeaders(a, b); });
    return { groups: groups, compareWorkspace: compareWorkspace };
  }

  // sidebarGroups.buildNestedSidebarGroups: each repository's workspaces split into Groups.
  // Ungrouped rows, and a Group named after its repository, go straight under the header,
  // first; Scratch sessions are never split into Groups.
  function nestedGroups(repos, compareWorkspace, comparePaths) {
    return repos.map(function (repo) {
      var subgroups = sessionGroups(repo.workspaces, compareWorkspace, comparePaths, repo.id === SCRATCH).map(function (sg) {
        sg.headerless = sg.id === UNGROUPED || sg.groupPath === repo.displayName;
        return sg;
      });
      return { repo: repo, subgroups: subgroups.filter(function (sg) { return sg.headerless; })
        .concat(subgroups.filter(function (sg) { return !sg.headerless; })) };
    });
  }

  function validSession(s) {
    return s && typeof s === "object" && typeof s.id === "string" && SESSION_ID.test(s.id);
  }

  // The menu's list from aoe's session list: groups in aoe's order, each with sections (a
  // section's title is null when its sessions go straight under the group's header), each with
  // the sessions active in the last hour, in aoe's order. Grouping and order come from every
  // session, so what is left is shown where aoe's sidebar shows it.
  // Browser access also needs idle sessions, preserving the same sidebar order.
  function menuGroups(env, now, includeIdle = false) {
    var sessions = (env && Array.isArray(env.sessions) ? env.sessions : []).filter(validSession);
    var view = (env && env.sidebar_view) || {};
    var groupBy = view.group_by === "group" ? "group" : "project"; // aoe's default is by repository
    var sort = view.sort === "name" || view.sort === "newest" ? view.sort : "custom";
    var strings = function (x) { return Array.isArray(x) ? x.filter(function (v) { return typeof v === "string"; }) : []; };
    var workspaces = buildWorkspaces(sessions);
    var comparePaths = sort === "custom" ? groupPathComparator(mergeGroupOrder(env.group_order)) :
      sort === "newest" ? "newest" : undefined;
    var seen = new Set();
    function pick(slices) {
      var out = [];
      slices.forEach(function (ws) {
        ws.sessions.forEach(function (s) {
          if (!seen.has(s.id) && (includeIdle ? s.archived_at == null && s.trashed_at == null : recentlyActive(s, now))) { seen.add(s.id); out.push(s); }
        });
      });
      return out;
    }
    var groups;
    if (groupBy === "group") {
      groups = sessionGroups(workspaces, workspaceComparator(sort, strings(env.workspace_ordering)), comparePaths, false)
        .map(function (g) {
          return { key: "group:" + g.id, title: g.displayName, hint: g.groupPath || "Sessions in no group",
            sections: [{ key: "group:" + g.id, title: null, sessions: pick(g.workspaces) }] };
        });
    } else {
      var repos = repoGroups(workspaces, sort, strings(env.workspace_ordering), strings(env.repository_order));
      groups = nestedGroups(repos.groups, repos.compareWorkspace, comparePaths).map(function (n) {
        var r = n.repo, synthetic = r.id === MULTI_REPO || r.id === SCRATCH;
        return { key: "repo:" + r.id, title: r.displayName || r.repoPath || "Repository",
          hint: synthetic ? r.displayName + " sessions" : r.repoPath,
          sections: n.subgroups.map(function (sg) {
            return { key: "repo:" + r.id + "::" + sg.groupPath, title: sg.headerless ? null : sg.displayName, sessions: pick(sg.workspaces) };
          }) };
      });
    }
    groups.forEach(function (g) { g.sections = g.sections.filter(function (sec) { return sec.sessions.length; }); });
    return { groupBy: groupBy, sort: sort, groups: groups.filter(function (g) { return g.sections.length; }) };
  }

  function sessionTitle(s) { return String(s.title || "").trim() || s.branch || s.id; }
  // A session as Recent names it, as a worktree's owner: its title, else its branch; never its id.
  function ownerTitle(s) { return String(s.title || "").trim() || s.branch || "Untitled session"; }
  function activityLabel(s, now) {
    if (live(s)) return s.status;
    var t = lastActivity(s), state = typeof s.status === "string" ? s.status : "";
    if (!isFinite(t)) return state;
    var m = Math.max(0, Math.round((now - t) / 60000));
    return (state ? state + " · " : "") + (m < 1 ? "just now" : m + " min ago");
  }

  // ---- worktree rows -----------------------------------------------------------------------
  var ROOT_ID = /^[a-z2-7]{16}$/;
  var RECENT_KEY = "desk.codeRecent", RECENT_MAX = 30, RECENT_PER_ROOT = 5;

  function makeEl(doc, tag, cls, text) {
    var e = doc.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }

  // A session's roots as the code view's API lists them (GET /desk-api/code-view/sessions/{id}),
  // checked: id, name, branch, whether it is a Git working tree and its HEAD detached (the branch
  // is then a short commit id), whether it is the session's own directory, and its absolute
  // path. Only this call carries paths, and only File Workspaces shows them.
  function cleanRoots(j) {
    return (j && Array.isArray(j.roots) ? j.roots : []).filter(function (x) {
      return x && typeof x.id === "string" && ROOT_ID.test(x.id) && typeof x.name === "string";
    }).map(function (x) {
      var git = x.git === true;
      return { id: x.id, name: x.name, branch: typeof x.branch === "string" ? x.branch : "", git: git,
        detached: git && x.detached === true, primary: !!x.primary,
        path: typeof x.path === "string" && x.path.charAt(0) === "/" ? x.path : "" };
    });
  }

  // The code view's address for a root, at a file and line: ids and paths inside the root only.
  function codeHref(id, file, line) {
    var q = [];
    if (file) q.push("file=" + file.split("/").map(encodeURIComponent).join("/"));
    if (file && line) q.push("line=" + line);
    return "/code-view/" + id + (q.length ? "?" + q.join("&") : "");
  }

  // The recently viewed code this browser keeps (localStorage), which the code view page
  // (code-view.js) writes by the same rules: one entry per root and file (file "" for a root
  // opened at no file yet), each with the root's id, the name and branch it had then, the line
  // last shown and when. It holds no paths: File Workspaces shows a root's path from the
  // session's root list only. Pages from before kept one entry per root, and other pages on
  // this site can write the same storage, so whatever is stored is checked and put in order:
  // newest first, one entry per root and file, no root-only entry for a root that has files,
  // at most RECENT_PER_ROOT entries per root and RECENT_MAX in all.
  function recentEntry(x) {
    if (!x || typeof x !== "object" || typeof x.id !== "string" || !ROOT_ID.test(x.id)) return null;
    var file = typeof x.file === "string" ? x.file.replace(/^\/+|\/+$/g, "") : "", at = +x.at;
    if (file.length > 4096) return null;
    return { id: x.id, name: typeof x.name === "string" && x.name ? x.name : x.id,
      branch: typeof x.branch === "string" ? x.branch : "", file: file,
      line: file && x.line > 0 ? Math.floor(x.line) : 0, at: at > 0 && at < 8.64e15 ? at : 0 }; // a time a Date can hold
  }
  function cleanRecent(list) {
    if (!Array.isArray(list)) return [];
    var all = [], hasFiles = new Set(), seen = new Set(), per = new Map(), out = [];
    list.forEach(function (x, i) {
      var e = recentEntry(x);
      if (e) all.push({ e: e, i: i });
    });
    all.sort(function (a, b) { return b.e.at - a.e.at || a.i - b.i; });
    all.forEach(function (p) { if (p.e.file) hasFiles.add(p.e.id); });
    all.forEach(function (p) {
      var e = p.e, key = e.id + "\n" + e.file, n = per.get(e.id) || 0;
      if (seen.has(key) || (!e.file && hasFiles.has(e.id)) || n >= RECENT_PER_ROOT || out.length >= RECENT_MAX) return;
      seen.add(key);
      per.set(e.id, n + 1);
      out.push(e);
    });
    return out;
  }
  function readRecent(storage) {
    try { return cleanRecent(JSON.parse((storage && storage.getItem(RECENT_KEY)) || "[]")); } catch (e) { return []; }
  }
  // The list with what was just viewed on top: x is a root, at a file and line or at none.
  // The same file again replaces its entry; a root opened at no file adds nothing once the
  // root has files.
  function addRecent(list, x, now) {
    var e = recentEntry({ id: x.id, name: x.name, branch: x.branch, file: x.file, line: x.line, at: now });
    if (!e) return cleanRecent(list);
    return cleanRecent([e].concat((list || []).filter(function (y) { return !(y && y.id === e.id && (y.file || "") === e.file); })));
  }
  function rememberRecent(storage, x, now) {
    try { storage.setItem(RECENT_KEY, JSON.stringify(addRecent(readRecent(storage), x, now))); } catch (e) {}
  }
  // A Recent entry as File Workspaces shows it: the root as its session lists it now (name,
  // branch, kind, path), at the file and line last viewed. The current list is the authority,
  // also for entries older pages kept with no more than an id, a name and a branch.
  function joinRecent(x, root) {
    return { id: x.id, name: root.name, branch: root.branch, git: root.git, detached: root.detached, path: root.path,
      file: x.file, line: x.line, at: x.at };
  }
  // Recent as File Workspaces shows it: the entries of the listed worktrees (roots, a Map by
  // id, as their sessions list them now, with root.owners the titles of their sessions), by
  // worktree, the one viewed last first. Each group is its root, shown once with its owners,
  // and its files, newest first; a root viewed at no file yet carries the time it was opened
  // instead.
  function recentGroups(entries, roots) {
    var groups = [], byID = new Map();
    cleanRecent(entries).forEach(function (x) {
      var root = roots.get(x.id);
      if (!root) return;
      var g = byID.get(x.id);
      if (!g) {
        g = { root: joinRecent({ id: x.id, file: "", line: 0, at: 0 }, root), files: [] };
        g.root.owners = Array.isArray(root.owners) ? root.owners.slice() : [];
        byID.set(x.id, g);
        groups.push(g);
      }
      if (x.file) g.files.push(joinRecent(x, root));
      else g.root.at = x.at;
    });
    return groups;
  }

  // What a root is, in words: the accessible name of its icon.
  function rootKind(x) { return !x.git ? "Directory, not Git" : x.detached ? "Git worktree, detached HEAD" : "Git worktree"; }
  var SVG_NS = "http://www.w3.org/2000/svg";
  var ICONS = {
    git: "M6 3v12M15 6a3 3 0 1 0 6 0a3 3 0 1 0-6 0M3 18a3 3 0 1 0 6 0a3 3 0 1 0-6 0M18 9a9 9 0 0 1-9 9", // a branch
    detached: "M8 12a4 4 0 1 0 8 0a4 4 0 1 0-8 0M2 12h6M16 12h6", // a commit
    dir: "M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" // a folder
  };
  // The icon that tells a Git worktree (a branch; a commit when HEAD is detached) from a plain
  // directory (a folder), named for screen readers and on hover.
  function rootIcon(doc, x, size) {
    var shape = !x.git ? "dir" : x.detached ? "detached" : "git", kind = rootKind(x);
    var svg = doc.createElementNS(SVG_NS, "svg"), title = doc.createElementNS(SVG_NS, "title"), path = doc.createElementNS(SVG_NS, "path");
    [["class", "ricon " + shape], ["width", String(size)], ["height", String(size)], ["viewBox", "0 0 24 24"],
      ["role", "img"], ["aria-label", kind], ["focusable", "false"]].forEach(function (a) { svg.setAttribute(a[0], a[1]); });
    title.textContent = kind;
    [["d", ICONS[shape]], ["fill", "none"], ["stroke", "currentColor"], ["stroke-width", "2"],
      ["stroke-linecap", "round"], ["stroke-linejoin", "round"]].forEach(function (a) { path.setAttribute(a[0], a[1]); });
    svg.appendChild(title);
    svg.appendChild(path);
    return svg;
  }
  // A path as text that may break after each slash when it wraps; copied, it is the path as is.
  function pathText(doc, cls, p) {
    var e = makeEl(doc, "span", cls), parts = p.split("/");
    parts.forEach(function (part, i) {
      var last = i === parts.length - 1, text = last ? part : part + "/";
      if (text) e.appendChild(doc.createTextNode(text));
      if (!last && i > 0) e.appendChild(doc.createElement("wbr"));
    });
    return e;
  }
  // When Recent code was viewed in this browser, said as such, so it is not read as a commit's
  // or an agent's time: "Viewed 23 min ago".
  function viewedAt(doc, when) {
    var e = makeEl(doc, "span", "when", "Viewed " + when);
    e.title = "Last viewed in this browser " + when;
    return e;
  }
  // Fills a worktree link of File Workspaces: the root's kind (icon), its name, its branch
  // (left out when it reads the same as the name) or detached commit, for a Recent heading the
  // AoE sessions it belongs to (x.owners), and its full path on this machine, all in full; for a
  // Recent root viewed at no file, when (when: "23 min ago"). The root's id is in the link only.
  function rootRow(doc, a, x, when) {
    a.appendChild(rootIcon(doc, x, 14));
    var main = makeEl(doc, "span", "cmain"), head = makeEl(doc, "span", "chead");
    head.appendChild(makeEl(doc, "span", "cname", x.name));
    if (x.branch && (x.detached || x.branch !== x.name)) {
      var br = makeEl(doc, "span", "br", x.detached ? "detached at " + x.branch : x.branch);
      br.title = x.detached ? "Detached HEAD at commit " + x.branch : "Branch " + x.branch;
      head.appendChild(br);
    }
    main.appendChild(head);
    var owners = Array.isArray(x.owners) ? x.owners : [];
    if (owners.length) {
      var own = makeEl(doc, "span", "cowner", owners.length === 1 ? "AoE session: " : "AoE sessions: ");
      owners.forEach(function (t, i) {
        if (i) own.appendChild(doc.createTextNode(", "));
        own.appendChild(makeEl(doc, "span", "oname", t));
      });
      main.appendChild(own);
    }
    if (x.path) main.appendChild(pathText(doc, "cpath", x.path));
    a.appendChild(main);
    if (when) a.appendChild(viewedAt(doc, when));
    return a;
  }
  // Fills a Recent file link, under its worktree: the file's directory in the root, its name,
  // the line last shown, and when it was viewed.
  function fileRow(doc, a, x, when) {
    var f = makeEl(doc, "span", "cfile"), cut = x.file.lastIndexOf("/");
    if (cut >= 0) f.appendChild(pathText(doc, "fdir", x.file.slice(0, cut + 1)));
    f.appendChild(makeEl(doc, "span", "fbase", x.file.slice(cut + 1)));
    if (x.line) f.appendChild(makeEl(doc, "span", "fline", ":" + x.line));
    a.appendChild(f);
    if (when) a.appendChild(viewedAt(doc, when));
    return a;
  }

  // ---- where the menu opens ----------------------------------------------------------------
  // File Workspaces opens under the control that opened it (anchor: its client rect), with its
  // left edge on the control's when it fits, else moved left until it does; as wide as maxWidth
  // within the viewport less a margin and the safe-area insets, so nothing scrolls sideways; and
  // as tall as the viewport leaves under the control. view is {width, height, insets}.
  function placeMenu(anchor, view, opt) {
    opt = opt || {};
    var ins = view.insets || {}, margin = opt.margin != null ? opt.margin : 8, gap = opt.gap != null ? opt.gap : 6;
    var minLeft = Math.ceil(margin + (ins.left || 0)), maxRight = Math.floor(view.width - margin - (ins.right || 0));
    var width = Math.max(0, Math.min(opt.maxWidth || 840, maxRight - minLeft));
    var left = Math.max(minLeft, Math.min(Math.round(anchor.left), maxRight - width));
    var top = Math.round(Math.max(anchor.bottom + gap, margin + (ins.top || 0)));
    var maxHeight = Math.max(0, Math.floor(view.height - (ins.bottom || 0) - margin - top));
    return { left: left, top: top, width: width, maxHeight: maxHeight };
  }

  // ---- code view links ---------------------------------------------------------------------
  var CODE_PATH = /^\/code-view\/[a-z2-7]{16}$/;
  // A code view page on this site, as the path to load in the panel; null for anything else.
  function codeTarget(href, origin) {
    if (typeof href !== "string" || !href) return null;
    var u;
    try { u = new URL(href, origin); } catch (e) { return null; }
    if (u.origin !== origin || !CODE_PATH.test(u.pathname)) return null;
    return u.pathname + u.search + u.hash;
  }
  // A plain left click; any other (new tab, new window, download) keeps the link's default.
  function plainClick(e) { return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey; }

  var watchedDocs = new WeakSet();
  // Opens the code view links of another document on this site (the dashboard in the frame) in
  // the panel on a plain click, before the document's own handlers see the click. Once per
  // document; true when it was not watched yet.
  function interceptCodeLinks(doc, origin, open) {
    if (!doc || watchedDocs.has(doc)) return false;
    watchedDocs.add(doc);
    doc.addEventListener("click", function (e) {
      if (e.defaultPrevented || !plainClick(e)) return;
      var a = e.target && e.target.closest ? e.target.closest("a[href]") : null;
      if (!a || a.hasAttribute("download")) return;
      var target = codeTarget(typeof a.href === "string" ? a.href : a.getAttribute("href"), origin);
      if (!target) return;
      e.preventDefault();
      e.stopPropagation();
      open(target, a);
    }, true);
    return true;
  }

  // ---- the code panel ----------------------------------------------------------------------
  // The code view in an iframe over the dashboard, which stays loaded underneath. Opening adds
  // one history entry, so Back (a phone's back gesture too) closes the panel; the code view in
  // the panel replaces its own entry as it moves between files. Closing removes the iframe.
  var CLOSE_MESSAGE = "desk-code-panel-close", STATE_KEY = "deskCodePanel";

  function createCodePanel(o) {
    var win = o.win, doc = o.doc, hist = win.history;
    var frame = null, token = null, pushedLength = -1, opener = null, backDone = null;

    function ours(state) { return !!state && typeof state === "object" && state[STATE_KEY] === token; }
    function setInert(on) {
      (o.inert || []).forEach(function (e) { if (on) e.setAttribute("inert", ""); else e.removeAttribute("inert"); });
    }
    function sync() {
      if (!frame) return;
      try {
        var l = frame.contentWindow.location;
        if (l.origin === win.location.origin && CODE_PATH.test(l.pathname)) o.link.href = l.pathname + l.search + l.hash;
        var t = frame.contentDocument && frame.contentDocument.title;
        if (t) o.title.textContent = /^Code · /.test(t) ? "Code view" : t.replace(/ · Code · [\s\S]*$/, "");
      } catch (e) {}
    }

    function open(href, from) {
      var first = !frame;
      if (frame) frame.remove();
      frame = doc.createElement("iframe");
      frame.title = "Code view";
      frame.setAttribute("data-code-panel", "");
      frame.setAttribute("allow", "clipboard-write");
      frame.addEventListener("load", sync);
      frame.src = href;
      o.body.appendChild(frame);
      o.link.href = href;
      o.title.textContent = "Code view";
      if (!first) return;
      opener = from || doc.activeElement || null;
      o.sheet.hidden = false;
      if (o.shade) o.shade.hidden = false;
      setInert(true);
      token = Date.now().toString(36) + Math.random().toString(36).slice(2);
      var state = {}, old = hist.state;
      if (old && typeof old === "object") Object.keys(old).forEach(function (k) { state[k] = old[k]; });
      state[STATE_KEY] = token;
      hist.pushState(state, "", win.location.href);
      pushedLength = hist.length;
      o.closeBtn.focus();
    }

    // Closes the panel. Unless Back closed it, this takes back the history entry the panel
    // added, when it is still the current one with nothing after it; the promise settles once
    // that is done.
    function close(fromHistory) {
      if (!frame) return Promise.resolve();
      frame.remove();
      frame = null;
      o.sheet.hidden = true;
      if (o.shade) o.shade.hidden = true;
      setInert(false);
      var back = opener;
      opener = null;
      if (back && back.isConnected && typeof back.focus === "function") {
        try { back.focus(); } catch (e) {}
      }
      if (fromHistory || !ours(hist.state) || hist.length !== pushedLength) return Promise.resolve();
      return new Promise(function (resolve) {
        var done = function () { if (backDone === done) backDone = null; resolve(); };
        backDone = done;
        setTimeout(done, 600);
        hist.back();
      });
    }

    o.closeBtn.addEventListener("click", function () { close(); });
    if (o.shade) o.shade.addEventListener("click", function () { close(); });
    win.addEventListener("popstate", function (e) {
      if (backDone) { backDone(); return; }
      if (frame && !ours(e.state)) close(true);
    });
    // The code view in the panel asks to close it (its home button, Escape).
    win.addEventListener("message", function (e) {
      if (!frame || e.source !== frame.contentWindow || e.origin !== win.location.origin) return;
      if (e.data && e.data.type === CLOSE_MESSAGE) close();
    });
    // The page closes its menus on Escape first, and marks the key handled when it did.
    win.addEventListener("keydown", function (e) {
      if (e.key !== "Escape" || !frame || e.defaultPrevented) return;
      e.preventDefault();
      close();
    });

    return { open: open, close: close, sync: sync, isOpen: function () { return !!frame; }, frame: function () { return frame; } };
  }

  // ---- the File Workspaces menu ------------------------------------------------------------
  // Shows the workspace list in o.container: on top a Recent section, the recently viewed code
  // of the listed sessions' worktrees by worktree, then each group with its sessions. A session
  // opens to its worktrees (GET /desk-api/code-view/sessions/{id}); every listed session's
  // worktrees are fetched when it is first listed, so Recent shows only those, as the sessions
  // list them now. refresh() reads the list again, keeps open sessions open and rereads their
  // worktrees, keeping what is shown until then; reopening a session rereads its worktrees the
  // same way. o.item(x) makes a row's link: a root, or with x.file a Recent file in it.
  //
  // Every worktree read, first reads and rereads alike, goes through one scheduler: at most
  // MAX_READS in flight, counting the reads a closed menu left running, and one at a time per
  // session. Each open() starts a generation; a read's result shows only in the generation
  // that asked for it.
  var MAX_READS = 4;

  function createWorkspaceMenu(o) {
    var doc = o.doc, box = o.container;
    var seq = 0, isOpen = false, reads = 0, list = null, roots = new Map(), nodes = new Map(), expanded = new Set();
    var recentBox = null, listBox = null, recentKeys = new Map();
    var shownSessions = []; // the listed sessions, in the menu's order: {id, title}
    // The scheduler: queue holds this generation's waiting reads in order, waiting maps each
    // of their sessions to its read, and inflight maps each session being read to the
    // generation that asked. close() and open() leave inflight be: until those reads end they
    // still hold their connections.
    var queue = [], waiting = new Map(), inflight = new Map();

    function el(tag, cls, text) { return makeEl(doc, tag, cls, text); }

    // Asks for a read of a session's worktrees, at the front of the queue when first. A quiet
    // read rereads what is shown and keeps it until the result is in. A session this
    // generation is reading, or waiting to read, is not asked for twice.
    function schedule(id, quiet, first) {
      if (!isOpen || inflight.get(id) === seq) return;
      var job = waiting.get(id);
      if (job) {
        job.quiet = job.quiet && quiet;
        if (first && queue[0] !== job) {
          queue.splice(queue.indexOf(job), 1);
          queue.unshift(job);
        }
      } else {
        job = { id: id, quiet: quiet, gen: seq };
        waiting.set(id, job);
        if (first) queue.unshift(job);
        else queue.push(job);
      }
      var r = roots.get(id);
      if (!job.quiet && !(r && r.state === "loading")) roots.set(id, { state: "loading" });
      pump();
    }
    // Starts waiting reads in queue order while fewer than MAX_READS are in flight, passing over
    // a session whose read from an earlier generation has not ended yet.
    function pump() {
      for (var i = 0; inflight.size < MAX_READS && i < queue.length;) {
        var job = queue[i];
        if (inflight.has(job.id)) { i++; continue; }
        queue.splice(i, 1);
        waiting.delete(job.id);
        if (nodes.has(job.id)) start(job);
        else if (!job.quiet) roots.delete(job.id); // no longer listed
      }
    }
    function start(job) {
      var id = job.id;
      inflight.set(id, job.gen);
      new Promise(function (resolve) {
        resolve(o.getJSON("/desk-api/code-view/sessions/" + encodeURIComponent(id)));
      }).then(function (j) {
        return { state: "ok", roots: cleanRoots(j), note: j && typeof j.note === "string" ? j.note : "" };
      }).catch(function (err) {
        return err && err.status === 404 ? { state: "ok", roots: [], note: "This session has no worktrees on record yet." } : { state: "error" };
      }).then(function (r) {
        inflight.delete(id);
        try {
          if (isOpen && job.gen === seq) {
            if (!(job.quiet && r.state === "error")) roots.set(id, r); // a failed reread keeps what is shown
            fill(id);
            showRecent();
          }
        } finally {
          pump();
        }
      });
    }
    // Reads a session's worktrees unless they are in. A session the user opened goes to the
    // front, also when its read was already waiting.
    function want(id, first) {
      var r = roots.get(id);
      if (!r || r.state !== "ok") schedule(id, false, first);
    }

    // Puts parts in a session's body, keeping the focus on an element that stays in it.
    function setBody(n, parts) {
      var focused = doc.activeElement;
      n.body.replaceChildren.apply(n.body, parts);
      if (focused && focused !== doc.activeElement && focused.isConnected && n.body.contains(focused)) {
        focused.focus({ preventScroll: true });
      }
    }
    function rowKey(x) { return JSON.stringify([x.id, x.name, x.branch, x.git, x.detached, x.path, x.primary]); }
    function fill(id) {
      var n = nodes.get(id), r = roots.get(id);
      if (!n || !n.d.open || !r || n.shown === r) return;
      n.shown = r;
      if (r.state !== "ok") {
        n.sig = null;
        if (r.state === "loading") { setBody(n, [el("div", "cnote", "Loading worktrees…")]); return; }
        n.shown = null; // reopening the session tries again
        setBody(n, [el("div", "cnote", "Could not load worktrees. Reopen this session to retry.")]);
        return;
      }
      // A reread that changed nothing leaves the body as it is; otherwise the rows of the
      // worktrees still listed stay, with the focus in them.
      var sig = JSON.stringify([r.roots, r.note]);
      if (sig === n.sig) return;
      n.sig = sig;
      var rows = new Map(), parts = [];
      r.roots.forEach(function (x) {
        var k = rowKey(x), e = n.rows.get(k);
        if (!e || rows.has(k)) e = o.item(x);
        rows.set(k, e);
        parts.push(e);
      });
      n.rows = rows;
      if (!r.roots.length || r.note) parts.push(el("div", "cnote", r.note || "No worktrees available."));
      setBody(n, parts);
    }

    function sessionNode(s, now, sub) {
      var n = nodes.get(s.id);
      if (!n) {
        var d = el("details", "cses"), sum = el("summary"), body = el("div", "cbody"), id = s.id;
        d.setAttribute("data-session", id);
        d.appendChild(sum);
        d.appendChild(body);
        n = { d: d, sum: sum, body: body, shown: null, sig: null, rows: new Map() };
        nodes.set(id, n);
        d.open = expanded.has(id);
        d.addEventListener("toggle", function () {
          if (!d.open) { expanded.delete(id); return; }
          expanded.add(id);
          // Reopening a session reads its worktrees again (the checkouts it works in change as
          // it works), keeping the rows shown until the answer is in.
          var r = roots.get(id);
          if (r && r.state === "ok") schedule(id, true, true);
          else want(id, true);
          fill(id);
        });
      }
      n.sum.replaceChildren(el("span", "stitle", sessionTitle(s)), el("small", "sact", activityLabel(s, now)));
      n.sum.title = [s.branch, s.project_path].filter(function (x) { return typeof x === "string" && x; }).join(" · ");
      n.d.classList.toggle("cur", s.id === o.current());
      n.d.classList.toggle("sub", sub);
      return n.d;
    }

    function render(now) {
      var focused = doc.activeElement, scroll = box.scrollTop, parts = [], listed = new Set();
      shownSessions = [];
      parts.push(el("div", "cnote", "Sessions active in the last hour, " +
        (list.groupBy === "group" ? "by group" : "by repository") + " as in AoE"));
      list.groups.forEach(function (g) {
        var h = el("h3", "cgroup", g.title);
        h.title = g.hint;
        parts.push(h);
        g.sections.forEach(function (sec) {
          if (sec.title) {
            var sh = el("h4", "csub", sec.title);
            sh.title = sec.title;
            parts.push(sh);
          }
          sec.sessions.forEach(function (s) {
            if (!listed.has(s.id)) shownSessions.push({ id: s.id, title: ownerTitle(s) });
            listed.add(s.id);
            parts.push(sessionNode(s, now, !!sec.title));
          });
        });
      });
      if (!list.groups.length) parts.push(el("div", "cnote", "No sessions were active in the last hour."));
      nodes.forEach(function (_, id) { if (!listed.has(id)) nodes.delete(id); });
      listBox.replaceChildren.apply(listBox, parts);
      box.scrollTop = scroll;
      if (focused && focused !== doc.activeElement && focused.isConnected && box.contains(focused)) focused.focus();
      listed.forEach(function (id) {
        if (expanded.has(id)) want(id, true);
        fill(id);
      });
      listed.forEach(function (id) { want(id, false); });
      showRecent();
      return listed;
    }

    // The worktrees of the listed sessions, the only ones Recent may show, by id, as their
    // sessions list them now, each with the titles of the listed sessions it belongs to (owners),
    // once per session, in the menu's order. A rename or a move shows on the next read.
    function eligibleRoots() {
      var byID = new Map(), seen = new Map();
      shownSessions.forEach(function (s) {
        var r = roots.get(s.id);
        if (!r || r.state !== "ok") return;
        r.roots.forEach(function (x) {
          var root = byID.get(x.id);
          if (!root) {
            root = Object.assign({}, x, { owners: [] });
            byID.set(x.id, root);
            seen.set(x.id, new Set());
          }
          if (!seen.get(x.id).has(s.id)) { seen.get(x.id).add(s.id); root.owners.push(s.title); }
        });
      });
      return byID;
    }
    function showRecent() {
      if (!recentBox) return;
      var groups = recentGroups(o.recent(), eligibleRoots());
      // The rows are made anew (their times move on); the focus stays on its row.
      var focused = doc.activeElement, again = focused && recentBox.contains(focused) ? recentKeys.get(focused) : undefined;
      recentKeys = new Map();
      recentBox.replaceChildren();
      recentBox.hidden = !groups.length;
      if (!groups.length) return;
      recentBox.appendChild(el("h3", null, "Recent"));
      var refocus = null;
      function add(parent, x, key) {
        var e = o.item(x);
        recentKeys.set(e, key);
        parent.appendChild(e);
        if (again === key) refocus = e;
      }
      groups.forEach(function (g) {
        var box = el("div", "rgroup");
        box.setAttribute("role", "group");
        box.setAttribute("aria-label", "Recent in " + g.root.name);
        add(box, g.root, g.root.id);
        if (g.files.length) {
          var files = el("div", "rfiles");
          g.files.forEach(function (x) { add(files, x, x.id + "\n" + x.file); });
          box.appendChild(files);
        }
        recentBox.appendChild(box);
      });
      if (refocus) refocus.focus({ preventScroll: true }); // once in the document: a detached row takes no focus
    }

    function refresh() {
      if (!isOpen) return Promise.resolve();
      var mine = seq, read = ++reads;
      return o.getJSON(SESSIONS_URL).then(function (env) {
        if (mine !== seq || read !== reads) return;
        if (!env || !Array.isArray(env.sessions)) throw new Error("not a session list");
        var now = o.now(), again = !!list;
        list = menuGroups(env, now);
        var listed = render(now);
        // A reread also rereads the open sessions' worktrees, keeping what is shown until then.
        if (again) expanded.forEach(function (id) {
          var r = roots.get(id);
          if (listed.has(id) && r && r.state === "ok") schedule(id, true, false);
        });
      }).catch(function () {
        if (mine !== seq || read !== reads || list) return; // a failed reread keeps the list shown
        listBox.replaceChildren(el("div", "cnote", "Could not load sessions. Reopen File Workspaces to retry."));
      });
    }

    function open() {
      seq++;
      isOpen = true;
      list = null; roots = new Map(); nodes = new Map(); queue = []; waiting = new Map();
      expanded = new Set();
      var cur = o.current();
      if (cur) expanded.add(cur);
      recentBox = el("div", "csec");
      recentBox.hidden = true;
      recentKeys = new Map();
      listBox = el("div", "csec");
      listBox.appendChild(el("div", "cnote", "Loading sessions…"));
      box.replaceChildren(recentBox, listBox);
      return refresh();
    }
    // Reads in flight keep their place in the count until they end; their results are dropped.
    function close() { seq++; isOpen = false; queue = []; waiting = new Map(); }

    return { open: open, close: close, refresh: refresh, showRecent: showRecent,
      expanded: function () { return Array.from(expanded); } };
  }

  return {
    WINDOW_MS: WINDOW_MS,
    SESSIONS_URL: SESSIONS_URL,
    CLOSE_MESSAGE: CLOSE_MESSAGE,
    recentlyActive: recentlyActive,
    lastActivity: lastActivity,
    activityLabel: activityLabel,
    buildWorkspaces: buildWorkspaces,
    groupPathComparator: groupPathComparator,
    mergeGroupOrder: mergeGroupOrder,
    menuGroups: menuGroups,
    RECENT_KEY: RECENT_KEY,
    RECENT_MAX: RECENT_MAX,
    RECENT_PER_ROOT: RECENT_PER_ROOT,
    cleanRoots: cleanRoots,
    codeHref: codeHref,
    cleanRecent: cleanRecent,
    readRecent: readRecent,
    addRecent: addRecent,
    rememberRecent: rememberRecent,
    joinRecent: joinRecent,
    recentGroups: recentGroups,
    rootKind: rootKind,
    rootIcon: rootIcon,
    rootRow: rootRow,
    fileRow: fileRow,
    placeMenu: placeMenu,
    codeTarget: codeTarget,
    plainClick: plainClick,
    interceptCodeLinks: interceptCodeLinks,
    createCodePanel: createCodePanel,
    createWorkspaceMenu: createWorkspaceMenu
  };
});
