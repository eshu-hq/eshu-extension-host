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
4. Read stdout with a default 4 MiB cap unless
   `ESHU_EXTENSIONHOST_STDOUT_LIMIT_BYTES` (single-activation mode) or
   `stdout_limit_bytes` (multi-activation entry) raises it. The output
   must be exactly one JSON value. Trailing data or output over the
   configured cap fails the claim; downstream `CommitClaimFacts` still
   enforces its own ~4 MiB body cap. Child stderr is captured in a
   bounded 16 KiB tail ring: on failure the error carries redacted
   diagnostics (byte counts, the last redacted line, validated numeric
   figures), never raw child bytes.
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
result bytes committed unchanged (including any top-level `cursor`
object on single-call results or on the final page of paged results,
passed through without persisting cursor state in the host), plus
structured JSON log lines on stderr. The host never edits a collector
result.

## Workflow.v1 read plane and claim enrichment

In addition to the claim and commit routes, `internal/claimplane.Client`
implements the `workflow.v1` read operations (`POST` with
`Workflow-Protocol-Version: 1`, bounded responses, mapping HTTP 404 or
code `not_found` to `cutovercontract.ErrRunNotFound`):

- `POST /workflow.v1/GetRunStatus` (`RunStatusReader`)
- `POST /workflow.v1/ListRuns`
- `POST /workflow.v1/ListCollectorInstances`

When a `ClaimPlane` satisfies the optional `cutovercontract.RunStatusReader`
seam, the worker resolves per-claim `requested_scope_set` metadata on
demand before launching the child:

- **Derived Go reachability scopes** (`go-reachability://repository:r_<hex>`):
  injects `config["host_derived_target"]` (`scope_id`, `repository_id`,
  `source_commit_sha`, `clone_url`) and resolves the
  `github-owner:<host>/<owner>` key for host-minted GitHub App tokens.
- **Sharded vulnerability slot scopes** (`vuln-intel://osv/.../_slot/...`
  and `vuln-intel://first_epss/_slot/...`): injects `claim.scope_queries`
  or `claim.scope_cve_ids` from the matching `requested_scope_set` entry.
- Missing runs or invalid entries fail the claim terminal before child
  launch; transient read-plane faults fail retryable. Ordinary scopes
  skip read calls and stay byte-identical.

## Protocol boundary: `v1alpha1` through `v1alpha4`

The collector SDK wire protocol has more than one version. This host
defaults to single-call `collector-sdk/v1alpha1` and pages on opt-in.

- **Default: single-call `collector-sdk/v1alpha1`.** Each child
  request carries `protocol_version` `collector-sdk/v1alpha1` and the
  host expects one complete result back. The version renders from
  `Config.protocolVersion` in `internal/worker/`.
- **Opt-in: paged `collector-sdk/v1alpha2`/`v1alpha3`/`v1alpha4`.**
  Set `ESHU_EXTENSIONHOST_SDK_PROTOCOL` (or the component manifest
  `runtime.sdkProtocol`) to page. The host re-invokes the child with
  the resume cursor (`cursor`, `continuation_token`, or
  `next_page_token`; `more` or `has_more`) until a final page closes
  the stream, bounded by `ESHU_EXTENSIONHOST_MAX_RESULT_PAGES` (64 by
  default), then commits the reassembled facts and statuses. Only the
  first call is byte-identical to the single-call request; resumed
  calls add a `continuation` key.
- **The claim plane enforces the split.** Its single-call commit refuses
  a `v1alpha3` result. The live probe in
  [`internal/worker/testdata/plane-version-probe.json`](../internal/worker/testdata/plane-version-probe.json)
  records the refusal (`protocol_version "collector-sdk/v1alpha3" is not
  a single-call version`) alongside a `v1alpha1` result that passes the
  same check.

Operationally: a paged collector such as `eshu-scanner-worker` runs
under this host only with its matching `ESHU_EXTENSIONHOST_SDK_PROTOCOL`
set; with the default `v1alpha1`, every paged commit is refused. Run
`v1alpha1` collectors under this host by default, and set the protocol
explicitly for paged ones.

Code pointers: `internal/cutovercontract/contract.go` holds the claim
and runner interfaces, and `internal/adapter/runner.go` implements the
stdio child runner.
