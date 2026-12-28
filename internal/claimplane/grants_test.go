// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Per-call grant-denial tests: revoked and expired grants (the latter via
// the injected clock), unknown holders, unreadable sources, the lifecycle
// recheck, and the fixed-holder identity gate. Denials never touch the
// wire; every denial wraps ErrGrantDenied.
package claimplane

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-extension-host/internal/registry"
)

// mutableGrants is a concurrency-safe scriptable GrantSource.
type mutableGrants struct {
	mu     sync.Mutex
	ok     bool
	reason string
}

func (m *mutableGrants) Granted(_ string) (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ok, m.reason
}

func (m *mutableGrants) set(ok bool, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ok, m.reason = ok, reason
}

func TestClaimNextRevokedGrantDeniesWithoutWire(t *testing.T) {
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext": {status: 200, body: specGrantBody("l", "c")},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	cfg := testConfig(srv.URL)
	cfg.Grants = &StaticGrants{Grants: []Grant{{ProducerID: "test-producer", Revoked: true}}}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, _, err = c.ClaimNext(context.Background(), testClaimRequest())
	if !errors.Is(err, ErrGrantDenied) {
		t.Fatalf("ClaimNext revoked = %v, want wrapped ErrGrantDenied", err)
	}
	var deny *DenyError
	if !errors.As(err, &deny) || deny.Reason != ReasonRevoked {
		t.Fatalf("ClaimNext revoked reason = %v, want %q", deny, ReasonRevoked)
	}
	if n := stub.hitCount(); n != 0 {
		t.Fatalf("revoked grant touched the wire %d times, want 0", n)
	}
}

func TestClaimNextExpiredGrantViaInjectedClock(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext": {status: 200, body: specGrantBody("l", "c")},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	grants := &StaticGrants{
		Grants: []Grant{{ProducerID: "test-producer", ExpiresAt: now.Add(-time.Hour)}},
		Now:    func() time.Time { return now },
	}
	cfg := testConfig(srv.URL)
	cfg.Grants = grants
	cfg.Clock = func() time.Time { return now }
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, _, err = c.ClaimNext(context.Background(), testClaimRequest())
	if !errors.Is(err, ErrGrantDenied) {
		t.Fatalf("ClaimNext expired = %v, want wrapped ErrGrantDenied", err)
	}
	var deny *DenyError
	if !errors.As(err, &deny) || deny.Reason != ReasonExpired {
		t.Fatalf("ClaimNext expired reason = %v, want %q", deny, ReasonExpired)
	}
	if n := stub.hitCount(); n != 0 {
		t.Fatalf("expired grant touched the wire %d times, want 0", n)
	}

	// Control: the same grant set before expiry proceeds to the wire.
	grants.Now = func() time.Time { return now.Add(-2 * time.Hour) }
	lease, found, err := c.ClaimNext(context.Background(), testClaimRequest())
	if err != nil || !found || lease.ClaimID != "c" || lease.LeaseID != "l" {
		t.Fatalf("ClaimNext unexpired = %+v,%v,%v, want lease c/l", lease, found, err)
	}
}

func TestGrantRecheckDeniesLifecycleWithoutWire(t *testing.T) {
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/HeartbeatClaim": {status: 200, body: `{"ok":true}`},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	mutable := &mutableGrants{ok: true}
	cfg := testConfig(srv.URL)
	cfg.Grants = mutable
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := c.Heartbeat(context.Background(), cutovercontract.Lease{ClaimID: "c", LeaseID: "l", FencingToken: 7}); err != nil {
		t.Fatalf("Heartbeat allowed = %v, want nil", err)
	}
	mutable.set(false, ReasonRevoked)
	before := stub.hitCount()
	err = c.Heartbeat(context.Background(), cutovercontract.Lease{ClaimID: "c", LeaseID: "l", FencingToken: 7})
	if !errors.Is(err, ErrGrantDenied) {
		t.Fatalf("Heartbeat revoked = %v, want wrapped ErrGrantDenied", err)
	}
	if n := stub.hitCount(); n != before {
		t.Fatalf("revoked heartbeat touched the wire (hits %d -> %d)", before, n)
	}
}

// TestFailTerminalReachesPlaneUnderRevokedGrants proves the fail and
// release paths skip the live-grant gate: a grant revoked after the
// claim issued still lets FailClaimTerminal report the terminal grant
// denial to the plane for the already-held lease (FailRetryable and
// Release ride the same rule), while CommitClaimFacts and Heartbeat
// stay gated with zero wire contact.
func TestFailTerminalReachesPlaneUnderRevokedGrants(t *testing.T) {
	home := t.TempDir()
	live := `[{"producer_id":"test-producer","version":"1.0.0","kind":"k","schema_versions":["v1"],"scope":"s","expires_at":"2126-01-01T00:00:00Z","revoked":false}]`
	if err := os.WriteFile(filepath.Join(home, "grants.json"), []byte(live), 0o600); err != nil {
		t.Fatalf("write grants: %v", err)
	}
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/FailClaimTerminal":  {status: 200, body: `{"ok":true}`},
		"/workflow.v1/FailClaimRetryable": {status: 200, body: `{"ok":true}`},
		"/workflow.v1/ReleaseClaim":       {status: 200, body: `{"ok":true}`},
		"/workflow.v1/CommitClaimFacts":   {status: 200, body: `{"ok":true}`},
		"/workflow.v1/HeartbeatClaim":     {status: 200, body: `{"ok":true}`},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	cfg := testConfig(srv.URL)
	cfg.Grants = registry.FileGrants{Home: home, ProducerID: "test-producer"}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	// The revocation lands mid-run, after the claim issued.
	revoked := strings.Replace(live, `"revoked":false`, `"revoked":true`, 1)
	if err := os.WriteFile(filepath.Join(home, "grants.json"), []byte(revoked), 0o600); err != nil {
		t.Fatalf("revoke grants: %v", err)
	}
	lease := cutovercontract.Lease{
		ClaimID: "c", LeaseID: "l", FencingToken: 7,
		ScopeID: "scope-1", SourceRunID: "sr-1", GenerationID: "gen-1",
	}
	detail := cutovercontract.FailureDetail{
		Class: "grant_denied", Message: "emission grant revoked", Operation: "emission_grant_check",
	}
	ctx := context.Background()
	if err := c.FailTerminal(ctx, lease, detail); err != nil {
		t.Fatalf("FailTerminal under revoked grant = %v, want the report to reach the plane", err)
	}
	if err := c.FailRetryable(ctx, lease, detail); err != nil {
		t.Fatalf("FailRetryable under revoked grant = %v, want the report to reach the plane", err)
	}
	if err := c.Release(ctx, lease); err != nil {
		t.Fatalf("Release under revoked grant = %v, want the release to reach the plane", err)
	}
	if err := c.CommitClaimFacts(ctx, lease, []byte(`{"state":"complete"}`)); !errors.Is(err, ErrGrantDenied) {
		t.Fatalf("CommitClaimFacts under revoked grant = %v, want the grant denial", err)
	}
	if err := c.Heartbeat(ctx, lease); !errors.Is(err, ErrGrantDenied) {
		t.Fatalf("Heartbeat under revoked grant = %v, want the grant denial", err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	counts := map[string]int{}
	for _, path := range stub.paths {
		counts[path]++
	}
	for _, want := range []struct {
		path  string
		count int
	}{
		{"/workflow.v1/FailClaimTerminal", 1},
		{"/workflow.v1/FailClaimRetryable", 1},
		{"/workflow.v1/ReleaseClaim", 1},
		{"/workflow.v1/CommitClaimFacts", 0},
		{"/workflow.v1/HeartbeatClaim", 0},
	} {
		if counts[want.path] != want.count {
			t.Errorf("plane hits for %s = %d, want %d (all paths %v)",
				want.path, counts[want.path], want.count, stub.paths)
		}
	}
}

func TestProducerMismatchDenied(t *testing.T) {
	stub := &stubPlane{bodies: map[string]stubResponse{}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	req := testClaimRequest()
	req.Selector.OwnerID = "other-producer"
	_, _, err := c.ClaimNext(context.Background(), req)
	if err == nil {
		t.Fatal("ClaimNext mismatched producer = nil, want deny")
	}
	if n := stub.hitCount(); n != 0 {
		t.Fatalf("mismatched producer touched the wire %d times, want 0", n)
	}
}

func TestNoMatchingGrant(t *testing.T) {
	stub := &stubPlane{bodies: map[string]stubResponse{}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	cfg := testConfig(srv.URL)
	cfg.Grants = &StaticGrants{Grants: []Grant{{ProducerID: "someone-else"}}}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, _, err = c.ClaimNext(context.Background(), testClaimRequest())
	var deny *DenyError
	if !errors.As(err, &deny) || deny.Reason != ReasonNoMatchingGrant {
		t.Fatalf("ClaimNext unmatched = %v, want %q", err, ReasonNoMatchingGrant)
	}
	if n := stub.hitCount(); n != 0 {
		t.Fatalf("unmatched grant touched the wire %d times, want 0", n)
	}
}

func TestClaimNextUndeclaredScopeDeniedWithoutWire(t *testing.T) {
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext": {status: 200, body: specGrantBody("l", "c")},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	req := testClaimRequest()
	req.Selector.CollectorKind = "s3:NotDeclared"
	_, _, err := c.ClaimNext(context.Background(), req)
	var deny *DenyError
	if !errors.As(err, &deny) || deny.Reason != ReasonScopeMismatch {
		t.Fatalf("ClaimNext undeclared scope = %v, want reason %q", deny, ReasonScopeMismatch)
	}
	if !errors.Is(err, ErrGrantDenied) {
		t.Fatalf("ClaimNext undeclared scope = %v, want wrapped ErrGrantDenied", err)
	}
	if n := stub.hitCount(); n != 0 {
		t.Fatalf("undeclared scope touched the wire %d times, want 0", n)
	}
}

func TestEmptyReasonDegradesToUnreadable(t *testing.T) {
	stub := &stubPlane{bodies: map[string]stubResponse{}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	cfg := testConfig(srv.URL)
	cfg.Grants = &mutableGrants{}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, _, err = c.ClaimNext(context.Background(), testClaimRequest())
	var deny *DenyError
	if !errors.As(err, &deny) || deny.Reason != ReasonGrantsUnreadable {
		t.Fatalf("ClaimNext empty reason = %v, want %q", err, ReasonGrantsUnreadable)
	}
}
