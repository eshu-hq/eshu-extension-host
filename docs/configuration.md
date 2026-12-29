# Configuration and quick start

`eshu-extension-host` has four command-line flags, a small set of
environment variables for enabled mode, and no configuration file. The
flag surface is fixed, so an unknown flag fails at startup rather than
being ignored.

## Quick start

Start in the default idle posture first (claiming disabled, which
`/healthz` reports as `"mode":"dark"`). A plain start serves health,
readiness, and metrics and touches nothing else:

```bash
go run ./cmd/extension-host --admin-listen=:8082
```

Verify the idle posture on the admin listener:

```bash
curl http://127.0.0.1:8082/healthz
curl http://127.0.0.1:8082/metrics
```

`/healthz` returns `{"status":"ok","mode":"dark","claims_enabled":0,"version":"dev"}`
and `/metrics` reports `extension_host_claims_enabled 0`.

To claim and run work, open the cutover gate with `--claims-enabled` (or
`ESHU_EXTENSIONHOST_CUTOVER_ENABLED=true`) and supply the required
enabled-mode environment variables below, including the path to the
collector binary:

```bash
ESHU_EXTENSIONHOST_COLLECTOR_PATH=/path/to/collector \
  ./extension-host --claims-enabled
```

Set the remaining required variables from the table below before running
in enabled mode; startup reports missing or invalid variables one at a
time. Add `--dry-run` to rehearse the enabled flow without committing
results. `mode` becomes `"enabled"` and `extension_host_claims_enabled`
becomes `1` only when claims are on. For what happens during a claim,
see the [claim contract](contracts.md).

## Flags

| Flag | Default | What it does |
|---|---|---|
| `--admin-listen` | `:8082` | Address for `/healthz`, `/readyz`, `/metrics` |
| `--version` | off | Print the stamped build version and exit |
| `--claims-enabled` | `false` | Turn on the claim loop |
| `--dry-run` | `false` | Log results instead of committing (requires claims enabled) |

`--dry-run` is a rehearsal mode. Claims, leases, and heartbeats run for
real, while results are only logged (byte count and SHA-256 hash) and
never committed or completed. Passing `--dry-run` without claims enabled
is a startup error, not a silent no-op.

## The cutover gate

Claiming turns on in two ways: pass `--claims-enabled`, or set
`ESHU_EXTENSIONHOST_CUTOVER_ENABLED` to exactly one of the
`strconv.ParseBool` true spellings (`1`, `t`, `T`, `TRUE`, `true`,
`True`). Blank, `0`, `f`, `F`, `FALSE`, `false`, or `False` stay dark.
Any other spelling (such as `yes` or `2`) fails at startup, naming the
variable but never its value.

Note one sharp edge: `--claims-enabled=false` does not override a
true-valued `ESHU_EXTENSIONHOST_CUTOVER_ENABLED`. If the environment
variable enables, claims stay on. Check `/healthz` whenever you need
to confirm the active mode.

## Environment for the enabled path

These variables are read in `cmd/extension-host/wireup.go` and
`internal/worker/config.go`. None of them are needed in the default idle
mode (`"mode":"dark"`).

| Variable | Required | What it does |
|---|---|---|
| `ESHU_EXTENSIONHOST_CUTOVER_ENABLED` | No | A Go true spelling (`1`, `t`, `true`) turns claims on |
| `ESHU_EXTENSIONHOST_COLLECTOR_PATH` | Yes, when enabled, unless the component home resolves one | Collector binary to run per claim (wins over the component home) |
| `ESHU_COMPONENT_HOME` | No | Component home holding `grants.json`, `manifest.json`, and `activation.json`; enables live grant re-reads and backs up collector resolution |
| `ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID` | Yes, when enabled | Producer identity checked against grants |
| `ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION` | Yes, when enabled | Producer version (checked as set, not sent) |
| `ESHU_COMPONENT_COLLECTOR_INSTANCE_ID` | Yes, when enabled | Instance half of the claim match, never derived from the producer id |
| `ESHU_COMPONENT_COLLECTOR_SCOPE_KIND` | No, default `component` | Collector kind to claim, also the scope kind sent to the child |
| `ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE` | Yes, when enabled | Config handle echoed in each child request |
| `ESHU_COMPONENT_COLLECTOR_CONFIG_PATH` | Yes, when enabled | File holding the JSON extension config object sent on each child request |
| `ESHU_WORKFLOW_CLAIM_PLANE_URL` | Yes, when enabled | Claim plane base URL (`http` or `https`) |
| `ESHU_COMPONENT_COLLECTOR_POLL_INTERVAL` | No, default `1s` | Wait between empty polls |
| `ESHU_COMPONENT_COLLECTOR_CLAIM_LEASE_TTL` | No, default `60s` | Requested lease length; heartbeat interval is one third of it |
| `ESHU_COMPONENT_COLLECTOR_CLAIM_MAX_ATTEMPTS` | No, default `10` | Attempt budget: a retryable failure at this attempt goes terminal instead of requeueing |
| `ESHU_EXTENSIONHOST_SDK_PROTOCOL` | No, default `collector-sdk/v1alpha1` | Child wire version (`v1alpha1`–`v1alpha4`); `v1alpha2`+ runs the paged continuation loop; the component manifest backs up a blank knob |
| `ESHU_EXTENSIONHOST_MAX_RESULT_PAGES` | No, default `64` | Page bound for one paged claim; breaching it fails the claim terminal |
| `ESHU_EXTENSIONHOST_ACTIVATIONS_PATH` | No | Optional JSON array file of multi-activation worker entries; when unset, single-activation environment mode runs unchanged |
| `ESHU_GITHUB_APP_ID` | No (all-or-nothing with private key & installations) | GitHub App ID used to sign RS256 JWTs for host-minted installation tokens |
| `ESHU_GITHUB_APP_PRIVATE_KEY` | No (all-or-nothing with app id & installations) | RSA PKCS#1 or PKCS#8 PEM private key (multiline or single-line); always scrubbed from child process environments |
| `ESHU_GITHUB_APP_INSTALLATIONS` | No (all-or-nothing with app id & private key) | JSON object mapping scope IDs or `github-owner:<host>/<owner>` keys to positive integer installation IDs |

Notes on specific variables:

- **Collector binary resolution:** `ESHU_EXTENSIONHOST_COLLECTOR_PATH`
  wins when set and must name an executable file (a bare command name
  resolves through `PATH`). Otherwise the host resolves inside
  `ESHU_COMPONENT_HOME`: the activation override first, the manifest
  `collectorBinary` second, then `collector`, `bin/collector`, and
  `bin/component-collector`. Absolute manifest paths and parent
  escapes refuse; neither source resolving fails startup.
- **Component home and live grants:** with `ESHU_COMPONENT_HOME` set,
  the host re-reads `<home>/grants.json` on every claim and on every
  emission, so a revocation written mid-run fails the next result
  terminal with no commit. Unreadable or corrupt grants deny, never
  allow. A fact-free result still passes an unreadable grant set. With
  the home unset, the host keeps its original static-grant behavior.
  The home's `manifest.json` (`sdkProtocol`, `collectorBinary`) and
  `activation.json` (`collector_binary`) back up the SDK protocol and
  collector resolution above.
- **SDK protocol:** `v1alpha1` stays single-call with byte-identical
  wire bytes. `v1alpha2` through `v1alpha4` run the paged continuation
  loop: the host re-invokes the child with the resume cursor until a
  final page closes the stream (at most `ESHU_EXTENSIONHOST_MAX_RESULT_PAGES`
  pages), then commits the reassembled facts and statuses. Framing
  violations (skipped indexes, drifting totals, short assemblies) fail
  terminal. A `v1alpha1` answer carrying a page envelope fails terminal
  the same way, since the single-call lane cannot fetch later pages.
- **Producer identity and version:** `ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID`
  and `ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION` identify the fact
  producer for grant evaluation. The version is required at startup even
  though the host does not send it on the wire.
- **Instance id:** `ESHU_COMPONENT_COLLECTOR_INSTANCE_ID` is never
  derived from the producer id. Set it explicitly or startup fails.
- **Extension config file:** `ESHU_COMPONENT_COLLECTOR_CONFIG_PATH` must
  point to a readable file containing one JSON object (the collector
  instance id plus targets, pinned at deploy time from the fleet worker
  entry), which is cloned into every child request. A missing,
  unreadable, or non-object file fails at startup so the child never
  runs blind.
- **Safe startup errors:** Startup errors name the missing or invalid
  variable, never its value or file contents, so credentials and
  settings do not leak into logs.
- **Multi-activation mode (`ESHU_EXTENSIONHOST_ACTIVATIONS_PATH`):**
  When set, the file must hold a non-empty JSON array of activation
  objects (`instance_id`, `producer_id`, `producer_version`,
  `scope_kind`, `scopes`, `config_handle`, `collector_path`,
  `collector_args`, `stdout_limit_bytes`,
  `component_home`, `config_path`, `extension_config`, `sdk_protocol`,
  `max_result_pages`, `poll_interval`, `lease_ttl`, `max_attempts`).
  Single-activation mode also accepts optional
  `ESHU_EXTENSIONHOST_COLLECTOR_ARGS` (JSON string array) and
  `ESHU_EXTENSIONHOST_STDOUT_LIMIT_BYTES` (positive integer).
  Startup fails closed on an empty list, duplicate `instance_id`,
  missing required fields, or unexecutable collector path before opening
  the admin listener, then runs one `worker.Loop` goroutine per
  activation concurrently under the shared context.
- **Host-minted GitHub App tokens (`ESHU_GITHUB_APP_*`):** Opt-in
  all-or-nothing; leaving all three variables unset disables the minter,
  while partial or malformed configuration fails startup closed naming
  only the variable. Tokens are cached in memory until 5 minutes before
  expiry and injected per claim into `config["host_github_app_token"]`
  (`{"token","scope_id"}`) only for targets with
  `auth_mode: "host_minted"` or derived Go reachability targets. Static
  config defining `host_github_app_token` is rejected at startup when
  the minter is active, unmapped scopes fail closed (`auth_denied`), and
  all three `ESHU_GITHUB_APP_*` variables are unconditionally scrubbed
  from child collector environments.
