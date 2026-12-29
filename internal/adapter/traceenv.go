// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import (
	"context"
	"strings"

	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
)

// otlpEnvPrefix names the OTLP exporter environment family the child
// collector may inherit so its own BootstrapCollector can export
// spans to the same endpoint as the host.
const otlpEnvPrefix = "OTEL_EXPORTER_OTLP_"

// childEnv builds the environment for one collector child process:
//
//   - host scrub names (ScrubEnv, e.g. GitHub App credentials) are
//     always withheld;
//   - inherited TRACEPARENT/TRACESTATE are dropped and replaced with
//     the active span's W3C context from ctx when one is valid, so
//     every protocol version (including v1alpha1/v1alpha2 children
//     whose strict decoders reject a trace_context JSON field) can
//     join the host trace through the environment;
//   - sensitive OTLP header variables (any OTEL_EXPORTER_OTLP_* name
//     containing HEADERS) are withheld unless AllowOTLPHeaders is
//     explicitly configured, because they commonly carry bearer
//     credentials a short-lived child does not need by default;
//   - every other variable, including the remaining
//     OTEL_EXPORTER_OTLP_* endpoint/protocol/insecure/timeout family,
//     passes through exactly as before.
func (r ProcessRunner) childEnv(ctx context.Context, environ []string) []string {
	kept := scrubbedEnviron(environ, r.ScrubEnv)
	out := make([]string, 0, len(kept)+2)
	for _, entry := range kept {
		name, _, _ := strings.Cut(entry, "=")
		switch {
		case name == "TRACEPARENT" || name == "TRACESTATE":
			// Replaced below from the active span, never inherited stale.
			continue
		case isOTLPHeadersEnv(name) && !r.AllowOTLPHeaders:
			continue
		}
		out = append(out, entry)
	}
	if tc := sdkotel.InjectTraceContext(ctx); tc != nil {
		out = append(out, "TRACEPARENT="+tc.Traceparent)
		if tc.Tracestate != "" {
			out = append(out, "TRACESTATE="+tc.Tracestate)
		}
	}
	return out
}

// isOTLPHeadersEnv reports whether name is an OTLP headers variable
// (generic or per-signal), which carries sensitive header material.
func isOTLPHeadersEnv(name string) bool {
	return strings.HasPrefix(name, otlpEnvPrefix) && strings.Contains(name, "HEADERS")
}
