// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"math"
	"sort"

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

// saturatingAdd adds int64 values with saturation at math.MaxInt64.
func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// sortStrings sorts names ascending for deterministic merged output.
func sortStrings(names []string) { sort.Strings(names) }

// aggregateTelemetry sums one page's telemetry delta into the running
// aggregate: counters add by (name, unit, labels); histograms add by
// (name, unit, labels, bounds) element-wise. A histogram whose bounds
// differ from the first page's series is kept as its own entry only
// when its (name, labels) identity is still unused, so the aggregate
// always satisfies the SDK duplicate-series rule; a conflicting later
// series is dropped rather than corrupting the aggregate. Nil input
// returns the aggregate unchanged.
func aggregateTelemetry(agg, next *collector.Telemetry) *collector.Telemetry {
	if next == nil {
		return agg
	}
	if agg == nil {
		clone := *next
		clone.Counters = append([]collector.CounterDelta(nil), next.Counters...)
		clone.Histograms = append([]collector.HistogramDelta(nil), next.Histograms...)
		return &clone
	}
	for _, c := range next.Counters {
		merged := false
		for i := range agg.Counters {
			if sameSeries(agg.Counters[i].Name, agg.Counters[i].Unit, agg.Counters[i].Labels, c.Name, c.Unit, c.Labels) {
				agg.Counters[i].Value += c.Value
				merged = true
				break
			}
		}
		if !merged {
			agg.Counters = append(agg.Counters, c)
		}
	}
	for _, h := range next.Histograms {
		merged := false
		conflict := false
		for i := range agg.Histograms {
			if !sameSeries(agg.Histograms[i].Name, agg.Histograms[i].Unit, agg.Histograms[i].Labels, h.Name, h.Unit, h.Labels) {
				continue
			}
			if !sameBounds(agg.Histograms[i].Bounds, h.Bounds) || len(agg.Histograms[i].BucketCounts) != len(h.BucketCounts) {
				conflict = true
				break
			}
			for b := range agg.Histograms[i].BucketCounts {
				agg.Histograms[i].BucketCounts[b] += h.BucketCounts[b]
			}
			agg.Histograms[i].Count += h.Count
			agg.Histograms[i].Sum += h.Sum
			merged = true
			break
		}
		if !merged && !conflict {
			agg.Histograms = append(agg.Histograms, h)
		}
	}
	return agg
}

// sameSeries reports whether two deltas name the same series.
func sameSeries(nameA, unitA string, labelsA map[string]string, nameB, unitB string, labelsB map[string]string) bool {
	if nameA != nameB || unitA != unitB || len(labelsA) != len(labelsB) {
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

// telemetryJSON renders an aggregate for embedding in the assembled
// result envelope, or nil when no page carried telemetry.
func telemetryJSON(agg *collector.Telemetry) json.RawMessage {
	if agg == nil || (len(agg.Counters) == 0 && len(agg.Histograms) == 0) {
		return nil
	}
	raw, err := json.Marshal(agg)
	if err != nil {
		return nil
	}
	return raw
}
