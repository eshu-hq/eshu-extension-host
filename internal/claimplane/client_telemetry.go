// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package claimplane

import (
	"net/http"
	"time"

	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
)

// newTelemetryHTTPClient builds the claim-plane HTTP client with W3C
// TraceContext + Baggage propagation and client spans via
// eshu-sdk/otel. A configured base transport is wrapped, never
// replaced, so deploy-time transport tuning keeps applying under the
// telemetry layer.
func newTelemetryHTTPClient(base http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: sdkotel.NewHTTPTransport(base),
	}
}
