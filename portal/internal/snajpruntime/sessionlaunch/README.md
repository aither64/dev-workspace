# Admitted snajpagent lead creation

This controller continues one accepted lead-only New operation. The caller
holds the existing shared workspace transition lock and exclusive destination
creation and runtime locks throughout each continuation or publication.
Supply the exact accepted receipt projection and an admission callback that
rechecks the workspace registration and immutable accepted receipt under those
locks. The caller provisions the private instance and worker paths, accepted
provider configuration and verified package GC root before calling the
controller. No input text or credential material belongs in the projection.

The continuation lives under the private user-state workspace namespace at
`snajpagent/<workspace-key>/creation/<slug>.json`. Its immutable specification
binds the receipt, session and lead incarnations, initial input operation ID,
host and worker requests, accepted config digest and owned paths. The slug
locator is independent of request and instance IDs. Changed values therefore
conflict with the original operation. A pre-existing binding without a
matching continuation holds creation.

| Checkpoint | Retained evidence and next authorized action |
| --- | --- |
| Accepted | Freeze the specification and reserve the lead slot at binding revision 1. Stage the host descriptor. |
| Host issued | Retain the exact host request and digest before the first start. A retry only inspects that request. |
| Host running | Retain the exact boot, invocation, cgroup and main PID. Require authenticated supervisor readiness for that same invocation. |
| Host ready | Retain the exact supervisor observation, including its process start tick. Stage the lead request. |
| Worker issued | Retain the exact worker request and digest before the first start. A retry only inspects that request over the same supervisor. |
| Lead proved | Retain the exact native owner and pin its session ID in the creating binding at revision 2. |
| Input proved | An explicit `PublishReady` call must first verify committed admission of the original initial input operation for the exact lead and owner generation. Persist that proof before advancing the binding to ready at revision 3. |

The initial-input verifier receives the admitted operation ID, conversation
and full owner identity. It uses the original browser and native IDs and
verifies the exact rendered wire payload from the accepted receipt. The
controller requires and retains a committed `input_received` receipt for
that operation. Dispatch belongs to the caller's separate input path.
The controller does not change manifests or arm a goal.

Both native sends follow synced issuance checkpoints. If the controller
stops after the checkpoint and before an observable submission, the retry
holds when inspection finds no matching outcome. It needs a separate
recovery decision before any new send. An unknown response, missing receipt
or changed supervisor never authorizes a duplicate effect. A warm or cold
retry can advance only on the exact host and worker records. `Inspect` only
reads the continuation and binding. A returned ready phase describes retained
creation evidence and makes no live owner claim.

The installed host controller implements both the host helper and the
authenticated supervisor exchanges. A trusted installed managed New caller
selects `RequireInstalledStartAdmission` and supplies the same controller
for both ports. `Continue` binds the caller's admission to an attempt-local
copy. It rechecks after each synced issue and again at the corresponding
helper invocation or v1 Start write. The caller retains its locks through
the exchange. Package qualification and action grants are separate caller
prerequisites. Source checks use private temporary directories, the real
binding store and fixture host and worker replies.

On a fresh installed `ManagedNewV1` launch, a valid `Starting` reply for the
exact saved request allows `Continue` to call `Inspect` once immediately. Both
calls share the original 25-second helper budget and any earlier caller
deadline. `Continue` revalidates the request and current admission before
inspection. To advance to `HostRunning`, it needs a fresh admission check and
a complete `Running` observation on the same boot. Any invocation and cgroup
reported by `Starting` must still match. If the check or observation fails,
the request stays at `HostIssued`. A later authorized continuation can inspect
that request without repeating `Start`.

```sh
nix develop --offline --command go -C portal test -mod=readonly ./internal/snajpruntime/sessionlaunch
```

## Preflight for a prior worker

For a retained New request with no initial input issuance, call
`PreflightOriginalWorker` under the transition and destination locks.
Supply the exact frozen spec and a common retained `ReadAdmission` check.
Treat a zero result as clean absence only when the error is nil. A valid
checkpoint through `HostReady` returns the phase with no worker proof.
Hold on missing or inconsistent evidence, including a binding without
its continuation or input proof without issuance.

From `WorkerIssued` or `LeadProved`, preflight requires the managed
launch commitment and the same host, supervisor, stage and Ready worker
receipt. It uses one passive host helper invocation and two authenticated
supervisor exchanges, with fresh admission after each wait. The original
supervisor can recover a lost successful Start reply from its synced
witness. A replacement or uncertain attempt holds. Preflight leaves the
continuation and binding as found and performs no Start, stage or repair.

Use the returned identities to attest the owner on the actual view
connection before any dependent probe or input. A proved owner at revision
1 still needs the ordinary binding transition to revision 2 before
submitting input. Keep any already-issued input on the passive receipt
lookup path.

## Retained lead custody

Use `OpenLead` with the projection of the exact accepted New receipt and the
current retained binding while holding transition and destination ownership.
Its read admission callback rechecks access to that receipt. The reader opens
the original private continuation and the retained binding. It validates the
accepted identities, frozen spec and saved phase with the creation validators.
An original proved lead is available once the creating binding records its
native ID at revision 2. At ready revision 3 New and Plan retain the exact
committed initial-input receipt. A Fork retains the proved inherited seed
and no input receipt. An interrupted ready publication can retain the origin
proof while its binding still says creating.

The returned spec and observations identify the original creation or the fully
published successor. The caller needs fresh invocation and owner evidence
before using a live runtime. A successor or teardown requires its own lifecycle
proof. A first read uses the retained continuation and binding. A successor read
also checks each explicitly linked archive once. These checks do not start a
native connection, launch a process, scan for ancestors or rewrite records.

Under admitted custody, `LeadCustody.Origin` returns the journal anchor for
the sealed cut. For a Fork it is sequence 2 and the original seed operation.
Each linked archive must carry that same pair. A replacement keeps the
original seed commitment and the `ForkProved` phase. Its worker request omits
the startup payload. Writer continuity records the original seed identity
separately from receipt-bearing input and each current producer interval.


Shutdown samples and stopped pages use that same creation evidence. A
qualified Archive or Delete can preserve cold custody after exact Prepare
and a protected page through the sealed journal end. Revive also requires
positive replacement coverage for every owner. A New with private input
annotations stays cold-only. Removal keeps each receipt-bearing origin's
issuance and requires its absence for a Fork.


## Team lifecycle custody

The ready Team reader verifies the original revision-3 lead prefix before it
admits the ordered Add and Ready suffix. Initial input, Stop, and Direct and
Composer claims retain their original lead and binding scope. The lifecycle
command captures the full binding and the first assignment of each ready member.

An active IRC grant must close on the original supervisor. After both native
release receipts and durable revocation, the command freezes one final journal
cut for the ordered cohort. A changed cut needs bounded native ancestry, fresh
protected coverage, detached writers and exact terminal delivery evidence.
The paired journal records each prepare generation before issue. After all
writers are prepared, the inner drain checkpoint precedes the single host Stop.
Recovery uses the saved prepare requests and the exact stopped invocation, then
checks every writer lock and journal EOF before cleanup.

Team Revive reauthorizes the original roles before tracking restoration and
again before host issue. It uses one replacement host. Each member keeps its
original native session ID and assignment proof, with a fresh owner and fresh
private channels. The continuation publishes current custody after the lead
and all ordered members have independent Ready and detach proofs. The original
creation and delivery receipts remain the owners of their earlier attempts.

A later Archive seals the current owner and freezes its whole completed Resume
arm with a digest-bound link to the source archive. The next Accepted request
replaces that arm only after verifying the exact drained record and comparing
the whole arm under lifecycle exclusion. Each archived operation stores one
arm. Recovery follows the selected links and only inspects an issued successor.
Unlinked first-transfer records retain their original format and embedded cuts.

A retained read validates the restored binding at its frozen prefix before
admitting any later ordered Add and Ready publications. Writer continuity is
returned separately from Ready digests. It binds one issuer per interval on the
same directory, lock and journal. An interval excludes its incoming cut and
includes its outgoing cut. Equal cuts contain no events for that issuer. A live
reader establishes the last endpoint with its authenticated pin. A stopped
reader uses the seal of the exact stopped invocation. Existing claims retain
their original writer and request IDs.

## Cold recovery of a previously running owner

An admitted same-package reboot recovery uses a separate continuation
schema and a digest link to its immutable cold source. The source binds
the previous host and writer identities, the new boot, the exact stopped
journal cuts, and the previous completed arm. The caller verifies and
retains that source, including for later lifecycle and continuity reads.

The controller checkpoints the exact successor request before starting
the host. After that checkpoint it inspects only the saved successor
request on the recorded boot. Verify the replacement supervisor and
keep the existing per-writer issue and Ready checks. Release a journal
lock only at its authorized worker issue. The current custody reader
returns the replacement only after every required writer is proved.

A continuation can link across Archive and cold sources. The reader
follows the exact links under the caller's context. It opens each
linked record once per walk and rejects a repeated link. The stored initial
input, peer startup proofs and prior writer intervals stay available.

## Same-boot fresh-context recovery

The schema-7 recovery arm binds an independent private stopped handoff and
its canonical source to one same-boot host replacement. It preserves the
original lead and ordered eight Startup member IDs, settings, initial input
and role proofs. It requires the exact separately qualified source and target
packages. The installed controller stages one host request with the additive
helper and retains the original helper for passive reconciliation. Use the
existing issue checkpoints and keep each stopped pin through its own worker
issue.

Recovery Ready attests custody of the held replacements. The caller retains
administrative exclusion until the same-authority Room is verified running,
every protected read and preserved object is verified, and the original
release is proved on every fresh owner with the lead last. A lost issue is
resolved by observing the original request and owner. Legacy continuity
readers hold at the recovery arm. The negotiated interval reader uses the
new boundary and its exact original role proof to open the protected suffix.

## Selected Update continuation

An update preserves the original launch binding and records an immutable
snapshot of the stopped source. Only the continuation linked to that snapshot
can select a different writer. Keep the original source and both qualified
reader intervals for later Cold, Archive and inventory reads. The continuation
limit is 128 KiB for a supported linked Full team with a fixed primary and
64 KiB otherwise.

The verified chain retains the completed ordinary Update link and its exact
source and target apps after a same-app Cold or Revive. A later arm has its own
operation and omits the immediate Update marker. Lifecycle routing checks the
current writer's installed app, host request and request root. Team verification
keeps the original roster package and verifies the current Ready owner against
the adopted writer. A chain that mixes ordinary Update and assisted recovery
is held.
