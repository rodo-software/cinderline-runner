# Decision 2026-12-07-empty-repository

- **Status:** Accepted
- **Date:** 2026-12-07
- **Source:** Willem, answer A on CL-620; built in CLR-391.

## Decision

1. **An empty repository gets an empty root commit on its base.** Every run, team or Project Manager, first lists the forge's branches (`git ls-remote --heads`) once its base branch is known, before its environment or clone is prepared. When the repository has no branch at all, the runner pushes one empty root commit to the base branch: message "Initial commit", author and committer `cinderline runner` with the runner's address, the empty tree, without force. Then the run goes on as usual: the agent's first files land on `cinderline/<REF>` and reach the base through a normal pull request that a person reviews. The log says so at info.
2. **Never in a repository with history.** A repository with the base does nothing more. One with branches but without the base gets no commit: the run does not start, with the sentence "the base branch X does not exist in the repository; push it, or set another base branch on the project in Cinderline".
3. **A refused push.** A push refused while the base has since appeared (someone pushed meanwhile) is fine, and theirs stays. One refused while the base is still missing (a protected branch, say) means the run does not start, with a sentence that tells the person to push a first commit to the base themselves.
4. **Left as they are.** A forge that names no default branch for an empty repository (Bitbucket may answer `mainbranch: null`) keeps the error that asks for a base branch on the project. An empty repository with environment `docker` still fails, as its compose file is read from the base.

## Reason

Every later step (the base merge, the CI files guard, the pull request) assumes the base exists, so one empty commit makes the rest work unchanged. A project whose repository had no commits never ran, and the only sign was a "missing branch" line in the verbose log. Pushing the agent's own first commit straight to the base was rejected because it skips review.
