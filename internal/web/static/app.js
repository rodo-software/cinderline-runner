// The script every page shares. Loaded in <head>, so the stored theme is set
// before the page is drawn; a page's own script comes after it, deferred.
// i18n.js comes before it, with LANG, the page's language, and T, its texts
// (decision 2026-12-10-page-language).

// t is text s in the page's language, English when it has none. {name} in s
// is the value vals.name. Every text the page writes goes through it, as a
// literal in double quotes: the tests find the texts so.
const t = (s, vals = {}) => (Object.hasOwn(T, s) ? T[s] : s).replace(/\{(\w+)\}/g, (m, k) => Object.hasOwn(vals, k) ? vals[k] : m);

// The texts of a page's own HTML are put in its language once it is parsed,
// before its deferred script runs, so that script finds them translated:
// the browser sets readyState to "interactive" between the two. A text is
// looked up with its runs of white space made one space; code is never text.
document.addEventListener("readystatechange", () => {
  if (document.readyState !== "interactive") return;
  const key = (s) => s.trim().replace(/\s+/g, " ");
  const walk = document.createTreeWalker(document.documentElement, NodeFilter.SHOW_TEXT);
  for (let n; (n = walk.nextNode());) {
    const k = key(n.nodeValue);
    if (Object.hasOwn(T, k) && !n.parentElement.closest("code, pre, script, style")) n.nodeValue = n.nodeValue.replace(n.nodeValue.trim(), () => t(k));
  }
  for (const a of ["aria-label", "placeholder", "title"]) {
    document.querySelectorAll(`[${a}]`).forEach((n) => n.setAttribute(a, t(key(n.getAttribute(a)))));
  }
});
document.documentElement.lang = LANG;

// locale formats dates and numbers: the browser's own variant of the page's
// language, such as en-GB, else the language itself.
const locale = navigator.languages.find((l) => l.split("-")[0] === LANG) || LANG;

// around is text s, translated, with node n in place of its one {value}:
// the parts to append, so a node such as a link or a time stays a node.
const around = (s, n) => {
  const [a, b = ""] = s.split(/\{\w+\}/);
  return [a, n, b];
};

// el makes a tag of class cls (none: "") holding kids, nodes or strings. A
// string becomes text, never markup: data from the daemon goes in only so.
const el = (tag, cls, ...kids) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  n.append(...kids);
  return n;
};

// startCommand is the command that starts the runner, from /api/name: its
// service's when one is installed, else "<name> run". Asked once the page is
// parsed, for the stopped panel: once the runner is gone nothing can ask.
let startCommand;

// reachable shows whether the daemon answered: the top bar's state and, while
// it does not, a bar that says so. Once it has not answered for 5 s, a panel
// says the runner is not running and how to start it, and the page asks every
// 2 s until it answers, then loads again. Call it once the page is parsed.
// Both go in liveBar, a polite live region put on the page on DOMContentLoaded,
// in place before it says anything: one inserted with its text is not
// announced everywhere.
let downTimer, stoppedPanel;
const liveBar = el("div");
liveBar.setAttribute("aria-live", "polite");
const lostBar = el("p", "attention warn", t("Connection lost, retrying…"));
const reachable = (ok) => {
  if (stoppedPanel) {
    if (ok) location.reload();
    return;
  }
  if (ok) lostBar.remove();
  else if (!lostBar.parentNode) liveBar.append(lostBar); // once, not with each retry
  const state = document.querySelector("[data-runner-state]");
  state.textContent = ok ? t("Running") : t("Not reachable");
  state.className = "status " + (ok ? "ok" : "error");
  if (ok) {
    clearTimeout(downTimer);
    downTimer = undefined;
  } else if (!downTimer) {
    downTimer = setTimeout(stopped, 5000);
  }
};

// stopped puts the stopped panel in place of the lost bar.
const stopped = () => {
  const start = startCommand ? [el("p", "", t("Start it with:")), copyable(startCommand)]
    : [el("p", "", t("Start it again in a terminal."))];
  stoppedPanel = el("div", "attention", el("p", "what", t("The runner is not running.")), ...start,
    el("p", "muted", t("This page loads again once it runs.")));
  liveBar.replaceChildren(stoppedPanel);
  document.querySelector("[data-runner-state]").textContent = t("Not running");
  // Any answer, a 401 too, means the runner is back.
  setInterval(() => fetch("/api/name").then(() => location.reload(), () => {}), 2000);
};

// listen calls onData with each event of the stream at url, parsed as JSON,
// and onOpen, if given, each time the stream (re)connects. While the stream is
// down a bar says so; the browser reconnects by itself, and after a refused
// answer listen tries again every 5 s. The event named done ends the stream:
// the browser would otherwise connect again and get it all once more. listen
// returns the function that closes the stream. Call it once the page is parsed.
const listen = (url, onData, onOpen) => {
  let es, timer, closed = false;
  const retry = () => { if (!closed) timer = setTimeout(open, 5000); };
  const open = () => {
    es = new EventSource(url);
    if (onOpen) es.onopen = onOpen;
    es.onmessage = (e) => { reachable(true); onData(JSON.parse(e.data)); };
    es.addEventListener("done", () => es.close());
    es.onerror = () => {
      reachable(false);
      if (es.readyState !== EventSource.CLOSED) return;
      // The browser gave up, after an answer other than 200. A 401 means the
      // token was replaced: reloading shows the daemon's own answer, the line
      // that names the command which lets this browser in again.
      fetch(url).then((r) => {
        r.body?.cancel();
        if (r.status === 401) location.reload();
        else retry();
      }, retry);
    };
  };
  open();
  return () => { closed = true; clearTimeout(timer); es.close(); };
};

// follower keeps the scrolling box at its newest content until the user
// scrolls up; then the button jump shows, which takes the box back down. It
// returns the function to call with each addition: keep(() => box.append(n)).
const follower = (box, jump) => {
  const atEnd = () => box.scrollTop + box.clientHeight >= box.scrollHeight - 8;
  const end = () => { box.scrollTop = box.scrollHeight; };
  box.addEventListener("scroll", () => { jump.hidden = atEnd(); });
  jump.addEventListener("click", () => { end(); box.focus(); });
  return (add) => {
    const stick = atEnd();
    add();
    if (stick) end();
  };
};

// bytes is n bytes in binary units, such as "8.5 GiB".
const bytes = (n) => {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  for (; n >= 1024 && i < units.length - 1; i++) n /= 1024;
  return (i ? n.toFixed(1) : n) + " " + units[i];
};

// ago is how long ago time at was, such as "3 minutes ago"; under a minute
// "just now", so the page does not tick every second.
const ago = (at) => {
  const s = (Date.now() - new Date(at)) / 1000;
  const rtf = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
  for (const [unit, size] of [["day", 86400], ["hour", 3600], ["minute", 60]]) {
    if (s >= size) return rtf.format(-Math.floor(s / size), unit);
  }
  return t("just now");
};

// when is time at as "3 minutes ago", with the exact time on hover.
const when = (at) => {
  const n = el("time", "", ago(at));
  n.dateTime = at;
  n.title = new Date(at).toLocaleString(locale);
  return n;
};

// took is a duration of ms milliseconds, such as "9 min".
const took = (ms) => {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return s + " s";
  const m = Math.floor(s / 60);
  return m < 60 ? m + " min" : Math.floor(m / 60) + " h " + (m % 60) + " min";
};

// outcomeWords are the words of the outcomes, the contract's and the
// transcript's codes; one it does not have shows as its code.
const outcomeWords = {
  ok: t("ok"), finished: t("finished"), failed: t("failed"), turn_limit: t("turn limit"), time_limit: t("time limit"),
  usage_limit: t("usage limit"), out_of_memory: t("out of memory"), stopped: t("stopped"), idle: t("idle"),
  not_started: t("not started"), not_verified: t("not verified"), passed: t("passed"), conflict: t("conflict"),
  published: t("published"), unchanged: t("unchanged"), pushed: t("pushed"), not_pushed: t("not pushed"),
  ci_files: t("CI files"), secret: t("secret"),
};

// outcome is the badge of a run's or a step's outcome, or of one in flight.
const outcome = (word, live) => live ? el("span", "badge running", t("running"))
  : el("span", "badge " + ({ ok: "ok", failed: "error", stopped: "warn" }[word] || ""), outcomeWords[word] || word || t("none"));

// projectState is a project's status dot, from its entry of /api/status and
// its count of runs in flight: the one fact that matters most.
const projectState = (p, runs) => {
  // Another instance of the runner is active on the token (decision 2026-12-05-one-active-runner).
  if (p.standing_by) return el("span", "status warn", t("Standing by"));
  if (!p.connected) return p.last_error ? el("span", "status error", t("Not connected")) : el("span", "status", t("Connecting"));
  if (p.draining) return el("span", "status warn", t("Draining"));
  if (p.waits_for_memory) return el("span", "status warn", t("Waits for memory"));
  return runs ? el("span", "status running", t("Running")) : el("span", "status ok", t("Idle"));
};

// runCount is how many runs project p of /api/status has in flight, the
// Project Manager's among them.
const runCount = (p) => (p.issues || []).length + (p.manager ? 1 : 0);

// statuses is the entry of /api/status of each project of /api/config, or
// undefined while the daemon has none: status names a project by its label,
// and the nth project with a label gets the nth entry with it.
const statuses = (projects, st) => {
  const left = [...(st.projects || [])];
  return projects.map((p) => {
    const i = left.findIndex((s) => s && s.project === p.label);
    if (i < 0) return undefined;
    const s = left[i];
    left[i] = null;
    return s;
  });
};

// projectHref is the page of project p of /api/config: two projects can
// share a key, never a key, URL and workspace.
const projectHref = (p) => "project.html?" + new URLSearchParams({ key: p.key, url: p.url, workspace: p.workspace });

// added is the project of /api/config whose ID is not in ids, the IDs of
// before an add or a rename, or undefined: those routes answer 204 without
// naming it.
const added = (ids) => getJSON("/api/config").then((c) => (c.config.projects || []).filter((p) => !ids.includes(p.id)).pop());

// runHref is the page of run r, an entry of /api/runs.
const runHref = (r) => "run.html?" + new URLSearchParams({ project: r.project, issue: r.issue, run: r.run });

// getJSON is the JSON answer of url. A 401 reloads the page: the token was
// replaced, and the daemon's answer says what to do.
const getJSON = (url) => fetch(url).then((r) => {
  if (r.status === 401) location.reload();
  if (!r.ok) throw new Error(r.status + " " + r.statusText);
  return r.json();
});

// describe adds id to, or with on false removes it from, the
// aria-describedby of n, keeping the ids it holds besides.
const describe = (n, id, on) => {
  const ids = (n.getAttribute("aria-describedby") || "").split(" ").filter((x) => x && x !== id);
  if (on) ids.push(id);
  if (ids.length) n.setAttribute("aria-describedby", ids.join(" "));
  else n.removeAttribute("aria-describedby");
};

// send sends body as JSON with method to url, for button, which, unless a
// select, is disabled while it runs. A refusal shows the answer's error
// under button's form, or beside button when it has none, tied to its
// fields with aria-describedby; one whose answer names a field of the
// form, by its name, is shown under that field's label instead, and the
// field, marked invalid, gets the focus, which reads it out. The next answer of 2xx takes it away. It resolves to
// the answer when it was 2xx, else false: the page then loads its data
// again. The browser checks nothing itself: what the daemon refuses, it says.
const sendErrors = new WeakMap(); // a form's or a lone button's error line
let sendIds = 0;
const send = async (button, method, url, body) => {
  const at = button.form || button;
  const fields = button.form ? [...button.form.elements].filter((f) => f.matches("input, select, textarea")) : [button];
  let line = sendErrors.get(at);
  if (!line) {
    line = el("p", "field-error");
    line.id = "send-error-" + ++sendIds;
    line.setAttribute("aria-live", "polite");
    sendErrors.set(at, line);
  }
  const show = (text, field) => {
    line.textContent = text;
    if (!text) line.remove();
    else if (field) (field.labels[0] || field).after(line);
    fields.forEach((f) => {
      describe(f, line.id, !!text && (!field || f === field));
      if (f === field) f.setAttribute("aria-invalid", "true");
      else f.removeAttribute("aria-invalid");
    });
  };
  // The live region is in place, empty, before the answer comes, so a
  // refusal is announced: one inserted with its text is not everywhere.
  line.textContent = "";
  at.after(line);
  const focused = document.activeElement === button;
  // A select stays enabled: disabled from its own change, its list did not
  // open again until a reload (CLR-447). The daemon takes writes one at a time.
  const hold = button.tagName !== "SELECT";
  if (hold) button.disabled = true;
  try {
    const r = await fetch(url, { method, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    if (r.status === 401) location.reload();
    if (r.ok) {
      show("");
      return r;
    }
    const answer = await r.json().catch(() => ({}));
    const field = answer.field && button.form ? fields.find((f) => f.name === answer.field) : undefined;
    show(answer.error || r.status + " " + r.statusText, field);
    field?.focus();
  } catch {
    show(t("The runner did not answer."));
  } finally {
    if (hold) button.disabled = false;
    // A disabled button loses the focus; it gets it back.
    if (focused && document.activeElement === document.body) button.focus();
  }
  return false;
};

// addProject sends the add-project form of button, with the fields of
// `add` (project-add.html's), the repository's left out without one, to POST /api/projects as one
// request, and empties its tokens once answered, refused or not, so they
// stay nowhere on the page. It resolves as send does.
const addProject = (button) => {
  const f = button.form.elements;
  const none = f.no_repository.checked; // then none of the repository's fields go
  return send(button, "POST", "/api/projects", {
    url: f.url.value, runner_token: f.runner_token.value, no_repository: none,
    ...none ? {} : { repository: f.repository.value, forge: f.forge.value, git_token: f.git_token.value },
  }).finally(() => { f.runner_token.value = f.git_token.value = ""; });
};

// number is v, a field's value, as a number when it is a whole number;
// anything else goes as typed, for the daemon to refuse.
const number = (v) => /^-?\d+$/.test(v.trim()) ? Number(v) : v;

// secret calls request with the value of the secret field input and empties
// the field once it is answered, refused or not, so the value stays nowhere
// on the page.
const secret = (input, request) => request(input.value).finally(() => { input.value = ""; });

// confirmed asks question in a modal <dialog> with the buttons Cancel and
// yes, Cancel focused, and resolves to whether yes was pressed; Escape
// cancels. The browser gives the focus back to where it was on closing.
const confirmed = (question, yes) => new Promise((resolve) => {
  const q = el("p", "", question);
  q.id = "confirm-question";
  const no = el("button", "", t("Cancel"));
  no.value = "no";
  no.autofocus = true;
  const ok = el("button", "danger", yes);
  ok.value = "yes";
  const form = el("form", "", q, el("div", "actions", no, ok));
  form.method = "dialog"; // a button closes the dialog with its value
  const d = el("dialog", "confirm", form);
  d.setAttribute("aria-labelledby", q.id);
  d.addEventListener("close", () => {
    d.remove();
    resolve(d.returnValue === "yes");
  });
  document.body.append(d);
  d.showModal();
});

// onHostPolicy sends a host policy select's choice with act, as body plus
// policy, at each change, of the runner, a project or a provider (CLR-454).
// Log only asks first; a no or a refusal puts back dataset.was, the one it
// showed.
const onHostPolicy = (select, body, act) => select.addEventListener("change", async () => {
  const ok = (select.value !== "log" || await confirmed(t("Let agents reach any public host? A prompt-injected agent could then send its model key, its Cinderline token and the code anywhere."), t("Log only"))) &&
    await act(select, "PUT", "/api/settings/host-policy", { ...body(), policy: select.value });
  if (!ok) select.value = select.dataset.was;
});

// copyable is a block of the command text, to type in a terminal, with a
// button that copies it. Where the clipboard is refused the button selects
// the text instead, for Ctrl+C.
const copyable = (text) => {
  const code = el("code", "", text);
  const button = el("button", "quiet", t("Copy"));
  button.type = "button";
  button.setAttribute("aria-live", "polite"); // says "Copied" to a screen reader too
  const said = (word) => {
    button.textContent = word;
    setTimeout(() => { button.textContent = t("Copy"); }, 2000);
  };
  button.addEventListener("click", () => {
    navigator.clipboard.writeText(text).then(() => said(t("Copied")), () => {
      getSelection().selectAllChildren(code);
      said(t("Press Ctrl+C"));
    });
  });
  return el("div", "copy", el("pre", "", code), button);
};

(() => {
  // The light and dark switch (decision 2026-11-27-web-look). The page follows
  // the system until the switch is used; the choice is kept in this browser only.
  const root = document.documentElement;
  const system = matchMedia("(prefers-color-scheme: dark)");
  let stored = null;
  try { stored = localStorage.getItem("theme"); } catch { /* storage off: follow the system */ }
  if (stored === "light" || stored === "dark") root.dataset.theme = stored;

  const isDark = () => root.dataset.theme ? root.dataset.theme === "dark" : system.matches;

  // A link to a place inside a folded row opens that row. Chrome does this by
  // itself; Safari does not.
  const reveal = () => {
    const target = location.hash && document.getElementById(location.hash.slice(1));
    for (let d = target && target.closest("details"); d; d = d.parentElement.closest("details")) d.open = true;
    if (target) target.scrollIntoView();
  };

  document.addEventListener("DOMContentLoaded", () => {
    document.getElementById("main").prepend(liveBar);

    getJSON("/api/name").then((n) => { startCommand = n.service || n.name + " run"; }, () => {});

    document.querySelectorAll(".topbar nav a").forEach((a) => {
      if (a.pathname === location.pathname) a.setAttribute("aria-current", "page");
    });

    // In a narrow window the menu folds behind this button (app.css); in a
    // wide one the button is hidden. Escape folds it again.
    const nav = document.querySelector(".topbar nav");
    const menu = el("button", "menu", t("Menu"));
    menu.type = "button";
    nav.id = "menu";
    menu.setAttribute("aria-controls", nav.id);
    menu.setAttribute("aria-expanded", "false");
    const unfold = (open) => menu.setAttribute("aria-expanded", open);
    menu.addEventListener("click", () => unfold(menu.getAttribute("aria-expanded") !== "true"));
    for (const n of [menu, nav]) {
      n.addEventListener("keydown", (e) => {
        if (e.key !== "Escape" || menu.getAttribute("aria-expanded") !== "true") return;
        unfold(false);
        menu.focus();
      });
    }
    nav.before(menu);

    const switches = document.querySelectorAll("[data-theme-switch]");
    const show = () => switches.forEach((s) => { s.checked = isDark(); });
    show();
    system.addEventListener("change", show);
    switches.forEach((s) => s.addEventListener("change", () => {
      root.dataset.theme = s.checked ? "dark" : "light";
      try { localStorage.setItem("theme", root.dataset.theme); } catch { /* kept for this page only */ }
      show();
    }));

    reveal();
    addEventListener("hashchange", reveal);
  });
})();
