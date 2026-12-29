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
// dropped whole and counted, so a satellite minting a series per claim
// cannot grow host memory or scrape cardinality without bound.
const MaxReplaySeries = 1024

// MaxReplayInstruments caps the distinct replay instruments (by kind,
// normalized name, and unit) one host process registers. Past the cap
// a new instrument is dropped whole before any series slot is consumed.
const MaxReplayInstruments = 1024

// MaxReplayHistogramObservations caps how many synthetic observations
// ONE ReplayTelemetry call may expand into across ALL its histograms.
const MaxReplayHistogramObservations = 1_000_000

// replayDropReason is the closed label vocabulary on MetricReplayDrops.
type replayDropReason string

const (
	dropInvalidDelta       replayDropReason = "invalid_delta"
	dropReservedName       replayDropReason = "reserved_name"
	dropInvalidLabel       replayDropReason = "invalid_label"
	dropInvalidValue       replayDropReason = "invalid_value"
	dropKindConflict       replayDropReason = "kind_conflict"
	dropInstrumentConflict replayDropReason = "instrument_conflict"
	dropBoundsMismatch     replayDropReason = "bounds_mismatch"
	dropInstrumentCap      replayDropReason = "instrument_cap"
	dropSeriesCap          replayDropReason = "series_cap"
	dropObservationBudget  replayDropReason = "observation_budget"
	replayKindCounter                       = "counter"
	replayKindHistogram                     = "histogram"
)

// ReplayTelemetry cumulatively replays one validated
// collector.Telemetry delta onto the host meter. Counters add their
// value; histograms re-record bucket counts as observations at each
// bucket's upper bound. Series are dropped whole (never folded into
// invented labels) when the name is host-reserved, a label key/value
// matches a rejected class, a histogram value is negative/non-finite,
// the normalized name was replayed as the other kind or with another
// unit, another instrument already owns its Prometheus-exported
// family name, two label keys collapse to one Prometheus label name,
// bounds change, or a cap is reached. Every drop increments MetricReplayDrops with
// its closed reason. A series slot is consumed only after every check
// and instrument registration succeeds.
func (r *Recorder) ReplayTelemetry(ctx context.Context, delta *collector.Telemetry) error {
	if !r.enabled() || delta == nil {
		return nil
	}
	if err := delta.Validate(); err != nil {
		r.countDropped(ctx, dropInvalidDelta)
		return fmt.Errorf("replay collector telemetry: %w", err)
	}
	for _, c := range delta.Counters {
		if reservedReplayName(c.Name) {
			r.countDropped(ctx, dropReservedName)
			continue
		}
		if replayLabelsRejected(c.Labels) {
			r.countDropped(ctx, dropInvalidLabel)
			continue
		}
		labels, ok := normalizeLabels(c.Labels)
		if !ok {
			r.countDropped(ctx, dropInvalidLabel)
			continue
		}
		if math.IsNaN(c.Value) || math.IsInf(c.Value, 0) || c.Value < 0 {
			r.countDropped(ctx, dropInvalidValue)
			continue
		}
		counter, ok := r.replayCounter(ctx, c, labels)
		if !ok {
			continue
		}
		counter.Add(ctx, c.Value, metric.WithAttributeSet(labelsToSet(labels)))
	}
	observationBudget := uint64(MaxReplayHistogramObservations)
	for _, h := range delta.Histograms {
		r.replayHistogramDelta(ctx, h, &observationBudget)
	}
	return nil
}

// replayHistogramDelta replays one histogram delta against the
// remaining per-call observationBudget, budgeting actual BucketCounts
// expansions rather than trusting h.Count.
func (r *Recorder) replayHistogramDelta(ctx context.Context, h collector.HistogramDelta, observationBudget *uint64) {
	if reservedReplayName(h.Name) {
		r.countDropped(ctx, dropReservedName)
		return
	}
	if replayLabelsRejected(h.Labels) {
		r.countDropped(ctx, dropInvalidLabel)
		return
	}
	labels, ok := normalizeLabels(h.Labels)
	if !ok {
		r.countDropped(ctx, dropInvalidLabel)
		return
	}
	if histogramValueRejected(h) {
		r.countDropped(ctx, dropInvalidValue)
		return
	}
	need := saturatingBucketCountSum(h.BucketCounts)
	if need > *observationBudget {
		r.countDropped(ctx, dropObservationBudget)
		return
	}
	hist, ok := r.replayHistogram(ctx, h, labels)
	if !ok {
		return
	}
	if need == 0 {
		return
	}
	*observationBudget -= need
	opt := metric.WithAttributeSet(labelsToSet(labels))
	for bucket, count := range h.BucketCounts {
		value := bucketRepresentative(h.Bounds, bucket)
		for i := uint64(0); i < count; i++ {
			hist.Record(ctx, value, opt)
		}
	}
}

// countDropped records one dropped replay series thread-safely.
func (r *Recorder) countDropped(ctx context.Context, reason replayDropReason) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropLocked(ctx, reason)
}

// dropLocked records one drop under r.mu.
func (r *Recorder) dropLocked(ctx context.Context, reason replayDropReason) {
	r.replayDropped++
	if r.replayDrops != nil {
		r.replayDrops.Add(ctx, 1, metric.WithAttributeSet(attribute.NewSet(
			attribute.String("reason", string(reason)),
		)))
	}
}

// DroppedReplaySeries reports how many replay series were dropped.
func (r *Recorder) DroppedReplaySeries() int64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.replayDropped
}

// replayCounter returns the cached counter instrument for one delta.
// All checks and registration happen once under r.mu; the series slot
// is admitted only after they all succeed.
func (r *Recorder) replayCounter(ctx context.Context, c collector.CounterDelta, labels map[string]string) (metric.Float64Counter, bool) {
	normalized := normalizeReplayName(c.Name)
	key := replayKindCounter + "\x00" + normalized + "\x00" + c.Unit
	series := key + "\x00" + seriesKey(labels)
	family := prometheusFamilyName(c.Name, c.Unit, true)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initReplayLocked()
	if kind, ok := r.replayKinds[normalized]; ok && kind != replayKindCounter {
		r.dropLocked(ctx, dropKindConflict)
		return nil, false
	}
	if !r.lockInstrumentLocked(ctx, normalized, c.Unit, family, key) {
		return nil, false
	}
	inst, exists := r.replayCounters[key]
	if _, ok := r.replaySeries[series]; !ok && len(r.replaySeries) >= MaxReplaySeries {
		r.dropLocked(ctx, dropSeriesCap)
		return nil, false
	}
	if !exists {
		if len(r.replayCounters)+len(r.replayHists) >= MaxReplayInstruments {
			r.dropLocked(ctx, dropInstrumentCap)
			return nil, false
		}
		opts := []metric.Float64CounterOption{}
		if c.Unit != "" {
			opts = append(opts, metric.WithUnit(c.Unit))
		}
		registered, err := r.meter.Float64Counter(c.Name, opts...)
		if err != nil {
			r.dropLocked(ctx, dropInvalidDelta)
			return nil, false
		}
		r.replayCounters[key] = registered
		inst = registered
	}
	r.replayKinds[normalized] = replayKindCounter
	r.replayUnits[normalized] = c.Unit
	r.replayFamilies[family] = key
	r.replaySeries[series] = struct{}{}
	return inst, true
}

// replayHistogram returns the cached histogram instrument for one
// delta, under the same admit-last discipline as replayCounter. A
// normalized name already replayed as a counter, or a later bounds
// change, drops without consuming a series slot.
func (r *Recorder) replayHistogram(ctx context.Context, h collector.HistogramDelta, labels map[string]string) (metric.Float64Histogram, bool) {
	normalized := normalizeReplayName(h.Name)
	key := replayKindHistogram + "\x00" + normalized + "\x00" + h.Unit
	series := key + "\x00" + seriesKey(labels)
	family := prometheusFamilyName(h.Name, h.Unit, false)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initReplayLocked()
	if kind, ok := r.replayKinds[normalized]; ok && kind != replayKindHistogram {
		r.dropLocked(ctx, dropKindConflict)
		return nil, false
	}
	if !r.lockInstrumentLocked(ctx, normalized, h.Unit, family, key) {
		return nil, false
	}
	inst, exists := r.replayHists[key]
	if exists && !sameFloat64s(r.replayHistBounds[key], h.Bounds) {
		r.dropLocked(ctx, dropBoundsMismatch)
		return nil, false
	}
	if _, ok := r.replaySeries[series]; !ok && len(r.replaySeries) >= MaxReplaySeries {
		r.dropLocked(ctx, dropSeriesCap)
		return nil, false
	}
	if !exists {
		if len(r.replayCounters)+len(r.replayHists) >= MaxReplayInstruments {
			r.dropLocked(ctx, dropInstrumentCap)
			return nil, false
		}
		opts := []metric.Float64HistogramOption{metric.WithExplicitBucketBoundaries(append([]float64(nil), h.Bounds...)...)}
		if h.Unit != "" {
			opts = append(opts, metric.WithUnit(h.Unit))
		}
		registered, err := r.meter.Float64Histogram(h.Name, opts...)
		if err != nil {
			r.dropLocked(ctx, dropInvalidDelta)
			return nil, false
		}
		r.replayHists[key] = registered
		r.replayHistBounds[key] = append([]float64(nil), h.Bounds...)
		inst = registered
	}
	r.replayKinds[normalized] = replayKindHistogram
	r.replayUnits[normalized] = h.Unit
	r.replayFamilies[family] = key
	r.replaySeries[series] = struct{}{}
	return inst, true
}

// lockInstrumentLocked reports whether an instrument may be admitted
// under r.mu: one canonical unit per normalized base name, one
// instrument per Prometheus-exported family name, and no exported
// family in a host-reserved namespace (suffix forgeries included).
// It only checks; callers record ownership after registration.
func (r *Recorder) lockInstrumentLocked(ctx context.Context, normalized, unit, family, key string) bool {
	if reservedReplayName(family) {
		r.dropLocked(ctx, dropReservedName)
		return false
	}
	if lockedUnit, ok := r.replayUnits[normalized]; ok && lockedUnit != unit {
		r.dropLocked(ctx, dropInstrumentConflict)
		return false
	}
	if owner, ok := r.replayFamilies[family]; ok && owner != key {
		r.dropLocked(ctx, dropInstrumentConflict)
		return false
	}
	return true
}

// initReplayLocked lazily initializes replay maps under r.mu.
func (r *Recorder) initReplayLocked() {
	if r.replayCounters == nil {
		r.replayCounters = make(map[string]metric.Float64Counter)
	}
	if r.replayHists == nil {
		r.replayHists = make(map[string]metric.Float64Histogram)
	}
	if r.replayHistBounds == nil {
		r.replayHistBounds = make(map[string][]float64)
	}
	if r.replaySeries == nil {
		r.replaySeries = make(map[string]struct{})
	}
	if r.replayKinds == nil {
		r.replayKinds = make(map[string]string)
	}
	if r.replayUnits == nil {
		r.replayUnits = make(map[string]string)
	}
	if r.replayFamilies == nil {
		r.replayFamilies = make(map[string]string)
	}
}

// saturatingBucketCountSum returns the sum of counts, saturating at
// math.MaxUint64 on uint64 overflow so observation-budget comparisons
// can never wrap below the cap.
func saturatingBucketCountSum(counts []uint64) uint64 {
	var total uint64
	for _, c := range counts {
		if c > math.MaxUint64-total {
			return math.MaxUint64
		}
		total += c
	}
	return total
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

// bucketRepresentative returns the value landing in bucket: its upper
// bound, or infinitesimally past the last bound for overflow.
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
