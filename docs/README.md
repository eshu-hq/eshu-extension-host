# Documentation

This is the documentation map for `eshu-extension-host`, the standalone
host that claims collector work from Eshu and runs one collector program
per claim. By default it does no collection work at all: `/healthz`
reports `"mode":"dark"`, which means idle with claiming disabled.

Start with [Configuration and quick start](configuration.md) to verify
idle mode and see what enabling claims requires. Head to
[Operate](operate.md) when deploying the image, diagnosing idle or
failing claims, or cutting a release.

| Page | What's in it |
|---|---|
| [Configuration and quick start](configuration.md) | Run health-only, enable claiming, flags, environment variables, and the cutover gate |
| [Operate](operate.md) | Container image, collector wiring, health/metrics/logs, troubleshooting, release, and local checks |
| [Telemetry reference](reference/telemetry.md) | Exposed metrics, spans, log fields, satellite telemetry replay, and stderr relay behavior |
| [Claim contract](contracts.md) | One claim start to finish, retry/terminal rules, and the `v1alpha1` / `v1alpha3` protocol boundary |
| [Architecture and boundaries](architecture.md) | Place in Eshu, idle-by-default and stateless boundaries, and Mermaid diagrams with text versions |
| [Contributing](../CONTRIBUTING.md) | Local gates, coverage floor, and CI lanes |

Vocabulary used across these docs: a **claim** is one unit of collector
work handed out by Eshu, a **lease** is its time limit, a **heartbeat**
extends that limit while the collector runs, and the **claim plane** is
the Eshu HTTP service handing claims out. The
[top-level README](../README.md) keeps the short overview, protocol
boundary summary, and five-service platform diagram.
