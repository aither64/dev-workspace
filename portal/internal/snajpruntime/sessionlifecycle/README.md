# Retained snajpagent whole-session drain

The lifecycle caller owns authorization, the package and session ownership
locks, and the fence against new work and successor launch. Supply the
binding read through the retained binding reader and the current host
descriptor and invocation from authoritative retained runtime ownership.
Hold the same ownership lock through issuance, the call and its journal update.
A host reply for a historic request can still report `stopped` after its
successor starts. Currentness requires the caller's separate ownership proof.

Record `Retained.Target()` in the lifecycle journal before issuing a stop.
It binds the workspace, slug and session incarnation, the current binding
revision and a SHA-256 digest of the complete typed binding, and the exact
host instance, request, descriptor digest, boot, invocation and cgroup.
The descriptor's binding revision anchors its original issuance. The current
revision can be newer after publication of the native ID and session readiness.
Keep the original stop target on retry and supply fresh authoritative retained
state. A different target holds before any host call.

`Observe` reopens the exact staged descriptor and calls only the passive host
inspect. A stopped observation does not certify that the host persisted its
drain receipt. `Stop` reopens the same descriptor and invokes the existing host
controller's exact conditional stop. A successful outcome must report `stopped`
with the same complete invocation and zero main PID. The installed helper owns
the check for a terminal unit with no job and an empty or absent descendant
cgroup. It also owns same-request replay. A transport failure, pending result,
or incomplete identity leaves the caller's journal and admission fence in place.

After an acknowledged stop, retain `DrainProof.Target()` and advance the
existing journal to its verified-drain phase while still holding ownership.
Retain separate proof for cleanup and compare the saved target with current
ownership before reusing it. The adapter opens the staged request while the
instance layout is retained. The journal must save drain evidence before
physical cleanup removes those prerequisites. Scratch, worker records, and
retained history have their own ownership checks.

Whole-unit drain is the boundary for eventual archive, revive and delete work.
Conversation Stop addresses an exact native turn, and goal pause controls
continuation. A drain receipt does not verify a committed history watermark.
The adapter runs on demand for one retained session, with one binding encoding,
one frozen descriptor validation and one host-controller call per observation
or stop. The host controller performs its own fresh inspect inside `Stop`.

## Candidate archive drain checkpoint

`DrainArchive` is an internal library entry for the already admitted explicit
archive operation. Its caller owns transition and destination exclusion,
package generation recheck, coordination admission and the prior accepted
operation ID. Before calling it, establish the exact current original
invocation independently of the host's historical receipts, and hold any
unresolved transfer. Keep the same locks through the call and its journal
writes. This library introduces no process boundary or separate lock.

The checkpoint retains an exact stop target in the existing
`worktrees/.locks/<slug>.archive.json` path. Its schema is 6, its mode is
`archived` and its phase stays `prepared` after an acknowledged drain. The
checkpoint is covered by the existing pending lifecycle fence. It refuses
existing cleanup sidecars, service preludes, conflicting journals and other
archive schemas. An ordinary archive executor cannot consume this schema.

The stop target is immutable and synced before the conditional host stop.
A lost or incomplete reply leaves the same target issued. Retry under fresh
admission and the same archive operation to settle only that exact stop.
An exact acknowledgement is published atomically in that same journal. A
retry of the acknowledged checkpoint revalidates current ownership and
returns the retained proof. The lifecycle owner must add compatible journal
recovery and separately prove stopped history and safe retention before
advancing an archive. That later integration also owns the cleanup sidecar.

## Archive and removal after managed Resume

The installed archive and removal commands keep the current writer and original
input evidence in the existing paired lifecycle record. Schema 5 of the
private snajpagent subrecord carries the entire completed Resume arm, including
the link to the source archive when present. The outer lifecycle, cleanup and
removal schemas keep their existing meanings. The pair admits ordinary phase
advances only when the completed arm is unchanged. Before entering quiescence,
the existing size checks reserve room for the eventual receipts and final cut.

A later Resume loads the immutable subrecord from the exact selected archive.
The new continuation names that archive and its digest. It replaces the prior
arm under the held lifecycle exclusion, then records each issue before
sending it. After possible issue the same operation can only inspect. The
lead and members retain their original initial input and publish together
after the new supervisor proves every current writer.

Archive, removal and inventory use each original issue's writer and binding
prefix. Terminal receipts survive without reissuing input. A prior Stop is
compared from its settled idle cut through its issuing seal, intervening seals
and the current idle cut. The stopped reader holds the final writer lock
while checking those bounds. A fresh Archive samples the current writer's
protected journal through EOF, including typed turn coverage on the paired
package. The files and consent records stay private, and Resume carries no
Communication or IRC grant to the new invocation.
