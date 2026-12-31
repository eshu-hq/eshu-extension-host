// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Lifecycle mutations: heartbeat renews the held epoch; complete,
// release, and the two fail outcomes move it. Complete stays
// state-only: facts commit through the commit lane first. Only the
// fail outcomes stamp failure telemetry onto the mutation; every
// other mutation leaves those fields zero and stays byte-identical
// on the wire.
package claimplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-sdk/workflowv1"
)

// claimMutationWire marshals workflowv1.ClaimMutation with zero
// VisibleAt omitted. Go's encoding/json never omits a zero time.Time
// under omitempty, so the top-level pointer shadows the embedded
// ClaimMutation.VisibleAt field and keeps Heartbeat, Complete, Release,
// and FailTerminal byte-identical to the pre-telemetry wire shape while
// sourcing every field and JSON tag from workflowv1.ClaimMutation.
type claimMutationWire struct {
	workflowv1.ClaimMutation
	VisibleAt *time.Time `json:"visible_at,omitempty"`
}

func marshalClaimMutation(m workflowv1.ClaimMutation) claimMutationWire {
	wire := claimMutationWire{ClaimMutation: m}
	if !m.VisibleAt.IsZero() {
		visible := m.VisibleAt
		wire.VisibleAt = &visible
	}
	return wire
}

// Heartbeat renews the lease on a held claim epoch. The live-grant
// gate applies: a revoked grant stops renewing the hold.
func (c *Client) Heartbeat(ctx context.Context, lease cutovercontract.Lease) error {
	if err := c.checkGrant(ctx); err != nil {
		return err
	}
	return c.mutate(ctx, "HeartbeatClaim", pathHeartbeatClaim, lease, nil)
}

// Complete finishes a held claim after its generation committed. The
// result must be non-empty verbatim JSON — proof the caller committed
// first — but it never rides the wire: the spec Complete is a state-only
// epoch move and the verbatim result already committed through
// CommitClaimFacts. Anything else fails closed locally.
func (c *Client) Complete(ctx context.Context, lease cutovercontract.Lease, resultJSON []byte) error {
	if len(resultJSON) == 0 {
		return errors.New("claimplane CompleteClaim: result is required")
	}
	if !json.Valid(resultJSON) {
		return errors.New("claimplane CompleteClaim: result must be valid JSON")
	}
	if err := c.checkGrant(ctx); err != nil {
		return err
	}
	return c.mutate(ctx, "CompleteClaim", pathCompleteClaim, lease, nil)
}

// Release returns a held claim unworked. It stays on the seam for spec
// parity; the worker never calls it after a fail outcome (a Release
// after FailRetryable would reset visible_at and wipe the recorded
// failure telemetry — lease expiry is the safe fallback there). The
// live-grant gate does not apply: releasing an already-held lease
// reports the hold back, and a revoked grant must not block that
// report.
func (c *Client) Release(ctx context.Context, lease cutovercontract.Lease) error {
	return c.mutate(ctx, "ReleaseClaim", pathReleaseClaim, lease, nil)
}

// FailRetryable records a retryable claim failure with its bounded
// telemetry. The detail is sanitized field by field (see failure.go):
// an unsafe class falls back to "retryable", an empty message to a
// bounded diagnostic, and VisibleAt is floored above observed_at and
// capped an hour past it. FailureTerminal stays false, which omits
// the key on the wire via omitempty, matching workflowv1. The
// live-grant gate does not apply: the failure reports an
// already-held lease, and a revoked grant must not block that report.
func (c *Client) FailRetryable(ctx context.Context, lease cutovercontract.Lease, detail cutovercontract.FailureDetail) error {
	return c.mutate(ctx, "FailClaimRetryable", pathFailClaimRetryable, lease,
		func(observedAt time.Time, req *workflowv1.ClaimMutation) {
			req.FailureClass = sanitizeFailureClass(detail.Class, "retryable")
			req.FailureMessage = boundFailureMessage(detail.Message, "claim failed retryable without caller message")
			req.FailureOperation = sanitizeFailureOperation(detail.Operation)
			req.FailureStatusCode = clampFailureStatusCode(detail.StatusCode)
			req.FailureTerminal = false
			req.VisibleAt = retryVisibleAt(observedAt, detail.VisibleAt)
		})
}

// FailTerminal records a terminal claim failure with its bounded
// telemetry: an unsafe class falls back to "terminal", FailureTerminal
// is true, and VisibleAt stays zero — a terminal row never becomes
// visible again. The live-grant gate does not apply: reporting a
// terminal grant denial for an already-held lease must reach the
// plane, and a revoked grant must not block that report.
func (c *Client) FailTerminal(ctx context.Context, lease cutovercontract.Lease, detail cutovercontract.FailureDetail) error {
	return c.mutate(ctx, "FailClaimTerminal", pathFailClaimTerminal, lease,
		func(_ time.Time, req *workflowv1.ClaimMutation) {
			req.FailureClass = sanitizeFailureClass(detail.Class, "terminal")
			req.FailureMessage = boundFailureMessage(detail.Message, "claim failed terminal without caller message")
			req.FailureOperation = sanitizeFailureOperation(detail.Operation)
			req.FailureStatusCode = clampFailureStatusCode(detail.StatusCode)
			req.FailureTerminal = true
		})
}

// mutate sends one fenced lifecycle mutation: the canonical
// workflowv1.ClaimMutation epoch (work_item_id, claim_id, fencing_token,
// owner_id, observed_at, lease_duration_ns). stamp, when non-nil, fills
// the outcome-specific fields against the one observed_at this call
// stamps (the fail outcomes' telemetry); a nil stamp sends the bare
// epoch. An epoch without a fencing token can never move the plane, so
// it fails closed before any byte touches the wire. The live-grant gate
// lives in the callers, not here: ClaimNext, Heartbeat,
// CommitClaimFacts, and Complete check the grant before mutating, while
// Release and the fail outcomes report an already-held lease and must
// reach the plane even under a revoked grant. A 2xx counts as success
// only when the body is exactly the {"ok":true} acknowledgement.
func (c *Client) mutate(
	ctx context.Context, op, path string, lease cutovercontract.Lease,
	stamp func(observedAt time.Time, req *workflowv1.ClaimMutation),
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("claimplane %s: %w", op, err)
	}
	if strings.TrimSpace(lease.ClaimID) == "" || strings.TrimSpace(lease.LeaseID) == "" {
		return fmt.Errorf("claimplane %s: claim and lease ids are required", op)
	}
	if lease.FencingToken <= 0 {
		return fmt.Errorf("claimplane %s: fencing token is required", op)
	}
	observedAt := c.clock().UTC()
	req := workflowv1.ClaimMutation{
		WorkItemID:    lease.LeaseID,
		ClaimID:       lease.ClaimID,
		FencingToken:  lease.FencingToken,
		OwnerID:       c.prodID,
		ObservedAt:    observedAt,
		LeaseDuration: c.leaseDuration,
	}
	if stamp != nil {
		stamp(observedAt, &req)
	}
	status, envelope, body, err := c.roundTrip(ctx, op, path, marshalClaimMutation(req))
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return c.callError(op, status, envelope)
	}
	var ack ackResponse
	if err := decodeStrict(body, &ack); err != nil {
		return c.callErrorText(op, CodeInvalid, err.Error())
	}
	if !ack.OK {
		return c.callErrorText(op, CodeInvalid, "acknowledgement did not report ok")
	}
	return nil
}
