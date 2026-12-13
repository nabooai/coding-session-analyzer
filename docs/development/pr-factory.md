# Pull request factory

An agent opens a small, focused pull request. Continuous integration records one check, `ci-gate`. A maintainer reviews the diff and squash-merges it from the owner's account once that check is green.

## Opening the pull request

Branch from the latest `origin/master` and keep the branch to one logical change. The body says what changed, why, and how you checked it.

`ci-gate` is a job in [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml). It runs after the other pull-request jobs and fails if any of them failed or was cancelled. A skipped job does not fail the gate. A new job joins the gate by being added to that job's `needs` list. The check name is `ci-gate`.

## Review and merge

The maintainer reads the diff. After `ci-gate` is green, they squash-merge with the owner's account.

These changes get a careful human review every time, including when the gate is green:

- anything under `.github/`
- release, security, or licensing changes
- deletions of documentation

Leave GitHub's "Allow auto-merge" setting off (Settings, General, Pull Requests). Workflows in this repository do not merge pull requests.

## Recommended ruleset

Recommended for `master`. Turning it on is an owner decision. This repository's workflows do not create the ruleset.

- Require the status check `ci-gate`. In the ruleset picker it is listed as `CI / ci-gate` once this workflow has run.
- Block force pushes.
- Require a pull request before merging. The CI workflow runs on pull requests into `master`, so that requirement is what makes `ci-gate` apply.

Leave auto-merge off. The ruleset should not enable it.

## Jobs under the gate

| Job | What it runs |
|---|---|
| `server` | ruff and pytest |
| `client` | go vet and go test |
| `ui` | npm test, lint, and the production build |
| `e2e` | the hermetic harnesses: org, onboarding, landing, trial, plugin |
| `plugin` | the plugin client tests on Python 3.9, and `claude plugin validate` |
| `e2e-onprem` | the on-prem harness for the slim image and the image with Claude Code |
| `helm` | `server/helm/csa/ci/smoke.sh` |
| `quickstart-smoke` | a slim image built from this checkout, `server/image-smoke.sh`, the quickstart compose file, and `install.sh` |
| `links` | lychee on tracked Markdown and `docs-site/` |
| `docs` | `mkdocs build --strict`, the same build [`.github/workflows/docs.yml`](../../.github/workflows/docs.yml) publishes from `master` |
| `ci-gate` | every job above succeeded, or was skipped |
