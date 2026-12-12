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
