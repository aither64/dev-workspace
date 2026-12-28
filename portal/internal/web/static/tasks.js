"use strict";

window.mountSessionTasks = (sendRequest, updateRailCount, policy) => {
  const byID = id => document.getElementById(id);
  const panel = byID("tasks");
  if (!panel) return;
  const url = "/api/sessions/" + encodeURIComponent(document.body.dataset.session) + "/tasks";
  const list = byID("tasks-list"), detail = byID("task-detail"), form = byID("task-form");
  const owner = byID("tasks-owner"), status = byID("tasks-status"), milestone = byID("tasks-milestone");
  const priority = byID("tasks-priority"), priorities = {highest: "Highest", high: "High", normal: "Normal", low: "Low", lowest: "Lowest"};
  const label = byID("tasks-label");
  const ref = id => "DEV-" + id;
  const title = t => ref(t.id) + " · " + t.title;
  const search = byID("tasks-search"), add = byID("tasks-new");
  const result = byID("tasks-result"), error = byID("task-error"), fields = form.elements;
  const save = form.querySelector('[value="save"]'), send = form.querySelector('[value="send"]');
  const kinds = {task: "Task", bug: "Bug", feature: "Feature", milestone: "Milestone"};
  const states = {todo: "To do", doing: "In progress", blocked: "Blocked", review: "In review", done: "Done", dropped: "Dropped"};
  let board, current, saving = false, generation = 0;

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
  async function request(path = "", body, signal) {
    const headers = board ? {"X-Task-Scope": board.scope} : {};
    return sendRequest(url + path, body ?
      {method: "POST", headers: {...headers, "X-Task-Editor": "2"}, body: JSON.stringify(body)} :
      {headers, signal, cache: "no-store"});
  }
  const milestones = () => board.items.filter(t => t.kind === "milestone");
  function milestoneOptions() {
    const groups = new Map();
    for (const m of milestones()) {
      const parent = m.milestone || 0;
      if (!groups.has(parent)) groups.set(parent, []);
      groups.get(parent).push(m);
    }
    return (groups.get(0) || []).flatMap(m => [
      [m.id, title(m)], ...(groups.get(m.id) || []).map(child => [child.id, "↳ " + title(child)]),
    ]);
  }
  const completion = stats => stats.done + " of " + stats.total + " done";
  const progress = items => {
    const total = items.filter(t => t.status !== "dropped").length;
    const done = items.filter(t => t.status === "done").length;
    return completion({total, done});
  };
  const views = [...panel.querySelectorAll("[data-view]")], filters = byID("tasks-filters");
  const collapsed = new Set();
  let view = "tree";

  function taskURL(id, mode = view) {
    const u = new URL(location.href);
    // Keep the validated landing URL (including the selected team member).
    u.hash = "tasks/" + mode + (id ? "/" + id : "");
    return u.href;
  }
  function selectView(mode) {
    view = mode;
    for (const tab of views) {
      const active = tab.dataset.view === mode;
      tab.classList.toggle("active", active);
      tab.setAttribute("aria-selected", String(active));
      tab.tabIndex = active ? 0 : -1;
      if (active) byID("tasks-content").setAttribute("aria-labelledby", tab.id);
    }
    filters.hidden = mode === "milestones";
    add.textContent = filters.hidden ? "New milestone" : "New item";
    render();
  }
  views.forEach((tab, i) => {
    tab.onclick = () => {
      history.replaceState(history.state, "", taskURL(null, tab.dataset.view));
      selectView(tab.dataset.view);
    };
    tab.onkeydown = event => {
      const next = {ArrowRight: (i+1) % views.length, ArrowLeft: (i+views.length-1) % views.length,
        Home: 0, End: views.length-1}[event.key];
      if (next === undefined) return;
      event.preventDefault();
      views[next].click();
      views[next].focus();
    };
  });

  function render() {
    if (!board) return;
    const focus = document.activeElement?.dataset.taskFocus;
    const all = new Map(board.items.map(t => [t.id, t]));
    const selected = Number(milestone.value);
    function matchesMilestone(t) {
      if (!milestone.value) return true;
      if (!selected) return t.kind !== "milestone" && !t.milestone;
      return t.id === selected || t.milestone === selected || all.get(t.milestone)?.milestone === selected;
    }
    const matches = t => (!owner.value || owner.value === (t.owner || "-")) &&
      (!status.value || status.value === t.status) &&
      (!priority.value || priority.value === t.priority) &&
      matchesMilestone(t) &&
      (!label.value || t.labels?.includes(label.value)) &&
      (title(t) + " " + (t.description || "")).toLowerCase().includes(search.value.trim().toLowerCase());
    const children = new Map();
    const overview = view === "milestones";
    const visible = overview ? milestones() : board.items.filter(matches);
    const ids = new Set(visible.map(t => t.id));
    for (const t of visible) {
      const parent = view === "priority" ? 0 : ids.has(t.parent) ? t.parent : ids.has(t.milestone) ? t.milestone : 0;
      if (!children.has(parent)) children.set(parent, []);
      children.get(parent).push(t);
    }
    function link(t, nested) {
      const row = node("a", "", "task-row");
      row.href = taskURL(t.id);
      row.dataset.taskFocus = "row-" + t.id;
      const main = node("span", "", "task-main");
      main.append(node("span", ref(t.id), "task-id"), node("strong", t.title));
      const meta = [];
      if (t.kind !== "task") meta.push(kinds[t.kind]);
      if (t.kind === "milestone" && !overview) meta.push(completion(t.progress));
      if (t.subtasks) meta.push(t.subtasks.done + "/" + t.subtasks.total + " subtasks");
      if (t.parent && nested !== t.parent) meta.push("Under " + ref(t.parent));
      if (t.milestone && !nested && !milestone.value) meta.push(all.get(t.milestone).title);
      if (t.waiting) meta.push("Waiting for " + t.waiting.map(ref).join(", "));
      if (t.delivery) meta.push(t.delivery === "sent" ? "Sent" : "Delivery unconfirmed");
      if (t.labels?.length) meta.push(t.labels.join(", "));
      if (meta.length) main.append(node("span", meta.join(" · "), "task-meta"));
      if (t.latest && !overview) {
        const note = node("span", t.latest.note, "task-note");
        note.title = t.latest.actor + " · " + new Date(t.latest.at).toLocaleString() + " · " + t.latest.note;
        main.append(note);
      }
      const state = t.status === "done" ? "complete" : t.waiting || t.status === "blocked" ? "pending" : "";
      row.append(main, node("span", priorities[t.priority], "task-priority " + t.priority),
        node("span", t.owner || "Unassigned", "task-owner"), node("span", states[t.status], "operation-state " + state));
      return row;
    }
    function branch(parent) {
      const ul = node("ul", "");
      for (const t of children.get(parent) || []) {
        const li = node("li", "");
        ul.append(li);
        if (overview) {
          li.append(summary(t, parent));
          if (children.has(t.id)) li.append(branch(t.id));
          continue;
        }
        const line = node("div", "", "task-line " + t.kind);
        li.append(line);
        if (children.has(t.id)) {
          const toggle = node("button", "", "quiet");
          const nested = branch(t.id);
          toggle.type = "button";
          toggle.dataset.taskFocus = "toggle-" + t.id;
          const expand = open => {
            nested.hidden = !open;
            toggle.textContent = open ? "▾" : "▸";
            toggle.setAttribute("aria-expanded", String(open));
            toggle.setAttribute("aria-label", (open ? "Collapse " : "Expand ") + t.title);
          };
          expand(!collapsed.has(t.id));
          toggle.onclick = () => {
            if (nested.hidden) collapsed.delete(t.id);
            else collapsed.add(t.id);
            expand(nested.hidden);
          };
          line.append(toggle);
          li.append(nested);
        }
        line.append(link(t, parent));
      }
      return ul;
    }
    function summary(t, parent) {
      const card = node("article", "", "operation-item task-overview");
      card.append(link(t, parent));
      if (t.description) card.append(node("p", t.description, "muted"));
      const stats = t.progress;
      const footer = node("footer", "");
      if (stats.total) {
        const meter = node("progress", completion(stats));
        meter.max = stats.total;
        meter.value = stats.done;
        meter.setAttribute("aria-label", t.title);
        footer.append(meter);
      }
      footer.append(node("span", completion(stats) + (stats.blocked ? " · " + stats.blocked + " blocked" : "")));
      const show = node("button", "View tasks", "quiet");
      show.type = "button";
      show.dataset.taskFocus = "show-" + t.id;
      show.onclick = () => {
        for (const field of filters.querySelectorAll("input, select")) field.value = "";
        milestone.value = String(t.id);
        collapsed.delete(t.id);
        for (const child of children.get(t.id) || []) collapsed.delete(child.id);
        byID("tasks-tree").click();
        byID("tasks-tree").focus();
      };
      footer.append(show);
      card.append(footer);
      return card;
    }
    if (!visible.length) list.replaceChildren(node("p", overview ? "No milestones yet." :
      board.items.length ? "No items match these filters." : "No tasks or milestones yet.", "empty"));
    else list.replaceChildren(branch(0));
    if (focus) list.querySelector('[data-task-focus="' + focus + '"]')?.focus({preventScroll: true});
  }
  function populate() {
    add.hidden = board.readOnly;
    const items = board.items.filter(t => t.kind !== "milestone");
    const count = milestones().length;
    byID("tasks-summary").textContent = progress(items) + " · " + count + (count === 1 ? " milestone" : " milestones") + (board.readOnly ? " · Read only" : "");
    const owners = new Set([...board.owners, ...items.map(t => t.owner).filter(Boolean)]);
    options(owner, [["", "All owners"], ["-", "Unassigned"], ...[...owners].map(o => [o, o])]);
    options(priority, [["", "All priorities"], ...Object.entries(priorities)]);
    options(status, [["", "All statuses"], ...Object.entries(states)]);
    options(milestone, [["", "All milestones"], ["0", "No milestone"], ...milestoneOptions()]);
    const labels = [...new Set(board.items.flatMap(t => t.labels || []))].sort();
    options(label, [["", "All labels"], ...labels.map(value => [value, value])]);
    byID("task-labels").replaceChildren(...labels.map(value => new Option(value, value)));
    render();
  }
  function configureMilestone(value) {
    const goal = fields.kind.value === "milestone";
    byID("task-milestone-label").textContent = goal ? "Parent milestone" : "Milestone";
    fields.parent.closest("label").hidden = goal;
    const choices = goal ? milestones().filter(m => !m.milestone && m.id !== current?.id).map(m => [m.id, title(m)]) :
      milestoneOptions();
    options(fields.milestone, [[0, "None"], ...choices], value);
  }
  fields.kind.onchange = () => configureMilestone(fields.milestone.value);
  function delivery() {
    const target = fields.owner.value;
    const canSend = target && target !== "lead" && board.owners.includes(target) && !["done", "dropped", "blocked"].includes(fields.status.value);
    const goal = fields.kind.value === "milestone";
    fields.parent.disabled = goal || Boolean(current?.subtasks);
    const parent = !goal && board.items.find(t => t.id === Number(fields.parent.value));
    fields.milestone.disabled = goal ? Boolean(current && milestones().some(m => m.milestone === current.id)) : Boolean(parent);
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
    const parentChanged = current?.parent && !board.items.some(t =>
      t.id === current.parent && !t.parent && t.milestone === current.milestone);
    const milestoneChanged = current?.milestone && !milestones().some(m =>
      m.id === current.milestone && (current.kind !== "milestone" || !m.milestone));
    const hasChildren = current?.kind === "milestone" && current.milestone && milestones().some(m => m.milestone === current.id);
    if (parentChanged || milestoneChanged || hasChildren) {
      throw new Error("The parent or milestone changed. Go back to the list and reopen the task.");
    }
    if (data) Object.assign(board, {readOnly: data.readOnly, owners: data.owners, notifyVia: data.notifyVia});
    byID("task-heading").textContent = current ? title(current) : add.textContent;
    form.reset();
    options(fields.kind, Object.entries(kinds), current?.kind || (view === "milestones" ? "milestone" : "task"));
    fields.kind.disabled = Boolean(current);
    options(fields.priority, Object.entries(priorities), current?.priority || "normal");
    options(fields.status, Object.entries(states), current?.status || "todo");
    const owners = new Set(board.owners);
    if (current?.owner) owners.add(current.owner);
    options(fields.owner, [["", "Unassigned"], ...[...owners].map(o => [o, o])], current?.owner || "");
    configureMilestone(current?.milestone || 0);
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
    form.hidden = false;
    byID("task-activity").hidden = !data?.history?.length;
  }
  form.onchange = delivery;
  form.onsubmit = async event => {
    event.preventDefault();
    const notify = event.submitter === send;
    if (form.hidden || board.readOnly || saving || (notify && send.hidden)) return;
    if (notify && current?.delivery && !confirm("This assignment may already have arrived. Send another message?")) return;
    const body = {action: notify ? "send" : current ? "update" : "create", id: current?.id, version: current?.version,
      kind: fields.kind.value, priority: fields.priority.value, status: fields.status.value, title: fields.title.value, description: fields.description.value,
      owner: fields.owner.value, milestone: fields.milestone.disabled ? 0 : Number(fields.milestone.value),
      parent: fields.parent.disabled ? 0 : Number(fields.parent.value),
      labels: fields.labels.value.split(",").map(value => value.trim()).filter(Boolean),
      depends: fields.depends.value.split(/[, ]+/).filter(Boolean).map(value => Number(value.replace(/^DEV-/i, ""))), note: fields.note.value};
    const started = generation, page = editing;
    saving = save.disabled = send.disabled = true;
    stop();
    notice(error, notify ? "Saving and sending…" : "Saving…");
    try {
      const saved = (await request("", body)).items[0];
      if (started !== generation) return;
      displayed = "";
      feedback = !notify ? "Saved." : saved.delivery === "sent" ? "Assignment sent." :
        "Saved. Delivery unconfirmed. Check the conversation before sending again.";
      if (page === editing && panel.classList.contains("active")) back();
    } catch (e) {
      if (started === generation && !scopeChanged(e)) notice(editing ? error : result, e instanceof TypeError ?
        "Connection lost. Check the task and conversation before trying again." : e.message, true);
    } finally {
      if (started === generation) {
        saving = save.disabled = send.disabled = false;
        sync();
      }
    }
  };
  // Only the visible list needs a full snapshot. Other sections use a
  // count-only read. An editor holds its original version until saved.
  let timer, reader, count, displayed, inPage = true, retired = false, mode = "", editing = "";
  function scopeChanged(e) {
    if (e.code !== "task_scope_changed") return false;
    retired = true;
    controller.clear();
    notice(result, e.message, true);
    return true;
  }
  let returnTop = 0, returnFocus = "", feedback = "";
  function report(snapshot) {
    count = updateRailCount(document, "tasks", "Tasks", snapshot, count);
  }
  let failedSince = null;
  function stop() {
    if (failedSince !== null && mode === "list") notice(result, feedback, feedback.includes("unconfirmed"));
    failedSince = null;
    clearTimeout(timer);
    reader?.abort();
    reader = null;
    mode = "";
  }
  async function refresh() {
    if (!mode || reader) return;
    const active = reader = new AbortController();
    const signal = AbortSignal.any([active.signal, AbortSignal.timeout(policy.detailsDeadlineMs)]);
    try {
      if (mode === "count") {
        const data = await request("?count=1", null, signal);
        signal.throwIfAborted();
        failedSince = null;
        report(data);
        return;
      }
      if (!displayed || !editing) {
        const data = await request("", null, signal);
        signal.throwIfAborted();
        const snapshot = JSON.stringify(data);
        if (snapshot !== displayed) {
          if (data.items.some(t => t.kind === "milestone" && !t.progress)) {
            throw new Error("The task editor changed. Reload the page before editing.");
          }
          board = data;
          populate();
          displayed = snapshot;
        }
        report({known: true, value: data.items.filter(t => t.kind !== "milestone" && !["done","dropped"].includes(t.status)).length});
      }
      failedSince = null;
      if (editing) {
        const data = editing === "new" ? null : await request("?id=" + editing, null, signal);
        signal.throwIfAborted();
        if (!data && board.readOnly) throw new Error("This list is read only.");
        edit(data);
      } else {
        notice(result, feedback, feedback.includes("unconfirmed"));
        if (!feedback.includes("unconfirmed")) feedback = "";
      }
    } catch (e) {
      if (reader !== active || scopeChanged(e)) return;
      const transport = e.name === "TimeoutError" || e instanceof TypeError;
      if (mode !== "detail" && (transport || e.status >= 500 || e.status === 408 || e.status === 429)) {
        // Keep the last snapshot and count through brief background failures.
        failedSince ??= Date.now();
        if (mode === "list" && feedback) notice(result, feedback, feedback.includes("unconfirmed"));
        if (Date.now() - failedSince < policy.warningMs) return;
      } else failedSince = null;
      report(null);
      const message = transport ? "Could not load tasks." : e.message;
      if (mode === "detail") notice(error, message, true);
      else if (mode === "list") {
        const prefix = feedback.includes("unconfirmed") ? feedback + " " : "";
        notice(result, prefix + message + " Retrying automatically.", true);
      }
    } finally {
      if (reader === active) {
        reader = null;
        if (mode !== "detail") timer = setTimeout(refresh, policy.detailsMs);
      }
    }
  }
  function sync() {
    if (retired) return;
    const visible = inPage && !document.hidden;
    const selected = panel.classList.contains("active");
    const route = /^#tasks\/(tree|priority|milestones)(?:\/(new|[1-9][0-9]*))?$/.exec(location.hash);
    const target = route?.[2] || "", selectedView = route?.[1] || "tree";
    if (selected && (view !== selectedView || editing !== target)) {
      stop();
      if (view !== selectedView) selectView(selectedView);
      if (editing !== target) {
        current = null;
        form.reset();
        form.hidden = byID("task-activity").hidden = true;
        notice(error, "");
        if (target) {
          returnTop = panel.scrollTop;
          returnFocus = document.activeElement?.dataset.taskFocus || "";
          byID("task-back").href = taskURL();
          byID("task-heading").textContent = target === "new" ? "New item" : ref(target);
          feedback = "";
        }
        editing = target;
        detail.hidden = !target;
        byID("task-board").hidden = Boolean(target);
        panel.scrollTop = target ? 0 : returnTop;
        if (target) byID("task-heading").focus({preventScroll: true});
        else (list.querySelector('[data-task-focus="' + returnFocus + '"]') || add).focus({preventScroll: true});
      }
    }
    const next = !visible || saving ? "" : !selected ? "count" :
      !editing ? "list" : form.hidden && error.hidden ? "detail" : "";
    if (mode === next) return;
    stop();
    mode = next;
    if (mode) void refresh();
  }
  function open(href) {
    history.pushState({fromTaskList: true}, "", href);
    sync();
  }
  function back() {
    if (history.state?.fromTaskList) history.back();
    else {
      history.replaceState(history.state, "", taskURL());
      sync();
    }
  }
  list.onclick = event => {
    const row = event.target.closest("a.task-row");
    if (!row || event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    open(row.href);
  };
  byID("task-back").onclick = event => {
    if (event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    back();
  };
  add.onclick = () => open(taskURL("new"));
  filters.oninput = render;
  document.addEventListener("session-section-change", sync);
  document.addEventListener("visibilitychange", sync);
  window.addEventListener("pagehide", () => { inPage = false; stop(); });
  window.addEventListener("pageshow", () => { inPage = true; sync(); });
  queueMicrotask(sync);
  const controller = {
    clear() {
      ++generation;
      stop();
      saving = save.disabled = send.disabled = false;
      editing = feedback = returnFocus = displayed = "";
      collapsed.clear();
      count = null;
      report(null);
      board = current = null;
      detail.hidden = form.hidden = byID("task-activity").hidden = true;
      byID("task-board").hidden = false;
      form.reset();
      add.hidden = true;
      for (const select of panel.querySelectorAll("select")) select.replaceChildren();
      for (const id of ["task-labels", "task-history", "task-heading", "task-delivery", "tasks-summary", "tasks-list"]) byID(id).replaceChildren();
      search.value = "";
      notice(result, "");
      notice(error, "");
    },
  };
  return controller;
};
