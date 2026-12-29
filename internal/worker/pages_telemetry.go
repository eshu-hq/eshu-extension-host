// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"math"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-sdk/collector"
)

// collectPages keeps the legacy two-value shape for callers that do
// not consume stderr diagnostics; serveOne uses collectPagesDetailed.
func collectPages(ctx context.Context, cfg Config, runner cutoverRunner, contract, first []byte) ([]byte, error) {
	assembled, _, err := collectPagesDetailed(ctx, cfg, runner, contract,
		cutovercontract.RunOutcome{Result: first})
	return assembled, err
}

// aggregateTelemetry sums one page's telemetry delta into the running
// aggregate: counters add by (name, labels); histograms add by
// (name, labels, bounds) element-wise. Series identity excludes unit
// because collector.Telemetry.Validate enforces uniqueness on
// (name, labels) alone: a later page naming the same series with a
// different unit is dropped whole, never appended as a duplicate.
// Each page's delta is validated independently first: an invalid page is dropped whole so
// it can never poison valid pages. Additions are overflow-checked
// before any mutation: a counter whose sum would become non-finite, or
// a histogram whose bucket/count addition would overflow uint64 or
// whose sum would become non-finite, is dropped whole for that page.
// A histogram whose bounds differ from the first page's series is
// dropped when its (name, labels) identity is already used, so the
// aggregate always satisfies the SDK duplicate-series rule. The
// aggregate is capped at the SDK series limit so it stays valid for
// replay. Nil input returns the aggregate unchanged.
func aggregateTelemetry(agg, next *collector.Telemetry) *collector.Telemetry {
	if next == nil || next.Validate() != nil {
		return agg
	}
	if agg == nil {
		return cloneTelemetry(next)
	}
	for _, c := range next.Counters {
		merged := false
		for i := range agg.Counters {
			if !sameSeries(agg.Counters[i].Name, agg.Counters[i].Labels, c.Name, c.Labels) {
				continue
			}
			merged = true // Same (name, labels): handled even when dropped below.
			if agg.Counters[i].Unit != c.Unit {
				break
			}
			sum := agg.Counters[i].Value + c.Value
			if math.IsNaN(sum) || math.IsInf(sum, 0) {
				merged = true // Drop this page's increment, keep aggregate valid.
				break
			}
			agg.Counters[i].Value = sum
			merged = true
			break
		}
		if !merged && len(agg.Counters)+len(agg.Histograms) < collector.MaxTelemetrySeries {
			agg.Counters = append(agg.Counters, cloneCounter(c))
		}
	}
	for _, h := range next.Histograms {
		handled := false
		for i := range agg.Histograms {
			if !sameSeries(agg.Histograms[i].Name, agg.Histograms[i].Labels, h.Name, h.Labels) {
				continue
			}
			handled = true
			if agg.Histograms[i].Unit != h.Unit {
				break
			}
			if !sameBounds(agg.Histograms[i].Bounds, h.Bounds) || len(agg.Histograms[i].BucketCounts) != len(h.BucketCounts) {
				break
			}
			if !histogramAddFits(agg.Histograms[i], h) {
				break
			}
			for b := range agg.Histograms[i].BucketCounts {
				agg.Histograms[i].BucketCounts[b] += h.BucketCounts[b]
			}
			agg.Histograms[i].Count += h.Count
			agg.Histograms[i].Sum += h.Sum
			break
		}
		if !handled && len(agg.Counters)+len(agg.Histograms) < collector.MaxTelemetrySeries {
			agg.Histograms = append(agg.Histograms, cloneHistogram(h))
		}
	}
	return agg
}

// histogramAddFits reports whether adding addend into dst stays within
// uint64 bucket/count bounds and a finite float64 sum.
func histogramAddFits(dst, addend collector.HistogramDelta) bool {
	if addend.Count > math.MaxUint64-dst.Count {
		return false
	}
	for b := range dst.BucketCounts {
		if addend.BucketCounts[b] > math.MaxUint64-dst.BucketCounts[b] {
			return false
		}
	}
	sum := dst.Sum + addend.Sum
	return !math.IsNaN(sum) && !math.IsInf(sum, 0)
}

// cloneTelemetry deep-copies a validated delta so aggregation never
// mutates the caller's slices or maps.
func cloneTelemetry(src *collector.Telemetry) *collector.Telemetry {
	if src == nil {
		return nil
	}
	out := &collector.Telemetry{}
	for _, c := range src.Counters {
		out.Counters = append(out.Counters, cloneCounter(c))
	}
	for _, h := range src.Histograms {
		out.Histograms = append(out.Histograms, cloneHistogram(h))
	}
	return out
}

func cloneCounter(c collector.CounterDelta) collector.CounterDelta {
	out := c
	out.Labels = cloneLabels(c.Labels)
	return out
}

func cloneHistogram(h collector.HistogramDelta) collector.HistogramDelta {
	out := h
	out.Labels = cloneLabels(h.Labels)
	out.Bounds = append([]float64(nil), h.Bounds...)
	out.BucketCounts = append([]uint64(nil), h.BucketCounts...)
	return out
}

func cloneLabels(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return labels
	}
	out := make(map[string]string, len(labels))
	for k, v := range labels {
		out[k] = v
	}
	return out
}

// sameSeries reports whether two deltas name the same series, on
// (name, labels) only — the identity collector.Telemetry.Validate
// enforces. Unit is deliberately excluded; callers drop a same-series
// delta whose unit differs from the aggregate's.
func sameSeries(nameA string, labelsA map[string]string, nameB string, labelsB map[string]string) bool {
	if nameA != nameB || len(labelsA) != len(labelsB) {
		return false
	}
	for k, v := range labelsA {
		if labelsB[k] != v {
			return false
		}
	}
	return true
}

// sameBounds reports whether two bound slices are identical.
func sameBounds(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// telemetryJSON renders a valid aggregate for embedding in the assembled
// result envelope, or nil when no page carried telemetry or the
// aggregate no longer validates.
func telemetryJSON(agg *collector.Telemetry) json.RawMessage {
	if agg == nil || (len(agg.Counters) == 0 && len(agg.Histograms) == 0) {
		return nil
	}
	if err := agg.Validate(); err != nil {
		return nil
	}
	raw, err := json.Marshal(agg)
	if err != nil {
		return nil
	}
	return raw
}
