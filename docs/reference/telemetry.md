# Telemetry reference

The extension host emits the same observability surface as Eshu
core's built-in component-extension host, via
`github.com/eshu-hq/eshu-sdk/otel` `BootstrapService`
(`service_name="extension-host"`, `service_namespace="eshu"`).
Extracted collectors emit no telemetry of their own, so this page is
how an operator sees a collector at all: cumulative metrics on
`/metrics` (and optional OTLP), one canonical JSON log line per
claim, and end-to-end W3C traces from the claim plane into the child
collector process.

## Metrics

`GET /metrics` serves the runtime's private Prometheus registry:
the three host gauges, the six core-parity component-extension
instruments, Go/process runtime collectors, `target_info`, and any
replayed satellite series (see below). Every OTEL-derived series
also carries `service_name="extension-host"`,
`service_namespace="eshu"`, and `otel_scope_*` labels.

### Host gauges (pre-existing contract, unchanged)

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `extension_host_build_info` | gauge | `version` | Stamped build version; always `1` |
| `extension_host_claims_enabled` | gauge | — | `0` dark (default), `1` claiming |
| `extension_host_uptime_seconds` | gauge | — | Seconds since process start |

### Component-extension family (parity with core)

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `eshu_dp_component_extension_results_total` | counter | `collector_kind`, `state`, `failure_class` | One increment per claim result, including host verdicts (grant denied, launch/run failure, page-framing violation, commit/complete failure) |
| `eshu_dp_component_extension_status_records_total` | counter | `collector_kind`, `state`, `status_class`, `failure_class` | One increment per decoded SDK status row |
| `eshu_dp_component_extension_reported_facts_total` | counter | `collector_kind`, `state` | Sum of status `fact_count` values the extension reported |
| `eshu_dp_component_extension_reported_warnings_total` | counter | `collector_kind`, `state` | Sum of status `warning_count` values |
| `eshu_dp_component_extension_source_latency_seconds` | histogram | `collector_kind`, `state` | Status `source_latency_ms` in seconds; buckets `0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300` |
| `eshu_dp_component_extension_retry_after_seconds` | gauge | `collector_kind` | Retry delay requested on the latest result for the kind, after the 1-hour cap; `0` when the latest result was not retryable. This is the request, not the applied delay (the host applies exponential backoff or the larger request, and none once the attempt budget is spent) |

Label vocabularies are closed and bounded (the
`runtimecontract/telemetrycontract` contract; identical folding to
core):

- `state`: `complete`, `unchanged`, `partial`, `retryable`,
  `terminal`; anything else folds to `unknown`. Host verdicts carry
  the applied `retryable`/`terminal` state.
- `status_class`: `progress`, `warning`, `failure`, `complete`;
  anything else folds to `unknown`.
- `failure_class`: empty folds to `none`; values must match
  `^[a-z0-9][a-z0-9._-]{0,95}$`; unpatterned values fold to `other`,
  as do new values past the per-process cap of 64 admitted classes.
- `collector_kind`: the configured scope/kind, pattern-checked, else
  `unknown`.

No label ever carries a scope id, instance id, work item id, URL,
credential, or payload content.

### Satellite telemetry replay

Results may carry `collector.Result.Telemetry` deltas (the bounded
in-process series a `--sdk-stdio` collector captured via
`eshu-sdk/otel` `CollectTelemetry`). The host validates each delta
with the SDK validator, then replays it cumulatively onto its meter:

- Counters add their value under the delta's (already
  cardinality-bounded) labels.
- Histograms re-record bucket counts as observations at each
  bucket's upper bound on an instrument carrying the delta's exact
  bounds, which preserves total count and bucket distribution; the
  recorded sum is therefore the bucket-representative approximation,
  not the satellite's raw sum.
- Deltas are summed across continuation pages before replay — except
  a verdict page (retryable/terminal with no facts), which reports
  only its own delta, mirroring the stderr-figure rule.
- Host-owned namespaces (`eshu_dp_component_extension_*`,
  `extension_host_*`, Go/process/Prometheus runtime families) may not
  be replayed: a satellite series there could collide with a host
  instrument on the shared registry or forge parity values, so it is
  dropped whole. A later delta whose histogram bounds differ from
  the first-registered bounds for its name is likewise dropped
  rather than mis-bucketed.
- Closed cardinality is enforced twice: the SDK validator (≤256
  series, ≤12 labels per series, bounded names/keys/values,
  sensitive-key rejection) and a per-process cap of 1024 distinct
  replay series plus a cumulative 1,000,000 histogram-observation
  budget per replayed delta. Excess series are dropped whole, never
  folded into invented labels. A malformed or invalid delta never
  fails the claim; it simply does not replay.

Replayed metric names keep the satellite's OTEL names; the
Prometheus exporter renders `.` as `_` per OTEL convention.

## Spans and trace propagation

Each held claim runs under one `collector.claimed_run` span with
bounded attributes `collector_kind`, `source_system`, and `attempt`.

Propagation is W3C Trace Context + Baggage end to end:

- Outbound claim-plane HTTP calls use `eshu-sdk/otel`
  `NewHTTPTransport`, injecting `traceparent`/`tracestate` from the
  active span alongside the pinned `Workflow-Protocol-Version`
  header.
- Child collectors always receive `TRACEPARENT`/`TRACESTATE`
  environment variables minted from the claim span (inherited stale
  values are dropped first).
- Children additionally receive a `trace_context` JSON field in the
  request body **only on `collector-sdk/v1alpha3` and
  `collector-sdk/v1alpha4`**. The SDK rejects that field on
  `v1alpha1`/`v1alpha2`, whose strict decoders would fail the claim,
  so those requests stay byte-identical and propagate via the
  environment alone.
- Allowlisted `OTEL_EXPORTER_OTLP_*` environment (endpoint, protocol,
  insecure, timeout family) passes to children so their own exporter
  reaches the same endpoint. Sensitive `*_HEADERS` variables are
  withheld unless explicitly configured, and host credential scrubbing
  (GitHub App material) always applies first.

When `OTEL_EXPORTER_OTLP_ENDPOINT` is unset, no OTLP exporter is
configured: spans still propagate, metrics stay scrape-only, and the
host pays no exporter overhead.

## Logs

All logs are canonical `telemetrycontract` JSON on stderr:
`timestamp`, `severity_text`, `message`, `service_name`,
`service_namespace`, `component`, `runtime_role`, plus `trace_id`,
`span_id`, and `severity_number` when a span is active. There are no
stock-slog `time`/`level`/`msg` keys.

Every claim emits exactly one `component extension result` line
(INFO for `complete`/`unchanged`/`partial` SDK results, WARN for
`retryable`/`terminal` results and every host verdict):

| Field | Meaning |
|---|---|
| `collector_kind`, `failure_class` | Claimed kind and the result's failure class |
| `extension_status.origin` | `sdk` for a decoded satellite result, `host` for a host verdict |
| `extension_status.state` | Satellite state, or the applied retryable/terminal state for host verdicts |
| `extension_status.status_count` | Number of SDK status rows |
| `extension_status.fact_count` | Summed reported `fact_count` |
| `extension_status.warning_count` | Summed reported `warning_count` |
| `extension_status.source_latency_ms` | Largest reported `source_latency_ms` |
| `extension_status.partial` | Any status row marked partial |
| `extension_status.retry_after_seconds` | Requested retry delay after the 1-hour cap |
| `extension_status.retry_after_requested_seconds` | Largest requested `retry_after_seconds` before the cap |

Host startup/serve lines keep their existing `event_name` values
(`runtime.startup.ready`, `runtime.startup.failed`,
`runtime.serve.failed`, `runtime.dryrun.compare`,
`runtime.claim.failed`) on the same canonical envelope. Failure
excerpts stay secret-redacted before logging.

### Stderr timing relay (numeric allowlists only)

Satellites may print bounded numeric diagnostics on stderr; the host
relays only validated int64 figures onto the same one result line —
never a raw line or satellite string — under core's gates:

- Input-limit triple (`inflated_bytes`, `budget_bytes`,
  `compressed_bytes`) → `extension_status.inflated_bytes`,
  `extension_status.budget_bytes`,
  `extension_status.compressed_bytes`. Relayed only on SDK results
  whose final state is not `complete`/`unchanged`.
- NVD seed triple (`nvd_seed_read_ms`, `nvd_seed_buckets`,
  `nvd_seed_bytes`) → the matching `extension_status.nvd_seed_*`
  keys. Relayed only on SDK `complete` results.
- AWS reads (`aws` kind only, validated SDK results of any state):
  a streaming O(1) scanner (512 KiB / 2048 lines / 4 KiB per line
  caps) strictly validates `"service read"` lines (`service` must be
  in the static host-canonical AWS vocabulary and is replaced by the
  host constant; `duration_ms` a strict non-negative integer) and
  `"posture read"` lines (`duration_ms`, `coverage_pages`,
  `finding_pages`, optional `rows`, `service` must be `inspector2`
  when present). Unknown/duplicate/mistyped keys drop the whole
  record. Sums ride the line as
  `extension_status.aws_service_read_ms` (object: service → ms,
  sorted), `extension_status.aws_posture_duration_ms`,
  `extension_status.aws_posture_coverage_pages`,
  `extension_status.aws_posture_finding_pages`, and
  `extension_status.aws_posture_rows`; schema-drift and truncation
  surface as `extension_status.aws_timing_records_dropped` (when
  > 0) and `extension_status.aws_timings_truncated` (when true).
  Across continuation pages the figures sum; a verdict page reports
  only its own.

The child stderr tail ring (default 16 KiB) is unchanged and still
bounds failure excerpts; the AWS scanner tees the stream
independently in constant memory and is allocated only for `aws`
claims.

## Environment

| Variable | Effect |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` (or per-signal endpoints) | Enables OTLP trace/metric export; unset means scrape-only |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` or `http/protobuf` |
| `OTEL_EXPORTER_OTLP_INSECURE` | Plaintext OTLP for bare `host:port` endpoints |
| `OTEL_SERVICE_NAME` / resource env | Resource attributes per OTEL convention (the host defaults service name/namespace to `extension-host`/`eshu`) |
| `TRACEPARENT` / `TRACESTATE` (host env) | Not inherited by children; every claim span mints fresh values per claim |
