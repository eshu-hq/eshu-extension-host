# Security Policy

## Supported Versions

Security fixes target the latest tagged release and `main`.

| Version | Supported |
| ------- | --------- |
| Latest  | Yes       |
| Older   | No        |

## Reporting a Vulnerability

Do not open a public GitHub issue for security problems.

1. Use [GitHub private vulnerability reporting](https://github.com/eshu-hq/eshu-extension-host/security/advisories/new) or follow the [organization security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md).
2. Include impact, reproduction steps, affected components, and any suggested mitigation.

## Security Expectations for `eshu-extension-host`

- In default idle mode, the host runs no collectors and requires no credentials,
  volumes, or network access until explicitly opted in.
- With `ESHU_COMPONENT_HOME` configured, `<home>/grants.json` is re-read on
  every claim and emission; unreadable or corrupt grant files fail closed rather
  than allowing ungranted facts.
- Host-minted GitHub App tokens (`ESHU_GITHUB_APP_*`) are held in memory,
  injected per claim only via stdin `config["host_github_app_token"]` for
  configured `host_minted` or derived targets, rejected if statically configured
  alongside an active minter, and never passed on argv or logged.
- Never commit credentials, private keys, or tokens to the repository or tests.
