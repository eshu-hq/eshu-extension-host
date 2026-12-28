// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package registry

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// GrantsFileName is the grants document inside the component home. It
// holds one JSON array of Grant rows. The name is host-local: the
// in-tree registry persists the same rows inside registry.json, while
// this host reads the flat file a deploy pipeline can rewrite
// atomically beside the manifest.
const GrantsFileName = "grants.json"

// Grant reasons mirror the in-tree component grant vocabulary as plain
// strings (this reduction carries no component dependency). ReasonGranted
// marks an allow; every other reason denies fail-closed.
const (
	ReasonGranted          = "granted"
	ReasonRevoked          = "revoked"
	ReasonExpired          = "expired"
	ReasonNoMatchingGrant  = "no_matching_grant"
	ReasonScopeMismatch    = "scope_mismatch"
	ReasonSchemaNotCovered = "schema_not_covered"
	ReasonGrantsUnreadable = "grants_unreadable"
)

// Grant is one core-issued producer authorization row: who may emit,
// what kind and schema versions, in which scope, until when. It mirrors
// the in-tree component.ProducerGrant field-for-field so a deploy
// pipeline can publish one document for both hosts. Like its in-tree
// twin, a zero ExpiresAt is already expired: only now.Before(ExpiresAt)
// is live.
type Grant struct {
	ProducerID     string    `json:"producer_id"`
	Version        string    `json:"version"`
	Kind           string    `json:"kind"`
	SchemaVersions []string  `json:"schema_versions"`
	Scope          string    `json:"scope"`
	ExpiresAt      time.Time `json:"expires_at"`
	Revoked        bool      `json:"revoked"`
}

// GrantsPath names the grants document for one component home.
func GrantsPath(home string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(home)), GrantsFileName)
}

// ReadGrants reads and decodes the grants document for one component
// home. A missing home, an unreadable file, or a corrupt document is an
// error: callers deny on it (ReasonGrantsUnreadable), never allow. A
// well-formed empty array reads as zero grants, which denies every
// governed kind with ReasonNoMatchingGrant.
func ReadGrants(home string) ([]Grant, error) {
	trimmed := strings.TrimSpace(home)
	if trimmed == "" {
		return nil, fmt.Errorf("registry: component home is required")
	}
	// #nosec G304 -- path is the deploy-time operator-configured
	// component home plus the fixed grants file name, never claim
	// payload or network input.
	raw, err := os.ReadFile(GrantsPath(trimmed))
	if err != nil {
		return nil, fmt.Errorf("registry: read component grants: %w", err)
	}
	var grants []Grant
	if err := json.Unmarshal(raw, &grants); err != nil {
		return nil, fmt.Errorf("registry: decode component grants: %w", err)
	}
	if grants == nil {
		grants = []Grant{}
	}
	return grants, nil
}

// FileGrants is the live GrantSource for one holder: every Granted call
// re-reads the on-disk grants, so a grant revoked during execution
// fails the next check closed without rebuilding the client. It is safe
// for concurrent use (no shared state) and stdlib-only, so it satisfies
// the claim-plane GrantSource interface structurally without importing
// it. A read failure denies with ReasonGrantsUnreadable, never allows.
type FileGrants struct {
	// Home is the component home holding grants.json.
	Home string
	// ProducerID is the pinned holder every decision evaluates under.
	ProducerID string
	// Now supplies the evaluation clock; nil reads the wall clock (UTC).
	Now func() time.Time
}

// Granted evaluates the live on-disk rows for the pinned producer. The
// reason names the furthest gate a matching grant cleared, mirroring
// the in-tree classification.
func (s FileGrants) Granted(producerID string) (bool, string) {
	grants, err := ReadGrants(s.Home)
	if err != nil {
		return false, ReasonGrantsUnreadable
	}
	if strings.TrimSpace(producerID) != strings.TrimSpace(s.ProducerID) {
		return false, ReasonNoMatchingGrant
	}
	return authorizeProducer(grants, s.ProducerID, s.now())
}

// now reads the evaluation clock, defaulting to the wall clock (UTC).
func (s FileGrants) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// authorizeProducer reports whether any live row authorizes the holder
// at all: a matching unrevoked unexpired grant. It is the admission
// predicate the claim-plane client runs before any byte touches the
// wire; the per-emission fact check below is stricter.
func authorizeProducer(grants []Grant, producerID string, now time.Time) (bool, string) {
	var matched, unrevoked, live bool
	for _, grant := range grants {
		if grant.ProducerID != producerID {
			continue
		}
		matched = true
		if grant.Revoked {
			continue
		}
		unrevoked = true
		if !now.Before(grant.ExpiresAt) {
			continue
		}
		live = true
	}
	switch {
	case !matched:
		return false, ReasonNoMatchingGrant
	case !unrevoked:
		return false, ReasonRevoked
	case !live:
		return false, ReasonExpired
	default:
		return true, ReasonGranted
	}
}

// EmissionFact is one emitted fact the per-emission recheck evaluates:
// its kind and schema version. Kinds no grant names need no grant and
// always pass; every named kind must clear the full gate below.
type EmissionFact struct {
	Kind          string
	SchemaVersion string
}

// AuthorizeEmission rechecks every emitted fact against the live grant
// set, mirroring the in-tree per-emission recheck: a grant revoked
// after activation fails the next result closed instead of emitting
// under a dead authorization. It returns nil when every fact passes and
// a *DenyError naming the first failing fact otherwise. A grant read
// failure (readErr != nil) denies any result that emits facts with
// ReasonGrantsUnreadable — the host cannot prove the kinds need no
// grant — while a fact-free result still passes: nothing emitted needs
// no authorization.
func AuthorizeEmission(grants []Grant, readErr error, producerID, version string, facts []EmissionFact, scopes []string, now time.Time) error {
	if readErr != nil {
		if len(facts) == 0 {
			return nil
		}
		return &DenyError{Reason: ReasonGrantsUnreadable, ProducerID: producerID, Kind: strings.TrimSpace(facts[0].Kind)}
	}
	for _, fact := range facts {
		if reason := classifyEmission(grants, producerID, version, fact.Kind, fact.SchemaVersion, scopes, now); reason != ReasonGranted {
			return &DenyError{Reason: reason, ProducerID: producerID, Kind: strings.TrimSpace(fact.Kind)}
		}
	}
	return nil
}

// classifyEmission returns ReasonGranted when the grants authorize one
// emission, else the single deny reason. It mirrors the in-tree
// component.ClassifyEmission predicate-for-predicate, except the
// core-owned gate: without the facts package, a kind is governed when
// any grant names it. A deny names the furthest gate a matching grant
// cleared: no grant for the producer, version, and kind; every match
// revoked; every unrevoked match expired; a live match whose scope the
// declared scopes do not carry; or a live in-scope match that does not
// cover the schema version.
func classifyEmission(grants []Grant, producerID, version, kind, schemaVersion string, scopes []string, now time.Time) string {
	kind = strings.TrimSpace(kind)
	if !governedByGrants(grants, kind) {
		return ReasonGranted
	}
	normalized := normalizeVersion(version)
	var matched, unrevoked, live, inScope bool
	for _, grant := range grants {
		if grant.ProducerID != producerID || grant.Kind != kind ||
			normalizeVersion(grant.Version) != normalized {
			continue
		}
		matched = true
		if grant.Revoked {
			continue
		}
		unrevoked = true
		if !now.Before(grant.ExpiresAt) {
			continue
		}
		live = true
		if !scopeDeclared(scopes, grant.Scope) {
			continue
		}
		inScope = true
		if schemaCovered(grant.SchemaVersions, schemaVersion) {
			return ReasonGranted
		}
	}
	switch {
	case !matched:
		return ReasonNoMatchingGrant
	case !unrevoked:
		return ReasonRevoked
	case !live:
		return ReasonExpired
	case !inScope:
		return ReasonScopeMismatch
	default:
		return ReasonSchemaNotCovered
	}
}

// governedByGrants reports whether any grant names the kind. Grant-named
// kinds are the governed set: the host cannot consult the core fact-kind
// table, so the published authorizations define what needs one.
func governedByGrants(grants []Grant, kind string) bool {
	if strings.TrimSpace(kind) == "" {
		return false
	}
	for _, grant := range grants {
		if grant.Kind == kind {
			return true
		}
	}
	return false
}

// scopeDeclared reports whether scope is one of the declared scopes.
// Empty scopes never match, mirroring the in-tree grant decision: a
// grant scoped nowhere authorizes nothing.
func scopeDeclared(scopes []string, scope string) bool {
	if strings.TrimSpace(scope) == "" {
		return false
	}
	for _, declared := range scopes {
		if scope == declared {
			return true
		}
	}
	return false
}

// schemaCovered reports whether the grant's schema versions cover the
// emitted version. An empty grant list covers only the empty version,
// mirroring the in-tree slices.Contains predicate exactly.
func schemaCovered(covered []string, schemaVersion string) bool {
	for _, version := range covered {
		if version == schemaVersion {
			return true
		}
	}
	return false
}

// normalizeVersion canonicalizes a grant version for identity
// comparison, mirroring the in-tree rule: surrounding whitespace is
// ignored and the v prefix is optional, so "v0.1.0" and "0.1.0" name
// the same grant.
func normalizeVersion(version string) string {
	trimmed := strings.TrimSpace(version)
	if strings.HasPrefix(trimmed, "v") {
		return trimmed
	}
	return "v" + trimmed
}
