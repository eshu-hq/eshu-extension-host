// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Commit lane: CommitClaimFacts persists one held claim's verbatim
// collector result through the claimed-commit fence. It posts the
// canonical workflowv1.CommitClaimFactsRequest and only the {"ok":true}
// ack counts as committed.
package claimplane

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-sdk/workflowv1"
)

// commitRequestWire marshals workflowv1.CommitClaimFactsRequest with
// zero VisibleAt omitted. Go's encoding/json never omits a zero
// time.Time under omitempty, so the top-level pointer shadows the
// embedded ClaimMutation.VisibleAt field and keeps the wire JSON
// byte-identical without an extra "visible_at":"0001-01-01T00:00:00Z".
type commitRequestWire struct {
	workflowv1.CommitClaimFactsRequest
	VisibleAt *time.Time `json:"visible_at,omitempty"`
}

// CommitClaimFacts persists one held claim's verbatim collector result
// through the claimed-commit fence and returns only when the bytes are
// durable: the {"ok":true} ack means facts committed, never bytes
// received. The idempotency key is the claim epoch id, so a retried
// commit after an ambiguous ack lands exactly once. A stale fence, an
// expired lease, an oversized carrier, or a carrier missing its planned
// IDs fails before any byte is committed; the caller then completes the
// claim with Complete, which stays state-only.
func (c *Client) CommitClaimFacts(ctx context.Context, lease cutovercontract.Lease, resultJSON []byte) error {
	const op = "CommitClaimFacts"
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("claimplane %s: %w", op, err)
	}
	if strings.TrimSpace(lease.ClaimID) == "" || strings.TrimSpace(lease.LeaseID) == "" {
		return fmt.Errorf("claimplane %s: claim and lease ids are required", op)
	}
	if lease.FencingToken <= 0 {
		return fmt.Errorf("claimplane %s: fencing token is required", op)
	}
	if strings.TrimSpace(lease.ScopeID) == "" || strings.TrimSpace(lease.SourceRunID) == "" ||
		strings.TrimSpace(lease.GenerationID) == "" {
		return fmt.Errorf("claimplane %s: planned scope, source run, and generation ids are required", op)
	}
	if len(resultJSON) == 0 {
		return fmt.Errorf("claimplane %s: result is required", op)
	}
	if len(resultJSON) > workflowv1.MaxCommitResultBytes {
		return c.callErrorText(op, CodeInvalid, fmt.Sprintf("result is %d bytes, over the %d-byte cap",
			len(resultJSON), workflowv1.MaxCommitResultBytes))
	}
	if err := c.checkGrant(ctx); err != nil {
		return err
	}
	raw, err := json.Marshal(commitRequestWire{
		CommitClaimFactsRequest: workflowv1.CommitClaimFactsRequest{
			ClaimMutation: workflowv1.ClaimMutation{
				WorkItemID:         lease.LeaseID,
				ClaimID:            lease.ClaimID,
				FencingToken:       lease.FencingToken,
				OwnerID:            c.prodID,
				ObservedAt:         c.clock().UTC(),
				LeaseDuration:      c.leaseDuration,
				TenantID:           lease.TenantID,
				WorkspaceID:        lease.WorkspaceID,
				SubjectClass:       lease.SubjectClass,
				PolicyRevisionHash: lease.PolicyRevisionHash,
			},
			IdempotencyKey: lease.ClaimID,
			ResultJSON:     resultJSON,
			ScopeID:        lease.ScopeID,
			SourceRunID:    lease.SourceRunID,
			GenerationID:   lease.GenerationID,
		},
	})
	if err != nil {
		return c.callErrorText(op, CodeInvalid, err.Error())
	}
	if len(raw) > workflowv1.MaxCommitBodyBytes {
		return c.callErrorText(op, CodeInvalid, fmt.Sprintf("body is %d bytes, over the %d-byte cap",
			len(raw), workflowv1.MaxCommitBodyBytes))
	}
	// Pass the already-marshaled envelope through: RawMessage embeds the
	// result verbatim, and the length above is the exact wire length.
	status, envelope, body, err := c.roundTrip(ctx, op, pathCommitClaimFacts, json.RawMessage(raw))
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		err := c.callError(op, status, envelope)
		if status < 500 && strings.TrimSpace(envelope.Code) == CodeInvalid {
			// The plane judged the carrier, not the wire: a 4xx
			// code invalid refusal (e.g. the core identity gate
			// rejecting a non-complete result state) is
			// deterministic for the carrier at hand, so the
			// worker must fail terminal instead of retrying
			// forever. A 5xx carrying code invalid stays
			// retryable — the wire failed, not the carrier.
			// Both errors stay reachable: the CallError keeps
			// the op/code taxonomy and the sentinel marks the
			// terminal class.
			return fmt.Errorf("claimplane %s: %w: %w", op, err, cutovercontract.ErrTerminalCarrier)
		}
		return err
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
