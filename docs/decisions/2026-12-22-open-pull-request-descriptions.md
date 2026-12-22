# Decision 2026-12-22-open-pull-request-descriptions

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Willem, answer 2A on CL-1107, and app decision 2026-12-22-pull-request-descriptions. Built in CLR-555, after 2026-12-22-pull-request-descriptions (CLR-554).

## Decision

1. **A publish that carries a `description` sets it on a pull request that is already open**, as the same body a new one gets: "Resolves REF in Cinderline.", a blank line and the description, redacted. Without one, the open pull request keeps its body.
2. **A person's own edits of the description on the forge are overwritten** at the next such publish. Accepted.
3. **A forge that refuses or fails the call does not fail the publish.** The step reports `published` as it would have and asks for the merge as before; the runner logs a warning without the description's text. The call is not tried again: the next publish that carries a description sets it.
4. **Only the body changes**, not the title, base, labels, reviewers or state.

Defaults of the build, which Willem can veto:

- **GitLab:** a line that starts with `/` gets a space before it, because GitLab runs quick actions such as `/close` and `/merge` in a description it updates (its `lib/gitlab/quick_actions/extractor.rb` and `app/services/issuable_base_service.rb`, read 2026-12-22). A new merge request's description is still sent as it is.
- **Bitbucket:** the runner reads the pull request first and sends its title and reviewers back with the description. Atlassian's older reference requires the title and says reviewers left out are removed; the current one says nothing of either, and reports of what it does differ. Not tried against Bitbucket itself.

## Reason

After a change request the description no longer matched the code. Rewritten at every publish that carries one, it always says what the branch holds now.
