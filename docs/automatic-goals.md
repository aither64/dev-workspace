# Automatic Codex goals

Codex owns the goal, its continuation, status, budget and usage. The workspace
adds a per-lead automatic policy, a scoped `maintain_goal` tool and portal
controls. Pi does not implement these capabilities. Native usage covers the
lead's thread, not the combined cost of separately created team members.

## Authorization and state

Portal creation forms offer automatic goals, enabled by default for a new Codex
session. The accepted request freezes the explicit `automaticGoals` boolean.
Omission in an older request stays omitted and means off; it never acquires the
new default during retry. The private initializer flag is bound to that accepted
portal receipt. New CLI-only sessions start with automatic goals off. Restarting
or recovering an existing session keeps its saved setting.

The private user state stores one versioned preference per original session root
under `goal-policy/<workspace-id>/<slug>/<sha256(original-root-thread-id)>.json`.
A new root starts with its own choice and leaves older roots' records unchanged.
Schema 1 contains `scope`, `enabled` and `pending`. The scope identifies the
workspace, slug, original native root and exact native lead.

Recreating the tracking directory or terminal keeps the saved setting for that
root and lead. Each mutation checks its runtime authority, provider binding,
socket and receipt proofs separately. A new root or an unapproved native
replacement cannot inherit the setting.

The preference stores no objective or accounting data. Files use mode 0600 under
private directories. Absent state means off without a write; malformed,
unsupported or foreign state refuses automatic admission.

`pending` records the desired setting, not effective permission. Activation is
idle-only. It checkpoints pending state, pauses an active goal before a needed
native load, then appends a developer item with `retention: alwaysInThread`.
The item changes only this lead's automatic-goal authorization. The native
checkpoint acknowledgement and fresh identity, idle, settings and desired-state
checks must all succeed before pending is cleared. A warm resume response alone
cannot prove that instructions changed.

An uncertain acknowledgement remains pending. Retry the same setting explicitly
once its current state has been read; there is no automatic retry worker. Stop,
pause, passive reads and receipt reconciliation remain available. A policy retry
may refresh an idle lead held after Stop, but it does not release the execution
hold or start another turn. Ordinary Send and Resume remain fenced while the
policy is pending. A queued original input keeps its existing recovery owner.

## Native and tool boundaries

When enabled, the lead may use native `create_goal` for a clear actionable user
request. Questions, quoted text and peer reports do not by themselves authorize
a new task. Progress, status and informational messages require no goal write.
Paused, blocked and limited work requires an explicit user Resume.

The lead handles goal maintenance in the current response. It reads
`get_goal` when the user changes scope, when recovery leaves the goal
uncertain or when resolving a write conflict. Team reports, peer messages,
monitor events, queue notices, tool results and progress alone require no
goal read or write. The lead interprets intent. The workspace runs no
separate model or periodic check for these decisions.

For a user change to the current task, the lead calls `maintain_goal`
with all five fields.

| Field | Meaning |
| --- | --- |
| `action` | `extend` for added scope. Use `revise` for an explicit correction, removal or replacement, or to fit an authorized extension after overflow. |
| `expectedObjective` | The exact current native objective. |
| `expectedCreatedAt` | The current native `createdAt` value. |
| `expectedStatus` | The current native status, either `active` or `complete`. |
| `objective` | Added requirements for `extend`; the complete replacement objective for `revise`. |

For `extend`, the server keeps the full current objective and appends the added
requirements on a new line. The limit is 4,000 characters, counted as Unicode
scalar values. An oversized extension returns `goal_objective_too_long` before
any write.

If an extension exceeds 4,000 characters, read the goal again. If it is unchanged,
use `revise` with a shorter version that keeps every requirement and includes the
addition. If it cannot fit, keep the current goal. If it changed, reconcile the
request against the new goal. Preserve existing constraints and completed results.
For any other revision, the model interprets whether the user authorized a
correction or replacement. The action field cannot establish that intent by
itself. Canceling all work uses the existing status controls.

An active goal returns `applied` after one native objective update with
`origin: automatic`, omitting status and budget. An identical revision returns
`unchanged` without a write. A completed goal returns `successor_proposal` with
the observed goal and full `reconciledObjective`; it leaves native completion,
budget and accounting unchanged. The lead may then pass that full proposal to
native `create_goal` for newly requested or reopened work. The previous objective
supplies task identity and constraints: continue from completed results and do
only the new or reopened work. It does not authorize repeating completed work.
A truly unrelated task after completion may have its own objective.

The lead must not complete unfinished work merely to recreate it. Native
`create_goal` starts normal fresh accounting. A successor budget is supplied
only when the user explicitly requests one; otherwise it uses the native default
without copying the previous budget. The reconciliation tool accepts no status,
budget, create, clear or resume action, and refuses missing or other inactive
goals.

The callback binds native `_meta.threadId` to the exact current lead and active
turn. It rechecks current execution permission and effective opt-in under the
existing runtime exclusive lock. Browser mutations hold the shared lock for
their operation, so Clear cannot race between the callback's read and setter.
The Send path releases its shared lock after the native submission receipt;
it does not hold a model-turn lock across the callback.

For changes that pass validation, the tool reads the goal before and after its
final admission check and compares objective, creation time and status. A
mismatch returns `goal_conflict` and the freshest observed goal without applying
a change. Usage, budget and update-time drift do not conflict and are never
copied into the setter. Native clients
outside these workspace locks retain native last-writer-wins semantics. These
comparisons are not native compare-and-set: creation times have second
resolution, a value can change and return to the same snapshot, and an independent
writer can still race the final read and write. Native built-in `create_goal`
remains interpretive and has no protection from the reconciliation tool's checks.

An uncertain goal write receives at most one setter call followed by a current
read when available. It must not be replayed automatically; a matching read does
not prove which actor performed the mutation. The lead reads current state and
makes a new decision.

A fork copies native goal/history state. Before destination readiness or initial
input, the existing creation owner retains its accepted native ID, leaves its
goal nonactive and appends the destination's policy after the copy. A failed
policy step retries that same ID. It does not create another child, erase usage
or mutate the source. Restarting an already prepared lead preserves later user
setting changes rather than reapplying its original creation default.

## Package compatibility

Runtime contract `codexAutomaticGoals: 1` is an additive package capability under
reporting policy 4. Absence preserves the predecessor's three-tool registration;
a supported marker adds `maintain_goal` and its explicit approval entry. Unknown
or malformed markers refuse registration. Package support is not session consent.

Enabling additionally checks the existing native launch marker and exact tool
argv. A warm connection from an older registration requires the ordinary idle
host cutover; selecting a capable package does not add a tool to it. Do not edit
markers to claim that cutover happened.

With [live-package policy 5](workspace-updates.md), the launch helper sends
each call to the selected profile. Both packages must support the same dispatch
policy and goal tool. The selected handler verifies its own executable under
the transition lock before it checks the lead, turn and goal permission. If the
profile changes during a call and the result is uncertain, check the current
goal before deciding whether another change is needed.

The helper that launched with Codex still answers `tools/list`. Tool descriptions
change at the next daemon cutover, even if a client reconnects sooner. The
lead receives follow-up guidance separately, in a retained developer message
at creation or policy activation. This keeps the thread policy used to prove
retry and provider fallback unchanged during a compatible profile switch.

Existing opted-in leads need an explicit refresh to receive new guidance.
You can refresh an idle lead independently of the daemon cutover. POST the
existing setting and its exact current expectations to
`/api/sessions/<slug>/goal-policy` with `refresh: true`.

```json
{"enabled":true,"expectedEnabled":true,"expectedPending":false,"refresh":true}
```

Refresh must keep the saved enabled value. It uses the same idle checks, pending
checkpoint and positive native acknowledgement as a setting change. An active
goal is paused before the retained instructions are refreshed and is not resumed
automatically. An uncertain acknowledgement stays pending for an explicit retry
of the same choice. Stop holds and queued original-input receipts keep their
existing owners. Omitting `refresh`, or passing false, keeps the ordinary
same-choice no-op. Refresh does not toggle permission off and on.

The strict reconciliation payload is incompatible with the older objective-only
tool: either handler refuses the other shape. Native goals and preference schema
1 keep their existing formats; this protocol change adds no persistence schema.
Actual package-bound helper cutover is required before using the new tool, and
retained-policy refresh is a separate step.

Before selecting an older helper, effectively disable automatic authorization
through the existing acknowledged policy path and leave active goals nonactive.
An older package must not be selected over an enabled or pending policy. Removing
a tool or rolling back a package does not revoke retained native instructions,
stop an active goal or preserve the reconciliation safeguards. Preserve native
goals, accounting and existing creation/recovery receipts.

## Managed snajpagent leads

Open **Goals** to see each objective and its status. Select an objective to
view its details and controls. On a compatible managed lead, the dialog opens
the only active goal when the first page contains the complete list. If the
only unfinished goal is paused or blocked, it opens that goal instead.
Select **Next** for more goals.
Access to goal wording, goal changes and automatic settings is granted
separately. Editing requires all three permissions and the complete original
objective from the current goal revision. Usage and time cover the lead's
work. Goals can share a turn, so their usage totals can overlap. The dialog
marks usage or time as unknown when the native owner cannot verify it.

Automatic goals start off unless the operator explicitly enables them. The
portal records the choice under the original managed session identity. It
confirms the setting with the live writer before permitting work. A pending
setting leaves Send and goal Resume held. Stop and passive reads remain
available. Use Retry change to confirm the same choice at an idle boundary.
Reading settings never enables goals or starts work.

A qualified Fork can copy the verified exchange and its goals. Unfinished
goals start paused and usage and turn counts start at zero. The child has its
own automation setting. When you fork a whole session in the portal,
automatic goals start off in the child. To enable them, open the child’s
**Settings → Automation** and select **Manage goals automatically**. After a host restart, check
**Settings → Automation**. If the setting is pending, select **Retry change**
to confirm it before sending new work.

In a Full team, only the lead can manage the shared goals. Usage and time cover
only the lead's work. Leave **Manage goals automatically** unchecked to use the
Goals dialog manually when your permissions allow changes. After Revive, go to
**Settings → Automation** and select **Retry change** to confirm the saved
setting before sending new work.
