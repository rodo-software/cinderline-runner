// Settings: the runner-wide values of /api/config, the runner's model keys
// of /api/keys and its sign-ins of /api/signins, each panel with the forms
// that change it with send.
// Every route here gets no project, or an empty one: the runner-wide value.
(() => {
  const $ = (id) => document.getElementById(id);
  const fallback = (v, def) => v != null && v !== "" ? String(v) : [String(def), " ", el("span", "muted small", t("(default)"))];
  const now = (v, def) => v != null && v !== "" ? t("Set to {value}.", { value: v }) : t("Not set: the default, {value}, applies.", { value: def });
  // A list of items, each with a Remove button that calls remove.
  const items = (all, show, label, remove) => all.length
    ? el("ul", "items", ...all.map((x) => {
      const b = el("button", "danger", t("Remove"));
      b.type = "button";
      b.setAttribute("aria-label", t("Remove {name}", { name: label(x) }));
      b.addEventListener("click", () => remove(b, x));
      return el("li", "", show(x), b);
    }))
    : none(t("None."));
  // The page's port, from web_addr, 127.0.0.1:port.
  const portOf = (addr) => addr.slice(addr.lastIndexOf(":") + 1);

  // The runner's model key of each client, as /api/keys names them, with
  // what each takes (decision 2026-11-30-runner-wide-credentials).
  const clients = {
    claude: ["Claude Code", t("An Anthropic API key or a claude setup-token token.")],
    opencode: ["OpenCode", t("An OpenRouter key.")],
    codex: ["Codex", t("An OpenAI API key.")],
    gemini: ["Gemini CLI", t("A Gemini API key.")],
    vibe: ["Mistral Vibe", t("A Mistral API key.")],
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
    const set = el("button", "", k.set ? t("Replace") : t("Set"));
    set.type = "submit";
    set.setAttribute("aria-label", k.set ? t("Replace the key of {name}", { name: label }) : t("Set the key of {name}", { name: label }));
    const hint = el("p", "hint", what);
    hint.id = "key-hint-" + k.kind;
    const form = el("form", "row", el("label", "", el("span", "", label + " ",
      el("span", "status" + (k.set ? " ok" : ""), k.sign_in ? t("set: a setup-token token, a sign-in") : k.set ? t("set") : t("not set"))), input), set);
    form.method = "post"; // a submit before this script ran never puts the key in the URL
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      secret(input, (value) => act(set, "PUT", url, { value }));
    });
    if (k.set) {
      const del = el("button", "danger", t("Delete"));
      del.type = "button";
      del.setAttribute("aria-label", t("Delete the key of {name}", { name: label }));
      del.addEventListener("click", () => confirmed(t("Delete the runner's key of {name}?", { name: label }), t("Delete"))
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
    if (s.signed_in === null) return el("p", "", t("{name}: not known, as Docker does not answer.", { name: label }));
    const [state, todo] = s.signed_in
      ? [el("span", "status ok", t("Signed in")), " " + t("To sign in again, or to another account, type this in a terminal:")]
      : [el("span", "status", t("not signed in")), " " + t("To sign in, type this in a terminal:")];
    return el("div", "", el("p", "", label + " ", state, todo), copyable(name + " login " + s.client));
  };

  // resetAt is when a window resets, with the day from 24 hours on.
  const resetAt = (reset) => reset.toLocaleString(locale, reset - new Date() < 86400000
    ? { hour: "2-digit", minute: "2-digit" } : { weekday: "short", hour: "2-digit", minute: "2-digit" });
  // windowLine is one window of a sign-in as last seen, such as "5 hours:
  // 26%, resets 14:30"; a passed reset counts as 0 (CLR-362).
  const windowLine = (label, w) => {
    if (!w) return t("{name}: unknown", { name: label });
    const reset = new Date(w.resets_at);
    if (reset <= new Date()) return t("{name}: 0%, reset", { name: label });
    return t("{name}: {n}%, resets {at}", { name: label, n: Math.round(w.utilization * 100), at: resetAt(reset) });
  };
  // holdLines say until when a sign-in is held at the subscription's own
  // limits, then until when each model is at its own weekly limit (decision
  // 2026-12-24-limit-hold).
  const holdLines = (s) => {
    const lines = (holds, keys, text) => keys.filter((k) => holds?.[k] && new Date(holds[k].resets_at) > new Date())
      .map((k) => el("strong", "", " · " + text(k, resetAt(new Date(holds[k].resets_at)))));
    return [
      ...lines(s.limit_holds, ["five_hour", "seven_day"], (w, at) => w === "five_hour" ? t("held at its 5-hour limit until {at}", { at }) : t("held at its weekly limit until {at}", { at })),
      ...lines(s.model_holds, Object.keys(s.model_holds || {}).sort(), (model, at) => t("{model} held at its weekly limit until {at}", { model, at })),
    ];
  };
  // seenLines is a line per sign-in with what was last seen of its windows,
  // or notYet when nothing was.
  const seenLines = (seen, notYet) => seen.length
    ? seen.map((s) => el("p", "", (s.label === "runner" ? t("Runner's sign-in") : s.label) + " · ",
      s.unknown ? t("unknown: the windows could not be read") : windowLine(t("5 hours"), s.five_hour) + " · " + windowLine(t("Week"), s.seven_day),
      ...holdLines(s), " · ", ...around(t("seen {when}"), when(s.at))))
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

    // "" is no runner-wide policy, consent by default; it is shown only then,
    // as the page cannot clear it. A set consent is stored and counts as its
    // level, so a project's or provider's log does not loosen it (CLR-471,
    // decision 2026-12-16-host-policy-runner-consent).
    const unset = $("policy").elements.value.options[0];
    unset.hidden = unset.disabled = !!c.host_policy;
    fill($("policy").elements.value, c.host_policy || "");
    fill($("language").elements.value, c.web_language || "");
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
      ["claude", t("Not seen yet: a Claude turn on a subscription reports it.")],
      ["codex", t("Not seen yet: the runner reads it from a ChatGPT sign-in every 10 minutes.")],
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

    // Not web_addr: a taken port leaves the page where it was (CLR-606).
    const here = el("a", "", location.origin + "/");
    here.href = here.textContent;
    $("web-now").replaceChildren(...around(t("This page is at {address}."), here));

    // The first project's address is offered, as `setup-code` offers it.
    fill($("setup-make").elements.url, c.projects?.[0]?.url || "");

    $("fixed").replaceChildren(kv([
      [t("Keep sessions for"), fallback(c.keep_sessions_for, d.keep_sessions_for)],
      [t("Minimum free disk"), fallback(c.min_free_disk, d.min_free_disk)],
    ]));
  };

  // The config is read on opening and on coming back to the page, as reading
  // it reads the keychain; the status, cheap, every 5 s, for the top bar.
  const load = () => Promise.all([getJSON("/api/config"), getJSON("/api/keys"), getJSON("/api/signins"), name ? null : getJSON("/api/name")]).then(([c, k, s, n]) => {
    loaded();
    cfg = c;
    keys = k;
    signIns = s;
    if (n) {
      name = n.name;
      terminal();
    }
    render();
  }, failed);

  // act sends as send does and, on success, loads the config again.
  const act = (b, method, url, body) => send(b, method, url, body).then((ok) => ok && load().then(() => true));

  onHostPolicy($("policy").elements.value, () => ({}), act);
  // The page's language: once stored, the page loads again in it; a refusal
  // puts back the stored one (decision 2026-12-10-page-language).
  $("language").elements.value.addEventListener("change", async (e) => {
    const s = e.currentTarget;
    if (await send(s, "PUT", "/api/settings/language", { value: s.value })) location.reload();
    else s.value = s.dataset.was;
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
      if (p === location.port) return load();
      leave();
      unlisten();
      const a = el("a", "", location.protocol + "//" + location.hostname + ":" + p + location.pathname);
      a.href = a.textContent;
      $("moved").replaceChildren(...around(t("The web page moved to {address}. This address answers no more."), a));
      $("moved").hidden = false;
      a.focus();
    }));

  // Off is a plain confirmation: the page cannot turn itself on again.
  $("off").elements.off.addEventListener("change", async (e) => {
    const s = e.currentTarget;
    if (!s.checked) return;
    const cmd = name + " web on";
    const yes = await confirmed(t("Turn the web page off? This page stops answering. To turn it on again, type {cmd} in a terminal.", { cmd }), t("Turn off"));
    if (!yes || !await send(s, "PUT", "/api/settings/web", { on: false })) {
      s.checked = false;
      return;
    }
    leave();
    unlisten();
    s.disabled = true;
    $("is-off").replaceChildren(el("p", "", t("The web page is off. To turn it on again, type this in a terminal:")), copyable(cmd));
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
    $("version").textContent = t("Version {version}", { version: st.version }) + (!r ? ""
      : r.behind ? " · " + t("A newer release is available: {version}, published {date}.", { version: r.latest, date: new Date(r.published).toLocaleDateString(locale) })
        : " · " + t("This is the latest release."));
    $("update").disabled = u === "running";
    const failed = u.startsWith("failed:");
    if (u === "running") {
      seen = true;
      said = ""; // an earlier outcome must not hide this one
    } else if (from && st.version !== from) {
      said = t("Updated to {version}.", { version: st.version });
      keep(null);
    } else if (from && seen) {
      if (!failed) said = t("Already at the latest release.");
      keep(null);
    }
    const runs = (st.projects || []).flatMap((p) => [...p.issues || [], ...p.manager ? [p.manager] : []]);
    const [text, cls] = u === "running" ? [t("Updating… The runner restarts with the new version once its runs in flight have finished."), ""]
      : draining ? [runs.length ? t("Draining: the runner stops once its runs in flight have finished: {runs}.", { runs: runs.join(", ") })
        : t("Draining: the runner stops once its runs in flight have finished."), ""]
        : said ? [said, ""]
          // With auto-update off the sentence does not name the failure (CLR-527).
          : failed && (!st.auto_update || !st.update_sentence) ? [t("The update failed: {error}", { error: u.slice("failed:".length).trim() }), "field-error"]
            : ["", ""];
    // Behind with auto-update off, or a failed update with it on, which it names itself (decision 2026-12-05-auto-update).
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
  action("update", t("Update the runner to the latest release? Runs in flight finish first; then the runner restarts with the new version."),
    t("Update"), "/api/daemon/update", () => {
      seen = false; // a status sent before the update began says nothing of it
      said = "";
      keep(st.version);
    });
  action("drain", t("Stop the runner once its runs in flight have finished? Until then it takes no new work."),
    t("Stop after the runs"), "/api/daemon/drain", () => { draining = true; runnerNow(); });
  action("stop", t("Stop the runner now? Runs in flight are cut off."),
    t("Stop now"), "/api/daemon/stop", () => { said = t("Stopping…"); runnerNow(); });
  action("rotate-ca", t("Replace the runner's own CA? The egress proxy signs certificates with it for the hosts it refuses, so Cinderline can show the URL an agent tried. Agent containers started from now on trust the new one; those running keep the old one."),
  t("Replace the CA"), "/api/daemon/rotate-ca", () => {
    said = t("Replaced the CA. Agent containers started from now on trust the new one; those running keep the old one.");
    runnerNow();
  });

  // Set up from Cinderline: the setup window as the status shows it, and
  // making and closing its code, what `setup-code 1|24|close` does (decision
  // 2026-12-21-setup-window). The code is in the making answer only: keeper
  // holds it while this page shows it, until the window it opened ends.
  const refusals = {
    already_added: t("it is already added, or another project on this runner has the same key and workspace"),
    repository_refused: t("the repository or its git token was refused or missing"),
    forge_refused: t("the forge is not one the runner knows, or the repository cannot be on it"),
    runner_token_refused: t("Cinderline refused the runner token, or it could not be checked; try again"),
    runner_token_in_use: t("another runner uses this runner token"),
    storage_failed: t("the runner could not store the project's config or tokens"),
    unknown_kind: t("this runner does not know what was asked"),
  };
  const keeper = setupKeeper();
  let setupLast;
  const showMade = (made) => {
    $("setup-made").hidden = !made;
    $("setup-made").replaceChildren(...made ? setupMade(made) : []);
  };
  const setupNow = () => {
    if (!st) return;
    const w = st.setup || null;
    if (!keeper.keep(w)) showMade(null);
    // Drawn again only on a change, so a focused Close now stays.
    const json = JSON.stringify(w);
    if (json === setupLast) return;
    setupLast = json;
    if (!w) return $("setup-now").replaceChildren(none(t("No setup window is open.")));
    const state = w.state === "open" ? t("open for workspace {name}", { name: w.workspace }) : t("waiting for the code to be entered");
    const close = el("button", "danger", t("Close now"));
    close.type = "button";
    close.addEventListener("click", async () => {
      const done = await closeSetup(close, w.until);
      if (done === null) return;
      keeper.made(null);
      showMade(null);
      $("setup-said").textContent = done;
    });
    const handled = (w.handled || []).map((x) => el("li", "", el("span", "",
      el("strong", "", x.project_key || x.kind), " ",
      x.outcome === "added" ? el("span", "status ok", t("added")) : el("span", "status error", t("refused")),
      x.outcome === "added" ? "" : " · " + (refusals[x.code] || x.code), " · ", when(x.at))));
    $("setup-now").replaceChildren(
      kv([[t("Cinderline"), w.url], [t("State"), state], [t("Open until"), endOf(w.until)]]),
      ...w.unknown ? [el("div", "attention warn", el("p", "what", t("This Cinderline does not know setup codes yet.")),
        el("p", "muted", t("It may need an update. The runner keeps asking until the code ends.")))] : [],
      el("form", "row", close),
      el("h3", "", t("What came through")),
      handled.length ? el("ul", "items", ...handled) : none(t("Nothing yet.")));
  };
  onSubmit("setup-make", async (b, f) => {
    const w = st?.setup;
    if (w && !await confirmed(t("A setup window for {url} is open until {until}. A new code ends it. Make a new one?", { url: w.url, until: endOf(w.until) }), t("Make a new code"))) return;
    const r = await send(b, "POST", "/api/setup-code", { url: f.url.value, hours: number(f.hours.value) });
    const sc = r && await r.json();
    if (!sc) return;
    keeper.made(sc);
    $("setup-said").textContent = "";
    showMade(sc);
    $("setup-made").querySelector("button").focus(); // the copy button, read out with the code
  });

  // In the terminal: what the page does not offer, each command with why.
  const terminal = () => $("terminal").replaceChildren(...[
    [["service install", "service uninstall"], t("Starts the runner at login, or no longer: the service runs the runner, so the runner does not install it.")],
    [["uninstall"], t("Removes everything: the service, containers, volumes, images, config and secrets.")],
    [["login claude", "login codex", "login CLIENT --project KEY"], t("Signs a client CLI in with its own login, for the runner or for one project, which needs a terminal to answer it.")],
    [["run"], t("Starts the runner: this page is the runner's, so it cannot.")],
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
  const unlisten = listen("/api/status/stream", (s) => { st = s; runnerNow(); setupNow(); });
  setInterval(() => broken() && visible() && load(), 5000);
  document.addEventListener("visibilitychange", () => visible() && load());
})();
