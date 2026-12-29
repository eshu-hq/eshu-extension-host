# internal/claimplane

The remote claimed-service client: `ClaimNext`, heartbeat, commit,
complete, release, and retryable/terminal failure outcomes over the
spec-pinned `workflow.v1` HTTP routes. Every call re-reads the
producer grant and fails closed before touching the wire on a deny.
Outbound calls ride the `eshu-sdk/otel` W3C transport so the claim
span propagates to the plane. `doc.go` pins the full wire mapping
(routes, envelope, ack shape, failure telemetry, code vocabulary).
