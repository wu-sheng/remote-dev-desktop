// The token panel uses the same deduplicated counts and window boundaries as Overview.
(function (root, factory) {
  const api = factory();
  if (typeof module === "object" && module.exports) module.exports = api;
  else root.DeskTokens = api;
})(this, function () {
  "use strict";
  const fields = ["input", "cache_read", "cache_write", "output", "reasoning", "requests", "credits"];
  const exact = new Intl.NumberFormat("en-US", {maximumFractionDigits: 2});
  const short = new Intl.NumberFormat("en-US", {notation: "compact", maximumSignificantDigits: 3});
  const date = new Intl.DateTimeFormat("en-US", {month:"short", day:"numeric", timeZone:"UTC"});
  const total = t => t.input + t.cache_read + t.cache_write + t.output;
  function add(into, counts) {
    for (const field of fields) into[field] = (into[field] || 0) + (counts[field] || 0);
    return into;
  }
  function series(label) {
    return {label, days: new Map(), sum: add({}, {})};
  }
  function record(row, day, counts) {
    row.days.set(day, add(row.days.get(day) || {}, counts));
    add(row.sum, counts);
  }
  function summarize(report) {
    const all = series("All tokens"), models = new Map(), accounts = [], credits = [], other = [];
    const today = new Date(report.generated_at).toISOString().slice(0,10);
    let first = today;
    for (const account of report.accounts) {
      const u = account.usage;
      if (!u || !["tokens","credits"].includes(u.unit)) {
        other.push(account);
        continue;
      }
      const row = series(account.label);
      (u.unit === "tokens" ? accounts : credits).push(row);
      for (const counts of u.daily || []) {
        const day = counts.day;
        if (day < first) first = day;
        record(row, day, counts);
        if (u.unit !== "tokens") continue;
        record(all, day, counts);
        for (const [model, values] of Object.entries(counts.models || {})) {
          if (!models.has(model)) models.set(model, series(model));
          record(models.get(model), day, values);
        }
      }
    }
    // Keep gaps and the partial day at each end of the rolling window.
    const days = [];
    for (let ms = Date.parse(first); ms <= Date.parse(today); ms += 86400000) {
      days.push(new Date(ms).toISOString().slice(0,10));
    }
    const input = all.sum.input + all.sum.cache_read + all.sum.cache_write;
    return {all, accounts, models: [...models.values()].sort((a,b) => total(b.sum)-total(a.sum)),
      credits, other, days, hit: input ? all.sum.cache_read / input : null};
  }

  function dateRange(days) {
    const first = date.format(Date.parse(days[0]));
    return (days.length === 1 ? first : first+" – "+date.format(Date.parse(days.at(-1))))+" UTC";
  }
  function coverage(all) {
    // Count distinct token dates, excluding gaps and dates with only Kiro credits.
    const dates = [...all.days.keys()].sort();
    if (!dates.length) return "No token records";
    const count = dates.length === 1 ? "1 day" : dates.length+" days";
    return dateRange(dates)+" · "+count+" with token data";
  }
  function status(account) {
    if (account.agent === "antigravity") {
      const limits = (account.quota?.windows || []).filter(w => w.headline && w.used_percent != null);
      return limits.map(w => w.name+" "+exact.format(w.used_percent)+"% used").join("  /  ") || "Quota only";
    }
    if (account.agent === "bedrock") {
      const br = account.bedrock;
      return br?.connection === "connected" ? "Connected · "+(br.models || []).length+" models in catalog" : "Catalog "+(br?.connection || "unavailable");
    }
    return "No local usage data";
  }
  // Use the tab controls as the source of truth for both order and page visibility.
  function bindTabs(doc, onChange) {
    const tabs = Array.from(doc.getElementById("usageTabs").querySelectorAll('[role="tab"]'));
    function choose(selected) {
      tabs.forEach(tab => {
        const active = tab === selected;
        tab.tabIndex = active ? 0 : -1;
        tab.setAttribute("aria-selected", String(active));
        doc.getElementById(tab.getAttribute("aria-controls")).hidden = !active;
      });
      doc.getElementById("panel").scrollTop = 0;
      onChange();
    }
    tabs.forEach((tab, i) => {
      tab.onclick = () => choose(tab);
      tab.onkeydown = e => {
        let next;
        switch (e.key) {
          case "Home": next = 0; break;
          case "End": next = tabs.length - 1; break;
          case "ArrowLeft": next = (i + tabs.length - 1) % tabs.length; break;
          case "ArrowRight": next = (i + 1) % tabs.length; break;
          default: return;
        }
        e.preventDefault();
        tabs[next].focus();
        choose(tabs[next]);
      };
    });
  }
  function create(doc,getReport) {
    const $=id=>doc.getElementById(id);
    function el(tag,text,cls) {
      const n=doc.createElement(tag);
      if(text!=null)n.textContent=text;
      if(cls)n.className=cls;
      return n;
    }
    const map = $("tkMap"), scroll = $("tkScroll"), detail = $("tkDetail");
    function cards({all, hit, days}) {
      const today = all.days.get(days.at(-1));
      $("tkCoverage").textContent = coverage(all);
      $("tkCards").replaceChildren();
      for (const [label, value] of [
        ["Total tokens", all.days.size ? total(all.sum) : null],
        ["Today · UTC", today ? total(today) : null],
        ["Cache hit rate", hit == null ? null : (hit*100).toFixed(1)+"%"],
        ["Requests", all.days.size ? all.sum.requests : null]
      ]) {
        const card = el("div");
        card.append(el("span",label), el("strong",value == null ? "–" : typeof value === "number" ? exact.format(value) : value));
        $("tkCards").append(card);
      }
    }
    function draw(data) {
      const {days, all, accounts, models, credits} = data;
      $("tkRange").textContent = dateRange(days);
      const head = el("tr");
      head.append(el("th","Token type"), el("th","30d total"));
      for (const day of days) {
        const th = el("th",day.slice(-2));
        th.title = day;
        head.append(th);
      }
      const rows = [head];
      function group(label) {
        const tr = el("tr",null,"tk-group");
        const space = el("td");
        space.colSpan = days.length+1;
        tr.append(el("th",label),space);
        rows.push(tr);
      }
      function line(row, label = row.label, metric = "total") {
        const tr = el("tr");
        const value = counts => metric === "total" ? total(counts) : counts[metric];
        const peak = Math.max(0,...Array.from(row.days.values(),value));
        const name = el("th",label);
        name.scope = "row";
        name.title = label;
        const sum = el("td",row.days.size ? short.format(value(row.sum)) : "–");
        if (row.days.size) sum.title = exact.format(value(row.sum));
        tr.append(name, sum);
        for (const day of days) {
          const td = el("td");
          const t = row.days.get(day);
          const amount = t && value(t);
          const button = el("button",null,"tk-day");
          button.append(el("span",t ? short.format(amount) : "–"));
          button.type = "button";
          button.tabIndex = -1;
          if (t) button.dataset.level = amount ? Math.ceil(5*amount/peak) : 0;
          const info = [day+" UTC",label,t ? exact.format(amount)+(metric === "credits" ? " credits" : " tokens") : "No record"];
          if (t && metric === "total") {
            info.push("Uncached "+exact.format(t.input), "Read "+exact.format(t.cache_read),
              "Write "+exact.format(t.cache_write), "Output "+exact.format(t.output), "Reasoning "+exact.format(t.reasoning));
          }
          if (t) info.push(exact.format(t.requests)+" requests");
          button.dataset.key = JSON.stringify([day,label,metric]);
          button.title = info.join(" · ");
          button.setAttribute("aria-label",button.title);
          button.onmouseenter = button.onfocus = button.onclick = () => { detail.textContent = button.title; };
          td.append(button);
          tr.append(td);
        }
        rows.push(tr);
      }
      line(all);
      line(all,"Uncached input","input");
      line(all,"Cache read","cache_read");
      line(all,"Cache write","cache_write");
      line(all,"Output","output");
      if (accounts.length) group("By account");
      for (const row of accounts) line(row);
      if (models.length) group("By model");
      for (const row of models) line(row);
      if (credits.length) group("Credits");
      for (const row of credits) line(row,row.label,"credits");
      map.replaceChildren(...rows);
      map.style.setProperty("--day-width", (days.length*27)+"px");
    }
    // One tab stop for the whole heatmap. Move between days and rows with arrow keys.
    map.onkeydown = event => {
      const key = event.key;
      if (!["ArrowLeft","ArrowRight","ArrowDown","ArrowUp","Home","End"].includes(key)) return;
      event.preventDefault();
      const cell = event.target.parentElement;
      let row = cell.parentElement, index = cell.cellIndex;
      if (key === "ArrowDown" || key === "ArrowUp") {
        do { row = key === "ArrowDown" ? row.nextElementSibling : row.previousElementSibling; }
        while (row && !row.querySelector("button"));
      } else {
        index = key === "Home" ? 2 : key === "End" ? row.cells.length-1 : index+(key === "ArrowLeft" ? -1 : 1);
      }
      const target = row?.cells[index]?.querySelector("button");
      if (target) {
        event.target.tabIndex = -1;
        target.tabIndex = 0;
        target.focus();
        target.scrollIntoView({block:"nearest",inline:"nearest"});
      }
    };
    function refresh(opening = false) {
      const report = getReport();
      if (!report) { detail.textContent = "Loading usage…"; return; }
      const data = summarize(report);
      const focused = map.contains(doc.activeElement) ? doc.activeElement : null;
      const previous = focused?.dataset.key;
      const right = opening ? 0 : scroll.scrollWidth - scroll.clientWidth - scroll.scrollLeft;
      cards(data);
      draw(data);
      const buttons = Array.from(map.querySelectorAll("button"));
      const current = (focused && buttons.find(b => b.dataset.key === previous)) || buttons[data.days.length-1];
      current.tabIndex = 0;
      scroll.scrollLeft = scroll.scrollWidth - scroll.clientWidth - right;
      detail.textContent = data.all.days.size ? "Hover, tap or focus a cell for exact counts." : "No local token records available.";
      if (focused) current.focus({preventScroll:true});
      $("tkOther").replaceChildren();
      if (data.other.length) $("tkOther").append(el("span","No daily token data"));
      for (const account of data.other) {
        const item = el("div");
        item.append(el("strong",account.label),el("span",status(account)));
        $("tkOther").append(item);
      }
    }
    return {refresh};
  }
  return {bindTabs, create, summarize, total, status, coverage};
});
