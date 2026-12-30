const editorAsset = "/static/review-editor.js";
let editorModule;
const node = (tag, className, text) => {
  const element = document.createElement(tag);
  if (className) element.className = className;
  if (text !== undefined) element.textContent = text;
  return element;
};
const button = (label, action, className = "quiet") => {
  const result = node("button", className, label);
  result.type = "button";
  result.addEventListener("click", action);
  return result;
};
const folderIcon = () => {
  const icon = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  icon.classList.add("repository-folder-icon");
  icon.setAttribute("viewBox", "0 0 20 20");
  icon.setAttribute("aria-hidden", "true"); icon.setAttribute("focusable", "false");
  for (const [state, shape] of [
    ["closed", "M2.5 5h5l2 2h8v10h-15Z"],
    ["open", "M2.5 16V5h5l2 2h7v3M2.5 16l2-6h13l-2 6Z"],
  ]) {
    const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
    path.classList.add("repository-folder-" + state); path.setAttribute("d", shape);
    icon.append(path);
  }
  return icon;
};
const short = sha => String(sha || "").slice(0, 10);
const normalClick = event => event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey;
const request = async (url, options = {}) => {
  const response = await fetch(url, {credentials: "same-origin", ...options});
  const payload = await response.json();
  if (!response.ok) throw Object.assign(new Error(payload.error || "Review request failed (" + response.status + ")"), {status: response.status, code: payload.code});
  return payload;
};
const readMode = () => {
  try { return localStorage.getItem("repository-review-mode") === "split" ? "split" : "unified"; }
  catch (_) { return "unified"; }
};
const routeKeys = ["repository", "review", "snapshot", "kind", "commit", "file", "view", "layout", "version"];
export function reviewRoute(href, fallbackLayout = "unified") {
  const url = new URL(href);
  const line = /^#(old|new)-L([1-9][0-9]*)$/.exec(url.hash);
  return {
    repository: url.searchParams.get("repository") || "",
    review: url.searchParams.get("review") || "",
    snapshot: url.searchParams.get("snapshot") || "",
    kind: ["staged", "unstaged"].includes(url.searchParams.get("kind")) ? url.searchParams.get("kind") : "",
    commit: url.searchParams.get("commit") || "",
    file: url.searchParams.get("file") || "",
    view: url.searchParams.get("view") === "file" ? "file" : "diff",
    layout: ["split", "unified"].includes(url.searchParams.get("layout")) ? url.searchParams.get("layout") : fallbackLayout,
    version: ["old", "new"].includes(url.searchParams.get("version")) ? url.searchParams.get("version") : "",
    line: line && Number.isSafeInteger(Number(line[2])) ? {side: line[1], number: Number(line[2])} : null,
  };
}
export function reviewURL(href, route = {}) {
  const url = new URL(href);
  for (const key of routeKeys) url.searchParams.delete(key);
  url.searchParams.set("tab", "repositories");
  for (const key of routeKeys) if (route[key]) url.searchParams.set(key, route[key]);
  url.hash = route.line ? route.line.side + "-L" + route.line.number : "";
  return url.href;
}
export function fileStatus(status) {
  return ({A: ["added", "Added"], M: ["modified", "Modified"], D: ["deleted", "Deleted"],
    R: ["renamed", "Renamed"], C: ["copied", "Copied"], T: ["type", "Type changed"]})[String(status)[0]] || ["other", "Changed"];
}
const countParts = (stats, total) => {
  if (!stats) return [];
  if (!total && stats.countsPending) return [{text: stats.countsUnavailable ? "Line counts unavailable" : "Loading line counts…"}];
  if (!total && (stats.additions === null || stats.deletions === null)) return [{text: stats.limited ? "Not compared" : "Binary"}];
  const parts = [];
  if (total) parts.push({text: stats.files + " changed " + (stats.files === 1 ? "file" : "files")});
  if (!total || !(stats.lineCountsIncomplete || stats.limitedFiles)) parts.push({text: "+" + Number(stats.additions || 0).toLocaleString(), className: "repository-additions"},
    {text: "−" + Number(stats.deletions || 0).toLocaleString(), className: "repository-deletions"});
  if (total && stats.binaryFiles) parts.push({text: stats.binaryFiles + " binary " + (stats.binaryFiles === 1 ? "file" : "files")});
  if (total && stats.pendingFiles) parts.push({text: stats.countsUnavailable ? "Line counts unavailable" : "Loading line counts…"});
  if (total && stats.limitedFiles) parts.push({text: stats.limitedFiles + " not compared"});
  return parts;
};
export function changeCounts(stats, total = false) {
  return countParts(stats, total).map(part => part.text).join(" · ");
}
export function historyHasPages(history) {
  return history.page > 0 || history.hasMore;
}
const counts = (element, stats, total = false) => {
  countParts(stats, total).forEach((part, index) => {
    if (index) element.append(" · ");
    element.append(part.className ? node("span", part.className, part.text) : document.createTextNode(part.text));
  });
  return element;
};
export function fullFileVersion(file, requested) {
  if (file.newMode === "000000") return "old";
  if (file.oldMode === "000000") return "new";
  return requested === "old" ? "old" : "new";
}

export const largeDiff = file => Number.isFinite(file.additions) && Number.isFinite(file.deletions) && file.additions + file.deletions > 2000;

export function mount({slug, nonce, element, createCopyButton, requestReview = request, onComparisonChange = () => {}}) {
  if (!document.querySelector('link[data-repository-review-styles]')) {
    const sheet = node("link"); sheet.rel = "stylesheet"; sheet.href = "/static/repository-review.css?v=3";
    sheet.dataset.repositoryReviewStyles = "true"; document.head.append(sheet);
  }
  const preload = () => {
    editorModule ||= import(editorAsset).catch(error => { editorModule = null; throw error; });
    return editorModule;
  };
  const overview = node("div", "repository-overview"); overview.append(...element.childNodes);
  const review = node("section", "repository-comparison"); review.hidden = true;
  element.append(overview, review);
  const states = new Map(), collapseChoices = new Map(), reads = new Set();
  let paused = false, readGeneration = 0, observation = 0;
  const read = async (path, options = {}) => {
    const abort = new AbortController(); reads.add(abort);
    const cancel = () => abort.abort();
    options.signal?.addEventListener("abort", cancel, {once: true});
    if (paused || destroyed || options.signal?.aborted) abort.abort();
    const timer = setTimeout(cancel, 15000);
    try { return await requestReview(path, {...options, signal: abort.signal}); }
    finally { clearTimeout(timer); reads.delete(abort); options.signal?.removeEventListener("abort", cancel); }
  };
  let active = null, sequence = 0, checking = false, destroyed = false;
  let opening = null, latestCapture = null;
  let route = reviewRoute(location.href, readMode());
  const historyQueue = new Set();
  let historyScheduled = false, historyJobs = 0;
  const url = (operation, id, values = {}) => {
    const query = new URLSearchParams();
    if (id) query.set("repository", id);
    for (const [key, value] of Object.entries(values)) for (const item of Array.isArray(value) ? value : [value]) {
      if (item !== undefined && item !== null && item !== "") query.append(key, String(item));
    }
    return "/api/sessions/" + encodeURIComponent(slug) + "/repository-" + operation + "?" + query;
  };
  const showFailure = (target, error) => target.replaceChildren(node("p", "notice warning", error.message));
  const copy = (text, label) => createCopyButton({text, label});
  const link = (text, href, action, className = "") => {
    const result = node("a", className, text); result.href = href;
    result.addEventListener("click", event => {
      if (!normalClick(event)) return;
      event.preventDefault(); action();
    });
    return result;
  };
  const setRoute = (next, replace = false) => {
    route = next;
    const href = reviewURL(location.href, next);
    if (href !== location.href) history[replace ? "replaceState" : "pushState"](null, "", href);
    refreshLinks();
  };
  const comparisonRoute = (state, commit = null) => ({
    repository: state.id, review: state.review, commit: commit?.sha || "", view: "diff", layout: readMode(),
  });
  const destroyEditors = () => {
    opening?.abort(); opening = null;
    if (!active) return;
    active.observer?.disconnect(); active.abort.abort();
    for (const record of active.sections.values()) { ++record.generation; record.editor?.destroy(); }
  };
  const markChanged = (state, head) => {
    state.latestHead = state.card.hasAttribute("data-checkout-absent") ? "" : head;
    state.card.querySelector(".repository-head-change").hidden = true;
    if (active?.state === state) {
      active.changed.hidden = Boolean(active.kind) || !state.latestHead || active.historyHead === state.latestHead;
    }
  };
  const observeHead = (state, head, ticket, version = head) => {
    if (!head || ticket < (state.observedAt || 0)) return;
    state.observedAt = ticket; state.latestVersion = version || head; markChanged(state, head);
  };
  const historySummaryTarget = state => {
    const heading = state.card.querySelector(".repository-history")?.querySelector("summary");
    if (!heading) return null;
    let target = heading.querySelector("[data-repository-history-summary]");
    if (!target) {
      target = node("span", "repository-history-summary muted", "Loading totals…");
      target.dataset.repositoryHistorySummary = "";
      heading.append(" ", target);
    }
    return target;
  };
  const historyFailure = (state, error) => {
    const summary = historySummaryTarget(state);
    if (summary) { summary.classList.add("muted"); summary.textContent = "Totals unavailable"; }
    showFailure(state.card.querySelector("[data-repository-commits]"), error);
  };
  const renderHistorySummary = (state, payload) => {
    const summary = historySummaryTarget(state);
    const available = !payload.summaryError && payload.summary &&
      Number.isSafeInteger(payload.summary.commitCount) && payload.summary.stats;
    if (summary) {
      summary.replaceChildren();
      if (available) summary.classList.remove("muted"); else summary.classList.add("muted");
      if (available) {
        const total = payload.summary.commitCount;
        summary.append(total.toLocaleString() + (total === 1 ? " commit" : " commits") + " · ");
        counts(summary, payload.summary.stats, true);
      } else if (payload.summaryErrorCode === "review_limit") {
        summary.textContent = "Comparison too large for totals. Check the review base.";
      } else summary.textContent = payload.summaryDeferred ? "Loading totals…" : "Totals unavailable";
    }
    return available;
  };
  const loadHistorySummary = async (state, payload) => {
    state.pendingSummary = payload;
    const generation = readGeneration;
    const ticket = state.summaryTicket = (state.summaryTicket || 0) + 1;
    try {
      const summary = await read(url("summary", state.id, {snapshot: payload.snapshot}));
      if (destroyed || paused || generation !== readGeneration || state.snapshot !== payload.snapshot || state.summaryTicket !== ticket || !states.has(state.id)) return;
      state.pendingSummary = null;
      renderHistorySummary(state, {summary});
    } catch (error) {
      if (!destroyed && !paused && generation === readGeneration && state.snapshot === payload.snapshot && state.summaryTicket === ticket && states.has(state.id)) {
        state.pendingSummary = null;
        renderHistorySummary(state, {summaryError: error.message, summaryErrorCode: error.code});
      }
    }
  };
  const renderHistory = (state, payload) => {
    state.summaryTicket = (state.summaryTicket || 0) + 1;
    state.pendingSummary = null;
    state.snapshot = payload.snapshot; state.review = payload.review;
    state.loadedVersion = payload.comparisonVersion || payload.pair.head;
    state.pair = payload.pair; state.page = payload.history.page;
    state.origin = payload.origin || null;
    const branch = state.card.querySelector("[data-review-branch]");
    const compare = link("Compare", reviewURL(location.href, comparisonRoute(state)),
      () => navigate(comparisonRoute(state)));
    compare.dataset.reviewBranch = "";
    branch.replaceWith(compare);
    const target = state.card.querySelector("[data-repository-commits]");
    const list = node("ol", "repository-commit-list");
    for (const commit of payload.history.commits) {
      const item = node("li", "repository-commit");
      const row = node("div", "repository-commit-row");
      const subjectGroup = node("div", "repository-commit-subject-group");
      const next = comparisonRoute(state, commit);
      const subject = link(commit.subject || "(No commit subject)", reviewURL(location.href, next),
        () => navigate(next, commit), "repository-commit-subject");
      subjectGroup.append(subject);
      if (commit.body) {
        const body = node("pre", "repository-commit-message", commit.body); body.hidden = true;
        body.id = "commit-body-" + state.id + "-" + commit.id;
        const expand = button("…", () => {
          body.hidden = !body.hidden; expand.setAttribute("aria-expanded", String(!body.hidden));
        }, "repository-commit-expand quiet");
        expand.setAttribute("aria-label", "Show commit message");
        expand.setAttribute("aria-controls", body.id); expand.setAttribute("aria-expanded", "false");
        subjectGroup.append(expand); item.append(body);
      }
      const identity = node("div", "repository-commit-identity");
      identity.append(node("code", "repository-commit-sha", short(commit.sha)), copy(commit.sha, "Copy commit hash"));
      if (commit.url) {
        const external = node("a", "repository-commit-link", "↗");
        external.href = commit.url; external.target = "_blank"; external.rel = "noreferrer";
        const originLabel = state.origin?.label || "repository origin";
        external.title = "View commit on " + originLabel;
        external.setAttribute("aria-label", "View commit " + short(commit.sha) + " on " + originLabel);
        identity.append(external);
      }
      row.append(subjectGroup, identity); item.prepend(row); list.append(item);
    }
    const available = renderHistorySummary(state, payload);
    target.replaceChildren(node("p", "muted repository-history-base", short(payload.pair.base) + " → " +
      short(payload.pair.head) + " · " + payload.pair.baseLabel));
    if (!available && !payload.summaryDeferred) target.append(node("p", "notice warning", payload.summaryError || "Comparison totals are unavailable."));
    if (payload.pair.warning) target.append(node("p", "notice warning", payload.pair.warning));
    target.append(list);
    if (!payload.history.commits.length) target.append(node("p", "muted", "No commits in this comparison."));
    if (historyHasPages(payload.history)) {
      const pagination = node("nav", "repository-pagination"); pagination.setAttribute("aria-label", "Commit history pages");
      const previous = button("Previous", () => loadHistory(state, state.page - 1)); previous.disabled = state.page === 0;
      const next = button("Next", () => loadHistory(state, state.page + 1)); next.disabled = !payload.history.hasMore;
      pagination.append(previous, node("span", "muted", "Page " + (state.page + 1)), next); target.append(pagination);
    }
    markChanged(state, state.latestHead || payload.pair.head);
    if (payload.summaryDeferred) void loadHistorySummary(state, payload);

  };
  const loadingHistory = (state, value) => {
    state.loading = value; state.card.querySelector("[data-review-refresh]").disabled = value;
    if (!value && state.refreshAgain) {
      state.refreshAgain = false;
      if (!state.attempted || state.loadedVersion !== state.latestVersion) queueHistory(state);
    }
  };
  const loadHistory = async (state, page = 0, refresh = false) => {
    if (state.loading || destroyed || paused || (!refresh && !state.snapshot)) return false;
    const generation = readGeneration, ticket = ++observation, checkoutEpoch = state.checkoutEpoch;
    const saved = state.card.hasAttribute("data-checkout-absent");
    const isCurrent = () => states.get(state.id) === state && !destroyed && !paused &&
      generation === readGeneration && checkoutEpoch === state.checkoutEpoch;
    loadingHistory(state, true);
    state.attempted = true; state.attemptedVersion = state.latestVersion || state.latestHead;
    try {
      const payload = await read(url("history", state.id, {page, snapshot: refresh ? "" : state.snapshot, saved: saved ? "1" : ""}));
      if (!isCurrent()) return false;
      if (refresh && !saved) {
        observeHead(state, payload.pair.head, ticket, payload.comparisonVersion);
        if (state.latestVersion !== (payload.comparisonVersion || payload.pair.head)) { state.refreshAgain = true; return false; }
      }
      state.attemptedVersion = payload.comparisonVersion || payload.pair.head;
      renderHistory(state, payload);
      return true;
    } catch (error) { if (isCurrent()) historyFailure(state, error); return false; }
    finally { loadingHistory(state, false); }
  };
  const captureWorktree = async (state, kind) => {
    if (state.card.hasAttribute("data-checkout-absent") || state.capture || states.get(state.id) !== state || paused || destroyed ||
        document.hidden || !element.classList.contains("active")) return;
    const capture = Symbol();
    // A card owns its pending controls. Only the latest click can open a review.
    state.capture = latestCapture = capture;
    const source = route, generation = readGeneration, ticket = sequence, href = location.href;
    const isCurrent = () => latestCapture === capture && !destroyed && !paused && !document.hidden && element.classList.contains("active") &&
      readGeneration === generation && sequence === ticket && route === source && location.href === href &&
      states.get(state.id) === state && !state.card.hasAttribute("data-checkout-absent");
    const controls = [...state.card.querySelectorAll("[data-review-worktree]")];
    state.card.querySelector("[data-worktree-capture-error]")?.remove();
    controls.forEach(control => { control.disabled = true; });
    try {
      const payload = await read(url("comparison", state.id), {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({kind})});
      if (!isCurrent()) return;
      if (payload?.ephemeral !== true || payload.kind !== kind || typeof payload.snapshot !== "string" ||
          !/^[0-9a-f]{32}$/.test(payload.snapshot) || !payload.pair || !payload.stats ||
          !(payload.files === null || Array.isArray(payload.files))) {
        throw new Error("Invalid worktree comparison.");
      }
      setRoute({repository: state.id, snapshot: payload.snapshot, review: "", commit: "", kind, view: "diff", layout: source.layout});
      void openComparison(state, null, payload);
    } catch (error) {
      if (!isCurrent()) return;
      if (review.hidden) {
        const notice = node("p", "notice warning", error.message);
        notice.dataset.worktreeCaptureError = "";
        state.card.querySelector(".repository-review-actions").after(notice);
      }
      else {
        review.querySelector("[data-worktree-capture-error]")?.remove();
        const notice = node("p", "notice warning", error.message);
        notice.dataset.worktreeCaptureError = "";
        review.prepend(notice);
      }
    }
    finally {
      if (latestCapture === capture) latestCapture = null;
      if (state.capture === capture) {
        state.capture = null;
        controls.forEach(control => { control.disabled = false; });
      }
    }
  };
  const historyVisible = state => state.visible && (!state.card.hasAttribute("data-checkout-absent") ||
    !state.card.closest('details[data-repository-section="retained"]:not([open])'));
  const flushHistories = () => {
    historyScheduled = false;
    if (paused || destroyed) return;
    for (const state of historyQueue) {
      if (historyJobs >= 2) break;
      historyQueue.delete(state);
      if (!states.has(state.id) || !historyVisible(state) || state.loading) continue;
      historyJobs++;
      void loadHistory(state, 0, true).finally(() => {
        historyJobs--;
        if (historyQueue.size && !historyScheduled && !paused && !destroyed) {
          historyScheduled = true; queueMicrotask(flushHistories);
        }
      });
    }
  };
  const queueHistory = state => {
    if (!historyVisible(state)) return;
    if (state.loading) { state.refreshAgain = true; return; }
    historyQueue.add(state);
    if (!historyScheduled && !paused && !destroyed) { historyScheduled = true; queueMicrotask(flushHistories); }
  };
  const needsHistory = state => !state.attempted || Boolean(state.latestVersion && state.attemptedVersion !== state.latestVersion);
  // IntersectionObserver normally schedules the first read when the retained
  // disclosure opens. Keep the same lazy boundary in the no-observer fallback.
  const onDisclosure = event => {
    if (!event.target.matches('details[data-repository-section="retained"][open]')) return;
    for (const card of event.target.querySelectorAll("[data-repository-id]")) {
      const state = states.get(card.dataset.repositoryId);
      if (state && needsHistory(state)) queueHistory(state);
    }
  };
  const cardObserver = typeof IntersectionObserver === "undefined" ? null : new IntersectionObserver(entries => {
    for (const entry of entries) {
      const state = states.get(entry.target.dataset.repositoryId);
      if (!state) continue;
      state.visible = entry.isIntersecting;
      if (state.visible && needsHistory(state)) queueHistory(state);
      else if (!state.visible) historyQueue.delete(state);
    }
  }, {rootMargin: "200px 0px"});
  const metadata = (file, content) => {
    const lines = [];
    if (file.oldPath) lines.push("Renamed from " + file.oldPath);
    if (file.oldMode !== file.newMode) lines.push("Mode: " + file.oldMode + " → " + file.newMode);
    for (const [label, blob] of [["Before", content.before], ["After", content.after]]) {
      if (blob.kind === "absent") lines.push(label + ": file absent");
      if (blob.kind === "symlink") lines.push(label + ": symbolic link target");
      if (blob.kind === "submodule") lines.push(label + ": submodule commit " + blob.text.trim());
      if (blob.binary) lines.push(label + ": binary or non-UTF-8 data (" + blob.bytes.toLocaleString() + " bytes)");
      if (blob.limited) lines.push(label + ": preview omitted (limit: 512 KiB or 12,000 lines; " + blob.bytes.toLocaleString() + " bytes)");
      if (blob.missingNewline) lines.push(label + ": no newline at end of file");
    }
    if (file.warning) lines.push(file.warning);
    return lines;
  };
  const selectedFile = selected => selected.sections.get(route.file) ||
    (!route.file ? selected.sections.values().next().value : null);
  const updateLoadAll = selected => {
    if (!selected.loadAllButton) return;
    const records = [...selected.sections.values()];
    const completed = records.filter(record => record.rendered).length;
    const failures = records.filter(record => record.failure).length;
    selected.loadAllStatus.textContent = selected.loadAllActive ?
      `${completed}/${records.length} diffs loaded${failures ? ` · ${failures} failed` : ""}` : "";
    const idle = selected.jobs === 0 && !selected.fileQueue.size && !records.some(record => record.rendering);
    selected.loadAllButton.textContent = idle && failures && completed + failures === records.length ?
      "Retry failed diffs" : idle && completed + failures < records.length && selected.loadAllActive ?
      "Load remaining diffs" : "Load all diffs";
    selected.loadAllButton.disabled = selected.loadAllActive && !idle;
  };
  const fileRoute = (file, changes = {}) => {
    const next = {...route, file: file.id, line: null, ...changes};
    if (next.view === "file") next.version = fullFileVersion(file, next.version);
    return next;
  };
  const parentRoute = sha => ({repository: route.repository, review: route.review, commit: sha, layout: route.layout});
  const refreshLinks = () => {
    if (!active) return;
    for (const parent of review.querySelectorAll(".repository-parent-link")) parent.href = reviewURL(location.href, parentRoute(parent.dataset.commit));
    for (const record of active.sections.values()) {
      record.nav.href = reviewURL(location.href, fileRoute(record.file));
      record.nav.setAttribute("aria-current", record === selectedFile(active) ? "true" : "false");
      record.fileLink.href = reviewURL(location.href, fileRoute(record.file, {view: "file", version: fullFileVersion(record.file, route.version)}));
      record.diffLink.href = reviewURL(location.href, fileRoute(record.file, {view: "diff", version: ""}));
    }
  };
  const reveal = async (selected, record) => {
    if (active !== selected || selectedFile(selected) !== record) return;
    selected.scroll.scrollTop += record.section.getBoundingClientRect().top - selected.scroll.getBoundingClientRect().top;
    if (route.line && record.editor) {
      const target = route.line;
      const found = await record.editor.revealLine(target.side, target.number);
      if (active !== selected || route.line !== target) return;
      if (found) {
        // CodeMirror finishes its second scroll measurement on the next frame.
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        if (active !== selected || route.line !== target) return;
        const line = record.host.querySelector(".review-linked-line");
        if (line) {
          const covered = record.fileTitle.getBoundingClientRect().bottom + 4 - line.getBoundingClientRect().top;
          if (covered > 0) selected.scroll.scrollTop -= covered;
        }
      }
      selected.lineNotice.hidden = found;
      if (!found) selected.lineNotice.textContent = "This line is not available in the selected file version.";
    }
  };
  const renderFile = async (selected, record) => {
    if (!record.content || record.collapsed || active !== selected || paused) return;
    const fileView = route.view === "file" && record === selectedFile(selected);
    const version = fullFileVersion(record.file, route.version);
    const editorMode = fileView ? "file" : route.layout;
    const key = editorMode + ":" + version;
    if (record.editor && record.editorKey === key) return;
    const content = record.content;
    const generation = ++record.generation;
    record.rendered = false; record.rendering = false;
    record.editor?.destroy(); record.editor = null; record.editorKey = key;
    record.host.replaceChildren();
    const blobs = fileView ? [version === "old" ? content.before : content.after] : [content.before, content.after];
    if (blobs.some(blob => blob.binary || blob.limited || blob.kind === "submodule")) {
      record.host.style.minHeight = "0px";
      record.host.append(node("p", "muted", "Text preview is unavailable for this file. Review the metadata above or inspect it locally."));
      record.rendered = true; updateLoadAll(selected);
      return;
    }
    if (!fileView && !content.diff) {
      record.host.style.minHeight = "0px";
      record.host.append(node("p", "notice warning", content.diffError || "The exact diff is unavailable. Reload this page to try again, or use View file."));
      record.failure = content.diffError || "The exact diff is unavailable";
      record.failureKind = "server"; updateLoadAll(selected);
      return;
    }
    record.host.append(node("p", "muted", "Loading file view…"));
    try {
      const {createReviewEditor} = await preload();
      if (active !== selected || generation !== record.generation) return;
      record.host.replaceChildren(); record.host.style.minHeight = "0px";
      record.editor = createReviewEditor({
        parent: record.host, before: content.before.text, after: content.after.text, diff: content.diff,
        oldPath: record.file.oldPath || record.file.path, newPath: record.file.path,
        mode: editorMode, version, nonce,
        lineURL: (side, number) => reviewURL(location.href, fileRoute(record.file, {line: {side, number}})),
        onLineSelect: (side, number) => navigate(fileRoute(record.file, {line: {side, number}})),
      });
      record.rendering = true;
      void record.editor.ready.then(() => {
        if (active !== selected || generation !== record.generation) return;
        record.rendering = false; record.rendered = true; record.failure = null; record.failureKind = null; updateLoadAll(selected);
        const destination = selectedFile(selected);
        if (selected.pendingNavigation && destination?.editor) {
          requestAnimationFrame(() => { if (active === selected && selected.pendingNavigation) void reveal(selected, destination); });
        }
      }).catch(error => {
        if (active !== selected || generation !== record.generation) return;
        record.editor?.destroy(); record.editor = null;
        record.rendering = false; record.failure = error.message; record.failureKind = "render";
        showFailure(record.host, error); updateLoadAll(selected);
      });
    } catch (error) {
      if (active === selected && generation === record.generation) {
        record.rendering = false; record.failure = error.message; record.failureKind = "render";
        showFailure(record.host, error); updateLoadAll(selected);
      }
    }
  };
  const renderComparisonCounts = selected => {
    const stats = {files: selected.sections.size, additions: 0, deletions: 0, binaryFiles: 0, limitedFiles: 0, pendingFiles: 0};
    for (const {file} of selected.sections.values()) {
      if (file.countsPending) stats.pendingFiles++;
      else if (file.limited) stats.limitedFiles++;
      else if (file.additions === null || file.deletions === null) stats.binaryFiles++;
      else { stats.additions += file.additions; stats.deletions += file.deletions; }
    }
    stats.lineCountsIncomplete = Boolean(stats.pendingFiles || stats.limitedFiles);
    stats.countsUnavailable = Boolean(selected.countsError);
    selected.statsElement.replaceChildren(); counts(selected.statsElement, stats, true);
  };
  const loadComparisonCounts = async selected => {
    selected.countsPending = true;
    selected.countsError = null;
    selected.countsNotice.replaceChildren();
    for (const record of selected.sections.values()) {
      record.file.countsUnavailable = false;
      const target = record.fileTitle.querySelector(".repository-file-counts");
      target.replaceChildren(); counts(target, record.file);
    }
    renderComparisonCounts(selected);
    const generation = readGeneration;
    const ticket = selected.countsTicket = (selected.countsTicket || 0) + 1;
    const current = () => active === selected && !paused && !destroyed && generation === readGeneration && selected.countsTicket === ticket;
    try {
      const payload = await read(url("counts", selected.state.id, {snapshot: selected.snapshot}), {signal: selected.abort.signal});
      if (!current()) return;
      const byID = new Map(payload.files.map(file => [file.id, file]));
      if (byID.size !== selected.sections.size || [...selected.sections.keys()].some(id => !byID.has(id))) throw new Error("Line counts do not match this comparison.");
      for (const record of selected.sections.values()) {
        record.file = {...record.file, ...byID.get(record.file.id), countsPending: false, countsUnavailable: false, limited: false};
        const target = record.fileTitle.querySelector(".repository-file-counts");
        target.replaceChildren(); counts(target, record.file);
      }
      selected.countsPending = false; selected.countsComplete = true;
      selected.statsElement.replaceChildren(); counts(selected.statsElement, payload.stats, true);
    } catch (error) {
      if (!current()) return;
      selected.countsPending = false; selected.countsError = error.message;
      for (const record of selected.sections.values()) {
        record.file.countsUnavailable = true;
        const target = record.fileTitle.querySelector(".repository-file-counts");
        target.replaceChildren(); counts(target, record.file);
      }
      renderComparisonCounts(selected);
      selected.countsNotice.append(node("span", "", "Line counts unavailable: " + error.message + " "),
        button("Retry line counts", () => loadComparisonCounts(selected)));
    }
  };
  const assignContent = (record, content) => {
    if (record.file.countsPending) {
      record.file = {...record.file, additions: content.additions ?? null, deletions: content.deletions ?? null,
        countsPending: Boolean(content.diffError),
        limited: Boolean(content.before.limited || content.after.limited || content.before.kind === "submodule" || content.after.kind === "submodule")};
      const target = record.fileTitle.querySelector(".repository-file-counts");
      target.replaceChildren(); counts(target, record.file);
    }
    record.content = content; record.failure = null; record.failureKind = null; record.metadata.replaceChildren();
    if (active?.sections.get(record.file.id) === record && !active.countsComplete) renderComparisonCounts(active);
    for (const line of metadata(record.file, content)) record.metadata.append(node("p", "", line));
  };
  const pumpFiles = selected => {
    if (active !== selected || paused) return;
    while (selected.jobs < 2 && selected.fileQueue.size) {
      const batch = [...selected.fileQueue].filter(record => !record.collapsed).slice(0, 4);
      if (!batch.length) break;
      const generation = readGeneration;
      batch.forEach(record => selected.fileQueue.delete(record));
      selected.jobs++;
      void (async () => {
        try {
          const payload = await read(url("files", selected.state.id, {snapshot: selected.snapshot, file: batch.map(record => record.file.id)}), {signal: selected.abort.signal});
          if (active !== selected) return;
          const results = new Map(payload.files.map(result => [result.file, result]));
          await Promise.all(batch.map(async record => {
            const result = results.get(record.file.id);
            if (!result || result.error) throw Object.assign(new Error(result?.error || "File content is unavailable."), {record});
            assignContent(record, result.content);
            if (record.collapsed) return;
            if (!record.section.hidden) await renderFile(selected, record);
          }).map(promise => promise.catch(error => {
            if (error.record) { error.record.failure = error.message; error.record.failureKind = "server"; showFailure(error.record.host, error); }
            else throw error;
          })));
        } catch (error) {
          if (active === selected && generation !== readGeneration && !selected.abort.signal.aborted) {
            for (const record of batch) if (!record.content && !record.collapsed) selected.fileQueue.add(record);
          }
          else if (active === selected && error.name !== "AbortError") for (const record of batch) if (!record.content && !record.collapsed) {
            record.failure = error.message; record.failureKind = "server"; showFailure(record.host, error);
          }
        } finally {
          selected.jobs--;
          for (const record of batch) { record.loading = false; record.resolveLoad?.(); record.resolveLoad = null; }
          if (active === selected) { updateLoadAll(selected); setTimeout(() => pumpFiles(selected), 0); }
        }
      })();
    }
  };
  const loadFile = (selected, record, priority = false) => {
    if (record.collapsed || paused || (record.failure && !priority)) return Promise.resolve();
    if (record.content) return renderFile(selected, record);
    if (record.loading) {
      if (priority && selected.fileQueue.has(record)) selected.fileQueue = new Set([record, ...selected.fileQueue]);
      return record.loadPromise;
    }
    record.loading = true;
    record.failure = null;
    record.host.replaceChildren(node("p", "muted", "Loading file…"));
    record.loadPromise = new Promise(resolve => { record.resolveLoad = resolve; });
    selected.fileQueue = new Set(priority ? [record, ...selected.fileQueue] : [...selected.fileQueue, record]);
    queueMicrotask(() => pumpFiles(selected));
    return record.loadPromise;
  };
  const setCollapsed = (selected, record, collapsed, remember = true) => {
    record.collapsed = collapsed;
    if (remember) collapseChoices.set(record.choiceKey, collapsed);
    record.body.hidden = collapsed;
    record.toggle.setAttribute("aria-expanded", String(!collapsed));
    record.toggle.textContent = collapsed ? (largeDiff(record.file) ? "Show large diff" : "Show diff") : "Hide diff";
    if (collapsed) {
      if (selected?.fileQueue.delete(record)) { record.loading = false; record.resolveLoad?.(); record.resolveLoad = null; }
    }
  };
  const applyView = async (revealTree = false) => {
    if (!active) return;
    const selected = active;
    selected.pendingNavigation = Boolean(route.file);
    if (revealTree && !route.file) selected.scroll.scrollTop = 0;
    selected.lineNotice.hidden = true;
    for (const item of selected.controls.querySelectorAll("[data-layout]")) item.setAttribute("aria-pressed", String(item.dataset.layout === route.layout));
    selected.controls.hidden = route.view === "file";
    const record = selectedFile(selected);
    for (const item of selected.sections.values()) {
      item.section.hidden = route.view === "file" && item !== record;
      item.fileLink.hidden = route.view === "file";
      item.diffLink.hidden = route.view !== "file";
      item.versions.hidden = route.view !== "file";
      item.toggle.hidden = route.view === "file";
      const version = fullFileVersion(item.file, route.version);
      for (const option of item.versions.querySelectorAll("[data-version]")) option.setAttribute("aria-pressed", String(option.dataset.version === version));
    }
    refreshLinks();
    if (!record) {
      if (route.file) { selected.lineNotice.hidden = false; selected.lineNotice.textContent = "This file is not part of the comparison."; }
      return;
    }
    if (revealTree || selected.treeFile !== record.file.id) {
      for (const directory of record.directories) directory.open = true;
      record.nav.scrollIntoView({block: "nearest", inline: "nearest"});
    }
    selected.treeFile = record.file.id;
    if ((revealTree && (route.file || route.line)) || route.view === "file") setCollapsed(selected, record, false);
    const others = [...selected.sections.values()].filter(item => item !== record && !item.section.hidden && item.content);
    void (async () => {
      for (let offset = 0; offset < others.length && active === selected; offset += 4) {
        await Promise.all(others.slice(offset, offset + 4).map(item => renderFile(selected, item)));
        await new Promise(resolve => setTimeout(resolve, 0));
      }
    })();
    await loadFile(selected, record, true);
    if (active === selected && selected.pendingNavigation) await reveal(selected, record);
  };
  const closeReview = (update = true) => {
    ++sequence; destroyEditors(); active = null; review.hidden = true; overview.hidden = false;
    element.classList.remove("repository-review-open"); onComparisonChange(false);
    if (update) setRoute({layout: readMode()});
  };
  const comparisonTitle = (state, commit, kind = "") => state.name + (kind ? " · " + (kind === "staged" ? "Staged changes" : "Unstaged changes") : commit ? " · " + short(commit.sha) : " · Branch comparison");
  const commitDetails = (title, commit, pair) => {
    if (commit) {
      const identity = node("div", "repository-commit-detail-identity");
      identity.append(node("code", "", commit.sha), copy(commit.sha, "Copy commit hash"));
      if (commit.author) identity.append(node("span", "muted", commit.author + " · " + new Date(commit.date).toLocaleString()));
      title.append(identity, node("pre", "repository-commit-full-message", commit.message || [commit.subject, commit.body].filter(Boolean).join("\n\n")));
      if (Array.isArray(commit.parents)) {
        const parents = node("div", "muted repository-commit-parents");
        parents.append(commit.parents.length ? (commit.parents.length === 1 ? "Parent " : "Parents ") : "No parent");
        for (const sha of commit.parents) {
          const parent = link(short(sha), reviewURL(location.href, parentRoute(sha)), () => navigate(parentRoute(sha)), "repository-parent-link");
          parent.dataset.commit = sha;
          parent.title = "View parent commit " + sha;
          parent.setAttribute("aria-label", "View parent commit " + short(sha));
          parents.append(parent, copy(sha, "Copy parent hash"));
        }
        if (commit.parents.length > 1) parents.append(node("span", "", "Diff against first parent"));
        title.append(parents);
      }
    }
    if (pair && !commit) {
      const identity = node("div", "muted repository-pair");
      identity.append(node("code", "", short(pair.base)), copy(pair.base, "Copy base hash"), document.createTextNode(" → "),
        node("code", "", short(pair.head)), copy(pair.head, "Copy head hash"), document.createTextNode(" · " + pair.baseLabel));
      title.append(identity);
    }
  };
  const openComparison = async (state, hint = null, captured = null) => {
    const ticket = ++sequence;
    destroyEditors(); active = null;
    const requested = {...route};
    const abort = new AbortController(); opening = abort;
    overview.hidden = true; review.hidden = false; element.classList.add("repository-review-open"); onComparisonChange(true);
    const initialTitle = node("div", "repository-review-title");
    initialTitle.append(node("h2", "", comparisonTitle(state, hint)));
    review.replaceChildren(button("← Repositories", () => closeReview()), initialTitle, node("p", "muted", "Loading comparison…"));
    try {
      const payload = captured ?? await read(url("comparison", state.id, {review: requested.review, snapshot: requested.snapshot, commit: requested.commit, file: requested.file}), {signal: abort.signal});
      if (ticket !== sequence || destroyed) return;
      const files = payload.files ?? [];
      if (!Array.isArray(files)) throw new Error("Invalid comparison files.");
      const heading = node("div", "repository-review-heading");
      const title = node("h2", "repository-review-title", comparisonTitle(state, payload.commit || hint, payload.kind));
      title.title = title.textContent;
      const details = node("div", "repository-comparison-details");
      if (payload.ephemeral) {
        details.append(node("p", "muted repository-pair", (payload.kind === "staged" ? "HEAD → Index" : "Index → Working tree") +
          " · HEAD " + short(payload.sourceHead) + " · Captured " + new Date(payload.capturedAt).toLocaleString()));
      } else commitDetails(details, payload.commit || hint, payload.pair);
      const statsElement = counts(node("p", "repository-comparison-stats"), payload.stats, true);
      const countsNotice = node("div", "repository-counts-notice");
      details.append(statsElement, countsNotice);
      if (payload.renameNotice) details.append(node("p", "muted", payload.renameNotice));
      const controls = node("div", "repository-mode-controls"); controls.setAttribute("role", "group"); controls.setAttribute("aria-label", "Comparison layout");
      for (const value of ["split", "unified"]) {
        const option = button(value === "split" ? "Split" : "Unified", () => {
          if (route.layout === value) return;
          try { localStorage.setItem("repository-review-mode", value); } catch (_) {}
          navigate({...route, layout: value});
        });
        option.dataset.layout = value; controls.append(option);
      }
      const loadAllButton = button("Load all diffs", () => {
        const selected = active;
        if (!selected || selected.state !== state) return;
        const allSettled = [...selected.sections.values()].every(record => record.rendered || record.failure);
        const retry = selected.loadAllActive && allSettled && [...selected.sections.values()].some(record => record.failure);
        selected.loadAllActive = true;
        if (route.view === "file") navigate({...route, view: "diff", version: ""});
        for (const record of selected.sections.values()) {
          if (retry && !record.failure) continue;
          if (record.failure) {
            if (record.failureKind === "server") record.content = null;
            record.failure = null; record.failureKind = null; record.rendered = false;
          }
          setCollapsed(selected, record, false);
          void loadFile(selected, record);
        }
        updateLoadAll(selected);
      });
      loadAllButton.hidden = files.length === 0;
      const loadAllStatus = node("span", "muted repository-load-all-status");
      loadAllStatus.setAttribute("role", "status");
      heading.append(button("← Repositories", () => closeReview()), title, copy(() => location.href, "Copy comparison link"), controls,
        loadAllButton, loadAllStatus);
      const changed = node("div", "notice warning repository-comparison-changed"); changed.hidden = true;
      changed.append(node("span", "", "The branch has changed. This view keeps the revisions shown above."),
        button("Refresh comparison", async () => { if (await loadHistory(state, 0, true)) navigate(comparisonRoute(state)); }));
      if (payload.ephemeral) heading.append(button("Recapture " + payload.kind + " changes", () => captureWorktree(state, payload.kind)));
      const lineNotice = node("p", "notice warning"); lineNotice.hidden = true;
      const body = node("div", "repository-review-body");
      const fileList = node("nav", "repository-file-list"); fileList.setAttribute("aria-label", "Changed files");
      const scroll = node("section", "repository-file-scroll"); scroll.setAttribute("aria-label", "File comparisons");
      scroll.append(details);
      const sections = new Map();
      const tree = {directories: new Map(), files: []};
      for (const file of files) {
        const [kind, label] = fileStatus(file.status);
        const nav = link("", reviewURL(location.href, fileRoute(file)), () => navigate(fileRoute(file)), "repository-file");
        nav.dataset.fileId = file.id;
        nav.title = file.oldPath ? file.oldPath + " → " + file.path : file.path;
        nav.setAttribute("aria-label", file.path + ", " + label);
        const path = file.path.split("/");
        const basename = path.pop();
        const status = node("span", "repository-file-status status-" + kind, kind === "other" ? "?" : String(file.status)[0]);
        status.title = label; status.setAttribute("aria-label", label);
        nav.append(status, node("span", "repository-file-path", basename));
        let directory = tree;
        for (const component of path) {
          if (!directory.directories.has(component)) directory.directories.set(component, {directories: new Map(), files: []});
          directory = directory.directories.get(component);
        }
        directory.files.push({file, basename});
        const section = node("section", "repository-file-section"); section.dataset.fileId = file.id;
        const fileTitle = node("div", "repository-file-title");
        const fileLink = link("View file", "", () => navigate(fileRoute(file, {view: "file", version: fullFileVersion(file, route.version)})));
        const diffLink = link("←", "", () => navigate(fileRoute(file, {view: "diff", version: ""})), "repository-back-to-diff");
        diffLink.title = "Back to diff"; diffLink.setAttribute("aria-label", "Back to diff");
        const fileName = node("div", "repository-file-heading");
        const toggle = button("", () => {
          const selected = active, record = selected?.sections.get(file.id);
          if (!record) return;
          setCollapsed(selected, record, !record.collapsed);
          if (!record.collapsed) void loadFile(selected, record, true);
        }, "repository-file-toggle quiet");
        toggle.setAttribute("aria-label", "Toggle diff for " + file.path);
        const pathHeading = node("h3"); pathHeading.title = file.path;
        pathHeading.setAttribute("aria-label", file.path);
        if (path.length) pathHeading.append(node("span", "repository-file-directory", path.join("/") + "/"));
        pathHeading.append(node("span", "repository-file-basename", basename));
        fileName.append(toggle, diffLink, pathHeading, copy(file.path, "Copy file path"));
        fileTitle.append(fileName, node("span", "repository-file-status status-" + kind, label),
          counts(node("span", "repository-file-counts"), file));
        const versions = node("div", "repository-mode-controls"); versions.setAttribute("role", "group"); versions.setAttribute("aria-label", "File version");
        for (const [value, label] of [["old", "Before"], ["new", "After"]]) {
          const option = button(label, () => navigate(fileRoute(file, {view: "file", version: value})));
          option.dataset.version = value; option.disabled = (value === "old" ? file.oldMode : file.newMode) === "000000";
          versions.append(option);
        }
        fileTitle.append(fileLink, versions);
        const fileMetadata = node("div", "repository-file-metadata");
        const host = node("div", "repository-editor repository-editor-placeholder");
        host.append(node("p", "muted", "Scroll here to load this comparison."));
        const fileBody = node("div", "repository-file-content"); fileBody.id = "diff-content-" + file.id;
        toggle.setAttribute("aria-controls", fileBody.id);
        fileBody.append(fileMetadata, host);
        section.append(fileTitle, fileBody); scroll.append(section);
        const choiceKey = [state.id, payload.ephemeral ? payload.snapshot : payload.pair.base, payload.pair.head, file.id].join(":");
        const record = {file, nav, fileLink, diffLink, versions, section, fileTitle, toggle, body: fileBody, choiceKey,
          metadata: fileMetadata, host, editor: null, content: null, generation: 0, loading: false, rendered: false,
          rendering: false, failure: null, failureKind: null};
        sections.set(file.id, record);
        setCollapsed(null, record, requested.file === file.id ? false : collapseChoices.get(choiceKey) ?? largeDiff(file), false);
      }
      const alphabetical = (a, b) => a < b ? -1 : a > b ? 1 : 0;
      const renderTree = (directory, ancestors, prefix = "") => {
        const list = node("ul", "repository-file-tree");
        for (const [name, child] of [...directory.directories].sort(([a], [b]) => alphabetical(a, b))) {
          const item = node("li");
          const disclosure = node("details", "repository-directory"); disclosure.open = true;
          disclosure.dataset.directoryPath = prefix + name;
          const summary = node("summary"); summary.title = prefix + name;
          summary.append(folderIcon(), node("span", "", name));
          disclosure.append(summary, renderTree(child, [...ancestors, disclosure], prefix + name + "/"));
          item.append(disclosure); list.append(item);
        }
        for (const {file} of directory.files.sort((a, b) => alphabetical(a.basename, b.basename))) {
          const record = sections.get(file.id); record.directories = ancestors;
          const item = node("li", "repository-file-row");
          item.append(record.nav); list.append(item);
        }
        return list;
      };
      fileList.append(renderTree(tree, []));
      body.append(fileList, scroll);
      review.replaceChildren(heading, changed, lineNotice);
      if (payload.pair.warning) review.append(node("p", "notice warning", payload.pair.warning));
      if (payload.unverifiedSubmodules?.length) {
        const notice = node("div", "notice warning");
        notice.append(node("p", "", `The portal did not inspect the working state of ${payload.unverifiedSubmodules.length} ${payload.unverifiedSubmodules.length === 1 ? "submodule" : "submodules"}. These entries are excluded from the changed-file count.`));
        const details = node("details"); details.append(node("summary", "", "Submodule index identities"));
        const list = node("ul");
        for (const submodule of payload.unverifiedSubmodules) {
          const item = node("li");
          item.append(node("code", "", submodule.path), " · ", node("code", "", submodule.mode + " " + submodule.object));
          list.append(item);
        }
        details.append(list); notice.append(details); review.append(notice);
      }
      review.append(body);
      active = {state, pair: payload.pair, snapshot: payload.snapshot, review: payload.review, commit: requested.commit, kind: payload.kind,
        historyHead: payload.historyHead || state.pair?.head || payload.pair.head, changed, controls, lineNotice,
        fileList, scroll, sections, statsElement, countsNotice, abort, fileQueue: new Set(), jobs: 0, loadAllButton, loadAllStatus, loadAllActive: false};
      opening = null;
      const selected = active;
      if (!payload.ephemeral && files.some(file => file.countsPending)) void loadComparisonCounts(selected);
      if (payload.preview && sections.has(payload.preview.file) && !sections.get(payload.preview.file).collapsed) assignContent(sections.get(payload.preview.file), payload.preview.content);
      selected.observer = new IntersectionObserver(entries => {
        for (const entry of entries) {
          const record = sections.get(entry.target.dataset.fileId);
          if (entry.isIntersecting && !record.section.hidden && active === selected) void loadFile(selected, record);
        }
      }, {root: scroll, rootMargin: "600px 0px"});
      for (const record of sections.values()) selected.observer.observe(record.section);
      for (const event of ["wheel", "touchstart", "pointerdown", "keydown"]) {
        scroll.addEventListener(event, () => { selected.pendingNavigation = false; }, {passive: true});
      }
      markChanged(state, state.latestHead);
      await applyView(true);
      if (!files.length) scroll.append(node("p", "empty", payload.ephemeral ? "No changes in this snapshot." : "No changed files between these revisions."));
    } catch (error) {
      if (ticket === sequence && error.name !== "AbortError") {
        review.replaceChildren(button("← Repositories", () => closeReview()), node("p", "notice warning", error.message));
        if (requested.snapshot && error.status === 409) for (const kind of requested.kind ? [requested.kind] : ["staged", "unstaged"]) {
          review.append(button("Recapture " + kind + " changes", () => captureWorktree(state, kind)));
        }
      }
    }
  };
  const restore = (hint = null, revealTree = false) => {
    if (!route.repository || (!route.review && !route.snapshot)) { closeReview(false); return; }
    const state = states.get(route.repository);
    if (!state) {
      ++sequence; destroyEditors(); active = null; overview.hidden = true; review.hidden = false;
      element.classList.add("repository-review-open"); onComparisonChange(true);
      review.replaceChildren(button("← Repositories", () => closeReview()), node("p", "notice warning", "This repository is not available in this session."));
      return;
    }
    if (active && active.state === state && active.review === route.review && (!route.snapshot || active.snapshot === route.snapshot) && active.commit === route.commit) void applyView(revealTree);
    else void openComparison(state, hint);
  };
  function navigate(next, hint = null) {
    const explicitFile = Boolean(next.file) && (next.file !== route.file || next.layout === route.layout);
    setRoute(next); restore(hint, explicitFile);
  }
  const onURL = () => {
    route = reviewRoute(location.href, readMode());
    restore(null, true);
  };
  const hydrate = card => {
    const id = card.dataset.repositoryId;
    if (!id || states.has(id)) return;
    const state = {id, name: card.dataset.repositoryName, card, snapshot: null, review: null, pair: null,
      latestHead: card.dataset.repositoryHead || "", checkoutEpoch: 0, loading: false, visible: !cardObserver, attempted: false};
    states.set(id, state);
    historySummaryTarget(state);
    card.querySelector("[data-review-branch]").addEventListener("click", event => {
      if (!state.review || !normalClick(event)) return;
      event.preventDefault(); navigate(comparisonRoute(state));
    });
    card.querySelector("[data-review-refresh]").addEventListener("click", () => queueHistory(state));
    card.addEventListener("click", event => {
      const control = event.target.closest("[data-review-worktree]");
      if (control) void captureWorktree(state, control.dataset.reviewWorktree);
    });
    if (cardObserver) cardObserver.observe(card); else queueHistory(state);
  };
  if (!cardObserver) overview.addEventListener("toggle", onDisclosure, true);
  for (const card of overview.querySelectorAll("[data-repository-id]")) hydrate(card);
  const checkHeads = async () => {
    if (checking || destroyed || paused || document.hidden || !element.classList.contains("active")) return;
    checking = true;
    const generation = readGeneration;
    try {
      const items = [...states.values()].filter(state => !state.card.hasAttribute("data-checkout-absent"));
      for (let offset = 0; offset < items.length; offset += 32) {
        const batch = new Map(items.slice(offset, offset + 32)
          .filter(state => states.get(state.id) === state && !state.card.hasAttribute("data-checkout-absent"))
          .map(state => [state.id, state.checkoutEpoch]));
        if (!batch.size) continue;
        const ticket = ++observation;
        const payload = await read(url("states", null, {repository: [...batch.keys()]}));
        if (paused || destroyed || generation !== readGeneration) return;
        for (const result of payload.repositories) {
          const state = states.get(result.repository);
          if (!result.head || !state || state.checkoutEpoch !== batch.get(result.repository)) continue;
          const firstVersion = !state.latestVersion;
          const sameHead = !state.latestHead || state.latestHead === result.head;
          observeHead(state, result.head, ticket, result.comparisonVersion);
          // The initial card only knows HEAD. Learning its policy version for
          // the first time is not evidence that a failed request's inputs changed.
          if (state.attempted && firstVersion && sameHead) state.attemptedVersion = state.latestVersion;
          if (needsHistory(state)) queueHistory(state);
        }
      }
    } catch (_) { /* Explicit refresh reports unavailable repositories. */ }
    finally { checking = false; }
  };
  const interval = setInterval(checkHeads, 15000);
  const onSection = event => { if (event.detail === "repositories" || event.detail?.section === "repositories") void checkHeads(); };
  document.addEventListener("session-section-change", onSection);
  addEventListener("popstate", onURL); addEventListener("hashchange", onURL);
  const panelLayout = root => JSON.stringify([...root.querySelectorAll(".repo-grid")].map(grid => {
    const section = grid.closest("[data-repository-section]");
    return [section?.dataset.repositorySection, section?.querySelector(":scope > :is(h3, summary)")?.textContent,
      [...grid.querySelectorAll(":scope > [data-repository-id]")].map(card => card.dataset.repositoryId)];
  }));
  let retainedOpen = false;
  restore();
  return {
    updateHTML(html) {
      const candidate = node("div"); candidate.innerHTML = html;
      const warning = candidate.querySelector(":scope > .notice.warning");
      const incoming = new Map([...candidate.querySelectorAll("[data-repository-id]")].map(card => [card.dataset.repositoryId, card]));
      const layoutChanged = panelLayout(overview) !== panelLayout(candidate);
      let focused = overview.contains(document.activeElement) ? document.activeElement : null;
      const moved = [];
      for (const [id, state] of states) {
        const fresh = incoming.get(id);
        if (!fresh) { cardObserver?.unobserve(state.card); historyQueue.delete(state); state.card.remove(); states.delete(id); if (active?.state === state) restore(); continue; }
        const oldStatus = state.card.querySelector("[data-repository-status]");
        const newStatus = fresh.querySelector("[data-repository-status]");
        if (oldStatus && newStatus && oldStatus.innerHTML !== newStatus.innerHTML) {
          const oldWorkflow = oldStatus.querySelector("[data-repository-workflows]");
          const newWorkflow = newStatus.querySelector("[data-repository-workflows]");
          let focusAfterRefresh = null;
          if (oldWorkflow && newWorkflow) {
            const oldSummary = oldWorkflow.querySelector("summary");
            const newSummary = newWorkflow.querySelector("summary");
            if (oldSummary === document.activeElement) focusAfterRefresh = oldSummary;
            if (oldSummary && newSummary) oldSummary.replaceChildren(...newSummary.childNodes);
            const oldRuns = oldWorkflow.querySelector("[data-repository-workflow-runs]");
            const newRuns = newWorkflow.querySelector("[data-repository-workflow-runs]");
            if (oldRuns && newRuns) {
              const focusedRun = [...oldRuns.querySelectorAll("a[href]")].find(link => link === document.activeElement);
              if (focusedRun) focusAfterRefresh = focusedRun;
              if (oldRuns.innerHTML !== newRuns.innerHTML) {
                const focusedURL = focusedRun?.getAttribute("href");
                oldRuns.replaceChildren(...newRuns.childNodes);
                if (focusedRun) focusAfterRefresh = [...oldRuns.querySelectorAll("a[href]")]
                  .find(link => link.getAttribute("href") === focusedURL) || oldSummary;
              }
            }
            newWorkflow.replaceWith(oldWorkflow);
          }
          oldStatus.replaceChildren(...newStatus.childNodes);
          focusAfterRefresh?.focus({preventScroll: true});
          if (focusAfterRefresh) focused = focusAfterRefresh;
        }
        const absent = fresh.hasAttribute("data-checkout-absent");
        if (state.card.hasAttribute("data-checkout-absent") !== absent) {
          state.card.toggleAttribute("data-checkout-absent", absent);
          ++state.checkoutEpoch;
          state.snapshot = null;
          state.pendingSummary = null;
          state.attempted = false;
          state.latestVersion = "";
          markChanged(state, fresh.dataset.repositoryHead || "");
          if (absent && state.capture === latestCapture) latestCapture = null;
          const refresh = state.card.querySelector("[data-review-refresh]");
          refresh.hidden = absent;
          for (const control of state.card.querySelectorAll("[data-review-worktree]")) control.remove();
          refresh.before(...fresh.querySelectorAll("[data-review-worktree]"));
          moved.push(state);
        }
        // Details HTML can predate the latest history read. Poll heads separately.
        if (layoutChanged) fresh.replaceWith(state.card);
        else incoming.delete(id);
      }
      if (layoutChanged || !overview.querySelector(".repo-grid")) {
        const oldDisclosure = overview.querySelector('details[data-repository-section="retained"]');
        if (oldDisclosure) retainedOpen = oldDisclosure.open;
        const disclosure = candidate.querySelector('details[data-repository-section="retained"]');
        if (disclosure) disclosure.open = retainedOpen;
        if (focused && focused === oldDisclosure?.querySelector("summary")) focused = disclosure?.querySelector("summary");
        const scroll = element.scrollTop;
        overview.replaceChildren(...candidate.childNodes);
        element.scrollTop = scroll;
        if (focused?.isConnected && document.activeElement === document.body) focused.focus({preventScroll: true});
      } else {
        overview.querySelector(":scope > .notice.warning")?.remove();
        if (warning) overview.prepend(warning);
      }
      for (const card of incoming.values()) if (overview.contains(card)) hydrate(card);
      for (const state of moved) queueHistory(state);
      const heading = overview.querySelector(".section-heading span"); if (heading) heading.textContent = String(states.size);
      void checkHeads();
    },
    suspend() {
      paused = true; ++readGeneration; ++sequence;
      for (const abort of reads) abort.abort();
      for (const state of states.values()) if (state.loading) state.attempted = false;
    },
    resume() {
      paused = false;
      for (const state of states.values()) {
        if (needsHistory(state)) queueHistory(state);
        else if (state.pendingSummary) void loadHistorySummary(state, state.pendingSummary);
      }
      if (historyQueue.size && !historyScheduled) { historyScheduled = true; queueMicrotask(flushHistories); }
      void checkHeads();
      if (active) {
        if (active.countsPending) void loadComparisonCounts(active);
        active.observer?.disconnect();
        for (const record of active.sections.values()) active.observer?.observe(record.section);
        pumpFiles(active); void applyView();
      } else restore();
    },
    destroy() {
      paused = true; ++readGeneration; for (const abort of reads) abort.abort();
      destroyed = true; cardObserver?.disconnect(); ++sequence; clearInterval(interval); onComparisonChange(false);
      document.removeEventListener("session-section-change", onSection);
      overview.removeEventListener("toggle", onDisclosure, true);
      removeEventListener("popstate", onURL); removeEventListener("hashchange", onURL); destroyEditors();
    },
  };
}
