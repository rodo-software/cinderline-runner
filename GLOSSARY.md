# Glossary

The runner's domain terms, as code, issues and decisions use them.

**Code** (of a runner message): what a sentence the runner composes for a person is, such as `push_failed`, sent beside its English text so the app can say it in the reader's language (decision 2026-12-01-runner-text-codes).

**Runner-wide credential**: an API key or a sign-in stored for the runner, used by every project without its own (decision 2026-11-30-runner-wide-credentials).

**Values** (of a runner message): the named parts of its code's sentence, strings and numbers, such as the branch and git's own words of a failed push (decision 2026-12-01-runner-text-codes).

**Setup**: the page's four steps for a new user: Docker, Models, Project, Done (decision 2026-11-30-setup-wizard).

**Welcome**: the Overview's panel while there is no project, with a button to the Setup (decision 2026-11-30-setup-wizard).

**Auto-update**: the runner installing a new release by itself when nothing runs; on unless `auto_update` is `"off"` (decision 2026-12-05-auto-update).

**Behind**: a runner whose version is lower than the latest release it saw (decision 2026-12-05-auto-update).
