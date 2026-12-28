// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestConfigProtocolDefaults proves the default config stays on the
// single-call protocol: blank selects v1alpha1, paging stays off, and
// the page bound falls back to the default.
func TestConfigProtocolDefaults(t *testing.T) {
	cfg, err := ConfigFromEnv(testEnv(requiredEnv(t)))
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	if cfg.SDKProtocol != "collector-sdk/v1alpha1" {
		t.Fatalf("SDKProtocol = %q, want the single-call default", cfg.SDKProtocol)
	}
	if cfg.paged() {
		t.Fatal("paged = true by default, want single-shot")
	}
	if cfg.effectiveMaxPages() != DefaultMaxResultPages {
		t.Fatalf("effectiveMaxPages = %d, want %d", cfg.effectiveMaxPages(), DefaultMaxResultPages)
	}
	if cfg.ComponentHome != "" {
		t.Fatalf("ComponentHome = %q, want unset", cfg.ComponentHome)
	}
}

// TestConfigProtocolExplicit proves the operator knob selects the
// paged protocols and the manifest backs it up when the knob is
// blank. An unknown spelling on either source fails closed.
func TestConfigProtocolExplicit(t *testing.T) {
	for _, protocol := range []string{
		"collector-sdk/v1alpha2", "collector-sdk/v1alpha3", "collector-sdk/v1alpha4",
	} {
		values := requiredEnv(t)
		values["ESHU_EXTENSIONHOST_SDK_PROTOCOL"] = protocol
		cfg, err := ConfigFromEnv(testEnv(values))
		if err != nil {
			t.Fatalf("ConfigFromEnv(%q): %v", protocol, err)
		}
		if cfg.SDKProtocol != protocol || !cfg.paged() || cfg.protocolVersion() != protocol {
			t.Fatalf("protocol = %q paged = %v, want %q paged", cfg.SDKProtocol, cfg.paged(), protocol)
		}
	}
	// The manifest backs up a blank knob.
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "manifest.json"), []byte(`{"sdkProtocol":"collector-sdk/v1alpha3"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	values := requiredEnv(t)
	values["ESHU_COMPONENT_HOME"] = home
	cfg, err := ConfigFromEnv(testEnv(values))
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	if cfg.SDKProtocol != "collector-sdk/v1alpha3" || !cfg.paged() {
		t.Fatalf("SDKProtocol = %q, want the manifest protocol", cfg.SDKProtocol)
	}
	if cfg.ComponentHome != home {
		t.Fatalf("ComponentHome = %q, want the configured home", cfg.ComponentHome)
	}
	// Unknown spellings fail closed naming the decision.
	for _, tc := range []struct {
		name     string
		knob     string
		manifest string
	}{
		{"knob", "collector-sdk/v9", ""},
		{"manifest", "", `{"sdkProtocol":"collector-sdk/v9"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := t.TempDir()
			manifest := tc.manifest
			if manifest == "" {
				manifest = `{}`
			}
			if err := os.WriteFile(filepath.Join(inner, "manifest.json"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			vals := requiredEnv(t)
			vals["ESHU_COMPONENT_HOME"] = inner
			vals["ESHU_EXTENSIONHOST_SDK_PROTOCOL"] = tc.knob
			if _, err := ConfigFromEnv(testEnv(vals)); err == nil {
				t.Fatalf("ConfigFromEnv(%q) = nil error, want fail-closed", tc.knob)
			}
		})
	}
}

// TestConfigMaxPages proves the page-bound knob parses positive
// integers and rejects zero, negative, and non-numeric values.
func TestConfigMaxPages(t *testing.T) {
	values := requiredEnv(t)
	values["ESHU_EXTENSIONHOST_MAX_RESULT_PAGES"] = "8"
	cfg, err := ConfigFromEnv(testEnv(values))
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	if cfg.MaxResultPages != 8 || cfg.effectiveMaxPages() != 8 {
		t.Fatalf("MaxResultPages = %d, want the configured 8", cfg.MaxResultPages)
	}
	for _, raw := range []string{"0", "-3", "many"} {
		bad := requiredEnv(t)
		bad["ESHU_EXTENSIONHOST_MAX_RESULT_PAGES"] = raw
		_, err := ConfigFromEnv(testEnv(bad))
		if err == nil {
			t.Fatalf("ConfigFromEnv(%q) = nil error, want fail-closed", raw)
		} else if !strings.Contains(err.Error(), "ESHU_EXTENSIONHOST_MAX_RESULT_PAGES") {
			t.Fatalf("error %q does not name the variable", err)
		}
	}
}

// TestProtocolVersionBlankDefaults proves hand-built configs that
// predate the paged protocols keep the single-call wire bytes.
func TestProtocolVersionBlankDefaults(t *testing.T) {
	cfg := testConfig()
	if cfg.protocolVersion() != "collector-sdk/v1alpha1" || cfg.paged() {
		t.Fatalf("blank protocol renders %q paged=%v, want v1alpha1 single-shot", cfg.protocolVersion(), cfg.paged())
	}
	cfg.SDKProtocol = "  collector-sdk/v1alpha4  "
	if cfg.protocolVersion() != "collector-sdk/v1alpha4" || !cfg.paged() {
		t.Fatalf("padded protocol renders %q paged=%v, want trimmed v1alpha4 paged", cfg.protocolVersion(), cfg.paged())
	}
}
