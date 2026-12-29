# internal/cutovercontract

The seam contracts between the worker loop and its collaborators:
`Runner`/`DetailedRunner` (child process, optionally with stderr
diagnostics), `ClaimPlane` (remote plane), the `Lease`,
`ClaimRequest`/`ClaimSelector`, `FailureDetail`, the run-status read
surface, byte limits, and the terminal/grant error sentinels the
outcome partition routes on. Stderr figure types
(`StderrDiagnostics`, AWS timings) also live here so adapter and
worker share one definition, including the one shared
`MergeAWSReadTimings` cross-page merge.
