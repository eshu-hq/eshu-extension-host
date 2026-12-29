// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package cutovercontract

import "context"

// InputLimitFigures are the byte figures a satellite prints on its
// stderr record when a claim fails as input_limit_exceeded. Numbers
// only: the host relays an allowlist of three int64 keys and never a
// satellite string, a raw line, or any other key.
type InputLimitFigures struct {
	InflatedBytes   int64
	BudgetBytes     int64
	CompressedBytes int64
}

// SeedFigures are the NVD seed timing a satellite prints on its
// stderr record when it serves a window. Numbers only.
type SeedFigures struct {
	ReadMS  int64
	Buckets int64
	Bytes   int64
}

// AWSServiceReadTiming is the summed duration_ms of one AWS service's
// validated "service read" stderr records for a claim. Service is
// always a host-owned constant from the static AWS service
// vocabulary, never a satellite-allocated string.
type AWSServiceReadTiming struct {
	Service    string
	DurationMS int64
}

// AWSPostureReadFigures are the summed Inspector v2 "posture read"
// stderr figures for a claim. Numbers only.
type AWSPostureReadFigures struct {
	DurationMS    int64
	CoveragePages int64
	FindingPages  int64
	Rows          int64
}

// AWSReadTimings holds the allowlisted per-service read timings,
// optional Inspector v2 posture figures, the dropped prefilter-matched
// record count, and the scan-truncation signal parsed from an AWS
// satellite's stderr. Services is sorted ascending by canonical
// service name; Posture is nil when no valid "posture read" record ran.
type AWSReadTimings struct {
	Services       []AWSServiceReadTiming
	Posture        *AWSPostureReadFigures
	DroppedRecords int64
	Truncated      bool
}

// StderrDiagnostics carries every validated numeric figure group one
// collector call's stderr produced, plus the capture bounds. A nil
// group means the child printed no complete record for it. Figures
// are numbers and host-canonical constants only; raw stderr never
// rides this seam.
type StderrDiagnostics struct {
	InputLimit *InputLimitFigures
	Seed       *SeedFigures
	AWS        *AWSReadTimings
	Bytes      int64
	Truncated  bool
}

// RunOutcome is one detailed collector call result: the strict-decoded
// result bytes plus the stderr diagnostics captured during the call.
type RunOutcome struct {
	Result      []byte
	Diagnostics StderrDiagnostics
}

// DetailedRunner is the optional runner upgrade: a Runner that also
// returns per-call stderr diagnostics so the worker can relay
// allowlisted numeric figures on the per-claim result log line. The
// worker type-asserts for it and falls back to Runner.
type DetailedRunner interface {
	Runner
	RunCollectorDetailed(ctx context.Context, contractJSON []byte) (RunOutcome, error)
}
