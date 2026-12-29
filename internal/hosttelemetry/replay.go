// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package hosttelemetry

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// MaxReplaySeries caps the distinct replayed series (instrument name
// plus label set) one host process admits. Past the cap new series are
// dropped whole and counted via DroppedReplaySeries, so a satellite
// minting a series per claim cannot grow host memory or scrape
// cardinality without bound.
const MaxReplaySeries = 1024

// MaxReplayHistogramObservations caps how many synthetic observations
// ONE ReplayTelemetry call may expand into across ALL its histograms.
// Histograms past the cumulative budget are dropped whole rather than
// stalling the claim loop on a hostile or broken count (the SDK
// validator alone would admit 256 series per delta).
const MaxReplayHistogramObservations = 1_000_000

// reservedReplayPrefixes are metric namespaces the host itself owns.
// A satellite delta naming one could collide with a host instrument on
// the shared Prometheus registry (duplicate collection fails every
// scrape with HTTP 500) or forge values into host parity families, so
// such series are dropped whole and counted.
var reservedReplayPrefixes = []string{
	"eshu_dp_component_extension_",
	"extension_host_",
	"go_",
	"process_",
	"promhttp_",
	"otel_scope_",
	"target_info",
}

// reservedReplayName reports whether name falls in a host-owned namespace.
func reservedReplayName(name string) bool {
	for _, prefix := range reservedReplayPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// ReplayTelemetry cumulatively replays one validated
// collector.Telemetry delta onto the host meter. Counters add their
// value; histograms re-record bucket counts as observations at each
// bucket's upper bound (the overflow bucket just past the last
// bound), which preserves the total count and bucket distribution
// exactly when the replay instrument carries the delta's bounds,
// while the recorded sum is the bucket-representative approximation.
// Invalid deltas are rejected before any series is recorded. Series
// past MaxReplaySeries are dropped, never folded into invented
// labels.
func (r *Recorder) ReplayTelemetry(ctx context.Context, delta *collector.Telemetry) error {
	if !r.enabled() || delta == nil {
		return nil
	}
	if err := delta.Validate(); err != nil {
		return fmt.Errorf("replay collector telemetry: %w", err)
	}
	for _, c := range delta.Counters {
		if reservedReplayName(c.Name) {
			r.countDropped()
			continue
		}
		counter, ok := r.replayCounter(c)
		if !ok {
			continue
		}
		counter.Add(ctx, c.Value, metric.WithAttributeSet(labelsToSet(c.Labels)))
	}
	observationBudget := uint64(MaxReplayHistogramObservations)
	for _, h := range delta.Histograms {
		if reservedReplayName(h.Name) {
			r.countDropped()
			continue
		}
		if h.Count > observationBudget {
			r.countDropped()
			continue
		}
		hist, ok := r.replayHistogram(h)
		if !ok {
			continue
		}
		observationBudget -= h.Count
		opt := metric.WithAttributeSet(labelsToSet(h.Labels))
		for bucket, count := range h.BucketCounts {
			value := bucketRepresentative(h.Bounds, bucket)
			for i := uint64(0); i < count; i++ {
				hist.Record(ctx, value, opt)
			}
		}
	}
	return nil
}

// countDropped records one dropped replay series thread-safely.
func (r *Recorder) countDropped() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replayDropped++
}

// DroppedReplaySeries reports how many replay series were dropped for
// exceeding the per-process series or observation caps.
func (r *Recorder) DroppedReplaySeries() int64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.replayDropped
}

// replayCounter returns the cached counter instrument for one delta,
// registering it on first use. The boolean is false when the series
// was dropped by the cardinality cap.
func (r *Recorder) replayCounter(c collector.CounterDelta) (metric.Float64Counter, bool) {
	key := "counter\x00" + c.Name + "\x00" + c.Unit
	if !r.admitSeries(key + "\x00" + seriesKey(c.Labels)) {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, isHistogram := r.replayHists["histogram\x00"+c.Name+"\x00"+c.Unit]; isHistogram {
		r.replayDropped++
		return nil, false
	}
	if inst, ok := r.replayCounters[key]; ok {
		return inst, true
	}
	opts := []metric.Float64CounterOption{}
	if c.Unit != "" {
		opts = append(opts, metric.WithUnit(c.Unit))
	}
	inst, err := r.meter.Float64Counter(c.Name, opts...)
	if err != nil {
		r.replayDropped++
		return nil, false
	}
	r.replayCounters[key] = inst
	return inst, true
}

// replayHistogram returns the cached histogram instrument for one
// delta, registering it with the delta's explicit bounds on first
// use. A later delta for the same name/unit whose bounds differ is
// dropped whole: recording its bucket representatives into the first
// instrument's buckets would silently corrupt the distribution. A
// name/unit already replayed as a counter is likewise dropped rather
// than double-collecting one Prometheus family.
func (r *Recorder) replayHistogram(h collector.HistogramDelta) (metric.Float64Histogram, bool) {
	key := "histogram\x00" + h.Name + "\x00" + h.Unit
	if !r.admitSeries(key + "\x00" + seriesKey(h.Labels)) {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, isCounter := r.replayCounters["counter\x00"+h.Name+"\x00"+h.Unit]; isCounter {
		r.replayDropped++
		return nil, false
	}
	if inst, ok := r.replayHists[key]; ok {
		if !sameFloat64s(r.replayHistBounds[key], h.Bounds) {
			r.replayDropped++
			return nil, false
		}
		return inst, true
	}
	opts := []metric.Float64HistogramOption{metric.WithExplicitBucketBoundaries(h.Bounds...)}
	if h.Unit != "" {
		opts = append(opts, metric.WithUnit(h.Unit))
	}
	inst, err := r.meter.Float64Histogram(h.Name, opts...)
	if err != nil {
		r.replayDropped++
		return nil, false
	}
	if r.replayHistBounds == nil {
		r.replayHistBounds = make(map[string][]float64)
	}
	r.replayHists[key] = inst
	r.replayHistBounds[key] = append([]float64(nil), h.Bounds...)
	return inst, true
}

// sameFloat64s reports whether two bound slices are identical.
func sameFloat64s(a, b []float64) bool {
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

// admitSeries records a replay series identity, returning false (and
// counting a drop) when the per-process cap is already full.
func (r *Recorder) admitSeries(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.replaySeries[key]; ok {
		return true
	}
	if len(r.replaySeries) >= MaxReplaySeries {
		r.replayDropped++
		return false
	}
	r.replaySeries[key] = struct{}{}
	return true
}

// bucketRepresentative returns the observation value that lands in
// the given bucket for the delta's bounds: the bucket's own upper
// bound, or infinitesimally past the last bound for the overflow
// bucket.
func bucketRepresentative(bounds []float64, bucket int) float64 {
	if bucket < len(bounds) {
		return bounds[bucket]
	}
	if len(bounds) == 0 {
		return 0
	}
	return math.Nextafter(bounds[len(bounds)-1], math.Inf(1))
}

// labelsToSet converts validated delta labels into an attribute set.
func labelsToSet(labels map[string]string) attribute.Set {
	if len(labels) == 0 {
		return attribute.Set{}
	}
	attrs := make([]attribute.KeyValue, 0, len(labels))
	for k, v := range labels {
		attrs = append(attrs, attribute.String(k, v))
	}
	return attribute.NewSet(attrs...)
}

// seriesKey renders a label set as a stable cardinality key.
func seriesKey(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(0)
	}
	return b.String()
}
