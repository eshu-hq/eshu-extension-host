# Telemetry reference

The extension host emits the same observability surface as Eshu
core's built-in component-extension host, via
`github.com/eshu-hq/eshu-sdk/otel` (`v0.2.0`) `BootstrapService`
(`service_name="extension-host"`, `service_namespace="eshu"`).
Extracted collectors emit no telemetry of their own, so this page is
how an operator sees a collector at all: cumulative metrics on
`/metrics` (and optional OTLP), one canonical JSON log line per
claim, and end-to-end W3C traces from the claim plane into the child
collector process.

## Metrics

`GET /metrics` serves the runtime's private Prometheus registry:
the three host gauges, the `eshu-sdk/otel` `v0.2.0` runtime signals
(`eshu_dp_gomemlimit_bytes` and `eshu_dp_metrics_gather_errors_total`),
the six core-parity component-extension instruments plus the
replay-drops counter, Go/process runtime collectors, `target_info`,
and any replayed satellite series (see below). Every OTEL-derived
series also carries `service_name="extension-host"`,
`service_namespace="eshu"`, and `otel_scope_*` labels.

### Host gauges (pre-existing contract, unchanged)

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `extension_host_build_info` | gauge | `version` | Stamped build version; always `1` |
| `extension_host_claims_enabled` | gauge | — | `0` dark (default), `1` claiming |
| `extension_host_uptime_seconds` | gauge | — | Seconds since process start |

### Runtime signals (from `eshu-sdk/otel` `v0.2.0`)

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `eshu_dp_gomemlimit_bytes` | gauge | — | Effective Go runtime soft memory limit (`GOMEMLIMIT`) in bytes (`0` when unset), read live from `runtime/debug.SetMemoryLimit(-1)` on each scrape |
| `eshu_dp_metrics_gather_errors_total` | counter | — | Metric series dropped because `/metrics` could not gather or encode them; zero-initialized at bootstrap so the first failure produces an observable `increase()` |

Two scrape protections come from `eshu-sdk/otel` `v0.2.0` by default:

- **Partial-scrape isolation (`ContinueOnError`):** `/metrics` uses
  `promhttp.ContinueOnError`, so a failing collector or broken series
  never fails the whole scrape with HTTP 500. Healthy metric families
  still serve with HTTP 200, `eshu_dp_metrics_gather_errors_total`
  increments by the failing series count, and a structured error log
  (`event_name="telemetry.metrics.gather_failed"`, rate-limited to
  once per 5 minutes per distinct error text and UTF-8 truncated at
  2048 bytes) records the failure.
- **Reserved resource-label collision view:** the shared
  `MeterProvider` attaches a view that strips any point-level
  attribute whose Prometheus-sanitized name would collide with
  `service_name` or `service_namespace` (including dotted,
  hyphenated, slash, or repeated-punctuation forms) before
  aggregation, without overriding explicit histogram bucket
  boundaries. The resource constant labels
  (`service_name="extension-host"`, `service_namespace="eshu"`) stay
  authoritative on every OTEL-derived series.

### Component-extension family (parity with core)

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `eshu_dp_component_extension_results_total` | counter | `collector_kind`, `state`, `failure_class` | One increment per claim result, including host verdicts (grant denied, launch/run failure, page-framing violation, commit/complete failure) |
| `eshu_dp_component_extension_status_records_total` | counter | `collector_kind`, `state`, `status_class`, `failure_class` | One increment per decoded SDK status row |
| `eshu_dp_component_extension_reported_facts_total` | counter | `collector_kind`, `state` | Sum of status `fact_count` values the extension reported |
| `eshu_dp_component_extension_reported_warnings_total` | counter | `collector_kind`, `state` | Sum of status `warning_count` values |
| `eshu_dp_component_extension_source_latency_seconds` | histogram | `collector_kind`, `state` | Status `source_latency_ms` in seconds; buckets `0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300` |
| `eshu_dp_component_extension_retry_after_seconds` | gauge | `collector_kind` | Retry delay requested on the latest result for the kind, after the 1-hour cap; `0` when the latest result was not retryable (including `terminal`, even if a status carried `retry_after_seconds > 0`). This is the request, not the applied delay (the host applies exponential backoff or the larger request, and none once the attempt budget is spent) |
| `eshu_dp_component_extension_telemetry_replay_drops_total` | counter | `reason` | Satellite telemetry replay series dropped by the host, by closed reason: `invalid_delta`, `reserved_name`, `invalid_label`, `invalid_value`, `kind_conflict`, `instrument_conflict`, `bounds_mismatch`, `instrument_cap`, `series_cap`, `observation_budget` |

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
- Host-owned namespaces (`eshu_dp_component_extension_*` —
  including the replay-drops counter itself —
  `eshu_dp_gomemlimit*`, `eshu_dp_metrics_gather_errors*`,
  `extension_host_*`, Go/process/Prometheus runtime families) may
  not be replayed: a satellite series there could collide with a
  host instrument on the shared registry or forge parity values, so
  it is dropped whole. The check runs on the dot-normalized name, so
  `eshu.dp.component.extension.*`, `eshu.dp.gomemlimit*`,
  `eshu.dp.metrics.gather.errors*`, and `extension.host.*` spellings
  cannot bypass it. A normalized name replayed as one kind (counter
  vs histogram, regardless of unit) drops later deltas of the other
  kind, and a later delta whose histogram bounds differ from the
  first-registered bounds is likewise dropped rather than
  mis-bucketed. One canonical unit is locked per normalized name,
  and the Prometheus-exported family name (unit suffix plus the
  monotonic-counter `_total` rule) is locked to a single instrument,
  so distinct instruments that translate to the same family — or
  label keys that collapse to the same Prometheus label name — drop
  instead of breaking every `/metrics` scrape.
- Replay labels are filtered by class, beyond the SDK validator:
  identifier, PII, secret, and OTEL/exporter-reserved label keys
  (for example `scope_id`, `tenant_id`, `trace_id`, `service_name`,
  `le`, `otel_scope_*`, anything ending in `_id`, and anything the
  SDK's sensitive-key predicate rejects) drop the series, as do
  label values shaped like URLs, emails, IPs, hostnames, ARNs,
  paths, UUIDs, digests, or values carrying whitespace/control
  characters. Histograms with a negative sum, a negative bound, or a
  negative/NaN/+Inf bucket representative (including a
  `MaxFloat64` overflow bucket) are dropped whole.
- Closed cardinality is enforced twice: the SDK validator (≤256
  series, ≤12 labels per series, bounded names/keys/values,
  sensitive-key rejection) and per-process caps of 1024 distinct
  replay series and 1024 replay instruments plus a cumulative
  1,000,000 histogram-observation budget per replayed delta. A
  series slot is consumed only after every check and instrument
  registration succeeds, so rejected series never burn budget.
  Excess series are dropped whole, never folded into invented
  labels, and every drop increments
  `eshu_dp_component_extension_telemetry_replay_drops_total{reason}`
  on `/metrics`. A malformed or invalid delta never fails the claim;
  it simply does not replay. Each paged result page's delta is
  validated independently before aggregation, aggregation identifies
  series by (name, labels) and drops a same-series increment whose
  unit differs from the first page's, and it drops an increment that
  would overflow a `uint64` bucket/count (or a finite float sum)
  instead of wrapping.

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
  values are dropped first). That is the only trace propagation to
  children, on every protocol version (`v1alpha1`–`v1alpha4`): the
  host never emits a wire `trace_context` JSON field, because
  pre-v0.5.0 satellites compiled against `eshu-sdk/collector@v0.4.1`
  strict-decode requests with `DisallowUnknownFields()` and would
  reject the field and fail the claim.
- Allowlisted `OTEL_EXPORTER_OTLP_*` environment (endpoint, protocol,
  insecure, timeout family) passes to children so their own exporter
  reaches the same endpoint. Sensitive `*_HEADERS` variables are
  withheld unless explicitly configured, and host credential scrubbing
  (GitHub App material) always applies first.

When `OTEL_EXPORTER_OTLP_ENDPOINT` (and
`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`) are unset, no OTLP exporter is
configured: spans still propagate, metrics stay scrape-only, and the
host pays no exporter overhead. `BootstrapService` also configures
`sdktrace.WithoutPanicRecording()` on the tracer provider so panics
are not recorded onto span events, silences OpenTelemetry's default
plain-text `logr` output on stderr, and routes SDK background errors
to sanitized structured `WARN` logs
(`event_name="telemetry.otel.sdk_error"`).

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
`runtime.claim.failed`) on the same canonical envelope. The
`eshu-sdk/otel` `v0.2.0` runtime emits two additional events on the
same logger: `telemetry.metrics.gather_failed` (`ERROR`, rate-limited
to once per 5 minutes per distinct error text) when `/metrics`
isolates a gather or encode error, and `telemetry.otel.sdk_error`
(`WARN`, with URLs, credentials, addresses, and hostnames redacted)
when the OpenTelemetry SDK reports a background error. Failure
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
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Enables OTLP trace and metric export; unset means scrape-only |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | Trace-only endpoint override (takes precedence over `OTEL_EXPORTER_OTLP_ENDPOINT` for traces, keeping an explicit URL path) |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` or `http/protobuf` |
| `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL` | Trace-only protocol override (`grpc` or `http/protobuf`) |
| `OTEL_EXPORTER_OTLP_INSECURE` | Plaintext OTLP for bare `host:port` endpoints |
| `OTEL_EXPORTER_OTLP_TRACES_INSECURE` | Trace-only plaintext override for bare `host:port` endpoints |
| `OTEL_EXPORTER_OTLP_HEADERS` | Headers for the underlying OTLP exporters. The host does not read it to choose an endpoint, and it is withheld from children unless explicitly configured (see above) |
| `TRACEPARENT` / `TRACESTATE` (host env) | Not inherited by children; every claim span mints fresh values per claim |

The service name and namespace are fixed by `BootstrapService`
(`extension-host` / `eshu`); `OTEL_SERVICE_NAME` and other resource
environment variables are not read by `eshu-sdk/otel@v0.2.0`.
