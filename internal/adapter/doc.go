// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Package adapter runs one collector call as a child process over stdio.
//
// The shape mirrors the in-tree process runner behavior
// (eshu go/internal/collector/extensionhost/process.go: bounded stdout, a
// fail-closed truncation verdict, strict result decode, context cancel
// killing the child): ProcessRunner satisfies cutovercontract.Runner
// and its DetailedRunner upgrade. External imports stay inside the
// SDK-telemetry boundary (eshu-sdk/otel for W3C env propagation; see
// cmd/extension-host boundary tests).
package adapter
