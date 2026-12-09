# Preserve portal performance

Use this guide when changing polling, background workers, status handlers,
native history reads or retained-state decoding. Include the performance
assessment and check results in the change's review evidence.

## Assess recurring work

Describe what triggers the work and how often it runs. Count native RPCs,
subprocesses, filesystem scans and decoded bytes per pass. Check how those counts
grow with retained sessions, team members, history length and open browser tabs.
A small cost paid for every member on every tick can dominate an idle portal.
Bound concurrency and queues, and preserve cancellation and shutdown behavior.

Test a settled idle case and a changed or due case. Unchanged state should avoid
repeating expensive preparation; a new turn, changed policy, expired deadline or
uncertain receipt must still receive the required work. Keep recovery and
execution admission fresh. Increasing a polling interval changes reaction latency
and needs an explicit latency assessment.

For persisted evidence, a passive scheduler can compare validated metadata and a
revision that changes on every write. It need not reconstruct all retained proofs
on each tick. The revision must cover evidence outside the loaded working set,
and actual actions must still load and validate their required proof under the
normal admission lock. Formats without that revision need their full comparison.

Scope guards to the operation they protect. A lead-only instruction update needs
the current lead's identity, idle state and submission checks; inspecting every
retained member and monitor adds unrelated history work. Session-wide operations
still need their complete ownership and activity inventory.

Use the narrowest backend read that provides the required evidence. Background
observers should not request display enrichment they never use. Receipt and
submission decisions still need their complete identity, pagination and ambiguity
checks. Keep backend details in adapters and exercise supported fallback paths.

For a cache, state its key, memory bound, ownership and invalidation conditions.
File timestamps alone do not prove equal content. Keep current permissions,
workspace/profile identity, sockets, policy and control sidecars outside a pure
wire-validation cache. Never retain an admission decision as a parsing shortcut.
Test changed input and context after warming the cache, as well as result mutation
and concurrent replacement. Bound retained memory even when input is valid.

## Add a regression check

Prefer deterministic work counts or allocation budgets in ordinary tests. Count
expensive calls across repeated settled passes and after a state change. Use more
than one fixture size when the cost scales with retained state. Assert the needed
work still happens; a worker that stops observing everything must not pass.
Avoid elapsed-time and host CPU thresholds in CI.

Existing checks provide examples:

| Check | Regression it catches |
| --- | --- |
| `TestSettledRetryIdleScaleKeepsPassiveReadsWithoutAdmission` in `portal/internal/web/turn_retry_idle_test.go` | Repeated full admission, tmux calls or sends during settled idle passes; loss of passive observation |
| `TestSettledRetryMetadataReadCost` in `portal/internal/web/turn_retry_idle_test.go` | Snapshot-dependent allocation growth in settled scheduling and receipt prefilters |
| `TestRetryMetadataReadAllocationBudget` in `portal/internal/turnretry/metadata_test.go` | Eager snapshot decoding in metadata reads, at small and larger evidence counts |
| `TestMaintenanceUnchangedReadAllocationBudget` in `portal/internal/maintenance/performance_test.go` | Rebuilding the strict syntax tree on every unchanged operation read, at small and larger participant counts |
| `TestMaintenanceWarmReadsKeepValidationFresh` in the same file | Reuse that hides changed data, permissions or caller identity, or weakens typed validation |
| `TestRecoverySweepReadsPermissionOnce` in `portal/internal/web/recovery_test.go` | Repeated execution-hold reads during live runtime observation, or loss of fresh runtime verification |

The maintenance budget compares real warm file reads against the cold strict
parser in the same process, with broad headroom. It is an allocation gate, not a
CPU target. If a budget fails, inspect the added work before changing the limit.
Demonstrate that the regression test fails when the optimization is removed.

These tests run through the existing application check and ordinary CI. Run the
focused maintenance checks from the repository root with:

```sh
nix develop --command go -C portal test -mod=readonly ./internal/maintenance
```

For the idle retry checks on a configured host, isolate the provider catalog as
described in the [development instructions](../../README.md#development).
Run the application check with `nix build --no-link --print-build-logs
.#checks.x86_64-linux.package` after the required review.

## Portal execution parallelism

At startup, `workspace-portal serve` caps Go execution parallelism at eight when
`GOMAXPROCS` is absent and Go selected a larger value. Smaller runtime values stay
unchanged. This limits scheduler and garbage-collection overhead on large hosts;
concurrent I/O and application worker counts keep their existing behavior.

Set `GOMAXPROCS` in the portal service environment to override this default.
Applying the cap fixes Go parallelism for that process and disables automatic
runtime adjustments. An explicitly present value leaves Go's own interpretation
in control. Compare CPU, memory and response latency before changing this setting;
eight workers can still consume more than one CPU.

## Measure material changes

Use a focused benchmark for parser, allocation or hot-loop changes:

```sh
nix develop --command go -C portal test -mod=readonly ./internal/maintenance \
  -run '^$' -bench '^BenchmarkMaintenanceOperationRead$' -benchmem -count=3
```

The cold-parser and unchanged-file cases expose parsing cost and the remaining
fresh-read cost. Compare exact baseline and candidate revisions with the same
toolchain and fixture. Record time, allocated bytes and allocations; include
cache memory in the assessment. A microbenchmark cannot establish whole-service
CPU savings.

For scheduler or status changes, use the existing
[controlled CPU comparison](../cpu-benchmark.md). Its long experiment stays
opt-in; do not add it to ordinary CI. Select the affected cases and record any
limits on coverage.

Corroborate material CPU optimizations on the deployed service. Identify the
process or cgroup, package, sample interval, active workload and open browsers.
Separate the portal from native daemons and helper children. In tools where
100% means one logical CPU, a multithreaded process can exceed 100%; that describes
resource use, not whether the work is necessary. Take multiple comparable windows
and report variation, alongside profiles and response or reaction latency.
Do not claim a total CPU improvement from a smaller share in one profile.
