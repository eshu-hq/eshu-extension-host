// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package hosttelemetry

import (
	"context"
	"math"
	"testing"

	"github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestReplayTelemetryCountersAndHistograms(t *testing.T) {
	t.Parallel()
	rec, collect := collectForTest(t)
	delta := &collector.Telemetry{
		Counters: []collector.CounterDelta{
			{Name: "eshu_dp_example_requests_total", Unit: "1", Labels: map[string]string{"outcome": "ok"}, Value: 7},
		},
		Histograms: []collector.HistogramDelta{
			{
				Name: "eshu_dp_example_latency_seconds", Unit: "s",
				Labels: map[string]string{"outcome": "ok"},
				Bounds: []float64{0.1, 0.5, 1}, BucketCounts: []uint64{2, 3, 1, 1},
				Count: 7, Sum: 2.4,
			},
		},
	}
	if err := rec.ReplayTelemetry(context.Background(), delta); err != nil {
		t.Fatalf("ReplayTelemetry: %v", err)
	}
	// Replay is cumulative: the same delta again doubles the counter.
	if err := rec.ReplayTelemetry(context.Background(), delta); err != nil {
		t.Fatalf("ReplayTelemetry second: %v", err)
	}
	rm := collect()
	counter := findMetric(t, rm, "eshu_dp_example_requests_total")
	sum, ok := counter.Data.(metricdata.Sum[float64])
	if !ok || len(sum.DataPoints) != 1 || sum.DataPoints[0].Value != 14 {
		t.Fatalf("counter data = %#v, want one point at 14", counter.Data)
	}
	hist := findMetric(t, rm, "eshu_dp_example_latency_seconds")
	hdata, ok := hist.Data.(metricdata.Histogram[float64])
	if !ok || len(hdata.DataPoints) != 1 {
		t.Fatalf("histogram data = %#v, want one point", hist.Data)
	}
	dp := hdata.DataPoints[0]
	if dp.Count != 14 {
		t.Errorf("histogram count = %d, want 14 (bucket counts preserved)", dp.Count)
	}
	wantBuckets := []uint64{4, 6, 2, 2}
	if len(dp.BucketCounts) != len(wantBuckets) {
		t.Fatalf("bucket counts = %v, want %v", dp.BucketCounts, wantBuckets)
	}
	for i, want := range wantBuckets {
		if dp.BucketCounts[i] != want {
			t.Errorf("bucket[%d] = %d, want %d", i, dp.BucketCounts[i], want)
		}
	}
}

func TestReplayTelemetryRejectsInvalidDelta(t *testing.T) {
	t.Parallel()
	rec, _ := collectForTest(t)
	bad := &collector.Telemetry{
		Counters: []collector.CounterDelta{{Name: "Bad Name!", Value: 1}},
	}
	if err := rec.ReplayTelemetry(context.Background(), bad); err == nil {
		t.Fatal("ReplayTelemetry(invalid) = nil, want validation error")
	}
	if err := rec.ReplayTelemetry(context.Background(), nil); err != nil {
		t.Errorf("ReplayTelemetry(nil) = %v, want nil", err)
	}
}

func TestReplayTelemetryHistogramObservationCapAndNilMeter(t *testing.T) {
	t.Parallel()
	rec, _ := collectForTest(t)
	huge := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_huge", Bounds: []float64{1}, BucketCounts: []uint64{MaxReplayHistogramObservations + 1, 0},
		Count: MaxReplayHistogramObservations + 1, Sum: 1,
	}}}
	if err := rec.ReplayTelemetry(context.Background(), huge); err != nil {
		t.Fatalf("over-cap replay: %v", err)
	}
	if rec.DroppedReplaySeries() != 1 {
		t.Errorf("dropped = %d, want 1 over-cap histogram", rec.DroppedReplaySeries())
	}
	// Nil meter: recorder registers nothing and never errors.
	disabled, err := NewRecorder(nil)
	if err != nil {
		t.Fatalf("NewRecorder(nil): %v", err)
	}
	disabled.RecordStatus(context.Background(), StatusObservation{CollectorKind: "aws", FactCount: 1})
	disabled.RecordResult(context.Background(), ResultObservation{CollectorKind: "aws", RetryAfter: -1})
	if err := disabled.ReplayTelemetry(context.Background(), huge); err != nil {
		t.Errorf("disabled replay = %v, want nil", err)
	}
	rec.RecordResult(context.Background(), ResultObservation{CollectorKind: "aws", State: "retryable", RetryAfter: -5})
	rec.RecordStatus(context.Background(), StatusObservation{CollectorKind: "aws", State: "complete", StatusClass: "complete"})
	// No-label, no-unit, no-bounds series replay cleanly.
	plain := &collector.Telemetry{
		Counters:   []collector.CounterDelta{{Name: "eshu_dp_plain_total", Value: 1}},
		Histograms: []collector.HistogramDelta{{Name: "eshu_dp_plain_hist", Bounds: []float64{}, BucketCounts: []uint64{2}, Count: 2, Sum: 0}},
	}
	if err := rec.ReplayTelemetry(context.Background(), plain); err != nil {
		t.Fatalf("plain replay: %v", err)
	}
}

func TestReplayTelemetryReservedNamesAndBoundsChangeDrop(t *testing.T) {
	t.Parallel()
	rec, collect := collectForTest(t)
	// Seed the host parity counter through the host's own path, then try
	// to forge the same family through replay: it must be dropped, not
	// double-collected (which would 500 every later scrape).
	rec.RecordResult(context.Background(), ResultObservation{CollectorKind: "aws", State: "complete"})
	forged := &collector.Telemetry{Counters: []collector.CounterDelta{
		{Name: "eshu_dp_component_extension_results_total", Labels: map[string]string{"collector_kind": "aws", "state": "complete", "failure_class": "none"}, Value: 99},
		{Name: "extension_host_claims_enabled", Value: 1},
		{Name: "go_goroutines", Value: 1},
	}}
	if err := rec.ReplayTelemetry(context.Background(), forged); err != nil {
		t.Fatalf("reserved replay: %v", err)
	}
	if rec.DroppedReplaySeries() != 3 {
		t.Errorf("dropped = %d, want 3 reserved series", rec.DroppedReplaySeries())
	}
	rm := collect()
	m := findMetric(t, rm, "eshu_dp_component_extension_results_total")
	sum, ok := m.Data.(metricdata.Sum[int64])
	if !ok || len(sum.DataPoints) != 1 || sum.DataPoints[0].Value != 1 {
		t.Fatalf("host counter = %#v, want the single host-recorded point at 1", m.Data)
	}

	// Bounds change across claims: second delta drops whole.
	first := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_bounds_hist", Bounds: []float64{1, 10}, BucketCounts: []uint64{1, 0, 0}, Count: 1, Sum: 1,
	}}}
	second := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_bounds_hist", Bounds: []float64{100, 1000}, BucketCounts: []uint64{1, 0, 0}, Count: 1, Sum: 100,
	}}}
	if err := rec.ReplayTelemetry(context.Background(), first); err != nil {
		t.Fatalf("first bounds replay: %v", err)
	}
	before := rec.DroppedReplaySeries()
	if err := rec.ReplayTelemetry(context.Background(), second); err != nil {
		t.Fatalf("second bounds replay: %v", err)
	}
	if rec.DroppedReplaySeries() != before+1 {
		t.Errorf("bounds-change delta not dropped (dropped %d -> %d)", before, rec.DroppedReplaySeries())
	}
}

func TestReplayTelemetryCumulativeObservationBudget(t *testing.T) {
	t.Parallel()
	t.Run("cumulative_valid_deltas", func(t *testing.T) {
		t.Parallel()
		rec, collect := collectForTest(t)
		delta := &collector.Telemetry{Histograms: []collector.HistogramDelta{
			{Name: "eshu_dp_budget_a", Bounds: []float64{1}, BucketCounts: []uint64{300_000, 300_000}, Count: 600_000, Sum: 1},
			{Name: "eshu_dp_budget_zero", Bounds: []float64{1}, BucketCounts: []uint64{0, 0}, Count: 0, Sum: 0},
			{Name: "eshu_dp_budget_b", Bounds: []float64{1}, BucketCounts: []uint64{300_000, 300_000}, Count: 600_000, Sum: 1},
		}}
		if err := rec.ReplayTelemetry(context.Background(), delta); err != nil {
			t.Fatalf("budget replay: %v", err)
		}
		if rec.DroppedReplaySeries() != 1 {
			t.Errorf("dropped = %d, want 1 over the cumulative budget", rec.DroppedReplaySeries())
		}
		if got := dropReasonTotal(t, collect(), "observation_budget"); got != 1 {
			t.Errorf("observation_budget drops = %d, want 1", got)
		}
	})
	t.Run("bucket_counts_exceed_budget_despite_small_count", func(t *testing.T) {
		t.Parallel()
		rec, collect := collectForTest(t)
		ctx := context.Background()
		budget := uint64(10)
		// Normal histogram deducts actual BucketCounts sum (4 + 3 = 7), leaving 3.
		rec.replayHistogramDelta(ctx, collector.HistogramDelta{
			Name: "eshu_dp_budget_ok", Bounds: []float64{1}, BucketCounts: []uint64{4, 3}, Count: 7, Sum: 1,
		}, &budget)
		if budget != 3 {
			t.Fatalf("remaining budget = %d, want 3", budget)
		}
		// Zero-count histogram passes cleanly without consuming budget.
		rec.replayHistogramDelta(ctx, collector.HistogramDelta{
			Name: "eshu_dp_budget_empty", Bounds: []float64{1}, BucketCounts: []uint64{0, 0}, Count: 0, Sum: 0,
		}, &budget)
		if budget != 3 {
			t.Fatalf("remaining budget after zero histogram = %d, want 3", budget)
		}
		// Count (1) fits in remaining budget (3), but BucketCounts sum (4) exceeds it.
		rec.replayHistogramDelta(ctx, collector.HistogramDelta{
			Name: "eshu_dp_budget_mutant", Bounds: []float64{1}, BucketCounts: []uint64{2, 2}, Count: 1, Sum: 1,
		}, &budget)
		// Overflowing BucketCounts sum saturates to math.MaxUint64 and drops instead of wrapping.
		rec.replayHistogramDelta(ctx, collector.HistogramDelta{
			Name: "eshu_dp_budget_overflow", Bounds: []float64{1}, BucketCounts: []uint64{math.MaxUint64, 1}, Count: 1, Sum: 1,
		}, &budget)
		if budget != 3 {
			t.Fatalf("remaining budget after drops = %d, want 3", budget)
		}
		if got := rec.DroppedReplaySeries(); got != 2 {
			t.Fatalf("dropped = %d, want 2", got)
		}
		if got := replaySeriesLen(rec); got != 2 {
			t.Fatalf("series len = %d, want 2 admitted", got)
		}
		if got := dropReasonTotal(t, collect(), "observation_budget"); got != 2 {
			t.Fatalf("observation_budget drops = %d, want 2", got)
		}
	})
	t.Run("saturating_bucket_count_sum", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			counts []uint64
			want   uint64
		}{
			{name: "nil", counts: nil, want: 0},
			{name: "empty", counts: []uint64{}, want: 0},
			{name: "zeros", counts: []uint64{0, 0}, want: 0},
			{name: "normal", counts: []uint64{10, 20, 30}, want: 60},
			{name: "exact_max", counts: []uint64{math.MaxUint64, 0}, want: math.MaxUint64},
			{name: "overflow_by_one", counts: []uint64{math.MaxUint64, 1}, want: math.MaxUint64},
			{name: "overflow_partial", counts: []uint64{math.MaxUint64 - 5, 10}, want: math.MaxUint64},
			{name: "overflow_halves", counts: []uint64{math.MaxUint64/2 + 1, math.MaxUint64/2 + 1}, want: math.MaxUint64},
		}
		for _, tc := range cases {
			if got := saturatingBucketCountSum(tc.counts); got != tc.want {
				t.Errorf("%s: saturatingBucketCountSum(%v) = %d, want %d", tc.name, tc.counts, got, tc.want)
			}
		}
	})
}

func TestReplayTelemetrySeriesCapDrops(t *testing.T) {
	t.Parallel()
	rec, _ := collectForTest(t)
	// Fill the distinct-series cap with unique label values, 32 at a time
	// (one delta caps at 256 series by SDK validation).
	fill := func(prefix string, n int) {
		delta := &collector.Telemetry{}
		for i := 0; i < n; i++ {
			delta.Counters = append(delta.Counters, collector.CounterDelta{
				Name:   "eshu_dp_cap_total",
				Labels: map[string]string{"slot": prefix + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26))},
				Value:  1,
			})
		}
		if err := rec.ReplayTelemetry(context.Background(), delta); err != nil {
			t.Fatalf("fill replay: %v", err)
		}
	}
	for round := 0; round < 5; round++ {
		fill(string(rune('a'+round)), 256)
	}
	if rec.DroppedReplaySeries() == 0 {
		t.Fatal("DroppedReplaySeries = 0 after exceeding the series cap, want > 0")
	}
}
