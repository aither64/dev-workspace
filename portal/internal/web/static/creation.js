(async () => {
  "use strict";
  const waitingForLeadNotice = "At the last check, the portal had saved your prompt but hadn’t sent it. The lead hadn’t confirmed it was ready.";
  const roomUnavailableNotice = "The team’s IRC room is unavailable.";
  const roomUnavailableWithoutRetry = `${roomUnavailableNotice} If the conversation is in your session list, you can still open it there.`;
  const phaseLabel = (next) => ({
    accepting: "Saving the request and files…",
    naming: "Choosing a session name…",
    reserving: "Reserving the session name…",
    initializing: "Initializing the session…",
    stopped: "Session preparation stopped.",
  }[next.phase] || "Preparing the session…");
  const preparationProgress = (next, identity, helpers) => {
    if (!helpers.acceptedStatus(next, identity.requestId, identity.receiptId, identity.backend || "") ||
        next.startedAt !== identity.startedAt) throw new Error("The saved session request identity changed. Keep this page for recovery.");
    const destination = helpers.sessionURL(next);
    if (next.state === "ready" && !destination) throw new Error("Unable to confirm the recorded session destination.");
    // Managed New has a saved input. Its lead must be proved before that input can be sent.
    const managedPause = identity.backend === "snajpagent" && next.state === "paused" && next.phase === "initializing";
    const waitingForLead = managedPause && next.detail === "worker-issued";
    const roomUnavailable = managedPause && next.detail === "room-startup";
    let notice = "";
    if (waitingForLead) notice = waitingForLeadNotice;
    if (roomUnavailable) notice = next.canRetry === false ? roomUnavailableWithoutRetry : roomUnavailableNotice;
    return {
      destination,
      roomUnavailable,
      phase: notice || (next.phase === "initializing" && typeof next.detail === "string" && next.detail ? next.detail : phaseLabel(next)),
      error: notice ? "" : next.error,
      retry: next.canRetry !== false && ["failed", "paused"].includes(next.state),
      canSetName: next.canSetName === true && ["failed", "paused"].includes(next.state),
      stopped: ["gone", "conflict", "cancelled"].includes(next.state),
    };
  };
  const ignorePreparationStatus = (next, previous) => {
    if (!previous) return false;
    if (Number.isSafeInteger(next.preparationAttempt) && Number.isSafeInteger(previous.preparationAttempt) &&
        next.preparationAttempt !== previous.preparationAttempt) return next.preparationAttempt < previous.preparationAttempt;
    if (previous.phase === "initializing" && next.phase !== "initializing") return true;
    if (next.phase === "initializing" && previous.phase !== "initializing") return false;
    if (["ready", "gone", "conflict", "cancelled"].includes(next.state)) return false;
    return next.attempt < previous.attempt;
  };
  const createNameSelection = ({storage, identity, fetch: fetchRequest, helpers}) => {
    const key = `workspace-portal.creation-name.${identity.requestId}`;
    const storageError = () => new Error("Unable to save the name choice. Enable browser storage and try again.");
    let saved;
    try {
      saved = JSON.parse(storage.getItem(key) || "null");
      if (saved && (saved.receiptId !== identity.receiptId || !Number.isSafeInteger(saved.attempt) || saved.attempt < 1 ||
          typeof saved.name !== "string" || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,47}$/.test(saved.name))) throw storageError();
    } catch (_) { throw storageError(); }
    const clear = () => {
      try {
        storage.removeItem(key);
        if (storage.getItem(key) !== null) throw storageError();
        saved = null;
      } catch (_) { throw storageError(); }
    };
    return {
      get pending() { return saved ? {...saved} : null; },
      async submit(attempt, name) {
        const body = saved || {receiptId: identity.receiptId, attempt, name: name.trim()};
        try {
          const encoded = JSON.stringify(body);
          storage.setItem(key, encoded);
          if (storage.getItem(key) !== encoded) throw storageError();
        } catch (_) { throw storageError(); }
        saved = body;
        const response = await fetchRequest(`/api/session-creations/${identity.requestId}/name`, {
          method: "POST", credentials: "same-origin", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body),
        });
        const next = await response.json();
        if (!response.ok) {
          if ([400, 403, 404, 409].includes(response.status)) clear();
          throw new Error(next.error || "Unable to confirm the name choice. Retry the saved name.");
        }
        if (!helpers.acceptedStatus(next, identity.requestId, identity.receiptId, identity.backend || "") || next.startedAt !== identity.startedAt || next.preparationAttempt !== body.attempt + 1) {
          throw new Error("Unable to confirm the name choice. Retry the saved name.");
        }
        clear();
        return next;
      },
    };
  };
  if (typeof module !== "undefined" && module.exports) {
    module.exports = {phaseLabel, preparationProgress, ignorePreparationStatus, createNameSelection}; return;
  }
  const slug = document.body.dataset.creation;
  const requestId = document.body.dataset.preparation;
  if (!slug && !requestId) return;
  const identity = {backend: document.body.dataset.preparationBackend || "", requestId, receiptId: document.body.dataset.receiptId, startedAt: document.body.dataset.acceptedAt};
  const endpoint = requestId ? `/api/session-creations/${requestId}` : `/api/sessions/${encodeURIComponent(slug)}/creation`;
  const title = document.getElementById("creation-title");
  const phase = document.getElementById("creation-phase");
  const error = document.getElementById("creation-error");
  const errorCopy = document.getElementById("creation-error-copy");
  const retry = document.getElementById("creation-retry");
  const elapsed = document.getElementById("creation-elapsed");
  const source = document.getElementById("creation-source");
  const leaveNote = document.getElementById("creation-leave-note");
  const initialRequest = document.getElementById("creation-request");
  const requestPanel = document.getElementById("creation-request-panel");
  const nameForm = document.getElementById("creation-name-form");
  const nameInput = document.getElementById("creation-name");
  const nameSubmit = document.getElementById("creation-name-submit");
  let nameSelection, nameStorageError;
  if (requestId && identity.backend !== "snajpagent") {
    try { nameSelection = createNameSelection({storage: window.sessionStorage, identity, fetch: globalThis.fetch, helpers: sessionPreparation}); }
    catch (failure) { nameStorageError = failure.message; }
  }
  // The prompt is server-rendered, so asset or polling failures cannot hide it.
  void import("/codex/assets/conversation.js?v=12").then(({createCopyButton}) => {
    document.getElementById("creation-request-copy").append(createCopyButton({
      getText: () => initialRequest.textContent, label: "Copy initial request",
    }));
    errorCopy.append(createCopyButton({getText: () => error.textContent, label: "Copy error"}));
  }).catch(() => {});
  let receipt, statusCurrent = false, retrying = false, stopped = false, pollGeneration = 0;
  const managedProgress = requestId && identity.backend === "snajpagent";
  const pollInterval = 1000, transientGrace = 60000, statusDeadline = 10000;
  const unavailableStatusRead = "Unable to read initialization status.";
  const retryNotice = "Can’t refresh session progress. Retrying…";
  const transientStatusRead = new Error(unavailableStatusRead);
  const busyStatusRead = new Error("preparation_status_busy");
  let statusRead, missedStatus = 0, firstMissStarted, hardStatusFailure = false;
  function showError(message) {
    // Replacing an unchanged text node clears the user's selection each poll.
    if (error.textContent !== message) error.textContent = message;
    error.hidden = !message;
    errorCopy.hidden = !message;
  }
  async function request(url, options) {
    const response = await fetch(url, {credentials: "same-origin", cache: "no-store", ...options});
    const result = await response.json().catch(() => { throw new Error(unavailableStatusRead); });
    if (!response.ok) throw new Error(result?.error || unavailableStatusRead);
    return result;
  }
  async function readManagedStatus(headers) {
    const controller = new AbortController();
    statusRead = controller;
    const deadline = window.setTimeout(() => controller.abort(), statusDeadline);
    try {
      let response;
      try {
        response = await fetch(endpoint, {credentials: "same-origin", cache: "no-store",
          redirect: "manual", headers, signal: controller.signal});
      } catch (_) { throw transientStatusRead; }
      if (response.redirected || response.type === "opaqueredirect") throw new Error(unavailableStatusRead);
      let result;
      try { result = await response.json(); }
      catch (failure) {
        if (controller.signal.aborted || failure instanceof TypeError) throw transientStatusRead;
        throw new Error(unavailableStatusRead);
      }
      if (!response.ok) {
        if (response.status === 503 && result?.requestId === requestId && result.code === "preparation_status_busy") {
          throw busyStatusRead;
        }
        if (response.status === 503 &&
            (result?.requestId === requestId && result.code === "preparation_persistence_unconfirmed" ||
             result?.error === "Service Unavailable" && result.code === undefined && result.requestId === undefined)) {
          throw transientStatusRead;
        }
        const accessError = [401, 403, 404].includes(response.status) && typeof result?.error === "string" && result.error;
        throw new Error(accessError || unavailableStatusRead);
      }
      if (!["running", "paused", "ready", "gone", "accepting", "handed_off", "failed", "conflict", "cancelled"].includes(result?.state) ||
          typeof result.phase !== "string" || !result.phase ||
          !Number.isSafeInteger(result.preparationAttempt) || result.preparationAttempt < 1 ||
          ["detail", "error", "initialRequest"].some(key => result[key] !== undefined && typeof result[key] !== "string") ||
          ["canRetry", "canSetName"].some(key => result[key] !== undefined && typeof result[key] !== "boolean")) {
        throw new Error(unavailableStatusRead);
      }
      return result;
    } finally {
      window.clearTimeout(deadline);
      statusRead = undefined;
    }
  }
  function withdrawActions() {
    statusCurrent = false;
    retry.hidden = retry.disabled = true;
    if (nameForm) nameForm.hidden = true;
  }
  function suspendStatus(message = unavailableStatusRead) {
    withdrawActions();
    if (managedProgress) {
      hardStatusFailure = true;
      missedStatus = 0;
      firstMissStarted = undefined;
      phase.textContent = "";
      phase.removeAttribute("title");
      leaveNote.hidden = true;
    }
    showError(message);
  }
  function missManagedStatus(started, busy) {
    withdrawActions();
    missedStatus = Math.min(missedStatus + 1, 3);
    if (hardStatusFailure) return;
    if (receipt) phase.title = "Last confirmed progress";
    // A matching busy receipt confirms the portal is still handling the request.
    if (busy) {
      firstMissStarted = undefined;
      if (error.textContent === retryNotice) showError("");
      return;
    }
    firstMissStarted ??= started;
    if (missedStatus >= 3 && Date.now() - firstMissStarted >= transientGrace && !error.textContent) showError(retryNotice);
  }
  function render(next, actionsCurrent = true) {
    const presentation = requestId ? preparationProgress(next, identity, sessionPreparation) : null;
    if (requestId ? ignorePreparationStatus(next, receipt) : receipt && next.attempt < receipt.attempt) {
      suspendStatus();
      return;
    }
    if (managedProgress) {
      missedStatus = 0;
      firstMissStarted = undefined;
      hardStatusFailure = false;
      phase.removeAttribute("title");
    }
    receipt = next;
    statusCurrent = actionsCurrent;
    if (typeof next.initialRequest === "string") {
      if (initialRequest.textContent !== next.initialRequest) initialRequest.textContent = next.initialRequest;
      requestPanel.hidden = !next.initialRequest;
    }
    const destination = requestId ? presentation.destination :
      (["ready", "conflict"].includes(next.state) ? `/${encodeURIComponent(slug)}/` : "");
    if (destination) { stopped = true; window.location.replace(destination); return; }
    stopped = Boolean(presentation?.stopped);
    title.textContent = ["running", "accepting", "handed_off"].includes(next.state) ? "Creating session" :
      next.state === "gone" ? "Session is no longer available" :
      next.state === "conflict" || presentation?.roomUnavailable ? "Session request needs attention" :
      next.state === "cancelled" ? "Session was not created" : "Initialization stopped";
    leaveNote.hidden = stopped || next.state === "cancelled" || presentation?.canSetName || presentation?.roomUnavailable;
    const phaseText = requestId ? presentation.phase : next.phase;
    if (phase.textContent !== phaseText) phase.textContent = phaseText;
    const startedAt = requestId ? identity.startedAt : next.startedAt;
    const seconds = Math.max(0, Math.floor((Date.now() - Date.parse(startedAt)) / 1000));
    elapsed.textContent = Number.isFinite(seconds) ? `Elapsed: ${Math.floor(seconds / 60)}m ${seconds % 60}s` : "";
    const sourceURL = !requestId && /^\/[A-Za-z0-9][A-Za-z0-9_-]*\/$/.test(next.sourceUrl || "") ? next.sourceUrl : "";
    source.hidden = !sourceURL || next.state === "running";
    if (sourceURL) source.href = sourceURL;
    else source.removeAttribute("href");
    showError(nameStorageError || (presentation?.error ?? next.error) || "");
    retry.hidden = !statusCurrent || (requestId ? !presentation.retry : !["failed", "paused"].includes(next.state));
    retry.textContent = presentation?.canSetName ? "Retry naming" : requestId ? "Retry creation" : "Retry initialization";
    retry.disabled = !statusCurrent || retrying || Boolean(nameSelection?.pending);
    if (nameForm) {
      const pending = nameSelection?.pending;
      nameForm.hidden = !statusCurrent || (!presentation.canSetName && !pending);
      if (pending) nameInput.value = pending.name;
      nameInput.disabled = retrying || Boolean(pending) || Boolean(nameStorageError);
      nameInput.required = !pending;
      nameSubmit.disabled = retrying || Boolean(nameStorageError);
      nameSubmit.textContent = pending ? "Retry saved name" : "Use name and continue";
    }
  }
  async function poll() {
    const generation = pollGeneration;
    const started = Date.now();
    try {
      if (retrying) return;
      const headers = requestId ? {"X-Workspace-Preparation-Receipt": identity.receiptId} : undefined;
      const next = managedProgress ? await readManagedStatus(headers) : await request(endpoint, {headers});
      if (generation === pollGeneration) render(next);
    } catch (failure) {
      if (generation !== pollGeneration) return;
      if (managedProgress && (failure === transientStatusRead || failure === busyStatusRead)) {
        missManagedStatus(started, failure === busyStatusRead);
      } else suspendStatus(managedProgress ? failure.message : unavailableStatusRead);
    } finally {
      if (!stopped) window.setTimeout(poll, pollInterval * 2 ** Math.max(0, missedStatus - 1));
    }
  }
  retry.addEventListener("click", async () => {
    if (!statusCurrent || retry.hidden || retrying || stopped || nameSelection?.pending) return;
    ++pollGeneration;
    statusRead?.abort();
    retrying = true; render(receipt, false);
    try {
      render(await request(`${endpoint}/retry`, {
        method: "POST", headers: {"Content-Type": "application/json"},
        body: JSON.stringify({receiptId: receipt.receiptId, attempt: receipt.attempt}),
      }), false);
    } catch (_) { suspendStatus(); }
    finally { retrying = false; }
  });
  nameForm?.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (!statusCurrent || nameForm.hidden || retrying || stopped || !nameSelection) return;
    ++pollGeneration;
    retrying = true; render(receipt, false);
    let nameFailure;
    try { render(await nameSelection.submit(receipt.attempt, nameInput.value), false); }
    catch (failure) { nameFailure = failure.message; }
    finally {
      retrying = false;
      if (nameFailure) showError(nameFailure);
    }
  });
  poll();
})();
