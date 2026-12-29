# cmd/extension-host

The `extension-host` binary: flag surface (`--admin-listen`,
`--claims-enabled`, `--dry-run`, `--version` — exactly those), the
OTEL service bootstrap (`service_name="extension-host"`), the admin
listener (`/healthz`, `/readyz`, `/metrics`, everything else 404),
and the enabled-flow wiring that builds worker configs, claim-plane
clients (single- and multi-activation), and collector runners from
the environment.

Boundary and CI-contract tests live here (`boundary_test.go`,
`ci_workflow_test.go`): the import allowlist and the pinned reusable
workflow. See the [telemetry reference](../../docs/reference/telemetry.md)
for what the bootstrap emits.
