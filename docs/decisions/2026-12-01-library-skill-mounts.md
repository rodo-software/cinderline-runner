# Library skills: written per run, mounted read-only beside the packages, loaded on strict runners too

- **Status:** Accepted
- **Date:** 2026-12-01
- **Source:** Willem, issue CL-547 (answer 4: a library skill is one `SKILL.md`, sent inline, found as a skill file by every turn), feature "Own skills on projects and prompts"; the runner's side of the app's decision `2026-12-01-library-skills` (CL-549), built in CLR-347. Point 5 is the assumption stated to Willem with CL-547's question 4 and not vetoed. Points 2 to 4, 6 and 7 are the implementation's choices in CLR-347, open to Willem's veto in its review.

## Decision

1. **Checked first.** Each entry of the job's `library_skills` is checked against the contract before its name becomes a path or an argument: `name` with a package's rules (lower-case letters and digits with single hyphens, at most 64), `text` at most 106,241 characters. An entry that fails is `failed` and the run goes on. Only the first 10 are used, and a repeated name is `failed`. The runner counts the text's characters and otherwise never reads, changes or logs it.
2. **Written per run, on the host.** Each text is written unchanged as `skills/<name>/SKILL.md` in `<state>/library-skills/<project>/<REF>/` (folders 755, files 644, for the container's agent user). That folder is outside the clone and is no volume, so nothing is fetched and nothing is shared between runs. It is emptied before it is written and removed when the run ends, also after a stop. A daemon that crashed mid-run leaves it until that issue's next run empties it.
3. **Mounted read-only at `/library_skills`** (`workspace.LibrarySkillsPath`) in every turn of the run: the orchestrator's, the workers' and the Merge Resolver's. The check does not get it. The underscore is in no package's name, so no package can share the folder or the Claude Code plugin name it gives.
4. **Loaded as plain skills per client**, the way a package without a manifest is loaded (2026-11-26-skill-package-mounts):
   - **Claude Code:** one more `--plugin-dir /library_skills`. Claude Code names the plugin after the folder, so the skills are `library_skills:<name>`.
   - **Codex:** the folder's `skills/` is bound at `$CODEX_HOME/skills/library_skills`, in the same tmpfs as the packages.
   - **Gemini CLI:** one bind per skill at `$GEMINI_CLI_HOME/.agents/skills/<name>`.
   - **OpenCode:** `/library_skills/skills` is added to `skills.paths`, first.
5. **Strict runners load them.** A library skill is text from Cinderline, as the prompt is, and the runner fetches nothing for it. So a runner with `strict_hosts` on loads library skills without `cinderline allow-skill`, which stays for packages only, and a package without an allowance is still `refused_strict`.
6. **The clash rule.** A library skill named as a package loads beside it: they are in different folders, and Claude Code sees two plugins. A library skill named as a *skill* of a package:
   - **Claude Code and Codex** load both: Claude Code namespaces skills by plugin, and Codex lists both by path.
   - **Gemini CLI** loads the package's. The library skill is left out of Gemini CLI turns, as a later package's clashing skill folder is.
   - **OpenCode** keeps one skill per name, the one from the last path. With the library path first, it too keeps the package's.

   The run logs such a library skill once, with the package's name. It still reports the skill `loaded`, as the other clients load it.
7. **Reported in `workspace.library_skills`** of the run's `next` requests, the first one included, as `workspace.skills` is: one `{name, state}` per skill the job named, `loaded` (written and mounted) or `failed`. The list is cut to the contract's limits, as that one is: at most 10 entries, names of at most 64 characters. So an 11th entry is `failed` and logged but left out of the report, which the app would otherwise refuse.

## Reason

A library skill is a person's own `SKILL.md`, with no repository to fetch and no code to vet. Writing it per run keeps edits live from the next run, keeps it out of the clone and the pull request, and needs no volume to tidy. Loading it the way a package's plain skills load means no client needs anything new. The folder name packages cannot have keeps the two kinds of skill from overwriting each other.

## Checked

With the CLIs in this repository's tools volume on 2026-12-01 (Claude Code 2.1.331, Codex 0.172.0, OpenCode 1.19.6) and folders laid out as the mounts lay them out:

- **Claude Code:** `--plugin-dir` on a folder named `library_skills`, without a manifest, loaded `library_skills:review` beside a package's `review:review`. Both descriptions reached a fake model.
- **Codex:** `codex debug prompt-input` listed both `review` skills, from `skills/library_skills/review` and `skills/review/review`.
- **OpenCode:** `opencode debug skill` listed one `review`, the later path's.

Gemini CLI was not run: it gets the same one-folder-per-skill mounts as a package's plain skills.
