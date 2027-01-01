const terminal = item => Boolean(item.result) || ["terminal", "archived"].includes(item.phase);
const notificationReady = item => terminal(item) && ["pending", "held", "submitting"].includes(item.notification?.state);
const text = (element, value) => { if (element.textContent !== String(value)) element.textContent = String(value); };
const words = value => typeof value === "string" ? value.replaceAll(/([a-z])([A-Z])/g, "$1 $2").replaceAll(/[_-]/g, " ") : "Unknown";
const title = value => { const valueText = words(value); return valueText.charAt(0).toUpperCase() + valueText.slice(1); };
const time = value => value && Number.isFinite(Date.parse(value)) ? new Date(value).toLocaleString() : "Unknown";

export function monitorSummary(items, {member, threadId, current = true}, stale = false) {
  const relevant = items.filter(item => item.recipient?.current === true && item.recipient.threadId === threadId &&
    item.recipient.member === (member || "lead") && Boolean(threadId) && current);
  return {
    monitoring: stale ? 0 : relevant.filter(item => !terminal(item) && item.phase === "observing" && item.effective === true &&
      item.health?.supported === true && item.health.state === "current" && item.notification?.state !== "canceled").length,
    ready: relevant.filter(notificationReady).length,
  };
}

export function monitorState(item, stale = false) {
  if (terminal(item)) return item.result ? title(item.result.outcome) : title(item.phase);
  const phase = title(item.phase);
  if (stale) return `${phase} · Last known state`;
  const health = {pending: "Awaiting first observation", held: "Observation held", stale: "Last known state", unknown: "Activity unknown"}[item.health?.state];
  return health ? `${phase} · ${health}` : phase;
}

export function monitorSourceURL(value) {
  try {
    const url = new URL(value);
    return url.protocol === "https:" && url.hostname === "github.com" && !url.port && !url.username && !url.password &&
      !url.search && !url.hash && /^\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\/actions\/runs\/[1-9][0-9]*(?:\/attempts\/[1-9][0-9]*)?$/.test(url.pathname) ? url.href : null;
  } catch { return null; }
}

// This is a presentation read. It shares page admission/cancellation and never
// loads a worker, polls a source or treats a notification as native activity.
export function mountMonitors({slug, request, reads, selection, createNotice, visible, demandOnly = false,
  document: page = document, window: browser = window}) {
  const root = page.getElementById("monitors");
  if (!root) return null;
  const status = root.querySelector("[data-monitor-status]"), warning = root.querySelector("[data-monitor-warning]");
  const current = root.querySelector("[data-monitor-current]"), history = root.querySelector("[data-monitor-history]");
  const historyLabel = root.querySelector("[data-monitor-history-label]");
  const rowCache = new Map();
  let failures = 0, saved = null, availability = "loading", failed = false, successfulAt = -Infinity;
  let pending = null, generation = 0, timer = null, staleTimer = null, paused = false;
  const binding = () => JSON.stringify(selection());
  let selected = binding(), holdIndicators = false;
  const stale = () => paused || failed || !selection().current || binding() !== selected || Date.now() - successfulAt > 30_000;
  const relevantDisplay = () => !page.hidden && !reads.paused && !paused &&
    (visible ? visible() : ["codex", "team"].some(id => page.getElementById(id)?.classList.contains("active")) ||
      page.getElementById("resources")?.classList.contains("active") && !root.hidden);
  const notice = createNotice({render: state => {
    warning.hidden = demandOnly || !state.warning || availability === "unsupported";
    text(warning, "Couldn’t refresh monitors.");
  }});
  const node = (tag, className = "", value = "") => {
    const element = page.createElement(tag); element.className = className; text(element, value); return element;
  };
  const notification = item => !item.notification?.state || item.notification.state === "none" ? "No notification" : `Notification ${words(item.notification.state)}`;
  const updateRow = item => {
    let row = rowCache.get(item.id);
    if (!row) {
      const element = node("tr"); element.dataset.monitorId = item.id;
      const description = node("td"), details = node("details"), summary = node("summary"), fields = node("dl", "monitor-fields");
      details.append(summary, fields); description.append(details);
      const state = node("td"), phase = node("span"), delivery = node("small", "muted monitor-delivery");
      state.append(phase, delivery);
      const checked = node("td"), recipient = node("td");
      element.append(description, state, checked, recipient);
      row = {element, summary, fields, phase, delivery, checked, recipient, fieldNodes: new Map()}; rowCache.set(item.id, row);
    }
    text(row.summary, item.label || item.id);
    text(row.phase, monitorState(item, stale()));
    text(row.delivery, notification(item));
    text(row.checked, time(item.health?.observedAt));
    text(row.recipient, `${item.recipient?.member || "Unknown"}${item.recipient?.current ? "" : " (previous conversation)"}`);
    const source = item.source || {}, result = item.result || {}, health = item.health || {};
    const fields = [
      ["Monitor ID", item.id], ["Observer", item.executionOwner === "runtime-ci" ? "Runtime CI observer" : item.executionOwner === "runtime-local" ? "Session service" : "Native utility"],
      ["Registered", time(item.createdAt)], ["Source", source.provider || source.kind], ["Repository", source.repository],
      ["Workflow", source.workflowId], ["Run", source.runId], ["Attempt", source.runAttempt],
      ["Commit", source.commit], ["Revision", source.revision], ["Owner", `${item.owner?.member || "Unknown"} · ${item.owner?.threadId || "Unknown"}`],
      ["Recipient", `${item.recipient?.member || "Unknown"} · ${item.recipient?.threadId || "Unknown"}`],
      ["Health", health.supported === false ? "This observer does not report live activity." : title(health.state)],
      ["Last observation", time(health.observedAt)], ["Last attempt", time(health.lastAttemptAt)],
      ["Outcome", result.outcome ? title(result.outcome) : null], ["Conclusion", result.conclusion],
      ["Elapsed", Number.isFinite(result.elapsedMillis) ? `${(result.elapsedMillis / 1000).toFixed(1)} s` : null],
      ["Detail", result.detail], ["Exit status", result.exitStatus], ["Result recorded", result.recordedAt ? time(result.recordedAt) : null],
      ["Notification", notification(item)], ["Observation detail", health.reason], ["Notification detail", item.notification?.reason],
    ];
    const url = monitorSourceURL(source.url);
    if (url) fields.push(["Source link", url]);
    const kept = new Set();
    for (const [label, value] of fields) {
      if (value === undefined || value === null || value === "") continue;
      kept.add(label);
      let field = row.fieldNodes.get(label);
      if (!field) {
        const term = node("dt", "", label), description = node("dd");
        field = {term, description}; row.fieldNodes.set(label, field); row.fields.append(term, description);
      }
      if (label === "Source link") {
        let link = field.description.querySelector("a");
        if (!link) { link = node("a", "", "View workflow run"); link.target = "_blank"; link.rel = "noopener noreferrer"; field.description.replaceChildren(link); }
        link.href = url;
      } else text(field.description, value);
    }
    for (const [label, field] of row.fieldNodes) if (!kept.has(label)) {
      field.term.remove(); field.description.remove(); row.fieldNodes.delete(label);
    }
    return row.element;
  };
  const renderTable = (container, items) => {
    let table = container.querySelector("table"), tbody;
    if (!table) {
      table = node("table", "monitor-table");
      const thead = node("thead"), header = node("tr");
      for (const label of ["Monitor", "State", "Last checked", "Recipient"]) {
        const th = node("th", "", label); th.scope = "col"; header.append(th);
      }
      thead.append(header); tbody = node("tbody"); table.append(thead, tbody); container.append(table);
    } else tbody = table.tBodies[0];
    for (const [index, item] of items.entries()) {
      const row = updateRow(item);
      if (tbody.children[index] !== row) tbody.insertBefore(row, tbody.children[index] || null);
    }
    const ids = new Set(items.map(item => item.id));
    for (const row of [...tbody.children]) if (!ids.has(row.dataset.monitorId)) row.remove();
    container.hidden = items.length === 0;
  };
  const renderIndicator = (element, target) => {
    const retained = holdIndicators && target.current !== false && selection().current && binding() === selected;
    const lastKnown = retained && (failed || Date.now() - successfulAt > 30_000);
    const summary = monitorSummary(saved?.items || [], target, !retained && stale());
    const links = [];
    if (summary.monitoring && lastKnown) {
      links.push([`Last count ${summary.monitoring}`, `Last known monitor count: ${summary.monitoring}. View monitors.`]);
    } else if (summary.monitoring) links.push([`Monitoring ${summary.monitoring}`, `${target.member || "lead"}: ${summary.monitoring} active ${summary.monitoring === 1 ? "monitor" : "monitors"}. View monitors.`]);
    if (summary.ready) links.push([summary.ready === 1 ? "Result ready" : "Results ready", `${target.member || "lead"}: ${summary.ready} monitor ${summary.ready === 1 ? "result" : "results"} awaiting notification. View monitors.`]);
    const signature = JSON.stringify(links);
    if (element.dataset.monitorContent !== signature) {
      element.dataset.monitorContent = signature; element.replaceChildren();
      for (const [label, accessible] of links) {
        const link = node("a", "", label); link.href = "#monitors"; link.setAttribute("aria-label", accessible);
        element.append(page.createTextNode(" · "), link);
      }
    }
    element.hidden = links.length === 0;
  };
  const render = () => {
    const items = saved?.items || [], active = items.filter(item => !terminal(item) || notificationReady(item));
    const completed = items.filter(item => terminal(item) && !notificationReady(item));
    const focus = page.activeElement, focusedRow = focus?.closest("[data-monitor-id]");
    const focusedItem = focusedRow && items.find(item => item.id === focusedRow.dataset.monitorId);
    if (focusedItem && terminal(focusedItem) && !notificationReady(focusedItem)) history.open = true;
    renderTable(current, active); renderTable(history.querySelector("[data-monitor-completed]"), completed);
    history.hidden = completed.length === 0; text(historyLabel, `Completed monitors (${completed.length})`);
    if (focusedItem && focusedRow.contains(focus) && page.activeElement !== focus) focus.focus({preventScroll: true});
    const retained = new Set(items.map(item => item.id));
    for (const [id] of rowCache) if (!retained.has(id)) rowCache.delete(id);
    const message = demandOnly && !selection().current ? "" :
      availability === "unsupported" ? "Monitor visibility is not supported by this server." :
      demandOnly && availability === "unavailable" ? "Reopen Monitors to try again." :
      !saved ? "" : stale() ? `Last updated ${time(saved.observedAt)} · ${items.length} ${items.length === 1 ? "monitor" : "monitors"}` : items.length ?
          `${items.length} ${items.length === 1 ? "monitor" : "monitors"} · Updated ${time(saved.observedAt)}` : "No registered monitors.";
    text(status, message);
    status.hidden = !message;
    root.classList.toggle("monitor-stale", Boolean(saved) && stale());
    renderIndicators();
  };
  const renderIndicators = () => {
    page.querySelectorAll("[data-monitor-indicator]").forEach(element => {
      const row = element.closest("[data-team-stats]");
      // A protected team’s monitor request belongs to the lead. Its reply
      // must never populate the selected peer’s Activity bar.
      if (!row && element.closest("[data-protected-member]")) {
        renderIndicator(element, {current: false});
        return;
      }
      renderIndicator(element, row ? {member: row.dataset.teamStats, threadId: row.dataset.monitorThread || (row.dataset.teamStats === "lead" ? selection().threadId : undefined)} : selection());
    });
  };
  const schedule = () => {
    browser.clearTimeout(timer); timer = null;
    if (!demandOnly && relevantDisplay()) timer = browser.setTimeout(() => { void refresh(); }, 15_000);
  };
  const refresh = async () => {
    if (!relevantDisplay() || !selection().current) return;
    if (binding() !== selected) selectionChanged();
    if (pending) return pending.promise;
    const read = reads.begin(), controller = new AbortController(), ticket = generation, key = selected;
    read.signal.addEventListener("abort", () => controller.abort(read.signal.reason), {once: true});
    const fresh = () => pending === operation && generation === ticket && selected === key && binding() === key &&
      read.isCurrent() && !controller.signal.aborted && !paused && selection().current;
    const operation = {controller, promise: null}; pending = operation; notice.begin();
    operation.promise = (async () => {
      try {
        const target = selection(), headers = {"X-Session-Observation": target.observation};
        const abort = new Promise((_, reject) => controller.signal.addEventListener("abort", () => reject(controller.signal.reason || new DOMException("Canceled", "AbortError")), {once: true}));
        const result = await Promise.race([request(`/api/sessions/${encodeURIComponent(slug)}/monitors${target.member ? `?member=${encodeURIComponent(target.member)}` : ""}`,
          {headers, signal: controller.signal}), abort]);
        if (!fresh()) return;
        if (!result || result.observation !== target.observation || !["available", "unavailable", "unsupported"].includes(result.availability)) throw new Error("Couldn’t refresh monitors.");
        availability = result.availability;
        if (availability === "unsupported") saved = null;
        if (availability === "available") {
          if (!Array.isArray(result.items)) throw new Error("Couldn’t refresh monitors.");
          holdIndicators = false;
          saved = result; successfulAt = Date.now(); failures = 0; failed = false; notice.success();
          browser.clearTimeout(staleTimer); staleTimer = browser.setTimeout(render, 30_001);
        } else { failed = ++failures > 1; notice.failure(new Error("Couldn’t refresh monitors.")); }
      } catch (error) {
        if (pending !== operation || generation !== ticket || binding() !== key || !read.isCurrent() || paused || !selection().current) return;
        if ([401, 403, 404, 405, 501].includes(error.status)) saved = null;
        availability = !demandOnly && [404, 405, 501].includes(error.status) ? "unsupported" : "unavailable";
        failed = ++failures > 1; notice.failure(new Error("Couldn’t refresh monitors."));
      } finally {
        read.finish();
        if (pending === operation) { pending = null; render(); schedule(); }
      }
    })();
    return operation.promise;
  };
  const selectionChanged = () => {
    if (selected === binding()) return;
    holdIndicators = false;
    selected = binding(); ++generation; pending?.controller.abort(); pending = null;
    saved = null; availability = "loading"; failures = 0; failed = false; successfulAt = -Infinity;
    render(); void refresh();
  };
  const suspend = (keepIndicators = false) => {
    holdIndicators = keepIndicators && Boolean(saved);
    paused = true; ++generation; pending?.controller.abort(); pending = null;
    browser.clearTimeout(timer);
    if (!holdIndicators) browser.clearTimeout(staleTimer);
    notice.cancel(); render();
  };
  const resume = () => {
    if (page.hidden || reads.paused) return;
    paused = false; selectionChanged(); render(); void refresh();
  };
  // Detail refresh may replace Team rows. Observe only row insertion, avoiding
  // activity/statistic mutations and this module's own indicator updates.
  const team = page.getElementById("team");
  if (team) new browser.MutationObserver(records => {
    if (records.some(record => [...record.addedNodes].some(node => node.nodeType === 1 &&
      (node.matches("[data-team-stats]") || node.querySelector("[data-team-stats]"))))) render();
  }).observe(team, {childList: true, subtree: true});
  page.addEventListener("session-transcript-filter-change", renderIndicators);
  page.addEventListener("session-section-change", () => { render(); void refresh(); schedule(); });
  render(); if (page.hidden || reads.paused) suspend(); else void refresh();
  return {render, refresh, suspend, resume, selectionChanged};
}
