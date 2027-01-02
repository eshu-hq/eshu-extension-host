// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package hosttelemetry

import (
	"context"
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func replaySeriesLen(rec *Recorder) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.replaySeries)
}

func dropReasonTotal(t *testing.T, rm metricdata.ResourceMetrics, reason string) int64 {
	t.Helper()
	m := findMetric(t, rm, "eshu_dp_component_extension_telemetry_replay_drops_total")
	sum, ok := m.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("drop metric data = %#v, want int64 sum", m.Data)
	}
	var total int64
	for _, dp := range sum.DataPoints {
		if v, found := dp.Attributes.Value("reason"); found && v.AsString() == reason {
			total += dp.Value
		}
	}
	return total
}

func TestReplayReservedDotNormalizedNamesDrop(t *testing.T) {
	t.Parallel()
	rec, collect := collectForTest(t)
	delta := &collector.Telemetry{
		Counters: []collector.CounterDelta{
			{Name: "eshu.dp.component.extension.results.total", Value: 1},
			{Name: "extension.host.claims.enabled", Value: 1},
			{Name: "eshu.dp.component.extension.telemetry.replay.drops.total", Value: 1},
			{Name: "eshu_dp_component_extension_telemetry_replay_drops_total", Value: 1},
			{Name: "eshu_dp_metrics_gather_errors_total", Value: 5},
			{Name: "eshu.dp.metrics.gather.errors", Value: 5},
			{Name: "eshu_dp_gomemlimit_bytes", Value: 1},
			{Name: "eshu.dp.gomemlimit", Unit: "By", Value: 1},
		},
		Histograms: []collector.HistogramDelta{{
			Name: "eshu_dp_gomemlimit_bytes", Unit: "By",
			Bounds: []float64{1}, BucketCounts: []uint64{1, 0}, Count: 1, Sum: 1,
		}},
	}
	if err := rec.ReplayTelemetry(context.Background(), delta); err != nil {
		t.Fatalf("ReplayTelemetry: %v", err)
	}
	if got := rec.DroppedReplaySeries(); got != 9 {
		t.Fatalf("dropped = %d, want 9 dot-normalized reserved", got)
	}
	if got := replaySeriesLen(rec); got != 0 {
		t.Fatalf("replaySeries len = %d, want 0 (no slot leakage)", got)
	}
	if got := dropReasonTotal(t, collect(), "reserved_name"); got != 9 {
		t.Fatalf("reserved_name drop metric = %d, want 9", got)
	}
}

func TestReplayCrossKindNormalizedNameConflict(t *testing.T) {
	t.Parallel()
	rec, collect := collectForTest(t)
	counter := &collector.Telemetry{Counters: []collector.CounterDelta{
		{Name: "eshu_dp_cross_total", Unit: "1", Labels: map[string]string{"outcome": "ok"}, Value: 1},
	}}
	if err := rec.ReplayTelemetry(context.Background(), counter); err != nil {
		t.Fatalf("counter replay: %v", err)
	}
	before := replaySeriesLen(rec)
	// Same normalized name, different unit and dot spelling: was (name,unit) keyed.
	hist := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu.dp.cross.total", Unit: "s", Labels: map[string]string{"outcome": "ok"},
		Bounds: []float64{1}, BucketCounts: []uint64{1, 0}, Count: 1, Sum: 1,
	}}}
	if err := rec.ReplayTelemetry(context.Background(), hist); err != nil {
		t.Fatalf("hist replay: %v", err)
	}
	if got := replaySeriesLen(rec); got != before {
		t.Fatalf("replaySeries len = %d, want %d (kind conflict must not consume slot)", got, before)
	}
	if got := dropReasonTotal(t, collect(), "kind_conflict"); got != 1 {
		t.Fatalf("kind_conflict drops = %d, want 1", got)
	}
	// Reverse direction on a fresh name.
	h2 := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_cross2", Unit: "s", Bounds: []float64{1}, BucketCounts: []uint64{1, 0}, Count: 1, Sum: 1,
	}}}
	if err := rec.ReplayTelemetry(context.Background(), h2); err != nil {
		t.Fatalf("h2: %v", err)
	}
	before = replaySeriesLen(rec)
	c2 := &collector.Telemetry{Counters: []collector.CounterDelta{{Name: "eshu.dp.cross2", Unit: "1", Value: 1}}}
	if err := rec.ReplayTelemetry(context.Background(), c2); err != nil {
		t.Fatalf("c2: %v", err)
	}
	if got := replaySeriesLen(rec); got != before {
		t.Fatalf("reverse conflict consumed slot: %d != %d", got, before)
	}
}

func TestReplayLabelKeyAndValueShapeFiltering(t *testing.T) {
	t.Parallel()
	badKeys := []string{
		"scope_id", "work_item_id", "claim_id", "instance_id", "tenant_id",
		"workspace_id", "account_id", "repository_id", "principal_id",
		"url", "uri", "endpoint", "host", "email", "user", "ip", "path",
		"commit_sha", "arn", "namespace", "project_id", "trace_id", "span_id",
		"cookie", "session", "private_key", "jwt", "oauth", "le",
		"service_name", "service_namespace", "otel_scope_name", "api_token",
		"customer_identifier", "repo_url", "target_host",
	}
	for _, k := range badKeys {
		if !replayLabelKeyRejected(k) {
			t.Errorf("label key %q not rejected", k)
		}
	}
	for _, k := range []string{"outcome", "collector_kind", "state", "failure_class", "slot", "status_class"} {
		if replayLabelKeyRejected(k) {
			t.Errorf("label key %q wrongly rejected", k)
		}
	}
	badValues := []string{
		"https://example.com/x", "user@example.com", "10.0.0.7", "api.example.com",
		"arn:aws:s3:::bucket", "/etc/passwd", "a/b", `a\b`,
		"550e8400-e29b-41d4-a716-446655440000", "has space", "bad\nvalue", "bad\tvalue",
	}
	for _, v := range badValues {
		if !replayLabelValueRejected(v) {
			t.Errorf("label value %q not rejected", v)
		}
	}
	for _, v := range []string{"ok", "aws", "complete", "rate_limited", "v1"} {
		if replayLabelValueRejected(v) {
			t.Errorf("label value %q wrongly rejected", v)
		}
	}
	// Integration: bad key/value series drop whole without consuming slots.
	rec, collect := collectForTest(t)
	delta := &collector.Telemetry{Counters: []collector.CounterDelta{
		{Name: "eshu_dp_labelkey_total", Labels: map[string]string{"scope_id": "abc"}, Value: 1},
		{Name: "eshu_dp_labelval_total", Labels: map[string]string{"outcome": "https://example.com/x"}, Value: 1},
		{Name: "eshu_dp_labelok_total", Labels: map[string]string{"outcome": "ok"}, Value: 1},
	}}
	if err := rec.ReplayTelemetry(context.Background(), delta); err != nil {
		t.Fatalf("ReplayTelemetry: %v", err)
	}
	if got := rec.DroppedReplaySeries(); got != 2 {
		t.Fatalf("dropped = %d, want 2 label-filtered", got)
	}
	if got := replaySeriesLen(rec); got != 1 {
		t.Fatalf("series len = %d, want 1 admitted", got)
	}
	if got := dropReasonTotal(t, collect(), "invalid_label"); got != 2 {
		t.Fatalf("invalid_label drops = %d, want 2", got)
	}
}

func TestReplayHistogramInvalidValuesDrop(t *testing.T) {
	t.Parallel()
	cases := []collector.HistogramDelta{
		{Name: "eshu_dp_neg_sum", Bounds: []float64{1}, BucketCounts: []uint64{1, 0}, Count: 1, Sum: -1},
		{Name: "eshu_dp_neg_bounds", Bounds: []float64{-1, 1}, BucketCounts: []uint64{1, 0, 0}, Count: 1, Sum: 0},
		{Name: "eshu_dp_max_overflow", Bounds: []float64{math.MaxFloat64}, BucketCounts: []uint64{0, 1}, Count: 1, Sum: math.MaxFloat64},
	}
	rec, collect := collectForTest(t)
	for _, h := range cases {
		if err := rec.ReplayTelemetry(context.Background(), &collector.Telemetry{Histograms: []collector.HistogramDelta{h}}); err != nil {
			t.Fatalf("%s: %v", h.Name, err)
		}
	}
	if got := rec.DroppedReplaySeries(); got != 3 {
		t.Fatalf("dropped = %d, want 3 invalid histograms", got)
	}
	if got := replaySeriesLen(rec); got != 0 {
		t.Fatalf("series len = %d, want 0", got)
	}
	if got := dropReasonTotal(t, collect(), "invalid_value"); got != 3 {
		t.Fatalf("invalid_value drops = %d, want 3", got)
	}
}

func TestReplayBoundsMismatchPreservesSeriesBudget(t *testing.T) {
	t.Parallel()
	rec, collect := collectForTest(t)
	first := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_budget_bounds", Labels: map[string]string{"outcome": "a"},
		Bounds: []float64{1, 10}, BucketCounts: []uint64{1, 0, 0}, Count: 1, Sum: 1,
	}}}
	if err := rec.ReplayTelemetry(context.Background(), first); err != nil {
		t.Fatalf("first: %v", err)
	}
	before := replaySeriesLen(rec)
	second := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_budget_bounds", Labels: map[string]string{"outcome": "b"},
		Bounds: []float64{5, 50}, BucketCounts: []uint64{1, 0, 0}, Count: 1, Sum: 5,
	}}}
	if err := rec.ReplayTelemetry(context.Background(), second); err != nil {
		t.Fatalf("second: %v", err)
	}
	if got := replaySeriesLen(rec); got != before {
		t.Fatalf("bounds mismatch consumed slot: %d != %d", got, before)
	}
	if got := dropReasonTotal(t, collect(), "bounds_mismatch"); got != 1 {
		t.Fatalf("bounds_mismatch drops = %d, want 1", got)
	}
}

func TestRecorderConcurrentUseAndRejectedPreserveBudget(t *testing.T) {
	t.Parallel()
	rec, _ := collectForTest(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = rec.ReplayTelemetry(ctx, &collector.Telemetry{Counters: []collector.CounterDelta{
					{Name: "eshu_dp_conc_total", Labels: map[string]string{"outcome": "ok"}, Value: 1},
					{Name: "eshu_dp_conc_bad", Labels: map[string]string{"scope_id": "x"}, Value: 1},
				}})
				rec.RecordStatus(ctx, StatusObservation{CollectorKind: "aws", State: "complete", StatusClass: "complete", FailureClass: "", FactCount: 1})
				rec.RecordResult(ctx, ResultObservation{CollectorKind: "aws", State: "retryable", FailureClass: "rate_limited"})
				_ = rec.FoldFailureClass("rate_limited")
				_ = rec.DroppedReplaySeries()
			}
		}()
	}
	wg.Wait()
	if got := replaySeriesLen(rec); got != 1 {
		t.Fatalf("series len = %d, want 1 (rejected scope_id never admitted)", got)
	}
}

func TestReplayLabelValueExtraShapesAndNilMaps(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"10.0.0.1:8080", "api.example.com:443", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig", "deadbeefdeadbeefdeadbeefdeadbeef"} {
		if !replayLabelValueRejected(v) {
			t.Errorf("value %q not rejected", v)
		}
	}
	if replayLabelValueRejected("") {
		t.Error("empty label value rejected, want allowed")
	}
	if replayLabelKeyRejected("") != true {
		t.Error("empty label key not rejected")
	}
	if !reservedReplayName("GO.goroutines") && !reservedReplayName("go_goroutines") {
		t.Error("go_ reserved prefix missed")
	}
	rec, _ := collectForTest(t)
	rec.mu.Lock()
	rec.replayCounters, rec.replayHists, rec.replayHistBounds = nil, nil, nil
	rec.replaySeries, rec.replayKinds = nil, nil
	rec.mu.Unlock()
	delta := &collector.Telemetry{
		Counters:   []collector.CounterDelta{{Name: "eshu_dp_nilmaps_total", Value: 1}},
		Histograms: []collector.HistogramDelta{{Name: "eshu_dp_nilmaps_hist", Bounds: []float64{}, BucketCounts: []uint64{1}, Count: 1}},
	}
	if err := rec.ReplayTelemetry(context.Background(), delta); err != nil {
		t.Fatalf("replay after nil maps: %v", err)
	}
	if got := replaySeriesLen(rec); got != 2 {
		t.Fatalf("series len = %d, want 2", got)
	}
	var nilRec *Recorder
	nilRec.countDropped(context.Background(), dropReservedName)
}

func TestRecorderTerminalRetryAfterRecordsZero(t *testing.T) {
	t.Parallel()
	rec, collect := collectForTest(t)
	ctx := context.Background()
	rec.RecordResult(ctx, ResultObservation{CollectorKind: "aws", State: "retryable", RetryAfter: 90_000_000_000})
	rec.RecordResult(ctx, ResultObservation{CollectorKind: "aws", State: "terminal", RetryAfter: 45_000_000_000})
	rm := collect()
	m := findMetric(t, rm, "eshu_dp_component_extension_retry_after_seconds")
	gauge, ok := m.Data.(metricdata.Gauge[float64])
	if !ok || len(gauge.DataPoints) != 1 {
		t.Fatalf("gauge = %#v, want one point", m.Data)
	}
	if gauge.DataPoints[0].Value != 0 {
		t.Fatalf("terminal retry_after = %v, want 0", gauge.DataPoints[0].Value)
	}
}

func TestReplayConcurrentSeriesCapBoundary(t *testing.T) {
	t.Parallel()
	rec, _ := collectForTest(t)
	ctx := context.Background()
	const goroutines, perGoroutine = 8, 256 // 2048 distinct series > cap.
	var wg sync.WaitGroup
	for w := 0; w < goroutines; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				_ = rec.ReplayTelemetry(ctx, &collector.Telemetry{Counters: []collector.CounterDelta{{
					Name:   "eshu_dp_cap_total",
					Labels: map[string]string{"outcome": fmt.Sprintf("v%d_%d", w, i)},
					Value:  1,
				}}})
			}
		}(w)
	}
	wg.Wait()
	if got := replaySeriesLen(rec); got != MaxReplaySeries {
		t.Fatalf("replaySeriesLen = %d, want exactly MaxReplaySeries (%d)", got, MaxReplaySeries)
	}
}

func TestPrometheusFamilyNameTranslation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, unit string
		monotonic  bool
		want       string
	}{
		{"eshu_dp_foo", "", true, "eshu_dp_foo_total"},
		{"eshu_dp_foo", "1", true, "eshu_dp_foo_total"},
		{"eshu_dp_foo_total", "", true, "eshu_dp_foo_total"},
		{"eshu_dp_foo", "s", true, "eshu_dp_foo_seconds_total"},
		{"eshu_dp_foo_seconds", "", true, "eshu_dp_foo_seconds_total"},
		{"eshu_dp_foo", "By", false, "eshu_dp_foo_bytes"},
		{"eshu_dp_foo", "By/s", false, "eshu_dp_foo_bytes_per_second"},
		{"eshu_dp_foo", "1", false, "eshu_dp_foo"},
		{"eshu.dp.foo", "ms", false, "eshu_dp_foo_milliseconds"},
		{"eshu_dp_foo", "{items}", true, "eshu_dp_foo_total"},
		{"eshu_dp_foo", "items/s", false, "eshu_dp_foo_items_per_second"},
		{"9foo", "", false, "_9foo"},
	}
	for _, tc := range cases {
		if got := prometheusFamilyName(tc.name, tc.unit, tc.monotonic); got != tc.want {
			t.Errorf("prometheusFamilyName(%q,%q,%v) = %q, want %q", tc.name, tc.unit, tc.monotonic, got, tc.want)
		}
	}
	if got := normalizeLabelKey("a.b-c"); got != "a_b_c" {
		t.Errorf("normalizeLabelKey(a.b-c) = %q, want a_b_c", got)
	}
	if got := normalizeLabelKey("9lives"); got != "key_9lives" {
		t.Errorf("normalizeLabelKey(9lives) = %q, want key_9lives", got)
	}
	if _, ok := normalizeLabels(map[string]string{"a.b": "x", "a_b": "y"}); ok {
		t.Error("normalizeLabels accepted a.b/a_b collision")
	}
	if _, ok := normalizeLabels(map[string]string{".": "x"}); ok {
		t.Error("normalizeLabels accepted underscores-only key")
	}
	out, ok := normalizeLabels(map[string]string{"a.b": "x"})
	if !ok || out["a_b"] != "x" {
		t.Errorf("normalizeLabels(a.b) = %v,%v, want a_b=x", out, ok)
	}
}

func TestReplayInstrumentConflictDrops(t *testing.T) {
	t.Parallel()
	rec, collect := collectForTest(t)
	ctx := context.Background()
	first := &collector.Telemetry{Counters: []collector.CounterDelta{{Name: "eshu_dp_fam", Value: 1}}}
	second := &collector.Telemetry{Counters: []collector.CounterDelta{{Name: "eshu_dp_fam_total", Value: 1}}}
	third := &collector.Telemetry{Counters: []collector.CounterDelta{{Name: "eshu_dp_fam", Unit: "s", Value: 1}}}
	for _, d := range []*collector.Telemetry{first, second, third} {
		if err := rec.ReplayTelemetry(ctx, d); err != nil {
			t.Fatalf("ReplayTelemetry: %v", err)
		}
	}
	if got := replaySeriesLen(rec); got != 1 {
		t.Fatalf("series len = %d, want 1 admitted", got)
	}
	if got := dropReasonTotal(t, collect(), "instrument_conflict"); got != 2 {
		t.Fatalf("instrument_conflict drops = %d, want 2", got)
	}
}
