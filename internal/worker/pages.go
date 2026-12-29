// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-sdk/collector"
)

// pageContinuation carries the resume cursor on collector-sdk/v1alpha2
// through v1alpha4 continuation calls. It is absent on the first call,
// which stays byte-identical to the legacy single-call request, and on
// every call to a satellite that never paginates, so older satellites
// never observe it.
type pageContinuation struct {
	Cursor string `json:"cursor,omitempty"`
}

// resultPage is the host-side page envelope one paged collector call
// returns. Satellites spell the cursor and the more flag three ways
// (cursor/continuation_token/next_page_token,
// more/has_more): the decoder accepts every spelling and the request
// echoes the opaque cursor back under the canonical cursor key.
type resultPage struct {
	Cursor    string
	More      bool
	PageIndex int
	Total     int
}

// collectPagesDetailed reassembles one claim's pages by re-invoking
// the runner with the resume cursor until a final page closes the
// stream. It returns the assembled result (all pages' facts and
// statuses, telemetry deltas summed across pages, framing from the
// final page) plus the merged stderr diagnostics. first is the
// already-fetched first call outcome: a result with no page envelope
// is a single-shot answer and returns unchanged, so single-shot
// children keep working under a paged protocol. Every framing
// violation is terminal: the same satellite reproduces it on every
// retry, so requeueing only burns the hold. Cancellation abandons
// the loop and reports ctx.Err so the caller skips its outcome calls.
func collectPagesDetailed(ctx context.Context, cfg Config, runner cutoverRunner, contract []byte, first cutovercontract.RunOutcome) ([]byte, cutovercontract.StderrDiagnostics, error) {
	diag := first.Diagnostics
	firstEnvelope, err := pageEnvelopeOf(first.Result)
	if err != nil {
		return nil, diag, err
	}
	if firstEnvelope == nil {
		return first.Result, diag, nil
	}
	bound := cfg.effectiveMaxPages()
	var frames []json.RawMessage
	var statuses []json.RawMessage
	var telemetryAgg *collector.Telemetry
	pendingResult := first.Result
	pendingDiag := first.Diagnostics
	pendingContract := contract
	envelope := firstEnvelope
	declaredTotal := -1
	for index := 0; ; index++ {
		if ctx.Err() != nil {
			return nil, diag, ctx.Err()
		}
		if index >= bound {
			return nil, diag, fmt.Errorf("worker: paged result exceeded %d pages for one claim", bound)
		}
		if index > 0 {
			continued, err := withContinuation(pendingContract, envelope.Cursor)
			if err != nil {
				return nil, diag, err
			}
			pendingContract = continued
			outcome, err := runDetailed(ctx, runner, continued)
			if err != nil {
				return nil, mergeDiagnostics(diag, outcome.Diagnostics, false), &collectorRunError{err: err}
			}
			pendingResult = outcome.Result
			pendingDiag = outcome.Diagnostics
			envelope, err = pageEnvelopeOf(pendingResult)
			if err != nil {
				return nil, diag, err
			}
		}
		parsed, err := parsePagedResult(pendingResult)
		if err != nil {
			return nil, diag, err
		}
		if envelope == nil {
			if isVerdictPage(parsed.state, parsed.facts) {
				return pendingResult, mergeDiagnostics(diag, pendingDiag, true), nil
			}
			return nil, diag, errors.New("worker: paged result dropped its page envelope mid-stream")
		}
		if err := checkPageFraming(parsed, *envelope, index, cfg.protocolVersion()); err != nil {
			return nil, diag, err
		}
		if index > 0 && isVerdictPage(parsed.state, parsed.facts) {
			return pendingResult, mergeDiagnostics(diag, pendingDiag, true), nil
		}
		if declaredTotal < 0 {
			declaredTotal = envelope.Total
		} else if envelope.Total != declaredTotal {
			return nil, diag, errors.New("worker: paged result total_facts changed mid-stream")
		}
		if index > 0 {
			diag = mergeDiagnostics(diag, pendingDiag, false)
		}
		telemetryAgg = aggregateTelemetry(telemetryAgg, parsed.telemetry)
		frames = append(frames, parsed.facts...)
		statuses = append(statuses, parsed.statuses...)
		if !envelope.More {
			assembled, err := assemblePagedResult(pendingResult, frames, statuses, envelope.Total, telemetryAgg)
			return assembled, diag, err
		}
	}
}

// cutoverRunner is the collector-call seam the paged loop re-invokes.
// It matches cutovercontract.Runner method-for-method; the worker loop
// binds the real seam, and the fake in tests binds the same shape.
type cutoverRunner interface {
	RunCollector(ctx context.Context, contractJSON []byte) ([]byte, error)
}

// collectorRunError marks a child execution failure on a paged
// continuation call (page 1 onward). It wraps the runner's error
// unchanged so errors.Is/As still see the runner's sentinels (a
// grant denial stays terminal through the outcome partition), while
// letting serveOne tell a child failure apart from a page-framing or
// reassembly violation: the child failure routes retryable through
// failureFor with the collector_run operation, exactly like a page-0
// run error, and only framing violations stay terminal.
type collectorRunError struct {
	err error
}

// Error reports the runner's error text unchanged.
func (e *collectorRunError) Error() string {
	if e == nil || e.err == nil {
		return "worker: paged collector call failed"
	}
	return e.err.Error()
}

// Unwrap exposes the runner's error for sentinel matching.
func (e *collectorRunError) Unwrap() error { return e.err }

// pagedResult is the read-subset of one paged collector answer the
// loop validates and assembles: its state, its raw fact and status
// elements, and its rendered protocol version.
type pagedResult struct {
	state     string
	facts     []json.RawMessage
	statuses  []json.RawMessage
	protocol  string
	hasCursor bool
	telemetry *collector.Telemetry
}

// parsePagedResult decodes the routing subset of one collector answer.
// Facts and statuses stay raw: the loop concatenates them verbatim
// into the assembled result. Anything but well-formed JSON of this
// shape fails closed.
func parsePagedResult(raw []byte) (pagedResult, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return pagedResult{}, fmt.Errorf("worker: paged result is not valid JSON: %w", err)
	}
	parsed := pagedResult{}
	if version, ok := envelope["protocol_version"]; ok {
		if err := json.Unmarshal(version, &parsed.protocol); err != nil {
			return pagedResult{}, errors.New("worker: paged result protocol_version is not a string")
		}
	}
	if state, ok := envelope["state"]; ok {
		if err := json.Unmarshal(state, &parsed.state); err != nil {
			return pagedResult{}, errors.New("worker: paged result state is not a string")
		}
	}
	if facts, ok := envelope["facts"]; ok {
		if err := json.Unmarshal(facts, &parsed.facts); err != nil {
			return pagedResult{}, errors.New("worker: paged result facts is not an array")
		}
	}
	if statuses, ok := envelope["statuses"]; ok {
		if err := json.Unmarshal(statuses, &parsed.statuses); err != nil {
			return pagedResult{}, errors.New("worker: paged result statuses is not an array")
		}
	}
	if cursor, ok := envelope["cursor"]; ok && strings.TrimSpace(string(cursor)) != "null" {
		parsed.hasCursor = true
	}
	if telemetry, ok := envelope["telemetry"]; ok && strings.TrimSpace(string(telemetry)) != "null" {
		// Best-effort per page: a malformed or SDK-invalid delta on
		// this page simply does not aggregate or replay, so it can
		// never poison valid pages' deltas or become a framing
		// (terminal) failure. Each page validates independently.
		var delta collector.Telemetry
		if err := json.Unmarshal(telemetry, &delta); err == nil && delta.Validate() == nil {
			parsed.telemetry = &delta
		}
	}
	return parsed, nil
}

// checkPageFraming enforces the stream framing before any content
// validation: the result must speak the requested protocol, pages must
// be indexed gaplessly from zero, the declared total cannot be
// negative, a continuation page must name its resume cursor and carry
// a completable state, and a final page must not carry a cursor. Only
// bounded host-written values reach these errors: the cursor is opaque
// satellite material and never does.
func checkPageFraming(parsed pagedResult, envelope resultPage, index int, wantProtocol string) error {
	if parsed.protocol != wantProtocol {
		return fmt.Errorf("worker: paged result speaks %q, want the requested %q",
			boundResultState(parsed.protocol), wantProtocol)
	}
	if envelope.PageIndex != index {
		return fmt.Errorf("worker: paged result page_index %d breaks the sequence at page %d", envelope.PageIndex, index)
	}
	if envelope.Total < 0 {
		return errors.New("worker: paged result total_facts must be >= 0")
	}
	if envelope.More {
		if strings.TrimSpace(envelope.Cursor) == "" {
			return errors.New("worker: paged result continuation is missing its cursor")
		}
		if parsed.hasCursor {
			return errors.New("worker: paged result must not carry a cursor on an intermediate page")
		}
		if parsed.state != completeResultState && parsed.state != "partial" {
			return fmt.Errorf("worker: paged result must not request continuation (state %s)",
				boundResultState(parsed.state))
		}
		return nil
	}
	if strings.TrimSpace(envelope.Cursor) != "" {
		return errors.New("worker: paged result final page must not carry a cursor")
	}
	return nil
}

// isVerdictPage reports whether a page ends the stream with its own
// verdict: a retryable or terminal result with no facts. It carries
// nothing to commit, so the earlier pages' facts are dropped rather
// than stamped onto a failure result that must not carry them. A
// completable state (complete or partial) is never a verdict, and an
// empty state is not one either: unreadable output fails the framing,
// never masquerades as a verdict.
func isVerdictPage(state string, facts []json.RawMessage) bool {
	return (state == terminalResultState || state == "retryable") && len(facts) == 0
}

// assemblePagedResult builds the one assembled result from the final
// page framing with every page's facts and statuses concatenated. A
// declared total must match the reassembled count, or the assembly
// fails closed instead of committing a short generation as whole.
func assemblePagedResult(final []byte, facts, statuses []json.RawMessage, declaredTotal int, telemetryAgg *collector.Telemetry) ([]byte, error) {
	if len(facts) != declaredTotal {
		return nil, fmt.Errorf("worker: paged result reassembled %d facts, want declared total %d",
			len(facts), declaredTotal)
	}
	if facts == nil {
		facts = []json.RawMessage{}
	}
	if statuses == nil {
		statuses = []json.RawMessage{}
	}
	factsRaw, err := json.Marshal(facts)
	if err != nil {
		return nil, fmt.Errorf("worker: paged result facts do not reassemble: %w", err)
	}
	statusesRaw, err := json.Marshal(statuses)
	if err != nil {
		return nil, fmt.Errorf("worker: paged result statuses do not reassemble: %w", err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(final, &envelope); err != nil {
		return nil, fmt.Errorf("worker: paged result is not valid JSON: %w", err)
	}
	envelope["facts"] = factsRaw
	envelope["statuses"] = statusesRaw
	delete(envelope, "page")
	if agg := telemetryJSON(telemetryAgg); agg != nil {
		envelope["telemetry"] = agg
	} else {
		delete(envelope, "telemetry")
	}
	assembled, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("worker: paged result does not reassemble: %w", err)
	}
	return assembled, nil
}

// withContinuation clones one contract request with the resume cursor
// set. The first call carries no continuation key (omitempty), so only
// resumed calls observe it.
func withContinuation(contractJSON []byte, cursor string) ([]byte, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(contractJSON, &envelope); err != nil {
		return nil, fmt.Errorf("worker: contract request is not valid JSON: %w", err)
	}
	continuation, err := json.Marshal(pageContinuation{Cursor: cursor})
	if err != nil {
		return nil, fmt.Errorf("worker: continuation does not encode: %w", err)
	}
	envelope["continuation"] = continuation
	continued, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("worker: continued request does not encode: %w", err)
	}
	return continued, nil
}

// pageEnvelopeOf decodes the page envelope of one collector answer, or
// nil when the answer carries none (null or absent). A present but
// malformed envelope fails closed. The cursor and more flag accept
// every documented spelling; page_index and total_facts must be
// non-negative JSON integers.
func pageEnvelopeOf(raw []byte) (*resultPage, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("worker: paged result is not valid JSON: %w", err)
	}
	pageRaw, ok := envelope["page"]
	if !ok || strings.TrimSpace(string(pageRaw)) == "null" {
		return nil, nil
	}
	var page map[string]json.RawMessage
	if err := json.Unmarshal(pageRaw, &page); err != nil {
		return nil, errors.New("worker: paged result page envelope is not an object")
	}
	decoded := resultPage{}
	var err error
	if decoded.Cursor, err = pageString(page, "cursor", "continuation_token", "next_page_token"); err != nil {
		return nil, err
	}
	if decoded.More, err = pageBool(page, "more", "has_more"); err != nil {
		return nil, err
	}
	if decoded.PageIndex, err = pageInt(page, "page_index"); err != nil {
		return nil, err
	}
	if decoded.Total, err = pageInt(page, "total_facts"); err != nil {
		return nil, err
	}
	return &decoded, nil
}

// hasPageEnvelope reports whether a single-call answer carries a page
// envelope. The v1alpha1 lane rejects those: it cannot fetch the later
// pages, so accepting one would commit a single page as the whole
// generation and silently drop the rest.
func hasPageEnvelope(raw []byte) bool {
	envelope, err := pageEnvelopeOf(raw)
	return err == nil && envelope != nil
}

// pageString reads the first present key as a string. Unknown extra
// keys are tolerated: the envelope is satellite-shaped and wider
// readers must not refuse it.
func pageString(page map[string]json.RawMessage, keys ...string) (string, error) {
	for _, key := range keys {
		raw, ok := page[key]
		if !ok {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", fmt.Errorf("worker: paged result page key %q is not a string", key)
		}
		return value, nil
	}
	return "", nil
}

// pageBool reads the first present key as a boolean.
func pageBool(page map[string]json.RawMessage, keys ...string) (bool, error) {
	for _, key := range keys {
		raw, ok := page[key]
		if !ok {
			continue
		}
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return false, fmt.Errorf("worker: paged result page key %q is not a boolean", key)
		}
		return value, nil
	}
	return false, nil
}

// pageInt reads an absent key as zero and a present key as a
// non-negative JSON integer. Fractional, negative, or overflowing
// values fail closed.
func pageInt(page map[string]json.RawMessage, key string) (int, error) {
	raw, ok := page[key]
	if !ok {
		return 0, nil
	}
	var value json.Number
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, fmt.Errorf("worker: paged result page key %q is not a number", key)
	}
	parsed, err := value.Int64()
	if err != nil || parsed < 0 || parsed > int64(^uint(0)>>1) {
		return 0, fmt.Errorf("worker: paged result page key %q is not a non-negative integer", key)
	}
	return int(parsed), nil
}

// continuationFailure routes one collectPages error to its outcome: a
// wrapped child execution failure (the runner itself errored on a
// continuation call) retries through failureFor with the collector_run
// operation, exactly like a page-0 run error — the unwrap chain stays
// intact, so a runner-reported grant denial still escalates to
// terminal in the outcome partition. Every other error is a
// page-framing or reassembly violation and stays terminal: the same
// satellite reproduces it on every retry.
func continuationFailure(err error) claimFailure {
	var runErr *collectorRunError
	if errors.As(err, &runErr) {
		return failureFor(err, "collector_run", "retryable")
	}
	return pageFailure(err)
}

// singleCallPageViolation fails a single-call (v1alpha1) result closed
// when it carries a page member — well-formed or malformed. A
// present-but-malformed "page" (a number, a mistyped object) must not
// be swallowed by a failed envelope decode: committing it would persist
// a partial generation as the whole. Anything without a "page" key
// (including non-JSON bytes) reads as no violation, so the result
// router still owns that verdict.
func singleCallPageViolation(raw []byte) error {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil
	}
	pageRaw, ok := envelope["page"]
	if !ok || strings.TrimSpace(string(pageRaw)) == "null" {
		return nil
	}
	parsed, err := pageEnvelopeOf(raw)
	if err != nil {
		return err
	}
	if parsed != nil {
		return errors.New("worker: single-call result carries a page envelope but the runner does not page")
	}
	return nil
}

// pageFailure builds the terminal routing input for a page-framing or
// reassembly violation. The verdict is terminal by construction: the
// same satellite reproduces the same framing on every retry. The cause
// text is host-written framing detail (counts, positions, bounded
// state spellings), never opaque satellite bytes, so it is safe to
// record.
func pageFailure(cause error) claimFailure {
	message := ""
	if cause != nil {
		message = cause.Error()
	}
	return claimFailure{
		cause: cause,
		detail: cutovercontract.FailureDetail{
			Class:     "invalid_result",
			Message:   message,
			Operation: "paged_result",
		},
		terminal: true,
	}
}
