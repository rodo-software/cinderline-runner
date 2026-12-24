# Decision 2026-12-24-nested-repositories-as-files

- **Status:** Accepted
- **Date:** 2026-12-24
- **Source:** Willem, answer "A: as proposed" on finding 28 of audit CLR-556 (CLR-588).

## Decision

1. **The runner commits the files of a repository inside the clone as normal files**, without its git history: one an agent made with `git init`, `git clone` or `git worktree add`, also inside another one.
2. **A submodule listed in the clone's `.gitmodules` stays a link**, with everything in it.
3. **A link the agent committed itself is replaced by the files**, as long as its folder holds anything. A link with an empty folder stays: there is nothing to put in its place.
4. Files the project's `.gitignore` leaves out stay out, and so does a repository in an ignored folder.

## Reason

`git add --all` commits such a repository as a link (mode `160000`) without its files and without a warning, and fails when it has no commit, which blocked every later run of the issue.

## How

- **The nested `.git` stays in the clone.** A session continues in the same clone, so a later turn or the check command may still use the repository, and its history is nowhere else. It is not committed, so a fresh clone has the files only.
- Git takes a folder for a repository of its own only while the index holds nothing in it. Before `git add --all` the runner puts one entry for a file that does not exist in each (`nestedAsFiles` in `internal/workspace`); the add takes it out again and adds the files.
- Git finds the repositories itself (`git ls-files --others`), so symlinks and ignored folders are treated as for any other file, and no git runs in a nested repository. The check for unresolved conflicts before the commit no longer runs `git status` in one either.
- All of an agent's work is saved through `Commit`, so this covers every place. The push scan and the CI files check read the commits and see the files as any other.
- Undoing a merge (`Reset`) now also deletes an untracked repository, such as one the resolver left: the next commit would otherwise take its files.

## Known limits

- **A worktree the agent left in the clone is committed as files too**, which is a copy of the project, unless its folder is ignored.
- A repository without any file to commit blocks no commit, but `git status` keeps showing it, so the clone does not count as clean: a kept session is not continued, and a resolved merge is not accepted until the undo has removed the repository.
- The runner's `git status` (`Clean`, `Changed`) still runs git in a submodule, or in a link the agent committed itself until the next commit replaces it: point 4 of [2026-12-16-runner-git-in-clones](2026-12-16-runner-git-in-clones.md).
- A commit the agent made with a link in it stays in the branch's history; the next commit replaces the link.
