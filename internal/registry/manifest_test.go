// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeHomeFile(t *testing.T, home, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, name), []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func writeExecutable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write executable: %v", err)
	}
}

func TestReadManifestPresent(t *testing.T) {
	home := t.TempDir()
	writeHomeFile(t, home, ManifestFileName, `{"id":"producer-1","version":"v0.1.0","sdkProtocol":"collector-sdk/v1alpha3","collectorBinary":"bin/collector","unknown_future":"kept"}`, 0o600)
	manifest, err := ReadManifest(home)
	if err != nil {
		t.Fatalf("ReadManifest error = %v", err)
	}
	if manifest.ID != "producer-1" || manifest.Version != "v0.1.0" ||
		manifest.SDKProtocol != SDKProtocolV1Alpha3 || manifest.CollectorBinary != "bin/collector" {
		t.Fatalf("ReadManifest = %+v, want the written fields", manifest)
	}
}

func TestReadManifestMissingIsZero(t *testing.T) {
	manifest, err := ReadManifest(t.TempDir())
	if err != nil {
		t.Fatalf("ReadManifest missing error = %v, want zero manifest", err)
	}
	if manifest != (Manifest{}) {
		t.Fatalf("ReadManifest missing = %+v, want zero", manifest)
	}
}

func TestReadManifestFailsClosed(t *testing.T) {
	if _, err := ReadManifest("   "); err == nil {
		t.Fatal("ReadManifest blank home = nil error, want fail-closed")
	}
	home := t.TempDir()
	writeHomeFile(t, home, ManifestFileName, `{broken`, 0o600)
	if _, err := ReadManifest(home); err == nil {
		t.Fatal("ReadManifest corrupt = nil error, want fail-closed")
	}
}

func TestReadActivation(t *testing.T) {
	home := t.TempDir()
	activation, err := ReadActivation(home)
	if err != nil {
		t.Fatalf("ReadActivation missing error = %v, want zero", err)
	}
	if activation != (Activation{}) {
		t.Fatalf("ReadActivation missing = %+v, want zero", activation)
	}
	writeHomeFile(t, home, ActivationFileName, `{"instance_id":"i-1","claims_enabled":true,"collector_binary":"custom"}`, 0o600)
	activation, err = ReadActivation(home)
	if err != nil {
		t.Fatalf("ReadActivation error = %v", err)
	}
	if activation.InstanceID != "i-1" || !activation.ClaimsEnabled || activation.CollectorBinary != "custom" {
		t.Fatalf("ReadActivation = %+v, want the written fields", activation)
	}
	// A corrupt activation fails closed like a corrupt manifest.
	writeHomeFile(t, home, ActivationFileName, `{broken`, 0o600)
	if _, err := ReadActivation(home); err == nil {
		t.Fatal("ReadActivation corrupt = nil error, want fail-closed")
	}
	if _, err := ReadActivation("  "); err == nil {
		t.Fatal("ReadActivation blank home = nil error, want fail-closed")
	}
}

func TestResolveCollectorBinaryManifest(t *testing.T) {
	home := t.TempDir()
	writeHomeFile(t, home, ManifestFileName, `{"id":"p","version":"v1","collectorBinary":"bin/collector"}`, 0o600)
	writeExecutable(t, filepath.Join(home, "bin", "collector"))
	got, err := ResolveCollectorBinary(home)
	if err != nil {
		t.Fatalf("ResolveCollectorBinary error = %v", err)
	}
	if got != filepath.Join(home, "bin", "collector") {
		t.Fatalf("ResolveCollectorBinary = %q, want the manifest binary", got)
	}
}

func TestResolveCollectorBinaryActivationWins(t *testing.T) {
	home := t.TempDir()
	writeHomeFile(t, home, ManifestFileName, `{"collectorBinary":"bin/manifest-bin"}`, 0o600)
	writeExecutable(t, filepath.Join(home, "bin", "manifest-bin"))
	writeHomeFile(t, home, ActivationFileName, `{"collector_binary":"bin/activation-bin"}`, 0o600)
	writeExecutable(t, filepath.Join(home, "bin", "activation-bin"))
	got, err := ResolveCollectorBinary(home)
	if err != nil {
		t.Fatalf("ResolveCollectorBinary error = %v", err)
	}
	if got != filepath.Join(home, "bin", "activation-bin") {
		t.Fatalf("ResolveCollectorBinary = %q, want the activation override", got)
	}
}

func TestResolveCollectorBinaryWellKnown(t *testing.T) {
	home := t.TempDir()
	writeExecutable(t, filepath.Join(home, "collector"))
	got, err := ResolveCollectorBinary(home)
	if err != nil {
		t.Fatalf("ResolveCollectorBinary error = %v", err)
	}
	if got != filepath.Join(home, "collector") {
		t.Fatalf("ResolveCollectorBinary = %q, want the well-known name", got)
	}
}

func TestResolveCollectorBinaryFailsClosed(t *testing.T) {
	if _, err := ResolveCollectorBinary("  "); err == nil {
		t.Fatal("ResolveCollectorBinary blank home = nil error")
	}
	// No binary anywhere resolves nothing.
	if _, err := ResolveCollectorBinary(t.TempDir()); err == nil {
		t.Fatal("ResolveCollectorBinary empty home = nil error, want fail-closed")
	}
	// Absolute candidates, parent escapes, directories, and
	// non-executable files never resolve.
	home := t.TempDir()
	writeHomeFile(t, home, ManifestFileName, `{"collectorBinary":"/bin/sh"}`, 0o600)
	if _, err := ResolveCollectorBinary(home); err == nil {
		t.Fatal("ResolveCollectorBinary absolute candidate = nil error, want refusal")
	}
	writeHomeFile(t, home, ManifestFileName, `{"collectorBinary":"../escape"}`, 0o600)
	if _, err := ResolveCollectorBinary(home); err == nil {
		t.Fatal("ResolveCollectorBinary escape candidate = nil error, want refusal")
	}
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeHomeFile(t, home, ManifestFileName, `{"collectorBinary":"bin"}`, 0o600)
	if _, err := ResolveCollectorBinary(home); err == nil {
		t.Fatal("ResolveCollectorBinary directory candidate = nil error, want refusal")
	}
	writeHomeFile(t, home, "plain", "#!/bin/sh\n", 0o644)
	writeHomeFile(t, home, ManifestFileName, `{"collectorBinary":"plain"}`, 0o600)
	if _, err := ResolveCollectorBinary(home); err == nil {
		t.Fatal("ResolveCollectorBinary non-executable candidate = nil error, want refusal")
	}
	// A corrupt manifest fails the resolution closed.
	writeHomeFile(t, home, ManifestFileName, `{broken`, 0o600)
	if _, err := ResolveCollectorBinary(home); err == nil {
		t.Fatal("ResolveCollectorBinary corrupt manifest = nil error, want fail-closed")
	}
}

// TestResolveCollectorBinaryRefusesSymlinkEscape proves a symlink
// inside the home pointing outside refuses: resolving symlinks on
// both sides before the containment check closes the escape a purely
// lexical check would miss.
func TestResolveCollectorBinaryRefusesSymlinkEscape(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	writeExecutable(t, filepath.Join(outside, "evil"))
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "evil"), filepath.Join(home, "bin", "collector")); err != nil {
		t.Fatalf("symlink the escape: %v", err)
	}
	writeHomeFile(t, home, ManifestFileName, `{"collectorBinary":"bin/collector"}`, 0o600)
	if _, err := ResolveCollectorBinary(home); err == nil {
		t.Fatal("ResolveCollectorBinary symlink escape = nil error, want refusal")
	}
}

// TestResolveCollectorBinaryFollowsHomeSymlink proves a symlinked home
// itself still resolves: both sides resolve before the containment
// check, so the lexical difference never reads as an escape.
func TestResolveCollectorBinaryFollowsHomeSymlink(t *testing.T) {
	real := t.TempDir()
	writeExecutable(t, filepath.Join(real, "collector"))
	link := filepath.Join(t.TempDir(), "home-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink the home: %v", err)
	}
	got, err := ResolveCollectorBinary(link)
	if err != nil {
		t.Fatalf("ResolveCollectorBinary symlinked home error = %v, want the binary", err)
	}
	if got != filepath.Join(link, "collector") {
		t.Fatalf("ResolveCollectorBinary = %q, want the binary under the configured home", got)
	}
}

// TestResolveCollectorBinaryExplicitBadPathFailsClosed proves an
// explicitly pinned path that escapes, is absolute, is missing, or is
// not executable refuses even when a well-known binary exists: the
// host never silently falls back past an explicit pin.
func TestResolveCollectorBinaryExplicitBadPathFailsClosed(t *testing.T) {
	for _, manifest := range []string{
		`{"collectorBinary":"/bin/sh"}`,
		`{"collectorBinary":"../escape"}`,
		`{"collectorBinary":"missing-bin"}`,
		`{"collectorBinary":"plain"}`,
		`{"collectorBinary":"bin"}`,
	} {
		t.Run(manifest, func(t *testing.T) {
			home := t.TempDir()
			writeExecutable(t, filepath.Join(home, "collector"))
			if err := os.MkdirAll(filepath.Join(home, "bin"), 0o750); err != nil {
				t.Fatal(err)
			}
			writeHomeFile(t, home, "plain", "#!/bin/sh\n", 0o644)
			writeHomeFile(t, home, ManifestFileName, manifest, 0o600)
			if _, err := ResolveCollectorBinary(home); err == nil {
				t.Fatalf("ResolveCollectorBinary(%s) = nil error, want fail-closed with no well-known fallback", manifest)
			}
		})
	}
	// The activation pin fails closed the same way.
	home := t.TempDir()
	writeExecutable(t, filepath.Join(home, "collector"))
	writeHomeFile(t, home, ManifestFileName, `{"collectorBinary":"bin/manifest-bin"}`, 0o600)
	writeExecutable(t, filepath.Join(home, "bin", "manifest-bin"))
	writeHomeFile(t, home, ActivationFileName, `{"collector_binary":"/bin/sh"}`, 0o600)
	if _, err := ResolveCollectorBinary(home); err == nil {
		t.Fatal("ResolveCollectorBinary absolute activation pin = nil error, want fail-closed")
	}
}

// TestReadManifestNestedSDKProtocol proves a full ComponentPackage
// manifest.json carries the SDK protocol nested under spec.runtime or
// runtime, with the top level winning when set.
func TestReadManifestNestedSDKProtocol(t *testing.T) {
	componentPackage := func(protocol string) string {
		return `{"id":"producer-1","version":"v0.1.0","kind":"ComponentPackage",` +
			`"spec":{"runtime":{"sdkProtocol":` + protocol + `,"collector":"bin/collector"}},` +
			`"status":{"phase":"active"},"unknown_future":{}}`
	}
	home := t.TempDir()
	writeHomeFile(t, home, ManifestFileName, componentPackage(`"collector-sdk/v1alpha3"`), 0o600)
	manifest, err := ReadManifest(home)
	if err != nil {
		t.Fatalf("ReadManifest nested error = %v", err)
	}
	if manifest.SDKProtocol != SDKProtocolV1Alpha3 {
		t.Fatalf("ReadManifest nested SDKProtocol = %q, want v1alpha3", manifest.SDKProtocol)
	}
	if got, err := SDKProtocolFor("", home); err != nil || got != SDKProtocolV1Alpha3 {
		t.Fatalf("SDKProtocolFor nested = %q/%v, want v1alpha3", got, err)
	}
	// The runtime-object spelling backs the manifest up the same way.
	writeHomeFile(t, home, ManifestFileName,
		`{"id":"p","version":"v1","runtime":{"sdkProtocol":"collector-sdk/v1alpha2"}}`, 0o600)
	if manifest, err := ReadManifest(home); err != nil || manifest.SDKProtocol != SDKProtocolV1Alpha2 {
		t.Fatalf("ReadManifest runtime SDKProtocol = %+v/%v, want v1alpha2", manifest, err)
	}
	// The top level wins over both nestings.
	writeHomeFile(t, home, ManifestFileName,
		`{"sdkProtocol":"collector-sdk/v1alpha4","spec":{"runtime":{"sdkProtocol":"collector-sdk/v1alpha2"}},"runtime":{"sdkProtocol":"collector-sdk/v1alpha3"}}`, 0o600)
	if manifest, err := ReadManifest(home); err != nil || manifest.SDKProtocol != SDKProtocolV1Alpha4 {
		t.Fatalf("ReadManifest top-level SDKProtocol = %+v/%v, want v1alpha4", manifest, err)
	}
	// An unknown nested spelling still fails closed through the
	// manifest-backed lookup.
	writeHomeFile(t, home, ManifestFileName, componentPackage(`"collector-sdk/v9"`), 0o600)
	if _, err := SDKProtocolFor("", home); err == nil {
		t.Fatal("SDKProtocolFor unknown nested protocol = nil error, want fail-closed")
	}
}

func TestSDKProtocolFor(t *testing.T) {
	// The explicit knob wins over the manifest.
	home := t.TempDir()
	writeHomeFile(t, home, ManifestFileName, `{"sdkProtocol":"collector-sdk/v1alpha3"}`, 0o600)
	for _, tc := range []struct{ in, want string }{
		{SDKProtocolV1Alpha1, SDKProtocolV1Alpha1},
		{SDKProtocolV1Alpha2, SDKProtocolV1Alpha2},
		{SDKProtocolV1Alpha3, SDKProtocolV1Alpha3},
		{SDKProtocolV1Alpha4, SDKProtocolV1Alpha4},
		{"", SDKProtocolV1Alpha3},
	} {
		got, err := SDKProtocolFor(tc.in, home)
		if err != nil {
			t.Fatalf("SDKProtocolFor(%q) error = %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("SDKProtocolFor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// No knob and no manifest selects the single-call default.
	got, err := SDKProtocolFor("", t.TempDir())
	if err != nil || got != SDKProtocolV1Alpha1 {
		t.Fatalf("SDKProtocolFor default = %q/%v, want v1alpha1", got, err)
	}
	got, err = SDKProtocolFor("  ", "")
	if err != nil || got != SDKProtocolV1Alpha1 {
		t.Fatalf("SDKProtocolFor blank = %q/%v, want v1alpha1", got, err)
	}
	// Unknown spellings fail closed on either source.
	if _, err := SDKProtocolFor("v2", home); err == nil {
		t.Fatal("SDKProtocolFor unknown knob = nil error, want fail-closed")
	}
	writeHomeFile(t, home, ManifestFileName, `{"sdkProtocol":"collector-sdk/v9"}`, 0o600)
	if _, err := SDKProtocolFor("", home); err == nil {
		t.Fatal("SDKProtocolFor unknown manifest protocol = nil error, want fail-closed")
	}
	// A corrupt manifest fails the lookup closed.
	writeHomeFile(t, home, ManifestFileName, `{broken`, 0o600)
	if _, err := SDKProtocolFor("", home); err == nil {
		t.Fatal("SDKProtocolFor corrupt manifest = nil error, want fail-closed")
	}
}

func TestPagedProtocol(t *testing.T) {
	if PagedProtocol(SDKProtocolV1Alpha1) {
		t.Fatal("PagedProtocol(v1alpha1) = true, want single-call")
	}
	for _, protocol := range []string{SDKProtocolV1Alpha2, SDKProtocolV1Alpha3, SDKProtocolV1Alpha4} {
		if !PagedProtocol(protocol) {
			t.Fatalf("PagedProtocol(%q) = false, want paged", protocol)
		}
	}
	if PagedProtocol("collector-sdk/v9") {
		t.Fatal("PagedProtocol(unknown) = true, want false")
	}
}

func TestPathsIgnoreSurroundingSpace(t *testing.T) {
	home := t.TempDir()
	writeHomeFile(t, home, ManifestFileName, `{}`, 0o600)
	if got := GrantsPath("  " + home + "  "); !strings.HasSuffix(got, GrantsFileName) {
		t.Fatalf("GrantsPath = %q, want the grants file", got)
	}
	if got := ManifestPath(home); !strings.HasSuffix(got, ManifestFileName) {
		t.Fatalf("ManifestPath = %q, want the manifest file", got)
	}
	if got := ActivationPath(home); !strings.HasSuffix(got, ActivationFileName) {
		t.Fatalf("ActivationPath = %q, want the activation file", got)
	}
}
