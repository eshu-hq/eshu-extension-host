// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import (
	"context"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// envMap flattens KEY=VALUE entries for assertions.
func envMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		k, v, _ := strings.Cut(entry, "=")
		out[k] = v
	}
	return out
}

func TestChildEnvPassesTraceAndAllowlistedOTLP(t *testing.T) {
	t.Parallel()
	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	ctx, span := tp.Tracer("test").Start(context.Background(), "collector.claimed_run")
	defer span.End()

	environ := []string{
		"PATH=/usr/bin",
		"TRACEPARENT=00-stale-stale-00",
		"OTEL_EXPORTER_OTLP_ENDPOINT=https://otlp.example:4318",
		"OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf",
		"OTEL_EXPORTER_OTLP_HEADERS=authorization=Bearer secret-token",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS=x-key=secret",
		"ESHU_GITHUB_APP_PRIVATE_KEY=host-secret",
		"OTEL_SERVICE_NAME=extension-host",
	}
	runner := ProcessRunner{ScrubEnv: []string{"ESHU_GITHUB_APP_PRIVATE_KEY"}}
	got := envMap(runner.childEnv(ctx, environ))

	wantTrace := span.SpanContext().TraceID().String()
	if tp := got["TRACEPARENT"]; !strings.Contains(tp, wantTrace) {
		t.Errorf("TRACEPARENT = %q, want it to carry span trace %s", tp, wantTrace)
	}
	if got["OTEL_EXPORTER_OTLP_ENDPOINT"] != "https://otlp.example:4318" {
		t.Errorf("OTLP endpoint not passed through: %v", got)
	}
	if _, leaked := got["OTEL_EXPORTER_OTLP_HEADERS"]; leaked {
		t.Error("OTEL_EXPORTER_OTLP_HEADERS leaked to child without explicit opt-in")
	}
	if _, leaked := got["OTEL_EXPORTER_OTLP_TRACES_HEADERS"]; leaked {
		t.Error("OTEL_EXPORTER_OTLP_TRACES_HEADERS leaked to child without explicit opt-in")
	}
	if _, leaked := got["ESHU_GITHUB_APP_PRIVATE_KEY"]; leaked {
		t.Error("scrubbed host secret leaked to child")
	}
	if got["PATH"] != "/usr/bin" {
		t.Error("ordinary env (PATH) not preserved")
	}
}

func TestChildEnvPropagatesTraceStateFromSpanContext(t *testing.T) {
	t.Parallel()
	ts, err := trace.ParseTraceState("eshu=active,vendor=1")
	if err != nil {
		t.Fatalf("ParseTraceState: %v", err)
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{0x4b, 0xf9, 0x2f, 0x35, 0x77, 0xb3, 0x4d, 0xa6, 0xa3, 0xce, 0x92, 0x9d, 0x0e, 0x0e, 0x47, 0x36},
		SpanID:     trace.SpanID{0x00, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7},
		TraceFlags: trace.FlagsSampled,
		TraceState: ts,
		Remote:     true,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)
	runner := ProcessRunner{}
	got := envMap(runner.childEnv(ctx, []string{"TRACESTATE=stale=1"}))
	if !strings.Contains(got["TRACEPARENT"], sc.TraceID().String()) {
		t.Errorf("TRACEPARENT = %q, want trace %s", got["TRACEPARENT"], sc.TraceID())
	}
	if got["TRACESTATE"] != "eshu=active,vendor=1" {
		t.Errorf("TRACESTATE = %q, want span tracestate (env-only propagation)", got["TRACESTATE"])
	}
}

func TestChildEnvAllowsOTLPHeadersOnlyWhenConfigured(t *testing.T) {
	t.Parallel()
	runner := ProcessRunner{AllowOTLPHeaders: true}
	got := envMap(runner.childEnv(context.Background(), []string{
		"OTEL_EXPORTER_OTLP_HEADERS=authorization=Bearer configured",
	}))
	if got["OTEL_EXPORTER_OTLP_HEADERS"] == "" {
		t.Error("explicitly configured OTLP headers were dropped")
	}
	if _, present := got["TRACEPARENT"]; present {
		t.Error("TRACEPARENT set without an active span")
	}
}

func TestChildEnvDropsStaleTraceWithoutSpan(t *testing.T) {
	t.Parallel()
	runner := ProcessRunner{}
	got := envMap(runner.childEnv(context.Background(), []string{
		"TRACEPARENT=00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01",
		"TRACESTATE=stale=1",
	}))
	if _, present := got["TRACEPARENT"]; present {
		t.Error("stale inherited TRACEPARENT passed to child")
	}
	if _, present := got["TRACESTATE"]; present {
		t.Error("stale inherited TRACESTATE passed to child")
	}
}
