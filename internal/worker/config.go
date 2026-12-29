// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/registry"
	"go.opentelemetry.io/otel/trace"
)

// TokenProvider mints one host-side GitHub App installation token for a
// claimed work item. scopeID is the claimed scope; installationKey is an
// optional host-resolved owner key (such as "github-owner:<host>/<owner>"
// for derived Go reachability targets) used when scopeID itself is not
// mapped. Implementations must never include keys, JWTs, or tokens in
// returned errors.
type TokenProvider interface {
	MintToken(ctx context.Context, scopeID, installationKey string) (string, error)
}

// Environment knobs mirror the in-tree worker names
// (eshu go/cmd/collector-component-extension/config.go and
// cutover.go resolveCutoverPlan) so operators carry one vocabulary across
// the extraction: the producer pin, the collector instance id, the scope
// kind, the config handle, the claim-plane URL, and the poll/lease
// timings.
const (
	envProducerID       = "ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_ID"
	envProducerVersion  = "ESHU_EXTENSIONHOST_CUTOVER_PRODUCER_VERSION"
	envInstanceID       = "ESHU_COMPONENT_COLLECTOR_INSTANCE_ID"
	envScopeKind        = "ESHU_COMPONENT_COLLECTOR_SCOPE_KIND"
	envConfigHandle     = "ESHU_COMPONENT_COLLECTOR_CONFIG_HANDLE"
	envConfigPath       = "ESHU_COMPONENT_COLLECTOR_CONFIG_PATH"
	envClaimPlaneURL    = "ESHU_WORKFLOW_CLAIM_PLANE_URL"
	envPollInterval     = "ESHU_COMPONENT_COLLECTOR_POLL_INTERVAL"
	envLeaseTTL         = "ESHU_COMPONENT_COLLECTOR_CLAIM_LEASE_TTL"
	envClaimMaxAttempts = "ESHU_COMPONENT_COLLECTOR_CLAIM_MAX_ATTEMPTS"
	envSDKProtocol      = "ESHU_EXTENSIONHOST_SDK_PROTOCOL"
	envMaxPagesKnob     = "ESHU_EXTENSIONHOST_MAX_RESULT_PAGES"
	envComponentHome    = "ESHU_COMPONENT_HOME"
)

// Defaults mirror the in-tree fallbacks: the component scope kind, a
// one-second poll, and the 60-second claim lease TTL. The heartbeat
// interval derives as a third of the lease TTL, matching the in-tree
// 20s/60s pair and the heartbeat-must-be-less-than-lease startup law.
const (
	defaultScopeKind    = "component"
	defaultPollInterval = time.Second
	defaultLeaseTTL     = 60 * time.Second
)

// DefaultClaimMaxAttempts is the attempt budget a retryable failure
// escalates to terminal at when Config.MaxAttempts is non-positive. It
// matches the in-tree workflow.DefaultClaimMaxAttempts() value (10),
// so the extracted host and the in-tree runners exhaust a claim on
// the same attempt.
const DefaultClaimMaxAttempts = 10

// DefaultMaxResultPages bounds how many collector calls one claim may
// reassemble. It mirrors the in-tree DefaultMaxResultPages (64): a 93
// MB result needs about 24 pages at the 4 MiB stdout bound, so 64
// leaves headroom while a runaway satellite cannot hold a claim past
// its deadline one page at a time.
const DefaultMaxResultPages = 64

// Config is the enabled-flow worker wiring. Every field but Logger
// and Clock comes from the environment via ConfigFromEnv; Loop trusts
// a constructed Config and fails closed only on collaborator or
// identity misuse. Logger carries the host's structured logger for
// claim outcome lines (a nil logger stays silent) and Clock supplies
// now for retry-visibility stamps (nil reads the wall clock); both
// are set by the host process, never from the environment.
type Config struct {
	// ProducerID and ProducerVersion pin the holder identity every
	// grant decision evaluates under. They are never derived silently.
	ProducerID      string
	ProducerVersion string
	// CollectorInstanceID is the plane's (kind, instance) match key
	// carried on every ClaimNext. It is a dedicated knob, never derived
	// from the producer id: folding the producer id in here strands any
	// producer whose id differs from the instance id with an
	// unclaimable selector.
	CollectorInstanceID string
	// Scopes is the declared collector kind carried on each ClaimNext.
	Scopes string
	// ScopeKind is the collector's static scope kind rendered into each
	// child claim scope. It mirrors the in-tree collector config: the
	// satellite door requires the echo, core matches the scope id only,
	// and kind, id, and kind-of-scope stay three separate facts even
	// when one lane spells them the same.
	ScopeKind string
	// ConfigHandle is the static config handle rendered into each
	// child claim. The door requires the echo; the rehearsal producer
	// has no activation record to derive the in-tree handle from, so
	// the operator pins a rehearsal-namespaced handle here, never
	// derived silently.
	ConfigHandle string
	// ExtensionConfig is the opaque extension config object rendered
	// into each child request. It mirrors the in-tree activation
	// config cloned per claim (eshu
	// go/internal/collector/extensionhost): values are pinned at
	// deploy time from the fleet worker entry (collector_instance_id
	// plus targets), and the child artifact owns the schema, so this
	// host never interprets it.
	ExtensionConfig map[string]any
	// ClaimPlaneURL is the remote plane origin (http or https).
	ClaimPlaneURL string
	// PollInterval paces re-claims on an empty queue or a failed
	// ClaimNext. A completed claim re-polls immediately.
	PollInterval time.Duration
	// LeaseTTL is the plane-side claim hold the heartbeat renews
	// against. The worker never enforces it locally.
	LeaseTTL time.Duration
	// HeartbeatInterval paces Heartbeat during a collector run. It is
	// always a third of LeaseTTL, so the in-tree heartbeat<lease law
	// holds by construction.
	HeartbeatInterval time.Duration
	// MaxAttempts is the attempt budget for retryable failures: once a
	// lease's granted attempt reaches it, a retryable failure escalates
	// to terminal instead of requeueing. Non-positive selects
	// DefaultClaimMaxAttempts.
	MaxAttempts int
	// SDKProtocol is the collector SDK wire version rendered into each
	// child request (collector-sdk/v1alpha1 through v1alpha4).
	// v1alpha1 is the single-call default and stays byte-identical;
	// v1alpha2 through v1alpha4 run the paged continuation loop.
	// Resolved by ConfigFromEnv from the explicit knob with the
	// component manifest as backup; hand-built Configs carry it
	// directly and Loop rejects unknown spellings at entry.
	SDKProtocol string
	// MaxResultPages bounds how many collector calls one claim may
	// reassemble on the paged protocols. Non-positive selects
	// DefaultMaxResultPages.
	MaxResultPages int
	// ComponentHome is the component home holding grants.json and the
	// component manifest. When set, every emission re-reads the live
	// on-disk grants and a revocation fails the next claim result
	// closed; when unset the host keeps its original holder-level
	// behavior. Set from ESHU_COMPONENT_HOME, never from flags.
	ComponentHome string
	// Logger receives claim outcome lines. See the Config doc: set by
	// the host process, never from the environment.
	Logger *slog.Logger
	// Clock supplies now for retry-visibility stamps. See the Config
	// doc: set by the host process or tests, never from the
	// environment.
	Clock func() time.Time
	// TokenProvider optionally mints host-side GitHub App installation
	// tokens per claim for opted-in targets (auth_mode: "host_minted")
	// and derived Go reachability targets. Set by the host process from
	// ESHU_GITHUB_APP_* credentials, never exposed in child env.
	TokenProvider TokenProvider
	// Telemetry records component-extension status/result metrics and
	// replays validated satellite telemetry deltas. Set by the host
	// process from its OTEL bootstrap; nil records nothing (the
	// per-claim result log line still emits through Logger).
	Telemetry TelemetryRecorder
	// Tracer starts the collector.claimed_run span wrapping one held
	// claim. Set by the host process from its OTEL bootstrap; nil
	// starts no span (an inherited span context still propagates).
	Tracer trace.Tracer
}

// maxAttempts resolves the effective attempt budget.
func (c Config) maxAttempts() int {
	if c.MaxAttempts > 0 {
		return c.MaxAttempts
	}
	return DefaultClaimMaxAttempts
}

// now reads the configured clock, or the wall clock when unset.
func (c Config) now() time.Time {
	if c.Clock != nil {
		return c.Clock().UTC()
	}
	return time.Now().UTC()
}

// ConfigFromEnv resolves the worker wiring from the environment. It
// mirrors the in-tree fail-closed posture: a missing producer pin or
// plane URL is a startup error naming the variable, never its value;
// durations parse with time.ParseDuration and must be positive.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	producerID := strings.TrimSpace(getenv(envProducerID))
	if producerID == "" {
		return Config{}, fmt.Errorf("%s is required: the holder identity is pinned, never derived silently", envProducerID)
	}
	producerVersion := strings.TrimSpace(getenv(envProducerVersion))
	if producerVersion == "" {
		return Config{}, fmt.Errorf("%s is required: the holder identity is pinned, never derived silently", envProducerVersion)
	}
	instanceID := strings.TrimSpace(getenv(envInstanceID))
	if instanceID == "" {
		return Config{}, fmt.Errorf("%s is required: the claim match key is pinned, never derived from the producer id", envInstanceID)
	}
	scopes := strings.TrimSpace(getenv(envScopeKind))
	if scopes == "" {
		scopes = defaultScopeKind
	}
	configHandle := strings.TrimSpace(getenv(envConfigHandle))
	if configHandle == "" {
		return Config{}, fmt.Errorf("%s is required: the door requires the echo and the rehearsal producer has no activation record to derive it from", envConfigHandle)
	}
	extensionConfig, err := loadExtensionConfig(strings.TrimSpace(getenv(envConfigPath)))
	if err != nil {
		return Config{}, err
	}
	planeURL := strings.TrimSpace(getenv(envClaimPlaneURL))
	if planeURL == "" {
		return Config{}, fmt.Errorf("%s is required: the remote client, claim store, and commit fence share one plane", envClaimPlaneURL)
	}
	if err := checkPlaneURL(planeURL); err != nil {
		return Config{}, err
	}
	pollInterval, err := envDuration(getenv, envPollInterval, defaultPollInterval)
	if err != nil {
		return Config{}, err
	}
	leaseTTL, err := envDuration(getenv, envLeaseTTL, defaultLeaseTTL)
	if err != nil {
		return Config{}, err
	}
	if leaseTTL/3 <= 0 {
		return Config{}, fmt.Errorf("%s must derive a positive heartbeat interval (leaseTTL/3 > 0)", envLeaseTTL)
	}
	maxAttempts, err := envMaxAttempts(getenv)
	if err != nil {
		return Config{}, err
	}
	componentHome := strings.TrimSpace(getenv(envComponentHome))
	sdkProtocol, err := registry.SDKProtocolFor(strings.TrimSpace(getenv(envSDKProtocol)), componentHome)
	if err != nil {
		return Config{}, err
	}
	maxPages, err := envMaxResultPages(getenv)
	if err != nil {
		return Config{}, err
	}
	return Config{
		ProducerID:          producerID,
		ProducerVersion:     producerVersion,
		CollectorInstanceID: instanceID,
		Scopes:              scopes,
		ScopeKind:           scopes,
		ConfigHandle:        configHandle,
		ExtensionConfig:     extensionConfig,
		ClaimPlaneURL:       planeURL,
		PollInterval:        pollInterval,
		LeaseTTL:            leaseTTL,
		HeartbeatInterval:   leaseTTL / 3,
		MaxAttempts:         maxAttempts,
		SDKProtocol:         sdkProtocol,
		MaxResultPages:      maxPages,
		ComponentHome:       componentHome,
	}, nil
}

// envMaxAttempts resolves the optional attempt-budget knob: blank
// selects the zero value (the default budget applies at use), a
// present value must parse as a positive integer. The error names the
// variable only, never the value.
func envMaxAttempts(getenv func(string) string) (int, error) {
	raw := strings.TrimSpace(getenv(envClaimMaxAttempts))
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", envClaimMaxAttempts)
	}
	return value, nil
}

// envMaxResultPages resolves the optional page-bound knob: blank
// selects the zero value (the default page bound applies at use), a
// present value must parse as a positive integer. The error names the
// variable only, never the value.
func envMaxResultPages(getenv func(string) string) (int, error) {
	raw := strings.TrimSpace(getenv(envMaxPagesKnob))
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", envMaxPagesKnob)
	}
	return value, nil
}

// protocolVersion renders the SDK wire version for one child request.
// Blank selects the single-call v1alpha1 default, so hand-built Configs
// that predate the paged protocols keep their exact wire bytes.
func (c Config) protocolVersion() string {
	if strings.TrimSpace(c.SDKProtocol) == "" {
		return registry.SDKProtocolV1Alpha1
	}
	return strings.TrimSpace(c.SDKProtocol)
}

// paged reports whether the configured protocol runs the paged
// continuation loop. Blank (the v1alpha1 default) stays single-shot.
func (c Config) paged() bool {
	return registry.PagedProtocol(c.protocolVersion())
}

// effectiveMaxPages resolves the page bound for one paged claim.
func (c Config) effectiveMaxPages() int {
	if c.MaxResultPages > 0 {
		return c.MaxResultPages
	}
	return DefaultMaxResultPages
}

// loadExtensionConfig reads the opaque extension config object from
// the file the environment names. A blank variable, an unreadable
// file, or a file that is not a JSON object fails closed: the child
// would run blind without it, so startup refuses instead. Errors
// name the variable only, never the path or the file bytes, which
// may carry deploy-pinned secrets.
func loadExtensionConfig(path string) (map[string]any, error) {
	if path == "" {
		return nil, fmt.Errorf("%s is required: the child runs blind without its deploy-pinned config", envConfigPath)
	}
	// #nosec G304 -- path comes solely from the deploy-time operator env var
	// ESHU_COMPONENT_COLLECTOR_CONFIG_PATH, never from claim payloads or
	// network input; filepath.Clean normalizes it while keeping symlinked
	// ConfigMap/Secret mounts readable.
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: the extension config file is missing or unreadable", envConfigPath)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("%s is not a JSON object: the extension config file must hold one object", envConfigPath)
	}
	if decoded == nil {
		return nil, fmt.Errorf("%s is not a JSON object: the extension config file must hold one object", envConfigPath)
	}
	return decoded, nil
}

// checkPlaneURL fails closed on a plane origin the client could not
// dial. The error names the variable only: the value may carry a
// credential the operator pasted by mistake.
func checkPlaneURL(raw string) error {
	endpoint, err := url.ParseRequestURI(raw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL", envClaimPlaneURL)
	}
	if endpoint.Scheme != "http" && endpoint.Scheme != "https" {
		return fmt.Errorf("%s must use the http or https scheme", envClaimPlaneURL)
	}
	if endpoint.Hostname() == "" {
		return fmt.Errorf("%s must name a host", envClaimPlaneURL)
	}
	return nil
}

// envDuration mirrors the in-tree parser: blank selects the fallback, a
// present value must parse and be positive.
func envDuration(getenv func(string) string, key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("parse %s: %w", key, err)
	}
	if value <= 0 {
		return 0, fmt.Errorf("%s must be positive", key)
	}
	return value, nil
}
