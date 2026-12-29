# internal/worker

The enabled-flow claim loop: polls the plane, enriches each grant
(extension config, scope queries/CVE ids, host-minted tokens),
wraps the claim in a `collector.claimed_run` span, runs the
collector (single-call or paged continuation with cross-page fact,
telemetry, and stderr-diagnostic aggregation), re-checks the live
grant, then commits + completes or fails retryable/terminal with
exponential backoff and an attempt budget. Every claim emits one
`component extension result` record through the telemetry seam —
see the [telemetry reference](../../docs/reference/telemetry.md).
`trace_context` rides the child request only on `v1alpha3`/`v1alpha4`.
