# Architecture and boundaries

## Place in Eshu

`eshu-extension-host` is Eshu's standalone supervisor for component
collectors. It ships as a standalone container image
(`ghcr.io/eshu-hq/eshu-extension-host`, see [operate.md](operate.md)) and runs
alongside the built-in host inside Eshu core (`eshu-deploy` continues to use
core's built-in host by default). Core runs the claim plane; this host
polls it, runs one collector child per claim over stdin and stdout,
heartbeats the lease while the child runs, and commits the result
unchanged. Collectors stay small, one-shot programs and never poll for
work.

The [top-level README](../README.md) includes the platform overview
diagram showing how `eshu-extension-host` sits beside Eshu core,
`eshu-workflow`, `eshu-webhook`, and `eshu-scanner-worker`.

## Shape of the host

- Admin listener (default `:8082`) serving `/healthz`, `/readyz`, and
  `/metrics`.
- Claim-plane client over HTTP and child collectors over stdio. Together
  with the admin listener, those are the only external interfaces.
- Go `1.26.12` pinned in `go.mod` (module
  `github.com/eshu-hq/eshu-extension-host`). The only external
  modules are the published SDK contract and telemetry stack
  (`eshu-sdk/{otel,collector,runtimecontract,workflowv1}`) and its
  OTEL/Prometheus transitives; tests and CI enforce that import
  boundary (no Eshu core, DB/graph drivers, parsers, or
  cross-collector imports). Observability is at parity with core's
  built-in host — see the
  [telemetry reference](reference/telemetry.md).
- Zero durable state.

## Boundaries

### Idle by default

A plain start collects nothing. With no enabling flag or environment
variable, the binary serves health, readiness, and metrics only. It does
not open a database, contact the claim plane, or start any collector.
`/healthz` reports this idle posture as `"mode":"dark"`, and `/metrics`
reports `extension_host_claims_enabled 0`.

Collection runs only when an operator turns it on with
`--claims-enabled` or a Go true spelling of
`ESHU_EXTENSIONHOST_CUTOVER_ENABLED` (`1`, `t`, `true`). Any other
spelling fails at startup; there is no half-enabled
state. See [configuration](configuration.md#the-cutover-gate) for the
exact gate rules, including the caveat that `--claims-enabled=false`
does not override an enabled `ESHU_EXTENSIONHOST_CUTOVER_ENABLED`.

### What it needs and what it never touches

In default idle mode, the host needs no credentials, volumes, or network
egress. When claims are enabled, it needs network access to the claim
plane, an executable collector binary at the configured path, and the
producer, instance, and config settings listed in
[configuration](configuration.md#environment-for-the-enabled-path).

The host never touches Postgres or any other database, the graph, or
collector internals. Because it holds no durable state, deleting the
deployment loses nothing except any in-flight lease, which expires on
the claim plane. On `SIGINT` or `SIGTERM`, the process stops cleanly and
leaves any held lease to expire claim-plane side.

## Diagrams

### The pieces

The host claims work from the claim plane, runs one collector child per
claim over stdin and stdout, and commits the result back. Operators read
health and metrics separately on the admin listener.

```mermaid
flowchart LR
  CP[Eshu claim plane] -->|next claim| H[extension-host<br/>this repo]
  H -->|one JSON request on stdin| COL[Collector program<br/>child process]
  COL -->|one JSON result on stdout| H
  H -->|commit result, then complete| CP
  OPS[Operator] -->|/healthz, /readyz, /metrics| H
```

Text version: the host asks the claim plane for work. For each claim, it
starts the collector program, writes one JSON request to stdin,
heartbeats the lease while the child runs, reads one JSON result from
stdout, commits that result to the claim plane, and marks the claim
complete. Separately, an operator reads `/healthz`, `/readyz`, and
`/metrics` from the admin listener.

### One claim, start to finish

Enabled mode only. The host polls for work, runs the child collector,
heartbeats every third of the lease, and then commits and completes,
fails the claim, or (in dry-run mode) logs the result without committing.

```mermaid
sequenceDiagram
  participant CP as Claim plane
  participant H as extension-host
  participant C as Collector child
  H->>CP: next claim for this kind and instance?
  alt nothing ready
    CP-->>H: no claim
    H->>H: wait, then ask again
  else claim granted
    CP-->>H: claim with a lease
    H->>C: start, write one JSON request to stdin
    loop while the child runs
      H->>CP: heartbeat (every third of the lease)
    end
    C-->>H: one JSON result on stdout, then exit
    alt dry run
      H->>H: log byte count and hash, commit nothing
    else result state is complete
      H->>CP: commit result bytes unchanged
      H->>CP: complete the claim
    else result state is anything else
      H->>CP: fail the claim before any commit call (terminal state fails terminal; any other state fails retryable with backoff, no release)
    else run or commit failed
      H->>CP: fail the claim (retryable with backoff, or terminal if the grant was denied, the carrier was terminally refused, or the attempt budget is spent)
    end
  end
```

Text version: ask for the next claim; wait and retry if none is ready.
On a granted claim, start the collector, write one JSON request to
stdin, heartbeat every third of the lease while it runs, and read one
JSON result from stdout. Dry-run mode logs byte count and SHA-256 hash
and commits nothing. A complete-state result is committed unchanged and
the claim completed. Any other result state fails the claim before any
commit call: the terminal state fails terminal, and every other state
fails retryable with exponential backoff and no release. A failed run or
commit fails the claim the same way, or terminal if the producer grant
was denied, the plane terminally refused the result carrier (a 4xx code
invalid refusal, such as a complete-state carrier refused on identity
grounds; a 5xx stays retryable), or the attempt budget is spent.

## Related repos

- [eshu](https://github.com/eshu-hq/eshu): core. Runs the claim plane
  this host polls.
- [eshu-sdk](https://github.com/eshu-hq/eshu-sdk): the collector
  contract. Requests to child collectors carry protocol version
  `collector-sdk/v1alpha1` by default, or `v1alpha2`–`v1alpha4` when
  the operator opts into paging; see the
  [protocol boundary](contracts.md#protocol-boundary-v1alpha1-through-v1alpha4).
- Component collectors (for example,
  [eshu-collector-aws-cloud](https://github.com/eshu-hq/eshu-collector-aws-cloud)):
  the programs this host runs, one per claim.
