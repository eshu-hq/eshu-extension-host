# AGENTS.md — eshu-extension-host

Standalone Eshu extension host: claims collector work from the
workflow claim plane, runs one collector child per claim over stdio,
commits and completes. Dark (health-only) by default.

## Read first

- [README.md](README.md) — what this is, protocol boundary, quick start.
- [docs/configuration.md](docs/configuration.md) — flags, env vars, cutover gate.
- [docs/contracts.md](docs/contracts.md) — claim contract, `v1alpha1`–`v1alpha4` boundary.
- [docs/reference/telemetry.md](docs/reference/telemetry.md) — metrics, spans, logs, stderr relay.
- [CONTRIBUTING.md](CONTRIBUTING.md) — local gates and CI lanes.

## Hard rules

- Dark by default: never enable claims implicitly. `--claims-enabled`
  or a Go true spelling of `ESHU_EXTENSIONHOST_CUTOVER_ENABLED` only.
- Never touch Eshu core internals: no `github.com/eshu-hq/eshu/...`
  imports, no database/graph drivers, no parsers, no cross-collector
  imports. The only external Go surface is
  `eshu-sdk/{otel,collector,runtimecontract,workflowv1}` plus the OTEL and
  Prometheus client APIs (`cmd/extension-host/boundary_test.go` and
  the CI `boundary` lane enforce this; widening needs a deliberate,
  reviewed edit to both).
- Never emit wire `trace_context` in the child JSON request on any
  protocol version (`v1alpha1`–`v1alpha4`): pre-v0.5.0 satellites
  strict-decode with `DisallowUnknownFields()` and reject it. Trace
  propagation is `TRACEPARENT`/`TRACESTATE` env-only for every child.
- Keep every `.go` file ≤ 500 lines; new helpers go in dedicated files.
- MIT SPDX header on every Go file; no AI attribution anywhere.
- Numbers/allowlisted constants only from child stderr; never relay a
  raw satellite string; keep `redactSecrets` on every failure excerpt.
- Preserve `/healthz` `"mode":"dark"` and `/metrics`
  `extension_host_claims_enabled 0` in dark mode (image CI asserts both).

## Working loop

1. TDD: failing test first, then the smallest fix.
2. `make ci` — vet, golangci-lint, gofumpt, tidy, 500-line cap, build,
   tests, race with the 90.0% coverage floor. Also `gosec ./...` and
   `git diff --check`.
3. Every Go package keeps `doc.go` and `README.md` current
   (CI `docs-check` enforces them plus this file and
   `docs/reference/telemetry.md`).
4. Self-review the full diff before pushing; push a feature branch,
   never `main`.
