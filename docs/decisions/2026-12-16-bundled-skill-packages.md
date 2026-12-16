# Decision 2026-12-16-bundled-skill-packages

- **Status:** Accepted
- **Date:** 2026-12-16
- **Source:** Willem, CL-807 (app decision 2026-12-16-built-in-packages-from-the-app); built in CLR-450, after the contract change of CL-809.

## Decision

1. **A skill package with `bundle` comes from Cinderline.** The runner downloads its zip with `downloadSkillBundle` (`GET /skill-bundles/<sha256>`) into the bundle cache of library skills (`cachedBundle`), checks its size and SHA-256, and unpacks it with `internal/skillzip` under a library bundle's caps and path rule, except that a `SKILL.md` at the root is allowed: the zip is the package's root.
2. **Never fetched from a git host.** Its `url` is never fetched, and nothing falls back to it: a download or a check that fails makes the entry `failed`, and the run goes on without it.
3. **Never refused for the host policy.** Under `log`, `consent` and `strict` alike it loads without an `allow_skills` entry; `refused_strict` stays for entries without `bundle`. `cinderline allow-skill` and `allow_skills` are unchanged and serve catalog packages; an existing entry for a built-in package is left alone and no longer matters.
4. **Checked first.** `bundle.sha256` is 64 lower-case hex and `bundle.size` from 1 byte to 8 MiB before either becomes a path or a URL. An entry with `bundle` and a `path` or `downloads`, which the app never sends, is `failed`.
5. **Loaded as a fetched package.** The unpacked files are copied, with no network, into a shared package volume named from the hash (`tools.BundleVolume`), filled once behind the same lock and `complete` marker, listed by the same check and tidied after 30 days unused like any package volume. A client sees it as it sees a fetched package: read-only at `/skills/<name>` in every turn, not the check, with its modes (`0755` for a file the zip marks executable, else `0644`). A second run of the hash downloads and unpacks nothing.

This amends 2026-11-26-skill-package-fetch and point 6 of 2026-11-28-skill-downloads for entries with `bundle`.

## Reason

Willem decided (CL-807) that built-in packages (ponytail, mattpocock-skills) are always allowed, strict included, and that the runner takes their files from the web app and from nowhere else. Their files then come from Cinderline's own API to the runner process, as a library skill's bundle does, never from a third host, so strict host blocking has nothing to guard; and a strict runner no longer needs `cinderline allow-skill` before a built-in package works.
