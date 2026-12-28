// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Command extension-host is the standalone extension host binary:
// dark by default, serving operator health only, with the enabled claim
// flow behind the cutover gate (--claims-enabled or
// ESHU_EXTENSIONHOST_CUTOVER_ENABLED=true). Dark mode never opens Postgres,
// never dials a claim plane, and never claims work; enabled mode polls the
// plane and runs one collector call per held claim until SIGTERM/SIGINT.
// --dry-run shadows the enabled flow: claims, leases, and heartbeats run
// for real while the commit step only logs the result shape.
package main
