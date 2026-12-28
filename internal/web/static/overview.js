// The Overview: draws the daemon's status from /api/status/stream (the JSON of
// localapi.Status) into index.html, each run in flight with what it does now
// from /api/runs.
(() => {
  const $ = (id) => document.getElementById(id);

  const runsText = (p) => {
    const team = (p.issues || []).length;
    const m = (p.managers || []).length;
    if (!m) return team === 1 ? t("1 run") : t("{n} runs", { n: team });
    if (m > 1) return !team ? t("{n} Project Managers", { n: m })
      : team === 1 ? t("1 run and {n} Project Managers", { n: m }) : t("{n} runs and {m} Project Managers", { n: team, m });
    if (!team) return t("the Project Manager");
    return team === 1 ? t("1 run and the Project Manager") : t("{n} runs and the Project Manager", { n: team });
  };

  // A project's fold, kept across updates so it stays open and focused.
  const folds = new Map();
  // A run in flight's line, kept across updates so its link stays focused;
  // only its activity's text changes.
  const items = new Map();

  const project = (key, p) => {
    let d = folds.get(key);
    if (!d) {
      d = el("details", "more", el("summary"), el("div", "more-body"));
      folds.set(key, d);
    }
    const runs = runCount(p);
    const poll = p.last_poll ? around(t("last poll {time}"), when(p.last_poll)) : [t("never polled")];
    d.firstChild.replaceChildren(
      el("span", "name", p.project),
      el("span", "fact", projectState(p, runs), " · " + runsText(p) + " · ", ...poll));
    const rows = [
      [t("Connected"), p.connected ? t("Yes") : t("No")],
      [t("Last poll"), p.last_poll ? when(p.last_poll) : t("Never")],
      [t("Runs in flight"), (p.issues || []).join(", ") || t("None")],
      [t("Project Manager"), (p.managers || []).join(", ") || t("Not running")],
    ];
    if (p.draining) rows.push([t("Draining"), t("Takes the new config when its runs have finished")]);
    if (p.run_memory) rows.push([t("Memory per run"), p.waits_for_memory ? t("{size}, waits for memory", { size: bytes(p.run_memory) }) : bytes(p.run_memory)]);
    if (p.moved) rows.push([t("Moved"), around(t("from {from} to {to}, {time}", p.moved), when(p.moved.at))]);
    if (p.last_error) rows.push([t("Last error"), p.last_error], [t("Last error at"), when(p.last_error_at)]);
    if (p.standing_by) rows.push([t("Standing by"), p.standing_by]);
    d.lastChild.replaceChildren(kv(rows));
    return d;
  };

  const setupLine = (w) => {
    const a = el("a", "", t("Settings"));
    a.href = "/settings.html#setup-code";
    return el("div", "attention", el("p", "what", t("A setup window is open until {until}: Cinderline at {url} may add a project to this runner.", { until: new Date(w.until).toLocaleString(locale), url: w.url })),
      el("p", "muted", ...around(t("See it or close it in {value}."), a)));
  };

  const render = (st) => {
    const projects = st.projects || [];
    $("welcome").hidden = !!projects.length;

    // A project standing by says why and what moves it here (decision 2026-12-05-one-active-runner).
    const needs = projects.filter((p) => p.last_error || p.standing_by);
    // No project runs until Docker is fine (decision 2026-11-30-runner-starts-without-docker).
    const docker = st.docker?.sentence;
    // Behind with auto-update off, or a failed update (decision 2026-12-05-auto-update).
    const update = st.update_sentence;
    const attention = [
      ...docker ? [el("div", "attention", el("p", "what", docker),
        el("p", "muted", t("No project runs until this is fixed. The runner checks Docker again every 10 seconds.")))] : [],
      ...update ? [el("div", "attention", el("p", "what", update))] : [],
      // An open setup window, so an owner who forgot it sees it (decision 2026-12-21-setup-window).
      ...st.setup ? [setupLine(st.setup)] : [],
      ...needs.map((p) => p.standing_by ? el("div", "attention warn", el("p", "what", t("{name} stands by: {why}", { name: p.project, why: p.standing_by }))) : el("div", "attention",
        el("p", "what", p.project + ": " + p.last_error),
        el("p", "muted", p.connected ? t("Connected") : t("Not connected"), " · ", ...around(t("last error {time}"), when(p.last_error_at))))),
    ];
    $("attention").replaceChildren(...attention.length ? attention : [el("p", "all-good", el("span", "status ok", t("Nothing right now")))]);

    const runs = projects.flatMap((p) => [
      ...(p.issues || []).map((ref) => [ref, p, ""]),
      ...(p.managers || []).map((ref) => [ref, p, " · " + t("Project Manager")]),
    ]);
    const ids = new Set();
    const lis = runs.map(([ref, p, what]) => {
      const r = live.get(p.id + "\n" + ref);
      const id = [p.project, ref, what, r ? runHref(r) : ""].join("\n");
      let x = items.get(id);
      if (!x) {
        const a = r ? el("a", "", ref) : ref; // no link until its transcript is there
        if (r) a.href = runHref(r);
        const now = el("span", "now small muted");
        x = { now, li: el("li", "", el("span", "badge running", t("run")), el("span", "title", a, what), now, el("span", "meta", p.project)) };
        items.set(id, x);
      }
      x.now.textContent = r?.activity || "";
      x.now.hidden = !r?.activity;
      ids.add(id);
      return x.li;
    });
    for (const id of items.keys()) if (!ids.has(id)) items.delete(id);
    const ul = $("runs");
    lis.forEach((li, i) => { if (ul.children[i] !== li) ul.insertBefore(li, ul.children[i] || null); }); // moving only when needed keeps focus
    while (ul.children.length > lis.length) ul.lastElementChild.remove();
    ul.hidden = !runs.length;
    $("no-runs").hidden = !!runs.length;

    $("lead").replaceChildren(
      docker ? el("span", "status error", t("Docker needs you"))
        : needs.length ? el("span", "status error", update
          ? needs.length === 1 ? t("1 project and the runner's update need you") : t("{n} projects and the runner's update need you", { n: needs.length })
          : needs.length === 1 ? t("1 project needs you") : t("{n} projects need you", { n: needs.length }))
          : update ? el("span", "status error", t("The runner's update needs you")) : el("span", "status ok", t("All is well")),
      el("span", "muted", runs.length === 1 ? t("1 run in flight") : t("{n} runs in flight", { n: runs.length })));

    // Two entries of the config can share a key; the second gets its own fold.
    const keys = projects.map((p, i) => projects.findIndex((q) => q.project === p.project) === i ? p.project : p.project + "\n" + i);
    for (const [key, d] of folds) if (!keys.includes(key)) { d.remove(); folds.delete(key); }
    const list = $("project-list");
    projects.forEach((p, i) => {
      const d = project(keys[i], p);
      if (list.children[i] !== d) list.insertBefore(d, list.children[i] || null); // moving a node only when needed keeps its focus
    });
    list.hidden = !projects.length;
    $("no-projects").hidden = !!projects.length;

    const m = st.memory;
    $("budget").hidden = !m;
    if (m) {
      const meter = $("budget").querySelector(".meter");
      meter.hidden = !m.budget;
      $("budget-label").replaceChildren(...m.budget
        ? around(t("Memory budget: {amount} reserved for runs"), el("strong", "", t("{used} of {total}", { used: bytes(m.reserved), total: bytes(m.budget) })))
        : [t("Docker's memory is not known yet, so no run starts.")]);
      meter.setAttribute("aria-valuemax", m.budget);
      meter.setAttribute("aria-valuenow", m.reserved);
      meter.setAttribute("aria-valuetext", t("{used} of {total}", { used: bytes(m.reserved), total: bytes(m.budget) }));
      meter.firstChild.style.width = Math.min(100, 100 * m.reserved / (m.budget || 1)) + "%";
    }

    $("version").textContent = st.version;
  };

  // live is the newest live run of each project and issue in /api/runs, for
  // the links and the activity of the runs in flight; fetched again with each
  // status, and every 3 s while a run is in flight and the page is visible.
  let live = new Map();
  const findRuns = () => fetch("/api/runs?limit=500").then((r) => r.ok ? r.json() : null).then((runs) => {
    if (!runs) return;
    live = new Map();
    for (const r of runs) { // newest first
      const k = r.project + "\n" + r.issue;
      if (r.live && !live.has(k)) live.set(k, r);
    }
  }, () => {}); // the stream's bar already says when the daemon is gone

  let last;
  listen("/api/status/stream", (st) => { last = st; findRuns().then(() => render(last)); });
  setInterval(() => last && render(last), 30000); // "3 minutes ago" moves on between events
  const inFlight = () => (last?.projects || []).some((p) => runCount(p));
  setInterval(() => {
    if (document.visibilityState === "visible" && inFlight()) findRuns().then(() => render(last));
  }, 3000);
})();
