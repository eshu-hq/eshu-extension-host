// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package registry reads the component home (ESHU_COMPONENT_HOME): the
// on-disk producer grants, the component manifest, and the activation
// record. It is the extracted host's stdlib-only mirror of the in-tree
// component registry read paths (eshu go/internal/component): file
// layout and grant predicates match, while writes, verification, and
// policy checks stay core-owned and are deliberately absent.
//
// The host re-reads the grants file on every emission, so a revocation
// written to disk during execution fails the next claim result closed
// instead of emitting under a dead authorization. Every read failure —
// missing home, unreadable file, corrupt JSON — denies, never allows.
package registry
