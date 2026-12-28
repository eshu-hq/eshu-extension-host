// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package adapter

import (
	"context"
	"strings"
	"testing"
)

func TestRunCollectorFailureCarriesStderrDiagnostics(t *testing.T) {
	r := ProcessRunner{Path: "sh", Args: []string{"-c", `printf 'launching\nboom: bad input\n' >&2; exit 3`}}
	_, err := r.RunCollector(context.Background(), []byte(`{"claim":"c1"}`))
	if err == nil {
		t.Fatal("RunCollector = nil error, want a launch failure")
	}
	msg := err.Error()
	for _, want := range []string{"adapter process failed", "stderr_bytes=", "truncated=false", "boom: bad input", "figures="} {
		if !strings.Contains(msg, want) {
			t.Fatalf("RunCollector error = %q, want it to contain %q", msg, want)
		}
	}
}

func TestRunCollectorFailureRedactsStderrSecrets(t *testing.T) {
	r := ProcessRunner{Path: "sh", Args: []string{"-c", `printf 'api_key=hunter2-value\n' >&2; exit 1`}}
	_, err := r.RunCollector(context.Background(), []byte(`{"claim":"c1"}`))
	if err == nil {
		t.Fatal("RunCollector = nil error, want a launch failure")
	}
	if strings.Contains(err.Error(), "hunter2-value") {
		t.Fatalf("RunCollector error = %q, leaks a secret-looking value", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("RunCollector error = %q, want the redaction marker", err)
	}
}

func TestRunCollectorFailureRelaysValidatedFigures(t *testing.T) {
	figures := `{"inflated_bytes":1234,"budget_bytes":512,"compressed_bytes":99}`
	r := ProcessRunner{Path: "sh", Args: []string{"-c", `printf '%s\n' '` + figures + `' >&2; exit 2`}}
	_, err := r.RunCollector(context.Background(), []byte(`{"claim":"c1"}`))
	if err == nil {
		t.Fatal("RunCollector = nil error, want a launch failure")
	}
	msg := err.Error()
	for _, want := range []string{"inflated_bytes=1234", "budget_bytes=512", "compressed_bytes=99"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("RunCollector error = %q, want validated figures %q", msg, want)
		}
	}
}

func TestRunCollectorStderrBounded(t *testing.T) {
	// A 100 KiB stderr flood past a 1 KiB cap reports truncation with
	// the observed byte count, and the excerpt stays bounded.
	script := `i=0; while [ "$i" -lt 200 ]; do printf '0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXabcdefghijklmnopqrstuvw0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXabcdefghijklmnopqrstuvw0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXabcdefghijklmnopqrstuvw0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXabcdefghijklmnopqrstuvw0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXabcdefghijklmnopqrstuvw\n'; i=$((i+1)); done >&2; exit 1`
	r := ProcessRunner{Path: "sh", Args: []string{"-c", script}, StderrLimit: 1024}
	_, err := r.RunCollector(context.Background(), []byte(`{"claim":"c1"}`))
	if err == nil {
		t.Fatal("RunCollector = nil error, want a launch failure")
	}
	msg := err.Error()
	if !strings.Contains(msg, "truncated=true") {
		t.Fatalf("RunCollector error = %q, want truncated=true", msg)
	}
	if !strings.Contains(msg, "stderr_bytes=") {
		t.Fatalf("RunCollector error = %q, want the observed byte count", msg)
	}
	if len(msg) > 4096 {
		t.Fatalf("RunCollector error is %d bytes, want bounded diagnostics", len(msg))
	}
}

func TestRunCollectorEmptyStderrMarker(t *testing.T) {
	r := ProcessRunner{Path: "sh", Args: []string{"-c", `exit 1`}}
	_, err := r.RunCollector(context.Background(), []byte(`{"claim":"c1"}`))
	if err == nil {
		t.Fatal("RunCollector = nil error, want a launch failure")
	}
	if !strings.Contains(err.Error(), "(empty)") {
		t.Fatalf("RunCollector error = %q, want the empty-stderr marker", err)
	}
}

func TestParseStderrFigures(t *testing.T) {
	input := "noise line\n" +
		`{"inflated_bytes":10,"budget_bytes":20,"compressed_bytes":30}` + "\n" +
		"not json\n" +
		`{"inflated_bytes":-1,"budget_bytes":20,"compressed_bytes":30}` + "\n" +
		`{"inflated_bytes":1.5,"budget_bytes":20,"compressed_bytes":30}` + "\n" +
		`{"inflated_bytes":"lots","budget_bytes":20,"compressed_bytes":30}` + "\n" +
		`{"inflated_bytes":1,"budget_bytes":20}` + "\n" +
		`{"nvd_seed_read_ms":7,"nvd_seed_buckets":3,"nvd_seed_bytes":999}` + "\n" +
		`{"nvd_seed_read_ms":8,"nvd_seed_buckets":4,"nvd_seed_bytes":1000}` + "\n"
	figures := parseStderrFigures([]byte(input))
	if figures.InputLimit == nil || figures.InputLimit.InflatedBytes != 10 ||
		figures.InputLimit.BudgetBytes != 20 || figures.InputLimit.CompressedBytes != 30 {
		t.Fatalf("InputLimit = %+v, want the first complete triple", figures.InputLimit)
	}
	if figures.Seed == nil || figures.Seed.ReadMS != 8 ||
		figures.Seed.Buckets != 4 || figures.Seed.Bytes != 1000 {
		t.Fatalf("Seed = %+v, want the last complete triple", figures.Seed)
	}
}

func TestParseStderrFiguresEmpty(t *testing.T) {
	figures := parseStderrFigures([]byte("plain log lines\nno json here\n"))
	if figures.InputLimit != nil || figures.Seed != nil {
		t.Fatalf("figures = %+v, want none", figures)
	}
	if got := formatStderrFigures(figures); got != "none" {
		t.Fatalf("formatStderrFigures = %q, want none", got)
	}
}

func TestRingBufferKeepsTail(t *testing.T) {
	buf := newRingBuffer(8)
	if _, err := buf.Write([]byte("0123456789abcdef")); err != nil {
		t.Fatalf("Write error = %v", err)
	}
	if got := string(buf.Bytes()); got != "89abcdef" {
		t.Fatalf("Bytes = %q, want the kept tail", got)
	}
	if !buf.Truncated() || buf.Total() != 16 || buf.Len() != 8 {
		t.Fatalf("Truncated=%v Total=%d Len=%d, want true/16/8", buf.Truncated(), buf.Total(), buf.Len())
	}
	// A zero cap selects the default instead of keeping nothing.
	if got := newRingBuffer(0).limit; got != DefaultStderrLimit {
		t.Fatalf("default ring limit = %d, want %d", got, DefaultStderrLimit)
	}
}

// TestLastStderrLineRedactsBeforeTruncating proves an over-long line
// whose front (carrying the secret anchor) falls past the 4 KiB record
// bound still masks the surviving value tail: redaction runs on the
// whole line before the bound keeps the tail, so no unanchored secret
// tail leaks into the excerpt.
func TestLastStderrLineRedactsBeforeTruncating(t *testing.T) {
	line := "api_key=" + strings.Repeat("P", maxStderrRecordBytes) + "hunter2-tail-value"
	got := lastStderrLine([]byte("first\n" + line + "\n"))
	if strings.Contains(got, "hunter2") {
		t.Fatalf("lastStderrLine = %q, leaks the unanchored secret tail", got)
	}
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("lastStderrLine = %q, want the redaction marker", got)
	}
}

// TestRingBufferMultiWriteKeepsBoundedTail proves the in-place write
// path keeps the tail across small writes without ever growing past
// the limit.
func TestRingBufferMultiWriteKeepsBoundedTail(t *testing.T) {
	buf := newRingBuffer(8)
	for _, chunk := range []string{"0123", "4567", "89ab", "cdef"} {
		if _, err := buf.Write([]byte(chunk)); err != nil {
			t.Fatalf("Write error = %v", err)
		}
	}
	if got := string(buf.Bytes()); got != "89abcdef" {
		t.Fatalf("Bytes = %q, want the kept tail across writes", got)
	}
	if !buf.Truncated() || buf.Total() != 16 || buf.Len() != 8 {
		t.Fatalf("Truncated=%v Total=%d Len=%d, want true/16/8", buf.Truncated(), buf.Total(), buf.Len())
	}
	// A single oversize write keeps exactly the limit tail.
	buf = newRingBuffer(4)
	if _, err := buf.Write([]byte("0123456789")); err != nil {
		t.Fatalf("Write error = %v", err)
	}
	if got := string(buf.Bytes()); got != "6789" {
		t.Fatalf("Bytes = %q, want the oversize tail", got)
	}
}

func TestLastStderrLineBounded(t *testing.T) {
	if got := lastStderrLine(nil); got != "(empty)" {
		t.Fatalf("lastStderrLine(nil) = %q, want the empty marker", got)
	}
	long := strings.Repeat("x", maxStderrExcerpt+100) + "\n"
	if got := lastStderrLine([]byte("first\n" + long)); len(got) > maxStderrExcerpt+8 {
		t.Fatalf("excerpt is %d bytes, want the bound", len(got))
	}
	if got := lastStderrLine([]byte("a\nb\n")); got != "b" {
		t.Fatalf("lastStderrLine = %q, want the last line", got)
	}
}
