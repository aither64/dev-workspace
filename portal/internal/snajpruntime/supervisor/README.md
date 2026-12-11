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

Startup publishes only the control listener. Member creation, native owner
launch, credentials and provider activity require later admitted operations.
Only the `observe` request is supported. Work per request is constant with
respect to retained members and history. Each peer has a one-second deadline.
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
It waits for both durable writes before invoking the public native CLI. The
receipt retains the launch scope and a digest of the child environment. The
raw environment stays in memory. A resume keeps the prior owner identity in
its receipt and must produce a new instance of the same native session.

`InspectWorker` reads one bounded atomic receipt for one member. It performs
no directory scan, native connection, process launch or state repair. A ready
receipt records the owner observed at launch and can outlive that owner.
Calling `LaunchWorker` again with the same UUID and inputs can return that
receipt or reconcile an unknown launch by verifying the complete original
detached owner identity. It cannot exec again. An interrupted pending attempt,
a refusal, or an unknown attempt without that witness stays held. A different
request cannot replace a held attempt. A later host invocation needs a
separate retained-state transfer contract before adopting these receipts.
