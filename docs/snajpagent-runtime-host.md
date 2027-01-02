# snajpagent session host boundary

The optional NixOS host module provides one systemd service for each active
snajpagent session incarnation. The service runs the supervisor under the
configured workspace owner's real UID and groups in the host user namespace.
The supervisor starts the lead, members and their descendants in one cgroup
and mount namespace. The portal stays outside that unit. Application
readiness requires a separately verified supervisor response.

Enable `services.dev-workspaces.snajpagentRuntime.enable` together with
`services.dev-workspaces.enable`. Both default to false. The snajpagent
service is a manually admitted instance of
`workspace-snajpagent-session@<instance>.service`. Its template has no
automatic start or restart. The host prerequisite provides the bootstrap
and fixed host helper. The application still comes from the independently
selected user profile. Enabling this prerequisite only prepares the host.
A compatible application must advertise the supervisor contract below.

The paired Revive command checks the terminal archive before tracking moves.
If a prepared Revive resumes while tracking is still archived, it rechecks the
same archive before rebinding the operation. After a move into `work`, it
checks the original plan and the journaled state and portal digests before
rebinding. The reachable write order is both original files, changed state
only, then both target files. From tracking restoration onward both target
digests are required. Before rebinding or completing the writes in a moved
partial restore, the paired helper rereads the same journal, terminal
archive and ordinary writer chain under the borrowed lifecycle locks.
At runtime continuation it checks the saved Revive operation, that same
archive, and the restored tracking digests under the lifecycle locks. A
matching active session by itself does not authorize continuation.
After Archive moves tracking, the paired command still requires the exact
drained operation and its saved finalization before it can verify completion.

Recovered Full cohorts require an authenticated joined Room projection and
retirement for the exact Archive operation before Archive or Revive can
proceed. The ordinary lifecycle helper holds these cohorts before effects.
Their protected stopped reads and independently admitted changed-boot Cold
recovery still use their own verified writer chains.

## Changing the gateway declaration

Leave `services.dev-workspaces.snajpagentRuntime.new.gatewayTextV1` off until
the selected application supports the workflow. With `new` configured, the
default writes schema 1. Enabling the option writes schema 2. First select a
package that can read both versions in the portal, CLI attach and retained
inventory. The declaration alone cannot authorize an action.

System activation can replace the declaration while a portal is serving a
response. Use the same procedure in both directions, even when New is disabled.

1. Block new requests and CLI commands. Prevent automatic restarts, stop every
   portal that uses the workspace and wait for its writers, helpers and child
   processes to exit. Leave the original snajpagent session service running.
2. Hold the workspace transition lock exclusively, then take the creation
   authority directory lock exclusively. The locks cover participating
   processes only. If any earlier writer can still run or you cannot verify
   the drain, keep access closed and stop here.
3. Replace the declaration under both locks. Verify the resulting file,
   selected profile and registration. Release both locks before starting the
   compatible portal. Check its executable, workspace socket and access
   through the registered host before reopening traffic.
4. If the change is interrupted, keep access closed. Stop and drain the portal
   again and reconcile any pending attempts before retrying. On rollback,
   restore and verify schema 1 under the same exclusion before selecting a
   reader that only accepts schema 1. Retain a package that can read and
   recover existing sessions.

## Offline paired provisioning child

The trusted cutover parent runs both commands as the registered workspace
owner. It must block new launches, drain all writers and confirm that no
snajpagent instance is running. It holds the user transition lock exclusively,
then locks the workspace creation authority directory exclusively. It passes
the original descriptors to each child as FD 4 and FD 5 respectively, with
`DEV_WORKSPACE_TRANSITION_LOCK_FD=4`. The parent keeps both locks through both
child exits and the intervening declaration change. Only the parent releases
them.

For each command, the parent sends one JSON object of at most 32 KiB on standard
input, followed by EOF. Supply exactly `decision`, `attempt`, `phase`, `uid`,
`name`, `workspace`, `state_root`, `package` and `declaration`. Set `phase` to
the command's final argument. The top-level `state_root` identifies the user
state directory. The native host stores its state under `declaration.state_root`.

1. Under schema 1, use a durable record outside the workspace's rollback history
   to confirm that this registration has no prior native use or provisioning
   attempt. Record the single attempt before running
   `workspace-host provision-snajpagent NAME create` with `decision` set to
   `first-use`.
2. After the child confirms that the store closed successfully and exits
   successfully, record the success durably. The parent can then select schema 3
   with `gateway_turns=read` and run
   `workspace-host provision-snajpagent NAME verify-read` with the same attempt
   reference and `decision` set to `created`. Verification opens only the
   existing provisioned pair.

`verify-read` checks the existing storage pair. Earlier portal and CLI readers
refuse schema 3. The qualified app and native executable support it in the
selected read or write mode. Both phases use the storage format selected by
the same package. A package that carries the managed-session marker uses
version 2. A gateway-only package uses version 1. A format mismatch holds the
operation without converting the store.

If the parent's durable record confirms successful creation, restore the same
launch exclusions, drain the writers and take both locks again before
recovering to schema 3 read mode. Run only `verify-read` with the original
attempt reference.

If the history is incomplete or the parent cannot confirm creation and its
acknowledgement, keep launches blocked even when both files are readable.
Reconcile the original attempt. Do not retry `create`.

## Managed permissions

The qualified package advertises its managed-session contract after the
installed native executable passes the offline probes. The root-owned New
declaration selects the audience and read or write mode. Configure the
following permissions separately. They default to off.

| Permission | Minimum `new.gatewayTurns` mode | Effect |
| --- | --- | --- |
| `new.attachmentUpload` | `write` | Use attachments in initial input and direct messages. |
| `new.attachmentRecovery` | `read` | Recover attachment claims from original managed receipts. |
| `new.attachmentDownload` | `read` | Download files referenced by authorized protected history. |
| `new.goalField` | `read` | Read the complete objective of an authorized goal. |
| `new.goalWrite` | `write` | Edit the managed goal directory. |
| `new.goalPolicy` | `write` | Manage automatic goal continuation. |

With a paired portal, sessions running the original writer can still send text.
They cannot accept new uploads, even if the original configuration allows them,
because the writer cannot restore those inputs after shutdown. Recovery and
downloads for previously accepted files still use the original permissions.

Each operation still checks the original conversation, current authority and
native proof. Automatic continuation requires a separate explicit choice.

An own-writer serving pair in write mode can grant whole-session Fork
independently of the New declaration. Use
`/etc/dev-workspaces/snajpagent-paired-fork.json` as a root-owned regular file
with mode 0444. The JSON object requires exactly `schema` (integer `1`),
`workspace_name`, `workspace_root`, `destination_app` (the exact selected
own-writer store root), and `fork_transfer` (boolean `true`). The permission
applies to verified original sessions on the two paired writers. A configured
global Fork permission takes precedence. The companion leaves exchange Fork
and ordinary New unchanged.

Publish or withdraw only this file using the site's serialized companion
procedure. Older supervisors watch the New declaration. Rewriting that
file during system activation can interrupt their IRC connections.
Withdrawal holds new transfers and unissued retries. Issued Forks keep
their existing recovery and lifecycle checks.

If a session allows provider switching, the portal checks local subscription
enrollment even when the session starts on the gateway. Before sending the
first input, it verifies that the original worker has the same authentication
directory open. If the directory has been replaced or the portal cannot verify
the match, startup pauses. Once the portal has recorded an attempt to send the
input, it can look up the receipt on the original worker without checking
enrollment again. The local check cannot confirm account entitlement or
provider availability.

## Storage

`services.dev-workspaces.snajpagentRuntime.stateRoot` defaults to
`<owner-home>/.local/state/dev-workspaces/snajpagent-runtime-host`.
Use a canonical persistent path visible from both sides of the mount
namespace, on a writable disk-backed filesystem. The controller prepares the
owner-private instance tree before requesting a host start.

```text
<stateRoot>/instances/<instance>/
  tmp/
  var-tmp/
  requests/<request>/
    launch.json
    package-root
```

The instance, request and scratch directories have mode `0700`. The
workspace owner writes `launch.json` with mode `0600` before hashing it.
`package-root` is a symlink to the exact application closure. The controller
registers GC protection for that closure as part of preparing the request.
The helper checks the link target. The two scratch directories bind over
`/tmp` and `/var/tmp` in the unit. Scratch remains after stop. History,
worker dotdirs, sockets and the workspace credential directory stay outside
scratch and launch snapshots.

The helper keeps a root-only per-instance record in
`/var/lib/dev-workspaces/snajpagent-runtime-host`. It publishes the exact
launch bytes and persists intent before requesting systemd start. Systemd
passes a read-only copy of `launch.json` via `LoadCredential=` to the
unprivileged bootstrap. The launch snapshot is deliberately free of auth
material and worker credentials. The per-instance host ledger is bounded.
A full ledger refuses a new request before launch and retains existing
proofs for inspection and stop.

## Frozen launch request

The version 1 request is UTF-8 JSON, at most 64 KiB, with exactly these
fields and the optional predecessor. SHA-256 covers the complete byte string,
including whitespace and a final newline if present.

| Field | Value |
| --- | --- |
| `schema` | Integer `1` |
| `workspace` | Existing canonical absolute workspace path |
| `slug` | Dated lowercase development-session slug |
| `session_incarnation` | 64 lowercase hexadecimal characters |
| `binding_revision` | Positive uint64 |
| `instance_id`, `request_id` | Lowercase UUIDs |
| `app_store_path` | Exact canonical `/nix/store/<hash>-<name>` directory |
| `replaces_request_id` | Optional lowercase UUID of the exact stopped predecessor |

The exact application closure must include
`share/dev-workspace/snajpagent-runtime.json` with these integer versions.

```json
{"schema":1,"host_launcher_contract":1,"launch_request_schema":1,"supervisor_protocol":1}
```

The bootstrap runs after systemd changes to the workspace UID. It checks the
snapshot, immutable application entry and inherited systemd `INVOCATION_ID`.
It computes the digest from the passed bytes and derives the owned instance
directory from trusted host configuration and the instance UUID.

```text
<app>/bin/workspace-portal snajpagent-runtime supervise
  --launch-request <CREDENTIALS_DIRECTORY>/launch.json
  --instance <instance-uuid> --request <request-uuid> --digest <sha256>
  --instance-dir <stateRoot>/instances/<instance-uuid>
```

The bootstrap execs this fixed entry. Application code and its children run
with ordinary workspace-owner permissions and the host's normal tool
semantics. The system manager carries out the mount operations.

## Observation and recovery

The portal verifies workspace and session authority before calling the
installed exact-store `workspace-snajpagent-host` via the account's scoped
sudo rule.

```text
workspace-snajpagent-host start   --instance UUID --request UUID --digest SHA256
workspace-snajpagent-host inspect --instance UUID --request UUID --digest SHA256
workspace-snajpagent-host stop    --instance UUID --request UUID --digest SHA256
                                 --boot-id UUID --invocation-id HEX32
workspace-snajpagent-host inspect-current --instance UUID --request UUID --digest SHA256
                                         --boot-id UUID --invocation-id HEX32
```

The helper derives the unit and paths. It serializes requests by instance
without waiting for a competing writer. Exit 0 carries a schema 1
`starting`, `running`, `stopped` or `unknown` result. Exit 1 carries a
`rejected` result. The response echoes the instance, request and digest
after argument validation. Observed identity fields include `boot_id`,
`invocation_id`, `control_group` and `main_pid` when available. `running`
identifies an active native process. The portal then verifies the
supervisor protocol and exact invocation before admitting work or passing
paths to the resource sampler.

`inspect` reads the ledger and native observations only. Repeating an admitted
start reconciles the recorded request without a second native start. A
failure between recording intent and observing a native invocation may
remain `unknown` even if the unit currently looks idle. Preserve the
request and its scratch while effects are uncertain.

For whole-unit teardown, fence new work before calling `stop`. The helper
checks the boot, exact invocation and cgroup, then records the Stop intent
before requesting native stop. A completed drain requires a loaded terminal
unit without a job or main process, and an empty or absent exact cgroup.
Retry the original exact stop on the same boot to record drain after an
asynchronous stop. A stored terminal reply can be replayed after a later
request without stopping the later unit.

Choose **More session actions** → **Update and restart**. From a shell,
use the selected viewer's command. If the stable CLI still points to an
older package, run
`"$viewer/bin/dev-session" restart <slug> --backend snajpagent --update`
with `viewer` set to the current viewer package directory. Check the
current and proposed versions before confirming. The action restarts
the lead and all its workers together. It keeps their conversations,
assignments and model choices. It leaves other sessions running.
For a Full team, an update can also refresh the available models and
reasoning efforts. The lead can choose a new pair for each worker
with `dev-session team configure`. A busy worker on an older runtime may
decline that command. In the portal, use the settings icon in the selected
worker’s chat or Team row. The portal tries the change immediately. If
the worker is busy, the portal shows **Pending** and retries on the same
worker. Closing the tab does not cancel the change. Updating the team
leaves each worker
on its last saved model and provider until someone changes it.
Older workers without the drain protocol cannot use this action.

The portal stops the session only if the selected invocation still owns
the whole unit. The portal saves the exact accepted request in
`restart-update-operations.json` before dispatch and records Stop intent there
before calling the helper. It checks the drained invocation and stopped
conversation files, then reuses Cold recovery for the declared successor.
The selected successor must prove Ready and restore the previously enabled
Room before the portal reports completion. When proof is missing, the stopped
session and its original files remain available for the same request to
recover.

A passive update waits up to five minutes from the original request.
Retries use that same deadline. Every owner must advertise SV/1
`update_drain_v1` and SnapshotReady. The portal reserves a dedicated
unbound socket per owner after confirmation. The reservation lets admitted
work finish and prevents new turns. Closing the socket releases its hold.
Each reservation must match the same operation and native owner at final
admission and immediately before Stop. An unavailable or partly reserved
cohort cannot proceed. Offer and admission require the provisioned delivery
store, no durable intake head in the session incarnation, and an empty,
disarmed native Queue at each owner's current watermark.

An older worker can keep reporting busy after a provider request fails,
including during compaction. Update can restore the team once Snajpagent
confirms the turn ended and the portal accounts for the worker’s Room
messages. During the wait, a new Room message can advance the journal.
The portal verifies the new position before admitting the restart. If
the Queue changes during a read, it checks again. Pending input still
blocks the update. If the older worker has media files, the portal cannot tell
whether a terminal attachment is still in draft. It leaves that worker
running. The turn stays failed. Update never resends the input.
Check for commands that already ran before you retry the request.

If every owner also advertises SV/1 `update_interrupt_v1`, the first
confirmation can authorize an interruption at 4 minutes 45 seconds.
This gives the first attempt up to six minutes in total so workers can
finish closing commands and the portal can verify the whole team. The
portal rechecks the exact operation, authority, owners, Room and Queue
before sending the observed turn and goal revision once per affected owner
on its existing reservation. The original owner pauses active goals and
can interrupt the admitted turn. Commands may already have taken effect.
The existing receipt retains the possible-effect warning if the portal
loses its reply or exits. An acknowledgement alone grants no Stop authority.
A retry keeps the original deadline and carries no interruption consent.

If the outgoing lead advertises `update_goal_pause_v1` and you can edit
goals, the first confirmation can authorize one Resume. The lead must be
between turns, have one active goal and be the only agent the update needs
to interrupt. The portal checks that the pause matches the sealed journal.

The original release controller can resume the goal once all agents have
been released and, for a Full Team, the Room is back in RUN. The new lead
must advertise `update_goal_resume_v1`. The goal must remain eligible and
unchanged under the restored policy. When the new lead commits Resume,
its journal must still match the exact point the portal verified. If the
reply is lost, the portal looks up the original receipt without repeating
Resume.

The update receipt stores neither consent nor proof of the pause. If the
portal exits after recording the decision to stop an interrupted session
but before reporting the goal outcome, the restart can succeed even if
the portal cannot confirm that the goal resumed. Web and CLI status show
the restart progress and warn that commands may already have taken effect.
Retry and recovery can finish a restart but cannot resume a goal. Other
paused goals need an explicit Resume.

Before Stop, every agent must be between turns with an empty disarmed
Queue and no active goals. For a Full team the target Snajpagent build
checks each native journal while the current workers still hold their
locks. It verifies the original lead input or peer startup, saved model
and provider changes, credentials, history index and exact end of the
journal. A failed check leaves the team running. This check runs only
during an explicit update. Opening the menu checks capabilities.

A completed turn can lack a public display record even though its private
history is intact. The successor can restore this history and start a
new protected interval for future turns. It never fills gaps in public
history. A damaged journal, mismatched public receipt or unresolved
work still blocks the update. Solo sessions still require full display
coverage. When a host restarts later, the portal verifies that the team
adopted this exact update and checks the same private history. It matches
each available projection against the writer that issued it and each
projected member Direct input against its saved delivery receipt.

Some older peers record a Room send as written and never receive a
server acknowledgement. They can report busy throughout an update even
when the lead received every message. The portal checks that the peer
was idle before the reservation and is still at the same journal position.
The Room verifier then matches the peer’s completed writes in order
against the lead’s received messages. It compares the sender, Room,
action and text. A pending send or mismatch keeps the team running.
The older workers cannot prove when a pinned command or background
Room summary finished. If a peer needs this check and has ever configured
one, the update leaves the team running. It also requires a record of
admission for every incoming Room input. This check never resends a
message or changes a delivery receipt.

For a team with automatic Room recovery, the portal also checks the
saved Room generation and whether the team still wants to be joined.
It checks again after Stop. The portal retires the old grant and
reconnects the same members to the same Room before releasing them.
The detached update supervisor uses the ordinary Room protocol. If a later
failure leaves an ordinary Room closing, Update can reconnect it when
every worker reports both participants disconnected.
A partial disconnect or a revoked Room still prevents an update.
If the handoff is interrupted, use Retry on the original update.
The verifier accepts a checkpoint receipt written after a complete
Room disconnect only when it matches the exact preceding journal
boundary. It still rejects new work in that interval.

At release, the ordinary Stop reader can check up to 32 MiB of
history. For a larger Full team journal the portal uses the same
qualified Room verifier to check the sealed boundary on the live
worker’s files. This check covers one exact position in a binary
journal. The limits for inspecting a turn or a range still apply.

The scheduling reservation itself leaves policy, goals and
Queue state intact. The current Full lead can send a Report to Codex
during grace from its active turn using an approval recorded before the
update began. A saved Report can finish dispatch after that turn ends.
The original grace deadline also applies at Codex write admission.
A subsequent lookup can still confirm an earlier delivery.
New approvals stay fenced. Stop still requires a clear Communication
census, including the absence of active approvals. After interruption,
the original writer must prove a protected close within six minutes of
the original request. Missing proof keeps
the service running with any effects from the interruption intact.
Original D and H writers cannot meet the reservation and protected
readiness requirements. A reader upgrade cannot add that
method to a running writer. An open turn at the end of the window or
missing evidence keeps the session running. If the boundary changes
during shutdown, recovery checks the final cut and holds when it cannot
prove that cut. After Stop the target repeats the replay under the stopped lock.
Only the verified Room shutdown records may follow the admitted cut.
A checkpoint can occur between peer departures or after the last
disconnect. It must occupy its own batch and match the preceding
verified boundary. It cannot replace a required disconnect.
Before releasing the new owners it verifies the Room join and saved
history again.

The restart operation writes Stop intent and its exact cut at the
conditional issue boundary, after a fresh host inspection and final
all-seat proof on the retained reservations. An exact starting receipt
without Stop intent proves service Stop was unissued. A stopping receipt means Stop may have been issued, including
if the portal exits immediately after writing it. A retry can acknowledge
the original Stop only after proving the exact invocation terminal with
an empty group, or continue from its verified successor. A live or
unproved predecessor holds. An earlier interruption cannot be carried
to a new reservation.

The unit sends TERM and kills any remaining members of the control
group after 15 seconds. This shutdown bound follows the separate work
grace. A paused starting receipt with no Stop intent ends at the original
deadline. The receipt retains any interruption warning.

Use `inspect-current` with the same arguments as `stop` to check whether the
original request is still current. The helper rejects a superseded request
even after its successor stops. To report a stopped invocation, the helper
must find the unit loaded in a terminal state, with no pending job, main
process or processes left in its cgroup or descendants. After a reboot, it
also requires a recorded drain for the original invocation and a fresh
observation with no invocation ID. This check leaves the drain record
unchanged. Older helpers reject `inspect-current`.

Ordinary resume may submit a new request naming the verified drained
predecessor under the same retained instance. Preserve the workspace,
session incarnation, binding revision and exact application closure. The
helper rechecks the unit and cgroup before each new start. Broader package
transitions require a separate controller procedure.

### Same-package admission after a host reboot

The managed recovery caller verifies its saved Ready custody and exact native
journal cuts under the lifecycle locks before requesting a successor. It can
use `inspect-cold` with the same arguments as `inspect-current` to verify that
the current host request belongs to an earlier boot. The helper checks its
original root-owned launch snapshot and requires the exact loaded unit to be
terminal, with no pending job, invocation, main process or processes left in its
cgroup or descendants. Both cold operations refuse a recorded Stop intent.
If the host rebooted before recording drain, preserve the request for
reconciliation. A recorded drain supports the ordinary resume path.

The `cold` reply identifies the original request and gives its `boot_id` and the
freshly observed `current_boot_id`. It includes the earlier invocation and
cgroup only when both were already recorded by the host. A delayed native
start can leave the host ledger with only the launch binding, digest and boot.
In that case the caller still needs independently authenticated saved Ready
custody for the original invocation. The host observation leaves the original
ledger unchanged. Journal continuity and prior input effects require separate
managed evidence.

Once the caller durably records the staged successor as issued, it can use
`start-cold` with the ordinary start flags plus `--predecessor-request`,
`--predecessor-digest`, `--boot-id`, `--invocation-id` and `--current-boot-id`.
The helper rechecks the same predecessor and new boot under its exclusive
instance lock. It requires the same workspace, session incarnation, binding
revision and application closure. It records the new request before the single
systemd start. After an uncertain reply, use `inspect` on that successor request.
The host confines recovery to the admitted instance and preserves the earlier
request record.

Use a runtime-host package that records Stop intent and supports both cold
verbs, with a compatible managed caller.

### Changing the application of a drained instance

Build a separate application with `nix/snajpagent-update-target.nix`.
Build the target’s `teamUpdateCheck` and run its
`bin/check-snajpagent-team-update` on a host with user extended attributes
before rollout. The Nix build sandbox cannot store the test auth revision.
It checks each selected source through an update, new work in the Room,
a Direct request and a second restart using the same build.
Supply the new supervisor application, the current primary, its qualified
passive reader and the exact source applications that passed the drain
and resume tests. The supervisor uses the primary's predecessor
list and a separately qualified build of its native executable. Workers use the
portal socket to locate the viewer that serves their updated session.
The viewer checks both the original and current packages for worktree
commands.

To refresh a Full team's choices, pass the current workspace model
declaration’s `profiles` as `modelProfiles` when building the target.
Include every previously available model and effort so the worker can
replay its journal. The portal checks coverage before stopping the team.
At launch, the supervisor replaces only the model limits in a private copy
of the original configuration. The package supplies the same choices on
later resumes. Changing the workspace defaults leaves running workers alone.

The image handling check runs `view_image` on both the primary and the
update target. It checks that the provider receives the image and the
passive reader still shows the answer and the next turn. Keep the
original writer and verifier available for prior sessions. The patch
applies at launch. A viewer restart alone leaves the running binary
unchanged.

For a subsequent update, append the previous target to its ordered
`sources` list and pass all the detached targets in that list as
`previousUpdates`, oldest first. If the primary also changes, include the former
primary as the last source and the first predecessor. Preserve its
original CLI declaration and link through `legacyPrimary` and
`legacyTarget` on that predecessor. Each predecessor
keeps its own writer. Qualify the current reader against both the
previous journals and those written by the new target.

Older worker commands locate their application through the viewer’s
`updatePackage` declaration or its `snajpagent-update-target` link.
Keep those entries and `snajpagent-update-current` for older CLIs.
Each older CLI reads the declaration and link it shipped with. Keep
the `current` declaration with the `active` link, and the `selected`
and `latest` declarations with their matching links. Preserve the
`latestCLI` pair. Pass the pair that shipped with
`portal-serving-live.json` as `liveCLI` so those workers keep their
original declaration. Preserve the previous supervisor pair in
`portal-serving-viewer.json` and pass the pair that shipped with
`portal-serving-active.json` as `activeCLI`. Pass the pair from
`portal-serving-primary.json` as `primaryCLI` and the pair from
`portal-serving-room.json` as `roomCLI`. Keep the prior detached application from
`portal-serving-join.json` as `joinCLI`. The current viewer prefers
`portal-serving-replay.json` and checks the order and source list
of each retained target, even when both native writers are unchanged.

Roll back the viewer only before starting a new supervisor or adding a
worker. Once the new supervisor owns a session, keep its viewer, helper,
reader and verifier available. Older viewers cannot read a room while a
worker joins or verify the expanded roster. Recover with a compatible
viewer and retry the original Add request.

Managed workers spend up to five seconds per request checking local
subscription data. The allowance resets between requests even if the
turn continues or the public history falls behind. Secret masks and
protection failures persist across requests. Use **Update and restart**
to apply the fix to a running team.

The new writer can change model and reasoning on the current provider
while a turn runs. The current request finishes with its original
settings. The next request in the same turn uses the new selection.
The update check holds a request open on each provider and checks the
next request, replay and resume. Once a session uses this writer, keep
a compatible viewer, reader and verifier even if you stop offering
the update. Older readers can reject a change recorded during a turn.

For a confirmed busy refusal, the portal keeps a private waiting record
beside its other thread settings. The record binds the original request
to the lead and its generation. On startup the portal resumes pending
changes. Each retry has its own saved operation ID and uses the ordinary
selection checks. A lost reply can only recover the same operation.
If a retry still has no receipt, the portal reads the current selection
and asks the operator to check it before saving again. It never sends
an uncertain operation under a fresh ID.
Older viewers ignore these records. Restore a compatible viewer to resume
pending changes after an interruption.

After a model change, the new model may need the original conversation
because it cannot read the previous model’s encrypted summary. If the
gateway returns `responses_compact_input_too_large` for the compact
input, the updated worker tries a smaller portion of the history.
The rest stays available to the next request in the same turn.
You don’t need to send the message again while compaction is running.

A lead’s first request can fail before the writer publishes any chat
rows. During an update the writer checks the original input sequence
and its direct turn against the retained launch. It verifies every
existing receipt and starts a fresh display interval after a gap.
The portal tests this replay while the team is still running and again
after it stops. For long team histories, the updater reads successive
chunks through the last saved record. Decoded records can take more
space than the journal file. The verifier and the new worker prepare
records in parallel and apply them in order. The same deadline applies across
chunks. A failed preflight leaves the current workers running.

Use a viewer with `updatePackage`, `updateHost` and, for teams, a qualified
`updateRoomVerifier`. Use the target’s `roomVerifier` package and
the measured SHA-256 of its `bin/snajpagent` in the viewer. The verifier
uses the target’s replay code. An older verifier may fail to confirm a
team’s history, leaving the team running.

During Full team Update, the portal compares each worker’s Room writes
with the lead’s receives since the last verified shutdown of each writer.
It checks pending messages and inputs across the whole journal. A newly
added member starts at its first record. Rolling back to a verifier without
the `snajpagent.relay-after` marker restores the lifetime comparison.
An older missing receive can then block Update before the team stops.

After a login renewal, Full team Update checks each journal with the
current login in the managed directory. It repeats that check once the
workers stop. Every team member must agree on the login revision, and
each successor checks it again at startup. Passive replay leaves the original
startup record intact. Each successor writes its own record. A missing login or failed replay still blocks the update.

The viewer routes History by the application path
in the receipt. Update, status and Retry use its portal socket. Attach
uses the viewer command and New keeps using the primary command.

Set `services.dev-workspaces.snajpagentRuntime.new.update` on the host
to the same `target` and ordered `sources` paths. The host grants the
workspace owner noninteractive sudo for the exact update helper. The
existing helper still handles Inspect, Stop, ordinary Start and Cold.
Assisted Room recovery has a separate policy. Keep the viewer, helper,
source applications, target and reader rooted while a session or a
pending operation depends on them.

Run the installed update helper with just `start-update` to check the
incumbent authority and the target's `snajpagent-update.json` without
opening an instance. A successful check returns
`{"schema":2,"outcome":"update_ready"}`. The schema 3 marker names
the primary, reader and approved source applications. The legacy
schema 2 marker still admits only the original N to R pair. Each
restart must match one exact source and its stopped transfer record.

A live conditional Stop must reach the helper runner before the
admission deadline for that attempt. After dispatch, the service's
shutdown and drain verification use their own bounds. If the Stop
outcome is uncertain, reconcile the original request. A retry can
acknowledge the same terminal invocation with an empty cgroup.
A live predecessor remains held.

After the caller proves the exact durable drain and records its
successor request, `start-update` uses the ordinary start flags plus
`--predecessor-request`, `--predecessor-digest`, `--boot-id` and
`--invocation-id`. Under the incumbent instance lock, the add-on
checks the current predecessor, saved launch snapshot, both package
root links, workspace and session binding, and terminal unit with an
empty cgroup. After a boot change it also requires a recorded drain
and an empty unit with no invocation. It records the successor before
requesting one systemd start. If the reply is lost, inspect that exact
successor request with the incumbent helper.

If publication stops after the new credential snapshot is saved but before
the host request ledger is updated, the incumbent's `inspect` reports
`unknown_request` for the successor. A compatible managed caller can
continue the saved Update with `--repair-snapshot` on the same add-on. The
helper checks that the snapshot belongs to that exact successor and that the
ledger still names its drained predecessor. It verifies the original launch
bytes against the predecessor's recorded digest, then saves the successor
entry before asking systemd to start it.

An existing successor entry is reconciled by inspection. If the helper
cannot prove the snapshot, predecessor or empty unit, the Update stays held.
Keep both request directories, package roots and host records for recovery.
Use the saved Update for recovery. Leave host records intact and avoid
manual Start or Stop.

## Compatible portal serving

A serving package can update the portal for one registered workspace while
its selected runtime continues to own the router, native supervisors, workers,
providers and saved sessions. The package declaration binds `workspaceName`,
`workspaceRoot` and `runtimePackage`. An optional `historyReader` supplies
the exact reviewed native package and source revision for protected History
display. The selected runtime must have managed Snajpagent and its installed
workspace authority. A declared reader must be distinct from the original
native writer. The original executable and writer proof still govern runtime
actions, lifecycle and archive recovery. Use the same qualified display
reader across active and idle pages when that reader is installed. See the
[history reader](../portal/internal/snajpruntime/history/README.md) for IRC
watermarks and display coverage.

A serving declaration with `primaryPackage` reconnects to an existing
own-writer package and its exact `pairedPackage`. The primary still owns New,
receipts and recovery. If that primary declares a previous own writer, the
viewer can use the primary's History reader or a separate qualified passive
reader. The original runtime keeps the retained pair's reader. The portal
inherits the previous writer and its Whole Fork companion. All writers
must match the workspace, runtime and retained pair. A flat predecessor
keeps the existing three-package New intake. A new primary can also keep
one saved primary whose declaration points to the original flat predecessor.
This shape requires different passive readers for the current primary and
retained pair. The current primary's own package keeps its declared reader
for its CLI and supervisor contract. The viewer binds
`portalServing.primaryHistoryReader` to a separate measured executable for
that exact writer. Set `portalServing.historyReader.nativePlain = true` so
earlier sessions keep their History, timer and goal support. Steps and session
timing are independent opt-ins for each viewer reader. The retained viewer
reader covers the incumbent and both saved writers. The original runtime
keeps its reader. Missing or crossed primary reader bindings hold serving.

For this longer chain, verify the installed packages together before opening
New. The portal checks the primary writer's executable digest, the reader in
its immutable declaration and the selected viewer reader. The incumbent and
current primary keep their distinct failed-Direct proof forms. Direct
readmission still requires the original receipt and controller checks.
Earlier writers keep their own digest requirements for readmission and
SnapshotReady. New uses the existing workspace readiness records and locks.

The serving package supplies the portal and the matched Snajpagent Start
client. Use the serving package's absolute `bin/dev-session` for Snajpagent
Start while it serves, and settle outstanding Start requests before switching
in either direction. The primary continues to supply the server's dev-session
command and Attach routing. Managed lifecycle and service commands use the
viewer adjacent to the running portal and resolve the original writer from
saved custody. Use the site's guarded reconnect and recovery procedure. The `portal-serving install`,
`restore` and `close-new` commands apply to the declarations described below.

A selected viewer can enable automatic delivery for plain lead messages
when its declaration has `freshManagedNew` and selects a primary with a
previous writer. The enabled portal must be the sole delivery writer for
the workspace. Use the site's guarded reconnect procedure and the same
portal instance unit for both steps.

1. To initialize the provisioned delivery store, set the instance override
   temporarily to `Type=oneshot` and `Restart=no`. Clear the inherited
   `ExecStart` and set it to the selected viewer's absolute
   `bin/workspace-portal-serving`, with arguments
   `run-selected-portal %i --initialize-snajpagent-intake`. Verify the
   effective command, unit settings and selection after reload. Start the
   unit in isolation and confirm a successful exit, a stopped unit with no
   remaining process and no listening portal socket. Check the original
   invocation before retrying an unconfirmed initialization.
2. Restore the service type and restart policy. Set `ExecStart` to the same
   selected wrapper with arguments `run-selected-portal %i --durable-snajpagent-send`.
   After reload and the isolated start, check the selected executable,
   serving socket peer and effective command. Compatible restarts keep the
   enable option so the portal can pick up saved deliveries.

A plain lead delivery can return to the head of the queue if the portal
acknowledged its attempt and then proved that it never entered frame
submission. The original delivery ID and its position stay the same. The
next pass checks current settings and Stop before trying again. An uncertain
commit or possible write keeps the original attempt linked for recovery.
The saved zero-effect proof uses the existing Direct record format, which
Archive and retained readers can still read after the queue drains.

After saving Pending for a fresh plain lead Direct, the worker can retain
an exact committed receipt already available on its issuing connection.
It tries one read without waiting. If the receipt is incomplete,
unavailable or cannot be verified and saved, the existing passive
receipt lookup handles the saved attempt. Neither path resubmits the
message. A waiting follower still needs its own admission.

A Full lead can switch between the two providers in its launch file
when its own package carries `snajpagent-native-team-provider.json`.
The original Team selection marker alone permits changes within the
launch provider. The portal uses the same Settings operation and
checks the target against the saved configuration. The native worker
checks the subscription catalog and enrollment before committing a
subscription choice. Private IRC replies still use the gateway.
After a restart or cold recovery, the lead uses the last saved provider
for its next turn. Switching providers leaves the team's original Room
reconnect permissions in place.

After **Update and restart**, Settings checks that the current lead has
finished the same update at the saved journal boundary. Send checks each
earlier model change against the worker that recorded it and the journal
range that worker owned. The latest confirmed change must match the
running lead before the portal delivers a new message.

Deploy the matching writer and History reader together. Both replay
provider changes in journal order, starting with the launch provider.
An older reader can refuse a journal after the first switch. Keep the
compatible pair available for those sessions through recovery. Replacing
the viewer leaves running workers on their original executable.

When tabs open the same lead conversation, each new page waits for
the active scan to finish or for its continuation to expire. Up to eight
page starts can share the wait. The portal takes session locks and checks
the current worker after the wait. A tab that closes stops waiting. Room,
activity and team member reads can continue independently.

An earlier-only History response requires the mounted client's
`X-Workspace-History-Accept: earlier-v1` header and a qualified retained
reader for an original fixed mixed lead. A definite change to the named
launch-time login file and a verified native coverage gap are both
required. The helper checks the journal and index through the current
pin, then the ordinary protected pager reads an earlier sealed prefix.
The response carries `X-Workspace-History-Projection: earlier-v1` and an
opaque prefix identity. Its cursor applies only to that prefix. Validated
paging progress uses the existing read-step protocol.

Only masked message rows are published in this projection. The final check
of the current audience, files, owner and delivery census runs before the
message body can be written. Losing the earlier prefix clears its Messages
rows and cursor. A verified same-scope landing lets signed Room continue
under its own checks. One unproved plain Direct with the exact current
predecessor can be outside the prefix. It remains in the delivery ledger
for independent recovery. Pages with this projection supply neither a
Send frontier nor a delivery receipt. The browser keeps these rows and their
cursor out of parked seats and saved reading positions. A fresh ordinary
History response replaces the earlier rows and cursor together.
Older clients continue to receive ordinary History responses or refusals.

For the qualified retained `971f0d54` writer in the primary or saved-primary
role, a fresh stepped Newest can use the protected turns reader when the
launch login changed and the exact idle cut is fully covered.
The viewer checks the original launch, source files, settled delivery proofs
and absence of queued intake for that lead before choosing strict. An opted-in
Earlier result keeps precedence. An existing public selection keeps its lane.
A gap or a changed proof before body publication holds the request. The final
check selects strict before any rows are written. A successful strict page has
ordinary strict cursors and carries no Send offer from this read.

A qualified retained reader can also verify the predecessor of one
unchanged older Direct with no receipt. The predecessor must equal the
sealed prefix or be a verified batch end between that prefix and the
current pin. The viewer binds this case's cursor and continuation to the
current pin and delivery census. A failed predecessor proof holds the
request. The projection leaves the unresolved delivery available for
independent recovery.

When the conversation lock is busy, an authorized Stop can ask a
competing plain delivery on the same lead to yield before a possible frame.
A free lock follows the ordinary acquisition path before write admission.
Stop still has its 200 ms lock acquisition budget. An in-progress commit,
a frame already authorized, slow cleanup or an independent lock holder
can exhaust that budget.

Before reverting to a portal that is unaware of saved deliveries, close
admission and settle outstanding deliveries on the enabled viewer. Drain
HTTP requests and the worker under the site's guarded transition. Verify
that zero deliveries remain outstanding under the stopped serving fence.
Restore the compatible viewer if that check cannot be verified.

For a qualified installed viewer and writer pair, the portal supports
`--durable-snajpagent-composer` alongside `--durable-snajpagent-send` after
the intake store has been initialized. Enable it through a compatible
selected host wrapper that passes both options to the portal. The
protected lead needs a fresh action offer. Admission saves the request
behind earlier deliveries. Steer applies only to its original turn and
Queue keeps its native enqueue behavior.

After enabling durable Steer or Queue, keep a viewer and lifecycle
commands that can read their saved outcomes and pre-frame refusals.
Keep the browser SDK that understands Queue creation sequence receipts.
These readers are required after the inbox drains.

Once a workspace accepts a Steer with files, keep a viewer and lifecycle
commands that understand attached Steer requests, file receipts and
history. Earlier viewers can reject saved entries or show private file
paths. Draining the inbox leaves those entries in place. To stop new
requests during rollback, disable automatic steering on a compatible
viewer and retain the delivery database and upload catalog together.

Before disabling a mode, verify that the inbox has drained under the
same serving fence. Select a compatible portal with that mode disabled.
Preserve the inbox and its receipts. The portal returns a compatible list
to older tabs. A lookup by exact ID still returns the original receipt.

Some retained Team leads lack a protected history record for a long turn. To
display those turns, the paired reader needs independent evidence of the original
login revision and running owner. Keep the owner and revision digests in the
private workspace authority directory in `snajpagent-display.witness` (mode
`0600`). A current login or a file timestamp alone cannot establish the original
revision. The portal verifies the original worker even after login renewal.
For chat and IRC display, the reader uses the current private login in the
same directory to mask credentials. A renewal during a read invalidates
that sample. The next read uses the renewed login. The reader also masks
recognizable retired tokens and bearer headers. Keep credentials out of
messages. An unlabeled opaque value from an old login cannot be identified
after replacement. This recovery
applies only to display. Send, Archive and Revive retain their own checks.

For a retained fixed-gateway Full Team with the qualified earlier History
writer, a fresh selected Member read can use the strict protected reader
when the original Startup witness proves that the named login changed.
The Member must be idle and have no issued or pending Member input.
The portal checks the original owner, journal cut, files and delivery
scope again for every continuation and before publication. The strict
reader must cover the selected Member's journal. A generic display
failure supplies no recovery proof, and a selected display cursor keeps
its original projection.

A worker can set a timer while it works. The paired history reader checks
the wake against the recorded schedule before it displays the worker’s
next turn. It masks the timer text and ID on recent and older pages.
Updating this reader leaves workers running.

On a fixed-gateway Full Team, protected History can remain readable after a
verified provider failure. Deploy matching versions of the native writer,
History reader, portal and browser assets together. The reader needs
the failed turn's adjacent receipt and a complete protected prefix.
The failed group has no final answer. A later successful turn can supply
its own answer. A failure at the current cut still blocks Prepare for
shutdown, and a failed group remains ineligible for a role snapshot.

A compatible site can set `historyReader.nativePlain = true` for the reviewed
reader that supports masked plain input display. The serving binary connects
this capability to the exact reader executable and checks the original fixed
gateway Team lead. The reader verifies the journal and the transition after
which that writer could no longer add private input annotations. It can then show
qualifying terminal inputs alongside receipt-backed browser inputs. A masked
row carries no delivery receipt. Existing file and steering inputs still
require their durable proofs, and runtime actions keep their independent
admission. Update the serving app and qualified reader together.

Keep the original runtime and serving outputs rooted for as long as the
selection is in use. Run the serving package's
`bin/workspace-portal-serving portal-serving install` to replace the
workspace portal instance's packaged unit entry. The command checks the
original profile, workspace, generated unit and native pair before stopping
the portal. It verifies readiness on the workspace socket against the selected
service process. On failure it restores the prior unit link, checks readiness
if the prior portal was running, and reports any rollback failure. Operator
admission continues to verify the original router and helper identities.

Verify access through the registered route. After an interrupted install,
rerun it with the same package. Use
`bin/workspace-portal-serving portal-serving restore` from the same package
to return a selected workspace to its original portal, including when
the candidate reader is unavailable. Restore reinstates the original
instance link when one existed and returns to template lookup otherwise.
Restore the ordinary unit before a later runtime transition. Reopen expired
browser scopes through the workspace landing page.

After qualification of managed creation and lifecycle together, a serving
package may declare `freshManagedNew = true`. Restore the original portal
before replacing a display-only installation with a paired writer. New
managed sessions then reserve its complete supervisor and native writer.
Existing reservations and sessions still use their original writer. Install
updates the portal unit and the product-managed `~/bin/dev-session` link,
which must already point to the original profile's command. Managed commands
carry the original profile generation and use retained custody to select the
helper.

The private CLI New helper runs from the selected own-writer serving package
and verifies the original profile generation and registered workspace before
connecting. The helper confirms the serving process on the private Unix socket
before writing the form. The serving portal checks the CLI peer during managed
New and on each receipt status read. The CLI peer has no ordinary operator
authority. The portal uses its existing discovery, handoff and worker path.
A lost acknowledgment leaves the request unconfirmed at its original progress
URL. The CLI sends one POST and follows receipt status only after an exact 202.
A paused request uses the existing Portal Retry action.

`portal-serving close-new` closes intake for that serving package while
retaining its existing sessions and command routing. If a fresh reservation
holds the workspace serving lock, retry after the reservation finishes.
Reinstalling the same pair keeps New closed. A paired install opens fresh
intake after recording verified readiness for that exact pair. If the install
is interrupted before that record is saved, New stays held. On retry, the
installer can verify an already healthy portal in place.

An armed Full Room can keep its existing streams while another operation
holds the transition lock. The supervisor still checks the current Room,
writer controls, and installed authority. Refreshing home directory permissions
or replacing the New declaration with an identical copy leaves the Room
connected.
The supervisor reads the current declaration before each operation and
every half second while connected. A lost watch or withdrawn
authority closes the Room. Starting a Room and admitting new operations
still require the transition lock. This behavior applies to supervisors
launched with the updated package. Restarting only the portal leaves the
running supervisor's watch in place.

Paired `portal-serving restore` takes the exclusive transition lock.
Restore requires proof that no retained session or reservation depends on the
paired writer. Stop all IRC rooms through their normal lifecycle before
attempting restore, even if you expect it to refuse. Startup compensation
restores both the instance unit and command links. Keep both package roots
available through completion and recovery.

### Reconnecting only the portal

When a selected pair must keep serving its existing workers, a successor
portal can set `portalServing.pairedPackage` to that exact selected package.
Use the same workspace, original runtime and `freshManagedNew = true`.
The successor can declare a different qualified reader for protected
History display of the exact paired writer. Conversations owned by the
original runtime continue using the reader declared by the selected pair.
The launcher and portal verify the immutable declarations, the original
runtime profile and the selected unit and CLI links. The portal also verifies
its own executable and service cgroup and continues to authenticate the
original runtime's operator peers. By default, the selected pair still owns the
CLI, fresh writer, intake and readiness, and file rights. Each retained worker
keeps its existing package authority.

For a running Snajpagent team, use the command in Handoff. It selects the
workspace and the CLI that can attach to that team.

For a reviewed compatible rollout, keep the original runtime, selected pair
and successor rooted. Put an `ExecStart` override on only the existing portal
instance. Clear the inherited command and use the successor's
`bin/workspace-portal-serving run-selected-portal %i`. Verify the original
fragment, drop-ins and links and the effective command before reconnecting
that portal. Verify the service executable and socket peer after reconnect.
For the default reconnect, use the same checks to return to the selected
portal by removing only the override and reconnecting again. This path
requires that the selected package can still read state written after
reconnect. The ordinary serving installer and restore commands continue to
use their existing declarations.

With `portalServing.useOwnWriter = true`, the successor supplies its own
writer for new sessions. Keep the selected pair's unit, CLI link and readiness
record. Check the original workers, portal and room before publishing the
successor's separate readiness record under the shared transition lock and
exclusive serving lock. New requires both records and open intake for both
packages. Use the successor's absolute `bin/dev-session` path for its sessions.

An own-writer successor can also declare `portalServing.previousPrimaryPackage`
for the exact previous own writer. That package must declare the same workspace,
runtime and paired package. New and the matched Start client use the
successor's writer. Starting from a plan still uses the original runtime.
New checks intake for the successor, previous writer and paired package
before reserving work. Whole Fork continues to use the previous
writer and its existing companion, and checks intake for the previous writer
and paired package. If the predecessor is itself a saved primary pointing to
the original flat predecessor, New checks all four package records under the
same serving lock. Whole Fork still checks the original flat predecessor and
paired package. Only the current primary admits fresh New. The intermediate
primary keeps its existing lifecycle, History, file and input recovery through
its exact saved package. Native Direct qualifications remain executable-specific.
The current own-writer CLI can participate in the longer chain, and the viewer
with both passive reader bindings supplies the server for that shape.

An ordinary successor can retain an ordered prefix of earlier ordinary owners
before the fixed R, N, H and D chain. Its package pins the exact predecessor
applications and writer digests. Only the current owner admits fresh New.
Readiness still covers every retained owner, and Whole Fork keeps its existing
D destination. A retained ordinary owner may share the same canonical reader
in the same role after the exact writer and reader pair is qualified for the
same capabilities, including Steps and session timing.

When the exact previous writer is selected for saved New requests, the current
CLI can confirm a handoff whose reply was lost during the cut. Use the original
`--request-id`, the exact dated slug with `--as-is`, and the same input and launch
options. A status read uses the receipt from that handoff. The viewer checks
the current CLI peer and the saved writer's authority independently.
Confirmation creates no provisioning grant. A Web Retry for an accepted
request still uses the saved writer and checks the original launch and input.
Keep that writer rooted even after fresh New intake is withdrawn.

Restore the previous override only if you can prove that the successor has
no preparations, reservations or owners. Withdraw its exact readiness record
under the same locks before reversing. If the successor has taken ownership or
the result is uncertain, keep both packages rooted and recover forward.

### Direct file permissions for the paired portal

The paired portal reads the optional root-owned regular file
`/etc/dev-workspaces/snajpagent-paired-files.json` for New and immediate
Direct files on its exact writer. Install it with mode `0444`. Schema `1` requires
`workspace_name` and `workspace_root` from the existing managed New declaration
and the booleans `direct_upload`, `recovery` and `download`. Each is checked
independently when used. New requires both upload and recovery
and the native file continuity proof. The portal checks the writer that
owns the reservation again before dispatch. Direct uploads require a managed
lead. A Solo lead with provider selection also needs a writer that
supports automatic steering. Recovery looks up exact Direct inputs.
Download covers proved files for active conversations. Existing
reservations on the original writer keep their original permissions.

Qualify the paired app and native writer on the installed file lifecycle before
adding the companion through the site configuration. Preserve the existing
managed New declaration and original profile. Changing only the companion
needs no portal or worker restart. On older supervisors, a host activation
that replaces a watched managed declaration can interrupt live IRC even if
the replacement has the same contents. Validate that behavior separately before a host cut.
Withdraw `direct_upload` first and retain recovery, download and package
roots while accepted inputs still need them. Turning off
one read right leaves the other subject to its own check. Removing the
companion withdraws all three paired rights. Closing New intake and restoring
the original portal still follow the separate procedures above.

## Source verification

```sh
nix develop --command ruby test/snajpagent_runtime_host_test.rb
nix eval --offline --impure --json --file nix/snajpagent-runtime-host-eval.nix
```

The source suite uses a fake manager, fixture executable and disposable
state. The evaluation exercises enabled and disabled configurations, exact
service settings, and coexistence with Pi. An installed NixOS VM check needs
the real supervisor and native shared-auth selector. Verify readiness,
host UID and namespaces, hot member addition, stale stop refusal, complete
descendant drain and scratch retention through that path.

### Response errors in chat

The latest live chat page can show up to three recent failed requests
that ended a turn. A row includes the request number within the turn,
transport retries and, when available, elapsed time and HTTP status.
Older writers may have recorded only a generic provider failure. A
detached writer with transport diagnostics can also distinguish a timeout,
a connection failure and an incomplete response. The portal never shows
provider error bodies or automatically resubmits a failed turn.

The optional `X-Workspace-History-Response-Failures` header comes from
the same authorized journal as the page. The portal checks at most 2,048
index entries and nine 16 KiB frames. Unsupported or incomplete data
leaves the conversation usable. These rows have no delivery or retry
authority and do not change pagination.
