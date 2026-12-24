"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const {summarize, total, status, coverage} = require("../desktop-tokens.js");
const generated_at = "2026-12-23T00:30:00+08:00";
const account = (label, daily, unit = "tokens") => ({label, usage: {unit, daily}});
const counts = {requests:2, input:1, cache_read:95, cache_write:4, output:10, reasoning:5};
const day = "2026-12-22";

test("each model combines all accounts without double counting cache or reasoning", () => {
  const row = {...counts, day, models:{opus:counts}};
  const data = summarize({generated_at, accounts:[account("Ultra",[row]),account("Team",[row])]});
  assert.equal(data.accounts.length, 2);
  assert.equal(data.models.length, 1);
  assert.equal(total(data.models[0].sum), 220);
  assert.deepEqual(data.models[0].days.get(day), data.all.days.get(day));
  assert.equal(data.all.sum.requests, 4);
  assert.equal(data.hit, 0.95);
  assert.equal(coverage(data.all), "Dec 22 UTC · 1 day with token data");
});
test("UTC dates include partial days, missing dates and recorded zeroes", () => {
  const data = summarize({generated_at,accounts:[account("Codex",[
    {day:"2026-12-20",input:0,output:1},{day,input:0,output:0}
  ])]});
  assert.deepEqual(data.days, ["2026-12-20","2026-12-21",day]);
  assert.equal(data.all.days.has("2026-12-21"),false);
  assert.equal(total(data.all.days.get(day)),0);
  assert.equal(data.hit,null);
  assert.equal(coverage(data.all), "Dec 20 – Dec 22 UTC · 2 days with token data");
});
test("include both ends of a rolling 30-day window across a month boundary", () => {
  const data = summarize({generated_at,accounts:[account("A",[{day:"2026-11-22",input:2}])]});
  assert.equal(data.days.length,31);
  assert.equal(data.days.at(-1),day);
});
test("credits, quotas and catalog status are independent of token totals", () => {
  const data = summarize({generated_at,accounts:[
    account("Kiro",[{day,requests:5, credits:2.5}],"credits"),
    {agent:"antigravity",quota:{windows:[{headline:true,name:"Weekly",used_percent:0}]}},
    {agent:"bedrock",bedrock:{connection:"connected",models:[{},{}]}},
    account("Empty",null)
  ]});
  assert.equal(data.all.days.size,0);
  assert.equal(coverage(data.all), "No token records");
  assert.equal(data.all.sum.requests,0);
  assert.equal(data.credits[0].sum.credits,2.5);
  assert.equal(data.accounts.length,1);
  assert.match(status(data.other[0]),/0% used/);
  assert.match(status(data.other[1]),/2 models/);
});

test("Agents tabs show a single page and support click, wraparound and Home/End", () => {
  const pages = {panel: {scrollTop: 300}};
  let focused, changes = 0;
  const tabs = ["usageOverview", "usageTokens", "mempanel"].map(id => {
    pages[id] = {};
    return {
      getAttribute: name => name === "aria-controls" ? id : undefined,
      setAttribute(name, value) { this[name] = value; },
      focus() { focused = this; }
    };
  });
  pages.usageTabs = {querySelectorAll: () => tabs};
  require("../desktop-tokens.js").bindTabs({getElementById: id => pages[id]}, () => changes++);
  function check(index) {
    assert.deepEqual(tabs.filter(t => t.tabIndex === 0), [tabs[index]]);
    assert.deepEqual(tabs.filter(t => t["aria-selected"] === "true"), [tabs[index]]);
    assert.deepEqual(tabs.filter(t => !pages[t.getAttribute("aria-controls")].hidden), [tabs[index]]);
    assert.equal(pages.panel.scrollTop, 0);
  }
  tabs[2].onclick();
  check(2);
  let active = 2;
  for (const [key, index] of [["ArrowRight",0],["ArrowLeft",2],["Home",0],["ArrowRight",1],["End",2]]) {
    let prevented = false;
    tabs[active].onkeydown({key, preventDefault() { prevented = true; }});
    assert.ok(prevented);
    assert.equal(focused, tabs[index]);
    check(index);
    active = index;
  }
  tabs[2].onkeydown({key:"Tab"});
  assert.equal(changes, 6);
});
