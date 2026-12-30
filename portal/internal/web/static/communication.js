"use strict";

(() => {
  const body = document.body;
  const {session: slug, sessionBackend: backend, selectedMember: member = ""} = body.dataset;
  const panel = document.getElementById("communication");
  const nativeContact = Boolean(panel?.dataset.communicationScope);
  const scopeKey = backend === "pi" ? "conversationScope" : "sessionObservation";
  const currentScope = () => nativeContact ? panel.dataset.communicationScope : body.dataset[scopeKey];
  const scope = currentScope();
  if (!slug || !scope || (!nativeContact && !["codex", "pi"].includes(backend)) || (member && member !== "lead")) return;
  const url = `/api/sessions/${encodeURIComponent(slug)}/communication`;
  const warning = panel?.querySelector("[data-communication-warning]");
  const selector = panel?.querySelector("select");
  const grants = panel?.querySelector("[data-communication-grants]");
  const counters = panel?.querySelector("[data-communication-counts]");
  const defaultRoute = panel?.querySelector("[data-communication-default-route]");
  const irc = panel?.querySelector("[data-communication-irc]");
  const reportRoute = panel?.querySelector("[data-communication-report-route]");
  const transcriptWarning = document.getElementById("session-communication-warning");
  let filter = document.querySelector("[data-transcript-filter][aria-selected=true]")?.dataset.transcriptFilter;
  const transcriptVisible = () => (!document.body.dataset.selectedMember || document.body.dataset.selectedMember === "lead") && ["all", "sessions"].includes(filter) && document.getElementById("codex")?.classList.contains("active");
  const settingsVisible = () => panel && !panel.hidden && document.getElementById("settings")?.classList.contains("active");
  let active = true;
  const current = () => active && body.dataset.session === slug && body.dataset.sessionBackend === backend &&
    (body.dataset.selectedMember || "") === member && currentScope() === scope;
  const visible = () => current() && !document.hidden && (settingsVisible() || transcriptVisible());
  const showWarning = message => {
    if (warning) { warning.textContent = message; warning.hidden = !message; }
    if (transcriptWarning) { transcriptWarning.textContent = message; transcriptWarning.hidden = !message || !transcriptVisible(); }
  };
  const showContactStatus = message => {
    const status = panel?.querySelector("[data-communication-status]");
    if (status) { status.textContent = message; status.hidden = !message; }
  };
  const archived = document.body.dataset.archived === "true";
  let pending = null;
  let pendingSettings = false;
  let generation = "";
  let reportCandidates = new Map();
  const reportApprovals = new Map();
  const showSelectedRoute = () => {
    const peer = selector?.value;
    const candidate = reportCandidates.get(peer);
    if (!reportRoute || !defaultRoute) return;
    if (irc) {
      irc.hidden = candidate?.direction !== "managed";
      irc.disabled = archived;
    }
    defaultRoute.hidden = Boolean(candidate);
    reportRoute.hidden = !candidate;
    if (!candidate) {
      reportRoute.textContent = "";
      return;
    }
    if (["exchange", "managed"].includes(candidate.direction)) {
      reportRoute.textContent = "Both leads can send messages and replies until either session revokes access or is archived.";
      return;
    }
    const source = candidate.direction === "send" ? slug : peer;
    const destination = candidate.direction === "send" ? peer : slug;
    reportRoute.textContent = `The Snajpagent Full lead in ${source} can send reports to the Codex lead in ${destination}. The Codex lead can’t reply.`;
  };
  const endpointSlug = endpoint => endpoint?.slug || endpoint?.session?.slug || "";
  const sourceHeaders = () => ({
    "X-Workspace-Conversation-Scope": scope,
    ...(backend === "pi" && generation ? {"X-Workspace-Pi-Generation": generation} : {}),
  });
  const node = (tag, text, className) => {
    const element = document.createElement(tag);
    element.textContent = text;
    if (className) element.className = className;
    return element;
  };

  async function load() {
    if (!visible()) return;
    const settings = settingsVisible();
    if (pending && pendingSettings === settings) return;
    pending?.abort();
    const read = new AbortController();
    pending = read;
    pendingSettings = settings;
    let response;
    try {
      response = await fetch(url, {cache: "no-store", headers: {...sourceHeaders(), ...(settings ? {"X-Workspace-Communication-Settings": "1", "X-Workspace-Lead-Exchange": "1"} : {"X-Workspace-Communication-Transcript": "1"})}, signal: read.signal});
      const value = await response.json();
      if (read.signal.aborted || !visible()) return;
      if (!response.ok) throw new Error(value.error || "Communication could not be read.");
      generation = /^[0-9a-f]{64}$/.test(value.generation || "") ? value.generation : "";
      let selectionChanged = false;
      if (panel && (!nativeContact || settingsVisible())) {
        const selected = selector.value;
        const previous = reportCandidates.get(selected);
        reportCandidates = new Map(Object.entries(value.reportSelections || {}).filter(([, candidate]) =>
          /^[0-9a-f]{64}$/.test(candidate?.scope) && ["send", "receive", "exchange", "managed"].includes(candidate.direction)));
        const selectedScope = reportCandidates.get(selected)?.scope;
        selectionChanged = previous?.scope !== selectedScope;
        if (selectionChanged && previous) reportApprovals.delete(previous.scope);
        const unboundReports = new Set(value.reportCandidates || []);
        selector.replaceChildren(node("option", "Choose a session"));
        selector.firstChild.value = "";
        for (const peer of value.candidates) {
          if (unboundReports.has(peer) && !reportCandidates.has(peer)) continue;
          const option = node("option", peer); option.value = peer;
          selector.append(option);
        }
        selector.value = selectionChanged ? "" : selected;
        showSelectedRoute();
        const rows = [];
        for (const grant of value.grants) {
          const peer = endpointSlug(grant.a) === slug ? endpointSlug(grant.b) : endpointSlug(grant.a);
          const row = node("div", "", "panel");
          const heading = node("h3", peer);
          const directions = {
            irc: "The leads can exchange messages over IRC.",
            send: "This lead can send reports to the Codex lead. Replies are unavailable.",
            receive: "This lead can receive reports from the Snajpagent lead. Replies are unavailable.",
            historical: "This approval remains in history. Reports require a current approval.",
          };
          const status = grant.disconnectPending ? "Access revoked. IRC disconnect pending." :
            (grant.revokedAt ? `Closed: ${grant.reason}` : directions[grant.reportDirection] || "Communication allowed in both directions.");
          const scope = reportCandidates.get(peer)?.scope;
          if (scope &&
              grant.approval.startsWith(`settings/${reportApprovals.get(scope)}: `)) reportApprovals.delete(scope);
          row.append(heading, node("p", status),
            node("p", `Approved from ${grant.approvedBy}: ${grant.approval}`, "muted"));
          if ((!grant.revokedAt || grant.disconnectPending) && !archived) {
            const revoke = node("button", grant.disconnectPending ? "Retry disconnect" : "Revoke access", "quiet");
            revoke.type = "button";
            revoke.addEventListener("click", () => mutate({action: "revoke", peer, grantId: grant.id}, revoke));
            row.append(revoke);
          }
          rows.push(row);
        }
        grants.replaceChildren(...(rows.length ? rows : [node("p", "No sessions have permission to communicate.", "muted")]));
        const sent = value.messages.filter(message => endpointSlug(message.from) === slug).length;
        const received = value.messages.filter(message => endpointSlug(message.to) === slug && message.status === "delivered").length;
        if (counters) counters.textContent = `${sent} sent · ${received} received`;
      }
      if (!nativeContact || transcriptVisible()) {
        const messages = nativeContact ? value.messages.filter(message =>
          [message.from, message.to].some(endpoint => endpoint?.backend === "snajpagent" && endpointSlug(endpoint) === slug)) : value.messages;
        document.dispatchEvent(new CustomEvent("session-communication-updated", {
          detail: nativeContact ? {scope, messages} : {messages},
        }));
      }
      showWarning(selectionChanged ? "The selected sessions changed. Select the other session again." : "");
    } catch (error) {
      if (!read.signal.aborted && visible()) {
        if (nativeContact && transcriptVisible()) {
          const transient = !response || [408, 429, 502, 503, 504].includes(response.status);
          document.dispatchEvent(new CustomEvent("session-communication-updated", {detail: {scope, transient}}));
        }
        showWarning(error.message);
      }
    } finally { if (pending === read) pending = null; }
  }

  async function mutate(request, button, reportScope = "") {
    if (!current()) return;
    button.disabled = true;
    showContactStatus("");
    try {
      const headers = {"Content-Type": "application/json", ...sourceHeaders()};
      if (reportScope) headers["X-Workspace-Communication-Report-Pair"] = reportScope;
      const response = await fetch(url, {method: "POST", headers, body: JSON.stringify(request)});
      const value = await response.json();
      if (!current()) return;
      if (!response.ok) {
        reportScope ||= request.exchangePair;
        if (value.code === "report_selection_changed" && reportScope) {
          reportApprovals.delete(reportScope);
          if (selector.value === request.peer && reportCandidates.get(request.peer)?.scope === reportScope) {
            selector.value = "";
            showSelectedRoute();
          }
          await load();
        }
        throw new Error(value.error || "Communication could not be updated.");
      }
      await load();
      if (request.action === "allow") {
        if (reportScope) reportApprovals.delete(reportScope);
        else if (!request.exchangePair && nativeContact && current()) showContactStatus("Both leads joined the IRC contact.");
      }
    } catch (error) {
      if (current() && nativeContact && request.action === "revoke") await load();
      if (current()) showWarning(error.message);
    } finally { if (current()) button.disabled = false; }
  }
  const allow = panel?.querySelector("[data-communication-allow]");
  if (allow && selector) {
    allow.disabled = selector.disabled = archived;
    selector.addEventListener("change", showSelectedRoute);
    irc?.addEventListener("click", () => {
      const peer = selector.value;
      if (reportCandidates.get(peer)?.direction === "managed") void mutate({action: "allow", peer}, irc);
    });
    allow.addEventListener("click", () => {
      const peer = selector.value;
      if (!peer) return;
      const request = {action: "allow", peer};
      const reportScope = reportCandidates.get(peer)?.scope;
      if (reportScope) {
        const id = reportApprovals.get(reportScope) || crypto.randomUUID();
        reportApprovals.set(reportScope, id);
        request.messageId = id;
      }
      if (["exchange", "managed"].includes(reportCandidates.get(peer)?.direction)) {
        request.exchangePair = reportScope;
        void mutate(request, allow);
      } else {
        void mutate(request, allow, reportScope);
      }
    });
  }
  const observer = panel ? new MutationObserver(() => refresh()) : null;
  const observeSettings = () => observer?.observe(panel, {attributes: true, attributeFilter: ["hidden"]});
  observeSettings();
  const refresh = () => {
    if (!visible()) {
      const read = pending;
      pending = null;
      read?.abort();
      showContactStatus("");
    }
    if (transcriptWarning) transcriptWarning.hidden = !transcriptWarning.textContent || !transcriptVisible();
    void load();
  };
  document.addEventListener("session-section-change", refresh);
  document.addEventListener("session-transcript-filter-change", event => { filter = event.detail; refresh(); });
  document.addEventListener("visibilitychange", refresh);
  let timer = setInterval(refresh, 5000);
  addEventListener("pagehide", () => {
    active = false;
    const read = pending;
    pending = null;
    read?.abort();
    clearInterval(timer); timer = null;
    observer?.disconnect();
  });
  addEventListener("pageshow", () => {
    if (active) return;
    active = true;
    observeSettings();
    timer = setInterval(refresh, 5000);
    refresh();
  });
  load();
})();
