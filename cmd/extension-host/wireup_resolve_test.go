// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Collector-path and grant-source wiring acceptance: the explicit
// collector path wins, the component home backs it up, and the grant
// source follows the home.
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-extension-host/internal/claimplane"
	"github.com/eshu-hq/eshu-extension-host/internal/registry"
)

// writeTestExecutable materializes an executable stub child binary.
func writeTestExecutable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write executable: %v", err)
	}
}

func getenvWith(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

// TestResolveCollectorPathExplicitWins proves the explicit collector
// path takes precedence over the component home: even with a home
// carrying its own binary, the operator's explicit path is the child.
func TestResolveCollectorPathExplicitWins(t *testing.T) {
	explicit := filepath.Join(t.TempDir(), "explicit-collector")
	writeTestExecutable(t, explicit)
	home := t.TempDir()
	writeTestExecutable(t, filepath.Join(home, "collector"))
	if err := os.WriteFile(filepath.Join(home, "manifest.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveCollectorPath(getenvWith(map[string]string{
		"ESHU_EXTENSIONHOST_COLLECTOR_PATH": explicit,
		"ESHU_COMPONENT_HOME":               home,
	}))
	if err != nil {
		t.Fatalf("resolveCollectorPath error = %v", err)
	}
	if got != explicit {
		t.Fatalf("resolveCollectorPath = %q, want the explicit path", got)
	}
}

// TestResolveCollectorPathHomeFallback proves the component home backs
// up an unset explicit path through the manifest-declared binary, and
// that a missing home binary fails closed naming the knob.
func TestResolveCollectorPathHomeFallback(t *testing.T) {
	home := t.TempDir()
	writeTestExecutable(t, filepath.Join(home, "bin", "collector"))
	if err := os.WriteFile(filepath.Join(home, "manifest.json"), []byte(`{"collectorBinary":"bin/collector"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveCollectorPath(getenvWith(map[string]string{"ESHU_COMPONENT_HOME": home}))
	if err != nil {
		t.Fatalf("resolveCollectorPath error = %v", err)
	}
	if got != filepath.Join(home, "bin", "collector") {
		t.Fatalf("resolveCollectorPath = %q, want the home binary", got)
	}
	// Neither source resolving fails closed naming the knob.
	if _, err := resolveCollectorPath(getenvWith(nil)); err == nil {
		t.Fatal("resolveCollectorPath with no sources = nil error, want fail-closed")
	} else if !strings.Contains(err.Error(), "ESHU_EXTENSIONHOST_COLLECTOR_PATH") {
		t.Fatalf("error %q does not name the variable", err)
	}
	if _, err := resolveCollectorPath(getenvWith(map[string]string{"ESHU_COMPONENT_HOME": t.TempDir()})); err == nil {
		t.Fatal("resolveCollectorPath with an empty home = nil error, want fail-closed")
	}
}

// TestResolveCollectorPathRejectsBadFiles proves non-executable,
// missing, and directory paths fail closed instead of launching.
func TestResolveCollectorPathRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{plain, filepath.Join(dir, "missing"), dir} {
		if _, err := resolveCollectorPath(getenvWith(map[string]string{"ESHU_EXTENSIONHOST_COLLECTOR_PATH": path})); err == nil {
			t.Fatalf("resolveCollectorPath(%q) = nil error, want fail-closed", path)
		} else if !strings.Contains(err.Error(), "ESHU_EXTENSIONHOST_COLLECTOR_PATH") {
			t.Fatalf("error %q does not name the variable", err)
		}
	}
}

// TestGrantSourceForHome proves the grant source follows the component
// home carried on the resolved worker wiring: unset keeps the static
// in-memory grant (full backwards compatibility), set re-reads the
// on-disk grants on every call.
func TestGrantSourceForHome(t *testing.T) {
	if src, ok := grantSourceFor("", "producer-1").(*claimplane.StaticGrants); !ok || src == nil {
		t.Fatalf("grantSourceFor without home = %T, want *claimplane.StaticGrants", grantSourceFor("", "producer-1"))
	}
	home := t.TempDir()
	src, ok := grantSourceFor(home, "producer-1").(registry.FileGrants)
	if !ok {
		t.Fatalf("grantSourceFor with home = %T, want registry.FileGrants", grantSourceFor(home, "producer-1"))
	}
	if src.Home != home || src.ProducerID != "producer-1" {
		t.Fatalf("grantSourceFor = %+v, want the home and holder", src)
	}
}

// TestResolveCollectorPathHidesValue proves a bad explicit collector
// path fails closed naming only the variable and the reason: the
// configured path value never reaches the startup error, whether the
// file is missing, a directory, or non-executable.
func TestResolveCollectorPathHidesValue(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-collector-xyz-9f8")
	dir := t.TempDir()
	plain := filepath.Join(t.TempDir(), "plain-collector-xyz-9f8")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{missing, dir, plain} {
		_, err := resolveCollectorPath(getenvWith(map[string]string{"ESHU_EXTENSIONHOST_COLLECTOR_PATH": path}))
		if err == nil {
			t.Fatalf("resolveCollectorPath(%q) = nil error, want fail-closed", path)
		}
		if !strings.Contains(err.Error(), "ESHU_EXTENSIONHOST_COLLECTOR_PATH") {
			t.Fatalf("error %q does not name the variable", err)
		}
		if strings.Contains(err.Error(), path) {
			t.Fatalf("error %q leaks the configured path value %q", err, path)
		}
	}
}
