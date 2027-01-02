// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// This file freezes the CI workflow, lint-pin, and coverage-floor contract
// after the inline lane bodies moved to the pinned eshu-hq/.github reusable
// workflow. Workflow and config checks use plain text/regex parsing, with
// no YAML dependency.

const (
	ciWorkflowPath = ".github/workflows/ci.yml"

	// wantReusableUses is the pinned go-collector-ci v3 commit carrying the
	// default-on docs-check and public-hygiene lanes, never a mutable tag.
	// Tests that reason about reusable behavior derive from this pin, so
	// moving it requires re-verifying the upstream body.
	wantReusableUses = "eshu-hq/.github/.github/workflows/go-collector-ci.yml@343f038577d14aee2ea588ee4b85827cc0467a9c"

	wantGolangciLintVersion = "v2.13.0"
)

var (
	pinnedActionRE      = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._/-]+@[0-9a-f]{40}$`)
	jobHeaderRE         = regexp.MustCompile(`(?m)^  ([a-z][a-z-]*):[ \t]*$`)
	secretUseRE         = regexp.MustCompile(`secrets\.([A-Za-z0-9_]+)`)
	floorLiteralRE      = regexp.MustCompile(`(?m)^COVERAGE_FLOOR\s*\??=\s*["']?([0-9.]+)["']?`)
	lintVersionMakefile = regexp.MustCompile(`(?m)^GOLANGCI_LINT_VERSION\s*\??=\s*["']?([^\s"']+)["']?`)
	trailingNoteRE      = regexp.MustCompile(`\s+#.*$`)
	callerJobs          = []string{"changes", "lanes", "scheduled-findings", "ci-complete"}
	wantTimeouts        = map[string]string{"changes": "5", "scheduled-findings": "5", "ci-complete": "5"}
)

type ciWorkflow struct {
	raw  string
	text string
	jobs map[string]string
}

func repoRoot(t *testing.T) string {
	t.Helper()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(thisFile)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above test file")
		}
		dir = parent
	}
}

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()

	path := filepath.Join(repoRoot(t), rel)
	data, err := os.ReadFile(path) // #nosec G304 -- test reads fixed repo-relative config/workflow paths
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func loadCIWorkflow(t *testing.T) ciWorkflow {
	t.Helper()

	raw := readRepoFile(t, ciWorkflowPath)
	var kept []string
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			continue
		}
		kept = append(kept, trailingNoteRE.ReplaceAllString(line, ""))
	}
	text := strings.Join(kept, "\n")
	_, jobsText, ok := strings.Cut(text, "\njobs:\n")
	if !ok {
		t.Fatal("ci.yml defines no jobs")
	}
	jobs := map[string]string{}
	headers := jobHeaderRE.FindAllStringSubmatchIndex(jobsText, -1)
	for i, h := range headers {
		end := len(jobsText)
		if i+1 < len(headers) {
			end = headers[i+1][0]
		}
		jobs[jobsText[h[2]:h[3]]] = jobsText[h[1]:end]
	}
	return ciWorkflow{raw: raw, text: text, jobs: jobs}
}

func yamlField(block, key string) string {
	re := regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(key) + `:[ \t]*(\S.*)$`)
	m := re.FindStringSubmatch(block)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func (w ciWorkflow) job(t *testing.T, name string) string {
	t.Helper()

	block, ok := w.jobs[name]
	if !ok {
		t.Fatalf("ci.yml has no %q job", name)
	}
	return block
}

func TestCIWorkflowIsThinCallerOfPinnedReusable(t *testing.T) {
	t.Parallel()

	w := loadCIWorkflow(t)
	var got []string
	for name := range w.jobs {
		got = append(got, name)
	}
	sort.Strings(got)
	want := append([]string(nil), callerJobs...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("ci.yml jobs = %v, want exactly %v: lane bodies live in the reusable", got, want)
	}
	lanes := w.job(t, "lanes")
	if uses := yamlField(lanes, "uses"); uses != wantReusableUses {
		t.Errorf("lanes uses %q, want pinned reusable %q", uses, wantReusableUses)
	}
	if !strings.Contains(w.raw, wantReusableUses+" # v3") {
		t.Errorf("lanes pin lacks trailing %q version comment", "# v3")
	}
	if strings.Contains(lanes, "steps:") {
		t.Error("lanes carries inline steps, want a pure reusable call")
	}
}

func TestCIWorkflowPinsActionsByCommitSHA(t *testing.T) {
	t.Parallel()

	w := loadCIWorkflow(t)
	uses := regexp.MustCompile(`(?m)^\s+(?:- )?uses:[ \t]*(\S+)`).FindAllStringSubmatch(w.text, -1)
	if len(uses) == 0 {
		t.Fatal("ci.yml has no uses: lines")
	}
	for _, m := range uses {
		if !pinnedActionRE.MatchString(m[1]) {
			t.Errorf("uses %q, want a full 40-hex commit SHA pin", m[1])
		}
	}
}

func TestCIWorkflowPushRunsOnMainOnly(t *testing.T) {
	t.Parallel()

	raw := readRepoFile(t, ciWorkflowPath)
	var onBlock []string
	inOn := false
	for _, line := range strings.Split(raw, "\n") {
		if line == "on:" {
			inOn = true
			continue
		}
		if inOn && line != "" && !strings.HasPrefix(line, " ") {
			break
		}
		if inOn {
			onBlock = append(onBlock, line)
		}
	}
	if len(onBlock) == 0 {
		t.Fatal("ci.yml has no on: block")
	}

	var push []string
	inPush := false
	for _, line := range onBlock {
		trimmed := strings.TrimSpace(line)
		if (strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(trimmed, ":")) || strings.HasPrefix(trimmed, "push:") {
			inPush = strings.HasPrefix(trimmed, "push:")
			if inPush {
				push = append(push, trimmed)
			}
			continue
		}
		if inPush {
			push = append(push, trimmed)
		}
	}
	if len(push) == 0 {
		t.Fatal("ci.yml on: has no push trigger")
	}
	block := strings.Join(push, "\n")
	if !strings.Contains(block, "branches") || !strings.Contains(block, "main") {
		t.Errorf("push trigger is %q, want branches filter naming main", block)
	}
}

func TestCIWorkflowLaneGatesAndTools(t *testing.T) {
	t.Parallel()

	lanes := loadCIWorkflow(t).job(t, "lanes")
	for input, want := range map[string]string{
		"module":                 "extension-host",
		"go-version-file":        "go.mod",
		"coverage-floor":         "90.0",
		"golangci-lint-version":  wantGolangciLintVersion,
		"govulncheck-version":    "v1.9.0",
		"gosec-version":          "v2.30.0",
		"actionlint-version":     "1.7.12",
		"actionlint-sha256":      "8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8",
		"image-tag":              "eshu-extension-host:ci",
		"image-context":          ".",
		"upload-sarif":           "true",
		"gosec-fail-on-findings": "${{ github.event_name == 'schedule' }}",
		"run-lint":               "${{ github.event_name != 'pull_request' || needs.changes.outputs.go == 'true' || needs.changes.outputs.misc == 'true' || needs.changes.outputs.workflows == 'true' }}",
		"run-test":               "${{ github.event_name != 'pull_request' || needs.changes.outputs.go == 'true' || needs.changes.outputs.fixtures == 'true' || needs.changes.outputs.shell == 'true' || needs.changes.outputs.misc == 'true' || needs.changes.outputs.workflows == 'true' }}",
		"run-race":               "${{ github.event_name != 'pull_request' || needs.changes.outputs.go == 'true' || needs.changes.outputs.misc == 'true' || needs.changes.outputs.workflows == 'true' }}",
		"run-shell":              "${{ github.event_name == 'pull_request' && needs.changes.outputs.shell == 'true' }}",
		"run-image":              "${{ github.event_name != 'pull_request' || needs.changes.outputs.image == 'true' || needs.changes.outputs.go == 'true' || needs.changes.outputs.misc == 'true' || needs.changes.outputs.workflows == 'true' }}",
		"run-boundary":           "${{ github.event_name != 'pull_request' || needs.changes.outputs.go == 'true' || needs.changes.outputs.misc == 'true' || needs.changes.outputs.workflows == 'true' }}",
		"run-govulncheck":        "${{ github.event_name != 'pull_request' || needs.changes.outputs.deps == 'true' || needs.changes.outputs.workflows == 'true' }}",
		"run-gosec":              "${{ github.event_name != 'pull_request' || needs.changes.outputs.go == 'true' || needs.changes.outputs.misc == 'true' || needs.changes.outputs.workflows == 'true' }}",
		"run-actionlint":         "${{ github.event_name != 'pull_request' || needs.changes.outputs.workflows == 'true' }}",
	} {
		if got := yamlField(lanes, input); got != want {
			t.Errorf("lanes input %q = %q, want %q", input, got, want)
		}
	}

	for _, want := range []string{
		"image-command: |",
		`grep -Ec '^[[:space:]]*FROM ([^[:space:]]+[[:space:]]+)*[^[:space:]]+@sha256:[0-9a-f]{64}' Dockerfile`,
		"docker build --build-arg VERSION=ci-stamp-proof -t eshu-extension-host:ci .",
		`"mode":"dark"`,
		`"version":"ci-stamp-proof"`,
		"extension_host_claims_enabled 0",
		"http://127.0.0.1:18082/claims",
		"--claims-enabled=true",
		"boundary-command: |",
		`grep -qx 'github.com/eshu-hq/eshu-sdk/otel v0.2.0'`,
		`grep -qx 'github.com/eshu-hq/eshu-sdk/collector v0.7.0'`,
		`grep -qx 'github.com/eshu-hq/eshu-sdk/runtimecontract v0.8.0'`,
		`grep -qx 'github.com/eshu-hq/eshu-sdk/workflowv1 v0.1.1'`,
		"go list -deps",
		"FAIL: banned package in build closure",
		"FAIL: unallowlisted build deps:",
		"git diff --check",
		"TestImportBoundary",
	} {
		if !strings.Contains(lanes, want) {
			t.Errorf("lanes block lacks %q", want)
		}
	}
}

func TestCoverageFloorAndLintConfigParity(t *testing.T) {
	t.Parallel()

	makefile := readRepoFile(t, "Makefile")
	lanes := loadCIWorkflow(t).job(t, "lanes")

	floorMatch := floorLiteralRE.FindStringSubmatch(makefile)
	ciFloor := yamlField(lanes, "coverage-floor")
	if floorMatch == nil || ciFloor == "" {
		t.Fatalf("COVERAGE_FLOOR missing (Makefile=%v lanes=%q)", floorMatch, ciFloor)
	}
	if floorMatch[1] != ciFloor {
		t.Errorf("COVERAGE_FLOOR drift: Makefile=%s lanes=%s", floorMatch[1], ciFloor)
	}

	lintMatch := lintVersionMakefile.FindStringSubmatch(makefile)
	ciLint := yamlField(lanes, "golangci-lint-version")
	if lintMatch == nil || ciLint == "" {
		t.Fatalf("GOLANGCI_LINT_VERSION missing (Makefile=%v lanes=%q)", lintMatch, ciLint)
	}
	if lintMatch[1] != wantGolangciLintVersion || ciLint != wantGolangciLintVersion {
		t.Errorf("golangci-lint version drift: Makefile=%s lanes=%s want=%s", lintMatch[1], ciLint, wantGolangciLintVersion)
	}

	lintCfg := readRepoFile(t, ".golangci.yml")
	if regexp.MustCompile(`(?m)^\s+presets:`).MatchString(lintCfg) {
		t.Error(".golangci.yml still defines stale presets:")
	}
	for _, want := range []string{"max-issues-per-linter: 0", "max-same-issues: 0"} {
		if !strings.Contains(lintCfg, want) {
			t.Errorf(".golangci.yml lacks %q", want)
		}
	}
}

func TestCIWorkflowPermissionsTimeoutsAndConcurrency(t *testing.T) {
	t.Parallel()

	w := loadCIWorkflow(t)
	head, _, _ := strings.Cut(w.text, "\njobs:\n")
	if !strings.Contains(head, "permissions:\n  contents: read\n") {
		t.Error("top-level permissions lack contents: read")
	}
	if !strings.Contains(head, "github.event.pull_request.number") ||
		!strings.Contains(head, "cancel-in-progress: ${{ github.event_name == 'pull_request' }}") {
		t.Error("concurrency must group per PR and cancel superseded pull-request runs only")
	}
	for _, m := range secretUseRE.FindAllStringSubmatch(w.text, -1) {
		if m[1] != "GITHUB_TOKEN" {
			t.Errorf("uses configured secret %q, want none but GITHUB_TOKEN", m[1])
		}
	}

	if got := yamlField(w.job(t, "changes"), "if"); got != "" {
		t.Errorf("changes carries if: %q, want none", got)
	}
	lanes := w.job(t, "lanes")
	if got := yamlField(lanes, "needs"); got != "[changes]" {
		t.Errorf("lanes needs %q, want [changes]", got)
	}
	if !strings.Contains(lanes, "security-events: write") {
		t.Error("lanes lacks security-events: write needed for opt-in upload-sarif")
	}

	findings := w.job(t, "scheduled-findings")
	if got := yamlField(findings, "if"); got != "failure() && github.event_name == 'schedule'" {
		t.Errorf("scheduled-findings if = %q, want failure() && github.event_name == 'schedule'", got)
	}
	if got := yamlField(findings, "needs"); got != "[lanes]" {
		t.Errorf("scheduled-findings needs %q, want [lanes]", got)
	}
	for _, want := range []string{
		"issues: write",
		"GH_REPO: ${{ github.repository }}",
		"needs.lanes.outputs.govulncheck-result",
		"needs.lanes.outputs.gosec-result",
	} {
		if !strings.Contains(findings, want) {
			t.Errorf("scheduled-findings lacks %q", want)
		}
	}

	for name, block := range w.jobs {
		got := yamlField(block, "timeout-minutes")
		if name == "lanes" {
			if got != "" {
				t.Errorf("lanes sets timeout-minutes %q: forbidden on reusable calls", got)
			}
			continue
		}
		if want := wantTimeouts[name]; got != want {
			t.Errorf("job %s timeout-minutes = %q, want %q", name, got, want)
		}
	}
}

func aggregatorProblems(run string) []string {
	var problems []string
	if !strings.Contains(run, `v["result"]`) && !strings.Contains(run, `.get("result")`) {
		problems = append(problems, `aggregator must compare v["result"] per job, not whole job objects`)
	}
	if strings.Contains(run, "join(needs.*.result") {
		problems = append(problems, "aggregator must not expand needs.*.result")
	}
	for _, want := range []string{`"failure"`, `"cancelled"`, "skip"} {
		if !strings.Contains(run, want) {
			problems = append(problems, "aggregator never mentions "+want)
		}
	}
	return problems
}

func TestCICompleteAggregatesPerJobResults(t *testing.T) {
	t.Parallel()

	complete := loadCIWorkflow(t).job(t, "ci-complete")
	if got := yamlField(complete, "if"); got != "always()" {
		t.Errorf("ci-complete if = %q, want always()", got)
	}
	if got := yamlField(complete, "needs"); got != "[changes, lanes, scheduled-findings]" {
		t.Errorf("ci-complete needs %q, want [changes, lanes, scheduled-findings]", got)
	}
	if got := yamlField(complete, "NEEDS_JSON"); got != "${{ toJSON(needs) }}" {
		t.Errorf("ci-complete NEEDS_JSON = %q, want toJSON(needs)", got)
	}
	if problems := aggregatorProblems(complete); len(problems) > 0 {
		t.Errorf("ci-complete aggregator breaks its contract:\n%s", strings.Join(problems, "\n"))
	}
	for name, run := range map[string]string{
		"bare needs array": "RESULTS: ${{ join(needs.*.result, ' ') }}\nfor result in $RESULTS; do [ \"$result\" = success ] || exit 1; done",
		"whole objects":    `bad = {k: v for k, v in needs.items() if v == "failure"}`,
	} {
		if len(aggregatorProblems(run)) == 0 {
			t.Errorf("%s: aggregator check accepted a violating mutant", name)
		}
	}
}
