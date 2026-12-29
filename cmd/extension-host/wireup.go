// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Cutover wiring for the extension-host binary: the
// enabled claim flow behind --claims-enabled or a Go true spelling of
// ESHU_EXTENSIONHOST_CUTOVER_ENABLED. It builds the worker config, the
// claim-plane client, and the collector runner from the environment, then
// runs the worker loop until ctx ends. Every construction error is a
// startup failure: nonzero exit with the offending variable named and no
// value logged. --dry-run keeps claims, leases, and heartbeats live while
// the commit step only logs the result shape through the compare sink.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/eshu-hq/eshu-extension-host/internal/adapter"
	"github.com/eshu-hq/eshu-extension-host/internal/claimplane"
	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-extension-host/internal/githubapp"
	"github.com/eshu-hq/eshu-extension-host/internal/registry"
	"github.com/eshu-hq/eshu-extension-host/internal/worker"
)

// Environment knobs the enabled flow reads beyond the worker's own
// contract. The gate is boolean by construction: a Go boolean spelling
// enables or stays dark, blank stays dark, and anything else fails
// closed so a typo never ships an unintended posture. The collector
// path names the child binary the adapter executes per held claim; the
// explicit path wins, the component home backs it up, and neither
// resolving means startup fails closed instead of deriving silently.
const (
	envCutoverEnabled   = "ESHU_EXTENSIONHOST_CUTOVER_ENABLED"
	envCollectorPath    = "ESHU_EXTENSIONHOST_COLLECTOR_PATH"
	envCollectorArgs    = "ESHU_EXTENSIONHOST_COLLECTOR_ARGS"
	envStdoutLimitBytes = "ESHU_EXTENSIONHOST_STDOUT_LIMIT_BYTES"
	envComponentHome    = "ESHU_COMPONENT_HOME"
)

// cutoverEnabledByEnv resolves the environment half of the cutover gate
// with exactly the strconv.ParseBool spellings: "1", "t", "T", "TRUE",
// "true", "True" enable; blank, "0", "f", "F", "FALSE", "false",
// "False" stay dark. Any other value is a startup error naming the
// variable, never the value, so a Helm chart rendering "true" boots
// cleanly while a typo still fails closed.
func cutoverEnabledByEnv(getenv func(string) string) (bool, error) {
	raw := strings.TrimSpace(getenv(envCutoverEnabled))
	if raw == "" {
		return false, nil
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be a Go boolean spelling (1, t, true, 0, f, false) or unset", envCutoverEnabled)
	}
	return enabled, nil
}

// newClaimPlaneClient builds the production claim-plane client from the
// worker wiring: the producer pin authorizes grants, the dedicated
// instance knob feeds the plane's (kind, instance) match key, and the
// scopes declare the claimed kinds. The grant source follows the
// component home: when ESHU_COMPONENT_HOME is set the client re-reads
// the on-disk grants on every call so a revocation lands without a
// restart; when it is unset the in-memory static grant keeps the
// original fixed-deployment behavior. One constructor serves runEnabled
// and the composition test alike, so the tested wiring is the shipped
// wiring.
func newClaimPlaneClient(wcfg worker.Config) (*claimplane.Client, error) {
	return claimplane.NewClient(claimplane.Config{
		BaseURL:             wcfg.ClaimPlaneURL,
		ProducerID:          wcfg.ProducerID,
		ProducerVersion:     wcfg.ProducerVersion,
		CollectorInstanceID: wcfg.CollectorInstanceID,
		Scopes:              []string{wcfg.Scopes},
		LeaseDuration:       wcfg.LeaseTTL,
		Grants:              grantSourceFor(wcfg.ComponentHome, wcfg.ProducerID),
	})
}

// grantSourceFor selects the live grant source for one holder from the
// already-resolved worker wiring. A configured component home returns
// the file-backed re-reader; an unset home keeps the static in-memory
// grant, preserving the original fixed-deployment behavior
// byte-for-byte.
func grantSourceFor(componentHome, producerID string) claimplane.GrantSource {
	if home := strings.TrimSpace(componentHome); home != "" {
		return registry.FileGrants{Home: home, ProducerID: producerID}
	}
	return &claimplane.StaticGrants{Grants: []claimplane.Grant{{ProducerID: producerID}}}
}

// resolveCollectorPath resolves the child binary for one enabled run.
// The explicit ESHU_EXTENSIONHOST_COLLECTOR_PATH wins when set; otherwise
// a configured ESHU_COMPONENT_HOME backs it up through the component
// manifest and its well-known binary names. Either route must resolve
// to an executable file, and neither resolving is a startup error naming
// the knobs, never any path contents.
func resolveCollectorPath(getenv func(string) string) (string, error) {
	if explicit := strings.TrimSpace(getenv(envCollectorPath)); explicit != "" {
		// The probe error carries the configured path value (a
		// *PathError or *exec.Error names it), so the startup error
		// reports the reason only: the variable is named, the value
		// never leaks into logs.
		if err := checkExecutable(explicit); err != nil {
			return "", fmt.Errorf("%s is not an executable file: %s", envCollectorPath, err)
		}
		return explicit, nil
	}
	home := strings.TrimSpace(getenv(envComponentHome))
	if home == "" {
		return "", fmt.Errorf("%s is required: the collector child binary is never derived silently", envCollectorPath)
	}
	resolved, err := registry.ResolveCollectorBinary(home)
	if err != nil {
		return "", fmt.Errorf("%s or a component-home collector binary is required: %w", envCollectorPath, err)
	}
	return resolved, nil
}

// checkExecutable fails closed unless path names an executable regular
// file. A bare command name (no separator) resolves through PATH, so
// rehearsal configs can keep pointing at "sh"; anything with a
// separator names a file directly. Directories, missing files, and
// non-executable files all refuse with reason-only sentinels that
// never embed the probed path value, so startup errors can quote them
// verbatim without leaking configuration.
func checkExecutable(path string) error {
	resolved := path
	if !strings.ContainsAny(path, `/\`) {
		found, err := exec.LookPath(path)
		if err != nil {
			return errCollectorNotFound
		}
		resolved = found
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return errCollectorNotFound
	}
	if !info.Mode().IsRegular() {
		return errCollectorIsDir
	}
	if info.Mode().Perm()&0o111 == 0 {
		return errCollectorNotExecutable
	}
	return nil
}

// Reason-only collector-path probe failures. Each names the failure
// class without the probed value: the startup error quotes these
// next to the variable name, never the raw *PathError or *exec.Error.
var (
	errCollectorNotFound      = errors.New("file is missing or not resolvable")
	errCollectorIsDir         = errors.New("path is not a regular file")
	errCollectorNotExecutable = errors.New("file is not executable")
)

// Committer is the outcome half of the claim-plane seam: commit a held
// claim's result, finish the state-only claim, or record its failure.
// The claim-plane client satisfies it; the dry-run compare sink
// satisfies it without ever committing or completing. The worker loop
// keeps taking the full ClaimPlane; commitRoutedPlane binds the chosen
// committer into that shape.
type Committer interface {
	CommitClaimFacts(ctx context.Context, lease cutovercontract.Lease, resultJSON []byte) error
	Complete(ctx context.Context, lease cutovercontract.Lease, resultJSON []byte) error
	FailRetryable(ctx context.Context, lease cutovercontract.Lease, detail cutovercontract.FailureDetail) error
	FailTerminal(ctx context.Context, lease cutovercontract.Lease, detail cutovercontract.FailureDetail) error
}

// The real client is the production committer: dry-run off commits.
var _ Committer = (*claimplane.Client)(nil)

// commitRoutedPlane binds a Committer into the full ClaimPlane the worker
// loop takes. Claim, heartbeat, and release ride the embedded plane
// untouched; only the outcome trio routes to the committer, which is the
// real client in production and the compare sink in dry-run.
type commitRoutedPlane struct {
	cutovercontract.ClaimPlane
	committer Committer
}

// The routed plane still speaks the whole seam.
var _ cutovercontract.ClaimPlane = commitRoutedPlane{}

// readCommitRoutedPlane preserves cutovercontract.RunStatusReader alongside
// commitRoutedPlane so dry-run and production wiring keep workflow.v1 run
// metadata reads available to the worker loop.
type readCommitRoutedPlane struct {
	commitRoutedPlane
	cutovercontract.RunStatusReader
}

var (
	_ cutovercontract.ClaimPlane      = readCommitRoutedPlane{}
	_ cutovercontract.RunStatusReader = readCommitRoutedPlane{}
)

func routePlane(plane cutovercontract.ClaimPlane, committer Committer) cutovercontract.ClaimPlane {
	base := commitRoutedPlane{ClaimPlane: plane, committer: committer}
	if reader, ok := plane.(cutovercontract.RunStatusReader); ok {
		return readCommitRoutedPlane{commitRoutedPlane: base, RunStatusReader: reader}
	}
	return base
}

func (p commitRoutedPlane) CommitClaimFacts(ctx context.Context, lease cutovercontract.Lease, resultJSON []byte) error {
	return p.committer.CommitClaimFacts(ctx, lease, resultJSON)
}

func (p commitRoutedPlane) Complete(ctx context.Context, lease cutovercontract.Lease, resultJSON []byte) error {
	return p.committer.Complete(ctx, lease, resultJSON)
}

func (p commitRoutedPlane) FailRetryable(ctx context.Context, lease cutovercontract.Lease, detail cutovercontract.FailureDetail) error {
	return p.committer.FailRetryable(ctx, lease, detail)
}

func (p commitRoutedPlane) FailTerminal(ctx context.Context, lease cutovercontract.Lease, detail cutovercontract.FailureDetail) error {
	return p.committer.FailTerminal(ctx, lease, detail)
}

// compareSink is the shadow-mode committer: it observes the collector
// result, logs its byte count and sha256, and drops it without calling
// CommitClaimFacts or Complete. Failure outcomes still delegate
// downstream with their failure detail intact, so a failed shadow run
// records its retryable or terminal outcome instead of squatting the
// lease to expiry. It never commits, by construction: neither commit
// nor complete has a downstream call.
type compareSink struct {
	downstream Committer
	logger     *slog.Logger
}

// The sink satisfies the committer seam so it plugs into the router.
var _ Committer = (*compareSink)(nil)

// newCompareSink builds the shadow committer over the host's
// canonical logger (rt.Logger from the OTEL bootstrap). A nil logger
// discards, for tests that assert routing only.
func newCompareSink(downstream Committer, logger *slog.Logger) *compareSink {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return &compareSink{
		downstream: downstream,
		logger:     logger,
	}
}

func (s *compareSink) CommitClaimFacts(_ context.Context, lease cutovercontract.Lease, resultJSON []byte) error {
	s.logObserved("dry-run compare: commit observed, commit dropped", lease, resultJSON)
	return nil
}

func (s *compareSink) Complete(_ context.Context, lease cutovercontract.Lease, resultJSON []byte) error {
	s.logObserved("dry-run compare: result observed, complete dropped", lease, resultJSON)
	return nil
}

func (s *compareSink) logObserved(msg string, lease cutovercontract.Lease, resultJSON []byte) {
	sum := sha256.Sum256(resultJSON)
	s.logger.Info(msg,
		"event_name", "runtime.dryrun.compare",
		"claim_id", lease.ClaimID,
		"result_bytes", len(resultJSON),
		"result_sha256", hex.EncodeToString(sum[:]))
}

func (s *compareSink) FailRetryable(ctx context.Context, lease cutovercontract.Lease, detail cutovercontract.FailureDetail) error {
	return s.downstream.FailRetryable(ctx, lease, detail)
}

func (s *compareSink) FailTerminal(ctx context.Context, lease cutovercontract.Lease, detail cutovercontract.FailureDetail) error {
	return s.downstream.FailTerminal(ctx, lease, detail)
}

// buildSingleActivation preserves the single-activation environment flow
// byte-for-byte when ESHU_EXTENSIONHOST_ACTIVATIONS_PATH is unset, while
// wiring the optional host GitHub App token minter and unconditional child
// credential env scrubbing.
func buildSingleActivation(
	getenv func(string) string,
	tokenProvider worker.TokenProvider,
	dryRun bool,
	logger *slog.Logger,
	telem *hostTelemetry,
) (preparedActivation, error) {
	wcfg, err := worker.ConfigFromEnv(getenv)
	if err != nil {
		return preparedActivation{}, err
	}
	// Claim outcome lines carry the failure cause the plane rows omit;
	// without the host logger the next door refusal stays blind.
	wcfg.Logger = logger
	wcfg.TokenProvider = tokenProvider
	telem.applyTo(&wcfg)
	if err := worker.ValidateReservedConfig(wcfg); err != nil {
		return preparedActivation{}, err
	}
	plane, err := newClaimPlaneClient(wcfg)
	if err != nil {
		return preparedActivation{}, err
	}
	collectorPath, err := resolveCollectorPath(getenv)
	if err != nil {
		return preparedActivation{}, err
	}
	collectorArgs, err := resolveCollectorArgs(getenv)
	if err != nil {
		return preparedActivation{}, err
	}
	stdoutLimit, err := resolveStdoutLimit(getenv)
	if err != nil {
		return preparedActivation{}, err
	}
	runner := adapter.ProcessRunner{
		Path:          collectorPath,
		Args:          collectorArgs,
		StdoutLimit:   stdoutLimit,
		StderrLimit:   adapter.DefaultStderrLimit,
		ScrubEnv:      githubapp.ScrubEnvVars(),
		CollectorKind: wcfg.Scopes,
	}
	var committer Committer = plane
	if dryRun {
		committer = newCompareSink(plane, logger)
	}
	return preparedActivation{
		wcfg:   wcfg,
		runner: runner,
		plane:  routePlane(plane, committer),
	}, nil
}

// resolveCollectorArgs parses the optional JSON string array in
// ESHU_EXTENSIONHOST_COLLECTOR_ARGS for single-activation mode.
func resolveCollectorArgs(getenv func(string) string) ([]string, error) {
	raw := strings.TrimSpace(getenv(envCollectorArgs))
	if raw == "" {
		return nil, nil
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil, fmt.Errorf("%s must be a JSON string array", envCollectorArgs)
	}
	return args, nil
}

// resolveStdoutLimit parses the optional positive byte limit in
// ESHU_EXTENSIONHOST_STDOUT_LIMIT_BYTES for single-activation mode.
func resolveStdoutLimit(getenv func(string) string) (int64, error) {
	raw := strings.TrimSpace(getenv(envStdoutLimitBytes))
	if raw == "" {
		return 0, nil
	}
	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || limit <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", envStdoutLimitBytes)
	}
	return limit, nil
}

// runEnabled builds the enabled flow and runs one worker loop per activation
// concurrently until ctx ends or a loop fails. Any construction error fails
// closed before the admin listener opens: the binary never half-serves.
// Cancellation is a clean stop: the admin server drains, every worker loop
// abandons its hold to plane-side expiry, and the exit is 0.
func runEnabled(ctx context.Context, cfg serverConfig, logger *slog.Logger, stderr io.Writer, telem *hostTelemetry) int {
	var tokenProvider worker.TokenProvider
	minter, err := githubapp.FromEnv(os.Getenv)
	if err != nil {
		logger.Error("github app token minter config invalid, failing closed",
			"event_name", "runtime.startup.failed", "error", err)
		return 1
	}
	if minter != nil {
		tokenProvider = minter
	}
	var activations []preparedActivation
	if strings.TrimSpace(os.Getenv(envActivationsPath)) != "" {
		activations, err = buildMultiActivations(os.Getenv, tokenProvider, cfg.dryRun, logger, telem)
		if err != nil {
			logger.Error("multi-activation config invalid, failing closed",
				"event_name", "runtime.startup.failed", "error", err)
			return 1
		}
	} else {
		single, singleErr := buildSingleActivation(os.Getenv, tokenProvider, cfg.dryRun, logger, telem)
		if singleErr != nil {
			logger.Error("cutover config invalid, failing closed",
				"event_name", "runtime.startup.failed", "error", singleErr)
			return 1
		}
		activations = []preparedActivation{single}
	}
	ln, err := net.Listen("tcp", cfg.adminListen)
	if err != nil {
		logger.Error("admin listen failed, failing closed",
			"event_name", "runtime.startup.failed", "error", err)
		return 1
	}
	logger.Info("extension-host cutover enabled: claiming work until signal",
		"event_name", "runtime.startup.ready",
		"mode", "enabled", "claims_enabled", true, "dry_run", cfg.dryRun,
		"activations", len(activations),
		"addr", ln.Addr().String(), "version", version)
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	errCh := make(chan error, len(activations))
	var wg sync.WaitGroup
	for _, act := range activations {
		wg.Add(1)
		go func(a preparedActivation) {
			defer wg.Done()
			if loopErr := worker.Loop(runCtx, a.wcfg, a.runner, a.plane); loopErr != nil {
				errCh <- loopErr
				runCancel()
			}
		}(act)
	}
	serveErr := serve(runCtx, ln, newMux(version, true, telem.metricsHandler()))
	runCancel()
	wg.Wait()
	close(errCh)
	if serveErr != nil {
		logger.Error("admin server failed", "event_name", "runtime.serve.failed", "error", serveErr)
		return 1
	}
	for loopErr := range errCh {
		if loopErr != nil {
			logger.Error("worker loop failed", "event_name", "runtime.serve.failed", "error", loopErr)
			return 1
		}
	}
	return 0
}
