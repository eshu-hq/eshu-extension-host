// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/adapter"
	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-extension-host/internal/githubapp"
	"github.com/eshu-hq/eshu-extension-host/internal/registry"
	"github.com/eshu-hq/eshu-extension-host/internal/worker"
)

const (
	envActivationsPath = "ESHU_EXTENSIONHOST_ACTIVATIONS_PATH"
	envClaimPlaneURL   = "ESHU_WORKFLOW_CLAIM_PLANE_URL"

	defaultActivationScopeKind    = "component"
	defaultActivationPollInterval = time.Second
	defaultActivationLeaseTTL     = 60 * time.Second
)

// activationSpec is one JSON entry in the file named by
// ESHU_EXTENSIONHOST_ACTIVATIONS_PATH.
type activationSpec struct {
	InstanceID       string         `json:"instance_id"`
	ProducerID       string         `json:"producer_id"`
	ProducerVersion  string         `json:"producer_version"`
	ScopeKind        string         `json:"scope_kind"`
	Scopes           string         `json:"scopes"`
	ConfigHandle     string         `json:"config_handle"`
	CollectorPath    string         `json:"collector_path"`
	CollectorArgs    []string       `json:"collector_args"`
	StdoutLimitBytes int64          `json:"stdout_limit_bytes"`
	ComponentHome    string         `json:"component_home"`
	ConfigPath       string         `json:"config_path"`
	ExtensionConfig  map[string]any `json:"extension_config"`
	SDKProtocol      string         `json:"sdk_protocol"`
	MaxResultPages   int            `json:"max_result_pages"`
	PollInterval     string         `json:"poll_interval"`
	LeaseTTL         string         `json:"lease_ttl"`
	MaxAttempts      int            `json:"max_attempts"`
}

// preparedActivation is one fully validated and wired worker loop ready to
// start under the host process context.
type preparedActivation struct {
	wcfg   worker.Config
	runner adapter.ProcessRunner
	plane  cutovercontract.ClaimPlane
}

// buildMultiActivations loads ESHU_EXTENSIONHOST_ACTIVATIONS_PATH and
// validates and constructs every activation fail-closed before any listener
// opens or loop starts. Error messages name only environment variables,
// entry indices, and field names — never paths, secrets, or config contents.
func buildMultiActivations(
	getenv func(string) string,
	tokenProvider worker.TokenProvider,
	dryRun bool,
	logger *slog.Logger,
	telem *hostTelemetry,
) ([]preparedActivation, error) {
	planeURL, err := resolveClaimPlaneURL(getenv)
	if err != nil {
		return nil, err
	}
	specs, err := loadActivationSpecs(strings.TrimSpace(getenv(envActivationsPath)))
	if err != nil {
		return nil, err
	}
	seenInstances := make(map[string]struct{}, len(specs))
	prepared := make([]preparedActivation, 0, len(specs))
	for i, spec := range specs {
		act, err := buildOneActivation(i, spec, planeURL, seenInstances, tokenProvider, dryRun, logger, telem)
		if err != nil {
			return nil, err
		}
		prepared = append(prepared, act)
	}
	return prepared, nil
}

func resolveClaimPlaneURL(getenv func(string) string) (string, error) {
	raw := strings.TrimSpace(getenv(envClaimPlaneURL))
	if raw == "" {
		return "", fmt.Errorf("%s is required: the remote client, claim store, and commit fence share one plane", envClaimPlaneURL)
	}
	parsed, err := url.ParseRequestURI(raw)
	if err != nil {
		return "", fmt.Errorf("%s is not a valid URL", envClaimPlaneURL)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("%s must use the http or https scheme", envClaimPlaneURL)
	}
	if parsed.Hostname() == "" {
		return "", fmt.Errorf("%s must name a host", envClaimPlaneURL)
	}
	return raw, nil
}

func loadActivationSpecs(path string) ([]activationSpec, error) {
	if path == "" {
		return nil, fmt.Errorf("%s is required", envActivationsPath)
	}
	// #nosec G304 -- path comes solely from deploy-time operator env var
	// ESHU_EXTENSIONHOST_ACTIVATIONS_PATH, never from claim payloads or network input.
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: activations file is missing or unreadable", envActivationsPath)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var specs []activationSpec
	if err := dec.Decode(&specs); err != nil {
		return nil, fmt.Errorf("%s is not a valid JSON array of activations", envActivationsPath)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%s contains trailing data after the activations JSON array", envActivationsPath)
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("%s must contain at least one activation entry", envActivationsPath)
	}
	return specs, nil
}

func buildOneActivation(
	index int,
	spec activationSpec,
	planeURL string,
	seenInstances map[string]struct{},
	tokenProvider worker.TokenProvider,
	dryRun bool,
	logger *slog.Logger,
	telem *hostTelemetry,
) (preparedActivation, error) {
	instanceID := strings.TrimSpace(spec.InstanceID)
	if instanceID == "" {
		return preparedActivation{}, fmt.Errorf("%s[%d]: instance_id is required", envActivationsPath, index)
	}
	if _, dup := seenInstances[instanceID]; dup {
		return preparedActivation{}, fmt.Errorf("%s[%d]: duplicate instance_id", envActivationsPath, index)
	}
	seenInstances[instanceID] = struct{}{}

	producerID := strings.TrimSpace(spec.ProducerID)
	if producerID == "" {
		return preparedActivation{}, fmt.Errorf("%s[%d]: producer_id is required", envActivationsPath, index)
	}
	producerVersion := strings.TrimSpace(spec.ProducerVersion)
	if producerVersion == "" {
		return preparedActivation{}, fmt.Errorf("%s[%d]: producer_version is required", envActivationsPath, index)
	}
	configHandle := strings.TrimSpace(spec.ConfigHandle)
	if configHandle == "" {
		return preparedActivation{}, fmt.Errorf("%s[%d]: config_handle is required", envActivationsPath, index)
	}

	scopes, scopeKind := resolveActivationScopes(spec.Scopes, spec.ScopeKind)

	extCfg, err := resolveActivationExtensionConfig(index, spec.ConfigPath, spec.ExtensionConfig)
	if err != nil {
		return preparedActivation{}, err
	}
	componentHome := strings.TrimSpace(spec.ComponentHome)
	collectorPath, err := resolveActivationCollectorPath(index, strings.TrimSpace(spec.CollectorPath), componentHome)
	if err != nil {
		return preparedActivation{}, err
	}
	sdkProtocol, err := registry.SDKProtocolFor(strings.TrimSpace(spec.SDKProtocol), componentHome)
	if err != nil {
		return preparedActivation{}, fmt.Errorf("%s[%d]: sdk_protocol is invalid or could not be resolved", envActivationsPath, index)
	}
	if spec.MaxResultPages < 0 {
		return preparedActivation{}, fmt.Errorf("%s[%d]: max_result_pages must be non-negative", envActivationsPath, index)
	}
	if spec.MaxAttempts < 0 {
		return preparedActivation{}, fmt.Errorf("%s[%d]: max_attempts must be non-negative", envActivationsPath, index)
	}
	if spec.StdoutLimitBytes < 0 {
		return preparedActivation{}, fmt.Errorf("%s[%d]: stdout_limit_bytes must be non-negative", envActivationsPath, index)
	}
	pollInterval, err := parseActivationDuration(index, "poll_interval", spec.PollInterval, defaultActivationPollInterval)
	if err != nil {
		return preparedActivation{}, err
	}
	leaseTTL, err := parseActivationDuration(index, "lease_ttl", spec.LeaseTTL, defaultActivationLeaseTTL)
	if err != nil {
		return preparedActivation{}, err
	}
	if leaseTTL/3 <= 0 {
		return preparedActivation{}, fmt.Errorf("%s[%d]: lease_ttl must derive a positive heartbeat interval", envActivationsPath, index)
	}

	wcfg := worker.Config{
		ProducerID:          producerID,
		ProducerVersion:     producerVersion,
		CollectorInstanceID: instanceID,
		Scopes:              scopes,
		ScopeKind:           scopeKind,
		ConfigHandle:        configHandle,
		ExtensionConfig:     extCfg,
		ClaimPlaneURL:       planeURL,
		PollInterval:        pollInterval,
		LeaseTTL:            leaseTTL,
		HeartbeatInterval:   leaseTTL / 3,
		MaxAttempts:         spec.MaxAttempts,
		SDKProtocol:         sdkProtocol,
		MaxResultPages:      spec.MaxResultPages,
		ComponentHome:       componentHome,
		Logger:              logger,
		TokenProvider:       tokenProvider,
	}
	telem.applyTo(&wcfg)
	if err := worker.ValidateReservedConfig(wcfg); err != nil {
		return preparedActivation{}, fmt.Errorf("%s[%d]: %w", envActivationsPath, index, err)
	}
	plane, err := newClaimPlaneClient(wcfg)
	if err != nil {
		return preparedActivation{}, fmt.Errorf("%s[%d]: %w", envActivationsPath, index, err)
	}
	var committer Committer = plane
	if dryRun {
		committer = newCompareSink(plane, logger)
	}
	return preparedActivation{
		wcfg: wcfg,
		runner: adapter.ProcessRunner{
			Path:          collectorPath,
			Args:          append([]string(nil), spec.CollectorArgs...),
			StdoutLimit:   spec.StdoutLimitBytes,
			StderrLimit:   adapter.DefaultStderrLimit,
			ScrubEnv:      githubapp.ScrubEnvVars(),
			CollectorKind: scopes,
		},
		plane: routePlane(plane, committer),
	}, nil
}

func resolveActivationScopes(rawScopes, rawScopeKind string) (scopes, scopeKind string) {
	scopes = strings.TrimSpace(rawScopes)
	scopeKind = strings.TrimSpace(rawScopeKind)
	switch {
	case scopes == "" && scopeKind == "":
		return defaultActivationScopeKind, defaultActivationScopeKind
	case scopes == "":
		return scopeKind, scopeKind
	case scopeKind == "":
		return scopes, scopes
	default:
		return scopes, scopeKind
	}
}

func resolveActivationExtensionConfig(index int, rawConfigPath string, inline map[string]any) (map[string]any, error) {
	configPath := strings.TrimSpace(rawConfigPath)
	if configPath != "" && inline != nil {
		return nil, fmt.Errorf("%s[%d]: specify either config_path or extension_config, not both", envActivationsPath, index)
	}
	if inline != nil {
		return inline, nil
	}
	if configPath == "" {
		return nil, fmt.Errorf("%s[%d]: config_path or extension_config is required", envActivationsPath, index)
	}
	// #nosec G304 -- path comes from deploy-time operator activation config file,
	// never from claim payloads or network input.
	raw, err := os.ReadFile(filepath.Clean(configPath))
	if err != nil {
		return nil, fmt.Errorf("%s[%d]: config_path cannot be read: file is missing or unreadable", envActivationsPath, index)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded == nil {
		return nil, fmt.Errorf("%s[%d]: config_path is not a JSON object", envActivationsPath, index)
	}
	return decoded, nil
}

func resolveActivationCollectorPath(index int, collectorPath, componentHome string) (string, error) {
	if collectorPath != "" {
		if err := checkExecutable(collectorPath); err != nil {
			return "", fmt.Errorf("%s[%d]: collector_path is not an executable file: %s", envActivationsPath, index, err)
		}
		return collectorPath, nil
	}
	if componentHome == "" {
		return "", fmt.Errorf("%s[%d]: collector_path or component_home is required", envActivationsPath, index)
	}
	resolved, err := registry.ResolveCollectorBinary(componentHome)
	if err != nil {
		return "", fmt.Errorf("%s[%d]: component_home collector binary could not be resolved", envActivationsPath, index)
	}
	return resolved, nil
}

func parseActivationDuration(index int, field, raw string, fallback time.Duration) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s[%d]: %s must be a positive duration", envActivationsPath, index, field)
	}
	return d, nil
}
