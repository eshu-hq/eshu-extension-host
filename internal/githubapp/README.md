# internal/githubapp

Pure-stdlib GitHub App installation token minter: reads App
credentials from operator env, signs short-lived RS256 JWTs with Go
crypto, exchanges them at GitHub's installation access-token
endpoint, caches tokens until 5 minutes before expiry, and names the
env vars child processes must never inherit (`ScrubEnvVars`).
Errors name variables, never values.
