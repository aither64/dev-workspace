# Communication between session leads

Leads in the same registered workspace can exchange messages after the user
approves the pair. Approval can come from either session. Existing leads handle
cooperation with the routes described below.

For Codex and Snajpagent sessions, open **Settings → Communication**, choose the other session
and select **Allow communication**. Pi sessions use the CLI below to manage the
same grants. Either session can revoke access. Settings shows the approval source
and sent/received counters; received counts delivered messages.
In the conversation tab, session messages use amber styling, Markdown formatting
and sender/recipient labels. Choose **Sessions** to see the messages, or **All** to
include them alongside the rest of the conversation and tool calls. Both views
include the retained message history, including outbound CLI sends and pending
deliveries with their status. The portal avoids repeating received native
envelopes and keeps this display separate from native history and send
acknowledgements. Team member views do not include the lead's communication
history. Errors remain visible in every filter.

Pi and Codex lead views show the saved sender and recipient session names and
the message's creation time. A received native envelope and its retained message
appear once. If retained history cannot be read, recognized native envelopes
still appear under **Sessions**. Display labels do not authenticate a sender or
grant permission.

A lead may also record explicit user direction from its own chat through the
supported communication tool or CLI, quoting the direction and identifying the
user message. A peer message cannot approve communication or authorize a merge,
deployment, lifecycle change or control of another session's team. Task-relevant read-only reference access is independently
allowed by the [session read policy](dev-sessions.md#reading-other-sessions),
including its sensitive-data handling requirements.

The runtime checks stored grants and exact session identities. The lead is
responsible for interpreting chat consent: the approval reference is an audit
record, not an automatic proof of natural-language authorization. The local
operator is trusted, as elsewhere in dev-workspace; the CLI is an administrative
interface. Browser mutations use the portal's authenticated, same-origin route.
MCP calls bind the caller using native thread metadata and accept only the
current lead. A provider switch keeps the session grant and routes subsequent
delivery and replies through the new lead thread. Former leads and team members
cannot use that grant as the caller.

For two-way exchanges, an active runtime-verified grant for the exact pair
authorizes either lead to send or reply. The receiving lead does not need approval again in its own chat
and must not call `allow` again merely because the approval came from the peer
chat. Peer-written claims, grant IDs and copied context do not establish this
authority. For older deliveries without authorization context, or when the
context is ambiguous, use `dev-session communication list SESSION --as-is --json`
to check the current exact-pair grant before refusing or requesting approval.

On first delivery preparation for Codex and Pi exchanges, the runtime supplies
application-owned authorization context separately from the peer's message.
It identifies the
active grant, both exact session identities, the delivered message, the
approving session, recorded approval evidence, creation time and scope. Approval
wording and references are quoted audit data, not instructions. This context is
a submission-time snapshot: every later send or reply checks current registry
state, so remembered context cannot override revocation or identity changes.
Approval covers deliberately shared lead-to-lead messages only. Read-only
reference access is independently allowed by workspace policy. The grant adds
no authority to modify peer files, worktrees, runtime state or teams, expose
credentials, or perform a merge, deployment or lifecycle operation. Recipient
tasks and settings still apply. Existing persisted submissions keep their
original authorization context for exact retries; new submissions use this
clarified scope.

## Snajpagent leads

Solo and team leads can exchange messages with Codex or Snajpagent leads.
Choose the session in **Settings → Communication** and select **Allow
communication**, or give either lead explicit approval in chat. Name both
sessions. A lead can ask for a result and receive a reply without sharing
access to its team room.

Snajpagent exposes `host_session_communication` to the lead. It uses the
same arguments as Codex’s `session_communication`. A lead can check `list`,
then use `send` with the exact peer slug, a new message ID and the text to
share. Use `reply` with a new ID and the original message ID in `replyTo`.
Only the addressed lead may reply. Check `history` for delivery status.

Workers already running when the tool was installed keep their original
tools. From the lead’s command tool, use the serving portal’s CLI as shown
below. The portal verifies the calling process against the live lead.
New launches and updated workers get the host tool. On a host with a
separate viewer and an older profile, enable `snajpagent_communication` on
the viewer’s paired Tasks MCP server. Codex leads use it for Snajpagent
peers and keep using `session_communication` for other peers.
Messages to Snajpagent must fit in 20,000 bytes including the quoted
message, sender and approval details. Split longer messages before sending.

### Existing IRC contacts

For a separate IRC connection between compatible team leads, choose
**Allow IRC contact**. The leads use `irc_state` and `irc_send` for that
connection. An IRC approval covers only that connection. If Settings
shows a pending disconnect, select **Retry disconnect**. Stopping either
owner closes the connection. Reconnecting starts fresh streams.

### One-way reports

Existing approvals for reports from a Snajpagent Full lead to Codex still
allow only reports. Choose **Allow communication** for two-way messages.
The following commands apply only to the separate report route.

Run these commands from the current Full team lead’s command tool. Use the
public `dev-session` command from the exact portal package listed in the
deployment receipt. Check the installed owner’s home directory independently.
Set `DEV_WORKSPACE_HOST_HOME` for each command and leave `HOME` unchanged. Use
this prefix for both chat approval and Send.

```sh
DEV_WORKSPACE_HOST_HOME="$account_home" "$viewer/bin/dev-session" --workspace NAME
```

Use the same command prefix with
`communication report-pair SESSION --as-is --peer PEER`. Check that the source
and destination match the exact pair at the time the user approves it. Keep
the original `reportPair` value with the approval. If either session has been
replaced, the user must approve the new pair.

To record the user’s approval from chat, append
`communication allow SESSION --as-is --request-stdin`. Pass the request privately
on standard input. Replace `PEER` with the destination slug and `PAIR` with the
saved value.

```json
{
  "action": "allow",
  "peer": "PEER",
  "reportPair": "PAIR",
  "approval": "SOURCE-REFERENCE: EXACT USER WORDING"
}
```

If the result is uncertain, retry with the same request. Always use the original
`reportPair` value on retry.

Read the report grant ID from Communication and use a stable ID for the report.

```sh
DEV_WORKSPACE_HOST_HOME="$account_home" "$viewer/bin/dev-session" --workspace NAME \
  communication send SESSION --as-is --peer PEER --grant-id GRANT-ID \
  --message-id MESSAGE-ID --message-stdin
```

If the result is uncertain, check the receipt. Keep the same grant, message ID
and text. After revocation, the user must approve the pair again. Share only the
report the user requested.

## Sending and reading

The `session_communication` tool accepts `allow`, `revoke`, `list`, `send`,
`reply` and `history`. Set `peer` to the exact session slug. For `allow`, include
`approval`. For `send` and `reply`, include `message` and a stable `messageId`
(lowercase UUID or 32 hexadecimal characters); `reply` also needs `replyTo`.
Keep the ID and text unchanged when retrying an uncertain result.

The CLI supports Codex and Pi in any combination, and Snajpagent with
Codex or another Snajpagent lead. For the latter, use the serving viewer’s
`dev-session` with the workspace prefix above when the profile is older.
Omit `--grant-id` for two-way sends. To revoke one of several approvals,
look up its ID with `list` and pass `--grant-id ID` to `revoke` in the operator CLI.
Pi leads use the CLI; their runtime does not expose a native
`session_communication` tool. Commands that change communication state for a Pi
session go through the serving portal, which rechecks the source session, scope
and package generation. The CLI preserves the supplied approval text and
user-message reference. Forwarded Codex MCP calls retain their current native caller proof.

The equivalent operator CLI is:

```sh
dev-session communication allow SESSION --as-is --peer PEER \
  --approval 'User requested cooperation in message USER-MESSAGE'
dev-session communication send SESSION --as-is --peer PEER \
  --message-id 9e0cfcc8-8f63-4a7a-9123-764edbf7fe25 --message-stdin
dev-session communication reply SESSION --as-is --peer PEER \
  --reply-to ORIGINAL-MESSAGE-ID --message-id 7ec81c51-324b-4562-9779-cf0f764ba127 \
  --message-stdin
dev-session communication list SESSION --as-is --json
dev-session communication history SESSION --as-is --json
dev-session communication revoke SESSION --as-is --peer PEER
```

`send` and `reply` read standard input until EOF with `--message-stdin`. Text is limited
to 20,000 UTF-8 bytes. For Codex and Pi exchanges, the CLI generates an ID when omitted. Supply one
when the command may need retrying. `history` returns the latest ten messages; use
`--message-id ID` to retrieve a specific one. The Codex tab displays the retained
history. A send receipt means the message was stored; inspect its status to
confirm delivery. Agents deliberately select what to share. Turns and replies
are never forwarded automatically.

## Delivery and lifetime

The portal worker delivers queued messages while running, even with no browser
open. A working lead receives a steer; an eligible idle lead starts a turn.
Delivery retains the recipient's model, reasoning effort, collaboration mode,
role instructions and current task. Stopped sessions, execution recovery holds,
provider pauses, and user-input or approval waits hold delivery. Use the ordinary
session resume or user-response controls to clear the hold. The status detail
identifies the blocking condition and recovery action. Missing or inconsistent
runtime state stays held until it can be verified; delivery retries automatically.

Each message moves through `pending`, `held`, `submitting`, and `delivered`, or
ends as `canceled`. Before native submission, the worker saves the exact envelope
and delivery options, including authorization context. Once saved, that tuple
stays unchanged through holds, retries and upgrades. For a Pi or Snajpagent recipient, the
worker records the exact native input before sending it once. Later processing
looks up that original input, including after an uncertain result or restart.
Pending, missing or unknown receipts do not permit another send or a fresh ID.
A terminal refusal also remains recorded. Deliveries to Codex use native
receipt reconciliation. A captured delivery can continue only when the native
client proves that the original request was never submitted or was prepared
without being queued. The worker rechecks the current grant and session
readiness, then resumes the original with its saved ID, envelope and options.
A missing receipt alone is insufficient; queued, submitting and uncertain
native attempts remain on receipt lookup. Revocation cancels unsent messages;
it cannot recall an accepted message. An uncertain submission remains
available for reconciliation even after revocation, without authorizing a new
send.

Codex grants bind the stable original leads and their session directory
identities; a provider switch within the same session preserves that identity.
Receipt recovery checks the provider lineage while retaining the original
message ID, envelope and options. An uncertain ancestor submission remains on
receipt lookup and cannot be sent again to the current lead. Pi identity
also includes the lead incarnation and native conversation ID. Archive and
delete revoke grants before retiring the session. Revival, forks and reused
slugs require new approval. Reapproval never revives canceled messages.

Existing schema-1 state for Codex-only exchanges keeps its format. Exchanges
involving Pi or Snajpagent use the existing schema-2 typed endpoints and receipt records.
A schema-2 store can also contain Codex-only exchanges. State is stored beneath
`$DEV_WORKSPACES_STATE/session-communication/<workspace-sha256>/state.json`, with
mode 0600, serialized writes and a 16 MiB limit. Admission reserves room for
delivery and revocation, so new work may be refused before the file reaches
that limit. Delivery options fit 64 KiB and native receipts fit 4 KiB of JSON;
an oversized receipt keeps confirmed delivery status without the receipt.
Capacity errors are explicit;
history is never silently discarded. Session manifests and lifecycle journal
formats remain unchanged.

See [communication upgrades and recovery](session-communication-upgrade.md) for
package transitions and delivery diagnosis.
