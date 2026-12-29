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
