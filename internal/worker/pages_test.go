// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// scriptRunner answers every collector call from a script: each call
// consumes the head answer. It records every contract it receives so
// tests prove the continuation cursor rides the second call onward
// while the first call stays continuation-free.
type scriptRunner struct {
	answers   []scriptAnswer
	contracts [][]byte
}

type scriptAnswer struct {
	result []byte
	err    error
}

func (s *scriptRunner) RunCollector(_ context.Context, contract []byte) ([]byte, error) {
	s.contracts = append(s.contracts, contract)
	if len(s.answers) == 0 {
		return nil, errors.New("script exhausted")
	}
	head := s.answers[0]
	s.answers = s.answers[1:]
	return head.result, head.err
}

func pagedConfig(protocol string) Config {
	cfg := testConfig()
	cfg.SDKProtocol = protocol
	cfg.MaxAttempts = 100
	return cfg
}

func pageResult(protocol, state string, facts []string, page string) []byte {
	factElements := make([]string, 0, len(facts))
	for _, fact := range facts {
		factElements = append(factElements, `{"kind":`+jsonString(fact)+`,"schema_version":"v1"}`)
	}
	raw := `{"protocol_version":` + jsonString(protocol) + `,"state":` + jsonString(state) +
		`,"facts":[` + strings.Join(factElements, ",") + `],"statuses":[]`
	if page != "" {
		raw += `,"page":` + page
	}
	return []byte(raw + `}`)
}

func jsonString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func itoa(n int) string { return strconv.Itoa(n) }

// TestCollectPagesSingleShotPassthrough proves a paged-protocol child
// that answers without a page envelope returns its bytes unchanged:
// single-shot children keep working under a paged protocol.
func TestCollectPagesSingleShotPassthrough(t *testing.T) {
	cfg := pagedConfig("collector-sdk/v1alpha3")
	first := pageResult("collector-sdk/v1alpha3", "complete", []string{"a"}, "")
	runner := &scriptRunner{answers: []scriptAnswer{{result: first}}}
	got, err := collectPages(context.Background(), cfg, runner, []byte(`{}`), first)
	if err != nil {
		t.Fatalf("collectPages error = %v", err)
	}
	if string(got) != string(first) {
		t.Fatalf("collectPages = %s, want the single-shot bytes unchanged", got)
	}
	if len(runner.contracts) != 0 {
		t.Fatalf("collectPages made %d calls, want zero for a single-shot answer", len(runner.contracts))
	}
}

// TestCollectPagesReassemblesTwoPages proves the continuation loop: the
// first call carries no continuation key, the second echoes the cursor,
// and the assembled result concatenates facts from both pages.
func TestCollectPagesReassemblesTwoPages(t *testing.T) {
	cfg := pagedConfig("collector-sdk/v1alpha3")
	first := pageResult("collector-sdk/v1alpha3", "complete", []string{"a"},
		`{"cursor":"tok-1","more":true,"page_index":0,"total_facts":2}`)
	cfg.MaxResultPages = 0
	second := pageResult("collector-sdk/v1alpha3", "complete", []string{"b"},
		`{"more":false,"page_index":1,"total_facts":2}`)
	runner := &scriptRunner{answers: []scriptAnswer{{result: second}}}
	contract := contractFor(cfg, testLease())
	got, err := collectPages(context.Background(), cfg, runner, contract, first)
	if err != nil {
		t.Fatalf("collectPages error = %v", err)
	}
	var assembled struct {
		State string `json:"state"`
		Facts []struct {
			Kind string `json:"kind"`
		} `json:"facts"`
		Page json.RawMessage `json:"page"`
	}
	if err := json.Unmarshal(got, &assembled); err != nil {
		t.Fatalf("assembled result is not JSON: %v", err)
	}
	if assembled.State != "complete" || len(assembled.Facts) != 2 ||
		assembled.Facts[0].Kind != "a" || assembled.Facts[1].Kind != "b" {
		t.Fatalf("assembled = %s, want both pages' facts in order", got)
	}
	if len(assembled.Page) != 0 {
		t.Fatalf("assembled carries a page envelope %s, want framing stripped", assembled.Page)
	}
	if len(runner.contracts) != 1 {
		t.Fatalf("collectPages made %d calls, want one continuation", len(runner.contracts))
	}
	var continued map[string]json.RawMessage
	if err := json.Unmarshal(runner.contracts[0], &continued); err != nil {
		t.Fatalf("continued contract is not JSON: %v", err)
	}
	var continuation struct {
		Cursor string `json:"cursor"`
	}
	if err := json.Unmarshal(continued["continuation"], &continuation); err != nil || continuation.Cursor != "tok-1" {
		t.Fatalf("continued contract continuation = %s, want the cursor tok-1", continued["continuation"])
	}
	var firstContract map[string]json.RawMessage
	if err := json.Unmarshal(contract, &firstContract); err != nil {
		t.Fatalf("first contract is not JSON: %v", err)
	}
	if _, ok := firstContract["continuation"]; ok {
		t.Fatalf("first contract %s carries continuation, want it absent", contract)
	}
}

// TestCollectPagesAlternateSpellings proves the envelope accepts every
// documented cursor/more spelling: continuation_token with has_more,
// and next_page_token mid-stream.
func TestCollectPagesAlternateSpellings(t *testing.T) {
	cfg := pagedConfig("collector-sdk/v1alpha2")
	first := pageResult("collector-sdk/v1alpha2", "partial", []string{"a"},
		`{"continuation_token":"tok-9","has_more":true,"page_index":0,"total_facts":2}`)
	second := pageResult("collector-sdk/v1alpha2", "complete", []string{"b"},
		`{"next_page_token":"","has_more":false,"page_index":1,"total_facts":2}`)
	runner := &scriptRunner{answers: []scriptAnswer{{result: second}}}
	got, err := collectPages(context.Background(), cfg, runner, contractFor(cfg, testLease()), first)
	if err != nil {
		t.Fatalf("collectPages error = %v", err)
	}
	var assembled struct {
		Facts []struct {
			Kind string `json:"kind"`
		} `json:"facts"`
	}
	if err := json.Unmarshal(got, &assembled); err != nil {
		t.Fatalf("assembled result is not JSON: %v", err)
	}
	if len(assembled.Facts) != 2 {
		t.Fatalf("assembled = %s, want both pages' facts", got)
	}
}

// TestCollectPagesBounded proves a malformed child that always asks
// for more cannot hold the claim past the page bound: the loop stops
// at the configured maximum with a terminal-class error.
func TestCollectPagesBounded(t *testing.T) {
	cfg := pagedConfig("collector-sdk/v1alpha3")
	cfg.MaxResultPages = 3
	stream := pageResult("collector-sdk/v1alpha3", "complete", []string{"a"},
		`{"cursor":"tok","more":true,"page_index":0,"total_facts":99}`)
	runner := &scriptRunner{}
	for i := 0; i < 10; i++ {
		runner.answers = append(runner.answers, scriptAnswer{result: pageResult("collector-sdk/v1alpha3",
			"complete", []string{"a"},
			`{"cursor":"tok","more":true,"page_index":`+itoa(i+1)+`,"total_facts":99}`)})
	}
	_, err := collectPages(context.Background(), cfg, runner, contractFor(cfg, testLease()), stream)
	if err == nil {
		t.Fatal("collectPages = nil error, want the page bound")
	}
	if !strings.Contains(err.Error(), "exceeded 3 pages") {
		t.Fatalf("collectPages error = %v, want the page bound named", err)
	}
	if len(runner.contracts) != 2 {
		t.Fatalf("collectPages made %d calls, want the bound of 3 pages (first plus two continuations)", len(runner.contracts))
	}
}

// TestCollectPagesFramingViolations proves every framing violation is
// terminal-class: skipped page indexes, drifting totals, mid-stream
// envelope drops, version drift, and short totals.
func TestCollectPagesFramingViolations(t *testing.T) {
	cfg := pagedConfig("collector-sdk/v1alpha3")
	first := func() []byte {
		return pageResult("collector-sdk/v1alpha3", "complete", []string{"a"},
			`{"cursor":"tok","more":true,"page_index":0,"total_facts":2}`)
	}
	cases := []struct {
		name   string
		second []byte
		want   string
	}{
		{"skipped index", pageResult("collector-sdk/v1alpha3", "complete", []string{"b"},
			`{"more":false,"page_index":7,"total_facts":2}`), "page_index 7 breaks the sequence"},
		{"drifting total", pageResult("collector-sdk/v1alpha3", "complete", []string{"b"},
			`{"more":false,"page_index":1,"total_facts":5}`), "total_facts changed mid-stream"},
		{"short assembly", pageResult("collector-sdk/v1alpha3", "complete", nil,
			`{"more":false,"page_index":1,"total_facts":2}`), "reassembled 1 facts, want declared total 2"},
		{"version drift", pageResult("collector-sdk/v1alpha1", "complete", []string{"b"},
			`{"more":false,"page_index":1,"total_facts":2}`), "speaks"},
		{"envelope dropped", pageResult("collector-sdk/v1alpha3", "complete", []string{"b"}, ""), "dropped its page envelope"},
		{"final cursor", pageResult("collector-sdk/v1alpha3", "complete", []string{"b"},
			`{"cursor":"tok","more":false,"page_index":1,"total_facts":2}`), "final page must not carry a cursor"},
		{"missing cursor", pageResult("collector-sdk/v1alpha3", "complete", []string{"b"},
			`{"more":true,"page_index":1,"total_facts":2}`), "missing its cursor"},
		{"bad state continues", pageResult("collector-sdk/v1alpha3", "retryable", []string{"b"},
			`{"cursor":"tok","more":true,"page_index":1,"total_facts":2}`), "must not request continuation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &scriptRunner{answers: []scriptAnswer{{result: tc.second}}}
			_, err := collectPages(context.Background(), cfg, runner, contractFor(cfg, testLease()), first())
			if err == nil {
				t.Fatal("collectPages = nil error, want a framing violation")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("collectPages error = %v, want it to mention %q", err, tc.want)
			}
			failure := pageFailure(err)
			if !failure.terminal {
				t.Fatal("page framing violation routes non-terminal, want terminal")
			}
		})
	}
}

// TestCollectPagesVerdictPage proves a retryable continuation verdict
// ends the stream with its own bytes, dropping the earlier pages'
// facts rather than stamping a failure result that carries them.
func TestCollectPagesVerdictPage(t *testing.T) {
	cfg := pagedConfig("collector-sdk/v1alpha3")
	first := pageResult("collector-sdk/v1alpha3", "complete", []string{"a"},
		`{"cursor":"tok","more":true,"page_index":0,"total_facts":0}`)
	verdict := pageResult("collector-sdk/v1alpha3", "retryable", nil, "")
	runner := &scriptRunner{answers: []scriptAnswer{{result: verdict}}}
	got, err := collectPages(context.Background(), cfg, runner, contractFor(cfg, testLease()), first)
	if err != nil {
		t.Fatalf("collectPages error = %v", err)
	}
	var routed struct {
		State string `json:"state"`
		Facts []any  `json:"facts"`
	}
	if err := json.Unmarshal(got, &routed); err != nil {
		t.Fatalf("verdict result is not JSON: %v", err)
	}
	if routed.State != "retryable" || len(routed.Facts) != 0 {
		t.Fatalf("verdict = %s, want the retryable page with no facts", got)
	}
}

// TestCollectPagesMalformedFirst proves corrupt JSON and malformed
// envelopes on the first call fail the framing, never assemble.
func TestCollectPagesMalformedFirst(t *testing.T) {
	cfg := pagedConfig("collector-sdk/v1alpha3")
	for _, raw := range []string{
		`{broken`,
		`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","page":42}`,
		`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","page":{"cursor":7,"more":false}}`,
	} {
		if _, err := collectPages(context.Background(), cfg, &scriptRunner{}, []byte(`{}`), []byte(raw)); err == nil {
			t.Fatalf("collectPages(%q) = nil error, want a framing violation", raw)
		}
	}
	if hasPageEnvelope(pageResult("collector-sdk/v1alpha1", "complete", nil,
		`{"cursor":"t","more":true,"page_index":0}`)) != true {
		t.Fatal("hasPageEnvelope = false for an enveloped answer, want true")
	}
	if hasPageEnvelope(pageResult("collector-sdk/v1alpha1", "complete", nil, "")) {
		t.Fatal("hasPageEnvelope = true for a single-shot answer, want false")
	}
}
