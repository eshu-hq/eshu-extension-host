# internal/claimplane

The remote claimed-service client: `ClaimNext`, heartbeat, commit,
complete, release, retryable/terminal failure outcomes, and read-plane
queries over the `github.com/eshu-hq/eshu-sdk/workflowv1` HTTP routes
and wire types. Every mutating claim call re-reads the producer grant
and fails closed before touching the wire on a deny. Outbound calls ride
the `eshu-sdk/otel` W3C transport so the claim span propagates to the
plane. `doc.go` documents the wire mapping (routes, envelope, ack shape,
failure telemetry, code vocabulary).
