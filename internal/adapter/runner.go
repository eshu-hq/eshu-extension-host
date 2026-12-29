// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// defaultStdoutLimit caps one adapter stdout read. It matches the seam
// contract (cutovercontract.DefaultStdoutLimit, the in-tree 4 MiB default);
// a non-positive StdoutLimit selects it.
const defaultStdoutLimit int64 = 4 << 20

// errTruncatedText marks adapter output past the byte limit. The message
// carries byte counts and the remediation knob only; no payload bytes ever
// reach it. The worker-loop lane maps this text to the seam's fail-closed
// truncation verdict (cutovercontract.ErrTruncated).
const errTruncatedText = "cutovercontract: adapter output truncated"

// ProcessRunner launches a collector child with JSON stdin/stdout.
type ProcessRunner struct {
	// Path is the child binary (a digest-pinned artifact in production).
	Path string
	// Args are the fixed child arguments.
	Args []string
	// StdoutLimit caps stdout bytes kept per call; <= 0 selects the
	// contract default.
	StdoutLimit int64
	// StderrLimit caps stderr bytes kept for diagnostics per call;
	// <= 0 selects DefaultStderrLimit. The capture is a bounded tail
	// ring, so a chatty child cannot grow host memory without bound.
	StderrLimit int64
	// ScrubEnv names inherited environment variables to withhold from
	// the collector child process (for example host GitHub App private
	// key credentials). Names match exactly; blank entries are ignored.
	ScrubEnv []string
}

// RunCollector writes contractJSON to the child stdin, reads bounded
// stdout, strict-decodes exactly one JSON value, and returns the raw
// result bytes. Output past the limit fails closed with a truncation
// error; trailing data after the first JSON value is rejected; every
// returned error is scrubbed of secret-looking values. Child stderr is
// captured in a bounded tail ring and relayed on failure as structured
// redacted diagnostics (byte counts, the last redacted line, validated
// numeric figures) instead of being discarded silently. Cancelling ctx
// kills the child and returns ctx.Err().
func (r ProcessRunner) RunCollector(ctx context.Context, contractJSON []byte) ([]byte, error) {
	if strings.TrimSpace(r.Path) == "" {
		return nil, errors.New(redactSecrets("adapter command is required"))
	}
	// #nosec G204 -- r.Path and r.Args come from deploy-time operator config
	// (ESHU_EXTENSIONHOST_COLLECTOR_PATH), never from claim payloads or
	// network input; per-claim data is passed strictly on stdin with no
	// shell interpolation.
	cmd := exec.CommandContext(ctx, r.Path, r.Args...)
	if len(r.ScrubEnv) > 0 {
		cmd.Env = scrubbedEnviron(os.Environ(), r.ScrubEnv)
	}
	cmd.Stdin = bytes.NewReader(contractJSON)
	stderr := newRingBuffer(r.effectiveStderrLimit())
	cmd.Stderr = stderr
	stdout := newLimitedBuffer(r.effectiveLimit())
	cmd.Stdout = stdout

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New(redactSecrets(fmt.Sprintf("adapter process failed: %v (%s)",
			err, stderrExcerpt(stderr.Bytes(), stderr.Truncated(), stderr.Total(), parseStderrFigures(stderr.Bytes())))))
	}
	if stdout.truncated {
		return nil, fmt.Errorf(
			"adapter stdout limit exceeded: observed_bytes=%d limit_bytes=%d: raise StdoutLimit or narrow the claim scope: %s",
			stdout.total,
			stdout.limit,
			errTruncatedText,
		)
	}
	return strictDecode(stdout.buf.Bytes())
}

// effectiveLimit resolves the stdout cap for one call.
func (r ProcessRunner) effectiveLimit() int64 {
	if r.StdoutLimit <= 0 {
		return defaultStdoutLimit
	}
	return r.StdoutLimit
}

// effectiveStderrLimit resolves the stderr capture cap for one call.
func (r ProcessRunner) effectiveStderrLimit() int64 {
	if r.StderrLimit <= 0 {
		return DefaultStderrLimit
	}
	return r.StderrLimit
}

// scrubbedEnviron returns environ with every exactly named variable removed.
// Prefix lookalikes are preserved; blank entries in scrub are ignored.
func scrubbedEnviron(environ, scrub []string) []string {
	drop := make(map[string]struct{}, len(scrub))
	for _, name := range scrub {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			drop[trimmed] = struct{}{}
		}
	}
	if len(drop) == 0 {
		return environ
	}
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		if name, _, _ := strings.Cut(entry, "="); name != "" {
			if _, remove := drop[name]; remove {
				continue
			}
		}
		kept = append(kept, entry)
	}
	return kept
}

// strictDecode validates exactly one JSON value and returns the raw bytes.
// A second value — trailing data after the first — fails closed.
func strictDecode(raw []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, errors.New(redactSecrets(fmt.Sprintf("decode adapter result: %v", err)))
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New(redactSecrets("decode adapter result: trailing JSON value"))
	}
	return raw, nil
}

// secretKeyPattern matches key=value and "key": value shapes. Whether
// the key is secret-bearing is decided in code (secretKey), because Go
// regexp has no lookahead to keep words like "author" unmasked.
var secretKeyPattern = regexp.MustCompile(`(?i)([\w.\-]+)(["']?\s*[:=]\s*["']?)([^\s"'\,}\]]+)`)

// secretKeyTerms are the exact key segments treated as secret-bearing,
// case-insensitive. Segments split on '.', '_', and '-'.
var secretKeyTerms = map[string]bool{
	"token": true, "key": true, "secret": true, "password": true,
	"passwd": true, "pwd": true, "auth": true, "credential": true,
	"bearer": true,
}

// secretBearerPattern masks standalone bearer credentials with no
// key anchor (e.g. "Authorization: Bearer <tok>").
var secretBearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9\-._~+/=]+`)

// secretKey reports whether a key reads as secret-bearing: any of its
// separator-split segments must equal a known term exactly, so "author"
// and "monkey" pass through while "api_key" and "auth" do not.
func secretKey(key string) bool {
	for _, segment := range strings.FieldsFunc(strings.ToLower(key), func(r rune) bool {
		return r == '.' || r == '_' || r == '-'
	}) {
		if secretKeyTerms[segment] {
			return true
		}
	}
	return false
}

// redactSecrets masks secret-looking values in an error string. Matching
// is key-anchored and case-insensitive, plus standalone bearer
// credentials; anything without a secret-bearing key passes through
// unchanged.
func redactSecrets(message string) string {
	masked := secretKeyPattern.ReplaceAllStringFunc(message, func(match string) string {
		parts := secretKeyPattern.FindStringSubmatch(match)
		if len(parts) != 4 || !secretKey(parts[1]) {
			return match
		}
		return parts[1] + parts[2] + "[redacted]"
	})
	return secretBearerPattern.ReplaceAllString(masked, `Bearer [redacted]`)
}

// limitedBuffer keeps at most limit bytes while counting every byte
// offered, so an oversize verdict can name the observed size.
type limitedBuffer struct {
	limit     int64
	buf       bytes.Buffer
	total     int64
	truncated bool
}

func newLimitedBuffer(limit int64) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(payload []byte) (int, error) {
	b.total += int64(len(payload))
	remaining := b.limit - int64(b.buf.Len())
	if remaining <= 0 {
		b.truncated = true
		return len(payload), nil
	}
	if int64(len(payload)) > remaining {
		b.truncated = true
		_, _ = b.buf.Write(payload[:remaining])
		return len(payload), nil
	}
	_, _ = b.buf.Write(payload)
	return len(payload), nil
}
