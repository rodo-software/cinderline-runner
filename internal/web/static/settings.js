// Settings: the runner-wide values of /api/config, the runner's model keys
// of /api/keys and its sign-ins of /api/signins, each panel with the forms
// that change it with send.
// Every route here gets no project, or an empty one: the runner-wide value.
(() => {
  const $ = (id) => document.getElementById(id);
  const none = (text) => el("p", "muted", text);
  const kv = (rows) => el("table", "kv", ...rows.map(([k, v]) => {
    const th = el("th", "", k);
    th.scope = "row";
    return el("tr", "", th, el("td", "", ...[v].flat()));
  }));
  const fallback = (v, def) => v != null && v !== "" ? String(v) : [String(def), " ", el("span", "muted small", "(default)")];
  const now = (v, def) => v != null && v !== "" ? "Set to " + v + "." : "Not set: the default, " + def + ", applies.";
  // A list of items, each with a Remove button that calls remove.
  const items = (all, show, label, remove) => all.length
    ? el("ul", "items", ...all.map((x) => {
      const b = el("button", "danger", "Remove");
      b.type = "button";
      b.setAttribute("aria-label", "Remove " + label(x));
      b.addEventListener("click", () => remove(b, x));
      return el("li", "", show(x), b);
    }))
    : none("None.");
  // A field shows what is set, set again only when that changed, so a value
  // being typed stays; was keeps the value it last showed.
  const fill = (input, v) => {
    if (input.dataset.was === v) return;
    input.value = input.dataset.was = v;
  };
  // The page's port, from web_addr, 127.0.0.1:port.
  const portOf = (addr) => addr.slice(addr.lastIndexOf(":") + 1);

  // The runner's model key of each client, as /api/keys names them, with
  // what each takes (decision 2026-11-30-runner-wide-credentials).
  const clients = {
    claude: ["Claude Code", "An Anthropic API key or a claude setup-token token."],
    opencode: ["OpenCode", "An OpenRouter key."],
    codex: ["Codex", "An OpenAI API key."],
    gemini: ["Gemini CLI", "A Gemini API key."],
    vibe: ["Mistral Vibe", "A Mistral API key."],
    agy: ["Antigravity CLI", ""], // a sign-in only: named in the sign-ins
  };
  // keyForm is the form of the runner's key k: whether it is set, a field to
  // set or replace it, and Delete when it is set.
  const keyForm = (k) => {
    const [label, what] = clients[k.kind] || [k.kind, ""];
    const url = "/api/keys/" + encodeURIComponent(k.kind);
    const input = el("input");
    input.type = "password";
    input.setAttribute("autocomplete", "off");
    input.setAttribute("aria-describedby", "key-hint-" + k.kind);
    const set = el("button", "", k.set ? "Replace" : "Set");
    set.type = "submit";
    set.setAttribute("aria-label", (k.set ? "Replace" : "Set") + " the key of " + label);
    const hint = el("p", "hint", what);
    hint.id = "key-hint-" + k.kind;
    const form = el("form", "row", el("label", "", el("span", "", label + " ",
      el("span", "status" + (k.set ? " ok" : ""), k.set ? "set" : "not set")), input), set);
    form.method = "post"; // a submit before this script ran never puts the key in the URL
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      secret(input, (value) => act(set, "PUT", url, { value }));
    });
    if (k.set) {
      const del = el("button", "danger", "Delete");
      del.type = "button";
      del.setAttribute("aria-label", "Delete the key of " + label);
      del.addEventListener("click", () => confirmed("Delete the runner's key of " + label + "?", "Delete")
        .then((yes) => yes && act(del, "DELETE", url)));
      form.append(del);
    }
    return el("div", "", form, hint);
  };

  // signInLine is whether the runner is signed in to client s.client, from
  // /api/signins, with the command that signs it in: also when signed in, as
  // a sign-in is never tested and an expired one still shows "Signed in"
  // (CLR-357, decision 2026-12-04-sign-in-again).
  const signInLine = (s) => {
    const label = (clients[s.client] || [s.client])[0];
    if (s.signed_in === null) return el("p", "", label + ": not known, as Docker does not answer.");
    const [state, todo] = s.signed_in
      ? [el("span", "status ok", "Signed in"), " To sign in again, or to another account, type this in a terminal:"]
      : [el("span", "status", "not signed in"), " To sign in, type this in a terminal:"];
    return el("div", "", el("p", "", label + " ", state, todo), copyable(name + " login " + s.client));
  };

  // windowLine is one window of a sign-in as last seen, such as "5 hours:
  // 26%, resets 14:30"; a passed reset counts as 0 (CLR-362).
  const windowLine = (label, w) => {
    if (!w) return label + ": unknown";
    const reset = new Date(w.resets_at);
    if (reset <= new Date()) return label + ": 0%, reset";
    const soon = reset - new Date() < 86400000;
    const at = reset.toLocaleString([], soon ? { hour: "2-digit", minute: "2-digit" } : { weekday: "short", hour: "2-digit", minute: "2-digit" });
    return label + ": " + Math.round(w.utilization * 100) + "%, resets " + at;
  };
  // seenLines is a line per sign-in with what was last seen of its windows,
  // or notYet when nothing was.
  const seenLines = (seen, notYet) => seen.length
    ? seen.map((s) => el("p", "", (s.label === "runner" ? "Runner's sign-in" : s.label) + " · ",
      s.unknown ? "unknown: the windows could not be read" : windowLine("5 hours", s.five_hour) + " · " + windowLine("Week", s.seven_day),
      " · seen ", when(s.at)))
    : [none(notYet)];

  let cfg, keys, signIns, name, last = "";
  const render = () => {
    // Drawn again only on a change, so a focused button and a form's error stay.
    const json = JSON.stringify([cfg, keys, signIns]);
    if (json === last) return;
    last = json;
    const c = cfg.config;
    const d = cfg.defaults;
    $("panels").hidden = false;

    fill($("policy").elements.value, c.host_policy || "consent");
    $("auto-update").elements.on.checked = cfg.auto_update;
    $("hosts").replaceChildren(items(c.allow_hosts || [], (h) => el("code", "", h), (h) => h,
      (b, h) => act(b, "DELETE", "/api/hosts", { project: "", host: h })));
    $("skills").replaceChildren(items(c.allow_skills || [],
      (k) => el("span", "", el("strong", "", k.name), " ", el("span", "muted small", k.url)), (k) => k.name,
      (b, k) => act(b, "DELETE", "/api/skills", { project: "", name: k.name })));

    // max_parallel_runs 0 is unset, as transcript_max_size "" is.
    $("parallel-now").textContent = now(c.max_parallel_runs || null, d.max_parallel_runs);
    $("days-now").textContent = now(c.transcript_days, d.transcript_days);
    $("size-now").textContent = now(c.transcript_max_size, d.transcript_max_size);
    const [parallel, days, size, port] = ["parallel", "days", "size", "port"].map((id) => $(id).elements.value);
    fill(parallel, c.max_parallel_runs ? String(c.max_parallel_runs) : "");
    fill(days, c.transcript_days != null ? String(c.transcript_days) : "");
    fill(size, c.transcript_max_size || "");
    fill(port, portOf(cfg.web_addr));
    parallel.placeholder = d.max_parallel_runs;
    for (const [client, notYet] of [
      ["claude", "Not seen yet: a Claude turn on a subscription reports it."],
      ["codex", "Not seen yet: the runner reads it from a ChatGPT sign-in every 10 minutes."],
    ]) {
      const f = $(client).elements;
      fill(f.five_hour, c[client + "_five_hour_limit"] ? String(c[client + "_five_hour_limit"]) : "");
      fill(f.week, c[client + "_week_limit"] ? String(c[client + "_week_limit"]) : "");
      $(client + "-seen").replaceChildren(...seenLines(cfg[client + "_seen"] || [], notYet));
    }
    days.placeholder = d.transcript_days;
    size.placeholder = d.transcript_max_size;

    $("runner-keys").replaceChildren(...keys.map(keyForm));
    $("runner-signins").replaceChildren(...signIns.map(signInLine));

    const here = el("a", "", location.protocol + "//" + location.hostname + ":" + portOf(cfg.web_addr) + "/");
    here.href = here.textContent;
    $("web-now").replaceChildren("This page is at ", here, ".");

    $("fixed").replaceChildren(kv([
      ["Keep sessions for", fallback(c.keep_sessions_for, d.keep_sessions_for)],
      ["Minimum free disk", fallback(c.min_free_disk, d.min_free_disk)],
    ]));
  };

  // The config is read on opening and on coming back to the page, as reading
  // it reads the keychain; the status, cheap, every 5 s, for the top bar.
  const load = () => Promise.all([getJSON("/api/config"), getJSON("/api/keys"), getJSON("/api/signins"), name ? null : getJSON("/api/name")]).then(([c, k, s, n]) => {
    reachable(true);
    cfg = c;
    keys = k;
    signIns = s;
    if (n) {
      name = n.name;
      terminal();
    }
    render();
  }, () => reachable(false));

  // act sends as send does and, on success, loads the config again.
  const act = (b, method, url, body) => send(b, method, url, body).then((ok) => ok && load().then(() => true));

  const onSubmit = (id, then) => $(id).addEventListener("submit", (e) => {
    e.preventDefault();
    then(e.submitter, e.currentTarget.elements);
  });

  $("policy").elements.value.addEventListener("change", async (e) => {
    const s = e.currentTarget;
    const ok = (s.value !== "log" || await confirmed("Let agents reach any public host? A prompt-injected agent could then send its model key, its Cinderline token and the code anywhere.", "Log only")) &&
      await act(s, "PUT", "/api/settings/host-policy", { policy: s.value });
    if (!ok) s.value = s.dataset.was;
  });
  $("auto-update").elements.on.addEventListener("change", (e) => {
    const s = e.currentTarget;
    act(s, "PUT", "/api/settings/auto-update", { on: s.checked }).then((ok) => { if (!ok) s.checked = !s.checked; });
  });
  onSubmit("add-host", (b, f) => act(b, "POST", "/api/hosts", { project: "", host: f.host.value })
    .then((ok) => ok && b.form.reset()));
  onSubmit("add-skill", (b, f) => act(b, "POST", "/api/skills", { project: "", name: f.name.value, url: f.url.value })
    .then((ok) => ok && b.form.reset()));

  // A runner-wide setting: Save sends value(the field); Use the default sends
  // clear. After either the field shows what is set.
  const setting = (id, url, value, clear) => {
    const input = $(id).elements.value;
    const put = (b, v) => act(b, "PUT", url, { value: v }).then((ok) => { if (ok) input.value = input.dataset.was; });
    onSubmit(id, (b) => put(b, value(input.value)));
    $(id).querySelector("[data-clear]").addEventListener("click", (e) => put(e.currentTarget, clear));
  };
  setting("parallel", "/api/settings/parallel", number, 0);
  setting("days", "/api/settings/transcript-days", number, null);
  // Both limits of a client at once; an empty field is null: no limit.
  for (const client of ["claude", "codex"]) {
    onSubmit(client, (b, f) => act(b, "PUT", "/api/settings/" + client + "-limits", {
      five_hour: f.five_hour.value.trim() === "" ? null : number(f.five_hour.value),
      week: f.week.value.trim() === "" ? null : number(f.week.value),
    }));
  }
  setting("size", "/api/settings/transcript-max-size", (v) => v, "");

  // A new port: the daemon answers, then this address stops answering, so
  // the page shows the new one instead of loading again. The cookie is the
  // host's, whatever the port, so the new address lets this browser in.
  onSubmit("port", (b, f) => send(b, "PUT", "/api/settings/web", { port: number(f.value.value) })
    .then((r) => r && r.json()).then((w) => {
      if (!w) return;
      const p = portOf(w.web_addr);
      if (p === portOf(cfg.web_addr)) return load();
      const a = el("a", "", location.protocol + "//" + location.hostname + ":" + p + location.pathname);
      a.href = a.textContent;
      $("moved").replaceChildren("The web page moved to ", a, ". This address answers no more.");
      $("moved").hidden = false;
      a.focus();
    }));

  // Off is a plain confirmation: the page cannot turn itself on again.
  $("off").elements.off.addEventListener("change", async (e) => {
    const s = e.currentTarget;
    if (!s.checked) return;
    const cmd = name + " web on";
    const yes = await confirmed("Turn the web page off? This page stops answering. To turn it on again, type "
      + cmd + " in a terminal.", "Turn off");
    if (!yes || !await send(s, "PUT", "/api/settings/web", { on: false })) {
      s.checked = false;
      return;
    }
    s.disabled = true;
    $("is-off").replaceChildren(el("p", "", "The web page is off. To turn it on again, type this in a terminal:"), copyable(cmd));
    $("is-off").hidden = false;
  });

  // The Runner panel: the version and the state of the daemon's own actions,
  // from the status stream. from is the version this browser updated from,
  // kept over the reload after the runner restarts with the new one.
  let from = null, seen, draining = false, said = "";
  try { from = sessionStorage.getItem("update-from"); } catch { /* storage off: kept for this page only */ }
  seen = !!from; // a page loaded after the update began has its outcome in its first status
  const keep = (v) => {
    from = v;
    try { if (v) sessionStorage.setItem("update-from", v); else sessionStorage.removeItem("update-from"); } catch { /* as above */ }
  };
  let st;
  const runnerNow = () => {
    if (!st) return;
    const u = st.update || "";
    // The latest release the runner found; nothing before its first check.
    const r = st.release;
    $("version").textContent = "Version " + st.version + (!r ? ""
      : r.behind ? " · A newer release is available: " + r.latest + ", published " + new Date(r.published).toLocaleDateString() + "."
        : " · This is the latest release.");
    $("update").disabled = u === "running";
    if (u === "running") seen = true;
    else if (from && st.version !== from) {
      said = "Updated to " + st.version + ".";
      keep(null);
    } else if (from && seen) {
      said = "Already at the latest release.";
      keep(null);
    }
    const runs = (st.projects || []).flatMap((p) => [...p.issues || [], ...p.manager ? [p.manager] : []]);
    const [text, cls] = u === "running" ? ["Updating… The runner restarts with the new version once its runs in flight have finished.", ""]
      : u.startsWith("failed:") && !st.update_sentence ? ["The update failed:" + u.slice("failed:".length), "field-error"]
        : draining ? ["Draining: the runner stops once its runs in flight have finished" + (runs.length ? ": " + runs.join(", ") + "." : "."), ""]
          : [said, ""];
    // Behind with auto-update off, or a failed update; it names the failure itself (decision 2026-12-05-auto-update).
    $("update-sentence").textContent = st.update_sentence || "";
    $("update-sentence").hidden = !st.update_sentence;
    $("runner-now").textContent = text;
    $("runner-now").className = cls;
  };

  // Each action of the Runner panel: a plain confirmation, then the POST.
  const action = (button, question, yes, url, then) => $(button).addEventListener("click", async (e) => {
    const b = e.currentTarget;
    if (await confirmed(question, yes) && await send(b, "POST", url)) then();
  });
  action("update", "Update the runner to the latest release? Runs in flight finish first; then the runner restarts with the new version.",
    "Update", "/api/daemon/update", () => {
      seen = false; // a status sent before the update began says nothing of it
      said = "";
      keep(st.version);
    });
  action("drain", "Stop the runner once its runs in flight have finished? Until then it takes no new work.",
    "Stop after the runs", "/api/daemon/drain", () => { draining = true; runnerNow(); });
  action("stop", "Stop the runner now? Runs in flight are cut off.",
    "Stop now", "/api/daemon/stop", () => { said = "Stopping…"; runnerNow(); });
  action("rotate-ca", "Replace the runner's own CA? The egress proxy signs certificates with it for the hosts it refuses, "
    + "so Cinderline can show the URL an agent tried. Agent containers started from now on trust the new one; those running keep the old one.",
  "Replace the CA", "/api/daemon/rotate-ca", () => {
    said = "Replaced the CA. Agent containers started from now on trust the new one; those running keep the old one.";
    runnerNow();
  });

  // In the terminal: what the page does not offer, each command with why.
  const terminal = () => $("terminal").replaceChildren(...[
    [["service install", "service uninstall"], "Starts the runner at login, or no longer: the service runs the runner, so the runner does not install it."],
    [["uninstall"], "Removes everything: the service, containers, volumes, images, config and secrets."],
    [["login claude", "login codex", "login CLIENT --project KEY"], "Signs a client CLI in with its own login, for the runner or for one project, which needs a terminal to answer it."],
    [["run"], "Starts the runner: this page is the runner's, so it cannot."],
  ].flatMap(([cmds, why]) => [...cmds.map((c) => copyable(name + " " + c)), el("p", "hint", why)]));

  // One section at a time: the one the hash names, else the first, so a link
  // and the back button open the section they name. No element has a
  // section's name as its id, so the browser does not scroll to it.
  const panes = [...document.querySelectorAll("[data-pane]")];
  const pick = (focus) => {
    const pane = panes.find((p) => "#" + p.dataset.pane === location.hash) || panes[0];
    panes.forEach((p) => { p.hidden = p !== pane; });
    document.querySelectorAll(".subnav a").forEach((a) => {
      if (a.hash === "#" + pane.dataset.pane) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    });
    // On a change, the focus goes to the section's heading, so a screen
    // reader says which section opened.
    if (focus) pane.querySelector("h2").focus();
  };
  pick(false);
  addEventListener("hashchange", () => pick(true));

  const visible = () => document.visibilityState === "visible";
  load();
  listen("/api/status/stream", (s) => { st = s; runnerNow(); });
  document.addEventListener("visibilitychange", () => visible() && load());
})();
