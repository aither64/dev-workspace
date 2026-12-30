# Archive cleanup and recovery

Normal `dev-session archive` and the portal's Archive button use explicit
archival. They write `lifecycle: archived`, which records closure without claiming
that work was integrated or discarded. Automatic archival keeps its completion
policy and merge proofs. `--require-merged` selects that strict policy for a
manual command; `--abandoned` retains the discard policy.

Sensitive sessions follow these same ownership and recovery rules. Their tracking
transition is verified locally without a Git history prerequisite or commit;
sensitivity survives both moves. See [sensitive sessions](dev-sessions.md#sensitive-sessions).

## Explicit archival and local recovery

### Readiness before shutdown

Before stopping agents, explicit archival checks the session's tracking,
repository ownership, worktree layout, native conversation identities, removal
permissions, helpers and coordination state. Inspect the same checks without
changing the session:

```sh
dev-session archive-check SESSION --as-is --json
```

The JSON result identifies blockers by code and path, with a total blocker count
and validation progress. A valid check returns exit status 0 even when blockers
remain. It does not stop agents, pause goals, capture queues, pin Git refs or
create an archive journal. The executor repeats validation under lifecycle locks.
File operations and checks that require stopped writers can still fail later;
resume those operations through their existing archive journal.

Filesystem readiness has no aggregate wall-clock deadline, because checking
large worktrees and generated directories can take longer than a native call.
Cancellation still terminates and joins the readiness command. Transition-lock
acquisition remains bounded; native identity checks, repair calls and monitor
checks retain their own deadlines. A completed filesystem scan does not consume
the budget for the following native check.

The portal prepares explicit archival in the background. If checks fail, it asks
the retained lead to repair session-owned local blockers and checks again after
the repair turn completes. The lead keeps its saved model and reasoning effort.
Preparation continues while validation advances or the blocker count falls. It
stops after three repair turns without progress, when the lead needs operator
input, or when its identity or availability cannot be verified. The portal shows
the blockers, repair count and recent check history.

Preparation reads conversation identities for the target saved in its accepted
request. It validates the request, target and selected package before and after
those reads, without resuming conversations or answering native input requests.
Cancellation or a change to the target or selected package invalidates the result.
Cleanup still requires the archive executor's own admission checks under lifecycle
locks. Reading monitor state may create its existing synchronization lock file;
it does not change monitor records or lifecycle state.

Temporary contention for the session runtime lock leaves the accepted request
active. The portal shows that it is waiting for session access and retries with
interruptible backoff, capped at two seconds between attempts. Waiting holds no
admission locks and does not count toward the repair limit. Every retry
checks the selected package generation, target and lead identity again. Portal
restart resumes the same preparation and reconciles any accepted repair message
before sending; it does not create another archive request or repeat that repair.

If the only problem is a conversation identity check, the portal checks again
without asking the lead to repair it.

A blocker that requires operator action, or three repair turns without progress,
still needs attention. Review the reported reason and preparation details, resolve the
blocker, then retry the accepted request. Registered service cleanup has not
started while preparation is blocked; services may still be running. Use
**Resources → Services** for their current status. An unavailable status does not
prove shutdown. Readiness must pass before cleanup begins; cleanup must verify
service retirement before supporting files are removed.

Preparation checks the repair turn recorded in its accepted receipt by ID, even
when the conversation has newer turns. It reads turn metadata without loading or
resuming the thread and checks current turn status and live activity separately.
Native history can report an in-progress turn as interrupted while separate
activity observations catch up. If either validated activity observation is
active, preparation waits without resending the repair. Before accepting a
terminal result, it checks the thread identity and activity again after reading
history. Completion requires idle activity before and after that read. A failed
or interrupted repair stops preparation, even if a later turn completed.
Unloaded or unknown activity and changed identities refuse continuation.
Blocking input and cancellation retain their existing holds. These checks do not
form an atomic native snapshot. Refusal logs include turn IDs, statuses and a
category, excluding message contents and tool arguments.

Use **Cancel preparation** to revoke automatic continuation before archival
starts. An already accepted cleanup turn may finish. Cancel applies only to
the attempt shown on the page. If someone retries preparation in another tab,
reload the page to review the new attempt before canceling it.

If preparation fails or you cancel it before cleanup starts, you can keep
using the conversation. The saved attempt still blocks automatic archival
and automatic turn retries. Retry the archive later or dismiss the failed
attempt in **Operations**.
**Archive preparation details** shows the full diagnostic. Once cleanup starts,
resume the pending archive before making other changes to the session.

You can close the browser. The portal resumes pending preparation after a
restart and honors a saved cancellation even if the status update failed. Native
delivery retries use the original message identity. Preparation holds no lifecycle
reservation or package lock while the lead works. Other sessions remain available.
Portal shutdown leaves an ordinary retryable receipt for older packages; a capable
portal can resume preparation only while its original receipt still matches.

Preparation cannot authorize shared infrastructure changes, Git history rewrites
or edits to lifecycle evidence. Existing archive journals resume directly without
lead repair. Automatic and `--require-merged` archival keep their existing policy.
Keep generated hook dependencies in ignored checkout-local paths such as `.gems`;
loose files beside the checkouts block cleanup.

### Local CI observation before archive

`archive-check --json` can include
`monitorLocal:{state,reason,operationIds}`. `quiescent` proves local safety;
`quiesceable` identifies an attached runtime reader that can be joined by its
owner; `blocked` retains unknown local work or another safety refusal. Readiness
stays false with a `monitor_observation` blocker until a known reader is joined.
The check remains read-only and does not stop a request or infer that CI ended.

The browser consumes a validated `quiescent` result immediately within the same
session admission, without repeating the native monitor proof. This avoids
repeating an expensive proof over retained utility history. An
absent monitor result still requires a local assessment. The result is not cached
or reused across admissions; the executor performs its own fresh validation
before shutdown or removal. Cancellation still prevents preparation from
proceeding.

The accepted browser preparation quiesces this observation before asking the
lead to repair unrelated blockers. Under session admission, preparation reruns
the ordinary readiness check and verifies coordination admission. It requires the
complete blocker list; errors or truncated results refuse quiescence. It saves the
exact archive binding and shutdown intent, then only the original worker cancels
and joins its bounded read-only request. The CLI uses its confirmed, admitted
archive owner and actual inherited exclusive session lock; pending joins release
creation/session locks before waiting, then reacquire and revalidate the same
target and binding. No early capture journal or synthetic browser receipt is
created. Partial preparation or a lost reply reuses the exact saved binding.
Changed ownership or target, or conflicting bindings, prevent quiescence.

These waits consume no model repair rounds or no-progress allowance. Complete
readiness runs again after detachment, and the ordinary executor retains all
native, resource, registered-service and removal checks. Local joins do not
require a terminal remote run: queued CI may remain queued. There is no remote
cancel call, fabricated terminal result or unsolicited lead wake. Revival does
not reattach the reader. Use a new monitor ID to observe again. If you archive
the revived session, the previous reader keeps its original receipt and stays
detached. Only new observations need to stop.

If you canceled a local monitor before it received an assignment and the
reply to thread creation was lost, Archive checks the monitor's project.
It can retire the canceled monitor if the project has no active or archived
threads and the records show that neither bootstrap nor the local command
started. If Archive cannot verify this, it keeps the monitor for recovery.

If a native watcher reported `incomplete` with an exit status or CI conclusion
and no outstanding work listed, browser preparation can ask the original lead
to check the evidence. The lead can still inspect and resolve its own monitor
after marking the initiative complete while tracking remains under `work/`.
It must verify the original attempt and every owned cell and tool session
before recording a [resolution](dev-sessions.md#monitor-long-verification).
The portal checks readiness again. The original result stays on record.

A crashed owner or lost request/pipe/group receipt remains unknown and blocks
removal. Do not reconstruct a cancellation handle from a saved PID. An authorized
legacy CI attestation can establish exact local completion while preserving the
old incomplete report; see [monitoring](dev-sessions.md#monitor-long-verification).
It must account for every known call and native receipt, and cannot waive active
or unknown native work or genuine resource ownership. Retain the original archive
request and follow ordinary retry/recovery; do not edit observer or lifecycle
records to clear a refusal.

### Shutdown and retained content

If a managed Snajpagent Room archive fails, retry the original operation.
On installations with a compatible journal verifier, Archive can check
each worker's journal even when the portal cannot display its history.
It verifies the last entry before and after shutdown. Active work or
pending messages can still prevent shutdown.

An older Full Team worker can refuse to prepare for shutdown because
it cannot read protected Team history. If Archive verifies every idle
worker and its sealed journal independently, it can still finish. It
keeps the original refusal and the journals. **Revive cannot restart
that team** because the worker did not confirm a recovery point.
Keep the original application, the compatible verifier and the session
directory together for recovery. Never replace the refusal with a
successful shutdown receipt.

For a selectable Solo session, Archive verifies the native journal even
when the portal cannot display the conversation. For archived Delete
and package inventory, the original writer can verify the stopped
journal without displaying chat. Keep that writer available.

A Solo worker can refuse to certify subscription credential protection.
Archive can finish in this case after checking the empty
queue, idle worker and unchanged journal. It preserves the refusal.
As with the Team case, the refusal cannot authorize a restart. Keep
the updated portal available to read this record during recovery.

Pi runtime retirement waits for the exact asynchronous host stop to finish.
It observes the original runtime, boot, invocation and cgroup without issuing
another stop while that request is pending. A three-minute native wait deadline,
cancellation, or an unavailable or changed observation leaves the original operation retryable. Completion still
requires the terminal receipt and a fresh proof that the cgroup is empty.

Explicit archival stops the managed terminal client, pauses active goals,
interrupts retained agents and their proven loaded native descendants, and saves
queued prompts with their complete structured input in private `archived-prompts/`
storage. Saved prompts stay held through revival; they are not automatically
queued again. Conversations remain in Codex history. Native parent links establish
utility ownership; sharing a working directory alone does not authorize retirement.
Active native utilities are stopped using that ancestry proof without requiring
membership in the retained team. This does not grant them managed submission or
automatic-retry authority. Retained roots and members still cancel automatic
retries and reconcile uncertain submissions before interruption.
Parents stop before their descendants. Discovery repeats after interruption to
catch children spawned during shutdown, then retires children before parents.
Threadless sessions still require proof that no conversations or retained team
contradict their recorded ownership.

Archive allows more time for native checks and retirement when a session
has many monitors. If a check times out, retry the original archive.
The worker verifies which monitors it has already retired and continues
with the remaining ones.

A threadless session can retain its verified shell until tracking is saved.
Archive preparation checks for conversations before stopping registered
services. The executor verifies the session again under the lifecycle locks
and checks its journal before removing worktrees. If preparation fails, the
worktrees remain intact. Archive checks the original work directory again
after removing worktrees and saving tracking. If that check fails, retry the
same archive to finish retirement from the saved journal. Closing the terminal
that started the archive does not interrupt completion.

Git-registered checkouts beneath the exact session group belong to canonical bare
repositories or the shared workspace repository. Explicit archival pins their
committed heads under `refs/dev-session-archives/` and removes the checkouts,
including staged, unstaged, untracked and ignored files. Commit changes before
archiving if they must survive. Branches remain available. A small schema-3
inventory records repository, checkout, branch and committed head for revival;
there are no file or index snapshots. Revival recreates a clean checkout at that
head, attaching an unchanged branch or using a detached head if the branch moved.

Tracking retains Markdown files and portal.yml manifests. Other files and their
artifact registrations are removed before a fresh operation seals its tracking
checksum. Existing sealed operations keep their original contents and policy.

### Predecessor file-snapshot archives

The following file/index capture behavior applies only to inventories written
by predecessor packages and their interrupted operations.

Git-registered checkouts beneath the exact session group belong to canonical bare
repositories or the shared workspace repository. This includes nested containers
and detached or locked checkouts. Explicit archival does not fetch, compare published heads,
require merged work or require clean checkouts. It pins checkout heads and index
objects under `refs/dev-session-archives/`, then saves working files and index and
operation state in private `archived-worktrees/` storage. A clean checkout with
no untracked or ignored entries uses retained Git objects instead of a file copy;
its saved permissions also preserve empty directories. Other checkouts use a full
file snapshot. Git reconstruction requires raw file bytes to match retained blobs;
file types must also match the Git tree. Filtered or converted content and regular
files representing Git symlinks keep a full snapshot. Staged, unstaged,
untracked, ignored and binary contents survive. Captures are synced and checked
against the source before forced Git removal. Git recovery checks every retained
tree and file object, including its raw object hash, before removal. Branches are retained.

Wrong repository ownership, symlinked checkout paths, conflicting operation
identities and changed recovery contents still refuse destructive cleanup.
Stop external editors and builds before archival: session locks cannot stop an
unmanaged writer. A failed filesystem copy or removal leaves the operation
retryable with its recovery contents retained.

### Journals and revival

The portal can discover an archive started by the CLI. Its status receipt keeps
the journal's captured tracking target rather than a browser confirmation target.
Native retirement validates that target with the same original journal, retained
root and immutable journal evidence, including after tracking moves to `archive/`.
Monitor shutdown retains the original CLI binding and inherited exclusive session
lock. A discovered status receipt does not become a browser confirmation. After
tracking moves, the CLI supplies the same directory identity at its original
`work/` location; the monitor helper checks it against the journal and any saved
observer binding, including when the session has no observer records.

Codex archives use schema-4 journals and schema-3 cleanup sidecars. Pi archives
use schema-5 journals and schema-4 cleanup sidecars, which retain the exact Pi
session, runtime and member capture. Their `tracking_saved` phase proves a durable
local tracking transition; Git synchronization runs separately. Schema-2/3 archive
journals keep their commit prerequisite. Recovery inventories accept predecessor
schemas 1 and 2, whose records distinguish Git reconstruction from full copies,
and committed-only schema 3. Finalized Codex manifests use schema 3; Pi manifests
retain schema 4 or 5 and their backend identity, with paired archive-operation
and finalization fields. The manifest's `archive_operation_id` selects private
recovery without exposing local storage paths. A registration with no available
local head stays recorded without an invented final SHA. Existing schema-2
complete/abandoned journals keep their saved policy on retry.

Codex revival uses schema-5 journals; Pi revival uses schema 6 and freezes its
one successor request before launch. Both use the same local tracking milestone.
Older schema-3/4 journals retain synchronous bookkeeping. Before starting the
retained conversation, revival recreates each saved checkout. Schema-3 inventories restore
committed content only; predecessor inventories restore their saved files and Git
index. An unchanged retained branch is attached again; an advanced or missing
branch produces a detached checkout at the saved head without resetting a shared
ref. Restoration has private intent and completion receipts and can resume after
interruption. New manifests and journals require this capable executor; finish
pending operations before switching packages. Older archives keep their previous
revival behavior and do not gain worktree snapshots.
Once a restoration completion receipt exists, retry cannot replace the checkout
again. It removes a leftover intent when the contents still match, and refuses
if the operator has since changed them.
An incomplete Git restore reconstructs raw file bytes on retry before applying
saved permissions and index state. Checkout filters and line-ending settings do
not change those saved bytes.

## Registered temporary service cleanup

The [service launcher](dev-sessions.md#temporary-services) registers temporary
systemd user services separately from tracking and worktrees. Archive cleanup
stops the complete registered set before tracking pruning or checkout removal.
Deletion uses the same verifier before its first file removal. This guarantee
covers registered services and their cgroup descendants. Unregistered services
remain outside the inventory and add no new lifecycle requirement.

Service state has three schema-1 records:

| Record | Location and purpose |
| --- | --- |
| First-registration marker | `worktrees/.locks/SLUG.services-registration.json` binds the registry UUID to the exact workspace, tracking directory and retained root. |
| Private registry | `session-services/WORKSPACE-ID/SLUG.json` below the user state root retains every launch intent, native ownership, expected cgroup placement and retirement proof. |
| Cleanup prelude | `worktrees/.locks/SLUG.services-cleanup.json` freezes the resource set and binds cleanup to the accepted archive/delete operation ID and policy. |

The first launch publishes an `initializing` marker, then the registry and launch
intent, then a `ready` marker before asking systemd to start the service. An interrupted
initialization can finish under the same identity because `initializing` forbids
a launch attempt. A missing registry after `ready`, an orphan registry, corrupt
state or changed session identity blocks destructive cleanup. Do not remove a
marker or reconstruct an empty registry to bypass the check. The marker records
registration only; it makes no claim about other services.

The launcher reads the user manager's cgroup root and records the generated
unit's expected path beneath `app.slice` before launch. A nonempty observed
ControlGroup must match that path. This permits empty/absent cgroup proof after
a fast exit, while an unobserved, uncertain launch remains unresolved. Cleanup
also requires the exact unit Description and InvocationID, settled native jobs,
a terminal unit state and recursive cgroup emptiness. A successful stop command,
absent MainPID or failed unit state alone does not permit file removal. Cleanup
resets only the registered failed unit and verifies its transient state unloads.
Transport failures, changed identity, lingering descendants and timeouts retain
the registration and block removal.

Fresh archival writes its prelude before the first service stop and before
tracking pruning. After verified retirement, it publishes the ordinary archive
journal and cleanup sidecar with the same operation ID, then removes the prelude.
Deletion uses its existing removal journal's ID. Both records can coexist after
an interruption only when their identities and policy agree. Deletion retains
its existing authorized `--force` upgrade on retry; force cannot bypass service
shutdown proof. A prelude alone reserves the session against new launches and
conflicting lifecycle/package operations. The enabled automatic worker retains
ownership of its original operation and keeps the usual inactivity and hold rules.

When the owning package pins an automatic archive companion, a selected managed
worker's public command routes service commands to the owning package. An admitted
scan keeps the selected runtime and runs through the pinned companion. Packages
without the companion use the original command routing. Existing service locks
and saved cleanup continue to govern the operation. The companion leaves a
private `0700` directory alone and repairs incorrect modes. An older absolute
command path uses that package's writer.

Retry the original archive or delete command with its saved mode. Cleanup
preserves verified partial progress and never launches a replacement. Status
reads show the pending operation without advancing it. Old archive journals keep
their original schemas, sealed tracking and recovery policy; their retry checks
registered services before any remaining deletion and does not rerun an older
tracking prune. Files removed by a predecessor executor cannot be protected
retroactively.

Archival retains the marker and retired registry. Revival preserves them, starts
no service and allocates fresh resource IDs for subsequent launches. Successful
deletion transfers both records into its existing private removal recovery
directory before clearing active ownership. The transfer keeps durable copies
through an interruption. Retired units are historical evidence; readers do not
probe their names. Every retained registration, including an empty or fully
retired registry, requires package support for `sessionServicesStateSchema: 1`
and `sessionServicesLifecyclePolicy: 1`. An incapable predecessor could leave
that metadata behind when deleting the session. A capable normal deletion
preserves it in removal recovery and clears the active registration. Sessions
that never registered services have no added capability requirement. Pending
cleanup blocks a package transition. Recover with a capable package instead of
discarding evidence.

## Read-only generated directories

Archive cleanup temporarily adds owner-write permission to readable, searchable
session-owned directories when needed to delete their contents. This covers
tracking artifacts, worktree caches and the session's worktree containers.
Regular file permissions do not need to change. Symlinks are never followed;
shared parent directories and canonical Git repositories are not made writable.
Directories owned by another user must already permit deletion, and inaccessible
directories still need operator attention. The tracking root must remain writable
for lifecycle record updates. Preflight only observes permissions.

Surviving directories regain their original permissions on success or an ordinary
failure. A terminated legacy cleanup may leave owner-write enabled in its source
checkout. Retry verifies the saved recovery snapshot, reverses only that addition
using its original directory modes, and repeats the existing content and identity
proofs. It never changes saved snapshot permissions or accepts other content or
mode changes. Actual chmod and removal failures remain errors with the affected
path; rerun the ordinary archive command after resolving their cause.

## Completion and abandoned cleanup

Strict completion discovers the same canonical checkout inventory and requires
clean worktrees. Every registration proves its exact local and origin feature head
against its own `default_branch`, the integration target. One repository may have
registrations targeting both master and a release branch. Auxiliary checkouts
select a recorded target containing their exact head, preferring origin/HEAD when
it is among those targets. An attached target checkout uses that target only.
When no target is registered, origin/HEAD supplies the fallback.

Additional feature branches need publication and ancestry proof without an
invented initial-base exception. Target checkouts may lag their fetched target.
Abandoned archival skips publication and merge proof but requires an existing
shared branch, tag or origin tracking ref to retain detached commits. These two
policies use non-force removal and create no recovery snapshots.

Record checksums cover paths, entry types, file contents and symlink targets.
Permission changes alone do not change the recorded content. Archival and revival
retain the files through ordinary moves and Git tracking. They accept checksums
from existing mode-sensitive journals as exact legacy proofs without rewriting
their evidence. Those journals still require their recorded modes; resolve an
existing mismatch before retrying. Newly created operations use content-only
checksums and require an executor with this support. Finish pending operations
before changing the selected workspace package.

The registered coordination workspace's shared `master` branch can advance
through tracking commits, including the archive's own commit. Its sealed final
head stays unchanged and must remain an ancestor of local `master`. Complete
archival also requires it merged into current origin `master`; abandoned archival
keeps its publication exemption. This exception requires the exact workspace Git
common directory; other repositories, feature branches and auxiliary checkouts
keep their existing head checks.

Before cleanup, the operation records checkout, Git administration, common
repository and container identities, exact heads and selected retention refs in
a sealed inventory. Cleanup checks the full inventory, tracking and retained
heads before removal, after Git removes the checkouts and after it removes
the empty containers. It verifies each checkout and its retention proof
again immediately before removal. If cleanup stops before it records a
batch of removals, retry the same archive. The retry checks each missing
path and its Git registration before it records progress.
Completion and abandoned cleanup use non-force `git worktree remove` and `rmdir` for verified empty
containers. Stop external writers first; helper locks do not serialize arbitrary
Git commands, editors or native clients.

Archive, delete and revive retain a shared package transition lock, then acquire
the creation lock and exclusive session lock in that order. Confirmed requests
wait for session access and recheck their target and operation ownership after
acquisition. Revival keeps this policy when starting its retained runtime and
reacquiring locks. Different sessions can proceed while package switches and
recovery retain the exclusive transition lock. For operations with a deadline,
lock waits count toward that deadline. Archive has no total wall-clock deadline.

The portal shows “Waiting for session access” while an archive waits. Its
supervised worker and accepted receipt remain the same across portal restarts;
waiting does not create a lifecycle journal or authorize another attempt.
Conversation mutations retain a shared session lock until completion. Portal
lifecycle execution does not hold a conversation mutex while waiting for the
exclusive session lock, so an existing mutation can finish and release access.

Successful local archive completion also releases the session's machine
reservations. Interrupted archives retain their reservations until the same
operation finishes. Running or uncertain coordinated deployments must settle
before archival starts. Queued jobs are canceled and remain canceled after
revival; deployment history and recovery artifacts are retained.

Automatic scans skip busy sessions and preserve their cached inactivity evidence.
They recheck eligibility on a later scan. A busy lock is not a failed activity or
merge proof. Other session writers retain their existing contention policy.
Managed browser archives run in independent `workspace-archive-RECEIPT-ATTEMPT`
user services. The unit identity must match the retained portal authorization.
Portal restart reconciles the unit instead of starting another worker. Private
progress records are presentation only; the lifecycle journal remains authority.
An inactive unit with a queued start job is still running from the portal's
perspective. An inactive unit without that job is terminal, including a worker
cancelled before its executable started.
Portal receipt schema 2 stores finish time separately from journal progress and
continues to read schema 1.

The portal's archive CLI dispatch passes the resolved session and operation ID
to the worker authorization check. A worker must belong to the exact service
named by the saved receipt, including its attempt number. This authorization is
specific to archive; delete and revive continue to require the portal service.
An authorization refusal occurs before archive journal creation or cleanup.
Retrying an unchanged package cannot fix a dispatch error. Preserve its portal
receipt, deploy a corrected package, and use the ordinary Retry action.
A completed receipt may retain evidence that its journal previously existed.
That historical evidence does not block a new confirmation once fresh inspection
finds no pending journal. Failed or paused receipts still require recovery.

Local tracking receipts live under private `tracking-sync/` state. An archive
receipt binds its operation and exact tracking digest before runtime retirement.
Local-first archival accepts valid tracking files that have never been committed,
including partially committed tracking. This applies to explicit archival and
every automatic tier. Automatic archival still requires its normal inactivity,
hold, ownership, cleanliness, publication and merge proofs. The local receipt makes the transition durable while Git bookkeeping is
pending. Older synchronous journals retain their saved
commit requirements.

CLI and automatic archive executors check conversation readiness before writing
their journal. These read-only helpers inherit the executor's exclusive session
lock; they do not require a browser receipt. If a browser receipt exists, it must
still match the operation. Native retirement continues to require its accepted
journal phase.
The per-workspace retry timer commits only owned paths under the existing shared
tracking lock. Each attempt has a 60-second deadline covering lock waits, fetches
and hooks; fetches also retain their 30-second limit. Timed-out commands receive
a five-second termination grace. Owned-index cleanup has a separate ten-second
command timeout. Hooks are not bypassed. Failed attempts retain their error and
backoff and release lifecycle locks. Revival coalesces the receipt under the
session lock; deletion removes it after its own transition finishes. Sensitive
sessions do not enqueue Git tracking.

Committed-only inventories require `archiveRecoveryPolicy: 3`; this reader
also supports predecessor inventories. New capture and receipt formats require
the matching `archiveRecoveryPolicy`,
`trackingSyncPolicy` and `archiveExecutionPolicy` runtime capabilities. Package
selection and activation refuse a target that cannot read retained state. Keep
recovery and receipts when recovering forward; do not remove them to select an
older package.

Tracking commits cooperate through `dev-session-tracking.lock` in the shared
Git common directory. Fetches occur before that short lock; each waiter then
rechecks master, cached origin ancestry, current HEAD and owned staged paths.
Normal hooks, owned-path failure cleanup and post-commit proof stay inside it,
preserving unrelated index and working-tree changes. This does not serialize
arbitrary operator Git commands.

## Retrying an interrupted operation

Run the same installed `dev-session archive SLUG --as-is` command again. Include
`--abandoned` only when it matches the recorded mode. Keep both the ordinary
journal and its private `SLUG.archive-cleanup.json` sidecar under
`worktrees/.locks/`. Their immutable operation identity, root, tracking digest
and timestamp must agree. Never remove receipts to bypass a refusal.

Marked Codex operations also retain an immutable `codex_targets` capture. The
manifest root and roster IDs remain the logical owners; the capture names their
accepted native root and member targets. Archive and revive require real native
IDs. Deletion alone permits a paired null member reservation after proving the
original non-fork session is still creating, with both initial-goal flags
explicitly false and no attempted member bootstrap or retirement. Missing flags
do not establish this exception. Null reservations never cause native discovery
or dispatch. Pi and legacy operations retain their existing formats and rules.

Before retiring the captured root, archive and deletion also retire predecessor
conversations retained by provider switches. Sealed switch history identifies
those conversations for the lead and captured members, including intermediate
switches. The command verifies their native directory and project identities
under the lifecycle locks. Explicit archival preserves their queued prompts and
pauses active work; ordinary archival requires them to be idle. An interrupted
operation checks which predecessors are already archived and continues through
the original journal. Conversations outside the verified history still cause
the root's directory-ambiguity check to refuse retirement.

The browser receipt, CLI input, prelude, cleanup sidecar, journal and removal
metadata must agree on capture presence and contents. An accepted operation with
no capture remains legacy; retry cannot recapture today's route. Sidecar-only or
pending-removal owners block fresh browser acceptance until their original
command restores the operation. A genuinely empty pre-marker removal directory
does not establish an accepted owner.

An original worker failure can be saved before a journal exists, including after
the source moves or disappears. This bookkeeping preserves its receipt, attempt,
options and targets and grants no execution or completion permission. Completed
deletion without live tracking or a journal requires one exact retained removal
candidate to prove the operation, time, original root and optional capture from
the same retained manifest. Missing or conflicting proof leaves recovery held.

If the portal starts while deletion is in progress, it can defer recovery of a
session created with attachments. Other sessions remain available. Finish the
original Delete operation first. If upload collection is still waiting, restart
the portal with all other portal writers stopped so it can verify the completed
deletion. Keep the original receipt and recovery files until verification
succeeds.

The command writes the sidecar before the ordinary journal. An interruption
between those writes leaves a prepared intent. The matching archive command
repeats the normal confirmation and preflight, verifies the exact source tracking and sealed
inventory, then publishes the original journal. Other mutations and package
transitions remain blocked until that retry completes.

If Git removal succeeded before its progress write, retry accepts the checkout
only after proving both the path and Git registration absent. A recreated path,
even at the same HEAD, is refused. Retention proof continues after removal: a
deleted or rewound ref that no longer reaches the sealed commit blocks recovery.

Git can reuse a removed worktree's internal administration name for a new
checkout. Recovery checks that the reciprocal Git pointers and registration
identify a checkout outside the archived session in the same common repository.
The administration directory must have a different identity. If the filesystem
also reused its inode, recovery requires recorded removal of the old checkout
and a distinct checkout directory identity. The check leaves the replacement's
files, Git state and runtime untouched.
An unverified or dangling administration directory still blocks recovery.

After the final journal phase, the command marks the sidecar complete before
removing the journal. If interruption leaves only that completed receipt, retry
proves the committed archive and retained conversation/team/runtime retirement
before clearing it. It does not start another archive or repeat the tracking
commit. A prepared intent with moved or changed source tracking is refused.

## Legacy archive recovery without a cleanup sidecar

The temporary compatibility adapter accepts valid schema-2 journals written
before sidecar support. Before the tracking move, it retains the old immediate,
attached checkout layout and known manifest obligations. It does not adopt new
nested, detached or unregistered checkouts into that operation. Later phases
retain the existing exact tracking-tree, head and conversation checks.

New operations always create a sidecar, including an empty cleanup inventory.
Finish pending cleanup through the selected capable executor before switching
packages. An older executor that does not understand the sidecar is unsupported;
the narrow candidate recovery that delegates to a selected predecessor refuses
such an operation.

Generic lifecycle maintainers own the old no-sidecar adapter. Remove it only after
an explicit inventory proves there are no unfinished dependent journals or
intents and no supported predecessor operation, retained package or upgrade
recovery path can create another. A successful rollout or an elapsed date does
not satisfy that gate. Schema-2 journals themselves remain a supported format.

## Retained conversations and selected-executor recovery

Strict completion and abandoned archival verify the exact retained root and every nonremoved member
before publishing its operation, at cleanup, and at conversation retirement.
Active same-directory discovery must match the retained set, even when the root
is already archived. Discovery includes native subagents, exec/App Server and
unknown-source threads as well as interactive conversations. The shared discovery
owner combines saved lists with complete public loaded-ID enumeration and exact
metadata-only reads. The positive retained active-set query uses the App Server
state database index to avoid a saved-rollout scan; loaded discovery remains
independent. Threadless absence uses the separate negative proof below.
The final retirement lookup uses the index only after exact root proof.
A newly loaded thread need not have a saved row, rollout or turn.
Exact retained fresh identities can be loaded-only; unknown same-CWD
identities block, and positively verified unrelated CWDs do not. Failed metadata
reads, disappearance or contradictory saved/loaded identity make the sample
unknown. The native loaded manager omits internal sessions; its absence is never
an archived-idle proof for another source. Pending creation,
replacement or removal, unmaterialized members, active turns, requests, runnable
queued input or unresolved submissions block progress.

For an already archived retained `vscode` conversation, the selected 0.160.0
authority must positively prove the exact archived identity and `notLoaded`
metadata status, absence from every public loaded-thread page, empty or terminal
latest-turn history, no known requests and resolved submissions. It repeats the
turn, metadata, file and loaded-thread proofs after those reads. Any loaded
archived identity remains a blocker, even if idle; this absence proof does not
apply to internal or other sources. Active and fresh conversations keep the
ordinary queue-emptiness check.

The selected native queue API refuses cold archived conversations. Archive can
retain dormant queue rows, so archived proof establishes no currently runnable
input without reading or clearing that storage. Later explicit resume, including
collaboration resume without unarchive, can make those rows runnable. Stop
external writers first. These checks sample current state; native clients can
load a thread between checks or afterward.

After tracking is committed, archival reconciles and archives retained members,
proves every nonremoved member archived with resolved submissions, then retires
the root through the ordinary thread executor. It never recycles, adopts,
recreates or forces a conversation. Partial member or root acknowledgements
leave the normal journal retryable. Exact metadata and archived-rollout proof
reconcile work already completed before an interruption.

For a supported old no-sidecar journal paused at `tracking_committed`, use the
candidate recovery command documented in the [session guide](dev-sessions.md).
The candidate must match the supplied source and selected runtime contract.
It validates the selected executable's actual version and generated protocol
contract, including compatible 0.160.0, without selecting a different profile
or Codex. An active idle root and an archived root are both supported after the
same retained-set proof. Recovery archives and proves members before invoking
the selected ordinary lifecycle executor with only its portal helper replaced.
The schema-2 journal, exact tracking/head/root proof, profile token and normal
transition/session locks remain authoritative.

For schema-4 local-first journals with schema-3 cleanup sidecars, the same
candidate recovery command can finish an archive whose tracking has moved and
whose checkout and container removals are all recorded. It verifies the exact
journal, sealed inventory, retained heads and archived tracking under the normal
session locks. The candidate's ordinary archive executor then completes the
saved operation, including conversation and runtime retirement. Its generation
check remains bound to the selected predecessor while the host holds the
transition lock. The profile and Codex executable remain selected throughout.
Native helper generation checks use the explicitly verified candidate executor;
the CLI's host-profile arguments continue to validate the selected predecessor.
The host lends its held transition descriptor to the candidate CLI. Communication
cleanup uses the selected predecessor helper with that invocation proof; native
archive work uses the verified candidate. The child preserves the parent's lock.
This path cannot start an archive or remove a remaining checkout; resume those
operations with their ordinary capable executor.
If interruption leaves only the completed schema-3 cleanup receipt, candidate
recovery reconstructs its exact final journal identity through the cleanup
owner, revalidates the saved state and finishes the ordinary receipt cleanup.
An incomplete receipt without its journal remains a refusal.

## Package changes with retained snajpagent sessions

A workspace can explicitly pair its selected runtime profile with a serving
package for new managed Snajpagent launches. The selected profile still owns
the host generation, transition token and workspace registration. The paired
command checks its installed executable, portal unit and product CLI link.
Under the existing lifecycle locks it joins the creation receipt, retained
binding, original host request and registered package root. The retained writer
package supplies the catalog, native executable and lifecycle capabilities.
Archive and Delete resume the original operation, and Revive retains that
writer package across repeated resumes. CLI Attach and worktree commands use
the same package selection.

Browser Archive keeps its supervised worker and existing operation receipt.
Ordinary commands use the selected profile. Closing fresh intake leaves a
valid pair available for retained workers. Keep both package roots and the
pair in place while any reservation, session, archive or journal needs them.
A changed profile or pair, missing package root or inconsistent custody holds
the operation before it can act.

A selected viewer can declare a distinct `recoveryPackage` for the
supervisor of a linked managed recovery. The explicit viewer CLI uses its
own managed Attach helper with the original profile and transition lock.
The primary remains the package for fresh New. Keep the original launch
package and the recovery package rooted through active, stopped and
interrupted recoveries. A released recovery needs both package identities
and its verified handback under the existing retained authority.
Attach and Stop check retained ownership before using the recovered
supervisor. Stop ends the current turn. The recovery-only package can
reconnect the room while the recovered workers are running. It cannot shut
down the team for Archive, revive it or perform a cold restart. If a worker
exits or the host reboots, the team can remain offline. Keep the saved work,
journals and both package roots intact. The verified chain identifies the
original launch, each linked recovery and the current owner. Paired writer
release checks both the viewer and the recovery package in the same inventory
scan.

A qualified lasting recovery pair can resume a released Full team after a
host reboot. It checks every stopped writer at the saved journal boundary.
The saved Room records whether it should rejoin. The viewer waits for the
new supervisor to confirm the current Room and for the workers to enter
RUN before restoring access. Older readers hold the operation if they
cannot verify the linked recovery records or the protected journal interval.
Keep the matched viewer, reader and package roots available.

For plain Send on a recovered fixed-provider Full lead, the paired native
writer can answer the passive timer readiness check after the current Room
is in RUN. This check uses the exact current lead and journal boundary and
requires an idle lead with no pending timers.

On a paired portal, managed leads on qualified writers can receive files
through Send and, during a turn, through Steer now. Closing fresh intake
preserves Send for retained leads. New accepts files when the selected
writer has upload and recovery permissions and supports file continuity.
Existing file recovery and downloads use their own grants and the
original saved claim.

Delete verifies that the original managed owner has stopped, then moves
the session’s tracking data and private selectors into removal recovery.
A retry continues the same removal. The instance, its original package
root and workspace-wide delivery claims remain available. The workspace
refuses incompatible package switches and blocks unregistration if it
cannot verify that removal is safe.

The managed removal record binds Delete to the original tracking directory,
the native receipt, and the private selectors before shutdown is issued.
For archived tracking, Delete rechecks the completed archive drain and sealed
journal. For active tracking, it uses the original closed and idle owner.
Force permits dirty worktree removal under the ordinary rules. The native
owner still needs to pass the same shutdown checks.

For a managed session with only the lead, Archive and Delete save the operation,
then revoke Communication for that lead before stopping the host. Pending
messages are canceled only if delivery has not been captured. The original
delivery claims and receipts remain available. If a delivery outcome is
uncertain, recovery checks the original owner for a receipt. It cannot proceed
without proof and never resends the message. After Revive, you must approve the
pair again.

For a managed Full Team, Archive and active Delete fence the room generation
and require the original supervisor to acknowledge closure of the host and
each peer link. If the supervisor asks for more time, the command retries
the same room release within its original deadline. An uncertain reply
still requires recovery. The portal can read the archived team through
its original writer while the installed pairing remains valid.

Archive and active Delete verify and seal the lead and every saved role in
preset order. An idle peer can have only its authenticated startup and passive
IRC records. Its protected history can be empty, and its startup proof still
binds the exact stopped journal and saved role context. An incomplete startup,
substituted writer, or uncertain closure holds the operation for recovery.

Revive restores that same set of writers and contexts in a held state. The
matching successor supervisor must join the complete room and acknowledge
release before Revive completes. Recovery uses the same successor and room
authority after an interrupted acknowledgment. Work and messages from the old
room are never replayed.

For sessions started on a Codex subscription, Archive keeps the original
provider and Daybreak choice. Protected History can still open a verified,
sealed journal after the original login changes. Revive requires the
original subscription credential revision and the currently authorized
provider settings. For a Full team, every stopped worker must have a
recovery point tied to that same credential revision.

For Full leads with editable model and reasoning settings, the stopped
journal records the last saved selection. Revive checks the selection history
against the original provider profile and the stopped journal. If a retained
session or reservation uses this feature, the candidate package must support
Full lead selection.

The host checks each registered workspace before package selection and checks
the selected workspace before unregistering it. Verified absence permits the
ordinary host checks. Forward recovery with retained sessions requires paired
read mode, an unchanged maintenance setting, and matching inventory results
from the selected and candidate packages under the exclusive transition lock.

The running `workspace-host` uses its own `pi-team-preflight` reader. This
check still reads retained Archive records after Revive. To read managed team
records larger than 64 KiB before selection, run the verified candidate
through the supported candidate entry. Passing a target path alone only
supplies compatibility metadata. A paired portal update leaves the selected
profile in place. Forward recovery still requires both the selected and
candidate inventory readers to agree. If either reader refuses a record,
keep both packages and the journals and resolve the incompatibility before
switching.

Each retained session needs its completed archive drain, the exact stopped
journal, and its original app root with the qualified native executable.
Both packages must use the original app for a retained Team or an archived
Solo session that started on Codex subscription. Existing Solo archives keep
their original format. A completed Solo New archive in that format can cross
a qualified app and native executable change when both package readers prove
the same stopped inventory. The archive keeps its original shutdown and
resumability proof. Protected History and explicit archived Delete still
verify the original stopped journal using the
original app. Revive requires that app to be selected. Keep the original app
and its roots. Reselecting the original app requires a fresh forward switch
and agreement from both inventory readers. An original reader that requires
native equality will refuse a direct return from a different native.

The inventory verifies the identity and permissions of the portal workspace
directory and checks each managed entry it reads or expects to be absent.
Activity and notification updates in that directory can proceed during the
scan. Older Team writers can reapply the existing permissions to the roster
directory during the scan. A changed roster directory modification time or
a change to an inventoried entry still prevents verification.

An interrupted setup can leave untouched tracking templates and an empty
worktree group, or a valid nonarchived privacy marker and an existing checkout
without tracking. The inventory leaves these files in place. It can verify
managed state is absent only when the complete scan finds no competing managed
or lifecycle evidence for these records. This check grants no session ownership
or recovery authority.

Unregistration separately verifies completed removal and stopped custody
for every retained instance. These reads leave the recovery files available.
Each stopped inventory scan has a finite deadline that covers all of its
archive and removal proofs. The time needed grows with the retained set.
An expired scan leaves custody unverified and holds the operation.

A compatible host passes its held exclusive transition lock to the selected
package. The selected package checks that lock and rescans the inventory.
While activation waits for services, it keeps the pending Codex target locked.
If another switch or reconciliation needs that target, retry it after the current
activation exits. Once the wait ends, the host verifies the selected profile,
the workspace registrations and the original pending target. It checks the
inventory again before clearing the target. If this check fails, the selected
package and the original pending record remain available for forward recovery.

The pending-only timer, resume command and maintenance startup recovery check
the inventory before acting on a pending target. When a package is selected, the
host checks every workspace in the proposed registry before saving a
registration change. Rollback remains unavailable.

The first upgrade from a host that cannot pass this lock requires an exact,
supported package pair. The candidate must own a synchronous switch with the
required machine claim, unchanged Codex registration, no Codex restart and no
maintenance handoff. On eligible pairs the entry is
`nix run .#workspace-host -- switch --source "$PWD" --from-candidate` from
the reviewed composed source. A prepared artifact and a queued activation
do not qualify for this first upgrade.

With `codexAutomaticGoals` enabled, a package change under live-package
policy 4 requires a Codex restart even when the binary and registration
arguments stay the same. Crossing the policy 5 boundary in either
direction also requires a restart. In either case, use a separately
reviewed upgrade path if the source host cannot pass the transition lock.

When both packages support policy 5, Codex can keep running if the
binary, launch marker and registration meet the
[live-update requirements](workspace-updates.md). The first-upgrade
and lock requirements above still apply.

If selection has already started, retain the selected generation and its
pending state for forward recovery.

## Recovering a terminal Pi deletion before a package switch

An unfinished deletion blocks package selection. If the selected executor cannot
finish an already journaled Pi deletion, use a reviewed candidate that can resume
that original operation:

```sh
/path/to/candidate/bin/workspace-host recover-delete \
  --source /path/to/exact/source --workspace NAME --session SLUG \
  --operation-id ORIGINAL_ID
```

`ORIGINAL_ID` is the saved removal journal's operation ID, not the browser receipt
ID. The source must build the exact candidate running the command. Recovery
requires the owning machine claim, the unchanged selected profile and native
executable, and matching runtime contracts. The selected package and services
remain in place throughout recovery.

This entry accepts only an existing schema-2 Pi removal with verified terminal
runtime shutdown and descendant drain, a sealed worktree inventory, and every
checkout removal already recorded. It rechecks the original target, capture,
operation ID and force policy under the normal transition and session locks.
It cannot start a deletion, remove a remaining checkout or make an uncertain
runtime terminal. Other unfinished-operation and package-switch checks still
apply.

The ordinary deletion executor resumes the saved phase. Durable selectors that
already moved stay in private recovery. It validates and retires the exact live
runtime authority through its lifecycle owner; it does not rename that ephemeral
file across filesystems. The original capture retains the authority identity and
digest. Any retained authority copy from an earlier attempt is checked and kept.
Changed authority, conflicting selector contents or missing terminal proof stop
recovery without changing the saved operation.

After interruption, repeat the command with the same source, session and original
operation ID. A completed replay requires exact completed-removal evidence;
absence of the session directory alone is insufficient. Keep the private recovery
records. The command does not update the browser operation receipt. Opening the
original operation, or reading `GET /api/sessions/SLUG/operation`, reconciles that
receipt only when completed removal matches its original journal ID and start
time. Verify that original receipt reports completion. Once the removal journal
is complete, use the ordinary forward package switch with its normal preflights.

## Deleting a failed direct creation before a package switch

A failed direct creation can block package selection when the selected
executor cannot finish its deletion. Use the candidate's public recovery entry
only after authorizing deletion of that exact session:

```sh
/path/to/candidate/bin/workspace-host recover-failed-creation-delete \
  --source /path/to/exact/source --workspace NAME --session SLUG \
  --request-id UUID
```

The supplied source must build the same candidate package that runs this
command. That candidate must differ from the selected package. During deletion,
the command holds the package transition lock and verifies the selected profile
token, native executable and protocol. Ordinary deletion still asks for
confirmation, checks resource ownership and records its lifecycle journal.
The selected profile and services stay in place.

The runtime contracts must match exactly, with one exception: a candidate
declaring `turnRetrySessionPolicy: 1` may recover a predecessor that omits this
field. Both may also declare `1`. Any other difference blocks recovery.

Recovery requires the exact failed new-session request, direct team snapshot,
retained root and roster. The creating manifest must explicitly record both
`initial_goal_attempted: false` and `initial_goal_sent: false`. An interrupted
terminal-start journal belongs to this creation only when its slug and tmux
identity match the creating CLI journal and retained runtime identity.
Other start, fork or lifecycle conflicts remain blockers.

A failed direct creation can leave its exact managed terminal before runtime
authority is published. If authority is absent and that terminal is present,
the ordinary deletion owner revalidates the failed-creation context, terminal
ID, workspace, sockets, client version and original creation nonce under its
existing locks. It publishes the ordinary authority with state `creating`,
then applies the unchanged trust and deletion checks. It does not replace an
existing authority, create one without a terminal, or mark creation ready.
After interruption, the same authority remains available to ordinary recovery.

The ordinary deletion owner repeats these checks under its existing locks.
After preflight and root quiescence, it durably records `thread_retiring` and
atomically moves the unchanged start journal to private recovery as `start.json`.
It then performs normal member and root retirement. For a member whose start
outcome is unknown, the preserved roster retains its project and attempted-start
provenance. This does not prove that the native thread is absent or remove its
project. Private recovery retains the start, creation, team and tracking records.

Root retirement first proves the recorded thread's archive state. If it is
not archived and the index has no candidate, retirement also checks loaded
threads and their metadata. The original root must be the only thread matching
the session directory and source policy. Missing, ambiguous or changing
identities still block removal. When both discovery paths omit the root,
retirement requires positive proof of the original persisted, non-ephemeral
`vscode` root with an empty preview and exact `notLoaded` status. Its canonical
active rollout must be a regular materialized file; metadata and file identity
must remain stable through history, terminal-turn idle and resolved-submission
checks. Discovery absence alone never permits archival, and force does not
bypass this identity proof. Attempt records are cleared only after successful
archival or positive proof that the root is already archived.

After interruption, repeat the command with the same source, session and
request ID. It validates the original removal operation and private recovery
when tracking has moved. Missing or conflicting provenance blocks recovery.
Completed removal evidence makes an exact replay a no-op while the failed
receipt remains available. A missing target alone never proves completion.

After the command returns and releases the transition lock, reconcile the
original request through the selected portal's ordinary
`GET /api/session-creations/UUID`. This status request can retire the failed
creation receipt after proving completed deletion. Do not invoke creation retry
or start another session. If reconciliation cannot prove completed deletion,
stop and retain the receipt and recovery records. After it retires the receipt,
use the normal forward package switch. Its unfinished-operation and capability
checks still apply. A ready replacement is unaffected.

## Threadless conversation absence

Threadless readiness combines fail-closed public indexed queries for unassigned
threads and every native project, fresh saved-rollout scope, complete loaded-ID
metadata and public directory-submission checks before and after discovery.
Project enumeration is repeated to detect membership drift. Explicit project
selectors propagate an unavailable native database instead of accepting an empty
index response. Every query includes active or archived state and all supported
source kinds and providers.

A copied rollout can be missing from the native index. The workspace user
service `workspace-saved-scope@NAME.service` watches both `sessions` and
`archived_sessions` in the selected Codex home. It reads the first
`session_meta` record of each file at startup, with a 1 MiB limit, strict
identity checks and duplicate-key validation. It keeps directory membership
in memory and discards the record. The portal can restart independently.

The CLI, portal and automatic worker ask this service about the original
`work/<slug>` directory before and after native checks. The reader processes
pending file changes before it answers. A move between the two trees for a
different session leaves this check valid. A conversation that uses this
directory blocks archival, even if it has no turns. Directory matches never
authorize the executor to adopt or stop a conversation.

The plain file takes precedence over a compressed sibling. Compressed-only
files and incomplete headers require fresh public metadata for the exact
saved path. Both passes share one minute for these requests. A conflict,
inconsistent metadata or an unreadable file blocks the check. Automatic
observation retains its deadline for the entire check.

### Recover the saved conversation reader

A lost watch, queue overflow or replaced home invalidates the reader.
The service restarts and rebuilds its view. An interrupted observation
cannot continue on a different reader. Preparation waits briefly for the
reader and can be canceled. Once cleanup starts, the executor retries only
the read. If the reader stays unavailable, check the service as the
workspace user. Substitute the registered workspace name for `NAME`.

```sh
systemctl --user status workspace-saved-scope@NAME.service
journalctl --user -u workspace-saved-scope@NAME.service -n 40
```

Check access to the selected home and the user's inotify limits. For
`saved_inventory_changed`, let the files settle. For a conflict, verify
who owns the conversation. Keep the journal and saved conversations intact.
Choose **Retry archive** or repeat the original CLI command.

Use a local Linux filesystem that reports file changes through inotify.
The reader samples changes between checks. It cannot cover writes through
memory mappings or changes made remotely on another host. Keep external
writers stopped during home replacement or restore. Preserve the
[workspace's private native state](workspace-portal.md#user-profile-state)
and restart the reader before allowing archives. The service uses
a private socket tied to the installed package and workspace. Package
activation restarts it. Older packages use their own full scan and need no
data conversion. An unavailable installed reader blocks archival.

## Old automatic observation conversion

Generic lifecycle maintainers own the temporary conversion of schema-1 automatic
observations without a semantic fingerprint version and with root-ID-only
identity. Conversion retains a hold only after positively matching the same
retained root, then starts one fresh semantic baseline. It does not reuse the
old `updatedAt` grace or infer conversation absence from a missing manifest.
Read-only status never performs this conversion.

Remove the adapter only after inventorying active and archived tracking, private
observations and holds, unfinished lifecycle/creation/browser receipts,
retained supported packages and restore/revival paths. Record dependent formats,
counts and replacement paths. Removal requires zero dependent inputs and zero
supported ways to reintroduce them; successful deployment or absence from
`work/` alone is insufficient. Semantic fingerprint version 1 and its typed
continuity/proof distinction remain the normal supported contract.

## Ordinary retained tracking

Ordinary schema-1 tracking may retain the exact root without creation or goal
metadata. It needs explicit repository and artifact lists, complete Codex
provenance, receipt checks and current proof of the root, team, runtime authority
and submissions. Incomplete creation evidence keeps its original recovery path.
Strict completion and abandoned archival require an idle conversation and repeat these proofs. Revival preserves
the exact root, absent creation metadata and unknown historical bases.

Repair unresolved older tracking offline before exposing it to ordinary writers
or automatic archival. New manifestless start/adoption/revival and partial
worktree registration refuse before journal, tracking or runtime mutation.
Accepted predecessor journals retain their exact projections and recovery limits.
A repair cannot certify a browser receipt whose expected journal and owning
success result have both disappeared.

## Compatibility removal inventory

Generic lifecycle maintainers own these temporary readers and predecessor recovery
paths. Inventory active **and archived** tracking, unfinished lifecycle/creation/
revive/browser receipts, private observations/holds, retained supported
package generations, and upgrade/restore/revival paths. Record each input format,
its dependent count and supported replacement path. Removal requires zero
current dependent inputs and zero supported reintroduction paths.

| Temporary input/reader | Dependencies that must be absent before removal |
| --- | --- |
| Old no-sidecar archive recovery | No unfinished predecessor journal/intent and no retained supported executor or upgrade recovery able to create it |
| Unversioned browser targets | No unfinished ctime-derived pre-journal receipt and no supported old portal/import path that can restore it |
| Old automatic observations | No supported unversioned/root-ID-only observation or hold dependency and no old worker/restore path able to write it |

Workspace maintainers own their offline repair tools. Keep such a tool while
unresolved active or archived records, or a supported restoration path, need it.

Do not use a deployment date, successful rollout, or zero active raw
legacy records as the removal gate. Schema-2 archive journals and honest
unknown-base schema-1 manifests remain ordinary permanent formats.
