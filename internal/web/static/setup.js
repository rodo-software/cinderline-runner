// The setup: walks setup.html's three steps with Back and Continue, draws
// Docker's state from /api/status/stream into step 1, live, the clients'
// keys and sign-ins into step 2, and all of it with the runner's projects
// into Done, which offers Add project and a 24-hour setup code while there is
// none (CLR-488). It keeps no progress: each step shows the runner's real
// state (decisions 2026-11-30-setup-wizard, 2026-12-08-setup-without-project
// and 2026-12-21-setup-window).
(() => {
  const $ = (id) => document.getElementById(id);
  const steps = [...document.querySelectorAll("[data-step]")];
  const marks = [...document.querySelectorAll(".wizard li")];
  const doneStep = $("h-done").closest("section");
  let at = 0;
  // The runner's projects and Docker's state, from /api/status/stream;
  // projects is undefined until its first answer.
  let projects, dockerState;

  // nav shows Back and Continue for the step shown, and on the last the
  // finish link once the runner has a project.
  const nav = () => {
    const last = at === steps.length - 1;
    $("back").hidden = at === 0;
    $("next").hidden = last;
    $("finish").hidden = !last || !projects?.length;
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
  const download = el("a", "", t("Download Docker Desktop"));
  download.href = "https://www.docker.com/products/docker-desktop/";
  download.target = "_blank";
  download.rel = "noopener";
  const states = {
    checking: ["", t("Checking Docker…"), []],
    not_installed: ["error", t("Not installed"), around(t("Docker is not on this computer yet. {link}, install it and open it."), download)],
    not_running: ["error", t("Not running"), [t("Docker is installed but not running. Start Docker Desktop and wait until it says it is running.")]],
    too_old: ["error", t("Too old"), [t("This version of Docker is too old for the runner. Update Docker Desktop to version 4.29 or later: open it and choose Check for updates.")], true],
    low_disk: ["error", t("Too little disk"), [t("Docker has less than 5 GB of free disk space for its work. Free up some space, or give Docker more in Docker Desktop's settings, under Resources.")], true],
    unchecked: ["warn", t("Could not check"), [t("Docker runs, but the runner could not see how much free disk space it has.")], true],
    fine: ["ok", t("Ready"), [t("Docker is running. Nothing to do here.")]],
  };
  const docker = (d) => {
    const s = d && Object.hasOwn(states, d.state) ? d.state : "checking";
    const [cls, word, what, detail] = states[s];
    $("docker").replaceChildren(
      el("p", "", el("span", "status " + cls, word)),
      ...what.length ? [el("p", "", ...what)] : [],
      ...detail && d.sentence ? [el("p", "muted small", t("The runner says: {sentence}", { sentence: d.sentence }))] : [],
      ...s !== "fine" && s !== "checking" ? [el("p", "muted", t("The runner checks again every 10 seconds, and this step changes by itself once Docker is ready."))] : []);
  };
  // The stream sends each change of any part of the status; the live region
  // speaks only when Docker's changed.
  let last;
  // Done's second way to the first project: a 24-hour setup code, made only
  // by its button (decision 2026-12-21-setup-window).
  const offer = setupOffer($("done-offer"), false);
  listen("/api/status/stream", (st) => {
    const now = JSON.stringify(st.docker);
    if (now !== last) docker(st.docker);
    last = now;
    dockerState = st.docker?.state;
    projects = st.projects || [];
    // Without a project, Done's two ways to add the first one stand in for
    // the finish link, "Go to the Overview" once it has one.
    $("done-ways").hidden = !!projects.length;
    nav();
    offer(st);
    drawDone();
  });

  // Step 2, Models: a card per client with its state, a field for its key
  // and, where it has one, how to sign in in Terminal (decision
  // 2026-11-30-setup-wizard). Each is the client of /api/keys, its name, the
  // key it takes (null: none, a sign-in only), and the name of the
  // subscription a sign-in uses.
  const clients = [
    ["claude", "Claude Code", t("An Anthropic API key."), "Claude"],
    ["codex", "Codex", t("An OpenAI API key."), "ChatGPT"],
    ["gemini", "Gemini CLI", t("A Gemini API key.")],
    ["opencode", "OpenCode", t("An OpenRouter key.")],
    ["vibe", "Mistral Vibe", t("A Mistral API key.")],
    ["agy", "Antigravity CLI", null, "Google AI"],
  ];
  // The sign-in's own steps after pasting the command: Codex shows a code to
  // type in the browser, Claude Code and Antigravity CLI one to paste back.
  const after = {
    claude: [t("Open the link it prints, sign in, and paste the code you get back into Terminal.")],
    codex: [t("Open the link it prints, sign in, and type the code Terminal shows.")],
    agy: [t("Open the link it prints, sign in with your Google account, and paste the code you get back into Terminal.")],
  };
  let keys, signIns; // undefined until their first answer
  const stateOf = {}; // a client's status line, by client

  const card = ([c, label, which, sub], name) => {
    const state = el("p", "", el("span", "status", t("Checking…")));
    state.setAttribute("aria-live", "polite"); // says "Signed in" when it turns so
    stateOf[c] = state;
    const head = el("div", "card-head", el("h3", "", label), state);
    const steps = sub && el("ol", "",
      el("li", "", t("Open Terminal: press Command and Space, type Terminal, and press Return.")),
      el("li", "", t("Paste this command and press Return:"), copyable(name + " login " + c)),
      ...after[c].map((s) => el("li", "", s)));
    if (!which) {
      return el("li", "card", head, el("p", "", t("Sign in with your {sub} subscription:", { sub })), steps,
        el("p", "hint", t("This card shows Signed in by itself once it worked.")));
    }
    const input = el("input");
    input.type = "password";
    input.setAttribute("autocomplete", "off");
    input.setAttribute("aria-describedby", "key-hint-" + c);
    const save = el("button", "", t("Save key"));
    save.type = "submit";
    save.setAttribute("aria-label", t("Save the key of {name}", { name: label }));
    const form = el("form", "row", el("label", "", t("API key"), " ", input), save);
    form.method = "post"; // a submit before this script ran never puts the key in the URL
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      secret(input, (value) => send(save, "PUT", "/api/keys/" + c, { value }).then((ok) => ok && loadKeys()));
    });
    const hint = el("p", "hint", which, " ", t("It is stored for the runner and never shown again."));
    hint.id = "key-hint-" + c;
    const parts = [head, form, hint];
    if (sub) {
      parts.push(el("details", "",
        el("summary", "", t("Or use your {sub} subscription instead of an API key", { sub })),
        steps,
        el("p", "hint", t("This card shows Signed in by itself once it worked. Signing in keeps the key saved here: a step that names one runs on it, and a step that names neither on the key."))));
    }
    return el("li", "card", ...parts);
  };

  // toolState is client c's status class and word: its key wins over its
  // sign-in, as in a turn.
  const toolState = (c) => {
    const k = keys.find((x) => x.kind === c);
    const s = signIns.find((x) => x.client === c);
    return k && k.set ? ["ok", t("Key set")]
      : s && s.signed_in ? ["ok", t("Signed in")]
        : s && s.signed_in === null ? ["warn", t("Sign-in not known while Docker does not run")]
          : ["", t("Not set up")];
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
    const none = any ? "" : t("Nothing is set up yet. You can continue, but the runner cannot run an agent until one tool has a key or a sign-in.");
    if ($("models-none").textContent !== none) $("models-none").replaceChildren(...none ? [el("p", "muted", none)] : []);
  };
  // The keys are read on opening, after a save, when a sign-in changed and
  // again after a failure, not on every ask: reading them reads the keychain.
  let keysFailed = false;
  const loadKeys = () => {
    keysFailed = false;
    return getJSON("/api/keys").then((k) => { loaded(); keys = k; draw(); }, (e) => { keysFailed = true; failed(e); });
  };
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
  // Every few seconds: the sign-ins while step 2 is shown, so one in Terminal
  // shows without a reload, and on any step the keys after a failure, as Done
  // needs them too.
  const models = $("h-models").closest("section");
  setInterval(() => {
    if (document.visibilityState !== "visible") return;
    if (keysFailed) loadKeys();
    if (!models.hidden) askSignIns();
  }, 4000);

  // Step 3, Done: what is set up and what is still missing, each with where
  // to do it, from the runner's real state. Drawn again only when that
  // changed, so a focused button keeps its focus.
  let doneSeen = "";
  const drawDone = () => {
    if (!projects || !keys || !signIns) return;
    const tools = clients.map(([c, label]) => [label, ...toolState(c)]).filter(([, cls]) => cls === "ok");
    const set = [
      ...dockerState === "fine" ? [["Docker", "ok", t("Ready")]] : [],
      ...tools,
      // The words of projectState's, the Overview's.
      ...projects.map((p) => [t("Project {name}", { name: p.project }), ...p.standing_by ? ["warn", t("Standing by")] : p.connected ? ["ok", t("Connected")] : p.last_error ? ["error", t("Not connected")] : ["", t("Connecting")]]),
    ];
    // Each missing thing, and the step (its index) where it is done.
    const missing = [
      ...dockerState === "fine" ? [] : [[t("Docker is not ready yet."), t("Go to the Docker step"), 0]],
      ...tools.length ? [] : [[t("No AI coding tool has a key or a sign-in yet."), t("Go to the Models step"), 1]],
    ]; // no project: Done's two ways below say how to add the first one
    const now = JSON.stringify([set, missing]);
    if (now === doneSeen) return;
    doneSeen = now;
    $("done-set").replaceChildren(...set.length
      ? set.map(([what, cls, word]) => el("li", "", el("span", "", what), el("span", "status " + cls, word)))
      : [el("li", "", el("span", "muted", t("Nothing yet.")))]);
    const to = (label, step) => {
      const b = el("button", "", label);
      b.type = "button";
      b.addEventListener("click", () => show(step, true));
      return b;
    };
    $("done-missing").replaceChildren(...missing.length
      ? [el("div", "attention warn", el("p", "what", t("Still missing")),
        el("ul", "", ...missing.map(([what, label, step]) => el("li", "", what + " ", to(label, step)))))]
      : []);
  };
})();
