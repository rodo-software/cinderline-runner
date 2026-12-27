# Decision 2026-12-27-bitbucket-live-check

- **Status:** Accepted
- **Date:** 2026-12-27
- **Source:** Willem, on CL-1358. Built in CLR-623.

## Decision

1. **A live check runs every call the runner makes to Bitbucket against a real repository.** It is the Go test `TestBitbucketLive` in `internal/workspace/bitbucket_live_test.go`. It uses the runner's own forge code, and git with the runner's own askpass script, without Docker.
2. **Willem runs it by hand, with a token of his own.** It never runs in CI or in an issue's check. Without its two variables it skips.
3. **It has no build tag,** so every check compiles it, and its own logic is tested against a Bitbucket played on the same machine.
4. **It writes only to a repository made for it:** the file `bitbucket-pipelines.yml` on the default branch must have the line `# cinderline live check`. It works on a branch `live-check/<time>`, never on `cinderline/`, and at the end, also after a failure, it declines its pull requests and deletes that branch.
5. **A change of the Bitbucket code asks Willem in its report to run it** (`AGENTS.md`).

## Reason

Every other test plays Bitbucket with made-up answers, and nobody had used the runner on a real Bitbucket repository. The agent's container holds no credentials. In CI or in an issue's check, each issue would also depend on Atlassian and wait for real builds. A nightly job stays possible later.

## How to run it

```sh
BITBUCKET_TEST_REPOSITORY=https://bitbucket.org/WORKSPACE/REPO BITBUCKET_TEST_TOKEN=... go test -count=1 -timeout 30m -v -run TestBitbucketLive ./...
```

- It prints one line per step: PASS, FAIL with Bitbucket's answer, or SKIP when the step needs an earlier one that failed. The token is replaced by a marker.
- With `./...`, Go shows the lines only at the end. With `./internal/workspace` in its place they appear one by one.
- The compare page is printed with two addresses. The first is the one the runner makes, by branch, and works while the check runs. The second names the commit in place of the branch, for after the branch is deleted; whether Bitbucket still shows it then is not checked.
- Stopping it with Ctrl-C skips the clean-up. The next run uses a new branch, so what is left is only in the way of people.

The test repository's `bitbucket-pipelines.yml`, on its default branch, with Pipelines turned on. A commit that adds the file `FAIL_CI` fails its build:

```yaml
# cinderline live check
image: alpine:3
pipelines:
  default:
    - step:
        name: check
        script:
          - echo "live check log line"
          - test ! -f FAIL_CI
```
