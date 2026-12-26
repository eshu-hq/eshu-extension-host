# The claim contract

Collector programs in Eshu stay small and one-shot on purpose: read one
request, write one result, and exit. `eshu-extension-host` owns polling
the claim plane, starting the collector child, keeping the lease alive,
handling retries, and delivering the result back for whichever collector
binary you configure.

See [architecture diagrams](architecture.md#diagrams) for the component
flowchart and the one-claim sequence diagram, including captions and
text versions.

## One claim, start to finish (enabled mode)

1. Ask the claim plane for the next claim matching the configured
   collector kind and instance id. If none is ready, wait the poll
   interval and retry.
2. Build one request and start the collector program. The request
   carries `protocol_version` (`collector-sdk/v1alpha1`), a `claim`
   (component and instance ids, collector kind, source system, scope,
   source run, generation, and work-item ids, fencing token, attempt,
   deadline, and config handle), an empty `contract` block, and the
   deploy-pinned `config` object. The host writes this JSON request to
   the child's stdin.
3. Heartbeat the lease while the child runs. The heartbeat interval is
   one third of the configured lease TTL.
4. Read stdout with a 4 MiB cap. The output must be exactly one JSON
   value. Trailing data or output over 4 MiB fails the claim. Child
   stderr is discarded.
5. Handle the outcome:
   - When the result state is complete, commit the result bytes
     unchanged, then complete the claim.
   - Any other result state fails the claim before any commit call: the
     exact terminal state fails terminal (the collector's own verdict),
     and any other state fails retryable.
   - A retryable failure records why it failed (class, bounded message,
     operation, provider status) and when the claim may be tried again.
     Visibility backs off exponentially per attempt (`1s`, `2s`, `4s`,
     ..., capped at `1h`), honoring any larger retry hint from the
     result. Once the attempt budget (`10` by default) is spent, the
     next failure goes terminal instead. No release follows a fail:
     releasing would make the claim visible again immediately and erase
     the failure record.
   - If the collector run or commit fails, the host fails the claim the
     same way: terminal when the error says the producer grant was
     denied or the plane terminally refused the result carrier (a 4xx
     code invalid refusal, such as a complete-state carrier refused on
     identity grounds; a 5xx stays retryable). A producer grant is
     Eshu's permission record stating that a named producer may emit a
     named fact kind.
   - In `--dry-run` mode, the host logs the result byte count and
     SHA-256 hash and commits nothing.

Data in is claims from the claim plane. Data out is the collector's
result bytes committed unchanged, plus structured JSON log lines on
stderr. The host never edits a collector result.

## Protocol boundary: `v1alpha1` and `v1alpha3`

The collector SDK wire protocol has more than one version, and this host
speaks exactly one of them.

- **This host speaks single-call `collector-sdk/v1alpha1`.** Each child
  request carries `protocol_version` `collector-sdk/v1alpha1` and the
  host expects one complete result back. The version literal lives in
  `internal/worker/loop.go`.
- **`collector-sdk/v1alpha3` is paginated.** A `v1alpha3` collector such
  as `eshu-scanner-worker` returns its result as pages on stdout. Eshu
  core's built-in extension host invokes it; this standalone host does
  not.
- **The claim plane enforces the split.** Its single-call commit refuses
  a `v1alpha3` result. The live probe in
  [`internal/worker/testdata/plane-version-probe.json`](../internal/worker/testdata/plane-version-probe.json)
  records the refusal (`protocol_version "collector-sdk/v1alpha3" is not
  a single-call version`) alongside a `v1alpha1` result that passes the
  same check.

Operationally: do not set `ESHU_EXTENSIONHOST_COLLECTOR_PATH` to
`eshu-scanner-worker`. Every commit will be refused. Run scanner workers
through Eshu core, and run `v1alpha1` collectors under this host.

Code pointers: `internal/cutovercontract/contract.go` holds the claim
and runner interfaces, and `internal/adapter/runner.go` implements the
stdio child runner.
