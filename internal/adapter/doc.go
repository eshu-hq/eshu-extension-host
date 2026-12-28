// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Package adapter runs one collector call as a child process over stdio.
//
// The shape mirrors the in-tree process runner behavior
// (eshu go/internal/collector/extensionhost/process.go: bounded stdout, a
// fail-closed truncation verdict, strict result decode, context cancel
// killing the child) reduced to stdlib-only raw JSON: the method set is
// identical to cutovercontract.Runner, which the worker loop binds
// against. This package must not import the contract package — or anything
// outside the standard library — so the dark binary keeps its stdlib-only
// boundary (see cmd/extension-host TestModuleImportsAreStdlibOnly).
package adapter
