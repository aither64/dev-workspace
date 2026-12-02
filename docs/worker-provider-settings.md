# Worker provider settings

Use the conversation's settings button to change the selected worker's
provider. The settings buttons in **Team** open the same controls for the lead
or a retained member. **Session default** removes only that worker's provider
selection. A worker selection stays in place until it is changed again.

A provider change preserves the current model and reasoning effort. If you also
edit the model or reasoning control, the provider request includes those explicit
changes in the same transaction. The target must support the complete selected
settings; an unavailable model or effort does not select a different default.
Provider previews list models from the selected destination.

The provider shown as **Confirmed** remains the applied route while the switch
is waiting or running. Saving a request does not mean that it has finished.
Settings close after the resulting provider and model settings have been
confirmed. Closing a waiting dialog does not cancel the accepted switch.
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

The conversation's limits and model picker use that worker's applied provider.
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
