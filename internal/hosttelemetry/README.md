# internal/hosttelemetry

Component-extension observability recorder: the six
`eshu_dp_component_extension_*` instruments (results, status
records, reported facts/warnings, source-latency histogram,
retry-after gauge, `0` for non-retryable results) with core-identical
closed-cardinality label folding, plus cumulative replay of validated
`collector.Result.Telemetry` deltas (counters add; histograms
re-record bucket counts at bucket bounds) under per-process series,
instrument, and observation caps. Replay applies dot-normalized
reserved-name checks, name-only cross-kind conflict detection, and
class-based label key/value filtering; every drop increments
`eshu_dp_component_extension_telemetry_replay_drops_total{reason}`.

The host constructs the underlying meter and tracer through
`github.com/eshu-hq/eshu-sdk/otel` (`v0.2.0`) `BootstrapService`
(enforced by the OTEL SDK import boundary in
`cmd/extension-host/boundary_test.go`). That runtime adds
`eshu_dp_gomemlimit_bytes`, `eshu_dp_metrics_gather_errors_total`
with `ContinueOnError` partial-scrape isolation and rate-limited
`telemetry.metrics.gather_failed` error logs, a reserved
resource-label collision view (`service_name` / `service_namespace`)
that preserves explicit histogram buckets, and panic-free span
providers (`WithoutPanicRecording()`).

Operator contract:
[docs/reference/telemetry.md](../../docs/reference/telemetry.md).
