// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package adapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

// DefaultStderrLimit bounds one child stderr capture at 16 KiB. The
// cap keeps a chatty or hostile child from smuggling unbounded payload
// material into host memory, logs, or failure rows.
const DefaultStderrLimit int64 = 16 << 10

// maxStderrRecordBytes bounds one stderr line the relay parses. A
// longer line is skipped whole, so a satellite cannot make the host
// decode an arbitrarily large JSON value.
const maxStderrRecordBytes = 4 * 1024

// maxStderrExcerpt bounds the redacted stderr excerpt carried on a
// launch failure, on a rune boundary.
const maxStderrExcerpt = 512

// Figure types ride the cutovercontract seam so the worker reads the
// same definitions the adapter produces. They are numbers only: the
// host relays allowlisted int64 keys and never a satellite string, a
// raw line, or any other key.
type (
	// InputLimitFigures aliases the seam input-limit figures.
	InputLimitFigures = cutovercontract.InputLimitFigures
	// SeedFigures aliases the seam seed timing figures.
	SeedFigures = cutovercontract.SeedFigures
)

// StderrFigures carries the validated numeric figures parsed from
// the child stderr tail ring. A nil group means the child printed no
// complete record for it. AWS timings stream separately through the
// bounded scanner and join at the runner.
type StderrFigures struct {
	InputLimit *InputLimitFigures
	Seed       *SeedFigures
}

// stderrInputLimitRecord is the allowlist for the input-limit triple.
// encoding/json drops every key not named here, and a value that is
// not a JSON integer fitting int64 fails the whole line.
type stderrInputLimitRecord struct {
	InflatedBytes   *int64 `json:"inflated_bytes"`
	BudgetBytes     *int64 `json:"budget_bytes"`
	CompressedBytes *int64 `json:"compressed_bytes"`
}

// stderrSeedRecord is the allowlist for the seed triple.
type stderrSeedRecord struct {
	ReadMS  *int64 `json:"nvd_seed_read_ms"`
	Buckets *int64 `json:"nvd_seed_buckets"`
	Bytes   *int64 `json:"nvd_seed_bytes"`
}

// ringBuffer keeps the last limit bytes offered while counting every
// byte, so an oversize verdict can name the observed size. The tail is
// what diagnostics read: the last line usually names the failure.
type ringBuffer struct {
	limit     int64
	kept      []byte
	total     int64
	truncated bool
}

func newRingBuffer(limit int64) *ringBuffer {
	if limit <= 0 {
		limit = DefaultStderrLimit
	}
	return &ringBuffer{limit: limit}
}

func (b *ringBuffer) Write(payload []byte) (int, error) {
	b.total += int64(len(payload))
	// Bounded in place: the kept slice never grows past the limit, so
	// a chatty child cannot force a reallocation per write. A payload
	// at least as large as the limit replaces the tail outright;
	// otherwise the overflow drops off the front with a single copy.
	if keep := int(b.limit); keep <= 0 {
		b.kept = b.kept[:0]
	} else if len(payload) >= keep {
		b.kept = append(b.kept[:0], payload[len(payload)-keep:]...)
	} else {
		if overflow := len(b.kept) + len(payload) - keep; overflow > 0 {
			copy(b.kept, b.kept[overflow:])
			b.kept = b.kept[:len(b.kept)-overflow]
		}
		b.kept = append(b.kept, payload...)
	}
	b.truncated = b.total > int64(len(b.kept))
	return len(payload), nil
}

// Bytes returns the kept tail.
func (b *ringBuffer) Bytes() []byte { return b.kept }

// Len returns the kept byte count.
func (b *ringBuffer) Len() int { return len(b.kept) }

// Truncated reports whether input past the cap was discarded.
func (b *ringBuffer) Truncated() bool { return b.truncated }

// Total returns every byte offered, kept or discarded.
func (b *ringBuffer) Total() int64 { return b.total }

// parseStderrFigures extracts the allowlisted figures from child
// stderr: the last line (within the kept tail) that is one JSON object
// carrying a complete triple as non-negative integers. Non-JSON lines,
// over-long lines, and records with a missing, null, negative,
// fractional, overflowing, or string figure are skipped whole, never
// partially relayed.
func parseStderrFigures(stderr []byte) StderrFigures {
	var figures StderrFigures
	for len(stderr) > 0 {
		line := stderr
		if end := bytes.IndexByte(stderr, '\n'); end >= 0 {
			line, stderr = stderr[:end], stderr[end+1:]
		} else {
			stderr = nil
		}
		line = bytes.TrimRight(line, "\r")
		if len(line) == 0 || len(line) > maxStderrRecordBytes {
			continue
		}
		if figures.InputLimit == nil {
			figures.InputLimit = parseInputLimitLine(line)
		} else if bytes.Contains(line, []byte(`"inflated_bytes"`)) {
			if parsed := parseInputLimitLine(line); parsed != nil {
				figures.InputLimit = parsed
			}
		}
		if figures.Seed == nil {
			figures.Seed = parseSeedLine(line)
		} else if bytes.Contains(line, []byte(`"nvd_seed_read_ms"`)) {
			if parsed := parseSeedLine(line); parsed != nil {
				figures.Seed = parsed
			}
		}
	}
	return figures
}

// parseInputLimitLine decodes one allowlisted input-limit record, or
// nil when the line is not a complete valid triple.
func parseInputLimitLine(line []byte) *InputLimitFigures {
	if !bytes.Contains(line, []byte(`"inflated_bytes"`)) {
		return nil
	}
	var record stderrInputLimitRecord
	if err := json.Unmarshal(line, &record); err != nil {
		return nil
	}
	if record.InflatedBytes == nil || record.BudgetBytes == nil || record.CompressedBytes == nil {
		return nil
	}
	if *record.InflatedBytes < 0 || *record.BudgetBytes < 0 || *record.CompressedBytes < 0 {
		return nil
	}
	return &InputLimitFigures{
		InflatedBytes:   *record.InflatedBytes,
		BudgetBytes:     *record.BudgetBytes,
		CompressedBytes: *record.CompressedBytes,
	}
}

// parseSeedLine decodes one allowlisted seed record, or nil when the
// line is not a complete valid triple.
func parseSeedLine(line []byte) *SeedFigures {
	if !bytes.Contains(line, []byte(`"nvd_seed_read_ms"`)) {
		return nil
	}
	var record stderrSeedRecord
	if err := json.Unmarshal(line, &record); err != nil {
		return nil
	}
	if record.ReadMS == nil || record.Buckets == nil || record.Bytes == nil {
		return nil
	}
	if *record.ReadMS < 0 || *record.Buckets < 0 || *record.Bytes < 0 {
		return nil
	}
	return &SeedFigures{
		ReadMS:  *record.ReadMS,
		Buckets: *record.Buckets,
		Bytes:   *record.Bytes,
	}
}

// stderrExcerpt renders the bounded redacted diagnostics for a failed
// run: byte counts, the truncation flag, the last non-empty redacted
// line, and any validated figures. Raw child output reaches the message
// only through the redactor and the excerpt bound; figures are numbers
// only and need no redaction.
func stderrExcerpt(kept []byte, truncated bool, total int64, figures StderrFigures) string {
	excerpt := lastStderrLine(kept)
	return fmt.Sprintf("stderr_bytes=%d truncated=%v excerpt=%q figures={%s}",
		total, truncated, excerpt, formatStderrFigures(figures))
}

// lastStderrLine returns the last non-empty stderr line, redacted and
// bounded. Empty output reads as an explicit marker, never as raw
// bytes.
func lastStderrLine(kept []byte) string {
	trimmed := bytes.TrimRight(kept, "\r\n")
	if len(trimmed) == 0 {
		return "(empty)"
	}
	line := trimmed
	if end := bytes.LastIndexByte(trimmed, '\n'); end >= 0 {
		line = trimmed[end+1:]
	}
	line = bytes.TrimRight(line, "\r")
	// Redact before truncating: the front of an over-long line may
	// carry the secret anchor (api_key=...) while its value tail
	// survives the record bound, so truncating first would strip the
	// anchor and leak the unanchored tail into the excerpt. Redacting
	// the whole line first keeps every value masked no matter which
	// end the bound keeps.
	redacted := redactSecrets(string(line))
	if len(redacted) > maxStderrRecordBytes {
		redacted = redacted[len(redacted)-maxStderrRecordBytes:]
	}
	if len(redacted) <= maxStderrExcerpt {
		return redacted
	}
	cut := maxStderrExcerpt
	for cut > 0 && redacted[cut]&0xC0 == 0x80 {
		cut--
	}
	return redacted[:cut] + "…"
}

// formatStderrFigures renders the validated figures as numbers only.
// Absent groups render as none so the shape stays fixed.
func formatStderrFigures(figures StderrFigures) string {
	var parts []string
	if figures.InputLimit != nil {
		parts = append(parts, fmt.Sprintf("inflated_bytes=%d budget_bytes=%d compressed_bytes=%d",
			figures.InputLimit.InflatedBytes, figures.InputLimit.BudgetBytes, figures.InputLimit.CompressedBytes))
	}
	if figures.Seed != nil {
		parts = append(parts, fmt.Sprintf("nvd_seed_read_ms=%d nvd_seed_buckets=%d nvd_seed_bytes=%d",
			figures.Seed.ReadMS, figures.Seed.Buckets, figures.Seed.Bytes))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " ")
}
