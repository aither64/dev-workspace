# Session preparation requests

New-session callers can submit a canonical random version-4 UUID in
`clientRequestId` with `POST /sessions`. Codex and Pi callers may omit the
short `name` on this path.
The server saves the accepted request before asynchronous naming and ordinary
session initialization. Codex requests with an explicit name and no ID retain
their existing behavior. Forks, plan sessions and CLI name syntax are unchanged.

## Codex Daybreak selection

`daybreak=true` applies to the lead and the selected starting team. Omit the
field to use ordinary Codex settings. For a fresh request, the portal checks
each worker's model and effort against the selected provider before it claims
uploads or reserves a name. A POST response with status 409, code
`preparation_daybreak_rejected` and the matching request ID lets the browser
reopen the draft. The user can change the selection and submit the same name
and files. An uncertain submission still requires exact-body recovery.

A draft with Daybreak enabled uses schema 7 and can also save an explicit
automatic-goals choice. The preparation, receipt and CLI
journal retain the flag, including after the session becomes ready. The host
requires `codexDaybreakCreationPolicy: 1` in the candidate package while
these records exist.

## Pi requests

Codex is the default backend. An omitted or empty backend, or explicit
`backend=codex`, keeps the existing Codex input representation and digests.
Pi requires `backend=pi`, a request ID, an explicitly selected installed starting
team, text or ordered file attachments, and explicit supported model and thinking
values. The selected preset must pass the complete trusted team validation. Pi
reuses the ordinary upload store and file reference prompt, including picker,
drop and paste at creation and in later inputs. Nonempty Codex provider selections
still refuse. The legacy name-only POST route remains a Codex route.

A custom name is optional. The naming-only Codex service receives the raw
prompt before slug reservation; attachment names, paths and contents are
excluded. If naming fails, the request keeps its files and settings for retry
or manual name selection. Requests containing files without text offer manual
name selection. Naming does not send a task turn to Pi.

The form offers Pi only when the workspace composition and selected immutable
package support Pi creation, workflows, role instructions and preparations.
The package fixes the provider and account. Model and thinking choices affect
only the primary target; the full fallback order, categories and budget stay
unchanged. Catalog labels and form tokens do not verify account entitlement or
successful provider access.

Retained version-2 Pi preparations use schema 2 and input version 2. Their
snapshot retains the exact raw provider catalog digest, complete package default
selection, resolved Solo preset and literal lead instructions. The opaque
`piProviderDigest` binds the
catalog digest and complete default selection. The server rejects a fresh
request whose token no longer matches. After acceptance, changed provider
settings hold the original request; recovery never substitutes current defaults
or instructions. Handoff uses the original receipt and real reserved identities
with the schema-4 Pi creation protocol. Status includes `backend: "pi"`; legacy
Codex status may omit it. Completed historical proofs keep their existing read
path.

**Retry creation** can resume an original Pi launch that stopped before the host
recorded a start intent. It keeps the request, receipt, runtime generation,
conversation identities and first input ID. After the original creation owner
checks the saved state, only a strictly validated helper `unknown_request` for
that exact instance and request permits one start attempt with the same identity.
A fresh failure is not retried automatically. Recorded or uncertain Pi creation
or send intent never permits another Create or Send; recovery uses the original
result and proof. A compatible controller-only package update may admit the
unchanged original launch package. Changed catalogs, instructions, worker,
models, provider or capability files keep recovery held.

New Pi preparations and their inputs use version 3; browser drafts use schema
5. These versions support automatic naming and file attachments. New requests
freeze the complete selected Pi preset and its provenance-bound team digest;
accepted requests never resolve a newer preset during recovery. Existing
version-2 preparations retain their original input interpretation, digests,
mappings and retries. Attempted Pi drafts with schema 4 retain their exact
serialized body and request ID.
Saved schema-2 and schema-3 browser drafts keep their Codex meaning. Backend
switches before submission preserve the draft's file ownership. A lost response or
unavailable Pi composition preserves the original Pi request for status lookup
and identical-body recovery; it never becomes a Codex request.

Package compatibility checks inspect both preparation directories, including
compact terminal mappings and requests without a session root. Target packages
need the complete Pi creation, workflow and role bundle. Metadata
`piPreparationSchema: 3` reads versions 2 and 3; new writes require version 3.
The preflight reports each retained version when version 3 exists, and refuses
a target whose support is lower than the maximum retained requirement. Compact
mappings keep that requirement after their snapshots or root receipts retire.
The previous Pi reader supports version-2 state only. New version-3 state
prevents rollback to that reader. For the first switch from the older
exact-version gate, use the candidate package's
`workspace-host switch --from-candidate` entry point.

Reader compatibility does not authorize native launch recovery. An old stopped
pre-native request stays held when its frozen launch package differs in any of
the five required compatibility files from the selected package, including a
changed worker or preparation contract. It keeps its original IDs and input;
retry cannot substitute another launch package. Ready-session worker succession is a
separate operation. Keep the records and use a compatible package and browser.
Clearing fields, stripping mappings or converting them to Codex is not recovery.
Existing forward-only package recovery rules remain unchanged.

## Admission and replay

To offer snajpagent for text requests, configure the workspace gateway and
[enable the gateway declaration](snajpagent-runtime-host.md#changing-the-gateway-declaration).
Turning off this option blocks new requests. With the compatible reader and
original worker still available, the portal can show protected history and
check whether the worker accepted the first input.

The frozen input contains the original UTF-8 prompt, ordered attachment IDs,
upload scope, date, normalized custom name, submitted team/model values and
their presence, provider selection, and an exact resolved team preset. Presets include member and
lead settings and instructions. For managed selections, admission validates
local structure and policy; the initialization worker checks live model/effort
availability. It never replaces unavailable captured settings with defaults.
Fork creation also passes its frozen model and effort to the remote terminal
client. A fork has no initial destination message to restore these settings,
so its terminal resume must preserve them rather than use host defaults.
An interrupted fork keeps its journal until recovery confirms the effective
settings on its idle root. Active work, an unexpected terminal process or a
settings-update failure leaves that journal available for retry.

A versioned input digest binds the request ID. When the portal can confirm a
saved request, it returns the original operation for the same ID and input
without consulting the current catalog or upload state.
Changing prompt whitespace, attachment order, scope, date or settings
returns a conflict. Different IDs are separate requests even with equal prompt
text.
Repeating POST does not retry a failed operation.

JSON acceptance is HTTP 202 with `requestId`, `receiptId`, `attempt`, `url`,
state, phase, timestamps and `preparationAttempt`. Form callers receive a 303 to
`/creations/<request-id>/`. For Codex and Pi, the confirmation includes the
raw prompt as `initialRequest`, before any attachment expansion. The
preparation page renders it before browser scripts load.

For snajpagent, the confirmation and progress page omit the request text.
Keep the receipt ID from the confirmation and send it in
`X-Workspace-Preparation-Receipt` when reading progress. If the portal may
have sent the first input, Retry checks the original worker for its receipt.
If the result is still unknown, the request stays paused. If the portal has
already verified the input and only the tracking update is missing, Retry
finishes that update. It never sends the input again.

`GET /api/session-creations/<request-id>` returns current progress. For Codex
and Pi, it includes the final slug and a server-generated `canonicalUrl`
after the portal installs the exact receipt. For snajpagent, both fields
appear only when the original session is ready to open.
`POST /api/session-creations/<request-id>/retry` requires the current
`receiptId` and `attempt`; stale offers conflict. Before handoff, a Codex or
Pi retry starts a new preparation attempt or resumes one that was published
but never launched. Retrying a ready Codex or Pi session returns 202 without
restarting work.
Deleted, cancelled or conflicting destinations return 409. After handoff the
ordinary creation receipt owns attempts and progress. `preparationAttempt`
retains the preparation generation through initialization and terminal compaction.
During unfinished work, `attempt` identifies the current retry owner: preparation
before handoff, initialization afterward. Name-selection
confirmation uses `preparationAttempt`; initialization retry uses `attempt`.
These endpoints require canonical unescaped UUID paths;
mutations retain the portal's exact-origin and package-generation checks.

An unconfirmed preparation or upload-claim write returns HTTP 503 with the
exact `requestId` and `code: "preparation_persistence_unconfirmed"`. The saved
identity remains reserved. Repeating the identical submission confirms the
published write and repairs its pending admission; retry uses the current
receipt and attempt. Other HTTP failures do not establish this recovery state.

For snajpagent, the same 503 can mean another operation still holds the
session locks. It can also mean the workspace stopped accepting new requests
before the portal saved anything. Keep the original request ID and contents.
If confirmation is still pending, repeat the identical submission once the
workspace is available. The error alone does not confirm a reservation.

## Browser drafts and progress

New session puts the initial request first, with team selection available below
it. Options contains the custom short name and advanced lead settings. The name
is optional. Leave it blank to generate a dated session name from your request.
Custom names retain their case, underscores, syntax and 48-character limit.
Codex and Pi requests may contain files without text; these offer manual name selection.
The CLI preview requires a custom name; CLI, fork and plan session naming are
unchanged.

Wait for uploads to finish before switching backends. If your workspace
supports attachments with snajpagent, you can start with a message, files, or
both. Otherwise, remove any attachments before switching and enter a text
request.

Select snajpagent under Backend and choose a starting team. Leave the name
blank to generate a dated name from your request. To choose a name yourself,
open Options and enter a custom short name. If you attach files without a
request, enter a custom short name. If automatic naming fails, try again or
enter a name yourself.

The tab keeps a draft with the selected provider and starting team. If that
provider becomes unavailable before submission, copy the text to start a
separate request or reload the tab when the provider is available again. To
recover a submitted request, keep the original tab and use Recover saved request.

If Pi provider settings have changed, check the selected provider, team, model,
and Thinking, then choose **Use current provider settings** in the draft. The
form keeps the request ID and attachments. A submitted request becomes editable
only when the portal confirms it rejected that exact selection before acceptance.

For a managed team, leaving both lead settings empty uses the installed team
defaults captured by admission. Model discovery is needed to offer new explicit
overrides, but its failure does not prevent admission with team defaults or
recovery with already saved exact overrides. Initialization checks captured
settings against live availability without choosing another model or effort.

The browser verifies a random version-4 request ID in the tab's sessionStorage
before sending. Codex uses schema-3 tab drafts; new Pi drafts use schema 5.
Both retain text, date, settings, upload scope and the exact serialized
submission body, including field presence and ordered attachment IDs. Codex
drafts also retain provider selection. Schema-2 Codex drafts remain readable
without changing their request ID or submitted body. Older portals reject
unsupported draft schemas before sending. Preserve tab storage and use a
compatible portal to recover them. See
[provider selection](codex-providers.md) for inherited and explicit choices.
The first attempt saves that body before POST. A lost
response, HTTP failure without a confirmed pre-acceptance rejection, or reload
keeps the inputs and uploads locked. Recover
saved request checks status first; a missing operation permits only identical
resubmission of the saved body. A 503 with the exact saved `requestId` and
`code: "preparation_persistence_unconfirmed"` also permits identical recovery
POST after the status lookup. Other 503 responses do not. Neither path permits
editing or recycling that ID.

After an attempted submission fails, **Start a separate request** opens the
current form in a new tab without an opener. The original request may still
finish; this action does not cancel or replace it. The original tab retains its
exact request, settings and file selection for recovery. The copy icon beside
the saved text copies its raw prompt. The new tab uses current settings, a new
request ID and a fresh file scope. Copying text, reattaching files and submitting
are deliberate steps; nothing transfers or submits automatically. A restored attempted draft
retains its original recovery behavior, even in the new tab.

Each new Codex or Pi draft owns a separate upload scope and stores its selection in the
same tab. Fresh tabs do not reuse the older shared localStorage scope pointer.
Older unsubmitted text/settings drafts receive a new request ID; older shared
upload pointers/selections are left untouched without assigning their ownership
to the new draft. When an older draft has cached file-selection evidence, the
form asks you to attach those files again. Unsubmitted server files still follow
their normal expiry rules. Reattach the originals to select them for that request.
Attempted drafts cannot be migrated to a different request or reconstructed from
current catalog choices.

Acceptance and storage cleanup are separate checks. Only a response identifying
this request, exact receipt, attempt and preparation URL can clear its draft and
scope/selection pointers. Removal is verified by readback. Storage failure
keeps the recoverable identity visible; keep the tab open and restore browser
storage before retrying. No failure deletes files or sends a legacy name-only
request. An unreadable attempted draft is retained for diagnosis.

For Codex and Pi, the preparation page renders the accepted raw prompt as
escaped text before scripts load. The page polls once per second and measures
elapsed time from original acceptance across retries. Codex and Pi show naming,
reservation and initialization progress.
Retry sends the current exact receipt ID and attempt. Navigation requires a
ready status with the original request/receipt identity and an exact dated
same-origin session path. Gone, replaced, conflicting and cancelled operations
stay on their preparation page. The legacy slug-based initialization page
continues to serve forks, plan sessions and explicit-name callers.

Polling preserves the text node when an error is unchanged, so text selection
survives status refreshes. **Copy error** copies the complete displayed message.

Retry resumes the saved request with its original provider and team settings.
The Ruby initializer validates that provider against the accepted receipt before
publishing its creation journal; omitted providers continue to inherit the
workspace default. Direct-team plan requests retain their destination-settings
flag as an optional boolean.

The shared Ruby producer and Go consumer accept the optional `provider` field
in schema-1, schema-2 and schema-3 creation journals, in both creating and ready
states. Its value follows the provider ID syntax without requiring the current
catalog to contain that provider. Unknown fields, duplicates and invalid values
remain errors. A package whose Go reader predates this field cannot read an
explicit-provider journal, even when the Ruby initializer supports the option.
Recovery must retain a corrected compatible reader. The Ruby-to-Go contract
test covers this boundary; the packaged `session-creation` check covers the
complete creation workflow described in the README.

## Naming and reservation

The portal owns one naming-only Codex App Server for its service lifetime.
The text-only adapter uses that private socket; ordinary conversations keep
their existing App Server and dynamic catalog. An injected adapter remains
available for tests. When automatic recovery fails or the naming utility is
unavailable, preparation stops before selecting a base or reserving a session.
The accepted request, files, provider and execution settings remain saved for
retry or manual name selection. No generic or heuristic name is substituted.
The adapter receives at most 8192 raw UTF-8 bytes and
returns one JSON object containing only `name`. A generated name must contain
two to six lowercase ASCII alphanumeric words separated by hyphens and fit
within 48 bytes. One 30-second deadline starts before queue admission and covers
queue time, native retries, fresh utility calls, backoff and cleanup. No more
than two naming operations run concurrently per workspace; each holds its slot
through retries and cleanup. Attachment names, paths and contents are excluded.

The adapter calls codex-web's public `RunPromptedEphemeralTurn` on the package's
exact Codex 0.177.3 with `gpt-6-luna`/`high`, fixed instructions and a bounded name
schema. The instructions treat the supplied request as data and tell the model
not to use tools, read files, run commands, browse, delegate or ask questions,
and to return only the name JSON. These are model instructions; native tools
can remain available. Each call uses an empty private mode-0700 cwd outside
the workspace and a separate mode-0600 instruction override file containing
exactly codex-web's
`EphemeralInstructionFileContent`. The adapter writes that provider-owned constant
once to its unique `instructions.txt` file and keeps it unchanged through helper
teardown. Both file overrides use that path: the pinned server requires readable,
nonempty contents even when explicit naming instructions take precedence. The
fixed text also supplies the compact-file prompt; it does not disable compaction.
The call supplies no attachments or team policy.
The worker retains ownership of the whole deadline and concurrency limit.
Scratch state is removed after the call; durable session state is untouched.

An owned native `willRetry` warning keeps the same call running within its
original deadline. A terminal transient error permits at most one fresh utility
call, and only when codex-web's `CanRetryEphemeralTurn` confirms both settled
execution and successful cleanup. A generic server-error category is insufficient.
The fresh call waits 200 ms with cancellation support and requires at least one
second for inference plus 250 ms for cleanup afterward. The deadline and
cancellation are checked again after backoff. Invalid output, permanent or
unknown errors, uncertain ownership and failed cleanup stop automatic recovery.
The provider is resolved once per naming operation and stays fixed across both
calls, even if the workspace default changes. Model, effort, instructions,
schema and bounded input also stay fixed; each call uses fresh private scratch
state. An explicit **Retry naming** starts a new preparation attempt using the
saved request rather than automatically repeating the whole preparation.

The child uses the package's pinned native Codex executable and naming-only Luna
model catalog at `share/workspace-portal/codex-models.json`. The catalog retains
the selected upstream 0.177.3 Luna metadata with its tool mode set to `direct`,
its experimental tool list emptied and Responses Lite disabled. The selected
`ephemeral_luna_models_0177.json` is 62,432 bytes, SHA-256
`6ee3502083c2d11d597e370823db0ea850a77c56b621d9ea07fff7e87214814a`.
Earlier strict and prompted resources remain unchanged for retained callers.
The digest verifies metadata; the consumer verifies its executable separately.
It does not establish the absence of native tools. Normal conversations keep
their own catalog. A startup
`model_catalog_json` CLI override selects the native static catalog manager;
ordinary catalog refresh cannot replace it. The helper validates the immutable
file and requires `config/read` to identify its exact path with `sessionFlags`
origin before creating a thread. A model name or a path written to user config
after startup cannot establish that profile. See the provider's
[ephemeral utility contract](https://github.com/aither64/codex-web/blob/master/docs/reference.md#ephemeral-utility-turns)
for the file digest, supported pair and preflight rules.

The portal starts this child once, with its existing host-selected Codex home
and account/provider environment, strict config loading and native remote
control disabled for the child. It copies no credentials and does not change
ordinary remote enrollment. Before any bundled execution, including its version
probe, the host must report the ordinary App Server as exactly 0.177.3. A missing
or different version leaves naming unavailable. The child's probe must also
report exactly 0.177.3. Startup runs in an empty private cwd; global user policy
remains trusted. The child imports the registered workspace's provider
definitions through the same `workspace-host provider native-args` projection
used by ordinary native launches. This includes providers defined only in the
host catalog, with their existing token-file authentication. The fixed model
catalog override is applied after those arguments. A failed export stops naming
startup without falling back to global provider configuration.

Startup runs asynchronously. The native version probe and provider export share
one 32-second deadline, set when initialization begins. Provider export also has
a 30-second limit, clipped to the remaining startup time. Time spent probing the
version reduces the time available for export. Both steps must succeed before
the shared deadline; otherwise naming remains unavailable and the App Server is
not launched. Closing the naming runtime cancels whichever prerequisite is running.

HTTP service and ordinary conversations do not wait for these steps. A naming
request still has its own 30-second deadline starting before queue admission and
may fail or pause while startup is incomplete. Successful startup does not resume
a failed request automatically; use **Retry naming** or select a manual name.

A failed or exited child is not respawned or replaced
by the ordinary socket. Restart the portal through the existing service/package
procedure to create another lifetime.

Each naming call uses the provider saved with the accepted request. If the request
inherits the workspace default, the portal resolves that default when the call
starts. It validates the provider against the current catalog and passes its ID
to the ephemeral thread; the native process's global default cannot override it.
The helper checks the server's provider response before sending the naming prompt.
Invalid routing or an unavailable selected provider stops naming without trying
another provider. A portal without a configured provider catalog retains the
native default when the request has no explicit selection.

On shutdown, the portal stops admissions and cancels/waits its workers while
the child remains available for helper cleanup. It then terminates and joins
only the owned process group before returning. A two-second graceful stop is
followed by group kill if needed. Repeated cleanup is safe, including early
child exit and constructor/listener/HTTP failure. The managed service's cgroup
is the final boundary after forced parent exit; a manual uncontained launcher
does not provide that boundary. Temporary child socket/cwd state is removed
after the owned process has been joined.

The helper uses a read-only sandbox, never approval, empty execution environments,
empty runtime roots and dynamic-tool lists, instruction overrides, and per-call
MCP inventory restrictions. These settings provide defense in depth. The prompted
contract makes no guarantee about advertised tools, native tool registration,
tool attempts or their effects. CodeModeOnly utility models remain unsupported
because the pinned protocol cannot terminate their
yielded cells after a completed turn. The strict `RunEphemeralTurn` API retains
its separate supported 0.163 contract; naming uses the prompted API.
The private sink rejects interactive requests immediately. Actual server
requests with IDs receive `-32601`; async question/delivery notifications fail
without a fabricated response or UI admission. Global user instructions remain
trusted serving-instance policy.
When a turn/start reply is lost, a matching early notification may identify the
owned turn solely for interruption within the original deadline. It cannot
authorize success; missing or conflicting identity is not adopted. Unsubscribe
alone does not stop a running turn.
Operators must pause/stop naming through existing service/package procedures
before MCP reconfiguration, then let fresh calls capture all new literal server
names. Validate actual tool schemas, dispatch behavior, both question paths and
teardown against the exact candidate binary before live enablement. Record tool
availability honestly. A real positive naming canary with the packaged
instructions and model is optional and needs separate authorization. Synthetic
tests cover the supplied guidance and ownership; they do not establish
real-provider adherence, naming latency or absence of native tools.

Native ephemeral mode omits resumable conversations but its diagnostic SQLite
logger can retain plaintext copies of the naming input and thread/turn identities
in `logs_2.sqlite` under the configured diagnostic log directory. The portal
keeps that local logger enabled. The naming input is limited to the
first 8192 raw UTF-8 bytes and excludes attachment names, paths and contents.
Retained Codex 0.165.0 packages prune current and legacy log databases on startup
and every thirty minutes. They start with a ten-day age limit and shorten retention
to approach a 64 MiB occupied-page budget, retaining at least the newest second.
SQLite can retain freed pages for reuse; this is not a guaranteed erasure
deadline. Verify the selected release's diagnostic schema and retention behavior
with its exact native fixture; results from a 0.165 fixture apply only to that
runtime.
Accepted preparation requests and normal session history retain their existing
persistence contracts. Portal operational logs contain outcome and duration,
without prompt text or model output.
Changing authentication, provider connection configuration, managed policy or the
fixed resource requires restarting the naming child through the portal procedure.
Changing the workspace's active provider requires no naming-child restart.

Generated names describe the subject and intended work, with a preference for
two or three words. Conversational openings are omitted. For example, a request
for workspace session attention markers and browser notifications can receive
`workspace-notifications`. The date is added during reservation.

Without an adapter, or after an error, timeout or invalid output, preparation
stops without selecting a base or creating a session. **Retry naming** makes
another attempt using the saved request. **Use name and continue** accepts a
custom short name. Attachment-only prompts skip the model and offer manual name
selection before reservation. An attachment-only request with a custom name
continues normally.
Operational logs contain duration, outcome and a fixed helper error category,
without prompt text, model output or remote diagnostics.

The status response includes `canSetName` when a stopped automatic-name request
can accept a custom name. `POST /api/session-creations/<request-id>/name` takes
`receiptId`, `attempt` and `name`. It requires the current receipt and attempt,
a stopped request, and no reserved destination. The selected name uses existing
custom-name syntax and the 48-character limit. The selection advances the
attempt and resumes preparation while preserving the original submission,
identity digests, prompt, settings and accepted files. A custom-name collision
stops preparation and allows another selection before reservation. An identical
replay of the immediately preceding selection returns its result without another
attempt; different names and older offers conflict.

The preparation page saves the exact name selection in its tab before sending
it. After a lost response or reload, **Retry saved name** resends that selection.
Naming retries stay disabled until the saved selection is resolved. Browser
storage must be writable to submit a custom choice.

The selected base is saved before reservation. Automatic collisions add `-2`,
`-3` and subsequent suffixes, truncating whole words to retain the 48-byte limit.
Custom-name collisions fail. A frozen final slug never changes on retry.
Occupied candidates are skipped before requesting exclusive runtime access, so
an existing session's normal browser activity does not block automatic suffixes.
Reservation shares creation-then-session locks with the CLI and excludes
tracking, archives, worktrees, receipts, other preparations, journals and
runtime/team state. An unused candidate is checked again under those locks
before reservation. Lock contention on an unproved candidate and unreadable
occupancy stop the attempt.
An unrelated CLI start or fork cannot claim a frozen portal destination.

## Durable state and uploads

Version-1 preparation records live in private `session-preparations/` files
beside ordinary portal state. They preserve the full input, team snapshot,
digests, naming result, predetermined receipt ID, final handoff request and
deletion-history epoch while recovery can still need them. File replacement
and directory moves are atomic and synced. A successful rename followed by a
sync error reserves the exact published record. Until required directory syncs
succeed, admission and status return the request-bound persistence error above;
no receipt replacement, upload release or new side effect is allowed.
Same-process recovery confirms the published bytes before advancing.

Private in-memory dispatch bookkeeping separates a pending launch from a
dispatched worker. Identical submission repairs a pending admission launch once,
with the original receipt and attempt. A retry that published its incremented
attempt before a sync error exposes that current attempt after confirmation;
retrying it launches the pending worker without another increment. A worker
that already stopped after later I/O instead exposes stopped progress for an
explicit retry. Confirmation alone never repeats its naming call. Explicit retry
retains any published base and reservation; ordinary restart still pauses work.
Existing creation receipts, manifests, lifecycle journals and upload catalogs
retain their schemas. Earlier preparation readers can load naming failures and
manual selections; their writers retain the previous naming and collision
behavior. Use the current runtime and refreshed browser assets for naming
recovery. Previously selected bases and final slugs remain unchanged.

At most 512 unfinished requests and 10,000 total admitted replay identities are
allowed. Mapping capacity is reserved on admission. Full records are bounded
to twice the existing receipt byte limit plus 16 KiB; compact mappings are
bounded to 2 KiB. The aggregate limit reserves those maxima. Admission rejects
new IDs at capacity and retains existing identities.

Attachment acceptance validates ready files before saving an intent, then
revalidates and atomically claims the draft scope in the existing schema-1
catalog using an initial submission with
`attempt: preparation:<request-id>` and `state: pending`. Pending retention
protects accepted files even before a slug exists. Another request or legacy
submission cannot reuse the scope. Every catalog mutation checks ownership
inside its transaction. Replaying an existing pending claim confirms catalog
file and directory durability before acceptance advances. Unconfirmed catalog
or preparation writes abort collection and retain selected files and ownership
evidence. For a confirmed accepting intent, collection completes the attachment
claim before allowing expiry to run; it leaves dispatch pending for the original
POST or explicit retry. If the claim cannot be completed, collection aborts.
Empty attachment selections do not claim a draft.

After reservation the same scope receives the final slug and epoch. Ordinary
creation proof transfers it to the final thread through the existing initial
attachment binding. Retention is continuous across that transfer. Reconciliation
runs before collection; it does not discard unresolved ownership based on age.
If an older writer adds a competing submission while the draft is accepted,
new recovery fails that preparation and retains both ownership evidence and
selected files. It does not silently pick an owner or release pending retention.

## Recovery and older packages

A compatible [workspace update](workspace-updates.md#prepare-and-follow-an-update)
can preserve a failed or paused Pi creation that stopped before native Create.
The update leaves the request unexecuted. After activation, use **Retry creation**
on the original request.

A saved intent without a catalog claim is not completed acceptance. Recovery
finishes the same intent or reports unavailable files. A pending claim without
an acceptance response resumes from the frozen snapshot. Restart pauses naming;
explicit retry uses any saved base and reservation. Shutdown cancellation never
selects a name merely because the server is stopping.

Receipt installation checks the exact predetermined ID, request, resolved team
and epoch. An equal-content receipt belonging to another request is a conflict.
A crash between receipt installation and handoff recording adopts only that
exact receipt, without launching another worker.

Terminal operations compact to immutable input-digest/receipt/slug/epoch/outcome
mappings in `session-preparation-mappings/` before ordinary receipt retirement.
Retirement also waits for confirmation of an already published mapping and both
directories after its move; an earlier failed sync cannot be bypassed by replay.
The CLI scans only unfinished records. A crash after compact replacement but
before the directory move remains recoverable. Receipt eviction or later
session deletion never allows the same request ID to initialize again.

The default preparation bound is 50 ordered attachments, matching the upload
store's prompt limit and the browser's draft validation. Existing
records and drafts remain readable without a schema change. Refresh browser
assets to recover requests with more than 10 files; a new browser still respects
the file limit advertised by an older backend.

The preceding preparation reader accepts at most 10 attachments in a full
snapshot. It rejects unfinished records with 11 to 50 files even though their
schema is unchanged. Data compatibility with that reader requires finishing or
recovering those requests with a reader that supports 50 files, then confirming
that normal terminal compaction has durably moved their snapshot-free mappings
to `session-preparation-mappings/`. A ready receipt or handoff alone does not
prove compaction. Ready compaction still requires creation proof and upload
binding. Clear attempted browser drafts through normal identity-confirmed
acceptance and storage cleanup. Do not delete or hand-edit unfinished records,
discard drafts or release uploads to force compatibility. Unresolved requests
that cannot compact require retaining a compatible reader. Completed sessions
and upload catalogs keep their existing formats; the older store again limits
new submissions and some submission replays to 10 files.

These are data compatibility prerequisites. Workspace package switches remain
forward-only; recovery retains the current package or uses a newer compatible
one.

Packages predating request-ID preparation ignore the preparation files and
retain schema-1 pending uploads.
They cannot resume preparation progress, and older CLI code cannot honor the
new destination reservations. Newer recovery refuses a competing destination
created by that code. Compatible forward updates restore
the new endpoints and recovery. Workspace application switches remain
forward-only; operational recovery uses a newer package with the required
behavior and state readers.

## Focused compatibility fixture

After mandatory review, run `bash test/preparation_compatibility.sh` from the
repository's Nix environment. The runner extracts only portal source from exact
baseline `924c0ec28c41dd8b56aaf17f2212b302ca614899` into a temporary directory.
It never switches an installed package. Three nonzero Go selectors write a
current pre-slug claim, execute the baseline reader/collector and mutation APIs,
then restart current recovery against the resulting catalog.

The baseline phase verifies pending-file retention and refused deletion/append
of selected completed uploads. It also executes baseline Create/Append/Complete
for a new file and Prepare for a competing submission. The final phase requires
current recovery and retry to refuse the conflict before naming/reservation,
preserve selected bytes and retain both submission records. Fixture code alone
is not passing compatibility evidence; record its actual execution separately.

That baseline predates the preparation reader, so this fixture does not prove
the 10-to-50 attachment boundary. After review, assess that boundary with an
isolated reader from the immediately preceding source revision: an unfinished
snapshot containing more than 10 files must fail, while its normally compacted
terminal mapping must remain readable. Do not switch the installed runtime to
an older package for this test.

### Catalog changes before acceptance

When the portal rejects an exact request because its starting-team catalog is
stale, it confirms that rejection before saving a preparation receipt or claiming
files. The browser keeps the request ID, text, settings and upload selection,
then reloads the current catalog. Review and confirm the team policy before
submitting again. Saved choices remain selected; an unavailable team requires
an explicit replacement. Exact lead model and effort overrides remain usable
when live model discovery is unavailable.

A lost response, a status lookup returning 404, an ordinary conflict or an
unconfirmed save does not prove rejection. Those cases keep the frozen request
and recover its exact bytes and identity, even after the installed catalog changes.
