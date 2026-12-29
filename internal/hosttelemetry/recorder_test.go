// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package hosttelemetry

import (
	"context"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// collectForTest builds a recorder over a manual reader and returns a
// snapshot helper so each test can assert on emitted metricdata.
func collectForTest(t *testing.T) (*Recorder, func() metricdata.ResourceMetrics) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	rec, err := NewRecorder(mp.Meter("test"))
	if err != nil {
		t.Fatalf("NewRecorder: %v", err)
	}
	return rec, func() metricdata.ResourceMetrics {
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		return rm
	}
}

// findMetric returns the named metric from a snapshot, failing when absent.
func findMetric(t *testing.T, rm metricdata.ResourceMetrics, name string) metricdata.Metrics {
	t.Helper()
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				return m
			}
		}
	}
	t.Fatalf("metric %q not found in snapshot", name)
	return metricdata.Metrics{}
}

func TestRecorderRecordsComponentExtensionStatusAndResult(t *testing.T) {
	t.Parallel()
	rec, collect := collectForTest(t)
	ctx := context.Background()
	rec.RecordStatus(ctx, StatusObservation{
		CollectorKind: "aws", State: "partial", StatusClass: "warning",
		FailureClass: "rate_limited", FactCount: 12, WarningCount: 3, SourceLatencyMS: 250,
	})
	rec.RecordResult(ctx, ResultObservation{
		CollectorKind: "aws", State: "partial", FailureClass: "rate_limited",
		RetryAfter: 90 * time.Second,
	})
	rm := collect()
	if m := findMetric(t, rm, "eshu_dp_component_extension_results_total"); m.Name == "" {
		t.Fatal("results metric missing")
	}
	findMetric(t, rm, "eshu_dp_component_extension_status_records_total")
	findMetric(t, rm, "eshu_dp_component_extension_reported_facts_total")
	findMetric(t, rm, "eshu_dp_component_extension_reported_warnings_total")
	findMetric(t, rm, "eshu_dp_component_extension_source_latency_seconds")
	findMetric(t, rm, "eshu_dp_component_extension_retry_after_seconds")
}

func TestRecorderFoldsUnboundedLabels(t *testing.T) {
	t.Parallel()
	if got := FoldState("bogus-state"); got != "unknown" {
		t.Errorf("FoldState(bogus) = %q, want unknown", got)
	}
	if got := FoldState("complete"); got != "complete" {
		t.Errorf("FoldState(complete) = %q, want complete", got)
	}
	if got := FoldStatusClass("nope"); got != "unknown" {
		t.Errorf("FoldStatusClass(nope) = %q, want unknown", got)
	}
	if got := FoldCollectorKind(""); got != "unknown" {
		t.Errorf("FoldCollectorKind(empty) = %q, want unknown", got)
	}
	if got := FoldCollectorKind("https://evil.example/x"); got != "unknown" {
		t.Errorf("FoldCollectorKind(url) = %q, want unknown", got)
	}
	rec, _ := collectForTest(t)
	if got := rec.FoldFailureClass(""); got != "none" {
		t.Errorf("FoldFailureClass(empty) = %q, want none", got)
	}
	if got := rec.FoldFailureClass("NOT A CLASS!!"); got != "other" {
		t.Errorf("FoldFailureClass(bad) = %q, want other", got)
	}
	if got := rec.FoldFailureClass("rate_limited"); got != "rate_limited" {
		t.Errorf("FoldFailureClass(valid) = %q, want itself", got)
	}
}

func TestRecorderFailureClassCapFoldsToOther(t *testing.T) {
	t.Parallel()
	rec, _ := collectForTest(t)
	for i := 0; i < 64; i++ {
		rec.FoldFailureClass("class_" + string(rune('a'+i%26)) + "_" + time.Duration(i).String())
	}
	// Admit exactly the cap with unique valid classes, then one more.
	rec2, _ := collectForTest(t)
	for i := 0; i < 64; i++ {
		got := rec2.FoldFailureClass("fc" + string(rune('a'+i/26)) + string(rune('a'+i%26)))
		if got == "other" {
			t.Fatalf("class %d folded to other before cap", i)
		}
	}
	if got := rec2.FoldFailureClass("one_too_many"); got != "other" {
		t.Errorf("past-cap class = %q, want other", got)
	}
	_ = rec
}

func TestRecorderNilSafe(t *testing.T) {
	t.Parallel()
	var rec *Recorder
	rec.RecordStatus(context.Background(), StatusObservation{CollectorKind: "aws"})
	rec.RecordResult(context.Background(), ResultObservation{CollectorKind: "aws"})
	if err := rec.ReplayTelemetry(context.Background(), &collector.Telemetry{}); err != nil {
		t.Errorf("nil recorder replay = %v, want nil", err)
	}
	if got := rec.DroppedReplaySeries(); got != 0 {
		t.Errorf("nil recorder dropped = %d, want 0", got)
	}
}
