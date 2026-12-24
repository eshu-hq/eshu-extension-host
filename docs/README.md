# Documentation

Welcome in. This is the map for `eshu-extension-host`, the
standalone host that claims collector work from Eshu and
runs one collector program per claim. By default it does no
collection work at all: `/healthz` reports `"mode":"dark"`,
which means idle, with claiming disabled.

Start with getting started if you want to see the idle mode
for yourself. Head for operate and troubleshoot when you're
turning claims on or figuring out why nothing is being
collected.

| Page | What's in it |
|---|---|
| [Getting started](getting-started/README.md) | Run health-only, then learn what claiming takes |
| [Operate](operate.md) | Run the image, place the collector binary, read health, metrics, and logs |
| [Troubleshoot](troubleshoot.md) | Nothing is being collected, or claims keep failing |
| [Release](release.md) | Publish an image from a version tag |
| [Claim contract](contracts.md) | One claim, start to finish, and the `v1alpha1` / `v1alpha3` protocol boundary |
| [Boundaries](boundaries.md) | Idle by default, no durable state, no database, ever |
| [Configuration](configuration.md) | Flags, environment, and the cutover gate |
| [Architecture](architecture/README.md) | Where the host sits in Eshu |
| [Diagrams](diagrams/README.md) | Every diagram, with captions and text versions |
| [Contributing](contributing/README.md) | Local gates before you open a pull request |

A claim is one unit of collector work handed out by Eshu, a
lease is its time limit, a heartbeat extends that limit, and
the claim plane is the Eshu HTTP service handing claims out.
The [top-level README](../README.md) keeps the short version,
the protocol boundary, and the five-service overview diagram.
