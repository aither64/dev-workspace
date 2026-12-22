# Workspace package updates

When an update requires a daemon restart and the selected source package
supports managed maintenance, the ordinary switch can pause active agents,
interrupt work still running at the deadline, and send resume commands after
activation. Omitting `--enable-maintenance` does not make that switch idle-only.
If work must not be interrupted, verify and maintain a quiet window before
starting the switch, or defer it. When the source cannot use managed maintenance,
a restart must pass the ordinary idle checks. Updates with the same validated
native invocation and compatible live-package policy keep Codex running. All
paths retain the candidate, profile, claim and registration checks.

The live-package policy covers behavior built into the helper that Codex started.
Policy 2 requires the observer-aware monitor response format. Policy 3 requires
that the helper advertise `local` and `ci` monitor sources and verify caller
ownership and start arguments before dispatch. The transitions from 1 to 2 and
from 2 to 3 require a daemon restart even when the Codex executable and
validated startup arguments are unchanged. Policy 4 requires current-lead
communication caller resolution after provider switches. Moving from policy 3
to 4 requires a daemon/helper cutover. Under policy 4 a launch with automatic
goals also requires a cutover whenever the helper package changes.

Live-package policy 5 keeps the registered tool list and dispatches each call
through the selected profile. The host retains the launch package as a Nix
garbage collection root so Codex can still start a helper after profile cleanup.
A compatible application switch can now keep active turns running with automatic
goals enabled. The portal and router restart and browsers reconnect. The native
process, its socket and the original registration marker stay in place.

Crossing the policy 5 boundary in either direction requires a planned cutover.
Profile recovery remains [forward-only](workspace-portal.md). Retry the original
switch or use a compatible newer package. The daemon starts its helper from a command
line override. Changing the profile or reloading file configuration cannot
replace that command. Changes to tool discovery, caller metadata or startup
arguments still need a compatible launch. Follow the
[goal rollback procedure](automatic-goals.md#package-compatibility) before
selecting an older goal handler.

Start the ordinary switch from the selected source package. After cutover,
verify the new launch marker, the serving helper executable, and monitor tool
behavior. Selecting a package alone does not prove the helper was replaced.
If the switch is interrupted, use the original maintenance operation and its
recovery commands.

A candidate does not repair the selected predecessor's maintenance controller or
worker. When that source needs a control-plane repair, first select a compatible
repair through ordinary native-preserving admission, keeping the native package,
client/helper contracts and workspace settings unchanged. Confirm native and
socket continuity before starting a fresh managed update owned by the repair.
If the predecessor cannot admit that first selection, keep its source-bound
recovery state and resolve that admission gap before proceeding.

Before upgrading an observer-unaware source, settle its retained monitor
obligations through that source's supported commands. The target's local-proof
capability does not override an older source's incomplete-effects fence or its
ownership of maintenance admission and recovery. If those obligations cannot be
settled, hold activation and prepare a compatible source-bound upgrade; do not
rewrite outcomes or force a helper restart.

While a maintenance operation is unfinished, it holds new work across the
profile, including registered native units that were initially inactive. Only
the operation's target startup grants allow replacement native processes to
start.

## Prepare and follow an update

A compatible update can preserve a failed or paused Pi creation that stopped
before native Create. Its receipt, creating journal, immutable request and
original creating binding must agree. The switch rereads these records during
preparation, validation under the exclusive transition lock and activation of
the selected package. Native registration and maintenance settings must remain
unchanged, so this path leaves Codex running. Other unfinished work and uncertain
native creation still block the update.

The update retains the original IDs, launch, configuration and package without
starting the Pi runtime, creating a native conversation or sending a goal. After
activation, use **Retry creation** on the original request; recovery checks its
current attempt. An interrupted selection retains its pending target for forward
recovery. Retry the same switch without clearing pending state or replacing the
request.

Use `workspace-host switch --source SOURCE`. To enable bounded pause and resume,
add `--enable-maintenance`. `--pause-timeout SECONDS` selects a
positive grace period, defaulting to 60 seconds for new operations. Preparation
saves that value; the worker records one absolute deadline before it sends any
pause notice. Existing operations retain their saved timeout and deadline.
Recovery uses the same deadline, including preparations saved with a 90-second
or explicitly selected allowance. The new default does not extend saved work.

Maintenance resolves Codex homes from the registered workspace and host state
root, and passes them explicitly to its controller subprocesses. Detached callers
and restarted systemd workers need no shell exports or manager overrides.
`CODEX_HOME` and `CODEX_SQLITE_HOME` use the workspace home; a conflicting explicit
`DEV_WORKSPACE_CODEX_HOME` claim refuses. Cold utility proofs use each service's
own registered workspace home, even when an update spans several workspaces.
No settings or credentials are copied between homes.

When the selected source's maintenance readers cannot load provider-bound
participants, upgrade active workers in two steps. Run both selections under
the owning session's held typed machine claim. First select a control-plane
repair built on the selected source's lineage. It must preserve that source's
native package, Codex client, catalog, reporting and registration contracts,
and native-preserving comparison. This selection refreshes the portal readers
and the exact registered provider worker while native execution continues.
Verify the new portal and provider-worker generations, unchanged native process
and socket identity, and byte-identical actual launch marker. The reporting
helper keeps its original executable and known limitations during this step.

Run the full target's
`workspace-host switch --source FINAL_SOURCE --from-candidate` outside the
native service being replaced. The final candidate checks helper-reader
compatibility and starts ordinary managed maintenance. The selected repair is
the actual immutable source owner. It freezes current execution bindings,
pauses active work, interrupts work remaining at the grace deadline, upgrades
and resumes participants using the existing stable delivery IDs. This path
handles active work without waiting for global idleness. An idle-only
preparation repair cannot replace either step. Provider mutation entries check
maintenance after generation admission and before taking their effect locks.
Preparation joins work already admitted; later route changes remain held
without consuming the original provider request.

Keep the original source, the repair package and the saved maintenance
operation. A partial first selection uses normal forward profile and pending
recovery. Cancelling the second selection before cutover restores the selected
repair and its saved token. After shutdown or final selection, recover that same
managed operation. Do not hand an unfinished bound operation to an older strict
reader or start another switch to replace an uncertain operation.

Before creating an operation, monitor inventory prepares a strict local read
view once per captured workspace/service, in service order. This preparation
has a separate cooperative five-second allowance under the invocation context
and performs no native proof. Each owner then has one 30-second allowance for
fresh discovery and bounded reads, identity and receipt checks, projections,
all serial native proofs, and the final fresh observer scan. Each complete
fresh utility proof has a five-second child allowance, shortened by the owner
deadline or caller cancellation. All substeps share that child allowance.
Neither substeps nor subsequent records reset the owner deadline. Terminal
monitor records receive the same fresh proof coverage. A failed or expired
proof refuses the update even if later proofs succeed.

Only strict decoding of the same file's unchanged bytes is reused. Changed or
uncached records still receive strict validation within the owner's allowance.
A failed preparation creates no journal and performs no native proof. Views
are private to the invocation and discarded afterward. Diagnostic owner timing
refers to the aggregate owner allowance; proof entry and exit remaining time
refers to the effective child allowance.

Initial inventory has no encompassing deadline. With S prepared services and
O owner calls, these components allow up to 5*S + 30*O seconds, shortened by
caller deadlines or cancellation. Other inventory work is outside that
expression. Thirty seconds provides headroom; it does not guarantee successful
admission. These allowances do not change the saved pause deadline. The pause
grace period is 60 seconds by default and starts later, on entry to pausing.
Cooperative local checkpoints cannot preempt an individual filesystem call or
JSON decode.

Each native pause request, including any nested reconciliation, has a
five-second limit and cannot extend the saved grace deadline. After grace,
interrupts and notice reconciliation keep that per-call limit without sharing
one aggregate interruption budget. An earlier participant or ownership scan
cannot consume a later turn's interrupt opportunity. Once the interruption pass
finishes, passive quiescence verification has a separate 30-second allowance.
Explicit recovery repeats the bounded interruption and verification without
restarting the saved grace period. The worker checks Cancel between requests,
between local session, member and child scan units, and before advancing the
operation. Verification scans share the same fixed allowance; another record
does not renew it. An unanswered request, interruption timeout or uncertain
pause delivery fails the update. Before native shutdown, the worker attempts to
cancel the update, reconcile its notices and resume participants on the unchanged
source. Successful cancellation restores portal interaction; the update still
reports failure. An uncertain cancellation remains held for recovery. Saving
results and cleaning up cancellation notices also have time limits.

The worker records active session roots and active, ready team members, binding
each to its workspace, session incarnation, thread and Stop state. Each active
member is a separate participant. Native descendants remain owned children.
Preparation refuses unknown or ambiguous ownership of loaded threads.
Provider-bound sessions keep their original root and member identities while
maintenance resolves each current native target through the execution binding.
An active participant freezes that binding, including its provider, session
revision and socket. Pause, continuation, recovery and terminal restoration
revalidate the same proof; a changed route refuses rather than selecting a later
child. A sibling change can invalidate the saved session revision. Idle original
threads remain recognizable, but an active superseded original blocks admission.
Independent monitor operations keep their existing reporting and cleanup
contract and receive no maintenance resume command.
Completed sessions retain the same monitor ownership, receipt and native-idle
checks during maintenance. Their terminal lifecycle prevents new monitor actions;
it does not by itself make settled monitor history block a package switch.

Preparation refusals identify the failed stage: target or operation identity,
source process/executable/socket capture, inventory, or operation creation.
Inventory reasons distinguish unavailable local metadata, unavailable native
proof and ambiguous ownership. A blocked inventory lists every present known
category in this order: `monitor-operation-unresolved`,
`retained-member-transition`, `unowned-loaded-writer`. When source-owned prepare refuses a monitor check, its response may include a
diagnostic for the first failure: its stage and category, the canonical monitor
UUID, and the operation’s recorded owner slug. Missing or invalid identities
appear as `unknown`. The aggregate refusal categories keep their existing order.
Diagnostics exclude raw errors, prompts, paths and other private content. These
fields identify the failed check; they do not authorize retries, cancellation or
effects resolution. Existing proof, cancellation and timeout reasons remain
unchanged.

A refusal before operation creation saves no operation or startup receipt. An
I/O failure during creation can leave the operation journal without its active
pointer. Retain that journal and follow the source-owned recovery path for that
operation. A diagnostic reason alone does not authorize retry, cancellation or
recovery.

The worker steers a pause notice into the captured active turn. It asks
the participant to save useful context, settle or interrupt children, and finish
without starting more work. A turn that already ended receives no new pause
turn. No maintenance MCP call, acknowledgement or lease is required.

The worker reads turn status to check whether participants and their owned
children have settled. Completed, failed and interrupted turns all count. At the
deadline it interrupts remaining active turns, including a successor on the same
captured thread and identified owned children. Captured participants are checked
before workspace-wide discovery. Each service pass reads the validated monitor
list once for all sessions. Current independent roots, members and utility
threads remain protected. Loaded children with saved ownership are interrupted
before late-child ancestry discovery, so that scan cannot delay their interrupt.
Discovery and ownership checks must still succeed before the worker advances.
After an interrupt acknowledgement, fresh turn status must prove quiescence.
These interrupts do not act as user Stop. Queued prompts and active goals do not
extend the deadline, and the worker never clears their durable rows to obtain an
idle result.

After the pause, application writers drain and managed clients quiesce. The
worker stops its captured native services through ordinary systemd shutdown,
using the existing 150-second service-stop bound. A timeout ending in systemd's
SIGKILL can count as a completed stop only when the current saved ready launch
attempt matches the captured process, native executable, socket epoch and unit
invocation on the same boot. Fresh observations must show `failed/failed`,
`Result=timeout`, `ExecMainCode=2`, `ExecMainStatus=9`, zero main/control PIDs,
no pending job, no surviving process or recursive cgroup member and no socket
listener. A failed stop command is reconciled only by this complete exit proof
or the ordinary successful-stop proof. Missing or changed evidence, other exit
results and cleanup failures keep the operation in recovery and send no resume
commands. The ready launch attempt remains unchanged. Shutdown is not a
transactional rollback of commands or external effects.

After source shutdown, claim checks verify the saved session incarnation, held
machine claim and current machine mapping without contacting the stopped native
service. This applies only to the exact operation's saved environment and source
or authorized target profile. Ordinary claim checks still require native proof.

The ordinary activation path selects the prepared target and installs its links.
It starts target native services through their startup grants before invoking the
target's activation command, which may verify the claim through native. Startup
grants are used once and remain bound to the operation. Process and socket
identity, registration, profile tokens, claims and pending-target recovery keep
their existing checks. Portals and stopped clients can remain held until resume
delivery is settled.

### Keep Codex running during a switch

Use this option when the switch must leave active Codex clients and
their tmux panes running. Codex and tmux must already be running. Hold the
machine claim and keep the maintenance setting unchanged. Both packages must
support passing the transition lock to the selected package. Run the new
package directly from its store path. The source must build that exact package.

```sh
"$candidate/bin/workspace-host" switch --source "$source" --from-candidate --no-codex-restart
```

If Codex would need to restart, the switch stops before it closes any
Codex client. Portal services can still restart. After an interruption,
check which package the profile selects and whether an update is pending.
Keep the claim, source and both packages available.

- If the previous package is still selected, repeat the candidate command.
- If the new package is selected and the update is pending, use the
  selected `workspace-host switch --source "$source" --no-codex-restart`.

Resolve the cause of a refusal before retrying. Automatic reconciliation
leaves this update pending. Never clear the pending record by hand.

## Resume and Stop

After activation succeeds, each captured participant that the user has not
stopped receives its saved resume command. The command tells the participant to
inspect its saved checkpoint, current state and partial effects before retrying.
Existing queued work or a goal does not replace this command. Maintenance neither
reconstructs queue/goal rows nor automatically restarts children; the responsible
participant decides whether a child should run again.

Each continuation attempt has a 30-second allowance, including native loading,
submission and reconciliation. A timeout preserves accepted participants and
uncertain submission IDs for the next recovery attempt and releases the host
locks. Local result bookkeeping has a separate five-second allowance.

Each resume has one stable submission ID. If delivery is uncertain, recovery
checks or retries that same submission. It never creates a new ID for the same
resume. Stop suppresses a resume that has not yet been admitted; after admission,
Stop interrupts work through its ordinary path. The operation then restores the
clients it actually stopped and releases the hold on new work. It does not wait
for a particular terminal-pane presentation. Recorded terminal restoration uses
`dev-session sync` in a maintenance-only mode: it validates the session, trusted
tmux authority, frozen native binding and controller permission, then reconciles
only that terminal. It does not enumerate repositories or change worktree windows.
Ordinary sync keeps its repository and branch checks. Restoration is admitted by
the original manifest root and resumes the frozen current thread; it never
selects a later provider child or creates an unrecorded client.

## Status, cancellation and recovery

`workspace-host maintenance status [UUID]` inspects the current or exact retained
operation. `workspace-host maintenance cancel UUID` requests cancellation before
cutover. The worker retires or reconciles its pause notices, resumes captured
participants on the source unless the user stopped them, and restores its
recorded writers and clients. Once the worker has committed to source shutdown,
Cancel is too late.

Cancellation uses the same transition lock as normal resume. Before sending, it
rechecks the recorded source package, profile token and operation. Stop can
record its intent while delivery holds that lock; its native interruption waits
for an admitted resume to finish dispatching. Cancellation cannot send new work
after Stop completes.

`workspace-host maintenance recover UUID` restarts that operation's worker. It
uses the saved phase, deadline, source/target identities and delivery IDs.
Failure alone does not resume agents. Recovery may finish resume delivery after
activation succeeds.
Activation failure preserves the normal pending target and forward recovery.
Before target activation was admitted, the existing worker recovery can restore
the recorded source instead; the outcome reports that the update was not applied.
If shutdown finished before its `sources-stopped` checkpoint was saved, recovery
proves already-stopped services and stops only the captured originals still
running. It finishes that checkpoint before candidate validation needs the
native service. A restarted worker still compensates to the saved predecessor
under the same operation; proving shutdown does not authorize choosing the target.

Source recovery keeps the original coordination attempt, prepared artifact and
claim. Validation requires their operation, candidate and current source token
to agree before activation intent is recorded. The worker must still verify
source shutdown and validate the native executable and registration plans before
recording that intent.

Keep the operation journal and retained package roots until recovery finishes.
The operation's recorded source package (`SourcePackage`) owns its protocol
through profile selection and worker restart. Commands, including active/status
queries, resolve that identity before interpreting the journal. Schema1
operations continue under their retained old package without journal conversion
or changed completion semantics. If the owner is unavailable or its response is
invalid, new work remains held.

### Repair cancellation on an unchanged source

A source package with a broken cancellation path can leave participants held
even though native shutdown never began. A reviewed repair package can finish
that cancellation without selecting itself:

```sh
"$REPAIR_PACKAGE/bin/workspace-host" maintenance recover-cancel UUID \
  --source "$REPAIR_SOURCE" --from-candidate
```

The source must build the exact repair executor. The command takes the original
worker lock and requires a schema-2 operation with cancellation already
requested, the original profile token and package still selected, and no native
shutdown or activation intent. It verifies the captured source processes and
uses the original participant identities, Stop state and submission IDs.
Existing activation permission for the same thread is retained once.

This command only reconciles notices, resumes captured participants and restores
the original clients. It preserves the operation owner, prepared target and
machine claim. It cannot activate a package or recover an operation that crossed
the native shutdown boundary. Interrupted repairs retry the same UUID and
executor. Confirm `phase: cancelled`, `continuationsSettled: true` and
`restoration.completed: true` through the ordinary status command before
preparing a new update.

### Repair activation after native shutdown

If the retained worker fails after recording source shutdown and forward
activation intent, a reviewed repair executor can finish the same operation:

```sh
"$REPAIR_PACKAGE/bin/workspace-host" maintenance recover-activation UUID \
  --source "$REPAIR_SOURCE" --from-candidate
```

The source must build that exact executor. Recovery takes the original worker
lock and uses the recorded source package's configuration and protocol. It
requires the saved target, native executable, plans, claim and profile identity;
it never selects the repair executor or changes the prepared target. Native
startup uses the original operation's one-use grants. Portals remain held until
continuations and client restoration finish.

Retry interrupted recovery with the same UUID and executor, including after
profile selection. Source recovery, incomplete shutdown, changed identities and
terminal operations refuse this entry. Confirm the ordinary status reports
`phase: complete` and `restoration.completed: true`, then verify the target
profile, native service and portal interaction. Keep the machine claim until its
normal deployment and integration release requirements are satisfied.

## Enablement without a native restart

`workspace-host switch --source SOURCE --enable-maintenance` can enable automatic
pause and resume while the same package and validated native invocation keep
running. This uses a startup selection rather than a full update operation.
`workspace-host maintenance startup-status UUID` reports that selection's pending
or completed state. A regular maintenance status of `none` does not establish
that startup enablement finished.

For each already running unit, the host validates its complete registration
semantics and passes the hash of its launch marker to the controller. The
controller checks the actual invocation, process, boot, cgroup and listener,
then makes a passive native readiness request. It repeats those observations
before saving a ready attempt. This records an existing process; it does not
pretend that the enable command launched one. A compatible launch marker from
an older package remains intact. Initially inactive units still use their
one-use startup grants when they actually launch.

If same-package enablement remains pending, recover its original UUID:

```sh
workspace-host maintenance recover-startup UUID --source SOURCE
```

The selected package, source and authorized profile tokens, complete registered
grants and held machine claim must still match the saved intent. Every native
unit must already be ready; this command does not adopt, stop or restart it.
An exact matching Codex pending record may be present or absent. A malformed or
mismatching record refuses recovery. Missing state never counts as completion.

When the selected package cannot perform this recovery, execute the reviewed
repair candidate with `--from-candidate`. `SOURCE` must build that exact executor:

```sh
"$REPAIR_PACKAGE/bin/workspace-host" maintenance recover-startup UUID \
  --source "$REPAIR_SOURCE" --from-candidate
```

The repair executor does not replace the saved candidate or select itself.
Recovery restores the selected package's auto-archive and tracking-sync timers,
clears only the matching pending record if present, and finishes the original
startup selection last. A failure retains its intent and ready evidence for the
same command. A completed replay verifies the retained process and timer effects
without issuing new grants or restarting timers. Consumed but uncertain attempts
cannot be replaced by an observation of a different process.

This path requires the entire exact operation directory to be absent. Partial,
malformed and foreign full operations refuse it. Regular schema2 and historical
schema1 operations retain their recorded `SourcePackage` owner and ordinary
recovery command. Startup selections keep schema1 and its existing fields;
older readers can read the observed-ready attempt.

## Compatibility and the first upgrade

New operation journals use schema2. The package descriptor declares
`maintenanceStateSchema = 2`, `maintenancePolicy = 2` and
`maintenanceHeldCompletionPolicy = 1`. New native launches do not register the
dedicated maintenance MCP server. General reporting and independent monitor
MCP configuration remain unchanged.

Bound participants add an optional private binding proof to schema2. Existing
proof-free operations retain their original interpretation and owner. Older
strict readers reject the new field: operation schema2 alone does not establish
compatibility. Before creating a bound operation, its corrected immutable source
owner and compatible admission, status and Stop readers must be available.
Keep that owner through completion and recovery; rollback cannot hand an
unfinished bound operation to an older reader. This does not migrate an existing
operation or make ordinary candidate preparation override source ownership.

Maintenance checks the actual target for those exact integer values during
preparation, fresh validation and activation admission, including recovery to
the source. The target also checks itself before changing services. Missing,
malformed or unsupported values refuse the operation. While held, a target with
mismatched registration refuses generic restart and retains the same operation's
startup recovery. A matching passive registration refresh does not start portals.
Ordinary nonmaintenance selection and startup-only grant recovery keep their
existing contracts.

A predecessor without this worker needs an initial coordinated idle window and
its ordinary source-bound `--from-candidate` transition. No separate MCP
installation step is required. Finish older active operations with their
retained owner before a conflicting transition. Keep application selection in
the user profile, update the system substrate before the profile, and retain
the ordinary rollback and recovery checks.

These operations keep development sessions open. They preserve saved
conversations, queue/goal state, model settings and responsible-thread ownership.
Verification must cover actual Ruby worker, systemd and profile activation,
including failures that must not send a resume. Focused checks and a local native
fixture alone do not establish those outcomes.
