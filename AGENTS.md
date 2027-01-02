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

## Shared Dependencies & Anti-Duplication (eshu-sdk & eshu-parser)

- **Current shared modules in `go.mod`:** `github.com/eshu-hq/eshu-sdk/collector`, `github.com/eshu-hq/eshu-sdk/otel`, `github.com/eshu-hq/eshu-sdk/runtimecontract`, `github.com/eshu-hq/eshu-sdk/workflowv1`.
- **Pull as needed — never add unused deps, never reinvent:** only add a module to `go.mod` when this repository actually needs that capability, and consume the canonical module instead of writing local substitutes:
  - OpenTelemetry, Prometheus, W3C trace propagation, canonical stderr JSON logs (sanitized OTEL SDK errors): `github.com/eshu-hq/eshu-sdk/otel` (`BootstrapService`, `BootstrapCollector`)
  - Collector stdio protocol, `cli`, `result`, paging, streaming, scope cursors, SSRF HTTP transport, URL/value redaction, conformance: `github.com/eshu-hq/eshu-sdk/collector` (and `eshu-sdk/collectorpack` for declarative HTTP packs)
  - Typed fact payloads, JSON Schemas, `StableID`, `docfacts`, fixtures: `github.com/eshu-hq/eshu-sdk/factschema`
  - Shared runtime/auth, truth, scope, query contracts, telemetry constants, `redact`, `exactdeadcode`: `github.com/eshu-hq/eshu-sdk/runtimecontract`
  - `{data, truth, error}` wire envelopes, `httpwire.EnvelopeMIME`, `resultshape`, `codegraph` DTOs: `github.com/eshu-hq/eshu-sdk/wirecontract` (never deprecated `eshu-sdk/apicontract`)
  - Pure-Go analysis engines (`cfg`, `taint`, `summary`, `valueflow`), fingerprints, TOML/manifest/Terraform classifiers & provider schemas: `github.com/eshu-hq/eshu-sdk/parsercontract`, `github.com/eshu-hq/eshu-sdk/terraformschema`
  - Full tree-sitter/HCL/IaC/Dockerfile/lockfile/SCIP parsing (requires CGO): `github.com/eshu-hq/eshu-parser`
  - Rule packs, extension registry index, alpha reducer plugins, `workflow.v1` protocol: `eshu-sdk/rulepack`, `eshu-sdk/registry`, `eshu-sdk/reducer`, `eshu-sdk/workflowv1`
- **Repo boundaries & enforcement:** Pure-Go (`CGO_ENABLED=0`) boundary: never import CGO `github.com/eshu-hq/eshu-parser`, `github.com/tree-sitter/*`, or `go-sitter-forest` directly; use pure-Go `eshu-sdk/parsercontract` / `eshu-sdk/terraformschema` when parser contracts or provider schemas are needed. Pulling any unlisted `eshu-sdk/*` module also requires updating this repo's existing import allowlist test where present; `github.com/eshu-hq/eshu-mcp/localmcp` is outside standalone collector/service boundaries. Enforced mechanically by `cmd/extension-host/shared_deps_boundary_test.go` (non-test Go files only; stdlib AST check banning deprecated `eshu-sdk/apicontract`, direct `go.opentelemetry.io/otel/exporters/*` or `sdk{metric,trace}.New*Provider` setup outside `eshu-sdk/otel`, direct `tree-sitter` / `go-sitter-forest` imports, and CGO `github.com/eshu-hq/eshu-parser` imports).
