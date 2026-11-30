// The setup: walks setup.html's four steps with Back and Continue, and draws
// Docker's state from /api/status/stream into step 1, live. It keeps no
// progress: each step shows the runner's real state (decision 2026-11-30-setup-wizard).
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
})();
