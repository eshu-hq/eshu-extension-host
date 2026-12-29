// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package hosttelemetry

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// SourceLatencyBuckets are the explicit histogram boundaries (seconds)
// for eshu_dp_component_extension_source_latency_seconds. They match
// Eshu core's component-extension registration exactly.
var SourceLatencyBuckets = []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}

// extensionFailureClassPattern mirrors core's bounded failure-class
// rule so a satellite value cannot carry spaces, URLs, or mixed case
// into a metric label.
var extensionFailureClassPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,95}$`)

// StatusObservation is one validated SDK status row as the worker
// decoded it from a satellite result, before label folding.
type StatusObservation struct {
	CollectorKind   string
	State           string
	StatusClass     string
	FailureClass    string
	FactCount       int
	WarningCount    int
	SourceLatencyMS int
}

// ResultObservation is one claim result (SDK or host verdict) before
// label folding. RetryAfter is the extension's requested delay after
// the one-hour cap, never the applied delay.
type ResultObservation struct {
	CollectorKind string
	State         string
	FailureClass  string
	RetryAfter    time.Duration
}

// MetricReplayDrops is the OTEL counter name for satellite telemetry
// replay drops, labeled by closed reason. The Prometheus exporter
// renders it as eshu_dp_component_extension_telemetry_replay_drops_total.
const MetricReplayDrops = "eshu_dp_component_extension_telemetry_replay_drops_total"

// Recorder owns the six component-extension instruments, the replay
// drop counter, and the replay instrument caches. It is safe for
// concurrent use. A nil Recorder, or one built from a nil meter,
// records nothing.
type Recorder struct {
	results     metric.Int64Counter
	statuses    metric.Int64Counter
	facts       metric.Int64Counter
	warnings    metric.Int64Counter
	latency     metric.Float64Histogram
	retryAfter  metric.Float64Gauge
	replayDrops metric.Int64Counter

	mu               sync.Mutex
	failureClasses   map[string]struct{}
	replayCounters   map[string]metric.Float64Counter
	replayHists      map[string]metric.Float64Histogram
	replayHistBounds map[string][]float64
	replaySeries     map[string]struct{}
	replayKinds      map[string]string
	replayUnits      map[string]string
	replayFamilies   map[string]string
	replayDropped    int64
	meter            metric.Meter
}

// NewRecorder registers the component-extension instruments on meter.
// A nil meter yields a recorder that records nothing and never errors.
func NewRecorder(meter metric.Meter) (*Recorder, error) {
	if meter == nil {
		return &Recorder{}, nil
	}
	r := &Recorder{
		meter:            meter,
		failureClasses:   make(map[string]struct{}),
		replayCounters:   make(map[string]metric.Float64Counter),
		replayHists:      make(map[string]metric.Float64Histogram),
		replayHistBounds: make(map[string][]float64),
		replaySeries:     make(map[string]struct{}),
		replayKinds:      make(map[string]string),
		replayUnits:      make(map[string]string),
		replayFamilies:   make(map[string]string),
	}
	var err error
	if r.results, err = meter.Int64Counter(
		telemetrycontract.MetricComponentExtensionResults,
		metric.WithDescription("Component-extension claim results by collector_kind, state, and failure_class, including host verdicts"),
	); err != nil {
		return nil, fmt.Errorf("register component extension results counter: %w", err)
	}
	if r.statuses, err = meter.Int64Counter(
		telemetrycontract.MetricComponentExtensionStatusRecords,
		metric.WithDescription("Validated component-extension SDK status rows by collector_kind, state, status_class, and failure_class"),
	); err != nil {
		return nil, fmt.Errorf("register component extension status records counter: %w", err)
	}
	if r.facts, err = meter.Int64Counter(
		telemetrycontract.MetricComponentExtensionReportedFacts,
		metric.WithDescription("Fact counts component extensions reported in SDK status rows, by collector_kind and state"),
	); err != nil {
		return nil, fmt.Errorf("register component extension reported facts counter: %w", err)
	}
	if r.warnings, err = meter.Int64Counter(
		telemetrycontract.MetricComponentExtensionReportedWarnings,
		metric.WithDescription("Warning counts component extensions reported in SDK status rows, by collector_kind and state"),
	); err != nil {
		return nil, fmt.Errorf("register component extension reported warnings counter: %w", err)
	}
	if r.latency, err = meter.Float64Histogram(
		telemetrycontract.MetricComponentExtensionSourceLatency,
		metric.WithDescription("Source latency component extensions reported in SDK status rows (source_latency_ms), by collector_kind and state"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(SourceLatencyBuckets...),
	); err != nil {
		return nil, fmt.Errorf("register component extension source latency histogram: %w", err)
	}
	if r.retryAfter, err = meter.Float64Gauge(
		telemetrycontract.MetricComponentExtensionRetryAfter,
		metric.WithDescription("Retry delay the extension requested on the latest claim result for the collector_kind, after the one-hour cap; 0 when the latest result was not retryable"),
		metric.WithUnit("s"),
	); err != nil {
		return nil, fmt.Errorf("register component extension retry-after gauge: %w", err)
	}
	if r.replayDrops, err = meter.Int64Counter(
		MetricReplayDrops,
		metric.WithDescription("Satellite telemetry replay series dropped by the host, by closed reason"),
	); err != nil {
		return nil, fmt.Errorf("register telemetry replay drops counter: %w", err)
	}
	return r, nil
}

// enabled reports whether instruments were registered.
func (r *Recorder) enabled() bool { return r != nil && r.results != nil }

// RecordStatus records one validated SDK status row: one status-record
// increment plus reported fact/warning counts and source latency when
// the row reports them (zero means not reported).
func (r *Recorder) RecordStatus(ctx context.Context, obs StatusObservation) {
	if !r.enabled() {
		return
	}
	kind := FoldCollectorKind(obs.CollectorKind)
	state := FoldState(obs.State)
	r.statuses.Add(ctx, 1, metric.WithAttributeSet(attribute.NewSet(
		attribute.String(telemetrycontract.MetricDimensionCollectorKind, kind),
		attribute.String(telemetrycontract.MetricDimensionState, state),
		attribute.String(telemetrycontract.MetricDimensionStatusClass, FoldStatusClass(obs.StatusClass)),
		attribute.String(telemetrycontract.MetricDimensionFailureClass, r.FoldFailureClass(obs.FailureClass)),
	)))
	if obs.FactCount <= 0 && obs.WarningCount <= 0 && obs.SourceLatencyMS <= 0 {
		return
	}
	opt := metric.WithAttributeSet(attribute.NewSet(
		attribute.String(telemetrycontract.MetricDimensionCollectorKind, kind),
		attribute.String(telemetrycontract.MetricDimensionState, state),
	))
	if obs.FactCount > 0 {
		r.facts.Add(ctx, int64(obs.FactCount), opt)
	}
	if obs.WarningCount > 0 {
		r.warnings.Add(ctx, int64(obs.WarningCount), opt)
	}
	if obs.SourceLatencyMS > 0 {
		r.latency.Record(ctx, float64(obs.SourceLatencyMS)/1000, opt)
	}
}

// RecordResult records one claim result and sets the retry-after gauge
// for the collector kind to the requested delay (zero for a
// non-retryable latest result).
func (r *Recorder) RecordResult(ctx context.Context, obs ResultObservation) {
	if !r.enabled() {
		return
	}
	kind := FoldCollectorKind(obs.CollectorKind)
	state := FoldState(obs.State)
	r.results.Add(ctx, 1, metric.WithAttributeSet(attribute.NewSet(
		attribute.String(telemetrycontract.MetricDimensionCollectorKind, kind),
		attribute.String(telemetrycontract.MetricDimensionState, state),
		attribute.String(telemetrycontract.MetricDimensionFailureClass, r.FoldFailureClass(obs.FailureClass)),
	)))
	retry := obs.RetryAfter
	// Only a retryable latest result may carry a requested delay: a
	// terminal (or other non-retryable) result records 0 even when a
	// status row carried retry_after_seconds > 0.
	if retry < 0 || state != telemetrycontract.ExtensionResultStateRetryable {
		retry = 0
	}
	r.retryAfter.Record(ctx, retry.Seconds(), metric.WithAttributeSet(attribute.NewSet(
		attribute.String(telemetrycontract.MetricDimensionCollectorKind, kind),
	)))
}

// FoldState folds a result state into the closed SDK state set.
func FoldState(value string) string {
	switch value {
	case telemetrycontract.ExtensionResultStateComplete,
		telemetrycontract.ExtensionResultStateUnchanged,
		telemetrycontract.ExtensionResultStatePartial,
		telemetrycontract.ExtensionResultStateRetryable,
		telemetrycontract.ExtensionResultStateTerminal:
		return value
	}
	return telemetrycontract.ExtensionLabelUnknown
}

// FoldStatusClass folds a status class into the closed SDK class set.
func FoldStatusClass(value string) string {
	switch value {
	case telemetrycontract.ExtensionStatusClassProgress,
		telemetrycontract.ExtensionStatusClassWarning,
		telemetrycontract.ExtensionStatusClassFailure,
		telemetrycontract.ExtensionStatusClassComplete:
		return value
	}
	return telemetrycontract.ExtensionLabelUnknown
}

// FoldCollectorKind keeps a manifest-bounded collector kind and folds
// an empty or unpatterned one to unknown.
func FoldCollectorKind(value string) string {
	if value == "" || !extensionFailureClassPattern.MatchString(value) {
		return telemetrycontract.ExtensionLabelUnknown
	}
	return value
}

// FoldFailureClass folds a failure class into its label value: empty
// reads as none, unpatterned values and values past the per-process
// cap read as other, and an admitted class keeps its label for the
// life of the process.
func (r *Recorder) FoldFailureClass(value string) string {
	if value == "" {
		return telemetrycontract.ExtensionFailureClassNone
	}
	if !extensionFailureClassPattern.MatchString(value) {
		return telemetrycontract.ExtensionFailureClassOther
	}
	if r == nil {
		return value
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failureClasses == nil {
		r.failureClasses = make(map[string]struct{})
	}
	if _, ok := r.failureClasses[value]; ok {
		return value
	}
	if len(r.failureClasses) >= telemetrycontract.ComponentExtensionFailureClassCap {
		return telemetrycontract.ExtensionFailureClassOther
	}
	r.failureClasses[value] = struct{}{}
	return value
}
