// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package registry

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

// errGrantsUnreadable stands in for a grants-file read failure.
var errGrantsUnreadable = errors.New("registry: read component grants: test failure")

var testNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func liveGrant() Grant {
	return Grant{
		ProducerID:     "producer-1",
		Version:        "v0.1.0",
		Kind:           "aws.ec2.instance",
		SchemaVersions: []string{"v1"},
		Scope:          "scope-1",
		ExpiresAt:      testNow.Add(time.Hour),
	}
}

func writeGrants(t *testing.T, grants string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, GrantsFileName), []byte(grants), 0o600); err != nil {
		t.Fatalf("write grants: %v", err)
	}
	return home
}

func TestReadGrantsValid(t *testing.T) {
	home := writeGrants(t, `[{"producer_id":"producer-1","version":"v0.1.0","kind":"aws.ec2.instance","schema_versions":["v1"],"scope":"scope-1","expires_at":"2026-12-01T13:00:00Z","revoked":false}]`)
	grants, err := ReadGrants(home)
	if err != nil {
		t.Fatalf("ReadGrants error = %v", err)
	}
	if len(grants) != 1 || grants[0].ProducerID != "producer-1" || grants[0].Kind != "aws.ec2.instance" {
		t.Fatalf("ReadGrants = %+v, want the one written row", grants)
	}
}

func TestReadGrantsEmptyArray(t *testing.T) {
	home := writeGrants(t, `[]`)
	grants, err := ReadGrants(home)
	if err != nil {
		t.Fatalf("ReadGrants error = %v", err)
	}
	if len(grants) != 0 {
		t.Fatalf("ReadGrants = %+v, want zero grants", grants)
	}
}

func TestReadGrantsFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		home func(t *testing.T) string
	}{
		{"blank home", func(t *testing.T) string { return "   " }},
		{"missing file", func(t *testing.T) string { return t.TempDir() }},
		{"corrupt json", func(t *testing.T) string { return writeGrants(t, `[{not json`) }},
		{"wrong shape", func(t *testing.T) string { return writeGrants(t, `{"producer_id":"p"}`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ReadGrants(tc.home(t)); err == nil {
				t.Fatal("ReadGrants = nil error, want fail-closed")
			}
		})
	}
}

func TestFileGrantsLiveReread(t *testing.T) {
	home := writeGrants(t, `[{"producer_id":"producer-1","version":"v0.1.0","kind":"k","schema_versions":["v1"],"scope":"s","expires_at":"2026-12-01T13:00:00Z","revoked":false}]`)
	src := FileGrants{Home: home, ProducerID: "producer-1", Now: func() time.Time { return testNow }}
	if ok, reason := src.Granted("producer-1"); !ok || reason != ReasonGranted {
		t.Fatalf("Granted = %v/%q, want true/granted", ok, reason)
	}
	// A revocation written to disk during execution fails the next
	// check closed without rebuilding the source.
	if err := os.WriteFile(filepath.Join(home, GrantsFileName), []byte(`[{"producer_id":"producer-1","version":"v0.1.0","kind":"k","schema_versions":["v1"],"scope":"s","expires_at":"2026-12-01T13:00:00Z","revoked":true}]`), 0o600); err != nil {
		t.Fatalf("revoke on disk: %v", err)
	}
	if ok, reason := src.Granted("producer-1"); ok || reason != ReasonRevoked {
		t.Fatalf("Granted after revoke = %v/%q, want false/revoked", ok, reason)
	}
}

func TestFileGrantsDenies(t *testing.T) {
	expired := liveGrant()
	expired.ExpiresAt = testNow.Add(-time.Hour)
	_ = expired
	for _, tc := range []struct {
		name       string
		grants     string
		producer   string
		reason     string
		unreadable bool
	}{
		{"no matching grant", `[]`, "producer-1", ReasonNoMatchingGrant, false},
		{"wrong producer", `[{"producer_id":"other","version":"v0.1.0","kind":"k","schema_versions":["v1"],"scope":"s","expires_at":"2026-12-01T13:00:00Z","revoked":false}]`, "producer-1", ReasonNoMatchingGrant, false},
		{"revoked", `[{"producer_id":"producer-1","version":"v0.1.0","kind":"k","schema_versions":["v1"],"scope":"s","expires_at":"2026-12-01T13:00:00Z","revoked":true}]`, "producer-1", ReasonRevoked, false},
		{"expired", `[{"producer_id":"producer-1","version":"v0.1.0","kind":"k","schema_versions":["v1"],"scope":"s","expires_at":"2026-12-01T11:00:00Z","revoked":false}]`, "producer-1", ReasonExpired, false},
		{"zero expiry is expired", `[{"producer_id":"producer-1","version":"v0.1.0","kind":"k","schema_versions":["v1"],"scope":"s","expires_at":"0001-01-01T00:00:00Z","revoked":false}]`, "producer-1", ReasonExpired, false},
		{"wrong holder param", `[{"producer_id":"producer-1","version":"v0.1.0","kind":"k","schema_versions":["v1"],"scope":"s","expires_at":"2026-12-01T13:00:00Z","revoked":false}]`, "producer-9", ReasonNoMatchingGrant, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := writeGrants(t, tc.grants)
			src := FileGrants{Home: home, ProducerID: "producer-1", Now: func() time.Time { return testNow }}
			if ok, reason := src.Granted(tc.producer); ok || reason != tc.reason {
				t.Fatalf("Granted = %v/%q, want false/%q", ok, reason, tc.reason)
			}
		})
	}
}

func TestFileGrantsUnreadableDenies(t *testing.T) {
	src := FileGrants{Home: filepath.Join(t.TempDir(), "missing"), ProducerID: "producer-1"}
	if ok, reason := src.Granted("producer-1"); ok || reason != ReasonGrantsUnreadable {
		t.Fatalf("Granted = %v/%q, want false/grants_unreadable", ok, reason)
	}
	src = FileGrants{Home: writeGrants(t, `[{broken`), ProducerID: "producer-1"}
	if ok, reason := src.Granted("producer-1"); ok || reason != ReasonGrantsUnreadable {
		t.Fatalf("Granted corrupt = %v/%q, want false/grants_unreadable", ok, reason)
	}
}

func TestAuthorizeEmission(t *testing.T) {
	grant := liveGrant()
	scopes := []string{"scope-1"}
	facts := []EmissionFact{{Kind: "aws.ec2.instance", SchemaVersion: "v1"}}
	if err := AuthorizeEmission([]Grant{grant}, nil, "producer-1", "v0.1.0", facts, scopes, testNow); err != nil {
		t.Fatalf("AuthorizeEmission error = %v, want allow", err)
	}
	// The v prefix is optional on both sides of the identity.
	if err := AuthorizeEmission([]Grant{grant}, nil, "producer-1", "0.1.0", facts, scopes, testNow); err != nil {
		t.Fatalf("AuthorizeEmission unprefixed version error = %v, want allow", err)
	}
	// An unreadable grant set still passes a fact-free result: nothing
	// emitted needs no authorization.
	if err := AuthorizeEmission(nil, errGrantsUnreadable, "producer-1", "v0.1.0", nil, scopes, testNow); err != nil {
		t.Fatalf("AuthorizeEmission unreadable fact-free error = %v, want allow", err)
	}
}

func TestAuthorizeEmissionDenies(t *testing.T) {
	grant := liveGrant()
	scopes := []string{"scope-1"}
	facts := []EmissionFact{{Kind: "aws.ec2.instance", SchemaVersion: "v1"}}
	for _, tc := range []struct {
		name     string
		grants   []Grant
		readErr  error
		producer string
		version  string
		scopes   []string
		facts    []EmissionFact
		reason   string
	}{
		{"producer mismatch", []Grant{grant}, nil, "producer-9", "v0.1.0", scopes, facts, ReasonNoMatchingGrant},
		{"version mismatch", []Grant{grant}, nil, "producer-1", "v9.9.9", scopes, facts, ReasonNoMatchingGrant},
		{"revoked", []Grant{func() Grant { g := grant; g.Revoked = true; return g }()}, nil, "producer-1", "v0.1.0", scopes, facts, ReasonRevoked},
		{"expired", []Grant{func() Grant { g := grant; g.ExpiresAt = testNow.Add(-time.Minute); return g }()}, nil, "producer-1", "v0.1.0", scopes, facts, ReasonExpired},
		{"scope mismatch", []Grant{grant}, nil, "producer-1", "v0.1.0", []string{"scope-9"}, facts, ReasonScopeMismatch},
		{"schema not covered", []Grant{grant}, nil, "producer-1", "v0.1.0", scopes, []EmissionFact{{Kind: "aws.ec2.instance", SchemaVersion: "v2"}}, ReasonSchemaNotCovered},
		{"ungranted kind denied", []Grant{grant}, nil, "producer-1", "v0.1.0", scopes, []EmissionFact{{Kind: "other.widget", SchemaVersion: "v1"}}, ReasonNoMatchingGrant},
		{"empty grant set denies facts", nil, nil, "producer-1", "v0.1.0", scopes, facts, ReasonNoMatchingGrant},
		{"empty kind denied", []Grant{grant}, nil, "producer-1", "v0.1.0", scopes, []EmissionFact{{Kind: "", SchemaVersion: "v1"}}, ReasonNoMatchingGrant},
		{"unreadable denies governed", nil, errGrantsUnreadable, "producer-1", "v0.1.0", scopes, facts, ReasonGrantsUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := AuthorizeEmission(tc.grants, tc.readErr, tc.producer, tc.version, tc.facts, tc.scopes, testNow)
			if err == nil {
				t.Fatal("AuthorizeEmission = nil, want denial")
			}
			var denied *DenyError
			if !errors.As(err, &denied) {
				t.Fatalf("AuthorizeEmission error = %v, want *DenyError", err)
			}
			if denied.Reason != tc.reason {
				t.Fatalf("deny reason = %q, want %q", denied.Reason, tc.reason)
			}
			if !errors.Is(err, cutovercontract.ErrGrantDenied) {
				t.Fatalf("deny error %v does not wrap the seam sentinel", err)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatal("deny error leaks payload material")
			}
		})
	}
}

func TestDenyErrorText(t *testing.T) {
	withKind := &DenyError{Reason: ReasonRevoked, ProducerID: "p", Kind: "k"}
	if got := withKind.Error(); !strings.Contains(got, `"p"`) || !strings.Contains(got, `"k"`) || !strings.Contains(got, ReasonRevoked) {
		t.Fatalf("DenyError text = %q, want identity, kind, and reason", got)
	}
	bare := &DenyError{Reason: ReasonExpired, ProducerID: "p"}
	if got := bare.Error(); !strings.Contains(got, ReasonExpired) {
		t.Fatalf("DenyError text = %q, want the reason", got)
	}
}

func TestNormalizeVersion(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"v0.1.0", "v0.1.0"},
		{"0.1.0", "v0.1.0"},
		{"  v1.2.3  ", "v1.2.3"},
		{"", "v"},
	} {
		if got := normalizeVersion(tc.in); got != tc.want {
			t.Fatalf("normalizeVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestScopeDeclared(t *testing.T) {
	if !scopeDeclared([]string{"a", "b"}, "b") {
		t.Fatal("scopeDeclared = false for a declared scope")
	}
	for _, scope := range []string{"", "   ", "c"} {
		if scopeDeclared([]string{"a"}, scope) {
			t.Fatalf("scopeDeclared(%q) = true, want false", scope)
		}
	}
}

func TestSchemaCovered(t *testing.T) {
	if !schemaCovered([]string{"v1"}, "v1") {
		t.Fatal("schemaCovered = false for a listed version")
	}
	if schemaCovered([]string{"v1"}, "v2") || schemaCovered(nil, "v1") {
		t.Fatal("schemaCovered = true for an unlisted version, want false")
	}
	if !schemaCovered([]string{""}, "") {
		t.Fatal("schemaCovered = false for empty/empty, want the exact predicate")
	}
}
