// Add a project: the form goes to POST /api/projects as one request, then the
// page goes to the new project's page. A refusal shows the daemon's text at
// the field it names, or the form, which keeps its values but the tokens.
// Above it, the offer of a setup code, 1 or 24 hours (CLR-488).
(() => {
  const form = document.getElementById("add");
  let ids = [];
  const load = () => getJSON("/api/config").then((c) => {
    loaded();
    ids = (c.config.projects || []).map((p) => p.id);
  }, failed);
  load();
  setInterval(() => broken() && load(), 5000);

  // Without a repository, its fields and the CI reminder are hidden.
  const noRepo = form.elements.no_repository;
  const toggle = () => document.querySelectorAll("[data-repo]").forEach((d) => { d.hidden = noRepo.checked; });
  noRepo.addEventListener("change", toggle);
  toggle(); // a browser may restore the box checked

  listen("/api/status/stream", setupOffer(document.getElementById("offer"), true));

  form.addEventListener("submit", (e) => {
    e.preventDefault();
    addProject(e.submitter).then((ok) => ok && added(ids).then((p) => location.assign(p ? projectHref(p) : "/projects.html"),
      () => location.assign("/projects.html")));
  });
})();
