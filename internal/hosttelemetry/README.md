# internal/hosttelemetry

Component-extension observability recorder: the six
`eshu_dp_component_extension_*` instruments (results, status
records, reported facts/warnings, source-latency histogram,
retry-after gauge) with core-identical closed-cardinality label
folding, plus cumulative replay of validated
`collector.Result.Telemetry` deltas (counters add; histograms
re-record bucket counts at bucket bounds) under per-process series
and observation caps. Operator contract:
[docs/reference/telemetry.md](../../docs/reference/telemetry.md).
