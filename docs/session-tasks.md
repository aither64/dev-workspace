# Session tasks

Open **Tasks** in a Codex or Snajpagent session. Select **New item** to record
a bug, feature, task or milestone. Describe the goal in the milestone and
link its tasks to it. The counts show how many tasks are done, excluding
dropped work. A milestone stays open until the lead or operator closes it.
Select an item to read progress notes or edit it. Use **Refresh** to pick up
changes from other people or agents.

Give urgent work **High** priority. **Normal** is the default. **Low** is for
work that can wait. Ready tasks come first, highest priority first, then
oldest first. A task is ready when it is still to do and every dependency
is done or dropped. A blocked task needs someone to change its status.
Changing priority leaves current work alone.

## Assign work

**Save** records the owner silently. Check their availability before sending
an assignment. A message to a busy member can steer their current turn.

- For Codex, save a new item first. Reopen it and select **Save and send**
  to save any edits and send the title and description through Team. A sent
  message confirms delivery. The member still needs to report progress.
  If delivery is unconfirmed, check the conversation and the current task
  before sending again. Another send creates another message.
- For a managed Snajpagent team, use **Team** to start a member. For a Full
  team, mention the member's exact nickname in **#team**. An agent can check
  the nickname with `irc_state` and send the assignment with `irc_send`.
  These actions use the existing team controls and their startup checks.

The operator and lead can assign work, change priorities and accept results.
Members can capture unassigned work and add notes or change the status of
their own open tasks through review. They still report results to the lead.
Reading a list or saving an owner never starts a worker.

## Agent tools and CLI

Use `session_tasks` in Codex or `host_session_tasks` in managed Snajpagent.
For example, send these arguments to find the next available task.

```json
{"action":"list","ready":true,"owner":""}
```

Omit `owner` to include assigned work. Filter by `kind`, `milestone`, `status`
or `priority`. Use `get` with an item ID to see its description and history.
If the tool returns `nextOffset`, repeat the same query with that value in
`offset` to continue reading.

The CLI accepts the same JSON on standard input. Run `dev-session tasks` to
list items in the current session. Outside a session, supply its slug after
`tasks`. This example starts with an empty list.

```sh
printf '%s\n' '{"action":"create","kind":"milestone","title":"Export reports"}' |
  dev-session tasks --json-stdin
printf '%s\n' '{"action":"create","title":"Check empty exports","kind":"bug","milestone":1,"priority":"high"}' |
  dev-session tasks --json-stdin
printf '%s\n' '{"action":"update","id":2,"version":1,"status":"doing","owner":"lead"}' |
  dev-session tasks --json-stdin
```

For edits, use the latest `id` and `version`. If another edit wins, read the
item again before applying your change. Use `note` for progress, `depends`
for a list of prerequisite IDs, and `status` for `todo`, `doing`, `blocked`,
`review`, `done` or `dropped`. Send an empty owner, an empty dependency list or
milestone zero to clear that field. Use `send` only when `notifyVia` is `send`.
Save the task first. Include its current ID and version with `send`, along
with any edits. For example, to notify the owner of an existing task, use
`{"action":"send","id":2,"version":3}` after checking the version and owner.

To read another session, pass its exact slug as `session` with `list` or `get`.
For a change, ask the owning lead through [approved session
communication](session-communication.md). Each lead edits their own list.
Keep internal IDs and notes out of project files, commits and public issues.

## Storage and compatibility

The portal, tools and CLI share a private SQLite database in the workspace's
`tasks` directory under the user's dev-workspaces state. The list is local to
that host. Attaching the first Codex conversation to retained tracking
preserves the list and its notes. Archiving makes it read-only. Revival
preserves it. A fork gets its own list. Use a package with task support
when deleting a session so it also removes the items and history.
Tasks leave native goals and public issue trackers alone.

The Codex reporting server advertises the tool with the optional
`sessionTasks` version 1 contract. Use the normal package switch and let the
App Server restart with the new tool list. Managed Snajpagent needs a new
writer launched with both the updated supervisor and a matching native build
that installs `share/snajpagent/host-tasks` version 1. Existing writer
qualification requirements still apply, including revision-specific checks
for Full teams and Direct subscriptions.
An older writer keeps its existing tools. Older packages leave the database
alone. If an older package attached the first Codex conversation to a
tracking-only session, run `dev-session start SLUG --as-is` with the updated
package before adding new items. The validated creation record reconnects
the existing list. If both lists already have items, the operation stops
without overwriting either list. An unknown database version also
stops the operation. Restore a compatible package to resume access.
