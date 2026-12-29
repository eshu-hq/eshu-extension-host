// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/eshu-hq/eshu-sdk/collector"
)

// Cross-page same (Name,Labels) with different Unit must drop the
// later conflicting series, never append a duplicate that makes
// agg.Validate() fail and wipe all telemetry for the claim.
func TestAggregateTelemetryCrossPageUnitMismatch(t *testing.T) {
	t.Parallel()
	labels := map[string]string{"outcome": "ok"}
	agg := aggregateTelemetry(nil, &collector.Telemetry{
		Counters:   []collector.CounterDelta{{Name: "eshu_dp_u", Unit: "1", Labels: labels, Value: 3}},
		Histograms: []collector.HistogramDelta{{Name: "eshu_dp_uh", Unit: "1", Labels: labels, Bounds: []float64{1}, BucketCounts: []uint64{1, 0}, Count: 1, Sum: 1}},
	})
	agg = aggregateTelemetry(agg, &collector.Telemetry{
		Counters: []collector.CounterDelta{
			{Name: "eshu_dp_u", Unit: "s", Labels: labels, Value: 5},
			{Name: "eshu_dp_other", Unit: "s", Labels: labels, Value: 7},
		},
		Histograms: []collector.HistogramDelta{{Name: "eshu_dp_uh", Unit: "s", Labels: labels, Bounds: []float64{1}, BucketCounts: []uint64{2, 0}, Count: 2, Sum: 2}},
	})
	if err := agg.Validate(); err != nil {
		t.Fatalf("aggregate invalid after unit mismatch: %v (%+v)", err, agg)
	}
	if len(agg.Counters) != 2 || agg.Counters[0].Value != 3 || agg.Counters[0].Unit != "1" {
		t.Fatalf("counters = %+v, want first-page series kept + other appended", agg.Counters)
	}
	if len(agg.Histograms) != 1 || agg.Histograms[0].Count != 1 {
		t.Fatalf("histograms = %+v, want first-page series only", agg.Histograms)
	}
	if telemetryJSON(agg) == nil {
		t.Fatal("telemetryJSON nil, want valid aggregate preserved")
	}
	// Same-unit merge still sums.
	agg = aggregateTelemetry(agg, &collector.Telemetry{
		Counters: []collector.CounterDelta{{Name: "eshu_dp_u", Unit: "1", Labels: labels, Value: 2}},
	})
	if agg.Counters[0].Value != 5 {
		t.Fatalf("same-unit merge value = %v, want 5", agg.Counters[0].Value)
	}
}

func TestParsePagedResultValidatesTelemetryIndependently(t *testing.T) {
	t.Parallel()
	invalid := []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","facts":[],"statuses":[],"telemetry":{"counters":[{"name":"eshu_dp_bad","value":-1}]}}`)
	parsed, err := parsePagedResult(invalid)
	if err != nil {
		t.Fatalf("parsePagedResult: %v", err)
	}
	if parsed.telemetry != nil {
		t.Fatalf("invalid per-page telemetry kept: %+v", parsed.telemetry)
	}
	valid := []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","facts":[],"statuses":[],"telemetry":{"counters":[{"name":"eshu_dp_good","value":2}]}}`)
	parsed, err = parsePagedResult(valid)
	if err != nil {
		t.Fatalf("parsePagedResult valid: %v", err)
	}
	if parsed.telemetry == nil || len(parsed.telemetry.Counters) != 1 {
		t.Fatalf("valid telemetry dropped: %+v", parsed.telemetry)
	}
}

func TestCollectPagesInvalidSecondPageTelemetryKeepsFirstPage(t *testing.T) {
	t.Parallel()
	cfg := pagedConfig("collector-sdk/v1alpha3")
	first := []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","facts":[{"kind":"a","schema_version":"v1"}],"statuses":[],"page":{"cursor":"c1","more":true,"page_index":0,"total_facts":2},"telemetry":{"counters":[{"name":"eshu_dp_example_total","labels":{"outcome":"ok"},"value":3}]}}`)
	second := []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","facts":[{"kind":"b","schema_version":"v1"}],"statuses":[],"page":{"more":false,"page_index":1,"total_facts":2},"telemetry":{"counters":[{"name":"eshu_dp_example_total","labels":{"outcome":"ok"},"value":-99}]}}`)
	runner := &scriptRunner{answers: []scriptAnswer{{result: second}}}
	got, err := collectPages(context.Background(), cfg, runner, contractFor(cfg, testLease()), first)
	if err != nil {
		t.Fatalf("collectPages: %v", err)
	}
	var decoded struct {
		Telemetry *collector.Telemetry `json:"telemetry"`
	}
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.Telemetry == nil || len(decoded.Telemetry.Counters) != 1 || decoded.Telemetry.Counters[0].Value != 3 {
		t.Fatalf("assembled telemetry = %+v, want only first-page valid delta (3)", decoded.Telemetry)
	}
	if err := decoded.Telemetry.Validate(); err != nil {
		t.Fatalf("assembled telemetry invalid: %v", err)
	}
}

func TestAggregateTelemetryOverflowAndInvalidPageGuard(t *testing.T) {
	t.Parallel()
	base := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_h", Bounds: []float64{1, 2}, BucketCounts: []uint64{math.MaxUint64 - 1, 0, 0},
		Count: math.MaxUint64 - 1, Sum: 1,
	}}}
	agg := aggregateTelemetry(nil, base)
	overflow := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_h", Bounds: []float64{1, 2}, BucketCounts: []uint64{10, 0, 0}, Count: 10, Sum: 1,
	}}}
	agg = aggregateTelemetry(agg, overflow)
	if agg.Histograms[0].BucketCounts[0] != math.MaxUint64-1 || agg.Histograms[0].Count != math.MaxUint64-1 {
		t.Fatalf("overflow merged: %+v", agg.Histograms[0])
	}
	// Counter float overflow to +Inf must not be admitted.
	c1 := aggregateTelemetry(nil, &collector.Telemetry{Counters: []collector.CounterDelta{{Name: "eshu_dp_c", Value: math.MaxFloat64}}})
	c1 = aggregateTelemetry(c1, &collector.Telemetry{Counters: []collector.CounterDelta{{Name: "eshu_dp_c", Value: math.MaxFloat64}}})
	if math.IsInf(c1.Counters[0].Value, 1) {
		t.Fatalf("counter overflow to +Inf admitted")
	}
	// Invalid next delta dropped whole, aggregate unchanged.
	before := len(c1.Counters)
	c1 = aggregateTelemetry(c1, &collector.Telemetry{Counters: []collector.CounterDelta{{Name: "Bad Name!", Value: 1}}})
	if len(c1.Counters) != before {
		t.Fatalf("invalid delta changed aggregate: %+v", c1.Counters)
	}
}
