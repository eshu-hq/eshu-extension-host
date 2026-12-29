// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import (
	"context"
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// The detailed runner satisfies the seam upgrade the worker asserts for.
var _ cutovercontract.DetailedRunner = ProcessRunner{}

func TestRunCollectorDetailedRelaysAWSAndTraceEnv(t *testing.T) {
	t.Parallel()
	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	ctx, span := tp.Tracer("test").Start(context.Background(), "collector.claimed_run")
	defer span.End()

	script := `cat >/dev/null; ` +
		`printf '%s\n' '{"msg":"service read","service":"ec2","duration_ms":42}' >&2; ` +
		`printf '{"ok":true,"tp":"%s"}' "$TRACEPARENT"`
	r := ProcessRunner{Path: "sh", Args: []string{"-c", script}, CollectorKind: "aws"}
	outcome, err := r.RunCollectorDetailed(ctx, []byte(`{"claim":"c1"}`))
	if err != nil {
		t.Fatalf("RunCollectorDetailed: %v", err)
	}
	if outcome.Diagnostics.AWS == nil || len(outcome.Diagnostics.AWS.Services) != 1 ||
		outcome.Diagnostics.AWS.Services[0].DurationMS != 42 {
		t.Fatalf("AWS diagnostics = %+v, want ec2/42", outcome.Diagnostics.AWS)
	}
	if !strings.Contains(string(outcome.Result), span.SpanContext().TraceID().String()) {
		t.Errorf("child did not observe host TRACEPARENT: result = %s", outcome.Result)
	}
	if outcome.Diagnostics.Bytes <= 0 {
		t.Error("diagnostics Bytes = 0, want captured stderr byte count")
	}
}

func TestRunCollectorDetailedSkipsScannerForNonAWSKind(t *testing.T) {
	t.Parallel()
	script := `printf '%s\n' '{"msg":"service read","service":"ec2","duration_ms":42}' >&2; printf '{"ok":true}'`
	r := ProcessRunner{Path: "sh", Args: []string{"-c", script}, CollectorKind: "git"}
	outcome, err := r.RunCollectorDetailed(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatalf("RunCollectorDetailed: %v", err)
	}
	if outcome.Diagnostics.AWS != nil {
		t.Errorf("AWS diagnostics = %+v for non-aws kind, want nil (scanner never allocated)", outcome.Diagnostics.AWS)
	}
}

func TestRunCollectorDetailedFailureCarriesDiagnostics(t *testing.T) {
	t.Parallel()
	script := `printf '%s\n' '{"inflated_bytes":100,"budget_bytes":50,"compressed_bytes":10}' >&2; printf 'boom token=supersecretvalue\n' >&2; exit 3`
	r := ProcessRunner{Path: "sh", Args: []string{"-c", script}}
	outcome, err := r.RunCollectorDetailed(context.Background(), []byte(`{}`))
	if err == nil {
		t.Fatal("RunCollectorDetailed = nil error for exit 3")
	}
	if strings.Contains(err.Error(), "supersecretvalue") {
		t.Errorf("failure error leaked secret: %v", err)
	}
	if outcome.Diagnostics.InputLimit == nil || outcome.Diagnostics.InputLimit.InflatedBytes != 100 {
		t.Errorf("InputLimit = %+v, want inflated 100 relayed on failure", outcome.Diagnostics.InputLimit)
	}
}
