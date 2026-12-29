// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package claimplane

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// TestClaimNextPropagatesTraceparent proves outbound claim-plane calls
// carry the active span's W3C traceparent (and the global propagator's
// tracestate slot) alongside the pinned protocol headers.
func TestClaimNextPropagatesTraceparent(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})

	var gotTraceparent, gotProtocol string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceparent = r.Header.Get("Traceparent")
		gotProtocol = r.Header.Get(protocolVersionHeader)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"not_found","message":"empty"}`)
	}))
	defer server.Close()

	client, err := NewClient(Config{
		BaseURL:             server.URL,
		ProducerID:          "test-producer",
		ProducerVersion:     "v0.1.0",
		CollectorInstanceID: "test-instance",
		Scopes:              []string{"component"},
		Grants:              &StaticGrants{Grants: []Grant{{ProducerID: "test-producer"}}},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx, span := otel.Tracer("test").Start(context.Background(), "collector.claimed_run")
	defer span.End()
	_, found, err := client.ClaimNext(ctx, cutovercontract.ClaimRequest{
		Selector: cutovercontract.ClaimSelector{
			CollectorKind:       "component",
			CollectorInstanceID: "test-instance",
			OwnerID:             "test-producer",
			ClaimID:             "claim-1",
		},
		LeaseTTL: time.Minute,
	})
	if err != nil || found {
		t.Fatalf("ClaimNext = (found %v, err %v), want empty queue", found, err)
	}
	wantTraceID := span.SpanContext().TraceID().String()
	if !strings.Contains(gotTraceparent, wantTraceID) {
		t.Errorf("Traceparent header = %q, want it to carry span trace %s", gotTraceparent, wantTraceID)
	}
	if gotProtocol != protocolVersion {
		t.Errorf("protocol header = %q, want %q (pinned headers preserved)", gotProtocol, protocolVersion)
	}
}

// TestNewClientUsesTelemetryTransport pins the transport wiring: the
// default client never rides the bare http.DefaultTransport.
func TestNewClientUsesTelemetryTransport(t *testing.T) {
	t.Parallel()
	client, err := NewClient(Config{
		BaseURL:             "https://plane.internal",
		ProducerID:          "p",
		ProducerVersion:     "v1",
		CollectorInstanceID: "i",
		Scopes:              []string{"component"},
		Grants:              &StaticGrants{Grants: []Grant{{ProducerID: "p"}}},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if client.http.Transport == nil {
		t.Fatal("http transport is nil (bare default), want the telemetry transport")
	}
	if client.http.Transport == http.DefaultTransport {
		t.Fatal("http transport is http.DefaultTransport, want the otelhttp-wrapped transport")
	}
}
