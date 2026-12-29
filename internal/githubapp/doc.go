// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Package githubapp implements a pure-stdlib GitHub App installation token
// minter for the extension host. It reads App credentials from operator
// environment variables, signs short-lived RS256 JWTs using Go standard
// library crypto, exchanges them at GitHub's installation access-token
// endpoint, and caches minted tokens safely across concurrent activations
// until 5 minutes before expiry.
package githubapp
