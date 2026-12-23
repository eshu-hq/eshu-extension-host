// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Satellite-result routing tests (issues #25 and #33): a non-complete
// satellite result never reaches the terminal CommitClaimFacts lane.
// The exact terminal state fails terminal (the satellite's own
// verdict, deliberately routed terminal by #33); every other
// non-complete state fails retryable with backoff — FailRetryable
// alone, never followed by Release. The single-call commit gate stays
// frozen to complete only.
package worker

import (
	"context"
	"testing"
)

// retryableResult is the live shape from issue #25: a satellite result
// whose state asks for another attempt, not a terminal commit.
func retryableResult() []byte {
	return []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"retryable","claim":{},"generation":{},"statuses":[]}`)
}

// completeResult is a commit-eligible satellite result: only state
// "complete" reaches the single-call lane, so every test that pins the
// commit path must run on this shape, never on a stateless stub.
func completeResult() []byte {
	return []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"complete","facts":[]}`)
}

func TestLoopRetryableResultFailsRetryableWithoutCommit(t *testing.T) {
	// The issue acceptance: one retryable satellite result lands as
	// retryable claim state, never as a terminal-carrier 400. The
	// commit lane must see zero calls, and so must Complete,
	// FailTerminal, and Release — the retry either succeeds later and
	// emits complete, or exhausts its attempt budget to terminal.
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) { return retryableResult(), nil }}
	plane := &fakePlane{answers: []claimAnswer{{lease: fencedLease(), found: true}}}
	if err := runLoop(t, testConfig(), runner, plane, testClaimTimeout); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	ops := opsAfterClaim(plane.ops())
	if len(ops) == 0 || ops[0] != "FailRetryable" {
		t.Errorf("ops after claim = %v, want [FailRetryable ...]", ops)
	}
	for _, op := range ops {
		if op == "CommitClaimFacts" || op == "Complete" || op == "FailTerminal" || op == "Release" {
			t.Errorf("ops after claim = %v, want no %q for a retryable result", ops, op)
		}
	}
	if got := len(commitResultCalls(plane, "CommitClaimFacts")); got != 0 {
		t.Errorf("CommitClaimFacts calls = %d, want 0 (retryable never reaches the commit lane)", got)
	}
	fails := plane.failCalls("FailRetryable")
	if len(fails) != 1 || fails[0].detail.Class != "retryable" || fails[0].detail.Operation != "result_route" {
		t.Errorf("FailRetryable detail = %+v, want class retryable at result_route", fails)
	}
}

func TestLoopTerminalResultFailsTerminalWithoutCommit(t *testing.T) {
	// Issue #33: the exact terminal state is the satellite's own
	// verdict that this claim can never succeed, so it fails terminal
	// in one attempt — still before any commit call, and with the
	// selected failure class from its statuses.
	result := []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"terminal","statuses":[{"class":"failure","failure_class":"auth_denied","retry_after_seconds":30}]}`)
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) { return result, nil }}
	plane := &fakePlane{answers: []claimAnswer{{lease: fencedLease(), found: true}}}
	if err := runLoop(t, testConfig(), runner, plane, testClaimTimeout); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	ops := opsAfterClaim(plane.ops())
	if len(ops) == 0 || ops[0] != "FailTerminal" {
		t.Errorf("ops after claim = %v, want [FailTerminal ...]", ops)
	}
	for _, op := range ops {
		if op == "CommitClaimFacts" || op == "Complete" || op == "FailRetryable" || op == "Release" {
			t.Errorf("ops after claim = %v, want no %q for a terminal result", ops, op)
		}
	}
	fails := plane.failCalls("FailTerminal")
	if len(fails) != 1 || fails[0].detail.Class != "auth_denied" || fails[0].detail.Operation != "result_route" {
		t.Errorf("FailTerminal detail = %+v, want the selected auth_denied at result_route", fails)
	}
	if len(fails) == 1 && !fails[0].detail.VisibleAt.IsZero() {
		t.Errorf("FailTerminal VisibleAt = %v, want zero (terminal rows never reappear)", fails[0].detail.VisibleAt)
	}
}

func TestLoopNonCompleteStatesNeverReachCommit(t *testing.T) {
	// Every non-complete state stays out of the single-call lane:
	// only state "complete" commits. The exact terminal state fails
	// terminal; a missing, empty, or unreadable state is
	// non-complete too, so it retries with backoff rather than
	// committing an unclassified carrier.
	cases := map[string]struct {
		result []byte
		wantOp string
	}{
		"retryable": {[]byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"retryable"}`), "FailRetryable"},
		"terminal":  {[]byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"terminal"}`), "FailTerminal"},
		"unchanged": {[]byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"unchanged"}`), "FailRetryable"},
		"partial":   {[]byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"partial"}`), "FailRetryable"},
		"missing":   {[]byte(`{"protocol_version":"collector-sdk/v1alpha1"}`), "FailRetryable"},
		"empty":     {[]byte(`{}`), "FailRetryable"},
		"garbage":   {[]byte(`not json at all`), "FailRetryable"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) { return tc.result, nil }}
			plane := &fakePlane{answers: []claimAnswer{{lease: fencedLease(), found: true}}}
			if err := runLoop(t, testConfig(), runner, plane, testClaimTimeout); err != nil {
				t.Fatalf("Loop: %v", err)
			}
			ops := opsAfterClaim(plane.ops())
			if len(ops) == 0 || ops[0] != tc.wantOp {
				t.Errorf("ops after claim = %v, want [%s ...] for state %q", ops, tc.wantOp, name)
			}
			for _, op := range ops {
				if op == "CommitClaimFacts" || op == "Complete" || op == "Release" {
					t.Errorf("ops after claim = %v, want no %q for state %q", ops, op, name)
				}
				if tc.wantOp == "FailRetryable" && op == "FailTerminal" {
					t.Errorf("ops after claim = %v, want no FailTerminal for state %q", ops, name)
				}
				if tc.wantOp == "FailTerminal" && op == "FailRetryable" {
					t.Errorf("ops after claim = %v, want no FailRetryable for state %q", ops, name)
				}
			}
		})
	}
}

func TestLoopCompleteResultStillCommits(t *testing.T) {
	// The routing gate is exact: a complete-state result still takes
	// the commit-then-complete path with the verbatim bytes.
	want := []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"complete","facts":[{"id":"f-1"}]}`)
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) { return want, nil }}
	plane := &fakePlane{answers: []claimAnswer{{lease: fencedLease(), found: true}}}
	if err := runLoop(t, testConfig(), runner, plane, testClaimTimeout); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	ops := opsAfterClaim(plane.ops())
	if len(ops) < 2 || ops[0] != "CommitClaimFacts" || ops[1] != "Complete" {
		t.Fatalf("ops after claim = %v, want [CommitClaimFacts Complete ...]", ops)
	}
	commits := commitResultCalls(plane, "CommitClaimFacts")
	if len(commits) != 1 || string(commits[0].result) != string(want) {
		t.Fatalf("commit result = %v, want the exact complete collector bytes", commits)
	}
}
