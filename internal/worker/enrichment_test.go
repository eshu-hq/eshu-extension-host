// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

type fakeTokenProvider struct {
	mu    sync.Mutex
	calls [][2]string
	token string
	err   error
}

func (f *fakeTokenProvider) MintToken(_ context.Context, scopeID, installationKey string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, [2]string{scopeID, installationKey})
	return f.token, f.err
}

type fakeRetryableTokenErr struct {
	class      string
	status     int
	retryAfter time.Duration
}

func (e *fakeRetryableTokenErr) Error() string                  { return "transient mint failure" }
func (e *fakeRetryableTokenErr) FailureClass() string           { return e.class }
func (e *fakeRetryableTokenErr) FailureStatusCode() int         { return e.status }
func (e *fakeRetryableTokenErr) RetryAfterDelay() time.Duration { return e.retryAfter }
func (e *fakeRetryableTokenErr) Retryable() bool                { return true }

type readCapablePlane struct {
	*fakePlane
	mu        sync.Mutex
	runIDs    []string
	runStatus cutovercontract.RunStatus
	runErr    error
}

var _ cutovercontract.RunStatusReader = (*readCapablePlane)(nil)

func (r *readCapablePlane) GetRunStatus(_ context.Context, runID string) (cutovercontract.RunStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runIDs = append(r.runIDs, runID)
	return r.runStatus, r.runErr
}

func TestLoopRejectsStaticHostGitHubAppTokenWhenProviderActive(t *testing.T) {
	cfg := testConfig()
	cfg.TokenProvider = &fakeTokenProvider{token: "ghs_tok"}
	cfg.ExtensionConfig = map[string]any{
		HostMintedGitHubTokenKey: "forged-static-token",
	}
	err := Loop(context.Background(), cfg, &fakeRunner{}, &fakePlane{})
	if err == nil {
		t.Fatal("Loop = nil error, want refusal for static host_github_app_token")
	}
	if !strings.Contains(err.Error(), HostMintedGitHubTokenKey) {
		t.Fatalf("error %q does not name %q", err.Error(), HostMintedGitHubTokenKey)
	}
	if strings.Contains(err.Error(), "forged-static-token") {
		t.Fatalf("error %q leaked static value", err.Error())
	}
}

func TestServeOneInjectsHostMintedTokenOnlyForOptedInTargets(t *testing.T) {
	provider := &fakeTokenProvider{token: "ghs_minted_1"}
	cfg := testConfig()
	cfg.TokenProvider = provider
	cfg.ExtensionConfig = map[string]any{
		"targets": []any{
			map[string]any{"scope_id": "scope-minted", "auth_mode": HostMintedAuthMode},
			map[string]any{"scope_id": "scope-static", "auth_mode": "static"},
			map[string]any{"scope_id": "vuln-intel://ghsa/reviewed", "auth_mode": HostMintedAuthMode},
		},
	}

	// Opted-in scope receives host_github_app_token object.
	var gotReq map[string]any
	runner := &fakeRunner{run: func(_ context.Context, contract []byte) ([]byte, error) {
		_ = json.Unmarshal(contract, &gotReq)
		return completeResult(), nil
	}}
	plane := &fakePlane{}
	lease := testLease()
	lease.ScopeID = "scope-minted"
	serveOne(context.Background(), cfg, runner, plane, lease)
	cfgMap, _ := gotReq["config"].(map[string]any)
	tokObj, _ := cfgMap[HostMintedGitHubTokenKey].(map[string]any)
	if tokObj["token"] != "ghs_minted_1" || tokObj["scope_id"] != "scope-minted" {
		t.Fatalf("injected token = %+v, want {ghs_minted_1, scope-minted}", tokObj)
	}
	// Static config map on cfg must not have been mutated.
	if _, mutated := cfg.ExtensionConfig[HostMintedGitHubTokenKey]; mutated {
		t.Fatal("cfg.ExtensionConfig was mutated by per-claim token injection")
	}

	// Non-opted-in scope gets no mint call and no token key.
	gotReq = nil
	lease.ScopeID = "scope-static"
	serveOne(context.Background(), cfg, runner, plane, lease)
	cfgMap, _ = gotReq["config"].(map[string]any)
	if _, present := cfgMap[HostMintedGitHubTokenKey]; present {
		t.Fatalf("static target unexpectedly received %s", HostMintedGitHubTokenKey)
	}
	if len(provider.calls) != 1 {
		t.Fatalf("provider calls = %d, want 1 (static target must not mint)", len(provider.calls))
	}

	// GHSA window scope inherits its stream anchor's auth_mode and passes anchor as installation key.
	gotReq = nil
	lease.ScopeID = "vuln-intel://ghsa/reviewed/_window/100-200"
	serveOne(context.Background(), cfg, runner, plane, lease)
	if len(provider.calls) != 2 || provider.calls[1][1] != "vuln-intel://ghsa/reviewed" {
		t.Fatalf("ghsa window provider calls = %+v, want anchor fallback", provider.calls)
	}
}

func TestServeOneTokenMintFailuresRouteCorrectly(t *testing.T) {
	baseCfg := testConfig()
	baseCfg.ExtensionConfig = map[string]any{
		"targets": []any{
			map[string]any{"scope_id": "scope-1", "auth_mode": HostMintedAuthMode},
		},
	}

	t.Run("unmapped auth_denied fails terminal zero child launch", func(t *testing.T) {
		cfg := baseCfg
		cfg.TokenProvider = &fakeTokenProvider{err: cutovercontract.ErrAuthDenied}
		runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) {
			t.Fatal("runner must not launch on token denial")
			return nil, nil
		}}
		plane := &fakePlane{}
		serveOne(context.Background(), cfg, runner, plane, testLease())
		fails := plane.failCalls("FailTerminal")
		if len(fails) != 1 || fails[0].detail.Class != "auth_denied" {
			t.Fatalf("FailTerminal = %+v, want auth_denied", fails)
		}
	})

	t.Run("empty token fails terminal auth_denied", func(t *testing.T) {
		cfg := baseCfg
		cfg.TokenProvider = &fakeTokenProvider{token: "   "}
		plane := &fakePlane{}
		serveOne(context.Background(), cfg, &fakeRunner{}, plane, testLease())
		if fails := plane.failCalls("FailTerminal"); len(fails) != 1 || fails[0].detail.Class != "auth_denied" {
			t.Fatalf("FailTerminal = %+v, want auth_denied", fails)
		}
	})

	t.Run("unknown provider error fails terminal auth_denied", func(t *testing.T) {
		cfg := baseCfg
		cfg.TokenProvider = &fakeTokenProvider{err: errors.New("unexpected provider panic-like error")}
		plane := &fakePlane{}
		serveOne(context.Background(), cfg, &fakeRunner{}, plane, testLease())
		if fails := plane.failCalls("FailTerminal"); len(fails) != 1 || fails[0].detail.Class != "auth_denied" {
			t.Fatalf("FailTerminal = %+v, want auth_denied", fails)
		}
	})

	t.Run("retryable provider error fails retryable with backoff", func(t *testing.T) {
		cfg := baseCfg
		cfg.TokenProvider = &fakeTokenProvider{
			err: &fakeRetryableTokenErr{class: "rate_limited", status: 429, retryAfter: 45 * time.Second},
		}
		plane := &fakePlane{}
		lease := testLease()
		lease.Attempt = 1
		serveOne(context.Background(), cfg, &fakeRunner{}, plane, lease)
		fails := plane.failCalls("FailRetryable")
		if len(fails) != 1 || fails[0].detail.Class != "rate_limited" || fails[0].detail.StatusCode != 429 {
			t.Fatalf("FailRetryable = %+v, want rate_limited/429", fails)
		}
	})
}

func TestServeOneGoReachabilityDerivedTargetAndOwnerMint(t *testing.T) {
	scopeID := "go-reachability://repository:r_0123abcd"
	commitSHA := strings.Repeat("a", 40)
	requestedScopeSet := `{"collector_instance_id":"scanner-1","analyzer":"go_reachability","targets":[{` +
		`"scope_id":"` + scopeID + `",` +
		`"target_kind":"repository",` +
		`"repository_id":"repository:r_0123abcd",` +
		`"source_commit_sha":"` + commitSHA + `",` +
		`"clone_url":"https://github.com/Eshu-HQ/demo-repo",` +
		`"acceptance_unit_id":"` + scopeID + `"}]}`

	provider := &fakeTokenProvider{token: "ghs_derived_tok"}
	cfg := testConfig()
	cfg.TokenProvider = provider
	cfg.ExtensionConfig = map[string]any{"collector_instance_id": "scanner-1"}

	var gotReq map[string]any
	runner := &fakeRunner{run: func(_ context.Context, contract []byte) ([]byte, error) {
		_ = json.Unmarshal(contract, &gotReq)
		return completeResult(), nil
	}}
	plane := &readCapablePlane{
		fakePlane: &fakePlane{},
		runStatus: cutovercontract.RunStatus{RunID: "run-55", RequestedScopeSet: requestedScopeSet},
	}
	lease := testLease()
	lease.RunID = "run-55"
	lease.ScopeID = scopeID

	serveOne(context.Background(), cfg, runner, plane, lease)
	if len(plane.runIDs) != 1 || plane.runIDs[0] != "run-55" {
		t.Fatalf("GetRunStatus calls = %v, want [run-55]", plane.runIDs)
	}
	cfgMap, _ := gotReq["config"].(map[string]any)
	derived, _ := cfgMap[HostDerivedTargetKey].(map[string]any)
	if derived["clone_url"] != "https://github.com/Eshu-HQ/demo-repo" || derived["source_commit_sha"] != commitSHA {
		t.Fatalf("host_derived_target = %+v", derived)
	}
	tokObj, _ := cfgMap[HostMintedGitHubTokenKey].(map[string]any)
	if tokObj["token"] != "ghs_derived_tok" || tokObj["scope_id"] != scopeID {
		t.Fatalf("host_github_app_token = %+v", tokObj)
	}
	if len(provider.calls) != 1 || provider.calls[0][1] != "github-owner:github.com/eshu-hq" {
		t.Fatalf("provider calls = %+v, want normalized github-owner:github.com/eshu-hq", provider.calls)
	}
}

func TestServeOneGoReachabilityErrors(t *testing.T) {
	scopeID := "go-reachability://repository:r_0123abcd"
	cfg := testConfig()
	lease := testLease()
	lease.ScopeID = scopeID

	// Blank run id -> terminal.
	planeBlank := &readCapablePlane{fakePlane: &fakePlane{}}
	serveOne(context.Background(), cfg, &fakeRunner{}, planeBlank, lease)
	if len(planeBlank.failCalls("FailTerminal")) != 1 {
		t.Fatalf("blank runID did not fail terminal: %v", planeBlank.ops())
	}

	// ErrRunNotFound -> terminal.
	lease.RunID = "run-missing"
	planeNotFound := &readCapablePlane{fakePlane: &fakePlane{}, runErr: cutovercontract.ErrRunNotFound}
	serveOne(context.Background(), cfg, &fakeRunner{}, planeNotFound, lease)
	if len(planeNotFound.failCalls("FailTerminal")) != 1 {
		t.Fatalf("ErrRunNotFound did not fail terminal: %v", planeNotFound.ops())
	}

	// Transient GetRunStatus error -> retryable.
	planeTransient := &readCapablePlane{fakePlane: &fakePlane{}, runErr: errors.New("db timeout")}
	serveOne(context.Background(), cfg, &fakeRunner{}, planeTransient, lease)
	if len(planeTransient.failCalls("FailRetryable")) != 1 {
		t.Fatalf("transient GetRunStatus error did not fail retryable: %v", planeTransient.ops())
	}

	// Invalid target payload -> terminal.
	planeBadTarget := &readCapablePlane{
		fakePlane: &fakePlane{},
		runStatus: cutovercontract.RunStatus{RunID: "run-1", RequestedScopeSet: `{"targets":[{"scope_id":"` + scopeID + `","target_kind":"repository","repository_id":"repository:r_0123abcd","source_commit_sha":"short","clone_url":"https://github.com/a/b"}]}`},
	}
	serveOne(context.Background(), cfg, &fakeRunner{}, planeBadTarget, lease)
	if len(planeBadTarget.failCalls("FailTerminal")) != 1 {
		t.Fatalf("invalid target did not fail terminal: %v", planeBadTarget.ops())
	}
}

func TestServeOneSlotScopeQueriesAndCVEIDsViaRunStatusReader(t *testing.T) {
	t.Run("OSV slot queries injected onto child claim", func(t *testing.T) {
		scopeID := "vuln-intel://osv/npm/_slot/3/0"
		var gotReq struct {
			Claim struct {
				ScopeQueries []childScopeQuery `json:"scope_queries"`
			} `json:"claim"`
		}
		runner := &fakeRunner{run: func(_ context.Context, contract []byte) ([]byte, error) {
			_ = json.Unmarshal(contract, &gotReq)
			return completeResult(), nil
		}}
		plane := &readCapablePlane{
			fakePlane: &fakePlane{},
			runStatus: cutovercontract.RunStatus{
				RunID:             "run-osv",
				RequestedScopeSet: `{"targets":[{"scope_id":"` + scopeID + `","queries":[{"package_name":"left-pad","version":"1.3.0"}]}]}`,
			},
		}
		lease := testLease()
		lease.RunID = "run-osv"
		lease.ScopeID = scopeID
		serveOne(context.Background(), testConfig(), runner, plane, lease)
		if len(gotReq.Claim.ScopeQueries) != 1 || gotReq.Claim.ScopeQueries[0].Ecosystem != "npm" || gotReq.Claim.ScopeQueries[0].Package != "left-pad" {
			t.Fatalf("scope_queries = %+v, want [{npm left-pad 1.3.0}]", gotReq.Claim.ScopeQueries)
		}
	})

	t.Run("EPSS findings slot CVE IDs injected onto child claim", func(t *testing.T) {
		scopeID := "vuln-intel://first_epss/_slot/5/0"
		var gotReq struct {
			Claim struct {
				ScopeCVEIDs []string `json:"scope_cve_ids"`
			} `json:"claim"`
		}
		runner := &fakeRunner{run: func(_ context.Context, contract []byte) ([]byte, error) {
			_ = json.Unmarshal(contract, &gotReq)
			return completeResult(), nil
		}}
		plane := &readCapablePlane{
			fakePlane: &fakePlane{},
			runStatus: cutovercontract.RunStatus{
				RunID:             "run-epss",
				RequestedScopeSet: `[{"scope_id":"` + scopeID + `","cve_ids":["CVE-2026-0001","CVE-2026-0002"]}]`,
			},
		}
		lease := testLease()
		lease.RunID = "run-epss"
		lease.ScopeID = scopeID
		serveOne(context.Background(), testConfig(), runner, plane, lease)
		if len(gotReq.Claim.ScopeCVEIDs) != 2 || gotReq.Claim.ScopeCVEIDs[0] != "CVE-2026-0001" {
			t.Fatalf("scope_cve_ids = %+v", gotReq.Claim.ScopeCVEIDs)
		}
	})

	t.Run("malformed slot entry fails terminal", func(t *testing.T) {
		scopeID := "vuln-intel://first_epss/_slot/5/0"
		plane := &readCapablePlane{
			fakePlane: &fakePlane{},
			runStatus: cutovercontract.RunStatus{RunID: "run-epss", RequestedScopeSet: `[{"scope_id":"` + scopeID + `","cve_ids":[]}]`},
		}
		lease := testLease()
		lease.RunID = "run-epss"
		lease.ScopeID = scopeID
		serveOne(context.Background(), testConfig(), &fakeRunner{}, plane, lease)
		if len(plane.failCalls("FailTerminal")) != 1 {
			t.Fatalf("empty cve_ids did not fail terminal: %v", plane.ops())
		}
	})
}
