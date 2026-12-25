// The Runs: the list of /api/runs (newest first), the runs in flight above the
// finished ones, each with what it does now, read again every 5 s while the
// page is visible. With a project chosen the daemon filters, so the limit
// counts that project's runs only.
(() => {
  const $ = (id) => document.getElementById(id);
  const select = $("project");

  const build = (r) => {
    const link = el("a", "", r.issue);
    link.href = runHref(r);
    const issue = el("td", "", link);
    if (r.issue_url) {
      const c = el("a", "small", "Cinderline ↗");
      c.href = r.issue_url;
      c.target = "_blank";
      c.rel = "noopener";
      c.setAttribute("aria-label", t("Open {issue} in Cinderline, in a new tab", { issue: r.issue }));
      issue.append(" ", c);
    }
    if (r.manager) issue.append(" ", el("span", "badge", t("Project Manager")));
    const now = el("div", "small muted"); // what a live run does now, set by row
    issue.append(now);
    const start = el("td");
    const dur = el("td", "num");
    const tr = el("tr", "", issue, el("td", "", r.label), start, dur, el("td", "num", String(r.steps)),
      el("td", "end", outcome(r.outcome, r.live)));
    // "3 minutes ago" and a live run's duration move on with each refresh.
    const tick = () => {
      start.replaceChildren(when(r.start));
      dur.textContent = lasted(r, r.live);
    };
    return { tr, tick, now };
  };

  // A run's row, kept while the run does not change, so a focused link keeps
  // its focus across refreshes; its activity changes all the time and is
  // only its text.
  const rows = new Map();
  const key = (r) => r.project + "/" + r.issue + "/" + r.run;
  const row = (r) => {
    const { activity, ...rest } = r;
    const json = JSON.stringify(rest);
    let x = rows.get(key(r));
    if (!x || x.json !== json) rows.set(key(r), x = { json, ...build(r) });
    x.tick();
    x.now.textContent = activity || "";
    x.now.hidden = !activity;
    return x.tr;
  };

  // place puts trs in body in order, moving a row only when needed.
  const place = (body, trs) => {
    trs.forEach((tr, i) => { if (body.children[i] !== tr) body.insertBefore(tr, body.children[i] || null); });
    while (body.children.length > trs.length) body.lastElementChild.remove();
  };

  let runs = [];
  let chosen = new URLSearchParams(location.search).get("project") || "";

  // offer adds projects, each an [ID, label], to the select: the config's, and
  // those of the runs seen, as a removed project's runs are kept.
  const offered = new Map();
  const offer = (projects) => {
    const fresh = projects.filter(([id, label]) => offered.get(id) !== label);
    if (!fresh.length) return;
    fresh.forEach(([id, label]) => offered.set(id, label));
    select.replaceChildren(select.options[0], ...[...offered].sort(([, a], [, b]) => a < b ? -1 : a > b ? 1 : 0).map(([id, label]) => {
      const o = el("option", "", label);
      o.value = id;
      return o;
    }));
    select.value = chosen;
  };
  if (chosen) offer([[chosen, chosen]]); // its label comes with the runs or the config

  const render = () => {
    const live = runs.filter((r) => r.live);
    const done = runs.filter((r) => !r.live);
    place($("live"), live.map(row));
    place($("done"), done.map(row));
    const keep = new Set(runs.map(key));
    for (const k of rows.keys()) if (!keep.has(k)) rows.delete(k);
    $("live-runs").hidden = !live.length;
    $("done-runs").hidden = !done.length;
    $("no-runs").hidden = !!runs.length;
  };

  select.addEventListener("change", () => {
    chosen = select.value;
    const q = new URLSearchParams(location.search);
    if (chosen) q.set("project", chosen);
    else q.delete("project");
    history.replaceState(null, "", q.size ? "?" + q : location.pathname);
    load();
  });

  const load = () => {
    const asked = chosen;
    return getJSON("/api/runs?" + new URLSearchParams({ limit: 500, project: asked })).then((list) => {
      if (asked !== chosen) return; // another project was chosen since: its own answer comes
      loaded();
      runs = list;
      offer(runs.map((r) => [r.project, r.label]));
      render();
    }, failed);
  };
  // The config is read on opening and on coming back to the page, as reading
  // it reads the keychain. Without it the select has the projects of the runs.
  const loadProjects = () => getJSON("/api/config")
    .then((c) => offer((c.config.projects || []).map((p) => [p.id, p.label])), () => {});

  const visible = () => document.visibilityState === "visible";
  load();
  loadProjects();
  setInterval(() => visible() && load(), 5000);
  document.addEventListener("visibilitychange", () => {
    if (!visible()) return;
    load();
    loadProjects();
  });
})();
