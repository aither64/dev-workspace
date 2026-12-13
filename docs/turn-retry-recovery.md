# Automatic turn retry recovery

The portal retries new managed turns that fail with the native
`serverOverloaded` or `cyberPolicy` code. Capacity retry also recognizes code
`other` with this exact message:
`stream disconnected before completion: Codex is at capacity, please try again later`.
Other stream errors, changed wording and permanent failure codes do not qualify
through message matching. Native error details and transcript text stay unchanged.
This case uses the existing capacity preference, backoff and execution checks.
It does not replay the original request or retry failures already marked handled.
The
[portal guide](workspace-portal.md#automatic-turn-retries) describes the controls
and schedule. This guide covers durable state, admission and recovery.

## Configured provider and model fallback

An optional package policy can change the provider or model for the
worker whose managed turn failed. It runs in the existing retry worker before
ordinary retry on the same route, including while the browser is closed. Other
workers and the session default keep their selections. The selected destination
remains in effect until a manual change.

Pass `providerFallbackConfig` to `lib.mkPackage` or its package override. The
package validates it and installs `share/dev-workspace/provider-fallback.json`.
Omitting the argument disables new automatic routing. For example, with these
provider IDs in the host catalog:

```nix
providerFallbackConfig = {
  schema = 1;
  maxTransitionsPerChain = 1;
  rules = [{
    id = "cyber-to-subscription-daybreak";
    backend = "codex";
    from.providers = [ "codex-lb" "openai" ];
    on = [ "cyber_policy" ];
    target = {
      provider = "openai";
      model = "gpt-daybreak-blue-latest";
    };
    continue = true;
  }];
};
```

Rules are ordered: the first exact provider/model/category match selects the
target. Optional `from.models` limits a rule to listed exact model IDs. A target
already equal to the current provider and model is skipped. This version permits
one charged transition per logical retry chain. A new independent managed input
can start another chain; repeated failures, notifications, restarts and provider
forks cannot replenish the transition budget. There are no automatic return
switches or alternate targets after a failed preflight.

Only a fresh latest failed turn with the exact native `cyberPolicy` discriminator
normalizes to `cyber_policy`. Exact native `usageLimitExceeded` normalizes to
`usage_exhausted` and needs an explicit rule containing that category. Cyber rules
also require the session's cybersecurity preference; usage rules require its
Capacity and usage preference. Enabling a rule or preference does not revive a
previously consumed terminal failure. `rateLimitExceeded`, HTTP 429, usage
previews, other budget codes, intermediate errors and refusal text do not prove
usage exhaustion. Usage exhaustion never becomes an ordinary same-route capacity
retry. The policy contains provider/model IDs and categories, without endpoints,
credentials, commands or reasoning-effort overrides. Unknown fields, duplicate
rule IDs and invalid budgets are refused.

Fallback captures the failed turn's actual execution effort, including low,
high or xhigh, and validates that unchanged effort against the exact destination
model. Hidden model discovery is scoped to the selected destination provider;
normal model pickers keep their existing filtering. Metadata discovery does not
prove inference entitlement. Missing source effort, unavailable models or
unsupported effort hold the operation before native switch effects. The target's
default effort is never substituted for the captured effort.

The source retry ledger saves one provider-operation identity before asking the
existing one-worker fork transaction to switch. That owner rechecks the exact
source failure, original worker identity, settings, policy and epoch under its
runtime/team locks. The retry worker releases its admission locks before invoking
the provider owner. After preparation, new browser input waits outside the
runtime and team locks until the switch and destination admission finish, then
resolves the current destination. If the request times out, retry its original
message identity; the timeout does not cancel the switch or prove delivery.
Managed CLI/team input also refuses dispatch during that handoff and can be
retried with the same identity. Queue reconciliation and message acknowledgements
do not cancel automatic work. Explicit Stop, a manual selection, changed
configuration and unresolved effects retain their existing fences. Input already
queued before preparation, pending requests and active goals remain ordinary
admission holds.

An unrelated session's switch may advance the workspace selection revision. An
unaccepted fallback revalidates its exact source before refreshing that revision;
an accepted request always retains its original identity and revision.

After the switch commits and settings projections finish, destination admission
requires the exact sealed source-to-child lineage and inherited failed turn.
Reference-backed children need not contain the inherited execution context in
their local rollout: the original source context remains historical evidence and
is checked against the captured source proof. Current destination routing,
model/effort, managed access/instructions, loaded latest failure and ordinary
queue/request/goal/submission fences independently authorize continuation. Missing
or inconsistent evidence holds the selected destination for manual recovery.

The source record becomes ineligible to submit before a fresh destination record
can submit. The destination keeps the chain, deadline, prior charges and consumed
transition, but obtains a new settings proof and submission tuple. It uses the
same fixed continuation instruction and exact receipt reconciliation described
below; it never replays the original prompt or moves an old pending submission
into a child namespace. Lost switch or persistence acknowledgements recover the
original identity. An unknown continuation acknowledgement retains its exact
tuple and cannot produce another send.

Retry activity distinguishes target unavailability, switch waiting/recovery,
and a committed switch whose continuation is held. Stop retrying remains available
for the exact source chain while the provider owner holds its runtime lock. This
control can persist cancellation only; it cannot start work, accelerate the
provider switch or roll back native effects already accepted. A pending or
uncertain provider journal keeps its original recovery identity. A committed
provider selection alone does not establish successful task recovery.

When session retry policy is available, **Settings → Automation** contains separate switches for
capacity and cybersecurity errors. Both apply to the lead and all current and
future retained team members. The conversation notice shows the current or
latest retry chain. Retry now accelerates a scheduled attempt; Stop retrying
stops that chain without changing the session preferences. Dismiss hides only
that result in this browser. The notice appears inside the conversation viewport
and leaves no space when hidden.

## Ownership and persistence

The portal imports retry record schemas 1 and 2 into indexed schema-3 evidence.
The identity and migration marker lives at
`$DEV_WORKSPACES_STATE/turn-retries/<workspace-sha256>/<slug>/<thread-sha256>.json`.
The canonical workspace, retained root, native thread and socket are part of
each record's identity. Records retain the enrollment boundary, legacy preference,
failure watermark, chain, fixed deadline, exact automatic submission identity,
quota timestamps and bounded settings evidence. Instructions and application
context remain private; status responses expose neither.

State, loaded bindings and admission snapshots carry a required nonzero
provenance epoch. Cybersecurity charges carry unique automatic submission UUIDs;
equal timestamps do not make two charges interchangeable. Missing epochs,
anonymous charges and inconsistent pending identities fail closed.

Directories use mode 0700 and records mode 0600. Writers hold the existing
per-thread interprocess admission lock. A sibling `.json.sqlite` database stores
state metadata, indexed admissions and shared immutable settings. SQLite commits
state and evidence changes together. State metadata is limited to 1 MiB and each
settings snapshot to 256 KiB. There is no total admission-count, evidence-byte or
thread-record limit in this store. Session policy has its own bounds below.

A read loads at most 64 snapshots, with indexed lookups for individual IDs and
turn proofs. This is a working batch, not a retention limit. Saves update only
loaded rows, preserve unseen evidence and reject stale database revisions.
Identical settings share one row; removing the last reference removes that row.
Idle observation hints include the database revision, so an input beyond the
loaded batch still invalidates the hint.

Accepted inputs leave the evidence store only after exact native history identifies
their client ID and text digest. Compaction folds them in native chronological
order into one proof for the current turn: the managed binding, merged application
context and a fixed-size SHA256 digest of the verified native user-item prefix.
Extending the prefix and removing its consumed snapshots happen in one transaction.
Native turn context supplies the exact execution settings.

Explicit Send, Queue, Implement plan and team delivery do not wait for prefix
verification or compaction. Outstanding queues, uncertain submissions and unverified
current-turn inputs remain available without refusing the next message. Failure
to capture optional settings evidence holds automatic retry; explicit delivery
can continue. Authorization, durable cancellation and unresolved native submissions
still govern admission. Actual persistence errors remain errors.

A fresh observation of the latest turn also allows obsolete cached execution
proofs to retire when no pending submission protects them. This preserves the
current turn’s proof and all pending identities.

Native prefix checking advances in bounded page/time batches during admitted
active and failed observations. Managed capture and receipt binding do not page
transcript proof.
Finishing a work batch leaves verification pending if more history remains; it
does not mark the turn handled or permit a retry submission. There is no total-page
or total-accepted-input cutoff. A process-local cursor tracks bounded replay
progress and tail metadata. The reader rechecks at most one bounded tail page
before advancing; no cursor is persisted. Restart recomputes the saved prefix
before accepting a suffix. Changed, truncated or reordered history, unknown input
and conflicting context cannot establish retry proof. A failed save discards the
cursor hint. Recovery rereads the committed database instead of trusting unsaved progress.
Merged context must fit the existing settings and request limits; repeating
identical context does not
increase it. This compaction neither stores nor replays original prompt text.

After a Codex upgrade, retry controls check the runtime authority against the
client selected by the host. The manifest keeps the version that created the
session. If the running client and authority disagree, reconcile the runtime
before retrying. Leave the original manifest version intact.

The admission lock is shared by portal, CLI and direct team mutations. Lock
ordering is package transition, session runtime, roster operation when needed,
conversation mutex, then per-thread admission. Atomic state writes and native
queue/submission-ledger operations occur inside that admission fence. They do
not acquire an outer roster or conversation lock. The retry scheduler waits for
its next scheduled attempt outside these locks. Two scheduler workers serve
retained roots and ready team members without requiring a browser connection.

The one-second scheduler can skip full admission for an unchanged conversation
after a successful admitted step has settled it. A process-local token records
the exact retry state, relevant session/thread policy content, native turn
observation, tracking incarnation, runtime/roster identity and socket generation.
Every probe reloads these inputs and reads fresh passive native turn state;
cached activity summaries do not establish a match. Tokens are captured at the
successful final policy checkpoint while the step still holds admission, rather
than by sampling state after its lock has been released. Enrollment, dispatch,
errors and ambiguous checkpoint ordering do not establish settlement.

Missing state, enrollment, policy or thread policy follows the full path,
including conservative policy bootstrap. Unreadable or malformed records remain
errors. Changed inputs and due deadlines also take full admission. Uncertain
submissions always retain their receipt-only reconciliation path, including
after cancellation or a preference is disabled. Actual execution retains both
pre-lock and post-lock authority checks. Tokens grant no execution permission,
are pruned when candidates retire, and disappear on restart without changing
any persisted record or recovery contract.

Session preferences and optional activity checkpoints live separately at
`$DEV_WORKSPACES_STATE/turn-retry-policy/<workspace-sha256>/<slug>.json`.
This strict schema-1 sidecar is limited to 1 MiB and 128 thread entries. Its
identity includes the retained root and the tracking directory's device/inode
incarnation. A mismatch preserves the record and holds automatic execution.
The sidecar contains no prompts, settings snapshots or duplicate submission
receipts. A short sibling `.lock` protects atomic read-modify-write checkpoints;
native requests never run under that lock.

Bootstrap reads the lead and all nonremoved retained members under the session
runtime's exclusive lock. Any legacy per-thread opt-out disables both session
preferences; otherwise both start on. Missing legacy records use the old
default-on choice.
Unreadable state or an incomplete inventory holds automation. Once saved, the
session choices govern both classes for current and future retained members;
the legacy per-thread preference is no longer an execution gate.

Preference changes use a separate exclusive runtime transaction with a total
30-second budget. Two matching cold observations establish each class's enable
boundary before one complete policy write. The same active independent turn may
qualify if it later fails; a terminal turn is consumed. Turnover or an incomplete
read refuses the change. A request that repeats the saved choices returns the
current revision without changing the policy, baselines or checkpoints. This
also covers a repeated request whose reply was lost. Polling never takes
exclusive access.
Turning a class off saves affected chain and uncertain UUID identities before
lazy ledger cancellation. Turning it back on cannot revive those identities.

Manual Send, Queue, Implement plan and team delivery do not read or write this
sidecar. Missing, corrupt, full or unwritable policy and activity metadata may
hold automatic execution, but cannot add a manual-delivery refusal or prevent
exact receipt settlement.

First enrollment reads a conservative terminal baseline. A failure already
present at that boundary is consumed. A proven active turn can qualify when it
later fails; a completion racing enrollment is excluded. Re-enabling consumes
the current failure as a fresh baseline. An unchanged independent active turn
remains eligible. Portal restart reads the saved boundary and deadline rather
than enrolling the same failure again.

## Settings and execution proof

Managed admission saves authorized provider, common and role instructions,
reporting binding, execution policy and application context before work can run.
The accepted native receipt or exact client-ID/content history binds that
admission to a turn. The pinned Codex 0.163.0 rollout's exact `turn_context`
supplies model, effort, collaboration mode and execution policy for that turn.
Enqueue-time defaults are not evidence of eventual queue execution settings.
Steering retains the active turn's actual settings and accounts for every
contributing managed message's application context.

The loaded binding must remain authorized and match the native socket
generation. Missing or conflicting context, unidentified user input, changed
bindings, a native child or an unproved native-origin turn leaves the failure
for manual continuation. The retry worker never resumes a thread or writes
settings to repair missing proof. Saved queues and recovery-held conversations
stay paused until their existing explicit activation path permits execution. An
explicit recovered send records a fresh binding after confirming its mode, while
implicit execution stays held until the portal accepts the send receipt. This
allows a later qualifying failure to retry with that turn's proven settings.
It does not restore proof for failures already handled before recovery.

These guarantees cover managed portal, CLI and retained-team operations that
share the admission and package-generation fences. An independent direct native
writer does not participate in those locks. The native protocol has no atomic
compare-and-start precondition, so direct native mutations can race a retry or
change loaded settings outside this contract. Observed mismatches and
unidentified input block continuation; historical context and display caches
cannot prove absence of every concurrent external writer.

A managed settings intent advances the durable epoch before applying settings,
even when no retry is pending. It consumes the current active or failed turn
and cancels its chain. Failed or uncertain settings replies do not undo this
boundary. The settings intent invalidates all earlier admission proofs. Queued
inputs keep their order and may execute normally, but their failures require
manual continuation. Newly admitted managed input can qualify using the new
epoch and exact execution proof. Old snapshots needed for reconciliation remain
unchanged and cannot acquire the new binding.

After a successful explicit settings change, the settings owner can preserve
the inherited loaded binding for new work only when cold reads show the same
exact active, in-progress turn before and after the change. The prior binding,
provider, socket, authorized policy and common instructions must still match.
This preserves the warm thread's MCP, instructions and access without another
resume or rebind. Completion, queue turnover, cold state, uncertainty or a failed
check leaves the new epoch without a binding. A later explicit managed idle
action can establish one. Persisted native session IDs cannot prove that the
same thread instance remained loaded. Earlier admissions remain ineligible.

## Lost responses and cancellation

Automatic continuations use the existing schema-3 native submission ledger.
The private retry record retains one UUID, action identity, source failure and
immutable settings across restart. A lost response enters reconciliation using
that exact identity. A new UUID is never a recovery mechanism.

Exact delivery reconciliation runs before capturing new retry provenance or
binding settings. An accepted original UUID returns its existing receipt without
acquiring newer settings or causing another native send. This includes history
recovery after browser acknowledgment. An uncertain submission with missing
admission proof cannot be treated as new input. Keep the original UUID when
recovering an uncertain response.

Plan implementation reserves its original message identity before changing Plan
mode to Default. An exact prepared entry in the generic submission ledger, with
no queue attempt, can acquire its first managed admission after that explicit
settings change. This preserves the original UUID, text, plan action, options
and steering intent. It does not rewrite earlier retry snapshots or admit a
submitting or queue-owned attempt as new work. Exact receipt recovery runs
before plan freshness and ordinary activity checks. Every other unresolved
submission still receives the ordinary checks.

Browser mutations wait for a temporary exclusive session-runtime lock within
their existing request deadline. After acquiring the lock, the server checks
the current package, lifecycle, provider and conversation authority again. A
timeout or changed authority refuses admission without sending input or changing
settings. Lifecycle commands retain their existing immediate lock refusal
behavior. Recover an uncertain response using the original browser submission
identity.

Automatic dispatch validates its result snapshot and saves the exact pending
identity before sending. Persistence errors leave the durable uncertain tuple and
generic receipt available for exact reconciliation. Once the generic delivery
ledger proves acceptance, optional retry evidence errors cannot change that
message's delivery result to unknown. A pre-send refusal is reported as **Not sent**
only with positive evidence that the same identity has never been submitted.
Otherwise the original identity remains available for reconciliation.

Interruption saves cancellation before the native request. After the request
succeeds, a fresh terminal observation of that exact turn settles its handled
watermark immediately. A pending stop or a different latest turn does not establish
settlement. Manual input remains independent of proof compaction in either case.

Stop retrying suppresses future continuations without changing the session
preferences. Turning a class off also cancels its chain. New input, queue
admission/start, settings
changes, interruption and explicit lifecycle operations cancel pending work.
Cancellation cannot establish that an already-dispatched turn did not run.
Possible submissions retain their identity and quota charge until the native
ledger/history proves the outcome. Stop, retirement and package/provider
transitions preserve that uncertainty rather than erasing it.

The worker settles its exact saved submission identity in a separate internal
reconciliation pass before ordinary mutation admission. That pass cannot send,
resume, steer, change settings or activate queues. Fresh execution then reacquires
the full ordinary admission checks. Other unknown submissions and cold or stopped
execution holds continue to block new work.

Stop and Retry now use exact session-incarnation, thread, chain and policy
revision tokens. Retry now also binds the pending UUID and only shortens its
saved deadline. It does not send input, change quota or create a new identity.
Stop keeps its token across attempts in the same chain and saves cancellation
before acknowledgment. Duplicate actions are harmless for their exact owning
identity. A new chain or policy revision requires refreshed status; Retry now
also requires a refresh when the pending UUID changes. An uncertain submission
can reach its own receipt-only recovery and Stop before
ordinary activity checks. This path cannot start fresh work. Old boolean and
tokenless retry controls require a page reload.

Confirmed starts count exact accepted automatic UUIDs once, after the retry
ledger saves the receipt. Quota reservations, polling, button presses and
refusals do not count as starts. One possibly submitted attempt is shown
separately. The compact checkpoint keeps the current or latest chain's count,
last confirmed UUID and timing; it is not an execution ledger. Before replacing
an accepted pending tuple, the worker checkpoints it or holds further automatic
progress. A missing checkpoint shows partial or unavailable evidence rather
than inferring starts from the attempt or quota counters. Optional checkpoint
failure cannot undo acceptance or a saved Stop. Terminal elapsed time freezes
at its observed end; missing original timing remains unavailable.

Cybersecurity quota counts possible automatic sends in the rolling five-minute
window, including dispatches interrupted before their result was saved. Receipt
reconciliation does not charge again. Backward clock movement cannot expire
charges or advance a deadline early. Quota exhaustion remains terminal for the
same failure after the window expires; a timer does not restart it.

After positive proof that an exact UUID was never submitted, a resumed dispatch
reserves that UUID again at the current conservative time. It does not reuse an
expired pre-crash charge or replace another ID's charge. Acceptance, including a
receipt recovered later, anchors the same charge once at receipt observation
time so preflight or network delay cannot expire it early. Duplicate receipt
reconciliation does not add a charge or move that anchor again.

## Forward recovery

Packages publish `turnRetryEvidenceSQLite: 1` alongside
`turnRetryStateSchema: 1` and `turnRetryManagedTurnProof: 1`. The earlier declarations
allow predecessor hosts to admit the new package. Preparation, selection and
candidate self-activation require all three exact integer capabilities whenever
any retry JSON exists, including cancelled, legacy or malformed records. With no
retry records, this check adds no package requirement.

The first locked access imports a valid schema-1 or schema-2 record. Read-only
`Load` calls never migrate. They identify incomplete cutover so browser
cancellation and scheduler recovery can acquire the existing lock after their
normal authorization checks; idle probes fall back to that admitted path. Under the existing `.json.lock`, migration saves a
private, synced `.json.legacy` backup, publishes an incompatible schema-3 marker,
then builds and publishes the SQLite database. A final synced marker records
completed cutover. An interruption before completion resumes from the backup
(or creates an empty database for a new empty marker). Once cutover is complete,
a missing database is an error; it never restores stale backup state. Older strict
readers reject the marker before writing, including in an interrupted migration.

Valid execution proofs, pending snapshots, submission UUIDs and quota charges keep
their recovery semantics. Already handled failures remain handled; migration never
reconstructs missing admissions from current settings. Keep the marker, database,
legacy backup and native receipts together during recovery. Rollback requires a
package with SQLite evidence support. Do not restore the legacy backup over live
state or remove evidence to select an older package. Existing recovery, roster,
workspace-manifest, policy sidecar and native submission formats are unchanged.

Packages publish `turnRetrySessionPolicy: 1` alongside unchanged
`turnRetryStateSchema: 1`. Once any `.json` file exists below
`$DEV_WORKSPACES_STATE/turn-retry-policy`, package preparation, activation and
candidate self-activation require that exact integer capability, even without
legacy retry records. Ruby checks presence only. Empty, malformed, oversized
or wrong-incarnation sidecars still require support; Go validates their payloads.
Empty directories and lock or temporary files alone do not require the new
capability. State-inspection failures refuse the transition. Keep policy
sidecars with retry ledgers and receipts during supported recovery. Do not
delete or rewrite policy to select an incompatible package. Recover forward
with a compatible package.

Packages with provider fallback publish `turnRetryProviderFallback: 1`. Before
writing fallback-dependent metadata or a fallback-origin proof, each source and
destination ledger first writes `providerFallback: 1` into its existing schema-3
JSON marker and syncs the marker file and its directory. Preparation and activation
require the new capability for that marked state. A marker written before an interrupted metadata
save already establishes this forward-recovery boundary. The marker remains after
completion, cancellation or a later ordinary write.

Valid old-only schema-1, schema-2 and schema-3 records retain their original package
requirements and meaning. Ordinary writes without fallback state preserve the
predecessor marker shape. Malformed, unknown or unreadable markers refuse package
inspection; declaring the new capability does not make them valid.
Fallback-dependent metadata without its marker is also refused. No eager migration or replacement receipt
store is introduced.

Keep both source and destination retry records, sealed provider evidence and
native receipts together. Disabling the policy preserves them and does not settle
uncertain effects. Recover new marked state with a compatible forward package;
never erase its marker or transition evidence to select an older package.

Recover by repeating the supported workspace switch or selecting a corrected
newer compatible package. Keep retry records and submission receipts together.
Do not delete or edit a record to bypass an unknown outcome, restore default-on
behavior or make an older package selectable. A malformed or unknown-version
record blocks automation and reports unavailable state; preserve it for
diagnosis. Repair the producing/reading package through the normal reviewed
forward-recovery workflow.

For diagnosis, read the conversation's retry status and retained native history.
The journal reports safe categories such as `history_read_failed`,
`history_invalid`, `input_unmatched`, `binding_unavailable` and `proof_pending`,
without native error text, private settings or model input. Transient proof reads
leave automation waiting for another worker pass; incomplete proof does not
consume the failure. Status distinguishes that wait from settings that cannot be
proved. A scheduled deadline with a held conversation
is pending work, not proof that a retry ran. A running receipt proves acceptance
of the visible continuation, not completion of its task or exactly-once external
effects from earlier model actions.
