# internal/adapter

Runs one collector call as a child process over stdio: bounded
stdout with a fail-closed truncation verdict, strict single-JSON
decode, secret-redacted errors, credential env scrubbing, W3C
`TRACEPARENT`/`TRACESTATE` plus allowlisted `OTEL_EXPORTER_OTLP_*`
passthrough (sensitive `*_HEADERS` withheld unless explicitly
configured), and the detailed-run seam returning per-call stderr
diagnostics — input-limit and seed figure allowlists from the
bounded tail ring, plus the O(1) streaming AWS `"service read"` /
`"posture read"` timing scanner for `aws` claims (512 KiB / 2048
lines). See the stderr relay section of the
[telemetry reference](../../docs/reference/telemetry.md).
