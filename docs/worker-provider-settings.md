# Worker provider settings

Use the conversation's settings button to change the selected worker's
provider. The settings buttons in **Team** open the same controls for the lead
or a retained member. **Session default** removes only that worker's provider
selection. A worker selection stays in place until it is changed again.

**Change provider** submits only the provider selection. The switch preserves
reasoning effort. The destination provider may require a different model.
**Save model and reasoning** changes those settings on the confirmed provider,
even if a different provider is selected in the other draft. Submit each change
separately. A pending or unconfirmed provider request holds model submission
until its route is confirmed. An unsaved model draft remains available after
provider completion and must be submitted explicitly against the resulting model
catalog.

The provider shown as **Confirmed** remains the applied route while the switch
is waiting or running. Saving a request does not mean that it has finished.
With no unsaved model draft, settings close after the resulting provider and
model settings have been confirmed. Closing a waiting dialog does not cancel
the accepted switch.
Reopening it or the existing **Provider and limits** dialog shows its progress.
If the switch needs recovery, use **Retry provider switch** there to resume its
original operation. An unavailable or superseded result does not imply rollback;
reload settings to inspect the current route.

The lead keeps its automatic goal setting through a provider or model
replacement. A pending change to that setting must finish first; active work is
subject to the existing switching checks.

**All workers in this session** in **Provider and limits** changes the session
default and clears individual provider selections. This action is available
even when the session already uses that default and some workers have overrides.
**Use workspace default** clears the session and worker selections together.
Changing the workspace default retains explicit session and worker choices.
New and replacement workers inherit the session default, including when the lead
has its own provider selection.

The conversation's model picker uses that worker's applied provider. The session
sidebar shows only providers that a complete authoritative count confirms are in
use by current team members. Each visible provider can show its lowest reported
remaining percentage and confirmed member count. A temporary busy, timeout or
network failure keeps the last confirmed groups visible while the existing
bounded retry runs. The count is still marked as last confirmed, not current.
An identity, route, provider or authority change clears it immediately, and a
later busy response cannot restore it. The UI never infers a provider or zero
count from partial data.

Validated sessions that have not yet forked a worker use their committed
session or inherited workspace provider route for this count. They do not need
a binding marker, and this does not change the cache or authorize a provider
action.

After a reload, the portal can seed the sidebar from a bounded process cache.
It first validates the cached aggregate against the current session, package,
catalog, authority, binding and roster. A cold or rejected cache stays empty
until the ordinary count read succeeds. The cache is discarded when the portal
process restarts and is never used to authorize provider or reset actions. A
green dot beside the provider name marks the applied provider for the member you
are viewing; its tooltip reads **Selected member's provider**. If the member
route cannot be verified, the UI does not guess.

In the compact sidebar, the limits button opens the same provider overview at a
readable width. The information button then opens the provider details dialog,
which lists every configured provider, including providers that no current team
member uses.

A percentage meter is based on the usage window with the least remaining
capacity. Remaining limits of 20% or less are a warning;
10% or less are critical. A reported quota quantity stays a quantity rather than
being converted to a percentage. Missing values are omitted. A failed update can
retain the last value only when it is marked as stale.

Reset counts are separate from spend credits and quota-window reset times.
Reported zero is shown as zero; missing reset data is omitted. Reset lists
may be partial even when their length matches the count. The summary qualifies
an expiry as the earliest reported expiry, rather than a deadline for the whole
balance. A reported expiry within seven days warns and within one day is
critical; expired entries are marked expired. Resets marked as nonexpiring have
no expiry deadline. These summaries do not change redemption. A reset uses the
verified workspace subscription account even when the session uses a different
provider, and keeps the existing confirmation, account checks and recovery.

Team readouts distinguish a session default from a worker selection. A late
response for a different dialog worker cannot replace its settings or preview.
Adapters that do not support worker provider changes keep their provider reads
and explicitly report that mutation is unavailable.

Fallback rules are installed by the workspace configuration. The existing
**Capacity and usage** preference enables capacity retries. It also permits
usage-exhaustion fallback when a matching usage rule is configured; the preference
does not create that rule. Cybersecurity has its own preference. Automatic
fallback preserves the failing worker's actual reasoning effort.

Provider transactions, package compatibility and recovery are described in
[Codex providers](codex-providers.md).
