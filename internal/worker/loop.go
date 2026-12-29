// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-extension-host/internal/registry"
	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
)

// childRequest is the full extension request handed to the collector
// child on stdin. Field names mirror the in-tree extensionhost.Request
// the artifact decodes (eshu go/internal/collector/extensionhost): the
// collector artifact owns the input schema, so this struct tracks it
// field-for-field and the adapter validates the result, never this
// input. The fencing token rides decimal — the child parses base-10.
type childRequest struct {
	ProtocolVersion string        `json:"protocol_version"`
	Claim           childClaim    `json:"claim"`
	Contract        childContract `json:"contract"`
	// Config is the opaque deploy-pinned extension config cloned per
	// claim. It mirrors the in-tree extensionhost.Request config the
	// artifact decodes (eshu go/internal/collector/extensionhost):
	// omitempty keeps the wire byte-identical when no config is
	// wired, and the artifact owns the schema, never this host.
	Config map[string]any `json:"config,omitempty"`
	// Continuation carries the resume cursor on paged continuation
	// calls only. It is absent on the first call (omitempty), which
	// stays byte-identical to the legacy single-call request, so
	// satellites that never paginate never observe it.
	Continuation *pageContinuation `json:"continuation,omitempty"`
	// TraceContext carries the host claim span's W3C context on
	// v1alpha3/v1alpha4 requests only. The SDK rejects it on
	// v1alpha1/v1alpha2, so it stays nil there (omitempty keeps those
	// requests byte-identical) and the child joins the trace through
	// TRACEPARENT/TRACESTATE env vars instead.
	TraceContext *collector.TraceContext `json:"trace_context,omitempty"`
}

// childClaim is the claimed-epoch half of the child request. SourceSystem
// forwards the planned source system: the satellite door requires the echo,
// and the in-tree host sends the planned value, never a guess. Attempt,
// Deadline, and ConfigHandle ride for the same reason: the door requires
// attempt >= 1, a non-zero deadline, and a config handle on the echo,
// and the child artifact echoes this claim verbatim onto its result.
type childClaim struct {
	ComponentID   string            `json:"component_id"`
	InstanceID    string            `json:"instance_id"`
	CollectorKind string            `json:"collector_kind"`
	SourceSystem  string            `json:"source_system"`
	Scope         childScope        `json:"scope"`
	SourceRunID   string            `json:"source_run_id"`
	GenerationID  string            `json:"generation_id"`
	WorkItemID    string            `json:"work_item_id"`
	FencingToken  string            `json:"fencing_token"`
	Attempt       int               `json:"attempt"`
	Deadline      time.Time         `json:"deadline"`
	ConfigHandle  string            `json:"config_handle"`
	ScopeQueries  []childScopeQuery `json:"scope_queries,omitempty"`
	ScopeCVEIDs   []string          `json:"scope_cve_ids,omitempty"`
}

// childScope names the claimed scope.
type childScope struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// childContract declares the artifact contract version. Facts ride the
// pinned artifact, not this envelope, so the declaration stays empty.
type childContract struct {
	ProtocolVersion string `json:"protocol_version"`
	Facts           []any  `json:"facts"`
}

// Loop polls the plane and serves one claim at a time until ctx is done,
// then returns nil: cancellation is a clean stop, never an error. A
// nil runner or plane, an empty producer identity or version, an empty
// collector instance id, empty scopes, or a non-positive poll or
// heartbeat interval fails closed at entry. Every poll builds the
// spec-shaped ClaimRequest from Config — the declared kind rides the
// match key, the configured scope kind renders into each child claim
// scope, the dedicated instance knob feeds the plane's (kind,
// instance) match key, the producer id pins the owner slot, the lease TTL
// rides as the requested hold, and the claim id is a fresh nonce per
// poll — and the client stamps ObservedAt. Every other failure is
// absorbed with backoff: an empty queue or a failed ClaimNext sleeps the
// poll interval and re-polls, so a flapping plane or a revoked grant
// cannot spin the loop or stop the worker. A held claim re-polls
// immediately after its outcome lands.
//
// Outcomes partition on the run result: a complete-state success commits
// the verbatim result and then completes the state-only claim, so the
// single-call lane takes only complete results; a
// successful run with the exact terminal state fails the claim
// terminal before any commit call (routing the satellite's own
// terminal verdict terminal instead of requeueing it), and any other non-complete state fails retryable with
// exponential backoff; a run error fails the claim retryable with
// backoff; a commit failure fails per the same classifier without ever
// completing, so only the commit ack moves the epoch. A grant denial —
// any error wrapping cutovercontract.ErrGrantDenied, from the run,
// the commit, or the complete — fails the claim terminal, as does a
// terminally refused carrier wrapping
// cutovercontract.ErrTerminalCarrier, and a retryable failure whose
// granted attempt reached the attempt budget escalates to terminal.
// No Release ever follows a fail outcome: it would reset visible_at
// and wipe the failure telemetry the fail just recorded. Outcome
// calls are best-effort: their errors never stop the loop. A cancelled
// context skips outcome calls and returns, leaving the held lease to
// plane-side expiry.
func Loop(ctx context.Context, cfg Config, runner cutovercontract.Runner, plane cutovercontract.ClaimPlane) error {
	if runner == nil {
		return errors.New("worker: runner is required")
	}
	if plane == nil {
		return errors.New("worker: claim plane is required")
	}
	if strings.TrimSpace(cfg.ProducerID) == "" {
		return errors.New("worker: producer id is required")
	}
	if strings.TrimSpace(cfg.ProducerVersion) == "" {
		return errors.New("worker: producer version is required")
	}
	if strings.TrimSpace(cfg.CollectorInstanceID) == "" {
		return errors.New("worker: collector instance id is required")
	}
	if strings.TrimSpace(cfg.Scopes) == "" {
		return errors.New("worker: scopes are required")
	}
	if strings.TrimSpace(cfg.ScopeKind) == "" {
		return errors.New("worker: scope kind is required")
	}
	if !registry.ValidSDKProtocol(cfg.protocolVersion()) {
		return errors.New("worker: SDK protocol must be collector-sdk/v1alpha1 through v1alpha4")
	}
	if strings.TrimSpace(cfg.ConfigHandle) == "" {
		return errors.New("worker: config handle is required")
	}
	if cfg.PollInterval <= 0 {
		return errors.New("worker: poll interval must be positive")
	}
	if cfg.HeartbeatInterval <= 0 {
		return errors.New("worker: heartbeat interval must be positive")
	}
	if err := ValidateReservedConfig(cfg); err != nil {
		return err
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		lease, found, err := plane.ClaimNext(ctx, claimRequestFor(cfg))
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if !wait(ctx, cfg.PollInterval) {
				return nil
			}
			continue
		}
		if !found {
			if !wait(ctx, cfg.PollInterval) {
				return nil
			}
			continue
		}
		// A grant without a planned source system can never commit: the
		// satellite door requires the echo, so launching the child only
		// burns the hold. Fail terminal before any child launch, never
		// retryable — a re-claim returns the same grant.
		if strings.TrimSpace(lease.SourceSystem) == "" {
			_ = plane.FailTerminal(ctx, lease, cutovercontract.FailureDetail{
				Class:     "invalid_grant",
				Message:   "worker: claim grant missing required source_system",
				Operation: "claim_validation",
			})
			recordClaimResult(ctx, cfg, claimResultRecord{
				origin:       telemetrycontract.ExtensionStatusOriginHost,
				state:        terminalResultState,
				failureClass: "invalid_grant",
			})
			continue
		}
		serveOne(ctx, cfg, runner, plane, lease)
	}
}

// claimRequestFor builds the spec-shaped ClaimNext request from the worker
// wiring: the producer identity, the dedicated instance knob, and scopes
// fold into the selector (the spec carries no top-level producer slots),
// the lease TTL rides as the requested hold, and ObservedAt stays zero
// for the client clock to stamp. The instance knob is never the producer
// id: the plane matches (kind, instance) by equality, so folding the
// producer id in strands every producer whose id differs from the
// instance id. The claim id is a fresh per-call nonce (the in-tree
// newClaimID precedent), so the plane never sees a replayed selector.
func claimRequestFor(cfg Config) cutovercontract.ClaimRequest {
	return cutovercontract.ClaimRequest{
		Selector: cutovercontract.ClaimSelector{
			CollectorKind:       cfg.Scopes,
			CollectorInstanceID: cfg.CollectorInstanceID,
			OwnerID:             cfg.ProducerID,
			ClaimID:             newClaimID(),
		},
		LeaseTTL: cfg.LeaseTTL,
	}
}

// newClaimID mints one 128-bit hex claim nonce. A randomness failure is
// near-impossible; it still fails closed with a timestamp-derived fallback
// rather than an empty selector the plane must reject.
func newClaimID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("rand-fallback-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw[:])
}

// completeResultState is the only satellite result state the
// single-call commit lane accepts. It mirrors the collector SDK
// ResultComplete (eshu-sdk/collector/types.go: the Result.state the
// in-tree host commits): every other state — retryable, unchanged,
// partial, missing, or unreadable — routes to the retryable claim
// outcome before any commit call, so the core gate never sees a
// carrier it must refuse terminally. The exact terminal
// state is the one deliberate exception: it routes to
// FailTerminal, still before any commit call. This commit gate is
// never widened: a non-complete result is misrouted, not wrongly
// gated — only its fail route changed.
const completeResultState = "complete"

// maxLoggedResultState bounds the observed state text in a routed
// failure: the value rides satellite JSON, so the failure cause
// carries a rune-safe prefix, never unbounded child bytes.
const maxLoggedResultState = 64

// serveOne executes one held claim: renew the lease with a heartbeat
// while the collector runs, route the result, then for a complete
// result commit the verbatim bytes and complete the state-only epoch —
// commit first, complete second, one fencing token for both. A
// non-complete satellite result fails before any commit call —
// terminal for the exact terminal state, retryable with backoff for
// every other state (failure.go owns the selection, backoff, and
// budget rules). Only the {"ok":true} commit ack proceeds to
// Complete; every commit failure fails per the same classifier
// without ever completing, so a 409-class refusal, a transport loss,
// or a 5xx never moves the epoch — while a terminally refused carrier
// fails terminal instead of retrying. Every failure path builds an
// explicit FailureDetail for its phase; none releases the hold after
// failing it. Cancellation abandons the outcome calls; the held lease
// expires plane-side.
func serveOne(ctx context.Context, cfg Config, runner cutovercontract.Runner, plane cutovercontract.ClaimPlane, lease cutovercontract.Lease) {
	ctx, span := startClaimSpan(ctx, cfg, lease)
	defer span.End()
	done := make(chan struct{})
	go heartbeatLoop(ctx, plane, lease, cfg.HeartbeatInterval, done)
	enriched, enrichFail := enrichClaim(ctx, cfg, plane, lease)
	if enrichFail != nil {
		close(done)
		if ctx.Err() != nil {
			return
		}
		failClaim(ctx, cfg, plane, lease, *enrichFail)
		return
	}
	contract := contractForTraced(ctx, cfg, lease, enriched)
	outcome, runErr := runDetailed(ctx, runner, contract)
	if runErr != nil {
		close(done)
		if ctx.Err() != nil {
			return
		}
		failure := failureFor(runErr, "collector_run", "retryable")
		failure.diagnostics = outcome.Diagnostics
		failClaim(ctx, cfg, plane, lease, failure)
		return
	}
	result := outcome.Result
	diagnostics := outcome.Diagnostics
	assembled := result
	if cfg.paged() {
		// The heartbeat stays up across every continuation call:
		// done closes only once collectPagesDetailed returns, so a long
		// page stream renews the held lease instead of letting it
		// lapse mid-stream.
		paged, pagedDiag, err := collectPagesDetailed(ctx, cfg, runner, contract, outcome)
		close(done)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failure := continuationFailure(err)
			failure.diagnostics = pagedDiag
			failClaim(ctx, cfg, plane, lease, failure)
			return
		}
		assembled = paged
		diagnostics = pagedDiag
	} else {
		close(done)
		if violation := singleCallPageViolation(result); violation != nil {
			failure := pageFailure(violation)
			failure.diagnostics = diagnostics
			failClaim(ctx, cfg, plane, lease, failure)
			return
		}
	}
	// The live-grant recheck sits between the run and the routing: a
	// grant revoked during execution fails this result closed before
	// any commit call or state verdict. The denial wraps the seam
	// sentinel, so the outcome partition routes it terminal.
	if err := authorizeResultEmission(cfg, assembled); err != nil {
		failure := failureFor(err, "emission_grant_check", "grant_denied")
		failure.diagnostics = diagnostics
		failClaim(ctx, cfg, plane, lease, failure)
		return
	}
	result = assembled
	parsed := parseSatelliteResult(result)
	if parsed.State != completeResultState {
		failure := satelliteFailure(parsed)
		failure.diagnostics = diagnostics
		failClaim(ctx, cfg, plane, lease, failure)
		return
	}
	if err := plane.CommitClaimFacts(ctx, lease, result); err != nil {
		if ctx.Err() != nil {
			return
		}
		failure := failureFor(err, "commit_claim_facts", "retryable")
		failure.parsed = &parsed
		failure.diagnostics = diagnostics
		failClaim(ctx, cfg, plane, lease, failure)
		return
	}
	if err := plane.Complete(ctx, lease, result); err != nil {
		if ctx.Err() != nil {
			return
		}
		failure := failureFor(err, "complete_claim", "retryable")
		failure.parsed = &parsed
		failure.diagnostics = diagnostics
		failClaim(ctx, cfg, plane, lease, failure)
		return
	}
	recordClaimResult(ctx, cfg, claimResultRecord{
		origin:       telemetrycontract.ExtensionStatusOriginSDK,
		state:        completeResultState,
		failureClass: parsed.failureClass(""),
		parsed:       &parsed,
		diagnostics:  diagnostics,
	})
}

// heartbeatLoop renews the held lease until done closes or ctx ends. A
// failed beat is best-effort: staleness surfaces at Complete, where the
// outcome partition fails the claim retryable or terminal.
func heartbeatLoop(ctx context.Context, plane cutovercontract.ClaimPlane, lease cutovercontract.Lease, interval time.Duration, done <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = plane.Heartbeat(ctx, lease)
		}
	}
}

// contractFor renders the extension request for the collector child
// from the worker config and the granted lease: holder and instance
// identity plus a per-claim clone of the deploy-pinned extension
// config from config, scope/run/generation/work-item plus the decimal
// fencing token from the grant. The fields are strings by construction,
// so encoding cannot fail; a failure would be a coding error and fails
// closed with an empty object the adapter strict-decode rejects.
func contractFor(cfg Config, lease cutovercontract.Lease) []byte {
	return contractForEnriched(cfg, lease, claimEnrichment{config: cloneExtensionConfig(cfg.ExtensionConfig)})
}

// contractForTraced renders the child request under the claim span:
// trace_context rides the JSON body only on v1alpha3/v1alpha4.
func contractForTraced(ctx context.Context, cfg Config, lease cutovercontract.Lease, enriched claimEnrichment) []byte {
	enriched.traceContext = traceContextFor(ctx, cfg)
	return contractForEnriched(cfg, lease, enriched)
}

func contractForEnriched(cfg Config, lease cutovercontract.Lease, enriched claimEnrichment) []byte {
	raw, err := json.Marshal(childRequest{
		ProtocolVersion: cfg.protocolVersion(),
		TraceContext:    enriched.traceContext,
		Claim: childClaim{
			ComponentID:   cfg.ProducerID,
			InstanceID:    cfg.CollectorInstanceID,
			CollectorKind: cfg.Scopes,
			SourceSystem:  lease.SourceSystem,
			Scope:         childScope{ID: lease.ScopeID, Kind: cfg.ScopeKind},
			SourceRunID:   lease.SourceRunID,
			GenerationID:  lease.GenerationID,
			WorkItemID:    lease.LeaseID,
			FencingToken:  strconv.FormatInt(lease.FencingToken, 10),
			Attempt:       lease.Attempt,
			Deadline:      lease.Deadline,
			ConfigHandle:  cfg.ConfigHandle,
			ScopeQueries:  enriched.scopeQueries,
			ScopeCVEIDs:   enriched.scopeCVEIDs,
		},
		Contract: childContract{
			ProtocolVersion: cfg.protocolVersion(),
			Facts:           []any{},
		},
		Config: enriched.config,
	})
	if err != nil {
		return []byte(`{}`)
	}
	return raw
}

// cloneExtensionConfig deep-copies the deploy-pinned config for one
// claim. A shallow copy would share nested maps and slices across
// claims, so one claim's render could observe another's; the clone
// keeps every claim's request independent. A nil input stays nil so
// omitempty drops the field and the wire stays byte-identical.
func cloneExtensionConfig(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	cloned := make(map[string]any, len(input))
	for key, value := range input {
		cloned[key] = cloneConfigValue(value)
	}
	return cloned
}

// cloneConfigValue copies one decoded JSON value. Decoded objects
// hold only maps, slices, and scalars, so anything else passes
// through untouched.
func cloneConfigValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		cloned := make(map[string]any, len(typed))
		for key, item := range typed {
			cloned[key] = cloneConfigValue(item)
		}
		return cloned
	case []any:
		cloned := make([]any, len(typed))
		for i, item := range typed {
			cloned[i] = cloneConfigValue(item)
		}
		return cloned
	default:
		return value
	}
}

// wait sleeps d unless ctx ends first, reporting whether the sleep
// completed.
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
