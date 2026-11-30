// The setup: walks setup.html's four steps with Back and Continue, draws
// Docker's state from /api/status/stream into step 1, live, and the clients'
// keys and sign-ins into step 2. It keeps no progress: each step shows the
// runner's real state (decision 2026-11-30-setup-wizard).
(() => {
  const $ = (id) => document.getElementById(id);
  const steps = [...document.querySelectorAll("[data-step]")];
  const marks = [...document.querySelectorAll(".wizard li")];
  let at = 0;

  // show shows step i, marks it in the list of steps, and puts the focus on
  // its heading, so a screen reader says where the user is now.
  const show = (i, focus) => {
    at = i;
    steps.forEach((s, j) => { s.hidden = j !== i; });
    marks.forEach((m, j) => {
      if (j === i) m.setAttribute("aria-current", "step");
      else m.removeAttribute("aria-current");
    });
    const last = i === steps.length - 1;
    $("back").hidden = i === 0;
    $("next").hidden = last;
    $("finish").hidden = !last;
    if (focus) steps[i].querySelector("h2").focus();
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
  ];
  // The sign-in's own steps after pasting the command: Codex shows a code to
  // type in the browser, Claude Code and Gemini CLI one to paste back.
  const after = {
    claude: ["Open the link it prints, sign in, and paste the code you get back into Terminal."],
    codex: ["Open the link it prints, sign in, and type the code Terminal shows."],
    gemini: ["Open the link it prints, sign in, and paste the code you get back into Terminal.",
      "Once it says \"Authentication succeeded\", type /quit and press Return."],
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

  // draw shows each client's state: its key wins over its sign-in, as in a
  // turn; and the line for when none is set up.
  const draw = () => {
    if (!keys || !signIns) return; // "Not set up" only once both answered
    let any = false;
    for (const [c] of clients) {
      const k = keys.find((x) => x.kind === c);
      const s = signIns.find((x) => x.client === c);
      const [cls, word] = k && k.set ? ["ok", "Key set"]
        : s && s.signed_in ? ["ok", "Signed in"]
          : s && s.signed_in === null ? ["warn", "Sign-in not known while Docker does not run"]
            : ["", "Not set up"];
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
})();
