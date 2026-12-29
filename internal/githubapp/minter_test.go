// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package githubapp

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

func generateTestRSAKeys(t *testing.T) (*rsa.PrivateKey, string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	pkcs1 := string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))
	pkcs8DER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal pkcs8: %v", err)
	}
	pkcs8 := string(pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: pkcs8DER,
	}))
	return key, pkcs1, pkcs8
}

func TestFromEnvUnsetReturnsNil(t *testing.T) {
	m, err := FromEnv(func(string) string { return "" })
	if err != nil || m != nil {
		t.Fatalf("FromEnv(empty) = %v, %v; want nil, nil", m, err)
	}
}

func TestFromEnvPartialOrMalformedFailsClosedWithoutLeakingValues(t *testing.T) {
	_, pkcs1, _ := generateTestRSAKeys(t)
	secretKey := "SUPER-SECRET-PEM-MARKER-999"
	secretMap := `{"secret-scope-xyz": 999999}`

	cases := []struct {
		name    string
		env     map[string]string
		wantVar string
		noLeak  string
	}{
		{
			name:    "missing key and installations",
			env:     map[string]string{EnvAppID: "12345"},
			wantVar: EnvPrivateKey,
			noLeak:  "12345",
		},
		{
			name:    "missing app id",
			env:     map[string]string{EnvPrivateKey: pkcs1, EnvInstallations: `{"s1":1}`},
			wantVar: EnvAppID,
			noLeak:  "BEGIN RSA",
		},
		{
			name:    "bad app id whitespace",
			env:     map[string]string{EnvAppID: "bad id", EnvPrivateKey: pkcs1, EnvInstallations: `{"s1":1}`},
			wantVar: EnvAppID,
			noLeak:  "bad id",
		},
		{
			name:    "bad app id non-numeric",
			env:     map[string]string{EnvAppID: "abc", EnvPrivateKey: pkcs1, EnvInstallations: `{"s1":1}`},
			wantVar: EnvAppID,
			noLeak:  "abc",
		},
		{
			name:    "bad app id too long",
			env:     map[string]string{EnvAppID: "12345678901234567890", EnvPrivateKey: pkcs1, EnvInstallations: `{"s1":1}`},
			wantVar: EnvAppID,
			noLeak:  "12345678901234567890",
		},
		{
			name:    "malformed pem",
			env:     map[string]string{EnvAppID: "123", EnvPrivateKey: secretKey, EnvInstallations: `{"s1":1}`},
			wantVar: EnvPrivateKey,
			noLeak:  secretKey,
		},
		{
			name:    "bad json",
			env:     map[string]string{EnvAppID: "123", EnvPrivateKey: pkcs1, EnvInstallations: `{bad` + secretMap},
			wantVar: EnvInstallations,
			noLeak:  "secret-scope-xyz",
		},
		{
			name:    "empty object",
			env:     map[string]string{EnvAppID: "123", EnvPrivateKey: pkcs1, EnvInstallations: `{}`},
			wantVar: EnvInstallations,
			noLeak:  "999999",
		},
		{
			name:    "string installation id rejected",
			env:     map[string]string{EnvAppID: "123", EnvPrivateKey: pkcs1, EnvInstallations: `{"secret-scope-xyz":"42"}`},
			wantVar: EnvInstallations,
			noLeak:  "secret-scope-xyz",
		},
		{
			name:    "zero installation id rejected",
			env:     map[string]string{EnvAppID: "123", EnvPrivateKey: pkcs1, EnvInstallations: `{"secret-scope-xyz":0}`},
			wantVar: EnvInstallations,
			noLeak:  "secret-scope-xyz",
		},
		{
			name:    "negative installation id rejected",
			env:     map[string]string{EnvAppID: "123", EnvPrivateKey: pkcs1, EnvInstallations: `{"secret-scope-xyz":-5}`},
			wantVar: EnvInstallations,
			noLeak:  "secret-scope-xyz",
		},
		{
			name:    "duplicate normalized owner key rejected",
			env:     map[string]string{EnvAppID: "123", EnvPrivateKey: pkcs1, EnvInstallations: `{"github-owner:github.com/Eshu":1,"github-owner:github.com/eshu":2}`},
			wantVar: EnvInstallations,
			noLeak:  "Eshu",
		},
		{
			name:    "trailing json rejected",
			env:     map[string]string{EnvAppID: "123", EnvPrivateKey: pkcs1, EnvInstallations: `{"s1":1} {}`},
			wantVar: EnvInstallations,
			noLeak:  "s1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := FromEnv(func(k string) string { return tc.env[k] })
			if err == nil || m != nil {
				t.Fatalf("FromEnv = %v, %v; want nil, error", m, err)
			}
			if !strings.Contains(err.Error(), tc.wantVar) {
				t.Errorf("error %q does not name %s", err.Error(), tc.wantVar)
			}
			if tc.noLeak != "" && strings.Contains(err.Error(), tc.noLeak) {
				t.Errorf("error %q leaked value %q", err.Error(), tc.noLeak)
			}
		})
	}
}

func TestFromEnvRejectsNonRSAKey(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatalf("marshal pkcs8: %v", err)
	}
	ecPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	_, err = FromEnv(func(k string) string {
		return map[string]string{
			EnvAppID:         "123",
			EnvPrivateKey:    ecPEM,
			EnvInstallations: `{"s1":1}`,
		}[k]
	})
	if err == nil || !strings.Contains(err.Error(), EnvPrivateKey) {
		t.Fatalf("non-RSA err = %v, want %s", err, EnvPrivateKey)
	}
}

func TestMintTokenRS256VerificationCachingAndRefresh(t *testing.T) {
	key, pkcs1, pkcs8 := generateTestRSAKeys(t)
	singleLinePKCS1 := strings.ReplaceAll(strings.TrimSpace(pkcs1), "\n", "")

	for _, tc := range []struct {
		name string
		pem  string
	}{
		{"pkcs1 multiline", pkcs1},
		{"pkcs8 multiline", pkcs8},
		{"pkcs1 single line", singleLinePKCS1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
			var nowMu sync.Mutex
			clock := func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return now
			}
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := hits.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/app/installations/77/access_tokens" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				auth := r.Header.Get("Authorization")
				jwtStr, ok := strings.CutPrefix(auth, "Bearer ")
				if !ok {
					t.Errorf("missing Bearer header: %q", auth)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				parts := strings.Split(jwtStr, ".")
				if len(parts) != 3 {
					t.Errorf("jwt parts = %d, want 3", len(parts))
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				sig, err := base64.RawURLEncoding.DecodeString(parts[2])
				if err != nil {
					t.Errorf("decode sig: %v", err)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
				if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
					t.Errorf("RS256 signature verify failed: %v", err)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				payloadRaw, _ := base64.RawURLEncoding.DecodeString(parts[1])
				var claims struct {
					Iss string `json:"iss"`
					Iat int64  `json:"iat"`
					Exp int64  `json:"exp"`
				}
				if err := json.Unmarshal(payloadRaw, &claims); err != nil || claims.Iss != "9001" {
					t.Errorf("bad JWT claims: %+v err=%v", claims, err)
				}
				exp := clock().Add(time.Hour).Format(time.RFC3339)
				_, _ = io.WriteString(w, `{"token":"ghs_tok_`+string(rune('0'+n))+`","expires_at":"`+exp+`"}`)
			}))
			defer srv.Close()

			m, err := FromEnvWithConfig(func(k string) string {
				return map[string]string{
					EnvAppID:         "9001",
					EnvPrivateKey:    tc.pem,
					EnvInstallations: `{"scope-a":77,"github-owner:GitHub.com/Eshu-HQ":77}`,
				}[k]
			}, srv.URL, nil, clock)
			if err != nil {
				t.Fatalf("FromEnvWithConfig: %v", err)
			}

			tok1, err := m.MintToken(context.Background(), "scope-a", "")
			if err != nil || tok1 != "ghs_tok_1" {
				t.Fatalf("first mint = %q, %v", tok1, err)
			}
			// Cached across concurrent calls and owner-key alias to same installation.
			var wg sync.WaitGroup
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					tok, mintErr := m.MintToken(context.Background(), "derived-scope", "github-owner:github.com/eshu-hq")
					if mintErr != nil || tok != "ghs_tok_1" {
						t.Errorf("cached mint = %q, %v", tok, mintErr)
					}
				}()
			}
			wg.Wait()
			if hits.Load() != 1 {
				t.Fatalf("hits = %d, want 1 (cached)", hits.Load())
			}

			// Advance within 5m of expiry -> refreshes.
			nowMu.Lock()
			now = now.Add(56 * time.Minute)
			nowMu.Unlock()
			tok2, err := m.MintToken(context.Background(), "scope-a", "")
			if err != nil || tok2 != "ghs_tok_2" {
				t.Fatalf("refreshed mint = %q, %v", tok2, err)
			}
			if hits.Load() != 2 {
				t.Fatalf("hits = %d, want 2 after refresh window", hits.Load())
			}
		})
	}
}

func TestMintTokenUnmappedScopeZeroHTTPAndTerminalAuthDenied(t *testing.T) {
	_, pkcs1, _ := generateTestRSAKeys(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	m, err := NewMinter(Config{
		AppID:         "100",
		PrivateKeyPEM: pkcs1,
		Installations: map[string]int64{"scope-known": 55},
		APIBaseURL:    srv.URL,
	})
	if err != nil {
		t.Fatalf("NewMinter: %v", err)
	}
	_, err = m.MintToken(context.Background(), "scope-unmapped", "")
	if !errors.Is(err, cutovercontract.ErrAuthDenied) {
		t.Fatalf("unmapped err = %v, want ErrAuthDenied", err)
	}
	var denied *AuthDeniedError
	if !errors.As(err, &denied) || denied.FailureClass() != "auth_denied" {
		t.Fatalf("err = %v, want AuthDeniedError(auth_denied)", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("hits = %d, want 0 (zero mint on unmapped scope)", hits.Load())
	}
}

func TestMintTokenErrorClassification(t *testing.T) {
	_, pkcs1, _ := generateTestRSAKeys(t)
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name         string
		status       int
		headers      map[string]string
		body         string
		wantTerminal bool
		wantClass    string
		wantRetryMin time.Duration
	}{
		{"401 denied", http.StatusUnauthorized, nil, `{}`, true, "auth_denied", 0},
		{"403 denied", http.StatusForbidden, nil, `{}`, true, "auth_denied", 0},
		{"404 denied", http.StatusNotFound, nil, `{}`, true, "auth_denied", 0},
		{"429 rate limited", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, `{}`, false, "rate_limited", 30 * time.Second},
		{"403 rate limit reset", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1793966445"}, `{}`, false, "rate_limited", 45 * time.Second},
		{"502 server error", http.StatusBadGateway, nil, `{}`, false, "server_error", 0},
		{"200 empty token", http.StatusOK, nil, `{"token":""}`, true, "auth_denied", 0},
		{"200 bad json", http.StatusOK, nil, `{bad`, true, "auth_denied", 0},
		{"200 oversized", http.StatusOK, nil, strings.Repeat("a", maxTokenResponseBytes+10), true, "auth_denied", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			m, err := NewMinter(Config{
				AppID:         "100",
				PrivateKeyPEM: pkcs1,
				Installations: map[string]int64{"s1": 10},
				APIBaseURL:    srv.URL,
				Clock:         func() time.Time { return now },
			})
			if err != nil {
				t.Fatalf("NewMinter: %v", err)
			}
			_, err = m.MintToken(context.Background(), "s1", "")
			if err == nil {
				t.Fatalf("%s: got nil error", tc.name)
			}
			if tc.wantTerminal {
				if !errors.Is(err, cutovercontract.ErrAuthDenied) {
					t.Fatalf("%s: err = %v, want ErrAuthDenied", tc.name, err)
				}
				return
			}
			var retryErr *RetryableError
			if !errors.As(err, &retryErr) || !retryErr.Retryable() {
				t.Fatalf("%s: err = %v, want RetryableError", tc.name, err)
			}
			if retryErr.FailureClass() != tc.wantClass {
				t.Errorf("class = %q, want %q", retryErr.FailureClass(), tc.wantClass)
			}
			if tc.wantRetryMin > 0 && retryErr.RetryAfterDelay() < tc.wantRetryMin {
				t.Errorf("retryAfter = %v, want >= %v", retryErr.RetryAfterDelay(), tc.wantRetryMin)
			}
		})
	}
}

func TestMintTokenTransportAndCanceledErrors(t *testing.T) {
	_, pkcs1, _ := generateTestRSAKeys(t)
	closed := httptest.NewServer(http.NewServeMux())
	closed.Close()
	m, err := NewMinter(Config{
		AppID:         "100",
		PrivateKeyPEM: pkcs1,
		Installations: map[string]int64{"s1": 10},
		APIBaseURL:    closed.URL,
	})
	if err != nil {
		t.Fatalf("NewMinter: %v", err)
	}
	_, err = m.MintToken(context.Background(), "s1", "")
	var retryErr *RetryableError
	if !errors.As(err, &retryErr) || retryErr.FailureClass() != "transport" {
		t.Fatalf("transport err = %v, want RetryableError(transport)", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.MintToken(ctx, "s1", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}

func TestScrubEnvVars(t *testing.T) {
	got := ScrubEnvVars()
	want := []string{EnvAppID, EnvPrivateKey, EnvInstallations}
	if len(got) != len(want) {
		t.Fatalf("ScrubEnvVars = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ScrubEnvVars[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestNewMinterValidationAndErrorHelpers(t *testing.T) {
	_, pkcs1, _ := generateTestRSAKeys(t)
	badConfigs := []Config{
		{AppID: "", PrivateKeyPEM: pkcs1, Installations: map[string]int64{"s": 1}},
		{AppID: "123", PrivateKeyPEM: "bad", Installations: map[string]int64{"s": 1}},
		{AppID: "123", PrivateKeyPEM: pkcs1, Installations: nil},
		{AppID: "123", PrivateKeyPEM: pkcs1, Installations: map[string]int64{"": 1}},
		{AppID: "123", PrivateKeyPEM: pkcs1, Installations: map[string]int64{"s": 0}},
		{AppID: "123", PrivateKeyPEM: pkcs1, Installations: map[string]int64{"github-owner:github.com/A": 1, "github-owner:github.com/a": 2}},
		{AppID: "123", PrivateKeyPEM: pkcs1, Installations: map[string]int64{"s": 1}, APIBaseURL: "ftp://bad"},
	}
	for i, cfg := range badConfigs {
		if _, err := NewMinter(cfg); err == nil {
			t.Errorf("badConfig[%d] = nil error, want refusal", i)
		}
	}

	// Verify error helper defaults and Retry-After HTTP-date parsing.
	if got := (&AuthDeniedError{}).Error(); !strings.Contains(got, "denied") {
		t.Errorf("AuthDeniedError default = %q", got)
	}
	if got := (&AuthDeniedError{StatusCode: 401}); got.FailureStatusCode() != 401 || !strings.Contains(got.Error(), "401") {
		t.Errorf("AuthDeniedError 401 = %q/%d", got.Error(), got.FailureStatusCode())
	}
	if got := (&RetryableError{StatusCode: 503}); got.FailureClass() != "retryable" || got.FailureStatusCode() != 503 || !strings.Contains(got.Error(), "retryable") {
		t.Errorf("RetryableError defaults = %q/%q/%d", got.Error(), got.FailureClass(), got.FailureStatusCode())
	}
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	hdr := http.Header{}
	hdr.Set("Retry-After", now.Add(2*time.Minute).Format(http.TimeFormat))
	if d := parseRetryAfter(hdr, now); d != 2*time.Minute {
		t.Errorf("parseRetryAfter(HTTP-date) = %v, want 2m", d)
	}
	hdr.Set("Retry-After", "999999")
	if d := parseRetryAfter(hdr, now); d != maxRetryAfterDelay {
		t.Errorf("parseRetryAfter(clamp) = %v, want %v", d, maxRetryAfterDelay)
	}
}
