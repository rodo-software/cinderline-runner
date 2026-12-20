// A project: its panels from /api/config, its state from /api/status and its
// secrets from /api/projects/{id}/keys, for the project of ?key=, &url= and
// &workspace= (projectHref). Each panel shows what is set, else the default
// that applies; its forms change it with send.
(() => {
  const $ = (id) => document.getElementById(id);
  const q = new URLSearchParams(location.search);
  const want = { key: q.get("key"), url: q.get("url"), workspace: q.get("workspace") };
  const wanted = (p) => p.key === want.key && (want.url == null || p.url === want.url)
    && (want.workspace == null || p.workspace === want.workspace);

  const kv = (rows) => el("table", "kv", ...rows.map(([k, v]) => {
    const th = el("th", "", k);
    th.scope = "row";
    return el("tr", "", th, el("td", "", ...[v].flat()));
  }));
  const none = (text) => el("p", "muted", text);
  const forges = { github: "GitHub", gitlab: "GitLab", forgejo: "Forgejo", bitbucket: "Bitbucket Cloud" };
  const fallback = (v, why) => [String(v), " ", el("span", "muted small", "(" + why + ")")];
  // A runner-wide value: set there, else the default.
  const wide = (v, def) => v != null ? fallback(v, t("runner-wide")) : fallback(def, t("default"));
  const table = (head, rows) => el("div", "scroll", el("table", "rows",
    el("thead", "", el("tr", "", ...head.map((h) => { const th = el("th", "", h); th.scope = "col"; return th; }))),
    el("tbody", "", ...rows.map((r) => el("tr", "", ...r.map((c) => el("td", "", c)))))));
  const link = (text, href) => {
    const a = el("a", "", text);
    a.href = href;
    return a;
  };
  const button = (text, cls, label, onClick) => {
    const b = el("button", cls, text);
    b.type = "button";
    b.setAttribute("aria-label", label);
    b.addEventListener("click", () => onClick(b));
    return b;
  };
  // A list of the project's own items, each with a Remove button that calls
  // remove, then the runner-wide ones, changed on Settings.
  const items = (own, all, show, label, remove) => own.length + all.length
    ? el("ul", "items", ...own.map((x) => el("li", "", show(x), button(t("Remove"), "danger", t("Remove {name}", { name: label(x) }), (b) => remove(b, x)))),
      ...all.map((x) => {
        const a = el("a", "", t("Settings"));
        a.href = "/settings.html#access";
        return el("li", "", show(x), el("span", "muted small", ...around(t("all projects, on {link}"), a)));
      }))
    : none(t("None."));
  // The project's routes, which name it by its ID.
  const api = (p) => "/api/projects/" + encodeURIComponent(p.id);
  // A word for a shell: quoted unless it is plainly safe as it is.
  const sh = (s) => /^[\w.:/@%+=-]+$/.test(s) ? s : "'" + s.replaceAll("'", "'\\''") + "'";
  // Removing and renaming name the project by its key, with its URL and
  // workspace for a key that several share (decision 2026-11-28-web-remove-project).
  const byKey = (p) => "/api/projects/" + encodeURIComponent(p.key);

  // typed opens a modal dialog for what cannot be undone: title, the
  // paragraphs text, the fields, and the button yes, which works only once
  // p's key is typed; the daemon checks the key again, the page only helps.
  // request(button, the form's fields) sends it; a refusal shows in the
  // dialog, which stays open.
  const typed = (p, title, text, fields, yes, request) => {
    const h = el("h2", "", title);
    h.id = "dialog-title";
    const key = el("input");
    key.name = "confirm";
    key.setAttribute("autocomplete", "off");
    key.spellcheck = false;
    const ok = el("button", "danger", yes);
    const match = () => { ok.disabled = key.value !== p.key; };
    match();
    key.addEventListener("input", match);
    const no = el("button", "", t("Cancel"));
    no.type = "button";
    const form = el("form", "stack", ...text.map((line) => el("p", "", line)), ...fields,
      el("label", "", el("span", "", ...around(t("Type {key} to confirm"), el("strong", "", p.key))), key),
      el("div", "actions", no, ok));
    form.method = "post";
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      request(ok, form.elements).then(match); // send enabled it again
    });
    const d = el("dialog", "confirm", h, form);
    d.setAttribute("aria-labelledby", h.id);
    no.addEventListener("click", () => d.close());
    d.addEventListener("close", () => d.remove());
    document.body.append(d);
    d.showModal();
  };

  // The parts that change with the status, every 5 s.
  const drawStatus = (p, s) => {
    const runs = s ? runCount(s) : 0;
    $("lead").replaceChildren(s ? projectState(s, runs) : el("span", "status", t("Not started")),
      el("span", "", runs === 1 ? t("1 run in flight") : t("{n} runs in flight", { n: runs })));
    $("runs-link").href = "/runs.html?" + new URLSearchParams({ project: p.key });

    $("project").replaceChildren(kv([
      [t("Key"), p.key],
      ["Cinderline", p.url],
      [t("Workspace"), p.workspace],
      ...p.no_repository ? [[t("Repository"), t("No repository")]] : [
        [t("Repository"), p.repository],
        [t("Forge"), forges[p.forge] || fallback(forges[p.host_forge], t("from the repository's host"))]],
      [t("Connected"), !s ? t("Not started") : s.connected ? t("Yes") : t("No")],
      [t("Runs in flight"), s ? [...(s.issues || []), ...s.manager ? [t("{ref} (Project Manager)", { ref: s.manager })] : []].join(", ") || t("None") : t("None")],
      [t("Last error"), s?.last_error ? [s.last_error, " ", when(s.last_error_at)] : t("None")],
      ...s?.standing_by ? [[t("Standing by"), s.standing_by]] : [],
    ]));
  };

  // A field shows the project's own value, set again only when that changed,
  // so a value being typed stays; was keeps the value it last showed.
  const fill = (input, v) => {
    if (input.dataset.was === v) return;
    input.value = input.dataset.was = v;
  };

  // The parts that change with the config, drawn again only after a change,
  // so a form's error and a focused button stay.
  const drawConfig = (cfg, p, keys, cmd) => {
    const c = cfg.config;
    const d = cfg.defaults;
    document.title = t("{key} · Projects · Cinderline runner", { key: p.key });
    $("title").textContent = p.key;

    const repos = p.extra_repositories || [];
    $("repos").replaceChildren(repos.length
      ? table([t("Repository"), t("Ref"), t("Token"), ""], repos.map((r) => [r.url, r.ref || el("span", "muted", t("default branch")),
        el("span", "status" + (r.has_token ? " ok" : ""), r.has_token ? t("set") : t("not set")),
        button(t("Remove"), "danger", t("Remove {name}", { name: r.url }), (b) => confirmed(t("Remove the repository {url} from {key}? Its git token, if it has one, is deleted too.",
          { url: r.url, key: p.key }), t("Remove")).then((yes) => yes && act(b, "DELETE", api(p) + "/repos", { repo: r.url })))]))
      : none(t("None.")));

    $("hosts").replaceChildren(items(p.allow_hosts || [], c.allow_hosts || [], (h) => el("code", "", h), (h) => h,
      (b, h) => act(b, "DELETE", "/api/hosts", { project: p.id, host: h })));
    $("skills").replaceChildren(items(p.allow_skills || [], c.allow_skills || [],
      (k) => el("span", "", el("strong", "", k.name), " ", el("span", "muted small", k.url)), (k) => k.name,
      (b, k) => act(b, "DELETE", "/api/skills", { project: p.id, name: k.name })));

    $("limits").replaceChildren(kv([
      [t("Memory per agent container"), p.memory || fallback(d.memory, t("default"))],
      [t("Parallel runs"), p.max_parallel_runs ? String(p.max_parallel_runs) : wide(c.max_parallel_runs, d.max_parallel_runs)],
      [t("Transcript days"), p.transcript_days != null ? String(p.transcript_days) : wide(c.transcript_days, d.transcript_days)],
    ]));
    fill($("policy").elements.value, p.host_policy || "");
    $("forge").hidden = $("forge-hint").hidden = !!p.no_repository; // no forge without a repository
    fill($("forge").elements.value, p.forge || "");
    $("forge").elements.value.options[0].textContent = t("From the repository's host ({forge})", { forge: forges[p.host_forge] });
    const [memory, parallel, days] = ["memory", "parallel", "days"].map((id) => $(id).elements.value);
    fill(memory, p.memory || "");
    fill(parallel, p.max_parallel_runs ? String(p.max_parallel_runs) : "");
    fill(days, p.transcript_days != null ? String(p.transcript_days) : "");
    memory.placeholder = d.memory;
    parallel.placeholder = c.max_parallel_runs ?? d.max_parallel_runs;
    days.placeholder = c.transcript_days ?? d.transcript_days;

    $("secrets").replaceChildren(keys ? table([t("Secret"), t("State"), "", ""], keys.map((k) => {
      const url = api(p) + "/keys/" + encodeURIComponent(k.kind);
      // An extra repository's token, git-token:URL, is set with its repository:
      // the keys routes refuse it. The others are the two tokens, the
      // clients' model keys and the connections' credentials, connection:NAME,
      // which the runner binds to the address Cinderline listed last.
      const connection = k.kind.startsWith("connection:");
      const own = !k.kind.includes(":") || connection;
      const client = own && !connection && k.kind !== "runner-token" && k.kind !== "git-token";
      const input = el("input");
      input.type = "password";
      input.setAttribute("autocomplete", "off");
      input.setAttribute("aria-label", t("New value of {name}", { name: k.kind }));
      const set = el("button", "", t("Set"));
      set.type = "submit";
      set.setAttribute("aria-label", t("Set {name}", { name: k.kind }));
      const form = el("form", "row", input, set);
      form.method = "post";
      form.addEventListener("submit", (e) => {
        e.preventDefault();
        secret(input, (value) => act(set, "PUT", url, { value }));
      });
      return [
        // Not set: the project's sign-in, else the runner's key, is used
        // (decision 2026-11-30-runner-wide-credentials).
        client ? el("div", "", k.kind, el("p", "hint", t("It sits beside a login: a step that names one runs on it, and a step that names neither on the key."),
          ...k.set ? [] : [" ", ...around(t("Without it or a login, the {link} is used when there is one."), link(t("runner's key"), "/settings.html#keys"))])) : k.kind,
        el("span", "status" + (k.set ? " ok" : ""), k.sign_in ? t("set: a setup-token token, a sign-in") : k.set ? t("set") : t("not set")),
        own ? form : "",
        own && k.set ? button(t("Delete"), "danger", t("Delete {name}", { name: k.kind }), (b) => confirmed(t("Delete the secret {name} of {key}?",
          { name: k.kind, key: p.key }), t("Delete")).then((yes) => yes && act(b, "DELETE", url))) : "",
      ];
    })) : none(t("Not known: the runner did not answer.")));

    $("login").replaceChildren(copyable(cmd));
  };

  let cfg, st, keys, name, cur, lastConfig = "", lastStatus = "";
  const render = () => {
    const projects = cfg.config.projects || [];
    const i = projects.findIndex(wanted);
    $("panels").hidden = i < 0;
    $("missing").hidden = i >= 0;
    if (i < 0) {
      const v = { key: want.key || "", url: want.url, workspace: want.workspace };
      $("missing").textContent = want.url && want.workspace ? t("This runner has no project {key} at {url} in workspace {workspace}.", v)
        : want.url ? t("This runner has no project {key} at {url}.", v)
          : want.workspace ? t("This runner has no project {key} in workspace {workspace}.", v)
            : t("This runner has no project {key}.", v);
      return;
    }
    const p = cur = projects[i];
    const s = statuses(projects, st)[i];
    // The CLI needs -url and -workspace only when another project has the key.
    const shared = projects.some((o, j) => j !== i && o.key === p.key);
    const cmd = [name, "login", "CLIENT", "--project", p.key, ...shared ? ["-url", p.url, "-workspace", p.workspace] : []].map(sh).join(" ");
    // Drawn again only on a change, so a focused element keeps its focus.
    const c = JSON.stringify([cfg, p, keys, cmd]);
    if (c !== lastConfig) {
      lastConfig = c;
      drawConfig(cfg, p, keys, cmd);
    }
    const s2 = JSON.stringify([p, s && { ...s, last_poll: null }]);
    if (s2 !== lastStatus) {
      lastStatus = s2;
      drawStatus(p, s);
    }
  };

  // The config and the keys are read on opening and on coming back to the
  // page, as reading them reads the keychain; the status, cheap, every 5 s.
  const all = () => Promise.all([getJSON("/api/config"), getJSON("/api/name")]).then(([c, n]) => {
    cfg = c;
    name = n.name;
    const p = (c.config.projects || []).find(wanted);
    return p ? getJSON(api(p) + "/keys").then((k) => { keys = k; }, () => { keys = null; }) : null;
  });
  const load = (full) => Promise.all([full || !cfg ? all() : null, getJSON("/api/status")])
    .then(([, s]) => { reachable(true); st = s; render(); }, () => reachable(false));

  // act sends as send does and, on success, loads the page's data again.
  const act = (b, method, url, body) => send(b, method, url, body).then((ok) => ok && load(true).then(() => true));

  // A form's submit: send with the button that submitted it.
  const onSubmit = (id, then) => $(id).addEventListener("submit", (e) => {
    e.preventDefault();
    then(e.submitter, e.currentTarget.elements);
  });
  onSubmit("add-host", (b, f) => act(b, "POST", "/api/hosts", { project: cur.id, host: f.host.value })
    .then((ok) => ok && b.form.reset()));
  onSubmit("add-repo", (b, f) => secret(f.token, (token) => act(b, "POST", api(cur) + "/repos",
    { url: f.url.value, ref: f.ref.value, token })).then((ok) => ok && b.form.reset()));
  onSubmit("add-skill", (b, f) => act(b, "POST", "/api/skills", { project: cur.id, name: f.name.value, url: f.url.value })
    .then((ok) => ok && b.form.reset()));

  // A setting of the project, which the settings routes name by key, URL
  // and workspace. Save sends value(the field); the clear button sends
  // clear, which drops the project's own value. After either the field
  // shows what is set.
  const setting = (id, url, value, clear) => {
    const form = $(id);
    const input = form.elements.value;
    const put = (b, v) => act(b, "PUT", url, { project: cur.key, url: cur.url, workspace: cur.workspace, value: v })
      .then((ok) => { if (ok) input.value = input.dataset.was; });
    onSubmit(id, (b) => put(b, value(input.value)));
    form.querySelector("[data-clear]").addEventListener("click", (e) => put(e.currentTarget, clear));
  };
  // A whole number goes as a number; anything else as typed, for the daemon
  // to refuse.
  const number = (v) => /^-?\d+$/.test(v.trim()) ? Number(v) : v;
  onHostPolicy($("policy").elements.value, () => ({ project: cur.key, url: cur.url, workspace: cur.workspace }), act);
  setting("forge", "/api/settings/forge", (v) => v, "");
  setting("memory", "/api/settings/memory", (v) => v, "");
  setting("parallel", "/api/settings/parallel", number, 0);
  setting("days", "/api/settings/transcript-days", number, null);

  $("rename").addEventListener("click", () => {
    const p = cur;
    const ids = cfg.config.projects.map((x) => x.id);
    const input = el("input");
    input.name = "new_key";
    input.setAttribute("autocomplete", "off");
    input.setAttribute("aria-describedby", "new-key-hint");
    input.spellcheck = false;
    const hint = el("p", "hint", t("The key Cinderline gives the project now: the runner asks Cinderline, and refuses another one. Left empty, it takes Cinderline's."));
    hint.id = "new-key-hint";
    typed(p, t("Rename {name}", { name: p.key }), [
      t("This is for after the project's key was changed in Cinderline: the project here gets the new key too."),
      t("Its secrets move to the new key. Its Docker volumes and sessions are removed: the clones come back with the next run, kept sessions are gone, and a client signed in with {command} must sign in again.", { command: name + " login" }),
    ], [el("div", "", el("label", "", t("New key"), input), hint)], t("Rename"),
    (b, f) => send(b, "POST", byKey(p) + "/rename", { confirm: f.confirm.value, new_key: f.new_key.value, url: p.url, workspace: p.workspace })
      // The same ID again: the project had that key already.
      .then((ok) => ok && added(ids).then((n) => n ? location.assign(projectHref(n)) : location.reload(),
        () => location.assign("/projects.html"))));
  });
  $("remove").addEventListener("click", () => {
    const p = cur;
    typed(p, t("Remove {name}", { name: p.key }), [
      t("Removes {key} from this runner: the project and its secrets. Its Docker containers, networks and volumes and its session notes go once its runs in flight have ended. Nothing changes in Cinderline.", { key: p.key }),
    ], [], t("Remove project"),
    (b, f) => send(b, "DELETE", byKey(p), { confirm: f.confirm.value, url: p.url, workspace: p.workspace })
      .then((ok) => ok && location.assign("/projects.html")));
  });

  const visible = () => document.visibilityState === "visible";
  load(true);
  setInterval(() => visible() && load(false), 5000);
  document.addEventListener("visibilitychange", () => visible() && load(true));
})();
