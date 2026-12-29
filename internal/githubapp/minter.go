// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package githubapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Environment variables configuring the host-side GitHub App token minter.
// All three are opt-in all-or-nothing: unset across all three disables the
// minter, while partial or malformed configuration fails startup closed
// naming only the offending variable.
const (
	EnvAppID         = "ESHU_GITHUB_APP_ID"
	EnvPrivateKey    = "ESHU_GITHUB_APP_PRIVATE_KEY"
	EnvInstallations = "ESHU_GITHUB_APP_INSTALLATIONS"
)

// DefaultAPIBaseURL is the default GitHub REST API origin for installation
// token exchanges.
const DefaultAPIBaseURL = "https://api.github.com"

// InstallationOwnerKeyPrefix marks an installation-map key that selects an
// installation by repository host and owner ("github-owner:<host>/<owner>")
// for derived scopes whose ids cannot be enumerated ahead of time.
const InstallationOwnerKeyPrefix = "github-owner:"

const (
	jwtClockSkew          = 60 * time.Second
	jwtLifetime           = 9 * time.Minute
	tokenRefreshLeadTime  = 5 * time.Minute
	maxTokenResponseBytes = 64 << 10
	maxRetryAfterDelay    = time.Hour
	defaultHTTPTimeout    = 15 * time.Second
)

// Config constructs a Minter directly. AppID, PrivateKeyPEM, and
// Installations are required; APIBaseURL, HTTPClient, and Clock have safe
// defaults.
type Config struct {
	AppID         string
	PrivateKeyPEM string
	Installations map[string]int64
	APIBaseURL    string
	HTTPClient    *http.Client
	Clock         func() time.Time
}

type cachedToken struct {
	token     string
	expiresAt time.Time
}

// Minter signs RS256 GitHub App JWTs using Go stdlib crypto, exchanges them
// for installation access tokens, and caches minted tokens safely across
// concurrent callers until 5 minutes before expiry.
type Minter struct {
	appID         string
	key           *rsa.PrivateKey
	installations map[string]int64
	apiBaseURL    string
	httpClient    *http.Client
	clock         func() time.Time

	mu    sync.Mutex
	cache map[int64]cachedToken
}

// FromEnv constructs a Minter from ESHU_GITHUB_APP_ID,
// ESHU_GITHUB_APP_PRIVATE_KEY, and ESHU_GITHUB_APP_INSTALLATIONS.
// All three unset returns (nil, nil). Partial configuration or malformed
// PEM/JSON fails closed naming only the offending environment variable.
func FromEnv(getenv func(string) string) (*Minter, error) {
	return FromEnvWithConfig(getenv, "", nil, nil)
}

// FromEnvWithConfig is FromEnv with optional test seams for APIBaseURL,
// HTTPClient, and Clock.
func FromEnvWithConfig(getenv func(string) string, apiBaseURL string, client *http.Client, clock func() time.Time) (*Minter, error) {
	appID := strings.TrimSpace(getenv(EnvAppID))
	rawKey := strings.TrimSpace(getenv(EnvPrivateKey))
	rawInstallations := strings.TrimSpace(getenv(EnvInstallations))
	if appID == "" && rawKey == "" && rawInstallations == "" {
		return nil, nil
	}
	var missing []string
	if appID == "" {
		missing = append(missing, EnvAppID)
	}
	if rawKey == "" {
		missing = append(missing, EnvPrivateKey)
	}
	if rawInstallations == "" {
		missing = append(missing, EnvInstallations)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("githubapp: partial configuration missing %s", strings.Join(missing, ", "))
	}
	if !validAppID(appID) {
		return nil, fmt.Errorf("%s must not contain whitespace or control characters", EnvAppID)
	}
	key, err := parseRSAPrivateKey(rawKey)
	if err != nil {
		return nil, fmt.Errorf("%s is not a valid RSA PKCS#1 or PKCS#8 PEM private key", EnvPrivateKey)
	}
	installations, err := parseInstallationsJSON(rawInstallations)
	if err != nil {
		return nil, fmt.Errorf("%s must be a non-empty JSON object mapping scopes to positive integer installation ids", EnvInstallations)
	}
	return buildMinter(appID, key, installations, apiBaseURL, client, clock)
}

// NewMinter constructs a Minter from an explicit Config.
func NewMinter(cfg Config) (*Minter, error) {
	appID := strings.TrimSpace(cfg.AppID)
	if appID == "" || !validAppID(appID) {
		return nil, fmt.Errorf("%s is required and must not contain whitespace or control characters", EnvAppID)
	}
	key, err := parseRSAPrivateKey(cfg.PrivateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("%s is not a valid RSA PKCS#1 or PKCS#8 PEM private key", EnvPrivateKey)
	}
	if len(cfg.Installations) == 0 {
		return nil, fmt.Errorf("%s requires at least one scope installation mapping", EnvInstallations)
	}
	normalized := make(map[string]int64, len(cfg.Installations))
	for rawKey, id := range cfg.Installations {
		scopeKey := normalizeInstallationKey(rawKey)
		if scopeKey == "" || id <= 0 {
			return nil, fmt.Errorf("%s requires non-blank keys and positive integer installation ids", EnvInstallations)
		}
		if _, dup := normalized[scopeKey]; dup {
			return nil, fmt.Errorf("%s contains duplicate installation key after normalization", EnvInstallations)
		}
		normalized[scopeKey] = id
	}
	return buildMinter(appID, key, normalized, cfg.APIBaseURL, cfg.HTTPClient, cfg.Clock)
}

func buildMinter(
	appID string,
	key *rsa.PrivateKey,
	installations map[string]int64,
	apiBaseURL string,
	client *http.Client,
	clock func() time.Time,
) (*Minter, error) {
	base := strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if base == "" {
		base = DefaultAPIBaseURL
	}
	parsed, err := url.ParseRequestURI(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return nil, errors.New("githubapp: API base URL must be a valid http or https origin")
	}
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &Minter{
		appID:         appID,
		key:           key,
		installations: installations,
		apiBaseURL:    base,
		httpClient:    client,
		clock:         clock,
		cache:         make(map[int64]cachedToken),
	}, nil
}

// MintToken resolves the installation ID for scopeID (falling back to
// installationKey when provided, such as "github-owner:<host>/<owner>" for
// derived Go reachability scopes) and returns a cached or freshly minted
// installation access token. Unmapped scopes fail closed with *AuthDeniedError
// without making any network call.
func (m *Minter) MintToken(ctx context.Context, scopeID, installationKey string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	installID, ok := m.resolveInstallation(scopeID, installationKey)
	if !ok {
		return "", &AuthDeniedError{Message: "no github app installation mapped for claim scope"}
	}
	now := m.clock().UTC()
	m.mu.Lock()
	if cached, found := m.cache[installID]; found && now.Add(tokenRefreshLeadTime).Before(cached.expiresAt) {
		m.mu.Unlock()
		return cached.token, nil
	}
	m.mu.Unlock()

	signedJWT, err := m.signJWT(now)
	if err != nil {
		return "", &AuthDeniedError{Message: "sign github app JWT failed"}
	}
	token, expiresAt, err := m.exchangeToken(ctx, installID, signedJWT, now)
	if err != nil {
		return "", err
	}
	if !expiresAt.IsZero() {
		m.mu.Lock()
		m.cache[installID] = cachedToken{token: token, expiresAt: expiresAt}
		m.mu.Unlock()
	}
	return token, nil
}

func (m *Minter) resolveInstallation(scopeID, installationKey string) (int64, bool) {
	if key := normalizeInstallationKey(scopeID); key != "" {
		if id, ok := m.installations[key]; ok {
			return id, true
		}
	}
	if key := normalizeInstallationKey(installationKey); key != "" {
		if id, ok := m.installations[key]; ok {
			return id, true
		}
	}
	return 0, false
}

func (m *Minter) signJWT(now time.Time) (string, error) {
	headerBytes, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{Alg: "RS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	payloadBytes, err := json.Marshal(struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}{
		Iat: now.Add(-jwtClockSkew).Unix(),
		Exp: now.Add(jwtLifetime).Unix(),
		Iss: m.appID,
	})
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." +
		base64.RawURLEncoding.EncodeToString(payloadBytes)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, m.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func (m *Minter) exchangeToken(ctx context.Context, installationID int64, signedJWT string, now time.Time) (string, time.Time, error) {
	endpoint := m.apiBaseURL + "/app/installations/" + strconv.FormatInt(installationID, 10) + "/access_tokens"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", time.Time{}, &AuthDeniedError{Message: "build installation token request failed"}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+signedJWT)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "eshu-extension-host")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", time.Time{}, ctxErr
		}
		return "", time.Time{}, &RetryableError{Class: "transport", Message: "installation token exchange transport error"}
	}
	defer func() { _ = resp.Body.Close() }()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes+1))
	if readErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", time.Time{}, ctxErr
		}
		return "", time.Time{}, &RetryableError{Class: "transport", StatusCode: resp.StatusCode, Message: "read installation token response failed"}
	}
	if int64(len(body)) > maxTokenResponseBytes {
		return "", time.Time{}, &AuthDeniedError{StatusCode: resp.StatusCode, Message: "installation token response exceeded byte bound"}
	}
	return classifyExchangeResponse(resp.StatusCode, resp.Header, body, now)
}

func classifyExchangeResponse(status int, headers http.Header, body []byte, now time.Time) (string, time.Time, error) {
	switch {
	case status >= 200 && status < 300:
		var payload struct {
			Token     string `json:"token"`
			ExpiresAt string `json:"expires_at"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return "", time.Time{}, &AuthDeniedError{StatusCode: status, Message: "decode installation token response failed"}
		}
		token := strings.TrimSpace(payload.Token)
		if token == "" {
			return "", time.Time{}, &AuthDeniedError{StatusCode: status, Message: "installation token response omitted token"}
		}
		var expiresAt time.Time
		if rawExp := strings.TrimSpace(payload.ExpiresAt); rawExp != "" {
			if parsed, err := time.Parse(time.RFC3339, rawExp); err == nil {
				expiresAt = parsed.UTC()
			}
		}
		return token, expiresAt, nil
	case status >= 500:
		return "", time.Time{}, &RetryableError{
			Class:      "server_error",
			StatusCode: status,
			Message:    fmt.Sprintf("installation token exchange failed with status %d", status),
		}
	case status == http.StatusTooManyRequests:
		return "", time.Time{}, &RetryableError{
			Class:      "rate_limited",
			StatusCode: status,
			RetryAfter: parseRetryAfter(headers, now),
			Message:    "installation token exchange rate limited",
		}
	case status == http.StatusForbidden:
		if retryAfter, limited := rateLimitFromHeaders(headers, now); limited {
			return "", time.Time{}, &RetryableError{
				Class:      "rate_limited",
				StatusCode: status,
				RetryAfter: retryAfter,
				Message:    "installation token exchange rate limited",
			}
		}
		return "", time.Time{}, &AuthDeniedError{StatusCode: status}
	default:
		return "", time.Time{}, &AuthDeniedError{StatusCode: status}
	}
}
