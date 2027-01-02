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

## Codex Send discovery

The paired composer can request a batch of message IDs while the conversation
loads. The server skips history only on the first use of a reserved ID for the
same worker, thread, connection and receipt lineage. The batch holds up to one
tab's sending order in memory. A missing or retired reservation takes the usual
history path. A return or reconnect can refresh the batch once its captured
messages have left first dispatch. Allocation leaves the original submission
and receipt checks in place.

Before a waiting Send starts, the paired viewer may request scoped discovery
on the ready Codex client. Each discovery step must enter the SDK within
seven seconds of GET entry. The GET can yield earlier using the longest
completed step. Queue wait, source checks and at most one native page share
one deadline, at most 27 seconds from GET entry. Native I/O may begin after the
seven-second cutoff. The 30-second conversation window reserves the final
three seconds for the scope check, and an earlier caller deadline shortens
the available time. An incomplete reply carries only validated progress
bound to the current worker, ordered lineage and connection.

An admitted call can delay other same-thread SDK work while it holds the
thread queue. Transition, runtime and Team locks apply during the scope
checks. The GET leaves attachment and submission storage alone. The
following Send still verifies fresh heads and admission within its
original POST deadline. For a live Send that follows discovery, the viewer
supplies the worker condition and requests Send explicitly with
`X-Workspace-Message-Discovery: send` and `retry: false`. The server
rechecks the owner and thread under the mutation locks. It limits each
identity scan to 25 seconds within the remaining operation window.

If a scan times out before submission, the server can return HTTP 409
with `message_delivery_unknown` and `X-Workspace-Message-Discovery` set
to `continue/` followed by the client message ID. Only the matching
waiting Send can use this reply to resume discovery. A lost reply,
a different ID or a receipt lookup never authorizes another Send.
Older servers reject the conditioned Send. Older clients keep their
ordinary POST and receipt checks.

## Conversation return

Measure the first visible transcript separately from the fresh History
result. On a retained document, focus and section changes leave the
painted view in place while the selected read resumes. A protected
seat switch can retain one inert History window per eligible roster
seat. The window with context is bounded to 100 top-level nodes,
4,096 elements and 512 Ki UTF-16 code units of markup.
The window belongs to the mounted document and exact owner, grant,
roster and seat. A fresh scoped result still owns paging, masking,
receipt observation and action readiness. Room and Sessions have
independent source proofs.

Park the reading row and visible History before adjacent context.
Keep the tail when following new output. If the eligible visible
rows exhaust the context allowance, keep only those original inert
nodes.
A rejected shared landing evicts the parked windows for its seats.

The session template preloads the same conversation module URL that
the app imports. Codex History publishes through its ordinary sync
cycle. The optional Goal read has a separate bounded lifetime and can
apply only after current History for the same thread and edit epoch.
Successful History refreshes for that binding share the pending Goal
read and preserve the last confirmed Goal controls while it runs.
New invalidations coalesce into one follow-up Goal read without
repeating History. A superseded response cannot grant Goal actions.
Keep the post-reconnect read that supersedes a read started before the
event stream opened.

On navigation to a managed team lead, the portal can paint the last
published user and agent messages while it reads Newest. Each live
History grant keeps at most 32 rows and 128 KiB in memory. Only the
startup-verified public display qualifies. Check the operator, audience,
worker, reader and current login and configuration files again. Omit
the preview if its reader or files change before the portal writes
the escaped attribute value. Recheck the same evidence before the final flush.
Keep this window inert and separate from receipts, actions and cursors.

A cold grant can reuse that same window after eviction or a portal
restart. The portal uses up to 256 private slots in the workspace
runtime directory on tmpfs. It stores only the filtered rows and a
digest binding them to the audience, worker generation, display reader
and launch files. Sensitive sessions use the same isolation and no-store
response. A slot older than 12 hours, a collision or any mismatch gives
a normal cold load. A strict reader selection discards the slot.
Loading one slot and checking the launch files costs a bounded read,
independent of journal length. The first visit still needs a verified
page. Newest always runs separately and can replay the journal.
Scrolling up near the top requests the previous page through
the same cursor as Load older.

For a cold visit and three returns, run
`TestSnajpagentChatColdAndReturnWork`. The mounted shell must open no
native readers. Each page needs one read, two owner inspections and one
publication. `TestSnajpagentPassiveReadInterruptionKeepsHistoryGrant`
checks that interrupted panel reads can reuse the same conversation.
Keep the Monitoring link and its text steady until the count changes.

Opening a Snajpagent conversation uses the fresh repository snapshot
when one exists. On a miss, the portal checks the session directory
against the registered names. Additional directories leave the count
partial until the regular count or panel read completes discovery.
Run `TestSnajpagentChatLandingSkipsRepositoryDiscovery` to check that
the landing starts no workspace scan with either one or 64 Git sources.

A live lead's stepped Newest read checks the pinned journal files between
internal progress frames. The portal observes the writer on entry and
again before returning a page or continuation. Older pages, Room and
peers retain their own checks. `TestNewestBatchBoundsLiveObservations`
covers short and long reads, replaced files and a changed writer.

Repeated custody checks keep up to 64 decoded update sources in memory.
Only records up to 128 KiB qualify. Each lookup reads the private file
and verifies the digest, operation and session scope. Callers receive
independent copies and still verify the chain and the current owner.
Run `TestSnajpagentUpdateSourceRequiresExactSchemaAndCustody` and
`TestUpdateSourceCopiesMutableFields` to check reuse and isolation.

The stepped Snajpagent reader can keep one verified index tree per lead
helper. This costs a few KiB and no extra descriptors. A cold read still
builds the tree and reduces the journal. A return hashes both file
prefixes in 64 KiB chunks and builds only the appended part of the tree.
The byte check scales with retained size. A mismatch falls back to the
ordinary scan. Current source, scope, masking and publication checks
still apply. The packaged `frontier-test` checks reuse and invalidation
across a chunk boundary. For live checks, compare cold and warm Newest
results and record time to fresh rows separately from first paint.

Repeated admission still reads the private maintenance files on every
check. Reuse one validated phase for identical bytes up to 1 MiB.
Team checks also reuse up to 256 exact stage references for managed
requests up to 32 KiB. Always inspect current stage files on disk.
For repeated receipt reads, the duplicate key check keeps up to 256
SHA-256 digests of successfully checked JSON. The portal still decodes
the current record and verifies its fields and caller scope on each read.

A small, versioned position in the current browser history entry can
restore a matching row or the tail before the first fresh History frame.
It carries a digest of the landing binding and an opaque row identifier
with its offset. Apply it only to the same selection and projection on
the first authorized Newest. The page makes its ordinary read immediately
and falls back to the cold viewport when the proof or row is missing.

A verified protected lead return can refresh Room after a bare History
503. Apply the separately verified Room page alongside the inert
History window without using either for delivery reconciliation. Keep
the signed read through a same-binding retry and withdraw its rows
when the next landing changes the Room binding.

For a Team that advertises Room reconnect, a loss or visible return can
check one independently authorized landing per existing sync cycle. A
healthy Room adds no landing reads to idle refresh. The landing must keep
the original conversation and seat scopes and prove the same Team apart from
the Room transition. The viewer accepts the same epoch with forward phase
progress or its exact immediate successor. Only a ready Room can start a
fresh signed Newest. During a transient hold the signed rows already in the
tab stay visible and inert, with their reading anchor and offset. A fresh
signed window has its own cursor. Earlier windows stay visible with a gap
and provide no delivery evidence. Denial, withdrawal or a crossed binding
clears those rows and their anchors. This check is independent of History.

In mounted checks, gate History and Goal independently, count duplicate
requests and sample the first visible frame. Hold a returning seat's
History while a previous seat's request settles. Check dismissal on
denial and preserve the separate cold-document tests for reloads.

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
