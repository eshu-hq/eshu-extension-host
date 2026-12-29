// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package hosttelemetry

import (
	"context"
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
	rec, _ := collectForTest(t)
	mk := func(name string, count uint64) collector.HistogramDelta {
		return collector.HistogramDelta{Name: name, Bounds: []float64{1}, BucketCounts: []uint64{count, 0}, Count: count, Sum: 1}
	}
	delta := &collector.Telemetry{Histograms: []collector.HistogramDelta{
		mk("eshu_dp_budget_a", 600_000), mk("eshu_dp_budget_b", 600_000),
	}}
	if err := rec.ReplayTelemetry(context.Background(), delta); err != nil {
		t.Fatalf("budget replay: %v", err)
	}
	if rec.DroppedReplaySeries() != 1 {
		t.Errorf("dropped = %d, want the second histogram over the cumulative budget", rec.DroppedReplaySeries())
	}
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
