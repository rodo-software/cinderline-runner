// One run: its header and steps from /api/runs/{project}/{issue}/{run}, read
// again every 3 s while the run is live, for each open step its events, and
// while live its containers' CPU and memory.
// Every text here comes from an agent or an issue: it goes in as text only.
(() => {
  const $ = (id) => document.getElementById(id);
  const q = new URLSearchParams(location.search);
  const [project, issue, run] = ["project", "issue", "run"].map((k) => q.get(k) || "");
  const base = "/api/runs/" + [project, issue, run].map(encodeURIComponent).join("/");
  const maxLines = 20000; // out lines of one step kept in the page, and entries of its timeline
  const turns = ["run", "resolve"]; // the steps that are an agent turn
  // The steps' words, by their kind in the contract; one it does not have shows as its kind.
  const stepWords = { prepare: t("prepare"), run: t("run"), resolve: t("resolve"), check: t("check"), merge: t("merge"), publish: t("publish"), stop: t("stop") };

  const missing = (text) => {
    $("missing").textContent = text;
    $("missing").hidden = false;
    $("steps-section").hidden = true;
  };

  const head = (r) => {
    document.title = t("{issue} · Runs · Cinderline runner", { issue: r.issue });
    $("project").textContent = r.project;
    $("project").href = "runs.html?" + new URLSearchParams({ project: r.project });
    $("issue").textContent = r.issue;
    const lead = [outcome(r.outcome, r.live), el("span", "", ...around(t("started {when}"), when(r.start))),
      el("span", "", took(new Date(r.end || Date.now()) - new Date(r.start)))];
    if (r.manager) lead.push(el("span", "badge", t("Project Manager")));
    $("lead").replaceChildren(...lead);
    $("lead").hidden = false;
    $("cinderline").textContent = t("Open {issue} in Cinderline ↗", { issue: r.issue });
    $("cinderline").href = r.issue_url;
    $("links").hidden = !r.issue_url;
  };

  // The Raw lines switch's last choice, the start of each agent turn opened after it.
  let rawLines = false;
  try { rawLines = localStorage.getItem("raw-lines") === "1"; } catch { /* storage off: the timeline */ }
  // The Hide system messages switch's last choice, on until turned off
  // (decision 2026-12-04-hide-system-messages).
  let hideSystem = true;
  try { hideSystem = localStorage.getItem("hide-system") !== "0"; } catch { /* storage off: hidden */ }
  // The Hide tool calls switch's, likewise (decision 2026-12-04-hide-tool-calls).
  let hideTools = true;
  try { hideTools = localStorage.getItem("hide-tools") !== "0"; } catch { /* storage off: hidden */ }
  // The clients parseOut (internal/web/events.go) has a parser for. Every line
  // of another client is a raw line, so hiding those would hide its whole turn.
  const parsed = ["claude", "codex"];

  // scroller is a box that scrolls n, followed while live, with its jump button.
  const scroller = (n, label) => {
    n.tabIndex = 0;
    n.setAttribute("aria-label", label);
    const jump = el("button", "primary jump", t("Jump to newest"));
    jump.type = "button";
    jump.hidden = true;
    return { root: el("div", "follow", n, jump), keep: follower(n, jump) };
  };

  // view is what an open step shows of its events stream, filled as they
  // come: its out lines in the plain box and, for an agent turn, in a timeline.
  const view = (turn, parsedClient) => {
    const text = el("pre", "box");
    const prompt = el("details", "fold", el("summary", "", t("Prompt")), text);
    const hosts = el("tbody");
    const cols = [t("Host"), t("Reason"), t("Method"), t("URL")].map((h) => {
      const th = el("th", "", h);
      th.scope = "col";
      return th;
    });
    // A region with the focus, so its columns can be scrolled to by keyboard.
    const scroll = el("div", "scroll", el("table", "rows", el("thead", "", el("tr", "", ...cols)), hosts));
    scroll.tabIndex = 0;
    scroll.setAttribute("role", "region");
    scroll.setAttribute("aria-label", t("Hosts refused or opened"));
    const refused = el("div", "", el("h3", "", t("Hosts refused or opened")), scroll);
    const earlier = el("p", "muted small");
    const out = el("pre", "box");
    out.setAttribute("role", "region");
    const lines = scroller(out, t("Output lines"));
    // The filter shows only the lines, or timeline entries, that hold its text, case aside.
    const find = el("input");
    find.type = "search";
    find.autocomplete = "off";
    find.placeholder = t("Any text");
    const count = el("span", "muted small");
    const bar = el("form", "row out-bar", el("label", "", t("Filter lines"), find), count);
    bar.setAttribute("role", "search");
    bar.addEventListener("submit", (e) => e.preventDefault()); // Enter must not reload the page
    const v = { text, prompt, hosts, refused, bar, count, earlier, out, lines, pending: [], dropped: 0, frame: 0, has: false, q: "" };
    // off is whether a switch hides timeline entry n: a system message is the
    // raw line, a tool call is its row with its result, or a result alone.
    v.off = (n) => !!v.sys?.checked && n.classList.contains("unknown") || !!v.tools?.checked && n.classList.contains("tool");
    v.match = (n) => !v.off(n) && (!v.q || n.textContent.toLowerCase().includes(v.q));
    const filter = () => {
      for (const box of [v.out, v.tl]) {
        if (!box) continue;
        for (const n of box.children) n.hidden = !v.match(n);
        box.scrollTop = box.scrollHeight;
      }
      counted(v);
    };
    find.addEventListener("input", () => {
      v.q = find.value.trim().toLowerCase();
      filter();
    });
    const kids = [prompt, refused, bar, earlier, lines.root];
    if (turn) {
      v.tl = el("ol", "timeline box");
      v.timeline = scroller(v.tl, t("Timeline"));
      v.calls = new Map(); // a tool call's id: its row and running mark, until its result comes
      v.raw = el("input");
      v.raw.type = "checkbox";
      v.raw.setAttribute("role", "switch");
      v.raw.checked = rawLines;
      v.raw.addEventListener("change", () => {
        rawLines = v.raw.checked;
        try { localStorage.setItem("raw-lines", rawLines ? "1" : "0"); } catch { /* kept for this page only */ }
        show(v);
        counted(v);
        const box = rawLines ? v.out : v.tl;
        box.scrollTop = box.scrollHeight;
      });
      if (parsedClient) {
        // hider is a Hide switch, on as last chosen, its choice kept under key.
        const hider = (on, key, label, keep) => {
          const n = el("input");
          n.type = "checkbox";
          n.setAttribute("role", "switch");
          n.checked = on;
          n.addEventListener("change", () => {
            keep(n.checked);
            try { localStorage.setItem(key, n.checked ? "1" : "0"); } catch { /* kept for this page only */ }
            filter();
          });
          bar.append(el("label", "switch", n, " ", label));
          return n;
        };
        v.tools = hider(hideTools, "hide-tools", t("Hide tool calls"), (on) => { hideTools = on; });
        v.sys = hider(hideSystem, "hide-system", t("Hide system messages"), (on) => { hideSystem = on; });
      }
      v.toggle = el("label", "switch", v.raw, " ", t("Raw lines"));
      bar.append(v.toggle);
      kids.push(v.timeline.root);
    }
    for (const n of kids) n.hidden = true;
    v.root = el("div", "", ...kids);
    return v;
  };

  // show shows the plain box or the timeline, once there are lines.
  const show = (v) => {
    const raw = !v.tl || v.raw.checked;
    v.bar.hidden = !v.has;
    v.lines.root.hidden = !v.has || !raw;
    if (v.tl) v.timeline.root.hidden = !v.has || raw;
    for (const n of [v.tools, v.sys]) if (n) n.parentNode.hidden = raw; // the raw lines are all of them
  };

  // counted says, while the filter has text, how many of the shown box's lines or entries match.
  const counted = (v) => {
    const tl = v.tl && !v.raw.checked;
    const all = [...(tl ? v.tl : v.out).children].filter((n) => !v.off(n));
    const shown = v.q ? all.filter((n) => !n.hidden).length : 0;
    const n = all.length;
    v.count.textContent = !v.q ? ""
      : tl ? (n === 1 ? t("{shown} of 1 entry", { shown }) : t("{shown} of {n} entries", { shown, n }))
        : n === 1 ? t("{shown} of 1 line", { shown }) : t("{shown} of {n} lines", { shown, n });
  };

  // sgr is the style after colour codes params (a code's digits, ; and :) on style s.
  const sgr = (s, params) => {
    const c = params.split(/[;:]/).map(Number); // "" is 0, a reset
    const cube = [0, 95, 135, 175, 215, 255];
    // color is the colour of a 38 or 48 at c[j]: a palette number from 0 to 15,
    // an rgb() of the 256 colours or of 2;r;g;b, or undefined; and the codes it took.
    const color = (j) => {
      const [k, r, g, b] = c.slice(j + 1, j + 5);
      // shortcut: 38:2::r:g:b, with its colour space, reads the wrong three; no tool seen sends it.
      if (k === 2) return [`rgb(${r | 0} ${g | 0} ${b | 0})`, 4];
      if (k !== 5 || !(r >= 0 && r < 256)) return [undefined, 1];
      if (r < 16) return [r, 2];
      if (r >= 232) return [`rgb(${Array(3).fill(8 + 10 * (r - 232)).join(" ")})`, 2];
      const n = r - 16;
      return [`rgb(${cube[Math.floor(n / 36)]} ${cube[Math.floor(n / 6) % 6]} ${cube[n % 6]})`, 2];
    };
    s = { ...s };
    for (let j = 0; j < c.length; j++) {
      const n = c[j];
      if (n === 0) s = {};
      else if (n === 1) s.bold = true;
      else if (n === 2) s.dim = true;
      else if (n === 3) s.italic = true;
      else if (n === 4) s.under = true;
      else if (n === 7) s.inverse = true;
      else if (n === 9) s.strike = true;
      else if (n === 22) s.bold = s.dim = false;
      else if (n === 23) s.italic = false;
      else if (n === 24) s.under = false;
      else if (n === 27) s.inverse = false;
      else if (n === 29) s.strike = false;
      else if (n >= 30 && n <= 37) s.fg = n - 30;
      else if (n >= 90 && n <= 97) s.fg = n - 82;
      else if (n >= 40 && n <= 47) s.bg = n - 40;
      else if (n >= 100 && n <= 107) s.bg = n - 92;
      else if (n === 39) s.fg = undefined;
      else if (n === 49) s.bg = undefined;
      else if (n === 38 || n === 48) {
        const [v, took] = color(j);
        s[n === 38 ? "fg" : "bg"] = v;
        j += took;
      }
    }
    return s;
  };

  // ansi is text with colour codes, all the daemon leaves of a line's escapes
  // (internal/ansi), as nodes: its text in spans with the codes' look.
  const ansi = (text) => {
    const out = [];
    let s = {};
    text.split(/\x1b\[([0-9;:]*)m/).forEach((part, i) => {
      if (i % 2) { s = sgr(s, part); return; }
      if (!part) return;
      const fg = s.inverse ? s.bg : s.fg, bg = s.inverse ? s.fg : s.bg;
      const cls = ["bold", "dim", "italic", "under", "strike"].filter((k) => s[k]).map((k) => "sgr-" + k);
      if (typeof fg === "number") cls.push("sgr-f" + fg);
      if (typeof bg === "number") cls.push("sgr-b" + bg);
      else if (s.inverse && bg === undefined) cls.push("sgr-bt"); // the default colours swapped
      if (!cls.length && !fg && !bg) { out.push(part); return; }
      const n = el("span", cls.join(" "), part);
      if (typeof fg === "string") n.style.color = fg;
      if (typeof bg === "string") n.style.backgroundColor = bg;
      out.push(n);
    });
    return out;
  };

  const tokens = new Intl.NumberFormat(locale, { notation: "compact", maximumFractionDigits: 1 });
  // usage is a usage event as "312K in · 14.1K out · $1.42", of what it reports.
  const usage = (e) => [e.input_tokens != null && t("{n} in", { n: tokens.format(e.input_tokens) }),
    e.output_tokens != null && t("{n} out", { n: tokens.format(e.output_tokens) }),
    e.cost_usd != null && "$" + e.cost_usd.toFixed(2)].filter(Boolean).join(" · ");

  const time = (at) => {
    const n = el("time", "time", new Date(at).toLocaleTimeString(locale));
    n.dateTime = at;
    return n;
  };

  const peekLines = 3; // of a tool result, shown while it is closed

  // fields is a tool call's JSON input as its [name, value, is a string]
  // fields, a string as written; null when it is not an object, as a cut input is not.
  const fields = (input) => {
    let o;
    try { o = JSON.parse(input); } catch { return null; }
    if (!o || typeof o !== "object" || Array.isArray(o)) return null;
    return Object.entries(o).map(([k, x]) => typeof x === "string" ? [k, x, true] : [k, JSON.stringify(x, null, 2), false]);
  };

  // entries adds to f the timeline entries of out line ev, from the events
  // parsed from it (Web 20); a line without them, or a kind the page does not
  // know, is the raw line, once.
  const entries = (p, f, ev) => {
    const v = p.v;
    let raw = false;
    for (const e of ev.events?.length ? ev.events : [{ kind: "raw" }]) {
      switch (e.kind) {
        case "text":
          if (e.text) f.append(el("li", "", el("div", "line", el("span", "who", t("Agent")), time(ev.t)), el("p", "said", e.text)));
          break;
        case "thinking":
          if (e.text) f.append(el("li", "thinking", el("details", "fold", el("summary", "", t("Thinking")), el("p", "said", e.text))));
          break;
        case "tool_call": {
          // Closed, a call shows its tool and its first text field (Bash's
          // command, Read's file); open, each field as written, without JSON's escapes.
          const input = e.input ?? "";
          const fs = fields(input);
          const first = fs?.find(([, , str]) => str)?.[1] ?? input;
          const body = fs ? fs.flatMap(([k, x]) => [el("span", "muted", k + ": "), x, "\n"]) : [input];
          const mark = el("span", "badge running pending", t("running"));
          const li = el("li", "tool", el("details", "fold call",
            el("summary", "", el("span", "who", e.name ?? ""), el("code", "", first.trim().split("\n", 1)[0]), mark, time(ev.t)),
            el("pre", "", ...body)));
          f.append(li);
          if (e.id) v.calls.set(e.id, { li, mark });
          break;
        }
        case "tool_result": {
          const text = e.text ?? "";
          const lines = text.trimEnd().split("\n");
          const sum = el("summary", "", !text ? t("Result, empty") : lines.length === 1 ? t("Result, 1 line") : t("Result, {n} lines", { n: lines.length }));
          if (e.error) sum.append(el("span", "badge error", t("error")));
          const res = el("div", e.error ? "result error" : "result", el("details", "fold", sum, el("pre", "", ...ansi(text))));
          if (text) res.append(el("pre", "peek", ...ansi(lines.slice(0, peekLines).join("\n") + (lines.length > peekLines ? "\n…" : ""))));
          const call = e.id && v.calls.get(e.id);
          if (call?.li.parentNode) { // not dropped from the top of the timeline
            call.li.append(res);
            call.li.hidden = !v.match(call.li);
            call.mark.remove();
            v.calls.delete(e.id);
          } else {
            f.append(el("li", "tool", el("div", "line", el("span", "who", t("Result")), time(ev.t)), res));
          }
          break;
        }
        case "usage": {
          const u = usage(e);
          p.use.textContent = u;
          p.use.hidden = !u;
          if (u) f.append(el("li", "", el("p", "muted small", u)));
          break;
        }
        default:
          if (!raw) f.append(el("li", "unknown", el("pre", "muted", ...ansi(ev.text ?? ev.line ?? ""))));
          raw = true;
      }
    }
  };

  // flush draws a step's out lines that came since the last frame: a finished
  // step sends all its lines at once, and the page is laid out once a frame.
  const flush = (p) => {
    const v = p.v;
    v.frame = 0;
    const lines = v.pending.slice(-maxLines);
    v.dropped += v.pending.length - lines.length;
    v.pending = [];
    const f = document.createDocumentFragment();
    for (const ev of lines) {
      const n = el("span", "", ...ansi(ev.text ?? ev.line ?? ""), "\n"); // a span a line, to drop the oldest
      n.hidden = !v.match(n);
      f.append(n);
    }
    v.lines.keep(() => {
      v.out.append(f);
      for (; v.out.childElementCount > maxLines; v.dropped++) v.out.firstElementChild.remove();
    });
    if (v.tl) {
      v.timeline.keep(() => { // in here, as a result goes under its call, which may be on the page
        const frag = document.createDocumentFragment();
        for (const ev of lines) entries(p, frag, ev);
        for (const n of frag.children) n.hidden = !v.match(n);
        v.tl.append(frag);
        while (v.tl.childElementCount > maxLines) v.tl.firstElementChild.remove();
      });
    }
    v.earlier.textContent = v.dropped === 1 ? t("1 earlier line not shown") : t("{n} earlier lines not shown", { n: v.dropped });
    v.earlier.hidden = !v.dropped;
    v.has = true;
    show(v);
    if (v.q) counted(v);
  };

  const add = (p, ev) => {
    const v = p.v;
    if (ev.type === "prompt") {
      v.text.textContent = ev.text ?? "";
      v.prompt.hidden = false;
    } else if (ev.type === "refused" || ev.type === "opened") {
      // An opened host is one the log-only host policy let through (CLR-341).
      const reason = ev.type === "opened" ? t("opened (log only)") : ev.reason;
      v.hosts.append(el("tr", "", ...[ev.host, reason, ev.method, ev.url].map((s) => el("td", "", s ?? ""))));
      v.refused.hidden = false;
    } else if (ev.type === "out") {
      // A hidden tab draws no frames: drop the oldest half once twice the kept lines wait.
      if (v.pending.push(ev) >= 2 * maxLines) v.dropped += v.pending.splice(0, maxLines).length;
      v.frame ||= requestAnimationFrame(() => flush(p));
    }
  };

  // A step's stream is open only while its panel is: opened, it reads the
  // events from the first line again; closed, its lines leave the page.
  const follow = (p) => {
    if (p.d.open && !p.stop) {
      p.stop = listen(base + "/steps/" + p.st.n + "/events", (ev) => add(p, ev), () => {
        if (p.v) cancelAnimationFrame(p.v.frame);
        const turn = turns.includes(p.st.kind);
        const v = view(turn, turn && parsed.includes(p.st.client));
        v.root.classList.toggle("live", p.running);
        p.v ? p.v.root.replaceWith(v.root) : p.body.append(v.root);
        p.v = v;
      });
    } else if (!p.d.open && p.stop) {
      p.stop();
      p.stop = null;
      cancelAnimationFrame(p.v?.frame);
      p.v?.root.remove();
      p.v = null;
    }
  };

  const panel = () => {
    const sum = el("summary");
    const err = el("p", "attention");
    const body = el("div", "more-body", err);
    const use = el("span", "fact"); // the latest usage its events reported
    use.hidden = true;
    const p = { d: el("details", "more", sum, body), sum, err, body, use, touched: false, stop: null, v: null, running: false };
    sum.addEventListener("click", () => { p.touched = true; });
    p.d.addEventListener("toggle", () => follow(p));
    return p;
  };

  const fill = (p, st, live) => {
    p.st = st;
    const facts = [st.agent, st.client, st.model].filter(Boolean);
    // The model the turn's output named, where it is not the one asked for; a
    // runner's own provider asks <provider>/<id> and is served <id> (CLR-417).
    const served = st.served_model, asked = st.model || "";
    if (served && served !== asked && served !== asked.slice(asked.indexOf("/") + 1)) facts.push(t("served by {model}", { model: served }));
    facts.push(new Date(st.start).toLocaleTimeString(locale), took(new Date(st.end || Date.now()) - new Date(st.start)));
    p.running = live && !st.end;
    p.sum.replaceChildren(el("span", "name", stepWords[st.kind] || st.kind), el("span", "fact", facts.join(" · ")), p.use, outcome(st.outcome, p.running));
    p.v?.root.classList.toggle("live", p.running); // shows the running mark of calls without a result
    p.err.textContent = st.error;
    p.err.hidden = !st.error;
  };

  // The steps' panels by number, kept across reads so an open one stays open.
  const panels = new Map();
  const render = (r) => {
    head(r);
    r.steps.forEach((st, i) => {
      let p = panels.get(st.n);
      if (!p) {
        panels.set(st.n, p = panel());
        $("steps").append(p.d);
      }
      fill(p, st, r.live);
      // The newest step is open and the others closed, until the user opens or closes one.
      if (!p.touched) p.d.open = i === r.steps.length - 1;
    });
    $("missing").hidden = true;
    $("steps-section").hidden = false;
  };

  // The containers' measurements, by name: the last keep within the last
  // period ms, kept while the page is, so a container back after a step goes on.
  const keep = 200, period = 10 * 60 * 1000;
  const history = new Map();
  const pct = (v) => (v < 10 ? v.toFixed(1) : Math.round(v)) + "%";

  // spark is a small graph of points [time, value] up to top, the period up
  // to end wide: x by time, so the minutes the page was hidden keep their width.
  const spark = (pts, end, top, label) => {
    const svg = (tag, attrs) => {
      const n = document.createElementNS("http://www.w3.org/2000/svg", tag);
      for (const k in attrs) n.setAttribute(k, attrs[k]);
      return n;
    };
    const x = (at) => (120 * (at - end + period) / period).toFixed(1);
    const xy = pts.map(([at, v]) => x(at) + "," + (29 - 28 * Math.min(v / (top || 1), 1)).toFixed(1)).join(" ");
    const s = svg("svg", { class: "spark", viewBox: "0 0 120 30", preserveAspectRatio: "none", role: "img", "aria-label": label });
    s.append(svg("polygon", { class: "area", points: x(pts[0][0]) + ",30 " + xy + " 120,30" }), svg("polyline", { class: "line", points: xy }));
    return s;
  };

  const row = (c, end) => {
    const h = history.get(c.name);
    const highCPU = Math.max(...h.map((m) => m.cpu));
    const highMem = Math.max(...h.map((m) => m.mem));
    const limit = c.memory_limit_bytes; // 0: docker gave none, the graph's top is the highest seen
    const cpu = el("div", "", el("div", "muted small", t("CPU")), el("div", "stat", pct(c.cpu_percent)),
      spark(h.map((m) => [m.t, m.cpu]), end, Math.max(100, highCPU),
        t("{name} CPU, last 10 minutes: now {now}, highest {high}", { name: c.name, now: pct(c.cpu_percent), high: pct(highCPU) })));
    const used = el("div", "stat", bytes(c.memory_bytes));
    const mem = el("div", "", el("div", "muted small", t("Memory")), used);
    if (limit) {
      const share = c.memory_bytes / limit;
      used.append(el("span", "muted small", " ", t("of {size}", { size: bytes(limit) })));
      if (share > 0.85) used.append(el("span", "near small", " ", t("near the limit")));
      const bar = el("div", share > 0.85 ? "meter warn" : "meter", el("span"));
      bar.setAttribute("role", "meter");
      bar.setAttribute("aria-label", t("{name} memory", { name: c.name }));
      bar.setAttribute("aria-valuemin", 0);
      bar.setAttribute("aria-valuemax", limit);
      bar.setAttribute("aria-valuenow", c.memory_bytes);
      bar.setAttribute("aria-valuetext", t("{used} of {size}", { used: bytes(c.memory_bytes), size: bytes(limit) }));
      bar.firstChild.style.width = Math.min(100, 100 * share) + "%";
      mem.append(bar);
    }
    mem.append(spark(h.map((m) => [m.t, m.mem]), end, limit || highMem,
      t("{name} memory, last 10 minutes: now {now}, highest {high}", { name: c.name, now: bytes(c.memory_bytes), high: bytes(highMem) })));
    return el("li", "", el("div", "name", c.name), cpu, mem);
  };

  // stats shows one event of the stats stream (Web 26): its containers, or its error.
  const stats = (ev) => {
    $("stats-error").textContent = ev.error ?? "";
    $("stats-error").hidden = !ev.error;
    $("ctrs").hidden = !!ev.error;
    $("stats-none").hidden = !!ev.error || ev.containers.length > 0;
    $("stats-none").textContent = t("No container runs now.");
    if (ev.error) return;
    const end = new Date(ev.time).getTime();
    for (const c of ev.containers) {
      const h = history.get(c.name) ?? [];
      h.push({ t: end, cpu: c.cpu_percent, mem: c.memory_bytes });
      while (h.length > keep || h[0].t < end - period) h.shift();
      history.set(c.name, h);
    }
    $("ctrs").replaceChildren(...ev.containers.map((c) => row(c, end)));
  };

  // The stats stream is open while the page shows a live run, so docker is
  // asked only then (decision 2026-11-26-local-web-page).
  let live = true, stopStats = null;
  const watch = () => {
    const on = live && visible();
    if (on && !stopStats) stopStats = listen("/api/runs/" + [project, issue].map(encodeURIComponent).join("/") + "/stats", stats);
    if (!on && stopStats) { stopStats(); stopStats = null; }
    $("containers").hidden = !live;
  };

  const load = () => fetch(base).then((r) => {
    if (r.status === 401) location.reload(); // the token was replaced: the daemon's answer says what to do
    if (r.status === 404) return null;
    if (!r.ok) throw new Error(r.statusText);
    return r.json();
  }).then((r) => {
    reachable(true);
    live = !!r?.live;
    watch();
    if (!r) {
      missing(t("This run is not on disk: it may have been deleted, or the link is wrong."));
      return;
    }
    render(r);
  }, () => reachable(false));

  if (!project || !issue || !run) {
    missing(t("This link does not name a run. Open one from Runs."));
    return;
  }
  const visible = () => document.visibilityState === "visible";
  load();
  setInterval(() => live && visible() && load(), 3000);
  document.addEventListener("visibilitychange", () => {
    watch();
    if (live && visible()) load();
  });
  // The browser closes the streams itself when the page is left; a page kept
  // for the back button gets them again from its open panels.
  addEventListener("pagehide", () => {
    panels.forEach((p) => { if (p.stop) { p.stop(); p.stop = null; } });
    if (stopStats) { stopStats(); stopStats = null; }
  });
  addEventListener("pageshow", (e) => {
    if (!e.persisted) return;
    panels.forEach(follow);
    watch();
  });
})();
