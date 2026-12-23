// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Failure-detail wire tests (issue #33): FailRetryable and FailTerminal
// carry the sanitized, bounded failure telemetry on the spec mutation,
// while Heartbeat, Complete, and Release stay byte-identical to the
// pre-telemetry wire shape.
package claimplane

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

// capturePlane records every request body per path and acks ok.
type capturePlane struct {
	mu     sync.Mutex
	bodies map[string][]byte
}

func (c *capturePlane) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodies[r.URL.Path] = raw
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
}

func (c *capturePlane) body(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	c.mu.Lock()
	raw, ok := c.bodies[path]
	c.mu.Unlock()
	if !ok {
		t.Fatalf("%s: no request captured", path)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("%s: body is not JSON: %v", path, err)
	}
	return decoded
}

func (c *capturePlane) rawBody(t *testing.T, path string) string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.bodies[path]
	if !ok {
		t.Fatalf("%s: no request captured", path)
	}
	return string(raw)
}

func failureLease() cutovercontract.Lease {
	return cutovercontract.Lease{ClaimID: "c1", LeaseID: "w1", FencingToken: 7}
}

func TestFailRetryableCarriesBoundedTelemetry(t *testing.T) {
	plane := &capturePlane{bodies: map[string][]byte{}}
	srv := httptest.NewServer(plane.handler())
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	observed := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	detail := cutovercontract.FailureDetail{
		Class:      "rate_limited",
		Message:    "provider said slow down",
		Operation:  "collector_run",
		StatusCode: 429,
		VisibleAt:  observed.Add(30 * time.Second),
	}
	if err := c.FailRetryable(context.Background(), failureLease(), detail); err != nil {
		t.Fatalf("FailRetryable: %v", err)
	}
	body := plane.body(t, "/workflow.v1/FailClaimRetryable")
	if string(body["failure_class"]) != `"rate_limited"` {
		t.Errorf("failure_class = %s, want rate_limited", body["failure_class"])
	}
	if string(body["failure_message"]) != `"provider said slow down"` {
		t.Errorf("failure_message = %s, want the caller message", body["failure_message"])
	}
	if string(body["failure_operation"]) != `"collector_run"` {
		t.Errorf("failure_operation = %s, want collector_run", body["failure_operation"])
	}
	if string(body["failure_status_code"]) != `429` {
		t.Errorf("failure_status_code = %s, want 429", body["failure_status_code"])
	}
	if string(body["visible_at"]) != `"2026-11-06T12:00:30Z"` {
		t.Errorf("visible_at = %s, want observed+30s", body["visible_at"])
	}
	// FailureTerminal false omits on the wire via omitempty, matching
	// workflowv1: the key must be absent, never false.
	if _, ok := body["failure_terminal"]; ok {
		t.Errorf("failure_terminal present on a retryable fail, want omitted (omitempty false)")
	}
}

func TestFailTerminalCarriesTerminalTelemetry(t *testing.T) {
	plane := &capturePlane{bodies: map[string][]byte{}}
	srv := httptest.NewServer(plane.handler())
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	detail := cutovercontract.FailureDetail{
		Class:     "auth_denied",
		Message:   "provider refused the credential",
		Operation: "collector_run",
	}
	if err := c.FailTerminal(context.Background(), failureLease(), detail); err != nil {
		t.Fatalf("FailTerminal: %v", err)
	}
	body := plane.body(t, "/workflow.v1/FailClaimTerminal")
	if string(body["failure_terminal"]) != `true` {
		t.Errorf("failure_terminal = %s, want true", body["failure_terminal"])
	}
	if _, ok := body["visible_at"]; ok {
		t.Errorf("visible_at present on a terminal fail, want omitted")
	}
	if string(body["failure_class"]) != `"auth_denied"` {
		t.Errorf("failure_class = %s, want auth_denied", body["failure_class"])
	}
}

func TestFailSanitizesUntrustedDetail(t *testing.T) {
	plane := &capturePlane{bodies: map[string][]byte{}}
	srv := httptest.NewServer(plane.handler())
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	detail := cutovercontract.FailureDetail{
		Class:      "bad class with spaces\n",
		Message:    "  padded\x00message  ",
		Operation:  "Not A Token!",
		StatusCode: 9999,
	}
	if err := c.FailRetryable(context.Background(), failureLease(), detail); err != nil {
		t.Fatalf("FailRetryable: %v", err)
	}
	body := plane.body(t, "/workflow.v1/FailClaimRetryable")
	if string(body["failure_class"]) != `"retryable"` {
		t.Errorf("failure_class = %s, want the retryable fallback for an unsafe class", body["failure_class"])
	}
	var message string
	if err := json.Unmarshal(body["failure_message"], &message); err != nil {
		t.Fatalf("failure_message decode: %v", err)
	}
	if strings.ContainsRune(message, '\x00') || message != strings.TrimSpace(message) {
		t.Errorf("failure_message = %q, want trimmed without control chars", message)
	}
	if _, ok := body["failure_operation"]; ok {
		t.Errorf("failure_operation = %s, want omitted for an invalid token", body["failure_operation"])
	}
	if _, ok := body["failure_status_code"]; ok {
		t.Errorf("failure_status_code = %s, want omitted (clamped to 0)", body["failure_status_code"])
	}
}

func TestFailRetryableVisibleAtFloorAndCap(t *testing.T) {
	observed := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		visibleAt time.Time
		want      string
	}{
		"zero floors to observed+1s":    {time.Time{}, `"2026-11-06T12:00:01Z"`},
		"past floors to observed+1s":    {observed.Add(-time.Hour), `"2026-11-06T12:00:01Z"`},
		"equal floors to observed+1s":   {observed, `"2026-11-06T12:00:01Z"`},
		"future within cap kept":        {observed.Add(5 * time.Minute), `"2026-11-06T12:05:00Z"`},
		"future past cap capped at +1h": {observed.Add(24 * time.Hour), `"2026-11-06T13:00:00Z"`},
		"future exactly at cap kept":    {observed.Add(time.Hour), `"2026-11-06T13:00:00Z"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plane := &capturePlane{bodies: map[string][]byte{}}
			srv := httptest.NewServer(plane.handler())
			defer srv.Close()
			c := newTestClient(t, srv.URL)
			detail := cutovercontract.FailureDetail{Class: "retryable", Message: "boom", VisibleAt: tc.visibleAt}
			if err := c.FailRetryable(context.Background(), failureLease(), detail); err != nil {
				t.Fatalf("FailRetryable: %v", err)
			}
			body := plane.body(t, "/workflow.v1/FailClaimRetryable")
			if string(body["visible_at"]) != tc.want {
				t.Errorf("visible_at = %s, want %s", body["visible_at"], tc.want)
			}
		})
	}
}

func TestFailFallbacksForEmptyDetail(t *testing.T) {
	plane := &capturePlane{bodies: map[string][]byte{}}
	srv := httptest.NewServer(plane.handler())
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	if err := c.FailRetryable(context.Background(), failureLease(), cutovercontract.FailureDetail{}); err != nil {
		t.Fatalf("FailRetryable: %v", err)
	}
	if err := c.FailTerminal(context.Background(), failureLease(), cutovercontract.FailureDetail{}); err != nil {
		t.Fatalf("FailTerminal: %v", err)
	}
	retryable := plane.body(t, "/workflow.v1/FailClaimRetryable")
	if string(retryable["failure_class"]) != `"retryable"` {
		t.Errorf("retryable failure_class = %s, want fallback retryable", retryable["failure_class"])
	}
	if string(retryable["failure_message"]) != `"claim failed retryable without caller message"` {
		t.Errorf("retryable failure_message = %s, want the bounded fallback", retryable["failure_message"])
	}
	terminal := plane.body(t, "/workflow.v1/FailClaimTerminal")
	if string(terminal["failure_class"]) != `"terminal"` {
		t.Errorf("terminal failure_class = %s, want fallback terminal", terminal["failure_class"])
	}
	if string(terminal["failure_message"]) != `"claim failed terminal without caller message"` {
		t.Errorf("terminal failure_message = %s, want the bounded fallback", terminal["failure_message"])
	}
}

func TestFailMessageBoundedTo512Runes(t *testing.T) {
	plane := &capturePlane{bodies: map[string][]byte{}}
	srv := httptest.NewServer(plane.handler())
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	detail := cutovercontract.FailureDetail{
		Class:   "retryable",
		Message: strings.Repeat("é", 600),
	}
	if err := c.FailRetryable(context.Background(), failureLease(), detail); err != nil {
		t.Fatalf("FailRetryable: %v", err)
	}
	body := plane.body(t, "/workflow.v1/FailClaimRetryable")
	var message string
	if err := json.Unmarshal(body["failure_message"], &message); err != nil {
		t.Fatalf("failure_message decode: %v", err)
	}
	if got := utf8.RuneCountInString(message); got != 512 {
		t.Errorf("failure_message runes = %d, want exactly 512", got)
	}
	if !strings.HasSuffix(message, "…") {
		t.Errorf("failure_message = %q..., want a truncation ellipsis", message[:20])
	}
}

// TestNonFailMutationsStayByteIdentical pins the pre-telemetry wire
// bytes for Heartbeat, Complete, and Release: the new omitempty fields
// must not appear, and field order must not move.
func TestNonFailMutationsStayByteIdentical(t *testing.T) {
	plane := &capturePlane{bodies: map[string][]byte{}}
	srv := httptest.NewServer(plane.handler())
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	ctx := context.Background()
	lease := failureLease()
	if err := c.Heartbeat(ctx, lease); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if err := c.Complete(ctx, lease, []byte(`{"kind":"ec2"}`)); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if err := c.Release(ctx, lease); err != nil {
		t.Fatalf("Release: %v", err)
	}
	want := `{"work_item_id":"w1","claim_id":"c1","fencing_token":7,"owner_id":"test-producer","observed_at":"2026-11-06T12:00:00Z","lease_duration_ns":60000000000}`
	for _, path := range []string{"/workflow.v1/HeartbeatClaim", "/workflow.v1/CompleteClaim", "/workflow.v1/ReleaseClaim"} {
		if got := plane.rawBody(t, path); got != want {
			t.Errorf("%s body = %s, want byte-identical %s", path, got, want)
		}
	}
}
