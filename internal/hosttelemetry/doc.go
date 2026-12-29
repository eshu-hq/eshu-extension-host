// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Package hosttelemetry records the component-extension observability
// family for the standalone extension host: the six
// eshu_dp_component_extension_* instruments (results, status records,
// reported facts and warnings, source latency, retry-after) with
// closed-cardinality label folding, cumulative replay of validated
// collector.Result.Telemetry deltas onto the host meter provider
// under class-based label filtering, and a per-reason replay drop
// counter. Label vocabularies come from
// runtimecontract/telemetrycontract so this host and Eshu core fold
// identically. No label ever carries a scope id, instance id, work
// item id, URL, credential, or payload content.
package hosttelemetry
