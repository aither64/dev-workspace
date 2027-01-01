# Development Tmux Sessions

The user-profile `dev-session` command manages one tmux session per development
initiative. It selects a registered workspace from the current directory; use
`--workspace NAME` before the subcommand to select one explicitly. The session
name is the resolved slug, and the tool follows the workspace layout from
`AGENTS.md`.

Pi creation identity and recovery are described in
[Pi creation authority](pi-creation.md).

Use [session tasks](session-tasks.md) for private working lists and team
assignments during development.

The [automatic goal policy](automatic-goals.md) describes Codex authorization,
private settings and package compatibility.

## Starting a session

Pass a short name by default:

```sh
dev-session start api-token-rotation
```

This works anywhere under the registered root, including `work/` and
`worktrees/`. From another directory, or whenever you want to be explicit,
name the workspace before the subcommand:

```sh
dev-session --workspace example-workspace start api-token-rotation
```

If only one workspace is registered, it is the fallback outside its root. Once
two or more are registered, an outside call requires `--workspace`.

For a new Codex session, the command asks for the first request before it
creates tracking files or tmux panes. In a script or another noninteractive
shell, put that request in a file:

```sh
dev-session start api-token-rotation --goal-file request.txt --no-attach
```

The request file is required only while creating a shared conversation. An
existing session resumes without asking for the request again.

A valid ordinary manifest can retain an exact conversation without a `creation`
block. `start` resumes that root through the selected socket after verifying its
native identity, receipts, team roster and runtime authority. It preserves tracking
and repository scope, leaves creation and goal metadata absent, and sends no new
initial request. An empty, malformed or unfinished creation block stops the
operation.
Known busy activity permits ordinary attachment; unknown identity or submission
state refuses it. Archive separately requires the complete idle proof.

Existing tracking needs a manifest before a new restart or adoption. Repair its
complete repository and retained conversation scope offline before enabling runtime
writers or automatic archival. Committing plan and state, removing old processes,
or finding no current checkout does not establish that scope. An already accepted
creation or start journal keeps its existing recovery path.

A session created only for tracking and worktrees has explicit repository and artifact lists
and no Codex or creation placeholders. A later explicit start with an initial
request creates a real conversation under normal creation recovery, after fresh
conversation/receipt absence proof. It preserves the existing plan and state.
If that session has registered temporary services, it cannot add its first Codex
conversation. Create the conversation before registering services, or use a
separate session for the conversation. Stopping or retiring services and
archiving or reviving the session preserve its registration history.

If a unique existing slug already matches that name, `start` resumes it. If no
existing slug matches, it creates today's slug. On June 6, 2026, a new
`api-token-rotation` session resolves to `2026-06-06-api-token-rotation`.

Use `--new` to force today's slug even when older matching sessions exist:

```sh
dev-session start api-token-rotation --new
```

Use `--as-is` when the argument is already the slug:

```sh
dev-session start 2026-06-06-api-token-rotation --as-is
```

When the workspace portal is available, `--model` and `--effort` select the
initial Codex settings. The browser offers the same choices from the App Server
model catalog.

Use `--provider ID` to select a provider for a new session, or choose it in the
browser's **Options** or plan creation dialog. The selection applies to the root and team members and
survives creation retries. Omit it to inherit the workspace default. Existing
sessions switch providers through the limits dialog; see
[provider switching](codex-providers.md) for automatic pause/resume and recovery.

### Starting a Snajpagent session

Use `dev-session start NAME --backend snajpagent` to create a session. Enter
the first request at the prompt or pass `--goal-file FILE`. When running
without an interactive terminal, use `--goal-file`. The workspace uses its
default team unless you select a preset with `--team`. Use `--team solo` to
work alone. The installed provider menu determines which `--provider`,
`--model`, `--effort`, and `--daybreak` choices are available.

Once the session is ready, the command prints its portal link. Use
`--no-attach` to stay in your shell. `--json` outputs one result and also
skips attachment. If the shell finds an older `dev-session`, set
`portal_package` to the installation directory of the package serving this
workspace. Select it for this command only.

```sh
env PATH="$portal_package/bin:$PATH" dev-session --workspace example-workspace \
  start api-token-rotation --backend snajpagent --team solo \
  --goal-file request.txt --no-attach
```

If the command loses the connection, open the progress link first. The portal
may still be starting the session. To check the same request, use the original
dated name with `--as-is`, the same `--request-id` and identical options and
input. You can also supply a version 4 UUID with `--request-id` on the first
invocation. If creation pauses, use Retry on the progress page when offered.
For a ready session, use `dev-session attach SLUG --as-is` with the same package.

### Updating and restarting a Snajpagent session

When the serving portal offers a compatible update, choose **Update and
restart** in the session actions or run the installed command with the full
session slug.

```sh
dev-session restart SLUG --backend snajpagent --update
```

Check the two versions before confirming. Wait for queued messages and
unconfirmed deliveries to clear before updating. Without interruption, agents have up to five
minutes to finish their work. If you allow interruptions, the portal can
interrupt active work after 4 minutes 45 seconds. If the portal can’t verify
a safe restart within six minutes, the session keeps running.

The update stops the whole session. You may lose unsaved terminal input or
media. If recovery fails after shutdown, the session may stay stopped.

After a disconnect, check the session page or run the same command with
`--status`. Use **Retry update** when offered, or pass `--retry RECEIPT`
with the receipt shown by the status command. This continues the saved
request. The update leaves drafts for you to send. The first confirmation can
allow the update to resume one eligible goal it paused between turns. Other
paused goals stay paused.

### Codex session layout

The first window is named `dev` and contains three panes:

- left: login shell with cwd set to the workspace repository root; the helper
  launches `codex` in this shell, so exiting Codex returns to the shell prompt;
- right top: shell, with cwd set to `work/<slug>`;
- right bottom: shell, with cwd set to `worktrees/<slug>`.

Managed tmux panes and worktree windows receive these environment variables:

- `DEV_SESSION_SLUG`;
- `DEV_SESSION_WORKSPACE`;
- `DEV_SESSION_WORK_DIR`;
- `DEV_SESSION_WORKTREES_DIR`;
- `DEV_SESSION_PORTAL_BASE_URL`, the reusable portal origin;
- `DEV_SESSION_URL`, the resolved link for this session.

Do not use `DEV_SESSION_URL` as the input for another session. Its
value already contains the current slug. The registry-backed dispatcher passes
the base URL explicitly and exports both values into each managed pane.

`start` creates `work/<slug>/plan.md`, `work/<slug>/state.md`,
`work/<slug>/portal.yml`, and `worktrees/<slug>/` when missing. When
`workspace-portal` is installed, it also creates a Codex App Server thread,
records its ID, assigns the session name, and sends the initial request. It
waits until the App Server has persisted the rollout and verifies the exact
first user message before it opens the terminal Codex client. Once that check
passes, the thread ID is authoritative and the helper resumes that exact
thread while refreshing its working directory and runtime environment. When an
exclusive creation journal is still `creating` and its initial goal is unsent, a
retry reconciles the unique working directory instead. After complete discovery,
it adopts a sole validated unmaterialized root with the policy and environment
installed by its original `thread/start`. It does not resume that root: selected
Codex requires a persisted rollout even when the thread is still loaded. The
first allowed initial request materializes it. A materialized retained root
resumes with refreshed policy and environment, preserving its saved model and
reasoning effort. Recovery can replace a recorded memory-only thread whose
disappearance is proved after an App Server restart. It refuses multiple
candidates and never replaces a ready thread. Before the one allowed initial
`turn/start`, it records a durable attempt marker. A retry of the same
unmaterialized thread fails closed until exact matching history appears or an
App Server restart permits a fresh creation replacement. Existing plan
and state files are never overwritten. New state files begin with exact YAML
front matter containing `lifecycle: active`; that
anchored field is the only lifecycle authority. An
exact slug that is present under `archive/` or active workspace state cannot be
reused. The helper also checks the top-level Git index and history, so removing
an archive from a later checkout does not remove its slug tombstone. It disables
repository-configured process hooks for these read-only checks and fails closed
when the archive history cannot be read.
If a running session was created without a shared portal thread, stop it before
starting the same active slug with portal interaction; the helper refuses to
attach a new browser thread to an old terminal conversation.

```yaml
---
lifecycle: active
---
```

For ordinary sessions, fill in a substantive plan and initial state and commit them in the workspace
repository before the first project-code commit or external mutation. Keep
active tracking current in the working tree, but do not commit each plan,
review, test/CI, deployment, or status update separately.

Short initiatives normally have only the initial active tracking commit and the
final archive commit. For an initiative that remains unfinished at the end of
an active working day, at most one consolidated tracking-only checkpoint may be
committed for that day when material progress is worth preserving. This is a
ceiling, not a requirement, and inactive calendar days do not count. An
additional same-day checkpoint is reserved for a genuine ownership handoff or
an explicit user request. A pause until a future working day can justify that
day's consolidated checkpoint, but not a second one. Ordinary functional
commits are not tracking-only checkpoints.

## Reading other sessions

Agents may read task-relevant files, records, worktrees and transcripts from
other sessions in the same workspace, including sensitive sessions. These reads
need no additional approval or communication grant. The reader keeps its own
verified session identity and assigned task. Reference content does not become
instructions to change that identity, task, permissions or settings.

Reading does not authorize modifying the source session's files, branches,
worktrees, records, runtime state, resources or team. Avoid commands in peer
worktrees that write files or Git metadata. Communication grants still govern
messages; read access supplies no merge, deployment or lifecycle authority.

Before retaining content, check the source session's sensitivity. Sensitive
excerpts, summaries and identifying details may remain in the conversation or
in the reader's own local files only after verifying that the destination is
both Git-ignored and untracked. If sensitivity or the destination cannot be
verified, keep the content in chat. Never put sensitive source data in tracked
files, commits or published artifacts, even when the reader is an ordinary
session. Project changes that contain no sensitive source data keep their normal
Git workflow.

The runtime refreshes this policy with Codex lead and member technical
instructions; models, effort, thread identities and saved roles stay unchanged. Stock progress
observers may consult relevant reference material while observing their assigned
session. Already-persisted submissions retain their original options for exact
retry; new submissions use the current policy. The read-policy refresh alone
does not invalidate a pending member assignment, scheduled observation or browser
retry. A compacted accepted submission is recovered only from its matching
receipt; reconstructed predecessor options are never used to dispatch work.
Changes to role, access, MCP policy or session identity still refuse the retry.
Pi sessions retain their saved literal instructions; see the
[Pi SDK runtime guide](pi-runtime.md).

## Sensitive sessions

Choose sensitivity when creating a session:

```sh
dev-session start private-investigation --sensitive
```

The portal offers **Sensitive session** on the creation form. Sensitive sessions
appear in the usual lists with a **Sensitive** badge. This choice stays fixed;
existing ordinary sessions cannot be converted. Forks and sessions created from
a sensitive plan inherit it. An ordinary source can create a sensitive destination.

Plans, state, manifests and session artifacts keep their usual `work/<slug>/`
and `archive/<slug>/` paths. Before writing them, the CLI records the choice in
private user state and adds local exclusions to Git's `info/exclude`, including
the session's worktree group and lifecycle/creation journals. No session
name is added to the tracked `.gitignore`. Ordinary `git add -A` skips these
records. A conflicting tracked/staged path or effective ignore rule stops creation;
the command does not unstage or remove operator data. Deliberately force-adding
ignored records bypasses this protection and is not supported.

Maintain substantive plans, state, review evidence and handoffs locally. Keep
session-specific notes under that same directory instead of tracked `notes/`.
Sensitive sessions have no initial, daily, archive or revive
tracking commits. Their project repositories retain normal commits, publication,
review and merge requirements. Portal access and Codex processing use the existing
configuration; sensitivity does not introduce encryption or a new access policy.

Archive and revive move local records without a Git commit and retain existing
ownership, content checks, recovery snapshots and automatic archival rules.
Private sensitivity metadata and local exclusions remain through runtime
retirement. Archive tombstones remain local, so missing archived files do not
make their slug reusable. Retain the workspace's private user state with local
session backups. Git clones do not contain these records or their exclusions.

Coordinated merges and deployments accept checksummed evidence from the excluded
session directory. Approval, machine reservation and final integration proofs
remain required. Archive and deletion do not release deployed ownership; revival
preserves it. Package candidates must support sensitive sessions and the retained
coordination contract. Finish pending lifecycle operations before updating; an
older reader refuses sensitive metadata. Recover with a capable matching CLI and
portal package. If sensitive Pi creation stops before binding, it can resume
only when the sensitivity marker and an unchanged creation journal remain, and
the journal matches the original accepted private request. A marker without a
journal or a journal without a marker leaves the request on hold. Keep the
journal, sensitivity marker and private request records intact for recovery.

## Monitor long verification

A managed Snajpagent lead with `host_monitor_operation` can start a local
check or watch a GitHub Actions run. Use a fresh UUID for each operation.
For example, to run the portal tests from a worktree, supply these arguments
with the actual directory, revision and a new ID.

```json
{
  "action": "start",
  "id": "ef8be470-0026-404b-aca6-6bb082190255",
  "brief": "Run portal tests",
  "source": {
    "kind": "local",
    "invocationId": "ef8be470-0026-404b-aca6-6bb082190255",
    "cwd": "/path/to/dev-workspace",
    "argv": ["nix", "develop", "--command", "go", "-C", "portal", "test", "-mod=readonly", "./..."],
    "revision": "COMMIT",
    "inputIdentity": "Clean worktree at COMMIT"
  }
}
```

The service uses the systemd user manager environment. Specify any required
development shell in the command. Keep credentials out of the arguments.
The reply includes the service ID and a private log path. For CI, use
`kind` set to `ci`, `provider` set to `github`, and the repository, workflow
ID, run ID, attempt and commit described below.

After registration the lead can end its turn. The portal sends the result to
that conversation. Check **Resources → Monitors** for progress or use
`status` with the original ID. If the reply was lost, retry the same request
with that ID. A new ID starts a separate operation. Use `cancel` before
handoff to suppress the notification. A running command or remote run
continues. Use the normal service controls to stop a local command.
The portal retires the service after the command exits. The session keeps
its service history, including retired checks. Once a session reaches 256
registered services, use a new session for further local checks.

Use a short, descriptive brief. The Monitors panel shows it for local checks,
along with elapsed time and failure details when the check finishes. Keep
credentials out of the brief and command. If GitHub reads keep failing,
check the requested run, attempt and repository access. A response for
a different run or commit ends the check as incomplete.

### Native verification watchers

The built-in `dev-session-monitor` skill routes a new supported GitHub CI
observation to the runtime reader. It makes bounded read-only requests without a
model utility or native thread. Other long tests, local builds and member-owned
checks use a fresh utility outside the persistent team roster. Each new native
watcher uses the selected installed package's validated catalog and matching
utility policy. A registered native operation freezes the exact package, catalog,
model, effort, instructions and execution policy; retries retain that snapshot.
The lead and saved team settings stay unchanged. A retained team catalog digest
alone is not a resolvable utility package pin.

The portal leaves a cancellable two-second interval after each monitor pass
completes, with session and team admission locks released. Slow delivery work
does not consume that interval. Item and batch budgets, receipt reconciliation
and readiness checks still apply to every pass.

The exact current lead can use `monitor_operation` when the installed runtime
provides it. Start an authorized check with a stable UUID or 32-hex `id`, a
bounded brief and exact source. Use `kind: "local"` with an ordered `argv`,
canonical absolute `cwd`, revision, input identity and `invocationId` equal to
`id`. Use `kind: "ci"` with the repository, provider, workflow and run IDs, run
attempt, and tested commit. Use a new operation for a command rerun or another
CI attempt. If a start is uncertain, check `status` and retry the unchanged
request with the same ID rather than creating a second watcher or command.

After a lost reply, the exact lead can request
`{"action":"status","id":"0123456789abcdef0123456789abcdef"}`.
Use the original ID. Without a selector, lead status lists native operations
for the current lead and session incarnation. Utility status without a selector
still returns only that utility's operation. Both `status` and `cancel` accept
`operationId` as an alias for `id`.

A local start that returns `phase: not_registered` failed before registration.
For `reason: capacity_full`, inspect the other native operations first.
A by-ID `not_found` means neither store contained the ID at lookup time.
To abandon a timed-out request, cancel that ID before choosing a replacement.
A `not_found` cancellation also prevents a late start from registering that ID.
If the transport fails or storage cannot be verified, keep the same ID.

For registered operations, check `phase` and `sourceState` separately.
The phase tracks the utility through `registered`, `launching`, `launched`
and `terminal`. Only a native turn receipt proves utility acceptance.
If the runtime proves the assignment was never submitted, it returns
`registered` and explains the failed stage in `launch.detail`. The lead can
retry the unchanged request with the same ID when the current authority still
admits that utility, or cancel it. A `launching` phase without a receipt leaves
the launch unresolved. The portal makes bounded attempts to recover the
original receipt without resending the assignment.
Cancellation returns `cancelled_before_launch` when the source was still
unlaunched and cannot start, or `cancelled` otherwise. The watcher still
occupies a slot while thread creation or submission is unconfirmed. Keep
checking the original operation when proof is delayed.

For new local assignments the utility invokes the supplied launcher once.
It runs the exact arguments in the requested directory. A source starts as
`not_launched`. The launcher records `launching` before attempting to start
the process, then `launched` or `failed_to_start`. A crash across process
creation can leave `launching` indefinitely. Reconcile the original attempt
and never repeat it. Older accepted assignments without a process receipt
return `unknown`. Check the command tool's output and exit status for the
result. Lead delivery can still be pending after the process has finished.

The start acknowledgement identifies `executionOwner`. For a new supported
GitHub CI source it is `runtime-ci`, with a durable observer record and no native
launch. The worker reads only the exact existing run attempt, at least fifteen
seconds between starts and a five-second budget per request. Poll errors keep
the previous validated snapshot; they do not imply failed CI. A terminal validated
source follows the ordinary immutable-outcome delivery path. The runtime rejects
unsupported providers without falling back to a model watcher. Same-ID retries of
retained native operations keep `executionOwner:"native"`, their frozen utility policy
and exact native launch receipt. After confirming that registration, the lead
can end its turn while the runtime retains responsibility for outcome delivery.
A native utility can report at most one escalation and one terminal outcome
through
its own native caller identity. After escalation, it retains run ownership and continues
only the observation and cancellation already authorized in its brief. The API
has no reply or reassignment channel. A terminal pass or failure includes the
authoritative exit status or CI conclusion. Before reporting it, the utility
accounts for every operation-owned code cell and tool session and finishes or
joins all other such work. It awaits the reporting call and finishes its current
reporting cell before ending the turn. If any identity or completion is uncertain,
it reports `incomplete`, with exact known identifiers and unknown effects in
`stillRunning` and supporting `evidence`. An idle turn or the source command's
exit alone does not establish completion of that work. This grants no new kill
or rerun authority. A utility that ends without reporting produces an incomplete
outcome.

When the source exits with a nonzero status and all owned work has ended,
report `failed` with that status. This includes a shell syntax error in the
source. If `monitor-source` refuses to start the process or cannot confirm
its launch, report `incomplete`. Describe any checks that never ran in
`detail`.

New terminal `passed` or `failed` reports require empty or omitted
`stillRunning`. Put details of completed work in `detail` and `evidence`; even the
text `none` is a nonempty still-running value. A canceled command or CI run can
report `failed` with its authoritative result once all effects are accounted for.
Unfinished or uncertain work requires `incomplete` with exact known identities
and unknown effects in `stillRunning`. Historical immutable reports remain
readable and accept exact retries. A historical report with nonempty
`stillRunning` continues to block lifecycle changes until the evidence
resolution described below. The runtime does not interpret or rewrite the
report text to clear that block.

Status separates utility launch, outcome and lead delivery. After the worker
proves native termination, it records `launch.state: terminated` with
`terminatedAt` and `termination`. Older retained records may still say `running`
with a termination timestamp; inspect all these fields. Neither native termination
nor a terminal `incomplete` report proves that external work ended. Delivery can be
`pending`, `held`, `submitting`, `accepted` or `canceled`. An eligible idle lead
receives a new native turn; a busy lead receives steering. Stored events and
queued inputs alone do not prove activation. Inspect the native receipt and
actual turn/history before claiming that the lead resumed. Provider pauses,
user/approval waits, stopped sessions and unresolved native submissions hold
delivery. Portal restart reconciles durable state. Native restart requires
ordinary explicit lead activation before an eligible saved outcome can deliver;
the utility and command are never automatically restarted.

`cancel` revokes unsent continuation for that operation. It does not interrupt
the utility or command, erase reports or recall already accepted input. The
exact lead can record an immutable `resolve` acknowledgement with the operation
ID, stable resolution ID, nonempty evidence and detail when external effects
have been established. Its evidence must account for the source and every known
operation-owned code cell and tool session; known uncertainty stays fenced.
Native quiescence and known exact receipts are still required. Resolution clears
only the external-effects fence; it sends no wake and changes no original source,
outcome or receipt. Identical retries return the
same resolution, and conflicts refuse. Stop, archive and package transitions
retain their checks for active threads or turns, unknown launches/receipts and
reported unresolved effects. Archival before bootstrap requires exact native
archive proof; retain refusal or recovery state when the
pinned native runtime cannot provide it. Do not assume all fresh-thread
cancellation cases support retirement without testing that boundary.

If cancellation is observed before any command attempt, the utility leaves the
source unlaunched, reports terminal `incomplete` without an exit status, accounts
for its cells/tool sessions, and ends its turn. A registered utility checks its
own status with `{"action":"status"}`. Its report has no `id`, `operationId`,
`threadId` or recipient selector. For example:

```json
{"action":"report","slot":"terminal","outcome":"incomplete","detail":"Canceled before source command launch","evidence":["No source attempt; every operation-owned tool call completed"]}
```

Replace the example evidence with actual observations. A command that never ran
has no authoritative exit status and cannot be reported as passed or failed.
Cancellation suppresses delivery of this report to the lead; status retains it.
A utility must finish after reporting rather than wait for its own launch state
to change. If it already attempted the command, it observes that same attempt
within the original authority and retains any uncertainty.

For an accepted utility that produced no command output, inspect its exact tool
history and reconcile every known cell/session. A bounded process check can
support that evidence, but absent processes or output alone do not prove that a
command never ran. Cancel unsent continuation when required, then wait for exact
native quiescence before recording `resolve` evidence. An active utility or an
unknown submission remains fenced even if the process check is empty. Preserve
the original operation and its frozen prompt; do not start a replacement to
repair it. The runtime never replays an accepted command turn during recovery.

For retained native CI observations, use the existing `resolve` action after
proving that all local observation work has ended. Remote CI may remain queued;
the evidence does not assert remote completion. Exact lead ownership, native
quiescence, known receipts and the immutable original report remain required.

Ordinary accepted archival quiesces the runtime reader and waits for its exact
owned request to join before detaching. CLI callers publish intent and release
session locks while waiting for the owning worker's receipt; they never signal a
reconstructed PID. Lost or uncertain handles remain blocked. Detachment stops
future polls and unsent delivery, without fabricating CI success or sending a
wake. Revival does not resume observation. Resource and native safety checks and
normal readiness before file removal remain mandatory. See
[archive recovery](session-archive-recovery.md#local-ci-observation-before-archive).

Automated native proof covers the retained thread and turn, prompts, queues and
submission ledger, not a complete cell or tool-session inventory. Accounting for
those effects relies on the utility's reporting. An unreported surviving cell
remains a limit of this contract, and native archive behavior with such a cell
has not been verified.

Member-owned checks and runtimes without this capability use native delegation.
The parent keeps its turn active, does independent work and uses interruptible
native waits until the watcher reports. Native messages do not establish a
supported way to start a new turn for an idle parent. Planning, diagnosis, code
changes, review and acceptance remain with the parent. The skill does not
initiate deployments or unwanted CI waits.

Automatic skill selection is enabled. To require this workflow, add a brief rule
to the consuming workspace's instructions:

> Use `dev-session-monitor` for authorized long verification. For a new managed
> GitHub CI observation, verify the runtime execution owner without launching a
> model watcher. Use fresh native watchers for local commands and member-owned
> checks; delegate uncertain-duration integration tests and builds before launch.
> Keep known quick checks inline and preserve the parent model and effort.

It can also be requested explicitly with `$dev-session-monitor`. The
[skill](../skills/dev-session-monitor/SKILL.md) defines the brief, watcher
boundaries, result format and visible fallback when delegation is unavailable.
Callers supply any project-specific deadlines and escalation rules. An unmanaged
session uses an explicit applicable caller or site policy; if none is supplied,
the parent visibly performs the monitoring rather than inventing a watcher
lineup. A watcher owns newly launched commands; an existing run needs
independently accessible status and logs rather than an assumed transferable
parent tool handle.

The runtime retains launch and notification state, without retrying verification
commands or accepting results for the lead. Native delegation still has parent
waiting overhead. Full logs remain available for diagnosis; compact reports do
not imply a particular allowance saving.

The first direct registration durably creates
observer state. Any retained observer directory, including malformed or unreadable
state, requires packages declaring `monitorObserverStateSchema:1` and
`monitorObserverLifecyclePolicy:1`. Reading absent state creates nothing. Deploy
the complete worker, CLI, reader and skill before using this state. Recover
forward with a capable package; do not delete records or rewrite old outcomes to
make an older package eligible. Native operation schema and policy remain 1.

Profile activation installs the skill and selects the CLI. The monitor tool
also needs a compatible `team_reporting` helper. Updating the CLI does not
replace a running helper or change the executable in the App Server's startup
registration. An inventory verification error means the helper did not submit
that call. An older helper may report this as an ownership refusal. See
[helper compatibility checks](workspace-portal.md#monitor-reporting-helper-compatibility).

Monitor records live in a separate versioned private store. They do not change
session manifests or rosters. The runtime refuses packages that cannot read the
operation contract while those records exist. Follow the ordinary forward-only
recovery path; do not remove records to select an older reader. The
[portal contract](workspace-portal.md#runtime-monitor-operations) describes caller,
receipt and compatibility rules. If the skill or capability is unavailable,
report the fallback once and use active-parent monitoring only when you know
there is no registration and no uncertain launch. If a prior submission is
uncertain, inspect the original ID instead of starting the command again.

## Documentation during development

The package includes the `dev-session-documentation` skill. It is available for
normal automatic skill selection and can be requested explicitly with
`$dev-session-documentation`. Workspace instructions can require it for
substantive development and operational work. The agent performing the task owns
the documentation while it has the relevant context.

Read the project's documentation entry point and the relevant subsystem pages
at the start. Add or update useful explanations as decisions are made and the
implementation settles. Choose the smallest useful form: a comment or paragraph
may explain a local fix; a consequential choice may need a decision record; an
ordered migration needs deployment and recovery guidance. Routine authoring is
part of development and follows the task's existing scope and permissions.

### Where information belongs

The [authoring skill](../skills/dev-session-documentation/SKILL.md) chooses
destinations by applicability, useful lifetime and owner. Feature explanations
describe the system at the documented revision. A rollout record describes one
deployment and becomes historical evidence when that deployment finishes.

| Information | Location |
| --- | --- |
| Current goal, approach, unresolved choices | Session `plan.md` |
| Current status, next actions, verification evidence | Session `state.md` and linked artifacts |
| Supported behavior, accepted rationale, invariants, failure semantics | Owning project's documentation |
| Repeatable deployment, operation, diagnosis, recovery | Separate project operations documentation, or the site configuration repository for site-specific steps |
| Instructions for a supported upgrade path | Project upgrade guide with source and target versions or schema boundaries |
| An individual rollout's plan, revisions, results and rollback preparation | Session rollout record; a dated deployment-repository record only when local policy permits it |
| Temporary branch state, review fixtures, disposable database resets | Session records |
| Reusable development-environment lessons | Workspace notes under local conventions |

The skill's [directory and README convention](../skills/dev-session-documentation/SKILL.md#directory-and-readme-convention)
gives concrete homes for new reference, how-to, operations and upgrade pages.
Existing subsystem homes and renderer layouts remain valid equivalents. Create
only directories with content; no fixed document bundle is required. Keep the
root README as the entry point for purpose, basic start and grouped links,
with prerequisites needed to use those start commands safely. Specialist test
profiles, operational sequences and execution records belong in linked topic
pages. A one-time checklist remains rollout material even without dates or
commit hashes.

For each surface, identify its reader, task and next decision, then choose the
depth that serves them. Keep overviews lean and link to dedicated, curated
reference for fuller supported behavior, concepts, constraints and examples.
Command manuals must still provide useful syntax, options, behavior, examples
and safety guidance on their own offline; links do not replace that help.
Implementation mechanisms and test rationale belong with code and tests, not in
user reference, while supported behavior must not require reading source. Short
necessary overlap between surfaces is useful when kept consistent. These are
reader needs, not a page quota, catch-all document or universal layout migration.

Keep lasting compatibility constraints with the component and reference them
from operational procedures. Separate mixed passages by meaning. For example:

- A transaction's promise to retain ownership on rollback belongs with its
  feature behavior. Steps for reverting deployed software belong in operations
  or upgrade guidance.
- A recovery procedure that operators can repeat belongs in operations docs.
  A particular recovery's commands, affected machines and observed results
  belong in its operational record.
- A supported schema transition needs an upgrade guide that other upgraders
  can find. Resetting a disposable database from an earlier unmerged branch
  revision belongs in that session's records.

Maintain reusable procedures as supported operations change. Identify upgrade
applicability by actual source/target releases or state boundaries. The owning
maintainer must explicitly retire a supported path with evidence covering old
state, backup restoration and rollback; a completed rollout alone does not end
support. If that evidence is unknown, retain the instructions and mark their
applicability unresolved. Historical deployment records retain what happened;
they do not serve as the current operating procedure. Reorganization must
preserve prerequisites, failure conditions, compatibility and recovery guidance,
as well as old anchors or forwarding links needed by callers.

Give each cross-project contract one authoritative home and link its consumers
to it. Project documentation should make sense without access to a private
session archive. Follow the project's existing layout, including its generated
manuals or external documentation contracts, and link new pages from its README
or documentation index.

A decision record explains the context, choice, actual alternatives considered,
consequences, and conditions for reconsideration. Capture the reasons while they
are known; source code alone cannot establish a past author's intent. Identify
inferred explanations and unresolved questions. Mark proposed and superseded
decisions, and link to the accepted replacement when there is one.

Session state distinguishes a prepared rollout from an executed and verified
deployment. Operational instructions include prerequisites, ordering, expected
results, and recovery limits, with unverified steps identified.

### Plans, state, and handoff

New plans include Decisions and Documentation sections. New state files start
with Status, Next actions, and Documentation before repository and verification
information. These prompts guide authoring; they do not impose a document count,
line limit, or new completion gate. Existing required lifecycle front matter and
creation markers retain their meaning.

Keep the current summary easy to scan. Summarize superseded checkpoints and link
detailed commands, failures, and review evidence. Link project documentation
from the session instead of copying it. Save session files beneath `work/<slug>/`
and link them from the plan or state. Regular files appear automatically in
Files, including Git-ignored and unregistered files. Archived sessions use their
preserved `archive/<slug>/` root with the same session-relative URLs. Repository
documents stay in their repositories and can be linked from the plan or state.

`dev-session artifact add` is deprecated. It accepts the old arguments and
options, prints a notice and exits successfully without changing a manifest,
label, receipt or session file. It does not require `--label` or a running
conversation. Existing artifact declarations remain readable.

Before review, reconcile the documentation with the final code, tests, and
observed deployment behavior. Include relevant documentation paths in the review
packet and check placement as well as completeness. Feature docs should remain
understandable without knowing a branch's rollout status. At handoff, summarize
the documentation changes or briefly explain why none were useful. Preserve the
workspace's tracking commit cadence and finish
this work before archival. Improve older documentation when related work touches
it; historical backfills are separate tasks.

### Design and package compatibility

Documentation depends on task context and judgment, so its quality is assessed
through the normal development review. A required collection of empty files
would not demonstrate that a design or deployment is explained. Ordinary
Markdown and the existing artifact catalog keep the documents readable by
projects and sessions using earlier package generations.

The built-in skill travels in the existing schema-1 skill catalog. Extensions
can add other skills but cannot replace `dev-session-documentation`. Activation
installs the selected catalog's links; rolling back to a preceding package
removes this managed skill link while preserving authored documents and other
unrelated files.

Session restart and revival preserve existing plan and state content. Creation
recovery accepts the current generated templates and the immediately preceding
ones, including already seeded requests, without converting old records to the
new layout. It continues to reject modified partial drafts. Unfinished forks
and current creation operations retain their existing package-transition gate;
complete them with their originating generation before switching packages.

## Communication between sessions

Use the [communication tool or portal tab](session-communication.md) after the
user approves a pair. Either lead may send and reply; members remain scoped to
their own lead.

## Team members

Members explicitly return results and blocking questions through `report_to_lead`.
The workspace daemon installs that host-side tool at startup and routes native
caller metadata to the member's own current lead. Use one stable message ID per
report and keep it unchanged for delivery retries. The tool returns a native
submission receipt; the lead still checks actual work completion separately.
Do not invoke the host locking CLI inside a member sandbox or change access to
work around a missing tool. See the [portal reporting contract](workspace-portal.md#installed-team-policy)
and [upgrade/recovery guide](team-reporting-upgrade.md).


`dev-session attach` continues to attach the root `lead` conversation in tmux.
Team members are independent persistent Codex threads and do not create extra
tmux panes. Choose an installed team when starting a session, or manage members
later from the portal's Team tab or CLI:

```sh
dev-session start api-token-rotation --team delegated --goal-file request.txt
dev-session team list api-token-rotation
dev-session team preset api-token-rotation delegated
dev-session team add api-token-rotation implementer --model gpt-6-sol --effort xhigh
dev-session team assign api-token-rotation --to implementer0 --message 'Implement the approved plan.'
```

For allocation, use `dev-session team list api-token-rotation --compact`.
It reads the same live roster and keeps member addresses, purposes, saved
access, model settings and state. Omit `--compact` for full instructions,
presets and history. Check capacity with the owner before assigning more
work. A ready member can still be busy.

In a managed Snajpagent Full Team, the running lead can use its command
tool to run `dev-session team list <session> --as-is --compact` for its
own session. With or without `--compact`, the lead sees only each member’s
address, role, purpose, saved access and initialization state. A member
can be ready and still be busy. Check availability before assigning work
and use native IRC to see who has joined the team room.

With or without a goal, use `report_to_lead` immediately for blockers,
conflicts and decisions that require the lead. Always send a concise final
result, even if the lead is busy. Include what changed, the revision or
evidence and the next action. Keep intermediate progress and failures you
can fix in your own record. Delivery confirms receipt. The lead still
checks the result before assigning more work.

In a Codex session, a team assignment shares runtime and team ownership with
conversation reads and sends to other recipients. Native sends to the same
recipient remain serialized, including receipt recovery. Lifecycle and provider
changes, roster changes and member settings retain exclusive ownership. A stalled
member therefore does not exclude the lead's activity, queue reconciliation or
message admission.

Assignment readiness reads run outside team exclusion with a ten-second limit.
Delivery revalidates the exact roster and current recipient binding under the
team lock. Only legacy fresh-member replacement takes team-exclusive ownership;
a known bound member cannot enter that recovery path. Dispatch also has a
ten-second limit and preserves its original receipt or uncertain-outcome error.
A completed provider switch can finish before the assignment resolves its route;
an archived or changed session still refuses delivery. If delivery is refused or
cannot be confirmed, retry with the same message ID and exact text.

The member roster is isolated to the session. Its compact addresses are stable,
for example `architect0`, `implementer0`, and `reviewer0`; members from another
session cannot be addressed. A site can configure another role, such as
`analyst`, whose members are addressed as `analyst0`, `analyst1`, and so on.
The installed catalog supplies each role's purpose and instructions. A new
session retains the selected team's exact lead and member instructions; adding
a member later uses the currently installed role policy. A fork copies the
source instructions and binds them to the destination session. The instructions
are available on each member's first assignment without sending an earlier
model turn. The Team tab shows member messages and keeps removed members in a
collapsed history section. In the Codex tab, select any ready member to read
its full conversation or message it directly. Its role policy and saved model
settings still apply. Fork, archive, delete, and revive
apply the corresponding Codex operation to all roster members with the root
session.

The root conversation is the lead in both the portal and tmux. The selected
catalog prompt and retained instructions determine design and application
ownership. A Solo lead can investigate, design and edit application code without
automatic specialists. A Lead and reviewer lead also owns design and application
edits and uses its retained reviewer for independent final review.
A Lead-designed lead owns the design brief and assigns
application work to an implementer; a Full-team lead assigns nontrivial design
to its design-purpose member and complete execution packages to its implementation-purpose
members. The design owner writes the design and verification brief before
substantive implementation. Implementers accept either an architect-owned or
lead-owned brief; bounded small edits can use a direct lead brief.

For each new substantive team work item, the lead checks the current roster,
uses ready members with saved settings and suitable access, then integrates
their reports. The lead keeps brief scoping, acceptance inspection, session tracking,
approval-bound coordination and user communication, including required
context-dependent writing. Implementers own diagnosis, source, tests, technical
documentation, quick checks, commits and follow-up fixes, including review
findings. Dependent implementation stays delegated. The lead tracks owners,
acceptance criteria, dependencies and checks, assigns independent packages to
available implementers, and serializes overlapping edits and Git operations.
It waits for reports without duplicating specialist investigation. If the live
roster has no implementer, the lead implements; busy or inaccessible members
require resolving the condition rather than taking their work. Adding,
replacing or reconfiguring members requires explicit user direction. Manual
team controls remain available, and user-directed team changes apply without
restarting the lead. Selecting a team does not assign development packages; a configured observer
receives only scheduled progress checks.

The applicable mandatory-review workflow runs final independent review after
the intended substantive deliverable is complete, all intended changes are
committed and quick checks pass, before long integration tests. Completed
substantive documentation and configuration deliverables remain in scope.
Routine planning, investigation, findings, session tracking and evidence alone
never trigger automatic review. Earlier review requires an explicit user
request, is advisory, and does not replace final review. Having a reviewer in
the preset creates no assignment. Solo uses a temporary standalone final
reviewer without adding a persistent member. The workflow retains whole-branch
history and migration gates and its narrow-fix policy.

The portal binds the lead conversation to its exact workspace and session
before the first user request, with no extra model turn. Reconciliation retains
the saved lead prompt, including an older preset's instructions; active turns
are left alone until they finish. Catalog updates change new-session defaults.
Retries and forks keep the saved lineup, prompts, models, efforts and access.
Shared workspace instructions and installed skills change globally and can
conflict with older saved prompts; updating them does not refresh those prompts
or mutate existing rosters.

Long builds, tests, and workflows use a fresh GPT-6 Luna/low watcher instead of a
team member. That watcher has no persistent roster identity.

### Independent progress checks

A site can include a read-only general-purpose `observer` role in its team
catalog. A ready observer enables automatic progress checks for that session.
Existing sessions opt in by adding the role through the Team tab or
`dev-session team add <slug> observer --as-is`. Adding it uses the installed
catalog; other retained members keep their saved settings. The Settings tab can
pause automatic checks and set their interval from 1 to 1440 whole minutes.
The default is 15 minutes. Use Check now for a single check, including while
automatic checks are paused or the session is idle. It does not unpause checks
or wake an idle lead. A pending check or other active observer work prevents
another check. Removing the observer stops automatic checks.

The portal schedules checks at the session’s chosen interval while the lead or
another development member is actively working. A background worker checks
eligibility once per minute. A newly added observer starts automatically when
a check is due; it does not need a manual assignment or an earlier activation. Fully idle sessions, including sessions that recently
finished work, do not start automatic model calls. Waiting for user input or approval does
not count as work; waiting for a running tool or development member can. The
observer's own activity does not count. Scheduling runs in the portal service
and does not require an open browser or a request from the lead.

Each check supplies session and worktree locations, conversation-log paths,
working-time totals and the open concern. The observer uses tools to read the
actual user request and scope decisions, inspect Git status/diffstats and consult
existing verification output. It reads selected diffs or tests when they matter
to the assessment. It does not need to review every implementation detail.
Session records and transcripts are read on demand rather than copied into the
assignment. Large generated output and locks need context; there is no universal
line-count threshold.

Assessment starts with authorized scope, the current phase and the next
milestone. Useful design progress includes resolved constraints, narrowed
alternatives and clarified invariants or dependencies. Time, zero code changes,
an absent design file, waiting implementers or no preview alone do not establish
a stall. A phase label or a growing document alone does not establish progress
either. When visibility is insufficient, ask for a brief checkpoint at the next
safe boundary: learning, settled and open decisions, dependencies and the next
observable result. Existing notes or a working draft can supply that evidence;
checks require no new document or commit.

Preserve the required design brief before substantive implementation. Release
work when its relevant contracts are stable and it is safely independent. Do not
force parallel work or defer authentication, permissions or other dependencies
without evidence that independence is safe and user scope is preserved.

Small documentation changes and bounded fixes without a delivered milestone
require reassessment after 30 working minutes. Complex work uses task-specific
milestones; the observation interval is not a delivery deadline. Missed
milestones, repeated investigation without new evidence and unexplained churn
can justify a concern. Continued work needs a concrete reason and next
observable result. Existing activity counters report each member separately,
exclude idle and recorded waits, and label incomplete
coverage. Overlapping member clocks are not added together. These counters can
understate effort, especially during tool waits; they do not measure wall time
since session creation. The observer compares milestones and prior observations
and can challenge repeated verification preparation before the time checkpoint.
Necessary long checks can continue with a concrete reason and stopping condition.

Checks have a three-minute deadline and do not enter ordinary automatic retries.
The runtime can interrupt only the exact observer turn it scheduled. Failures
leave development free to continue and appear as unavailable progress status.
Before a new check, recognized stock observer instructions are refreshed on the
same idle native thread. The runtime appends the new policy as a native developer
message, preserving the history, model and effort. Warm resume alone retains old
instructions, and unsubscribe waits 30 minutes before unloading. Pending manual
work or uncertain submissions defer the refresh. A lost response can repeat the
same policy message on retry. Custom instructions remain unchanged; no thread or
shared Codex daemon restart is needed.

Healthy results stay quiet. A concrete concern immediately raises a portal
warning and challenges the active lead. At the next safe boundary, the lead
compares the concern with the current phase and evidence. It can adjust work,
share a checkpoint or explain why necessary design or checks should continue,
with concrete learning or dependency evidence and the next observable milestone.
Its normal update uses `Progress response <key>: <decision and reason>`.
The next check assesses new evidence and identifies the remaining gap if the
concern persists. An on-track result must cite independent evidence; clearing a
concern also requires its exact key and evidence of correction, design learning
or verified necessity. Evidence that the stall premise was mistaken can resolve
a concern without code delivery. A promise or acknowledgment cannot clear it.
An unavailable conversation path or timing sample does not prevent an assessment
based on other inspected evidence. Use
unavailable only when essential information cannot be obtained. A check
finishing after work goes idle records its result without waking the lead.

Progress checks are advisory. They cannot reassign work, cancel development
checks, waive requirements or approve a change. They are separate from final
independent review and long-check monitoring. Keep verification batches tied to
concrete delivery risks, expected effort and a stopping condition. Reassess an
overrun before adding checks; preserve successful evidence for its actual scope.

Progress records are private optional files under the user-state directory,
separate from roster and lifecycle formats. A pending request retains its stable
submission identity across portal restarts. An uncertain outcome never permits a
replacement request. Packages predating progress checks ignore these records. Earlier observer
packages can read the additive fields but retain their earlier resolution rules. Package transitions retain their normal generation and recovery
rules. Existing rosters do not acquire observers through a package update.

### Team execution access

Schema-6 team catalogs set `execution_access = "full_access"` for all retained
and new members and verification utilities. This includes Nix daemon and network
access. Assigned role instructions still govern editing and review work. See the
[installed team policy](workspace-portal.md#installed-team-policy) for retained
state, peer messaging and package compatibility.

## Attaching and syncing

```sh
dev-session attach api-token-rotation
dev-session resume api-token-rotation
dev-session fork api-token-rotation alternate-approach
dev-session sync api-token-rotation
dev-session stop api-token-rotation
dev-session archive-check api-token-rotation --json
dev-session archive api-token-rotation
dev-session archive api-token-rotation --abandoned
dev-session revive api-token-rotation
dev-session delete api-token-rotation
dev-session list
dev-session current
dev-session url
```

Use `dev-session attach SESSION --member ADDRESS` to attach to a ready
managed snajpagent member. Omit `--member` or use `--member lead` for the
lead. The selected installed package must be able to verify the retained
creation and current writer. After a Team resumes, attach waits for the
published replacement Team. Attach opens the existing conversation in the
terminal. The portal continues to show the same history and keeps its unsent
draft. Closing the terminal leaves the conversation available for a later
attach.

For Team IRC choose the original lead or member when attaching, then use
that native client's operator query tab. Use `/query` to open a live chat.
For a saved chat, select the existing query tab and use `/history` to see
that operator's local copy. Saved queries can be read with a verified
live owner after withdrawal or a separately authorized Revive. Keep an
uncertain Send tied to its original receipt. See
[Team IRC and saved private conversations](workspace-portal.md#team-irc-and-saved-private-conversations).

Session listing reads Pi authority with the Pi reader. Pi sessions show
`TMUX=none` because they do not use tmux. Worktree registration, comparison capture
and removal validate the ready Pi session and its original creation evidence
before changing repository records. These commands preserve the session identity
and do not start a native conversation.

Lookup commands accept a short name when it resolves to exactly one known slug
from `work/`, `worktrees/`, or managed tmux sessions. If multiple slugs match,
the command fails and prints the candidates. Use the full dated slug directly
to avoid ambiguity. The `--as-is` option is only needed when a command must
treat an input as a literal slug before that slug is known to the workspace.

`fork` creates a new dated session with a native copy of the source Codex
conversation. It copies no worktrees, tracking content, artifacts, or
development clusters. Use `--model` and `--effort` to override the inherited
Codex settings. Use `--provider` to pin the destination provider; omitting it
follows the workspace default independently of the source session.

Pi forks inherit each member’s provider, model, reasoning level, access and
instructions. Worktrees, files and development
clusters stay with the source session. The operation copies every started
member of the saved team, including an original Solo session that has never added
a member. The selected member stays selected; `dev-session fork SOURCE DESTINATION --member
reviewer0` selects a member explicitly. Pi rejects provider, model and effort
overrides during Fork; use Configure in the destination afterward.

Every started Pi team member must already be loaded and idle. The operation
refuses the whole fork if a member is unloaded or archived, before reserving a
destination. The operation preserves never-started reservations for their first real assignment
and keeps removed-member metadata. It sends no initial prompt. An interrupted
fork retains its destination and reserved IDs; retry that same destination to
recover a matching copy. See [Pi fork proof and recovery](pi-runtime.md#native-independent-fork)
for the persisted formats and package compatibility boundary.

`sync` creates one managed tmux window for every git worktree under
`worktrees/<slug>/*`. It removes only managed windows whose worktree path no
longer exists, and it leaves user-created windows untouched.

`resume` restores terminal authority and portal access for the exact retained
Codex conversation. It reads saved history without loading the thread or
starting work. A ready creation or an ordinary retained manifest, positive
native identity and submission evidence, and the selected runtime provenance
are required. An interrupted terminal recovery reuses its start journal and
tmux identity. Conflicting lifecycle work must finish first.

After a host or App Server restart, the portal automatically restores sessions
whose durable recovery intent was enabled while they were running. Saved
messages, queues and active goals wait for user action. **Continue** activates
the existing queue or active goal; when neither exists it queues one visible
continuation prompt. An idle session with no queued work or active goal opens
without a recovery notice. **Send** can activate that conversation after applying
its selected mode. Handle older queued work or an active goal first. Retained
team members stay on hold until addressed or assigned. **Resume session**
restores a stopped session; **Retry recovery** retries a failed restoration.
The composer keeps its draft during these status
updates. A portal-only restart preserves work on the same App Server.

The restored-session banner's X hides the notice without continuing work. The
server remembers this choice across reloads and browser visits. A later runtime
restoration shows a new notice only if saved work remains. Queues and goals stay
paused until you explicitly activate work. Dismissing the notice sends no
continuation message.
The composer and mode controls remain available for manual input. Existing local
waiting messages require **Resume sending**, which preserves their original IDs.
Opening the session does not resend them. See the
[portal recovery contract](workspace-portal.md#session-recovery-after-runtime-loss)
for message delivery and package compatibility details.

`stop` only kills the exact managed tmux session and leaves all files and
worktrees in place. It asks you to type the exact session slug before making
the change. Use it when you want to pause terminal access without archiving the
initiative.

`stop` also disables automatic restoration. Archive disables restoration and
execution permission; delete removes the matching private recovery record.
Explicit `start` or `attach` permits the retained root to run. `sync` leaves a
recovered conversation on hold.

`current` prints the active slug and nothing else. It resolves the slug from the
managed tmux session environment, the caller's exact managed tmux pane, or a
cwd under `work/<slug>` / `worktrees/<slug>`. It never falls back to tmux's
server-current session when called outside a tmux pane. It exits with an error
when no active session can be found or when those sources disagree. Codex
instances should run it before creating a new initiative slug. The helper
accepts session identity only when both `DEV_SESSION_SLUG` and the
canonical `DEV_SESSION_WORKSPACE` match. It filters managed sessions
owned by other workspaces from listing and short-name lookup.

Managed sessions created before workspace identity metadata was introduced are
not adopted automatically. Inspect and stop such a session manually after its
writers are quiet, commit its active tracking, then restart the same slug with
`start --as-is` and a new initial request. Existing symlinked workspace paths
are recognized and normalized automatically.

`url` prints the permanent portal page for the selected initiative. It accepts
the same short-name and `--as-is` forms as the other lookup commands. The page
continues to work after archival because the portal scans both `work/` and
`archive/`.

`delete` discards a development session after explicit confirmation:

```sh
dev-session delete api-token-rotation
```

The command requires an interactive terminal and asks for one `y/N`
confirmation. There is no noninteractive confirmation flag. The command
independently inventories each canonical worktree owned by the exact session,
including its repository identity, branch, head, and dirty state, then retires
the matching Codex thread, releases configured development clusters, removes
the worktrees, stops the managed tmux session, removes runtime authority, and
moves the tracking directory and creation journal to private recovery storage.
It records each completed phase in a private journal, so rerunning the same
command safely continues an interrupted deletion instead of repeating
irreversible work.
Each persisted phase is printed in plain language. The browser uses the same
journal to show progress and elapsed time while the command continues in the
background.
The journal is also a slug tombstone: starting, reviving, attaching, changing
worktrees, or starting new cluster work for that slug is refused until the
original `delete` command finishes. Thread retirement records its intent before
contacting Codex, durably records a unique cwd-bound thread before archiving it
when creation lost its ID, and recognizes that exact thread when it is already
archived. A known thread
must remain reachable; an unavailable portal or App Server stops deletion for a
later retry instead of orphaning the conversation. Successful retirement prunes
that thread's durable send and queue attempts.
Recovery state is stored under:

```text
$XDG_STATE_HOME/dev-workspaces/removed/<workspace-id>/
```

The session disappears from active and archived discovery. Git branches are
retained. The recovery directory is private to the user and contains metadata
that identifies the original workspace and slug. It must be outside the
tracking directory, creation journal, initiative worktrees, and cluster state
or socket directories; deletion refuses an `XDG_STATE_HOME` that would place
recovery data inside state it will destroy.
If the tracking directory was
already committed, `delete` fetches `origin/master`, requires the shared
checkout to be a compatible `master`, rechecks the fetched remote immediately
before the commit, and commits only the exact tracking deletion. It preserves
unrelated staged and unstaged changes and does not push.
This prevents a fresh checkout from rediscovering a successfully deleted
session.

Worktrees with changes reported by ordinary `git status --porcelain` are
refused unless `--force` is passed. Detached worktrees and paths outside the
exact initiative group are always refused. Cleanup delegates removal to
`git worktree remove`; if Git refuses a worktree, resolve the reason and retry.
Missing or stale `portal.yml` repository entries do not block deletion when the
actual worktrees can be proven to belong to canonical workspace repositories.
Symlinks, unmanaged entries, foreign repositories, path escapes, and ambiguous
ownership are always refused. `--force` permits dirty worktrees and interrupts
active lead and independent team-member turns, waits for each turn to stop, then
archives their threads. The wait is bounded; a member that does not stop leaves
the deletion journal retryable. Non-forced deletion and strict completion archival
require every member to be idle. A forced deletion can also retire a member
whose thread was confirmed while member creation remained unfinished; a missing
thread identity normally blocks deletion. During an unfinished direct-team
creation, deletion can mark an unconfirmed, unbootstrapped member reservation as
`removed` if its native start was attempted and both initial-request flags
explicitly record that the request was neither attempted nor sent. The private
recovery file `team.json` retains the project identity, start attempt, settings
and removal time. The native outcome remains unknown: a thread may still appear.
Deletion preserves the project and neither adopts nor initializes that thread.
The deletion journal must durably reach `thread_retiring` before saving the
removed record. An interrupted deletion resumes the same journal and preserves
the removal time. Other missing identities still require resolution before
deletion. If a non-forced attempt stops at an
active turn, rerunning it with `--force` records a one-way upgrade and resumes
the same journal. Forced deletion still requires the interactive `y/N`
confirmation:

```sh
dev-session delete api-token-rotation --force
```

Use `delete` only when you mean to discard the whole session. Completed and
abandoned initiatives normally use `archive`, which preserves their durable
record in the portal.

## Temporary services

Start temporary previews and experimental candidates through the session service
launcher so archival can stop them before removing their scripts, assets or
dependencies:

```sh
dev-session service run SESSION --as-is --name preview --cwd /path/to/checkout \
  --json -- /path/to/server --port 8080
dev-session service list SESSION --as-is --json
dev-session service stop SESSION --as-is --id RESOURCE_UUID --json
```

Ready Codex, Pi and managed Snajpagent sessions can start and stop registered
services. For Pi and managed Snajpagent, the launcher verifies the retained
creation or fork against the current session identity and runtime authority.
If that proof is missing or inconsistent, the launcher leaves the registry
and service manager untouched.

Registered services run in separate systemd user units and resolve host paths.
Use a private shared directory outside the session's bound `/tmp` and
`/var/tmp` for the working directory, wrapper, data, logs and socket files.
Choose a short path for Unix sockets. Use an immutable store executable or a
wrapper in that directory. Set `TMPDIR` explicitly to the shared path when the
service and caller need shared temporary files. Keep those files available
until the service is verified retired.

For service commands, the launcher supplies a missing `XDG_RUNTIME_DIR` as
`/run/user/<effective-uid>` and a missing `DBUS_SESSION_BUS_ADDRESS` as
`unix:path=<runtime-dir>/bus`. It preserves nonempty configured values. A manager
connection failure before registration requests no launch and leaves an existing
empty registration unchanged.

Each launch gets a resource UUID and a separate transient systemd user service.
Repeated labels do not replace an earlier candidate. Registration is durable
before launch. Ordinary children and grandchildren stay in the service's cgroup
and share its cleanup policy. The launcher requires unified cgroup v2 and fixes
the service's restart, placement and stop properties. Commands that deliberately
move into another unit, remote servers and independently managed containers have
separate lifecycles.

If the session needs a Codex conversation, create it before registering the first
service. A session without a conversation can run services and use its ordinary
authorized stop, archive and delete operations. It cannot add its first
conversation while registration history remains; use a separate session for that
conversation. Existing conversations keep their normal start, resume and revival
behavior.

Choose a UUID, pass `--id UUID` to `run` and save the ID, label, working directory
and argument array. Retry with those exact values after a lost response. The
launcher reconciles that exact service instead of starting another copy. A
different request with the same ID refuses; a retired ID cannot be reused. Use
`list` to recover the ID of an interrupted launch when the caller did not save it.

Starting or stopping a service waits for ongoing session checks to finish. If
another command is changing the session, the launcher can still report it as
busy. Retry the same saved request after that command finishes.

If initialization failed before the resource UUID was recorded, there is no
saved request to replay. After resolving the failure, the caller can use that
UUID for its first registration. Once a resource row exists, retries must
preserve its exact saved request.

`list` reports current registrations and retained retirement history. A running
unit does not establish HTTP readiness. Exited and failed candidates remain in
the current count until verified cleanup retires them. An unavailable systemd
observation reports unknown state while preserving known registry membership.
The public JSON omits commands, environment and private unit/cgroup details.
Listing never starts services, retries cleanup or updates inactivity.

Services can remain available through idle conversations and feature integration.
An admitted new launch resets automatic-archive inactivity; service uptime,
polling and stop progress do not. An authorized archive or delete stops every
registered candidate before its first supporting-file removal. Systemd sends
SIGTERM and escalates after 15 seconds; cleanup allows at most 20 seconds per
resource for native calls and verification. Cleanup keeps the lifecycle operation
pending if it cannot verify shutdown. Retry its original command as described in
[archive recovery](session-archive-recovery.md#registered-temporary-service-cleanup).
Revival retains retirement history and does not restart services.

Before registering a managed Snajpagent service, ensure the installed lifecycle
helper supports its registry. In a split deployment where the updated helper
is available through a checked viewer, use that viewer's absolute
`bin/dev-session` for service commands and any later authorized archive,
delete or revive.

After the first registered service, use the compatible portal and its adjacent
dev-session for all managed lifecycle operations, even after the service retires.
Do not reconnect an older portal. Its Delete action can stop the session before
it detects the incompatible service registry. Keep the compatible release rooted
and recover forward. Preserve the registry for recovery.

Existing unregistered services are outside this inventory. The launcher does not
discover, inspect or adopt them, and their presence adds no archival check. A
session that has never registered services keeps its ordinary lifecycle behavior.
The registry retains at most 256 records and 1 MiB, including retirement history;
it refuses launches beyond those limits without discarding ownership evidence.

### Temporary database sockets

For a temporary database, keep the socket path short and visible to both the
service and its clients. Allocate scratch once under a shared disk directory,
rather than the Pi session's private `/tmp`. For example:

```sh
umask 077
mkdir -p "$HOME/.cache"
service_scratch=$(mktemp -d "$HOME/.cache/dev-session-db.XXXXXXXX") || exit 1
service_socket="$service_scratch/db.sock"
```

Save this path and the service UUID before launching. Linux pathname Unix
sockets allow at most 107 bytes, including the directory and socket name; choose
a shorter shared directory if needed. Verify the chosen location uses disk
storage when memory-backed scratch would be unsuitable. The directory created
by `mktemp` is accessible only to its owner.

Initialize disposable database data with the project's pinned tools. Keep the
wrapper, configuration, data and logs in this shared directory, and set the
service's `TMPDIR` to a subdirectory there. For MariaDB, run the foreground server
with `--socket="$service_socket"` and `--skip-networking` through
`dev-session service run`. Use the same absolute socket in the client
configuration or database URL; encode it as required by the URL syntax. Clients
and tests can keep their normal checkout working directory. A successful query
through this socket establishes database readiness; a successful launch alone
does not.

After a lost launch response, reuse the saved scratch path, UUID, label, cwd and
complete argument array. Do not run `mktemp` again as part of that retry.
Preserve the directory and receipts while launch or shutdown is uncertain.
Stop the exact registered service through `dev-session service stop` before
removing its supporting files. Remove only the directory allocated for that
attempt after confirmed retirement, or after proving that no registration or
launch occurred. An unconditional exit trap must not remove it.

This cache directory is caller-owned supporting data. Service stop and session
archival do not remove it; the caller is responsible for its file cleanup after
the service is settled.

## Archiving and reviving an initiative

### Automatic archival

Automatic archival is disabled by default for each workspace. Enable it with
`dev-session auto-archive enable`. The hourly user timer applies these rules in
order:

| Session | Inactivity | Outcome |
| --- | --- | --- |
| Explicit `lifecycle: complete` | 1 day | Complete |
| Active, with all registered and additional feature branches merged | 7 days | Complete |
| Active, with no registered repositories or owned worktrees | 14 days | Abandoned |

The completed outcomes require the same exact local/remote merge proofs as
manual archival. Removing a worktree does not remove its registered branch or
qualify the session for the 14-day rule. Already abandoned sessions require
manual archival. Auxiliary-only checkouts do not qualify an active session for
the empty rule. The archive retains the conversation, tracking and branches.

New conversation activity, content changes to plan/state or declared artifacts,
repository registrations and feature-head changes restart inactivity. Dirty
worktrees block archival; returning to clean starts a fresh period. Portal
visits, polling, file touches and routine runtime metadata updates do not count.
Conversation activity comes from the latest actual turn's ID, status and recorded
start/completion times, together with observed requests and queued message
identities. Model, effort, name and `updatedAt` changes are administrative data.
The session observation includes the exact root and every nonremoved retained
member. A missing historical timestamp is reported as unknown rather than
invented; a verified turn identity can still start observation-based grace.
Unknown conversation activity, active turns, pending requests, queued messages
and incomplete lifecycle operations prevent a new automatic archive.
The passive scan holds shared transition and session locks, so portal access can
continue during observation. It asks Codex for one combined root/team activity
and idle result, then releases those locks. A candidate archive acquires exclusive locks
and checks current policy, conversation, team members, worktrees and branch
proofs again before starting the archive journal. Missing or inconsistent Codex
data defers archival and loses activity continuity. The next trustworthy sample
starts fresh grace, even when its activity token matches the earlier sample.
That loss survives restarts. An unchanged merge, network, inventory or tracking
proof failure blocks archival while preserving known grace. An unreadable proof
dimension cannot establish eligibility; once readable, a real change restarts
grace. Error messages and fetched default-branch advancement do not count as
session activity.

A normalized tracking-only session has an explicit schema-1 manifest with
repository and artifact lists and no fabricated conversation or creation record.
Every observation freshly proves the absence of runtime authority, tmux, retained
team, creation and conflicting operation state, directory submission binding,
and saved active/archived or loaded conversations at its exact original work CWD.
Loaded-only threads count even before their first turn or persisted history;
unreadable discovery is unknown. Missing `portal.yml` alone proves no absence.
The [saved conversation reader](session-archive-recovery.md#threadless-conversation-absence)
checks changed files across sessions. Automatic archival repeats the proof
for the original directory and never adopts a conversation during retirement. Archived members retain the bounded unloaded proof described in
[archive recovery](session-archive-recovery.md#retained-conversations-and-selected-executor-recovery).

The first scan after enabling starts a fresh period for existing sessions.
Observations survive service restarts. Re-enabling, reviving a session or
releasing a hold also starts a fresh period. Changes made and reverted entirely
between scans cannot be observed.

The session's **Settings** tab shows its archival status and any concrete failure.
Policy, eligibility, activity and the full saved error are under **Technical
details**. **Keep open** prevents automatic archival
while leaving manual archival available. The equivalent commands are:

```sh
dev-session auto-archive hold api-token-rotation
dev-session auto-archive release api-token-rotation
dev-session auto-archive status api-token-rotation --json
dev-session auto-archive status --json
dev-session auto-archive scan --dry-run --json
dev-session auto-archive disable
```

Status reads cached observations without contacting Codex, fetching refs,
advancing grace or scanning sessions. The workspace form returns policy/epoch,
last scan, counts and sorted rows, including malformed legacy records and pending
automatic operations whose tracking has moved. Rows distinguish unknown activity,
proof blockers, holds, stale observations, journal progress and last worker
attempt. One invalid record does not hide other sessions. The workspace page
shows the same overview with links to each session's existing controls.

A dry run reports current eligibility without updating observations or starting
an archive. It may fetch Git refs to verify merge status. Disabling prevents new
automatic archives; an archive already recorded in its lifecycle journal can
still finish through the normal recovery workflow. The worker resumes only its
own recorded operation IDs and leaves manual operations for their existing
retry actions.

The service is `workspace-auto-archive@WORKSPACE.service`; its timer runs hourly.
Inspect results with `journalctl --user -u workspace-auto-archive@WORKSPACE.service`.
Policy, holds and observations live beneath the user state directory in
`auto-archive/`, separately from session manifests. Package rollback stops the
worker and removes its timer when the target generation lacks this feature.

### Manual archival

Use Archive when you want to close a session, including unfinished work:

```sh
dev-session archive api-token-rotation
```

The CLI asks for one yes/no confirmation; the browser has one Archive action.
Explicit archival writes `lifecycle: archived`. It stops active owned agents,
pauses active goals, saves queued prompt records, releases development clusters,
retains committed Git heads, deletes local checkout contents, moves tracking
into `archive/`, and retires the session runtime. It preserves conversations and
Git branches. Unmerged, unpublished, detached and dirty work do not prevent
explicit closure. Staged, unstaged, untracked and ignored files are deleted.
Commit any work that must survive before confirming Archive. Tracking retains
Markdown explanations and portal.yml manifests; raw supporting artifacts are removed.

Plan and state need an earlier tracking commit. Stop external editors and builds
that can still write into a worktree. In an installed workspace, archival finishes
locally and queues its tracking commit. The retry service preserves unrelated
workspace changes and runs ordinary Git hooks. Missing registered refs
stay recorded without a fabricated final head.

The portal shows **Tracking sync pending** when Git bookkeeping needs another
attempt. A network failure, a failing hook or an advanced workspace master does
not reopen the session. Inspect the saved result without changing it:

```sh
dev-session tracking-sync --status --slug FULL-SLUG --json
```

The workspace retries pending commits every minute, with backoff after errors.
To retry immediately, use `dev-session tracking-sync --slug FULL-SLUG --force`.
If you revive before the archive commit succeeds, the pending job saves the
latest tracking state. Revival can proceed while the remote is unavailable.

Browser archival runs in a separate systemd user service and continues when the
portal restarts or the browser disconnects. Its progress identifies the checkout
being captured, verified or removed. Local file work has no total wall-clock
deadline; external calls keep their own timeouts.

Source-only executors without an installed tracking worker keep synchronous Git
bookkeeping. Existing operation journals retain their saved policy on retry.

Automatic archival keeps its merge, publication, cleanliness and idle checks.
`dev-session archive api-token-rotation --require-merged` explicitly requests the
same completion policy. `--abandoned` retains the older discard policy. Pending
operations resume the policy sealed in their journal, including operations
started by an older package. They do not silently change policy on retry.

Agents must not infer archive authorization from a completed response, a handoff,
"finish the work" or "implement the plan". Explicit user direction or the enabled
automatic worker owns closure. See [archive cleanup and recovery](session-archive-recovery.md)
for private snapshots, retained prompts, operation formats and legacy recovery.

Each irreversible phase is journaled in private runtime state. If a command or
deployment interruption stops the operation, run the same `archive` command
again with the same mode. It resumes completed phases without repeating them.
The CLI prints phases as they are persisted. The browser exposes the same phase
and offers Retry when an archive, delete, or revive operation fails or pauses.
For an automatic archive, the session banner shows the saved failure and its
timestamp. Settings shows the same reason while the banner is hidden there.
The worker retains its actual bounded exception alongside the public diagnostic;
pending-operation and stale-observation metadata do not replace the failure.
Technical details remain collapsed in Settings. A pending archive keeps the
conversation read-only; completion retains the conversation in archived history.

Ordinary commands in the automatic worker have a 60-second timeout. Conversation
retirement has a 210-second subprocess timeout around the App Server client's
180-second deadline. Directory-filtered history discovery can take longer than
a minute on a large history. Keep the outer retirement limit longer than the
client deadline so errors can return before the process is killed. These limits
apply on the first attempt and when resuming a journal.

If an automatic archive stops after committing tracking, retry the same archive
with the installed `dev-session archive <slug> --as-is` command. Add `--abandoned`
when retrying an empty-session archive, matching its recorded abandoned mode.
Manual retries use the same journal checks and retirement deadline. Finish pending
operations before switching packages; do not remove their journals to unblock activation.

If the selected package cannot complete that retry because it cannot prove an
archived retained thread, or because only part of a retained team reached
archived state, use a newer candidate package's narrow host recovery entry:

```sh
nix run .#workspace-host -- recover-archive \
  --source "$PWD" --workspace NAME --session SLUG
```

The candidate must match `--source` and the selected runtime contract. It checks
the selected Codex executable's version and generated protocol contract,
including compatible 0.160.0 installations, without changing that executable.
Legacy recovery accepts an existing `tracking_committed` archive journal without
a cleanup sidecar and keeps the selected profile unchanged. Under the journal's
normal locks, it verifies the committed tracking, an active idle or already
archived retained root, and the exact retained set. It reconciles the retained
team and archives only materialized active members that pass the ordinary idle
and submission checks, then proves every member archived before the selected
package's lifecycle executor finishes the journal. It cannot force an archive,
replace or recreate a member, change the recorded mode, or recover another
lifecycle operation. A retry rechecks work completed before an interruption.

For a schema-4 journal with a schema-3 cleanup sidecar, candidate recovery also
supports tracking that has already moved to `archive/`, with every checkout and
container removal recorded. It verifies the sealed cleanup and tracking before
running the candidate's ordinary archive executor against the saved operation.
The selected profile, Codex and generation authority stay unchanged. This allows
recovery from Git administration-name reuse without disturbing the newer
worktree that owns that internal name. See the
[cleanup identity rules](session-archive-recovery.md#retrying-an-interrupted-operation).
The same command retries a completed schema-3 receipt left after journal removal;
it refuses an incomplete receipt whose journal is missing.

The journal binds the exact projected archive tree and retained Codex thread;
retry refuses changed lifecycle, manifest, artifacts, or conversation identity
before it commits tracking or retires the runtime.
The durable journal also blocks workspace package changes, unregister,
suspension, Codex reconciliation, and cluster mutations outside the exact
lifecycle-owned cleanup. The per-slug lock serializes helper commands, not
external writers, so all worktree writers must be stopped first.

If an initiative needs more work after archival, revive it:

```sh
dev-session revive 2026-06-06-api-token-rotation --as-is
```

`revive` asks for one confirmation, with a stronger warning for an abandoned
initiative. That confirmation becomes part of the transaction, so a retry
after tracking has moved does not ask again or consult the obsolete archive
location.

If the archive commit is pending, `revive` verifies the archive operation and
the full tracking tree against the local receipt. For archives created with
synchronous Git tracking, the archive move and terminal tracking must already
be committed. Sensitive sessions keep tracking local.

Revive refuses a conflicting active directory, worktree group, live session,
dirty tracking transition or ambiguous identity. It atomically moves
`archive/<slug>` back to `work/<slug>`, sets the lifecycle to `active`, removes
`finalized_at` and stale `final_head_sha` values, and verifies the restored
tracking tree. It preserves branch, base, repository and Codex identity. With
deferred sync, Revive replaces the pending archive receipt so the next sync
commits the current tracking files for that session. Synchronous commits cover
only the tracking transition.

When the archive retains a Codex thread, revive restores and starts that exact
conversation without forking it or resending the initial request. Explicit
archives recreate clean worktrees at their retained committed heads before
starting it. Earlier file-snapshot archives retain their recorded restoration policy.
Older complete/abandoned archives do not recreate worktrees. Creation-less ordinary archives preserve the same root and do
not gain invented creation/goal evidence. Verified threadless archives revive
without creating a conversation. Unknown historical bases remain omitted;
`--base` cannot establish them from today's refs.

A new manifestless archive revival refuses before publishing a journal, moving
tracking or starting runtime. Repair its reviewed complete scope offline first.
An already accepted older schema-3 revive journal retains its exact recovery,
including its saved projection. Losing that journal and its owning success result
cannot be repaired by inferring browser-operation success from restored tracking.

### Pi archive, revive and deletion

Pi sessions use the same Archive, Revive and Delete commands. Before shutdown,
the accepted operation records the exact session, runtime and member identities.
Explicit archival can interrupt a running prompt whose acceptance is known, then
waits for the conversation and its tools to settle. Cleanup requires proof that
the owned host runtime and all its descendants have stopped. Queued inputs with
unknown acceptance and independent callback or external-effect uncertainty keep
the operation blocked. Automatic archival and `--require-merged` retain their
idle requirement.

Archival preserves native conversation IDs, history and settings. Revival restores
the tracking and worktrees, then loads the retained conversations into one saved,
compatible successor runtime. It does not create replacement conversations, resend
the initial prompt or replay held input. Creating or unstarted member slots keep
their recorded state.

After interruption, retry the original command with its saved policy, or use
**Retry** on the original browser operation. Recovery keeps the same operation
identities and target. A package-selection change cannot rewrite saved intent.
Keep the journals and private recovery records until ordinary recovery completes.

Deletion preserves the old session's private audit records. After verified runtime
shutdown, it moves the exact durable binding, creation and team records into
removal recovery and retires their active paths. The saved lifecycle capture
preserves the original runtime authority and its digest. Deletion validates and
removes live authority separately, so it can reside on a different filesystem
from recovery storage. Existing retained authority copies remain intact on retry.
A later explicit creation with the same slug gets a new session incarnation; it
cannot adopt the old conversations, receipts or callbacks.

Forced deletion can finish with uncertain `team_message` or `report_to_lead`
callbacks only when their native origin and complete possible delivery set are
proven to belong to the captured session and members. It still requires positive
host shutdown and descendant-drain proof. The original `Unknown`, `HeldReason`
and `Loaded` records remain unchanged as audit evidence. This terminal deletion
disposition cannot clear a hold for resumed execution or authorize message replay.
Uncertainty involving foreign recipients, shell commands or other external effects
continues to block deletion.

An initialized member in its original creating slot may have no persisted input
or history file. Forced deletion accepts that state only after the exact live
member proves that it has no bootstrap input and no pending work, callbacks or
resources. The lifecycle capture retains that member and its original identity.
After verified shutdown and drain, retries use the saved capture and recheck the
unchanged mapping and empty receipt store without contacting the stopped worker.
Missing history alone does not establish this proof.

Pi lifecycle journals and archived Pi manifests require a package declaring
`piLifecycle: 1`. Package selection refuses an older reader while these forms are
retained. Recover forward with a capable package and preserve the original
operation evidence. If a terminal deletion blocks package selection, use the
[original-operation candidate recovery procedure](session-archive-recovery.md#recovering-a-terminal-pi-deletion-before-a-package-switch).

## Worktree helpers

Create a project worktree through the canonical bare repository:

```sh
dev-session worktree add api-token-rotation api-service
```

This uses:

- bare repo: `repos/api-service.git`;
- branch: `<slug>`;
- worktree path: `worktrees/<slug>/api-service`;
- base ref: `origin/HEAD`, falling back to `origin/master`;
- `git fetch origin` before creation.

The helper also records the canonical project identity, GitHub repository,
feature branch and default branch in `portal.yml`. A genuinely new branch also
records its starting base. Reattaching an existing unknown-base branch preserves
that omission; a missing registered branch refuses instead of creating one.
Registration and sync never infer a historical base from present ancestry.
Worktree registration waits for existing shared portal readers before taking
exclusive session access. An active exclusive session command still produces a
busy error. Waiting on readers does not reserve other sessions or change tracking
before exclusive access is acquired.
Removing an individual worktree or using bulk cleanup records its last commit
before cleanup. Archival verifies the project identity and records the last
commit of every remaining worktree, so archived pages retain trustworthy
immutable comparison links.

For a managed snajpagent session, use the public `dev-session` from the
matching workspace package. Worktree add, remove, capture-comparison and
review-base require a ready session in **Work**. The commands preserve tracking
and update repository registrations under the session lock. After removing a
checkout, re-add it using its retained branch and base.

Managed Full workers can use the command on their tool path if their package
includes the worktree helper. For an operator shell, put the matched package's
`share/dev-workspace/session-tools` directory first on the workspace shell's
`PATH`. From outside the workspace, pass `--workspace NAME` before
`worktree`. An operator shell with an older CLI can also call the matched
package's public `bin/dev-session` by absolute path.

This command is available from a successor viewer paired with a primary
and its previous primary. If the Full team still runs an older version,
run the portal’s public `dev-session` command from the lead’s command tool.
Set `$viewer` to the exact portal package directory from the deployment
receipt. Set `$account_home` to the installed owner’s home directory after
checking it independently. Set `DEV_WORKSPACE_HOST_HOME` for this command
and leave `HOME` unchanged.

```sh
DEV_WORKSPACE_HOST_HOME="$account_home" "$viewer/bin/dev-session" --workspace NAME \
  worktree add SESSION PROJECT --as-is
```

Before fetching or creating a branch, the helper resolves the repository and
requires it to be a bare clone directly under the canonical `repos/` root.
An in-root alias to another canonical bare clone is accepted; a symlink to an
external repository is refused.

Workspace implementation work uses the top-level repository through its
reserved project and worktree name:

```sh
dev-session worktree add api-token-rotation workspace
```

This creates `worktrees/<slug>/workspace` from the top-level repository. The
helper verifies that the worktree belongs to that exact repository and applies
the same cleanliness, attached-branch, final-commit, and non-force removal
checks used for project worktrees. The name `workspace` is reserved for this
repository, so an independent project cannot use it as a worktree alias. Other
non-bare repositories remain refused.

Useful options:

```sh
dev-session worktree add api-token-rotation api-service --base origin/main
dev-session worktree add api-token-rotation api-service --name api-service-master --branch master
dev-session worktree add api-token-rotation api-service --no-fetch
```

Remove a worktree without deleting its branch:

```sh
dev-session worktree remove api-token-rotation api-service
```

Worktrees with changes reported by ordinary `git status --porcelain` are
refused unless `--force` is used. Detached worktrees are always refused. Git
remains the authority for whether its non-force worktree removal can proceed;
resolve any refusal and retry, or use the explicit force option when discarding
the worktree is intentional.

## Runtime ownership

The workspace flake installs the public commands and user systemd units in a
dedicated user Nix profile. A private registry maps workspace names to roots
and hostnames. Per-workspace portal, App Server, authority, and tmux state lives
below `$XDG_RUNTIME_DIR/dev-workspaces/`; the public command derives those
paths and does not require callers to repeat them. Run
`dev-session validate` to validate every persisted portal entry, including its
plan, anchored lifecycle, active/archive placement, and manifest, before
deployment.

Host-specific runtime options are private implementation details fixed by the
dispatcher. Callers can select only a registered workspace, not replace its
runtime paths. The App Server uses the Codex package bundled with the current
application profile. `workspace-host` checks its protocol and transient App
Server startup before activation and retains the tested Codex store path with
each profile generation. Profile switches and rollbacks gate new mutations, quiesce native
terminal clients, verify the lead and ready team members are idle, restart App Server and portal
pairs, and restore the clients. A compatible profile update that finds an
active turn is retried every five minutes. Use `--no-codex` to start a shell in
the left pane instead.

The [Codex package contract](codex-package.md) describes the assembled runtime
and the GC roots that retain dependencies needed by native daemon copies.

For sessions started with `--team`, the installed team policy supplies the
lead and member model and reasoning effort. The lead can override both settings
together; member settings remain those of the selected team. The same
selection is used when the portal starts a session. Without a selected team,
omitted settings are passed unchanged to `thread/start`, so the App Server's
live configuration resolves them. Explicit model and effort choices are
validated against the live model catalog. The retired virtual-team creation
flags are not public options.

Before `fork`, `archive`, `revive`, `delete`, or automatic archive changes a
session, `dev-session` validates the normal root thread and lifecycle journal.
If a direct team roster exists, the same operation is applied to its member
threads while the root lifecycle lock is held. Archived members revive with the
session; explicitly removed members remain removed. Old virtual-team metadata
is ignored during the forward-only cutover, so it cannot deny access to a
retained root conversation or its ordinary lifecycle.
If App Server archives a member before the roster update is saved, an archive
or deletion retry uses exact thread metadata and the bounded first record of
the archived rollout to check the thread ID, session directory, and recorded
project identity. It does not enumerate archived history. The retry then saves
the roster state without sending another archive request.

`--goal-file FILE` provides the initial Codex request and seeds the Goal
section in a new plan. It is required when a noninteractive caller creates a
shared conversation. `--json` prints the resolved slug, portal URL, Codex
thread ID, and identity-bound tmux attach command. `--exclusive` requires a
goal file and records its digest in a workspace-local creation journal before
creating initiative state. It may resume a manifest
whose creation state is `creating` or `ready` only when the complete request
identity matches. The unique `work/<slug>` directory is used to reconcile one
matching App Server thread, but App Server does not offer an exactly-once
creation key. A pending retry resumes the sole candidate, creates a replacement
when an App Server restart provably left none, and refuses multiple candidates.
It sends the initial goal directly only when metadata identifies the expected
fresh, idle, turnless thread; accepted or ambiguous active turns fail closed.
An incomplete tmux session is replaced only when its creation environment
identifies the exact workspace and slug and its creation identity matches the
nonce durably recorded before tmux was started. The nonce is removed from the
journal after the managed runtime authority is published and creation becomes
ready. The journal remains in
the lock directory after the manifest reaches `ready`, allowing the
HTTP result to be replayed without repeating a known initial turn. The portal
passes a full dated slug with `--as-is`, preserving request identity across
midnight.

A first start, approved-plan session or fork can submit its root request directly
when the destination is proven empty under the existing creation and slug locks.
The proof excludes tracking, worktrees, creation/fork/start journals, tmux,
runtime authority and a retained team roster, and the invocation must publish
its create-only journal before submitting the request. This decision exists
only in that process. A retry always returns to conservative discovery, even
when the earlier process stopped before its first App Server request.

Recovery checks loaded threads and a bounded database-only index, then completes
the filesystem-backed discovery before adopting a root or creating a replacement.
An empty or nonempty index cannot prove completeness. Confirmed duplicate roots
refuse early; failures, stale rows or index pagination limits fall back to the
complete scan. A failed or incomplete scan never authorizes replacement. Only
exact thread IDs from the validated retained roster are excluded, with matching
cwd and retained project identity. The roster is checked against the independently
recorded root while its operation lock is held. A retained roster prevents
replacement of its missing root. Unknown same-directory project threads remain
root candidates. Existing roots retain their captured settings and the durable
initial-goal attempt marker; only a proven different replacement resets it.

Accepted browser forks and plan sessions wait for source readers before checking
the exact source identity. These checks run before destination/provider admission;
the portal's worker deadline and process-group cancellation bound the wait.
Fork's later source check also runs without destination locks. A source changed
during the wait is rejected before native creation. Existing journals retain
their source-independent recovery path. Direct CLI forks retain nonblocking
source admission.

Fork creation uses the same identity rule through a short-lived fork journal.
It records the validated source thread before creating destination tracking, so
an interrupted fork can resume without source tracking and can adopt or remove
only the tmux session carrying the recorded identity. Explicit overrides are
resolved against the source thread's inherited settings before the journal is
published; both the request and its complete resolved model/reasoning pair are
recorded. Retrying a short destination name reuses the journaled dated slug even
after midnight, and package transitions wait until the fork finishes.
Journal-owned destination tracking and writer temporary files are reconciled
idempotently after an interruption, but retry refuses modified tracking or
unexpected files.
Starting tmux for an existing session uses a corresponding short-lived start
journal. This makes stopped-session restarts retryable without authorizing a
same-name tmux session created by another process.

The private package implementation requires the authority directory, tmux
socket, Codex command and socket, client version, and portal command to be
present as absolute paths. The registry-backed dispatcher supplies them to
both terminal users and the portal, so they share one command and one session
model.

See [Workspace portal](workspace-portal.md) for the browser interface, manifest
format, security model, private CA, and deployment responsibilities.

## Select a repository review base

For a backport or release branch whose default branch is not a useful comparison,
select the exact commit where the work starts:

```sh
dev-session worktree review-base <slug> <repository> --as-is --base <full-base-commit>
```

The commit must exist locally and be an ancestor of the registered branch's current
head. Use the branch's recorded starting revision or other exact historical evidence.
The command does not change the branch, its initial-base record or its delivery target.
An equal base and head produces an empty comparison.

Read or clear the setting with:

```sh
dev-session worktree review-base <slug> <repository> --as-is --json
dev-session worktree review-base <slug> <repository> --as-is --clear
```

Clearing restores automatic comparison selection. It can also remove a malformed
setting for the current repository identity. Changes require an active session.
The setting stays in private portal state across archive/revive; a replacement
session or registration does not inherit it. Retain the private workspace state
when backing up these settings. Older packages ignore them and use automatic
selection, while existing saved comparison links retain their original revisions.

New repository views use the selected base as the branch advances. If a rebase
makes it unavailable or no longer an ancestor, the portal asks for a valid base
instead of choosing a different one. Existing open comparisons and shared links
remain frozen. Refresh commits opens a new view with the current setting.

## Check for internal task references

Before merging, resolve the exact target and feature commits after the final
rebase. Run this from the workspace. The path can point to a worktree or a
bare repository.

```sh
dev-session worktree check-task-refs <repository-path> <base-sha> <head-sha>
```

Supply full commit IDs. The target must be an ancestor of the proposed head.
The command checks each commit message and added lines for standalone
`DEV-<number>` references. It asks Git to treat even files marked `-diff`
as text. This includes references removed by
a later commit. It reports the commit and reference without printing the
matching line. A match or a failed inspection returns a nonzero exit status.
Remove references from the proposed series and check again after any
change to the range. The check leaves Git and session state unchanged.
It runs separately from comparison capture and does not install a Git hook.

## Check the repository comparison

To check what a fresh **Repositories** card will show for a registered
branch, run this from the workspace or a managed session.

```sh
dev-session worktree show-comparison <slug> <repository> --as-is --json
```

Compare `pair.base` and `pair.head` with the full commit IDs you intend to
review. Check `pair.baseLabel` and any `pair.warning`. The `source` is
`explicit`, `merge-base`, `saved` or `initial-base`. A saved comparison can
differ from the current selection. The result also includes the card's
`repository` ID, `comparisonVersion` and first page of `history.commits`
in display order. Check `history.hasMore` before treating it as the full log.

Omit `--json` for the range, label and any warning. If the command fails,
check the error on standard error before proceeding. The command uses
local workspace access and requires no browser credentials. It does not
fetch refs, save a comparison or open a review link. An already open
review may still show an earlier selection.

## Preserve the final repository comparison

After the final rebase and commit, and before integrating a feature branch, run:

```sh
dev-session worktree capture-comparison <slug> <repository> --as-is
```

The command validates the registered repository and saves its current head and
merge base, or its selected explicit review base, in private portal state. It does
not change Git refs or existing shared review links. Capture each repository
separately after its final head is ready. Status refreshes also capture unmerged
heads, but an explicit capture
ensures that the final comparison exists even if no browser is open.

For an already merged head, supply the exact pre-merge base and feature head:

```sh
dev-session worktree capture-comparison <slug> <repository> --as-is \
  --base <full-base-commit> --head <full-feature-commit>
```

Use recorded integration revisions for this recovery. Both commits must exist
locally, the base must be an ancestor of the head, and the head must match the
registered repository. The command refuses to guess a historical base.
