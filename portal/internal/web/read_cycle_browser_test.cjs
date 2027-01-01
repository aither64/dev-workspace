"use strict";
const {test} = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const {createRequest, createSessionClient, createReadScope, createCodexLimitsReader, createThreadStatusBadge, resourceCountPresentation, teamWorkPresentation, createLifecycleTargetState, lifecyclePresentation, lifecycleOperationMatches, lifecycleRecoveryAction} = require("./static/app.js");
const source = fs.readFileSync(__dirname + "/static/app.js", "utf8");
const appSection = (start, end) => {
  const first = source.indexOf(start);
  assert(first >= 0, `Missing browser source start: ${start}`);
  const last = source.indexOf(end, first + start.length);
  assert(last > first, `Missing browser source end: ${end}`);
  return source.slice(first, last);
};
const updateRailCount = vm.runInNewContext(
  appSection("  const updateRailCount =", "  const mountProtectedNavigation =") + "\nupdateRailCount",
  {resourceCountPresentation},
);
const mountResourceCounts = vm.runInNewContext(
  appSection("  const mountResourceCounts =", "  const mountProtectedResources =") + "\nmountResourceCounts",
  {resourceCountPresentation},
);
const messageModeSource = appSection("  const messageMode =", "  const queuedMessageRow =");
const eventSequenceSource = appSection("  const validEventSequence =", "  const protectedStopFrontier =");
const detailsStart = "  const initialTeamTab =";
const detailsEnd = "  const suspendPageReads";
const conversationWorkSource = () => appSection("  const mountConversationWork =", "  const mountProtectedLeadActivity =");
const tick = () => new Promise(setImmediate);
const deferred = () => {let resolve, reject; const promise = new Promise((a,b) => {resolve=a;reject=b;}); return {promise,resolve,reject};};

test("unchanged rail count leaves text, title, and the accessible name alone", () => {
  const writes = [], label = {};
  const tab = {querySelector: () => label, getAttribute: () => tab.name,
    setAttribute(_name, value) { writes.push("name"); tab.name = value; }};
  for (const [node, property] of [[label, "textContent"], [tab, "title"]]) {
    let current = "";
    Object.defineProperty(node, property, {get: () => current, set(value) { writes.push(property); current = value; }});
  }
  const page = {querySelector: () => tab};
  const count = {known: true, value: 3, observedAt: "12:00"};
  const previous = updateRailCount(page, "team", "Team", count);
  assert.equal(tab.name, "Team (3)");
  writes.length = 0;
  updateRailCount(page, "team", "Team", count, previous);
  assert.deepEqual(writes, []);
  updateRailCount(page, "team", "Team", null, previous);
  assert.equal(tab.name, "Team (3~), last known count (12:00)");
  assert.deepEqual(writes, ["textContent", "title", "name"]);
});

const protectedProvisionalInput = Symbol("protectedProvisionalInput");
function protectedTranscriptFixture() {
  let detached = 0, focus = null, formats = 0, reconciled = 0;
  const element = (tag = "") => ({
    tag, children: [], dataset: {}, inert: false, textContent: "", title: "",
    append(...children) { for (const child of children) this.insertBefore(child, null); },
    replaceChildren(...children) {
      for (const child of [...this.children]) child.remove();
      this.append(...children);
    },
    insertBefore(child, before) {
      child.remove();
      this.children.splice(before ? this.children.indexOf(before) : this.children.length, 0, child);
      child.parent = this;
    },
    remove() {
      if (!this.parent) return;
      if (this.parent === entries) {
        detached++;
        for (let ancestor = focus; ancestor; ancestor = ancestor.parent) {
          if (ancestor === this) focus = null;
        }
      }
      this.parent.children.splice(this.parent.children.indexOf(this), 1);
      this.parent = null;
    },
    removeAttribute(name) { delete this[name]; },
  });
  const entries = element();
  const state = {
    protectedProvisionalInput, entries, transcript: null, history: {rows: []}, failureRows: [], historyStale: false, earlierHistory: null, workingCaption: null,
    workingRows: () => state.workingCaption ? [state.workingCaption] : [], visible: () => true,
    filter: "all", turns: true, roomRows: [], sessionRows: [], showSessions: () => true, showRoom: () => true,
    roomEpoch: null, priorRoomRows: [], roomRechecking: false, composer: {reconcileVisible: () => reconciled++},
    page: {createElement: element, createTextNode: textContent => Object.assign(element(), {textContent})},
    assets: {
      formatTranscriptTimestamp(entry) {
        formats++;
        if (!entry.timestamp) return {};
        const day = entry.timestamp.slice(0, 10);
        return {dateKey: day, dateLabel: day, dateTime: entry.timestamp,
          text: entry.timestampApproximate ? "Approximate" : "Exact", title: ""};
      },
      createTranscriptCopyButton: () => element("button"),
      createTranscriptActivity() {
        const activity = element("details"), summary = element("summary");
        activity.append(summary);
        activity.querySelector = () => activity;
        return activity;
      },
    },
    transcriptEntryPresentation: entry => ({kind: entry.kind, team: entry.kind === "teamMessage"}),
    toolPresentation: () => ({activity: {status: "Started"}}),
    bindToolExpansion: disclosure => { disclosure.open = true; },
    renderMessageMarkdown: (node, {text}) => { node.textContent = text; },
    wrapPlainMessageText: () => {},
  };
  const render = vm.runInNewContext(
    appSection("    const monitorOutcome =", "    const validPublicEntry =") +
    messageModeSource + eventSequenceSource +
    appSection("  const updateTranscriptTimestamp =", "  const mountConversationWork =") +
    appSection("    const responseFailureRows =", "    const clearWorkingCaption =") + "\n({renderRows, responseFailureRows})", state);
  const row = (key, timestamp, kind = "agentMessage") => ({key, entry: {kind, text: key, timestamp}});
  return {state, row, render: render.renderRows, failures: render.responseFailureRows, entries, focus: node => { focus = node; },
    counts: () => ({detached, focus, formats, reconciled})};
}

test("response failures stay in chat order and outside receipt reconciliation", () => {
  const h = protectedTranscriptFixture();
  const failure = {at: 3000, reason: "Provider returned HTTP 429", duration: 1234, cycle: 3, retries: 1};
  h.state.failureRows = h.failures(JSON.stringify([failure, failure]));
  h.state.history.rows = [h.row("before", new Date(2000).toISOString()), h.row("after", new Date(4000).toISOString())];
  h.state.composer.reconcileVisible = rows => assert.deepEqual(Array.from(rows, r => r.key), ["before", "after"]);
  h.render(new Set(), true);
  h.render(new Set(), false);
  const rows = h.entries.children.filter(node => node.dataset.transcriptEntryKey);
  assert.deepEqual(rows.map(node => node.textContent), ["before", "Provider returned HTTP 429 after 1.2 s. Request 3, 1 transport retry.", "after"]);
  assert.equal(h.failures("{").length, 0);
  assert.equal(h.failures(JSON.stringify([{...failure, reason: "<script>"}])).length, 0);
  h.state.failureRows = [];
  h.render(new Set(), false);
  assert.equal(h.entries.children.filter(node => node.className === "message error").length, 0);
});

test("protected History footer labels only proved local user events", () => {
  const h = protectedTranscriptFixture();
  const keys = ["event/1/steering_added", "event/2/future_turn_queued", "event/3/future_turn_edited",
    "event/4/input_received", "fork/abcd/user", "event/5/steering_added", "event/9223372036854775808/steering_added"];
  h.state.history.rows = keys.map(key => h.row(key, "", "userMessage"));
  for (const {entry, key} of h.state.history.rows) entry.itemId = key;
  h.state.history.rows[5].entry[protectedProvisionalInput] = true;
  h.render(new Set(), true);
  const modes = row => row.children.at(-1).children.flatMap(child =>
    child.children.filter(item => item.className === "message-mode").map(item => item.textContent));
  assert.deepEqual(h.entries.children.map(modes), [["Steer"], ["Queued"], ["Queued"], [], [], [], []]);
  assert.deepEqual(h.entries.children.map(row => row.textContent), keys);
  h.state.earlierHistory = {};
  h.render(new Set(), false);
  assert.deepEqual(h.entries.children.map(modes), keys.map(() => []));
});

test("Codex mode display uses only matching typed receipts and owner-bound transcript proof", () => {
  const {chat, confirmed, requested, protectedMode} = vm.runInNewContext(messageModeSource +
    appSection("  const sameAttemptAttachments =", "  const configureDurableAttemptStore =") +
    "\n({chat: codexChatModes, confirmed: codexConfirmedMode, requested: codexRequestedMode, protectedMode: protectedRequestedMode})");
  const owner = "a".repeat(64), digest = "b".repeat(64);
  const receipt = {id: "same", codexObservation: owner, state: "observed", transcriptDigest: digest,
    attachmentIds: ["file"], requestedMode: "send", confirmedMode: "steer"};
  const entry = {kind: "userMessage", itemId: "local-user", clientUserMessageId: "same",
    clientUserMessageDigest: digest, attachments: [{id: "file"}]};
  assert.deepEqual([...chat(entry, receipt, owner)], ["Requested · Send", "Confirmed · Steer"]);
  assert.deepEqual([...chat(entry, {...receipt, requestedMode: "steer"}, owner)], ["Steer"]);
  assert.deepEqual([...chat(entry, {...receipt, confirmedMode: "queue"}, owner)], ["Requested · Send", "Confirmed · Queued"]);
  assert.deepEqual([...chat(entry, {...receipt, confirmedMode: "send"}, owner)], ["Send"]);
  assert.deepEqual([...chat(entry, {...receipt, confirmedMode: undefined}, owner)], ["Requested · Send"]);
  for (const crossed of [{clientUserMessageId: "different"}, {clientUserMessageDigest: owner},
    {attachments: []}, {itemId: "fork/a/user"}, {kind: "agentMessage"}]) {
    assert.equal(chat({...entry, ...crossed}, receipt, owner).length, 0);
  }
  assert.equal(chat(entry, receipt, digest).length, 0);
  assert.equal(chat(entry, {...receipt, requestedMode: "invalid"}, owner).length, 0);
  assert.equal(requested({action: "queue", steered: true, requestedMode: "send"}), "queue");
  assert.equal(requested({action: "send", steered: true}), undefined);
  assert.equal(confirmed(receipt, {clientUserMessageId: "same", queuedSubmissionId: "q", turnId: "", steered: true}), "queue");
  assert.equal(confirmed(receipt, {clientUserMessageId: "same", turnId: "turn", steered: false}), "send");
  assert.equal(confirmed(receipt, {clientUserMessageId: "same", turnId: "turn"}), undefined);
  assert.equal(confirmed(receipt, {clientUserMessageId: "different", turnId: "turn", steered: true}), undefined);
  assert.equal(confirmed(receipt, {clientUserMessageId: "same", queuedSubmissionId: "q", turnId: "turn", steered: false}), undefined);
  assert.equal(protectedMode({unbound: true, delivery: "steer"}), "send");
  assert.equal(protectedMode({delivery: "steer"}), "steer");
  assert.equal(protectedMode({delivery: "followUp"}), "queue");
});

test("Codex chat proofs survive equivalent projection and stop at crossed or evicted rows", () => {
  const provisional = Symbol("provisional");
  const reconcile = vm.runInNewContext(messageModeSource + "\nreconcileCodexChatRows",
    {protectedProvisionalInput: provisional});
  const id = "accepted", digest = "a".repeat(64);
  const entry = {kind: "userMessage", itemId: "item", turnId: "turn", clientUserMessageId: id,
    clientUserMessageDigest: digest, attachments: [{id: "a"}, {id: "b"}]};
  const pending = new Map([[id, {}]]);
  const first = reconcile([entry], pending, new Map());
  const proof = first.get(id);
  proof.labels = ["Steer"];
  pending.clear();
  const equivalent = {...entry, timestamp: "2026-12-22T21:40:00Z", attachments: entry.attachments.map(file => ({...file}))};
  const next = reconcile([equivalent], pending, first);
  assert.equal(next.get(id), proof);
  assert.equal(proof.entry, equivalent);
  for (const entries of [[], [entry, {...entry, itemId: "duplicate"}], [{...entry, itemId: "moved"}],
    [{...entry, turnId: "other"}], [{...entry, clientUserMessageId: "other"}],
    [{...entry, clientUserMessageDigest: ""}], [{...entry, clientUserMessageDigest: "b".repeat(64)}],
    [{...entry, attachments: [...entry.attachments].reverse()}], [{...entry, [provisional]: true}],
    [{...entry, itemId: "fork/a/user"}], [{...entry, kind: "agentMessage"}]]) {
    const crossed = reconcile(entries, pending, next);
    assert.equal(crossed.get(id)?.labels, undefined);
    assert.equal(reconcile([equivalent], pending, crossed).get(id)?.labels, undefined);
  }
  assert.equal(reconcile([equivalent], pending, new Map()).size, 0);
});

for (const length of [2, 180]) test(`protected transcript retains ${length} rows and formats only new timestamps`, () => {
  const h = protectedTranscriptFixture();
  const timestamp = "2026-12-20T12:00:00Z";
  h.state.history.rows = Array.from({length}, (_, index) => h.row(`row-${index}`, timestamp));
  h.state.history.rows[0].entry.kind = "tool";
  h.render(new Set(), true);
  const mounted = [...h.entries.children];
  const disclosure = mounted[1].children[0], summary = disclosure.children[0];
  h.focus(summary);
  // The decoder can return new objects for the same retained history.
  h.state.history.rows = structuredClone(h.state.history.rows);
  h.render(new Set(), false);
  h.state.history.rows.push(h.row("appended", timestamp));
  h.render(new Set(["appended"]), false);
  assert.ok(mounted.every((node, index) => h.entries.children[index] === node));
  const {focus, ...counts} = h.counts();
  assert.deepEqual(counts, {detached: 0, formats: length + 1, reconciled: 3});
  assert.ok(focus === summary && disclosure.open);
});

test("room-only refresh keeps the history date with its messages", () => {
  const h = protectedTranscriptFixture();
  const time = "2026-12-19T12:00:00Z";
  h.state.history.rows = [h.row("history", time)];
  h.state.roomRows = [h.row("room", time, "teamMessage")];
  h.state.roomRows[0].entry.itemId = "room";
  h.render(new Set(), true);
  const [day, history, room] = h.entries.children;
  h.render(new Set(), false, true);
  assert.ok(h.entries.children[0] === day && h.entries.children[1] === history && h.entries.children[2] === room);
  h.state.roomRows = [h.row("room", "2026-12-20T12:00:00Z", "teamMessage")];
  h.state.roomRows[0].entry.itemId = "room";
  h.render(new Set(), false, true);
  h.state.roomRows = [];
  h.render(new Set(), false, true);
  assert.equal(h.entries.children.length, 2);
  assert.ok(h.entries.children[0] === day && h.entries.children[1] === history);
});

test("protected transcript updates timestamps and removes withdrawn rows without detaching survivors", () => {
  const h = protectedTranscriptFixture();
  const firstDay = "2026-12-19T12:00:00Z", secondDay = "2026-12-20T12:00:00Z";
  const prior = h.row("prior", firstDay), current = h.row("current", secondDay);
  h.state.history.rows = [current];
  h.state.workingCaption = h.row("working", secondDay);
  h.state.roomRows = [h.row("room", undefined, "teamMessage")];
  h.render(new Set(), true);
  const [day, message, working, room] = h.entries.children;
  assert.equal(room.children.at(-1).children.length, 1);
  h.state.roomRows = [h.row("room", secondDay, "teamMessage")];
  h.render(new Set(), false);
  assert.equal(room.children.at(-1).children.at(-1).textContent, "Exact");
  const formats = h.counts().formats;
  h.state.roomRechecking = true;
  h.render(new Set(), false);
  assert.equal(room.inert, true);
  assert.equal(h.counts().formats, formats);
  assert.equal(h.counts().detached, 0);

  h.state.history.rows = [prior, {...current, entry: {...current.entry, timestampApproximate: true}}];
  h.state.roomRows = [];
  h.state.workingCaption = {...h.state.workingCaption, entry: {...h.state.workingCaption.entry, timestamp: undefined}};
  h.render(new Set(["prior", "current"]), false);
  assert.ok([day, message, working].every((node, index) => h.entries.children[index + 2] === node));
  assert.equal(message.children.at(-1).children.at(-1).textContent, "Approximate");
  assert.equal(working.children.at(-1).children.length, 1);
  assert.equal(h.counts().detached, 1);

  h.state.workingCaption = null;
  h.state.history.rows = [h.row("current", firstDay)];
  h.render(new Set(["current"]), false);
  assert.deepEqual(h.entries.children.map(node => node.dataset.transcriptEntryKey || node.textContent),
    ["2026-12-19", "current"]);
  assert.equal(h.entries.children[1], message);
  h.state.filter = "sessions";
  h.render(new Set(), false);
  assert.equal(h.entries.children.length, 0);
  h.state.filter = "all";
  h.render(new Set(), false);
  const returned = h.entries.children[1];
  assert.ok(returned && returned !== message);
  h.state.history.rows[0].entry = {...h.state.history.rows[0].entry, text: "changed answer"};
  h.render(new Set(["current"]), false);
  assert.equal(h.entries.children[1].textContent, "changed answer");
  assert.ok(h.entries.children[1] !== returned);
  const afterEdit = h.entries.children[1];
  h.render(new Set(), true);
  assert.ok(h.entries.children[1] !== afterEdit, "an incompatible reset discards the old node");
});

test("protected viewport keeps the latest visible survivor through a held reply and resize", () => {
  const page = new EventTarget(), browser = new EventTarget();
  let height = 100, scrollTop = 100, writes = 0, visible = true, resize;
  const view = {top: 100, follows: false};
  const transcript = Object.assign(new EventTarget(), {getBoundingClientRect: () => ({top: 20, bottom: 20 + height})});
  Object.defineProperties(transcript, {
    clientHeight: {get: () => height},
    scrollHeight: {get: () => 400},
    scrollTop: {get: () => scrollTop, set(value) {
      writes++;
      scrollTop = Math.max(0, Math.min(400 - height, value));
    }},
  });
  const row = (key, top) => ({dataset: {transcriptEntryKey: key}, top,
    getBoundingClientRect() { return {top: this.top + 20 - scrollTop, bottom: this.top + 60 - scrollTop}; }});
  const before = row("before", 90), removed = row("removed", 135), survivor = row("survivor", 180);
  const entries = {children: [before, removed, survivor, row("next", 225)]};
  browser.ResizeObserver = class { constructor(callback) { resize = callback; } observe() {} };
  const mount = vm.runInNewContext(
    appSection("  const firstVisibleTranscriptRow =", "  const refreshLegacyTranscriptView =") +
    "\nmountProtectedTranscriptViewport", {transcriptFollowOnScroll: (_, node) => node.scrollTop >= 400 - height});
  const intents = [];
  const viewport = mount({page, browser, transcript, entries, getView: () => view, current: () => visible, onIntent: earlier => intents.push(earlier)});
  viewport.pauseFollowing();
  const wheel = Object.assign(new Event("wheel"), {deltaY: 40});
  transcript.dispatchEvent(wheel);
  scrollTop = 140;
  transcript.dispatchEvent(new Event("scroll"));
  entries.children.splice(1, 1);
  survivor.top = 205;
  resize();
  assert.equal(scrollTop, 165, "a withdrawn anchor keeps the next visible row at its prior offset");
  assert.equal(survivor.getBoundingClientRect().top, 60);
  viewport.restore();
  assert.equal(writes, 1, "an unchanged offset needs no scroll assignment");
  const replacement = row("replacement", 250);
  // The retired anchor can return above the viewport. The successful restore
  // must already have saved the new visible rows, even without user scrolling.
  entries.children = [removed, survivor, replacement];
  resize();
  assert.equal(scrollTop, 165, "a returning offscreen row cannot reclaim the viewport");
  entries.children = [replacement];
  replacement.top = 270;
  resize();
  assert.equal(scrollTop, 185, "a second withdrawal uses a newly visible anchor");
  entries.children = [survivor, replacement];
  survivor.top = 225;
  resize();
  assert.equal(scrollTop, 185);
  visible = false;
  survivor.top = 270;
  replacement.top = 315;
  viewport.pauseFollowing();
  resize();
  assert.equal(scrollTop, 185);
  visible = true;
  resize();
  assert.equal(scrollTop, 230, "hidden geometry cannot replace the saved offset");

  transcript.dispatchEvent(wheel);
  scrollTop = 250;
  // The reply can finish before the browser delivers the scroll event.
  viewport.captureScroll();
  survivor.top = 280;
  viewport.restore();
  assert.equal(scrollTop, 260);
  view.follows = true;
  height = 120;
  resize();
  assert.equal(scrollTop, 280);
  assert.ok(!intents.includes(true), "resizes and downward movement do not request history");
  transcript.dispatchEvent(Object.assign(new Event("wheel"), {deltaY: -180}));
  scrollTop = 90;
  transcript.dispatchEvent(new Event("scroll"));
  assert.equal(intents.at(-1), true, "scrolling up near the top requests older messages");
  scrollTop = 92;
  transcript.dispatchEvent(new Event("scroll"));
  assert.equal(intents.at(-1), false);
  view.follows = true;
  scrollTop = 0;
  transcript.dispatchEvent(Object.assign(new Event("wheel"), {deltaY: -500}));
  assert.equal(intents.at(-1), true, "one wheel jump can reach the top before the passive listener runs");
});

test("protected composer schedules exact original receipts and fences their results", async t => {
  const {mountProtectedDirectComposer, createProtectedLeadClient} = require("./static/app.js");
  const id = "00112233-4455-4677-8899-aabbccddeeff", selection = "a".repeat(64), scope = "b".repeat(64);
  const message = "saved draft", turn = "c".repeat(32);
  const receipt = attempt => ({clientUserMessageId: id, turnId: attempt.turn || "", steered: Boolean(attempt.turn)});
  t.mock.timers.enable({apis: ["setTimeout", "Date"]});
  const runCheck = async () => { await tick(); t.mock.timers.tick(2); await tick(); };
  function mount({saved = null, visible = true, steer = false, values = new Map(), issued = new Map(), accepted = new Map(),
    failPromotion = false, failAfterMove = false, failAccepted = false, failIssueRemoval = false, draft = saved ? "" : message,
    binding = "f".repeat(64), originalD = false, renewal = false, reload = false, opener = null,
    navigation = reload ? "reload" : "navigate", wire = false, local = false, fresh = true, nextID = id} = {}) {
    const textarea = Object.assign(new EventTarget(), {maxLength: 100, value: draft});
    const form = Object.assign(new EventTarget(), {elements: {message: textarea}, querySelector: () => null});
    const check = new EventTarget(), send = new EventTarget(), queue = new EventTarget();
    const notice = {classList: {toggle() {}}};
    const nodes = {"message-form": form, "message-send": send, "message-queue": queue,
      "message-check-delivery": check, "message-submission-status": notice};
    const mutations = ["Save", "Remove", "Implement plan"].map(label => ({label, disabled: false}));
    const requests = [], refreshes = [];
    let activeScope = true, selectedScope = scope, uuidCalls = 0, frontier = selection, pendingRows = [];
    let offers = steer ? {steer: selection, turn} : {};
    const intercept = (path, options) => {
      const request = deferred();
      requests.push({...request, path, body: JSON.parse(options.body), signal: options.signal,
        headers: wire ? Object.fromEntries(options.headers) : options.headers});
      return request.promise;
    };
    const makeClient = (slug, targetScope) => createProtectedLeadClient({slug, scope: targetScope, direct: true,
      request: wire ? createRequest(intercept) : intercept});
    const client = makeClient("fixture", scope);
    const sessionStorage = {getItem: key => values.get(key) ?? null, setItem(key, value) {
      if (failPromotion && key.endsWith(".order") && JSON.parse(value).entries.length === 0) throw new Error("interrupted promotion");
      if (failAfterMove && key.endsWith(".order") && issued.has(id)) throw new Error("interrupted after moving the chosen head");
      values.set(key, value);
    }};
    const browser = {sessionStorage, opener, performance: {getEntriesByType: () => [{type: navigation}]},
      crypto: {randomUUID() { uuidCalls++; return nextID; }}};
    const legacy = {load: () => saved ? [structuredClone(saved)] : [], remove(value) { assert.equal(value, saved.id); saved = null; return true; }};
    const storeFor = (entries, cannotStore = false) => ({
      load: () => [...entries.values()].map(value => structuredClone(value)),
      store(attempt) {
        if (cannotStore) return false;
        entries.set(attempt.id, structuredClone(attempt)); return true;
      },
      remove: value => !(failIssueRemoval && entries === issued) && entries.delete(value),
    });
    const store = storeFor(issued), delivered = storeFor(accepted, failAccepted);
    const assets = {createDurableAttemptStore: ({key, prefix}) => {
      if (!(key || prefix).startsWith(`workspace-portal.protected-direct.${scope}`)) return storeFor(new Map());
      return prefix?.endsWith(".accepted.") ? delivered : prefix ? store : legacy;
    }};
    const page = {getElementById: name => nodes[name], querySelector: () => binding &&
      {content: binding, hasAttribute: attribute => attribute === "data-original-previous-primary" && originalD}, querySelectorAll: selector =>
      selector === "[data-protected-queue-mutation], [data-protected-plan-mutation]" ? mutations : [],
      createElement: tag => Object.assign(new EventTarget(), {tag, dataset: {}, children: [],
        append(...children) { this.children.push(...children); },
        replaceChildren(...children) { this.children = children; }})};
    const composer = mountProtectedDirectComposer({page, browser, client, assets, key: scope,
      currentScope: () => visible && activeScope, ownsScope: () => activeScope, getScope: () => selectedScope, frontier: () => frontier,
      ordinaryFrontier: () => "", canRenew: () => Boolean(binding && renewal),
      hasFreshNewest: () => fresh,
      composerOffers: () => offers,
      paintLocal: () => local,
      ...(wire ? {presentPending: rows => { pendingRows = rows; }} : {}),
      consume() { if (wire) { frontier = ""; fresh = false; } },
      refresh: (...args) => refreshes.push(args)});
    t.after(() => {activeScope = false; composer.pause();});
    return {textarea, form, send, queue, check, notice, mutations, requests, refreshes, composer, store,
      saved: () => saved || issued.get(id) || null, uuidCalls: () => uuidCalls,
      offer(value) { frontier = value; composer.update(); },
      newest(value, actions = {}) {
        frontier = value; offers = actions; fresh = true; composer.observeNewest([]); composer.update();
      },
      activity(actions) {
        offers = actions;
        if (actions) composer.observeActionOffers();
        composer.update();
      },
      controls: () => pendingRows.flatMap(row => row.children.flatMap(child =>
        child?.tag === "button" ? [child] : child?.children?.filter(node => node?.tag === "button") || [])),
      selectOtherTarget() {
        selectedScope = "0".repeat(64);
        composer.selectTarget(selectedScope, makeClient("different-fixture", selectedScope));
      },
      visible(value) { visible = value; composer.update(); },
      leave() { activeScope = false; composer.pause(); }};
  }
  function sameLookup(original, lookup) {
    assert.equal(lookup.path, original.path);
    assert.deepEqual(lookup.headers, original.headers);
    assert.deepEqual(lookup.body, {...original.body, retry: true});
  }
  const chrome = mount({steer: true});
  chrome.newest("");
  chrome.activity({steer: selection, followUp: scope, turn});
  assert.equal(chrome.send.textContent, "Steer now");
  assert.equal(chrome.queue.hidden, false);
  chrome.visible(false);
  chrome.composer.pause();
  chrome.newest("");
  chrome.visible(true);
  assert.equal(chrome.send.textContent, "Steer now", "a held Activity refresh must keep the same composer label");
  assert.equal(chrome.queue.hidden, false, "keep the disabled Queue control in its original place");
  assert.equal(chrome.send.disabled, true);
  assert.equal(chrome.queue.disabled, true);
  chrome.form.dispatchEvent(new Event("submit", {cancelable: true}));
  assert.equal(chrome.requests.length, 0, "display-only state cannot capture a message");
  assert.equal(chrome.uuidCalls(), 0, "display-only state must leave the draft uncaptured");
  assert.equal(chrome.textarea.value, message);
  chrome.activity({followUp: scope, turn: "d".repeat(32)});
  assert.equal(chrome.send.textContent, "Send", "a verified changed turn without Steer clears its label");
  assert.equal(chrome.send.disabled, true);
  assert.equal(chrome.queue.hidden, false);
  chrome.activity({});
  assert.equal(chrome.send.textContent, "Send", "a verified idle response applies immediately");
  assert.equal(chrome.queue.hidden, true);
  chrome.activity({steer: selection, followUp: scope, turn});
  chrome.selectOtherTarget();
  assert.equal(chrome.send.textContent, "Send");
  assert.equal(chrome.queue.hidden, true);
  chrome.leave();

  const completing = mount({steer: true});
  completing.activity({steer: selection, followUp: scope, turn});
  completing.form.dispatchEvent(new Event("submit", {cancelable: true}));
  const [submitted] = completing.requests;
  assert.equal(submitted.body.delivery, "steer");
  completing.offer("");
  completing.activity(null);
  submitted.resolve(receipt(completing.saved()));
  await tick();
  completing.textarea.value = "next draft";
  completing.textarea.dispatchEvent(new Event("input"));
  assert.equal(completing.send.textContent, "Steer now");
  assert.equal(completing.queue.hidden, false);
  assert.equal(completing.send.disabled, true);
  assert.equal(completing.queue.disabled, true);
  assert.equal(completing.requests.length, 1, "an accepted reply must not send the next draft");
  completing.leave();

  for (const steer of [false, true]) {
    const f = mount({steer});
    f.form.dispatchEvent(new Event("submit", {cancelable: true}));
    const [original] = f.requests;
    assert.equal(original.body.retry, false);
    f.textarea.value = "later edit";
    f.textarea.dispatchEvent(new Event("input"));
    f.textarea.value = message;
    f.textarea.dispatchEvent(new Event("input"));
    original.reject(new TypeError("dispatch response lost"));
    await runCheck();
    assert.equal(f.requests.length, 2);
    sameLookup(original, f.requests[1]);
    for (let i = 0; i < 10; i++) f.composer.update();
    await runCheck();
    assert.equal(f.requests.length, 2);
    f.requests[1].resolve(receipt(f.saved()));
    await tick();
    assert.equal(f.saved().id, id, "accepted input stays lookup-only until visible");
    assert.equal(f.textarea.value, message, "an equal-text edit is still a newer draft");
    assert.equal(f.uuidCalls(), 1);
    assert.equal(f.refreshes.length, 2);
    f.leave();
  }
  const ambiguous = mount();
  ambiguous.form.dispatchEvent(new Event("submit", {cancelable: true}));
  ambiguous.requests[0].reject(new TypeError("original response lost"));
  await runCheck();
  sameLookup(ambiguous.requests[0], ambiguous.requests[1]);
  ambiguous.requests[1].reject(new TypeError("lookup response lost"));
  await tick();
  assert.equal(ambiguous.requests.length, 2);
  assert.equal(ambiguous.saved().id, id);
  ambiguous.leave();

  const saved = {id, selection, message};
  const restored = mount({saved, visible: false, reload: true});
  await runCheck();
  assert.equal(restored.requests.length, 0);
  restored.visible(true);
  await runCheck();
  assert.equal(restored.requests.length, 1);
  assert.equal(restored.textarea.value, "");
  assert.deepEqual(restored.requests[0].body, {message, clientUserMessageId: id, retry: true});
  restored.leave();
  assert(restored.requests[0].signal.aborted);
  restored.requests[0].resolve(receipt(saved));
  await tick();
  assert.deepEqual(restored.saved(), saved);
  assert.equal(restored.refreshes.length, 0);
  assert.equal(restored.uuidCalls(), 0);

  const values = new Map(), issued = new Map();
  const interrupted = mount({values, issued, failPromotion: true});
  interrupted.form.dispatchEvent(new Event("submit", {cancelable: true}));
  await tick();
  assert.equal(interrupted.requests.length, 0);
  assert.equal(issued.get(id).message, message);
  interrupted.leave();
  const recovered = mount({values, issued, draft: "", reload: true});
  await runCheck();
  assert.equal(recovered.requests.length, 1);
  assert.deepEqual(recovered.requests[0].body, {message, clientUserMessageId: id, retry: true});
  recovered.requests[0].resolve(receipt(issued.get(id)));
  await tick();
  assert.equal(issued.size, 1, "accepted original survives until the exact visible handoff");
  recovered.leave();

  const orderKey = `workspace-portal.protected-direct.${scope}.order`;
  const inert = {id: "11112233-4455-4677-8899-aabbccddeeff", message: "Restored unsent text",
    action: "send", attachmentIds: [], state: "waiting"};
  const skippedOrder = new Map([[orderKey, JSON.stringify({schema: 1, entries: [inert]})]]);
  const skippedIssues = new Map();
  const interruptedSkip = mount({values: skippedOrder, issued: skippedIssues, failAfterMove: true});
  interruptedSkip.form.dispatchEvent(new Event("submit", {cancelable: true}));
  await tick();
  assert.equal(interruptedSkip.requests.length, 0);
  assert.deepEqual(JSON.parse(skippedOrder.get(orderKey)).entries.map(row => row.id), [id, inert.id]);
  assert.deepEqual(skippedIssues.get(id), saved);
  interruptedSkip.leave();
  const restoredSkip = mount({values: skippedOrder, issued: skippedIssues, draft: "", reload: true});
  await runCheck();
  assert.equal(restoredSkip.requests.length, 1);
  assert.deepEqual(JSON.parse(skippedOrder.get(orderKey)).entries, [inert]);
  assert.deepEqual(restoredSkip.requests[0].body, {message, clientUserMessageId: id, retry: true});
  restoredSkip.leave();

  for (const [reload, originalD, renewal, opener, issuedFirst, count] of [
    [true, true, true, null, false, 1], [true, false, true, null, false, 0], [false, true, true, {}, false, 0],
    [true, true, true, {}, false, 0], [true, true, true, null, true, 0], [true, true, false, null, false, 0],
  ]) {
    const entry = {...inert, id, message};
    const order = new Map([[orderKey, JSON.stringify({schema: 1, entries: [entry]})]]);
    const issued = new Map(issuedFirst ? [[id, saved]] : []);
    const existing = mount({values: order, issued, draft: "", binding: "f".repeat(64), reload, originalD, renewal, opener});
    await tick();
    const fresh = existing.requests.filter(request => request.body.retry === false);
    assert.equal(fresh.length, count);
    if (issuedFirst) {
      // Reload may already have started the passive lookup of the issued row.
      for (const {body, headers} of existing.requests) {
        assert.deepEqual(body, {message, clientUserMessageId: id, retry: true});
        assert.equal(headers["X-Workspace-Send-Renewal"], "1");
      }
    } else assert.equal(existing.requests.length, count);
    if (count) {
      assert.deepEqual(fresh[0].body, {message, clientUserMessageId: id, retry: false});
      fresh[0].resolve(receipt(saved));
      await tick();
    }
    existing.leave();
  }

  const renewingOrder = new Map(), renewingIssues = new Map();
  const renewing = mount({values: renewingOrder, issued: renewingIssues, failIssueRemoval: true});
  renewing.form.dispatchEvent(new Event("submit", {cancelable: true}));
  const firstRenewal = renewing.requests[0];
  firstRenewal.reject(Object.assign(new Error("New offer needed"), {
    status: 503, code: "message_not_sent", notSent: true, retryable: true,
  }));
  await tick();
  assert.deepEqual(renewingIssues.get(id), saved);
  assert.deepEqual(JSON.parse([...renewingOrder.values()][0]).entries,
    [{id, message, action: "send", attachmentIds: [], state: "waiting"}]);
  renewing.leave();
  const reopened = mount({values: renewingOrder, issued: renewingIssues, draft: "", reload: true});
  await runCheck();
  assert.equal(reopened.requests.length, 1, "overlap permits only the original receipt lookup");
  assert.deepEqual(JSON.parse([...renewingOrder.values()][0]).entries, []);
  sameLookup(firstRenewal, reopened.requests[0]);
  reopened.leave();

  const cappedOrder = new Map(), cappedRenewal = mount({values: cappedOrder});
  const renewable = () => Object.assign(new Error("New offer needed"), {
    status: 503, code: "message_not_sent", notSent: true, retryable: true,
  });
  cappedRenewal.form.dispatchEvent(new Event("submit", {cancelable: true}));
  cappedRenewal.requests[0].reject(renewable());
  await tick();
  assert.equal(cappedRenewal.requests.length, 1);
  cappedRenewal.offer("d".repeat(64));
  assert.deepEqual(cappedRenewal.requests[1].body, cappedRenewal.requests[0].body);
  cappedRenewal.requests[1].reject(renewable());
  await tick();
  cappedRenewal.offer("e".repeat(64));
  await tick();
  assert.equal(cappedRenewal.requests.length, 2, "one automatic renewal per live capture");
  assert.equal(cappedRenewal.saved(), null);
  assert.deepEqual(JSON.parse([...cappedOrder.values()][0]).entries,
    [{id, message, action: "send", attachmentIds: [], state: "waiting"}]);

  const leftDuringSend = mount();
  leftDuringSend.form.dispatchEvent(new Event("submit", {cancelable: true}));
  leftDuringSend.leave();
  leftDuringSend.requests[0].reject(Object.assign(new Error("New offer needed"), {
    status: 503, code: "message_not_sent", notSent: true, retryable: true,
  }));
  await tick();
  assert.deepEqual(leftDuringSend.saved(), saved, "a departed scope keeps the original lookup");
  assert.equal(leftDuringSend.requests.length, 1);

  const refused = mount();
  refused.form.dispatchEvent(new Event("submit", {cancelable: true}));
  refused.requests[0].reject(Object.assign(new Error("Refused"), {
    status: 503, code: "message_not_sent", notSent: true, retryable: false,
  }));
  await tick();
  assert.equal(refused.requests.length, 1);
  assert.equal(refused.saved(), null);
  assert.equal(refused.textarea.value, message, "terminal refusal restores the original draft");

  const accepted = new Map(), oldIssue = new Map([[id, saved]]);
  const quota = mount({accepted, issued: oldIssue, failAccepted: true, draft: "", reload: true});
  await runCheck();
  quota.requests[0].resolve(receipt(saved));
  await tick();
  assert.equal(accepted.size, 0);
  assert.deepEqual(oldIssue.get(id), saved, "failed accepted-preview save keeps the exact lookup record");
  assert.equal(quota.requests.length, 1);
  quota.leave();

  const acceptInterrupted = mount({accepted, issued: oldIssue, draft: "", reload: true});
  await runCheck();
  acceptInterrupted.requests[0].resolve(receipt(saved));
  await tick();
  assert.equal(accepted.get(id).anchor, null, "missing display metadata does not invalidate acceptance");
  assert.deepEqual(oldIssue.get(id), saved, "acceptance keeps the original unchanged");
  acceptInterrupted.leave();
  const acceptRestored = mount({accepted, issued: oldIssue, draft: "", reload: true});
  await runCheck();
  assert.deepEqual(acceptRestored.requests.map(({body}) => body), [{message, clientUserMessageId: id, retry: true}]);
  assert.equal(oldIssue.size, 1, "acceptance does not consume the saved original at mount");
  assert.deepEqual(accepted.get(id).original, saved);
  acceptRestored.leave();

  const full = new Map(Array.from({length: 20}, (_, index) => {
    const entryId = `${String(index).padStart(8, "0")}${id.slice(8)}`;
    return [entryId, {id: entryId, original: {...saved, id: entryId}, kind: "input_received", anchor: null}];
  }));
  const capped = mount({accepted: full, draft: "Leave this in the composer"});
  for (const control of capped.mutations) assert.equal(control.disabled, true, control.label);
  assert.equal(capped.notice.hidden, false);
  assert.match(capped.notice.textContent, /Up to 20 messages can wait in this tab/);
  capped.composer.mutateQueue({action: "edit", selection, message: "Queued edit"});
  capped.composer.mutateQueue({action: "withdraw", selection, message: ""});
  capped.composer.implementPlan({selection, turn, digest: selection});
  capped.form.dispatchEvent(new Event("submit", {cancelable: true}));
  await tick();
  assert.equal(capped.requests.length, 0);
  assert.equal(capped.uuidCalls(), 0);
  assert.equal(capped.textarea.value, "Leave this in the composer");
  assert.equal(full.size, 20, "the bound never evicts accepted previews");

  const belowCapacity = new Map([...full].slice(1));
  const open = mount({accepted: belowCapacity});
  for (const control of open.mutations) assert.equal(control.disabled, false, control.label);
  assert.equal(open.notice.hidden, true);

  const cappedLookup = mount({saved, accepted: belowCapacity, reload: true});
  await runCheck();
  assert.equal(cappedLookup.requests[0].body.retry, true);
  assert.equal(cappedLookup.uuidCalls(), 0);
  cappedLookup.leave();

  const unknown = mount({saved, reload: true});
  await runCheck();
  unknown.requests[0].resolve({...receipt(saved), clientUserMessageId: "another request"});
  await tick();
  for (let i = 0; i < 10; i++) unknown.composer.update();
  assert.equal(unknown.requests.length, 1);
  assert.deepEqual(unknown.saved(), saved);
  assert.equal(unknown.uuidCalls(), 0);
  unknown.leave();

  const returnLookup = {message, clientUserMessageId: id, retry: true};
  const returnOwner = "f".repeat(64), nextID = inert.id;
  const nextOffer = "d".repeat(64), activeOffer = "e".repeat(64);
  const proof = (marker, pending = false) => new Response(JSON.stringify({
    code: "message_not_sent", notSent: true, retryable: true, pending,
  }), {status: 503, headers: {"X-Workspace-Send-Renewal": marker}});
  const runReturnLookup = async () => { await tick(); t.mock.timers.tick(5001); await tick(); };
  const returnedHead = (hasOwner = true) => new Map([[id, hasOwner ? {...saved, owner: returnOwner} : saved]]);
  const capture = f => f.form.dispatchEvent(new Event("submit", {cancelable: true}));

  await t.test("ordinary return keeps a reserved Direct ahead of new captures", async () => {
    for (const [navigation, hasOwner] of [["navigate", true], ["back_forward", true], ["navigate", false]]) {
      const issued = returnedHead(hasOwner);
      const f = mount({issued, navigation, originalD: !hasOwner, renewal: true, wire: true,
        fresh: false, draft: "send after the original", nextID});
      await runReturnLookup();
      assert.equal(f.requests.length, 0, "fresh History is required");
      f.newest(activeOffer);
      capture(f);
      await runReturnLookup();
      const [lookup] = f.requests;
      assert.equal(f.requests.length, 1, "later capture cannot pass the original head");
      assert.deepEqual(lookup.body, returnLookup);
      assert.equal(lookup.headers["x-workspace-send-renewal"], "1");
      assert.equal(lookup.headers["x-workspace-send-frontier"], selection);
      assert(!f.controls().some(button => button.textContent === "Check delivery" || button.textContent === "Resume sending"));
      f.textarea.value = "newer draft stays";
      f.textarea.dispatchEvent(new Event("input"));

      lookup.resolve(proof("direct"));
      await tick();
      f.newest("", {steer: activeOffer, turn});
      assert.equal(f.requests.filter(request => !request.body.retry).length, 0, "Direct proof cannot become Steer");
      assert.deepEqual(issued.get(id), returnedHead(hasOwner).get(id), "hold the original through active work");
      f.newest(nextOffer);
      await tick();
      const freshRequests = f.requests.filter(request => !request.body.retry);
      assert.deepEqual(freshRequests.map(request => request.body), [{...returnLookup, retry: false}]);
      assert.equal(freshRequests[0].headers["x-workspace-send-frontier"], nextOffer);
      assert.equal(freshRequests[0].headers["x-workspace-send-renewal"], undefined);
      assert.equal(f.textarea.value, "newer draft stays");
      freshRequests[0].reject(new TypeError("Direct response lost"));
      await tick();
      f.newest("");
      await runReturnLookup();
      assert.deepEqual(f.requests.at(-1).body, returnLookup, "a lost Direct reply resumes original-ID lookup");
      assert.equal(f.requests.at(-1).headers["x-workspace-send-renewal"], "1");
      assert.equal(f.requests.filter(request => !request.body.retry).length, 1);
      assert.deepEqual(issued.get(id).previousOffers, [{selection}]);
      f.leave();
    }
  });

  await t.test("ordinary return does not dispatch from a generic, pending or invalid proof", async () => {
    for (const [marker, pending] of [["1", false], ["direct", true], ["direct, direct", false]]) {
      const issued = returnedHead();
      const f = mount({issued, renewal: true, wire: true});
      f.newest(nextOffer);
      await runReturnLookup();
      assert.deepEqual(f.requests.map(({body}) => body), [returnLookup]);
      f.requests[0].resolve(proof(marker, pending));
      await tick();
      f.newest(activeOffer);
      await runReturnLookup();
      assert(f.requests.every(request => request.body.retry), "an unproved return remains receipt-only");
      assert.deepEqual(issued.get(id), returnedHead().get(id));
      f.leave();
    }
    const reload = mount({issued: returnedHead(), reload: true, renewal: true, wire: true});
    reload.newest(nextOffer);
    await runReturnLookup();
    assert.deepEqual(reload.requests.map(({body}) => body), [returnLookup]);
    reload.requests[0].resolve(proof("1"));
    await tick();
    reload.newest(activeOffer);
    assert.deepEqual(reload.requests.map(({body}) => body), [returnLookup, {...returnLookup, retry: false}],
      "the existing same-tab reload remains eligible for a generic renewal");
    reload.leave();
  });

  await t.test("ordinary return preserves the head through denial and regrant", async () => {
    const f = mount({issued: returnedHead(), renewal: true, wire: true, nextID, draft: "later capture"});
    f.newest(nextOffer);
    await runReturnLookup();
    assert.deepEqual(f.requests.map(({body}) => body), [returnLookup]);
    f.requests[0].resolve(new Response("{}", {status: 403}));
    await tick();
    const denial = f.composer.deniedDelivery();
    assert(denial);
    f.newest(activeOffer);
    capture(f);
    await runReturnLookup();
    assert.deepEqual(f.requests.map(({body}) => body), [returnLookup]);
    f.composer.reauthorizeDelivery(denial);
    await runReturnLookup();
    assert.deepEqual(f.requests.map(({body}) => body), [returnLookup, returnLookup]);
    assert.equal(f.requests[1].headers["x-workspace-send-renewal"], "1");
    f.leave();
  });

  await t.test("return lookup is scoped and Drop fences a late Direct proof", async () => {
    for (const options of [{opener: {}}, {binding: "0".repeat(64)}, {renewal: false}, {visible: false}, {unmarked: true}]) {
      const issued = returnedHead(!options.unmarked);
      const f = mount({issued, renewal: true, wire: true, ...options});
      f.newest(nextOffer);
      await runReturnLookup();
      assert.equal(f.requests.length, 0);
      assert.deepEqual(issued.get(id), returnedHead(!options.unmarked).get(id));
      f.leave();
    }
    const conflicting = returnedHead();
    conflicting.set(nextID, {...conflicting.get(id), id: nextID, message: "no unique original head"});
    const uncertain = mount({issued: conflicting, renewal: true, wire: true});
    uncertain.newest(nextOffer);
    await runReturnLookup();
    assert.equal(uncertain.requests.length, 0);
    assert.equal(conflicting.size, 2);
    uncertain.leave();

    const issued = returnedHead();
    const f = mount({issued, renewal: true, wire: true, local: true});
    f.newest(nextOffer);
    await runReturnLookup();
    const [lookup] = f.requests;
    assert(lookup, "the current original head should start one marked receipt check");
    assert.deepEqual(lookup.body, returnLookup);
    const drop = f.controls().find(button => button.textContent === "Drop message");
    assert(drop && !drop.disabled);
    f.visible(false);
    assert.equal(f.controls().find(button => button.textContent === "Drop message"), drop);
    assert.equal(drop.disabled, true);
    f.visible(true);
    assert.equal(f.controls().find(button => button.textContent === "Drop message"), drop);
    assert.equal(drop.disabled, false);
    drop.dispatchEvent(new Event("click"));
    assert(lookup.signal.aborted);
    lookup.resolve(proof("direct"));
    await tick();
    f.newest(activeOffer);
    await runReturnLookup();
    assert.equal(f.requests.length, 1);
    assert.equal(issued.has(id), false);
    f.leave();

    const switching = returnedHead();
    const other = mount({issued: switching, renewal: true, wire: true});
    other.newest(nextOffer);
    await runReturnLookup();
    const originalLookup = other.requests[0];
    assert.deepEqual(originalLookup.body, returnLookup);
    other.selectOtherTarget();
    assert(originalLookup.signal.aborted);
    originalLookup.resolve(proof("direct"));
    other.newest(activeOffer);
    await runReturnLookup();
    assert.equal(other.requests.length, 1);
    assert.deepEqual(switching.get(id), returnedHead().get(id));
    other.leave();
  });
});

test("protected queue origins require one complete verified set of sealed edited rows", () => {
  const protectedQueueOrigin = Symbol("protectedQueueOrigin");
  const bind = vm.runInNewContext(
    appSection("  const validEventSequence =", "  const protectedStopFrontier =") +
    appSection("  const bindProtectedQueueOrigins =", "  const ordinarySendEvents =") + "\nbindProtectedQueueOrigins",
    {protectedQueueOrigin},
  );
  const edited = (seq, turnStatus = "completed") => ({kind: "userMessage", turnStatus, itemId: `event/${seq}/future_turn_edited`});
  const read = header => {
    const rows = [edited(18), edited(24, "interrupted"), edited(30, null), edited(33, "completed")];
    rows[3].kind = "tool";
    bind(header, rows);
    return rows.map(row => row[protectedQueueOrigin]);
  };
  assert.deepEqual(read("18:13,24:14"), ["13", "14", undefined, undefined]);
  for (const header of [undefined, "18:13, 24:14", "18:13,24:13", "18:13,18:14", "24:14,18:13",
    "18:13,24:24", "18:13,24:014", "18:13,24:9223372036854775808", "18:13,30:14", "18:13,31:14", "18:13,33:14"]) {
    assert.deepEqual(read(header), [undefined, undefined, undefined, undefined], header);
  }
  const max = edited("9223372036854775807");
  bind("9223372036854775807:9223372036854775806", [max]);
  assert.equal(max[protectedQueueOrigin], "9223372036854775806");
});

test("only entering Conversation schedules an immediate snapshot, independently of layout", () => {
  const slice = (start, end) => {
    const first = source.indexOf(start), last = source.indexOf(end, first + start.length);
    assert(first >= 0 && last > first);
    return source.slice(first, last);
  };
  const sessionPanels = ["codex", "settings"].map(id => {
    let active = id === "codex";
    return {id, classList:{contains:() => active, toggle:(_name, selected) => { active = selected; }}};
  });
  const sessionTabs = sessionPanels.map(({id}) => ({dataset:{sessionTab:id}, classList:{toggle(){}}, setAttribute(){}}));
  const scheduled = [];
  const page = Object.assign(new EventTarget(), {querySelectorAll: () => []});
  const activate = vm.runInNewContext(
    slice("  const activateSessionTab =", "  sessionTabs.forEach((tab, index)") +
    slice("  if (retryRoot) transcriptResize.observe(retryRoot);", "  document.addEventListener(\"visibilitychange\", resizeTranscript);") +
    slice("  function scheduleRefresh(", "  const markMessageOutcomeUnknown =") + "\nactivateSessionTab",
    {document:page, page, browser:{CustomEvent}, sessionPanels, sessionTabs, retryRoot:null,
      codexReadingPosition: null, transcriptReadable:() => false, sync:{scheduleRefresh:delay => scheduled.push(delay)}},
  );
  activate("codex"); // Click/hash events can reselect the active section.
  activate("settings");
  activate("settings");
  assert.deepEqual(scheduled, []);
  activate("codex");
  activate("codex");
  assert.deepEqual(scheduled, [0]);
  activate("settings");
  activate("codex");
  assert.deepEqual(scheduled, [0, 0]);
});

test("JSON body abort/transport failure and malformed success never become snapshots", async () => {
  for (const bodyFailure of [new SyntaxError("invalid JSON"), new TypeError("body connection lost")]) {
    const request = createRequest(async () => ({ok:true,status:200,json:async () => {throw bodyFailure;}}));
    await assert.rejects(request("/fixture"), error => error === bodyFailure);
  }
  for (const rejectBody of [false,true]) {
    const body = deferred(), abort = new AbortController();
    const request = createRequest(async () => ({ok:true,status:200,json:() => body.promise}));
    const reading = request("/fixture", {signal:abort.signal}); await tick();
    abort.abort(); if (rejectBody) body.reject(abort.signal.reason); else body.resolve({late:true});
    await assert.rejects(reading, error => error.name === "AbortError");
  }
  await assert.rejects(createRequest(async () => ({ok:false,status:503,json:async () => {throw new SyntaxError();}}))("/fixture"), /Request failed \(503\)/);
  assert.deepEqual(await createRequest(async () => ({ok:true,status:204,json:() => {throw Error("bodyless");}}))("/fixture"), {});
});

test("limits pause retires the old slot before its transport settles", async () => {
  for (const fails of [false,true]) {
    const reads=[], applied=[];
    const limits=createCodexLimitsReader((_url, options) => {const read=deferred(); reads.push({...read,signal:options.signal}); return read.promise;}, value=>applied.push(value));
    const old=limits.refresh(); limits.pause(); const fresh=limits.refresh();
    assert.equal(reads.length,2); assert(reads[0].signal.aborted);
    if (fails) reads[0].reject(Error("old")); else reads[0].resolve({old:true});
    await old; assert.equal(limits.refresh(),fresh); assert.equal(applied.length,0);
    reads[1].resolve({fresh:true}); await fresh; assert.deepEqual(applied,[{fresh:true}]);
  }
});

test("deadline failure stays visible and access failures keep their status",async()=>{
  const failures=[];
  const limits=createCodexLimitsReader((_url,{signal})=>new Promise((_resolve,reject)=>signal.addEventListener("abort",()=>reject(signal.reason))),
    (_snapshot,failed,error)=>{if(failed)failures.push(error);},{deadlineMs:5});
  await limits.refresh();assert.equal(failures[0].name,"TimeoutError");assert.equal(failures[0].message,"The request timed out. Try again.");
  const denied=Object.assign(Error("Access denied"),{status:403});
  const restricted=createCodexLimitsReader(async()=>{throw denied;},(_snapshot,failed,error)=>{if(failed)failures.push(error);},{retryInitialMs:5});
  await restricted.refresh();assert.equal(failures[1],denied);restricted.pause();limits.pause();
});

// Mount the shipped lane functions, preserving their actual slot/finally wiring.
// The transport deliberately ignores AbortSignal to exercise late settlements.
function lane(name, typed = false) {
  const reads=[], applied=[], failures=[], timers=new Map(); let timerID=0,time=100000;
  const request=(_url, options) => {const read=deferred(); reads.push({...read,signal:options.signal}); return read.promise;};
  const element={hidden:true,textContent:"",querySelector:()=>({textContent:""}),querySelectorAll:()=>[],classList:{contains:()=>true},addEventListener(){}};
  const notice={begin(){},success(){applied.push("success");},failure(error){failures.push(error);applied.push(error.message);},cancel(){}};
  const context={createReadScope,resourceCountPresentation,updateRailCount,Date:class extends Date {static now(){return time;}},document:{hidden:false,getElementById:()=>element,querySelector:()=>null,querySelectorAll:()=>[],addEventListener(){}},
    setTimeout:(fn,delay)=>{timers.set(++timerID,{fn,delay});return timerID;},clearTimeout:id=>timers.delete(id),
    refreshPolicy:{detailsDeadlineMs:10000,pendingDeadlineMs:10000,queueDeadlineMs:10000,detailsMs:5000,retryInitialMs:2000,retryMaxMs:30000,activityIdleMs:5000,activityActiveMs:1000},
    pendingStatus:element,pageReads:createReadScope(),client:{details:options=>request("details",options),pending:options=>request("pending",options),reconcileQueue:async()=>{},queue:options=>request("queue",options),activity:options=>request("activity",options)},request,
    currentThreadId:"thread-1",slug:"example",interactive:true,executionHeld:false,artifactList:{},teamSettingsGeneration:0,teamSettingsGenerationRead:0,
    codexBackend:true,codexMemberReady:true,dispatchReadReady:true,piBackend:false,piPageScope:{epoch:0},
    messageDispatcher: null,
    codexReadingPosition: null, goalView: null, pauseCodexGoal() {},
    threadStatusBadge:createThreadStatusBadge(element,"thread-1"),
    conversationAssets:{createRefreshNotice:()=>notice},
    lifecycle:{reconcileCompletedArchive:()=>false,refreshTarget(){}},applyRecoveryStatus(){},
    repositoryReviewLoading:null,repositoryReview:null,selectedMember:"",updateTeamWork(){},refreshTeamLeadSettings(){},teamActivityPresentation:()=>({}),
    renderPendingEntries:entries=>applied.push(entries),sync:{pendingInvalidationSupported:typed},
    threadActive:false,liveSettingsSaving:false,liveSettingsController:null,teamSettingsController:null,
    renderQueue:entries=>applied.push(entries),latestThreadPayload:null,activityTransition:{key:"",revision:0},activitySnapshot:null,activityAvailable:false,activityReadFailed:false,activityRead:null,lastActivityReadAt:-Infinity,activityRequestMs:Infinity,activityReadBinding:"",activityDisplayBinding:()=>"fixture-binding",
    // This slot-only fixture has no display renderer; the full activityPage below mounts it.
    currentActivityDisplay:()=>({available:false}),
    timingClock:{received:()=>applied.push("received"),failed:()=>applied.push("failed")},scheduleActivity(){},updateCodexWork(){}};
  let start,end,expression;
  if (name === "details") {
    context.applyCount = mountResourceCounts(context.document);
    start = source.indexOf(detailsStart);
    end = source.indexOf(detailsEnd, start);
    expression = "refreshSessionDetails";
  }
  else if(name==="team") {start=source.indexOf("  let teamStatsRead =");end=source.indexOf("  document.querySelector('[data-session-tab=\"team\"]')",start);expression="refreshTeamStats";}
  else if(name==="activity") {start=source.indexOf("  const refreshActivity =");end=source.indexOf("  pauseTiming =",start);expression="refreshActivity";}
  else if(name==="pending") {start=source.indexOf("  const pendingRetry =");end=source.indexOf("  pendingRetry?.addEventListener",start);expression="refreshPending";}
  else {start=source.indexOf("  const queueStatus =");end=source.indexOf("  queueRetry?.addEventListener",start);expression="refreshQueue";}
  assert(start>0 && end>start, name);
  const api=vm.runInNewContext(source.slice(start,end)+`\n({refresh:${expression},${name==="team"?"payload:()=>teamStatsPayload,":""}})`,context);
  return {api,context,reads,applied,failures,timers,setTime:value=>{time=value;},retire(){context.pageReads.pause();context.pageReads.resume();}};
}

test("Pi never starts the unsupported pending or queue lane", async () => {
 for(const kind of ["pending","queue"]){
  const h=lane(kind);h.context.codexBackend=false;await h.api.refresh(true);
  assert.equal(h.reads.length,0);assert.equal(h.failures.length,0);assert.equal(h.timers.size,0);
 }
});

test("details refresh observes both mounted worker settings controllers", async (t) => {
  const h=lane("details"), refreshed=[];
  t.after(()=>h.context.pageReads.pause());
  h.context.liveSettingsController={refreshProvider:()=>refreshed.push("conversation")};
  h.context.teamSettingsController={refreshProvider:()=>refreshed.push("team")};
  const reading=h.api.refresh();
  assert.deepEqual(refreshed,["conversation","team"]);
  assert.equal(h.reads.length,1);
  h.reads[0].resolve({});await reading;
  assert.deepEqual(h.failures,[]);
});

function selectedCodexMemberDetails() {
  const h = lane("details");
  const options = [{value: "lead"}, {value: "implementer0"}];
  const selector = {options, value: "implementer0", disabled: false,
    toggleAttribute(name, value) { this[name] = value; }};
  const send = {disabled: false, toggleAttribute: selector.toggleAttribute};
  const actions = {inert: false};
  const originalGet = h.context.document.getElementById;
  const navigations = [], recoveries = [];
  Object.assign(h.context, {
    selectedMember: "implementer0",
    body: {dataset: {sessionObservation: "original"}},
    URL,
    location: {href: "https://example.test/example/?member=implementer0#codex",
      replace: url => navigations.push(String(url))},
    applyRecoveryStatus(recovery) { recoveries.push(recovery); send.disabled = false; },
  });
  Object.assign(h.context.document, {
    getElementById: id => ({"codex-member": selector, "message-send": send})[id] || originalGet(id),
    querySelectorAll: selector => selector.startsWith("#message-form") ? [actions] : [],
  });
  return {...h, options, selector, send, actions, navigations, recoveries};
}

test("unknown Codex member readiness keeps the selection inactive through timeout and recovery", async t => {
  const h = selectedCodexMemberDetails();
  t.after(() => h.context.pageReads.pause());
  const reading = h.api.refresh();
  h.reads.at(-1).reject(Object.assign(new Error("Timed out"), {name: "TimeoutError"}));
  await reading;
  const assertHeld = () => {
    assert.equal(h.selector.value, "implementer0");
    assert.equal(h.selector.options, h.options);
    assert.equal(h.selector.disabled, true);
    assert.equal(h.send.disabled, true);
    assert.equal(h.actions.inert, true);
    assert.equal(h.context.dispatchReadReady, false);
    assert.deepEqual(h.navigations, []);
    assert.deepEqual(h.recoveries, []);
  };
  assertHeld();
  const unknown = h.api.refresh();
  h.reads.at(-1).resolve({observationIdentity: "original", readyMembers: null, recovery: {state: "unavailable"}});
  await unknown;
  assertHeld();
  const fresh = h.api.refresh();
  assertHeld();
  h.reads.at(-1).resolve({observationIdentity: "original", readyMembers: ["implementer0"], recovery: {state: "active"}});
  await fresh;
  assert.equal(h.selector.options, h.options);
  assert.equal(h.selector.value, "implementer0");
  assert.equal(h.selector.disabled, false);
  assert.equal(h.actions.inert, false);
  assert.equal(h.send.disabled, false);
  assert.deepEqual(h.navigations, []);
  assert.deepEqual(h.recoveries, [{state: "active"}]);
});

test("verified Codex member removal uses the existing lead navigation", async t => {
  const h = selectedCodexMemberDetails();
  t.after(() => h.context.pageReads.pause());
  const reading = h.api.refresh();
  h.reads.at(-1).resolve({observationIdentity: "original", readyMembers: []});
  await reading;
  assert.equal(h.actions.inert, true);
  assert.deepEqual(h.recoveries, []);
  assert.deepEqual(h.navigations, ["https://example.test/example/#codex"]);
});

function lifecycleDetails(pendingLifecycle = "", protectedSession = false, update = false, sessionStorage, saveUpdateDrafts) {
  const h=lane("details"), elements=new Map(), navigations=[], revivals=[];
  const node=()=>({hidden:false,textContent:"",dataset:{},listeners:{},
    addEventListener(name,handler){this.listeners[name]=handler;},
    toggleAttribute(name,value){this[name]=value;},querySelector:()=>null});
  for(const id of ["lifecycle-operation-status","lifecycle-operation-title","lifecycle-operation-detail",
    "lifecycle-operation-retry","archive-preparation-cancel","archive-session-open","revive-session-open"]) elements.set(id,node());
  if (!protectedSession) elements.set("session-files",node());
  const dialog=node(), form=node(), submit=node();
  dialog.open=false;dialog.showModal=()=>{dialog.open=true;};dialog.close=()=>{dialog.open=false;};
  dialog.querySelector=selector=>selector==="form"?form:dialog.summary;
  form.prepend=summary=>{dialog.summary=summary;};form.querySelectorAll=()=>[submit];
  elements.set("revive-session-dialog",dialog);elements.set("revive-session-form",form);
  if (update) {
    for (const id of ["restart-update-open", "restart-update-form", "restart-update-versions",
      "restart-update-passive-notice", "restart-update-interrupt-notice",
      "restart-update-goals-paused", "restart-update-goal-resume"]) elements.set(id, node());
    const updateDialog = node();
    updateDialog.showModal = () => { updateDialog.open = true; };
    updateDialog.close = () => { updateDialog.open = false; };
    elements.set("restart-update-dialog", updateDialog);
  }
  const target={targetIdentityVersion:2,targetId:"archived-target",slug:"example",archived:true,
    lifecycle:"archived",location:"archive",threadId:"thread-1"};
  const operation={kind:"archive",state:"complete",phase:"complete",receiptId:"archive-receipt",
    options:{journalExpected:true,journalId:"a".repeat(64)},currentTarget:target};
  const accepted={kind:"revive",state:"running",receiptId:"revive-receipt",redirect:"/example/",
    options:{targetId:target.targetId,journalId:"b".repeat(64)}};
  const initialRead = deferred();
  let operationReads = 0;
  const context={...h.context,saveUpdateDrafts,createLifecycleTargetState,lifecycleOperationMatches,lifecyclePresentation,lifecycleRecoveryAction,protectedSession,sessionStorage,
    setControlLabel:(element,label)=>{element.textContent=label;},
    body:{dataset:{session:target.slug,pendingLifecycle,lifecycleTargetId:target.targetId,lifecycle:target.lifecycle,
      archived:"true",rootThreadId:target.threadId}},
    document:{...h.context.document,getElementById:id=>elements.get(id)||null,createElement:node},
    location:{reload(){navigations.push("reload");dialog.close();},assign:path=>navigations.push(path)},
    client:{...h.context.client,operation:()=>operationReads++ === 0 ? initialRead.promise : Promise.resolve(operation),
      revive:async(...args)=>{revivals.push(args);return accepted;}},
    window:new EventTarget(),setInterval:fn=>{context.clock=fn;return 1;},clearInterval(){context.clock=null;}};
  context.applyCount = mountResourceCounts(context.document);
  const section=(start,end)=>source.slice(source.indexOf(start),source.indexOf(end,source.indexOf(start)));
  const mount=section("  const mountSessionLifecycle =", "  if (typeof module !==").replace(
    "return {target: lifecycleTargets.current,",
    "return {retry:retryRevive, open:openLifecycleConfirmation, show:showLifecycle, last:()=>lastLifecycleOperation, target: lifecycleTargets.current,",
  );
  const script=mount+
    "\nconst lifecycle = mountSessionLifecycle({body, client, pageReads: protectedSession ? undefined : pageReads, protectedSession, saveUpdateDrafts});\n"+
    appSection(detailsStart, detailsEnd);
  const api=vm.runInNewContext(script+"\n({...lifecycle,refresh:refreshSessionDetails,pending:()=>body.dataset.pendingLifecycle})",context);
  return {...h,api,context,dialog,form,submit,target,operation,accepted,initialRead,navigations,revivals,elements,
    cancel:elements.get("archive-preparation-cancel"),detail:elements.get("lifecycle-operation-detail"),
    title:elements.get("lifecycle-operation-title"),open:elements.get("revive-session-open")};
}

test("restart update confirms the displayed pair and monitors the exact receipt", async t => {
  const template = fs.readFileSync(__dirname + "/templates/session.html", "utf8");
  const dialog = template.match(/<dialog id="restart-update-dialog">([\s\S]*?)<\/dialog>/)[1];
  assert.ok(dialog.includes("Agents have up to five minutes to finish their work. If the portal can’t verify a safe restart by then, the session keeps running. You may lose unsaved terminal input or media. If recovery fails after shutdown, the session may stay stopped."));
  assert.ok(dialog.includes("After 4 minutes 45 seconds, the portal can interrupt work that’s still running. Commands may already have taken effect. If the portal can’t verify a safe restart within six minutes, the session keeps running."));
  assert.ok(dialog.includes("Active goals stay paused even if the restart fails."));
  assert.ok(dialog.includes("After a successful restart, the update may resume one eligible goal it paused between turns. Other paused goals stay paused."));
  const h = lifecycleDetails("", true, true);
  t.after(() => h.context.pageReads.pause());
  const id = "a".repeat(64), calls = [];
  const offer = {slug: "example", targetId: id, sessionTargetId: h.target.targetId, sourceVersion: "1.0", targetVersion: "2.0", interruptAvailable: true};
  const accepted = {kind: "restart-update", slug: offer.slug, receiptId: "receipt", state: "running",
    phase: "starting", attempt: 1, options: {...offer, journalId: "journal"}};
  h.context.client.restartUpdateOffer = async () => ({...offer});
  h.context.client.restartUpdate = async (...args) => { calls.push(args); return accepted; };
  h.initialRead.resolve({state: "idle"});
  await tick();
  await h.elements.get("restart-update-open").listeners.click();
  assert.equal(h.elements.get("restart-update-dialog").open, true);
  assert.equal(h.elements.get("restart-update-versions").textContent, "Snajpagent 1.0 → 2.0");
  assert.equal(h.elements.get("restart-update-passive-notice").hidden, true);
  assert.equal(h.elements.get("restart-update-interrupt-notice").hidden, false);
  assert.deepEqual(calls, []);
  h.elements.get("restart-update-form").listeners.submit({preventDefault() {}});
  await tick();
  assert.deepEqual(calls, [[id, undefined, true, false]]);
  assert.equal(h.title.textContent, "Updating Snajpagent");
  assert.equal(h.detail.textContent, "Snajpagent 1.0 → 2.0 Waiting for work to finish and checking whether the session can restart safely.");
  // An unrelated completed receipt cannot cause navigation or show Retry.
  h.context.client.operation = async () => ({...accepted, state: "complete", options: {...accepted.options, journalId: "other"}});
  const timer = [...h.timers.values()].find(item => item.delay === 1200);
  await timer.fn();
  assert.deepEqual(h.navigations, []);
  assert.match(h.detail.textContent, /The lifecycle operation changed/);
  assert.doesNotMatch(h.detail.textContent, /before shutdown|session may be stopped|before the session stopped/);
  assert.equal(h.elements.get("lifecycle-operation-retry").hidden, true);
});

test("restart update carries goal consent only in its first capable submit", async t => {
  const h = lifecycleDetails("", true, true);
  t.after(() => h.context.pageReads.pause());
  const offer = {slug: "example", targetId: "target", sessionTargetId: h.target.targetId,
    sourceVersion: "1.0", targetVersion: "2.0", interruptAvailable: true, goalResumeAvailable: true};
  const accepted = {kind: "restart-update", slug: offer.slug, receiptId: "receipt", state: "running",
    phase: "starting", attempt: 1, goalResumeOutcome: "pending", options: {...offer, journalId: "journal"}};
  const calls = [];
  h.context.client.restartUpdateOffer = async () => ({...offer});
  h.context.client.restartUpdate = async (...args) => { calls.push(args); return accepted; };
  h.initialRead.resolve({state: "idle"});
  await tick();
  await h.elements.get("restart-update-open").listeners.click();
  assert.equal(h.elements.get("restart-update-goal-resume").hidden, false);
  assert.equal(h.elements.get("restart-update-goals-paused").hidden, true);
  h.elements.get("restart-update-form").listeners.submit({preventDefault() {}});
  await tick();
  assert.deepEqual(calls, [["target", undefined, true, true]]);
  h.context.client.operation = async () => ({...accepted, state: "paused", goalResumeOutcome: undefined,
    updateRetryable: true, error: "The update may have interrupted work. Commands may already have taken effect. Active goals that were paused stay paused."});
  await [...h.timers.values()].find(item => item.delay === 1200).fn();
  assert.match(h.detail.textContent, /paused before shutdown/);
  assert.match(h.detail.textContent, /Commands may already have taken effect/);
  assert.match(h.detail.textContent, /The update could not confirm that the goal resumed/);
  assert.doesNotMatch(h.detail.textContent, /that were paused stay paused/);
});

test("restart goal notice survives the existing reload for the exact receipt", async t => {
  const values = new Map(), storage = {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, value),
    removeItem: key => values.delete(key),
  };
  const h = lifecycleDetails("", true, true, storage);
  t.after(() => h.context.pageReads.pause());
  const offer = {slug: "example", targetId: "target", sessionTargetId: h.target.targetId,
    sourceVersion: "1.0", targetVersion: "2.0", interruptAvailable: true, goalResumeAvailable: true};
  const accepted = {kind: "restart-update", slug: offer.slug, receiptId: "receipt", state: "running",
    phase: "starting", attempt: 1, goalResumeOutcome: "pending", options: {...offer, journalId: "journal"}};
  h.context.client.restartUpdateOffer = async () => ({...offer});
  h.context.client.restartUpdate = async () => accepted;
  h.initialRead.resolve({state: "idle"});
  await tick();
  await h.elements.get("restart-update-open").listeners.click();
  h.elements.get("restart-update-form").listeners.submit({preventDefault() {}});
  await tick();
  const success = {...accepted, state: "complete", phase: "complete", goalResumeOutcome: "resumed"};
  h.context.client.operation = async () => success;
  await [...h.timers.values()].find(item => item.delay === 1200).fn();
  assert.deepEqual(h.navigations, ["reload"]);

  const crossed = lifecycleDetails("", true, true, storage);
  t.after(() => crossed.context.pageReads.pause());
  crossed.initialRead.resolve({...success, receiptId: "different", goalResumeOutcome: undefined});
  await tick();
  assert.doesNotMatch(crossed.detail.textContent, /goal resumed|could not confirm/);
  assert.equal(crossed.elements.get("lifecycle-operation-status").hidden, true);

  const reloaded = lifecycleDetails("", true, true, storage);
  t.after(() => reloaded.context.pageReads.pause());
  reloaded.initialRead.resolve({...success, goalResumeOutcome: "unconfirmed"});
  await tick();
  assert.equal(reloaded.title.textContent, "Update complete");
  assert.equal(reloaded.detail.textContent, "The goal resumed.");
  assert.equal(values.size, 0);
});

test("fresh restart status reports possible effects and unconfirmed continuation", async t => {
  for (const [state, phase, title] of [
    ["paused", "stopping", "Update and restart"],
    ["complete", "complete", "Update complete"],
  ]) {
    const h = lifecycleDetails("", true, true);
    t.after(() => h.context.pageReads.pause());
    h.initialRead.resolve({kind: "restart-update", slug: "example", state, phase, receiptId: "receipt", attempt: 1,
      options: {targetId: "target", journalId: "journal", journalExpected: true,
        sessionTargetId: h.target.targetId, targetVersion: "2.0"},
      error: "The update may have interrupted work. Commands may already have taken effect.",
      goalResumeOutcome: "unconfirmed"});
    await tick();
    assert.equal(h.title.textContent, title);
    assert.match(h.detail.textContent, /Commands may already have taken effect/);
    assert.match(h.detail.textContent, /The update could not confirm that the goal resumed/);
    assert.doesNotMatch(h.detail.textContent, /goals that were paused stay paused/);
  }
});

test("restart disposition and observed goal outcome are separate", () => {
  const operation = {kind: "restart-update", state: "complete", options: {targetVersion: "2.0"}};
  for (const [outcome, detail] of [
    ["resumed", "The goal resumed."],
    ["unconfirmed", "The update could not confirm that the goal resumed."],
    ["not_needed", ""],
    [undefined, ""],
  ]) {
    const presentation = lifecyclePresentation({...operation, goalResumeOutcome: outcome});
    assert.equal(presentation.title, detail ? "Update complete" : "");
    assert.equal(presentation.tone, detail ? "complete" : "idle");
    assert.equal(presentation.detail, detail);
    assert.equal(presentation.retry, false);
  }
});

test("restart update observes a lost reply and does not submit again", async t => {
  const h = lifecycleDetails("", true, true);
  t.after(() => h.context.pageReads.pause());
  const offer = {slug: "example", targetId: "target", sessionTargetId: h.target.targetId,
    sourceVersion: "1.0", targetVersion: "2.0"};
  const accepted = {kind: "restart-update", slug: offer.slug, receiptId: "receipt", state: "running",
    attempt: 1, options: {...offer, journalId: "journal"}};
  const submissions = [];
  let reads = 0;
  h.context.client.restartUpdateOffer = async () => offer;
  h.context.client.restartUpdate = async (...args) => { submissions.push(args); throw new TypeError("disconnected"); };
  h.initialRead.resolve({state: "idle"});
  await tick();
  h.context.client.operation = async () => {
    reads++;
    return accepted;
  };
  await h.elements.get("restart-update-open").listeners.click();
  assert.equal(h.elements.get("restart-update-passive-notice").hidden, false);
  assert.equal(h.elements.get("restart-update-interrupt-notice").hidden, true);
  h.elements.get("restart-update-form").listeners.submit({preventDefault() {}});
  await tick();
  assert.deepEqual(submissions, [["target", undefined, false, false]]);
  assert.equal(reads, 1);
  assert.equal(h.title.textContent, "Updating Snajpagent");
  assert.equal(h.detail.textContent, "Snajpagent 1.0 → 2.0");
  assert.deepEqual(h.navigations, []);
});

test("restart update shows only proved pre-shutdown outcomes from the monitor", async t => {
  for (const [state, phase, outcome] of [
    ["paused", "starting", "The update paused before shutdown."],
    ["failed", "not_started", "The update ended before the session stopped."],
  ]) {
    await t.test(state, async t => {
      const h = lifecycleDetails("", true, true);
      t.after(() => h.context.pageReads.pause());
      const running = {kind: "restart-update", slug: "example", receiptId: "receipt", state: "running",
        phase: "starting", attempt: 1, options: {targetId: "target", sessionTargetId: h.target.targetId,
          journalId: "journal", sourceVersion: "1.0", targetVersion: "2.0"}};
      h.initialRead.resolve(running);
      await tick();
      h.context.client.operation = async () => ({...running, state, phase, error: "The readiness check did not pass."});
      await [...h.timers.values()].find(item => item.delay === 1200).fn();
      assert.equal(h.detail.textContent, `Snajpagent 1.0 → 2.0 ${outcome} The readiness check did not pass.`);
      assert.equal(h.elements.get("lifecycle-operation-retry").hidden, true);
      assert.deepEqual(h.navigations, []);
    });
  }
});

test("stopped update retries only with its matching receipt and reloads the same page", async t => {
  const h = lifecycleDetails("restart-update", true);
  t.after(() => h.context.pageReads.pause());
  const options = {targetId: "target", sessionTargetId: h.target.targetId,
    journalId: "journal", sourceVersion: "1.0", targetVersion: "2.0"};
  const paused = {kind: "restart-update", slug: "example", receiptId: "receipt", state: "paused",
    phase: "stopping", attempt: 1, options: {...options, journalExpected: true}};
  const calls = [];
  h.context.client.restartUpdate = async (...args) => { calls.push(args); return {...paused, attempt: 2, state: "running"}; };
  h.initialRead.resolve({...paused, updateRetryable: false});
  await tick();
  const retry = h.elements.get("lifecycle-operation-retry");
  assert.equal(retry.hidden, true);
  assert.equal(h.detail.textContent, "Snajpagent 1.0 → 2.0 The update paused. The session may be stopped.");
  retry.listeners.click();
  assert.deepEqual(calls, []);
  h.api.show({...paused, updateRetryable: true});
  assert.equal(retry.hidden, false);
  assert.equal(retry.textContent, "Retry update");
  assert.equal(h.detail.textContent, "Snajpagent 1.0 → 2.0 The update paused. The session may be stopped. Choose Retry update to continue with the original deadline.");
  retry.listeners.click();
  await tick();
  assert.deepEqual(calls, [["target", "receipt", false, false]]);
  assert.equal(h.detail.textContent, "Stopping the session and verifying recovery.");
  h.context.client.operation = async () => ({...paused, attempt: 2, state: "complete"});
  const timer = [...h.timers.values()].find(item => item.delay === 1200);
  await timer.fn();
  assert.deepEqual(h.navigations, ["reload"]);
});

test("the operation list cancels the displayed archive attempt through the session client",async()=>{
  const {createSessionClient,cleanupCompletedDeleteStorage}=require("./static/app.js");
  const elements=[], sent=[];
  const node=()=>{
    const element={append(){this.childElementCount++;},childElementCount:0,remove(){},insertBefore(){},
      addEventListener(name,fn){this[name]=fn;}};
    elements.push(element);
    return element;
  };
  const section=(start,end)=>source.slice(source.indexOf(start),source.indexOf(end,source.indexOf(start)));
  const render=vm.runInNewContext(section("  const lifecycleKindLabel =","  const lifecyclePresentation =")+
    section("  const updateText =","  const archiveDetails =")+"\nrenderIndexOperations",{
      document:{createElement:node,getElementById:node},HTMLAnchorElement:class {},
      createSessionClient,cleanupCompletedDeleteStorage,lifecyclePresentation,refreshIndexStatus:async()=>{},
      apiPath:(slug,action)=>`/api/sessions/${slug}/${action}`,
      request:async(path,options)=>sent.push([path,options.method,JSON.parse(options.body)])});
  const running={slug:"example",kind:"archive",state:"running",phase:"checking",receiptId:"same",attempt:1};
  render([running]);
  const button=()=>elements.findLast(e=>e.textContent==="Cancel preparation");
  const first=button();
  render([{...running,attempt:2}]);
  await first.click();
  await button().click();
  assert.deepEqual(sent,[1,2].map(attempt=>["/api/sessions/example/operation/cancel","POST",{receiptId:"same",attempt}]));
  render([{...running,attempt:2,state:"failed",phase:"canceled",error:"Archival will not start."}]);
  assert.equal(elements.findLast(e=>e.className?.startsWith("operation-state ")).textContent,"Archive preparation canceled");
});

test("archive cancellation survives a late status read and keeps a refusal visible",async(t)=>{
  const h=lifecycleDetails("archive");t.after(()=>h.context.pageReads.pause());
  const running={kind:"archive",state:"running",phase:"checking",receiptId:"receipt-1",attempt:1};
  h.initialRead.resolve(running);
  await tick();
  assert.equal(h.cancel.hidden,false);
  const poll=()=>{
    const [id,timer]=[...h.timers].find(([,timer])=>timer.delay===1200);
    h.timers.delete(id);
    return timer.fn();
  };
  const click=()=>h.cancel.listeners.click({currentTarget:h.cancel});
  const sent=[];
  h.context.client.cancelArchivePreparation=async (...args)=>{sent.push(args);throw Error("Request failed (503)");};
  await click();
  h.context.clock();
  h.context.client.operation=async()=>({...running,phase:"rechecking"});
  await poll();
  assert.match(h.detail.textContent,/Request failed \(503\)/);
  assert.equal(h.cancel.disabled,false);
  const canceled={...running,state:"failed",archivePreparation:{state:"canceled"},error:"Archival will not start."};
  const read=deferred();
  h.context.client.operation=()=>read.promise;
  const late=poll();
  h.context.client.cancelArchivePreparation=async (...args)=>{sent.push(args);return canceled;};
  await click();
  read.resolve(running);await late;
  assert.deepEqual(sent,[["receipt-1",1],["receipt-1",1]]);
  assert.equal(h.title.textContent,"Archive preparation canceled");
  assert.equal(h.detail.textContent,canceled.error);
  assert.equal(h.cancel.hidden,true);
  assert.equal(h.context.clock,null);
  assert.deepEqual(h.navigations,[]);
});

test("completed archive history cannot reload away a fresh revival confirmation",async(t)=>{
  const h=lifecycleDetails();t.after(()=>h.context.pageReads.pause());
  h.open.listeners.click();await tick();assert(h.dialog.open);
  const reading=h.api.refresh();
  h.reads[0].resolve({currentTarget:h.target,pendingLifecycle:"",repositoriesHTML:""});await reading;
  assert.deepEqual(h.navigations,[],"historical completion must not create an archive reload intent");
  assert.equal(h.api.pending(),"");assert(h.dialog.open);
  assert.equal(h.title.textContent,"Archive complete","history remains displayed");
  assert.equal(h.operation.options.journalExpected,true,"receipt recovery evidence remains unchanged");
  await h.form.listeners.submit({preventDefault(){},submitter:h.submit});
  assert.deepEqual(h.revivals,[[false,h.target.targetId,""]]);
});

for (const path of ["confirm","retry","lost response"]) {
  test(`revive via ${path} stays in the session through completion`,async(t)=>{
    const h=lifecycleDetails();t.after(()=>h.context.pageReads.pause());
    const complete={...h.accepted,state:"complete"};
    if(path==="retry"){
      h.api.show({...h.accepted,state:"failed",options:{...h.accepted.options,journalExpected:true}});
      const calls=[];
      h.context.client.retryOperation=async(...args)=>{calls.push(args);return h.accepted;};
      await h.api.retry();
      assert.deepEqual(calls,[[h.accepted.receiptId,h.accepted.options.journalId]]);
    }else{
      await h.api.open("revive");
      if(path==="lost response"){
        h.context.client.revive=async()=>{throw Error("reply lost");};
        h.context.client.operation=async()=>complete;
      }
      await h.form.listeners.submit({preventDefault(){},submitter:h.submit});
      assert.equal(h.dialog.open,false);
    }
    if(path!=="lost response"){
      assert.deepEqual(h.navigations,[]);
      assert.equal(h.api.last().receiptId,h.accepted.receiptId);
      h.context.client.operation=async()=>complete;
      await [...h.timers.values()].find(timer=>timer.delay===1200).fn();
      assert.equal(h.context.clock,null);
    }
    assert.deepEqual(h.navigations,["reload"]);
  });
}

test("a genuinely pending archive still reloads after its details confirm completion",async(t)=>{
  const h=lifecycleDetails("archive");t.after(()=>h.context.pageReads.pause());
  assert.equal(h.api.pending(),"archive");
  const reading=h.api.refresh();
  h.reads[0].resolve({currentTarget:h.target,pendingLifecycle:"",repositoriesHTML:""});await reading;
  assert.deepEqual(h.navigations,["reload"]);assert.equal(h.api.pending(),"");
});

test("the protected Revive control uses the same confirmation without a Codex details read", async () => {
  const h = lifecycleDetails("", true);
  const requests = [];
  h.context.client.revive = createSessionClient(h.target.slug, createRequest(async (path, options) => {
    requests.push({path, method: options.method, body: JSON.parse(options.body)});
    return Response.json(h.accepted, {status: 202});
  })).revive;
  h.open.listeners.click();
  await tick();
  assert(h.dialog.open);
  assert.equal(h.dialog.summary.textContent.trim(), "example: archived (archived).");
  await h.form.listeners.submit({preventDefault(){}, submitter:h.submit});
  assert.deepEqual(requests, [{
    path: "/api/sessions/example/revive", method: "POST",
    body: {allowAbandoned: false, targetId: h.target.targetId},
  }]);
  assert.deepEqual(h.navigations, []);
  h.context.client.operation = async () => ({...h.accepted, state: "complete"});
  await [...h.timers.values()].find(timer => timer.delay === 1200).fn();
  assert.deepEqual(h.navigations, ["reload"]);
  assert.equal(h.reads.length, 0);
});

for(const name of ["details","team","activity","pending","queue"]) {
  test(`${name} starts a resumed read before old success/error/finally settles`,async()=>{
    for(const fails of [false,true]) {
      const h=lane(name), old=h.api.refresh(); await tick(); h.retire(); const fresh=h.api.refresh(true); await tick();
      assert.equal(h.reads.length,2,name); assert(h.reads[0].signal.aborted);
      if(fails) h.reads[0].reject(Error("old failure")); else h.reads[0].resolve(name==="pending"||name==="queue"?[]:{});
      await old; assert.equal(h.applied.length,0,name);
      void h.api.refresh(); await tick(); assert.equal(h.reads.length,2,"old finally cannot clear the successor");
      h.reads[1].resolve(name==="pending"||name==="queue"?[]:{}); await fresh;
      h.context.pageReads.pause();
    }
  });
}

test("activity deadline retires an ignored abort and a current success recovers", async (t) => {
  t.mock.timers.enable({apis:["setTimeout"]});
  const h=lane("activity"), begin=h.context.pageReads.begin;
  h.context.pageReads.begin=()=>begin(5);
  const old=h.api.refresh(); t.mock.timers.tick(5); await old;
  assert(h.reads[0].signal.aborted);
  assert.equal(h.context.activityReadFailed,true);
  const fresh=h.api.refresh(true); await tick();
  assert.equal(h.reads.length,2);
  h.reads[0].resolve({obsolete:true}); await tick();
  assert.equal(h.context.activitySnapshot,null);
  h.reads[1].resolve({threadId:"thread-1",current:true}); await fresh;
  assert.equal(h.context.activityReadFailed,false);
  assert.equal(h.context.activitySnapshot.current,true);
  t.mock.timers.tick(5);
  assert.equal(h.reads[1].signal.aborted,false,"successful read must clear its deadline");
  h.context.pageReads.pause();
});

test("Pi activity ignores success and error from an old conversation scope", async () => {
  for (const failed of [false,true]) {
    const h=lane("activity");h.context.piBackend=true;h.context.piPageScope.current=()=>true;
    const old=h.api.refresh();h.context.piPageScope.epoch++;
    if(failed)h.reads[0].reject(Error("old scope"));else h.reads[0].resolve({obsolete:true});
    await old;
    assert.equal(h.context.activitySnapshot,null);assert.equal(h.context.activityReadFailed,false);
    const fresh=h.api.refresh(true);assert.equal(h.reads.length,2);
    h.reads[1].resolve({threadId:"thread-1",current:true});await fresh;
    assert.equal(h.context.activitySnapshot.current,true);h.context.pageReads.pause();
  }
});

test("typed pending hints respect successful freshness and force one invalidation rerun",async()=>{
  const h=lane("pending",true); const first=h.api.refresh();h.reads[0].resolve([]);await first;
  for(let i=0;i<300;i++) {h.setTime(100000+i*40);await h.api.refresh();}
  assert.equal(h.reads.length,1);
  h.setTime(115001);const due=h.api.refresh();assert.equal(h.reads.length,2);
  for(let i=0;i<20;i++) void h.api.refresh(true);
  h.reads[1].resolve([]);await due;await tick();assert.equal(h.reads.length,3);
  h.reads[2].resolve([]);await tick();assert.equal(h.reads.length,3);
  h.context.pageReads.pause();
  const legacy=lane("pending",false);let read=legacy.api.refresh();legacy.reads[0].resolve([]);await read;
  read=legacy.api.refresh();assert.equal(legacy.reads.length,2);legacy.reads[1].resolve([]);await read;legacy.context.pageReads.pause();
});

test("typed pending failure after recent success retries on backoff",async(t)=>{
  const h=lane("pending",true), questions=[{id:"retained-question"}];
  t.after(()=>h.context.pageReads.pause());
  let reading=h.api.refresh();h.reads[0].resolve(questions);await reading;
  let time=100100;h.setTime(time);
  reading=h.api.refresh(true);h.reads[1].reject(Object.assign(Error("pending 503"),{status:503}));await reading;
  assert.equal(h.applied.filter(Array.isArray).at(-1),questions,"failure must retain displayed questions");
  assert.equal(h.failures.at(-1).status,503);
  for(let i=0;i<100;i++){h.setTime(time+i);await h.api.refresh();}
  assert.equal(h.reads.length,2,"ordinary hints must respect retry backoff");
  const fireRetry=async(delay)=>{
    const entry=[...h.timers].find(([_id,timer])=>timer.delay===delay);
    assert(entry,`expected retry delay ${delay}`);
    h.timers.delete(entry[0]);h.setTime(time+=delay);entry[1].fn();await tick();
  };
  await fireRetry(2000);
  assert.equal(h.reads.length,3,"the 2s retry must dispatch inside the previous success window");
  void h.api.refresh();void h.api.refresh();
  assert.equal(h.reads.length,3,"retry transport must remain single flight");
  h.reads[2].reject(Error("pending 503 again"));await tick();
  let count=3;
  for(const [index,delay] of [4000,8000,16000,30000,30000].entries()){
    for(let hint=0;hint<20;hint++)void h.api.refresh();
    assert.equal(h.reads.length,count,"hints must not bypass a scheduled retry");
    await fireRetry(delay);assert.equal(h.reads.length,++count);
    assert.equal(h.applied.filter(Array.isArray).at(-1),questions);
    if(index===4)h.reads.at(-1).resolve(questions);else h.reads.at(-1).reject(Error("pending still unavailable"));
    await tick();
  }
  assert.equal(h.applied.filter(value=>value==="success").length,2,"only confirmed reads establish success");
  for(let i=0;i<300;i++){h.setTime(time+i*40);await h.api.refresh();}
  assert.equal(h.reads.length,count,"recovery must restore the successful 15s freshness floor");
  reading=h.api.refresh(true);assert.equal(h.reads.length,++count,"typed invalidation still forces freshness");
  for(let i=0;i<20;i++)void h.api.refresh(true);
  h.reads.at(-1).resolve(questions);await reading;await tick();
  assert.equal(h.reads.length,++count,"forced invalidations must coalesce to one rerun");
  h.reads.at(-1).resolve(questions);await tick();
  reading=h.api.refresh(true);h.reads.at(-1).reject(Error("new failure"));await reading;
  assert([...h.timers.values()].some(timer=>timer.delay===2000),"successful recovery must reset backoff to 2s");
});

test("retired pending failure preserves successor success freshness",async(t)=>{
  const h=lane("pending",true), questions=[{id:"current-question"}];
  t.after(()=>h.context.pageReads.pause());
  const old=h.api.refresh();h.retire();h.setTime(100100);
  const fresh=h.api.refresh(true);h.reads[1].resolve(questions);await fresh;
  const effects=[...h.applied],timers=[...h.timers];
  h.reads[0].reject(Object.assign(Error("retired access failure"),{status:403}));await old;
  assert.deepEqual(h.applied,effects,"retired failure must not render a warning");
  assert.equal(h.failures.length,0);assert.deepEqual([...h.timers],timers,"retired failure must not change timers");
  for(let i=0;i<300;i++){h.setTime(100100+i*40);await h.api.refresh();}
  assert.equal(h.reads.length,2,"retired failure must not erase successor freshness");
  const forced=h.api.refresh(true);void h.api.refresh();
  assert.equal(h.reads.length,3,"current successor remains single flight");
  h.reads[2].resolve(questions);await forced;
});

test("current pending access failure keeps its status and last questions",async(t)=>{
  const h=lane("pending",true), questions=[{id:"authorized-last-value"}];
  t.after(()=>h.context.pageReads.pause());
  let reading=h.api.refresh();h.reads[0].resolve(questions);await reading;
  const denied=Object.assign(Error("Access denied"),{status:403});
  reading=h.api.refresh(true);h.reads[1].reject(denied);await reading;
  assert.equal(h.failures.at(-1),denied);assert.equal(h.failures.at(-1).status,403);
  assert.equal(h.applied.filter(Array.isArray).at(-1),questions);
});

test("team HTTP200 preserves genuine stale observation until fresh evidence",async()=>{
  const h=lane("team"), now=Date.now();
  let read=h.api.refresh();h.reads[0].resolve({members:[{address:"implementer0",state:"ready",snapshot:{currentState:"working",stale:true,observedAtMs:now-20000}}]});await read;
  assert(teamWorkPresentation(h.api.payload().members,"lead",now).stale);
  read=h.api.refresh();h.reads[1].resolve({members:[{address:"implementer0",state:"ready",snapshot:{currentState:"working",stale:false,observedAtMs:now}}]});await read;
  assert.equal(teamWorkPresentation(h.api.payload().members,"lead",now).stale,false);
  h.context.pageReads.pause();
});

function historyLane({gap = true, citationsPending = false} = {}) {
  const reads = [], applied = [], effects = [], timers = new Map(), handlers = new Map();
  let timerID = 0;
  const elements = new Map(["history-controls", "repair-history", "history-status"].map(id => [id, {
    hidden: true, disabled: false, textContent: "", addEventListener: (event, fn) => handlers.set(id + ":" + event, fn),
  }]));
  const retained = {rows: [{node: {}}], olderCursor: "older-1", repairCursor: "repair-1", repairVersion: 1,
    hasOlder: true, gap, citationsPending};
  const draft = {message: "Unsent draft", attachments: ["upload-1"]};
  const context = {AbortController, DOMException, monitorView: null, document: {hidden: false, getElementById: id => elements.get(id)},
    setTimeout: (fn, delay) => {timers.set(++timerID, {fn, delay}); return timerID;}, clearTimeout: id => timers.delete(id),
    refreshPolicy: {transcriptDeadlineMs: 35000, historyPageMs: 40, retryInitialMs: 2000, retryMaxMs: 30000},
    transcriptHistory: retained, pagingUnavailable: false, currentThreadId: "thread-1", draft, codexBackend: true,
    clearCodexChatModes: () => effects.push("clear-chat-modes"),
    resetHistoryNavigation: () => effects.push("controls"),
    renderThread: (page, isCurrent, kind) => {assert(isCurrent()); applied.push({page, kind}); retained.gap = false; retained.citationsPending = false;},
    client: {threadPage(options) {const read = deferred(); reads.push({...read, ...options}); return read.promise;}},
    conversationAssets: {
      readTranscriptPage: (client, options) => client.threadPage(options),
      createRefreshNotice: ({render}) => {
        let state = {loading: false, warning: false};
        const publish = kind => {effects.push(kind); render(state);};
        return {
          begin() {state = {...state, loading: true}; publish("begin");},
          success() {state = {loading: false, warning: false}; publish("success");},
          failure(error) {state = {loading: false, warning: true, error}; publish("failure");},
          cancel() {state = {...state, loading: false}; publish("cancel");},
        };
      },
    },
    scheduleRefresh: () => effects.push("refresh"),
    filesReads: {pause() {}, resume() {}}, filesLoaded: true,
    pauseFiles() {}, resumeFiles() {},
    pageLeaving: false, detailsTimer: null, teamStatsReceivedAt: 0, repositoryReview: null,
    setCodexMemberReady() {}, codexReadingPosition: null, pauseCodexGoal() {},
    messageDispatcher: null,
    pauseTiming() {}, resumeTiming() {}, pauseCodexRecovery() {}, refreshSessionDetails() {}, refreshTeamStats() {},
    pendingRetryTimer: null, pendingDueTimer: null, queueRetryTimer: null, pendingRerun: false, queueRerun: false,
    pendingNotice: {cancel() {}}, queueNotice: {cancel() {}}, detailsNotice: {cancel() {}},
    refreshPending() {}, refreshQueue() {},
  };
  const slice = (start, end) => {
    const first = source.indexOf(start), last = source.indexOf(end, first);
    assert(first > 0 && last > first, start);
    return source.slice(first, last);
  };
  const api = vm.runInNewContext(
    slice("  const createReadScope =", "  const createTimingClock =") +
    "\nconst pageReads = createReadScope(); let historyRead = null, historyRetryTimer = null, historyError = '', historyFailure = null;\n" +
    "let startOlderHistoryRead, resumeHistory, pauseConversationReads, resumeConversationReads;\n" +
    slice("  const historyControls =", "  const observePageReceipts =") +
    slice("  const runHistoryRead =", "  const showPromptStatus =") +
    slice("  pauseConversationReads =", "  function scheduleRefresh(") +
    slice("  const suspendPageReads =", "  // Firefox can reject") +
    `\n({read: runHistoryRead, suspend: suspendPageReads, resume: resumePageReads, schedule: scheduleHistoryRepair,
      state: () => ({read: historyRead, timer: historyRetryTimer, error: historyError, failure: historyFailure,
        notice: historyNoticeState, retryDelay: historyRetryDelay})})`, context);
  return {api, reads, applied, effects, timers, retained, draft, elements, handlers,
    fire(id) {const timer = timers.get(id); assert(timer, "expected owned timer"); timers.delete(id); timer.fn();}};
}

test("history retires loading and starts one resumed repair before old success or failure settles", async () => {
  for (const kind of ["older", "repair"]) for (const fails of [false, true]) {
    const h = historyLane(), row = h.retained.rows[0], draft = h.draft.attachments;
    const old = h.api.read(kind); await tick();
    h.api.suspend();
    assert(h.reads[0].signal.aborted);
    assert.equal(h.api.state().read, null);
    assert.equal(h.api.state().notice.loading, false);
    assert.equal(h.api.state().timer, null);
    h.api.resume(); h.api.resume();
    const repairTimer = h.api.state().timer;
    assert.equal(h.timers.get(repairTimer).delay, 40);
    h.fire(repairTimer); await tick();
    assert.equal(h.reads.length, 2);
    assert.equal(h.reads[1].cursor, "repair-1");
    assert.equal(h.reads[1].expectedThreadId, "thread-1");
    const successor = h.api.state().read, effects = h.effects.slice(), timers = [...h.timers];
    assert(successor);
    assert.equal(h.elements.get("repair-history").disabled, true);
    h.api.schedule(); await h.api.read("older");
    assert.deepEqual([...h.timers], timers, "in-flight repair creates no 100ms busy loop");
    if (fails) h.reads[0].reject(Error("retired failure")); else h.reads[0].resolve({entries: ["retired"]});
    await old;
    assert.equal(h.api.state().read, successor, "old finally cannot clear the successor");
    assert.equal(h.api.state().notice.loading, true);
    assert.equal(h.elements.get("repair-history").disabled, true);
    assert.deepEqual(h.effects, effects, "old settlement cannot render, cancel notices or schedule work");
    assert.deepEqual([...h.timers], timers);
    assert.equal(h.applied.length, 0);
    assert.equal(h.retained.rows[0], row);
    assert.equal(h.retained.olderCursor, "older-1");
    assert.equal(h.draft.message, "Unsent draft"); assert.equal(h.draft.attachments, draft);
    h.reads[1].resolve({entries: ["current"]}); await tick();
    assert.equal(h.applied.length, 1);
    assert.equal(h.applied[0].kind, "repair");
    assert.equal(h.api.state().read, null);
    assert.equal(h.api.state().notice.loading, false);
    assert.equal(h.api.state().timer, null);
    h.api.suspend();
  }
});

test("canceled manual history stays retryable and retains a prior failure without replay", async () => {
  const h = historyLane({gap: false});
  const first = h.api.read("older"); h.reads[0].reject(Error("current failure")); await first;
  const failure = h.api.state().failure, error = h.api.state().error;
  assert.equal(failure.kind, "older"); assert(error);
  const retry = h.api.read("older"); await tick(); h.api.suspend(); h.api.resume();
  assert.equal(h.api.state().failure, failure); assert.equal(h.api.state().error, error);
  assert.equal(h.elements.get("repair-history").disabled, false);
  assert.equal(h.api.state().timer, null, "manual older reads are not automatically replayed");
  h.handlers.get("repair-history:click")(); await tick();
  assert.equal(h.reads.length, 3); assert.equal(h.reads[2].cursor, "older-1");
  const effects = h.effects.slice(); h.reads[1].reject(Error("late retry failure")); await retry;
  assert.deepEqual(h.effects, effects);
  h.reads[2].resolve({entries: []}); await tick();
  assert.equal(h.api.state().failure, null); assert.equal(h.api.state().error, "");
  h.api.suspend();
});

test("history resume repairs pending citations and retires backoff without losing current errors", async () => {
  const h = historyLane({gap: false, citationsPending: true});
  const first = h.api.read("repair"); h.reads[0].reject(Error("current failure")); await first;
  const failure = h.api.state().failure, timer = h.api.state().timer;
  assert.equal(h.timers.get(timer).delay, 2000);
  h.api.suspend(); assert(!h.timers.has(timer)); assert.equal(h.api.state().timer, null);
  h.api.resume(); h.api.resume(); const resumed = h.api.state().timer;
  assert(resumed); h.fire(resumed); await tick();
  assert.equal(h.reads.length, 2); assert.equal(h.api.state().failure, failure);
  h.reads[1].resolve({entries: []}); await tick();
  assert.equal(h.api.state().failure, null); assert.equal(h.api.state().timer, null);
  h.api.suspend();
});

test("history current deadline and access failures remain visible", async () => {
  for (const status of [401, 403, "deadline"]) {
    const h = historyLane(), reading = h.api.read("repair");
    let expected;
    if (status === "deadline") {
      const deadline = [...h.timers].find(([, timer]) => timer.delay === 35000)[0];
      h.fire(deadline); expected = h.reads[0].signal.reason;
      h.reads[0].resolve({entries: ["past deadline"]});
    } else {
      expected = Object.assign(Error("Access denied"), {status}); h.reads[0].reject(expected);
    }
    await reading;
    assert.equal(h.applied.length, 0);
    assert.equal(h.api.state().notice.warning, true);
    assert.equal(h.api.state().notice.error, expected);
    assert.equal(h.elements.get("repair-history").disabled, false);
    assert.equal(h.api.state().failure.kind, "repair");
    if (status === "deadline") {assert.equal(expected.name, "TimeoutError"); assert(h.api.state().timer);}
    else assert.equal(h.api.state().timer, null, "access errors do not auto retry");
    assert.equal(h.effects.includes("clear-chat-modes"), status !== "deadline");
    h.api.suspend();
  }
});

test("activity display reconciles independent feeds without readiness authority", () => {
const {projectActivityDisplay}=require("./static/app.js");
// Independent feed order cannot select a winner or change execution readiness.
const displayActivity = {threadId:"display-thread",currentTurnId:"turn-one",currentState:"working",latestTurnStatus:"inProgress"};
const displayTranscript = {threadId:"display-thread",latestTurnId:"turn-one",status:"active"};
const displayInput = {threadId:"display-thread",transcript:displayTranscript,activity:displayActivity,current:true,timing:{stale:false,elapsed:0},requestMs:12};
assert.equal(projectActivityDisplay(displayInput).available,true);
const completedDisplay = {...displayActivity,currentState:"idle",latestTurnStatus:"completed",completedAtMs:80,observedAtMs:100};
const conflict = projectActivityDisplay({...displayInput,activity:completedDisplay});
assert.equal(conflict.available,false); assert.deepEqual(conflict.completion,["display-thread","turn-one",80]);
assert.equal(projectActivityDisplay({...displayInput,transcript:{...displayTranscript,status:"idle"}}).available,false);
assert.equal(projectActivityDisplay({...displayInput,transcript:{...displayTranscript,status:"idle"},activity:completedDisplay}).available,true);
for (const change of [{activityFailed:true},{transcriptFailed:true},{current:false},{requestMs:16000},{timing:{stale:true,elapsed:0}},{timing:{stale:false,elapsed:14999}},
 {activity:{...displayActivity,threadId:"foreign"}},{activity:{...displayActivity,currentTurnId:"other-turn"}},{activity:{...displayActivity,stale:true}},
 {activity:{...displayActivity,latestTurnStatus:"completed"}},{activity:{...completedDisplay,latestTurnStatus:"inProgress"}}]) {
 assert.equal(projectActivityDisplay({...displayInput,...change}).available,false,JSON.stringify(change));
}
for (const [transcript,activity] of [[{...displayTranscript,latestTurnId:""},{...displayActivity,currentTurnId:""}],
 [{...displayTranscript,status:"idle",latestTurnId:""},{...completedDisplay,currentTurnId:"",latestTurnStatus:""}],
 [{...displayTranscript},{...displayActivity,currentState:"waiting"}], [{...displayTranscript},{...displayActivity,currentState:"unclassified"}]]) {
 assert.equal(projectActivityDisplay({...displayInput,transcript,activity}).available,true);
}
for (const activity of [{...completedDisplay,currentTurnId:""},{...completedDisplay,currentTurnId:"other"}, {...completedDisplay,completedAtMs:101}, {...completedDisplay,completedAtMs:0}]) {
 assert.equal(projectActivityDisplay({...displayInput,activity}).completion,null);
}

});

test("foreign activity cannot replace the selected thread's historical totals", async () => {
 const h=lane("activity");const original={threadId:"thread-1",workingMs:123};h.context.activitySnapshot=original;
 const reading=h.api.refresh(true);h.reads[0].resolve({threadId:"foreign",workingMs:999});await reading;
 assert.equal(h.context.activitySnapshot,original);assert.equal(h.context.activityReadFailed,true);h.context.pageReads.pause();
});

// Mount the actual work-line renderer, clock and activity lane together. The
// deferred transport ignores abort so retirement and late settlements stay real.
function activityPage({pi=false}={}) {
 const helpers=require("./static/app.js"), reads=[], transcriptReads=[], timers=new Map(), elements=new Map();let time=100000,timerID=0,syncOptions;
 const element=()=>({textContent:"",title:"",hidden:false,attributes:{},classes:new Map(),
  setAttribute(k,v){this.attributes[k]=v;},getAttribute(k){return this.attributes[k] ?? null;},
  classList:{contains(k){return this.owner.classes.get(k) === true;},toggle(k,v){this.owner.classes.set(k,v);}}});
 for(const id of ["codex-work","codex-work-label","codex-work-counts","codex-work-elapsed","codex-duration","session-tab-codex","codex-waiting-indicator"]){
  const e=element();e.classList.owner=e;elements.set(id,e);
 }
 const context={...helpers,Date:class extends Date{static now(){return time;}},
  createTimingClock:()=>helpers.createTimingClock(()=>time),pageReads:helpers.createReadScope(),
  document:{hidden:false,getElementById:id=>elements.get(id),querySelectorAll:()=>[]},
  setTimeout:(fn,delay)=>{timers.set(++timerID,{fn,delay});return timerID;},clearTimeout:id=>timers.delete(id),
  setInterval:()=>0,addEventListener(){},body:{dataset:{sessionBackend:pi?"pi":"codex"}},
  conversationID:"conversation-a",selectedMember:"lead",currentThreadId:"thread-1",
  piPageScope:{scope:"scope-a",epoch:0,current:()=>true,eventsPath:path=>path},codexBackend:!pi,piBackend:pi,
  interactive:true,executionHeld:false,recoveryState:"",currentPrompts:[],answeredOffers:new Set(),
  teamStatsPayload:null,teamStatsFailed:false,teamStatsReceivedAt:0,
  latestThreadPayload:{threadId:"thread-1",latestTurnId:"turn-1",status:"active"},
  sync:{scheduleRefresh(){},destroy(){}},refreshPolicy:{activityIdleMs:30000,activityActiveMs:5000,activityIdleFreshMs:35000,activityActiveFreshMs:15000},
  client:{activity:options=>{const read=deferred();reads.push({...read,signal:options.signal});return read.promise;},
   thread:options=>{const read=deferred();transcriptReads.push({...read,signal:options.signal});return read.promise;},eventsPath:()=>"/events"},
  conversationAssets:{createConversationSync:options=>{syncOptions=options;return context.sync;},renderConnectionStatus(){}},
  pagingHelpersAvailable:false,settingsWriteGeneration:0,piDispatchRevision:0,lastSyncStatus:"",dispatchReadReady:false,
  codexReadingPosition: null, codexGoalReady: false, observeCodexGoal: () => null, pauseCodexGoal() {},
  threadActive:true,messageDispatchInFlight:false,piWorkflows:null,goalView:null,goalPolicyView:null,messageDispatcher:null,checkCodexRecovery(){},resetCodexRecovery(){},
  refreshPending(){},refreshQueue(){},scheduleHistoryRepair(){},updateMessageActions(){},reconcilePiPendingMessages(){}};
 const badgeStart=source.indexOf("  const threadStatusBadge ="),badgeEnd=source.indexOf(";",badgeStart)+1;
 const activitySource = appSection("  const renderConversationWork =", "  const loadMessageReceipts =");
 const api=vm.runInNewContext(source.slice(badgeStart,badgeEnd)+conversationWorkSource()+activitySource+`\n({refresh:refreshActivity,update:updateCodexWork,
  badge:threadStatusBadge,
  hide(){pageReads.pause();pauseTiming();},resume(){pageReads.resume();resumeTiming();},
  transcript(payload,completed=true){latestThreadPayload=payload;threadStatusBadge.transcript(payload.threadId,payload.status);transcriptDisplayBinding=activityDisplayBinding();if(completed)transcriptReadFailed=false;updateCodexWork(completed);},
  state:()=>({read:activityRead,display:currentActivityDisplay()})})`,context);
 context.threadStatusBadge=api.badge;
 api.transcript(context.latestThreadPayload);
 const snapshot=(extra={})=>({threadId:"thread-1",currentTurnId:"turn-1",currentState:"working",latestTurnStatus:"inProgress",
  observedAtMs:time,stateSinceMs:90000,startedAtMs:90000,workingMs:3000,waitingMs:1000,idleMs:2000,messages:4,toolCalls:2,...extra});
 context.renderThread=(payload,isCurrent)=>{if(isCurrent())api.transcript(payload,false);};
 return {api,context,reads,transcriptReads,elements,snapshot,timers,setTime:value=>{time=value;},
  mountSync(){const start=source.indexOf("  sync = conversationAssets.createConversationSync({",source.indexOf("  const restartConversationSync ="));const end=source.indexOf("\n  void refreshPending();",start);assert(start>0&&end>start);vm.runInNewContext(source.slice(start,end),context);return syncOptions;},
  visible:()=>Object.fromEntries(["codex-work-label","codex-work-counts","codex-work-elapsed","codex-duration"].map(id=>[id,elements.get(id).textContent]))};
}

test("new transcript transitions refresh activity and retain one follow-up behind an older read",async(t)=>{
 for(const pi of [false,true]){
  const h=activityPage({pi});t.after(()=>h.context.pageReads.pause());const options=h.mountSync();
  const transcript=async payload=>{
   const index=h.transcriptReads.length,reading=options.read(new AbortController().signal);
   h.transcriptReads[index].resolve(payload);options.apply(await reading,{isCurrent:()=>true});
  };
  const idle={threadId:"thread-1",latestTurnId:"turn-1",status:"idle"};
  h.api.transcript(idle);
  let reading=h.api.refresh(true);h.reads[0].resolve(h.snapshot({currentState:"idle",latestTurnStatus:"completed"}));await reading;
  reading=h.api.refresh(true); // This request began before the new turn.
  const active={...idle,latestTurnId:"turn-2",status:"active"};
  await transcript(active);await transcript({...active,entries:[{kind:"toolCall",itemId:"item-1"}]});
  assert.equal(h.reads.length,2,"transition and item delta join the old read");
  h.reads[1].resolve(h.snapshot({currentState:"idle",latestTurnStatus:"completed"}));await reading;
  assert.equal(h.reads.length,3,"old response leaves one latest-transition follow-up");
  const following=h.api.state().read.promise;
  h.reads[2].resolve(h.snapshot({currentTurnId:"turn-2"}));await following;
  assert.equal(h.api.state().display.available,true);assert.equal(h.visible()["codex-work-label"],"Working");
  await transcript({...active,entries:[{kind:"toolCall",itemId:"item-2"}]});
  assert.equal(h.reads.length,3,"unchanged transition key does not force per-item reads");
  await transcript({...active,latestTurnId:"turn-3"});
  assert.equal(h.reads.length,4,"a successor active turn refreshes immediately");
  const next=h.api.state().read.promise;h.reads[3].resolve(h.snapshot({currentTurnId:"turn-3"}));await next;
 }
});

test("a still-idle response to an active transcript uses active cadence without a retry loop",async(t)=>{
 const h=activityPage();t.after(()=>h.context.pageReads.pause());const options=h.mountSync();
 const transcript=options.read(new AbortController().signal);
 h.transcriptReads[0].resolve({...h.context.latestThreadPayload,latestTurnId:"turn-2"});
 options.apply(await transcript,{isCurrent:()=>true});
 assert.equal(h.reads.length,1,"accepted transcript starts its activity read");
 const reading=h.api.state().read.promise;
 h.reads[0].resolve(h.snapshot({currentState:"idle",latestTurnStatus:"completed"}));await reading;
 assert.equal(h.reads.length,1,"old idle result does not trigger an immediate loop");
 assert.equal(h.api.state().display.available,false);assert.equal(h.visible()["codex-work-elapsed"],"Timing update unavailable");
 assert.equal([...h.timers.values()].at(-1).delay,h.context.refreshPolicy.activityActiveMs);
});

test("initial opening and reload keep a floor-waiting read loading then show coherent idle",async(t)=>{
 for(const pi of [false,true])for(const activityFirst of [false,true]){
  const h=activityPage({pi});t.after(()=>h.context.pageReads.pause());const options=h.mountSync();
  const idle={threadId:"thread-1",latestTurnId:"turn-1",status:"idle"};
  const snapshot=()=>h.snapshot({currentState:"idle",latestTurnStatus:"completed",completedAtMs:99000,
   scope:"sinceFork",coverageComplete:false,coverageReason:"fixture partial coverage",workingMs:3000});
  let first=activityFirst?h.api.refresh(true):null;
  const transcript=options.read(new AbortController().signal);
  h.transcriptReads[0].resolve(idle);options.apply(await transcript,{isCurrent:()=>true});
  options.onStateChange({status:"connected"});
  first=first||h.api.refresh(true);
  assert.equal(h.reads.length,1,"initial transcript, connected and activity reads share the lane");
  h.setTime(100999);h.api.update();
  assert.equal(h.visible()["codex-work-label"],"Loading activity…");
  assert.equal(h.visible()["codex-work-elapsed"],"Loading timing…");
  assert.equal(h.visible()["codex-duration"],"Loading timing…");
  assert.equal(h.elements.get("codex-work-elapsed").attributes["aria-label"],"Loading timing…");
  assert.equal(h.elements.get("codex-work").attributes["aria-busy"],"true");
  assert.doesNotMatch(h.visible()["codex-duration"],/Update unavailable/);
  h.setTime(101000);h.reads[0].resolve(snapshot());await first;
  if(activityFirst){
   assert.equal(h.reads.length,2,"older initial read leaves one transition follow-up");
   const following=h.api.state().read.promise,before=h.visible();
   h.setTime(101500);h.api.update();assert.deepEqual(h.visible(),before);
   assert.equal(h.elements.get("codex-work-label").title,"Refreshing activity…");
   h.reads[1].resolve(snapshot());await following;
  }else assert.equal(h.reads.length,1,"a read begun after transcript application has no transition debt");
  assert.equal(h.visible()["codex-work-label"],"Idle");
  assert.equal(h.api.state().display.available,true);
  assert.match(h.visible()["codex-duration"],/^Since fork · Working 3s/);
  assert.match(h.visible()["codex-duration"],/Partial timing/);
  assert.doesNotMatch(h.visible()["codex-duration"],/Update unavailable/);
  assert.equal([...h.timers.values()].at(-1).delay,30000);
  assert.equal(h.context.dispatchReadReady,true,"display recovery does not change successful transcript admission");
 }
});

test("initial stale or wrong-turn idle and genuine failures retry in five seconds without hiding warnings",async(t)=>{
 for(const pi of [false,true])for(const kind of ["stale","wrong-turn","failure"]){
  const h=activityPage({pi});t.after(()=>h.context.pageReads.pause());const options=h.mountSync();
  const first=h.api.refresh(true),transcript=options.read(new AbortController().signal);
  h.transcriptReads[0].resolve({threadId:"thread-1",latestTurnId:"turn-1",status:"idle"});
  options.apply(await transcript,{isCurrent:()=>true});options.onStateChange({status:"connected"});
  const idle={currentState:"idle",latestTurnStatus:"completed",completedAtMs:99000};
  const old=()=>h.snapshot({...idle,...(kind==="stale"?{stale:true}:{currentTurnId:"turn-old"})});
  h.setTime(100100);
  if(kind==="failure")h.reads[0].reject(Error("fixture 503"));else h.reads[0].resolve(old());
  await first;
  if(kind!=="failure"){
   assert.equal(h.reads.length,2,"initial transition gets its single follow-up");
   const following=h.api.state().read.promise;h.reads[1].resolve(old());await following;
  }
  assert.equal(h.visible()["codex-work-label"],"Activity unavailable");
  if(kind!=="failure"){
   assert.equal(h.visible()["codex-work-elapsed"],"Timing update unavailable");
   assert.match(h.visible()["codex-duration"],/Update unavailable/);
  }
  assert.equal([...h.timers.values()].at(-1).delay,5000,"unusable HTTP200 idle cannot select 30s");
  const count=h.reads.length,recoveryAt=kind==="failure"?105000:105100;
  h.setTime(recoveryAt-1);await h.api.refresh();
  assert.equal(h.reads.length,count,"local throttle uses the same five-second predicate");
  const [id,timer]=[...h.timers.entries()].at(-1);assert.equal(timer.delay,1);
  h.setTime(recoveryAt);h.timers.delete(id);timer.fn();
  assert.equal(h.reads.length,count+1,"recovery is requested after five seconds, not thirty");
  const recovering=h.api.state().read.promise;h.api.update();
  assert.equal(h.visible()["codex-work-label"],"Activity unavailable","pending retry cannot conceal failed evidence");
  h.reads[count].resolve(h.snapshot(idle));await recovering;
  assert.equal(h.visible()["codex-work-label"],"Idle");
  assert.doesNotMatch(h.visible()["codex-duration"],/Update unavailable/);
  assert.equal([...h.timers.values()].at(-1).delay,30000);
 }
});

test("coherent idle uses thirty seconds for both scheduling and local throttling",async(t)=>{
 for(const pi of [false,true]){
  const h=activityPage({pi});t.after(()=>h.context.pageReads.pause());
  h.api.transcript({threadId:"thread-1",latestTurnId:"turn-1",status:"idle"});
  let reading=h.api.refresh(true);h.reads[0].resolve(h.snapshot({currentState:"idle",latestTurnStatus:"completed"}));await reading;
  assert.equal([...h.timers.values()].at(-1).delay,30000);
  h.setTime(129999);await h.api.refresh();assert.equal(h.reads.length,1);
  const [id,timer]=[...h.timers.entries()].at(-1);assert.equal(timer.delay,1);
  h.setTime(130000);h.timers.delete(id);timer.fn();reading=h.api.state().read.promise;
  assert.equal(h.reads.length,2);
  h.reads[1].resolve(h.snapshot({currentState:"idle",latestTurnStatus:"completed"}));await reading;
  assert.equal(h.visible()["codex-work-label"],"Idle");
 }
});

test("failed native thread displays matching idle timing without clearing its error or hold",async(t)=>{
 const h=activityPage();t.after(()=>h.context.pageReads.pause());
 h.context.executionHeld=true;h.context.recoveryState="idle";h.context.dispatchReadReady=false;
 const transcript={threadId:"thread-1",latestTurnId:"turn-1",status:"systemError"};
 h.api.transcript(transcript);
 const idle=h.snapshot({currentState:"idle",latestTurnStatus:"failed",completedAtMs:99000});
 let reading=h.api.refresh(true);h.reads[0].resolve(idle);await reading;
 assert.equal(h.visible()["codex-work-label"],"Turn failed");
 assert.match(h.visible()["codex-work-elapsed"],/ idle$/);
 assert.doesNotMatch(h.visible()["codex-duration"],/Update unavailable/);
 assert.equal(h.context.latestThreadPayload.status,"systemError");
 assert.equal(h.context.executionHeld,true);assert.equal(h.context.dispatchReadReady,false);
 assert.equal([...h.timers.values()].at(-1).delay,30000);
 h.api.transcript({...transcript,status:"active",latestTurnId:"turn-2"});
 assert.equal(h.visible()["codex-work-label"],"Activity unavailable","previous failure cannot describe a new turn");
 reading=h.api.refresh(true);h.reads[1].resolve(h.snapshot({currentTurnId:"turn-2"}));await reading;
 assert.equal(h.visible()["codex-work-label"],"Working");
});

test("system error timing requires fresh matching failed-turn completion",()=>{
 const {projectActivityDisplay}=require("./static/app.js");
 const transcript={threadId:"thread-1",latestTurnId:"turn-1",status:"systemError"};
 const activity={threadId:"thread-1",currentTurnId:"turn-1",currentState:"idle",
  latestTurnStatus:"failed",completedAtMs:90,observedAtMs:100};
 const input={threadId:"thread-1",transcript,activity,requestMs:10,timing:{stale:false,elapsed:0}};
 assert.equal(projectActivityDisplay(input).available,true);
 for(const change of [{currentTurnId:""},{currentTurnId:"other"},{threadId:"other"},
  {latestTurnStatus:""},{latestTurnStatus:"completed"},{latestTurnStatus:"interrupted"},
  {currentState:"working",latestTurnStatus:"inProgress"},{stale:true},
  {completedAtMs:undefined},{completedAtMs:0},{completedAtMs:101},{observedAtMs:undefined}]){
  assert.equal(projectActivityDisplay({...input,activity:{...activity,...change}}).available,false,JSON.stringify(change));
 }
 for(const change of [{transcript:{...transcript,latestTurnId:""}},{activityFailed:true},
  {transcriptFailed:true},{current:false},{timing:{stale:true,elapsed:0}},{requestMs:16000}]){
  assert.equal(projectActivityDisplay({...input,...change}).available,false,JSON.stringify(change));
 }
});

test("unloaded idle recovery displays fresh timing without resuming execution",async(t)=>{
 for(const terminal of ["completed","failed","interrupted"]){
  const h=activityPage();t.after(()=>h.context.pageReads.pause());
  h.context.executionHeld=true;h.context.recoveryState="idle";h.context.dispatchReadReady=false;
  const transcript={threadId:"thread-1",latestTurnId:"turn-1",status:"notLoaded"};
  h.api.transcript(transcript);
  const idle=h.snapshot({currentState:"idle",latestTurnStatus:terminal,completedAtMs:99000});
  let reading=h.api.refresh(true);h.reads[0].resolve(idle);await reading;
  assert.equal(h.visible()["codex-work-label"],"Activity unavailable","unloaded alone does not prove idle");
  const proof=h.context.threadStatusBadge.capture();
  h.context.threadStatusBadge.recovery(proof,{state:"idle",executionHeld:true});
  assert.equal(h.visible()["codex-work-label"],terminal==="failed"?"Turn failed":"Idle");assert.match(h.visible()["codex-work-elapsed"],/ idle$/);
  const before=h.visible();reading=h.api.refresh(true);
  assert.deepEqual(h.visible(),before,"a cold refresh retains the verified idle display");
  h.reads[1].resolve({...idle,idleMs:9000});await reading;
  assert.equal(h.visible()["codex-work-label"],terminal==="failed"?"Turn failed":"Idle");assert.notDeepEqual(h.visible(),before);
  assert.equal(h.context.executionHeld,true);assert.equal(h.context.dispatchReadReady,false);
  assert.equal(h.context.latestThreadPayload.status,"notLoaded","display cannot rewrite native status");
  reading=h.api.refresh(true);
  h.context.threadStatusBadge.recovery(proof,{state:"unavailable"});
  assert.equal(h.visible()["codex-work-label"],"Activity unavailable","lost proof immediately invalidates a pending display");
  h.reads[2].resolve(idle);await reading;
  assert.equal(h.visible()["codex-work-label"],"Activity unavailable","activity cannot restore revoked recovery proof");
 }
});

test("unloaded display rejects stale timing, missing turn evidence and obsolete recovery proof",async(t)=>{
 const h=activityPage();t.after(()=>h.context.pageReads.pause());
 const transcript={threadId:"thread-1",latestTurnId:"turn-1",status:"notLoaded"};
 h.api.transcript(transcript);
 const proof=h.context.threadStatusBadge.capture();h.context.threadStatusBadge.recovery(proof,{state:"idle"});
 const idle=h.snapshot({currentState:"idle",latestTurnStatus:"completed",completedAtMs:99000});
 for(const changes of [{stale:true},{currentTurnId:"other-turn"},{currentTurnId:""},{currentState:"working",latestTurnStatus:"inProgress"}]){
  const reading=h.api.refresh(true);h.reads.at(-1).resolve({...idle,...changes});await reading;
  assert.equal(h.visible()["codex-work-label"],"Activity unavailable");
 }
 let reading=h.api.refresh(true);h.reads.at(-1).resolve(idle);await reading;
 assert.equal(h.visible()["codex-work-label"],"Idle");
 h.setTime(100000+h.context.refreshPolicy.activityIdleFreshMs+1);h.api.update();assert.equal(h.visible()["codex-work-label"],"Activity unavailable");
 h.api.transcript({...transcript,status:"active"});h.api.transcript(transcript);
 h.context.threadStatusBadge.recovery(proof,{state:"idle"});
 reading=h.api.refresh(true);h.reads.at(-1).resolve(idle);await reading;
 assert.equal(h.visible()["codex-work-label"],"Activity unavailable","activity invalidates earlier recovery replies");
 const current=h.context.threadStatusBadge.capture();h.context.threadStatusBadge.recovery(current,{state:"idle"});
 h.context.threadStatusBadge.selectThread("other-thread");h.context.threadStatusBadge.selectThread("thread-1");
 h.context.threadStatusBadge.recovery(current,{state:"idle"});h.api.update(true);
 assert.equal(h.visible()["codex-work-label"],"Activity unavailable","selection invalidates earlier recovery replies");
});

test("held resume preserves the last successful work line and freezes elapsed values",async(t)=>{
 const h=activityPage();t.after(()=>h.context.pageReads.pause());
 let reading=h.api.refresh(true);h.reads[0].resolve(h.snapshot());await reading;
 h.setTime(102000);h.api.update();const before=h.visible();assert.equal(before["codex-work-label"],"Working");assert.equal(before["codex-work-elapsed"],"12s this turn");
 h.api.hide();assert.deepEqual(h.visible(),before,"hiding must retain the last rendered successful values");
 h.setTime(202000);h.api.resume();reading=h.api.state().read.promise;assert.equal(h.reads.length,2);
 assert.deepEqual(h.visible(),before,"a pending resumed read must retain the same work line");
 assert.equal(h.api.state().display.available,false,"retained presentation cannot restore fresh evidence");
 h.setTime(207000);h.api.update();assert.deepEqual(h.visible(),before,"waiting time cannot extend presumed work");
 h.reads[1].resolve(h.snapshot({workingMs:9000,messages:7}));await reading;
 assert.equal(h.elements.get("codex-work-label").textContent,"Working");assert.match(h.elements.get("codex-work-counts").textContent,/7 messages/);
 assert.notEqual(h.elements.get("codex-duration").textContent,before["codex-duration"],"a current success replaces the retained values");
});

test("first activity read loads without invented values and a failed retry stays unavailable",async(t)=>{
 const h=activityPage();t.after(()=>h.context.pageReads.pause());
 let reading=h.api.refresh(true);assert.equal(h.elements.get("codex-work-label").textContent,"Loading activity…");assert.equal(h.elements.get("codex-work-counts").textContent,"");assert.equal(h.elements.get("codex-work").attributes["aria-busy"],"true");
 h.reads[0].reject(Error("fixture 503"));await reading;assert.equal(h.elements.get("codex-work-label").textContent,"Activity unavailable");
 reading=h.api.refresh(true);h.api.update();assert.equal(h.elements.get("codex-work-label").textContent,"Activity unavailable","retry cannot hide a completed failure");
 h.reads[1].resolve(h.snapshot());await reading;assert.equal(h.elements.get("codex-work-label").textContent,"Working");
});

test("same-target pending refresh freezes idle values for both adapters without changing readiness",async(t)=>{
 for(const pi of [false,true]){
  const h=activityPage({pi});t.after(()=>h.context.pageReads.pause());h.api.transcript({threadId:"thread-1",latestTurnId:"turn-1",status:"idle"});
  let reading=h.api.refresh(true);h.reads[0].resolve(h.snapshot({currentState:"idle",latestTurnStatus:"completed",completedAtMs:99000}));await reading;
  h.setTime(102000);h.api.update();const before=h.visible();h.context.dispatchReadReady=true;reading=h.api.refresh(true);
  assert.deepEqual(h.visible(),before);assert.equal(h.elements.get("codex-work-label").title,"Refreshing activity…");
  h.setTime(107000);h.api.update();assert.deepEqual(h.visible(),before);assert.equal(h.context.dispatchReadReady,true);
  assert.equal(h.api.refresh(true),reading,"same target retains single flight");assert.equal(h.reads.length,2);
  h.reads[1].resolve(h.snapshot({currentState:"idle",latestTurnStatus:"completed",completedAtMs:99000,idleMs:9000}));await reading;
  assert.equal(h.elements.get("codex-work-label").textContent,"Idle");assert.notDeepEqual(h.visible(),before);
 }
});

test("fresh transcript during held resume does not discard retained activity, and transcript failure stays visible on retry",async(t)=>{
 const h=activityPage();t.after(()=>h.context.pageReads.pause());let reading=h.api.refresh(true);h.reads[0].resolve(h.snapshot());await reading;
 const options=h.mountSync(),before=h.visible();h.api.hide();h.setTime(200000);h.api.resume();const activity=h.api.state().read.promise;
 let signal=new AbortController().signal,transcript=options.read(signal);h.transcriptReads[0].resolve({...h.context.latestThreadPayload});const page=await transcript;options.apply(page,{isCurrent:()=>true});
 assert.deepEqual(h.visible(),before,"a coherent transcript cannot make the paused activity clock an error");
 h.reads[1].resolve(h.snapshot({workingMs:8000}));await activity;assert.equal(h.elements.get("codex-work-label").textContent,"Working");
 transcript=options.read(new AbortController().signal);h.transcriptReads[1].reject(Error("fixture transcript 503"));await assert.rejects(transcript);
 options.onStateChange({status:"reconnecting",error:"fixture transcript 503",httpStatus:503});assert.equal(h.elements.get("codex-work-label").textContent,"Activity unavailable");assert.equal(h.context.dispatchReadReady,false);
 transcript=options.read(new AbortController().signal);assert.equal(h.elements.get("codex-work-label").textContent,"Activity unavailable");assert.equal(h.context.dispatchReadReady,false);
 h.transcriptReads[2].resolve({...h.context.latestThreadPayload});options.apply(await transcript,{isCurrent:()=>true});assert.equal(h.elements.get("codex-work-label").textContent,"Working");assert.equal(h.context.dispatchReadReady,true);
});

test("completed mismatches cannot be hidden by another pending feed",async(t)=>{
 const h=activityPage();t.after(()=>h.context.pageReads.pause());let reading=h.api.refresh(true);h.reads[0].resolve(h.snapshot());await reading;
 const options=h.mountSync(),transcript=options.read(new AbortController().signal);reading=h.api.refresh(true);
 h.reads[1].resolve(h.snapshot({currentTurnId:"foreign-turn"}));await reading;
 assert.equal(h.elements.get("codex-work-label").textContent,"Activity unavailable");
 h.transcriptReads[0].resolve({...h.context.latestThreadPayload});options.apply(await transcript,{isCurrent:()=>true});
 assert.equal(h.elements.get("codex-work-label").textContent,"Activity unavailable");
 reading=h.api.refresh(true);h.reads[2].resolve(h.snapshot());await reading;assert.equal(h.elements.get("codex-work-label").textContent,"Working");
});

test("member, conversation, thread and scope changes clear retained display and fence late activity settlements",async(t)=>{
 for(const field of ["selectedMember","conversationID","currentThreadId","scope"]){
  const h=activityPage();t.after(()=>h.context.pageReads.pause());let reading=h.api.refresh(true);h.reads[0].resolve(h.snapshot());await reading;
  const old=h.api.refresh(true);if(field==="scope")h.context.piPageScope.scope="scope-b";else h.context[field]="replacement";
  h.api.update();assert.equal(h.elements.get("codex-work-label").textContent,"Activity unavailable");assert.equal(h.elements.get("codex-duration").textContent,"Timing unavailable");
  reading=h.api.refresh(true);const current=h.api.state().read;h.reads[1].resolve(h.snapshot({messages:999}));await old;
  assert.equal(h.api.state().read,current,"old finally must not release the successor slot");assert.doesNotMatch(h.elements.get("codex-work-counts").textContent,/999/);
  h.reads[2].resolve(h.snapshot({threadId:h.context.currentThreadId}));await reading;
 }
});

test("retired activity failure cannot replace a resumed success and invalid Pi scope clears presentation",async(t)=>{
 const h=activityPage({pi:true});t.after(()=>h.context.pageReads.pause());let reading=h.api.refresh(true);h.reads[0].resolve(h.snapshot());await reading;
 const old=h.api.refresh(true);h.api.hide();h.api.resume();reading=h.api.state().read.promise;h.reads[2].resolve(h.snapshot({messages:8}));await reading;
 const before=h.visible();h.reads[1].reject(Error("obsolete failure"));await old;assert.deepEqual(h.visible(),before);
 h.context.piPageScope.current=()=>false;h.api.update();assert.equal(h.elements.get("codex-work-label").textContent,"Activity unavailable");assert.equal(h.elements.get("codex-duration").textContent,"Timing unavailable");
});

test("mounted work line keeps idle and classified-wait duration coherent beside team status", () => {
 const {activityPresentation,activityStatusPresentation}=require("./static/app.js");
 const workSource = conversationWorkSource() + appSection("  const renderConversationWork =", "  const codexTab =") +
  appSection("  const updateCodexWork =", "  updateTeamWork =");
 for(const [state, peers, origin] of [["idle",true,true],["waiting",true,true],["idle",false,true],["idle",false,false]]) {
  const attrs=()=>({textContent:"",title:"",setAttribute(k,v){this[k]=v;},getAttribute(k){return this[k] ?? null;}});
  const classes=new Map(), label=attrs(), elapsed=attrs(),counts=attrs(),summary=attrs();
  const snapshot={threadId:"thread-1",currentState:state,latestTurnStatus:state==="idle"?"completed":"inProgress",observedAtMs:2000,stateSinceMs:origin?1000:0,openWaitingMs:1000,workingMs:3000,waitingMs:1000,idleMs:1000};
  const display={available:true,active:state!=="idle",snapshot,completion:null};let tabDisplay;
  const work = {...attrs(), classList:{contains:k=>classes.get(k) === true,toggle:(k,v)=>classes.set(k,v)}};
  const elements = {"codex-work": work, "codex-work-elapsed": elapsed, "codex-work-label": label,
   "codex-work-counts": counts, "codex-duration": summary};
  const context={document:{getElementById:id=>elements[id]},
   timingClock:{view:()=>({elapsed:0})},activityFreshnessBudget:()=>15000,currentActivityDisplay:()=>display,
   otherTeamWork:()=>({present:peers,label:"peer working",text:"peer is working"}),activityBackendLabel:"Codex",activityStatusPresentation,activityPresentation,
   activitySnapshot:snapshot,interactive:true,updateCodexWaitingIndicator:value=>{tabDisplay=value;},
   activityDisplayBinding:()=>"fixture",activityReadBinding:"fixture",piBackend:false,pageReads:{paused:false},activityRead:null,transcriptActivityRead:null,
   activityReadFailed:false,transcriptReadFailed:false,activityPresentationState:require("./static/app.js").createActivityPresentation()};
  vm.runInNewContext(workSource+"\nupdateCodexWork();",context);
  if(origin) assert(elapsed.textContent.endsWith(" "+state));assert.equal(elapsed.title,elapsed.textContent);assert.equal(elapsed["aria-label"],elapsed.textContent);
  assert.equal(work.classList.contains("waiting"),state==="waiting");assert.equal(tabDisplay,display);assert.equal(work.hidden,!peers&&!origin);
  // This visibility condition is the unchanged pre-D6 rule for idle evidence.
  const oldVisible=display.active || Boolean(origin) || peers;assert.equal(work.hidden,!oldVisible);
 }
});

test("protected Team uses neutral missing activity while preserving partial metrics", () => {
  const {teamActivityPresentation} = require("./static/app.js");
  const options = {neutralMissing: true};
  const missing = teamActivityPresentation({state: "ready"}, options);
  assert.equal(missing.activity, "-");
  assert.equal(missing.detail, "");
  const stale = teamActivityPresentation({state: "ready", snapshot: {
    currentState: "working", stale: true, sentMessages: 0, workingMs: 2000, waitingMs: 0, idleMs: 0,
  }}, options);
  assert.equal(stale.activity, "-");
  assert.equal(stale.sent, 0);
  assert.equal(stale.working, "2s");
  assert.equal(stale.received, "-");
  assert.equal(stale.detail, "Partial statistics");
  const refused = teamActivityPresentation({error: true}, options);
  assert.equal(refused.activity, "Couldn’t load activity");
  assert.equal(refused.detail, refused.activity);
  assert.equal(teamActivityPresentation({state: "removed"}, options).activity, "Removed");
  assert.equal(teamActivityPresentation({state: "stopped"}, options).activity, "Stopped");
  assert.equal(teamActivityPresentation({state: "ready"}).activity, "Activity unavailable");
});

test("protected lead requests timing only on opted-in Activity", async () => {
  const {createProtectedLeadClient} = require("./static/app.js");
  const requests = [];
  const request = async (path, options) => { requests.push([path, options.headers]); };
  const scope = "e".repeat(64);
  const ordinary = createProtectedLeadClient({slug: "synthetic", scope, stop: true, request});
  const timed = createProtectedLeadClient({slug: "synthetic", scope, stop: true, request, activityTiming: true});
  await ordinary.activity();
  await timed.activity();
  await timed.threadPage({});
  await timed.interrupt("selector");
  assert.deepEqual(requests.map(([path, headers]) => [path.split("/").at(-1), headers["X-Workspace-Session-Timing"]]),
    [["activity", undefined], ["activity", "1"], ["page", undefined], ["interrupt", undefined]]);
  assert(requests.every(([, headers]) => headers["X-Workspace-Conversation-Scope"] === scope));
});

test("mounted protected Work shows authenticated timing and retries failed Activity promptly", async () => {
  const {activityPresentation, activityStatusPresentation} = require("./static/app.js");
  const writes = [];
  const elements = new Map(["codex-work", "codex-duration", "codex-work-elapsed", "codex-work-label",
    "codex-work-counts", "codex-status"].map(id => {
    const classes = new Set();
    return [id, {
      textContent: "", hidden: false,
      classList: {
        contains: name => classes.has(name),
        toggle(name, enabled) {
          writes.push(`${id}.class`);
          if (enabled) classes.add(name);
          else classes.delete(name);
        },
      },
      getAttribute(name) { return this[name] ?? null; },
      hasAttribute(name) { return this.getAttribute(name) !== null; },
      setAttribute(name, value) { writes.push(`${id}.${name}`); this[name] = value; },
      removeAttribute(name) {
        if (name === "title") this.title = "";
        else { writes.push(`${id}.${name}`); delete this[name]; }
      },
    }];
  }));
  const showText = id => elements.get(id).textContent;
  for (const [id, element] of elements) {
    for (const field of ["textContent", "title", "hidden"]) {
      let current = element[field];
      Object.defineProperty(element, field, {get: () => current, set(value) { writes.push(`${id}.${field}`); current = value; }});
    }
  }
  const protectedTurnCounts = Symbol("protectedTurnCounts");
  const protectedActivityRead = Symbol("protectedActivityRead");
  const summary = elements.get("codex-duration");
  let now = 30_000, timer = null, delay = null;
  const browser = {
    setTimeout(run, after) { timer = run; delay = after; return 1; },
    clearTimeout() { timer = null; },
  };
  const {display, mountStop} = vm.runInNewContext(conversationWorkSource() +
    appSection("  const formatElapsed =", "  const queueWaitPresentation =") +
    appSection("  const scheduledWakePresentation =", "  const activityStatusPresentation =") +
    appSection("  const mountProtectedLeadActivity =", "  const mountProtectedPlan =") + `
    ({
      display: mountProtectedLeadActivity({page, browser, currentScope: () => true}),
      mountStop: client => mountProtectedStop({page, browser, client, currentScope: () => true, memberSelected: () => true}),
    });`, {
    page: {getElementById: id => elements.get(id)}, browser, Date: class extends Date { static now() { return now; } },
    refreshPolicy: {warningMs: 30_000, activityIdleMs: 30_000, activityActiveMs: 5_000, activityIdleFreshMs: 35_000, activityActiveFreshMs: 15_000},
    activityPresentation, activityStatusPresentation,
    protectedTurnCounts, protectedActivityRead, AbortController, AbortSignal,
    protectedControllerAttached: Symbol(), protectedStopFrontier: Symbol(), protectedComposerFrontiers: Symbol(),
  });

  display.clear();
  display.render();
  assert.equal(elements.get("codex-work").hidden, true, "no placeholder before the first observation");
  assert.equal(elements.get("codex-status").hidden, true);
  assert.equal(summary.hidden, true);
  const uncovered = {countsComplete: false, coverageComplete: false, workingMs: 0, waitingMs: 0, idleMs: 0};
  display.show({...uncovered, currentState: "working", observedAtMs: now, startedAtMs: now - 12_000}, "0");
  assert.equal(showText("codex-work-label"), "Working");
  assert.equal(elements.get("codex-status").hidden, false);
  assert.equal(showText("codex-work-elapsed"), "12s this turn");
  assert.equal(showText("codex-work-counts"), "");
  assert.equal(summary.textContent, "");
  assert.equal(summary.hidden, true);
  display.show({...uncovered, currentState: "working", observedAtMs: now, startedAtMs: now - 12_000,
    messages: 0, toolCalls: 0, [protectedTurnCounts]: true}, "0");
  assert.equal(showText("codex-work-counts"), "0 messages · 0 tool calls");
  display.show({...uncovered, currentState: "working", observedAtMs: now, startedAtMs: now - 12_000,
    messages: 1, toolCalls: 1, [protectedTurnCounts]: true}, "0");
  assert.equal(showText("codex-work-counts"), "1 message · 1 tool call");
  writes.length = 0;
  display.render();
  assert.deepEqual(writes, [], "unchanged Activity must not rewrite the badge or Work");
  now += 1_000;
  timer();
  assert.equal(showText("codex-work-elapsed"), "13s this turn");

  display.show({...uncovered, currentState: "idle", observedAtMs: now, stateSinceMs: now - 6_000}, "0");
  assert.equal(showText("codex-work-label"), "Idle");
  assert.equal(showText("codex-work-counts"), "");
  assert.equal(showText("codex-work-elapsed"), "6s idle");
  assert.equal(summary.hidden, true);
  // A later observation without a matching History anchor supplies state only.
  display.show({...uncovered, currentState: "idle", observedAtMs: now}, "0");
  assert.equal(showText("codex-work-label"), "Idle");
  assert.equal(showText("codex-work-elapsed"), "");
  assert.equal(summary.textContent, "");
  assert.equal(summary.hidden, true);

  const sleeping = {currentState: "idle", observedAtMs: now, waitUntilMs: now + 60_000};
  display.show(sleeping, "");
  assert.equal(showText("codex-work-label"), "Sleeping");
  assert.match(showText("codex-work-elapsed"), /^Wakes at /);
  assert.equal(delay, 35_000, "a distant wake expires with the original idle observation");
  now += delay;
  timer();
  assert.equal(showText("codex-work-label"), "Idle");
  assert.equal(showText("codex-work-elapsed"), "");
  display.show({...sleeping, observedAtMs: now, waitUntilMs: new Date(8.64e15).getTime() + 1}, "");
  assert.equal(showText("codex-work-label"), "Idle");
  display.show({...sleeping, observedAtMs: now, currentState: "goals_active"}, "");
  assert.equal(showText("codex-work-label"), "Goals active");

  const covered = {...uncovered, scope: "thread", currentState: "working", observedAtMs: now, startedAtMs: now - 4_000,
    coverageStartMs: now - 19_000, stateSinceMs: now - 4_000, workingMs: 9_000, waitingMs: 0,
    openWaitingMs: 0, idleMs: 7_000, betweenTurnsMs: 7_000, unclassifiedMs: 3_000, timingApproximate: false,
    coverageReason: "Some turn time was not observed.",
    countsComplete: false, messages: 1, toolCalls: 2, [protectedTurnCounts]: true, [protectedActivityRead]: 1};
  const text = work => `Working ${work}s · Waiting 0s · Idle 7s · 3s unclassified`;
  display.show(covered, "0");
  assert.equal(summary.textContent, text(9));
  assert.equal(summary.hidden, false);
  assert.equal(showText("codex-work-counts"), "1 message · 2 tool calls");
  now += 1_000;
  timer();
  assert.equal(summary.textContent, text(10), "only the proved bucket advances");
  display.freeze();
  now += 1_000;
  timer();
  assert.equal(summary.textContent, text(10), "pending Activity leaves the last totals frozen");
  const elapsed = showText("codex-work-elapsed");
  assert.match(elapsed, /this turn/);
  display.newerIdle(1);
  assert.equal(timer, null);
  now += 1_000;
  display.render();
  assert.equal(showText("codex-work-elapsed"), elapsed, "idle History stops the per-turn timer");
  display.pause();
  assert.equal(timer, null);
  now += 1_000;
  display.render();
  assert.equal(summary.textContent, text(10), "return from hidden leaves the totals frozen");
  display.newerIdle(1);
  assert.equal(summary.hidden, false);
  assert.equal(summary.textContent, text(10), "idle History cannot replace the last totals");
  display.show({...uncovered, currentState: "idle", observedAtMs: now}, "0");
  assert.equal(summary.textContent, text(10), "a state-only refresh keeps the last totals");
  assert.equal(showText("codex-work-label"), "Idle");

  display.show({...covered, scope: "sinceFork", observedAtMs: now, timingApproximate: true,
    unclassifiedMs: 0}, "0");
  const approximate = "Since fork · Working 9s · Waiting 0s · Idle 7s · Partial timing";
  assert.equal(summary.textContent, approximate);
  now += 1_000;
  timer();
  assert.equal(summary.textContent, approximate, "an approximate sample stays at its original observation");
  now += 14_001;
  timer();
  assert.equal(summary.textContent, approximate);
  assert.equal(delay, 30_000);
  now += delay;
  timer();
  assert.equal(summary.textContent, approximate + " · Update unavailable");
  assert.equal(showText("codex-work-counts"), "");
  assert.equal(elements.get("codex-status").classList.contains("active"), false);
  assert.match(elements.get("codex-status").title, /^Last observed:/);

  const openIdle = currentState => ({...covered, currentState, observedAtMs: now, coverageStartMs: now - 23_000,
    stateSinceMs: now - 4_000, openWaitingMs: 4_000, idleMs: 11_000});
  const idleText = idle => `Working 9s · Waiting 0s · Idle ${idle}s · 3s unclassified`;
  display.show(openIdle("idle"), "0");
  assert.equal(summary.textContent, idleText(11), "the wire idle total already includes the four-second open interval");
  assert.equal(summary.title, "Some turn time was not observed.");
  now += 1_000;
  timer();
  assert.equal(summary.textContent, idleText(12), "only time since the observation extends Idle");
  display.pause();
  now += 60_000;
  display.render();
  assert.equal(showText("codex-status"), "Idle");
  assert.equal(summary.textContent, idleText(12));
  display.fail();
  now += 5_000;
  display.fail();
  assert.equal(showText("codex-status"), "Idle");
  now += 60_000;
  display.render();
  assert.equal(timer, null);
  assert.equal(display.show({...covered, observedAtMs: now - 60_000}, ""), false);
  assert.equal(showText("codex-status"), "Idle");
  assert.equal(summary.textContent, idleText(12), "same-seat retries keep the visible bar frozen");
  assert.equal(summary.hidden, false);
  display.show({...openIdle("waiting"), idleMs: 7_000}, "0");
  assert.match(summary.textContent, /Waiting 4s/, "new activity replaces the retained totals");
  display.show(openIdle("idle"), "0");
  display.pause();
  display.fail(true);
  assert.equal(showText("codex-status"), "Couldn’t load activity", "denial is immediate");
  assert.equal(summary.hidden, true, "denial clears retained timing");

  display.show({...covered, observedAtMs: now, currentState: "working", turnPhase: "compacting"}, "0");
  assert.equal(showText("codex-work-label"), "Compacting context");
  assert.equal(showText("codex-status"), "Compacting context");
  display.show({...openIdle("goals_active"), turnPhase: "response_failed"}, "0");
  assert.equal(showText("codex-work-label"), "Model response failed");
  assert.equal(showText("codex-status"), "Model response failed");
  display.show(openIdle("goals_active"), "0");
  assert.equal(showText("codex-work-label"), "Goals active");
  assert.equal(summary.textContent, idleText(11));
  now += 1_000;
  timer();
  assert.equal(summary.textContent, idleText(12));
  now += 34_001;
  timer();
  assert.equal(showText("codex-work-label"), "Goals active");
  now += delay;
  timer();
  assert.equal(showText("codex-work-label"), "Activity unavailable", "expired goal state cannot establish current work");
  assert.equal(summary.textContent, idleText(12) + " · Update unavailable", "expired idle timing stays frozen");
  display.clear();
  display.show({...covered, observedAtMs: now, coverageComplete: true, coverageStartMs: undefined}, "0");
  assert.equal(summary.hidden, true, "the older response's serialized zeros never establish coverage");
  for (const invalid of [{scope: "unknown"}, {coverageStartMs: now + 1}, {observedAtMs: now + 1},
    {workingMs: Number.MAX_SAFE_INTEGER}, {workingMs: -1}, {idleMs: -1}, {idleMs: 12_000}, {idleMs: undefined}]) {
    display.show({...covered, observedAtMs: now, coverageStartMs: now - 19_000, ...invalid}, "0");
    assert.equal(summary.hidden, true);
  }
  now = Date.parse("2026-03-29T02:00:00Z");
  const hours = 25 * 60 * 60_000;
  display.show({...covered, currentState: "idle", observedAtMs: now, stateSinceMs: now - hours,
    coverageStartMs: now - hours, workingMs: 0, openWaitingMs: hours, idleMs: hours, betweenTurnsMs: 0, unclassifiedMs: 0,
    coverageComplete: true}, "0");
  assert.equal(summary.textContent, "Working 0s · Waiting 0s · Idle 25h 00m");

  const stop = mountStop({async activity() {
    if (!response) throw new Error("Missing selected member snapshot");
    return response;
  }});
  let response = null;
  stop.clear();
  await stop.read();
  assert.equal(elements.get("codex-work").hidden, true);
  assert.equal(summary.hidden, true);
  assert.equal(delay, 5_000, "a missing member snapshot must not choose the Idle interval");
  now += delay;
  response = {currentState: "idle", observedAtMs: now};
  await stop.read();
  assert.equal(showText("codex-work-label"), "Idle");
  assert.equal(showText("codex-work-counts"), "");
  assert.equal(showText("codex-work-elapsed"), "");
  assert.equal(elements.get("codex-work").hidden, false);
  assert.equal(delay, 30_000, "fresh Idle without a timing anchor keeps the Idle interval");
  now += delay;
  await stop.read();
  assert.equal(delay, 30_000, "Idle activity can remain valid until its freshness budget ends");
  now += delay;
  await stop.read();
  assert.equal(showText("codex-status"), "Idle");
  assert.equal(delay, 5_000, "an expired Idle sample must not choose the Idle interval");
  stop.clear();
  assert.equal(timer, null, "scope invalidation cancels the pending retry");
});

test("all representative team states agree with matching transcript/activity evidence", () => {
 const {projectActivityDisplay,activityStatusPresentation}=require("./static/app.js");
 const team={present:true,label:"peer working",text:"peer is working"};
 for(const [state,reason,expected] of [["idle","","peer working"],["working","","Working"],["unclassified","","In progress"],
  ["waiting","sleep","Sleeping (auto) · peer working"],["waiting","subagents","Waiting for team (auto) · peer working"],
  ["waiting","approval","Approval needed · peer working"],["waiting","userInput","Answer needed · peer working"]]) {
  for(const ids of [true,false]) {
   const activity={threadId:"thread-1",currentTurnId:ids?"turn-1":"",currentState:state,waitReason:reason,latestTurnStatus:state==="idle"?"completed":"inProgress"};
   const transcript={threadId:"thread-1",latestTurnId:ids?"turn-1":"",status:state==="idle"?"idle":"active"};
   const input={threadId:"thread-1",transcript,activity,current:true,timing:{stale:false,elapsed:0},requestMs:10};
   const view=projectActivityDisplay(input);assert.equal(view.available,true,state);assert.equal(activityStatusPresentation(view.snapshot,view.active,team).label,expected,state);
   if(state==="idle") assert.equal(activityStatusPresentation(view.snapshot,view.active,{...team,stale:true}).label,"Team status unavailable");
   else {const conflict=projectActivityDisplay({...input,transcript:{...transcript,status:"idle"}});assert.equal(conflict.available,false,state);}
  }
 }
});

for(const journalExpected of [undefined,false,true]){
  for(const first of ["running","complete"]){
    test(`lost revive retry response recovers ${first} with journalExpected=${journalExpected}`,async(t)=>{
      const h=lifecycleDetails();t.after(()=>h.context.pageReads.pause());
      const {receiptId,options}=h.accepted;
      const before={...options};
      if(journalExpected!==undefined)before.journalExpected=journalExpected;
      h.api.show({...h.accepted,state:"failed",options:before});
      const sent=[],states=[first,"complete"];
      h.context.client.retryOperation=async(...args)=>{
        sent.push(args);
        if(first==="running")throw Error("transport failure");
        return createRequest(async()=>new Response("{",{status:202}))("/retry");
      };
      let reads=0;
      h.context.client.operation=async()=>({...h.accepted,state:states[reads++]});
      await h.api.retry();
      assert.equal(reads,1);
      if(first==="running"){
        assert.deepEqual(h.navigations,[]);
        await [...h.timers.values()].find(timer=>timer.delay===1200).fn();
      }
      assert.equal(reads,first==="running"?2:1);
      assert.deepEqual(sent,[[receiptId,options.journalId]]);
      assert.deepEqual(h.navigations,["reload"]);
    });
  }
}

test("a lost pre-journal revive retry never adopts unrelated or unchanged operations",async(t)=>{
  for (const change of [{kind:"archive"},{options:{journalId:"other"}},{receiptId:""},{receiptId:"other"},{state:"failed"},{state:"paused"}]){
    const h=lifecycleDetails();t.after(()=>h.context.pageReads.pause());
    h.api.show({...h.accepted,state:"failed"});
    let reads=0;
    h.context.client.retryOperation=async()=>{throw Error("reply lost");};
    h.context.client.operation=async()=>{reads++;return {...h.accepted,...change};};
    await h.api.retry();
    assert.equal(reads,1);
    assert.deepEqual(h.navigations,[]);
    assert.equal(h.api.last().state,"failed");
    assert.equal([...h.timers.values()].some(timer=>timer.delay===1200),false);
  }
});

function protectedInboxFixture() {
  const values = new Map(), writes = [], timers = new Map(), calls = [], sent = [];
  let failed = "", failures = 0, serial = 0, text = "";
  let binding = {owner: "a".repeat(64), scope: "b".repeat(64), admission: {}};
  const inboxScope = "c".repeat(64), selection = "d".repeat(64), turn = "e".repeat(32);
  const scopeToken = value => typeof value === "string" && /^[0-9a-f]{64}$/.test(value);
  let rows = [], listError, list, admit, lookup, drop;
  const storage = {
    getItem: key => values.get(key) ?? null,
    setItem(key, value) {
      if (key === failed) throw new Error("storage interrupted");
      values.set(key, value);
      writes.push(key);
    },
  };
  const makeInbox = vm.runInNewContext(
    'const protectedWaitingOwner = Symbol("owner");\n' + messageModeSource +
    appSection("  const readMessageDispatchOrder =", "  // Project the rendered body,") +
    appSection("  const deliveryMode =", "  const mountProtectedDirectComposer =") +
    "\ncreateProtectedDeliveryInbox",
    {AbortController, AbortSignal,
      setTimeout(run, delay) { timers.set(++serial, {run, delay}); return serial; },
      clearTimeout(id) { timers.delete(id); }},
  );
  const id = n => `12345678-4321-4123-8123-${String(n).padStart(12, "0")}`;
  const input = (n, mode = "steer") => ({id:id(n), generation:n, message:`Input ${n}`,
    ...(mode === "send" ? {selection} : {mode, offer:selection}), ...(mode === "steer" ? {turn} : {})});
  const receipt = (n, mode, state = "queued", sequence = n) => ({
    id:id(n), mode, state, sequence, scope:inboxScope, droppable:state === "queued",
  });
  const access = () => ({...binding, selection:binding.admission.selection});
  const doc = () => makeInbox({
    api: {
      validSelection:scopeToken,
      missing:error => error.code === "delivery_not_found",
      refused:error => error.status === 400 && error.code === "delivery_invalid",
      async list() {
        if (listError) throw listError;
        const current = list ? await list() : rows;
        return {rows:current, selection, scope:inboxScope, modes:["send","queue","steer"]};
      },
      admit(_binding, entry, resolve) { calls.push([resolve ? "resolve" : "post", entry.id]); return admit(entry, resolve); },
      lookup(_binding, id) { calls.push(["get", id]); return lookup(id); },
      drop(_binding, id) { calls.push(["drop", id]); return drop(id); },
    },
    access, offerFor:mode => ({selection, turn:mode === "steer" ? turn : undefined}),
    earlierLegacy:() => false, endedSteer:() => false, online:() => true, storage,
    owner:"a".repeat(64), key:"inbox", legacyKey:"legacy", validText:text => text?.trim(),
    validDraft:text => typeof text === "string", draftText:() => text, changed:() => {},
    storageFailure:() => { failures++; }, onRefused:() => false, onSent:event => sent.push(event), deliveryDelay:check => check.delay * 2,
  });
  return {values, writes, calls, id, input, receipt, doc, sent, timers,
    state(key) { return JSON.parse(values.get(key) || "null"); },
    capture(inbox, n, mode) { return inbox.capture(access(), input(n, mode)); },
    replace() { binding = {...binding, scope:"f".repeat(64), admission:{}}; },
    setRows(next) { rows = next; listError = null; },
    deny() { listError = {status:403}; },
    onAdmit(fn) { admit = fn; }, onLookup(fn) { lookup = fn; }, onDrop(fn) { drop = fn; },
    onList(fn) { list = fn; }, type(value) { text = value; },
    fail(key) { failed = key; }, get failures() { return failures; },
    async refresh(inbox, passive = true) { inbox.refresh(new AbortController().signal, passive); await tick(); },
    async follow() {
      const job = timers.entries().next().value;
      assert.ok(job, "one passive lookup was scheduled");
      timers.delete(job[0]);
      await job[1].run();
    },
  };
}

test("fresh chat input advances the one outstanding receipt check for each delivery mode", async () => {
  for (const mode of ["send", "steer", "queue"]) {
    const f = protectedInboxFixture(), inbox = f.doc();
    await f.refresh(inbox);
    assert.ok(f.capture(inbox, 1, mode));
    f.onAdmit(async () => f.receipt(1, mode));
    await inbox.drain();
    f.onLookup(async () => f.receipt(1, mode, "dispatching"));
    await f.follow();
    inbox.observeInput();
    assert.equal(f.timers.size, 1);
    assert.equal([...f.timers.values()][0].delay, 0);
    const kind = {send:"input_received", steer:"steering_added", queue:"future_turn_queued"}[mode];
    const event = {id:`event/9/${kind}`, kind, turn:f.input(1, mode).turn};
    f.onLookup(async () => ({...f.receipt(1, mode, "sent"), event}));
    await f.follow();
    assert.deepEqual(f.sent, [event]);
    assert.equal(inbox.rows(row => row.event?.id === event.id).length, 0);
    inbox.observeInput();
    assert.equal(f.timers.size, 0);
    assert.deepEqual(f.calls, [["post", f.id(1)], ["get", f.id(1)], ["get", f.id(1)]]);
  }
});

test("a missing issued Steer is fenced before a waiting Send proceeds", async () => {
  const f = protectedInboxFixture();
  const inbox = f.doc();
  await f.refresh(inbox);
  f.onAdmit(async () => { throw {status:409, code:"delivery_selection_changed"}; });
  assert.ok(f.capture(inbox, 1));
  await inbox.drain();
  await f.refresh(inbox);
  assert.ok(f.capture(inbox, 2, "send"));
  assert.equal(inbox.rows(() => false).at(-1).state, "waiting");
  const restored = f.doc();
  await f.refresh(restored);
  assert.equal(restored.rows(() => false).at(-1).state, "waiting");
  f.onLookup(async () => { throw {status:404, code:"delivery_not_found"}; });
  f.onAdmit(async (entry, resolve) => {
    if (entry.id === f.id(1)) {
      assert.equal(resolve, true);
      return f.receipt(1, "steer", "not_sent");
    }
    return f.receipt(2, "send");
  });
  await inbox.drain();
  assert.deepEqual(f.calls, [["post",f.id(1)], ["get",f.id(1)], ["resolve",f.id(1)], ["post",f.id(2)]]);
  assert.equal(f.state("inbox").entries.length, 0);
  assert.equal(f.state("inbox.refused").entries[0].message, "Input 1");
  const calls = f.calls.slice();
  inbox.rememberDraft("Later draft");
  assert.ok(inbox.canDismiss(f.id(1)));
  assert.ok(!inbox.canDismiss(f.id(2)));
  inbox.dismiss(f.id(2));
  inbox.dismiss(f.id(1));
  assert.deepEqual(Array.from(inbox.rows(() => false), row => row.id), [f.id(2)]);
  f.setRows([f.receipt(1, "steer", "not_sent"), f.receipt(2, "send")]);
  for (const current of [inbox, f.doc()]) {
    await f.refresh(current);
    assert.deepEqual(Array.from(current.rows(() => false), row => row.id), [f.id(2)]);
    assert.equal(current.restoredDraft(), "Later draft");
  }
  assert.deepEqual(f.calls, calls);
});

test("reload recovers a racing Queue receipt after the resolution reply is lost", async () => {
  const f = protectedInboxFixture();
  const first = f.doc();
  await f.refresh(first);
  f.onAdmit(async () => { throw new Error("lost"); });
  assert.ok(f.capture(first, 1, "queue"));
  await first.drain();
  const inbox = f.doc();
  await f.refresh(inbox);
  f.onLookup(async () => { throw {status:404, code:"delivery_not_found"}; });
  await inbox.drain();
  assert.equal(f.state("inbox").entries[0].message, "Input 1");
  f.onLookup(async () => f.receipt(1, "queue"));
  await inbox.drain();
  assert.deepEqual(f.calls, [["post",f.id(1)], ["get",f.id(1)], ["resolve",f.id(1)], ["get",f.id(1)]]);
  assert.equal(f.state("inbox").entries.length, 0);
});

test("targeted inbox counts distinct unresolved IDs and holds an interrupted custody save", async () => {
  const f = protectedInboxFixture();
  const prior = Array.from({length:19}, (_, i) => {
    const n = i + 1, {id, mode, turn, message} = f.input(n);
    return {id, mode, turn, message, owner:"a".repeat(64), scope:"c".repeat(64), sequence:n};
  });
  f.values.set("inbox.pending", JSON.stringify({entries:prior}));
  const inbox = f.doc();
  await f.refresh(inbox);
  assert.equal(inbox.size, 19);
  assert.equal(f.capture(inbox, 20, "queue"), true);
  assert.equal(f.capture(inbox, 21), false);
  f.fail("inbox.pending");
  f.onAdmit(async () => f.receipt(20, "queue"));
  await inbox.drain();
  assert.ok(f.failures);
  assert.equal(f.state("inbox").entries[0].id, f.id(20));
  assert.equal(f.state("inbox.pending").entries.length, 19);
  f.fail("");
  await inbox.drain();
  assert.equal(f.state("inbox").entries.length, 0);
  assert.equal(f.state("inbox.pending").entries.length, 20);
  assert.equal(inbox.size, 20);
  assert.equal(f.capture(inbox, 21), false);
  assert.deepEqual(f.calls, [["post", f.id(20)]]);
});

test("targeted inbox transfers a refusal once and recovers an aged acknowledgement by exact sequence", async () => {
  const f = protectedInboxFixture();
  let inbox = f.doc();
  await f.refresh(inbox);
  assert.equal(f.capture(inbox, 1, "queue"), true);
  f.onAdmit(async () => f.receipt(1, "queue"));
  await inbox.drain();
  inbox.pause();
  inbox = f.doc();
  await f.refresh(inbox);
  f.onLookup(async () => f.receipt(1, "queue", "not_sent", 2));
  await f.follow();
  assert.equal(f.state("inbox.refused"), null);
  assert.equal(f.state("inbox.pending").entries[0].sequence, 1);

  inbox.pause();
  inbox = f.doc();
  await f.refresh(inbox);
  f.fail("inbox.pending");
  f.onLookup(async () => f.receipt(1, "queue", "not_sent"));
  await f.follow();
  assert.equal(f.state("inbox.pending").entries.length, 1);
  assert.equal(inbox.canDismiss(f.id(1)), false, "refusal recovery still owns the pending text");
  assert.equal(f.state("inbox.refused").entries[0].message, "Input 1");
  inbox.pause();
  inbox = f.doc();
  f.fail("");
  f.setRows([f.receipt(1, "queue", "not_sent")]);
  await f.refresh(inbox);
  assert.equal(f.state("inbox.pending").entries.length, 0);
  assert.equal(f.writes.filter(key => key === "inbox.refused").length, 1);
  assert.equal(inbox.rows(() => false).length, 1);
  assert.equal(inbox.rows(() => false)[0].message, "Input 1");
  assert.deepEqual(f.calls, [["post", f.id(1)], ["get", f.id(1)], ["get", f.id(1)]]);
});

test("a collection can prove a targeted head while its POST reply is held", {timeout: 2000}, async () => {
  const f = protectedInboxFixture(), inbox = f.doc(), late = deferred();
  await f.refresh(inbox);
  assert.equal(f.capture(inbox, 1), true);
  assert.equal(f.capture(inbox, 2, "queue"), true);
  f.onAdmit(entry => entry.id === f.id(1) ? late.promise : Promise.resolve(f.receipt(2, "queue")));
  const draining = inbox.drain();
  await tick();
  assert.deepEqual(f.calls, [["post", f.id(1)]]);
  f.setRows([f.receipt(1, "steer", "not_sent")]);
  await f.refresh(inbox);
  await draining;
  late.resolve(f.receipt(1, "steer"));
  await tick();
  assert.deepEqual(f.calls, [["post", f.id(1)], ["post", f.id(2)]]);
  assert.equal(f.state("inbox.refused").entries[0].id, f.id(1));
  assert.equal(f.state("inbox.pending").entries[0].id, f.id(2));
});

test("an inbox denial fences held callbacks even after renewed collection on the same binding", async () => {
  for (const action of ["post", "get", "drop"]) {
    const f = protectedInboxFixture(), first = f.doc(), reply = deferred();
    await f.refresh(first);
    assert.equal(f.capture(first, 1), true);
    let inbox = first;
    let operating;
    if (action === "post") {
      f.onAdmit(() => reply.promise);
      operating = inbox.drain();
    } else if (action === "get") {
      f.onAdmit(async () => f.receipt(1, "steer"));
      await inbox.drain();
      inbox.pause();
      inbox = f.doc();
      await f.refresh(inbox);
      f.onLookup(() => reply.promise);
      operating = f.follow();
    } else {
      f.onDrop(() => reply.promise);
      operating = inbox.drop(f.id(1));
    }
    await tick();
    f.deny();
    await f.refresh(inbox);
    assert.equal(inbox.rows(() => false).length, 0);
    assert.equal(inbox.holdsComposer(), true, "denied aware delivery cannot fall through to legacy Composer");
    const before = [...f.values];
    f.setRows([]);
    await f.refresh(inbox);
    reply.resolve(f.receipt(1, action === "drop" ? undefined : "steer", action === "drop" ? "withdrawn" : "not_sent"));
    await operating;
    await tick();
    assert.deepEqual([...f.values], before, action);
    assert.equal(inbox.rows(() => false).some(row => ["not_sent","withdrawn"].includes(row.state)), false, action);
  }
});


test("a fresh owner admission cannot publish a disposed inbox callback", async () => {
  const f = protectedInboxFixture(), inbox = f.doc(), oldRead = deferred();
  await f.refresh(inbox);
  assert.equal(f.capture(inbox, 1, "queue"), true);
  f.onAdmit(() => oldRead.promise);
  const old = inbox.drain();
  await tick();
  inbox.pause();
  f.replace();
  await f.refresh(inbox);
  oldRead.resolve(f.receipt(1, "queue"));
  await old;
  assert.equal(f.state("inbox").entries[0].id, f.id(1));
  assert.equal(f.state("inbox.pending"), null);
  f.onLookup(async () => f.receipt(1, "queue"));
  await inbox.drain();
  assert.equal(f.state("inbox").entries.length, 0);
  assert.equal(f.state("inbox.pending").entries[0].id, f.id(1));
  assert.deepEqual(f.calls, [["post", f.id(1)], ["get", f.id(1)]]);
});

test("an acknowledged Queue or Steer keeps an exact Drop intent across reload before commit", async () => {
  for (const mode of ["queue", "steer"]) {
    const f = protectedInboxFixture(), held = deferred();
    const queued = f.receipt(1, mode), withdrawn = f.receipt(1, undefined, "withdrawn");
    const first = f.doc();
    await f.refresh(first);
    assert.equal(f.capture(first, 1, mode), true);
    f.onAdmit(async () => queued);
    await first.drain();
    assert.equal(f.state("inbox").entries.length, 0);
    f.fail("inbox.pending");
    f.onDrop(() => held.promise);
    const failed = first.drop(f.id(1));
    await tick();
    assert.deepEqual(f.calls, [["post", f.id(1)]], "failed intent storage cannot issue Delete");
    await failed;
    f.fail("");
    const original = first.drop(f.id(1));
    await tick();
    assert.equal(f.state("inbox.pending").entries[0].dropRequested, true);
    assert.equal(f.state("inbox").entries.length, 0, "an acknowledged Drop does not rejoin the posting FIFO");
    first.pause();

    const reopened = f.doc();
    f.setRows([queued]);
    await f.refresh(reopened);
    assert.deepEqual(f.calls, [["post", f.id(1)], ["drop", f.id(1)]], "a passive collection cannot retry a withdrawal");
    f.setRows([f.receipt(1, mode, "queued", 2)]);
    await f.refresh(reopened, false);
    assert.deepEqual(f.calls, [["post", f.id(1)], ["drop", f.id(1)]], "crossed sequence cannot retry");
    assert.equal(f.state("inbox.pending").entries[0].dropRequested, true);
    f.onDrop(async () => withdrawn);
    f.setRows([queued]);
    await f.refresh(reopened, false);
    assert.deepEqual(f.calls, [["post", f.id(1)], ["drop", f.id(1)], ["drop", f.id(1)]]);
    assert.equal(f.state("inbox.pending").entries.length, 0);
    assert.equal(reopened.rows(() => false)[0].state, "withdrawn");
    held.resolve(queued);
    await original;
    assert.equal(reopened.rows(() => false)[0].state, "withdrawn");
  }
});

test("a failed preview write or cleanup cannot block accepted or subsequent messages", async () => {
  for (const failCleanup of [false, true]) {
    const f = protectedInboxFixture(), inbox = f.doc();
    await f.refresh(inbox);
    assert.ok(f.capture(inbox, 1, "send"));
    if (!failCleanup) f.fail("inbox.send-previews");
    f.onAdmit(async () => f.receipt(1, "send"));
    await inbox.drain();
    assert.equal(inbox.rows(() => false)[0].state, "queued");
    assert.equal(f.state("inbox").entries.length, 0);
    if (failCleanup) {
      assert.equal(f.state("inbox.send-previews").length, 1);
      f.fail("inbox.send-previews");
      f.setRows([f.receipt(1, "send", "sent")]);
      await f.refresh(inbox);
    }
    assert.equal(f.failures, 0);
    assert.ok(f.capture(inbox, 2, "queue"));
    f.onAdmit(async () => f.receipt(2, "queue"));
    await inbox.drain();
    assert.equal(f.failures, 0);
    assert.equal(f.state("inbox.pending").entries[0].id, f.id(2));
    assert.deepEqual(f.calls, [["post", f.id(1)], ["post", f.id(2)]]);
  }
});

test("plain Send reload shows only a matching live receipt and never resubmits", async () => {
  const f = protectedInboxFixture(), first = f.doc(), queued = f.receipt(1, "send");
  await f.refresh(first);
  assert.ok(f.capture(first, 1, "send"));
  f.onAdmit(async () => queued);
  await first.drain();
  first.pause();
  assert.equal(f.state("inbox.pending"), null);
  for (const row of [{...queued, sequence: 2}, {...queued, scope: "f".repeat(64)}, queued]) {
    const reopened = f.doc();
    f.setRows([row]);
    await f.refresh(reopened, false);
    assert.equal(reopened.rows(() => false)[0]?.message ?? "", row === queued ? "Input 1" : "");
    reopened.pause();
  }
  const done = f.doc();
  f.setRows([{...queued, state: "sent"}]);
  await f.refresh(done, false);
  assert.deepEqual(f.state("inbox.send-previews"), []);
  assert.deepEqual(f.calls, [["post", f.id(1)]]);
});

test("a later exact plain Send collection can observe RetryIntake requeue without a stale rewind", async () => {
  const f = protectedInboxFixture(), inbox = f.doc(), held = deferred();
  const queued = f.receipt(1, "send"), dispatching = f.receipt(1, "send", "dispatching");
  await f.refresh(inbox);
  f.onList(() => held.promise);
  inbox.refresh(new AbortController().signal, true);
  assert.equal(f.capture(inbox, 1, "send"), true);
  f.onAdmit(async () => dispatching);
  await inbox.drain();
  assert.equal(inbox.rows(() => false)[0].state, "dispatching");
  held.resolve([queued]);
  await tick();
  assert.equal(inbox.rows(() => false)[0].state, "dispatching", "older collection cannot rewind the newer observation");
  assert.equal(inbox.canDrop(f.id(1)), false);
  f.onList(null);
  f.setRows([queued]);
  await f.refresh(inbox);
  assert.equal(inbox.rows(() => false)[0].state, "queued");
  assert.equal(inbox.canDrop(f.id(1)), true);
  f.onDrop(async () => f.receipt(1, "send", "withdrawn"));
  await inbox.drop(f.id(1));
  assert.deepEqual(f.calls, [["post", f.id(1)], ["drop", f.id(1)]]);
  assert.equal(inbox.rows(() => false)[0].state, "withdrawn");

  const other = protectedInboxFixture(), next = other.doc(), olderIssue = deferred();
  await other.refresh(next);
  other.onList(() => olderIssue.promise);
  next.refresh(new AbortController().signal, true);
  assert.equal(other.capture(next, 1, "send"), true);
  other.onAdmit(async () => queued);
  await next.drain();
  olderIssue.resolve([dispatching]);
  await tick();
  assert.equal(next.rows(() => false)[0].state, "queued", "a late old issue read cannot hide current Drop");
  assert.equal(next.canDrop(other.id(1)), true);
});

for (const mode of ["queue", "steer"]) {
  for (const overlap of [false, true]) {
    test(`resumed waiting ${mode} Drop owns its UUID${overlap ? " with overlapping acknowledgement" : ""}`, async () => {
      const f = protectedInboxFixture(), first = f.doc(), held = deferred();
      const id = f.id(1), queued = f.receipt(1, mode), withdrawn = f.receipt(1, undefined, "withdrawn");
      await f.refresh(first);
      assert.equal(f.capture(first, 1, mode), true);
      assert.equal(f.capture(first, 2, "send"), true);
      first.rememberDraft("Independent later draft");
      first.pause();

      // Restore the exact waiting entry after an interrupted explicit Drop.
      // The independently persisted acknowledgement can still overlap it.
      const waiting = f.state("inbox");
      waiting.entries[0].dropRequested = true;
      f.values.set("inbox", JSON.stringify(waiting));
      if (overlap) {
        const {id, mode, turn, message} = waiting.entries[0];
        f.values.set("inbox.pending", JSON.stringify({entries:[{
          id, mode, turn, message, owner:waiting.waitingOwners[id],
          scope:queued.scope, sequence:queued.sequence, dropRequested:true,
        }]}));
      }
      const reopened = f.doc();
      const calls = [["drop", id]];
      f.setRows(overlap ? [queued] : []);
      f.onLookup(async id => {
        if (id === f.id(1)) return queued;
        throw Object.assign(new Error("not found"), {status:404, code:"delivery_not_found"});
      });
      f.onAdmit(async () => f.receipt(2, "send"));
      f.onDrop(() => held.promise);
      await f.refresh(reopened, false);
      await tick();
      if (!overlap) calls.unshift(["get", id]);
      assert.deepEqual(f.calls, calls);
      const enabled = reopened.canDrop(id);
      const click = reopened.drop(id);
      await tick();
      const during = [...f.calls];
      const heldOrder = f.state("inbox").entries.map(row => row.id);
      const completed = [...calls, ["get", f.id(2)], ["post", f.id(2)]];
      let beforeReply;
      if (overlap) {
        f.setRows([withdrawn]);
        await f.refresh(reopened, false);
        await tick();
        beforeReply = [...f.calls];
      }
      held.resolve(withdrawn);
      await click;
      await tick();
      assert.deepEqual(during, calls, "even an invoked click handler cannot send a second DELETE");
      assert.equal(enabled, false, "the same row cannot be clicked while its exact DELETE owns the ID");
      assert.deepEqual(heldOrder, [id, f.id(2)], "the follower stays behind the unresolved head");
      if (overlap) assert.deepEqual(beforeReply, completed, "collection proof releases the follower before the DELETE reply");
      assert.deepEqual(f.calls, completed);
      assert.equal(f.state("inbox").entries.length, 0);
      assert.equal(f.state("inbox.pending").entries.length, 0);
      assert.equal(reopened.restoredDraft(), "Independent later draft");
    });
  }
}

for (const mode of ["queue", "steer", "send"]) {
  test(`fresh ${mode} refusal keeps the original text beside the newer draft through reload`, async () => {
    const f = protectedInboxFixture(), held = deferred(), first = f.doc(), id = f.id(1);
    await f.refresh(first);
    assert.equal(f.capture(first, 1, mode), true);
    first.rememberDraft("");
    f.onAdmit(() => held.promise);
    const posting = first.drain();
    await tick();
    f.type("A separate later draft");
    held.reject(Object.assign(new Error("delivery_invalid"), {status:400, code:"delivery_invalid"}));
    await posting;
    const displayed = first.rows(() => false).find(row => row.id === id);
    assert.equal(displayed?.state, "not_sent");
    assert.equal(displayed?.requestedMode, mode);
    assert.equal(displayed?.message, "Input 1");
    assert.equal(f.state("inbox").entries.length, 0);
    first.rememberDraft("A separate later draft");
    first.pause();

    const reopened = f.doc();
    await f.refresh(reopened, false);
    const restored = reopened.rows(() => false).filter(row => row.id === id);
    assert.equal(restored.length, 1);
    assert.equal(restored[0].state, "not_sent");
    assert.equal(restored[0].requestedMode, mode);
    assert.equal(restored[0].message, "Input 1");
    assert.equal(reopened.restoredDraft(), "A separate later draft");
    assert.deepEqual(f.calls, [["post", id]]);
  });
}

for (const renew of [false, true]) {
  test(`late resumed DELETE denial ${renew ? "respects a renewed epoch" : "fences the current epoch after early settlement"}`, async () => {
    const f = protectedInboxFixture(), first = f.doc(), held = deferred();
    const id = f.id(1);
    await f.refresh(first);
    assert.equal(f.capture(first, 1, "queue"), true);
    assert.equal(f.capture(first, 2, "send"), true);
    first.rememberDraft("An independent draft");
    first.pause();

    const waiting = f.state("inbox");
    waiting.entries[0].dropRequested = true;
    f.values.set("inbox", JSON.stringify(waiting));
    const reopened = f.doc();
    const queued = f.receipt(1, "queue"), withdrawn = f.receipt(1, undefined, "withdrawn");
    f.setRows([queued]);
    f.onLookup(async () => { throw Object.assign(new Error("missing"), {status:404, code:"delivery_not_found"}); });
    f.onDrop(() => held.promise);
    const follower = f.receipt(2, "send");
    f.onAdmit(async () => follower);
    await f.refresh(reopened, false);
    assert.deepEqual(f.calls, [["drop", id]]);
    f.setRows([withdrawn]);
    await f.refresh(reopened, false);
    assert.deepEqual(f.calls, [["drop", id], ["get", f.id(2)], ["post", f.id(2)]],
      "collection proof releases the follower before the DELETE reply");

    if (renew) reopened.pause();
    f.setRows([withdrawn, follower]);
    await f.refresh(reopened);
    assert.equal(reopened.canDrop(f.id(2)), true);
    f.type("An independent draft");
    held.reject(Object.assign(new Error("delivery_forbidden"), {status:403, code:"delivery_forbidden"}));
    await tick();
    await tick();
    assert.equal(reopened.canDrop(f.id(2)), renew);
    assert.equal(reopened.rows(() => false).some(row => row.id === f.id(2)), renew);
    assert.deepEqual(f.calls, [["drop", id], ["get", f.id(2)], ["post", f.id(2)]]);
    assert.equal(f.state("inbox.draft").text, "An independent draft");
  });
}

test("failed definite refusal storage keeps the original targeted waiting entry", async () => {
  const f = protectedInboxFixture(), inbox = f.doc(), id = f.id(1);
  await f.refresh(inbox);
  assert.equal(f.capture(inbox, 1, "queue"), true);
  assert.equal(f.capture(inbox, 2, "send"), true);
  f.type("A separate later draft");
  f.fail("inbox.refused");
  f.onAdmit(async () => { throw Object.assign(new Error("delivery_invalid"), {status:400, code:"delivery_invalid"}); });
  await inbox.drain();
  assert.ok(f.failures);
  assert.deepEqual(f.state("inbox").entries.map(row => [row.id, row.message]),
    [[id, "Input 1"], [f.id(2), "Input 2"]]);
  assert.equal(f.state("inbox.refused"), null);
  assert.deepEqual(f.calls, [["post", id]]);
});

test("returning to chat adopts an external update only for this session and releases the composer on failure", async t => {
  const h = lifecycleDetails("", true, true);
  t.after(() => h.context.pageReads.pause());
  const form = {};
  h.elements.set("message-form", form);
  await tick();
  const running = {slug: "example", kind: "restart-update", receiptId: "external", attempt: 1,
    state: "running", phase: "starting", options: {sourceVersion: "1", targetVersion: "1", sessionTargetId: "other"}};
  h.context.client.operation = async () => running;
  await h.api.checkUpdate();
  assert.equal(h.context.body.dataset.updating, undefined);
  running.options.sessionTargetId = h.target.targetId;
  await h.api.checkUpdate();
  assert.equal(h.context.body.dataset.updating, "true");
  assert.equal(h.title.textContent, "Updating Snajpagent");
  assert.equal(h.detail.textContent.includes("1 → 1"), false);
  assert.equal(form.inert, true);
  h.initialRead.resolve({...running, state: "failed", phase: "not_started"});
  await tick();
  assert.equal(form.inert, true);
  h.api.show({...running, state: "failed", error: "Update stopped."});
  assert.equal(form.inert, false);
  assert.equal(h.context.body.dataset.updating, undefined);
  assert.match(h.detail.textContent, /Update stopped/);
});

test("visible chat dispatches history and activity before optional refreshes", async () => {
  const {prioritizeConversation} = require("./static/app.js");
  const page = Object.assign(new EventTarget(), {hidden: false,
    getElementById: () => ({classList: {contains: () => true}})});
  const calls = [], pageRead = deferred();
  const read = prioritizeConversation(page, path => {
    calls.push(path);
    return path.endsWith("/page") ? pageRead.promise : Promise.resolve();
  });
  const details = read("/example/details");
  assert.deepEqual(calls, [], "document navigation prioritizes the first history read");
  const cancel = new AbortController();
  const stats = read("/example/team-stats?roster=a", {signal: cancel.signal});
  cancel.abort();
  const history = read("/example/thread/page");
  await read("/example/activity");
  await read("/example/team", {method: "POST"});
  assert.deepEqual(calls, ["/example/thread/page", "/example/activity", "/example/team"]);
  pageRead.resolve({});
  await Promise.all([details, history, assert.rejects(stats, {name: "AbortError"})]);
  assert.equal(calls.at(-1), "/example/details");
  assert.equal(calls.length, 4);
});

test("an external update finishing with staged uploads keeps the current tab open", async t => {
  for (const staged of [true, false]) {
    const h = lifecycleDetails("", true, true, undefined, (_, options) => !options?.reloading || !staged);
    t.after(() => h.context.pageReads.pause());
    h.initialRead.resolve({state: "idle"});
    await tick();
    const operation = {slug: "example", kind: "restart-update", receiptId: "external", attempt: 1,
      state: "running", phase: "starting", options: {targetId: "target", journalId: "journal", sessionTargetId: h.target.targetId}};
    h.context.client.operation = async () => operation;
    await h.api.checkUpdate();
    h.context.client.operation = async () => ({...operation, state: "complete", phase: "complete"});
    await [...h.timers.values()].find(item => item.delay === 1200).fn();
    assert.deepEqual(h.navigations, staged ? [] : ["reload"]);
    if (staged) {
      assert.equal(h.context.body.dataset.updating, undefined);
      assert.match(h.detail.textContent, /draft could not be saved/);
    }
  }
});
