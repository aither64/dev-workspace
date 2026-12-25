# Managed snajpagent owner launch

`Launch` runs inside the authorized Linux session supervisor. Pass the exact
native executable, the approved absolute working directory, a dedicated
owner-private persistent dotdir, a managed configuration file, and the worker
environment. New workers take an explicit name and require an empty native
`sessions` directory. Resume takes the full retained native session ID. The
supervisor authorizes the worker binding and its retained behavior before
calling. The native CLI uses `HOME` for the working root of a new session and
retains its recorded root and continuation behavior on resume.

The supervisor owns the host unit, mount namespace, scratch, and credential
selection. Default native DOTDIR credential storage works for a disposable
worker. The managed workspace enrollment will use the explicitly selected
native auth directory, shared as one directory across workers. Keep the
private session directory visible to the authorized CLI and portal adapter,
including when scratch is mounted separately.

Legacy launches use the public `--name` and `--resume` CLI on an ANSI PTY.
The launcher checks the exact SV/1 session and instance, the classic passive
SA/5 status, matching Unix peer credentials, and the native writer lock.
Before detaching, it verifies that the owner came from the launched frontend
and is running the selected executable. It closes the frontend PTY without
sending input and waits for the same owner to report detached. `Owner`
records the native ID and instance and the kernel boot, PID, and process
start identity. A successful return identifies that incarnation at the time
of observation. The caller checks freshness again before using it.

For a qualified managed New package, the supervisor selects the private
`--internal-managed-new-v1` entry for the original named lead. It passes
the pinned config byte digest and initial input commitment. FD 3 carries the
one exact startup READY report and EOF. The frontend stays attached through
the owner parentage check. The launcher also verifies effective
`managed_new_off_v1` on the owner connection before and after detaching.
See `design/session-view.md` in the selected snajpagent source for the native
session view contract.

The ordered `HostTools` list supplies one socket and one SHA-256 digest
per registration. Pass the digest with a trailing `--host-tool-v2` pair
and the child end on FD 7, 8 and so on. Reserve FDs 3 through 6 for the
startup report, legacy member report or fixed context, IRC and fork input.
The launcher consumes the child ends even if admission fails. Only the
older Tasks package uses `--host-tasks-v1` on FD 7 by itself.

`ObserveState` takes the admitted dotdir, selected executable, and exact
retained owner. It checks the kernel peer from the SV/1 connection that
supplies the state and checks the process start, executable and native writer
lock around the read. It works during CLI attachment. One call uses one
Unix connection, one hello and one state under a one-second deadline.
The history reader still verifies the advertised journal prefix.

`ConnectTerminal` takes the same retained owner and paths plus the exact
cgroup v2 path from the caller's fresh verification of the supervisor
invocation. Run it in the host PID and cgroup view used for that verification.
It uses one passive SV/1 hello and authenticates the actual
terminal connection against the same Unix peer, native writer lock, boot,
process start, executable and cgroup. The connector sends zero terminal
bytes and leaves controller admission to the native terminal handshake.
The caller owns workspace and lifecycle admission through handoff. Transfer
the connected stream itself to the terminal frontend. If that stream ends,
a new attempt requires fresh admission.

`ErrOccupied` means that launch admission found an existing worker or another
launch on the same dotdir. Pre-exec errors leave the request unstarted.
`ErrUncertain` means the frontend started, so it may have created or resumed
an owner. Retain the original request and the returned identity fields.
For legacy requests, resolve the original effects before retrying. Managed
New uses exact Inspect on the original supervisor after Start. On failure
the launcher closes and reaps its frontend while leaving native owner
recovery to the supervisor.

An explicitly admitted fresh-context recovery preserves the original
session ID and starts a distinct native view instance. It uses
`--recover-context-v1` with the exact stopped cut and role anchor. The first
authenticated view must attest `context_recovery_v1` in the held phase at the
new journal boundary. A launch receipt by itself grants no permission to
open ingress or resume provider work.

Before that boundary is written, the stopped pin can add and sync
`lock.recovery` as a second name for the original empty `lock`. Both names
must remain on the same inode so legacy writable opens and offline repair
refuse after the owner dies. Every authorized restore must preserve that
hard link and reprove the replacement's exact custody. Refuse a split pair
and preserve the existing files for reconciliation. Rollback across a
recovery boundary requires a writer that understands it.

Verification uses a scoped PTY process test and synthetic terminal status
frames. The opt-in `TestPinnedNativeLaunchAttachResume` uses the selected
source-built snajpagent with model `none` in an isolated registered fixture.
