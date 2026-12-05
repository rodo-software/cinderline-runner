# Glossary

The runner's domain terms, as code, issues and decisions use them.

**Code** (of a runner message): what a sentence the runner composes for a person is, such as `push_failed`, sent beside its English text so the app can say it in the reader's language (decision 2026-12-01-runner-text-codes).

**Runner-wide credential**: an API key or a sign-in stored for the runner, used by every project without its own (decision 2026-11-30-runner-wide-credentials).

**Values** (of a runner message): the named parts of its code's sentence, strings and numbers, such as the branch and git's own words of a failed push (decision 2026-12-01-runner-text-codes).

**Setup**: the page's four steps for a new user: Docker, Models, Project, Done (decision 2026-11-30-setup-wizard).

**Welcome**: the Overview's panel while there is no project, with a button to the Setup (decision 2026-11-30-setup-wizard).

**Auto-update**: the runner installing a new release by itself when nothing runs; on unless `auto_update` is `"off"` (decision 2026-12-05-auto-update).

**Behind**: a runner whose version is lower than the latest release it saw (decision 2026-12-05-auto-update).

**Runner instance**: one running process of the runner, named by the random id it makes at start (decision 2026-12-05-one-active-runner).

**Active instance**: the runner instance Cinderline serves for a runner token; every other one gets `423` while it is online (decision 2026-12-05-one-active-runner).

**Standing by**: a runner instance refused with `423`, which starts nothing and polls until it takes over (decision 2026-12-05-one-active-runner).

**Leaving poll**: the last request of a project on a clean stop or `remove`, a poll with only `leaving: true`, which frees the runner token at once (decision 2026-12-05-one-active-runner).
