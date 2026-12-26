# Configuration and quick start

`eshu-extension-host` has four command-line flags, a small set of
environment variables for enabled mode, and no configuration file. The
flag surface is fixed, so an unknown flag fails at startup rather than
being ignored.

## Quick start

Start in the default idle posture first (claiming disabled, which
`/healthz` reports as `"mode":"dark"`). A plain start serves health,
readiness, and metrics and touches nothing else:

```bash
go run ./cmd/extension-host --admin-listen=:8082
```

Verify the idle posture on the admin listener:

```bash
curl http://127.0.0.1:8082/healthz
curl http://127.0.0.1:8082/metrics
```

`/healthz` returns `{"status":"ok","mode":"dark","claims_enabled":0,"version":"dev"}`
and `/metrics` reports `extension_host_claims_enabled 0`.

To claim and run work, open the cutover gate with `--claims-enabled` (or
`ESHU_EXTENSIONHOST_CUTOVER_ENABLED=1`) and supply the required
enabled-mode environment variables below, including the path to the
collector binary:

```bash
ESHU_EXTENSIONHOST_COLLECTOR_PATH=/path/to/collector \
  ./extension-host --claims-enabled
```

Set the remaining required variables from the table below before running
in enabled mode; startup reports missing or invalid variables one at a
time. Add `--dry-run` to rehearse the enabled flow without committing
results. `mode` becomes `"enabled"` and `extension_host_claims_enabled`
becomes `1` only when claims are on. For what happens during a claim,
see the [claim contract](contracts.md).

## Flags

| Flag | Default | What it does |
|---|---|---|
| `--admin-listen` | `:8082` | Address for `/healthz`, `/readyz`, `/metrics` |
| `--version` | off | Print the stamped build version and exit |
| `--claims-enabled` | `false` | Turn on the claim loop |
| `--dry-run` | `false` | Log results instead of committing (requires claims enabled) |

`--dry-run` is a rehearsal mode. Claims, leases, and heartbeats run for
real, while results are only logged (byte count and SHA-256 hash) and
never committed or completed. Passing `--dry-run` without claims enabled
is a startup error, not a silent no-op.

## The cutover gate

Claiming turns on in two ways: pass `--claims-enabled`, or set
`ESHU_EXTENSIONHOST_CUTOVER_ENABLED=1`. Any other non-empty value for
that variable (such as `true`, `yes`, or `0`) fails at startup.

Note one sharp edge: `--claims-enabled=false` does not override
`ESHU_EXTENSIONHOST_CUTOVER_ENABLED=1`. If the environment variable is
`1`, claims stay on. Check `/healthz` whenever you need to confirm the
active mode.

## Environment for the enabled path

These variables are read in `cmd/extension-host/wireup.go` and
`internal/worker/config.go`. None of them are needed in the default idle
mode (`"mode":"dark"`).

| Variable | Required | What it does |
|---|---|---|
| `ESHU_EXTENSIONHOST_CUTOVER_ENABLED` | No | Exactly `1` turns claims on |
| `ESHU_EXTENSIONHOST_COLLECTOR_PATH` | Yes, when enabled | Collector binary to run per claim |
| `ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID` | Yes, when enabled | Producer identity checked against grants |
| `ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION` | Yes, when enabled | Producer version (checked as set, not sent) |
| `ESHU_COMPONENT_COLLECTOR_INSTANCE_ID` | Yes, when enabled | Instance half of the claim match, never derived from the producer id |
| `ESHU_COMPONENT_COLLECTOR_SCOPE_KIND` | No, default `component` | Collector kind to claim, also the scope kind sent to the child |
| `ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE` | Yes, when enabled | Config handle echoed in each child request |
| `ESHU_COMPONENT_COLLECTOR_CONFIG_PATH` | Yes, when enabled | File holding the JSON extension config object sent on each child request |
| `ESHU_WORKFLOW_CLAIM_PLANE_URL` | Yes, when enabled | Claim plane base URL (`http` or `https`) |
| `ESHU_COMPONENT_COLLECTOR_POLL_INTERVAL` | No, default `1s` | Wait between empty polls |
| `ESHU_COMPONENT_COLLECTOR_CLAIM_LEASE_TTL` | No, default `60s` | Requested lease length; heartbeat interval is one third of it |
| `ESHU_COMPONENT_COLLECTOR_CLAIM_MAX_ATTEMPTS` | No, default `10` | Attempt budget: a retryable failure at this attempt goes terminal instead of requeueing |

Notes on specific variables:

- **Producer identity and version:** `ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID`
  and `ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION` identify the fact
  producer for grant evaluation. The version is required at startup even
  though the host does not send it on the wire.
- **Instance id:** `ESHU_COMPONENT_COLLECTOR_INSTANCE_ID` is never
  derived from the producer id. Set it explicitly or startup fails.
- **Extension config file:** `ESHU_COMPONENT_COLLECTOR_CONFIG_PATH` must
  point to a readable file containing one JSON object (the collector
  instance id plus targets, pinned at deploy time from the fleet worker
  entry), which is cloned into every child request. A missing,
  unreadable, or non-object file fails at startup so the child never
  runs blind.
- **Safe startup errors:** Startup errors name the missing or invalid
  variable, never its value or file contents, so credentials and
  settings do not leak into logs.
