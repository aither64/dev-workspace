---
name: dev-session-monitor
description: Observe existing GitHub CI runs through bounded runtime reads, and use fresh watchers for other long verification with active-parent native delegation as fallback. Keep known quick checks inline.
---

# Development monitoring

For a new supported GitHub CI observation, the exact current lead uses the
runtime reader described below. It makes bounded read-only requests without a
model watcher. Other long checks use a fresh verification watcher. Keep the
parent model and reasoning effort unchanged: the parent selects commands,
interprets results, diagnoses failures and decides whether to rerun or accept.
This skill grants no additional development, deployment or lifecycle authority.
An assigned native watcher follows only the watcher instructions below.

## Parent handoff

A managed Snajpagent lead with `host_monitor_operation` uses that tool for
authorized local builds and tests and exact GitHub attempts. Call `start`
with a fresh lowercase UUID, brief and source. For local checks pass
`kind=local`, the same UUID as `invocationId`, absolute `cwd`, exact
`argv`, `revision` and `inputIdentity`. The session service uses the systemd
user environment. Include the development shell in argv. Never include
credentials. For GitHub pass `kind=ci`, `provider=github`, `repository`,
`workflowId`, `runId`, `runAttempt` and `commit`. Use strings for IDs and
a positive integer for the attempt.

Verify `registered=true` and the matching ID and owner (`runtime-local` or
`runtime-ci`). Both owners can resume the lead after its turn ends. Do
not start a native watcher for either. Use `status` with the same ID after
uncertainty. Repeat only an identical request. Use `cancel` before handoff
to suppress pending work and notification. It leaves running commands
and remote checks alone. Inspect the returned log and service ID if the
exit status is missing. Never use a monitor to authorize deployment.

First choose the execution owner. A new managed GitHub CI observation needs an
exact existing repository, workflow, run, positive attempt and commit; call
`monitor_operation start` and verify `executionOwner:"runtime-ci"` with durable
registration. Do not select Luna or demand a native launch receipt for it.
Use `owner/repo`, positive decimal workflow/run IDs and a full lowercase commit
SHA (40 or 64 hexadecimal characters) for a new direct registration.
Unsupported runtime providers refuse explicitly. Do not convert that refusal
into a native watcher. An unchanged retry of an older ID retains its original
driver; an acknowledgement with `executionOwner:"native"` retains that native
operation's policy and receipts.

Resolve the watcher policy before delegating a new local command or member-owned
check. Existing native operations retain their recorded policy. For each fresh
native watcher, read the selected installed package's validated catalog. Select
the exact model and reasoning effort from the separate
`utilities.verification_watcher` record, together with the matching native
utility configuration from that same catalog digest. Resolve package-wide
`execution_access` from that package. Retain the launch's exact package, catalog,
model, effort and utility identity; do not change an existing watcher or saved
team settings. A team's retained catalog digest is not a resolvable utility
package pin; do not search the store by digest or infer a replacement lineup.

Give the watcher only the information it needs:

- Its monitoring role, this skill path, and the exact authorized command or CI
  run and attempt. Include canonical cwd, tested revision and input identity;
  do not pass the development conversation, credentials or environment values.
- Where to keep complete logs and which status source proves completion. The
  watcher owns a new local run. An existing run needs independently accessible
  status and logs; do not relaunch it to obtain a tool handle.
- Any caller or project deadline and escalation condition. Do not invent a
  timeout for quiet builds or tests. Cancellation scope is descriptive; canceling
  a monitor operation grants no authority to interrupt a command.
- The result format below and the requirement to return evidence without edits,
  diagnosis, retries, deployment, acceptance decisions or nested agents.

### Registered runtime operation

When `monitor_operation` is available to the exact current session lead, use its
`start` action for authorized lead-owned monitoring. Supply a fresh stable UUID
or 32-hex `id`, a bounded `brief`, and `source`. `source.kind` is `local` or `ci`.
For a local check, use this shape with the actual command, canonical absolute
working directory, input identity, tested revision and a fresh ID:

```json
{
  "action": "start",
  "id": "0123456789abcdef0123456789abcdef",
  "brief": "Run the focused checks",
  "source": {
    "kind": "local",
    "argv": ["go", "test", "./..."],
    "cwd": "/workspace/project",
    "inputIdentity": "prepared-checkout",
    "revision": "tested-revision",
    "invocationId": "0123456789abcdef0123456789abcdef"
  }
}
```

Keep each argument in its own array element and set `invocationId` to `id`.
CI source names provider, repository, workflow/run ID, positive run attempt and
tested commit. A rerun or different command needs a new operation.

A new GitHub CI registration acknowledges `executionOwner:"runtime-ci"` and its
observer record, with no utility thread or launch receipt. The existing worker
reads only the fixed run-attempt API, with a five-second request budget and at
least fifteen seconds between poll starts. There is no total CI deadline.
Network/authentication errors retain the last validated snapshot and a diagnostic;
they do not create a failed CI result. A validated terminal response produces one
ordinary immutable outcome and follows the existing lead-delivery rules.

Local command sources and retained native IDs acknowledge
`executionOwner:"native"`. They freeze the selected utility package, catalog,
model, effort, instructions and execution policy. Verify their exact utility
identity and native launch receipt before relying on native execution. A lost
acknowledgement requires status inspection and an unchanged retry with the same
ID; never launch a replacement watcher or repeat the command.
Recovery retains the operation's snapshot even if the installed defaults change.

An inventory verification error means the helper did not submit that call. Ask
the operator to compare the serving helper with the selected package. Use the
active-parent fallback only if you know there is no registration or uncertain
launch. If an earlier call may have been submitted, inspect the original ID.

For lead recovery, use `{"action":"status","id":"ORIGINAL_ID"}`. Omitting the
ID lists this lead's native operations. Both status and cancel accept `id` or
`operationId`. A local `not_registered` reply means admission failed. Inspect
the active watcher if the reason is `capacity_full`. A `not_found` status is
a snapshot. Before replacing a timed-out request, cancel the original ID.
A `not_found` cancellation fences late registration. A registered cancellation
can return `cancelled_before_launch` or `cancelled`. Never infer that a command
stopped from cancellation. Inspect `sourceState` separately from the native
turn receipt and event delivery. Treat `launching` and `unknown` as unresolved.
When `launch.detail` reports that the assignment was never submitted and the
phase is `registered`, retry the unchanged request with the original ID if
current authority admits it, or cancel it. The runtime makes bounded attempts
to recover the original receipt, including after cancellation. Revocation can
prevent a source launch while the watcher still occupies a slot pending proof.

After confirmed registration, the runtime owns outcome delivery to the exact
lead, including when its turn ends. A busy lead receives steering. A stopped or
held session, user/approval wait, provider pause or unknown submission can delay
delivery. Check `status` for launch, outcome and delivery separately. A saved
event or queued input does not prove lead activation; require the native turn
receipt and actual turn/history evidence before reporting that it resumed.

`cancel` with the operation `id` revokes unsent continuation. It does not stop the
utility or command and cannot recall accepted input. If external effects remain
unresolved, the exact lead may use `resolve` with `operationId`, a stable
`resolutionId`, bounded nonempty `evidence` and `detail`. This records one
immutable resolution after native quiescence and receipt proof; it clears only
the external-effects fence. It sends no wake, rewrites no outcome, and cannot
clear unknown launch/submission or active-native fences. Retry the same evidence
with the same resolution ID; conflicting evidence is refused. Resolution evidence
must account for the source command and every known operation-owned code cell
or tool session. Keep known uncertainty fenced; an idle turn or the source
command's exit does not settle those effects.

For a retained native CI observation, resolution evidence may establish that
all local observation work ended while the remote run remains queued. It must
not assert remote completion; the same exact owner, native and receipt checks apply.

An accepted ordinary archive quiesces and detaches its CI observation before
file removal. Only the worker holding the original request can cancel and join
it; another process requests quiescence and reads its durable join receipt.
Unknown or lost handles remain blocked. Detachment permits a queued remote run
to remain queued, creates no terminal success or wake, and does not cancel it.
Revival does not reattach; a new explicit operation ID is required to observe
again. Existing resource, native and file-removal checks still apply. Preparing
or finishing verification does not authorize archival or evidence resolution.

A portal restart can reconcile retained events. A native restart holds execution
until ordinary explicit lead activation; it never restarts the utility or command.
Do not use lifecycle helpers to force completion. Retirement of a thread canceled
before bootstrap still requires exact native archive proof; retain refusal or
recovery state if that proof is unavailable. Completion never authorizes session
or utility archival, deletion or cleanup.

Automated native checks cover the retained thread and turn, prompts, queues and
submission ledger. They do not provide a complete cell or tool-session inventory.
The runtime trusts the utility to report that work; an unreported surviving cell
remains a limit of this contract. Native archive behavior with a surviving cell
has not been verified.

### Native delegation fallback

Use this path for member-owned checks or when runtime registration is unavailable.
For installed `full_access`, launch a standalone CLI watcher with
`--sandbox danger-full-access --ask-for-approval never` (or the executor's
corresponding explicit policy); do not add sandbox writable roots for Nix cache,
GC roots or daemon socket directories. Generated schema-6 utility TOMLs carry
that same execution policy. Verify the actual launch policy before treating a
watcher as ready. The watcher is a utility,
not a team member. Create its first native operation with fresh context
(`fork_turns: "none"`). Its lifetime is one operation: every later long or
uncertain operation receives a fresh watcher and never reuses this identity.

For an unmanaged session, use only an explicit applicable caller or site policy.
If none supplies the watcher lineup, visibly fall back to parent monitoring; do
not infer a model, effort, or native utility from this generic skill. Keep known
quick checks inline. Do not start or wait for CI the user has excluded.

Use one watcher for a related batch of checks when practical. With native
delegation, keep the parent turn active. Do independent useful work while the
watcher runs, then use interruptible native waits within the available tool
limits. Do not poll the same logs alongside the watcher or ask repeatedly for
unchanged status. Native messages do not establish a supported way to start a new
turn for an idle parent. Do not end the parent turn while promising automatic
continuation from a native watcher. Continue the authorized workflow when its
result arrives within the active turn; no user confirmation is needed for that
handoff.

If the skill's delegation tools, required managed or caller-supplied watcher
lineup, or a free agent slot are unavailable, say so once and monitor in the
parent with blocking waits and bounded output. Use the same fallback when an
existing run has no transferable observation interface. Do not silently
substitute a different watcher model, interrupt unrelated agents, or stall
verification waiting for capacity.

## Watcher instructions

For a registered local source with a `monitor-source` launcher, run the exact
launcher once in your command tool. It starts the saved argv in the saved cwd.
Observe that same tool session. Never run the source directly or repeat the
launcher. Report refusal or uncertain process creation as incomplete. Only
older assignments without a launcher use the direct argv instructions. The native utility
receipt and `launch.state=running` describe your turn; they do not mean that
another process launched the source. The initialization marker is bookkeeping;
the following verification assignment defines the command to execute. Do not
poll your own operation status waiting for command progress. Never repeat an
attempt whose launch or result is uncertain.

For a direct command in a shell string, quote each argument separately, including
any script passed to `bash -c`. Once all owned work has ended, report a
nonzero exit as `failed` with the actual `exitStatus`. This includes a shell
syntax error in the source. If `monitor-source` refuses the launch, report
`incomplete`. Say which checks never ran in `detail`.

Run only the assigned operation, or observe the specified existing run. Preserve
the exact command's exit status when capturing output. Use blocking waits where
possible and bounded status reads otherwise; do not repeatedly dump full logs.
For CI, track the specified revision and run IDs rather than a moving branch's
latest run. Collect available failure evidence without rerunning failed jobs.

Before reporting terminal `passed` or `failed`, account for every operation-owned
code cell and tool session. Finish or join all other operation-owned work.
Await the reporting call, then finish the current reporting cell before ending
your turn. If any identity or completion remains uncertain, report `incomplete`.
Include exact known cell, session and run identifiers and unknown effects in
`stillRunning`, with supporting `evidence`. An idle turn or the source command's
exit alone does not establish that this work ended. This grants no new authority
to kill a command or rerun it.

For terminal `passed` or `failed`, omit `stillRunning` or set it to an empty
string. Do not write `none` or a description of completed work there; put that
information in `detail` and `evidence`. A canceled command or CI run can report
`failed` with its authoritative exit status or conclusion once all effects are
accounted for, leaving `stillRunning` empty or omitted. Any unfinished or
uncertain work requires `incomplete`, with exact known identities and unknown
effects in `stillRunning`.

If you observe `canceledAt` before attempting the source, leave it unlaunched,
report terminal `incomplete` with evidence for all owned cells/tool sessions and
no invented exit status, then finish the reporting cell and end your turn.
For an attempted source, retain the original observation and interruption
boundaries; cancellation never authorizes a repeat or a kill. Use
`{"action":"status"}` without a selector for your own operation. Do not wait for
your own `launch.state` to become terminal while keeping your turn active.

Report completion or an escalation condition promptly. If launched through
`monitor_operation`, call its `report` action from your registered native thread.
Use slot `terminal` with outcome `passed`, `failed` or `incomplete`, the exact
exit status or CI conclusion, elapsed time and bounded evidence. For escalation,
use slot `escalation`, outcome `incomplete`, a reason and exact `stillRunning`
identity. Reports must omit `id`, `operationId`, `threadId` and recipient: the runtime derives them
from your registered caller. Identical same-slot retries retain the original
event; changed reports are refused. An operation admits at most one escalation and one
terminal event. Inspect status after an uncertain acknowledgement; do not invent
a new report or wake-up about delivery failure. Native-only watchers return the
compact report below to their active parent.

After a registered operation escalates, retain ownership of the exact run and
continue only the observation and cancellation already authorized in the brief.
Report authoritative terminal evidence when available. This API has no reply or
reassignment channel; do not wait for new guidance or start another command or
attempt. If the authorized scope cannot continue, report terminal `incomplete`
with the still-running or unknown effects. Native-only watchers can use their
ordinary active-parent channel for guidance.

Canceling or resolving a monitor never grants command interruption authority;
silence alone is not a reason to kill a process. Do not leave a running operation
unaccounted for or claim that a timeout proves test failure.

Do not edit project files, write initiative tracking, investigate root causes,
change commands, install dependencies beyond the assigned command, retry, deploy,
approve results, or spawn agents. Local logs and result artifacts requested in
the brief are allowed. Follow any applicable project escalation requirements.

Return a compact report:

- Result: passed, failed, or incomplete; exit status or CI conclusion.
- Tested revision, command/run identity, and elapsed time.
- Log/artifact paths and a bounded excerpt identifying failures or escalation.
- Any still-running operation and any explicitly authorized cancellation taken.

Return raw evidence and uncertainty, not a diagnosis. The parent owns all
resulting decisions; native-only reporting requires its active turn. Retain
evidence; deleting an agent or its history does not reduce usage already incurred.
