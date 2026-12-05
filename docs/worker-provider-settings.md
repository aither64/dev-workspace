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

**All workers in this session** in **Provider and limits** changes the session
default and clears individual provider selections. This action is available
even when the session already uses that default and some workers have overrides.
**Use workspace default** clears the session and worker selections together.
Changing the workspace default retains explicit session and worker choices.
New and replacement workers inherit the session default, including when the lead
has its own provider selection.

The conversation's model picker uses that worker's applied provider. The sidebar
lists configured providers, with badges for confirmed session-default and
selected-worker routes. Each card opens the details dialog for its own provider.
Compact cards show the lowest reported remaining percentage, or a reported quota
quantity. Remaining limits of 20% or less are a warning; 10% or less are critical.
Missing usage is unavailable; failed updates retain explicitly stale values.

Reset counts are separate from spend credits and quota-window reset times.
Reported zero is shown as zero; missing reset data is unavailable. Reset lists
may be partial even when their length matches the count. The summary qualifies
an expiry as the earliest reported expiry, rather than a deadline for the whole
balance. A reported expiry within seven days warns and within one day is
critical; expired entries are marked expired. Resets marked as nonexpiring have
no expiry deadline. These summaries do not change reset confirmation,
account checks or redemption.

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
