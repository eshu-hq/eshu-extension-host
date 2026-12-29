// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package cutovercontract

import (
	"math"
	"slices"
)

// MergeAWSReadTimings combines two AWS timing aggregates, summing
// per-service and posture figures with saturating arithmetic,
// sorting services ascending, and ORing truncation. A nil src returns
// dst unchanged; a nil dst returns a deep clone of src. This is the
// one shared merge for the adapter (per-call capture) and worker
// (cross-page aggregation) so the two cannot drift.
func MergeAWSReadTimings(dst, src *AWSReadTimings) *AWSReadTimings {
	if src == nil {
		return dst
	}
	if dst == nil {
		return CloneAWSReadTimings(src)
	}
	totals := make(map[string]int64, len(dst.Services)+len(src.Services))
	for _, entry := range dst.Services {
		totals[entry.Service] = saturatingAddInt64(totals[entry.Service], entry.DurationMS)
	}
	for _, entry := range src.Services {
		totals[entry.Service] = saturatingAddInt64(totals[entry.Service], entry.DurationMS)
	}
	services := make([]AWSServiceReadTiming, 0, len(totals))
	for name, ms := range totals {
		services = append(services, AWSServiceReadTiming{Service: name, DurationMS: ms})
	}
	slices.SortFunc(services, func(a, b AWSServiceReadTiming) int {
		switch {
		case a.Service < b.Service:
			return -1
		case a.Service > b.Service:
			return 1
		default:
			return 0
		}
	})
	if len(services) == 0 {
		services = nil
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
		Services:       services,
		Posture:        posture,
		DroppedRecords: saturatingAddInt64(dst.DroppedRecords, src.DroppedRecords),
		Truncated:      dst.Truncated || src.Truncated,
	}
}

// CloneAWSReadTimings deep-copies one aggregate.
func CloneAWSReadTimings(src *AWSReadTimings) *AWSReadTimings {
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

// saturatingAddInt64 adds with saturation at math.MaxInt64.
func saturatingAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
