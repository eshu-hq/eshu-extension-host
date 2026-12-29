// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-extension-host/internal/hosttelemetry"
	"github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// TelemetryRecorder is the host telemetry seam the worker records
// claim outcomes through: validated SDK status rows, one result per
// claim, and cumulative replay of satellite telemetry deltas.
// hosttelemetry.Recorder is the production implementation. A nil
// recorder records nothing and never fails a claim.
type TelemetryRecorder interface {
	RecordStatus(ctx context.Context, observation hosttelemetry.StatusObservation)
	RecordResult(ctx context.Context, observation hosttelemetry.ResultObservation)
	ReplayTelemetry(ctx context.Context, delta *collector.Telemetry) error
}

// claimResultRecord is the one per-claim observability record: an SDK
// result (origin sdk, satellite state) or a host verdict (origin
// host, applied retryable/terminal state), with the parsed satellite
// result when one was decoded and the stderr diagnostics its calls
// produced.
type claimResultRecord struct {
	origin       string
	state        string
	failureClass string
	retryAfter   time.Duration
	parsed       *satelliteResult
	diagnostics  cutovercontract.StderrDiagnostics
}

// startClaimSpan opens the collector.claimed_run span for one held
// claim when a tracer is wired. Attributes are bounded host values
// only (collector kind, source system, attempt).
func startClaimSpan(ctx context.Context, cfg Config, lease cutovercontract.Lease) (context.Context, trace.Span) {
	tracer := cfg.Tracer
	if tracer == nil {
		// No-op span: End is safe and the inherited span context still
		// propagates. Never return the caller's own span here, because
		// serveOne unconditionally Ends what this returns.
		tracer = noop.NewTracerProvider().Tracer("extension-host/noop")
	}
	return tracer.Start(ctx, telemetrycontract.SpanCollectorClaimedRun,
		trace.WithAttributes(
			attribute.String(telemetrycontract.MetricDimensionCollectorKind, hosttelemetry.FoldCollectorKind(cfg.Scopes)),
			attribute.String("source_system", boundResultState(lease.SourceSystem)),
			attribute.Int("attempt", lease.Attempt),
		))
}

// protocolAdmitsTraceContext reports whether the child JSON request
// may carry trace_context. The SDK gates the field to v1alpha3 and
// v1alpha4: strict v1alpha1/v1alpha2 decoders reject it, so those
// children receive trace context only through TRACEPARENT/TRACESTATE
// environment variables (adapter.childEnv).
func protocolAdmitsTraceContext(protocol string) bool {
	return protocol == collector.ProtocolVersionV1Alpha3 ||
		protocol == collector.ProtocolVersionV1Alpha4
}

// traceContextFor returns the W3C trace context to embed in one child
// request, or nil when the protocol does not admit the field or no
// valid span is active.
func traceContextFor(ctx context.Context, cfg Config) *collector.TraceContext {
	if !protocolAdmitsTraceContext(cfg.protocolVersion()) {
		return nil
	}
	return sdkotel.InjectTraceContext(ctx)
}

// runDetailed invokes the runner through the detailed seam when it
// implements it, falling back to the plain runner otherwise.
func runDetailed(ctx context.Context, runner cutovercontract.Runner, contract []byte) (cutovercontract.RunOutcome, error) {
	if detailed, ok := runner.(cutovercontract.DetailedRunner); ok {
		return detailed.RunCollectorDetailed(ctx, contract)
	}
	result, err := runner.RunCollector(ctx, contract)
	return cutovercontract.RunOutcome{Result: result}, err
}

// mergeDiagnostics folds one page call's diagnostics into the running
// aggregate. AWS timings sum across pages; input-limit and seed
// figures keep the last page that carried them; byte bounds sum and
// truncation ORs. A verdict page replaces the aggregate whole (the
// caller passes verdict=true): its figures are its own, never an
// earlier page's.
func mergeDiagnostics(dst, src cutovercontract.StderrDiagnostics, verdict bool) cutovercontract.StderrDiagnostics {
	if verdict {
		return src
	}
	if src.InputLimit != nil {
		dst.InputLimit = src.InputLimit
	}
	if src.Seed != nil {
		dst.Seed = src.Seed
	}
	dst.AWS = mergeAWS(dst.AWS, src.AWS)
	dst.Bytes += src.Bytes
	dst.Truncated = dst.Truncated || src.Truncated
	return dst
}

// mergeAWS sums two AWS timing aggregates with saturation.
func mergeAWS(dst, src *cutovercontract.AWSReadTimings) *cutovercontract.AWSReadTimings {
	if src == nil {
		return dst
	}
	if dst == nil {
		clone := *src
		if src.Posture != nil {
			p := *src.Posture
			clone.Posture = &p
		}
		clone.Services = append([]cutovercontract.AWSServiceReadTiming(nil), src.Services...)
		return &clone
	}
	totals := make(map[string]int64, len(dst.Services)+len(src.Services))
	for _, e := range dst.Services {
		totals[e.Service] = saturatingAdd(totals[e.Service], e.DurationMS)
	}
	for _, e := range src.Services {
		totals[e.Service] = saturatingAdd(totals[e.Service], e.DurationMS)
	}
	merged := &cutovercontract.AWSReadTimings{
		DroppedRecords: saturatingAdd(dst.DroppedRecords, src.DroppedRecords),
		Truncated:      dst.Truncated || src.Truncated,
	}
	names := make([]string, 0, len(totals))
	for name := range totals {
		names = append(names, name)
	}
	sortStrings(names)
	for _, name := range names {
		merged.Services = append(merged.Services, cutovercontract.AWSServiceReadTiming{Service: name, DurationMS: totals[name]})
	}
	if dst.Posture != nil || src.Posture != nil {
		p := &cutovercontract.AWSPostureReadFigures{}
		if dst.Posture != nil {
			*p = *dst.Posture
		}
		if src.Posture != nil {
			p.DurationMS = saturatingAdd(p.DurationMS, src.Posture.DurationMS)
			p.CoveragePages = saturatingAdd(p.CoveragePages, src.Posture.CoveragePages)
			p.FindingPages = saturatingAdd(p.FindingPages, src.Posture.FindingPages)
			p.Rows = saturatingAdd(p.Rows, src.Posture.Rows)
		}
		merged.Posture = p
	}
	return merged
}

// recordClaimResult emits the one per-claim observability record:
// status-row metrics and telemetry replay for a decoded satellite
// result, the result metric, and the canonical "component extension
// result" log line (INFO for complete/unchanged/partial, WARN for
// retryable/terminal and every host verdict). Stderr figure gates
// mirror core: input-limit only on SDK results whose final state is
// not complete/unchanged, seed only on SDK complete, AWS timings
// only on SDK results for the aws kind. It never fails a claim.
func recordClaimResult(ctx context.Context, cfg Config, record claimResultRecord) {
	kind := cfg.Scopes
	facts, warnings, latencyMS, partial, requested := 0, 0, 0, false, 0
	statusCount := 0
	if record.parsed != nil {
		statusCount = len(record.parsed.Statuses)
		for _, status := range record.parsed.Statuses {
			facts += status.FactCount
			warnings += status.WarningCount
			latencyMS = max(latencyMS, status.SourceLatencyMS)
			requested = max(requested, status.RetryAfterSeconds)
			partial = partial || status.Partial
			if cfg.Telemetry != nil {
				cfg.Telemetry.RecordStatus(ctx, hosttelemetry.StatusObservation{
					CollectorKind: kind, State: record.parsed.State, StatusClass: status.Class,
					FailureClass: status.FailureClass, FactCount: status.FactCount,
					WarningCount: status.WarningCount, SourceLatencyMS: status.SourceLatencyMS,
				})
			}
		}
		if cfg.Telemetry != nil {
			if delta := record.parsed.telemetryDelta(); delta != nil {
				// Replay is best-effort telemetry: an invalid delta is dropped
				// by validation inside the recorder and never fails the claim.
				_ = cfg.Telemetry.ReplayTelemetry(ctx, delta)
			}
		}
	}
	retryAfter := min(max(record.retryAfter, 0), maxClaimRetryDelay)
	if cfg.Telemetry != nil {
		cfg.Telemetry.RecordResult(ctx, hosttelemetry.ResultObservation{
			CollectorKind: kind, State: record.state,
			FailureClass: record.failureClass, RetryAfter: retryAfter,
		})
	}
	if cfg.Logger == nil {
		return
	}
	level := slog.LevelInfo
	switch record.state {
	case "complete", "unchanged", "partial":
	default:
		level = slog.LevelWarn
	}
	if record.origin == telemetrycontract.ExtensionStatusOriginHost {
		level = slog.LevelWarn
	}
	if !cfg.Logger.Enabled(ctx, level) {
		return
	}
	attrs := make([]slog.Attr, 0, 24)
	attrs = append(attrs,
		slog.String(telemetrycontract.LogKeyCollectorKind, kind),
		slog.String(telemetrycontract.LogKeyFailureClass, record.failureClass),
		slog.String(telemetrycontract.LogKeyExtensionStatusOrigin, record.origin),
		slog.String(telemetrycontract.LogKeyExtensionStatusState, hosttelemetry.FoldState(record.state)),
		slog.Int(telemetrycontract.LogKeyExtensionStatusCount, statusCount),
		slog.Int(telemetrycontract.LogKeyExtensionStatusFactCount, facts),
		slog.Int(telemetrycontract.LogKeyExtensionStatusWarningCount, warnings),
		slog.Int(telemetrycontract.LogKeyExtensionStatusSourceLatencyMS, latencyMS),
		slog.Bool(telemetrycontract.LogKeyExtensionStatusPartial, partial),
		slog.Float64(telemetrycontract.LogKeyExtensionStatusRetryAfterSeconds, retryAfter.Seconds()),
		slog.Int(telemetrycontract.LogKeyExtensionStatusRetryAfterRequestedSeconds, requested),
	)
	diag := record.diagnostics
	sdkOrigin := record.origin == telemetrycontract.ExtensionStatusOriginSDK
	if sdkOrigin && record.state != "complete" && record.state != "unchanged" && diag.InputLimit != nil {
		attrs = append(attrs,
			slog.Int64(telemetrycontract.LogKeyExtensionStatusInflatedBytes, diag.InputLimit.InflatedBytes),
			slog.Int64(telemetrycontract.LogKeyExtensionStatusBudgetBytes, diag.InputLimit.BudgetBytes),
			slog.Int64(telemetrycontract.LogKeyExtensionStatusCompressedBytes, diag.InputLimit.CompressedBytes),
		)
	}
	if sdkOrigin && record.state == "complete" && diag.Seed != nil {
		attrs = append(attrs,
			slog.Int64(telemetrycontract.LogKeyExtensionStatusSeedReadMS, diag.Seed.ReadMS),
			slog.Int64(telemetrycontract.LogKeyExtensionStatusSeedBuckets, diag.Seed.Buckets),
			slog.Int64(telemetrycontract.LogKeyExtensionStatusSeedBytes, diag.Seed.Bytes),
		)
	}
	if sdkOrigin && kind == "aws" && diag.AWS != nil {
		if len(diag.AWS.Services) > 0 {
			serviceAttrs := make([]slog.Attr, 0, len(diag.AWS.Services))
			for _, svc := range diag.AWS.Services {
				serviceAttrs = append(serviceAttrs, slog.Int64(svc.Service, svc.DurationMS))
			}
			attrs = append(attrs, slog.GroupAttrs(telemetrycontract.LogKeyExtensionStatusAWSServiceReadMS, serviceAttrs...))
		}
		if p := diag.AWS.Posture; p != nil {
			attrs = append(attrs,
				slog.Int64(telemetrycontract.LogKeyExtensionStatusAWSPostureDurationMS, p.DurationMS),
				slog.Int64(telemetrycontract.LogKeyExtensionStatusAWSPostureCoveragePages, p.CoveragePages),
				slog.Int64(telemetrycontract.LogKeyExtensionStatusAWSPostureFindingPages, p.FindingPages),
				slog.Int64(telemetrycontract.LogKeyExtensionStatusAWSPostureRows, p.Rows),
			)
		}
		if diag.AWS.DroppedRecords > 0 {
			attrs = append(attrs, slog.Int64(telemetrycontract.LogKeyExtensionStatusAWSTimingRecordsDropped, diag.AWS.DroppedRecords))
		}
		if diag.AWS.Truncated {
			attrs = append(attrs, slog.Bool(telemetrycontract.LogKeyExtensionStatusAWSTimingsTruncated, true))
		}
	}
	cfg.Logger.LogAttrs(ctx, level, "component extension result", attrs...)
}
