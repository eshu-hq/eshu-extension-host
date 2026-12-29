// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Cutover-gate acceptance for the extension-host binary
// (eshu-hq/eshu#8877): the worker loop stays dark by default and runs
// only behind --claims-enabled or a Go true spelling of
// ESHU_EXTENSIONHOST_CUTOVER_ENABLED,
// with --dry-run replacing the commit step by a compare sink.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-extension-host/internal/worker"
)

func TestCutoverGateMatrix(t *testing.T) {
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", "")
	cases := []struct {
		name string
		env  string
		args []string
		want bool
	}{
		{"dark by default", "", nil, false},
		{"flag enables without env", "", []string{"--claims-enabled"}, true},
		{"env 1 enables without flag", "1", nil, true},
		{"env true enables without flag", "true", nil, true},
		{"flag and env agree", "1", []string{"--claims-enabled"}, true},
		{"explicit false flag with env still enables", "1", []string{"--claims-enabled=false"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", tc.env)
			cfg, err := parseFlags(tc.args)
			if err != nil {
				t.Fatalf("parseFlags(%v) error = %v", tc.args, err)
			}
			if cfg.claimsEnabled != tc.want {
				t.Fatalf("claimsEnabled = %v, want %v", cfg.claimsEnabled, tc.want)
			}
		})
	}
}

// TestCutoverGateBoolSpellings pins the standard Go boolean spellings
// (strconv.ParseBool, mirroring the in-tree cutover gate): every true
// spelling enables, every false spelling stays dark. A Helm chart
// rendering "true" boots cleanly; only an unrecognized spelling fails.
func TestCutoverGateBoolSpellings(t *testing.T) {
	for _, raw := range []string{"1", "t", "T", "true", "TRUE", "True", "  true  "} {
		t.Run("true/"+raw, func(t *testing.T) {
			if enabled, err := cutoverEnabledByEnv(func(string) string { return raw }); err != nil || !enabled {
				t.Fatalf("cutoverEnabledByEnv(%q) = %v/%v, want true/nil", raw, enabled, err)
			}
		})
	}
	for _, raw := range []string{"", "   ", "0", "f", "F", "false", "FALSE", "False", "  0  "} {
		t.Run("false/"+raw, func(t *testing.T) {
			if enabled, err := cutoverEnabledByEnv(func(string) string { return raw }); err != nil || enabled {
				t.Fatalf("cutoverEnabledByEnv(%q) = %v/%v, want false/nil", raw, enabled, err)
			}
		})
	}
}

func TestCutoverEnvRejectsGarbage(t *testing.T) {
	secret := "bogus-value-xyz-9f8"
	for _, raw := range []string{"yes", "no", "on", "off", "2", "1.0", "tru", secret} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", raw)
			_, err := parseFlags(nil)
			if err == nil {
				t.Fatalf("parseFlags with ESHU_EXTENSIONHOST_CUTOVER_ENABLED=%q = nil error, want fail-closed", raw)
			}
			if !strings.Contains(err.Error(), "ESHU_EXTENSIONHOST_CUTOVER_ENABLED") {
				t.Fatalf("error %q does not name the variable", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error %q leaks the configured value", err)
			}
		})
	}
}

func TestDryRunRequiresEnabled(t *testing.T) {
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", "")
	if _, err := parseFlags([]string{"--dry-run"}); err == nil {
		t.Fatal("parseFlags(--dry-run) without enablement = nil error, want fail-closed")
	}
}

func TestDryRunDefaultsOffWhenEnabled(t *testing.T) {
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", "")
	cfg, err := parseFlags([]string{"--claims-enabled"})
	if err != nil {
		t.Fatalf("parseFlags error = %v", err)
	}
	if cfg.dryRun {
		t.Fatal("dryRun = true, want false by default (explicit opt-in only)")
	}
}

// recordingCommitter proves what the dry-run sink does and does not call.
type recordingCommitter struct {
	mu        sync.Mutex
	committed int
	completed int
	retried   int
	terminal  int
	results   [][]byte
	details   []cutovercontract.FailureDetail
}

func (f *recordingCommitter) CommitClaimFacts(_ context.Context, _ cutovercontract.Lease, result []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.committed++
	f.results = append(f.results, result)
	return nil
}

func (f *recordingCommitter) Complete(_ context.Context, _ cutovercontract.Lease, result []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed++
	f.results = append(f.results, result)
	return nil
}

func (f *recordingCommitter) FailRetryable(_ context.Context, _ cutovercontract.Lease, detail cutovercontract.FailureDetail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retried++
	f.details = append(f.details, detail)
	return nil
}

func (f *recordingCommitter) FailTerminal(_ context.Context, _ cutovercontract.Lease, detail cutovercontract.FailureDetail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.terminal++
	f.details = append(f.details, detail)
	return nil
}

func TestCommitterSatisfiedBySinkAndClient(t *testing.T) {
	var _ Committer = (*compareSink)(nil)
	var _ Committer = (*recordingCommitter)(nil)
}

func TestCompareSinkDropsCommitClaimFacts(t *testing.T) {
	// The shadow path never commits: the sink observes the result shape
	// and drops it with no downstream call.
	downstream := &recordingCommitter{}
	var logged lockedBuffer
	sink := newCompareSink(downstream, slog.New(slog.NewJSONHandler(&logged, nil)))
	lease := cutovercontract.Lease{ClaimID: "c1", LeaseID: "l1", FencingToken: 7}
	result := []byte(`{"facts":[]}`)
	if err := sink.CommitClaimFacts(context.Background(), lease, result); err != nil {
		t.Fatalf("sink.CommitClaimFacts error = %v", err)
	}
	if downstream.committed != 0 {
		t.Fatalf("downstream commit calls = %d, want 0 (shadow mode never commits)", downstream.committed)
	}
	sum := sha256.Sum256(result)
	if got := logged.String(); !strings.Contains(got, fmt.Sprintf("%d", len(result))) ||
		!strings.Contains(got, hex.EncodeToString(sum[:])) {
		t.Fatalf("sink log %q lacks result byte count %d or sha256", got, len(result))
	}
}

func TestCompareSinkNeverCallsComplete(t *testing.T) {
	downstream := &recordingCommitter{}
	var logged lockedBuffer
	sink := newCompareSink(downstream, slog.New(slog.NewJSONHandler(&logged, nil)))
	lease := cutovercontract.Lease{ClaimID: "c1", LeaseID: "l1"}
	result := []byte(`{"ok":true}`)
	if err := sink.Complete(context.Background(), lease, result); err != nil {
		t.Fatalf("sink.Complete error = %v", err)
	}
	if downstream.completed != 0 {
		t.Fatalf("downstream Complete calls = %d, want 0 (shadow mode never completes)", downstream.completed)
	}
	sum := sha256.Sum256(result)
	if got := logged.String(); !strings.Contains(got, fmt.Sprintf("%d", len(result))) ||
		!strings.Contains(got, hex.EncodeToString(sum[:])) {
		t.Fatalf("sink log %q lacks result byte count %d or sha256", got, len(result))
	}
	retryDetail := cutovercontract.FailureDetail{Class: "rate_limited", Message: "slow down", Operation: "collector_run", StatusCode: 429}
	termDetail := cutovercontract.FailureDetail{Class: "auth_denied", Message: "refused", Operation: "collector_run"}
	if err := sink.FailRetryable(context.Background(), lease, retryDetail); err != nil {
		t.Fatalf("sink.FailRetryable error = %v", err)
	}
	if err := sink.FailTerminal(context.Background(), lease, termDetail); err != nil {
		t.Fatalf("sink.FailTerminal error = %v", err)
	}
	if downstream.retried != 1 || downstream.terminal != 1 {
		t.Fatalf("fail-path delegation = retryable %d terminal %d, want 1/1 (only Complete is shadowed)",
			downstream.retried, downstream.terminal)
	}
	if len(downstream.details) != 2 || downstream.details[0] != retryDetail || downstream.details[1] != termDetail {
		t.Fatalf("forwarded details = %+v, want both failure details intact", downstream.details)
	}
}

// setExtensionConfigFile materializes the deploy-pinned extension
// config for an enabled-flow test and points the worker knob at it.
func setExtensionConfigFile(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "extension-config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write extension config: %v", err)
	}
	t.Setenv("ESHU_COMPONENT_COLLECTOR_CONFIG_PATH", path)
}

func TestEnabledConstructionErrorFailsWithoutValues(t *testing.T) {
	secret := "bogus-value-xyz-9f8"
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", "")
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID", "test-producer")
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION", "v0.1.0")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_INSTANCE_ID", "test-instance")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE", "rehearsal:test")
	setExtensionConfigFile(t, `{"collector_instance_id":"test-instance","targets":[]}`)
	t.Setenv("ESHU_WORKFLOW_CLAIM_PLANE_URL", secret)
	t.Setenv("ESHU_EXTENSIONHOST_COLLECTOR_PATH", "sh")
	var stderr lockedBuffer
	code := runWithContext(context.Background(),
		[]string{"--claims-enabled", "--admin-listen=127.0.0.1:0"}, io.Discard, &stderr)
	if code == 0 {
		t.Fatal("run(enabled, bad plane URL) exit = 0, want nonzero startup failure")
	}
	if got := stderr.String(); !strings.Contains(got, "ESHU_WORKFLOW_CLAIM_PLANE_URL") {
		t.Fatalf("stderr %q does not name the offending variable", got)
	}
	if got := stderr.String(); strings.Contains(got, secret) {
		t.Fatalf("stderr leaks the configured value %q", secret)
	}
}

func TestHealthzReflectsMode(t *testing.T) {
	for _, tc := range []struct {
		enabled      bool
		wantMode     string
		wantClaimBit string
	}{
		{false, `"mode":"dark"`, `"claims_enabled":0`},
		{true, `"mode":"enabled"`, `"claims_enabled":1`},
	} {
		telem, err := bootstrapTelemetry(context.Background(), io.Discard, "test-version", tc.enabled, time.Unix(1_700_000_000, 0))
		if err != nil {
			t.Fatalf("bootstrapTelemetry: %v", err)
		}
		mux := newMux("test-version", tc.enabled, telem.metricsHandler())
		defer telem.shutdown(context.Background())
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("enabled=%v /healthz = %d, want 200", tc.enabled, rec.Code)
		}
		if body := rec.Body.String(); !strings.Contains(body, tc.wantMode) ||
			!strings.Contains(body, tc.wantClaimBit) {
			t.Fatalf("enabled=%v /healthz = %q, want %s and %s",
				tc.enabled, body, tc.wantMode, tc.wantClaimBit)
		}
		req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		wantGauge := "extension_host_claims_enabled 0"
		if tc.enabled {
			wantGauge = "extension_host_claims_enabled 1"
		}
		if body := rec.Body.String(); !strings.Contains(body, wantGauge) {
			t.Fatalf("enabled=%v /metrics lacks %q: %q", tc.enabled, wantGauge, body)
		}
	}
}

// emptyQueuePlane answers every ClaimNext with the spec empty-queue 404 so
// the loop polls without ever invoking the runner or the commit path.
func emptyQueuePlane(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"not_found","message":"empty"}`)
	}))
}

func TestSignalCancelStopsEnabledLoop(t *testing.T) {
	plane := emptyQueuePlane(t)
	defer plane.Close()
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", "")
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID", "test-producer")
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION", "v0.1.0")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_INSTANCE_ID", "test-instance")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE", "rehearsal:test")
	setExtensionConfigFile(t, `{"collector_instance_id":"test-instance","targets":[]}`)
	t.Setenv("ESHU_WORKFLOW_CLAIM_PLANE_URL", plane.URL)
	t.Setenv("ESHU_COMPONENT_COLLECTOR_POLL_INTERVAL", "10ms")
	t.Setenv("ESHU_EXTENSIONHOST_COLLECTOR_PATH", "sh")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr lockedBuffer
	done := make(chan int, 1)
	go func() {
		done <- runWithContext(ctx,
			[]string{"--claims-enabled", "--dry-run", "--admin-listen=127.0.0.1:0"},
			io.Discard, &stderr)
	}()
	addr := ""
	for i := 0; i < 200; i++ {
		addr = scanAddr(stderr.String())
		if addr != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if addr == "" {
		t.Fatalf("no startup addr logged in %q", stderr.String())
	}
	health := ""
	for i := 0; i < 100; i++ {
		//nolint:G107,NOSEC // test-local loopback probe at the logged enabled addr.
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			health = string(body)
			if resp.StatusCode == http.StatusOK && strings.Contains(health, `"claims_enabled":1`) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(health, `"claims_enabled":1`) {
		t.Fatalf("enabled /healthz = %q, want claims_enabled 1", health)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("enabled run exit = %d, want 0 after cancel", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("enabled run did not exit after context cancel")
	}
}

// stubRunner completes every held claim immediately with a complete-state
// result: only state "complete" reaches the single-call commit lane.
type stubRunner struct{}

func (stubRunner) RunCollector(context.Context, []byte) ([]byte, error) {
	return []byte(`{"protocol_version":"collector-sdk/v1alpha1","state":"complete","facts":[]}`), nil
}

func TestEnabledFlowClaimsWithDistinctInstanceID(t *testing.T) {
	// Composition proof for the 8877 instance-id defect: with a producer
	// id that differs from the collector instance id, the worker-built
	// request must still pass the production client's selector
	// validation and reach the plane carrying the dedicated instance
	// knob. The loop absorbs ClaimNext errors as backoff, so the
	// half-proofs (worker selector shape, client acceptance, enabled
	// smoke) all stay green through a worker/client desync — only this
	// path proves the shipped wiring claims.
	var mu sync.Mutex
	var selectors []cutovercontract.ClaimSelector
	var order []string
	var commits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/workflow.v1/ClaimNext":
			var req cutovercontract.ClaimRequest
			if err := json.Unmarshal(body, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			selectors = append(selectors, req.Selector)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"issued":true,`+
				`"grant":{"work_item":{"work_item_id":"w1","scope_id":"scope-1",`+
				`"source_run_id":"sr-1","generation_id":"gen-1","source_system":"src-1",`+
				`"attempt_count":9},`+
				`"claim":{"claim_id":"c1","fencing_token":7}}}`)
		case "/workflow.v1/CommitClaimFacts":
			mu.Lock()
			order = append(order, "commit")
			commits = append(commits, string(body))
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "/workflow.v1/CompleteClaim", "/workflow.v1/HeartbeatClaim":
			mu.Lock()
			if r.URL.Path == "/workflow.v1/CompleteClaim" {
				order = append(order, "complete")
			}
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"not_found","message":"empty"}`)
		}
	}))
	defer srv.Close()

	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID", "producer-9")
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION", "v0.1.0")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_INSTANCE_ID", "instance-7")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE", "rehearsal:test")
	setExtensionConfigFile(t, `{"collector_instance_id":"instance-7","targets":[]}`)
	t.Setenv("ESHU_WORKFLOW_CLAIM_PLANE_URL", srv.URL)
	t.Setenv("ESHU_COMPONENT_COLLECTOR_POLL_INTERVAL", "10ms")

	wcfg, err := worker.ConfigFromEnv(os.Getenv)
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	plane, err := newClaimPlaneClient(wcfg)
	if err != nil {
		t.Fatalf("newClaimPlaneClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := worker.Loop(ctx, wcfg, stubRunner{}, plane); err != nil {
		t.Fatalf("Loop: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(selectors) == 0 {
		t.Fatal("no ClaimNext reached the stub plane: distinct ids claim nothing")
	}
	for _, sel := range selectors {
		if sel.CollectorKind != wcfg.Scopes {
			t.Errorf("collector_kind = %q, want scopes %q", sel.CollectorKind, wcfg.Scopes)
		}
		if sel.CollectorInstanceID != "instance-7" {
			t.Errorf("collector_instance_id = %q, want the dedicated instance knob", sel.CollectorInstanceID)
		}
		if sel.OwnerID != "producer-9" {
			t.Errorf("owner_id = %q, want the holder", sel.OwnerID)
		}
		if sel.ClaimID == "" {
			t.Error("claim id is empty, want a fresh nonce per poll")
		}
	}
	if len(order) == 0 || order[0] != "commit" {
		t.Fatalf("outcome order = %v, want commit first (commit-then-complete)", order)
	}
	foundComplete := false
	for _, op := range order {
		if op == "complete" {
			foundComplete = true
		}
	}
	if !foundComplete {
		t.Error("no CompleteClaim reached the stub plane after the commit ack")
	}
	if len(commits) == 0 {
		t.Fatal("no CommitClaimFacts body recorded")
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(commits[0]), &envelope); err != nil {
		t.Fatalf("commit body is not JSON: %v", err)
	}
	if string(envelope["fencing_token"]) != `7` {
		t.Errorf("commit fencing_token = %s, want the grant epoch token 7", envelope["fencing_token"])
	}
	if string(envelope["result_json"]) != `{"protocol_version":"collector-sdk/v1alpha1","state":"complete","facts":[]}` {
		t.Errorf("commit result_json = %s, want the exact complete-state stub-runner bytes", envelope["result_json"])
	}
}
