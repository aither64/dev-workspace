const statusLabels = {
  active: "Active", paused: "Paused", blocked: "Blocked", complete: "Complete",
  usageLimited: "Usage limit reached", budgetLimited: "Goal budget reached",
};

export const validGoalSnapshot = value => Boolean(value && typeof value.threadId === "string" && value.threadId &&
  (value.goal === null || value.goal && value.goal.threadId === value.threadId &&
    typeof value.goal.objective === "string" && value.goal.objective.trim() &&
    Object.hasOwn(statusLabels, value.goal.status) &&
    (value.goal.tokenBudget === null || Number.isSafeInteger(value.goal.tokenBudget) && value.goal.tokenBudget > 0) &&
    ["tokensUsed", "timeUsedSeconds", "createdAt", "updatedAt"].every(key =>
      Number.isFinite(value.goal[key]) && value.goal[key] >= 0)));

export const sameGoalIntent = (a, b) => a && b && ["threadId", "objective", "status", "tokenBudget", "createdAt"].every(key => a[key] === b[key]);
const validObjective = value => value.trim() && Array.from(value.trim()).length <= 4000;

const directoryStatuses = {...statusLabels, completed: statusLabels.complete, cancelled: "Cancelled", replaced: "Replaced"};
const directoryFields = {objective: "Objective", blocker: "Blocker", wait_for: "Waiting for"};

function mountGoalDirectory(document, get, isCurrent, directory) {
  const strip = get("strip"), dialog = get("dialog"), closeButton = get("close");
  if (typeof directory.goalPage !== "function") { strip.hidden = true; return; }
  const title = get("title"), details = get("details"), status = get("status"), value = get("objective");
  const element = (tag, text = "") => {
    const node = document.createElement(tag);
    node.textContent = text;
    return node;
  };
  const button = text => {
    const node = element("button", text);
    node.type = "button";
    node.className = "quiet";
    return node;
  };
  const option = (id, text) => {
    const node = element("option", text);
    node.value = id;
    return node;
  };
  const next = button("Next"), reload = button("Reload goals");
  closeButton.before(next, reload);
  Object.assign(closeButton.parentElement.style, {position: "sticky", bottom: "0", zIndex: "1", background: "var(--panel)"});
  strip.textContent = title.textContent = "Goals";
  title.tabIndex = -1;
  for (const id of ["set", "edit-form", "management-hint", "idle-hint", "edit-cancel", "save", "edit", "pause", "resume", "clear"]) {
    const node = get(id);
    if (node) node.hidden = true;
  }
  const fields = typeof directory.goalField === "function" && typeof directory.canReadField === "function" ? element("div") : null;
  const goal = fields && element("select"), field = fields && element("select"), showField = fields && button("Show field");
  if (fields) {
    const label = (name, control) => {
      const node = element("label", name);
      node.append(control);
      return node;
    };
    field.append(...Object.entries(directoryFields).map(([id, name]) => option(id, name)));
    fields.className = "stack";
    value.tabIndex = 0;
    fields.append(label("Goal", goal), label("Field", field), showField, value);
    details.after(fields);
  }

  let page = null, pending = null, retired = false, reloadNeeded = false;
  let fieldRetired = false, fieldFeedback = false;
  const available = () => !retired && !document.hidden && isCurrent();
  const feedback = (text, forField = false) => {
    fieldFeedback = forField;
    status.textContent = text;
    status.hidden = !text;
  };
  function clearValue() {
    value.textContent = "";
    value.hidden = true;
  }
  function retireField(message = "") {
    // The callback observes the original field grant. A new grant requires
    // a new mount, even if the directory itself is still current.
    fieldRetired = true;
    if (pending?.selection) {
      pending.controller.abort();
      pending = null;
    }
    if (fields.contains(document.activeElement)) title.focus({preventScroll: true});
    fields.hidden = true;
    clearValue();
    if (fieldFeedback || message) feedback(message, true);
  }
  function fieldAllowed() {
    if (!fields || fieldRetired) return false;
    if (directory.canReadField() === true) return true;
    retireField();
    return false;
  }
  function controls() {
    const current = available();
    strip.hidden = !current;
    if (fields) {
      fields.hidden = !current || !fieldAllowed() || !page?.goals.length;
      goal.disabled = field.disabled = Boolean(pending && !pending.selection);
      // Keep focus on the initiating button while the guarded read is busy.
      showField.setAttribute("aria-disabled", String(Boolean(pending)));
    }
    next.hidden = page?.next == null;
    next.disabled = reload.disabled = Boolean(pending);
    reload.hidden = !reloadNeeded;
  }
  function showPage(result) {
    page = result;
    const rows = result?.goals ?? [];
    details.replaceChildren(...rows.map(row => {
      const pair = element("div"), id = element("dt", row.id);
      id.className = "goal-text";
      const description = element("dd");
      description.append(element("div", row.locked ? `${directoryStatuses[row.status]} · Locked` : directoryStatuses[row.status]));
      if (row.parent !== null) description.append(element("div", `Parent ${row.parent}`));
      if (row.replacedBy !== null) description.append(element("div", `Replaced by ${row.replacedBy}`));
      pair.append(id, description);
      return pair;
    }));
    details.hidden = rows.length === 0;
    if (fields) {
      goal.replaceChildren(...rows.map(row => option(row.id, row.id)));
      field.value = "objective";
    }
    clearValue();
  }
  function clear() {
    pending?.controller.abort();
    pending = null;
    reloadNeeded = false;
    showPage(null);
    feedback("");
    controls();
  }
  function close() {
    clear();
    if (dialog.open) dialog.close();
  }
  function refreshAccess() {
    if (!available()) close();
    else controls();
  }
  function invalidate() {
    retired = true;
    close();
    document.removeEventListener("visibilitychange", refreshAccess);
    document.defaultView?.removeEventListener("pagehide", close);
  }

  // The negotiated client validates structure and owns the read deadline.
  // Keep the initiating page, cut and field attached to this dialog read.
  async function read({cursor, selection} = {}) {
    if (!dialog.open || !available() || pending) return;
    if (selection && !fieldAllowed()) { controls(); return; }
    const previous = page, controller = new AbortController(), request = {controller, selection};
    const {signal} = controller;
    pending = request;
    reloadNeeded = false;
    clearValue();
    feedback(selection ? "Loading field…" : "Loading goals…", Boolean(selection));
    controls();
    if (signal.aborted) return;
    const current = () => pending === request && dialog.open && page === previous && !signal.aborted &&
      (!selection || goal.value === selection.id && field.value === selection.field);
    try {
      const result = selection ? await directory.goalField({...selection, signal}) : await directory.goalPage({cursor, signal});
      if (!current()) return;
      if (!available()) { close(); return; }
      if (selection) {
        if (!fieldAllowed()) { controls(); return; }
        if (result.scope !== selection.scope || result.id !== selection.id || result.field !== selection.field) throw new Error();
        feedback(result.value === null ? "No value." : "", true);
        value.textContent = result.value ?? "";
        value.hidden = result.value === null;
      } else {
        if (cursor !== undefined && (result.scope !== previous.scope || result.next === cursor)) {
          throw Object.assign(new Error(), {code: "goal_stale"});
        }
        showPage(result);
        feedback(result.goals.length ? "" : "No goals.");
        dialog.scrollTop = 0;
      }
    } catch (error) {
      if (!current()) return;
      if (!available()) { close(); return; }
      if (error.status === 404 && error.code === "conversation_scope_retired") { invalidate(); return; }
      if (selection && !fieldAllowed()) { controls(); return; }
      if (selection && error.status === 403) {
        retireField("This goal field is unavailable.");
        controls();
      } else if (selection && error.status === 404 && error.code === "goal_missing") {
        feedback("This goal is no longer available.", true);
      } else {
        showPage(null);
        reloadNeeded = true;
        feedback(error.code === "goal_stale" ? "The goal list changed." :
          selection ? "This goal field is unavailable." : "Goal information is unavailable.");
      }
    } finally {
      if (pending === request) {
        pending = null;
        controls();
      }
    }
  }

  strip.addEventListener("click", () => {
    if (!available() || dialog.open) return;
    clear();
    dialog.showModal();
    title.focus();
    void read();
  });
  next.addEventListener("click", () => {
    if (page?.next == null || pending || !available()) return;
    title.focus();
    void read({cursor: page.next});
  });
  reload.addEventListener("click", () => {
    if (!reloadNeeded || pending || !available()) return;
    title.focus();
    void read();
  });
  if (fields) {
    const selectionChanged = () => {
      if (pending && !pending.selection) return;
      pending?.controller.abort();
      pending = null;
      clearValue();
      feedback("");
      controls();
    };
    goal.addEventListener("change", selectionChanged);
    field.addEventListener("change", selectionChanged);
    showField.addEventListener("click", () => {
      if (page?.goals.some(row => row.id === goal.value) && Object.hasOwn(directoryFields, field.value)) {
        void read({selection: {scope: page.scope, id: goal.value, field: field.value}});
      }
    });
  }
  closeButton.addEventListener("click", close);
  dialog.addEventListener("cancel", clear);
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    clear();
    if (available()) strip.focus();
  });
  document.addEventListener("visibilitychange", refreshAccess);
  document.defaultView?.addEventListener("pagehide", close);
  clear();
  return {refreshAccess, invalidate};
}

// Conversation sync owns background reads and cancellation. User actions use
// the scoped callbacks; the view has no timer or native continuation loop.
export function mountGoalView({document, isCurrent, directory, canWrite = () => false, readGoal, writeGoal, onSettled = () => {}, confirm = () => false, reload = () => globalThis.location.reload()}) {
  const get = id => document.getElementById(`goal-${id}`);
  if (directory) return mountGoalDirectory(document, get, isCurrent, directory);
  const strip = get("strip"), dialog = get("dialog"), set = get("set");
  const form = get("edit-form"), draft = get("draft"), budget = get("budget-draft");
  const budgetMode = get("budget-mode");
  let snapshot = null, error = "", notice = "", retired = false, idle = false, busy = false, epoch = 0;
  let mode = null, editGoal = null, createThreadId = "", operation = null;
  let reloadRequired = false;
  const current = () => !retired && isCurrent();
  const canAct = () => current() && canWrite() && !busy && !error && Boolean(snapshot?.goal);
  const canCreate = () => current() && canWrite() && !busy && !error && idle && snapshot?.goal === null;
  const customBudget = () => budgetMode.value === "custom";
  const draftBudget = () => customBudget() ? Number(budget.value) : null;
  const validDraft = () => validObjective(draft.value) && (!customBudget() || budget.value.trim() && !budget.validity?.badInput && Number.isSafeInteger(draftBudget()) && draftBudget() > 0);
  const clearEdit = () => { mode = null; editGoal = null; createThreadId = ""; if (draft) draft.value = ""; if (budget) budget.value = ""; budgetMode.value = "default"; };
  function render() {
    const goal = snapshot?.goal;
    if (reloadRequired) {
      strip.removeAttribute("aria-haspopup"); strip.removeAttribute("aria-controls");
    } else {
      strip.setAttribute("aria-haspopup", "dialog"); strip.setAttribute("aria-controls", "goal-dialog");
    }
    strip.hidden = !goal && !error && !reloadRequired;
    if (set) { set.hidden = retired || snapshot?.goal !== null; set.disabled = !canCreate(); }
    get("summary").textContent = reloadRequired ? "Conversation changed. Reload this page." : goal?.objective || "Information unavailable";
    strip.title = reloadRequired ? get("summary").textContent : error || goal?.objective || "";
    if (get("warning")) get("warning").hidden = !error || !goal;
    get("objective").textContent = goal?.objective || "";
    get("details").hidden = !goal;
    get("state").textContent = goal ? statusLabels[goal.status] : "";
    get("tokens").textContent = goal ? `${goal.tokensUsed.toLocaleString()} tokens used` : "";
    get("budget").textContent = goal?.tokenBudget == null ? "No goal token budget" : `${goal.tokenBudget.toLocaleString()} tokens`;
    get("time").textContent = goal ? `${Math.floor(goal.timeUsedSeconds).toLocaleString()} seconds` : "";
    get("status").textContent = notice || error;
    get("status").hidden = !notice && !error;
    for (const action of ["edit", "pause", "resume", "clear"]) {
      const button = get(action);
      if (!button) continue;
      button.hidden = !goal || !canWrite() || Boolean(mode) ||
        action === "pause" && goal.status !== "active" ||
        action === "resume" && !["paused", "blocked", "usageLimited", "budgetLimited"].includes(goal.status);
      button.disabled = !canAct() || action === "edit" && !idle;
    }
    if (form) {
      form.hidden = !mode;
      const custom = customBudget();
      draft.disabled = budgetMode.disabled = busy;
      budget.disabled = busy || !custom; budget.required = custom;
      get("budget-custom").hidden = !custom;
      get("budget-default-hint").hidden = custom;
      budgetMode.setAttribute("aria-describedby", custom ? "goal-budget-hint" : "goal-budget-default-hint");
      get("save").hidden = get("edit-cancel").hidden = !mode;
      get("save").disabled = !(mode === "create" ? canCreate() && snapshot.threadId === createThreadId : canAct()) || !idle || !validDraft();
      get("edit-cancel").disabled = busy;
      get("idle-hint").hidden = !goal || !canWrite() || idle;
    }
    get("close").hidden = Boolean(mode);
    get("close").disabled = busy;
    if (!goal && !error && !notice && !mode && dialog.open) dialog.close();
  }
  async function mutate(action) {
    const creating = action === "create";
    if (creating ? !canCreate() || snapshot.threadId !== createThreadId || !validDraft() :
        !canAct() || action === "edit" && (!idle || !validDraft())) return;
    const expected = creating ? null : action === "edit" ? editGoal : snapshot.goal;
    const expectedThreadId = creating ? createThreadId : expected.threadId;
    const change = creating ? {expectedThreadId, objective: draft.value.trim(),
      ...(draftBudget() === null ? {} : {tokenBudget: draftBudget()})} : action === "edit" ? {objective: draft.value.trim(),
      ...(draftBudget() === editGoal.tokenBudget ? {} : {tokenBudget: draftBudget()})} : {};
    busy = true; ++epoch; operation = new AbortController(); notice = "Saving…"; render();
    try {
      const fresh = await readGoal({signal: operation.signal});
      if (!current()) return;
      if (!validGoalSnapshot(fresh) || fresh.threadId !== expectedThreadId) throw new Error("Goal information is unavailable.");
      snapshot = fresh;
      if (creating ? fresh.goal !== null : !sameGoalIntent(expected, fresh.goal)) {
        if (editGoal && fresh.goal) editGoal = fresh.goal;
        notice = "The goal changed. Review the current goal and your draft before trying again.";
        return;
      }
      if (!canWrite() || (creating || action === "edit") && !idle) throw new Error("Goal information is unavailable.");
      const saved = await writeGoal({action, expectedGoal: fresh.goal, ...change}, {signal: operation.signal});
      if (!current()) return;
      if (!validGoalSnapshot(saved) || saved.threadId !== expectedThreadId || creating && !saved.goal) throw new Error("Could not confirm the change.");
      snapshot = saved; error = "";
      if (creating || action === "edit") { clearEdit(); notice = "Goal saved."; }
      else if (action === "clear") notice = "Goal cleared. Current work was not interrupted.";
      else if (action === "pause") notice = saved.goal?.status === "active" ? "The goal is still active. Check its current status." :
        saved.goal?.status === "paused" ? "Goal paused. The current turn may still be running." : "The goal is not active. The current turn may still be running.";
      else notice = saved.goal?.status === "active" ? "Goal resumed." : "The goal could not be activated. Check its current status and budget.";
    } catch (failure) {
      if (!current()) return;
      notice = failure.code === "goal_busy" ? "Wait for the current turn to finish before editing the goal." :
        failure.code === "goal_conflict" ? "The goal changed. Review the current goal and your draft before trying again." :
        "Could not confirm the change. Review the current goal before trying again.";
      try {
        const fresh = await readGoal({signal: operation.signal});
        if (!current()) return;
        if (!validGoalSnapshot(fresh) || fresh.threadId !== expectedThreadId) throw new Error("Invalid goal snapshot");
        snapshot = fresh; error = "";
        if (editGoal && fresh.goal) editGoal = fresh.goal;
      } catch (_) { error = "Goal information is unavailable."; }
    } finally {
      busy = false; operation = null; ++epoch;
      if (current()) { render(); onSettled(); }
    }
  }
  strip.addEventListener("click", () => {
    if (reloadRequired) { reloadRequired = false; strip.disabled = true; reload(); }
    else if (current()) dialog.showModal();
  });
  set?.addEventListener("click", () => {
    if (!canCreate()) return;
    clearEdit(); mode = "create"; createThreadId = snapshot.threadId;
    notice = ""; render(); dialog.showModal(); draft.focus();
  });
  get("close").addEventListener("click", () => dialog.close());
  dialog.addEventListener("cancel", event => { if (busy) event.preventDefault(); });
  dialog.addEventListener("close", () => {
    clearEdit(); notice = ""; render();
    if (current()) (!strip.hidden ? strip : set && !set.hidden ? set : document.getElementById("message-form")?.querySelector("textarea"))?.focus();
  });
  get("edit")?.addEventListener("click", () => {
    if (!canAct() || !idle) return;
    mode = "edit"; editGoal = snapshot.goal; draft.value = editGoal.objective; budget.value = String(editGoal.tokenBudget ?? "");
    budgetMode.value = editGoal.tokenBudget === null ? "default" : "custom";
    notice = ""; render(); draft.focus();
  });
  get("edit-cancel")?.addEventListener("click", () => {
    if (!busy) dialog.close();
  });
  budgetMode.addEventListener("change", render);
  for (const field of [draft, budget]) field?.addEventListener("input", render);
  form?.addEventListener("submit", event => { event.preventDefault(); if (mode) void mutate(mode); });
  for (const action of ["pause", "resume"]) get(action)?.addEventListener("click", () => { void mutate(action); });
  get("clear")?.addEventListener("click", () => {
    if (canAct() && confirm("Clear this goal? Current work will continue. Use Stop to pause the goal and interrupt the current turn.")) void mutate("clear");
  });
  render();
  return {
    capture: () => epoch,
    hasActiveGoal: () => current() && snapshot?.goal?.status === "active",
    refreshAccess: render,
    apply(observation, options = {}) {
      if (!current() || busy || observation?.epoch !== undefined && observation.epoch !== epoch) return;
      idle = options.idle === true;
      if (observation?.error || !validGoalSnapshot(observation?.snapshot) || snapshot && observation.snapshot.threadId !== snapshot.threadId) {
        error = snapshot?.goal ? "Goal information could not be refreshed. The last confirmed goal is shown." : "Goal information is unavailable.";
      } else {
        snapshot = observation.snapshot;
        error = "";
      }
      render();
    },
    invalidate(options = {}) {
      reloadRequired = options.reloadRequired === true;
      retired = true; ++epoch; operation?.abort(); snapshot = null; error = notice = ""; clearEdit();
      render();
      if (dialog.open) dialog.close();
    },
  };
}

// Settings are desired policy, separate from the native goal snapshot. Pending
// never certifies that a requested permission change has become effective.
export function mountGoalPolicyView({document, request, path, isCurrent, canChange}) {
  const panel = document.getElementById("goal-policy"), toggle = document.getElementById("goal-policy-enabled");
  const retry = document.getElementById("goal-policy-retry"), status = document.getElementById("goal-policy-status");
  let saved = null, usable = false, busy = false, idle = false, notice = "", generation = 0, pendingRead = null, refreshAfterWrite = false;
  const valid = value => value && typeof value.enabled === "boolean" && typeof value.pending === "boolean";
  const current = revision => isCurrent() && revision === generation;
  const pendingText = () => "The requested change has not taken effect yet.";
  function render() {
    toggle.checked = saved?.enabled === true;
    toggle.disabled = !usable || busy || !idle || !canChange() || saved?.pending === true;
    retry.hidden = saved?.pending !== true;
    retry.disabled = !usable || busy || !idle || !canChange();
    status.textContent = notice || (saved?.pending ? pendingText() : !idle && saved ? "Wait for the current turn to finish, or use Stop, before changing automatic goals." : "");
    status.hidden = !status.textContent;
  }
  async function refresh(message = "") {
    if (busy) { refreshAfterWrite = true; return; }
    if (!isCurrent()) return;
    pendingRead?.abort();
    const revision = ++generation, controller = new AbortController(); pendingRead = controller;
    try {
      const value = await request(path, {signal: controller.signal});
      if (!current(revision)) return;
      if (!valid(value)) throw new Error("Invalid automatic goal setting");
      saved = value; usable = true; notice = value.pending ? pendingText() : message; panel.hidden = false;
    } catch (error) {
      if (!current(revision) || controller.signal.aborted) return;
      usable = false; notice = "Automatic goal settings are unavailable.";
      panel.hidden = error.status === 403 || error.status === 404;
    } finally { if (current(revision)) { pendingRead = null; render(); } }
  }
  async function change(enabled) {
    if (!usable || !saved || busy || !idle || !canChange() || !isCurrent()) { render(); return; }
    const choice = {enabled, expectedEnabled: saved.enabled, expectedPending: saved.pending};
    const revision = ++generation; pendingRead?.abort(); pendingRead = null;
    busy = true; notice = "Applying change…"; render();
    let reread = false;
    try {
      const value = await request(path, {method: "POST", body: JSON.stringify(choice)});
      if (!current(revision)) return;
      if (!valid(value)) throw new Error("Invalid automatic goal setting");
      saved = value; usable = true;
      notice = value.pending ? pendingText() : `Automatic goals are ${value.enabled ? "on" : "off"}.`;
    } catch (_) {
      if (!current(revision)) return;
      usable = false; reread = true;
      notice = "Could not confirm the change. Check the current setting before trying again.";
    } finally {
      busy = false;
      if (current(revision)) render();
      if (refreshAfterWrite && isCurrent()) { refreshAfterWrite = false; void refresh(); }
    }
    // This observes an uncertain effect; it never repeats the POST.
    if (reread && current(revision)) await refresh(notice);
  }
  toggle.addEventListener("change", () => { void change(toggle.checked); });
  retry.addEventListener("click", () => { if (saved?.pending) void change(saved.enabled); });
  render();
  return {refresh, setIdle(value) {idle = value === true; render();},
    suspend(message = "") {++generation; pendingRead?.abort(); pendingRead = null; usable = false; notice = message; render();}};
}
