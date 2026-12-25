"use strict";

window.mountSessionTasks = sendRequest => {
  const byID = id => document.getElementById(id);
  const panel = byID("tasks");
  if (!panel) return;
  const url = "/api/sessions/" + encodeURIComponent(document.body.dataset.session) + "/tasks";
  const list = byID("tasks-list"), dialog = byID("task-detail"), form = byID("task-form");
  const owner = byID("tasks-owner"), status = byID("tasks-status"), milestone = byID("tasks-milestone");
  const priority = byID("tasks-priority"), priorities = {high: "High", normal: "Normal", low: "Low"};
  const label = byID("tasks-label");
  const ref = id => "DEV-" + id;
  const title = t => ref(t.id) + " · " + t.title;
  const search = byID("tasks-search"), add = byID("tasks-new"), refresh = byID("tasks-refresh");
  const result = byID("tasks-result"), error = byID("task-error"), fields = form.elements;
  const save = form.querySelector('[value="save"]'), send = form.querySelector('[value="send"]');
  const kinds = {task: "Task", bug: "Bug", feature: "Feature", milestone: "Milestone"};
  const states = {todo: "To do", doing: "In progress", blocked: "Blocked", review: "In review", done: "Done", dropped: "Dropped"};
  let board, current, busy = false, generation = 0;

  const node = (tag, text, cls = "") => {
    const el = document.createElement(tag);
    el.className = cls;
    el.textContent = text;
    return el;
  };
  const options = (select, values, value = select.value) => {
    select.replaceChildren(...values.map(([id, label]) => new Option(label, id)));
    select.value = String(value);
    if (select.selectedIndex < 0) select.selectedIndex = 0;
  };
  const notice = (el, message, failed = false) => {
    el.textContent = message;
    el.classList.toggle("error", failed);
    el.hidden = !message;
  };
  async function request(path = "", body) {
    const headers = board ? {"X-Task-Scope": board.scope} : {};
    return sendRequest(url + path, body ?
      {method: "POST", headers, body: JSON.stringify(body)} :
      {headers, cache: "no-store"});
  }
  async function run(action) {
    if (busy) return;
    const started = generation;
    busy = refresh.disabled = add.disabled = save.disabled = send.disabled = byID("task-close").disabled = true;
    try {
      await action();
    } catch (e) {
      if (started === generation && e.name !== "AbortError") {
        const message = e instanceof TypeError ? "Connection lost. Refresh the list before trying again." : e.message;
        notice(dialog.open ? error : result, message, true);
      }
    } finally {
      if (started === generation) setIdle();
    }
  }
  function setIdle() {
    busy = refresh.disabled = add.disabled = save.disabled = send.disabled = byID("task-close").disabled = false;
  }
  const milestones = () => board.items.filter(t => t.kind === "milestone");
  const progress = items => {
    const total = items.filter(t => t.status !== "dropped").length;
    return items.filter(t => t.status === "done").length + " of " + total + " done";
  };
  function render() {
    if (!board) return;
    list.replaceChildren();
    const matches = t => (!owner.value || owner.value === (t.owner || "-")) &&
      (!status.value || status.value === t.status) &&
      (!priority.value || priority.value === t.priority) &&
      (!milestone.value || milestone.value === String(t.kind === "milestone" ? t.id : t.milestone || 0)) &&
      (!label.value || t.labels?.includes(label.value)) &&
      (title(t) + " " + (t.description || "")).toLowerCase().includes(search.value.trim().toLowerCase());
    const items = new Map(board.items.map(t => [t.id, t]));
    const group = byID("tasks-view").value === "group";
    const children = new Map();
    for (const t of board.items) {
      if (!group || !t.parent) continue;
      if (!children.has(t.parent)) children.set(t.parent, []);
      children.get(t.parent).push(t);
    }
    function append(t, nested) {
      if (!matches(t)) return;
      const row = node("button", "", nested ? "operation-item subtask" : "operation-item");
      row.type = "button";
      const head = node("span", "", "operation-item-summary");
      const state = t.status === "done" ? "complete" : t.waiting || t.status === "blocked" ? "pending" : "";
      head.append(node("strong", title(t)), node("span", states[t.status], "operation-state " + state));
      const meta = [kinds[t.kind], priorities[t.priority] + " priority", t.owner || "Unassigned"];
      if (t.kind === "milestone") meta.push(progress(board.items.filter(x => x.milestone === t.id)));
      if (t.subtasks) meta.push(t.subtasks.done + " of " + t.subtasks.total + (t.subtasks.total === 1 ? " subtask done" : " subtasks done"));
      if (t.parent) meta.push("Under " + (nested ? ref(t.parent) : title(items.get(t.parent))));
      if (t.milestone && !nested && !milestone.value) meta.push(title(items.get(t.milestone)));
      if (t.waiting) meta.push("Waiting for " + t.waiting.map(ref).join(", "));
      if (t.delivery) meta.push(t.delivery === "sent" ? "Sent" : "Delivery unconfirmed");
      row.append(head, node("span", meta.join(" · "), "muted"));
      if (t.labels?.length) {
        const labels = node("span", "", "task-labels");
        labels.append(...t.labels.map(value => node("span", value, "operation-state")));
        row.append(labels);
      }
      if (t.latest) row.append(node("span", t.latest.actor + " · " + new Date(t.latest.at).toLocaleString() + " · " + t.latest.note, "task-note"));
      row.onclick = () => run(async () => {
        const started = generation;
        const data = await request("?id=" + t.id);
        if (started === generation) edit(data);
      });
      list.append(row);
    }
    for (const goal of milestones()) append(goal, false);
    for (const t of board.items) {
      if (t.kind === "milestone" || group && t.parent) continue;
      append(t, false);
      for (const child of children.get(t.id) || []) append(child, matches(t));
    }
    if (!list.children.length) list.append(node("p", board.items.length ? "No items match these filters." : "No tasks or milestones yet.", "empty"));
  }
  async function load(message = "") {
    notice(result, "Loading tasks…");
    const started = generation;
    const data = await request();
    if (started !== generation) return;
    board = data;
    add.hidden = board.readOnly;
    const items = board.items.filter(t => t.kind !== "milestone");
    const count = milestones().length;
    byID("tasks-summary").textContent = progress(items) + " · " + count + (count === 1 ? " milestone" : " milestones") + (board.readOnly ? " · Read only" : "");
    const owners = new Set([...board.owners, ...items.map(t => t.owner).filter(Boolean)]);
    options(owner, [["", "All owners"], ["-", "Unassigned"], ...[...owners].map(o => [o, o])]);
    options(priority, [["", "All priorities"], ...Object.entries(priorities)]);
    options(status, [["", "All statuses"], ...Object.entries(states)]);
    options(milestone, [["", "All milestones"], ["0", "No milestone"], ...milestones().map(m => [m.id, title(m)])]);
    const labels = [...new Set(board.items.flatMap(t => t.labels || []))].sort();
    options(label, [["", "All labels"], ...labels.map(value => [value, value])]);
    byID("task-labels").replaceChildren(...labels.map(value => new Option(value, value)));
    render();
    notice(result, message, message.includes("unconfirmed"));
  }
  function delivery() {
    const target = fields.owner.value;
    const canSend = target && target !== "lead" && board.owners.includes(target) && !["done", "dropped", "blocked"].includes(fields.status.value);
    const goal = fields.kind.value === "milestone";
    fields.parent.disabled = goal || Boolean(current?.subtasks);
    const parent = !goal && board.items.find(t => t.id === Number(fields.parent.value));
    fields.milestone.disabled = goal || Boolean(parent);
    if (parent) fields.milestone.value = String((current?.parent === parent.id ? current.milestone : parent.milestone) || 0);
    send.hidden = board.readOnly || !current || !canSend || board.notifyVia !== "send";
    byID("task-delivery").textContent = board.readOnly ? "" : board.notifyVia === "room" && canSend ?
      "Save, then mention @" + target + " in the team room to start work." :
      board.notifyVia === "team" && canSend ? "Save, then use Team to start the member or send a follow-up." :
      !canSend ? "Save changes silently." : !current ? "Save first, then reopen the task to send the assignment." :
      "Save changes silently, or use Save and send to notify " + target + ".";
  }
  function edit(data) {
    current = data?.items[0];
    if (current?.parent && !board.items.some(t => t.id === current.parent && !t.parent && t.milestone === current.milestone) ||
        current?.milestone && !milestones().some(m => m.id === current.milestone)) {
      throw new Error("The parent or milestone changed. Refresh the list before editing.");
    }
    if (data) Object.assign(board, {readOnly: data.readOnly, owners: data.owners, notifyVia: data.notifyVia});
    byID("task-heading").textContent = current ? ref(current.id) : "New item";
    form.reset();
    options(fields.kind, Object.entries(kinds), current?.kind || "task");
    fields.kind.disabled = Boolean(current);
    options(fields.priority, Object.entries(priorities), current?.priority || "normal");
    options(fields.status, Object.entries(states), current?.status || "todo");
    const owners = new Set(board.owners);
    if (current?.owner) owners.add(current.owner);
    options(fields.owner, [["", "Unassigned"], ...[...owners].map(o => [o, o])], current?.owner || "");
    options(fields.milestone, [[0, "None"], ...milestones().map(m => [m.id, title(m)])], current?.milestone || 0);
    const parents = board.items.filter(t => t.kind !== "milestone" && !t.parent && t.id !== current?.id);
    options(fields.parent, [[0, "None"], ...parents.map(t => [t.id, title(t)])], current?.parent || 0);
    fields.labels.value = current?.labels?.join(", ") || "";
    fields.title.value = current?.title || "";
    fields.description.value = current?.description || "";
    fields.depends.value = current?.depends?.map(ref).join(", ") || "";
    form.querySelector("fieldset").disabled = save.hidden = board.readOnly;
    notice(error, "");
    byID("task-history").replaceChildren(...(data?.history || []).map(e => node("li",
      [new Date(e.at).toLocaleString(), e.actor, e.action, priorities[e.priority], states[e.status], e.owner || "Unassigned"].join(" · ") +
        (e.note ? "\n" + e.note : ""))));
    delivery();
    dialog.showModal();
  }
  form.onchange = delivery;
  form.onsubmit = event => {
    event.preventDefault();
    const notify = event.submitter === send;
    if (board.readOnly || busy || (notify && send.hidden)) return;
    if (notify && current?.delivery && !confirm("This assignment may already have arrived. Send another message?")) return;
    const body = {action: notify ? "send" : current ? "update" : "create", id: current?.id, version: current?.version,
      kind: fields.kind.value, priority: fields.priority.value, status: fields.status.value, title: fields.title.value, description: fields.description.value,
      owner: fields.owner.value, milestone: fields.milestone.disabled ? 0 : Number(fields.milestone.value),
      parent: fields.parent.disabled ? 0 : Number(fields.parent.value),
      labels: fields.labels.value.split(",").map(value => value.trim()).filter(Boolean),
      depends: fields.depends.value.split(/[, ]+/).filter(Boolean).map(value => Number(value.replace(/^DEV-/i, ""))), note: fields.note.value};
    run(async () => {
      notice(error, notify ? "Saving and sending…" : "Saving…");
      const started = generation;
      const saved = (await request("", body)).items[0];
      if (started !== generation) return;
      dialog.close();
      await load(!notify ? "Saved." : saved.delivery === "sent" ? "Assignment sent." :
        "Saved. Delivery unconfirmed. Check the conversation before sending again.");
    });
  };
  dialog.oncancel = event => { if (busy) event.preventDefault(); };
  byID("task-close").onclick = () => dialog.close();
  add.onclick = () => edit();
  refresh.onclick = () => run(load);
  byID("tasks-filters").oninput = render;
  document.addEventListener("session-section-change", event => {
    if (event.detail === "tasks" && !dialog.open) run(load);
  });
  if (panel.classList.contains("active")) run(load);
  return {
    clear() {
      ++generation;
      setIdle();
      board = current = null;
      dialog.close();
      form.reset();
      add.hidden = true;
      for (const select of panel.querySelectorAll("select:not(#tasks-view)")) select.replaceChildren();
      for (const id of ["task-labels", "task-history", "task-heading", "task-delivery", "tasks-summary", "tasks-list"]) byID(id).replaceChildren();
      search.value = "";
      notice(result, "");
      notice(error, "");
    },
  };
};
