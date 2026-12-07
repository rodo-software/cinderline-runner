# Decision 2026-12-07-vibe-tools-volume

- **Status:** Accepted
- **Date:** 2026-12-07
- **Source:** Willem on CLR-388, answer C (the runner's side of app decision 2026-12-07-mistral-vibe-client, CL-619).

## Context

Mistral Vibe's headless CLI (checked with 3.2.1) is a Python package on PyPI: Python 3.12 or later, and 97 pinned packages on Linux, one of them a bundled Rust binary (`vibe-rs`). The only binaries on its GitHub releases are `vibe-acp`, an editor-protocol server that runs no headless turn. Mistral publishes its wheels for glibc (manylinux) x86_64 and aarch64 only, no musl ones. The four other agent CLIs come from the tools volume and follow their vendors' releases (decision 2026-11-27-agent-cli-updates). The issue asked for Vibe "in the agent image".

The options were: A, Vibe installed in the default image's Dockerfile (smallest, default image only, bumped by hand); B, Vibe in the tools volume, pinned; C, Vibe in the tools volume, following its releases.

## Decision

1. **Tools volume, following releases (C).** Vibe lives in the tools volume next to the other CLIs, never in an image. The runner resolves Vibe's latest PyPI release, or `cinderline pin vibe VERSION`, at each update like the other clients, and it goes live once the check passes.
2. **How a release is resolved.** From PyPI's JSON of `mistral-vibe`: its `requires_dist`, each pinned with `==` (Vibe pins its whole tree), and for each package the release's wheel for CPython 3.14 on that arch on glibc, by its PyPI SHA-256: this Python's own build before a stable-ABI one before pure Python, then the oldest glibc. A requirement that is not one exact version, a marker other than `sys_platform`, `platform_python_implementation`, `implementation_name` or `extra` compared with `==` or `!=`, or a package without such a wheel refuses the release, and the live versions stay. A resolved release is kept in memory, so the hourly update asks PyPI only for the latest version until there is a new one.
3. **How it is installed.** The runner downloads a pinned standalone CPython (astral-sh/python-build-standalone, `PythonVersion` and `PythonBuild` in `internal/tools/pins.go`, checked by the release's SHA-256, pinned like Node) and every wheel, checked by hash, and unpacks the wheels on the host into its `site-packages` as pip would (purelib and platlib, other `.data` left out, nothing outside `site-packages`), with a script per `console_scripts` entry. Nothing from a wheel runs during the fill. A glibc set only; a musl image reports `vibe` as `missing_binary`.
4. **No pin in pins.go.** pins.go pins no Vibe: its wheel list is some hundred hashes per arch. A runner has Vibe from its first update that resolves and checks it, 5 minutes after start. A set without Vibe is valid, and a Vibe that fails its check is left out of the live set.

## Reason

Willem chose C over the recommended A: the option in which Vibe works as the other agent CLIs do, from the tools volume on any glibc image, a project's own included, and follows its vendor's releases without a hand bump.
