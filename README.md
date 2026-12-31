# eshu-extension-host

Status: live. Ships as the standalone container image
`ghcr.io/eshu-hq/eshu-extension-host` (see [docs/operate.md](docs/operate.md))
and runs alongside Eshu core and `eshu-workflow` deployments, while Eshu core
keeps its built-in host (`eshu-deploy` continues to use core's built-in host by
default). By default it stays idle and runs no collectors until you explicitly
opt in and configure an extension component.

Here's what it is: some Eshu collectors ship as separate one-shot
programs that read one request, write one result, and exit. They
don't poll for work. This host does that part for them. It asks Eshu
for the next job, starts the collector program, keeps the job's
lease alive while it runs, and sends the result back.

```mermaid
flowchart LR
  CP[Eshu claim plane] -->|next claim| H[extension-host<br/>this repo]
  H -->|one JSON request on stdin| COL[Collector program<br/>child process]
  COL -->|one JSON result on stdout| H
  H -->|commit result, then complete| CP
```

In words: the host claims work, runs one collector per claim over
standard input and output, heartbeats while it runs, then commits
the result and completes the claim. But only when you turn claiming
on. A plain start serves health and metrics and touches nothing.

## Protocol boundary: `v1alpha1` here, `v1alpha3` elsewhere

Eshu collectors speak more than one version of the collector SDK
wire protocol, and the two versions in play are not interchangeable:

| Program | Protocol | Who runs it |
|---|---|---|
| `eshu-extension-host` (this repo) | Single-call `collector-sdk/v1alpha1`: one request in, one result out | You, as this standalone binary |
| `eshu-scanner-worker` | Paginated `collector-sdk/v1alpha3`: results come back as pages on stdout | Eshu core's built-in extension host, not this binary |

This host sends `collector-sdk/v1alpha1` on every child request and
commits what the child returns. The claim plane's single-call commit
refuses `collector-sdk/v1alpha3`: a live probe recorded in
[`internal/worker/testdata/plane-version-probe.json`](internal/worker/testdata/plane-version-probe.json)
got `protocol_version "collector-sdk/v1alpha3" is not a single-call
version` for v1alpha3 and passed that check for v1alpha1.

So don't point `ESHU_EXTENSIONHOST_COLLECTOR_PATH` at
`eshu-scanner-worker`. It won't work under this host. Use a collector
that speaks `v1alpha1` here, and let Eshu core run the scanner worker.
The contract details are in [docs/contracts.md](docs/contracts.md).

## How the platform services fit together

Four companion services sit around Eshu core. This repo is the standalone
host in the middle of the diagram.

```mermaid
flowchart LR
    PROV["External Providers<br/>(GitHub, GitLab, AWS, GCP,<br/>Jira, PagerDuty, Bitbucket)"] -->|"signed webhooks"| WH["eshu-webhook<br/>(HTTP service)<br/>verifies & normalizes triggers"]
    WH -->|"POST /api/v1/webhook/intake/*"| CORE["Eshu core<br/>(intake API, reducer,<br/>graph & built-in host)"]
    WF["eshu-workflow<br/>(coordinator + claim-plane)<br/>plans runs & leases work claims"] -->|"leased claims"| EH["eshu-extension-host<br/>(standalone host)<br/>runs single-call collector-sdk/v1alpha1"]
    EH -->|"commit results & complete claim"| WF
    WF -.->|"claim & run coordination"| CORE
    CORE -->|"paginated collector-sdk/v1alpha3<br/>(via core extension host)"| SW["eshu-scanner-worker<br/>(CLI binaries)<br/>4 short-lived scanner programs"]
    SW -->|"stdout result pages"| CORE
```

## When you'd use it, and when you wouldn't

Use it when a deployment needs to run a component collector as a
separate program under this standalone host, with claims turned on.

Skip it if you expect collection on a plain start (you won't get
any), if you need a collector itself (there's no collector logic
here, just the supervisor), or if you need stored state. The host
keeps none. Claims and results live in Eshu.

## Getting it running

The default posture, health only:

```bash
go run ./cmd/extension-host --admin-listen=:8082
curl http://127.0.0.1:8082/healthz   # {"status":"ok","mode":"dark",...}
```

`"mode":"dark"` means the host is idle: claiming is disabled, which
is the default. To actually claim work you need `--claims-enabled` (or `ESHU_EXTENSIONHOST_CUTOVER_ENABLED=true`)
plus the environment in the configuration doc, including the path of
the collector binary to run. `--dry-run` rehearses the enabled flow
without committing results.

## Documentation

| Doc | What's in it |
|---|---|
| [docs/README.md](docs/README.md) | Documentation index: start here |
| [docs/configuration.md](docs/configuration.md) | Quick start (idle and enabled), flags, environment variables, and the cutover gate |
| [docs/operate.md](docs/operate.md) | Container image, health/metrics/logs, troubleshooting, release, and local checks |
| [docs/reference/telemetry.md](docs/reference/telemetry.md) | Metrics (`eshu_dp_component_extension_*` parity plus satellite replay), spans, canonical logs, and the stderr timing relay |
| [docs/contracts.md](docs/contracts.md) | The claim contract and the `v1alpha1` / `v1alpha3` protocol boundary |
| [docs/architecture.md](docs/architecture.md) | Where the host sits in Eshu, stateless boundaries, and Mermaid diagrams |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Local gates, coverage floor, and CI lanes |
| [SECURITY.md](SECURITY.md) | Supported versions, security expectations, and vulnerability reporting |

Vocabulary the docs lean on: a claim is one unit of collector work
handed out by Eshu, a lease is its time limit, a heartbeat extends
that limit, and the claim plane is the Eshu HTTP service handing
claims out. This host is a client of it.

## Related repos

- [eshu](https://github.com/eshu-hq/eshu): core. It runs the claim
  plane this host polls.
- [eshu-sdk](https://github.com/eshu-hq/eshu-sdk): the collector
  contract. Requests sent to child collectors carry protocol version
  `collector-sdk/v1alpha1`.
- The component collectors (for example
  [eshu-collector-aws-cloud](https://github.com/eshu-hq/eshu-collector-aws-cloud)):
  the programs this host can run, one per claim.
- [eshu-deploy](https://github.com/eshu-hq/eshu-deploy): Helm charts and
  Compose files for running the stack.
- [Collector and Reducer Readiness](https://github.com/eshu-hq/eshu/blob/main/docs/public/reference/collector-reducer-readiness.md) and the
  [Repository Map](https://github.com/eshu-hq/eshu/blob/main/REPOSITORIES.md).

## Development

Go `1.26.12` (pinned in `go.mod`). The only external modules are the
published SDK contract and telemetry stack (`eshu-sdk/otel`, `collector`,
`runtimecontract`, `workflowv1`) and its OTEL/Prometheus transitives, locked by the
import-boundary tests and CI. Run `make ci` for lint, tests, and the
race suite with its coverage floor.

## Contributing, security, license

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull
request. Report vulnerabilities privately per [SECURITY.md](SECURITY.md)
(and the org-level
[security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md)),
not as a public issue. The license is MIT; see [LICENSE](LICENSE).
