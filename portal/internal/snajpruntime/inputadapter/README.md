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

Keep this adapter private until host admission and the durable delivery
witness are wired. The native owner must also prove ordinary composer input
cannot apply a prior terminal queue edit and that queue intent is handled at
idle. Queue management, independent native `send` and exact-turn Stop use
separate operation contracts.
