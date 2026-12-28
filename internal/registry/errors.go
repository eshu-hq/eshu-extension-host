// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package registry

import (
	"fmt"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

// DenyError is one fail-closed grant denial. It names the holder
// identity, the denied kind, and the vocabulary reason only: never
// payloads, credentials, or grant contents. It unwraps to
// cutovercontract.ErrGrantDenied so the worker's outcome partition
// routes it terminal through the same errors.Is check as every other
// seam denial.
type DenyError struct {
	Reason     string
	ProducerID string
	Kind       string
}

func (e *DenyError) Error() string {
	if e.Kind == "" {
		return fmt.Sprintf("registry: producer grant denied for %q: %s", e.ProducerID, e.Reason)
	}
	return fmt.Sprintf("registry: producer grant denied for %q kind %q: %s", e.ProducerID, e.Kind, e.Reason)
}

// Unwrap exposes the seam-wide denial sentinel for errors.Is checks.
func (e *DenyError) Unwrap() error { return cutovercontract.ErrGrantDenied }
