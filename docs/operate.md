# Operate the extension host

This guide covers running the container image, wiring a collector
binary, monitoring health and logs, troubleshooting failed or idle
claims, cutting a release, and running local development checks.
See [architecture diagrams](architecture.md#diagrams) for the component
and claim-lifecycle diagrams.

## The image

Build the image locally:

```bash
docker build -t eshu-extension-host .
```

The image contains one static binary at `/extension-host`, runs as user
`65532`, and exposes port `8082`. In default idle mode (`"mode":"dark"`)
it needs no credentials, no volumes, and no network access to start.
Enabling claims adds two requirements: the collector binary must exist
and be executable at the configured path, and the process must reach the
claim plane URL. The image does not bundle a collector binary.

## Put the collector where the host can run it

The host has no install command. It runs whatever executable you point
it at, once per claim, over stdin and stdout.

1. Place the collector binary somewhere the host process can execute it,
   inside the same container or VM.
2. Set `ESHU_EXTENSIONHOST_COLLECTOR_PATH` to that path, along with the
   rest of the enabled-mode environment variables in
   [configuration](configuration.md#environment-for-the-enabled-path).
3. Turn claims on (`--claims-enabled` or
   `ESHU_EXTENSIONHOST_CUTOVER_ENABLED=true`) and confirm `/healthz`
   reports `"mode":"enabled"`.

The collector must speak single-call `collector-sdk/v1alpha1` by
default; see the
[protocol boundary](contracts.md#protocol-boundary-v1alpha1-through-v1alpha4).
If a collector ships with its own installer or packaging, install it
first and point `ESHU_EXTENSIONHOST_COLLECTOR_PATH` at the installed
binary. When the collector ships inside a component home, you can skip
the explicit path: the host resolves the manifest or activation binary
there instead. With `ESHU_COMPONENT_HOME` set, the host also re-reads
`grants.json` on every claim and emission, so revocations land without
a restart. Use `--dry-run` to rehearse before committing real results.

A failed child run logs bounded stderr diagnostics on the failure line:
byte counts, a truncation flag, the last redacted line, and any
validated numeric figures — never raw child output. A 16 KiB tail ring
caps how much raw stderr the host ever holds; validated numeric
figures (input-limit, NVD seed, and `aws` service/posture timings)
additionally ride the per-claim result line per the
[telemetry reference](reference/telemetry.md).

## What to watch

`GET /healthz` and `GET /readyz` return the same JSON payload:

- `status`: `"ok"`
- `mode`: `"dark"` (idle, claiming disabled — the default) or
  `"enabled"` (claiming active)
- `claims_enabled`: `0` or `1`
- `version`: build version (`dev` locally, or the stamped release tag)

Because the host has no downstream readiness probes, ready means
the admin HTTP listener is serving.

`GET /metrics` serves Prometheus text format from the OTEL
runtime's private registry: the three host gauges
(`extension_host_build_info`, `extension_host_claims_enabled`,
`extension_host_uptime_seconds`), the six
`eshu_dp_component_extension_*` claim-outcome instruments at parity
with Eshu core, replayed satellite telemetry series, and Go/process
runtime collectors. Set `OTEL_EXPORTER_OTLP_ENDPOINT` to also export
metrics and traces over OTLP. The full surface — names, labels,
buckets, spans, log fields, replay and stderr-relay rules — is the
[telemetry reference](reference/telemetry.md).

Logs are canonical structured JSON written to stderr
(`timestamp`/`severity_text`/`message` with `service_name`,
`service_namespace`, and `trace_id`/`span_id` under a span). Every
claim emits one `component extension result` line (INFO on
complete/unchanged/partial, WARN on retryable/terminal/host
failure). Key event names:

- `runtime.startup.ready`
- `runtime.startup.failed`
- `runtime.serve.failed`
- `runtime.dryrun.compare`
- `runtime.claim.failed`

Child stderr is captured in a bounded 16 KiB tail ring, so the failure
event carries redacted diagnostics (byte counts, the last redacted
line, validated numeric figures) without raw child output. When a
claim fails, inspect the logged failure event first, then run the
collector binary directly to debug child-side errors.

## Troubleshooting

### Nothing is being collected

Check `/healthz` first. `"mode":"dark"` means the host is idle and
claims were never turned on. That is the default configuration, not an
outage.

If `/healthz` reports `"mode":"enabled"` and work is still not moving:

- **Claim plane reachability:** Confirm the host process can reach
  `ESHU_WORKFLOW_CLAIM_PLANE_URL` from inside the container or VM.
- **Collector path:** Confirm `ESHU_EXTENSIONHOST_COLLECTOR_PATH` exists
  and is executable inside the host's container or VM.
- **Claim selector mismatch:** The collector kind and instance id must
  match what the claim plane offers. The instance id comes strictly from
  `ESHU_COMPONENT_COLLECTOR_INSTANCE_ID` and is never derived from the
  producer id.
- **Startup failures:** Startup errors name the missing or invalid
  environment variable without logging its value. Check the variable
  rules in [configuration](configuration.md).

### Claims keep failing

Look for `runtime.claim.failed` events in stderr logs:

- **Invalid or oversize stdout:** A child that emits more than one JSON
  value or more than the configured stdout cap (default 4 MiB; raise via
  `ESHU_EXTENSIONHOST_STDOUT_LIMIT_BYTES` or `stdout_limit_bytes`) fails
  its claim.
- **Protocol mismatch (every commit refused):** Confirm the collector
  speaks the configured protocol. With the default `v1alpha1`, a paged
  `collector-sdk/v1alpha3` collector such as `eshu-scanner-worker` is
  refused by the claim plane; set `ESHU_EXTENSIONHOST_SDK_PROTOCOL` to
  page instead. See the
  [protocol boundary](contracts.md#protocol-boundary-v1alpha1-through-v1alpha4).
- **Terminal vs. retryable failures:**
  - A denied producer grant fails terminal.
  - A terminally refused result carrier (a 4xx code invalid refusal,
    such as a complete-state carrier refused on identity grounds) fails
    terminal; a 5xx stays retryable.
  - A non-complete result state never reaches the commit call: the
    terminal state fails the claim terminal, and every other state fails
    retryable with exponential backoff.
  - Retryable claims back off exponentially per attempt (`1s`, `2s`,
    `4s`, ..., capped at `1h`) and turn terminal once the attempt budget
    (`10` by default, `ESHU_COMPONENT_COLLECTOR_CLAIM_MAX_ATTEMPTS`) is
    spent. The recorded failure class and message on the claim explain
    why it failed.

### Stopping the host

Stopping the process is safe. `SIGINT` or `SIGTERM` drains the admin
listener and exits cleanly. Because the host holds no durable state, any
held lease expires on the claim plane.

## Release

Pushing a `v[0-9]*` tag runs `.github/workflows/release.yml`:

1. Per-architecture staged builds (`linux/amd64`, `linux/arm64`) and
   Trivy `HIGH`/`CRITICAL` vulnerability gates.
2. Multi-arch image push to `ghcr.io/eshu-hq/eshu-extension-host` with
   SLSA build provenance, keyless Cosign signature, and SPDX SBOM
   attestations.
3. GitHub Release creation attaching the SPDX SBOM.

Run `make ci` before tagging a release.

## Development and contributing

Read [CONTRIBUTING.md](../CONTRIBUTING.md) before opening a pull
request. Go `1.26.12` is pinned in `go.mod` (module
`github.com/eshu-hq/eshu-extension-host`). The only external modules
are the published SDK telemetry stack and its OTEL/Prometheus
transitives; the import boundary is enforced by tests and CI.

```bash
make ci          # lint + test + race, with the coverage floor
make lint        # vet, golangci-lint, format check, tidy, 500-line cap
make test        # build + full test suite
make race        # race suite + coverage floor (90.0)
make actionlint  # workflow file lint
```

`make ci` requires `golangci-lint` and `actionlint` on `PATH`; CI pins
its own copies (see [CONTRIBUTING.md](../CONTRIBUTING.md)). Report
vulnerabilities privately per [SECURITY.md](../SECURITY.md) (and the
org-level
[security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md)).
The license is MIT; see [LICENSE](../LICENSE).
