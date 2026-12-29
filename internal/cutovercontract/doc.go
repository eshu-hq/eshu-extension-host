// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Package cutovercontract pins the seam between the worker loop and its
// two collaborators: the adapter runner (child process over stdio) and
// the claim-plane client (claim/lease/heartbeat/commit over HTTP).
//
// The shapes mirror the in-tree behavior the standalone cutover client
// speaks (eshu go/cmd/collector-component-extension): wire values cross
// the seam as raw JSON with explicit byte limits, and stderr figures
// cross as the numbers-only diagnostics types in diagnostics.go. The
// worker loop depends only on these interfaces.
package cutovercontract
