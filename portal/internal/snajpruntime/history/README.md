# Passive snajpagent history

The adapter implements the shared conversation pager over a verified native
watermark. Callers establish read admission for the exact workspace, retained
session and member incarnations, and native ID. They supply the verified live
owner generation or prove that the stopped source is inactive. They also
provide an explicit literal-redaction snapshot and revision, with an empty
snapshot allowed when that is the authorized state.

Create one [HelperPool](helper_linux.go) per runtime and call Close at runtime
shutdown. Use Source for each freshly admitted read, then pass the source
and verified view to NewReader. Keep admission through the read.

For the newest page of a proved stopped source whose watermark is unknown,
CertifyStopped returns the verified watermark and the warm source for
NewReader. It validates the first native page before retaining the bound.
A warm certification rechecks the same bound, and explicit reads retain
that bound for the life of the helper. Use Source with the recorded
watermark for live reads and older cursors. The caller owns proof of stopped
inactivity and redaction admission throughout certification and reading.

The transport follows V1 in the native repository's `design/history-helper.md`.
Only trusted executable, state-root, exact ID and mode arguments reach the
child. The launch uses an empty environment, with the redaction snapshot
on its private input pipe. The pool retains its digest and revision as
custody evidence. It discards stderr and returns bounded errors.

The pool holds at most eight helper processes, including those being reaped.
One process serves each warm retained member. Each page costs one bounded
exchange. A cold read adds one process start and one setup exchange. Warm
reads reuse the native verifier and one-page cache across concurrent tabs.
The pool serializes exchanges and bounds the lane to eight outstanding
reads, with an eight-second read budget that includes queue time. Frame
reads are capped at 512 KiB. Replacing an admission or redaction snapshot,
invalid helper output, or an interrupted active exchange retires the child.
Capacity evicts the least recently used idle helper.

A lost view or evicted older cursor returns reset. A native expiry keeps
the current warm helper available for a fresh newest read. Canceling a
queued read leaves the active child exchange in place. Canceling an active
exchange closes its pipes and reaps the child before returning. The process
slot stays held until the operating system reports the child exited. The
helper projection contains committed terminal items. A separate native
stream owns in-flight presentation.
