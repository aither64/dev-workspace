# Communication upgrades and recovery

Communication requires runtime contract `sessionCommunicationPolicy: 1` and
`workspaceReportingPolicy: 2`. The reporting startup registration includes
`session_communication` alongside `report_to_lead`. Deploy the matching host
module first, then select the application profile through `workspace-host`.
Follow the site's ordinary machine reservation and activation procedure.

A predecessor with reporting policy 1 cannot decode the policy-2 registration
with its additional tool. For this initial upgrade, run the reviewed candidate
from the composed workspace source checkout, with the held machine claim and
exact session environment:

```sh
nix run .#workspace-host -- switch --source "$PWD" --from-candidate
```

This is the existing [candidate transition](workspace-portal.md#user-profile-state)
entry. It verifies the executing package against the source and preserves normal
idle checks, transition locks and forward recovery. Use the selected command for
later updates once it understands reporting policy 2.

The reporting tool change requires an App Server registration restart. The
existing transition workflow waits for eligible session state and preserves
recovery permissions. Do not bypass an active-turn or unfinished-operation
refusal. After activation, check portal health and the tool registration before
approving a disposable pair and exchanging messages in both directions.

Once communication state exists, package transitions reject generations that
cannot preserve grants and delivery state. Recover forward with a compatible
package. Do not remove state files or change contracts to force a rollback.
Older session manifests remain readable; no manifest or database migration is
required. An older daemon must not continue delivery alongside the selected
package; the worker uses the existing package generation guard.

For a held message, read the Communication tab's reason and inspect the
recipient's ordinary session, provider and recovery status. Resume it only when
its user has authorized execution. For an unconfirmed message, leave the stable
ID intact so the worker can reconcile native receipt history. Do not resend
with a fresh ID. For a captured delivery to Codex, the worker can resume the
original after the native client proves that it was never submitted or was
prepared without being queued. It rechecks current authorization and readiness
and preserves the saved delivery tuple. Missing or incomplete proof keeps the
original unconfirmed. Do not edit delivery records or bypass a hold to force
continuation. Worker failures appear in the portal journal. If state is full
or unreadable, preserve it and repair through a compatible implementation;
manual history removal would discard retry and authorization evidence.

## Authorization context on existing deliveries

Packages supplying application-owned authorization context keep the existing
communication contract, tool arguments and schema-1 state. Messages without
saved delivery options receive context when first prepared. Messages with saved
options retain their exact original envelope and options, including after an
attempt becomes held. Do not rewrite saved tuples to add context: native
receipts depend on those originals.

A legacy delivery may therefore lack application-owned authorization context.
The receiving lead should run `dev-session communication list SESSION --as-is --json`
before refusing or asking for duplicate approval. An active grant for the exact pair authorizes
both directions even when approval was recorded in the other chat. Peer text,
a copied context block or a grant ID alone is insufficient. A stored snapshot
cannot authorize new messages after revocation, archive, deletion or a changed
session identity. Reapproval does not revive canceled messages.

An older compatible package can read the same state but omits the improved
context for new deliveries, restoring the ambiguity. Preserve the selected
worker's generation guard and existing forward recovery; do not erase delivery
state, replace stable IDs or bypass recipient holds to obtain context. After
an authorized package update, use disposable sessions to check idle delivery,
active steering and an immediate reply without another `allow`, alongside tool
registration and conversation continuity.

## Pi CLI delivery and original receipt recovery

Pi communication uses the supported CLI through the serving portal. It requires
no new native host tool, reporting registration or stored format. The selected
package must preserve schema-2 communication records. Existing schema-1 state
for Codex-only exchanges keeps its serialization and delivery behavior. Schema-2
state can contain both Codex and Pi exchanges, and both remain visible to a
Codex lead.

Before sending to Pi, the worker saves the exact envelope, settings, generation
and original input reference. It then submits that input once using the existing
steer mode. Recovery recomputes the saved digest to select exactly one supported
context: legacy `communication:<grantId>` or `pi-delivery-v1:steer`. It looks up
only the original reference and checks the complete saved tuple and acceptance
witness. It cannot adopt a different returned context, resend the input or
replace its ID. Missing, unknown and refused inputs keep their recorded outcome,
including after revocation.

Readers that support schema-2 preserve these records. An older recovery helper
cannot confirm the new context and must leave the input unconfirmed. Recover
forward with a package that supports this context. Do not edit the envelope,
settings, digest, receipt or grant to force a retry. Existing package rollback
and old-state preflight checks still apply.

Pi delivery uses the existing `piInputDelivery: 1` capability. A compatible
retained worker can receive these messages without a new host tool or a changed
tool ceiling. A portal update does not replace retained workers. Pi leads that
lack the trusted conversation binding need an ordinary eligible runtime upgrade
before invoking the CLI from their conversation. Do not bypass holds or upgrade
busy or unsettled workers.

## Current leads after provider switches

Live-package policy 4 resolves communication callers through the current lead
binding. The tool arguments and stored communication schemas are unchanged.
Delivery checks the current lead's execution permission and activity, while
existing grants keep their original session identity.

Updating the portal alone does not replace a running MCP helper. Moving from
live-package policy 3 to 4 requires the ordinary daemon/helper cutover described in
[workspace updates](workspace-updates.md). Use managed maintenance for active
work and retain its original operation through recovery. After activation,
verify live-package policy 4 in the actual native launch package and verify
the serving helper executable. Later compatible policy-4 updates can preserve that helper.

Existing held messages remain queued and retry with their original IDs. Inspect
the recipient's current lead, recovery permission and the reported reason. A
missing permission or permission from an earlier native runtime requires an
authorized Resume. An unreadable record or inconsistent binding requires operator
repair. Answer or resolve a pending approval in the recipient session before
expecting delivery. Do not copy permission from the former lead, edit message
records, or resend with a new ID. An older compatible worker can still read the
state but may restore the original routing failure.

## Two-way messaging with Snajpagent

Upgrade the serving viewer and paired MCP server together before allowing
pairs. Existing workers can keep running. Their CLI must use the current
viewer for new exchanges. The viewer can verify both the original message
text and the new reply guidance. Older viewers cannot verify deliveries
with the new guidance, attempts retired before native submission or the
saved lead instructions of a new Full team.

Keep the current or a newer viewer for writes, archive, update and recovery
as soon as you create a Full team or allow a two-way pair. Earlier viewers interpret a pair of Snajpagent leads as an IRC
contact and cannot deliver new exchanges. If a rollback is necessary,
stop the viewer and paired MCP writes first. Retain the ledger and native
attempt store together, restore a compatible viewer and MCP configuration,
then check Communication history before retrying with the original ID.
