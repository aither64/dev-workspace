"use strict";

const assert = require("node:assert/strict");
const {pathToFileURL} = require("node:url");
const {
  currentCompletedPlan, planIdentity, planActionContext, pendingPlanImplementation, planRecoveryRequest, recoveryInputState, createThreadStatusBadge,
  workspaceArchivePresentation, automaticReasoningLabel, autoResolutionLabel, beforeRequestInputAction, createRequest, createSessionClient, createCodexLimitsReader,
  captureTranscriptDisclosureState, captureTranscriptViewState, hasTranscriptPagingHelpers,
  legacyTranscriptEntryKey, legacyTranscriptChanges, refreshLegacyTranscriptView, piTranscriptEntryKey, splitPiTranscriptEntries,
  cleanupCompletedDeleteStorage,
  clearSlugStorage, clearThreadStorage,
  deleteQueueAttempt, deleteRequestInputDraft,
  deleteSendAttempt, loadQueueAttempts,
  loadRequestInputDraft, loadSendAttempts, markTranscriptMessagesObserved,
  createTranscriptAcknowledgementScheduler,
  matchingSendAttempt, messageActionLabel, messageReceiptLabel, queueAttemptStorageKey,
  queueAttemptStoragePrefix, requestInputDraftStorageKey, requireQueueAttempts,
  sendAcknowledgementCandidates, sendAttemptStorageKey, shouldFollowTranscript, transcriptFollowOnScroll,
  shouldSubmitMessage, storeQueueAttempt,
  storeRequestInputDraft, storeSendAttempt, transcriptEntriesForFilter,
  transcriptEntryVisible, transcriptErrorPresentation, wrapMarkdownTables, encodeQuestionAnswer,
  fileChangeDiffs, formatElapsed, queueWaitPresentation, autoArchivePresentation, archiveFailurePresentation,
  createPromptSnooze, promptIdentity, respondWithRecovery, createReadScope, createTimingClock, activityAge, activityPresentation, activityWaitLabel, activityStatusLabel, activityStatusPresentation, teamActivityPresentation, teamWorkPresentation, indexStatusFreshForPage, indexStatusOrder,
  createLifecycleTargetState, lifecycleOperationMatches, lifecyclePresentation, lifecycleRecoveryAction, sessionTabFromHash, sessionTabFromLocation,
  configureDurableAttemptStore, creationDraftCatalogRecovery, creationSubmitEligible, effortSelectionForModelRefresh, loadCreationDraft, planSessionCreationSettings, planSessionDraftKey,
  renderCollaborationModes, storeCreationDraft, creationCLICommand, createPiConversationScope,
  createProtectedLeadClient, mountProtectedLeadConversation,
} = require("./static/app.js");

assert.equal(creationCLICommand({name:"feature", team:"delegated", model:"gpt-6-sol", effort:"xhigh"}),
  "dev-session start 'feature' --team 'delegated' --model 'gpt-6-sol' --effort 'xhigh'");
assert.equal(creationCLICommand({name:"feature", model:"gpt-6-sol", effort:"high"}),
  "dev-session start 'feature' --model 'gpt-6-sol' --effort 'high'");
assert.equal(creationCLICommand({name:"", model:"gpt-6-sol", effort:"high"}), "");
assert.equal(creationCLICommand({name:"feature",provider:"openai",model:"gpt-6-sol",effort:"high"}),
  "dev-session start 'feature' --provider 'openai' --model 'gpt-6-sol' --effort 'high'");

const archivalDiagnostic = 'command failed with exit 1: /nix/store/example/bin/workspace-portal thread require-idle\nworkspace-portal: Codex thread thread-1 is not idle (latest turn turn-1 has status "inProgress")';
const archivalState = {enabled: true, hold: false, tier: "merged", checked_at: "2026-09-14T18:01:59Z",
  eligible_at: "2026-09-21T18:01:59Z", blockers: ["Session has uncommitted worktree changes.", archivalDiagnostic]};
const archivalView = autoArchivePresentation(archivalState);
assert(archivalView.fields.find(([label]) => label === "Rule")[1].includes("once all registered branches are merged"));
assert(archivalView.fields.some(([label]) => label === "Not before"));
assert.deepEqual(archivalView.blockers, ["The session has uncommitted worktree changes.", "Codex has an active turn."]);
assert.deepEqual(archivalView.diagnostics, [archivalDiagnostic]);
for (const changes of [{enabled: false}, {hold: true}, {eligible_at: "invalid"}]) {
  assert(!autoArchivePresentation({...archivalState, ...changes}).fields.some(([label]) => label === "Not before"));
}
assert.equal(autoArchivePresentation({}).fields.find(([label]) => label === "Last check")[1], "Waiting for the first scan.");
for (const tier of ["complete", "empty"]) assert(!autoArchivePresentation({tier}).fields[1][1].startsWith("No automatic"));
const unknownArchivalError = "command failed with exit 1: <script>unexpected</script>";
assert.deepEqual(autoArchivePresentation({blockers: [unknownArchivalError]}).diagnostics, [unknownArchivalError]);
assert(!autoArchivePresentation({blockers: [unknownArchivalError]}).blockers[0].includes("script"));
assert.deepEqual(autoArchivePresentation({blockers: ["Automatic archival is disabled.", "Keep open is enabled."]}).blockers, []);
assert.deepEqual(autoArchivePresentation({blockers: ["Codex thread thread-1 has 2 pending request(s)", "Codex thread thread-1 has 1 queued message(s)"]}).blockers,
  ["Codex has pending requests.", "Codex has queued messages."]);

const workspaceArchival = workspaceArchivePresentation({policy:{enabled:false},counts:{total:3,held:1},sessions:[
  {slug:"z-broken",diagnostics:[{code:"legacy_record_invalid",category:"legacy_format",message:"Review legacy tracking."}]},
  {slug:"a-held",tier:"merged",hold:true,activity_known:true},
  {slug:"m-moved",tier:"complete",journal:{operation:"archive",phase:"tracking_committed"},diagnostics:[{code:"submission_unverified",category:"activity_unknown",message:"Submission proof is unknown."}]},
]});
assert(workspaceArchival.summary.includes("disabled"));
assert.deepEqual(workspaceArchival.rows.map(row=>row.slug),["a-held","m-moved","z-broken"]);
assert(workspaceArchival.rows[0].message.includes("Keep open"));
assert(workspaceArchival.rows[1].message.includes("tracking_committed"));
assert.equal(workspaceArchival.rows[2].href,"/z-broken/#settings-automation");
assert(workspaceArchival.rows[2].message.includes("Review legacy tracking."));
assert(workspaceArchival.rows[1].message.startsWith("Activity not verified"));
assert(workspaceArchival.rows[2].message.startsWith("Needs metadata repair"));
const workspaceReasons = workspaceArchivePresentation({sessions: [
  {slug: "repair", lifecycle: "abandoned", repair_needed: true},
  {slug: "manifest", activity_known: true, diagnostics: [{code: "manifest_unverified", category: "legacy_format"}]},
  {slug: "abandoned", lifecycle: "abandoned", activity_known: false},
  {slug: "stale", tier: "merged", activity_known: true, diagnostics: [{code: "observation_stale", category: "observation_stale"}]},
  {slug: "missing", tier: "complete"},
  {slug: "blocked", activity_known: true, diagnostics: [{code: "no_archive_rule", category: "policy", message: "Session has no automatic archive rule."}]},
  {slug: "ready", activity_known: true, tier: "empty"},
]}).rows;
const workspaceReason = slug => workspaceReasons.find(row => row.slug === slug).message;
assert(workspaceReason("repair").startsWith("Needs metadata repair"));
assert(workspaceReason("manifest").startsWith("Needs metadata repair"));
assert(workspaceReason("abandoned").startsWith("Manual archive required"));
assert(workspaceReason("stale").startsWith("Activity not verified"));
assert(workspaceReason("missing").startsWith("Activity not verified"));
assert(workspaceReason("blocked").startsWith("Session has no automatic archive rule."));
assert(workspaceReason("ready").startsWith("14 days"));
assert(!workspaceReasons.some(row => row.message.includes("No eligible rule")));
assert.deepEqual(autoArchivePresentation({activity_known:false,diagnostics:[{code:"submission_unverified",category:"activity_unknown",message:"Submission proof is unknown."}]}).blockers,["Submission proof is unknown."]);

const archiveOperation = {kind: "archive", state: "paused", options: {journalId: "journal-1"}};
const failedArchive = {identity: "thread-1", operation: {id: "journal-1", identity: "thread-1"},
  result: "deferred", checked_at: "2026-09-16T20:02:12Z",
  blockers: ["command failed with exit 124: /nix/store/example/bin/workspace-portal thread retire"]};
const lastArchiveFailure = {message: "Closing the conversation timed out.", attemptedAt: failedArchive.checked_at};
assert.deepEqual(archiveFailurePresentation(archiveOperation, failedArchive, "thread-1"), lastArchiveFailure);
const semanticArchiveFailure = {...failedArchive,identity:"bound-directory-target",root_thread_id:"thread-1",
  operation:{id:"journal-1",identity:"bound-directory-target",identity_version:1,root_thread_id:"thread-1"},
  diagnostics:[{code:"archive_proof_failed",category:"tracking",message:"Exact tracking proof is unavailable."}]};
assert.equal(archiveFailurePresentation(archiveOperation,semanticArchiveFailure,"thread-1").message,"Exact tracking proof is unavailable.");
const actualArchiveFailure = {...semanticArchiveFailure,
  journal: {operation: "archive", phase: "clusters_released"},
  last_attempt_at: "2026-10-07T12:06:43Z",
  last_attempt_error: "archived tracking changed during recovery: example",
  diagnostics: [
    {code: "archive_proof_failed", category: "tracking", message: "Archival proof failed; retry after resolving the recorded failure."},
    {code: "archive_operation_pending", category: "lifecycle_pending", message: "An accepted lifecycle operation needs its recorded retry."},
    {code: "observation_stale", category: "observation_stale", message: "The cached observation is older than two hours."},
  ]};
assert.deepEqual(autoArchivePresentation(actualArchiveFailure).blockers,
  ["Archiving session records: archived tracking changed during recovery: example"]);
assert.deepEqual(autoArchivePresentation(actualArchiveFailure).diagnostics, [actualArchiveFailure.last_attempt_error]);
assert.deepEqual(autoArchivePresentation({...actualArchiveFailure, journal: null,
  last_attempt_error: "sample/sample: feature branch is not present on origin",
  diagnostics: [{code: "cleanup_proof_failed", category: "merge_proof", message: "Cleanup or exact merge proof is not satisfied."}]}).blockers,
  ["sample/sample: feature branch is not present on origin"]);
assert.deepEqual(archiveFailurePresentation(archiveOperation, actualArchiveFailure, "thread-1"), {
  message: "Archiving session records: archived tracking changed during recovery: example",
  attemptedAt: actualArchiveFailure.last_attempt_at,
});
assert.deepEqual(autoArchivePresentation({...actualArchiveFailure,
  last_attempt_error: "command failed with exit 1: fixture\nworkspace-portal: retained thread has queued messages"}).blockers,
  ["Archiving session records: workspace-portal: retained thread has queued messages"]);
assert.equal(archiveFailurePresentation(archiveOperation,{...semanticArchiveFailure,identity:"replacement-directory"},"thread-1"),null);

assert.deepEqual(archiveFailurePresentation({...archiveOperation, state: "running"}, failedArchive, "thread-1"), lastArchiveFailure);
assert.deepEqual(archiveFailurePresentation(archiveOperation, {...failedArchive,
  blockers: ["command failed with exit 1: workspace-portal thread retire\nfind session conversation: context deadline exceeded"]}, "thread-1"), lastArchiveFailure);
for (const changes of [{state: "complete"}, {kind: "delete"}, {options: {journalId: "another"}}, {options: {}}]) {
  assert.equal(archiveFailurePresentation({...archiveOperation, ...changes}, failedArchive, "thread-1"), null);
}
for (const changes of [{identity: "another"}, {operation: {id: "journal-1", identity: "another"}},
  {result: "archived"}, {checked_at: "invalid"}, {blockers: []}, {operation: null}]) {
  assert.equal(archiveFailurePresentation(archiveOperation, {...failedArchive, ...changes}, "thread-1"), null);
}
assert.equal(archiveFailurePresentation(archiveOperation, failedArchive, ""), null);
assert.equal(archiveFailurePresentation(archiveOperation, null, "thread-1"), null);
assert(!archiveFailurePresentation(archiveOperation, {...failedArchive, blockers: [unknownArchivalError]}, "thread-1").message.includes("script"));

const historicalPlan = {turnId: "old", kind: "plan", turnStatus: "completed", text: "Plan"};
for (const latestTurnId of [undefined, "ordinary", "empty", "failed", "interrupted"]) {
  assert.equal(currentCompletedPlan({latestTurnId, entries: [historicalPlan]}), undefined);
}
assert.equal(currentCompletedPlan({latestTurnId: "old", entries: [historicalPlan]}), historicalPlan);
for (const turnStatus of ["inProgress", "failed", "interrupted"]) {
  assert.equal(currentCompletedPlan({latestTurnId: "new", entries: [historicalPlan,
    {...historicalPlan, turnId: "new", turnStatus}]}), undefined);
}
assert.notEqual(planIdentity("old", "same-digest"), planIdentity("new", "same-digest"));

assert.deepEqual(recoveryInputState({state: "idle", executionHeld: true}, true),
  {state: "idle", executionHeld: true, reason: "", ready: true});
assert.equal(recoveryInputState({state: "waiting", executionHeld: true}, true).ready, true);
for (const state of ["active", "idle", "waiting"]) {
  const input = recoveryInputState({state, executionHeld: true, inputBlockedReason: "Saved work needs a choice."}, true);
  assert.equal(input.ready, false); assert.equal(input.reason, "Saved work needs a choice.");
  assert.equal(input.executionHeld, true);
}
for (const state of ["stopped", "recovering", "failed", "unavailable", "future"]) {
  assert.equal(recoveryInputState({state}, true).ready, false);
}
assert.equal(recoveryInputState({state: "active"}, true).executionHeld, false);
assert.equal(recoveryInputState({state: "idle"}, true).executionHeld, true);
assert.equal(recoveryInputState({state: "waiting"}, true).ready, false, "legacy held state cannot imply new safe admission");
assert.equal(recoveryInputState({state: "waiting", executionHeld: true, error: "Identity changed"}, true).ready, false);
assert.equal(recoveryInputState({state: "idle", executionHeld: false}, false).ready, false);

const idleRecovery = Object.freeze({state: "idle", executionHeld: true});
for (const recoveryFirst of [false, true]) {
  const badge = {}, renderer = createThreadStatusBadge(badge, "thread-a");
  const read = renderer.capture();
  if (recoveryFirst) renderer.recovery(read, idleRecovery);
  renderer.transcript("thread-a", "notLoaded");
  if (!recoveryFirst) renderer.recovery(read, idleRecovery);
  assert.equal(badge.textContent, "Idle", "either response order uses same-thread idle proof");
  assert.equal(badge.className, "badge ");
  assert.equal(idleRecovery.executionHeld, true);
  assert.equal(recoveryInputState(idleRecovery, true).executionHeld, true);
}
const badge = {}, badgeRenderer = createThreadStatusBadge(badge, "thread-a");
badgeRenderer.transcript("thread-a", "notLoaded");
assert.equal(badge.textContent, "notLoaded", "unloaded alone does not prove idle");
for (const recovery of [null, {}, {noticeDismissed: true},
  {state: "active"}, {state: "waiting", noticeDismissed: true},
  {state: "interrupted"}, {state: "unavailable"}, {state: "unknown"},
  {...idleRecovery, workKind: "queue"}, {...idleRecovery, workKind: "goal"},
  {...idleRecovery, error: "Cannot verify"}, {...idleRecovery, inputBlockedReason: "Saved work"}]) {
  badgeRenderer.recovery(badgeRenderer.capture(), idleRecovery);
  assert.equal(badge.textContent, "Idle");
  badgeRenderer.recovery(badgeRenderer.capture(), recovery);
  assert.equal(badge.textContent, "notLoaded", "blockers and uncertainty clear idle proof");
}
const oldRead = badgeRenderer.capture();
badgeRenderer.recovery(oldRead, idleRecovery);
badgeRenderer.selectThread("thread-b");
assert.notEqual(badge.textContent, "Idle", "thread selection immediately clears the label");
badgeRenderer.transcript("thread-b", "notLoaded");
badgeRenderer.recovery(oldRead, idleRecovery);
assert.equal(badge.textContent, "notLoaded");
badgeRenderer.transcript("thread-a", "notLoaded");
badgeRenderer.recovery(oldRead, idleRecovery);
assert.equal(badge.textContent, "notLoaded", "A to B to A cannot revive an old reply");
for (const nativeStatus of ["active", "unavailable", undefined]) {
  const read = badgeRenderer.capture();
  badgeRenderer.recovery(read, idleRecovery);
  badgeRenderer.transcript("thread-a", nativeStatus);
  assert.equal(badge.textContent, nativeStatus || "Connected");
  assert.equal(badge.className, `badge ${nativeStatus === "active" ? "active" : ""}`);
  badgeRenderer.transcript("thread-a", "notLoaded");
  badgeRenderer.recovery(read, idleRecovery);
  assert.equal(badge.textContent, "notLoaded", "new activity or uncertainty invalidates an older idle reply");
}
const pendingIdleRead = badgeRenderer.capture();
badgeRenderer.recovery(badgeRenderer.capture(), {state: "active"});
badgeRenderer.recovery(pendingIdleRead, idleRecovery);
assert.equal(badge.textContent, "notLoaded", "newer recovery activity invalidates an older idle reply");
const unknownBadge = {}, unknownRenderer = createThreadStatusBadge(unknownBadge, "");
const unknownRead = unknownRenderer.capture();
unknownRenderer.transcript("thread-a", "notLoaded");
unknownRenderer.recovery(unknownRead, idleRecovery);
assert.equal(unknownBadge.textContent, "notLoaded", "a read begun without a thread cannot prove idle");

assert.equal(pendingPlanImplementation([{message: "Implement the plan."}], "turn", "current"), false);
assert.equal(pendingPlanImplementation([{message: "Implement the plan.", context: "plan:turn:older"}], "turn", "current"), false);
assert.equal(pendingPlanImplementation([{message: "Implement the plan.", context: "plan:turn:current"}], "turn", "current"), true);

assert.equal(pendingPlanImplementation([{message: "Implement the plan.", context: planActionContext("old", "same")}], "new", "same"), false);
assert.equal(pendingPlanImplementation([{message: "Implement the plan.", context: "plan:same"}], "new", "same"), false);
assert.equal(matchingSendAttempt([{id: "old-id", message: "Implement the plan.", context: planActionContext("old", "same"), state: "accepted"}], "Implement the plan.", planActionContext("new", "same")), undefined);

assert.deepEqual(planRecoveryRequest({id: "legacy", message: "Implement the plan.", context: `plan:${"a".repeat(64)}`}), {
  action: "recover", planSha256: "a".repeat(64), clientUserMessageId: "legacy",
});
assert.equal(planRecoveryRequest({id: "new", message: "Implement the plan.", context: planActionContext("turn", "a".repeat(64))}), null);

assert.equal(planRecoveryRequest({id: "new", message: "Implement the plan.", context: planActionContext("turn", "a".repeat(64))}, "turn"), null);
assert.deepEqual(planRecoveryRequest({id: "old", message: "Implement the plan.", context: planActionContext("old-turn", "a".repeat(64))}, "new-turn"), {
  action: "recover", planContextVersion: 2, planTurnId: "old-turn", planSha256: "a".repeat(64), clientUserMessageId: "old",
});

const baseURL = process.argv[2];
if (!baseURL) throw new Error("browser contract test requires the server URL");
const unitOnly = baseURL === "--unit";
const testBaseURL = unitOnly ? "http://127.0.0.1" : baseURL;
const origin = new URL(testBaseURL).origin;
const allowedOrigin = process.argv[3] || origin;
const fetchRequest = (path, options = {}) => fetch(new URL(path, testBaseURL), {
  ...options,
  headers: {Origin: allowedOrigin, ...(options.headers || {})},
});
const request = createRequest(fetchRequest);
const conversationModulePath = process.argv[4];
if (!conversationModulePath) throw new Error("browser contract test requires the shared browser module");

(async () => {
await require("./preparation_browser_contract_test.cjs")();
const conversationAssets = await import(pathToFileURL(conversationModulePath).href);
// Keep the protected shell on its single same-origin read using the pinned
// history and synchronization modules. Timers are driven explicitly.
{
  class Element extends EventTarget {
    constructor(tag = "") {
      super();
      this.tag = tag;
      this.ownerDocument = page;
      this.dataset = {};
      this.childNodes = [];
      this.classList = {toggle() {}};
      this.attributes = new Map();
    }
    get firstChild() { return this.childNodes[0] ?? null; }
    get children() { return this.childNodes.filter(node => node instanceof Element); }
    get isConnected() { return this.parentNode !== null && this.parentNode !== undefined; }
    getBoundingClientRect() { return this.parentNode?.childRect?.(this) ?? {top: 0, bottom: 0}; }
    get textContent() { return this.childNodes.map(node => node.textContent).join(""); }
    set textContent(value) { this.replaceChildren(...(value ? [{nodeType: 3, textContent: value}] : [])); }
    append(...nodes) {
      for (const node of nodes) {
        if (node.parentNode) node.parentNode.childNodes = node.parentNode.childNodes.filter(child => child !== node);
        node.parentNode = this;
        this.childNodes.push(node);
      }
    }
    insertBefore(node, reference) {
      if (node === reference) return;
      node.remove();
      const index = reference === null ? this.childNodes.length : this.childNodes.indexOf(reference);
      assert(index >= 0);
      node.parentNode = this;
      this.childNodes.splice(index, 0, node);
    }
    replaceChildren(...nodes) {
      for (const child of this.childNodes) child.parentNode = null;
      this.childNodes = [];
      this.append(...nodes);
    }
    querySelector(tag) { return this.children.find(node => node.tag === tag) ?? null; }
    remove() {
      if (this.parentNode) this.parentNode.childNodes = this.parentNode.childNodes.filter(node => node !== this);
      this.parentNode = null;
    }
    setAttribute(name, value) { this.attributes.set(name, value); }
    hasAttribute(name) { return this.attributes.has(name); }
  }
  class MutationObserver {
    observe() {}
    disconnect() {}
  }
  const navigations = [];
  const browser = Object.assign(new EventTarget(), {
    MutationObserver, location: {hash: "", search: "", replace: path => navigations.push(path)},
  });
  const page = Object.assign(new EventTarget(), {hidden: false});
  const entries = new Element(), notice = new Element();
  page.createElement = tag => new Element(tag);
  page.getElementById = id => ({"transcript-entries": entries, "conversation-connection": notice})[id];
  page.querySelectorAll = () => [];
  page.querySelector = () => null;
  const body = {dataset: {session: "original-lead", conversationScope: "a".repeat(64)}};
  let sync, runTimer, runImmediate, clock = Date.now(), warningMs = 0, reads = 0, retries = 0, mode = "ready", started, finish;
  const sharedAssets = {...conversationAssets,
    createTranscriptCopyButton: () => new Element(),
    createConversationSync: options => {
      const timers = new Map();
      let nextTimer = 0;
      const fire = delay => {
        const immediate = [...timers].find(([, timer]) => timer.delay === delay);
        if (!immediate) return false;
        const [id, timer] = immediate;
        timers.delete(id);
        timer.callback();
        return true;
      };
      runTimer = fire;
      runImmediate = () => fire(0);
      sync = conversationAssets.createConversationSync({...options,
        EventSource: class { constructor() { assert.fail("protected shell opened an event stream"); } },
        policy: {...options.policy, warningMs}, now: () => clock,
        setTimeout(callback, delay) {
          const id = ++nextTimer;
          timers.set(id, {callback, delay});
          return id;
        },
        clearTimeout: id => timers.delete(id),
      });
      const retry = sync.retry;
      sync.retry = () => { retries++; return retry(); };
      return sync;
    },
  };
  const pageResult = {threadId: "exact-owner", status: "idle", hasOlder: false, olderCursor: null,
    entries: [
      {itemId: "event/4/input_received", kind: "userMessage", text: "prompt [masked]"},
      {itemId: "b".repeat(32)+"/0", kind: "agentMessage", text: "answer [masked]", html: "<img src=private>"},
    ]};
  const request = async (path, options) => {
    reads++;
    assert.equal(path, "/codex/conversations/original-lead/thread/page");
    assert.equal(options.headers["X-Workspace-Conversation-Scope"], "a".repeat(64));
    assert.equal(options.mode, "same-origin");
    assert.equal(options.redirect, "error");
    assert.equal(options.cache, "no-store");
    if (mode === "revoked") throw Object.assign(new Error("revoked"), {status: 404, code: "conversation_scope_retired"});
    if (mode === "busy") throw Object.assign(new Error("busy"), {status: 404});
    if (mode === "older") return {...pageResult, hasOlder: true, olderCursor: "unused"};
    if (mode === "waiting") {
      started(options.signal);
      await new Promise(resolve => { finish = resolve; });
    }
    return pageResult;
  };
  const oldNode = globalThis.Node;
  globalThis.Node = {TEXT_NODE: 3};
  try {
    mountProtectedLeadConversation({body, page, browser, assets: sharedAssets, request});
    assert.equal(await sync.refresh(), true);
    assert.deepEqual(entries.childNodes.map(row => row.textContent), ["prompt [masked]", "answer [masked]"]);
    const first = entries.childNodes[0];
    assert.equal(await sync.refresh(), true);
    assert.equal(entries.childNodes[0], first);

    const client = createProtectedLeadClient({slug: body.dataset.session, scope: body.dataset.conversationScope, request});
    assert.throws(() => client.threadPage({cursor: "older"}), /Couldn’t load the conversation\./);
    assert.throws(() => client.thread(), /Couldn’t load the conversation\./);
    assert.equal(reads, 2);

    mode = "older";
    assert.equal(await sync.refresh(), false);
    assert.equal(entries.textContent, "");
    mode = "ready";
    assert.equal(await sync.refresh(), true);

    mode = "waiting";
    const began = new Promise(resolve => { started = resolve; });
    const inFlight = sync.refresh();
    const signal = await began;
    const retained = [...entries.childNodes];
    assert.equal(notice.hidden, true, "a pending read must not show a connection warning");
    assert.equal(entries.inert, false, "a pending read must keep the rendered rows usable");
    browser.dispatchEvent(new Event("pagehide"));
    assert.equal(signal.aborted, true);
    finish();
    assert.equal(await inFlight, false);
    assert.deepEqual(entries.childNodes, retained);
    sync.destroy();

    mode = "ready";
    mountProtectedLeadConversation({body, page, browser, assets: sharedAssets, request});
    assert.equal(await sync.refresh(), true);
    assert.equal(entries.childNodes.length, 2);
    const busyReads = reads;
    mode = "busy";
    assert.equal(await sync.refresh(), false);
    assert.equal(reads, busyReads + 1, "legacy fallback must fail locally");
    assert.equal(entries.textContent, "");
    notice.childNodes.at(-1).dispatchEvent(new Event("click"));
    assert.equal(retries, 1, "a transient failure must retry the same scope");
    assert.deepEqual(navigations, []);
    const busyRetry = notice.childNodes.at(-1);
    mode = "revoked";
    assert.equal(await sync.refresh(), false);
    assert.equal(reads, busyReads + 2, "retired scope used an unexpected fallback request");
    assert.equal(entries.textContent, "");
    assert.deepEqual(navigations, [], "retirement must not navigate automatically");
    const retiredReads = reads;
    assert.equal(await sync.refresh(), false);
    assert.equal(reads, retiredReads, "retirement must stop reads using the dead token");
    assert.match(notice.textContent, /Couldn’t load the conversation\./);
    assert.ok(!notice.childNodes.includes(busyRetry), "retirement must remove the transient Retry");
    assert.deepEqual(navigations, [], "a shell without continuity evidence must stay on hold");
    sync.destroy();

    const before = reads;
    mountProtectedLeadConversation({body, page, browser, assets: {...sharedAssets, readTranscriptPage: undefined}, request});
    assert.match(entries.textContent, /Couldn’t load the conversation\./);
    assert.equal(reads, before);

    const pair = (sequence, key, label) => [
      {itemId: `event/${sequence}/input_received`, kind: "userMessage", text: `${label} prompt [masked]`},
      {itemId: key.repeat(32) + "/0", kind: "agentMessage", text: `${label} answer [masked]`},
    ];
    const privatePage = (rows, cursor = null) => ({threadId: pageResult.threadId, status: "idle", entries: rows, hasOlder: cursor !== null, olderCursor: cursor});
    const protectedResponse = (value, frontier, status = 200) =>
      new Response(JSON.stringify(value), {status, headers: frontier ? {"X-Workspace-Send-Frontier": frontier} : {}});
    const mountedPaging = (fetchRequest, turns = false, viewport = null, earlier = false, interval = false, memberScope = "", filters = []) => {
      const tab = Object.assign(new EventTarget(), {hidden: false});
      const window = Object.assign(new EventTarget(), {
        MutationObserver, CustomEvent, location: {hash: "", search: memberScope ? "?member=implementer0" : "",
          replace: path => navigations.push(path)},
      });
      const elements = Object.fromEntries(["transcript-entries", "conversation-connection", "load-older",
        "repair-history", "history-controls", "older-controls", "protected-transcript-source", "protected-history-interval-warning"].map(id => [id, new Element()]));
      if (memberScope) elements["codex-member"] = Object.assign(new Element(), {closest: () => ({}),
        options: [{value: "implementer0", dataset: {memberScope}}]});
      tab.createElement = () => new Element();
      tab.getElementById = id => id === "transcript" ? viewport : elements[id];
      tab.querySelectorAll = selector => selector === "#transcript-filters [data-transcript-filter]" ? filters : [];
      tab.querySelector = selector => interval && selector === 'meta[name="protected-conversation-binding"]' ?
        {content: "a".repeat(64), hasAttribute: () => false,
          dataset: {scope: target.dataset.conversationScope, protectedHistoryProjection: "interval-v1"}} : null;
      const target = Object.assign(new Element(), {dataset: {...body.dataset, protectedPaging: "true", protectedTurns: String(turns)}});
      if (earlier || interval) target.dataset.sessionBackend = "snajpagent";
      const view = mountProtectedLeadConversation({body: target, page: tab, browser: window, assets: sharedAssets,
        request: createRequest((path, options) => {
          assert.equal(options.headers.get("X-Workspace-Conversation-Scope"), memberScope || target.dataset.conversationScope);
          const url = new URL(path, "https://workspace.example.test");
          if (memberScope) {
            assert.equal(url.pathname, "/api/sessions/original-lead/team-thread");
            assert.equal(url.searchParams.get("member"), "implementer0");
          } else assert.equal(url.pathname, "/codex/conversations/original-lead/thread/page");
          assert.equal(options.headers.get("X-Workspace-History-Accept"), interval ? "interval-v1" : earlier ? "earlier-v1" : null);
          return fetchRequest(url.searchParams.get("cursor"), options.signal);
        })});
      return {tab, window, target, elements, view, sync, runImmediate};
    };
    const latest = pair(13, "c", "Latest");
    const original = pair(4, "b", "Original");
    const tokenA = "1".repeat(64), tokenB = "2".repeat(64), stale = "3".repeat(64), tokenTab = "4".repeat(64);
    {
      const busy = () => new Response("{}", {status: 503, headers: {"Retry-After": "1"}});
      let reply = busy;
      warningMs = conversationAssets.refreshPolicy.warningMs;
      const fixture = mountedPaging(() => reply());
      warningMs = 0;
      const rows = fixture.elements["transcript-entries"];
      const warning = fixture.elements["conversation-connection"];
      assert.equal(await fixture.sync.refresh(), false);
      assert.equal(warning.hidden, true, "a brief lock wait is not a failed cold load");
      reply = () => protectedResponse(privatePage(latest), tokenA);
      assert.equal(await fixture.sync.refresh(), true);
      const first = rows.firstChild;
      reply = busy;
      assert.equal(await fixture.sync.refresh(), false);
      assert.equal(rows.firstChild, first);
      assert.equal(rows.inert, true);
      assert.equal(fixture.view.sendFrontier(), "");
      assert.equal(warning.hidden, true);
      reply = () => protectedResponse(privatePage(latest), tokenB);
      assert.equal(await fixture.sync.refresh(), true);
      assert.equal(rows.inert, false);
      assert.equal(fixture.view.sendFrontier(), tokenB);
      reply = () => protectedResponse({}, undefined, 404);
      assert.equal(await fixture.sync.refresh(), false);
      assert.equal(rows.children.length, 0);
      fixture.sync.destroy();
    }
    {
      let calls = 0, release, pending;
      const fixture = mountedPaging((cursor, signal) => {
        calls++;
        if (calls === 2) return new Promise(resolve => { release = resolve; pending = signal; });
        return protectedResponse(privatePage(calls === 1 ? original : latest), calls === 1 ? tokenA : tokenB);
      });
      assert.equal(await fixture.sync.refresh(), true);
      for (let i = 0; i < 20; i++) {
        clock += 1000;
        assert.ok(runTimer(1000));
        assert.equal(runImmediate(), false, "an idle clock tick fetched history");
      }
      const sleeping = fixture.sync.refresh();
      await new Promise(resolve => setImmediate(resolve));
      clock += 20_000; // Still visible, no browser lifecycle or network event.
      assert.ok(runTimer(1000));
      assert.ok(pending.aborted, "sleep left a pre-wake request in flight");
      assert.match(fixture.elements["transcript-entries"].textContent, /Original/);
      fixture.window.dispatchEvent(new Event("focus"));
      fixture.window.dispatchEvent(new Event("online"));
      assert.ok(runImmediate());
      await new Promise(resolve => setImmediate(resolve));
      release(protectedResponse(privatePage(original), stale));
      assert.equal(await sleeping, false);
      assert.equal(fixture.view.sendFrontier(), tokenB);
      assert.match(fixture.elements["transcript-entries"].textContent, /Latest/);
      assert.equal(calls, 3);
      assert.equal(runImmediate(), false);
      fixture.sync.destroy();
    }
    let newestPage = protectedResponse(privatePage(latest, "old"), tokenA);
    let delayed, startDelay;
    const firstTab = mountedPaging(cursor => {
      if (cursor === "old") return protectedResponse(privatePage(original), stale);
      if (startDelay) return new Promise(resolve => { delayed = resolve; startDelay(); });
      return newestPage;
    });
    const firstEntries = firstTab.elements["transcript-entries"];
    assert.equal(await firstTab.sync.refresh(), true);
    assert.equal(firstTab.view.sendFrontier(), tokenA);
    const unchangedRow = firstEntries.childNodes[0];
    newestPage = protectedResponse(privatePage(latest, "old"), tokenB);
    assert.equal(await firstTab.sync.refresh(), true);
    assert.equal(firstEntries.childNodes[0], unchangedRow);
    assert.equal(firstTab.view.sendFrontier(), tokenB, "unchanged rows must adopt their current rendered bound");

    const secondTab = mountedPaging(() => protectedResponse(privatePage(latest, "old"), tokenTab));
    assert.equal(await secondTab.sync.refresh(), true);
    assert.equal(secondTab.view.sendFrontier(), tokenTab);
    assert.equal(firstTab.view.sendFrontier(), tokenB, "selection crossed tabs");
    firstTab.elements["load-older"].dispatchEvent(new Event("click"));
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(firstEntries.childNodes.length, 4);
    assert.equal(firstTab.view.sendFrontier(), tokenB, "Older replaced the displayed Newest selection");

    const startedLate = new Promise(resolve => { startDelay = resolve; });
    const lateRead = firstTab.sync.refresh();
    await startedLate;
    firstTab.tab.hidden = true;
    firstTab.tab.dispatchEvent(new Event("visibilitychange"));
    assert.equal(firstTab.view.sendFrontier(), "");
    startDelay = null;
    firstTab.tab.hidden = false;
    firstTab.tab.dispatchEvent(new Event("visibilitychange"));
    newestPage = protectedResponse(privatePage(latest, "old"), tokenA);
    assert.equal(await firstTab.sync.refresh(), true);
    delayed(protectedResponse(privatePage(latest, "old"), stale));
    assert.equal(await lateRead, false);
    assert.equal(firstTab.view.sendFrontier(), tokenA, "an older response published after the newer render");
    assert.equal(secondTab.view.sendFrontier(), tokenTab);

    newestPage = protectedResponse(privatePage([{...latest[0], text: "changed overlap"}, latest[1]], "old"), stale);
    assert.equal(await firstTab.sync.refresh(), false);
    assert.equal(firstTab.view.sendFrontier(), "");
    assert.equal(firstEntries.textContent, "");
    firstTab.sync.destroy();
    secondTab.target.dataset.conversationScope = "e".repeat(64);
    assert.equal(secondTab.view.sendFrontier(), "");
    secondTab.sync.destroy();

    const settle = () => new Promise(resolve => setImmediate(resolve));
    {
      const sealed = (rows, turn) => rows.map(row => ({...row, turnId: turn.repeat(32), turnStatus: "completed"}));
      const intervalPage = (rows, cursor = null, headers = {}) => new Response(JSON.stringify(privatePage(rows, cursor)),
        {headers: {"X-Workspace-History-Projection": "interval-v1", ...headers}});
      const olderRows = sealed(original, "b");
      const newestRows = sealed(latest, "c");
      const calls = [];
      let newest = () => intervalPage([]);
      const fixture = mountedPaging(cursor => {
        calls.push(cursor);
        return cursor === "interval-older" ? intervalPage(olderRows) : newest();
      }, true, null, false, true);
      const warning = fixture.elements["protected-history-interval-warning"];
      const older = fixture.elements["load-older"];
      assert.equal(await fixture.sync.refresh(), true);
      assert.equal(warning.hidden, false, "an empty interval still describes a gap");
      assert.equal(older.hidden, true);
      newest = () => intervalPage(newestRows, "interval-older");
      assert.equal(await fixture.sync.refresh(), true);
      assert.equal(warning.hidden, false);
      assert.equal(older.hidden, false);
      older.dispatchEvent(new Event("click"));
      await settle();
      assert.equal(calls.at(-1), "interval-older");
      assert.equal(warning.hidden, false);
      assert.equal(older.hidden, true);
      assert.equal(fixture.view.sendFrontier(), "");
      for (const bad of [
        () => protectedResponse(privatePage(newestRows), undefined),
        () => intervalPage(newestRows, null, {"X-Workspace-History-Earlier-Bound": tokenA}),
        () => intervalPage(newestRows, null, {"X-Workspace-Send-Frontier": tokenA}),
        () => protectedResponse({error: "denied"}, undefined, 403),
      ]) {
        newest = bad;
        assert.equal(await fixture.sync.refresh(), false);
        assert.equal(warning.hidden, true);
        assert.equal(fixture.view.sendFrontier(), "");
      }
      fixture.sync.destroy();
      const old = mountedPaging(() => intervalPage([]), true, null, true);
      assert.equal(await old.sync.refresh(), false, "an unbound tab cannot consume a recovered page");
      assert.equal(old.elements["protected-history-interval-warning"].hidden, true);
      old.sync.destroy();
      const memberScope = "e".repeat(64);
      let memberStatus = "unknown", memberHeaders = {}, memberCode = 200, memberReads = 0;
      const selected = mountedPaging(() => {
        memberReads++;
        return new Response(JSON.stringify({member: "implementer0", transcript: {
          ...privatePage([]), threadId: memberScope, status: memberStatus,
        }}), {status: memberCode, headers: {"X-Workspace-History-Projection": "interval-v1", ...memberHeaders}});
      }, true, null, false, true, memberScope);
      const memberWarning = selected.elements["protected-history-interval-warning"];
      assert.equal(await selected.sync.refresh(), true, "Ready member uses its own scope and wrapped interval");
      assert.equal(memberWarning.hidden, false);
      memberStatus = "idle";
      assert.equal(await selected.sync.refresh(), false, "a lead status cannot stand in for the selected member");
      memberStatus = "unknown";
      memberHeaders = {"X-Workspace-Send-Frontier": ""};
      assert.equal(await selected.sync.refresh(), false);
      memberHeaders = {};
      memberCode = 404;
      const beforeDenial = memberReads;
      assert.equal(await selected.sync.refresh(), false);
      assert.equal(memberReads, beforeDenial + 1, "denied recovery must not probe or fall back to another source");
      assert.equal(memberWarning.hidden, true);
      selected.sync.destroy();
    }
    {
      const closed = (rows, turn) => rows.map(row => ({...row, turnId: turn.repeat(32), turnStatus: "completed"}));
      const complete = closed(latest, "c"), earlier = closed(original, "b");
      const older = closed(pair(2, "a", "Earliest"), "a");
      const bound = "e".repeat(64), crossed = "f".repeat(64);
      const partial = ({rows = earlier, cursor = "prefix-older", token = bound, extra, headers} = {}) => new Response(
        JSON.stringify({...privatePage(rows, cursor), status: "unknown", ...extra}), {headers: {
          "X-Workspace-History-Projection": "earlier-v1",
          "X-Workspace-History-Earlier-Bound": token, ...headers,
        }});
      let newest = () => protectedResponse(privatePage(complete, "normal-older"), tokenA);
      let past = () => partial({rows: older, cursor: null});
      const calls = [];
      const fixture = mountedPaging(cursor => {
        calls.push(cursor);
        assert.notEqual(cursor, "normal-older", "normal cursor must never be used under the prefix");
        return cursor ? past() : newest();
      }, true, null, true);
      const mounted = fixture.elements["transcript-entries"];
      const banner = fixture.elements["protected-transcript-source"];
      const messages = () => mounted.children.map(row => row.firstChild.textContent);
      const texts = rows => rows.map(row => row.text);
      const olderButton = fixture.elements["load-older"];
      assert.equal(await fixture.sync.refresh(), true);
      assert.deepEqual(messages(), texts(complete));
      assert.equal(fixture.view.sendFrontier(), tokenA);
      newest = () => partial();
      assert.equal(await fixture.sync.refresh(), true);
      assert.deepEqual(messages(), texts(earlier));
      assert.equal(fixture.view.sendFrontier(), "");
      assert.equal(banner.hidden, false);
      assert.equal(banner.textContent, "Only earlier messages are shown. The portal couldn’t verify the newer messages.");
      assert.equal(olderButton.hidden, false);
      olderButton.dispatchEvent(new Event("click"));
      await settle();
      assert.equal(calls.at(-1), "prefix-older");
      assert.deepEqual(messages(), texts([...older, ...earlier]));
      const oldRow = mounted.children[0];
      assert.equal(await fixture.sync.refresh(), true);
      assert.equal(mounted.children[0], oldRow, "verified growth must keep paged earlier rows");
      assert.equal(olderButton.hidden, true, "Newest must keep the exhausted earlier cursor");

      fixture.tab.hidden = true;
      fixture.tab.dispatchEvent(new Event("visibilitychange"));
      assert.equal(mounted.children.length, 0, "return starts with the prefix withheld");
      assert.equal(banner.hidden, true);
      fixture.tab.hidden = false;
      fixture.tab.dispatchEvent(new Event("visibilitychange"));
      assert.equal(await fixture.sync.refresh(), true);
      assert.deepEqual(messages(), texts(earlier));
      past = () => partial({rows: older, cursor: null, token: crossed});
      olderButton.dispatchEvent(new Event("click"));
      await settle();
      assert.deepEqual(messages(), []);
      assert.equal(banner.hidden, true);
      assert.equal(olderButton.disabled, true);
      assert.equal(fixture.view.sendFrontier(), "");

      for (const bad of [() => partial({rows: []}), () => partial({token: ""}),
        () => partial({rows: [{...earlier[0], html: "<b>raw</b>"}, earlier[1]]}),
        () => partial({extra: {assistantPreview: {}}}),
        () => partial({headers: {"X-Workspace-Send-Frontier": tokenB}}),
        () => protectedResponse({error: "unavailable"}, undefined, 503)]) {
        newest = bad;
        assert.equal(await fixture.sync.refresh(), false);
        assert.deepEqual(messages(), []);
        assert.equal(banner.hidden, true);
        assert.equal(fixture.view.sendFrontier(), "");
      }
      newest = () => partial();
      assert.equal(await fixture.sync.refresh(), true);
      newest = () => protectedResponse({error: "denied"}, undefined, 403);
      assert.equal(await fixture.sync.refresh(), false);
      assert.deepEqual(messages(), []);
      assert.equal(banner.hidden, true);
      newest = () => partial();
      assert.equal(await fixture.sync.refresh(), true);
      newest = () => protectedResponse(privatePage(complete), tokenB);
      assert.equal(await fixture.sync.refresh(), true);
      assert.deepEqual(messages(), texts(complete));
      assert.equal(banner.hidden, true);
      assert.equal(fixture.view.sendFrontier(), tokenB);
      fixture.sync.destroy();
      const legacy = mountedPaging(() => partial(), true);
      assert.equal(await legacy.sync.refresh(), false, "unsupported clients must not paint an earlier-only page");
      legacy.sync.destroy();
    }
    for (const projected of [false, true]) {
      const withTime = (pair, time, turnId) => pair.map((entry, index) => ({...entry,
        ...(index ? {} : {timestamp: time}), ...(projected ? {} : {turnId})}));
      const newest = withTime(latest, "2026-12-18T10:12:34.125Z", "d".repeat(32));
      const older = withTime(original, "2026-12-16T10:12:34.125Z", "e".repeat(32));
      let invalid = false;
      const unverifiedText = "Unverified invalid timestamp payload";
      const rowHeight = 20;
      const viewport = Object.assign(new Element(), {clientHeight: 2 * rowHeight,
        getBoundingClientRect: () => ({top: 0, bottom: 2 * rowHeight})});
      const fixture = mountedPaging(cursor => new Response(JSON.stringify(cursor ? privatePage(older) :
        privatePage(invalid ? [{...newest[0], timestamp: null, text: unverifiedText}, newest[1]] : newest, "old")), {
        headers: {
          ...(projected ? {"X-Workspace-History-Projection": "public-v1"} : {}),
          ...(!cursor ? {"X-Workspace-Send-Frontier": invalid ? tokenTab : tokenA} : {}),
        },
      }), true, viewport);
      const mounted = fixture.elements["transcript-entries"];
      Object.defineProperty(viewport, "scrollHeight", {get: () => mounted.children.length * rowHeight});
      assert.equal(await fixture.sync.refresh(), true);
      const [separator, message, answer] = mounted.children;
      assert.equal(separator.className, "transcript-date");
      assert.equal(separator.textContent, conversationAssets.formatTranscriptTimestamp(newest[0]).dateLabel);
      assert.equal(message.children.at(-1).children.at(-1).dateTime, newest[0].timestamp);
      assert.equal(answer.children.at(-1).children.length, 1, "missing time must stay absent");
      // The viewport starts partway through the separator above the message.
      viewport.scrollTop = 5;
      mounted.childRect = row => {
        const top = mounted.children.indexOf(row) * rowHeight - viewport.scrollTop;
        return {top, bottom: top + rowHeight};
      };
      const messageTop = message.getBoundingClientRect().top;
      fixture.elements["load-older"].dispatchEvent(new Event("click"));
      await settle();
      assert.equal(mounted.children[3], separator, "the cross-day prepend must keep the original separator mounted");
      assert.equal(message.getBoundingClientRect().top, messageTop, "cross-day Older moved the visible message");
      assert.equal(mounted.children[0].textContent, conversationAssets.formatTranscriptTimestamp(older[0]).dateLabel);
      assert.equal(mounted.children[1].children.at(-1).children.at(-1).dateTime, older[0].timestamp);
      assert.equal(await fixture.sync.refresh(), true);
      assert.equal(mounted.children[4], message, "timestamp refresh must preserve the rendered row");
      assert.equal(fixture.view.sendFrontier(), tokenA);
      invalid = true;
      assert.equal(await fixture.sync.refresh(), false);
      assert.equal(fixture.view.sendFrontier(), "", "invalid data must clear the Send offer");
      assert.equal(mounted.children.length, 0, "an invalid snapshot must withdraw the rendered rows");
      assert(!mounted.textContent.includes(unverifiedText), "invalid timestamp must not publish new text");
      fixture.sync.destroy();
    }
    {
      const child = "9".repeat(32);
      const seed = Array.from({length: 104}, (_, index) => ({
        itemId: `fork/${child}/${index + 1}`,
        kind: index === 0 || index === 52 ? "userMessage" : "agentMessage",
        text: `Frozen message ${index + 1}`,
      }));
      const childPage = (entries, cursor) => ({...privatePage(entries, cursor), threadId: child});
      const turnId = "a".repeat(32);
      const local = pair(110, "b", "Local").map(entry => ({...entry, turnId, turnStatus: "completed"}));
      let newest = childPage(seed.slice(4), "seed-older");
      const childView = mountedPaging(cursor => protectedResponse(cursor ? childPage(seed.slice(0, 4)) : newest, tokenA), true);
      const mounted = childView.elements["transcript-entries"];
      const visibleMessages = () => mounted.children.map(row => row.firstChild.textContent);
      assert.equal(await childView.sync.refresh(), true, "the newest ordinal seed page must mount");
      assert.deepEqual(visibleMessages(), seed.slice(4).map(row => row.text));
      childView.elements["load-older"].dispatchEvent(new Event("click"));
      await settle();
      assert.deepEqual(visibleMessages(), seed.map(row => row.text));
      assert.equal(await childView.sync.refresh(), true);
      assert.deepEqual(visibleMessages(), seed.map(row => row.text));
      newest = childPage([...seed.slice(6), ...local], "after-local");
      assert.equal(await childView.sync.refresh(), true);
      assert.deepEqual(visibleMessages(), [...seed, ...local].map(row => row.text));
      childView.sync.destroy();

      const badPages = [
        [{...seed[0], itemId: `fork/${"8".repeat(32)}/1`}],
        [{...seed[0], itemId: `fork/${child}/01`}],
        [seed[0], seed[2]], [seed[1], seed[0]], [seed[0], seed[0]],
        [...local, seed[0]], [{...seed[0], text: ""}],
        ...[{turnId}, {turnStatus: "completed"}, {attachments: []}, {activity: {}},
          {timestamp: "2026-12-19T00:00:00Z"}].map(fields => [{...seed[0], ...fields}]),
      ];
      for (const [invalid, projection] of [...badPages.map(rows => [rows]), [[seed[0]], "public-v1"]]) {
        const fixture = mountedPaging(() => new Response(JSON.stringify(childPage(invalid)), {
          headers: projection ? {"X-Workspace-History-Projection": projection} : {},
        }), true);
        assert.equal(await fixture.sync.refresh(), false, "invalid or public ordinal rows must not mount");
        assert.equal(fixture.elements["transcript-entries"].children.length, 0);
        fixture.sync.destroy();
      }
    }
    const later = pair(22, "d", "Later");
    for (const selected of ["messages", "team", "sessions"]) {
      const filters = ["messages", "team", "sessions"].map(name => {
        const button = new Element();
        button.dataset.transcriptFilter = name;
        return button;
      });
      const select = name => filters.find(button => button.dataset.transcriptFilter === name).dispatchEvent(new Event("click"));
      const calls = [];
      const fixture = mountedPaging(cursor => {
        calls.push(cursor);
        return cursor || calls.length === 1 ? protectedResponse(privatePage(latest), tokenA) :
          protectedResponse(privatePage(later, "between"), tokenB);
      }, false, null, false, false, "", filters);
      const {tab, elements, sync} = fixture;
      assert.equal(await sync.refresh(), true);
      select(selected);
      tab.hidden = true;
      tab.dispatchEvent(new Event("visibilitychange"));
      tab.hidden = false;
      tab.dispatchEvent(new Event("visibilitychange"));
      assert.equal(elements["repair-history"].hidden, true);
      assert.equal(await sync.refresh(), true);
      select("messages");
      assert.equal(elements["repair-history"].hidden, true, "a new window on return is not a failed read");
      assert.equal(elements["history-controls"].hidden, true);
      assert.deepEqual(calls, [null, null], "return reads just the newest page");
      assert.equal(elements["transcript-entries"].children.length, 2);
      assert.match(elements["transcript-entries"].textContent, /Later/);
      assert.equal(elements["load-older"].hidden, false);
      elements["load-older"].dispatchEvent(new Event("click"));
      await settle();
      assert.deepEqual(calls, [null, null, "between"]);
      assert.equal(elements["transcript-entries"].children.length, 4);
      sync.destroy();
    }
    const regressions = [];
    for (const kind of ["older", "repair"]) {
      for (const failure of [404, 503, "overlap"]) {
        let evicted = false, releaseNewest, newestSignal, holdNewest = false, requestCount = 0;
        const fixture = mountedPaging((cursor, signal) => {
          requestCount++;
          if (cursor === "old" && kind === "repair") {
            evicted = true;
            return protectedResponse({code: "transcript_cursor_expired"}, stale, 409);
          }
          if (cursor) {
            if (failure === "overlap") {
              return protectedResponse(privatePage([{...latest[0], text: "Contradictory text"}, latest[1]]), stale);
            }
            return protectedResponse({error: "private diagnostic"}, stale, failure);
          }
          if (holdNewest) return new Promise(resolve => { releaseNewest = resolve; newestSignal = signal; });
          return evicted ? protectedResponse(privatePage(later, "repair"), tokenB) : protectedResponse(privatePage(latest, "old"), tokenA);
        });
        const {elements: nodes} = fixture;
        await fixture.sync.refresh();
        if (kind === "repair") {
          nodes["load-older"].dispatchEvent(new Event("click"));
          await settle();
          await fixture.sync.refresh();
        }
        holdNewest = true;
        const oldNewest = fixture.sync.refresh();
        await settle();
        const previousReads = requestCount, previousNavigations = navigations.length;
        nodes[kind === "older" ? "load-older" : "repair-history"].dispatchEvent(new Event("click"));
        await settle();
        const expected = /Couldn’t load the conversation\./;
        try {
          assert.equal(nodes["transcript-entries"].textContent, "", "current read failure kept protected rows");
          assert.equal(fixture.view.sendFrontier(), "");
          assert.equal(nodes["history-controls"].hidden, true);
          assert.equal(nodes["conversation-connection"].hidden, false, "current read failure omitted recovery feedback");
          assert.match(nodes["conversation-connection"].textContent, expected);
          assert.doesNotMatch(nodes["conversation-connection"].textContent, /private diagnostic/);
          assert.equal(requestCount, previousReads + 1, "Earlier failure started a second request");
          assert.equal(newestSignal.aborted, true, "Earlier loss did not fence the in-flight Newest");
          releaseNewest(protectedResponse(privatePage(later), stale));
          await oldNewest;
          assert.equal(nodes["transcript-entries"].textContent, "", "obsolete Newest restored withdrawn rows");
          assert.equal(fixture.view.sendFrontier(), "");
          assert.match(nodes["conversation-connection"].textContent, expected);
          const retry = nodes["conversation-connection"].childNodes.at(-1);
          assert.equal(retry.textContent, "Retry now");
          holdNewest = false;
          retry.dispatchEvent(new Event("click"));
          assert.equal(navigations.length, previousNavigations, "generic loss navigated to landing");
          assert.equal(fixture.runImmediate(), true, "Retry now did not schedule Newest");
          await settle();
          assert.equal(requestCount, previousReads + 2, "Retry now did not fetch exactly one page");
          assert.ok(nodes["transcript-entries"].childNodes.length);
          assert.equal(nodes["conversation-connection"].hidden, true);
          assert.equal(fixture.view.sendFrontier(), evicted ? tokenB : tokenA);
        } catch (error) {
          regressions.push(`${kind} ${failure}: ${error.message}`);
        } finally {
          fixture.sync.destroy();
          releaseNewest(protectedResponse(privatePage(later), stale));
          await oldNewest;
        }
      }
    }
    assert.deepEqual(regressions, []);
    for (const obsolete of [404, 503, "overlap"]) {
      let release, full = false;
      const fixture = mountedPaging(cursor => {
        if (cursor) return new Promise(resolve => { release = resolve; });
        return full ? protectedResponse(privatePage(later), tokenB) : protectedResponse(privatePage(latest, "old"), tokenA);
      });
      const {elements: nodes} = fixture;
      await fixture.sync.refresh();
      nodes["load-older"].dispatchEvent(new Event("click"));
      await settle();
      full = true;
      assert.equal(await fixture.sync.refresh(), true);
      release(obsolete === "overlap" ?
        protectedResponse(privatePage([{...latest[0], text: "Obsolete contradiction"}, latest[1]]), stale) :
        protectedResponse({error: "Obsolete failure"}, stale, obsolete));
      await settle();
      assert.equal(nodes["transcript-entries"].textContent, later.map(row => row.text).join(""));
      assert.equal(fixture.view.sendFrontier(), tokenB);
      assert.equal(nodes["conversation-connection"].hidden, true);
      fixture.sync.destroy();
    }

    let transient = true, earlierReads = 0;
    const scopedRetry = mountedPaging(cursor => {
      if (!cursor) return protectedResponse(privatePage(latest, "old"), tokenA);
      earlierReads++;
      if (transient) throw new TypeError("Network unavailable");
      return protectedResponse(privatePage(original), stale);
    });
    const retryNodes = scopedRetry.elements;
    await scopedRetry.sync.refresh();
    retryNodes["load-older"].dispatchEvent(new Event("click"));
    await settle();
    assert.equal(retryNodes["transcript-entries"].childNodes.length, 2);
    assert.equal(scopedRetry.view.sendFrontier(), "", "transport failure left a displayed selection");
    assert.equal(retryNodes["repair-history"].hidden, false);
    transient = false;
    retryNodes["repair-history"].dispatchEvent(new Event("click"));
    await settle();
    assert.equal(earlierReads, 2);
    assert.equal(retryNodes["transcript-entries"].childNodes.length, 4);
    assert.equal(scopedRetry.view.sendFrontier(), "");
    scopedRetry.sync.destroy();

    const retiredEarlier = mountedPaging(cursor => cursor ?
      protectedResponse({code: "conversation_scope_retired"}, stale, 404) :
      protectedResponse(privatePage(latest, "old"), tokenA));
    await retiredEarlier.sync.refresh();
    retiredEarlier.elements["load-older"].dispatchEvent(new Event("click"));
    await settle();
    assert.equal(retiredEarlier.elements["transcript-entries"].textContent, "");
    assert.equal(retiredEarlier.view.sendFrontier(), "");
    assert.equal(await retiredEarlier.sync.refresh(), false);
    assert.equal(retiredEarlier.elements["conversation-connection"].querySelector("button"), null);
    assert.deepEqual(navigations, []);
    retiredEarlier.sync.destroy();

    let expired = false;
    const repairTab = mountedPaging(cursor => {
      if (cursor === "old") {
        expired = true;
        return protectedResponse({code: "transcript_cursor_expired"}, stale, 409);
      }
      if (cursor === "repair") return protectedResponse(privatePage(latest), stale);
      return expired ? protectedResponse(privatePage(later, "repair"), tokenB) : protectedResponse(privatePage(latest, "old"), tokenA);
    });
    assert.equal(await repairTab.sync.refresh(), true);
    assert.equal(repairTab.view.sendFrontier(), tokenA);
    repairTab.elements["load-older"].dispatchEvent(new Event("click"));
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(repairTab.view.sendFrontier(), "", "cursor eviction retained authorization");
    assert.equal(await repairTab.sync.refresh(), true);
    assert.equal(repairTab.view.sendFrontier(), "", "gapped presentation granted a selection");
    assert.equal(repairTab.elements["repair-history"].hidden, false);
    repairTab.elements["repair-history"].dispatchEvent(new Event("click"));
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(repairTab.elements["transcript-entries"].childNodes.length, 4);
    assert.equal(repairTab.view.sendFrontier(), "", "repair adopted a response header");
    assert.equal(await repairTab.sync.refresh(), true);
    assert.equal(repairTab.view.sendFrontier(), tokenB);
    repairTab.sync.destroy();
  } finally { globalThis.Node = oldNode; }
}
// Host-normalized runtime inputs keep their native identity and copy text while
// the shipped shared consumer places the typed presentation in Activity.
{
  const entry = {kind: "userMessage", itemId: "monitor-notification", text: "Complete original monitor envelope",
    displayText: "owner/project · run 34 · attempt 2", activity: {status: "passed"}};
  for (const [filter, visible] of Object.entries({all: true, activity: true, messages: false, team: false})) {
    assert.equal(conversationAssets.transcriptEntryVisible(entry, filter), visible);
  }
  assert.equal(conversationAssets.transcriptEntryCopyText(entry), entry.text);
  assert.equal(entry.kind, "userMessage");
}
// Exercise the actual pinned history helper with Pi's page-independent key.
{
  const native = Array.from({length:175}, (_, n) => ({kind:n % 50 === 0 ? "userMessage" : "agentMessage",
    itemId:`saved-${n}`, text:n === 3 || n === 4 ? "Equal text" : `item ${n}`, timestamp:new Date(1763121600000+n*1000).toISOString()}));
  const page = (start, end) => {
    let turnId="";
    return {threadId:"pi-paging",status:"idle",hasOlder:start>0,olderCursor:start>0?`before-${start}`:null,
      entries:native.slice(start,end).flatMap(entry=>{
        if(entry.kind==="userMessage")turnId=entry.itemId;
        const row={...entry,turnId};
        return Number(entry.itemId.slice(6)) % 17 === 1 ? [row,{...row,kind:"thinking",itemId:entry.itemId+":pi-block:0"}] : [row];
      })};
  };
  const keyFor=(...args)=>piTranscriptEntryKey(...args);
  const history=conversationAssets.createTranscriptHistory({keyFor});
  history.applyNewest(page(0,50));history.applyNewest(page(25,75));history.applyOlder(page(0,25));
  history.applyNewest(page(125,175));history.applyRepair(page(75,125));history.applyRepair(page(25,75));
  const expected=page(0,175).entries;
  assert.deepEqual(history.entries.map(e=>e.itemId),expected.map(e=>e.itemId));
  assert.equal(new Set(history.rows.map(r=>r.key)).size,expected.length);
  assert.equal(history.entries.filter(e=>e.text==="Equal text").length,2);
  for(const filter of ["all","messages"])assert.deepEqual(history.entries.filter(e=>transcriptEntryVisible(e,filter)&&e.kind==="userMessage").map(e=>e.itemId),["saved-0","saved-50","saved-100","saved-150"]);
  history.invalidateCursor();history.applyNewest(page(125,175));history.applyRepair(page(75,125));history.applyRepair(page(25,75));history.applyRepair(page(0,25));
  history.applyNewest(page(125,175));
  assert.deepEqual(history.entries.map(e=>[e.itemId,e.timestamp]),expected.map(e=>[e.itemId,e.timestamp]));
  assert(history.rows.every(r=>r.key===keyFor(r.entry)),"history and rendered keys agree");
  const withLive=splitPiTranscriptEntries([...page(125,175).entries,{kind:"agentMessage",itemId:"pi-stream",text:"Live"}]);
  assert.equal(withLive.live.length,1);assert(!withLive.entries.some(e=>e.itemId==="pi-stream"));
}
assert.equal(typeof conversationAssets.bindQuestionAnswerKeyboard, "function", "required wizard shares the question keyboard helper");
// Exercise the pinned upload client, including its separate chunk XHR transport.
{
  const {transferUpload} = await import(new URL("./uploads.js?v=7", pathToFileURL(conversationModulePath)).href);
  const scopeHeader = "X-Workspace-Conversation-Scope", originalScope = "pi-workflow-v1:" + "a".repeat(64);
  const body = () => ({dataset: {sessionBackend: "pi", conversationScope: originalScope, session: "example", selectedMember: "lead"}});
  const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", chunk = new Blob(["chunk"]), checksum = "b".repeat(64);
  let instances = [], dispatches = [], constructed;
  class NativeXHR extends EventTarget {
    constructor() {super(); this.upload = {}; this.headers = []; instances.push(this); constructed?.(this);}
    open(method, path) {this.method = method; this.path = path;}
    setRequestHeader(name, value) {this.headers.push([name, value]);}
    send(bytes) {this.bytes = bytes; dispatches.push(this);}
    dispatchEvent(event) {this["on" + event.type]?.(event); return super.dispatchEvent(event);}
    abort() {this.dispatchEvent(new Event("abort"));}
    reply(status, data) {this.status = status; this.responseText = JSON.stringify(data); this.dispatchEvent(new Event("load"));}
  }
  const trackedSignal = () => {
    const abort = new AbortController(), signal = abort.signal, add = signal.addEventListener.bind(signal), remove = signal.removeEventListener.bind(signal);
    let listeners = 0;
    signal.addEventListener = (...args) => {listeners++; return add(...args);};
    signal.removeEventListener = (...args) => {listeners--; return remove(...args);};
    return {abort, signal, listeners: () => listeners};
  };
  const selected = body(), reads = [];
  const scope = createPiConversationScope({body: selected, fetchRequest: async (path, options) => {
    reads.push({path, options}); return {ok: true, status: 200, json: async () => ({})};
  }});
  const client = conversationAssets.createUploadClient("/uploads/s-example", {fetch: scope.fetch, XMLHttpRequest: scope.uploadXMLHttpRequest(NativeXHR)});
  await client.create({name: "input.bin", size: 5}, id);
  assert.equal(reads[0].options.headers.get(scopeHeader), originalScope);
  let progress = 0;
  for (const outcome of ["success", "http409", "network", "timeout", "abort"]) {
    const tracked = trackedSignal(); let settlements = 0;
    const pending = client.append(id, 7, checksum, chunk, bytes => {progress += bytes;}, tracked.signal);
    pending.then(() => settlements++, () => settlements++);
    const xhr = instances.at(-1);
    assert(xhr instanceof NativeXHR); assert.equal(xhr.method, "PATCH"); assert.equal(xhr.path, "/uploads/s-example/" + id);
    assert.deepEqual(xhr.headers, [["Content-Type", "application/octet-stream"], ["Upload-Offset", "7"], ["Upload-Checksum", checksum], [scopeHeader, originalScope]]);
    assert.equal(xhr.bytes, chunk); assert.equal(xhr.withCredentials, true); assert.equal(xhr.timeout, 120000);
    assert.equal(tracked.listeners(), 1); xhr.upload.onprogress({loaded: 3});
    if (outcome === "success") {xhr.reply(200, {offset: 12}); assert.deepEqual(await pending, {offset: 12});}
    else if (outcome === "http409") {xhr.reply(409, {error: "original refusal"}); await assert.rejects(pending, {status: 409, message: "original refusal"});}
    else if (outcome === "abort") {tracked.abort.abort(); await assert.rejects(pending, {name: "AbortError"});}
    else {xhr.dispatchEvent(new Event(outcome === "network" ? "error" : "timeout")); await assert.rejects(pending, /connection interrupted/);}
    await Promise.resolve(); assert.equal(settlements, 1); assert.equal(tracked.listeners(), 0);
  }
  assert.equal(progress, 15);
  for (const when of ["before construction", "after construction"]) {
    for (const change of [b => {b.dataset.conversationScope = "";}, b => {b.dataset.conversationScope = "bad";},
      b => {b.dataset.conversationScope = "pi-workflow-v1:" + "c".repeat(64);}, b => {b.dataset.session = "replacement";},
      b => {b.dataset.selectedMember = "implementer0";}, (_b, owner) => owner.invalidate()]) {
      const b = body(), owner = createPiConversationScope({body: b, fetchRequest: () => {throw Error("unexpected fetch");}});
      const factory = owner.uploadXMLHttpRequest(NativeXHR), before = dispatches.length;
      if (when === "before construction") change(b, owner); else constructed = () => change(b, owner);
      const upload = conversationAssets.createUploadClient("/uploads/s-example", {XMLHttpRequest: factory});
      const tracked = trackedSignal();
      await assert.rejects(upload.append(id, 0, checksum, chunk, undefined, tracked.signal), {name: "AbortError"});
      assert.equal(dispatches.length, before); assert.equal(tracked.listeners(), 0); constructed = null;
    }
  }
  for (const value of ["", "malformed"]) {
    const b = body(); b.dataset.conversationScope = value;
    const missing = createPiConversationScope({body: b, fetchRequest: () => {throw Error("unexpected fetch");}});
    const before = dispatches.length, tracked = trackedSignal();
    const upload = conversationAssets.createUploadClient("/uploads/s-example", {XMLHttpRequest: missing.uploadXMLHttpRequest(NativeXHR)});
    await assert.rejects(upload.append(id, 0, checksum, chunk, undefined, tracked.signal), {name: "AbortError"});
    assert.equal(dispatches.length, before); assert.equal(tracked.listeners(), 0);
  }
  const cancelled = trackedSignal(), beforeCancelled = dispatches.length;
  cancelled.abort.abort();
  await assert.rejects(client.append(id, 0, checksum, chunk, undefined, cancelled.signal), {name: "AbortError"});
  assert.equal(dispatches.length, beforeCancelled); assert.equal(cancelled.listeners(), 0);
  // A local stale refusal exits transferUpload before its HTTP/network retry loop.
  const staleBody = body(), stale = createPiConversationScope({body: staleBody, fetchRequest: () => {throw Error("unexpected read");}});
  const staleClient = conversationAssets.createUploadClient("/uploads/s-example", {XMLHttpRequest: stale.uploadXMLHttpRequest(NativeXHR)});
  let appends = 0, statuses = 0;
  stale.invalidate();
  await assert.rejects(transferUpload({status: async () => {statuses++; return {id, name: "input.bin", size: 5, offset: 0, state: "uploading"};},
    append: (...args) => {appends++; return staleClient.append(...args);}}, {id}, new File(["chunk"], "input.bin"), {chunkBytes: 5}), {name: "AbortError"});
  assert.equal(appends, 1); assert.equal(statuses, 1);
  // An already-dispatched chunk keeps its captured header; later calls refuse.
  const active = trackedSignal(), pending = client.append(id, 0, checksum, chunk, undefined, active.signal), xhr = instances.at(-1);
  selected.dataset.conversationScope = "pi-workflow-v1:" + "d".repeat(64); scope.invalidate();
  xhr.reply(200, {offset: 5}); await pending; assert.equal(active.listeners(), 0);
  assert.equal(xhr.headers.find(([name]) => name === scopeHeader)[1], originalScope);
  const before = dispatches.length, beforeReads = reads.length;
  await assert.rejects(client.append(id, 5, checksum, chunk), {name: "AbortError"});
  await assert.rejects(client.complete(id), /identity changed/);
  assert.equal(dispatches.length, before); assert.equal(reads.length, beforeReads);
  for (const backend of ["codex", ""]) {
    const b = body(); b.dataset.sessionBackend = backend;
    const unscoped = createPiConversationScope({body: b, fetchRequest: async () => ({ok: true})});
    assert.equal(unscoped.uploadXMLHttpRequest(NativeXHR), NativeXHR);
    const draft = conversationAssets.createUploadClient("/uploads/d-" + id, {XMLHttpRequest: unscoped.uploadXMLHttpRequest(NativeXHR)});
    const sent = draft.append(id, 0, checksum, chunk), native = instances.at(-1); native.reply(200, {}); await sent;
    assert(!native.headers.some(([name]) => name === scopeHeader));
  }
  for (const path of ["https://foreign.invalid/uploads", "//foreign.invalid/uploads", "https://user:secret@foreign.invalid/uploads"]) {
    assert.throws(() => conversationAssets.createUploadClient(path, {XMLHttpRequest: NativeXHR}), /current origin/);
  }
}

require("./refresh_presentation_contract_test.cjs")(conversationAssets);
await require("./queue_refresh_presentation_test.cjs")(conversationAssets);
await require("./composer_retry_contract_test.cjs")(conversationAssets);
require("./citation_presentation_contract_test.cjs")(conversationAssets);
assert.equal(hasTranscriptPagingHelpers(conversationAssets), true);
assert.equal(hasTranscriptPagingHelpers({
  ...conversationAssets, createTranscriptHistory: undefined,
}), false);
configureDurableAttemptStore(conversationAssets.createDurableAttemptStore);
const retainedHistory = conversationAssets.createTranscriptHistory();
const recentReceipt = {turnId: "turn-1", itemId: "recent", kind: "userMessage",
  clientUserMessageId: "recent", clientUserMessageDigest: "a".repeat(64)};
const olderReceipt = {turnId: "turn-1", itemId: "older", kind: "userMessage",
  clientUserMessageId: "older", clientUserMessageDigest: "b".repeat(64)};
retainedHistory.applyNewest({threadId: "thread-1", entries: [recentReceipt],
  hasOlder: true, olderCursor: "old-1"});
let receiptAttempts = [{id: "recent"}, {id: "older"}];
let finishRecentAcknowledgement;
const acknowledgementBatches = [];
const scheduleAcknowledgement = createTranscriptAcknowledgementScheduler(async () => {
  const batch = sendAcknowledgementCandidates(retainedHistory.entries, receiptAttempts);
  acknowledgementBatches.push(batch.map(attempt => attempt.id));
  if (acknowledgementBatches.length === 1) {
    await new Promise(resolve => { finishRecentAcknowledgement = resolve; });
  }
  receiptAttempts = receiptAttempts.filter(attempt => !batch.some(candidate => candidate.id === attempt.id));
});
scheduleAcknowledgement();
await new Promise(resolve => setImmediate(resolve));
retainedHistory.applyOlder({threadId: "thread-1", entries: [olderReceipt], hasOlder: false});
retainedHistory.applyNewest({threadId: "thread-1", entries: [recentReceipt],
  hasOlder: true, olderCursor: "new-1"});
scheduleAcknowledgement();
finishRecentAcknowledgement();
await new Promise(resolve => setImmediate(resolve));
assert.deepEqual(acknowledgementBatches, [["recent"], ["older"]]);
assert.deepEqual(receiptAttempts, []);
const compatibilityConversation = (fetchImplementation) => (
  conversationAssets.createConversationClient({
    id: "example",
    basePath: "/codex",
    conversationPath: "/api/sessions/example",
    fetch: fetchImplementation,
  })
);
const client = createSessionClient("example", request, compatibilityConversation(fetchRequest));

// An account refresh can fail independently of the conversation. Keep the last
// successful snapshot, and coalesce refocus and visibility events in one read.
let limitsReadCount = 0;
let finishLimitsRead;
let failLimitsRead;
const limitsChanges = [];
const limitsReader = createCodexLimitsReader((path) => {
  assert.equal(path, "/api/codex-limits");
  limitsReadCount++;
  return new Promise((resolve, reject) => {
    finishLimitsRead = resolve;
    failLimitsRead = reject;
  });
}, (snapshot, failed) => limitsChanges.push({snapshot, failed}));
const initialLimitsRead = limitsReader.refresh();
assert.equal(limitsReader.refresh(), initialLimitsRead);
assert.equal(limitsReadCount, 1);
failLimitsRead(new Error("temporarily unavailable"));
await initialLimitsRead;
assert.deepEqual(limitsChanges.pop(), {snapshot: null, failed: true});
const weeklyLimits = {
  windows: [{usedPercent: 23, windowDurationMins: 10080, resetsAt: 1789200000}],
  updatedAt: "2026-09-11T10:00:00Z",
};
const recoveredLimitsRead = limitsReader.refresh();
finishLimitsRead(weeklyLimits);
await recoveredLimitsRead;
assert.deepEqual(limitsChanges.pop(), {snapshot: weeklyLimits, failed: false});
const staleLimitsRead = limitsReader.refresh();
failLimitsRead(new Error("connection lost"));
await staleLimitsRead;
assert.deepEqual(limitsChanges.pop(), {snapshot: weeklyLimits, failed: true});
const unreportedLimits = {windows: [], updatedAt: "2026-09-11T10:02:00Z"};
const unreportedLimitsRead = limitsReader.refresh();
finishLimitsRead(unreportedLimits);
await unreportedLimitsRead;
assert.deepEqual(limitsChanges.pop(), {snapshot: unreportedLimits, failed: false});

// After switching A to B, an unavailable B must never retain A's quotas.
let activeProvider = "A", providerRead = null;
const providerChanges = [];
const activeLimits = createCodexLimitsReader(() => new Promise((resolve, reject) => {providerRead = {resolve, reject};}),
  (snapshot, failed) => providerChanges.push({snapshot, failed}),
  {acceptSnapshot: snapshot => snapshot.provider.id === activeProvider});
let providerRefresh = activeLimits.refresh();
const aLimits = {provider:{id:"A"},windows:[{usedPercent:10}]};
providerRead.resolve(aLimits); await providerRefresh;
assert.deepEqual(providerChanges.pop(), {snapshot:aLimits,failed:false});
activeProvider = "B"; activeLimits.invalidate({clearSnapshot:true});
assert.deepEqual(providerChanges.pop(), {snapshot:null,failed:false});
providerRefresh = activeLimits.refresh(); providerRead.reject(new Error("B unavailable")); await providerRefresh;
assert.deepEqual(providerChanges.pop(), {snapshot:null,failed:true});
providerRefresh = activeLimits.refresh(); providerRead.resolve(aLimits); await providerRefresh;
assert.deepEqual(providerChanges.pop(), {snapshot:null,failed:true});

// Waiting excludes idle gaps and includes the open wait.
const timing = {
  currentState: "waiting", workingMs: 60_000, waitingMs: 10_000,
  betweenTurnsMs: 120_000, openWaitingMs: 5_000, stateSinceMs: 1000,
  startedAtMs: 1000, observedAtMs: 76000, messages: 3, toolCalls: 7,
};
assert.equal(queueWaitPresentation(121000, {interactive: true, active: true}), "Waiting for this turn to finish · In this queue for at least 2m 01s");
assert.match(queueWaitPresentation(0, {interactive: true, active: true, blocking: true}), /reply or approval/);
assert.match(queueWaitPresentation(1000, {interactive: true, held: true, active: true}), /on hold/);
assert.match(queueWaitPresentation(1000, {interactive: true}), /next turn/);
assert.equal(queueWaitPresentation(1000, {interactive: true, active: null}), "In this queue for at least 1s");
const waitingView = activityPresentation(timing, 2000);
assert.equal(waitingView.working, "1m 00s");
assert.equal(waitingView.waiting, "17s");
assert.equal(waitingView.idle, "2m 00s");
assert.equal(activityWaitLabel({...timing,waitReason:"sleep"}),"Sleeping · wakes automatically");
assert.equal(activityWaitLabel({...timing,waitReason:"subagents"}),"Waiting for team members · resumes automatically");
const teamView = teamActivityPresentation({state:"ready", snapshot:{...timing,sentMessages:42,receivedMessages:9,totalToolCalls:100}});
assert.equal(teamView.sent, 42); assert.equal(teamView.received, 9); assert.equal(teamView.tools, 100);
const cumulativeTeam = teamActivityPresentation({state:"ready",
  observed:{currentState:"idle", sent:1, tools:2, turn:"last", idleMs:7000},
  snapshot:{...timing, currentState:"idle", sentMessages:42, receivedMessages:9, totalToolCalls:100}});
assert.deepEqual([cumulativeTeam.sent, cumulativeTeam.received, cumulativeTeam.tools,
  cumulativeTeam.working, cumulativeTeam.idle], [42, 9, 100, "1m 00s", "2m 00s"]);
const uncertainTeam = teamActivityPresentation({state:"ready", snapshot:{currentState:"unclassified",latestTurnStatus:"inProgress",coverageComplete:false,unclassifiedMs:5000}});
assert.equal(uncertainTeam.activity, "Turn in progress"); assert.equal(uncertainTeam.partial, true);
assert.match(uncertainTeam.detail, /5s unclassified/);
assert.equal(teamActivityPresentation({state:"ready",snapshot:{currentState:"working",coverageComplete:false}}).activity, "Active");
assert.equal(teamActivityPresentation({state:"ready",snapshot:{currentState:"waiting",waitReason:"subagents"}}).activity, "Waiting for team");
const teamMember = (address, currentState, waitReason, latestTurnStatus, state = "ready") =>
  ({address, state, snapshot: {currentState, waitReason, latestTurnStatus, observedAtMs: Date.now()}});
const ongoingMembers = [teamMember("reviewer0", "waiting", "subagents"), teamMember("implementer0", "working"),
  teamMember("architect0", "waiting", "sleep"), teamMember("analyst0", "unclassified", "", "inProgress"),
  teamMember("lead", "working"), teamMember("idle0", "idle"), teamMember("approval0", "waiting", "approval"),
  teamMember("answer0", "waiting", "userInput"), teamMember("unknown0", "unclassified"),
  teamMember("removed0", "working", "", "inProgress", "removed"), {address: "missing0", state: "ready"}];
assert.deepEqual(teamWorkPresentation(ongoingMembers).members.map(row => row.address), ["analyst0", "architect0", "implementer0", "reviewer0"]);
assert.equal(teamWorkPresentation(ongoingMembers).text,
  "Other team members are working: analyst0 (turn in progress), architect0 (sleeping), implementer0, and 1 other.");
assert.deepEqual(teamWorkPresentation(ongoingMembers, "implementer0").members.map(row => row.address), ["lead", "analyst0", "architect0", "reviewer0"]);
assert.equal(teamWorkPresentation([teamMember("lead", "idle")]).text, "");
assert.equal(teamWorkPresentation([teamMember("implementer0", "working")]).text, "Other team members are working: implementer0.");
assert.match(teamWorkPresentation([...ongoingMembers, teamMember("worker0", "working")]).text, /and 2 others\.$/);
const peerWork = {present: true, stale: false, label: "architect0 is working", text: "Other team members are working: architect0."};
assert.equal(activityStatusLabel({currentState: "idle"}, false, peerWork), peerWork.label);
assert.equal(activityStatusLabel({currentState: "waiting", waitReason: "sleep"}, true, peerWork),
  "Sleeping (auto) · " + peerWork.label);
assert.equal(activityStatusLabel({currentState: "waiting", waitReason: "approval"}, true, peerWork),
  "Approval needed · " + peerWork.label);
assert.equal(activityStatusLabel({currentState: "idle"}, false, {...peerWork, stale: true}), "Team status unavailable");
assert.equal(activityStatusLabel({currentState: "working"}, true, peerWork), "Working");
assert.equal(activityStatusLabel({currentState: "idle"}, false), "Idle");
assert.equal(activityStatusLabel({currentState: "working", turnPhase: "compacting"}, true), "Compacting context");
assert.equal(activityStatusLabel({currentState: "idle", turnPhase: "compacting"}, false), "Idle");
assert.equal(activityStatusLabel({currentState: "idle", latestTurnStatus: "failed"}, false), "Turn failed");
assert.equal(activityStatusLabel({currentState: "idle", turnPhase: "response_failed"}, false, peerWork), "Model response failed");
assert.equal(activityStatusLabel({currentState: "goals_active", turnPhase: "compaction_failed"}, false), "Context compaction failed");
assert.equal(activityStatusLabel({currentState: "working", turnPhase: "compacting", stale: true}, true), "Activity unavailable");
assert.deepEqual(activityStatusPresentation({currentState: "working"}, true), {label: "Working", detail: "Codex is working"});
assert.deepEqual(activityStatusPresentation({currentState: "working"}, true, {}, "Pi"), {label: "Working", detail: "Pi is working"});
assert.deepEqual(activityStatusPresentation({currentState: "idle"}, false, peerWork), {label: peerWork.label, detail: peerWork.text});
assert.equal(activityStatusPresentation({currentState: "waiting", waitReason: "sleep"}, true, peerWork).detail,
  "Sleeping · wakes automatically · " + peerWork.text);
assert.equal(activityStatusPresentation({currentState: "waiting"}, true).label, "Waiting (reason unknown)");
assert.equal(activityStatusPresentation({currentState: "waiting", waitReason: "subagents"}, true).label, "Waiting for team (auto)");
assert.equal(activityStatusPresentation({currentState: "waiting", waitReason: "userInput"}, true).label, "Answer needed");
assert.equal(activityStatusPresentation({currentState: "unclassified"}, true).label, "In progress");
assert.equal(teamWorkPresentation(ongoingMembers).label,
  "analyst0 in progress; architect0 sleeping (auto); implementer0 working; +1");
assert.equal(teamWorkPresentation([teamMember("architect0", "waiting", "sleep")]).label, "architect0 is sleeping (auto)");
assert.equal(teamWorkPresentation([teamMember("reviewer0", "waiting", "subagents")]).label, "reviewer0 is waiting for team (auto)");
assert.equal(teamWorkPresentation([teamMember("worker0", "unclassified", "", "inProgress")]).label, "worker0: in progress");
assert.equal(teamWorkPresentation([teamMember("implementer10", "working"), teamMember("implementer2", "working")]).label,
  "implementer2 working; implementer10 working");
assert.equal(teamWorkPresentation(ongoingMembers).stale, false);
const failedMember = teamMember("implementer0", "working");
failedMember.snapshot.stale = true;
assert.equal(teamWorkPresentation([failedMember]).stale, true, "a failed refresh is stale immediately");
assert.equal(teamActivityPresentation(failedMember).activity, "Activity unavailable");
const expiredMember = teamMember("implementer0", "working");
expiredMember.snapshot.observedAtMs = Date.now() - 20000;
assert.equal(teamWorkPresentation([expiredMember]).stale, true, "delivery must not renew expired observations");
assert.equal(teamWorkPresentation([{address:"implementer0",state:"ready",snapshot:{currentState:"working"}}]).stale, true);
assert.equal(waitingView.openWait, "7s");
// Idle state anchors survive fresh reads and a paused/resumed browser clock.
let idleNow = 0;
const idleClock = createTimingClock(() => idleNow);
const idleSnapshot = {currentState: "idle", observedAtMs: 121000, stateSinceMs: 1000,
  openWaitingMs: 0, idleMs: 120000, workingMs: 3000, waitingMs: 4000};
idleClock.received(); idleNow += 2000;
assert.equal(activityPresentation(idleSnapshot, idleClock.view().elapsed).openWait, "2m 02s");
idleClock.received();
assert.equal(activityPresentation({...idleSnapshot, observedAtMs: 123000, idleMs: 122000}, 0).openWait, "2m 02s");
idleClock.pause(); idleNow += 60000; idleClock.resume(); idleClock.received();
const resumedIdle = activityPresentation({...idleSnapshot, observedAtMs: 183000, idleMs: 182000}, idleClock.view().elapsed);
assert.equal(resumedIdle.openWait, "3m 02s"); assert.equal(resumedIdle.idle, "3m 02s");
assert.equal(resumedIdle.working, "3s"); assert.equal(resumedIdle.waiting, "4s");
assert.equal(activityPresentation({...idleSnapshot, stateSinceMs: 121000}).openWait, "0s");
for (const stateSinceMs of [undefined, 0, NaN, Infinity, 122000]) {
  assert.equal(activityPresentation({...idleSnapshot, stateSinceMs}).openWait, "");
}
assert.equal(activityPresentation({...idleSnapshot, observedAtMs: undefined}).openWait, "");
assert.equal(activityPresentation({...idleSnapshot, stale: true}, 2000).openWait, "2m 00s");
assert.equal(activityPresentation(idleSnapshot, 16000).openWait, "2m 00s");
const mappedRetry = activityPresentation({currentState: "waiting", waitingMs: 4000, openWaitingMs: 6000});
assert.equal(mappedRetry.waiting, "10s");

assert.equal(waitingView.counts, "3 messages · 7 tool calls");
assert.equal(activityPresentation({...timing,currentState:"working"},2000).working,"1m 02s");
assert.equal(activityPresentation({...timing,currentState:"working"},16000).working,"1m 00s");
assert.equal(activityPresentation(timing,16000).stale,true);
assert.equal(activityPresentation({...timing,currentState:"working",stale:true},2000).working,"1m 00s");
assert.equal(activityStatusPresentation({...timing,stale:true},true).label,"Activity unavailable");
assert.equal(teamActivityPresentation({state:"ready",snapshot:{...timing,refreshing:true}}).partial,true);
assert.equal(activityPresentation({messages:1,toolCalls:1},0).counts,"1 message · 1 tool call");

assert.equal(automaticReasoningLabel(), "Automatic");
assert.equal(automaticReasoningLabel({model: "bounded"}), "Automatic");
assert.equal(messageActionLabel(false), "Send");
assert.equal(messageActionLabel(true), "Steer now");
assert.equal(shouldSubmitMessage({key: "Enter", shiftKey: false, isComposing: false}), true);
assert.equal(shouldSubmitMessage({key: "Enter", shiftKey: true, isComposing: false}), false);
assert.equal(shouldSubmitMessage({key: "Enter", shiftKey: false, isComposing: true}), false);
assert.equal(shouldSubmitMessage({key: "a", shiftKey: false, isComposing: false}), false);
assert.equal(shouldFollowTranscript({scrollHeight: 1000, clientHeight: 400, scrollTop: 580}), true);
assert.equal(shouldFollowTranscript({scrollHeight: 1000, clientHeight: 400, scrollTop: 300}), false);
// An attachment receipt hashes the exact generated prompt while checking the
// separately trusted original text and IDs before acknowledging it.
const attachedID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const attachedAttempt = {id: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", message: "", attachmentIds: [attachedID], state: "unknown"};
const attachedPending = new Map([[attachedAttempt.id, attachedAttempt]]);
const wire = "Attached local files: server-generated path";
const attachedDigest = require("node:crypto").createHash("sha256").update(wire).digest("hex");
const attachedEntry = {clientUserMessageId: attachedAttempt.id, clientUserMessageDigest: attachedDigest, text: wire, displayText: "", attachments: [{id: attachedID}]};
assert.deepEqual(await markTranscriptMessagesObserved(attachedPending, [{...attachedEntry, attachments: []}]), []);
assert.deepEqual(await markTranscriptMessagesObserved(attachedPending, [{...attachedEntry, displayText: "changed"}]), []);
assert.equal((await markTranscriptMessagesObserved(attachedPending, [attachedEntry]))[0].transcriptDigest, attachedDigest);

// Composer/receipt resizing must not change following; actual scrolling must.
const transcriptBeforeResize = {scrollHeight: 1000, clientHeight: 400, scrollTop: 600};
const transcriptAfterResize = {...transcriptBeforeResize, clientHeight: 250};
assert.equal(transcriptFollowOnScroll(true, transcriptAfterResize, false), true);
assert.equal(transcriptFollowOnScroll(true, transcriptAfterResize, true), false);
assert.equal(transcriptFollowOnScroll(false, transcriptBeforeResize, false), false);
assert.equal(transcriptFollowOnScroll(false, transcriptBeforeResize, true), true);
assert.deepEqual(indexStatusOrder([
  {slug: "older", updatedAt: "2026-09-08T10:00:00Z"},
  {slug: "newer-b", updatedAt: "2026-09-09T10:00:00Z"},
  {slug: "newer-a", updatedAt: "2026-09-09T10:00:00Z"},
]).map((entry) => entry.slug), ["newer-a", "newer-b", "older"]);
assert.equal(indexStatusFreshForPage("2026-09-09T10:00:01Z", "2026-09-09T10:00:00Z"), false);
assert.equal(indexStatusFreshForPage("2026-09-09T10:00:00Z", "2026-09-09T10:00:01Z"), true);
assert.equal(activityAge("2026-09-09T09:59:30Z", Date.parse("2026-09-09T10:00:00Z")), "just now");
assert.equal(activityAge("2026-09-09T09:55:00Z", Date.parse("2026-09-09T10:00:00Z")), "5m ago");
assert.equal(sessionTabFromHash("#repositories", ["codex", "repositories"], "codex"), "repositories");
assert.equal(sessionTabFromHash("#artifacts", ["codex", "files"], "codex"), "files");
assert.equal(sessionTabFromHash("#nested-tab", ["codex", "repositories"], "codex"), "codex");
assert.equal(sessionTabFromHash("#%E0%A4%A", ["codex"], "codex"), "codex");
for (const [location, expected] of [
  [{search: "?tab=repositories", hash: "#new-L42"}, "repositories"],
  [{search: "?tab=repositories", hash: "#old-L1"}, "repositories"],
  [{search: "?tab=repositories", hash: ""}, "repositories"],
  [{search: "?tab=repositories", hash: "#codex"}, "codex"],
  [{search: "", hash: "#repositories"}, "repositories"],
  [{search: "?tab=unrecognized", hash: "#new-L42"}, "codex"],
  [{search: "?tab=repositories", hash: "#%E0%A4%A"}, "repositories"],
]) assert.equal(sessionTabFromLocation(location, ["codex", "repositories"], "codex"), expected);
const disclosureStates = captureTranscriptDisclosureState({
  querySelectorAll: () => [
    {
      dataset: {transcriptEntryKey: '["turn-1","item-1"]'},
      querySelector: () => ({open: true}),
    },
    {
      dataset: {transcriptEntryKey: '["turn-1","item-2"]'},
      querySelector: () => ({open: false}),
    },
  ],
});
assert.deepEqual(Array.from(disclosureStates), [
  ['["turn-1","item-1"]', true],
  ['["turn-1","item-2"]', false],
]);
const transcriptView = captureTranscriptViewState({
  clientHeight: 400,
  querySelectorAll: () => [],
  scrollHeight: 1000,
  scrollTop: 275,
});
assert.equal(transcriptView.scrollTop, 275);
assert.equal(transcriptView.follow, false);
assert.deepEqual(Array.from(transcriptView.disclosures), []);
const legacyRow = (key, top, open) => ({
  dataset: {transcriptEntryKey: key},
  getBoundingClientRect: () => ({top, bottom: top + 40}),
  querySelector: () => ({open}),
});
let legacyRows = [legacyRow("older", -50, false), legacyRow("expanded", 25, true)];
const legacyContainer = {
  scrollTop: 180,
  scrollHeight: 800,
  getBoundingClientRect: () => ({top: 0}),
  querySelectorAll: () => legacyRows,
};
const legacyView = {disclosures: new Map()};
refreshLegacyTranscriptView(legacyContainer, legacyView, false, (disclosures) => {
  assert.deepEqual(Array.from(disclosures), [["older", false], ["expanded", true]]);
  legacyRows = [legacyRow("new", -30, false), legacyRow("expanded", 75, disclosures.get("expanded"))];
});
assert.equal(legacyContainer.scrollTop, 230);
assert.equal(legacyView.disclosures.get("expanded"), true);
refreshLegacyTranscriptView(legacyContainer, legacyView, false, () => {
  legacyRows = [legacyRow("replacement", 0, false)];
});
assert.equal(legacyContainer.scrollTop, 230);
refreshLegacyTranscriptView(legacyContainer, legacyView, true, () => {
  legacyContainer.scrollHeight = 1000;
});
assert.equal(legacyContainer.scrollTop, 1000);
const legacyWindowEntry = (number) => ({
  turnId: `turn-${number}`,
  ...(number === 10 ? {} : {itemId: `item-${number}`}),
  kind: number === 10 ? "error" : "agentMessage",
  text: `output ${number}`,
});
const oldLegacyWindow = Array.from({length: 20}, (_, index) => legacyWindowEntry(index + 1));
const newLegacyWindow = Array.from({length: 20}, (_, index) => legacyWindowEntry(index + 2));
const keyFor = (entry, index, entries) => legacyTranscriptEntryKey(entry, index, entries);
const retainedErrorKey = keyFor(oldLegacyWindow[9], 9, oldLegacyWindow);
assert.equal(retainedErrorKey, keyFor(newLegacyWindow[8], 8, newLegacyWindow));
assert.equal(keyFor(oldLegacyWindow[10], 10, oldLegacyWindow),
  keyFor(newLegacyWindow[9], 9, newLegacyWindow));
assert.deepEqual([...legacyTranscriptChanges(oldLegacyWindow, newLegacyWindow)],
  [keyFor(newLegacyWindow[19], 19, newLegacyWindow)]);
assert.equal(legacyTranscriptChanges(oldLegacyWindow, oldLegacyWindow.slice(1)).size, 0);
assert.equal(legacyTranscriptChanges(newLegacyWindow, newLegacyWindow).size, 0);
const updatedLegacyWindow = newLegacyWindow.map((entry, index) =>
  index === 8 ? {...entry, text: "updated error"} : entry);
assert.deepEqual([...legacyTranscriptChanges(newLegacyWindow, updatedLegacyWindow)], [retainedErrorKey]);
let slidingRows = oldLegacyWindow.map((entry, index) =>
  legacyRow(keyFor(entry, index, oldLegacyWindow), (index - 9) * 40, index === 9));
const slidingContainer = {
  scrollTop: 360,
  scrollHeight: 800,
  getBoundingClientRect: () => ({top: 0}),
  querySelectorAll: () => slidingRows,
};
const slidingView = {disclosures: new Map()};
refreshLegacyTranscriptView(slidingContainer, slidingView, false, (disclosures) => {
  assert.equal(disclosures.get(retainedErrorKey), true);
  slidingRows = newLegacyWindow.map((entry, index) => {
    const key = keyFor(entry, index, newLegacyWindow);
    return legacyRow(key, (index - 9) * 40, disclosures.get(key) === true);
  });
});
assert.equal(slidingContainer.scrollTop, 320);
assert.equal(slidingRows[8].querySelector("details").open, true);
assert.equal(slidingRows.length, 20);
assert.equal(slidingRows[19].dataset.transcriptEntryKey,
  keyFor(newLegacyWindow[19], 19, newLegacyWindow));
const filterEntries = [
  {kind: "userMessage", text: "question"},
  {kind: "reasoning", text: "condensed reasoning"},
  {kind: "commandExecution", summary: "command"},
  {kind: "error", summary: "failed"},
];
assert.equal(transcriptEntryVisible(filterEntries[0], "messages"), true);
assert.equal(transcriptEntryVisible(filterEntries[1], "messages"), true);
assert.equal(transcriptEntryVisible(filterEntries[1], "activity"), false);
assert.equal(transcriptEntryVisible(filterEntries[2], "messages"), false);
assert.equal(transcriptEntryVisible(filterEntries[3], "messages"), true);
assert.deepEqual(
  transcriptEntriesForFilter(filterEntries, "messages").map((entry) => entry.kind),
  ["userMessage", "reasoning", "error"],
);
assert.deepEqual(
  transcriptEntriesForFilter(filterEntries, "activity").map((entry) => entry.kind),
  ["commandExecution", "error"],
);
assert.deepEqual(transcriptErrorPresentation({
  kind: "error",
  summary: "Turn failed",
  text: "Selected model is at capacity. Please try a different model.",
}), {
  heading: "Turn failed",
  message: "Selected model is at capacity. Please try a different model.",
  details: "",
});
assert.deepEqual(transcriptErrorPresentation({
  kind: "error", summary: "Turn failed", text: "Readable failure", details: "ignored diagnostics",
}), {heading: "Turn failed", message: "Readable failure", details: "ignored diagnostics"});
assert.deepEqual(transcriptErrorPresentation({
  kind: "error", summary: "Unknown failure", details: JSON.stringify({code: "unknown"}),
}), {heading: "Unknown failure", message: "", details: '{"code":"unknown"}'});
for (const backend of ["codex", "pi"]) {
  for (const summary of [undefined, "", "  "]) {
    assert.deepEqual(transcriptErrorPresentation({kind: "error", backend, summary, text: "Aborted"}),
      {heading: "Conversation error", message: "Aborted", details: ""});
  }
}
assert.equal(formatElapsed(59_900), "59s");
assert.equal(formatElapsed(62_000), "1m 02s");
assert.equal(formatElapsed(3_661_000), "1h 01m");
for (const [phase, title] of [["checking", "Checking"], ["lead_fixing_blockers", "Lead fixing blockers"], ["rechecking", "Rechecking"]]) {
  const view = lifecyclePresentation({kind: "archive", state: "running", phase, error: "Move the hook cache."}, "", 0);
  assert.equal(view.title, `Archive: ${title}`);
  assert(view.detail.includes("Move the hook cache."));
  assert.equal(view.retry, false);
}
for (const state of ["running", "failed"]) {
  const view = lifecyclePresentation({kind: "archive", state, phase: "lead_fixing_blockers",
    error: state === "running" ? "Waiting for session access. Archive preparation will retry automatically." : "Three repair turns made no progress.",
    archivePreparation: {state: state === "running" ? "lead_fixing_blockers" : "failed",
      check: {blockers: [{message: "Resolve the monitor's recorded external effects."}]}},
  });
  assert(view.detail.includes("Resolve the monitor's recorded external effects."));
  assert(view.detail.includes("Service cleanup has not started"));
  assert(view.detail.includes("may still be running"));
  assert(view.detail.includes("Resources → Services"));
  assert.equal(view.retry, state === "failed");
  if (state === "failed") assert(view.title.includes("resolve the reported blocker, then retry"));
  else assert(view.detail.includes("Waiting for session access"));
}
assert.deepEqual(lifecyclePresentation(
  {kind: "archive", state: "running"}, "", 12_000,
), {
  detail: "Running · 12s elapsed", retry: false, title: "Archive: Starting", tone: "running",
});
assert.deepEqual(lifecyclePresentation(
  {kind: "revive", state: "failed", phase: "runtime_starting", error: "lock unavailable"}, "", 0,
), {
  detail: "lock unavailable", retry: true, title: "Revive failed during runtime starting", tone: "failed",
});
assert.deepEqual(lifecyclePresentation(
  {kind: "archive", state: "paused", phase: "tracking_committed"}, "archive", 4_000,
), {
  detail: "Paused · 4s since the last completed step",
  retry: true,
  title: "Archive: Tracking committed",
  tone: "pending",
});
assert.deepEqual(lifecyclePresentation(
  {kind: "delete", state: "complete"}, "", 0,
), {
  detail: "Finished", retry: false, title: "Delete complete", tone: "complete",
});
assert.deepEqual(lifecyclePresentation({state: "idle"}, "delete", 0), {
  detail: "Retry delete to continue.", retry: true, title: "Delete needs attention", tone: "pending",
});
const completeArchiveRequest = {targetId: "target-a", mode: "complete"};
assert.equal(lifecycleRecoveryAction("archive", completeArchiveRequest, {
  kind: "archive", state: "running", receiptId: "receipt-1",
  options: completeArchiveRequest,
}), "monitor");
assert.equal(lifecycleRecoveryAction("archive", completeArchiveRequest, {
  kind: "archive", state: "failed", receiptId: "receipt-1",
  options: completeArchiveRequest,
}), "retry");
assert.equal(lifecycleRecoveryAction("archive", completeArchiveRequest, {
  kind: "archive", state: "paused", receiptId: "receipt-1",
  options: completeArchiveRequest,
}), "retry");
assert.equal(lifecycleRecoveryAction("delete", {targetId: "target-a", force: true}, {
  kind: "delete", state: "complete", receiptId: "receipt-1",
  options: {targetId: "target-a", force: true, deletedThreadId: "thread-a"},
}), "complete");
assert.equal(lifecycleRecoveryAction("archive", completeArchiveRequest, {
  kind: "revive", state: "failed", receiptId: "receipt-1",
  options: completeArchiveRequest,
}), "none");
assert.equal(lifecycleRecoveryAction("archive", {journalId: "journal-a"}, {
  kind: "archive", state: "running", receiptId: "replacement-receipt",
  options: {journalId: "journal-a", mode: "complete"},
}), "monitor");
assert.equal(lifecycleRecoveryAction("archive", {journalId: "journal-a"}, {
  kind: "archive", state: "failed", receiptId: "replacement-receipt",
  options: {journalId: "journal-b", mode: "complete"},
}), "none");
assert.equal(lifecycleRecoveryAction("archive", {
  journalId: "journal-a", receiptId: "receipt-a",
}, {
  kind: "archive", state: "failed", receiptId: "receipt-a",
  options: {journalId: "journal-a", mode: "complete"},
}), "unchanged");
assert.equal(lifecycleRecoveryAction("delete", {
  journalId: "journal-a", receiptId: "receipt-a",
}, {
  kind: "delete", state: "complete", receiptId: "receipt-a",
  options: {journalId: "journal-a", deletedThreadId: "thread-a"},
}), "complete");
assert.equal(lifecycleOperationMatches("delete", "target-a", "", {
  kind: "delete", receiptId: "receipt-1", options: {targetId: "target-a"},
}), true);
assert.equal(lifecycleOperationMatches("delete", "target-b", "", {
  kind: "delete", receiptId: "receipt-1", options: {targetId: "target-a"},
}), false);
assert.equal(lifecycleOperationMatches("archive", "target-a", "archive", {
  kind: "archive", receiptId: "receipt-1",
  options: {journalExpected: true, journalId: "journal-1"},
}), true);
assert.equal(lifecycleOperationMatches("archive", "target-a", "", {
  kind: "archive", receiptId: "receipt-1",
  options: {journalExpected: true, journalId: "journal-1"},
}), false);
assert.equal(lifecycleRecoveryAction("archive", completeArchiveRequest, {
  kind: "archive", state: "failed",
  options: completeArchiveRequest,
}), "none");
assert.equal(lifecycleRecoveryAction("archive", completeArchiveRequest, {
  kind: "archive", state: "running", receiptId: "receipt-1",
  options: {targetId: "target-b", mode: "complete"},
}), "none");
assert.equal(lifecycleRecoveryAction("archive", completeArchiveRequest, {
  kind: "archive", state: "failed", receiptId: "receipt-1",
  options: {targetId: "target-a", mode: "abandoned"},
}), "none");
// A page loaded with the new bundle refreshes its target without changing an
// already displayed confirmation. Settings/status snapshots share the owner.
const browserTargets = createLifecycleTargetState({targetId: "target-a", targetIdentityVersion: 2, slug: "example", threadId: "root-a"});
const originalConfirmation = browserTargets.confirmation();
browserTargets.refresh({targetId: "target-a", targetIdentityVersion: 2, slug: "example", threadId: "root-a", lifecycle: "active"});
assert(browserTargets.matches(originalConfirmation));
browserTargets.refresh({targetId: "target-b", targetIdentityVersion: 2, slug: "example", threadId: "root-b", lifecycle: "active"});
assert(!browserTargets.matches(originalConfirmation));
assert.equal(originalConfirmation.threadId, "root-a");
assert.equal(browserTargets.confirmation().threadId, "root-b");
browserTargets.refresh({targetId: "unversioned-target"});
assert.equal(browserTargets.current().targetId, "target-b");
assert.equal(lifecycleOperationMatches("archive", "moved-target", "", {
  kind: "archive", receiptId: "receipt-a", options: {targetId: "original-target", journalId: "journal-a", journalExpected: true},
  currentTarget: {targetId: "moved-target", targetIdentityVersion: 2},
}), true);
assert.equal(lifecycleRecoveryAction("archive", {journalId: "journal-a", receiptId: "receipt-a"}, {
  kind: "archive", receiptId: "receipt-a", state: "running", options: {journalId: "journal-a"},
}), "monitor");
assert.equal(lifecycleRecoveryAction("archive", completeArchiveRequest, {
  kind: "archive", receiptId: "receipt-a", state: "failed", code: "target_changed", options: completeArchiveRequest,
  currentTarget: {targetId: "target-b", targetIdentityVersion: 2},
}), "confirm");
const renderedDiffs = fileChangeDiffs(JSON.stringify([{
  path: "portal/<script>alert(1)</script>.js",
  kind: "update",
  diff: "@@ -1 +1 @@\n-old value\n+<script>new value</script>\n",
}]));
assert.equal(renderedDiffs[0].path, "portal/<script>alert(1)</script>.js");
assert.deepEqual(renderedDiffs[0].lines.map((line) => line.kind), [
  "header", "header", "hunk", "deletion", "addition",
]);
assert.equal(renderedDiffs[0].lines.at(-1).text, "+<script>new value</script>");
assert.deepEqual(fileChangeDiffs("not json"), []);
let tableWrapperCount = 0;
const table = {
  parentElement: {classList: {contains: () => false}},
  before(wrapper) { this.insertedBefore = wrapper; },
};
table.ownerDocument = {
  createElement: () => {
    tableWrapperCount += 1;
    return {
      className: "",
      classList: {contains: (name) => name === "table-scroll"},
      append(child) { child.parentElement = this; },
    };
  },
};
const markdownContainer = {querySelectorAll: () => [table]};
wrapMarkdownTables(markdownContainer);
wrapMarkdownTables(markdownContainer);
assert.equal(tableWrapperCount, 1);
assert.equal(table.insertedBefore.className, "table-scroll");
assert.deepEqual(encodeQuestionAnswer({}, {kind: "option", choice: "First", note: "because"}), ["First", "user_note: because"]);
assert.deepEqual(encodeQuestionAnswer({}, {kind: "other", note: "custom"}), ["user_note: custom"]);
assert.deepEqual(encodeQuestionAnswer({}, {kind: "other", note: ""}), []);
assert.deepEqual(encodeQuestionAnswer({}, {kind: "freeform", note: "answer"}), ["user_note: answer"]);
assert.deepEqual(encodeQuestionAnswer({}, {}), []);
assert.equal(autoResolutionLabel(1000, 2000, 62000, false), "");
assert.equal(autoResolutionLabel(2000, 2000, 62000, false), "Auto-resolves unanswered in 60s.");
assert.equal(autoResolutionLabel(2000, 2000, 62000, true), "Auto-resolution paused while you answer.");

const selectedModes = [];
const modeContainer = {
  ownerDocument: {
    createElement: () => ({
      dataset: {},
      addEventListener(_name, listener) { this.activate = listener; },
    }),
  },
  replaceChildren(...children) { this.children = children; },
};
const modeButtons = renderCollaborationModes(modeContainer, [
  {mode: "default", name: "Default"},
  {mode: "plan", name: "Plan"},
  {mode: "review", name: "Review", description: "Review the current change"},
], (mode) => selectedModes.push(mode));
assert.deepEqual(modeButtons.map((button) => button.dataset.codexMode), ["default", "plan", "review"]);
assert.equal(modeButtons[2].textContent, "Review");
assert.equal(modeButtons[2].title, "Review the current change");
modeButtons[2].activate();
assert.deepEqual(selectedModes, ["review"]);

const stored = new Map();
const storage = {
  get length() { return stored.size; },
  getItem: (key) => stored.has(key) ? stored.get(key) : null,
  key: (index) => Array.from(stored.keys())[index] || null,
  removeItem: (key) => stored.delete(key),
  setItem: (key, value) => stored.set(key, value),
};
const creationDraftKey = "workspace-portal.creation-draft";
const managedCreationDraft = {
  name: "managed-draft", goal: "Keep this request", date: "2026-09-22",
  team: "development", catalogDigest: "a".repeat(64), model: "model-lead", effort: "",
};
assert.equal(storeCreationDraft(storage, creationDraftKey, managedCreationDraft, "new"), true);
assert.deepEqual(loadCreationDraft(storage, creationDraftKey, "new"), managedCreationDraft);
stored.set(creationDraftKey, JSON.stringify({...managedCreationDraft, catalogDigest: "b".repeat(64), model: "retired-model", effort: "xhigh"}));
assert.deepEqual(loadCreationDraft(storage, creationDraftKey, "new"), {
  ...managedCreationDraft, catalogDigest: "b".repeat(64), model: "retired-model", effort: "xhigh",
});
assert.deepEqual(
  creationDraftCatalogRecovery(managedCreationDraft, managedCreationDraft.catalogDigest),
  {catalogChanged: false, requiresAcknowledgement: false, persistedCatalogDigest: managedCreationDraft.catalogDigest},
);
assert.deepEqual(
  creationDraftCatalogRecovery(managedCreationDraft, "b".repeat(64)),
  {catalogChanged: true, requiresAcknowledgement: true, persistedCatalogDigest: managedCreationDraft.catalogDigest},
);
assert.deepEqual(
  creationDraftCatalogRecovery(managedCreationDraft, "b".repeat(64), true),
  {catalogChanged: true, requiresAcknowledgement: false, persistedCatalogDigest: "b".repeat(64)},
);
assert.equal(storeCreationDraft(storage, creationDraftKey, {name: "broken", date: "not-a-date"}, "new"), false);
const planDraftSnapshot = {planTurnId: "plan-turn", planSha256: "c".repeat(64)};
const planDraftKey = planSessionDraftKey("example", planDraftSnapshot);
assert.notEqual(planDraftKey, planSessionDraftKey("example", {...planDraftSnapshot, planTurnId: "next-turn"}));
const planDraft = {name: "implementation", date: "2026-09-22", team: "development", catalogDigest: "d".repeat(64), model: "model-lead", effort: ""};
assert.equal(storeCreationDraft(storage, planDraftKey, planDraft, "plan"), true);
assert.deepEqual(loadCreationDraft(storage, planDraftKey, "plan"), planDraft);
assert.deepEqual(
  creationDraftCatalogRecovery(planDraft, planDraft.catalogDigest),
  {catalogChanged: false, requiresAcknowledgement: false, persistedCatalogDigest: planDraft.catalogDigest},
);
assert.deepEqual(
  creationDraftCatalogRecovery(planDraft, "e".repeat(64)),
  {catalogChanged: true, requiresAcknowledgement: true, persistedCatalogDigest: planDraft.catalogDigest},
);
assert.deepEqual(
  creationDraftCatalogRecovery(planDraft, "e".repeat(64), true),
  {catalogChanged: true, requiresAcknowledgement: false, persistedCatalogDigest: "e".repeat(64)},
);
assert.deepEqual(
  planSessionCreationSettings(true, {model: "source-model", reasoningEffort: "high"}, planDraft),
  {team: "development", catalogDigest: "d".repeat(64), model: "model-lead", reasoningEffort: ""},
);
assert.deepEqual(
  planSessionCreationSettings(false, {model: "source-model", reasoningEffort: "high"}, planDraft),
  {model: "model-lead", reasoningEffort: ""},
);
assert.equal(effortSelectionForModelRefresh(true, "", "high"), "");
assert.equal(effortSelectionForModelRefresh(true, "xhigh", "high"), "xhigh");
assert.equal(effortSelectionForModelRefresh(false, "xhigh", "high"), "high");
assert.equal(creationSubmitEligible({uploadReady: true, recoveryPending: false, inFlight: false}), true);
assert.equal(creationSubmitEligible({uploadReady: false, recoveryPending: false, inFlight: false}), false);
assert.equal(creationSubmitEligible({uploadReady: true, recoveryPending: true, inFlight: false}), false);
assert.equal(creationSubmitEligible({uploadReady: true, recoveryPending: false, inFlight: true}), false);
const firstAttempt = {
  message: "retry after reload", id: "00000000-0000-4000-8000-000000000002",
};
const secondAttempt = {
  message: "another tab", id: "00000000-0000-4000-8000-000000000003",
};
const firstTabSnapshot = loadQueueAttempts(storage, "example", "thread-1");
const secondTabSnapshot = loadQueueAttempts(storage, "example", "thread-1");
assert.deepEqual(firstTabSnapshot, []);
assert.deepEqual(secondTabSnapshot, []);
assert.equal(storeQueueAttempt(storage, "example", "thread-1", firstAttempt), true);
assert.equal(storeQueueAttempt(storage, "example", "thread-1", secondAttempt), true);
assert.deepEqual(loadQueueAttempts(storage, "example", "thread-1"), [firstAttempt, secondAttempt]);
assert.equal(deleteQueueAttempt(storage, "example", "thread-1", firstAttempt.id), true);
assert.deepEqual(loadQueueAttempts(storage, "example", "thread-1"), [secondAttempt]);
assert.deepEqual(loadQueueAttempts(storage, "example", "thread-2"), []);
assert.equal(
  queueAttemptStorageKey("example", "thread-1", firstAttempt.id),
  `workspace-portal.queue-attempt.example.thread-1.${firstAttempt.id}`,
);
stored.set(`${queueAttemptStoragePrefix("broken", "thread-1")}bad-id`, "not json");
assert.equal(loadQueueAttempts(storage, "broken", "thread-1"), null);
assert.throws(
  () => requireQueueAttempts(storage, "broken", "thread-1"),
  /messages cannot be submitted safely/,
);
assert.throws(
  () => requireQueueAttempts(null, "example", "thread-1"),
  /messages cannot be submitted safely/,
);
assert.deepEqual(requireQueueAttempts(storage, "example", "thread-1"), [secondAttempt]);

const sendAttempt = {
  message: "steer after reload", id: "00000000-0000-4000-8000-000000000005",
  steered: true, context: "",
};
assert.equal(storeSendAttempt(storage, "example", "thread-1", sendAttempt), true);
assert.deepEqual(loadSendAttempts(storage, "example", "thread-1"), [sendAttempt]);
assert.equal(
  sendAttemptStorageKey("example", "thread-1", sendAttempt.id),
  `workspace-portal.send-attempt.example.thread-1.${sendAttempt.id}`,
);
assert.equal(deleteSendAttempt(storage, "example", "thread-1", sendAttempt.id), true);
assert.deepEqual(loadSendAttempts(storage, "example", "thread-1"), []);
assert.deepEqual(sendAcknowledgementCandidates([
  {clientUserMessageId: "owned", clientUserMessageDigest: "a".repeat(64)},
  {clientUserMessageId: "another-browser", clientUserMessageDigest: "b".repeat(64)},
], [
  {id: "owned", message: "mine"},
]), [{id: "owned", message: "mine", transcriptDigest: "a".repeat(64)}]);
assert.deepEqual(sendAcknowledgementCandidates([
  {clientUserMessageId: "sending", clientUserMessageDigest: "a".repeat(64)},
  {clientUserMessageId: "settled", clientUserMessageDigest: "b".repeat(64)},
], [
  {id: "sending", message: "still in flight"},
  {id: "settled", message: "ready"},
], new Set(["sending"])), [{
  id: "settled", message: "ready", transcriptDigest: "b".repeat(64),
}]);
assert.deepEqual(sendAcknowledgementCandidates([
  {clientUserMessageId: "unicode-space", clientUserMessageDigest: "a".repeat(64)},
], [
  {id: "unicode-space", message: "\u0085message\u0085"},
]), [{
  id: "unicode-space", message: "\u0085message\u0085", transcriptDigest: "a".repeat(64),
}]);
// Transport acceptance remains visible through reload; only a canonical ID
// and digest match retires it, independently of acknowledgement availability.
const digest = (text) => require("node:crypto").createHash("sha256").update(text).digest("hex");
const acceptedSteer = {...sendAttempt, state: "accepted"};
assert.equal(storeSendAttempt(storage, "example", "thread-1", acceptedSteer), true);
const [reloadedSteer] = loadSendAttempts(storage, "example", "thread-1");
assert.deepEqual(reloadedSteer, acceptedSteer);
assert.equal(messageReceiptLabel(reloadedSteer), "Sent to Codex");
assert.equal(messageReceiptLabel({state: "sending"}), "Sending…");
assert.equal(messageReceiptLabel({state: "unknown"}), "Outcome unknown.");
assert.equal(messageReceiptLabel({state: "unsent"}), "Not sent.");
const linkedUnsent = {...sendAttempt, state: "unsent", replacementId: "00000000-0000-4000-8000-000000000101"};
assert.equal(storeSendAttempt(storage, "linked", "thread-1", linkedUnsent), true);
assert.deepEqual(loadSendAttempts(storage, "linked", "thread-1"), [linkedUnsent]);
assert.equal(matchingSendAttempt([linkedUnsent], linkedUnsent.message), undefined, "linked originals cannot match a fresh draft");
const retiredProof = {...sendAttempt, state: "failed", dismissed: true};
assert.equal(storeSendAttempt(storage, "retired-copy", "thread-1", retiredProof), true);
assert.deepEqual(loadSendAttempts(storage, "retired-copy", "thread-1"), [retiredProof]);
assert.equal(matchingSendAttempt([retiredProof], retiredProof.message), undefined, "retired failed proof cannot match ordinary capture");
const dismissedSend = {...acceptedSteer, dismissed: true};
assert.equal(storeSendAttempt(storage, "dismissed", "thread-1", dismissedSend), true);
assert.deepEqual(loadSendAttempts(storage, "dismissed", "thread-1"), [dismissedSend]);
assert.equal(messageReceiptLabel(dismissedSend), "");
assert.equal(matchingSendAttempt(loadSendAttempts(storage, "dismissed", "thread-1"), dismissedSend.message).id, dismissedSend.id);
const observedReceipts = new Map([
  [sendAttempt.id, reloadedSteer],
  ["same-text", {...acceptedSteer, id: "same-text"}],
  ["sending", {id: "sending", message: "still in flight", state: "sending"}],
  ["unknown", {id: "unknown", message: "response lost", state: "unknown"}],
  ["unicode-space", {id: "unicode-space", message: "\u0085message\u0085", state: "accepted"}],
]);
assert.deepEqual(await markTranscriptMessagesObserved(observedReceipts, [
  {clientUserMessageId: sendAttempt.id, clientUserMessageDigest: "0".repeat(64)},
  {clientUserMessageId: "unknown", text: "response lost"},
]), []);
assert.equal(observedReceipts.get(sendAttempt.id).state, "accepted");
const observedChanges = await markTranscriptMessagesObserved(observedReceipts, [
  {clientUserMessageId: sendAttempt.id, clientUserMessageDigest: digest(sendAttempt.message)},
  {clientUserMessageId: "sending", clientUserMessageDigest: digest("still in flight")},
  {clientUserMessageId: "unknown", clientUserMessageDigest: digest("response lost")},
  {clientUserMessageId: "unicode-space", clientUserMessageDigest: digest("message")},
]);
assert.equal(observedChanges.length, 4);
assert.equal(observedReceipts.get("same-text").state, "accepted");
assert.equal(observedReceipts.get("sending").state, "observed");
assert.equal(observedReceipts.get("unknown").state, "observed");
const observedSteer = observedReceipts.get(sendAttempt.id);
assert.equal(messageReceiptLabel(observedSteer), "");
assert.equal(storeSendAttempt(storage, "example", "thread-1", observedSteer), true);
const [awaitingAcknowledgement] = loadSendAttempts(storage, "example", "thread-1");
assert.equal(awaitingAcknowledgement.state, "observed");
assert.equal(awaitingAcknowledgement.transcriptDigest, digest(sendAttempt.message));
assert.equal(messageReceiptLabel(awaitingAcknowledgement), "");
// Repeated transcript refreshes, or a reload before an acknowledgement retry,
// must not resurrect an already observed receipt.
assert.deepEqual(await markTranscriptMessagesObserved(observedReceipts, [
  {clientUserMessageId: sendAttempt.id, clientUserMessageDigest: digest(sendAttempt.message)},
]), []);
assert.equal(deleteSendAttempt(storage, "example", "thread-1", sendAttempt.id), true);
assert.deepEqual(loadSendAttempts(storage, "example", "thread-1"), []);

const planAAttempt = {
  message: "Implement the plan.", id: "00000000-0000-4000-8000-000000000006",
  steered: false, context: "plan:aaaaaaaa",
};
const planBAttempt = {
  message: "Implement the plan.", id: "00000000-0000-4000-8000-000000000007",
  steered: false, context: "plan:bbbbbbbb",
};
assert.equal(storeSendAttempt(storage, "example", "thread-1", planAAttempt), true);
assert.equal(storeSendAttempt(storage, "example", "thread-1", planBAttempt), true);
assert.deepEqual(loadSendAttempts(storage, "example", "thread-1"), [planAAttempt, planBAttempt]);
assert.equal(
  matchingSendAttempt(
    loadSendAttempts(storage, "example", "thread-1"),
    "Implement the plan.",
    "plan:aaaaaaaa",
  ).id,
  planAAttempt.id,
);
assert.equal(
  matchingSendAttempt(
    loadSendAttempts(storage, "example", "thread-1"),
    "Implement the plan.",
    "plan:bbbbbbbb",
  ).id,
  planBAttempt.id,
);
assert.equal(deleteSendAttempt(storage, "example", "thread-1", planAAttempt.id), true);
assert.equal(deleteSendAttempt(storage, "example", "thread-1", planBAttempt.id), true);

const inputQuestions = [
  {id: "normal", isSecret: false},
  {id: "secret", isSecret: true},
];
assert.equal(storeRequestInputDraft(storage, "example", "thread-1", "request-1", inputQuestions, {
  page: 1,
  drafts: [
    {kind: "option", choice: "First", note: "remember this"},
    {kind: "freeform", choice: "", note: "never persist this"},
  ],
}), true);
assert.deepEqual(
  loadRequestInputDraft(storage, "example", "thread-1", "request-1", inputQuestions),
  {
    page: 1,
    drafts: [
      {kind: "option", choice: "First", note: "remember this"},
      {},
    ],
  },
);
assert.match(
  requestInputDraftStorageKey("example", "thread-1", "request-1"),
  /^workspace-portal\.request-input\./,
);
assert.equal(deleteRequestInputDraft(storage, "example", "thread-1", "request-1"), true);
storeRequestInputDraft(storage, "example", "thread-1", "unselected", inputQuestions, {
  page: 0, drafts: [{note: "Choose an option later"}, {note: "Secret before choosing"}],
});
assert.deepEqual(loadRequestInputDraft(storage, "example", "thread-1", "unselected", inputQuestions).drafts,
  [{kind: "", choice: "", note: "Choose an option later"}, {}]);
deleteRequestInputDraft(storage, "example", "thread-1", "unselected");

storeQueueAttempt(storage, "deleted", "thread-1", firstAttempt);
storeSendAttempt(storage, "deleted", "thread-1", sendAttempt);
storeRequestInputDraft(storage, "deleted", "thread-1", "request-2", inputQuestions, {
  page: 0, drafts: [{kind: "option", choice: "First", note: "keep"}, {}],
});
storeQueueAttempt(storage, "deleted", "replacement-thread", secondAttempt);
storeQueueAttempt(storage, "retained", "thread-1", secondAttempt);
cleanupCompletedDeleteStorage([
  {
    slug: "deleted", kind: "delete", state: "complete",
    options: {deletedThreadId: "thread-1"},
  },
  {slug: "retained", kind: "delete", state: "failed"},
], [storage]);
assert.deepEqual(loadQueueAttempts(storage, "deleted", "thread-1"), []);
assert.deepEqual(loadSendAttempts(storage, "deleted", "thread-1"), []);
assert.equal(loadRequestInputDraft(storage, "deleted", "thread-1", "request-2", inputQuestions), null);
assert.deepEqual(loadQueueAttempts(storage, "deleted", "replacement-thread"), [secondAttempt]);
assert.deepEqual(loadQueueAttempts(storage, "retained", "thread-1"), [secondAttempt]);

assert.equal(storeQueueAttempt(storage, "example", "thread-2", firstAttempt), true);
assert.equal(storeSendAttempt(storage, "example", "thread-1", sendAttempt), true);
assert.equal(storeRequestInputDraft(
  storage, "example", "thread-1", "request-1", inputQuestions,
  {page: 0, drafts: [{kind: "freeform", note: "remove"}, {}]},
), true);
assert.equal(clearThreadStorage(storage, "example", "thread-1"), true);
assert.deepEqual(loadQueueAttempts(storage, "example", "thread-1"), []);
assert.deepEqual(loadSendAttempts(storage, "example", "thread-1"), []);
assert.equal(loadRequestInputDraft(storage, "example", "thread-1", "request-1", inputQuestions), null);
assert.deepEqual(loadQueueAttempts(storage, "example", "thread-2"), [firstAttempt]);

// Hidden time never extends the last known working state. A stale value stays
// visible during thirty seconds of visible recovery, then reports unavailability.
let timingNow = 0;
const clock = createTimingClock(() => timingNow);
clock.received(); timingNow = 5000;
assert.equal(clock.view().elapsed, 5000);
clock.pause(); timingNow = 600_000; clock.resume();
assert.deepEqual(clock.view(), {elapsed: 5000, stale: true, unavailable: false});
timingNow += 29999; clock.failed(); assert.equal(clock.view().unavailable, false);
timingNow += 1; assert.equal(clock.view().unavailable, true);
clock.pause(); timingNow += 600_000; clock.resume(); assert.equal(clock.view().unavailable, false);
clock.received(); assert.deepEqual(clock.view(), {elapsed: 0, stale: false, unavailable: false});
const scope = createReadScope(), abandonedRead = scope.begin();
scope.pause(); assert.equal(abandonedRead.signal.aborted, true); assert.equal(abandonedRead.isCurrent(), false);
scope.resume(); const currentRead = scope.begin();
assert.equal(abandonedRead.isCurrent(), false); assert.equal(currentRead.isCurrent(), true);
abandonedRead.finish(); currentRead.finish();

const automaticRequests = [];
const automaticFetch = async (path, options = {}) => {
  automaticRequests.push({path, body: options.body ? JSON.parse(options.body) : null});
  return {ok: true, status: 200, json: async () => ({})};
};
const automaticClient = createSessionClient(
  "example", createRequest(automaticFetch), compatibilityConversation(automaticFetch),
);

// File selection uses the original path and caller-owned cancellation scope.
const fileSignal = new AbortController().signal;
let selectedFileRequest;
const fileClient = createSessionClient("example", async (path, options) => { selectedFileRequest = {path, options}; return {}; });
await fileClient.file("ignored/report #%.md", {signal: fileSignal});
assert.equal(selectedFileRequest.path, "/api/sessions/example/file?artifact=ignored%2Freport%20%23%25.md");
assert.equal(selectedFileRequest.options.signal, fileSignal);

if (!unitOnly) {
  let rejectOldSnooze, snoozeCalls = 0;
  const oldSnooze = createPromptSnooze("offer-A", () => new Promise((_resolve, reject) => { rejectOldSnooze = reject; }));
  const oldOperation = oldSnooze.pause(); await Promise.resolve();
  const newSnooze = createPromptSnooze("offer-B", async () => { snoozeCalls++; });
  await newSnooze.pause();
  rejectOldSnooze(new Error("late failure")); await oldOperation;
  assert.equal(oldSnooze.failed, true);
  assert.equal(newSnooze.failed, false); assert.equal(newSnooze.paused, true);
  assert.equal(snoozeCalls, 1, "old failure must not poison the replacement offer");
  let attempts = 0;
  const retrySnooze = createPromptSnooze("same-offer", async () => { if (++attempts === 1) throw new Error("temporary failure"); });
  assert.equal(await retrySnooze.pause(), false);
  assert.equal(await retrySnooze.pause(), false); assert.equal(attempts, 1, "editing alone must not repeatedly retry a failed request");
  assert.equal(await retrySnooze.pause(true), true); assert.equal(attempts, 2, "explicit refresh must retry the same valid offer");
  const offer = {id: "first", token: "offer-1", threadId: "thread", turnId: "turn", itemId: "item",
    method: "item/tool/requestUserInput", kind: "userInput", authorityAvailable: true, questions: [{id: "q", question: "Choose"}]};
  const replacement = {...offer, id: "second", token: "offer-2"};
  assert.equal(promptIdentity(offer), promptIdentity(replacement));
  for (const [error, restored, expected] of [
    [{code: "prompt_transport", notSent: true}, replacement, 2],
    [{code: "prompt_changed", notSent: true}, replacement, 2],
    [{code: "prompt_transport", notSent: false}, replacement, 1],
    [new Error("Network error"), replacement, 1],
    [{code: "invalid_response", notSent: true}, replacement, 1],
    [{code: "prompt_transport", notSent: true}, {...replacement, turnId: "another"}, 1],
    [{code: "prompt_transport", notSent: true}, {...replacement, itemId: "another"}, 1],
    [{code: "prompt_transport", notSent: true}, {...replacement, questions: [{id: "q", question: "Changed"}]}, 1],
    [{code: "prompt_transport", notSent: true}, {...replacement, authorityAvailable: false}, 1],
    [{code: "prompt_transport", notSent: true}, null, 1],
  ]) {
    let sends = 0;
    try { await respondWithRecovery(offer, {answers: {}}, async entry => {
      sends++; if (sends === 1) throw error; assert.equal(entry.token, "offer-2");
    }, async () => restored); } catch (_) {}
    assert.equal(sends, expected);
  }
  let repeatedSends = 0;
  await assert.rejects(respondWithRecovery(offer, {}, async () => {
    repeatedSends++; throw Object.assign(new Error("definitely unsent"), {code: "prompt_transport", notSent: true});
  }, async () => replacement));
  assert.equal(repeatedSends, 2, "a failed automatic retry never starts another retry");
  let snoozedBeforeWizardAction = false;
  await beforeRequestInputAction(async () => { snoozedBeforeWizardAction = true; });
  assert.equal(snoozedBeforeWizardAction, true);

  const sessionPage = await fetchRequest("/example/");
  assert.equal(sessionPage.status, 200);
  const sessionHTML = await sessionPage.text();
  assert.match(sessionHTML, /href="#codex"[^>]+data-session-tab="codex"/);
  assert.match(sessionHTML, /data-transcript-filter="all"/);
  assert.match(sessionHTML, /data-transcript-filter="messages"/);
  assert.match(sessionHTML, /data-transcript-filter="activity"/);
  assert.match(sessionHTML, /id="codex-model"[^>]+data-existing-settings="true"/);
  assert.match(sessionHTML, /id="codex-work"/);
  assert.match(sessionHTML, /id="lifecycle-operation-status"/);
  assert.match(sessionHTML, /id="codex-mode"[^>]*><\/div>/);
  assert.doesNotMatch(sessionHTML, /data-codex-mode=/);
  assert.match(sessionHTML, /codex-settings-dialog/);
  assert.match(sessionHTML, /codex-settings-open/);
  assert.doesNotMatch(sessionHTML, /codex-settings-apply|codex-settings-cancel/);

  const details = await client.details();
  assert.equal(details.repositoryCount, 0);
  assert.equal(details.artifactCount, 2);
  assert.match(details.artifactsHTML, /data-artifact-path="plan.md"/);
  assert.match(sessionHTML, /aria-orientation="vertical"/);
  assert.ok(sessionHTML.indexOf('id="transcript"') < sessionHTML.indexOf('id="queue-panel"'));
  assert.ok(sessionHTML.indexOf('id="queue-panel"') < sessionHTML.indexOf('id="message-form"'));
  const thread = await client.thread();
  assert.equal(thread.threadId, "thread-1");
  assert.equal(thread.status, "idle");
  assert.equal(thread.entries[0].text, "contract response");

  const pending = await client.pending();
  assert.equal(pending[0].id, "approval-1");
  assert.equal(pending[0].kind, "command");

  const emptyFetch = async (path) => {
    assert.match(path, /\/pending$/);
    return {ok: true, status: 200, json: async () => null};
  };
  const legacyEmptyClient = createSessionClient(
    "example", createRequest(emptyFetch), compatibilityConversation(emptyFetch),
  );
  assert.deepEqual(await legacyEmptyClient.pending(), []);

  const changedTarget = {targetId: "target-current", targetIdentityVersion: 2, slug: "example", lifecycle: "active", threadId: "new-root"};
  const rejectedLifecycleRequest = createRequest(async () => ({ok: false, status: 409,
    json: async () => ({error: "Confirm the current session", code: "target_changed", currentTarget: changedTarget, receiptId: "failed-receipt"}),
  }));
  await assert.rejects(rejectedLifecycleRequest("/fixture"), error => error.code === "target_changed" &&
    error.currentTarget.targetId === changedTarget.targetId && error.receiptId === "failed-receipt");
  const explicitConfirmations = [];
  const confirmationClient = createSessionClient("example", async (path, options) => {
    explicitConfirmations.push({path, body: JSON.parse(options.body)});
    return {state: "running", receiptId: "fresh-receipt"};
  });
  await confirmationClient.archive("abandoned", "target-current", "failed-receipt");
  await confirmationClient.revive(true, "target-current", "failed-receipt");
  await confirmationClient.deleteSession(true, "target-current", "failed-receipt");
  assert.deepEqual(explicitConfirmations.map(request => request.body), [
    {mode: "abandoned", targetId: "target-current", receiptId: "failed-receipt"},
    {allowAbandoned: true, targetId: "target-current", receiptId: "failed-receipt"},
    {force: true, targetId: "target-current", receiptId: "failed-receipt"},
  ]);

  const modes = await client.modes();
  assert.deepEqual(modes.map((mode) => mode.mode), ["default", "plan"]);

  await client.reconcileQueue();
  const queue = await client.queue();
  assert.equal(queue[0].id, "queued-1");
  assert.equal(queue[0].text, "queued item");

  await automaticClient.reconcileQueue();
  await automaticClient.settings("model-1", "");
  await automaticClient.acknowledgeMessages([{
    clientUserMessageId: "00000000-0000-4000-8000-000000000004",
    digest: "ea5068c45b6c755e5dd592e23c713559960f37c09b5da18873ebc3982f42d211",
  }]);
  await automaticClient.fork("forked", "2026-09-05", "model-1", "");
  await automaticClient.archive("complete", "target-1");
  await automaticClient.revive(true, "target-1");
  await automaticClient.deleteSession(true, "deletion-target-1");
  await automaticClient.cancelArchivePreparation("receipt-1", 2);
  await automaticClient.retryOperation("receipt-1", "journal-1");
  await automaticClient.retryOperation("receipt-2", "journal-2", true);
  await automaticClient.dismissOperation("receipt-1");
  await automaticClient.artifactPreview("notes/example.md");
  assert.deepEqual(automaticRequests, [
    {
      path: "/api/sessions/example/queue/reconcile",
      body: {},
    },
    {
      path: "/api/sessions/example/settings",
      body: {model: "model-1", reasoningEffort: ""},
    },
    {
      path: "/api/sessions/example/message-ack",
      body: {acknowledgements: [{
        clientUserMessageId: "00000000-0000-4000-8000-000000000004",
        digest: "ea5068c45b6c755e5dd592e23c713559960f37c09b5da18873ebc3982f42d211",
      }]},
    },
    {
      path: "/api/sessions/example/fork",
      body: {name: "forked", creationDate: "2026-09-05", model: "model-1", reasoningEffort: "", browserNotificationsEnabled: true},
    },
    {
      path: "/api/sessions/example/archive",
      body: {mode: "complete", targetId: "target-1"},
    },
    {
      path: "/api/sessions/example/revive",
      body: {allowAbandoned: true, targetId: "target-1"},
    },
    {
      path: "/api/sessions/example/delete",
      body: {force: true, targetId: "deletion-target-1"},
    },
    {
      path: "/api/sessions/example/operation/cancel",
      body: {receiptId: "receipt-1", attempt: 2},
    },
    {
      path: "/api/sessions/example/operation/retry",
      body: {receiptId: "receipt-1", journalId: "journal-1"},
    },
    {
      path: "/api/sessions/example/operation/retry",
      body: {receiptId: "receipt-2", journalId: "journal-2", force: true},
    },
    {
      path: "/api/sessions/example/operation",
      body: {receiptId: "receipt-1"},
    },
    {
      path: "/api/sessions/example/artifact-preview?path=notes%2Fexample.md",
      body: null,
    },
  ]);

  assert.deepEqual(
    await client.message("browser message", "00000000-0000-4000-8000-000000000004", true),
    {
      turnId: "turn-1",
      clientUserMessageId: "00000000-0000-4000-8000-000000000004",
      steered: true,
    },
  );
  assert.deepEqual(await client.acknowledgeMessages([{
    clientUserMessageId: "00000000-0000-4000-8000-000000000004",
    digest: "ea5068c45b6c755e5dd592e23c713559960f37c09b5da18873ebc3982f42d211",
  }]), {acknowledgedClientUserMessageIds: ["00000000-0000-4000-8000-000000000004"]});
  assert.equal((await client.queueMessage(
    "queue message", "00000000-0000-4000-8000-000000000001",
  )).id, "queued-2");
  assert.deepEqual(await client.deleteQueued("queued-1"), {ok: true});
  assert.deepEqual(await client.deleteQueued("start"), {ok: true});
  assert.deepEqual(await client.startQueue("queued-1"), {ok: true});
  const unsupportedAutomatic = await fetchRequest("/codex/conversations/example/settings", {
    method: "POST",
    headers: {"Content-Type": "application/json"},
    body: JSON.stringify({model: "model-1", reasoningEffort: ""}),
  });
  assert.equal(unsupportedAutomatic.status, 400);
  assert.equal((await client.settings(undefined, undefined, "plan")).collaborationMode, "plan");
  assert.deepEqual(await client.interrupt(), {ok: true});
  assert.deepEqual(await client.respond("approval-1", {decision: "accept"}), {ok: true});
  assert.deepEqual(await client.snooze("question-1"), {ok: true});
  assert.deepEqual(
    await client.respond("question-1", {answers: {choice: {answers: ["yes"]}}}),
    {ok: true},
  );

  const events = await fetchRequest(client.eventsPath());
  assert.equal(events.status, 200);
  assert.match(events.headers.get("content-type"), /^text\/event-stream/);
  assert.match(await events.text(), /event: ready\ndata: \{"heartbeatIntervalMs":20000\}/);
}
  const deliveryRequest = createRequest(async () => ({ok: false, status: 503,
    json: async () => ({error: "The message was not sent.", code: "message_not_sent", notSent: true, retryable: true})}));
  await assert.rejects(deliveryRequest("/plan", {method: "POST"}), error =>
    error.code === "message_not_sent" && error.notSent === true && error.retryable === true);
  const transientAttempt = {id: "00000000-0000-4000-8000-000000000099", message: "saved", context: "", steered: false, state: "unsent", retryable: true};
  assert.equal(storeSendAttempt(storage, "auto-retry", "thread-1", transientAttempt), true);
  assert.equal(loadSendAttempts(storage, "auto-retry", "thread-1")[0].retryable, true);
})().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});

const sessionMessage = {kind: "userMessage", communication: {kind: "session", from: "peer", to: "example"}};
for (const filter of ["all", "sessions"]) assert.equal(transcriptEntryVisible(sessionMessage, filter), true);
for (const filter of ["messages", "team", "activity"]) assert.equal(transcriptEntryVisible(sessionMessage, filter), false);
assert.equal(transcriptEntryVisible({kind: "agentMessage"}, "sessions"), false);
assert.equal(transcriptEntryVisible({kind: "error"}, "sessions"), true);
