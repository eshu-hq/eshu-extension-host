// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-sdk/collector"
)

// Host-owned child Request.Config keys and auth-mode opt-in value.
const (
	// HostMintedGitHubTokenKey is the per-claim Request.Config key carrying
	// the host-minted GitHub App installation token object {token, scope_id}.
	HostMintedGitHubTokenKey = "host_github_app_token" // #nosec G101 -- config key name, not a secret value
	// HostMintedAuthMode is the per-target auth_mode value opting a claim
	// into host-minted GitHub App installation tokens.
	HostMintedAuthMode = "host_minted"
	// HostDerivedTargetKey is the per-claim Request.Config key carrying a
	// derived target resolved from workflow.v1 GetRunStatus requested_scope_set.
	HostDerivedTargetKey = "host_derived_target"

	goReachabilityScopePrefix  = "go-reachability://"
	installationOwnerKeyPrefix = "github-owner:"
	vulnIntelScopePrefix       = "vuln-intel://"
	ghsaWindowInfix            = "/_window/"

	maxScopeQueries             = 100
	maxScopeCVEIDs              = 100
	derivedOSVVirtualSlotCount  = 64
	derivedEPSSVirtualSlotCount = 64
)

// childScopeQuery mirrors eshu-sdk/collector ScopeQuery on childClaim.
type childScopeQuery struct {
	Ecosystem string `json:"ecosystem,omitempty"`
	Package   string `json:"package_name"`
	Version   string `json:"version"`
}

// claimEnrichment carries per-claim host enrichments injected into the
// child request without mutating Config.ExtensionConfig.
type claimEnrichment struct {
	config       map[string]any
	scopeQueries []childScopeQuery
	scopeCVEIDs  []string
	traceContext *collector.TraceContext
}

// ValidateReservedConfig fails closed if static ExtensionConfig defines a
// host-owned reserved key while its corresponding host provider is active.
// Errors name only the key, never any configured value.
func ValidateReservedConfig(cfg Config) error {
	if cfg.TokenProvider != nil {
		if _, reserved := cfg.ExtensionConfig[HostMintedGitHubTokenKey]; reserved {
			return fmt.Errorf("worker: static extension config must not define %q while a GitHub App token provider is active", HostMintedGitHubTokenKey)
		}
	}
	return nil
}

// enrichClaim resolves optional workflow.v1 RunStatusReader metadata
// (derived Go reachability target or vulnerability slot-scope queries/CVEs)
// and optional host-minted GitHub App installation tokens for one claim.
func enrichClaim(
	ctx context.Context,
	cfg Config,
	plane cutovercontract.ClaimPlane,
	lease cutovercontract.Lease,
) (claimEnrichment, *claimFailure) {
	enriched := claimEnrichment{config: cloneExtensionConfig(cfg.ExtensionConfig)}
	var installationKey string
	var derivedGoTarget bool

	if reader, ok := plane.(cutovercontract.RunStatusReader); ok {
		goKey, isGo, fail := resolveRunScopeTransport(ctx, reader, lease, &enriched)
		if fail != nil {
			return claimEnrichment{}, fail
		}
		installationKey = goKey
		derivedGoTarget = isGo
	}

	needsMint := hostMintOptedIn(cfg.ExtensionConfig, lease.ScopeID) || derivedGoTarget
	if cfg.TokenProvider != nil && needsMint {
		if installationKey == "" {
			if anchor, ok := ghsaWindowAnchorScope(lease.ScopeID); ok {
				installationKey = anchor
			}
		}
		token, err := cfg.TokenProvider.MintToken(ctx, lease.ScopeID, installationKey)
		if err != nil {
			fail := tokenMintFailure(err)
			return claimEnrichment{}, &fail
		}
		if strings.TrimSpace(token) == "" {
			fail := claimFailure{
				cause: fmt.Errorf("%w: token provider returned empty token", cutovercontract.ErrAuthDenied),
				detail: cutovercontract.FailureDetail{
					Class:     "auth_denied",
					Message:   "worker: token provider returned empty token",
					Operation: "token_mint",
				},
				terminal: true,
			}
			return claimEnrichment{}, &fail
		}
		if _, reserved := enriched.config[HostMintedGitHubTokenKey]; reserved {
			fail := claimFailure{
				cause: fmt.Errorf("%w: extension config must not define %s", cutovercontract.ErrAuthDenied, HostMintedGitHubTokenKey),
				detail: cutovercontract.FailureDetail{
					Class:     "auth_denied",
					Message:   "worker: extension config must not define reserved host token key",
					Operation: "token_mint",
				},
				terminal: true,
			}
			return claimEnrichment{}, &fail
		}
		if enriched.config == nil {
			enriched.config = make(map[string]any, 1)
		}
		enriched.config[HostMintedGitHubTokenKey] = map[string]any{
			"token":    token,
			"scope_id": lease.ScopeID,
		}
	}

	return enriched, nil
}

type retryableMarker interface{ Retryable() bool }

func tokenMintFailure(err error) claimFailure {
	if errors.Is(err, cutovercontract.ErrAuthDenied) {
		f := failureFor(err, "token_mint", "auth_denied")
		f.terminal = true
		return f
	}
	var retryable retryableMarker
	if errors.As(err, &retryable) && retryable.Retryable() {
		return failureFor(err, "token_mint", "retryable")
	}
	return claimFailure{
		cause: fmt.Errorf("%w: token mint failed", cutovercontract.ErrAuthDenied),
		detail: cutovercontract.FailureDetail{
			Class:      "auth_denied",
			Message:    "worker: github app token mint denied",
			Operation:  "token_mint",
			StatusCode: statusCodeOf(err),
		},
		terminal: true,
	}
}

// hostMintOptedIn reports whether the claimed scope opts into host-minted
// GitHub App tokens via a matching targets entry with auth_mode == "host_minted".
// First matching entry wins; GHSA window scopes inherit their stream anchor.
func hostMintOptedIn(config map[string]any, scopeID string) bool {
	if config == nil {
		return false
	}
	entries, ok := config["targets"].([]any)
	if !ok {
		return false
	}
	if opted, matched := targetAuthModeOptIn(entries, scopeID); matched {
		return opted
	}
	if anchor, ok := ghsaWindowAnchorScope(scopeID); ok {
		opted, _ := targetAuthModeOptIn(entries, anchor)
		return opted
	}
	return false
}

func targetAuthModeOptIn(entries []any, scopeID string) (optedIn bool, matched bool) {
	for _, entry := range entries {
		target, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		scope, _ := target["scope_id"].(string)
		if scope != scopeID {
			continue
		}
		mode, _ := target["auth_mode"].(string)
		return mode == HostMintedAuthMode, true
	}
	return false, false
}

func ghsaWindowAnchorScope(scopeID string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(scopeID), vulnIntelScopePrefix+"ghsa/")
	if !ok {
		return "", false
	}
	advisoryType, window, ok := strings.Cut(rest, ghsaWindowInfix)
	if !ok || strings.TrimSpace(advisoryType) == "" || strings.TrimSpace(window) == "" || strings.Contains(advisoryType, "/") {
		return "", false
	}
	return vulnIntelScopePrefix + "ghsa/" + advisoryType, true
}

func resolveRunScopeTransport(
	ctx context.Context,
	reader cutovercontract.RunStatusReader,
	lease cutovercontract.Lease,
	enriched *claimEnrichment,
) (installationKey string, derivedGo bool, fail *claimFailure) {
	scopeID := strings.TrimSpace(lease.ScopeID)
	_, isGo := parseGoReachabilityScopeID(scopeID)
	osvEco, isOSVSlot := parseDerivedOSVSlotScope(scopeID)
	isEPSSSlot := isEPSSFindingsSlotScope(scopeID)
	if !isGo && !isOSVSlot && !isEPSSSlot {
		return "", false, nil
	}
	runID := strings.TrimSpace(lease.RunID)
	if runID == "" {
		f := slotScopeFailure(fmt.Errorf("%w: blank run id for derived or sharded scope", cutovercontract.ErrSlotScopeTransport))
		return "", false, &f
	}
	status, err := reader.GetRunStatus(ctx, runID)
	if err != nil {
		if errors.Is(err, cutovercontract.ErrRunNotFound) {
			f := slotScopeFailure(fmt.Errorf("%w: %w", cutovercontract.ErrSlotScopeTransport, err))
			return "", false, &f
		}
		f := failureFor(err, "run_status_read", "retryable")
		return "", false, &f
	}
	if isGo {
		target, err := resolveGoReachabilityTarget(status.RequestedScopeSet, scopeID)
		if err != nil {
			f := slotScopeFailure(fmt.Errorf("%w: %w", cutovercontract.ErrSlotScopeTransport, err))
			return "", false, &f
		}
		if _, reserved := enriched.config[HostDerivedTargetKey]; reserved {
			f := slotScopeFailure(fmt.Errorf("%w: static config must not define %s", cutovercontract.ErrSlotScopeTransport, HostDerivedTargetKey))
			return "", false, &f
		}
		if enriched.config == nil {
			enriched.config = make(map[string]any, 1)
		}
		enriched.config[HostDerivedTargetKey] = map[string]any{
			"scope_id":          target.ScopeID,
			"repository_id":     target.RepositoryID,
			"source_commit_sha": target.SourceCommitSHA,
			"clone_url":         target.CloneURL,
		}
		return target.installationKey(), true, nil
	}
	if isOSVSlot {
		queries, err := resolveSlotScopeQueries(status.RequestedScopeSet, scopeID, osvEco)
		if err != nil {
			f := slotScopeFailure(fmt.Errorf("%w: %w", cutovercontract.ErrSlotScopeTransport, err))
			return "", false, &f
		}
		enriched.scopeQueries = queries
		return "", false, nil
	}
	cves, err := resolveSlotScopeCVEIDs(status.RequestedScopeSet, scopeID)
	if err != nil {
		f := slotScopeFailure(fmt.Errorf("%w: %w", cutovercontract.ErrSlotScopeTransport, err))
		return "", false, &f
	}
	enriched.scopeCVEIDs = cves
	return "", false, nil
}

func slotScopeFailure(err error) claimFailure {
	return claimFailure{
		cause: err,
		detail: cutovercontract.FailureDetail{
			Class:     "slot_scope_transport",
			Message:   err.Error(),
			Operation: "scope_transport",
		},
		terminal: true,
	}
}
