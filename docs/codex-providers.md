# Codex providers

Each worker can inherit the session default or use its own provider. The session
default can be explicit or inherited from the workspace. Open **Provider and
limits**, choose **All workers in this session** or **Workspace default**, preview
a provider, then choose **Switch to this provider**. Changing the preview only
reads limits. The all-worker action sets the session default and clears worker
overrides. **Use workspace default** clears both session and worker selections.
Changing the workspace default retains explicit session and worker choices.

The switch requires affected conversations to be idle and drained. It forks
their retained histories with the selected provider and preserves one visible
conversation, model, reasoning effort, permissions and team settings. Original
manifest and roster IDs stay fixed; a private binding selects each current native
child. Queued input, active goals and unresolved submissions must settle before
the fork. Other sessions keep working.
The shared native daemon, portal, tmux and development clusters keep running.
Automatic goals keep their current on/off setting when a provider or model
change replaces the lead. Finish a pending automatic-goals change first. When on,
the running Codex connection must have the goal tool registered before the switch
can start; see [Automatic goals](automatic-goals.md#package-compatibility). The
replacement policy is confirmed before terminal access or recovery permissions
are restored. If preparation fails after the child was accepted, **Retry provider
switch** resumes the original operation with that same child.
Sessions with no saved automatic-goal policy keep their existing default behavior
and policy.

An all-worker action includes the lead and retained team members. A worker action
changes only its exact retained target, including when that target is the lead.
Unrelated siblings can keep running. Temporary native descendants must drain
before their parent changes; they do not become retained worker targets. New
subagents inherit their parent's current route. Switching uses the selected upstream
Codex binary without an additional provider-switching patch or rebuild.

## Start a session with Daybreak

On **New session**, check **Enable Daybreak for the lead and starting team**.
The box starts unchecked. The lead uses Daybreak for the initial request, and
each starting team member uses it for assignments. Each keeps its selected
provider, model and reasoning effort. All selected models must support Daybreak
on that provider. The option is available for Codex sessions.

If your workspace offers a Daybreak preset for the Codex subscription,
choosing it sets the Daybreak model for the lead and all starting members.
Each role keeps its usual reasoning effort. In **Options**, you can change
the lead's model and effort independently. The portal checks that the
provider supports each team member's settings before it creates the session.

From a terminal, select a team or model, for example
`dev-session start my-task --team solo --daybreak`.

Once an opted-in creation is saved, the host requires a package that can read
the preparation, receipt and CLI journal. The journal keeps the choice after
the session is ready. For recovery, switch to a compatible package and retry
the saved request.

## Enable Daybreak for a worker

Open the worker's model and reasoning settings. Select and save a specific
model advertised by the provider. When the account and model support Daybreak,
choose **Enable Daybreak**. This saves the preference for that worker and keeps
its model and reasoning effort. An idle worker can save this setting before
its next activation. If you saved a different model, you can enable Daybreak
for that model right away. The next direct message uses both settings.
Changing Daybreak leaves the worker idle. You can also choose **Disable
Daybreak** while a model change is pending.

A **Daybreak** badge appears beside the worker in the conversation and on
the **Team** tab when Daybreak is on. To change the lead and all current
workers together, open **Team**. Below the member list, select **Enable Daybreak for all workers**
or **Disable Daybreak for all workers**. Each worker keeps its provider, model
and reasoning effort. The result names any workers whose setting could not
be confirmed. You can repeat the action after a busy worker becomes idle.
Disabling Daybreak leaves the default intact for workers that never enabled it.
If a worker was replaced, reload the session to act on its current roster.

Send new messages directly to the worker. Native queued messages cannot select
Daybreak. Steering a running turn keeps its original settings. After a failure on a turn that used an explicit access
program, send a new message to continue with the saved worker setting. An old alias in
a saved selection needs an explicit replacement model from the provider's
catalog. Previous messages and receipts keep their original identities.

## Worker settings

The existing conversation and Team settings buttons expose an individual
worker's provider and **Session default** choice beside its model and reasoning
controls. Separate provider and model/reasoning buttons submit independent
changes; provider requests omit model and reasoning overrides. The dialog shows
the confirmed route separately from a pending request, with recovery through the
existing provider dialog. See [Worker provider settings](worker-provider-settings.md)
for the controls, inheritance, pending requests and confirmed settings.

New-session, plan and fork forms show the provider directly in the form.
New sessions default to `codex-lb` when the workspace offers it. Choose
**Codex subscription** to use your subscription from the first request.
Daybreak starts unchecked. You can enable
it for the lead and starting team when their models and reasoning efforts
support it on the chosen provider.

**Workspace default (Codex subscription)** follows the current workspace default.
The name in parentheses updates with the actual default. Choosing an individual
provider pins the session to it, including when it equals the current default.
Fork selection belongs to the new session independently of the source provider.
You can also use:

```sh
dev-session start my-task --provider openai
dev-session fork my-task alternate-approach --provider openai
```

Omitting the option inherits the workspace default. The CLI creation journal
retains the original selection before provider binding, so an interrupted retry
cannot change it by omitting or replacing the flag. An explicit selection binds
to the accepted creation incarnation, then to its exact root thread. Creation
retries retain that selection. Browser drafts keep the provider through model
refresh and reload; an accepted request keeps its exact submitted provider. Reusing a deleted session name cannot inherit
the previous session's override. New and replacement workers inherit the session
default, independently of any individual selection on the lead or a removed worker.

Codex drafts with an explicit automatic-goals choice use schema 6, or
schema 7 when Daybreak is enabled. The current
portal also reads older schema-2/3 requests and preserves their submitted bytes.
Older portals refuse unsupported draft schemas before submission, including
editable drafts. Keep the tab's storage and restore a compatible portal to
continue the saved request.

Explicit forks retain provider intent in a schema-2 fork journal; inherited
forks keep schema 1. Both use the existing provider-state format. A package must
advertise `codexProviderForkCreationPolicy: 1` while provider-bearing fork
receipts remain, including ready receipts and the window before a CLI journal
exists. Package admission refuses older readers before selection: their portal
cannot start with these receipts. Finishing pending forks alone does not remove
this boundary. Retain a compatible package and recovery evidence; never remove
journals or receipts to bypass a refusal.

The sidebar shows limits for the selected worker's applied provider. Its model
picker uses that provider's catalog. The dialog previews other providers
independently. Subscription previews use the native
account's limits. Load balancer previews separate API-key and upstream aggregate
quotas, account pool remaining percentages, and reported request, token and cost
totals. Missing metrics are unavailable, rather than unlimited capacity.
Quota metrics do not gate a switch. Model preflight checks the target catalog.

## Progress and recovery

Requests belong to `workspace-codex-provider@WORKSPACE.service` and survive
closing the browser. Status appears before native inventory and provider checks.
It identifies the affected scope, current step, thread, completed count and
elapsed time. Specific reasons distinguish session locks, unfinished lifecycle
operations, unavailable authentication/models and unsupported saved permissions.

Provider requests enable their worker for future boots and wait for systemd
start admission. They use `systemctl --user enable --no-reload --now UNIT`
without reloading unit definitions. Installation, registration and profile
activation own the required reloads.

Complete configuration or [forward profile recovery](workspace-portal.md#user-profile-state)
before relying on provider requests. The generation check verifies the selected
profile, not the definitions loaded by the user manager. After failed
activation, a request may use an old definition or fail to find one. Requests
do not repair that state. After manual unit changes, reload the user manager
before making a provider request.

A fork worker attempt has a fifteen-minute budget for capturing and rechecking
complete conversation histories and committing its journal. If it expires,
recover the original operation; do not remove its snapshot or create a replacement
request. Large retained histories can take several minutes to process.

Provider forks can proceed while monitor operations are active or unresolved.
Monitor utilities keep their original native conversation, provider, and
receipts. While a fork holds the session lock, an active utility may need to
retry its report after the switch. If the utility exits before it can report,
the operation can be marked incomplete. If the switch replaces a lead, delivery
to its previous native conversation can remain held. Previously recorded results
and receipts stay available in the monitor record. Runtime restarts still
require the monitor checks used by their existing recovery procedure.

Readiness checks use metadata without loading transcript pages. The worker locks
only affected session runtimes and shares the package-generation lock. A session
switch does not wait for unrelated turns, goals, queued input, stale submission
receipts, utility threads or VM processes. A workspace-default change waits for
inherited session creation to finish before freezing its scope. Package updates
and accepted lifecycle operations retain their normal ownership rules. A shared
creation-admission lock prevents an inherited creator from entering between the
default switch's root inventory and its durable applying fence.

**Cancel switch** cancels the exact request while it is waiting or preparing.
Cancellation interrupts preparation checks and restores terminal clients before
releasing the affected scope. The control disappears when native switching begins;
its journal then owns completion and recovery. A failure before native intent
leaves routing unchanged. **Dismiss** hides a terminal result while retaining
its failure evidence. Finished attempts show their final duration instead of a
running timer. Status separates the current step, retained member, count and reason;
raw thread IDs appear under technical details. A later failure shows **recovery-required** for
the affected scope. **Retry provider switch** continues the accepted target;
it does not silently switch other sessions back to an earlier provider.

```sh
workspace-host provider status WORKSPACE
workspace-host provider request WORKSPACE PROVIDER UUID --session SLUG
workspace-host provider request WORKSPACE PROVIDER UUID
workspace-host provider recover WORKSPACE UUID
workspace-host provider cancel WORKSPACE UUID
workspace-host provider dismiss WORKSPACE UUID
```

Use a fresh operation UUID for a new request and retain it when retrying the
same request. Omit `--session` to change the workspace default. To return a
session to inheritance, request the current default provider with
`--session SLUG --inherit`. Status and receipts distinguish those intentions.

A worker request identifies a retained address, then the host resolves its full
original identity. The trusted adapter supplies the identity digest, current
binding revision and actual source model/effort; these are not browser-native
IDs. Optional `--model` and `--reasoning-effort` values belong to the same
transaction as the provider. A same-provider model change still forks and
verifies the destination. A same-provider selection-only change keeps native IDs.
Use the portal for this request; the internal host form is:

```sh
workspace-host provider request WORKSPACE PROVIDER UUID --session SLUG \
  --worker ADDRESS --worker-identity IDENTITY_SHA256 \
  --expected-revision REVISION --source-model MODEL \
  --source-reasoning-effort EFFORT [--inherit] [--model TARGET_MODEL] \
  [--reasoning-effort TARGET_EFFORT]
```

If another switch is in progress, the host refuses the new request before
saving it. Check **Provider and limits**. When the switch finishes, reopen
settings and try again. If the reply was lost, retry the same selection in
the dialog so the portal can check the original request ID.

The operation receipt binds the resolved original worker, scope, inheritance and
requested/source settings. Retrying an accepted UUID retains that exact intent.
It cannot select a replacement worker at the same address.

After a lead switch the host resumes an attached terminal on the new thread.
A detached terminal stays at its shell so the browser can accept the next
message. Use `dev-session attach SLUG --as-is` to resume terminal work.
A terminal restoration failure leaves
the selected provider in place and reports that `dev-session sync SLUG --as-is`
is needed. The portal separately rejoins its event and activity subscriptions.
That durable notification survives another provider request or portal restart.
Do not erase provider state or snapshots to clear a recovery refusal.

## Native transition

The following archive/unarchive sequence belongs to retained `scoped-v1`
operations. New provider changes use the [collective fork](#collective-provider-fork)
and wait for idle, drained sources.

Codex cannot change the provider of an already loaded thread. Unsubscribing has
a 30-minute inactivity grace period, so the worker uses native archive/unarchive
to close and reopen the selected histories on the same daemon. This temporary
native close does not archive the development session, tracking or worktrees.

Before closing, it validates ownership and captures effective settings. Native
closure stops execution while retaining queue entries and delivery identities.
Goal status remains native-owned: cold resume restores the current persisted
state. The worker never replays goal activation, which could restart a goal
that completed during preparation or after a lost reply. Native archive closes the selected root and its temporary subagents. Only retained
leads and members enter provider preflight, reopening and verification. The
worker does not wait for temporary agents or try to migrate their provider.
Cold resumes explicitly retain provider, model, effort, sandbox, approval
policy, runtime roots and saved team instructions. Member environments retain
their member address. Effective native responses prove routing.

Deleting a session supports its selected provider even when the workspace
default differs. Retirement checks all providers for conversations using the
same session directory and refuses ambiguous ownership. It still verifies the
recorded root and waits for idle state before native archival.

The worker restores only work interrupted by the close. Continuation messages
have durable client identities and ask Codex to inspect tool results before
retrying actions. It never answers an approval or question; an interrupted
request can be asked again after continuation. Unsupported named permission
profiles or cold filesystem settings refuse before closing retained threads.
Cold workspace-write settings support the standard compiled policy, including
writable roots, network and temporary-directory flags, and protected metadata
paths. Equivalent duplicate rules and ordering do not change that policy. Custom
read/deny/glob restrictions or missing metadata protection refuse before closure.
Persisted collaboration settings and disabled plugins retain their values.

Native model discovery uses the daemon's configured provider. Model-only private
servers supply cached catalogs for the selected session or creation provider,
without loading threads or restarting the shared daemon. Conversation pickers
and model validation use the same provider catalog, including CLI root creation,
team presets and team changes. Creation dialogs resolve the destination catalog
independently of the source session.

Native v2 children remain controlled by their parent. Their interruption does
not prevent a provider switch. They are not resumed by the switch worker and
are not included in the retained-team completion condition.

## Operator catalog

The host module writes a nonsecret schema-1 catalog at
`/etc/dev-workspaces/codex-providers.json` when
`services.dev-workspaces.codexProviders` is nonempty. Subscription ID `openai`
is built in. Each load balancer has a unique ID, label, HTTP(S) URL ending in
`/v1`, and an absolute token-file path:

```nix
services.dev-workspaces = {
  codexInitialProvider = "openai";
  codexProviders = [{
    id = "pool";
    label = "Development pool";
    baseURL = "https://pool.example.test/v1";
    tokenFile = "/home/operator/.codex/pool.token";
  }];
};
```

The token must be a private regular file readable by the workspace user.
The catalog and portal never contain its contents. Metrics use bearer
authentication against `/v1/usage`; model preflight uses `/v1/models`.
Redirects are refused. Native inference uses Responses and a token-file auth
helper. Browser requests cannot supply endpoints or executable paths.

`codexInitialProvider` applies only before saved workspace selection exists.
Removing a catalog with saved state fails closed. Match the initial provider to
existing routing before enabling the feature. Global Codex configuration,
authentication and subscription backups stay intact. No catalog and no saved
state preserve ordinary runtime behavior.

## State and package compatibility

Private provider state lives below
`$XDG_STATE_HOME/dev-workspaces/providers/WORKSPACE/`, bound to the registered
workspace root and socket. Schema 2 adds exact-root session selections and
scoped operations. Receipts bind UUID, provider, scope and inheritance intent.
Their retention is bounded to 2,048 UUIDs and state to 1 MiB. Private per-operation
snapshots journal close, reopen, verification and continuation boundaries.
Exact-operation `.control.json` files hold cooperative cancellation and dismissal
flags separately, so earlier strict schema-2 readers can still load terminal state.
An active operation continues to fence package replacement until it finishes.

Schema-1 state remains readable. An unfinished schema-1 operation keeps its
original workspace-wide engine and compensation rules, including its daemon
restart. Finish or cancel that operation before requesting a scoped switch.
Snapshots are never reinterpreted as another strategy.

Packages retain `codexProviderStateSchema: 1` and
`codexProviderTransitionPolicy: 1` for admission by an installed legacy runtime.
Packages managing schema 2 must additionally advertise
`codexProviderScopedStateSchema: 2` and
`codexProviderScopedTransitionPolicy: 1`. Once schema 2 exists, package selection
refuses candidates lacking those capabilities. Recover software with a corrected
compatible package; workspace package selection remains forward-only.

Creation preparations and receipts with provider selections or destination model
settings require the scoped capabilities too, even before provider state is
written. The host checks both before package activation so an older portal cannot
start against fields its strict reader does not support. Completed CLI creation
journals retain their validated provider selection during host inspection.

The worker emits bounded `PROVIDER_FAILURE` diagnostics to its systemd journal.
They identify operation, direction, stage, step and exception category without
credentials, native transcripts, helper output or private settings. Public
progress reports stable reason codes rather than raw exception text.

## Deployment

Deploy the matching host catalog/module and select the application through the
workspace user profile. Keep the native Codex version unchanged. Application
deployment can restart services even though provider switching does not.
Verify a disposable busy session, its queued input and continuation, an unrelated
working session, creation selection, model catalogs and interrupted recovery.
Use both provider directions. Keep live production sessions out of development
transition tests.

The disposable managed VM fixture includes
`TestManagedProviderForkPortalIntegration` under the
`naming_runtime_integration` build tag. It uses the selected package's CLI,
portal, tmux and native daemon with synthetic loopback model responses. The test
checks a root and retained member, session inheritance and workspace-default
switches, terminal continuation, and recovery of the same operation after a
known child is durably recorded but before collective commit. It does not test
an interruption after commit or installed-package activation.

Run it inside the reviewed VM with its immutable package/source manifest and
fixture environment:

```sh
"$MANAGED_NAMING_SMOKE_BINARY" -test.v -test.count=1 -test.failfast -test.timeout=300s -test.run='^TestManagedProviderForkPortalIntegration$'
```

## Binding codec

The Go `codexproviders` package and Ruby `ProviderBindings` module provide the
schema-3 and schema-4 codecs and typed resolution used by provider readers.
The package advertises binding state schema 4, fork transition policy 2 and runtime
authority schema 4, retaining the preceding formats and journals. Reading state
alone grants no native execution permission.
Accepted schema-1 and scoped operations retain their original recovery engines;
Pi keeps its own identities and lifecycle contracts.

Schema 3 adds a positive uint64 `bindingRevision` and `bindings` keyed by session
slug. Each session binds its original root, existing creation/tmux incarnation,
last affected revision and conversations keyed by their original native IDs.
Conversation rows record retained member address, active native ID, provider and,
for a switched ID, a sealed operation ID and evidence digest. Original manifest
and roster IDs remain identity anchors. Removed-member history can remain without
granting current membership; a replacement at the same address has a different
original ID. The state envelope owns the workspace name, root and shared socket.
Binding keys use the canonical workspace root.

Schema 3 retains an empty `bindings` map when encoded. Legacy formats omit the
binding fields. In this codec, optional routing identities must be
absent or valid and nonempty. Receipt inheritance requires a session; a
creation-only selection omits `rootThreadId`. Production legacy readers retain
their existing acceptance rules.

`ResolveCurrent` requires caller-validated current eligibility, identity,
provider, socket and expected session revision. These are preconditions supplied
by session/roster readers; they do not establish authentication, authorization or
the live socket generation. `ReceiptTargets` accepts the original key, a
`bindingRequired` precondition validated by the owning manifest reader, and an
immutable evidence reader. It returns receipt targets from the active ID back to
the original ID, each once. A required but missing binding causes an error. An
unmarked session with no binding can retain its exact original route. If a
session binding exists, a missing conversation or identity mismatch causes an
error without fallback. Historical lookup does not require current readiness,
authorize execution or prove that a native receipt is absent.

Lineage uses schema-1 and schema-2 sealed documents in the existing private
provider operation directory. Exact-byte SHA-256 seals bind the operation,
workspace/root/socket, previous and committed revisions, native snapshot digest
and the actual fork participant rows. Each row binds the original key, old and
new IDs and providers, and the
preceding seal. Missing or corrupt evidence, identity mismatches, conflicting
targets, cycles or nondecreasing revisions cause an error. Callers must still check
original send options, attempted/unknown outcomes and native receipts at every
returned target; read errors are not absence. No receipts or histories are copied
to the active child.

Native message identity checks use the client's read-only item lookup, without
transcript formatting, timestamps or citation lookup. This keeps receipt checks
independent of display work on long conversations. A native match without its
original local options owner still blocks replay; the lookup never imports a
receipt or grants permission to send. The resumable lookup shares a disposable
user-message identity index across submissions on each exact thread. It validates
native metadata, connection and rollout identity, then checks newly appended
native pages through the prior head. A canceled scan resumes from validated pages;
source changes invalidate it. Once the lineage has proved absence, attempted-send
checking rereads local ownership rather than rescanning the current thread. The
request deadline and original-options/uncertain-delivery rules remain unchanged.

`PrepareBindingCommit` checks expected global and per-session revisions, the
complete supplied frozen current participant set, one-to-one updates and explicit
selection intent. It returns one bounded candidate or an error without modifying
the input or performing I/O. The owning writer must prove roster completeness and
revalidate the same preconditions under locks. A binding change increments the
global revision once and stamps only affected sessions; unrelated bindings and
receipts remain unchanged. Selection-only changes under schemas 1 through 3
preserve IDs, lineage and binding revisions.
Schema-4 requests also advance the selection/binding revision when native IDs
stay unchanged, invalidating stale worker selections. In retained legacy writer
paths, an explicit session selection may use the existing schema-1-to-schema-2
conversion, and a workspace no-op retains schema 1. Those legacy operations do
not create schema-3 bindings. A new `fork-v2` selection-only request reserves
complete original bindings in schema 4. The codec accepts original identity
rows, but it does not create initial reservations or registrations. Those belong
to the writer. An unchanged candidate does not establish a migration. The strict
operation codec retains legacy and `scoped-v1` shapes and validates
`fork-v1` and `fork-v2` operations and their strict journals. Ordinary readers
use the strict codec for marked state and fork operations, including control overlays.

Both languages use the same corpus of valid and malformed inputs. State is
bounded to 1 MiB, sealed evidence to 16 MiB, sessions to 4,096, and receipt
retention and operation traversal to 2,048 entries. The codec rejects duplicate
keys, unknown fields, null or coerced revisions, and uint64 overflow. A package
managing marked state must support the worker, manifest requirements, execution
and receipt consumers, package compatibility and forward recovery.
Loading a package does not migrate live state.

### Worker selections and compatibility

Schema 4 adds a required `workers` map. Its key is the SHA-256 digest of the
canonical JSON `BindingKey`; each value retains that full key and provider.
The key includes canonical workspace root, session slug/incarnation, original
root, retained address and original thread. Address reuse cannot inherit an old
selection. Binding rows remain the applied routing authority; the map records
explicit provider intent. `Provider(slug, root)` remains the session default;
`WorkerProvider(key)` resolves the individual choice. Read-only history follows
sealed applied rows, including removed workers, without granting execution.

A worker selection changes or clears only that key. A session switch sets or
clears its default and clears all of that session incarnation's worker overrides.
A workspace-default change preserves explicit session and worker selections.
Only workers whose execution tuple changes fork. An unchanged provider with a
new model/effort is a tuple change. Selection-only requests retain native IDs and
lineage. First mutation reserves complete original lead/member rows before the
partial target is committed; an untouched sibling cannot become a new thread by
accident. Reads never migrate state.

`fork-v2` uses snapshot/journal schema 2 with complete original reservations,
actual fork participants and unchanged selected targets. Its sealed schema-2
evidence contains only actual native changes; a selection-only seal has no
participants or self-links. Existing `fork-v1` snapshot/journal/evidence formats
and their recovery rules keep their meaning. The all-worker and workspace
controls use the same writer and atomic commit.

New touched sessions use manifest schema 7 with `binding_schema: 4` and runtime
authority schema 4. Their `binding_origin_schema` still names the validated
original manifest format. Unchanged schema-6/binding-3/authority-3 sessions remain
readable in the same schema-4 provider state. Package preparation and activation
require integer capabilities `codexProviderBindingStateSchema: 4`,
`codexProviderForkTransitionPolicy: 2` and `codexRuntimeAuthoritySchema: 4` once
worker state or a versioned worker intent exists. An old uniform-only package
must refuse it. No bulk session conversion occurs at package selection.

Before new state exists, the preceding package remains subject to ordinary
package compatibility. After it exists, recover with a compatible forward
package. Disabling automatic fallback stops new routing but does not erase
accepted provider operations, bindings or receipts. Recover an uncertain switch
using its original UUID and target; do not delete records, downgrade schemas or
rewrite histories to make an older package load them. Stopping automatic retry
prevents another accepted native intent and any automatic continuation.
When Stop or a disabled retry policy cancels the exact source chain, the
provider worker releases its waiting request if it has no snapshot or effects.
If the first worker request fails or is canceled before it reserves bindings,
the result stays on the previous routing schema. While that result is current,
the next package must advertise `codexProviderUnreservedTerminal = 1`. Older
readers cannot load the result. Keep the receipt and use a compatible package.
A known child from an earlier acknowledged intent still
finishes verification and route/settings projection under the original operation;
Stop does not promise to undo accepted provider effects. An unknown fork outcome
stays fenced and never authorizes a replacement fork. Automatic continuation has
its separate [retry authority](turn-retry-recovery.md); a provider commit alone never
proves continuation acceptance.

### Collective provider fork

New effective-provider changes use the fork transaction. Go holds exclusive
affected runtime locks, then team operation locks in sorted
session order. Under those locks it rechecks the complete current roster, socket
generation, creation incarnation and execution blockers. Affected conversations
and their proved descendants must be idle and drained. Unclear ancestry or state
refuses preparation; unrelated threads on the shared server are outside the scope.
A descendant can still name a worker's original thread or an intermediate
thread from an earlier switch. If the current and original IDs do not identify
the parent, the host checks the sealed switch history. Missing or conflicting
evidence blocks the switch.
A trusted callback supplies the environment for each full session/member binding
key. The helper freezes a private copy before effects and refuses missing,
mismatched or unsupported settings. This captures the owning configuration;
it does not infer environment from native metadata.

After the worker selects a fork snapshot, the portal keeps the affected saved
activity records unchanged while the operation is waiting or reserved. Reads
and display caches still refresh, and known unrelated owners can still save
their records. This preserves the captured predecessor baseline between capture
and reservation. An unknown owner or unreadable provider authority skips the
optional save. A terminal operation permits later refreshes; a cancellation
request alone does not release the baseline.

Complete native histories and their private source snapshots have no aggregate
byte limit, including when the portal reads the frozen activity baseline after
the switch. Conversation growth must not block a provider switch. Pagination,
JSON validation, private-file ownership, frozen-history comparisons and retry
identity checks still apply; control records and individual RPC replies retain
their separate limits. Capture still needs enough memory and disk for the full
snapshot and fails without truncating history if those resources are exhausted.
The snapshot format is unchanged. Older packages with a 16 MiB snapshot limit
cannot recover larger snapshots; retain a compatible forward package and the
original operation until recovery finishes.

After capture, the reserve callback records and pauses only affected lead
terminal panes while Go retains the runtime and team locks. After its one respawn, it
observes shell completion for up to two seconds, checking the exact session and
pane ownership on every sample. Only the recognized native command or the new
tmux child's pre-exec command may remain transiently visible. The latter is
recognized only after this call successfully respawned the pane, and never
counts as shell completion. Drift, failed queries and unrelated commands refuse.
This local cap does not extend the fork-run deadline or bound a blocking tmux query;
the existing callback cancellation and process join still own those commands.
The unrelated-command refusal retains its already-observed value, escaped and
bounded, through the existing worker error. A nil value means the command query
was unavailable; it does not identify a process or establish readiness.
It rechecks frozen history,
idle state and submission evidence after the pause and before native intent.
Input that arrived between capture and pause refuses the fork. Retries prove
the same paused panes before another unattempted participant; partial pauses
remain fenced. Cancellation before native intent restores only the saved source
terminals after Go releases its locks. Failed or unknown forks keep their fence.

Synchronous Ruby callbacks from the same package exclusively write provider
state and binding evidence under `request.lock`. The parent does not hold that
lock while waiting for Go, and callbacks do not reacquire runtime or team locks.
Origin reservation retains the old selections and IDs. The first-intent callback
checks cancellation, persists journal intent, then advances state to `forking`.
Cancellation checks the durable journal even if a crash left state at
`preparing`. Go dispatches only after a successful live acknowledgement and an
exact reread. A lost acknowledgement or an existing intent never authorizes
another fork. Each returned child ID is durable before dependent reads; only
verified children can enter commit. An unknown outcome stays fenced without
searching for, adopting or retrying a child. The transaction never rolls back to
an ancestor or synthesizes conversation input.

At commit, Ruby revalidates the frozen affected revisions against fresh state.
It uses the current global revision and preserves unrelated registrations.
Durable `committing` state serializes binding writers while Ruby seals the
immutable native proof and publishes all bindings and selections in one state
write. Recovery after a lost state acknowledgement reuses the original seal and
reconciles the exact state. Projections recover forward at the committed child
IDs; terminal restoration failure keeps committed routing in place. Empty
workspace scope retains the legacy selection writer. Worker selection-only
changes use the versioned transaction, preserve native IDs and lineage, and
complete the required projections without creating a self-link.

Provider fork recovery preserves unaffected execution grants and revokes
grants for replaced source threads. An automatic transition can transfer a
source grant to its verified committed child only if the source remains
permitted in the same socket generation. Policy and Stop checks run under source
retry admission, which stays held through the atomic recovery write. Stop before
publication allows route recovery without a new grant; Stop afterward still
prevents automatic continuation. Manual switches create no child grant through
this projection, and selection-only requests retain unchanged permissions.

A projection retry retains an exact already-published child grant. Missing or
revoked permission cannot be recreated from a snapshot, journal or history.
The route can remain committed while continuation is held. Fresh destination
admission still requires the current child's grant, settings, failure and policy;
a switch receipt alone grants no permission to continue.

The public dispatcher accepts an immutable UUID, target, scope and catalog
receipt, then the worker freezes the affected roots under creation ownership.
The package-internal Go owner captures the accepted source under runtime and team
locks before synchronous Ruby callbacks publish reservation, intent and commit.
Retries consume that exact snapshot; missing evidence after reservation refuses.
Before a snapshot exists, the worker waits for active source work to finish.
If it can read native state but cannot verify source readiness, it holds the
switch and shows the reason. The existing worker loop rechecks readiness for
the same request. This status does not mean the provider has changed.
A concurrent cancellation or newer operation takes precedence. Malformed state,
identity mismatches and transport errors remain errors. A retained snapshot or
native intent requires the original recovery path.
Queued source work also blocks the switch until the queue is empty. The switch
does not start, move or remove queued items. The worker rechecks the queue in its
existing loop; work queued behind a failed provider may remain blocked.
Same-provider selections keep current native IDs when their model/effort is
unchanged. Schema-4 requests advance the selection/binding revision.
Existing legacy and `scoped-v1` recovery retain their original engines.

### Consumers of retained bindings

Provider reservations for `fork-v2` apply only to the inventoried sessions,
including when another session still has an original, unmarked manifest. Team
commands perform admission for their selected session under its lock. Native
reporting discovers a caller from committed identities, then checks the matching
session's runtime authority; another session's pending switch or projection does
not make that caller inactive. Malformed binding state and ambiguous callers
still refuse reporting.

Profile activation updates portal and CLI code, but an existing native process
can retain a package-pinned `team-mcp` command. Verify the serving helper as well
as the selected profile before declaring reporting repaired. Reloading an
unchanged pinned command still starts the old executable. Use the supported
runtime maintenance or MCP configuration refresh path and verify an actual
member report with its receipt; preserve active work through the cutover.

A marked session keeps the original manifest root and roster member IDs. Its
current native IDs come from the strict binding state and matching ready runtime
authority (schema 3 or 4). The portal resolves the same visible conversation to those current
IDs under package, runtime and team ownership. Current resume preserves native
model and effort, verifies provider and roster eligibility, and rejects stale
authority or a reserved operation. Startup instruction reconciliation uses the
same current lead while retaining the original retry identity and policy.

Watch recovery requires the existing grant for the same socket generation and
exact current conversation. Refreshing a subscription does not create or transfer
a watch or cursor from an ancestor. Normal conversation resolution establishes
the subscription for a newly selected current conversation.

A browser fork captures the complete current source tuple before persisting its
receipt. Destination model lookup and uploads consume that accepted operation;
uploads fork from its captured native source. A legacy receipt without a capture
continues to use its original source ID. A fresh native fork requires equality
with the current source capture. An accepted intent has an unknown outcome and
cannot dispatch again. Known root and member children reconcile their exact
saved identities even after source archival or removal; an unattempted member
still requires fresh source proof. Completion after journal retirement requires
the existing exact completion evidence.

Package preparation checks the candidate's complete provider contract before
source admission. Candidate activation repeats compatibility under transition
exclusion. A named package-transition reader validates retained binding state
and reservations while preserving the lifecycle, Pi, recovery, cluster and claim
guards. Retained marked manifests, state and captures require integer contract
values `codexProviderBindingStateSchema: 3`,
`codexProviderForkTransitionPolicy: 1` and `codexRuntimeAuthoritySchema: 3` for
retained uniform-only state, or the schema-4 capability triple above for new state, in
addition to the applicable legacy, scoped and creation capabilities. Preparation
is read-only preflight; its result cannot replace activation's fresh checks.
