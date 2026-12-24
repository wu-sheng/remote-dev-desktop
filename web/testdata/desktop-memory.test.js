// Tests of the desktop's Memory view (../desktop-memory.js): what a prompt asks for, what the
// page says sending will do, that changing the agent sends nothing, that earlier answers are
// bounded by scope, whole records and citations, and how work becomes an aoe session.
// Everything runs on fixtures and a fake DOM: nothing is fetched, no agent runs.
// Run: node --test web/testdata/*.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const M = require("../desktop-memory.js");
const { Window, makeEvent, tick } = require("./fakedom.js");

const NAMES = ["claude", "claude-company", "codex", "kiro-opus"];

// ---- what a prompt asks for -------------------------------------------------------------------

test("ordinary and ambiguous prompts are a search", () => {
  for (const p of [
    "What is our retry rule?",
    "retry rules",
    "What did the last audit find?",
    "Audit log retention?",
    "audit log retention",
    "Audit findings for the API",
    "Should we audit the records?",
    "Is it time to audit the records?",
    "do we audit the records every week?",
    "How do I check the code?",
    "Review guidance for tests",
    "Check the code review guidance",
    "Check the branch naming rules",
    "Compare the retry rules in org/api and org/client",
    "Compare the independent review rules",
    "merge policy",
    "Update policy for schedules",
    "Improve test coverage rules",
    "Explain how to audit the records",
    "Tell me what an audit covers",
    "Give me the audit results",
    "Summarize the guidance on drafts",
    "Write a summary of the rules",
    "Don't audit the records",
    "Never check the code",
    "Answer without checking the code",
    "What does \"Audit the records\" mean",
    "\"Check the code\"",
    "> Audit the records\nWhat is this about?",
    "```\nAudit the records\n```\nwhat does this do",
    "An agent sent this. Audit the records. What should I tell it?",
    "And the exceptions?",
    "go on",
    "yes",
    "",
    "重试规则是什么",
  ]) assert.deepEqual([p, M.intentOf(p, NAMES).kind, M.intentOf(p, NAMES).apart], [p, "search", false]);
});

test("explicit prompts ask for work", () => {
  for (const [p, kind] of [
    ["Audit the approved records for the API", "audit"],
    ["Please audit knowledge/global/retries.md", "audit"],
    ["Can you audit these records?", "audit"],
    ["Run a full audit of the review rules", "audit"],
    ["I'd like an audit of the merge guidance", "audit"],
    ["Check the code", "check"],
    ["Check the retry rule against the current code", "check"],
    ["Could you verify whether the queue rule still matches the implementation?", "check"],
    ["Review the current branch", "check"],
    ["The retry rule looks stale. Check it against the code.", "check"],
    ["Now improve the wording of this record", "draft"],
    ["Rewrite this rule to be shorter", "draft"],
    ["Draft a new rule for retries", "draft"],
    ["Propose a change to the merge guidance", "draft"],
  ]) assert.deepEqual([p, M.intentOf(p, NAMES).kind], [p, kind]);
});

test("independent answers need an explicit request and named agents", () => {
  for (const [p, kind, to] of [
    ["Independently compare what claude and claude-company say about retries", "search", ["claude", "claude-company"]],
    ["Ask claude and claude-company what the retry rule is", "search", ["claude", "claude-company"]],
    ["Get independent answers from claude and codex on retries", "search", ["claude", "codex"]],
    ["Ask claude and codex to audit the records", "audit", ["claude", "codex"]],
    ["Get independent opinions on the retry rule", "search", []],
  ]) {
    const got = M.intentOf(p, NAMES);
    assert.deepEqual([p, got.kind, got.apart, got.to], [p, kind, true, to]);
  }
  assert.deepEqual(M.namedAgents("claude-company, then codex", NAMES), ["claude-company", "codex"], "not claude as well");
  assert.deepEqual(M.intentOf("Did claude and codex review rules change?", NAMES).apart, false);
});

test("a reference to just the last answer narrows the context", () => {
  for (const p of ["Use the previous answer and shorten it", "Is your last answer still right?", "Expand on the answer above"]) assert.equal(M.wantsPrevious(p), true, p);
  for (const p of ["And the exceptions?", "What was the previous rule?", "Ignore the previous answer", "Answer without the last answer", ""]) assert.equal(M.wantsPrevious(p), false, p);
});

const AGENTS = [
  { name: "claude", search: true, work: true, unattended: false },
  { name: "claude-company", search: true, work: true, unattended: false },
  { name: "codex", search: false, work: true, unattended: false },
  { name: "kiro-opus", search: false, work: true, unattended: true },
  { name: "terminal-only", search: false, work: false, unattended: false },
];
const plan = (text, o) => M.planFor(Object.assign({ text, agents: AGENTS, agent: "claude", repo: "", selected: 0, shared: 0, project: "" }, o));

test("the plan names what will happen before it does", () => {
  let p = plan("What is the retry rule?", { repo: "org/api", shared: 1 });
  assert.deepEqual([p.kind, p.targets, p.button], ["search", ["claude"], "Search"]);
  assert.equal(p.note, "Search approved memory for org/api with claude. Shares 1 earlier answer with it.");
  p = plan("Check the retry rule against the code", { project: "/w/api" });
  assert.deepEqual([p.kind, p.targets, p.button, p.blocked], ["work", ["claude"], "Start session", ""]);
  assert.match(p.note, /AoE session with claude in api to check the code\. It can use tools, with permission prompts on\./);
  assert.match(plan("Audit the records", { agent: "kiro-opus" }).note, /kiro-opus runs them without asking/);
  assert.match(plan("Check the code").blocked, /Choose the project/);
  assert.match(plan("Audit the records", { agent: "terminal-only" }).blocked, /can’t run a structured/);
  assert.equal(plan("  ").kind, "empty");
  assert.match(plan("x", { agent: "gone" }).blocked, /Choose an agent/);
  assert.match(plan("x".repeat(4001)).blocked, /Shorten/);
});

test("no other agent takes a prompt", () => {
  let p = plan("What is the retry rule?", { agent: "codex" });
  assert.deepEqual([p.kind, p.targets, p.button], ["records", [], "Find records"]);
  assert.match(p.note, /without asking an agent: codex can’t be limited/);
  assert.match(plan("Ask codex what the retry rule is").blocked, /for codex, but claude is selected/);
  assert.match(plan("Get independent answers on retries").blocked, /Name the agents/);
  assert.match(plan("Ask claude and codex what the retry rule is").blocked, /codex can’t be limited/);
  p = plan("Ask claude and claude-company what the retry rule is", { shared: 1 });
  assert.deepEqual([p.kind, p.targets, p.button], ["compare", ["claude", "claude-company"], "Compare"]);
  assert.match(p.note, /None sees another’s answer/);
  assert.match(plan("Ask claude, claude-company, codex and kiro-opus to audit the records").blocked, /at most 3/);
});

test("agents come from aoe, and their limits from the server", () => {
  const server = [{ name: "claude", search: true }, { name: "codex", search: false, reason: "r" }, { name: "kiro-opus", unattended: true }];
  assert.deepEqual(M.mergeAgents([
    { name: "claude", installed: true, acp_capable: true, acp_allowed: true }, { name: "gemini", installed: false },
    { name: "codex", installed: true, acp_capable: true, acp_allowed: false }, { name: "kiro-opus", installed: true, acp_capable: true, acp_allowed: true },
    { name: "newcomer", installed: true, acp_capable: true, acp_allowed: true, acp_always_yolo: true },
  ], server).map((a) => [a.name, a.search, a.work, a.unattended]),
  [["claude", true, true, false], ["codex", false, false, false], ["kiro-opus", false, true, true], ["newcomer", false, true, true]]);
  assert.deepEqual(M.mergeAgents(null, server).map((a) => [a.name, a.search, a.work]), [["claude", true, false], ["codex", false, false], ["kiro-opus", false, false]]);
});

test("a project folder is chosen only when there is no doubt", () => {
  const dirs = M.localProjects([{ name: "api", path: "/w/api/" }, { path: 3 }], { sessions: [{ project_path: "/w/api" }, { main_repo_path: "/x/client", project_path: "/x/.wt/a" }, { project_path: "/tmp/s", scratch: true }] });
  assert.deepEqual(dirs, ["/w/api", "/x/client"]);
  assert.equal(M.checkoutFor("org/API", dirs), "/w/api");
  assert.equal(M.checkoutFor("org/none", dirs), "");
  assert.equal(M.checkoutFor("", dirs), "");
  assert.equal(M.checkoutFor("org/api", dirs.concat("/fork/api")), "");
});

// ---- text ---------------------------------------------------------------------------------------

test("text is never read as HTML, and answers get no links", () => {
  const doc = new Window({ path: "/desktop" }).document;
  const text = "# Title\n<img src=x onerror=alert(1)> **bold** `a<b`\n\n- one [PR 1](https://example.com/1)\n- two [1][s1]\n\n```\n<script>\n```\n| a | b |\n[s1]: https://example.com/s1\nSee https://example.com/z. [2] [7] [x](javascript:alert(1))";
  const rec = M.renderText(doc, doc.createElement("div"), text, { links: true });
  assert.equal(rec.querySelectorAll("img").length + rec.querySelectorAll("script").length, 0);
  assert.deepEqual(rec.querySelectorAll("a").map((a) => [a.textContent, a.href, a.rel]), [
    ["PR 1", "https://example.com/1", "noopener noreferrer"], ["1", "https://example.com/s1", "noopener noreferrer"],
    ["https://example.com/s1", "https://example.com/s1", "noopener noreferrer"], ["https://example.com/z", "https://example.com/z", "noopener noreferrer"]]);
  assert.match(rec.textContent, /<img src=x onerror=alert\(1\)>/);
  assert.match(rec.textContent, /\[x\]\(javascript:alert\(1\)\)/);
  assert.equal(rec.querySelector("pre").textContent, "<script>\n");
  const cite = (n) => { if (n > 2) return null; const b = doc.createElement("button"); b.textContent = "#" + n; return b; };
  const ans = M.renderText(doc, doc.createElement("div"), text, { cite });
  assert.equal(ans.querySelectorAll("a").length, 0);
  assert.match(ans.textContent, /PR 1 \(https:\/\/example\.com\/1\)/, "an address an agent wrote is shown in full");
  assert.deepEqual(ans.querySelectorAll("button").map((b) => b.textContent), ["#2"]);
  assert.match(ans.textContent, /\[7\]/);
});

test("records are grouped by where they apply", () => {
  const r = ["sw-gha-watcher/RUNBOOK.md", "knowledge/org/b/x.md", "knowledge/global/review-principles.md", "knowledge/org/a/architecture.md", "repositories.csv"].map((path) => ({ path }));
  assert.deepEqual(M.groupRecords(r, "").map((g) => [g.title, g.records.length]), [["All projects", 1], ["org/a", 1], ["org/b", 1], ["Schedules", 2]]);
  assert.deepEqual(M.groupRecords(r, "Review prin").map((g) => g.title), ["All projects"]);
  assert.equal(M.audienceOf('<!-- memory {"repos":["o/a","o/b"],"tasks":["review"]} -->\n# T'), "projects o/a, o/b · tasks review");
  assert.equal(M.audienceOf("# T"), "");
  assert.deepEqual(M.sourcesOf("a https://x.test/1. [b](https://x.test/2) https://x.test/1 http://no"), ["https://x.test/1", "https://x.test/2"]);
});

// ---- the panel ----------------------------------------------------------------------------------

const RECORDS = [{ path: "knowledge/global/retries.md", version: "v1" }, { path: "knowledge/org/api/architecture.md", version: "v2" }];

// The panel in a fake page. Reads are answered from fixtures; what sends something is kept in
// t.sent and waits for the test.
async function setup(o) {
  o = o || {};
  const win = new Window({ path: "/desktop" }), doc = win.document, box = doc.createElement("div");
  doc.body.appendChild(box);
  const t = { win, doc, box, reads: [], sent: [], opened: [], signedOut: 0, stored: Object.assign({}, o.stored) };
  const reply = (status, body) => ({ status, ok: status < 300, json: () => body === undefined ? Promise.reject(new Error("no body")) : Promise.resolve(body) });
  const fixtures = Object.assign({
    "/desk-api/memory": { records: RECORDS, last_sync: "2026-12-24T12:00:00Z" },
    "/desk-api/memory/agents": { agents: [{ name: "claude", search: true }, { name: "claude-company", search: true }, { name: "codex", search: false }] },
    "/api/agents": ["claude", "claude-company", "codex"].map((name) => ({ name, installed: true, acp_capable: true, acp_allowed: true })),
    "/api/projects": [{ name: "api", path: "/w/api" }],
    "/api/sessions?state=untrashed": { sessions: [] },
    "/desk-api/memory?repo=org%2Fapi": { records: [RECORDS[1]], last_sync: "2026-12-24T12:00:00Z" },
    "/desk-api/memory/record?path=knowledge%2Fglobal%2Fretries.md": { path: RECORDS[0].path, version: "v1", text: '<!-- memory {"tasks":["review"]} -->\n# Retries\nSee [PR](https://x.test/1).\n' },
  }, o.fixtures);
  t.panel = M.createMemoryPanel({
    doc, container: box, now: () => Date.parse("2026-12-24T12:03:00Z"), key: () => "key-" + (t.sent.length + 1), touch: () => !!o.touch,
    store: { getItem: (k) => t.stored[k] || null, setItem: (k, x) => { t.stored[k] = x; } },
    fetch: (url, init) => {
      if (init.method === "POST") return new Promise((resolve, reject) => {
        if (init.signal) init.signal.addEventListener("abort", () => reject(new Error("aborted")));
        t.sent.push({ url, init, body: JSON.parse(init.body), answer: async (status, body) => { resolve(reply(status, body)); await tick(8); }, drop: async () => { reject(new TypeError("Failed to fetch")); await tick(8); } });
      });
      t.reads.push(url);
      const f = fixtures[url];
      return Promise.resolve(f === undefined ? reply(404, { error: "none" }) : typeof f === "number" ? reply(f, { error: "The shared memory service is not running." }) : reply(200, f));
    },
    signedOut: () => { t.signedOut++; }, openSession: (id) => t.opened.push(id),
  });
  t.q = (s) => box.querySelector(s);
  t.qa = (s) => box.querySelectorAll(s);
  t.type = (text) => { t.q(".mtext").value = text; t.q(".mtext").dispatchEvent(makeEvent("input")); };
  t.pick = async (sel, value) => { t.q(sel).value = value; t.q(sel).dispatchEvent(makeEvent("change")); await tick(10); };
  t.press = async (label, root) => {
    const b = (root || box).querySelectorAll("button").filter((x) => x.textContent === label);
    assert.ok(b.length, "a button " + label);
    b[b.length - 1].click();
    await tick(10);
  };
  t.send = async (text) => { t.type(text); await t.press(t.q(".prime").textContent); };
  t.last = () => t.qa(".mentry").slice(-1)[0];
  await t.panel.open();
  await tick(10);
  return t;
}
const ANSWER = { agent: "claude", model: "m", answer: "Only idempotent calls [1].", shared: 0, revision: "r",
  sources: [{ n: 1, path: RECORDS[0].path, version: "v1", cited: true }, { n: 2, path: RECORDS[1].path, version: "v2", cited: false }] };

test("opening reads and sends nothing", async () => {
  const t = await setup();
  assert.equal(t.sent.length, 0);
  assert.deepEqual(t.qa(".mgroup h3").map((h) => h.textContent), ["All projects", "org/api"]);
  assert.equal(t.q(".msync").textContent, "Backed up 3 min ago");
  assert.deepEqual(t.qa(".magent option").map((x) => x.textContent), ["claude", "claude-company", "codex (sessions only)"]);
  assert.equal(t.q(".prime").disabled, true);
  assert.equal(t.q(".mproject").hidden, true);
});

test("a question goes to the server's read-only search with its scope", async () => {
  const t = await setup();
  await t.pick(".mrepo", "org/api");
  await t.send("What is the rule?");
  assert.equal(t.sent.length, 1);
  assert.equal(t.sent[0].url, "/desk-api/memory/ask");
  assert.equal(t.sent[0].init.headers["X-Desk-Request"], "1");
  assert.deepEqual(t.sent[0].body, { conversation: true, agent: "claude", question: "What is the rule?", repo: "org/api" });
  await t.sent[0].answer(200, ANSWER);
  assert.match(t.last().textContent, /claude · search · org\/api · m/);
  assert.deepEqual(t.last().querySelectorAll(".msources small").map((x) => x.textContent), [RECORDS[0].path, RECORDS[1].path + " · read, not cited"]);
  t.last().querySelector(".mcite").click();
  await tick(10);
  assert.equal(t.q(".mbody").getAttribute("data-view"), "record");
  assert.match(t.q(".mrecord").textContent, /applies to tasks review/);
  assert.equal(t.q(".mrecord pre").textContent.slice(0, 11), "<!-- memory", "the exact text is there in full");
  assert.deepEqual(t.qa(".mlinks a").map((a) => a.href), ["https://x.test/1"]);
  await t.press("Back");
  assert.equal(t.q(".mthread").hidden, false);
});

test("a question after an audit is a search again", async () => {
  const t = await setup();
  await t.send("Audit the approved records");
  assert.equal(t.sent[0].url, "/api/sessions");
  await t.sent[0].answer(201, { id: "s1" });
  for (const q of ["What did it find?", "And the retry rule", "audit scope"]) {
    await t.send(q);
    const s = t.sent[t.sent.length - 1];
    assert.equal(s.url, "/desk-api/memory/ask", q);
    assert.equal(s.body.question, q);
    assert.ok((s.body.shared || []).every(turn => turn.answer === ANSWER.answer), "only answers from this chat");
    await s.answer(200, ANSWER);
  }
});

test("switching the agent sends nothing and keeps the page", async () => {
  const t = await setup();
  await t.send("First question");
  await t.sent[0].answer(200, ANSWER);
  t.qa(".mpick")[0].checked = true;
  t.qa(".mpick")[0].dispatchEvent(makeEvent("change"));
  t.type("Half-written follow-up");
  const reads = t.reads.length, thread = t.q(".mthread").textContent;
  for (const name of ["claude-company", "codex", "claude-company"]) await t.pick(".magent", name);
  assert.deepEqual([t.sent.length, t.reads.length], [1, reads], "no request of any kind");
  assert.equal(t.q(".mtext").value, "Half-written follow-up");
  assert.equal(t.q(".mthread").textContent, thread);
  assert.deepEqual(t.panel.state.selected, [RECORDS[0].path]);
  assert.equal(t.stored["desk.memoryAgent"], "claude-company");
  // Changing the record selection prevents automatic reuse of the broader answer.
  await t.press("Search");
  assert.deepEqual(t.sent[1].body, { conversation: true, agent: "claude-company", question: "Half-written follow-up", paths: [RECORDS[0].path] });
});

test("context follows the conversation automatically and can be narrowed", async () => {
  const t = await setup();
  await t.send("First question");
  await t.sent[0].answer(200, ANSWER);
  await t.pick(".magent", "claude-company");
  t.type("Second question");
  assert.match(t.q(".mplan").textContent, /with claude-company\. Shares 1 earlier answer with it\./);
  assert.match(t.q(".mchips").textContent, /Answer 1 · claude/);
  await t.press("Search");
  assert.deepEqual(t.sent[1].body.shared, [{ agent: "claude", question: "First question", answer: ANSWER.answer, paths: [RECORDS[0].path] }]);
  await t.sent[1].answer(200, Object.assign({}, ANSWER, { agent: "claude-company", answer: "Second [1]." }));
  await t.send("Third question");
  assert.equal(t.sent[2].body.shared.length, 2);
  await t.sent[2].drop();
  t.type("Shorten the previous answer");
  assert.match(t.q(".mplan").textContent, /Shares 1 earlier answer/);
  await t.press("Search");
  assert.deepEqual(t.sent[3].body.shared, [{ agent: "claude-company", question: "Second question", answer: "Second [1].", paths: [RECORDS[0].path] }]);
});

test("independent answers are asked for apart, and never share", async () => {
  const t = await setup();
  await t.send("First question");
  await t.sent[0].answer(200, ANSWER);
  await t.send("Ask claude and claude-company what the retry rule is");
  assert.deepEqual(t.sent.slice(1).map((s) => [s.url, s.body.agent, "shared" in s.body]),
    [["/desk-api/memory/ask", "claude", false], ["/desk-api/memory/ask", "claude-company", false]]);
  await t.sent[2].answer(200, ANSWER);
  assert.match(t.last().textContent, /did not come from claude-company/, "an answer of another agent is not shown as this one's");
});

test("an agent that cannot be limited is not asked, and no other takes over", async () => {
  const t = await setup({ stored: { "desk.memoryAgent": "codex" } });
  assert.equal(t.panel.state.agent, "codex");
  await t.send("What is the rule?");
  assert.deepEqual(t.sent.map((s) => s.url), ["/desk-api/memory/search"]);
  assert.deepEqual(t.sent[0].body, { query: "What is the rule?" });
  await t.sent[0].answer(200, { passages: [{ path: RECORDS[0].path, text: "passage" }, { path: RECORDS[0].path, text: "again" }] });
  assert.match(t.last().textContent, /no agent asked/);
  assert.equal(t.last().querySelectorAll(".msources li").length, 1);
});

test("explicit work starts an aoe session with permission prompts on", async () => {
  const t = await setup();
  await t.pick(".mrepo", "org/api");
  t.type("Check the retry rule against the code");
  assert.equal(t.q(".prime").textContent, "Start session");
  assert.equal(t.q(".mproject").hidden, false);
  assert.equal(t.q(".mproject").value, "/w/api");
  await t.press("Start session");
  const s = t.sent[0];
  assert.equal(s.url, "/api/sessions");
  assert.deepEqual([s.body.tool, s.body.path, s.body.scratch, s.body.view, s.body.yolo_mode, s.body.idempotency_key], ["claude", "/w/api", false, "structured", false, "key-1"]);
  assert.equal("trust_hooks" in s.body, false, "hooks are approved in the dashboard only");
  assert.match(s.body.initial_prompt, /^Check the retry rule against the code\n/);
  assert.match(s.body.initial_prompt, /memory_propose only after I agree/);
  assert.match(s.body.initial_prompt, /Project: org\/api/);
  await s.answer(201, { id: "s1" });
  await t.press("Open session");
  assert.deepEqual(t.opened, ["s1"]);
  assert.equal(t.sent.length, 1);
});

test("a session that was not confirmed is never sent again by itself", async () => {
  for (const [how, want] of [
    [(s) => s.drop(), /did not confirm the session\. Look in its session list/],
    [(s) => s.answer(504, undefined), /did not confirm the session/],
    [(s) => s.answer(409, { error: "hooks_need_trust", message: "x" }), /approval of this project’s hooks/],
    [(s) => s.answer(400, { error: "validation_failed", message: "No such tool" }), /did not start the session: No such tool/],
  ]) {
    const t = await setup();
    await t.send("Audit the approved records");
    assert.deepEqual([t.sent[0].body.scratch, t.sent[0].body.path], [true, ""]);
    await how(t.sent[0]);
    assert.match(t.last().textContent, want);
    assert.equal(t.sent.length, 1);
  }
});

test("doubtful answers say so", async () => {
  const t = await setup();
  await t.send("q");
  await t.sent[0].answer(200, Object.assign({}, ANSWER, { answer: "Trust me [9].", unknown: [9], omitted: ["knowledge/global/big.md"], sources: [Object.assign({}, ANSWER.sources[0], { cited: false })] }));
  assert.match(t.last().textContent, /cites no record.*No source has the number 9\..*Too long to include: knowledge\/global\/big\.md/s);
  await t.send("q2");
  await t.sent[1].answer(200, { agent: "claude", answer: "", sources: [] });
  assert.match(t.last().textContent, /No approved record matches, so claude was not asked/);
  await t.send("q3");
  await t.sent[2].answer(200, { error: "The agent failed: Please run /login" });
  assert.match(t.last().textContent, /Please run \/login/);
  await t.send("q4");
  await t.press("Stop");
  assert.equal(t.sent[3].init.signal.aborted, true);
  assert.match(t.last().textContent, /Stopped\. Nothing was answered/);
});

test("Enter sends with a keyboard, not while composing or on touch", async () => {
  const key = (t, init) => { t.type("What is the rule?"); t.q(".mtext").dispatchEvent(makeEvent("keydown", Object.assign({ key: "Enter" }, init))); };
  let t = await setup();
  key(t, { shiftKey: true });
  key(t, { isComposing: true });
  key(t, { keyCode: 229 });
  assert.equal(t.sent.length, 0);
  key(t, {});
  assert.equal(t.sent.length, 1);
  t = await setup({ touch: true });
  key(t, {});
  assert.equal(t.sent.length, 0);
});

test("a narrower scope says which selected records it leaves out", async () => {
  const t = await setup();
  t.qa(".mpick")[0].checked = true;
  t.qa(".mpick")[0].dispatchEvent(makeEvent("change"));
  await t.pick(".mrepo", "org/api");
  assert.equal(t.q(".mnote").textContent, "1 selected record left out: not in this project and task.");
  assert.deepEqual(t.panel.state.selected, []);
  assert.deepEqual(t.qa(".mrepo option").map((x) => x.textContent), ["All projects", "org/api"]);
});

test("a missing service and an expired sign-in are shown", async () => {
  let t = await setup({ fixtures: { "/desk-api/memory": 503 } });
  assert.equal(t.q(".mnote").textContent, "The shared memory service is not running.");
  t = await setup({ fixtures: { "/desk-api/memory": 401 } });
  assert.ok(t.signedOut >= 1);
  t = await setup({ fixtures: { "/api/agents": 502, "/api/projects": 502, "/api/sessions?state=untrashed": 502 } });
  t.type("Audit the approved records");
  assert.match(t.q(".mplan").textContent, /can’t run a structured AoE session/, "without aoe only questions work");
});

test("History shows approved paths and push times and never sends a prompt", async () => {
  const hash = "a".repeat(40);
  const t = await setup({ fixtures: { "/desk-api/memory/history": {
    repository: "org/backups",
    events: [{ commit: hash, created: "2026-12-24T11:36:00Z", synced: "2026-12-24T11:36:03Z",
               changes: [{ path: RECORDS[0].path, action: "Updated" }] }]
  } } });
  t.type("Confidential question");
  await t.press("History");
  const history = t.q(".mhistory");
  assert.equal(history.hidden, false);
  assert.match(history.textContent, /Synced to GitHub/);
  assert.match(history.textContent, /Updated/);
  assert.doesNotMatch(history.textContent, /Confidential/);
  assert.equal(history.querySelector("a").href, "https://github.com/org/backups/commit/" + hash);
  const filter = history.querySelector("input");
  filter.value = "retries";
  filter.dispatchEvent(makeEvent("input"));
  await t.panel.open();
  assert.equal(t.reads.filter(url => url.endsWith("/history")).length, 2);
  assert.equal(history.querySelector("input").value, "retries");
  await t.press(RECORDS[0].path, history);
  await t.press("Back");
  assert.equal(history.hidden, false);
  await t.press("Ask");
  assert.equal(t.q(".mtext").value, "Confidential question");
  assert.equal(t.sent.length, 0);
});

test("Chinese directives are explicit and questions remain read-only", () => {
  for (const q of ["如何审计这些记录？", "请问历史有哪些记录", "审计报告", "检查代码吗？", "不要修改记录", "请解释这条规则"]) {
    assert.equal(M.intentOf(q, NAMES).kind, "search");
  }
  assert.equal(M.intentOf("请审计这些记录", NAMES).kind, "audit");
  assert.equal(M.intentOf("核对最新代码", NAMES).kind, "check");
  assert.equal(M.intentOf("帮我完善这条规则", NAMES).kind, "draft");
});

test("automatic context is bounded and /new or / new starts fresh without a request", async () => {
  const t = await setup();
  for (let i=0; i<5; ++i) {
    await t.send("Turn "+i);
    await t.sent[i].answer(200, ANSWER);
  }
  assert.deepEqual(t.sent[4].body.shared.map(x=>x.question), ["Turn 1","Turn 2","Turn 3"]);
  await t.press("Exclude from context");
  await t.send("Another question");
  assert.equal(t.sent[5].body.shared.at(-1).question, "Turn 3");
  await t.send("/new");
  assert.ok(t.sent[5].init.signal.aborted);
  assert.equal(t.qa(".mentry").length, 0);
  assert.equal(t.sent.length, 6);
  await t.send("Fresh question");
  assert.equal(t.sent[6].body.shared, undefined);
  await t.sent[6].answer(200, ANSWER);
  await t.send("/ new");
  assert.equal(t.qa(".mentry").length, 0);
  assert.equal(t.sent.length, 7);
});

test("language can request a draft but only separate review and confirm clicks queue it", async () => {
  for (const text of ["Add a new rule", "The archive-exclusion rule should be removed.", "Update this rule", "删除这条规则"]) {
    assert.equal(plan(text).kind, "draft");
  }
  const t = await setup();
  const edit = {action:"update",path:RECORDS[0].path,base:"v1",text:"# Retry\nNew <img>\n"};
  const previous = "# Retry\nOld\n";
  await t.send("Update the retry rule");
  assert.equal(t.sent[0].url, "/desk-api/memory/ask");
  assert.equal(t.sent[0].body.draft,true);
  await t.sent[0].answer(200, {...ANSWER, preview:{...edit, previous}});
  assert.match(t.q(".mdiff").textContent, /-Old\n\+New <img>/);
  assert.equal(t.qa(".mdiff img").length,0);
  assert.equal(t.sent.length,1);
  await t.send("yes");
  assert.equal(t.sent[1].url, "/desk-api/memory/ask");
  assert.match(t.sent[1].body.shared[0].answer,/Unpublished draft/);
  await t.sent[1].answer(200,ANSWER);
  await t.press("Review change");
  assert.equal(t.sent[2].url,"/memory-review/prepare");
  assert.deepEqual(t.sent[2].body,{edit});
  await t.sent[2].answer(200,{ticket:"one-use",previous});
  assert.equal(t.sent.length,3);
  await t.press("Confirm update");
  assert.equal(t.sent[3].url,"/memory-review/confirm");
  assert.deepEqual(t.sent[3].body,{edit, ticket:"one-use", confirm:true});
  await t.sent[3].answer(202,{queued:"pending-sync"});
  assert.match(t.q(".mdraft").textContent,/queued for the next sync/);
});

test("a whole-record deletion needs an explicit review and confirmation", async () => {
  assert.match(plan("").note, /addition, update or deletion/);
  assert.equal(plan("Should this be removed?").kind, "search");
  assert.equal(plan("This should be removed?").kind, "search");
  const t = await setup();
  await t.send("Example\nknowledge/global/example.md\n\nthis should be removed totally.");
  assert.equal(t.sent[0].body.draft, true);
  const edit = {action:"remove",path:RECORDS[0].path,base:"v1",text:""};
  await t.sent[0].answer(200,{...ANSWER,preview:{...edit, previous:"old\n"}});
  assert.match(t.q(".mdiff").textContent,/\+\+\+ \/dev\/null\n.*\n-old\n/);
  await t.press("Review change");
  await t.sent[1].answer(200,{ticket:"ticket",previous:"old\n"});
  assert.equal(t.sent.length,2);
  assert.match(t.q(".mdraft").textContent,/Git history remains/);
  await t.press("Confirm deletion");
  assert.deepEqual(t.sent[2].body, {edit,ticket:"ticket",confirm:true});
  await t.sent[2].answer(202,{queued:"pending-sync"});
});

test("discard, stale and mismatched previews never confirm",async () => {
  const t = await setup();
  await t.send("remove this rule");
  await t.sent[0].answer(200,{...ANSWER, preview:{action:"remove",path:RECORDS[0].path,base:"v1",previous:"old",text:""}});
  await t.press("Review change");
  await t.sent[1].answer(200,{ticket:"unused",previous:"other"});
  assert.match(t.q(".mdraft").textContent,/Source changed/);
  await t.press("Discard draft");
  await t.send("What next?");
  assert.equal(t.sent[2].body.shared,undefined);
  assert.equal(t.sent.length,3);
});
