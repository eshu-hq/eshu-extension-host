// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-extension-host/internal/hosttelemetry"
	"github.com/eshu-hq/eshu-sdk/collector"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// fakeTelemetryRecorder captures every telemetry call serveOne makes.
type fakeTelemetryRecorder struct {
	mu       sync.Mutex
	statuses []hosttelemetry.StatusObservation
	results  []hosttelemetry.ResultObservation
	replays  []*collector.Telemetry
}

func (f *fakeTelemetryRecorder) RecordStatus(_ context.Context, obs hosttelemetry.StatusObservation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, obs)
}

func (f *fakeTelemetryRecorder) RecordResult(_ context.Context, obs hosttelemetry.ResultObservation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results = append(f.results, obs)
}

func (f *fakeTelemetryRecorder) ReplayTelemetry(_ context.Context, delta *collector.Telemetry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replays = append(f.replays, delta)
	return nil
}

// detailedFakeRunner returns scripted outcomes with diagnostics.
type detailedFakeRunner struct {
	mu        sync.Mutex
	contracts [][]byte
	ctxValid  []bool
	outcome   cutovercontract.RunOutcome
	err       error
}

func (d *detailedFakeRunner) RunCollector(ctx context.Context, contract []byte) ([]byte, error) {
	outcome, err := d.RunCollectorDetailed(ctx, contract)
	return outcome.Result, err
}

func (d *detailedFakeRunner) RunCollectorDetailed(ctx context.Context, contract []byte) (cutovercontract.RunOutcome, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.contracts = append(d.contracts, contract)
	d.ctxValid = append(d.ctxValid, trace.SpanContextFromContext(ctx).IsValid())
	return d.outcome, d.err
}

// syncBuffer is a mutex-guarded log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// resultLogLine extracts the one component extension result JSON line.
func resultLogLine(t *testing.T, logs string) map[string]any {
	t.Helper()
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, "component extension result") {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("result log line is not JSON: %v (%s)", err, line)
		}
		return decoded
	}
	t.Fatalf("no component extension result line in logs:\n%s", logs)
	return nil
}

func TestServeOneCompleteRecordsTelemetryAndInfoResultLine(t *testing.T) {
	t.Parallel()
	recorder := &fakeTelemetryRecorder{}
	logs := &syncBuffer{}
	cfg := testConfig()
	cfg.Scopes = "aws"
	cfg.Telemetry = recorder
	cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	result := []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"complete","facts":[],` +
		`"statuses":[{"class":"complete","fact_count":12,"warning_count":2,"source_latency_ms":250}],` +
		`"telemetry":{"counters":[{"name":"eshu_dp_example_total","value":3}]}}`)
	runner := &detailedFakeRunner{outcome: cutovercontract.RunOutcome{
		Result: result,
		Diagnostics: cutovercontract.StderrDiagnostics{
			Seed:       &cutovercontract.SeedFigures{ReadMS: 67, Buckets: 3, Bytes: 303},
			InputLimit: &cutovercontract.InputLimitFigures{InflatedBytes: 10, BudgetBytes: 5, CompressedBytes: 2},
			AWS: &cutovercontract.AWSReadTimings{
				Services: []cutovercontract.AWSServiceReadTiming{{Service: "ec2", DurationMS: 42}},
				Posture:  &cutovercontract.AWSPostureReadFigures{DurationMS: 500, CoveragePages: 4, FindingPages: 9, Rows: 77},
			},
		},
	}}
	plane := &fakePlane{}
	serveOne(context.Background(), cfg, runner, plane, testLease())

	if len(recorder.statuses) != 1 || recorder.statuses[0].FactCount != 12 || recorder.statuses[0].SourceLatencyMS != 250 {
		t.Errorf("statuses = %+v, want one row with fact/latency figures", recorder.statuses)
	}
	if len(recorder.replays) != 1 || len(recorder.replays[0].Counters) != 1 {
		t.Errorf("replays = %+v, want one telemetry delta replayed", recorder.replays)
	}
	if len(recorder.results) != 1 || recorder.results[0].State != "complete" || recorder.results[0].CollectorKind != "aws" {
		t.Fatalf("results = %+v, want one complete/aws result", recorder.results)
	}
	line := resultLogLine(t, logs.String())
	if line["level"] != "INFO" {
		t.Errorf("result line level = %v, want INFO", line["level"])
	}
	if line["extension_status.origin"] != "sdk" || line["extension_status.state"] != "complete" {
		t.Errorf("result line origin/state = %v/%v, want sdk/complete", line["extension_status.origin"], line["extension_status.state"])
	}
	if line["extension_status.nvd_seed_read_ms"] != float64(67) {
		t.Errorf("seed relay missing on complete line: %v", line)
	}
	if _, present := line["extension_status.inflated_bytes"]; present {
		t.Error("input-limit figures relayed on a complete result, want the non-complete gate")
	}
	awsGroup, ok := line["extension_status.aws_service_read_ms"].(map[string]any)
	if !ok || awsGroup["ec2"] != float64(42) {
		t.Errorf("aws service timings = %v, want ec2=42", line["extension_status.aws_service_read_ms"])
	}
	if line["extension_status.aws_posture_duration_ms"] != float64(500) {
		t.Errorf("aws posture relay missing: %v", line)
	}
}

func TestServeOneRetryableSatelliteRecordsWarnAndInputLimitGate(t *testing.T) {
	t.Parallel()
	recorder := &fakeTelemetryRecorder{}
	logs := &syncBuffer{}
	cfg := testConfig()
	cfg.Telemetry = recorder
	cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	result := []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"retryable","facts":[],` +
		`"statuses":[{"class":"failure","failure_class":"input_limit_exceeded","retry_after_seconds":45}]}`)
	runner := &detailedFakeRunner{outcome: cutovercontract.RunOutcome{
		Result: result,
		Diagnostics: cutovercontract.StderrDiagnostics{
			InputLimit: &cutovercontract.InputLimitFigures{InflatedBytes: 100, BudgetBytes: 50, CompressedBytes: 10},
			Seed:       &cutovercontract.SeedFigures{ReadMS: 1, Buckets: 1, Bytes: 1},
		},
	}}
	serveOne(context.Background(), cfg, runner, &fakePlane{}, testLease())

	if len(recorder.results) != 1 || recorder.results[0].State != "retryable" ||
		recorder.results[0].RetryAfter != 45*time.Second {
		t.Fatalf("results = %+v, want one retryable with 45s requested delay", recorder.results)
	}
	line := resultLogLine(t, logs.String())
	if line["level"] != "WARN" {
		t.Errorf("result line level = %v, want WARN", line["level"])
	}
	if line["extension_status.inflated_bytes"] != float64(100) {
		t.Errorf("input-limit relay missing on retryable line: %v", line)
	}
	if _, present := line["extension_status.nvd_seed_read_ms"]; present {
		t.Error("seed figures relayed on a non-complete result, want the complete-only gate")
	}
}

func TestServeOneHostFailureRecordsWarnHostOrigin(t *testing.T) {
	t.Parallel()
	recorder := &fakeTelemetryRecorder{}
	logs := &syncBuffer{}
	cfg := testConfig()
	cfg.Scopes = "aws"
	cfg.Telemetry = recorder
	cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	runner := &detailedFakeRunner{
		err: errors.New("child exploded"),
		outcome: cutovercontract.RunOutcome{Diagnostics: cutovercontract.StderrDiagnostics{
			AWS:   &cutovercontract.AWSReadTimings{Services: []cutovercontract.AWSServiceReadTiming{{Service: "ec2", DurationMS: 1}}},
			Bytes: 128,
		}},
	}
	serveOne(context.Background(), cfg, runner, &fakePlane{}, testLease())

	if len(recorder.results) != 1 || recorder.results[0].State != "retryable" {
		t.Fatalf("results = %+v, want one host retryable verdict", recorder.results)
	}
	if len(recorder.statuses) != 0 || len(recorder.replays) != 0 {
		t.Errorf("host failure recorded statuses/replays, want none")
	}
	line := resultLogLine(t, logs.String())
	if line["level"] != "WARN" || line["extension_status.origin"] != "host" {
		t.Errorf("host line = level %v origin %v, want WARN/host", line["level"], line["extension_status.origin"])
	}
	if _, present := line["extension_status.aws_service_read_ms"]; present {
		t.Error("AWS timings relayed on a host verdict, want SDK-only relay")
	}
}

func TestServeOneMalformedTelemetryStillCommits(t *testing.T) {
	t.Parallel()
	recorder := &fakeTelemetryRecorder{}
	cfg := testConfig()
	cfg.Telemetry = recorder
	result := []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"complete","facts":[],"statuses":[],"telemetry":{"counters":"oops"}}`)
	runner := &detailedFakeRunner{outcome: cutovercontract.RunOutcome{Result: result}}
	plane := &fakePlane{}
	serveOne(context.Background(), cfg, runner, plane, testLease())
	ops := nonHeartbeatOps(plane.ops())
	joined := strings.Join(ops, ",")
	if !strings.Contains(joined, "CommitClaimFacts") || !strings.Contains(joined, "Complete") {
		t.Fatalf("plane ops = %v, want commit+complete despite malformed telemetry", ops)
	}
	if strings.Contains(joined, "FailRetryable") || strings.Contains(joined, "FailTerminal") {
		t.Fatalf("malformed telemetry failed the claim: %v", ops)
	}
	if len(recorder.replays) != 0 {
		t.Errorf("malformed telemetry replayed: %+v", recorder.replays)
	}
	// Paged lane: malformed telemetry is not a framing (terminal) error.
	paged := pagedConfig("collector-sdk/v1alpha3")
	first := []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","facts":[],"statuses":[],"telemetry":{"counters":"oops"}}`)
	got, err := collectPages(context.Background(), paged, &scriptRunner{}, []byte(`{}`), first)
	if err != nil || string(got) != string(first) {
		t.Errorf("paged malformed telemetry = (%q, %v), want passthrough", got, err)
	}
}

func TestServeOneHostileStateIsBoundedInResultLine(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	cfg := testConfig()
	cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	hostile := "retryable api_key=SUPERSECRETVALUE " + strings.Repeat("A", 5000)
	result := []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":` + jsonString(hostile) + `,"facts":[],"statuses":[]}`)
	runner := &detailedFakeRunner{outcome: cutovercontract.RunOutcome{Result: result}}
	serveOne(context.Background(), cfg, runner, &fakePlane{}, testLease())
	line := resultLogLine(t, logs.String())
	if got := line["extension_status.state"]; got != "unknown" {
		t.Errorf("logged state = %v, want folded unknown", got)
	}
	// Scope to the result line itself: the separate claim-failed line
	// intentionally carries the rune-bounded observed state (pre-existing
	// host behavior, pinned by failure tests), but the canonical result
	// line must only ever carry the folded closed-vocabulary value.
	for _, raw := range strings.Split(logs.String(), "\n") {
		if strings.Contains(raw, "component extension result") && strings.Contains(raw, "SUPERSECRETVALUE") {
			t.Error("satellite secret leaked into the result log line via state")
		}
	}
}

func TestStartClaimSpanNilTracerKeepsParentSpan(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	parentCtx, parent := tp.Tracer("test").Start(context.Background(), "parent")
	cfg := testConfig()
	cfg.Tracer = nil
	_, span := startClaimSpan(parentCtx, cfg, testLease())
	span.End()
	if ended := exporter.Ended(); len(ended) != 0 {
		t.Fatalf("nil-tracer span End() ended %d real spans, want 0 (parent must stay open)", len(ended))
	}
	parent.End()
	if ended := exporter.Ended(); len(ended) != 1 || ended[0].Name() != "parent" {
		t.Fatalf("parent span = %v, want it to end only on its own End", ended)
	}
}

// preV050Request mirrors the eshu-sdk/collector@v0.4.1 Request shape
// compiled into pre-v0.5.0 satellites: no trace_context field.
type preV050Request struct {
	ProtocolVersion string          `json:"protocol_version"`
	Claim           preV050Claim    `json:"claim"`
	Contract        preV050Contract `json:"contract"`
	Config          map[string]any  `json:"config,omitempty"`
	Continuation    *struct {
		Cursor string `json:"cursor,omitempty"`
	} `json:"continuation,omitempty"`
}

type preV050Claim struct {
	ComponentID   string `json:"component_id"`
	InstanceID    string `json:"instance_id"`
	CollectorKind string `json:"collector_kind"`
	SourceSystem  string `json:"source_system"`
	Scope         struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"scope"`
	SourceRunID  string            `json:"source_run_id"`
	GenerationID string            `json:"generation_id"`
	WorkItemID   string            `json:"work_item_id"`
	FencingToken string            `json:"fencing_token"`
	Attempt      int               `json:"attempt"`
	Deadline     time.Time         `json:"deadline"`
	ConfigHandle string            `json:"config_handle"`
	ScopeQueries []childScopeQuery `json:"scope_queries,omitempty"`
	ScopeCVEIDs  []string          `json:"scope_cve_ids,omitempty"`
}

type preV050Contract struct {
	ProtocolVersion string `json:"protocol_version"`
	Facts           []any  `json:"facts"`
}

func TestServeOneSpanAndTraceContextGating(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		protocol string
	}{
		{name: "v1alpha1 env only", protocol: "collector-sdk/v1alpha1"},
		{name: "v1alpha2 env only", protocol: "collector-sdk/v1alpha2"},
		{name: "v1alpha3 env only", protocol: "collector-sdk/v1alpha3"},
		{name: "v1alpha4 env only", protocol: "collector-sdk/v1alpha4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exporter := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exporter))
			t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
			cfg := testConfig()
			cfg.SDKProtocol = tc.protocol
			cfg.Tracer = tp.Tracer("test")
			result := []byte(`{"protocol_version":` + jsonString(tc.protocol) + `,"state":"complete","facts":[],"statuses":[]}`)
			runner := &detailedFakeRunner{outcome: cutovercontract.RunOutcome{Result: result}}
			serveOne(context.Background(), cfg, runner, &fakePlane{}, testLease())

			spans := exporter.Ended()
			if len(spans) != 1 || spans[0].Name() != "collector.claimed_run" {
				t.Fatalf("spans = %v, want one collector.claimed_run span", spans)
			}
			if len(runner.ctxValid) == 0 || !runner.ctxValid[0] {
				t.Fatal("runner ctx carried no valid span (env trace propagation would be empty)")
			}
			contract := string(runner.contracts[0])
			if strings.Contains(contract, `"trace_context"`) {
				t.Errorf("trace_context must never ride the wire for %s (contract %s)", tc.protocol, contract)
			}
			// Pre-v0.5.0 satellites strict-decode with
			// DisallowUnknownFields: the request must decode into the
			// v0.4.1 Request shape for every protocol version. Trace
			// propagation is env-only, proven by the valid span in the
			// runner ctx above (adapter.childEnv mints
			// TRACEPARENT/TRACESTATE from it; see adapter tests).
			dec := json.NewDecoder(strings.NewReader(contract))
			dec.DisallowUnknownFields()
			var strict preV050Request
			if err := dec.Decode(&strict); err != nil {
				t.Errorf("strict pre-v0.5.0 decode for %s: %v (contract %s)", tc.protocol, err, contract)
			}
			if strict.ProtocolVersion != tc.protocol {
				t.Errorf("strict protocol = %q, want %q", strict.ProtocolVersion, tc.protocol)
			}
		})
	}
}

func TestMergeDiagnosticsPagesAndVerdict(t *testing.T) {
	t.Parallel()
	dst := cutovercontract.StderrDiagnostics{
		AWS: &cutovercontract.AWSReadTimings{
			Services: []cutovercontract.AWSServiceReadTiming{{Service: "ec2", DurationMS: 10}},
			Posture:  &cutovercontract.AWSPostureReadFigures{DurationMS: 100, Rows: 1},
		},
		Bytes: 10,
	}
	src := cutovercontract.StderrDiagnostics{
		InputLimit: &cutovercontract.InputLimitFigures{InflatedBytes: 5},
		Seed:       &cutovercontract.SeedFigures{ReadMS: 2},
		AWS: &cutovercontract.AWSReadTimings{
			Services:       []cutovercontract.AWSServiceReadTiming{{Service: "ec2", DurationMS: 5}, {Service: "s3", DurationMS: 7}},
			Posture:        &cutovercontract.AWSPostureReadFigures{DurationMS: 50, CoveragePages: 2},
			DroppedRecords: 3,
			Truncated:      true,
		},
		Bytes: 5,
	}
	merged := mergeDiagnostics(dst, src, false)
	if merged.Bytes != 15 || !merged.AWS.Truncated {
		t.Errorf("merged bytes/aws-truncated = %d/%v, want 15/true", merged.Bytes, merged.AWS.Truncated)
	}
	if len(merged.AWS.Services) != 2 || merged.AWS.Services[0].DurationMS != 15 ||
		merged.AWS.Posture.DurationMS != 150 || merged.AWS.Posture.CoveragePages != 2 ||
		merged.AWS.DroppedRecords != 3 {
		t.Errorf("merged AWS = %+v, want summed services/posture/dropped", merged.AWS)
	}
	if merged.InputLimit == nil || merged.Seed == nil {
		t.Error("merged figures lost input-limit/seed from later page")
	}
	verdict := mergeDiagnostics(dst, src, true)
	if verdict.Bytes != 5 || verdict.AWS.DroppedRecords != 3 {
		t.Errorf("verdict merge = %+v, want src only", verdict)
	}
	if cloned := cutovercontract.MergeAWSReadTimings(nil, src.AWS); cloned == nil || cloned.Posture == nil || len(cloned.Services) != 2 {
		t.Errorf("MergeAWSReadTimings into nil = %+v, want clone", cloned)
	}
	saturated := cutovercontract.MergeAWSReadTimings(
		&cutovercontract.AWSReadTimings{Services: []cutovercontract.AWSServiceReadTiming{{Service: "ec2", DurationMS: 1 << 62}}},
		&cutovercontract.AWSReadTimings{Services: []cutovercontract.AWSServiceReadTiming{{Service: "ec2", DurationMS: 1 << 62}}},
	)
	if saturated.Services[0].DurationMS != 1<<63-1 {
		t.Error("MergeAWSReadTimings did not saturate")
	}
}

func TestAggregateTelemetryHistogramsAndConflicts(t *testing.T) {
	t.Parallel()
	base := &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_h", Bounds: []float64{1, 2}, BucketCounts: []uint64{1, 2, 3}, Count: 6, Sum: 7,
	}}}
	agg := aggregateTelemetry(base, &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_h", Bounds: []float64{1, 2}, BucketCounts: []uint64{10, 20, 30}, Count: 60, Sum: 70,
	}}})
	if agg.Histograms[0].Count != 66 || agg.Histograms[0].BucketCounts[1] != 22 || agg.Histograms[0].Sum != 77 {
		t.Fatalf("histogram merge = %+v, want counts summed", agg.Histograms[0])
	}
	conflict := aggregateTelemetry(agg, &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_h", Bounds: []float64{9}, BucketCounts: []uint64{1, 1}, Count: 2, Sum: 1,
	}}})
	if len(conflict.Histograms) != 1 || conflict.Histograms[0].Count != 66 {
		t.Errorf("conflicting-bounds series not dropped: %+v", conflict.Histograms)
	}
	newSeries := aggregateTelemetry(agg, &collector.Telemetry{Histograms: []collector.HistogramDelta{{
		Name: "eshu_dp_other", Bounds: []float64{1}, BucketCounts: []uint64{1, 1}, Count: 2, Sum: 1,
	}}})
	if len(newSeries.Histograms) != 2 {
		t.Errorf("new histogram series not appended: %+v", newSeries.Histograms)
	}
	if aggregateTelemetry(nil, nil) != nil {
		t.Error("aggregateTelemetry(nil, nil) != nil")
	}
	if telemetryJSON(nil) != nil || telemetryJSON(&collector.Telemetry{}) != nil {
		t.Error("telemetryJSON of empty aggregate != nil")
	}
}

func TestCollectPagesAggregatesTelemetryAcrossPages(t *testing.T) {
	t.Parallel()
	cfg := pagedConfig("collector-sdk/v1alpha3")
	telemetry := func(v int) string {
		return `"telemetry":{"counters":[{"name":"eshu_dp_example_total","labels":{"outcome":"ok"},"value":` + itoa(v) + `}]}`
	}
	first := []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","facts":[{"kind":"a","schema_version":"v1"}],"statuses":[],` +
		`"page":{"cursor":"c1","more":true,"page_index":0,"total_facts":2},` + telemetry(3) + `}`)
	second := []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","facts":[{"kind":"b","schema_version":"v1"}],"statuses":[],` +
		`"page":{"more":false,"page_index":1,"total_facts":2},` + telemetry(4) + `}`)
	runner := &scriptRunner{answers: []scriptAnswer{{result: second}}}
	got, err := collectPages(context.Background(), cfg, runner, contractFor(cfg, testLease()), first)
	if err != nil {
		t.Fatalf("collectPages: %v", err)
	}
	var decoded struct {
		Telemetry *collector.Telemetry `json:"telemetry"`
	}
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("decode assembled: %v", err)
	}
	if decoded.Telemetry == nil || len(decoded.Telemetry.Counters) != 1 || decoded.Telemetry.Counters[0].Value != 7 {
		t.Fatalf("assembled telemetry = %+v, want one counter summed to 7", decoded.Telemetry)
	}
}
