# Decisions

[current.md](current.md) says what is decided for the runner now, one rule per line with its sources. It and the dated records next to it are binding.

[archive/](archive/) holds the records whose rules current.md carries, unchanged, with the review notes of the first fold on 2026-11-17. It is history and not binding: a decision named in a code comment is a file there, and current.md wins where they differ.

## Adding a decision

Record every decision Willem makes, with its reason, as a new file next to current.md named `YYYY-MM-DD-topic.md`, and refer to it as `decision YYYY-MM-DD-topic`. Each record has: Status, Date, Source (who decided, which issue), Decision, Reason. Records in the Cinderline app repository are referred to by their name there; they are not copied here.

A record is folded and archived once it is built: each binding point goes into current.md in one or two lines with the record's name, only what holds now, and the record moves unchanged into archive/. It stays next to current.md only while an open issue still implements it or it holds detail current.md cannot carry in a few lines.

## Dated records in force

- [2026-11-16-runner-protocol-v2](2026-11-16-runner-protocol-v2.md): the runner API contract, the same record in both repositories, with [`docs/runner-api/openapi.yaml`](../runner-api/openapi.yaml). Kept for its detail.
- [2026-11-17-push-scan](2026-11-17-push-scan.md): the push scan, and the contract change the app makes first. Kept until the app has made that change and the contract is copied here.
- [2026-11-26-local-web-page](2026-11-26-local-web-page.md): the runner's local web page. Folded into current.md; archived once CLR-312, the last `Web NN` issue, is merged.
- [2026-11-27-web-look](2026-11-27-web-look.md): the look of that page, which amends its "follows Syncthing" line. Folded into current.md; archived with it.
- [2026-11-27-agent-cli-updates](2026-11-27-agent-cli-updates.md): the agent CLIs follow their vendors' releases (CLR-317). Folded into current.md; archived once CLR-317 is merged.
- [2026-11-28-skill-downloads](2026-11-28-skill-downloads.md): a skill package's downloads (CLR-318). Kept until the app has added `downloads` to its contract and it is copied here.
- [2026-11-28-web-remove-project](2026-11-28-web-remove-project.md): removing and renaming a project from the page (CLR-302). Kept with 2026-11-26-local-web-page.
- [2026-11-28-update-restart](2026-11-28-update-restart.md): the daemon re-execs itself after an update from the page (CLR-303). Kept with 2026-11-26-local-web-page.
- [2026-11-28-stopped-page-service](2026-11-28-stopped-page-service.md): the stopped panel names the command that starts the installed service (CLR-310). Kept with 2026-11-26-local-web-page.
- [2026-11-28-settings-sections](2026-11-28-settings-sections.md): the Settings page's menu of sections (CLR-321), which amends the one column of 2026-11-27-web-look. Folded into current.md; kept with 2026-11-26-local-web-page.
- [2026-11-28-provider-cards](2026-11-28-provider-cards.md): the Providers page as cards, one per provider, with the Add form in a dialog (CLR-322), which amends the unboxed look of 2026-11-27-web-look. Folded into current.md; kept with 2026-11-26-local-web-page.
- [2026-11-28-output-colours](2026-11-28-output-colours.md): a step's output in its colours, and its filter (CLR-323), which amends the colour rule of 2026-11-27-web-look for output. Folded into current.md; kept with 2026-11-26-local-web-page.
- [2026-11-30-runner-starts-without-docker](2026-11-30-runner-starts-without-docker.md): the page comes up whatever Docker's state is, and the projects wait for Docker (CLR-328), which replaces 2026-11-08-docker-prereq for `service install` and `run`. Folded into current.md; archived once CLR-328 is merged.
- [2026-11-30-runner-wide-credentials](2026-11-30-runner-wide-credentials.md): model keys and sign-ins for the whole runner, and the order of the four places (CLR-329), which replaces "model keys are per project" of 2026-11-10-model-keys as the default. Folded into current.md; kept until the sign-in tickets have added to it.
- [2026-11-30-setup-wizard](2026-11-30-setup-wizard.md): the Overview's welcome while there is no project, and the Setup page's four steps (CLR-332). Folded into current.md; kept until the later setup tickets have added to it.
- [2026-11-30-runner-verifies-merge](2026-11-30-runner-verifies-merge.md): the runner's own check decides a resolve step, no marker in the agent's message is read (CLR-346), which replaces the "Blocked" report of 2026-11-07-solo-team-resolves-merge-conflicts. Folded into current.md; archived once CLR-346 is merged.
- [2026-12-01-library-skill-mounts](2026-12-01-library-skill-mounts.md): a job's library skills, each one `SKILL.md` from Cinderline, written per run on the host, mounted read-only at `/library_skills` beside the packages and loaded as plain skills per client, also on strict runners; a package's skill of the same name wins where a client keeps one per name (CL-547, CLR-347). Folded into current.md; archived once CLR-347 is merged.
- [2026-12-04-docker-watched](2026-12-04-docker-watched.md): Docker watched for good, started once per outage, and loops that poll without taking work while it is down (CLR-352, CL-542), which replaces point 3 of 2026-11-30-runner-starts-without-docker. Folded into current.md; archived once CLR-352 is merged.
- [2026-12-04-github-merge-method](2026-12-04-github-merge-method.md): on GitHub, merge with the first method the repository allows, squash first (CLR-354). Folded into current.md; archived once CLR-354 is merged.
- [2026-12-04-github-merge-without-protection](2026-12-04-github-merge-without-protection.md): on a GitHub base branch without protection, wait 30 seconds and for the checks, then merge directly (CLR-355), which replaces "GitHub needs a protected base branch with required checks". Folded into current.md; archived once CLR-355 is merged.
- [2026-12-04-github-merge-right-after-push](2026-12-04-github-merge-right-after-push.md): "clean status" on the first merge request after the push merges nothing at once; the runner waits and checks as without protection (CLR-356), which amends 2026-12-04-github-merge-without-protection. Folded into current.md; archived once CLR-356 is merged.
- [2026-12-04-sign-in-again](2026-12-04-sign-in-again.md): Settings shows the command that signs the runner in also while it is signed in (CLR-357), which amends the Settings line of 2026-11-30-runner-wide-credentials. Folded into current.md; archived once CLR-357 is merged.
- [2026-12-04-hide-system-messages](2026-12-04-hide-system-messages.md): an agent turn's timeline hides the lines its parser does not know until "Hide system messages" is turned off (CLR-358), which amends the raw lines of 2026-11-26-local-web-page. Folded into current.md; archived once CLR-358 is merged.
- [2026-12-04-hide-tool-calls](2026-12-04-hide-tool-calls.md): an agent turn's timeline also hides its tool calls until "Hide tool calls" is turned off, and a call shows its first text field instead of its JSON (CLR-361). Folded into current.md; archived once CLR-361 is merged.
- [2026-12-04-debug-mcp](2026-12-04-debug-mcp.md): the debug MCP server on the page's listener, its own bearer token made only by `cinderline debug-mcp`, four read-only tools over the transcripts and the log, and the step times the transcript keeps for them (CLR-359), which amends the Access section of 2026-11-26-local-web-page. Folded into current.md; archived once CLR-359 is merged.
- [2026-12-05-github-actions-fallback](2026-12-05-github-actions-fallback.md): on a 403 for GitHub's check runs, read the head's Actions jobs instead (CLR-365). Folded into current.md; archived once CLR-365 is merged.
- [2026-12-01-runner-text-codes](2026-12-01-runner-text-codes.md): a code and values beside each text of a step's report the runner composes, the text kept as the fallback (CLR-344, CLR-345, CL-506 answer 3). Folded into current.md; archived once CLR-345 is merged.
- [2026-12-05-check-command-on-the-step](2026-12-05-check-command-on-the-step.md): the check runs its step's `check_command`, else the run's from the start (CLR-364, app decision 2026-12-05-check-step-carries-the-command). Folded into current.md; archived once CLR-364 is merged.
