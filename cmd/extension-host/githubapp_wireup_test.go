// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-extension-host/internal/githubapp"
	"github.com/eshu-hq/eshu-extension-host/internal/worker"
)

func testRSAPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))
}

func TestRunEnabledRejectsPartialGitHubAppEnvWithoutLeakingSecrets(t *testing.T) {
	secret := "TOP-SECRET-KEY-VALUE-888"
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", "")
	t.Setenv("ESHU_EXTENSIONHOST_ACTIVATIONS_PATH", "")
	t.Setenv("ESHU_GITHUB_APP_ID", "12345")
	t.Setenv("ESHU_GITHUB_APP_PRIVATE_KEY", secret)
	t.Setenv("ESHU_GITHUB_APP_INSTALLATIONS", "")

	var stderr lockedBuffer
	code := runWithContext(context.Background(), []string{"--claims-enabled", "--admin-listen=127.0.0.1:0"}, io.Discard, &stderr)
	if code == 0 {
		t.Fatal("runEnabled with partial GitHub App config = 0, want fail-closed")
	}
	out := stderr.String()
	if !strings.Contains(out, githubapp.EnvInstallations) {
		t.Fatalf("stderr %q does not name missing %s", out, githubapp.EnvInstallations)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("stderr %q leaked secret value", out)
	}
}

func TestRunEnabledRejectsStaticHostGitHubAppTokenAtStartup(t *testing.T) {
	pemKey := testRSAPEM(t)
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_ENABLED", "")
	t.Setenv("ESHU_EXTENSIONHOST_ACTIVATIONS_PATH", "")
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID", "test-producer")
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION", "v0.1.0")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_INSTANCE_ID", "test-instance")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE", "rehearsal:test")
	setExtensionConfigFile(t, `{"host_github_app_token":"forged-static-secret","targets":[]}`)
	t.Setenv("ESHU_WORKFLOW_CLAIM_PLANE_URL", "https://plane.internal")
	t.Setenv("ESHU_EXTENSIONHOST_COLLECTOR_PATH", "sh")
	t.Setenv("ESHU_GITHUB_APP_ID", "12345")
	t.Setenv("ESHU_GITHUB_APP_PRIVATE_KEY", pemKey)
	t.Setenv("ESHU_GITHUB_APP_INSTALLATIONS", `{"scope-1":99}`)

	var stderr lockedBuffer
	code := runWithContext(context.Background(), []string{"--claims-enabled", "--admin-listen=127.0.0.1:0"}, io.Discard, &stderr)
	if code == 0 {
		t.Fatal("runEnabled with static host_github_app_token = 0, want fail-closed")
	}
	out := stderr.String()
	if !strings.Contains(out, worker.HostMintedGitHubTokenKey) {
		t.Fatalf("stderr %q does not name %s", out, worker.HostMintedGitHubTokenKey)
	}
	if strings.Contains(out, "forged-static-secret") {
		t.Fatalf("stderr %q leaked static token value", out)
	}
}

func TestBuildSingleActivationScrubsGitHubAppEnvUnconditionallyAndPreservesRunStatusReader(t *testing.T) {
	setExtensionConfigFile(t, `{"collector_instance_id":"inst-1","targets":[]}`)
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID", "prod-1")
	t.Setenv("ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION", "v1.0.0")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_INSTANCE_ID", "inst-1")
	t.Setenv("ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE", "handle-1")
	t.Setenv("ESHU_WORKFLOW_CLAIM_PLANE_URL", "https://plane.internal")
	t.Setenv("ESHU_EXTENSIONHOST_COLLECTOR_PATH", "sh")

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	act, err := buildSingleActivation(func(k string) string {
		return map[string]string{
			"ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID":      "prod-1",
			"ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION": "v1.0.0",
			"ESHU_COMPONENT_COLLECTOR_INSTANCE_ID":        "inst-1",
			"ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE":      "handle-1",
			"ESHU_COMPONENT_COLLECTOR_CONFIG_PATH":        writeActivationsFile(t, `{"collector_instance_id":"inst-1"}`),
			"ESHU_WORKFLOW_CLAIM_PLANE_URL":               "https://plane.internal",
			"ESHU_EXTENSIONHOST_COLLECTOR_PATH":           "sh",
		}[k]
	}, nil, true, logger, io.Discard)
	if err != nil {
		t.Fatalf("buildSingleActivation: %v", err)
	}
	if len(act.runner.ScrubEnv) != 3 {
		t.Fatalf("runner.ScrubEnv = %v, want 3 GitHub App env vars", act.runner.ScrubEnv)
	}
	if _, ok := act.plane.(cutovercontract.RunStatusReader); !ok {
		t.Fatalf("routed plane %T does not preserve cutovercontract.RunStatusReader", act.plane)
	}
}
