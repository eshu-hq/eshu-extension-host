# Troubleshoot the extension host

Nothing is being collected? Read `/healthz` first.
`"mode":"dark"` means the host is idle: claims were never
turned on. That's a
setting, not an outage, and it's the most common false alarm
with this binary.

If it's enabled and still quiet:

- Check the poll loop can reach
  `ESHU_WORKFLOW_CLAIM_PLANE_URL` from where the process runs.
- Check the collector path exists and is executable inside
  the container or VM, not just on your laptop.
- Look for `runtime.claim.failed`. A child that prints more
  than one JSON value, or more than 4 MiB, fails its claim.
  So does a denied producer grant, and that one's terminal
  rather than retryable. So is a terminally refused result
  carrier (a 4xx code invalid refusal, e.g. a complete-state
  carrier refused on identity grounds); a 5xx stays retryable.
  A non-complete result state never reaches the commit call:
  the terminal state fails the claim terminal, every other
  state fails it retryable with backoff. A claim that keeps
  failing goes quiet for longer each attempt (up to an hour)
  and turns terminal once its attempt budget (10 by default,
  `ESHU_COMPONENT_COLLECTOR_CLAIM_MAX_ATTEMPTS`) is spent; the
  recorded failure class and message on the claim say why.
- Every commit refused? Check the collector speaks single-call
  `collector-sdk/v1alpha1`. A `collector-sdk/v1alpha3` collector
  such as `eshu-scanner-worker` is refused by the claim plane; see
  the [protocol boundary](contracts.md#protocol-boundary-v1alpha1-and-v1alpha3).
- Claims not matching? The kind and instance id have to
  match what the claim plane is offering. The instance id
  comes from `ESHU_COMPONENT_COLLECTOR_INSTANCE_ID` and
  nowhere else.

Startup failures name the offending variable. They're
usually right; see [configuration](configuration.md).

Killing the process is safe. SIGINT or SIGTERM stops it
cleanly, and any lease it's holding just expires on the
claim plane side.
