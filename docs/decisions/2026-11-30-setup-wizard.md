# Decision 2026-11-30-setup-wizard

- **Status:** Accepted
- **Date:** 2026-11-30
- **Source:** Willem's specs on CLR-327 and question 4, answer A (feature "First-run setup on macOS"); built in CLR-332; step 2 in CLR-336. The later setup tickets add to this record.

## Decision

1. **The welcome.** While the runner has no project, the Overview shows a welcome first: what the runner is and what the setup does, in two plain sentences, and one button to the setup. It is shown while the status lists no project; no "seen" flag is stored.
2. **The setup** is one page, `setup.html`, with four steps, one shown at a time: Docker, Models, Project, Done. It shows which step the user is on, and has Back and Continue. Settings links to it.
3. **Every step can be passed** without finishing it.
4. **No stored progress.** The setup keeps nothing of its own, in the browser or in the config: each step shows the runner's real state, so opening it again shows what is done.
5. **Step 1, Docker,** shows Docker's live state from the runner's status (decision 2026-11-30-runner-starts-without-docker), each state with its own sentence for someone who has never used Docker, and turns to fine by itself when the runner sees Docker, without a reload. Steps 3 and 4 say in one sentence what they are for and link to where it is done today (Projects' Add project, the Overview) until their own tickets fill them.
6. **Step 2, Models (CLR-336).** In plain words: the runner works with AI coding tools, each needs an API key or a subscription sign-in, one is enough to start, and all of it can be changed later in Settings. Then a card per client (Claude Code, Codex, Gemini CLI, OpenCode) with its state, "Key set", "Signed in" or "Not set up" (the key first, as a turn takes it), a field for the runner's key with the key it takes, stored through `PUT /api/keys/CLIENT` and never shown again, and, for the clients of `client.RunnerLogins`, the sign-in folded under it: what it is for, then open Terminal, paste `login CLIENT` (with a Copy button), open the link and finish there (Gemini CLI: type `/quit` after "Authentication succeeded"), and that signing in replaces the key saved there while a key saved later wins again. Under the cards: these are used, and billed, by every project on the runner; a link to Providers for a model on the user's own machine. Nothing is required: Continue always works, and the step says, while no client is set up, that the runner cannot run an agent until one is.
   - **The sign-in is explained on the page and done in Terminal,** an assumption of the spec from Willem's "an easy explanation" and decision 2026-11-26-local-web-page: the page cannot answer a CLI's sign-in. While the step is shown (and the browser tab is), the page asks `GET /api/signins` every 4 seconds, so a sign-in shows without a reload; the keys are read on opening, after a save and when a sign-in changes (a runner's login deletes that client's key), not on every ask, as reading them reads the keychain.
   - **Keys are not tested** against the provider, as `key set` does not test them.
   - **Providers are a link only:** no provider form in the setup.
7. The page's look holds (decision 2026-11-27-web-look); the welcome is drawn in a thin rule, as what a new user needs. The welcome and the setup are written for a new user: short sentences, no jargon without a few words that explain it.

## Reason

Nothing greeted a new user: the Overview with no projects said "No projects yet." Willem's specs ask for a page that greets new users and a friendly setup, as frictionless and unintimidating as possible. Showing the real state instead of stored progress keeps the setup true when something is done or undone elsewhere.
