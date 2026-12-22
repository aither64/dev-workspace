# Native Stop coordinator

The Linux coordinator takes an already admitted lead, its original root and
binding revision, the exact native owner, and an injected execution lock. The
lock covers the stable conversation across owner replacement. The caller
must use the same exclusion for competing execution paths. The injected
admission check revalidates the original owner, the Stop grant, and the
execution hold. A pending automatic-goal policy can still permit Stop.

The private store uses the workspace user-state namespace. It keeps one
canonical, owner-private record per retained session and lead incarnation.
The record contains a single Stop operation ID and distinct native pause and
cancel request IDs. Initial publication and each checkpoint sync the file and
directory. Each checkpoint compares the whole previous record under the
execution lock. The retained record is a hold for other dispatch paths to
enforce. This package has no hold-removal operation.

An explicit Stop joins the retained intent or creates it when absent. Each
native mutation has a separate issued checkpoint before dispatch. A crash
after the checkpoint and before sending leaves the effect unknown. The
original connection can await a pending receipt and recovery can look up the
original ID on the original instance. Reconcile only observes and resolves
existing evidence. It leaves unissued work for an explicit Stop. A successor
cannot issue or look up the original operation.

Cancel can follow a proved empty set or a complete pause of the original set.
A partial or uncertain pause retains a verified prefix. For an active turn,
a matching committed cancel receipt proves the cancellation intent. A later
same-turn user/cancelled terminal proves interruption followed that intent.
The journal alone does not identify a sole cause. A verified natural end can
win before or after intent. A failure or different interruption stays
incomplete. The final result requires a fresh idle observation on the same
verified chain with the proved pause revision and zero active goals.
An observed successor turn or competing goal revision leaves a durable hold.

A settled Stop can remain a barrier after Archive and Revive. With destination
exclusion held, the caller uses `ReadSettledVerified` to validate the original
intent against the exact issuing interval in verified writer custody. The
original final idle boundary must join to the issuer's seal, each successor
seal, and the admitted current boundary on the same directory, journal, and
writer lock. The evidence reader opens one current source and verifies each
distinct interval within the existing helper limits. Equal cuts prove
continuity without proving later work. Same-owner explicit Send can continue
from a later idle cut once the bounded journal check reaches that cut.

A fresh Stop can replace that barrier when a verified later boundary has a
different active turn or active goals with a revision beyond the original
final idle sequence. The store syncs three aliases for the old intent, keyed
by its browser operation and both native request IDs, before replacing the
exact prior slot. Both native IDs stay reserved even when a step was unissued.
An interrupted replacement holds the slot. A retry of an old selector is
stale after transfer or retirement. Passive Direct and Composer recovery can
return a saved terminal result after transfer when the original attempt and
indexed claim match the sealed issuer. An accepted event must lie within that
issuer's interval. These reads use the ledger and verified custody alone.

The Web adapter bounds fresh selected Stops by one 60-second ingress
request. The first 30-second phase includes resolution and Pause. On an
active turn, a complete Pause must be verified, persisted, and released
from its native lease while the first phase and action authority are
still current. Only then can Cancel, terminal verification, and the
synced final idle checkpoint use a second phase of at most 30 seconds.
After the coordinator returns the exact completed interruption with
Pause and final idle proved, the Web adapter can move passive HTTP
publication once to the remaining original request budget. Both phase
and request must still be live at the handoff, with the original grant,
action authority, and server lifetime current. The adapter still verifies
the idle pin before and after fresh admission and bounds the write and
flush. Natural end and incomplete outcomes stay on their current phase.
Recovery and unselected Stop retain their single phase. Native dispatch,
lookup, and independent verification limits remain the same.

The transport has no atomic goal-revision argument on cancel. It compares
the exact turn and refuses active goals. The coordinator rechecks the pause
revision under the acquired lease and at final reconciliation. A goal
lifecycle change between those checks can leave a committed cancellation and
an incomplete Stop.

This package makes bounded, on-demand requests. It has no polling loop,
background worker or history scanning. The tests inject native metadata and
custody and use real temporary intent files. The browser adapter, live
terminal metadata verification and enforcement of the hold by schedulers
belong to their respective owners.
