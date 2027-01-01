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
reverse projection contains committed terminal items.

## Protected pages after Revive

The lifecycle caller authenticates the original creation, current writer and
ordered predecessor seals on the same files before admitting a read. Pass
the predecessor seals to `NewProtectedContinuity` for live and stopped
pages. The final stopped seal stays in the stopped admission. Only the
immediate predecessor's watermark is sent as `sealed`. The helper must echo
it on every page and progress reply and verify it against the journal.

Each pair or turn must fit the interval of its actual issuer. The incoming
cut is exclusive and the outgoing cut is inclusive. Equal cuts leave the
intervening writer with no rows. The issuer check includes the full group
through close and receipt, including empty and interrupted groups. New and
Plan continue to identify their original Submit. A Fork uses its proved
sequence-2 seed with no Submit fields. The inherited pair has no producing
writer. A Fork with predecessor seals carries both `fork` and `sealed` and
uses the 896-byte request limit. Requests for the individual modes retain
their smaller limits.

The ordered sealed prefix and the exact Fork origin participate in helper and
cursor identity. Each admitted read copies and hashes its predecessor seals
once. Each group uses a binary search over those seals. The exchange performs
no archive lookups per group, and retains the same page, process and deadline
limits.

Protected paged pairs, coding turns and public display carry an optional
validated RFC3339 timestamp from the row's verified native event. Older
readers and rows without a verified time omit the field. Reader executable
identity remains part of the cursor key. Reopen History after changing the
selected reader.

For a fixed gateway Full New lead, the portal can bind the display reader to
the original managed startup record. The original owner must still hold the
named journal and writer lock. Before selecting the display reader, the
portal verifies the startup cut using the original writer's passive chain
helper. The selected display reader receives the saved revision digest in
its existing setup. Each page rechecks the startup witness and current named
sources on the same operator grant through publication. The older explicit
owner-specific display witness remains a separate source. Display rows carry
no lifecycle, delivery, or protected close evidence.

After an approved Full team update, the current worker holds the same
files and lock. Its named startup record must match the admitted resume
cut and credential revision. The portal verifies this boundary on the
live journal before selecting display. The original lead Submit or member
Startup still identifies the first event. A settled input belongs to the
worker that accepted it within its own interval. The portal never asks a
successor to settle its predecessor's pending input. The same checks apply
to the Room's passive display. Strict history still requires the original
turn receipts.

A native Room page can span only tool events. For a joined team room,
the portal reads up to eight consecutive native pages on the same
connection and journal boundary, stopping when it finds rows. If the
worker declines a later page, the portal keeps the last verified cursor.
The reader checks the route and cursor at every step. Publication still
requires a valid owner and journal prefix.

On an updated gateway team, stepped Room reads use the passive reader
even when the current connection has a native page. That page may
contain only the new joins. A terminal reply with `journalOrder: true`
orders messages from the same endpoint by journal position across
transport streams. Stream and sequence still identify each message.
An explicit gap still interrupts paging. A change of operator route
discards the window. Only the current joined route can send.

While an IRC input awaits admission, a response can record the journal
position immediately before the first pending channel message. The display
reader recognizes this boundary even if it falls on a tool event. The
message remains pending until its own admission.

The patched gateway display reader follows committed model and effort changes
between turns. Each scan starts with the launch configuration, checks the
recorded previous selection and verifies the new pair against that provider's
launch settings. Subsequent responses and compactions must match the selected
model and its continuation scope. A provider change needs separate reader
support. Earlier readers can refuse pages after the first selection change.

When a serving package admits a fresh primary and an earlier primary, each
owner keeps its exact grant and reader qualification. Eligible owners of
either role can display timer wakes through the qualified reader. A proved
future timer can defer Direct on the earlier primary at its admitted idle
cut. The fresh primary arbitrates Direct and future timers in its native
writer under the ordinary input admission checks.

An issued file or composer delivery can fall outside public display
coverage. A successful strict Newest read can then select strict History
for the grant. The `strict-v1` projection header tells a mounted browser to
replace its pages and cursor together. An Older request stays within its
original cursor namespace. Evidence and authority errors hold the read.

The matched paired reader supports `activity:1` on Newest. The portal
publishes its current-turn message and local tool-call counts through the
existing Activity read when the selected owner, turn and committed cut still
match. An absent sample leaves counts unavailable. The legacy reader keeps
its original request shape. Earlier pages do not request Activity.

All and Activity use the same local tool rows with stable event IDs. A
matched reader can add a verified built-in operation and its actual recorded
disposition to open, sealed, and Older rows. The approved detail fields include requested operation facts and outcome.
Argument and result text stay private. Older readers and events without optional display evidence retain
the fixed markers. Open strict tool rows stay outside the sealed transcript’s
paging and proof state. Counts cover the sampled turn independently of the
visible row limit. Hosted search and private IRC stay outside this display.

For a selected Full member on the qualified fresh writer, strict Newest can
also show the masked input for a committed plain Send while its turn is
open. The portal binds one passive native observation and the original
delivery receipt to the same member, journal cut and active turn. This
optional user row stays outside the paging cursor. The sealed turn supplies
the same row ID, and the browser clears the open caption when the proof or
selection changes.

## Managed recovery interval protocol

The private protected History exchange can validate an explicit recovery
interval. A request identifies the original lead input or Startup anchor, the
successor instance, the pinned directory and journal, and the exact settled
physical head. Its `interval` carries version 1, the recovery operation,
predecessor instance, authorized configuration digest, and the boundary batch
watermark. Newest uses `before: 0`. Older uses a proved exclusive group start
above the boundary at the same head.

The Go exchange accepts only rowless advancing progress or a terminal
`protected_interval_page` with the exact request echo, head and `gap: true`.
Every displayed group needs an adjacent v4 receipt for the successor. A
verified empty page still carries the gap. A missing gap, an unsupported
helper or a coverage hold yields no rows. Original prefix reads require their
separate admission. The interval exchange uses the existing 512 KiB reply
limit and one native request per step, with a larger request envelope only
for the additional boundary fields.

The protected lead and Ready Startup Messages callers select this exchange
after a checked recovery projection proves cohort release and the current
seat. The relay verifies the reader, masks, delivery and file census, exact
cut and current read authority through progress and page publication. It
binds Older and progress to that same scope.

The client sends `X-Workspace-History-Accept: interval-v1`. Every successful
page carries `X-Workspace-History-Projection: interval-v1`, including an
empty page. The client uses that value to show the prior gap. The transcript
and continuation formats are unchanged. A held or uncertain recovery cannot
fall back to the ordinary History reader. The private held-state check
returns a verdict only and supplies no public read authority.

## Qualified read steps

The serving package binds `historyReader.readSteps` and
`historyReader.sessionTiming` independently to the qualified retained
reader's installed path and measured executable. Each defaults to off.
An old document continues to request one-shot reads.

An opted-in protected read can advance without producing a page. A qualified
public display sends `read_steps:1` in setup and requires the same readiness
echo. Strict reads retain their existing progress frame and request shape.
A step must match the session and complete frozen request and carry an empty
row array. Progress normally advances the verified staged or checked
sequence. Only a qualified stepped Room helper may report `room_checked`,
the unsigned 64-bit sequence of the last verified record in an earlier
prefix. In that case, `staged` equals the frozen watermark sequence,
`checked` is the parked candidate's sequence, and
`0 < room_checked < checked`.
If `staged` and `checked` are unchanged, `room_checked` must strictly increase
from zero or its prior value. At the same `checked`, a reported `room_checked`
cannot regress or disappear. An advance in `checked` can reset or omit the
counter. The HTTP progress response still carries only the continuation. Only
a terminal page uses the normal transcript and Older cursor contracts.

A live public Newest or Older request can run up to 16 native exchanges in the
same lane within twelve seconds or the earlier caller deadline. This
saves repeated HTTP admission on large journals. The
portal validates progress against the previous frame and rechecks the
pin before each extra exchange. It yields the usual continuation when
fewer than six seconds remain in the helper or caller budget.

Before the first chat page selects a reader, chat and room reads on the
same grant can share one successful startup verification. The reader,
startup witness and pinned journal snapshot must match exactly. A new
snapshot replaces the entry. Cancelled or failed attempts can be retried.
Each read still checks access, the named witness, inputs and its journal
cut. The startup proof alone cannot publish a page or authorize a send.

On a cold stepped display read, the passive reader prepares independent
records as the scan copies them. The reducer waits for each record in
order while later records decode. The reader joins all work before buffer
reuse, including on early stop or cancellation. Each batch still uses at
most 64 records, 256 KiB of input and four threads. The pipelined reader
uses mimalloc for allocations shared across these threads.
It can reuse up to eight canonical JSON values of at most
64 KiB each during a single response projection per thread. Referenced
output, source resolution and failed speculative decodes take the ordinary
ordered path. The reader still checks the entire journal and index. It
charges expanded bytes, applies masks and advances the cursor in order.
There are no background reads between requests.

The incremental display reader can reuse a stepped, timed lead page
during a turn. It keeps one reducer in the warm child. Every read
still verifies the journal and index. An unchanged request can reuse
the masked page. After an append the reader can resume at the previous
batch if the sequence, offset and digest match under the same source
and timer settings. The accumulated input digest must match the new
request. The helper renders previews and tool details on a copy so later
records can replace partial output.

For Older the same reducer can reconstruct the window at an exclusive
cursor from the current groups and up to 1,000 evicted groups, limited
to 2 MiB of row charges plus bounded tool details. It keeps the last 16
published lead boundaries and final row IDs in memory. Newly appended
events still advance the reducer and its masks before publication.
A missing boundary, an expired cursor in that window, a difference in
timed and untimed byte limits that could affect eviction, a windowed input
setup or an unverified prefix requires the normal replay. The retained
rows never establish delivery or grant access.
The portal can use this reader with the previous active reader's
detached target. The original target still owns update verification.

Each active read keeps one single-use continuation in its existing helper
slot. The grant, child, route, request and cut must match when the lane
atomically consumes it. A competing request cannot replace a pending scan.
Keep the fresh caller pin through each step and publication, then release it
before returning. Idle expiry uses the existing helper exchange budget.
Eviction, authority changes and interrupted exchanges retire the child.
A resumed cut can survive certified append under the route's pin rules.
The reader performs no work between steps. One-shot callers retain their
existing response contract.

An oversized qualified setup commits the ordered input inventories by count
and digest. The native reader requests each next window within the same
exchange. The portal sends complete entries within the 32 KiB setup frame
limit and binds every demand to the exact request and session. A new step
re-proves its frozen inventories. Setup traffic cannot advance the read.
The native input join checks the complete commitments before returning a
page. Legacy setup and its per-entry limits remain in use.

## Private live preview fixture

`ForwardFixture` opens a separate forward lane for an authorized live fixture.
Pass the fixed conversation and current owner identity, the protection revision
and the entire fixture literal set. An explicit empty slice represents a known
empty fixture. Keep that admission through publication and close the forward
source when observation is lost. No production observer or redaction source
uses this API.

`ReadPreview` supplies the exact committed watermark. The child acknowledges
`forward_ready` and returns the complete provisional assistant set, including
any clipping indication, and a durable reverse-history sequence. Every valid
reply replaces the previous provisional set. Certified gap and limit replies
clear it and rebaseline the marker. Unproved bounds, mismatched replies and
source loss retire the lane. A fresh admission can bootstrap another helper.
The durable sequence cannot regress, and equal bounds must return the same
status, sequence and rows. The transport retains only their fingerprint.

Each forward read costs one bounded exchange. Cold setup adds one child and one
handshake. The forward and reverse lanes share the eight-child budget and
keep the existing per-child queue and deadline. At capacity, forward reads
can reclaim only idle forward lanes. Ordinary history can reclaim idle
forward lanes first. An authority change retires both mismatched lanes.
With unchanged authority, closing a forward source leaves reverse cursors
available.

Run the package checks in the project Nix shell. Set
`SNAJPAGENT_FORWARD_FIXTURE_BINARY` and `SNAJPAGENT_FORWARD_FIXTURE_SEEDER`
to the already-built VM-enabled native executable and its matching
`tests/test_store` to include the live forward native fixture. The seeder
writes only a disposable synthetic journal. The native helper verifies and
redacts that journal without starting a provider.

## Private preview producer fixture

Create one PreviewRegistry per fixture runtime. It shares a passive observer
and one forward lane per exact conversation, owner, executable, dotdir and
protection revision. The feed factory retains admission for its observation
and opens fresh readers for each producer generation. It supplies read
admission for each forward and newest exchange. The registry publishes only
validated results from the current group, discarding any late completion
after revocation. No production source or browser endpoint uses this seam.

The producer schedules only the latest pending committed bound and ignores
repeats. A fragment update reuses the already-certified durable newest page
and its original bound. A changed durable marker refreshes newest once before
publishing the matching authoritative preview set. Older belongs to the
separate reverse reader and its original cursor. The producer never accepts an
Older request.

Listeners receive coalesced invalidations without result data. WithNewest
obtains fresh listener admission and holds it through a bounded publication
callback. The copy has an opaque generation and a positive revision unique
within that generation. An empty preview set retracts earlier previews.
Cancellation, revocation or source loss invalidates the listener, and the
last listener closes its source. Closing groups count toward the runtime
limit until their observer, reads and publications have exited. A new
same-scope group opens an independent feed only after the previous group
has retired. The fixture checks one and sixteen listeners with identical
observer and read counts.
