// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Claim-failure routing: build the explicit failure detail
// for one failed claim, route it retryable-with-backoff or terminal,
// and escalate an exhausted attempt budget to terminal. When a
// satellite result carries multiple statuses, failure_class selects the
// first valid non-empty value and retry_after_seconds selects the
// maximum positive hint clamped to [0, 3600]s. A fail outcome is the
// last word on a claim here: no Release follows it, because a Release
// after FailRetryable resets visible_at to now and wipes the recorded
// failure telemetry; lease expiry is the safe fallback when the fail
// call itself fails.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
)

// terminalResultState is the one satellite result state that routes
// straight to FailTerminal:
// the satellite says this claim can never succeed, so requeueing it
// only burns attempts. Every other non-complete state stays
// retryable-with-backoff and never reaches the commit lane.
const terminalResultState = "terminal"

// maxClaimRetryDelay caps one retryable attempt's invisibility at an
// hour, matching the claim-plane client's visible_at cap.
const maxClaimRetryDelay = time.Hour

// maxRetryAfterSeconds clamps a satellite retry_after_seconds hint to
// the same one-hour cap before it becomes a delay.
const maxRetryAfterSeconds = 3600

// failureClassAttemptBudgetExhausted is the class a retryable failure
// escalates under once the attempt budget runs out. It matches the
// in-tree collector.FailureClassAttemptBudgetExhausted value.
const failureClassAttemptBudgetExhausted = "attempt_budget_exhausted"

// satelliteStatus is one satellite result status entry (eshu-sdk
// collector Status, types.go): the host reads the failure class and
// the retry hint; the class field rides the wire but the selection
// rule below never routes on it.
type satelliteStatus struct {
	Class             string `json:"class"`
	FailureClass      string `json:"failure_class"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
	Partial           bool   `json:"partial"`
	WarningCount      int    `json:"warning_count"`
	FactCount         int    `json:"fact_count"`
	SourceLatencyMS   int    `json:"source_latency_ms"`
}

// satelliteResult is the read-subset of one collector result this host
// routes and records telemetry on: the top-level state, its status
// entries, and its raw telemetry delta for host replay. Telemetry stays
// raw on purpose: a malformed delta must never wedge result routing
// (it decodes best-effort in telemetryDelta and simply does not replay).
type satelliteResult struct {
	State     string            `json:"state"`
	Statuses  []satelliteStatus `json:"statuses"`
	Telemetry json.RawMessage   `json:"telemetry"`
}

// telemetryDelta best-effort decodes the result's telemetry delta. A
// missing or malformed delta returns nil: replay is observability,
// never a claim gate.
func (r satelliteResult) telemetryDelta() *collector.Telemetry {
	if len(r.Telemetry) == 0 || string(r.Telemetry) == "null" {
		return nil
	}
	var delta collector.Telemetry
	if err := json.Unmarshal(r.Telemetry, &delta); err != nil {
		return nil
	}
	return &delta
}

// parseSatelliteResult decodes the routing subset of a collector
// result. Anything but well-formed JSON of this shape reads as the
// zero value (no state, no statuses), which is non-complete and
// therefore retryable, never committed.
func parseSatelliteResult(resultJSON []byte) satelliteResult {
	var parsed satelliteResult
	if err := json.Unmarshal(resultJSON, &parsed); err != nil {
		return satelliteResult{}
	}
	return parsed
}

// failureClass picks the first status with a valid failure_class —
// trimmed, at most 128 bytes, ASCII [a-zA-Z0-9._:-] (no whitespace or
// control characters; the same token rule the claim-plane client
// enforces on the wire). Statuses with an empty or unsafe class are
// skipped, never sanitized into a class they did not say; when none
// qualifies the caller's bounded default wins.
func (r satelliteResult) failureClass(fallback string) string {
	for _, status := range r.Statuses {
		trimmed := strings.TrimSpace(status.FailureClass)
		if validFailureClass(trimmed) {
			return trimmed
		}
	}
	return fallback
}

// retryAfter picks the maximum positive retry_after_seconds across
// every status, clamped to [0, 3600] seconds.
func (r satelliteResult) retryAfter() time.Duration {
	seconds := 0
	for _, status := range r.Statuses {
		if status.RetryAfterSeconds > seconds {
			seconds = status.RetryAfterSeconds
		}
	}
	if seconds > maxRetryAfterSeconds {
		seconds = maxRetryAfterSeconds
	}
	return time.Duration(seconds) * time.Second
}

// validFailureClass reports whether s is a bounded safe class token.
func validFailureClass(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == ':' || r == '-':
		default:
			return false
		}
	}
	return true
}

// retryDelay computes one retryable attempt's invisibility:
// exponential backoff 1s * 2^(max(attempt,1)-1) capped at an hour,
// honoring a larger requested delay up to the same cap.
func retryDelay(attempt int, requested time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := time.Second
	for step := 1; step < attempt && delay < maxClaimRetryDelay; step++ {
		delay *= 2
		if delay > maxClaimRetryDelay {
			delay = maxClaimRetryDelay
		}
	}
	if requested > delay {
		delay = requested
	}
	if delay > maxClaimRetryDelay {
		delay = maxClaimRetryDelay
	}
	return delay
}

// classifiedFailure, failureStatusCoder, and retryAfterCarrier are
// matched structurally (the claimplane *CallError and provider-style
// failures implement them), so the worker extracts bounded telemetry
// from a cause without importing the package that defines it.
type classifiedFailure interface{ FailureClass() string }

type failureStatusCoder interface{ FailureStatusCode() int }

type retryAfterCarrier interface{ RetryAfterDelay() time.Duration }

// classOf returns the cause's own valid failure class, or "".
func classOf(cause error) string {
	var classified classifiedFailure
	if errors.As(cause, &classified) {
		if trimmed := strings.TrimSpace(classified.FailureClass()); validFailureClass(trimmed) {
			return trimmed
		}
	}
	return ""
}

// statusCodeOf returns the cause's bounded HTTP status, or 0.
func statusCodeOf(cause error) int {
	var carried failureStatusCoder
	if errors.As(cause, &carried) {
		if status := carried.FailureStatusCode(); status >= 0 && status <= 599 {
			return status
		}
	}
	return 0
}

// retryAfterOf returns the cause's requested retry delay, or 0. A
// negative request reads as none; the hour cap applies at delay use.
func retryAfterOf(cause error) time.Duration {
	var carried retryAfterCarrier
	if errors.As(cause, &carried) {
		if delay := carried.RetryAfterDelay(); delay > 0 {
			return delay
		}
	}
	return 0
}

// claimFailure is one failed claim's routing input: the explicit
// detail every call site builds, the retry hint that feeds the
// backoff, and whether the satellite itself declared the outcome
// terminal. detail.VisibleAt is stamped by failClaim on the retryable
// route; call sites leave it zero.
type claimFailure struct {
	cause      error
	detail     cutovercontract.FailureDetail
	retryAfter time.Duration
	terminal   bool
	// parsed carries the decoded satellite result when one exists, so
	// failClaim can record its status rows and replay its telemetry
	// exactly once. sdkOrigin marks the result record as the
	// satellite's own verdict (origin sdk, satellite state) instead of
	// a host verdict (origin host, applied retryable/terminal state).
	parsed      *satelliteResult
	sdkOrigin   bool
	diagnostics cutovercontract.StderrDiagnostics
}

// failureFor builds the explicit detail for one phase failure: the
// cause text as the message, the phase operation token, the cause's
// own class when it carries a valid one (else the phase fallback),
// and the bounded status code and retry hint the cause carries.
func failureFor(cause error, operation, fallbackClass string) claimFailure {
	class := classOf(cause)
	if class == "" {
		class = fallbackClass
	}
	message := ""
	if cause != nil {
		message = cause.Error()
	}
	return claimFailure{
		cause: cause,
		detail: cutovercontract.FailureDetail{
			Class:      class,
			Message:    message,
			Operation:  operation,
			StatusCode: statusCodeOf(cause),
		},
		retryAfter: retryAfterOf(cause),
	}
}

// satelliteFailure builds the routing input for a non-complete
// satellite result: the deterministic statuses selection (first valid
// failure_class, maximum clamped retry hint), the result_route
// operation, and the terminal flag only the exact "terminal" state
// sets.
func satelliteFailure(parsed satelliteResult) claimFailure {
	terminal := parsed.State == terminalResultState
	fallback := "retryable"
	if terminal {
		fallback = "terminal"
	}
	cause := satelliteRouteCause(parsed.State, terminal)
	failure := failureFor(cause, "result_route", parsed.failureClass(fallback))
	failure.terminal = terminal
	parsedCopy := parsed
	failure.parsed = &parsedCopy
	failure.sdkOrigin = true
	if hinted := parsed.retryAfter(); hinted > failure.retryAfter {
		failure.retryAfter = hinted
	}
	return failure
}

// satelliteRouteCause names a non-complete satellite result as an
// ordinary routing cause: it wraps neither terminal sentinel, so the
// terminal route comes from the state itself, never from classifier
// drift. The observed state rides the text bounded; an empty state
// names its absence.
func satelliteRouteCause(state string, terminal bool) error {
	route := "retryable"
	if terminal {
		route = "terminal"
	}
	if state == "" {
		return fmt.Errorf("worker: satellite result has no complete state: failing %s without commit", route)
	}
	return fmt.Errorf("worker: satellite result state %q is not complete: failing %s without commit",
		boundResultState(state), route)
}

// boundResultState caps the observed state text at a rune-safe prefix:
// the value rides satellite JSON, so no log line or failure row ever
// carries unbounded child bytes.
func boundResultState(state string) string {
	if len(state) <= maxLoggedResultState {
		return state
	}
	cut := maxLoggedResultState
	for cut > 0 && state[cut]&0xC0 == 0x80 {
		cut--
	}
	return state[:cut] + "…"
}

// failClaim reports one failed claim and nothing else — no Release
// follows either route. The terminal route wins when the satellite
// declared the state terminal, the cause wraps a grant denial or a
// terminally refused carrier, or the granted attempt reached the
// attempt budget (escalated under attempt_budget_exhausted, cause
// telemetry preserved). Otherwise the claim fails retryable with
// VisibleAt set from the exponential backoff for its attempt, honoring
// the larger retry hint. A generic "retryable" class follows the
// terminal route as "terminal"; a specific class records as-is.
// Outcome errors are absorbed: lease expiry and the plane-side reaper
// own a claim whose fail call never landed.
func failClaim(ctx context.Context, cfg Config, plane cutovercontract.ClaimPlane, lease cutovercontract.Lease, failure claimFailure) {
	detail := failure.detail
	terminal := failure.terminal ||
		errors.Is(failure.cause, cutovercontract.ErrGrantDenied) ||
		errors.Is(failure.cause, cutovercontract.ErrTerminalCarrier) ||
		errors.Is(failure.cause, cutovercontract.ErrAuthDenied) ||
		errors.Is(failure.cause, cutovercontract.ErrSlotScopeTransport)
	if !terminal && lease.Attempt >= cfg.maxAttempts() {
		terminal = true
		detail.Class = failureClassAttemptBudgetExhausted
		detail.VisibleAt = time.Time{}
	}
	outcome := "retryable"
	var failErr error
	if terminal {
		outcome = "terminal"
		if detail.Class == "retryable" {
			detail.Class = "terminal"
		}
		failErr = plane.FailTerminal(ctx, lease, detail)
	} else {
		detail.VisibleAt = cfg.now().Add(retryDelay(lease.Attempt, failure.retryAfter))
		failErr = plane.FailRetryable(ctx, lease, detail)
	}
	if cfg.Logger != nil {
		attrs := []any{
			"event_name", "runtime.claim.failed",
			"claim_id", lease.ClaimID,
			"outcome", outcome,
			"failure_class", detail.Class,
			"failure_operation", detail.Operation,
			"attempt", lease.Attempt,
			"error", failure.cause,
		}
		if !detail.VisibleAt.IsZero() {
			attrs = append(attrs, "visible_at", detail.VisibleAt)
		}
		if failErr != nil {
			attrs = append(attrs, "fail_error", failErr)
		}
		cfg.Logger.Error("claim failed", attrs...)
	}
	// The one component-extension result record for this claim: an SDK
	// verdict carries the satellite state; a host verdict carries the
	// applied retryable/terminal state. Escalation to terminal at the
	// attempt budget keeps the satellite state (the extension still
	// asked for a retry; the host spent the budget), matching core.
	record := claimResultRecord{
		origin:       telemetrycontract.ExtensionStatusOriginHost,
		state:        outcome,
		failureClass: detail.Class,
		retryAfter:   failure.retryAfter,
		parsed:       failure.parsed,
		diagnostics:  failure.diagnostics,
	}
	if failure.sdkOrigin && failure.parsed != nil {
		record.origin = telemetrycontract.ExtensionStatusOriginSDK
		record.state = failure.parsed.State
	}
	recordClaimResult(ctx, cfg, record)
}
