# Contributing

## Local gates

`make ci` runs what CI's `lint`, `test`, and `race` lanes run: `go vet`,
`golangci-lint run`, gofumpt format check, `go mod tidy -diff`, the 500-line
`.go` cap, `go build`, the full test suite, and the race suite with the
coverage floor (90.0, may only rise). `make actionlint` mirrors the workflow
lint in CI's `actionlint` lane. Run `make ci` before every push. It needs
`golangci-lint` and `actionlint` on `PATH`; CI pins its own copies via the
reusable `eshu-hq/.github` workflow (`golangci-lint` v2.13.0, `actionlint`
1.7.12 with sha256 verification).

## CI lanes

`.github/workflows/ci.yml` is a thin caller over the pinned
`eshu-hq/.github/.github/workflows/go-collector-ci.yml` reusable workflow.
The `main` ruleset requires the caller's `ci-complete` check.
Conditions below are the PR-event path; on `push`, `schedule`, and
`workflow_dispatch` every lane except `shell` runs
(schedule = full lane sweep: `scheduled-findings` files per-scan issues
when `govulncheck` or `gosec` fails).

| Lane | Runs on a PR when |
| --- | --- |
| `changes` | Always (path filter; `lanes` consumes its outputs) |
| `lanes / lint` | Go sources, `misc` catch-all, workflow changes |
| `lanes / test` | Go sources, fixtures, shell scripts, `misc`, workflow changes |
| `lanes / race` | Go sources, `misc`, workflow changes (plus a coverage artifact and the floor check; excludes the fixtures/shell triggers `test` has) |
| `lanes / shell` | Shell script (`*.sh`) changes |
| `lanes / image` | `Dockerfile`/`.dockerignore`, Go sources, `misc`, workflow changes (build only, no push; asserts digest pins, the idle default posture, and the VERSION stamp) |
| `lanes / boundary` | Go sources, `misc`, workflow changes (SDK-telemetry-only build closure over `go list -deps`, `git diff --check`, import boundary tests) |
| `lanes / docs-check` | Default-on in the reusable workflow, including docs-only PRs (requires `AGENTS.md`, `docs/reference/telemetry.md`, `doc.go` per Go package, valid doc links) |
| `lanes / govulncheck` | Dependency changes (`go.mod`/`go.sum`), workflow changes; files an issue on scheduled failure |
| `lanes / gosec` | Go sources, `misc`, workflow changes; advisory on PRs, blocking on schedule, SARIF upload on non-PR events only |
| `lanes / actionlint` | Workflow changes |
| `ci-complete` | Always; fails on any needed job failure, passes on legitimate skips |

Docs-only PRs still run `docs-check` and stay mergeable through `ci-complete`.

## Coverage floor

The `race` lane fails below `coverage-floor` in `ci.yml` (90.0, matched by
`COVERAGE_FLOOR` in `Makefile` and enforced by
`TestCoverageFloorAndLintConfigParity`). The floor may only rise toward the
90% target as tests land. Never lower it, exclude packages silently, or
delete assertions to move the number.

## No static gates, no hidden debt

No gate compares the tree against a committed count, list, or
generated-parity file, except the 500-line cap on `.go` files. Lint runs on
the whole repo with no `--new-from-rev` window. Every exclusion in
`.golangci.yml` cites its reason and a linked open issue on the same
lines — currently there are no exclusions, so the rule holds vacuously.
