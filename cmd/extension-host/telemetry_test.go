// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/hosttelemetry"
	"github.com/eshu-hq/eshu-extension-host/internal/worker"
	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type failingMetricsCollector struct {
	err error
}

func (c failingMetricsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- prometheus.NewDesc("extension_host_test_failing_collector", "always fails gather", nil, nil)
}

func (c failingMetricsCollector) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.NewInvalidMetric(
		prometheus.NewDesc("extension_host_test_failing_collector", "always fails gather", nil, nil),
		c.err,
	)
}

func hasMetricLine(body, prefix string, mustContain ...string) bool {
	return hasMetricLineWithValue(body, prefix, "", mustContain...)
}

func hasMetricLineWithValue(body, prefix, wantValue string, mustContain ...string) bool {
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		if wantValue != "" && !strings.HasSuffix(line, "} "+wantValue) {
			continue
		}
		matched := true
		for _, sub := range mustContain {
			if !strings.Contains(line, sub) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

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
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200", rec.Code)
	}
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
		"eshu_dp_gomemlimit_bytes{",
		"eshu_dp_metrics_gather_errors_total{",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q\nbody:\n%s", want, body)
		}
	}
	if !strings.Contains(body, `extension_host_build_info{version="test-version"} 1`) {
		t.Errorf("/metrics build info sample drifted:\n%s", body)
	}
	if !hasMetricLine(body, "eshu_dp_gomemlimit_bytes{", `service_name="extension-host"`, `service_namespace="eshu"`) {
		t.Errorf("/metrics lacks eshu_dp_gomemlimit_bytes with service labels:\n%s", body)
	}
	if !hasMetricLineWithValue(body, "eshu_dp_metrics_gather_errors_total{", "0", `service_name="extension-host"`, `service_namespace="eshu"`) {
		t.Errorf("/metrics lacks zero-initialized eshu_dp_metrics_gather_errors_total:\n%s", body)
	}
}

func TestBootstrapTelemetryIsolatesGatherErrors(t *testing.T) {
	var logBuf lockedBuffer
	telem, err := bootstrapTelemetry(context.Background(), &logBuf, "test-version", false, time.Now())
	if err != nil {
		t.Fatalf("bootstrapTelemetry: %v", err)
	}
	defer telem.shutdown(context.Background())

	telem.recorder.RecordResult(context.Background(), hosttelemetry.ResultObservation{
		CollectorKind: "aws", State: "complete",
	})
	if err := telem.runtime.Registry.Register(failingMetricsCollector{
		err: errors.New("synthetic gather failure"),
	}); err != nil {
		t.Fatalf("Register failing collector: %v", err)
	}

	rec := httptest.NewRecorder()
	telem.metricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200 under ContinueOnError\nbody:\n%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`extension_host_build_info{version="test-version"} 1`,
		"extension_host_claims_enabled 0",
		"eshu_dp_component_extension_results",
		"eshu_dp_gomemlimit_bytes{",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics dropped healthy family %q on gather error\nbody:\n%s", want, body)
		}
	}

	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logBuf.String())), &entry); err != nil {
		t.Fatalf("unmarshal gather error log: %v\nraw: %q", err, logBuf.String())
	}
	if entry["event_name"] != "telemetry.metrics.gather_failed" {
		t.Errorf("log event_name = %v, want telemetry.metrics.gather_failed", entry["event_name"])
	}
	if entry["error_count"] != float64(1) {
		t.Errorf("log error_count = %v, want 1", entry["error_count"])
	}
	if errText, _ := entry["error"].(string); !strings.Contains(errText, "synthetic gather failure") {
		t.Errorf("log error = %q, want synthetic gather failure", errText)
	}

	rec2 := httptest.NewRecorder()
	telem.metricsHandler().ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("second /metrics status = %d, want 200", rec2.Code)
	}
	if !hasMetricLineWithValue(rec2.Body.String(), "eshu_dp_metrics_gather_errors_total{", "1", `service_name="extension-host"`, `service_namespace="eshu"`) {
		t.Errorf("second /metrics scrape missing incremented gather error counter:\n%s", rec2.Body.String())
	}
}

func TestBootstrapTelemetryStripsReservedResourceLabels(t *testing.T) {
	telem, err := bootstrapTelemetry(context.Background(), io.Discard, "test-version", false, time.Now())
	if err != nil {
		t.Fatalf("bootstrapTelemetry: %v", err)
	}
	defer telem.shutdown(context.Background())

	meter := telem.runtime.Meter("extension-host/collision-test")
	counter, err := meter.Int64Counter("extension_host_collision_probe_total")
	if err != nil {
		t.Fatalf("Int64Counter: %v", err)
	}
	hist, err := meter.Float64Histogram(
		"extension_host_collision_probe_seconds",
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.1, 1),
	)
	if err != nil {
		t.Fatalf("Float64Histogram: %v", err)
	}

	ctx := context.Background()
	for _, key := range []string{"service.name", "service_name", "service.namespace", "service_namespace", "service-name"} {
		counter.Add(ctx, 1, metric.WithAttributes(
			attribute.String("op", "probe"),
			attribute.String(key, "caller-override"),
		))
		hist.Record(ctx, 0.2, metric.WithAttributes(
			attribute.String("op", "probe"),
			attribute.String(key, "caller-override"),
		))
	}

	rec := httptest.NewRecorder()
	telem.metricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200\nbody:\n%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !hasMetricLineWithValue(body, "extension_host_collision_probe_total{", "5", `op="probe"`, `service_name="extension-host"`, `service_namespace="eshu"`) {
		t.Errorf("/metrics missing collapsed counter series:\n%s", body)
	}
	if strings.Contains(body, "caller-override") {
		t.Errorf("/metrics leaked shadowed resource attribute:\n%s", body)
	}
	if !hasMetricLineWithValue(body, "extension_host_collision_probe_seconds_bucket{", "0", `op="probe"`, `le="0.1"`) {
		t.Errorf("/metrics missing explicit histogram bucket le=\"0.1\" with count 0:\n%s", body)
	}
	if !hasMetricLineWithValue(body, "extension_host_collision_probe_seconds_bucket{", "5", `op="probe"`, `le="1"`) {
		t.Errorf("/metrics missing explicit histogram bucket le=\"1\" with count 5:\n%s", body)
	}
	if !hasMetricLineWithValue(body, "extension_host_collision_probe_seconds_count{", "5", `op="probe"`, `service_name="extension-host"`, `service_namespace="eshu"`) {
		t.Errorf("/metrics missing collapsed histogram count = 5:\n%s", body)
	}
	if !hasMetricLineWithValue(body, "eshu_dp_metrics_gather_errors_total{", "0", `service_name="extension-host"`, `service_namespace="eshu"`) {
		t.Errorf("/metrics recorded gather error during collision view test:\n%s", body)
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
	forged := &collector.Telemetry{
		Counters: []collector.CounterDelta{
			{Name: "eshu_dp_component_extension_results_total", Labels: map[string]string{"collector_kind": "aws", "state": "complete", "failure_class": "none"}, Value: 99},
			{Name: "eshu_dp_metrics_gather_errors_total", Value: 7},
			{Name: "eshu.dp.metrics.gather.errors", Value: 3},
		},
		Histograms: []collector.HistogramDelta{{
			Name: "eshu_dp_gomemlimit_bytes", Unit: "By",
			Bounds: []float64{1}, BucketCounts: []uint64{1, 0}, Count: 1, Sum: 1,
		}},
	}
	if err := telem.recorder.ReplayTelemetry(context.Background(), forged); err != nil {
		t.Fatalf("ReplayTelemetry: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	telem.metricsHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics after forged replay = %d, want 200 (duplicate collection would 500 forever)", rec.Code)
	}
	if telem.recorder.DroppedReplaySeries() != 4 {
		t.Errorf("dropped = %d, want 4 forged reserved series", telem.recorder.DroppedReplaySeries())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "eshu_dp_component_extension_telemetry_replay_drops") ||
		!strings.Contains(body, `reason="reserved_name"`) {
		t.Errorf("/metrics lacks observable replay drop counter with reason label:\n%s", body)
	}
	if !hasMetricLineWithValue(body, "eshu_dp_metrics_gather_errors_total{", "0", `service_name="extension-host"`, `service_namespace="eshu"`) {
		t.Errorf("/metrics gather errors counter was forged or triggered gather failure:\n%s", body)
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
