// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Failure-routing tests (issue #33): the deterministic statuses
// selection, the exponential backoff, the attempt-budget boundary,
// and the no-Release-after-fail regression.
package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

func TestSatelliteSelectionFirstValidClassAndMaxRetryAfter(t *testing.T) {
	// First status with a valid failure_class wins; empty and unsafe
	// classes are skipped, not sanitized. RetryAfter is the maximum
	// positive hint across every status, clamped to an hour.
	parsed := parseSatelliteResult([]byte(`{"state":"retryable","statuses":[
		{"class":"failure","failure_class":"","retry_after_seconds":5},
		{"class":"failure","failure_class":"bad class!","retry_after_seconds":9000},
		{"class":"failure","failure_class":" rate_limited ","retry_after_seconds":42},
		{"class":"failure","failure_class":"later_class","retry_after_seconds":-3}
	]}`))
	if parsed.Statuses[0].Class != "failure" {
		t.Errorf("status class field = %q, want the wire value parsed", parsed.Statuses[0].Class)
	}
	if got := parsed.failureClass("retryable"); got != "rate_limited" {
		t.Errorf("failureClass = %q, want the first valid class rate_limited", got)
	}
	if got := parsed.retryAfter(); got != time.Hour {
		t.Errorf("retryAfter = %v, want the maximum hint clamped to 1h", got)
	}
}

func TestSatelliteSelectionFallbacks(t *testing.T) {
	noValid := parseSatelliteResult([]byte(`{"state":"terminal","statuses":[{"failure_class":"  "},{"failure_class":"has space"}]}`))
	if got := noValid.failureClass("terminal"); got != "terminal" {
		t.Errorf("failureClass = %q, want the terminal fallback", got)
	}
	if got := noValid.retryAfter(); got != 0 {
		t.Errorf("retryAfter = %v, want 0 with no hints", got)
	}
	empty := parseSatelliteResult([]byte(`not json`))
	if empty.State != "" || empty.failureClass("retryable") != "retryable" || empty.retryAfter() != 0 {
		t.Errorf("malformed result = %+v, want the zero retryable shape", empty)
	}
	long := satelliteResult{Statuses: []satelliteStatus{{FailureClass: strings.Repeat("a", 129)}}}
	if got := long.failureClass("retryable"); got != "retryable" {
		t.Errorf("failureClass = %q, want fallback past the 128-byte bound", got)
	}
}

func TestSatelliteRouteCauseBoundsStateText(t *testing.T) {
	// An over-long state rides the cause as a rune-safe prefix, never
	// unbounded child bytes; a multibyte rune at the cut is not split.
	long := strings.Repeat("é", 100)
	cause := satelliteRouteCause(long, false)
	if strings.Contains(cause.Error(), long) {
		t.Errorf("cause carries the unbounded state: %v", cause)
	}
	if !strings.Contains(cause.Error(), "…") || !strings.Contains(cause.Error(), "retryable") {
		t.Errorf("cause = %v, want a bounded retryable route text", cause)
	}
	terminal := satelliteRouteCause("", true)
	if !strings.Contains(terminal.Error(), "no complete state") || !strings.Contains(terminal.Error(), "terminal") {
		t.Errorf("cause = %v, want the empty-state terminal text", terminal)
	}
	if got := boundResultState("retryable"); got != "retryable" {
		t.Errorf("boundResultState(short) = %q, want unchanged", got)
	}
}

func TestRetryDelayExponentialBackoff(t *testing.T) {
	cases := []struct {
		attempt int
		hinted  time.Duration
		want    time.Duration
	}{
		{0, 0, time.Second},
		{1, 0, time.Second},
		{2, 0, 2 * time.Second},
		{3, 0, 4 * time.Second},
		{6, 0, 32 * time.Second},
		{40, 0, time.Hour},
		{1, 90 * time.Second, 90 * time.Second},
		{8, time.Second, 128 * time.Second},
		{1, 48 * time.Hour, time.Hour},
		{3, -time.Minute, 4 * time.Second},
	}
	for _, tc := range cases {
		if got := retryDelay(tc.attempt, tc.hinted); got != tc.want {
			t.Errorf("retryDelay(%d, %v) = %v, want %v", tc.attempt, tc.hinted, got, tc.want)
		}
	}
}

func TestAttemptBudgetBoundary(t *testing.T) {
	// Both sides of the boundary with a budget of 3: attempt 2 stays
	// retryable with its backoff VisibleAt, attempt 3 escalates to
	// terminal under attempt_budget_exhausted with the cause
	// telemetry preserved.
	cfg := testConfig()
	cfg.MaxAttempts = 3
	cause := errors.New("provider unavailable")

	under := &fakePlane{}
	lease := fencedLease()
	lease.Attempt = 2
	failClaim(context.Background(), cfg, under, lease, failureFor(cause, "collector_run", "retryable"))
	retried := under.failCalls("FailRetryable")
	if len(retried) != 1 || len(under.failCalls("FailTerminal")) != 0 {
		t.Fatalf("attempt 2 ops = %v, want exactly one FailRetryable", under.ops())
	}
	if want := testNow.Add(2 * time.Second); !retried[0].detail.VisibleAt.Equal(want) {
		t.Errorf("attempt 2 VisibleAt = %v, want %v (1s * 2^(2-1))", retried[0].detail.VisibleAt, want)
	}
	if retried[0].detail.Class != "retryable" {
		t.Errorf("attempt 2 class = %q, want retryable", retried[0].detail.Class)
	}

	at := &fakePlane{}
	lease.Attempt = 3
	failClaim(context.Background(), cfg, at, lease,
		failureFor(classifiedCause{msg: "slow down"}, "collector_run", "retryable"))
	terminal := at.failCalls("FailTerminal")
	if len(terminal) != 1 || len(at.failCalls("FailRetryable")) != 0 {
		t.Fatalf("attempt 3 ops = %v, want exactly one FailTerminal", at.ops())
	}
	detail := terminal[0].detail
	if detail.Class != "attempt_budget_exhausted" {
		t.Errorf("attempt 3 class = %q, want attempt_budget_exhausted over the cause class", detail.Class)
	}
	if detail.Message != "slow down" || detail.Operation != "collector_run" || detail.StatusCode != 429 {
		t.Errorf("attempt 3 detail = %+v, want cause message, operation, and status preserved", detail)
	}
	if !detail.VisibleAt.IsZero() {
		t.Errorf("attempt 3 VisibleAt = %v, want zero on the terminal route", detail.VisibleAt)
	}
	if got := at.releases(); got != 0 {
		t.Errorf("Release calls = %d, want 0", got)
	}
}

func TestFailClaimNeverReleasesAfterFailedFailRetryable(t *testing.T) {
	// Regression (issue #33): when FailRetryable itself errors, a
	// follow-up Release would succeed and reset visible_at while
	// wiping the failure telemetry. failClaim must call Release zero
	// times and surface the fail error + telemetry in the structured
	// log; lease expiry owns the claim instead.
	var logs bytes.Buffer
	cfg := testConfig()
	cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	plane := &fakePlane{failRetryErr: errors.New("plane write failed")}
	lease := fencedLease()
	lease.Attempt = 1
	failClaim(context.Background(), cfg, plane, lease,
		failureFor(errors.New("boom"), "collector_run", "retryable"))
	if got := plane.releases(); got != 0 {
		t.Fatalf("Release calls after a failed FailRetryable = %d, want 0", got)
	}
	if got := len(plane.failCalls("FailRetryable")); got != 1 {
		t.Fatalf("FailRetryable calls = %d, want 1", got)
	}
	logged := logs.String()
	for _, want := range []string{
		`"event_name":"runtime.claim.failed"`,
		`"failure_class":"retryable"`,
		`"failure_operation":"collector_run"`,
		`"attempt":1`,
		`"visible_at":`,
		`"fail_error":"plane write failed"`,
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("runtime.claim.failed log missing %s: %s", want, logged)
		}
	}
}

// classifiedCause carries its own bounded class, status, and retry
// hint for the structural extraction tests.
type classifiedCause struct{ msg string }

func (e classifiedCause) Error() string                  { return e.msg }
func (e classifiedCause) FailureClass() string           { return "rate_limited" }
func (e classifiedCause) FailureStatusCode() int         { return 429 }
func (e classifiedCause) RetryAfterDelay() time.Duration { return 11 * time.Second }

func TestFailureForExtractsClassifiedTelemetry(t *testing.T) {
	failure := failureFor(fmt.Errorf("wrapped: %w", classifiedCause{msg: "slow down"}), "collector_run", "retryable")
	if failure.detail.Class != "rate_limited" {
		t.Errorf("class = %q, want the cause-carried rate_limited", failure.detail.Class)
	}
	if failure.detail.StatusCode != 429 {
		t.Errorf("status = %d, want the extracted 429", failure.detail.StatusCode)
	}
	if failure.retryAfter != 11*time.Second {
		t.Errorf("retryAfter = %v, want the extracted 11s", failure.retryAfter)
	}
	if failure.detail.Operation != "collector_run" || failure.detail.Message != "wrapped: slow down" {
		t.Errorf("detail = %+v, want the phase operation and full cause text", failure.detail)
	}
}

func TestTerminalSentinelsRouteTerminalWithGenericClass(t *testing.T) {
	// A grant denial carrying the generic retryable fallback records
	// as terminal, not as a retryable class on a terminal row.
	plane := &fakePlane{}
	cause := fmt.Errorf("admission: %w", cutovercontract.ErrGrantDenied)
	failClaim(context.Background(), testConfig(), plane, fencedLease(),
		failureFor(cause, "collector_run", "retryable"))
	terminal := plane.failCalls("FailTerminal")
	if len(terminal) != 1 || terminal[0].detail.Class != "terminal" {
		t.Fatalf("FailTerminal = %+v, want class terminal", terminal)
	}
}

func TestLoopRetryableOnRunErrorWithoutRelease(t *testing.T) {
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) { return nil, errors.New("child blew up") }}
	plane := &fakePlane{answers: []claimAnswer{{lease: testLease(), found: true}}}
	if err := runLoop(t, testConfig(), runner, plane, 2*time.Second); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	ops := opsAfterClaim(plane.ops())
	if len(ops) == 0 || ops[0] != "FailRetryable" {
		t.Errorf("ops after claim = %v, want [FailRetryable ...]", ops)
	}
	if got := plane.releases(); got != 0 {
		t.Errorf("Release calls = %d, want 0 after a fail outcome", got)
	}
	fails := plane.failCalls("FailRetryable")
	if len(fails) != 1 || fails[0].detail.Operation != "collector_run" || fails[0].detail.Message != "child blew up" {
		t.Errorf("FailRetryable detail = %+v, want collector_run with the cause message", fails)
	}
}

func TestLoopRetryableOnCompleteErrorWithoutRelease(t *testing.T) {
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) { return completeResult(), nil }}
	plane := &fakePlane{
		answers:     []claimAnswer{{lease: testLease(), found: true}},
		completeErr: errors.New("plane transport blew up"),
	}
	if err := runLoop(t, testConfig(), runner, plane, 2*time.Second); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	ops := opsAfterClaim(plane.ops())
	if len(ops) < 3 || ops[0] != "CommitClaimFacts" || ops[1] != "Complete" || ops[2] != "FailRetryable" {
		t.Errorf("ops after claim = %v, want [CommitClaimFacts Complete FailRetryable]", ops)
	}
	if got := plane.releases(); got != 0 {
		t.Errorf("Release calls = %d, want 0 after a fail outcome", got)
	}
	fails := plane.failCalls("FailRetryable")
	if len(fails) != 1 || fails[0].detail.Operation != "complete_claim" {
		t.Errorf("FailRetryable detail = %+v, want operation complete_claim", fails)
	}
}
