// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package registry

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ManifestFileName is the component manifest document inside the
// component home. This host reads the JSON rendering only: YAML stays
// core-owned, and a home carrying only manifest.yaml resolves no
// manifest-backed fields (the collector binary falls back to the
// well-known names, the SDK protocol to its default).
const ManifestFileName = "manifest.json"

// ActivationFileName is the activation record inside the component
// home. It is advisory: the host never derives identity from it, but
// it may name the collector binary the activation was verified with.
const ActivationFileName = "activation.json"

// Supported SDK protocols, mirroring the in-tree component manifest
// vocabulary (collector-sdk/v1alpha1 through v1alpha4). v1alpha1 is the
// single-call default; v1alpha2 through v1alpha4 select the paged
// continuation loop in the worker.
const (
	SDKProtocolV1Alpha1 = "collector-sdk/v1alpha1"
	SDKProtocolV1Alpha2 = "collector-sdk/v1alpha2"
	SDKProtocolV1Alpha3 = "collector-sdk/v1alpha3"
	SDKProtocolV1Alpha4 = "collector-sdk/v1alpha4"
)

// Manifest is the host-read subset of a component package manifest:
// identity, the expected SDK protocol, and the collector binary path
// relative to the component home.
type Manifest struct {
	ID              string `json:"id"`
	Version         string `json:"version"`
	SDKProtocol     string `json:"sdkProtocol"`
	CollectorBinary string `json:"collectorBinary"`
}

// Activation is the host-read subset of an activation record: the
// enabled instance and the collector binary override it was verified
// with, relative to the component home when set.
type Activation struct {
	InstanceID      string `json:"instance_id"`
	ClaimsEnabled   bool   `json:"claims_enabled"`
	CollectorBinary string `json:"collector_binary"`
}

// ManifestPath names the manifest document for one component home.
func ManifestPath(home string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(home)), ManifestFileName)
}

// ActivationPath names the activation record for one component home.
func ActivationPath(home string) string {
	return filepath.Join(filepath.Clean(strings.TrimSpace(home)), ActivationFileName)
}

// ReadManifest reads the component manifest for one home. A missing
// document is not an error — it reads as the zero manifest, and every
// manifest-backed field falls back to its default — but a present,
// unreadable, or corrupt document fails closed so a half-written deploy
// never boots half-configured. Unknown fields are tolerated: the
// manifest is core-owned and wider than this subset.
func ReadManifest(home string) (Manifest, error) {
	trimmed := strings.TrimSpace(home)
	if trimmed == "" {
		return Manifest{}, fmt.Errorf("registry: component home is required")
	}
	// #nosec G304 -- path is the deploy-time operator-configured
	// component home plus the fixed manifest file name, never claim
	// payload or network input.
	raw, err := os.ReadFile(ManifestPath(trimmed))
	if err != nil {
		if os.IsNotExist(err) {
			return Manifest{}, nil
		}
		return Manifest{}, fmt.Errorf("registry: read component manifest: %w", err)
	}
	var manifest Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("registry: decode component manifest: %w", err)
	}
	return manifest, nil
}

// ReadActivation reads the activation record for one home. A missing
// document reads as the zero activation; a present but corrupt one
// fails closed for the same half-written-deploy reason as the
// manifest.
func ReadActivation(home string) (Activation, error) {
	trimmed := strings.TrimSpace(home)
	if trimmed == "" {
		return Activation{}, fmt.Errorf("registry: component home is required")
	}
	// #nosec G304 -- path is the deploy-time operator-configured
	// component home plus the fixed activation file name, never claim
	// payload or network input.
	raw, err := os.ReadFile(ActivationPath(trimmed))
	if err != nil {
		if os.IsNotExist(err) {
			return Activation{}, nil
		}
		return Activation{}, fmt.Errorf("registry: read component activation: %w", err)
	}
	var activation Activation
	if err := json.Unmarshal(raw, &activation); err != nil {
		return Activation{}, fmt.Errorf("registry: decode component activation: %w", err)
	}
	return activation, nil
}

// collectorBinaryCandidates are the well-known binary names tried in
// order when neither the activation nor the manifest names one.
var collectorBinaryCandidates = []string{"collector", "bin/collector", "bin/component-collector"}

// ResolveCollectorBinary resolves the collector binary inside one
// component home: the activation override first, the manifest path
// second, the well-known names last. Every candidate resolves inside
// the home (absolute candidates and parent escapes refuse), and the
// winner must be an executable regular file. No candidate resolving
// is an error.
func ResolveCollectorBinary(home string) (string, error) {
	trimmed := strings.TrimSpace(home)
	if trimmed == "" {
		return "", fmt.Errorf("registry: component home is required")
	}
	manifest, err := ReadManifest(trimmed)
	if err != nil {
		return "", err
	}
	activation, err := ReadActivation(trimmed)
	if err != nil {
		return "", err
	}
	candidates := []string{activation.CollectorBinary, manifest.CollectorBinary}
	candidates = append(candidates, collectorBinaryCandidates...)
	for _, candidate := range candidates {
		trimmedCandidate := strings.TrimSpace(candidate)
		if trimmedCandidate == "" {
			continue
		}
		resolved, err := resolveHomeRelative(trimmed, trimmedCandidate)
		if err != nil {
			continue
		}
		if err := checkHomeExecutable(resolved); err != nil {
			continue
		}
		return resolved, nil
	}
	return "", fmt.Errorf("registry: no executable collector binary under the component home")
}

// resolveHomeRelative joins a candidate onto the home, refusing
// absolute paths and parent escapes so a tampered manifest cannot aim
// the host outside its own home.
func resolveHomeRelative(home, candidate string) (string, error) {
	if filepath.IsAbs(candidate) {
		return "", fmt.Errorf("registry: collector binary must be home-relative")
	}
	resolved := filepath.Join(filepath.Clean(home), filepath.Clean(candidate))
	rel, err := filepath.Rel(filepath.Clean(home), resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("registry: collector binary escapes the component home")
	}
	return resolved, nil
}

// checkHomeExecutable fails closed unless path is an executable
// regular file.
func checkHomeExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("registry: collector binary is a directory")
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("registry: collector binary is not executable")
	}
	return nil
}

// SDKProtocolFor resolves the collector SDK protocol for one run: the
// explicit operator knob wins, the component manifest backs it up, and
// the single-call v1alpha1 stays the default when neither names one. An
// unknown spelling on either source fails closed naming which source
// carried it, never echoing an attacker-shaped value past its length
// bound.
func SDKProtocolFor(explicit, home string) (string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		if !ValidSDKProtocol(trimmed) {
			return "", fmt.Errorf("registry: unknown SDK protocol in the operator knob (want collector-sdk/v1alpha1 through v1alpha4)")
		}
		return trimmed, nil
	}
	if strings.TrimSpace(home) == "" {
		return SDKProtocolV1Alpha1, nil
	}
	manifest, err := ReadManifest(home)
	if err != nil {
		return "", err
	}
	if trimmed := strings.TrimSpace(manifest.SDKProtocol); trimmed != "" {
		if !ValidSDKProtocol(trimmed) {
			return "", fmt.Errorf("registry: unknown SDK protocol in the component manifest (want collector-sdk/v1alpha1 through v1alpha4)")
		}
		return trimmed, nil
	}
	return SDKProtocolV1Alpha1, nil
}

// ValidSDKProtocol reports whether protocol names a supported
// collector SDK wire version. The worker entry check uses it so a
// hand-built Config with an unknown protocol fails closed like the
// environment-resolved one.
func ValidSDKProtocol(protocol string) bool {
	switch protocol {
	case SDKProtocolV1Alpha1, SDKProtocolV1Alpha2, SDKProtocolV1Alpha3, SDKProtocolV1Alpha4:
		return true
	default:
		return false
	}
}

// PagedProtocol reports whether protocol runs the paged continuation
// loop. Only the single-call v1alpha1 stays single-shot; every later
// version pages.
func PagedProtocol(protocol string) bool {
	return protocol == SDKProtocolV1Alpha2 || protocol == SDKProtocolV1Alpha3 || protocol == SDKProtocolV1Alpha4
}
