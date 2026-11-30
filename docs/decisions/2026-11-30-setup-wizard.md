# Decision 2026-11-30-setup-wizard

- **Status:** Accepted
- **Date:** 2026-11-30
- **Source:** Willem's specs on CLR-327 and question 4, answer A (feature "First-run setup on macOS"); built in CLR-332. The later setup tickets add to this record.

## Decision

1. **The welcome.** While the runner has no project, the Overview shows a welcome first: what the runner is and what the setup does, in two plain sentences, and one button to the setup. It is shown while the status lists no project; no "seen" flag is stored.
2. **The setup** is one page, `setup.html`, with four steps, one shown at a time: Docker, Models, Project, Done. It shows which step the user is on, and has Back and Continue. Settings links to it.
3. **Every step can be passed** without finishing it.
4. **No stored progress.** The setup keeps nothing of its own, in the browser or in the config: each step shows the runner's real state, so opening it again shows what is done.
5. **Step 1, Docker,** shows Docker's live state from the runner's status (decision 2026-11-30-runner-starts-without-docker), each state with its own sentence for someone who has never used Docker, and turns to fine by itself when the runner sees Docker, without a reload. Steps 2 to 4 say in one sentence what they are for and link to where it is done today (Settings' Model keys, Projects' Add project, the Overview) until their own tickets fill them.
6. The page's look holds (decision 2026-11-27-web-look); the welcome is drawn in a thin rule, as what a new user needs. The welcome and the setup are written for a new user: short sentences, no jargon without a few words that explain it.

## Reason

Nothing greeted a new user: the Overview with no projects said "No projects yet." Willem's specs ask for a page that greets new users and a friendly setup, as frictionless and unintimidating as possible. Showing the real state instead of stored progress keeps the setup true when something is done or undone elsewhere.
