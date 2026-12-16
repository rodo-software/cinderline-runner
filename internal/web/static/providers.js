// Providers: the runner's model providers of /api/config, each a card with
// its name, Free and Remove, one block per server of the provider and the
// Add server line, plus the Add provider form in a dialog
// (decision 2026-12-16-provider-card-servers, CLR-441).
(() => {
  const $ = (id) => document.getElementById(id);
  const api = (p) => "/api/providers/" + encodeURIComponent(p.name);
  const button = (text, cls, label, onClick) => {
    const b = el("button", cls, text);
    b.type = "button";
    b.setAttribute("aria-label", label);
    b.addEventListener("click", () => onClick(b));
    return b;
  };
  const input = (name, value, label) => {
    const i = el("input");
    i.type = "text";
    i.name = name;
    i.inputMode = "numeric";
    i.size = 4;
    i.value = value;
    i.setAttribute("autocomplete", "off");
    i.setAttribute("aria-label", label);
    return i;
  };
  // A count as sent: empty is 0, which the field shows as its placeholder.
  const count = (v) => v.trim() === "" ? 0 : number(v);

  // serverBlock is one server of a provider: its base URL, its limits with
  // Save, its key with Set and Delete, and Remove while the provider has
  // another server: its only one goes with the provider's Remove (CLR-441).
  const serverBlock = (p, s, removable) => {
    const where = { name: p.name, url: s.base_url };
    const max = input("max_agents", s.max_agents ? String(s.max_agents) : "", t("Most agents at once of {name} at {url}", where));
    max.placeholder = t("no limit");
    const look = input("lookahead", s.lookahead ? String(s.lookahead) : "", t("Lookahead of {name} at {url}", where));
    look.placeholder = "0";
    const save = el("button", "", t("Save"));
    save.type = "submit";
    save.setAttribute("aria-label", t("Save {name} at {url}", where));
    const change = el("form", "row", el("label", "", t("Most agents at once"), max), el("label", "", t("Lookahead"), look), save);
    change.method = "post";
    change.addEventListener("submit", (e) => {
      e.preventDefault();
      act(save, "PUT", api(p) + "/servers", { url: s.base_url, max_agents: count(max.value), lookahead: count(look.value) });
    });

    const key = el("input");
    key.type = "password";
    key.setAttribute("autocomplete", "off");
    key.setAttribute("aria-label", t("New API key of {name} at {url}", where));
    const set = el("button", "", t("Set"));
    set.type = "submit";
    set.setAttribute("aria-label", t("Set the API key of {name} at {url}", where));
    const keyForm = el("form", "row", el("label", "", el("span", "", t("API key"), " ",
      el("span", "status" + (s.has_key ? " ok" : ""), s.has_key ? t("set") : t("not set"))), key), set);
    keyForm.method = "post"; // a submit before this script ran never puts the key in the URL
    keyForm.addEventListener("submit", (e) => {
      e.preventDefault();
      secret(key, (value) => act(set, "PUT", api(p) + "/servers/key", { url: s.base_url, value }));
    });
    if (s.has_key) {
      keyForm.append(button(t("Delete"), "danger", t("Delete the API key of {name} at {url}", where), (b) =>
        confirmed(t("Delete the API key of the server {url} of {name}?", where), t("Delete"))
          .then((yes) => yes && act(b, "DELETE", api(p) + "/servers/key", { url: s.base_url }))));
    }

    const kids = [el("p", "url", el("code", "", s.base_url)), change, keyForm];
    if (removable) {
      kids.push(el("p", "", button(t("Remove"), "danger", t("Remove the server {url} of {name}", where), (b) =>
        confirmed(t("Remove the server {url} of {name}?", where), t("Remove"))
          .then((yes) => yes && act(b, "DELETE", api(p) + "/servers", { url: s.base_url })))));
    }
    return el("div", "server", ...kids);
  };

  // addServer is the line that adds a server to the provider: a base URL and
  // the optional limits; its key is set on the block it adds (CLR-441).
  const addServer = (p) => {
    const url = el("input");
    url.type = "text";
    url.name = "base_url";
    url.setAttribute("autocomplete", "off");
    url.placeholder = "http://localhost:11434/v1";
    url.setAttribute("aria-label", t("Base URL of a new server of {name}", { name: p.name }));
    const max = input("max_agents", "", t("Most agents at once of a new server of {name}", { name: p.name }));
    max.placeholder = t("no limit");
    const look = input("lookahead", "", t("Lookahead of a new server of {name}", { name: p.name }));
    look.placeholder = "0";
    const add = el("button", "", t("Add server"));
    add.type = "submit";
    const form = el("form", "row", el("label", "", t("Base URL"), url), el("label", "", t("Most agents at once"), max),
      el("label", "", t("Lookahead"), look), add);
    form.method = "post";
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      act(add, "POST", api(p) + "/servers", { base_url: url.value, max_agents: count(max.value), lookahead: count(look.value) });
    });
    return el("div", "server", form);
  };

  // card is one provider: its name with Free and Remove, then one block per
  // server, then the Add server line.
  const card = (p) => {
    const servers = p.servers || [];
    const free = el("input");
    free.type = "checkbox";
    free.setAttribute("role", "switch");
    free.checked = !!p.free;
    free.setAttribute("aria-label", t("Free: {name}", { name: p.name }));
    const freeSave = el("button", "", t("Save"));
    freeSave.type = "submit";
    freeSave.setAttribute("aria-label", t("Save {name}", { name: p.name }));
    const freeForm = el("form", "row", el("label", "switch", free, t("Free")), freeSave);
    freeForm.method = "post";
    freeForm.addEventListener("submit", (e) => {
      e.preventDefault();
      act(freeSave, "PUT", api(p), { free: free.checked });
    });

    const keys = servers.filter((s) => s.has_key).length;
    const remove = button(t("Remove"), "danger", t("Remove {name}", { name: p.name }), (b) => confirmed(
      keys > 1 ? t("Remove the provider {name}? Its API keys are deleted too.", { name: p.name })
        : keys === 1 ? t("Remove the provider {name}? Its API key is deleted too.", { name: p.name })
          : t("Remove the provider {name}?", { name: p.name }), t("Remove"))
      .then((yes) => yes && act(b, "DELETE", api(p))));

    // The provider's own host policy (CLR-454); "" is none of its own.
    const policy = el("select");
    policy.name = "host_policy";
    policy.setAttribute("aria-describedby", "policy-hint-" + p.name);
    policy.append(...[["", t("Runner's (none of its own)")], ["log", t("Log only")], ["consent", t("Consent")], ["strict", t("Strict")]]
      .map(([v, text]) => Object.assign(el("option", "", text), { value: v })));
    policy.value = policy.dataset.was = p.host_policy || "";
    onHostPolicy(policy, () => ({ provider: p.name }), act);
    const hint = el("p", "hint", t("An agent's turns on it take the strictest of the runner's host policy, their project's and this one: log only, then consent, then strict."));
    hint.id = "policy-hint-" + p.name;

    return el("li", "card",
      el("div", "card-head", el("h2", "", p.name), freeForm, remove),
      el("form", "row", el("label", "", t("Host policy"), policy)), hint,
      ...servers.map((s) => serverBlock(p, s, servers.length > 1)),
      addServer(p));
  };

  // Drawn again only on a change, so a field being typed and a form's error stay.
  let last = "";
  const render = (providers) => {
    const json = JSON.stringify(providers);
    if (json === last) return;
    last = json;
    $("providers").replaceChildren(...providers.map(card));
    $("providers").hidden = !providers.length;
    $("none").hidden = !!providers.length;
  };

  // The config is read on opening and on coming back to the page, as reading
  // it reads the keychain; the status, cheap, every 5 s, for the top bar.
  const load = () => getJSON("/api/config").then((c) => {
    reachable(true);
    render(c.config.providers || []);
  }, () => reachable(false));

  // act sends as send does and, on success, loads the config again.
  const act = (b, method, url, body) => send(b, method, url, body).then((ok) => ok && load().then(() => true));

  // The Add form is in a modal dialog (CLR-322). Closing it, by Cancel,
  // Escape or a provider added, empties it, so a typed key stays nowhere,
  // and takes away a refusal, which said why the last try failed.
  const dialog = $("add-dialog");
  $("open-add").addEventListener("click", () => dialog.showModal());
  $("cancel-add").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => {
    $("add").reset();
    dialog.querySelectorAll(".field-error").forEach((e) => e.remove());
  });
  $("add").addEventListener("submit", (e) => {
    e.preventDefault();
    const f = e.currentTarget.elements;
    secret(f.key, (key) => act(e.submitter, "POST", "/api/providers", {
      name: f.name.value, base_url: f.base_url.value, free: f.free.checked,
      max_agents: count(f.max_agents.value), lookahead: count(f.lookahead.value), key,
    })).then((ok) => ok && dialog.close());
  });

  const visible = () => document.visibilityState === "visible";
  load();
  setInterval(() => visible() && getJSON("/api/status").then(() => reachable(true), () => reachable(false)), 5000);
  document.addEventListener("visibilitychange", () => visible() && load());
})();
