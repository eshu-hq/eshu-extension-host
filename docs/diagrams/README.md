# Diagrams

Every diagram for `eshu-extension-host` lives here, each
with a caption and a text version. Other pages link here
instead of copying diagrams. The
[top-level README](../../README.md) keeps the first overview
only.

## The pieces

Caption: the host claims work from the claim plane, runs one
collector child per claim over stdin/stdout, and commits the
result back. Operators read health and metrics separately.

```mermaid
flowchart LR
  CP[Eshu claim plane] -->|next claim| H[extension-host<br/>this repo]
  H -->|one JSON request on stdin| COL[Collector program<br/>child process]
  COL -->|one JSON result on stdout| H
  H -->|commit result, then complete| CP
  OPS[Operator] -->|/healthz, /readyz, /metrics| H
```

Text version: the host asks the claim plane for work. For
each claim it starts the collector program, sends one JSON
request on stdin, heartbeats while it runs, reads one JSON
result from stdout, commits that result to the claim plane,
then marks the claim complete. Separately, an operator can
read health and metrics from the admin listener.

## One claim, start to finish

Caption: enabled mode only. The host polls, runs the child,
heartbeats at one third of the lease, and commits, completes,
fails, or (in dry run) only logs the result.

```mermaid
sequenceDiagram
  participant CP as Claim plane
  participant H as extension-host
  participant C as Collector child
  H->>CP: next claim for this kind and instance?
  alt nothing ready
    CP-->>H: no claim
    H->>H: wait, then ask again
  else claim granted
    CP-->>H: claim with a lease
    H->>C: start, write one JSON request to stdin
    loop while the child runs
      H->>CP: heartbeat (every third of the lease)
    end
    C-->>H: one JSON result on stdout, then exit
    alt dry run
      H->>H: log byte count and hash, commit nothing
    else result state is complete
      H->>CP: commit result bytes unchanged
      H->>CP: complete the claim
    else result state is anything else
      H->>CP: fail the claim before any commit call (terminal state fails terminal; any other state fails retryable with backoff, no release)
    else run or commit failed
      H->>CP: fail the claim (retryable with backoff, or terminal if the grant was denied, the carrier was terminally refused, or the attempt budget is spent)
    end
  end
```

Text version: ask for the next claim; wait and retry if none
is ready. On a granted claim, start the collector, write one
JSON request to stdin, heartbeat every third of the lease
while it runs, and read one JSON result from stdout. Dry run
logs byte count and hash and commits nothing. A complete-state
result is committed unchanged and the claim completed; any
other result state fails the claim before any commit call —
the terminal state fails terminal, every other state fails
retryable with exponential backoff and no release. A failed
run or commit fails the claim the same way, or terminal if
the producer grant was denied, the plane terminally refused
the result carrier (4xx code invalid, e.g. a complete-state
carrier refused on identity grounds; a 5xx stays retryable),
or the attempt budget is spent.
