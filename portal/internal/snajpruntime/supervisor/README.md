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
