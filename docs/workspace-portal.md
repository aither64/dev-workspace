# Workspace portal

The workspace portal keeps long-running development sessions available through
both a browser and tmux. One installed package generation supplies the portal,
Codex CLI, session helper, user units and any configured extensions.

The [Codex provider guide](codex-providers.md) describes the limits popup's
provider previews, session selections and workspace defaults, including automatic
pause/resume, operator catalog and recovery contracts.

The optional [Pi SDK runtime](pi-runtime.md) has a separate immutable worker
package and explicit host/authentication prerequisites. The [host launcher
guide](pi-runtime-host.md) describes its process boundary; [Pi team tools](pi-teams.md)
describe reporting authority and integration gates. These source contracts
do not establish an installed, usable Pi session runtime.

Package callers can pass a reviewed `piProviderConfig` to `lib.mkPackage`.
It contains exactly `schema = 1`, the Pi provider `catalog` and an explicit
`default` selection, using the [provider policy wire format](pi-providers.md).
The default `null` omits `share/dev-workspace/pi-providers.json` and keeps Pi
unavailable. A configured package installs that file read-only, preserves its
exact serialized bytes and validates it through the same production decoder.
This validation reads no credentials and does not establish provider entitlement
or runtime readiness. There is no catalog path override or automatic default.

## Session attention and notifications

The portal shares a validated session catalog between display, observation and
recovery readers. It checks file identity and change metadata before reusing
parsed records. Directory discovery is coalesced for one second; direct session
lookups and resume permission still check current records. A reverse index finds
the recovery owner of a watched thread, so reconnecting does not parse the entire
workspace once for every conversation. Missing or ambiguous ownership denies
resume. These process-local caches disappear when the portal stops.

Activity and transcript history use a shared passive connection pool, separate
from live subscriptions and interactive requests. Long conversations backfill
statistics through small item pages. Statistics remain partial while that work
continues; the transcript remains usable. Completed-turn totals and verified fork
history are cached, while active items and appended records continue updating.
No total conversation byte or turn ceiling applies. Individual messages retain
the transport safeguard; an oversized item fails its own history request.

After a failed activity read, the portal keeps the last good snapshot with its
original observation time and marks it stale. Retries use exponential backoff
from about two seconds to a maximum of one minute. Stale data cannot trigger a
fresh notification. Successful reads replace it. This does not change persisted
session, recovery or activity-checkpoint schemas, or the bundled Codex version.

The work indicator uses the current transcript and a fresh activity observation
for the same thread. If they disagree, refer to different turns, or a required
read fails or becomes stale, it shows Activity unavailable instead of combining
old state with a new waiting duration. A matching completed turn can request one
fresh transcript read; it cannot mark the conversation idle or change send
readiness. Normal sending, queueing and interruption checks remain independent
of this display.

In Snajpagent chats, the status bar keeps its last reading while a tab
catches up or a refresh retries. The clock stays frozen while the reading
is stale. After 30 seconds without recovery, the status bar reports the
outage. Access errors appear immediately.

Each accepted transcript turn or status transition requests fresh activity.
If an older activity read is pending, one follow-up reads the latest transition.
Ordinary transcript item updates do not add reads. The page uses the 30-second
refresh interval only when fresh activity and the current transcript agree that
the thread is idle. Stale, unavailable or mismatched activity retries every five
seconds. Subscription events invalidate cached idle activity while preserving its
totals and observation time. Active snapshots retain their normal refresh cadence
during ordinary output updates. If an event invalidates idle activity before the
one-second minimum refresh interval has elapsed, the request waits for the
remaining time and rechecks the current selection before reading. Cancellation
ends the wait. An event received during a read keeps the cache invalidated for
the next read. Failed reads keep their existing retry backoff. Invalidated or
failed data stays stale until a successful current observation replaces it.

An unloaded conversation can show idle timing when recovery has verified the
selected thread as idle and fresh activity agrees with its recorded turn.
The display shares the status badge's recovery proof, which is invalidated by
new activity, selection changes or an unavailable recovery check. Reading and
displaying this timing leaves the native conversation unloaded and its execution
hold intact; `notLoaded` alone does not prove idle.

Session titles show unseen input (`?`), a finished response (`✓`) and persistent
machine reservations (`R`, `R2`, …). Browser notifications use server observation
and Web Push with every portal tab closed. The [feature guide](browser-notifications.md)
explains permission, per-session mute, event identity and delivery limits;
[operations](browser-notifications-operations.md) covers provider egress and
private-state recovery.

Session settings use the same switches for automatic retries, session browser
notifications, Play sound and Keep open. Click a switch's label or focus it and
press Space to change it. These preferences save when changed; the model and
reasoning dialog keeps its separate **Save** action.

## Managed lead settings

Select the pencil beside the message box to open **Settings**. On a
Snajpagent worker updated for in-turn selection, you can change the model
and reasoning effort while the worker is working. The current request
finishes with its original settings. The next request uses your selection,
even within the same turn. The other team members keep their own settings.

You can also save a provider change or change settings on an older lead
while it works. If the worker reports that it’s busy, the portal marks
the change **Pending** and applies it when the worker is idle. You can
close the dialog or leave the page. The portal checks that the same lead
still has the original settings before applying the change. If the lead
or its settings have changed, check the current selection before saving
again. Use **Update and restart** to get in-turn switching when the
session offers a newer worker. To change automatic goals, use
**Settings → Automation**.

If the chat already shows the worker’s settings, the dialog displays them
while it checks the worker again. On the first load, the fields show that
they’re loading. You can edit the model once the check finishes and the
provider’s model list loads. Changing the model keeps your selected
reasoning effort if the new model supports it. Otherwise, choose an
effort before saving.

Each worker keeps the choices it started with. Older Full workers can
change the model and effort only on their original provider. For the
Codex subscription, a Full lead needs a model and effort that the
gateway also supports for private IRC replies. Changing the workspace
model list affects new sessions. The command copied from **New** uses
the same provider choices.

**Selected settings** shows the worker’s confirmed selection. **Fallback** describes the
frozen launch configuration. **Local readiness** describes the gateway key
reference and the workspace's subscription enrollment when the portal can
verify them. The portal leaves enrollment to the native command line.

**Last completed response** describes the provider, model and reasoning
effort used by the same live writer. If fallback was used, the portal marks
that route. A Daybreak request or accepted response confirms neither
entitlement nor treatment.

Select **Save** to apply your changes. If the result is uncertain,
use **Check status**. The tab keeps the original request and checks its
receipt after reopening Settings or reloading the page. A confirmed receipt
describes that request. The **Selected settings** display can show a later change
made in the terminal.

## Optional Codex questions

Optional questions appear in their original Codex message and in a panel below
the scrolling output. The message box remains available. Options appear as radio
lists, initially selecting the recommendation or first option. Select one and
optionally add text, or choose **Other** to write your own answer. Select **Send answer** to submit. Both views show the same selection,
text, delivery status and accepted answer.

Press Enter in a question's text answer to use its current **Next**, **Submit
answers** or **Send answer** action. Use Shift+Enter for a newline.

The panel starts as a narrow bar showing the number of pending questions. Click
it to expand one question at a time. Use the numbered question buttons or arrows
to navigate without sending or losing drafts;
**Send answer** sends the current answer and advances. Collapse hides the panel
without dismissing questions or losing drafts. New questions update the count
without opening the panel or moving focus. Reloading starts collapsed.

**Dismiss** removes a question from the pinned panel without sending anything.
The panel also clears when the turn ends or an ordinary follow-up is accepted,
matching the CLI lifetime. Unanswered questions remain answerable from the
original message. Answered questions show the actual answer, including answers
received from another client. Unsent drafts remain available inline after
unpinning or reloading the page. Browser storage keeps them separate for each
conversation and member thread. If delivery is uncertain, use **Retry answer**;
it checks the same submission instead of creating a second reply.

The portal uses codex-web's shared question controller and native reply envelope.
Optional questions use ordinary authorized message delivery and do not create
pending approval requests or mark Codex as blocked on user input.

## Workspace configuration

Each workspace can contain `.dev-workspace.json`:

```json
{
  "schema": 2,
  "displayLabel": "Example development",
  "hostLabel": "build-host",
  "sshHost": "build-host.example.test",
  "portal": {
    "hostname": "workspace.example.test",
    "aliases": ["old-workspace.example.test"]
  },
  "developmentClusterProviders": ["service"]
}
```

The portal hostname and aliases are configuration, not application constants.
`workspace-host register` reads them when no command-line override is supplied.
The registry stores the resolved values so routing remains deterministic until
the next explicit registration update.

The canonical hostname remains the portal's published base URL. At service
start, `workspace-host` passes only the registered aliases as additional exact
HTTPS origins. The portal permits browser conversation, upload and mutation
requests from that fixed set; it never derives trust from a request Host or
Origin header.

Provider IDs must exist in the immutable package extension catalog. Workspace
files cannot choose executable paths or labels.

## Managed session navigation

Open a verified managed session from **Work** or expand **Archive** to see
its retained entry. **Files** and **Repositories** load when selected.
Use your browser’s Find command to search the conversation already displayed.
Select **Load older** before searching earlier messages.

A completed Snajpagent session stays in **Work** until archival. You can
keep reading the conversation or send another message while the team
is running. A new message marks the work active again.

A file bookmark or download checks current access each time it opens.
Following a repository comparison link after archival opens its saved commits.
Archived sessions show retained tracking files and committed repository content.
Working changes and uploads are unavailable on archived pages. When a lifecycle
operation is pending, use the session’s lifecycle controls.

Open [Tasks](session-tasks.md) to triage work, see who owns it and read
progress notes. The tab reads the session list on selection or refresh.
Item changes use the session scope and current item version. Managed sessions
also require the current conversation scope through protected navigation.
Starting a managed member can require exclusive access to publish its first
input, so that operation stays in Team.

### Attach to the managed lead

If Handoff is available, open it for terminal access. If you see **Attach to the lead**,
copy the command and run it in a private terminal. Only one terminal can control
the lead at a time. Attaching can delay portal messages. If the session is busy
or refuses the connection, stop. Leave pending messages in the queue and don’t
send them again.

At an empty prompt, enter `/goal` to see the lead’s goals and what’s blocking
them. Use `/session detach` to disconnect and leave the lead running.

## File links

Absolute file links in conversations and Markdown artifacts open a read-only
source viewer in a new tab. The viewer shows line numbers and syntax highlighting.
**Copy content** copies the complete UTF-8 preview without line numbers.
**Download** saves the original bytes, including binary files and files whose
preview is omitted, up to 10 MiB. Larger files cannot be downloaded through this
endpoint. A link ending in `:10`, `:10:5` or `#L10` selects line 10. Clicking a line number updates
the address; **Copy link** copies that address. Links without a line reference
open the beginning of the file.

Active repository links show the current worktree contents, including
uncommitted edits and non-ignored untracked files. The repository must be verified
for the session. Tracked files remain available even when an ignore rule matches
them. After archival, the viewer reads the recorded final commit
and displays its revision. A link is a live reference, so later edits can move
the referenced line. The viewer reports a missing line instead of selecting a
different one.

For repository links, untracked eligibility follows Git's standard excludes,
including repository ignore files, local exclusions and the configured global
ignore file.

Shared workspace links show current contents of tracked and non-ignored
untracked files. They can open documentation, the root
`AGENTS.md`, scripts and notes without a session registration. The configured
workspace must be the Git repository root. Files under `work/`, `archive/`,
`worktrees/` and `repos/` are excluded from this shared reader so session files
keep their session lookup and repository checks.

Session tracking links can open every regular file beneath the session's
`work/<slug>/` folder, including Git-ignored and unregistered files. Save files
there directly; no Git repository, worktree or live Codex connection is required.
After archival, the reader uses the preserved `archive/<slug>/` folder. The same
session-relative URLs continue to open the retained files after archive and
revive. Untracked project files outside this folder are unavailable after their
worktree is removed; the source viewer does not save them.

Paths are relative to the session tracking folder, such as `design.md` or
`reports/result.json`. Existing artifact declarations and links remain supported
without rewriting `portal.yml`. Labels are not displayed in Files and do not
control file access. Retained manifests still validate their captions and paths;
`name` remains a fallback when `label` is absent or blank. Repeated declarations
do not create duplicate file rows or expand the accessible root. This also
applies to the built-in `plan.md` and `state.md` entries.

While you replace `plan.md` in a working session, the session page stays
available. A link to the missing plan returns 404 until you restore the file.
Keep the plan in place for tracking validation and archival.

Older declarations and URLs starting with this session's `work/<slug>/` or
`archive/<slug>/` prefix resolve to the session-relative file only when the
literal nested file is missing and the session-relative file exists. An existing
literal nested file takes precedence; other access errors do not fall back.
Git metadata, symlinks, directories as files, special files and paths outside the
session root are unavailable, including through old preview or download routes.

`dev-session artifact add` is deprecated. It accepts its old arguments and
options, including `--expected-owner`, and prints:

> File registration is no longer needed. Session files appear automatically in Files.

It exits successfully without opening or changing the manifest, its labels,
receipts or session files. It does not require `--label` or a running conversation.

Text previews are limited to 512 KiB and 12,000 lines. Complete Markdown can use
a sanitized rendered preview, and PNG, JPEG, GIF and WebP images use their checked
media type. Raw shows the original text. SVG, HTML and scripts remain passive
source; they are never executed or embedded as active pages. Binary or limited
content shows a preview-unavailable notice while retaining Download within its
separate size limit.

The viewer route is `/files/<slug>?repository=<id>&path=<relative-path>#L10`,
or `/files/<slug>?artifact=<relative-path>#L10` for a session tracking file. The
repository ID is the same opaque ID used by repository review. The read-only
`GET /api/sessions/<slug>/file` endpoint accepts the same query parameters and
returns `path`, `repository` when applicable, `source`, the archived `revision`
when applicable, and a `content` object with the existing review preview fields.
Source values are `worktree`, `archive`, `artifact` and `archived-artifact`.
The `artifact` and `archived-artifact` values identify session tracking files,
including unregistered files. Session responses can also include an optional
`preview` object: `{kind: "markdown", html: "..."}` for sanitized Markdown, or
`{kind: "image", url: "/artifact-previews/<slug>/<path>"}` for a supported raster
image. The original `content` remains unchanged. Missing preview metadata falls
back to raw source. Preview and image URLs use the same confined session root.
Shared files use `/workspace-files?path=<relative-path>#L10` and
`GET /api/workspace/file?path=<relative-path>`. This endpoint returns the same
preview fields with `source: "workspace"` and no repository or revision. It
accepts exactly one `path` value and no other query parameters. The viewer labels
these files as current workspace contents; archived conversations still open
their current shared files rather than a historical version.
Existing URLs whose website path contains the absolute workspace file path
redirect to the viewer. The original conversation text remains unchanged.

**Files** has a directory tree on the left and the selected file on the right.
On narrow screens the panes stack. Opening the tab lists only immediate children
of the session tracking folder. Directories start collapsed; expanding one loads
its direct children. **Load more** appends the next page to that directory.
Empty directories remain visible. The tab does not show a total file count.
`#artifacts` opens Files too. Ordinary conversation refreshes do not scan files.

A plain click opens the file inline and keeps the conversation draft. Filename
links retain a real standalone viewer URL, so modifier-click, middle-click and
the browser's Open link in new tab action still work. Markdown and supported
images open in Preview; other text opens in Raw. The icon controls have tooltips
and accessible names for Raw/Preview, Copy and Download. Switching Raw/Preview
uses the already fetched content. Copy uses the complete original text, including
its line endings, and is unavailable for binary or limited previews. Download
remains a real link to the original bytes. Standalone file and line links open
the known path directly without listing any parent directory.

The panes scroll independently. Collapsing a directory retains its loaded rows
and selected file, removes queued reads and cancels in-flight reads for that
subtree. Leaving Files or hiding the page pauses directory reads. Returning
resumes only unfinished reads for still-expanded nodes. The browser allows at
most two directory requests at once and one per directory. Late cancelled
responses cannot replace rows, selected content or controls. This state lives
only in the page, without browser persistence or a server listing cache.

**Refresh** reloads page one of the root and expanded, loaded directories only.
It keeps old rows visible while loading fresh rows, keeps surviving directories
open, and invalidates continuation pages. Collapsed cached directories reload
when next expanded. If a protected directory read returns HTTP 401 or 403, Files
clears the directory's contents and any file selected within it. Temporary
directory failures keep the last listing. Refresh also rereads the selected
file. A path absent from a loaded page remains selected. If the file read
confirms the file is unavailable, Files clears its content and actions. A
temporary content failure keeps the last successful content with a notice.
Directory loading, retry and change notices appear beside the affected directory.
A changed directory keeps its old rows and offers **Reload directory** without
automatically restarting.

### Session directory API

`GET /api/sessions/<slug>/directory?path=` lists the root. A nonempty `path`
selects a canonical session-relative directory. The optional `cursor` continues
that directory's page; neither parameter may repeat, and other parameters are
rejected. Success returns:

```json
{"path":"reports","entries":[{"path":"reports/run","kind":"directory"},{"path":"reports/result.md","kind":"file"}],"nextCursor":null}
```

`entries` is always an array of direct children. `nextCursor` is null at the end.
Directories precede files; basenames compare case sensitively by UTF-8 bytes.
Each response contains at most 200 entries and 256 KiB, including its cursor,
envelope and final newline. Long paths can shorten a page. There is no total
count or client-adjustable page size. Symlinks, Git metadata and special files
are excluded; ignored and unregistered regular files remain accessible.
Opening, previewing or downloading independently rechecks the confined root.

Each page rescans only the requested directory in batches of 128 entries and
retains its smallest 201 eligible entries after the cursor in a bounded heap.
It does not read file contents or descend into children. Reads share the review
reader's four slots and four-second default deadline, including the slot wait.
Cancellation releases descriptors and slots. No descriptor or cursor registry
survives a request. Repeated pages trade immediate-directory scan time for
bounded memory and alphabetical order; very large directories can time out.

Cursors are strict versioned base64url JSON, capped at 4 KiB. They contain the
last basename/type and a SHA-256 binding to workspace, session, work/archive
root, directory and its device/inode/mtime/ctime generation. They do not repeat
the parent path. The binding detects scope and generation changes; it is not an
authorization token. Every read independently confines and validates the path.
The scanner compares directory generations before/after scanning and reopens
the confined path before return. This detects ordinary concurrent replacement
and changes, without promising an immutable filesystem snapshot.

Malformed inputs return HTTP 400. Changed directory generations or cursor
bindings return HTTP 409 with `code: "directory_changed"`. Missing or ineligible
directories return HTTP 404; timeouts and scan failures return HTTP 503. A failed
scan never publishes partial rows as a complete page. Responses use
`Cache-Control: no-store`.

The legacy `GET /api/sessions/<slug>/files` endpoint retains its recursive,
all-or-error contract for already-open older browsers: `{files: [{path: "..."}]}`,
limited to 5,000 files or 4 MiB. The new browser uses only `/directory` and reports
an unsupported or invalid response without falling back to recursive scanning.
Deploy the versioned browser assets with the paired backend. Directory browsing
stores no persisted state and uses the existing preview/download formats and
limits. Runtime package switches are forward-only; recovery uses a newer
corrective package, preserving files.

Downloads use `GET /api/sessions/<slug>/file/download` and
`GET /api/workspace/file/download` with the same query parameters and eligibility
checks as their preview endpoints. They return an attachment with an
`application/octet-stream` content type and a 10 MiB limit, independent of the
preview limit. Oversized downloads return HTTP 413. Archived repository downloads
read the recorded final Git object. No new file access is granted by downloading.

### Managed conversation attachments

The existing upload store owns the file bytes. A managed New request reserves
its original request ID and destination before claiming the selected draft.
Send retains the exact caption digest, ordered file IDs and rendered prompt in
its original delivery record. After a lost reply, the same authorized tab can
look up that record and its native receipt even if the payload is gone.

Before issuance, the portal verifies retained chunk hashes and compares each
file with the object visible through the original worker’s mount namespace.
The final checks reuse metadata from that proof. Moving or replacing a file
between upload and dispatch can hold the input. The receipt confirms submission
of a file reference. Evidence of a later tool read belongs to protected history.

Installed permission requires explicit file authority and a qualified producer
and reader for protected file-bearing turns. The existing clean-pair marker
does not qualify them. Upload, original delivery recovery and authenticated
content read have separate checks. Before enabling uploads, fence older catalog
writers that discard ready-file hashes and qualify a tool-read cycle under the
installed worker mounts. Ordinary uploads and text-only conversations retain
their existing contracts.

## Development cluster controls

Each cluster card shows its state and readiness above the services. Its toolbar
offers Start or Stop and Release when the provider supports them. Start uses the
existing cluster's saved topology and network with the provider's normal build
and boot behavior. Stop keeps its disks and configuration. Release stops the
cluster and deletes its persistent disks and cluster state after confirmation.
First-time cluster setup and maintenance recovery remain CLI operations.

Controls show elapsed progress and provider errors beside the toolbar. The page
refreshes cluster state without reloading or changing the selected service tab.
An admitted operation continues if the browser disconnects. After a failed or
lost response, check refreshed status before trying again; the portal never
automatically repeats a mutation. Busy or unavailable status disables controls.

Password fields contain a Reveal/Hide icon at the right edge. Copy sits beside
each input and aligns across rows. Passwords begin hidden, and copying works
while they are hidden.
Both icon controls have accessible names and keyboard support.

## Session resources and Team membership

The **Resources** sidebar entry opens **Clusters**, **Reservations** and
**Services** tabs. The Clusters tab provides cluster controls. The Reservations
tab lists held machines and waiting requests. Links ending in `#clusters`,
`#reservations` or `#services` open that tab; `#resources` opens Clusters. Back, Forward and reload retain the
selected child tab. Left/Right, Home and End move between resource tabs.

The sidebar shows separate counts for each resource kind:

- The cluster count includes confirmed owned clusters, including stopped
  clusters with retained state. An unavailable provider card does not prove cluster ownership.
- The reservation count includes distinct canonical machines held by this session,
  including retained review and recovery holds. Waiting requests, repository
  claims and released history do not contribute.
- The service count includes registered service IDs until their verified retirement,
  including exited, failed and uncertain launches.

A confirmed zero hides that kind's indicator. `?` means the count is unknown;
`~` marks a last known count, with its observation time in the tooltip. A stale
zero remains visible. Counts refresh while any session section is open. Reads
pause when the page is hidden. Reading resource status does not reset inactivity or perform cleanup.

On protected Snajpagent sessions with local resource sampling, **Resources**
shows estimates for local processes and visible scratch files. The panel
refreshes while visible. Byte totals use readable units and show the exact
byte count on hover.

**Team (N)** counts the lead plus all retained roster members except removed
members. Idle, creating, failed and archived members remain part of the team.
Utility watchers outside the roster do not contribute. A solo session shows
**Team (1)**; an unreadable roster shows an unknown or stale count. The count
updates with the Members table, including when an edit defers its refresh.
Sessions without a lead thread do not show Team.

### Temporary service status

The Services tab lists each registered service's label, lifecycle phase,
observed process state and observation time. Running reports process state;
check the application separately for readiness. The count comes from a returned,
validated registry projection. If systemd status cannot be checked for a service,
the count remains known and that row shows unknown state. Retired services appear
in a separate disclosure and do not contribute to the count.
Reading history does not probe or restart their former units.

The view has no service controls, preview links, proxy routes or logs. Its
public projection omits launch commands, working directories, environment,
unit names and cgroup paths. Use the [temporary service commands](dev-sessions.md#temporary-services)
for managed launches and explicit stops. Existing unregistered services do not
appear and are not inspected or adopted.

A cleanup failure identifies the pending archive or delete operation. Retry
that existing operation; reading the page never retries it. Failed refreshes,
including a helper deadline, retain the last accepted page and mark its count
stale, including a stale zero. An initial read failure shows unavailable status
and an unknown count. The CLI and portal read status separately; a successful CLI
command does not clear a portal refresh failure.

## Repository comparisons

On protected Snajpagent sessions, **Repositories** opens with the cards from
the same inventory as its sidebar count. Review details load once the panel
is visible. Reopening the panel keeps its cards in place while the page
checks for changes if the list has expired or the count has changed.

In an active session, **Local checkouts** shows which worktrees are on disk.
The **Repositories** total also includes branches the session keeps after you
remove a checkout. Expand **Branches without a local checkout** to find them.
When **Compare** is available, select it to reopen a saved comparison. Check
the base and head revisions before reviewing changes. A saved comparison can
predate the latest push.

**Staged changes** and **Unstaged changes** require a local checkout.

Visible repository cards load their histories independently, with at most two
history requests in progress. Off-screen cards load when they approach the viewport.
A failed unchanged history waits for **Refresh commits** or changed comparison
inputs instead of retrying on every status poll. Cancellation during navigation
resumes when the page becomes active again.

From a session, use [show-comparison](dev-sessions.md#check-the-repository-comparison)
to verify the base, head and first page of commits for a fresh branch card.

New views honor an [explicit review base](dev-sessions.md#select-a-repository-review-base)
when one is selected. Otherwise they keep automatic merge-base selection and the
saved-comparison fallback. The selected base is independent of the delivery branch.
Changing it leaves existing links and open comparisons at their original revisions.
State and history responses include an additive `comparisonVersion` so clients can
detect a changed base even when HEAD is unchanged; `head` remains available to
older clients. If comparison selection fails, state responses still return HEAD
and omit the version; history reports the comparison error. Older servers remain
usable with HEAD-based refreshes.

Timeouts, cancelled requests, missing or invalid bases, and comparison limits have
separate errors. Restoring required objects is an operator action; browsing does
not fetch them. A missing file blob can prevent its preview while leaving the
comparison's file list available.

The repository overview puts each card on its own row. The review controls
stay visible above **Local commits**. Its closed summary shows the commit count
and changed-file count for the complete frozen base/head comparison. History
and summary use separate requests, so **Compare** and commit navigation are
available while the summary loads. If the comparison is too large for totals,
check the review base. If the base goes back years, select the commit where
the work began and refresh the comparison. You can still browse commits and
use **Compare** when only the totals fail. The disclosure stays
open during status refreshes while the card is retained; a full page reload
closes it. Capture failures appear next to the actions even when history is
closed.

Committed comparisons enumerate tree metadata without reading every changed
blob. Exact-content renames are matched; moved files with edited content appear
as additions and deletions, with a notice in the comparison. Opening a file loads
its content and exact diff through the bounded request queue.

Line counts load automatically for overviews and every file header, including
collapsed files. A separate bounded numstat read uses the same frozen revisions
and rename policy. Overview and comparison requests share the counted-file cache;
concurrent requests for the same pair share one calculation. Pending counts are
distinct from binary files and zero changes. Incomplete line totals are omitted.
If counts fail, the comparison shows the error and **Retry line counts**; overview
totals can be retried with **Refresh commits**. Available counts survive a failed
or limited file preview.

A missing local blob or failed diff does not hide the file list. It can prevent
line totals from loading, while other file previews remain usable. Browsing never
fetches objects or starts maintenance. Required partial-clone content must be
made available separately. Per-command deadlines, output limits and the existing
5,000-file comparison limit still apply.

Old durable links to files use their original similarity-based ordering. When
an explicit file ID does not belong to the metadata view, the portal attempts
the historical ordering within the same deadline and no-fetch policy. It keeps
that representation in a separate transient snapshot; other open comparisons
remain unchanged. Such old links can still time out on large similarity searches.
Saved review descriptors and manifest formats are unchanged. A rollback can open
the same comparison revisions, but older portal code does not recognize file IDs
created by the metadata view.

History responses advertise `summaryDeferred: true`; clients read
`repository-summary` using the returned snapshot. Comparisons read per-file
counts and totals from `repository-counts` using their own snapshot. New browser
code also accepts older inline summaries. Older open pages need a refresh after
activation to load per-file counts automatically.


When a repository with an origin has workflow runs, its card shows a closed
**Workflows** disclosure with fixed Total, Queued, Running, Successful and Failed
counters. Total is the
number of runs returned for the exact selected revision, up to 100; it includes
skipped and neutral results. Queued includes requested, waiting and pending
runs. Failed includes cancelled and other unsuccessful terminal results,
including completed runs without a successful conclusion. Skipped and neutral
runs count only toward Total. Expanding the disclosure keeps each returned
run's original status, conclusion, workflow name and link. Its open state
survives refreshes of the same card and resets on a full page reload. A
successful empty lookup shows **Workflows · 0 total** without a disclosure.
All backends use the same status lookup. The portal displays the registered
cards immediately and adds workflow results once it verifies the revision.
For active branches the local and remote heads must match. The card shows
the push status and any origin error separately. A later nonempty result
starts a new closed disclosure.

If the comparison exceeds the review limit, the history header suggests
checking the review base. For a backport or release branch, [select the
commit where the work starts](dev-sessions.md#select-a-repository-review-base).

Successful comparison responses always include `files` as a JSON array. An
empty staged or unstaged snapshot, committed branch comparison, or commit diff
uses `files: []` with zero changed-file statistics and no preview. An empty
snapshot keeps its capture identity and supports recapture. The browser also
accepts `files: null` from an older portal generation as an empty list; other malformed
values and HTTP failures remain errors. Empty views issue no file-preview
requests. Unverified submodule identities remain separate from changed files.

An open comparison retains loaded file content and editors while the repository
card refreshes or the reader scrolls. Collapsing a file hides its editor without
discarding the loaded result. Changing the layout or file version may recreate
an editor from retained content. Closing or replacing the comparison releases
these results.

**Load all diffs** expands every listed file and uses the same bounded queue as
scroll loading: two concurrent requests with up to four files each. Progress
shows completed files and failures, and Retry repeats only failed files. Binary
and limited previews complete with metadata. Loading every diff can use more
browser memory; the existing per-file preview limits still apply. The browser's
native Find searches rendered CodeMirror content, which can virtualize lines
and hide unchanged regions, so it may miss text outside the visible diff.

A local checkout lets you capture **Staged changes** from HEAD to the index
and **Unstaged changes** from the index to working files, including non-ignored
untracked files. If a file changed in both layers, the index version appears
between them. Capturing changes does not stage or discard files. Snapshot links
last only while the portal process retains them and cannot be saved as durable
comparison IDs. An open snapshot keeps its captured content when the repository
changes; an expired link returns a conflict and must be recaptured. Archived
repositories show committed comparisons only. Untracked content can also be
opened directly in the source viewer while the verified worktree exists.

Before publishing, capture checks HEAD, index entries and bytes, non-ignored
untracked paths, and candidate file identities again. It refuses conflicts,
sparse or skip-worktree entries, unsafe paths, and special files. Split indexes
use Git's read-only expanded view; unsupported records fail rather than produce
a guessed comparison. The process keeps at most 32 snapshots, with 64 MiB of
admitted raw previews per snapshot and 256 MiB total. File previews remain
limited to 512 KiB and 12,000 lines per version; comparisons remain limited to
5,000 files. A working file over 512 KiB has frozen metadata and a **not
compared** notice, without an exact content diff or line count. The response
marks aggregate line counts incomplete. Unchanged large files are not opened
for preview. Candidate discovery uses read-only index stat records without
running configured clean filters; racy index timestamps remain candidates.
Staged gitlink changes retain their commit identities. Unstaged capture does
not inspect nested submodule worktrees. It lists each indexed gitlink's frozen
path, mode, and object ID separately, outside changed-file totals. The list
does not claim that a submodule is dirty.

Repository registrations can include `github: owner/name`. The GitHub origin
validates that value, builds HTTPS links, and loads the remote branch, exact
head, and workflow runs. If a GitHub lookup fails, local commits and diffs
remain available and the card shows the error. Without a GitHub registration,
local review remains available without external links or remote status.

Repository status JSON retains `github`, `githubError`, `compareUrl`,
`branchUrl`, and `actionsUrl`. It adds `origin`, `originError`, and `originLinks`;
history and comparison responses also include `origin` when available. The
manifest schemas, CLI registration flags, and saved review IDs remain unchanged.
Older portal versions can read the same manifests and saved comparisons. GitHub
is the only supported origin; there is no runtime origin URL or plugin setting.

## Conversation history in the portal

The Codex tab reads the newest 100 transcript items on first load for the lead,
team members and archived sessions. Moving upward within 200 pixels of the
transcript top loads one older page, including when the view cannot scroll any
farther. Another page requires another upward action. Items already on screen
retain their DOM nodes as new output arrives; loading older items keeps the
reader's scroll position. If more than one page arrives while a
browser is disconnected, the tab reads bounded pages until the new and retained
history meet. An active item that has moved out of the newest page is also
checked for its final update.
The portal uses codex-web's `createTranscriptHistory` and `readTranscriptPage`
browser helpers for merging pages and deciding when legacy fallback is allowed.

The browser uses `GET /api/sessions/<slug>/thread/page` for the lead and the
equivalent member conversation route for members. The existing `/thread` route
remains available to older browsers. The new browser uses it when paging is
explicitly unavailable, or when the page route is missing and an authorized
legacy read succeeds. Authorization failures, timeouts and invalid cursors
remain errors. A changed cursor keeps loaded messages visible while a fresh
bounded history repair checks their continuity.

In lead and member conversations, the composer shows the last confirmed model
and reasoning effort. The pencil icon opens a dialog with both selectors and **Save**
sends the pair together. Closing the dialog or pressing Escape discards edits.
An open dialog keeps its draft during polling and reconnects. Reloading starts
from the server-confirmed pair.

The Plan/Default switch sits with the attachment and Send controls on the left.
The model summary, pencil icon and Stop control sit on the right, centered
vertically within their row.

Model and reasoning settings can be saved during active, idle, interrupted and
unknown turn states. Native settings become defaults for the next turn; the
current turn continues with its original settings. Stopped or recovery-held
sessions save the choice without loading a thread. Explicit activation applies
it before queued messages or a saved goal can resume. Archived sessions remain
read-only. A failed or uncertain update keeps
the dialog open and rereads the thread. The controls never send a compensating
update automatically. Reads begun before a successful save cannot overwrite its
confirmed pair.

Browser refresh timings come from codex-web's `conversation/assets/refresh.js`.
That policy contains resource intervals, deadlines, retry backoff and notice
delays. Background refreshes keep the last values visible. Initial transcript
loading appears after 750 ms and manual older-history loading after 250 ms. Routine index
status loading is silent, and membership is published before optional repository,
activity and cluster enrichment. The additive `runningClustersKnown` display flag
distinguishes unknown counts from measured zero; older assets keep the integer `runningClusters` fallback.
An absent flag retains legacy numeric behavior. Unknown counts do not grant
controls or generate notifications. Refresh failures appear after 30 continuous visible seconds; returning to a hidden tab
or restoring a page starts a fresh grace period. Access errors and failures of
user actions appear immediately.

Hidden conversation tabs pause transcript, request, queue, timing, details, team
and provider reads. Returning to a tab starts fresh reads even if an old request
has not settled. Late results cannot replace the current view. A visible
protected chat checks the local clock every second. After a gap longer than
ten seconds, it replaces any pending transcript read and requests the latest
messages. The clock check makes no network requests during normal use.

Provider catalog
refreshes share one in-flight read. With typed pending invalidation, ordinary
transcript updates respect a 15-second interval after a successful pending read;
new questions, local responses and reconnection force a refresh. Older servers
keep the existing refresh behavior.

Team status unavailable marks stale peer-activity observations. A successful
HTTP response clears it only when the returned observations are fresh.

Instrumented non-streaming read responses include `X-Portal-Read` for correlation
and numeric `Server-Timing` stages. Timings cover the measured lookup, verification and details dependencies;
nested stages overlap. Limits-cache waits are measured separately. Admission and
native connection/write waits remain unmeasured. Slow or failed reads emit at most
one `portal_read` log record per second across the portal. These records contain
fixed lane/stage names, durations, status and cancellation category, without
session or native identifiers, paths, queries, request/response contents or error
text. Response timing ends when headers are written; the log total includes the
handler's completion. Temporary-service reads measure a `services` stage and add
fixed failure stage/outcome fields to the read trace. Service-reader failures can
also emit one `portal_service_read` record per second, independently of the
read-log limit (at most two records per second combined). Records contain fixed
stage/outcome values, elapsed time, exit code and stdout/stderr byte counts.
Helper failure records retain the actual producer context outcome before the
cache translates an error. For a shared producer, the correlation refers to the
request that started it, even if that request has stopped waiting; it does not
identify every waiter. Sampling can omit failures. Helper contents are not
logged.
These diagnostics do not change authority or time budgets.

Index snapshot warnings use the same grace period as failed HTTP refreshes,
including when the server successfully returns its last known state. Repeated
warnings do not restart the grace period. A healthy snapshot clears the warning.

User messages use the same sanitized Markdown renderer as assistant messages.
Attachment decoration runs before presentation, so generated file-reference
envelopes do not appear in the rendered message. Canonical message text and
receipt digests stay unchanged. Team assignments and reports have a distinct color
and identify the sender and recipient when available. **Messages** hides team
traffic; **Team** shows it;
**All** includes it; **Activity** shows other activity. Errors remain visible in
every view. Communication labels are presentation hints; they do not authenticate
identities or grant access.

When you stop following the transcript, **New output** tracks changes to visible
content under each filter, including streaming messages. Hidden entries,
timestamp updates and changes inside closed details do not trigger it; changes
to a visible summary do. Hidden updates leave an existing indicator intact.
Each filter keeps its scroll position and unread state.
Returning to the tail or selecting **New output** clears that view's indicator.
Initial history and older pages do not count as new output.

Message times come from recorded item timing when available. While metadata
loads, the portal keeps an exact time already observed for that entry. For a
new entry without an exact time, it leaves the time blank until enrichment
finishes or the shared 30-second visible grace period expires. A fallback based
on turn timing has a `~` prefix; its tooltip identifies it as approximate.
Exact times replace estimates as soon as they become available. Time and date
grouping use the same observation. Returning to a hidden page starts a fresh
grace period. Older servers without the metadata-loading signal display
available estimates immediately.

**Send**, **Steer now** and **Queue next** save the original message and
attachment IDs before clearing that draft. **Send** stays disabled until the
conversation handler is ready. You can then type, attach files and submit
the next message while an earlier request is pending. This tab dispatches one
request at a time in submission order, continuing after acceptance without
waiting for the turn to finish. The tab can retain up to 20 outstanding
submissions per conversation, including the active request. A full buffer or
unavailable browser storage keeps the current draft intact and reports an error
beside the composer.

Locally saved submissions show **Waiting to send**, then **Sending…** during
delivery. **Send** or **Steer now** starts an idle turn or steers the turn active
when the request reaches the server. **Queue next** keeps its native queue
delivery; accepted queued work appears under **Queued messages**. Native FIFO
and **Start next** still apply to that queue. The local dispatch order does not
promise a combined execution order across steers, queued turns and other clients.

For a new Codex message, the portal can reserve a message ID in advance and
send without reading the full conversation. If the portal can’t verify that
the ID is new, it checks history first.

When a Codex Send needs a history check, its receipt shows **Checking history
before sending…** while the check runs. You can still choose **Drop message**.
The check pauses if you go offline or switch away from the tab. After a
connection drop, the portal can resume the check automatically once the same
conversation is ready. A stopped check shows **Waiting to send** with
**Resume sending** when the current conversation allows it.

When the portal knows which action you chose, it shows that action separately
from the delivery status. If the confirmed action differs, **Requested** shows
your choice and **Confirmed** shows how the message reached the session.

The queue shows why the first message is waiting and how long this page
has seen it in the queue. Codex supplies no enqueue timestamp. Reloading
starts the displayed time over. The display follows the existing queue
refresh and has no effect on delivery.

When automatic delivery is enabled for the Snajpagent lead, the portal
saves plain messages when you choose **Send**. Some sessions also support
automatic delivery for **Steer now** and **Queue next**. **Steer now**
targets only the turn you selected. **Queue next** asks Snajpagent to
add the message to its queue.

When a lead is idle, you can attach files and choose **Send** as soon
as the files show **Ready**. You can do this while older messages load.

On a lead with uploads and automatic steering, you can attach files
to **Steer now**. Wait for the files to show **Ready**. The lead gets
references to the files and can open them with its tools. If that turn
ends first, the portal does not send the files to a later turn.
**Queue next** still requires text without files.

Use a current worker to inspect an image. Older Snajpagent builds can
stop publishing chat history after using `view_image`. For an existing
Full team, use **Update and restart** before inspecting the first image.
An update keeps earlier journal entries as they were.

Once the portal accepts a message, you can close the tab. The portal
forwards saved messages in order and continues after a restart if
automatic delivery is still enabled. To withdraw one message before
the portal starts forwarding it, choose **Drop message** on that message.

After recovery, a Snajpagent lead with automatic delivery accepts plain text
through **Send**. If the previous lead still has an unresolved delivery,
**Send** stays unavailable and your draft stays in the composer.

The status bar shows **Compacting context** while Codex or Snajpagent
summarizes the conversation. A failed turn can leave a message marked
**Accepted**. Check the last reply before asking the agent to continue.
If a Snajpagent goal stays active after a failure, pause it to let queued
messages through. You can resume the goal when the turn ends.

**Waiting for delivery** means the portal saved your message. **Accepted**
means the lead recorded it. If a turn is running, **Send** waits for it
to finish. Reloading the same tab keeps the queued message text. Other
tabs show only its status. If the reply to **Send** gets lost, the portal
checks the original receipt by ID while you still have access.
If a **Steer now** or **Queue next** request has no receipt, the tab asks
the portal to settle that ID. The portal returns an existing receipt or
records **Not sent**, which prevents a late request from delivering the
message. The text stays visible and the next message can proceed.
Choose **×** next to **Not sent** or **Message dropped** to hide the
notice in this tab. Your current draft stays in the composer.

For actions without automatic delivery and for earlier clients, the tab keeps
a preview until the message appears in the conversation or the queue. When
delivery is uncertain, the tab checks the original receipt while the conversation
is visible and access is current.
This includes messages with attachments, queue edits and removals, and
**Implement here**. **Check delivery**, where shown, checks the same receipt.

With tab-based delivery, a plain message waiting for the lead can stay in the
same tab across a reload. The tab can use a fresh
**Send** offer or an exact **Steer now** offer for the current turn, including
a turn started by a timer. If neither offer is available, the message waits.
If you chose **Steer now** for a specific turn, the message stays tied to that
turn.
Once an attempt has been submitted, it can be issued again only if the server
proves that the original attempt did not take effect and verifies a fresh offer.
Some saved actions require **Resume sending**.

With tab-based delivery, **Drop message** removes a waiting or unresolved
message from the tab's sending queue. A request the tab already submitted
can still arrive.

In Snajpagent, look under **Message delivery** to edit or remove messages in the
native queue. Earlier clients call this panel **Queued messages**. To start the
next message from the terminal, use `/next`. For a serving-only portal update, see
the [host guide](snajpagent-runtime-host.md#compatible-portal-serving).

In Codex, reloading the same tab retains submission order. A saved message that has not
been dispatched resumes automatically when the current conversation is ready.
The portal keeps its original action, ID, text, attachments and delivery mode.
If the portal needs more time to check history before sending, it can resume the
check automatically if the worker, turn, saved message and sending order
still match. Later messages keep their place.

If the portal loses the response to a Codex Send, the message shows
**Checking delivery**. When the conversation is available, the portal checks
whether Codex received the message and its attachments. Once it confirms
delivery, the portal sends the next message in this tab’s queue.
**Drop message** stops the checks in this tab and lets later messages
through. The original message may still arrive.
If the portal can no longer check delivery, it keeps the original message in
the queue. It won’t send another copy.

For older messages saved without an owner identifier, the portal can confirm
delivery from conversation history. **Retry original** uses the same ID, text
and attachments and may submit the message if the original did not go through.
An **Outcome unknown.** entry holds later messages, including revised wording,
until you resolve it, drop it or explicitly choose another copy. Codex may
still hold later messages until it resolves the original submission.
Uncertain entries cannot be edited or replaced with the draft. An uncertain
**Queue next** entry uses its original queue ID for retry and observation; it
offers no copy action.

You can also drop a waiting Send. The portal asks for confirmation before
dropping an unknown outcome because Codex may already have received it.
Dropping the message leaves any native work in place. Later entries keep their
order and the current draft stays intact. The next known unsent message can
continue once the conversation is ready. Execution holds still require an
explicit activation. A saved drop survives reload, including an interrupted
order update or a linked replacement copy. The receipt remains available for
delivery checks and stays out of future same-text retry matching. If storage
fails, restore browser storage and reload to finish any saved drop. Older
portal versions do not understand the drop marker and may show an uncertain
receipt again; it stays subject to their explicit recovery controls.

For Codex, **Not sent.** records confirmed non-submission. Where the receipt
offers **Retry original**, it uses the same ID, text and attachments. A lost
reply to that retry can make the outcome uncertain again. Older refusals that
omit retryability keep the existing manual retry action.

Automatic retries for **Implement here** and older unbound Send records require
a transient **Not sent.** failure marked retryable. The portal uses the original
ID, text and attachments. Delays increase from 250 ms to five seconds. Retries wait while the page is hidden or offline, settings are
being saved, or another submission or plan delivery is in progress. A buffered
message can retry only at the head. An older transient receipt outside the
buffer can retry only when the buffer is empty and idle. Unknown outcomes never
retry automatically. **Implement here** keeps its plan context and dedicated
delivery endpoint, with the same retry policy and busy checks. These retries
leave the current draft intact.

When the session's Pi worker supports steering, **Send** starts an idle turn.
During a turn, **Steer now** sends input to the active turn and **Queue next**
queues a follow-up. Each action saves the text, attachment IDs, delivery mode and
attempt ID before clearing the draft. Existing workers need a
[session upgrade](pi-runtime.md#upgrading-a-ready-session) to gain these controls
after a portal update.

Pi uses the same model and reasoning summary and settings dialog as Codex.
The summary shows the worker's confirmed model and reasoning level. You can
inspect settings while Pi is busy, but **Save** requires a fresh idle read with
no pending or unresolved input. The model list belongs to the selected
conversation and its current provider and account. Opening the dialog, editing
your choices or canceling changes nothing in Pi. A failed save keeps your choices
and checks the current settings once; it does not automatically save again.
Saved preferences do not replace the confirmed selection in the summary.

The Provider and limits panel uses the optional scoped provider read. It shows the current member's observed provider and saved account from the running worker's frozen configuration. Provider identity remains visible when usage is unsupported, unavailable or times out. Missing numeric values appear as "Not reported".

Pi reuses host usage metrics only when its native Responses endpoint matches one trusted host route and its stored literal API key matches that route's captured credential. The same captured token authorizes the metrics request; credential matching also precedes a cache hit. Unsupported credential forms and unmatched routes show unavailable usage without borrowing the globally selected Codex account. This read does not refresh authentication or provide Pi switch/reset actions.

Workers with checked-input support use the portal's durable inbox. The composer
saves the original request before submission. **Queued** appears after the portal
has committed the input, selected conversation, settings and policy, ordered file
references and original ID. The portal then owns delivery while the tab is closed
or offline. Its local acknowledgement does not wait for a Pi transcript, native
RPC or session runtime lock. Local metadata can initialize empty settings controls.
Sending compares the selection visible at the click with a fresh local observation.
A changed scope, mode or setting preserves the draft and requires checking the
selection.

Saved delivery statuses load independently of browser session storage. **Queued**
means portal-owned work waiting to dispatch; **Sending** means dispatch is in
progress. **Awaiting acceptance** means the native runtime has acknowledged
pending input. A confirmed native acceptance receipt removes the input from the
status list.
These states do not establish that the model has acted on the input. **Not sent**
retains the saved text for an explicit new submission. **Unconfirmed** checks only the original identity;
it never causes automatic native resend. Editing the draft while admission is in
flight preserves that revised draft. A lost admission reply recovers the original
immutable request through the inbox, without converting an uncertain legacy send.

Successful inputs stay out of the status list after reload, even when their
messages are outside loaded history. Delivery records and queued input remain
intact. Acceptance does not mean that the assistant has finished its turn.

The inbox admits up to 20 outstanding inputs per conversation. Native dispatch
preserves admission order; a natively pending follow-up may be passed by a later
steer. An unknown outcome blocks later dispatch until exact receipt proof or
explicit, owner-proved retirement permits progression. Retirement preserves the
original Unknown outcome and allows distinct later inputs; it never resends the
retired input. A bounded worker pool lets other conversations continue. Status
reads do not drive delivery. Retained workers without checked-input support keep
their legacy send and receipt routes; installing the portal alone does not
upgrade them. A missing or failed advertised operation cannot silently become a
legacy send.

A durable rejection before queue admission preserves the original refusal
identity so that request cannot be queued later. The browser can release that
matching saved attempt while keeping the draft and files for an explicit new
submission. A lost reply or an unproved error retains the original attempt for
recovery.

In the legacy send view, pending steers show **Steer pending**; follow-ups show
**Follow-up queued**.
A message becomes **Sent** after its original input appears in Pi's history and
its receipt confirms acceptance. This does not mean the turn has finished. A
later steer can pass an already queued follow-up. An **Outcome unknown.** entry still holds later dispatch.
**Check delivery** and background checks query the original ID without queueing
another input. Reload preserves the ID and files. The portal cannot edit or
cancel messages already in Pi's queue. **Drop message** removes a local pending
record; it does not cancel native work, and is unavailable after Pi confirms
queue admission.

A successful current transcript read keeps sending available while the event
stream reconnects. A failed read or changed conversation scope requires a fresh
read before delivery. Capturing a waiting message requests that read. Saved
messages that are known to be unsent continue automatically after readiness is
restored,
including after reloading the same tab. These pending messages are stored in
the browser; a closed tab cannot send them.

These browser-owned waiting and pending descriptions apply to the legacy route.
Once the durable inbox acknowledges the original request, the portal owns native
dispatch independently of browser polling and tab lifetime.

If Pi confirms that it did not accept a message and the refusal cannot be retried,
the message card says **Pi did not accept this message**. Edit its text and choose
**Send as new message** to save a new ID with the original files at the same queue
position. To change the files, use **Replace unsent with draft**. The portal never
retries the refused ID automatically or replaces it when you submit the same
draft. Unknown outcomes keep their original ID and reconciliation controls.
Older saved attempts without this confirmation keep **Retry original** to check
their original result.

A recognized validation rejection on this tab's fresh first request, such as an
unavailable attachment or oversized prompt, shows **Not sent** with different
recovery controls. **Retry unsent** uses a new ID with the receipt's text and
original attachment IDs; you can edit that text in the receipt. To change files,
update the text and files in the main composer, then choose
**Replace unsent with draft** on the failed first entry. This saves a new ID with
the current selection and original Send or Queue next action at the same position,
then clears that draft. A failed save keeps
the draft intact. **Drop message** abandons a rejected Send entry. **Discard unsent** does the
same for a rejected Queue next entry. The same validation error during recovery of an uncertain ID does
not establish that its earlier request was unsent.

When an uncertain Send or Steer receipt offers **Send another copy…**, the
portal first waits for reconciliation of the original ID. If delivery is still unknown, it asks you to
confirm that the original might still arrive. If the check confirms delivery
or proves the message was not sent, the portal uses that result without
creating a copy. The copy gets a new saved ID and retains the original unknown
receipt and its replacement link. It replaces the original
at the head of the buffer; a copy of an older receipt outside the buffer joins
the tail. Later waiting entries keep their order. Repeated recovery and reload
reuse that saved replacement ID. Use **Retry original** to recover an uncertain
copy. A copy still linked from its original receipt cannot create another copy.
The draft and its attachments stay intact. The portal saves both receipts, their
link and dispatch order before sending the copy. Inconsistent records stop
dispatch and show an error. Older receipts outside the buffer do not automatically
hold new submissions. Their retries and copies still allow only one request at
a time in this tab.

If delivery is confirmed but its status could not be saved in the browser,
**Retry saving** saves that status without resending the message. Keep saved
receipts, replacement links and dispatch order when recovering pending work;
an older browser cannot be assumed to understand every pending dispatch state.

Once the transcript or an accepted receipt confirms delivery, a later HTTP
failure does not change that confirmed state. A successful newer send or queue
submission clears the composer's previous error. Earlier uncertain receipts
remain visible independently. Late responses from an older operation cannot
restore a stale composer error. Sending revised wording creates a separate
attempt and does not resolve the earlier one. Capturing a waiting message is not
successful delivery and does not clear that error.

Admitted sends finish and record their receipts even if the browser disconnects,
within the existing operation deadline and server shutdown. A lost reply can
still leave delivery uncertain; absence from history does not make automatic
resending safe. Delivery failures appear beside the composer without a browser
alert, and uncertain delivery alone does not mark the service unavailable.

A late response or transcript acknowledgment never clears a newer draft, even
if its text is identical. After acceptance, sending the same text again creates
a new message. For receipts outside the dispatch buffer, the small **×** hides
the receipt across reloads while retaining its recovery identity; browser
storage must save that dismissal first.

Successful legacy history fallback is silent. History notices and manual retry
controls occupy normal layout space above the transcript.
Automatic history repair retries with capped backoff without loading banners.
A manual older-page failure offers Retry for that page. Expired cursors trigger
reconnection and a check of retained history. Servers without paging keep the
existing legacy behavior.

Requests, queued messages, activity timing, session details and index status
refresh separately from the transcript. A slow queue reconciliation does not
delay the first conversation page. Verified idle sessions can display recorded
timing while execution remains paused. These activity reads do not resume the
native conversation or release its recovery hold. Unavailable or failed recovery
still stops timing reads. Failed refreshes retain their last result;
request and queue warnings offer Retry after the shared grace period. Routine
queue checks stay silent during initial load, background refresh,
reconnection or manual Retry. The last confirmed queue stays visible while a
read is pending or fails. Before the first successful read, the portal does not
assert that the queue is empty. The warning grace starts with the first failed
read; access errors and manual Retry failures appear immediately. A warning
stays visible during Retry until a successful read clears it. These read notices
are separate from submission receipts and queue mutation errors.

Transcript receipt retirement requires positive server evidence across all
retained pages, including automatically loaded older messages. While the server
checks conversation metadata, the mode buttons retain the conversation's last
confirmed selection and remain usable. Before the first
confirmation, "Checking mode…" appears after the shared initial-loading delay.
Mode refresh failures use the shared warning grace and keep the confirmed
selection visible. A different thread starts without a retained selection.
Plan actions stay hidden until fresh metadata identifies the mode. The tab
retries metadata reads with backoff. Activity reads have a five-second budget
while active and a thirty-second budget while idle; focus and reconnection prompt
a fresh read.

### Optional queue reminders

To try reminders, set `DEV_WORKSPACE_QUEUE_NOTICE_THREADS` in the workspace
portal service environment to a space-separated list of up to 16 exact
Codex lead thread UUIDs and restart the portal. The default is empty.
An invalid list disables reminders. Changes of provider that replace the
thread, new sessions and forks need their own selection. Removing the
setting and restarting stops new reminders. Team reporting and automatic
goal preferences are independent of this setting.

The portal watches the selected leads even with the browser closed.
After two minutes with the same managed **Queue next** message first in
line during the same active turn, the portal can ask the lead to finish
its current unit and yield if safe. The timer starts on observation,
including after a portal restart. A brief disconnection preserves the timer
if the same head and turn are still present. The request can still wait for tools,
approval or work that has no safe continuation. **Steer now** remains
available for immediate direction. A reminder receipt says nothing about
when the queued message reached the model. Check its original client ID
in native turn history to confirm consumption.

Before rollback, let the current package reconcile uncertain deliveries
while the original turn and queue are still eligible. Remove the setting
and restart the portal before switching packages. This also stops retries.
Preserve the [reminder store](../portal/internal/agentbackend/README.md#queue-reminders)
and its migration files. An unresolved reminder can safely stay unknown.
It carries no user input and cannot prevent normal delivery. Never replay
it manually. If re-enabled, the original package can check the same receipt
while that turn and queue are still eligible.

### Protected original-lead conversation

The installed portal leaves this read-only view disabled unless it can
verify the selected application, its exact native executable and the
original worker. The portal can still read retained receipts with New
actions disabled.

The Work list checks who owns the session without opening the transcript.
Opening the original lead's page grants access for the current workspace
audience. The grant covers a specific receipt, privacy setting, session
incarnation and owner. Tabs can share a grant. The portal keeps up to
eight grants for original leads and retires a grant when it replaces it.
After a portal restart or grant eviction, an open tab can request a fresh
landing in the background. It resumes when the landing confirms the same
owner, team and permissions. The landing marker compares identities and
permissions. Every protected operation still requires its current scope.

The page requests only the newest page of the conversation, which shows
the first input and the completed answer. Each read requires a current
grant and the original worker in the ready state. A transient read failure
retries on the existing refresh schedule. While the portal reconnects, you
can still read the messages on screen. When it verifies the same
conversation, it replaces them with the latest messages. It clears them if
access is denied or the conversation changes. Scope retirement discards
offers from earlier reads. A successful
reconnect keeps the selected member and section, draft text and staged
attachments in the same tab. Pending messages keep their existing delivery
checks.

If workers restart while the tab is open, the portal shows **Updating
Snajpagent** and pauses the composer. This also applies when you start
the update from another tab or the command line. When the same session needs
new controls, the tab reloads the
session and restores saved text drafts for matching recipients. The old
page cannot use the new worker's permissions. If access is denied, the
session has changed or the tab cannot safely save your work, the page
stays on hold.

When you return to a background tab, the protected conversation keeps its
visible messages, queue and draft while it refreshes. The chat requests
new messages and activity before refreshing background information.
If you were following
the latest messages, the view stays at the bottom. If you scroll up while
the refresh is pending, the view keeps that position. Actions wait for fresh
proof that they are available.

The portal keeps the grant and journal pinned until it flushes the
HTTP/1.x response. A successful flush confirms a write to the local
connection. It cannot confirm delivery to the browser.

When plan approval is available, choose **Use latest answer as plan** to
review the latest verified final answer. To start work in the current session,
choose **Implement here**. To start in a new session, choose **New session…**,
review the details and select **Create session**. A newer final answer clears
your selection, even if the wording is identical. If an **Implement here** reply
is lost, the tab checks that attempt when the same conversation is available.

## Session goals

Supported Codex lead conversations show one goal row above the composer. Long objectives
are shortened to fit; select the row to read the full text, status, token usage and
budget. An absent goal reserves no row. A failed refresh keeps the last confirmed
goal with an unavailable warning. Pi conversations do not expose goal controls.

In a Snajpagent lead conversation, open **Goals** to see each unfinished
goal’s objective, status, token usage, budget and time. For a blocked goal,
**Blocker** and **Waiting for** explain what the agent recorded when it
stopped. The lead can still be working on other requests. Once the lead is
idle, choose **Resume** beside the goal you want to continue. The portal
checks that goal again and tells you if it can’t confirm the change.

When the conversation is idle and has no goal, select **Set goal** beside **Queue
next** to enter an objective and optional token budget. **Save** creates the goal
and can start the lead’s goal work; opening the form does not start work.

**Manage goals automatically** in **Settings → Automation** lets the lead create
and update a goal for work you request in chat. Change the setting while the conversation
is idle. Changing it does not start work. A pending change shows your requested
setting, which is not yet in effect. Select **Retry change** to apply it after
checking the current setting. Existing goals remain visible when automatic goals
are off.

When created in the portal, new Codex sessions, forks and sessions started from a
plan offer this choice before creation. New forms start with it on. Existing
sessions keep their saved setting, and older saved requests without this choice
stay off.

**Edit** changes the objective and optional token budget while the thread is idle.
Objectives can contain up to 4,000 Unicode characters. An unchanged budget stays
unchanged. Choose **Default (recommended)** to use the configured limit, or no
budget if none is configured. Choose **Custom** to enter a token budget for the
lead’s goal work; team members’ usage is excluded. In an existing goal, choosing
**Default** replaces the current budget with the configured default. The dialog
keeps an open draft during refreshes. If the goal
changes elsewhere, review the current goal and draft before saving again. An
uncertain save rereads the goal and retains the draft without repeating the write.

**Pause** prevents future goal continuation and leaves the current turn running.
**Resume** requests active status; a native usage or budget limit can keep the goal
limited. **Clear** removes the goal after confirmation and leaves current work
running. **Stop** pauses goal continuation before interrupting the current turn.
If either step is unconfirmed, the action notice describes the partial outcome.
Stop is also available for an idle thread with an active goal.

Usage belongs to the lead's native thread and excludes separately created team
members. At the token budget, the agent is asked to wrap up; it may use more
tokens. Recorded time is not a deadline. Reading the goal, reloading the page and
reconnecting do not activate a paused or unloaded conversation.

## Automatic turn retries

Automatic retries start enabled for managed lead conversations and
ready team members. Native child threads are excluded. Only new failures after
enrollment qualify; installing the feature does not restart an already-failed
task.

When session retry policy is available, **Settings → Automation** contains separate switches for
capacity and cybersecurity errors. Both apply to the lead and all current and
future retained team members. The conversation notice shows the current or
latest retry chain. Retry now accelerates a scheduled attempt; Stop retrying
stops that chain without changing the session preferences. Dismiss hides only
that result in this browser. The notice appears inside the conversation viewport
and leaves no space when hidden.

On first use, an existing opt-out on the lead or any retained member turns both
session switches off. Later changes apply to all retained members, including
members added afterward. Enabling consumes an already-failed turn; an unchanged
independent active turn may qualify if it fails later. Turning a switch off and
on does not restart a stopped or uncertain chain. Preference changes wait for
temporary session activity within a 30-second request budget; polling does not
reserve exclusive access.

Confirmed retry starts count accepted automatic submissions. A possibly
submitted attempt appears separately. If confirmed-start evidence is incomplete,
the count is partial or unavailable. Terminal results keep their elapsed time
fixed. Retry preferences
and activity metadata are optional: an unavailable record may hold automation,
but Send, Queue, Implement plan and team delivery retain their normal admission
and exact receipt recovery.

A terminal capacity error retries after 15, 30, 60, 120, 240 and 300 seconds,
then every 300 seconds until cancelled. Each interval adds up to 10% positive
jitter, limited to three seconds and a total interval of 300 seconds. A native
cybersecurity turn error retries immediately, with at most 30 possible automatic
submissions per conversation in five minutes. Exhaustion leaves the turn failed
for manual action; expiration of the window does not rearm it.

Sending a message does not wait for automatic-retry history checks. Long active
turns can retain outstanding message evidence without a fixed message-count limit.
A confirmed delivery stays confirmed even if its automatic-retry evidence cannot
be updated. The retry notice can show that verification is still waiting while
you continue manually.

The retry starts a visible continuation in the saved conversation:

> Continue the interrupted task from the saved conversation. Inspect the current state before repeating actions.

It preserves the failed turn and its results. It does not replay the original
request or tool calls. Retries require proof of the original model, effort,
provider, mode and authorized execution binding. Missing proof leaves the task
for manual continuation. Queue work and recovery holds take precedence.

The native thread must remain loaded, with the exact failed turn still current
and no active work or pending requests. Codex 0.163.0 can report `systemError`
after a terminal failure until another turn starts. Retry accepts this loaded
status as well as `idle`; the status alone does not make a failure eligible.
The server still verifies the error code, settings, queue, submission ledger
and managed admission. It never resumes a cold thread or clears native error
state to make a retry possible.

New input, settings changes, conversation Stop and session Stop cancel pending retries.
A cancellation after dispatch keeps checking whether that request started; it
cannot undo an accepted continuation. Use the conversation's Stop control to
interrupt a running turn.

The server schedules work while the browser is closed. The optional activity
notice displays server-reported retry counts, elapsed time and status. It marks
partial or unavailable evidence. The browser never submits a timed retry.
Transport errors, native intermediate retries, ordinary assistant refusals and
unrecognized failure codes do not start an automatic chain. The
[recovery guide](turn-retry-recovery.md) documents persistence, admission,
settings provenance and compatible package recovery.

The execution guarantee applies to managed portal, CLI and retained-team writers
that share the runtime's admission locks. A managed manual send or queue admission
that wins the lock cancels or supersedes the pending retry. If automatic dispatch
owns the lock, manual input waits until dispatch and receipt handling finish. An
unknown automatic outcome keeps new input held until exact reconciliation. Explicit
manual input can still steer active work. In Codex 0.163.0, public `turn/start` can
implicitly steer an active regular turn and apply persistent settings. It has no
atomic compare-and-start operation. Independent direct native writers bypass the
managed locks and remain outside this guarantee. An observed settings or input
mismatch leaves the failure for manual continuation.

## Session recovery after runtime loss

The portal restores access to previously running sessions when tmux runtime
state is lost. It keeps the exact root thread and saved conversation. Native
threads remain unloaded until Send, Continue, queue Start, or a team assignment
explicitly activates the addressed thread. Cold history, pending-request and
queue reads do not subscribe to native events or refresh thread instructions.
Saved active goals and queues therefore remain dormant. A portal-only restart
preserves execution permission when the App Server socket generation matches.

The session page distinguishes execution permission from saved work. A restored
thread with verified inactive native execution, no queued messages and no active
goal opens without a recovery notice, even if its old notice was never dismissed.
Reading the page does not load the thread or grant execution permission. Actual
queued work, an active goal or current interrupted execution keeps its recovery
choice. When the portal cannot verify the state, it explains what blocked the check.
A historical failed or interrupted turn alone does not require continuation.

Terminal restoration verifies the exact retained root and team, their projects,
creation and lifecycle records, and runtime authority. It leaves execution held
and preserves unresolved message receipts. Auxiliary conversations in the same
directory and unloaded team members do not prevent access to the session.
Restoration never loads a conversation, resends input, or archives history.

Inactivity observation and archival additionally require resolved submissions
and complete conversation discovery across every model provider. These checks
remain separate from terminal restoration because unresolved input must remain
accessible for recovery. Continue and message delivery retain their own original
request, settings and submission checks.

Continue reuses one durable decision across retries, including requests from
another browser. It activates an existing queue or active goal; when neither
exists it queues one visible continuation prompt. The notice's X hides that
choice without executing anything. Dismissal survives reloads and portal-only
restarts; a later restoration with actual saved work gets a fresh notice.

Fresh Send can activate an otherwise idle held conversation, including one in a
complete or abandoned session that is still open. Sending does not change the
session's lifecycle. Implement plan requires an active session.
The runtime excludes other managed writers, verifies the exact managed terminal
pane is stopped or at its shell, and checks native inactivity, an empty queue
and no active goal before loading. Older queued work or an active goal produces
an inline refusal before adding or sending the new input. Drafts, attachments
and original attempt IDs are retained. Restoring a local waiting message does
not activate a held session. An explicit action must release the hold before
eligible pending messages can continue.

Model, reasoning effort and collaboration mode can be selected while held.
The runtime loads the empty thread, applies and confirms the chosen mode, then
sends the exact prepared input. Execution permission is published only after
its accepted receipt. A failed activation keeps the hold and request/mode/socket
binding in the existing private deferred-settings record; other managed
assignments, Continue and queue Start refuse until the original is recovered.
Unknown outcomes use receipt recovery without replay. An accepted receipt from
an older socket generation never grants permission in a new generation.

Notice preferences remain separate private thread records bound to the retained
session incarnation, terminal identity and App Server socket generation. Recovery
and roster schemas are unchanged. The deferred settings fields are additive;
older packages ignore the mode/request binding and do not provide its ordering
guarantee. Recover a pending original input with a compatible package before
selecting a package that does not enforce this binding.

Private schema-1 recovery files live under
`$DEV_WORKSPACES_STATE/session-recovery/<workspace-sha256>/<slug>.json`.
They bind the canonical workspace, slug, root and socket, automatic restoration
intent, continuation receipt, and active thread IDs. Execution permission
applies only to the socket's boot ID, device, inode and creation timestamp.
Writers use a private interprocess lock and an atomic, synced replacement;
invalid or mismatched records refuse recovery. The canonical
`dev-session resume` command owns terminal creation and existing lifecycle,
generation and identity locks. Automatic restoration has two concurrent slots.
Timeouts or a missing socket may retry; identity and lifecycle refusals remain
visible for manual Retry after repair.

All portal, CLI, provider and observation clients share a transactional SQLite
submission store at `$DEV_WORKSPACES_STATE/submissions/<socket-path-sha256>.sqlite`.
The first access imports the persistent schema-3 JSON ledger, or its older
socket-adjacent fallback, under the predecessor locks. It retains private backups
and fences both JSON paths before accepting database writes. Interrupted import
publication resumes on retry. Archive recovery exports one thread through the
client API and preserves the existing held-prompt format.

The runtime contract declares `submissionStoreSchema: 1` and
`submissionStorePolicy: 1`. Once a database or its sidecars exist, package
transitions require both capabilities. Stop predecessor application writers
through the coordinated profile transition before migration; native turns can
continue running. Recover forward with a compatible package. Do not restore a
JSON backup over newer submission records. The generic
[storage guide](https://github.com/aither64/codex-web/blob/master/docs/submission-storage.md)
owns import and delivery semantics.

Slow or failed delivery stages appear in the portal journal with the stage,
thread, browser attempt ID and duration. They contain no prompt text or options.
`DEV_WORKSPACE_DELIVERY_TRACE=1` logs every stage for a controlled diagnostic run.

The runtime contract declares `sessionRecoveryPolicy: 1`. Once recovery records
or persistent receipts exist, normal package switches refuse a target without
that policy. Recover forward with a compatible package. Historical package
commands do not enforce the new gate and are outside the supported rollback
procedure. Workspace manifests, lifecycle journals, team rosters and native
rollouts retain their existing formats.

On the first upgrade, the portal seeds intent only from an exact verified live
terminal and records which root or ready member threads are already loaded.
Stopped sessions remain stopped. Deploy the complete application composition
and matching host substrate before relying on restoration. Existing enabled
user services and user lingering provide boot startup; recovery runs after the
portal has its configured native endpoint. Verify restart behavior with private
native and terminal fixtures, rather than rebooting an occupied development host.

Existing browser and activity subscriptions check the recovery permission before
every implicit native resume, including after a connection loss. A new App Server
socket generation holds those subscriptions until explicit activation. Restarting
only the portal keeps the permission for the unchanged native socket.

Observation distinguishes exact saved queue receipts from unknown submissions.
Verified queued work permits terminal restoration and remains a busy condition
for archival. Continue retires its decision after successful activation; a new
socket generation or explicit stop also clears a pending decision. A lost
activation response retains the same receipt for retry.

Native connection failures and request deadlines cross the helper boundary as
`transport_unavailable` observations or exit status 75. Busy session or creation
locks during `dev-session resume` also return exit status 75. The recovery coordinator
retries them after its backoff. If the runtime becomes ready meanwhile, the next
recovery sweep clears the temporary error after verifying the current runtime
and session identity. Clearing the error does not release held work or change
original message receipts. Identity, lifecycle and malformed-state refusals
require explicit Retry after repair.

### Retained managed Snajpagent Send after provider failure

The paired reader can qualify an explicit ordinary Submit on an original
fixed gateway Full team after a settled provider failure. The portal checks
the prior Direct input at the exact idle journal boundary and accounts for
the intervening controller generations. When this offer is available, click
**Send** in the composer to submit a new plain message. Concurrent native
work can cause the message to join a current turn or enter the native queue.

The portal retains the ordinary receipt and reports the recorded outcome.
After a lost response, the same authorized tab checks the original request.
A matching predecessor and input proof also qualify the new input for
protected History. A deployment that disables fresh ordinary issuance must
keep readers compatible with existing ordinary receipts.

### Managed Snajpagent after a host reboot

The portal checks active managed Snajpagent sessions during its startup recovery
sweep. Opening a session page is a read. Recovery requires the same selected
application package, a matched host helper and a settled journal for each
retained writer. A missing proof or unresolved effect keeps the session held
with its original records.

A successful recovery keeps the session URL, conversations and file claims.
For a fixed Full team, the portal restores the existing room after checking
all replacement workers. Saved work stays in the original journals, and new
input uses the normal Send action.

[Host admission and package requirements](snajpagent-runtime-host.md#same-package-admission-after-a-host-reboot)

## User-profile state

The default paths are:

- registry: `~/.config/dev-workspaces/registry.json`;
- installed profile and retained Codex roots:
  `~/.local/state/dev-workspaces/`;
- private native state: `~/.local/state/dev-workspaces/codex-homes/<name>/`;
- per-workspace sockets and runtime authority:
  `$XDG_RUNTIME_DIR/dev-workspaces/<name>/`;
- router socket: `/run/dev-workspaces/router.sock`.

Each registered workspace owns its Codex home independently of stock CLI
`~/.codex`. The native server, naming child, provider transitions, terminal
clients and recovery helpers select that home explicitly. SQLite storage and
logs are pinned below it, including CLI configuration overrides: setting only
`CODEX_HOME` cannot override an existing `sqlite_home` configuration. Managed
terminal commands select their home without changing ordinary shell defaults.
Packaged skills are installed in each workspace home as well as the CLI skill
directory; account login and mutable configuration remain independent.

A fresh workspace initializes private storage. A workspace with retained active
or archived conversations refuses to start without its native database and
rollouts. Moving an existing shared home requires an offline operational
migration that preserves native relationships, history and portal submission
receipts. There is no automatic fallback to shared CLI state or installed
migration command. Preserve the original data and recover a migrated deployment
forward; selecting an older shared-home package is not a supported rollback.

The native launch marker records home, SQLite and log paths. A marker predating
this storage identity requires the ordinary idle restart; changing the storage
identity cannot preserve a daemon still writing the previous home.

Profile switches are forward-only. `workspace-host rollback` refuses to select
an older package; recover by repeating the same switch or selecting a newer
package. Commands waiting on a transition lock reject a generation change and
must be run again.

Portal initialization waits for shared transition admission before reconciling
creation records. SIGTERM cancels that wait, so a profile switch can stop a
portal that has not begun serving HTTP. After initialization, normal shutdown
parks archive preparation before canceling operational workers.

Profile activation also refreshes existing systemd instance and enablement links
that point into older dev-workspace packages. They follow the stable profile or
local unit template, so collecting an older package does not shadow the current
template with a broken instance. Disabled services remain disabled, and custom
unit files or links are preserved.

### Registered-service package compatibility

Package preparation and candidate activation both validate retained service
registration and cleanup state using the lifecycle owner's read-only validator.
Unfinished service cleanup blocks a package change until its original archive
or delete operation is retried. Every retained registration requires matching
`sessionServicesStateSchema = 1` and `sessionServicesLifecyclePolicy = 1`,
including initializing, empty and fully retired registrations and archived
sessions. Missing or corrupt expected state refuses the transition; it is never
replaced with an empty registry.

Stopping services or archiving a session does not remove this requirement.
Packages without these capabilities are refused because deleting a session with
an older executor can leave its registration metadata behind. A separately
authorized delete through a capable package moves the cleanup evidence into the
existing private removal recovery and clears the active registration. Completing
that ordinary delete removes the registration's compatibility requirement.
Sessions without registration records add no requirement; existing unregistered
services remain excluded.

A compatible package change leaves registered services running and does not
restart retired services. Waiting commands retain the ordinary generation check
after locking. Recover forward with a compatible package when a candidate cannot
read retained state; preserve the original
[cleanup recovery](session-archive-recovery.md#registered-temporary-service-cleanup).

The portal recognizes the service-cleanup prelude as an unfinished archive or
delete. Once its same-ID ordinary journal exists, that journal supplies the
primary phase and immutable proof. A receipt can move from archive prelude to
ordinary journal once, after checking the accepted target, root, mode and
operation ID. Later journal evidence changes still refuse. This keeps existing
archive, delete, revival and committed-head recovery proofs unchanged.

### Switching while Codex threads are active

The candidate and each running workspace's launch package must publish the
same `livePackageSwitchPolicy` as the executing host. Switching while threads
are active also requires the same native Codex executable, launch policy,
launch arguments, and native child-thread capacity as each running workspace's
launch marker. Compatible reporting policies permit the
package-dependent MCP executable path to change: both complete invocations must validate against their
own package and the same workspace, state root, profile and tool policy. The
retained reporting process under live-package policy 5 forwards each tool call
and its native caller metadata to the selected profile. Discovery stays with
the launch helper. Other argument changes still require a restart. Catalog defaults, portal code,
session tools and package paths alone do not require a Codex restart. The host refreshes
registration inventory and restarts the portal and router; Codex, tmux and
managed terminal clients keep running. Browser clients reconnect to the portal.

The immutable launch marker continues to describe the package and catalog that
actually started Codex. Inventory describes the selected package. Neither a
catalog update nor a live switch rewrites launch provenance. Existing rosters
keep their saved settings; newly selected presets and members use the selected
catalog.

A paired viewer that offers Codex subscription Daybreak Blue supplies the
preset policy for New and for its public CLI. Keep the team catalog, provider
configuration and launch helpers on the registered runtime. To withdraw the
offer during a portal-only reconnect, keep a compatible viewer and inventory
reader while saved requests are pending.

For direct Snajpagent starts, the paired primary writer supplies its
schema 3 policy to both New and Start. Earlier primary writers use the
profile's model. Install the separate role menu before selecting a writer
that offers mapped models. Keep both menus for retained work. An explicit
empty provider fallback policy on the viewer stops fresh automatic switches.
The registered runtime still owns recovery for pending operations.

Before selecting a paired viewer that offers or withdraws Blue, run the
candidate's inventory command under the release lock. Use the exact reviewed
viewer output, the selected runtime, and every registered workspace root.
Pass the original runtime as both Pi package arguments.

```sh
"$viewer/bin/workspace-portal" pi-team-preflight \
  --state-root "$state_root" \
  --source-package "$runtime" --target-package "$runtime" \
  --paired-workspace-name "$workspace_name" \
  --paired-workspace-root "$workspace_root" \
  --workspace "$workspace_root"
```

Add one `--workspace` argument for each other registered root. The command
reads the viewer's marker for pending Codex requests in the named workspace
and checks the primary writer for mapped Snajpagent requests. It uses
the original runtime for Pi. A viewer with `offerCodex: false`
can read saved Blue requests. If the inventory refuses the candidate,
keep the current selection until a compatible viewer passes.

Reporting policy 4 validates Pi and Codex rosters with their respective readers
before resolving a Codex caller. Adopting policy 4 from policy 3 requires ordinary
daemon reconciliation when the workspace is idle. Busy workspaces retain their
current daemon and launch marker. Retained policy-1/2/3 invocations remain
supported. Later policy-4 package-path changes preserve the existing equivalence
optimization when authorities, tools and native caller contracts match. No
roster, grant, message or receipt migration is required.

Live-package policy 4 also resolves session communication through the current lead
after a provider switch. Its tool arguments remain unchanged, but live-package
policies 3 and 4 require separate helper launches. The ordinary transition replaces the
helper through idle reconciliation or managed maintenance. Live-package policy
4 ties automatic goal calls to the launch package. Policy 5 allows compatible
profile changes with goals enabled. See [workspace updates](workspace-updates.md)
and
[communication recovery](session-communication-upgrade.md#current-leads-after-provider-switches).

`livePackageSwitchPolicy = 2` requires one ordinary daemon/helper cutover from
policy 1, even with the same native executable and reporting-policy-3 arguments.
The MCP helper keeps its compiled tool schema and acknowledgement decoder, so a
package-path change alone cannot replace it. The restarted helper decodes native
and runtime-CI `monitor_operation` acknowledgements.
That observer cutover retains reporting policy 3; exact retained
reporting-policy-1/2/3 proofs and native schema-1 operations remain readable. A
launch marker from policy 1 cannot prove that the new helper is running. Only the actual restart records policy-2 launch
provenance. Later compatible policy-2 package updates may switch live again.

Updating from `livePackageSwitchPolicy = 2` to policy 3 requires a managed
daemon restart. The new helper advertises `local` and `ci` source kinds, checks
current lead ownership against the complete inventory, and distinguishes invalid
starts from requests it dispatched but could not confirm. Updating the selected
CLI cannot change these checks in a running older helper. Reporting policy 4
and the retained operation and journal formats are unchanged. A policy-2 launch
marker does not prove that the new helper is running. Compatible policy-3
packages can switch live when the other native and launch checks pass.

A predecessor without the live-switch policy also requires an idle cutover.
That cutover replaces older report helpers that dispatch to their original
package. Current helpers bind the configured user profile and resolve its
`bin/dev-session` on every report. Missing or malformed launch markers, changed
launch arguments or a different native executable also
take the idle restart path. The candidate's bundled executable is checked, unless
the operator explicitly supplies `DEV_WORKSPACES_SYSTEM_CODEX`.

Lifecycle journals, unfinished creations, cluster and authority checks, and the
exclusive transition lock still apply to live switches. A failure after profile
selection retains the forward target and pending reconciliation evidence. Retry
the same switch from the stable command; do not select an older generation.

The [workspace update guide](workspace-updates.md) describes bounded maintenance
for updates that require a daemon restart: pause active participants, interrupt remaining turns
at the persisted deadline, stop owned services, activate the prepared target and
send stable resume commands. Saved queues and goals are retained, and agents do
not need to call a maintenance acknowledgement tool. The strict idle checks below
apply to ordinary nonmaintenance transitions. The maintenance worker uses the
pause deadline under its recorded operation authority.

### Native-changing transitions and unresolved submissions

A package switch or reconciliation that changes the native Codex invocation
checks running work separately from delivery receipts. Under the exclusive
transition lock, the host waits for admitted sends to finish writing their
receipts. It then stops portal services, including background reconnects and
automatic answers, and quiesces managed terminal clients through the selected
package. Fresh read-only helpers verify root and retained team identities,
inactive native status, terminal turns, empty native queues and valid selected
submission storage without subscribing to or resuming threads. Active or unknown
execution, pending retirement and owned automatic retries still block the
transition. The native daemon keeps running during these checks.

Compatibility and registration checks run native processes in temporary working
directories with private Codex, SQLite and log directories. These settings apply
only to the child processes; no caller configuration or credentials are copied.
The local-only marker disables remote control during the checks. This isolates
the probes from ordinary inherited home, environment and project settings,
without overriding administrator-enforced requirements. The checks use the
selected native binary, registration arguments and protocol validation.

Dormant prepared or submitting attempts may remain when their outcome is
unknown. A successful transition preserves their original IDs, options, context
and receipt state; it does not accept, discard or resend them. Later receipt
recovery retains its usual uncertainty rules. Ordinary archive, retirement,
stop and other lifecycle idle checks still require resolved submissions.

Portals remain stopped from the final check until the native switch completes,
causing a brief browser outage. A refusal before profile selection restores the
portal services that were running and the terminal clients the switch quiesced.
It reports incomplete restoration. After selection, recovery stays on the
selected forward package and pending target; retry the ordinary switch or
reconciliation.

An older selected package still owns preselection quiescence, even with
`--from-candidate`. If it lacks the execution check above, first install the fixed
source while retaining the current native executable. From the fixed source
checkout, with the required session and machine-claim environment, run:

```sh
DEV_WORKSPACES_SYSTEM_CODEX=/absolute/path/to/current/codex \
  workspace-host switch --source "$PWD"
```

Use the exact currently active native executable. The first switch must satisfy
the normal same-native launch contract; the selected package refuses a mismatch.
It keeps native and terminal processes running while installing the fixed portal
and helpers. Automatic naming is unavailable when
the host-supplied ordinary Codex version differs from the bundled naming child's
pinned version. No bundled naming process, including its version probe, starts
in that state. Use the existing retained-request/manual-name recovery.

Then, from an external shell with managed native work idle, repeat the same
source switch with the override removed. The fixed selected helper drains
writers, preserves dormant receipts and selects the packaged native before
starting its matching naming child. Verify the native upgrade and naming only
after this second step. Between steps, do not reboot, restart the user
manager, change system generation or invoke explicit Codex reconciliation: those
entry points use the packaged native without the transient override. Keep the
existing reservation, retained roots and forward recovery through both steps.

### Cluster transition policy

The runtime contract uses development-cluster state schema 1 and transition
policy 3. A package switch with any registered cluster state requires the target
to declare the same schema and tracking limit, and an equal or newer transition
policy. The check runs before provider adoption, session quiescing or profile
selection, and repeats during activation. Each candidate provider must also
accept the retained cluster through `transition-adopt`.

Policy 3 supports packages whose providers preserve a retained-disk maintenance
hold and its copy receipt. Publish and activate the complete runtime/provider
composition; raising the policy number alone does not add provider support.
Schema-1 clusters can move forward from policy 2 without disk conversion or
reset when the candidate provider accepts their state.

An ordinary switch from policy 3 to policy 2 refuses while any registered
development-cluster state exists. This conservative limit applies even after a
maintenance hold has finished, and to state owned by another provider. Do not
reset retained clusters to bypass it. Recover with the same or a newer reviewed
package that understands the maintenance state. With no cluster state, this
particular check does not restrict the target policy; other checks still apply.

Old package binaries, including their `--from-candidate` recovery and store
helpers, cannot prove a newer maintenance hold. Invoking them is outside the
supported recovery procedure. The policy gate protects normal transitions;
it does not make every historical binary enforce the current contract.

If the installed `workspace-host switch` cannot parse valid persisted state,
run a reviewed candidate that understands that state through its explicit
recovery entry from the source checkout:

```sh
nix run .#workspace-host -- switch --source "$PWD" --from-candidate
```

This entry requires an installed profile and verifies that the executing
package is the exact output built from `--source`. It then applies the same
transition lock, session and cluster preflights, profile selection, and
recovery sequence as a normal switch. Session terminals are quiesced through
the still-selected package and restored through the new package after profile
selection. Use the installed command for ordinary
updates; the candidate entry does not rewrite saved team rosters or creation
journals.

An archive journal paused at `tracking_committed` can block that switch when
the selected package cannot prove an archived conversation or when part of a
retained team was archived before its roster update completed. Recover only
that recorded operation with the candidate package:

```sh
nix run .#workspace-host -- recover-archive \
  --source "$PWD" --workspace NAME --session SLUG
```

This command accepts only an exact archive journal without a cleanup sidecar at
`tracking_committed`, keeps the selected profile and Codex generation unchanged,
and verifies the committed archive tracking while holding the normal session
locks. The candidate validates the selected executable's version and generated
protocol contract; a compatible selected 0.160.0 needs no upgrade. It first
proves an active idle or already archived retained root and
the exact retained team, refusing unknown active same-directory threads. It then
reconciles already archived team members and archives only retained, materialized
active members that pass the normal idle and submission checks. A final exact
proof must cover every member before the command invokes the selected package's
private lifecycle executor with only the portal helper replaced by the candidate
helper. A failed retry leaves the journal in place. Members completed before an
interruption remain archived and are rechecked on the next retry.

Archived proof requires the exact retained `vscode` identity to be unloaded;
an archived but loaded conversation still blocks recovery. The
[recovery guide](session-archive-recovery.md#retained-conversations-and-selected-executor-recovery)
explains the repeated public proof and dormant native queue rows that a later
explicit resume can make runnable.

New archive operations also seal a private cleanup sidecar. Finish these through
their capable ordinary executor; narrow recovery that delegates to an older
selected executor refuses them. [Archive cleanup and recovery](session-archive-recovery.md)
describes prepared intents, retry proof and the old no-sidecar compatibility path.

## Browser lifecycle confirmation and recovery

Lifecycle status reads return published snapshots without waiting for package
locks or native inspection. One background task reconciles them with the owning
receipts and journals; unavailable proof keeps the last known state marked stale.
Retry, dismissal and new confirmations still perform fresh ownership checks.
If another receipt writer wins during that check, the mutation reader checks
the current receipt and journal again within its existing deadline. Display
refreshes can discard a stale proposal; mutation checks cannot treat that
discard as successful proof of the winning receipt.

The index polls cached operation progress once per second while a command runs.
Repository, activity and cluster enrichment refresh separately, at most once
every 15 seconds, with a 30-second backoff after a failed refresh. Hidden pages
pause both polls. A cold cache reports loading; it does not certify an empty
session inventory. `GET /api/index-status?progress=1` reads only these snapshots.
Ordinary index-status requests ask the single background task to refresh when
due, with a six-second pass deadline. Session operation GETs also stay cache-only.
Index-status responses include `loading: true` for a cold cache without a
recorded refresh failure, so browsers can distinguish loading from a warning.

Session details include `pendingLifecycle` from a fresh validated journal check.
An empty string confirms no pending journal; inspection errors fail the read.
An old pending archive page uses this field and archived tracking to reload once
to the current archived page, including before Retry. An idle cached operation
alone cannot clear pending state or authorize another archive request. Older
servers that omit the field and failed reads retain the last display. This is
display reconciliation; it does not complete or replace any operation receipt.

Archive, revive, delete and Keep open use target identity version 2. The target
contains the canonical workspace, slug, tracking location (`work` or `archive`),
tracking directory device/inode and retained root conversation, including an
explicit absent root. Saving session files, changing settings or atomically writing
`portal.yml` leaves the target stable. Replacing the directory or root, or moving
tracking between lifecycle locations, changes it.

The page refreshes its current target through operation, session details and
archival settings snapshots. Opening a confirmation captures that snapshot;
background refresh cannot change an already displayed confirmation silently.
The server checks the confirmed target under the transition gate and again
before launching the command. A changed target returns `target_changed` and the
current session summary. The page shows fresh confirmation without replaying
the action. Keep open restores the confirmed checkbox value and requires another
explicit choice. Fresh deletion confirmation resets the force checkbox.

Lifecycle receipts keep schema 1. New receipts add `targetIdentityVersion: 2`
and an internal attempt counter. Retries retain the same receipt ID; receipt ID
and attempt together reject a late subprocess result. Optional target location
and journal proof metadata bind reconciliation to the existing receipt. The
receipt owns the operation; current-target snapshots refresh the page. Older
receipts without the new fields remain readable; an older portal that does not
understand the additive fields can refuse them. Package selection remains
forward-only.

A matching accepted journal owns retry through its operation ID and immutable
journal evidence. Progress writes and documented deletion force/inventory updates
do not change that evidence. Tracking may move while the original receipt target
stays unchanged; the ordinary command still owns complete journal and tracking
validation. An expected journal that is missing cannot be adopted or superseded.
Completion reconciliation requires the receipt's exact directory/root binding
as well as terminal lifecycle. A replacement with the same slug and terminal
state cannot complete an older receipt. Deletion retains its exact operation-ID
and completion-marker proof.
An allocated journal ID alone does not establish journal acceptance. A failed
pre-journal retry with `target_changed` opens fresh confirmation inline; an
expected missing journal continues to refuse recovery.

A predecessor receipt without a version and without a journal converts only
when recomputing its original hash gives an exact positive match. A mismatch is
unverifiable, including after a harmless ctime change. Fresh confirmation can
replace only the exact failed pre-journal receipt ID; under lock, a changed
receipt, an accepted journal or a missing expected journal refuses replacement.
It cannot change the target of an operation that already started.

An already accepted manifestless predecessor revive journal can create a root
inside its owning command. A
successful command result completes the original receipt. If the portal restarts
after the command removes its journal but before that result is saved, the new
root prevents same-target completion proof. The receipt remains failed with a
missing expected journal; terminal active state alone cannot repair it, and
fresh confirmation cannot replace it. Inspect the failed receipt and keep its
ownership records and original root binding intact.
Reviewed offline repair can establish the active session's metadata, but cannot
certify the lost command result, rebind this receipt or bypass its ordinary
pending-operation checks.

The temporary predecessor lifecycle conversion is owned by portal lifecycle
maintainers. Remove it only after an inventory finds no dependent unversioned
receipts and no supported package/import path that can introduce them again.
Creation's separate source-proof hash remains supported and is not migrated by
this lifecycle conversion. An already open predecessor JavaScript bundle is not
hot upgraded; it may need a normal reload after a stale-target refusal. Pages
loaded with the new bundle perform the refresh and confirmation flow in place.

## Operations overview

The workspace menu links to **Operations** at `/operations`. This read-only
page shows machine reservations, queued and completed jobs, blocking sessions and
agent notification status. Active jobs appear first. Session-list cards name a
single reserved machine or show the distinct machine count, including during idle
review and recovery. The badge tooltip lists the machines and their states. The
session's [Reservations tab](coordination.md) shows its
held machines, pending requests and related operations.
Operations and badges refresh every five seconds while visible; failed reads keep
the previous display with a warning. The coordination contract owns reservation
and recovery semantics; the page provides no release or deployment controls.

The portal shares concurrent identical coordination reads and retains successful
JSON for two seconds after completion. Workspace, selected profile generation,
global/session scope and the session's retained root and tracking incarnation
separate snapshots. Every request checks the current generation and session
identity before use and again before serving; these display bytes grant no
mutation authority. Expired reads wait for refresh, and a failed refresh returns
503 so the browser can retain its previous display with a warning. Successful
local lifecycle execution invalidates the workspace snapshots; external CLI
changes become visible after at most the two-second retention interval.

The process retains at most 128 snapshots totaling 16 MiB and runs at most 128
distinct shared status helpers. Helpers keep their five-second deadline and
existing output bounds. A departing browser cancels only its own wait; the last
waiter or portal shutdown cancels the helper process group. Shutdown joins those
helpers. Invalidation fences late results, and all snapshots disappear on restart.

## Session actions

The session sidebar presents **Archive session** as the primary action, with
**Fork session** and **Delete session** under the adjacent **More session
actions** button. An archived session shows **Revive session** as its primary
action instead. Pending operations keep their existing retry labels and state.
The layout changes only where these controls appear: every action retains its
availability, confirmation, retry and permission checks. Closing an action
dialog returns keyboard focus to the control that opened it.

After a held whole-session Snajpagent Fork, submit the same destination
and settings to reopen the saved request. Before the first host start
was reserved, the portal can continue if the original source still
matches the accepted history and settings and both sides still allow
the transfer. It uses the original destination and seeds. If a lead
worker start was already reserved, the portal checks that exact attempt
without asking the source to be idle or issuing another start. A reserved
host start with no recorded worker attempt stays held.

## Automatic archival overview

The ⋮ menu at the top of the workspace and session sidebars contains
**Automatic archival**. Its link opens `/automatic-archival`, which
shows policy state, cached scan time, counts and sorted
session rows. Each row gives its rule, earliest eligibility, Keep open state,
known activity and useful blocker messages, with a link to the session. Invalid
legacy tracking and pending automatic operations remain visible. The overview
refreshes every 30 seconds while visible and offers no mass archive or migration
action. The workspace index only links to this page; its operation-status polling
does not fetch the archival overview.

`GET /api/auto-archive` returns the schema-1 workspace status envelope through
the normal authorization and package-generation gates. It invokes the read-only
`dev-session auto-archive status --json` owner. Reads do not observe live turns,
fetch refs, start grace or run a scan. A failed refresh retains prior rows;
missing observations or observations older than two hours are shown as unavailable
or stale.
Per-session status and Keep open continue to use their existing routes.

The internal `workspace-portal session observe` adapter returns schema-1 exact
root/team or verified threadless activity. The [session guide](dev-sessions.md#automatic-archival)
owns its inactivity semantics. Archive's validated executor may carry its exact
operation ID and complete/abandoned mode together, so only that execution's
accepted receipt/journal/cleanup intent is excluded from conflicts. Receipt
inspection stays read-only with the portal owner; full cleanup and tracking
proof stays with the lifecycle executor. Ordinary scans have no such exclusion.
After an accepted move, the owning retry samples the actual archived tracking
identity but still discovers conversations at the original work CWD.

## Ordinary retained readiness

Schema-1 tracking distinguishes an absent `creation` key from an empty,
malformed or unfinished block. A retained root without creation metadata needs
explicit repository and artifact lists, its exact root ID, selected socket and
client version. The creation and browser receipt owners check for conflicting
evidence.

The manifest's client version records the retained conversation's provenance.
Restarting its managed terminal can update runtime authority without changing
that version. Admission verifies the terminal version against its runtime
authority. Neither recorded version is required to match the selected App Server
version.

The ordinary observer proves exact root and team identities, public submission state
and complete saved-plus-loaded same-directory discovery. Browser mutation admission
repeats that proof under existing generation and session gates, with the current
runtime authority. Presentation alone cannot authorize a send. Busy conversations
keep the existing operation-specific controls; unknown identity or submission
proof refuses a write and cannot count as archive-idle.

New manifestless start/adoption/revival and partial worktree registration refuse
before mutation. Reviewed offline repair must establish complete ordinary metadata
before those records are exposed to writers or automatic archival. Accepted
lifecycle and creation journals keep their owning recovery, without a general
pending-operation exemption. Cached status never reconstructs historical scope
or reads a maintenance file.

An accepted start retry carries only its exact existing tmux identity; a same-root
revive retry carries its loaded operation ID at `runtime_starting`. The observer
matches those existing owners before and after native reads. Only the matching
start/revive state is allowed; creation receipts, another browser operation and
other lifecycle or cleanup state still refuse. Interaction receives no such
operation exemption.

A positively proved observation subject may include `archiveState:
active|fresh|archived`. This proof-only field remains excluded from the semantic
activity token. Settings, routine manifest writes and archival bookkeeping do
not become conversation activity.

## Extension catalog

Downstream flakes call `dev-workspace.lib.mkPackage` with one `extensions`
attribute set containing three fields:

```nix
extensions = {
  commands = { };
  skills = { };
  clusterProviders = { };
};
```

The fields are:

- `commands`, mapping command names to absolute executables;
- `skills`, mapping skill names to package directories;
- `clusterProviders`, mapping provider IDs to a label and helper executable.

All values that name files or directories must be immutable Nix store
references. The resulting package writes `share/dev-workspace/extensions.json`.
Activation uses only this catalog when linking commands and skills. Workspace
configuration is always read from the registered root's `.dev-workspace.json`.
Cluster helpers receive
the selected workspace through `DEVCLUSTER_WORKSPACE` and keep ownership of
their `status`, `reset`, `cleanup-paths` and `transition-adopt` protocols.

Provider commands whose first argument is `capture-lease` use a full-duplex
relay. Readiness and diagnostics reach the caller immediately, on separate
stdout and stderr channels. The dispatcher retains the package-generation
guard until the provider has exited and been reaped. `ssh` inherits the caller's
stdin, stdout and stderr, preserving piped bytes, EOF and terminal access. Its
generation guard also remains held until the provider exits, so a long-lived
SSH command delays workspace package switches until it ends. Other commands
keep their buffered dispatch behavior.

The `capture-lease` provider receives new pipes with inherited authority
descriptors closed.
Caller EOF, broken channels and interruption close provider input and perform
bounded cleanup of that spawned child. Provider exit cancels a blocked caller
input relay. Abrupt dispatcher loss closes the mediated channels too. Providers
must treat input EOF as lease loss, and capture peers must stop fixture work on
controller loss. A request accepted before loss may already have taken effect.
This transport does not change provider catalogs, state schemas, package
transition policy or command exit mapping.

Protocol stdout EOF ends a lease even if the provider is still running. The
dispatcher closes the caller's protocol output promptly and keeps the generation
guard while it closes provider input and reaps the child. Closing diagnostic
stderr alone does not end the lease.

The package constructor also accepts `userNamespace` and `routerSocket` for a
deployment-specific compatibility generation. `userNamespace` selects the
default user config, state, runtime and profile paths, including portal
lifecycle receipts and deletion recovery, without changing the generic command
or environment-variable names. Keep the defaults for new deployments; use
overrides only while an existing installation is moving its state to the
generic namespace. `activationEnvironmentAliases` can name a
validated legacy activation marker when the installed generation must invoke
that compatibility package. The selected values are recorded in
`share/dev-workspace/package.json` so a deployment-specific migration can
verify both sides of a cutover before moving state.

## Direct Codex thread teams

The Team tab and `dev-session team` control real, independent Codex threads.
The normal session conversation is always `lead` and remains the one available
through `dev-session attach`; member threads do not get tmux panes. Adding a
member creates its persistent Codex thread immediately, before it receives its
first assignment. Members use compact addresses such as `architect0`,
`implementer0`, and `reviewer0`. A configured `analyst` role becomes
`analyst0`, then `analyst1` when another is added. Addresses are never reused
or renumbered.

The roster is a private, workspace-and-session-scoped record. It contains the
root identity, member addresses, thread IDs, lifecycle state, desired next-turn
model and reasoning settings, and frozen role instructions. Message history
stays in each Codex thread. A team message resolves both addresses through the
same roster, and the member transcript API accepts a roster address rather than
a raw thread ID.
There is no global message bus or cross-session member discovery.
The portal's Team assignment API sends as `lead` only. A member can report to
`lead` through its bound host tool, which checks that member's roster and
thread identity; browser input cannot claim to be a member.

The installed workspace policy supplies starting teams such as Solo (`solo`),
Full team (`delegated`, two implementers), Lead-designed team (`lead_designed`),
and Lead and reviewer (`lead_reviewed`). Their role
lists and exact lead model and reasoning effort appear on the new-session
screen. Solo has only the lead, which investigates, designs and edits
application code without automatic specialists. Full team has `lead`,
`architect0`, `implementer0`, `implementer1`, and `reviewer0`, with architect-owned design and
delegated application implementation. Lead-designed has `lead`, `implementer0`
and `reviewer0`; the lead writes the substantive design brief and delegates
application implementation. Catalog prompts own these mode-specific policies.
Lead and reviewer has `lead` and `reviewer0`; the lead owns investigation,
design and application implementation, while the retained reviewer performs
independent final review.
The Full-team family uses `delegated` and `delegated_3` through `delegated_6`.
Their names show the actual implementer count, for example **Full team (6
implementers)**. They contain five through nine members including the lead.
Names are a presentation of the installed catalog; retained creation snapshots
and existing rosters keep their saved names, settings and instructions.

Choose **Daybreak** under **Starting preset** to use the workspace's
Daybreak models. Codex and Snajpagent can share the same model choices
or use separate settings. Codex checks Daybreak Blue access for each
role. Snajpagent checks the direct subscription menu and, for teams,
the private IRC gateway menu.

Running direct Snajpagent sessions keep the choices they started with.
Changing the models offered for new sessions leaves Send, Steer and
Queue available. A lead that supports model changes can still switch
among its original choices. The provider and account must remain available.
Starting or resuming a worker still requires the installed configuration.

Each role keeps its starting reasoning effort. **Starting models** shows the
team's settings before creation. A compatible model and effort chosen in
**Options** apply to the lead only. If a saved draft asks you to review the
preset, choose **Use Daybreak settings** or switch to **Standard**.
For Codex with a paired viewer, **Copy** includes the viewer's public `dev-session`
path and workspace. Run that command on the host while the viewer is active
and Daybreak Blue is available.

The selected team and its member settings are saved with the creation receipt.
Member threads are created before the lead receives the initial request. A
failed creation can be retried with that saved selection.

Final review starts after the substantive deliverable is complete, all intended
changes are committed and quick checks pass, before long integration tests.
Completed substantive documentation and configuration changes are included.
Routine planning, investigation, findings, session tracking and evidence alone never trigger
automatic review. Earlier review requires an explicit user request, is advisory,
and does not replace final review. A preset reviewer receives no automatic
assignment. See the [session guide](dev-sessions.md#team-members) for orchestration.

After creation, the Team tab can add, remove, and configure members, and
show their activity and statistics. After **Add member** succeeds, the form keeps
the selected role, model and reasoning effort for the next addition. It prevents
another submission while an addition is pending. Each request uses the settings
shown when you select **Add member**. Adding, replacing or reconfiguring members requires
explicit user direction; agents do not automatically grow a Solo roster or add
a designer to a Lead-designed team. The mandatory-review workflow uses a
temporary independent final reviewer when no eligible retained reviewer exists,
including Solo; the separate long-check watcher is also outside the roster.
Neither changes the persistent team. Model and reasoning settings apply to a
member's next turn. Its add selector lists every role in the installed catalog
and starts with that role's model and effort from the retained preset, the
installed development default, or the installed default team. An explicit
selection stays in place during status refresh. Both add settings may be omitted in the HTTP
API or CLI to use those role defaults; supplying only one is invalid. Without
an installed catalog, add requires both settings explicitly. Existing rosters
keep their saved settings.

Removed members stay in a collapsed history section. The Codex tab can
switch between `lead` and ready members to show each complete conversation;
direct messages use the member's current role policy and model settings. Work
can also be assigned from the CLI. An assignment to a busy member uses App
Server's ordinary turn-steer behavior. Members send results and blocking
questions to `lead` through the package-owned `report_to_lead` tool. Each
message has a unique ID that the member reuses only if delivery needs a retry.
The member's work remains in its own transcript.

For a ready Snajpagent team member using the fixed gateway, select that
member in the Codex tab and use **Send** once the member is idle. Each
conversation keeps its own draft and delivery status. If the reply is lost,
return to that member in the same tab to resume checking the original receipt.

When the focused conversation is idle or waiting, the Codex panel shows ongoing
work by other ready members. A single peer appears as `architect0 is working`,
`architect0 is sleeping (auto)`, `architect0 is waiting for team (auto)` or
`architect0: in progress`. For several peers it lists up to three addresses with
short states and a `+N` remaining count. Members awaiting approval or an answer
are not included. Peer activity replaces the idle label without an attention
indicator. During waits, the focused member's explanation comes first, followed
by the peer summary on the same line. Approval and answer requests remain first.

The row uses short labels such as `Working`, `Idle`, `Sleeping (auto)` and
`Waiting for team (auto)`. Full descriptions remain in hover titles and
accessible labels on the status and Codex tab. Long status text uses an ellipsis.
Message and tool counters stay on the right beside the elapsed timer.
Tabular digits and a fixed timer slot
keep ticking time from shifting the counters, including duration-unit changes.
Unusually long timing text uses an ellipsis with the full value in its title.
The peer summary reports activity, not a dependency or a promise that another
member will wake the focused conversation.

Team activity refreshes every five seconds while the page is visible, including
when the Team tab is closed. The table and status row share one read. Observations
older than 15 seconds or invalidated by a failed read show `Team status
unavailable` instead of asserting ongoing work. Returning to the page requests
a fresh observation. This read does not activate held or stopped threads.

For Snajpagent, the visible Codex tab reads peer status separately from the
selected conversation’s activity. While the selected lead or member is idle,
the status row can name other ready team members with fresh working states.
The selected conversation still supplies its badge, timer and Stop control.
The portal omits a peer when its state is unavailable or stale.

When Snajpagent confirms a scheduled wake, **Sleeping** shows the next wake time
in your local time zone. The usual rules for **Send** and **Stop** still apply.

The new-session form labels presets by size and role counts, such as
`Full team (5): 1 lead, 1 architect, 2 implementers, 1 reviewer`. It also shows
a copyable `dev-session start` command that tracks the selected name, team,
model, and reasoning effort. From an interactive terminal, that command asks
for the initial request. Portal uploads stay in the browser. During a paired
deployment, use the command shown in **New** for Codex teams. It selects the
active portal's starting models. A command run through the retained profile
continues to use that profile's defaults.

Removing a member is permanent for that roster address: archive/revive and
fork retain it as removed rather than making it active again. Session lifecycle
operations and team mutations share the runtime lock, so an active lifecycle
transition rejects an add, removal or configuration change. Assignments wait for
the lock and then recheck lifecycle and recipient identity before delivery.
Removal clears that member thread's submission attempts only after the exact
thread is proved archived or deleted and ordinary submission attempts are
resolved. Archiving a session applies the same rule to each member before
recording its archived roster state. If cleanup or the roster write fails, a
retry proves retirement again and completes the cleanup. The root
conversation's operation marker is retained for lifecycle recovery. A retry
of an already removed or archived member also checks its retired identity and
unresolved attempts before clearing records left by an older package. Forced
session deletion may discard unresolved attempts after interrupting members.

Members can message another ready member in the same session through the CLI:

```sh
dev-session team assign example --as-is --from architect0 --to implementer0 \
  --message 'Please check this design assumption.' --message-id LOWERCASE_UUID
```

Use the sender's actual address and a new stable message ID for each message.
Retry an uncertain delivery with the same ID and exact text. A busy recipient
receives steering through the existing submission path. `report_to_lead` remains
the tool for reports to the lead. Full execution access lets members run this CLI
with the same session locks and socket access as the lead.

The CLI uses the same record:

```sh
dev-session team list example
dev-session team preset example delegated
dev-session team add example implementer
dev-session team add example architect --model gpt-6-sol --effort xhigh
dev-session team configure example architect0 --model gpt-6-sol --effort high
dev-session team update-access example architect0 --access workspace_write
dev-session team assign example --to implementer0 --message 'Implement the approved plan.'
```

Forking materializes a matching member thread for every source member. Archive
and delete archive member threads with the root; revive unarchives them. The
retired virtual-team ledger is ignored for existing idle sessions, which retain
their root conversation and begin with an empty direct roster.

## Runtime monitor operations

### Managed Snajpagent leads

The supervisor registers `host_monitor_operation` on the lead socket for
a full-access session with host tools v2. Both solo and team leads use
`start`, `status` and `cancel`. The supervisor verifies the active turn
and the current lead. Workers keep their launch-time tools until restarted
with a capable supervisor. Older workers retain the unsupported inventory.

If a steer interrupts a monitor call, the supervisor may already have
accepted it. Check `status` with the original ID. The worker consumes any
late reply before sending another call on that socket. It never replays
the interrupted request. Use Update and restart to restore tools that an
older worker dropped after an interruption.

The portal checks the active list under `managed-monitors-v1` in user state.
Each session has private operation records. A read of the Monitors panel
loads only that session's records. It never runs a command or polls GitHub.
Codex and Pi records keep their own formats.

The GitHub observer checks the exact run attempt. A mismatch ends observation
as incomplete. Failed reads retry every 15 seconds. The panel shows a short
explanation after three consecutive failures. A local command runs
once in a registered session service. The wrapper saves its start before
execution and records the exit status, duration and private log location.
The portal retires the service after the wrapper records command exit.
A missing service heartbeat for two minutes yields an incomplete result.
Inspect the service and log before considering a new launch. A portal
restart leaves services running and resumes CI checks and pending delivery.

A completion uses a stable message ID in managed delivery. The worker
checks the existing receipt before sending, gives queued user input priority
and steers an active turn when supported. A refused steer can start a new
delivery once the store confirms non-delivery and the lead becomes idle.
If handoff was interrupted, cancellation checks the original intake ID
before suppressing delivery. Acceptance records the
input receipt. Check the conversation separately for the next model action.
Archive and deletion detach monitors and apply normal service cleanup.

For a supervisor-only upgrade the current viewer and detached target
retain the previous CLI declaration and update link for running workers.
The current declaration selects the new supervisor. Predecessor checks
still match each application path and native executable. Retain all
referenced packages on rollback. Pending monitors need a capable portal
to resume delivery.

### Codex and native utilities

The daemon-start `team_reporting` MCP server exposes `monitor_operation` alongside
ordinary member reports. Utilities remain outside the team roster and cannot use
`report_to_lead`. The helper reads the caller thread from the outer native MCP
`_meta`, not from arguments, the shell environment or conversation text. It
requires a unique lead root across the complete active and archived inventory
to establish current lead ownership. An unreadable or incompatible manifest
blocks that lookup even if another manifest contains a matching root. Exact
retained recovery can still serve native `status` and `resolve`, direct-CI
`status`, and registered utility `status` and `report` through their own
identity checks. A known duplicate root blocks retained lead recovery. The
selected profile's CLI and service recheck ownership and runtime authority
before any action. Knowing an operation ID does not grant access to another
lead's operation. See [long verification](dev-sessions.md#monitor-long-verification) for the
agent workflow and its native-only fallback.

| Action | Caller and request |
| --- | --- |
| `start` | Exact active lead; stable `id`, `brief`, exact `source` and optional descriptive `cancellationScope` |
| `report` | Registered utility; slot/outcome, authoritative exit status or CI conclusion, elapsed time and bounded evidence; no operation or recipient selector |
| `status` | Exact lead with `id` or `operationId`. Without a selector the lead gets a native inventory and a utility gets its own operation |
| `cancel` | Exact lead with `id` or `operationId`. Revokes unsent continuation and prevents a pending local launcher from starting |
| `resolve` | Exact lead with `operationId`, stable `resolutionId`, nonempty `evidence` and `detail`; records immutable external-effects proof |

The tool advertises `local` and `ci` as the valid `source.kind` values. The
helper rejects unknown fields, gives action-specific selector hints for malformed
status/report requests, and uses the service's start-request validator
before calling the CLI. It passes valid local `argv` elements unchanged. The
helper distinguishes invalid or missing caller metadata, a caller it cannot
bind, an unreadable inventory, and invalid start arguments. These refusals
occur before dispatch. The host can still refuse a request after dispatch if
its target is not owned by the caller. An unconfirmed reply is not proof of a
launch. Inspect the original ID and retry only the unchanged request.

New GitHub CI observations use bounded runtime polling of the exact existing
repository, workflow, run, attempt and commit. Their replies identify
`executionOwner:"runtime-ci"` and contain durable observer status without a native
launch or utility thread. The runtime never triggers, reruns or cancels remote CI.
The runtime rejects unsupported providers. Local commands and existing native CI
operations retain `executionOwner:"native"`; an exact same-ID request replays its
stored driver. Reusing an ID for a changed request or conflicting format is an
error.

New direct sources require an `owner/repo` repository, positive decimal workflow
and run IDs, and a lowercase commit SHA of 40 or 64 hexadecimal characters. This
validation applies before new direct registration; retained native reads and
same-ID replay keep their original source contract.

For native operations, `start` snapshots the selected installed package, its
validated catalog, utility instructions, model, effort and effective execution
policy. Recovery
retains that snapshot and native launch identity. The separate schema-1 store
under `monitor-operations/<workspace-sha256>/` preserves exact source/run/attempt,
at most one escalation and one terminal event, immutable rendered inputs, native
message IDs, send options and receipts. It does not change roster, session
manifest or submission database formats. Escalation is a one-way notification;
the utility continues within its original brief. There is no reply or reassignment
action.

The runtime syncs the operation before native dispatch. For managed Codex
bindings, it uses the effective lead provider when creating and resuming the
operation's own utility. It checks the original project, utility, bootstrap,
activation and current binding before submitting its keyed assignment.

An unchanged retry uses the original identity and receipts and requires
current execution authority. Receipt recovery can verify a schema-4
predecessor utility created under a different provider by checking its
original project, thread and bootstrap marker before reading the original
ledger. If the SDK proves the assignment was never submitted, the phase is `registered` and
`launch.detail` describes the failed stage. The ordinary bounded observation
pass checks unresolved submissions for the original receipt, including after
cancellation. Only acceptance of a new turn for the saved message records
`launched`. Each unresolved observation runs one isolated SDK lookup and joins
it within the item's budget. An expired or invalid result leaves the assignment
uncertain until a later exact proof. A canceled preparation frees its watcher
slot after positive utility accounting and proof that the assignment went
unsubmitted. A saved candidate ID alone leaves creation unresolved. Retirement
requires its own native idle proof.

For new local assignments, the utility runs the frozen package's
`monitor-source` command. It checks the utility thread, locks the operation
against cancellation, and saves the request digest and process state in
`<id>.json.source` before and after process creation. The lock is released
before waiting for exit. If the utility arrives before its acceptance receipt,
the launcher can recover the original receipt under strict provider identity.
A durable exact receipt retains the original one-shot authorization, which
remains subject to the source lock, revocation and prior-attempt checks.
Canceling an absent ID writes `<id>.json.canceled-<owner digest>` under the
same lock used by both registration paths. The cancellation applies only to
the same lead and session incarnation across reconnects. Preserve these files
with the operations. Keep the assigned package rooted across profile switches
and garbage collection until pending launchers finish. Older packages ignore
these files. Drain pending assignments
before a downgrade and never resubmit a canceled ID through an older package.
Retained direct commands keep their original instructions. See
[monitor recovery](dev-sessions.md#monitor-long-verification) for reply fields
and uncertain process attempts.

Before reporting terminal `passed` or `failed`, the utility must account for
every operation-owned code cell and tool session and finish or join all other
such work. It must await the reporting call and finish the current reporting
cell before ending its turn. If any identity or completion is uncertain, it
reports `incomplete` with exact known cell, session and run identifiers and
unknown effects in `stillRunning`, plus supporting `evidence`. An idle turn or
the source command's exit alone does not establish completion of that work.
Reporting grants no new kill or rerun authority.

The existing submission ledger handles idle `turn/start`, active `turn/steer`
and original-ID receipt reconciliation. Delivery states are `pending`, `held`,
`submitting`, `accepted` and `canceled`. A queued receipt without a turn ID stays
unconfirmed. A lost reply does not allocate another event, watcher or command.
Cancellation and owner loss prevent new sends but retain possibly accepted
submissions for reconciliation. The ledger does not provide global exactly-once
execution against unmanaged concurrent native writers.

Outcome delivery can recover when the lead finishes between choosing a steer
and sending it. After a confirmed unsent error, the runtime verifies the exact
prepared input and absence of a queued attempt, then rechecks current execution
permission. It discards only that preparation. A later worker pass chooses start
or steer using the same event, message ID, body, context and saved options; the
failed call returns before another send. Unknown outcomes, accepted receipts and
queued input remain on receipt reconciliation. Proof or storage failures keep
delivery unconfirmed. Cancellation suppresses the next send; readiness holds
defer it.

Ordinary session admission holds delivery for stopped execution, user/approval
waits, provider pauses and uncertain activity. The worker runs without a browser.
A portal restart can resume reconciliation in the same native epoch. A native
restart holds new dispatch until ordinary explicit lead activation; no utility
turn or command is replayed. Cancel and resolve never grant interruption or
lifecycle permission. Evidence resolution must account for the source and every
known operation-owned code cell and tool session; known uncertainty stays fenced.
Active retained threads or turns and unknown launches/receipts remain independent
lifecycle fences. Automated native checks cover thread and turn identity,
prompts, queues and the submission ledger. They do not provide a complete cell
or tool-session inventory. Accounting for those effects relies on the utility's
reporting; an unreported surviving cell remains a limit of this contract. Native
archive behavior with a surviving cell has not been verified.

An explicit archive/delete owner still requires exact native archive proof for
the utility thread. Fresh pre-bootstrap retirement requires that proof as well;
failure retains refusal or archiving recovery, with no deletion/recycling
fallback. Deterministic tests alone do not establish that native capability.

Direct observers use schema-1 records in
`monitor-operations/<workspace-sha256>/observers/<id>.json`. Registration,
poll intent, exact owned execution receipts, source snapshots, delivery events
and accepted archive bindings are durable. The native and observer formats share
one per-ID lock and reject cross-format ID collisions. Strict bounded JSON,
private files and atomic fsync/rename writes apply to both formats. Reading absent
observer state creates nothing.

Each direct observer has at most one bounded read in flight, with a 15-second
minimum interval and the existing five-second request budget. A network, access or
local command error retains the last snapshot and a diagnostic; it does not
infer a failed remote result. A validated completed source produces one ordinary
immutable terminal event. Delivery retains the same submission and receipt rules
as native monitors. `cancel` suppresses unsent continuation while observation may
continue. It does not stop a local request or cancel remote CI.

Read-only local assessment reports `quiescent`, `quiesceable` or `blocked`.
A direct observation with a validated completed source, immutable terminal event,
exact joined last poll and known delivery receipts is naturally idle. Ordinary
delete can revoke its unsent continuation and retire it without a separate
archive. Retirement still requires that revocation; idle alone is insufficient.
Remote queued, running or unknown status does not prevent local shutdown. An
accepted archive owner first persists its exact target, mode and operation/receipt
binding and quiescing intent, then cancels and joins only the original owned
read-only request. Other CLI processes wait for its published receipt; they never
signal a saved PID or adopt a lost handle. Unknown execution or delivery remains
blocked. Store locks are released before waiting. The archive owner repeats local
and native proof before recording `detached`. Detached observers cannot poll or
wake the lead after archive, request replacement or revival; observing again requires a
new explicit monitor ID. Ordinary resource admission, readiness, native capture
and file-removal checks still apply.

For a retained native CI observation, the existing `resolve` action can record
that all local observation work has ended while remote CI remains queued. Its
exact owner, evidence, native-quiescence and receipt checks still apply. It does
not assert remote completion or change the original report.

A threadless archive checks both monitor stores with read-only `require-idle`
under its admitted exclusive session lock and current package generation. Owned
records or unreadable state prevent archival. It creates no monitor archive
binding; ordinary archive readiness and removal checks still apply.

Startup reporting policy 3 adds this tool while preserving ordinary member
reporting and exact retained policy-1/2 startup proofs. A changed MCP invocation
requires the normal idle daemon cutover. Packages must publish
`monitorOperationStateSchema = 1` and `monitorOperationPolicy = 1`; packages without that contract refuse existing
operation state, including malformed state. Any observer directory, including
unreadable or malformed state, additionally requires
`monitorObserverStateSchema = 1` and `monitorObserverLifecyclePolicy = 1`. Both
source preflight and candidate activation enforce these fields before package
switch or rollback. Deploy the complete reader/writer/worker/CLI unit before
creating observer state. Once present, rollback requires an observer-capable
package; there is no destructive down-conversion or automatic record deletion.
Recovery stays forward-only and retains pending lifecycle and native submission
obligations.

### Read-only monitor inventory

`GET /api/sessions/{slug}/monitors` returns a read-only inventory bound to the
page's `X-Session-Observation` identity. Availability is `available`, `unavailable`
or `unsupported`; an available inventory may be empty. Each item distinguishes
its saved recipient, source, result and notification status from the observer's
current activity.

Resources → Monitors shows active monitors and those needing attention first,
with completed monitors in an expandable section. Links beside conversation and
Team status count monitors for that exact current recipient. Results awaiting
notification appear separately as Result ready or Results ready.

The session page shares one monitor read. It refreshes when the relevant section
is first shown, on focus and every 15 seconds while that section is visible.
Pausing the page or changing the selection aborts old reads. After 30 seconds
without a successful snapshot, after repeated failures or on page pause, the page
labels retained states as last known and excludes them from the active monitor
count. Monitors shows a delayed warning if refreshes keep failing. Servers
that read on demand offer another attempt when you reopen Monitors.
If an older server lacks the route, the page shows monitor visibility as
unsupported.

Native and direct-CI monitors contribute to the monitoring count only when their
saved recipient is the verified current recipient. A monitor saved for a previous
recipient remains attached to that recipient. Direct CI health uses the last
successful observation with a 60-second freshness budget; failed updates preserve
the last known result. Native health uses cold reads of the exact saved utility
and accepted turn. The read has a five-second total budget and at most four
concurrent native probes. It does not load workers, poll GitHub, reconcile
receipts or change monitor records.

In a protected Snajpagent session, open **Resources** and select **Clusters**,
**Reservations** or **Monitors**. The first two tabs show this session’s
cluster status and machine reservations. Only the selected tab requests
updates. The current managed package has no monitor support.

Pi records use the same projection for retained source, result and notification
facts. Its utility lookup proves submission but cannot establish current
activity, so live health is unsupported. A terminal result or accepted
notification does not prove the recipient resumed. The inventory adds no
controls, wake behavior or persisted schema.

### Monitor notification presentation

Runtime monitor notifications appear in Activity and All with a readable result
and expandable Details. Monitor results use a blue background. Messages excludes
these notifications. Copy returns the complete original notification. The exact
runtime envelope is a display hint, so a pasted valid envelope receives the same
formatting. Malformed notifications and ordinary JSON keep their existing
display. These results do not establish notification acceptance or worker
resumption.

### Monitor reporting helper compatibility

The App Server can start `team_reporting` from a different package than
`--host-profile` selects. If the helper cannot read the full inventory, compare
the launch marker with the selected profile package. Under live-package policy
5, check both the retained helper that advertises the tools and the selected
`workspace-portal team-mcp-call` handler that reads the inventory. A compatible
update preserves the original startup registration. An update that crosses a live-package policy
boundary requires the [managed cutover](workspace-updates.md). If the daemon
still starts an incompatible helper, see the [team reporting reconciliation
procedure](team-reporting-upgrade.md) and its admission and quiescence requirements. After an authorized change, verify tool
discovery and behavior in a disposable session with the same package
combination. Do not edit manifests or rosters to accommodate an older reader.
A rollback does not make that reader compatible with newer state.

## Installed team policy

An optional `teamConfig` in `lib.mkPackage` builds the installed team
catalog. Schema 6 requires `execution_access = "full_access"`. This package-wide
policy gives every member unrestricted filesystem, network and Nix daemon access,
with approvals set to `never`, including members retained from earlier catalogs.
Role instructions still define which work a member may perform. The Team tab
shows effective full access separately from the saved role access. Schemas 4 and
5 retain their role-based sandboxes.

The package applies effective execution policy when starting, resuming or forking
members and before assignments, browser sends and queue starts. Existing turns
finish with their original context. Saved rosters, prompts, models and efforts
remain unchanged. An uncertain submission keeps its original policy and message
ID until recovery resolves it; changing policy does not authorize resending it.

Native role and verification utility files from schema-6 packages set
`sandbox_mode = "danger-full-access"` and `approval_policy = "never"`.
Native queue additions can execute immediately on an already loaded member.
Both browser enqueueing and recovery assignments apply the installed execution
policy before adding that work. Cold queues remain unloaded until explicit
activation supplies the policy.
Callers still select the catalog's model and effort explicitly. Older packages
cannot load schema-6 catalogs; use the normal forward-only package transition.

The catalog supplies named presets and exact model, reasoning,
behavior, purpose, access, and instruction defaults; it is not a virtual-team
dispatcher. Site configuration may add up to eight roles per team, including
the lead. Member role names use lowercase letters and digits and are at most
32 characters long. Each member role has a purpose of `design`,
`implementation`, `review`, or `general`. The lead uses purpose `lead`.
The generic package requires instructions for every role. A site can provide
defaults for known roles and supply instructions for its own roles. A
development team needs a design owner and an independent reviewer. It can use
an implementation-purpose member, or a lead that owns design and satisfies
the implementation policy when no implementer is present. An existing
implementer must satisfy its policy; the lead cannot substitute for an invalid
implementer. Role names can differ from the built-in names. Catalog schema 5 supports an optional team-level
`initial_member_counts` object, for example `{ implementer = 2; }` in Nix.
Omitted non-lead roles have one initial member. Counts must be positive integers
for existing non-lead roles; the expanded team has at most 63 specialists and
count-bearing teams must fit `max_open_agents`. Members receive consecutive
addresses within their role, such as `implementer0` and `implementer1`. Schema-4
catalogs remain readable and keep their original interpretation and digests.
The new runtime accepts preceding creation snapshots. Older packages reject
repeated-role creation snapshots; recovery requires a compatible newer package.
Existing roster and receipt field layouts remain unchanged. Fresh selections
must fit the existing 64 KiB creating-journal contract, including JSON escaping,
the journal envelope and newline. Acceptance reserves the maximum filesystem
component length for the destination slug and checks lead overrides too. The CLI
writer rejects an oversized complete record before publishing it. Retained
snapshots keep their original validation.

The unmanaged compatibility preset `full` retains one implementer so interrupted
reservations from older packages can retry their exact lineup. Installed catalogs
own the configurable Full-team composition.

The package records
its catalog digest, and the host launch marker records the launch catalog through
the registration-plan digest. Catalog identity alone does not require a restart.
No native child-agent capacity or per-role startup
arguments are required for direct threads.

At creation, the selected preset is copied into the private schema-3 receipt
and durable roster. The expanded snapshot includes `leadInstructions` and each
member's address, model, reasoning effort, behavior, purpose, access, and exact
instructions. Retrying creation uses the snapshot, even if a
later package has different defaults. Forks copy the source prompts and bind
them to the destination session; members added later use the then-installed
catalog. Older receipts without `leadInstructions`, and rosters without
instruction fields, continue with their original role instructions. Newly
created expanded receipts require the newer package and are not readable by an
older package; this is a forward-only
package transition. Host package-switch checks accept both legacy and expanded
snapshots, including an architect's saved read-only or workspace-write access;
they do not replace saved policy with current catalog defaults.
An older Lead-designed snapshot can therefore retain an architect even when the
current catalog omits that role. Shared workspace rules and installed skills
change globally, so they can conflict with saved prompts; no prompt refresh or
existing-roster rewrite accompanies catalog changes. Team mutations remain
unavailable until the creation receipt is ready. If a member's App Server
start has an uncertain outcome, retry reconciles its registered App Server
project and refuses to start another thread when the result is ambiguous. Each
member's project is created with a durable idempotency key derived from the
workspace, session, lead thread, and member address. The roster stores the
project ID returned by App Server before attempting `thread/start`. A lost
`project/create` response can be retried with the same key; a lost
`thread/start` response is resolved by listing threads in that project. If
the project lookup or thread listing is unavailable, creation remains pending.
Fresh headless threads have no rollout until history is written, and App Server
can unload them when the creating client disconnects. Before marking a member
ready, the runtime injects one internal developer bootstrap item and verifies
its exact marker in that thread's rollout; this starts no model turn. Retained
role instructions are attached as developer instructions when the thread starts
and on later turns. They do not cause a separate model turn before the first
assignment. An uncertain injection is reconciled against that marker, never
blindly repeated.
Fork destinations receive the same bootstrap before becoming ready.

The runtime combines each member's retained role instructions with an exact
workspace, session, and member-address binding. It checks the role purpose and
configured access before starting a turn. The Team tab shows each member's
saved role access. In schemas 4 and 5, the built-in architect and reviewer roles
use a read-only sandbox;
the built-in implementer uses workspace-write. A site catalog can grant its
architect role workspace-write access to edit assigned design artifacts.
Changing that catalog does not alter existing rosters. An operator can
explicitly run `team update-access` for one ready member, choosing `read_only`
or `workspace_write`. The command requires the member thread to be idle and
validates the requested access against the member's retained purpose; an
implementer cannot become read-only, and a reviewer cannot become writable.
It preserves the member's thread, instructions, model, and effort. The member's
catalog digest is cleared to mark a manual access override, and the new
role sandbox takes effect on its next turn in schemas 4 and 5. Schema 6 keeps
full execution access regardless of that saved setting. Team model and reasoning
choices remain in the form during background conversation and roster refreshes
until they are saved or the page is reloaded.
Ordinary portal reads leave the thread's persisted instructions alone.
Assignments reapply the retained policy and use a stable
message ID for retries. In the CLI, keep the ID shown after an uncertain
assignment failure and pass it with `--message-id` when retrying.
Before reserving an assignment, the runtime compacts the original turn options
of accepted `team:` submissions. Their request digests and accepted receipts
remain available, so a retry with the same ID and exact text and options keeps
its identity. Unresolved submissions and other contexts are untouched.
Retry the same ID within the same installed package generation. A package
switch can change the retained assignment text or tool path, so an earlier
uncertain ID may be rejected rather than silently replayed. If that happens,
inspect the member transcript to determine whether the assignment arrived.
Send a new assignment with a new ID only after confirming it did not; if the
outcome remains uncertain, stop and investigate before resending.

The shared workspace daemon installs one package-owned `team_reporting` MCP
server at startup. Materialized warm threads do not accept a newly inserted MCP
server through `thread/resume`, so member turns no longer depend on late
per-thread insertion. A changed startup contract requires ordinary idle daemon
reconciliation even when the native executable is unchanged. Reporting policy 1
allows only the package-dependent command path to differ after validating both
complete invocations; the running helper dispatches through the selected profile.
Unrelated MCP
servers remain configured. New members, resumed histories and forks receive the
startup server without changing their saved model, effort, access or instructions.

Only `message` and stable `message_id` are tool arguments. The helper routes by
native `_meta.threadId`, which the pinned native server supplies for model calls
and replaces on direct tool calls. It resolves exactly one current ready,
non-retiring member in this registered workspace's validated rosters. Unknown,
ambiguous, removed, archived or malformed identities refuse delivery. Root
conversations can see the shared tool but cannot report as a member. No session
or sender can be selected through tool input.

Delivery executes on the host through the configured stable user profile's
`bin/dev-session`, with report text on stdin. The helper carries the expected
member thread and lead identity. The session lock verifies the current lead;
the team operation lock revalidates the exact current caller before delivery.
The member sandbox never runs the host locking command. Successful calls return
the bounded native submission receipt. Use a fresh message ID for each report,
and reuse that exact ID, text and options after uncertain delivery. The retained
submission ledger deduplicates retries. Tool errors never echo report text or
child stderr. Completed turns are not automatically forwarded.

Fully bound legacy `team-mcp` process flags and queued per-thread MCP policies
remain supported for recovery. They dispatch through the stable profile and
revalidate their original identities too. No roster migration or native upgrade
is required. See [reporting upgrade and recovery](team-reporting-upgrade.md) for
the first daemon-start cutover, busy deferral and managed candidate recovery.

A fork requires all source members to have finished creation, preserves the
source member snapshot, and refuses an interrupted retry if that roster
changes. Because App Server forks have no project identity,
an uncertain member-fork response is not retried automatically. Archive,
revive, and delete follow the root session lifecycle. Session quiescence checks
the lead and every ready member before archive or a package transition;
deletion moves the retired roster into private recovery storage so the slug
can be reused. Existing idle
virtual-team sessions keep their lead
conversation; the old virtual ledger is not read to construct a direct roster.
Operators can add direct members after those sessions restart.

In **Team**, select a member’s name to open their conversation. You can also
open the link in a new tab. When you can remove a member or retry removal,
the control appears beside their name.

The catalog defines a verification watcher separately from the team. The
site selects its model and effort for each fresh, operation-scoped subagent;
it is not a persistent team member.

### Managed snajpagent member admission

Managed snajpagent Teams require the same qualified application and native
output, the matching installed host authority, and explicit schema 6 full
execution access. The protected Team caller also needs operator provenance
from its transport. A saved role, a scope token or an IRC nickname grants
none of these permissions. On Linux the router accepts the nginx service's
Unix connections, and the portal recognizes the exact selected router. A
local CLI uses the selected portal executable in the portal's host mount
namespace outside managed worker units. The Linux kernel must expose the
connected peer's PID file descriptor for this proof.

In New, select snajpagent and choose a preset under **Starting team**.
On an eligible Full team, check **Manage goals automatically** to let the
lead create and update a goal for work you request. The checkbox is off by
default. If the option is unavailable and a saved draft has it checked,
clear it before you select **Create**. See
[managed snajpagent goals](automatic-goals.md#managed-snajpagent-leads) for
the Goals dialog and settings.

When the workspace offers it, choose **Codex subscription** in **New session**
to start on your subscription. You can enable Daybreak for the lead and
starting team. See [Managed lead settings](#managed-lead-settings) to
change the provider for a later turn. Private IRC
replies use the gateway. The gateway remains the default. If you start on
`codex-lb`, native fallback to the subscription applies where configured.

Where **Starting preset** is available, **Standard** uses the starting team's
usual models. **Daybreak** starts the team on the workspace's Daybreak model
at each role's preset reasoning effort. **Starting models** shows these
settings before creation. A supported model and effort chosen in **Options**
apply to the lead only.

Full teams require a native runtime that supports the shared IRC room. The
portal saves the ordered roster, lead and member settings, and each member’s
startup ID with the creation request. If you retry, it reuses that selection
and your original prompt. Keep a portal version that can read Full team
requests and receipts. Existing Solo sessions keep their original format.
New Solo sessions that start on Codex subscription also record the provider
and Daybreak choice.

On a Full team started with a supervisor that supports adding members, open
**Team → Add member**. Choose a role, model and reasoning effort. Select
**Add member** to start the worker and join it to `#team`. You can open its
conversation from the member list. The original workers stay connected.
If setup stops or the connection drops, select **Retry adding member** in
the same tab. You can reload the page first. Finish that addition before
adding another member or archiving the team.

If the supervisor predates this feature, select **Update and restart** first.
After the team resumes, you can add workers to the existing room. Full teams
support up to 12 workers in addition to the lead. The form requires the
original team catalog and an open room. Whole-team forks and teams under
special recovery keep their existing rosters.

In legacy managed Teams, adding a member first reserves its distinct
conversation. The first formal assignment starts that member and records the
original input proof before publishing Ready. Reports use the member's private
host-tool channel. Team IRC has a separate operator grant for the exact lead
and member. A withdrawn or uncertain operation retains its evidence for exact
recovery. Communication
keeps its existing pair approval and its own delivery receipt. The Team and
member views reopen the admitted roster before showing a conversation. A
replacement Team must be published before the portal can open its current
writers. See [Attaching and syncing](dev-sessions.md#attaching-and-syncing) for
terminal access to the same conversation.

When the workspace enables native fallback for a Full team, each worker can
use the Codex subscription for one request if the gateway reports an eligible
outage. The next request starts on the gateway. Private replies stay on the
gateway. Where the workspace offers fallback that uses the original effort,
starting on `codex-lb` sets up `gpt-6-sol` fallback for each agent using that
agent's initial reasoning effort. Changing the primary model or effort later
leaves the fallback setting unchanged. Run `/fallback` in the attached terminal
to check the route. The portal’s automatic provider switcher skips snajpagent
sessions.

Legacy managed IRC workers need a gateway-only configuration for the portal
to show their protected IRC history. Granting IRC access or reviving a
session preserves its saved configuration.

### Team IRC and saved private conversations

When you choose a Full team in New, the lead hosts `#team` and every member
joins automatically before the lead starts work. The agents use room mentions
to assign work, ask each other questions and report back. You can mention a
roster address such as `implementer0` to ask that agent to work. Reading history
or posting without a mention doesn’t start a task.

Open **Conversation → Team** to read `#team`. The **All** filter also shows
the shared room. Room messages show the recorded IRC time in your local
time zone when available. To assign work in a Full team, open the room in the attached
terminal and send a message with the member's exact `@nick`. Use
`dev-session team list <slug> --as-is` to see the roster.

To change one worker’s model and reasoning effort, select that worker
in **Conversation** and use the pencil in the chat heading. You can also
use the pencil in the worker’s **Team** row. The portal tries the change
immediately. If the worker is busy, **Pending** shows the requested settings.
You can close the tab. The portal applies the change when the same worker
is ready, provided its settings have stayed the same.

The lead or operator can also run these commands with the session slug
in `SESSION`.

```sh
dev-session team configure "$SESSION" implementer0 --model gpt-6.1-sol --effort xhigh --as-is
dev-session team list "$SESSION" --compact --as-is
```

The worker uses the new settings on its next request and keeps them on resume.
The change keeps the same provider, conversation, role, access and room
connection. Choose a pair from the worker’s launch configuration. If an older worker declines the CLI
command while busy, try it again at idle. If confirmation fails, check the current
settings with `team list` before retrying. A missing model means the portal
couldn’t verify the worker’s settings.

If your shell uses an older `dev-session`, [select the serving package](dev-sessions.md#starting-a-snajpagent-session) for these commands.

Older workers need a runtime that supports model changes. Updating the
portal alone leaves running workers on their original version.

Agents use `irc_state` to find the joined `#team` channel and
`irc_send` to send assignments, questions and reports to an exact `@nick`
there. The classic `dev-session team assign` command cannot send
assignments to a Full team.
A private request to an agent can start a reply-only exchange. The agent's
reply goes to the sender, and the room view contains only public messages.
If one peer disconnects, the supervisor can reconnect that peer under the
current room grant. It keeps the other links and the room history in place.
Archive withdraws the room, and a verified Revive joins the replacement
writers before they resume work.

On leads that support stepped reads, opening **Conversation** starts
loading the room alongside the transcript. Switching between **Messages**
and **Team** keeps that read in progress. A temporary connection failure
leaves the last verified messages visible until the room refreshes.
Losing access clears them.

For Full teams that support whole-room recovery, the protected Team page
includes the current room epoch and phase even while access is closed.
The browser compares independently authorized pages to check that the
team's scope, roster, permissions and conversation picker still match.
Reading the reopened room requires a fresh signed route. Conversations
and drafts keep their original binding.

For teams running on the recovery-only package, **Stop** ends the current
turn. Archive, Revive and cold restart are unavailable. The room can
reconnect while the workers are running, but the team may stay offline if a
worker exits or the host reboots.

For a manually enabled pair, the Team IRC grant applies to the selected lead
and ready member. Both writers must support private IRC before the supervisor
attaches the streams.
Use a room mention or a formal assignment for shared work. A private message
to an agent can start a separate reply-only request. The agent can reply to
the sender with an IRC notice. Messages between human operators stay in chat.

Use the attached terminal for the original operator seat to open its IRC
queries. A Fork or replacement member has its own scope. Agent correspondence
stays with the agent's private reply request. Local files and owner sockets
remain accessible to processes running as the trusted workspace account.

If a previous browser IRC send still has an unresolved receipt, open the
original operator seat's **Conversation** in the same browser tab and select
**Check IRC delivery**. The check uses the saved request and its original IRC
grant. It remains available after withdrawal while that grant still matches.
**Accepted locally** means the writer recorded the request. An unknown
result keeps the receipt for a later check. The check never sends the message.

## Team activity statistics

For managed Snajpagent conversations, expand **Details** on a tool event in
**Activity** or **All**. When the paired history reader verifies the command or
file paths and they fit the display limit, the disclosure shows them as text.
Other pages can still show the available outcome and duration.

The Team tab shows activity separately from roster state for the lead and every
retained member. In Codex and Pi, sent messages
count assistant replies and plans; received messages count conversation prompts,
including team reports. Tool calls count distinct native tool items. Lifecycle
notifications and tool results do not increase these counters. Counts cover each
conversation’s retained history. Codex excludes inherited fork turns; Pi counts
the retained linear branch, including copied fork history. Utility subagents are
not persistent roster members.

Working, waiting and idle durations are separate totals. Unobserved time stays
unclassified, and incomplete coverage is labeled. Codex timing covers the observed
session lifetime. Sleep and collaboration waits mean that execution resumes
automatically; blocking questions and approvals show the action needed from the
user. Idle means there is no current turn. Codex counts are rebuilt from native
history after a portal restart, while observed timing survives in private activity
checkpoints. Stopped and removed Codex members show the last saved snapshot without
extending its time. Missing snapshots show statistics unavailable.

The Codex activity observer watches ready members without a browser connection and
never answers requests or starts turns. Its reads share a four-request limit and
per-thread cache. Background observers wait for read capacity without retaining
session or team locks. Once admitted, they try those locks without waiting and
yield capacity on contention, so queued statistics cannot block input, lifecycle
operations or provider capture. Observation and snapshot persistence still retain
both locks until the read finishes. Team polling updates statistics cells without
replacing settings forms. The read-only `GET /api/sessions/<slug>/team-stats` resolves every live member
through the normal conversation authorization. Pi uses its admitted Activity port
without loading a conversation or sending input. Unsupported or unavailable
observations show unavailable statistics. A member awaiting its first assignment
has no measurement, rather than zero activity. Pi timing covers the current worker
attachment and remains partial; its [native activity mapping](pi-runtime.md#activity-timing)
defines the counters and observation boundary.

For managed Snajpagent, the Team tab shows totals for each ready worker
as the portal reads its retained history. **Sent** counts assistant replies
and refusals in completed responses. **Received** counts direct and queued
prompts that started a turn and steers, including team input. Automatic goal and
timer turns do not count as prompts. **Tools** counts calls that started.
**Working** includes provider and tool execution. **Idle** accumulates time
between turns. Snajpagent includes waits within a turn in its working time.

**Partial** marks incomplete coverage. When only a single turn is available,
including with older readers, **Sent** and **Tools** cover that turn and
**Idle** shows the time since it ended. A dash means the portal has no
measurement. Select **Conversation** on a member's row to open its chat.

The selected conversation shows a separate work sample with its time. An idle
writer can still have active goals. Member Send requires a writer that
preserves the first turn through compaction. On older teams, you can still read
member conversations.

With a paired History reader that supports session timing, the selected
conversation can also show **Working**, **Waiting** and **Idle** totals for
that worker. **Since fork** starts the totals at the verified fork. Provider
and tool execution count as working time. Gaps and recovery can leave part of
the timing unclassified. The current-turn display remains available when
History can verify that turn alone.

The portal requests these totals with `X-Workspace-Session-Timing: 1` on
protected Activity or selected member statistics. The totals use the existing
verified Newest read and current STATE sample. They add no requests or
background observer. Older tabs and readers keep their existing timing.

The portal can also sample whether another client held input control. The
sample has its own check time. If the check is missing or stale, the status
is unknown. Stop uses its own admission. When another client prevents a
fresh send before input was accepted, the portal keeps the draft for the
next explicit send. If delivery is uncertain, the tab checks the original
attempt when the conversation is available.

The idle waiting indicator measures time since the observed native state change
and extends it while the observation is fresh. Polling, tab changes and page
reloads preserve that interval. A real state change starts a new interval. Missing
timestamps remain unavailable, and stale observations stop extending. The
indicator does not add time to the separate totals.

Codex statistics and pending model choices use additive private records; roster
and recovery schemas stay unchanged. An older package ignores these records. A
forward recovery package retains them; an older package cannot apply pending cold
model choices.

## Session creation progress

The [session preparation contract](session-preparations.md) describes
request-ID admission, naming recovery, receipt handoff, upload
ownership and recovery for New session API callers.

New session uses Codex by default and needs an initial request or attachments
and a starting team. Options contains a custom short name and advanced lead
settings. An empty custom name generates a dated name; the CLI preview asks for
an explicit name. Installed team defaults appear as exact selected model and
reasoning values, including
when model discovery fails. Changing the starting team selects that team's
lead defaults. A manual model selection uses the model's advertised default
reasoning effort; both settings can then be changed. Reloading preserves explicit
unsent choices. Older unsent drafts with empty settings select the team's concrete
defaults, while submitted requests retain their original body for recovery.

When the selected package and workspace support Pi, the Backend control offers
Pi. Select a starting team, enter initial text or attach files, and choose
supported Model and Thinking values. A custom session name is optional; requests
with files but no text offer manual name selection. The package supplies Pi's
provider and account policy. The
[preparation contract](session-preparations.md#pi-requests) defines frozen
settings, browser recovery and package compatibility. Offering Pi does not verify
the account's provider entitlement.

The Codex starting-team composition uses the existing catalog and receipt
schemas. Its catalog must be paired with a runtime that accepts the composition;
older validators still require a separate implementer. Existing saved rosters remain
unchanged, and package updates follow the existing forward-only transition policy.

Automatic naming uses a private Codex child owned by the portal service, with a
fixed naming-only catalog and `gpt-6-luna`/`high`. Ordinary conversations keep their
existing socket and dynamic model catalog. Naming instructions tell the model
to treat the request as data and avoid tools; native tools can remain available.
Generated names use two to six words, preferably two or three. Native retries and
at most one safe fresh attempt share a 30-second budget, including queue time and
cleanup. If naming ultimately
fails, creation pauses before reservation with **Retry naming** and a custom-name
field. Attachment-only requests also need a custom name. The accepted request,
files and settings remain saved. The supported naming profile,
shutdown ownership and native diagnostic retention are described in the
[preparation contract](session-preparations.md#naming-and-reservation).

The browser saves each New session request and its file selection in its own
tab. After
an uncertain submission, inputs stay locked and Recover saved request checks
the same operation before resending identical input. Keep that tab open if
browser storage fails. The preparation page shows the accepted prompt before
scripts load, tracks naming through initialization, and redirects only after
the exact recorded session is ready. Fork and plan forms retain their existing
explicit-name flow.

The legacy creation page polls its receipt once per second and shows the
current conversation, recovery, member, prompt, terminal or verification stage.
The elapsed clock measures the whole accepted attempt. A completed stage can
show its own duration; nested durations overlap and must not be added. Team
members still initialize sequentially before the root receives its initial
request. A recovery scan can take longer than a fresh creation.

The portal enables the private stderr transport only for creation with
`DEV_WORKSPACE_CREATION_PROGRESS=1`. The Ruby helper consumes this flag and
explicitly enables it on relevant nested thread/team commands; it does not save
it in tmux, Codex settings, journals or manifests. Older helpers that emit no
progress continue with the broad initialization phase. JSON stdout and ordinary
diagnostic stderr keep their existing contracts.

A frame consists of the record separator byte `0x1e`, the exact ASCII prefix
`DEV_WORKSPACE_CREATION_PROGRESS/1 `, one UTF-8 JSON object, and LF. A complete
frame is at most 4096 bytes. It contains only `stage`, `event`, `elapsedMs` and
optional `member`. Stages are `prepare`, `conversation`, `recovery_loaded`,
`recovery_index`, `recovery_scan`, `team_member`, `prompt`, `terminal` and
`evidence`; events are `begin` and `finish`. `elapsedMs` is an integer from zero
through 86400000, zero at begin and a process-local stage duration at finish.
An optional member is a validated roster address of at most 128 ASCII bytes.
Frames contain no request text, instructions, paths or tool output.

Both nested Ruby capture and the creation-specific Go runner drain stdout and
stderr concurrently. Parsers support split and multiple frames, reject duplicate
or unknown fields and invalid values, and drain oversized records through their
newline before recognizing later frames. Candidate buffers and rejected-frame
diagnostics are bounded. Invalid or truncated frames do not change phase or
replace the child exit status; valid frames already forwarded by Ruby are not
repeated in a failure diagnostic.

Each event is bound by the subprocess callback to its workspace, slug, receipt
ID and attempt. Under the portal's operation lock, it changes only the current
running receipt's phase and update time. Duplicate phases are coalesced and an
attempt permits at most 256 phase writes. Terminal states and newer attempts
ignore delayed events. Progress cannot mark a receipt ready, change captured
settings or replace goal-attempt evidence. Ready still requires the normal
stdout result, matching durable creation proof and upload binding.

## Host module

`nixosModules.host` configures the privileged nginx and TLS substrate. Its
defaults use:

- `/var/lib/dev-workspaces/password/password`;
- `/var/lib/dev-workspaces/auth/htpasswd`;
- `/var/lib/dev-workspaces/pki`;
- `/var/lib/dev-workspaces/tls`;
- `/var/lib/dev-workspaces/public/ca.pem`;
- `/run/lock/dev-workspace-substrate.lock`.

The local operator is trusted to administer the development host. The
root/user split assigns nginx and activation files to their system lifecycle;
it does not contain a compromised operator. Remote requests still require
input validation, authentication and authorization. This trust assumption does
not extend to projects developed in the workspace or their guests.

Persistent outputs stay below `/var/lib`, runtime paths below `/run`, and the
lock file directly below `/run/lock`. Configured output directories must be
distinct and mutually non-nested. Reconciliation refuses malformed or symlinked
configured files and directories. The `tls/current` generation link is intentional.
It serializes writers with `flock`, establishes expected owners and modes, and
publishes generated files and complete TLS pairs atomically. It does not inspect
physical ancestor relationships or attempt to defend against hostile local
mounts and hardlinks.

The shared password remains `root:workspace-portal-owner` with mode `0640`,
and the CA key remains `root:root` with mode `0600`. These defaults keep their
existing lifecycle and reduce accidental changes. The nginx group can read the
generated htpasswd and leaf key. Reconciliation preserves the CA and password,
checks certificate/key pairs and requested names, and verifies leaves using
only the local CA. A weekly system service renews certificates and reloads
nginx. Retained PKI state, TLS generations and migration markers are not removed.

`services.dev-workspaces.auth.bcryptCost` sets the work factor for the generated
nginx Basic Auth hash. It accepts integers from 4 through 17 and defaults to 12.
The reconciler accepts only a hash with the declared two-digit encoded cost and
the current username and password. It creates a new salted hash when the cost
changes, while keeping the password, CA and TLS files. Repeating reconciliation
at the same cost preserves the htpasswd bytes and inode.

A lower cost is suitable only when the password is an independently generated,
secret 64-hex value from `openssl rand -hex 32`. The random credential supplies
the guessing resistance, but lowering the cost still makes each guess cheaper.
Do not apply this exception to human-chosen or reused passwords. Deploy the
module revision and its cost setting together because an older module cannot
evaluate the new option. A compatible older system generation regenerates its
declared cost after rollback, changing the hash bytes without rotating the
password. Let any in-flight reconciler from the previous generation finish
before switching, then rerun the selected generation and check its encoded cost.
If generation fails, the existing complete htpasswd remains in place; repair
the declaration or roll back and retry reconciliation.

The firewall stays closed unless `services.dev-workspaces.firewall.sourceRanges`
contains an allowed network.

## Communication tab

The [Communication tab](session-communication.md) lets the user approve or revoke
a pair of sessions and inspect their exchanges. Delivery runs in the portal
worker. Package selection follows the [communication upgrade contract](session-communication-upgrade.md).

## Deployment order

Deploy the host module before registering a workspace. Then build and select the
user-profile package, register the workspace, and verify the router and portal
units. A package transition must contain compatible cluster and runtime-authority
contracts whenever persistent state exists.

Namespace migrations are deployment-specific. Stop writers, preserve state
bytes and metadata, rewrite machine-consumed paths as one journaled operation,
then start the new generation. Rollback requires the reverse migration; old and
new namespaces must not run together.

## Development

The optional `TestFirefoxTabs` uses ordinary Firefox and Geckodriver against a
disposable HTTPS fixture. Supply exact `FIREFOX_BINARY` and `GECKODRIVER_BINARY`
store paths, Node and a headful display; Xvfb is suitable for an isolated run.
Set `PORTAL_FIREFOX_TABS_TEST=1`, then run:

```sh
nix develop --no-update-lock-file -c go -C portal test -mod=readonly \
  ./internal/web -run '^TestFirefoxTabs$' -count=1 -v
```

The runner creates 50 native tabs and records actual document visibility through
foreground switches. It requires a native background discard and restoration,
35 seconds of foreground updates and bounded attention-only reads in background
tabs. Other hidden reads and streams remain stopped after cancellation. It also
checks timely pending invalidation and recovery without reload. A lost
submission response retains its recoverable browser record; retry uses its original identity and
produces one fixture acceptance record written with fsync. The fixture uses a
stand-in for the native Codex/model backend, so this does not establish native
Codex or production performance. Firefox chrome-context access is confined to its
disposable profile for background title observation and native discard.
Driver/browser/display compatibility must be verified when this optional test runs; syntax and compilation alone do not prove acceptance.
The runner closes only its owned browser/driver and removes its temporary profile.

Ordinary `nix build .#default` packaging keeps installed-file and metadata checks
but does not run source test suites.

Evaluate the flake without building checks:

```sh
nix flake check --no-build --show-trace
```

Run the application checks with:

```sh
nix build --no-link --print-build-logs .#checks.x86_64-linux.package
```

Run all flake checks, including the NixOS VM checks, with:

```sh
nix flake check --print-build-logs
```

The NixOS smoke test in `nix/tests/host-module-idempotency.nix` covers
activation, a stable rerun, nginx authentication and proxy access, renewal,
interrupted publication, malformed state, concurrency and configuration
rollback. CI runs it with KVM on `master` and manual dispatch. Dispatch feature
VM tests after mandatory review; package and focused checks run on every push
and pull request. Keep normal dependency-update CI below the 20-minute target
and inspect cold-run timings when changing its workload.

### Cluster provider status and shutdown contract

`runtime-contract.json` publishes the provider contract. A successful `status`
command exits zero and prints its validated JSON state. Exit code
`clusterProvider.statusBusyExitCode` (75) is reserved for a concurrent transition:
providers return it promptly without a status document. The portal keeps the
last valid state and displays a local update notice. Other failures indicate
unavailable status. Readiness and credentials are replaced by the next complete
status response, including an empty response after reset.

The portal requests controls by setting `DEVCLUSTER_PORTAL_CONTROLS=1` in the
helper environment. A found schema-2 response may then include `actions`, an
array containing a unique subset of `start`, `stop` and `release`. Omission
retains legacy Release-only behavior; an empty array disables every action.
Start requires stopped state, Stop requires running or stale state, and pending
maintenance permits only Stop. Providers must omit `actions` for ordinary
readers so older portals can still validate their status documents.

`POST /api/sessions/<slug>/start-cluster`, `stop-cluster` and `release-cluster`
accept `{ "kind": "provider-id" }` and return `{ "ok": true }` after the
operation finishes. The portal selects the registered helper, checks fresh
status, and invokes `start <slug> --existing`, `stop <slug>` or `reset <slug>`.
The control environment also requests nonblocking provider locking: a busy
helper exits 75 rather than queuing a mutation. The provider must validate
retained configuration and selection under that lock for `--existing` and
refuse absent state. Archive's unconditional provider reset barrier keeps its
ordinary blocking lock behavior.

These HTTP operations retain generation, runtime and lifecycle admission checks
and reject overlapping requests for the same session/provider. Start has a
30-minute deadline; Stop uses the release shutdown budget below. Browser
disconnection leaves admitted work running; portal shutdown cancels its helper
process group. A timeout can leave a detached VM runner active, so refreshed
provider status remains the authority and Stop can clean up an owned runner.
This interface adds no persisted state or session journal format.

Schema-2 responses may include optional `webuiSource` and `maintenance`
metadata. The portal validates these objects without adding them to the rendered
cluster card. `webuiSource` contains a 40-character lowercase hexadecimal
`revision`, a boolean `dirty`, and a `kind` of `pinned` or `worktree`.
`maintenance` contains `version` (1 or 2), `mode` (`maintenance`), `phase`,
and boolean `pending`, `copied`, and `active` fields. Supported phases are
`held`, `maintenance_ready`, `copying`, `copied`, `starting_copied`, and
`released`. Only `released` has `pending: false` and `active: true`.
Pending maintenance requires `ready: false` and an empty `services` array.
Metadata requires a found schema-2 cluster. Unknown fields, incomplete metadata,
and trailing output are rejected.

Helpers that omit these metadata objects remain compatible. Portal generations
without metadata support reject responses containing either object. Deploy a
reader that accepts them together with helpers that emit them; removing one
object does not make the other compatible. This wire contract does not change
persisted cluster state or the package transition policy.

The portal gives a release/reset operation
`clusterProvider.releaseTimeoutSeconds` (180 seconds). Providers must budget
guest shutdown, forced reaping, runner cleanup, and command completion within
that ceiling. Providers own their internal shutdown budgets and test them against
the runtime contract. These fields are additive package metadata; they do not
change persisted cluster state or its transition policy.

## Sensitive sessions

Choose **Sensitive session** above **Options** when creating a session. Settings
shows **Sensitive: Yes** or **Sensitive: No**. The badge remains visible in the
session list and session page. Forks and new sessions implementing a
sensitive plan inherit the setting. Records remain local while portal access and
Codex processing retain their existing behavior. See the
[session guide](dev-sessions.md#sensitive-sessions) for storage and recovery.

## Citation links

In Codex, web citations in assistant answers appear as numbered links. Hover over a number
to see the source title. Numbers restart in each message, and repeated references
to the same URL share a number. Copy message includes ordinary Markdown links.

The shared codex-web client resolves references from retained web-tool metadata,
including sources outside the visible history page. The portal keeps the answer
visible while sources load and updates its links when resolution finishes. An
unavailable source appears as `[source unavailable]`. Literal examples in code
remain unchanged. Citation links pass through the same Markdown sanitizer as
other message links; user messages and artifact previews do not resolve citations.

Snajpagent history does not identify which URLs the citation markers refer
to. The portal shows `[source unavailable]` for each group of markers in
an answer. **Copy message** uses the same label. Code examples and your
own messages keep the original text.

The shared client's [citation contract](https://github.com/aither64/codex-web/blob/master/docs/reference.md#web-citations)
owns source extraction, offsets and history resolution. This presentation does
not change persisted conversations or require a Codex version upgrade.

## Progress status

**Settings → Automation** shows automatic progress checks, their interval, the current
concern and the lead's response. Its switch pauses or resumes automatic checks
for an existing observer member. Save interval sets a per-session interval from
1 to 1440 whole minutes; the default is 15. Check now requests one check even
while idle or paused, without enabling automatic checks or waking an idle lead.
Add or remove the member through the usual team controls. Messages use plain
text; observer output cannot add HTML.

An active progress concern shows a warning triangle beside Codex. Select it to
open or hide the details, or use Hide in the panel. Hidden details stay hidden in
the same browser tab after reload; a new concern opens them again. Hiding details
does not pause progress checks or resolve the concern.

`GET /api/sessions/<slug>/progress` returns observer availability, enabled/running
status, effective `intervalMinutes`, the last check time, the concern and
response, its warning state and any observation failure. `POST` accepts
`enabled` and/or `intervalMinutes` to change scheduling. A separate POST with
`{ "checkNow": true }` requests one check using the same ownership and deadline
rules. It refuses an already pending check or another active observer turn.
Writes require the normal exact origin, current package generation and live
session mutation admission. It does
not create a member. Status reads do not start model calls or enroll a session.
See [independent progress checks](dev-sessions.md#independent-progress-checks)
for scheduling, advisory authority and restart behavior.
