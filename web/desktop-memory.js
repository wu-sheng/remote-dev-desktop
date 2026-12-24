// The Memory view on the desktop page: browse the approved shared memory, read whole records and
// their sources, and ask one of aoe's agents about it. desktop.html carries this script inline,
// as it does the others; the tests in testdata/ run it under Node. Its parts:
//
//   - What a prompt asks for (intentOf, planFor). There is one prompt and no mode to set. A
//     prompt is a read-only search unless it clearly asks for work, whatever came before it, and
//     the line under the prompt says what sending will do before it is sent.
//   - Text shown as elements, never as HTML (renderText).
//   - The panel. Searches go to /desk-api/memory/ask, which has no other ability: the server runs
//     a restricted reader and rejects tool activity.
//     Work is a normal aoe session that the signed-in browser starts through aoe's own API, with
//     aoe's permission prompts on.
//
// Changing the agent sends nothing and keeps everything on screen. An agent gets the prompt, the
// scope, records and bounded recent context. Independent comparisons start fresh. The thread is
// kept in this page's memory only.
(function (root, factory) {
  var api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskMemory = api;
})(this, function () {
  "use strict";

  var API = "/desk-api/memory", AGENT_KEY = "desk.memoryAgent";
  var TASKS = ["audit", "design", "implement", "merge", "review", "schedule"];
  var MAX_QUESTION = 4000, MAX_SELECTED = 12, MAX_SHARED = 3, MAX_SHARED_TEXT = 30000, MAX_TARGETS = 3;

  // ---- what a prompt asks for --------------------------------------------------------------
  var DET = "(?:the|this|our|its|current|actual|latest|live|main|feature)";
  // Code itself, not a rule about it ("the code review guidance", "branch naming").
  var CODE = "(?:source(?:\\s+(?:code|tree))?|code(?:base)?|implementation|branch|repo(?:sitory)?|checkout)\\b" +
    "(?!\\s+(?:reviews?|views?|styles?|owners?|rules?|guidance|polic(?:y|ies)|records?|conventions?|principles?|naming|names?|protection|layout|lists?)\\b)";
  var CHECK = "(?:re-?)?(?:check|verify|validate|inspect|review|compare|look\\s+(?:at|through|into))";
  var WORK = [
    ["audit", new RegExp("^(?:re-?)?audit\\s+(?:the|this|these|that|those|our|my|all|every|each|whether|knowledge|memory|for|it|them|[\\w.-]+/[\\w./-]+)(?=\\W|$)", "i")],
    ["audit", /^(?:run|do|start|perform|give\s+me|i\s+want|i\s+need|i(?:['’]d|\s+would)\s+like)\s+(?:an?|another)\s+(?:[\w-]+\s+){0,2}audit\b(?!\s+(?:logs?|trails?|reports?|results?|findings?|schedules?|polic(?:y|ies)|records?)\b)/i],
    ["draft", /^(?:add|delete|remove|retire|forget|remember|save|change|replace|update|edit|revise|drop|create)\s+(?:(?:this|that|it|these|those|a|an|the|my|our|new|to|knowledge\/|memory|rule|guidance|record)\b|.+\b(?:rule|record|guidance|memory|principle)s?\b(?!\s+for\b))/i],
    ["draft", /^(?:this|that|it|these|those)\s+(?:should|must|needs? to) be (?:removed|deleted|updated|changed|added|retired)\b/i],
    ["draft", /^(?:the |this |that |our )?.{0,100}\b(?:rule|record|guidance|memory|principle)s?\s+(?:should|must|needs? to) be (?:removed|deleted|updated|changed|added|retired)\b/i],
    ["draft", /^(?:improve|rewrite|revise|tighten|reword|shorten|simplify|merge|update|edit|fix|draft|polish|propose)\s+(?:the|this|these|that|those|our|my|an?|new|better|clearer)\s+(?:.*\s)?(?:drafts?|records?|guidance|rules?|documents?|docs?|wording|sections?|proposals?|principles?|runbooks?|text|change)\b/i],
    ["check", new RegExp("^" + CHECK + "\\s+(?:(?:" + DET + "|[\\w./-]+['’]s)\\s+){0,3}" + CODE, "i")],
    ["check", new RegExp("^" + CHECK + "\\s.*\\b(?:against|in|with|match(?:es)?)\\s+(?:" + DET + "\\s+){0,3}" + CODE, "i")],
    ["check", new RegExp("^" + CHECK + "\\s+(?:whether|if|that|how)\\s.*\\b" + CODE, "i")]
  ];
  var LEAD = /^(?:(?:ok(?:ay)?|now|then|next|also|and|so|please|thanks|hi|hey)\b[,!.]?\s+|(?:can|could|would|will)\s+you\s+|i(?:['’]d|\s+would)\s+like\s+you\s+to\s+|i\s+(?:want|need)\s+you\s+to\s+|go\s+ahead\s+and\s+)+/i;
  var POLITE = /\b(?:please|(?:can|could|would|will)\s+you)\b/i;
  var APART = /\b(?:independently|separately)\b/i;
  var APART_NOUN = /^(?:get|give\s+me|compare|ask\s+for|i\s+want|i\s+need)\s+(?:\w+\s+){0,2}independent\s+(?:answers?|opinions?|views?|comparisons?|findings?|takes?)\b/i;

  function escapeRe(s) { return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"); }
  // The agents a text names, longest names first, so "claude-company" is not also "claude".
  function namedAgents(text, names) {
    var rest = String(text), at = [];
    names.slice().sort(function (a, b) { return b.length - a.length; }).forEach(function (n) {
      var re = new RegExp("(^|[^\\w-])" + escapeRe(n) + "(?![\\w-])", "i"), m = re.exec(rest);
      if (!m) return;
      at.push([m.index, n]);
      rest = rest.replace(new RegExp(re.source, "gi"), function (x) { return x.replace(/[\w-]/g, " "); });
    });
    return at.sort(function (a, b) { return a[0] - b[0]; }).map(function (x) { return x[1]; });
  }

  // One sentence: {kind: "search"|"check"|"audit"|"draft", apart, to}. apart is a request for
  // independent answers, to the agents the sentence is addressed to ("Ask codex to …").
  function readSentence(raw, names) {
    var s = raw.trim(), lead = LEAD.exec(s), polite = POLITE.test(lead ? lead[0] : "") || /\bplease[.!?]*$/i.test(s);
    if (lead) s = s.slice(lead[0].length);
    var out = { kind: "search", apart: false, to: [] };
    if (/\?\s*$/.test(s) && !polite) return out;
    if (/^(?:请|帮我|请帮我)?(?:添加|增加|新增|记住|移除|删除|去掉|废弃|修改|更新|改成|改为|把.+(?:删除|改成|改为))/.test(s) && !/[?？]$/.test(s)) out.kind = "draft";
    // Only direct requests promote a Chinese question to a tool-using session.
    if (/^(?:请|帮我|请帮我)?(?:审计|审核)(?:一下)?(?:这些|这份|这条|当前|所有|全部|共享|选中|已选)?(?:记忆|知识库|记录|文档|指南)(?:[。，、！\s]|$)/.test(s)) out.kind = "audit";
    if (/^(?:请|帮我|请帮我)?(?:检查|核对|验证|审查)(?:一下)?(?:当前|最新|实际|本地)?(?:代码|源码|实现)(?:[。，、！\s]|$)/.test(s)) out.kind = "check";
    if (/^(?:请|帮我|请帮我)?(?:改进|完善|更新|重写|整理|起草)(?:一下)?(?:这些|这份|这条|当前|选中|已选)?(?:记录|文档|指南|草稿|规则|记忆)(?:[。，、！\s]|$)/.test(s)) out.kind = "draft";
    if (out.kind !== "search") return out;
    var asked = /^(?:ask|have|let|get)\s+(.{1,120}?)(?:,)?\s+(?:to\s+|(?=(?:each|both|what|why|how|when|which|who|where|whether|if|about|for|independently|separately|audit|check|verify|review|compare|answer)\b))/i.exec(s);
    if (asked) {
      var to = namedAgents(asked[1], names);
      if (to.length) { out.to = to; s = s.slice(asked[0].length).replace(/^(?:each|both)\s+(?:to\s+)?/i, ""); }
    }
    out.apart = out.to.length > 1 || APART_NOUN.test(s) ||
      /^(?:independently|separately)\s/i.test(s) || APART.test(s) && /^(?:compare|answer|check|review|audit|verify|ask|get|have|let|run)\b/i.test(s);
    s = s.replace(/^(?:independently|separately)\s+/i, "");
    for (var i = 0; i < WORK.length; i++) if (WORK[i][1].test(s)) { out.kind = WORK[i][0]; break; }
    return out;
  }

  // What a prompt asks for, from its own words only. Quoted and pasted text does not count, and
  // only its first and last sentences can ask for work: that is where a request stands, and a
  // command in the middle of a pasted text is not the user's.
  function intentOf(text, names) {
    names = names || [];
    var own = String(text || "").replace(/```[\s\S]*?(?:```|$)/g, " ").replace(/^\s*>.*$/gm, " ")
      .replace(/"[^"\n]*"|“[^”\n]*”|`[^`\n]*`/g, " … ");
    var parts = own.replace(/([.!?])\s+/g, "$1\n").split("\n").map(function (x) { return x.trim(); }).filter(Boolean);
    var out = { kind: "search", apart: false, to: [] };
    (parts.length > 1 ? [parts[0], parts[parts.length - 1]] : parts).forEach(function (p) {
      var r = readSentence(p, names);
      if (out.kind === "search") out.kind = r.kind;
      out.apart = out.apart || r.apart;
      if (!out.to.length) out.to = r.to;
    });
    if (out.apart) out.to = namedAgents(own, names);
    return out;
  }

  // Whether a prompt itself asks to use the previous answer.
  function wantsPrevious(text) {
    return String(text || "").replace(/([.!?])\s+/g, "$1\n").split("\n").some(function (s) {
      return /\b(?:(?:the|your|that|its|this)\s+(?:previous|last|earlier|prior)\s+(?:answer|reply|response)|answer\s+above)\b/i.test(s) &&
        !/\b(?:don['’]?t|do\s+not|ignor(?:e|ing)|without|never|forget|not)\b/i.test(s);
    });
  }

  function joined(list) {
    return list.length < 2 ? list.join("") : list.slice(0, -1).join(", ") + " and " + list[list.length - 1];
  }
  function count(n, one) { return n + " " + one + (n === 1 ? "" : "s"); }
  function baseName(p) { return String(p || "").replace(/\/+$/, "").split("/").pop(); }

  // What sending the prompt will do: {kind, targets, button, note, blocked}. The page shows note
  // before anything is sent. st: {text, agents, agent, repo, selected, shared, project}.
  //   search    one agent, read-only, with citations
  //   records   the matching records only, no agent: the chosen one cannot be limited to reading
  //   compare   the same read-only question to several agents, apart from each other
  //   work      an aoe session for a check of code or an audit
  function planFor(st) {
    var byName = {};
    st.agents.forEach(function (a) { byName[a.name] = a; });
    var names = st.agents.map(function (a) { return a.name; }), agent = byName[st.agent];
    var want = intentOf(st.text, names), plan = { kind: "search", want: want.kind, targets: [], button: "Search", note: "", blocked: "" };
    function block(why) { plan.blocked = why; plan.note = why; return plan; }
    var where = st.selected ? count(st.selected, "selected record") : "approved memory" + (st.repo ? " for " + st.repo : "");
    var shares = st.shared ? " Shares " + count(st.shared, "earlier answer") + " with it." : "";
    if (/^\/\s*new$/i.test(String(st.text || "").trim())) {
      return { kind: "reset", targets: [], button: "New chat", note: "Clear this conversation and selected records. Keep the agent, project and task." };
    }
    if (!String(st.text || "").trim()) { plan.note = "Ask a question or request an addition, update or deletion. Changes need your confirmation."; plan.kind = "empty"; return plan; }
    if (st.text.length > MAX_QUESTION) return block("Shorten the prompt to " + MAX_QUESTION + " characters.");
    if (!agent) return block("Choose an agent.");
    if (want.apart) {
      if (want.to.length < 2) return block("Name the agents to compare in the prompt. Here: " + joined(names) + ".");
      if (want.to.length > MAX_TARGETS) return block("Compare at most " + MAX_TARGETS + " agents at a time.");
    } else if (want.to.length && want.to[0] !== st.agent) {
      return block("The prompt is for " + want.to[0] + ", but " + st.agent + " is selected. Change one of them.");
    }
    plan.targets = want.apart ? want.to : [st.agent];

    if (want.kind === "draft" && !want.apart) {
      plan.kind = "draft";
      plan.button = "Draft";
      if (!agent.search) return block("Choose an agent that can read memory to draft the change here.");
      plan.note = "Draft with " + st.agent + ". Review the diff before confirming publication." + shares;
      return plan;
    }
    if (want.kind !== "search" && want.kind !== "draft") {
      plan.kind = "work";
      plan.button = plan.targets.length > 1 ? "Start " + plan.targets.length + " sessions" : "Start session";
      var cannot = plan.targets.filter(function (n) { return !byName[n].work; });
      if (cannot.length) return block(joined(cannot) + " can’t run a structured AoE session here.");
      if (want.kind === "check" && !st.project) return block("Choose the project whose code to check.");
      var loose = plan.targets.filter(function (n) { return byName[n].unattended; });
      plan.note = "Starts " + (plan.targets.length > 1 ? "separate AoE sessions with " : "an AoE session with ") + joined(plan.targets) +
        (st.project ? " in " + baseName(st.project) : " in an empty folder") + " to " +
        { check: "check the code", audit: "do the audit" }[want.kind] + ". It can use tools" +
        (loose.length ? ", and " + joined(loose) + " runs them without asking." : ", with permission prompts on.") +
        (want.apart ? " Earlier answers are not shared." : shares);
      return plan;
    }
    if (want.apart) {
      plan.kind = "compare";
      plan.button = "Compare";
      var out = plan.targets.filter(function (n) { return !byName[n].search; });
      if (out.length) return block(joined(out) + " can’t be limited to reading memory, so it can’t take part in a read-only comparison.");
      plan.note = "Asks " + joined(plan.targets) + " separately about " + where + ". None sees another’s answer.";
      return plan;
    }
    if (!agent.search) {
      plan.kind = "records";
      plan.button = "Find records";
      plan.targets = [];
      plan.note = "Finds matching records without asking an agent: " + st.agent + " can’t be limited to reading memory. Choose another agent for an answer.";
      return plan;
    }
    plan.note = "Search " + where + " with " + st.agent + "." + shares;
    return plan;
  }

  // The first message of a work session. The user's words come first and unchanged.
  function workPrompt(p) {
    var lines = [p.text.trim(), "", "---", "Sent from the desktop’s Memory view."];
    if (p.repo) lines.push("Project: " + p.repo);
    if (p.task) lines.push("Task: " + p.task);
    if (p.paths.length) lines.push("Approved records to use: " + p.paths.join(", "));
    lines.push("Read the applicable approved records in full with the ai-memory tools (memory_context, then memory_read), and check the current branch before relying on them. Cite record paths, files and lines.",
      "Keep findings and drafts in this session, marked as drafts. Do not change code, push or deploy unless I ask here. " +
      "Stage a memory change with memory_propose only after I agree to its text here. It then waits for human review; never approve or publish it.");
    return lines.join("\n");
  }

  // ---- records -----------------------------------------------------------------------------
  function projectOf(path) {
    var m = /^knowledge\/([^/]+)\/([^/]+)\/[^/]+\.md$/.exec(path);
    return m ? m[1] + "/" + m[2] : "";
  }
  function titleOf(path) {
    if (path.indexOf("knowledge/") !== 0) return path;
    var t = baseName(path).replace(/\.md$/, "").replace(/[-_]+/g, " ");
    return t.charAt(0).toUpperCase() + t.slice(1);
  }
  // Records by where they apply: every project, one project, schedules.
  function groupRecords(records, filter) {
    var words = String(filter || "").toLowerCase().split(/\s+/).filter(Boolean), by = {}, order = [];
    records.forEach(function (r) {
      var hay = (r.path + " " + titleOf(r.path)).toLowerCase();
      if (!words.every(function (w) { return hay.indexOf(w) >= 0; })) return;
      var g = r.path.indexOf("knowledge/global/") === 0 ? "All projects" : projectOf(r.path) || "Schedules";
      if (!by[g]) { by[g] = []; order.push(g); }
      by[g].push(r);
    });
    function rank(g) { return g === "All projects" ? 0 : g === "Schedules" ? 2 : 1; }
    order.sort(function (a, b) { return rank(a) - rank(b) || a.localeCompare(b); });
    return order.map(function (g) { return { title: g, records: by[g] }; });
  }
  // The https links in a record, each once.
  function sourcesOf(text) {
    var seen = {}, out = [];
    (String(text).match(/https:\/\/[^\s<>"'`)\]]+/g) || []).forEach(function (u) {
      u = u.replace(/[.,;:]+$/, "");
      if (!seen[u]) { seen[u] = true; out.push(u); }
    });
    return out;
  }
  // What the optional first line of a record limits it to.
  function audienceOf(text) {
    // \x3c, as this script stands inline in the page, where a comment's opening would break it.
    var m = /^\x3c!-- memory (\{.*\}) -->\s*(?:\n|$)/.exec(text), s;
    if (!m) return "";
    try { s = JSON.parse(m[1]); } catch (e) { return ""; }
    return [["repos", "projects"], ["tasks", "tasks"], ["jobs", "jobs"]].filter(function (k) { return Array.isArray(s[k[0]]) && s[k[0]].length; })
      .map(function (k) { return k[1] + " " + s[k[0]].join(", "); }).join(" · ");
  }

  // ---- text as elements --------------------------------------------------------------------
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
  function link(doc, href, text) {
    var a = el(doc, "a", null, text);
    a.href = href;
    a.target = "_blank";
    a.rel = "noopener noreferrer";
    return a;
  }

  var INLINE = /`([^`]+)`|\*\*([^*]+)\*\*|\[([^\]]+)\]\((https:\/\/[^\s)]+)\)|\[([^\]]+)\]\[([^\]]+)\]|\[(\d{1,2}(?:\s*,\s*\d{1,2})*)\]|(https:\/\/[^\s<>"'`)\]]+)/g;
  // Markdown's common parts as elements: headings, lists, code, bold, links and paragraphs. Text
  // is only ever set as text. o.links makes https links; without it (an agent's answer) an
  // address is shown in full as text. o.cite(n) gives the element for a citation [n].
  function renderText(doc, box, text, o) {
    o = o || {};
    var refs = {}, list = null, para = null, code = null;
    String(text).replace(/^\s*\[([^\]]+)\]:\s*(https:\/\/\S+)\s*$/gm, function (_, k, u) { refs[k.toLowerCase()] = u; });
    function words(parent, s) { if (s) parent.appendChild(doc.createTextNode(s)); }
    function anchor(parent, label, href) {
      if (o.links) parent.appendChild(link(doc, href, label));
      else words(parent, label === href ? href : label + " (" + href + ")");
    }
    function inline(parent, s) {
      var at = 0, m;
      INLINE.lastIndex = 0;
      while ((m = INLINE.exec(s))) {
        words(parent, s.slice(at, m.index));
        at = INLINE.lastIndex;
        if (m[1]) parent.appendChild(el(doc, "code", null, m[1]));
        else if (m[2]) parent.appendChild(el(doc, "strong", null, m[2]));
        else if (m[4]) anchor(parent, m[3], m[4]);
        else if (m[6]) { if (refs[m[6].toLowerCase()]) anchor(parent, m[5], refs[m[6].toLowerCase()]); else words(parent, m[0]); }
        else if (m[7]) {
          var made = o.cite ? m[7].split(",").map(function (n) { return o.cite(+n); }) : [];
          if (made.length && made.every(Boolean)) made.forEach(function (e) { parent.appendChild(e); });
          else words(parent, m[0]);
        } else {
          var u = m[8].replace(/[.,;:]+$/, "");
          anchor(parent, u, u);
          at -= m[8].length - u.length;
          INLINE.lastIndex = at;
        }
      }
      words(parent, s.slice(at));
    }
    String(text).replace(/\r\n?/g, "\n").split("\n").forEach(function (line) {
      if (code) {
        if (/^\s*```/.test(line)) code = null;
        else code.textContent += line + "\n";
        return;
      }
      var m;
      if (/^\s*```/.test(line)) { list = para = null; code = el(doc, "pre"); box.appendChild(code); return; }
      if (!line.trim()) { list = para = null; return; }
      if ((m = /^(#{1,6})\s+(.*)$/.exec(line))) {
        list = para = null;
        var h = el(doc, m[1].length < 2 ? "h3" : m[1].length < 3 ? "h4" : "h5");
        inline(h, m[2]);
        box.appendChild(h);
      } else if ((m = /^\s*(?:[-*]|(\d+)[.)])\s+(.*)$/.exec(line))) {
        var tag = m[1] ? "ol" : "ul";
        if (!list || list.localName !== tag) {
          list = el(doc, tag);
          if (m[1]) list.setAttribute("start", m[1]);
          box.appendChild(list);
        }
        para = el(doc, "li");
        inline(para, m[2]);
        list.appendChild(para);
      } else if (/^\s*\|/.test(line)) {
        if (!para || para.localName !== "pre") { list = null; para = el(doc, "pre"); box.appendChild(para); }
        para.textContent += line + "\n";
      } else {
        if (!para || para.localName === "pre") { list = null; para = el(doc, "p"); box.appendChild(para); } else words(para, " ");
        inline(para, line.trim());
      }
    });
    return box;
  }

  function ago(iso, now) {
    var t = Date.parse(iso), s = (now - t) / 1000;
    if (!(t > 0)) return "";
    return s < 90 ? "just now" : s < 5400 ? Math.round(s / 60) + " min ago" : s < 129600 ? Math.round(s / 3600) + " h ago" : Math.round(s / 86400) + " days ago";
  }

  // aoe's agents with what the server says of them. aoe's list decides who is offered; the server
  // decides who can answer a question. Without aoe, only questions work.
  function mergeAgents(aoe, server) {
    var by = {};
    (server || []).forEach(function (a) { if (a && a.name) by[a.name] = a; });
    if (!Array.isArray(aoe)) {
      return (server || []).filter(function (a) { return a && a.name; }).map(function (a) {
        return { name: a.name, search: !!a.search, reason: a.reason || "", work: false, unattended: !!a.unattended };
      });
    }
    return aoe.filter(function (a) { return a && typeof a.name === "string" && a.name && a.installed; }).map(function (a) {
      var s = by[a.name] || {};
      return { name: a.name, search: !!s.search, reason: s.reason || "", work: a.acp_capable === true && a.acp_allowed !== false,
        unattended: !!s.unattended || a.acp_always_yolo === true };
    });
  }
  // The local checkouts aoe knows, by path: its registered projects, then its sessions' own.
  function localProjects(projects, sessions) {
    var seen = {}, out = [];
    function take(p) {
      p = typeof p === "string" ? p.replace(/\/+$/, "") : "";
      if (p.charAt(0) === "/" && !seen[p]) { seen[p] = true; out.push(p); }
    }
    (Array.isArray(projects) ? projects : projects && projects.projects || []).forEach(function (p) { take(p && p.path); });
    (sessions && Array.isArray(sessions.sessions) ? sessions.sessions : []).forEach(function (s) {
      if (s && !s.scratch) take(s.main_repo_path != null ? s.main_repo_path : s.project_path);
    });
    return out.sort(function (a, b) { return baseName(a).localeCompare(baseName(b)) || a.localeCompare(b); });
  }
  // The one checkout named like a project; "" when none or several are.
  function checkoutFor(repo, projects) {
    var hits = projects.filter(function (p) { return repo && baseName(p).toLowerCase() === baseName(repo).toLowerCase(); });
    return hits.length === 1 ? hits[0] : "";
  }

  // A single exact hunk, including newlines and scope metadata. Never render
  // model-controlled Markdown, links or HTML inside a confirmation.
  function changeDiff(path, before, after) {
    var a = before.match(/[^\n]*\n|[^\n]+$/g) || [], b = after.match(/[^\n]*\n|[^\n]+$/g) || [];
    var start = 0, end = 0;
    while (start < a.length && a[start] === b[start]) start++;
    while (end < Math.min(a.length, b.length) - start && a[a.length - 1 - end] === b[b.length - 1 - end]) end++;
    function lines(prefix, values) {
      return values.map(function (line) {
        return prefix + line + (line.endsWith("\n") ? "" : "\n\\ No newline at end of file\n");
      }).join("");
    }
    var old = a.slice(start, a.length - end), next = b.slice(start, b.length - end);
    return "--- " + (before ? "a/" + path : "/dev/null") + "\n+++ " + (after ? "b/" + path : "/dev/null") + "\n" +
      "@@ -" + (start + (old.length ? 1 : 0)) + "," + old.length + " +" + (start + (next.length ? 1 : 0)) + "," + next.length + " @@\n" +
      lines("-", old) + lines("+", next);
  }

  // ---- the panel ---------------------------------------------------------------------------
  // createMemoryPanel shows the view in o.container. o.fetch is the window's fetch, o.store its
  // localStorage, o.now the clock, o.openSession(id) opens an aoe session in the dashboard,
  // o.touch() says whether this is a touch device, o.key() makes a new random key.
  function createMemoryPanel(o) {
    var doc = o.doc, box = o.container, v = null, gen = 0, ids = 0;
    var st = { records: null, all: [], agents: [], agent: "", repo: "", task: "", filter: "", selected: [], thread: [],
      projects: [], project: null, record: null, state: "", error: "", sync: "", view: "ask" };

    function get(url, init) {
      return new Promise(function (resolve) { resolve(o.fetch(url, Object.assign({ cache: "no-store", credentials: "same-origin" }, init || {}))); })
        .then(function (r) {
          if (r.status === 401) { if (o.signedOut) o.signedOut(); throw new Error("The sign-in has expired."); }
          return new Promise(function (resolve) { resolve(r.json()); }).then(function (j) { return j; }, function () { return null; }).then(function (j) {
            if (!r.ok || j && typeof j.error === "string") {
              var e = new Error(j && (j.message || j.error) || "The desktop answered HTTP " + r.status + ".");
              e.status = r.status;
              e.code = j && j.error;
              throw e;
            }
            if (j == null) throw new Error("The answer could not be read.");
            return j;
          });
        });
    }
    function post(url, body, signal) {
      var init = { method: "POST", headers: { "Content-Type": "application/json", "X-Desk-Request": "1" }, body: JSON.stringify(body) };
      if (signal) init.signal = signal;
      return get(url, init);
    }
    function said(e) { return e && e.message && e.name !== "TypeError" ? e.message : "The desktop could not be reached."; }

    function choice(cls, label, on) {
      var s = el(doc, "select", "msel " + cls);
      s.setAttribute("aria-label", label);
      s.addEventListener("change", function () { on(s.value); });
      return s;
    }
    function options(s, list, value) {
      s.replaceChildren();
      list.forEach(function (x) {
        var op = el(doc, "option", null, x[1]);
        op.value = x[0];
        op.setAttribute("value", x[0]);
        s.appendChild(op);
      });
      s.value = value;
    }

    function build() {
      v = {};
      var head = el(doc, "div", "mhdr");
      v.sync = el(doc, "span", "msync");
      v.tabs = el(doc, "div", "mtabs");
      v.tabs.setAttribute("role", "group");
      v.tabs.setAttribute("aria-label", "Memory pages");
      v.toAsk = button(doc, "btn", "Ask");
      v.toList = button(doc, "btn", "Records");
      v.toAsk.addEventListener("click", function () { show("ask"); });
      v.toList.addEventListener("click", function () { show("records"); });
      v.toHistory = button(doc, "btn", "History");
      v.toHistory.addEventListener("click", function () { show("history"); loadHistory(); });
      add(v.tabs, v.toAsk, v.toList, v.toHistory);
      var refresh = button(doc, "btn", "Refresh");
      refresh.title = "Read the records and agents again";
      refresh.addEventListener("click", reload);
      add(head, v.tabs, v.sync, refresh);

      var side = el(doc, "section", "mside");
      side.setAttribute("aria-label", "Approved records");
      v.repo = choice("mrepo", "Project", function (x) { scope(x, st.task); });
      v.task = choice("mtask", "Task", function (x) { scope(st.repo, x); });
      options(v.task, [["", "Any task"]].concat(TASKS.map(function (t) { return [t, t.charAt(0).toUpperCase() + t.slice(1)]; })), "");
      v.filter = el(doc, "input", "msel mfilter");
      v.filter.type = "search";
      v.filter.placeholder = "Filter records";
      v.filter.setAttribute("aria-label", "Filter records by name");
      v.filter.addEventListener("input", function () { st.filter = v.filter.value; renderList(); });
      v.note = el(doc, "p", "mnote");
      v.note.setAttribute("role", "status");
      v.list = el(doc, "div", "mlist");
      add(side, add(el(doc, "div", "mscope"), v.repo, v.task), v.filter, v.note, v.list);

      var main = el(doc, "section", "mmain");
      main.setAttribute("aria-label", "Questions and answers");
      v.record = el(doc, "article", "mrecord");
      v.record.setAttribute("tabindex", "-1");
      v.thread = el(doc, "div", "mthread");
      v.empty = el(doc, "div", "mempty");
      add(v.empty, el(doc, "p", null, "Ask about approved memory or describe a change."),
        el(doc, "p", "msub", "Ask to add, update or remove guidance here. Code checks and audits open an AoE session."));
      v.thread.appendChild(v.empty);
      v.live = el(doc, "p", "vh");
      v.live.setAttribute("role", "status");
      var form = el(doc, "form", "mask");
      v.chips = el(doc, "div", "mchips");
      v.text = el(doc, "textarea", "mtext");
      v.text.setAttribute("rows", "3");
      v.text.setAttribute("aria-label", "Prompt");
      v.text.setAttribute("aria-describedby", "memPlan");
      v.text.placeholder = "Search memory or describe a change";
      v.text.value = "";
      v.text.addEventListener("input", renderPlan);
      // Enter sends with a keyboard; on touch devices, and while an input method composes, it
      // stays a line break or the method's own key.
      v.text.addEventListener("keydown", function (e) {
        if (e.key !== "Enter" || e.shiftKey || e.isComposing || e.keyCode === 229 || o.touch && o.touch()) return;
        e.preventDefault();
        send();
      });
      v.agent = choice("magent", "Agent", function (x) { chooseAgent(x); });
      v.project = choice("mproject", "Project folder for the session", function (x) { st.project = x; renderPlan(); });
      v.send = button(doc, "btn prime", "Search");
      v.send.addEventListener("click", send);
      v.plan = el(doc, "p", "mplan");
      v.plan.id = "memPlan";
      form.addEventListener("submit", function (e) { e.preventDefault(); });
      add(form, v.chips, v.text, add(el(doc, "div", "mrow"), v.agent, v.project, v.send), v.plan,
        el(doc, "p", "mfoot", "Recent replies carry over in this scope. /new clears the chat. Only explicit confirmation queues a change."));
      add(main, v.record, v.thread, v.live, form);
      v.body = add(el(doc, "div", "mbody"), side, main);
      v.history = el(doc, "section", "mhistory");
      v.history.setAttribute("aria-label", "Approved changes and backup history");
      box.replaceChildren(head, v.body, v.history);
      // Escape leaves an open record first.
      box.addEventListener("keydown", function (e) {
        if (e.key !== "Escape" || st.view !== "record") return;
        e.preventDefault();
        e.stopPropagation();
        leaveRecord();
      });
    }

    // Which page shows: the thread, an open record, or on a phone the record list.
    function show(view) {
      st.view = view;
      v.body.setAttribute("data-view", view);
      v.body.hidden = view === "history";
      v.history.hidden = view !== "history";
      v.toHistory.setAttribute("aria-pressed", String(view === "history"));
      v.record.hidden = view !== "record";
      v.thread.hidden = view === "record";
      v.toAsk.setAttribute("aria-pressed", String(view === "ask"));
      v.toList.setAttribute("aria-pressed", String(view === "records" || view === "record"));
    }

    // The history comes from approved backup commits. Opening this page never
    // sends the current prompt, agent or conversation to the server.
    var historyGen = 0, historyFilter = "";
    function reload() {
      return st.view === "history" ? Promise.all([load(), loadHistory()]) : load();
    }
    function loadHistory() {
      var mine = ++historyGen;
      v.history.replaceChildren(el(doc, "p", "msub", "Loading backup history…"));
      return get(API + "/history").then(function (feed) {
        if (mine !== historyGen) return;
        var repo = /^[a-zA-Z0-9_.-]+\/[a-zA-Z0-9_.-]+$/.test(feed.repository || "") ? feed.repository : "";
        var heading = el(doc, "div", "mhistory-head");
        var filter = el(doc, "input", "msel");
        filter.type = "search";
        filter.placeholder = "Filter by record or commit";
        filter.setAttribute("aria-label", filter.placeholder);
        filter.value = historyFilter;
        add(heading, el(doc, "h3", null, "Approved changes"), filter);
        var list = el(doc, "div", "mhistory-list");
        v.history.replaceChildren(heading, el(doc, "p", "msub", "Latest 100 backups across all projects. Searches and drafts are excluded. Times are local."), list);
        function draw() {
          list.replaceChildren();
          historyFilter = filter.value;
          var term = filter.value.trim().toLowerCase();
          (feed.events || []).forEach(function (e) {
            if (!/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(e.commit)) return;
            var changes = e.changes.filter(function (c) {
              return e.commit.indexOf(term) >= 0 || c.path.toLowerCase().indexOf(term) >= 0;
            });
            if (!changes.length) return;
            var item = el(doc, "article", "mhistory-entry");
            var sync = el(doc, "div", "mhistory-sync");
            var hash = e.commit.slice(0, 9);
            var label = repo ? "Synced to GitHub" : "Synced to backup";
            var when = e.synced ? new Date(e.synced).toLocaleString() : "Push time unavailable";
            add(sync, el(doc, "strong", null, label), el(doc, "time", null, when),
              repo ? link(doc, "https://github.com/" + repo + "/commit/" + e.commit, hash) : el(doc, "code", null, hash));
            var details = el(doc, "details", "mhistory-changes");
            details.open = changes.length <= 5 || !!term;
            var summary = el(doc, "summary", null, count(changes.length, "record change") + " · " + new Date(e.created).toLocaleString());
            details.appendChild(summary);
            changes.forEach(function (c) {
              var row = el(doc, "div", "mhistory-row");
              var name = el(doc, "span", null, c.path);
              if (c.action !== "Removed" && st.all.some(function (x) { return x.path === c.path; })) {
                name = button(doc, "mcite", c.path);
                name.title = "Read the current approved record";
                name.addEventListener("click", function () { openRecord(c.path); });
              }
              add(row, el(doc, "span", "msub", c.action), name);
              details.appendChild(row);
            });
            list.appendChild(add(item, sync, details));
          });
          if (!list.firstChild) list.appendChild(el(doc, "p", "msub", term ? "No matching changes." : "No backed-up changes yet."));
        }
        filter.addEventListener("input", draw);
        draw();
      }).catch(function (e) {
        if (mine === historyGen) v.history.replaceChildren(el(doc, "p", "mwarn", said(e)));
      });
    }

    // ---- records and scope
    function load() {
      var mine = ++gen;
      st.state = st.records ? "ok" : "loading";
      renderList();
      var q = [];
      if (st.repo) q.push("repo=" + encodeURIComponent(st.repo));
      if (st.task) q.push("task=" + encodeURIComponent(st.task));
      var none = function () { return null; };
      var narrowed = get(API + (q.length ? "?" + q.join("&") : ""));
      return Promise.all([
        Promise.all([narrowed, q.length ? get(API) : narrowed]).then(function (r) {
          if (mine !== gen) return;
          var clean = function (j) { return (Array.isArray(j.records) ? j.records : []).filter(function (x) { return x && typeof x.path === "string"; }); };
          st.records = clean(r[0]);
          st.revision = r[0].revision;
          st.all = clean(r[1]);
          st.sync = r[0].last_sync || "";
          st.state = "ok";
          var kept = st.selected.filter(function (p) { return st.records.some(function (x) { return x.path === p; }); });
          st.error = kept.length < st.selected.length ? count(st.selected.length - kept.length, "selected record") + " left out: not in this project and task." : "";
          st.selected = kept;
          renderScope();
        }, function (e) {
          if (mine !== gen) return;
          st.state = "error";
          st.error = said(e);
          st.records = null;
        }).then(function () { if (mine === gen) { renderList(); renderChips(); renderPlan(); } }),
        Promise.all([get("/api/agents").catch(none), get(API + "/agents").catch(none)]).then(function (r) {
          if (mine !== gen) return;
          st.agents = mergeAgents(r[0], r[1] && r[1].agents);
          pickAgent();
          renderAgents();
          renderPlan();
        }),
        Promise.all([get("/api/projects").catch(none), get("/api/sessions?state=untrashed").catch(none)]).then(function (r) {
          if (mine !== gen) return;
          st.projects = localProjects(r[0], r[1]);
          renderPlan();
        })
      ]);
    }
    function scope(repo, task) {
      st.repo = repo;
      st.task = task;
      st.project = null; // follows the project again
      return load();
    }
    function renderScope() {
      var repos = [];
      st.all.forEach(function (r) { var p = projectOf(r.path); if (p && repos.indexOf(p) < 0) repos.push(p); });
      if (st.repo && repos.indexOf(st.repo) < 0) repos.push(st.repo);
      options(v.repo, [["", "All projects"]].concat(repos.sort().map(function (p) { return [p, p]; })), st.repo);
      v.task.value = st.task;
      var a = ago(st.sync, o.now());
      v.sync.textContent = a ? "Backed up " + a : "Backup not checked yet";
      v.sync.classList.toggle("warn", !a || o.now() - Date.parse(st.sync) > 15 * 60000);
    }
    function toggle(path, on) {
      st.selected = st.selected.filter(function (p) { return p !== path; });
      if (on && st.selected.length >= MAX_SELECTED) { st.error = "Select at most " + MAX_SELECTED + " records."; on = false; } else st.error = "";
      if (on) st.selected.push(path);
      renderList();
      renderChips();
      renderPlan();
    }
    function renderList() {
      if (!v) return;
      var text = st.state === "loading" ? "Reading approved records…" : st.error;
      var groups = st.records ? groupRecords(st.records, st.filter) : [];
      if (!text && st.records && !groups.length) text = st.filter ? "No record matches the filter." : "No approved records here.";
      if (v.note.textContent !== text) v.note.textContent = text;
      v.note.classList.toggle("bad", st.state === "error");
      var had = doc.activeElement && v.list.contains(doc.activeElement) ? doc.activeElement.getAttribute("data-key") : null;
      v.list.replaceChildren();
      groups.forEach(function (g) {
        var sec = el(doc, "div", "mgroup");
        sec.appendChild(el(doc, "h3", null, g.title));
        g.records.forEach(function (r) {
          var row = el(doc, "div", "mitem"), pick = el(doc, "input", "mpick"), open = button(doc, "mopen");
          pick.type = "checkbox";
          pick.checked = st.selected.indexOf(r.path) >= 0;
          pick.setAttribute("aria-label", "Ask only about " + titleOf(r.path));
          pick.title = "Ask only about the selected records";
          pick.setAttribute("data-key", "pick:" + r.path);
          pick.addEventListener("change", function () { toggle(r.path, pick.checked); });
          open.setAttribute("data-key", "open:" + r.path);
          add(open, el(doc, "b", null, titleOf(r.path)), el(doc, "small", null, r.path));
          open.addEventListener("click", function () { openRecord(r.path); });
          sec.appendChild(add(row, add(el(doc, "label", "mcheck"), pick), open));
        });
        v.list.appendChild(sec);
      });
      if (had) {
        var again = Array.prototype.filter.call(v.list.querySelectorAll("[data-key]"), function (x) { return x.getAttribute("data-key") === had; })[0];
        if (again) again.focus();
      }
    }

    // A whole record with where it applies, its sources and its exact text. A citation passes the
    // version the agent read, so a record that has changed since says so.
    function openRecord(path, version) {
      var from = st.view === "record" ? st.from : st.view;
      st.from = from;
      show("record");
      st.record = path;
      v.record.replaceChildren();
      var back = button(doc, "btn", "Back"), ask = button(doc, "btn", "Ask or edit in chat");
      back.addEventListener("click", leaveRecord);
      ask.addEventListener("click", function () { if (st.selected.indexOf(path) < 0) toggle(path, true); show("ask"); v.text.focus(); });
      var body = el(doc, "div", "mtextbody");
      add(v.record, add(el(doc, "div", "mrbar"), back, ask), el(doc, "h3", "mrtitle", titleOf(path)), el(doc, "p", "mpath", path), body);
      body.appendChild(el(doc, "p", "msub", "Reading the record…"));
      v.record.focus({ preventScroll: true });
      return get(API + "/record?path=" + encodeURIComponent(path)).then(function (r) {
        if (st.record !== path) return;
        body.replaceChildren();
        var audience = audienceOf(r.text), links = sourcesOf(r.text);
        body.appendChild(el(doc, "p", "msub", "Approved · version " + String(r.version).slice(0, 12) + (audience ? " · applies to " + audience : "")));
        if (version && version !== r.version) body.appendChild(el(doc, "p", "mwarn", "This record changed after the answer that cites it."));
        renderText(doc, body, audience ? r.text.slice(r.text.indexOf("\n") + 1) : r.text, { links: true });
        if (links.length) {
          var ul = el(doc, "ul", "mlinks");
          links.forEach(function (u) { ul.appendChild(add(el(doc, "li"), link(doc, u, u))); });
          add(body, el(doc, "h4", null, "Sources"), ul);
        }
        add(body, add(el(doc, "details"), el(doc, "summary", null, "Exact text"), el(doc, "pre", null, r.text)));
      }, function (e) {
        if (st.record !== path) return;
        body.replaceChildren(el(doc, "p", "mwarn", said(e)));
      });
    }
    function leaveRecord() {
      var path = st.record;
      st.record = null;
      show(st.from || "ask");
      if (st.view === "history") { v.toHistory.focus(); return; }
      var row = Array.prototype.filter.call(v.list.querySelectorAll("[data-key]"), function (x) { return x.getAttribute("data-key") === "open:" + path; })[0];
      if (row && row.getClientRects().length) row.focus(); else v.text.focus();
    }

    // ---- the agent, and what goes with the next prompt
    function pickAgent() {
      var has = function (n) { return st.agents.some(function (a) { return a.name === n; }); }, kept = "";
      if (has(st.agent)) return;
      try { kept = o.store && o.store.getItem(AGENT_KEY) || ""; } catch (e) {}
      var able = st.agents.filter(function (a) { return a.search; })[0];
      st.agent = has(kept) ? kept : able ? able.name : st.agents[0] ? st.agents[0].name : "";
    }
    // Only the choice changes: no request, and the prompt, records and thread stay.
    function chooseAgent(name) {
      st.agent = name;
      try { if (o.store) o.store.setItem(AGENT_KEY, name); } catch (e) {}
      renderPlan();
    }
    function renderAgents() {
      options(v.agent, st.agents.length ? st.agents.map(function (a) { return [a.name, a.name + (a.search ? "" : " (sessions only)")]; }) : [["", "No agents found"]], st.agent);
    }
    function scopeKey() { return JSON.stringify([st.repo, st.task, st.selected.slice().sort()]); }

    // Keep conversation data in this page only. Never send it to independent
    // reviewers, a tool-using work session, or a different record scope.
    function sharedNow() {
      var text = v.text.value, intent = intentOf(text, st.agents.map(function (a) { return a.name; }));
      if (intent.apart || intent.kind === "audit" || intent.kind === "check" ||
          /^(?:\/\s*new\s*$|(?:ignore|forget|without|don['’]?t use|do not use) (?:the )?(?:last|previous|earlier|prior) (?:answers?|responses?|context|conversation)|忽略(?:之前|上次|上一条))/i.test(text.trim())) return [];
      var key = scopeKey();
      return st.thread.filter(function (t) { return t.answer && !t.excluded && t.scope === key; })
        .slice(wantsPrevious(text) ? -1 : -MAX_SHARED);
    }
    function contextFor(turns) {
      var budget = MAX_SHARED_TEXT, result = [];
      function take(text) {
        var chars = "", used = 0;
        for (var ch of text) {
          var n = ch.codePointAt(0);
          var size = n < 128 ? 1 : n < 2048 ? 2 : n < 65536 ? 3 : 4;
          if (used + size > budget) break;
          chars += ch; used += size;
        }
        budget -= used;
        return chars;
      }
      turns.slice().reverse().forEach(function (t) {
        var agent = take(t.agent), question = take(t.question), answer = take(t.answer);
        if (answer) result.unshift({ agent: agent, question: question, answer: answer, paths: t.paths });
      });
      return result;
    }
    function includeTurn(t, include) {
      t.excluded = !include;
      t.shareBtn.textContent = include ? "Exclude from context" : "Include in context";
      renderPlan();
    }
    function newChat() {
      st.thread.forEach(function (t) { if (t.stop) t.stop(); });
      st.thread = [];
      st.selected = [];
      st.record = null;
      st.from = "";
      v.record.replaceChildren();
      v.thread.replaceChildren(v.empty);
      v.empty.hidden = false;
      v.live.textContent = "New conversation.";
      v.text.value = "";
      show("ask");
      renderList();
      renderPlan();
      v.text.focus();
    }
    function chip(text, label, drop) {
      var c = el(doc, "span", "mchip", text), x = button(doc, "mx", "×");
      x.setAttribute("aria-label", label);
      x.addEventListener("click", function () { drop(); v.text.focus(); });
      return add(c, x);
    }
    function renderChips() {
      var had = v.chips.contains(doc.activeElement);
      v.chips.replaceChildren();
      st.selected.forEach(function (p) {
        v.chips.appendChild(chip(titleOf(p), "Remove " + titleOf(p), function () { toggle(p, false); }));
      });
      sharedNow().forEach(function (t) {
        var name = "Answer " + t.id + " · " + t.agent;
        v.chips.appendChild(chip(name, "Exclude " + name, function () { includeTurn(t, false); }));
      });
      if (had) v.text.focus();
    }
    function planNow() {
      var project = st.project != null ? st.project : checkoutFor(st.repo, st.projects);
      return Object.assign(planFor({ text: v.text.value, agents: st.agents, agent: st.agent, repo: st.repo, selected: st.selected.length,
        shared: sharedNow().length, project: project }), { project: project });
    }
    function renderPlan() {
      if (!v) return;
      renderChips();
      var p = planNow(), work = p.kind === "work";
      if (v.plan.textContent !== p.note) v.plan.textContent = p.note;
      v.plan.classList.toggle("warn", !!p.blocked);
      v.plan.classList.toggle("work", work && !p.blocked);
      v.send.textContent = p.button;
      v.send.disabled = !!p.blocked || p.kind === "empty";
      v.project.hidden = !work;
      if (work) options(v.project, [["", "No project"]].concat(st.projects.map(function (x) { return [x, baseName(x) + " · " + x]; })), p.project);
    }

    // ---- sending
    function entry(agent, q, how) {
      var t = { id: ++ids, agent: agent, question: q, answer: "", scope: scopeKey() };
      t.el = el(doc, "article", "mentry");
      t.head = el(doc, "p", "mmeta", (agent ? agent + " · " : "") + how);
      t.body = el(doc, "div", "manswer");
      add(t.el, el(doc, "p", "mq", q), t.head, t.body);
      st.thread.push(t);
      v.empty.hidden = true;
      v.thread.appendChild(t.el);
      t.el.scrollIntoView({ block: "nearest" });
      return t;
    }
    function fail(t, text) {
      t.body.replaceChildren(el(doc, "p", "mwarn", text));
      v.live.textContent = text;
    }

    function send() {
      var p = planNow(), text = v.text.value.trim();
      if (p.blocked || p.kind === "empty") return Promise.resolve();
      if (p.kind === "reset") { newChat(); return Promise.resolve(); }
      var shared = contextFor(sharedNow());
      var sent = { text: text, repo: st.repo, task: st.task, paths: st.selected.slice(), shared: shared, draft: p.kind === "draft" };
      v.text.value = "";
      renderPlan();
      show("ask");
      if (p.kind === "records") return findRecords(sent);
      if (p.kind === "work") return Promise.all(p.targets.map(function (n) { return startWork(n, sent, p); }));
      return Promise.all(p.targets.map(function (n) { return search(n, sent, p.kind === "compare"); }));
    }

    function search(agent, s, apart) {
      var scoped = s.paths.length ? count(s.paths.length, "selected record") : s.repo || "all projects";
      var t = entry(agent, s.text, (s.draft ? "draft · " : "search · ") + scoped + (apart ? " · on its own" : "") +
        (s.shared.length ? " · shared " + count(s.shared.length, "earlier answer") : ""));
      var ctl = typeof AbortController === "function" ? new AbortController() : null, stopped = false;
      var stop = button(doc, "btn", "Stop");
      t.stop = function () { stopped = true; if (ctl) ctl.abort(); };
      stop.addEventListener("click", function () { t.stop(); fail(t, "Stopped. Nothing was answered."); });
      t.body.replaceChildren(add(el(doc, "div", "mwait"), el(doc, "span", null, "Reading approved records and asking " + agent + "…"), stop));
      var body = { agent: agent, question: s.text };
      if (!apart) body.conversation = true;
      if (s.draft) body.draft = true;
      if (apart && st.revision) body.revision = st.revision;
      if (s.repo) body.repo = s.repo;
      if (s.task) body.task = s.task;
      if (s.paths.length) body.paths = s.paths;
      if (s.shared.length) body.shared = s.shared;
      return post(API + "/ask", body, ctl ? ctl.signal : null).then(function (a) {
        if (stopped) return;
        if (a.agent !== agent) return fail(t, "The answer did not come from " + agent + ", so it is not shown.");
        t.stop = null;
        showAnswer(t, a);
      }, function (e) { if (!stopped) fail(t, said(e)); });
    }

    function showAnswer(t, a) {
      var sources = Array.isArray(a.sources) ? a.sources : [], byN = {};
      t.body.replaceChildren();
      if (!a.answer) {
        t.body.appendChild(el(doc, "p", null, "No approved record matches, so " + t.agent + " was not asked. Try another project or other words."));
        v.live.textContent = "No approved record matches.";
        return;
      }
      sources.forEach(function (s) { byN[s.n] = s; });
      t.answer = a.answer;
      t.paths = a.preview ? [a.preview.path] : sources.filter(function (x) { return x.cited; }).slice(0, 3).map(function (x) { return x.path; });
      if (a.model) t.head.textContent += " · " + a.model;
      renderText(doc, t.body, a.answer, { cite: function (n) {
        var s = byN[n];
        if (!s) return null;
        var c = button(doc, "mcite", "[" + n + "]");
        c.title = s.path;
        c.setAttribute("aria-label", "Source " + n + ", " + titleOf(s.path));
        c.addEventListener("click", function () { openRecord(s.path, s.version); });
        return c;
      } });
      if (a.preview) showDraft(t, a.preview);
      if (!a.preview && !sources.some(function (s) { return s.cited; })) t.body.appendChild(el(doc, "p", "mwarn", "This answer cites no record. Check it before relying on it."));
      if (a.unknown && a.unknown.length) t.body.appendChild(el(doc, "p", "mwarn", "No source has the number " + joined(a.unknown.map(String)) + "."));
      if (a.omitted && a.omitted.length) t.body.appendChild(el(doc, "p", "mwarn", "Too long to include: " + a.omitted.join(", ") + ". Select fewer records to ask about it."));
      var list = el(doc, "ul", "msources");
      sources.forEach(function (s) {
        var b = button(doc, "mopen");
        add(b, el(doc, "b", null, "[" + s.n + "] " + titleOf(s.path)), el(doc, "small", null, s.path + (s.cited ? "" : " · read, not cited")));
        b.addEventListener("click", function () { openRecord(s.path, s.version); });
        list.appendChild(add(el(doc, "li"), b));
      });
      t.shareBtn = button(doc, "btn mshare", "Exclude from context");
      t.shareBtn.addEventListener("click", function () { includeTurn(t, t.excluded); });
      if (sources.length) add(t.body, el(doc, "h4", null, "Records read"), list);
      t.body.appendChild(t.shareBtn);
      v.live.textContent = t.agent + " answered.";
      renderPlan();
    }

    // A model has no write tool. Only these two distinct user actions can open
    // a short-lived review and then send its exact edit to the sign-in proxy.
    function showDraft(t, draft) {
      var edit = { action: draft.action, path: draft.path, base: draft.base, text: draft.text };
      var verb = { add: "Add", update: "Update", remove: "Remove" }[edit.action];
      var box = el(doc, "section", "mdraft"), actions = el(doc, "div", "mdraft-actions");
      var note = el(doc, "p", "msub"), review = button(doc, "btn", "Review change");
      var cancel = button(doc, "btn", "Discard draft");
      t.answer += "\nUnpublished draft: " + JSON.stringify(edit);
      add(box, el(doc, "strong", null, verb + " · " + edit.path),
        el(doc, "pre", "mdiff", changeDiff(edit.path, draft.previous, edit.text)), note, actions);
      if (edit.action === "remove") note.textContent = "Deletes the entire record from shared memory and the current private backup. Git history remains.";
      t.body.appendChild(box);
      add(actions, review, cancel);
      var discarded = false;
      cancel.addEventListener("click", function () {
        discarded = true;
        t.excluded = true;
        t.answer = "";
        box.replaceChildren(el(doc, "p", "msub", "Draft discarded."));
        t.shareBtn.hidden = true;
        renderPlan();
      });
      function failed(e) {
        if (discarded) return;
        note.textContent = said(e);
        note.className = "mwarn";
        review.disabled = cancel.disabled = false;
        actions.replaceChildren(review, cancel);
      }
      review.addEventListener("click", function () {
        review.disabled = true;
        post("/memory-review/prepare", { edit: edit }).then(function (r) {
          if (discarded || st.thread.indexOf(t) < 0) return;
          if (!r.ticket || r.previous !== draft.previous) return failed(new Error("Source changed. Ask for a fresh draft."));
          note.className = "mwarn";
          note.textContent = edit.action === "remove"
            ? "Delete this entire record from shared memory and the current GitHub backup? Git history remains. Review expires in 10 minutes."
            : "Publish this exact change to shared memory and its private GitHub backup? Review expires in 10 minutes.";
          var confirm = button(doc, "btn prime", edit.action === "remove" ? "Confirm deletion" : "Confirm " + edit.action);
          actions.replaceChildren(confirm, cancel);
          confirm.addEventListener("click", function () {
            if (discarded || confirm.disabled || st.thread.indexOf(t) < 0) return;
            confirm.disabled = cancel.disabled = true;
            post("/memory-review/confirm", { edit: edit, ticket: r.ticket, confirm: true }).then(function (result) {
              if (!result.queued) return failed(new Error("Queue status unknown. Check History before retrying."));
              actions.replaceChildren();
              note.className = "msub";
              note.textContent = "Confirmed and queued for the next sync. Check History for publication. Review ID " + result.queued;
              t.answer += "\nConfirmed and queued. Publication has not been verified.";
            }, failed);
          });
          confirm.scrollIntoView({ block: "nearest" });
        }, failed);
      });
    }

    function findRecords(s) {
      var t = entry("", s.text, "matching records · no agent asked"), body = { query: s.text };
      if (s.repo) body.repo = s.repo;
      if (s.task) body.task = s.task;
      t.body.replaceChildren(el(doc, "p", "msub", "Searching approved records…"));
      return post(API + "/search", body).then(function (j) {
        var seen = {}, list = el(doc, "ul", "msources");
        (Array.isArray(j.passages) ? j.passages : []).forEach(function (p) {
          if (seen[p.path] || s.paths.length && s.paths.indexOf(p.path) < 0) return;
          seen[p.path] = true;
          var b = button(doc, "mopen");
          add(b, el(doc, "b", null, titleOf(p.path)), el(doc, "small", null, p.path), el(doc, "span", "mpassage", p.text));
          b.addEventListener("click", function () { openRecord(p.path); });
          list.appendChild(add(el(doc, "li"), b));
        });
        if (!list.firstChild) return fail(t, "No approved record matches.");
        t.body.replaceChildren(list);
        v.live.textContent = "Matching records found.";
      }, function (e) { fail(t, said(e)); });
    }

    // Starts the session through aoe's API with the browser's own sign-in. Repository hooks
    // that aoe has not approved make it refuse; approving them stays in the dashboard.
    function startWork(agent, s, p) {
      var t = entry(agent, s.text, "AoE session" + (p.project ? " · " + baseName(p.project) : ""));
      t.body.replaceChildren(el(doc, "p", "msub", "Starting the session…"));
      var short = s.text.replace(/\s+/g, " ");
      var body = { title: "Memory: " + (short.length > 60 ? short.slice(0, 59) + "…" : short), path: p.project || "", scratch: !p.project, tool: agent,
        view: "structured", yolo_mode: false, idempotency_key: o.key(), initial_prompt: workPrompt(s) };
      return get("/api/sessions", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }).then(function (j) {
        if (!j || typeof j.id !== "string") return fail(t, "AoE did not say which session it started. Look in its session list.");
        var b = button(doc, "btn", "Open session");
        b.addEventListener("click", function () { o.openSession(j.id); });
        t.body.replaceChildren(el(doc, "p", null, "Session started. Its answers and drafts stay there until you act on them."), b);
        v.live.textContent = "Session started with " + agent + ".";
      }, function (e) {
        fail(t, e.code === "hooks_need_trust" || e.code === "agent_hooks_not_approved" ?
          "AoE needs your approval of this project’s hooks first. Start a session there from the dashboard, then try again." :
          !e.status || e.status >= 500 ? "AoE did not confirm the session. Look in its session list before you send this again." :
          "AoE did not start the session: " + said(e));
      });
    }

    return {
      open: function () { if (!v) { build(); renderAgents(); show("ask"); renderPlan(); } return reload(); },
      // For the tests: what the panel holds, and the parts a test drives.
      state: st, send: send
    };
  }

  return { API: API, intentOf: intentOf, namedAgents: namedAgents, wantsPrevious: wantsPrevious, planFor: planFor, workPrompt: workPrompt,
    groupRecords: groupRecords, sourcesOf: sourcesOf, audienceOf: audienceOf, renderText: renderText, mergeAgents: mergeAgents,
    localProjects: localProjects, checkoutFor: checkoutFor, createMemoryPanel: createMemoryPanel };
});
