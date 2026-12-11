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
