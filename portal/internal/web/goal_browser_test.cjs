const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const {pathToFileURL} = require("node:url");
const {test} = require("node:test");
const moduleSource = fs.readFileSync(path.join(__dirname, "static/goal-ui.js"), "utf8");
const viewModule = import(`data:text/javascript;base64,${Buffer.from(moduleSource + "\n//# sourceURL=goal-ui.js").toString("base64")}`);
const goal = (extra = {}) => ({threadId: "thread-1", objective: "Ship the requested change", status: "active",
  tokenBudget: null, tokensUsed: 120, timeUsedSeconds: 30, createdAt: 1, updatedAt: 2, ...extra});

function fixture() {
  const elements = new Map();
  for (const id of ["strip", "set", "dialog", "summary", "objective", "details", "state", "tokens", "budget", "time", "status", "close",
    "warning", "edit-form", "draft", "budget-mode", "budget-custom", "budget-default-hint", "budget-draft", "edit", "save", "edit-cancel", "pause", "resume", "clear", "idle-hint"]) {
    elements.set(`goal-${id}`, {hidden: false, textContent: "", value: "", listeners: {}, attributes: new Map(),
      setAttribute(name, value) { this.attributes.set(name, String(value)); },
      getAttribute(name) { return this.attributes.get(name) ?? null; },
      removeAttribute(name) { this.attributes.delete(name); },
      addEventListener(type, handler) { this.listeners[type] = handler; },
      click() { this.listeners.click?.(); }, focus() { document.activeElement = this; },
      showModal() { this.open = true; }, close() { this.open = false; this.listeners.close?.(); }});
  }
  elements.get("goal-budget-mode").value = "default";
  const document = {getElementById: id => elements.get(id), activeElement: null};
  return {document, get: id => elements.get(`goal-${id}`)};
}

test("goal view uses native state, literal text and no empty row", async () => {
  const {mountGoalView} = await viewModule, f = fixture();
  const view = mountGoalView({document: f.document, isCurrent: () => true});
  assert.equal(f.get("strip").hidden, true);
  view.apply({snapshot: {threadId: "thread-1", goal: null}});
  assert.equal(f.get("strip").hidden, true);
  const objective = "<img src=x onerror=alert(1)>\n" + "x".repeat(800);
  view.apply({snapshot: {threadId: "thread-1", goal: goal({objective, tokenBudget: 500})}});
  assert.equal(f.get("summary").textContent, objective);
  assert.equal(f.get("objective").textContent, objective);
  assert.equal(f.get("budget").textContent, "500 tokens");
  assert.equal(f.get("state").textContent, "Active");
  f.get("strip").click(); assert.equal(f.get("dialog").open, true);
  f.get("close").click(); assert.equal(f.document.activeElement, f.get("strip"));
  view.apply({snapshot: {threadId: "thread-1", goal: goal({status: "complete"})}});
  assert.equal(f.get("state").textContent, "Complete");
});

const settled = () => new Promise(resolve => setImmediate(resolve));
test("Set goal opens an empty idle form and saves one fresh-null create with native budget defaults", async () => {
  const {mountGoalView} = await viewModule;
  for (const tokenBudget of [null, 500]) {
    const f = fixture(), writes = []; let native = null, reads = 0, release, writeSignal;
    const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true,
      readGoal: async () => {reads++; return {threadId: "thread-1", goal: native};},
      writeGoal: (change, {signal}) => {writes.push(change); writeSignal = signal; return new Promise(resolve => {release = resolve;});}});
    assert.equal(f.get("set").hidden, true); f.get("set").click(); assert.equal(f.get("dialog").open, undefined);
    view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true});
    assert.equal(f.get("strip").hidden, true); assert.equal(f.get("set").hidden, false); assert.equal(f.get("set").disabled, false);
    f.get("set").click(); assert.equal(reads, 0); assert.equal(writes.length, 0);
    assert.equal(f.get("dialog").open, true); assert.equal(f.get("edit-form").hidden, false);
    assert.equal(f.get("close").hidden, true); assert.equal(f.get("save").hidden, false); assert.equal(f.get("edit-cancel").hidden, false);
    assert.equal(f.get("draft").value, ""); assert.equal(f.get("budget-draft").value, ""); assert.equal(f.document.activeElement, f.get("draft"));
    f.get("draft").value = "😀".repeat(4001); f.get("draft").listeners.input(); assert.equal(f.get("save").disabled, true);
    f.get("draft").value = "  Explicit goal  "; f.get("budget-draft").value = tokenBudget === null ? "" : String(tokenBudget);
    f.get("budget-mode").value = tokenBudget === null ? "default" : "custom"; f.get("budget-mode").listeners.change();
    f.get("draft").listeners.input(); assert.equal(f.get("save").disabled, false);
    f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
    f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
    assert.equal(reads, 1); assert.equal(writes.length, 1); assert.equal(writeSignal.aborted, false);
    assert.deepEqual(writes[0], {action: "create", expectedGoal: null, expectedThreadId: "thread-1", objective: "Explicit goal",
      ...(tokenBudget === null ? {} : {tokenBudget})});
    assert.equal(f.get("close").disabled, true); assert.equal(f.get("set").disabled, true);
    let canceled = false; f.get("dialog").listeners.cancel({preventDefault() {canceled = true;}}); assert(canceled);
    native = goal({objective: "Explicit goal", tokenBudget}); release({threadId: "thread-1", goal: native}); await settled();
    assert.equal(f.get("set").hidden, true); assert.equal(f.get("strip").hidden, false);
    assert.equal(view.hasActiveGoal(), true); assert.equal(f.get("status").textContent, "Goal saved.");
    f.get("close").click(); assert.equal(f.document.activeElement, f.get("strip"));
  }
});

test("manual creation denies unknown, held, nonidle and stale access without a write", async () => {
  const {mountGoalView} = await viewModule, f = fixture(); let writable = false, writes = 0, reads = 0;
  const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => writable,
    readGoal: async () => {reads++; return {threadId: "thread-1", goal: null};}, writeGoal: () => {writes++;}});
  view.apply({error: Error("unavailable")}, {idle: true});
  assert.equal(f.get("summary").textContent, "Information unavailable"); assert.equal(f.get("warning").hidden, true);
  assert.equal(f.get("set").hidden, true); f.get("set").click(); assert.equal(reads, 0);
  view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true});
  assert.equal(f.get("set").disabled, true); f.get("set").click(); assert.equal(f.get("dialog").open, undefined);
  writable = true; view.refreshAccess(); f.get("set").click(); f.get("draft").value = "Keep draft";
  view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: false});
  assert.equal(f.get("save").disabled, true); f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
  assert.equal(reads, 0); assert.equal(writes, 0); assert.equal(f.get("draft").value, "Keep draft");
  view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true});
  writable = false; view.refreshAccess(); f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
  assert.equal(reads, 0); assert.equal(writes, 0);
  writable = true; view.refreshAccess(); f.get("edit-cancel").click(); assert.equal(f.document.activeElement, f.get("set"));
  f.get("set").click(); assert.equal(f.get("draft").value, ""); f.get("edit-cancel").click();
  assert.equal(f.get("dialog").open, false); assert.equal(f.document.activeElement, f.get("set"));
});

test("fresh create checks preserve drafts on an existing goal, unavailable read or changed thread", async () => {
  const {mountGoalView} = await viewModule;
  for (const failure of ["existing", "complete", "unavailable", "changed-thread"]) {
    const f = fixture(); let writes = 0;
    const fresh = failure === "changed-thread" ? {threadId: "thread-2", goal: null} :
      {threadId: "thread-1", goal: goal({status: failure === "complete" ? "complete" : "active"})};
    const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true,
      readGoal: async () => {if (failure === "unavailable") throw Error("unavailable"); return fresh;}, writeGoal: () => {writes++;}});
    view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true}); f.get("set").click();
    f.get("draft").value = "Preserve create draft"; f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
    assert.equal(writes, 0); assert.equal(f.get("draft").value, "Preserve create draft");
    assert.equal(f.get("dialog").open, true); assert.equal(f.get("edit-form").hidden, false);
    assert.equal(f.get("save").disabled, true);
    if (["existing", "complete"].includes(failure)) {
      assert.match(f.get("status").textContent, /goal changed/); assert.equal(f.get("summary").textContent, fresh.goal.objective);
      f.get("edit-form").listeners.submit({preventDefault() {}}); await settled(); assert.equal(writes, 0);
    } else assert.equal(f.get("warning").hidden, true, "no duplicate unavailable suffix without a real objective");
  }
});

test("uncertain create reconciles once without replay or converting the retained draft to Edit", async () => {
  const {mountGoalView} = await viewModule, f = fixture(); let native = null, reads = 0, writes = 0;
  const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true,
    readGoal: async () => {reads++; return {threadId: "thread-1", goal: native};},
    writeGoal: async () => {writes++; native = goal({objective: "Possibly created"}); throw Error("reply lost");}});
  view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true}); f.get("set").click();
  f.get("draft").value = "Retain uncertain draft"; f.get("budget-mode").value = "custom"; f.get("budget-draft").value = "275"; f.get("budget-mode").listeners.change();
  f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
  assert.equal(writes, 1); assert.equal(reads, 2); assert.equal(f.get("draft").value, "Retain uncertain draft");
  assert.equal(f.get("budget-mode").value, "custom"); assert.equal(f.get("budget-draft").value, "275");
  assert.equal(f.get("save").disabled, true); assert.match(f.get("status").textContent, /Could not confirm/);
  view.apply({snapshot: {threadId: "thread-1", goal: native}}, {idle: true});
  f.get("edit-form").listeners.submit({preventDefault() {}}); await settled(); assert.equal(writes, 1);
});

test("thread retirement aborts a pending create read and clears its draft before a late null response", async () => {
  const {mountGoalView} = await viewModule, f = fixture(); let release, signal, writes = 0;
  const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true,
    readGoal: options => {signal = options.signal; return new Promise(resolve => {release = resolve;});}, writeGoal: () => {writes++;}});
  view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true}); f.get("set").click(); f.get("draft").value = "Old identity draft";
  f.get("edit-form").listeners.submit({preventDefault() {}}); view.invalidate({reloadRequired: true});
  assert(signal.aborted); assert.equal(f.get("draft").value, ""); assert.equal(f.get("set").hidden, true);
  release({threadId: "thread-1", goal: null}); await settled(); assert.equal(writes, 0);
  assert.equal(f.get("summary").textContent, "Conversation changed. Reload this page.");
});

test("idle editor preserves Unicode drafts, uses fresh intent and omits unchanged budget", async () => {
  const {mountGoalView} = await viewModule, f = fixture();
  let native = goal({tokenBudget: 500}), writes = [];
  const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true,
    readGoal: async () => ({threadId: "thread-1", goal: native}),
    writeGoal: async change => {writes.push(change); native = {...native, objective: change.objective, ...Object.hasOwn(change, "tokenBudget") && {tokenBudget: change.tokenBudget}}; return {threadId: "thread-1", goal: native}; }});
  view.apply({snapshot: {threadId: "thread-1", goal: native}});
  assert.equal(f.get("edit").disabled, true, "unknown/active state cannot edit");
  view.apply({snapshot: {threadId: "thread-1", goal: native}}, {idle: true});
  f.get("edit").click();
  f.get("draft").value = "😀".repeat(4000); f.get("draft").listeners.input();
  assert.equal(f.get("save").disabled, false, "native limit counts Unicode scalars");
  f.get("draft").value += "😀"; f.get("draft").listeners.input(); assert.equal(f.get("save").disabled, true);
  f.get("draft").value = "Updated objective";
  native = {...native, tokensUsed: 200, updatedAt: 3};
  const oldEpoch = view.capture();
  f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
  assert.equal(writes.length, 1); assert.equal(writes[0].expectedGoal.tokensUsed, 200);
  assert.equal(Object.hasOwn(writes[0], "tokenBudget"), false);
  view.apply({epoch: oldEpoch, snapshot: {threadId: "thread-1", goal: goal()}});
  assert.equal(f.get("summary").textContent, "Updated objective", "pre-write observations cannot overwrite confirmation");
  view.apply({snapshot: {threadId: "thread-1", goal: native}}, {idle: true});
  f.get("edit").click(); f.get("budget-mode").value = "default"; f.get("budget-mode").listeners.change();
  f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
  assert.equal(writes[1].tokenBudget, null, "Default explicitly requests the native configured budget");
});

test("budget choice validates Custom only and retains its draft across Default and refresh", async () => {
  const {mountGoalView} = await viewModule, f = fixture();
  const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true});
  view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true}); f.get("set").click();
  f.get("draft").value = "New objective"; f.get("draft").listeners.input();
  assert.equal(f.get("budget-mode").value, "default"); assert.equal(f.get("budget-custom").hidden, true);
  assert.equal(f.get("budget-draft").disabled, true); assert.equal(f.get("budget-default-hint").hidden, false);
  assert.equal(f.get("budget-mode").getAttribute("aria-describedby"), "goal-budget-default-hint");
  assert.equal(f.get("save").disabled, false);
  f.get("budget-mode").value = "custom"; f.get("budget-mode").listeners.change();
  assert.equal(f.get("budget-custom").hidden, false); assert.equal(f.get("budget-draft").disabled, false);
  assert.equal(f.get("budget-mode").getAttribute("aria-describedby"), "goal-budget-hint");
  for (const value of ["", "0", "-1", "1.5", "9007199254740992"]) {
    f.get("budget-draft").value = value; f.get("budget-draft").listeners.input(); assert.equal(f.get("save").disabled, true, value);
  }
  f.get("budget-draft").value = "250"; f.get("budget-draft").listeners.input(); assert.equal(f.get("save").disabled, false);
  f.get("budget-mode").value = "default"; f.get("budget-mode").listeners.change();
  view.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true});
  assert.equal(f.get("budget-draft").value, "250"); assert.equal(f.get("save").disabled, false);
  f.get("budget-mode").value = "custom"; f.get("budget-mode").listeners.change(); assert.equal(f.get("budget-draft").value, "250");
});

test("edit budget chooser projects effective values and sends only omitted, null or changed integer", async () => {
  const {mountGoalView} = await viewModule;
  for (const [initial, choice, custom, expected] of [[null,"default","",undefined], [500,"custom","500",undefined], [500,"default","500",null], [500,"custom","750",750], [null,"custom","250",250]]) {
    const f = fixture(); let native = goal({tokenBudget: initial}), saved;
    const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true,
      readGoal: async () => ({threadId: "thread-1", goal: native}), writeGoal: async change => {saved = change; native = {...native, tokenBudget: Object.hasOwn(change, "tokenBudget") ? change.tokenBudget : initial}; return {threadId: "thread-1", goal: native};}});
    view.apply({snapshot: {threadId: "thread-1", goal: native}}, {idle: true}); f.get("strip").click(); f.get("edit").click();
    assert.equal(f.get("budget-mode").value, initial === null ? "default" : "custom");
    f.get("budget-mode").value = choice; f.get("budget-draft").value = custom; f.get("budget-mode").listeners.change();
    f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
    assert(saved); assert.equal(Object.hasOwn(saved, "tokenBudget"), expected !== undefined); assert.equal(saved.tokenBudget, expected);
  }
});

test("one editor action pair closes and discards create or edit drafts with focus return", async () => {
  const {mountGoalView} = await viewModule;
  for (const editing of [false, true]) {
    const f = fixture(); let writes = 0;
    const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true, writeGoal: () => {writes++;}});
    const open = () => {if (editing) {f.get("strip").click(); f.get("edit").click();} else f.get("set").click();};
    view.apply({snapshot: {threadId: "thread-1", goal: editing ? goal() : null}}, {idle: true}); open();
    assert.equal(f.get("close").hidden, true); assert.equal(f.get("save").hidden, false); assert.equal(f.get("edit-cancel").hidden, false);
    assert(["edit","pause","resume","clear"].every(id => f.get(id).hidden));
    f.get("draft").value = "Discard this"; f.get("edit-cancel").click();
    assert.equal(f.get("dialog").open, false); assert.equal(f.get("draft").value, ""); assert.equal(writes, 0);
    assert.equal(f.document.activeElement, f.get(editing ? "strip" : "set"));
    assert.equal(f.get("save").hidden, true); assert.equal(f.get("edit-cancel").hidden, true); assert.equal(f.get("close").hidden, false);
    open(); let prevented = false; f.get("dialog").listeners.cancel({preventDefault() {prevented = true;}});
    assert.equal(prevented, false); f.get("dialog").close();
    assert.equal(f.document.activeElement, f.get(editing ? "strip" : "set"));
  }
});

test("conflicts retain draft; uncertain writes reconcile once without replay", async () => {
  const {mountGoalView} = await viewModule, f = fixture();
  let native = goal(), writes = 0, reads = 0;
  const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true,
    readGoal: async () => {reads++; return {threadId: "thread-1", goal: native};},
    writeGoal: async () => {writes++; throw new TypeError("reply lost");}});
  view.apply({snapshot: {threadId: "thread-1", goal: native}}, {idle: true});
  f.get("edit").click(); f.get("draft").value = "Keep this draft";
  native = {...native, objective: "Changed elsewhere"};
  view.apply({snapshot: {threadId: "thread-1", goal: native}}, {idle: true});
  assert.equal(f.get("draft").value, "Keep this draft");
  f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
  assert.equal(writes, 0); assert.match(f.get("status").textContent, /goal changed/);
  assert.equal(f.get("draft").value, "Keep this draft");
  f.get("edit-form").listeners.submit({preventDefault() {}}); await settled();
  assert.equal(writes, 1); assert.equal(reads, 3);
  assert.match(f.get("status").textContent, /Could not confirm/);
  assert.equal(f.get("draft").value, "Keep this draft");
});

test("Pause and Clear use only goal callbacks and keep pending controls disabled", async () => {
  const {mountGoalView} = await viewModule, f = fixture();
  let native = goal(), completeWrite, confirmed = false, writes = [];
  const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true, confirm: () => confirmed,
    readGoal: async () => ({threadId: "thread-1", goal: native}),
    writeGoal: change => {writes.push(change); return new Promise(resolve => {completeWrite = resolve;});}});
  view.apply({snapshot: {threadId: "thread-1", goal: native}});
  f.get("pause").click(); await settled();
  assert.equal(f.get("close").disabled, true); assert.equal(f.get("pause").disabled, true);
  let canceled = false; f.get("dialog").listeners.cancel({preventDefault() {canceled = true;}}); assert(canceled);
  native = goal({status: "paused"}); completeWrite({threadId: "thread-1", goal: native}); await settled();
  assert.equal(writes[0].action, "pause"); assert.match(f.get("status").textContent, /current turn may still be running/);
  f.get("clear").click(); await settled(); assert.equal(writes.length, 1);
  confirmed = true; f.get("clear").click(); await settled();
  assert.equal(writes[1].action, "clear"); completeWrite({threadId: "thread-1", goal: null}); await settled();
  assert.equal(f.get("strip").hidden, true); assert.match(f.get("status").textContent, /not interrupted/);
});

test("Stop presentation preserves partial outcomes without a goal snapshot and accepts legacy success", () => {
  const {stopOutcomeMessage} = require("./static/app.js");
  assert.equal(stopOutcomeMessage({ok: true}), "");
  assert.equal(stopOutcomeMessage({goalPaused: true, interrupted: true, idle: false}), "Stop confirmed.");
  assert.match(stopOutcomeMessage({goalPaused: true, interrupted: false, idle: false, interruptError: "unknown"}), /current turn may still be running/);
  assert.match(stopOutcomeMessage({goalPaused: false, interrupted: true, idle: false, pauseError: "unknown"}), /continuation may still be active/);
  assert.match(stopOutcomeMessage({goalPaused: true, interrupted: true, idle: false, reconcileError: "unknown"}), /not be fully confirmed/);
});

function policyFixture() {
  const nodes = new Map();
  for (const id of ["goal-policy", "goal-policy-enabled", "goal-policy-retry", "goal-policy-status"]) {
    nodes.set(id, {hidden: true, checked: false, textContent: "", listeners: {}, addEventListener(type, handler) {this.listeners[type] = handler;}});
  }
  return {document: {getElementById: id => nodes.get(id)}, toggle: nodes.get("goal-policy-enabled"),
    retry: nodes.get("goal-policy-retry"), status: nodes.get("goal-policy-status")};
}

test("automatic policy is idle-only and pending requires explicit same-setting retry", async () => {
  const {mountGoalPolicyView} = await viewModule, f = policyFixture();
  let state = {enabled: true, pending: false}, fail = true; const writes = [];
  const policy = mountGoalPolicyView({document: f.document, path: "/goal-policy", isCurrent: () => true, canChange: () => true,
    request: async (_path, options = {}) => {
      if (options.method === "POST") {
        const change = JSON.parse(options.body); writes.push(change);
        state = {enabled: change.enabled, pending: fail};
        if (fail) {fail = false; throw Error("reply lost");}
      }
      return state;
    }});
  await policy.refresh(); assert.equal(f.toggle.disabled, true);
  policy.setIdle(true); assert.equal(f.toggle.disabled, false);
  f.toggle.checked = false; f.toggle.listeners.change(); await settled();
  assert.deepEqual(writes, [{enabled: false, expectedEnabled: true, expectedPending: false}]);
  assert.equal(f.toggle.checked, false); assert.equal(f.toggle.disabled, true); assert.equal(f.retry.hidden, false);
  assert.match(f.status.textContent, /has not taken effect/);
  await policy.refresh(); await settled(); assert.equal(writes.length, 1, "refresh cannot replay POST");
  policy.setIdle(false); assert.equal(f.retry.disabled, true);
  policy.setIdle(true); f.retry.listeners.click(); await settled();
  assert.deepEqual(writes[1], {enabled: false, expectedEnabled: false, expectedPending: true});
  assert.equal(f.retry.hidden, true); assert.equal(f.toggle.disabled, false);
  assert.equal(f.status.textContent, "Automatic goals are off.");
});

test("automatic policy retires stale reads", async () => {
  const {mountGoalPolicyView} = await viewModule, f = policyFixture();
  let release, current = true, requests = 0;
  const policy = mountGoalPolicyView({document: f.document, path: "/goal-policy", isCurrent: () => current, canChange: () => true,
    request: () => {requests++; return new Promise(resolve => {release = resolve;});}});
  const reading = policy.refresh(); policy.suspend(); current = false;
  release({enabled: true, pending: false}); await reading;
  assert.equal(f.toggle.disabled, true); assert.equal(f.status.textContent, ""); assert.equal(requests, 1);
});

test("held policy Retry preserves the hold and goal controls follow recovery on the same page", async () => {
  const {mountGoalPolicyView, mountGoalView} = await viewModule, policy = policyFixture(), native = fixture();
  native.get("strip").dataset = {goalWrite: "true"};
  const document = {getElementById: id => policy.document.getElementById(id) || native.document.getElementById(id)};
  const writes = [], app = fs.readFileSync(path.join(__dirname, "static/app.js"), "utf8");
  const context = {document, mountGoalPolicyView, mountGoalView, interactive: true, executionHeld: true,
    goalStrip: native.get("strip"), codexBackend: true, codexGoalReady: true, codexMemberReady: true,
    body: {dataset: {archived: "false"}}, goalIsCurrent: () => true, slug: "example", apiPath: () => "/goal-policy",
    client: {goal: () => assert.fail("native read"), mutateGoal: () => assert.fail("native mutation")}, sync: null,
    request: async (_path, options = {}) => {
      if (options.method === "POST") {writes.push(JSON.parse(options.body)); return {enabled: false, pending: false};}
      return {enabled: false, pending: true};
    }};
  for (const mount of ["goalView = mountGoalView(", "goalPolicyView = mountGoalPolicyView("]) {
    const begin = app.indexOf(mount), end = app.indexOf("});", begin) + 3;
    assert(begin > 0 && end > begin); vm.runInNewContext(app.slice(begin, end), context);
  }
  context.goalView.apply({snapshot: {threadId: "thread-1", goal: goal({status: "blocked"})}}, {idle: true});
  context.goalPolicyView.setIdle(true); await context.goalPolicyView.refresh();
  assert.equal(policy.retry.disabled, false); assert.equal(policy.toggle.disabled, true);
  assert.equal(native.get("edit").disabled, true); assert.equal(native.get("resume").disabled, true);
  policy.retry.listeners.click(); await settled();
  assert.deepEqual(writes, [{enabled: false, expectedEnabled: false, expectedPending: true}]);
  assert.equal(context.executionHeld, true, "applying policy must not release execution recovery");
  assert.equal(native.get("resume").disabled, true);
  native.get("strip").click();
  const actions = () => ["edit", "pause", "resume", "clear", "close"].filter(id => !native.get(id).hidden);
  assert.deepEqual(actions(), ["close"]);
  context.executionHeld = false; context.goalView.refreshAccess();
  assert.deepEqual(actions(), ["edit", "resume", "clear", "close"]);
  assert.equal(native.get("resume").disabled, false);
  context.executionHeld = true; context.goalView.refreshAccess();
  assert.deepEqual(actions(), ["close"]);
  context.body.dataset.archived = "true"; context.goalPolicyView.setIdle(true);
  assert.equal(policy.toggle.disabled, true);
});

test("goal failures retain the last snapshot and reject stale/unknown state", async () => {
  const {mountGoalView} = await viewModule, f = fixture(); let current = true;
  const view = mountGoalView({document: f.document, isCurrent: () => current});
  view.apply({error: Error("unavailable")});
  assert.equal(f.get("strip").hidden, false);
  assert.match(f.get("status").textContent, /unavailable/);
  view.apply({snapshot: {threadId: "thread-1", goal: goal()}});
  view.apply({snapshot: {threadId: "thread-1", goal: goal({status: "future-state"})}});
  assert.equal(f.get("summary").textContent, goal().objective);
  assert.match(f.get("status").textContent, /last confirmed/);
  current = false;
  view.apply({snapshot: {threadId: "thread-1", goal: null}});
  assert.equal(f.get("strip").hidden, false);
  view.invalidate(); assert.equal(f.get("strip").hidden, true);
  current = true;
  view.apply({snapshot: {threadId: "thread-1", goal: goal()}});
  assert.equal(f.get("strip").hidden, true);
});

test("thread replacement retires goals until explicit page reload restores the new binding", async () => {
  const {mountGoalView, mountGoalPolicyView} = await viewModule, f = fixture(), p = policyFixture();
  const app = fs.readFileSync(path.join(__dirname, "static/app.js"), "utf8");
  let releaseGoal, goalSignal, releasePolicy, policyReads = 0, reloads = 0, writes = 0, imageResets = 0, receiptChecksCleared = 0;
  let readingPositionCanceled = 0;
  const context = {goalPageInvalid: false, currentThreadId: "thread-1", codexBackend: true, piBackend: false, stopNotice: null,
    transcriptEntriesRoot: {children: []},
    pauseCodexGoal() {},
    codexReadingPosition: {cancel() { readingPositionCanceled++; }},
    piWorkflows: null, resetMode() {}, resetImageViewer() {imageResets++;}, requestInputDrafts: new Map(), promptStatuses: new Map(), answeredOffers: new Map(),
    clearCodexReceiptCheck() { receiptChecksCleared++; },
    pendingMessages: new Map(), transcriptHistory: null, piLiveEntries: [], historyError: "", historyFailure: null};
  context.goalView = mountGoalView({document: f.document, isCurrent: () => !context.goalPageInvalid, canWrite: () => true,
    readGoal: ({signal}) => {goalSignal = signal; return new Promise(resolve => {releaseGoal = resolve;});},
    writeGoal: () => {writes++;}, reload: () => {reloads++;}});
  context.goalPolicyView = mountGoalPolicyView({document: p.document, isCurrent: () => !context.goalPageInvalid,
    canChange: () => true, path: "/goal-policy", request: () => ++policyReads === 1 ? Promise.resolve({enabled: true, pending: false}) :
      new Promise(resolve => {releasePolicy = resolve;})});
  context.goalView.apply({snapshot: {threadId: "thread-1", goal: goal({status: "paused"})}}, {idle: true});
  assert.equal(f.get("strip").getAttribute("aria-haspopup"), "dialog");
  assert.equal(f.get("strip").getAttribute("aria-controls"), "goal-dialog");
  await context.goalPolicyView.refresh(); context.goalPolicyView.setIdle(true);
  const policyReading = context.goalPolicyView.refresh();
  f.get("strip").click(); f.get("edit").click(); f.get("draft").value = "Old thread draft";
  f.get("edit-form").listeners.submit({preventDefault() {}});
  const oldEpoch = context.goalView.capture();
  const invalidateStart = app.indexOf("  const invalidateGoalPage = ");
  const functionEnd = "\n  };";
  const invalidateEnd = app.indexOf(functionEnd, invalidateStart);
  const renderStart = app.indexOf("  const renderThread = "), renderEnd = app.indexOf("    if (bindingChanged) {", renderStart);
  const modesStart = app.indexOf("  const transcriptNodeEntries = "), modesEnd = app.indexOf("  const transcriptContent = ", modesStart);
  assert(invalidateStart >= 0 && invalidateEnd > invalidateStart);
  assert(renderStart >= 0 && renderEnd > renderStart);
  assert(modesStart >= 0 && modesEnd > modesStart);
  const invalidate = app.slice(invalidateStart, invalidateEnd + functionEnd.length);
  const {replace, modeProof} = vm.runInNewContext([
    invalidate, app.slice(modesStart, modesEnd), app.slice(renderStart, renderEnd) + "\n};",
    'codexChatBinding = "old binding"; codexChatRows.set("old message", {labels: ["Steer"]});',
    "({replace: renderThread, modeProof: () => [codexChatBinding, codexChatRows.size]});",
  ].join("\n"), context);
  replace({threadId: "thread-2"});
  assert.deepEqual(Array.from(modeProof()), ["", 0]);
  assert.equal(imageResets, 1);
  assert.equal(readingPositionCanceled, 1);
  assert.equal(receiptChecksCleared, 1);
  assert.equal(context.currentThreadId, "thread-2"); assert(goalSignal.aborted);
  assert.equal(f.get("dialog").open, false); assert.equal(f.get("draft").value, "");
  assert.equal(f.get("strip").hidden, false); assert.equal(f.get("summary").textContent, "Conversation changed. Reload this page.");
  assert.equal(f.get("strip").getAttribute("aria-haspopup"), null);
  assert.equal(f.get("strip").getAttribute("aria-controls"), null);
  assert.equal(p.toggle.disabled, true); assert.equal(p.retry.disabled, true);
  assert.equal(p.status.textContent, "Reload this page to view automatic goal settings.");
  const replacement = {threadId: "thread-2", goal: goal({threadId: "thread-2", objective: "New active goal"})};
  releaseGoal({threadId: "thread-1", goal: goal()}); releasePolicy({enabled: false, pending: false});
  await policyReading; await settled();
  for (const snapshot of [{threadId: "thread-1", goal: goal()}, replacement]) context.goalView.apply({epoch: oldEpoch, snapshot}, {idle: true});
  assert.equal(writes, 0); assert.equal(context.goalView.hasActiveGoal(), false);
  assert.equal(f.get("summary").textContent, "Conversation changed. Reload this page.");
  assert.equal(f.get("strip").getAttribute("aria-haspopup"), null);
  assert.equal(f.get("strip").getAttribute("aria-controls"), null);
  assert.equal(p.status.textContent, "Reload this page to view automatic goal settings.");
  f.get("strip").click(); f.get("strip").click(); assert.equal(reloads, 1);
  const fresh = fixture(), freshView = mountGoalView({document: fresh.document, isCurrent: () => true});
  freshView.apply({snapshot: replacement}, {idle: true});
  assert.equal(fresh.get("strip").getAttribute("aria-haspopup"), "dialog");
  assert.equal(fresh.get("strip").getAttribute("aria-controls"), "goal-dialog");
  assert.equal(fresh.get("summary").textContent, "New active goal"); assert(freshView.hasActiveGoal());
  const stopStart = app.indexOf("  const canStopConversation =");
  const stopEnd = app.indexOf("  const updateMessageActions =", stopStart);
  const stop = app.slice(stopStart, stopEnd) + app.split("\n").find(line => line.includes("composerView?.setInterruptEnabled("));
  let stopEnabled;
  vm.runInNewContext(stop, {composerView: {setInterruptEnabled: value => {stopEnabled = value;}}, interactive: true,
    executionHeld: false, threadActive: false, activeGoal: () => freshView.hasActiveGoal(), codexBackend: true,
    composerReady: true, client: {isCurrentConversation: () => true}});
  assert.equal(stopEnabled, true, "fresh active goal enables Stop even while its thread is idle");
});

function syncFixture(supported, goalReader = null) {
  const app = fs.readFileSync(path.join(__dirname, "static/app.js"), "utf8");
  const pause = app.indexOf("  let codexGoalRead ="), invalidate = app.indexOf("  const invalidateGoalPage =", pause);
  const start = app.indexOf("  let lastSyncStatus ="), end = app.indexOf("  setInterval(() => { void refreshPending();", start);
  let options, goalReads = 0, snapshot = goal(), failThread = false, failGoal = false, binding = "binding";
  const applied = [], observedGoals = [], stopReadiness = [];
  const context = {sync: null, conversationAssets: {
    createConversationSync(value) { options = value; return {}; },
    readTranscriptPage: async () => { if (failThread) throw Error("thread failed"); return {threadId: "thread-1", status: "idle"}; },
    renderConnectionStatus() {},
  }, interactive: true, executionHeld: false, piBackend: false,
  piPageScope: {epoch: 0}, settingsWriteGeneration: 0, piDispatchRevision: 0,
  client: {eventsPath: () => "/events", goal: async ({signal}) => { assert(signal); goalReads++; if (goalReader) return goalReader({signal}); if (failGoal) throw Error("goal failed"); return {threadId: "thread-1", goal: snapshot}; }},
  goalView: supported ? {apply: value => observedGoals.push(value), capture: () => 0, refreshAccess() {}} : null,
  goalMounted: supported ? Promise.resolve(() => true) : null, goalIsCurrent: () => true, goalBinding: () => binding,
  pageReads: {begin: () => ({signal: new AbortController().signal, finish() {}, error: error => error})},
  document: {hidden: false, getElementById() {}}, goalPolicyView: null, piWorkflows: null, latestThreadPayload: null,
  currentThreadId: "thread-1", threadActive: false, threadStatusBadge: {isVerifiedIdle: () => false},
  currentActivityDisplay: () => ({active: false}),
  renderThread: value => applied.push(value), refreshActivityForTranscript() {}, scheduleHistoryRepair() {},
  updateMessageActions() { stopReadiness.push(vm.runInNewContext("codexGoalReady", context)); },
  messageDispatcher: null, checkCodexRecovery() {}, resetCodexRecovery() {}, codexBackend: true,
  activityDisplayBinding: () => "binding", updateCodexWork() {},
  pagingHelpersAvailable: true, pagingUnavailable: false, refreshPending() {}, refreshQueue() {}, refreshActivity() {}, loadCollaborationModes() {},
  Promise, Error, AbortController, AbortSignal};
  vm.runInNewContext(app.slice(pause, invalidate) + app.slice(start, end) + "restartConversationSync();", context);
  return {read: (signal = new AbortController().signal) => options.read(signal), count: () => goalReads,
    apply: (value, isCurrent = () => true) => options.apply(value, {isCurrent}), applied, observedGoals,
    notify: status => options.onStateChange({status}), stopReadiness,
    setBinding: value => { binding = value; },
    setGoal: value => { snapshot = value; }, failThread: () => {failThread = true;}, failGoal: () => {failGoal = true;}};
}

test("existing sync refreshes settled goals including goal-only changes", async () => {
  const f = syncFixture(true);
  f.apply(await f.read());
  await settled();
  assert.equal(f.observedGoals[0].snapshot.goal.status, "active");
  f.setGoal(goal({status: "paused"}));
  f.apply(await f.read());
  await settled();
  assert.equal(f.observedGoals[1].snapshot.goal.status, "paused");
  assert.equal(f.count(), 2);
  const unsupported = syncFixture(false); await unsupported.read(); await unsupported.read();
  assert.equal(unsupported.count(), 0);
});

const clientModule = process.env.PORTAL_GOAL_CLIENT_MODULE;
test("shipped manual goal creation uses the ordinary lead HTTP route and refuses conflict or wrong thread", {skip: !clientModule || !process.env.PORTAL_GOAL_HTTP_ORIGIN}, async () => {
  const {createConversationClient} = await import(pathToFileURL(clientModule));
  const {createSessionClient} = require("./static/app.js"), requests = [];
  const conversation = createConversationClient({id: "example", conversationPath: "/api/sessions/example",
    fetch: (route, options = {}) => {
      requests.push({route, method: options.method || "GET", body: options.body && JSON.parse(options.body)});
      return fetch(new URL(route, process.env.PORTAL_GOAL_HTTP_ORIGIN), {...options,
        headers: {...options.headers, Origin: process.env.PORTAL_GOAL_TRUSTED_ORIGIN}});
    }});
  const client = createSessionClient("example", () => assert.fail("goal methods must use the shared client"), conversation);
  const {mountGoalView} = await viewModule, f = fixture(); let complete;
  const settledWrite = new Promise(resolve => {complete = resolve;});
  const view = mountGoalView({document: f.document, isCurrent: () => true, canWrite: () => true,
    readGoal: options => client.goal(options), writeGoal: (change, options) => client.mutateGoal(change, options), onSettled: complete});
  const initial = await client.goal(); assert.deepEqual(initial, {threadId: "thread-1", goal: null});
  view.apply({snapshot: initial}, {idle: true}); f.get("set").click();
  f.get("draft").value = "Create through the ordinary lead route";
  f.get("edit-form").listeners.submit({preventDefault() {}}); await settledWrite;
  assert.equal(f.get("status").textContent, "Goal saved."); assert.equal(view.hasActiveGoal(), true);
  const create = {action: "create", expectedGoal: null, expectedThreadId: "thread-1", objective: "Create through the ordinary lead route"};
  assert.deepEqual(requests.filter(value => value.method === "POST").map(value => value.body), [create]);
  await assert.rejects(client.mutateGoal(create), error => error.code === "goal_conflict");
  await assert.rejects(client.mutateGoal({...create, expectedThreadId: "foreign-thread"}), error => error.status === 400);
  assert(requests.every(value => value.route === "/api/sessions/example/goal"));
});

test("hung optional goal reaches its client deadline while healthy transcript applies", {skip: !clientModule}, async t => {
  const {createConversationClient, refreshPolicy} = await import(pathToFileURL(clientModule));
  t.mock.timers.enable({apis: ["setTimeout"]});
  let release, requests = 0;
  const client = createConversationClient({id: "fixture", fetch: () => {requests++; return new Promise(resolve => {release = resolve;});}});
  const f = syncFixture(true, client.goal), reading = f.read();
  f.apply(await reading);
  await settled();
  assert.equal(f.applied.length, 1);
  assert.equal(f.observedGoals.length, 0);
  t.mock.timers.tick(Math.min(refreshPolicy.readDeadlineMs, refreshPolicy.transcriptDeadlineMs / 2));
  await settled();
  assert.equal(f.applied.length, 1); assert.equal(f.applied[0].threadId, "thread-1");
  assert.match(f.observedGoals[0].error.message, /timed out/); assert.equal(requests, 1);
  release({ok: true, json: async () => ({threadId: "thread-1", goal: goal()})}); await settled();
  assert.equal(f.observedGoals.length, 1, "late transport success cannot replace timeout observation");
  assert.equal(f.count(), 1);
});

test("parent cancellation retires the joined goal observation before late transport settles", {skip: !clientModule}, async () => {
  const {createConversationClient} = await import(pathToFileURL(clientModule));
  let release, requests = 0;
  const client = createConversationClient({id: "fixture", fetch: () => {requests++; return new Promise(resolve => {release = resolve;});}});
  const f = syncFixture(true, client.goal), controller = new AbortController(), reading = f.read(controller.signal);
  await settled(); controller.abort(new Error("page retired"));
  const value = await reading; f.apply(value, () => false);
  assert.equal(f.applied.length, 0); assert.equal(f.observedGoals.length, 0);
  release({ok: true, json: async () => ({threadId: "thread-1", goal: goal()})}); await settled();
  assert.equal(f.observedGoals.length, 0); assert.equal(requests, 1); assert.equal(f.count(), 1);
});

test("optional goal failure leaves required transcript semantics intact", async () => {
  const f = syncFixture(true); f.failGoal();
  f.apply(await f.read());
  await settled();
  assert.equal(f.applied[0].threadId, "thread-1"); assert(f.observedGoals[0].error);
  f.failThread(); await assert.rejects(f.read(), /thread failed/);
});

test("changed binding cannot reuse a held Codex Goal", async () => {
  const reads = [];
  const f = syncFixture(true, ({signal}) => {
    const pending = Promise.withResolvers();
    reads.push({signal, pending});
    return pending.promise;
  });
  f.apply(await f.read());
  await settled();
  f.setBinding("next binding");
  f.apply(await f.read());
  await settled();
  assert.equal(reads.length, 2);
  assert.equal(reads[0].signal.aborted, true);
  reads[0].pending.resolve({threadId: "thread-1", goal: goal({objective: "Old binding"})});
  await settled();
  assert.equal(f.observedGoals.length, 0);
  reads[1].pending.resolve({threadId: "thread-1", goal: goal({objective: "Current binding"})});
  await settled();
  assert.equal(f.observedGoals.length, 1);
  assert.equal(f.observedGoals[0].snapshot.goal.objective, "Current binding");
});

test("stream recovery cancels a held Codex Goal after accepted History", async () => {
  const pending = Promise.withResolvers();
  let reading;
  const f = syncFixture(true, ({signal}) => { reading = signal; return pending.promise; });
  f.apply(await f.read());
  f.notify("connected");
  await settled();
  f.notify("syncing");
  assert.equal(reading.aborted, true);
  pending.resolve({threadId: "thread-1", goal: goal()});
  await settled();
  assert.equal(f.observedGoals.length, 0);
});

test("withdrawn Codex Goal confirmation refreshes Stop immediately", async () => {
  const f = syncFixture(true);
  f.apply(await f.read());
  f.notify("connected");
  await settled();
  assert.equal(f.stopReadiness.at(-1), true);
  f.notify("syncing");
  assert.equal(f.stopReadiness.at(-1), false);
});

const baseURL = process.argv[2]?.startsWith("https://") ? process.argv[2] : null;

test("mounted Codex History publishes while its single Goal read is held", {skip: !baseURL}, async () => {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  const held = Promise.withResolvers();
  const activeReply = Promise.withResolvers(), pausedReply = Promise.withResolvers();
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    await page.addInitScript(() => {
      window.EventSource = class {
        constructor() { window.goalFixtureEvents = this; queueMicrotask(() => this.onopen?.()); }
        addEventListener() {}
        close() {}
      };
    });
    const requests = [], writes = [];
    let updated = 0, historyFailed = false, newerGoal = false, goalStatus = "active", statusChange = false;
    const statusReads = [];
    await page.route("**/api/sessions/goal-fixture/**", async route => {
      const request = route.request(), operation = new URL(request.url()).pathname.split("/").at(-1);
      if (operation === "interrupt") {
        writes.push(request.method());
        return route.fulfill({json: {}});
      }
      if (operation === "goal" && request.method() !== "GET") writes.push(request.method());
      if (operation === "page" || operation === "thread") {
        if (updated) requests.push("history");
        if (historyFailed) return route.fulfill({status: 503, json: {}});
        return route.fulfill({json: {threadId: "thread-1", status: "idle", hasOlder: false,
          entries: [{itemId: "earlier", kind: "userMessage", text: "Earlier row"},
            ...(updated ? [{itemId: "next", kind: "agentMessage", text: `Updated row ${updated}`}] : [])]}});
      }
      if (operation === "goal") {
        const objective = newerGoal ? "New Goal" : updated ? "First observation" : "Earlier Goal";
        const status = goalStatus;
        if (statusChange) {
          statusReads.push(status);
          await (status === "active" ? activeReply : pausedReply).promise;
        } else if (updated) { requests.push("goal"); await held.promise; }
        return route.fulfill({json: {threadId: "thread-1", goal: goal({objective, status})}}).catch(() => {});
      }
      if (operation === "details") return route.fulfill({json: {readyMembers: [], interactive: true,
        recovery: {state: "idle"}, repositoriesHTML: "", artifactsHTML: ""}});
      if (operation === "pending" || operation === "queue") return route.fulfill({json: []});
      return route.continue();
    });
    await page.goto(`${baseURL}/goal-fixture/?capable=true&root=true`);
    const rows = page.locator("#transcript .message"), summary = page.locator("#goal-summary");
    await expect(rows).toHaveCount(1);
    await expect(summary).toHaveText("Earlier Goal");
    const stop = page.locator("#interrupt");
    await expect(stop).toBeEnabled();
    await page.locator("#goal-strip").click();
    const pause = page.locator("#goal-pause");
    await expect(pause).toBeEnabled();
    for (let revision = 1; revision <= 3; revision++) {
      updated = revision;
      await page.evaluate(() => window.goalFixtureEvents.onmessage());
      await expect(rows).toHaveCount(2);
      await expect(rows.last()).toContainText(`Updated row ${updated}`);
      await expect(summary).toHaveText("Earlier Goal");
      await expect(stop).toBeEnabled();
      await expect(pause).toBeEnabled();
    }
    newerGoal = true;
    await page.evaluate(() => window.goalFixtureEvents.onmessage());
    await expect.poll(() => requests.filter(op => op === "history").length).toBe(4);
    await expect(rows.last()).toContainText("Updated row 3");
    assert.deepEqual(requests.slice().sort(), ["goal", "history", "history", "history", "history"]);
    held.resolve();
    await expect(summary).toHaveText("New Goal");
    await expect(stop).toBeEnabled();
    assert.deepEqual(requests.slice().sort(), ["goal", "goal", "history", "history", "history", "history"]);

    statusChange = true;
    updated = 4;
    await page.evaluate(() => window.goalFixtureEvents.onmessage());
    await expect.poll(() => statusReads.slice()).toEqual(["active"]);
    await expect(rows.last()).toContainText("Updated row 4");
    goalStatus = "paused";
    updated = 5;
    await page.evaluate(() => window.goalFixtureEvents.onmessage());
    await expect(rows.last()).toContainText("Updated row 5");
    activeReply.resolve();
    await expect.poll(() => statusReads.slice()).toEqual(["active", "paused"]);
    await expect(stop).toBeDisabled();
    await expect(pause).toBeDisabled();
    pausedReply.resolve();
    await expect(page.locator("#goal-resume")).toBeEnabled();
    await expect(stop).toBeDisabled();

    await page.keyboard.press("Escape");
    statusChange = false;
    goalStatus = "active";
    updated = 6;
    await page.evaluate(() => window.goalFixtureEvents.onmessage());
    await expect(rows.last()).toContainText("Updated row 6");
    await expect(stop).toBeEnabled();
    historyFailed = true;
    await page.evaluate(() => window.goalFixtureEvents.onmessage());
    await expect(stop).toBeDisabled();
    const attempted = await stop.evaluate(button => {
      let received = false;
      button.addEventListener("click", () => { received = true; }, {once: true});
      button.disabled = false;
      button.click();
      return received;
    });
    assert.equal(attempted, true);
    await page.evaluate(() => new Promise(requestAnimationFrame));
    assert.deepEqual(writes, []);
  } finally { held.resolve(); activeReply.resolve(); pausedReply.resolve(); await browser.close(); }
});

test("the Codex composer retires a confirmed Stop when the conversation continues", {skip: !baseURL}, async () => {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    await page.addInitScript(() => {
      window.EventSource = class {
        constructor() { window.stopFixtureEvents = this; queueMicrotask(() => this.onopen?.()); }
        addEventListener() {}
        close() {}
      };
    });
    let threadId = "thread-1", turn = "turn-1", status = "active", state = "First turn", finishStop;
    await page.route("**/api/sessions/goal-fixture/**", async route => {
      const operation = new URL(route.request().url()).pathname.split("/").at(-1);
      const json = (data, status = 200) => route.fulfill({status, json: data});
      if (operation === "thread" || operation === "page") {
        return json({threadId, latestTurnId: turn, status, collaborationMode: "default",
          model: "fixture-model", reasoningEffort: "low", hasOlder: false,
          entries: [{turnId: turn, itemId: turn, kind: "agentMessage", text: state, turnStatus: status === "active" ? "inProgress" : "interrupted"}]});
      }
      if (operation === "interrupt") {
        const reply = await new Promise(resolve => { finishStop = resolve; });
        return json(reply.body, reply.status);
      }
      if (operation === "details") return json({readyMembers: [], interactive: true,
        recovery: {state: "active"}, repositoriesHTML: "", artifactsHTML: ""});
      if (operation === "goal") return json({threadId, goal: null});
      if (operation === "pending" || operation === "queue") return json([]);
      return route.continue();
    });
    const stop = page.locator("#interrupt"), notice = page.locator("#message-stop-status");
    const update = async (id, nativeStatus, text, thread = threadId) => {
      threadId = thread; turn = id; status = nativeStatus; state = text;
      await page.evaluate(() => window.stopFixtureEvents.onmessage());
      await expect(page.locator("#transcript-entries")).toContainText(state);
    };
    const begin = async () => {
      finishStop = null;
      await stop.click();
      await expect(notice).toHaveText("Stopping…");
      await expect.poll(() => Boolean(finishStop)).toBe(true);
    };
    const confirmed = {goalPaused: true, interrupted: true, idle: false};
    const openOriginalThread = async () => {
      threadId = "thread-1"; turn = "turn-1"; status = "active"; state = "First turn";
      await page.goto(`${baseURL}/goal-fixture/?capable=true&root=true`);
      await expect(page.locator("#transcript-entries")).toContainText(state);
    };
    await openOriginalThread();

    await begin();
    await update("turn-1", "active", "Same turn while stopping");
    finishStop({body: confirmed});
    await expect(notice).toHaveText("Stop confirmed.");
    await update("turn-1", "idle", "Stopped turn");
    await expect(notice).toHaveText("Stop confirmed.");
    await update("turn-2", "active", "Continued turn");
    await expect(notice).toBeHidden();

    await begin();
    await update("turn-3", "active", "New turn before the Stop reply");
    await expect(notice).toHaveText("Stopping…");
    finishStop({body: confirmed});
    await expect(notice).toBeHidden();

    await begin();
    await update("turn-4", "active", "New turn after an incomplete Stop");
    finishStop({body: {stop: {goalPaused: true, interrupted: false, idle: false, interruptError: "unknown"}}, status: 503});
    await expect(notice).toContainText("The current turn may still be running.");
    await update("turn-5", "active", "Work after the refusal");
    await expect(notice).toBeVisible();
    await update("turn-1", "active", "Replacement after the refusal", "thread-2");
    await expect(notice).toContainText("The current turn may still be running.");

    await openOriginalThread();
    await begin();
    finishStop({body: confirmed});
    await expect(notice).toHaveText("Stop confirmed.");
    await update("turn-1", "active", "Replacement after the confirmation", "thread-2");
    await expect(notice).toBeHidden();

    await openOriginalThread();
    await begin();
    await update("turn-1", "active", "Replacement before the reply", "thread-2");
    await expect(notice).toBeHidden();
    await expect(stop).toHaveText("Stop");
    const oldReply = page.waitForResponse(response => response.url().endsWith("/interrupt"));
    finishStop({body: confirmed});
    await (await oldReply).finished();
    await update("turn-2", "active", "More work in the replacement");
    await expect(notice).toBeHidden();
  } finally { await browser.close(); }
});

async function withGoalDirectoryFixture(run) {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  const context = await browser.newContext({ignoreHTTPSErrors: true, viewport: {width: 360, height: 900}, hasTouch: true});
  const id = n => n.toString(16).padStart(32, "0");
  const row = (n, extra = {}) => ({id: id(n), status: "active", revision: "9223372036854775807",
    locked: false, turns: "0", parent: null, replacedBy: null, ...extra});
  const first = {scope: "set-a", goals: Array.from({length: 64}, (_, i) => row(i + 1)), next: "cut-a"};
  const later = {scope: "set-a", goals: [row(65, {status: "blocked", locked: true, parent: id(1)}),
    row(66, {status: "replaced", replacedBy: id(68)}), row(67, {status: "completed"}), row(68)], next: null};
  async function mount(fieldGranted) {
    const page = await context.newPage();
    await page.route("**/static/app.js?*", route => route.fulfill({contentType: "text/javascript", body: ""}));
    await page.goto(`${baseURL}/goal-fixture/?capable=true`);
    await page.evaluate(async fieldGranted => {
      const [{mountGoalView}, {createConversationClient}] = await Promise.all([
        import("/static/goal-ui.js?v=3"), import("/codex/assets/conversation.js?v=36"),
      ]);
      window.directoryReads = [];
      window.directoryCurrent = true;
      window.directoryFieldCurrent = fieldGranted;
      const record = (input, signal) => new Promise(resolve => {
        window.directoryReads.push({input, signal, resolve});
      });
      const client = createConversationClient({id: "goal-fixture", basePath: "/codex", fetch: (path, {signal}) =>
        record(Object.fromEntries(new URL(path, location.origin).searchParams), signal).then(({body, status}) => Response.json(body, {status}))});
      document.getElementById("goal-draft").value = "Keep the editor draft";
      document.querySelector("#message-form textarea").value = "Keep the composer draft";
      window.directoryView = mountGoalView({document, isCurrent: () => window.directoryCurrent,
        directory: {goalPage: client.goalPage,
          ...(fieldGranted ? {goalField: client.goalField, canReadField: () => window.directoryFieldCurrent} : {})},
        readGoal: () => { throw new Error("Unexpected singleton goal read"); },
        writeGoal: () => { throw new Error("Unexpected goal write"); }});
    }, fieldGranted);
    return page;
  }
  const requests = page => page.evaluate(() => window.directoryReads.map(({input, signal}) => ({...input, aborted: signal.aborted})));
  const count = (page, n) => expect.poll(async () => (await requests(page)).length).toBe(n);
  const answer = (page, i, body, status = 200) => page.evaluate(({i, body, status}) => {
    window.directoryReads[i].resolve({body, status});
  }, {i, body, status});
  try { await run({expect, id, first, later, mount, requests, count, answer}); }
  finally { await browser.close(); }
}

test("private Goals directory uses an explicit bounded page and separately selected field", {skip: !baseURL}, async () => {
  await withGoalDirectoryFixture(async ({expect, id, first, later, mount, requests, count, answer}) => {
    const page = await mount(true);
    const open = page.getByRole("button", {name: "Goals", exact: true}), dialog = page.getByRole("dialog", {name: "Goals"});
    const next = dialog.getByRole("button", {name: "Next", exact: true});
    const reload = dialog.getByRole("button", {name: "Reload goals", exact: true});
    const show = dialog.getByRole("button", {name: "Show field", exact: true});
    const choose = name => dialog.getByRole("combobox", {name, exact: true});
    const status = page.locator("#goal-status"), value = page.locator("#goal-objective");
    const rows = page.locator("#goal-details > div");
    assert.deepEqual(await requests(page), []);
    await open.focus();
    await page.keyboard.press("Enter");
    await count(page, 1);
    assert.deepEqual((await requests(page))[0], {view: "directory", aborted: false});
    await answer(page, 0, first);
    await expect(rows).toHaveCount(64);
    assert.deepEqual(await rows.locator("dt").allTextContents(), first.goals.map(goal => goal.id));
    await expect(page.locator("#goal-details")).not.toContainText(first.goals[0].revision);
    assert.equal((await requests(page)).length, 1);
    const close = dialog.getByRole("button", {name: "Close", exact: true});
    const touchClose = async () => {
      const box = await close.boundingBox();
      assert(box && box.y >= 0 && box.y + box.height <= 900, "Close is outside the touch viewport");
      const point = {x: box.x + box.width / 2, y: box.y + box.height / 2};
      assert.equal(await page.evaluate(({x, y}) => document.elementFromPoint(x, y)?.id, point), "goal-close");
    };
    await touchClose();
    await dialog.evaluate(element => { element.scrollTop = element.scrollHeight; });
    await touchClose();
    await next.tap();
    await count(page, 2);
    assert.deepEqual((await requests(page))[1], {view: "directory", cursor: "cut-a", aborted: false});
    await answer(page, 1, later);
    await expect(rows).toHaveCount(4);
    assert.deepEqual(await rows.locator("dt").allTextContents(), later.goals.map(goal => goal.id));
    await expect(rows.first()).toContainText("Blocked · Locked");
    await expect(rows.first()).toContainText(`Parent ${id(1)}`);
    await expect(rows.nth(1)).toContainText(`Replaced by ${id(68)}`);
    await expect(next).toBeHidden();

    await choose("Goal").selectOption(id(65));
    await choose("Field").selectOption("objective");
    assert.equal((await requests(page)).length, 2);
    await show.focus();
    await page.keyboard.press("Enter");
    await count(page, 3);
    await expect(show).toBeFocused();
    await expect(show).toHaveAttribute("aria-disabled", "true");
    await expect(status).toHaveText("Loading field…");
    await page.keyboard.press("Enter");
    assert.equal((await requests(page)).length, 3);
    const objective = {scope: "set-a", id: id(65), field: "objective"};
    assert.deepEqual((await requests(page))[2], {view: "directory", ...objective, aborted: false});
    const literal = "<img src=x onerror=alert(1)>\nBlocked child objective";
    await answer(page, 2, {...objective, value: literal});
    await expect(value).toBeVisible();
    await expect(show).toBeFocused();
    await expect(status).toBeHidden();
    assert.equal(await value.textContent(), literal);
    await expect(value.locator("img")).toHaveCount(0);
    await page.keyboard.press("Tab");
    await expect(value).toBeFocused();

    await choose("Field").selectOption("blocker");
    await expect(value).toBeHidden();
    assert.equal((await requests(page)).length, 3);
    await show.tap();
    await count(page, 4);
    await choose("Field").selectOption("wait_for");
    assert((await requests(page))[3].aborted);
    await show.tap();
    await count(page, 5);
    await answer(page, 3, {...objective, field: "blocker", value: "obsolete blocker"});
    await expect(status).toHaveText("Loading field…");
    await answer(page, 4, {...objective, field: "wait_for", value: null});
    await expect(status).toHaveText("No value.");
    await expect(value).toHaveText("");
    await show.tap();
    await count(page, 6);
    await answer(page, 5, {code: "goal_missing"}, 404);
    await expect(status).toHaveText("This goal is no longer available.");
    await expect(rows).toHaveCount(4);

    await show.tap();
    await count(page, 7);
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(open).toBeFocused();
    assert((await requests(page))[6].aborted);
    await open.tap();
    await count(page, 8);
    await answer(page, 6, {...objective, field: "wait_for", value: "late field"});
    await expect(status).toHaveText("Loading goals…");
    await answer(page, 7, first);
    await expect(rows).toHaveCount(64);
    await next.tap();
    await count(page, 9);
    await answer(page, 8, {...later, scope: "new-set"});
    await expect(status).toHaveText("The goal list changed.");
    await expect(rows).toHaveCount(0);
    assert.equal((await requests(page)).length, 9);
    await reload.tap();
    await count(page, 10);
    assert.deepEqual((await requests(page))[9], {view: "directory", aborted: false});
    await answer(page, 9, {scope: "new-set", goals: [], next: null});
    await expect(status).toHaveText("No goals.");
    await expect(show).toBeHidden();
    await dialog.getByRole("button", {name: "Close", exact: true}).tap();
    await expect(open).toBeFocused();
    await expect(page.locator("#goal-draft")).toHaveValue("Keep the editor draft");
    await expect(page.locator("#message-form textarea")).toHaveValue("Keep the composer draft");

    await open.tap();
    await count(page, 11);
    await answer(page, 10, first);
    await show.tap();
    await count(page, 12);
    await answer(page, 11, {error: "private diagnostic"}, 403);
    await expect(status).toHaveText("This goal field is unavailable.");
    await expect(rows).toHaveCount(64);
    await expect(show).toBeHidden();
    await expect(reload).toBeHidden();
    await next.tap();
    await count(page, 13);
    await answer(page, 12, later);
    await expect(rows).toHaveCount(4);
    await expect(show).toBeHidden();
    await close.tap();
    await open.tap();
    await count(page, 14);
    await answer(page, 13, first);
    await expect(rows).toHaveCount(64);
    await expect(show).toBeHidden();
    await next.tap();
    await count(page, 15);
    await page.evaluate(() => {
      window.directoryCurrent = false;
      window.directoryView.refreshAccess();
    });
    assert((await requests(page))[14].aborted);
    await answer(page, 14, later);
    await expect(dialog).toBeHidden();
    await expect(open).toBeHidden();
    await expect(rows).toHaveCount(0);

    const metadata = await mount(false);
    await metadata.getByRole("button", {name: "Goals", exact: true}).tap();
    await count(metadata, 1);
    await answer(metadata, 0, first);
    await expect(metadata.locator("#goal-details > div")).toHaveCount(64);
    await expect(metadata.getByRole("button", {name: "Show field", includeHidden: true})).toHaveCount(0);
    await metadata.getByRole("button", {name: "Next", exact: true}).tap();
    await count(metadata, 2);
    await answer(metadata, 1, {code: "goal_stale"}, 409);
    await expect(metadata.locator("#goal-status")).toHaveText("The goal list changed.");
    await expect(metadata.locator("#goal-details > div")).toHaveCount(0);
    await metadata.getByRole("button", {name: "Reload goals", exact: true}).tap();
    await count(metadata, 3);
    await metadata.evaluate(() => {
      Object.defineProperty(document, "hidden", {configurable: true, value: true});
      document.dispatchEvent(new Event("visibilitychange"));
    });
    assert((await requests(metadata))[2].aborted);
    await answer(metadata, 2, first);
    await expect(metadata.locator("#goal-details > div")).toHaveCount(0);
    await metadata.evaluate(() => {
      delete document.hidden;
      document.dispatchEvent(new Event("visibilitychange"));
    });
    assert.equal((await requests(metadata)).length, 3);
    await metadata.getByRole("button", {name: "Goals", exact: true}).tap();
    await count(metadata, 4);
    await answer(metadata, 3, {code: "conversation_scope_retired"}, 404);
    await expect(metadata.getByRole("button", {name: "Goals", exact: true})).toBeHidden();
    await expect(metadata.locator("#goal-dialog")).toBeHidden();
    assert.equal((await requests(metadata)).length, 4);
  });
});

test("private Goals field-only withdrawal keeps the admitted page and fences late results", {skip: !baseURL}, async () => {
  await withGoalDirectoryFixture(async ({expect, id, first, later, mount, requests, count, answer}) => {
    for (const mode of ["shown", "delayed success", "delayed error", "withdrawn at reply"]) {
      const withdrawn = await mount(true);
      const goals = withdrawn.getByRole("button", {name: "Goals", exact: true});
      const readField = withdrawn.getByRole("button", {name: "Show field", exact: true});
      const next = withdrawn.getByRole("button", {name: "Next", exact: true});
      const rows = withdrawn.locator("#goal-details > div");
      const value = withdrawn.locator("#goal-objective");
      const status = withdrawn.locator("#goal-status");
      await goals.tap();
      await count(withdrawn, 1);
      await answer(withdrawn, 0, first);
      await expect(rows).toHaveCount(64);
      await readField.tap();
      await count(withdrawn, 2);
      const original = {scope: "set-a", id: id(1), field: "objective", value: "private field text"};
      if (mode === "shown") {
        await answer(withdrawn, 1, original);
        await expect(value).toHaveText(original.value);
      }
      await withdrawn.evaluate(atReply => {
        window.directoryFieldCurrent = false;
        if (!atReply) window.directoryView.refreshAccess();
      }, mode === "withdrawn at reply");
      if (mode === "withdrawn at reply") await answer(withdrawn, 1, original);
      await expect(value).toHaveText("");
      await expect(readField).toBeHidden();
      if (mode !== "shown") assert((await requests(withdrawn))[1].aborted);
      await expect(status).toBeHidden();
      await expect(rows).toHaveCount(64);
      await expect(next).toBeEnabled();
      if (mode === "delayed success") await answer(withdrawn, 1, original);
      if (mode === "delayed error") await answer(withdrawn, 1, {code: "goal_stale"}, 409);
      await expect(status).toBeHidden();
      await expect(rows).toHaveCount(64);
      await next.tap();
      await count(withdrawn, 3);
      await answer(withdrawn, 2, later);
      await expect(rows).toHaveCount(4);
      await expect(readField).toBeHidden();
      await expect(value).toHaveText("");
      await withdrawn.evaluate(() => {
        window.directoryFieldCurrent = true;
        window.directoryView.refreshAccess();
      });
      await expect(readField).toBeHidden();
      assert.equal((await requests(withdrawn)).length, 3);
      await withdrawn.close();
    }
  });
});

test("shipped goal markup keeps one row on desktop/touch and supports keyboard focus", {skip: !baseURL}, async () => {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    for (const width of [1100, 360]) {
      const context = await browser.newContext({ignoreHTTPSErrors: true, viewport: {width, height: 900}, hasTouch: width === 360});
      const page = await context.newPage();
      // Isolate this component while retaining shipped markup, CSS and module.
      await page.route("**/static/app.js?*", route => route.fulfill({contentType: "text/javascript", body: ""}));
      await page.goto(`${baseURL}/goal-fixture/?capable=true`);
      await page.evaluate(async () => {
        const {mountGoalView} = await import("/static/goal-ui.js?v=3");
        window.goalCurrent = true; window.goalWrites = 0; window.goalNative = null;
        window.goalView = mountGoalView({document, isCurrent: () => window.goalCurrent, canWrite: () => true,
          readGoal: async () => ({threadId: "thread-1", goal: window.goalNative}),
          writeGoal: () => {++window.goalWrites; return new Promise((_resolve, reject) => {window.rejectGoalWrite = reject;});}});
      });
      const activate = async id => {
        if (width === 360) await page.locator(id).tap();
        else {await page.locator(id).focus(); await page.keyboard.press("Enter");}
      };
      const editorFooter = async () => {
        assert.equal(await page.locator("#goal-dialog .dialog-actions:visible").count(), 1);
        assert.deepEqual(await page.locator("#goal-dialog .dialog-actions button:visible").allTextContents(), ["Cancel", "Save"]);
        await expect(page.locator("#goal-close")).toBeHidden();
        const cancel = await page.locator("#goal-edit-cancel").boundingBox(), save = await page.locator("#goal-save").boundingBox();
        assert(cancel && save && Math.abs(cancel.y-save.y) < 1, "Cancel and Save share one row");
        assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      };
      const textareaHeight = await page.locator("#message-form textarea").evaluate(el => el.getBoundingClientRect().height);
      await page.evaluate(() => {
        window.goalView.apply({snapshot: {threadId: "thread-1", goal: null}}, {idle: true});
        document.getElementById("message-send").textContent = "Steer now";
        document.getElementById("message-queue").hidden = false;
      });
      await expect(page.locator("#goal-set")).toBeVisible(); await expect(page.locator("#goal-set")).toBeEnabled();
      assert.equal(await page.locator("#goal-strip").evaluate(el => el.getBoundingClientRect().height), 0);
      assert(await page.locator("#goal-set").evaluate(el => el.parentElement.classList.contains("composer-actions") &&
        el.previousElementSibling.id === "message-queue" && el.nextElementSibling.id === "codex-mode"));
      await activate("#goal-set"); await editorFooter();
      await expect(page.locator("#goal-draft")).toBeFocused(); await expect(page.locator("#goal-budget-mode")).toHaveValue("default");
      await expect(page.locator("#goal-budget-custom")).toBeHidden(); await expect(page.locator("#goal-budget-draft")).toBeDisabled();
      await expect(page.locator("#goal-budget-mode")).toHaveAttribute("aria-describedby", "goal-budget-default-hint");
      await expect(page.locator("#goal-budget-default-hint")).toHaveText("Use the configured limit, or no budget if none is configured.");
      await expect(page.locator("#goal-management-hint")).toHaveText("Set a goal here manually. To let the lead manage goals, use Settings → Automation.");
      await page.locator("#goal-draft").fill("Custom draft");
      if (width === 360) await page.locator("#goal-budget-mode").selectOption("custom");
      else {await page.locator("#goal-budget-mode").focus(); await page.keyboard.press("ArrowDown");}
      await expect(page.locator("#goal-budget-mode")).toHaveValue("custom");
      await expect(page.locator("#goal-budget-draft")).toBeVisible(); await expect(page.locator("#goal-save")).toBeDisabled();
      await expect(page.locator("#goal-budget-draft")).toHaveAttribute("aria-describedby", "goal-budget-hint");
      await expect(page.locator("#goal-budget-hint")).toHaveText("A soft limit for the lead’s goal work. Team members’ usage is excluded.");
      await page.locator("#goal-budget-draft").fill("1.5"); await expect(page.locator("#goal-save")).toBeDisabled();
      await page.locator("#goal-budget-draft").fill("250"); await expect(page.locator("#goal-save")).toBeEnabled();
      await page.locator("#goal-budget-mode").selectOption("default"); await expect(page.locator("#goal-budget-draft")).toBeHidden();
      await page.locator("#goal-budget-mode").selectOption("custom"); await expect(page.locator("#goal-budget-draft")).toHaveValue("250");
      await activate("#goal-edit-cancel"); await expect(page.locator("#goal-dialog")).toBeHidden(); await expect(page.locator("#goal-set")).toBeFocused();
      await activate("#goal-set"); await expect(page.locator("#goal-draft")).toHaveValue("");
      await page.keyboard.press("Escape"); await expect(page.locator("#goal-set")).toBeFocused();
      assert.equal(await page.evaluate(() => window.goalWrites), 0);
      await activate("#goal-set"); await page.locator("#goal-draft").fill("Retain uncertain draft");
      await activate("#goal-save"); await expect(page.locator("#goal-status")).toHaveText("Saving…");
      await expect(page.locator("#goal-save")).toBeDisabled(); await expect(page.locator("#goal-edit-cancel")).toBeDisabled();
      await page.keyboard.press("Escape"); await expect(page.locator("#goal-dialog")).toBeVisible();
      await page.evaluate(() => window.rejectGoalWrite(new Error("Reply lost")));
      await expect(page.locator("#goal-status")).toHaveText("Could not confirm the change. Review the current goal before trying again.");
      await expect(page.locator("#goal-draft")).toHaveValue("Retain uncertain draft"); await editorFooter();
      assert.equal(await page.evaluate(() => window.goalWrites), 1); await activate("#goal-edit-cancel");
      assert.equal(await page.locator("#message-form textarea").evaluate(el => el.getBoundingClientRect().height), textareaHeight);
      const short = goal({tokenBudget: 500});
      await page.evaluate(value => {window.goalNative=value; window.goalView.apply({snapshot: {threadId: "thread-1", goal: value}}, {idle: true});}, short);
      await expect(page.locator("#goal-set")).toBeHidden();
      const rowHeight = await page.locator("#goal-strip").evaluate(el => el.getBoundingClientRect().height);
      const objective = "<svg onload=alert(1)>\n" + "Long objective: " + "x".repeat(2000);
      await page.evaluate(value => {window.goalNative=value; window.goalView.apply({snapshot: {threadId: "thread-1", goal: value}}, {idle: true});}, {...short, objective});
      assert.equal(await page.locator("#goal-strip").evaluate(el => el.getBoundingClientRect().height), rowHeight);
      assert.equal(await page.locator("#message-form textarea").evaluate(el => el.getBoundingClientRect().height), textareaHeight);
      assert(await page.locator("#goal-summary").evaluate(el => el.scrollWidth > el.clientWidth));
      assert.equal(await page.locator("#goal-summary svg").count(), 0);
      await activate("#goal-strip"); await expect(page.locator("#goal-objective")).toHaveText(objective);
      await expect(page.locator("#goal-close")).toBeVisible(); await expect(page.locator("#goal-save")).toBeHidden();
      await activate("#goal-edit"); await editorFooter();
      await expect(page.locator("#goal-budget-mode")).toHaveValue("custom"); await expect(page.locator("#goal-budget-draft")).toHaveValue("500");
      await page.locator("#goal-draft").fill("Discard edit draft"); await page.locator("#goal-budget-mode").selectOption("default");
      await expect(page.locator("#goal-budget-draft")).toBeDisabled(); await activate("#goal-edit-cancel");
      await expect(page.locator("#goal-dialog")).toBeHidden(); await expect(page.locator("#goal-strip")).toBeFocused();
      await activate("#goal-strip"); await expect(page.locator("#goal-edit")).toBeVisible(); await expect(page.locator("#goal-pause")).toBeVisible();
      await activate("#goal-edit"); await expect(page.locator("#goal-draft")).toHaveValue(objective);
      await page.keyboard.press("Escape"); await expect(page.locator("#goal-strip")).toBeFocused();
      assert.equal(await page.evaluate(() => window.goalWrites), 1);
      await page.goto(`${baseURL}/goal-fixture/?capable=false`);
      assert.equal(await page.locator("#goal-strip, #goal-dialog, #goal-set, #goal-management-hint").count(), 0);
      await page.goto(`${baseURL}/goal-index-fixture/`);
      assert.equal(await page.locator('#new-session-form [name="automaticGoals"]').count(), 1);
      assert(await page.locator('#new-session-form [name="automaticGoals"]').evaluate(el => !el.closest("details") && !el.checked));
      await expect(page.locator('[data-automatic-goals] label')).toHaveText("Manage goals automatically");
      await context.close();
    }
  } finally { await browser.close(); }
});

test("goal detail metrics separate label/value rows and wrap on small screens", {skip: !baseURL}, async () => {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    for (const width of [1100, 320]) {
      const context = await browser.newContext({ignoreHTTPSErrors: true, viewport: {width, height: 900}});
      const page = await context.newPage();
      await page.route("**/static/app.js?*", route => route.fulfill({contentType: "text/javascript", body: ""}));
      await page.goto(`${baseURL}/goal-fixture/?capable=true`);
      await page.evaluate(async () => {
        const {mountGoalView} = await import("/static/goal-ui.js?v=3");
        window.metricView = mountGoalView({document, isCurrent: () => true});
      });
      for (const [name, value] of [["normal", goal({tokenBudget: 5000})], ["long", goal({status: "budgetLimited",
        tokenBudget: Number.MAX_SAFE_INTEGER, tokensUsed: Number.MAX_SAFE_INTEGER, timeUsedSeconds: Number.MAX_SAFE_INTEGER})]]) {
        await page.evaluate(value => window.metricView.apply({snapshot: {threadId: "thread-1", goal: value}}), value);
        const weights = await page.evaluate(() => Object.fromEntries(["#goal-strip", "#goal-summary", ".transcript"].map(selector =>
          [selector, getComputedStyle(document.querySelector(selector)).fontWeight])));
        assert.equal(weights["#goal-strip"], "400"); assert.equal(weights["#goal-summary"], "400");
        assert.equal(weights["#goal-summary"], weights[".transcript"], "goal objective matches ordinary transcript weight");
        if (!await page.locator("#goal-dialog").isVisible()) await page.locator("#goal-strip").click();
        await expect(page.locator("#goal-details dt")).toHaveText(["Status", "Token usage", "Token budget", "Time spent"]);
        await expect(page.locator("#goal-tokens")).toHaveText(`${value.tokensUsed.toLocaleString()} tokens used`);
        await expect(page.locator("#goal-budget")).toHaveText(`${value.tokenBudget.toLocaleString()} tokens`);
        await expect(page.locator("#goal-time")).toHaveText(`${Math.floor(value.timeUsedSeconds).toLocaleString()} seconds`);
        const layout = await page.locator("#goal-details").evaluate(list => {
          const box = node => {const r = node.getBoundingClientRect(); return {x:r.x, y:r.y, right:r.right, bottom:r.bottom, height:r.height};};
          return {rows: [...list.children].map(row => ({row:box(row), label:box(row.querySelector("dt")), value:box(row.querySelector("dd"))})),
            lineHeight:parseFloat(getComputedStyle(list.querySelector("dd")).lineHeight),
            overflow:list.scrollWidth > list.clientWidth || list.closest("dialog").scrollWidth > list.closest("dialog").clientWidth};
        });
        assert.equal(layout.rows.length, 4); assert.equal(layout.overflow, false);
        for (const [index, row] of layout.rows.entries()) {
          if (index) assert(row.row.y >= layout.rows[index-1].row.bottom, "metric rows remain distinct");
          assert(row.label.x >= row.row.x && row.value.right <= row.row.right + 1, "metric contents fit their row");
          if (width > 480) {
            assert(Math.abs(row.label.y-row.value.y) < 1, "desktop labels and values share a baseline");
            assert(row.value.x >= row.label.right + 8, "desktop label/value columns have a gap");
            assert(Math.abs(row.value.x-layout.rows[0].value.x) < 1, "desktop values share an aligned column");
          } else {
            assert(row.value.y >= row.label.bottom + 3, "mobile values sit below their labels");
            assert(Math.abs(row.value.x-row.label.x) < 1, "mobile label/value left edges align");
          }
        }
        if (width === 320 && name === "long") assert(layout.rows.some(row => row.value.height > layout.rows[0].label.height * 1.5), "long numeric values wrap");
        console.log(`Goal metrics ${width}px ${name}: ${JSON.stringify(layout.rows)}`);
      }
      await page.evaluate(() => window.metricView.apply({snapshot: {threadId: "thread-1", goal: null}}));
      await expect(page.locator("#goal-details")).toBeHidden();
      await expect(page.locator("#goal-strip")).toBeHidden();
      await context.close();
    }
  } finally { await browser.close(); }
});


test("protected Settings and goal placement matches the session workflow", {skip: !baseURL || !process.env.PORTAL_PROTECTED_GOAL_FIXTURE}, async () => {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    for (const width of [1100, 360]) {
      const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width, height: 900}, hasTouch: width === 360});
      page.setDefaultTimeout(5000);
      const scope = "a".repeat(64), goalID = "0".repeat(31) + "1", secondID = "0".repeat(31) + "2",
        archivedID = "0".repeat(31) + "3";
      const operations = [], policyChanges = [], goals = [], reads = [];
      let cancelSelection = false, failSelectionRead = false;
      let providerReads = 0, modelReads = 0, policyReads = 0, retireGoals = false, activityOffset = 0;
      const advanceActivity = async () => {
        activityOffset += 35_000;
        await page.clock.fastForward(35_000);
      };
      let finishFirstObjective;
      let objectiveFailures = 0, replyToGoalMutation, replyToWait, replyToObjective;
      let directoryFailures = 0, goalScope = "goal-revision", nextGoalPage = null;
      let idle = false, auto = false, working = true, selection = {revision: "settings-revision", providerId: "pool", inherited: false,
        defaultProviderId: "", model: "primary-model", reasoningEffort: "high", choices: [{id: "pool", label: "Gateway"}]};
      const currentObjective = "Verify the fixture <img src=x>", otherObjective = "Check retained work";
      const archivedObjective = "Review the completed fixture";
      const firstBlocker = "Waiting for the first fixture review", firstWait = "first operator";
      const secondBlocker = "Waiting for fixture review", secondWait = "operator";
      const first = {id: goalID, status: "active", revision: "1", locked: false, turns: "0", parent: null, replacedBy: null,
        accounting: {tokenBudget: null, tokensUsed: null, activeMs: "42999"}};
      const second = {...first, id: secondID, status: "blocked", parent: goalID,
        accounting: {tokenBudget: "120000", tokensUsed: "0", activeMs: "0"}};
      let rows = [first];
      await page.clock.install();
      await page.route("**/codex/conversations/parity-fixture/**", async route => {
        const request = route.request(), url = new URL(request.url()), method = request.method();
        assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
        const operation = url.pathname.split("/parity-fixture/")[1];
        switch (operation) {
          case "activity": {
            const observedAtMs = Date.now() + activityOffset;
            return route.fulfill({json: {currentState: working ? "working" : "idle", observedAtMs,
              stateSinceMs: observedAtMs, coverageComplete: true, currentTurnId: working ? "d".repeat(32) : ""}});
          }
          case "worker-provider":
            if (method === "GET") {
              providerReads++;
              if (failSelectionRead) { failSelectionRead = false; return route.abort(); }
              if (width === 1100 && providerReads === 1) return route.fulfill({status: 503, json: {code: "provider_unavailable"}});
              return route.fulfill({json: selection});
            }
            operations.push(request.postDataJSON());
            if (cancelSelection) return route.fulfill({json: {operationId: operations.at(-1).operationId, state: "waiting", requested: operations.at(-1)}});
            selection = {...selection, revision: "new-revision", model: "other-model", reasoningEffort: "xhigh"};
            return route.fulfill({json: {operationId: operations.at(-1).operationId, state: "completed", requested: operations.at(-1), applied: selection}});
          case "worker-provider/operation":
            failSelectionRead = true;
            return route.fulfill({json: {operationId: operations.at(-1).operationId, state: "cancelled", requested: operations.at(-1)}});
          case "worker-provider/models":
            modelReads++;
            assert.equal(url.searchParams.get("providerId"), "pool");
            if (width === 360 && modelReads === 1) return route.fulfill({status: 503, json: {code: "provider_unavailable"}});
            return route.fulfill({json: [
              {model: "primary-model", supportedReasoningEfforts: [{reasoningEffort: "high"}]},
              {model: "other-model", supportedReasoningEfforts: [{reasoningEffort: "xhigh"}]},
            ]});
          case "goal-policy":
            policyReads++;
            if (method === "POST") {
              policyChanges.push(request.postDataJSON()); auto = policyChanges.at(-1).enabled;
            }
            return route.fulfill({json: {enabled: auto, idle, pending: false}});
          case "goal":
            assert.equal(url.searchParams.get("view"), "directory");
            if (retireGoals) return route.fulfill({status: 404, json: {code: "conversation_scope_retired"}});
            if (method === "POST") {
              goals.push(request.postDataJSON());
              const {id, action} = goals.at(-1);
              if (replyToGoalMutation) return replyToGoalMutation(route, {id, action});
              rows = rows.map(row => row.id === id ? {...row, status: action === "resume" ? "active" : "paused"} : row);
              goalScope = `goal-after-${action}`;
              return route.fulfill({json: {id, scope: goalScope}});
            }
            reads.push(url.searchParams);
            if (url.searchParams.has("field")) {
              const {scope, id, field} = Object.fromEntries(url.searchParams);
              assert.equal(scope, goalScope);
              if (field !== "objective") {
                assert.ok([goalID, secondID].includes(id));
                assert.ok(["blocker", "wait_for"].includes(field));
                if (field === "wait_for" && replyToWait && id === (rows.length === 2 ? goalID : secondID)) {
                  return replyToWait(route, {scope, id, field});
                }
                const value = field === "blocker" ? id === goalID ? firstBlocker : secondBlocker :
                  id === goalID ? firstWait : secondWait;
                return route.fulfill({json: {scope, id, field, value}});
              }
              if (replyToObjective && id === secondID) {
                const reply = replyToObjective;
                replyToObjective = undefined;
                return reply(route, {scope, id, field});
              }
              if (id === goalID && !finishFirstObjective) {
                await new Promise(resolve => { finishFirstObjective = resolve; });
                await route.fulfill({json: {scope, id, field, value: currentObjective}}).catch(() => {});
                return;
              }
              assert.ok(nextGoalPage !== null || [goalID, secondID, archivedID].includes(id));
              if (objectiveFailures > 0) {
                objectiveFailures--;
                return route.fulfill({status: 503, json: {code: "goal_unavailable", error: "Hidden diagnostic"}});
              }
              const value = id === goalID ? currentObjective : id === secondID ? otherObjective : archivedObjective;
              return route.fulfill({json: {scope, id, field, value}});
            }
            if (directoryFailures > 0) {
              directoryFailures--;
              return route.fulfill({status: 503, json: {code: "goal_unavailable"}});
            }
            const pageGoals = url.searchParams.has("accounting") ? rows : rows.map(({accounting, ...row}) => row);
            return route.fulfill({json: {scope: goalScope, goals: pageGoals, next: nextGoalPage}});
          default:
            return route.fulfill({status: 409, json: {error: "Fixture observation unavailable"}});
        }
      });
      await page.goto(`${baseURL}/parity-fixture/?mode=editable`);
      const pencil = page.locator("#codex-settings-open");
      const summary = page.locator("#codex-settings-summary");
      const hide = () => page.evaluate(() => {
        Object.defineProperty(document, "hidden", {configurable: true, value: true});
        document.dispatchEvent(new Event("visibilitychange"));
      });
      const show = () => page.evaluate(() => {
        delete document.hidden;
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await expect(page.locator("#message-form .composer-controls #codex-settings-open")).toBeEnabled();
      await expect(summary).toHaveText("Gateway · primary-model · high");
      const teamLead = page.locator('#team [data-team-settings-summary="lead"]');
      await expect(teamLead).toHaveText("primary-model · high");
      assert.equal(providerReads, width === 1100 ? 2 : 1);
      assert.equal(modelReads, 0);
      assert.equal(policyReads, 0);
      await page.locator("#codex-settings-open").click();
      const settings = page.getByRole("dialog", {name: "Snajpagent settings"});
      await expect(settings).toBeVisible();
      await settings.getByLabel("Model").selectOption("other-model");
      assert.equal(modelReads, width === 360 ? 2 : 1);
      await settings.getByLabel("Reasoning").selectOption("xhigh");
      await settings.getByRole("button", {name: "Save", exact: true}).click();
      await expect(settings.getByRole("status").last()).toHaveText("Settings change confirmed.");
      assert.deepEqual(operations.map(({operationId, ...body}) => body), [
        {expectedRevision: "settings-revision", providerId: "pool", model: "other-model", reasoningEffort: "xhigh"},
      ]);
      await settings.getByRole("button", {name: "Close settings"}).click();
      await expect(page.locator("#codex-settings-summary")).toHaveText("Gateway · other-model · xhigh");
      await expect(teamLead).toHaveText("other-model · xhigh");
      if (width === 1100) {
        cancelSelection = true;
        await pencil.click();
        await settings.getByLabel("Model").selectOption("primary-model");
        await settings.getByLabel("Reasoning").selectOption("high");
        await settings.getByRole("button", {name: "Save", exact: true}).click();
        await expect(summary).toContainText("Pending");
        await settings.getByRole("button", {name: "Close settings"}).click();
        await page.clock.fastForward(2100);
        await expect(summary).toHaveText("Gateway · other-model · xhigh");
        cancelSelection = false;
      }
      await page.locator("#session-tab-settings").click();
      await page.locator("#settings-tab-automation").click();
      const policy = page.locator("#settings-automation #goal-policy-enabled");
      await expect(policy).toBeVisible();
      await expect(policy).toBeDisabled();
      assert.deepEqual(policyChanges, []);
      idle = true;
      await page.locator("#settings-tab-general").click();
      await page.locator("#settings-tab-automation").click();
      await expect(policy).toBeEnabled();
      await policy.click();
      await expect(policy).toBeChecked();
      assert.deepEqual(policyChanges, [{enabled: true, expectedEnabled: false, expectedPending: false}]);
      await page.locator("#session-tab-codex").click();
      assert.deepEqual(reads, []);
      const strip = page.locator("#message-form #goal-strip");
      const goalDialog = page.getByRole("dialog", {name: "Goals"});
      const entry = goalDialog.locator(".codex-goal-entry");
      const objective = entry.locator("p.goal-text");
      const closeGoals = goalDialog.locator("#goal-close");
      const goalStatus = goalDialog.locator("#goal-status");
      const action = name => entry.getByRole("button", {name, exact: true});
      const draft = goalDialog.locator("#goal-draft"), save = goalDialog.locator("#goal-save");
      const form = goalDialog.locator("#goal-edit-form");
      const cancel = goalDialog.locator("#goal-edit-cancel"), idleHint = goalDialog.locator("#goal-idle-hint");
      const idleMessage = "Wait for the current turn to finish before changing the goal.";
      const bothBlocked = [{...second, id: goalID, parent: null}, second];
      const expectBothFields = async () => {
        await expect(objective).toHaveText([currentObjective, otherObjective]);
        await expect(entry.first().getByText(firstBlocker, {exact: true})).toBeVisible();
        await expect(entry.first().getByText(firstWait, {exact: true})).toBeVisible();
        await expect(entry.last().getByText(secondBlocker, {exact: true})).toBeVisible();
        await expect(entry.last().getByText(secondWait, {exact: true})).toBeVisible();
      };
      await strip.click();
      await expect(entry).toHaveCount(1);
      await expect(entry.locator("dd:visible")).toHaveText([
        "Active", "Token usage unknown", "No goal token budget", "42 seconds",
      ]);
      await expect(objective).toHaveText("Loading objective…");
      await expect.poll(() => reads.length).toBe(2);
      assert.deepEqual(Object.fromEntries(reads[0]), {view: "directory", accounting: "true"});
      assert.equal(reads[1].get("id"), goalID);
      await expect(entry.getByRole("heading", {name: "Goal 1"})).toBeVisible();
      await expect(goalDialog.getByRole("combobox", {name: "Goal", exact: true})).toHaveCount(0);
      finishFirstObjective();
      await expect(objective).toHaveText(currentObjective);
      await expect(objective.locator("img")).toHaveCount(0);
      await hide();
      await expect(goalDialog).toBeHidden();
      await expect(goalDialog.getByText(currentObjective, {exact: true})).toHaveCount(0);
      await show();

      // Keep finished rows behind the existing history affordance, without
      // issuing their field requests or scanning a later page on open.
      rows = [first, ...Array.from({length: 63}, (_, index) => ({
        ...first, id: (index + 3).toString(16).padStart(32, "0"), status: "completed",
      }))];
      nextGoalPage = "more-goals";
      const beforePage = reads.length;
      await strip.click();
      await expect(goalDialog.getByText(currentObjective, {exact: true})).toBeVisible();
      await expect(goalDialog.getByText(archivedObjective, {exact: true})).toHaveCount(0);
      await expect(goalDialog.getByText("Goal history", {exact: true})).toBeVisible();
      await expect(goalDialog.getByRole("button", {name: "Next", exact: true})).toBeVisible();
      assert.deepEqual(reads.slice(beforePage).map(query => query.get("id")), [null, goalID]);
      assert.equal(reads.slice(beforePage).some(query => query.has("cursor")), false);
      await closeGoals.click();

      rows = [second];
      nextGoalPage = null;
      await strip.click();
      await expect(objective).toHaveText(otherObjective);
      await expect(entry.getByText("Waiting for fixture review", {exact: true})).toBeVisible();
      await expect(entry.getByText("operator", {exact: true})).toBeVisible();
      await expect(action("Resume")).toBeDisabled();
      await expect(action("Edit")).toBeDisabled();
      await expect(action("Clear")).toBeDisabled();
      await action("Resume").dispatchEvent("click");
      await action("Edit").dispatchEvent("click");
      await expect(form).toBeHidden();
      assert.deepEqual(goals, []);

      working = false;
      await advanceActivity();
      await expect(action("Resume")).toBeEnabled();
      // A stale local observation can permit the button while the server
      // still knows the lead is busy. One POST, one refusal and no replay.
      const refusedScope = goalScope;
      replyToGoalMutation = route => route.fulfill({status: 409, json: {code: "goal_busy"}});
      await action("Resume").click();
      await expect(goalStatus).toContainText("Wait for the current turn");
      await expect(entry.getByText("Blocked", {exact: true})).toBeVisible();
      assert.deepEqual(goals, [{action: "resume", id: secondID, scope: refusedScope}]);
      replyToGoalMutation = undefined;

      await expect(action("Edit")).toBeEnabled();
      objectiveFailures = 1;
      await action("Edit").click();
      await expect(goalStatus).toHaveText("Couldn’t load the objective for editing.");
      await expect(form).toBeHidden();
      await action("Edit").click();
      await draft.fill("Keep this fixture draft");
      await goalDialog.locator("#goal-budget-mode").selectOption("custom");
      const draftBudget = goalDialog.locator("#goal-budget-draft");
      await draftBudget.fill("140000");
      await expect(save).toBeEnabled();
      assert.equal(await save.evaluate(button => {
        const dialog = button.closest("dialog");
        const scrollport = dialog.querySelector(".codex-goal-scrollport");
        return button.form === dialog.querySelector("#goal-edit-form") &&
          scrollport.contains(button.form) && !scrollport.contains(button) &&
          scrollport.getBoundingClientRect().bottom <= button.parentElement.getBoundingClientRect().top + 1;
      }), true);

      working = true;
      await advanceActivity();
      await expect(save).toBeDisabled();
      await form.evaluate(form => form.requestSubmit());
      await expect(draft).toHaveValue("Keep this fixture draft");
      assert.equal(goals.length, 1);
      working = false;
      await advanceActivity();
      await expect(save).toBeEnabled();
      await expect(idleHint).toBeHidden();

      const editScope = goalScope, beforeEdit = reads.length;
      replyToGoalMutation = route => {
        goalScope = "new-edit-base";
        rows = bothBlocked;
        directoryFailures = 2;
        return route.fulfill({status: 409, json: {code: "goal_stale"}});
      };
      await save.click();
      await expect(goalStatus).toContainText("changed");
      await expect(draft).toHaveValue("Keep this fixture draft");
      await expect(draftBudget).toHaveValue("140000");
      await expect(save).toBeDisabled();
      await form.evaluate(form => form.requestSubmit());
      assert.equal(goals.length, 2);
      assert.deepEqual(reads.slice(beforeEdit).map(query => query.get("id")), [null, null]);
      assert.deepEqual(goals.at(-1), {
        action: "edit", id: secondID, scope: editScope, objective: "Keep this fixture draft", tokenBudget: 140000,
      });
      // Retry the same draft after the automatic refresh failed. Optional
      // reads must resume after the exact Edit GET settles or is cancelled.
      let retryProof, retryFinished = false;
      const retryRelease = Promise.withResolvers();
      replyToObjective = async (route, proof) => {
        retryProof = proof;
        const value = await retryRelease.promise;
        await route.fulfill({json: {...proof, value}}).catch(() => {});
        retryFinished = true;
      };
      const beforeRetry = reads.length;
      try {
        await action("Edit").click();
        await expect.poll(() => reads.length).toBe(beforeRetry + 2);
        await expect.poll(() => retryProof).toEqual({scope: "new-edit-base", id: secondID, field: "objective"});
        await expect(goalStatus).toHaveText("Loading field…");
        await expect(draft).toHaveValue("Keep this fixture draft");
        await expect(draftBudget).toHaveValue("140000");
        await expect(save).toBeDisabled();
        if (width === 1100) {
          retryRelease.resolve(otherObjective);
          await expect(save).toBeEnabled();
          await expect(draft).toHaveValue("Keep this fixture draft");
          await expect(draftBudget).toHaveValue("140000");
          await cancel.click();
        } else {
          await cancel.tap();
          retryRelease.resolve("Cancelled retry must not paint");
        }
        await expect(form).toBeHidden();
        await entry.last().getByRole("heading").scrollIntoViewIfNeeded();
        await expectBothFields();
        await expect.poll(() => retryFinished).toBe(true);
        await expect(draft).toHaveValue("");
        await expect(goalDialog.getByText("Cancelled retry must not paint", {exact: true})).toHaveCount(0);
        const freshReads = reads.slice(beforeRetry);
        assert.equal(freshReads.filter(query => !query.has("field")).length, 1);
        assert.equal(freshReads.length, width === 1100 ? 7 : 8);
        assert.ok(freshReads.slice(1).every(query => query.get("scope") === "new-edit-base"));
        assert.equal(goals.length, 2);
      } finally {
        retryRelease.resolve(otherObjective);
      }
      replyToGoalMutation = undefined;

      // A stale sibling field must still invalidate a held ordinary Edit.
      await closeGoals.click();
      let siblingProof, heldEditProof, heldEditFinished = false;
      const siblingRelease = Promise.withResolvers(), editRelease = Promise.withResolvers();
      replyToWait = async (route, proof) => {
        if (proof.scope !== "new-edit-base") return route.fulfill({json: {...proof, value: firstWait}});
        siblingProof = proof;
        await siblingRelease.promise;
        await route.fulfill({status: 409, json: {code: "goal_stale"}}).catch(() => {});
      };
      try {
        await strip.click();
        await entry.last().getByRole("heading").scrollIntoViewIfNeeded();
        await expect(objective).toHaveText([currentObjective, otherObjective]);
        await expect.poll(() => siblingProof).toEqual({scope: "new-edit-base", id: goalID, field: "wait_for"});
        replyToObjective = async (route, proof) => {
          heldEditProof = proof;
          await editRelease.promise;
          await route.fulfill({json: {...proof, value: "Stale Edit must not paint"}}).catch(() => {});
          heldEditFinished = true;
        };
        await entry.last().getByRole("button", {name: "Edit", exact: true}).click();
        await expect(goalStatus).toHaveText("Loading field…");
        await expect.poll(() => heldEditProof).toEqual({scope: "new-edit-base", id: secondID, field: "objective"});
        const beforeSibling = reads.length;
        goalScope = "new-sibling-base";
        siblingRelease.resolve();
        await expectBothFields();
        editRelease.resolve();
        await expect.poll(() => heldEditFinished).toBe(true);
        await expect(form).toBeHidden();
        await expect(draft).toHaveValue("");
        await expect(goalDialog.getByText("Stale Edit must not paint", {exact: true})).toHaveCount(0);
        assert.equal(reads.slice(beforeSibling).filter(query => !query.has("field")).length, 1);
        assert.equal(goals.length, 2);
      } finally {
        siblingRelease.resolve();
        editRelease.resolve();
      }

      // Closing and reopening still preserves the draft but cannot silently
      // rebind it to a new edit base.
      await entry.last().getByRole("button", {name: "Edit", exact: true}).click();
      await draft.fill("Retained after close");
      await closeGoals.click();
      await strip.click();
      await expect(draft).toHaveValue("Retained after close");
      await expect(save).toBeDisabled();
      await cancel.click();
      await expect(draft).toHaveValue("");
      assert.equal(goals.length, 2);

      await closeGoals.click();
      rows = [second];
      let waitStarted = false;
      const waitRelease = Promise.withResolvers();
      const waitFinished = Promise.withResolvers();
      replyToWait = async (route, proof) => {
        waitStarted = true;
        await waitRelease.promise;
        try { await route.fulfill({json: {...proof, value: "Late optional field after hiding"}}); }
        catch { /* The browser may cancel a withdrawn request. */ }
        finally { waitFinished.resolve(); }
      };
      try {
        await strip.click();
        await expect(objective).toHaveText(otherObjective);
        await expect.poll(() => waitStarted).toBe(true);
        await hide();
        await expect(goalDialog).toBeHidden();
      } finally {
        waitRelease.resolve();
      }
      await waitFinished.promise;
      await expect(goalDialog.getByText("Late optional field after hiding", {exact: true})).toHaveCount(0);
      replyToWait = undefined;
      await show();
      rows = [];
      directoryFailures = 2;
      await strip.click();
      await expect(goalStatus).toHaveText("Couldn’t load the goal.");
      await expect(entry).toHaveCount(0);
      await closeGoals.click();
      await strip.click();
      await expect(goalStatus).toHaveText("No goal set");
      await expect(entry).toHaveCount(0);
      const setGoal = goalDialog.getByRole("button", {name: "Set goal", exact: true});
      await expect(setGoal).toBeEnabled();
      working = true;
      const beforeEmptyActivity = reads.length;
      await advanceActivity();
      await expect(setGoal).toBeDisabled();
      await expect(idleHint).toHaveText(idleMessage);
      await expect(idleHint).toBeVisible();
      await setGoal.dispatchEvent("click");
      await expect(form).toBeHidden();
      working = false;
      await advanceActivity();
      await expect(setGoal).toBeEnabled();
      await expect(idleHint).toBeHidden();
      assert.equal(reads.length, beforeEmptyActivity);
      await setGoal.click();
      await draft.fill("Fixture goal draft");
      await expect(save).toBeEnabled();
      working = true;
      await advanceActivity();
      await expect(save).toBeDisabled();
      await expect(idleHint).toHaveText(idleMessage);
      await expect(idleHint).toBeVisible();
      await expect(goalDialog.locator(":scope > #goal-idle-hint + .dialog-actions")).toContainText("Save");
      await form.evaluate(form => form.requestSubmit());
      await expect(draft).toHaveValue("Fixture goal draft");
      working = false;
      await advanceActivity();
      await expect(save).toBeEnabled();
      await expect(idleHint).toBeHidden();
      assert.equal(reads.length, beforeEmptyActivity);
      assert.equal(goals.length, 2);
      await cancel.click();
      await closeGoals.click();
      console.log(JSON.stringify({check: "Protected Edit recovery and Activity", width, retry: width === 1100 ? "settled" : "cancelled"}));

      const beforeHide = providerReads;
      const goalHeight = await strip.evaluate(node => node.offsetHeight);
      assert.ok(goalHeight > 0);
      await hide();
      await expect(pencil).toBeDisabled();
      assert.equal(await strip.evaluate(node => node.offsetHeight), goalHeight);
      await show();
      assert.equal(await strip.evaluate(node => node.offsetHeight), goalHeight);
      await expect(pencil).toBeEnabled();
      await expect(summary).toHaveText("Gateway · other-model · xhigh");
      await expect.poll(() => providerReads).toBe(beforeHide + 1);
      retireGoals = true;
      await strip.click();
      await expect(pencil).toBeDisabled();
      await expect(summary).toHaveText("Settings unavailable");
      const readCount = providerReads;
      await hide();
      await show();
      await expect(pencil).toBeDisabled();
      await expect(summary).toHaveText("Settings unavailable");
      assert.equal(providerReads, readCount);
      retireGoals = false;

      rows = [second];
      await page.goto(`${baseURL}/parity-fixture/?mode=readonly`);
      await strip.click();
      await expect(entry.getByText("Blocked", {exact: true})).toBeVisible();
      await expect(goalDialog.getByText("You can view goals, but you can’t change them.", {exact: true})).toBeVisible();
      await expect(action("Resume")).toHaveCount(0);
      await expect(goalDialog.locator("#goal-idle-hint")).toBeHidden();
      assert.equal(goals.length, 2);
      await closeGoals.click();
      await expect(summary).toHaveText("fixed-model · high");
      await hide();
      await expect(pencil).toBeDisabled();
      await show();
      await expect(pencil).toBeEnabled();
      await expect(summary).toHaveText("fixed-model · high");
      await pencil.click();
      await expect(settings.getByLabel("Model")).toBeDisabled();
      await expect(settings.getByLabel("Model")).toHaveValue("fixed-model");
      await expect(settings.getByLabel("Reasoning")).toHaveValue("high");
      await expect(settings.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
      await page.close();
    }
  } finally { await browser.close(); }
});

test("protected Goals expanded rows use fresh Activity and the addressed Resume", {
  skip: !baseURL || !process.env.PORTAL_PROTECTED_GOAL_FIXTURE,
}, async () => {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    await checkExpandedGoalLayout(browser, expect, {width: 1100, height: 900});
    await checkExpandedGoalLayout(browser, expect, {width: 360, height: 760});
  } finally { await browser.close(); }
});

async function checkExpandedGoalLayout(browser, expect, viewport) {
  const mobile = viewport.width === 360;
  const page = await browser.newPage({ignoreHTTPSErrors: true, viewport, hasTouch: mobile});
  page.setDefaultTimeout(5000);
  const scope = "fixture-two-goals", updated = "fixture-two-goals-resumed";
  const first = "1".repeat(32), second = "2".repeat(32), threadId = "3".repeat(32);
  const binding = "a".repeat(64), nativeTurn = "d".repeat(32);
  const objective = new Map([
    [first, "First fixture objective. " + "Keep this literal <b> text wrapped. ".repeat(65)],
    [second, "Second fixture objective. " + "Make the actionable text and the reason visible. ".repeat(60)],
  ]);
  const set = (id, status = "blocked", revision = "1") => ({
    id, status, revision, locked: false, turns: "0", parent: null, replacedBy: null,
    accounting: {tokenBudget: "120000", tokensUsed: "10", activeMs: "42000"},
  });
  const firstPage = [set(first), set(second)];
  const nextPage = [set(second, "active", "2"), set(first)];
  const fieldRequests = [], pages = [], posts = [];
  const firstBlocker = "Fixture review stopped the first goal.\n" +
    "Keep this literal <b> text wrapped. ".repeat(35) + "unbroken".repeat(20);
  const secondBlocker = "Fixture review stopped the second goal. " + "The full second reason stays readable. ".repeat(35);
  const waitFor = "Wait for the operator’s fixture decision. " + "Keep the whole waiting note. ".repeat(35);
  const held = new Map();
  const postReply = Promise.withResolvers(), pageReply = Promise.withResolvers();
  const activityHold = Promise.withResolvers();
  let resumed = false, activity = "working", activityReads = 0, idleReplies = 0;
  const clockStart = new Date();
  const busyHint = "The lead is working. You can resume this goal when the turn ends.";
  const dialog = page.getByRole("dialog", {name: "Goals"});
  const body = dialog.locator(".codex-goal-scrollport");
  const close = dialog.getByRole("button", {name: "Close", exact: true});
  const entries = dialog.locator(".codex-goal-entries .codex-goal-entry");
  const resume = dialog.getByRole("button", {name: "Resume", exact: true});
  const fieldKey = (id, field) => `${id}/${field}`;
  const release = async (id, field, value) => {
    const key = fieldKey(id, field);
    await expect.poll(() => held.has(key)).toBe(true);
    held.get(key).resolve(value);
  };
  const literal = text => dialog.getByText(text, {exact: true});
  const visibleExact = text => expect(literal(text)).toBeVisible();
  const blocker = entries.locator(".codex-goal-entry-details > div")
    .filter({has: page.getByText("Blocker", {exact: true})}).locator("dd");
  const fullReason = async (reason, text) => {
    await expect(reason).toBeVisible();
    assert.equal(await reason.textContent(), text);
    const layout = await reason.evaluate(node => ({
      height: node.clientHeight,
      fits: node.scrollHeight <= node.clientHeight + 1 && node.scrollWidth <= node.clientWidth + 1,
      literal: node.childElementCount === 0,
    }));
    assert.ok(layout.fits, "the entire Blocker fits without internal scrolling");
    assert.ok(layout.literal, "the Blocker remains literal text");
    return layout.height;
  };
  const inBody = (locator, whole = true) => expect.poll(() => locator.evaluate((node, whole) => {
    const body = node.closest(".codex-goal-scrollport").getBoundingClientRect();
    const rect = node.getBoundingClientRect();
    const text = document.createRange();
    text.setStart(node.firstChild, 0);
    text.setEnd(node.firstChild, 1);
    const line = whole ? rect : text.getBoundingClientRect();
    const center = document.elementFromPoint((line.left + line.right) / 2, (line.top + line.bottom) / 2);
    return line.top >= body.top - 1 && line.bottom <= body.bottom + 1 && node.contains(center);
  }, whole)).toBe(true);
  const footerIsSeparate = () => expect.poll(() => close.evaluate(button => {
    const dialog = button.closest("dialog");
    const body = dialog.querySelector(".codex-goal-scrollport");
    const footer = button.parentElement.getBoundingClientRect();
    const rect = button.getBoundingClientRect();
    return !body.contains(button) && body.getBoundingClientRect().bottom <= footer.top + 1 &&
      dialog.scrollTop === 0 && body.scrollWidth <= body.clientWidth + 1 &&
      button.contains(document.elementFromPoint((rect.left + rect.right) / 2, (rect.top + rect.bottom) / 2));
  })).toBe(true);
  try {
    await page.clock.install({time: clockStart});
    await page.route("**/codex/conversations/parity-fixture/**", async route => {
      const request = route.request(), url = new URL(request.url());
      const lane = url.pathname.split("/parity-fixture/")[1];
      assert.equal(request.headers()["x-workspace-conversation-scope"], binding);
      if (lane === "activity") {
        activityReads++;
        if (activity === "held") await activityHold.promise;
        const state = activity, observedAtMs = await page.evaluate(() => Date.now());
        if (state === "idle") idleReplies++;
        return route.fulfill({json: {threadId, currentState: state, observedAtMs, stateSinceMs: observedAtMs,
          coverageComplete: true, currentTurnId: state === "working" ? nativeTurn : ""}});
      }
      if (lane === "thread/page") {
        return route.fulfill({json: {threadId, status: "idle", entries: [], hasOlder: false, olderCursor: null}});
      }
      if (lane === "queue") return route.fulfill({json: []});
      if (lane !== "goal") return route.fulfill({status: 409, json: {}});
      const query = Object.fromEntries(url.searchParams);
      assert.equal(query.view, "directory");
      if (request.method() === "POST") {
        posts.push(request.postDataJSON());
        await postReply.promise;
        resumed = true;
        return route.fulfill({json: {id: second, scope: updated}});
      }
      assert.equal(request.method(), "GET");
      if (!query.field) {
        pages.push(query);
        if (resumed) await pageReply.promise;
        const result = {scope: resumed ? updated : scope, goals: resumed ? nextPage : firstPage, next: null};
        return route.fulfill({json: query.objective === "auto" ? {...result, objective: null} : result});
      }
      const {id, field} = query;
      assert.deepEqual(query, {view: "directory", scope: resumed ? updated : scope, id, field});
      assert.ok(objective.has(id));
      assert.ok(["objective", "blocker", "wait_for"].includes(field));
      fieldRequests.push(query);
      if (resumed) return route.fulfill({json: {scope: updated, id, field,
        value: field === "objective" ? objective.get(id) : field === "blocker" ? firstBlocker : null}});
      const key = fieldKey(id, field), response = Promise.withResolvers();
      assert.ok(!held.has(key), "duplicate request before mutation");
      held.set(key, response);
      const value = await response.promise;
      // Writes cancel current field transports. A handler that has already
      // started may still attempt to complete its old response.
      try { await route.fulfill({json: {scope, id, field, value}}); }
      catch (error) { if (!posts.length) throw error; }
    });
    await page.goto(`${baseURL}/parity-fixture/?mode=combined`);
    await expect(page.locator("#codex-work-label")).toHaveText("Working");
    await page.locator("#goal-strip").click();
    await expect(resume).toHaveCount(2);
    await expect(resume.first()).toBeDisabled();
    await expect(resume.last()).toBeDisabled();
    await expect(dialog.getByText(busyHint, {exact: true})).toHaveCount(2);
    await expect(dialog.locator("#goal-idle-hint")).toBeHidden();
    await footerIsSeparate();
    await resume.first().dispatchEvent("click");
    await resume.last().dispatchEvent("click");
    assert.deepEqual(posts, []);
    await expect.poll(() => fieldRequests.length).toBe(2);
    assert.deepEqual(pages, [{view: "directory", accounting: "true", objective: "auto"}]);
    assert.deepEqual(fieldRequests.map(({id, field}) => fieldKey(id, field)).sort(),
      [fieldKey(first, "objective"), fieldKey(second, "objective")]);

    await release(second, "objective", objective.get(second));
    await visibleExact(objective.get(second));
    await expect(dialog.getByText(objective.get(first), {exact: true})).toHaveCount(0);
    await release(first, "objective", objective.get(first));
    await visibleExact(objective.get(first));
    await expect(dialog.locator(".codex-goal-entry .goal-text b")).toHaveCount(0);
    const firstText = literal(objective.get(first));
    assert.equal(await firstText.evaluate(node => node.scrollHeight > node.clientHeight), true);
    if (mobile) {
      await inBody(resume.first());
      await entries.last().getByRole("heading", {name: "Goal 2"}).scrollIntoViewIfNeeded();
    }
    await expect.poll(() => fieldRequests.length).toBe(4);
    assert.deepEqual(fieldRequests.slice(2).map(({id, field}) => fieldKey(id, field)).sort(),
      [fieldKey(first, "blocker"), fieldKey(second, "blocker")]);
    const loadingHeight = await blocker.first().evaluate(node => node.clientHeight);
    await release(second, "blocker", secondBlocker);
    await expect(blocker.last()).toHaveText(secondBlocker);
    await fullReason(blocker.last(), secondBlocker);
    await release(first, "blocker", firstBlocker);
    await expect(blocker.first()).toHaveText(firstBlocker);
    const firstHeight = await fullReason(blocker.first(), firstBlocker);
    assert.ok(firstHeight > loadingHeight, "the Blocker grows when its read settles");
    // A taller first row can move the second row outside the scrollport.
    await entries.last().getByRole("heading", {name: "Goal 2"}).scrollIntoViewIfNeeded();
    await expect.poll(() => fieldRequests.length).toBe(6);
    const waiting = dialog.locator("dt:visible").filter({hasText: /^Waiting for$/});
    await expect(waiting).toHaveCount(2);
    await release(first, "wait_for", null);
    await expect(waiting).toHaveCount(1);
    if (!mobile) {
      await release(second, "wait_for", waitFor);
      await visibleExact(waitFor);
      assert.ok(await literal(waitFor).evaluate(node => node.scrollHeight > node.clientHeight));
    }
    await blocker.first().focus();
    await page.setViewportSize({width: mobile ? 1100 : 360, height: viewport.height});
    const resizedHeight = await fullReason(blocker.first(), firstBlocker);
    assert.ok(mobile ? resizedHeight < firstHeight : resizedHeight > firstHeight,
      "wrapped Blocker height follows the available width");
    await expect(blocker.first()).toBeFocused();
    await footerIsSeparate();
    await page.setViewportSize(viewport);
    assert.equal(await fullReason(blocker.first(), firstBlocker), firstHeight);
    await body.evaluate(node => { node.scrollTop = 0; });

    // Block a refresh while the old Working sample expires. On mobile the
    // second optional field stays pending through all three Activity states.
    activity = "held";
    const beforeHeld = activityReads;
    await page.clock.fastForward(16_000);
    await expect.poll(() => activityReads).toBeGreaterThan(beforeHeld);
    await expect(resume.first()).toBeEnabled();
    await expect(resume.last()).toBeEnabled();
    await expect(dialog.getByText(busyHint, {exact: true})).toHaveCount(0);
    activity = "working";
    activityHold.resolve();
    await expect(resume.first()).toBeDisabled();
    await expect(resume.last()).toBeDisabled();
    await expect(dialog.getByText(busyHint, {exact: true})).toHaveCount(2);
    activity = "idle";
    await page.clock.fastForward(10_000);
    await expect.poll(() => idleReplies).toBeGreaterThan(0);
    await expect(resume.first()).toBeEnabled();
    await expect(resume.last()).toBeEnabled();
    await expect(dialog.getByText(busyHint, {exact: true})).toHaveCount(0);
    assert.equal(pages.length, 1, "Activity changes must leave the open goal page in place");

    for (const entry of await entries.all()) {
      await expect(entry.locator(".codex-goal-entry-summary").getByRole("button", {name: "Resume"})).toBeEnabled();
      await expect(entry.locator(".codex-goal-entry-details").getByText("Blocker", {exact: true})).toBeVisible();
      await expect(entry.locator(".codex-goal-entry-accounting dt")).toHaveText(["Token usage", "Token budget", "Time spent"]);
      assert.equal(await entry.evaluate(node => {
        const summary = node.querySelector(".codex-goal-entry-summary");
        const reasons = node.querySelector(".codex-goal-entry-details");
        const accounting = node.querySelector(".codex-goal-entry-accounting");
        return !!(summary.compareDocumentPosition(reasons) & Node.DOCUMENT_POSITION_FOLLOWING) &&
          !!(reasons.compareDocumentPosition(accounting) & Node.DOCUMENT_POSITION_FOLLOWING) &&
          summary.getBoundingClientRect().bottom <= reasons.getBoundingClientRect().top + 1 &&
          reasons.getBoundingClientRect().bottom <= accounting.getBoundingClientRect().top + 1;
      }), true);
    }
    if (!mobile) {
      assert.equal(await body.evaluate(node => node.scrollTop), 0);
      await inBody(resume.first());
      await inBody(blocker.first(), false);
    }
    const scrollRange = await body.evaluate(node => node.scrollHeight - node.clientHeight);
    if (mobile) assert.ok(scrollRange > 0, "mobile Goals must have a scrollable body");
    for (const fraction of [0, 0.5, 1]) {
      const offset = Math.round(fraction * scrollRange);
      const actual = await body.evaluate((node, offset) => {
        node.scrollTop = offset;
        return node.scrollTop;
      }, offset);
      assert.ok(Math.abs(actual - offset) <= 1);
      await footerIsSeparate();
    }
    await body.evaluate(node => { node.scrollTop = 0; });
    await firstText.focus();
    await expect(firstText).toBeFocused();
    await inBody(firstText);
    await firstText.press("ArrowDown");
    await expect.poll(() => firstText.evaluate(node => node.scrollTop)).toBeGreaterThan(0);
    await page.keyboard.press("Tab");
    await expect(resume.first()).toBeFocused();
    await inBody(resume.first());

    const secondReason = blocker.last();
    await secondReason.focus();
    await expect(secondReason).toBeFocused();
    await fullReason(secondReason, secondBlocker);
    await footerIsSeparate();
    await resume.last().focus();
    await inBody(resume.last());
    if (mobile) await resume.last().tap();
    else await page.keyboard.press("Enter");
    await expect.poll(() => posts).toEqual([{action: "resume", id: second, scope}]);
    await resume.first().dispatchEvent("click");
    await resume.last().dispatchEvent("click");
    if (mobile) await release(second, "wait_for", "Late value from before Resume");
    postReply.resolve();
    await expect(dialog.getByText(/Resume accepted/)).toBeVisible();
    await expect.poll(() => pages.length).toBe(2);
    await expect(dialog.getByText("Goal resumed.", {exact: true})).toHaveCount(0);
    pageReply.resolve();
    await expect(dialog.getByText("Goal resumed.", {exact: true})).toBeVisible();
    const statusRows = dialog.locator(".codex-goal-entries .codex-goal-entry");
    await expect(statusRows.first().getByText(objective.get(second), {exact: true})).toBeVisible();
    await expect(statusRows.first().getByText("Active", {exact: true})).toBeVisible();
    await expect(statusRows.last().getByText("Blocked", {exact: true})).toBeVisible();
    await expect(dialog.getByText("Late value from before Resume", {exact: true})).toHaveCount(0);
    await expect(resume).toHaveCount(1);
    assert.deepEqual(posts, [{action: "resume", id: second, scope}]);
    assert.ok(fieldRequests.filter(request => request.scope === scope).length <= 6);
    assert.ok(pages.every(request => !Object.hasOwn(request, "cursor")));
    assert.equal(await dialog.evaluate(node => node.scrollWidth > node.clientWidth), false);
    await footerIsSeparate();
    console.log(JSON.stringify({check: "Goals scroll body", viewport, requestsBeforeResume:
      fieldRequests.filter(request => request.scope === scope).length, resumePOSTs: posts.length}));
    await close.click();
    await expect(dialog).toBeHidden();
  } finally {
    activityHold.resolve();
    postReply.resolve();
    pageReply.resolve();
    for (const response of held.values()) response.resolve(null);
    await page.close();
  }
}

test("protected Goals open using one authorized read", {skip: !baseURL || !process.env.PORTAL_PROTECTED_GOAL_FIXTURE}, async () => {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  const id = "1".repeat(32), threadId = "2".repeat(32), binding = "a".repeat(64), scope = "fixture_goal_scope";
  const wording = "Verify the fixture result";
  const objective = {scope, id, field: "objective", value: wording};
  const pageResult = {scope, next: null, goals: [{id, status: "paused", revision: "1", locked: false, turns: "0",
    parent: null, replacedBy: null, accounting: {tokenBudget: null, tokensUsed: "0", activeMs: "0"}}]};
  try {
    for (let round = 0; round < 3; round++) {
      const modes = round % 2 === 0 ? ["combined", "editable"] : ["editable", "combined"];
      if (round === 0) modes.push("abort", "abort-denied", "abort-stale");
      for (const mode of modes) {
        const combined = mode !== "editable", interrupted = mode.startsWith("abort");
        const page = await browser.newPage({ignoreHTTPSErrors: true});
        const reads = [], background = new Set();
        let transportFailed = false;
        if (interrupted) page.on("requestfailed", request => {
          if (new URL(request.url()).searchParams.get("objective") === "auto") transportFailed = true;
        });
        // Keep the stock lanes in flight in both modes while measuring the
        // dialog. Goals must paint independently of those requests.
        const stock = Promise.withResolvers();
        try {
          await page.addInitScript(expected => {
            document.addEventListener("click", event => {
              if (event.isTrusted && event.target.closest("#goal-strip")) window.openedGoalAt = performance.now();
            }, true);
            new MutationObserver(() => {
              const node = document.querySelector("#goal-dialog[open] .codex-goal-entry p.goal-text");
              if (window.openedGoalAt === undefined || node?.textContent !== expected || !node.checkVisibility()) return;
              const start = window.openedGoalAt;
              window.openedGoalAt = undefined;
              requestAnimationFrame(() => { window.goalPaintMs = performance.now() - start; });
            }).observe(document, {subtree: true, attributes: true, childList: true});
          }, wording);
          await page.route("**/codex/conversations/parity-fixture/**", async route => {
            const request = route.request(), url = new URL(request.url());
            assert.equal(request.method(), "GET");
            assert.equal(request.headers()["x-workspace-conversation-scope"], binding);
            const lane = url.pathname.split("/parity-fixture/")[1];
            switch (lane) {
              case "thread/page":
                background.add(lane);
                await stock.promise;
                return route.fulfill({json: {threadId, status: "idle", entries: [], hasOlder: false, olderCursor: null}});
              case "activity": {
                background.add(lane);
                await stock.promise;
                const now = Date.now();
                return route.fulfill({json: {threadId, currentState: "idle", observedAtMs: now, stateSinceMs: now}});
              }
              case "queue":
                background.add(lane);
                await stock.promise;
                return route.fulfill({json: []});
              case "goal": {
                const query = Object.fromEntries(url.searchParams);
                reads.push(query);
                if (interrupted) {
                  if (reads.length === 1) {
                    assert.deepEqual(query, {view: "directory", accounting: "true", objective: "auto"});
                    return route.continue();
                  }
                  assert.deepEqual(query, {view: "directory", accounting: "true"});
                  if (mode === "abort-denied") return route.fulfill({status: 403, json: {code: "denied"}});
                  if (mode === "abort-stale") return route.fulfill({status: 409, json: {code: "goal_stale"}});
                  return route.fulfill({json: {...pageResult, goals: [{...pageResult.goals[0], status: "blocked"}]}});
                }
                if (query.field) {
                  assert.deepEqual(query, {view: "directory", scope, id, field: "objective"});
                  return route.fulfill({json: objective});
                }
                assert.deepEqual(query, combined ? {view: "directory", accounting: "true", objective: "auto"} :
                  {view: "directory", accounting: "true"});
                return route.fulfill({json: combined ? {...pageResult, objective} : pageResult});
              }
              default:
                return route.fulfill({status: 409, json: {}});
            }
          });
          await page.goto(`${baseURL}/parity-fixture/?mode=${combined ? "combined" : "editable"}`);
          await expect.poll(() => [...background].sort()).toEqual(["activity", "queue", "thread/page"]);
          const entries = page.locator("#goal-dialog .codex-goal-entry");
          if (interrupted) {
            await page.locator("#goal-strip").click();
            await expect.poll(() => transportFailed).toBe(true);
            await expect.poll(() => reads.length).toBe(2);
            if (mode === "abort-denied") await expect(page.locator("#goal-dialog")).toBeHidden();
            else if (mode === "abort-stale") {
              await expect(page.locator("#goal-status")).toHaveText("Couldn’t load the current goal.");
              await expect(entries.getByRole("button", {name: "Resume", exact: true})).toHaveCount(0);
            } else {
              await expect(entries.getByText("Blocked", {exact: true})).toBeVisible();
              await expect(entries.getByText("0 tokens used", {exact: true})).toBeVisible();
              await expect(entries.getByRole("button", {name: "Resume", exact: true})).toBeEnabled();
            }
            await expect(entries.locator("p.goal-text")).toBeHidden();
            assert.equal(reads.length, 2);
            continue;
          }
          for (const opening of ["first", "return"]) {
            const before = reads.length;
            await page.evaluate(() => { window.goalPaintMs = undefined; });
            await page.locator("#goal-strip").click();
            await expect(entries.locator("p.goal-text")).toHaveText(wording);
            await expect(entries.getByText("Paused", {exact: true})).toBeVisible();
            const paint = await page.waitForFunction(() => window.goalPaintMs, null, {timeout: 5000});
            assert.equal(reads.length - before, combined ? 1 : 2);
            console.log(JSON.stringify({check: "Goals first objective paint", round: round + 1, opening, combined,
              requests: reads.length - before, ms: await paint.jsonValue()}));
            await paint.dispose();
            await page.locator("#goal-close").click();
            await expect(page.locator("#goal-dialog")).toBeHidden();
          }
        } finally {
          stock.resolve();
          await page.unrouteAll({behavior: "wait"});
          await page.close();
        }
      }
    }
  } finally {
    await browser.close();
  }
});
