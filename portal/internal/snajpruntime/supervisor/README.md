# Passive snajpagent supervisor

The unprivileged host bootstrap runs this fixed command in the admitted unit:

```text
APP/bin/workspace-portal snajpagent-runtime supervise --launch-request CREDENTIALS_DIRECTORY/launch.json --instance INSTANCE --request REQUEST --digest SHA256 --instance-dir STATEROOT/instances/INSTANCE
```

The host supplies `CREDENTIALS_DIRECTORY` and `INVOCATION_ID` from systemd.
The descriptor is the frozen schema-1 launch snapshot. The application reads
one bounded regular file, hashes its exact bytes, and verifies the supplied
instance, request and executable closure. The instance directory belongs to
the workspace UID and has mode `0700`. Its location remains visible to the
outside controller after the worker scratch mounts are in place.

Readiness is one passive exchange over the stream Unix socket `control.sock`
with mode `0600`. The client sends exactly this line, terminated by LF:

```json
{"version":1,"operation":"observe"}
```

The supervisor checks the caller's Unix peer UID. It writes one JSON line
with `version`, `descriptor`, `digest`, `boot_id`, `invocation_id`,
`control_group`, `pid` and `pid_start`, then closes the connection. The
controller checks peer credentials and compares the observation against the
retained request and a fresh authoritative host invocation inspection before
relying on readiness. A socket path or an observation alone grants no
controller authority. Packaged activation still requires the separate
installed application capability and host integration.

Startup publishes the control listener and waits for admitted operations. A
passive bootstrap accepts only `observe`. Work per request is constant with
respect to retained members and history. The initial peer deadline is one
second.
On orderly shutdown the supervisor closes its listener and removes its own
socket. An existing socket causes startup to fail, including a stale socket
after hard termination. The host/controller must establish predecessor drain
and recover the exact owned socket before a successor may start.

## Admitted worker operation

`LaunchWorker` is an internal operation for the admitted supervisor process.
The caller supplies the observation from startup, its persistent instance
path, the selected native store executable, and the authorized environment
and optional workspace auth directory. Before calling it, authorize the
member and prepare an owner-private `members/<member>/dotdir` under that
instance and a private `members/<member>/config.ini` with the rendered
provider settings. Configuration references provider credential files. The
worker operation leaves credential enrollment and rotation to their owners.
With an explicit auth directory, native start and resume use `--auth-dir`
with that directory. Otherwise native auth uses the worker dotdir.

Each operation has a stable UUID and binds the member, working directory and
SHA-256 of the prepared config. A start supplies a native session name. A
resume supplies the current ready request UUID and its exact native session
ID and working directory. The operation takes a nonblocking member lock,
persists the pending receipt, then writes a request-specific config snapshot.
It waits for both durable writes before launching the native frontend. The
receipt retains the launch scope and a digest of the child environment. The
raw environment stays in memory. A resume keeps the prior owner identity in
its receipt and must produce a new instance of the same native session.

`InspectWorker` reads one bounded atomic receipt for one member. It performs
no directory scan, native connection, process launch or state repair. A ready
receipt records the owner observed at launch and can outlive that owner.
For legacy requests, calling `LaunchWorker` again with the same UUID and
inputs can return that receipt or reconcile an unknown launch by verifying
the complete original detached owner identity. It cannot exec again. An interrupted pending attempt,
a refusal, or an unknown attempt without that witness stays held. A different
request cannot replace a held attempt. A later host invocation needs a
separate retained-state transfer contract before adopting these receipts.

## Worker control exchange

The installed bootstrap appends `--auth-dir ABS` using the configured owner
home and the canonical workspace path from the verified descriptor. The
path is `$HOME/.local/state/dev-workspaces/snajpagent/<workspace basename>-<first 16 SHA-256 hex>/dotdir/auth`.
The bootstrap derives the path without opening or creating that store. The
supervisor selects `APP/bin/snajpagent` and the bootstrap's tool environment.
Only the legacy observe exchange is available without the trusted auth flag.
The candidate package must supply the fixed native executable before enabling
worker operations.

A selected application may qualify the private managed New entry with
`share/dev-workspace/snajpagent-managed-new.json` containing
`{"schema":1,"managed_new_contract":1}`. The fresh v1 lead request binds
the initial input commitment along with the config digest. The supervisor
uses the private FD 3 startup report on this path. Legacy start and resume
use the public CLI.

The controller first admits the lead request and publishes its canonical
schema-1 JSON under `members/lead/requests/<worker UUID>.json`, mode `0600`.
The record binds the worker request to the exact host invocation, descriptor
and supervisor process. Publishing the same bytes is idempotent and changed
bytes for that UUID are rejected. The controller retains the host and worker
references, including the SHA-256 of the entire staged file, before dispatch.

The controller validates the same Unix connection's peer UID, PID and live
start tick against its fresh host and supervisor proof before writing. It
sends one canonical JSON line of at most 4 KiB and closes its write half. The
line supplies version 1, the operation (`worker-start`, `worker-resume` or
`worker-inspect`), the exact `host` reference and the exact `worker` reference.
The supervisor compares the startup identity, then reads and verifies the
private staged file. The wire takes no paths, credentials or command arguments.
The supervisor binds its reply to the entire request, returns an outcome and
an optional exact receipt, then closes the connection. The observe frame and
reply remain unchanged.

Final installed Start admission can wait for a retained maintenance owner
while the socket is open. An original managed New supervisor at binding
revision 1 may wait past the initial second if it has received zero bytes and
no ancillary descriptors and has no Ready witness. The same connection has
up to 18 seconds from the start of handling to receive the exact staged lead
Start. Once its first bytes arrive it has at most one second within that same
budget to finish the frame and close its write half. Other late frames are
discarded before dispatch. Admission and lost outcomes keep the existing
Inspect-only recovery rules.

A successful mutation returns `found` with a `ready` receipt. An inspect
can return `found` for any exact retained receipt state. For managed New
after a Start, recovery uses Inspect only. A managed Ready receipt requires
the same supervisor invocation's exact in-memory stage and receipt witness,
published after the Ready directory sync succeeds. A failed sync, a successor
supervisor or a mismatch leaves the receipt held. Inspection never repairs
the files or retries the launch.

Inspect reports `held` while the member writer can still be syncing an
outcome. Other outcomes are
`missing` (inspect only), `held`, `conflict` and `rejected`. After a lost
mutation reply, use a separate exact inspect. An absent receipt does not
settle an interrupted effect. The admitted operation is supervisor-owned
after the complete frame and client disconnect does not cancel it. A shutdown
retains the existing durable worker fence. The listener bounds concurrent
peers and deadlines. Inspection reads two bounded files for a single member,
without scans, probes or mutation.

## Automatic IRC team peer startup

An automatic IRC team uses the original committed lead input and one
preselected Add UUID per peer. The member stage binds the frozen role
context and native configuration. FD 4 contains the bounded host context
packet, and FD 5 registers the writer for supervised IRC v2. These
descriptors carry context and room custody. Agent messages use the native
room.

The peer starts without a rollout input. Its Ready publication joins the
issued stage and observed owner with the native view's typed
`session_created` anchor. The startup row has no input claim. Reconcile
a lost Start reply by inspecting that exact issued stage. A missing
witness keeps the operation held. A partial Add or Ready may finish only
for the exact next slot in the frozen roster prefix. The room coordinator
proves every JOIN before enabling model work.

While a Room grant stays enabled and the original writer controls remain
open, the authority watch can reconnect one dropped peer pair at a time.
It settles outstanding commands and releases the previous transfers before
checking whether the peer is idle. A busy peer yields the next watch pass
to other dropped peers. Repair keeps the same generation and the other peers'
streams. Full Room status still requires joined agent and operator routes.
Withdrawal or loss of the authority watch cuts the Room and uses the
existing retirement path.

Fixed mixed Team workers record `native_team_fallback` in the worker
request and retain the exact configuration digest on Resume. The app earns
`snajpagent-native-team-fallback.json` when the selected native Team executable
passes the mixed fallback proof from its locked source. Before releasing
mixed workers, the supervisor uses the existing JOIN observations to verify
that the lead and peers opened the same private enrollment directory. It
compares that directory with the configured path before each fresh RUN.
Renewal within the same directory preserves the identity.

An owner with a mixed configuration supplies the retained auth revision in
its covered Stop proof.
Resume appends that revision to the original lead or peer cut. The peer context
digest keeps its original position. If credential continuity alone fails, an
exact mixed Stop proof may record retirement with `direct_covered=false`
and no revision. The lifecycle reader checks this against the original mixed
launch and requires a covered proof for Resume. Key-only Team workers keep
their existing cuts, and standalone or selectable solo launch arguments
retain their format.

A fixed IRC v2 lead can carry `goal_policy_v1` when its original app supplies
the managed-session, native Team and `snajpagent-native-team-goals.json`
proofs. The worker request freezes capability independently of the owner's
saved choice. A qualified fresh lead attests a disabled active policy at
generation zero. A restored lead attests a held policy at the same initial
generation and waits for explicit idle confirmation. Peers use the
goals-off contract. Resume checks the capability against the exact
predecessor along with the config digest and existing cut.

Direct subscription launches use the separate
`snajpagent-native-direct.json` package proof and a fixed provider config.
The worker request binds `native_direct` and the optional
`primary_daybreak` choice to its config digest. Full Team writers also
require the native Team proof. Every writer agrees on route and Daybreak
consent. Direct and mixed writers use the same shared auth-directory
proof through JOIN and peers-first RUN, and retain the same credential
suffix in covered Resume cuts.

### Automatic recovery of a whole Room

The recovery-only protocol requires a qualified launching pair. The Team
roster retains the ordered cohort, creator and endpoint. Its Room record
continues to store the authoritative grant and phase in the legacy encoding.
The capable launcher separately syncs a compact, private desired-membership
and epoch binding before the roster CAS. The committed grant selects the
matching binding. Retained inventory, receipt and archive consumers see the
canonical roster. The aware Room projection additionally verifies the
binding and the matched package. Fresh capable publication requires all
owners to advertise the native capability. The marker is installed only by
a separately qualified pair. There is no conversion of earlier grants.

Whole watch loss shuts down the epoch's shared native latch before cutting
the streams. The supervisor owns this transition even without a portal tab.
It persists closing and drains already-issued control replies, including
ordinary pair RELEASE, before HOLD. After HOLD it uses only the scoped
epoch RELEASE, lead last, then closes the controller's old streams before
recording revocation. A fresh Full admission
gates each successor and native effect. Busy work can wait with bounded
backoff. Withdrawal, changed custody or an unresolved effect holds the
attempt. Lifecycle withdrawal first commits closing, then withdraws
that same epoch under the existing lifecycle and Team authority. If
automatic recovery already retired the exact sampled epoch, lifecycle
records withdrawal without another native exchange. Peer-only repair
leaves the epoch and latch in place.

Each successor uses a new latch and fresh streams. Joined agent and operator
roles and current RUN on every seat must precede latch activation. The
landing's authorized Status and signed route checks distinguish ready
from an enabled grant still joining. Old Room reads and cursors have no
authority on the new epoch. Recovery leaves the existing context, input
receipts, drafts, history, settings and goals on their original scopes.

## Approved native contacts

A contact connects two current registered lead lineages under their saved
Communication grant. Each lead must advertise `irc_contact_v1` on its
owner-authenticated session view, and its matched supervisor must identify the
same Ready lead. The controller orders the two slugs to select host and client.
It allocates two Unix stream socketpairs and transfers the agent descriptor
before the operator descriptor to each supervisor. The contact binding includes
the grant generation, both conversation and owner identities, both supervisor
invocations, and a fresh attempt ID. The endpoint name includes both registered
slugs in host/client order and a digest of the binding. Native `irc_state`
shows the opposite slug as `peer_session` so leads can distinguish contacts
that use the same IRC nicks. The controller carries no chat payload.

Each supervisor serializes its contact exchanges with Team exchanges on FD 5.
The native v2 offer acknowledgment gives both descriptor identities in order.
Activation keeps the same endpoint and transfer on that side. The operation
succeeds only when both sides acknowledge that their native routes have joined.
The supervisors hold shutdown descriptors and watch the exact grant and owner
lifetimes. Stop, withdrawal and lifecycle drain shut down the streams before
checking native release. An unread contact RELEASE timeout reserves FD 5 for
that release. Retry reads the exact acknowledgment without resending the
command. Control loss or a malformed reply fences the shared channel.

A held or lost contact can reattach after an explicit operation confirms current
consent, proves both owners and settles the former transfer. The route has no
persistent delivery queue or replay. Stored Communication grants and historical
message receipts keep their existing formats. Fresh portal delivery involving
Snajpagent is disabled, including after a mixed-version restart of the portal
onto a build that supports the native contact policy.

## Host tools

The application supplies `TeamAuthority.HostTools` for an admitted worker.
Register a `HostTool` with a unique name, a description, an object schema
and a callback. The supervisor queues each definition on its own socket
before launch. See `design/session-view.md` in Snajpagent for the v2 packets
and [owner launch](../ownerlaunch/README.md) for descriptor order.

One reader blocks on each socket until a call or shutdown. The supervisor
checks the sender, ready receipt, session, instance, turn and registered
name. The handler checks current authority for the operation and validates
its arguments. A confirmed call returns `committed` with text or a JSON
object. Return `rejected` only when the operation had no effect. If a
write may have reached the service, return `unknown` with instructions
for checking it. Each service owns its version and delivery checks.
The supervisor never resends calls. Losing a tool channel leaves the
report and IRC custody checks in place.
