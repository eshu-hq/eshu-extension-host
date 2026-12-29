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
Operator contract:
[docs/reference/telemetry.md](../../docs/reference/telemetry.md).
