// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/hosttelemetry"
	"github.com/eshu-hq/eshu-extension-host/internal/worker"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/prometheus/client_golang/prometheus"
)

// hostTelemetry bundles the OTEL service runtime with the
// component-extension recorder built on its meter. Nil-safe methods
// let tests and dark wiring paths share one shape.
type hostTelemetry struct {
	runtime  *sdkotel.ServiceRuntime
	recorder *hosttelemetry.Recorder
}

// bootstrapTelemetry initializes the canonical OTEL service runtime
// (service_name extension-host, namespace eshu), registers the six
// component-extension instruments plus the three pre-existing
// extension_host_* gauges on the runtime's private registry, and
// returns the bundle. The image contract pins the gauge text:
// extension_host_claims_enabled renders as a bare gauge sample.
func bootstrapTelemetry(ctx context.Context, stderr io.Writer, buildVersion string, claimsEnabled bool, startedAt time.Time) (*hostTelemetry, error) {
	rt, err := sdkotel.BootstrapService(ctx, sdkotel.ServiceConfig{
		ServiceName:      "extension-host",
		ServiceNamespace: "eshu",
		ServiceVersion:   buildVersion,
		LogWriter:        stderr,
	})
	if err != nil {
		return nil, fmt.Errorf("bootstrap telemetry: %w", err)
	}
	recorder, err := hosttelemetry.NewRecorder(rt.Meter(""))
	if err != nil {
		_ = rt.Shutdown(ctx)
		return nil, fmt.Errorf("register component extension telemetry: %w", err)
	}
	buildInfo := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "extension_host_build_info",
		Help: "Stamped build version.",
	}, []string{"version"})
	buildInfo.WithLabelValues(buildVersion).Set(1)
	claimsGauge := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "extension_host_claims_enabled",
		Help: "Whether the claim flow is enabled.",
	})
	claimsGauge.Set(float64(claimsBit(claimsEnabled)))
	uptime := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "extension_host_uptime_seconds",
		Help: "Seconds since process start.",
	}, func() float64 {
		seconds := time.Since(startedAt).Seconds()
		if seconds < 0 {
			return 0
		}
		return seconds
	})
	for _, collector := range []prometheus.Collector{buildInfo, claimsGauge, uptime} {
		if err := rt.Registry.Register(collector); err != nil {
			_ = rt.Shutdown(ctx)
			return nil, fmt.Errorf("register extension_host gauge: %w", err)
		}
	}
	return &hostTelemetry{runtime: rt, recorder: recorder}, nil
}

// logger returns the canonical JSON logger, or nil when unbootstrapped.
func (t *hostTelemetry) logger() *slog.Logger {
	if t == nil || t.runtime == nil {
		return nil
	}
	return t.runtime.Logger
}

// metricsHandler returns the /metrics handler over the private
// registry, or nil when unbootstrapped.
func (t *hostTelemetry) metricsHandler() http.Handler {
	if t == nil || t.runtime == nil {
		return nil
	}
	return t.runtime.MetricsHandler()
}

// applyTo wires the recorder and tracer into one worker config. A nil
// bundle leaves the config untouched (nil recorder/tracer record and
// span nothing).
func (t *hostTelemetry) applyTo(wcfg *worker.Config) {
	if t == nil || t.runtime == nil {
		return
	}
	wcfg.Telemetry = t.recorder
	wcfg.Tracer = t.runtime.Tracer("")
}

// shutdown flushes the OTEL providers. Nil-safe.
func (t *hostTelemetry) shutdown(ctx context.Context) {
	if t == nil || t.runtime == nil {
		return
	}
	_ = t.runtime.Shutdown(ctx)
}
