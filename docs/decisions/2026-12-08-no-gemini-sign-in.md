# Decision 2026-12-08-no-gemini-sign-in

- **Status:** Accepted
- **Date:** 2026-12-08
- **Source:** Willem, answer B on CLR-394. Amends 2026-11-30-runner-wide-credentials (points 8 and 11 for Gemini CLI) and CSR-58's decision B (Gemini CLI signs in with Google).

## Decision

1. **Gemini CLI has no sign-in in the runner.** Its only credentials are a Gemini API key or a Vertex AI express-mode key (`key set gemini`, the project's or the runner's). `login gemini`, with or without `--project`, is refused before any Docker call, saying why and naming `key set gemini`. `client.RunnerLogins` is Claude Code and Codex.
2. **An earlier Gemini sign-in is ignored.** An `oauth_creds.json` on a project's state volume or on `cinderline-signin-gemini` is no credential: it is not checked, and without a key Gemini CLI is reported `missing_credential` and no Gemini client is built, as for Mistral Vibe. The files and the volume stay until `remove` or `uninstall`; nothing deletes them on update.
3. **What went with it:** the `oauth-personal` settings and the Google sign-in hosts (`cloudcode-pa.googleapis.com`, `oauth2.googleapis.com`) of a turn without a key; the runner's sign-in mount of Gemini CLI and the copy of its cached Google account (`google_accounts.json`, Willem on CLR-335); the sign-in steps on the Setup page and in Settings.
4. **Antigravity CLI is a separate, paused issue.** Google names it as the replacement for subscriptions; adding it as a client is a feature of its own (a new pin, its own output parser and sign-in, its hosts, a smoke check), not part of this fix.

## Reason

Since 2026-06-18 Google no longer serves Gemini CLI on the "Gemini Code Assist for individuals", Google AI Pro and Google AI Ultra tiers: the sign-in ends with "This client is no longer supported for Gemini Code Assist for individuals" (UNSUPPORTED_CLIENT), whatever the CLI's version or settings. Code Assist Standard and Enterprise still work but need `GOOGLE_CLOUD_PROJECT`, which the runner never set. So the sign-in could no longer succeed for the runner's users, and keeping it only showed "Signed in" for a credential every turn would fail on. Rejected: changing only the texts (C), which keeps that misleading state.
