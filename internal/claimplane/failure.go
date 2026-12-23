// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Failure-detail sanitization for the two fail outcomes (issue #33).
// Class and Message can originate in untrusted satellite JSON, so every
// field is reduced to a bounded, safe shape here, at the one place
// that stamps it onto the wire — never by trusting the caller.
package claimplane

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Failure-detail bounds mirror the spec-side limits: a class token of
// at most 128 bytes, a message of at most 512 runes, an operation
// token of at most 64 bytes, and one attempt's invisibility capped at
// an hour.
const (
	maxFailureClassBytes     = 128
	maxFailureMessageRunes   = 512
	maxFailureOperationBytes = 64
	maxRetryVisibility       = time.Hour
	minRetryVisibility       = time.Second
)

// sanitizeFailureClass reduces an untrusted class to a bounded safe
// token: trimmed, at most 128 bytes, ASCII [a-zA-Z0-9._:-] only (which
// excludes whitespace and control characters). An empty or invalid
// class falls back to the route default the caller names.
func sanitizeFailureClass(raw, fallback string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxFailureClassBytes {
		return fallback
	}
	for _, r := range trimmed {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == ':' || r == '-':
		default:
			return fallback
		}
	}
	return trimmed
}

// boundFailureMessage reduces an untrusted message to bounded operator
// text: control characters become spaces, the result is trimmed and
// capped at 512 runes (the truncation ellipsis included in the cap).
// An empty result falls back to the bounded diagnostic the caller
// names, so a fail row never records a blank cause.
func boundFailureMessage(raw, fallback string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return fallback
	}
	if utf8.RuneCountInString(trimmed) <= maxFailureMessageRunes {
		return trimmed
	}
	runes := []rune(trimmed)
	return string(runes[:maxFailureMessageRunes-1]) + "…"
}

// sanitizeFailureOperation reduces an operation to a bounded [a-z0-9_]
// token of at most 64 bytes. Anything else — uppercase, punctuation, a
// URL or response fragment — is invalid and records as empty
// (unrecorded), never transformed into a token it did not say.
func sanitizeFailureOperation(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxFailureOperationBytes {
		return ""
	}
	for _, r := range trimmed {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			continue
		}
		return ""
	}
	return trimmed
}

// clampFailureStatusCode keeps a provider status inside the HTTP range
// the spec mutation accepts: anything below 0 or above 599 records as
// 0 (unknown).
func clampFailureStatusCode(status int) int {
	if status < 0 || status > 599 {
		return 0
	}
	return status
}

// retryVisibleAt resolves one retryable fail's visibility against the
// stamped observed_at. A requested time after observed_at is honored
// up to the one-hour cap; anything at or before observed_at floors to
// observed_at+1s, so a retryable row is never immediately visible.
func retryVisibleAt(observedAt, requested time.Time) time.Time {
	observedAt = observedAt.UTC()
	if requested.After(observedAt) {
		visible := requested.UTC()
		if capAt := observedAt.Add(maxRetryVisibility); visible.After(capAt) {
			return capAt
		}
		return visible
	}
	return observedAt.Add(minRetryVisibility)
}
