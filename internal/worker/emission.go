// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package worker

import (
	"encoding/json"
	"strings"

	"github.com/eshu-hq/eshu-extension-host/internal/registry"
)

// authorizeResultEmission re-reads the live on-disk grants and rechecks
// every emitted fact before the result routes anywhere. When no
// component home is configured it is a no-op, preserving the original
// holder-level behavior byte-for-byte. When a home is configured, a
// grant revoked during execution fails the next claim result closed
// with an error wrapping cutovercontract.ErrGrantDenied, so the
// outcome partition fails the claim terminal. A denial names the
// holder, the kind, and the vocabulary reason only.
func authorizeResultEmission(cfg Config, resultJSON []byte) error {
	home := strings.TrimSpace(cfg.ComponentHome)
	if home == "" {
		return nil
	}
	grants, readErr := registry.ReadGrants(home)
	return registry.AuthorizeEmission(grants, readErr, cfg.ProducerID, cfg.ProducerVersion,
		resultFacts(resultJSON), []string{cfg.Scopes}, cfg.now())
}

// emissionFactShape is the read-subset of one collector fact the
// emission recheck evaluates: its kind and schema version. Every other
// fact field rides past untouched: the recheck never interprets
// payloads.
type emissionFactShape struct {
	Kind          string `json:"kind"`
	SchemaVersion string `json:"schema_version"`
}

// resultFacts extracts the emitted facts from one collector result.
// Anything but well-formed JSON of this shape reads as zero facts:
// the result router fails the same bytes retryable right after, so
// the emission check must not invent a verdict of its own here.
func resultFacts(resultJSON []byte) []registry.EmissionFact {
	var envelope struct {
		Facts []emissionFactShape `json:"facts"`
	}
	if err := json.Unmarshal(resultJSON, &envelope); err != nil {
		return nil
	}
	facts := make([]registry.EmissionFact, 0, len(envelope.Facts))
	for _, fact := range envelope.Facts {
		facts = append(facts, registry.EmissionFact{
			Kind:          fact.Kind,
			SchemaVersion: fact.SchemaVersion,
		})
	}
	return facts
}
