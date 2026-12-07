// The setup: walks setup.html's four steps with Back and Continue, draws
// Docker's state from /api/status/stream into step 1, live, the clients'
// keys and sign-ins into step 2, the runner's projects or the add-project
// form into step 3, and all of it into Done. It keeps no progress: each step
// shows the runner's real state (decision 2026-11-30-setup-wizard).
(() => {
  const $ = (id) => document.getElementById(id);
  const steps = [...document.querySelectorAll("[data-step]")];
  const marks = [...document.querySelectorAll(".wizard li")];
  const projectStep = $("h-project").closest("section");
  const doneStep = $("h-done").closest("section");
  let at = 0;
  // The runner's projects and Docker's state, from /api/status/stream;
  // projects is undefined until its first answer.
  let projects, dockerState;

  // nav shows Back and Continue for the step shown. Step 3 has no Continue
  // while there is no project: its form's "I'll do this later" passes it.
  const nav = () => {
    const last = at === steps.length - 1;
    $("back").hidden = at === 0;
    $("next").hidden = last || (steps[at] === projectStep && !projects?.length);
    $("finish").hidden = !last;
  };

  // show shows step i, marks it in the list of steps, and puts the focus on
  // its heading, so a screen reader says where the user is now.
  const show = (i, focus) => {
    at = i;
    steps.forEach((s, j) => { s.hidden = j !== i; });
    marks.forEach((m, j) => {
      if (j === i) m.setAttribute("aria-current", "step");
      else m.removeAttribute("aria-current");
    });
    nav();
    if (focus) steps[i].querySelector("h2").focus();
    // Done reads the keys and sign-ins again: one may have changed since step 2.
    if (steps[i] === doneStep) {
      loadKeys();
      askSignIns();
    }
  };
  $("back").addEventListener("click", () => show(at - 1, true));
  $("next").addEventListener("click", () => show(at + 1, true));
  show(0, false);

  // Each of Docker's states (environment.CheckDocker's, and "checking" before
  // its first answer): its status word and what to do, for someone who has
  // never used Docker. The daemon's own sentence is added where it holds a
  // detail these do not: the version, the free disk, the error.
  const download = el("a", "", "Download Docker Desktop");
  download.href = "https://www.docker.com/products/docker-desktop/";
  download.target = "_blank";
  download.rel = "noopener";
  const states = {
    checking: ["", "Checking Docker…", []],
    not_installed: ["error", "Not installed", ["Docker is not on this computer yet. ", download, ", install it and open it."]],
    not_running: ["error", "Not running", ["Docker is installed but not running. Start Docker Desktop and wait until it says it is running."]],
    too_old: ["error", "Too old", ["This version of Docker is too old for the runner. Update Docker Desktop to version 4.29 or later: open it and choose Check for updates."], true],
    low_disk: ["error", "Too little disk", ["Docker has less than 5 GB of free disk space for its work. Free up some space, or give Docker more in Docker Desktop's settings, under Resources."], true],
    unchecked: ["warn", "Could not check", ["Docker runs, but the runner could not see how much free disk space it has."], true],
    fine: ["ok", "Ready", ["Docker is running. Nothing to do here."]],
  };
  const docker = (d) => {
    const s = d && Object.hasOwn(states, d.state) ? d.state : "checking";
    const [cls, word, what, detail] = states[s];
    $("docker").replaceChildren(
      el("p", "", el("span", "status " + cls, word)),
      ...what.length ? [el("p", "", ...what)] : [],
      ...detail && d.sentence ? [el("p", "muted small", "The runner says: " + d.sentence)] : [],
      ...s !== "fine" && s !== "checking" ? [el("p", "muted", "The runner checks again every 10 seconds, and this step changes by itself once Docker is ready.")] : []);
  };
  // The stream sends each change of any part of the status; the live region
  // speaks only when Docker's changed.
  let last;
  listen("/api/status/stream", (st) => {
    const now = JSON.stringify(st.docker);
    if (now !== last) docker(st.docker);
    last = now;
    dockerState = st.docker?.state;
    projects = st.projects || [];
    drawProject();
    drawDone();
  });

  // Step 3, Project: the runner's projects when it has one, else the form of
  // Projects' Add project, sent as that page sends it.
  const drawProject = () => {
    const names = projects.map((p) => p.project).join(", ");
    $("project-has").hidden = !names;
    $("project-names").textContent = names;
    $("add").hidden = !!names;
    nav();
  };
  $("add").addEventListener("submit", (e) => {
    e.preventDefault();
    addProject(e.submitter).then((ok) => {
      if (!ok) return;
      $("ci-reminder").hidden = false; // the reminder `add` gives
      show(steps.indexOf(doneStep), true);
    });
  });

  // Step 2, Models: a card per client with its state, a field for its key
  // and, where it has one, how to sign in in Terminal (decision
  // 2026-11-30-setup-wizard). Each is the client of /api/keys, its name, the
  // key it takes, and the subscription a sign-in uses.
  const clients = [
    ["claude", "Claude Code", "An Anthropic API key.", "your Claude subscription"],
    ["codex", "Codex", "An OpenAI API key.", "your ChatGPT subscription"],
    ["gemini", "Gemini CLI", "A Gemini API key.", "your Google account"],
    ["opencode", "OpenCode", "An OpenRouter key."],
    ["vibe", "Mistral Vibe", "A Mistral API key."],
  ];
  // The sign-in's own steps after pasting the command: Codex shows a code to
  // type in the browser, Claude Code and Gemini CLI one to paste back.
  const after = {
    claude: ["Open the link it prints, sign in, and paste the code you get back into Terminal."],
    codex: ["Open the link it prints, sign in, and type the code Terminal shows."],
    gemini: ["Open the link it prints, sign in, and paste the code you get back into Terminal.",
      "Once Gemini CLI shows its prompt, type /quit and press Return.",
      "If it shows its sign-in menu or asks for an API key instead, Google did not accept this account for Gemini CLI: press Ctrl+C twice and set a Gemini API key above instead."],
  };
  let keys, signIns; // undefined until their first answer
  const stateOf = {}; // a client's status line, by client

  const card = ([c, label, which, sub], name) => {
    const state = el("p", "", el("span", "status", "Checking…"));
    state.setAttribute("aria-live", "polite"); // says "Signed in" when it turns so
    stateOf[c] = state;
    const input = el("input");
    input.type = "password";
    input.setAttribute("autocomplete", "off");
    input.setAttribute("aria-describedby", "key-hint-" + c);
    const save = el("button", "", "Save key");
    save.type = "submit";
    save.setAttribute("aria-label", "Save the key of " + label);
    const form = el("form", "row", el("label", "", "API key ", input), save);
    form.method = "post"; // a submit before this script ran never puts the key in the URL
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      secret(input, (value) => send(save, "PUT", "/api/keys/" + c, { value }).then((ok) => ok && loadKeys()));
    });
    const hint = el("p", "hint", which + " It is stored for the runner and never shown again.");
    hint.id = "key-hint-" + c;
    const parts = [el("div", "card-head", el("h3", "", label), state), form, hint];
    if (sub) {
      parts.push(el("details", "",
        el("summary", "", "Or use " + sub + " instead of an API key"),
        el("ol", "",
          el("li", "", "Open Terminal: press Command and Space, type Terminal, and press Return."),
          el("li", "", "Paste this command and press Return:", copyable(name + " login " + c)),
          ...after[c].map((s) => el("li", "", s))),
        el("p", "hint", "This card shows Signed in by itself once it worked. Signing in replaces the key saved here; a key saved later wins again.")));
    }
    return el("li", "card", ...parts);
  };

  // toolState is client c's status class and word: its key wins over its
  // sign-in, as in a turn.
  const toolState = (c) => {
    const k = keys.find((x) => x.kind === c);
    const s = signIns.find((x) => x.client === c);
    return k && k.set ? ["ok", "Key set"]
      : s && s.signed_in ? ["ok", "Signed in"]
        : s && s.signed_in === null ? ["warn", "Sign-in not known while Docker does not run"]
          : ["", "Not set up"];
  };
  // draw shows each client's state and the line for when none is set up.
  const draw = () => {
    if (!keys || !signIns) return; // "Not set up" only once both answered
    drawDone();
    let any = false;
    for (const [c] of clients) {
      const [cls, word] = toolState(c);
      any ||= cls === "ok";
      if (stateOf[c].textContent !== word) stateOf[c].replaceChildren(el("span", "status " + cls, word));
    }
    const none = any ? "" : "Nothing is set up yet. You can continue, but the runner cannot run an agent until one tool has a key or a sign-in.";
    if ($("models-none").textContent !== none) $("models-none").replaceChildren(...none ? [el("p", "muted", none)] : []);
  };
  // The keys are read on opening, after a save and when a sign-in changed
  // (a runner's login deletes that client's key), not on every ask: reading
  // them reads the keychain.
  const loadKeys = () => getJSON("/api/keys").then((k) => { keys = k; draw(); }, () => {});
  let asking = false, seen = "";
  const askSignIns = () => {
    if (asking) return;
    asking = true;
    getJSON("/api/signins").then((s) => {
      signIns = s;
      const now = JSON.stringify(s);
      if (seen && now !== seen) loadKeys();
      seen = now;
      draw();
    }, () => {}).finally(() => { asking = false; });
  };
  getJSON("/api/name").then((n) => {
    $("clients").replaceChildren(...clients.map((c) => card(c, n.name)));
    loadKeys();
    askSignIns();
  }, () => {});
  // Every few seconds while step 2 is shown, so a sign-in in Terminal shows
  // without a reload.
  const models = $("h-models").closest("section");
  setInterval(() => {
    if (!models.hidden && document.visibilityState === "visible") askSignIns();
  }, 4000);

  // Step 4, Done: what is set up and what is still missing, each with where
  // to do it, from the runner's real state. Drawn again only when that
  // changed, so a focused button keeps its focus.
  let doneSeen = "";
  const drawDone = () => {
    if (!projects || !keys || !signIns) return;
    const tools = clients.map(([c, label]) => [label, ...toolState(c)]).filter(([, cls]) => cls === "ok");
    const set = [
      ...dockerState === "fine" ? [["Docker", "ok", "Ready"]] : [],
      ...tools,
      // The words of projectState's, the Overview's.
      ...projects.map((p) => ["Project " + p.project, ...p.standing_by ? ["warn", "Standing by"] : p.connected ? ["ok", "Connected"] : p.last_error ? ["error", "Not connected"] : ["", "Connecting"]]),
    ];
    // Each missing thing, and the step (its index) or page where it is done.
    const missing = [
      ...dockerState === "fine" ? [] : [["Docker is not ready yet.", "Go to the Docker step", 0]],
      ...tools.length ? [] : [["No AI coding tool has a key or a sign-in yet.", "Go to the Models step", 1]],
      ...projects.length ? [] : [["No project yet.", "Add one on the Projects page", "/projects.html"]],
    ];
    const now = JSON.stringify([set, missing]);
    if (now === doneSeen) return;
    doneSeen = now;
    $("done-set").replaceChildren(...set.length
      ? set.map(([what, cls, word]) => el("li", "", el("span", "", what), el("span", "status " + cls, word)))
      : [el("li", "", el("span", "muted", "Nothing yet."))]);
    const to = (label, where) => {
      if (typeof where === "string") {
        const a = el("a", "", label);
        a.href = where;
        return a;
      }
      const b = el("button", "", label);
      b.type = "button";
      b.addEventListener("click", () => show(where, true));
      return b;
    };
    $("done-missing").replaceChildren(...missing.length
      ? [el("div", "attention warn", el("p", "what", "Still missing"),
        el("ul", "", ...missing.map(([what, label, where]) => el("li", "", what + " ", to(label, where)))))]
      : []);
  };
})();
