// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Package worker runs the enabled-flow claim loop: poll the plane,
// execute one collector call per held claim, and report the outcome.
// It depends only on the cutovercontract seam (Runner for the child
// process, ClaimPlane for the remote plane), never on a concrete
// adapter or plane client.
package worker
