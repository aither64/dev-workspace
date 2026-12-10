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
a new task. Follow-up requirements amend an existing active objective through
`maintain_goal`; that tool accepts only the objective and sends native
`origin: automatic`, omitting status and budget. A missing or inactive goal is refused; the tool accepts no create or resume
action. Paused, blocked and limited work requires an explicit user Resume.

The callback binds native `_meta.threadId` to the exact current lead and active
turn. It rechecks current execution permission and effective opt-in under the
existing runtime exclusive lock. Browser mutations hold the shared lock for
their operation, so Clear cannot race between the callback's read and setter.
The Send path releases its shared lock after the native submission receipt;
it does not hold a model-turn lock across the callback.

Native clients outside these workspace locks retain native last-writer-wins
semantics. Snapshot comparisons are best-effort conflict checks, not CAS. A
failed goal write must be reconciled by reading current native state before a
new decision; a matching read does not prove which actor performed a mutation.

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

Before removing goal support, resolve pending policy, effectively revoke
automatic authorization and leave active goals nonactive. Removing a tool does
not revoke native built-in creation permission or stop an active goal. An older
package must not be selected over an enabled or pending policy. Preserve native
goals, accounting and existing creation/recovery receipts.
