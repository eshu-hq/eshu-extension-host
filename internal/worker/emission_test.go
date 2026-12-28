// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

func writeGrantsFile(t *testing.T, home, content string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "grants.json"), []byte(content), 0o600); err != nil {
		t.Fatalf("write grants: %v", err)
	}
}

func emissionGrant(now time.Time) string {
	// The grant scope names the collector kind the worker claims (its
	// Scopes field), mirroring the in-tree emission check against the
	// manifest's collector kinds.
	return `[{"producer_id":"test-producer","version":"v0.1.0","kind":"aws.ec2.instance",` +
		`"schema_versions":["v1"],"scope":"component","expires_at":` + jsonString(now.Add(time.Hour).UTC().Format(time.RFC3339)) +
		`,"revoked":false}]`
}

func emissionResult() []byte {
	return []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"complete",` +
		`"facts":[{"kind":"aws.ec2.instance","schema_version":"v1","payload":{}}],"statuses":[]}`)
}

// TestAuthorizeResultEmissionNoHome proves the recheck is a no-op
// without a component home: the original holder-level behavior carries
// every result, grant or no grant.
func TestAuthorizeResultEmissionNoHome(t *testing.T) {
	cfg := testConfig()
	if err := authorizeResultEmission(cfg, emissionResult()); err != nil {
		t.Fatalf("authorizeResultEmission without home error = %v, want nil", err)
	}
}

// TestAuthorizeResultEmissionLive proves the recheck reads the disk on
// every call: a live grant allows, a revocation written after the
// first check denies the next one, and an unreadable file denies.
func TestAuthorizeResultEmissionLive(t *testing.T) {
	home := t.TempDir()
	writeGrantsFile(t, home, emissionGrant(testNow))
	cfg := testConfig()
	cfg.ComponentHome = home
	if err := authorizeResultEmission(cfg, emissionResult()); err != nil {
		t.Fatalf("authorizeResultEmission error = %v, want allow", err)
	}
	revoked := strings.Replace(emissionGrant(testNow), `"revoked":false`, `"revoked":true`, 1)
	writeGrantsFile(t, home, revoked)
	err := authorizeResultEmission(cfg, emissionResult())
	if err == nil {
		t.Fatal("authorizeResultEmission after revoke = nil, want denial")
	}
	if !errors.Is(err, cutovercontract.ErrGrantDenied) {
		t.Fatalf("emission error %v does not wrap the seam sentinel", err)
	}
	if err := os.Remove(filepath.Join(home, "grants.json")); err != nil {
		t.Fatal(err)
	}
	if err := authorizeResultEmission(cfg, emissionResult()); !errors.Is(err, cutovercontract.ErrGrantDenied) {
		t.Fatalf("emission error after delete = %v, want fail-closed denial", err)
	}
	// A fact-free result still passes an unreadable grant set: nothing
	// emitted needs no authorization.
	if err := authorizeResultEmission(cfg, []byte(`{"state":"complete","facts":[]}`)); err != nil {
		t.Fatalf("authorizeResultEmission fact-free error = %v, want allow", err)
	}
}

// TestAuthorizeResultEmissionScopeMismatch proves a live grant scoped
// to another collector kind denies: the worker claims only its own
// kind, so a foreign-scoped grant authorizes nothing here.
func TestAuthorizeResultEmissionScopeMismatch(t *testing.T) {
	home := t.TempDir()
	foreign := strings.Replace(emissionGrant(testNow), `"scope":"component"`, `"scope":"other-kind"`, 1)
	writeGrantsFile(t, home, foreign)
	cfg := testConfig()
	cfg.ComponentHome = home
	err := authorizeResultEmission(cfg, emissionResult())
	if err == nil {
		t.Fatal("authorizeResultEmission foreign scope = nil, want denial")
	}
	if !errors.Is(err, cutovercontract.ErrGrantDenied) {
		t.Fatalf("emission error %v does not wrap the seam sentinel", err)
	}
}

// TestAuthorizeResultEmissionDeniesUngrantedKind proves every emitted
// kind needs its own live grant under a component home: a grant for
// kind A authorizes nothing for kind B, so the kind-B result fails
// closed with the seam grant-denied sentinel.
func TestAuthorizeResultEmissionDeniesUngrantedKind(t *testing.T) {
	home := t.TempDir()
	writeGrantsFile(t, home, emissionGrant(testNow))
	cfg := testConfig()
	cfg.ComponentHome = home
	other := []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"complete",` +
		`"facts":[{"kind":"other.widget","schema_version":"v1","payload":{}}],"statuses":[]}`)
	err := authorizeResultEmission(cfg, other)
	if err == nil {
		t.Fatal("authorizeResultEmission kind-B result = nil, want denial under a kind-A grant")
	}
	if !errors.Is(err, cutovercontract.ErrGrantDenied) {
		t.Fatalf("emission error %v does not wrap the seam sentinel", err)
	}
}

// TestAuthorizeResultEmissionDeniesEmptyGrants proves an empty
// grants.json ([]) denies any result that carries facts: with zero
// live grants there is no authorization to emit under.
func TestAuthorizeResultEmissionDeniesEmptyGrants(t *testing.T) {
	home := t.TempDir()
	writeGrantsFile(t, home, `[]`)
	cfg := testConfig()
	cfg.ComponentHome = home
	err := authorizeResultEmission(cfg, emissionResult())
	if err == nil {
		t.Fatal("authorizeResultEmission with empty grants = nil, want denial")
	}
	if !errors.Is(err, cutovercontract.ErrGrantDenied) {
		t.Fatalf("emission error %v does not wrap the seam sentinel", err)
	}
}

// TestResultFactsTolerant proves undecodable results read as zero
// facts: the emission check never invents a verdict the router must
// then contradict.
func TestResultFactsTolerant(t *testing.T) {
	if facts := resultFacts([]byte(`{broken`)); len(facts) != 0 {
		t.Fatalf("resultFacts corrupt = %+v, want zero", facts)
	}
	if facts := resultFacts([]byte(`{"facts":[{"kind":"k","schema_version":"v1"}]}`)); len(facts) != 1 || facts[0].Kind != "k" {
		t.Fatalf("resultFacts = %+v, want the one fact", facts)
	}
}

// TestLoopRevokedGrantFailsTerminal proves the D4 emission gate
// end-to-end: a grant revoked on disk after the claim issued fails the
// held claim terminal with no commit call, so nothing emits under a
// dead authorization.
func TestLoopRevokedGrantFailsTerminal(t *testing.T) {
	home := t.TempDir()
	writeGrantsFile(t, home, emissionGrant(testNow))
	cfg := testConfig()
	cfg.ComponentHome = home
	lease := testLease()
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) {
		// The revocation lands mid-execution, after the claim issued.
		writeGrantsFile(t, home, strings.Replace(emissionGrant(testNow), `"revoked":false`, `"revoked":true`, 1))
		return emissionResult(), nil
	}}
	plane := &fakePlane{answers: []claimAnswer{{lease: lease, found: true}}}
	if err := runLoop(t, cfg, runner, plane, testClaimTimeout); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	ops := nonHeartbeatOps(opsAfterClaim(plane.ops()))
	if len(ops) == 0 || ops[0] != "FailTerminal" {
		t.Fatalf("ops after claim = %v, want FailTerminal first", ops)
	}
	for _, op := range plane.ops() {
		if op == "CommitClaimFacts" || op == "Complete" {
			t.Fatalf("op %q ran under a revoked grant, want no commit or complete", op)
		}
	}
	fails := plane.failCalls("FailTerminal")
	if len(fails) != 1 || fails[0].detail.Class != "grant_denied" || fails[0].detail.Operation != "emission_grant_check" {
		t.Fatalf("FailTerminal detail = %+v, want the grant-denied emission detail", fails)
	}
}

// TestLoopSingleCallRejectsPageEnvelope proves the v1alpha1 lane
// refuses a paged answer terminally: it cannot fetch the later pages,
// so committing the first page would silently drop the rest.
func TestLoopSingleCallRejectsPageEnvelope(t *testing.T) {
	cfg := testConfig()
	paged := pageResult("collector-sdk/v1alpha1", "complete", []string{"a"},
		`{"cursor":"tok","more":true,"page_index":0,"total_facts":1}`)
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) { return paged, nil }}
	plane := &fakePlane{answers: []claimAnswer{{lease: testLease(), found: true}}}
	if err := runLoop(t, cfg, runner, plane, testClaimTimeout); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	ops := nonHeartbeatOps(opsAfterClaim(plane.ops()))
	if len(ops) == 0 || ops[0] != "FailTerminal" {
		t.Fatalf("ops after claim = %v, want FailTerminal first", ops)
	}
	fails := plane.failCalls("FailTerminal")
	if len(fails) != 1 || fails[0].detail.Class != "invalid_result" || fails[0].detail.Operation != "paged_result" {
		t.Fatalf("FailTerminal detail = %+v, want the invalid_result paged detail", fails)
	}
	for _, op := range plane.ops() {
		if op == "CommitClaimFacts" {
			t.Fatal("CommitClaimFacts ran on a paged answer, want no commit")
		}
	}
}

// TestLoopPagedProtocolCommitsAssembled proves the paged lane
// end-to-end: two pages reassemble and the assembled bytes commit,
// then complete, in order.
func TestLoopPagedProtocolCommitsAssembled(t *testing.T) {
	home := t.TempDir()
	writeGrantsFile(t, home, emissionGrant(testNow))
	cfg := testConfig()
	cfg.SDKProtocol = "collector-sdk/v1alpha3"
	cfg.ComponentHome = ""
	first := pageResult("collector-sdk/v1alpha3", "complete", []string{"aws.ec2.instance"},
		`{"cursor":"tok-1","more":true,"page_index":0,"total_facts":2}`)
	second := pageResult("collector-sdk/v1alpha3", "complete", []string{"aws.ec2.instance"},
		`{"more":false,"page_index":1,"total_facts":2}`)
	calls := 0
	runner := &fakeRunner{run: func(_ context.Context, _ []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			return first, nil
		}
		return second, nil
	}}
	plane := &fakePlane{answers: []claimAnswer{{lease: testLease(), found: true}}}
	if err := runLoop(t, cfg, runner, plane, testClaimTimeout); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	ops := opsAfterClaim(plane.ops())
	if len(ops) < 2 || ops[0] != "CommitClaimFacts" || ops[1] != "Complete" {
		t.Fatalf("ops after claim = %v, want commit then complete", ops)
	}
	plane.mu.Lock()
	defer plane.mu.Unlock()
	var committed []byte
	for _, call := range plane.calls {
		if call.op == "CommitClaimFacts" {
			committed = call.result
		}
	}
	var body struct {
		Facts []struct {
			Kind string `json:"kind"`
		} `json:"facts"`
	}
	if err := json.Unmarshal(committed, &body); err != nil {
		t.Fatalf("committed bytes are not JSON: %v", err)
	}
	if len(body.Facts) != 2 {
		t.Fatalf("committed facts = %d, want both pages reassembled", len(body.Facts))
	}
}

// TestLoopRejectsUnknownProtocol proves a hand-built config with an
// unknown SDK protocol fails closed at entry, before any claim.
func TestLoopRejectsUnknownProtocol(t *testing.T) {
	cfg := testConfig()
	cfg.SDKProtocol = "collector-sdk/v9"
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) { return []byte(`{}`), nil }}
	if err := Loop(context.Background(), cfg, runner, &fakePlane{}); err == nil {
		t.Fatal("Loop with unknown SDK protocol = nil error, want fail-closed")
	}
}
