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

// Conversation sync owns background reads and cancellation. User actions use
// the scoped callbacks; the view has no timer or native continuation loop.
export function mountGoalView({document, isCurrent, canWrite = () => false, readGoal, writeGoal, onSettled = () => {}, confirm = () => false, reload = () => globalThis.location.reload()}) {
  const get = id => document.getElementById(`goal-${id}`);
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
