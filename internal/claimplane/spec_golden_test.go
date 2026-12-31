// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Spec-derived wire golden: every literal the client sends or decodes
// that the real plane also defines is pinned here against the pinned
// spec, eshu-workflow@v0.1.0 in the module cache, and the in-tree
// reduction source
// (eshu go/internal/collector/extensionhost/remote/claim). A change to
// any pinned literal fails here before it can break plane interop.
//
// Pinned: ClaimNext request/response BODY field names, and the lifecycle
// mutation BODY field names. The request body is the spec
// ClaimNextRequest (workflowv1/claim.go:133-136) and the response
// decodes the spec ClaimNextResponse read-subset
// (workflowv1/claim.go:154-157, pacing.go:203-210). The mutation bodies
// are the spec ClaimMutation (eshu-workflow@v0.2.0
// workflowv1/claim.go:42): work_item_id, claim_id, fencing_token,
// owner_id, observed_at, lease_duration_ns — the pre-conformance
// host-seam names are gone (see doc.go).
package claimplane

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-sdk/workflowv1"
)

// Spec pins below name the module-cache file and line that fixes them.
const (
	// workflowv1/version.go:13 (VersionHeader).
	specVersionHeader = "Workflow-Protocol-Version"
	// workflowv1/version.go:11 (ProtocolVersion).
	specVersionValue = "1"
	// In-tree roundTrip sets it on every request; the v0.1.0 server
	// decodes every body as JSON (server/server.go decode).
	specContentType = "application/json"
)

// specRoutes is the RouteTable subset this seam speaks (all POST with a
// JSON body), including both claim-plane and read-plane routes.
var specRoutes = map[string]string{
	"ClaimNext":              "/workflow.v1/ClaimNext",
	"HeartbeatClaim":         "/workflow.v1/HeartbeatClaim",
	"CommitClaimFacts":       "/workflow.v1/CommitClaimFacts",
	"CompleteClaim":          "/workflow.v1/CompleteClaim",
	"ReleaseClaim":           "/workflow.v1/ReleaseClaim",
	"FailClaimRetryable":     "/workflow.v1/FailClaimRetryable",
	"FailClaimTerminal":      "/workflow.v1/FailClaimTerminal",
	"GetRunStatus":           "/workflow.v1/GetRunStatus",
	"ListRuns":               "/workflow.v1/ListRuns",
	"ListCollectorInstances": "/workflow.v1/ListCollectorInstances",
}

func TestSpecGoldenRoutes(t *testing.T) {
	got := map[string]string{
		"ClaimNext":              pathClaimNext,
		"HeartbeatClaim":         pathHeartbeatClaim,
		"CommitClaimFacts":       pathCommitClaimFacts,
		"CompleteClaim":          pathCompleteClaim,
		"ReleaseClaim":           pathReleaseClaim,
		"FailClaimRetryable":     pathFailClaimRetryable,
		"FailClaimTerminal":      pathFailClaimTerminal,
		"GetRunStatus":           pathGetRunStatus,
		"ListRuns":               pathListRuns,
		"ListCollectorInstances": pathListCollectorInstances,
	}
	for op, want := range specRoutes {
		if got[op] != want {
			t.Errorf("route %s = %q, want spec literal %q", op, got[op], want)
		}
	}
	// Unknown operation fails fast at init.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("routePath(unknown) did not panic, want panic")
			}
		}()
		_ = routePath(workflowv1.Operation("UnknownOp"))
	}()
}

func TestSpecGoldenRequestHeaders(t *testing.T) {
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext":      {status: 200, body: specGrantBody("l", "c")},
		"/workflow.v1/HeartbeatClaim": {status: 200, body: "{\"ok\":true}\n"},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	// The v0.1.0 server enforces the version header before any store
	// call (server/server.go begin → CheckVersion): a missing or
	// unknown major fails every call with version_mismatch.
	if protocolVersionHeader != specVersionHeader || protocolVersion != specVersionValue {
		t.Fatalf("version literal = %q:%q, want spec %q:%q",
			protocolVersionHeader, protocolVersion, specVersionHeader, specVersionValue)
	}
	c := newTestClient(t, srv.URL)
	if _, _, err := c.ClaimNext(context.Background(), testClaimRequest()); err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if err := c.Heartbeat(context.Background(), cutovercontract.Lease{ClaimID: "c", LeaseID: "l", FencingToken: 7}); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.headers) != 2 {
		t.Fatalf("recorded %d request headers, want 2", len(stub.headers))
	}
	for i, h := range stub.headers {
		if got := h.Get("Content-Type"); got != specContentType {
			t.Errorf("request %d Content-Type = %q, want %q", i, got, specContentType)
		}
		if got := h.Get(specVersionHeader); got != specVersionValue {
			t.Errorf("request %d %s = %q, want %q", i, specVersionHeader, got, specVersionValue)
		}
	}
	for i, m := range stub.methods {
		if m != "POST" {
			t.Errorf("request %d method = %q, want POST (every spec route is POST)", i, m)
		}
	}
}

func TestSpecGoldenEnvelopeNames(t *testing.T) {
	// ErrorEnvelope JSON names (workflowv1/http.go ErrorEnvelope):
	// code, message, retry_after_seconds.
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext": {status: 429, body: `{"code":"paced","message":"slow down","retry_after_seconds":4}`},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	_, _, err := c.ClaimNext(context.Background(), testClaimRequest())
	call, ok := err.(*CallError)
	if !ok || call.Code != CodePaced || call.Message != "slow down" || call.RetryAfter.Seconds() != 4 {
		t.Fatalf("429 envelope decoded = %v, want code/message/retry_after_seconds mapped", err)
	}
}

func TestSpecGoldenAckShape(t *testing.T) {
	// The v0.1.0 server answers every lifecycle mutation with ack{OK:true}
	// encoded by json.Encoder, so the wire bytes are {"ok":true} plus a
	// newline (server/server.go ack). Strict decode must accept it.
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/HeartbeatClaim": {status: 200, body: "{\"ok\":true}\n"},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	if err := c.Heartbeat(context.Background(), cutovercontract.Lease{ClaimID: "c", LeaseID: "l", FencingToken: 7}); err != nil {
		t.Fatalf("Heartbeat server ack bytes = %v, want success", err)
	}
}

func TestSpecGoldenEmptyQueue404(t *testing.T) {
	// An unissued response without a deferral is a 404 with the
	// not_found code, never an empty 200 (server/handlers_claim.go
	// serveClaimNext idle branch; protocol code workflowv1/errors.go).
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext": {status: 404, body: `{"code":"not_found","message":"no eligible work"}`},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	_, found, err := c.ClaimNext(context.Background(), testClaimRequest())
	if err != nil || found {
		t.Fatalf("404 not_found = (found=%v, err=%v), want (false, nil)", found, err)
	}
}

func TestSpecGoldenCodeVocabulary(t *testing.T) {
	// Protocol codes (workflowv1/errors.go); response_too_large is the
	// client-side bound the server never sends (in-tree client.go).
	want := map[string]string{
		"invalid":            CodeInvalid,
		"not_found":          CodeNotFound,
		"claim_conflict":     CodeClaimConflict,
		"stale_fence":        CodeStaleFence,
		"lease_expired":      CodeLeaseExpired,
		"paced":              CodePaced,
		"version_mismatch":   CodeVersionMismatch,
		"response_too_large": CodeResponseTooLarge,
	}
	for spec, got := range want {
		if spec != got {
			t.Errorf("code literal = %q, want spec %q", got, spec)
		}
	}
}

func wantKeys(t *testing.T, what, raw string, want ...string) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("%s is not a JSON object: %v", what, err)
	}
	var got []string
	for k := range obj {
		got = append(got, k)
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("%s keys = %v, want %v", what, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s keys = %v, want %v", what, got, want)
		}
	}
	return obj
}

func TestSpecGoldenClaimNextRequestBody(t *testing.T) {
	// The ClaimNext request body is the spec ClaimNextRequest
	// (workflowv1/claim.go:133-136): exactly {selector, observed_at,
	// lease_ttl_ns}, with the selector exactly {collector_kind,
	// collector_instance_id, owner_id, claim_id} (claim.go:12-21).
	// Producer identity arrives folded into the selector: the spec has
	// no top-level producer or version slots, so those names must NOT
	// appear on the wire.
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext": {status: 200, body: specGrantBody("l", "c")},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	if _, _, err := c.ClaimNext(context.Background(), testClaimRequest()); err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.rawClaim) != 1 {
		t.Fatalf("recorded %d ClaimNext bodies, want 1", len(stub.rawClaim))
	}
	obj := wantKeys(t, "ClaimNext body", stub.rawClaim[0], "lease_ttl_ns", "observed_at", "selector")
	sel := wantKeys(t, "ClaimNext selector", string(obj["selector"]),
		"claim_id", "collector_instance_id", "collector_kind", "owner_id")
	if string(sel["collector_kind"]) != `"ec2:DescribeInstances"` {
		t.Errorf("collector_kind = %s, want the configured scope kind", sel["collector_kind"])
	}
	if string(sel["collector_instance_id"]) != `"test-instance"` || string(sel["owner_id"]) != `"test-producer"` {
		t.Errorf("selector identity = %s/%s, want the configured instance and holder",
			sel["collector_instance_id"], sel["owner_id"])
	}
	var ttlNs int64
	if err := json.Unmarshal(obj["lease_ttl_ns"], &ttlNs); err != nil || ttlNs <= 0 {
		t.Errorf("lease_ttl_ns = %s, want a positive nanosecond count", obj["lease_ttl_ns"])
	}
}

func TestSpecGoldenClaimNextResponseBody(t *testing.T) {
	// The ClaimNext answer decodes the spec ClaimNextResponse
	// (workflowv1/claim.go:154-157): {issued, grant: {work_item:
	// {work_item_id}, claim: {claim_id}}} maps to the seam lease, and a
	// full server grant carrying fields outside the read-subset still
	// decodes — the pre-conformance flat shape fails closed.
	full := `{"issued":true,"degraded_reason":"","grant":{"work_item":{"work_item_id":"w","run_id":"r",` +
		`"collector_kind":"ec2:DescribeInstances","collector_instance_id":"i","status":"claimed",` +
		`"attempt_count":2,` +
		`"scope_id":"scope-9","source_run_id":"sr-9","generation_id":"gen-9"},` +
		`"claim":{"claim_id":"c","work_item_id":"w","fencing_token":3,"owner_id":"test-producer",` +
		`"status":"active"}},"deferral":{"signal":"","retry_after_ns":0}}`
	stub := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext": {status: 200, body: full},
	}}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	lease, found, err := c.ClaimNext(context.Background(), testClaimRequest())
	if err != nil || !found {
		t.Fatalf("full spec grant = (%v, %v), want found lease", found, err)
	}
	if lease.ClaimID != "c" || lease.LeaseID != "w" {
		t.Fatalf("lease = %+v, want claim c on work w", lease)
	}
	if lease.FencingToken != 3 || lease.ScopeID != "scope-9" ||
		lease.SourceRunID != "sr-9" || lease.GenerationID != "gen-9" {
		t.Fatalf("lease = %+v, want the fenced epoch and planned ids from the grant", lease)
	}

	flat := &stubPlane{bodies: map[string]stubResponse{
		"/workflow.v1/ClaimNext": {status: 200, body: `{"issued":true,"claim_id":"c","lease_id":"l"}`},
	}}
	srv2 := httptest.NewServer(flat.handler())
	defer srv2.Close()

	c2 := newTestClient(t, srv2.URL)
	if _, _, err := c2.ClaimNext(context.Background(), testClaimRequest()); err == nil {
		t.Fatal("pre-conformance flat body decoded, want invalid for the missing grant half")
	}
}

func TestSpecGoldenClaimMutationTags(t *testing.T) {
	// The seam ClaimMutation marshals exactly the spec ClaimMutation
	// field names (eshu-workflow@v0.2.0 workflowv1/claim.go:42):
	// work_item_id, claim_id, fencing_token, owner_id, observed_at,
	// lease_duration_ns. The pre-conformance host-seam names
	// (producer_id, lease_id, result_json) have no spec slot — the live
	// plane strict-decodes mutations, so they must not appear here.
	// A zero-detail mutation (every non-fail outcome) carries none of
	// the spec failure fields either: failure_test.go pins those on
	// the fail routes. The spec Complete carries no result: facts
	// commit through CommitClaimFacts first.
	now := time.Date(2026, 11, 8, 1, 0, 0, 0, time.UTC)
	out := cutovercontract.ClaimMutation{
		WorkItemID: "w", ClaimID: "c", FencingToken: 7,
		OwnerID: "test-producer", ObservedAt: now,
		LeaseDuration: 60 * time.Second,
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal ClaimMutation: %v", err)
	}
	obj := wantKeys(t, "ClaimMutation body", string(raw),
		"work_item_id", "claim_id", "fencing_token",
		"owner_id", "observed_at", "lease_duration_ns")
	var decoded struct {
		WorkItemID    string `json:"work_item_id"`
		ClaimID       string `json:"claim_id"`
		FencingToken  int64  `json:"fencing_token"`
		OwnerID       string `json:"owner_id"`
		LeaseDuration int64  `json:"lease_duration_ns"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode ClaimMutation: %v", err)
	}
	if decoded.WorkItemID != "w" || decoded.ClaimID != "c" || decoded.FencingToken != 7 ||
		decoded.OwnerID != "test-producer" || decoded.LeaseDuration != int64(time.Minute) {
		t.Fatalf("ClaimMutation = %+v, want the fenced epoch", decoded)
	}
	_ = obj
}

// TestWorkflowV1WireCompatRoundTrip proves every outbound JSON body the
// client marshals strict-decodes cleanly into the canonical workflowv1
// wire types while preserving exact key sets (zero visible_at omitted).
func TestWorkflowV1WireCompatRoundTrip(t *testing.T) {
	if workflowv1.MaxCommitResultBytes != cutovercontract.DefaultCommitResultBytes {
		t.Fatalf("MaxCommitResultBytes = %d, want %d", workflowv1.MaxCommitResultBytes, cutovercontract.DefaultCommitResultBytes)
	}
	if workflowv1.MaxCommitBodyBytes != cutovercontract.DefaultCommitBodyBytes {
		t.Fatalf("MaxCommitBodyBytes = %d, want %d", workflowv1.MaxCommitBodyBytes, cutovercontract.DefaultCommitBodyBytes)
	}

	now := time.Date(2026, 11, 8, 1, 0, 0, 0, time.UTC)

	// ClaimMutation wire bytes: zero VisibleAt omitted, strict-decodes into workflowv1.ClaimMutation.
	base := workflowv1.ClaimMutation{
		WorkItemID: "w1", ClaimID: "c1", FencingToken: 7,
		OwnerID: "test-producer", ObservedAt: now, LeaseDuration: time.Minute,
	}
	baseRaw, err := json.Marshal(marshalClaimMutation(base))
	if err != nil {
		t.Fatalf("marshal base ClaimMutation: %v", err)
	}
	wantKeys(t, "base ClaimMutation", string(baseRaw),
		"work_item_id", "claim_id", "fencing_token", "owner_id", "observed_at", "lease_duration_ns")
	var decodedMut workflowv1.ClaimMutation
	if err := decodeStrict(baseRaw, &decodedMut); err != nil {
		t.Fatalf("strict-decode base ClaimMutation into workflowv1.ClaimMutation: %v", err)
	}
	if decodedMut != base {
		t.Fatalf("decoded ClaimMutation = %+v, want %+v", decodedMut, base)
	}

	// Retryable failure with non-zero VisibleAt strict-decodes cleanly.
	withFail := base
	withFail.FailureClass = "rate_limited"
	withFail.FailureMessage = "slow down"
	withFail.FailureOperation = "collector_run"
	withFail.FailureStatusCode = 429
	withFail.VisibleAt = now.Add(30 * time.Second)
	failRaw, err := json.Marshal(marshalClaimMutation(withFail))
	if err != nil {
		t.Fatalf("marshal fail ClaimMutation: %v", err)
	}
	var decodedFail workflowv1.ClaimMutation
	if err := decodeStrict(failRaw, &decodedFail); err != nil {
		t.Fatalf("strict-decode fail ClaimMutation into workflowv1.ClaimMutation: %v", err)
	}
	if decodedFail != withFail {
		t.Fatalf("decoded fail ClaimMutation = %+v, want %+v", decodedFail, withFail)
	}

	// CommitClaimFactsRequest wire bytes: zero VisibleAt omitted, strict-decodes into workflowv1.CommitClaimFactsRequest.
	commitReq := workflowv1.CommitClaimFactsRequest{
		ClaimMutation:  base,
		IdempotencyKey: "c1",
		ResultJSON:     json.RawMessage(`{"state":"complete"}`),
		ScopeID:        "scope-1",
		SourceRunID:    "sr-1",
		GenerationID:   "gen-1",
	}
	commitRaw, err := json.Marshal(commitRequestWire{CommitClaimFactsRequest: commitReq})
	if err != nil {
		t.Fatalf("marshal CommitClaimFactsRequest: %v", err)
	}
	wantKeys(t, "CommitClaimFactsRequest", string(commitRaw),
		"work_item_id", "claim_id", "fencing_token", "owner_id",
		"observed_at", "lease_duration_ns", "idempotency_key", "result_json",
		"scope_id", "source_run_id", "generation_id")
	var decodedCommit workflowv1.CommitClaimFactsRequest
	if err := decodeStrict(commitRaw, &decodedCommit); err != nil {
		t.Fatalf("strict-decode CommitClaimFactsRequest into workflowv1.CommitClaimFactsRequest: %v", err)
	}
	if decodedCommit.WorkItemID != "w1" || decodedCommit.IdempotencyKey != "c1" ||
		string(decodedCommit.ResultJSON) != `{"state":"complete"}` ||
		decodedCommit.ScopeID != "scope-1" || decodedCommit.SourceRunID != "sr-1" ||
		decodedCommit.GenerationID != "gen-1" {
		t.Fatalf("decoded CommitClaimFactsRequest = %+v, want %+v", decodedCommit, commitReq)
	}
}
