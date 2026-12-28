# Session tasks

Open **Tasks** in a Codex or Snajpagent session. Select **New item** to record
a bug, feature, task or milestone. Describe the goal in the milestone and
link its tasks to it. The counts show how many tasks are done, excluding
dropped work. A milestone stays open until the lead or operator closes it.
The number beside **Tasks** counts unfinished tasks, subtasks, bugs and
features across the session. It includes blocked work and excludes milestones.
The list updates automatically while visible. If a refresh times out, the
portal keeps the last list and count while it retries. A warning appears
if a list refresh still fails after 30 seconds. Access errors and problems
opening or saving an item appear immediately.

Select an item to open its own
page, read its history or add a progress note. The page keeps your edits
while you work. Select **Back to tasks** to return to the filtered list.

Choose **Highest**, **High**, **Normal**, **Low** or **Lowest**. New items
default to **Normal**. Ready tasks come first, highest priority first, then
oldest first. A task is ready when it is still to do and every dependency
is done or dropped. A blocked task needs someone to change its status.
Changing priority leaves current work alone.

## Organize a milestone

For a larger project, create a milestone and choose **Parent milestone**
to place it under a top-level milestone. You can have one level of child
milestones. Choose **None** to make a child independent again. Moving a
child moves its whole branch. To turn a top-level milestone into a child,
first move or detach its child milestones.

Parent totals include direct tasks and work under child milestones. Each
task and subtask counts once. Milestones themselves and dropped tasks
stay out of the totals. Each milestone closes separately. Filter by the
parent to see the entire branch, or by a child to focus on its work.

Select **Parent task** to put a subtask under a task, bug or feature. Each
subtask shares its parent's milestone and can have its own owner, priority
and dependencies. Moving the parent moves its subtasks to the new milestone.
The **Tree** tab groups tasks under milestones and subtasks under parents.
Use the arrows to collapse or expand a branch. **Priority order** shows
the ready queue across milestones. Open **Milestones** for a summary of
goals, completion and blockers. Choose **View tasks** to see a milestone's
branch in the tree.
A parent shows completed subtasks out of all subtasks except dropped ones.
The lead closes the parent separately. To make one task wait for another,
set **Depends on**. The parent relationship alone leaves both available.

Enter comma-separated **Labels** such as `portal, needs review`. The list
reuses labels within the session and matches them regardless of case. Filter
by label to find related work across milestones. A matching subtask stays
visible even if its parent is filtered out.

Use the short reference `DEV-<id>` to search for an item or name it in a
message. Include the session slug before the reference when sharing work
across sessions, as in `<slug>/DEV-<id>`. Numbers are local to each session.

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

Add a **Progress note** when work advances. If work stops, choose **Blocked**
and explain what you need in the same update. The list previews the latest
note. Open the item to see all notes, authors and timestamps.

## Agent tools and CLI

Use `session_tasks` in Codex or `host_session_tasks` in managed Snajpagent.
For example, send these arguments to find the next available task.

```json
{"action":"list","ready":true,"owner":""}
```

Omit `owner` to include assigned work. Filter by `kind`, `milestone`, `status`
or `priority`. Set `labels` to an array of strings to match all of them.
Priority values are `highest`, `high`, `normal`, `low` and `lowest`.
On a milestone, `milestone` holds the parent milestone ID. For example,
`{"action":"create","kind":"milestone","title":"Portal","milestone":1}`
adds a child to milestone 1. Listing with `milestone: 1` returns the child
milestones and all tasks in the branch. Use `get` on the parent for its
`progress` totals, including `blocked` when any tasks are blocked.
Use `parent` with a numeric task ID to list direct subtasks, or zero to list
top-level items. The parent returns `subtasks.done` and `subtasks.total`.
Use `get` with numeric `id` or the item's `ref` to see its description and history.
If the tool returns `nextOffset`, repeat the same query with that value in
`offset` to continue reading. A list includes a preview of the latest note.
If a single item is too large for a native reply, `compact: true` indicates
that the portal has the full description, labels, dependencies and roster.
The saved version and requested history stay in the reply.

If the paired viewer declares a separate `primaryPackage`, use the viewer's
absolute `bin/dev-session` path for tasks. A passive viewer without a separate
primary cannot run this command. Use the Tasks tab in that case.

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

To organize an item, set `labels` and a numeric `parent` on create or update.
An empty array clears labels. A zero parent detaches the subtask. Set its
own `milestone` on the same update if it should stay in the group.

For edits, use `id` or `ref` with the latest `version`. If another edit wins, read the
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
preserves it. A fork gets its own list. Use the current package with task support
when deleting a session so it also removes the items and history.
Tasks leave native goals and public issue trackers alone.

Before upgrading, stop older task clients and let pending calls finish.
An earlier client can rank Lowest ahead of High or remove a child
milestone's parent on save. Opening Tasks or using a task tool upgrades
the workspace database from version 1 or 2 to version 3. IDs, assignments
and history stay intact. The sidebar count alone does not upgrade it.

Older task clients refuse version 3. After a rollback, leave the database
in place. Restore a compatible package before editing tasks, deleting a
session or attaching its first Codex conversation to a tracking-only list.
These operations all use the task database.

Reload open portal tabs and refresh the Codex tools. Retained Snajpagent
sessions with older tools can continue running. Use the updated portal
for their tasks or start a new session for the updated native tool.

The Codex reporting server advertises the tool with the optional
`sessionTasks` version 1 contract. Use the normal package switch and let the
App Server restart with the new tool list. For managed Snajpagent, the supervisor registers
`host_session_tasks` on each new owner that supports it. A running owner
keeps the tools it received at launch. Reloading the portal leaves those
tools in place.

The supervisor checks the qualified native package. A `host-tools` marker
with version 2 under `share/snajpagent` selects the generic interface. A
`host-tasks` marker with version 1 selects the earlier Tasks interface.
An older package without either marker leaves Tasks available through
the portal. Conflicting or malformed markers stop the launch. Keep the
original supervisor and writer together for retained owners. The existing
Full team and Direct subscription checks still apply.

For a rejected call, read the explanation before correcting the request.
For an unknown outcome, check the task version and delivery record before
you retry. A lost reply can close the task channel for that owner. Use
the portal to check the original operation.

Older packages leave the database
alone. If an older package attached the first Codex conversation to a
tracking-only session, run `dev-session start SLUG --as-is` with the updated
package before adding new items. The validated creation record reconnects
the existing list. If both lists already have items, the operation stops
without overwriting either list. An unknown database version also
stops the operation. Restore a compatible package to resume access.

### Codex with a retained runtime

When the selected profile predates tasks and the paired viewer serves a
separate primary, register the viewer as a task-only MCP server in the
workspace's own Codex home. Use the same state root, workspace directory
and host profile as the existing reporting command. For example, replace
the paths and workspace name in this configuration with the installed values.

```toml
[mcp_servers.workspace_tasks]
command = "/nix/store/VIEWER/bin/workspace-portal"
args = ["team-mcp", "--paired-tasks", "WORKSPACE_NAME", "--user-state-root", "/STATE", "--workspace", "/WORKSPACE", "--host-profile", "/STATE/profile"]
enabled_tools = ["session_tasks"]
env_vars = ["XDG_RUNTIME_DIR"]
tools.session_tasks.approval_mode = "approve"
```

Preserve the existing reporting configuration. Reload MCP servers through
`config/mcpServer/reload` and check `mcpServerStatus/list` for the tool.
A running turn may need to finish before the new schema appears. Each call
checks the selected profile, the serving process on the workspace socket
and the native caller. When the viewer changes, update the command and
reload. Remove this entry and reload when the selected profile supplies
the tool itself. Keep both packages rooted through the change.
