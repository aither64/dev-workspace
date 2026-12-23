# Native composer input

Bind the caller's current authorized backend identity and native owner to the
immutable attempt. Admission owns the one-shot dispatch claim and freezes the
native 32-character lowercase hexadecimal request ID. Keep the browser ID
separate if its format differs. The adapter uses the admitted ID and exact
text throughout. It neither owns an inbox nor reads or changes portal state.

Ordinary Send uses generation-bound SV/1 `submit`. An explicit `followUp`
uses `queue`. Explicit `steer` requires native support to bind the intent
to the active turn and is refused by this adapter. An ordinary submit can
produce a native steering event, which the shared receipt marks as steered.
A busy terminal leaves the attempted input unsent. Dispatch holds control
through the bounded native receipt wait so its own disconnect does not
discard still-pending input. Both requests omit the draft revision, so
standard native admission leaves the shared draft intact.

Use the adapter result's native event and sequence as admission evidence.
Pending and committed receipts describe admission. The shared `TurnID` and
`QueuedSubmissionID` remain empty until their corresponding identities can be
proved. Rejected and discarded receipts both map to `NotSubmitted`, retain
their exact native status and leave `Retryable` false. Unexpected events and
lost acknowledgements remain unknown. `Retry` uses the same passive lookup
as `Lookup`, with the original immutable request. Lookup can observe the
same owner after a host generation change. A different owner instance cannot
answer for the original one.

A lookup opens one SV/1 connection and makes one receipt RPC after hello.
Dispatch uses one connection and at most one reserve, bind and submission
request each after hello. The final result is pushed by the owner. There is
no background polling, process spawn or retained-history scan.

Managed startup can instead pass the same already-attested `sessionview.Client`
to `DispatchClient` or `LookupClient`. These methods neither dial nor close the
client. The caller owns its kernel peer and writer checks, observes effective
startup policy and native state on that connection, durably publishes the
one-shot issuance before dispatch, and retains final custody. The adapter
requires the frozen backend identity, native session and original owner. It
rechecks the caller's admission before control, after control, after submission
and after a terminal reply. Passive lookup checks before and after its single
receipt request and never reserves control or resubmits input.

`BindDirect` can freeze one optional `protected_direct_revision` from an idle
selectable owner. Before taking control, the guarded caller consumes exactly one
state push on its fresh attested client. `SubmitDirect` then compares the saved
revision and journal boundary with the latest state already decoded on that
same client while holding its operation lock. A withdrawn or replaced offer,
including one delivered during controller acquisition at the same journal
boundary, refuses the submission without a frame. The adapter never derives an
offer from the settings revision or retries without the guard. Omitting the
argument preserves the legacy request bytes and behavior.

Pending and terminal guarded receipts retain the exact optional revision with
the original generation, boundary and text digest. Await and passive lookup
validate that saved expectation but do not require a current offer. Recovery
sends only the existing receipt request for the original ID and owner. It needs
no control request, resubmission, state wait, polling or history read. Guarded
dispatch adds only the caller's single initial state observation to the legacy
bounded exchange.

A failed recheck before submission is `NotSubmitted`. It does not create a
retry grant. A failed recheck after submission, receipt wait or passive lookup
is `Unknown`, even when the owner supplied a matching committed receipt. The
native receipt remains private observational evidence, but the shared result
is not promoted. Retain the issuance and use a newly admitted passive lookup on
the same original owner. Never query a replacement owner or redial a pathname
inside an attempt.

Keep this adapter private until host admission and the durable delivery
witness are wired. The native owner must also prove ordinary composer input
cannot apply a prior terminal queue edit and that queue intent is handled at
idle. Queue management, independent native `send` and exact-turn Stop use
separate operation contracts.
