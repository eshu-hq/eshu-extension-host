// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package cutovercontract

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// DefaultStdoutLimit bounds one adapter stdout read. It matches the
// in-tree 4 MiB default; truncation fails closed (see ErrTruncated).
const DefaultStdoutLimit int64 = 4 << 20

// DefaultCommitResultBytes caps one commit's result payload. It pairs
// with the adapter stdout bound: results the producer legally emits
// must pass, so the cap never shrinks below what the adapter may write.
// It mirrors workflowv1.MaxCommitResultBytes (eshu-workflow workflow.v1
// workflowv1/commit.go) so the two sides cannot drift.
const DefaultCommitResultBytes = 4 << 20

// DefaultCommitBodyBytes caps the whole CommitClaimFacts envelope on
// this seam: the result plus a 64 KiB budget for the mutation,
// idempotency key, planned IDs, and JSON framing (4,194,304 + 65,536
// = 4,259,840 bytes). The body cap itself is the bound on unbounded
// identifier fields. It mirrors workflowv1.MaxCommitBodyBytes.
const DefaultCommitBodyBytes = DefaultCommitResultBytes + 64<<10

// ErrTruncated reports adapter output past the byte limit.
var ErrTruncated = errors.New("cutovercontract: adapter output truncated")

// ErrGrantDenied reports a refused producer grant at admission.
var ErrGrantDenied = errors.New("cutovercontract: grant denied")

// ErrAuthDenied reports a terminal host-side authentication or installation
// authorization refusal (such as an unmapped GitHub App scope or a 401/403/404
// from the token exchange endpoint). The worker fails the claim terminal
// without launching the collector child.
var ErrAuthDenied = errors.New("cutovercontract: auth denied")

// ErrSlotScopeTransport reports a non-retryable failure resolving a sharded
// slot-scope or derived-target transport payload (missing run, missing or
// ambiguous requested_scope_set entry, or malformed target metadata).
var ErrSlotScopeTransport = errors.New("cutovercontract: slot scope transport failed")

// ErrTerminalCarrier reports a result carrier the plane terminally
// refuses: the core identity gate rejects every non-complete result
// state with code invalid (e.g. a terminal-state result that is not
// complete), so retrying the same carrier can never succeed. The
// claim-plane client wraps this sentinel around the refusal; the worker
// fails the claim terminal on it, the way it does on a grant denial.
// Transport losses and server failures carry other codes and stay
// retryable.
var ErrTerminalCarrier = errors.New("cutovercontract: terminal carrier refused")

// Runner executes one collector call: it writes contractJSON to the
// child stdin, reads bounded stdout, strict-decodes the result, and
// redacts secrets from any returned error.
type Runner interface {
	RunCollector(ctx context.Context, contractJSON []byte) (resultJSON []byte, err error)
}

// Lease identifies one held claim. IDs are opaque strings minted by
// the plane; the worker never interprets them. ClaimID is the spec
// claim id (workflowv1 Claim.claim_id); LeaseID carries the granted work
// item id as the opaque epoch key (workflowv1 WorkItem.work_item_id).
// The commit lane carries the fenced epoch with it: FencingToken is the
// spec claim fencing token, ScopeID/SourceRunID/GenerationID are the
// planned identity core matches the commit pin against, SourceSystem is
// the planned source the satellite door requires on the echo, Attempt
// is the granted attempt count and Deadline the hold end the child
// child echo must carry (the door requires attempt >= 1 and a non-zero
// deadline), and the tenant fields re-check the active grant
// before core persists source facts — all copied from the granted work
// item and claim at claim time.
type Lease struct {
	ClaimID            string
	LeaseID            string
	RunID              string
	FencingToken       int64
	ScopeID            string
	SourceRunID        string
	GenerationID       string
	SourceSystem       string
	Attempt            int
	Deadline           time.Time
	TenantID           string
	WorkspaceID        string
	SubjectClass       string
	PolicyRevisionHash string
}

// ClaimSelector identifies which collector actor is attempting to claim
// work. It mirrors workflowv1.ClaimSelector field-for-field
// (eshu-workflow@v0.1.0 workflowv1/claim.go:12-21); the JSON tags are
// exactly the spec names, so a marshalled selector is the spec
// ClaimNextRequest selector body.
type ClaimSelector struct {
	CollectorKind       string `json:"collector_kind"`
	CollectorInstanceID string `json:"collector_instance_id"`
	OwnerID             string `json:"owner_id"`
	ClaimID             string `json:"claim_id"`
	RotationSalt        string `json:"rotation_salt,omitempty"`
}

// ClaimRequest asks the plane for the next eligible work item. It mirrors
// workflowv1.ClaimNextRequest field-for-field
// (eshu-workflow@v0.1.0 workflowv1/claim.go:133-136): selector,
// observed_at, lease_ttl_ns. Duration encodes as the nanosecond number
// the _ns suffix promises; time encodes RFC3339.
//
// Producer identity, the collector instance id, and scopes are not
// separate arguments: the spec request carries no top-level producer or
// version slots, so they fold into Selector (the in-tree client takes a
// full workflowv1.ClaimSelector the same way). The worker builds it:
// CollectorKind from scopes, CollectorInstanceID from the dedicated
// instance knob (never the producer id — the plane matches (kind,
// instance) by equality), OwnerID from the producer id, ClaimID as a fresh
// per-call nonce. ProducerVersion has no spec slot — it is validated
// non-empty at Loop entry and client construction (the in-tree client
// stores it without ever serializing it) and is never sent.
type ClaimRequest struct {
	Selector   ClaimSelector `json:"selector"`
	ObservedAt time.Time     `json:"observed_at"`
	LeaseTTL   time.Duration `json:"lease_ttl_ns"`
}

// FailureDetail carries the caller-side failure telemetry for one fail
// outcome: the bounded class, message, operation token, provider
// status, and (retryable only) the requested visibility time. It is
// the seam input to FailRetryable and FailTerminal; the claim-plane
// client sanitizes and bounds every field before it rides the wire,
// because Class and Message can originate in untrusted satellite JSON.
// The terminal flag never rides this struct: the chosen fail method is
// the route truth, and the client stamps it onto the mutation.
type FailureDetail struct {
	Class      string
	Message    string
	Operation  string
	StatusCode int
	VisibleAt  time.Time
}

// ClaimMutation carries one fenced lifecycle mutation: the epoch the
// plane must move. It mirrors workflowv1.ClaimMutation field-for-field
// (eshu-workflow workflow.v1 workflowv1/claim.go:42): work_item_id, claim_id,
// fencing_token, owner_id, observed_at, lease_duration_ns, plus the
// optional failure telemetry (failure_class, failure_message,
// failure_operation, failure_status_code, failure_terminal, visible_at)
// the two fail outcomes stamp. The spec Complete carries no result —
// facts commit through CommitClaimFacts first, so Complete stays a
// state-only epoch move and the verbatim result never rides a mutation
// body. Heartbeat, Complete, and Release leave every failure and
// visibility field zero, so their marshaled JSON stays byte-identical
// to the pre-telemetry wire shape. Note FailureTerminal false omits via
// omitempty on retryable fails, exactly like workflowv1: the key is
// absent, never false.
type ClaimMutation struct {
	WorkItemID        string        `json:"work_item_id"`
	ClaimID           string        `json:"claim_id"`
	FencingToken      int64         `json:"fencing_token"`
	OwnerID           string        `json:"owner_id"`
	ObservedAt        time.Time     `json:"observed_at"`
	LeaseDuration     time.Duration `json:"lease_duration_ns"`
	FailureClass      string        `json:"failure_class,omitempty"`
	FailureMessage    string        `json:"failure_message,omitempty"`
	FailureOperation  string        `json:"failure_operation,omitempty"`
	FailureStatusCode int           `json:"failure_status_code,omitempty"`
	FailureTerminal   bool          `json:"failure_terminal,omitempty"`
	VisibleAt         time.Time     `json:"visible_at,omitempty"`
}

// claimMutationWire is the marshaling shape of ClaimMutation. It
// exists for one reason: encoding/json never omits a zero struct, so a
// zero time.Time would render as "0001-01-01T00:00:00Z" despite the
// omitempty tag — and a non-fail mutation would stop being
// byte-identical to the pre-telemetry wire. The pointer gives
// visible_at its spec meaning: absent when zero, present when set.
type claimMutationWire struct {
	WorkItemID        string        `json:"work_item_id"`
	ClaimID           string        `json:"claim_id"`
	FencingToken      int64         `json:"fencing_token"`
	OwnerID           string        `json:"owner_id"`
	ObservedAt        time.Time     `json:"observed_at"`
	LeaseDuration     time.Duration `json:"lease_duration_ns"`
	FailureClass      string        `json:"failure_class,omitempty"`
	FailureMessage    string        `json:"failure_message,omitempty"`
	FailureOperation  string        `json:"failure_operation,omitempty"`
	FailureStatusCode int           `json:"failure_status_code,omitempty"`
	FailureTerminal   bool          `json:"failure_terminal,omitempty"`
	VisibleAt         *time.Time    `json:"visible_at,omitempty"`
}

// MarshalJSON renders the mutation with a zero VisibleAt omitted, so
// Heartbeat, Complete, and Release stay byte-identical to the wire
// shape they had before failure telemetry existed.
func (m ClaimMutation) MarshalJSON() ([]byte, error) {
	wire := claimMutationWire{
		WorkItemID:        m.WorkItemID,
		ClaimID:           m.ClaimID,
		FencingToken:      m.FencingToken,
		OwnerID:           m.OwnerID,
		ObservedAt:        m.ObservedAt,
		LeaseDuration:     m.LeaseDuration,
		FailureClass:      m.FailureClass,
		FailureMessage:    m.FailureMessage,
		FailureOperation:  m.FailureOperation,
		FailureStatusCode: m.FailureStatusCode,
		FailureTerminal:   m.FailureTerminal,
	}
	if !m.VisibleAt.IsZero() {
		visible := m.VisibleAt
		wire.VisibleAt = &visible
	}
	return json.Marshal(wire)
}

// UnmarshalJSON is MarshalJSON's mirror: an absent visible_at decodes
// as the zero time.
func (m *ClaimMutation) UnmarshalJSON(raw []byte) error {
	var wire claimMutationWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	*m = ClaimMutation{
		WorkItemID:        wire.WorkItemID,
		ClaimID:           wire.ClaimID,
		FencingToken:      wire.FencingToken,
		OwnerID:           wire.OwnerID,
		ObservedAt:        wire.ObservedAt,
		LeaseDuration:     wire.LeaseDuration,
		FailureClass:      wire.FailureClass,
		FailureMessage:    wire.FailureMessage,
		FailureOperation:  wire.FailureOperation,
		FailureStatusCode: wire.FailureStatusCode,
		FailureTerminal:   wire.FailureTerminal,
	}
	if wire.VisibleAt != nil {
		m.VisibleAt = *wire.VisibleAt
	}
	return nil
}

// ClaimPlane is the remote claimed-service seam: claim, commit, the
// state-only complete, heartbeat, terminal outcomes, and release.
// CommitClaimFacts persists the verbatim collector result through the
// fenced epoch and reports only when the bytes are durable: the caller
// then completes the claim with Complete, which stays state-only —
// commit first, complete second, one fencing token for both. The fail
// outcomes take the explicit FailureDetail the caller records for the
// attempt; Release stays for spec parity and is never a follow-up to
// a fail outcome. Implementations must be safe for concurrent use.
type ClaimPlane interface {
	ClaimNext(ctx context.Context, req ClaimRequest) (Lease, bool, error)
	Heartbeat(ctx context.Context, lease Lease) error
	CommitClaimFacts(ctx context.Context, lease Lease, resultJSON []byte) error
	Complete(ctx context.Context, lease Lease, resultJSON []byte) error
	Release(ctx context.Context, lease Lease) error
	FailRetryable(ctx context.Context, lease Lease, detail FailureDetail) error
	FailTerminal(ctx context.Context, lease Lease, detail FailureDetail) error
}
