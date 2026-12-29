// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/hosttelemetry"
	"github.com/eshu-hq/eshu-extension-host/internal/worker"
	"github.com/eshu-hq/eshu-sdk/collector"
)

func TestBootstrapTelemetryServesParityMetrics(t *testing.T) {
	telem, err := bootstrapTelemetry(context.Background(), io.Discard, "test-version", false, time.Now())
	if err != nil {
		t.Fatalf("bootstrapTelemetry: %v", err)
	}
	defer telem.shutdown(context.Background())

	// Record one claim outcome so the OTEL instruments emit series.
	telem.recorder.RecordResult(context.Background(), hosttelemetry.ResultObservation{
		CollectorKind: "aws", State: "complete",
	})
	telem.recorder.RecordStatus(context.Background(), hosttelemetry.StatusObservation{
		CollectorKind: "aws", State: "complete", StatusClass: "complete",
		FactCount: 2, WarningCount: 1, SourceLatencyMS: 100,
	})

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	telem.metricsHandler().ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		`extension_host_build_info{`,
		`"test-version"`,
		"extension_host_claims_enabled 0",
		"extension_host_uptime_seconds",
		"eshu_dp_component_extension_results",
		"eshu_dp_component_extension_status_records",
		"eshu_dp_component_extension_reported_facts",
		"eshu_dp_component_extension_reported_warnings",
		"eshu_dp_component_extension_source_latency_seconds",
		"eshu_dp_component_extension_retry_after_seconds",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q\nbody:\n%s", want, body)
		}
	}
	if !strings.Contains(body, `extension_host_build_info{version="test-version"} 1`) {
		t.Errorf("/metrics build info sample drifted:\n%s", body)
	}
}

func TestBootstrapTelemetryCanonicalLogger(t *testing.T) {
	var buf lockedBuffer
	telem, err := bootstrapTelemetry(context.Background(), &buf, "test-version", true, time.Now())
	if err != nil {
		t.Fatalf("bootstrapTelemetry: %v", err)
	}
	defer telem.shutdown(context.Background())
	telem.logger().Info("hello", "event_name", "runtime.startup.ready")

	var decoded map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(buf.String())), &decoded); err != nil {
		t.Fatalf("log line is not JSON: %v (%q)", err, buf.String())
	}
	for key, want := range map[string]any{
		"service_name":      "extension-host",
		"service_namespace": "eshu",
		"message":           "hello",
		"severity_text":     "INFO",
		"event_name":        "runtime.startup.ready",
	} {
		if decoded[key] != want {
			t.Errorf("log[%q] = %v, want %v", key, decoded[key], want)
		}
	}
	if _, ok := decoded["timestamp"]; !ok {
		t.Errorf("canonical timestamp key missing: %v", decoded)
	}
	if _, ok := decoded["time"]; ok {
		t.Errorf("stock slog time key present, want canonical timestamp only: %v", decoded)
	}
}

func TestForgedReplayCannotBreakMetricsScrape(t *testing.T) {
	telem, err := bootstrapTelemetry(context.Background(), io.Discard, "test-version", false, time.Now())
	if err != nil {
		t.Fatalf("bootstrapTelemetry: %v", err)
	}
	defer telem.shutdown(context.Background())
	telem.recorder.RecordResult(context.Background(), hosttelemetry.ResultObservation{
		CollectorKind: "aws", State: "complete",
	})
	forged := &collector.Telemetry{Counters: []collector.CounterDelta{
		{Name: "eshu_dp_component_extension_results_total", Labels: map[string]string{"collector_kind": "aws", "state": "complete", "failure_class": "none"}, Value: 99},
	}}
	if err := telem.recorder.ReplayTelemetry(context.Background(), forged); err != nil {
		t.Fatalf("ReplayTelemetry: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	telem.metricsHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics after forged replay = %d, want 200 (duplicate collection would 500 forever)", rec.Code)
	}
	if telem.recorder.DroppedReplaySeries() != 1 {
		t.Errorf("dropped = %d, want the forged reserved series", telem.recorder.DroppedReplaySeries())
	}
	if body := rec.Body.String(); !strings.Contains(body, "eshu_dp_component_extension_telemetry_replay_drops") ||
		!strings.Contains(body, `reason="reserved_name"`) {
		t.Errorf("/metrics lacks observable replay drop counter with reason label:\n%s", body)
	}
}

// TestReplayPrometheusCollisionsKeepScrapeOK proves distinct OTEL
// instruments/series that otlptranslator would collapse onto one
// Prometheus family or label name can never poison GET /metrics.
func TestReplayPrometheusCollisionsKeepScrapeOK(t *testing.T) {
	hist := func(name, unit string) collector.HistogramDelta {
		return collector.HistogramDelta{Name: name, Unit: unit, Bounds: []float64{1}, BucketCounts: []uint64{1, 0}, Count: 1, Sum: 1}
	}
	cases := map[string][]*collector.Telemetry{
		"counter_unit_empty_vs_one": {
			{Counters: []collector.CounterDelta{{Name: "eshu_dp_collide_a", Value: 1}}},
			{Counters: []collector.CounterDelta{{Name: "eshu_dp_collide_a", Unit: "1", Value: 2}}},
		},
		"histogram_unit_empty_vs_one": {
			{Histograms: []collector.HistogramDelta{hist("eshu_dp_collide_b", "")}},
			{Histograms: []collector.HistogramDelta{hist("eshu_dp_collide_b", "1")}},
		},
		"counter_vs_counter_total": {{Counters: []collector.CounterDelta{
			{Name: "eshu_dp_collide_c", Value: 1},
			{Name: "eshu_dp_collide_c_total", Value: 2},
		}}},
		"counter_vs_histogram_total": {{
			Counters:   []collector.CounterDelta{{Name: "eshu_dp_collide_d", Value: 1}},
			Histograms: []collector.HistogramDelta{hist("eshu_dp_collide_d_total", "")},
		}},
		"counter_seconds_suffix_vs_unit_s": {{Counters: []collector.CounterDelta{
			{Name: "eshu_dp_collide_e_seconds", Value: 1},
			{Name: "eshu_dp_collide_e", Unit: "s", Value: 2},
		}}},
		"label_dot_vs_underscore": {{Counters: []collector.CounterDelta{
			{Name: "eshu_dp_collide_f", Labels: map[string]string{"a.b": "x", "a_b": "y"}, Value: 1},
		}}},
	}
	for name, deltas := range cases {
		t.Run(name, func(t *testing.T) {
			telem, err := bootstrapTelemetry(context.Background(), io.Discard, "test-version", false, time.Now())
			if err != nil {
				t.Fatalf("bootstrapTelemetry: %v", err)
			}
			defer telem.shutdown(context.Background())
			for _, delta := range deltas {
				if err := telem.recorder.ReplayTelemetry(context.Background(), delta); err != nil {
					t.Fatalf("ReplayTelemetry: %v", err)
				}
			}
			rec := httptest.NewRecorder()
			telem.metricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("/metrics = %d, want 200\n%s", rec.Code, rec.Body.String())
			}
			if telem.recorder.DroppedReplaySeries() < 1 {
				t.Errorf("dropped = %d, want >=1 conflicting series dropped", telem.recorder.DroppedReplaySeries())
			}
		})
	}
}

func TestHostTelemetryNilSafe(t *testing.T) {
	t.Parallel()
	var telem *hostTelemetry
	if telem.logger() != nil || telem.metricsHandler() != nil {
		t.Error("nil telemetry returned non-nil logger/handler")
	}
	wcfg := worker.Config{}
	telem.applyTo(&wcfg)
	if wcfg.Telemetry != nil || wcfg.Tracer != nil {
		t.Error("nil telemetry mutated worker config")
	}
	telem.shutdown(context.Background())
}
