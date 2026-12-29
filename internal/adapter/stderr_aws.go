// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"slices"
	"strconv"
)

// AWS stderr timing messages emitted by eshu-collector-aws-cloud as
// structured slog JSON lines on stderr.
const (
	awsMsgServiceRead = "service read"
	awsMsgPostureRead = "posture read"
	awsPostureService = "inspector2"
)

var (
	awsServiceReadToken = []byte(`"` + awsMsgServiceRead + `"`)
	awsPostureReadToken = []byte(`"` + awsMsgPostureRead + `"`)
)

// Key bits for duplicate detection across the strict record
// allowlist. Any key outside the union of relayed and discard keys
// drops the whole record.
const (
	awsKeyMsg uint32 = 1 << iota
	awsKeyService
	awsKeyDurationMS
	awsKeyCoveragePages
	awsKeyFindingPages
	awsKeyRows
	awsKeyTime
	awsKeyLevel
	awsKeyAccountID
	awsKeyRegion
	awsKeyPass
	awsKeyOutcome
	awsKeyStopReason
	awsKeyErrorCode
	awsKeySDKRetries
	awsKeyCycleType
	awsKeyCycleSliceRows
	awsKeyCycleShardRows
	awsKeyCycleClaims
	awsKeyCycleAgeSeconds
	awsKeyCycleComplete
)

const (
	awsServiceReadForbiddenKeys = awsKeyCoveragePages |
		awsKeyFindingPages |
		awsKeyRows |
		awsKeyStopReason |
		awsKeyCycleType |
		awsKeyCycleSliceRows |
		awsKeyCycleShardRows |
		awsKeyCycleClaims |
		awsKeyCycleAgeSeconds |
		awsKeyCycleComplete
	awsServiceReadRequiredKeys  = awsKeyService | awsKeyDurationMS
	awsPostureReadForbiddenKeys = awsKeyPass
	awsPostureReadRequiredKeys  = awsKeyDurationMS | awsKeyCoveragePages | awsKeyFindingPages
)

type awsDiscardKind uint8

const (
	awsDiscardString awsDiscardKind = iota + 1
	awsDiscardNonNegInt
	awsDiscardBool
)

// awsDiscardKeySpec pairs a duplicate-detection bit with the strict
// JSON type a discard context value must carry.
type awsDiscardKeySpec struct {
	bit  uint32
	kind awsDiscardKind
}

// awsDiscardKeys maps the non-relayed context keys on the AWS
// collector's slog lines to their strict JSON type. Values are
// type-validated and immediately discarded without retaining any
// satellite string.
var awsDiscardKeys = map[string]awsDiscardKeySpec{
	"time":              {bit: awsKeyTime, kind: awsDiscardString},
	"level":             {bit: awsKeyLevel, kind: awsDiscardString},
	"account_id":        {bit: awsKeyAccountID, kind: awsDiscardString},
	"region":            {bit: awsKeyRegion, kind: awsDiscardString},
	"pass":              {bit: awsKeyPass, kind: awsDiscardString},
	"outcome":           {bit: awsKeyOutcome, kind: awsDiscardString},
	"stop_reason":       {bit: awsKeyStopReason, kind: awsDiscardString},
	"error_code":        {bit: awsKeyErrorCode, kind: awsDiscardString},
	"sdk_retries":       {bit: awsKeySDKRetries, kind: awsDiscardNonNegInt},
	"cycle_type":        {bit: awsKeyCycleType, kind: awsDiscardString},
	"cycle_slice_rows":  {bit: awsKeyCycleSliceRows, kind: awsDiscardNonNegInt},
	"cycle_shard_rows":  {bit: awsKeyCycleShardRows, kind: awsDiscardNonNegInt},
	"cycle_claims":      {bit: awsKeyCycleClaims, kind: awsDiscardNonNegInt},
	"cycle_age_seconds": {bit: awsKeyCycleAgeSeconds, kind: awsDiscardNonNegInt},
	"cycle_complete":    {bit: awsKeyCycleComplete, kind: awsDiscardBool},
}

// parsedAWSTimingLine is one strictly validated timing record.
type parsedAWSTimingLine struct {
	isPosture     bool
	service       string
	durationMS    int64
	coveragePages int64
	findingPages  int64
	rows          int64
}

// parseAWSReadTimingLine decodes one stderr line under the strict
// allowlist: exact keys, no duplicates, relayed numerics as strict
// non-negative JSON integers, discard context keys strictly typed,
// service in the canonical vocabulary, and no trailing data. Any
// violation drops the whole record.
func parseAWSReadTimingLine(line []byte) (parsedAWSTimingLine, bool) {
	dec := json.NewDecoder(bytes.NewReader(line))
	tok, err := dec.Token()
	if err != nil {
		return parsedAWSTimingLine{}, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return parsedAWSTimingLine{}, false
	}
	var seen uint32
	var msg string
	var out parsedAWSTimingLine
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return parsedAWSTimingLine{}, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return parsedAWSTimingLine{}, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return parsedAWSTimingLine{}, false
		}
		if !applyAWSTimingField(key, raw, &seen, &msg, &out) {
			return parsedAWSTimingLine{}, false
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return parsedAWSTimingLine{}, false
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return parsedAWSTimingLine{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return parsedAWSTimingLine{}, false
	}
	switch msg {
	case awsMsgServiceRead:
		if seen&awsServiceReadForbiddenKeys != 0 || seen&awsServiceReadRequiredKeys != awsServiceReadRequiredKeys {
			return parsedAWSTimingLine{}, false
		}
		return out, true
	case awsMsgPostureRead:
		if seen&awsPostureReadForbiddenKeys != 0 || seen&awsPostureReadRequiredKeys != awsPostureReadRequiredKeys {
			return parsedAWSTimingLine{}, false
		}
		if seen&awsKeyService != 0 && out.service != awsPostureService {
			return parsedAWSTimingLine{}, false
		}
		out.isPosture = true
		return out, true
	default:
		return parsedAWSTimingLine{}, false
	}
}

// applyAWSTimingField validates one key/value pair into out (relayed
// keys) or discards it (context keys), updating the seen bitmask.
func applyAWSTimingField(key string, raw json.RawMessage, seen *uint32, msg *string, out *parsedAWSTimingLine) bool {
	if spec, ok := awsDiscardKeys[key]; ok {
		if *seen&spec.bit != 0 {
			return false
		}
		switch spec.kind {
		case awsDiscardString:
			if !isStrictJSONString(raw) {
				return false
			}
		case awsDiscardNonNegInt:
			if _, ok := parseStrictNonNegInt64(raw); !ok {
				return false
			}
		case awsDiscardBool:
			if !isStrictJSONBool(raw) {
				return false
			}
		default:
			return false
		}
		*seen |= spec.bit
		return true
	}
	switch key {
	case "msg":
		if *seen&awsKeyMsg != 0 {
			return false
		}
		val, ok := parseStrictJSONString(raw)
		if !ok || (val != awsMsgServiceRead && val != awsMsgPostureRead) {
			return false
		}
		*seen |= awsKeyMsg
		*msg = val
		return true
	case "service":
		if *seen&awsKeyService != 0 {
			return false
		}
		val, ok := parseStrictJSONString(raw)
		if !ok {
			return false
		}
		canon, ok := canonicalAWSService(val)
		if !ok {
			return false
		}
		*seen |= awsKeyService
		out.service = canon
		return true
	case "duration_ms":
		return decodeAWSIntField(raw, awsKeyDurationMS, seen, &out.durationMS)
	case "coverage_pages":
		return decodeAWSIntField(raw, awsKeyCoveragePages, seen, &out.coveragePages)
	case "finding_pages":
		return decodeAWSIntField(raw, awsKeyFindingPages, seen, &out.findingPages)
	case "rows":
		return decodeAWSIntField(raw, awsKeyRows, seen, &out.rows)
	default:
		return false
	}
}

// decodeAWSIntField decodes one strict non-negative integer field.
func decodeAWSIntField(raw json.RawMessage, bit uint32, seen *uint32, dst *int64) bool {
	if *seen&bit != 0 {
		return false
	}
	val, ok := parseStrictNonNegInt64(raw)
	if !ok {
		return false
	}
	*seen |= bit
	*dst = val
	return true
}

// isStrictJSONString reports whether raw is one JSON string value.
func isStrictJSONString(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' && json.Valid(trimmed)
}

// isStrictJSONBool reports whether raw is true or false.
func isStrictJSONBool(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return bytes.Equal(trimmed, []byte("true")) || bytes.Equal(trimmed, []byte("false"))
}

// parseStrictJSONString decodes one JSON string value.
func parseStrictJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return "", false
	}
	var out string
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return "", false
	}
	return out, true
}

// parseStrictNonNegInt64 accepts only a bare base-10 non-negative
// JSON integer with no sign, leading zero, fraction, or exponent.
func parseStrictNonNegInt64(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (len(trimmed) > 1 && trimmed[0] == '0') {
		return 0, false
	}
	for _, b := range trimmed {
		if b < '0' || b > '9' {
			return 0, false
		}
	}
	val, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil || val < 0 {
		return 0, false
	}
	return val, true
}

// saturatingAddInt64 adds with saturation at math.MaxInt64.
func saturatingAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// sortedAWSServiceTimings renders per-service totals sorted ascending
// by canonical service name.
func sortedAWSServiceTimings(totals map[string]int64) []AWSServiceReadTiming {
	if len(totals) == 0 {
		return nil
	}
	out := make([]AWSServiceReadTiming, 0, len(totals))
	for svc, ms := range totals {
		out = append(out, AWSServiceReadTiming{Service: svc, DurationMS: ms})
	}
	slices.SortFunc(out, func(a, b AWSServiceReadTiming) int {
		switch {
		case a.Service < b.Service:
			return -1
		case a.Service > b.Service:
			return 1
		default:
			return 0
		}
	})
	return out
}

// mergeAWSReadTimings combines two per-page timing aggregates,
// summing with saturating arithmetic and ORing truncation.
func mergeAWSReadTimings(dst, src *AWSReadTimings) *AWSReadTimings {
	if src == nil {
		return dst
	}
	if dst == nil {
		return cloneAWSReadTimings(src)
	}
	totals := make(map[string]int64, len(dst.Services)+len(src.Services))
	for _, entry := range dst.Services {
		totals[entry.Service] = saturatingAddInt64(totals[entry.Service], entry.DurationMS)
	}
	for _, entry := range src.Services {
		totals[entry.Service] = saturatingAddInt64(totals[entry.Service], entry.DurationMS)
	}
	var posture *AWSPostureReadFigures
	if dst.Posture != nil || src.Posture != nil {
		posture = &AWSPostureReadFigures{}
		if dst.Posture != nil {
			*posture = *dst.Posture
		}
		if src.Posture != nil {
			posture.DurationMS = saturatingAddInt64(posture.DurationMS, src.Posture.DurationMS)
			posture.CoveragePages = saturatingAddInt64(posture.CoveragePages, src.Posture.CoveragePages)
			posture.FindingPages = saturatingAddInt64(posture.FindingPages, src.Posture.FindingPages)
			posture.Rows = saturatingAddInt64(posture.Rows, src.Posture.Rows)
		}
	}
	return &AWSReadTimings{
		Services:       sortedAWSServiceTimings(totals),
		Posture:        posture,
		DroppedRecords: saturatingAddInt64(dst.DroppedRecords, src.DroppedRecords),
		Truncated:      dst.Truncated || src.Truncated,
	}
}

// cloneAWSReadTimings deep-copies one aggregate.
func cloneAWSReadTimings(src *AWSReadTimings) *AWSReadTimings {
	if src == nil {
		return nil
	}
	out := &AWSReadTimings{DroppedRecords: src.DroppedRecords, Truncated: src.Truncated}
	if len(src.Services) > 0 {
		out.Services = append([]AWSServiceReadTiming(nil), src.Services...)
	}
	if src.Posture != nil {
		p := *src.Posture
		out.Posture = &p
	}
	return out
}
