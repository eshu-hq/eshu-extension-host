// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"context"
	"encoding/json"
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
)

func writeActivationsFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "activations.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write activations: %v", err)
	}
	return path
}

func TestMultiActivationConcurrentLoopsAndCleanCancel(t *testing.T) {
	var mu sync.Mutex
	seenInstances := map[string]int{}
	bothPolled := make(chan struct{})
	var closeBoth sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/workflow.v1/ClaimNext" {
			var req cutovercontract.ClaimRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			seenInstances[req.Selector.CollectorInstanceID]++
			if seenInstances["inst-a"] > 0 && seenInstances["inst-b"] > 0 {
				closeBoth.Do(func() { close(bothPolled) })
			}
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"not_found","message":"empty"}`)
	}))
	defer srv.Close()

	cfgFile := filepath.Join(t.TempDir(), "ext.json")
	if err := os.WriteFile(cfgFile, []byte(`{"collector_instance_id":"inst-b","targets":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	writeTestExecutable(t, filepath.Join(home, "collector"))
	grantsJSON := `[{"producer_id":"prod-b","version":"v1.0.0","kind":"repo","schema_versions":["v1"],"scope":"component","expires_at":"2099-01-01T00:00:00Z","revoked":false}]`
	if err := os.WriteFile(filepath.Join(home, "grants.json"), []byte(grantsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	activations := `[
		{
			"instance_id": "inst-a",
			"producer_id": "prod-a",
			"producer_version": "v1.0.0",
			"scope_kind": "github",
			"scopes": "github",
			"config_handle": "handle-a",
			"collector_path": "sh",
			"extension_config": {"collector_instance_id": "inst-a", "targets": []},
			"sdk_protocol": "collector-sdk/v1alpha1",
			"max_result_pages": 16,
			"poll_interval": "10ms",
			"lease_ttl": "30s",
			"max_attempts": 5
		},
		{
			"instance_id": "inst-b",
			"producer_id": "prod-b",
			"producer_version": "v1.0.0",
			"config_handle": "handle-b",
			"component_home": ` + jsonString(t, home) + `,
			"config_path": ` + jsonString(t, cfgFile) + `,
			"poll_interval": "10ms"
		}
	]`
	actPath := writeActivationsFile(t, activations)

	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", "")
	t.Setenv("ESHU_EXTENSIONHOST_ACTIVATIONS_PATH", actPath)
	t.Setenv("ESHU_WORKFLOW_CLAIM_PLANE_URL", srv.URL)
	t.Setenv("ESHU_GITHUB_APP_ID", "")
	t.Setenv("ESHU_GITHUB_APP_PRIVATE_KEY", "")
	t.Setenv("ESHU_GITHUB_APP_INSTALLATIONS", "")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr lockedBuffer
	done := make(chan int, 1)
	go func() {
		done <- runWithContext(ctx, []string{"--claims-enabled", "--dry-run", "--admin-listen=127.0.0.1:0"}, io.Discard, &stderr)
	}()

	select {
	case <-bothPolled:
	case <-time.After(5 * time.Second):
		mu.Lock()
		gotA, gotB := seenInstances["inst-a"], seenInstances["inst-b"]
		mu.Unlock()
		t.Fatalf("expected both activations to poll concurrently, got inst-a=%d inst-b=%d; stderr=%s", gotA, gotB, stderr.String())
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code = %d, want 0; stderr=%s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("multi-activation run did not stop cleanly on cancel")
	}
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBuildMultiActivationsFailClosedValidation(t *testing.T) {
	dir := t.TempDir()
	nonExec := filepath.Join(dir, "secret-non-exec-path")
	if err := os.WriteFile(nonExec, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	badJSONCfg := filepath.Join(dir, "bad-ext.json")
	if err := os.WriteFile(badJSONCfg, []byte(`["not-an-object"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	validCfg := filepath.Join(dir, "valid-ext.json")
	if err := os.WriteFile(validCfg, []byte(`{"secret_val":"dont-leak-999"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	secretVal := "dont-leak-999"

	baseEntry := func(overrides map[string]any) string {
		m := map[string]any{
			"instance_id":      "inst-1",
			"producer_id":      "prod-1",
			"producer_version": "v1.0.0",
			"config_handle":    "handle-1",
			"collector_path":   "sh",
			"extension_config": map[string]any{"secret": secretVal},
		}
		for k, v := range overrides {
			if v == nil {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		b, err := json.Marshal([]any{m})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	emptyHome := t.TempDir()
	cases := []struct {
		name     string
		planeURL string
		raw      string
		missing  bool
		wantSub  string
		noLeak   string
	}{
		{"missing plane url", "", `[]`, false, envClaimPlaneURL, ""},
		{"bad plane scheme", "ftp://plane.internal", `[]`, false, envClaimPlaneURL, "plane.internal"},
		{"missing file", "https://plane.internal", "", true, envActivationsPath, ""},
		{"bad json", "https://plane.internal", `{not-array`, false, envActivationsPath, "not-array"},
		{"trailing json", "https://plane.internal", `[{"instance_id":"a"}] []`, false, envActivationsPath, ""},
		{"empty array", "https://plane.internal", `[]`, false, envActivationsPath, ""},
		{"missing instance_id", "https://plane.internal", baseEntry(map[string]any{"instance_id": ""}), false, "instance_id", secretVal},
		{"missing producer_id", "https://plane.internal", baseEntry(map[string]any{"producer_id": ""}), false, "producer_id", secretVal},
		{"missing producer_version", "https://plane.internal", baseEntry(map[string]any{"producer_version": ""}), false, "producer_version", secretVal},
		{"missing config_handle", "https://plane.internal", baseEntry(map[string]any{"config_handle": ""}), false, "config_handle", secretVal},
		{"missing both config sources", "https://plane.internal", baseEntry(map[string]any{"extension_config": nil}), false, "config_path", ""},
		{"both config_path and extension_config", "https://plane.internal", baseEntry(map[string]any{"config_path": validCfg}), false, "not both", secretVal},
		{"unreadable config_path", "https://plane.internal", baseEntry(map[string]any{"extension_config": nil, "config_path": filepath.Join(dir, "nope.json")}), false, "config_path", "nope.json"},
		{"non-object config_path", "https://plane.internal", baseEntry(map[string]any{"extension_config": nil, "config_path": badJSONCfg}), false, "config_path", badJSONCfg},
		{"missing collector_path and home", "https://plane.internal", baseEntry(map[string]any{"collector_path": ""}), false, "collector_path", secretVal},
		{"unexecutable collector_path", "https://plane.internal", baseEntry(map[string]any{"collector_path": nonExec}), false, "collector_path", nonExec},
		{"empty component_home", "https://plane.internal", baseEntry(map[string]any{"collector_path": "", "component_home": emptyHome}), false, "component_home", emptyHome},
		{"bad sdk_protocol", "https://plane.internal", baseEntry(map[string]any{"sdk_protocol": "v999"}), false, envActivationsPath, "v999"},
		{"negative max_result_pages", "https://plane.internal", baseEntry(map[string]any{"max_result_pages": -1}), false, "max_result_pages", ""},
		{"negative max_attempts", "https://plane.internal", baseEntry(map[string]any{"max_attempts": -1}), false, "max_attempts", ""},
		{"bad poll_interval", "https://plane.internal", baseEntry(map[string]any{"poll_interval": "0s"}), false, "poll_interval", ""},
		{"bad lease_ttl", "https://plane.internal", baseEntry(map[string]any{"lease_ttl": "not-a-dur"}), false, "lease_ttl", "not-a-dur"},
		{"tiny lease_ttl", "https://plane.internal", baseEntry(map[string]any{"lease_ttl": "2ns"}), false, "lease_ttl", ""},
		{
			name:     "duplicate instance_id",
			planeURL: "https://plane.internal",
			raw: `[
				{"instance_id":"dup-1","producer_id":"p1","producer_version":"v1","config_handle":"h1","collector_path":"sh","extension_config":{}},
				{"instance_id":"dup-1","producer_id":"p2","producer_version":"v1","config_handle":"h2","collector_path":"sh","extension_config":{}}
			]`,
			wantSub: "duplicate instance_id",
		},
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "missing-activations.json")
			if !tc.missing {
				path = writeActivationsFile(t, tc.raw)
			}
			_, err := buildMultiActivations(getenvWith(map[string]string{
				envClaimPlaneURL:   tc.planeURL,
				envActivationsPath: path,
			}), nil, false, logger, io.Discard)
			if err == nil {
				t.Fatalf("%s: got nil error, want fail-closed", tc.name)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("%s: error %q lacks %q", tc.name, err.Error(), tc.wantSub)
			}
			if tc.noLeak != "" && strings.Contains(err.Error(), tc.noLeak) {
				t.Errorf("%s: error %q leaked %q", tc.name, err.Error(), tc.noLeak)
			}
		})
	}
}

func TestResolveActivationScopesFallbackMatrix(t *testing.T) {
	for _, tc := range []struct {
		inScopes, inKind     string
		wantScopes, wantKind string
	}{
		{"", "", "component", "component"},
		{"github", "", "github", "github"},
		{"", "repo", "repo", "repo"},
		{"github", "repo", "github", "repo"},
	} {
		gotS, gotK := resolveActivationScopes(tc.inScopes, tc.inKind)
		if gotS != tc.wantScopes || gotK != tc.wantKind {
			t.Errorf("resolveActivationScopes(%q,%q) = (%q,%q), want (%q,%q)",
				tc.inScopes, tc.inKind, gotS, gotK, tc.wantScopes, tc.wantKind)
		}
	}
}

func TestActivationRunnerArgsAndStdoutLimit(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "collector")
	writeTestExecutable(t, bin)
	raw := `[
		{
			"instance_id": "tempo-cx-qa",
			"producer_id": "dev.eshu.collector.tempo",
			"producer_version": "0.1.3",
			"scopes": "tempo",
			"scope_kind": "trace_source",
			"config_handle": "rehearsal:tempo",
			"collector_path": "` + bin + `",
			"collector_args": ["--sdk-stdio"],
			"stdout_limit_bytes": 67108864,
			"extension_config": {"targets": []}
		}
	]`
	path := writeActivationsFile(t, raw)
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	acts, err := buildMultiActivations(getenvWith(map[string]string{
		envClaimPlaneURL:   "http://claim-plane:8080",
		envActivationsPath: path,
	}), nil, false, logger, io.Discard)
	if err != nil {
		t.Fatalf("buildMultiActivations() error = %v", err)
	}
	if len(acts) != 1 {
		t.Fatalf("len(acts) = %d, want 1", len(acts))
	}
	if len(acts[0].runner.Args) != 1 || acts[0].runner.Args[0] != "--sdk-stdio" {
		t.Fatalf("runner.Args = %v, want [--sdk-stdio]", acts[0].runner.Args)
	}
	if acts[0].runner.StdoutLimit != 67108864 {
		t.Fatalf("runner.StdoutLimit = %d, want 67108864", acts[0].runner.StdoutLimit)
	}

	negRaw := `[{"instance_id":"a","producer_id":"p","producer_version":"1","config_handle":"h","collector_path":"` + bin + `","stdout_limit_bytes":-1,"extension_config":{}}]`
	if _, err := buildMultiActivations(getenvWith(map[string]string{
		envClaimPlaneURL:   "http://claim-plane:8080",
		envActivationsPath: writeActivationsFile(t, negRaw),
	}), nil, false, logger, io.Discard); err == nil || !strings.Contains(err.Error(), "stdout_limit_bytes") {
		t.Fatalf("negative stdout_limit_bytes error = %v, want stdout_limit_bytes error", err)
	}
}

func TestSingleActivationRunnerArgsAndStdoutLimitEnv(t *testing.T) {
	args, err := resolveCollectorArgs(getenvWith(map[string]string{}))
	if err != nil || len(args) != 0 {
		t.Fatalf("empty args = (%v, %v), want (nil, nil)", args, err)
	}
	args, err = resolveCollectorArgs(getenvWith(map[string]string{envCollectorArgs: `["--sdk-stdio"]`}))
	if err != nil || len(args) != 1 || args[0] != "--sdk-stdio" {
		t.Fatalf("valid args = (%v, %v), want ([--sdk-stdio], nil)", args, err)
	}
	if _, err := resolveCollectorArgs(getenvWith(map[string]string{envCollectorArgs: `not-json`})); err == nil || !strings.Contains(err.Error(), envCollectorArgs) {
		t.Fatalf("invalid args error = %v, want %s", err, envCollectorArgs)
	}

	limit, err := resolveStdoutLimit(getenvWith(map[string]string{}))
	if err != nil || limit != 0 {
		t.Fatalf("empty limit = (%d, %v), want (0, nil)", limit, err)
	}
	limit, err = resolveStdoutLimit(getenvWith(map[string]string{envStdoutLimitBytes: "67108864"}))
	if err != nil || limit != 67108864 {
		t.Fatalf("valid limit = (%d, %v), want (67108864, nil)", limit, err)
	}
	for _, bad := range []string{"0", "-5", "abc"} {
		if _, err := resolveStdoutLimit(getenvWith(map[string]string{envStdoutLimitBytes: bad})); err == nil || !strings.Contains(err.Error(), envStdoutLimitBytes) {
			t.Fatalf("bad limit %q error = %v, want %s", bad, err, envStdoutLimitBytes)
		}
	}
}
