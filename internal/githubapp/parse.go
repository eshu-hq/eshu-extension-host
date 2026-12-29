// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package githubapp

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

// ScrubEnvVars returns the GitHub App credential environment variable names
// that must unconditionally be scrubbed from collector child environments.
func ScrubEnvVars() []string {
	return []string{EnvAppID, EnvPrivateKey, EnvInstallations}
}

// AuthDeniedError reports a terminal authentication or installation mapping
// failure (unmapped scope, 401, non-rate-limited 403, 404, or malformed
// exchange payload). It wraps cutovercontract.ErrAuthDenied so the worker
// fails the claim terminal under auth_denied without retrying.
type AuthDeniedError struct {
	StatusCode int
	Message    string
}

// Error returns a bounded operator message carrying no secrets.
func (e *AuthDeniedError) Error() string {
	if strings.TrimSpace(e.Message) != "" {
		return "githubapp: " + e.Message
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("githubapp: installation token exchange denied (status %d)", e.StatusCode)
	}
	return "githubapp: installation token exchange denied"
}

// Unwrap exposes cutovercontract.ErrAuthDenied for errors.Is checks.
func (e *AuthDeniedError) Unwrap() error { return cutovercontract.ErrAuthDenied }

// FailureClass reports the bounded claim failure class for structural worker extraction.
func (e *AuthDeniedError) FailureClass() string { return "auth_denied" }

// FailureStatusCode reports the upstream HTTP status for structural worker extraction.
func (e *AuthDeniedError) FailureStatusCode() int { return e.StatusCode }

// RetryableError reports a transient installation token exchange fault (5xx,
// 429/rate-limit, or transport error) that the worker may retry with backoff.
type RetryableError struct {
	Class      string
	StatusCode int
	RetryAfter time.Duration
	Message    string
}

// Error returns a bounded operator message carrying no secrets.
func (e *RetryableError) Error() string {
	if strings.TrimSpace(e.Message) != "" {
		return "githubapp: " + e.Message
	}
	return "githubapp: installation token exchange retryable failure"
}

// FailureClass reports the bounded claim failure class.
func (e *RetryableError) FailureClass() string {
	if strings.TrimSpace(e.Class) != "" {
		return e.Class
	}
	return "retryable"
}

// FailureStatusCode reports the upstream HTTP status.
func (e *RetryableError) FailureStatusCode() int { return e.StatusCode }

// RetryAfterDelay reports any server-supplied retry delay.
func (e *RetryableError) RetryAfterDelay() time.Duration { return e.RetryAfter }

// Retryable marks this fault as retryable for structural worker extraction.
func (e *RetryableError) Retryable() bool { return true }

func rateLimitFromHeaders(headers http.Header, now time.Time) (time.Duration, bool) {
	if strings.TrimSpace(headers.Get("Retry-After")) == "" && strings.TrimSpace(headers.Get("X-RateLimit-Remaining")) != "0" {
		return 0, false
	}
	return parseRetryAfter(headers, now), true
}

func parseRetryAfter(headers http.Header, now time.Time) time.Duration {
	if raw := strings.TrimSpace(headers.Get("Retry-After")); raw != "" {
		if secs, err := strconv.ParseInt(raw, 10, 64); err == nil && secs > 0 {
			maxSecs := int64(maxRetryAfterDelay / time.Second)
			if secs > maxSecs {
				secs = maxSecs
			}
			return time.Duration(secs) * time.Second
		}
		if at, err := http.ParseTime(raw); err == nil {
			if delta := at.Sub(now); delta > 0 {
				return min(delta, maxRetryAfterDelay)
			}
		}
	}
	if strings.TrimSpace(headers.Get("X-RateLimit-Remaining")) == "0" {
		if reset, err := strconv.ParseInt(strings.TrimSpace(headers.Get("X-RateLimit-Reset")), 10, 64); err == nil {
			if delta := time.Unix(reset, 0).Sub(now); delta > 0 {
				return min(delta, maxRetryAfterDelay)
			}
		}
	}
	return 0
}

func validAppID(id string) bool {
	if len(id) == 0 || len(id) > 19 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeInstallationKey(key string) string {
	trimmed := strings.TrimSpace(key)
	if strings.HasPrefix(strings.ToLower(trimmed), InstallationOwnerKeyPrefix) {
		return strings.ToLower(trimmed)
	}
	return trimmed
}

func parseInstallationsJSON(raw string) (map[string]int64, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	var entries map[string]json.RawMessage
	if err := dec.Decode(&entries); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	if len(entries) == 0 {
		return nil, errors.New("empty installations map")
	}
	out := make(map[string]int64, len(entries))
	for rawKey, rawVal := range entries {
		scopeKey := normalizeInstallationKey(rawKey)
		if scopeKey == "" {
			return nil, errors.New("blank scope key")
		}
		valStr := string(bytes.TrimSpace(rawVal))
		if valStr == "" || strings.HasPrefix(valStr, `"`) {
			return nil, errors.New("installation id must be a positive integer")
		}
		id, err := strconv.ParseInt(valStr, 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("installation id must be a positive integer")
		}
		if _, dup := out[scopeKey]; dup {
			return nil, errors.New("duplicate normalized scope key")
		}
		out[scopeKey] = id
	}
	return out, nil
}

func parseRSAPrivateKey(raw string) (*rsa.PrivateKey, error) {
	normalized := normalizePrivateKeyPEM(raw)
	block, _ := pem.Decode([]byte(normalized))
	if block == nil {
		return nil, errors.New("invalid pem")
	}
	if pkcs1, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return pkcs1, nil
	}
	pkcs8, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid rsa private key")
	}
	rsaKey, ok := pkcs8.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not RSA")
	}
	return rsaKey, nil
}

func normalizePrivateKeyPEM(raw string) string {
	stripped := strings.TrimSpace(raw)
	if strings.Contains(stripped, "\n") || !strings.HasPrefix(stripped, "-----BEGIN ") {
		return stripped
	}
	for _, label := range []string{"RSA PRIVATE KEY", "PRIVATE KEY"} {
		begin := "-----BEGIN " + label + "-----"
		end := "-----END " + label + "-----"
		if strings.HasPrefix(stripped, begin) && strings.HasSuffix(stripped, end) {
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(stripped, begin), end))
			lines := make([]string, 0, len(inner)/64+1)
			for len(inner) > 64 {
				lines = append(lines, inner[:64])
				inner = inner[64:]
			}
			if inner != "" {
				lines = append(lines, inner)
			}
			return begin + "\n" + strings.Join(lines, "\n") + "\n" + end + "\n"
		}
	}
	return stripped
}
