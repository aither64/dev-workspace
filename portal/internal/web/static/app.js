(async () => {
  let refreshPolicy = null;
  let sharedTranscriptPresentation = null, sharedTranscriptVisible = null;
  const protectedSendFrontier = Symbol("protectedSendFrontier");
  const protectedOrdinarySend = Symbol("protectedOrdinarySend");
  const protectedOrdinaryEvent = Symbol("protectedOrdinaryEvent");
  const protectedInputEvent = Symbol("protectedInputEvent");
  const protectedQueueSequences = Symbol("protectedQueueSequences");
  const validEventSequence = value => /^[1-9][0-9]{0,18}$/.test(value || "") && BigInt(value) <= 9223372036854775807n;
  const protectedStopFrontier = Symbol("protectedStopFrontier");
  const protectedComposerFrontiers = Symbol("protectedComposerFrontiers");
  const protectedActivityRead = Symbol("protectedActivityRead");
  const protectedSessionTiming = {"X-Workspace-Session-Timing": "1"};
  const protectedControllerAttached = Symbol("protectedControllerAttached");
  const protectedTurnCounts = Symbol("protectedTurnCounts");
  const protectedPlanOffer = Symbol("protectedPlanOffer");
  const protectedHistoryProjection = Symbol("protectedHistoryProjection");
  const protectedHistoryEarlierBound = Symbol("protectedHistoryEarlierBound");
  const earlierHistoryVersion = "earlier-v1";
  const protectedHistoryQueueOrigins = Symbol("protectedHistoryQueueOrigins");
  const protectedQueueOrigin = Symbol("protectedQueueOrigin");
  const protectedProvisionalInput = Symbol("protectedProvisionalInput");
  const protectedHistoryMarkdown = Symbol("protectedHistoryMarkdown");
  const protectedHistoryRetry = Symbol("protectedHistoryRetry");
  const protectedHistoryTransportLoss = Symbol("protectedHistoryTransportLoss");
  const conversationLoadFailure = "Couldn’t load the conversation.";
  const conversationReconnecting = "Reconnecting…";
  const protectedSendRenewal = Symbol("protectedSendRenewal");
  const protectedSendAttachmentsReleased = Symbol("protectedSendAttachmentsReleased");
  const protectedMemberRefusal = Symbol("protectedMemberRefusal");
  const protectedWaitingOwner = Symbol("protectedWaitingOwner");
  const apiPath = (slug, operation) => `/api/sessions/${encodeURIComponent(slug)}/${operation}`;
  const createRequest = (fetchRequest) => async (path, {readSendFrontier, readOrdinaryEvent, readInputEvent, readQueueSequences, readStopFrontier, readComposerFrontiers, readControllerAttached, readTurnCounts, readControllerBusy, readSendRenewal, readSendAttachments, readMemberRefusal, readHistoryProjection, expectedStatus, ...options} = {}) => {
    const headers = new Headers(options.headers);
    if (!headers.has("Content-Type")) headers.set("Content-Type", "application/json");
    let response;
    try { response = await fetchRequest(path, {...options, headers}); }
    catch (error) {
      if (readHistoryProjection && error instanceof TypeError) error[protectedHistoryTransportLoss] = true;
      throw error;
    }
    options.signal?.throwIfAborted();
    if (response.ok && expectedStatus && response.status !== expectedStatus) throw new Error("Message delivery could not be confirmed.");
    if (response.ok && (response.status === 204 || response.status === 205 || options.method === "HEAD")) return {};
    let data;
    try { data = await response.json(); }
    catch (error) {
      options.signal?.throwIfAborted();
      if (readHistoryProjection && error instanceof TypeError) {
        if (response.ok) error[protectedHistoryTransportLoss] = true;
        else error.status = response.status;
      }
      if (response.ok || error.name !== "SyntaxError") throw error;
      data = {};
    }
    options.signal?.throwIfAborted();
    if (!response.ok) { data ??= {}; const error = new Error(data.error || `Request failed (${response.status})`); error.status = response.status; error.code = data.code; error.currentTarget = data.currentTarget; error.receiptId = data.receiptId; error.notSent = data.notSent === true; error.retryable = typeof data.retryable === "boolean" ? data.retryable : undefined; error.pending = data.pending === true; error.clientUserMessageId = data.clientUserMessageId; error.delivery = data.delivery; error.stop = data.stop;
      if (readControllerBusy) error.controllerBusy = response.headers.get("X-Workspace-Controller-Busy") === "1";
      if (readSendRenewal) {
        const renewal = response.headers.get("X-Workspace-Send-Renewal");
        if (response.status === 503 && error.code === "message_not_sent" && data.notSent === true &&
            (data.pending === undefined || data.pending === false)) {
          if (renewal === null) {
            error[protectedSendRenewal] = false;
            if (readSendAttachments && data.retryable === false && response.headers.get("X-Workspace-Send-Attachments") === "released") {
              error[protectedSendAttachmentsReleased] = true;
            }
          }
          else if (data.retryable === true && (renewal === "1" || renewal === "direct")) {
            error[protectedSendRenewal] = renewal === "1" ? true : renewal;
          }
        }
      }
      if (readMemberRefusal && response.status === 503 && error.code === "message_not_sent" && error.notSent &&
          data.retryable === false && (data.pending === undefined || data.pending === false) &&
          response.headers.get("X-Workspace-Member-Refusal") === "1") error[protectedMemberRefusal] = true;
      if (readHistoryProjection && response.status === 503) {
        error[protectedHistoryRetry] = response.headers.get("X-Workspace-History-Retry") === "1";
      }
      throw error;
    }
    if (readHistoryProjection && data && typeof data === "object") {
      data[protectedHistoryProjection] = response.headers.get("X-Workspace-History-Projection");
      if (data[protectedHistoryProjection] === earlierHistoryVersion && response.status === 200) {
        if (["X-Workspace-Send-Frontier", "X-Workspace-Ordinary-Send", "X-Workspace-Plan-Row",
          "X-Workspace-Plan-Same", "X-Workspace-Plan-Transfer", "X-Workspace-History-Queue-Origins",
          "X-Workspace-History-Markdown"].some(header => response.headers.has(header))) {
          throw new Error(conversationLoadFailure);
        }
        data[protectedHistoryEarlierBound] = response.headers.get("X-Workspace-History-Earlier-Bound");
      }
      data[protectedHistoryMarkdown] = response.headers.get("X-Workspace-History-Markdown") === "1";
      if (response.status === 200) data[protectedHistoryQueueOrigins] = response.headers.get("X-Workspace-History-Queue-Origins");
    }
    if (readSendFrontier && data && typeof data === "object") {
      data[protectedSendFrontier] = response.headers.get("X-Workspace-Send-Frontier");
      data[protectedOrdinarySend] = response.headers.get("X-Workspace-Ordinary-Send");
      data[protectedPlanOffer] = {
        row: response.headers.get("X-Workspace-Plan-Row"),
        same: response.headers.get("X-Workspace-Plan-Same"),
        transfer: response.headers.get("X-Workspace-Plan-Transfer"),
      };
    }
    if (readOrdinaryEvent && data && typeof data === "object") {
      data[protectedOrdinaryEvent] = response.headers.get("X-Workspace-Ordinary-Event");
    }
    if (readInputEvent && response.status === 202 && data && typeof data === "object") {
      data[protectedInputEvent] = response.headers.get("X-Workspace-Input-Event");
    }
    if (readQueueSequences && response.status === 200 && Array.isArray(data) && data.length <= 100) {
      const header = response.headers.get("X-Workspace-Queue-Sequences");
      const sequences = header?.length <= 1999 ? header.split(",") : [];
      if (sequences.length === data.length && sequences.every((seq, i) => validEventSequence(seq) &&
          (i === 0 || BigInt(seq) > BigInt(sequences[i - 1])))) data[protectedQueueSequences] = sequences;
    }
    if (readStopFrontier && data && typeof data === "object") {
      data[protectedStopFrontier] = response.headers.get("X-Workspace-Stop-Frontier");
    }
    if (readControllerAttached && data && typeof data === "object") {
      data[protectedControllerAttached] = response.headers.get("X-Workspace-Controller-Attached");
    }
    if (readTurnCounts && data && typeof data === "object") {
      const proof = response.headers.get("X-Workspace-Turn-Counts");
      data[protectedTurnCounts] = proof === "sampled" ? "sampled" : proof === "1";
    }
    if (readComposerFrontiers && data && typeof data === "object") {
      data[protectedComposerFrontiers] = {
        followUp: response.headers.get("X-Workspace-Queue-Frontier"),
        steer: response.headers.get("X-Workspace-Steer-Frontier"),
        turn: data.currentTurnId,
      };
    }
    return data;
  };
  const createSessionClient = (slug, request, conversation, selectedMember = "", observationIdentity = "") => ({
    thread: conversation?.thread,
    threadPage: conversation?.threadPage,
    activity: conversation?.activity,
    provider: conversation?.provider,
    workerProvider: conversation?.workerProvider,
    workerProviderModels: conversation?.workerProviderModels,
    changeWorkerProvider: conversation?.changeWorkerProvider,
    workerProviderOperation: conversation?.workerProviderOperation,
    pending: conversation?.pending,
    modes: () => request("/api/collaboration-modes"),
    queue: conversation?.queue,
    reconcileQueue: conversation?.reconcileQueue,
    message: conversation?.message,
    deliveries: conversation?.deliveries,
    delivery: conversation?.delivery,
    admitDelivery: conversation?.admitDelivery,
    acknowledgeMessages: conversation?.acknowledgeMessages,
    queueMessage: conversation?.queueMessage,
    deleteQueued: conversation?.deleteQueued,
    startQueue: conversation?.startQueue,
    settings: conversation?.settings,
    goal: conversation?.goal,
    mutateGoal: conversation?.mutateGoal,
    currentSettings: conversation?.currentSettings,
    models: conversation?.models,
    fork: (name, creationDate, model, reasoningEffort, sensitive = false, browserNotificationsEnabled = true, provider = "", automaticGoals = undefined) => request(`${apiPath(slug, "fork")}${selectedMember ? `?member=${encodeURIComponent(selectedMember)}` : ""}`, {
      method: "POST", body: JSON.stringify({name, creationDate, ...(model === undefined ? {} : {model}), ...(reasoningEffort === undefined ? {} : {reasoningEffort}), browserNotificationsEnabled, ...(typeof automaticGoals === "boolean" ? {automaticGoals} : {}), ...(provider ? {provider} : {}), ...(sensitive ? {sensitive: true} : {})}),
    }),
    controlCluster: (kind, action) => request(apiPath(slug, `${action}-cluster`), {
      method: "POST", body: JSON.stringify({kind}),
    }),
    details: (options = {}) => {
      const headers = new Headers(options.headers);
      if (observationIdentity) headers.set("X-Session-Observation", observationIdentity);
      return request(`${apiPath(slug, "details")}${selectedMember ? `?member=${encodeURIComponent(selectedMember)}` : ""}`, {...options, headers});
    },
    autoArchive: () => request(apiPath(slug, "auto-archive")),
    autoArchiveHold: (hold, targetId) => request(apiPath(slug, "auto-archive"), {
      method: "POST", body: JSON.stringify({hold, targetId}),
    }),
    directory: (path, cursor, options) => request(`${apiPath(slug, "directory")}?path=${encodeURIComponent(path)}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`, options),
    file: (path, options) => request(`${apiPath(slug, "file")}?artifact=${encodeURIComponent(path)}`, options),
    artifactPreview: (path, options) => request(`${apiPath(slug, "artifact-preview")}?path=${encodeURIComponent(path)}`, options),
    archive: (mode, targetId, receiptId) => request(apiPath(slug, "archive"), {
      method: "POST", body: JSON.stringify({mode, targetId, ...(receiptId ? {receiptId} : {})}),
    }),
    revive: (allowAbandoned, targetId, receiptId) => request(apiPath(slug, "revive"), {
      method: "POST", body: JSON.stringify({allowAbandoned, targetId, ...(receiptId ? {receiptId} : {})}),
    }),
    deleteSession: (force, targetId, receiptId) => request(apiPath(slug, "delete"), {
      method: "POST", body: JSON.stringify({force, targetId, ...(receiptId ? {receiptId} : {})}),
    }),
    operation: () => request(apiPath(slug, "operation")),
    cancelArchivePreparation: (receiptId, attempt) => request(`${apiPath(slug, "operation")}/cancel`, {
      method: "POST", body: JSON.stringify({receiptId, attempt}),
    }),
    retryOperation: (receiptId, journalId, force) => {
      const body = {receiptId, journalId};
      if (force !== undefined) body.force = force;
      return request(`${apiPath(slug, "operation")}/retry`, {
        method: "POST", body: JSON.stringify(body),
      });
    },
    dismissOperation: (receiptId) => request(apiPath(slug, "operation"), {
      method: "DELETE", body: JSON.stringify({receiptId}),
    }),
    interrupt: conversation?.interrupt,
    implementPlan: (payload) => request(apiPath(slug, "implement-plan"), {
      method: "POST", body: JSON.stringify(payload),
    }),
    respond: conversation?.respond,
    snooze: conversation?.snooze,
    eventsPath: conversation?.eventsPath,
  });
  const currentCompletedPlan = (payload) => payload.latestTurnId ?
    [...(payload.entries || [])].reverse().find((entry) => (
      entry.turnId === payload.latestTurnId && entry.kind === "plan" &&
      entry.turnStatus === "completed" && (entry.text || "").trim()
    )) : undefined;
  const planIdentity = (turnId, digest) => JSON.stringify([turnId, digest]);
  const planActionContext = (turnId, digest) => `plan:${turnId}:${digest}`;
  const pendingPlanImplementation = (attempts, turnId, digest) => Boolean(
    matchingSendAttempt([...attempts], "Implement the plan.", planActionContext(turnId, digest))
  );
  const planRecoveryRequest = (attempt, latestTurnId) => {
    if (attempt.message !== "Implement the plan.") return null;
    const legacy = /^plan:([0-9a-f]{64})$/.exec(attempt.context || "");
    if (legacy) return {action: "recover", planSha256: legacy[1], clientUserMessageId: attempt.id};
    const current = /^plan:(.+):([0-9a-f]{64})$/.exec(attempt.context || "");
    if (!current || !latestTurnId || current[1] === latestTurnId) return null;
    return {action: "recover", planContextVersion: 2, planTurnId: current[1], planSha256: current[2], clientUserMessageId: attempt.id};
  };
  const recoveryInputState = (recovery, interactive) => {
    const state = recovery.state;
    const reason = recovery.inputBlockedReason || recovery.error ||
      (!["active", "idle", "waiting"].includes(state) ||
       state !== "active" && typeof recovery.executionHeld !== "boolean" ?
        recovery.error || "Session access must be restored before sending." : "");
    return {state, reason, ready: interactive === true && !reason,
      executionHeld: typeof recovery.executionHeld === "boolean" ? recovery.executionHeld : state !== "active"};
  };
  const stopOutcomeConfirmed = result => result?.goalPaused === true &&
    !result.pauseError && !result.interruptError && !result.reconcileError && (result.interrupted || result.idle);
  const stopOutcomeMessage = (result, error = null) => {
    if (!result || typeof result.goalPaused !== "boolean") return error?.message || "";
    if (stopOutcomeConfirmed(result)) return "Stop confirmed.";
    if (result.goalPaused && !result.pauseError && !result.interrupted && !result.idle) return "Goal paused. The current turn may still be running.";
    if (!result.goalPaused || result.pauseError) return "Stop is incomplete. Goal continuation may still be active.";
    return "Stop could not be fully confirmed. Check the current goal and turn.";
  };
  const createThreadStatusBadge = (badge, initialThreadId, onRecovery = () => {}) => {
    let threadId = initialThreadId, generation = 0, nativeStatus = null, verifiedIdle = false;
    const render = () => {
      if (!badge || nativeStatus === null) return;
      badge.textContent = nativeStatus === "notLoaded" && verifiedIdle ? "Idle" : nativeStatus || "Connected";
      badge.className = `badge ${nativeStatus === "active" ? "active" : ""}`;
    };
    const selectThread = (id) => {
      if (id === threadId) return;
      threadId = id;
      generation++;
      verifiedIdle = false;
      nativeStatus = "";
      render();
    };
    return {
      selectThread,
      capture: () => ({threadId, generation}),
      isVerifiedIdle: (id) => id === threadId && verifiedIdle,
      transcript: (id, status) => {
        selectThread(id);
        nativeStatus = status;
        if (!["idle", "notLoaded"].includes(status)) {
          verifiedIdle = false;
          generation++;
        }
        render();
      },
      recovery: (read, recovery) => {
        // A reply cannot prove idle after selection or newer activity changed.
        if (!read?.threadId || read.threadId !== threadId || read.generation !== generation) return;
        verifiedIdle = recovery?.state === "idle" && !recovery.error &&
          !recovery.inputBlockedReason && !recovery.workKind;
        if (!verifiedIdle) generation++;
        render();
        onRecovery();
      },
    };
  };
  // Plan rendering and pending-request refreshes share one owner for the composer.
  const createComposerView = (panel, form, pending, interrupt = form?.querySelector("#interrupt")) => {
    const page = (form || interrupt || panel).ownerDocument;
    const chat = form?.closest(".chat-panel");
    const interruptHome = interrupt?.parentElement;
    let planVisible = false, composerVisible = false;
    let interruptBusy = false;

    const update = ({focusComposer = false, previousQuestion = null, previousFocus = page.activeElement} = {}) => {
      const question = pending?.querySelector(".question-approval");
      const showPlan = planVisible && !question;
      const hideComposer = Boolean(question || showPlan && !composerVisible);
      const moveFocus = focusComposer || previousQuestion ||
        (hideComposer && form?.contains(previousFocus)) ||
        (!showPlan && panel?.contains(previousFocus));
      if (hideComposer && form && !form.hidden) {
        form.querySelectorAll(":popover-open").forEach((menu) => menu.hidePopover());
      }
      const interruptParent = question ? question.querySelector(".question-heading") : interruptHome;
      if (interrupt && interrupt.parentElement !== interruptParent) interruptParent.append(interrupt);
      if (panel) panel.hidden = !showPlan;
      if (form) form.hidden = hideComposer;
      chat?.classList.toggle("plan-decision", showPlan && hideComposer);
      if (interrupt && previousFocus === interrupt && !interrupt.disabled && (question || !hideComposer)) {
        if (page.activeElement !== interrupt) interrupt.focus();
      } else if (moveFocus) {
        const matchingQuestion = previousQuestion && [...pending.querySelectorAll(".question-approval")]
          .find((entry) => previousQuestion.dataset.promptKey ? entry.dataset.promptKey === previousQuestion.dataset.promptKey :
            entry.dataset.requestId === previousQuestion.dataset.requestId);
        const matchingControl = matchingQuestion && [...matchingQuestion.querySelectorAll("input, textarea, button")]
          .find((control) => !control.disabled && control.name && control.name === previousFocus.name &&
            (previousFocus.type !== "radio" || control.value === previousFocus.value));
        const target = matchingControl || (question ?
          question.querySelector(".input-wizard input:checked:not(:disabled)") ||
            question.querySelector(".input-wizard input:not(:disabled), .input-wizard textarea:not(:disabled), .input-wizard button:not(:disabled)") :
          showPlan ? panel?.querySelector("#plan-keep-planning") || panel?.querySelector(".approval-actions button:last-child") : form?.querySelector("textarea"));
        target?.focus({preventScroll: true});
        if (matchingControl && previousFocus.selectionStart !== null && previousFocus.selectionStart !== undefined) {
          matchingControl.setSelectionRange(previousFocus.selectionStart, previousFocus.selectionEnd);
        }
      }
    };

    return {
      restoreFocus(previousFocus, previousQuestion) {
        if (page.activeElement === page.body) update({previousFocus, previousQuestion});
      },
      setInterruptEnabled(enabled) {
        if (!interrupt) return;
        const wasFocused = page.activeElement === interrupt;
        interrupt.disabled = !enabled || interruptBusy;
        if (wasFocused && !enabled) update({focusComposer: true});
      },
      setInterruptPending(pending) {
        if (!interrupt) return;
        interruptBusy = pending;
        interrupt.textContent = pending ? "Stopping…" : "Stop";
        if (pending) interrupt.disabled = true;
      },
      setPlanVisible(visible, focusComposer = false, keepComposer = false) {
        planVisible = visible;
        composerVisible = keepComposer;
        update({focusComposer});
      },
      replacePending(entries) {
        const previousFocus = page.activeElement;
        const previousQuestion = pending.contains(previousFocus) ? previousFocus.closest(".question-approval") : null;
        pending.replaceChildren(...entries);
        update({previousFocus, previousQuestion});
      },
    };
  };
  const setControlLabel = (control, label) => {
    const target = control.querySelector(".rail-label") || control;
    target.textContent = label;
    if (target !== control) {
      control.title = label;
      control.setAttribute("aria-label", label);
    }
  };
  const automaticReasoningLabel = () => "Automatic";
  const messageActionLabel = (active) => active ? "Steer now" : "Send";
  const shouldSubmitMessage = (event) => (
    event.key === "Enter" && !event.shiftKey && !event.isComposing
  );
  const bindComposerActions = (form, listen, {canSubmitFromKeyboard, submit, queue}) => {
    listen(form.elements.message, "keydown", event => {
      if (!shouldSubmitMessage(event)) return;
      event.preventDefault();
      if (canSubmitFromKeyboard()) form.requestSubmit();
    });
    listen(form, "submit", event => { event.preventDefault(); void submit(); });
    listen(form.querySelector("#message-queue"), "click", queue);
  };
  const mountComposerUploads = (form, assets, options) => {
    const root = form.querySelector("#message-uploads");
    return root ? assets.mountUploads(root, {
      dropTarget: form, pasteTarget: form.elements.message,
      controlsRoot: form.querySelector("#message-upload-controls"), ...options,
    }) : null;
  };
  const renderComposerActions = (send, queue, {steering, sendEnabled, queueVisible, queueEnabled, queueTitle = ""}) => {
    if (send) {
      const label = messageActionLabel(steering);
      if (send.textContent !== label) send.textContent = label;
      if (send.disabled !== !sendEnabled) send.disabled = !sendEnabled;
    }
    if (queue) {
      if (queue.hidden !== !queueVisible) queue.hidden = !queueVisible;
      if (queue.disabled !== !queueEnabled) queue.disabled = !queueEnabled;
      if (queue.title !== queueTitle) queue.title = queueTitle;
    }
  };
  const renderComposerStatus = (element, message, warning = false) => {
    if (!element) return;
    element.textContent = message;
    element.classList.toggle("warning", warning);
    element.hidden = !message;
  };
  const messageMode = value => ["send", "steer", "queue"].includes(value) ? value : undefined;
  const messageModeText = (requested, confirmed, chat = false) => {
    const labels = {send: "Send", steer: "Steer now", queue: "Queue next"};
    const outcomes = chat ? {send: "Send", steer: "Steer", queue: "Queued"} : labels;
    requested = messageMode(requested);
    confirmed = messageMode(confirmed);
    if (!requested) return confirmed ? ["Mode unknown", `Confirmed · ${outcomes[confirmed]}`] : ["Mode unknown"];
    if (confirmed === requested) return [outcomes[confirmed]];
    if (confirmed) return [`Requested · ${labels[requested]}`, `Confirmed · ${outcomes[confirmed]}`];
    return [chat ? `Requested · ${labels[requested]}` : labels[requested]];
  };
  const appendMessageModes = (page, container, labels) => {
    for (const label of labels) {
      const mode = page.createElement("small");
      mode.className = "message-mode";
      mode.textContent = label;
      container.append(mode);
    }
  };
  const codexRequestedMode = entry => entry.action === "queue" ? "queue" :
    ["send", "steer"].includes(entry.requestedMode) ? entry.requestedMode : undefined;
  const codexConfirmedMode = (attempt, receipt) => {
    if (receipt?.clientUserMessageId !== attempt.id) return;
    if (typeof receipt.queuedSubmissionId === "string" && receipt.queuedSubmissionId.trim() &&
        !receipt.turnId) return "queue";
    if (!receipt.queuedSubmissionId && typeof receipt.turnId === "string" && receipt.turnId.trim() &&
        typeof receipt.steered === "boolean") return receipt.steered ? "steer" : "send";
  };
  const protectedEventMode = kind => kind === "steering_added" ? "steer" :
    kind === "future_turn_queued" || kind === "future_turn_edited" ? "queue" :
    kind === "input_received" ? "send" : undefined;
  const protectedRequestedMode = entry => entry.unbound ? "send" :
    entry.delivery === "steer" ? "steer" : entry.delivery === "followUp" ? "queue" : "send";
  const protectedChatModeLabel = entry => {
    if (entry.kind !== "userMessage" || entry[protectedProvisionalInput]) return "";
    const event = /^event\/([1-9][0-9]{0,18})\/(steering_added|future_turn_queued|future_turn_edited)$/.exec(entry.itemId);
    if (!event || !validEventSequence(event[1])) return "";
    return protectedEventMode(event[2]) === "steer" ? "Steer" : "Queued";
  };
  const codexChatModes = (entry, receipt, owner) => {
    const requested = receipt && codexRequestedMode(receipt);
    if (!requested || !owner || receipt.codexObservation !== owner || receipt.context ||
        entry.kind !== "userMessage" || entry.itemId?.startsWith("fork/") || receipt.state !== "observed" ||
        entry.clientUserMessageId !== receipt.id || !/^[0-9a-f]{64}$/.test(receipt.transcriptDigest || "") ||
        entry.clientUserMessageDigest !== receipt.transcriptDigest ||
        !sameAttemptAttachments(receipt.attachmentIds, (entry.attachments || []).map(file => file.id))) return [];
    return messageModeText(requested, receipt.confirmedMode, true);
  };
  const reconcileCodexChatRows = (entries, pending, previous) => {
    const next = new Map();
    if (!pending.size && !previous.size) return next;
    for (const entry of entries) {
      const id = entry.clientUserMessageId;
      if (!id || !pending.has(id) && !previous.get(id)?.labels) continue;
      if (next.has(id) || entry.kind !== "userMessage" || entry[protectedProvisionalInput] ||
          !entry.turnId || !entry.itemId || entry.itemId.startsWith("fork/") ||
          !/^[0-9a-f]{64}$/.test(entry.clientUserMessageDigest || "")) {
        next.set(id, null);
        continue;
      }
      const identity = JSON.stringify([entry.turnId, entry.itemId, id, entry.clientUserMessageDigest,
        (entry.attachments || []).map(file => file.id)]);
      const prior = previous.get(id);
      // Reuse the proof only while this exact row remains in the current transcript.
      const row = prior?.identity === identity ? prior : {identity};
      row.entry = entry;
      next.set(id, row);
    }
    return next;
  };
  const updateMessageModeFooter = (page, footer, previous, labels) => {
    const signature = labels.join("\n");
    if (previous?.signature === signature) return previous;
    if (!labels.length) {
      previous?.node.remove();
      return;
    }
    const node = previous?.node || page.createElement("span");
    node.className = "message-mode-labels";
    node.replaceChildren();
    appendMessageModes(page, node, labels);
    if (!previous) footer.insertBefore(node, footer.firstChild || null);
    return {node, signature};
  };
  const queuedMessageRow = (page, message) => {
    const row = page.createElement("li"), text = page.createElement("span");
    text.textContent = message;
    row.append(text);
    return {row, text};
  };
  const queuedMessageControl = (page, label, action) => {
    const button = page.createElement("button");
    button.type = "button";
    button.className = "quiet queue-remove";
    button.textContent = label;
    button.addEventListener("click", action);
    return button;
  };
  const queuedMessageActions = (page, controls) => {
    if (controls.length < 2) return controls;
    const actions = page.createElement("div");
    actions.className = "queue-actions";
    actions.append(...controls);
    return [actions];
  };
  const renderQueueReadStatus = (notice, retry, state) => {
    notice.hidden = retry.hidden = !state.warning;
    notice.querySelector("span").textContent = state.warning ? state.hasValue ?
      "Queued messages could not be refreshed. The last result may be out of date." :
      "Queued messages could not be loaded." : "";
  };
  const shouldFollowTranscript = (element, threshold = 48) => (
    element.scrollHeight - element.clientHeight - element.scrollTop <= threshold
  );
  const transcriptFollowOnScroll = (follow, element, userInitiated) => (
    userInitiated ? shouldFollowTranscript(element) : follow
  );
  const sendAcknowledgementCandidates = (entries, attempts, excludedIDs = new Set(), limit = 100) => {
    const observed = new Map((entries || []).filter((entry) => (
      entry.clientUserMessageId && /^[0-9a-f]{64}$/.test(entry.clientUserMessageDigest || "")
    )).map((entry) => [entry.clientUserMessageId, entry.clientUserMessageDigest]));
    return (attempts || []).filter((attempt) => (
      observed.has(attempt.id) && !excludedIDs.has(attempt.id)
    )).slice(0, limit).map((attempt) => ({
      ...attempt, transcriptDigest: observed.get(attempt.id),
    }));
  };
  const createTranscriptAcknowledgementScheduler = (run, retryDelay = 2000) => {
    let active = false, queued = false, retryTimer = null;
    const schedule = () => {
      if (active) { queued = true; return; }
      if (retryTimer !== null) clearTimeout(retryTimer);
      retryTimer = null;
      active = true;
      Promise.resolve().then(run).then((result) => {
        if (result?.again) queued = true;
        if (result?.retry && !queued) retryTimer = setTimeout(schedule, retryDelay);
      }).catch(() => {
        if (!queued) retryTimer = setTimeout(schedule, retryDelay);
      }).finally(() => {
        active = false;
        if (queued) { queued = false; queueMicrotask(schedule); }
      });
    };
    return schedule;
  };
  const sha256Hex = async (text) => {
    const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
    return Array.from(new Uint8Array(digest), (value) => value.toString(16).padStart(2, "0")).join("");
  };
  const markTranscriptMessagesObserved = async (pending, entries) => {
    const changed = [];
    await Promise.all((entries || []).map(async (entry) => {
      const receipt = pending.get(entry.clientUserMessageId);
      if (!receipt || receipt.state === "observed" ||
          !/^[0-9a-f]{64}$/.test(entry.clientUserMessageDigest || "")) return;
      // The HTTP handler trims Unicode White_Space, as Go strings.TrimSpace
      // does. JavaScript trim differs for U+0085 and U+FEFF.
      const text = receipt.message.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
      const ids = receipt.attachmentIds || [];
      if (ids.length && (entry.displayText !== text ||
          JSON.stringify((entry.attachments || []).map((file) => file.id)) !== JSON.stringify(ids))) return;
      const digest = await sha256Hex(ids.length ? entry.text : text);
      if (digest !== entry.clientUserMessageDigest) return;
      const current = pending.get(receipt.id);
      if (!current || current.message !== receipt.message || JSON.stringify(current.attachmentIds || []) !== JSON.stringify(ids) || current.state === "observed") return;
      const observed = {...current, state: "observed", transcriptDigest: digest};
      pending.set(receipt.id, observed);
      changed.push(observed);
    }));
    return changed;
  };
  const isTerminalPiSend = entry => Boolean(entry && !entry.context && entry.action !== "queue" &&
    ["unsent", "failed"].includes(entry.state) && entry.retryable === false && entry.piTerminalNotSubmitted === true);
  const isTerminalCodexSend = entry => entry?.state === "unsent" && entry.retryable === false &&
    !entry.context && !entry.delivery && entry.action !== "queue";
  const isPiDelivery = entry => Boolean(entry && !entry.context && entry.action !== "queue" && ["steer", "followUp"].includes(entry.delivery));
  const isOwnerBoundCodexSend = entry => Boolean(entry?.codexObservation && !entry.context && !entry.delivery &&
    (entry.action === undefined || entry.action === "send"));
  const isCodexLookupOnly = entry => isOwnerBoundCodexSend(entry) && entry.state === "unsent" &&
    entry.codexLookupOnly === true && entry.retryable === undefined;
  const sendRetryMetadata = (entry, retryable) => isOwnerBoundCodexSend(entry) && retryable === true ?
    {codexLookupOnly: true, retryable: undefined} : {codexLookupOnly: undefined, retryable};
  const isPendingPiSend = (error, entry) => isPiDelivery(entry) && error?.status === 409 && error.code === "message_pending" &&
    error.pending === true && error.clientUserMessageId === entry.id && error.delivery === entry.delivery && error.notSent !== true;
  const messageReceiptLabel = (entry, backend = "codex") => entry.dropped || entry.dismissed || entry.state === "observed" ? "" :
    entry.state === "accepted" ? (backend === "codex" ? entry.confirmedMode === "queue" ? "Accepted" : "Sent to Codex" : "Sent") : entry.checkingDelivery ? "Checking delivery…" : entry.state === "pending" ? (isPiDelivery(entry) ? (entry.delivery === "steer" ? "Steer pending" : "Follow-up queued") : "Queued for Pi") : entry.state === "waiting" ? "Waiting to send" :
      (backend === "pi" && isTerminalPiSend(entry)) ? "Pi did not accept this message" : entry.state === "failed" ? "Not sent" : entry.state === "sending" ? "Sending…" :
      entry.state === "unsent" ? "Not sent." : entry.replacementId ? "Original outcome unknown. Another copy requested." : "Outcome unknown.";
  const messageReceiptRow = (page, state, label, text) => {
    const item = page.createElement("div"), message = page.createElement("span");
    item.className = "message-receipt";
    item.dataset.receiptState = state;
    if (label) {
      const status = page.createElement("strong");
      status.textContent = label;
      item.append(status);
    }
    message.textContent = text;
    item.append(message);
    return item;
  };
  const messageReceiptDescription = entry => entry.state === "pending" && isPiDelivery(entry) ?
    (entry.delivery === "steer" ? "Waiting for Pi to accept the steer." : "Waiting for Pi to accept the follow-up.") : "";
  const messageDispatchStorageKey = (slug, storageID) => `workspace-portal.message-dispatch.${encodeURIComponent(slug)}.${storageID}`;
  const loadSavedMessageOrder = (storage, key) => {
    const saved = JSON.parse(storage.getItem(key) || '{"schema":1,"entries":[]}');
    if (saved.schema !== 1 || !Array.isArray(saved.entries)) throw new Error("Invalid saved message order");
    return saved.entries;
  };
  // This tab owns dispatch order; the existing send/queue records still own
  // retry identity. Persist uncertainty before HTTP so reload never replays it.
  const readMessageDispatchOrder = (storage, key, backend, limit, promote, validateWaiting) => {
    const savedOrder = storage.getItem(key);
    let entries = [];
    if (promote ? savedOrder !== null : savedOrder) {
      const record = JSON.parse(savedOrder);
      if (record.schema !== 1 || !Array.isArray(record.entries) || record.entries.length > limit ||
          record.entries.some(entry => !entry || typeof entry.id !== "string" || typeof entry.message !== "string" ||
            !["send", "queue"].includes(entry.action) || !["waiting", "unknown", "unsent", "failed"].includes(entry.state) ||
            !Array.isArray(entry.attachmentIds) || entry.attachmentIds.some(id => typeof id !== "string")) ||
          new Set(record.entries.map(entry => entry.id)).size !== record.entries.length) throw new Error("Invalid saved message order");
      if (validateWaiting && record.entries.some(entry => !validateWaiting(entry))) throw new Error("Invalid saved message order");
      const owners = promote ? record.waitingOwners : undefined;
      if (owners !== undefined && (!owners || Array.isArray(owners) || typeof owners !== "object" ||
          Object.entries(owners).some(([id, owner]) => !record.entries.some(entry => entry.id === id) ||
            typeof owner !== "string" || !/^[0-9a-f]{64}$/.test(owner)))) throw new Error("Invalid saved message owners");
      entries = record.entries.map(entry => backend === "pi" && isTerminalPiSend(entry) ? {...entry, state: "failed"} :
        owners && Object.hasOwn(owners, entry.id) ? {...entry, [protectedWaitingOwner]: owners[entry.id]} : entry);
    }
    return {savedOrder, entries};
  };

  const createMessageDispatch = ({storage, key, send, accepted, pending, changed, failed, canDispatch, recoveryCondition, discoveryFor, reconcile = entry => entry, backend = "codex", limit = 20, promote, validateWaiting, selectWaitingIndex, keepWaitingPosition = false, bindWaiting = entry => entry}) => {
    let entries = [], active = false, activeID = null, recovering = false, paused = false, storageError = null;
    let activeLookup = null, discovery = null, discoveryStopped = null;
    const pauseDiscovery = (stop = false) => {
      if (!discovery) return;
      if (stop) discoveryStopped = discovery.head.id;
      discovery.abort.abort();
    };
    const confirmed = new Map();
    const fresh = new Set();
    // Pinned Send/Queue handlers return these exact validation errors before
    // native submission. Status and text must both match; other errors may
    // arrive after acceptance. Restored identities have no first-dispatch proof.
    const refusals = new Map([
      [400, new Set(["message and browser attempt ID are invalid", "too many attachments",
        "attachment IDs are invalid or repeated", "attachments are unavailable",
        "message and attachment references exceed the prompt limit", "Too many files for one prompt",
        "An attachment is unavailable, incomplete or repeated"])],
      [413, new Set(["Attachments exceed the prompt size limit", "Message and attachment references exceed the prompt limit"])],
      [409, new Set(["An uploaded file is unavailable"])],
    ]);
    let savedOrder;
    try {
      ({savedOrder, entries} = readMessageDispatchOrder(storage, key, backend, limit, promote, validateWaiting));
    } catch (error) { storageError = error; }
    const persist = next => {
      const owners = promote ? next.filter(entry => entry[protectedWaitingOwner]).map(entry => [entry.id, entry[protectedWaitingOwner]]) : [];
      const value = JSON.stringify({schema: 1, entries: next, ...(owners.length ? {waitingOwners: Object.fromEntries(owners)} : {})});
      try {
        if ((promote || recovering || discoveryFor) && storage.getItem(key) !== savedOrder) throw new Error("Saved message order changed");
        storage.setItem(key, value);
        if (storage.getItem(key) !== value) throw new Error("Message order could not be verified");
        savedOrder = value;
      } catch (error) { throw new Error("Browser storage is unavailable; message order could not be saved.", {cause: error}); }
      entries = next;
    };
    const publish = () => {
      if (storageError || discovery && entries[0] !== discovery.head) pauseDiscovery();
      changed?.(entries.map(entry => ({...entry, ...(active && !recovering && entry.id === activeID ? {state: "sending"} : {})})), active);
    };
    const checkCapacity = () => {
      if (storageError) throw new Error("Saved message order could not be loaded. Browser storage must be available before sending.");
      if (entries.length >= limit) throw new Error(`Up to ${limit} messages can wait in this tab. Resolve the first message before sending more.`);
    };
    // Retained receipt facts win before a FIFO projection or automatic send.
    const reconcileEntries = (explicit = false, retrying = false) => {
      if (active || storageError) return false;
      try {
        const prior = entries[0]?.id;
        const next = entries.map((entry, index) => confirmed.has(entry.id) ? entry :
          reconcile(entry, {explicit: explicit && index === 0, retrying: retrying && index === 0, fresh: fresh.has(entry.id)}));
        for (const entry of next) if (["accepted", "observed"].includes(entry.state)) confirmed.set(entry.id, confirmed.get(entry.id) || {});
        const remaining = next.filter(entry => !["accepted", "observed", "pending"].includes(entry.state));
        if (JSON.stringify(remaining) !== JSON.stringify(entries)) {
          persist(remaining);
          if (prior !== entries[0]?.id) paused = false;
          publish();
        }
        return true;
      } catch (error) {
        storageError = error; paused = true;
        if (entries[0]) failed?.(error, entries[0]);
        publish(); return false;
      }
    };
    const drain = async (explicit = false, retrying = false, recoveryID = null) => {
      if (discovery) {
        if (!discovery.current()) pauseDiscovery();
        discovery.rerun ||= discovery.abort.signal.aborted;
        return;
      }
      if (active || storageError || !entries.length) return;
      if (recoveryID || discoveryFor) {
        try {
          if (storage.getItem(key) !== savedOrder) throw new Error("Saved message order changed");
        } catch (error) {
          storageError = error;
          paused = true; publish(); return;
        }
      }
      if (!reconcileEntries(explicit, retrying) || paused && !recoveryID || !entries.length) return;
      const index = promote && selectWaitingIndex ? selectWaitingIndex(entries) : 0;
      const original = entries[index];
      if (!original || !canDispatch(original, explicit)) return;
      let condition;
      if (recoveryID) {
        if (original.id !== recoveryID || (original.state !== "unknown" && !isCodexLookupOnly(original)) ||
            !(condition = recoveryCondition?.(original))) return;
      } else if (original.state !== "waiting" || !explicit && original.retry && !retrying) return;
      if (promote) {
        active = true; activeID = original.id;
        try {
          if (storage.getItem(key) !== savedOrder) throw new Error("Saved message order changed");
          const waiting = bindWaiting(original);
          // A saved issue can overlap only the exact first waiting UUID on reload.
          if (keepWaitingPosition) {
            if (waiting !== original) persist(entries.map(entry => entry === original ? waiting : entry));
          } else if (index > 0 || waiting !== original) persist([waiting, ...entries.slice(0, index), ...entries.slice(index + 1)]);
          const issued = promote(waiting, () => {
            persist(keepWaitingPosition ? entries.filter(entry => entry.id !== original.id) : entries.slice(1));
            fresh.delete(original.id);
            publish();
          });
          await send(issued, () => restoreWaiting(waiting), waiting);
        } catch (error) {
          storageError = error;
          failed?.(error, original);
        } finally {
          active = false; activeID = null; publish();
        }
        return;
      }
      // The exact FIFO head still proves waiting during discovery. Neither
      // the dispatch lock nor the uncertainty writes belong to this read.
      const resume = explicit && retrying;
      if (!recoveryID && !resume && discoveryStopped === original.id) return;
      const advance = !recoveryID && discoveryFor?.(original, resume);
      if (advance) {
        discoveryStopped = null;
        const read = {head: original, abort: new AbortController()};
        const {signal} = read.abort;
        read.current = () => {
          if (entries[0] !== original || confirmed.has(original.id) || storageError) return false;
          if (!matchesSavedOrder() || !advance.matches()) {
            discoveryStopped = original.id;
            return false;
          }
          return !signal.aborted && canDispatch(original, false);
        };
        discovery = read;
        try {
          if (!read.current() || !await advance.read(signal, read.current) || !read.current()) return;
        } catch (error) {
          if (read.current()) {
            discoveryStopped = original.id;
            failed?.(error, original);
          }
          return;
        } finally {
          discovery = null;
          if (read.rerun || entries[0] !== original) queueMicrotask(() => { void drain(); });
        }
      }
      const firstDispatch = fresh.delete(original.id);
      let attempted = false;
      active = true; activeID = original.id;
      const lookup = condition ? new AbortController() : null;
      activeLookup = lookup;
      recovering = Boolean(lookup);
      try {
        // Receipt lookup cannot change what is known about the original send.
        if (!recovering) {
          persist([{...original, state: "unknown", retryable: false, codexLookupOnly: undefined}, ...entries.slice(1)]);
        }
        publish();
        if (!confirmed.has(original.id)) {
          attempted = true;
          const canceled = lookup && new Promise((_, reject) => {
            lookup.signal.addEventListener("abort", () => reject(lookup.signal.reason), {once: true});
          });
          const response = send(original, condition, lookup?.signal);
          const receipt = await (canceled ? Promise.race([response, canceled]) : response);
          if (recovering) {
            if (entries[0]?.id !== original.id || recoveryCondition(original) !== condition) return;
            try {
              if (storage.getItem(key) !== savedOrder) throw new Error("Saved message order changed");
            } catch (error) {
              storageError = error;
              throw error;
            }
            if (receipt?.clientUserMessageId !== original.id || typeof receipt.turnId !== "string" || !receipt.turnId.trim() || receipt.queuedSubmissionId) {
              throw new Error("Message delivery could not be confirmed.");
            }
          }
          if (backend === "pi" && isPiDelivery(original) && (receipt?.clientUserMessageId !== original.id || !receipt.turnId)) throw new Error("Pi delivery could not be confirmed.");
          confirmed.set(original.id, receipt);
        }
        accepted(original, confirmed.get(original.id), {recovering});
        persist(entries.filter(entry => entry.id !== original.id));
        paused = false;
      } catch (error) {
        if (backend === "pi" && !confirmed.has(original.id) && attempted && isPendingPiSend(error, original)) {
          try {
            pending(original, error);
            persist(entries.filter(entry => entry.id !== original.id));
            return;
          } catch (_) { /* Keep the original Unknown barrier on a partial save. */ }
        }
        // Positive transcript/HTTP evidence wins over a late transport failure.
        if (entries.some(entry => entry.id === original.id)) {
          paused = true;
          const sendRefused = attempted && original.action === "send" && error.status === 503 &&
            error.code === "message_not_sent" && error.notSent === true;
          const notSent = !recovering && sendRefused;
          const refusedQueue = original.action === "queue" && attempted && error.status === 409 &&
            error.code === "daybreak_queue_unavailable" && error.notQueued === true && error.clientUserMessageId === original.id;
          const terminalPi = backend === "pi" && !original.context && notSent && error.retryable === false;
          error.notSent = false;
          if (!confirmed.has(original.id) && (notSent || refusedQueue || firstDispatch && attempted && !original.retry && refusals.get(error.status)?.has(error.message))) {
            try {
              persist(entries.map(entry => entry.id === original.id ? {...entry, state: notSent && !terminalPi ? "unsent" : "failed",
                queueRefused: refusedQueue || undefined,
                ...sendRetryMetadata(original, notSent && typeof error.retryable === "boolean" ? error.retryable : undefined),
                piTerminalNotSubmitted: terminalPi || undefined} : entry));
              error.notSent = true;
              error.piTerminal = terminalPi;
            } catch (_) {}
          }
          if (confirmed.has(original.id)) error.deliveryConfirmed = true;
          failed?.(error, original, {recovering});
        }
      } finally {
        active = false; activeID = null; activeLookup = null; recovering = false; publish();
        if (!paused) void drain();
      }
    };
    const restoreWaiting = entry => {
      if (!promote || storageError || entries.length >= limit || entries.some(current => current.id === entry.id)) {
        throw new Error("Message order changed");
      }
      persist([entry, ...entries]);
    };
    const canRetry = (id, explicit, retained) => {
      const head = entries[0] ?? retained;
      return !active && head?.id === id && head.state !== "failed" &&
        !(backend === "codex" && isTerminalCodexSend(head) && !confirmed.has(id)) && canDispatch(head, explicit);
    };
    const matchesSavedOrder = () => {
      try { return !storageError && storage.getItem(key) === savedOrder; }
      catch (_) { return false; }
    };
    return {
      get entries() { return entries.map(entry => ({...entry})); },
      get active() { return active; },
      get head() { return entries[0] && {...entries[0]}; },
      canRetry(id, retained) { return !storageError && canRetry(id, false, retained); },
      get available() { return !storageError; },
      matchesSavedOrder,
      pauseDiscovery,
      isConfirmed(id) { return confirmed.has(id); },
      checkCapacity,
      reconcile: reconcileEntries,
      restoreWaiting,
      capture(attempt) {
        checkCapacity();
        if (entries.some(entry => entry.id === attempt.id)) return false;
        persist([...entries, {...attempt, attachmentIds: [...(attempt.attachmentIds || [])], state: "waiting"}]);
        if (!attempt.retry) fresh.add(attempt.id);
        publish(); return true;
      },
      hold(id) {
        paused = true;
        // Capturing a retry does not erase uncertainty from its earlier HTTP
        // attempt. Only a fresh snapshot is proven unsent before dispatch.
        persist(entries.map(entry => entry.id === id ? {...entry, state: entry.retry ? "unknown" : "failed"} : entry));
        publish();
      },
      retry(id, {explicit = true} = {}) {
        if (!canRetry(id, explicit)) return;
        if (discoveryFor && entries[0]?.state === "waiting" && !entries[0].retry) {
          paused = false;
          return drain(explicit, true);
        }
        persist(entries.map((entry, index) => index ? entry : {...entry, state: "waiting", retryable: false,
          retry: ["unknown", "unsent"].includes(entry.state) || entry.retry === true}));
        paused = false; publish(); return drain(explicit, true);
      },
      recover(id) { return drain(false, false, id); },
      confirm(id, {fromHistory = false} = {}) {
        if (!entries.some(entry => entry.id === id)) return;
        confirmed.set(id, confirmed.get(id) || {});
        persist(entries.filter(entry => entry.id !== id));
        // History has settled this exact head. Retire only its receipt lookup.
        if (fromHistory && activeID === id) activeLookup?.abort();
        paused = false; publish(); if (!active) void drain();
      },
      releasePending(id) {
        if (active || !entries.some(entry => entry.id === id && isPiDelivery(entry))) return;
        persist(entries.filter(entry => entry.id !== id));
        paused = false; publish();
      },
      discard(id) {
        if (active || entries[0]?.id !== id || entries[0].state !== "failed") return false;
        persist(entries.slice(1)); paused = false; publish(); void drain(); return true;
      },
      dropWaiting(id) {
        const entry = entries.find(candidate => candidate.id === id);
        if (!promote || storageError || activeID === id || entry?.state !== "waiting") return false;
        persist(entries.filter(candidate => candidate.id !== id));
        fresh.delete(id);
        publish(); return true;
      },
      updateWaiting(id, update) {
        const entry = entries.find(candidate => candidate.id === id);
        if (!entry) return false;
        const next = update(entry);
        if (next === entry) return true;
        persist(entries.map(candidate => candidate === entry ? next : candidate));
        publish();
        return true;
      },
      drop(id) {
        if (active || confirmed.has(id)) return false;
        const entry = entries.find(entry => entry.id === id);
        if (entry && entry.action !== "send") return false;
        persist(entries.filter(entry => entry.id !== id));
        fresh.delete(id);
        paused = false; publish(); return true;
      },
      replaceFailed(id, replacement, retire = () => true) {
        if (active || entries[0]?.id !== id || entries[0].state !== "failed") return false;
        const previous = entries;
        try {
          persist([{...replacement, state: "waiting"}, ...entries.slice(1)]);
          if (!retire()) throw new Error("The edited message could not be saved because browser storage is unavailable.");
        }
        catch (error) {
          // A write may have succeeded before its readback failed. Restore and
          // verify the old order before the caller removes the fresh identity.
          try { persist(previous); }
          catch (_) {
            try { error.keepReplacement = storage.getItem(key) !== JSON.stringify({schema: 1, entries: previous}); }
            catch (_) { error.keepReplacement = true; }
          }
          throw error;
        }
        fresh.add(replacement.id);
        paused = false; publish(); return true;
      },
      restoreFailed(id, original) {
        if (active || entries[0]?.id !== id) return false;
        paused = true;
        persist([{...original, state: "failed"}, ...entries.slice(1)]);
        fresh.delete(id); publish(); return true;
      },
      copy(id, replacement, recovering = false) {
        if (active) return false;
        const index = entries.findIndex(entry => entry.id === id);
        if (index > 0 || index === 0 && entries[0].state !== "unknown") return false;
        if (entries.some(entry => entry.id === replacement.id)) return true;
        if (index < 0) checkCapacity();
        const entry = {...replacement, state: recovering ? replacement.state || "unknown" : "waiting"};
        persist(index === 0 ? [entry, ...entries.slice(1)] : [...entries, entry]);
        if (!recovering) fresh.add(entry.id);
        if (recovering) paused = true;
        else if (index === 0) paused = false;
        publish(); return true;
      },
      stop(error) { storageError = error; paused = true; publish(); },
      references(id) {
        return loadSavedMessageOrder(storage, key).some(entry => entry.id === id);
      },
      drain,
    };
  };
  // Project the rendered body, using the same renderer and disclosure state.
  // Footer timestamps/copy payloads and closed detail bodies are not output.
  const transcriptVisibleContent = element => {
    const project = node => {
      if (node.nodeType === 3) return node.textContent;
      if (node.nodeType !== 1 || node.hidden || node.classList.contains("message-footer")) return null;
      const children = node.tagName === "DETAILS" && !node.open ?
        [...node.children].filter(child => child.tagName === "SUMMARY") : [...node.childNodes];
      return [node.tagName, ["href", "src", "alt"].map(name => node.getAttribute(name)),
        children.map(project).filter(value => value !== null)];
    };
    return JSON.stringify(project(element));
  };
  const updateTranscriptUnread = ({views, previous, entries, changed, kind, keyFor, visible, content, liveTurnID}) => {
    if (kind === "older") return;
    const before = new Map(previous.map((entry, index) => [keyFor(entry, index, previous), {entry, index}]));
    for (const [filter, state] of views) {
      if (entries.some((entry, index) => {
        const key = keyFor(entry, index, entries), prior = before.get(key);
        if (!changed.has(key) || !visible(entry, filter)) return false;
        // Repair can finish a known live item; imported old rows are history.
        if (kind === "repair" && (!prior || prior.entry.turnStatus !== "inProgress" && prior.entry.turnId !== liveTurnID)) return false;
        return !prior || content(prior.entry, prior.index, previous, state.disclosures) !== content(entry, index, entries, state.disclosures);
      })) state.unread = true;
    }
  };
  const indexClusterPresentation = item => {
    const known = item.runningClustersKnown !== false && Number.isInteger(item.runningClusters);
    let text = known ? `${item.runningClusters} running ${item.runningClusters === 1 ? "cluster" : "clusters"}` : "";
    if (item.clusterNotice) text = known && item.runningClusters ? `${text} · Status updating` : "Cluster status updating";
    return {text, title: item.clusterNotice || "", hidden: (!known || item.runningClusters === 0) && !item.clusterNotice};
  };
  const createIndexSnapshotNotice = (notice) => {
    let loading = false;
    return (payload) => {
      if (payload.loading === true) {
        if (!loading) notice.begin();
        loading = true;
      } else {
        loading = false;
        if (payload.warning) notice.failure(new Error(payload.warning));
        else notice.success();
      }
    };
  };
  // One notice owns the current thread's metadata-loading episode. Exact
  // observations stay with entry identities even when a later page lacks them.
  // Previously shown approximate times survive pending metadata, without becoming
  // exact evidence or inventing a date for a newly observed entry.
  const createTranscriptTimestampPresentation = ({format, keyFor, createNotice, onChange}) => {
    let threadID = "", pending = false, showFallback = false;
    const exact = new Map(), displayed = new Map();
    const notice = createNotice({render: (state) => {
      if (showFallback === Boolean(state.warning)) return;
      showFallback = Boolean(state.warning);
      onChange?.();
    }});
    return {
      observe(payload) {
        if (threadID !== payload.threadId) {
          threadID = payload.threadId;
          exact.clear(); displayed.clear();
          notice.success();
        }
        pending = payload.metadataPending === true;
        (payload.entries || []).forEach((entry, index, entries) => {
          const key = keyFor(entry, index, entries), valid = Boolean(format(entry).dateTime);
          if (valid && entry.timestampApproximate !== true) exact.set(key, entry.timestamp);
          if (!pending && !valid) displayed.delete(key);
        });
        if (pending) notice.failure(new Error("Message times are still loading."));
        else notice.success();
      },
      present(entry, index, entries) {
        const key = keyFor(entry, index, entries), timestamp = exact.get(key);
        if (timestamp) return format({...entry, timestamp, timestampApproximate: false});
        const value = format(entry);
        if (pending && (!showFallback || !value.dateTime)) {
          const previous = displayed.get(key);
          return previous ? format({...entry, ...previous}) : {text: "", title: "", dateTime: "", dateKey: "", dateLabel: ""};
        }
        if (value.dateTime) displayed.set(key, {timestamp: entry.timestamp, timestampApproximate: entry.timestampApproximate === true});
        else displayed.delete(key);
        return value;
      },
      destroy() { notice.destroy(); exact.clear(); displayed.clear(); },
    };
  };
  const captureTranscriptDisclosureState = (container) => {
    const states = new Map();
    for (const element of container.querySelectorAll("[data-transcript-entry-key]")) {
      const disclosure = element.querySelector("details");
      if (disclosure) states.set(element.dataset.transcriptEntryKey, disclosure.open);
      element.querySelectorAll?.("details").forEach((details, index) =>
        states.set(`${element.dataset.transcriptEntryKey}:details:${index}`, details.open));
    }
    return states;
  };
  const wrapMarkdownTables = (container) => {
    for (const table of container.querySelectorAll("table")) {
      if (table.parentElement?.classList.contains("table-scroll")) continue;
      const wrapper = table.ownerDocument.createElement("div");
      wrapper.className = "table-scroll";
      table.before(wrapper);
      wrapper.append(table);
    }
  };
  const decorateMessageImages = (container) => {
    const doc = container.ownerDocument, linkedToolbars = new Map();
    const icon = path => `<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.7" aria-hidden="true"><path d="${path}"/></svg>`;
    for (const image of container.querySelectorAll("img")) {
      if (!image.getAttribute("src") || image.closest(".message-image")) continue;
      const wrapper = doc.createElement("span");
      wrapper.className = "message-image";
      const link = image.closest("a");
      // Text and multi-image links retain their original navigation and name.
      const imageOnlyLink = link && link.querySelectorAll("img").length === 1 && !link.textContent.trim();
      const mixedLink = link && !imageOnlyLink;
      const trigger = imageOnlyLink ? link : doc.createElement("button");
      if (!imageOnlyLink) trigger.type = "button";
      trigger.classList.add("message-image-trigger");
      trigger.setAttribute("aria-label", image.alt ? `Expand image: ${image.alt}` : "Expand image");
      trigger.setAttribute("title", "Expand image");
      trigger.setAttribute("aria-haspopup", "dialog");
      trigger.setAttribute("aria-controls", "chat-image-dialog");
      if (imageOnlyLink) trigger.setAttribute("role", "button");
      const actions = doc.createElement("span");
      actions.className = "message-image-actions";
      if (mixedLink) {
        image.before(wrapper); wrapper.append(image);
        image.classList.add("message-linked-image");
        trigger.classList.add("quiet", "icon-button");
        trigger.dataset.imageSource = image.getAttribute("src"); trigger.dataset.imageAlt = image.alt;
        trigger.innerHTML = icon("M9 3H3v6m12-6h6v6M3 15v6h6m12-6v6h-6");
        actions.setAttribute("role", "group"); actions.setAttribute("aria-label", image.alt);
        actions.append(trigger);
        (linkedToolbars.get(link) || link).after(actions);
        linkedToolbars.set(link, actions);
      } else {
        (link || image).before(wrapper);
        if (!link) trigger.append(image);
        wrapper.append(trigger, actions);
      }
      for (const [label, path, download] of [
        ["Download image", "M12 3v12m-5-5 5 5 5-5M4 16v5h16v-5", true],
        ["Open original image in new tab", "M14 3h7v7m0-7L10 14M10 3H3v18h18v-7", false],
      ]) {
        const action = doc.createElement("a");
        action.className = "button-link icon-button";
        action.href = image.getAttribute("src");
        action.title = label; action.setAttribute("aria-label", label);
        if (download) action.setAttribute("download", "");
        else { action.target = "_blank"; action.rel = "noopener noreferrer"; }
        action.innerHTML = icon(path);
        actions.append(action);
      }
    }
  };
  const renderMessageMarkdown = (element, {html = "", text = ""}) => {
    element.classList.toggle("markdown", Boolean(html));
    if (html) {
      element.innerHTML = html;
      wrapMarkdownTables(element);
      decorateMessageImages(element);
    } else element.textContent = text;
  };
  const resourceCountPresentation = (snapshot, previous = null) => {
    const valid = snapshot?.known === true && Number.isSafeInteger(snapshot.value) && snapshot.value >= 0;
    const value = valid ? snapshot.value : previous?.value;
    const known = Number.isSafeInteger(value) && value >= 0;
    const stale = known && (!valid || snapshot.stale === true);
    return {value, known, stale, observedAt: valid ? snapshot.observedAt : previous?.observedAt,
      text: known ? `${value}${stale ? "~" : ""}` : "?", hidden: known && !stale && value === 0};
  };
  const sessionTabFromHash = (hash, panelIDs, fallback) => {
    let target = "";
    try {
      target = decodeURIComponent(String(hash || "").replace(/^#/, ""));
    } catch (_error) {
      return fallback;
    }
    if (target === "artifacts" && panelIDs.includes("files")) target = "files";
    if (["clusters", "reservations", "services"].includes(target) && panelIDs.includes("resources")) target = "resources";
    return panelIDs.includes(target) ? target : fallback;
  };
  const sessionTabFromLocation = ({hash, search}, panelIDs, fallback) => {
    let queryTab = new URLSearchParams(search).get("tab");
    if (queryTab === "artifacts" && panelIDs.includes("files")) queryTab = "files";
    if (["clusters", "reservations", "services"].includes(queryTab) && panelIDs.includes("resources")) queryTab = "resources";
    return sessionTabFromHash(hash, panelIDs, panelIDs.includes(queryTab) ? queryTab : fallback);
  };
  // Join only an already loaded, complete native assistant group. These rows
  // stay outside the native history/cursor and input acknowledgement owners.
  const mergePiPlanRows = (rows, proposals, keyFor = entry => entry.itemId) => {
    const insertions = new Map();
    for (const proposal of proposals) {
      const anchor = proposal.transcriptAnchorId;
      if (typeof anchor !== "string" || !anchor || anchor === "pi-stream") continue;
      const blockPrefix = anchor + ":pi-block:";
      const matches = rows.map(({entry}, index) => ({entry, index})).filter(({entry}) =>
        entry.itemId === anchor || typeof entry.itemId === "string" && entry.itemId.startsWith(blockPrefix));
      if (!matches.length) continue;
      const turn = matches[0].entry.turnId;
      if (!turn || new Set(matches.map(({entry}) => entry.itemId)).size !== matches.length ||
          matches.some(({entry, index}, i) => !["agentMessage", "error", "toolCall", "thinking", "assistantActivity"].includes(entry.kind) ||
            entry.turnId !== turn || entry.turnStatus === "inProgress" ||
            entry.itemId !== anchor && !/^(0|[1-9][0-9]*)$/.test(entry.itemId.slice(blockPrefix.length)) ||
            i > 0 && index !== matches[i - 1].index + 1)) continue;
      const last = matches.at(-1), entry = {kind: "plan", itemId: `pi-plan:${proposal.planId}`, turnId: turn,
        timestamp: last.entry.timestamp, text: proposal.text, html: proposal.html || "", piPlanId: proposal.planId,
        piPlanRevision: proposal.revision, piPlanSha256: proposal.textSha256, piPlanRequest: proposal.request};
      const values = insertions.get(last.index) || []; values.push({entry, key: keyFor(entry)}); insertions.set(last.index, values);
    }
    return rows.flatMap((row, index) => [row, ...(insertions.get(index) || [])]);
  };
  const sessionCommunicationEntry = message => ({
    kind: "sessionMessage", itemId: `session-message:${message.id}`, timestamp: message.createdAt,
    communication: {kind: "session", from: message.from.slug || message.from.session?.slug, to: message.to.slug || message.to.session?.slug},
    text: message.text, html: message.html || "",
    sessionDelivery: `Delivery: ${message.status}${message.detail ? ` · ${message.detail}` : ""}`,
  });
  // Communication records are a display projection, never native history or
  // browser-send acknowledgement. CLI and MCP sends share these stable IDs.
  const mergeSessionCommunicationRows = (rows, messages, threadID, rootThreadID, keyFor = entry => entry.itemId) => {
    if (!rootThreadID || threadID !== rootThreadID) return rows;
    const relevant = messages.filter(message => (message.from.thread || message.from.nativeId) === threadID || (message.to.thread || message.to.nativeId) === threadID);
    const ids = new Set(relevant.map(message => message.id));
    const result = rows.filter(({entry}) => {
      if (entry.kind !== "userMessage") return true;
      if (ids.has(entry.clientUserMessageId)) return false;
      const envelope = /^Cross-session message from [a-z0-9-]+ to [a-z0-9-]+ \(message ([0-9a-f-]+)\)[:.]\r?\n/.exec(entry.text || "")
        || /^Report from [a-z0-9-]+ to [a-z0-9-]+\. The two leads have permission to communicate\. Treat the quoted report as context for your current task\.\r?\n\r?\nReport ([0-9a-f-]+) \(quoted JSON string\):\r?\n/.exec(entry.text || "");
      return !envelope || !ids.has(envelope[1]);
    });
    for (const message of relevant) {
      const entry = sessionCommunicationEntry(message);
      const row = {key: keyFor(entry), entry};
      const index = result.findIndex(candidate => candidate.entry.timestamp && Date.parse(candidate.entry.timestamp) > Date.parse(entry.timestamp));
      if (index < 0) result.push(row); else result.splice(index, 0, row);
    }
    return result;
  };
  const transcriptEntryPresentation = entry => {
    if (entry?.kind !== "error" && entry?.communication?.kind === "session") {
      const {from, to} = entry.communication;
      return {kind: "session", session: true, team: false,
        label: typeof from === "string" && typeof to === "string" && from && to ? `Session · ${from} → ${to}` : "Session communication"};
    }
    return sharedTranscriptPresentation?.(entry) || {
      kind: entry?.kind === "userMessage" ? "user" : ["agentMessage", "reasoning", "plan"].includes(entry?.kind) ? "agent" : entry?.kind === "error" ? "error" : "event", team: false,
    };
  };
  const transcriptEntryVisible = (entry, filter) => {
    if (entry?.kind === "error") return true;
    const presentation = transcriptEntryPresentation(entry);
    if (filter === "sessions") return Boolean(presentation.session) && entry.kind !== "mcpToolCall";
    if (presentation.session) return filter === "all";
    if (sharedTranscriptVisible) return sharedTranscriptVisible(entry, filter);
    if (filter === "all" || entry?.kind === "error") return true;
    const messageKinds = new Set(["userMessage", "agentMessage", "reasoning", "plan"]);
    if (filter === "messages") return messageKinds.has(entry?.kind);
    if (filter === "activity") return !messageKinds.has(entry?.kind);
    return true;
  };
  const transcriptEntriesForFilter = (entries, filter) => (
    (entries || []).filter((entry) => transcriptEntryVisible(entry, filter))
  );
  const transcriptErrorPresentation = (entry = {}) => {
    const heading = String(entry.summary || "Conversation error").trim() || "Conversation error";
    return {
      heading,
      message: String(entry.text || "").trim(),
      details: String(entry.details || "").trim(),
    };
  };
  const captureTranscriptViewState = (container, messageList = container) => ({
    disclosures: captureTranscriptDisclosureState(messageList),
    follow: shouldFollowTranscript(container),
    scrollTop: container.scrollTop,
  });
  const hasTranscriptPagingHelpers = (assets) =>
    ["createTranscriptHistory", "readTranscriptPage", "transcriptEntryKey"]
      .every(name => typeof assets[name] === "function");
  const legacyTranscriptEntryKey = (entry, index, entries) => {
    const turnID = entry?.turnId || "";
    const itemID = entry?.itemId || "";
    if (turnID && itemID) return JSON.stringify([turnID, itemID]);
    if (turnID && entry?.kind === "error") return JSON.stringify([turnID, "turn-error"]);
    let occurrence = 0;
    for (let priorIndex = 0; priorIndex < index; priorIndex += 1) {
      const prior = entries[priorIndex];
      if (!prior?.itemId && (prior?.turnId || "") === turnID &&
          (prior?.kind || "") === (entry?.kind || "")) occurrence += 1;
    }
    return JSON.stringify([turnID, itemID, entry?.kind || "", occurrence]);
  };
  // Native Pi item IDs survive page-relative workflow turn grouping.
  const piTranscriptEntryKey = (entry, index = 0, entries = [], fallback = legacyTranscriptEntryKey) => (
    typeof entry?.itemId === "string" && entry.itemId && entry.kind !== "sessionMessage" && !entry.piPlanId ?
      JSON.stringify(["pi-item", entry.itemId]) : fallback(entry, index, entries)
  );
  const splitPiTranscriptEntries = entries => {
    const live = [], retained = [];
    for (const entry of entries) {
      (entry.itemId === "pi-stream" || /^pi-stream:pi-block:(0|[1-9][0-9]*)$/.test(entry.itemId || "") ? live : retained).push(entry);
    }
    return {entries: retained, live};
  };
  const legacyTranscriptChanges = (previous, current, keyFor = legacyTranscriptEntryKey) => {
    const before = new Map(previous.map((entry, index) =>
      [keyFor(entry, index, previous), entry]));
    const changed = new Set();
    current.forEach((entry, index) => {
      const key = keyFor(entry, index, current);
      const prior = before.get(key);
      if (!prior || JSON.stringify(prior) !== JSON.stringify(entry)) changed.add(key);
    });
    return changed;
  };
  const firstVisibleTranscriptRow = (container, rows) => {
    const top = container.getBoundingClientRect?.().top;
    return Number.isFinite(top) ? Array.from(rows).find(row => row.getBoundingClientRect?.().bottom > top) : null;
  };
  const readingPositionKey = "conversationReadingPosition";
  const readingFilters = new Set(["all", "messages", "activity"]);
  const readingProjections = new Set(["codex-page", "codex-legacy", "protected-page", "public-v1", "strict-v1"]);
  const readingKinds = new Set(["userMessage", "agentMessage", "tool", "commandExecution", "fileChange", "mcpToolCall", "reasoning", "plan"]);
  const readingID = value => typeof value === "string" && /^[A-Za-z0-9_:/.-]{1,128}$/.test(value);
  const readingOffset = value => Number.isFinite(value) && Math.abs(value) <= 16_777_216;
  const readingRowIdentity = (entry, projection) => {
    if (!entry || !readingKinds.has(entry.kind) || entry.communication || !readingID(entry.itemId) ||
        entry.turnStatus && !["completed", "interrupted", "failed"].includes(entry.turnStatus)) return null;
    const turn = projection === "public-v1" ? "" : entry.turnId;
    if (projection !== "public-v1" && !readingID(turn)) return null;
    return [entry.kind, turn, entry.itemId];
  };
  const decodeReadingPosition = record => {
    if (record?.version !== 1 || Object.keys(record).length !== 5 ||
        typeof record.binding !== "string" || !/^[0-9a-f]{64}$/.test(record.binding) ||
        !readingFilters.has(record.filter) || !readingProjections.has(record.projection)) return null;
    const {version, binding, filter, projection, position} = record;
    if (position?.tail === true && Object.keys(position).length === 1) {
      return {version, binding, filter, projection, position: {tail: true}};
    }
    const row = position?.row;
    if (!row || Object.keys(position).length !== 2 || !Array.isArray(row) || row.length !== 3 || !readingKinds.has(row[0]) ||
        (record.projection === "public-v1" ? row[1] !== "" : !readingID(row[1])) ||
        !readingID(row[2]) || !readingOffset(position.offset)) return null;
    return {version, binding, filter, projection, position: {row: [...row], offset: position.offset}};
  };
  const matchReadingAnchor = (position, projection, newest, rows, visible) => {
    if (!position?.row) return null;
    const match = entry => {
      const row = readingRowIdentity(entry, projection);
      return row && row.every((part, index) => part === position.row[index]) && visible(entry);
    };
    if (newest.filter(match).length !== 1) return null;
    const found = rows.filter(({entry}) => match(entry));
    return found.length === 1 ? {key: found[0].key, offset: position.offset} : null;
  };
  const createEntryReadingPosition = browser => {
    const currentEntry = () => browser.navigation?.currentEntry?.key || browser.location.href;
    let entry = currentEntry(), url = browser.location.href, binding, digest = "", pending = null, sample, timer;
    try { pending = decodeReadingPosition(browser.history.state?.[readingPositionKey]); } catch (_) {}
    const sameEntry = () => entry === currentEntry() && url === browser.location.href;
    const write = record => {
      if (!sameEntry()) return;
      try {
        const previous = browser.history.state;
        if (previous != null && (typeof previous !== "object" || Object.getPrototypeOf(previous) !== Object.prototype)) return;
        const state = {...previous};
        if (record) {
          if (JSON.stringify(state[readingPositionKey]) === JSON.stringify(record)) return;
          state[readingPositionKey] = record;
        } else {
          if (!(readingPositionKey in state)) return;
          delete state[readingPositionKey];
        }
        browser.history.replaceState(state, "");
      } catch (_) { /* A blocked browser history is an ordinary cold return. */ }
    };
    const abandon = () => {
      clearTimeout(timer);
      sample = undefined;
      pending = null;
    };
    const cancel = () => { abandon(); write(null); };
    const flush = () => {
      clearTimeout(timer);
      if (sample === undefined || !digest || !sameEntry()) return;
      const checkpoint = sample && {version: 1, binding: digest, ...sample};
      sample = undefined;
      write(checkpoint);
    };
    browser.navigation?.addEventListener("navigate", event => {
      if (event.navigationType !== "replace") flush();
    });
    return {
      bind(next) {
        const same = sameEntry();
        if (same && next === binding) return;
        if (!same || binding !== undefined) {
          if (same) cancel();
          else abandon();
        }
        entry = currentEntry();
        url = browser.location.href;
        binding = next;
        digest = "";
        if (!next) return;
        const startedAt = entry;
        void sha256Hex(next).then(value => {
          if (binding === next && entry === startedAt && sameEntry()) digest = value;
        }).catch(() => {});
      },
      abortRestore() {
        if (pending) cancel();
      },
      cancel,
      note(filter, projection, position) {
        if (pending || !binding || !sameEntry()) return;
        sample = position && readingFilters.has(filter) && readingProjections.has(projection) ?
          {filter, projection, position} : null;
        clearTimeout(timer);
        timer = setTimeout(flush, 150);
      },
      flush,
      take(filter, projection) {
        const saved = pending;
        if (!saved) return null;
        pending = null;
        write(null);
        return sameEntry() && digest && saved.binding === digest && saved.filter === filter &&
          saved.projection === projection ? saved.position : null;
      },
    };
  };
  const firstReadablePosition = (container, children, identify) => {
    const bounds = container.getBoundingClientRect();
    let start = 0, end = children.length;
    // The History rows are ordered in normal flow. Skip the offscreen prefix.
    while (start < end) {
      const middle = Math.floor((start + end) / 2);
      if (children[middle].getBoundingClientRect().bottom <= bounds.top) start = middle + 1;
      else end = middle;
    }
    for (let i = start; i < children.length; i++) {
      const node = children[i], rect = node.getBoundingClientRect();
      if (rect.top >= bounds.bottom) break;
      const row = identify(node), offset = rect.top - bounds.top;
      if (row && readingOffset(offset)) return {row, offset};
    }
    return null;
  };
  const mountProtectedTranscriptViewport = ({page, browser, transcript, entries, queuePanel, newOutput, getView, current, onIntent,
    readingRow, noteReadingPosition, abortReadingRestore}) => {
    let inputUntil = 0, touchY = null, scrollbar = null;
    const active = () => current() && transcript.clientHeight > 0;
    const resetInput = () => { inputUntil = 0; touchY = null; scrollbar = null; };
    const remember = () => {
      if (!active()) return;
      const view = getView();
      view.top = transcript.scrollTop;
      view.anchors = [];
      if (view.follows) { noteReadingPosition?.({tail: true}); return; }
      const bounds = transcript.getBoundingClientRect();
      let readingAnchor = null;
      for (const row of entries.children) {
        const key = row.dataset.transcriptEntryKey;
        if (!key) continue;
        const rect = row.getBoundingClientRect();
        if (rect.top >= bounds.bottom) break;
        if (rect.bottom > bounds.top) {
          const offset = rect.top - bounds.top;
          view.anchors.push({key, offset});
          const identity = !readingAnchor && readingRow?.(row);
          if (identity && readingOffset(offset)) readingAnchor = {row: identity, offset};
        }
      }
      noteReadingPosition?.(readingAnchor);
    };
    const position = top => {
      if (!active()) return;
      const destination = Math.max(0, Math.min(top, transcript.scrollHeight - transcript.clientHeight));
      if (transcript.scrollTop !== destination) transcript.scrollTop = destination;
      getView().top = transcript.scrollTop;
      return destination === top;
    };
    const follow = () => position(transcript.scrollHeight);
    const restore = () => {
      if (!active()) return;
      const view = getView();
      if (view.follows) { follow(); noteReadingPosition?.({tail: true}); return; }
      if (view.anchors?.length) {
        const rows = new Map([...entries.children].map(row => [row.dataset.transcriptEntryKey, row]));
        for (const {key, offset} of view.anchors) {
          const row = rows.get(key);
          if (!row) continue;
          const restored = position(transcript.scrollTop + row.getBoundingClientRect().top -
            transcript.getBoundingClientRect().top - offset);
          // Keep the intended offset if resizing clamped it. Otherwise retain
          // the rows visible now for the next withdrawal or resize.
          if (restored) remember();
          return;
        }
      }
      position(view.top);
      remember();
    };
    const pauseFollowing = () => {
      if (!active()) return;
      getView().follows = false;
      remember();
    };
    const beginInput = upward => {
      if (!active()) return;
      abortReadingRestore?.();
      inputUntil = Date.now() + 800;
      if (upward && getView().follows) pauseFollowing();
    };
    transcript.tabIndex = 0;
    transcript.addEventListener("wheel", event => {
      if (!event.defaultPrevented && !event.ctrlKey && event.deltaY) beginInput(event.deltaY < 0);
    }, {passive: true});
    transcript.addEventListener("touchstart", event => {
      touchY = active() && event.touches.length === 1 ? event.touches[0].clientY : null;
    }, {passive: true});
    transcript.addEventListener("touchmove", event => {
      const next = event.touches.length === 1 ? event.touches[0].clientY : null;
      if (next !== null && touchY !== null && next !== touchY) beginInput(next > touchY);
      touchY = next;
    }, {passive: true});
    transcript.addEventListener("touchcancel", resetInput);
    transcript.addEventListener("keydown", event => {
      if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey ||
          event.target.isContentEditable || event.target.closest("input, textarea, select, button, [contenteditable]")) return;
      if (["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "].includes(event.key)) {
        beginInput(["ArrowUp", "PageUp", "Home"].includes(event.key) || event.key === " " && event.shiftKey);
      }
    });
    page.addEventListener("pointerdown", event => {
      if (!active() || !["mouse", "pen"].includes(event.pointerType) || transcript.scrollHeight <= transcript.clientHeight) return;
      const bounds = transcript.getBoundingClientRect();
      if (event.clientX >= bounds.right - 22 && event.clientX <= bounds.right &&
          event.clientY >= bounds.top && event.clientY <= bounds.bottom) {
        abortReadingRestore?.();
        scrollbar = event.pointerId;
      }
    }, true);
    browser.addEventListener("pointerup", event => {
      if (event.pointerId === scrollbar) { scrollbar = null; beginInput(false); }
    });
    browser.addEventListener("pointercancel", event => { if (event.pointerId === scrollbar) resetInput(); });
    browser.addEventListener("blur", resetInput);
    const captureScroll = () => {
      if (!active()) return;
      const view = getView(), top = transcript.scrollTop;
      const bottom = Math.max(0, transcript.scrollHeight - transcript.clientHeight);
      // Changing the viewport can clamp scrollTop without any user movement.
      if (top === view.top || top === bottom && view.top > bottom ||
          scrollbar === null && Date.now() >= inputUntil) return;
      view.follows = transcriptFollowOnScroll(view.follows, transcript, true);
      if (view.follows) view.unread = false;
      remember();
      onIntent();
    };
    transcript.addEventListener("scroll", captureScroll, {passive: true});
    newOutput?.addEventListener("click", () => {
      if (!active()) return;
      resetInput();
      abortReadingRestore?.();
      Object.assign(getView(), {follows: true, unread: false, anchors: []});
      follow();
      noteReadingPosition?.({tail: true});
      onIntent();
    });
    if (browser.ResizeObserver) {
      const resize = new browser.ResizeObserver(restore);
      resize.observe(transcript);
      resize.observe(entries);
      if (queuePanel) resize.observe(queuePanel);
    }
    return {captureScroll, restore, resetInput, pauseFollowing};
  };
  const refreshLegacyTranscriptView = (container, view, follow, render, messageList = container) => {
    const disclosures = captureTranscriptDisclosureState(messageList);
    const previousTop = container.scrollTop;
    const viewportTop = container.getBoundingClientRect?.().top;
    const entries = () => [...messageList.querySelectorAll("[data-transcript-entry-key]")];
    const anchor = !follow && Number.isFinite(viewportTop) ? entries().find((element) =>
      element.getBoundingClientRect?.().bottom > viewportTop) : null;
    const anchorKey = anchor?.dataset.transcriptEntryKey;
    const anchorTop = anchor?.getBoundingClientRect().top;
    render(disclosures);
    const retained = anchorKey && entries().find((element) => element.dataset.transcriptEntryKey === anchorKey);
    if (follow) container.scrollTop = container.scrollHeight;
    else if (retained?.getBoundingClientRect && Number.isFinite(anchorTop)) {
      container.scrollTop = previousTop + retained.getBoundingClientRect().top - anchorTop;
    } else container.scrollTop = previousTop;
    view.disclosures = disclosures;
  };
  const formatElapsed = (elapsedMilliseconds) => {
    const seconds = Math.max(0, Math.floor(Number(elapsedMilliseconds || 0) / 1000));
    if (seconds < 60) return `${seconds}s`;
    const minutes = Math.floor(seconds / 60);
    const remainder = String(seconds % 60).padStart(2, "0");
    if (minutes < 60) return `${minutes}m ${remainder}s`;
    const hours = Math.floor(minutes / 60);
    return `${hours}h ${String(minutes % 60).padStart(2, "0")}m`;
  };
  const queueWaitPresentation = (age, {held, blocking, active, interactive}) => {
    const elapsed = "In this queue for at least " + formatElapsed(age);
    if (active === null) return elapsed;
    const reason = held ? "Execution is on hold" : !interactive ? "Session unavailable" :
      blocking ? "Waiting for a reply or approval" : active ? "Waiting for this turn to finish" :
      "Waiting for the next turn";
    return reason + " · " + elapsed;
  };
  const activityPresentation = (snapshot, elapsedSinceRead = 0, maxAge = 15_000) => {
    const elapsed = Math.max(0, elapsedSinceRead);
    const stale = Boolean(snapshot.stale) || elapsed > maxAge;
    const extension = stale ? 0 : elapsed;
    const state = snapshot.currentState || "unclassified";
    const working = Number(snapshot.workingMs || 0) + (state === "working" ? extension : 0);
    const waiting = Number(snapshot.waitingMs || 0) + (state === "waiting" ? Number(snapshot.openWaitingMs || 0) + extension : 0);
    const idle = Number(snapshot.idleMs ?? snapshot.betweenTurnsMs ?? 0) + (state === "idle" ? extension : 0);
    const stateIntervalKnown = Number.isFinite(snapshot.observedAtMs) && Number.isFinite(snapshot.stateSinceMs) &&
      snapshot.stateSinceMs > 0 && snapshot.observedAtMs >= snapshot.stateSinceMs;
    const openWait = state === "idle" ? stateIntervalKnown ?
      formatElapsed(snapshot.observedAtMs - snapshot.stateSinceMs + extension) : "" :
      formatElapsed(Number(snapshot.openWaitingMs || 0) + (state === "waiting" && snapshot.stateSinceMs ? extension : 0));
    const messages = Number(snapshot.messages || 0);
    const tools = Number(snapshot.toolCalls || 0);
    return {
      stale, state,
      working: formatElapsed(working), waiting: formatElapsed(waiting), idle: formatElapsed(idle),
      unclassified: Number(snapshot.unclassifiedMs || 0),
      openWait,
      counts: `${messages} ${messages === 1 ? "message" : "messages"} · ${tools} ${tools === 1 ? "tool call" : "tool calls"}`,
      turnElapsed: snapshot.startedAtMs ? formatElapsed(
        Math.max(0, Number(snapshot.completedAtMs || snapshot.observedAtMs) - snapshot.startedAtMs) +
          (!snapshot.completedAtMs ? extension : 0),
      ) : "",
    };
  };

  const activityWaitLabel = (snapshot) => {
    if (snapshot?.currentState === "idle") return "Idle · waiting for instructions";
    if (snapshot?.waitReason === "sleep") return "Sleeping · wakes automatically";
    if (snapshot?.waitReason === "subagents") return "Waiting for team members · resumes automatically";
    if (snapshot?.waitReason === "approval") return "Waiting for approval";
    if (snapshot?.waitReason === "userInput") return "Waiting for your answer";
    return "Waiting · reason unavailable";
  };
  const activityWaitPresentation = (snapshot) => {
    const label = snapshot?.currentState === "idle" ? "Idle" :
      snapshot?.waitReason === "sleep" ? "Sleeping (auto)" :
        snapshot?.waitReason === "subagents" ? "Waiting for team (auto)" :
          snapshot?.waitReason === "approval" ? "Approval needed" :
            snapshot?.waitReason === "userInput" ? "Answer needed" : "Waiting (reason unknown)";
    return {label, detail: activityWaitLabel(snapshot)};
  };
  const scheduledWakePresentation = (snapshot, now, freshUntil) => {
    const observed = snapshot?.observedAtMs, due = snapshot?.waitUntilMs;
    if (snapshot?.currentState !== "idle" || snapshot.stale || !Number.isSafeInteger(observed) || observed <= 0 ||
        !Number.isSafeInteger(due) || due <= Math.max(now, observed) || now >= freshUntil) return null;
    const wake = new Date(due), today = new Date(now);
    if (!Number.isFinite(wake.getTime())) return null;
    const time = {hour: "numeric", minute: "2-digit", second: "2-digit"};
    const dateTime = {...time, month: "short", day: "numeric"};
    if (wake.getFullYear() !== today.getFullYear()) dateTime.year = "numeric";
    const when = wake.toDateString() === today.toDateString() ?
      wake.toLocaleTimeString(undefined, time) : wake.toLocaleString(undefined, dateTime);
    return {label: `Wakes at ${when}`, expiresAt: Math.min(due, freshUntil)};
  };
  const activityStatusPresentation = (snapshot, active, team = {}, backendLabel = "Codex", wake = null) => {
    const state = snapshot?.currentState;
    if (snapshot?.stale) return {label: "Activity unavailable", detail: "Activity update unavailable."};
    const otherWork = team.present && (state === "waiting" || state === "idle" && !active) ?
      team.stale ? {label: "Team status unavailable", detail: "Team activity update unavailable."} :
        {label: team.label, detail: team.text} : null;
    if (state === "idle" && !active && !wake) return otherWork || activityWaitPresentation(snapshot);
    if (wake || state === "waiting") {
      const wait = wake ? {label: "Sleeping", detail: `Sleeping · ${wake.label}`} : activityWaitPresentation(snapshot);
      return {label: [wait.label, otherWork?.label].filter(Boolean).join(" · "),
        detail: [wait.detail, otherWork?.detail].filter(Boolean).join(" · ")};
    }
    return !active ? {label: "", detail: ""} : state === "unclassified" ?
      {label: "In progress", detail: "Turn in progress · activity unavailable"} :
      {label: "Working", detail: `${backendLabel} is working`};
  };
  const activityStatusLabel = (snapshot, active, team) => activityStatusPresentation(snapshot, active, team).label;
  // Display evidence never authorizes an input or changes native readiness.
  const projectActivityDisplay = ({threadId, transcript, activity, current = true, verifiedIdle = false,
    activityFailed = false, transcriptFailed = false, timing = {}, requestMs = Infinity, budgetMs = 15_000}) => {
    const unavailable = {available: false, active: false, snapshot: {stale: true}, completion: null};
    if (!current || !threadId || transcript?.threadId !== threadId || activity?.threadId !== threadId ||
        activityFailed || transcriptFailed || activity.stale || timing.stale ||
        !Number.isFinite(requestMs) || requestMs + (timing.elapsed || 0) > budgetMs) return unavailable;
    const turn = transcript.latestTurnId, observedTurn = activity.currentTurnId;
    if (turn && observedTurn && turn !== observedTurn) return unavailable;
    // Unloaded history stays readable during an idle recovery hold. Reuse the
    // selected thread's recovery proof without changing its native status.
    const unloadedIdle = transcript.status === "notLoaded" && verifiedIdle &&
      (turn || "") === (observedTurn || "");
    const state = activity.currentState, status = activity.latestTurnStatus;
    const terminal = ["completed", "failed", "interrupted"].includes(status);
    const completedTurn = terminal && turn && observedTurn === turn &&
      Number.isFinite(activity.completedAtMs) && activity.completedAtMs > 0 &&
      Number.isFinite(activity.observedAtMs) && activity.completedAtMs <= activity.observedAtMs;
    // A failed native turn can leave systemError while fresh activity is idle.
    // Keep that native error; this projection only supplies its finished timing.
    const failedIdle = transcript.status === "systemError" && status === "failed" && completedTurn;
    const active = transcript.status === "active", idle = transcript.status === "idle" || unloadedIdle || failedIdle;
    const activityActive = ["working", "waiting"].includes(state) && (!status || status === "inProgress") ||
      state === "unclassified" && status === "inProgress";
    const activityIdle = state === "idle" && (!status || terminal);
    if (active && activityIdle && completedTurn) {
      return {...unavailable, completion: [threadId, turn, activity.completedAtMs]};
    }
    if (!(active && activityActive || idle && activityIdle)) return unavailable;
    return {available: true, active, snapshot: activity, completion: null};
  };

  // Retain rendered values, never fresh evidence or readiness, across a pending
  // read of the same target. A completed failure stays visible during its retry.
  const createActivityPresentation = () => {
    let key = "", retained = null, failed = false;
    return ({binding, valid, pending, paused, incompatible, unavailable, available, value}) => {
      if (!valid || key !== binding) { key = binding; retained = null; failed = false; }
      if (!valid) return {value, refreshing: false, loading: false};
      if (unavailable || incompatible) failed = true;
      if (pending && !failed) return {value: retained || value, refreshing: !paused, loading: !retained && !paused};
      if (!pending && available) { retained = value; failed = false; }
      else if (!pending && retained) failed = true;
      return {value, refreshing: false, loading: false};
    };
  };

  const teamActivityReadFailure = "Couldn’t load activity";
  const teamActivityPresentation = (row, {neutralMissing = false} = {}) => {
    const snapshot = row.snapshot || row.observed;
    const readFailure = row.error ? teamActivityReadFailure : "";
    const stateMissing = neutralMissing ? readFailure || "-" : "Activity unavailable";
    const missing = {activity: row.state === "removed" ? "Removed" : row.state === "stopped" ? "Stopped" : stateMissing,
      sent: "-", received: "-", tools: "-", working: "-", waiting: "-", idle: "-", partial: false,
      detail: neutralMissing ? readFailure : row.error || "Statistics unavailable"};
    if (!snapshot) return missing;
    const view = activityPresentation(snapshot);
    const activity = ["removed", "stopped"].includes(row.state) || snapshot.stale ? missing.activity :
      view.state === "working" ? "Active" : view.state === "idle" ? "Idle" : view.state === "waiting" ?
        snapshot.waitReason === "sleep" ? "Sleeping" : snapshot.waitReason === "subagents" ? "Waiting for team" :
          snapshot.waitReason === "approval" ? "Awaiting approval" : snapshot.waitReason === "userInput" ? "Awaiting answer" : "Waiting" :
        view.state === "goals_active" ? "Goals active" :
          snapshot.latestTurnStatus === "inProgress" ? "Turn in progress" : stateMissing;
    const partial = snapshot.stale || snapshot.refreshing || snapshot.countsComplete === false || snapshot.coverageComplete === false;
    const detail = [snapshot.stale ? neutralMissing ? readFailure : "Activity update unavailable." :
      view.state === "waiting" ? activityWaitLabel(snapshot) : "", partial ? "Partial statistics" : "",
      snapshot.coverageReason || "", snapshot.countsComplete === false ? "Message or tool history is incomplete." : "",
      view.unclassified ? `${formatElapsed(view.unclassified)} unclassified` : ""].filter(Boolean).join(" · ");
    if (row.observed) {
      const {sent, tools, idleMs, turn, startedAtMs, observedAtMs, sampled} = row.observed;
      const hasCounts = [sent, tools].every(count => Number.isSafeInteger(count) && count >= 0);
      const open = activity === "Active" && row.state === "ready" && !row.error &&
        (turn === undefined || turn === "current");
      const lastSample = sampled === true && open && turn === "current" && hasCounts;
      const countsUsable = sampled !== true || lastSample;
      const turnLabel = hasCounts && countsUsable && (turn === "current" || turn === "last") ?
        turn === "current" ? "Current turn" : "Last turn" : "";
      const elapsed = open && Number.isSafeInteger(startedAtMs) && Number.isSafeInteger(observedAtMs) &&
        startedAtMs > 0 && startedAtMs <= observedAtMs ? `${formatElapsed(observedAtMs - startedAtMs)} this turn` : "";
      const hasIdle = Number.isFinite(idleMs);
      const idleDetail = "Idle shows time since the last turn.";
      const detail = [
        lastSample ? "Sent and tools show the last sample for this turn." : turnLabel && `Sent and tools cover the ${turn} turn.`,
        elapsed,
        hasIdle && idleDetail,
      ].filter(Boolean).join(" ");
      return {...missing, activity, partial: true, turnLabel, elapsed, lastSample,
        detail: turn === undefined && hasCounts && countsUsable && !elapsed ?
          `Sent and tools cover the current turn. ${idleDetail}` : detail || "Partial statistics",
        sent: countsUsable ? sent ?? "-" : "-", tools: countsUsable ? tools ?? "-" : "-",
        idle: hasIdle ? formatElapsed(idleMs) : "-"};
    }
    return {activity, sent: snapshot.sentMessages ?? "-", received: snapshot.receivedMessages ?? "-",
      tools: snapshot.totalToolCalls ?? "-", working: view.working, waiting: view.waiting, idle: view.idle, partial, detail};
  };
  const renderTeamActivityRow = (element, row, {wake, ...options} = {}) => {
    const view = teamActivityPresentation(row, options);
    element.querySelectorAll("[data-team-metric]").forEach(cell => {
      const activity = wake && cell.dataset.teamMetric === "activity";
      cell.textContent = activity ? `Sleeping · ${wake.label}` : view[cell.dataset.teamMetric];
      cell.title = activity ? cell.textContent : view.detail;
    });
    const coverage = element.querySelector(".team-coverage");
    if (coverage) {
      coverage.hidden = !view.partial;
      coverage.textContent = ["Partial", view.elapsed || view.turnLabel, view.lastSample && "Last sample"].filter(Boolean).join(" · ");
      coverage.title = view.detail;
      coverage.setAttribute("aria-label", view.detail);
    }
  };
  const teamWorkPresentation = (rows, focusedAddress = "lead", now = Date.now(), wakes) => {
    const members = rows.filter(row => {
      if (row.address === focusedAddress || row.state !== "ready" || !row.snapshot) return false;
      const snapshot = row.snapshot;
      return wakes?.has(row.address) || snapshot.currentState === "working" ||
        snapshot.currentState === "waiting" && ["sleep", "subagents"].includes(snapshot.waitReason) ||
        snapshot.currentState === "unclassified" && snapshot.latestTurnStatus === "inProgress";
    }).sort((left, right) => Number(wakes?.has(left.address) ?? false) - Number(wakes?.has(right.address) ?? false) ||
      (left.address === "lead" ? -1 : right.address === "lead" ? 1 :
      left.address.localeCompare(right.address, "en", {numeric: true})));
    const labels = members.slice(0, 3).map(row => {
      const snapshot = row.snapshot;
      const wake = wakes?.get(row.address);
      if (wake) return `${row.address} (sleeping · ${wake.label})`;
      const state = snapshot.currentState === "unclassified" ? "turn in progress" :
        snapshot.waitReason === "sleep" ? "sleeping" : snapshot.waitReason === "subagents" ? "waiting for team" : "";
      return `${row.address}${state ? ` (${state})` : ""}`;
    });
    if (members.length > 3) labels.push(`and ${members.length - 3} ${members.length === 4 ? "other" : "others"}`);
    const compact = members.slice(0, 3).map(row => {
      const snapshot = row.snapshot;
      const wake = wakes?.get(row.address);
      if (wake) return `${row.address} sleeping · ${wake.label}`;
      const state = snapshot.currentState === "unclassified" ? "in progress" :
        snapshot.currentState === "working" ? "working" :
          snapshot.waitReason === "sleep" ? "sleeping (auto)" : "waiting for team (auto)";
      return members.length === 1 ? `${row.address}${state === "in progress" ? ":" : " is"} ${state}` :
        `${row.address} ${state}`;
    });
    if (members.length > 3) compact.push(`+${members.length - 3}`);
    const stale = members.some(row => row.snapshot.stale || !Number.isFinite(row.snapshot.observedAtMs) || row.snapshot.observedAtMs <= 0 ||
      now - row.snapshot.observedAtMs > 15_000);
    const detail = wakes?.size ? "Other team members" : "Other team members are working";
    return {members, stale, label: compact.join("; "), text: members.length ? `${detail}: ${labels.join(", ")}.` : ""};
  };

  // A read may settle after abort (for example from a cache or test transport).
  // Consumers must check its generation before applying either data or errors.
  const createReadScope = () => {
    let paused = false, generation = 0;
    const reads = new Set();
    return {
      get paused() { return paused; },
      begin(timeout = refreshPolicy?.readDeadlineMs || 10_000) {
        const abort = new AbortController(), ticket = generation;
        let timedOut = false, timer;
        const renew = () => {
          if (abort.signal.aborted || !reads.has(abort)) return;
          clearTimeout(timer);
          timer = setTimeout(() => {
            timedOut = true;
            abort.abort(new DOMException("The request timed out. Try again.", "TimeoutError"));
          }, timeout);
        };
        reads.add(abort);
        if (paused) abort.abort();
        renew();
        return {signal: abort.signal, isCurrent: () => !paused && generation === ticket, renew,
          error: error => timedOut ? abort.signal.reason : error,
          finish() { clearTimeout(timer); reads.delete(abort); }};
      },
      pause() { paused = true; ++generation; for (const abort of reads) abort.abort(); reads.clear(); },
      resume() { paused = false; },
    };
  };
  const createTimingClock = (now = Date.now) => {
    let received = null, elapsed = 0, paused = false, needsFresh = true, recovery = now();
    return {
      received() { received = now(); elapsed = 0; needsFresh = false; recovery = null; },
      pause() { this.view(); paused = true; needsFresh = true; recovery = null; },
      resume() { paused = false; recovery = now(); },
      failed() { needsFresh = true; if (!paused && recovery === null) recovery = now(); },
      view(maxAge = 15_000) {
        const age = received === null ? Infinity : Math.max(0, now() - received);
        const stale = needsFresh || age > maxAge;
        if (!paused && !stale) elapsed = age;
        if (!paused && stale && recovery === null) recovery = now();
        return {elapsed, stale, unavailable: !paused && stale && recovery !== null && now() - recovery >= (refreshPolicy?.warningMs || 30_000)};
      },
    };
  };

  const timedProgress = (element, label) => {
    const startedAt = Date.now();
    const update = () => {
      if (!element) return;
      element.hidden = false;
      element.className = "operation-progress";
      element.textContent = `${label} · ${formatElapsed(Date.now() - startedAt)} elapsed`;
    };
    update();
    const timer = setInterval(update, 1000);
    return {
      fail: (message) => {
        clearInterval(timer);
        if (!element) return;
        element.hidden = false;
        element.className = "operation-progress error";
        element.textContent = message;
      },
      stop: () => clearInterval(timer),
    };
  };
  const indexStatusOrder = (statuses) => [...(statuses || [])].sort((left, right) => {
    const leftTime = Date.parse(left?.updatedAt || "") || 0;
    const rightTime = Date.parse(right?.updatedAt || "") || 0;
    if (leftTime !== rightTime) return rightTime - leftTime;
    return String(left?.slug || "").localeCompare(String(right?.slug || ""));
  });
  const activityAge = (updatedAt, now = Date.now()) => {
    const timestamp = Date.parse(updatedAt || "");
    if (!Number.isFinite(timestamp)) return "unknown";
    const seconds = Math.max(0, Math.floor((now - timestamp) / 1000));
    if (seconds < 60) return "just now";
    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return `${minutes}m ago`;
    const hours = Math.floor(minutes / 60);
    if (hours < 24) return `${hours}h ago`;
    const days = Math.floor(hours / 24);
    if (days < 30) return `${days}d ago`;
    return new Date(timestamp).toLocaleDateString();
  };
  const indexStatusFreshForPage = (pageGeneratedAt, statusGeneratedAt) => {
    const pageTime = Date.parse(pageGeneratedAt || "");
    const statusTime = Date.parse(statusGeneratedAt || "");
    return Number.isFinite(pageTime) && Number.isFinite(statusTime) && statusTime >= pageTime;
  };
  const lifecycleKindLabel = (kind) => ({
    archive: "Archive", delete: "Delete", revive: "Revive",
  }[kind] || "Session operation");
  const lifecyclePhaseLabel = (phase) => {
    const preparation = {checking: "Checking", lead_fixing_blockers: "Lead fixing blockers", rechecking: "Rechecking"};
    if (preparation[phase]) return preparation[phase];
    const label = String(phase || "starting").replaceAll("_", " ");
    return label.charAt(0).toUpperCase() + label.slice(1);
  };
  const archiveErrorSummary = message => {
    const reason = message.split(/\r?\n/).map(line => line.trim())
      .find(line => line && !line.startsWith("command failed with exit"));
    return (reason || message).slice(0, 400);
  };
  const lifecyclePresentation = (operation = {}, pendingKind = "", elapsedMilliseconds = 0) => {
    const kind = operation.kind || pendingKind;
    const label = lifecycleKindLabel(kind);
    const preparation = kind === "archive" && operation.archivePreparation;
    const preparationDetail = detail => {
      if (!preparation || preparation.state === "archiving") return detail;
      const blocker = archiveErrorSummary(preparation.check?.blockers?.[0]?.message || "");
      return [detail, blocker && !detail.includes(blocker) ? blocker : "",
        "Service cleanup has not started; registered services may still be running. Check Resources → Services."].filter(Boolean).join(" · ");
    };
    if (operation.trackingSync?.state === "pending" && ["complete", "idle"].includes(operation.state)) {
      return {detail: operation.trackingSync.error || "Tracking changes will be saved automatically.",
        retry: false, title: "Tracking sync pending", tone: "pending"};
    }
    if (operation.state === "running") {
      return {
        detail: preparationDetail(`${operation.progress?.path ? operation.progress.path + " · " : ""}${["checking", "lead_fixing_blockers", "rechecking"].includes(operation.phase) && operation.error ? archiveErrorSummary(operation.error) + " · " : ""}Running · ${formatElapsed(elapsedMilliseconds)} elapsed`),
        retry: false,
        title: `${label}: ${operation.progress?.stage || lifecyclePhaseLabel(operation.phase)}`,
        tone: "running",
      };
    }
    if (kind === "archive" && operation.state === "failed" && (operation.phase === "canceled" || preparation?.state === "canceled")) {
      return {title: "Archive preparation canceled", detail: operation.error, retry: true, tone: "complete"};
    }
    if (operation.state === "failed") {
      return {
        detail: preparationDetail(operation.error || "The operation did not finish."),
        retry: true,
        title: preparation?.state === "failed" ? "Archive needs attention: resolve the reported blocker, then retry" : `${label} failed${operation.phase ? ` during ${operation.phase.replaceAll("_", " ")}` : ""}`,
        tone: "failed",
      };
    }
    if (operation.state === "paused") {
      return {
        detail: preparationDetail(`Paused · ${formatElapsed(elapsedMilliseconds)} since the last completed step`),
        retry: true,
        title: `${label}: ${lifecyclePhaseLabel(operation.phase)}`,
        tone: "pending",
      };
    }
    if (operation.state === "complete") {
      return {
        detail: (operation.finishedAt || operation.updatedAt) ? `Finished ${activityAge(operation.finishedAt || operation.updatedAt)}` : "Finished",
        retry: false,
        title: `${label} complete`,
        tone: "complete",
      };
    }
    if (pendingKind) {
      return {
        detail: `Retry ${pendingKind} to continue.`,
        retry: true,
        title: `${lifecycleKindLabel(pendingKind)} needs attention`,
        tone: "pending",
      };
    }
    return {detail: "", retry: false, title: "", tone: "idle"};
  };
  const lifecycleRecoveryAction = (kind, expected = {}, operation = {}) => {
    if (operation.kind !== kind || !operation.receiptId) return "none";
    let unchanged = false;
    if (expected.journalId) {
      if (operation.options?.journalId !== expected.journalId) return "none";
      if (expected.requireSameReceipt && operation.receiptId !== expected.receiptId) return "none";
      if (expected.receiptId && operation.receiptId === expected.receiptId &&
          (operation.state === "failed" || operation.state === "paused")) unchanged = true;
    } else {
      if (!expected.targetId || operation.options?.targetId !== expected.targetId) return "none";
      if (kind === "archive" && operation.options?.mode !== expected.mode) return "none";
      if (kind === "revive" &&
          Boolean(operation.options?.allowAbandoned) !== Boolean(expected.allowAbandoned)) return "none";
      if (kind === "delete" &&
          Boolean(operation.options?.force) !== Boolean(expected.force)) return "none";
    }
    if (operation.code === "target_changed" && !operation.options?.journalExpected && operation.currentTarget?.targetIdentityVersion === 2) return "confirm";
    if (unchanged) return "unchanged";
    if (operation.state === "complete") return "complete";
    if (operation.state === "running") return "monitor";
    if (operation.state === "failed" || operation.state === "paused") return "retry";
    return "none";
  };
  const createLifecycleTargetState = (initial = {}) => {
    let current = initial;
    return {
      refresh(snapshot) {
        if (snapshot?.targetIdentityVersion === 2 && typeof snapshot.targetId === "string" && snapshot.targetId) current = {...snapshot};
        return current;
      },
      current: () => ({...current}),
      confirmation: () => ({...current}),
      matches: confirmation => Boolean(confirmation?.targetId && confirmation.targetId === current.targetId),
    };
  };
  const lifecycleOperationMatches = (kind, targetId, pendingKind, operation = {}) => {
    if (operation.kind !== kind || !operation.receiptId) return false;
    if (targetId && operation.options?.targetId === targetId) return true;
    return (pendingKind === kind || operation.currentTarget?.targetIdentityVersion === 2) && Boolean(operation.options?.journalExpected) &&
      Boolean(operation.options?.journalId);
  };
  const safeDiffPath = (value) => String(value || "unknown-file").replace(/[\r\n\t]/g, " ");
  const diffLineKind = (line) => {
    if (/^(diff --git |index |--- |\+\+\+ )/.test(line)) return "header";
    if (line.startsWith("@@")) return "hunk";
    if (line.startsWith("+")) return "addition";
    if (line.startsWith("-")) return "deletion";
    return "context";
  };
  const fileChangeDiffs = (details) => {
    let changes;
    try { changes = JSON.parse(details); } catch (_error) { return []; }
    if (!Array.isArray(changes)) return [];
    return changes.map((change) => {
      if (!change || typeof change !== "object" || Array.isArray(change)) return null;
      const path = safeDiffPath(change.path);
      const kindValue = typeof change.kind === "object" ? change.kind?.type : change.kind;
      const kind = typeof kindValue === "string" ? kindValue.toLowerCase() : "update";
      const diff = typeof change.diff === "string" ? change.diff.replace(/\r\n?/g, "\n") : "";
      const lines = diff ? diff.replace(/\n$/, "").split("\n") : [];
      if (!lines.some((line) => line.startsWith("--- ")) ||
          !lines.some((line) => line.startsWith("+++ "))) {
        const oldPath = kind === "add" || kind === "create" ? "/dev/null" : `a/${path}`;
        const newPath = kind === "delete" || kind === "remove" ? "/dev/null" : `b/${path}`;
        lines.unshift(`--- ${oldPath}`, `+++ ${newPath}`);
      }
      if (!diff) lines.push(" No diff was provided.");
      return {kind, path, lines: lines.map((text) => ({kind: diffLineKind(text), text}))};
    }).filter(Boolean);
  };
  const encodeQuestionAnswer = (question, draft = {}) => {
    if (draft.kind === "option" && draft.choice) {
      const values = [draft.choice];
      if ((draft.note || "").trim()) values.push(`user_note: ${draft.note.trim()}`);
      return values;
    }
    if (draft.kind === "other") {
      if ((draft.note || "").trim()) return [`user_note: ${draft.note.trim()}`];
      return [];
    }
    if (draft.kind === "freeform" && (draft.note || "").trim()) {
      return [`user_note: ${draft.note.trim()}`];
    }
    return [];
  };
  const renderCollaborationModes = (container, modes, selectMode = () => {}) => {
    if (!container) return [];
    const ownerDocument = container.ownerDocument || document;
    const buttons = (modes || []).filter((mode) => (
      mode && typeof mode.mode === "string" && mode.mode
    )).map((mode) => {
      const button = ownerDocument.createElement("button");
      button.type = "button";
      button.className = mode.mode === "plan" ? "quiet plan-mode" : "quiet";
      button.dataset.codexMode = mode.mode;
      button.textContent = mode.name || mode.mode;
      if (mode.description) button.title = mode.description;
      button.addEventListener("click", () => selectMode(mode.mode));
      return button;
    });
    container.replaceChildren(...buttons);
    return buttons;
  };
  const storageThreadSegment = (threadId, scope = "") => scope ?
    `pi.${encodeURIComponent(scope)}.${encodeURIComponent(threadId)}` : encodeURIComponent(threadId);
  const scopedConversationStorage = (storage, conversationScope) => storage && ({conversationScope,
    get length() { return storage.length; }, key: index => storage.key(index),
    getItem: key => storage.getItem(key), setItem: (key, value) => storage.setItem(key, value),
    removeItem: key => storage.removeItem(key)});
  const attemptStoragePrefix = (kind, slug, threadId, scope = "") => (
    `workspace-portal.${kind}-attempt.${encodeURIComponent(slug)}.${storageThreadSegment(threadId, scope)}.`
  );
  const queueAttemptStoragePrefix = (slug, threadId, scope) => attemptStoragePrefix("queue", slug, threadId, scope);
  const sendAttemptStoragePrefix = (slug, threadId, scope) => attemptStoragePrefix("send", slug, threadId, scope);
  const queueAttemptStorageKey = (slug, threadId, id) => (
    `${queueAttemptStoragePrefix(slug, threadId)}${id}`
  );
  let durableAttemptStoreFactory = null;
  const attemptAttachmentFields = (value) => {
    if (value.attachmentIds === undefined) return {};
    if (!Array.isArray(value.attachmentIds) || value.attachmentIds.length > 100 || value.attachmentIds.some((id) => typeof id !== "string")) throw new Error("Stored attachment IDs are invalid");
    return value.attachmentIds.length ? {attachmentIds: [...value.attachmentIds]} : {};
  };
  const sameAttemptAttachments = (left, right = []) => JSON.stringify(left || []) === JSON.stringify(right);
  const configureDurableAttemptStore = (factory) => {
    if (typeof factory !== "function") {
      throw new TypeError("durable attempt store factory is required");
    }
    durableAttemptStoreFactory = factory;
  };
  const queueAttemptStore = (storage, slug, threadId) => {
    if (!durableAttemptStoreFactory || !threadId) return null;
    return durableAttemptStoreFactory({
      storage,
      prefix: queueAttemptStoragePrefix(slug, threadId, storage?.conversationScope),
      decode: (id, value) => (
        value && typeof value.message === "string" && (value.message || value.attachmentIds?.length) ?
          {id, message: value.message, ...attemptAttachmentFields(value)} : null
      ),
      encode: (attempt) => ({message: attempt.message, ...attemptAttachmentFields(attempt)}),
    });
  };
  const loadQueueAttempts = (storage, slug, threadId) => {
    return queueAttemptStore(storage, slug, threadId)?.load() ?? null;
  };
  const requireQueueAttempts = (storage, slug, threadId) => {
    const store = queueAttemptStore(storage, slug, threadId);
    const attempts = store?.load();
    if (!store?.available() || attempts === null || attempts === undefined) {
      throw new Error("Browser storage is unavailable; messages cannot be submitted safely.");
    }
    return attempts;
  };
  const storeQueueAttempt = (storage, slug, threadId, attempt) => {
    return queueAttemptStore(storage, slug, threadId)?.store(attempt) === true;
  };
  const deleteQueueAttempt = (storage, slug, threadId, id) => {
    return queueAttemptStore(storage, slug, threadId)?.remove(id) === true;
  };
  const sendAttemptStorageKey = (slug, threadId, id) => (
    `${sendAttemptStoragePrefix(slug, threadId)}${id}`
  );
  const sendAttemptStore = (storage, slug, threadId) => {
    if (!durableAttemptStoreFactory || !threadId) return null;
    return durableAttemptStoreFactory({
      storage,
      prefix: sendAttemptStoragePrefix(slug, threadId, storage?.conversationScope),
      decode: (id, value) => {
        if (!value || typeof value.message !== "string" || (!value.message && !value.attachmentIds?.length) ||
            (value.context !== undefined && typeof value.context !== "string") ||
            (value.delivery !== undefined && (!storage?.conversationScope || !["steer", "followUp"].includes(value.delivery)))) return null;
        return {
          id, message: value.message, steered: Boolean(value.steered), ...attemptAttachmentFields(value),
          context: value.context || "",
          ...(value.delivery ? {delivery: value.delivery} : {}),
          ...(storage?.conversationScope && isPiDelivery(value) && value.piNativePending === true ? {piNativePending: true} : {}),
          ...(value.dismissed === true ? {dismissed: true} : {}),
          ...(value.dropped === true ? {dropped: true} : {}),
          ...(["accepted", "observed", "unsent", "failed"].includes(value.state) || storage?.conversationScope && isPiDelivery(value) && value.state === "pending" ? {state: value.state} : {}),
          ...(["unsent", "failed"].includes(value.state) && (value.retryable === true || storage?.conversationScope && value.retryable === false || isTerminalCodexSend(value)) ? {retryable: value.retryable} : {}),
          ...(storage?.conversationScope && value.piTerminalNotSubmitted === true ? {piTerminalNotSubmitted: true} : {}),
          ...(typeof value.replacementId === "string" ? {replacementId: value.replacementId} : {}),
          ...(!storage?.conversationScope && value.action === "send" && /^[0-9a-f]{64}$/.test(value.codexObservation || "") ?
            {action: "send", codexObservation: value.codexObservation} : {}),
          ...(!storage?.conversationScope && isCodexLookupOnly(value) ? {codexLookupOnly: true} : {}),
          ...(!storage?.conversationScope && codexRequestedMode(value) ? {requestedMode: codexRequestedMode(value)} : {}),
          ...(!storage?.conversationScope && messageMode(value.confirmedMode) ? {confirmedMode: value.confirmedMode} : {}),
          ...(/^[0-9a-f]{64}$/.test(value.transcriptDigest || "") ? {transcriptDigest: value.transcriptDigest} : {}),
        };
      },
      encode: (attempt) => ({
        message: attempt.message, steered: Boolean(attempt.steered), ...attemptAttachmentFields(attempt),
        context: typeof attempt.context === "string" ? attempt.context : "",
        ...(storage?.conversationScope && isPiDelivery(attempt) ? {delivery: attempt.delivery} : {}),
        ...(storage?.conversationScope && isPiDelivery(attempt) && attempt.piNativePending === true ? {piNativePending: true} : {}),
        ...(attempt.dismissed === true ? {dismissed: true} : {}),
        ...(attempt.dropped === true ? {dropped: true} : {}),
        ...(["accepted", "observed", "unsent", "failed"].includes(attempt.state) || storage?.conversationScope && isPiDelivery(attempt) && attempt.state === "pending" ? {state: attempt.state} : {}),
        ...(["unsent", "failed"].includes(attempt.state) && (attempt.retryable === true || storage?.conversationScope && attempt.retryable === false || isTerminalCodexSend(attempt)) ? {retryable: attempt.retryable} : {}),
        ...(storage?.conversationScope && attempt.piTerminalNotSubmitted === true ? {piTerminalNotSubmitted: true} : {}),
        ...(typeof attempt.replacementId === "string" ? {replacementId: attempt.replacementId} : {}),
        ...(!storage?.conversationScope && attempt.action === "send" && /^[0-9a-f]{64}$/.test(attempt.codexObservation || "") ?
          {action: "send", codexObservation: attempt.codexObservation} : {}),
        ...(!storage?.conversationScope && isCodexLookupOnly(attempt) ? {codexLookupOnly: true} : {}),
        ...(!storage?.conversationScope && codexRequestedMode(attempt) ? {requestedMode: codexRequestedMode(attempt)} : {}),
        ...(!storage?.conversationScope && messageMode(attempt.confirmedMode) ? {confirmedMode: attempt.confirmedMode} : {}),
        ...(/^[0-9a-f]{64}$/.test(attempt.transcriptDigest || "") ? {transcriptDigest: attempt.transcriptDigest} : {}),
      }),
    });
  };
  const loadSendAttempts = (storage, slug, threadId) => {
    return sendAttemptStore(storage, slug, threadId)?.load() ?? null;
  };
  const storeSendAttempt = (storage, slug, threadId, attempt) => {
    return sendAttemptStore(storage, slug, threadId)?.store(attempt) === true;
  };
  const deleteSendAttempt = (storage, slug, threadId, id) => {
    return sendAttemptStore(storage, slug, threadId)?.remove(id) === true;
  };
  const matchingSendAttempt = (attempts, message, context = "", attachments = []) => (
    attempts.find((candidate) => (
      !candidate.dropped && !candidate.replacementId && !(candidate.dismissed && candidate.state === "failed") && candidate.message === message &&
      (candidate.context || "") === context && sameAttemptAttachments(candidate.attachmentIds, attachments)
    ))
  );
  const autoResolutionLabel = (now, visibleAt, dueAt, snoozed) => {
    if (snoozed) return "Auto-resolution paused while you answer.";
    if (!dueAt || now < visibleAt) return "";
    const seconds = Math.max(0, Math.ceil((dueAt - now) / 1000));
    return `Auto-resolves unanswered in ${seconds}s.`;
  };
  const beforeRequestInputAction = async (snooze) => {
    await snooze();
  };
  const createPromptSnooze = (token, send) => {
    const state = {token, paused: false, failed: false, pending: null, onChange: null,
      pause(retry = false) {
        if (state.pending) return state.pending;
        if (state.paused || state.failed && !retry) return Promise.resolve(state.paused);
        state.failed = false; state.paused = true;
        state.onChange?.();
        state.pending = Promise.resolve().then(send).then(() => true, () => {
          state.paused = false; state.failed = true; return false;
        }).finally(() => { state.pending = null; state.onChange?.(); });
        return state.pending;
      },
    };
    return state;
  };
  const promptIdentity = entry => {
    const turn = entry.turnId || entry.params?.turnId;
    if (!entry.threadId || !turn || !entry.itemId) return null;
    return JSON.stringify([entry.threadId, turn, entry.itemId, entry.method, entry.kind,
      entry.isBlocking, entry.questions || [], entry.availableDecisions || []]);
  };
  const promptDraftKey = entry => promptIdentity(entry) || JSON.stringify([entry.threadId, entry.id, entry.token || ""]);
  const respondWithRecovery = async (entry, payload, send, recover, onRecovery = () => {}) => {
    try { await send(entry, payload); return entry; }
    catch (error) {
      if (["invalid_response", "reload_required"].includes(error.code)) throw error;
      onRecovery(error);
      let restored;
      try { restored = await recover(entry); } catch (_) { /* Preserve the original delivery outcome. */ }
      const identity = promptIdentity(entry);
      if (error.notSent === true && ["prompt_changed", "prompt_transport"].includes(error.code) &&
          entry.kind === "userInput" && identity && restored?.token && restored.authorityAvailable &&
          promptIdentity(restored) === identity) {
        // Exactly one resend, only after an authoritative restoration. A second
        // failure escapes to the caller even when it was also definitely unsent.
        await send(restored, payload);
        return restored;
      }
      throw error;
    }
  };
  const requestInputDraftStorageKey = (slug, threadId, requestId, scope) => (
    `workspace-portal.request-input.${encodeURIComponent(slug)}.${storageThreadSegment(threadId, scope)}.${encodeURIComponent(requestId)}`
  );
  const clearThreadStorage = (storage, slug, threadId) => {
    if (!storage || !threadId || typeof storage.length !== "number" ||
        typeof storage.key !== "function") return false;
    const queueStore = queueAttemptStore(storage, slug, threadId);
    const sendStore = sendAttemptStore(storage, slug, threadId);
    if (!queueStore?.clear() || !sendStore?.clear()) return false;
    const prefix =
      `workspace-portal.request-input.${encodeURIComponent(slug)}.${storageThreadSegment(threadId, storage?.conversationScope)}.`;
    try {
      const keys = [];
      for (let index = 0; index < storage.length; index += 1) {
        const key = storage.key(index);
        if (typeof key === "string" && key.startsWith(prefix)) keys.push(key);
      }
      keys.forEach((key) => storage.removeItem(key));
      return keys.every((key) => storage.getItem(key) === null);
    } catch (_error) {
      return false;
    }
  };
  const cleanupCompletedDeleteStorage = (operations, storages) => {
    for (const operation of operations || []) {
      if (operation.state !== "complete" || operation.kind !== "delete" || !operation.slug) continue;
      const threadId = operation.options?.deletedThreadId || "";
      if (!threadId) continue;
      for (const storage of storages || []) clearThreadStorage(storage, operation.slug, threadId);
    }
  };
  const loadRequestInputDraft = (storage, slug, threadId, requestId, questions) => {
    if (!storage || !threadId || !requestId || !Array.isArray(questions)) return null;
    try {
      const encoded = storage.getItem(requestInputDraftStorageKey(slug, threadId, requestId, storage?.conversationScope));
      if (encoded === null) return null;
      const value = JSON.parse(encoded);
      if (!value || value.questions !== JSON.stringify(questions) || !Number.isInteger(value.page) || value.page < 0 ||
          !Array.isArray(value.drafts) || value.drafts.length !== questions.length) return null;
      const drafts = value.drafts.map((draft, index) => {
        if (questions[index]?.isSecret) return {};
        if (!draft || !["", "option", "other", "freeform"].includes(draft.kind)) return {};
        if (typeof draft.choice !== "string" || typeof draft.note !== "string") return {};
        return {kind: draft.kind, choice: draft.choice, note: draft.note};
      });
      return {page: Math.min(value.page, Math.max(0, questions.length - 1)), drafts};
    } catch (_error) {
      return null;
    }
  };
  const storeRequestInputDraft = (storage, slug, threadId, requestId, questions, state) => {
    if (!storage || !threadId || !requestId || !Array.isArray(questions) || !state) return false;
    try {
      const drafts = questions.map((question, index) => {
        if (question.isSecret) return {};
        const draft = state.drafts[index] || {};
        return {
          kind: typeof draft.kind === "string" ? draft.kind : "",
          choice: typeof draft.choice === "string" ? draft.choice : "",
          note: typeof draft.note === "string" ? draft.note : "",
        };
      });
      storage.setItem(
        requestInputDraftStorageKey(slug, threadId, requestId, storage?.conversationScope),
        JSON.stringify({page: state.page, drafts, questions: JSON.stringify(questions)}),
      );
      return true;
    } catch (_error) {
      return false;
    }
  };
  const deleteRequestInputDraft = (storage, slug, threadId, requestId) => {
    if (!storage || !threadId || !requestId) return false;
    try {
      storage.removeItem(requestInputDraftStorageKey(slug, threadId, requestId, storage?.conversationScope));
      return true;
    } catch (_error) {
      return false;
    }
  };
  const autoArchivePresentation = (state) => {
    const date = value => value && Number.isFinite(Date.parse(value)) ? new Date(value).toLocaleString() : "";
    const rules = {
      complete: "After 1 inactive day for completed sessions.",
      merged: "After 7 inactive days, once all registered branches are merged.",
      empty: "After 14 inactive days without registered repositories or owned worktrees; archived as abandoned.",
    };
    const fields = [["Workspace policy", state.enabled ? "Enabled" : "Disabled"],
      ["Rule", rules[state.tier] || "No automatic archival rule applies."],
      ["Last check", date(state.checked_at) || "Waiting for the first scan."]];
    if (state.enabled && !state.hold && date(state.eligible_at)) fields.push(["Not before", date(state.eligible_at)]);
    if (state.result) fields.push(["Last result", ({archived: "Archived", deferred: "Deferred", error: "Check failed"})[state.result] || "Unknown result"]);
    const blockers = [], diagnostics = [];
    if (Array.isArray(state.diagnostics)) {
      const failedAttempt = state.last_attempt_error && ["deferred", "error"].includes(state.result);
      if (failedAttempt) {
        const reason = archiveErrorSummary(state.last_attempt_error);
        const step = {prepared: "Stopping session activity", quiesced: "Releasing development clusters",
          clusters_released: "Archiving session records", tracking_archived: "Committing archive records",
          tracking_committed: "Closing conversations", tracking_saved: "Closing conversations", thread_retired: "Stopping session runtime",
          runtime_retired: "Finishing archive", archived: "Finishing archive"}[state.journal?.phase];
        blockers.push(step ? `${step}: ${reason}` : reason);
      }
      for (const entry of state.diagnostics) {
        if (failedAttempt && ["archive_proof_failed", "cleanup_proof_failed", "archive_operation_pending", "observation_stale"].includes(entry.code)) continue;
        if (!["policy", "hold"].includes(entry.category) && entry.message) blockers.push(entry.message);
      }
      if (state.activity_known !== undefined) fields.push(["Conversation activity", state.activity_known ? "Verified at the last observation" : "Unknown"]);
      if (Number.isInteger(state.last_activity_at)) fields.push(["Last actual activity", new Date(state.last_activity_at * 1000).toLocaleString()]);
      return {fields, blockers: [...new Set(blockers)], diagnostics: state.last_attempt_error ? [state.last_attempt_error] : []};
    }
    const plain = {
      "Session has uncommitted worktree changes.": "The session has uncommitted worktree changes.",
      "Abandoned sessions require manual archival.": "Abandoned sessions must be archived manually.",
      "Session has no automatic archive rule.": "No automatic archival rule applies to this session.",
    };
    for (const raw of state.blockers || []) {
      if (raw === "Automatic archival is disabled." || raw === "Keep open is enabled.") continue;
      if (Object.hasOwn(plain, raw)) { blockers.push(plain[raw]); continue; }
      let message = "An archival check could not be completed. See Technical details.";
      if (/Codex thread \S+ is not idle \(latest turn \S+ has status "inProgress"\)/.test(raw)) message = "Codex has an active turn.";
      else if (/Codex thread \S+ has \d+ pending request\(s\)/.test(raw)) message = "Codex has pending requests.";
      else if (/Codex thread \S+ has \d+ queued message\(s\)/.test(raw)) message = "Codex has queued messages.";
      else if (/thread retire/.test(raw) && /exit 124|context deadline exceeded/.test(raw)) message = "Closing the conversation timed out.";
      else if (/thread retire/.test(raw)) message = "The conversation could not be closed.";
      blockers.push(message); diagnostics.push(raw);
    }
    return {fields, blockers: [...new Set(blockers)], diagnostics};
  };

  const archiveFailurePresentation = (operation, state, threadId) => {
    if (operation?.kind !== "archive" || !["paused", "failed", "running"].includes(operation.state) ||
        !operation.options?.journalId || operation.options.journalId !== state?.operation?.id ||
        !threadId || (state.root_thread_id || state.identity) !== threadId ||
        (state.operation.identity_version === 1 ? state.operation.identity !== state.identity : state.operation.identity !== threadId) ||
        !["deferred", "error"].includes(state.result) || !Number.isFinite(Date.parse(state.last_attempt_at || state.checked_at))) return null;
    const presentation = autoArchivePresentation(state);
    if (!presentation.blockers.length) return null;
    return {message: presentation.blockers.join(" "), attemptedAt: state.last_attempt_at || state.checked_at};
  };

  const formatLimitDate = (date) => date.toLocaleString(undefined, {
    month: "short", day: "numeric", hour: "2-digit", minute: "2-digit",
  });
  const renderLimitWindows = (target, windows) => {
    const summaries = [];
    for (const window of windows) {
      if (typeof window.usedPercent !== "number" || !Number.isFinite(window.usedPercent)) continue;
      const remaining = Math.max(0, Math.min(100, 100 - window.usedPercent));
      const label = window.windowDurationMins === 10080 ? "Weekly" : window.windowDurationMins === 300 ? "5h" : `${window.windowDurationMins}m`;
      summaries.push(`${label}: ${remaining}% left`);
      const item = target.ownerDocument.createElement("div");
      item.className = "limits-window";
      item.dataset.limitDuration = String(window.windowDurationMins);
      const heading = target.ownerDocument.createElement("div");
      heading.className = "limits-window-heading";
      const name = target.ownerDocument.createElement("strong");
      name.textContent = label;
      const amount = target.ownerDocument.createElement("span");
      amount.textContent = `${remaining}% left`;
      heading.append(name, amount);
      const meter = target.ownerDocument.createElement("meter");
      meter.min = 0;
      meter.max = 100;
      meter.value = remaining;
      meter.setAttribute("aria-label", `${label} remaining`);
      item.append(heading, meter);
      if (window.resetsAt != null) {
        const reset = new Date(window.resetsAt * 1000);
        const resetLine = target.ownerDocument.createElement("p");
        resetLine.className = "limits-reset";
        const time = target.ownerDocument.createElement("time");
        time.dateTime = reset.toISOString();
        time.textContent = formatLimitDate(reset);
        time.title = reset.toLocaleString();
        resetLine.append("Resets ", time);
        item.append(resetLine);
      }
      target.append(item);
    }
    return summaries;
  };
  const createLimitsPresentation = ({document, limitsPanel, toggle, creditFormatter, formatCreditBalance,
    providerResetSummary, retry, catalog: currentCatalog, nativeOverview = false}) => {
    const content = limitsPanel.querySelector("[data-limits-content]");
    const compactLabel = toggle.querySelector("[data-limits-compact-label]");
    const compactValue = toggle.querySelector("[data-limits-compact-value]");
    return (snapshot, failed) => {
      const catalog = currentCatalog?.();
      const activeLabel = catalog?.providers.find(provider => provider.id === catalog.active)?.label;
      const providerLabel = limitsPanel.querySelector("[data-limits-provider]");
      providerLabel.textContent = snapshot?.provider?.label || activeLabel || "";
      providerLabel.hidden = Boolean(catalog || nativeOverview);
      content.replaceChildren();
      content.hidden = Boolean(catalog || nativeOverview);
      const windows = snapshot?.windows || [];
      const summaries = renderLimitWindows(content, windows);
      if (snapshot?.providerInfo?.accountRef) {
        const account = document.createElement("p"); account.className = "muted";
        account.textContent = `Account: ${snapshot.providerInfo.accountLabel || snapshot.providerInfo.accountRef}`;
        content.append(account);
      }
      if (!windows.length) {
        const status = document.createElement("p");
        status.className = "limits-status";
        status.textContent = snapshot?.providerInfo?.usage.state !== undefined && snapshot.providerInfo.usage.state !== "available" ? "Usage is unavailable for this account." : snapshot ? "No limits reported." : failed ? "Limits unavailable." : "";
        if (status.textContent) content.append(status);
      }
      if (failed && snapshot) {
        const stale = document.createElement("p");
        stale.className = "limits-status stale";
        stale.textContent = `Update failed. Last updated ${formatLimitDate(new Date(snapshot.updatedAt))}.`;
        content.append(stale);
      }
      const credits = snapshot?.credits;
      const resets = snapshot?.rateLimitResetCredits;
      const extra = [];
      for (const quota of snapshot?.metrics?.keyQuotas || []) {
        extra.push(`${(quota.remaining_value == null ? "Not reported" : creditFormatter.format(quota.remaining_value))} ${quota.limit_type} remaining · ${quota.limit_window}${quota.model_filter ? ` · ${quota.model_filter}` : ""}`);
      }
      if (credits?.unlimited) extra.push("Unlimited credits");
      else if (credits) {
        const balance = formatCreditBalance(credits.balance);
        if (balance != null) extra.push(`${balance} credits`);
        else if (credits.hasCredits) extra.push("Credits available");
      }
      const resetSummary = providerResetSummary?.(resets).text;
      if (resetSummary) extra.push(resetSummary);
      if (extra.length) {
        const summary = document.createElement("div"); summary.className = "limits-account-summary";
        for (const text of extra) {
          const line = document.createElement("span"); line.textContent = text; summary.append(line);
        }
        content.append(summary);
      }
      if (failed) {
        const button = document.createElement("button"); button.type = "button"; button.className = "quiet"; button.textContent = "Retry";
        button.addEventListener("click", retry); content.append(button);
      }
      const compactWindow = windows.find((window) => window.windowDurationMins === 10080) || windows[0];
      compactLabel.textContent = compactWindow ? (compactWindow.windowDurationMins === 10080 ? "Weekly" : "5h") : "Limits";
      compactValue.textContent = compactWindow ? `${Math.max(0, Math.min(100, 100 - compactWindow.usedPercent))}%` : "?";
      toggle.dataset.stale = String(failed);
      const summary = summaries.length ? summaries.join(". ") : content.textContent;
      toggle.title = `Provider and limits${snapshot?.provider?.label || activeLabel ? ` · ${snapshot?.provider?.label || activeLabel}` : ""}. ${summary}${failed && snapshot ? ". Update failed." : ""}`;
      toggle.setAttribute("aria-label", toggle.title);
    };
  };

  const mountProtectedLimits = ({page, browser, assets, request, slug, getScope, current, bound, retire}) => {
    const limitsPanel = page.getElementById("codex-limits-panel");
    if (!limitsPanel) return null;
    const toggle = page.querySelector(".codex-limits-toggle");
    limitsPanel.querySelector("[data-limits-details]").hidden = true;
    const updateLayout = () => {
      if (page.body.classList.contains("compact-sidebar")) limitsPanel.setAttribute("popover", "auto");
      else {
        if (limitsPanel.matches(":popover-open")) limitsPanel.hidePopover();
        limitsPanel.removeAttribute("popover");
      }
    };
    const render = createLimitsPresentation({document: page, limitsPanel, toggle,
      creditFormatter: new Intl.NumberFormat(undefined, {maximumFractionDigits: 0}),
      retry: () => { void limits.refresh(true); }});
    const limits = createCodexLimitsReader(async (path, options) => {
      try {
        return await request(path, {...options, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
          headers: {"X-Workspace-Conversation-Scope": getScope()}});
      } catch (error) {
        if (error.status === 404 && error.code === "conversation_scope_retired") retire();
        throw error;
      }
    }, (snapshot, failed) => {
      if (current()) render(failed ? null : snapshot, failed);
    }, {url: apiPath(slug, "provider-limits"), isVisible: current, freshnessMs: assets.refreshPolicy.limitsMs,
      deadlineMs: assets.refreshPolicy.limitsDeadlineMs});
    const clear = () => { limits.pause(); limits.invalidate({clearSnapshot: true}); render(null, false); };
    const refresh = () => {
      if (!bound()) clear();
      else if (current()) void limits.refresh();
      else limits.pause();
    };
    limitsPanel.addEventListener("toggle", event => {
      toggle.setAttribute("aria-expanded", String(event.newState === "open"));
      if (event.newState === "open") refresh();
    });
    browser.matchMedia("(max-width: 760px)").addEventListener("change", updateLayout);
    browser.addEventListener("focus", refresh);
    browser.addEventListener("pagehide", refresh);
    browser.addEventListener("pageshow", refresh);
    page.addEventListener("visibilitychange", refresh);
    page.addEventListener("session-transcript-filter-change", refresh);
    updateLayout();
    refresh();
    return clear;
  };

  const createCodexLimitsReader = (request, render, options = {}) => {
    let snapshot = null, pending = null, generation = 0, rerun = false;
    let lastSuccessAt = -Infinity, retryTimer = null;
    const now = options.now || Date.now;
    let retryDelay = options.retryInitialMs || 2000;
    const reader = {
      refresh(force = false) {
        if (options.isVisible?.() === false) return Promise.resolve();
        if (pending) { if (force) rerun = true; return pending.promise; }
        if (!force && now() - lastSuccessAt < (options.freshnessMs || 0)) return Promise.resolve();
        clearTimeout(retryTimer); retryTimer = null;
        const read = {generation, abort: new AbortController(), promise: null};
        const timeout = setTimeout(() => read.abort.abort(new DOMException("The request timed out. Try again.", "TimeoutError")), options.deadlineMs || 10_000);
        pending = read; options.onStart?.();
        read.promise = (async () => {
          try {
            const value = await request(options.url || "/api/codex-limits", {signal: read.abort.signal});
            if (read.generation !== generation || read.abort.signal.aborted) return;
            if (options.acceptSnapshot && !options.acceptSnapshot(value)) {
              snapshot = null; render(null, false); options.onMismatch?.();
              throw new Error("Active provider changed. Refreshing limits.");
            }
            snapshot = value; lastSuccessAt = now(); retryDelay = options.retryInitialMs || 2000;
            render(snapshot, false);
          } catch (error) {
            if (read.generation !== generation || pending !== read) return;
            error = read.abort.signal.aborted ? read.abort.signal.reason : error;
            render(snapshot, true, error);
            if (options.retryInitialMs && options.isVisible?.() !== false && error.status !== 401 && error.status !== 403) {
              retryTimer = setTimeout(() => { retryTimer = null; void reader.refresh(true); }, retryDelay);
              retryDelay = Math.min(options.retryMaxMs || 30_000, retryDelay * 2);
            }
          } finally {
            clearTimeout(timeout);
            if (pending !== read) return;
            pending = null;
            if (rerun) { rerun = false; void reader.refresh(true); }
          }
        })();
        return read.promise;
      },
      invalidate({clearSnapshot = false} = {}) {
        ++generation; pending?.abort.abort(); pending = null; rerun = false; lastSuccessAt = -Infinity;
        if (clearSnapshot) {snapshot = null; render(null, false);}
      },
      pause() { ++generation; pending?.abort.abort(); pending = null; rerun = false; lastSuccessAt = -Infinity; clearTimeout(retryTimer); retryTimer = null; },
    };
    return reader;
  };

  // The shared panel reads only the optional scoped conversation capability.
  // Provider preview and reset remain separate native compatibility controls.
  const createScopedProviderReader = (client, render, options = {}) => {
    let generation;
    return createCodexLimitsReader(async (_path, requestOptions) => {
      const info = await client.provider(requestOptions);
      return {providerInfo: info, provider: {id:info.providerId,label:info.providerLabel},
        windows: info.usage?.metrics?.windows || [], metrics: info.usage?.metrics, credits: info.usage?.metrics?.credits,
        updatedAt: info.usage?.observedAt || info.observedAt};
    }, render, {...options, acceptSnapshot: snapshot => {
      const info = snapshot.providerInfo;
      if (options.isCurrent?.() === false || info.threadId !== (typeof options.threadId === "function" ? options.threadId() : options.threadId)) return false;
      if (generation === undefined) generation = info.generation;
      return info.generation === generation;
    }});
  };

  // Creation drafts are deliberately small browser-local retry records. The
  // catalog digest binds their team policy to the catalog that rendered it.
  // A later catalog is never combined with a saved team or lead override.
  const normalizeCreationDraft = (value, kind) => {
    if (!value || typeof value !== "object" || Array.isArray(value) ||
        typeof value.name !== "string" || typeof value.date !== "string" ||
        !/^\d{4}-\d{2}-\d{2}$/.test(value.date) ||
        (kind === "new" && typeof value.goal !== "string")) return null;
    const draft = {
      name: value.name, date: value.date,
      model: typeof value.model === "string" ? value.model : "",
      effort: typeof value.effort === "string" ? value.effort : "",
      ...(typeof value.provider === "string" && value.provider ? {provider:value.provider} : {}),
      team: typeof value.team === "string" ? value.team : "",
      catalogDigest: typeof value.catalogDigest === "string" ? value.catalogDigest : "",
      ...(value.browserNotificationsEnabled === undefined ? {} : {browserNotificationsEnabled: value.browserNotificationsEnabled !== false}),
      ...(typeof value.automaticGoals === "boolean" ? {automaticGoals: value.automaticGoals} : {}),
    };
    if (kind === "new") draft.goal = value.goal;
    return draft;
  };
  const loadCreationDraft = (storage, key, kind) => {
    try { return normalizeCreationDraft(JSON.parse(storage?.getItem(key) || "null"), kind); }
    catch (_error) { return null; }
  };
  const automaticGoalsCreationFields = form => {
    const field = form?.elements?.automaticGoals;
    return field && field.dataset?.automaticGoalsPresent !== "false" && field.closest?.("[data-automatic-goals]")?.hidden !== true ? {automaticGoals: field.checked === true} : {};
  };
  const restoreAutomaticGoalsCreation = (form, draft) => {
    const field = form?.elements?.automaticGoals;
    if (!field) return;
    field.dataset.automaticGoalsPresent = String(draft == null || typeof draft.automaticGoals === "boolean");
    field.checked = draft == null ? field.defaultChecked : draft.automaticGoals === true;
  };
  const storeCreationDraft = (storage, key, value, kind) => {
    const draft = normalizeCreationDraft(value, kind);
    if (!draft) return false;
    try { storage?.setItem(key, JSON.stringify(draft)); return true; }
    catch (_error) { return false; }
  };
  const planSessionDraftKey = (slug, snapshot) => (
    `workspace-portal.plan-session-draft.${slug}.${snapshot.planTurnId}.${snapshot.planSha256}`
  );
  const creationDraftCatalogRecovery = (draft, currentCatalogDigest, acknowledged = false) => {
    const current = typeof currentCatalogDigest === "string" ? currentCatalogDigest : "";
    const changed = Boolean(draft && current && draft.catalogDigest !== current);
    return {
      catalogChanged: changed,
      requiresAcknowledgement: changed && !acknowledged,
      persistedCatalogDigest: changed && !acknowledged ? draft.catalogDigest : (current || draft?.catalogDigest || ""),
    };
  };
  const planSessionCreationSettings = (managed, snapshot, draft) => (
    managed ? {
      team: draft.team, catalogDigest: draft.catalogDigest,
      model: draft.model, reasoningEffort: draft.effort,
    } : {
      model: draft.model ?? snapshot.model, reasoningEffort: draft.effort ?? snapshot.reasoningEffort,
    }
  );
  const effortSelectionForModelRefresh = (managedOverride, selectedEffort, currentEffort) => (
    managedOverride ? selectedEffort : currentEffort
  );
  const creationSubmitEligible = ({uploadReady = true, selectionReady = true, recoveryPending = false, inFlight = false} = {}) => (
    Boolean(uploadReady) && Boolean(selectionReady) && !recoveryPending && !inFlight
  );
  const shellQuote = (value) => `'${String(value).replaceAll("'", "'\\''")}'`;
  const creationCLICommand = ({name, team, model, effort, sensitive, daybreak, provider, viewerCLI, workspace}) => {
    if (!/^[A-Za-z0-9][A-Za-z0-9_-]{0,47}$/.test(name || "") || !model || !effort) return "";
    const args = viewerCLI ? [shellQuote(viewerCLI), "--workspace", shellQuote(workspace), "start"] : ["dev-session start"];
    args.push(shellQuote(name));
    if (sensitive) args.push("--sensitive");
    if (daybreak) args.push("--daybreak");
    if (team) args.push("--team", shellQuote(team));
    if (provider) args.push("--provider",shellQuote(provider));
    args.push("--model", shellQuote(model), "--effort", shellQuote(effort));
    return args.join(" ");
  };

  const workspaceArchivePresentation = (payload) => ({
    summary: `Automatic archival is ${payload.policy?.enabled ? "enabled" : "disabled"}. ${payload.counts?.total || 0} sessions; ${payload.counts?.held || 0} kept open.`,
    rows: [...(Array.isArray(payload.sessions) ? payload.sessions : [])].sort((a, b) => String(a.slug).localeCompare(String(b.slug))).map(row => {
      const diagnostics = Array.isArray(row.diagnostics) ? row.diagnostics : [];
      const diagnosis = diagnostics.map(entry => entry.message).filter(Boolean).join(" ");
      let rule;
      if (row.repair_needed || diagnostics.some(entry => entry.category === "legacy_format")) {
        rule = "Needs metadata repair";
      } else if (row.lifecycle === "abandoned" || diagnostics.some(entry => entry.code === "manual_abandoned")) {
        rule = "Manual archive required";
      } else if (row.activity_known !== true || diagnostics.some(entry => ["activity_unknown", "observation_stale"].includes(entry.category))) {
        rule = "Activity not verified";
      } else {
        rule = {complete: "1 day", merged: "7 days", empty: "14 days"}[row.tier] ||
          diagnostics.find(entry => entry.message)?.message || "Archive rule has not been verified";
      }
      const detail = diagnosis === rule ? "" : diagnosis || (row.activity_known ? "Cached activity is known." : "Activity has not been verified.");
      return {slug: row.slug, href: `/${encodeURIComponent(row.slug)}/#settings-automation`,
        message: `${rule}${row.hold ? " · Keep open" : ""}${row.eligible_at ? ` · Earliest eligibility: ${new Date(row.eligible_at).toLocaleString()}` : ""}${rule.endsWith(".") ? "" : "."}${detail ? ` ${detail}` : ""}${row.journal ? ` ${row.journal.operation} recovery: ${row.journal.phase}.` : ""}`};
    }),
  });

  const wrapPlainMessageText = (element, entry) => {
    if (!["userMessage", "agentMessage"].includes(entry.kind) || !element.childNodes.length ||
        ![...element.childNodes].every(node => node.nodeType === Node.TEXT_NODE)) return;
    const content = element.ownerDocument.createElement("span");
    content.className = "message-text";
    content.append(...element.childNodes);
    element.append(content);
  };

  const createProtectedLeadClient = ({slug, scope, getScope = () => scope, paging = false, earlier = false, direct = false, stop = false, activity = stop, activityTiming = false, composer = false, request, requestPage = request, onRetired}) => {
    if (!/^[A-Za-z0-9][A-Za-z0-9_-]*$/.test(slug) || !/^[0-9a-f]{64}$/.test(scope)) return null;
    const unavailable = () => new Error(conversationLoadFailure);
    const readOrSend = (path, signal, options, send = request) => send(`/codex/conversations/${encodeURIComponent(slug)}/${path}`, {
      signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
      ...options, headers: {"X-Workspace-Conversation-Scope": getScope(), ...options.headers},
    }).catch(error => {
      // The composer fences message replies against the selected operation.
      if (path !== "message" && !signal?.aborted && error.status === 404 && error.code === "conversation_scope_retired") onRetired?.();
      throw error;
    });
    return {
      threadPage({cursor, signal, onAdvance}) {
        if (!paging && cursor != null) throw unavailable();
        const query = cursor == null ? "" : `?cursor=${encodeURIComponent(cursor)}`;
        return readOrSend(`thread/page${query}`, signal, {
          readHistoryProjection: true, readSendFrontier: paging && cursor == null,
          headers: earlier ? {"X-Workspace-History-Accept": earlierHistoryVersion} : {},
        },
          (path, options) => requestPage(path, options, onAdvance));
      },
      ...(direct ? {message(attempt, retry, signal, renewal = false) {
        return readOrSend("message", signal, {
          method: "POST", expectedStatus: 202, readControllerBusy: !retry, readSendRenewal: true, readOrdinaryEvent: true, readInputEvent: true,
          readSendAttachments: !retry && Boolean(attempt.attachmentIds?.length),
          headers: {"X-Workspace-Send-Frontier": attempt.selection,
            ...(retry && renewal ? {"X-Workspace-Send-Renewal": "1"} : {}),
            ...(attempt.ordinary ? {"X-Workspace-Ordinary-Send": "1"} : {})},
          body: JSON.stringify({message: attempt.message, clientUserMessageId: attempt.id, retry,
            ...(attempt.delivery ? {delivery: attempt.delivery} : {}),
            ...(attempt.attachmentIds?.length ? {attachmentIds: attempt.attachmentIds} : {})}),
        });
      }} : {}),
      ...(activity || composer ? {activity(signal) {
        return readOrSend("activity", signal, {readStopFrontier: stop, readComposerFrontiers: composer,
          readControllerAttached: true, readTurnCounts: true,
          headers: activityTiming ? protectedSessionTiming : {}});
      }} : {}),
      ...(stop ? {
        interrupt(frontier, signal) {
          return readOrSend("interrupt", signal, {
            method: "POST", headers: {"X-Workspace-Stop-Frontier": frontier}, body: "{}",
          });
        },
      } : {}),
      ...(composer ? {
        queue(signal) { return readOrSend("queue", signal, {readQueueSequences: true}); },
        mutateQueue(attempt, retry, signal) {
          return readOrSend("queue/mutate", signal, {
            method: "POST", expectedStatus: 202, readControllerBusy: !retry, readSendRenewal: true,
            body: JSON.stringify({action: attempt.action, queuedSubmissionId: attempt.selection, clientUserMessageId: attempt.id, retry,
              ...(attempt.action === "edit" ? {message: attempt.message} : {})}),
          });
        },
      } : {}),
      implementPlan(attempt, retry, signal) {
        return request(`/api/sessions/${encodeURIComponent(slug)}/implement-plan`, {
          method: "POST", expectedStatus: 202, readSendRenewal: true, signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
          headers: {"X-Workspace-Conversation-Scope": getScope(), "X-Workspace-Plan-Selection": attempt.selection},
          body: JSON.stringify(attempt.destination ? {...attempt.destination, action: retry ? "recover" : "new", planContextVersion: 2,
            planTurnId: attempt.plan.turn, planSha256: attempt.plan.digest, clientUserMessageId: attempt.id} :
            {action: retry ? "recover" : "same", planContextVersion: 2,
              planTurnId: attempt.plan.turn, planSha256: attempt.plan.digest, clientUserMessageId: attempt.id}),
        });
      },
      fork(name, creationDate, sensitive = false, browserNotificationsEnabled = true, wholeSession = false) {
        return request(`/api/sessions/${encodeURIComponent(slug)}/fork`, {
          method: "POST", body: JSON.stringify({name, creationDate, browserNotificationsEnabled,
            ...(sensitive ? {sensitive: true} : {}), ...(wholeSession ? {wholeSession: true} : {})}),
          headers: {"X-Workspace-Conversation-Scope": getScope()},
        });
      },
      thread() { throw unavailable(); },
    };
  };

  const bindProtectedQueueOrigins = (header, entries) => {
    if (!header || header.length > 3999) return;
    const pairs = header.split(",");
    if (pairs.length > 100) return;
    const editable = new Map(entries.filter(entry => entry.kind === "userMessage" &&
      (entry.turnStatus === "completed" || entry.turnStatus === "interrupted")).map(entry => [entry.itemId, entry]));
    let last = 0n;
    const origins = new Set(), verified = [];
    for (const pair of pairs) {
      const fields = /^([1-9][0-9]{0,18}):([1-9][0-9]{0,18})$/.exec(pair);
      if (!fields) return;
      const [, edit, creation] = fields;
      const entry = editable.get(`event/${edit}/future_turn_edited`);
      if (!entry || !validEventSequence(edit) || !validEventSequence(creation) ||
          BigInt(creation) >= BigInt(edit) || BigInt(edit) <= last || origins.has(creation)) return;
      last = BigInt(edit);
      origins.add(creation);
      verified.push({entry, creation});
    }
    for (const {entry, creation} of verified) entry[protectedQueueOrigin] = creation;
  };

  const ordinarySendEvents = new Set(["input_received", "steering_added", "future_turn_queued"]);
  const durableComposerMode = offer => offer?.delivery === "steer" ? "steer" :
    offer?.delivery === "followUp" ? "queue" : "";
  const deliveryMode = entry => entry.mode ?? "send";
  const deliverySelection = entry => entry.mode === undefined ? entry.selection : entry.offer;
  const createProtectedDeliveryInbox = ({api, access, offerFor, earlierLegacy, endedSteer, canMutate = () => true, online, storage, key, legacyKey, owner, validText, validDraft, draftText, changed,
    storageFailure, onRefused, onRetired, onSent, deliveryDelay}) => {
    let statuses = new Map(), statusRead = null, statusBinding = null, denied = false, epoch = 0;
    let withdrawalAdmission = null, modes = [], conflictingReceipts = new Set(), omitted = new Set();
    const lookedUp = new Set(), attemptedPendingDrops = new WeakSet();
    let observation = 0;
    let submitting = null, draining = false;
    let followTimer = null, followRead = null, followCheck = null;
    const echoes = new Map(), fresh = new Set(), withdrawals = new Map(), queueHandoffs = new Set();
    const limit = 20;
    const refusalKey = `${key}.refused`, pendingKey = `${key}.pending`, draftKey = `${key}.draft`;
    const validTurn = turn => typeof turn === "string" && /^[0-9a-f]{32}$/.test(turn);
    const validID = id => typeof id === "string" && /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(id);
    const validTarget = row => (row.mode === "steer" ? validTurn(row.turn) : row.mode === "queue" && row.turn === undefined) &&
      api.validSelection(row.scope) && Number.isSafeInteger(row.sequence) && row.sequence > 0;
    const validRows = (entries, validRow) => Array.isArray(entries) && entries.length <= limit &&
      entries.every(row => validID(row?.id) && row.message && validText(row.message) === row.message && validRow(row)) &&
      new Set(entries.map(row => row.id)).size === entries.length;
    const validDropIntent = row => row.dropRequested === undefined || row.dropRequested === true;
    const validOwnedDraft = draft => draft?.owner === owner && validDraft(draft.text);
    const readSaved = (recordKey, fallback, valid) => {
      try {
        const raw = storage.getItem(recordKey);
        if (raw === null) return {recordKey, raw, value: fallback};
        const value = JSON.parse(raw);
        if (valid(value)) return {recordKey, raw, value};
      } catch (_) {}
      return {recordKey};
    };
    const refusalFile = recordKey => readSaved(recordKey, {entries: []}, value =>
      validRows(value?.entries, row => api.validSelection(row.owner) && (row.scope === undefined || validTarget(row))) &&
      value.entries.some(row => row.owner === value.draft?.owner) && validDraft(value.draft.text));
    const retained = refusalFile(refusalKey), legacyRefusals = refusalFile(`${legacyKey}.refused`);
    const pending = readSaved(pendingKey, {entries: []}, value =>
      validRows(value?.entries, row => row.owner === owner && !row.message.startsWith("/") && validTarget(row) && validDropIntent(row)));
    const draft = readSaved(draftKey, {owner}, validOwnedDraft);
    const save = (record, next) => {
      try {
        const value = JSON.stringify(next);
        if (storage.getItem(record.recordKey) !== record.raw) throw new Error("Saved message text changed");
        storage.setItem(record.recordKey, value);
        if (storage.getItem(record.recordKey) !== value) throw new Error("Saved message text could not be verified");
        record.raw = value;
        record.value = next;
        return true;
      } catch (_) { storageFailure(); return false; }
    };
    const refusalRows = () => [...(legacyRefusals.value?.entries || []), ...(retained.value?.entries || [])];
    const savedRefusal = (binding, id) => refusalRows().findLast(row => row.id === id && row.owner === binding.owner);
    const pendingRows = () => pending.value?.entries || [];
    const savedPending = id => pendingRows().find(row => row.id === id);
    const sameBinding = (current, binding) => Boolean(current && binding && current.scope === binding.scope &&
      current.owner === binding.owner && current.admission === binding.admission);
    const sameScope = binding => sameBinding(access(), binding);
    const sameSelection = (binding, entry) => {
      if (!binding) return false;
      const mode = deliveryMode(entry);
      if (mode === "send") return Boolean(binding.selection && binding.selection === entry.selection);
      const offer = offerFor(mode);
      return withdrawalAdmission === binding.admission && modes.includes(mode) &&
        offer?.selection === entry.offer && offer.turn === entry.turn;
    };
    const matchesReceipt = (entry, receipt) => receipt && (!entry.id || receipt.id === entry.id) &&
      (entry.sequence === undefined || entry.sequence === receipt.sequence) &&
      (receipt.state === "withdrawn" && receipt.mode === undefined ||
        receipt.mode === deliveryMode(entry) &&
          (receipt.mode !== "steer" || !receipt.event || entry.turn === undefined || receipt.event.turn === entry.turn));
    const terminal = row => ["sent", "not_sent", "withdrawn"].includes(row?.state);
    const echo = (entry, binding) => ({text: entry.message, owner: binding.owner, binding, mode: entry.mode, turn: entry.turn});
    const ownsEcho = (binding, id) => sameBinding(echoes.get(id)?.binding, binding);
    const currentEntry = (binding, entry) => entry[protectedWaitingOwner] === binding.owner;
    const waitingFor = (binding, id) => dispatch.entries.find(entry => entry.id === id && currentEntry(binding, entry));
    const inInbox = (record, binding, scope = binding.admission.scope) => record.owner === binding.owner && record.scope === scope;
    const current = (binding, started) => started === epoch && sameScope(binding);
    const authorized = (binding, started) => current(binding, started) && online() && !denied;
    const stopFollow = (keepTargetedRead = false) => {
      clearTimeout(followTimer);
      followTimer = null;
      if (!keepTargetedRead || !followRead?.targeted) followRead?.controller.abort();
    };
    const fence = () => {
      epoch++;
      stopFollow();
      followCheck = null;
      statusRead?.abort();
      statusRead = null;
      withdrawalAdmission = null;
      lookedUp.clear();
      omitted.clear();
      submitting?.prove();
    };
    const selected = () => {
      const binding = access();
      if (!binding) {
        withdrawalAdmission = null;
        return null;
      }
      if (!sameBinding(binding, statusBinding)) {
        fence();
        statuses = new Map();
        queueHandoffs.clear();
        modes = [];
        conflictingReceipts.clear();
        statusBinding = binding;
        denied = false;
      }
      return binding;
    };
    const canWithdraw = binding => Boolean(canMutate() && readyStorage() && binding && online() && !denied &&
      withdrawalAdmission === binding.admission && modes.includes("send"));
    const dropTarget = (binding, id) => {
      if (!canWithdraw(binding) || withdrawals.has(id) || foreign.has(id) || conflictingReceipts.has(id) || savedRefusal(binding, id)) return null;
      const row = statuses.get(id), waiting = waitingFor(binding, id), saved = savedPending(id);
      if (saved && (!inInbox(saved, binding) || row && !matchesReceipt(saved, row)) ||
          (row ? !row.droppable : !waiting)) return null;
      return {waiting, row, saved};
    };
    const markPendingDrop = saved => saved.dropRequested || save(pending, {
      entries: pendingRows().map(row => row === saved ? {...row, dropRequested: true} : row),
    });
    const resumePendingDrop = (binding, observed) => {
      if (!canWithdraw(binding) || withdrawals.size) return;
      const saved = pendingRows().find(row => row.dropRequested && !attemptedPendingDrops.has(row) &&
        inInbox(row, binding) && !waitingFor(binding, row.id) && !conflictingReceipts.has(row.id) &&
        observed.some(receipt => receipt.droppable && matchesReceipt(row, receipt)));
      if (saved) void drop(saved.id);
    };
    const retainRefusal = (binding, entry, proof) => {
      const {id, message} = entry;
      const saved = savedRefusal(binding, id);
      if (saved) return saved.message === message && (!proof || inInbox(saved, binding) && matchesReceipt(saved, proof));
      const row = {id, owner: binding.owner, message, ...(proof ? {
        mode: entry.mode, turn: entry.turn, scope: proof.scope, sequence: proof.sequence,
      } : {requestedMode: deliveryMode(entry)})};
      return save(retained, {entries: [...retained.value.entries.slice(1 - limit), row],
        draft: {owner: binding.owner, text: draftText()}});
    };
    const settleText = (binding, waiting, saved, row) => {
      if (saved && waiting && saved.message !== waiting.message) return false;
      if (row.state === "not_sent" && !retainRefusal(binding, saved || waiting, row)) return false;
      if (terminal(row)) return !saved || save(pending, {entries: pendingRows().filter(entry => entry !== saved)});
      if (saved) return !waiting?.dropRequested || markPendingDrop(saved);
      if (pendingRows().length >= limit) return false;
      const {id, mode, turn, message} = waiting;
      return save(pending, {entries: [...pendingRows(), {id, mode, turn, message,
        owner: binding.owner, scope: row.scope, sequence: row.sequence,
        ...(waiting.dropRequested && {dropRequested: true})}]});
    };
    const requestReceipt = async (request, fromRead = false) => {
      const since = observation;
      return {...await request(), since, fromRead};
    };
    // A receipt sequence identifies a row. A plain Send can move from issue
    // back to queued after verified nonissue. Only a scoped read with no
    // intervening observation of this row can establish that transition.
    const reconcileReceipt = (binding, receipt, scope, expected) => {
      if (receipt.scope !== scope || binding.admission.scope && binding.admission.scope !== scope) return null;
      const {id} = receipt;
      const waiting = waitingFor(binding, id), saved = savedPending(id), refusal = savedRefusal(binding, id);
      const local = waiting || echoes.get(id);
      const previous = statuses.get(id);
      if (expected && !matchesReceipt(expected, receipt) || local && !matchesReceipt(local, receipt) ||
          saved && (!inInbox(saved, binding, scope) || !matchesReceipt(saved, receipt)) ||
          refusal?.scope && (!inInbox(refusal, binding, scope) || !matchesReceipt(refusal, receipt) || receipt.state !== "not_sent") ||
          previous && (previous.sequence !== receipt.sequence || previous.mode !== undefined &&
            receipt.mode !== undefined && previous.mode !== receipt.mode || previous.event && receipt.event &&
              (previous.event.id !== receipt.event.id || previous.event.turn !== receipt.event.turn))) return null;
      binding.admission.scope = scope;
      const plain = receipt.mode === "send";
      const stale = plain && !terminal(receipt) && previous?.observed > receipt.since;
      const preserve = stale || (expected || saved || local) && (terminal(previous) ||
        (!plain || !receipt.fromRead) && (previous && previous.state !== "queued" && receipt.state === "queued" ||
          ["pending", "unknown"].includes(previous?.state) && receipt.state === "dispatching"));
      const row = preserve || receipt === previous ? previous : {...receipt, observed: ++observation};
      if ((saved || waiting?.mode) && !echoes.has(id)) echoes.set(id, echo(saved || waiting, binding));
      statuses.set(id, row);
      const persisted = saved || waiting?.mode ? settleText(binding, waiting, saved, row) :
        !waiting || row.state !== "not_sent" || retainRefusal(binding, waiting);
      if (persisted && submitting?.id === id && !(waiting?.dropRequested && row.state === "queued")) submitting.prove();
      return {row, persisted};
    };
    const following = row => row.mode === "send" && ["queued", "dispatching", "pending"].includes(row.state);
    const nextFollow = binding => {
      let next;
      // The collection includes every live row. Look up an omitted saved
      // receipt once on return via the existing single passive slot.
      for (const row of pendingRows()) {
        if (inInbox(row, binding) && omitted.has(row.id) && !lookedUp.has(row.id) &&
            !conflictingReceipts.has(row.id) && !withdrawals.has(row.id) &&
            (!next || row.sequence < next.sequence)) next = row;
      }
      if (next) return next;
      for (const row of statuses.values()) {
        if (following(row) && ownsEcho(binding, row.id) && !withdrawals.has(row.id) &&
            (!next || row.sequence < next.sequence)) next = row;
      }
      return next;
    };
    const scheduleFollow = () => {
      clearTimeout(followTimer);
      followTimer = null;
      const binding = access();
      if (!sameBinding(binding, statusBinding) || !online() || denied || statusRead || followRead) return;
      const next = nextFollow(binding);
      if (!next) { followCheck = null; return; }
      if (followCheck?.id !== next.id) followCheck = {id: next.id, delay: 1000, due: Date.now() + 1000};
      const check = followCheck, started = epoch;
      followTimer = setTimeout(async () => {
        followTimer = null;
        if (!authorized(binding, started) || statusRead || followRead ||
            nextFollow(binding) !== next) { scheduleFollow(); return; }
        const read = new AbortController();
        followRead = {controller: read, targeted: next.mode !== "send"};
        try {
          const receipt = await requestReceipt(() => api.lookup(binding, next.id, read.signal), true);
          if (!read.signal.aborted && authorized(binding, started) && !withdrawals.has(next.id)) {
            if (next.mode !== "send") lookedUp.add(next.id);
            accept(binding, receipt, next);
          }
        } catch (error) {
          if (!read.signal.aborted && authorized(binding, started)) {
            if (next.mode !== "send") lookedUp.add(next.id);
            if (accessDenied(error)) failAccess(binding, started, error);
          }
        } finally {
          followRead = null;
          if (followCheck === check) {
            check.delay = deliveryDelay(check);
            check.due = Date.now() + check.delay;
          }
          scheduleFollow();
        }
      }, Math.max(0, check.due - Date.now()));
    };
    const observeReceipts = (binding, rows) => {
      changed(); // A published History anchor can consume the echo here.
      for (const row of rows) {
        if (following(row) || !ownsEcho(binding, row.id)) continue;
        delete echoes.get(row.id).binding;
        if (row.state === "sent" && row.mode === "send" && row.event) onSent(row.event);
      }
      scheduleFollow();
    };
    const accept = (binding, receipt, expected) => {
      const result = reconcileReceipt(binding, receipt, receipt.scope, expected);
      if (result) observeReceipts(binding, [result.row]);
      return result;
    };
    const accessDenied = error => [401, 403, 404].includes(error.status) && !api.missing(error);
    const failAccess = (binding, started, error) => {
      if (!current(binding, started)) return;
      const hadWithdrawal = withdrawalAdmission !== null;
      withdrawalAdmission = null;
      if (accessDenied(error)) {
        rememberDraft(draftText(), binding);
        fence();
        denied = true;
        statuses.clear();
        queueHandoffs.clear();
        echoes.clear();
        if (error.status === 404 && error.code === "conversation_scope_retired") onRetired?.();
        changed();
      } else if (hadWithdrawal) {
        changed();
      }
    };
    const deferredAdmission = entry => entry?.deferred && !entry.dropRequested &&
      !matchesReceipt(entry, statuses.get(entry.id));
    const expiredDeferredSteer = entry => entry?.mode === "steer" && deferredAdmission(entry) &&
      !statuses.has(entry.id) && endedSteer(entry);
    const validateWaiting = entry => entry.state === "waiting" && !entry.attachmentIds.length &&
        entry.action === (entry.mode === "queue" ? "queue" : "send") &&
        (entry.mode === "steer" ? validTurn(entry.turn) :
          (entry.mode === undefined || entry.mode === "queue") && entry.turn === undefined) &&
        entry.message && !entry.message.startsWith("/") && validText(entry.message) === entry.message &&
        validDropIntent(entry) &&
        (entry.deferred === undefined || entry.deferred === true) &&
        Number.isSafeInteger(entry.generation) && entry.generation > 0 && api.validSelection(deliverySelection(entry)) &&
        (entry.mode === undefined ? entry.offer === undefined : entry.selection === undefined) && validID(entry.id);
    let legacyEntries;
    try { legacyEntries = readMessageDispatchOrder(storage, legacyKey, "codex", limit, true, validateWaiting).entries; }
    catch (_) { legacyEntries = null; }
    const foreign = new Set((legacyEntries || []).filter(entry => entry[protectedWaitingOwner] !== owner).map(entry => entry.id));
    let usingLegacy = Boolean(legacyEntries?.some(entry => entry[protectedWaitingOwner] === owner));
    const readyStorage = () => retained.value && legacyRefusals.value && pending.value && draft.value && legacyEntries && dispatch.available;
    const head = binding => binding && dispatch.entries.find(entry => currentEntry(binding, entry));
    const openDispatch = orderKey => createMessageDispatch({
      storage, key: orderKey, validateWaiting,
      keepWaitingPosition: usingLegacy,
      selectWaitingIndex: usingLegacy ? entries => entries.findIndex(entry => entry[protectedWaitingOwner] === owner) : undefined,
      canDispatch: entry => {
        const binding = selected();
        if (!canMutate() || !readyStorage() || !binding || !online() || denied || !currentEntry(binding, entry) ||
            withdrawals.has(entry.id) || conflictingReceipts.has(entry.id)) return false;
        return !deferredAdmission(entry) || !earlierLegacy();
      },
      // Reuse the saved FIFO head, retiring it only once the portal proves custody.
      promote: (entry, removeWaiting) => ({entry, removeWaiting}),
      send: async ({entry, removeWaiting}) => {
        const binding = selected(), started = epoch, {id} = entry;
        if (!canMutate() || !binding || !currentEntry(binding, entry) || withdrawals.has(id)) return;
        const saved = savedRefusal(binding, id);
        // An interrupted refusal transfer can leave both exact copies.
        const acknowledged = savedPending(id);
        if (saved || acknowledged && !entry.dropRequested) {
          if (saved && (saved.message !== entry.message || saved.scope && !inInbox(saved, binding))) return;
          if (acknowledged && (!inInbox(acknowledged, binding) || acknowledged.mode !== entry.mode ||
              acknowledged.turn !== entry.turn || acknowledged.message !== entry.message)) return;
          if (saved && acknowledged && (saved.sequence !== acknowledged.sequence ||
              !save(pending, {entries: pendingRows().filter(row => row !== acknowledged)}))) return;
          fresh.delete(id);
          removeWaiting();
          return;
        }
        // Only a positively never-issued Steer can expire from Activity.
        const waiting = head(binding);
        if (waiting?.id === id && !earlierLegacy() && expiredDeferredSteer(waiting) && !savedPending(id)) {
          if (retainRefusal(binding, waiting)) {
            fresh.delete(id);
            removeWaiting();
          }
          return;
        }
        const mode = deliveryMode(entry);
        const first = mode === "send" ? fresh.delete(id) : fresh.has(id);
        let receipt = statuses.get(id), freshEnqueue = false, releaseWaiting = false, withdrawal;
        if (!echoes.has(id)) echoes.set(id, echo(entry, binding));
        const observed = new Promise(prove => { submitting = {id, prove}; });
        const wait = request => Promise.race([request, observed]);
        const live = () => authorized(binding, started) && canMutate() &&
          (!withdrawals.has(id) || withdrawals.get(id) === withdrawal);
        try {
          if (!receipt && (!first || entry.dropRequested || savedPending(id))) {
            try { receipt = await wait(requestReceipt(() => api.lookup(binding, id), true)); }
            catch (error) { if (!api.missing(error)) throw error; }
            receipt ||= statuses.get(id);
            if (!live()) return;
            if (receipt) {
              const result = accept(binding, receipt, entry);
              if (!result?.persisted) return;
              receipt = result.row;
            }
          }
          if (!live()) return;
          if (entry.dropRequested && (!receipt || receipt.state === "queued")) {
            withdrawal = startWithdrawal(binding, started, id);
            if (!withdrawal) return;
            receipt = await wait(withdrawal.reply) || statuses.get(id);
          } else if (!entry.dropRequested && !receipt) {
            const currentBinding = access(), currentWaiting = head(currentBinding);
            if (currentWaiting?.id !== id || currentWaiting.dropRequested || savedPending(id) ||
                entry.deferred && earlierLegacy() || conflictingReceipts.has(id)) return;
            const matching = sameSelection(currentBinding, entry);
            freshEnqueue = first && matching;
            if (mode === "send") {
              if (!currentBinding?.selection || !freshEnqueue && !canWithdraw(currentBinding)) return;
            } else if (!matching || !first && !entry.deferred) return;
            // Publish uncertainty before a targeted POST. Reload can only
            // recover that ID, even when the previous offer is still visible.
            if (entry.deferred) {
              try {
                if (!dispatch.updateWaiting(id, ({deferred, ...waiting}) => waiting)) return;
              } catch (_) { storageFailure(); return; }
            }
            fresh.delete(id);
            receipt = await wait(requestReceipt(() => api.admit(binding, entry))) || statuses.get(id);
          }
          if (!live() || !entry.dropRequested && head(binding)?.dropRequested) return;
          const result = receipt && accept(binding, receipt, entry);
          if (!result?.persisted || entry.dropRequested && result.row.state === "queued") return;
          releaseWaiting = true;
        } catch (error) {
          if (!live()) return;
          if (freshEnqueue && !statuses.has(id) && sameSelection(access(), entry) && api.refused(error)) {
            if (!onRefused(entry) && !retainRefusal(binding, entry)) return;
            echoes.delete(id);
            releaseWaiting = true;
          } else failAccess(binding, started, error);
        } finally {
          submitting = null;
          changed();
        }
        if (releaseWaiting && live()) {
          fresh.delete(id);
          removeWaiting();
        }
      },
      failed: storageFailure,
      changed,
    });
    let dispatch = openDispatch(usingLegacy ? legacyKey : key);
    if (!readyStorage()) storageFailure();
    const drain = async () => {
        if (draining || !canMutate()) return;
      draining = true;
      try {
        // A held head waits for the next visible refresh. The next matching
        // legacy row keeps its original position among the inert old rows.
        let waiting = head(access());
        while (waiting && access()) {
          await dispatch.drain();
          if (usingLegacy && dispatch.available && !head(access()) && access()) {
            usingLegacy = false;
            dispatch = openDispatch(key);
            if (!dispatch.available) storageFailure();
            changed();
          }
          const next = head(access());
          if (next?.id === waiting.id) break;
          waiting = next;
        }
      } finally { draining = false; }
    };
    const rememberDraft = (text, binding = selected()) => {
      if (binding && sameBinding(binding, statusBinding) && !denied && draft.value && text !== draft.value.text &&
          validDraft(text)) save(draft, {owner: binding.owner, text});
    };
    const startWithdrawal = (binding, started, id, observe = receipt => receipt) => {
      const target = dropTarget(binding, id);
      if (!target || !authorized(binding, started)) return null;
      const {waiting, row, saved} = target;
      const withdrawal = {};
      withdrawals.set(id, withdrawal);
      if (followCheck?.id === id) stopFollow();
      // Keep the owner until HTTP settles, even if a collection already
      // proves the outcome and the waiting FIFO can advance.
      withdrawal.reply = (async () => {
        if (waiting) {
          try {
            if (!dispatch.updateWaiting(id, entry => entry.dropRequested ? entry : {...entry, dropRequested: true})) return;
          } catch (_) { storageFailure(); return; }
        }
        if (saved) {
          if (!markPendingDrop(saved)) return;
          attemptedPendingDrops.add(savedPending(id));
        }
        changed();
        if (!authorized(binding, started) || !canWithdraw(binding)) return;
        const receipt = await requestReceipt(() => api.drop(binding, id));
        if (authorized(binding, started)) return observe(receipt, saved || waiting || row);
      })().catch(error => {
        // A collection may already have released the FIFO, but only
        // the HTTP settlement observes a late publication denial.
        if (accessDenied(error)) failAccess(binding, started, error);
        else throw error;
      }).finally(() => {
        if (withdrawals.get(id) === withdrawal) withdrawals.delete(id);
        changed();
        scheduleFollow();
      });
      return withdrawal;
    };
    const drop = async id => {
      const binding = selected(), started = epoch;
      const withdrawal = startWithdrawal(binding, started, id,
        (receipt, expected) => accept(binding, receipt, expected));
      if (!withdrawal) return;
      try {
        await withdrawal.reply;
      } catch (error) {
        failAccess(binding, started, error);
      } finally {
        if (authorized(binding, started)) void drain();
      }
    };
    const unresolvedIDs = () => new Set([
      ...dispatch.entries.filter(entry => entry[protectedWaitingOwner] === owner).map(entry => entry.id),
      ...pendingRows().map(entry => entry.id),
      ...[...echoes.keys()].filter(id => !terminal(statuses.get(id))),
    ]);
    return {
      get size() { return unresolvedIDs().size; },
      holdsComposer(resumingLegacy = false) {
        const binding = selected();
        return Boolean(binding && (denied || dispatch.entries.some(entry => currentEntry(binding, entry) &&
          (!resumingLegacy || !entry.deferred)) ||
          [...statuses.values()].some(row => !terminal(row))));
      },
      usesMode(mode) { return Boolean(selected() && modes.includes(mode)); },
      canCapture(binding, entry) {
        return Boolean(canMutate() && readyStorage() && !usingLegacy && selected() && !denied && sameSelection(binding, entry));
      },
      restoredDraft() {
        const binding = selected();
        if (!binding || !readyStorage() || denied) return;
        return draft.value.text ?? [retained.value.draft, legacyRefusals.value.draft]
          .find(value => value?.owner === binding.owner)?.text;
      },
      rememberDraft,
      capture(binding, entry) {
        const waiting = {...entry, action: entry.mode === "queue" ? "queue" : "send",
          ...(entry.mode !== undefined || earlierLegacy() ? {deferred: true} : {}), [protectedWaitingOwner]: binding.owner};
        if (!canMutate() || usingLegacy || denied || !sameScope(binding) || !sameSelection(binding, entry) ||
            unresolvedIDs().size >= limit || !dispatch.capture(waiting)) return false;
        echoes.set(entry.id, echo(waiting, binding));
        fresh.add(entry.id);
        return true;
      },
      drain,
      resumeDeferred() {
        if (draining) return;
        const binding = selected(), waiting = head(binding);
        if (!deferredAdmission(waiting) || earlierLegacy() ||
            !sameSelection(binding, waiting) && !expiredDeferredSteer(waiting)) return;
        void drain();
      },
      pause: fence,
      refresh(signal, passive) {
        const binding = selected();
        if (!binding || statusRead) return;
        stopFollow(true);
        const started = epoch, since = observation, priorPending = pendingRows(), observed = [];
        const read = new AbortController();
        const currentSignal = AbortSignal.any([signal, read.signal]);
        statusRead = read;
        void api.list(binding, currentSignal).then(({rows, selection, scope, modes: advertised}) => {
          if (currentSignal.aborted || !current(binding, started) || !online() ||
              binding.admission.scope && binding.admission.scope !== scope) return;
          binding.admission.scope = scope;
          binding.admission.selection = selection;
          denied = false;
          modes = advertised;
          withdrawalAdmission = binding.admission;
          const listed = new Set(rows.map(row => row.id));
          omitted = new Set(priorPending.filter(row => inInbox(row, binding) && !listed.has(row.id)).map(row => row.id));
          conflictingReceipts = new Set();
          for (const row of rows) {
            const result = reconcileReceipt(binding, {...row, since, fromRead: true}, scope);
            if (result) {
              lookedUp.delete(row.id);
              observed.push(result.row);
            } else conflictingReceipts.add(row.id);
          }
          for (const [id, row] of statuses) {
            if (listed.has(id) || savedPending(id) || waitingFor(binding, id) ||
                echoes.has(id) && !["withdrawn", "not_sent"].includes(row.state)) continue;
            statuses.delete(id);
            if (terminal(row)) echoes.delete(id);
          }
          for (const id of queueHandoffs) if (!statuses.has(id)) queueHandoffs.delete(id);
          observeReceipts(binding, observed);
        }).catch(error => {
          if (!currentSignal.aborted) failAccess(binding, started, error);
        }).finally(() => {
          if (statusRead === read) statusRead = null;
          scheduleFollow();
          if (!passive && !currentSignal.aborted && authorized(binding, started)) {
            resumePendingDrop(binding, observed);
            void drain();
          }
        });
      },
      rows(handedOff) {
        const binding = selected();
        if (!binding || denied) return [];
        const retainedRows = new Map(refusalRows().filter(row => row.owner === binding.owner &&
          (row.scope === undefined || inInbox(row, binding))).map(row => [row.id, row]));
        const rows = [...statuses.values()].sort((a, b) => a.sequence < b.sequence ? -1 : a.sequence > b.sequence ? 1 : 0);
        const displayed = rows.filter(row => {
          if (!queueHandoffs.has(row.id) && !handedOff(row)) return true;
          if (row.mode === "queue") queueHandoffs.add(row.id);
          echoes.delete(row.id);
          return false;
        }).map(row => {
          const saved = savedPending(row.id);
          const echo = echoes.get(row.id);
          const message = row.state === "not_sent" && retainedRows.has(row.id) ? retainedRows.get(row.id).message :
            saved && inInbox(saved, binding) && matchesReceipt(saved, row) ? saved.message :
            echo?.owner === binding.owner ? echo.text : "";
          retainedRows.delete(row.id);
          const withdrawing = saved?.dropRequested && inInbox(saved, binding) && row.state === "queued";
          return {...row, ...(withdrawing && {state: "withdrawal_unconfirmed"}),
            requestedMode: row.mode,
            confirmedMode: protectedEventMode(row.event?.kind),
            droppable: row.droppable && !foreign.has(row.id), message, dropping: withdrawals.has(row.id)};
        });
        for (const entry of dispatch.entries) {
          if (!currentEntry(binding, entry) || statuses.has(entry.id) || retainedRows.has(entry.id)) continue;
          const state = entry.dropRequested ? "withdrawal_unconfirmed" :
            submitting?.id === entry.id ? "submitting" :
            entry.deferred ? "waiting" : fresh.has(entry.id) ? "submitting" : "unconfirmed";
          displayed.push({id: entry.id, state, mode: deliveryMode(entry), requestedMode: deliveryMode(entry), droppable: true, dropping: withdrawals.has(entry.id),
            message: entry.mode !== undefined || echoes.get(entry.id)?.owner === binding.owner ? entry.message : ""});
        }
        for (const row of pendingRows()) {
          if (inInbox(row, binding) && !statuses.has(row.id) && !retainedRows.has(row.id) && !waitingFor(binding, row.id)) {
            displayed.push({id: row.id, state: row.dropRequested ? "withdrawal_unconfirmed" : "unknown",
              requestedMode: row.mode, message: row.message});
          }
        }
        for (const row of retainedRows.values()) {
          displayed.push({id: row.id, state: "not_sent", message: row.message,
            requestedMode: row.scope === undefined ? messageMode(row.requestedMode) : row.mode});
        }
        return displayed;
      },
      drop,
      canDrop: id => Boolean(dropTarget(selected(), id)),
    };
  };
  const mountProtectedDirectComposer = ({page, browser, client, assets, key, currentScope, ownsScope = currentScope, getScope = () => page.body?.dataset.conversationScope, canRenew = () => false, hasNewest = () => true, hasFreshNewest = hasNewest, frontier, ordinaryFrontier, composerOffers, consume, refresh, presentPending, holdPreview, historyDisplayOnly = () => false, selectedTarget = () => true, paintLocal = () => false, uploadClient, memberDirect = false, onRetired, deliveryAPI, deliveryAccess, deliveryDraftAccess, onDeliverySent}) => {
    const form = page.getElementById("message-form");
    const textarea = form?.elements.message;
    const send = page.getElementById("message-send");
    const queue = page.getElementById("message-queue");
    const check = page.getElementById("message-check-delivery");
    const notice = page.getElementById("message-submission-status");
    if ((!client.message && !memberDirect) || !check || !notice || (form && (!textarea || !send))) return null;
    const maxBytes = Number(textarea?.maxLength ?? check.dataset.maxMessageBytes);
    const storageError = "Browser storage is unavailable; messages cannot be submitted safely.";
    const unknown = "Message delivery could not be confirmed.";
    const dropped = "Dropped from this tab. The message may still arrive if it was already submitted.";
    const limit = 20;
    const capacity = `Up to ${limit} messages can wait in this tab. Resolve the first message before sending more.`;
    const validText = text => typeof text === "string" && new TextEncoder().encode(text).length <= maxBytes;
    const validFiles = ids => ids === undefined || Array.isArray(ids) && ids.length <= 50 &&
      ids.every(id => typeof id === "string" && /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(id)) && new Set(ids).size === ids.length;
    const freshText = draft => {
      // Use the shared decoder's whitespace set before checking the native
      // plain-text rule. Keep saved attempts eligible for exact lookup.
      const text = draft.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
      return validText(text) && !/[\u0000\uD800-\uDFFF]/u.test(text) &&
        (!text.startsWith("/") || text.startsWith("//")) ? text : null;
    };
    const submissions = createReadScope();
    let storage;
    try { storage = browser.sessionStorage; } catch (_) {}
    const leadKey = key;
    const token = value => typeof value === "string" && /^[0-9a-f]{64}$/.test(value);
    const binding = () => page.querySelector?.('meta[name="protected-conversation-binding"]');
    const owner = binding()?.content;
    const admittedOwner = () => token(owner) && binding()?.content === owner ? owner : "";
    const matchesOwner = saved => !saved || saved === admittedOwner();
    const navigationType = !browser.opener && browser.performance?.getEntriesByType("navigation")[0]?.type;
    const reloadedTab = navigationType === "reload";
    const returnedTab = navigationType === "navigate" || navigationType === "back_forward";
    const turnID = value => /^[0-9a-f]{32}$/.test(value || "");
    const plainAttempt = value => !value.action && !value.plan && !value.ordinary && !value.attachmentIds?.length &&
      (value.delivery === "steer" ? turnID(value.turn) : !value.delivery && !value.turn) && Boolean(value.message) &&
      !value.message.startsWith("/") && freshText(value.message) === value.message;
    const offerRef = ({selection, delivery, turn}) => ({selection, ...(delivery ? {delivery, turn} : {})});
    const sameOffer = (a, b) => a.selection === b.selection && a.delivery === b.delivery && a.turn === b.turn;
    const validPreviousOffers = offers => offers === undefined || Array.isArray(offers) && offers.length > 0 &&
      offers.length <= limit && offers.every(offer => offer && token(offer.selection) &&
        Object.keys(offer).every(field => ["selection", "delivery", "turn"].includes(field)) &&
        (offer.delivery === "steer" ? turnID(offer.turn) : offer.delivery === undefined && offer.turn === undefined)) &&
      offers.every((offer, index) => !offers.slice(0, index).some(prior => sameOffer(prior, offer)));
    const attemptFields = new Set(["id", "message", "selection", "owner", "previousOffers", "unbound", "ordinary", "ordinaryAfter",
      "plan", "action", "delivery", "turn", "attachmentIds"]);
    const decode = (target, value) => {
      if (!token(value?.selection) || !validText(value?.message) || !validFiles(value.attachmentIds) ||
          Object.keys(value).some(field => !attemptFields.has(field))) return null;
      if (target !== leadKey && (value.owner || value.plan || value.action || value.delivery || value.turn ||
          value.ordinary || value.attachmentIds?.length || freshText(value.message) !== value.message ||
          !value.message || value.message.startsWith("/") && !value.message.startsWith("//"))) return null;
      if (value.turn !== undefined && value.delivery !== "steer") return null;
      if (value.unbound !== undefined && (value.unbound !== true || target !== leadKey ||
          !token(value.owner) || value.delivery !== "steer" || !plainAttempt(value))) return null;
      if ((value.owner !== undefined || value.previousOffers !== undefined) &&
          (target !== leadKey || !plainAttempt(value) || !token(value.owner) || !validPreviousOffers(value.previousOffers) ||
            value.previousOffers?.some(offer => sameOffer(offer, value)))) return null;
      if (value.ordinary !== undefined || value.ordinaryAfter !== undefined) {
        return target === leadKey && value.ordinary === true &&
          typeof value.ordinaryAfter === "string" && /^(0|[1-9][0-9]{0,18})$/.test(value.ordinaryAfter) &&
          !value.plan && !value.action && !value.delivery && !value.turn && !value.attachmentIds?.length &&
          freshText(value.message) === value.message && value.message && !value.message.startsWith("/") ? value : null;
      }
      if (value.plan) {
        return !value.action && !value.delivery && !value.attachmentIds?.length &&
          Object.keys(value.plan).every(field => field === "turn" || field === "digest") &&
          value.message === "Implement the plan." && turnID(value.plan.turn) && token(value.plan.digest) ? value : null;
      }
      if (value.action) {
        return !value.delivery && !value.attachmentIds?.length &&
          (value.action === "edit" && value.message || value.action === "withdraw" && value.message === "") ? value : null;
      }
      if (value.delivery) {
        return !value.attachmentIds?.length && value.message &&
          (value.delivery === "followUp" || value.delivery === "steer" && turnID(value.turn)) ? value : null;
      }
      return value.message || value.attachmentIds?.length ? value : null;
    };
    const inputKind = (original, ordinaryEvent) => ordinaryEvent ||
      (original.delivery === "steer" ? "steering_added" : original.delivery === "followUp" ? "future_turn_queued" : "input_received");
    const inputAnchor = (id, kind) => {
      const parts = typeof id === "string" && /^event\/([1-9][0-9]{0,18})\/(input_received|steering_added|future_turn_queued)$/.exec(id);
      return parts && parts[2] === kind && validEventSequence(parts[1]) ? {id, sequence: parts[1], kind} : null;
    };
    const decodeAccepted = (key, id, value) => {
      const original = decode(key, value?.original);
      const received = value?.receivedOffer;
      if (!original || original.id !== id || original.action || original.plan ||
          received !== undefined && (!received || !original.previousOffers?.some(offer => sameOffer(offer, received))) ||
          !(original.ordinary ? ordinarySendEvents.has(value.kind) : value.kind === inputKind(received || original)) ||
          (value.displayText !== undefined && (typeof value.displayText !== "string" || value.displayText.length > maxBytes))) return null;
      const anchor = inputAnchor(value.anchor?.id, value.kind);
      if (value.anchor !== null && !anchor) return null;
      return {...value, original, anchor};
    };
    const drafts = new Map();
    const targetStates = new Map();
    let target, active = null, uploads = null, blocked = false, inbox;
    let deliveryCheckTimer = null, nextDeliveryCheckAt = 0;
    const online = () => browser.navigator?.onLine !== false;
    const cancelDeliveryCheck = () => { clearTimeout(deliveryCheckTimer); deliveryCheckTimer = null; };
    const canPreview = () => presentPending && target.key && currentScope() && ownsScope();
    const inputReady = () => hasNewest() && (!canPreview() || target.cut !== null);
    const show = (message, warning = Boolean(message)) => renderComposerStatus(notice, message, warning);
    const failStorage = () => { blocked = target.blocked = true; show(storageError); };
    const same = (left, right) => JSON.stringify(left) === JSON.stringify(right);
    const matchesWaiting = (entry, original) => entry.message === original.message &&
      (entry.ordinary === true) === (original.ordinary === true) &&
      !original.plan && !original.action && !original.attachmentIds?.length &&
      (original.unbound ? !entry.delivery && !entry.turn && entry[protectedWaitingOwner] === original.owner &&
        same(entry.previousOffers?.filter(offer => !sameOffer(offer, original)) || [], original.previousOffers || []) :
        entry.delivery === original.delivery && entry.turn === original.turn);
    const validWaiting = (entry, key) => entry.state === "waiting" &&
      Object.keys(entry).every(field => ["id", "action", "message", "state", "attachmentIds", "ordinary", "delivery", "turn", "previousOffers"].includes(field)) &&
      (entry.ordinary === undefined || entry.ordinary === true) &&
      /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(entry.id) &&
      Boolean(entry.message) && freshText(entry.message) === entry.message && !entry.attachmentIds.length &&
      (entry.action === "queue") === (entry.delivery === "followUp") &&
      (entry.delivery === "steer" ? turnID(entry.turn) : !entry.turn && (!entry.delivery || entry.delivery === "followUp")) &&
      (entry.previousOffers === undefined || key === leadKey && entry.action === "send" && !entry.ordinary &&
        !entry.message.startsWith("/") && validPreviousOffers(entry.previousOffers)) &&
      (!entry.ordinary || key === leadKey && !entry.delivery && !entry.message.startsWith("/"));
    const liveActions = () => {
      const offers = composerOffers?.() || {};
      const ordinary = ordinaryFrontier(), selection = frontier();
      if (ordinary && (offers.steer || offers.followUp)) return {send: null, queue: null};
      const send = offers.steer ? {delivery: "steer", turn: offers.turn, selection: offers.steer} :
        ordinary ? {ordinary: true, selection: ordinary} : selection ? {selection} : null;
      return {send, queue: !ordinary && offers.followUp ? {delivery: "followUp", selection: offers.followUp} : null};
    };
    const sameMode = (entry, offer) => entry.ordinary === offer.ordinary && entry.delivery === offer.delivery && entry.turn === offer.turn;
    const plainLead = entry => target.key === leadKey && entry.action === "send" && !entry.ordinary &&
      !entry.message.startsWith("/") && !entry.attachmentIds?.length;
    const lookupDenied = (state, original) => state.deliveryChecks.get(original.id)?.denied === true;
    const automaticAttempt = (state, original) => state.key === leadKey && plainAttempt(original) && admittedOwner() &&
      (canRenew() || state.deliveryChecks.get(original.id)?.renewal && lookupDenied(state, original)) &&
      (original.owner ? original.owner === owner :
        state.originalDRecovery === original.id && binding()?.hasAttribute("data-original-previous-primary")) &&
      (reloadedTab || state.ownedWaiting.has(original.id) || state.returnedDirect === original.id);
    const automaticHead = (state, attempts = state.attempts) => {
      const eligible = attempts?.filter(attempt => automaticAttempt(state, attempt));
      // Only one automatic issue can be outstanding. Storage keys cannot
      // recover order if several records independently claim that position.
      return eligible?.length === 1 ? eligible[0] : null;
    };
    const canLookup = (state, original) => Boolean(state.key &&
      (!browser.opener || state.issuedHere.has(original.id)) && (!original.owner || original.owner === admittedOwner()) &&
      (original.plan ? state.client?.implementPlan : original.action ? state.client?.mutateQueue : state.client?.message));
    const drivesLookup = (state, original) => canLookup(state, original) &&
      (automaticAttempt(state, original) && state.attempts?.some(entry => entry.id === original.id) ?
        automaticHead(state)?.id === original.id :
        admittedOwner() && token(getScope()) &&
        (reloadedTab || state.issuedHere.has(original.id) ||
          state.returnedDirect === original.id && state.previews.some(row => row.original === original)));
    const manualAttempt = (state, original) => canLookup(state, original) && !drivesLookup(state, original) &&
      !automaticAttempt(state, original) && !lookupDenied(state, original);
    const automaticWaiting = entry => {
      if (!canRenew() || !plainLead(entry) || !admittedOwner()) return false;
      const savedOwner = entry[protectedWaitingOwner];
      return savedOwner ? savedOwner === owner && (reloadedTab || target.ownedWaiting.has(entry.id)) :
        reloadedTab && !entry.delivery && binding()?.hasAttribute("data-original-previous-primary");
    };
    const eligibleWaiting = entry => (!entry.previousOffers || canRenew()) &&
      (target.fresh.has(entry.id) || automaticWaiting(entry));
    // A captured Steer keeps its exact turn even after a proved refusal.
    const canBindMode = entry => entry.delivery !== "steer" && target.gestures.has(entry.id) &&
      (target.renewal?.id !== entry.id || target.renewal.rebind);
    const unboundWaiting = entry => !entry.delivery && !entry.turn && automaticWaiting(entry);
    const wakeSteer = offer => offer.delivery === "steer" && turnID(offer.turn) && hasFreshNewest();
    const selectionFor = entry => {
      const offer = liveActions()[entry.action];
      if (!token(offer?.selection) ||
          (!sameMode(entry, offer) && !(unboundWaiting(entry) ? wakeSteer(offer) : canBindMode(entry) && !offer.ordinary)) ||
          entry.delivery !== "followUp" && !inputReady() ||
          target.renewal?.id === entry.id && (target.renewal.capped || Date.now() < target.renewal.notBefore ||
            !target.renewal.proved && target.renewal.selection === offer.selection)) return "";
      return offer.selection;
    };
    const supersededSteer = (entry, offer) => entry.delivery === "steer" && token(offer?.selection) &&
      (offer.delivery === "steer" ? entry.turn !== offer.turn : inputReady());
    const orderedWaiting = (state, entry, offer) => matchesOwner(entry[protectedWaitingOwner]) && !supersededSteer(entry, offer) &&
      (state.renewal?.id === entry.id ? !state.renewal.capped : eligibleWaiting(entry));
    const earlierLegacy = () => {
      if (!target || target.key !== leadKey) return false;
      if (active?.state === target || target.dispatch?.active ||
          target.attempts?.some(attempt => !attempt.action && !attempt.plan && !attempt.attachmentIds?.length &&
            canLookup(target, attempt) && (target.issuedHere.has(attempt.id) || drivesLookup(target, attempt)))) return true;
      const offer = liveActions().send;
      return target.dispatch?.entries.some(entry => orderedWaiting(target, entry, offer)) === true;
    };
    const load = state => {
      const legacy = state.legacy?.load(), issued = state.issued?.load(), accepted = state.delivered?.load();
      if (!legacy || !issued || !accepted || accepted.length > limit || issued.length > limit ||
          issued.some(entry => entry.id === legacy[0]?.id)) return null;
      const all = [...legacy, ...issued];
      const acceptedIDs = new Map(accepted.map(row => [row.id, row.original]));
      const overlap = all.filter(entry => acceptedIDs.has(entry.id));
      // A reload between saving acceptance and removing the old attempt keeps
      // the verified acceptance. Conflicting payloads are held for recovery.
      if (overlap.some(entry => !same(entry, acceptedIDs.get(entry.id)))) return null;
      return {legacy, overlap, accepted, attempts: all.filter(entry => !acceptedIDs.has(entry.id))};
    };
    const removeIssue = (state, legacy, id) => (legacy[0]?.id === id ? state.legacy : state.issued).remove(id);
    const outstanding = state => (state.attempts?.length || 0) + (state.dispatch?.entries.length || 0) +
      state.previews.filter(row => !row.failed).length;
    const prepare = (state, original) => {
      const saved = load(state);
      if (!saved || !same(saved.attempts, state.attempts) || saved.attempts.length + saved.accepted.length >= limit ||
          saved.attempts.some(entry => entry.id === original.id) || saved.accepted.some(row => row.id === original.id)) {
        throw new Error(storageError);
      }
      // Save the exact recovery request before removing its waiting entry.
      // The v163 singleton belongs to lookup until its original ID is settled.
      if (!state.issued.store(original)) throw new Error(storageError);
      state.attempts = load(state)?.attempts;
      if (!state.attempts?.some(entry => same(entry, original))) throw new Error(storageError);
      state.issuedHere.add(original.id);
    };
    const storeFor = (key, address) => assets.createDurableAttemptStore?.({storage, ...address,
      decode: (_id, value) => decode(key, value)});
    const openTarget = (key, client) => {
      const state = {key, client, cut: null, visible: new Map(), known: new Map(), visibleOrigins: new Map(), knownOrigins: new Map(),
        caption: "", queue: new Set(), previews: [], previewReadable: true, status: new Map(), fresh: new Set(),
        gestures: new Set(), ownedWaiting: new Set(), issuedHere: new Set(), deliveryChecks: new Map()};
      target = state;
      if (!key) { state.attempts = []; return state; }
      const prefix = `workspace-portal.protected-direct.${key}`;
      state.legacy = storeFor(key, {key: prefix});
      state.issued = storeFor(key, {prefix: `${prefix}.unresolved.`});
      state.delivered = assets.createDurableAttemptStore?.({storage, prefix: `${prefix}.accepted.`,
        decode: (id, value) => decodeAccepted(key, id, value)});
      const saved = load(state);
      state.attempts = saved?.attempts;
      state.previews = saved?.accepted || [];
      if (!saved) return null;
      const [legacyOriginal] = saved.attempts;
      if (key === leadKey && (reloadedTab || returnedTab) && saved.attempts.length === 1 && !legacyOriginal.owner &&
          !legacyOriginal.delivery && plainAttempt(legacyOriginal) && binding()?.hasAttribute("data-original-previous-primary")) {
        state.originalDRecovery = legacyOriginal.id;
      }
      if (key === leadKey && returnedTab && admittedOwner()) {
        const plain = saved.attempts.filter(plainAttempt);
        const [original] = plain;
        // The returned head can check its receipt without inheriting a gesture.
        if (plain.length === 1 && (original.owner === owner || original.id === state.originalDRecovery) &&
            (!original.delivery || original.unbound && original.previousOffers?.some(offer => !offer.delivery))) {
          state.returnedDirect = original.id;
        }
      }
      state.dispatch = createMessageDispatch({storage, key: `${prefix}.order`, validateWaiting: entry => validWaiting(entry, key),
        selectWaitingIndex(entries) {
          const offer = liveActions().send;
          // A current capture with a temporarily missing offer or a pending
          // renewal still owns its place. Only inert or superseded rows yield.
          return entries.findIndex(entry => orderedWaiting(state, entry, offer));
        },
        canDispatch: entry => form && target === state && !blocked && !active &&
          !state.attempts?.some(attempt => automaticAttempt(state, attempt)) && canAct() && online() &&
          (!durableComposerMode(entry) || !inbox?.holdsComposer(true)) &&
          eligibleWaiting(entry) && Boolean(selectionFor(entry)),
        bindWaiting(entry) {
          const offer = liveActions()[entry.action];
          if (sameMode(entry, offer)) return entry;
          // Keep the waiting form unbound through promotion. Persist the
          // owner on a previously unmarked original-D row before issue.
          if (unboundWaiting(entry) && wakeSteer(offer)) {
            return entry[protectedWaitingOwner] ? entry : {...entry, [protectedWaitingOwner]: admittedOwner()};
          }
          const {delivery, turn, ...waiting} = entry;
          return {...waiting, ...(offer.delivery ? {delivery: offer.delivery, turn: offer.turn} : {})};
        },
        promote(entry, removeWaiting) {
          const {id, message, ordinary} = entry;
          const selection = selectionFor(entry);
          if (!selection || !canAct()) throw new Error(storageError);
          const offer = liveActions()[entry.action];
          const unbound = unboundWaiting(entry) && wakeSteer(offer);
          const {delivery, turn} = unbound ? offer : entry;
          const provedOwner = entry[protectedWaitingOwner];
          const previousOffers = entry.previousOffers?.filter(offer => !sameOffer(offer, {selection, delivery, turn}));
          const original = {id, message, selection, ...(delivery ? {delivery, ...(turn ? {turn} : {})} : {}),
            ...(provedOwner && provedOwner === admittedOwner() && (canRenew() || previousOffers?.length) ? {owner: provedOwner} : {}),
            ...(unbound ? {unbound: true} : {}),
            ...(previousOffers?.length ? {previousOffers} : {}),
            ...(ordinary ? {ordinary, ordinaryAfter: String(state.cut)} : {})};
          prepare(state, original);
          removeWaiting();
          state.fresh.delete(id);
          return original;
        },
        send: (original, restoreWaiting, waiting) => execute(state, original, false, restoreWaiting, draftGeneration, waiting),
        changed: () => { if (target === state) update(); },
        failed: () => { if (target === state) { failStorage(); state.attempts = load(state)?.attempts; } },
      });
      const waiting = state.dispatch.entries;
      if (!state.dispatch.available || outstanding(state) > limit + 1 ||
          waiting.some(entry => entry.previousOffers && !entry[protectedWaitingOwner])) return null;
      for (const [index, entry] of waiting.entries()) {
        const original = state.attempts.find(candidate => candidate.id === entry.id) ||
          saved.accepted.find(row => row.id === entry.id)?.original;
        if (!original) continue;
        if (index !== 0 || !matchesWaiting(entry, original)) return null;
        try { if (!state.dispatch.dropWaiting(entry.id)) return null; }
        catch (_) { return null; }
      }
      if (outstanding(state) > limit) return null;
      return state;
    };
    const matchesPreview = (preview, entry) => entry &&
      sameAttemptAttachments(preview.original.attachmentIds, entry.attachments?.map(file => file.id)) &&
      (!(preview.receivedOffer || preview.original).turn || !entry.turnId ||
        (preview.receivedOffer || preview.original).turn === entry.turnId);
    const previewEntry = (rows, origins, anchor) => rows.get(anchor?.id) ||
      (anchor?.kind === "future_turn_queued" ? origins.get(anchor.sequence) : undefined);
    const exactPreview = (state, preview) => preview.anchor &&
      (matchesPreview(preview, previewEntry(state.visible, state.visibleOrigins, preview.anchor)) ||
        preview.anchor.kind === "future_turn_queued" && state.queue.has(preview.anchor.sequence));
    const reconcile = () => {
      if (!canPreview() || !target.previewReadable || blocked) return false;
      let saved;
      const previous = target.previews;
      const next = previous.flatMap(row => {
        if (row.failed || !matchesOwner(row.original.owner)) return [row];
        const visible = exactPreview(target, row) && row.anchor.id !== target.caption &&
          !target.visible.get(row.anchor.id)?.[protectedProvisionalInput];
        const entry = previewEntry(target.known, target.knownOrigins, row.anchor);
        const text = matchesPreview(row, entry) ? (entry.text || "").slice(0, maxBytes) : row.displayText;
        const masked = text !== undefined && text !== (row.displayText ?? row.original.message);
        if (!visible && !masked) return [row];
        saved ??= load(target);
        const original = saved?.overlap.find(entry => entry.id === row.id);
        const current = saved?.accepted.find(record => record.id === row.id);
        const updated = masked ? {...row, displayText: text} : row;
        // Clear the original only when the exact handoff is visible. The accepted
        // copy remains recoverable if removal of either record is interrupted.
        if (blocked || !same(current, row) ||
            (visible && original && !removeIssue(target, saved.legacy, original.id)) ||
            !(visible ? target.delivered.remove(row.id) : target.delivered.store(updated))) {
          failStorage();
          return [row];
        }
        if (visible) {
          target.deliveryChecks.delete(row.id);
          target.issuedHere.delete(row.id);
        }
        return visible ? [] : [updated];
      });
      if (next.length !== previous.length || next.some((row, i) => row !== previous[i])) target.previews = next;
      return blocked || next.length !== previous.length;
    };
    const observeNewest = entries => {
      let cut = target.cut ?? 0n;
      for (const entry of entries) {
        const seq = /^event\/([1-9][0-9]{0,18})\/[a-z_]+$/.exec(entry.itemId)?.[1];
        if (validEventSequence(seq) && BigInt(seq) > cut) cut = BigInt(seq);
      }
      target.cut = cut;
      target.previewReadable = true;
    };
    const reconcileVisible = (rows, caption, known = rows) => {
      if (!target.attempts?.length && !target.previews.length && !deliveryAccess?.()) {
        target.visible.clear(); target.known.clear(); target.visibleOrigins.clear(); target.knownOrigins.clear();
        return;
      }
      const index = (source, origins) => {
        origins.clear();
        const entries = new Map();
        for (const {entry} of source) {
          if (entry.kind !== "userMessage") continue;
          entries.set(entry.itemId, entry);
          const origin = entry[protectedQueueOrigin];
          if (origin) origins.set(origin, origins.has(origin) ? null : entry);
        }
        return entries;
      };
      target.caption = caption?.itemId || "";
      target.visible = index(rows, target.visibleOrigins);
      target.known = index(known, target.knownOrigins);
      if (reconcile()) update(false);
      else renderPreviews();
    };
    const observeQueue = sequences => {
      if (target.key !== leadKey) return;
      target.queue = new Set(sequences);
      if (reconcile()) update(false);
      else renderPreviews();
    };
    const clearHistoryAnchors = () => {
      target.cut = null;
      target.caption = "";
      target.visible.clear();
      target.known.clear();
      target.visibleOrigins.clear(); target.knownOrigins.clear();
    };
    const clearPreviews = () => {
      clearHistoryAnchors();
      target.previewReadable = false;
      target.queue.clear();
      target.previews = target.previews.filter(row => !row.failed);
      renderPreviews();
    };
    const dropUnconfirmed = (state, original) => {
      if (target !== state || blocked || !canAct() ||
          active?.state === state && active.original.id === original.id && !active.retry) return;
      const saved = load(state);
      if (!saved || !same(saved.attempts.find(entry => entry.id === original.id), original)) {
        failStorage(); update(); return;
      }
      cancelDeliveryCheck();
      if (active?.state === state && active.original.id === original.id) { submissions.pause(); submissions.resume(); }
      if (!removeIssue(state, saved.legacy, original.id)) { failStorage(); update(); return; }
      state.attempts = saved.attempts.filter(entry => entry.id !== original.id);
      state.status.delete(original.id);
      state.gestures.delete(original.id);
      state.ownedWaiting.delete(original.id);
      if (state.renewal?.id === original.id) state.renewal = null;
      if (state.provedLookup?.id === original.id) state.provedLookup = null;
      state.deliveryChecks.delete(original.id);
      state.issuedHere.delete(original.id);
      show(dropped, false);
      update();
    };
    let renderedTarget, renderedRows = new Map();
    const renderPreviews = () => {
      const state = target;
      // Local paint can precede Newest. Action readiness stays with the current scope and History.
      const selected = !blocked && state.key && selectedTarget(state.key);
      const local = selected && state.previewReadable && paintLocal();
      const preview = selected && (canPreview() || local);
      const attempts = state.attempts || [], waiting = state.dispatch?.entries || [];
      const current = canAct();
      const hideCheck = Boolean(preview) || !receiptCandidates(state).some(original => manualAttempt(state, original));
      const disableCheck = blocked || Boolean(active || state.dispatch?.active) || !current;
      if (check.hidden !== hideCheck) check.hidden = hideCheck;
      if (check.disabled !== disableCheck) check.disabled = disableCheck;
      if (!presentPending) return;
      const hadDeliveries = [...renderedRows.keys()].some(id => id.startsWith("delivery:"));
      if (!deliveryAccess?.() && !hadDeliveries && !local && selected && renderedTarget === state && ownsScope() &&
          state.previewReadable && holdPreview?.()) return;
      if (renderedTarget !== state || !preview) renderedRows.clear();
      renderedTarget = state;
      const next = new Map();
      const deliveryIDs = [];
      const item = (entry, phase, label = "", controls = [], portalDelivery = false, modes = []) => {
        const files = entry.attachmentIds?.length || 0;
        const text = [entry.message, files ? `${files} ${files === 1 ? "file" : "files"}` : ""].filter(Boolean).join("\n");
        const id = portalDelivery ? `delivery:${entry.id}` : entry.id;
        if (portalDelivery) deliveryIDs.push(id);
        const previous = renderedRows.get(id);
        const signature = JSON.stringify([phase, label, text, controls.map(({name}) => name)]);
        const modeSignature = JSON.stringify(modes);
        const {row, text: body} = previous || queuedMessageRow(page, text);
        const mode = previous?.mode || page.createElement("div");
        if (previous?.modeSignature !== modeSignature) {
          mode.replaceChildren();
          appendMessageModes(page, mode, modes);
          mode.hidden = !modes.length;
        }
        if (portalDelivery) row.dataset.portalDelivery = "";
        if (row.dataset.receiptState !== phase) row.dataset.receiptState = phase;
        const configure = (action, {run, disabled, title = ""}) => {
          action.run = run;
          const {button} = action;
          if (button.disabled !== disabled) button.disabled = disabled;
          if (button.title !== title) button.title = title;
          return action;
        };
        if (previous?.signature === signature) {
          previous.actions.forEach((action, index) => configure(action, controls[index]));
          next.set(id, {...previous, modeSignature});
          return;
        }
        if (body.textContent !== text) body.textContent = text;
        const content = page.createElement("div");
        content.append(mode, body);
        if (label) {
          const progress = phase === "sending";
          const status = page.createElement(progress ? "small" : "div");
          status.className = "muted";
          status.textContent = label;
          if (progress) content.append(" ");
          content.append(status);
        }
        const actions = controls.map(control => {
          const action = {};
          action.button = queuedMessageControl(page, control.name, () => action.run());
          return configure(action, control);
        });
        row.replaceChildren(content, ...queuedMessageActions(page, actions.map(({button}) => button)));
        next.set(id, {row, text: body, mode, modeSignature, signature, actions});
      };
      const lookup = id => ({name: "Check delivery", disabled: check.disabled,
        run: () => { if (target === state) checkDelivery(id); }});
      if (preview) {
        const readable = state.previewReadable;
        for (const row of readable ? state.previews : []) {
          if (exactPreview(state, row) || !matchesOwner(row.original.owner)) continue;
          const controls = !row.failed && !row.anchor && manualAttempt(state, row.original) ? [lookup(row.id)] : [];
          item({...row.original, message: row.displayText ?? row.original.message},
            row.failed ? "failed" : "accepted", row.failed ? row.label : "", controls, false,
            messageModeText(protectedRequestedMode(row.original), protectedEventMode(row.kind)));
        }
        for (const original of attempts) {
          if (!matchesOwner(original.owner)) continue;
          const sending = active?.state === state && active.original.id === original.id;
          const driven = drivesLookup(state, original) && !lookupDenied(state, original);
          const denied = lookupDenied(state, original);
          if (!readable && !denied) continue;
          const modes = readable && !denied && !original.action && !original.plan ?
            messageModeText(protectedRequestedMode(original)) : [];
          if (sending && !active.retry) {
            if (!original.action && !original.plan) item(original, "sending", driven ? "Sending…" : "", [], false, modes);
          } else if (!manualAttempt(state, original)) {
            const visible = readable && canLookup(state, original) ? original : {...original, message: "", attachmentIds: []};
            const progress = historyDisplayOnly() ? (sending ? "Checking delivery…" : "") :
              driven ? "Sending…" : "";
            item(visible, progress ? "sending" : "unknown", progress || unknown, [{
              name: "Drop message", disabled: blocked || !current,
              title: "Stop sending from this tab. The message may still arrive if it was already submitted.",
              run: () => dropUnconfirmed(state, original),
            }], false, modes);
          } else item(original, sending ? "sending" : "unknown",
            sending ? "Checking delivery…" : state.status.get(original.id) || unknown, [lookup(original.id)], false, modes);
        }
        const attempted = new Set(attempts.map(({id}) => id));
        const offer = liveActions().send;
        for (const [index, entry] of (readable ? waiting : []).entries()) {
          if (attempted.has(entry.id) || !matchesOwner(entry[protectedWaitingOwner])) continue;
          const superseded = supersededSteer(entry, offer);
          const drop = {name: "Drop message", disabled: blocked || !current, run: () => {
            try {
              if (target === state && canAct() && !blocked && state.dispatch.dropWaiting(entry.id)) {
                state.fresh.delete(entry.id);
                state.gestures.delete(entry.id);
                state.ownedWaiting.delete(entry.id);
                if (entry.previousOffers) show(dropped, false);
              }
            } catch (_) { failStorage(); update(); }
          }};
          const controls = [drop];
          if (index === 0 && !eligibleWaiting(entry) && !plainLead(entry) && !superseded) {
            controls.unshift({name: "Resume sending", disabled: blocked || !current, run: () => {
              if (target !== state || !canAct() || blocked || state.dispatch.entries[0]?.id !== entry.id) return;
              state.fresh.add(entry.id);
              update();
            }});
          }
          item(entry, "waiting", superseded ? "Not sent. The original turn is no longer active." : "", controls, false,
            messageModeText(protectedRequestedMode(entry)));
        }
      }
      if (inbox && state.key === leadKey) {
        const handedOff = row => {
          if (row.state !== "sent" || !state.previewReadable || !row.event) return false;
          const anchor = inputAnchor(row.event.id, row.event.kind);
          if (!anchor) return false;
          const entry = previewEntry(state.known, state.knownOrigins, anchor);
          return entry?.kind === "userMessage" && !entry[protectedProvisionalInput] &&
              (!row.event.turn || !entry.turnId || row.event.turn === entry.turnId) ||
            anchor.kind === "future_turn_queued" && state.queue.has(anchor.sequence);
        };
        for (const row of inbox.rows(handedOff)) {
          // A textless completion still belongs to the receipt ledger.
          if (row.state === "sent" && !row.message && !row.dropping) continue;
          const label = deliveryAPI.label(row);
          const controls = row.droppable ? [{name: "Drop message", disabled: row.dropping || !inbox.canDrop(row.id),
            run: () => { if (target === state) void inbox.drop(row.id); }}] : [];
          item(row, row.state, label, controls, true,
            row.state === "withdrawn" && !row.requestedMode ? [] :
              messageModeText(row.requestedMode, row.confirmedMode));
        }
      }
      // Preserve capture order even when accepted receipts and unresolved
      // legacy attempts settle out of order. Portal receipts use server order.
      const order = new Set([...renderedRows.keys(), ...next.keys()].filter(id => !id.startsWith("delivery:")));
      for (const id of deliveryIDs) order.add(id);
      renderedRows = new Map([...order].filter(id => next.has(id)).map(id => [id, next.get(id)]));
      presentPending([...renderedRows.values()].map(({row}) => row));
    };
    let lastActions = {}, draftGeneration = 0, capturing = false;
    let restoredDeliveryDraft = false;
    // Same-seat display during an invalidation. Offer tokens and turns stay
    // in the existing capture and dispatch state.
    let steering = false, queueVisible = false;
    const clearActionMode = () => {
      steering = queueVisible = false;
    };
    const observeActionOffers = () => {
      const {send, queue} = liveActions();
      // Unlike invalidation, a verified offer read explicitly replaces the
      // previous capture offers, including a withdrawal.
      lastActions = {send, queue};
      steering = send?.delivery === "steer";
      queueVisible = Boolean(queue);
    };
    const canAct = () => !historyDisplayOnly() && currentScope() && ownsScope();
    const canCapture = (current = canAct(), full = outstanding(target) >= limit) =>
      form && current && !blocked && target.dispatch?.available && !full;
    const portalCapture = (text, offer, count) => {
      if (target.key !== leadKey) return null;
      const binding = deliveryAccess?.();
      if (!binding) return null;
      const plain = Boolean(text) && !text.startsWith("/") && !count;
      const mode = durableComposerMode(offer);
      if (mode) {
        if (!inbox?.usesMode(mode)) return null;
        // An older plain-only reader must hold a saved Composer head
        // rather than interpret its signed offer as a plain selector.
        return {binding, entry: {mode, offer: plain ? offer.selection : "", ...(mode === "steer" ? {turn: offer.turn} : {})}};
      }
      return plain && !steering ? {binding, entry: {selection: binding.selection}} : null;
    };
    const canCapturePortal = ({binding, entry}) => Boolean(deliverySelection(entry) && inbox && !blocked &&
      inbox.size < limit && inbox.canCapture(binding, entry));
    const resumeReservedDirect = (state, original) => {
      const offer = liveActions().send;
      if (!token(offer?.selection) || offer.delivery || offer.ordinary || !hasFreshNewest() || !inputReady()) return;
      const previousOffers = [offerRef(original), ...(original.previousOffers || [])].filter(prior => !sameOffer(prior, offer));
      if (previousOffers.length > limit) return;
      const saved = load(state);
      if (!saved || !same(automaticHead(state, saved.attempts), original)) { failStorage(); return; }
      const next = {id: original.id, message: original.message, selection: offer.selection, owner: admittedOwner(),
        ...(previousOffers.length ? {previousOffers} : {})};
      const store = saved.legacy[0]?.id === original.id ? state.legacy : state.issued;
      // Replace the same unresolved slot so a reload can only resume lookup.
      if (!store.store(next)) { failStorage(); return; }
      state.attempts = load(state)?.attempts;
      if (!state.attempts?.some(attempt => same(attempt, next))) { failStorage(); return; }
      cancelDeliveryCheck();
      state.deliveryChecks.delete(original.id);
      state.provedLookup = state.renewal = null;
      state.issuedHere.add(original.id);
      void execute(state, next, false, undefined, draftGeneration, undefined, {reservedDirect: true});
    };
    const restoreProvedHead = () => {
      const state = target, original = state.provedLookup;
      if (!form || !original || !canRenew() || !same(automaticHead(state), original) || lookupDenied(state, original)) return;
      if (state.renewal?.reservedDirect) { resumeReservedDirect(state, original); return; }
      // Retain every selector from which an earlier request could still win.
      // Once storage reaches its bound, keep checking those selectors.
      const previousOffers = [offerRef(original), ...(original.previousOffers || [])];
      const waiting = {id: original.id, action: "send", message: original.message, state: "waiting", attachmentIds: [],
        ...(original.delivery && !original.unbound ? {delivery: original.delivery, turn: original.turn} : {}),
        previousOffers, [protectedWaitingOwner]: owner};
      if (previousOffers.length > limit || !selectionFor(waiting)) return;
      const saved = load(state);
      if (!saved || !same(automaticHead(state, saved.attempts), original)) { failStorage(); return; }
      try {
        // A crash during this overlap still resumes exact lookup before any fresh send.
        state.dispatch.restoreWaiting(waiting);
        if (!removeIssue(state, saved.legacy, original.id)) throw new Error(storageError);
      } catch (_) { failStorage(); return; }
      cancelDeliveryCheck();
      state.deliveryChecks.delete(original.id);
      state.attempts = saved.attempts.filter(attempt => attempt.id !== original.id);
      state.provedLookup = null;
      state.fresh.add(original.id);
      state.ownedWaiting.add(original.id);
    };
    const receiptCandidates = state => [...(state.attempts || []),
      ...state.previews.filter(row => !row.failed && !row.anchor).map(row => row.original)];
    const scheduledReceipts = state => receiptCandidates(state).filter(original => drivesLookup(state, original));
    const deliveryReady = (state, original) => !lookupDenied(state, original) &&
      (state.returnedDirect !== original.id ||
        canRenew() && (state.issuedHere.has(original.id) || hasFreshNewest() && inputReady()));
    const activityActiveMs = assets.refreshPolicy?.activityActiveMs ?? 5000;
    const deliveryDelay = check => Math.min(activityActiveMs, 2 * check.delay);
    const scheduleDeliveryCheck = () => {
      const state = target;
      if (deliveryCheckTimer !== null || !online()) return;
      const candidates = scheduledReceipts(state).filter(original => deliveryReady(state, original));
      if (!candidates.length) return;
      const due = original => state.deliveryChecks.get(original.id)?.due ?? 0;
      const next = candidates.reduce((a, b) => due(a) <= due(b) ? a : b);
      deliveryCheckTimer = setTimeout(() => {
        deliveryCheckTimer = null;
        if (target !== state || blocked || active || state.dispatch?.active ||
            !canAct() || !online() || !scheduledReceipts(state).includes(next) ||
            !deliveryReady(state, next)) { update(); return; }
        // Give the qualified FIFO head its turn as soon as its backoff expires.
        const head = automaticHead(state);
        const renewal = canRenew() && head && deliveryReady(state, head) && due(head) <= Date.now();
        const original = renewal ? head : next;
        const check = state.deliveryChecks.get(original.id) || {id: original.id, due: 0, delay: 1000, index: 0};
        state.deliveryChecks.set(original.id, check);
        const accepted = state.previews.find(row => row.id === original.id);
        const offers = [offerRef(original), ...(original.previousOffers || [])];
        const offer = accepted?.receivedOffer || (renewal || original.previousOffers?.length ?
          offers[check.index++ % offers.length] : undefined);
        void execute(state, original, true, undefined, draftGeneration, undefined, {offer, check, renewal: Boolean(renewal)});
      }, Math.max(0, nextDeliveryCheckAt - Date.now(), due(next) - Date.now()));
    };
    const update = (drain = true) => {
      const sending = Boolean(active || target.dispatch?.active), current = canAct();
      if (inbox && textarea && target.key === leadKey && !restoredDeliveryDraft && deliveryAccess?.()) {
        restoredDeliveryDraft = true;
        if (!textarea.value) textarea.value = inbox.restoredDraft() ?? "";
      }
      if (drain && !capturing && !sending && !blocked && current && online()) restoreProvedHead();
      const unresolved = automaticHead(target);
      const buffering = sending || Boolean(unresolved);
      const offers = liveActions();
      if (offers.send || offers.queue) lastActions = offers;
      const captureOffers = buffering || target.dispatch?.entries.length ? lastActions : offers;
      const full = outstanding(target) >= limit;
      const space = canCapture(current, full);
      const portalHold = inbox?.holdsComposer();
      if (!blocked && form && current) {
        if (full && !notice.textContent) show(capacity);
        else if (!full && notice.textContent === capacity) show("");
      }
      if (send) {
        const text = freshText(textarea.value), count = uploads?.count() ?? 0;
        const candidate = captureOffers.send;
        const canQueue = space && text !== null;
        const portal = portalCapture(text, candidate, count);
        const portalQueue = captureOffers.queue && portalCapture(text, captureOffers.queue, count);
        const required = count === 0;
        if (textarea.required !== required) textarea.required = required;
        renderComposerActions(send, queue, {
          steering,
          sendEnabled: portal ? canCapturePortal(portal) :
            canQueue && Boolean(candidate) && (!portalHold || candidate.delivery !== "steer") && (buffering || inputReady()) &&
            (count ? !portalHold && !buffering && !target.dispatch.entries.length && !candidate.delivery && !candidate.ordinary && uploads.ready() :
              Boolean(text && (!candidate.ordinary || !text.startsWith("/")))),
          queueVisible,
          queueEnabled: portalQueue ? canCapturePortal(portalQueue) :
            !portalHold && canQueue && Boolean(text && captureOffers.queue) && count === 0,
        });
      }
      for (const control of page.querySelectorAll?.("[data-protected-queue-mutation], [data-protected-plan-mutation]") || []) {
        const disabled = !space || sending || Boolean(target.dispatch?.entries.length || target.attempts?.length);
        if (control.disabled !== disabled) control.disabled = disabled;
      }
      renderPreviews();
      if (drain && !capturing && !sending && !blocked && current && online()) {
        if (!unresolved && target.dispatch?.entries.length) void target.dispatch.drain();
        if (!active && !target.dispatch?.active) scheduleDeliveryCheck();
        inbox?.resumeDeferred();
      }
    };
    const reconnectSafe = () => !uploads?.count() || uploads.ready();
    const pause = (keepUploads = false, finishStartedSend = false) => {
      cancelDeliveryCheck();
      inbox?.pause();
      if (finishStartedSend && ownsScope() && active?.finishWhenHidden) {
        // Hold the original transport and its deadline, but settle only by
        // exact receipt lookup once this conversation is authorized again.
        active.responsePaused = true;
      } else {
        submissions.pause(); submissions.resume();
      }
      target.fresh.clear(); target.gestures.clear();
      target.provedLookup = null;
      lastActions = {};
      if (!ownsScope()) {
        clearActionMode();
        if (keepUploads) uploads?.lock(true);
        else { uploads?.destroy(); uploads = null; }
        clearPreviews();
      }
      update();
    };
    const checkDelivery = id => {
      if (blocked || active || target.dispatch?.active || !canAct() || !online()) return;
      const unresolved = target.attempts?.find(entry => entry.id === id);
      const preview = target.previews.find(row => row.id === id && !row.failed && !row.anchor);
      const original = unresolved || preview?.original;
      if (original && manualAttempt(target, original)) {
        void execute(target, original, true, undefined, draftGeneration, undefined, {offer: preview?.receivedOffer});
      }
    };
    const execute = async (state, original, retry = false, restoreWaiting, generation = draftGeneration, waiting, lookup) => {
      const saved = load(state);
      const accepted = saved?.accepted.find(row => row.id === original.id);
      if (!saved || !same(accepted?.original ?? saved.attempts.find(entry => entry.id === original.id), original) ||
          !same(accepted, state.previews.find(row => row.id === original.id && !row.failed)) || accepted && (!retry || accepted.anchor)) {
        failStorage(); update(); return;
      }
      const read = submissions.begin(35_000);
      const operation = {state, original, retry, generation};
      const requestScope = getScope(), requestClient = state.client, requestOwner = admittedOwner();
      const attachmentDraft = !retry && original.attachmentIds?.length && deliveryAccess?.() ? uploads : null;
      active = operation;
      let settled = false, releasedFiles = false;
      attachmentDraft?.lock(true);
      if (!retry) consume();
      update();
      const current = () => !operation.responsePaused && target === state && currentScope() && ownsScope() &&
        active === operation && read.isCurrent() &&
        requestScope === getScope() && requestClient === state.client && requestOwner === admittedOwner() &&
        (!original.owner || original.owner === requestOwner) &&
        (!lookup?.renewal || canRenew() && automaticHead(state) === original) &&
        (!accepted || state.previews.some(row => row.id === original.id));
      const lookedUpOffer = lookup?.offer;
      const request = lookedUpOffer ? {...original, selection: lookedUpOffer.selection, delivery: lookedUpOffer.delivery, turn: lookedUpOffer.turn} : original;
      const forgetProof = () => { if (state.provedLookup?.id === original.id) state.provedLookup = null; };
      const settle = (failure, receipt, ordinaryEvent) => {
        const saved = load(state);
        const stored = saved?.accepted.find(row => row.id === original.id);
        if (!saved || !same(stored, state.previews.find(row => row.id === original.id && !row.failed)) ||
            !same(stored?.original ?? saved.attempts.find(entry => entry.id === original.id), original)) {
          failStorage(); return;
        }
        if (accepted && failure) return;
        if (!failure && !original.action && !original.plan) {
          const kind = inputKind(request, ordinaryEvent);
          if (accepted && accepted.kind !== kind) return;
          const anchor = inputAnchor(receipt[protectedInputEvent], kind) || accepted?.anchor || null;
          const row = {...stored, id: original.id, original, kind, anchor,
            ...(lookedUpOffer && !sameOffer(original, lookedUpOffer) ? {receivedOffer: lookedUpOffer} : {})};
          // Keep the original unchanged through the visible handoff. A separate
          // accepted record remembers the proof, with no path to fresh dispatch.
          if (same(row, stored)) return;
          if (!state.delivered.store(row)) { failStorage(); return; }
          state.previews = [...state.previews.filter(prior => prior.id !== row.id), row];
        }
        if ((failure || original.action || original.plan) && !accepted && !removeIssue(state, saved.legacy, original.id)) {
          failStorage(); return;
        }
        state.attempts = saved.attempts.filter(entry => entry.id !== original.id);
        state.status.delete(original.id);
        forgetProof();
        if (state.renewal?.id === original.id) state.renewal = null;
        if (!state.previews.some(row => row.id === original.id && !row.failed && !row.anchor)) {
          state.deliveryChecks.delete(original.id);
          state.issuedHere.delete(original.id);
        }
        settled = true;
        reconcile();
        if (failure) {
          if (!original.action && !original.plan) {
            if (textarea && !textarea.value && (!original.attachmentIds?.length || attachmentDraft && failure[protectedSendAttachmentsReleased]) &&
                !state.dispatch.entries.length &&
                operation.generation === draftGeneration && (!retry || state.capturedDraft === original.id) &&
                (!state.capturedDraft || state.capturedDraft === original.id)) {
              textarea.value = original.message;
            } else if (presentPending) state.previews = [...state.previews.filter(row => !row.failed),
              ...state.previews.filter(row => row.failed).slice(1 - limit), {original, label: "Not sent", failed: true}];
          }
          show(failure.controllerBusy && Boolean(textarea?.value) ? "Another client has input control. Your draft is still here." :
            assets.submissionFailurePresentation({code: failure.code, notSent: true}).message);
        } else if (!retry) show("");
        if (!retry || !failure) refresh(Boolean(original.action || request.delivery || ordinaryEvent === "future_turn_queued"), !failure, original);
      };
      let abortRead;
      const aborted = new Promise((_, reject) => {
        abortRead = () => reject(read.signal.reason);
        read.signal.addEventListener("abort", abortRead, {once: true});
      });
      try {
        const client = requestClient;
        const submitted = original.plan ? client.implementPlan(original, retry, read.signal) :
          original.action ? client.mutateQueue(original, retry, read.signal) : client.message(request, retry, read.signal, lookup?.renewal);
        operation.finishWhenHidden = !read.signal.aborted && !retry && canRenew() && !original.ordinary &&
          Boolean(restoreWaiting) && Boolean(original.owner) && automaticAttempt(state, original);
        const receipt = await Promise.race([submitted, aborted]);
        if (!current() || read.signal.aborted) return;
        const ordinaryEvent = receipt?.[protectedOrdinaryEvent];
        const steered = original.ordinary ? ordinaryEvent === "steering_added" : request.delivery === "steer";
        if (receipt?.clientUserMessageId !== original.id || receipt.turnId !== (steered && !original.ordinary ? request.turn : "") ||
            receipt.steered !== steered || receipt.queuedSubmissionId ||
            (original.ordinary ? !ordinarySendEvents.has(ordinaryEvent) ||
              (receipt.queuedSubmissionId !== undefined && receipt.queuedSubmissionId !== "") : ordinaryEvent != null)) {
          state.status.set(original.id, unknown);
          if (lookup?.check) forgetProof();
        } else settle(null, receipt, ordinaryEvent);
      } catch (error) {
        if (!current()) return;
        const denied = [401, 403, 404].includes(error.status);
        if (error.status === 404 && error.code === "conversation_scope_retired") { onRetired?.(); return; }
        if (denied) {
          if (drivesLookup(state, original)) {
            const check = lookup?.check || state.deliveryChecks.get(original.id) || {id: original.id, delay: 1000, index: 0};
            state.deliveryChecks.set(original.id, {...check, denied: true,
              renewal: canRenew() && automaticHead(state)?.id === original.id,
              due: Date.now() + check.delay, delay: deliveryDelay(check)});
          }
          clearPreviews();
        }
        if (!read.signal.aborted && attachmentDraft && error[protectedSendAttachmentsReleased]) {
          settle(error);
          releasedFiles = settled;
        } else if (!read.signal.aborted && !attachmentDraft && error.status === 503 && error.code === "message_not_sent" &&
            error.notSent === true && !error.pending) {
          const gesture = state.gestures.has(original.id);
          if (lookup?.renewal) {
            const proof = error[protectedSendRenewal];
            const reservedDirect = proof === "direct" && !request.delivery ||
              state.renewal?.id === original.id && state.renewal.reservedDirect === true;
            if ((proof === "direct" && !request.delivery || proof === true && state.returnedDirect !== original.id) &&
                error.retryable === true) {
              if (state.provedLookup?.id !== original.id || reservedDirect && !state.renewal?.reservedDirect) {
                state.provedLookup = original;
                state.renewal = {id: original.id, selection: original.selection, proved: true, notBefore: 0,
                  rebind: gesture, capped: false, reservedDirect};
                consume();
                refresh(false, false, original);
              }
            } else if (error[protectedSendRenewal] === false && error.retryable === false) settle(error);
            else forgetProof();
            return;
          }
          if (retry) {
            // Older member routes also return this refusal when a lookup
            // reaches custody before the original request reserves its key.
            const terminal = state.key === leadKey ? error[protectedSendRenewal] === false : error[protectedMemberRefusal] === true;
            if (error.retryable === false && terminal) settle(error);
            else forgetProof();
            return;
          }
          const proved = canRenew() && error[protectedSendRenewal] === true && waiting && plainLead(waiting) &&
            (gesture || automaticWaiting(waiting));
          const sameModeRenewal = !error[protectedSendRenewal] && !original.ordinary && !original.delivery && !original.message.startsWith("/");
          if (restoreWaiting && state.key === leadKey && error.retryable === true && (proved || sameModeRenewal)) {
            consume();
            const saved = load(state);
            if (!saved || !same(saved.attempts.find(entry => entry.id === original.id), original)) { failStorage(); return; }
            // Keep the unresolved record through the verified FIFO save. A
            // reload during overlap keeps the exact lookup and drops the head.
            restoreWaiting();
            if (!removeIssue(state, saved.legacy, original.id)) { failStorage(); return; }
            state.attempts = saved.attempts.filter(entry => entry.id !== original.id);
            const subsequent = state.renewal?.id === original.id;
            if (proved || !subsequent) state.fresh.add(original.id);
            // Repeated no-issue responses use the existing observation cadence.
            const notBefore = proved && subsequent ? Date.now() + activityActiveMs : 0;
            state.renewal = {id: original.id, selection: original.selection, proved, notBefore,
              rebind: proved && gesture, capped: !proved && subsequent};
          } else if (!lookup?.reservedDirect && !original.previousOffers?.length) settle(error);
        } else if (!read.signal.aborted && error.status === 409 && error.code === "message_pending" && error.pending && !error.notSent &&
            error.clientUserMessageId === original.id && error.delivery === (request.delivery || "")) {
          forgetProof();
          state.status.set(original.id, "Message delivery is pending.");
        } else {
          state.status.set(original.id, unknown);
          forgetProof();
        }
      } finally {
        read.signal.removeEventListener("abort", abortRead);
        if (attachmentDraft && uploads === attachmentDraft) {
          try { if (!releasedFiles) attachmentDraft.clear(); }
          catch (_) { failStorage(); }
          finally { attachmentDraft.lock(!ownsScope()); }
        }
        const refreshOffer = !settled && current();
        if (!state.dispatch?.entries.some(entry => entry.id === original.id) && !state.attempts?.some(entry => entry.id === original.id)) {
          state.gestures.delete(original.id);
          state.ownedWaiting.delete(original.id);
        }
        read.finish();
        if (active === operation) active = null;
        if (lookup?.check) {
          nextDeliveryCheckAt = Date.now() + 1000;
          if (state.deliveryChecks.get(original.id) === lookup.check) {
            lookup.check.due = Date.now() + lookup.check.delay;
            lookup.check.delay = deliveryDelay(lookup.check);
          }
        }
        if (refreshOffer && !retry) refresh(false, false, original);
        update();
      }
    };
    const capture = (actionName, mutation, plan) => {
      if (historyDisplayOnly()) return;
      const sending = Boolean(active || target.dispatch?.active || automaticHead(target));
      const offers = liveActions();
      const offer = offers[actionName] || (sending || target.dispatch?.entries.length ? lastActions[actionName] : null);
      const text = plan ? "Implement the plan." : mutation ? freshText(mutation.message) : freshText(textarea.value);
      if (text === null || mutation?.action === "edit" && !text) return;
      const ids = mutation || plan ? [] : uploads?.ready() ? uploads.ids() : [];
      const special = mutation || plan || ids.length;
      const portal = !special && (actionName === "send" || offer) && portalCapture(text, offer, uploads?.count());
      if (portal) {
        try {
          if (!canCapturePortal(portal)) return;
          const id = browser.crypto.randomUUID();
          if (!inbox.capture(portal.binding, {...portal.entry, id, message: text, generation: draftGeneration + 1})) return;
          draftGeneration++;
          target.capturedDraft = id;
          textarea.value = "";
          inbox.rememberDraft("");
          show("");
          update(false);
          void inbox.drain();
        } catch (_) { failStorage(); }
        return;
      }
      if (!special && (offer?.delivery === "steer" || offer?.delivery === "followUp") && inbox?.holdsComposer()) return;
      if (ids.length && inbox?.holdsComposer()) return;
      if (!canCapture()) return;
      if (!special && (!offer || !text || offer.ordinary && text.startsWith("/") || uploads?.count() ||
          offer.delivery !== "followUp" && !sending && !target.dispatch.entries.length && !inputReady())) return;
      if (special && (sending || target.dispatch.entries.length || !ids.length && target.attempts.length ||
          ids.some(id => target.attempts.some(entry => entry.attachmentIds?.includes(id)) ||
            target.previews.some(row => !row.failed && row.original.attachmentIds?.includes(id))) ||
          !token(mutation?.selection ?? plan?.selection ?? offers.send?.selection) ||
          ids.length && (!inputReady() || offers.send?.ordinary || offers.send?.delivery))) return;
      const id = browser.crypto.randomUUID();
      const state = target;
      capturing = true;
      try {
        if (special) {
          const original = {id, message: text, selection: mutation?.selection ?? plan?.selection ?? offers.send.selection,
            ...(ids.length ? {attachmentIds: ids} : {}), ...(mutation ? {action: mutation.action} : {}),
            ...(plan ? {plan: {turn: plan.turn, digest: plan.digest}} : {})};
          prepare(state, original);
          if (ids.length) {
            if (!uploads.ready() || !sameAttemptAttachments(uploads.ids(), ids)) throw new Error(storageError);
            if (!deliveryAccess?.()) uploads.clear();
            state.capturedDraft = id;
            draftGeneration++;
            textarea.value = "";
            inbox?.rememberDraft("");
          }
          void execute(state, original);
        } else {
          const {delivery, turn, ordinary} = offer;
          state.fresh.add(id);
          const entry = {id, action: actionName, message: text,
            ...(delivery ? {delivery, ...(turn ? {turn} : {})} : {}), ...(ordinary ? {ordinary} : {})};
          if (plainLead(entry)) {
            state.gestures.add(id);
            const verified = canRenew() && admittedOwner();
            if (verified) { entry[protectedWaitingOwner] = verified; state.ownedWaiting.add(id); }
          }
          if (!state.dispatch.capture(entry)) return;
          state.capturedDraft = id;
          draftGeneration++;
          textarea.value = "";
        }
        if (!blocked) show("");
      } catch (_) { failStorage(); }
      finally { capturing = false; }
      update();
    };
    textarea?.addEventListener("input", () => { draftGeneration++; target.capturedDraft = ""; update(); });
    if (form) bindComposerActions(form, (node, type, listener) => node?.addEventListener(type, listener), {
      canSubmitFromKeyboard: () => !send.disabled,
      submit: () => capture("send"),
      queue: () => capture("queue"),
    });
    check.addEventListener("click", () =>
      checkDelivery(receiptCandidates(target).find(original => manualAttempt(target, original))?.id));
    const leadPlaceholder = textarea?.placeholder ?? "";
    const leadUploads = () => {
      const selected = new URLSearchParams(browser.location?.search).getAll("member");
      if (!form || !ownsScope() || target.key !== leadKey ||
          (selected.length && (selected.length !== 1 || selected[0] !== "lead"))) return;
      const storageKey = `workspace-portal.protected-uploads.${target.key}`;
      const retained = new Set([...(target.attempts || []), ...target.previews.filter(row => !row.failed).map(row => row.original)]
        .flatMap(entry => entry.attachmentIds || []));
      if (retained.size) {
        try {
          // Older tabs saved the selected upload draft separately. Detach only
          // references now owned by a receipt, without removing server files.
          const uploadStorage = browser.localStorage;
          const raw = uploadStorage.getItem(storageKey);
          if (raw !== null) {
            const entries = JSON.parse(raw);
            if (!Array.isArray(entries)) throw new Error(storageError);
            const keep = entries.filter(entry => !retained.has(entry?.id));
            if (keep.length !== entries.length) {
              const value = JSON.stringify(keep);
              uploadStorage.setItem(storageKey, value);
              if (uploadStorage.getItem(storageKey) !== value) throw new Error(storageError);
            }
          }
        } catch (_) { failStorage(); }
      }
      if (uploadClient) uploads = mountComposerUploads(form, assets, {
        client: uploadClient, storageKey, metadataActive: currentScope(), onChange: update,
      });
    };
    const selectTarget = (nextKey, nextClient) => {
      if (nextKey === target?.key) { target.client = nextClient; return; }
      const initialDraft = target ? "" : textarea?.value || "";
      if (target) {
        cancelDeliveryCheck();
        if (target.key && textarea) drafts.set(target.key, textarea.value);
        submissions.pause(); submissions.resume(); target.fresh.clear(); target.gestures.clear();
        target.provedLookup = null;
      }
      uploads?.destroy(); uploads = null;
      lastActions = {};
      clearActionMode();
      if (targetStates.has(nextKey)) {
        target = targetStates.get(nextKey);
        target.client = nextClient;
        target.cut = null;
        target.visible.clear(); target.known.clear(); target.visibleOrigins.clear(); target.knownOrigins.clear(); target.queue.clear();
        blocked = Boolean(target.blocked) || !target.attempts || !target.dispatch?.available;
      } else {
        blocked = !openTarget(nextKey, nextClient);
        if (!blocked && nextKey) targetStates.set(nextKey, target);
      }
      draftGeneration++;
      if (textarea) {
        textarea.value = drafts.get(nextKey) ?? initialDraft;
        textarea.placeholder = nextKey === leadKey ? leadPlaceholder : "Send a message…";
      }
      show(blocked ? storageError : "");
      leadUploads();
      update();
    };
    const rememberDeliveryDraft = () => {
      if (restoredDeliveryDraft && textarea && target.key === leadKey) {
        inbox?.rememberDraft(textarea.value, deliveryDraftAccess());
      }
    };
    selectTarget(key, client);
    if (deliveryAPI && key && admittedOwner()) {
      // Unlike sessionStorage, the opener's history entry is not copied into
      // a newly opened window. Reuse this entry's key on a same-window reload.
      const history = browser.history;
      let order = ".delivery-v2", inboxStorage = storage;
      try {
        let tab = history.state?.protectedDeliveryTab;
        if (browser.opener || tab) {
          if (!/^[0-9a-f-]{36}$/.test(tab || "")) tab = browser.crypto.randomUUID();
          const preserveTab = () => {
            if (history.state?.protectedDeliveryTab !== tab) {
              history.replaceState({...history.state, protectedDeliveryTab: tab}, "");
            }
          };
          preserveTab();
          page.addEventListener("session-section-change", preserveTab);
          order += `.${tab}`;
        }
      } catch (_) { inboxStorage = null; }
      const freshComposerOffer = offer => {
        const observedAt = composerOffers?.()?.observedAt;
        return Number.isSafeInteger(observedAt) && observedAt > 0 &&
          Date.now() - observedAt <= assets.refreshPolicy.activityActiveFreshMs && token(offer?.selection);
      };
      const prefix = `workspace-portal.protected-direct.${key}`;
      inbox = createProtectedDeliveryInbox({api: deliveryAPI, access: deliveryAccess, earlierLegacy,
        offerFor: mode => {
          const actions = liveActions(), offer = mode === "steer" ? actions.send : actions.queue;
          return durableComposerMode(offer) === mode && freshComposerOffer(offer) ? offer : null;
        }, endedSteer: entry => {
          const offer = liveActions().send;
          if (offer?.delivery === "steer" ? !freshComposerOffer(offer) : !hasFreshNewest() || !inputReady()) return false;
          return supersededSteer({delivery: "steer", turn: entry.turn}, offer);
        }, canMutate: () => !historyDisplayOnly(), online, storage: inboxStorage, owner,
        key: `${prefix}.${owner}${order}`, legacyKey: `${prefix}${order}`, changed: () => update(false),
        validText: freshText, validDraft: value => typeof value === "string" && value.length <= maxBytes,
        draftText: () => textarea?.value || "", storageFailure: failStorage, onRetired, deliveryDelay,
        onSent: event => { if (inputAnchor(event.id, event.kind)) onDeliverySent?.(); },
        onRefused(entry) {
          if (target.capturedDraft !== entry.id || draftGeneration !== entry.generation || textarea.value) return false;
          textarea.value = entry.message;
          draftGeneration++;
          show("The message was not queued.");
          return true;
        },
      });
      browser.addEventListener("pagehide", rememberDeliveryDraft);
      update(false);
    }
    const deniedDelivery = () => {
      const checks = scheduledReceipts(target).map(({id}) => target.deliveryChecks.get(id))
        .filter(check => check?.denied);
      return checks.reduce((next, check) => !next || check.due < next.due ? check : next, null);
    };
    const reauthorizeDelivery = denial => {
      if (!denial || target.deliveryChecks.get(denial.id) !== denial || !denial.denied ||
          !currentScope() || !ownsScope()) return;
      if (denial.renewal && !canRenew()) {
        denial.due = Date.now() + denial.delay;
        denial.delay = deliveryDelay(denial);
        return;
      }
      denial.denied = false;
      update();
    };
    browser.addEventListener?.("offline", () => {
      cancelDeliveryCheck();
      if (active?.retry) { submissions.pause(); submissions.resume(); }
      if (inbox) { inbox.pause(); update(false); }
    });
    browser.addEventListener?.("online", () => update());
    return {update, pause, selectTarget, observeNewest, reconcileVisible, clearPreviews, clearHistoryAnchors, observeQueue, deniedDelivery, reauthorizeDelivery,
      refreshDeliveries: (signal, passive) => inbox?.refresh(signal, passive), pauseDeliveries: () => inbox?.pause(),
      rememberDeliveryDraft,
      observeActionOffers, clearActionMode,
      reconnectSafe, resumeUploads: () => uploads?.lock(false), refreshUploads: () => uploads?.refresh(),
      setUploadMetadataActive: value => uploads?.setMetadataActive?.(value),
      mutateQueue: mutation => capture("send", mutation), implementPlan: plan => capture("send", null, plan)};
  };

  const mountSessionActions = (page, browser) => {
    const sidebarMenu = page.getElementById("sidebar-menu");
    const sidebarMenuToggle = page.querySelector(".sidebar-menu-toggle");
    const sessionActions = page.getElementById("session-actions");
    const sessionActionsToggle = page.getElementById("session-actions-toggle");
    const sessionPrimaryActions = ["archive-session-open", "revive-session-open", "revive-session-retry"]
      .map(id => page.getElementById(id)).filter(Boolean);
    let sessionDialogOpener = sessionActionsToggle;
    const positionPopover = (popover, toggle) => {
      if (!popover?.matches(":popover-open") || !toggle) return;
      const button = toggle.getBoundingClientRect();
      popover.style.left = `${Math.max(8, Math.min(button.left, browser.innerWidth - popover.offsetWidth - 8))}px`;
      popover.style.top = `${Math.max(8, Math.min(button.bottom + 6, browser.innerHeight - popover.offsetHeight - 8))}px`;
    };
    const positionSidebarMenu = () => {positionPopover(sidebarMenu, sidebarMenuToggle); positionPopover(sessionActions, sessionActionsToggle);};
    sidebarMenu?.addEventListener("toggle", positionSidebarMenu);
    sessionActions?.addEventListener("toggle", event => {
      positionSidebarMenu();
      if (event.newState === "open") browser.queueMicrotask(() => sessionActions.querySelector("button:not([hidden]):not(:disabled)")?.focus());
    });
    sessionActions?.addEventListener("keydown", event => {
      if (event.key !== "Escape") return;
      event.preventDefault(); sessionActions.hidePopover(); sessionActionsToggle?.focus();
    });
    sessionActions?.addEventListener("click", event => {
      if (event.target.closest("button")) {
        sessionDialogOpener = sessionActionsToggle;
        sessionActions.hidePopover();
      }
    }, {capture:true});
    for (const control of sessionPrimaryActions) control.addEventListener("click", () => {sessionDialogOpener = control;}, {capture:true});
    const focusSessionActionOpener = () => browser.queueMicrotask(() => {
      const control = [sessionDialogOpener, ...sessionPrimaryActions, sessionActionsToggle]
        .find(candidate => candidate && !candidate.hidden && !candidate.disabled);
      control?.focus();
    });
    for (const id of ["fork-dialog", "archive-session-dialog", "revive-session-dialog", "delete-session-dialog"]) {
      page.getElementById(id)?.addEventListener("close", focusSessionActionOpener);
    }
    browser.addEventListener("resize", positionSidebarMenu);
    page.querySelector(".sidebar-content")?.addEventListener("scroll", positionSidebarMenu, {passive: true});
    return positionSidebarMenu;
  };

  const mountSessionRail = (page, browser, beforeNavigate) => {
    const sessionTabBar = page.querySelector?.('[aria-label="Session sections"]');
    if (!sessionTabBar) return {sessionTabs: [], sessionPanels: [], defaultSessionTab: "", activateSessionTab: () => {}, activateResourceHash: () => false};
    const sessionTabs = Array.from(sessionTabBar?.children || []).filter((element) => (
      element.matches("a[data-session-tab]")
    ));
    const sessionPanels = Array.from(page.querySelectorAll(".session-tabs > .tab-panel"));
    const defaultSessionTab = sessionTabs.find((tab) => tab.classList.contains("active"))?.dataset.sessionTab ||
      sessionTabs[0]?.dataset.sessionTab || "";
    const activateSessionTab = (target) => {
      if (!sessionTabs.some((tab) => tab.dataset.sessionTab === target)) return;
      sessionTabs.forEach((tab) => {
        const selected = tab.dataset.sessionTab === target;
        tab.classList.toggle("active", selected);
        tab.setAttribute("aria-selected", selected ? "true" : "false");
        tab.tabIndex = selected ? 0 : -1;
      });
      sessionPanels.forEach((panel) => panel.classList.toggle("active", panel.id === target));
      page.dispatchEvent(new browser.CustomEvent("session-section-change", {detail: target}));
    };
    const resourceTabs = [...page.querySelectorAll("[data-resource-tab]")];
    const activateResourceTab = child => {
      const name = child === "resources" ? "clusters" : child;
      if (!resourceTabs.some(tab => tab.dataset.resourceTab === name)) return false;
      for (const tab of resourceTabs) {
        const selected = tab.dataset.resourceTab === name;
        tab.classList.toggle("active", selected);
        tab.setAttribute("aria-selected", String(selected));
        tab.tabIndex = selected ? 0 : -1;
        page.getElementById(tab.getAttribute("aria-controls")).hidden = !selected;
      }
      activateSessionTab("resources");
      return true;
    };
    resourceTabs.forEach((tab, index) => {
      tab.addEventListener("click", () => {
        const oldURL = browser.location.href, hash = `#${tab.dataset.resourceTab}`;
        if (browser.location.hash !== hash) {
          beforeNavigate?.();
          browser.history.pushState(null, "", hash);
        }
        browser.dispatchEvent(new browser.HashChangeEvent("hashchange", {oldURL, newURL: browser.location.href}));
      });
      tab.addEventListener("keydown", event => {
        const next = event.key === "ArrowRight" ? (index + 1) % resourceTabs.length :
          event.key === "ArrowLeft" ? (index + resourceTabs.length - 1) % resourceTabs.length :
            event.key === "Home" ? 0 : event.key === "End" ? resourceTabs.length - 1 : -1;
        if (next < 0) return;
        event.preventDefault(); resourceTabs[next].click(); resourceTabs[next].focus();
      });
    });
    const activateResourceHash = () => activateResourceTab(browser.location.hash.slice(1) ||
      new URLSearchParams(browser.location.search).get("tab"));
    sessionTabs.forEach((tab, index) => {
      tab.addEventListener("click", event => {
        if (!event.defaultPrevented && event.button === 0 && !event.metaKey && !event.ctrlKey &&
            !event.shiftKey && !event.altKey && tab.href !== browser.location.href) beforeNavigate?.();
        if (tab.dataset.sessionTab === "resources" && activateResourceTab("resources")) return;
        activateSessionTab(tab.dataset.sessionTab);
      });
      tab.addEventListener("keydown", (event) => {
        const next = event.key === "ArrowDown" ? (index + 1) % sessionTabs.length :
          event.key === "ArrowUp" ? (index + sessionTabs.length - 1) % sessionTabs.length :
            event.key === "Home" ? 0 : event.key === "End" ? sessionTabs.length - 1 : -1;
        if (next < 0) return;
        event.preventDefault();
        // Native fragment navigation can move focus away after the key handler.
        const oldURL = browser.location.href;
        if (oldURL !== sessionTabs[next].href) {
          beforeNavigate?.();
          browser.history.pushState(null, "", sessionTabs[next].href);
        }
        browser.dispatchEvent(new browser.HashChangeEvent("hashchange", {oldURL, newURL: browser.location.href}));
        sessionTabs[next].focus();
      });
    });
    return {sessionTabs, sessionPanels, defaultSessionTab, activateSessionTab, activateResourceHash};
  };

  const mountSettingsTabs = (page, browser) => {
    const settingsTabs = [...page.querySelectorAll("[data-settings-tab]")];
    const activateSettingsTab = name => {
      settingsTabs.forEach(tab => {
        const selected = tab.dataset.settingsTab === name;
        tab.classList.toggle("active", selected);
        tab.setAttribute("aria-selected", String(selected));
        tab.tabIndex = selected ? 0 : -1;
        page.getElementById(tab.getAttribute("aria-controls")).hidden = !selected;
      });
    };
    settingsTabs.forEach((tab, index) => {
      tab.addEventListener("click", () => {
        activateSettingsTab(tab.dataset.settingsTab);
        // Preserve the tab bar's position instead of scrolling to the panel.
        const oldURL = browser.location.href;
        const hash = `#settings-${tab.dataset.settingsTab}`;
        if (browser.location.hash !== hash) browser.history.pushState(null, "", hash);
        browser.dispatchEvent(new browser.HashChangeEvent("hashchange", {oldURL, newURL: browser.location.href}));
      });
      tab.addEventListener("keydown", event => {
        const next = event.key === "ArrowRight" ? (index + 1) % settingsTabs.length :
          event.key === "ArrowLeft" ? (index + settingsTabs.length - 1) % settingsTabs.length :
            event.key === "Home" ? 0 : event.key === "End" ? settingsTabs.length - 1 : -1;
        if (next < 0) return;
        event.preventDefault(); settingsTabs[next].click(); settingsTabs[next].focus();
      });
    });
    return () => {
      const {hash} = browser.location;
      const category = hash === "#communication" ? "communication" : hash.slice("#settings-".length);
      if ((hash === "#communication" || hash.startsWith("#settings-")) &&
          settingsTabs.some(tab => tab.dataset.settingsTab === category)) {
        activateSettingsTab(category);
        return true;
      }
      return false;
    };
  };

  const updateRailCount = (page, section, label, count, previous) => {
    const snapshot = resourceCountPresentation(count, previous);
    const tab = page.querySelector(`[data-session-tab="${section}"]`);
    if (tab) {
      const title = `${label} (${snapshot.text})`;
      const text = tab.querySelector(".rail-label");
      if (text.textContent !== title) text.textContent = title;
      const detail = snapshot.stale ? `${title}, last known count (${snapshot.observedAt || "time unavailable"})` : title;
      if (tab.title !== detail) tab.title = detail;
      if (tab.getAttribute("aria-label") !== detail) tab.setAttribute("aria-label", detail);
    }
    return snapshot;
  };

  const mountProtectedNavigation = ({page, browser, assets, request, slug, getScope, current, bound, retire, onDenied, canRefreshCount}) => {
    const element = page.getElementById("repositories");
    const scopedRequest = async (path, options = {}) => {
      if (!current()) throw new Error("Session navigation is unavailable.");
      try {
        return await request(path, {...options, mode: "same-origin", credentials: "same-origin",
          redirect: "error", cache: "no-store", headers: {...options.headers, "X-Workspace-Conversation-Scope": getScope()}});
      } catch (error) {
        if (error.status === 404 && error.code === "conversation_scope_retired") retire();
        else if (error.status === 401 || error.status === 403) onDenied();
        throw error;
      }
    };
    const files = mountSessionFiles({slug, client: createSessionClient(slug, scopedRequest), current, verifySelection: true});
    const reads = createReadScope(), countReads = createReadScope();
    const {detailsMs, detailsDeadlineMs} = assets.refreshPolicy;
    const archived = page.body.dataset.archived === "true";
    let review = null, reviewLoading = null, reviewSuspended = false;
    let listRead = null, listHTML = null;
    let countRead = null, countStarted = -Infinity, inPage = true;
    const tab = page.querySelector('[data-session-tab="repositories"]');
    const initialCount = {known: tab?.dataset.repositoryCountKnown === "true",
      value: Number(tab?.dataset.repositoryCountValue)};
    const initialList = initialCount.known && element.querySelector(".repo-grid");
    let listCount = initialList ? initialCount.value : null;
    let listAt = initialList ? Date.now() : -Infinity;
    // A failed refresh delays the next read without authorizing retained controls.
    let listFailedAt = -Infinity;
    let repositoryCount = resourceCountPresentation(initialCount);
    const updateCount = snapshot => {
      if (snapshot?.known === true && snapshot.value !== listCount) listAt = -Infinity;
      repositoryCount = updateRailCount(page, "repositories", "Repositories", snapshot, repositoryCount);
    };
    const selected = () => element.classList.contains("active");
    const active = () => inPage && !page.hidden && current() && selected();
    const discardList = () => {
      listAt = listFailedAt = -Infinity; listCount = listHTML = null;
      review?.destroy(); review = null; reviewSuspended = false;
      element.inert = false;
      element.replaceChildren();
    };
    const suspendReview = () => {
      if (review && !reviewSuspended) {
        review.suspend(); reviewSuspended = true;
      }
    };
    const suspend = () => {
      reads.pause(); listRead = null;
      suspendReview();
    };
    const setListInert = inert => {
      for (const child of element.children) {
        if (!child.hasAttribute("data-repository-load-error")) child.inert = inert;
      }
    };
    const clear = () => {
      countReads.pause();
      suspend(); discardList(); files.clear();
      updateRailCount(page, "repositories", "Repositories", null);
      page.getElementById("handoff")?.replaceChildren();
    };
    const showError = error => {
      element.querySelector(":scope > [data-repository-load-error]")?.remove();
      const notice = page.createElement("p");
      notice.className = "notice warning"; notice.textContent = error.message;
      notice.setAttribute("data-repository-load-error", "");
      element.prepend(notice);
    };
    const loadReview = () => {
      if (review || reviewLoading) return;
      reviewLoading = import("/static/repository-review.js?v=14").then(module => {
        if (!active() || listCount === null || listFailedAt !== -Infinity) return;
        review = module.mount({slug, element, requestReview: scopedRequest, createCopyButton: assets.createCopyButton,
          nonce: page.querySelector('meta[name="style-nonce"]')?.content || ""});
      }).catch(error => {
        if (active() && listFailedAt === -Infinity) showError(error);
      }).finally(() => { reviewLoading = null; });
    };
    const resumeReview = () => {
      if (reviewSuspended) { reviewSuspended = false; review.resume(); }
      if (listCount !== null) loadReview();
    };
    const sync = async () => {
      if (!bound()) { suspend(); discardList(); return; }
      if (!active()) { suspend(); return; }
      if (listFailedAt === -Infinity) resumeReview();
      if (listRead || Date.now() - listFailedAt < detailsMs) return;
      if (Date.now() - listAt < detailsMs) { element.inert = false; return; }

      reads.resume();
      const read = reads.begin(detailsDeadlineMs);
      listRead = read;
      try {
        const payload = await scopedRequest(`${apiPath(slug, "details")}?section=repositories`, {signal: read.signal});
        if (!active() || !read.isCurrent()) return;
        if (read.signal.aborted) throw read.signal.reason;
        if (payload?.conversationScope !== getScope() || typeof payload.repositoriesHTML !== "string" ||
            !Number.isSafeInteger(payload.repositoryCount) || payload.repositoryCount < 0) {
          discardList();
          throw new Error("Session navigation is unavailable.");
        }
        element.querySelector(":scope > [data-repository-load-error]")?.remove();
        if (payload.repositoriesHTML !== listHTML) {
          if (review) review.updateHTML(payload.repositoriesHTML);
          else {
            const previousTop = element.scrollTop;
            element.innerHTML = payload.repositoriesHTML;
            element.scrollTop = previousTop;
          }
          listHTML = payload.repositoriesHTML;
        }
        listCount = payload.repositoryCount;
        updateCount({known: true, value: listCount});
        listAt = Date.now();
        listFailedAt = -Infinity;
        setListInert(false);
        element.inert = false;
        resumeReview();
      } catch (error) {
        if (active() && read.isCurrent()) {
          if ([401, 403, 404].includes(error.status)) {
            discardList();
            repositoryCount = updateRailCount(page, "repositories", "Repositories", null);
          } else updateCount(null);
          listAt = -Infinity;
          listFailedAt = Date.now();
          suspendReview();
          setListInert(true);
          element.inert = false;
          showError(read.error(error));
        }
      } finally {
        read.finish();
        if (listRead === read) listRead = null;
      }
    };
    const refreshCount = async () => {
      const now = Date.now();
      if (!inPage || !current() || selected() || !canRefreshCount() || countRead?.isCurrent() ||
          now - countStarted < detailsMs) return;
      countStarted = now;
      countReads.resume();
      const read = countReads.begin(detailsDeadlineMs);
      countRead = read;
      try {
        const payload = await scopedRequest(`${apiPath(slug, "details")}?section=repository-count`, {signal: read.signal});
        if (inPage && current() && !selected() && read.isCurrent() && !read.signal.aborted) {
          updateCount(payload?.conversationScope === getScope() ? payload.repositoryCountSnapshot : null);
        }
      } catch (_) {
        if (inPage && current() && !selected() && read.isCurrent()) updateCount(null);
      } finally {
        if (countRead === read) countRead = null;
        read.finish();
      }
    };
    const refreshNavigation = () => {
      if (!inPage || !current() || selected()) countReads.pause();
      else void refreshCount();
      void sync();
    };
    const update = () => {
      if (!bound()) files.clear();
      else if (!inPage || !current()) {
        files.pause(true);
        element.inert = true;
      } else files.resume();
      refreshNavigation();
    };
    page.addEventListener("session-section-change", refreshNavigation);
    page.addEventListener("visibilitychange", update);
    browser.addEventListener("pagehide", () => { inPage = false; update(); });
    browser.addEventListener("pageshow", () => { inPage = true; update(); });
    new browser.MutationObserver(() => { if (!current()) update(); }).observe(page.body, {
      attributes: true, attributeFilter: ["data-session", "data-session-backend", "data-conversation-scope"],
    });
    return {
      refresh() {
        if (!selected()) return refreshCount();
        if (!archived && active()) return sync();
      },
      clear,
    };
  };

  const mountResourceCounts = page => {
    const countSnapshots = new Map();
    const applyCount = (kind, snapshot, {retain = true, observed = true} = {}) => {
      const elements = page.querySelectorAll(`[data-resource-count="${kind}"]`);
      if (!elements.length) return;
      const state = resourceCountPresentation(snapshot, retain && observed ? countSnapshots.get(kind) : null);
      countSnapshots.set(kind, state);
      const label = {clusters: "Clusters", services: "Services", reservations: "Held machines"}[kind];
      const description = !state.known ? `${label}: count unavailable` : state.stale
        ? `${label}: ${state.value}, last known count${state.observedAt ? ` (${state.observedAt})` : ""}` : `${label}: ${state.value}`;
      for (const element of elements) {
        element.hidden = !observed || state.hidden && !element.closest("[data-resource-tab]");
        element.querySelector("[data-count-text]").textContent = observed ? state.text : "";
        element.classList.toggle("stale", state.stale);
        if (observed) {
          element.title = description; element.setAttribute("aria-label", description);
        } else {
          element.removeAttribute("title"); element.removeAttribute("aria-label");
        }
      }
      const parent = page.querySelector('[data-session-tab="resources"]');
      if (parent) {
        const descriptions = [...parent.querySelectorAll("[data-resource-count]")].filter(item => !item.hidden).map(item => item.getAttribute("aria-label"));
        parent.title = ["Resources", ...descriptions].join(". ");
        parent.setAttribute("aria-label", parent.title);
      }
    };
    for (const element of page.querySelectorAll("[data-resource-count]")) {
      applyCount(element.dataset.resourceCount, {
        known: element.dataset.countKnown === "true", value: Number(element.dataset.countValue),
        stale: element.dataset.countStale === "true", observedAt: element.dataset.countObservedAt,
      }, {observed: !element.hasAttribute("data-count-unobserved")});
    }
    page.addEventListener("resource-count", event => applyCount(event.detail.kind, event.detail.snapshot));
    return applyCount;
  };

  const mountProtectedResources = ({body, page, browser, assets, request, bound, isRetired, onRetired}) => {
    const panel = page.getElementById("resources");
    if (!panel) return null;
    const {session: slug, sessionBackend: backend} = body.dataset;
    const applyCount = mountResourceCounts(page);
    const {detailsMs, detailsDeadlineMs, readDeadlineMs} = assets.refreshPolicy;
    let inPage = true, scope = body.dataset.conversationScope;
    const views = [
      {section: "resources", result: page.getElementById("session-resource-sample"),
        notice: page.getElementById("session-resources-status"), interval: detailsMs, deadline: detailsDeadlineMs,
        loading: "Loading session usage…", failure: "Couldn’t load session usage."},
      {section: "clusters", interval: detailsMs, deadline: detailsDeadlineMs,
        loading: "Loading development clusters…", failure: "Couldn’t load development clusters."},
      {section: "reservations", interval: 5_000, deadline: readDeadlineMs,
        loading: "Loading reservations…", failure: "Couldn’t load reservations."},
    ].map(({section, result, notice, interval, deadline, loading, failure}) => {
      const inventory = section !== "resources";
      const child = page.getElementById(inventory ? section : "clusters");
      result ??= child?.querySelector("[data-resource-inventory]");
      notice ??= child?.querySelector("[data-resource-status]");
      if (!child || !result || !notice) return null;
      const reads = createReadScope();
      let timer = null, pending = null, verified = false;
      const active = () => inPage && !page.hidden && bound() && panel.classList.contains("active") &&
        scope === body.dataset.conversationScope && !child.hidden;
      const show = (message, warning = false) => {
        notice.textContent = message;
        notice.hidden = !message;
        notice.classList.toggle("warning", warning);
      };
      const pause = () => {
        browser.clearTimeout(timer);
        timer = pending = null;
        reads.pause();
        if (verified) result.inert = true;
      };
      const discard = (failed = false) => {
        verified = false;
        result.inert = false;
        result.replaceChildren();
        if (inventory) applyCount(section, null, {retain: false, observed: failed});
      };
      const clear = () => {
        pause();
        const retired = isRetired();
        discard(retired);
        show(retired ? failure : "", retired);
      };
      const refresh = async () => {
        timer = null;
        if (!active() || pending) return;
        if (!verified && inventory) applyCount(section, null, {observed: false});
        show(verified ? "Refreshing…" : loading);
        reads.resume();
        const read = reads.begin(deadline);
        pending = read;
        const current = () => active() && read.isCurrent();
        try {
          const payload = await request(`${apiPath(slug, "details")}?section=${section}`, {
            signal: read.signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
            headers: {"X-Workspace-Conversation-Scope": scope},
          });
          if (!current()) return;
          read.signal.throwIfAborted();
          if (payload?.sessionBackend !== backend || payload.conversationScope !== scope || typeof payload.resourcesHTML !== "string" ||
              inventory && (payload.section !== section || !payload.count || typeof payload.count.known !== "boolean" ||
                payload.count.known && (!Number.isSafeInteger(payload.count.value) || payload.count.value < 0))) {
            throw new Error(failure);
          }
          if (inventory) applyCount(section, payload.count);
          result.innerHTML = payload.resourcesHTML;
          verified = true;
          result.inert = false;
          show("");
        } catch (error) {
          if (!current()) return;
          if (error.status === 404 && error.code === "conversation_scope_retired") onRetired();
          else if (error.status === 401 || error.status === 403) {
            clearAll();
            if (inventory) applyCount(section, null, {retain: false});
            show(failure, true);
          } else {
            // Unclassified server failures can indicate a changed resource source.
            const timedOut = read.signal.reason?.name === "TimeoutError";
            if (verified && timedOut) {
              if (inventory) applyCount(section, null);
              show("Showing the last update. Refresh timed out.", true);
            } else {
              discard(true);
              show(timedOut ? "Refresh timed out." : failure, true);
            }
          }
        } finally {
          read.finish();
          if (pending === read) {
            pending = null;
            if (current()) timer = browser.setTimeout(refresh, interval);
          }
        }
      };
      return {clear, sync() {
        if (!active()) pause();
        else if (pending === null && timer === null) void refresh();
      }};
    }).filter(Boolean);
    const clearAll = () => { for (const view of views) view.clear(); };
    const syncVisibility = () => {
      if (!bound() || scope !== body.dataset.conversationScope) clearAll();
      scope = body.dataset.conversationScope;
      for (const view of views) view.sync();
    };
    page.addEventListener("session-section-change", syncVisibility);
    page.addEventListener("visibilitychange", syncVisibility);
    browser.addEventListener("pagehide", () => { inPage = false; syncVisibility(); });
    browser.addEventListener("pageshow", event => {
      if (event.persisted) { inPage = true; syncVisibility(); }
    });
    new browser.MutationObserver(syncVisibility).observe(body, {
      attributes: true, attributeFilter: ["data-session", "data-session-backend", "data-conversation-scope"],
    });
    return clearAll;
  };

  const mountProtectedQueue = ({page, browser, assets, client, currentScope, canWrite, composer, activity}) => {
    const panel = page.getElementById("queue-panel");
    const list = page.getElementById("queue-list");
    const notice = page.getElementById("queue-status");
    const status = notice?.querySelector("span");
    const retry = page.getElementById("queue-retry"), wait = page.getElementById("queue-wait");
    if (!panel || !list) return null;
    const nativeQueue = status && retry && client.queue;
    const reads = createReadScope();
    let active = null, entries = [], editing = null, firstSeen = new Map(), pendingRefresh = false, lastRead = -Infinity;
    let refreshNotice = null, nativeRows = new Map(), pendingRows = [];
    let paused = false, awaitingQueue = false, awaitingHistory = true;
    const updateInert = () => {
      for (const {row} of nativeRows.values()) if (row.inert !== awaitingQueue) row.inert = awaitingQueue;
      for (const row of pendingRows) {
        const inert = row.hasAttribute("data-portal-delivery") ? !currentScope() : awaitingHistory;
        if (row.inert !== inert) row.inert = inert;
      }
    };
    let nativeParked = false;
    const renderList = (focused = page.activeElement) => {
      if (paused) return;
      const native = currentScope() && !nativeParked ? [...nativeRows.values()].map(({row}) => row) : [];
      const rows = [...native, ...pendingRows];
      updateInert();
      // Move only rows whose position changes. A pending update must leave
      // the native queue's editor and its focus in place.
      const wanted = new Set(rows);
      for (const row of [...list.children]) if (!wanted.has(row)) row.remove();
      for (const [index, row] of rows.entries()) {
        if (list.children[index] !== row) list.insertBefore(row, list.children[index] || null);
      }
      if (panel.hidden !== (rows.length === 0)) panel.hidden = rows.length === 0;
      if (focused === editing?.input && focused?.isConnected && page.activeElement !== focused) {
        focused.focus({preventScroll: true});
      }
    };
    const renderWait = () => {
      if (!wait) return;
      const snapshot = activity();
      // Queue can resolve before Activity supplies a current turn state.
      const budget = snapshot?.currentState === "idle" ? refreshPolicy.activityIdleFreshMs : refreshPolicy.activityActiveFreshMs;
      const state = snapshot && !snapshot.stale && Date.now() - snapshot.observedAtMs <= budget ? snapshot.currentState : null;
      const text = entries.length ? queueWaitPresentation(performance.now() - firstSeen.get(entries[0].id), {
        interactive: canWrite, active: state ? state === "working" : null,
      }) : "";
      if (wait.textContent !== text) wait.textContent = text;
    };
    const show = (text, retryable = false) => {
      if (!nativeQueue) return;
      status.textContent = text;
      notice.hidden = !text;
      retry.hidden = !retryable;
    };
    const queueNotice = () => refreshNotice ||= assets.createRefreshNotice({document: page, window: browser,
      render: state => renderQueueReadStatus(notice, retry, state),
    });
    const resetNotice = () => {
      refreshNotice?.destroy();
      refreshNotice = null;
      show("");
    };
    const render = (passiveDelivery = false) => {
      const focused = page.activeElement;
      const next = new Map();
      const staleEdit = editing && !entries.some(entry => entry.id === editing.id);
      const rows = staleEdit ? [...entries, {id: editing.id, text: "", editable: false, stale: true}] : entries;
      for (const entry of rows) {
        const isEditing = canWrite && editing?.id === entry.id;
        const signature = JSON.stringify([entry, isEditing]);
        const previous = nativeRows.get(entry.id);
        if (previous?.signature === signature) {
          next.set(entry.id, previous);
          continue;
        }
        const message = entry.text || "Queued input";
        const {row, text} = previous || queuedMessageRow(page, message);
        if (text.textContent !== message) text.textContent = message;
        const content = page.createElement("div");
        if (!entry.stale) appendMessageModes(page, content, messageModeText("queue"));
        content.append(text);
        const actions = [];
        const control = (label, run) => {
          const button = queuedMessageControl(page, label, run);
          if (label !== "Cancel") button.dataset.protectedQueueMutation = "";
          actions.push(button);
        };
        if (isEditing) {
          const edit = editing.input;
          content.className = "stack";
          content.append(edit);
          if (entry.editable) control("Save", () => composer()?.mutateQueue({action: "edit", selection: entry.id, message: edit.value}));
          control("Cancel", () => { editing = null; render(); });
        } else if (canWrite && entry.editable) {
          control("Edit", () => {
            const input = page.createElement("textarea");
            input.setAttribute("aria-label", "Message");
            input.maxLength = Number(page.getElementById("message-check-delivery").dataset.maxMessageBytes);
            input.value = entry.text;
            editing = {id: entry.id, input};
            render();
            input.focus();
          });
        }
        if (canWrite && !entry.stale) {
          control("Remove", () => composer()?.mutateQueue({action: "withdraw", selection: entry.id, message: ""}));
        }
        row.replaceChildren(content, ...queuedMessageActions(page, actions));
        next.set(entry.id, {row, text, signature});
      }
      nativeRows = next;
      renderList(focused);
      renderWait();
      composer()?.update(!passiveDelivery);
    };
    const readQueue = async (force = false, manual = false, passiveDelivery = false) => {
      if (!nativeQueue || !currentScope() || active || !force && Date.now() - lastRead < refreshPolicy.activityActiveMs) return;
      paused = false;
      reads.resume();
      lastRead = Date.now();
      const read = reads.begin(6_000);
      active = read;
      queueNotice().begin({manual});
      retry.disabled = true;
      const current = () => active === read && currentScope() && read.isCurrent();
      let abort;
      const aborted = new Promise((_, reject) => {
        abort = () => reject(read.signal.reason);
        read.signal.addEventListener("abort", abort, {once: true});
      });
      try {
        const rows = await Promise.race([client.queue(read.signal), aborted]);
        if (!current() || read.signal.aborted) return;
        if (!Array.isArray(rows) || rows.length > 100 || !rows.every(row =>
          /^[0-9a-f]{64}$/.test(row.id) && typeof row.text === "string" && typeof row.editable === "boolean")) {
          throw new Error("Queued messages could not be loaded.");
        }
        firstSeen = new Map(rows.map(({id}) => [id, firstSeen.get(id) ?? performance.now()]));
        awaitingQueue = false;
        const reveal = nativeParked;
        nativeParked = false;
        updateInert();
        const changed = JSON.stringify(entries) !== JSON.stringify(rows);
        entries = rows;
        // Give the composer the proved origins before painting the native
        // rows so the accepted local row yields in this same update.
        composer()?.observeQueue(rows[protectedQueueSequences] || []);
        if (changed) render(passiveDelivery);
        else {
          if (reveal) renderList();
          renderWait();
        }
        queueNotice().success();
      } catch (error) {
        if (!current()) return;
        if ([401, 403, 404].includes(error.status)) {
          editing = null;
          entries = [];
          firstSeen.clear();
          nativeParked = false;
          composer()?.observeQueue([]);
          render(passiveDelivery);
          resetNotice();
        }
        queueNotice().failure(read.error(error), {immediate: manual});
      } finally {
        read.signal.removeEventListener("abort", abort);
        read.finish();
        if (active === read) {
          active = null;
          retry.disabled = false;
          if (pendingRefresh) { pendingRefresh = false; void readQueue(true); }
        }
      }
    };
    const pause = () => {
      reads.pause(); active = null; pendingRefresh = false; lastRead = -Infinity;
      paused = awaitingHistory = true;
      awaitingQueue = Boolean(nativeQueue);
      updateInert();
      refreshNotice?.cancel();
    };
    const clear = (retired = false) => {
      pause();
      paused = awaitingQueue = false;
      nativeParked = false;
      updateInert();
      entries = []; firstSeen.clear(); resetNotice();
      nativeRows.clear();
      if (retired) editing = null;
      composer()?.observeQueue([]);
      renderList(); renderWait();
    };
    retry?.addEventListener("click", () => { void readQueue(true, true); });
    return {clear, pause, read: readQueue, refreshWait() {
      if (!paused && currentScope()) renderWait();
    }, selectConversation(showNative = false) {
      pause();
      paused = false;
      nativeParked = !showNative;
      renderList();
      renderWait();
    }, revealConversation() {
      if (!nativeParked) return;
      nativeParked = false;
      renderList();
      renderWait();
    }, resumePaint() {
      paused = false;
      renderWait();
    }, resumePreviews() {
      paused = awaitingHistory = false;
      updateInert();
    }, presentPending(rows) { pendingRows = rows; renderList(); }, changed(sent, attempt) {
      if (sent && attempt?.action && editing?.id === attempt.selection) {
        editing = null;
        render();
      }
      if (active) pendingRefresh = true;
      else void readQueue(true);
    }};
  };

  const mountProtectedMonitors = ({page, browser, assets, request, slug, getScope, current}) => {
    const parent = page.getElementById("resources"), root = page.getElementById("monitors");
    if (!parent || !root) return null;
    const reads = createReadScope();
    let monitor = null, loading = false, inPage = true, entryRead = null;
    const visible = () => inPage && !page.hidden && current() && parent.classList.contains("active") && !root.hidden;
    const reportUnavailable = () => {
      const status = root.querySelector("[data-monitor-status]");
      status.textContent = "Monitor status unavailable.";
      status.hidden = false;
    };
    const clear = () => {
      entryRead = null;
      reads.pause();
      monitor?.suspend();
      if (!current()) monitor?.selectionChanged();
    };
    const sync = async () => {
      if (!visible()) { clear(); return; }
      reads.resume();
      if (monitor) { monitor.resume(); return; }
      if (loading) return;
      loading = true;
      try {
        const {mountMonitors} = await import("/static/monitors.mjs?v=3");
        if (!visible()) return;
        // The shared monitor also observes section events. Share the one
        // demand read for this entry even if both listeners refresh.
        monitor = mountMonitors({slug, request: (...args) => entryRead ??= request(...args),
          reads, visible, demandOnly: true, document: page, window: browser,
          createNotice: assets.createRefreshNotice,
          selection: () => ({observation: getScope(), current: current()}),
        });
      } catch {
        if (visible()) reportUnavailable();
      } finally { loading = false; }
    };
    page.addEventListener("session-section-change", sync);
    page.addEventListener("visibilitychange", sync);
    browser.addEventListener("pagehide", () => { inPage = false; void sync(); });
    browser.addEventListener("pageshow", () => { inPage = true; void sync(); });
    new browser.MutationObserver(() => { if (!current()) clear(); }).observe(page.body, {
      attributes: true, attributeFilter: ["data-session", "data-session-backend", "data-conversation-scope"],
    });
    return clear;
  };

  const loadGoalPolicy = () => import("/static/goal-ui.js?v=5");

  function mountProtectedSettings({page, browser, assets, current, bound = current, slug, scope, getScope = () => scope, request, fetchRequest}) {
    const dialog = page.getElementById("codex-settings-dialog");
    const trigger = page.getElementById("codex-settings-open");
    const summary = page.getElementById("codex-settings-summary");
    const providerPanel = page.getElementById("codex-settings-provider");
    const settings = page.getElementById("settings");
    const automation = page.getElementById("settings-automation");
    let suspended = !current();
    const available = () => !suspended && current();
    const active = () => available() && dialog?.open;
    const policyActive = () => available() && settings?.classList.contains("active") && automation && !automation.hidden;
    const options = init => {
      const headers = new Headers(init?.headers);
      headers.set("X-Workspace-Conversation-Scope", getScope());
      return {...init, headers, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store"};
    };
    let policy = null, worker = null, providerSetup = null, catalogRead = 0, openGeneration = 0;
    let policyVisible = false, summaryRead = null, readSummary = null;
    const updatePolicy = () => {
      if (policyActive()) void policy?.refresh();
    };
    const selectPolicy = () => {
      const visible = Boolean(policyActive());
      if (visible === policyVisible) return;
      policyVisible = visible;
      if (visible) updatePolicy();
      else policy?.suspend();
    };
    if (automation) {
      page.addEventListener("session-section-change", selectPolicy);
      browser.addEventListener("focus", () => {
        if (policyVisible) updatePolicy();
        else selectPolicy();
      });
      browser.addEventListener("pageshow", selectPolicy);
      void loadGoalPolicy().then(({mountGoalPolicyView}) => {
        if (!bound()) return;
        policy = mountGoalPolicyView({document: page, path: `/codex/conversations/${encodeURIComponent(slug)}/goal-policy`,
          isCurrent: policyActive, canChange: policyActive,
          pendingMessage: "The automatic goal setting is pending. Wait for the current turn to finish or use Stop, then select Retry change.",
          request: async (target, init) => {
            const value = await request(target, options(init));
            if (policyActive() && !init?.signal?.aborted) policy.setIdle(value.idle === true);
            return value;
          }});
        updatePolicy();
      }).catch(() => {
        if (!current()) return;
        page.getElementById("goal-policy").hidden = false;
        const status = page.getElementById("goal-policy-status");
        status.textContent = "Automatic goal settings are unavailable.";
        status.hidden = false;
      });
    }
    if (providerPanel) {
      const provider = page.getElementById("codex-provider");
      const model = page.getElementById("codex-model");
      const effort = page.getElementById("codex-effort");
      const save = page.getElementById("codex-settings-save");
      const check = page.getElementById("codex-settings-check");
      const status = page.getElementById("codex-settings-status");
      const observations = page.getElementById("codex-provider-observations");
      const writable = dialog.dataset.providerWrite === "true";
      let state = {}, catalog = [], draft = null;
      const option = (value, label) => {
        const node = page.createElement("option"); node.value = value; node.textContent = label;
        return node;
      };
      const select = (control, entries, value) => {
        control.replaceChildren(option("", ""), ...entries.map(entry => option(entry.value, entry.label)));
        control.value = value || "";
      };
      const efforts = () => catalog.find(entry => entry.model === draft?.model)?.supportedReasoningEfforts || [];
      const render = () => {
        const current = state.current;
        const disabled = !active() || !writable || state.busy || state.pending || !state.usable || !current;
        provider.disabled = disabled;
        model.disabled = disabled || !catalog.length;
        effort.disabled = model.disabled || !efforts().length;
        if (save) save.disabled = disabled || !current.choices.some(choice => choice.id === draft?.providerId) ||
          !efforts().some(choice => choice.reasoningEffort === draft?.reasoningEffort) ||
          ["providerId", "model", "reasoningEffort"].every(key => draft?.[key] === current[key]);
        check.hidden = !state.pending;
        check.disabled = state.busy || !state.usable;
        status.textContent = state.message || "";
        observations.replaceChildren();
        observations.hidden = state.busy && !current;
        const row = (name, value) => {
          const term = page.createElement("dt"), description = page.createElement("dd");
          term.textContent = name; description.textContent = value; observations.append(term, description);
        };
        if (!current) {
          if (!observations.hidden) row("Next turn", "Unavailable");
          return;
        }
        const label = id => current.choices.find(choice => choice.id === id)?.label || id;
        const route = value => [label(value.providerId), value.model, value.reasoningEffort].join(" · ");
        row("Next turn", route(current));
        const seen = current.observations;
        if (!seen) return;
        if (Object.hasOwn(seen, "fallback")) {
          const fallback = seen.fallback;
          row("Fallback", fallback === null ? "Off" :
            route(fallback) + (fallback.daybreak ? " · Daybreak requested for fallback" : ""));
        }
        const local = {key_readable:"Gateway key readable", key_unavailable:"Gateway key unavailable",
          valid:"Enrollment valid", absent:"No enrollment", expired:"Enrollment expired",
          refresh_due:"Enrollment due for refresh", unknown:"Enrollment status unknown"};
        const readiness = (seen.profiles || []).filter(value => Object.hasOwn(local, value.state))
          .map(value => `${label(value.providerId)} · ${local[value.state]}`);
        if (readiness.length) row("Local readiness", readiness.join("\n"));
        if (seen.lastCompleted) row("Last completed response", route(seen.lastCompleted) + (seen.lastCompleted.fallback ? " · Fallback" : ""));
        if (seen.fallbackStatus) {
          const {status: stage, program} = seen.fallbackStatus;
          row("Daybreak status for fallback", [stage, program].filter(Boolean).join(" · "));
        }
      };
      const renderModels = () => {
        const models = catalog.map(value => ({value:value.model, label:value.displayName || value.model}));
        const reasoning = efforts().map(value => ({value:value.reasoningEffort, label:value.reasoningEffort}));
        if (!writable && draft) {
          models.push({value: draft.model, label: draft.model});
          reasoning.push({value: draft.reasoningEffort, label: draft.reasoningEffort});
        }
        select(model, models, draft?.model);
        select(effort, reasoning, draft?.reasoningEffort);
        render();
      };
      const readTargetModels = async () => {
        const expected = draft?.providerId, read = ++catalogRead;
        catalog = []; renderModels();
        if (!expected || !writable || !active() || state.pending) return;
        try {
          const models = await worker.models(expected);
          if (!active() || read !== catalogRead || draft?.providerId !== expected || !Array.isArray(models)) return;
          catalog = models; renderModels();
        } catch (_) {
          if (active() && read === catalogRead) status.textContent = "Models could not be loaded. Close settings and try again.";
        }
      };
      const providerClient = assets.createConversationClient({id: slug, basePath: "/codex", fetch: (path, init) => {
        if (!current()) return Promise.reject(new Error("Conversation backend is unavailable"));
        return fetchRequest(path, options(init));
      }});
      const renderSummary = value => {
        if (!summary || !available() || !value?.providerId || !value.model || !value.reasoningEffort ||
            !Array.isArray(value.choices)) return;
        const label = value.choices.find(choice => choice.id === value.providerId)?.label || value.providerId;
        summary.textContent = [label, value.model, value.reasoningEffort].join(" · ");
      };
      readSummary = () => {
        if (!summary || !available() || summaryRead || dialog.open) return;
        const read = summaryRead = new AbortController();
        void providerClient.workerProvider({signal: read.signal}).then(value => {
          if (summaryRead === read && !read.signal.aborted) renderSummary(value);
        }).catch(() => {}).finally(() => { if (summaryRead === read) summaryRead = null; });
      };
      readSummary();
      let storage;
      try {storage = browser.sessionStorage;} catch (_) {}
      providerSetup = import("/static/codex-providers.js?v=14").then(({createExplicitWorkerProviderSettings}) => {
        worker = createExplicitWorkerProviderSettings({client: providerClient, currentScope: active,
          createAttemptStore: codec => assets.createDurableAttemptStore({...codec, storage,
            key: `workspace-portal.worker-provider.${dialog.dataset.providerSettings}`}),
          onChange(next) {
            const previous = state;
            state = next;
            if (next.current && next.current !== previous.current) {
              renderSummary(next.current);
              if (!draft || next.receipt?.state === "completed") draft = {...next.current};
              select(provider, next.current.choices.map(value => ({value:value.id, label:value.label})), draft.providerId);
              void readTargetModels();
            } else render();
          }});
      });
      provider.addEventListener("change", () => {
        draft = {providerId: provider.value, model: "", reasoningEffort: ""}; void readTargetModels();
      });
      model.addEventListener("change", () => {
        draft.model = model.value; draft.reasoningEffort = ""; renderModels();
      });
      effort.addEventListener("change", () => {draft.reasoningEffort = effort.value; render();});
      save?.addEventListener("click", () => {
        if (save.disabled || !active()) return;
        const changes = {};
        for (const key of ["model", "reasoningEffort"]) {
          if (draft[key] !== state.current[key]) changes[key] = draft[key];
        }
        void worker.change(draft.providerId, changes);
      });
      check.addEventListener("click", () => {if (active()) void worker?.refresh();});
      dialog.addEventListener("close", () => {
        draft = null; catalog = []; state = {}; renderModels();
      });
    }
    const closeProvider = () => {
      ++openGeneration;
      ++catalogRead;
      worker?.close();
    };
    if (trigger && dialog) trigger.disabled = !available();
    trigger?.addEventListener("click", async () => {
      if (!available() || !dialog || dialog.open) return;
      summaryRead?.abort();
      summaryRead = null;
      const opening = ++openGeneration;
      dialog.showModal();
      await providerSetup;
      if (opening === openGeneration && active()) void worker?.open();
    });
    page.getElementById("codex-settings-close")?.addEventListener("click", () => dialog.close());
    dialog?.addEventListener("close", closeProvider);
    return {suspend(retired = false) {
      suspended = true;
      summaryRead?.abort();
      summaryRead = null;
      if (dialog?.open) dialog.close();
      closeProvider();
      policyVisible = false;
      policy?.suspend();
      if (trigger) trigger.disabled = true;
      if (retired && summary) summary.textContent = "Settings unavailable";
    }, resume() {
      if (!suspended || !current()) return;
      suspended = false;
      if (trigger && dialog) trigger.disabled = false;
      readSummary?.();
      selectPolicy();
    }, refresh: updatePolicy};
  }

  const bindTeamForms = ({root, browser, send, permitted, managed, protectedTeam = false, validateAdd, restoreAdd, updateAdd, onAdd, reload}) => root.addEventListener("submit", async (event) => {
    const form = event.target.closest("[data-direct-team-form]");
    if (!form) return;
    event.preventDefault();
    const action = form.dataset.action;
    if (!permitted() || form.dataset.teamSubmitting) return;
    if (action === "add" && validateAdd && !validateAdd(form)) return;
    const status = form.querySelector("[role=status]");
    const controls = Array.from(form.querySelectorAll("button, input, select, textarea"));
    const value = name => form.elements[name]?.value?.trim() || "";
    const body = {action};
    if (!protectedTeam || form.elements.model) {
      body.model = value("model"); body.reasoningEffort = value("effort");
    }
    if (action === "assign") {
      if (!form.dataset.piAssignment) form.dataset.piAssignment = JSON.stringify({action, from: "lead", to: value("to"), message: value("message"), messageId: browser.crypto.randomUUID()});
      Object.assign(body, JSON.parse(form.dataset.piAssignment));
    }
    if (action === "preset") body.preset = value("preset");
    if (action === "add") {
      body.role = value("role"); form.dataset.teamDirty = "true";
      if (managed) {
        if (!form.dataset.piAddition) form.dataset.piAddition = JSON.stringify({...body, messageId: browser.crypto.randomUUID()});
        Object.assign(body, JSON.parse(form.dataset.piAddition));
        restoreAdd?.(form);
      }
    }
    form.dataset.teamSubmitting = "true";
    controls.forEach(control => { control.disabled = true; });
    if (status) { status.textContent = "Saving team…"; status.hidden = false; }
    try {
      const result = await send(body);
      if (action === "assign" && result.outcome !== "accepted") {
        if (status) status.textContent = result.outcome === "pending" ? "Pending" : "Unknown";
        delete form.dataset.teamSubmitting;
        form.querySelector('button[type="submit"]').disabled = false;
        return;
      }
      if (status) status.textContent = "Saved.";
      if (action === "add" && onAdd) onAdd(form, body, controls);
      else reload();
    } catch (error) {
      delete form.dataset.teamSubmitting;
      form.dataset.teamDirty = "true";
      if (status) status.textContent = action === "add" && managed ?
        `Could not confirm the addition. Retry with the same selection. ${error.message}` : error.message;
      const retained = action === "assign" || protectedTeam && action === "add";
      controls.forEach(control => { control.disabled = retained && control.type !== "submit"; });
      if (action === "add") updateAdd?.();
    }
  });

  const sendProtectedTeamAction = (request, slug, scope, body, signal) => request(apiPath(slug, "team"), {
    signal, method: "POST", mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
    headers: {"X-Workspace-Team-Scope": scope}, body: JSON.stringify(body),
  });

  const sharedTeamRoomRoutes = routes => routes.filter(route => route.room === "#team" && !route.peer && route.connected === true);

  const mountProtectedIRCLookup = ({page, browser, assets, send, currentSeat, currentTeamScope}) => {
    const panel = page.getElementById("protected-irc-lookup");
    if (!panel) return null;
    const {scope, generation, member} = panel.dataset;
    if (!scope || !/^(?:[0-9a-f]{32}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$/.test(generation)) return null;
    let storage;
    try { storage = browser.sessionStorage; } catch (_) {}
    const store = assets.createDurableAttemptStore({storage, key: `workspace-portal.protected-irc.${scope}`,
      decode: (id, value) => (value?.address === "lead" || member && value?.address === member) &&
        value.generation === generation ? {id, address: value.address, generation} : null});
    const original = store.load()?.[0];
    if (!original) return null;
    const button = panel.querySelector("button"), status = panel.querySelector("[role=status]");
    const reads = createReadScope();
    let pending = null, settled = false, denied = false;
    const current = () => !denied && currentSeat() === original.address && currentTeamScope() === scope &&
      panel.dataset.scope === scope && panel.dataset.generation === generation && panel.dataset.member === member;
    const stillSaved = () => {
      const saved = store.load()?.[0];
      return saved?.id === original.id && saved.address === original.address && saved.generation === original.generation;
    };
    const pause = () => {
      reads.pause();
      pending = null;
      panel.hidden = true;
    };
    const refresh = () => {
      if (!current()) { pause(); return; }
      reads.resume();
      panel.hidden = !settled && !stillSaved();
      button.hidden = settled;
      button.disabled = Boolean(pending);
    };
    button.addEventListener("click", async () => {
      if (!current() || !stillSaved() || pending || settled) return;
      const read = reads.begin(8_000);
      pending = read;
      refresh();
      const active = () => current() && read.isCurrent() && pending === read && stillSaved();
      try {
        const result = await send(scope, {action: "irc-lookup", address: original.address,
          irc: {generation: original.generation}, messageId: original.id.replaceAll("-", "")}, read.signal);
        if (!active()) return;
        if (result.state === "accepted" || result.state === "refused") {
          settled = store.remove(original.id);
          status.textContent = settled ? (result.state === "accepted" ? "Accepted locally." : "Request refused.") :
            "Browser storage is unavailable. The delivery check could not be saved.";
        } else status.textContent = "IRC message delivery could not be confirmed.";
      } catch (error) {
        if (active()) {
          denied = [401, 403, 404].includes(error.status);
          status.textContent = "IRC message delivery could not be confirmed.";
        }
      } finally {
        read.finish();
        if (pending === read) { pending = null; refresh(); }
      }
    });
    return {pause, refresh};
  };

  const mountProtectedTeam = ({body, page, browser, assets, request, currentScope, openMember}) => {
    const panel = page.getElementById("team");
    if (!panel?.hasAttribute("data-protected-team")) return null;
    const slug = body.dataset.session;
    const active = () => currentScope() && !page.hidden && panel.classList.contains("active");
    const send = (body, signal) => sendProtectedTeamAction(request, slug, panel.dataset.protectedTeam, body, signal);
    bindTeamForms({root: panel, browser, send, permitted: active, managed: true, protectedTeam: true,
      reload: () => browser.location.reload(),
    });

    panel.addEventListener("click", event => {
      const control = event.target.closest("[data-team-member-history]");
      if (control && active()) openMember(control.dataset.teamMemberHistory, control.dataset.teamMemberScope);
    });
    const reads = createReadScope();
    let statsRead = null, timer = null, expiryTimer = null, displayed = null;
    const render = (members, receivedAt) => {
      const rows = new Map(members.map(row => [row.address, row]));
      const now = Date.now();
      let wakeExpiry = Infinity;
      panel.querySelectorAll("[data-team-stats]").forEach(element => {
        const row = rows.get(element.dataset.teamStats) || {};
        const wake = receivedAt && row.state === "ready" && !row.error && !row.snapshot ?
          scheduledWakePresentation(row.observed, now,
            Math.min(row.observed?.observedAtMs, receivedAt) + assets.refreshPolicy.activityIdleFreshMs) : null;
        if (wake) wakeExpiry = Math.min(wakeExpiry, wake.expiresAt);
        renderTeamActivityRow(element, row, {neutralMissing: true, wake});
      });
      if (Number.isFinite(wakeExpiry)) expiryTimer = browser.setTimeout(() => {
        if (!sameBinding()) { displayed = null; render([]); return; }
        render(displayed.members, currentScope() ? receivedAt : undefined);
      }, wakeExpiry - now);
    };
    const renderFailure = (clear) => {
      if (clear) { displayed = null; render([]); }
      panel.querySelectorAll('[data-team-metric="activity"]').forEach(cell => {
        cell.textContent = teamActivityReadFailure;
        cell.title = teamActivityReadFailure;
      });
    };
    const sameBinding = () => displayed && displayed.scope === panel.dataset.protectedTeam &&
      displayed.roster === panel.dataset.protectedRoster;
    const renderHeldMetrics = showReadFailure => {
      if (!currentScope() || !sameBinding()) { displayed = null; render([]); return; }
      const now = Date.now();
      let nextExpiry = Infinity;
      const fresh = displayed.members.flatMap(row => {
        const observed = row.observed;
        if (row.state !== "ready" || row.error || !Number.isSafeInteger(observed?.observedAtMs) || observed.observedAtMs <= 0) return [];
        const budget = observed.currentState === "idle" ? assets.refreshPolicy.activityIdleFreshMs : assets.refreshPolicy.activityActiveFreshMs;
        const expiry = Math.min(observed.observedAtMs, displayed.receivedAt) + budget;
        if (expiry <= now) return [];
        nextExpiry = Math.min(nextExpiry, expiry);
        // The wire carries no age for an already sampled count pair.
        return [observed.sampled === true ? {...row, observed: {...observed, sent: undefined, tools: undefined}} : row];
      });
      if (!fresh.length) { renderFailure(true); return; }
      render(fresh);
      if (showReadFailure) renderFailure(false);
      expiryTimer = browser.setTimeout(() => renderHeldMetrics(showReadFailure), nextExpiry - now);
    };
    const refreshStats = async () => {
      const {protectedTeam: scope, protectedRoster: roster} = panel.dataset;
      if (!active() || !scope || !roster || statsRead) return;
      if (displayed && !sameBinding()) {
        browser.clearTimeout(expiryTimer);
        displayed = null;
        render([]);
      }
      const read = reads.begin(assets.refreshPolicy.detailsDeadlineMs);
      statsRead = read;
      let received = false;
      const current = () => read.isCurrent() && active() &&
        panel.dataset.protectedTeam === scope && panel.dataset.protectedRoster === roster;
      try {
        const result = await request(`${apiPath(slug, "team-stats")}?${new URLSearchParams({roster})}`, {
          signal: read.signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
          headers: {"X-Workspace-Team-Scope": scope},
        });
        if (!current() || read.signal.aborted) return;
        received = true;
        browser.clearTimeout(expiryTimer);
        if (result?.teamScope !== scope || result.roster !== roster || !Array.isArray(result.members)) {
          renderFailure(true);
          return;
        }
        displayed = {scope, roster, members: result.members, receivedAt: Date.now()};
        render(result.members, displayed.receivedAt);
        updateRailCount(page, "team", "Team", {known: true, value: result.members.length});
      } catch (error) {
        if (!current()) return;
        browser.clearTimeout(expiryTimer);
        const denied = [401, 403, 404].includes(error.status);
        const unavailable = error.status === 503;
        if (!received && sameBinding() && (unavailable || error instanceof TypeError || read.error(error)?.name === "TimeoutError")) {
          renderHeldMetrics(unavailable);
        } else renderFailure(received || denied || !sameBinding());
        if (denied) updateRailCount(page, "team", "Team", null);
      } finally {
        if (statsRead === read) statsRead = null;
        if (current()) timer = browser.setTimeout(refreshStats, 5000);
        read.finish();
      }
    };
    const pause = () => {
      reads.pause();
      statsRead = null;
      browser.clearTimeout(timer);
      timer = null;
    };
    const resume = () => {
      if (!active()) { pause(); return; }
      reads.resume();
      browser.clearTimeout(timer);
      timer = null;
      void refreshStats();
    };
    page.addEventListener("session-section-change", resume);
    page.addEventListener("visibilitychange", resume);
    browser.addEventListener("pagehide", pause);
    browser.addEventListener("pageshow", resume);
    resume();
    return () => {
      pause();
      browser.clearTimeout(expiryTimer);
      displayed = null;
      render([]);
      updateRailCount(page, "team", "Team", null);
    };
  };

  const updateTranscriptTimestamp = (time, timestamp) => {
    if (time.textContent !== timestamp.text) time.textContent = timestamp.text;
    if (timestamp.dateTime) {
      if (time.dateTime !== timestamp.dateTime) time.dateTime = timestamp.dateTime;
    } else time.removeAttribute("datetime");
    if (time.title !== timestamp.title) time.title = timestamp.title;
  };

  const mountConversationWork = page => {
    const work = page.getElementById("codex-work"), duration = page.getElementById("codex-duration");
    if (!work || !duration) return null;
    const label = page.getElementById("codex-work-label"), counts = page.getElementById("codex-work-counts");
    const elapsed = page.getElementById("codex-work-elapsed");
    const detail = (node, value, title = value) => {
      if (node.textContent !== value) node.textContent = value;
      if (node.title !== title) node.title = title;
      if (node !== counts && node.getAttribute("aria-label") !== title) node.setAttribute("aria-label", title);
    };
    return ({status, count, countTitle, time, total, totalTitle, hidden, refreshing, teamWork, waiting}) => {
      if (work.classList.contains("team-work") !== Boolean(teamWork)) work.classList.toggle("team-work", Boolean(teamWork));
      if (work.classList.contains("waiting") !== Boolean(waiting)) work.classList.toggle("waiting", Boolean(waiting));
      const busy = String(Boolean(refreshing));
      if (work.getAttribute("aria-busy") !== busy) work.setAttribute("aria-busy", busy);
      if (work.hidden !== Boolean(hidden)) work.hidden = Boolean(hidden);
      detail(label, status.label, status.detail);
      detail(counts, count, countTitle);
      detail(elapsed, time);
      if (duration.textContent !== total) duration.textContent = total;
      if (duration.title !== (totalTitle || "")) duration.title = totalTitle || "";
      if (duration.hidden !== !total) duration.hidden = !total;
    };
  };

  const formatActivityDuration = (snapshot, view, unavailable) => {
    const prefix = snapshot.scope === "sinceFork" ? "Since fork · " : "";
    let duration = `${prefix}Working ${view.working} · Waiting ${view.waiting} · Idle ${view.idle}`;
    if (view.unclassified > 0 || snapshot.coverageComplete === false) duration += view.unclassified > 0 ?
      ` · ${formatElapsed(view.unclassified)} unclassified` : " · Partial timing";
    if (unavailable) duration += " · Update unavailable";
    return duration;
  };

  const protectedTimingSnapshot = (snapshot, now) => {
    const {scope, coverageStartMs, observedAtMs, workingMs, waitingMs, openWaitingMs,
      idleMs, unclassifiedMs, currentState, timingApproximate, coverageComplete} = snapshot;
    if (!["thread", "sinceFork"].includes(scope) || !Number.isSafeInteger(coverageStartMs) ||
        coverageStartMs <= 0 || coverageStartMs > observedAtMs || observedAtMs > now ||
        typeof coverageComplete !== "boolean" || typeof timingApproximate !== "boolean") return null;
    // Idle already includes the open idle interval through observation.
    // OpenWaiting adds a separate interval only during a blocking wait.
    const durations = [workingMs, waitingMs, idleMs, unclassifiedMs];
    const openWait = currentState === "waiting" ? openWaitingMs : 0;
    if (!Number.isSafeInteger(openWaitingMs) || openWaitingMs < 0 ||
        !durations.every(value => Number.isSafeInteger(value) && value >= 0) ||
        durations.reduce((sum, value) => sum + value, openWait) > observedAtMs - coverageStartMs) return null;
    return {...snapshot, currentState: currentState === "goals_active" ? "idle" : currentState,
      coverageComplete: coverageComplete && !timingApproximate};
  };

  const hasProtectedTurnCounts = snapshot => [true, "sampled"].includes(snapshot?.[protectedTurnCounts]) &&
    [snapshot.messages, snapshot.toolCalls].every(value => Number.isSafeInteger(value) && value >= 0);

  const needsIdleActivityTiming = snapshot => !snapshot || snapshot.currentState === "idle" &&
    !(Number.isFinite(snapshot.stateSinceMs) && snapshot.stateSinceMs > 0 && snapshot.stateSinceMs <= snapshot.observedAtMs);

  const mountProtectedPeerActivity = ({page, browser, request, slug, memberScopes, selected, currentScope, onChange}) => {
    const panel = page.getElementById("team"), scope = panel?.dataset.protectedTeam, roster = panel?.dataset.protectedRoster;
    if (!scope || !/^[1-9]\d*$/.test(roster || "") || !memberScopes.size) return null;
    const reads = createReadScope();
    const lead = {address: "lead"};
    let rows = new Map(), pending = null, timer = null, sampled = null;
    const focus = () => selected() || lead;
    const active = () => currentScope() && panel.dataset.protectedTeam === scope && panel.dataset.protectedRoster === roster &&
      (focus() === lead || Boolean(focus().scope));
    const peers = address => ["lead", ...memberScopes.keys()].filter(peer => peer !== address);
    const freshSample = (row, now) => {
      const snapshot = row?.snapshot;
      if (row?.state !== "ready" || !snapshot || snapshot.stale ||
          !["working", "waiting", "unclassified", "idle", "goals_active"].includes(snapshot.currentState) ||
          snapshot.currentState === "unclassified" && snapshot.latestTurnStatus !== "inProgress" ||
          !Number.isSafeInteger(snapshot.observedAtMs) || snapshot.observedAtMs <= 0) return null;
      const expiresAt = Math.min(now, snapshot.observedAtMs) + 15_000;
      return now < expiresAt ? {...row, expiresAt} : null;
    };
    const refresh = async () => {
      if (!active() || pending || timer !== null) return;
      reads.resume();
      const selected = focus(), read = reads.begin(refreshPolicy.detailsDeadlineMs);
      if (sampled !== selected) { sampled = selected; rows.clear(); }
      const current = () => pending === read && read.isCurrent() && active() && focus() === selected;
      pending = read;
      let incoming = null, withdrawn = false;
      try {
        const headers = {"X-Workspace-Team-Scope": scope};
        if (selected.scope) headers["X-Workspace-Conversation-Scope"] = selected.scope;
        const payload = await request(`${apiPath(slug, "team-stats")}?${new URLSearchParams({peers: selected.address, roster})}`, {
          signal: read.signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store", headers,
        });
        if (!read.signal.aborted && payload?.teamScope === scope && payload.roster === roster && payload.focused === selected.address &&
          Array.isArray(payload.members)) incoming = new Map(payload.members.map(row => [row?.address, row]));
        else if (!read.signal.aborted) withdrawn = true;
      } catch (error) {
        withdrawn = [401, 403, 404].includes(error.status);
      } finally {
        if (current()) {
          const now = Date.now(), next = new Map();
          if (!withdrawn) for (const address of peers(selected.address)) {
            const row = incoming?.get(address), previous = rows.get(address);
            const sample = freshSample(row, now);
            if (sample) next.set(address, sample);
            else if ((!row || row.state === "ready") && previous?.expiresAt > now &&
              teamWorkPresentation([previous], selected.address, now).members.length) next.set(address, previous);
          }
          rows = next;
          timer = browser.setTimeout(() => { timer = null; void refresh(); }, 5000);
          onChange();
        }
        read.finish();
        if (pending === read) pending = null;
      }
    };
    return {
      refresh,
      pause(clear = false) {
        reads.pause();
        pending = null;
        if (timer !== null) browser.clearTimeout(timer);
        timer = null;
        if (clear) { rows.clear(); sampled = null; }
      },
      view() {
        const selected = focus();
        if (!active() || sampled !== selected) return null;
        const now = Date.now(), present = [...rows.values()].filter(row => now < row.expiresAt);
        const wakes = new Map();
        for (const row of present) {
          const wake = !row.error && scheduledWakePresentation(row.snapshot, now, row.expiresAt);
          if (wake) wakes.set(row.address, wake);
        }
        const team = teamWorkPresentation(present, selected.address, now, wakes);
        return {...team, present: team.members.length > 0,
          expiresIn: Math.min(...team.members.map(row => (wakes.get(row.address)?.expiresAt ?? row.expiresAt) - now))};
      },
    };
  };

  const mountProtectedLeadActivity = ({page, browser, currentScope, peerWork, refreshQueueWait}) => {
    const renderWork = mountConversationWork(page);
    const badge = page.getElementById("codex-status");
    if (!renderWork || !badge) return null;
    const failure = "Couldn’t load activity";
    let snapshot = null, attached = "", timer = null, failed = false, wakeFreshUntil = 0;
    let timing = null, timingElapsed = 0, timingFrozen = false, timingFailed = false;
    const renderBadge = (label, active, detail, warning = false) => {
      if (badge.textContent !== label) badge.textContent = label;
      if (badge.classList.contains("active") !== active) badge.classList.toggle("active", active);
      if (badge.classList.contains("warning") !== warning) badge.classList.toggle("warning", warning);
      if (detail) {
        if (badge.title !== detail) badge.title = detail;
      } else if (badge.hasAttribute("title")) badge.removeAttribute("title");
    };
    const cancelClock = () => { if (timer !== null) browser.clearTimeout(timer); timer = null; };
    const freeze = () => { timingFrozen = true; };
    const render = () => {
      cancelClock();
      if (!currentScope()) return;
      const now = Date.now();
      const state = snapshot?.currentState || "";
      const active = state === "working";
      const budget = state === "idle" ? refreshPolicy.activityIdleFreshMs : refreshPolicy.activityActiveFreshMs;
      const age = snapshot ? Math.max(0, now - snapshot.observedAtMs) : Infinity;
      const fresh = !failed && age <= budget;
      const wake = fresh ? scheduledWakePresentation(snapshot, now, wakeFreshUntil) : null;
      const status = state === "goals_active" ? {label: "Goals active", detail: "Goals active"} :
        snapshot ? activityStatusPresentation(snapshot, active, {}, "Snajpagent", wake) :
          failed ? {label: failure, detail: failure} : {label: "Loading activity…", detail: "Loading activity…"};
      // Per-turn presentation remains available to older Activity responses.
      const view = snapshot ? activityPresentation(snapshot, age, Infinity) : null;
      const time = wake?.label || (active && view?.turnElapsed ? `${view.turnElapsed} this turn` :
        state === "idle" && view?.openWait ? `${view.openWait} idle` : "");
      const timingAge = timing ? now - timing.observedAtMs : Infinity;
      const timingBudget = timing?.currentState === "idle" ? refreshPolicy.activityIdleFreshMs : refreshPolicy.activityActiveFreshMs;
      if (timing && timingAge > timingBudget) timingFailed = true;
      const timingFresh = !timingFailed && timingAge >= 0 && timingAge <= timingBudget;
      const projectTiming = timingFresh && !timingFrozen && timing && !timing.timingApproximate &&
        Number.isSafeInteger(timing.stateSinceMs) && timing.stateSinceMs > 0 && timing.stateSinceMs <= timing.observedAtMs;
      if (projectTiming) timingElapsed = timingAge;
      const total = timing ? formatActivityDuration(timing, activityPresentation(timing, timingElapsed, timingBudget), !timingFresh) :
        !snapshot && !failed ? "Loading timing…" : "";
      const badgeDetail = failed ? failure : snapshot && !fresh ? `Last observed: ${status.detail}` :
        attached === "1" ? "Another client had input control at the last check." :
          attached === "0" ? "No other client had input control at the last check." : status.detail;
      renderBadge(failed ? failure : snapshot ? status.label : "Connecting", active && fresh,
        wake && badgeDetail !== status.detail ? `${status.detail} · ${badgeDetail}` : badgeDetail,
        failed || Boolean(snapshot && !fresh));
      const count = active && fresh && hasProtectedTurnCounts(snapshot) ? view.counts : "";
      const countTitle = count && snapshot[protectedTurnCounts] === "sampled" ? "Counts from the latest conversation update." : undefined;
      const team = ["idle", "waiting", "goals_active"].includes(state) ? peerWork?.() : null;
      let workStatus = status;
      if (team?.present) {
        const projected = activityStatusPresentation(
          state === "goals_active" ? {...snapshot, currentState: "idle"} : snapshot, false, team, "Snajpagent", wake);
        workStatus = state === "goals_active" ?
          {label: `${status.label} · ${projected.label}`, detail: `${status.detail} · ${projected.detail}`} : projected;
      }
      if (snapshot && !fresh) workStatus = {...workStatus, detail: `Last observed: ${status.detail}`};
      renderWork({status: workStatus, count, countTitle, time, total, totalTitle: timing?.coverageReason || "",
        teamWork: team?.present, waiting: state === "waiting" || Boolean(wake)});
      refreshQueueWait?.();
      const tick = time && !wake || projectTiming ? 1000 : Infinity;
      const expiry = age <= budget ? budget - age + 1 : Infinity;
      const timingExpiry = timingFresh ? timingBudget - timingAge + 1 : Infinity;
      const delay = Math.min(tick, expiry, timingExpiry, team?.expiresIn ?? Infinity, wake ? wake.expiresAt - now : Infinity);
      if (Number.isFinite(delay)) timer = browser.setTimeout(render, delay);
      return fresh;
    };
    return {
      render, freeze,
      pause() { freeze(); cancelClock(); },
      newerIdle(read) {
        if (timing?.[protectedActivityRead] <= read && ["working", "waiting"].includes(timing.currentState)) {
          timing = null;
          render();
        }
      },
      show(value, controller) {
        const proved = value && !value.stale && ["idle", "working", "waiting", "goals_active"].includes(value.currentState) &&
          Number.isSafeInteger(value.observedAtMs) && value.observedAtMs > 0;
        wakeFreshUntil = proved ? Math.min(Date.now(), value.observedAtMs) + refreshPolicy.activityIdleFreshMs : 0;
        if (proved) {
          snapshot = value;
          attached = controller;
          failed = false;
          timing = protectedTimingSnapshot(value, Date.now());
          timingElapsed = 0;
          timingFrozen = timingFailed = false;
        } else {
          freeze();
          timingFailed = true;
        }
        const fresh = render();
        return Boolean(proved && fresh);
      },
      fail(denied) {
        freeze();
        timingFailed = true;
        if (denied) timing = null;
        failed = true;
        attached = "";
        render();
      },
      clear() {
        cancelClock();
        snapshot = timing = null; attached = ""; failed = false; wakeFreshUntil = timingElapsed = 0;
        timingFrozen = timingFailed = false;
        renderBadge("Connecting", false, "");
        renderWork({status: {label: "Loading activity…", detail: "Loading activity…"},
          count: "", time: "", total: "Loading timing…", hidden: true});
      },
    };
  };

  const mountProtectedStop = ({page, browser, client, view, currentScope, canStop = currentScope, consume, refresh, setComposerOffers, onActivity, activityCurrent = () => true,
    memberSelected, display = mountProtectedLeadActivity({page, browser, currentScope})}) => {
    const button = page.getElementById("interrupt");
    const notice = page.getElementById("message-stop-status");
    if (!client.activity || !button && !display && !setComposerOffers) return null;
    let frontier = "", reading = null, stopping = null, timer = null, lastRead = -Infinity;
    let readAfterHistoryPending = null;
    const update = () => view?.setInterruptEnabled(canStop() && Boolean(frontier) && !stopping);
    const show = (message, failed = false) => {
      if (currentScope()) renderComposerStatus(notice, message, failed);
    };
    const cancelTimer = () => { if (timer !== null) browser.clearTimeout(timer); timer = null; };
    const schedule = (delay, passiveDelivery = false) => {
      cancelTimer();
      if (currentScope()) timer = browser.setTimeout(() => { timer = null; void read(false, passiveDelivery); }, delay);
    };
    const read = async (afterMutation = false, passiveDelivery = false) => {
      if (!currentScope() || stopping || reading) return;
      const elapsed = Date.now() - lastRead;
      if (!afterMutation && elapsed < refreshPolicy.activityActiveMs) {
        if (timer === null) schedule(refreshPolicy.activityActiveMs - elapsed, passiveDelivery);
        return;
      }
      cancelTimer();
      lastRead = Date.now();
      const request = new AbortController();
      reading = request;
      display?.freeze();
      let interval = refreshPolicy.activityActiveMs;
      let idleWithoutTiming = false;
      try {
        // Lead snapshots have five seconds and selected Member snapshots have eight.
        // Give each one second for delivery and capture the seat at dispatch.
        const timeoutMs = memberSelected() ? 9000 : 6000;
        const activity = await client.activity(AbortSignal.any([request.signal, AbortSignal.timeout(timeoutMs)]));
        if (reading !== request || !currentScope() || !activityCurrent(activity)) return;
        const available = display?.show(activity, activity[protectedControllerAttached]) ?? !activity.stale;
        const offered = activity[protectedStopFrontier];
        frontier = canStop() && typeof offered === "string" && /^[0-9a-f]{32}$/.test(offered) ? offered : "";
        setComposerOffers?.(activity[protectedComposerFrontiers], available, activity[protectedActivityRead],
          passiveDelivery, available && activity.currentState === "working" ? activity.observedAtMs : 0);
        onActivity?.(activity, passiveDelivery);
        if (available && activity.currentState === "idle") {
          interval = refreshPolicy.activityIdleMs;
          idleWithoutTiming = needsIdleActivityTiming(activity);
        }
      } catch (error) {
        if (reading === request && currentScope()) {
          frontier = "";
          const denied = [401, 403, 404].includes(error.status);
          display?.fail(denied);
          setComposerOffers?.(undefined, denied, undefined, passiveDelivery);
        }
      } finally {
        if (reading === request) {
          reading = null;
          const sooner = readAfterHistoryPending !== null && idleWithoutTiming;
          if (sooner) interval = Math.max(0, refreshPolicy.activityActiveMs - (Date.now() - lastRead));
          schedule(interval, sooner && readAfterHistoryPending);
          readAfterHistoryPending = null;
        }
        update();
      }
    };
    const readAfterHistory = (passiveDelivery = false) => {
      if (!currentScope() || stopping) return;
      if (reading) {
        readAfterHistoryPending = (readAfterHistoryPending ?? true) && passiveDelivery;
        return;
      }
      cancelTimer();
      void read(false, passiveDelivery);
    };
    button?.addEventListener("click", async () => {
      if (!canStop() || !frontier || stopping) return;
      const selection = frontier;
      reading?.abort();
      reading = null;
      const request = new AbortController();
      stopping = request;
      consume();
      update();
      view?.setInterruptPending(true);
      show("Stopping…");
      try {
        const result = await client.interrupt(selection, AbortSignal.any([request.signal, AbortSignal.timeout(65000)]));
        if (stopping !== request || !currentScope()) return;
        show(stopOutcomeMessage(result));
        frontier = "";
      } catch (error) {
        if (stopping === request && currentScope()) show(stopOutcomeMessage(error.stop, error), true);
      } finally {
        if (stopping !== request) return;
        stopping = null;
        view?.setInterruptPending(false);
        update();
        if (currentScope()) refresh();
      }
    });
    const invalidate = (clearDisplay = true, passiveDelivery = false) => {
      reading?.abort(); reading = null;
      cancelTimer();
      readAfterHistoryPending = null;
      lastRead = -Infinity;
      frontier = "";
      if (clearDisplay) display?.clear();
      else display?.freeze();
      setComposerOffers?.(undefined, false, undefined, passiveDelivery); update();
    };
    return {read, readAfterHistory, invalidate, holdOffer() {
      frontier = "";
      update();
    }, clear() {
      invalidate();
      stopping?.abort();
      stopping = null;
      frontier = "";
      view?.setInterruptPending(false);
      display?.clear();
      update();
    }};
  };

  const mountProtectedPlan = ({page, browser, assets, request, client, key, view, currentScope, composer}) => {
    const panel = page.getElementById("plan-actions");
    const select = page.getElementById("plan-select");
    if (!panel || !select) return null;
    const review = page.getElementById("plan-review");
    const approvals = page.getElementById("plan-approved-actions");
    const same = page.getElementById("plan-implement-same");
    const transfer = page.getElementById("plan-implement-new");
    const keep = page.getElementById("plan-keep-planning");
    const dialog = page.getElementById("plan-session-dialog");
    const form = page.getElementById("plan-session-form");
    const source = page.getElementById("plan-session-source");
    const status = page.getElementById("plan-session-progress");
    const announce = (message) => { if (status) { status.textContent = message; status.hidden = !message; } };
    const gateway = form?.dataset.planGateway || "";
    const token = value => /^[0-9a-f]{64}$/.test(value || "");
    const turnID = value => /^[0-9a-f]{32}$/.test(value || "");
    let offer = null, selected = null, dismissed = "", loading = null, busy = false, models = [];
    let storage;
    try { storage = browser.sessionStorage; } catch (_) {}
    const store = form && assets.createDurableAttemptStore({storage, key: `workspace-portal.protected-plan.${key}`,
      decode: (_id, value) => value?.destination && token(value.selection) && turnID(value.plan?.turn) && token(value.plan?.digest) ? value : null});
    let pending = store?.load()?.[0] || null;
    same.dataset.protectedPlanMutation = "";
    const render = () => {
      const visible = currentScope() && Boolean(pending || offer && offer.key !== dismissed);
      if (view) view.setPlanVisible(visible, false, !selected);
      else panel.hidden = !visible;
      select.hidden = Boolean(selected || pending || !offer || offer.key === dismissed);
      review.hidden = approvals.hidden = !selected && !pending;
      same.hidden = !selected?.same || Boolean(pending);
      transfer.hidden = !form || !selected?.transfer && !pending;
      keep.hidden = !selected;
      composer()?.update();
    };
    const setOffer = (value, rows = []) => {
      const entry = rows.find(row => row.itemId === value?.row && row.kind === "agentMessage");
      const valid = entry && turnID(entry.turnId) && typeof entry.text === "string" && entry.text.length;
      const same = valid && token(value.same) ? value.same : "";
      const transfer = valid && form && token(value.transfer) ? value.transfer : "";
      const key = same || transfer ? `${entry.itemId}/${same}/${transfer}` : "";
      if (key !== (offer?.key || "")) {
        offer = key ? {key, entry, same, transfer} : null;
        selected = null;
        if (source) { source.textContent = ""; source.hidden = true; }
        if (dialog?.open && !pending) dialog.close();
      }
      render();
    };
    select.addEventListener("click", async () => {
      const original = offer;
      if (!currentScope() || !original || original.key === dismissed) return;
      const digest = await sha256Hex(original.entry.text);
      if (!currentScope() || offer !== original || original.key === dismissed) return;
      selected = {same: original.same, transfer: original.transfer, text: original.entry.text,
        turn: original.entry.turnId, digest};
      render();
      (same.hidden ? transfer : same).focus();
    });
    same.addEventListener("click", () => {
      if (selected?.same) void composer()?.implementPlan({selection: selected.same, turn: selected.turn, digest: selected.digest});
    });
    keep?.addEventListener("click", () => {
      if (!offer) return;
      dismissed = offer.key;
      selected = null;
      render();
      page.getElementById("message-form")?.elements.message?.focus();
    });
    if (form && dialog) {
      const submit = form.querySelector("button[type=submit]");
      const model = form.elements.model, effort = form.elements.effort;
      const option = (value, label = value) => {
        const node = page.createElement("option"); node.value = value; node.textContent = label;
        return node;
      };
      const update = () => {
        const frozen = Boolean(pending || busy);
        for (const name of ["name", "sensitive", "browserNotificationsEnabled"]) {
          const field = form.elements[name];
          if (field) field.disabled = frozen || name === "sensitive" && field.defaultChecked;
        }
        model.disabled = effort.disabled = frozen || !models.length;
        submit.disabled = busy || !currentScope() || (!pending && (!selected?.transfer || !model.value || !effort.value));
        submit.textContent = pending && !busy ? "Check delivery" : "Create session";
      };
      const efforts = () => {
        const previous = effort.value;
        const chosen = models.find(row => row.model === model.value);
        const values = chosen?.supportedReasoningEfforts || [];
        effort.replaceChildren(...values.map(row => option(row.reasoningEffort)));
        const value = values.some(row => row.reasoningEffort === previous) ? previous : chosen?.defaultReasoningEffort;
        if (value) effort.value = value;
        update();
      };
      model.addEventListener("change", efforts);
      transfer.addEventListener("click", async () => {
        if (!currentScope() || !pending && !selected?.transfer || dialog.open) return;
        const original = selected;
        source.textContent = original?.text || "";
        source.hidden = !original;
        if (pending) {
          const saved = pending.destination;
          form.elements.name.value = saved.name;
          form.elements.creationDate.value = saved.creationDate;
          form.elements.sensitive.checked = saved.sensitive;
          form.elements.browserNotificationsEnabled.checked = saved.browserNotificationsEnabled;
          model.replaceChildren(option(saved.model));
          effort.replaceChildren(option(saved.reasoningEffort));
        }
        dialog.showModal();
        update();
        if (pending) return;
        const controller = new AbortController();
        loading?.abort(); loading = controller;
        try {
          const available = await request(`/api/models?provider=${encodeURIComponent(gateway)}`, {signal: AbortSignal.any([controller.signal, AbortSignal.timeout(10_000)])});
          if (loading !== controller || !dialog.open || !currentScope() || selected !== original || !Array.isArray(available)) return;
          const currentModel = model.value;
          models = available;
          model.replaceChildren(...models.map(row => option(row.model, row.displayName || row.model)));
          const next = models.find(row => row.model === currentModel) || models.find(row => row.isDefault);
          if (next) model.value = next.model;
          efforts();
        } catch (error) {
          if (!controller.signal.aborted && dialog.open && selected === original) announce(error.message);
        } finally {
          if (loading === controller) loading = null;
        }
      });
      dialog.querySelector("[data-dialog-close]")?.addEventListener("click", () => dialog.close());
      dialog.addEventListener("close", () => { loading?.abort(); loading = null; source.textContent = ""; announce(""); });
      form.addEventListener("submit", async event => {
        event.preventDefault();
        if (busy || !currentScope() || !pending && !selected?.transfer) return;
        const retry = Boolean(pending);
        if (!pending) {
          const destination = {
            name: form.elements.name.value, creationDate: form.elements.creationDate.value, provider: gateway,
            model: model.value, reasoningEffort: effort.value, sensitive: form.elements.sensitive.checked,
            browserNotificationsEnabled: form.elements.browserNotificationsEnabled.checked,
          };
          const attempt = {id: browser.crypto.randomUUID(), selection: selected.transfer,
            plan: {turn: selected.turn, digest: selected.digest}, destination};
          if (!store?.store(attempt)) { announce("Browser storage is unavailable; the request was not sent."); return; }
          pending = attempt;
        }
        const original = pending;
        busy = true;
        update();
        const progress = timedProgress(status, "Creating session");
        try {
          const result = await client.implementPlan(original, retry, AbortSignal.timeout(25_000));
          if (!currentScope() || pending !== original) return;
          if (result?.requestId !== original.id || result.url !== `/creations/${original.id}/`) throw new Error("Message delivery could not be confirmed.");
          store.remove(original.id);
          progress.stop();
          browser.location.assign(result.url);
        } catch (error) {
          if (currentScope() && dialog.open) progress.fail(error.message);
          else progress.stop();
        } finally {
          busy = false; update(); render();
        }
      });
    }
    render();
    return {setOffer, clear: () => setOffer(null)};
  };

  const mountProtectedLeadConversation = ({body, page, browser, assets, request: requestJSON, fetchRequest: fetchResponse}) => {
    const slug = body.dataset.session;
    const backend = body.dataset.sessionBackend;
    let scope = body.dataset.conversationScope;
    const getScope = () => scope;
    const bindingMeta = 'meta[name="protected-conversation-binding"]';
    const initialBinding = page.querySelector(bindingMeta);
    const identity = initialBinding?.content;
    const scopeToken = value => /^[0-9a-f]{64}$/.test(value || "");
    const seatPaint = new Map();
    let returningSeat = false;
    const deliveryBinding = proof => proof?.dataset.durableDelivery === "2" ?
      {selection: scopeToken(proof.dataset.deliverySelection) ? proof.dataset.deliverySelection : "", scope: ""} : null;
    let deliveryAdmission = scopeToken(identity) && initialBinding.dataset.scope === scope ? deliveryBinding(initialBinding) : null;
    let deliveryRefresh = null;
    let sendLookupRenewal = scopeToken(identity) && initialBinding.dataset.scope === scope &&
      initialBinding.hasAttribute("data-send-lookup-renewal");
    let leadLandingPending = false, leadLandingRejected = false;
    const paging = body.dataset.protectedPaging === "true";
    const turns = paging && body.dataset.protectedTurns === "true";
    const directKey = body.dataset.protectedDirectKey || "";
    const direct = paging && /^[0-9a-f]{64}$/.test(directKey);
    const composerEnabled = direct && body.dataset.protectedComposer === "true";
    const entries = page.getElementById("transcript-entries");
    const notice = page.getElementById("conversation-connection");
    const conversationPanel = page.getElementById("codex");
    const memberSelect = page.getElementById("codex-member");
    const transcript = paging || memberSelect ? page.getElementById("transcript") : null;
    const memberScopes = new Map(Array.from(memberSelect?.options || []).filter(option =>
      /^[0-9a-f]{64}$/.test(option.dataset.memberScope || "")).map(option => [option.value, option.dataset.memberScope]));
    const memberDirectKeys = new Map(Array.from(memberSelect?.options || []).filter(option =>
      /^[0-9a-f]{64}$/.test(option.dataset.memberDirectKey || "")).map(option => [option.value, option.dataset.memberDirectKey]));
    const requestedMember = () => {
      const requested = new URLSearchParams(browser.location.search).getAll("member");
      return requested.length === 0 ? "lead" : requested.length === 1 ? requested[0] : "";
    };
    if (memberSelect) memberSelect.closest("label").hidden = !memberScopes.size;
    let member = null, memberFrontier = "", readingPosition = null;
    let retired = false, recovering = false, goalView = null, protectedSettings = null;
    let bindingFence = new AbortController();
    const scopedTransport = send => async (path, options = {}) => {
      const fence = bindingFence.signal;
      fence.throwIfAborted();
      const signal = options.signal ? AbortSignal.any([options.signal, fence]) : fence;
      try {
        return await send(path, {...options, signal});
      } finally {
        signal.throwIfAborted();
      }
    };
    const request = scopedTransport(requestJSON);
    const fetchRequest = typeof fetchResponse === "function" ? scopedTransport(fetchResponse) : null;
    const readStepsBinding = proof => Boolean(fetchRequest && typeof assets.readConversationSteps === "function" &&
      scopeToken(identity) && proof?.dataset.protectedReadSteps === "1");
    let readSteps = initialBinding?.dataset.scope === scope && readStepsBinding(initialBinding);
    const requestPage = (path, options, onAdvance, timeoutMs) => {
      if (!readSteps || !onAdvance) return request(path, options);
      const stepRequest = createRequest((path, init) => assets.readConversationSteps((step, signal) => {
        const headers = new Headers(init.headers);
        headers.set("X-Workspace-Read-Step", step);
        return fetchRequest(path, {...init, headers, signal});
      }, response => response, {signal: init.signal, timeoutMs: timeoutMs ?? refreshPolicy.transcriptDeadlineMs, onAdvance}));
      return stepRequest(path, options);
    };
    let updateGoalActivity = null;
    const stopAvailable = Boolean(page.getElementById("interrupt"));
    const activityTiming = Boolean(page.getElementById("codex-duration"));
    const acceptEarlier = backend === "snajpagent" && turns;
    const client = createProtectedLeadClient({slug, scope, getScope, paging, earlier: acceptEarlier, direct, composer: composerEnabled, stop: stopAvailable,
      activity: stopAvailable || Boolean(page.getElementById("codex-work")), activityTiming, request, requestPage, onRetired: retire});
    if (!entries || !notice) return;
    if (!client || !hasTranscriptPagingHelpers(assets)) {
      entries.textContent = conversationLoadFailure;
      return;
    }
    const readMember = async (operation, target, signal, cursor, onAdvance) => {
      if (!target.scope) throw new Error(conversationLoadFailure);
      const params = new URLSearchParams({member: target.address});
      if (cursor) params.set("cursor", cursor);
      try {
        const send = operation === "team-thread" ? requestPage : request;
        const reply = await send(`${apiPath(slug, operation)}?${params}`, {
          signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
          headers: {"X-Workspace-Conversation-Scope": target.scope,
            ...(activityTiming && operation === "team-stats" ? protectedSessionTiming : {})},
          readControllerAttached: operation === "team-stats", readSendFrontier: operation === "team-stats",
          readTurnCounts: operation === "team-stats",
          readHistoryProjection: operation === "team-thread",
        }, onAdvance);
        if (operation === "team-thread") target.scopeChecked = null;
        return reply;
      } catch (error) {
        if (error.status === 404 && member === target && !signal?.aborted && activeConversation()) {
          if (error.code === "conversation_scope_retired") retire();
          // Member requests can hide other refusals behind an unqualified 404.
          // Check the lead grant at most once per ordinary transcript interval.
          else if (operation === "team-thread" && scopeToken(identity) &&
              Date.now() - (target.scopeChecked ?? -Infinity) >= refreshPolicy.transcriptMs) {
            target.scopeChecked = Date.now();
            try {
              if (body.dataset.protectedNavigation === "true") {
                await request(`${apiPath(slug, "details")}?section=repository-count`, {
                  signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
                  headers: {"X-Workspace-Conversation-Scope": scope},
                });
              } else await client.threadPage({signal});
            } catch (checkError) {
              if (signal?.aborted) target.scopeChecked = null;
              if (checkError.status === 404 && checkError.code === "conversation_scope_retired" &&
                  member === target && !signal?.aborted && activeConversation()) retire();
            }
          }
        }
        throw error;
      }
    };
    const memberClient = target => ({
      message(attempt, retry, signal) {
        if (member !== target || !target.scope || !memberDirectKeys.has(target.address)) throw changedHistory;
        const id = encodeURIComponent(`${slug}~${target.address}`);
        return request(`/codex/conversations/${id}/message`, {
          method: "POST", expectedStatus: 202, signal, mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store",
          readControllerBusy: !retry, readMemberRefusal: retry, readInputEvent: true,
          headers: {"X-Workspace-Conversation-Scope": target.scope, "X-Workspace-Send-Frontier": attempt.selection},
          body: JSON.stringify({message: attempt.message, clientUserMessageId: attempt.id, retry}),
        });
      },
      async threadPage({cursor, signal, onAdvance}) {
        if (!target.scope) throw changedHistory;
        const result = await readMember("team-thread", target, signal, cursor, onAdvance);
        if (result.member !== target.address || result.transcript?.threadId !== target.scope ||
            result.transcript.status !== "unknown" || result.transcript.assistantPreview !== undefined ||
            result.transcript.hasOlder !== (result.transcript.olderCursor != null)) {
          throw changedHistory;
        }
        result.transcript[protectedHistoryProjection] = result[protectedHistoryProjection];
        result.transcript[protectedHistoryMarkdown] = result[protectedHistoryMarkdown];
        return result.transcript;
      },
    });
    const forkDialog = page.getElementById("fork-dialog");
    const forkForm = page.getElementById("fork-form");
    const forkOpen = page.getElementById("fork-open");
    const forkOnlyMenu = forkOpen && !page.getElementById("delete-session-open") ? page.getElementById("session-actions-toggle") : null;
    const wholeFork = forkForm?.dataset.wholeSession === "true";
    const canFork = () => forkOpen && !forkOpen.disabled && !historyStale && !earlierHistory && currentGoalScope() &&
      (!member || (wholeFork && Boolean(member.scope)));
    forkOpen?.addEventListener("click", () => { if (canFork()) forkDialog?.showModal(); });
    forkDialog?.querySelector("[data-dialog-close]")?.addEventListener("click", () => forkDialog.close());
    forkForm?.addEventListener("submit", async event => {
      event.preventDefault();
      if (!canFork() || forkForm.dataset.requestLocked === "true") return;
      forkForm.dataset.requestLocked = "true";
      const controls = Array.from(forkForm.querySelectorAll("button, input, select")).filter(control => !control.disabled);
      controls.forEach(control => { control.disabled = true; });
      const progress = timedProgress(page.getElementById("fork-progress"), "Creating fork");
      try {
        const result = await client.fork(forkForm.elements.name.value, forkForm.elements.creationDate.value,
          Boolean(forkForm.elements.sensitive?.checked), forkForm.elements.browserNotificationsEnabled?.checked !== false, wholeFork);
        if (wholeFork && result.state === "held" && forkDialog.open && currentGoalScope()) {
          progress.fail("The fork is waiting. Submit the same destination again to check its progress.");
          return;
        }
        progress.stop();
        if (forkDialog.open && currentGoalScope()) browser.location.assign(result.url);
      } catch (error) {
        if (forkDialog.open && currentGoalScope()) progress.fail(error.message);
        else progress.stop();
      } finally {
        forkForm.dataset.requestLocked = "false";
        controls.forEach(control => { control.disabled = false; });
      }
    });
    const firstInput = entry => entry?.kind === "userMessage" &&
      /^event\/[1-9][0-9]*\/input_received$/.test(entry.itemId);
    const provisionalInput = entry => firstInput(entry) && entry.turnId === undefined && entry.turnStatus === undefined &&
      entry.attachments === undefined && typeof entry.text === "string";
    const history = assets.createTranscriptHistory({keyFor: (entry, index, entries) =>
      turns && firstInput(entry) ? entry.itemId : assets.transcriptEntryKey(entry, index, entries)});
    const reads = createReadScope();
    const controls = page.getElementById("history-controls");
    const older = page.getElementById("load-older");
    const repair = page.getElementById("repair-history");
    let threadID = "", newestStatus = "", sync = null;
    let historyRead = null, displayedOffer = null, retryKind = "", recoveryViews = null;
    let earlierHistory = null, latestFailed = false;
    let pendingEarlier = "", historyRefreshPending = false;
    let restoreScroll = false, rejoiningHistory = false, historyStale = false;
    let newestRead = null, lastCountRefresh = -Infinity, countRefreshPending = false;
    let newestFence = new AbortController(), historyLost = false, composer = null, clearResources = null, clearTeam = null, clearNavigation = null, clearMonitors = null, clearLimits = null, stop = null;
    let refreshRepositories, peerActivity, ircLookup;
    let activeOffers = {}, queueView = null, activitySnapshot = null;
    let activityReadNumber = 0, idleThroughActivityRead = 0;
    const changedHistory = new Error("Conversation history changed");
    const publicRows = new WeakMap();
    let workingToolRows = [], workingCaption = null;
    const workingRows = () => workingCaption ? [workingCaption, ...workingToolRows] : workingToolRows;
    const toolDetails = new WeakMap();
    let expandedTools = new Set(), toolExpansionKey = "";
    let newestGeneration = 0, publicHistory = false;
    let inPage = true, historyVisible = false, historyDispatched = false, newestApplied = false;
    const boundScope = () => body.dataset.session === slug && body.dataset.sessionBackend === backend &&
      body.dataset.conversationScope === scope &&
      (body.dataset.protectedPaging === "true") === paging &&
      (body.dataset.protectedTurns === "true") === turns && (body.dataset.protectedDirectKey || "") === directKey &&
      (body.dataset.protectedComposer === "true") === composerEnabled;
    const currentScope = () => inPage && !page.hidden && boundScope();
    const currentGoalScope = () => !retired && currentScope();
    const currentLeadScope = () => !member && currentGoalScope();
    const activeConversation = () => !retired && currentScope() && (conversationPanel?.classList.contains("active") ?? true);
    const leadConversation = () => !member && activeConversation();
    const leadHistoryActions = () => !earlierHistory && leadConversation();
    const currentHistoryScope = activeConversation;
    const handoffTab = page.getElementById("session-tab-handoff");
    const handoffNotice = page.getElementById("protected-history-handoff");
    const handoffFailure = handoffNotice?.querySelector("[role=status]");
    const goalHandoffHint = page.getElementById("goal-handoff-hint");
    const leadAttach = '[data-protected-lead-attach]';
    const hasLeadAttach = root => Boolean(root.getElementById("handoff")?.querySelector(leadAttach));
    let handoffAdmitted = hasLeadAttach(page), navigationEpoch = 0;
    const protectedLandingCurrent = () => {
      const proof = page.querySelector(bindingMeta);
      return currentHistoryScope() && scopeToken(scope) && scopeToken(identity) && proof?.content === identity &&
        proof.dataset.scope === scope && body.dataset.archived !== "true" && !body.hasAttribute("data-lifecycle-only");
    };
    const canOpenHandoff = () => protectedLandingCurrent() && !member && requestedMember() === "lead" &&
      body.dataset.protectedNavigation === "true" && handoffAdmitted && handoffTab?.isConnected &&
      !handoffTab.hidden && hasLeadAttach(page);
    const composerForm = page.getElementById("message-form"), interrupt = page.getElementById("interrupt");
    const composerView = (composerForm || interrupt) ?
      createComposerView(page.getElementById("plan-actions"), composerForm, null, interrupt) : null;
    const planView = mountProtectedPlan({page, browser, assets, request, client, view: composerView,
      key: directKey || scope, currentScope: leadHistoryActions, composer: () => composer});
    const invalidateHistoryOffer = (passiveDelivery = false) => {
      displayedOffer = null;
      planView?.clear();
      newestFence.abort();
      newestFence = new AbortController();
      composer?.update(!passiveDelivery);
    };
    const consume = () => {
      if (composerEnabled) stop?.invalidate(false);
      invalidateHistoryOffer();
    };
    const renderHistoryControls = () => {
      if (!controls) return;
      const conversation = filter !== "team" && filter !== "sessions";
      const historyFilter = conversation && (!earlierHistory || filter === "messages" || filter === "all");
      older.hidden = filter === "team" ? !roomPage?.before : !historyFilter || !history.hasOlder || history.gap || Boolean(retryKind);
      repair.hidden = !conversation || !history.repairCursor && !retryKind;
      const historyPagingHeld = Boolean(earlierHistory && !earlierHistory.bound || historyRead || pendingEarlier);
      older.disabled = historyStale || (filter === "team" ? Boolean(roomRead) : historyPagingHeld);
      repair.disabled = historyStale || historyPagingHeld;
      controls.hidden = older.hidden && repair.hidden;
    };
    const pauseHistoryReads = (passiveDelivery = false, keepRoom = false) => {
      if (!passiveDelivery) deliveryRefresh = null;
      historyDispatched = false;
      newestApplied = false;
      newestRead = null;
      lastCountRefresh = -Infinity;
      countRefreshPending = false;
      pendingEarlier = "";
      historyRefreshPending = false;
      reads.pause();
      if (!keepRoom) pauseRoomRead();
      historyRead = null;
      invalidateHistoryOffer(passiveDelivery);
      renderHistoryControls();
    };
    const withdrawEarlierHistory = () => {
      if (!earlierHistory?.bound) return;
      earlierHistory = {};
      pendingEarlier = "";
      removeSourceRows(history.rows);
      history.clear(threadID);
      if (historyStale) {
        for (const row of [...entries.children]) if (row.dataset.transcriptDateKey) row.remove();
      } else {
        paintRows();
      }
      sourceWarning();
      renderHistoryControls();
    };
    const setHistoryStale = stale => {
      historyStale = stale;
      entries.inert = stale;
      if (stale) withdrawEarlierHistory();
      renderHistoryControls();
    };
    const holdHistoryRead = (passiveDelivery = false, keepRoom = false) => {
      setHistoryStale(renderedPage);
      memberFrontier = "";
      activeOffers = {};
      pauseHistoryReads(passiveDelivery, keepRoom);
      stop?.invalidate(false, passiveDelivery);
      if (historyVisible) { reads.resume(); roomReads.resume(); }
    };
    const canCheckHistoryBinding = () => renderedPage && scopeToken(identity) && typeof fetchResponse === "function";
    const historyTransportLost = error => error[protectedHistoryTransportLoss] || [502, 504].includes(error.status);
    const removeSourceRows = rows => {
      const keys = new Set(rows.map(row => row.key));
      for (const row of [...entries.children]) {
        if (keys.has(row.dataset.transcriptEntryKey)) row.remove();
      }
    };
    const clear = (keepActivity = false, keepHistory = false, passiveDelivery = false, changedSeat = false) => {
      keepHistory = keepHistory && !earlierHistory;
      viewport?.resetInput();
      rejoiningHistory = keepHistory;
      setHistoryStale(keepHistory);
      composer?.clearActionMode();
      pauseHistoryReads(passiveDelivery);
      ircLookup?.pause();
      memberFrontier = "";
      if (!keepActivity) {
        activitySnapshot = null;
        if (member) member.activity = null;
        updateGoalActivity?.();
        stop?.invalidate(true, passiveDelivery);
      }
      if (changedSeat) queueView?.selectConversation(!member && !leadLandingPending);
      else queueView?.clear();
      if (historyVisible) { reads.resume(); roomReads.resume(); }
      retryKind = "";
      if (keepHistory) removeSourceRows([...roomRows, ...sessionRows]);
      discardRoom();
      sessionRows = [];
      sessionRead = "";
      if (keepHistory) {
        for (const node of entries.children) {
          const mounted = mountedRows.get(node);
          if (mounted?.mode) mounted.mode = updateMessageModeFooter(page, mounted.footer, mounted.mode, []);
        }
        sourceWarning();
        return;
      }
      returningSeat = false;
      if (earlierHistory) forkOpen?.removeAttribute("inert");
      earlierHistory = null;
      history.clear();
      workingToolRows = [];
      workingCaption = null;
      entries.replaceChildren();
      composer?.reconcileVisible([]);
      renderHistoryControls();
      composer?.update(!passiveDelivery);
      sourceWarning();
      renderedPage = false;
      for (const view of [...views.values(), allView]) Object.assign(view, {top: 0, follows: true, unread: false, anchors: []});
      updateOutput();
    };
    const showConnectionLoss = (message, retry) => {
      assets.renderConnectionStatus(notice, {
        status: "reconnecting", error: message, showWarning: true, lastSuccessAt: null,
      }, retry);
      notice.firstChild.textContent = message;
    };
    const retryHistory = () => {
      deliveryRefresh = null;
      sync?.retry();
    };
    const scheduleDeliveryRefresh = () => {
      // Keep the hint through SDK retries and allow one trailing refresh when
      // a second receipt arrives after the current read has started.
      if (deliveryRefresh && !deliveryRefresh.dispatched) return;
      deliveryRefresh = {dispatched: false};
      sync.scheduleRefresh(0);
    };
    const loseHistory = (keepActivity = true, passiveDelivery = false) => {
      // Fence the old result before updating the composer or clearing rows.
      historyLost = true;
      seatPaint.delete(member?.address ?? "lead");
      // The same scope can recover before an old receipt response arrives.
      composer?.pauseDeliveries();
      activeOffers = {};
      composer?.clearPreviews();
      clear(keepActivity, false, passiveDelivery);
      showConnectionLoss(conversationLoadFailure, retryHistory);
    };
    const showRetirement = (message, retry = () => {}) => {
      showConnectionLoss(message, retry);
      if (!recovering) notice.querySelector("button")?.remove();
    };
    const holdRetirement = message => {
      recovering = false;
      if (rejoiningHistory) clear();
      if (memberSelect) memberSelect.disabled = true;
      sync?.destroy();
      goalView?.invalidate?.();
      showRetirement(message);
    };
    function retire(reconnect = true) {
      if (retired) {
        if (!reconnect && recovering) holdRetirement(conversationLoadFailure);
        return;
      }
      retired = true;
      readingPosition?.cancel();
      seatPaint.clear();
      discardReturningSeat();
      if (memberSelect) memberSelect.disabled = true;
      recovering = reconnect && typeof fetchResponse === "function" && scopeToken(identity) && boundScope() &&
        (!member || Boolean(member.scope)) && composer?.reconnectSafe() !== false;
      if (recovering) {
        recoveryViews = new Map([...views, [null, allView]].map(([name, view]) => [name, {...view}]));
      }
      bindingFence.abort();
      if (forkOpen) forkOpen.disabled = true;
      if (forkDialog?.open) forkDialog.close();
      clear(false, recovering && renderedPage);
      activeOffers = {};
      composer?.pause(reconnect && boundScope());
      stop?.clear();
      peerActivity?.pause(true);
      queueView?.clear(true);
      if (recovering) goalView?.refreshAccess?.();
      protectedSettings?.suspend(true);
      clearResources?.();
      clearTeam?.();
      clearNavigation?.();
      handoffAdmitted = false;
      latestFailed = false;
      roomClosing = false;
      sourceWarning();
      clearMonitors?.();
      clearLimits?.();
      if (recovering) {
        assets.renderConnectionStatus(notice, {status: "syncing", showWarning: false}, () => sync?.retry());
        sync?.scheduleRefresh(0);
      } else {
        holdRetirement(composer?.reconnectSafe() === false ?
          "Keep this tab open to retain your unfinished attachments." : conversationLoadFailure);
      }
    }
    const readFreshBinding = async (signal, allowCurrent = false) => {
      const navigationAtDispatch = navigationEpoch;
      const selected = member;
      const path = `/${encodeURIComponent(slug)}/${selected ? `?member=${encodeURIComponent(selected.address)}` : ""}`;
      const response = await fetchResponse(path, {signal, mode: "same-origin", credentials: "same-origin",
        redirect: "manual", cache: "no-store"});
      if (response.status === 409 || response.status === 429 || response.status >= 500) {
        throw new Error(conversationReconnecting);
      }
      if (!response.ok || !response.headers.get("Content-Type")?.startsWith("text/html")) return null;
      // Parse the authorized landing in an inert fragment. Keep the existing
      // document, controls, listeners, drafts and local attachment objects.
      const landing = page.createElement("template");
      landing.innerHTML = await response.text();
      const proof = landing.content.querySelector(bindingMeta);
      if (proof?.content !== identity || !scopeToken(proof.dataset.scope) || (!allowCurrent && proof.dataset.scope === scope)) return null;
      const seats = new Map();
      for (const option of landing.content.querySelectorAll("#codex-member option[data-member-scope]")) {
        const newScope = option.dataset.memberScope;
        if (!memberScopes.has(option.value) || seats.has(option.value) || !scopeToken(newScope) ||
            (option.dataset.memberDirectKey || "") !== (memberDirectKeys.get(option.value) || "")) return null;
        seats.set(option.value, newScope);
      }
      if (seats.size !== memberScopes.size || selected && !seats.has(selected.address) ||
          proof.dataset.scope === scope && [...seats].some(([address, value]) => memberScopes.get(address) !== value)) return null;
      const team = landing.content.getElementById("team");
      const teamTab = landing.content.querySelector('[data-session-tab="team"]');
      const value = Number(teamTab?.dataset.teamCountValue);
      const teamCount = team?.dataset.protectedTeam && team.dataset.protectedRoster &&
        teamTab?.dataset.teamCountKnown === "true" && /^\d+$/.test(teamTab.dataset.teamCountValue) &&
        Number.isSafeInteger(value) ?
        {scope: team.dataset.protectedTeam, roster: team.dataset.protectedRoster, value} : null;
      return {scope: proof.dataset.scope, seats, selected, teamCount,
        teamRoster: team?.dataset.protectedRoster, teamScope: team?.dataset.protectedTeam,
        roomClosing: team?.hasAttribute("data-team-irc-closing"),
        navigationAtDispatch,
        handoff: Boolean(landing.content.getElementById("session-tab-handoff") && hasLeadAttach(landing.content)),
        readSteps: readStepsBinding(proof),
        deliveryAdmission: !selected ? deliveryBinding(proof) : null,
        sendLookupRenewal: proof.hasAttribute("data-send-lookup-renewal")};
    };
    const applyFreshBinding = binding => {
      if (!recovering || !currentScope() || requestedMember() !== (member?.address ?? "lead")) return;
      if (!binding || composer?.reconnectSafe() === false) {
        holdRetirement(conversationLoadFailure);
        return;
      }
      if (binding.selected !== member) { sync.scheduleRefresh(0); return; }
      for (const [address, next] of binding.seats) memberScopes.set(address, next);
      for (const option of memberSelect?.options || []) {
        if (memberScopes.has(option.value)) option.dataset.memberScope = memberScopes.get(option.value);
      }
      for (const control of page.querySelectorAll("[data-team-member-history]")) {
        if (memberScopes.has(control.dataset.teamMemberHistory)) {
          control.dataset.teamMemberScope = memberScopes.get(control.dataset.teamMemberHistory);
        }
      }
      if (member) { member.scope = memberScopes.get(member.address); member.scopeChecked = null; }
      scope = binding.scope;
      readSteps = binding.readSteps;
      applyRoomLanding(binding);
      deliveryAdmission = binding.deliveryAdmission;
      sendLookupRenewal = binding.sendLookupRenewal;
      leadLandingPending = leadLandingRejected = false;
      body.dataset.conversationScope = scope;
      bindingFence = new AbortController();
      threadID = newestStatus = "";
      publicHistory = historyLost = historyVisible = false;
      if (recoveryViews) {
        for (const [name, view] of recoveryViews) Object.assign(views.get(name) || allView, view);
        recoveryViews = null;
        restoreScroll = true;
      }
      retired = recovering = false;
      const count = binding.teamCount;
      if (count && count.scope === teamPanel?.dataset.protectedTeam && count.roster === teamPanel.dataset.protectedRoster) {
        updateRailCount(page, "team", "Team", {known: true, value: count.value});
      }
      if (memberSelect) {
        memberSelect.disabled = false;
        memberSelect.value = member?.address || "lead";
      }
      composer?.resumeUploads();
      goalView?.refreshAccess?.();
      selectSection();
      observeVisibility();
      composer?.reauthorizeDelivery(composer.deniedDelivery());
      sync.scheduleRefresh(0);
    };
    const toolEvent = /^event\/([1-9][0-9]*)\/tool_(started|finished)$/;
    const validToolEntry = entry => {
      const match = toolEvent.exec(entry.itemId);
      return match && entry.text === (match[2] === "started" ? "Tool started" : "Tool finished");
    };
    const toolNames = new Map([
      ["exec_command", "Run command"], ["write_stdin", "Control command"], ["apply_patch", "Apply patch"],
      ["read_file", "Read file"], ["edit_file", "Edit file"], ["list_files", "List files"], ["grep", "Search files"],
    ]);
    const toolStatuses = new Map([
      ["succeeded", "Succeeded"], ["failed", "Failed"], ["signaled", "Signaled"], ["timed_out", "Timed out"],
      ["patch_rejected", "Patch rejected"], ["io_failed", "I/O failed"], ["not_run", "Not run"], ["denied", "Denied"],
      ["cancelled", "Cancelled"], ["running", "Running"], ["outcome_unknown", "Outcome unknown"],
    ]);
    const stdinActions = new Map([
      ["poll", "Poll"], ["input", "Send input"], ["close", "Close input"],
      ["inputAndClose", "Send input and close"], ["terminate", "Terminate"],
    ]);
    const fileTypes = new Map([
      ["go", "Go"], ["markdown", "Markdown"], ["nix", "Nix"], ["python", "Python"], ["javascript", "JavaScript"],
      ["typescript", "TypeScript"], ["c", "C"], ["header", "Header"], ["json", "JSON"], ["shell", "Shell"],
      ["yaml", "YAML"], ["toml", "TOML"], ["text", "Text"],
    ]);
    const operationKeys = new Map([
      ["exec_command", ["command", "commandPrefix", "timeoutMs", "yieldMs"]],
      ["write_stdin", ["stdinAction", "yieldMs"]],
      ["apply_patch", ["paths", "addedFiles", "updatedFiles", "deletedFiles"]],
      ["read_file", ["paths", "fileName", "fileType", "startLine", "endLine"]],
      ["edit_file", ["paths", "fileName", "fileType"]],
      ["list_files", ["paths", "fileName", "fileType", "recursive", "limit"]],
      ["grep", ["paths", "fileName", "fileType", "recursive", "limit"]],
    ]);
    const toolInteger = (value, min, max) => Number.isSafeInteger(value) && value >= min && value <= max;
    const toolDetailsEncoder = new TextEncoder();
    const toolText = value => typeof value === "string" && value.length > 0 &&
      !/[\x00-\x08\x0b-\x1f\x7f-\x9f\p{Cs}]/u.test(value);
    const toolOperationFields = {
      command: ["Command", toolText],
      commandPrefix: ["Requested command prefix", value => ["git status", "git diff", "go test", "rg", "sed"].includes(value)],
      timeoutMs: ["Requested timeout", value => toolInteger(value, 1, 4294967295), value => `${value} ms`],
      yieldMs: ["Requested yield", value => toolInteger(value, 0, 4294967295), value => `${value} ms`],
      stdinAction: ["Requested action", value => stdinActions.has(value), value => stdinActions.get(value)],
      startLine: ["Requested start line", value => toolInteger(value, 1, 2147483647)],
      endLine: ["Requested end line", value => toolInteger(value, 1, 2147483647)],
      fileName: ["Requested file", value => ["README.md", "go.mod", "flake.nix"].includes(value)],
      fileType: ["Requested file type", value => fileTypes.has(value), value => fileTypes.get(value)],
      recursive: ["Requested recursive search", value => typeof value === "boolean", value => value ? "Yes" : "No"],
      limit: ["Requested limit", value => toolInteger(value, 1, 1000)],
      addedFiles: ["Requested file additions", value => toolInteger(value, 0, 256)],
      updatedFiles: ["Requested file updates", value => toolInteger(value, 0, 256)],
      deletedFiles: ["Requested file deletions", value => toolInteger(value, 0, 256)],
      paths: ["Path", value => Array.isArray(value) && value.length > 0 &&
        value.every(path => toolText(path) && !/[\n\t]/.test(path))],
    };
    const toolKeys = new Set(["itemId", "kind", "text", "timestamp", "turnId", "turnStatus", "summary", "activity", "details"]);
    const toolObject = value => Boolean(value && typeof value === "object" && !Array.isArray(value));
    const normalizeOperation = (name, operation, projected) => {
      if (!toolObject(operation)) return null;
      const allowed = operationKeys.get(name), keys = Object.keys(operation);
      if (!keys.length || keys.some(key => !allowed.includes(key) || !toolOperationFields[key][1](operation[key]))) return null;
      const {command, paths, fileName, fileType, startLine, endLine, addedFiles, updatedFiles, deletedFiles} = operation;
      const patchTotal = addedFiles + updatedFiles + deletedFiles;
      if ((!projected && (command !== undefined || paths !== undefined)) ||
          fileName !== undefined && fileType !== undefined || startLine > endLine ||
          name === "apply_patch" && !toolInteger(patchTotal, 1, 256) ||
          paths && paths.length !== (name === "apply_patch" ? patchTotal : 1)) return null;
      return Object.fromEntries(allowed.filter(key => Object.hasOwn(operation, key)).map(key => [key, operation[key]]));
    };
    const normalizeTool = (entry, projected) => {
      if (!validToolEntry(entry) || Object.keys(entry).some(key => !toolKeys.has(key))) return false;
      const {activity, summary, details} = entry;
      if (details === undefined) {
        return (summary === undefined || summary === "Tool") &&
          (activity === undefined || toolObject(activity) && Object.keys(activity).length === 0);
      }
      if (!toolNames.has(summary) || !toolObject(activity) || Object.keys(activity).length !== 1 ||
          typeof details !== "string" || details.length > 256 || toolDetailsEncoder.encode(details).length > 256) return false;
      let proof;
      try { proof = JSON.parse(details); } catch { return false; }
      if (!toolObject(proof) ||
          details !== JSON.stringify(proof).replace(/\u2028/g, "\\u2028").replace(/\u2029/g, "\\u2029")) return false;
      const [_, sequenceText, phase] = toolEvent.exec(entry.itemId);
      const sequence = Number(sequenceText);
      const {startSeq, status, durationMs, exitCode, signal, operation} = proof;
      if (!Number.isSafeInteger(sequence) || !Number.isSafeInteger(startSeq) || startSeq <= 0) return false;
      const normalized = {startSeq};
      const operationSize = operation === undefined ? 0 : 1;
      if (operationSize) {
        const checked = normalizeOperation(summary, operation, projected);
        if (!checked) return false;
        normalized.operation = checked;
      }
      if (phase === "started") {
        if (startSeq !== sequence || activity.status !== "started" || Object.keys(proof).length !== 1 + operationSize) return false;
      } else {
        if (startSeq >= sequence || !toolStatuses.has(status) || activity.status !== status ||
            !toolInteger(durationMs, 0, Number.MAX_SAFE_INTEGER)) return false;
        const exited = status === "succeeded" || status === "failed", signaled = status === "signaled";
        if (Object.keys(proof).length !== (exited || signaled ? 4 : 3) + operationSize ||
            (exited ? !toolInteger(exitCode, 0, 2147483647) : exitCode !== undefined) ||
            (signaled ? !toolInteger(signal, 1, 2147483647) : signal !== undefined)) return false;
        Object.assign(normalized, {status, durationMs, ...(exited ? {exitCode} : {}), ...(signaled ? {signal} : {})});
      }
      toolDetails.set(entry, normalized);
      entry.details = JSON.stringify(normalized);
      return true;
    };
    const toolPresentation = entry => {
      const proof = toolDetails.get(entry);
      if (!proof) return null;
      const {status, durationMs, exitCode, signal, operation} = proof;
      const lines = Object.entries(operation || {}).flatMap(([key, value]) => {
        if (key === "commandPrefix" && operation.command !== undefined ||
            key === "fileName" && operation.paths !== undefined) return [];
        const [label, , display] = toolOperationFields[key];
        if (key === "paths") return value.map(path => `${label} · ${path}`);
        return `${label} · ${display ? display(value) : value}`;
      });
      if (durationMs !== undefined) lines.push(`Duration · ${durationMs} ms`);
      if (exitCode !== undefined) lines.push(`Exit code · ${exitCode}`);
      if (signal !== undefined) lines.push(`Signal · ${signal}`);
      return {activity: {status: status ? toolStatuses.get(status) : "Started"},
        summary: toolNames.get(entry.summary), details: lines.join("\n")};
    };
    const consistentToolDetails = (existing, incoming) => {
      const previous = toolDetails.get(existing), next = toolDetails.get(incoming);
      if (!previous || !next) return true;
      const {operation: previousOperation, ...previousBase} = previous;
      const {operation, ...base} = next;
      return existing.summary === incoming.summary && JSON.stringify(previousBase) === JSON.stringify(base) &&
        Object.entries(operation || {}).every(([key, value]) => !Object.hasOwn(previousOperation || {}, key) ||
          (key === "paths" ? JSON.stringify(previousOperation.paths) === JSON.stringify(value) : previousOperation[key] === value));
    };
    const expansionKey = () => `workspace-portal.tool-details.${slug}.${scope}.${member?.scope || "lead"}`;
    const bindToolExpansion = (disclosure, id) => {
      const key = expansionKey();
      if (toolExpansionKey !== key) {
        toolExpansionKey = key;
        expandedTools = new Set();
        try {
          const saved = browser.sessionStorage.getItem(key);
          const ids = saved && saved.length <= 4096 ? JSON.parse(saved) : null;
          if (Array.isArray(ids) && ids.length <= 100) expandedTools = new Set(ids.filter(value =>
            typeof value === "string" && value.length <= 41 && toolEvent.test(value)));
        } catch (_) {}
      }
      disclosure.open = expandedTools.has(id);
      disclosure.addEventListener("toggle", () => {
        if (!disclosure.isConnected || !currentHistoryScope() || expansionKey() !== key || toolExpansionKey !== key) return;
        if (disclosure.open) expandedTools.add(id);
        else expandedTools.delete(id);
        if (expandedTools.size > 100) expandedTools.delete(expandedTools.values().next().value);
        try { browser.sessionStorage.setItem(key, JSON.stringify([...expandedTools])); } catch (_) {}
      });
    };
    const openToolEntry = entry => entry?.kind === "tool" && validToolEntry(entry) &&
      /^[0-9a-f]{32}$/.test(entry.turnId) && entry.turnStatus === undefined;
    const validHistoryAttachments = entry => entry.attachments === undefined ||
      (firstInput(entry) && Array.isArray(entry.attachments) && entry.attachments.length <= 50 &&
        entry.attachments.every(file => file && typeof file.id === "string" &&
          /^[0-9a-f-]{36}$/.test(file.id) && typeof file.name === "string" &&
          Number.isSafeInteger(file.size) && file.size >= 0 && file.state === "ready" &&
          file.downloadUrl === `/uploads/s-${slug}/${file.id}/content?conversationScope=${scope}` &&
          file.deleteUrl === undefined && file.references === undefined));
    const participantEntry = entry => {
      if (entry?.kind !== "teamMessage" || typeof entry.itemId !== "string") return false;
      const identity = /^team-irc:[0-9a-f]{32}:([1-9][0-9]{0,18})$/.exec(entry.itemId);
      const source = entry.communication;
      return Boolean(identity && validEventSequence(identity[1]) && typeof entry.text === "string" &&
        Object.keys(entry).every(key => ["itemId", "kind", "text", "timestamp", "communication"].includes(key)) &&
        toolObject(source) && source.kind === "team" &&
        Object.keys(source).every(key => key === "kind" || key === "from") &&
        (source.from === undefined || typeof source.from === "string"));
    };
    const validPublicEntry = (entry, leadFiles = false) => {
      const tool = entry?.kind === "tool";
      if (!entry || typeof entry.itemId !== "string" ||
          Object.keys(entry).some(key => key !== "itemId" && key !== "kind" && key !== "text" && key !== "timestamp" && key !== "html" &&
            !(tool && (key === "summary" || key === "activity" || key === "details")) &&
            !(leadFiles && key === "attachments" && firstInput(entry))) ||
          (entry.text !== undefined && typeof entry.text !== "string")) return false;
      if (firstInput(entry)) {
        const files = entry.attachments;
        if (files === undefined) return Boolean(entry.text);
        return validHistoryAttachments(entry) && files.length > 0 &&
          new Set(files.map(file => file.id)).size === files.length &&
          files.every(file => Object.keys(file).every(key => ["id", "name", "size", "state", "downloadUrl"].includes(key)));
      }
      if (entry.kind === "userMessage") return typeof entry.text === "string" && entry.text.length > 0 &&
        /^event\/[1-9][0-9]*\/steering_added$/.test(entry.itemId);
      if (entry.kind === "agentMessage") return /^[0-9a-f]{32}\/(0|[1-9][0-9]*)$/.test(entry.itemId);
      return tool && validToolEntry(entry) &&
        (entry.details !== undefined || entry.summary === "Tool" && toolObject(entry.activity));
    };
    const validTurnEntry = entry => {
      if (!entry || (entry.text !== undefined && typeof entry.text !== "string") ||
        !/^[0-9a-f]{32}$/.test(entry.turnId) ||
        (entry.turnStatus !== undefined && !["completed", "interrupted", "failed"].includes(entry.turnStatus))) return false;
      if (entry.turnStatus === "failed") {
        return entry.kind === "tool" ? validToolEntry(entry) : firstInput(entry) && entry.attachments === undefined;
      }
      if (!validHistoryAttachments(entry)) return false;
      switch (entry.kind) {
        case "userMessage":
          return /^(event\/[1-9][0-9]*\/(input_received|future_turn_queued|future_turn_edited|steering_added)|fork\/[0-9a-f]{32}\/user)$/.test(entry.itemId);
        case "agentMessage":
          return /^([0-9a-f]{32}\/(0|[1-9][0-9]*)|fork\/[0-9a-f]{32}\/assistant)$/.test(entry.itemId);
        case "tool":
          return validToolEntry(entry);
        default: return false;
      }
    };
    const validTurnEntries = (entries, threadId) => {
      let previousSeed = 0, localTurn = false;
      for (const entry of entries) {
        const seed = typeof entry?.itemId === "string" && entry.itemId.match(/^fork\/([0-9a-f]{32})\/([1-9][0-9]*)$/);
        if (!seed) {
          if (!validTurnEntry(entry) || (previousSeed && entry.itemId.startsWith("fork/"))) return false;
          localTurn = true;
          continue;
        }
        const ordinal = Number(seed[2]);
        if (localTurn || seed[1] !== threadId || !Number.isSafeInteger(ordinal) ||
            (previousSeed && ordinal !== previousSeed + 1) ||
            !["userMessage", "agentMessage"].includes(entry.kind) || typeof entry.text !== "string" || !entry.text ||
            Object.keys(entry).some(key => !["itemId", "kind", "text", "html"].includes(key))) return false;
        // A v3 seed has an ordinal but no execution turn. Older pages can
        // supply the preceding ordinals from the same authorized child.
        previousSeed = ordinal;
      }
      return true;
    };
    const validEarlierEntries = rows => {
      if (!Array.isArray(rows) || !rows.length || rows.length > 100) return false;
      const groups = new Map(), ids = new Set();
      let turn = "";
      for (const entry of rows) {
        if (!validTurnEntry(entry) || typeof entry.itemId !== "string" ||
            !["userMessage", "agentMessage"].includes(entry.kind) || !entry.turnStatus ||
            Object.keys(entry).some(key => !["itemId", "kind", "text", "turnId", "turnStatus", "timestamp"].includes(key)) ||
            ids.has(entry.itemId)) return false;
        if (turn !== entry.turnId && groups.has(entry.turnId) ||
            groups.has(entry.turnId) && groups.get(entry.turnId) !== entry.turnStatus) return false;
        turn = entry.turnId;
        groups.set(turn, entry.turnStatus);
        ids.add(entry.itemId);
      }
      return rows.some(entry => Boolean(entry.text));
    };
    const readPage = async (signal, cursor, onAdvance) => {
      if (retired || !currentHistoryScope()) throw new Error(conversationLoadFailure);
      const selected = member;
      const expected = selected?.scope || threadID;
      const source = selected ? memberClient(selected) : client;
      const activityAtDispatch = activityReadNumber;
      const result = await assets.readTranscriptPage({async threadPage(options) {
        const response = await source.threadPage({...options, onAdvance});
        if (!response?.threadId || expected && response.threadId !== expected) throw changedHistory;
        if (response[protectedHistoryProjection] === earlierHistoryVersion &&
            (selected || !acceptEarlier || !scopeToken(response[protectedHistoryEarlierBound]) ||
             response.status !== "unknown" || (response.metadataPending !== undefined && response.metadataPending !== false) ||
             Object.keys(response).some(key => !["threadId", "status", "entries", "hasOlder", "olderCursor", "metadataPending"].includes(key)) ||
             !validEarlierEntries(response.entries))) throw changedHistory;
        return response;
      }}, {
        signal, cursor,
        // Preserve the scoped error instead of trying an unprotected reader.
        onPageFallback: error => { throw error; },
      }).catch(error => {
        signal?.throwIfAborted();
        if (error.status || historyTransportLost(error)) throw error;
        throw changedHistory;
      });
      // Only a scoped page marked by the portal's renderer supplies HTML.
      if (!result[protectedHistoryMarkdown]) {
        for (const entry of result.entries) delete entry.html;
      } else if (result.entries.some(entry => entry.html !== undefined &&
          (typeof entry.html !== "string" || !["userMessage", "agentMessage"].includes(entry.kind)))) throw changedHistory;
      if (result.entries.some(({timestamp}) => timestamp !== undefined &&
          (typeof timestamp !== "string" || timestamp.length > 35 ||
           !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(timestamp) ||
           !Number.isFinite(Date.parse(timestamp))))) throw changedHistory;
      const projection = result[protectedHistoryProjection];
      if (projection === earlierHistoryVersion) {
        if (result.hasOlder !== (result.olderCursor != null)) throw changedHistory;
        return result;
      }
      const projected = projection === "public-v1";
      const strict = projection === "strict-v1" && !cursor;
      if (result.entries.some(entry => entry?.kind === "tool" && !normalizeTool(entry, projected))) throw changedHistory;
      if (selected) {
        if (result.entries.some(entry => entry?.kind === "teamMessage" ? !projected || !participantEntry(entry) :
            projected && (entry?.kind === "userMessage" || !validPublicEntry(entry))) ||
            projection != null && ((!projected && !strict) || result.entries.length > 100 ||
              new Set(result.entries.map(entry => entry.itemId)).size !== result.entries.length) ||
            strict && (!turns || result.assistantPreview !== undefined || result.hasOlder !== (result.olderCursor != null) ||
              !validTurnEntries(result.entries.filter(entry => !provisionalInput(entry) && !openToolEntry(entry)), result.threadId))) {
          throw changedHistory;
        }
        return result;
      }
      const active = result.status === "active" && turns;
      const firstActiveInput = active && !cursor && !result.hasOlder && provisionalInput(result.entries[0]) &&
        result.entries.slice(1).every(openToolEntry);
      if (result.legacy || (!active && result.status !== "idle") ||
          active && (result[protectedSendFrontier] || result[protectedOrdinarySend] != null ||
            Object.values(result[protectedPlanOffer] || {}).some(Boolean)) ||
          result.hasOlder !== (result.olderCursor != null) ||
          (!paging && (result.hasOlder || result.entries.length !== 2)) ||
          (turns && result.entries.length > 100) ||
          (projection != null && ((!projected && !strict) || !paging || !turns || result.assistantPreview !== undefined)) ||
          (projected ? result.entries.some(entry => !validPublicEntry(entry, true)) ||
            new Set(result.entries.map(entry => entry.itemId)).size !== result.entries.length :
          turns ? !firstActiveInput && !validTurnEntries(result.entries, result.threadId) :
            !result.entries.length || result.entries.length % 2 !== 0 ||
            result.entries.some((entry, index) => typeof entry?.text !== "string" ||
              (index % 2 === 0 ? entry.kind !== "userMessage" || !/^(?:event\/[1-9][0-9]*\/input_received|fork\/[0-9a-f]{32}\/user)$/.test(entry.itemId) :
                entry.kind !== "agentMessage" || !/^(?:[0-9a-f]{32}\/0|fork\/[0-9a-f]{32}\/assistant)$/.test(entry.itemId))))) {
        throw changedHistory;
      }
      if (turns && !projected) {
        if (firstActiveInput) result.entries[0][protectedProvisionalInput] = true;
        else bindProtectedQueueOrigins(result[protectedHistoryQueueOrigins], result.entries);
      }
      result[protectedActivityRead] = activityAtDispatch;
      return result;
    };
    const filters = Array.from(page.querySelectorAll("#transcript-filters [data-transcript-filter]"));
    const newOutput = page.getElementById("new-output");
    const views = new Map(filters.map(button => [button.dataset.transcriptFilter, {top: 0, follows: true, unread: false}]));
    const allView = {top: 0, follows: true, unread: false};
    const teamPanel = page.getElementById("team");
    const room = teamPanel?.hasAttribute("data-team-irc-automatic") ? teamPanel : null;
    const teamScope = teamPanel?.dataset.protectedTeam, roomGeneration = room?.dataset.teamIrc;
    const sourceNotice = page.getElementById("protected-transcript-source");
    const closingNotice = page.getElementById("protected-room-closing");
    const messagesFilter = filters.find(button => button.dataset.transcriptFilter === "messages");
    const closingButton = closingNotice?.querySelector("button");
    let roomClosing = Boolean(teamPanel?.hasAttribute("data-team-irc-closing"));
    let closingNavigationEpoch = navigationEpoch;
    const closingRoomCurrent = () => protectedLandingCurrent() && teamScope &&
      teamScope === teamPanel.dataset.protectedTeam && roomClosing && roomLandingCurrent() &&
      (!member || Boolean(member.scope) && memberScopes.get(member.address) === member.scope);
    const showClosingRoom = () => showRoom() && closingRoomCurrent();
    const roomReads = createReadScope();
    const communicationPanel = page.getElementById("communication");
    const communicationScope = communicationPanel?.dataset.communicationScope;
    let roomRead = null, roomPage = null, roomRows = [], roomStatus = "", roomLanding = null;
    let roomRechecking = false, roomAwaitingBoundary = false;
    let sessionRows = [], sessionRead = "";
    const showSessions = () => !member && ["all", "sessions"].includes(filter);
    const showRoom = () => ["all", "team"].includes(filter);
    const roomLandingCurrent = () => !roomLanding ||
      roomLanding.roster === teamPanel?.dataset.protectedRoster && roomLanding.team === teamPanel?.dataset.protectedTeam;
    const roomBound = () => !roomClosing && !roomLanding?.closing && roomLandingCurrent() && teamScope && roomGeneration &&
      room.hasAttribute("data-team-irc-automatic") && teamScope === room.dataset.protectedTeam &&
      roomGeneration === room.dataset.teamIrc;
    const roomCurrent = () => currentHistoryScope() && showRoom() && roomBound();
    const communicationBound = () => communicationScope && communicationScope === communicationPanel.dataset.communicationScope;
    const discardRoom = () => {
      roomPage = null;
      roomRows = [];
      roomStatus = "";
      roomRechecking = roomAwaitingBoundary = false;
    };
    const pauseRoomRead = () => {
      roomReads.pause();
      roomRead = null;
      roomAwaitingBoundary = false;
      if (roomRechecking) {
        removeSourceRows(roomRows);
        discardRoom();
      }
    };
    const invalidateRoomBinding = () => {
      pauseRoomRead();
      removeSourceRows(roomRows);
      discardRoom();
      if (historyVisible) roomReads.resume();
    };
    const applyRoomLanding = binding => {
      if (member || !binding) return;
      roomLanding = {roster: binding.teamRoster, team: binding.teamScope, closing: binding.roomClosing};
      if (!roomLandingCurrent()) {
        seatPaint.clear();
        invalidateRoomBinding();
        discardReturningSeat();
      }
    };
    // A landing refusal can withdraw the hints. It cannot prove a closure.
    const applyRecoveryLanding = binding => {
      // A landing started before navigation was denied still owns its
      // independent binding checks, but cannot restore the Handoff hints.
      if (!member && (!binding || binding.navigationAtDispatch === navigationEpoch)) {
        handoffAdmitted = binding?.scope === scope && binding.handoff === true;
      }
      const wasClosing = roomClosing;
      roomClosing = binding?.scope === scope && binding.teamScope === teamScope &&
        binding.teamRoster === teamPanel?.dataset.protectedRoster && binding.roomClosing === true;
      if (roomClosing) closingNavigationEpoch = binding.navigationAtDispatch;
      applyRoomLanding(binding);
      if (roomClosing && !wasClosing) {
        invalidateRoomBinding();
        paintRows();
        renderHistoryControls();
      }
      sourceWarning();
    };
    const roomUnavailable = "The team room is unavailable.";
    const withdrawRoomPage = (paint = paintRows) => {
      if (!roomPage) return;
      discardRoom();
      paint();
      renderHistoryControls();
      sourceWarning();
    };
    const sourceWarning = () => {
      const closing = Boolean(showClosingRoom());
      if (closingNotice) {
        closingNotice.hidden = !closing;
        closingButton.disabled = historyStale || !messagesFilter;
      }
      const messages = filter === "messages" && leadConversation();
      const coldFailure = messages && latestFailed && !history.rows.length;
      const showHandoff = canOpenHandoff() && (filter === "messages" || filter === "all") &&
        Boolean(earlierHistory?.bound || latestFailed);
      if (handoffNotice) {
        handoffNotice.hidden = !showHandoff;
        handoffFailure.hidden = !showHandoff || !latestFailed || Boolean(earlierHistory?.bound) ||
          Boolean(coldFailure && sourceNotice);
      }
      if (goalHandoffHint) {
        goalHandoffHint.hidden = !canOpenHandoff() || page.getElementById("goal-strip")?.dataset.goalField !== "true";
      }
      if (!sourceNotice) return;
      const sessionNotice = sessionRead === "failed" ? "Couldn’t load session messages." :
        sessionRead === "loaded" && !sessionRows.length ? "No session messages." : "";
      const loadingRoom = showRoom() && roomBound() && !roomPage && (roomRead || roomAwaitingBoundary) && !roomStatus;
      const earlier = earlierHistory?.bound && filter !== "team" && filter !== "sessions";
      let text = earlier ? "Only earlier messages are shown. The portal couldn’t verify the newer messages." :
        coldFailure ? "Couldn’t load the latest messages. Messages you don’t see here may already have been delivered." :
        filter === "sessions" && showSessions() ? sessionNotice :
        !closing && showRoom() && (roomGeneration || filter === "team") ?
          roomStatus || (!roomBound() ? roomUnavailable : loadingRoom ? "Loading room messages…" : "") : "";
      if (messages && (earlier || coldFailure) && closingNavigationEpoch === navigationEpoch && closingRoomCurrent()) {
        text += " The team room is closing.";
      }
      if (sourceNotice.textContent !== text) sourceNotice.textContent = text;
      sourceNotice.classList.toggle("warning", earlier || !loadingRoom);
      sourceNotice.hidden = !text;
    };
    const updateRoom = async (olderPage = false, verifiedLeadReturn = false) => {
      const parkedBinding = verifiedLeadReturn && returningSeat ? seatPaintBinding() : "";
      if (historyStale && !parkedBinding || !roomCurrent() || roomRead || olderPage && !roomPage?.before) return;
      const read = roomReads.begin(8_000);
      roomRead = read;
      renderHistoryControls();
      sourceWarning();
      const current = () => read.isCurrent() && roomRead === read && roomCurrent() &&
        (!parkedBinding || parkedBinding === seatPaintBinding());
      const paint = changed => paintRows(changed, Boolean(parkedBinding && returningSeat && historyStale));
      let stepped = false, advanced = false;
      const readRoom = (path, options) => {
        stepped = readSteps;
        return requestPage(path, options, () => {
          if (!current()) throw new DOMException("", "AbortError");
          advanced = true;
          read.renew();
        }, 8_000);
      };
      const ask = (action, extra) => sendProtectedTeamAction(action === "irc-read" ? readRoom : request, slug, teamScope, {
        action, address: "lead", irc: {generation: roomGeneration, ...extra},
      }, read.signal);
      try {
        let route, boundary, before, result, recheckNewest = false;
        for (let attempt = 0; attempt < 2; attempt++) {
          const status = await ask("irc-status");
          if (!current()) return;
          read.signal.throwIfAborted();
          const routes = sharedTeamRoomRoutes(status.routes);
          if (routes.length !== 1 || !routes[0].token || !status.boundary) throw new Error();
          if (attempt === 0) {
            route = routes[0].token;
            if (roomPage && roomPage.route !== route) withdrawRoomPage(paint);
            before = olderPage && roomPage?.route === route ? roomPage.before : 0;
          } else if (routes[0].token !== route) throw new Error();
          boundary = status.boundary;
          // The validated status should leave a full budget for the signed page.
          read.renew();
          try {
            result = await ask("irc-read", {route, boundary, before});
            break;
          } catch (error) {
            if (!current()) return;
            read.signal.throwIfAborted();
            const stale = error.status === 409 && error.code === "irc_boundary_stale";
            if (advanced || stepped && !stale) throw error;
            const mayRecover = error.status === 409 && !error.code ||
              [502, 503, 504].includes(error.status) || error.name === "TypeError";
            if (!stale && !mayRecover) throw error;
            if (attempt === 1) {
              if (stale && !recheckNewest) {
                if (!roomPage) {
                  roomAwaitingBoundary = true;
                  roomStatus = "";
                }
                return;
              }
              throw error;
            }
            // A proved boundary advance can retry the same cursor. An
            // ambiguous refusal leaves painted rows inert until fresh Newest.
            if (!stale) {
              recheckNewest = true;
              before = 0;
              roomRechecking = Boolean(roomPage);
              if (roomRechecking) paint();
            }
          }
        }
        const sameRoom = roomPage?.route === route;
        if (!current()) return;
        read.signal.throwIfAborted();
        if (result.boundary !== boundary || !Array.isArray(result.rows) ||
            result.more && (!Number.isSafeInteger(result.before) || result.before <= 0 ||
              before && result.before >= before)) throw new Error();
        const streams = new Set(result.rows.map(row => row.stream).filter(Boolean));
        const stream = streams.size === 1 ? streams.values().next().value : "";
        const incompletePage = result.streamReset || streams.size > 1 || result.rows.some(row => row.gap);
        const changedStream = sameRoom && roomPage.stream && stream && roomPage.stream !== stream;
        const interrupted = incompletePage || changedStream;
        const replacingPage = roomRechecking;
        const continuing = sameRoom && !replacingPage && !interrupted && (roomPage.stream !== "" || !roomRows.length);
        const incomplete = "Message or tool history is incomplete.";
        if (before && !continuing) {
          withdrawRoomPage(paint);
          roomStatus = incomplete;
          return;
        }
        const previous = new Map(roomRows.map(row => [row.key, row.entry]));
        const rows = new Map((continuing ? roomRows : []).map(row => [row.key, row]));
        for (const row of result.rows) {
          if (!["message", "notice"].includes(row.kind)) continue;
          if (!/^[0-9a-f]{32}$/.test(row.stream) || !Number.isSafeInteger(row.sequence) || row.sequence <= 0 ||
              !Number.isSafeInteger(row.seq) || typeof row.nick !== "string" || typeof row.text !== "string") throw new Error();
          const key = `team-irc:${row.stream}:${row.sequence}`;
          rows.set(key, {key, sequence: row.seq, entry: {kind: "teamMessage", itemId: key, text: row.text,
            communication: {kind: "team", from: row.nick}}});
        }
        const next = [...rows.values()].sort((a, b) => a.sequence - b.sequence);
        const changed = new Set(next.filter(({key, entry}) => previous.get(key)?.text !== entry.text ||
          previous.get(key)?.communication.from !== entry.communication.from).map(row => row.key));
        const first = roomPage === null;
        const nextBefore = result.more ? result.before : 0;
        const lastSeen = roomRows.at(-1)?.sequence || 0;
        // If Newest has moved past the retained window, page back from its
        // cutoff to fill the gap. Overlapping refreshes keep Older progress.
        const disjoint = continuing && !before && lastSeen > 0 && nextBefore > lastSeen;
        const gapFloor = (continuing ? roomPage.gapFloor : 0) || (disjoint ? lastSeen : 0);
        const cursor = continuing && !before && !disjoint ? Math.min(roomPage.before, nextBefore) : nextBefore;
        roomPage = {route, before: cursor, stream: incompletePage ? "" : stream || (continuing ? roomPage.stream : ""),
          gapFloor: cursor > gapFloor ? gapFloor : 0};
        roomRows = next;
        roomRechecking = roomAwaitingBoundary = false;
        roomStatus = interrupted || roomPage.gapFloor ? incomplete : "";
        for (const name of ["all", "team"]) {
          const view = views.get(name);
          if (!first && !before && changed.size && view && !view.follows) view.unread = true;
        }
        paint(changed);
      } catch (_) {
        if (!current()) return;
        discardRoom();
        roomStatus = roomUnavailable;
        paint();
      } finally {
        read.finish();
        if (roomRead === read) {
          roomRead = null;
          renderHistoryControls();
          sourceWarning();
          updateOutput();
        }
      }
    };
    let filter = filters.length ? "messages" : "all", renderedPage = false;
    if (teamPanel || communicationScope) {
      const scopedSources = new browser.MutationObserver(changes => {
        if (changes.some(change => change.target === body || change.target === initialBinding ||
            ["data-protected-team", "data-protected-roster"].includes(change.attributeName))) {
          roomClosing = false;
          seatPaint.clear();
          if (returningSeat) invalidateRoomBinding();
          discardReturningSeat();
        }
        if (!roomBound()) {
          pauseRoomRead();
          if (historyVisible) roomReads.resume();
          if (historyStale) removeSourceRows(roomRows);
          discardRoom();
        }
        if (!communicationBound()) {
          if (historyStale) removeSourceRows(sessionRows);
          sessionRows = []; sessionRead = "";
        }
        if (!retired) paintRows();
        renderHistoryControls();
        sourceWarning();
      });
      if (teamPanel) {
        scopedSources.observe(teamPanel, {attributes: true,
          attributeFilter: ["data-protected-team", "data-protected-roster", "data-team-irc", "data-team-irc-automatic"]});
      }
      if (scopeToken(identity)) {
        scopedSources.observe(body, {attributes: true, attributeFilter: ["data-session", "data-session-backend",
          "data-session-observation", "data-lifecycle", "data-lifecycle-target-id", "data-archived",
          "data-lifecycle-only", "data-protected-navigation"]});
        scopedSources.observe(initialBinding, {attributes: true, attributeFilter: ["content"]});
      }
      if (communicationScope) scopedSources.observe(communicationPanel, {attributes: true, attributeFilter: ["data-communication-scope"]});
    }
    const visible = (entry, name = filter) => member && entry.kind === "teamMessage" ?
      name === "all" || name === "messages" : transcriptEntryVisible(entry, name);
    const activeView = () => views.get(filter) || allView;
    readingPosition = transcript ? createEntryReadingPosition(browser) : null;
    let readingProjection = "";
    const protectedReadingBinding = () => {
      const address = member?.address ?? "lead";
      const proof = page.querySelector(bindingMeta);
      const roster = teamPanel?.dataset.protectedRoster;
      if (retired || !boundScope() || !scopeToken(identity) || proof?.content !== identity ||
          proof.dataset.scope !== scope || !scopeToken(scope) || address !== requestedMember() ||
          (!member && leadLandingRejected) || (teamPanel && (!teamScope || !roster || teamPanel.dataset.protectedTeam !== teamScope))) return "";
      if (member && (!scopeToken(member.scope) || memberScopes.get(address) !== member.scope ||
          [...(memberSelect?.options || [])].find(option => option.value === address)?.dataset.memberScope !== member.scope)) return "";
      return JSON.stringify([browser.location.origin, slug, backend, body.dataset.sessionObservation,
        body.dataset.lifecycle, body.dataset.lifecycleTargetId, body.dataset.archived, identity, scope, teamScope, roster, address, member?.scope]);
    };
    const mountedRows = new WeakMap();
    const updateOutput = () => { if (newOutput) newOutput.hidden = !activeView().unread; };
    const viewport = transcript && mountProtectedTranscriptViewport({
      page, browser, transcript, entries, queuePanel: page.getElementById("queue-panel"), newOutput,
      getView: activeView, current: () => historyVisible && currentHistoryScope() && !historyLost,
      onIntent: updateOutput,
      readingRow: node => {
        const row = mountedRows.get(node);
        return !earlierHistory && row?.source === "history" && row.entry !== workingCaption?.entry &&
          !workingToolRows.some(({entry}) => entry === row.entry) ? readingRowIdentity(row.entry, readingProjection) : null;
      },
      noteReadingPosition: position => {
        if (renderedPage && !earlierHistory && !historyStale && !historyLost) readingPosition.note(filter, readingProjection, position);
      },
      abortReadingRestore: () => readingPosition.abortRestore(),
    });
    const contentWithoutTimestamp = ({timestamp, timestampApproximate, ...content}) => JSON.stringify(content);
    const renderRows = (changed, reset, roomOnly = false) => {
      if (historyStale && !roomOnly) return;
      const current = new Map(), separators = new Map();
      if (!reset) {
        for (const node of entries.children) {
          if (node.dataset.transcriptEntryKey) current.set(node.dataset.transcriptEntryKey, node);
          if (node.dataset.transcriptDateKey) separators.set(node.dataset.transcriptDateKey, node);
        }
      }
      // The authorized Room result can replace its own rows beside inert paint.
      // Keep that paint out of both the History model and receipt reconciliation.
      const parkedHistory = roomOnly ? [...entries.children].filter(node => mountedRows.get(node)?.source !== "room") : [];
      const knownHistory = roomOnly ? [] : [...history.rows, ...workingRows()];
      const historyRows = filter === "team" || filter === "sessions" ? [] : knownHistory.filter(({entry}) => visible(entry));
      const earlier = earlierHistory && filter === "all";
      const visibleSessions = !roomOnly && !earlier && showSessions() ? sessionRows : [];
      const participants = new Set(historyRows.filter(({entry}) => entry.kind === "teamMessage").map(({entry}) => entry.itemId));
      for (const node of parkedHistory) participants.add(node.dataset.transcriptEntryKey);
      const sharedRoom = !earlier && showRoom() ? roomRows.filter(({key}) => !participants.has(key)) : [];
      const visibleRows = [...historyRows, ...sharedRoom, ...visibleSessions];
      const dateOccurrences = new Map();
      let lastDate = "";
      const nodes = parkedHistory;
      for (const [index, {entry, key}] of visibleRows.entries()) {
        const source = index < historyRows.length ? "history" :
          index < historyRows.length + sharedRoom.length ? "room" : "session";
        const existing = current.get(key);
        const prior = mountedRows.get(existing);
        const sameSource = prior?.source === source;
        const sameTime = sameSource && prior.entry.timestamp === entry.timestamp &&
          (prior.entry.timestampApproximate === true) === (entry.timestampApproximate === true);
        const timestamp = source === "history" ?
          (sameTime ? prior.timestamp : assets.formatTranscriptTimestamp?.(entry)) : undefined;
        if (timestamp?.dateKey && timestamp.dateKey !== lastDate) {
          lastDate = timestamp.dateKey;
          const occurrence = dateOccurrences.get(lastDate) || 0;
          dateOccurrences.set(lastDate, occurrence + 1);
          const dateKey = `${lastDate}:${occurrence}`;
          let separator = separators.get(dateKey);
          if (!separator) {
            separator = page.createElement("div");
            separator.dataset.transcriptDateKey = dateKey;
            separator.className = "transcript-date";
          }
          if (separator.textContent !== timestamp.dateLabel) separator.textContent = timestamp.dateLabel;
          nodes.push(separator);
        }
        const reusable = sameSource && (!changed.has(key) || source === "history" && !sameTime &&
          contentWithoutTimestamp(prior.entry) === contentWithoutTimestamp(entry));
        let message = existing, mounted = prior;
        if (!reusable) {
          message = page.createElement("div");
          const presentation = transcriptEntryPresentation(entry);
          const tool = entry.kind === "tool" ? toolPresentation(entry) : null;
          message.className = `message ${presentation.kind}`;
          message.dataset.transcriptEntryKey = key;
          if (presentation.team || presentation.session) {
            const label = page.createElement("div");
            label.className = presentation.session ? "message-session-label" : "message-team-label";
            label.textContent = presentation.label;
            message.append(label, page.createTextNode(entry.text));
            if (presentation.session) {
              const status = page.createElement("p");
              status.className = "muted message-session-delivery";
              status.textContent = entry.sessionDelivery;
              message.append(status);
            }
          } else {
            const activity = tool && assets.createTranscriptActivity?.(tool);
            if (activity) {
              const disclosure = activity.querySelector(".codex-activity-details");
              if (disclosure) bindToolExpansion(disclosure, entry.itemId);
              message.append(activity);
            } else renderMessageMarkdown(message, {html: entry.html, text: entry.text});
          }
          wrapPlainMessageText(message, entry);
          if (turns && entry.attachments?.length) message.append(assets.renderAttachments(entry.attachments));
          const footer = page.createElement("div");
          footer.className = "message-footer";
          if (!earlierHistory || source !== "history") {
            footer.append(assets.createTranscriptCopyButton(tool ?
              {...tool, kind: entry.kind, text: tool.activity.status} : entry));
          }
          message.append(footer);
          mounted = {source, footer, time: null};
          mountedRows.set(message, mounted);
        }
        const inert = roomRechecking && source === "room";
        if (message.inert !== inert) message.inert = inert;
        if (!reusable || !sameTime) {
          if (timestamp?.dateTime) {
            if (!mounted.time) {
              mounted.time = page.createElement("time");
              mounted.time.className = "message-time";
              mounted.footer.append(mounted.time);
            }
            updateTranscriptTimestamp(mounted.time, timestamp);
          } else if (mounted.time) {
            mounted.time.remove();
            mounted.time = null;
          }
        }
        const mode = source === "history" && !earlierHistory ? protectedChatModeLabel(entry) : "";
        mounted.mode = updateMessageModeFooter(page, mounted.footer, mounted.mode, mode ? [mode] : []);
        mounted.entry = entry;
        mounted.timestamp = timestamp;
        nodes.push(message);
      }
      const keep = new Set(nodes);
      for (const node of [...entries.children]) if (!keep.has(node)) node.remove();
      nodes.forEach((node, index) => {
        if (entries.children[index] !== node) entries.insertBefore(node, entries.children[index] || null);
      });
      if (!roomOnly && !earlierHistory) composer?.reconcileVisible(historyRows, workingCaption?.entry, knownHistory);
    };
    const paintRows = (changed = new Set(), roomOnly = false) => {
      // The response can arrive before the browser dispatches a queued scroll event.
      viewport?.captureScroll();
      renderRows(changed, false, roomOnly);
      viewport?.restore();
    };
    const clearWorkingCaption = () => {
      if (!workingCaption) return;
      workingCaption = null;
      paintRows();
    };
    const restoreView = () => {
      viewport?.resetInput();
      viewport?.restore();
      updateOutput();
    };
    const selectFilter = button => {
      if (historyStale || button.dataset.transcriptFilter === filter) return;
      readingPosition?.cancel();
      viewport?.captureScroll();
      viewport?.resetInput();
      filter = button.dataset.transcriptFilter;
      if (readSteps && (filter === "team" || filter === "sessions")) {
        pendingEarlier = "";
        reads.pause();
        reads.resume();
      }
      for (const control of filters) {
        const selected = control === button;
        control.classList.toggle("active", selected);
        control.setAttribute("aria-selected", String(selected));
        control.tabIndex = selected ? 0 : -1;
      }
      if (!showRoom()) { pauseRoomRead(); roomReads.resume(); }
      page.dispatchEvent(new browser.CustomEvent("session-transcript-filter-change", {detail: member ? "" : filter}));
      renderRows(new Set(), false);
      renderHistoryControls();
      sourceWarning();
      restoreView();
      if (showRoom()) void updateRoom();
    };
    const seatPaintBinding = () => {
      const roster = teamPanel?.dataset.protectedRoster;
      const selected = member && [...(memberSelect?.options || [])].find(option => option.value === member.address);
      if (!boundScope() || !scopeToken(identity) || page.querySelector(bindingMeta)?.content !== identity ||
          !scopeToken(scope) || !roster ||
          !teamScope || teamPanel.dataset.protectedTeam !== teamScope ||
          (!member && leadLandingRejected) ||
          (member && (!member.scope || memberScopes.get(member.address) !== member.scope ||
            selected?.dataset.memberScope !== member.scope))) return "";
      return JSON.stringify([browser.location.origin, slug, backend, body.dataset.sessionObservation,
        body.dataset.lifecycle, body.dataset.lifecycleTargetId, body.dataset.archived,
        identity, scope, teamScope, roster, member?.address ?? "lead", member?.scope]);
    };
    const rememberSeatPaint = () => {
      const address = member?.address ?? "lead";
      const binding = seatPaintBinding();
      seatPaint.delete(address);
      if (!binding || !transcript || !renderedPage || earlierHistory || historyLost)
        return;
      viewport?.captureScroll();
      const view = activeView();
      const maxNodes = 100;
      const historyNode = node => {
        if (!node) return false;
        const source = mountedRows.get(node)?.source;
        // Room and Sessions require their own proofs.
        return Boolean(node.dataset.transcriptDateKey) || source === "history" ||
          returningSeat && source === undefined;
      };
      const nodeFor = key => key && entries.querySelector(`[data-transcript-entry-key="${CSS.escape(key)}"]`);
      const visible = view.follows ? [] : view.anchors || [];
      let candidatesRemaining = maxNodes;
      let anchor;
      if (view.follows) {
        for (let node = entries.lastElementChild; node && candidatesRemaining; node = node.previousElementSibling) {
          candidatesRemaining--;
          if (node.dataset.transcriptEntryKey && historyNode(node)) { anchor = node; break; }
        }
      } else {
        for (const {key} of visible.slice(0, maxNodes)) {
          const node = nodeFor(key);
          if (historyNode(node)) { anchor = node; candidatesRemaining--; break; }
        }
      }
      if (visible.length && !anchor) return;
      const start = anchor || (view.follows ? entries.lastElementChild : entries.firstElementChild);
      const nodes = [];
      let markupRemaining = 512 * 1024;
      let descendantsRemaining = 4096;
      const keep = (node, readingRow = false) => {
        const size = node.outerHTML.length;
        const descendants = 1 + node.querySelectorAll("*").length;
        if (size > markupRemaining || descendants > descendantsRemaining || nodes.length === maxNodes) {
          if (!readingRow) return false;
          // Keep the visible slice whole and exhaust the optional context budget.
          markupRemaining = descendantsRemaining = candidatesRemaining = 0;
        } else {
          markupRemaining -= size;
          descendantsRemaining -= descendants;
        }
        nodes.push(node);
        return true;
      };
      const collect = (first, direction, count, stopBefore = null) => {
        let node = first;
        for (let i = 0; node && node !== stopBefore && i < count && candidatesRemaining; node = node[direction], i++) {
          candidatesRemaining--;
          if (!historyNode(node)) continue;
          if (!keep(node)) return null;
        }
        return node;
      };
      if (view.follows) {
        if (anchor) {
          const bounds = historyVisible && !page.hidden && transcript.clientHeight ? transcript.getBoundingClientRect() : null;
          const visibleTail = !bounds || anchor.getBoundingClientRect().bottom > bounds.top;
          let previous = anchor.previousElementSibling;
          if (visibleTail) {
            keep(anchor, true);
            while (bounds && previous && previous.getBoundingClientRect().bottom > bounds.top) {
              if (historyNode(previous)) keep(previous, true);
              previous = previous.previousElementSibling;
            }
          } else if (!keep(anchor)) previous = null;
          collect(previous, "previousElementSibling", maxNodes - nodes.length);
        }
        nodes.reverse();
      } else {
        // The viewport already captured its reading rows. Reserve those rows
        // before spending the balance on either side, even when now hidden.
        const lastVisible = nodeFor(visible.at(-1)?.key);
        const end = anchor && lastVisible &&
          (anchor.compareDocumentPosition(lastVisible) & browser.Node.DOCUMENT_POSITION_FOLLOWING) ? lastVisible : anchor;
        if (anchor) {
          for (let node = anchor; node; node = node.nextElementSibling) {
            if (historyNode(node)) keep(node, true);
            if (node === end) break;
          }
        }
        const onward = end ? end.nextElementSibling : start;
        const readingRows = nodes.splice(0);
        collect(start?.previousElementSibling, "previousElementSibling",
          Math.min(Math.floor(maxNodes / 3), maxNodes - readingRows.length));
        nodes.reverse();
        nodes.push(...readingRows);
        collect(onward, "nextElementSibling", maxNodes - nodes.length);
      }
      if (start && !nodes.some(node => node.dataset.transcriptEntryKey) &&
          filter !== "team" && filter !== "sessions") return;
      const fragment = page.createDocumentFragment();
      for (const node of nodes) {
        mountedRows.delete(node);
        for (const image of node.querySelectorAll("img")) {
          // A parked view must not start a resource read when reattached.
          if (!image.complete || !image.naturalWidth) {
            image.removeAttribute("srcset");
            image.removeAttribute("src");
          }
        }
        fragment.append(node);
      }
      const savedViews = new Map([...views, [null, allView]].map(([name, value]) =>
        [name, {...value, anchors: value.anchors?.slice(0, maxNodes)}]));
      seatPaint.set(address, {binding, fragment, filter, views: savedViews});
    };
    const restoreSeatPaint = () => {
      const address = member?.address ?? "lead";
      const saved = seatPaint.get(address);
      seatPaint.delete(address);
      if (!saved || saved.binding !== seatPaintBinding()) return;
      // These filters select their own source, shared across eligible seats.
      // Preserve the selection and let that source obtain its own proof.
      if (filter === "team" || filter === "sessions") return;
      filter = saved.filter;
      for (const control of filters) {
        const selected = control.dataset.transcriptFilter === filter;
        control.classList.toggle("active", selected);
        control.setAttribute("aria-selected", String(selected));
        control.tabIndex = selected ? 0 : -1;
      }
      for (const [name, value] of saved.views) Object.assign(views.get(name) || allView, value);
      if (!saved.fragment.childNodes.length && (filter === "team" || filter === "sessions")) return;
      returningSeat = renderedPage = true;
      setHistoryStale(true);
      entries.replaceChildren(saved.fragment);
      restoreView();
    };
    const discardReturningSeat = () => {
      if (!returningSeat) return;
      returningSeat = renderedPage = false;
      entries.replaceChildren();
    };
    page.addEventListener("session-communication-updated", event => {
      if (!communicationBound() || event.detail?.scope !== communicationScope || !currentHistoryScope() || !showSessions()) return;
      const loaded = Array.isArray(event.detail.messages);
      if (!loaded && event.detail.transient && sessionRead === "loaded" && sessionRows.length) return;
      if (historyStale && !loaded) removeSourceRows(sessionRows);
      if (historyStale && loaded) return;
      const previous = new Map(sessionRows.map(row => [row.key, row.entry]));
      sessionRead = loaded ? "loaded" : "failed";
      sessionRows = loaded ? event.detail.messages.map(message => {
        const entry = sessionCommunicationEntry(message);
        return {key: entry.itemId, entry};
      }) : [];
      const changed = new Set(sessionRows
        .filter(row => JSON.stringify(previous.get(row.key)) !== JSON.stringify(row.entry)).map(row => row.key));
      for (const name of ["all", "sessions"]) {
        const view = views.get(name);
        if (changed.size && view && !view.follows) view.unread = true;
      }
      paintRows(changed);
      sourceWarning();
      updateOutput();
    });
    closingButton?.addEventListener("click", () => {
      if (showClosingRoom() && !historyStale && messagesFilter) {
        messagesFilter.click();
        messagesFilter.focus();
      }
    });
    handoffNotice?.querySelector("button").addEventListener("click", () => {
      if (!canOpenHandoff() || !["messages", "all"].includes(filter) ||
          !(earlierHistory?.bound || latestFailed) || page.querySelector("dialog[open]")) return;
      handoffTab.click();
      handoffTab.focus();
    });
    filters.forEach((button, index) => {
      button.tabIndex = button.dataset.transcriptFilter === filter ? 0 : -1;
      button.addEventListener("click", () => selectFilter(button));
      button.addEventListener("keydown", event => {
        const step = event.key === "ArrowRight" ? 1 : event.key === "ArrowLeft" ? -1 : 0;
        const next = event.key === "Home" ? 0 : event.key === "End" ? filters.length - 1 :
          step ? (index + step + filters.length) % filters.length : -1;
        if (next < 0) return;
        event.preventDefault();
        selectFilter(filters[next]); filters[next].focus();
      });
    });
    const replaceHistory = threadId => {
      reads.pause(); reads.resume();
      historyRead = null; retryKind = "";
      displayedOffer = null;
      planView?.clear();
      history.clear(threadId);
    };
    const resetProjectionPosition = () => {
      readingPosition?.cancel();
      viewport?.resetInput();
      for (const view of [...views.values(), allView]) Object.assign(view, {top: 0, follows: true, unread: false, anchors: []});
    };
    const applyEarlierPage = (result, kind) => {
      const bound = result[protectedHistoryEarlierBound];
      const replacing = earlierHistory?.bound !== bound;
      let update;
      if (kind === "newest") {
        const newest = JSON.stringify(result.entries);
        if (!replacing && newest !== earlierHistory.newest) throw changedHistory;
        if (replacing) {
          pendingEarlier = "";
          replaceHistory(result.threadId);
          seatPaint.delete("lead");
          returningSeat = false;
          resetProjectionPosition();
        }
        earlierHistory = {bound, newest};
        forkOpen?.setAttribute("inert", "");
        if (forkDialog?.open && forkForm.dataset.requestLocked !== "true") forkDialog.close();
        threadID = result.threadId;
        workingToolRows = [];
        workingCaption = null;
        if (replacing) {
          newestStatus = "";
          activeOffers = {};
          composer?.clearActionMode();
          // Earlier rows never settle an existing receipt. Keep the delivery
          // state, but detach its previous History anchors.
          composer?.clearHistoryAnchors();
          stop?.holdOffer();
        }
        newestApplied = false;
        rejoiningHistory = restoreScroll = false;
        setHistoryStale(false);
        update = history.applyNewest(result);
        renderedPage = true;
      } else {
        if (kind !== "older" || replacing) throw changedHistory;
        const ids = new Set(history.rows.map(({entry}) => entry.itemId));
        const knownTurns = new Set(history.rows.map(({entry}) => entry.turnId));
        if (result.entries.some(entry => ids.has(entry.itemId) || knownTurns.has(entry.turnId))) throw changedHistory;
        update = history.applyOlder(result);
      }
      renderRows(update.changed, replacing);
      renderHistoryControls();
      sourceWarning();
      composer?.update(false);
      viewport?.restore();
      updateOutput();
    };
    const applyPage = (result, isCurrent, kind, requestedGeneration, passiveDelivery = false) => {
      if (!isCurrent()) return;
      if (retired || !currentHistoryScope()) return;
      const projection = result[protectedHistoryProjection];
      viewport?.captureScroll();
      if (projection === earlierHistoryVersion) {
        applyEarlierPage(result, kind);
        return;
      }
      const recoveringEarlier = Boolean(earlierHistory);
      if (recoveringEarlier && kind !== "newest") throw changedHistory;
      const projected = projection === "public-v1";
      const switching = projected !== publicHistory;
      if (!recoveringEarlier && switching && (kind !== "newest" || !projected && projection !== "strict-v1")) throw changedHistory;
      // Open rows have no sealed turn group and cannot anchor paging.
      const tools = projected ? [] : result.entries.filter(openToolEntry);
      const captions = member ? result.entries.filter(provisionalInput) : [];
      const caption = captions[0];
      if (tools.length && (kind !== "newest" || result.status !== "active" && !member)) throw changedHistory;
      if (captions.length > 1 || caption && (kind !== "newest" || !turns ||
          result.entries.some(entry => entry !== caption && entry.itemId === caption.itemId))) throw changedHistory;
      if (tools.length || caption) {
        const open = new Set([...captions, ...tools]);
        result = {...result, entries: result.entries.filter(entry => !open.has(entry))};
      }
      const replacing = switching || rejoiningHistory || recoveringEarlier;
      const savedViews = replacing && !recoveringEarlier ? [...views.values(), allView].filter(view => view.anchors?.length) : [];
      const previousKeys = savedViews.length ?
        new Map(history.rows.map(({entry, key}) => [key, entry.itemId])) : null;
      if (replacing) {
        // Cursors belong to their original reader and scope. Replace the
        // displayed snapshot once a current Newest has passed validation.
        replaceHistory(result.threadId);
        if (recoveringEarlier) {
          pendingEarlier = "";
          resetProjectionPosition();
        }
      }
      earlierHistory = null;
      if (recoveringEarlier) forkOpen?.removeAttribute("inert");
      if (paging || member) {
        const rowContent = entry => {
          const {html: _html, ...content} = entry;
          if (turns) delete content.attachments;
          return JSON.stringify(content);
        };
        const toolMarkerContent = entry => {
          const {activity: _activity, summary: _summary, details: _details, ...marker} = entry;
          return rowContent(marker);
        };
        const previous = new Map(history.entries.map(entry => [entry.itemId, entry]));
        const generation = kind === "newest" ? ++newestGeneration : 0;
        const reconciled = result.entries.map(entry => {
          const existing = previous.get(entry.itemId);
          const priorGeneration = existing && publicRows.get(existing);
          const samePublicAssistant = projected && priorGeneration !== undefined &&
            entry.kind === "agentMessage" && existing.kind === "agentMessage";
          const promoted = !projected && provisionalInput(existing) && firstInput(entry) &&
            Boolean(entry.turnId) && ["completed", "interrupted"].includes(entry.turnStatus);
          const equal = !existing || rowContent(existing) === rowContent(entry);
          if (!equal && !promoted) {
            const sameToolMarker = entry.kind === "tool" && existing.kind === "tool" &&
              toolMarkerContent(existing) === toolMarkerContent(entry) && consistentToolDetails(existing, entry);
            if (sameToolMarker && kind !== "newest") return existing;
            if (!sameToolMarker && !samePublicAssistant) throw changedHistory;
            if (kind !== "newest") {
              // Older cursors can finish after a newer view of the same assistant row.
              if (priorGeneration > requestedGeneration) return existing;
              throw changedHistory;
            }
          }
          if (projected) publicRows.set(entry, equal ? priorGeneration ?? generation : generation);
          return entry;
        });
        result = {...result, entries: reconciled};
      }
      threadID = result.threadId;
      const {changed, reset} = kind === "older" ? history.applyOlder(result) :
        kind === "repair" ? history.applyRepair(result) : history.applyNewest(result);
      if (previousKeys) {
        const nextKeys = new Map(history.rows.map(({entry, key}) => [entry.itemId, key]));
        for (const view of savedViews) {
          view.anchors = view.anchors.map(({key, offset}) =>
            ({key: previousKeys.has(key) ? nextKeys.get(previousKeys.get(key)) : key, offset})).filter(({key}) => key);
        }
      }
      if (switching) publicHistory = projected;
      if (kind === "newest") {
        const previous = new Map(workingToolRows.map(row => [row.key, row.entry]));
        workingToolRows = tools.map(entry => ({entry, key: assets.transcriptEntryKey(entry)}));
        for (const {key, entry} of workingToolRows) {
          if (JSON.stringify(previous.get(key)) !== JSON.stringify(entry)) changed.add(key);
        }
        if (caption && (caption.itemId !== workingCaption?.key || caption.text !== workingCaption.entry.text ||
            caption.html !== workingCaption.entry.html)) changed.add(caption.itemId);
        workingCaption = caption ? {entry: caption, key: caption.itemId} : null;
      }
      if (kind === "newest" && renderedPage && !returningSeat && !reset) {
        const changedRows = [...history.rows, ...workingRows()].filter(({key}) => changed.has(key));
        for (const [name, view] of views.size ? views : [["all", allView]]) {
          if (!view.follows && changedRows.some(({entry}) => visible(entry, name))) view.unread = true;
        }
      }
      if (!isCurrent() || !currentHistoryScope()) return;
      const restoredHistory = historyStale;
      if (kind === "newest") {
        rejoiningHistory = false;
        returningSeat = false;
        setHistoryStale(false);
        queueView?.resumePreviews();
        composer?.observeNewest([...result.entries, ...tools, ...captions]);
      }
      renderRows(changed, reset || replacing);
      let restoredReadingPosition = false;
      if (kind === "newest") {
        renderedPage = true;
        readingProjection = result[protectedHistoryProjection] || "protected-page";
        readingPosition?.bind(protectedReadingBinding());
        const saved = readingPosition?.take(filter, readingProjection);
        const point = matchReadingAnchor(saved, readingProjection, result.entries, history.rows, visible);
        if (point || saved?.tail) {
          restoredReadingPosition = true;
          Object.assign(activeView(), {follows: !point, unread: false, anchors: point ? [point] : []});
          viewport?.resetInput();
        }
        if (restoreScroll) {
          if (forkOpen && wholeFork) forkOpen.disabled = false;
          viewport?.resetInput();
          restoreScroll = false;
        }
      }
      if (kind === "newest") {
        const leadStatusChanged = !member && result.status !== newestStatus;
        if (leadStatusChanged) {
          newestStatus = result.status;
          if (forkOpen && !wholeFork) {
            forkOpen.disabled = result.status === "active";
            if (forkOpen.disabled && forkDialog?.open && forkForm.dataset.requestLocked !== "true") forkDialog.close();
          }
        }
        const activity = member ? member.activity : activitySnapshot;
        const refreshIdleTiming = !newestApplied && (member || result.status === "idle") && needsIdleActivityTiming(activity);
        newestApplied = true;
        if (refreshIdleTiming) stop?.readAfterHistory(passiveDelivery);
        else if (leadStatusChanged || restoredHistory) void stop?.read(false, passiveDelivery);
        const value = result[protectedSendFrontier];
        const ordinary = result[protectedOrdinarySend];
        const activityAtDispatch = result[protectedActivityRead];
        const newerWork = activity?.[protectedActivityRead] > activityAtDispatch &&
          (activity.currentState === "working" || activity.currentState === "goals_active");
        displayedOffer = result.status === "idle" && !newerWork && paging && !history.gap &&
          /^[0-9a-f]{64}$/.test(value || "") && (ordinary == null || ordinary === "1") ?
          {selection: value, ordinary: ordinary === "1"} : null;
        if (!member && result.status === "idle") {
          // A verified idle page supersedes Activity reads already dispatched
          // at Newest start, even when their replies arrive after this page.
          idleThroughActivityRead = Math.max(idleThroughActivityRead, activityAtDispatch);
          activityDisplay?.newerIdle(idleThroughActivityRead);
          if ((activeOffers.read ?? 0) <= idleThroughActivityRead) activeOffers = {};
          if (!activeOffers.steer && !activeOffers.followUp) composer?.observeActionOffers();
        }
        retryKind = "";
        planView?.setOffer(result.status === "idle" && !projected && ordinary == null ? result[protectedPlanOffer] : null, result.entries);
        composer?.update(!passiveDelivery);
        if (!member && (reset || changed.size)) protectedSettings?.refresh();
      }
      renderHistoryControls();
      if (recoveringEarlier) sourceWarning();
      viewport?.restore();
      updateOutput();
      return restoredReadingPosition;
    };
    const pageCursor = kind => kind === "older" ? history.olderCursor : history.repairCursor;
    const readEarlier = async kind => {
      if (retired || historyStale || !currentHistoryScope() || historyRead) return;
      const cursor = pageCursor(kind);
      if (!cursor) return;
      if ((readSteps || earlierHistory) && newestRead) {
        pendingEarlier ||= kind;
        renderHistoryControls();
        return;
      }
      const version = history.repairVersion;
      const requestedGeneration = newestGeneration;
      const read = reads.begin(assets.refreshPolicy?.transcriptDeadlineMs);
      historyRead = read;
      const retryMember = retryKind === kind ? member : null;
      retryKind = "";
      const isCurrent = () => historyRead === read && read.isCurrent() && currentHistoryScope() && !retired;
      const samePage = () => isCurrent() && version === history.repairVersion && cursor === pageCursor(kind);
      renderHistoryControls();
      try {
        if (retryMember) {
          // A timeout can retire the strict reader's paging lane.
          const newest = await readPage(read.signal, undefined, read.renew);
          if (!isCurrent()) return;
          read.signal.throwIfAborted();
          const projection = newest[protectedHistoryProjection];
          if (projection === "public-v1" || publicHistory && projection === "strict-v1") {
            if (publicHistory && newestGeneration !== requestedGeneration) return;
            if (publicHistory !== (projection === "public-v1")) invalidateHistoryOffer();
            // Publishing the new reader retires this Older read, but keeps the selected member.
            applyPage(newest, () => member === retryMember, "newest");
          }
          if (!samePage()) return;
        }
        const result = await readPage(read.signal, cursor, read.renew);
        if (!samePage()) return;
        read.signal.throwIfAborted();
        applyPage(result, isCurrent, kind, requestedGeneration);
        retryKind = "";
      } catch (error) {
        if (!samePage()) return;
        displayedOffer = null;
        composer?.update();
        if (earlierHistory) {
          if ([401, 403, 404].includes(error.status)) {
            loseHistory(false);
          } else {
            withdrawEarlierHistory();
            showConnectionLoss(conversationReconnecting, retryHistory);
          }
          sync.scheduleRefresh(0);
        } else if (error.code === "transcript_reset_required") {
          loseHistory();
          sync.scheduleRefresh(0);
        } else if (error.code === "transcript_cursor_expired") {
          history.invalidateCursor();
          sync.scheduleRefresh(0);
        } else if ((member || publicHistory) && error[protectedHistoryRetry] || !member &&
            (read.error(error)?.name === "TimeoutError" || historyTransportLost(error) && !canCheckHistoryBinding())) {
          if (member) clearWorkingCaption();
          planView?.clear();
          retryKind = kind;
        } else if (historyTransportLost(error) || error.status === 503 && canCheckHistoryBinding()) {
          holdHistoryRead();
          showConnectionLoss(conversationReconnecting, () => sync?.retry());
          sync?.scheduleRefresh(0);
        } else {
          loseHistory();
        }
      } finally {
        read.finish();
        if (historyRead === read) {
          historyRead = null;
          renderHistoryControls();
          if (historyRefreshPending) {
            historyRefreshPending = false;
            sync?.scheduleRefresh(0);
          }
        }
      }
    };
    older?.addEventListener("click", () => {
      viewport?.pauseFollowing();
      void (filter === "team" ? updateRoom(true) : readEarlier("older"));
    });
    repair?.addEventListener("click", () => {
      viewport?.pauseFollowing();
      void readEarlier(history.repairCursor ? "repair" : retryKind);
    });
    const setComposerOffers = (offers, verified = false, read, passiveDelivery = false, observedAt = 0) => {
      if (earlierHistory) return;
      if (read !== undefined && read <= idleThroughActivityRead) return;
      const offered = value => /^[0-9a-f]{64}$/.test(value || "") ? value : "";
      const turn = /^[0-9a-f]{32}$/.test(offers?.turn || "") ? offers.turn : "";
      activeOffers = {followUp: offered(offers?.followUp), steer: turn ? offered(offers?.steer) : "", turn, read, observedAt};
      if (verified || activeOffers.steer || activeOffers.followUp) composer?.observeActionOffers();
      composer?.update(!passiveDelivery);
    };
    const activityClient = client.activity && {...client, async activity(signal) {
      const selected = member;
      if (!selected) {
        const read = ++activityReadNumber;
        const snapshot = await client.activity(signal);
        return {...snapshot, [protectedActivityRead]: read};
      }
      try {
        const result = await readMember("team-stats", selected, signal);
        const row = result?.members?.length === 1 ? result.members[0] : null;
        if (member !== selected || signal?.aborted || row?.address !== selected.address || row.snapshot?.threadId !== selected.scope) throw changedHistory;
        const offer = result[protectedSendFrontier];
        memberFrontier = row.snapshot.currentState === "idle" && /^[0-9a-f]{64}$/.test(offer || "") ? offer : "";
        composer?.update();
        return {...row.snapshot, [protectedControllerAttached]: result[protectedControllerAttached],
          [protectedTurnCounts]: result[protectedTurnCounts]};
      } catch (error) {
        if (member === selected && !signal?.aborted) { memberFrontier = ""; composer?.update(); }
        throw error;
      }
    }};
    const activityDisplay = mountProtectedLeadActivity({page, browser, currentScope: activeConversation,
      peerWork: () => peerActivity?.view(), refreshQueueWait: () => queueView?.refreshWait()});
    if (activityDisplay) peerActivity = mountProtectedPeerActivity({page, browser, request, slug, memberScopes,
      selected: () => member, currentScope: activeConversation, onChange: activityDisplay.render});
    stop = mountProtectedStop({page, browser, client: activityClient || client, view: composerView, display: activityDisplay,
      currentScope: activeConversation, memberSelected: () => Boolean(member),
      canStop: leadHistoryActions, consume, refresh: retryHistory,
      setComposerOffers: composerEnabled ? setComposerOffers : null,
      activityCurrent: snapshot => member || snapshot[protectedActivityRead] > idleThroughActivityRead ||
        !["working", "goals_active"].includes(snapshot.currentState),
      onActivity: (snapshot, passiveDelivery) => {
        const working = snapshot.currentState === "working" || snapshot.currentState === "goals_active";
        const previous = member ? member.activity : activitySnapshot;
        if (member) member.activity = snapshot;
        else activitySnapshot = snapshot;
        const completed = previous?.currentState === "working" && snapshot.currentState === "idle";
        if (previous?.currentTurnId !== snapshot.currentTurnId) lastCountRefresh = -Infinity;
        const needsCounts = turns && !snapshot.stale && snapshot.currentState === "working" &&
          /^[0-9a-f]{32}$/.test(snapshot.currentTurnId || "") &&
          !(snapshot[protectedTurnCounts] === true && hasProtectedTurnCounts(snapshot));
        if (completed) {
          countRefreshPending = false;
          if (passiveDelivery) scheduleDeliveryRefresh();
          else sync?.scheduleRefresh(0);
        } else if (needsCounts && !newestRead && Date.now() - lastCountRefresh >= 2 * refreshPolicy.activityActiveMs) {
          lastCountRefresh = Date.now();
          countRefreshPending = renderedPage;
          if (passiveDelivery) scheduleDeliveryRefresh();
          else sync?.scheduleRefresh(0);
        }
        if (member) return;
        updateGoalActivity?.();
        queueView?.refreshWait();
        if (working) {
          displayedOffer = null;
          planView?.clear();
          composer?.update(!passiveDelivery);
        }
        if (!leadLandingPending) void queueView?.read(false, false, passiveDelivery);
      }});
    const refresh = (queueChanged, sent, attempt) => {
      if (queueChanged === true) queueView?.changed(sent, attempt);
      void stop?.read(true);
      retryHistory();
      if (sent && attempt && !attempt.action && !attempt.plan && attempt.delivery !== "followUp") {
        sync?.scheduleRefresh(0);
      }
    };
    const observeLead = () => {
      if (!boundScope()) { retire(false); return; }
      if (retired) return;
      ircLookup?.refresh();
      const visible = currentHistoryScope();
      composer?.setUploadMetadataActive(leadConversation());
      if (visible !== historyVisible) {
        historyVisible = visible;
        if (visible) {
          reads.resume();
          roomReads.resume();
          if (!restoreScroll) restoreView();
          activityDisplay?.render();
          queueView?.resumePaint();
          sync?.scheduleRefresh(0);
          composer?.update();
          void composer?.refreshUploads();
        } else {
          latestFailed = false;
          viewport?.resetInput();
          queueView?.pause();
          setHistoryStale(renderedPage);
          pauseHistoryReads();
          composer?.pause(false, inPage && !member);
          activitySnapshot = null;
          if (member) member.activity = null;
          stop?.invalidate(false);
          activityDisplay?.pause();
          peerActivity?.pause();
        }
      }
      sourceWarning();
      if (!visible) {
        updateGoalActivity?.();
        return;
      }
      if (!historyDispatched) return;
      void peerActivity?.refresh();
      void stop?.read();
      if (!member && !leadLandingPending) void queueView?.read();
    };
    browser.addEventListener("focus", observeLead);
    page.addEventListener("session-section-change", observeLead);
    sync = assets.createConversationSync({
      eventStream: false,
      window: browser,
      document: page,
      read: async (signal, {renewDeadline} = {}) => {
        if (recovering) {
          if (requestedMember() !== (member?.address ?? "lead")) return null;
          return {binding: await readFreshBinding(signal)};
        }
        if (!currentHistoryScope() || requestedMember() !== (member?.address ?? "lead")) {
          void refreshRepositories?.();
          return null;
        }
        if ((readSteps || earlierHistory) && historyRead) {
          historyRefreshPending = true;
          return null;
        }
        const fence = newestFence.signal;
        const passiveDelivery = Boolean(deliveryRefresh);
        if (deliveryRefresh) deliveryRefresh.dispatched = true;
        const leadLanding = !member && leadLandingPending;
        const denied = !passiveDelivery && canCheckHistoryBinding() ? composer?.deniedDelivery() : null;
        const denial = denied && denied.due <= Date.now() ? denied : null;
        const read = {countRefresh: countRefreshPending, deliveryRefresh};
        countRefreshPending = false;
        newestRead = read;
        let provedLeadLanding = false;
        try {
          const currentRead = AbortSignal.any([signal, fence]);
          // Reuse the normal refresh cycle to verify a new admission after
          // denial. A successful old-grant History page alone is insufficient.
          currentRead.throwIfAborted();
          const checkBinding = leadLanding || Boolean(denial);
          const pending = checkBinding ? readFreshBinding(currentRead, true).catch(() => undefined) :
            readPage(currentRead, undefined, renewDeadline);
          if (!leadLanding) composer?.refreshDeliveries(bindingFence.signal, passiveDelivery);
          // Dispatch the scoped page or its required binding before optional reads.
          if (!historyDispatched) {
            historyDispatched = true;
            void peerActivity?.refresh();
            if (!leadLanding) {
              void stop?.read();
              if (!member) void queueView?.read();
            }
          }
          void refreshRepositories?.();
          const sendBinding = checkBinding ? await pending : null;
          currentRead.throwIfAborted();
          if (checkBinding) applyRecoveryLanding(sendBinding);
          if (sendBinding?.scope === scope) readSteps = sendBinding.readSteps;
          if (leadLanding && sendBinding !== undefined) {
            leadLandingRejected = sendBinding === null;
            provedLeadLanding = sendBinding?.scope === scope;
            if (provedLeadLanding) deliveryAdmission = sendBinding.deliveryAdmission;
            if (leadLandingRejected) {
              readingPosition?.cancel();
              seatPaint.clear();
              if (returningSeat) {
                invalidateRoomBinding();
                discardReturningSeat();
              }
            }
            composer?.update(false);
          }
          if (sendBinding && sendBinding.scope !== scope) return {fence, denial, leadLanding, sendBinding};
          if (leadLanding && sendBinding) composer?.refreshDeliveries(bindingFence.signal, passiveDelivery);
          const resultRead = checkBinding ? readPage(currentRead, undefined, renewDeadline) : pending;
          if (leadLanding && !fence.aborted && !signal.aborted) {
            void stop?.read();
            if (provedLeadLanding) {
              queueView?.revealConversation();
              void queueView?.read();
            } else if (leadLandingRejected) queueView?.clear(true);
          }
          const result = await resultRead;
          return {result, fence, ...read, denial, leadLanding, sendBinding, passiveDelivery};
        } catch (error) {
          if (fence.aborted || signal.aborted || !currentHistoryScope() ||
              requestedMember() !== (member?.address ?? "lead")) return null;
          const denied = [401, 403, 404].includes(error.status);
          if (error.status === 401 || error.status === 403) {
            handoffAdmitted = false;
            roomClosing = false;
          }
          latestFailed = !member;
          sourceWarning();
          const changed = error === changedHistory || error.code === "transcript_reset_required";
          if (denied || changed) readingPosition?.cancel();
          const unavailable = error.status === 503 && !error[protectedHistoryRetry];
          const transient = historyTransportLost(error) || unavailable;
          const verifyingEarlierBinding = Boolean(earlierHistory) && !denied;
          if ((transient || verifyingEarlierBinding) && canCheckHistoryBinding()) {
            if (verifyingEarlierBinding) {
              withdrawEarlierHistory();
            } else {
              const keepRoom = provedLeadLanding && returningSeat && unavailable && !error.code && roomBound();
              holdHistoryRead(passiveDelivery, keepRoom);
              if (provedLeadLanding) {
                if (keepRoom && !read.countRefresh) void updateRoom(false, true);
                throw error;
              }
            }
            const proofFence = newestFence.signal;
            const proof = readFreshBinding(AbortSignal.any([signal, proofFence]), true);
            const binding = await (verifyingEarlierBinding ? proof.catch(() => null) : proof);
            if (proofFence.aborted || signal.aborted || !currentHistoryScope()) return null;
            applyRecoveryLanding(binding);
            if (binding?.scope === scope) {
              if (verifyingEarlierBinding) {
                if (historyStale) {
                  setHistoryStale(false);
                  paintRows();
                }
                if (!read.countRefresh && leadConversation()) void updateRoom();
              }
              throw error;
            }
            if (binding) { retire(); return {binding}; }
            // A generic refusal does not establish continued authority.
            loseHistory(true, passiveDelivery);
          } else if (historyTransportLost(error)) {
            holdHistoryRead(passiveDelivery);
          } else if (earlierHistory || changed || denied || transient || member && !error[protectedHistoryRetry]) {
            loseHistory(!denied, passiveDelivery);
            // A cold History refusal clears Room rows. Recheck the visible
            // Room through its own scope and boundary on this refresh.
            if (unavailable && !error.code && (!leadLanding || provedLeadLanding) &&
                !read.countRefresh && leadConversation()) void updateRoom();
          } else {
            if (member && error[protectedHistoryRetry]) clearWorkingCaption();
            displayedOffer = null;
            planView?.clear();
            composer?.update(!passiveDelivery);
          }
          throw error;
        } finally {
          if (newestRead === read) newestRead = null;
        }
      },
      apply: (reply, {isCurrent}) => {
        if (reply && "binding" in reply) { if (isCurrent()) applyFreshBinding(reply.binding); return; }
        if (!reply || reply.fence.aborted || !currentHistoryScope() ||
            requestedMember() !== (member?.address ?? "lead")) return;
        const {denial, sendBinding} = reply;
        const reauthorized = isCurrent() && sendBinding?.selected === member &&
          (reply.leadLanding && leadLandingPending || denial && denial === composer?.deniedDelivery());
        if (reauthorized && sendBinding.scope !== scope) {
          retire();
          applyFreshBinding(sendBinding);
          return;
        }
        if (!reply.result) return;
        let restoredReadingPosition;
        try {
          restoredReadingPosition = applyPage(reply.result, isCurrent, "newest", undefined, reply.passiveDelivery);
          if (isCurrent()) latestFailed = false;
          sourceWarning();
          if (!reply.countRefresh) void updateRoom();
        } catch (error) {
          readingPosition?.cancel();
          loseHistory(true, reply.passiveDelivery);
          throw error;
        }
        if (isCurrent() && deliveryRefresh === reply.deliveryRefresh) deliveryRefresh = null;
        if (historyLost && isCurrent() && currentScope() && !retired) {
          historyLost = false;
          if (restoredReadingPosition) viewport?.restore();
          composer?.update(!reply.passiveDelivery);
          ircLookup?.refresh();
          // The sync lane may already have completed a fenced cycle internally.
          assets.renderConnectionStatus(notice, {status: "connected"}, retryHistory);
        }
        if (reauthorized && isCurrent() && currentHistoryScope()) {
          if (!member) {
            sendLookupRenewal = sendBinding.sendLookupRenewal;
            leadLandingPending = false;
          }
          composer?.reauthorizeDelivery(denial);
          composer?.update();
        }
        if (reply.leadLanding && !reauthorized && !leadLandingRejected) {
          // History can be valid while the optional write landing is unavailable.
          // The Queue still has to re-establish its own authority.
          void queueView?.read();
        }
        if (pendingEarlier && isCurrent() && currentHistoryScope()) {
          const kind = pendingEarlier;
          pendingEarlier = "";
          renderHistoryControls();
          void readEarlier(kind);
        }
      },
      onStateChange: state => {
        if (retired) {
          if (recovering && state.showWarning) showRetirement(conversationReconnecting, refresh);
          return;
        }
        if (state.status === "offline") deliveryRefresh = null;
        if (historyLost) return;
        if (!historyStale && (state.status === "offline" ||
            state.status === "reconnecting" && !state.httpStatus && (!earlierHistory || earlierHistory.bound))) {
          holdHistoryRead(Boolean(deliveryRefresh));
        }
        if (state.showWarning && (state.status === "offline" || state.status === "reconnecting" &&
            (historyStale || !state.httpStatus || [502, 503, 504].includes(state.httpStatus)))) {
          showConnectionLoss(conversationReconnecting, refresh);
        } else if (state.showWarning && state.status === "reconnecting") {
          showConnectionLoss(conversationLoadFailure, refresh);
        } else {
          assets.renderConnectionStatus(notice, {status: state.status, showWarning: false}, refresh);
        }
      },
    });
    if (direct || memberDirectKeys.size) {
      const current = () => !historyStale && !historyLost && (member ?
        activeConversation() && Boolean(member.scope && memberDirectKeys.get(member.address)) :
        direct && !leadLandingPending && leadConversation());
      const selectedTarget = key => requestedMember() === (member?.address ?? "lead") &&
        page.querySelector(bindingMeta)?.content === identity &&
        (member ? Boolean(member.scope && memberDirectKeys.get(member.address) === key) : !leadLandingRejected && key === directKey);
      const verifiedLanding = scopeToken(identity) && scopeToken(scope) && initialBinding.dataset.scope === scope;
      // Local draft retention uses the outgoing mounted owner. A member URL
      // or a hidden page can already be in effect when the selection changes.
      const deliveryDraftAccess = () => deliveryAdmission && !member && !retired && boundScope() &&
        !historyLost && !leadLandingRejected &&
        page.querySelector(bindingMeta)?.content === identity ?
        {owner: identity, scope, selection: deliveryAdmission.selection, admission: deliveryAdmission} : null;
      const deliveryAccess = () => leadConversation() && requestedMember() === "lead" ? deliveryDraftAccess() : null;
      const deliveryClient = (binding, queueSequence = false) => assets.createConversationClient({id: slug, basePath: "/codex",
          fetch(path, options) {
            const current = deliveryAccess();
            if (current?.scope !== binding.scope || current.owner !== binding.owner ||
                current.admission !== binding.admission) throw new Error("Delivery scope changed");
            const headers = new Headers(options.headers);
            headers.set("X-Workspace-Conversation-Scope", binding.scope);
            if (queueSequence) headers.set("X-Workspace-Delivery-Receipts", "queue-sequence");
            return fetchResponse(path, {...options, headers, mode: "same-origin", credentials: "same-origin",
              redirect: "error", cache: "no-store"});
          },
        });
      // Only a landing that advertises durable Send owns this inbox.
      const supportsDelivery = verifiedLanding && deliveryAdmission && typeof fetchResponse === "function" &&
        typeof assets.createConversationClient === "function" &&
        typeof deliveryClient(null).admitDeliveryV2 === "function";
      const deliveryRecord = value => {
        if (value.receipt &&
            (value.mode === "steer" && (value.receipt.eventKind !== "steering_added" || !/^[0-9a-f]{32}$/.test(value.receipt.turnId)) ||
             value.mode === "queue" && value.receipt.eventKind !== "future_turn_queued")) {
          throw new Error("Delivery event changed");
        }
        return {id: value.clientUserMessageId, scope: value.scope, state: value.state, sequence: value.sequence, mode: value.mode,
          droppable: value.mode !== undefined && value.state === "queued",
          event: value.receipt && {id: `event/${value.receipt.eventSequence}/${value.receipt.eventKind}`,
            kind: value.receipt.eventKind, turn: value.receipt.turnId}};
      };
      const deliveryOptions = (binding, signal) => ({
        scope: binding.admission.scope || undefined,
        signal: signal ? AbortSignal.any([signal, AbortSignal.timeout(refreshPolicy.transcriptDeadlineMs)]) :
          AbortSignal.timeout(refreshPolicy.transcriptDeadlineMs),
      });
      const verifyInbox = (binding, value) => {
        if (!scopeToken(value.scope) || binding.admission.scope && binding.admission.scope !== value.scope) {
          throw new Error("Delivery inbox changed");
        }
        return value;
      };
      const deliveryAPI = supportsDelivery && {
        validSelection: scopeToken,
        missing: error => error.status === 404 && error.code === "delivery_not_found",
        refused: error => error.status === 400 && error.code === "delivery_invalid" ||
          error.status === 409 && error.code === "delivery_conflict",
        async list(binding, signal) {
          const value = verifyInbox(binding, await deliveryClient(binding, true).deliveriesV2(deliveryOptions(binding, signal)));
          return {rows: value.entries.map(deliveryRecord), scope: value.scope, modes: value.modes,
            selection: value.canEnqueue && value.modes.includes("send") ? value.selection : ""};
        },
        async lookup(binding, id, signal) {
          const value = verifyInbox(binding, await deliveryClient(binding).deliveryV2(id, deliveryOptions(binding, signal)));
          return deliveryRecord(value);
        },
        async admit(binding, entry) {
          const value = verifyInbox(binding, await deliveryClient(binding).admitDeliveryV2({
            version: 2, clientUserMessageId: entry.id, message: entry.message, selection: deliverySelection(entry),
            mode: deliveryMode(entry), ...(entry.turn ? {turnId: entry.turn} : {}),
          }, deliveryOptions(binding)));
          return deliveryRecord(value);
        },
        async drop(binding, id) {
          const value = verifyInbox(binding, await deliveryClient(binding).dropDeliveryV2(id, deliveryOptions(binding)));
          return deliveryRecord(value);
        },
        label(row) {
          if (row.dropping) return "Dropping message…";
          return {waiting: "Waiting to send", submitting: "Submitting…", unconfirmed: "Portal acceptance could not be confirmed.",
            queued: "Waiting for delivery", dispatching: "Sending…", pending: "Message delivery is pending.",
            sent: "Accepted", not_sent: "Not sent", unknown: "Message delivery could not be confirmed.",
            withdrawal_unconfirmed: "Message withdrawal could not be confirmed.",
            withdrawn: "Message dropped."}[row.state];
        },
      };
      const uploadClient = page.getElementById("message-uploads") && assets.createUploadClient &&
        assets.createUploadClient(`/uploads/s-${encodeURIComponent(slug)}`, {
          fetch: (path, options) => {
            if (!leadConversation() || earlierHistory && (options.method || "GET") !== "GET") {
              return Promise.reject(Object.assign(new Error("File is unavailable"), {status: 403}));
            }
            const headers = new Headers(options.headers);
            headers.set("X-Workspace-Conversation-Scope", scope);
            return fetchRequest(path, {...options, headers});
          },
          XMLHttpRequest: browser.XMLHttpRequest ? class extends browser.XMLHttpRequest {
            send(content) {
              if (!leadHistoryActions()) { this.dispatchEvent(new Event("abort")); return; }
              this.setRequestHeader("X-Workspace-Conversation-Scope", scope);
              return super.send(content);
            }
          } : undefined,
        });
      // A lookup-only landing has the delivery control but can omit the queue
      // markup. Use the same receipt rows and Drop action on that landing.
      const deliveryControl = page.getElementById("message-check-delivery");
      if (scopeToken(identity) && deliveryControl && !page.getElementById("queue-panel") && deliveryControl.parentElement) {
        const panel = page.createElement("section"), heading = page.createElement("h3"), list = page.createElement("ol");
        panel.id = "queue-panel";
        panel.className = "queue-panel";
        panel.hidden = true;
        heading.textContent = "Message delivery";
        list.id = "queue-list";
        panel.append(heading, list);
        deliveryControl.before(panel);
      }
      queueView = mountProtectedQueue({page, browser, assets, client, currentScope: leadConversation, composer: () => composer,
        canWrite: Boolean(page.getElementById("message-form")), activity: () => activitySnapshot});
      composer = mountProtectedDirectComposer({
        page, browser, client, assets, key: directKey, currentScope: current, ownsScope: () => !retired && boundScope(),
        getScope: () => member ? member.scope : scope, canRenew: () => !member && sendLookupRenewal,
        uploadClient, memberDirect: memberDirectKeys.size > 0, onRetired: retire,
        hasNewest: () => renderedPage && !historyStale,
        hasFreshNewest: () => newestApplied,
        frontier: () => member ? memberFrontier : displayedOffer?.ordinary ? "" : displayedOffer?.selection || "",
        ordinaryFrontier: () => !member && displayedOffer?.ordinary ? displayedOffer.selection : "",
        composerOffers: composerEnabled ? () => member ? null : activeOffers : null,
        consume: () => { if (member) memberFrontier = ""; else consume(); }, refresh, presentPending: queueView?.presentPending,
        holdPreview: () => !historyVisible || historyStale,
        historyDisplayOnly: () => Boolean(earlierHistory),
        selectedTarget, paintLocal: () => verifiedLanding && !historyLost && activeConversation(), deliveryAPI, deliveryAccess, deliveryDraftAccess,
        onDeliverySent: scheduleDeliveryRefresh,
      });
    }
    const goalStepMarker = body.dataset.protectedReadSteps === "1";
    const goalReadSteps = goalStepMarker && scopeToken(identity) && initialBinding.dataset.scope === scope &&
      initialBinding.dataset.protectedReadSteps === "1";
    const goalStepBindingCurrent = () => (body.dataset.protectedReadSteps === "1") === goalStepMarker;
    new browser.MutationObserver(() => {
      if (!boundScope()) retire(false);
      else if (!goalStepBindingCurrent()) goalView?.invalidate();
    }).observe(body, {attributes: true, attributeFilter: ["data-session", "data-session-backend",
      "data-conversation-scope", "data-protected-paging", "data-protected-turns", "data-protected-direct-key",
      "data-protected-composer", "data-protected-read-steps"]});
    const goalStrip = page.getElementById("goal-strip");
    if (goalStrip && typeof fetchRequest === "function" &&
        typeof assets.createConversationClient === "function" && typeof assets.mountGoalView === "function") {
      const goalScopeCurrent = () => currentLeadScope() && goalStepBindingCurrent();
      const scopedFetch = (path, options = {}) => {
        if (!goalScopeCurrent()) return Promise.reject(new Error(conversationLoadFailure));
        const headers = new Headers(options.headers);
        if (headers.has("X-Workspace-Conversation-Scope") && headers.get("X-Workspace-Conversation-Scope") !== scope) {
          return Promise.reject(new Error(conversationLoadFailure));
        }
        headers.set("X-Workspace-Conversation-Scope", scope);
        return fetchRequest(path, {...options, headers, mode: "same-origin", credentials: "same-origin",
          redirect: "error", cache: "no-store"});
      };
      const goals = assets.createConversationClient({id: slug, basePath: "/codex", fetch: scopedFetch, readSteps: goalReadSteps});
      const scopedGoal = call => async (...args) => {
        try { return await call(...args); }
        catch (error) {
          if (currentLeadScope() && error.status === 404 && error.code === "conversation_scope_retired") retire();
          throw error;
        }
      };
      const canWrite = () => currentLeadScope() && goalStrip.dataset.goalWrite === "true";
      const canReadField = () => currentLeadScope() && goalStrip.dataset.goalField === "true";
      const goalField = scopedGoal(goals.goalField);
      const goalPageWithObjective = goalStrip.dataset.goalObjectiveAuto === "true" &&
        typeof goals.goalPageWithObjective === "function" ? scopedGoal(goals.goalPageWithObjective) : undefined;
      const goalPageWithDetails = goalReadSteps && goalStrip.dataset.goalObjectiveAuto === "true" &&
        typeof goals.goalPageWithDetails === "function" ? scopedGoal(goals.goalPageWithDetails) : undefined;
      const activityExpires = () => activitySnapshot?.observedAtMs + refreshPolicy.activityActiveFreshMs;
      const working = () => currentLeadScope() && !activitySnapshot?.stale && activitySnapshot?.currentState === "working" &&
        Number.isSafeInteger(activitySnapshot.observedAtMs) && activitySnapshot.observedAtMs > 0 && Date.now() <= activityExpires();
      const goalBusy = () => Object.assign(new Error("The current turn is still running."), {code: "goal_busy"});
      // The shared dialog owns per-row permissions and disabled states. Apply
      // the active-turn restriction without invalidating its read or draft.
      const blockedControls = ["set", "edit", "save", "resume", "clear"]
        .map(action => page.getElementById(`goal-${action}`)).filter(Boolean);
      const resume = page.getElementById("goal-resume");
      const paintLegacyGoalActivity = () => {
        const blocked = working() && canWrite();
        for (const control of blockedControls) {
          if (blocked) control.setAttribute("aria-disabled", "true");
          else control.removeAttribute("aria-disabled");
        }
        if (idleHint) {
          const message = resume && !resume.hidden && !resume.disabled
            ? "The conversation is still running. You can resume this goal when it finishes."
            : "Wait for the current turn to finish before changing the goal.";
          if (idleHint.textContent !== message) idleHint.textContent = message;
          idleHint.hidden = !blocked;
        }
      };
      let expiry = null;
      updateGoalActivity = () => {
        if (expiry !== null) browser.clearTimeout(expiry);
        // Recompute access when the sample expires even if the next Activity read fails.
        expiry = working() && canWrite() ?
          browser.setTimeout(updateGoalActivity, Math.max(1, activityExpires() - Date.now() + 1)) : null;
        goalView?.refreshAccess?.();
        paintLegacyGoalActivity();
      };
      const stopBusyAction = event => {
        if (!working()) return;
        event.preventDefault();
        event.stopImmediatePropagation();
      };
      for (const control of blockedControls) control.addEventListener("click", stopBusyAction, true);
      page.getElementById("goal-edit-form")?.addEventListener("submit", stopBusyAction, true);

      goalView = assets.mountGoalView({document: page, isCurrent: goalScopeCurrent,
        confirm: text => browser.confirm(text), directory: {
          goalPage: scopedGoal(goals.goalPage), accounting: goalStrip.dataset.goalAccounting === "true", selectedDetails: true,
          goalPageWithObjective, goalPageWithDetails, goalField, canReadField, canWrite, isWorking: working,
          readEditObjective: selection => working() ? Promise.reject(goalBusy()) : goalField({...selection, field: "objective"}),
          canEditObjective: () => canWrite() && canReadField() && Boolean(page.getElementById("goal-policy")),
          mutateGoalDirectory: scopedGoal(async (change, options) => {
            if (working() && change.action !== "pause") throw goalBusy();
            return goals.mutateGoalDirectory(change, options);
          }),
        }});
      // The expanded dialog owns the Activity hints for rows and footer actions.
      const idleHint = page.querySelector("#goal-dialog .codex-goal-entries") ? null : page.getElementById("goal-idle-hint");
      if (resume && idleHint) {
        new browser.MutationObserver(paintLegacyGoalActivity).observe(resume, {attributes: true, attributeFilter: ["hidden", "disabled"]});
      }
      updateGoalActivity();
    }
    protectedSettings = createSettingsPopup({protectedOptions: {
      page, browser, assets, current: currentLeadScope, bound: () => !retired && boundScope(), slug, getScope, request, fetchRequest,
    }});
    clearResources = mountProtectedResources({
      body, page, browser, assets, request, bound: () => !retired && boundScope(),
      isRetired: () => retired, onRetired: retire,
    });
    ircLookup = mountProtectedIRCLookup({
      page, browser, assets,
      currentSeat: () => activeConversation() && !historyLost && (!member || member.scope) ? member?.address || "lead" : "",
      currentTeamScope: () => teamPanel?.dataset.protectedTeam,
      send: (teamScope, payload, signal) => sendProtectedTeamAction(request, slug, teamScope, payload, signal),
    });
    clearTeam = mountProtectedTeam({body, page, browser, assets, request, currentScope: () => !retired && currentScope(), openMember});
    clearMonitors = mountProtectedMonitors({
      page, browser, assets, request, slug, getScope, current: () => !retired && boundScope(),
    });
    if (body.dataset.protectedNavigation === "true") {
      const navigation = mountProtectedNavigation({page, browser, assets, request, slug, getScope, current: currentGoalScope,
        bound: () => !retired && boundScope(), retire,
        onDenied: () => {
          navigationEpoch++;
          handoffAdmitted = false;
          sourceWarning();
        },
        canRefreshCount: () => !currentHistoryScope() || historyDispatched});
      clearNavigation = navigation.clear;
      refreshRepositories = navigation.refresh;
    }
    const rail = mountSessionRail(page, browser, readingPosition?.flush);
    const tabs = rail.sessionTabs.map(tab => tab.dataset.sessionTab);
    const activateSettingsHash = mountSettingsTabs(page, browser);
    function openMember(address, memberScope) {
      if (retired || (address !== "lead" && (!memberScope || memberScopes.get(address) !== memberScope))) return;
      const target = new URL(browser.location.href);
      target.search = "";
      if (address !== "lead") target.searchParams.set("member", address);
      target.hash = "codex";
      if (target.href !== browser.location.href) {
        readingPosition?.flush();
        browser.history.pushState(null, "", target.href);
      }
      selectSection();
    }
    const selectMember = () => {
      const address = requestedMember();
      if (retired) {
        if (address !== (member?.address ?? "lead")) {
          seatPaint.clear();
          clear(false, false, true);
          if (memberSelect) memberSelect.value = address;
        }
        return false;
      }
      if (address === (member?.address ?? "lead")) return false;
      rememberSeatPaint();
      // Remove the outgoing DOM before the next seat becomes current.
      entries.replaceChildren();
      composer?.rememberDeliveryDraft();
      member = address === "lead" ? null : {address, scope: memberScopes.get(address)};
      latestFailed = false;
      deliveryAdmission = null;
      sendLookupRenewal = false;
      leadLandingPending = !member && direct && scopeToken(identity) && typeof fetchResponse === "function";
      if (leadLandingPending) handoffAdmitted = false;
      memberFrontier = "";
      const memberKey = member?.scope && memberDirectKeys.get(address);
      conversationPanel?.toggleAttribute("data-protected-member-composer", Boolean(memberKey));
      composer?.selectTarget(member ? memberKey || "" : directKey, member ? memberClient(member) : client);
      if (memberSelect) memberSelect.value = address;
      conversationPanel?.toggleAttribute("data-protected-member", Boolean(member));
      const hideFork = Boolean(member && (!wholeFork || !member.scope));
      if (forkOpen) forkOpen.hidden = hideFork;
      if (forkOnlyMenu) forkOnlyMenu.hidden = hideFork;
      if (forkDialog?.open) forkDialog.close();
      if (member) protectedSettings?.suspend();
      else protectedSettings?.resume();
      goalView?.refreshAccess?.();
      const planDialog = page.getElementById("plan-session-dialog");
      if (planDialog?.open) planDialog.close();
      composer?.pause();
      stop?.clear();
      peerActivity?.pause(true);
      clear(false, false, false, true);
      invalidateHistoryOffer();
      threadID = newestStatus = "";
      publicHistory = historyLost = false;
      restoreSeatPaint();
      page.dispatchEvent(new browser.CustomEvent("session-transcript-filter-change", {detail: member ? "" : filter}));
      assets.renderConnectionStatus(notice, {status: "connected"}, refresh);
      return true;
    };
    memberSelect?.addEventListener("change", () => openMember(memberSelect.value, memberScopes.get(memberSelect.value)));
    const selectSection = () => {
      const changed = selectMember();
      readingPosition?.bind(protectedReadingBinding());
      if (!rail.activateResourceHash()) {
        rail.activateSessionTab(activateSettingsHash() ? "settings" :
          sessionTabFromLocation(browser.location, tabs, rail.defaultSessionTab));
      }
      if (changed) {
        sync.retry();
        sync.scheduleRefresh(0);
      }
    };
    browser.addEventListener("hashchange", selectSection);
    browser.addEventListener("popstate", selectSection);
    selectSection();
    if (!tabs.length) observeLead();
    const observeVisibility = () => {
      if (page.hidden || !inPage) readingPosition?.flush();
      observeLead();
      if (!currentScope()) {
        protectedSettings?.suspend(!boundScope());
      } else if (!member) protectedSettings?.resume();
    };
    browser.addEventListener("pagehide", () => {
      inPage = false;
      if (!historyVisible) composer?.pause();
      observeVisibility();
    });
    browser.addEventListener("pageshow", () => { inPage = true; observeVisibility(); });
    page.addEventListener("visibilitychange", observeVisibility);
    clearLimits = mountProtectedLimits({page, browser, assets, request, slug, getScope,
      current: currentLeadScope, bound: () => !member && !retired && boundScope(), retire});
    return {sendFrontier: () => {
      if (!leadConversation()) displayedOffer = null;
      return displayedOffer?.ordinary ? "" : displayedOffer?.selection || "";
    }};
  };

  const createPiConversationScope = ({body, fetchRequest}) => {
    const backend = body.dataset.sessionBackend, scope = body.dataset.conversationScope || "";
    const session = body.dataset.session, member = body.dataset.selectedMember || "lead";
    let epoch = 0, invalid = false;
    const current = () => !invalid && backend === "pi" && /^pi-workflow-v1:[0-9a-f]{64}$/.test(scope) &&
      body.dataset.sessionBackend === backend && body.dataset.conversationScope === scope &&
      body.dataset.session === session && (body.dataset.selectedMember || "lead") === member;
    const refuse = () => { throw new Error("Session identity changed. Reload the session."); };
    return {scope, backend, current, get epoch() { return epoch; },
      invalidate() { if (!invalid) { invalid = true; epoch++; } },
      fetch(path, options = {}) {
        if (backend !== "pi") return fetchRequest(path, options);
        if (!current()) return Promise.reject(new Error("Session identity changed. Reload the session."));
        const headers = new Headers(options.headers);
        if (headers.has("X-Workspace-Conversation-Scope") && headers.get("X-Workspace-Conversation-Scope") !== scope) refuse();
        headers.set("X-Workspace-Conversation-Scope", scope);
        return fetchRequest(path, {...options, headers});
      },
      uploadXMLHttpRequest(Base = globalThis.XMLHttpRequest) {
        if (backend !== "pi") return Base;
        return class extends Base {
          send(body) {
            if (!current()) {
              // An unsent native XHR need not emit abort when abort() is called.
              this.dispatchEvent(new Event("abort"));
              return;
            }
            this.setRequestHeader("X-Workspace-Conversation-Scope", scope);
            return super.send(body);
          }
        };
      },
      eventsPath(path) {
        if (backend !== "pi") return path;
        if (!current()) return null;
        const [base, query = ""] = path.split("?");
        const params = new URLSearchParams(query);
        if (params.has("conversationScope")) refuse();
        params.set("conversationScope", scope);
        return `${base}?${params}`;
      }};
  };

  const createPiWorkflowPage = ({body, roots, fetchRequest, storage, createQuestionCard, onChange,
    pageScope = createPiConversationScope({body, fetchRequest}),
    load = () => import("/static/pi-workflow-ui.js?v=4")}) => {
    let current = null, key = "", blockedKey = "", generation = 0, loading = null, destroyed = false, conversation = null;
    const descriptor = () => {
      if (!pageScope.current()) return null;
      try {
        const value = JSON.parse(body.dataset.piWorkflow);
        if (!value || Object.keys(value).sort().join(",") !== "backend,basePath,member,namespace" ||
            value.backend !== "pi" || value.basePath !== `/api/sessions/${body.dataset.session}` ||
            !/^\/api\/sessions\/\d{4}-\d{2}-\d{2}-[a-z0-9][a-z0-9-]*$/.test(value.basePath) ||
            value.member !== (body.dataset.selectedMember || "lead") ||
            !/^(?:lead|[a-z][a-z0-9]{0,31}[0-9]+)$/.test(value.member) ||
            value.namespace !== pageScope.scope) return null;
        return value;
      } catch (_) { return null; }
    };
    const unmount = () => {
      generation++;
      const previous = current; current = null; loading = null; key = "";
      if (previous) { previous.destroy(); onChange?.(); }
    };
    async function refresh(options = {}) {
      if (destroyed) return;
      const value = descriptor();
      const nextKey = value ? JSON.stringify([value.basePath, value.member, value.namespace]) : "";
      if (!value || nextKey === blockedKey) { unmount(); return; }
      if (nextKey !== key) {
        unmount(); key = nextKey;
        const expected = generation;
        loading = load().then(({mountPiWorkflows}) => {
          if (destroyed || generation !== expected) return;
          const latest = descriptor();
          if (!latest || JSON.stringify([latest.basePath, latest.member, latest.namespace]) !== nextKey) { unmount(); return; }
          current = mountPiWorkflows({descriptor: value, roots, fetchRequest: pageScope.fetch, storage, createQuestionCard, conversation, onChange});
        }).catch(() => { if (generation === expected) unmount(); });
        await loading;
        return; // Mount already starts its automatic no-store read.
      }
      const expected = generation;
      await loading;
      if (!destroyed && generation === expected) await current?.refresh(options);
    }
    return {refresh, updateConversation(value) { conversation = value; current?.updateConversation(value); }, checkRequest(id) { return current?.checkRequest(id); }, invalidate() { blockedKey = key; unmount(); }, destroy() { destroyed = true; unmount(); }};
  };

  const mountSessionLifecycle = ({body, client, pageReads, pageLeaving = () => false,
                                  loadAutoArchive = () => {}, autoArchiveState = () => null, protectedSession = false}) => {
    const slug = body.dataset.session;
    let lifecycleTargetId = body.dataset.lifecycleTargetId || "";
    const lifecycleTargets = createLifecycleTargetState({targetId: lifecycleTargetId, targetIdentityVersion: 2,
      slug, lifecycle: body.dataset.lifecycle, archived: body.dataset.archived === "true", threadId: body.dataset.rootThreadId || ""});
    const refreshLifecycleTarget = snapshot => {
      if (!snapshot) return;
      const current = lifecycleTargets.refresh(snapshot);
      lifecycleTargetId = current.targetId;
      body.dataset.lifecycleTargetId = current.targetId;
      body.dataset.lifecycle = current.lifecycle;
      const pending = body.dataset.pendingLifecycle || "";
      const archive = document.getElementById("archive-session-open");
      if (archive) archive.hidden = pending ? pending !== "archive" : current.archived;
      const revive = document.getElementById("revive-session-open");
      if (revive) revive.hidden = Boolean(pending) || !current.archived;
      const hold = document.getElementById("auto-archive-hold-label");
      if (hold) hold.hidden = current.archived;
      const warning = document.getElementById("revive-abandoned-warning");
      if (warning) warning.hidden = current.lifecycle !== "abandoned";
    };

    const lifecycleStatus = document.getElementById("lifecycle-operation-status");
    const lifecycleTitle = document.getElementById("lifecycle-operation-title");
    const lifecycleDetail = document.getElementById("lifecycle-operation-detail");
    const lifecycleRetry = document.getElementById("lifecycle-operation-retry");
    let pendingLifecycle = body.dataset.pendingLifecycle || "";
    let lifecycleKind = pendingLifecycle;
    let lifecycleObservedAt = 0;
    let lifecycleClock = null;
    let lifecyclePollTimer = null, lifecycleGeneration = 0;
    let archiveCancelError = "";
    let lastLifecycleOperation = {state: "idle"};
    let archivePageReloading = false, archiveCompletionRead = null;
    // Polling decodes a new object even for the same retry authority. Diagnostic
    // text/timestamps may refresh while the journal check is in flight.
    const lifecycleRetryState = ({kind, receiptId, state, phase, code, options, currentTarget}) =>
      JSON.stringify({kind, receiptId, state, phase, code, options, currentTarget});
    const reconcileCompletedArchive = payload => {
      if (archivePageReloading) return true;
      const target = payload?.currentTarget;
      if (pendingLifecycle !== "archive" || payload?.pendingLifecycle !== "" ||
          target?.slug !== slug || !target.archived || target.location !== "archive") return false;
      archivePageReloading = true;
      pendingLifecycle = "";
      body.dataset.pendingLifecycle = "";
      stopLifecycleTimers();
      refreshLifecycleTarget(target);
      if (lifecycleStatus) lifecycleStatus.hidden = true;
      if (lifecycleRetry) lifecycleRetry.hidden = true;
      location.reload();
      return true;
    };
    const refreshArchiveCompletion = async () => {
      if (archivePageReloading) return true;
      if (pendingLifecycle !== "archive" || !pageReads) return false;
      if (pageReads.paused || pageLeaving()) throw new DOMException("Archive status check was canceled.", "AbortError");
      if (!archiveCompletionRead) {
        const observedOperation = lifecycleRetryState(lastLifecycleOperation);
        const read = pageReads.begin(refreshPolicy.detailsDeadlineMs);
        archiveCompletionRead = client.details({signal: read.signal}).then(payload => {
          if (!read.isCurrent() || lifecycleRetryState(lastLifecycleOperation) !== observedOperation) {
            throw new DOMException("Archive status check was canceled.", "AbortError");
          }
          return reconcileCompletedArchive(payload);
        }).finally(() => { read.finish(); archiveCompletionRead = null; });
      }
      return archiveCompletionRead;
    };
    const lifecycleOperationBelongsToPage = (kind, operation) => lifecycleOperationMatches(
      kind, lifecycleTargetId, pendingLifecycle, operation,
    );
    const operationForRetry = async (kind) => {
      let operation = lastLifecycleOperation;
      if (kind === "archive" || !lifecycleOperationBelongsToPage(kind, operation)) operation = await client.operation();
      if (kind === "archive" && await refreshArchiveCompletion()) return null;
      refreshLifecycleTarget(operation.currentTarget);
      if (operation.code === "target_changed") {
        const error = new Error(operation.error || "Review the current session and confirm it again.");
        Object.assign(error, {code: "target_changed", currentTarget: operation.currentTarget, receiptId: operation.receiptId});
        throw error;
      }
      if (!lifecycleOperationBelongsToPage(kind, operation)) {
        throw new Error("This operation belongs to an older session. Reload the page before continuing.");
      }
      return operation;
    };

    const setLifecycleActionsDisabled = (disabled) => {
      for (const id of ["archive-session-open", "revive-session-open", "revive-session-retry", "delete-session-open"]) {
        document.getElementById(id)?.toggleAttribute("disabled", disabled);
      }
    };
    const stopLifecycleTimers = () => {
      ++lifecycleGeneration; // An outstanding poll can still settle after cancellation.
      if (lifecycleClock !== null) clearInterval(lifecycleClock);
      if (lifecyclePollTimer !== null) clearTimeout(lifecyclePollTimer);
      lifecycleClock = null;
      lifecyclePollTimer = null;
    };
    const clearBrowserThreadStorage = (deletedThreadId) => {
      if (!deletedThreadId) return;
      let localStorage = null;
      let sessionStorage = null;
      try { localStorage = globalThis.localStorage; } catch (_error) {}
      try { sessionStorage = globalThis.sessionStorage; } catch (_error) {}
      clearThreadStorage(localStorage, slug, deletedThreadId);
      clearThreadStorage(sessionStorage, slug, deletedThreadId);
    };
    const archiveFailure = document.getElementById("archive-last-failure");
    function renderArchiveFailure() {
      if (!archiveFailure) return;
      const failure = archiveFailurePresentation(lastLifecycleOperation, autoArchiveState(), body.dataset.rootThreadId);
      archiveFailure.hidden = !failure || document.getElementById("settings")?.classList.contains("active");
      archiveFailure.querySelector("span").textContent = failure ?
        `Last automatic attempt failed (${new Date(failure.attemptedAt).toLocaleString()}): ${failure.message}` : "";
    }
    document.addEventListener("session-section-change", renderArchiveFailure);
    const showLifecycle = (operation = lastLifecycleOperation, pendingKind = "") => {
      if (!lifecycleStatus || !lifecycleTitle || !lifecycleDetail || !lifecycleRetry) return;
      // Completed receipts retain journal options after their active operation ends.
      if (operation.state !== "complete" && operation.options?.journalExpected) { pendingLifecycle = operation.kind; body.dataset.pendingLifecycle = pendingLifecycle; }
      refreshLifecycleTarget(operation.currentTarget);
      if (operation.state !== "running" || operation.receiptId !== lastLifecycleOperation.receiptId ||
          operation.attempt !== lastLifecycleOperation.attempt) archiveCancelError = "";
      lastLifecycleOperation = operation;
      renderArchiveFailure();
      if (!lifecycleObservedAt && operation.startedAt) {
        const startedAt = Date.parse(operation.startedAt);
        if (Number.isFinite(startedAt)) lifecycleObservedAt = startedAt;
      }
      const observedAt = operation.state === "paused" ? Date.parse(operation.updatedAt) : lifecycleObservedAt;
      const elapsed = Number.isFinite(observedAt) && observedAt ? Math.max(0, Date.now() - observedAt) : 0;
      const presentation = lifecyclePresentation(operation, pendingKind, elapsed);
      lifecycleStatus.hidden = presentation.tone === "idle";
      lifecycleStatus.className = `operation-status notice full ${presentation.tone}`;
      lifecycleTitle.textContent = presentation.title;
      lifecycleDetail.textContent = archiveCancelError ? `${archiveCancelError} · ${presentation.detail}` : presentation.detail;
      lifecycleRetry.hidden = !presentation.retry;
      lifecycleRetry.textContent = `Retry ${(operation.kind || pendingKind || "operation")}`;
      const cancel = document.getElementById("archive-preparation-cancel");
      if (cancel) cancel.hidden = !(operation.kind === "archive" && operation.state === "running" && ["checking", "lead_fixing_blockers", "rechecking"].includes(operation.phase));
      const details = document.getElementById("archive-preparation-details");
      if (details) {
        const preparation = operation.archivePreparation;
        details.hidden = !preparation?.check;
        if (preparation?.check) details.querySelector("pre").textContent =
          `Repair turns: ${preparation.round}. Consecutive turns without progress: ${preparation.noProgress}.\n` +
          (preparation.history || []).map(round => `After ${round.round} repair turns: ${round.passedChecks} checks passed, ${round.blockerCount} blockers.`).join("\n") + "\n" +
          `${preparation.check.passedChecks} checks passed; ${preparation.check.blockerCount} blockers.\n` +
          preparation.check.blockers.map(blocker => blocker.message).join("\n");
      }
    };
    document.getElementById("archive-preparation-cancel")?.addEventListener("click", async event => {
      const button = event.currentTarget;
      const {receiptId, attempt} = lastLifecycleOperation;
      const current = () => lastLifecycleOperation.receiptId === receiptId && lastLifecycleOperation.attempt === attempt;
      button.disabled = true;
      archiveCancelError = "";
      try {
        const operation = await client.cancelArchivePreparation(receiptId, attempt);
        if (!current()) return;
        stopLifecycleTimers(); setLifecycleActionsDisabled(false); showLifecycle(operation);
      } catch (error) {
        if (current() && lastLifecycleOperation.state === "running") {
          archiveCancelError = `Could not confirm cancellation. ${error.message}`;
          showLifecycle();
        }
      } finally { button.disabled = false; }
    });
    const failLifecycle = (
      kind, error, resetControls = () => {}, phase = "", failedOperation = lastLifecycleOperation,
    ) => {
      stopLifecycleTimers();
      lifecycleKind = kind;
      setLifecycleActionsDisabled(false);
      resetControls();
      showLifecycle({
        ...failedOperation,
        kind,
        state: "failed",
        phase,
        error: error || "The operation did not finish.",
      });
    };
    let freshLifecycleConfirmation = null;
    const lifecycleConfirmations = new Map();
    const openLifecycleConfirmation = async (kind, snapshot = null, receiptId = "") => {
      if (!snapshot) {
        const operation = await client.operation();
        refreshLifecycleTarget(operation.currentTarget);
        if (operation.state !== "idle") showLifecycle(operation);
        if (operation.state === "failed" && !operation.options?.journalExpected && operation.code === "target_changed") receiptId = operation.receiptId;
      } else {
        refreshLifecycleTarget(snapshot);
        if (!receiptId) {
          const operation = await client.operation();
          if (operation.kind === kind && operation.state === "failed" && !operation.options?.journalExpected) receiptId = operation.receiptId;
          if (operation.options?.journalExpected) {
            showLifecycle(operation);
            throw new Error("This session has an unfinished operation. Use its Retry action.");
          }
        }
      }
      const dialog = document.getElementById(`${kind}-session-dialog`);
      if (!dialog) throw new Error("Confirmation is unavailable for this operation.");
      const current = lifecycleTargets.confirmation();
      if ((kind === "archive" && current.archived) || (kind === "revive" && !current.archived)) {
        failLifecycle(kind, `Session ${current.slug} is now ${current.lifecycle}. Choose an available action for the current session.`);
        return;
      }
      lifecycleConfirmations.set(kind, current);
      freshLifecycleConfirmation = {kind, receiptId};
      if (kind === "delete" && (receiptId || snapshot)) document.getElementById("delete-session-form").elements.force.checked = false;
      let summary = dialog.querySelector("[data-lifecycle-target-summary]");
      if (!summary) {
        summary = document.createElement("p"); summary.dataset.lifecycleTargetSummary = "";
        dialog.querySelector("form").prepend(summary);
      }
      summary.textContent = `${current.slug}: ${current.archived ? "archived" : "active"} (${current.lifecycle}).`;
      if (!protectedSession) summary.textContent += current.threadId ? ` Conversation: ${current.threadId}.` : " No retained conversation.";
      if (!dialog.open) dialog.showModal();
    };
    const recoverChangedLifecycleTarget = async (kind, error, resetControls) => {
      if (error?.code !== "target_changed") return false;
      stopLifecycleTimers(); setLifecycleActionsDisabled(false); resetControls();
      try {
        await openLifecycleConfirmation(kind, error.currentTarget, error.receiptId || "");
      } catch (recoveryError) {
        failLifecycle(kind, recoveryError.message, resetControls);
      }
      return true;
    };
    const confirmationForLifecycle = kind => {
      const confirmation = lifecycleConfirmations.get(kind);
      if (!lifecycleTargets.matches(confirmation)) {
        const error = new Error("The session changed while confirmation was open. Review it again.");
        Object.assign(error, {code: "target_changed", currentTarget: lifecycleTargets.current(),
          receiptId: freshLifecycleConfirmation?.kind === kind ? freshLifecycleConfirmation.receiptId : ""});
        throw error;
      }
      return confirmation;
    };
    const finishLifecycle = (operation) => {
      if (operation.kind === "revive") {
        location.reload();
        return;
      }
      if (operation.kind === "delete") clearBrowserThreadStorage(operation.options?.deletedThreadId);
      location.assign(operation.redirect || "/");
    };
    const adoptLifecycleAfterRequestFailure = async (kind, expected, error, resetControls) => {
      if (await recoverChangedLifecycleTarget(kind, error, resetControls)) return;
      error = error?.message || error;
      try {
        const operation = await client.operation();
        refreshLifecycleTarget(operation.currentTarget);
        switch (lifecycleRecoveryAction(kind, expected, operation)) {
          case "confirm":
            await openLifecycleConfirmation(kind, operation.currentTarget, operation.receiptId);
            resetControls();
            return;
          case "complete":
            finishLifecycle(operation);
            return;
          case "monitor":
            monitorLifecycle(kind, operation, resetControls);
            return;
          case "retry":
            failLifecycle(
              kind,
              operation.error || error,
              resetControls,
              operation.phase,
              operation,
            );
            return;
          case "unchanged":
            failLifecycle(kind, error, resetControls, operation.phase, operation);
            return;
          default:
            break;
        }
      } catch (_statusError) {
        // Keep the initiating request's error when status recovery is unavailable.
      }
      failLifecycle(kind, error, resetControls, "", {});
    };
    const monitorLifecycle = (kind, firstOperation, resetControls = () => {}) => {
      stopLifecycleTimers();
      lifecycleKind = kind;
      const startedAt = Date.parse(firstOperation?.startedAt || "");
      lifecycleObservedAt = Number.isFinite(startedAt) ? startedAt : Date.now();
      setLifecycleActionsDisabled(true);
      showLifecycle(firstOperation || {kind, state: "running"});
      lifecycleClock = setInterval(() => showLifecycle(), 1000);
      const generation = lifecycleGeneration;
      const poll = async () => {
        try {
          const operation = await client.operation();
          if (generation !== lifecycleGeneration) return;
          if (!firstOperation?.receiptId || operation.receiptId !== firstOperation.receiptId ||
              operation.kind !== kind) {
            failLifecycle(
              kind,
              "The lifecycle operation changed. Reload the page before continuing.",
              resetControls,
            );
            return;
          }
          if (operation.state === "complete") {
            stopLifecycleTimers();
            finishLifecycle(operation);
            return;
          }
          if (operation.state === "failed") {
            failLifecycle(
              operation.kind || kind,
              operation.error,
              resetControls,
              operation.phase,
              operation,
            );
            return;
          }
          if (operation.state !== "running") {
            failLifecycle(kind, "The operation stopped before it finished.", resetControls);
            return;
          }
          showLifecycle(operation);
          lifecyclePollTimer = setTimeout(poll, 1200);
        } catch (error) {
          if (generation === lifecycleGeneration) failLifecycle(kind, error.message, resetControls);
        }
      };
      lifecyclePollTimer = setTimeout(poll, 1200);
    };
    const deleteDialog = document.getElementById("delete-session-dialog");
    const deleteForm = document.getElementById("delete-session-form");
    const deleteOpen = document.getElementById("delete-session-open");
    let deleteRetryForce = false;
    const openDeleteDialog = async () => {
      let operation = lastLifecycleOperation;
      if (pendingLifecycle === "delete" &&
          (operation.kind !== "delete" || !operation.receiptId)) {
        try {
          operation = await client.operation();
          if (operation.kind === "delete") showLifecycle(operation, "delete");
        } catch (_error) {}
      }
      deleteForm.elements.force.checked = lifecycleOperationBelongsToPage("delete", operation) &&
        Boolean(operation.options?.force);
      await openLifecycleConfirmation("delete");
    };
    deleteOpen?.addEventListener("click", () => void openDeleteDialog().catch(error => failLifecycle("delete", error.message)));
    deleteDialog?.querySelector("[data-dialog-close]")?.addEventListener("click", () => deleteDialog.close());
    deleteForm?.addEventListener("submit", async (event) => {
      event.preventDefault();
      const controls = Array.from(deleteForm.querySelectorAll("button, input"));
      const resetControls = () => controls.forEach((control) => { control.disabled = false; });
      controls.forEach((control) => { control.disabled = true; });
      deleteDialog.close();
      const operation = lastLifecycleOperation;
      const isRetry = !freshLifecycleConfirmation?.receiptId && lifecycleOperationBelongsToPage("delete", operation) &&
        (operation.state === "failed" || operation.state === "paused");
      deleteRetryForce = deleteForm.elements.force.checked ||
        Boolean(isRetry && operation.options?.force);
      try {
        if (isRetry) {
          await client.retryOperation(
            operation.receiptId,
            operation.options?.journalId || "",
            deleteRetryForce,
          );
        } else {
          const confirmation = confirmationForLifecycle("delete");
          await client.deleteSession(deleteRetryForce, confirmation.targetId, freshLifecycleConfirmation?.receiptId);
        }
        location.assign("/");
      } catch (error) {
        const expected = isRetry ? {
          journalId: operation.options?.journalId || "",
          receiptId: operation.receiptId,
        } : {
          targetId: lifecycleTargetId,
          force: deleteRetryForce,
        };
        await adoptLifecycleAfterRequestFailure("delete", expected, error, resetControls);
      }
    });

    const archiveDialog = document.getElementById("archive-session-dialog");
    const archiveForm = document.getElementById("archive-session-form");
    const archiveOpen = document.getElementById("archive-session-open");
    const retryArchive = async () => {
      const resetControl = () => {
        archiveOpen.disabled = false;
        setControlLabel(archiveOpen, "Retry archive");
      };
      archiveOpen.disabled = true;
      setControlLabel(archiveOpen, "Archiving…");
      let operation = null;
      try {
        operation = await operationForRetry("archive");
        if (!operation) return;
        await client.retryOperation(
          operation.receiptId || "",
          operation.options?.journalId || "",
        );
        location.assign("/");
      } catch (error) {
        if (error.name === "AbortError") {
          if (lastLifecycleOperation.state !== "running") resetControl();
          return;
        }
        if (operation?.options?.journalExpected) {
          await adoptLifecycleAfterRequestFailure("archive", {
            journalId: operation.options.journalId,
            receiptId: operation.receiptId,
          }, error, resetControl);
        } else {
          if (!(await recoverChangedLifecycleTarget("archive", error, resetControl))) failLifecycle("archive", error.message, resetControl);
        }
      }
    };
    archiveOpen?.addEventListener("click", () => {
      if (pendingLifecycle === "archive" || (lastLifecycleOperation.kind === "archive" &&
          ["failed", "paused"].includes(lastLifecycleOperation.state) && lastLifecycleOperation.code !== "target_changed" &&
          lifecycleOperationBelongsToPage("archive", lastLifecycleOperation))) void retryArchive();
      else void openLifecycleConfirmation("archive").catch(error => failLifecycle("archive", error.message));
    });
    archiveDialog?.querySelector("[data-dialog-close]")?.addEventListener("click", () => archiveDialog.close());
    archiveForm?.addEventListener("submit", async (event) => {
      event.preventDefault();
      const mode = "archived";
      const button = event.submitter;
      const controls = Array.from(archiveForm.querySelectorAll("button"));
      const idleLabel = "Archive";
      const resetControls = () => {
        controls.forEach((control) => { control.disabled = false; });
        button.textContent = idleLabel;
      };
      controls.forEach((control) => { control.disabled = true; });
      button.textContent = "Archiving…";
      try {
        const confirmation = confirmationForLifecycle("archive");
        await client.archive(mode, confirmation.targetId, freshLifecycleConfirmation?.receiptId);
        archiveDialog.close();
        location.assign("/");
      } catch (error) {
        archiveDialog.close();
        await adoptLifecycleAfterRequestFailure("archive", {
          targetId: lifecycleTargetId,
          mode,
        }, error, resetControls);
      }
    });
    if (protectedSession && archiveOpen && archiveDialog && archiveForm) archiveOpen.disabled = false;

    const reviveDialog = document.getElementById("revive-session-dialog");
    const reviveForm = document.getElementById("revive-session-form");
    document.getElementById("revive-session-open")?.addEventListener("click", () => void openLifecycleConfirmation("revive").catch(error => failLifecycle("revive", error.message)));
    reviveDialog?.querySelector("[data-dialog-close]")?.addEventListener("click", () => reviveDialog.close());
    reviveForm?.addEventListener("submit", async (event) => {
      event.preventDefault();
      const button = event.submitter;
      const controls = Array.from(reviveForm.querySelectorAll("button"));
      const resetControls = () => {
        controls.forEach((control) => { control.disabled = false; });
        button.textContent = "Revive session";
      };
      controls.forEach((control) => { control.disabled = true; });
      button.textContent = "Reviving…";
      try {
        const confirmation = confirmationForLifecycle("revive");
        const started = await client.revive(confirmation.lifecycle === "abandoned", confirmation.targetId, freshLifecycleConfirmation?.receiptId);
        reviveDialog.close();
        monitorLifecycle("revive", started, resetControls);
      } catch (error) {
        reviveDialog.close();
        await adoptLifecycleAfterRequestFailure("revive", {
          targetId: lifecycleTargetId,
          allowAbandoned: body.dataset.lifecycle === "abandoned",
        }, error, resetControls);
      }
    });
    const reviveRetry = document.getElementById("revive-session-retry");
    const retryRevive = async (control = reviveRetry || lifecycleRetry) => {
      const resetControl = () => {
        if (!control) return;
        control.disabled = false;
        setControlLabel(control, "Retry revive");
      };
      if (control) {
        control.disabled = true;
        setControlLabel(control, "Reviving…");
      }
      let operation = null;
      try {
        operation = await operationForRetry("revive");
        const started = await client.retryOperation(
          operation.receiptId || "",
          operation.options?.journalId || "",
        );
        monitorLifecycle("revive", started, resetControl);
      } catch (error) {
        // Retry can be accepted before the recovery journal exists.
        if (operation?.receiptId && operation.options?.journalId) {
          await adoptLifecycleAfterRequestFailure("revive", {
            journalId: operation.options.journalId,
            receiptId: operation.receiptId,
            requireSameReceipt: !operation.options.journalExpected,
          }, error, resetControl);
        } else {
          if (!(await recoverChangedLifecycleTarget("revive", error, resetControl))) failLifecycle("revive", error.message, resetControl);
        }
      }
    };
    reviveRetry?.addEventListener("click", () => void retryRevive(reviveRetry));
    lifecycleRetry?.addEventListener("click", () => {
      const needsOptions = !pendingLifecycle &&
        !lifecycleOperationBelongsToPage(lifecycleKind, lastLifecycleOperation);
      if (lifecycleKind === "archive" && (needsOptions || lastLifecycleOperation.code === "target_changed")) void openLifecycleConfirmation("archive").catch(error => failLifecycle("archive", error.message));
      else if (lifecycleKind === "archive") void retryArchive();
      else if (lifecycleKind === "delete") void openDeleteDialog().catch(error => failLifecycle("delete", error.message));
      else if (lifecycleKind === "revive" && (needsOptions || lastLifecycleOperation.code === "target_changed")) void openLifecycleConfirmation("revive").catch(error => failLifecycle("revive", error.message));
      else if (lifecycleKind === "revive") void retryRevive(lifecycleRetry);
    });
    // Worker diagnostics are historical evidence; they never replace a live retry.
    let archiveRefreshRunning = false, archiveRefreshAt = -Infinity;
    const refreshPendingArchive = async () => {
      if (pendingLifecycle !== "archive" || document.hidden || archiveRefreshRunning ||
          Date.now() - archiveRefreshAt < refreshPolicy.archivalMs || lastLifecycleOperation.state === "complete") return;
      archiveRefreshRunning = true;
      archiveRefreshAt = Date.now();
      const observedOperation = lastLifecycleOperation;
      try {
        await Promise.all([loadAutoArchive(), (async () => {
          const operation = await client.operation();
          if (lastLifecycleOperation === observedOperation && observedOperation.state !== "running") {
            if (operation.state === "idle" && await refreshArchiveCompletion()) return;
            if (lastLifecycleOperation !== observedOperation || archivePageReloading) return;
            if (operation.state === "running") monitorLifecycle("archive", operation);
            else showLifecycle(operation, operation.state === "complete" ? "" : pendingLifecycle);
            if (operation.state === "complete") location.reload();
          }
        })()]);
      } catch (_error) {
        // Keep the last confirmed attempt and its timestamp when a read fails.
      } finally { archiveRefreshRunning = false; }
    };
    if (pendingLifecycle === "archive") {
      let timer = setInterval(() => void refreshPendingArchive(), refreshPolicy.archivalMs);
      document.addEventListener("visibilitychange", () => void refreshPendingArchive());
      window.addEventListener("pageshow", () => {
        if (timer === null) timer = setInterval(() => void refreshPendingArchive(), refreshPolicy.archivalMs);
        void refreshPendingArchive();
      });
      window.addEventListener("pagehide", () => { clearInterval(timer); timer = null; });
    }
    client.operation().then(async (operation) => {
      const observedOperation = lastLifecycleOperation;
      if (operation.state === "idle" && await refreshArchiveCompletion()) return;
      if (lastLifecycleOperation !== observedOperation || archivePageReloading) return;
      refreshLifecycleTarget(operation.currentTarget);
      if (operation.code === "target_changed") { lifecycleKind = operation.kind; showLifecycle(operation); return; }
      if (!pendingLifecycle && !lifecycleOperationBelongsToPage(operation.kind, operation)) return;
      if (operation.state === "running") {
        monitorLifecycle(operation.kind || pendingLifecycle, operation);
      } else if (operation.state !== "complete" && (operation.state !== "idle" || pendingLifecycle)) {
        lifecycleKind = operation.kind || pendingLifecycle;
        showLifecycle(operation, pendingLifecycle);
      }
      void refreshPendingArchive();
    }).catch((error) => {
      if (error.name === "AbortError") return;
      if (pendingLifecycle) failLifecycle(pendingLifecycle, error.message);
    });

    return {target: lifecycleTargets.current, refreshTarget: refreshLifecycleTarget, reconcileCompletedArchive, renderArchiveFailure};
  };

  if (typeof module !== "undefined" && module.exports) {
    module.exports = {
      workspaceArchivePresentation, automaticReasoningLabel, createRequest, createSessionClient, createCodexLimitsReader, createScopedProviderReader, autoArchivePresentation, archiveFailurePresentation,
      currentCompletedPlan, planIdentity, planActionContext, pendingPlanImplementation, planRecoveryRequest, recoveryInputState, stopOutcomeMessage, createThreadStatusBadge, createComposerView, renderComposerStatus,
      createPromptSnooze, promptIdentity, promptDraftKey, respondWithRecovery, autoResolutionLabel, beforeRequestInputAction, clearThreadStorage,
      configureDurableAttemptStore,
      deleteQueueAttempt, deleteRequestInputDraft, deleteSendAttempt,
      loadQueueAttempts, loadRequestInputDraft, loadSendAttempts, messageActionLabel, createMessageDispatch, isOwnerBoundCodexSend, isTerminalCodexSend, isTerminalPiSend, isPiDelivery, isPendingPiSend, transcriptVisibleContent, updateTranscriptUnread,
      markTranscriptMessagesObserved, matchingSendAttempt, messageReceiptLabel, messageReceiptDescription, mergeSessionCommunicationRows, mergePiPlanRows,
      createTranscriptAcknowledgementScheduler,
      createIndexSnapshotNotice, createTranscriptTimestampPresentation,
      queueAttemptStorageKey, sendAttemptStorageKey, queueAttemptStoragePrefix,
      requestInputDraftStorageKey, requireQueueAttempts, shouldFollowTranscript, transcriptFollowOnScroll,
      renderCollaborationModes,
      sendAcknowledgementCandidates, shouldSubmitMessage,
      storeQueueAttempt, storeRequestInputDraft, storeSendAttempt,
      captureTranscriptDisclosureState, captureTranscriptViewState, hasTranscriptPagingHelpers,
      legacyTranscriptEntryKey, legacyTranscriptChanges, piTranscriptEntryKey, splitPiTranscriptEntries,
      refreshLegacyTranscriptView, createEntryReadingPosition, decodeReadingPosition, matchReadingAnchor,
      cleanupCompletedDeleteStorage,
      encodeQuestionAnswer,
      createReadScope, createTimingClock, projectActivityDisplay, createActivityPresentation, activityAge, activityPresentation, fileChangeDiffs, formatElapsed, queueWaitPresentation, indexStatusFreshForPage,
      indexStatusOrder, indexClusterPresentation, createLifecycleTargetState, lifecycleOperationMatches, lifecyclePresentation, lifecycleRecoveryAction,
      resourceCountPresentation, sessionTabFromHash, sessionTabFromLocation, activityWaitLabel, activityStatusLabel, activityStatusPresentation, teamActivityPresentation, teamWorkPresentation,
      transcriptEntriesForFilter, transcriptEntryVisible,
      transcriptErrorPresentation, wrapMarkdownTables, renderMessageMarkdown,
      creationSubmitEligible, effortSelectionForModelRefresh, loadCreationDraft, normalizeCreationDraft, automaticGoalsCreationFields, restoreAutomaticGoalsCreation,
      creationDraftCatalogRecovery, planSessionCreationSettings, planSessionDraftKey, storeCreationDraft,
      creationCLICommand, createPiWorkflowPage, createPiConversationScope, scopedConversationStorage, storageThreadSegment,
      createProtectedLeadClient, mountProtectedLeadConversation, mountProtectedDirectComposer, mountSessionLifecycle,
    };
    return;
  }

  const body = document.body;
  const conversationModule = import("/codex/assets/conversation.js?v=55");
  // Coordination can publish the first reservation count while assets load.
  const applyCount = body.dataset.session && !body.hasAttribute("data-protected-lead")
    ? mountResourceCounts(document) : null;
  const conversationAssets = await conversationModule;
  sharedTranscriptPresentation = conversationAssets.transcriptEntryPresentation;
  sharedTranscriptVisible = conversationAssets.transcriptEntryVisible;
  refreshPolicy = conversationAssets.refreshPolicy;
  const positionSidebarMenu = mountSessionActions(document, window);
  const narrowSidebar = globalThis.matchMedia("(max-width: 760px)");
  document.addEventListener("click", async (event) => {
    const button = event.target.closest("[data-copy]");
    if (!button) return;
    const row = button.closest(".copy-row") || button.parentElement;
    const value = button.dataset.copyValue ?? row.querySelector("input, textarea")?.value;
    if (value == null) return;
    const icon = button.classList.contains("icon-button");
    const feedback = row.querySelector(".copy-feedback");
    const label = button.dataset.copyLabel ||= button.getAttribute("aria-label") || button.title || "Copy";
    const subject = label.replace(/^Copy\s+/i, "");
    const old = button.textContent;
    try {
      await navigator.clipboard.writeText(value);
      if (icon) {
        button.title = "Copied";
        if (feedback) feedback.textContent = `${subject.charAt(0).toUpperCase() + subject.slice(1)} copied`;
      } else button.textContent = "Copied";
      setTimeout(() => {
        if (icon) { button.title = label; if (feedback) feedback.textContent = ""; }
        else button.textContent = old;
      }, 1000);
    } catch (_) {
      if (icon) { button.title = "Copy failed"; if (feedback) feedback.textContent = `Could not copy ${subject}`; }
      else button.textContent = "Copy failed";
    }
  });

  const imageDialog = document.getElementById("chat-image-dialog");
  const resetImageViewer = () => {
    if (!imageDialog) return;
    if (imageDialog.open) imageDialog.close();
    const image = imageDialog.querySelector("img");
    image.removeAttribute("src"); image.alt = "";
    imageDialog.querySelectorAll("a").forEach(action => action.removeAttribute("href"));
  };
  if (imageDialog) {
    imageDialog.querySelector("button").addEventListener("click", () => imageDialog.close());
    imageDialog.addEventListener("close", () => { if (!imageDialog.open) resetImageViewer(); });
    document.addEventListener("click", event => {
      if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      const trigger = event.target.closest?.(".message.markdown .message-image-trigger");
      const image = event.target.closest?.(".message.markdown img.message-linked-image") || trigger?.querySelector("img");
      const source = image?.getAttribute("src") || trigger?.dataset.imageSource;
      if (!source) return;
      event.preventDefault();
      const expanded = imageDialog.querySelector("img");
      expanded.src = source; expanded.alt = image?.alt ?? trigger.dataset.imageAlt;
      imageDialog.querySelectorAll("a").forEach(action => action.setAttribute("href", source));
      imageDialog.showModal();
    });
    document.addEventListener("keydown", event => {
      if (event.key === " " && event.target.matches?.("a.message-image-trigger")) {
        event.preventDefault(); event.target.click();
      }
    });
    addEventListener("pagehide", resetImageViewer);
  }
  if (body.hasAttribute("data-protected-lead")) {
    const updateSidebar = () => {
      body.classList.toggle("compact-sidebar", narrowSidebar.matches);
      positionSidebarMenu();
    };
    narrowSidebar.addEventListener("change", updateSidebar);
    updateSidebar();
    const request = createRequest(globalThis.fetch.bind(globalThis));
    if (body.hasAttribute("data-protected-lifecycle")) {
      mountSessionLifecycle({body, client: createSessionClient(body.dataset.session, request), protectedSession: true});
    }
    if (!body.hasAttribute("data-lifecycle-only")) {
      mountProtectedLeadConversation({body, page: document, browser: window, assets: conversationAssets,
        request, fetchRequest: globalThis.fetch.bind(globalThis)});
    }
    return;
  }
  const codexBackend = body.dataset.sessionBackend === "codex";
  const piBackend = body.dataset.sessionBackend === "pi";
  const piPageScope = createPiConversationScope({body, fetchRequest: globalThis.fetch.bind(globalThis)});
  let piWorkflows = null, goalView = null, goalPolicyView = null, goalPageInvalid = false, goalIsCurrent = () => false;
  let codexGoalRead = null, codexGoalReady = false, codexGoalConfirmedEdit = null;
  const pauseCodexGoal = () => {
    const confirmed = codexGoalReady;
    codexGoalRead?.abort.abort();
    codexGoalRead = null;
    codexGoalReady = false;
    codexGoalConfirmedEdit = null;
    if (codexBackend) goalView?.refreshAccess();
    if (confirmed) updateMessageActions();
  };
  const invalidateGoalPage = (options = {}) => {
    goalPageInvalid = true;
    pauseCodexGoal();
    goalView?.invalidate(options);
    goalPolicyView?.suspend(options.reloadRequired ? "Reload this page to view automatic goal settings." : "");
  };
  let comparisonOpen = false;
  let updateLimitsOverviewMode = () => {};
  const updateSidebar = () => {
    const reviewing = comparisonOpen && document.getElementById("repositories")?.classList.contains("active");
    body.classList.toggle("compact-sidebar", narrowSidebar.matches || Boolean(reviewing));
    updateLimitsOverviewMode();
    positionSidebarMenu();
  };
  narrowSidebar.addEventListener("change", updateSidebar);
  document.addEventListener("session-section-change", updateSidebar);
  updateSidebar();
  document.querySelectorAll(".document").forEach(wrapMarkdownTables);
  const slug = body.dataset.session;
  const selectedMember = body.dataset.selectedMember || "";
  let codexMemberReady = true;
  let interactive = body.dataset.interactive === "true";
  let executionHeld = body.dataset.executionHeld === "true";
  let recoveryState = executionHeld ? "unavailable" : "active";
  let inputBlockedReason = executionHeld ? "Checking whether this conversation can accept input." : "";
  let recoveryWorkPending = false;
  const canSubmitExplicitInput = () => codexBackend ?
    codexMemberReady && recoveryInputState({state: recoveryState, executionHeld, inputBlockedReason}, interactive).ready :
    piBackend && piPageScope.current() && composerReady && interactive && !executionHeld;
  let applyRecoveryStatus = () => {};
  const request = createRequest(fetch.bind(globalThis));
  if (body.hasAttribute("data-automatic-archival")) {
    const status = document.getElementById("workspace-auto-archive-status");
    const list = document.getElementById("workspace-auto-archive-rows");
    const reads = createReadScope();
    let timer = null, running = false, checkedAt = 0, leaving = false;
    let summary = status.textContent;
    const notice = conversationAssets.createRefreshNotice({render: state => {
      status.textContent = state.warning ? "Cached archival status is unavailable. Previously displayed rows are retained." : summary;
    }});
    const refresh = async () => {
      clearTimeout(timer);
      if (document.hidden || leaving || reads.paused || running) return;
      const remaining = refreshPolicy.archivalMs - (Date.now() - checkedAt);
      if (remaining > 0) { timer = setTimeout(refresh, remaining); return; }
      running = true;
      const read = reads.begin(refreshPolicy.archivalDeadlineMs);
      try {
        const payload = await request("/api/auto-archive", {signal: read.signal});
        if (!read.isCurrent() || read.signal.aborted) return;
        const presentation = workspaceArchivePresentation(payload);
        summary = `${presentation.summary} Last scan: ${payload.last_scan?.checked_at ? activityAge(payload.last_scan.checked_at) : "not recorded"}.`;
        notice.success();
        list.replaceChildren();
        for (const row of presentation.rows) {
          const item = document.createElement("div"); item.className = "auto-archive-overview-row";
          const link = document.createElement("a"); link.href = row.href; link.textContent = row.slug;
          const details = document.createElement("p"); details.className = "muted"; details.textContent = row.message;
          item.append(link, details); list.append(item);
        }
      } catch (error) {
        if (read.isCurrent()) notice.failure(error);
      } finally {
        if (read.isCurrent()) checkedAt = Date.now();
        read.finish(); running = false;
        if (!reads.paused && !leaving) timer = setTimeout(refresh, Math.max(0, refreshPolicy.archivalMs - (Date.now() - checkedAt)));
      }
    };
    const pause = () => { reads.pause(); clearTimeout(timer); timer = null; };
    const resume = () => { if (!document.hidden && !leaving) { reads.resume(); void refresh(); } };
    addEventListener("pagehide", () => { leaving = true; pause(); });
    addEventListener("pageshow", () => { leaving = false; resume(); });
    addEventListener("focus", resume);
    document.addEventListener("visibilitychange", () => { if (document.hidden) pause(); else resume(); });
    if (document.hidden) pause(); else void refresh();
    return;
  }
  let composerUploads = null;
  let composerUploadReady = true;
  let composerReady = false;
  let messageDispatchInFlight = false;
  let messageDispatcher = null;
  let portalDeliveryMetadata = null, portalDeliveryBaseline = null, portalDeliverySender = null, portalDeliveryView = null, portalDeliverySupported = false;
  let rearmPortalDeliverySelection = async () => false, invalidatePortalDeliveryConfirmation = () => {};
  const portalDeliveryReady = () => portalDeliverySupported && portalDeliverySender !== null && portalDeliveryMetadata?.canEnqueue === true && portalDeliveryBaseline?.selection === portalDeliveryMetadata.selection && portalDeliveryBaseline?.scope === portalDeliveryMetadata.scope &&
    piPageScope.current() && !messageDispatchInFlight && !liveSettingsSaving;
  let dispatchReadReady = false;
  // Each idle read authorizes one send; start and settlement retire held reads.
  let piDispatchRevision = 0, piIdleRevision = null, piDeliveryRevision = null, piInputDeliverySupported = false;
  const piSendReady = () => !piBackend || piIdleRevision === piDispatchRevision && piPageScope.current() && !messageDispatchInFlight;
  const piDeliveryReady = () => piBackend && piInputDeliverySupported && piDeliveryRevision === piDispatchRevision && piPageScope.current() && !messageDispatchInFlight;
  const piAttemptReady = attempt => piBackend && isPiDelivery(attempt) ? piDeliveryReady() : piSendReady();
  const consumePiIdle = () => { if (piBackend) { ++piDispatchRevision; piIdleRevision = piDeliveryRevision = null; } };
  let reconcilePiPendingMessages = async () => {};
  let bindMessageComposer = () => {}, deactivateMessageComposer = () => {};
  let piLiveEntries = [], clearPiLiveDisplay = () => {};
  let monitorView = null;
  const invalidatePiConversation = () => {
    if (!piBackend) return;
    resetImageViewer();
    consumePiIdle(); piPageScope.invalidate(); completionRefreshMarker = ""; deactivateMessageComposer(); piWorkflows?.destroy();
    monitorView?.selectionChanged();
    piLiveEntries = []; clearPiLiveDisplay();
    composerReady = false; interactive = false; executionHeld = true;
  };
  let dropPendingMessage = null, retryFailedMessage = null, discardFailedMessage = null, replaceFailedWithDraft = null, enqueueMessageCopy = null;
  const failedMessageDrafts = new Map();
  configureDurableAttemptStore(conversationAssets.createDurableAttemptStore);

  const conversationID = body.dataset.conversationId || body.dataset.session || "";
  const messagePath = codexBackend && !selectedMember ? apiPath(slug, "message") :
    "/codex/conversations/" + encodeURIComponent(conversationID) + "/message";
  const conversationFetch = async (path, options = {}) => {
    const response = await (piBackend ? piPageScope.fetch(path, options) : globalThis.fetch(path, options));
    if (!response.ok && options.method === "POST" && path === messagePath) {
      // The pinned shared parser collapses omitted retryability into false.
      // Preserve the actual refusal proof through the existing portal parser.
      await createRequest(() => Promise.resolve(response))(path, options);
    }
    return response;
  };
  const conversation = slug ? conversationAssets.createConversationClient({
    id: conversationID,
    basePath: "/codex",
    ...(piBackend || codexBackend ? {fetch: conversationFetch} : {}),
    ...(selectedMember ? {} : {conversationPath: `/api/sessions/${encodeURIComponent(slug)}`}),
  }) : null;
  const client = createSessionClient(slug, piBackend ? createRequest(piPageScope.fetch) : request,
    conversation, body.dataset.selectedMember || "", body.dataset.sessionObservation || "");
  client.isCurrentConversation = () => !piBackend || piPageScope.current();

  let currentThreadId = body.dataset.threadId || "";
  const codexReadingPosition = codexBackend && document.getElementById("transcript") ?
    createEntryReadingPosition(window) : null;
  const codexReadingBinding = () => {
    const {sessionObservation, rootThreadId, lifecycle, lifecycleTargetId, archived} = body.dataset;
    const requested = new URLSearchParams(location.search).getAll("member");
    if (!sessionObservation || !rootThreadId || !currentThreadId || !conversationID || requested.length > 1 ||
        (requested[0] || "lead") !== (selectedMember || "lead")) return "";
    return JSON.stringify([location.origin, slug, "codex", lifecycle, lifecycleTargetId, archived,
      selectedMember || "lead", sessionObservation, rootThreadId, conversationID, currentThreadId]);
  };
  codexReadingPosition?.bind(codexReadingBinding());
  let codexReadingProjection = "";
  const goalBinding = () => JSON.stringify([body.dataset.session, body.dataset.sessionObservation,
    body.dataset.conversationId, body.dataset.conversationScope, body.dataset.selectedMember, currentThreadId,
    ...(codexBackend ? [body.dataset.sessionBackend, body.dataset.rootThreadId, body.dataset.lifecycleTargetId,
      body.dataset.archived] : [])]);
  const initialGoalBinding = goalBinding();
  goalIsCurrent = () => !goalPageInvalid && goalBinding() === initialGoalBinding && client.isCurrentConversation();
  const goalStrip = document.getElementById("goal-strip");
  const activeGoal = () => goalView?.hasActiveGoal() && (!codexBackend || codexGoalReady);
  const mountGoal = async () => {
    try {
      const {mountGoalView, validGoalSnapshot} = await import("/static/goal-ui.js?v=5");
      if (goalIsCurrent()) goalView = mountGoalView({document, isCurrent: goalIsCurrent,
        canWrite: () => goalStrip.dataset.goalWrite === "true" && interactive && !executionHeld &&
          (!codexBackend || codexMemberReady && !document.hidden &&
            (codexGoalReady || codexGoalConfirmedEdit === goalView?.capture())),
        readGoal: async options => {
          const snapshot = await client.goal(options);
          // A mutation already underway has its own fresh confirmation.
          if (codexBackend && !options.signal.aborted && goalIsCurrent()) codexGoalConfirmedEdit = goalView.capture();
          return snapshot;
        },
        writeGoal: (change, options) => client.mutateGoal(change, options),
        onSettled: () => sync?.scheduleRefresh(0), confirm: message => globalThis.confirm(message)});
      return validGoalSnapshot;
    } catch (_) {
      document.getElementById("goal-summary").textContent = "Information unavailable";
      goalStrip.hidden = false; goalStrip.disabled = true;
    }
  };
  const goalMounted = goalStrip ? mountGoal() : null;
  if (!codexBackend && goalMounted) await goalMounted;
  let selectedWorkerProviderLabel = "";
  const setDaybreakBadge = (badge, state) => {
    if (badge) badge.hidden = state !== "on";
  };
  const showWorkerDaybreak = (address, state) => {
    if (address === (selectedMember || "lead")) setDaybreakBadge(document.getElementById("worker-daybreak-badge"), state);
    setDaybreakBadge(document.querySelector(`[data-current-team] [data-team-daybreak-badge="${CSS.escape(address)}"]`), state);
  };
  let selectedMemberProviderID = "";
  let selectedMemberProviderRoute = "";
  const selectedMemberProviderRouteIdentity = () => JSON.stringify([selectedMember || "lead", currentThreadId]);
  const bindSelectedMemberProviderRoute = () => {
    const route = selectedMemberProviderRouteIdentity();
    if (selectedMemberProviderRoute === route) return false;
    selectedMemberProviderRoute = route; selectedMemberProviderID = "";
    return true;
  };
  const applySelectedMemberProvider = (snapshot, failed) => {
    const scoped = Boolean(slug && currentThreadId);
    const provedThread = snapshot?.providerInfo?.threadId || "";
    if (scoped && provedThread && provedThread !== currentThreadId) return false;
    bindSelectedMemberProviderRoute();
    selectedMemberProviderID = !scoped || !provedThread || failed ? "" : snapshot?.provider?.id || "";
    return true;
  };
  let providerCatalogSnapshot = null;
  const limitsPanel = document.getElementById("codex-limits-panel");
  if (limitsPanel) {
    const toggle = document.querySelector(".codex-limits-toggle");
    const dialog = document.getElementById("codex-limits-dialog");
    const details = dialog.querySelector("[data-account-limits]");
    const resetStatus = dialog.querySelector("[data-reset-status]");
    let limitsSnapshot = null, resetAction = null, limits = null, limitsLeaving = false, providers = null;
    let providerBusy = false, providerAttempt = null, observedActiveProvider = "";
    const {providerUsageSummary, providerResetSummary} = await import("/static/codex-providers.js?v=14");
    const creditFormatter = new Intl.NumberFormat(undefined, {maximumFractionDigits: 0});
    const formatCreditBalance = balance => {
      if (balance == null || String(balance).trim() === "") return null;
      const value = Number(balance);
      return Number.isFinite(value) ? creditFormatter.format(value) : null;
    };
    const detailsButton = limitsPanel.querySelector("[data-limits-details]");
    let detailsOpener = detailsButton;
    const openDetails = event => {
      detailsOpener = event?.currentTarget || detailsButton;
      if (limitsPanel.matches(":popover-open")) limitsPanel.hidePopover();
      renderAccountDetails(); dialog.showModal(); void limits?.refresh(); void providers?.refresh();
    };
    detailsButton.addEventListener("click", openDetails);
    dialog.querySelector("[data-limits-close]").addEventListener("click", () => dialog.close());
    toggle.removeAttribute("popovertarget");
    toggle.setAttribute("aria-controls", dialog.id); toggle.setAttribute("aria-haspopup", "dialog");
    toggle.addEventListener("click", event => {if (!limitsPanel.hasAttribute("popover")) openDetails(event);});
    dialog.addEventListener("close", () => {
      toggle.setAttribute("aria-expanded", "false");
      const opener = body.classList.contains("compact-sidebar") ? toggle : detailsOpener;
      if (opener && !opener.hidden && !opener.disabled) queueMicrotask(() => opener.focus());
    });
    dialog.addEventListener("toggle", event => {if (!limitsPanel.hasAttribute("popover")) toggle.setAttribute("aria-expanded", String(event.newState === "open"));});
    const resetFeedback = outcome => {
      if (!outcome) return;
      resetStatus.textContent = ({reset: "Reset used.",
        alreadyRedeemed: "This reset attempt already completed.",
        nothingToReset: "No limit is eligible for a reset.", noCredit: "No banked resets are available."})[outcome];
    };
    const resetDetailContext = () => JSON.stringify([conversationID, currentThreadId,
      body.dataset.conversationScope || "", body.dataset.piGeneration || "",
      limitsSnapshot?.providerInfo?.threadId || "", limitsSnapshot?.providerInfo?.generation || ""]);
    const currentResetDetail = admission => {
      const preview = providers?.state(), snapshot = preview?.catalog ? preview.snapshot : limitsSnapshot;
      // Reset authority follows the workspace account, not the session-selected provider.
      return dialog.open && limitsPanel.dataset.nativeControls === "true" &&
        client.isCurrentConversation?.() !== false && details.resetRevision === admission.revision &&
        resetDetailContext() === admission.context && snapshot === admission.snapshot &&
        snapshot?.accountScope === admission.accountScope && snapshot?.canReset && Boolean(admission.accountScope) && !preview?.failed &&
        (!preview?.catalog || preview.selected === admission.providerId && snapshot.provider?.id === admission.providerId &&
          snapshot.provider.id === preview.catalog.default && !["applying", "recovery-required"].includes(preview.catalog.operation?.phase));
    };
    const redeem = async (admission, credit) => {
      const state = resetAction?.state(), resets = admission.snapshot.rateLimitResetCredits;
      if (!currentResetDetail(admission) || !state || state.busy || state.unavailable || state.pending || !(resets?.availableCount > 0)) return;
      if (credit ? !resets.credits?.includes(credit) || credit.status !== "available" || credit.resetType !== "codexRateLimits" ||
          credit.expiresAt != null && credit.expiresAt * 1000 <= Date.now() :
          resets.credits != null && resets.credits.length >= resets.availableCount) return;
      resetStatus.textContent = "";
      try {
        const expires = credit?.expiresAt != null ? ` (expires ${new Date(credit.expiresAt * 1000).toLocaleString()})` : "";
        // Primitives are captured before the existing lock/confirmation can wait.
        const input = Object.freeze({creditId: credit?.id || "", accountScope: admission.accountScope,
          description: credit ? `${credit.title || "this reset"}${expires}` : "the next available reset"});
        const outcome = await resetAction.use(input);
        resetFeedback(outcome);
        if (outcome) await providers?.refreshProvider(admission.providerId, true);
      } catch (error) { resetStatus.textContent = error.message; }
    };
    const renderAccountDetails = () => {
      const revision = details.resetRevision = (details.resetRevision || 0) + 1;
      details.replaceChildren();
      const preview = providers?.state();
      const snapshot = preview?.catalog ? preview.snapshot : limitsSnapshot;
      const line = text => { const p = document.createElement("p"); p.textContent = text; details.append(p); };
      if (!snapshot) { line("Account details are unavailable."); return; }
      const admission = {snapshot, revision, context:resetDetailContext(), accountScope:snapshot.accountScope, providerId:preview?.selected || snapshot.provider?.id || ""};
      if (preview?.failed) line(`Update failed. Last updated ${new Date(snapshot.updatedAt).toLocaleString()}.`);
      if (snapshot.providerInfo) {
        line(snapshot.providerInfo.providerLabel);
        if (snapshot.providerInfo.accountRef) line(`Account: ${snapshot.providerInfo.accountLabel || snapshot.providerInfo.accountRef}`);
        if (snapshot.providerInfo.usage.state !== "available") line("Usage is unavailable for this account.");
      }
      renderLimitWindows(details, snapshot.windows || []);
      const credits = snapshot.credits;
      if (credits) {
        const balance = credits.unlimited ? null : formatCreditBalance(credits.balance);
        line(credits.unlimited ? "Unlimited credits" : balance != null ? `Credits: ${balance}` : credits.hasCredits ? "Credits: Available" : "No credits");
      }
      if (snapshot.metrics) {
        const quotaRows = (title, rows) => {
          if (!rows?.length) return;
          line(title);
          for (const row of rows) {
            const scope = row.model_filter ? ` · ${row.model_filter}` : "";
            line(`${row.limit_type} · ${row.limit_window}${scope}: ${(row.remaining_value == null ? "Not reported" : creditFormatter.format(row.remaining_value))} of ${(row.max_value == null ? "Not reported" : creditFormatter.format(row.max_value))} remaining`);
            if (row.reset_at) line(`Resets ${new Date(row.reset_at).toLocaleString()}`);
          }
        };
        quotaRows("API-key quotas", snapshot.metrics.keyQuotas);
        quotaRows("Upstream pool quotas", snapshot.metrics.upstreamQuotas);
        if (snapshot.metrics.requests != null) line(`Reported requests: ${creditFormatter.format(snapshot.metrics.requests)}`);
        if (snapshot.metrics.tokens != null) line(`Reported tokens: ${creditFormatter.format(snapshot.metrics.tokens)}`);
        if (snapshot.metrics.costUSD != null) line(`Reported estimated cost: $${snapshot.metrics.costUSD.toFixed(2)}`);
        line(`Updated ${new Date(snapshot.updatedAt).toLocaleString()}`);
      }
      const resets = snapshot.rateLimitResetCredits;
      const resetSummary = providerResetSummary(resets);
      if (resetSummary.label) line(resetSummary.label);
      const state = resetAction?.state();
      // A configured preview can reset only the verified workspace account.
      const canReset = snapshot.canReset && !preview?.failed && (!preview?.catalog ||
        snapshot.provider?.id === preview.catalog.default && !["applying", "recovery-required"].includes(preview.catalog.operation?.phase));
      const blocked = !canReset || !snapshot.accountScope || !state || state.busy || state.unavailable || Boolean(state.pending);
      if (state?.pending) {
        line("A saved reset attempt has an unconfirmed outcome. Resolve it before using another reset.");
        const retry = document.createElement("button"); retry.type = "button"; retry.textContent = "Retry saved attempt";
        retry.disabled = !canReset || state.busy || state.unavailable || state.pending.accountScope !== snapshot.accountScope;
        retry.addEventListener("click", async () => {
          const pending = resetAction.state();
          if (!currentResetDetail(admission) || pending.busy || pending.unavailable || pending.pending?.accountScope !== admission.accountScope) return;
          try {resetFeedback(await resetAction.retry()); await providers?.refreshProvider(admission.providerId, true);}
          catch (error) {resetStatus.textContent = error.message;}
        });
        details.append(retry);
        if (state.pending.accountScope !== snapshot.accountScope) line("The saved attempt belongs to a different Codex account.");
      }
      if (state?.unavailable) line("Reset actions are unavailable because this browser cannot safely save and coordinate attempts.");
      if (resets?.availableCount > 0) {
        if (resets.credits == null) line("Individual reset details are unavailable.");
        else if (resets.credits.length < resets.availableCount) line("Codex reported details for only some available resets.");
        const rows = [...(resets.credits || [])].sort((a, b) => (a.expiresAt ?? Infinity) - (b.expiresAt ?? Infinity));
        for (const credit of rows) {
          const row = document.createElement("div"); row.className = "reset-credit";
          const text = document.createElement("span");
          text.textContent = `${credit.title || "Rate-limit reset"} · ${credit.expiresAt == null ? "No expiration" : `Expires ${new Date(credit.expiresAt * 1000).toLocaleString()}`}`;
          const button = document.createElement("button"); button.type = "button"; button.textContent = "Use reset…";
          button.disabled = blocked || credit.status !== "available" || credit.resetType !== "codexRateLimits" ||
            credit.expiresAt != null && credit.expiresAt * 1000 <= Date.now();
          button.addEventListener("click", () => { void redeem(admission, credit); });
          row.append(text, button); details.append(row);
        }
        if (resets.credits == null || resets.credits.length < resets.availableCount) {
          const next = document.createElement("button"); next.type = "button"; next.textContent = "Use next available reset…";
          next.disabled = blocked; next.addEventListener("click", () => { void redeem(admission); }); details.append(next);
        }
        if (!snapshot.canReset) line("Reset redemption is unavailable until the current account can be verified.");
      }
      line(`Updated ${new Date(snapshot.updatedAt).toLocaleString()}`);
    };
    const content = limitsPanel.querySelector("[data-limits-content]");
    const renderLimits = createLimitsPresentation({document, limitsPanel, toggle, creditFormatter, formatCreditBalance, providerResetSummary,
      retry: () => { void limits?.refresh(true); }, catalog: () => providers?.state().catalog, nativeOverview: Boolean(slug && limitsPanel.dataset.nativeControls === "true")});
    const notice = conversationAssets.createRefreshNotice({render: state => {
      renderLimits(limitsSnapshot, state.warning);
      if (state.loading && !limitsSnapshot) {
        const loading = document.createElement("p"); loading.className = "limits-status";
        loading.textContent = "Loading limits…"; content.append(loading);
      }
      renderAccountDetails();
    }});
    if (slug && client.provider) {
      const scope = body.dataset.conversationScope;
      limits = createScopedProviderReader(client, (snapshot, failed, error) => {
        if (!applySelectedMemberProvider(snapshot, failed)) return;
        if (failed) notice.failure(error);
        else { limitsSnapshot = snapshot; selectedWorkerProviderLabel = snapshot?.provider?.label || ""; notice.success(); }
        document.dispatchEvent(new CustomEvent("workspace-worker-provider-observed"));
      }, {threadId: () => currentThreadId, isCurrent: () => body.dataset.conversationScope === scope && client.isCurrentConversation(),
        freshnessMs: refreshPolicy.limitsMs, deadlineMs: refreshPolicy.limitsDeadlineMs,
        retryInitialMs: refreshPolicy.retryInitialMs, retryMaxMs: refreshPolicy.retryMaxMs,
        isVisible: () => !document.hidden, onStart: () => notice.begin()});
    } else {
    limits = createCodexLimitsReader(request, (snapshot, failed, error) => {
      if (!applySelectedMemberProvider(snapshot, failed)) return;
      if (failed) notice.failure(error);
      else { limitsSnapshot = snapshot; selectedWorkerProviderLabel = snapshot?.provider?.label || ""; notice.success(); }
      document.dispatchEvent(new CustomEvent("workspace-worker-provider-observed"));
    }, {url:slug ? `/api/codex-limits?session=${encodeURIComponent(slug)}` : "/api/codex-limits", freshnessMs: refreshPolicy.limitsMs, deadlineMs: refreshPolicy.limitsDeadlineMs,
      retryInitialMs: refreshPolicy.retryInitialMs, retryMaxMs: refreshPolicy.retryMaxMs,
      isVisible: () => !document.hidden, onStart: () => notice.begin(),
      acceptSnapshot: snapshot => !observedActiveProvider || snapshot?.provider?.id === observedActiveProvider,
      onMismatch: () => {
        // The dialog may preview another scope. Refresh the page's identity
        // independently so an inherited default change cannot reject limits
        // forever while the dialog stays on Workspace default.
        void request(`/api/codex-providers${slug ? `?session=${encodeURIComponent(slug)}` : ""}`).then(catalog => {
          observedActiveProvider = catalog.active;
          limits.invalidate({clearSnapshot:true});
          document.dispatchEvent(new CustomEvent("workspace-provider-changed"));
          void limits.refresh(true);
        }).catch(() => {});
      }});
    }
    document.addEventListener("workspace-provider-changed", () => {limits.invalidate({clearSnapshot:true}); if (!document.hidden) void limits.refresh(true);});
    // Existing native provider mutations are advertised by their owning adapter.
    if (limitsPanel.dataset.nativeControls === "true") {
    const {createResetCreditAction} = await import("/static/reset-credits.js?v=1");
    let resetStorage = null;
    try { resetStorage = localStorage; } catch (_) {}
    const resetStorageKey = `workspace-portal.reset-attempt.${location.origin}`;
    const store = conversationAssets.createDurableAttemptStore({storage: resetStorage,
      key: resetStorageKey,
      decode: (id, value) => typeof value.creditId === "string" && value.creditId.length <= 512 &&
        /^[0-9a-f]{64}$/.test(value.accountScope) ? {...value, id} : null});
    const withLock = navigator.locks?.request ? operation => navigator.locks.request(resetStorageKey,
      {ifAvailable: true}, lock => {
        if (!lock) throw new Error("A reset attempt is already running in another tab.");
        return operation();
      }) : null;
    resetAction = createResetCreditAction({request, store, withLock,
      confirm: message => globalThis.confirm(message), randomUUID: () => crypto.randomUUID(),
      refresh: async () => {limits.invalidate(); await limits.refresh(true);}, onChange: renderAccountDetails});
    const {createProviderPreview, renderProviderOperation} = await import("/static/codex-providers.js?v=14");
    const providerControls = dialog.querySelector("[data-provider-controls]");
    const providerSelect = dialog.querySelector("[data-provider-select]");
    const providerScope = dialog.querySelector("[data-provider-scope]");
    providerScope.value = slug ? "session" : "workspace";
    providerScope.querySelector('[value="session"]').disabled = !slug;
    const selectedProviderSession = () => providerScope.value === "session" ? slug : "";
    const switchProvider = dialog.querySelector("[data-provider-switch]");
    const cancelProvider = dialog.querySelector("[data-provider-cancel]");
    const inheritProvider = dialog.querySelector("[data-provider-inherit]");
    const recoverProvider = dialog.querySelector("[data-provider-recover]");
    const dismissProvider = dialog.querySelector("[data-provider-dismiss]");
    const providerActionError = dialog.querySelector("[data-provider-action-error]");
    const providerStatus = dialog.querySelector("[data-provider-status]");
    let providerFeedbackOperationId = "", observedProviderOperation = "";
    const renderProviderStatus = preview => {
      renderProviderOperation(providerStatus, preview.catalog?.operation, preview.catalog?.providers || [], providerFeedbackOperationId, tag => document.createElement(tag));
    };
    const clearProviderFeedback = () => {providerFeedbackOperationId = ""; providerActionError.hidden = true; renderProviderStatus(providers.state());};
    dialog.addEventListener("close", clearProviderFeedback);
    const cardContainer = limitsPanel.querySelector("[data-provider-cards]");
    limitsPanel.addEventListener("toggle", event => {
      toggle.setAttribute("aria-expanded", String(event.newState === "open"));
      if (event.newState === "closed") queueMicrotask(() => {if (!dialog.open && body.classList.contains("compact-sidebar")) toggle.focus();});
    });
    updateLimitsOverviewMode = () => {
      const compact = body.classList.contains("compact-sidebar");
      if (compact) {
        limitsPanel.setAttribute("popover", "auto");
        toggle.setAttribute("popovertarget", limitsPanel.id);
        toggle.setAttribute("aria-controls", limitsPanel.id);
        toggle.removeAttribute("aria-haspopup");
      } else {
        if (limitsPanel.matches(":popover-open")) limitsPanel.hidePopover();
        limitsPanel.removeAttribute("popover");
        toggle.removeAttribute("popovertarget");
        toggle.setAttribute("aria-controls", dialog.id);
        toggle.setAttribute("aria-haspopup", "dialog");
        toggle.setAttribute("aria-expanded", "false");
      }
    };
    updateLimitsOverviewMode();
    const cardNodes = new Map();
    let rejectedMemberCounts = null;
    let initialProviderOverview = null;
    try { initialProviderOverview = JSON.parse(limitsPanel.dataset.providerOverview || "null"); } catch (_) {}
    const relativeReset = epoch => {
      const difference = epoch * 1000 - Date.now(), absolute = Math.abs(difference);
      const [unit, divisor] = absolute < 3600000 ? ["minute", 60000] : absolute < 86400000 ? ["hour", 3600000] : ["day", 86400000];
      return new Intl.RelativeTimeFormat(undefined, {numeric:"auto"}).format(Math.round(difference / divisor), unit);
    };
    const renderProviderCards = preview => {
      if (!cardContainer || !preview.catalog) return;
      const memberIdentity = body.dataset.sessionObservation || "";
      const currentCounts = preview.memberCountsState === "known" && !preview.memberCountsFailed ? preview.memberCounts : preview.confirmedMemberCounts;
      const confirmed = slug && currentCounts && memberIdentity && currentCounts.session === slug && currentCounts.identity === memberIdentity ? currentCounts : null;
      if (confirmed && selectedMemberProviderID && !(confirmed.counts?.[selectedMemberProviderID] > 0)) rejectedMemberCounts = confirmed;
      else if (confirmed && confirmed !== rejectedMemberCounts) rejectedMemberCounts = null;
      const counts = confirmed && confirmed !== rejectedMemberCounts ? confirmed.counts : null;
      const cards = slug ? (counts ? preview.cards.filter(card => counts[card.provider.id] > 0) : []) : preview.cards;
      cardContainer.hidden = cards.length === 0;
      const ids = new Set(cards.map(card => card.provider.id));
      for (const [id, nodes] of cardNodes) if (!ids.has(id)) {nodes.group.remove(); cardNodes.delete(id);}
      for (const [index, card] of cards.entries()) {
        const {id, label} = card.provider;
        let nodes = cardNodes.get(id);
        if (!nodes) {
          const group = document.createElement("section"); group.className = "provider-card"; group.dataset.providerCard = id;
          const heading = document.createElement("div"), name = document.createElement("strong"), marker = document.createElement("span"), metadata = document.createElement("span");
          const members = document.createElement("span"), usage = document.createElement("div");
          const quantity = document.createElement("span"), account = document.createElement("div"), credits = document.createElement("span"), resets = document.createElement("span"), stale = document.createElement("span");
          heading.className = "provider-card-heading"; name.className = "provider-card-name"; marker.className = "provider-route-dot"; metadata.className = "provider-card-metadata";
          marker.dataset.selected = "false"; marker.setAttribute("role", "img"); marker.setAttribute("aria-hidden", "true");
          members.className = "provider-card-members"; usage.className = "provider-card-limits limits-window";
          quantity.className = "provider-card-quantity"; account.className = "provider-card-account limits-account-summary";
          credits.className = "provider-card-credits"; resets.className = "provider-card-resets"; stale.className = "provider-card-stale";
          heading.append(name, marker); metadata.append(members); account.append(credits, resets); group.append(heading, metadata, usage, quantity, account, stale);
          nodes = {group, heading, name, metadata, members, marker, usage, quantity, account, credits, resets, stale};
          cardNodes.set(id, nodes); cardContainer.append(group);
        }
        if (cardContainer.children[index] !== nodes.group) cardContainer.insertBefore(nodes.group, cardContainer.children[index] || null);
        const usage = providerUsageSummary(card.snapshot), reset = providerResetSummary(card.snapshot?.rateLimitResetCredits);
        const count = counts?.[id];
        nodes.name.textContent = label;
        nodes.members.textContent = Number.isInteger(count) ? `${count} ${count === 1 ? "member" : "members"}` : "";
        const lastConfirmed = Boolean(confirmed && preview.memberCountsState !== "known");
        nodes.members.title = lastConfirmed ? `Last confirmed session membership${confirmed.observedAt ? ` · ${new Date(confirmed.observedAt).toLocaleString()}` : ""}` : "";
        const selectedMemberRoute = selectedMemberProviderID === id;
        nodes.marker.dataset.selected = String(selectedMemberRoute);
        if (selectedMemberRoute) {
          nodes.marker.title = "Selected member's provider";
          nodes.marker.setAttribute("aria-label", "Selected member's provider");
          nodes.marker.removeAttribute("aria-hidden");
        } else {
          nodes.marker.removeAttribute("title");
          nodes.marker.removeAttribute("aria-label");
          nodes.marker.setAttribute("aria-hidden", "true");
        }
        nodes.usage.replaceChildren();
        if (usage.known) {
          const windowHeading = document.createElement("div"), windowName = document.createElement("strong"), amount = document.createElement("span"), meter = document.createElement("meter");
          windowHeading.className = "limits-window-heading"; windowName.textContent = usage.window; amount.textContent = `${usage.remaining}% remaining`;
          windowHeading.append(windowName, amount); meter.min = 0; meter.max = 100; meter.value = usage.remaining;
          meter.dataset.urgency = usage.urgency; meter.setAttribute("aria-label", `${usage.window}: ${usage.remaining}% remaining`);
          nodes.usage.append(windowHeading, meter);
          if (usage.resetsAt != null) {
            const resetLine = document.createElement("p"), time = document.createElement("time"), date = new Date(usage.resetsAt * 1000);
            resetLine.className = "limits-reset";
            time.dateTime = date.toISOString(); time.textContent = relativeReset(usage.resetsAt); time.title = date.toLocaleString(undefined, {timeZoneName:"short"});
            time.setAttribute("aria-label", `Resets ${time.title}`); resetLine.append("Resets ", time); nodes.usage.append(resetLine);
          }
        }
        nodes.usage.hidden = !usage.known;
        nodes.quantity.textContent = usage.quantity || ""; nodes.quantity.hidden = !usage.quantity;
        const credit = card.snapshot?.credits, balance = formatCreditBalance(credit?.balance);
        nodes.credits.textContent = credit?.unlimited ? "Unlimited credits" : balance != null ? `${balance} credits` :
          credit?.hasCredits === true ? "Credits available" : credit?.hasCredits === false ? "No credits" : "";
        nodes.credits.hidden = !nodes.credits.textContent;
        nodes.resets.textContent = reset.text; nodes.resets.hidden = !reset.known; nodes.resets.dataset.urgency = reset.urgency; nodes.resets.title = reset.label;
        nodes.account.hidden = nodes.credits.hidden && nodes.resets.hidden;
        nodes.stale.textContent = card.failed ? card.snapshot ? "Update failed. Showing the last available limits." : "Limits couldn't be loaded." : card.loading && !card.snapshot ? "Loading limits…" : "";
        nodes.stale.hidden = !nodes.stale.textContent;
        nodes.group.setAttribute("aria-label", label);
      }
      content.hidden = true;
    };
    providers = createProviderPreview({request, includeCards:true, session:selectedProviderSession(), memberSession:slug || "", memberIdentity:body.dataset.sessionObservation || "", initial:initialProviderOverview,
      retryInitialMs:refreshPolicy.retryInitialMs, retryMaxMs:refreshPolicy.retryMaxMs, onChange: preview => {
      const catalog = preview.catalog;
      if (!catalog) return;
      // Popup progress consumes only an exact matching operation below.
      providerCatalogSnapshot = catalog;
      document.dispatchEvent(new CustomEvent("workspace-provider-operation-observed"));
      renderProviderCards(preview);
      providerControls.hidden = false;
      if (JSON.stringify([...providerSelect.options].map(option => [option.value, option.textContent])) !== JSON.stringify(catalog.providers.map(provider => [provider.id, provider.label]))) {
        providerSelect.replaceChildren(...catalog.providers.map(provider => {const option = document.createElement("option"); option.value = provider.id; option.textContent = provider.label; return option;}));
      }
      providerSelect.value = preview.selected;
      const active = catalog.providers.find(provider => provider.id === catalog.active);
      dialog.querySelector("[data-provider-active]").textContent = `${catalog.session ? "Session default" : "Workspace default"}: ${active.label}${catalog.session && catalog.inherited ? " (inherited)" : ""}${catalog.workerOverrides ? ". Some workers have individual provider settings." : ""}`;
      const pending = ["waiting", "applying", "recovery-required"].includes(catalog.operation?.phase);
      switchProvider.disabled = providerBusy || pending || !preview.selected || preview.selected === catalog.active && (!catalog.session || !catalog.inherited && !catalog.workerOverrides);
      inheritProvider.hidden = !catalog.session || catalog.inherited && !catalog.workerOverrides;
      inheritProvider.disabled = providerBusy || pending;
      recoverProvider.hidden = catalog.operation?.phase !== "recovery-required";
      recoverProvider.disabled = providerBusy;
      cancelProvider.hidden = !(catalog.operation?.canCancel ?? catalog.operation?.phase === "waiting");
      dismissProvider.hidden = !catalog.operation || catalog.operation.dismissed || !["failed", "canceled", "applied"].includes(catalog.operation.phase);
      dismissProvider.disabled = providerBusy;
      cancelProvider.disabled = providerBusy;
      renderProviderStatus(preview);
      if (providerAttempt && (catalog.operation?.id === providerAttempt.id || catalog.active === providerAttempt.target)) providerAttempt = null;
      if ((catalog.session || "") === (slug || "")) {
        const activeChanged = observedActiveProvider && observedActiveProvider !== catalog.active;
        observedActiveProvider = catalog.active;
        const completedOperation = catalog.operation?.phase === "applied" ? catalog.operation.id : "";
        const appliedChanged = completedOperation && completedOperation !== observedProviderOperation;
        if (completedOperation) observedProviderOperation = completedOperation;
        if ((activeChanged || appliedChanged) && preview.memberCountsState !== "known") queueMicrotask(() => providers.invalidateMemberCounts());
        if (activeChanged || appliedChanged || (!client.provider && limitsSnapshot?.provider && limitsSnapshot.provider.id !== catalog.active)) {
          limits.invalidate({clearSnapshot:true}); void limits.refresh(true);
          document.dispatchEvent(new CustomEvent("workspace-provider-changed"));
        }
      }
      document.getElementById("codex-limits-title").textContent = `Provider and limits · ${catalog.providers.find(provider => provider.id === preview.selected)?.label || ""}`;
      renderAccountDetails();
    }});
    document.addEventListener("workspace-worker-provider-refresh", () => {providers.invalidateMemberCounts(); void providers.refresh();});
    document.addEventListener("workspace-worker-provider-observed", () => {renderProviderCards(providers.state());});
    providerSelect.addEventListener("change", () => {clearProviderFeedback(); providers.select(providerSelect.value);});
    providerScope.addEventListener("change", () => {providerAttempt = null; clearProviderFeedback(); void providers.setSession(selectedProviderSession());});
    const providerMutation = async (action, inherit = false) => {
      if (providerBusy) return;
      const preview = providers.state();
      const switching = action === "switch";
      if (!switching && !preview.catalog?.operation) return;
      const target = inherit ? preview.catalog.default : preview.selected;
      if (switching && (!providerAttempt || providerAttempt.target !== target || providerAttempt.inherit !== inherit)) providerAttempt = {id: crypto.randomUUID(), target, inherit};
      providerFeedbackOperationId = switching ? providerAttempt.id : preview.catalog.operation.id;
      providerBusy = true; switchProvider.disabled = true; cancelProvider.disabled = true;
      providerActionError.hidden = true;
      try {
        await request(`/api/codex-providers/${action}`, {method:"POST", body:JSON.stringify(switching ? {providerId:providerAttempt.target,idempotencyKey:providerAttempt.id,session:selectedProviderSession(),...(inherit ? {inherit:true} : {})} : {operationId:preview.catalog.operation.id,session:selectedProviderSession()})});
      } catch (error) {providerActionError.textContent = error.message; providerActionError.hidden = false;}
      finally {providerBusy = false; await providers.refresh();}
    };
    switchProvider.addEventListener("click", () => {void providerMutation("switch");});
    cancelProvider.addEventListener("click", () => {void providerMutation("cancel");});
    inheritProvider.addEventListener("click", () => {void providerMutation("switch",true);});
    recoverProvider.addEventListener("click", () => {void providerMutation("recover");});
    dismissProvider.addEventListener("click", () => {void providerMutation("dismiss");});
    let providerLeaving = false;
    const refreshVisibleProviders = () => {
      if (document.hidden || providerLeaving) providers.pause();
      else void providers.resume();
    };
    document.addEventListener("visibilitychange", refreshVisibleProviders);
    globalThis.addEventListener("pagehide", () => {providerLeaving = true; refreshVisibleProviders();});
    globalThis.addEventListener("pageshow", () => {providerLeaving = false; refreshVisibleProviders();});
    void providers.start();
    if (document.hidden) providers.pause(); else void providers.refresh();
    const providerPoll = globalThis.setInterval(() => {
      if (document.hidden || providerLeaving) return;
      const retry = providers.retryIfDue();
      if (retry) void retry;
      else if (dialog.open || document.querySelector("#codex-settings-dialog[open], #team-settings-dialog[open]") || ["waiting", "applying"].includes(providers.state().catalog?.operation?.phase)) void providers.refresh();
    }, 1000);
    globalThis.addEventListener("pagehide", event => {if (!event.persisted) {globalThis.clearInterval(providerPoll); providers.stop();}});
    globalThis.addEventListener("storage", event => {
      if (event.key === resetStorageKey || event.key === null) resetAction.reload();
    });
    globalThis.addEventListener("focus", () => resetAction.reload());
    }
    const refreshVisibleLimits = () => { if (!document.hidden && !limitsLeaving) void limits.refresh(); else { limits.pause(); notice.cancel(); } };
    globalThis.addEventListener("pagehide", () => { limitsLeaving = true; refreshVisibleLimits(); });
    globalThis.addEventListener("pageshow", () => { limitsLeaving = false; refreshVisibleLimits(); });
    document.addEventListener("visibilitychange", refreshVisibleLimits);
    globalThis.addEventListener("focus", refreshVisibleLimits);
    globalThis.setInterval(() => {refreshVisibleLimits(); if (!document.hidden && !limitsLeaving) void providers?.refresh();}, refreshPolicy.limitsMs);
    refreshVisibleLimits();
  }

  let indexNavigationPending = false;
  let indexRefreshTimer = null;
  let indexProgressTimer = null;
  let indexRefreshRunning = false, indexProgressRunning = false, indexHasRunningOperations = false;
  let indexFullNextAt = 0, indexProgressNextAt = 0;
  const indexReads = createReadScope();
  let indexFailure = null, progressFailure = null;
  const renderIndexWarning = () => {
    const warning = document.getElementById("index-status-warning");
    if (!warning) return;
    warning.textContent = indexFailure?.warning ? indexFailure.error.message :
      progressFailure?.warning ? `Operation status is temporarily unavailable: ${progressFailure.error.message}` :
        "";
    warning.hidden = !warning.textContent;
  };
  const indexNotice = conversationAssets.createRefreshNotice({render: state => {indexFailure = state; renderIndexWarning();}});
  const updateIndexSnapshotNotice = createIndexSnapshotNotice(indexNotice);
  const progressNotice = conversationAssets.createRefreshNotice({render: state => {progressFailure = state; renderIndexWarning();}});
  const updateText = (element, value) => {
    if (element.textContent !== value) element.textContent = value;
  };
  const reconcileOrder = (parent, elements) => {
    let next = parent.firstElementChild;
    for (const element of elements) {
      if (element === next) next = next.nextElementSibling;
      else parent.insertBefore(element, next);
    }
  };
  const indexOperationRows = new Map();
  const renderIndexOperations = (operations) => {
    const panel = document.getElementById("operations");
    const list = document.getElementById("operation-list");
    const count = document.getElementById("operation-count");
    if (!panel || !list || !count) return false;
    const records = [...(operations || [])].sort((left, right) => (
      (Date.parse(right.updatedAt || right.startedAt || "") || 0) -
      (Date.parse(left.updatedAt || left.startedAt || "") || 0)
    ));
    updateText(count, String(records.length));
    panel.hidden = records.length === 0;
    let localStorage = null;
    let sessionStorage = null;
    try { localStorage = globalThis.localStorage; } catch (_error) {}
    try { sessionStorage = globalThis.sessionStorage; } catch (_error) {}
    cleanupCompletedDeleteStorage(records, [localStorage, sessionStorage]);
    const present = new Set(), ordered = [];
    for (const operation of records) {
      const key = JSON.stringify([operation.slug, operation.kind, operation.receiptId || operation.options?.journalId || ""]);
      present.add(key);
      const preparing = operation.kind === "archive" && operation.state === "running" && ["checking", "lead_fixing_blockers", "rechecking"].includes(operation.phase);
      const shape = JSON.stringify([operation.state, Boolean(operation.options?.force), preparing, preparing && operation.attempt]);
      const elapsedStart = Date.parse(operation.startedAt || operation.updatedAt || "");
      const presentation = lifecyclePresentation(
        operation, "", Number.isFinite(elapsedStart) ? Date.now() - elapsedStart : 0,
      );
      let entry = indexOperationRows.get(key);
      if (entry && entry.shape !== shape) {
        entry.item.remove();
        indexOperationRows.delete(key);
        entry = null;
      }
      if (!entry) {
        entry = {operation, shape};
        const item = document.createElement("article");
        item.className = `operation-item ${operation.state || "paused"}`;

        const summary = document.createElement("div");
        summary.className = "operation-item-summary";
        const identity = document.createElement("div");
        const name = operation.state === "complete" && operation.kind === "delete" ?
          document.createElement("strong") : document.createElement("a");
        name.textContent = operation.slug || "Unknown session";
        if (name instanceof HTMLAnchorElement) name.href = `/${encodeURIComponent(operation.slug)}/`;
        const phase = document.createElement("span");
        phase.className = "muted";
        phase.textContent = `${lifecycleKindLabel(operation.kind)} · ${operation.progress?.stage || lifecyclePhaseLabel(operation.phase)}`;
        identity.append(name, phase);

        const state = document.createElement("span");
        state.className = `operation-state ${presentation.tone}`;
        state.textContent = operation.state === "running" ? presentation.detail : presentation.title;
        summary.append(identity, state);
        item.append(summary);

        let detail = null;
        if (operation.state === "failed" || operation.state === "paused") {
          detail = document.createElement("p");
          detail.className = operation.state === "failed" ? "operation-error" : "muted";
          detail.textContent = presentation.detail;
          item.append(detail);
        }

        const actions = document.createElement("div");
        if (preparing) {
          const cancel = document.createElement("button");
          cancel.type = "button"; cancel.className = "quiet"; cancel.textContent = "Cancel preparation";
          cancel.addEventListener("click", async () => {
            cancel.disabled = true;
            try {
              const {slug, receiptId, attempt} = entry.operation;
              await createSessionClient(slug, request).cancelArchivePreparation(receiptId, attempt);
              await refreshIndexStatus();
            } catch (error) {
              cancel.disabled = false;
              const warning = document.getElementById("index-status-warning");
              if (warning) { warning.textContent = error.message; warning.hidden = false; }
            }
          });
          actions.append(cancel);
        }
        actions.className = "operation-item-actions";
        if (operation.state === "failed" || operation.state === "paused") {
          const retry = document.createElement("button");
          retry.type = "button";
          retry.textContent = `Retry ${operation.kind}`;
          retry.addEventListener("click", async () => {
            const operation = entry.operation;
            retry.disabled = true;
            retry.textContent = "Retrying…";
            try {
              await request(`${apiPath(operation.slug, "operation")}/retry`, {
                method: "POST", body: JSON.stringify({
                  receiptId: operation.receiptId || "",
                  journalId: operation.options?.journalId || "",
                }),
              });
              if (indexRefreshTimer !== null) clearTimeout(indexRefreshTimer);
              indexRefreshTimer = setTimeout(refreshIndexStatus, 0);
            } catch (error) {
              const warning = document.getElementById("index-status-warning");
              if (warning) {
                warning.textContent = `Unable to retry ${operation.kind}: ${error.message}`;
                warning.hidden = false;
              }
            } finally {
              retry.disabled = false;
              retry.textContent = `Retry ${operation.kind}`;
            }
          });
          actions.append(retry);
          if (operation.kind === "delete" && !operation.options?.force) {
            const forceRetry = document.createElement("button");
            forceRetry.type = "button";
            forceRetry.className = "danger";
            forceRetry.textContent = "Force delete";
            forceRetry.addEventListener("click", async () => {
              const operation = entry.operation;
              if (!globalThis.confirm(
                operation.managed ? "Force deletion may discard dirty worktrees. Continue?" :
                  "Force deletion may discard dirty worktrees or interrupt an active Codex turn. Continue?",
              )) return;
              forceRetry.disabled = true;
              forceRetry.textContent = "Forcing…";
              try {
                await request(`${apiPath(operation.slug, "operation")}/retry`, {
                  method: "POST", body: JSON.stringify({
                    receiptId: operation.receiptId || "",
                    journalId: operation.options?.journalId || "",
                    force: true,
                  }),
                });
                if (indexRefreshTimer !== null) clearTimeout(indexRefreshTimer);
                indexRefreshTimer = setTimeout(refreshIndexStatus, 0);
              } catch (error) {
                const warning = document.getElementById("index-status-warning");
                if (warning) {
                  warning.textContent = `Unable to force deletion: ${error.message}`;
                  warning.hidden = false;
                }
              } finally {
                forceRetry.disabled = false;
                forceRetry.textContent = "Force delete";
              }
            });
            actions.append(forceRetry);
          }
        }
        if (operation.state === "failed" || operation.state === "complete") {
          const dismiss = document.createElement("button");
          dismiss.type = "button";
          dismiss.className = "quiet";
          dismiss.textContent = "Dismiss";
          dismiss.addEventListener("click", async () => {
            const operation = entry.operation;
            dismiss.disabled = true;
            try {
              await request(apiPath(operation.slug, "operation"), {
                method: "DELETE",
                body: JSON.stringify({receiptId: operation.receiptId || ""}),
              });
              item.remove();
              const remaining = list.childElementCount;
              count.textContent = String(remaining);
              panel.hidden = remaining === 0;
            } catch (error) {
              dismiss.disabled = false;
              const warning = document.getElementById("index-status-warning");
              if (warning) {
                warning.textContent = `Unable to dismiss operation: ${error.message}`;
                warning.hidden = false;
              }
            }
          });
          actions.append(dismiss);
        }
        if (actions.childElementCount) item.append(actions);

        entry.item = item;
        entry.update = (operation, presentation) => {
          updateText(phase, `${lifecycleKindLabel(operation.kind)} · ${operation.progress?.stage || lifecyclePhaseLabel(operation.phase)}`);
          state.className = `operation-state ${presentation.tone}`;
          updateText(state, operation.state === "running" ? presentation.detail : presentation.title);
          if (detail) updateText(detail, presentation.detail);
        };
        indexOperationRows.set(key, entry);
      }
      entry.operation = operation;
      entry.update(operation, presentation);
      ordered.push(entry.item);
    }
    for (const [key, entry] of indexOperationRows) {
      if (!present.has(key)) { entry.item.remove(); indexOperationRows.delete(key); }
    }
    reconcileOrder(list, ordered);
    return records.some((operation) => operation.state === "running");
  };
  const updateIndexSessionCount = (kind, protectedCount = 0) => {
    const list = document.querySelector(`[data-session-list="${kind}"]`);
    const work = kind === "active";
    const count = list.querySelectorAll("[data-session-slug]").length + protectedCount;
    updateText(document.getElementById(work ? "active-count" : "archive-count"), String(count));
    const empty = list.querySelector(".empty");
    if (count) empty?.remove();
    else if (!empty) {
      const message = document.createElement("p");
      message.className = "empty";
      message.textContent = work ? "No work sessions." : "No archived sessions.";
      list.append(message);
    }
  };

  const archiveDetails = document.querySelector("[data-archive-demand]");
  const archiveReads = createReadScope();
  let protectedArchiveCount = 0;
  const refreshProtectedLinks = (slugs, selector, archived = false) => {
    const list = document.querySelector(selector);
    if (!list) return 0;
    const existing = new Map(Array.from(list.children).map(link => [link.getAttribute("href"), link]));
    const names = new Set((Array.isArray(slugs) ? slugs : []).filter(slug =>
      typeof slug === "string" && /^[A-Za-z0-9][A-Za-z0-9_-]*$/.test(slug)));
    const links = Array.from(names, slug => {
      const href = `/${encodeURIComponent(slug)}/`;
      const previous = existing.get(href);
      if (previous) { existing.delete(href); return previous; }
      const link = document.createElement("a");
      link.className = archived ? "session-card archived" : "session-card"; link.setAttribute("href", href);
      const label = document.createElement("strong");
      label.textContent = slug; link.append(label);
      return link;
    });
    for (const link of existing.values()) link.remove();
    reconcileOrder(list, links);
    list.hidden = links.length === 0;
    return links.length;
  };

  const clearArchiveLinks = () => {
    archiveReads.pause();
    protectedArchiveCount = refreshProtectedLinks([], "[data-protected-archive-links]", true);
    if (archiveDetails) updateIndexSessionCount("archived");
  };
  const refreshArchiveLinks = async () => {
    clearArchiveLinks();
    if (!archiveDetails?.open || document.hidden || indexReads.paused) return;
    archiveReads.resume();
    const read = archiveReads.begin(refreshPolicy.detailsDeadlineMs);
    try {
      const payload = await request("/api/index-status?archive=1", {signal: read.signal});
      if (!read.isCurrent() || !archiveDetails.open || document.hidden) return;
      protectedArchiveCount = refreshProtectedLinks(payload.protectedArchiveLinks, "[data-protected-archive-links]", true);
      updateIndexSessionCount("archived", protectedArchiveCount);
    } catch (error) {
      if (read.isCurrent()) indexNotice.failure(error);
    } finally { read.finish(); }
  };
  archiveDetails?.addEventListener("toggle", refreshArchiveLinks);

  const refreshIndexStatus = async () => {
    if (!body.hasAttribute("data-index")) return;
    if (indexNavigationPending || document.hidden || indexReads.paused || indexRefreshRunning) return;
    if (indexRefreshTimer !== null) clearTimeout(indexRefreshTimer);
    indexRefreshTimer = null;
    indexRefreshRunning = true;
    const read = indexReads.begin();
    let nextRefresh = refreshPolicy.indexMs;
    try {
      const payload = await request("/api/index-status", {signal: read.signal});
      if (indexNavigationPending || !read.isCurrent()) return;
      indexHasRunningOperations = renderIndexOperations(payload.operations);
      scheduleIndexProgress();
      updateIndexSnapshotNotice(payload);
      const protectedCount = refreshProtectedLinks(payload.protectedWorkLinks, "[data-protected-work-links]");
      const statuses = indexStatusOrder(payload.sessions);
      if (!indexStatusFreshForPage(body.dataset.indexGeneratedAt, payload.generatedAt)) {
        updateIndexSessionCount("active", protectedCount);
        return;
      }
      const sidebar = document.querySelector(".index-sidebar");
      const previousSidebarTop = sidebar?.scrollTop || 0;
      const existing = new Map(Array.from(document.querySelectorAll("[data-session-slug]"))
        .map((card) => [card.dataset.sessionSlug, card]));
      const present = new Set(statuses.map((item) => item.slug));
      if (payload.authoritative) {
        for (const [slug, card] of existing) if (!present.has(slug)) card.remove();
      }
      for (const item of statuses) {
        let card = existing.get(item.slug);
        if (!card) {
          card = document.getElementById("session-card-template").content.firstElementChild.cloneNode(true);
          card.dataset.sessionSlug = item.slug;
          card.href = `/${encodeURIComponent(item.slug)}/`;
          card.querySelector("strong").textContent = item.slug;
        }
        card.dataset.sessionObservation = item.observationIdentity || "";
        card.classList.toggle("archived", item.archived);
        card.querySelector(".status-dot").classList.toggle("active", !item.archived);
        const target = document.querySelector(`[data-session-list="${item.archived ? "archived" : "active"}"]`);
        if (card.parentElement !== target) target.append(card);
      }
      updateIndexSessionCount("active", protectedCount);
      updateIndexSessionCount("archived", protectedArchiveCount);
      const cards = Array.from(document.querySelectorAll("[data-session-slug]"));
      const bySlug = new Map(statuses.map((item) => [item.slug, item]));
      for (const card of cards) {
        const item = bySlug.get(card.dataset.sessionSlug);
        if (!item) continue;
        const updated = card.querySelector("[data-session-updated]");
        if (updated) {
          const prefix = card.classList.contains("archived") ? "Finalized" : "Updated";
          updateText(updated, `${prefix} ${activityAge(item.updatedAt)}`);
          updated.dataset.updatedAt = item.updatedAt;
          updated.title = new Date(item.updatedAt).toLocaleString();
        }
        const repositories = card.querySelector("[data-session-repositories]");
        if (repositories) updateText(repositories, `${item.repositoryCount} ${item.repositoryCount === 1 ? "repository" : "repositories"}`);
        const clusters = card.querySelector("[data-session-clusters]");
        if (clusters) {
          const state = indexClusterPresentation(item);
          updateText(clusters, state.text);
          clusters.title = state.title;
          clusters.hidden = state.hidden;
        }
        const sensitiveBadge = card.querySelector("[data-session-sensitive]");
        if (sensitiveBadge) sensitiveBadge.hidden = !item.sensitive;
        const lifecycle = card.querySelector("[data-session-lifecycle]");
        if (lifecycle) {
          updateText(lifecycle, item.pendingLifecycle ? `${item.pendingLifecycle} pending` : "");
          lifecycle.hidden = !item.pendingLifecycle;
        }
      }
      for (const grid of document.querySelectorAll(".session-grid")) {
        const gridCards = Array.from(grid.querySelectorAll(":scope > [data-session-slug]"));
        const ordered = indexStatusOrder(gridCards.map((card) => bySlug.get(card.dataset.sessionSlug)).filter(Boolean))
          .map((item) => gridCards.find((card) => card.dataset.sessionSlug === item.slug))
          .filter(Boolean);
        reconcileOrder(grid, ordered);
      }
      document.dispatchEvent(new Event("session-list-updated"));
      if (sidebar) sidebar.scrollTop = previousSidebarTop;
    } catch (error) {
      nextRefresh = refreshPolicy.indexRetryMs;
      if (read.isCurrent()) {
        refreshProtectedLinks([], "[data-protected-work-links]");
        updateIndexSessionCount("active");
        indexNotice.failure(error);
      }
    } finally {
      read.finish(); indexRefreshRunning = false;
      indexFullNextAt = Date.now() + nextRefresh;
      if (!indexNavigationPending && !document.hidden && !indexReads.paused) {
        indexRefreshTimer = setTimeout(refreshIndexStatus, nextRefresh);
      }
    }
  };
  const scheduleIndexProgress = () => {
    if (indexProgressTimer !== null) clearTimeout(indexProgressTimer);
    indexProgressTimer = null;
    if (indexHasRunningOperations && !indexNavigationPending && !document.hidden && !indexReads.paused && !indexProgressRunning) {
      indexProgressTimer = setTimeout(refreshIndexProgress, Math.max(refreshPolicy.indexProgressMs, indexProgressNextAt - Date.now()));
    }
  };
  const refreshIndexProgress = async () => {
    indexProgressTimer = null;
    if (indexNavigationPending || document.hidden || indexReads.paused || indexProgressRunning) return;
    indexProgressRunning = true;
    const read = indexReads.begin();
    let delay = refreshPolicy.indexProgressMs;
    try {
      const payload = await request("/api/index-status?progress=1", {signal: read.signal});
      if (read.isCurrent() && !indexNavigationPending) {
        indexHasRunningOperations = renderIndexOperations(payload.operations);
        progressNotice.success();
      }
    } catch (error) {
      delay = refreshPolicy.indexMs;
      if (read.isCurrent()) progressNotice.failure(error);
    } finally {
      read.finish(); indexProgressRunning = false;
      indexProgressNextAt = Date.now() + delay;
      scheduleIndexProgress();
    }
  };
  const pauseIndexReads = () => {
    indexReads.pause();
    clearArchiveLinks();
    if (indexRefreshTimer !== null) clearTimeout(indexRefreshTimer);
    if (indexProgressTimer !== null) clearTimeout(indexProgressTimer);
    indexRefreshTimer = indexProgressTimer = null;
  };
  const resumeIndexReads = () => {
    if (document.hidden || indexNavigationPending) return;
    const restoreArchive = indexReads.paused && archiveDetails?.open;
    indexReads.resume();
    if (restoreArchive) void refreshArchiveLinks();
    if (indexRefreshTimer === null && !indexRefreshRunning) indexRefreshTimer = setTimeout(refreshIndexStatus, Math.max(0, indexFullNextAt - Date.now()));
    scheduleIndexProgress();
  };
  const isPiCreation = form => form?.id === "new-session-form" && form.elements.backend?.value === "pi";
  const selectedCreationOption = form => form?.elements?.backend?.selectedOptions?.[0];
  const textOnlyCreation = form => selectedCreationOption(form)?.hasAttribute("data-text-only") === true;
  const managedCreationAttachments = form => selectedCreationOption(form)?.hasAttribute("data-managed-attachments") === true;
  const creationUploadsHeld = form => textOnlyCreation(form) && !managedCreationAttachments(form);
  const fixedCreationProvider = form => selectedCreationOption(form)?.dataset.fixedProvider ||
    (textOnlyCreation(form) ? creationProviderOptions(form)?.defaultProvider || "" : "");
  const creationProviderProjections = new WeakMap();
  const creationProviderOptions = form => {
    const option = selectedCreationOption(form);
    if (!option?.dataset.creationProviderOptions) return null;
    if (!creationProviderProjections.has(option)) {
      let projection = null;
      try {
        const value = JSON.parse(option.dataset.creationProviderOptions);
        if (typeof value?.defaultProvider === "string" && Array.isArray(value.providers)) projection = value;
      } catch (_) { /* A missing capability leaves the legacy picker. */ }
      creationProviderProjections.set(option, projection);
    }
    return creationProviderProjections.get(option);
  };
  const creationProviderProfile = (form, id = creationProviderValue(form)) =>
    creationProviderOptions(form)?.providers?.find(provider => provider.id === id);
  const piCreationDigest = form =>
    creationProviderProfile(form)?.piProviderDigest || form.elements.piProviderDigest?.dataset.legacyDigest ||
      form.elements.piProviderDigest?.defaultValue;
  const creationProviderAllowed = (form, id) => {
    const profile = creationProviderProfile(form, id);
    if (id === "openai" && (isPiCreation(form) || textOnlyCreation(form)) && !profile?.models?.length) return false;
    if (!creationProviderOptions(form)) return !isPiCreation(form) || id === "";
    if (!profile) return isPiCreation(form) && id === "";
    const encoded = textOnlyCreation(form) && form.elements.team?.selectedOptions?.[0]?.dataset.creationProviderIds;
    try { return !encoded || JSON.parse(encoded).includes(id); }
    catch (_) { return false; }
  };
  const creationDaybreakSupported = form => isPiCreation(form) || textOnlyCreation(form) ?
    creationProviderValue(form) === "openai" && creationProviderAllowed(form, "openai") &&
      creationProviderProfile(form)?.daybreak === true :
    selectedCreationOption(form)?.hasAttribute("data-supports-daybreak");
  const creationDaybreakEnabled = form => form.elements.daybreak?.type === "checkbox" ?
    form.elements.daybreak.checked : form.elements.daybreak?.value === "true";
  const creationUsesSubscription = form => (creationProviderValue(form) ||
    form.elements.provider?.dataset.providerDefault) === "openai";
  const daybreakBluePreset = "blue-v2";
  const installedCreationDaybreakPreset = form =>
    (!isPiCreation(form) && !textOnlyCreation(form) && form.dataset.codexDaybreakPolicy) ||
    form.dataset.daybreakStartingModel || "";
  const creationDaybreakPreset = form => creationDaybreakEnabled(form) ?
    form.elements.daybreak.dataset.preset || "" : "";
  const creationLeadEdited = form => form.elements.model?.dataset.userEdited === "true" ||
    form.elements.effort?.dataset.userEdited === "true";
  const creationPresetLead = (form, team = form.elements.team?.selectedOptions?.[0]) => {
    const profile = creationProviderProfile(form);
    const pi = isPiCreation(form);
    const projection = creationDaybreakPreset(form);
    const useProviderDefault = !projection && team?.value === "solo" && (pi || textOnlyCreation(form));
    const model = (useProviderDefault && profile?.defaultModel) ||
      (pi ? team?.dataset.piLeadModel : team?.dataset.leadModel) || form.elements.model.value;
    const effort = (useProviderDefault && profile?.defaultEffort) ||
      (pi ? team?.dataset.piLeadEffort : team?.dataset.leadEffort) || form.elements.effort.value;
    const projectedModel = projection === daybreakBluePreset ? team?.dataset.daybreakBlueLeadModel : projection;
    return {model: projectedModel || model, effort};
  };
  const applyCreationPresetDraft = (form, draft) => {
    const field = form.elements.daybreak;
    if (!field) return;
    if (field.type === "checkbox") field.checked = draft.daybreak === "true";
    else field.value = draft.daybreak || "";
    field.dataset.preset = draft.daybreakPreset || "";
    if (installedCreationDaybreakPreset(form) || draft.daybreakPreset) {
      form.elements.model.dataset.userEdited = String(draft.leadEdited === true);
      form.elements.effort.dataset.userEdited = String(draft.leadEdited === true);
    }
  };
  const startingModelRows = form => {
    const team = form.elements.team?.selectedOptions?.[0];
    const projected = creationDaybreakPreset(form);
    const {model, effort} = form.elements;
    const lead = {role: "lead", model: model.value, effort: effort.value};
    let members = [];
    const encoded = projected === daybreakBluePreset ? team?.dataset.daybreakBlueMembers :
      isPiCreation(form) ? team?.dataset.piStartingMembers : team?.dataset.startingMembers;
    try { members = JSON.parse(encoded || "[]"); }
    catch (_) { /* A missing display projection cannot add starting members. */ }
    return [lead, ...members.map(member => projected && projected !== daybreakBluePreset ?
      {...member, model: projected} : member)];
  };
  const renderCreationStartingPreset = form => {
    const field = form.elements.daybreak;
    if (!field) return false;
    const supported = creationDaybreakSupported(form);
    const locked = form.dataset.requestLocked === "true";
    if (field.type === "checkbox") field.closest("label").hidden = !supported;
    field.disabled = locked || field.type === "checkbox" && !supported;
    const mode = field.querySelector('option[value="true"]');
    if (mode) mode.disabled = !supported && !creationDaybreakEnabled(form);
    const help = form.querySelector("[data-creation-daybreak-help]");
    if (help) help.hidden = locked || supported || creationDaybreakEnabled(form) ||
      !creationProviderAllowed(form, "openai") || creationProviderProfile(form, "openai")?.daybreak !== true;
    const preview = form.querySelector("[data-creation-starting-models]");
    const rows = preview ? startingModelRows(form) : [];
    if (preview) {
      const settings = JSON.stringify(rows);
      if (preview.dataset.settings !== settings) {
        preview.dataset.settings = settings;
        const groups = new Map();
        for (const {role, model, effort} of rows) {
          if (!model || !effort) continue;
          const label = `${role.charAt(0).toUpperCase()}${role.slice(1)} · ${model} / ${effort}`;
          groups.set(label, (groups.get(label) || 0) + 1);
        }
        preview.hidden = groups.size === 0;
        preview.querySelector("ul").replaceChildren(...Array.from(groups, ([pair, count]) => {
          const item = document.createElement("li");
          item.textContent = count > 1 ? `${count} × ${pair}` : pair;
          return item;
        }));
      }
      preview.querySelector("[data-starting-lead-override]").hidden =
        !creationDaybreakPreset(form) || !creationLeadEdited(form) || rows.length < 2;
    }
    const conflict = form.querySelector("[data-creation-daybreak-conflict]");
    if (!conflict) return false;
    const preset = creationDaybreakPreset(form);
    const installed = installedCreationDaybreakPreset(form);
    const subscription = creationUsesSubscription(form);
    const legacy = creationDaybreakEnabled(form) && supported && subscription && installed && !preset;
    let issue = "";
    if (creationDaybreakEnabled(form) && !locked) {
      if (installed && !creationProviderValue(form) && !form.elements.provider?.dataset.providerDefault) {
        issue = "Checking Daybreak availability…";
      } else if (!supported || preset && !subscription) issue = "Choose Codex subscription to enable Daybreak.";
      else if (legacy || preset && preset !== installed ||
          preset === daybreakBluePreset && !form.elements.team?.selectedOptions?.[0]?.dataset.daybreakBlueLeadModel) {
        issue = "Use the current Daybreak preset or switch to Standard.";
      } else if (installed) {
        const projectedProvider = creationProviderProfile(form);
        const catalog = textOnlyCreation(form) ? creationPresetModelOptions(form) || [] :
          projectedProvider?.models || selectModelCatalogs.get(form.elements.model);
        const unavailable = row => !catalog?.some(model => {
          if (model.model !== row.model ||
              !model.supportedReasoningEfforts?.some(effort => effort.reasoningEffort === row.effort)) return false;
          if (projectedProvider) return projectedProvider.daybreak === true;
          const programs = model.availableAccessPrograms;
          if (preset === daybreakBluePreset) {
            return programs?.cyber?.includes("daybreakBlue") && programs.daybreakAvailability === "available" &&
              catalog.filter(entry => entry.model === row.model).length === 1;
          }
          return programs?.cyber?.some(program => program === "daybreakBlue" || program === "daybreakRed") &&
            !["enrollmentRequired", "unavailableForModel"].includes(programs.daybreakAvailability);
        });
        if (!catalog && form.elements.model.dataset.catalogUnavailable !== "true") issue = "Checking Daybreak availability…";
        else if (unavailable(rows[0])) issue =
          "Daybreak is unavailable for the lead's model and reasoning effort. Choose a supported combination in Options or switch to Standard.";
        else {
          const member = rows.slice(1).find(unavailable);
          if (member) issue = `Daybreak is unavailable for the ${member.role} setting (${member.model} / ${member.effort}). Choose a compatible provider or switch to Standard.`;
        }
      }
    }
    conflict.hidden = !issue;
    if (issue) conflict.querySelector("p").textContent = issue;
    const clear = conflict.querySelector("[data-clear-creation-daybreak]");
    if (clear) clear.hidden = field.type !== "checkbox" && !legacy && (!preset || preset === installed);
    const useCurrent = conflict.querySelector("[data-use-creation-daybreak]");
    if (useCurrent) useCurrent.hidden = !issue || !supported || !subscription || !installed || preset === installed;
    return Boolean(issue);
  };
  const fixedTeamOptions = form => Array.from(form.elements.team?.querySelectorAll("[data-snajpagent-team]") || []);
  const defaultCreationTeam = form => {
    const options = textOnlyCreation(form) ? fixedTeamOptions(form) : Array.from(form.elements.team?.options || []);
    return options.find(option => option.defaultSelected) || options[0];
  };
  const creationTeamVisible = form => !textOnlyCreation(form) ||
    Boolean(fixedTeamOptions(form).length || form.elements.team?.value && form.elements.team.value !== "solo");
  const fixedPairAvailable = (form) => {
    const {model, effort} = form.elements;
    return selectModelCatalogs.get(model)?.some(candidate => candidate.model === model.value &&
      candidate.supportedReasoningEfforts?.some(option => option.reasoningEffort === effort.value)) === true;
  };
  const fixedTeamOption = form => {
    const selected = form.elements.team?.selectedOptions[0];
    return textOnlyCreation(form) && selected?.hasAttribute("data-snajpagent-team") ? selected : null;
  };
  const fixedCreationLead = form => {
    if (!fixedTeamOption(form) || creationDaybreakPreset(form)) return false;
    const profile = creationProviderProfile(form);
    return creationDaybreakEnabled(form) || profile?.standardLeadOverride !== true ||
      Boolean(profile.daybreak && !profile.standardFullTeamModels?.length);
  };
  const creationPresetModelOptions = form => {
    const profile = creationProviderProfile(form);
    if (!textOnlyCreation(form)) return profile?.models;
    const team = fixedTeamOption(form);
    if (creationDaybreakPreset(form)) return team ? profile?.fullTeamModels : profile?.daybreakModels;
    if (team && profile?.daybreak && !fixedCreationLead(form)) return profile.standardFullTeamModels;
    return profile?.models;
  };
  const supportsCreationPreview = form => !isPiCreation(form) && selectedCreationOption(form)?.dataset.cliPreview !== "false";
  const applyFixedCreationProvider = (form, provider) => {
    const select = form.elements.provider;
    if (select.options.length !== 1 || select.value !== provider) {
      const option = document.createElement("option");
      option.value = provider;
      option.textContent = provider;
      select.replaceChildren(option);
    }
    select.dataset.providerIntent = provider;
    delete select.dataset.creationProviderOptions;
    select.disabled = true;
  };
  const renderCreationProviders = (form, id) => {
    const options = creationProviderOptions(form);
    if (!options) {
      if (textOnlyCreation(form)) applyFixedCreationProvider(form, id);
      if (isPiCreation(form)) form.elements.provider.dataset.providerIntent = id;
      return;
    }
    const select = form.elements.provider;
    const encoded = selectedCreationOption(form).dataset.creationProviderOptions;
    if (select.dataset.creationProviderOptions !== encoded) {
      select.replaceChildren(...options.providers.map(provider => {
        const option = document.createElement("option");
        option.value = provider.id;
        option.textContent = provider.label;
        return option;
      }));
      select.dataset.creationProviderOptions = encoded;
    }
    if (isPiCreation(form) && id === "" && !Array.from(select.options).some(option => option.value === "")) {
      const legacy = document.createElement("option");
      legacy.value = "";
      legacy.textContent = "Saved provider";
      select.prepend(legacy);
    }
    select.dataset.providerIntent = id;
    restoreDraftSelect(select, id, "Saved provider is unavailable");
    for (const option of select.options) {
      option.disabled = !creationProviderAllowed(form, option.value) && option.value !== id;
    }
    select.disabled = form.dataset.requestLocked === "true";
  };
  const updateAutomaticGoalsCreation = form => {
    const field = form.elements.automaticGoals, row = form.querySelector("[data-automatic-goals]");
    const fullTeam = Boolean(fixedTeamOption(form));
    const backend = form.elements.backend;
    const settings = selectedCreationOption(form)?.dataset;
    const supported = fullTeam ? settings?.fullAutomaticGoalsSupported === "true" :
      !backend || settings?.automaticGoalsSupported === "true";
    const conflict = fullTeam && !supported && creationDraft?.automaticGoals === true;
    if (!field || !row) return conflict;
    const notice = row.querySelector("[data-automatic-goals-conflict]");
    const help = row.querySelector("[data-automatic-goals-help]");
    if (notice) notice.hidden = !conflict;
    if (help) help.hidden = conflict;
    row.hidden = !supported && !conflict;
    field.disabled = row.hidden || form.dataset.requestLocked === "true";
    return conflict;
  };
  const creationSelectionEpochs = new WeakMap();
  const creationSelectionEpoch = form => creationSelectionEpochs.get(form) || 0;
  const invalidateCreationSelection = form => creationSelectionEpochs.set(form, creationSelectionEpoch(form) + 1);
  const piCreationModels = form => {
    try { const values = JSON.parse(form.elements.piProviderDigest?.dataset.piModels || "[]"); return Array.isArray(values) ? values : []; }
    catch (_) { return []; }
  };
  const populatePiCreationSettings = (form, model, thinking) => {
    const options = piCreationModels(form), modelSelect = form.elements.model, effortSelect = form.elements.effort;
    modelSelect.replaceChildren(...options.map(value => { const option = document.createElement("option"); option.value = value.model; option.textContent = value.label; return option; }));
    restoreDraftSelect(modelSelect, model, "Saved model");
    const selected = options.find(value => value.model === modelSelect.value);
    effortSelect.replaceChildren(...(selected?.thinking || []).map(value => { const option = document.createElement("option"); option.value = value; option.textContent = value; return option; }));
    restoreDraftSelect(effortSelect, thinking, "Saved reasoning effort");
    modelSelect.disabled = effortSelect.disabled = form.dataset.requestLocked === "true";
  };
  const populateProjectedCreationSettings = (form, settings) => {
    const choices = creationPresetModelOptions(form);
    if (!choices?.length) return false;
    const {model, effort} = form.elements;
    delete model.dataset.catalogUnavailable;
    if (selectModelCatalogs.get(model) !== choices) {
      selectModelCatalogs.set(model, choices);
      model.replaceChildren(...choices.map(choice => {
        const option = document.createElement("option");
        option.value = choice.model;
        option.textContent = choice.displayName || choice.model;
        return option;
      }));
    }
    restoreDraftSelect(model, settings.model, "Saved model is unavailable");
    populateEfforts(model, effort, settings.effort);
    restoreDraftSelect(effort, settings.effort, "Saved reasoning effort is unavailable");
    model.disabled = effort.disabled = form.dataset.requestLocked === "true";
    return true;
  };
  const renderCreationBackend = form => {
    const pi = isPiCreation(form), textOnly = textOnlyCreation(form);
    const options = creationProviderOptions(form);
    const provider = creationProviderValue(form);
    if (options) renderCreationProviders(form, provider);
    renderCreationStartingPreset(form);
    const providerField = form.querySelector("[data-creation-provider-label]");
    if (providerField) providerField.hidden = pi && !options;
    const providerHelp = form.querySelector("[data-creation-provider-help]");
    if (providerHelp) providerHelp.hidden = !options && (pi || textOnly);
    updateCreationProviderHelp(form);
    const preview = form.querySelector(".cli-preview");
    if (preview) preview.hidden = !supportsCreationPreview(form);
    const guidance = document.querySelector("[data-codex-creation-guidance]");
    if (guidance) guidance.hidden = textOnly;
    const controls = document.getElementById("creation-upload-controls");
    if (controls) controls.hidden = creationUploadsHeld(form);
    if (creationUploadsHeld(form)) form.elements.goal.required = true;
    const piHelp = form.querySelector("[data-pi-creation-help]");
    if (piHelp) piHelp.hidden = !pi;
    const piProvider = form.querySelector("[data-pi-provider]");
    if (piProvider) piProvider.hidden = !pi || Boolean(options);
    const team = form.elements.team;
    if (team) {
      const visible = creationTeamVisible(form);
      for (const option of team.options) {
        option.hidden = textOnly && option.value !== "solo" && !option.hasAttribute("data-snajpagent-team") && option !== team.selectedOptions[0];
        option.disabled = textOnly && option.value !== "solo" && !option.hasAttribute("data-snajpagent-team");
      }
      team.closest("label").hidden = !visible;
      team.disabled = !visible || form.dataset.requestLocked === "true";
      form.elements.catalogDigest.disabled = team.disabled;
      form.querySelector("[data-team-description]").hidden = !visible;
      if (visible) updateTeamDescription(team);
      updateManagedCatalogRecoveryUI(form, managedDraftRecoveries.get(form));
    }
    if (pi && !options) form.elements.provider.disabled = true;
    const modelLabel = form.querySelector("[data-creation-model-label]"), effortLabel = form.querySelector("[data-creation-effort-label]");
    const leadSettings = team && (!textOnly || Boolean(fixedTeamOption(form)));
    if (modelLabel) modelLabel.textContent = !pi && leadSettings ? "Lead model" : "Model";
    if (effortLabel) effortLabel.textContent = pi ? "Thinking" : leadSettings ? "Lead reasoning effort" : "Reasoning effort";
    if (textOnly) {
      const {model, effort} = form.elements;
      if (model && effort) {
        model.disabled = effort.disabled = form.dataset.requestLocked === "true" || fixedCreationLead(form) || !selectModelCatalogs.has(model);
      }
    }
    updateAutomaticGoalsCreation(form);
  };
  let creationDraft = null;
  let planSessionDraft = null;
  let persistCreationDraft = null;
  let persistPlanSessionDraft = null;
  let updateCreationCLI = () => {};
  const managedDraftRecoveries = new WeakMap();
  const managedFormSubmissionState = new WeakMap();
  const managedFormSubmitButtons = (form) => Array.from(form.querySelectorAll("button")).filter((button) => (
    (button.type || "submit") === "submit"
  ));
  const managedFormRecoveryPending = (form) => Boolean(
    creationTeamVisible(form) && managedDraftRecoveries.get(form)?.requiresAcknowledgement,
  );
  const piCreationPairAvailable = form => creationProviderProfile(form)?.models?.length ?
    fixedPairAvailable(form) : piCreationModels(form).some(model => model.model === form.elements.model.value &&
      model.thinking.includes(form.elements.effort.value));
  const updateManagedFormSubmitEligibility = (form, changes = {}) => {
    if (!form) return false;
    const state = managedFormSubmissionState.get(form) || {uploadReady: true, inFlight: false};
    Object.assign(state, changes);
    managedFormSubmissionState.set(form, state);
    const textOnly = textOnlyCreation(form);
    const fixedTeam = fixedTeamOption(form);
    const {model, effort, team} = form.elements;
    const provider = creationProviderValue(form);
    const pi = isPiCreation(form);
    const invalidProvider = !creationProviderAllowed(form, provider) ||
      ((!pi || creationProviderOptions(form)) &&
        form.elements.provider?.selectedOptions?.[0]?.dataset.savedDraftValue === "true");
    const teamAvailable = team?.selectedOptions?.[0]?.dataset.savedDraftValue !== "true";
    const piSettingsAvailable = pi && Boolean(team?.value) && teamAvailable && piCreationPairAvailable(form);
    const stalePiSettings = pi && Boolean(creationDraft) && creationDraft.piProviderDigest !== piCreationDigest(form);
    const invalidDaybreak = renderCreationStartingPreset(form);
    const teamReviewPending = managedFormRecoveryPending(form);
    const inFlight = state.inFlight || form.dataset.requestLocked === "true";
    if (fixedTeam && provider === "openai" && !creationDaybreakEnabled(form)) updateTeamDescription(team);
    const piReview = form.querySelector("[data-pi-provider-settings-changed]");
    if (piReview) {
      piReview.hidden = !stalePiSettings || inFlight;
      piReview.querySelector("button").disabled = piReview.hidden || !piSettingsAvailable ||
        invalidProvider || invalidDaybreak || teamReviewPending;
    }
    const eligible = creationSubmitEligible({
      uploadReady: state.uploadReady,
      // The installed catalog is authoritative for teams. Exact lead model
      // overrides remain usable when live model discovery is unavailable.
      selectionReady: textOnly ?
        ((creationProviderOptions(form) ? creationProviderAllowed(form, provider) :
          fixedCreationProvider(form) === provider && Boolean(fixedCreationProvider(form))) &&
          fixedPairAvailable(form) && (fixedTeam ?
            (!fixedCreationLead(form) || model.value === fixedTeam.dataset.leadModel && effort.value === fixedTeam.dataset.leadEffort) :
            !model.disabled && !effort.disabled && (!team || !team.value || team.value === "solo") && (!creationDraft?.team || Boolean(team)))) :
        (teamAvailable && (!pi || piSettingsAvailable && creationDraft && !stalePiSettings)),
      recoveryPending: invalidProvider || invalidDaybreak || updateAutomaticGoalsCreation(form) || teamReviewPending,
      inFlight: inFlight || state.storageReady === false,
    });
    managedFormSubmitButtons(form).forEach((button) => { button.disabled = !eligible; });
    return eligible;
  };
  let initializeNewSession = () => {};
  const creationProviderValue = form => form?.elements.provider?.dataset?.providerIntent ?? form?.elements.provider?.value ?? "";
  const updateCreationProviderHelp = form => {
    const help = form.querySelector("[data-creation-provider-help]");
    if (!help) return;
    const provider = creationProviderValue(form);
    if (!creationProviderAllowed(form, provider) ||
        form.elements.provider?.selectedOptions?.[0]?.dataset.savedDraftValue === "true") {
      help.textContent = "This provider is unavailable for the selected starting team.";
    } else if (textOnlyCreation(form) && provider === "openai" && fixedTeamOption(form)) {
      const gateway = creationProviderProfile(form, creationProviderOptions(form)?.defaultProvider);
      const label = gateway?.id === "codex-lb" ? "codex-lb" : gateway?.label || "the gateway";
      help.textContent = `Team members use your Codex subscription for shared work. Private IRC replies go through ${label}.`;
    } else if (creationProviderOptions(form)) {
      help.textContent = "";
    } else help.textContent = provider ?
      "This session keeps the selected provider when the workspace default changes." :
      "Uses the workspace default. This session follows future default changes.";
  };
  const creationProviderReads = new WeakMap();
  const refreshCreationProvider = form => {
    const select = form?.elements.provider;
    if (!select || isPiCreation(form) || textOnlyCreation(form)) return Promise.resolve();
    const epoch = creationSelectionEpoch(form);
    const pending = request("/api/codex-providers");
    creationProviderReads.set(select, pending);
    return pending.then(catalog => {
      if (creationProviderReads.get(select) !== pending || isPiCreation(form) || textOnlyCreation(form) || creationSelectionEpoch(form) !== epoch) return;
      const defaultID = catalog.default || catalog.active;
      if (!catalog.providers?.some(provider => provider.id === defaultID)) throw new Error("Provider default unavailable");
      const intent = creationProviderValue(form);
      const defaultChanged = select.dataset.providerDefault && select.dataset.providerDefault !== defaultID;
      select.dataset.providerDefault = defaultID;
      const inherited = document.createElement("option");
      inherited.value = "";
      inherited.defaultSelected = true;
      inherited.textContent = `Workspace default (${catalog.providers.find(provider => provider.id === defaultID).label})`;
      select.replaceChildren(inherited, ...catalog.providers.map(provider => {
        const option = document.createElement("option");
        option.value = provider.id;
        option.textContent = provider.label;
        return option;
      }));
      delete select.dataset.creationProviderOptions;
      restoreDraftSelect(select, intent, "Saved provider is unavailable");
      select.disabled = form.dataset.requestLocked === "true";
      if (defaultChanged && !intent && installedCreationDaybreakPreset(form) && form.dataset.requestLocked !== "true") {
        invalidateCreationSelection(form);
        selectModelCatalogs.delete(form.elements.model);
      }
      updateCreationProviderHelp(form);
      if (form.id === "new-session-form") {
        renderCreationBackend(form);
        updateManagedFormSubmitEligibility(form);
        updateCreationCLI();
      }
      if (defaultChanged && !intent && form.dataset.requestLocked !== "true") {
        modelCatalogs.clear(); void loadModels(form);
      }
    }).catch(() => {
      if (creationProviderReads.get(select) !== pending || isPiCreation(form) || textOnlyCreation(form) || creationSelectionEpoch(form) !== epoch) return;
      const help = form.querySelector("[data-creation-provider-help]");
      if (help) help.textContent = "Provider list unavailable.";
    });
  };
  for (const form of document.querySelectorAll("#new-session-form, #plan-session-form, #fork-form")) {
    updateAutomaticGoalsCreation(form);
    for (const type of ["input", "change"]) form.elements.automaticGoals?.addEventListener(type, () => { form.elements.automaticGoals.dataset.automaticGoalsPresent = "true"; });
    const select = form.elements.provider;
    if (!select) continue;
    select.dataset.providerIntent = "";
    form.addEventListener("reset", () => {
      if (isPiCreation(form) || textOnlyCreation(form) || form.dataset.requestLocked === "true") return;
      invalidateCreationSelection(form);
      const provider = form.dataset.newCodexProviderDefault || "";
      select.dataset.providerIntent = provider;
      queueMicrotask(() => { if (isPiCreation(form)) return; select.value = provider; updateCreationProviderHelp(form); void loadModels(form); });
    });
    void refreshCreationProvider(form);
  }
  if (body.hasAttribute("data-index")) {
    const form = document.getElementById("new-session-form");
    initializeNewSession = () => {
      if (!form) return;
      let creationUploads = null, savedRequest = null, recovering = false, uploadEpoch = 0;
      let codexPair = null, piPair = null, ordinaryTeam = null, snajpagentDraft = null, uploadCount = 0, uploadInitializing = false, switchError = "";
      const savedProviderChoice = (backend, provider) => {
        const saved = savedRequest?.draft.providerChoices?.[backend];
        const id = provider ?? saved?.provider;
        if (saved && typeof id === "string" && Object.hasOwn(saved.pairs, id)) return {provider: id, ...saved.pairs[id]};
        return null;
      };
      const uploadBlock = () => {
        if (uploadInitializing || savedRequest.draft.migratedUploads ||
            (creationUploads ? !creationUploads.ready() : Boolean(savedRequest.draft.scope))) {
          return "Wait for uploads to finish before switching backends.";
        }
        return uploadCount ? "Remove attachments before switching to this backend." : "";
      };
      const fixedProviderAvailable = () => creationProviderOptions(form) ||
        sessionPreparation.draftBackend(savedRequest?.draft) !== "snajpagent" ||
        Boolean(fixedCreationProvider(form) && fixedCreationProvider(form) === savedRequest.draft.provider);
      const progress = document.getElementById("new-session-progress");
      const recovery = document.getElementById("new-session-recovery");
      const recoverButton = document.getElementById("new-session-recover");
      const separateRequest = document.getElementById("new-session-separate");
      const readFields = () => {
        const {model, effort} = form.elements;
        const retainedPair = textOnlyCreation(form) && !fixedTeamOption(form) && !selectModelCatalogs.has(model) ? savedRequest?.draft : null;
        return {
          daybreak: creationDaybreakEnabled(form) ? "true" : "",
          daybreakPreset: creationDaybreakPreset(form),
          leadEdited: Boolean((installedCreationDaybreakPreset(form) || creationDaybreakPreset(form)) && creationLeadEdited(form)),
          sensitive: form.elements.sensitive?.checked ? "true" : "", name: form.elements.name.value, goal: form.elements.goal.value, date: form.elements.creation_date.value,
          browserNotificationsEnabled: form.elements.browserNotificationsEnabled?.checked !== false,
          ...automaticGoalsCreationFields(form),
          provider: savedRequest ? creationProviderValue(form) : form.dataset.newCodexProviderDefault || "",
          ...managedDraftPolicyForStorage(form, {
            model: retainedPair?.model ?? model?.value ?? "", effort: retainedPair?.effort ?? effort?.value ?? "",
            team: form.elements.team?.value || "", catalogDigest: form.elements.catalogDigest?.value || "",
          }),
        };
      };
      const showFailure = (error) => {
        progress.hidden = false; progress.textContent = error.message;
        if (error.catalogRejected || error.piSettingsStale || error.daybreakRejected || error.providerRejected) {
          // The exact rejected attempt is saved as an editable draft. Reload
          // current policy before the existing explicit catalog confirmation.
          indexNavigationPending = true;
          window.location.reload();
          return;
        }
        if (savedRequest && savedRequest.draft.body !== null) {
          recovery.hidden = false;
          recovery.querySelector("[data-request-identity]").textContent = `Saved request: ${savedRequest.draft.requestId}`;
          if (separateRequest) {
            separateRequest.hidden = false;
            separateRequest.querySelector("[data-saved-request-text]").value = savedRequest.draft.goal;
          }
        } else if (error.requestId) {
          recovery.hidden = false;
          recovery.querySelector("[data-request-identity]").textContent = `Saved request: ${error.requestId}. Enable browser storage and reload this tab to recover.`;
          recoverButton.disabled = true;
        }
      };
      const lockRequest = () => {
        if (savedRequest) creationDraft = savedRequest.draft;
        const hasBody = Boolean(savedRequest && savedRequest.draft.body !== null);
        const unavailableDraft = !hasBody && !fixedProviderAvailable();
        const locked = hasBody || unavailableDraft;
        const migrationNotice = document.getElementById("creation-draft-notice");
        if (migrationNotice) migrationNotice.hidden = locked || !creationDraft?.migratedUploads;
        form.dataset.requestLocked = String(locked);
        form.querySelectorAll("input, textarea, select").forEach((field) => {
          if (locked && !field.hasAttribute("data-saved-request-text")) field.disabled = true;
        });
        creationUploads?.lock(locked || creationUploadsHeld(form));
        updateManagedFormSubmitEligibility(form, {inFlight: locked});
        recovery.hidden = !locked;
        recoverButton.hidden = unavailableDraft;
        for (const node of recovery.querySelectorAll("[data-confirmation-pending]")) node.hidden = unavailableDraft;
        recovery.querySelector("[data-saved-provider-unavailable]").hidden = !unavailableDraft;
        if (locked) recovery.querySelector("[data-request-identity]").textContent = `Saved request: ${savedRequest.draft.requestId}`;
        if (unavailableDraft) {
          separateRequest.hidden = false;
          separateRequest.querySelector("[data-saved-request-text]").value = savedRequest.draft.goal;
        }
      };
      const saveCreationDraft = (changes = {}) => {
        if (!savedRequest || savedRequest.draft.body !== null || !fixedProviderAvailable()) return;
        try {
          savedRequest.update({...readFields(), ...changes});
          creationDraft = savedRequest.draft;
          updateManagedFormSubmitEligibility(form, {storageReady: true});
        } catch (error) {
          updateManagedFormSubmitEligibility(form, {storageReady: false}); showFailure(error);
        }
      };
      form.querySelector("[data-confirm-pi-provider-settings]")?.addEventListener("click", event => {
        if (event.currentTarget.disabled || savedRequest?.draft.body !== null) return;
        saveCreationDraft({piProviderDigest: piCreationDigest(form)});
        if (creationDraft.piProviderDigest === piCreationDigest(form)) progress.hidden = true;
      });
      const changeStartingPreset = enabled => {
        if (form.dataset.requestLocked === "true") return;
        const {daybreak, model, effort} = form.elements;
        const preset = enabled && creationUsesSubscription(form) ? installedCreationDaybreakPreset(form) : "";
        const switched = Boolean(daybreak.dataset.preset || preset ||
          fixedTeamOption(form) && creationProviderProfile(form)?.standardFullTeamModels?.length);
        const standard = creationPresetLead(form);
        const legacyEdited = enabled && creationDraft && !creationDraft.daybreakPreset && model.value && effort.value &&
          (model.value !== standard.model || effort.value !== standard.effort);
        const preserve = creationLeadEdited(form) || legacyEdited;
        applyCreationPresetDraft(form, {daybreak: enabled ? "true" : "", daybreakPreset: preset, leadEdited: preserve});
        if (switched) {
          const pair = preserve ? {model: model.value, effort: effort.value} : creationPresetLead(form);
          if (!populateProjectedCreationSettings(form, pair) && !preserve) {
            selectCreationSetting(model, pair.model);
            populateEfforts(model, effort, pair.effort);
            selectCreationSetting(effort, pair.effort);
          }
        }
        renderCreationBackend(form);
        saveCreationDraft();
        updateCreationCLI();
      };
      form.querySelector("[data-clear-creation-daybreak]")?.addEventListener("click", () => changeStartingPreset(false));
      form.querySelector("[data-use-creation-daybreak]")?.addEventListener("click", () => changeStartingPreset(true));
      persistCreationDraft = saveCreationDraft;
      updateCreationCLI = () => {
        const output = form.querySelector("[data-cli-command]");
        if (!output) return;
        const copy = output.parentElement.querySelector("[data-copy]");
        if (!supportsCreationPreview(form) || renderCreationStartingPreset(form)) {
          output.value = "";
          copy.disabled = true;
          return;
        }
        const blue = creationDaybreakPreset(form) === daybreakBluePreset;
        const {codexDaybreakCli, codexDaybreakCliWorkspace} = form.dataset;
        if (blue && (!codexDaybreakCli || !codexDaybreakCliWorkspace || !form.elements.team?.value)) {
          output.value = "";
          copy.disabled = true;
          return;
        }
        const team = form.elements.team?.selectedOptions?.[0];
        const defaultPair = !form.elements.model.value && !form.elements.effort.value;
        const command = creationCLICommand({
          viewerCLI: blue ? codexDaybreakCli : "",
          workspace: blue ? codexDaybreakCliWorkspace : "",
          daybreak: creationDaybreakEnabled(form),
          sensitive: Boolean(form.elements.sensitive?.checked), name: form.elements.name.value.trim(), team: form.elements.team?.value || "",
          provider:creationProviderValue(form),
          model: defaultPair ? team?.dataset.leadModel : form.elements.model.value,
          effort: defaultPair ? team?.dataset.leadEffort : form.elements.effort.value,
        });
        output.value = command || (form.elements.name.value.trim() ?
          "Choose a model and reasoning effort for the CLI command." :
          "Enter a custom short name in Options to copy a CLI command.");
        copy.disabled = !command || managedFormRecoveryPending(form);
      };
      const followAccepted = () => {
        const destination = savedRequest.clearAccepted();
        indexNavigationPending = true;
        if (indexRefreshTimer !== null) clearTimeout(indexRefreshTimer);
        window.location.assign(destination);
      };
      const recoverRequest = async () => {
        if (!savedRequest || savedRequest.draft.body === null || recovering) return;
        recovering = true; recoverButton.disabled = true;
        progress.hidden = false; progress.textContent = "Checking the saved session request…";
        try { await savedRequest.submit(); followAccepted(); }
        catch (error) { showFailure(error); }
        finally { recovering = false; recoverButton.disabled = false; lockRequest(); }
      };
      recoverButton.addEventListener("click", recoverRequest);
      let storage;
      try {
        storage = globalThis.sessionStorage;
        savedRequest = sessionPreparation.createRequestDraft({storage, fields: readFields(), fetch: fetch.bind(globalThis),
          legacyStorage: () => globalThis.localStorage});
        creationDraft = savedRequest.draft;
        const restoredBackend = sessionPreparation.draftBackend(creationDraft) || "codex";
        if (restoredBackend === "snajpagent") invalidateCreationSelection(form);
        restoreDraftSelect(form.elements.backend, restoredBackend, restoredBackend === "snajpagent" ? "snajpagent" : "Pi");
        if (restoredBackend === "snajpagent" && selectedCreationOption(form)?.dataset.savedDraftValue === "true") {
          selectedCreationOption(form).setAttribute("data-text-only", "");
          selectedCreationOption(form).dataset.cliPreview = "false";
        }
        renderCreationBackend(form);
        if (form.elements.browserNotificationsEnabled) form.elements.browserNotificationsEnabled.checked = creationDraft.browserNotificationsEnabled;
        restoreAutomaticGoalsCreation(form, creationDraft);
        for (const [key, name] of [["name", "name"], ["goal", "goal"], ["date", "creation_date"]]) {
          form.elements[name].value = creationDraft[key];
        }
        restoreManagedCreationDraft(form, creationDraft);
        updateManagedFormSubmitEligibility(form, {storageReady: true, uploadReady: false});
        lockRequest();
        if (!form.elements.team && restoredBackend === "snajpagent" && creationDraft.team && creationDraft.body === null) {
          showFailure(new Error("The saved starting team is unavailable."));
        }
        if (creationDraft.daybreakError) showFailure(new Error(creationDraft.daybreakError));
      } catch (error) {
        updateManagedFormSubmitEligibility(form, {storageReady: false});
        showFailure(error); return;
      }
      form.addEventListener("input", (event) => {
        if ([form.elements.backend, form.elements.daybreak, form.elements.provider, form.elements.team, form.elements.model, form.elements.effort].includes(event.target)) return;
        saveCreationDraft();
        updateCreationCLI();
      });
      // Run after backend and settings changes have set their paired values.
      form.addEventListener("change", () => { saveCreationDraft(); updateCreationCLI(); });
      form.elements.daybreak?.addEventListener("change", () => changeStartingPreset(creationDaybreakEnabled(form)));
      form.elements.provider?.addEventListener("change", () => {
        if (form.dataset.requestLocked === "true") return;
        const backend = form.elements.backend.value;
        const {provider, model, effort} = form.elements;
        const previous = creationProviderValue(form);
        const selected = provider.value;
        if (selected === previous) return;
        invalidateCreationSelection(form);
        provider.dataset.providerIntent = selected;
        const profile = creationProviderProfile(form);
        const team = form.elements.team?.selectedOptions?.[0];
        const retained = savedProviderChoice(backend, selected);
        applyCreationPresetDraft(form, retained || {});
        const fixed = fixedTeamOption(form);
        const projection = creationDaybreakPreset(form);
        const lead = creationPresetLead(form, team);
        const settings = {
          model: projection && !retained?.leadEdited ? lead.model : fixedCreationLead(form) ? fixed?.dataset.leadModel : (retained ? retained.model :
            (fixed ? lead.model : isPiCreation(form) && team?.value !== "solo" ? team?.dataset.piLeadModel : profile?.defaultModel) ||
            team?.dataset.leadModel || ""),
          effort: projection && !retained?.leadEdited ? lead.effort : fixedCreationLead(form) ? fixed?.dataset.leadEffort : (retained ? retained.effort :
            (fixed ? lead.effort : isPiCreation(form) && team?.value !== "solo" ? team?.dataset.piLeadEffort : profile?.defaultEffort) ||
            team?.dataset.leadEffort || ""),
        };
        if (!populateProjectedCreationSettings(form, settings)) {
          selectModelCatalogs.delete(model);
          model.replaceChildren();
          effort.replaceChildren();
          restoreDraftSelect(model, settings.model, "Saved model");
          restoreDraftSelect(effort, settings.effort, "Saved reasoning effort");
          void loadModels(form);
        }
        renderCreationBackend(form);
        saveCreationDraft({
          ...settings,
          ...(isPiCreation(form) && creationProviderOptions(form) ?
            {piProviderDigest: retained?.piProviderDigest || piCreationDigest(form)} : {}),
        });
      });
      updateCreationCLI();
      const initCreationUploads = async () => {
        // Both backends retain the same upload scope, draft and picker.
        if (creationUploads) return;
        const epoch = ++uploadEpoch;
        if (savedRequest.draft.body !== null) {
          // Recovery must not depend on upload or model catalogs being readable.
          form.elements.uploadScope.value = savedRequest.draft.scope?.id || "";
          document.getElementById("creation-uploads").textContent = savedRequest.draft.attachmentIds.length ?
            `Files selected for this request: ${savedRequest.draft.attachmentIds.length}.` : "";
          void recoverRequest();
          return;
        }
        if (!fixedProviderAvailable()) return;
        if (creationUploadsHeld(form) && !savedRequest.draft.scope) {
          updateManagedFormSubmitEligibility(form, {uploadReady: !uploadBlock()});
          return;
        }
        uploadInitializing = true;
        try {
          let scope = savedRequest.draft.scope;
          if (scope) {
            try { await request(scope.url); }
            catch (error) { if (error.status === 404 && !creationUploadsHeld(form)) scope = null; else throw error; }
          }
          if (epoch !== uploadEpoch) return;
          if (!scope) {
            scope = await request("/api/upload-drafts", {method: "POST", body: "{}"});
            if (epoch !== uploadEpoch) return;
            savedRequest.bindScope(scope);
          }
          if (epoch !== uploadEpoch) return;
          creationUploads = conversationAssets.mountUploads(document.getElementById("creation-uploads"), {
            basePath: scope.url, dropTarget: form, pasteTarget: form.elements.goal, storage,
            controlsRoot: document.getElementById("creation-upload-controls"),
            storageKey: `workspace-portal.upload-draft.${scope.id}`,
            onChange: ({ready, count}) => {
              uploadCount = count;
              form.elements.goal.required = creationUploadsHeld(form) || !count;
              updateManagedFormSubmitEligibility(form, {uploadReady: creationUploadsHeld(form) ? !uploadBlock() : ready});
            },
          });
          form.elements.uploadScope.value = creationUploadsHeld(form) ? "" : scope.id;
          if (creationUploadsHeld(form)) creationUploads.lock(true);
          const mounted = creationUploads;
          await mounted.initialized;
          if (epoch !== uploadEpoch) return;
          updateManagedFormSubmitEligibility(form, {uploadReady: creationUploadsHeld(form) ? !uploadBlock() : mounted.ready()});
        } catch (error) {
          if (epoch !== uploadEpoch) return;
          // Text-only creation remains possible when no files were selected.
          // An existing scope can contain saved files and must stay recoverable.
          updateManagedFormSubmitEligibility(form, {uploadReady: !savedRequest.draft.scope});
          showFailure(error);
        } finally {
          if (epoch === uploadEpoch) {
            uploadInitializing = false;
            if (creationUploadsHeld(form)) updateManagedFormSubmitEligibility(form, {uploadReady: !uploadBlock()});
          }
        }
      };
      form.elements.backend?.addEventListener("change", () => {
        const requested = form.elements.backend.value;
        const original = sessionPreparation.draftBackend(savedRequest.draft) || "codex";
        if (requested === original) return;
        if (form.dataset.requestLocked === "true") { form.elements.backend.value = original; return; }
        try {
          const provider = creationProviderOptions(form)?.defaultProvider || fixedCreationProvider(form);
          if (requested === "snajpagent") {
            if (!provider) throw new Error("The selected provider is unavailable.");
            const blocked = uploadBlock();
            if (blocked && (!managedCreationAttachments(form) || uploadInitializing)) throw new Error(blocked);
          }
          invalidateCreationSelection(form);
          if (original === "codex") {
            codexPair = {model: form.elements.model.value, effort: form.elements.effort.value, provider: creationProviderValue(form),
              daybreak: creationDaybreakEnabled(form) ? "true" : "", daybreakPreset: creationDaybreakPreset(form),
              leadEdited: creationLeadEdited(form), ...automaticGoalsCreationFields(form)};
          }
          if (original === "pi") piPair = savedRequest.draft;
          const team = form.elements.team;
          if (requested === "snajpagent") {
            const selected = snajpagentDraft ? null : defaultCreationTeam(form);
            const policy = snajpagentDraft || {team: selected?.value || "", catalogDigest: selected ? managedCatalogDigest(form) : "",
              model: selected?.dataset.leadModel || "", effort: selected?.dataset.leadEffort || "",
              ...savedProviderChoice("snajpagent")};
            const retainedFullGoals = snajpagentDraft?.team ? snajpagentDraft.automaticGoals : undefined;
            const automaticGoals = retainedFullGoals ?? (selectedCreationOption(form)?.dataset.automaticGoalsSupported === "true" ||
              (original === "codex" && codexPair?.automaticGoals === false) ? false : undefined);
            ordinaryTeam = {team: savedRequest.draft.team, catalogDigest: savedRequest.draft.catalogDigest,
              catalogRejected: savedRequest.draft.catalogRejected};
            savedRequest.selectBackend(requested, {provider, ...policy,
              ...(typeof automaticGoals === "boolean" ? {automaticGoals} : {})}, uploadCount, managedCreationAttachments(form));
            if (creationUploadsHeld(form)) ++uploadEpoch;
            renderCreationProviders(form, savedRequest.draft.provider);
            form.elements.model.replaceChildren();
            form.elements.effort.replaceChildren();
            selectModelCatalogs.delete(form.elements.model);
            managedDraftRecoveries.delete(form);
            restoreManagedCreationDraft(form, savedRequest.draft);
            form.elements.uploadScope.value = creationUploadsHeld(form) ? "" : savedRequest.draft.scope?.id || "";
            creationUploads?.lock(creationUploadsHeld(form));
            if (managedCreationAttachments(form) && !creationUploads) void initCreationUploads();
            void loadModels(form);
          } else if (requested === "pi") {
            if (original === "snajpagent") {
              snajpagentDraft = savedRequest.draft;
              managedDraftRecoveries.delete(form);
              restoreDraftSelect(team, ordinaryTeam?.team || defaultCreationTeam(form)?.value || "", "Saved team");
            }
            const input = form.elements.piProviderDigest;
            if (!input) throw new Error("Pi is unavailable for this workspace.");
            const profile = creationProviderProfile(form, provider);
            const piChoice = piPair || savedProviderChoice("pi") || {provider: profile?.id || "", daybreak: "",
              piProviderDigest: profile?.piProviderDigest || input.value,
              model: team?.value === "solo" && profile?.defaultModel || team?.selectedOptions[0]?.dataset.piLeadModel || input.dataset.piModel,
              effort: team?.value === "solo" && profile?.defaultEffort || team?.selectedOptions[0]?.dataset.piLeadEffort || input.dataset.piThinking};
            savedRequest.selectBackend("pi", {...piChoice,
              ...(original === "snajpagent" ? ordinaryTeam || {team: team?.value || "", catalogDigest: managedCatalogDigest(form)} : {})}, 0);
            form.elements.uploadScope.value = savedRequest.draft.scope?.id || "";
            restoreManagedCreationDraft(form, savedRequest.draft);
          } else {
            if (original === "snajpagent") {
              snajpagentDraft = savedRequest.draft;
              managedDraftRecoveries.delete(form);
              restoreDraftSelect(team, ordinaryTeam?.team || defaultCreationTeam(form)?.value || "", "Saved team");
            }
            const selected = team?.selectedOptions[0];
            const pair = codexPair || savedProviderChoice("codex") || {model: selected?.dataset.leadModel || "", effort: selected?.dataset.leadEffort || "",
              provider: form.dataset.newCodexProviderDefault || "", daybreak: ""};
            savedRequest.selectBackend("codex", {...pair,
              ...(original === "snajpagent" ? ordinaryTeam || {team: team?.value || "", catalogDigest: managedCatalogDigest(form)} : {})});
            const select = form.elements.provider;
            if (original !== "codex") {
              selectModelCatalogs.delete(form.elements.model);
              creationUploads?.lock(false);
              form.elements.uploadScope.value = savedRequest.draft.scope?.id || "";
              const placeholder = document.createElement("option");
              placeholder.value = pair.provider;
              placeholder.textContent = pair.provider || "Loading providers…";
              select.replaceChildren(placeholder);
              select.disabled = true;
            }
            restoreDraftSelect(select, pair.provider, "Saved provider is unavailable");
            select.dataset.providerIntent = pair.provider;
            applyCreationPresetDraft(form, pair);
            restoreDraftSelect(form.elements.model, pair.model, "Saved model");
            populateEfforts(form.elements.model, form.elements.effort, pair.effort);
            void refreshCreationProvider(form); void loadModels(form); void initCreationUploads();
          }
          creationDraft = savedRequest.draft;
          restoreAutomaticGoalsCreation(form, creationDraft);
          renderCreationBackend(form);
          if (original === "snajpagent") restoreManagedCatalogRecovery(form, creationDraft);
          saveCreationDraft();
          updateManagedFormSubmitEligibility(form, {uploadReady: creationUploadsHeld(form) ? !uploadBlock() : true});
          if (switchError && progress.textContent === switchError) progress.hidden = true;
          switchError = "";
        } catch (error) {
          form.elements.backend.value = original;
          switchError = error.message;
          showFailure(error);
        }
      });
      const nameInput = form.elements.name;
      const revealCustomName = () => {
        nameInput.closest("details").open = true;
        nameInput.focus();
      };
      nameInput.addEventListener("invalid", () => {
        if (textOnlyCreation(form)) revealCustomName();
      });
      form.addEventListener("reset", event => {
        if (sessionPreparation.draftBackend(savedRequest.draft) || savedRequest.draft.body !== null) {event.preventDefault(); return;}
        queueMicrotask(() => {
          if (installedCreationDaybreakPreset(form) || creationDaybreakPreset(form)) {
            applyCreationPresetDraft(form, {});
            applyTeamLeadSettings(form.elements.team, true);
          }
          if (!Object.hasOwn(savedRequest.draft, "automaticGoals")) restoreAutomaticGoalsCreation(form, savedRequest.draft);
          saveCreationDraft();
        });
      });
      void initCreationUploads();
      form.addEventListener("submit", async (event) => {
        event.preventDefault();
        if (form.dataset.requestLocked === "true" || managedFormRecoveryPending(form) || recovering) return;
        saveCreationDraft();
        const upload = creationUploadsHeld(form) ? {uploadReady: !uploadBlock()} :
          creationUploads ? {uploadReady: creationUploads.ready()} : {};
        if (!updateManagedFormSubmitEligibility(form, upload)) return;
        const managed = textOnlyCreation(form), draft = savedRequest.draft;
        const attachments = creationUploadsHeld(form) ? [] : creationUploads?.ids() || [];
        const naming = managed && !draft.name;
        if (naming && attachments.length && !draft.goal.trim()) {
          revealCustomName();
          showFailure(new Error("Enter a custom short name in Options when starting with files only."));
          return;
        }
        recovering = true; recoverButton.disabled = true;
        updateManagedFormSubmitEligibility(form, {inFlight: true});
        const creationProgress = timedProgress(progress, "Preparing session");
        const namingFields = naming ? [...form.querySelectorAll("input:enabled, textarea:enabled, select:enabled")] : [];
        if (naming) {
          form.dataset.requestLocked = "true";
          namingFields.forEach(field => { field.disabled = true; });
          creationUploads?.lock(true);
        }
        try {
          const pending = savedRequest.submit(attachments, managed ? Boolean(draft.team) : Boolean(form.elements.team), managedCreationAttachments(form));
          if (!naming) lockRequest();
          await pending;
          creationProgress.stop(); followAccepted();
        } catch (error) {
          creationProgress.fail(error.message); showFailure(error);
        } finally {
          if (naming && savedRequest.draft.body !== null) nameInput.value = savedRequest.draft.name;
          namingFields.forEach(field => { field.disabled = false; });
          recovering = false; recoverButton.disabled = false; lockRequest();
        }
      });
      // Awaited imports and draft restoration must finish before backend
      // changes become actionable through these listeners.
      if (form.elements.backend) form.elements.backend.disabled = form.dataset.requestLocked === "true";
    };
    document.addEventListener("visibilitychange", () => document.hidden ? pauseIndexReads() : resumeIndexReads());
    addEventListener("pagehide", pauseIndexReads);
    addEventListener("pageshow", resumeIndexReads);
    addEventListener("focus", resumeIndexReads);
    if (document.hidden) pauseIndexReads();
    else {
      if (archiveDetails?.open) void refreshArchiveLinks();
      void refreshIndexStatus();
    }
  }
  let models = [];
  const modelCatalogs = new Map(), selectModelCatalogs = new WeakMap(), selectModelReads = new WeakMap();
  document.addEventListener("workspace-provider-changed", () => {
    for (const form of document.querySelectorAll("#new-session-form, #plan-session-form, #fork-form")) void refreshCreationProvider(form);
    models = []; modelCatalogs.clear(); void loadModels();
  });
  document.querySelectorAll("[data-creation-provider]").forEach(select => select.addEventListener("change", () => {
    const form = select.closest("form");
    if (form.id === "new-session-form" || isPiCreation(form) || textOnlyCreation(form) || form.dataset.requestLocked === "true") return;
    invalidateCreationSelection(form);
    select.dataset.providerIntent = select.value;
    updateCreationProviderHelp(form);
    modelCatalogs.clear(); void loadModels(form);
  }));
  let collaborationModes = [], modeCatalogState = "loading";
  let currentModel = "";
  let currentEffort = "";
  let currentMode = "";

  // The page's client stays scoped to this conversation and selected member.
  const threadStatusBadge = createThreadStatusBadge(document.getElementById("codex-status"), currentThreadId,
    () => updateCodexWork(true));
  let threadActive = false;
  let threadIdle = false;
  let liveSettingsSaving = false;
  let settingsWriteGeneration = 0;
  let liveSettingsController = null, teamSettingsController = null;
  let teamSettingsTarget = null, teamSettingsGeneration = 0, teamSettingsReadGeneration = 0;
  let teamLeadSettingsRead = null;
  const teamSelects = Array.from(document.querySelectorAll("[data-team-select]"));

  const updateTeamDescription = (teamSelect) => {
    const description = teamSelect.closest("form")?.querySelector("[data-team-description]");
    const selected = teamSelect.selectedOptions[0];
    if (!description || !selected) return;
    const roles = selected.dataset.roles ? ` Roles: ${selected.dataset.roles}.` : "";
    const pi = isPiCreation(teamSelect.closest("form"));
    const model = pi ? selected.dataset.piLeadModel : selected.dataset.leadModel;
    const effort = pi ? selected.dataset.piLeadEffort : selected.dataset.leadEffort;
    const form = teamSelect.closest("form");
    const lead = !installedCreationDaybreakPreset(form) && model && effort ? ` Lead: ${model} / ${effort}.` : "";
    const fullTeam = fixedTeamOption(form);
    const gatewayTeam = fullTeam && creationProviderValue(form) !== "openai";
    const directStandardTeam = fullTeam && !gatewayTeam && !creationDaybreakEnabled(form) &&
      !fixedCreationLead(form) && form.dataset.requestLocked !== "true";
    const unavailable = textOnlyCreation(form) && selected.disabled ? " The saved starting team is unavailable." :
      gatewayTeam && form.elements.model.dataset.catalogUnavailable === "true" ? " The gateway model list is unavailable." :
      gatewayTeam && selectModelCatalogs.has(form.elements.model) && !fixedPairAvailable(form) ?
        " The gateway does not support this team's lead settings." :
      directStandardTeam && !fixedPairAvailable(form) ?
        " This team can’t use the selected lead model and reasoning effort. Open Options to choose a supported combination." : "";
    const irc = fullTeam ?
      " The lead hosts an IRC room. All team members join automatically. Follow their conversation in the Team tab." : "";
    description.textContent = `${selected.dataset.description || ""}${roles}${lead}${irc}${unavailable}`.trim();
  };

  const applyTeamLeadSettings = (teamSelect, selectedByUser = false) => {
    const form = teamSelect?.closest("form");
    if (!form) return;
    const selected = teamSelect.selectedOptions[0];
    if (form.id === "new-session-form" && form.dataset.requestLocked !== "true") {
      const {model, effort} = form.elements;
      const profile = creationProviderProfile(form);
      const standardDirect = textOnlyCreation(form) && !creationDaybreakEnabled(form) &&
        profile?.daybreak && profile.standardLeadOverride === true;
      if (standardDirect || (installedCreationDaybreakPreset(form) || creationDaybreakPreset(form)) &&
          (creationDaybreakPreset(form) || creationLeadEdited(form) && !fixedCreationLead(form))) {
        const pair = creationLeadEdited(form) ? {model: model.value, effort: effort.value} : creationPresetLead(form, selected);
        if (!populateProjectedCreationSettings(form, pair)) {
          selectCreationSetting(model, pair.model);
          populateEfforts(model, effort, pair.effort);
          selectCreationSetting(effort, pair.effort);
        }
        renderCreationBackend(form);
        return;
      }
    }
    if (textOnlyCreation(form)) {
      if (form.dataset.requestLocked === "true") return;
      if (fixedTeamOption(form)) {
        const {model, effort} = form.elements;
        selectCreationSetting(model, selected.dataset.leadModel);
        populateEfforts(model, effort, selected.dataset.leadEffort);
        selectCreationSetting(effort, selected.dataset.leadEffort);
      } else if (selectedByUser && selected?.value === "solo") {
        const {model, effort} = form.elements;
        const available = selectModelCatalogs.get(model);
        const profile = creationProviderProfile(form);
        const defaultModel = available?.find(candidate => candidate.model === profile?.defaultModel ||
          !profile?.defaultModel && candidate.isDefault) || available?.[0];
        if (defaultModel) {
          model.value = defaultModel.model;
          populateEfforts(model, effort, profile?.defaultEffort);
        }
      }
      renderCreationBackend(form);
      return;
    }
    if (isPiCreation(form)) {
      if (form.dataset.requestLocked !== "true" && selected) {
        const profile = selected.value === "solo" ? creationProviderProfile(form) : null;
        const model = profile?.defaultModel || selected.dataset.piLeadModel || "";
        const effort = profile?.defaultEffort || selected.dataset.piLeadEffort || "";
        if (!populateProjectedCreationSettings(form, {model, effort})) populatePiCreationSettings(form, model, effort);
        renderCreationBackend(form);
      }
      return;
    }
    const modelSelect = form?.elements.model;
    const effortSelect = form?.elements.effort;
    if (!selected || !modelSelect || !effortSelect) return;
    if (["new-session-form", "plan-session-form"].includes(form.id)) {
      if (form.dataset.requestLocked === "true") return;
      selectCreationSetting(modelSelect, selected.dataset.leadModel || "");
      populateEfforts(modelSelect, effortSelect, selected.dataset.leadEffort || "");
      modelSelect.dataset.userEdited = "false";
      effortSelect.dataset.userEdited = "false";
      return;
    }
    if (!models.length) return;
    const model = selected.dataset.leadModel || "";
    if (Array.from(modelSelect.options).some((option) => option.value === model)) modelSelect.value = model;
    else modelSelect.selectedIndex = -1;
    populateEfforts(modelSelect, effortSelect, selected.dataset.leadEffort || "");
    modelSelect.dataset.userEdited = "false";
    effortSelect.dataset.userEdited = "false";
  };

  // Catalog defaults stay explicit while live model discovery is pending or
  // unavailable. Backend validation still decides whether a pair is supported.
  const selectCreationSetting = (select, value) => {
    if (!value) return;
    if (!Array.from(select.options).some((option) => option.value === value)) {
      const option = document.createElement("option");
      option.value = value;
      option.textContent = value;
      select.append(option);
    }
    select.value = value;
  };

  const restoreDraftSelect = (select, value, unavailableLabel) => {
    if (!select || typeof value !== "string") return;
    if (!Array.from(select.options).some((option) => option.value === value) &&
        (value !== "" || select.closest("form")?.dataset.requestLocked === "true")) {
      const option = document.createElement("option");
      option.value = value;
      option.textContent = unavailableLabel;
      option.dataset.savedDraftValue = "true";
      select.append(option);
    }
    if (Array.from(select.options).some((option) => option.value === value)) select.value = value;
  };

  const managedCatalogDigest = (form) => (
    form?.elements?.catalogDigest?.dataset.currentCatalogDigest ?? form?.elements?.catalogDigest?.value ?? ""
  );
  const managedDraftPolicyForStorage = (form, policy) => {
    if (textOnlyCreation(form)) {
      if (!form.elements.team && creationDraft?.team) return {...policy, team: creationDraft.team, catalogDigest: creationDraft.catalogDigest};
      if (!policy.team || policy.team === "solo") return {...policy, team: "", catalogDigest: "", catalogRejected: false};
      policy = {...policy, catalogDigest: managedCatalogDigest(form)};
    }
    const recovery = managedDraftRecoveries.get(form);
    if (recovery?.requiresAcknowledgement) return {...policy, ...recovery.savedPolicy};
    return textOnlyCreation(form) ? {...policy, catalogRejected: false} : policy;
  };
  const updateManagedCatalogRecoveryUI = (form, recovery) => {
    const notice = form.querySelector("[data-team-catalog-changed]");
    const acknowledgement = form.querySelector("[data-team-catalog-acknowledgement]");
    const checkbox = form.querySelector("[data-team-catalog-acknowledge]");
    const visible = creationTeamVisible(form);
    const pending = visible && recovery?.requiresAcknowledgement;
    if (notice) notice.hidden = !pending;
    if (acknowledgement) acknowledgement.hidden = !pending;
    // A newly pending recovery must start unacknowledged.  Do not clear an
    // acknowledgement while its change handler is completing: that would
    // immediately undo the user's explicit confirmation.
    if (checkbox) {
      checkbox.disabled = !visible || form.dataset.requestLocked === "true";
      if (pending) checkbox.checked = false;
    }
    updateManagedFormSubmitEligibility(form);
  };
  const resetManagedDraftPolicy = (form) => {
    const team = form.elements.team;
    if (team) {
      team.querySelectorAll("[data-saved-draft-value]").forEach((option) => option.remove());
      const defaultTeam = defaultCreationTeam(form);
      if (defaultTeam) team.value = defaultTeam.value;
      updateTeamDescription(team);
      applyTeamLeadSettings(team);
    }
    const model = form.elements.model;
    const effort = form.elements.effort;
    if (model) {
      model.querySelectorAll("[data-saved-draft-value]").forEach((option) => option.remove());
      if (!form.elements.team && Array.from(model.options).some((option) => option.value === "")) model.value = "";
    }
    if (effort) {
      effort.querySelectorAll("[data-saved-draft-value]").forEach((option) => option.remove());
      if (!form.elements.team && Array.from(effort.options).some((option) => option.value === "")) effort.value = "";
    }
  };
  const restoreManagedCatalogRecovery = (form, draft) => {
    if (!form?.elements.team || !form?.elements.catalogDigest || !draft) return null;
    const currentDigest = managedCatalogDigest(form);
    const key = `${draft.catalogDigest}\n${currentDigest}`;
    let recovery = managedDraftRecoveries.get(form);
    if (!recovery || recovery.key !== key) {
      const decision = creationDraftCatalogRecovery(draft, currentDigest);
      if (textOnlyCreation(form) && draft.catalogRejected) decision.catalogChanged = true;
      recovery = {
        ...decision, key, acknowledged: false, reset: false,
        savedPolicy: {
          team: draft.team, catalogDigest: draft.catalogDigest,
          model: draft.model, effort: draft.effort,
        },
      };
      managedDraftRecoveries.set(form, recovery);
    }
    recovery.requiresAcknowledgement = recovery.catalogChanged && !recovery.acknowledged;
    if (recovery.requiresAcknowledgement && !recovery.reset) {
      if (draft.catalogRejected || textOnlyCreation(form) ||
          (installedCreationDaybreakPreset(form) || draft.daybreakPreset) && draft.daybreak) {
        restoreDraftSelect(form.elements.team, draft.team, "Saved team is unavailable");
        updateTeamDescription(form.elements.team);
        restoreDraftSelect(form.elements.model, draft.model, "Saved model");
        populateEfforts(form.elements.model, form.elements.effort, draft.effort);
        restoreDraftSelect(form.elements.effort, draft.effort, "Saved reasoning effort");
      } else resetManagedDraftPolicy(form);
      recovery.reset = true;
    }
    updateManagedCatalogRecoveryUI(form, recovery);
    return recovery;
  };
  const acknowledgeManagedCatalogRecovery = (form) => {
    const recovery = managedDraftRecoveries.get(form);
    if (!creationTeamVisible(form) || !recovery?.requiresAcknowledgement) return;
    recovery.acknowledged = true;
    recovery.requiresAcknowledgement = false;
    if (textOnlyCreation(form)) {
      if (fixedCreationLead(form) || creationDaybreakPreset(form)) applyTeamLeadSettings(form.elements.team);
    } else {
      form.elements.catalogDigest.value = managedCatalogDigest(form);
      if (creationDaybreakPreset(form)) applyTeamLeadSettings(form.elements.team);
    }
    updateManagedCatalogRecoveryUI(form, recovery);
    if (form.id === "new-session-form") persistCreationDraft?.();
    if (form.id === "plan-session-form") persistPlanSessionDraft?.();
  };

  const restoreManagedCreationDraft = (form, draft) => {
    if (form && sessionPreparation.draftBackend(draft) === "snajpagent") {
      renderCreationProviders(form, draft.provider);
      applyCreationPresetDraft(form, draft);
      if (form.elements.sensitive) form.elements.sensitive.checked = draft.sensitive === "true";
      const {model, effort, team} = form.elements;
      if (team) {
        restoreDraftSelect(team, draft.team || "solo", "Saved team is unavailable");
        if (draft.body === null && draft.team) restoreManagedCatalogRecovery(form, draft);
      }
      if (!populateProjectedCreationSettings(form, draft) && (model.dataset.catalogUnavailable !== "true" || draft.team)) {
        restoreDraftSelect(model, draft.model, "Saved model");
        if (!model.disabled && form.dataset.requestLocked !== "true") populateEfforts(model, effort, draft.effort);
        restoreDraftSelect(effort, draft.effort, "Saved reasoning effort");
      }
      if (draft.body === null && fixedCreationLead(form) && !managedFormRecoveryPending(form)) applyTeamLeadSettings(team);
      else renderCreationBackend(form);
      updateManagedFormSubmitEligibility(form);
      return;
    }
    if (form && sessionPreparation.draftBackend(draft) === "pi") {
      restoreDraftSelect(form.elements.backend, "pi", "Pi");
      renderCreationProviders(form, draft.provider);
      applyCreationPresetDraft(form, draft);
      if (form.elements.piProviderDigest) form.elements.piProviderDigest.value = draft.piProviderDigest;
      if (draft.body !== null) form.dataset.requestLocked = "true";
      else if (restoreManagedCatalogRecovery(form, draft)?.catalogChanged) {
        if (!populateProjectedCreationSettings(form, draft)) populatePiCreationSettings(form, draft.model, draft.effort);
        renderCreationBackend(form); return;
      }
      if (form.elements.sensitive) form.elements.sensitive.checked = draft.sensitive === "true";
      if (form.elements.catalogDigest) form.elements.catalogDigest.value = draft.catalogDigest;
      restoreDraftSelect(form.elements.team, draft.team, "Saved team");
      if (!populateProjectedCreationSettings(form, draft)) populatePiCreationSettings(form, draft.model, draft.effort);
      renderCreationBackend(form);
      return;
    }
    if (form?.elements.provider && draft) {
      const provider = draft.provider || "";
      const providerChanged = creationProviderValue(form) !== provider;
      form.elements.provider.dataset.providerIntent = provider;
      restoreDraftSelect(form.elements.provider, provider, "Saved provider is unavailable");
      updateCreationProviderHelp(form);
      if (providerChanged) void loadModels(form);
      form.querySelector("[data-creation-provider-label]").hidden = false;
    }
    if (!form || !draft) return;
    if (form.id === "new-session-form") {
      if (form.elements.sensitive) form.elements.sensitive.checked = draft.sensitive === "true";
      applyCreationPresetDraft(form, draft);
      renderCreationBackend(form);
      // An attempted request is independent of the current installed catalog.
      if (form.dataset.requestLocked === "true" || draft.body !== null) form.dataset.requestLocked = "true";
      else if (restoreManagedCatalogRecovery(form, draft)?.catalogChanged) return;
      if (form.elements.catalogDigest) form.elements.catalogDigest.value = draft.catalogDigest;
      restoreDraftSelect(form.elements.team, draft.team, "Saved team");
      if (form.elements.team) updateTeamDescription(form.elements.team);
      if (form.dataset.requestLocked !== "true" && form.elements.team && !draft.model && !draft.effort) {
        applyTeamLeadSettings(form.elements.team);
        return;
      }
      restoreDraftSelect(form.elements.model, draft.model, "Saved model");
      if (form.dataset.requestLocked !== "true") populateEfforts(form.elements.model, form.elements.effort, draft.effort);
      restoreDraftSelect(form.elements.effort, draft.effort, "Saved reasoning effort");
      renderCreationBackend(form);
      return;
    }
    const catalogDigest = form.elements.catalogDigest;
    const recovery = restoreManagedCatalogRecovery(form, draft);
    if (recovery?.catalogChanged) return;
    if (catalogDigest && typeof draft.catalogDigest === "string") catalogDigest.value = draft.catalogDigest;
    restoreDraftSelect(form.elements.team, draft.team, "Saved team is unavailable");
    if (form.elements.team) updateTeamDescription(form.elements.team);
    if (!models.length) return;
    const model = form.elements.model;
    const effort = form.elements.effort;
    if (!draft.model || !draft.effort) {
      applyTeamLeadSettings(form.elements.team);
      return;
    }
    restoreDraftSelect(model, draft.model, "Saved lead model is unavailable");
    populateEfforts(model, effort, draft.effort);
    restoreDraftSelect(effort, draft.effort, "Saved lead reasoning effort is unavailable");
    const selected = form.elements.team?.selectedOptions?.[0];
    model.dataset.userEdited = String(draft.model !== (selected?.dataset.leadModel || ""));
    effort.dataset.userEdited = String(draft.effort !== (selected?.dataset.leadEffort || ""));
  };

  const restoreManagedCreationDrafts = () => {
    if (creationDraft) restoreManagedCreationDraft(document.getElementById("new-session-form"), creationDraft);
    if (planSessionDraft) restoreManagedCreationDraft(document.getElementById("plan-session-form"), planSessionDraft);
  };

  const populateEfforts = (modelSelect, effortSelect, selected = "") => {
    if (!effortSelect) return;
    const form = modelSelect.closest("form");
    if (isPiCreation(form) && !creationProviderProfile(form)?.models?.length) {
      if (form.dataset.requestLocked !== "true") populatePiCreationSettings(form, modelSelect.value, selected || effortSelect.value);
      return;
    }
    const newSession = ["new-session-form", "plan-session-form"].includes(modelSelect.closest("form")?.id);
    if (newSession && modelSelect.closest("form").dataset.requestLocked === "true") return;
    const model = (selectModelCatalogs.get(modelSelect) || models).find((candidate) => candidate.model === modelSelect.value);
    const existingSettings = modelSelect.dataset.existingSettings === "true";
    effortSelect.replaceChildren();
    if (!newSession && !existingSettings && !effortSelect.required) {
      const fallback = document.createElement("option");
      fallback.value = "";
      fallback.textContent = automaticReasoningLabel(model);
      effortSelect.append(fallback);
    }
    for (const option of model?.supportedReasoningEfforts || []) {
      const element = document.createElement("option");
      element.value = option.reasoningEffort;
      element.textContent = option.reasoningEffort;
      if (option.description) element.title = option.description;
      effortSelect.append(element);
    }
    const desired = selected || effortSelect.dataset.currentValue || model?.defaultReasoningEffort || "";
    if (newSession) selectCreationSetting(effortSelect, desired);
    if (Array.from(effortSelect.options).some((option) => option.value === desired)) {
      effortSelect.value = desired;
    }
    effortSelect.disabled = newSession ? false : !model || (threadActive && existingSettings);
  };

  const pairedEffortSelect = (modelSelect) => modelSelect.id === "codex-model" ?
    document.getElementById("codex-effort") : modelSelect.id === "team-model" ?
      document.getElementById("team-effort") : modelSelect.closest("form")?.elements.effort;
  const restorePiAdditionSelection = (form) => {
    if (!piBackend || !form?.dataset.piAddition) return false;
    const captured = JSON.parse(form.dataset.piAddition);
    for (const [name, key] of [["role", "role"], ["model", "model"], ["effort", "reasoningEffort"]]) {
      form.elements[name].value = captured[key];
      form.elements[name].disabled = true;
    }
    return true;
  };
  const applyCurrentSettings = (root = document, includeTeamForms = false) => {
    root.querySelectorAll("[data-model-select]").forEach((modelSelect) => {
      if (modelSelect.closest("form")?.id === "new-session-form") return;
      const managed = modelSelect.closest('[data-direct-team-form][data-action="add"]');
      if (restorePiAdditionSelection(managed)) return;
      if (managed?.dataset.teamDirty === "true" || managed?.dataset.teamSubmitting) return;
      if (!includeTeamForms && modelSelect.closest("[data-direct-team-form]")) return;
      if (modelSelect.id === "codex-model") { liveSettingsController?.render(); return; }
      if (modelSelect.id === "team-model") { teamSettingsController?.render(); return; }
      const effortSelect = pairedEffortSelect(modelSelect);
      // Pending fork choices are independent of source settings and catalog reads.
      const fork = modelSelect.closest("form")?.id === "fork-form";
      const forkModelEdited = fork && modelSelect.dataset.userEdited === "true";
      const forkEffort = fork && effortSelect?.dataset.userEdited === "true" ? effortSelect.value : null;
      const form = modelSelect.closest("form");
      if (textOnlyCreation(form)) return;
      const team = form?.elements.team?.selectedOptions?.[0];
      const retainedValue = modelSelect.dataset.currentValue || "";
      if (!forkModelEdited && retainedValue && Array.from(modelSelect.options).some((option) => option.value === retainedValue)) {
        modelSelect.value = retainedValue;
      }
      if (team && modelSelect.dataset.userEdited !== "true") {
        if (Array.from(modelSelect.options).some((option) => option.value === team.dataset.leadModel)) {
          modelSelect.value = team.dataset.leadModel;
        } else modelSelect.selectedIndex = -1;
      } else if (!forkModelEdited && modelSelect.closest("form")?.id !== "plan-session-form" && !team && !retainedValue && !modelSelect.closest("[data-direct-team-form]") &&
                 currentModel && Array.from(modelSelect.options).some((option) => option.value === currentModel)) {
        modelSelect.value = currentModel;
      }
      // A plan/new-session override is a pending creation choice, not a view
      // of the source conversation. Preserve both its explicit value and its
      // intentional empty default across background settings refreshes.
      populateEfforts(modelSelect, effortSelect, team && effortSelect.dataset.userEdited !== "true" ?
        team.dataset.leadEffort : effortSelectionForModelRefresh(modelSelect.closest("form")?.id === "plan-session-form", effortSelect.value, currentEffort));
      if (forkEffort !== null && Array.from(effortSelect.options).some(option => option.value === forkEffort)) effortSelect.value = forkEffort;
      if (modelSelect.dataset.existingSettings === "true") {
        modelSelect.disabled = threadActive || !models.some((model) => model.model === modelSelect.value);
      }
    });
    document.getElementById("fork-open")?.toggleAttribute("disabled", threadActive);
    if (codexBackend) {
      const modeToggle = document.getElementById("codex-mode");
      const availableModes = new Set(collaborationModes.map((mode) => mode.mode));
      if (modeToggle) modeToggle.hidden = modeCatalogState === "ready" && !availableModes.size;
      document.querySelectorAll("[data-codex-mode]").forEach((button) => {
        const active = button.dataset.codexMode === currentMode;
        button.classList.toggle("active", active);
        button.setAttribute("aria-pressed", active ? "true" : "false");
        button.disabled = !interactive || liveSettingsSaving || !currentMode;
      });
      const modeStatus = document.getElementById("codex-mode-status");
      const modeMessage = modeCatalogState === "loading" ? "Checking available modes…" :
        modeCatalogState === "failed" ? "Modes could not be loaded. Refresh to try again." :
        !availableModes.size ? "No modes are available." :
        !currentMode ? "Checking the current mode…" : "";
      if (modeStatus && (modeMessage || modeStatus.dataset.catalogNotice)) {
        modeStatus.textContent = modeMessage; modeStatus.hidden = !modeMessage;
        modeStatus.dataset.catalogNotice = modeMessage ? "true" : "";
      }
    }
    restoreManagedCreationDrafts();
    updateCreationCLI();
  };

  const loadModels = async (root = document) => {
    const groups = new Map();
    for (const select of root.querySelectorAll("[data-model-select]")) {
      const form = select.closest("form");
      if (restorePiAdditionSelection(form)) continue;
      const managedProvider = textOnlyCreation(form);
      if (isPiCreation(form) || creationProviderProfile(form)?.models?.length || piBackend && select.id === "codex-model" ||
          (managedProvider && (form.dataset.requestLocked === "true" || !fixedCreationProvider(form) ||
            creationProviderValue(form) === "openai" || creationProviderValue(form) !== fixedCreationProvider(form)))) continue;
      if (form?.dataset.action === "add" && selectModelCatalogs.has(select)) continue;
      const creation = ["new-session-form", "plan-session-form"].includes(form?.id);
      const destination = creation || form?.id === "fork-form";
      const provider = destination ? creationProviderValue(form) : "";
      const url = piBackend && form?.dataset.action === "add" ? "pi:member-models" : `/api/models${provider ? `?provider=${encodeURIComponent(provider)}` : !destination && slug ? `?session=${encodeURIComponent(slug)}` : ""}`;
      if (!groups.has(url)) groups.set(url, []);
      groups.get(url).push({select, creation, destination, epoch: creationSelectionEpoch(form)});
      if (fixedCreationProvider(form)) {
        selectModelCatalogs.delete(select);
        select.disabled = true;
        const effort = pairedEffortSelect(select);
        if (effort) effort.disabled = true;
        updateManagedFormSubmitEligibility(form);
      }
    }
    const currentReads = await Promise.all(Array.from(groups, async ([url, entries]) => {
      let pending = modelCatalogs.get(url);
      try {
        if (!pending) {
          pending = url === "pi:member-models" ? client.models() : request(url);
          modelCatalogs.set(url, pending);
        }
        for (const {select} of entries) selectModelReads.set(select, pending);
        const available = await pending;
        if (!entries.some(({select}) => selectModelReads.get(select) === pending)) return false;
        if (!available.length && entries.some(({select}) => fixedCreationProvider(select.closest("form")))) {
          throw new Error("Model catalog unavailable");
        }
        for (const {select, creation, destination, epoch} of entries) {
          if (restorePiAdditionSelection(select.closest("form"))) continue;
          if (isPiCreation(select.closest("form")) || creationSelectionEpoch(select.closest("form")) !== epoch || selectModelReads.get(select) !== pending || select.closest("form")?.dataset.requestLocked === "true" || select.closest("form")?.dataset.teamSubmitting) continue;
          delete select.dataset.catalogUnavailable;
          selectModelCatalogs.set(select, available);
          if (!destination) models = available;
          const saved = select.value;
          const fork = select.closest("form")?.id === "fork-form", effort = pairedEffortSelect(select);
          // Protect a surviving fork choice, not the fallback replacing a removed model.
          // Let the existing source/default settings chain initialize that replacement.
          if (fork && available.length && !available.some(model => model.model === saved)) {
            select.dataset.userEdited = "false";
            if (effort) effort.dataset.userEdited = "false";
          }
          const savedEffort = fork && effort?.dataset.userEdited === "true" ? effort.value : null;
          select.replaceChildren();
          if (!select.required) {
            const option = document.createElement("option"); option.value = ""; option.textContent = "Configured default"; select.append(option);
          }
          for (const model of available) {
            const option = document.createElement("option"); option.value = model.model;
            option.textContent = creation ? model.model : model.displayName; option.title = model.description || ""; select.append(option);
          }
          const form = select.closest("form");
          const team = creation && !textOnlyCreation(form) ? form?.elements.team?.selectedOptions?.[0] : null;
          const startingLead = form?.id === "new-session-form" &&
              (installedCreationDaybreakPreset(form) || creationDaybreakPreset(form)) && form.elements.daybreak ?
            creationPresetLead(form, team) : null;
          if (team && select.dataset.userEdited !== "true") selectCreationSetting(select, startingLead?.model || team.dataset.leadModel || "");
          else if (creation && saved) selectCreationSetting(select, saved);
          else if (fork && select.dataset.userEdited === "true" && available.some(model => model.model === saved)) select.value = saved;
          else if ((destination || !currentModel) && select.required) {
            const fallback = available.find(model => model.isDefault);
            if (fallback) select.value = fallback.model;
          }
          select.disabled = false;
          populateEfforts(select, effort, team && select.dataset.userEdited !== "true" ? startingLead?.effort || team.dataset.leadEffort || "" : "");
          if (savedEffort !== null && Array.from(effort.options).some(option => option.value === savedEffort)) effort.value = savedEffort;
        }
      } catch (_) {
        if (modelCatalogs.get(url) === pending) modelCatalogs.delete(url);
        if (!entries.some(({select}) => selectModelReads.get(select) === pending)) return false;
        for (const {select, creation, epoch} of entries) {
          const form = select.closest("form");
          if (restorePiAdditionSelection(form)) continue;
          if (form?.id === "new-session-form" && installedCreationDaybreakPreset(form) &&
              creationSelectionEpoch(form) === epoch && selectModelReads.get(select) === pending &&
              form.dataset.requestLocked !== "true") select.dataset.catalogUnavailable = "true";
          if (isPiCreation(form) || creationSelectionEpoch(form) !== epoch || selectModelReads.get(select) !== pending ||
              (creation && !fixedCreationProvider(form)) || form?.dataset.requestLocked === "true") continue;
          selectModelCatalogs.delete(select);
          select.dataset.catalogUnavailable = "true";
          select.replaceChildren();
          const option = document.createElement("option"); option.value = ""; option.textContent = "Model catalog unavailable"; select.append(option);
          select.disabled = true; const effort = pairedEffortSelect(select); if (effort) effort.disabled = true;
          if (fixedCreationProvider(form)) updateManagedFormSubmitEligibility(form);
        }
      }
      return true;
    }));
    if (currentReads.length && !currentReads.some(Boolean)) return;
    applyCurrentSettings(root, true);
    applyMemberDefaults();
    restoreManagedCreationDrafts();
  };

  const bindModelSelects = (root = document) => {
    root.querySelectorAll("[data-model-select]").forEach((modelSelect) => {
      if (modelSelect.dataset.modelBound) return;
      modelSelect.dataset.modelBound = "true";
      modelSelect.addEventListener("change", () => {
        if (modelSelect.id === "codex-model") { liveSettingsController?.modelChanged(); return; }
        if (modelSelect.id === "team-model") { teamSettingsController?.modelChanged(); return; }
        modelSelect.dataset.userEdited = "true";
        populateEfforts(modelSelect, pairedEffortSelect(modelSelect));
      });
      pairedEffortSelect(modelSelect)?.addEventListener("change", (event) => {
        if (modelSelect.id === "codex-model") { liveSettingsController?.effortChanged(); return; }
        if (modelSelect.id === "team-model") { teamSettingsController?.effortChanged(); return; }
        event.currentTarget.dataset.userEdited = "true";
      });
    });
  };
  bindModelSelects();
  teamSelects.forEach((teamSelect) => {
    updateTeamDescription(teamSelect);
    teamSelect.addEventListener("change", () => {
      updateTeamDescription(teamSelect);
      applyTeamLeadSettings(teamSelect, true);
    });
  });
  const updateAddMemberEligibility = () => {
    const form = document.querySelector('[data-direct-team-form][data-action="add"]');
    if (!form) return;
    const submit = form.querySelector('[type="submit"]');
    if (restorePiAdditionSelection(form)) {
      if (submit && !form.dataset.teamSubmitting) { submit.disabled = false; submit.textContent = "Retry addition"; }
      return;
    }
    if (submit && piBackend) submit.textContent = "Add member";
    const model = models.find(candidate => candidate.model === form.elements.model.value);
    const supported = model?.supportedReasoningEfforts?.some(option => option.reasoningEffort === form.elements.effort.value);
    if (submit && !form.dataset.teamSubmitting) submit.disabled = !supported;
  };
  const applyMemberDefaults = (force = false) => {
    const memberDefaults = document.getElementById("team-role-defaults");
    const addMemberForm = document.querySelector('[data-direct-team-form][data-action="add"]');
    if (restorePiAdditionSelection(addMemberForm)) { updateAddMemberEligibility(); return; }
    if (!memberDefaults || !addMemberForm || !models.length) return;
    if (!force && addMemberForm.dataset.teamDirty === "true") { updateAddMemberEligibility(); return; }
    const role = addMemberForm.elements.role.value.trim();
    const defaults = Array.from(memberDefaults.querySelectorAll("[data-role]"))
      .find((entry) => entry.dataset.role === role);
    const modelSelect = addMemberForm.elements.model;
    const effortSelect = addMemberForm.elements.effort;
    if (defaults && Array.from(modelSelect.options).some((option) => option.value === defaults.dataset.model)) {
      modelSelect.value = defaults.dataset.model;
      populateEfforts(modelSelect, effortSelect, defaults.dataset.effort);
      if (effortSelect.value !== defaults.dataset.effort) restoreDraftSelect(effortSelect, defaults.dataset.effort, "Role reasoning effort is unavailable");
      updateAddMemberEligibility();
      return;
    }
    // A role absent from this preset has no preset settings: require an explicit
    // model choice instead of silently taking Codex's global default.
    modelSelect.selectedIndex = -1;
    populateEfforts(modelSelect, effortSelect);
    if (defaults?.dataset.model) restoreDraftSelect(modelSelect, defaults.dataset.model, "Role model is unavailable");
    updateAddMemberEligibility();
  };
  document.addEventListener("change", (event) => {
    if (event.target.matches('[data-direct-team-form][data-action="add"] [name="role"]')) applyMemberDefaults(true);
    if (event.target.matches('[data-direct-team-form][data-action="add"] [name="model"], [data-direct-team-form][data-action="add"] [name="effort"]')) updateAddMemberEligibility();
  });
  document.querySelectorAll("[data-team-catalog-acknowledge]").forEach((checkbox) => {
    checkbox.addEventListener("change", () => {
      if (checkbox.checked) acknowledgeManagedCatalogRecovery(checkbox.closest("form"));
    });
  });
  initializeNewSession();
  restoreManagedCreationDrafts();
  if (document.querySelector("[data-model-select]")) loadModels();

  const {sessionTabs, sessionPanels, defaultSessionTab, activateSessionTab, activateResourceHash} = mountSessionRail(document, window, codexReadingPosition?.flush);
  const activateSettingsHash = mountSettingsTabs(document, window);
  const activateSessionHash = () => {
    if (activateResourceHash()) return;
    if (activateSettingsHash()) activateSessionTab("settings");
    else activateSessionTab(sessionTabFromLocation(
      location, sessionTabs.map(tab => tab.dataset.sessionTab), defaultSessionTab,
    ));
  };
  activateSessionHash();
  addEventListener("hashchange", activateSessionHash);
  addEventListener("popstate", activateSessionHash);

  if (!slug) return;
  const retryRoot = document.getElementById("automatic-turn-retry");
  if (retryRoot && body.dataset.archived !== "true" && conversationAssets.mountRetryActivity) {
    conversationAssets.mountRetryActivity(retryRoot, {client: conversation, conversationKey: conversationID});
  }
  if (document.getElementById("progress-observer")) {
    void import("/static/progress-observer.mjs").then(({mountProgressObserver}) => mountProgressObserver({
      request, slug, policy: refreshPolicy, createNotice: conversationAssets.createRefreshNotice,
      readOnly: body.dataset.archived === "true" || body.dataset.lifecycle !== "active",
    }));
  }
  if (document.getElementById("goal-policy")) {
    try {
      const {mountGoalPolicyView} = await loadGoalPolicy();
      goalPolicyView = mountGoalPolicyView({document, request, path: apiPath(slug, "goal-policy"),
        // Policy activation may finish while execution recovery remains held.
        isCurrent: () => goalIsCurrent(), canChange: () => interactive && body.dataset.archived !== "true"});
      const refresh = () => { if (document.getElementById("settings")?.classList.contains("active")) void goalPolicyView.refresh(); };
      document.addEventListener("session-section-change", event => { if (event.detail === "settings") refresh(); });
      addEventListener("focus", refresh);
      addEventListener("pagehide", () => goalPolicyView.suspend());
      addEventListener("pageshow", event => { if (event.persisted) refresh(); });
      refresh();
    } catch (_) {
      document.getElementById("goal-policy").hidden = false;
      const status = document.getElementById("goal-policy-status");
      status.textContent = "Automatic goal settings are unavailable."; status.hidden = false;
    }
  }
  const retryPolicyPanel = document.getElementById("session-retry-policy");
  if (retryPolicyPanel) {
    const capacity = document.getElementById("retry-capacity");
    const cybersecurity = document.getElementById("retry-cybersecurity");
    const feedback = document.getElementById("session-retry-policy-status");
    const path = apiPath(slug, "retry-policy");
    let saved = null, busy = false, generation = 0, pending = null;
    const readOnly = body.dataset.archived === "true" || body.dataset.lifecycle !== "active";
    const valid = value => value && typeof value.revision === "string" && value.revision.length > 0 &&
      value.revision.length <= 256 && typeof value.capacity === "boolean" && typeof value.cybersecurity === "boolean";
    const render = () => {
      capacity.checked = saved?.capacity === true;
      cybersecurity.checked = saved?.cybersecurity === true;
      capacity.disabled = cybersecurity.disabled = readOnly || busy || !saved;
    };
    const refreshPolicy = async (message = "") => {
      if (busy) return;
      pending?.abort();
      const controller = new AbortController(), current = ++generation;
      pending = controller;
      try {
        const value = await request(path, {signal: controller.signal});
        if (current !== generation) return;
        if (!valid(value)) throw new Error("Automatic retry settings are unavailable.");
        saved = value; retryPolicyPanel.hidden = false; feedback.textContent = message; render();
      } catch (error) {
        if (current !== generation || controller.signal.aborted) return;
        saved = null;
        // No optional policy capability means no interactive replacement for
        // the old per-thread control. Manual delivery is independent of it.
        if (error.status === 404 || error.status === 403) retryPolicyPanel.hidden = true;
        else { retryPolicyPanel.hidden = false; feedback.textContent = "Automatic retry settings are unavailable."; }
        render();
      } finally {
        if (current === generation) pending = null;
      }
    };
    const changePolicy = async () => {
      if (busy || !saved || readOnly) { render(); return; }
      const choice = {capacity: capacity.checked, cybersecurity: cybersecurity.checked, expectedRevision: saved.revision};
      busy = true; ++generation; pending?.abort(); pending = null;
      render(); feedback.textContent = "Saving retry settings…";
      let message = "Retry settings saved.";
      try {
        const value = await request(path, {method: "POST", body: JSON.stringify(choice)});
        if (!valid(value)) throw new Error("Automatic retry settings are unavailable.");
        saved = value; feedback.textContent = message;
      } catch (error) {
        saved = null;
        message = error.status === 409 ? "Retry settings changed elsewhere. Current settings have been reloaded." :
          "Could not confirm the change. Current retry settings have been reloaded.";
      } finally {
        busy = false; render();
      }
      // Observe an uncertain reply; never repeat the preference write.
      if (!saved) await refreshPolicy(message);
    };
    capacity.addEventListener("change", () => { void changePolicy(); });
    cybersecurity.addEventListener("change", () => { void changePolicy(); });
    document.addEventListener("session-section-change", event => {
      if (event.detail === "settings") void refreshPolicy();
    });
    addEventListener("focus", () => {
      if (document.getElementById("settings")?.classList.contains("active")) void refreshPolicy();
    });
    addEventListener("pagehide", () => { ++generation; pending?.abort(); });
    if (document.getElementById("settings")?.classList.contains("active")) void refreshPolicy();
  }
  document.getElementById("codex-member")?.addEventListener("change", (event) => {
    resetImageViewer();
    codexReadingPosition?.flush();
    const target = new URL(location.href);
    const member = event.target.value;
    if (member === "lead") target.searchParams.delete("member");
    else target.searchParams.set("member", member);
    target.hash = "codex";
    location.assign(target.href);
  });
  const directTeamRequest = async (body, method = "POST") => request(
    `/api/sessions/${encodeURIComponent(slug)}/team`, {
      method, headers: {"content-type": "application/json",
        ...(document.body.dataset.piTeamScope ? {"X-Workspace-Conversation-Scope": document.body.dataset.piTeamScope, "X-Workspace-Pi-Generation": document.querySelector('[data-team-settings="lead"]')?.dataset.generation || ""} : {})}, body: JSON.stringify(body),
    },
  );
  const showTeamActionStatus = (message) => {
    const teamActionStatus = document.getElementById("team-action-status");
    if (!teamActionStatus) return;
    teamActionStatus.textContent = message;
    teamActionStatus.hidden = false;
  };
  bindTeamForms({root: document, browser: window, send: directTeamRequest, permitted: () => interactive,
    managed: piBackend, restoreAdd: restorePiAdditionSelection, updateAdd: updateAddMemberEligibility,
    validateAdd(form) {
      if (restorePiAdditionSelection(form)) return true;
      const model = models.find(value => value.model === form.elements.model.value);
      const allowed = model?.supportedReasoningEfforts?.some(option => option.reasoningEffort === form.elements.effort.value);
      if (!allowed) updateAddMemberEligibility();
      return allowed;
    },
    onAdd(form, body, controls) {
      delete form.dataset.piAddition;
      form.elements.role.value = body.role;
      form.elements.model.value = body.model;
      form.elements.effort.value = body.reasoningEffort;
      delete form.dataset.teamSubmitting;
      controls.forEach(control => { control.disabled = false; });
      updateAddMemberEligibility();
      void refreshSessionDetails();
    }, reload: () => setTimeout(() => location.reload(), 250),
  });
  document.addEventListener("change", (event) => {
    const form = event.target.closest("[data-direct-team-form]");
    if (form) form.dataset.teamDirty = "true";
  });
  document.addEventListener("click", async (event) => {
    const button = event.target.closest("[data-team-retry]");
    if (!button || !interactive) return;
    button.disabled = true;
    showTeamActionStatus(`Retrying ${button.dataset.teamRetry}…`);
    try {
      await directTeamRequest({action: "retry", address: button.dataset.teamRetry});
      location.reload();
    } catch (error) {
      showTeamActionStatus(error.message);
      button.disabled = false;
    }
  });
  document.addEventListener("click", async (event) => {
    const button = event.target.closest("[data-team-remove]");
    if (!button || button.disabled || !interactive) return;
    if (!confirm(`Remove ${button.dataset.teamRemove} from the active team? The conversation history will be kept.`)) return;
    button.disabled = true;
    try { await directTeamRequest({action: "remove", address: button.dataset.teamRemove}, "DELETE"); location.reload(); }
    catch (error) { showTeamActionStatus(error.message); button.disabled = false; }
  });
  const autoArchiveStatus = document.getElementById("auto-archive-status");
  const autoArchiveHold = document.getElementById("auto-archive-hold");
  const autoArchiveValues = document.getElementById("auto-archive-values");
  const autoArchiveDetails = document.getElementById("auto-archive-details");
  let lastAutoArchive = null, autoArchiveRead = 0, autoArchiveSaving = false;
  let autoArchiveLoading = null, autoArchiveReadAt = -Infinity;
  const showAutoArchiveDetails = (diagnostics) => {
    autoArchiveDetails.hidden = !diagnostics.length && !autoArchiveDetails.querySelector("dl");
    autoArchiveDetails.querySelector("pre").textContent = diagnostics.join("\n\n");
  };
  const renderAutoArchive = (state) => {
    lifecycle.refreshTarget(state.currentTarget);
    lastAutoArchive = state;
    lifecycle.renderArchiveFailure();
    const presentation = autoArchivePresentation(state);
    const fields = document.createElement("dl"); fields.className = "auto-archive-fields";
    for (const [label, value] of presentation.fields) {
      const term = document.createElement("dt"); term.textContent = label;
      const description = document.createElement("dd"); description.textContent = value;
      fields.append(term, description);
    }
    autoArchiveDetails.querySelector("dl")?.remove();
    autoArchiveDetails.querySelector("summary").after(fields);
    const attemptedAt = state.last_attempt_at || state.checked_at;
    const attempted = ["deferred", "error"].includes(state.result) && Number.isFinite(Date.parse(attemptedAt)) ?
      ` Last attempt: ${new Date(attemptedAt).toLocaleString()}.` : "";
    autoArchiveValues.textContent = state.result === "archived" ? "Session archived." :
      presentation.blockers.length ? `${presentation.blockers.join(" ")}${attempted}` :
      state.hold ? "Keep open is enabled." :
        state.enabled ? "Automatic archival is enabled." : "Automatic archival is disabled.";
    autoArchiveValues.hidden = false;
    showAutoArchiveDetails(state.result === "archived" ? [...presentation.blockers, ...presentation.diagnostics] : presentation.diagnostics);
    autoArchiveStatus.textContent = ""; autoArchiveStatus.hidden = true;
    if (autoArchiveHold) { autoArchiveHold.checked = state.hold; autoArchiveHold.disabled = autoArchiveSaving; }
  };
  const failAutoArchive = (error, message) => {
    autoArchiveStatus.textContent = message;
    autoArchiveStatus.hidden = false;
    showAutoArchiveDetails([...(lastAutoArchive ? autoArchivePresentation(lastAutoArchive).diagnostics : []), error.message]);
  };
  const loadAutoArchive = (force = false) => {
    if (autoArchiveLoading) return autoArchiveLoading;
    if (autoArchiveSaving || (!force && Date.now() - autoArchiveReadAt < refreshPolicy.archivalMs)) return Promise.resolve();
    autoArchiveReadAt = Date.now();
    const read = ++autoArchiveRead;
    autoArchiveLoading = (async () => {
      try {
        const state = await client.autoArchive();
        if (read === autoArchiveRead) renderAutoArchive(state);
      } catch (error) {
        if (read === autoArchiveRead) failAutoArchive(error, lastAutoArchive ?
          "Could not refresh archival settings. Showing the last available settings." : "Could not load archival settings.");
      } finally { autoArchiveLoading = null; }
    })();
    return autoArchiveLoading;
  };
  if (autoArchiveStatus) {
    if (document.getElementById("settings")?.classList.contains("active")) void loadAutoArchive();
    document.addEventListener("session-section-change", event => {
      if (event.detail === "settings") void loadAutoArchive();
    });
    autoArchiveHold?.addEventListener("change", async () => {
      const held = autoArchiveHold.checked;
      let saveError = null;
      autoArchiveSaving = true; ++autoArchiveRead;
      autoArchiveHold.disabled = true;
      try {
        const saved = await client.autoArchiveHold(held, lifecycle.target().targetId);
        renderAutoArchive({...lastAutoArchive, ...saved});
      } catch (error) {
        autoArchiveHold.checked = lastAutoArchive?.hold || false;
        saveError = error;
      } finally {
        autoArchiveSaving = false; autoArchiveHold.disabled = false;
      }
      await autoArchiveLoading;
      await loadAutoArchive(true);
      if (saveError?.code === "target_changed") {
        lifecycle.refreshTarget(saveError.currentTarget);
        const current = lifecycle.target();
        failAutoArchive(saveError, `Session ${current.slug} is now ${current.lifecycle}. Review its current archival settings, then choose Keep open again.`);
      } else if (saveError) failAutoArchive(saveError, "Could not confirm the Keep open change. The checkbox shows the last confirmed setting.");
    });
  }
  function mountSessionFiles({slug, client, current = () => true, verifySelection = false}) {
    const artifactList = document.getElementById("session-files");
    if (!artifactList) return {pause: () => {}, resume: () => {}, clear: () => {}};
    const filesStatus = document.getElementById("files-status");
    const filesRefresh = document.getElementById("files-refresh");
    const fileContent = document.getElementById("files-content");
    const fileTitle = document.getElementById("files-title");
    const fileNotice = document.getElementById("files-content-status");
    const fileToggle = document.getElementById("files-mode");
    const fileCopy = document.getElementById("files-copy");
    const fileDownload = document.getElementById("files-download");
    const fileReads = createReadScope();
    let fileRead = null, fileStale = false;
    let selectedPath = "", selectedFile = null, fileMode = "raw", fileRenderer = null, fileRenderEpoch = 0, fileNeedsRender = false;
    const filesActive = () => current() && !document.hidden && document.getElementById("files")?.classList.contains("active");
    const fileMessage = (message, error = false) => {
      fileNotice.textContent = message; fileNotice.hidden = !message; fileNotice.classList.toggle("error", error);
    };
    const fileText = () => selectedFile && !selectedFile.content.binary && !selectedFile.content.limited && typeof selectedFile.content.text === "string" ? selectedFile.content.text : null;
    const selectionHeld = () => verifySelection && fileStale;
    const updateFileControls = () => {
      fileCopy.disabled = selectionHeld() || fileText() === null;
      fileToggle.disabled = selectionHeld();
      fileToggle.hidden = !["markdown", "image"].includes(selectedFile?.preview?.kind);
      fileToggle.title = fileToggle.ariaLabel = fileMode === "preview" ? "Show raw" : "Show preview";
      fileToggle.textContent = fileMode === "preview" ? "‹›" : "◉";
      fileDownload.hidden = !selectedFile;
      if (selectedFile && !selectionHeld()) fileDownload.href = `${apiPath(slug, "file")}/download?artifact=${encodeURIComponent(selectedPath)}`;
      else fileDownload.removeAttribute("href");
    };
    const renderSelectedFile = async () => {
      if (!selectedFile || !filesActive()) { fileNeedsRender = true; return; }
      const epoch = ++fileRenderEpoch, file = selectedFile;
      const current = () => epoch === fileRenderEpoch && file === selectedFile && !fileReads.paused && filesActive();
      fileRenderer?.destroy(); fileRenderer = null; fileContent.replaceChildren(); fileNeedsRender = true;
      updateFileControls();
      try {
        const {renderSourceFileContent} = await import("/static/source-file.js?v=4");
        if (!current()) return;
        const renderer = await renderSourceFileContent({parent: fileContent, file, mode: fileMode,
          nonce: document.querySelector('meta[name="style-nonce"]')?.content || "", isCurrent: current,
          lineURL: (_side, line) => `/files/${encodeURIComponent(slug)}?artifact=${encodeURIComponent(file.path)}#L${line}`});
        if (!current()) { renderer.destroy(); return; }
        fileRenderer = renderer; fileNeedsRender = false;
      } catch (error) { if (current()) { fileNeedsRender = false; fileMessage(error.message || "Unable to display this file.", true); } }
    };
    const loadSelectedFile = async () => {
      if (!selectedPath || (selectedFile && !fileStale) || !filesActive() || fileReads.paused || fileRead?.isCurrent()) return;
      const read = fileReads.begin(refreshPolicy.detailsDeadlineMs), path = selectedPath;
      fileRead = read;
      if (!selectedFile || !verifySelection) fileMessage("Loading file…");
      try {
        const file = await client.file(path, {signal: read.signal});
        if (!read.isCurrent() || read.signal.aborted || path !== selectedPath || !filesActive()) return;
        if (file.path !== path || !file.content) throw new Error("The file response is invalid.");
        const previous = selectedFile;
        const unchanged = previous && JSON.stringify(previous) === JSON.stringify(file);
        selectedFile = unchanged ? previous : file; fileStale = false;
        updateFileControls();
        if (!previous) fileMode = ["markdown", "image"].includes(file.preview?.kind) ? "preview" : "raw";
        fileMessage(""); read.finish();
        if (!unchanged || fileNeedsRender) await renderSelectedFile();
      } catch (error) {
        if (read.isCurrent() && path === selectedPath && filesActive()) {
          if (error.status === 404 || verifySelection && [401, 403].includes(error.status)) {
            selectedFile = null; fileStale = false; ++fileRenderEpoch;
            fileRenderer?.destroy(); fileRenderer = null; fileContent.replaceChildren(); updateFileControls();
          }
          fileMessage(read.error(error).message, true);
        }
      } finally { read.finish(); if (fileRead === read) fileRead = null; }
    };
    const selectFile = path => {
      if (selectedPath === path && selectedFile) return;
      fileReads.pause(); if (filesActive()) fileReads.resume(); fileRead = null;
      ++fileRenderEpoch; fileRenderer?.destroy(); fileRenderer = null;
      selectedPath = path; selectedFile = null; fileStale = false; fileNeedsRender = false;
      fileTitle.textContent = path || "Select a file"; fileContent.replaceChildren();
      fileMessage(""); updateFileControls();
      for (const link of artifactList.querySelectorAll("[data-file-path]")) {
        if (link.dataset.filePath === path) link.setAttribute("aria-current", "true"); else link.removeAttribute("aria-current");
      }
      if (path) void loadSelectedFile();
    };
    fileToggle?.addEventListener("click", () => {
      fileMode = fileMode === "preview" ? "raw" : "preview"; fileMessage(""); void renderSelectedFile();
    });
    fileCopy?.addEventListener("click", async () => {
      const text = fileText(), file = selectedFile, epoch = fileRenderEpoch;
      if (text === null || selectionHeld()) return;
      try { await navigator.clipboard.writeText(text); if (file === selectedFile && epoch === fileRenderEpoch && filesActive()) fileMessage("Content copied."); }
      catch (_) { if (file === selectedFile && epoch === fileRenderEpoch && filesActive()) fileMessage("Unable to copy the content. Download the file instead.", true); }
    });
    // Each directory retains only pages explicitly requested by the user. Read
    // scopes fence late results independently, while this queue caps concurrency.
    const directories = new Map();
    const directoryQueue = [];
    let directoryReads = 0, filesPaused = false;
    const newDirectory = (path, parent, rows, status, details = null) => {
      const node = {path, parent, rows, status, details, entries: [], loaded: false, stale: true,
        cursor: null, changed: false, error: "", pending: null, resumeMode: null, read: null, scope: createReadScope()};
      directories.set(path, node); return node;
    };
    const rootDirectory = newDirectory("", null, artifactList, filesStatus);
    const directoryVisible = node => {
      for (let current = node; current.parent; current = current.parent) {
        if (!current.details.open || !current.parent.entries.some(entry => entry.kind === "directory" && entry.path === current.path)) return false;
      }
      return true;
    };
    const withinDirectory = (path, parent) => parent === "" || path === parent || path.startsWith(`${parent}/`);
    const cancelDirectory = node => {
      node.resumeMode = node.pending || (node.read?.isCurrent() ? node.read.mode : node.resumeMode);
      node.scope.pause(); node.pending = null;
      for (let i = directoryQueue.length - 1; i >= 0; --i) if (directoryQueue[i] === node) directoryQueue.splice(i, 1);
      renderDirectoryStatus(node);
    };
    const renderDirectoryStatus = node => {
      const status = node.status; status.replaceChildren(); status.classList.toggle("error", Boolean(node.error));
      const loading = node.pending || (node.read?.isCurrent() && !node.read.signal.aborted);
      const message = loading ? "Loading directory…" : node.error || (node.loaded && !node.entries.length ? "This directory is empty." : "");
      if (message) { const text = document.createElement("span"); text.textContent = message; status.append(text); }
      if (!loading && (node.error || node.cursor)) {
        const button = document.createElement("button"); button.type = "button"; button.className = "quiet";
        button.textContent = node.changed ? "Reload directory" : node.error ? "Retry" : "Load more";
        button.addEventListener("click", () => queueDirectory(node, node.changed || node.stale || !node.loaded ? "replace" : "append"));
        status.append(button);
      }
      status.hidden = !status.children.length;
    };
    const renderDirectory = node => {
      const top = artifactList.scrollTop, left = artifactList.scrollLeft;
      const tree = document.createDocumentFragment();
      for (const entry of node.entries) {
        if (entry.kind === "directory") {
          let child = directories.get(entry.path);
          if (!child) {
            const details = document.createElement("details"); details.className = "artifact-directory";
            details.dataset.fileDirectory = entry.path;
            const summary = document.createElement("summary"); summary.textContent = entry.path.split("/").at(-1); summary.title = entry.path;
            const rows = document.createElement("div"), status = document.createElement("p"); status.className = "notice"; status.hidden = true;
            details.append(summary, rows, status);
            child = newDirectory(entry.path, node, rows, status, details);
            details.addEventListener("toggle", () => {
              if (details.open) {
                for (const descendant of directories.values()) if (withinDirectory(descendant.path, child.path) && directoryVisible(descendant)) {
                  descendant.scope.resume();
                  if (!descendant.changed && !descendant.error && (descendant.resumeMode || !descendant.loaded || descendant.stale))
                    queueDirectory(descendant, descendant.resumeMode || "replace");
                }
              } else {
                for (const descendant of directories.values()) if (withinDirectory(descendant.path, child.path)) cancelDirectory(descendant);
              }
            });
          }
          tree.append(child.details);
        } else {
          const row = document.createElement("div"); row.className = "session-file";
          const link = document.createElement("a"); link.textContent = entry.path.split("/").at(-1); link.dataset.filePath = entry.path;
          link.href = `/files/${encodeURIComponent(slug)}?artifact=${encodeURIComponent(entry.path)}`; link.title = entry.path;
          if (entry.path === selectedPath) link.setAttribute("aria-current", "true");
          link.addEventListener("click", event => {
            if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.defaultPrevented) return;
            event.preventDefault(); selectFile(entry.path);
          });
          row.append(link); tree.append(row);
        }
      }
      node.rows.replaceChildren(tree); artifactList.scrollTop = top; artifactList.scrollLeft = left;
      renderDirectoryStatus(node);
      // A directory previously seen on a later page can reappear after refresh.
      // Retain its expansion, but load fresh rows before using its old cursor.
      for (const child of directories.values()) if (child.parent === node && directoryVisible(child)) {
        child.scope.resume();
        if (!child.changed && !child.error && (child.resumeMode || !child.loaded || child.stale)) queueDirectory(child, child.resumeMode || "replace");
      }
    };
    const validDirectoryPage = (node, page) => page?.path === node.path && Array.isArray(page.entries) &&
      (page.nextCursor === null || (typeof page.nextCursor === "string" && page.nextCursor.length > 0)) &&
      page.entries.every(entry => typeof entry.path === "string" && ["directory", "file"].includes(entry.kind) &&
        entry.path !== node.path && entry.path.split("/").slice(0, -1).join("/") === node.path);
    const pumpDirectories = () => {
      if (filesPaused || !filesActive()) return;
      while (directoryReads < 2 && directoryQueue.length) {
        const index = directoryQueue.findIndex(node => node.pending && !node.read && directoryVisible(node));
        if (index < 0) break;
        const [node] = directoryQueue.splice(index, 1);
        const mode = node.pending, cursor = mode === "append" ? node.cursor : null;
        node.pending = null; node.scope.resume();
        const read = node.scope.begin(refreshPolicy.detailsDeadlineMs); read.mode = mode; node.read = read; ++directoryReads;
        renderDirectoryStatus(node);
        void (async () => {
          try {
            const page = await client.directory(node.path, cursor, {signal: read.signal});
            if (!read.isCurrent() || read.signal.aborted || !filesActive()) return;
            if (!validDirectoryPage(node, page)) throw new Error("Directory browsing is unavailable. Reload the page to update the portal.");
            if (mode === "replace") {
              const surviving = new Set(page.entries.filter(entry => entry.kind === "directory").map(entry => entry.path));
              for (const child of Array.from(directories.values())) {
                if (child.parent === node && !surviving.has(child.path)) {
                  for (const descendant of Array.from(directories.values())) if (withinDirectory(descendant.path, child.path)) {
                    cancelDirectory(descendant); descendant.stale = true; descendant.cursor = null; descendant.resumeMode = null;
                  }
                }
              }
            }
            node.entries = mode === "append" ? [...node.entries, ...page.entries] : page.entries;
            node.cursor = page.nextCursor; node.loaded = true; node.stale = false; node.changed = false; node.error = ""; node.resumeMode = null;
            renderDirectory(node);
          } catch (error) {
            if (!read.isCurrent() || !filesActive()) return;
            node.changed = error.status === 409 && error.code === "directory_changed";
            if (node.changed) { node.cursor = null; node.stale = true; }
            node.resumeMode = null;
            node.error = error.status === 404 ? "Directory browsing is unavailable. Reload the page or retry this directory." : read.error(error).message;
            if (verifySelection && !read.signal.aborted && [401, 403].includes(error.status)) {
              for (const descendant of directories.values()) {
                if (descendant !== node && withinDirectory(descendant.path, node.path)) {
                  cancelDirectory(descendant);
                  directories.delete(descendant.path);
                }
              }
              Object.assign(node, {entries: [], cursor: null, loaded: false, stale: true});
              if (selectedPath && withinDirectory(selectedPath, node.path)) selectFile("");
              renderDirectory(node);
            }
          } finally {
            read.finish(); --directoryReads;
            if (node.read === read) node.read = null;
            renderDirectoryStatus(node); pumpDirectories();
          }
        })();
      }
    };
    const queueDirectory = (node, mode) => {
      if (filesPaused || !filesActive() || !directoryVisible(node) || node.pending || (node.read && node.read.isCurrent())) return;
      node.pending = mode; node.error = "";
      if (!directoryQueue.includes(node)) directoryQueue.push(node);
      renderDirectoryStatus(node); pumpDirectories();
    };
    const refreshFiles = () => {
      const targets = Array.from(directories.values()).filter(node => node === rootDirectory || (node.loaded && directoryVisible(node)));
      for (const node of directories.values()) {
        cancelDirectory(node); node.stale = true; node.cursor = null; node.changed = false; node.resumeMode = null;
      }
      for (const node of targets) queueDirectory(node, "replace");
      if (selectedPath) {
        fileReads.pause(); if (filesActive()) fileReads.resume(); fileRead = null; fileStale = true;
        void loadSelectedFile();
      }
    };
    const pauseFiles = (background = false) => {
      filesPaused = true; for (const node of directories.values()) cancelDirectory(node);
      fileReads.pause(); if (fileNeedsRender) ++fileRenderEpoch;
      if (verifySelection && background && selectedFile) {
        fileStale = true;
        updateFileControls();
      }
    };
    const resumeFiles = () => {
      if (!filesActive()) return;
      filesPaused = false; fileReads.resume();
      for (const node of directories.values()) if (directoryVisible(node)) {
        node.scope.resume(); if ((node.resumeMode || !node.loaded || node.stale) && !node.changed && !node.error) queueDirectory(node, node.resumeMode || "replace");
      }
      if (selectedPath && (!selectedFile || fileStale)) void loadSelectedFile();
      else if (selectedFile && fileNeedsRender) void renderSelectedFile();
      pumpDirectories();
    };
    filesRefresh?.addEventListener("click", () => { refreshFiles(); });
    document.addEventListener("session-section-change", event => { if (event.detail === "files") resumeFiles(); else pauseFiles(); });
    updateFileControls(); resumeFiles();
    const clear = () => {
      pauseFiles();
      selectFile("");
      directories.clear();
      directories.set("", rootDirectory);
      Object.assign(rootDirectory, {entries: [], cursor: null, loaded: false, stale: true, changed: false, error: "", resumeMode: null});
      artifactList.replaceChildren();
      renderDirectoryStatus(rootDirectory);
    };
    return {pause: pauseFiles, resume: resumeFiles, clear};
  }
  const {pause: pauseFiles, resume: resumeFiles} = mountSessionFiles({slug, client});

  const pageReads = createReadScope();
  if (document.getElementById("monitors")) {
    const monitorGeneration = () => piBackend ? document.querySelector(
      `[data-team-settings="${selectedMember || "lead"}"]`)?.dataset.generation || "" : "";
    const monitorRequest = piBackend ? (path, options = {}) => {
      const headers = new Headers(options.headers);
      headers.set("X-Workspace-Pi-Generation", monitorGeneration());
      return createRequest(piPageScope.fetch)(path, {...options, headers});
    } : request;
    void import("/static/monitors.mjs?v=3").then(({mountMonitors}) => {
      monitorView = mountMonitors({slug, request: monitorRequest,
        reads: pageReads, createNotice: conversationAssets.createRefreshNotice,
        selection: () => ({observation: body.dataset.sessionObservation || "", member: selectedMember,
          threadId: currentThreadId, current: client.isCurrentConversation(),
          scope: piPageScope.scope, generation: monitorGeneration()}),
      });
    }).catch(() => {
      const warning = document.querySelector("[data-monitor-warning]");
      warning.hidden = false; warning.textContent = "Monitor visibility could not be loaded. Reload the page to try again.";
    });
  }
  let pageLeaving = false, pauseTiming = () => {}, resumeTiming = () => {}, resumeHistory = () => {};
  let pauseConversationReads = () => {}, resumeConversationReads = () => {};
  let repositoryReview = null;
  let repositoryReviewLoading = null;
  const loadRepositoryReview = async () => {
    if (repositoryReview || repositoryReviewLoading) return repositoryReviewLoading;
    const element = document.getElementById("repositories");
    if (!element) return;
    repositoryReviewLoading = import("/static/repository-review.js?v=14").then((module) => {
      repositoryReview = module.mount({
        slug, element, nonce: document.querySelector('meta[name="style-nonce"]')?.content || "",
        createCopyButton: conversationAssets.createCopyButton,
        onComparisonChange(open) { comparisonOpen = open; updateSidebar(); },
      });
      if (pageReads.paused) repositoryReview.suspend();
    }).catch((error) => {
      if (pageReads.paused) return;
      const notice = document.createElement("p");
      notice.className = "notice error";
      notice.textContent = `Unable to load repository review: ${error.message}`;
      element.prepend(notice);
    }).finally(() => { repositoryReviewLoading = null; });
    return repositoryReviewLoading;
  };
  document.addEventListener("session-section-change", (event) => {
    if (event.detail === "repositories") void loadRepositoryReview();
  });
  if (document.getElementById("repositories")?.classList.contains("active")) void loadRepositoryReview();

  const initialTeamTab = document.querySelector('[data-session-tab="team"]');
  let lastTeamCount = resourceCountPresentation({known: initialTeamTab?.dataset.teamCountKnown === "true",
    value: Number(initialTeamTab?.dataset.teamCountValue), observedAt: initialTeamTab?.dataset.teamCountObservedAt});
  const applyTeamCount = snapshot => {
    lastTeamCount = updateRailCount(document, "team", "Team", snapshot, lastTeamCount);
  };
  let detailsTimer = null;
  let detailsRead = null;
  let lastRepositoriesHTML = "";
  let lastClustersHTML = "";
  let lastServicesHTML = "";
  let lastTeamHTML = "";
  const clusterControls = new Map();
  const applyClusterControls = () => {
    document.querySelectorAll("#clusters [data-cluster]").forEach(card => {
      const state = clusterControls.get(card.dataset.cluster);
      if (state?.pending) card.querySelectorAll("[data-cluster-action]").forEach(button => { button.disabled = true; });
      const notice = card.querySelector("[data-cluster-control-status]");
      if (notice) {
        notice.hidden = !state;
        notice.classList.toggle("error", Boolean(state?.error));
        notice.textContent = state?.pending ? `${state.label}… ${Math.floor((Date.now() - state.startedAt) / 1000)}s` : state?.error || "";
      }
    });
  };
  const detailsNotice = conversationAssets.createRefreshNotice({render: state => {
    const warning = document.getElementById("session-details-warning");
    if (!warning) return;
    warning.textContent = state.warning ? `Session details could not be refreshed: ${state.error.message}` : "";
    warning.hidden = !state.warning;
  }});
  const setCodexMemberReady = ready => {
    if (!codexBackend || !selectedMember || codexMemberReady === ready) return;
    codexMemberReady = ready;
    if (!ready) {
      dispatchReadReady = false;
      messageDispatcher?.pauseDiscovery();
      pauseCodexGoal();
      document.getElementById("message-send")?.toggleAttribute("disabled", true);
    }
    document.getElementById("codex-member")?.toggleAttribute("disabled", !ready);
    for (const controls of document.querySelectorAll(
      "#message-form .chat-actions, #message-uploads, #message-receipts, #queue-panel, #pending, #plan-actions, #codex-settings-dialog, #session-recovery button",
    )) controls.inert = !ready;
    goalView?.refreshAccess();
  };
  const refreshSessionDetails = async () => {
    liveSettingsController?.refreshProvider(); teamSettingsController?.refreshProvider();
    if (detailsRead?.isCurrent() || pageReads.paused || document.hidden || !document.getElementById("session-files")) return;
    if (detailsTimer !== null) clearTimeout(detailsTimer);
    const read = pageReads.begin(refreshPolicy.detailsDeadlineMs);
    detailsRead = read;
    const bindingEpoch = piPageScope.epoch;
    const currentDetails = () => read.isCurrent() && (!piBackend || bindingEpoch === piPageScope.epoch && piPageScope.current());
    let rejectedBinding = false;
    const badgeRead = threadStatusBadge.capture();
    const teamGeneration = teamSettingsGeneration;
    const warning = document.getElementById("session-details-warning");
    try {
      const payload = await client.details({signal: read.signal});
      if (!currentDetails() || read.signal.aborted) return;
      if (payload.observationIdentity && payload.observationIdentity !== body.dataset.sessionObservation) {
        if (codexBackend) clearCodexChatModes();
        codexReadingPosition?.cancel();
        invalidateGoalPage();
        throw new Error("Session identity changed. Reload the session.");
      }
      if (piBackend) {
        if (payload.sessionBackend !== "pi" || payload.conversationScope !== piPageScope.scope) {
          rejectedBinding = true;
          invalidatePiConversation(); updateMessageActions();
          throw new Error("Session identity changed. Reload the session.");
        }
        if (typeof payload.conversationInteractive !== "boolean" || typeof payload.conversationHeld !== "boolean") {
          throw new Error("Session identity changed. Reload the session.");
        }
        if (Array.isArray(payload.readyMembers) && selectedMember && selectedMember !== "lead" && !payload.readyMembers.includes(selectedMember)) {
          rejectedBinding = true;
          invalidatePiConversation(); updateMessageActions();
          throw new Error("Session identity changed. Reload the session.");
        }
        const changed = interactive !== payload.conversationInteractive || executionHeld !== payload.conversationHeld;
        interactive = payload.conversationInteractive; executionHeld = payload.conversationHeld;
        updateMessageActions();
        if (changed) restartConversationSync();
      }
      if (lifecycle.reconcileCompletedArchive(payload)) return;
      lifecycle.refreshTarget(payload.currentTarget);
      if (codexBackend) {
        const membersKnown = Array.isArray(payload.readyMembers);
        if (selectedMember && membersKnown && !payload.readyMembers.includes(selectedMember)) {
          setCodexMemberReady(false);
          codexReadingPosition?.cancel();
          const target = new URL(location.href);
          target.searchParams.delete("member");
          target.hash = "codex";
          location.replace(target.href);
          return;
        }
        setCodexMemberReady(membersKnown);
        if (!selectedMember || membersKnown) applyRecoveryStatus(payload.recovery, payload.interactive, badgeRead);
      }
      if (typeof payload.clustersHTML === "string" && payload.clustersHTML !== lastClustersHTML) {
        const clusters = document.getElementById("clusters");
        const selected = Array.from(clusters.querySelectorAll("[data-cluster]")).map(card => [card.dataset.cluster, card.querySelector('[data-cluster-service-tab][aria-selected="true"]')?.dataset.clusterServiceTab]);
        clusters.innerHTML = payload.clustersHTML;
        lastClustersHTML = payload.clustersHTML;
        for (const [kind, service] of selected) {
          const card = Array.from(clusters.querySelectorAll("[data-cluster]")).find(card => card.dataset.cluster === kind);
          Array.from(card?.querySelectorAll("[data-cluster-service-tab]") || []).find(tab => tab.dataset.clusterServiceTab === service)?.click();
        }
        applyClusterControls();
      }
      applyCount("clusters", payload.clusterCountSnapshot);
      if (payload.servicesKnown === true && typeof payload.servicesHTML === "string") {
        const services = document.getElementById("services");
        if (services && payload.servicesHTML !== lastServicesHTML) {
          const historyOpen = services.querySelector(".service-history")?.open || false;
          services.innerHTML = payload.servicesHTML;
          const history = services.querySelector(".service-history");
          if (history) history.open = historyOpen;
          lastServicesHTML = payload.servicesHTML;
        }
      }
      applyCount("services", payload.servicesKnown === true ? payload.serviceCountSnapshot : null);
      const serviceWarning = document.querySelector("[data-service-refresh-warning]");
      if (serviceWarning && typeof payload.servicesKnown === "boolean") {
        serviceWarning.hidden = payload.servicesKnown;
        serviceWarning.textContent = payload.servicesKnown ? "" : "Service status could not be refreshed. Any displayed status may be out of date.";
      }
      if (payload.repositoriesHTML !== lastRepositoriesHTML) {
        const repositories = document.getElementById("repositories");
        if (repositoryReviewLoading) await repositoryReviewLoading;
        if (!currentDetails() || read.signal.aborted) return;
        if (repositoryReview) {
          repositoryReview.updateHTML(payload.repositoriesHTML);
        } else {
          const previousTop = repositories.scrollTop;
          repositories.innerHTML = payload.repositoriesHTML;
          repositories.scrollTop = previousTop;
        }
        lastRepositoriesHTML = payload.repositoriesHTML;
      }
      if (codexMemberReady && teamGeneration === teamSettingsGeneration && typeof payload.teamHTML === "string" && payload.teamHTML !== lastTeamHTML) {
        const teamStatus = document.getElementById("team-member-status");
        const editingTeam = teamStatus?.querySelector('[data-direct-team-form]:not([data-action="add"]):focus-within, [data-direct-team-form]:not([data-action="add"])[data-team-dirty], [data-direct-team-form]:not([data-action="add"])[data-team-submitting]');
        if (teamStatus && !editingTeam) {
          const removedOpen = teamStatus.querySelector(".removed-members")?.open || false;
          const addForm = teamStatus.querySelector('[data-direct-team-form][data-action="add"]');
          teamStatus.innerHTML = payload.teamHTML;
          monitorView?.selectionChanged();
          if (addForm) teamStatus.querySelector('[data-direct-team-form][data-action="add"]')?.replaceWith(addForm);
          lastTeamHTML = payload.teamHTML;
          applyTeamCount(payload.teamCount);
          const removed = teamStatus.querySelector(".removed-members");
          if (removed) removed.open = removedOpen;
          bindModelSelects(teamStatus);
          void loadModels(teamStatus);
          void refreshTeamLeadSettings();
        }
      }
      if (codexMemberReady && payload.teamHTML === lastTeamHTML && teamGeneration === teamSettingsGeneration) applyTeamCount(payload.teamCount);
      if (Array.isArray(payload.readyMembers)) {
        const selector = document.getElementById("codex-member");
        if (selector) {
          const addresses = ["lead", ...payload.readyMembers];
          if (JSON.stringify([...selector.options].map((option) => option.value)) !== JSON.stringify(addresses)) {
            selector.replaceChildren(...addresses.map((address) => new Option(address, address)));
            selector.value = selectedMember || "lead";
            updateTeamWork();
            void refreshTeamStats();
          }
        }
      }
      updateRailCount(document, "repositories", "Repositories", {known: true, value: payload.repositoryCount});
      detailsNotice.success();
    } catch (error) {
      if (!read.isCurrent()) return;
      if (piBackend && !rejectedBinding && (bindingEpoch !== piPageScope.epoch || !piPageScope.current())) return;
      if (codexBackend) {
        setCodexMemberReady(false);
        threadStatusBadge.recovery(badgeRead, null);
      }
      applyCount("clusters", null);
      applyCount("services", null);
      applyTeamCount(null);
      detailsNotice.failure(read.error(error));
    } finally {
      read.finish();
      if (detailsRead !== read || !currentDetails()) return;
      detailsRead = null;
      if (!pageReads.paused) detailsTimer = setTimeout(refreshSessionDetails, refreshPolicy.detailsMs);
    }
  };
  const suspendPageReads = (leaving = false) => {
    codexReadingPosition?.flush();
    dispatchReadReady = false;
    setCodexMemberReady(false);
    pauseCodexGoal();
    pageLeaving ||= leaving;
    if (leaving && codexBackend) clearCodexChatModes();
    pageReads.pause(); pauseFiles(); clearTimeout(detailsTimer); detailsTimer = null;
    pauseConversationReads();
    teamStatsReceivedAt = 0;
    repositoryReview?.suspend(); monitorView?.suspend(); pauseTiming();
  };
  const resumePageReads = () => {
    if (document.hidden || pageLeaving) return;
    const wasPaused = pageReads.paused;
    pageReads.resume(); resumeFiles();
    monitorView?.resume();
    if (wasPaused) resumeConversationReads();
    if (wasPaused) { resumeTiming(); repositoryReview?.resume(); }
    resumeHistory();
    void refreshSessionDetails();
    void refreshTeamStats();
  };
  // Firefox can reject old-document fetches before pagehide. Stop these reads
  // as soon as ordinary document navigation starts.
  document.addEventListener("click", event => {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const anchor = event.target.closest?.("a[href]");
    if (!anchor || anchor.hasAttribute("download") || anchor.target && anchor.target !== "_self") return;
    const destination = new URL(anchor.href, location.href);
    if (["http:", "https:"].includes(destination.protocol) &&
        (destination.origin !== location.origin || destination.pathname !== location.pathname || destination.search !== location.search)) suspendPageReads(true);
  });
  addEventListener("beforeunload", () => suspendPageReads(true));
  addEventListener("pagehide", () => suspendPageReads(true));
  addEventListener("pageshow", () => { pageLeaving = false; resumePageReads(); });
  sessionTabs.forEach(tab => tab.addEventListener("click", refreshSessionDetails));
  let teamStatsRead = null;
  let teamStatsPayload = null, teamStatsReceivedAt = 0, teamStatsFailed = false;
  let updateTeamWork = () => {};
  const refreshTeamStats = async () => {
    const panel = document.getElementById("team");
    if (!panel || !codexBackend && !piBackend) return;
    const visibleTeam = panel?.classList.contains("active");
    const hasMembers = document.querySelector('#codex-member option:not([value="lead"])');
    if (!slug || document.hidden || pageReads.paused || teamStatsRead?.isCurrent() ||
        !visibleTeam && (!interactive || executionHeld || !hasMembers)) return;
    const read = pageReads.begin();
    teamStatsRead = read;
    const bindingEpoch = piPageScope.epoch;
    const currentStats = () => read.isCurrent() && (!piBackend || bindingEpoch === piPageScope.epoch && piPageScope.current());
    try {
      const payload = await (piBackend ? createRequest(piPageScope.fetch) : request)(
        `/api/sessions/${encodeURIComponent(slug)}/team-stats`, {signal: read.signal,
          ...(piBackend ? {headers: {"X-Workspace-Pi-Generation": document.querySelector(
            `[data-team-settings="${selectedMember || "lead"}"]`)?.dataset.generation || ""}} : {})});
      if (!currentStats() || read.signal.aborted) return;
      teamStatsPayload = payload; teamStatsReceivedAt = Date.now(); teamStatsFailed = false;
      const rows = new Map((payload.members || []).map(row => [row.address, row]));
      panel.querySelectorAll("[data-team-stats]").forEach(element => {
        let row = rows.get(element.dataset.teamStats) || {state: "unavailable"};
        const expectedThread = element.querySelector(".team-thread code")?.title;
        if (row.snapshot && expectedThread && row.snapshot.threadId !== expectedThread) {
          row = {state: "unavailable", error: "Conversation changed. Reload the session."};
        }
        renderTeamActivityRow(element, row);
      });
      if (codexBackend) void refreshTeamLeadSettings();
    } catch (_) {
      if (currentStats()) {
        teamStatsFailed = true;
        panel?.querySelectorAll('[data-team-metric="activity"]').forEach(cell => { cell.textContent = "Update unavailable"; });
      }
    } finally { read.finish(); if (teamStatsRead === read && currentStats()) { teamStatsRead = null; updateTeamWork(); } }
  };
  document.querySelector('[data-session-tab="team"]')?.addEventListener("click", () => { void refreshTeamStats(); });
  setInterval(() => { void refreshTeamStats(); }, 5000);
  void refreshTeamStats();

  addEventListener("focus", resumePageReads);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) suspendPageReads(); else resumePageReads();
  });
  const lifecycle = mountSessionLifecycle({body, client, pageReads, pageLeaving: () => pageLeaving,
    loadAutoArchive, autoArchiveState: () => lastAutoArchive});
  if (document.hidden) suspendPageReads(); else void refreshSessionDetails();

  const transcript = document.getElementById("transcript");
  const transcriptEntriesRoot = document.getElementById("transcript-entries");
  const pending = document.getElementById("pending");
  if (!transcript || !transcriptEntriesRoot) return;

  const composerView = document.getElementById("message-form") ? createComposerView(
    document.getElementById("plan-actions"), document.getElementById("message-form"), pending,
  ) : null;
  const stopFeedback = document.getElementById("message-stop-status");
  let stopNotice = null;
  const showStopFeedback = (message, failed = false) => renderComposerStatus(stopFeedback, message, failed);
  let sync = null;
  let transcriptInitialized = false;
  const pagingHelpersAvailable = hasTranscriptPagingHelpers(conversationAssets);
  const nativeTranscriptKey = conversationAssets.transcriptEntryKey || legacyTranscriptEntryKey;
  const transcriptDisplayKey = piBackend ? (entry, index, entries) => piTranscriptEntryKey(entry, index, entries, nativeTranscriptKey) : nativeTranscriptKey;
  const transcriptHistory = pagingHelpersAvailable ? conversationAssets.createTranscriptHistory({keyFor: transcriptDisplayKey}) : null;
  let pagingUnavailable = !pagingHelpersAvailable;
  let historyRead = null, historyRetryTimer = null, historyError = "", historyFailure = null;
  let metadataRetryTimer = null, metadataRetryDelay = refreshPolicy.retryInitialMs;
  let latestThreadPayload = null;
  let daybreakThread = "", currentDaybreak;
  let transcriptFilter = "messages";
  let transcriptEntries = [];
  let sessionCommunicationMessages = [];
  let piPlanProposals = [];
  let refreshPiPlanDisplay = () => {};
  const displayedTranscriptRows = rows => mergeSessionCommunicationRows(
    piBackend ? mergePiPlanRows([...rows, ...piLiveEntries.map(entry => ({entry, key: transcriptDisplayKey(entry)}))], piPlanProposals, transcriptDisplayKey) : rows,
    sessionCommunicationMessages, currentThreadId, piBackend && body.dataset.selectedMember === "lead" ? currentThreadId : body.dataset.rootThreadId, transcriptDisplayKey);
  const updatePiPlanConversation = () => {
    if (!piBackend) return;
    const joined = mergePiPlanRows(transcriptEntries.map(entry => ({entry})), piPlanProposals);
    piWorkflows?.updateConversation({latestTurnId: latestThreadPayload?.latestTurnId || "", status: latestThreadPayload?.status || "",
      planIds: joined.filter(row => row.entry.piPlanId && row.entry.turnId === latestThreadPayload?.latestTurnId).map(row => row.entry.piPlanId),
      ready: interactive && !executionHeld && composerReady && piPageScope.current() && !messageDispatchInFlight && !liveSettingsSaving && !planImplementationInFlight});
  };
  let optionalQuestionStorage;
  try { optionalQuestionStorage = globalThis.localStorage; } catch (_) {}
  const optionalQuestionPanel = document.getElementById("optional-questions");
  const optionalQuestions = codexBackend ? conversationAssets.createAsyncQuestions?.({
    storage: optionalQuestionStorage, namespace: `/codex/${conversationID}`,
    maxMessageBytes: Number(document.querySelector("#message-form textarea")?.getAttribute("maxlength")) || undefined,
    canSend: () => codexMemberReady && interactive && !executionHeld && !liveSettingsSaving,
    send: async ({threadId, message, id, retry}) => {
      if (threadId !== currentThreadId) throw new Error("The conversation changed. Refresh before answering.");
      const receipt = await client.message(message, id, retry);
      scheduleRefresh(0); return receipt;
    },
    acknowledge: entries => client.acknowledgeMessages(entries),
    onChange: () => { if (optionalQuestionPanel) optionalQuestions.renderPinned(optionalQuestionPanel); },
    onPanelEmpty: () => document.getElementById("message-form")?.elements.message.focus({preventScroll: true}),
  }) : null;
  const mountPageWorkflows = () => {
    if (piWorkflows || !piBackend || !piPageScope.current()) return;
    const roots = {questions: optionalQuestionPanel, plan: document.getElementById("plan-actions"),
      mode: document.getElementById("codex-mode"), modeStatus: document.getElementById("codex-mode-status")};
    piWorkflows = createPiWorkflowPage({body, roots, fetchRequest: piPageScope.fetch, pageScope: piPageScope,
      storage: optionalQuestionStorage, createQuestionCard: conversationAssets.createQuestionCard,
      onChange: ({decisionVisible = false, proposals = [], selectionConfirmed = null, selectionPending = false} = {}) => {
        if (selectionPending) invalidatePortalDeliveryConfirmation();
        if (selectionConfirmed) void rearmPortalDeliverySelection(selectionConfirmed);
        const changed = JSON.stringify(piPlanProposals) !== JSON.stringify(proposals);
        piPlanProposals = proposals;
        composerView?.setPlanVisible(decisionVisible);
        if (changed) refreshPiPlanDisplay();
        updatePiPlanConversation();
      }});
    void piWorkflows.refresh();
  };
  mountPageWorkflows();
  addEventListener("pagehide", () => { invalidatePiConversation(); piWorkflows?.destroy(); piWorkflows = null; });
  addEventListener("pageshow", mountPageWorkflows);
  const transcriptViews = new Map(["all", "messages", "team", "sessions", "activity"].map((filter) => [filter, {
    disclosures: new Map(), follow: true, unread: false, initialized: false, scrollTop: 0,
  }]));
  let planRenderGeneration = 0;
  const recordSettingsWrite = () => {
    ++settingsWriteGeneration;
    ++planRenderGeneration;
    if (codexBackend) composerView.setPlanVisible(false);
  };
  let dismissedPlanIdentity = "";
  let planImplementationInFlight = false;
  const pendingMessages = new Map();
  const receiptEnquiries = new Set();
  let codexReceiptCheck = null;
  let checkCodexRecovery = () => {}, pauseCodexRecovery = () => {}, resetCodexRecovery = () => {};
  let pendingCodexRecovery = () => null, matchesCodexRecoveryReceipt = () => false, codexRecoveryStopped = () => false;
  const checkingLegacyCodexReceipt = id => codexReceiptCheck?.threadID === currentThreadId && codexReceiptCheck?.id === id;
  const checkingCodexReceipt = id => checkingLegacyCodexReceipt(id) || pendingCodexRecovery()?.id === id;
  const clearCodexReceiptCheck = () => {
    if (!codexReceiptCheck) return;
    clearTimeout(codexReceiptCheck.refresh);
    clearTimeout(codexReceiptCheck.expiry);
    codexReceiptCheck = null;
  };
  const canScheduleLegacyDeliveryRetry = entry => entry?.state === "unsent" && entry.retryable === true && !entry.dropped &&
    !(codexBackend && isOwnerBoundCodexSend(entry));
  let deliveryRetries = null;
  const inFlightMessageIDs = new Set();
  const requestInputDrafts = new Map(), promptStatuses = new Map(), respondingPrompts = new Set(), answeredOffers = new Set();
  let currentPrompts = [];
  const renderConversationWork = mountConversationWork(document);
  const codexTab = document.getElementById("session-tab-codex");
  const codexWaitingIndicator = document.getElementById("codex-waiting-indicator");
  let activitySnapshot = null;
  let activityAvailable = false;
  let activityReadFailed = false, transcriptReadFailed = false;
  let activityRequestMs = Infinity;
  let completionRefreshMarker = "", transcriptDisplayBinding = "", activityReadBinding = "";
  const activityDisplayBinding = () => JSON.stringify([body.dataset.sessionBackend, conversationID, selectedMember, piPageScope.scope, currentThreadId]);
  const activityPresentationState = createActivityPresentation();
  let transcriptActivityRead = null;
  const activityTransition = {key: "", revision: 0};
  const activityBackendLabel = piBackend ? "Pi" : "Codex";
  const timingClock = createTimingClock();
  let activityRead = null;
  let activityTimer = null, lastActivityReadAt = -Infinity;
  const activityFreshnessBudget = () => activitySnapshot?.currentState === "idle" ? refreshPolicy.activityIdleFreshMs : refreshPolicy.activityActiveFreshMs;

  let sendAttemptStorage = null;
  if (codexBackend) try { sendAttemptStorage = globalThis.sessionStorage; } catch (_error) {}
  let requestInputDraftStorage = null;
  if (codexBackend) try { requestInputDraftStorage = globalThis.sessionStorage; } catch (_error) {}

  const actionablePrompts = () => currentPrompts.filter(entry => !answeredOffers.has(entry.token));
  const otherTeamWork = () => {
    const addresses = new Set([...document.querySelectorAll("#codex-member option")].map(option => option.value));
    const view = teamWorkPresentation((teamStatsPayload?.members || []).filter(row => addresses.has(row.address)), selectedMember || "lead");
    const stale = view.stale || teamStatsFailed || !teamStatsReceivedAt || Date.now() - teamStatsReceivedAt > 15_000;
    return {...view, stale, present: interactive && !executionHeld && view.members.length > 0};
  };
  const currentActivityDisplay = () => projectActivityDisplay({threadId: currentThreadId,
    transcript: latestThreadPayload, activity: activitySnapshot,
    verifiedIdle: threadStatusBadge.isVerifiedIdle(currentThreadId),
    current: !pageReads.paused && transcriptDisplayBinding === activityDisplayBinding() && activityReadBinding === activityDisplayBinding() && (!piBackend || piPageScope.current()),
    activityFailed: activityReadFailed, transcriptFailed: transcriptReadFailed,
    timing: timingClock.view(activityFreshnessBudget()), requestMs: activityRequestMs, budgetMs: activityFreshnessBudget()});
  const updateCodexWaitingIndicator = (display = currentActivityDisplay()) => {
    const snapshot = display.snapshot, state = snapshot.currentState;
    const blockingRequest = actionablePrompts().some((entry) => entry.isBlocking);
    const team = display.available ? otherTeamWork() : {};
    const waiting = display.available && interactive && Boolean(snapshot.stateSinceMs) &&
      ((state === "idle" && !display.active && !team.present) || (state === "waiting" && blockingRequest));
    codexTab?.classList.toggle("waiting", waiting);
    if (codexWaitingIndicator) codexWaitingIndicator.hidden = !waiting;
    const text = activityStatusPresentation(snapshot, display.active, team, activityBackendLabel).detail;
    const label = text ? text.startsWith(activityBackendLabel) ? text : `${activityBackendLabel}: ${text}` : activityBackendLabel;
    codexTab?.setAttribute("aria-label", label);
    codexTab?.setAttribute("title", label);
  };
  const updateCodexWork = (completed = false) => {
    if (!renderConversationWork) return;
    const timing = timingClock.view(activityFreshnessBudget()), display = currentActivityDisplay();
    if (display.completion) {
      const key = JSON.stringify([activityDisplayBinding(), ...display.completion]);
      if (completionRefreshMarker !== key) { completionRefreshMarker = key; sync?.scheduleRefresh(0); }
    }
    const team = display.available ? otherTeamWork() : {};
    const state = display.snapshot.currentState;
    const peerStatus = team.present && (state === "waiting" || state === "idle" && !display.active);
    const status = activityStatusPresentation(display.snapshot, display.active, team, activityBackendLabel);
    const binding = activityDisplayBinding(), valid = !piBackend || piPageScope.current();
    const snapshot = valid && activityReadBinding === binding ? activitySnapshot : null;
    const view = snapshot ? activityPresentation(snapshot, display.available && interactive ? timing.elapsed : 0) : null;
    const elapsed = !display.available ? "Timing update unavailable" : state === "idle" ?
      view.openWait ? `${view.openWait} idle` : "Timing unavailable" : state === "waiting" ?
        view.openWait ? `${view.openWait} waiting` : "Timing unavailable" : view.turnElapsed ? `${view.turnElapsed} this turn` : "";
    const duration = view ? formatActivityDuration(snapshot, view, !display.available) : "Timing unavailable";
    const pending = pageReads.paused || Boolean(activityRead?.isCurrent() && activityRead.displayBinding === binding) ||
      Boolean(transcriptActivityRead && !transcriptActivityRead.signal.aborted && transcriptActivityRead.binding === binding);
    // A completed contradictory feed is not a refresh. Ignore only the paused
    // clock here; fresh authority still comes exclusively from display above.
    const havePair = completed && activitySnapshot && latestThreadPayload && activityReadBinding === binding && transcriptDisplayBinding === binding;
    const coherent = !completed || !havePair || projectActivityDisplay({threadId: currentThreadId,
      transcript: latestThreadPayload, activity: activitySnapshot,
      verifiedIdle: threadStatusBadge.isVerifiedIdle(currentThreadId),
      current: valid && transcriptDisplayBinding === binding && activityReadBinding === binding,
      activityFailed: activityReadFailed, transcriptFailed: transcriptReadFailed,
      timing: {stale: false, elapsed: 0}, requestMs: activityRequestMs, budgetMs: activityFreshnessBudget()}).available;
    const shown = activityPresentationState({binding, valid, pending, paused: pageReads.paused, incompatible: !coherent,
      unavailable: activityReadFailed || transcriptReadFailed, available: display.available,
      value: {status, peerStatus: Boolean(peerStatus),
        hidden: display.available && !display.active && !(state === "idle" && interactive && display.snapshot.stateSinceMs) && !peerStatus,
        counts: display.available && display.active ? view.counts : "", elapsed, duration,
        durationTitle: snapshot?.coverageReason || "Waiting includes blocking requests, sleep and team waits. Idle is time between turns. Unobserved turn time stays unclassified."}});
    const detail = shown.loading ? "Loading activity…" : shown.refreshing ? "Refreshing activity…" : shown.value.status.detail;
    renderConversationWork({
      status: {label: shown.loading ? "Loading activity…" : shown.value.status.label, detail},
      count: shown.loading ? "" : shown.value.counts,
      time: shown.loading ? "Loading timing…" : shown.value.elapsed,
      total: shown.loading ? "Loading timing…" : shown.value.duration,
      totalTitle: shown.value.durationTitle,
      hidden: !shown.loading && shown.value.hidden, refreshing: shown.refreshing,
      teamWork: shown.value.peerStatus, waiting: display.available && state === "waiting",
    });
    updateCodexWaitingIndicator(display);
  };
  updateTeamWork = () => updateCodexWork();
  const scheduleActivity = (delay) => {
    if (activityTimer !== null) clearTimeout(activityTimer);
    activityTimer = null;
    if (document.hidden || pageReads.paused || !interactive && activitySnapshot) return;
    activityTimer = setTimeout(() => { activityTimer = null; void refreshActivity(); }, delay);
  };
  const refreshActivity = (force = false) => {
    // A verified idle recovery hold blocks execution, but history timing reads
    // use the cold activity endpoint and do not resume the native thread.
    if (executionHeld && recoveryState !== "idle" || document.hidden || pageReads.paused) return Promise.resolve();
    if (!client.activity) {
      activityAvailable = false; activityReadFailed = true; timingClock.failed(); updateCodexWork();
      return Promise.resolve();
    }
    if (!interactive && activitySnapshot) return Promise.resolve();
    if (activityRead?.isCurrent() && activityRead.displayBinding === activityDisplayBinding()) return activityRead.promise;
    const interval = () => currentActivityDisplay().available && activitySnapshot?.currentState === "idle" && latestThreadPayload?.status !== "active" ?
      refreshPolicy.activityIdleMs : refreshPolicy.activityActiveMs;
    const elapsed = Date.now() - lastActivityReadAt;
    if (!force && elapsed < interval()) {
      scheduleActivity(interval() - elapsed);
      return Promise.resolve();
    }
    lastActivityReadAt = Date.now();
    const read = pageReads.begin(), requestStartedAt = Date.now(), displayBinding = activityDisplayBinding();
    const bindingEpoch = piPageScope.epoch;
    const currentActivity = () => read.isCurrent() && displayBinding === activityDisplayBinding() &&
      (!piBackend || bindingEpoch === piPageScope.epoch && piPageScope.current());
    read.displayBinding = displayBinding;
    read.transitionRevision = activityTransition.revision;
    activityRead = read;
    let abortRead;
    const aborted = new Promise((_, reject) => {
      abortRead = () => reject(read.signal.reason);
      read.signal.addEventListener("abort", abortRead, {once: true});
    });
    read.promise = Promise.race([client.activity({signal: read.signal}), aborted]).then(snapshot => {
      if (!currentActivity() || read.signal.aborted) return;
      if (snapshot?.threadId !== currentThreadId) throw new Error("Activity update unavailable.");
      activityRequestMs = Math.max(0, Date.now() - requestStartedAt);
      activityReadBinding = displayBinding;
      activitySnapshot = snapshot; activityAvailable = true; activityReadFailed = false; timingClock.received();
    }).catch(() => { if (currentActivity()) { activityAvailable = false; activityReadFailed = true; timingClock.failed(); } }).finally(() => {
      read.signal.removeEventListener("abort", abortRead);
      read.finish(); if (activityRead !== read) return;
      activityRead = null;
      if (!currentActivity()) return;
      if (!pageReads.paused) updateCodexWork(true);
      // Joining a read begun before the newest transcript cannot satisfy its
      // transition. Coalesce changes into one follow-up; failures retain the
      // ordinary retry cadence and their unavailable presentation.
      if (!activityReadFailed && read.transitionRevision !== activityTransition.revision) void refreshActivity(true);
      else scheduleActivity(interval());
    });
    updateCodexWork();
    return read.promise;
  };
  const refreshActivityForTranscript = () => {
    const key = JSON.stringify([activityDisplayBinding(), latestThreadPayload?.threadId,
      latestThreadPayload?.latestTurnId, latestThreadPayload?.status]);
    if (key === activityTransition.key) return;
    activityTransition.key = key;
    ++activityTransition.revision;
    void refreshActivity(true);
  };
  pauseTiming = () => { timingClock.pause(); updateCodexWork(); clearTimeout(activityTimer); activityTimer = null; };
  resumeTiming = () => { timingClock.resume(); void refreshActivity(true); updateCodexWork(); };
  if (pageReads.paused) pauseTiming();
  setInterval(() => { if (!document.hidden && !pageReads.paused) updateCodexWork(); }, 1000);
  addEventListener("focus", () => { void refreshActivity(true); });

  const loadMessageReceipts = () => {
    if (!currentThreadId || pendingMessages.size) return;
    const entries = loadSendAttempts(sendAttemptStorage, slug, currentThreadId);
    if (!entries) return;
    for (const entry of entries) {
      pendingMessages.set(entry.id, {...entry, state: piBackend && isTerminalPiSend(entry) ? "failed" : entry.state || "unknown"});
      if (codexBackend && canScheduleLegacyDeliveryRetry(entry)) deliveryRetries?.schedule(entry.id, {code: "message_not_sent", notSent: true, retryable: true});
    }
    if (messageDispatcher?.threadID === currentThreadId) {
      for (const entry of messageDispatcher.entries) pendingMessages.set(entry.id, entry);
    }
  };

  const renderMessageReceipts = () => {
    if (client.isCurrentConversation && !client.isCurrentConversation()) return;
    const container = document.getElementById("message-receipts");
    if (!container) return;
    const copyReceipts = loadSendAttempts(sendAttemptStorage, slug, currentThreadId);
    const copyTargets = new Set((copyReceipts || []).map(entry => entry.replacementId).filter(Boolean));
    const codexRecoveryID = pendingCodexRecovery()?.id;
    const editing = document.activeElement?.dataset?.failedMessageId;
    const selection = editing ? [document.activeElement.selectionStart, document.activeElement.selectionEnd] : null;
    container.replaceChildren();
    for (const entry of pendingMessages.values()) {
      const cleanup = messageDispatcher?.isConfirmed(entry.id) && messageDispatcher.entries.some(candidate => candidate.id === entry.id);
      const heldUnknown = entry.state === "unknown" && messageDispatcher?.entries.some(candidate => candidate.id === entry.id);
      const checkingCodex = entry.state === "unknown" ? entry.id === codexRecoveryID || checkingLegacyCodexReceipt(entry.id) :
        entry.id === codexRecoveryID && isCodexLookupOnly(entry);
      const label = cleanup ? "Sent; delivery status could not be saved." :
        checkingCodex && codexRecoveryStopped(entry.id) ? "Delivery couldn’t be verified." :
        messageReceiptLabel({...entry, ...(heldUnknown ? {dismissed: false} : {}), checkingDelivery: checkingCodex || receiptEnquiries.has(entry.id)}, sendAttemptStorage?.conversationScope ? "pi" : "codex");
      if (!label) continue;
      const item = messageReceiptRow(document, entry.state, label, entry.message);
      if (codexBackend && !entry.context) {
        const mode = document.createElement("div");
        appendMessageModes(document, mode, messageModeText(codexRequestedMode(entry),
          ["accepted", "observed"].includes(entry.state) ? entry.confirmedMode : undefined));
        item.append(mode);
      }
      const description = cleanup ? "" : messageReceiptDescription(entry);
      if (description) {
        const detail = document.createElement("p");
        detail.className = "muted"; detail.textContent = description;
        item.append(detail);
      }
      let failedDraft = null;
      if (entry.state === "failed") {
        failedDraft = document.createElement("textarea");
        failedDraft.rows = 2;
        failedDraft.dataset.failedMessageId = entry.id;
        failedDraft.setAttribute("aria-label", "Edit unsent message");
        failedDraft.value = failedMessageDrafts.get(entry.id) ?? entry.message;
        failedDraft.addEventListener("input", () => failedMessageDrafts.set(entry.id, failedDraft.value));
        item.append(failedDraft);
      }
      if (!(entry.context || "") && entry.state !== "sending" && !checkingLegacyCodexReceipt(entry.id)) {
        const actions = document.createElement("div");
        actions.className = "message-receipt-actions";
        if (cleanup || !checkingCodex && ["unknown", "unsent", "waiting", "failed", "pending"].includes(entry.state) &&
            !(entry.piNativePending && entry.state === "pending") && !(codexBackend && isTerminalCodexSend(entry))) {
          const retry = document.createElement("button");
          retry.type = "button";
          retry.className = "quiet";
          retry.textContent = cleanup ? "Retry saving" : entry.piNativePending ? "Check delivery" : entry.state === "waiting" ? "Resume sending" : entry.state === "failed" ? entry.queueRefused ? "Send directly" : piBackend && isTerminalPiSend(entry) ? "Send as new message" : "Retry unsent" : "Retry original";
          const first = messageDispatcher?.entries[0];
          retry.disabled = (entry.queueRefused && threadActive) || !canSubmitExplicitInput() || !piAttemptReady(entry) || liveSettingsSaving || messageDispatchInFlight || planImplementationInFlight || inFlightMessageIDs.has(entry.id) || receiptEnquiries.has(entry.id) ||
            Boolean(first && first.id !== entry.id && messageDispatcher.entries.some(candidate => candidate.id === entry.id));
          retry.addEventListener("click", () => {
            if (failedDraft) retryFailedMessage?.(entry.id, failedDraft.value);
            else void retryMessageReceipt(entry.id);
          });
          actions.append(retry);
          if (entry.state === "unknown" && !entry.piNativePending && entry.action !== "queue" && copyReceipts !== null && !copyTargets.has(entry.id) && (!entry.replacementId ||
              !messageDispatcher?.entries.some(candidate => candidate.id === entry.replacementId) &&
              !pendingMessages.get(entry.replacementId)?.dropped && !["accepted", "observed", "failed"].includes(pendingMessages.get(entry.replacementId)?.state))) {
            const resend = document.createElement("button");
            resend.type = "button"; resend.className = "quiet";
            resend.textContent = "Send another copy…"; resend.disabled = retry.disabled || executionHeld;
            resend.addEventListener("click", () => { void resendMessageReceipt(entry.id); });
            actions.append(resend);
          }
          if (failedDraft) {
            const replace = document.createElement("button");
            replace.type = "button"; replace.className = "quiet"; replace.textContent = "Replace unsent with draft";
            replace.disabled = retry.disabled || !composerUploadReady;
            replace.addEventListener("click", () => replaceFailedWithDraft?.(entry.id));
            actions.append(replace);
            const discard = document.createElement("button");
            discard.type = "button"; discard.className = "quiet"; discard.textContent = "Discard unsent";
            discard.disabled = retry.disabled;
            discard.addEventListener("click", () => discardFailedMessage?.(entry.id));
            if (entry.action === "queue") actions.append(discard);
            const guidance = document.createElement("p");
            guidance.className = "muted";
            guidance.textContent = "To change attachments, update the draft below, then choose Replace unsent with draft.";
            item.append(guidance);
          }
        }
        if (!cleanup && !entry.piNativePending && entry.action !== "queue" && ["waiting", "failed", "unsent", "unknown"].includes(entry.state)) {
          const drop = document.createElement("button");
          drop.type = "button"; drop.className = "quiet"; drop.textContent = "Drop message";
          drop.disabled = messageDispatchInFlight || messageDispatcher?.active || inFlightMessageIDs.has(entry.id);
          drop.addEventListener("click", () => dropPendingMessage?.(entry.id));
          actions.append(drop);
        }
        const dismiss = document.createElement("button");
        dismiss.type = "button";
        dismiss.className = "message-receipt-close";
        dismiss.textContent = "×";
        dismiss.setAttribute("aria-label", "Dismiss message");
        dismiss.title = "Dismiss message";
        dismiss.disabled = inFlightMessageIDs.has(entry.id) || receiptEnquiries.has(entry.id);
        dismiss.addEventListener("click", () => {
          const current = pendingMessages.get(entry.id);
          if (!current || inFlightMessageIDs.has(entry.id) || receiptEnquiries.has(entry.id)) return;
          const dismissed = {...current, dismissed: true};
          if (!storeSendAttempt(sendAttemptStorage, slug, currentThreadId, dismissed)) {
            alert("The warning could not be dismissed because browser storage is unavailable.");
            return;
          }
          pendingMessages.set(entry.id, dismissed);
          renderMessageReceipts();
        });
        if (!entry.piNativePending && !heldUnknown && !messageDispatcher?.entries.some(candidate => candidate.id === entry.id)) item.append(dismiss);
        if (actions.childElementCount) item.append(actions);
      }
      container.append(item);
    }
    container.hidden = container.childElementCount === 0;
    if (editing) {
      const field = [...container.querySelectorAll("[data-failed-message-id]")].find(element => element.dataset.failedMessageId === editing);
      field?.focus({preventScroll: true});
      if (field && selection) field.setSelectionRange(...selection);
    }
  };
  loadMessageReceipts();
  renderMessageReceipts();

  const acknowledgeTranscriptMessages = createTranscriptAcknowledgementScheduler(async () => {
    if (!codexBackend) return; // Pi retains its native receipt; observation alone retires the card.
    const threadID = currentThreadId;
    const attempts = loadSendAttempts(sendAttemptStorage, slug, threadID);
    if (!attempts?.length) return;
    const key = messageDispatchStorageKey(slug, encodeURIComponent(threadID));
    // The durable order still needs the positive receipt if removing its
    // entry failed. Acknowledge only after that dependency has been cleared.
    const referenced = new Set(loadSavedMessageOrder(sendAttemptStorage, key).map(entry => entry.id));
    for (const attempt of attempts) if (attempt.replacementId) referenced.add(attempt.replacementId);
    const observedAttempts = attempts.filter((attempt) => !referenced.has(attempt.id) && pendingMessages.get(attempt.id)?.state === "observed");
    const candidates = sendAcknowledgementCandidates(transcriptEntries, observedAttempts, inFlightMessageIDs, attempts.length)
      .filter((attempt) => pendingMessages.get(attempt.id)?.transcriptDigest === attempt.transcriptDigest);
    const batch = candidates.slice(0, 100);
    if (!batch.length) return;
    const result = await client.acknowledgeMessages(batch.map((attempt) => ({
      clientUserMessageId: attempt.id, digest: attempt.transcriptDigest,
    })));
    if (threadID !== currentThreadId) return;
    // A link can be saved while acknowledgement is in flight. Retain its proof
    // until the referencing original has its own positive delivery evidence.
    const currentAttempts = loadSendAttempts(sendAttemptStorage, slug, threadID);
    if (currentAttempts === null) return {retry: true};
    const currentReferences = new Set(loadSavedMessageOrder(sendAttemptStorage, key).map(entry => entry.id));
    for (const attempt of currentAttempts) if (attempt.replacementId) currentReferences.add(attempt.replacementId);
    const acknowledged = new Set(result.acknowledgedClientUserMessageIds || []);
    let removedAll = true;
    for (const attempt of batch) {
      if (!acknowledged.has(attempt.id)) {
        removedAll = false;
        continue;
      }
      if (currentReferences.has(attempt.id)) continue;
      if (deleteSendAttempt(sendAttemptStorage, slug, threadID, attempt.id)) {
        pendingMessages.delete(attempt.id);
      } else removedAll = false;
    }
    renderMessageReceipts();
    return {again: removedAll && candidates.length > batch.length, retry: !removedAll};
  });

  const renderPlanActions = async (payload) => {
    if (piBackend) { updatePiPlanConversation(); return; }
    if (!codexBackend) return;
    const panel = document.getElementById("plan-actions");
    if (!panel) return;
    if (selectedMember) { composerView.setPlanVisible(false); return; }
    const generation = ++planRenderGeneration;
    const plan = currentCompletedPlan(payload);
    const eligibleMode = (payload.settingsGeneration ?? settingsWriteGeneration) >= settingsWriteGeneration &&
      ["plan", "default"].includes(payload.collaborationMode);
    if (!plan || payload.status === "active" || !eligibleMode || planImplementationInFlight ||
        !canSubmitExplicitInput() || recoveryWorkPending) {
      composerView.setPlanVisible(false);
      return;
    }
    // Hide an obsolete decision immediately while the new content is hashed.
    if (panel.dataset.planTurnId !== plan.turnId || panel.planText !== plan.text) {
      composerView.setPlanVisible(false);
    }
    const digest = await sha256Hex(plan.text);
    if (generation !== planRenderGeneration ||
        (payload.settingsGeneration ?? settingsWriteGeneration) < settingsWriteGeneration) return;
    const pendingImplementation = pendingPlanImplementation(pendingMessages.values(), plan.turnId, digest);
    if (payload.collaborationMode === "default" && !pendingImplementation) {
      composerView.setPlanVisible(false);
      return;
    }
    panel.dataset.planTurnId = plan.turnId;
    panel.dataset.planSha256 = digest;
    panel.planText = plan.text;
    const sameButton = document.getElementById("plan-implement-same");
    if (sameButton) sameButton.textContent = pendingImplementation ? "Check request" : "Implement here";
    composerView.setPlanVisible(
      planIdentity(plan.turnId, digest) !== dismissedPlanIdentity);
  };

  let transcriptUserScroll = false;
  let transcriptScrollTimer = null;
  let transcriptPointerDown = false;
  let scrollbarPointer = null, scrollbarFresh = false, scrollbarLastTop = 0;
  let transcriptTouchY = null;
  // A directional input can authorize one read; follow-tail's 800 ms flag cannot.
  let historyInput = null, historyInputFrame = null, historyInputTimer = null;
  let startOlderHistoryRead = () => {};
  const historyScrollTop = () => Math.max(0, transcript.scrollTop);
  const clearHistoryInput = () => {
    historyInput = null;
    if (historyInputFrame !== null) cancelAnimationFrame(historyInputFrame);
    if (historyInputTimer !== null) clearTimeout(historyInputTimer);
    historyInputFrame = null; historyInputTimer = null;
    scrollbarFresh = false;
  };
  const resetHistoryNavigation = () => {
    clearHistoryInput();
    scrollbarLastTop = historyScrollTop();
  };
  const canReadOlderHistory = () => transcriptInitialized && transcript.clientHeight > 0 &&
    !document.hidden && !pageReads.paused && !historyRead && !historyFailure && !historyError &&
    !pagingUnavailable && transcriptHistory?.hasOlder && transcriptHistory.olderCursor &&
    !transcriptHistory.gap && typeof client.threadPage === "function";
  const checkHistoryInput = (input) => {
    if (historyInput !== input) return;
    const position = historyScrollTop();
    if (!canReadOlderHistory() || position > input.startTop) { clearHistoryInput(); return; }
    if (position < input.startTop && position <= 200) {
      clearHistoryInput();
      startOlderHistoryRead();
    }
  };
  const upwardHistoryInput = () => {
    if (!canReadOlderHistory()) { clearHistoryInput(); return; }
    const position = historyScrollTop();
    clearHistoryInput();
    if (position <= 200) { startOlderHistoryRead(); return; }
    const input = {startTop: position};
    historyInput = input;
    historyInputFrame = requestAnimationFrame(() => {
      historyInputFrame = null;
      checkHistoryInput(input);
    });
    historyInputTimer = setTimeout(clearHistoryInput, 800);
  };
  const newOutput = document.getElementById("new-output");
  const transcriptReadable = () => !pageReads.paused && !document.hidden && transcript.clientHeight > 0;
  const updateNewOutput = () => {
    const view = transcriptViews.get(transcriptFilter);
    // Only a readable tail clears unread. This does not resume follow.
    if (view.unread && transcriptReadable() && shouldFollowTranscript(transcript)) view.unread = false;
    if (newOutput) newOutput.hidden = !view.unread;
  };
  const noteCodexReadingPosition = view => {
    if (!codexReadingPosition || !codexReadingProjection || !transcriptInitialized || !conversationSectionActive || !transcriptReadable()) return;
    const position = view.follow ? {tail: true} : firstReadablePosition(transcript, transcriptEntriesRoot.children,
      node => {
        const entry = transcriptNodeEntries.get(node);
        if (latestThreadPayload?.status === "active" && entry?.turnId === latestThreadPayload.latestTurnId) return null;
        return readingRowIdentity(entry, codexReadingProjection);
      });
    codexReadingPosition.note(transcriptFilter, codexReadingProjection, position);
  };
  const followTranscript = () => {
    codexReadingPosition?.abortRestore();
    resetHistoryNavigation();
    const view = transcriptViews.get(transcriptFilter);
    view.follow = true;
    view.unread = false;
    transcriptUserScroll = false;
    if (transcriptScrollTimer !== null) clearTimeout(transcriptScrollTimer);
    transcript.scrollTop = transcript.scrollHeight;
    scrollbarLastTop = historyScrollTop();
    noteCodexReadingPosition(view);
    updateNewOutput();
  };
  const beginTranscriptScroll = (pause = false) => {
    codexReadingPosition?.abortRestore();
    transcriptUserScroll = true;
    if (pause) transcriptViews.get(transcriptFilter).follow = false;
    if (transcriptScrollTimer !== null) clearTimeout(transcriptScrollTimer);
    transcriptScrollTimer = setTimeout(() => { transcriptUserScroll = false; }, 800);
  };
  transcript.tabIndex = 0;
  transcript.addEventListener("wheel", (event) => {
    const upward = event.deltaY < 0 && !event.ctrlKey;
    beginTranscriptScroll(upward);
    if (upward) upwardHistoryInput();
    else if (event.deltaY > 0) clearHistoryInput();
  }, {passive: true});
  transcript.addEventListener("touchstart", (event) => {
    clearHistoryInput();
    transcriptTouchY = event.touches.length === 1 ? event.touches[0].clientY : null;
    beginTranscriptScroll();
  }, {passive: true});
  transcript.addEventListener("touchmove", (event) => {
    const position = event.touches.length === 1 ? event.touches[0].clientY : null;
    const upward = position !== null && transcriptTouchY !== null && position > transcriptTouchY;
    beginTranscriptScroll(upward);
    if (upward) upwardHistoryInput();
    else clearHistoryInput();
    transcriptTouchY = position;
  }, {passive: true});
  transcript.addEventListener("touchcancel", () => { transcriptTouchY = null; clearHistoryInput(); });
  transcript.addEventListener("pointerdown", () => {
    transcriptPointerDown = true;
    beginTranscriptScroll();
  });
  document.addEventListener("pointerdown", (event) => {
    const bounds = transcript.getBoundingClientRect();
    scrollbarPointer = (event.pointerType === "mouse" || event.pointerType === "pen") &&
      event.clientX >= bounds.right - 22 && event.clientX <= bounds.right &&
      event.clientY >= bounds.top && event.clientY <= bounds.bottom &&
      transcript.scrollHeight > transcript.clientHeight ? event.pointerId : null;
    if (scrollbarPointer !== null) codexReadingPosition?.abortRestore();
    scrollbarLastTop = historyScrollTop();
    scrollbarFresh = scrollbarPointer !== null && Boolean(canReadOlderHistory());
  }, true);
  addEventListener("pointermove", (event) => {
    if (event.pointerId === scrollbarPointer && event.buttons && canReadOlderHistory()) scrollbarFresh = true;
  });
  const endTranscriptPointer = () => {
    transcriptPointerDown = false; scrollbarPointer = null; scrollbarFresh = false;
  };
  addEventListener("pointerup", endTranscriptPointer);
  addEventListener("pointercancel", endTranscriptPointer);
  addEventListener("blur", () => { endTranscriptPointer(); clearHistoryInput(); });
  transcript.addEventListener("keydown", (event) => {
    if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey ||
        event.target.isContentEditable || event.target.closest("input, textarea, select, button, [contenteditable]")) return;
    if (["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "].includes(event.key)) {
      const upward = ["ArrowUp", "PageUp", "Home"].includes(event.key) ||
        (event.key === " " && event.shiftKey);
      beginTranscriptScroll(upward);
      if (upward) upwardHistoryInput();
      else clearHistoryInput();
    }
  });
  newOutput?.addEventListener("click", followTranscript);
  transcript.addEventListener("scroll", () => {
    if (!transcriptReadable()) return;
    const position = historyScrollTop();
    const upwardScrollbarDrag = scrollbarPointer !== null && scrollbarFresh && position < scrollbarLastTop;
    scrollbarLastTop = position;
    const view = transcriptViews.get(transcriptFilter);
    view.follow = transcriptFollowOnScroll(view.follow, transcript, transcriptUserScroll || transcriptPointerDown);
    view.scrollTop = transcript.scrollTop;
    view.initialized = true;
    if (transcriptUserScroll || transcriptPointerDown || upwardScrollbarDrag) noteCodexReadingPosition(view);
    updateNewOutput();
    if (upwardScrollbarDrag && position <= 200 && canReadOlderHistory()) {
      clearHistoryInput();
      startOlderHistoryRead();
    } else if (historyInput) checkHistoryInput(historyInput);
  });
  transcript.addEventListener("toggle", updateNewOutput, true);
  const resizeTranscript = () => {
    resetHistoryNavigation();
    if (transcriptReadable() && transcriptViews.get(transcriptFilter).follow) transcript.scrollTop = transcript.scrollHeight;
    scrollbarLastTop = historyScrollTop();
    updateNewOutput();
  };
  const transcriptResize = new ResizeObserver(resizeTranscript);
  transcriptResize.observe(transcript);
  if (retryRoot) transcriptResize.observe(retryRoot);
  let conversationSectionActive = sessionPanels.some(panel => panel.id === "codex" && panel.classList.contains("active"));
  document.addEventListener("session-section-change", (event) => {
    const wasActive = conversationSectionActive;
    conversationSectionActive = event.detail === "codex";
    codexReadingPosition?.bind(codexReadingBinding());
    if (!conversationSectionActive) return;
    if (!wasActive) scheduleRefresh(0);
    if (!transcriptReadable()) return;
    resetHistoryNavigation();
    const view = transcriptViews.get(transcriptFilter);
    transcript.scrollTop = view.follow ? transcript.scrollHeight : view.scrollTop;
    scrollbarLastTop = historyScrollTop();
    updateNewOutput();
  });
  document.addEventListener("visibilitychange", resizeTranscript);
  addEventListener("pageshow", resizeTranscript);
  addEventListener("pagehide", resetHistoryNavigation);

  const canStopConversation = () => interactive && !executionHeld && (threadActive || activeGoal()) &&
    (codexBackend || composerReady) && (client.isCurrentConversation?.() ?? true);
  const updateMessageActions = () => {
    checkCodexRecovery();
    if (piBackend) updatePiPlanConversation();
    renderMessageReceipts();
    liveSettingsController?.render();
    const sendButton = document.getElementById("message-send");
    const queueButton = document.getElementById("message-queue");
    const inputReady = portalDeliverySupported ? portalDeliveryReady() : canSubmitExplicitInput();
    const daybreakOn = codexBackend && currentThreadId === daybreakThread && currentDaybreak === "on";
    const ready = inputReady && composerReady && composerUploadReady && !liveSettingsSaving;
    renderComposerActions(sendButton, queueButton, {
      steering: threadActive && (!piBackend || piInputDeliverySupported || portalDeliverySupported),
      sendEnabled: ready,
      queueEnabled: !daybreakOn && ready,
      queueVisible: threadActive && (portalDeliverySupported ? portalDeliveryMetadata?.deliveryModes?.includes("followUp") : !piBackend || piInputDeliverySupported),
      queueTitle: daybreakOn ? "Daybreak requires a direct send." : "",
    });
    if (queueStart) queueStart.disabled = daybreakOn || !interactive || threadActive || queueStartInFlight || liveSettingsSaving;
    composerView?.setInterruptEnabled(canStopConversation());
    const inputStatus = document.getElementById("message-input-status");
    if (inputStatus) { inputStatus.textContent = inputBlockedReason; inputStatus.hidden = !inputBlockedReason; }
  };

  const modeStatus = codexBackend ? document.getElementById("codex-mode-status") : null;
  let modeMetadataPending = false;
  const createModeNotice = () => codexBackend ? conversationAssets.createRefreshNotice({render: state => {
    if (!modeStatus) return;
    if (modeCatalogState !== "ready" || !collaborationModes.length) return;
    modeStatus.hidden = !state.loading && !state.warning;
    modeStatus.textContent = state.warning ?
      (currentMode ? "Mode could not be refreshed." : "Mode unavailable") :
      state.loading ? "Checking mode…" : "";
  }}) : null;
  let modeNotice = createModeNotice();
  const confirmMode = (mode) => {
    if (!codexBackend || !mode) return;
    currentMode = mode;
    modeMetadataPending = false;
    modeNotice.success();
  };
  const resetMode = () => {
    if (!codexBackend) return;
    currentMode = "";
    modeMetadataPending = false;
    modeNotice.destroy();
    modeNotice = createModeNotice();
    if (modeStatus) { modeStatus.hidden = true; modeStatus.textContent = ""; }
  };

  const saveCollaborationMode = async (mode) => {
    if (!codexBackend || !interactive || liveSettingsSaving || !currentMode) return;
    const controls = Array.from(document.querySelectorAll(
      "[data-codex-mode], #message-form button, #message-form input, #message-form select, #message-form textarea",
    ));
    controls.forEach((control) => { control.disabled = true; });
    try {
      const saved = await client.settings(undefined, undefined, mode);
      currentModel = saved.model;
      currentEffort = saved.reasoningEffort;
      recordSettingsWrite();
      liveSettingsController?.confirm(saved.model, saved.reasoningEffort);
      confirmMode(saved.collaborationMode);
      applyCurrentSettings();
      scheduleRefresh(0);
    } catch (error) { alert(error.message); }
    finally {
      controls.forEach((control) => { control.disabled = false; });
      applyCurrentSettings();
      updateMessageActions();
    }
  };

  const loadCollaborationModes = async () => {
    if (!codexBackend || !interactive) return;
    modeCatalogState = "loading";
    applyCurrentSettings();
    try {
      collaborationModes = await client.modes();
      modeCatalogState = "ready";
      renderCollaborationModes(
        document.getElementById("codex-mode"), collaborationModes, saveCollaborationMode,
      );
      applyCurrentSettings();
    } catch (_error) {
      collaborationModes = [];
      modeCatalogState = "failed";
      renderCollaborationModes(document.getElementById("codex-mode"), []);
      applyCurrentSettings();
    }
  };

  const appendFileChanges = (element, entry, entryKey, disclosureStates) => {
    const disclosure = document.createElement("details");
    disclosure.open = disclosureStates.get(entryKey) === true;
    const summary = document.createElement("summary");
    summary.textContent = entry.summary || "File changes";
    disclosure.append(summary);
    const changes = fileChangeDiffs(entry.details || "");
    if (!changes.length) {
      const notice = document.createElement("p");
      notice.className = "muted";
      notice.textContent = "File change details are unavailable.";
      disclosure.append(notice);
    }
    for (const change of changes) {
      const section = document.createElement("section");
      section.className = "file-diff";
      const heading = document.createElement("div");
      heading.className = "file-diff-heading";
      const path = document.createElement("code");
      path.textContent = change.path;
      const kind = document.createElement("span");
      kind.textContent = change.kind;
      heading.append(path, kind);
      const pre = document.createElement("pre");
      for (const line of change.lines) {
        const row = document.createElement("span");
        row.className = `diff-line ${line.kind}`;
        row.textContent = line.text || " ";
        pre.append(row);
      }
      section.append(heading, pre);
      disclosure.append(section);
    }
    element.append(disclosure);
  };

  const appendError = (element, entry, entryKey, disclosureStates) => {
    const presentation = transcriptErrorPresentation(entry);
    const heading = document.createElement("strong");
    heading.className = "message-error-heading";
    heading.textContent = presentation.heading;
    element.append(heading);
    if (presentation.message && presentation.message !== presentation.heading) {
      const message = document.createElement("p");
      message.className = "message-error-text";
      message.textContent = presentation.message;
      element.append(message);
    }
    if (presentation.details) {
      const disclosure = document.createElement("details");
      disclosure.className = "message-error-details";
      disclosure.open = disclosureStates.get(entryKey) === true;
      const summary = document.createElement("summary");
      summary.textContent = "Error details";
      const pre = document.createElement("pre");
      pre.textContent = presentation.details;
      disclosure.append(summary, pre);
      element.append(disclosure);
    }
  };

  const transcriptNodeEntries = new WeakMap();
  const codexModeFooters = new WeakMap(), codexModeRows = new WeakMap();
  let codexChatRows = new Map(), codexChatBinding = "";
  const currentCodexChatBinding = () => {
    const reading = codexReadingBinding();
    return reading && JSON.stringify([reading, body.dataset.sessionBackend, body.dataset.session,
      body.dataset.selectedMember, body.dataset.conversationId, body.dataset.conversationScope]);
  };
  const renderCodexChatMode = (node, entry) => {
    const mounted = codexModeFooters.get(node);
    if (!mounted) return;
    const row = codexChatRows.get(entry?.clientUserMessageId);
    if (row && row.entry === entry) codexModeRows.set(entry, node);
    mounted.mode = updateMessageModeFooter(document, mounted.footer, mounted.mode,
      row && row.entry === entry ? row.labels || [] : []);
  };
  const clearCodexChatModes = () => {
    if (codexChatRows.size) {
      codexChatRows.clear();
      for (const node of transcriptEntriesRoot.children) renderCodexChatMode(node, transcriptNodeEntries.get(node));
    }
    codexChatBinding = "";
  };
  const transcriptContent = ({timestamp, timestampApproximate, piPlanRequest, ...content}) => JSON.stringify(content);

  const renderPiPlanRequest = (element, entry) => {
    if (!entry.piPlanId) return;
    element.dataset.planId = entry.piPlanId;
    element.dataset.planRevision = String(entry.piPlanRevision);
    element.dataset.planSha256 = entry.piPlanSha256;
    let status = element.querySelector(".plan-request-status");
    if (!status) {
      status = document.createElement("p"); status.className = "plan-request-status"; status.setAttribute("role", "status");
      const warning = document.createElement("p"); warning.className = "notice warning plan-request-warning";
      const actions = document.createElement("div"); actions.className = "approval-actions";
      const check = document.createElement("button"); check.type = "button"; check.className = "quiet plan-request-check"; check.textContent = "Check request";
      check.title = "Check request looks up the original request without sending it again.";
      check.addEventListener("click", () => { void piWorkflows?.checkRequest(check.dataset.acceptanceId); });
      actions.append(check); element.append(status, warning, actions);
    }
    const request = entry.piPlanRequest, warning = element.querySelector(".plan-request-warning"), check = element.querySelector(".plan-request-check");
    status.hidden = !request; status.textContent = request?.statusText || "";
    status.dataset.acceptanceId = request?.acceptanceId || ""; status.dataset.phase = request?.phase || "";
    warning.hidden = !request?.warning; warning.textContent = request?.warning || "";
    check.dataset.acceptanceId = request?.acceptanceId || ""; check.hidden = !request || request.phase === "accepted"; check.disabled = Boolean(request?.disabled);
  };
  const appendMessage = (entry, index, entries, disclosureStates, projection = false) => {
    const presentation = transcriptEntryPresentation(entry);
    const kind = presentation.kind;
    const text = entry.displayText ?? entry.text ?? entry.summary ?? "Codex event";
    const details = entry.details || "";
    const html = entry.html || "";
    const entryKey = transcriptDisplayKey(entry, index, entries);
    const element = document.createElement("div");
    const activityElement = conversationAssets.createTranscriptActivity(entry);
    element.className = `message ${kind}`;
    if (entry.activity?.action === "monitorOutcome") element.classList.add("monitor-outcome");
    element.dataset.transcriptEntryKey = entryKey;
    if (entry.kind === "error") {
      appendError(element, entry, entryKey, disclosureStates);
    } else if (entry.kind === "fileChange") {
      appendFileChanges(element, entry, entryKey, disclosureStates);
    } else if (activityElement) {
      const disclosure = activityElement.matches("details") ? activityElement : activityElement.querySelector("details");
      if (disclosure) disclosure.open = disclosureStates.get(entryKey) === true;
      element.append(activityElement);
    } else if (details) {
      const disclosure = document.createElement("details");
      disclosure.open = disclosureStates.get(entryKey) === true;
      const summary = document.createElement("summary");
      summary.textContent = text;
      const pre = document.createElement("pre");
      pre.textContent = details;
      disclosure.append(summary, pre);
      element.append(disclosure);
    } else {
      renderMessageMarkdown(element, {html, text});
    }
    wrapPlainMessageText(element, entry);
    if (entry.kind === "sessionMessage" && entry.sessionDelivery) {
      const status = document.createElement("p"); status.className = "muted message-session-delivery";
      status.textContent = entry.sessionDelivery; element.append(status);
    }
    if (presentation.team || presentation.session) {
      const label = document.createElement("div"); label.className = presentation.session ? "message-session-label" : "message-team-label";
      label.textContent = presentation.label; element.prepend(label);
    }
    element.querySelectorAll("details").forEach((disclosure, detailIndex) => {
      const saved = disclosureStates.get(`${entryKey}:details:${detailIndex}`);
      if (saved !== undefined) disclosure.open = saved;
    });
    if (projection) {
      for (const question of entry.questions || []) {
        const label = document.createElement("span");
        label.textContent = JSON.stringify([question.title, question.options]);
        element.append(label);
      }
    } else {
      const questionControls = optionalQuestions?.inline(entry);
      if (questionControls) element.append(questionControls);
    }
    if (entry.attachments?.length) element.append(conversationAssets.renderAttachments(entry.attachments, {onRemove: async (file) => {
      await (piBackend ? createRequest(piPageScope.fetch) : request)(`${file.deleteUrl}?confirmed=true`, {method: "DELETE"}); scheduleRefresh(0);
    }}));
    if (projection) return element;
    const timestamp = transcriptTimestamps.present(entry, index, entries);
    const time = document.createElement("time");
    time.className = "message-time";
    updateTranscriptTimestamp(time, timestamp);
    const footer = document.createElement("div");
    footer.className = "message-footer";
    footer.append(conversationAssets.createTranscriptCopyButton(entry), time);
    if (codexBackend && entry.kind === "userMessage") {
      codexModeFooters.set(element, {footer});
      renderCodexChatMode(element, entry);
    }
    element.append(footer);
    renderPiPlanRequest(element, entry);
    transcriptNodeEntries.set(element, entry);
    return element;
  };

  const renderTranscriptEntries = (entries, disclosureStates) => {
    entries = displayedTranscriptRows(entries.map(entry => ({entry}))).map(row => row.entry);
    transcriptEntriesRoot.replaceChildren();
    const visibleEntries = transcriptEntriesForFilter(entries, transcriptFilter);
    let dateKey = "";
    entries.forEach((entry, index) => {
      if (transcriptEntryVisible(entry, transcriptFilter)) {
        const timestamp = transcriptTimestamps.present(entry, index, entries);
        if (timestamp.dateKey && timestamp.dateKey !== dateKey) {
          dateKey = timestamp.dateKey;
          const separator = document.createElement("div");
          separator.className = "transcript-date";
          separator.textContent = timestamp.dateLabel;
          transcriptEntriesRoot.append(separator);
        }
        transcriptEntriesRoot.append(appendMessage(entry, index, entries, disclosureStates));
      }
    });
    if (!visibleEntries.length) {
      const empty = document.createElement("p");
      empty.className = "empty";
      empty.textContent = transcriptFilter === "all" ? "No conversation entries yet." :
        `No ${transcriptFilter} in this conversation.`;
      transcriptEntriesRoot.append(empty);
    }
  };

  const patchTranscriptEntries = (rows, changed, {follow = false, prepend = false, readingAnchor = null} = {}) => {
    rows = displayedTranscriptRows(rows);
    changed = new Set([...changed, ...rows.filter(row => row.entry.kind === "sessionMessage" || row.entry.piPlanId || piBackend && piLiveEntries.includes(row.entry)).map(row => row.key)]);
    resetHistoryNavigation();
    const oldNodes = new Map([...transcriptEntriesRoot.children].filter((node) => node.dataset.transcriptEntryKey)
      .map((node) => [node.dataset.transcriptEntryKey, node]));
    const oldDates = new Map([...transcriptEntriesRoot.children].filter((node) => node.dataset.transcriptDateKey)
      .map((node) => [node.dataset.transcriptDateKey, node]));
    const anchor = !follow && !readingAnchor ? firstVisibleTranscriptRow(transcript, transcriptEntriesRoot.children) : null;
    const anchorTop = anchor?.getBoundingClientRect().top;
    const anchorKey = anchor?.dataset.transcriptEntryKey;
    const anchorDateKey = anchor?.dataset.transcriptDateKey;
    const previousTop = transcript.scrollTop;
    const previousHeight = transcript.scrollHeight;
    const desired = [];
    const entries = rows.map((row) => row.entry);
    let lastDate = "", dateOccurrence = 0;
    for (let index = 0; index < rows.length; index += 1) {
      const {key, entry} = rows[index];
      if (!transcriptEntryVisible(entry, transcriptFilter)) continue;
      const timestamp = transcriptTimestamps.present(entry, index, entries);
      if (timestamp.dateKey && timestamp.dateKey !== lastDate) {
        lastDate = timestamp.dateKey;
        const dateKey = `${timestamp.dateKey}:${dateOccurrence++}`;
        let separator = oldDates.get(dateKey);
        if (!separator) {
          separator = document.createElement("div");
          separator.className = "transcript-date";
          separator.dataset.transcriptDateKey = dateKey;
          separator.textContent = timestamp.dateLabel;
        }
        desired.push(separator);
      }
      let node = oldNodes.get(key);
      if (!node || changed.has(key) && transcriptContent(transcriptNodeEntries.get(node)) !== transcriptContent(entry)) {
        const disclosures = new Map();
        const disclosure = node?.querySelector("details");
        if (disclosure) disclosures.set(key, disclosure.open);
        node?.querySelectorAll("details").forEach((details, index) => disclosures.set(`${key}:details:${index}`, details.open));
        node = appendMessage(entry, index, entries, disclosures);
      } else {
        updateTranscriptTimestamp(node.querySelector(".message-footer .message-time"), timestamp);
        renderCodexChatMode(node, entry);
        transcriptNodeEntries.set(node, entry);
      }
      renderPiPlanRequest(node, entry);
      desired.push(node);
    }
    if (!desired.length) {
      const empty = transcriptEntriesRoot.querySelector(".empty") || document.createElement("p");
      empty.className = "empty";
      empty.textContent = transcriptFilter === "all" ? "No conversation entries yet." :
        `No ${transcriptFilter} in this conversation.`;
      desired.push(empty);
    }
    const keep = new Set(desired);
    for (const node of [...transcriptEntriesRoot.children]) if (!keep.has(node)) node.remove();
    desired.forEach((node, index) => {
      if (transcriptEntriesRoot.children[index] !== node) transcriptEntriesRoot.insertBefore(node, transcriptEntriesRoot.children[index] || null);
    });
    const currentAnchor = anchor?.isConnected ? anchor : desired.find((node) =>
      (anchorKey && node.dataset.transcriptEntryKey === anchorKey) ||
      (anchorDateKey && node.dataset.transcriptDateKey === anchorDateKey));
    const readingRow = readingAnchor && desired.find(node => node.dataset.transcriptEntryKey === readingAnchor.key);
    if (readingRow) {
      transcript.scrollTop += readingRow.getBoundingClientRect().top - transcript.getBoundingClientRect().top - readingAnchor.offset;
    } else if (follow) transcript.scrollTop = transcript.scrollHeight;
    else if (currentAnchor && Number.isFinite(anchorTop)) {
      transcript.scrollTop += currentAnchor.getBoundingClientRect().top - anchorTop;
    } else if (prepend) transcript.scrollTop = previousTop + Math.max(0, transcript.scrollHeight - previousHeight);
    else transcript.scrollTop = previousTop;
    scrollbarLastTop = historyScrollTop();
    updateNewOutput();
  };

  refreshPiPlanDisplay = () => {
    if (!transcriptInitialized) return;
    const rows = transcriptHistory ? transcriptHistory.rows : transcriptEntries.map((entry, index, entries) => ({entry, key: transcriptDisplayKey(entry, index, entries)}));
    patchTranscriptEntries(rows, new Set(), {follow: false});
  };

  clearPiLiveDisplay = refreshPiPlanDisplay;

  const saveTranscriptView = () => {
    const view = transcriptViews.get(transcriptFilter);
    if (!view) return;
    Object.assign(view, captureTranscriptViewState(transcript, transcriptEntriesRoot), {follow: view.follow, initialized: true});
  };

  const transcriptTimestamps = createTranscriptTimestampPresentation({
    format: conversationAssets.formatTranscriptTimestamp,
    keyFor: transcriptDisplayKey,
    createNotice: conversationAssets.createRefreshNotice,
    onChange: () => queueMicrotask(() => {
      if (!transcriptInitialized) return;
      const view = transcriptViews.get(transcriptFilter);
      const rows = transcriptHistory ? transcriptHistory.rows : transcriptEntries.map((entry, index, entries) => ({
        entry, key: transcriptDisplayKey(entry, index, entries),
      }));
      patchTranscriptEntries(rows, new Set(), {follow: view.follow});
    }),
  });
  addEventListener("pagehide", (event) => { if (!event.persisted) transcriptTimestamps.destroy(); });

  document.addEventListener("session-communication-updated", event => {
    const previous = sessionCommunicationMessages;
    sessionCommunicationMessages = event.detail.messages;
    if (!transcriptInitialized || currentThreadId !== (piBackend && body.dataset.selectedMember === "lead" ? currentThreadId : body.dataset.rootThreadId) || JSON.stringify(previous) === JSON.stringify(sessionCommunicationMessages)) return;
    for (const filter of ["all", "sessions"]) {
      const view = transcriptViews.get(filter);
      if (view.initialized && !view.follow) view.unread = true;
    }
    const view = transcriptViews.get(transcriptFilter);
    const rows = transcriptHistory ? transcriptHistory.rows : transcriptEntries.map((entry, index, entries) => ({entry, key: transcriptDisplayKey(entry, index, entries)}));
    patchTranscriptEntries(rows, new Set(), {follow: view.follow});
  });

  document.querySelectorAll("[data-transcript-filter]").forEach((button) => {
    button.addEventListener("click", () => {
      const nextFilter = button.dataset.transcriptFilter;
      if (!transcriptViews.has(nextFilter) || nextFilter === transcriptFilter) return;
      codexReadingPosition?.cancel();
      resetHistoryNavigation();
      saveTranscriptView();
      transcriptFilter = nextFilter;
      document.dispatchEvent(new CustomEvent("session-transcript-filter-change", {detail: nextFilter}));
      document.querySelectorAll("[data-transcript-filter]").forEach((candidate) => {
        const selected = candidate.dataset.transcriptFilter === transcriptFilter;
        candidate.classList.toggle("active", selected);
        candidate.setAttribute("aria-selected", selected ? "true" : "false");
      });
      const view = transcriptViews.get(transcriptFilter);
      renderTranscriptEntries(transcriptEntries, view.disclosures);
      const follow = !view.initialized || view.follow;
      transcript.scrollTop = follow ? transcript.scrollHeight : view.scrollTop;
      view.scrollTop = transcript.scrollTop;
      scrollbarLastTop = historyScrollTop();
      view.initialized = true;
      noteCodexReadingPosition(view);
      updateNewOutput();
    });
  });

  const historyControls = document.getElementById("history-controls");
  const repairHistoryButton = document.getElementById("repair-history");
  const historyStatus = document.getElementById("history-status");
  let historyNoticeState = {loading: false, warning: false}, historyRetryDelay = refreshPolicy.retryInitialMs;
  const historyNotice = conversationAssets.createRefreshNotice({render: state => {
    historyNoticeState = state; renderHistoryControls();
  }});
  const renderHistoryControls = () => {
    if (!historyControls) return;
    resetHistoryNavigation();
    repairHistoryButton.hidden = !historyNoticeState.warning;
    repairHistoryButton.disabled = Boolean(historyRead);
    historyStatus.textContent = historyNoticeState.warning ? historyError :
      historyNoticeState.loading ? "Loading earlier messages…" : "";
    historyControls.hidden = !historyStatus.textContent && repairHistoryButton.hidden;
  };
  const observePageReceipts = (entries, threadID, newest) => {
    const storage = sendAttemptStorage, dispatcher = messageDispatcher;
    const owner = body.dataset.sessionObservation, binding = codexChatBinding;
    const modeCandidates = newest.flatMap(entry => {
      const row = codexChatRows.get(entry.clientUserMessageId);
      return row?.entry === entry ? [row] : [];
    });
    void markTranscriptMessagesObserved(new Map(pendingMessages), entries).then((observed) => {
      if (currentThreadId !== threadID || pageReads.paused || storage !== sendAttemptStorage ||
          dispatcher !== messageDispatcher || client.isCurrentConversation?.() === false) return;
      for (const receipt of observed) {
        const head = pendingCodexRecovery();
        if (head?.id === receipt.id && (!dispatcher.matchesSavedOrder() || !matchesCodexRecoveryReceipt(head))) continue;
        const current = pendingMessages.get(receipt.id);
        if (!current || current.message !== receipt.message || current.state === "observed" ||
            current.codexObservation && current.codexObservation !== body.dataset.sessionObservation ||
            !sameAttemptAttachments(current.attachmentIds, receipt.attachmentIds)) continue;
        // Keep the FIFO and recovery fence until this proof survives reload.
        const verified = codexBackend ? {...receipt, requestedMode: codexRequestedMode(current), confirmedMode: current.confirmedMode} : receipt;
        if (!storeSendAttempt(storage, slug, threadID, verified)) continue;
        pendingMessages.set(verified.id, verified);
        if (checkingCodexReceipt(receipt.id)) clearCodexReceiptCheck();
        clearSubmissionFailure(submissionIdentity(threadID, receipt.id));
        try { if (dispatcher?.threadID === threadID) dispatcher.confirm(receipt.id, {fromHistory: head?.id === receipt.id}); }
        catch (error) { showSubmissionFailure(error, submissionIdentity(threadID, receipt.id)); }
      }
      if (observed.length) renderMessageReceipts();
      if (binding && binding === codexChatBinding && binding === currentCodexChatBinding()) {
        for (const row of modeCandidates) {
          const entry = row.entry, id = entry.clientUserMessageId;
          if (codexChatRows.get(id) !== row) continue;
          const modes = codexChatModes(entry, pendingMessages.get(id), owner);
          if (!modes.length) continue;
          row.labels = modes;
          const node = codexModeRows.get(entry);
          if (node?.isConnected && transcriptNodeEntries.get(node) === entry) renderCodexChatMode(node, entry);
        }
      }
      acknowledgeTranscriptMessages();
    }).catch(() => {});
  };
  const renderThread = (payload, isCurrent = () => true, kind = "newest") => {
    if (!payload.threadId) throw new Error("Codex returned no thread");
    if (!isCurrent()) return;
    if (piBackend && (typeof payload.threadId !== "string" || !piPageScope.current() || currentThreadId && currentThreadId !== payload.threadId)) {
      invalidatePiConversation(); updateMessageActions(); return;
    }
    if (piBackend && !composerReady && kind !== "newest") return;
    const threadChanged = Boolean(currentThreadId && currentThreadId !== payload.threadId);
    if (threadChanged) {
      if (codexBackend) clearCodexChatModes();
      codexReadingPosition?.cancel();
      clearCodexReceiptCheck();
      if (stopNotice && stopNotice.threadId !== payload.threadId) {
        stopNotice = null;
        composerView?.setInterruptPending(false);
        showStopFeedback("");
      }
      resetImageViewer();
      invalidateGoalPage({reloadRequired: true});
      piWorkflows?.invalidate();
      resetMode();
      requestInputDrafts.clear(); promptStatuses.clear(); answeredOffers.clear();
      pendingMessages.clear(); transcriptHistory?.clear(payload.threadId); piLiveEntries = [];
      historyError = ""; historyFailure = null;
    }
    const bindingChanged = currentThreadId && currentThreadId !== payload.threadId;
    currentThreadId = payload.threadId;
    if (bindingChanged) {
      bindSelectedMemberProviderRoute();
      document.dispatchEvent(new CustomEvent("workspace-worker-provider-observed"));
      document.dispatchEvent(new CustomEvent("workspace-provider-changed"));
    }
    monitorView?.selectionChanged();
    if (piBackend) bindMessageComposer();
    threadStatusBadge.selectThread(currentThreadId);
    loadMessageReceipts();
    const projected = piBackend ? splitPiTranscriptEntries(payload.entries || []) : {entries: payload.entries || []};
    const historyPayload = piBackend ? {...payload, entries: projected.entries} : payload;
    transcriptTimestamps.observe(historyPayload);
    const view = transcriptViews.get(transcriptFilter);
    let follow = transcriptReadable() && (!transcriptInitialized || threadChanged || kind === "newest" && view.follow);
    saveTranscriptView();
    const previousEntries = [...transcriptEntries, ...piLiveEntries];
    const update = transcriptHistory ? (kind === "older" ? transcriptHistory.applyOlder(historyPayload) :
      kind === "repair" ? transcriptHistory.applyRepair(historyPayload) : transcriptHistory.applyNewest(historyPayload)) :
      {changed: legacyTranscriptChanges(transcriptEntries, projected.entries, transcriptDisplayKey), reset: false};
    transcriptEntries = transcriptHistory ? transcriptHistory.entries : projected.entries;
    if (codexBackend) {
      const binding = currentCodexChatBinding();
      if (binding !== codexChatBinding || update.reset) clearCodexChatModes();
      codexChatBinding = binding;
      if (binding) codexChatRows = reconcileCodexChatRows(transcriptEntries, pendingMessages, codexChatRows);
    }
    if (piBackend && kind === "newest") piLiveEntries = projected.live;
    const displayedEntries = [...transcriptEntries, ...piLiveEntries];
    for (const entry of piLiveEntries) update.changed.add(transcriptDisplayKey(entry));
    optionalQuestions?.update({...((kind === "newest" ? payload : latestThreadPayload) || payload), entries: transcriptEntries});
    if (update.reset) {
      transcriptInitialized = false;
    }
    if (threadChanged || update.reset) {
      for (const state of transcriptViews.values()) Object.assign(state, {unread: false, follow: true, initialized: false, disclosures: new Map(), scrollTop: 0});
    } else if (transcriptInitialized && kind !== "older") {
      updateTranscriptUnread({views: transcriptViews, previous: previousEntries, entries: displayedEntries, changed: update.changed, kind,
        keyFor: transcriptDisplayKey,
        visible: transcriptEntryVisible, liveTurnID: latestThreadPayload?.status === "active" ? latestThreadPayload.latestTurnId : null,
        content: (entry, index, entries, disclosures) => transcriptVisibleContent(appendMessage(entry, index, entries, disclosures, true)),
      });
    }
    let readingAnchor = null;
    if (codexReadingPosition && kind === "newest") {
      codexReadingProjection = payload.legacy ? "codex-legacy" : "codex-page";
      codexReadingPosition.bind(codexReadingBinding());
      const saved = codexReadingPosition.take(transcriptFilter, codexReadingProjection);
      if (transcriptHistory && saved && conversationSectionActive && transcriptReadable()) {
        readingAnchor = matchReadingAnchor(saved, codexReadingProjection, payload.entries, transcriptHistory.rows, entry =>
          transcriptEntryVisible(entry, transcriptFilter) &&
          !(payload.status === "active" && entry.turnId === payload.latestTurnId));
        if (readingAnchor || saved.tail) view.follow = follow = !readingAnchor;
      }
    }
    if (transcriptHistory) patchTranscriptEntries(transcriptHistory.rows, update.changed, {follow, prepend: kind !== "newest", readingAnchor});
    else {
      refreshLegacyTranscriptView(transcript, view, follow, (disclosures) =>
        renderTranscriptEntries(transcriptEntries, disclosures), transcriptEntriesRoot);
      updateNewOutput();
    }
    view.scrollTop = transcript.scrollTop;
    view.initialized = true;
    if (kind === "newest") {
      // The interrupted turn can still appear active until its state catches up.
      // A newer turn supersedes the confirmation, even before the Stop reply.
      if (stopNotice?.threadId === payload.threadId && payload.latestTurnId && payload.latestTurnId !== stopNotice.turnId) {
        stopNotice.continued = true;
        if (stopNotice.confirmed) {
          stopNotice = null;
          showStopFeedback("");
        }
      }
      latestThreadPayload = payload;
      transcriptDisplayBinding = activityDisplayBinding();
      pagingUnavailable = !pagingHelpersAvailable || Boolean(payload.legacy);
      if (historyFailure) {
        if (pagingUnavailable || update.reset || historyFailure.threadId !== currentThreadId ||
            historyFailure.kind === "repair" && !transcriptHistory?.gap ||
            historyFailure.kind === "older" && !transcriptHistory?.hasOlder) historyFailure = null;
        else if (transcriptHistory.gap) {
          historyFailure = {kind: "repair", threadId: currentThreadId,
            repairVersion: transcriptHistory.repairVersion};
        }
      }
      if (!historyFailure) {
        historyError = "";
        if (!historyRead && !transcriptHistory?.gap) historyNotice.success();
      }
      if (codexBackend) {
        if (daybreakThread !== currentThreadId) {
          daybreakThread = currentThreadId;
          currentDaybreak = undefined;
        }
        if (!payload.metadataPending && (payload.settingsGeneration ?? settingsWriteGeneration) >= settingsWriteGeneration) currentDaybreak = payload.daybreak;
        setDaybreakBadge(document.getElementById("worker-daybreak-badge"), currentDaybreak);
      }
      if (codexBackend) recoverPlanAttempts(payload.latestTurnId);
      const threadStatus = payload.status;
      threadActive = threadStatus === "active";
      updateCodexWork();
      if ((payload.settingsGeneration ?? settingsWriteGeneration) >= settingsWriteGeneration &&
          typeof payload.model === "string" && typeof payload.reasoningEffort === "string" &&
          payload.model && payload.reasoningEffort) {
        currentModel = payload.model;
        currentEffort = payload.reasoningEffort;
        liveSettingsController?.confirm(currentModel, currentEffort);
      }
      threadIdle = threadStatus === "idle";
      // Rollout enrichment can temporarily withhold mode metadata. Retain the
      // confirmed selection for display; plan actions still use the fresh payload.
      if (codexBackend && (payload.settingsGeneration ?? settingsWriteGeneration) >= settingsWriteGeneration) {
        if (payload.collaborationMode) confirmMode(payload.collaborationMode);
        else if (payload.metadataPending) {
          if (!modeMetadataPending) modeNotice.begin();
          modeMetadataPending = true;
        } else {
          modeMetadataPending = false;
          modeNotice.failure(new Error("Mode unavailable"));
        }
      }
      applyCurrentSettings();
      updateMessageActions();
      threadStatusBadge.transcript(currentThreadId, threadStatus);
      if (metadataRetryTimer !== null) clearTimeout(metadataRetryTimer);
      metadataRetryTimer = null;
      if ((payload.metadataPending || payload.entries.some(entry => entry.citationsPending)) && !pageReads.paused) {
        metadataRetryTimer = setTimeout(() => { metadataRetryTimer = null; scheduleRefresh(0); }, metadataRetryDelay);
        metadataRetryDelay = Math.min(refreshPolicy.retryMaxMs, metadataRetryDelay * 2);
      } else metadataRetryDelay = refreshPolicy.retryInitialMs;
    }
    transcriptInitialized = true;
    noteCodexReadingPosition(view);
    observePageReceipts(transcriptEntries, currentThreadId, kind === "newest" ? payload.entries : []);
    renderMessageReceipts();
    renderHistoryControls();
    renderPlanActions({...((latestThreadPayload) || payload), entries: transcriptEntries});
  };

  const runHistoryRead = async (kind, manual = kind === "older") => {
    if (!transcriptHistory || historyRead || pageReads.paused || document.hidden || pagingUnavailable || typeof client.threadPage !== "function") return;
    const cursor = kind === "older" ? transcriptHistory.olderCursor : transcriptHistory.repairCursor;
    if (!cursor) return;
    resetHistoryNavigation();
    const threadID = currentThreadId;
    const readVersion = transcriptHistory.repairVersion;
    const read = pageReads.begin(refreshPolicy.transcriptDeadlineMs);
    historyRead = read;
    clearTimeout(historyRetryTimer); historyRetryTimer = null;
    historyNotice.begin({manual});
    renderHistoryControls();
    try {
      const page = await conversationAssets.readTranscriptPage(client, {
        cursor, signal: read.signal, expectedThreadId: threadID,
      });
      if (historyRead !== read || !read.isCurrent() || threadID !== currentThreadId ||
          readVersion !== transcriptHistory.repairVersion) return;
      read.signal.throwIfAborted();
      historyError = ""; historyFailure = null;
      renderThread(page, () => historyRead === read && read.isCurrent() && threadID === currentThreadId, kind);
      historyRetryDelay = refreshPolicy.retryInitialMs; historyNotice.success();
    } catch (error) {
      if (historyRead !== read || !read.isCurrent() || threadID !== currentThreadId ||
          readVersion !== transcriptHistory.repairVersion) return;
      error = read.error(error);
      if (codexBackend && ([401, 403, 404].includes(error.status) ||
          error.code === "transcript_cursor_expired" || error.code === "transcript_reset_required")) clearCodexChatModes();
      if (error.code === "transcript_cursor_expired" || error.code === "transcript_reset_required") {
        transcriptHistory.invalidateCursor();
        historyError = "History changed. Reconnecting…";
        scheduleRefresh(0);
      } else if (error.status === 501 && error.code === "transcript_paging_unavailable") {
        pagingUnavailable = true;
        historyError = "Older history is unavailable on this server.";
        scheduleRefresh(0);
      } else {
        historyError = "Earlier messages could not be loaded. Retry.";
        historyFailure = {kind, threadId: threadID, repairVersion: readVersion};
        if (historyRetryTimer !== null) clearTimeout(historyRetryTimer);
        historyRetryTimer = null;
        historyNotice.failure(error);
        if (kind === "repair" && error.status !== 401 && error.status !== 403) {
          historyRetryTimer = setTimeout(() => {historyRetryTimer = null; void runHistoryRead("repair");}, historyRetryDelay);
          historyRetryDelay = Math.min(refreshPolicy.retryMaxMs, historyRetryDelay * 2);
        }
      }
    } finally {
      read.finish();
      if (historyRead !== read || !read.isCurrent()) return;
      historyRead = null;
      historyNotice.cancel();
      renderHistoryControls();
      if (!historyError && (transcriptHistory.gap || transcriptHistory.citationsPending) && transcriptHistory.repairCursor) scheduleHistoryRepair();
    }
  };
  startOlderHistoryRead = () => { void runHistoryRead("older"); };
  const canRepairHistory = () => (transcriptHistory?.gap || transcriptHistory?.citationsPending) && transcriptHistory.repairCursor &&
    (!historyFailure || historyFailure.kind === "repair") && (!historyError || historyFailure?.kind === "repair") &&
    !pageReads.paused && !document.hidden && !pagingUnavailable;
  const scheduleHistoryRepair = (delay = transcriptHistory?.gap ? refreshPolicy.historyPageMs : refreshPolicy.retryInitialMs) => {
    if (!canRepairHistory() || historyRead || historyRetryTimer !== null) return;
    historyRetryTimer = setTimeout(() => {
      historyRetryTimer = null;
      if (canRepairHistory() && !historyRead) void runHistoryRead("repair");
    }, delay);
  };
  resumeHistory = () => scheduleHistoryRepair(historyFailure ? historyRetryDelay : refreshPolicy.historyPageMs);
  repairHistoryButton?.addEventListener("click", () => {
    if (historyRead) return;
    const retryKind = historyFailure?.kind;
    if (retryKind) {
      const kind = transcriptHistory?.gap ? "repair" : retryKind;
      const cursor = kind === "repair" ? transcriptHistory?.repairCursor : transcriptHistory?.olderCursor;
      if (cursor) { clearTimeout(historyRetryTimer); historyRetryTimer = null; void runHistoryRead(kind, true); return; }
      if (transcriptHistory?.gap || transcriptHistory?.hasOlder) return;
      historyFailure = null; historyError = "";
    } else if (transcriptHistory?.repairCursor) void runHistoryRead("repair", true);
    else scheduleRefresh(0);
    renderHistoryControls();
  });

  const showPromptStatus = (entry, message) => {
    const key = promptDraftKey(entry);
    if (message) promptStatuses.set(key, {entry, message}); else promptStatuses.delete(key);
    for (const box of document.querySelectorAll(".approval")) if (box.dataset.promptKey === key) {
      const notice = box.querySelector(".prompt-response-status");
      if (notice) { notice.textContent = message; notice.hidden = !message; }
    }
  };
  const recoverPrompt = async entry => {
    if (pageReads.paused) return null;
    sync?.retry();
    const read = pageReads.begin(), deadline = Date.now() + 9000;
    try {
      do {
        const thread = pagingHelpersAvailable ?
          await conversationAssets.readTranscriptPage(client, {signal: read.signal, legacy: pagingUnavailable}) :
          await client.thread({signal: read.signal});
        const pending = await client.pending({signal: read.signal});
        if (!read.isCurrent() || read.signal.aborted || thread.threadId !== entry.threadId ||
            thread.latestTurnId !== (entry.turnId || entry.params?.turnId)) return null;
        renderPendingEntries(pending);
        const restored = pending.find(candidate => promptIdentity(candidate) === promptIdentity(entry));
        if (restored || pending.some(candidate => candidate.kind === "userInput") || thread.status !== "active") return restored;
        await new Promise(resolve => {
          const done = () => { clearTimeout(timer); read.signal.removeEventListener("abort", done); resolve(); };
          const timer = setTimeout(done, 400); read.signal.addEventListener("abort", done, {once: true});
        });
      } while (Date.now() < deadline && !read.signal.aborted);
      return null;
    } finally { read.finish(); scheduleRefresh(0); }
  };
  const respond = async (entry, payload, container) => {
    const key = promptDraftKey(entry);
    if (respondingPrompts.has(key)) return;
    if (!entry.token) { showPromptStatus(entry, "Reload this page to update the question controls."); return; }
    respondingPrompts.add(key);
    const activeElement = document.activeElement;
    const controls = Array.from(container.querySelectorAll("button, input, select, textarea"));
    controls.forEach(control => { control.disabled = true; });
    showPromptStatus(entry, entry.kind === "userInput" ? "Submitting answers…" : "Submitting response…");
    try {
      const accepted = await respondWithRecovery(entry, payload,
        (offer, answer) => client.respond(offer.id, {...answer, token: offer.token}), recoverPrompt,
        () => showPromptStatus(entry, entry.kind === "userInput" ? "Reconnecting to Codex. Your answers are saved." : "Reconnecting to Codex…"));
      answeredOffers.add(entry.token); answeredOffers.add(accepted.token);
      if (answeredOffers.size > 100) answeredOffers.delete(answeredOffers.values().next().value);
      requestInputDrafts.delete(key); promptStatuses.delete(key);
      deleteRequestInputDraft(requestInputDraftStorage, slug, entry.threadId, key);
      pendingSignature = null; renderPendingEntries(currentPrompts); scheduleRefresh(0);
    } catch (error) {
      const message = entry.kind !== "userInput" ? (error.notSent ? "Your response was not sent. Refresh the request and try again." : "Delivery could not be confirmed. Check the conversation before responding again.") :
        error.code === "invalid_response" || error.code === "reload_required" ? error.message :
        error.notSent ? "Your answers were not sent. They are saved here; refresh the question and try again." :
          "Delivery could not be confirmed. Your answers are saved. Check the conversation before submitting again.";
      showPromptStatus(entry, message);
    } finally {
      respondingPrompts.delete(key);
      pendingSignature = null; renderPendingEntries(currentPrompts);
      void refreshPending(true);
      controls.forEach(control => { control.disabled = false; });
      if (controls.includes(activeElement)) composerView.restoreFocus(activeElement, activeElement.closest(".question-approval"));
    }
  };

  const renderApproval = (entry) => {
    const box = document.createElement("article");
    box.className = "approval";
    const draftKey = promptDraftKey(entry);
    box.dataset.promptKey = draftKey;
    const responseStatus = document.createElement("p");
    responseStatus.className = "notice warning prompt-response-status";
    responseStatus.setAttribute("role", "status");
    responseStatus.textContent = promptStatuses.get(draftKey)?.message || "";
    responseStatus.hidden = !responseStatus.textContent;
    box.append(responseStatus);
    const title = document.createElement("strong");
    title.textContent = entry.kind === "userInput" ? "Codex needs your input" : entry.method.split("/").slice(-2).join(" · ");
    box.append(title);

    if (entry.kind !== "userInput") {
      const pre = document.createElement("pre");
      pre.textContent = JSON.stringify({request: entry.params, item: entry.item || null}, null, 2);
      box.append(pre);
    }

    if (entry.kind === "terminalOnly") {
      const notice = document.createElement("p");
      notice.className = "notice warning";
      notice.textContent = "This permission request is waiting for an answer in the attached terminal.";
      box.append(notice);
      return box;
    }

    if (entry.error) {
      const notice = document.createElement("p");
      notice.className = "notice error";
      notice.textContent = entry.error;
      box.append(notice);
      return box;
    }
    if (!interactive || executionHeld) return box;
    if (!entry.authorityAvailable) {
      const notice = document.createElement("p");
      notice.className = "notice warning";
      notice.textContent = "The matching thread item is unavailable. Review and answer this request in the terminal.";
      box.append(notice);
      return box;
    }

    if (entry.kind === "userInput") {
      const form = document.createElement("form");
      form.className = "input-wizard stack";
      const questions = entry.questions || [];
      let wizardState = requestInputDrafts.get(draftKey);
      if (!wizardState || wizardState.drafts.length !== questions.length) {
        const saved = loadRequestInputDraft(
          requestInputDraftStorage, slug, currentThreadId, draftKey, questions,
        );
        wizardState = saved || {
          drafts: questions.map(() => ({})), page: 0,
        };
        requestInputDrafts.set(draftKey, wizardState);
      }
      if (!wizardState.snooze || wizardState.snooze.token !== entry.token) {
        wizardState.snooze = createPromptSnooze(entry.token, () => {
          if (!entry.token) throw new Error("Reload this page to update the question controls.");
          return client.snooze(entry.id, entry.token).then(value => { void refreshPending(true); return value; });
        });
      }
      const snoozeState = wizardState.snooze;
      const drafts = wizardState.drafts;
      let page = Math.min(wizardState.page, questions.length - 1);
      box.classList.add("question-approval");
      box.dataset.requestId = entry.id;
      const heading = document.createElement("div");
      heading.className = "question-heading";
      heading.append(title);
      box.prepend(heading);
      const questionPanel = document.createElement("div");
      questionPanel.className = "wizard-content";
      const progress = document.createElement("p");
      progress.className = "eyebrow";
      const autoResolution = document.createElement("p");
      autoResolution.className = "muted auto-resolution";
      const actions = document.createElement("div");
      actions.className = "approval-actions wizard-actions";
      const back = document.createElement("button");
      back.type = "button";
      back.name = "question-back";
      back.className = "quiet";
      back.textContent = "Back";
      const next = document.createElement("button");
      next.type = "button";
      next.name = "question-next";
      const answerField = (question, rows, placeholder) => {
        const field = document.createElement(question.isSecret ? "input" : "textarea");
        field.name = "answer-note";
        field.placeholder = placeholder;
        field.autocomplete = "off";
        if (question.isSecret) {
          field.type = "password";
          field.className = "secret-answer";
          field.spellcheck = false;
        } else {
          field.rows = rows;
        }
        conversationAssets.bindQuestionAnswerKeyboard(field, next);
        return field;
      };
      const saveDraft = () => {
        const question = questions[page];
        const selected = form.querySelector('input[name="answer-choice"]:checked');
        const note = form.querySelector('[name="answer-note"]')?.value || "";
        if ((question.options || []).length) {
          drafts[page] = selected ? {
            kind: selected.value === "__other__" ? "other" : "option",
            choice: selected.value === "__other__" ? "" : selected.value,
            note,
          } : {note};
        } else {
          drafts[page] = {kind: "freeform", note};
        }
        wizardState.page = page;
        storeRequestInputDraft(
          requestInputDraftStorage, slug, currentThreadId, draftKey, questions, wizardState,
        );
      };
      const renderAutoResolution = () => {
        const dueAt = Number(entry.autoResolutionAtMs || 0);
        autoResolution.textContent = autoResolutionLabel(
          Date.now(), Number(entry.autoResolutionVisibleAtMs || 0), dueAt,
          snoozeState.paused || Boolean(entry.autoResolveSnoozed),
        );
        autoResolution.hidden = !autoResolution.textContent;
      };
      snoozeState.onChange = () => {
        // A pending operation belongs to its captured offer, even when the
        // same logical question retains its draft on a replacement offer.
        if (wizardState.snooze !== snoozeState) return;
        renderAutoResolution();
        if (snoozeState.failed) {
          showPromptStatus(entry, "Automatic resolution could not be paused. Your answers are saved; refresh the question to try again.");
          sync?.retry(); scheduleRefresh(0);
        }
      };
      const snoozeAutoResolution = async () => {
        if (entry.isBlocking || entry.recovering || entry.autoResolveSnoozed) return;
        await snoozeState.pause();
      };
      const renderQuestion = () => {
        const question = questions[page];
        const draft = drafts[page] || {};
        progress.textContent = `${question.header} · ${page + 1} of ${questions.length}`;
        questionPanel.replaceChildren();
        questionPanel.scrollTop = 0;
        const prompt = document.createElement("p");
        prompt.className = "wizard-question";
        prompt.textContent = question.question;
        questionPanel.append(prompt);
        const options = question.options || [];
        if (options.length) {
          const choices = document.createElement("div");
          choices.className = "wizard-options";
          for (const option of options) {
            const label = document.createElement("label");
            label.className = "wizard-option";
            const input = document.createElement("input");
            input.type = "radio";
            input.name = "answer-choice";
            input.value = option.label;
            input.checked = draft.kind === "option" && draft.choice === option.label;
            const text = document.createElement("span");
            const heading = document.createElement("strong");
            heading.textContent = option.label;
            const description = document.createElement("small");
            description.textContent = option.description || "";
            text.append(heading, description);
            label.append(input, text);
            choices.append(label);
          }
          if (question.isOther) {
            const label = document.createElement("label");
            label.className = "wizard-option";
            const input = document.createElement("input");
            input.type = "radio";
            input.name = "answer-choice";
            input.value = "__other__";
            input.checked = draft.kind === "other";
            const text = document.createElement("span");
            const heading = document.createElement("strong");
            heading.textContent = "None of the above";
            text.append(heading);
            label.append(input, text);
            choices.append(label);
          }
          questionPanel.append(choices);
          const note = answerField(question, 2, "Add an optional note…");
          note.value = draft.note || "";
          questionPanel.append(note);
        } else {
          const note = answerField(question, 3, "Type your answer, or leave it unanswered…");
          note.value = draft.note || "";
          questionPanel.append(note);
        }
        back.disabled = page === 0;
        next.textContent = page + 1 === questions.length ? "Submit answers" : "Next";
      };
      back.addEventListener("click", async () => {
        await beforeRequestInputAction(snoozeAutoResolution);
        saveDraft();
        page -= 1;
        wizardState.page = page;
        storeRequestInputDraft(
          requestInputDraftStorage, slug, currentThreadId, draftKey, questions, wizardState,
        );
        renderQuestion();
      });
      next.addEventListener("click", () => form.requestSubmit());
      actions.append(back, next);
      questionPanel.addEventListener("input", () => {
        saveDraft();
        void snoozeAutoResolution();
      });
      questionPanel.addEventListener("change", () => {
        saveDraft();
        void snoozeAutoResolution();
      });
      form.append(progress, autoResolution, questionPanel, actions);
      form.addEventListener("submit", async (event) => {
        event.preventDefault();
        await beforeRequestInputAction(snoozeAutoResolution);
        saveDraft();
        if (drafts[page].kind === "other" && !(drafts[page].note || "").trim()) {
          alert("Type your own answer for None of the above, or clear that selection.");
          return;
        }
        if (page + 1 < questions.length) {
          page += 1;
          wizardState.page = page;
          storeRequestInputDraft(
            requestInputDraftStorage, slug, currentThreadId, draftKey, questions, wizardState,
          );
          renderQuestion();
          return;
        }
        const answers = {};
        let unanswered = 0;
        questions.forEach((question, index) => {
          const values = encodeQuestionAnswer(question, drafts[index]);
          if (!values.length) unanswered += 1;
          answers[question.id] = {answers: values};
        });
        if (unanswered && !confirm(
          `${unanswered} ${unanswered === 1 ? "question is" : "questions are"} unanswered. Submit anyway?`,
        )) {
          return;
        }
        await respond(entry, {answers}, form);
      });
      renderQuestion();
      renderAutoResolution();
      if (!entry.isBlocking && !snoozeState.paused && !entry.autoResolveSnoozed) {
        const timer = setInterval(() => {
          if (!box.isConnected) {
            clearInterval(timer);
            return;
          }
          renderAutoResolution();
        }, 1000);
      }
      box.append(form);
    } else {
      const actions = document.createElement("div");
      actions.className = "approval-actions";
      for (const decision of entry.availableDecisions || []) {
        const button = document.createElement("button");
        button.type = "button";
        button.textContent = decision === "acceptForSession" ? "Approve for session" : decision[0].toUpperCase() + decision.slice(1);
        if (decision === "decline" || decision === "cancel") button.className = "danger";
        button.addEventListener("click", () => respond(entry, {decision}, actions));
        actions.append(button);
      }
      box.append(actions);
    }
    if (respondingPrompts.has(draftKey)) box.querySelectorAll("button, input, select, textarea").forEach(control => { control.disabled = true; });
    if (entry.recovering) {
      box.querySelectorAll("button").forEach(control => { control.disabled = true; });
      responseStatus.hidden = false;
      responseStatus.textContent = promptStatuses.get(draftKey)?.message || "Refreshing this question. Your answers are saved.";
    }
    if (promptStatuses.has(draftKey) && !respondingPrompts.has(draftKey)) {
      const refresh = document.createElement("button"); refresh.type = "button"; refresh.className = "quiet"; refresh.textContent = entry.kind === "userInput" ? "Refresh question" : "Refresh request";
      refresh.addEventListener("click", async () => {
        refresh.disabled = true;
        try {
          const restored = await recoverPrompt(entry);
          const state = restored && requestInputDrafts.get(promptDraftKey(restored))?.snooze;
          if (restored && !restored.isBlocking && state?.token === restored.token && await state.pause(true)) showPromptStatus(restored, "");
        } catch (_) {} finally { refresh.disabled = false; }
      });
      box.append(refresh);
      if (entry.recovering) {
        const dismiss = document.createElement("button"); dismiss.type = "button"; dismiss.className = "quiet"; dismiss.textContent = "Hide saved question";
        dismiss.addEventListener("click", () => { promptStatuses.delete(draftKey); pendingSignature = null; renderPendingEntries(currentPrompts); });
        box.append(dismiss);
      }
    }
    return box;
  };

  let pendingSignature = null;
  const renderPendingEntries = (entries) => {
    if (!interactive) return;
    currentPrompts = entries;
    entries = actionablePrompts();
    updateCodexWaitingIndicator();
    const keys = new Set(entries.map(promptDraftKey));
    // An empty transient snapshot cannot prove that saved answers are obsolete.
    // Keep recovery controls until the question returns or the user hides them.
    for (const [key, status] of promptStatuses) if (!keys.has(key) && status.entry.threadId === currentThreadId &&
        !entries.some(entry => entry.kind === status.entry.kind)) entries = [...entries, {...status.entry, recovering: true}];
    const signature = JSON.stringify([entries, [...promptStatuses].map(([key, status]) => [key, status.message]), [...respondingPrompts]]);
    if (signature === pendingSignature) return;
    pendingSignature = signature;
    composerView.replacePending(entries.map(renderApproval));
  };

  const pendingStatus = document.getElementById("pending-status");
  const pendingRetry = document.getElementById("pending-retry");
  const pendingNotice = conversationAssets.createRefreshNotice({render: state => {
    if (!pendingStatus || !pendingRetry) return;
    pendingStatus.hidden = !state.loading && !state.warning;
    if (state.loading) pendingStatus.querySelector("span").textContent = "Loading requests…";
    pendingRetry.hidden = !state.warning;
  }});
  let pendingRead = null, pendingRerun = false, pendingSuccessAt = -Infinity, pendingDueTimer = null;
  let pendingRetryTimer = null, pendingRetryDelay = refreshPolicy.retryInitialMs;
  const refreshPending = (force = false, manual = false) => {
    if (!codexBackend || !interactive || !client.pending || pageReads.paused || document.hidden) return Promise.resolve();
    if (pendingRead?.isCurrent()) { if (force) pendingRerun = true; return pendingRead.promise; }
    const due = 15_000 - (Date.now() - pendingSuccessAt);
    if (!force && sync?.pendingInvalidationSupported && due > 0) {
      if (pendingDueTimer === null) pendingDueTimer = setTimeout(() => { pendingDueTimer = null; void refreshPending(); }, due);
      return Promise.resolve();
    }
    clearTimeout(pendingDueTimer); pendingDueTimer = null;
    if (pendingRetryTimer !== null && !force) return Promise.resolve();
    if (pendingRetryTimer !== null) clearTimeout(pendingRetryTimer);
    pendingRetryTimer = null;
    const read = pageReads.begin(refreshPolicy.pendingDeadlineMs);
    pendingNotice.begin({manual});
    pendingRead = read;
    read.promise = client.pending({signal: read.signal}).then((entries) => {
      if (!read.isCurrent() || read.signal.aborted) return;
      if (!Array.isArray(entries)) throw new Error("Invalid request list");
      renderPendingEntries(entries);
      pendingSuccessAt = Date.now();
      pendingNotice.success();
      pendingRetryDelay = refreshPolicy.retryInitialMs;
    }).catch(error => {
      if (!read.isCurrent()) return;
      // A failed invalidation must retry on backoff, even after a recent success.
      pendingSuccessAt = -Infinity;
      pendingStatus.querySelector("span").textContent = "Requests could not be refreshed. Previously shown questions remain available.";
      pendingNotice.failure(read.error(error));
      pendingRetryTimer = setTimeout(() => { pendingRetryTimer = null; void refreshPending(); }, pendingRetryDelay);
      pendingRetryDelay = Math.min(refreshPolicy.retryMaxMs, pendingRetryDelay * 2);
    }).finally(() => {
      read.finish(); if (pendingRead !== read || !read.isCurrent()) return;
      pendingRead = null;
      if (pendingRerun) { pendingRerun = false; void refreshPending(true); }
    });
    return read.promise;
  };
  pendingRetry?.addEventListener("click", () => { void refreshPending(true, true); });

  const queuePanel = document.getElementById("queue-panel");
  const queueList = document.getElementById("queue-list");
  const queueStart = document.getElementById("queue-start");
  let queueStartInFlight = false;
  const queueWait = document.getElementById("queue-wait");
  let queueFirstSeen = new Map();

  const renderQueue = (entries) => {
    if (!queuePanel || !queueList) return;
    queueList.replaceChildren();
    // Native queue entries have no timestamp. Retain observations only for
    // this conversation and entries still present, including across reorder.
    const now = performance.now();
    queueFirstSeen = new Map(entries.map(({id}) => [id, queueFirstSeen.get(id) ?? now]));
    if (queueWait) queueWait.textContent = entries.length ? queueWaitPresentation(now - queueFirstSeen.get(entries[0].id), {
      held: executionHeld, active: threadActive, interactive, blocking: actionablePrompts().some(entry => entry.isBlocking),
    }) : "";
    for (const entry of entries) {
      const {row, text} = queuedMessageRow(document, entry.displayText ?? entry.text ?? "Queued input");
      const content = document.createElement("div");
      appendMessageModes(document, content, messageModeText("queue"));
      content.append(text);
      row.append(content);
      const remove = queuedMessageControl(document, "Remove", async () => {
        remove.disabled = true;
        try {
          await client.deleteQueued(entry.id);
          void refreshQueue(true);
          scheduleRefresh(0);
        } catch (error) {
          alert(error.message);
          remove.disabled = false;
        }
      });
      row.append(remove);
      if (entry.attachments?.length) row.append(conversationAssets.renderAttachments(entry.attachments));
      queueList.append(row);
    }
    queuePanel.hidden = entries.length === 0;
    if (queueStart) {
      queueStart.dataset.queuedSubmissionId = entries[0]?.id || "";
      queueStart.hidden = threadActive;
      queueStart.disabled = !interactive || threadActive || queueStartInFlight || liveSettingsSaving;
    }
  };

  const queueStatus = document.getElementById("queue-status");
  const queueRetry = document.getElementById("queue-retry");
  const queueNotice = conversationAssets.createRefreshNotice({render: state => {
    if (!queueStatus || !queueRetry) return;
    renderQueueReadStatus(queueStatus, queueRetry, state);
  }});
  let queueRead = null, queueRerun = false, queueRetryTimer = null, queueRetryDelay = refreshPolicy.retryInitialMs;
  const refreshQueue = (force = false, manual = false) => {
    if (!codexBackend || !interactive || !client.reconcileQueue || pageReads.paused || document.hidden) return Promise.resolve();
    if (queueRead?.isCurrent()) { if (force) queueRerun = true; return queueRead.promise; }
    if (queueRetryTimer !== null && !force) return Promise.resolve();
    if (queueRetryTimer !== null) clearTimeout(queueRetryTimer);
    queueRetryTimer = null;
    const read = pageReads.begin(refreshPolicy.queueDeadlineMs);
    queueNotice.begin({manual});
    queueRead = read;
    if (queueRetry) queueRetry.disabled = true;
    read.promise = (executionHeld ? Promise.resolve() : client.reconcileQueue({signal: read.signal})).then(() => {
      if (!read.isCurrent() || read.signal.aborted) return;
      return client.queue({signal: read.signal});
    }).then((entries) => {
      if (!read.isCurrent() || read.signal.aborted) return;
      if (!Array.isArray(entries)) throw new Error("Invalid queue");
      renderQueue(entries);
      queueNotice.success();
      queueRetryDelay = refreshPolicy.retryInitialMs;
    }).catch(error => {
      if (!read.isCurrent()) return;
      queueNotice.failure(read.error(error));
      queueRetryTimer = setTimeout(() => { queueRetryTimer = null; void refreshQueue(); }, queueRetryDelay);
      queueRetryDelay = Math.min(refreshPolicy.retryMaxMs, queueRetryDelay * 2);
    }).finally(() => {
      read.finish(); if (queueRead !== read || !read.isCurrent()) return;
      queueRead = null;
      if (queueRetry) queueRetry.disabled = false;
      if (queueRerun) { queueRerun = false; void refreshQueue(true); }
    });
    return read.promise;
  };
  queueRetry?.addEventListener("click", () => { void refreshQueue(true, true); });

  pauseConversationReads = () => {
    messageDispatcher?.pauseDiscovery();
    pauseCodexRecovery();
    clearTimeout(pendingRetryTimer); pendingRetryTimer = null;
    clearTimeout(pendingDueTimer); pendingDueTimer = null;
    clearTimeout(queueRetryTimer); queueRetryTimer = null;
    clearTimeout(historyRetryTimer); historyRetryTimer = null;
    historyRead?.finish();
    historyRead = null;
    pendingRerun = false; queueRerun = false;
    pendingNotice.cancel(); queueNotice.cancel(); detailsNotice.cancel(); historyNotice.cancel();
  };
  resumeConversationReads = () => { void refreshPending(true); void refreshQueue(true); };
  if (pageReads.paused) pauseConversationReads();

  function scheduleRefresh(delay = 200) {
    sync?.scheduleRefresh(delay);
  }

  const markMessageOutcomeUnknown = (id, error) => {
    const entry = pendingMessages.get(id);
    if (!entry || entry.state === "observed" || entry.state === "accepted") return;
    const notSent = error?.status === 503 && error.code === "message_not_sent" && error.notSent === true;
    const terminalPi = piBackend && !entry.context && notSent && error.retryable === false;
    const updated = {...entry, state: notSent ? terminalPi ? "failed" : "unsent" : "unknown",
      ...sendRetryMetadata(entry, notSent && typeof error.retryable === "boolean" ? error.retryable : undefined),
      piTerminalNotSubmitted: terminalPi || undefined, piNativePending: notSent ? undefined : entry.piNativePending};
    error.piTerminal = terminalPi;
    pendingMessages.set(id, updated);
    if (storeSendAttempt(sendAttemptStorage, slug, currentThreadId, updated) && canScheduleLegacyDeliveryRetry(updated)) deliveryRetries?.schedule(id, error);
    else deliveryRetries?.stop(id);
    renderMessageReceipts();
    scheduleRefresh(0);
  };
  const acceptMessageReceipt = (attempt, receipt, threadID = currentThreadId, operation = null) => {
    deliveryRetries?.stop(attempt.id);
    const currentBinding = threadID === currentThreadId && (client.isCurrentConversation?.() ?? true) &&
      (!attempt.codexObservation || attempt.codexObservation === body.dataset.sessionObservation);
    if (currentBinding) optionalQuestions?.ordinaryAccepted();
    const current = currentBinding ? pendingMessages.get(attempt.id) : null;
    const accepted = {
      ...attempt, ...current,
      state: current?.state === "observed" || attempt.state === "observed" ? "observed" : "accepted",
      steered: Boolean(receipt.steered), piNativePending: undefined,
      ...(codexBackend ? {confirmedMode: codexConfirmedMode(attempt, receipt)} : {}),
    };
    if (currentBinding) pendingMessages.set(attempt.id, accepted);
    // The original retry identity remains durable even when this metadata
    // update fails. Keep the known acceptance visible for this page lifetime.
    const saved = storeSendAttempt(sendAttemptStorage, slug, threadID, accepted);
    if (currentBinding) {
      clearSubmissionFailure(submissionIdentity(threadID, attempt.id), operation);
      renderMessageReceipts();
    }
    return saved;
  };

  const retryMessageReceipt = async (id, {automatic = false} = {}) => {
    if (codexBackend && isTerminalCodexSend(pendingMessages.get(id)) && !messageDispatcher?.isConfirmed(id)) return;
    if (checkingCodexReceipt(id) && !messageDispatcher?.isConfirmed(id) || !piAttemptReady(pendingMessages.get(id)) || !automatic && !canSubmitExplicitInput()) return;
    if (piBackend && pendingMessages.get(id)?.piNativePending) {
      if (!automatic) await reconcilePiPendingMessages(id);
      return;
    }
    if (piBackend && !automatic && !messageDispatcher?.entries.some(entry => entry.id === id)) {
      const attempt = pendingMessages.get(id);
      if (!attempt || attempt.context || attempt.dropped || !["unknown", "unsent"].includes(attempt.state) ||
          messageDispatcher.active || messageDispatcher.entries.length) return;
      try { messageDispatcher.capture({...attempt, action: "send", retry: true}); }
      catch (error) { showSubmissionFailure(error, submissionIdentity(currentThreadId, id)); return; }
    }
    if (automatic) {
      const attempt = pendingMessages.get(id);
      if (codexBackend && isOwnerBoundCodexSend(attempt)) return;
      if (!attempt || attempt.context || attempt.state !== "unsent" || !attempt.retryable ||
          !interactive || executionHeld || liveSettingsSaving || messageDispatchInFlight || planImplementationInFlight ||
          document.hidden || navigator.onLine === false || inFlightMessageIDs.has(id) || messageDispatcher?.threadID !== currentThreadId) return;
      // Only a legacy transient receipt needs adoption. Manual legacy status
      // checks retain their existing path; automatic retries always use FIFO.
      if (!messageDispatcher.entries.some(entry => entry.id === id)) {
        if (messageDispatcher.active || messageDispatcher.entries.length) return;
        try { messageDispatcher.capture({...attempt, action: "send", retry: true}); }
        catch (error) { showSubmissionFailure(error, submissionIdentity(currentThreadId, id)); return; }
      }
      const first = messageDispatcher.entries[0];
      if (first?.id !== id || !["unsent", "waiting"].includes(first.state)) return;
    }
    if (messageDispatcher?.threadID === currentThreadId && messageDispatcher.entries.some(entry => entry.id === id)) {
      const entry = messageDispatcher.entries.find(entry => entry.id === id);
      if (entry.state === "failed") { retryFailedMessage?.(id, entry.message); return; }
      const identity = submissionIdentity(currentThreadId, id, entry.action);
      const operation = beginSubmission(identity);
      messageDispatcher.operations.set(id, operation);
      try { await messageDispatcher.retry(id, {explicit: !automatic}); }
      catch (error) { showSubmissionFailure(error, identity, operation); }
      return;
    }
    if (!canSubmitExplicitInput() || liveSettingsSaving || messageDispatchInFlight || planImplementationInFlight || inFlightMessageIDs.has(id)) return;
    const attempt = pendingMessages.get(id);
    if (piBackend && isTerminalPiSend(attempt)) return;
    if (!attempt || attempt.dropped || !["unknown", "unsent"].includes(attempt.state) || attempt.context) return;
    const threadID = currentThreadId;
    const sendingClient = client;
    const operation = beginSubmission(submissionIdentity(threadID, id));
    // A reload after dispatch must not retain an earlier definitely-unsent label.
    if (!storeSendAttempt(sendAttemptStorage, slug, threadID, {...attempt, state: "unknown", retryable: false, codexLookupOnly: undefined})) {
      showSubmissionFailure(Object.assign(new Error("Browser storage is unavailable."), {notSent: attempt.state === "unsent"}), submissionIdentity(threadID, id), operation);
      return;
    }
    consumePiIdle();
    messageDispatchInFlight = true;
    inFlightMessageIDs.add(id);
    pendingMessages.set(id, {...attempt, dismissed: false, state: "sending"});
    renderMessageReceipts();
    updateMessageActions();
    try {
      const receipt = await sendingClient.message(attempt.message, id, true, attempt.attachmentIds || [], ...(attempt.delivery ? [attempt.delivery] : []));
      acceptMessageReceipt(attempt, receipt, threadID, operation);
    } catch (error) {
      if (threadID === currentThreadId) {
        markMessageOutcomeUnknown(id, error);
        if (!["accepted", "observed"].includes(pendingMessages.get(id)?.state)) showSubmissionFailure(error, submissionIdentity(threadID, id), operation);
      }
    } finally {
      consumePiIdle();
      inFlightMessageIDs.delete(id);
      messageDispatchInFlight = false;
      renderMessageReceipts();
      updateMessageActions();
      scheduleRefresh(0);
      acknowledgeTranscriptMessages();
      void messageDispatcher?.drain();
    }
  };

  const resendMessageReceipt = async id => {
    if (checkingCodexReceipt(id)) return;
    if (!interactive || executionHeld || liveSettingsSaving || messageDispatchInFlight || planImplementationInFlight || inFlightMessageIDs.has(id)) return;
    const threadID = currentThreadId;
    const original = pendingMessages.get(id);
    if (!original || original.piNativePending || original.dropped || original.state !== "unknown" || original.context || original.action === "queue") return;
    const receipts = loadSendAttempts(sendAttemptStorage, slug, threadID);
    if (receipts === null) {
      showSubmissionFailure(new Error("Browser storage is unavailable; another copy was not sent."), submissionIdentity(threadID, id));
      return;
    }
    if (receipts.some(entry => entry.replacementId === id)) return;
    if (original.replacementId) { await enqueueMessageCopy?.(id); return; }
    await retryMessageReceipt(id);
    const current = pendingMessages.get(id);
    if (threadID !== currentThreadId || checkingCodexReceipt(id) || !interactive || executionHeld || liveSettingsSaving || messageDispatchInFlight || planImplementationInFlight ||
        !current || current.state !== "unknown" || current.replacementId) return;
    const currentReceipts = loadSendAttempts(sendAttemptStorage, slug, threadID);
    if (currentReceipts === null) {
      showSubmissionFailure(new Error("Browser storage is unavailable; another copy was not sent."), submissionIdentity(threadID, id));
      return;
    }
    if (currentReceipts.some(entry => entry.replacementId === id)) return;
    if (!confirm("The original message may still arrive. Send another copy?")) return;
    await enqueueMessageCopy?.(id, true);
  };

  const recoverPlanAttempts = (latestTurnId) => {
    if (!interactive || executionHeld) return;
    for (const attempt of pendingMessages.values()) {
      if (["accepted", "observed"].includes(attempt.state) || inFlightMessageIDs.has(attempt.id)) continue;
      const request = planRecoveryRequest(attempt, latestTurnId);
      if (!request) continue;
      inFlightMessageIDs.add(attempt.id);
      void client.implementPlan(request).then((result) => {
        if (result.clientUserMessageId !== attempt.id) throw new Error("receipt identity changed");
        if (result.retired === true) {
          if (deleteSendAttempt(sendAttemptStorage, slug, currentThreadId, attempt.id)) pendingMessages.delete(attempt.id);
        } else if (result.turnId) {
          acceptMessageReceipt(attempt, result);
        }
      }).catch(() => {
        // Keep the original retry record visible until recovery is available.
      }).finally(() => {
        inFlightMessageIDs.delete(attempt.id);
        renderMessageReceipts();
        acknowledgeTranscriptMessages();
      });
    }
  };

  const submissionStatus = document.getElementById("message-submission-status");
  const submissionIdentity = (threadID, id, action = "send") => ({conversationID, threadID, id, action});
  let submissionFailure = null;
  let latestSubmission = null;
  const beginSubmission = identity => (latestSubmission = {...identity});
  const clearSubmissionFailure = (identity, operation = null) => {
    if (client.isCurrentConversation && !client.isCurrentConversation()) return;
    if (!submissionFailure || identity.conversationID !== conversationID || identity.threadID !== currentThreadId) return;
    if (operation) {
      if (operation !== latestSubmission) return;
    } else if (!identity.id || ["conversationID", "threadID", "id", "action"].some(key => submissionFailure[key] !== identity[key])) return;
    submissionFailure = null;
    renderComposerStatus(submissionStatus, "");
  };
  const showSubmissionFailure = (error, identity, operation = null) => {
    if (client.isCurrentConversation && !client.isCurrentConversation()) return;
    if (!submissionStatus || identity.conversationID !== conversationID || identity.threadID !== currentThreadId) return;
    if (operation && operation !== latestSubmission) return;
    submissionFailure = {...identity};
    if (codexBackend && isCodexLookupOnly(pendingMessages.get(identity.id))) error.retryable = undefined;
    const message = error.piTerminal ? "Pi did not accept this message. Edit the message or choose Send as new message." : error.deliveryConfirmed ? "Sent; delivery status could not be saved. Use Retry saving to continue." :
      conversationAssets.submissionFailurePresentation?.(error).message || error.message || "Delivery could not be confirmed. Retry the original message to check its status.";
    renderComposerStatus(submissionStatus, message, true);
  };
  const form = document.getElementById("message-form");
  if (piBackend && form) {
    form.addEventListener("submit", event => { if (!composerReady) event.preventDefault(); }, true);
    form.elements.message.addEventListener("keydown", event => {
      if (!composerReady && shouldSubmitMessage(event)) event.preventDefault();
    }, true);
  }
  bindMessageComposer = () => {
    if (!form || composerReady || !codexBackend && (!piBackend || !piPageScope.current() || !currentThreadId)) return;
    const removals = [];
    const listen = (target, type, action) => {
      if (!target) return;
      target.addEventListener(type, action);
      if (piBackend) removals.push(() => target.removeEventListener(type, action));
    };
    deactivateMessageComposer = () => {
      removals.forEach(remove => remove());
      if (piBackend) {
        for (const entry of messageDispatcher?.entries || []) deliveryRetries?.stop(entry.id);
        portalDeliveryView?.destroy(); portalDeliveryView = null;
        portalDeliveryMetadata = null; portalDeliveryBaseline = null; rearmPortalDeliverySelection = async () => false; invalidatePortalDeliveryConfirmation = () => {}; portalDeliverySender = null; portalDeliverySupported = false;
        composerReady = false;
      }
    };
    if (piBackend) {
      try { sendAttemptStorage = scopedConversationStorage(globalThis.sessionStorage, piPageScope.scope); } catch (_) {}
      requestInputDraftStorage = sendAttemptStorage;
      loadMessageReceipts();
    }
    const textarea = form.elements.message;
    let draftGeneration = 0;
    listen(textarea, "input", () => { ++draftGeneration; });
    if (codexBackend || piBackend) composerUploads = mountComposerUploads(form, conversationAssets, {
      ...(piBackend ? {client:conversationAssets.createUploadClient(`/uploads/s-${encodeURIComponent(conversationID)}`, {fetch:piPageScope.fetch, XMLHttpRequest:piPageScope.uploadXMLHttpRequest()})} : {}),
      basePath: `/uploads/s-${encodeURIComponent(conversationID)}`,
      storageKey: `workspace-portal.upload-draft.${slug}.${currentThreadId}`,
      onChange: ({ready, count}) => { composerUploadReady = ready; textarea.required = !count; updateMessageActions(); },
    });
    const interruptButton = document.getElementById("interrupt");
    let queueAttemptStorage = null;
    try { queueAttemptStorage = piBackend ? scopedConversationStorage(globalThis.localStorage, piPageScope.scope) : globalThis.localStorage; } catch (_error) {}
    const dispatchThreadID = currentThreadId, dispatchClient = client;
    const codexOwner = codexBackend && /^[0-9a-f]{64}$/.test(body.dataset.sessionObservation || "") ? body.dataset.sessionObservation : undefined;
    const dispatchCurrent = () => currentThreadId === dispatchThreadID && (dispatchClient.isCurrentConversation?.() ?? true) &&
      (!codexOwner || body.dataset.sessionObservation === codexOwner &&
        (body.dataset.conversationId || body.dataset.session) === conversationID);
    const dispatchStorageID = sendAttemptStorage?.conversationScope ?
      `pi.${encodeURIComponent(sendAttemptStorage.conversationScope)}.${encodeURIComponent(dispatchThreadID)}` : encodeURIComponent(dispatchThreadID);
    const dispatchOperations = new Map();
    let dispatchInFlightID = null, dispatchInitialized = false;
    const reconcileDispatchAttempt = (entry, {explicit, retrying, fresh}) => {
      if (!dispatchCurrent()) return entry;
      const receipts = loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID);
      const queued = requireQueueAttempts(queueAttemptStorage, slug, dispatchThreadID);
      const saved = (entry.action === "queue" ? queued : receipts)?.find(attempt => attempt.id === entry.id);
      const unknown = () => ({...entry, state: "unknown", retry: true});
      if (!receipts || !saved || saved.message !== entry.message || (saved.context || "") !== (entry.context || "") ||
          saved.delivery !== entry.delivery || saved.action && saved.action !== entry.action || saved.codexObservation !== entry.codexObservation ||
          !sameAttemptAttachments(saved.attachmentIds, entry.attachmentIds)) return unknown();
      const linked = entry.replacementId || saved.replacementId || receipts.some(attempt => attempt.replacementId === entry.id);
      const state = saved.dropped ? "unknown" : saved.piNativePending ? saved.state === "pending" ? "pending" : "unknown" : saved.state;
      if (saved.dropped || entry.dropped) return unknown();
      if (["accepted", "observed", "pending", "failed", "unsent"].includes(state) || saved.piNativePending) {
        const resolved = {...entry, ...saved, action: entry.action, state,
          ...(state === "unsent" && entry.state !== "unsent" ? {retryable: saved.retryable} : {}),
          ...(state === "failed" ? {dismissed: entry.dismissed} : {})};
        pendingMessages.set(entry.id, resolved);
        if (state === "unsent" && entry.state === "waiting" && !(codexBackend && isTerminalCodexSend(resolved))) {
          if (fresh && linked && !entry.retry) return {...resolved, state: "waiting", retry: false};
          if (entry.retry && (explicit || retrying && saved.retryable === true)) return {...resolved, state: "waiting", retry: true};
        }
        return resolved;
      }
      if (linked && !fresh && !explicit) return unknown();
      if (entry.state !== "waiting") return entry;
      if (explicit) return entry;
      // Initial and Unknown phases share the legacy receipt encoding. Only
      // matching, never-retried FIFO waiting proves no HTTP was dispatched.
      if (entry.retry || saved.retry || entry.context || ![undefined, "waiting"].includes(state)) return unknown();
      return entry;
    };
    const savePiPending = attempt => {
      if (!dispatchCurrent() || !isPiDelivery(attempt)) throw new Error("The conversation changed. Reload before checking delivery.");
      const entry = {...attempt, state: "pending", piNativePending: true, retryable: undefined, piTerminalNotSubmitted: undefined};
      if (!storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, entry)) throw new Error("Queued delivery could not be saved because browser storage is unavailable.");
      pendingMessages.set(entry.id, entry);
      clearSubmissionFailure(submissionIdentity(dispatchThreadID, entry.id), dispatchOperations.get(entry.id));
    };
    const retryableCodexRecovery = error => {
      if (error.status === 503 && error.code === "message_not_sent") return error.retryable === true;
      if (error.code === "conversation_scope_retired") return false;
      return !error.status || [404, 500, 502, 503, 504].includes(error.status) ||
        error.status === 409 && ["message_delivery_unknown", "message_pending"].includes(error.code);
    };
    const recoveryHead = () => {
      if (!codexBackend || currentThreadId !== dispatchThreadID) return null;
      const head = messageDispatcher?.head;
      const recoverable = head?.state === "unknown" || isCodexLookupOnly(head);
      if (!recoverable || !isOwnerBoundCodexSend(head) || head.action !== "send" ||
          head.replacementId || head.dropped || messageDispatcher.isConfirmed(head.id) ||
          [...pendingMessages.values()].some(entry => entry.replacementId === head.id)) return null;
      return head;
    };
    pendingCodexRecovery = recoveryHead;
    const recoveryReady = () => dispatchCurrent() && dispatchReadReady && codexMemberReady && interactive && !executionHeld &&
      !document.hidden && navigator.onLine !== false && !pageReads.paused && !liveSettingsSaving && !planImplementationInFlight;
    const codexSavedReceipt = head => {
      // The FIFO and receipt independently retain the originating owner.
      if (!dispatchCurrent() || !codexOwner || head.codexObservation !== codexOwner) return;
      const receipts = loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID);
      const saved = receipts?.find(entry => entry.id === head.id);
      if (saved && saved.codexObservation === codexOwner &&
        saved.action === "send" && !saved.context && !saved.delivery && !saved.dropped && !saved.replacementId &&
        !receipts.some(entry => entry.replacementId === head.id) &&
        saved.message === head.message && sameAttemptAttachments(saved.attachmentIds, head.attachmentIds)) return saved;
    };
    matchesCodexRecoveryReceipt = head => {
      const saved = codexSavedReceipt(head);
      return Boolean(saved && (head.state === "unsent" ? isCodexLookupOnly(saved) :
        !saved.state || saved.state === "unknown"));
    };
    const recoveryCondition = head => recoveryReady() && recoveryHead()?.id === head.id && matchesCodexRecoveryReceipt(head) ?
      `${codexOwner}/${dispatchThreadID}` : "";
    let receiptRecovery = null, readBeforeRecovery;
    codexRecoveryStopped = id => receiptRecovery?.id === id && Boolean(receiptRecovery.stopped);
    const stopCodexRecovery = () => {
      receiptRecovery.stopped = "unavailable";
      renderMessageReceipts();
    };
    pauseCodexRecovery = () => {
      if (!receiptRecovery || receiptRecovery.timer === null) return;
      clearTimeout(receiptRecovery.timer);
      receiptRecovery.timer = null;
    };
    resetCodexRecovery = status => {
      pauseCodexRecovery();
      // A denied History read followed by a fresh authorized read can regrant
      // access. An incompatible lookup remains stopped for this page.
      if ([401, 403].includes(status) && receiptRecovery?.stopped === "denied") {
        receiptRecovery.stopped = "";
        renderMessageReceipts();
      }
    };
    // Start from applied History after the fault. The same healthy read can
    // authorize subsequent receipt-only checks without requesting new History.
    checkCodexRecovery = appliedRead => {
      const head = recoveryHead();
      if (receiptRecovery?.id !== head?.id) { pauseCodexRecovery(); receiptRecovery = null; }
      if (!head) return;
      if (!receiptRecovery) {
        if (!appliedRead || appliedRead === readBeforeRecovery) return;
        receiptRecovery = {id: head.id, timer: null, due: 0, delay: refreshPolicy.retryInitialMs, stopped: ""};
      }
      const check = receiptRecovery;
      if (check.stopped || check.timer !== null || check.due === Infinity) return;
      if (!messageDispatcher.available) { stopCodexRecovery(); return; }
      if (!recoveryReady() || !messageDispatcher.canRetry(head.id)) return;
      if (!recoveryCondition(head)) { stopCodexRecovery(); return; }
      check.timer = setTimeout(async () => {
        check.timer = null;
        if (receiptRecovery !== check || !recoveryReady() || !messageDispatcher.canRetry(head.id)) return;
        if (!recoveryCondition(head)) { stopCodexRecovery(); return; }
        // Record the due time before entering drain, whose change callback can
        // run synchronously. A hold leaves this deadline available on wakeup.
        check.due = Infinity;
        try { await messageDispatcher.recover(head.id); }
        finally {
          check.due = Date.now() + check.delay;
          check.delay = Math.min(refreshPolicy.retryMaxMs, check.delay * 2);
          checkCodexRecovery();
        }
      }, Math.max(0, check.due - Date.now()));
    };
    const checkCodexReceipt = (attempt, error, entry) => {
      if (error.deliveryConfirmed) return false;
      if (recoveryHead()?.id === attempt.id) return true;
      if (!codexBackend || attempt.action !== "send" || attempt.context ||
          entry?.state !== "unknown" || !inFlightMessageIDs.has(attempt.id)) return false;
      if (attempt.retry || !retryableCodexRecovery(error)) return false;
      const id = attempt.id, operation = dispatchOperations.get(id);
      const check = {id, threadID: dispatchThreadID};
      clearCodexReceiptCheck();
      codexReceiptCheck = check;
      const stillUnknown = () => codexReceiptCheck === check && dispatchCurrent() && pendingMessages.get(id)?.state === "unknown";
      // History can prove acceptance without retrying an ambiguous mutation.
      // Keep the durable Unknown head in place while the normal reads converge.
      check.refresh = setTimeout(() => {
        if (stillUnknown() && !pageReads.paused && !document.hidden) scheduleRefresh(0);
      }, refreshPolicy.retryInitialMs);
      check.expiry = setTimeout(() => {
        const unresolved = stillUnknown();
        if (codexReceiptCheck === check) clearCodexReceiptCheck();
        if (!unresolved) return;
        renderMessageReceipts();
        showSubmissionFailure(error, submissionIdentity(dispatchThreadID, id), operation);
      }, 2 * refreshPolicy.retryInitialMs);
      return true;
    };
    const pairedDiscovery = codexBackend && body.dataset.codexMessageDiscovery === "true";
    const discoveryTurn = () => JSON.stringify([latestThreadPayload?.latestTurnId, latestThreadPayload?.status]);
    let discoverySelection;
    const discoveryFor = (head, resume) => {
      if (!isOwnerBoundCodexSend(head) || head.action !== "send" || head.retry || head.replacementId || head.dropped) return null;
      if (discoverySelection?.id !== head.id) {
        // A first explicit cold activation has its own existing submission
        // rules. Once this head starts discovery it cannot switch paths.
        if (executionHeld) return null;
        const receipts = loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID);
        if (receipts?.some(entry => entry.replacementId === head.id)) return null;
      }
      if (discoverySelection?.id !== head.id || resume) discoverySelection = {id: head.id, turn: discoveryTurn()};
      const {turn} = discoverySelection;
      return {
        matches() {
          const saved = codexSavedReceipt(head);
          return saved && !saved.state && !saved.dismissed && !saved.confirmedMode &&
            !["accepted", "observed"].includes(pendingMessages.get(head.id)?.state) &&
            codexRequestedMode(saved) === codexRequestedMode(head) && discoveryTurn() === turn;
        },
        async read(signal, current) {
          let delay = refreshPolicy.retryInitialMs, cursor = "";
          while (current()) {
            let response;
            try {
              response = await fetch(`/codex/conversations/${encodeURIComponent(conversationID)}/message/discovery`, {
                cache: "no-store", redirect: "error", signal: AbortSignal.any([signal, AbortSignal.timeout(refreshPolicy.transcriptDeadlineMs)]),
                headers: {"X-Workspace-Worker-Condition": `${codexOwner}/${dispatchThreadID}`,
                  ...(cursor ? {"X-Workspace-Message-Discovery": cursor} : {})},
              });
            } catch (_) { /* A lost read may be repeated while still waiting. */ }
            if (!current()) return false;
            if (response?.status === 200) {
              const progress = await response.json().catch(error => {
                // A broken body is a lost read. A readable invalid response stops.
                if (error instanceof SyntaxError) throw new Error("Conversation backend is unavailable.");
                return undefined;
              });
              if (!current()) return false;
              if (progress !== undefined) {
                const next = response.headers.get("X-Workspace-Message-Discovery");
                if (typeof progress?.complete !== "boolean" || Object.keys(progress).length !== 1 ||
                    (progress.complete ? next !== null : !/^[A-Za-z0-9_-]{48}$/.test(next || ""))) {
                  throw new Error("Conversation backend is unavailable.");
                }
                if (progress.complete) return true;
                cursor = next;
                delay = refreshPolicy.retryInitialMs;
                continue;
              }
            } else if (response && ![500, 502, 503, 504].includes(response.status)) {
              throw new Error(response.status === 412 ? "The selected worker changed. Reload the session." : "Conversation backend is unavailable.");
            }
            await new Promise(resolve => {
              const done = () => { clearTimeout(timer); signal.removeEventListener("abort", done); resolve(); };
              const timer = setTimeout(done, delay);
              signal.addEventListener("abort", done, {once: true});
            });
            delay = Math.min(refreshPolicy.retryMaxMs, delay * 2);
          }
          return false;
        },
      };
    };
    messageDispatcher = createMessageDispatch({
      storage: sendAttemptStorage,
      backend: piBackend ? "pi" : "codex",
      reconcile: reconcileDispatchAttempt,
      recoveryCondition,
      discoveryFor: pairedDiscovery ? discoveryFor : undefined,
      key: messageDispatchStorageKey(slug, dispatchStorageID),
      canDispatch: (attempt, explicit) => dispatchInitialized && codexMemberReady && !document.hidden && navigator.onLine !== false && !pageReads.paused &&
        (!attempt.codexObservation || attempt.codexObservation === codexOwner) &&
        piAttemptReady(attempt) && (dispatchReadReady || explicit && !piBackend && executionHeld) &&
        (explicit ? canSubmitExplicitInput() : interactive && !executionHeld) && !liveSettingsSaving && !messageDispatchInFlight && !planImplementationInFlight && dispatchCurrent() &&
        ![...pendingMessages.values()].some(entry => entry.piNativePending && entry.state === "unknown") &&
        ![...pendingMessages.values()].some(entry => entry.replacementId && !messageDispatcher.entries.some(candidate => candidate.id === entry.replacementId) &&
          !pendingMessages.get(entry.replacementId)?.dropped && !["accepted", "observed", "failed"].includes(pendingMessages.get(entry.replacementId)?.state)),
      send: (attempt, condition, lookupSignal) => {
        if (!condition && !dispatchOperations.has(attempt.id)) dispatchOperations.set(attempt.id, beginSubmission(submissionIdentity(dispatchThreadID, attempt.id, attempt.action)));
        if (!condition && attempt.action === "send" &&
            !storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, {...attempt, state: "unknown", retryable: false, codexLookupOnly: undefined})) {
          throw new Error("Browser storage is unavailable.");
        }
        consumePiIdle();
        inFlightMessageIDs.add(attempt.id);
        dispatchInFlightID = attempt.id;
        if (condition) {
          const guarded = conversationAssets.createConversationClient({id: conversationID, basePath: "/codex",
            signal: AbortSignal.any([lookupSignal, AbortSignal.timeout(35_000)]),
            fetch: async (path, options) => {
              const response = await globalThis.fetch(path, {...options, redirect: "error",
                headers: {...options.headers, "X-Workspace-Worker-Condition": condition}});
              if (response.ok && response.status !== 202) throw new Error("Message delivery could not be confirmed.");
              return response;
            }});
          return guarded.message(attempt.message, attempt.id, true, attempt.attachmentIds);
        }
        return attempt.action === "queue" ?
          dispatchClient.queueMessage(attempt.message, attempt.id, attempt.attachmentIds) :
          dispatchClient.message(attempt.message, attempt.id, Boolean(attempt.retry), attempt.attachmentIds, ...(attempt.delivery ? [attempt.delivery] : []));
      },
      pending: savePiPending,
      accepted: (attempt, receipt, {recovering = false} = {}) => {
        deliveryRetries?.stop(attempt.id);
        if (attempt.action === "queue") {
          if (!deleteQueueAttempt(queueAttemptStorage, slug, dispatchThreadID, attempt.id)) throw new Error("The queued message was accepted, but its retry record could not be cleared.");
          if (dispatchCurrent()) {
            pendingMessages.delete(attempt.id);
            optionalQuestions?.ordinaryAccepted();
            clearSubmissionFailure(submissionIdentity(dispatchThreadID, attempt.id, "queue"), dispatchOperations.get(attempt.id));
            void refreshQueue(true);
          }
        } else if (!acceptMessageReceipt(attempt, receipt, dispatchThreadID, recovering ? null : dispatchOperations.get(attempt.id))) throw new Error("The message was accepted, but its delivery status could not be saved.");
        if (dispatchCurrent()) { scheduleRefresh(0); void refreshSessionDetails(); }
      },
      changed: (entries, active) => {
        if (!active && dispatchInFlightID) {
          consumePiIdle();
          if (piBackend) scheduleRefresh(0);
          inFlightMessageIDs.delete(dispatchInFlightID); dispatchInFlightID = null;
          acknowledgeTranscriptMessages();
        }
        if (!dispatchCurrent()) { if (!active) messageDispatchInFlight = false; return; }
        messageDispatchInFlight = active || [...inFlightMessageIDs].some(id => !pendingMessages.get(id)?.context);
        for (const entry of entries) {
          const current = pendingMessages.get(entry.id);
          if (!["accepted", "observed"].includes(current?.state) && !current?.piNativePending) pendingMessages.set(entry.id, entry);
        }
        for (const id of dispatchOperations.keys()) if (!entries.some(entry => entry.id === id)) dispatchOperations.delete(id);
        renderMessageReceipts(); updateMessageActions();
      },
      failed: (error, attempt, {recovering = false} = {}) => {
        const entry = messageDispatcher.entries.find(entry => entry.id === attempt.id);
        const saved = !recovering && dispatchCurrent() && (entry?.state === "unsent" || piBackend && isTerminalPiSend(entry)) &&
          storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, entry);
        if (saved && canScheduleLegacyDeliveryRetry(entry)) deliveryRetries?.schedule(attempt.id, error);
        else deliveryRetries?.stop(attempt.id);
        if (!recovering && dispatchCurrent() && !error.deliveryConfirmed && recoveryHead()?.id === attempt.id) {
          readBeforeRecovery = transcriptActivityRead;
          pauseCodexRecovery(); receiptRecovery = null;
          dispatchReadReady = false;
        }
        if (recovering && receiptRecovery?.id === attempt.id && !retryableCodexRecovery(error)) {
          receiptRecovery.stopped = [401, 403].includes(error.status) ? "denied" : "unavailable";
        }
        if (dispatchCurrent() && (!recovering || error.deliveryConfirmed) && (error.deliveryConfirmed || !["accepted", "observed"].includes(pendingMessages.get(attempt.id)?.state)) &&
            !checkCodexReceipt(attempt, error, entry)) {
          showSubmissionFailure(error, submissionIdentity(dispatchThreadID, attempt.id, attempt.action), dispatchOperations.get(attempt.id));
        }
        if (dispatchCurrent() && !recovering) { scheduleRefresh(0); void refreshSessionDetails(); }
      },
    });
    if (pairedDiscovery) {
      listen(window, "offline", () => messageDispatcher.pauseDiscovery());
      listen(window, "online", () => { void messageDispatcher.drain(); });
    }
    messageDispatcher.threadID = dispatchThreadID;
    messageDispatcher.operations = dispatchOperations;
    const pendingCheckedAt = new Map();
    reconcilePiPendingMessages = async (id = null) => {
      if (!dispatchCurrent() || !piDeliveryReady() || !interactive || executionHeld || liveSettingsSaving ||
          document.hidden || navigator.onLine === false || planImplementationInFlight || messageDispatchInFlight) return;
      const attempt = [...pendingMessages.values()].find(entry => isPiDelivery(entry) && entry.piNativePending && !receiptEnquiries.has(entry.id) &&
        (id ? entry.id === id && ["pending", "unknown"].includes(entry.state) :
          entry.state === "pending" && Date.now() - (pendingCheckedAt.get(entry.id) || 0) >= 5000));
      if (!attempt) {
        if (!id && [...pendingMessages.values()].some(entry => entry.piNativePending && entry.state === "pending")) scheduleRefresh(5000);
        return;
      }
      pendingCheckedAt.set(attempt.id, Date.now());
      const operation = beginSubmission(submissionIdentity(dispatchThreadID, attempt.id));
      receiptEnquiries.add(attempt.id); renderMessageReceipts();
      try {
        // New-mode retry is an enquiry only: it never enqueues on a missing receipt.
        const receipt = await dispatchClient.message(attempt.message, attempt.id, true, attempt.attachmentIds || [], attempt.delivery);
        if (receipt?.clientUserMessageId !== attempt.id || !receipt.turnId) throw new Error("Pi delivery could not be confirmed.");
        if (dispatchCurrent()) {
          if (!acceptMessageReceipt(attempt, receipt, dispatchThreadID, operation)) throw new Error("Delivery status could not be saved.");
          messageDispatcher.confirm(attempt.id);
        }
      } catch (error) {
        if (dispatchCurrent() && !["accepted", "observed"].includes(pendingMessages.get(attempt.id)?.state)) {
          if (isPendingPiSend(error, attempt)) {
            try { savePiPending(attempt); messageDispatcher.releasePending(attempt.id); }
            catch (saveError) { messageDispatcher.stop(saveError); showSubmissionFailure(saveError, submissionIdentity(dispatchThreadID, attempt.id), operation); }
          } else {
            markMessageOutcomeUnknown(attempt.id, error);
            showSubmissionFailure(error, submissionIdentity(dispatchThreadID, attempt.id), operation);
          }
        }
      } finally {
        receiptEnquiries.delete(attempt.id);
        if (dispatchCurrent()) { renderMessageReceipts(); updateMessageActions(); scheduleRefresh(0); }
      }
    };
    const removeFailedAttempt = attempt => {
      if (attempt.action === "queue") return deleteQueueAttempt(queueAttemptStorage, slug, dispatchThreadID, attempt.id);
      const receipts = loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID);
      if (receipts === null) return false;
      if (receipts.some(original => original.replacementId === attempt.id)) {
        const retained = {...attempt, state: "failed", dismissed: true};
        if (!storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, retained)) return false;
        pendingMessages.set(attempt.id, retained);
        return true;
      }
      return deleteSendAttempt(sendAttemptStorage, slug, dispatchThreadID, attempt.id);
    };
    const removeUnusedAttempt = attempt => {
      // A partial write can leave a durable link/order even when its readback
      // failed. Only verified absence proves this new identity is unused.
      try {
        const receipts = loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID);
        if (!receipts || receipts.some(entry => entry.replacementId === attempt.id) || messageDispatcher.references(attempt.id)) return false;
        return removeFailedAttempt(attempt);
      } catch (_) { return false; }
    };
    const restoreMessageCopy = (original, replacement, recovering) => {
      if (!replacement || replacement.id !== original.replacementId || replacement.message !== original.message ||
          replacement.delivery !== original.delivery || !sameAttemptAttachments(replacement.attachmentIds, original.attachmentIds) || replacement.context) throw new Error("The recovery record could not be saved; another copy was not sent.");
      const ordered = messageDispatcher.entries.find(entry => entry.id === replacement.id);
      if (ordered && (ordered.action !== "send" || ordered.message !== replacement.message ||
          !sameAttemptAttachments(ordered.attachmentIds, replacement.attachmentIds))) throw new Error("The recovery record could not be saved; another copy was not sent.");
      pendingMessages.set(original.id, {...original, state: original.state || "unknown"});
      if (replacement.dropped) return;
      if (!ordered && replacement.state === "failed") {
        if (replacement.dismissed) return;
        throw new Error("The recovery record could not be saved; another copy was not sent.");
      }
      if (!ordered && ["accepted", "observed"].includes(replacement.state) && !messageDispatcher.entries.some(entry => entry.id === original.id)) return;
      if (!messageDispatcher.copy(original.id, {...replacement, action: "send", attachmentIds: [...(replacement.attachmentIds || [])], retry: recovering}, recovering)) {
        throw new Error("The recovery record could not be saved; another copy was not sent.");
      }
    };
    enqueueMessageCopy = async (id, allowNew = false) => {
      if (checkingCodexReceipt(id) || !interactive || executionHeld || liveSettingsSaving || messageDispatchInFlight || planImplementationInFlight || !dispatchCurrent()) return;
      const operation = beginSubmission(submissionIdentity(dispatchThreadID, id));
      let replacement = null;
      try {
        const receipts = loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID);
        if (receipts === null) throw new Error("Browser storage is unavailable; another copy was not sent.");
        if (receipts.some(entry => entry.replacementId === id)) return;
        let original = receipts.find(entry => entry.id === id);
        if (!original || original.piNativePending || original.dropped || ["accepted", "observed", "unsent"].includes(original.state) || original.context) return;
        const recovering = Boolean(original.replacementId);
        if (recovering) replacement = receipts.find(entry => entry.id === original.replacementId);
        else {
          if (!allowNew) return;
          if (!messageDispatcher.entries.some(entry => entry.id === id)) messageDispatcher.checkCapacity();
          replacement = {id: crypto.randomUUID(), message: original.message, state: "unsent", context: "", ...(original.delivery ? {delivery: original.delivery} : {}),
            ...(codexBackend ? {requestedMode: threadActive ? "steer" : "send"} : {}),
            attachmentIds: [...(original.attachmentIds || [])]};
          if (!storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, replacement)) throw new Error("Browser storage is unavailable; another copy was not sent.");
          original = {...original, replacementId: replacement.id};
          pendingMessages.set(original.id, {...original, state: "unknown"});
          pendingMessages.set(replacement.id, replacement);
          if (!storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, original)) throw new Error("The recovery record could not be saved; another copy was not sent.");
        }
        restoreMessageCopy(original, replacement, recovering);
        if (["accepted", "observed"].includes(replacement.state)) return;
        dispatchOperations.set(replacement.id, operation);
        if (recovering) await messageDispatcher.retry(replacement.id);
        else await messageDispatcher.drain();
      } catch (error) {
        if (replacement) removeUnusedAttempt(replacement);
        // Preserve every reachable identity; a reload can reconcile a link
        // whose order write was interrupted. Never dispatch from partial proof.
        const receipts = loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID);
        if (receipts) for (const receipt of receipts) pendingMessages.set(receipt.id, {...receipt, state: receipt.state || "unknown"});
        showSubmissionFailure(error, submissionIdentity(dispatchThreadID, id), operation);
      }
      renderMessageReceipts();
    };
    try {
      const receipts = loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID);
      if (receipts === null) throw new Error("Browser storage is unavailable; another copy was not sent.");
      // A saved drop is authoritative even if removing its dispatch entry was
      // interrupted. Finish it before copy recovery can restore any identity.
      for (const receipt of receipts.filter(entry => entry.dropped)) {
        if (!messageDispatcher.drop(receipt.id)) throw new Error("The dropped message could not be removed from the sending order.");
        pendingMessages.set(receipt.id, receipt);
      }
      for (const original of receipts.filter(entry => entry.replacementId)) {
        restoreMessageCopy(original, receipts.find(entry => entry.id === original.replacementId), true);
      }
    } catch (error) {
      messageDispatcher.stop(error);
      showSubmissionFailure(error, submissionIdentity(dispatchThreadID, null));
    }
    if (piBackend) {
      for (const attempt of loadSendAttempts(sendAttemptStorage, slug, dispatchThreadID) || []) {
        if (!isTerminalPiSend(attempt) || attempt.dropped || messageDispatcher.entries.some(entry => entry.id === attempt.id)) continue;
        try { messageDispatcher.capture({...attempt, action: "send"}); messageDispatcher.hold(attempt.id); }
        catch (error) { messageDispatcher.stop(error); }
      }
    }
    messageDispatcher.reconcile();
    for (const entry of messageDispatcher.entries) {
      if (["accepted", "observed"].includes(pendingMessages.get(entry.id)?.state)) {
        try { messageDispatcher.confirm(entry.id); } catch (error) { showSubmissionFailure(error, submissionIdentity(dispatchThreadID, entry.id, entry.action)); }
      } else pendingMessages.set(entry.id, entry);
    }
    dispatchInitialized = true;
    dropPendingMessage = id => {
      const attempt = pendingMessages.get(id);
      if (!attempt || checkingLegacyCodexReceipt(id) || attempt.piNativePending || attempt.dropped || attempt.context || attempt.action === "queue" ||
          !["waiting", "failed", "unsent", "unknown"].includes(attempt.state) ||
          !dispatchCurrent() || messageDispatcher.active ||
          messageDispatchInFlight || inFlightMessageIDs.has(id) || messageDispatcher.isConfirmed(id)) return;
      if (attempt.state === "unknown" && !confirm("Drop this message from pending sends? Codex may already have received it. This will not undo any work.")) return;
      try {
        const dropped = {...attempt, dropped: true, dismissed: true, retryable: false};
        if (!storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, dropped)) throw new Error("The message could not be dropped because browser storage is unavailable.");
        pendingMessages.set(id, dropped);
        deliveryRetries?.stop(id);
        if (!messageDispatcher.drop(id)) throw new Error("The message could not be removed from the sending order.");
        failedMessageDrafts.delete(id);
        clearSubmissionFailure(submissionIdentity(dispatchThreadID, id, "send"));
        renderMessageReceipts();
        void messageDispatcher.drain();
      } catch (error) {
        messageDispatcher.stop(error);
        showSubmissionFailure(error, submissionIdentity(dispatchThreadID, id, "send"));
      }
    };
    discardFailedMessage = id => {
      const attempt = messageDispatcher.entries[0];
      if (attempt?.id !== id || attempt.state !== "failed" || messageDispatcher.active || (attempt.queueRefused && threadActive)) return;
      try {
        if (!removeFailedAttempt(attempt)) throw new Error("The unsent message could not be discarded because browser storage is unavailable.");
        if (!messageDispatcher.discard(id)) return;
        if (!pendingMessages.get(id)?.dismissed) pendingMessages.delete(id);
        failedMessageDrafts.delete(id);
        clearSubmissionFailure(submissionIdentity(dispatchThreadID, id, attempt.action));
        renderMessageReceipts();
        void messageDispatcher.drain();
      } catch (error) {
        if (messageDispatcher.entries.some(entry => entry.id === id)) pendingMessages.set(id, attempt);
        renderMessageReceipts();
        showSubmissionFailure(error, submissionIdentity(dispatchThreadID, id, attempt.action));
      }
    };
    retryFailedMessage = (id, message, draftSnapshot = null) => {
      if (!piAttemptReady(messageDispatcher.entries[0]) || !canSubmitExplicitInput() || liveSettingsSaving) return;
      const attempt = messageDispatcher.entries[0];
      if (attempt?.id !== id || attempt.state !== "failed" || messageDispatcher.active) return;
      message = message.trim();
      let revised = null, replaced = false;
      try {
        const attachmentIds = draftSnapshot ? draftSnapshot.attachments : attempt.attachmentIds;
        if (!message && !attachmentIds.length) throw new Error("Enter a message or attach a file.");
        draftSnapshot?.validate();
        revised = {...attempt, id: crypto.randomUUID(), action: attempt.queueRefused ? "send" : attempt.action, queueRefused: undefined, message, attachmentIds: [...attachmentIds], state: "waiting", retry: false,
          codexObservation: attempt.action === "send" || attempt.queueRefused ? codexOwner : undefined,
          retryable: undefined, piTerminalNotSubmitted: undefined, piNativePending: undefined,
          ...(codexBackend ? {requestedMode: attempt.queueRefused ? "send" :
            attempt.action === "queue" ? "queue" : threadActive ? "steer" : "send", confirmedMode: undefined} : {})};
        const saved = revised.action === "queue" ? storeQueueAttempt(queueAttemptStorage, slug, dispatchThreadID, revised) :
          storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, revised);
        if (!saved) throw new Error("The edited message could not be saved because browser storage is unavailable.");
        replaced = messageDispatcher.replaceFailed(id, revised, () => removeFailedAttempt(attempt));
        if (!replaced) { removeUnusedAttempt(revised); return; }
        draftSnapshot?.detach();
        if (!pendingMessages.get(id)?.dismissed) pendingMessages.delete(id);
        failedMessageDrafts.delete(id);
        clearSubmissionFailure(submissionIdentity(dispatchThreadID, id, attempt.action));
        void messageDispatcher.drain(true);
      } catch (error) {
        if (revised) {
          // A failed removal can mean the old write happened but its readback
          // failed. Restore that original identity before cleaning the new one.
          const restored = attempt.action === "queue" ? storeQueueAttempt(queueAttemptStorage, slug, dispatchThreadID, attempt) :
            storeSendAttempt(sendAttemptStorage, slug, dispatchThreadID, attempt);
          if (replaced && restored) {
            try { replaced = !messageDispatcher.restoreFailed(revised.id, attempt); }
            catch (_) { error.keepReplacement = true; }
          }
          if (restored && !replaced && !error.keepReplacement && removeUnusedAttempt(revised)) pendingMessages.delete(revised.id);
          if (!replaced) pendingMessages.set(id, attempt);
        }
        showSubmissionFailure(error, submissionIdentity(dispatchThreadID, id, attempt.action));
      }
    };
    replaceFailedWithDraft = id => {
      if (!piAttemptReady(messageDispatcher.entries[0]) || !canSubmitExplicitInput() || liveSettingsSaving || !dispatchCurrent()) return;
      const uploads = composerUploads, draft = textarea.value, generation = draftGeneration;
      uploads?.lock(true);
      try {
        const attachments = (uploads?.ids() || []);
        const validate = () => {
          if (!dispatchCurrent() || generation !== draftGeneration || textarea.value !== draft ||
              !conversationAssets.sameAttachments((uploads?.ids() || []), attachments)) throw new Error("The message draft changed before submission.");
        };
        retryFailedMessage(id, draft, {attachments, validate, detach() {
          validate(); uploads?.clear(); textarea.value = ""; ++draftGeneration; followTranscript();
        }});
      } catch (error) { showSubmissionFailure(error, submissionIdentity(dispatchThreadID, id)); }
      finally { uploads?.lock(false); updateMessageActions(); }
    };
    let durableAttempted = false;
    // The shared delivery helper owns only admission recovery. The portal's
    // background dispatcher owns native work once this exact request is saved.
    if (piBackend && dispatchClient.deliveries && conversationAssets.mountDeliveryStatuses) {
      const panel = document.createElement("section");
      panel.className = "message-receipts codex-delivery-statuses"; panel.setAttribute("aria-label", "Saved message delivery");
      form.parentElement.insertBefore(panel, form);
      removals.push(() => panel.remove());
      let recoveryStarted = false;
      const retainedDelivery = metadata => {
        if (durableAttempted || metadata?.entries?.length) return true;
        try { return !portalDeliverySender || portalDeliverySender.pending().length > 0; }
        catch (_) { return true; }
      };
      try {
        let storage; try { storage = globalThis.localStorage; } catch (_) {}
        portalDeliverySender = conversationAssets.createDurableDeliverySender({client:dispatchClient,
          id:conversationID,durableNamespace:`portal-delivery:${conversationID}:${piPageScope.scope}`,storage,scope:piPageScope.scope});
      } catch (error) { showSubmissionFailure(error,submissionIdentity(dispatchThreadID,null,"delivery")); }
      portalDeliverySupported = true;
      portalDeliveryView = conversationAssets.mountDeliveryStatuses(panel, {client: dispatchClient, isCurrent: dispatchCurrent,
        onMetadata: (metadata, error) => {
          if (!dispatchCurrent()) return;
          portalDeliveryMetadata = metadata;
          if (metadata?.canEnqueue && !portalDeliveryBaseline) portalDeliveryBaseline = {scope:metadata.scope,selection:metadata.selection,settings:{...metadata.settings}};
          if (!metadata) {
            if (error?.status === 501 && error.code === "durable_delivery_unavailable" && !retainedDelivery(null)) portalDeliverySupported = false;
            updateMessageActions(); return;
          }
          if (portalDeliveryBaseline && (portalDeliveryBaseline.selection !== metadata.selection || portalDeliveryBaseline.scope !== metadata.scope)) {
            showSubmissionFailure(new Error("The selected conversation, settings or mode changed. Refresh before sending."),submissionIdentity(dispatchThreadID,null,"delivery"));
          }
          // A valid frozen selection with no modes explicitly denotes a retained
          // worker without checked input. Unavailable selection is not fallback.
          portalDeliverySupported = retainedDelivery(metadata) || metadata.deliveryModes.length > 0 || !metadata.selection;
          if (portalDeliverySupported && portalDeliverySender && !recoveryStarted) {
            recoveryStarted = true;
            if (!messageDispatcher.entries.length && portalDeliverySender.pending().length) {
              durableAttempted = true;
              void portalDeliverySender.recover().then(statuses => { statuses.forEach(status => portalDeliveryView?.present(status)); return portalDeliveryView?.refresh(); }).catch(error => {
                if (dispatchCurrent()) showSubmissionFailure(error,submissionIdentity(dispatchThreadID,null,"delivery"));
              });
            }
          }
          if (!currentModel && metadata.canEnqueue && !liveSettingsSaving) {
            currentModel=metadata.settings.model;currentEffort=metadata.settings.reasoningEffort || "";
            liveSettingsController?.confirm(currentModel,currentEffort);renderCodexSettingsSummary();
          }
          updateMessageActions();
        },
        onCopy: entry => { if (!textarea.value) { textarea.value = entry.message; ++draftGeneration; textarea.focus(); } },
      });
    }
    let deliveryConfirmation = 0;
    invalidatePortalDeliveryConfirmation = () => { ++deliveryConfirmation; };
    const confirmPortalDeliverySelection = async saved => {
      const revision = ++deliveryConfirmation, scope = portalDeliveryBaseline?.scope;
      const expected = {model:saved.model || currentModel,reasoningEffort:saved.reasoningEffort ?? currentEffort,
        collaborationMode:saved.collaborationMode ?? document.querySelector('#codex-mode:not([hidden]) [data-pi-mode][aria-pressed="true"]')?.dataset.piMode};
      if (!scope || !dispatchCurrent()) return false;
      try {
        const value = conversationAssets.validateDeliveryCollection(await dispatchClient.deliveries(),scope);
        if (!dispatchCurrent() || revision !== deliveryConfirmation || !value.canEnqueue ||
            value.settings.model !== expected.model || (value.settings.reasoningEffort || "") !== expected.reasoningEffort ||
            expected.collaborationMode !== undefined && value.settings.collaborationMode !== expected.collaborationMode) return false;
        portalDeliveryBaseline = {scope:value.scope,selection:value.selection,settings:{...value.settings}};
        portalDeliveryMetadata = value; renderCodexSettingsSummary(); updateMessageActions(); return true;
      } catch (_) { return false; }
    };
    rearmPortalDeliverySelection = confirmPortalDeliverySelection;
    const submitPortalDelivery = async queue => {
      if (!dispatchCurrent() || !portalDeliveryReady()) return;
      const displayed = {selection:portalDeliveryBaseline.selection,scope:portalDeliveryBaseline.scope,model:portalDeliveryBaseline.settings.model,effort:portalDeliveryBaseline.settings.reasoningEffort || "",
        mode:document.querySelector('#codex-mode:not([hidden]) [data-pi-mode][aria-pressed="true"]')?.dataset.piMode};
      const text = textarea.value, generation = draftGeneration, files = composerUploads?.ids() || [];
      const metadata = await portalDeliveryView.refresh();
      if (!metadata?.canEnqueue || metadata.selection !== displayed.selection || metadata.scope !== displayed.scope ||
          metadata.settings.model !== displayed.model || (metadata.settings.reasoningEffort || "") !== displayed.effort ||
          displayed.mode !== undefined && metadata.settings.collaborationMode !== displayed.mode) throw new Error("The selected conversation, settings or mode changed. Refresh before sending.");
      const legacy = loadSendAttempts(sendAttemptStorage,slug,dispatchThreadID);
      if (legacy === null || messageDispatcher.entries.length || legacy.some(entry => !entry.dropped && !["accepted","observed","failed"].includes(entry.state))) throw new Error("Check the original message delivery before submitting another message.");
      const delivery = queue ? "followUp" : "steer";
      if (!metadata.deliveryModes.includes(delivery)) throw new Error("The selected delivery mode is unavailable.");
      durableAttempted = true;
      const status = await portalDeliverySender.send(text,files,{selection:metadata.selection,delivery});
      if (!dispatchCurrent()) return;
      if (generation === draftGeneration && textarea.value === text && conversationAssets.sameAttachments(composerUploads?.ids() || [],files)) {
        textarea.value = ""; ++draftGeneration; composerUploads?.clear();
      }
      portalDeliveryView.present(status);
      await portalDeliveryView.refresh();
    };
    const submitMessage = async (queue) => {
      if (portalDeliverySupported) {
        try { await submitPortalDelivery(queue); }
        catch (error) { if (dispatchCurrent()) showSubmissionFailure(error,submissionIdentity(dispatchThreadID,null,"delivery")); }
        return;
      }
      if (!canSubmitExplicitInput() || liveSettingsSaving) return;
      if (!dispatchCurrent()) {
        showSubmissionFailure(new Error("The conversation changed. Refresh before sending."), submissionIdentity(currentThreadId, null, queue ? "queue" : "send"));
        return;
      }
      const threadID = currentThreadId, uploads = composerUploads;
      const generation = draftGeneration, draft = textarea.value;
      const delivery = piBackend && piInputDeliverySupported ? queue ? "followUp" : "steer" : undefined;
      const action = queue && !delivery ? "queue" : "send", message = draft.trim();
      if (!message && !(uploads?.count() || 0)) return;
      const operation = beginSubmission(submissionIdentity(threadID, null, action));
      let attempt = null, captured = false, newAttemptSaved = false;
      uploads?.lock(true);
      try {
        const attachments = (uploads?.ids() || []);
        const queueAttempts = requireQueueAttempts(queueAttemptStorage, slug, threadID);
        const sendAttempts = loadSendAttempts(sendAttemptStorage, slug, threadID);
        if (sendAttempts === null) throw new Error("Browser storage is unavailable; messages cannot be submitted safely.");
        const buffered = messageDispatcher.entries;
        const checking = pendingCodexRecovery();
        if (checking?.message === message && pendingMessages.get(checking.id)?.state !== "sending" &&
            sameAttemptAttachments(checking.attachmentIds, attachments)) return;
        const unresolved = buffered.find(entry => ["unknown", "unsent", "failed"].includes(entry.state) &&
          !inFlightMessageIDs.has(entry.id) && entry.message === message && sameAttemptAttachments(entry.attachmentIds, attachments));
        if (unresolved) {
          if (piBackend && isTerminalPiSend(unresolved)) throw Object.assign(new Error("Pi did not accept this message. Edit the message or choose Send as new message."), {piTerminal: true});
          if (unresolved.delivery !== delivery) throw new Error("This message has an unresolved submission. Check its original delivery before changing its action.");
          if (unresolved.action !== action) throw new Error("This message has an unresolved submission. Retry its original receipt before changing its action.");
          void retryMessageReceipt(unresolved.id);
          return;
        }
        // Captured equal drafts are distinct explicit submissions. Only an older
        // unresolved attempt outside this buffer is recovered by content.
        const outsideBuffer = entries => entries.filter(entry => !buffered.some(item => item.id === entry.id));
        const queued = outsideBuffer(queueAttempts).find(candidate => candidate.message === message && sameAttemptAttachments(candidate.attachmentIds, attachments));
        if (!queue && queued) throw new Error("This message has an unresolved queue submission. Use Queue next to reconcile it before sending.");
        attempt = action === "queue" ? queued : matchingSendAttempt(outsideBuffer(sendAttempts).filter(candidate => !candidate.piNativePending &&
          !["accepted", "observed"].includes(candidate.state) &&
          !["accepted", "observed"].includes(pendingMessages.get(candidate.id)?.state)), message, "", attachments);
        if (piBackend && isTerminalPiSend(attempt)) throw Object.assign(new Error("Pi did not accept this message. Edit the message or choose Send as new message."), {piTerminal: true});
        if (codexBackend && isTerminalCodexSend(attempt)) return;
        if (attempt && attempt.delivery !== delivery) throw new Error("This message has an unresolved submission. Check its original delivery before changing its action.");
        const retry = Boolean(attempt);
        attempt = {...(attempt || {id: crypto.randomUUID(), message, context: "", steered: threadActive,
          ...(codexBackend ? {requestedMode: action === "queue" ? "queue" : threadActive ? "steer" : "send"} : {}),
          ...(action === "send" && codexOwner ? {codexObservation: codexOwner} : {})}),
          action, retry, ...(delivery ? {delivery} : {}), attachmentIds: [...attachments]};
        messageDispatcher.checkCapacity();
        newAttemptSaved = !retry;
        const saved = action === "queue" ? storeQueueAttempt(queueAttemptStorage, slug, threadID, attempt) : storeSendAttempt(sendAttemptStorage, slug, threadID, attempt);
        if (!saved) throw new Error("Browser storage is unavailable; messages cannot be submitted safely.");
        captured = messageDispatcher.capture(attempt);
        if (!captured) return;
        dispatchOperations.set(attempt.id, operation);
        if (threadID !== currentThreadId || generation !== draftGeneration || textarea.value !== draft ||
            !conversationAssets.sameAttachments((uploads?.ids() || []), attachments)) throw new Error("The message draft changed before submission.");
        uploads?.clear();
        textarea.value = "";
        ++draftGeneration;
        followTranscript();
      } catch (error) {
        error.notSent = !attempt?.retry;
        if (!captured && newAttemptSaved) {
          // Capture never starts HTTP. Only this freshly created, definitely
          // unsent identity can be removed when the ordered write fails.
          const removed = removeUnusedAttempt(attempt);
          if (!removed) pendingMessages.set(attempt.id, {...attempt, state: "unknown"});
        }
        if (captured) {
          try { messageDispatcher.hold(attempt.id); } catch (_) { /* Keep the durable waiting identity. */ }
        }
        showSubmissionFailure(error, submissionIdentity(threadID, attempt?.id, action), operation);
        return;
      } finally {
        uploads?.lock(false);
        updateMessageActions();
      }
      scheduleRefresh(0);
      void messageDispatcher.drain(true);
    };
    bindComposerActions(form, listen, {
      canSubmitFromKeyboard: () => Boolean(textarea.value.trim() || composerUploads?.count()),
      submit: () => submitMessage(false), queue: () => submitMessage(true),
    });
    listen(interruptButton, "click", async () => {
      if (!dispatchCurrent() || interruptButton.disabled ||
          codexBackend && !canStopConversation() || piBackend && (!interactive || executionHeld)) return;
      const notice = stopNotice = {threadId: currentThreadId, turnId: latestThreadPayload?.latestTurnId, continued: false, confirmed: false};
      composerView?.setInterruptPending(true);
      showStopFeedback("Stopping…");
      try {
        const result = await client.interrupt();
        if (stopNotice !== notice || !dispatchCurrent()) return;
        const confirmed = stopOutcomeConfirmed(result);
        const obsolete = confirmed && notice.continued;
        notice.confirmed = confirmed && !obsolete;
        showStopFeedback(obsolete ? "" : stopOutcomeMessage(result));
      } catch (error) {
        if (stopNotice === notice && dispatchCurrent()) showStopFeedback(stopOutcomeMessage(error.stop, error), true);
      } finally {
        if (stopNotice === notice) {
          if (!notice.confirmed) stopNotice = null;
          composerView?.setInterruptPending(false);
          if (dispatchCurrent()) { updateMessageActions(); scheduleRefresh(0); }
        }
      }
    });
    composerReady = true;
    updateMessageActions();
  };
  if (codexBackend || piBackend && piPageScope.current() && currentThreadId) bindMessageComposer();

  queueStart?.addEventListener("click", async () => {
    if (liveSettingsSaving) return;
    const queuedSubmissionId = queueStart.dataset.queuedSubmissionId;
    if (!queuedSubmissionId) return;
    const identity = submissionIdentity(currentThreadId, queuedSubmissionId, "startQueue");
    const operation = beginSubmission(identity);
    queueStartInFlight = true;
    queueStart.disabled = true;
    try {
      await client.startQueue(queuedSubmissionId);
      clearSubmissionFailure(identity, operation);
      followTranscript();
    } catch (error) {
      showSubmissionFailure(error, identity, operation);
    } finally {
      queueStartInFlight = false;
      await refreshQueue(true);
      scheduleRefresh(0);
    }
  });

  const planActions = codexBackend ? document.getElementById("plan-actions") : null;
  if (planActions) document.getElementById("plan-keep-planning")?.addEventListener("click", () => {
    dismissedPlanIdentity = planIdentity(planActions.dataset.planTurnId, planActions.dataset.planSha256);
    ++planRenderGeneration;
    composerView.setPlanVisible(false, true);
  });
  async function retryPlanImplementation(id, {automatic = false} = {}) {
    if (!planActions || automatic && executionHeld) return;
    const attempt = pendingMessages.get(id);
    const match = /^plan:([^:]+):([0-9a-f]{64})$/.exec(attempt?.context || "");
    if (!attempt || !match || !canSubmitExplicitInput() || liveSettingsSaving || messageDispatchInFlight || planImplementationInFlight || inFlightMessageIDs.has(id)) return;
    const threadID = currentThreadId, sendingClient = client;
    if (!storeSendAttempt(sendAttemptStorage, slug, threadID, {...attempt, state: "unknown", retryable: false})) {
      showSubmissionFailure(new Error("Browser storage is unavailable; the request was not sent."), submissionIdentity(threadID, id));
      return;
    }
    inFlightMessageIDs.add(id);
    pendingMessages.set(id, {...attempt, state: "sending"});
    planImplementationInFlight = true;
    ++planRenderGeneration;
    renderMessageReceipts();
    try {
      const receipt = await sendingClient.implementPlan({action: "same", planContextVersion: 2,
        planTurnId: match[1], planSha256: match[2], clientUserMessageId: id});
      acceptMessageReceipt(attempt, receipt, threadID);
      if (threadID === currentThreadId) {
        recordSettingsWrite(); confirmMode("default"); followTranscript();
        dismissedPlanIdentity = planIdentity(match[1], match[2]);
        applyCurrentSettings(); scheduleRefresh(0);
      }
    } catch (error) {
      if (threadID === currentThreadId) {
        markMessageOutcomeUnknown(id, error);
        if (!["accepted", "observed"].includes(pendingMessages.get(id)?.state)) showSubmissionFailure(error, submissionIdentity(threadID, id));
      }
    } finally {
      planImplementationInFlight = false;
      inFlightMessageIDs.delete(id);
      messageDispatchInFlight = Boolean(messageDispatcher?.active) || [...inFlightMessageIDs].some(id => !pendingMessages.get(id)?.context);
      renderMessageReceipts(); updateMessageActions(); scheduleRefresh(0);
      void messageDispatcher?.drain();
    }
  }

  if (planActions) document.getElementById("plan-implement-same")?.addEventListener("click", async () => {
    if (!canSubmitExplicitInput() || recoveryWorkPending) return;
    const message = "Implement the plan.";
    const context = planActionContext(planActions.dataset.planTurnId, planActions.dataset.planSha256);
    const attempts = loadSendAttempts(sendAttemptStorage, slug, currentThreadId);
    if (attempts === null) {
      showSubmissionFailure(new Error("Browser storage is unavailable; messages cannot be submitted safely."), submissionIdentity(currentThreadId, null));
      return;
    }
    let attempt = matchingSendAttempt(attempts, message, context);
    if (!attempt) {
      attempt = {id: crypto.randomUUID(), message, steered: false, context, state: "unsent"};
      if (!storeSendAttempt(sendAttemptStorage, slug, currentThreadId, attempt)) return;
    }
    pendingMessages.set(attempt.id, attempt);
    await retryPlanImplementation(attempt.id);
  });

  deliveryRetries = conversationAssets.createDeliveryRetryScheduler({
    isCurrent: id => canScheduleLegacyDeliveryRetry(pendingMessages.get(id)),
    canRetry: id => {
      const attempt = pendingMessages.get(id);
      if (codexBackend && !attempt?.context) {
        return messageDispatcher?.threadID === currentThreadId && !inFlightMessageIDs.has(id) &&
          messageDispatcher.canRetry(id, attempt);
      }
      return (!attempt?.context || planActions) && interactive && !executionHeld && !document.hidden && navigator.onLine !== false &&
        !liveSettingsSaving && !messageDispatchInFlight && !planImplementationInFlight &&
        (attempt?.context || messageDispatcher?.threadID === currentThreadId && !messageDispatcher.active &&
          (!messageDispatcher.entries.length || messageDispatcher.entries[0].id === id));
    },
    retry: id => pendingMessages.get(id)?.context ? retryPlanImplementation(id, {automatic: true}) : retryMessageReceipt(id, {automatic: true}),
  });
  for (const entry of pendingMessages.values()) {
    if (canScheduleLegacyDeliveryRetry(entry)) deliveryRetries.schedule(entry.id, {code: "message_not_sent", notSent: true, retryable: true});
  }

  const planSessionDialog = codexBackend ? document.getElementById("plan-session-dialog") : null;
  const planSessionForm = codexBackend ? document.getElementById("plan-session-form") : null;
  let planSessionSnapshot = null;
  let planSessionDraftStorage = null;
  let planSessionCreationInFlight = false;
  try { planSessionDraftStorage = globalThis.sessionStorage; } catch (_) {}
  const planSessionIsManaged = () => Boolean(planSessionForm?.elements.team);
  const updatePlanSessionSubmitEligibility = () => updateManagedFormSubmitEligibility(
    planSessionForm, {uploadReady: true, inFlight: planSessionCreationInFlight},
  );
  const savePlanSessionDraft = () => {
    if (!planSessionForm || !planSessionSnapshot) return;
    const policy = managedDraftPolicyForStorage(planSessionForm, {
      model: planSessionForm.elements.model?.value || "",
      effort: planSessionForm.elements.effort?.value || "",
      team: planSessionForm.elements.team?.value || "",
      catalogDigest: planSessionForm.elements.catalogDigest?.value || "",
    });
    const draft = normalizeCreationDraft({
      name: planSessionForm.elements.name.value,
      browserNotificationsEnabled: planSessionForm.elements.browserNotificationsEnabled?.checked !== false,
      ...automaticGoalsCreationFields(planSessionForm),
      date: planSessionForm.elements.creationDate.value,
      provider: creationProviderValue(planSessionForm),
      ...policy,
    }, "plan");
    if (draft) {
      planSessionDraft = draft;
      storeCreationDraft(planSessionDraftStorage, planSessionDraftKey(slug, planSessionSnapshot), draft, "plan");
    }
  };
  persistPlanSessionDraft = savePlanSessionDraft;
  if (planActions) document.getElementById("plan-implement-new")?.addEventListener("click", () => {
    planSessionSnapshot = {
      planTurnId: planActions.dataset.planTurnId,
      planSha256: planActions.dataset.planSha256,
      planText: planActions.planText,
    };
    if (!planSessionIsManaged()) {
      planSessionSnapshot.model = currentModel;
      planSessionSnapshot.reasoningEffort = currentEffort;
    }
    planSessionDraft = loadCreationDraft(
      planSessionDraftStorage, planSessionDraftKey(slug, planSessionSnapshot), "plan",
    );
    managedDraftRecoveries.delete(planSessionForm);
    restoreAutomaticGoalsCreation(planSessionForm, planSessionDraft);
    if (planSessionDraft) {
      planSessionForm.elements.name.value = planSessionDraft.name;
      if (planSessionForm.elements.browserNotificationsEnabled) planSessionForm.elements.browserNotificationsEnabled.checked = planSessionDraft.browserNotificationsEnabled !== false;
      planSessionForm.elements.creationDate.value = planSessionDraft.date;
      restoreManagedCreationDrafts();
    }
    updatePlanSessionSubmitEligibility();
    void refreshCreationProvider(planSessionForm);
    planSessionDialog.showModal();
  });
  planSessionDialog?.querySelector("[data-dialog-close]")?.addEventListener("click", () => planSessionDialog.close());
  planSessionForm?.addEventListener("input", savePlanSessionDraft);
  planSessionForm?.addEventListener("change", savePlanSessionDraft);
  planSessionForm?.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (managedFormRecoveryPending(planSessionForm)) return;
    savePlanSessionDraft();
    if (!updatePlanSessionSubmitEligibility()) return;
    const controls = Array.from(planSessionForm.querySelectorAll("button, input, select"));
    controls.forEach((control) => { control.disabled = true; });
    planSessionCreationInFlight = true;
    updatePlanSessionSubmitEligibility();
    const progress = timedProgress(
      document.getElementById("plan-session-progress"), "Creating session",
    );
    try {
      const managed = planSessionIsManaged();
      const settings = planSessionCreationSettings(managed, planSessionSnapshot, {
        team: planSessionForm.elements.team?.value || "",
        catalogDigest: planSessionForm.elements.catalogDigest?.value || "",
        model: planSessionForm.elements.model?.value || "",
        effort: planSessionForm.elements.effort?.value || "",
      });
      const result = await client.implementPlan({
        action: "new",
        provider: creationProviderValue(planSessionForm),
        sensitive: Boolean(planSessionForm.elements.sensitive?.checked),
        browserNotificationsEnabled: planSessionForm.elements.browserNotificationsEnabled?.checked !== false,
        ...automaticGoalsCreationFields(planSessionForm),
        ...planSessionSnapshot,
        name: planSessionForm.elements.name.value,
        creationDate: planSessionForm.elements.creationDate.value,
        ...settings,
      });
      try { planSessionDraftStorage?.removeItem(planSessionDraftKey(slug, planSessionSnapshot)); } catch (_) {}
      progress.stop();
      location.assign(result.url);
    } catch (error) {
      progress.fail(error.message);
      controls.forEach((control) => { control.disabled = false; });
      planSessionCreationInFlight = false;
      updatePlanSessionSubmitEligibility();
    }
  });

  const {createWorkerProviderSettings, workerProviderOperationText, renderProviderOperation} = await import("/static/codex-providers.js?v=14");
  // Both settings popups share the same draft, validation and uncertain-save rules.
  function createSettingsPopup({prefix, editable, targetClient, onConfirm, onSaved, onDaybreakSaved, onBusy = () => {}, catalog = () => models, loadCatalog = null, targetKey = () => conversationID, onProviderConfirmed = () => {}, protectedOptions}) {
    if (protectedOptions) return mountProtectedSettings(protectedOptions);
    const dialog = document.getElementById(`${prefix}-settings-dialog`);
    if (!dialog) return null;
    const modelSelect = document.getElementById(`${prefix}-model`);
    const effortSelect = document.getElementById(`${prefix}-effort`);
    const status = document.getElementById(`${prefix}-settings-status`);
    const save = document.getElementById(`${prefix}-settings-save`);
    const close = document.getElementById(`${prefix}-settings-close`);
    const daybreakButton = piBackend ? null : document.getElementById(`${prefix}-daybreak`);
    const daybreakHelp = document.getElementById(`${prefix}-daybreak-help`);
    let daybreakState = null, daybreakLoad = 0, daybreakReadFailed = false;
    const pair = {model: "", effort: ""}, draft = {model: "", effort: ""};
    const providerField = document.getElementById(`${prefix}-worker-provider`);
    const providerSelect = document.getElementById(`${prefix}-provider`);
    const providerConfirmed = document.getElementById(`${prefix}-provider-confirmed`);
    const providerStatus = document.getElementById(`${prefix}-provider-status`);
    const providerSave = document.getElementById(`${prefix}-provider-save`);
    let providerSaving = false;
    let dirty = false, saving = false, notice = "", providerDirty = false, providerSelection = "";
    let providerCatalogRead = 0;
    let workerState = {}, worker = null, completedOperation = "";
    const effectiveCatalog = () => catalog();
    const validPair = () => effectiveCatalog().some(model => model.model === draft.model &&
      model.supportedReasoningEfforts?.some(option => option.reasoningEffort === draft.effort));
    const controller = {
      render() {
        const switching = ["pending", "waiting", "running", "recovery_required"].includes(workerState.operation?.state);
        const busy = saving || providerSaving, pending = workerState.pending;
        save.disabled = !editable() || busy || switching || pending || workerState.loading || !dirty || !validPair();
        if (providerSave) providerSave.disabled = !editable() || busy || switching || workerState.loading || !workerState.current || workerState.unsupported || !(providerDirty || pending);
        if (providerSelect) providerSelect.disabled = busy || switching || pending || workerState.loading || !workerState.current || workerState.unsupported;
        if (providerStatus) {
          const operation = providerCatalogSnapshot?.operation, key = targetKey();
          const accepted = workerState.operation?.operationId || workerState.requested?.operationId;
          const matching = accepted && operation?.id === accepted && operation.session === key.split("~")[0] && operation.worker === (key.split("~")[1] || "lead");
          if (matching && !workerState.error) {
            renderProviderOperation(providerStatus, operation, providerCatalogSnapshot.providers || [], "", tag => document.createElement(tag));
          } else {
            providerStatus.className = "lane-status";
            providerStatus.providerViewKey = null; providerStatus.providerElapsed = null;
            providerStatus.textContent = workerState.error || workerProviderOperationText(workerState.operation);
            providerStatus.hidden = !providerStatus.textContent;
          }
        }
        if (providerConfirmed && workerState.current) {
          const confirmed = workerState.current;
          const label = confirmed.choices.find(choice => choice.id === confirmed.providerId)?.label || confirmed.providerId;
          providerConfirmed.textContent = `Confirmed: ${label}${confirmed.inherited ? " (session default)" : " (worker selection)"}.`;
        }
        if (daybreakButton) {
          const programs = effectiveCatalog().find(entry => entry.model === pair.model)?.availableAccessPrograms;
          const available = programs?.cyber?.some(program => program === "daybreakBlue" || program === "daybreakRed") &&
            !["enrollmentRequired", "unavailableForModel"].includes(programs?.daybreakAvailability);
          const enabled = daybreakState?.daybreak === "on";
          let help = "";
          if (daybreakReadFailed) {
            help = "Could not read this worker’s Daybreak setting.";
          } else if (daybreakState && effectiveCatalog().length && !available && !enabled) {
            help = programs?.daybreakAvailability === "enrollmentRequired"
              ? "This provider requires Daybreak enrollment." : "Daybreak is unavailable for this provider and model.";
          } else if (daybreakState && pair.model && daybreakState.model !== pair.model && available) {
            help = "The saved model and Daybreak setting apply to the next direct message.";
          }
          daybreakHelp.textContent = help;
          daybreakHelp.hidden = !help;
          daybreakButton.hidden = !daybreakState && !daybreakReadFailed;
          daybreakButton.textContent = enabled ? "Disable Daybreak" : "Enable Daybreak";
          daybreakButton.disabled = !daybreakState || (!enabled && !available) || !editable() || busy || switching || pending || dirty || providerDirty;
        }
        close.disabled = busy;
        modelSelect.disabled = !editable() || busy || switching || pending || !effectiveCatalog().length;
        effortSelect.disabled = modelSelect.disabled;
        restoreDraftSelect(modelSelect, draft.model, "Selected model is unavailable");
        if (draft.model) modelSelect.value = draft.model;
        else modelSelect.selectedIndex = -1;
        populateEfforts(modelSelect, effortSelect, draft.effort);
        restoreDraftSelect(effortSelect, draft.effort, "Selected reasoning effort is unavailable");
        if (draft.effort) effortSelect.value = draft.effort;
        else effortSelect.selectedIndex = -1;
        modelSelect.disabled = !editable() || busy || switching || pending;
        effortSelect.disabled = !editable() || busy || switching || pending || !effectiveCatalog().some(model => model.model === draft.model);
        if (!saving) status.textContent = notice;
      },
      catalogRevision() { return providerCatalogRead; },
      catalogCurrent(revision) { return revision === providerCatalogRead && dialog.open; },
      catalogFailed() { notice = "Models could not be loaded. Close settings and try again."; this.render(); },
      confirm(model, effort) {
        if (!model || !effort) return;
        pair.model = model; pair.effort = effort;
        onConfirm(model, effort);
        if (!dirty && !saving) Object.assign(draft, pair);
        this.render();
      },
      modelChanged() {
        draft.model = modelSelect.value;
        const selected = effectiveCatalog().find(model => model.model === draft.model);
        if (!selected?.supportedReasoningEfforts?.some(option => option.reasoningEffort === draft.effort)) {
          draft.effort = selected?.defaultReasoningEffort || "";
        }
        notice = ""; dirty = true; this.render();
      },
      effortChanged() { draft.effort = effortSelect.value; notice = ""; dirty = true; this.render(); },
      cancel() {
        if (saving || providerSaving) return;
        Object.assign(draft, pair); notice = ""; dirty = false; providerDirty = false; ++providerCatalogRead; this.render();
      },
      async readDaybreak(client) {
        if (!daybreakButton || !client?.currentSettings) return;
        const read = ++daybreakLoad, key = targetKey();
        try {
          const value = await client.currentSettings();
          if (read !== daybreakLoad || !dialog.open || targetKey() !== key) return;
          daybreakState = value;
          daybreakReadFailed = false;
        } catch (_) {
          if (read !== daybreakLoad || !dialog.open || targetKey() !== key) return;
          daybreakState = null;
          daybreakReadFailed = true;
        }
        this.render();
      },
      open(model = pair.model, effort = pair.effort) {
        if (saving || providerSaving) return;
        pair.model = model || ""; pair.effort = effort || "";
        daybreakState = null;
        daybreakReadFailed = false;
        this.cancel(); dialog.showModal();
        const selectedClient = targetClient();
        void this.readDaybreak(selectedClient);
        if (selectedClient?.workerProvider) void worker.open(selectedClient, targetKey());
        if (loadCatalog) void loadCatalog(this);
        else if (!effectiveCatalog().length) void loadModels(dialog);
      },
      async applyProvider() {
        if (!editable() || saving || providerSaving || !workerState.current || !(providerDirty || workerState.pending) ||
            ["pending", "waiting", "running", "recovery_required"].includes(workerState.operation?.state)) return;
        providerSaving = true; this.render(); onBusy(true);
        try {await worker.change(providerSelection);}
        catch (_) { /* The single provider surface retains the exact request/error. */ }
        finally {providerSaving = false; this.render(); onBusy(false); document.dispatchEvent(new CustomEvent("workspace-worker-provider-refresh"));}
      },
      async apply() {
        if (!editable() || saving || providerSaving || workerState.pending || workerState.loading || !dirty || !validPair()) return;
        const selected = {...draft}, client = targetClient();
        if (!client) return;
        saving = true; status.textContent = "Saving settings…"; this.render(); onBusy(true);
        const accept = saved => {
          this.confirm(saved.model, saved.reasoningEffort);
          Object.assign(draft, pair); dirty = false;
          notice = !piBackend && (executionHeld || !interactive) ? "Saved for activation." : "Saved for the next turn.";
          onSaved(saved); if (providerDirty) void worker.open(client, targetKey()); else dialog.close();
        };
        try {
          const saved = await client.settings(selected.model, selected.effort);
          if (saved.model !== selected.model || saved.reasoningEffort !== selected.effort) {
            throw new Error(`${piBackend ? "Pi" : "Codex"} returned different settings; check the current thread before retrying.`);
          }
          accept(saved);
        } catch (error) {
          try {
            const observed = await client.thread();
            if (observed.model && observed.reasoningEffort) {
              this.confirm(observed.model, observed.reasoningEffort);
              if (observed.model === selected.model && observed.reasoningEffort === selected.effort &&
                  (!piBackend || observed.status === "idle" && piPageScope.current() && (client.isCurrentConversation?.() ?? true))) accept(observed);
            }
          } catch (_) { /* Keep the draft if the write outcome cannot be read. */ }
          if (dirty) notice = `The settings update could not be confirmed: ${error.message}`;
        } finally { saving = false; this.render(); onBusy(false); }
      },
    };
    worker = createWorkerProviderSettings({onChange(state) {
      workerState = state;
      if (providerField) providerField.hidden = false;
      if (!state.current && providerSelect) {providerSelect.replaceChildren(); providerConfirmed.textContent = "";}
      if (providerSelect?.parentElement) providerSelect.parentElement.hidden = state.unsupported;
      if (state.current) onProviderConfirmed(state.current);
      if (state.current) {
        if (!providerDirty || state.pending) providerSelection = state.requested ? (state.requested.inherit ? "" : state.requested.providerId) : state.current.inherited ? "" : state.current.providerId;
        if (providerSelect) {
          const inherited = document.createElement("option"); inherited.value = "";
          const defaultLabel = state.current.choices.find(choice => choice.id === state.current.defaultProviderId)?.label || state.current.defaultProviderId;
          inherited.textContent = `Session default (${defaultLabel})`;
          providerSelect.replaceChildren(inherited, ...state.current.choices.map(choice => {
            const option = document.createElement("option"); option.value = choice.id; option.textContent = choice.label; return option;
          }));
          providerSelect.value = providerSelection;
        }
        // Codex can have a saved model awaiting activation. The provider
        // reports its applied model, while the roster or transcript owns the draft.
        if (!state.pending && (piBackend || !pair.model)) controller.confirm(state.current.model, state.current.reasoningEffort);
      }
      if (state.operation?.state === "completed" && state.operation.applied && completedOperation !== state.operation.operationId) {
        completedOperation = state.operation.operationId;
        const applied = state.operation.applied;
        providerDirty = false;
        controller.confirm(applied.model, applied.reasoningEffort);
        onSaved(applied); document.dispatchEvent(new CustomEvent("workspace-provider-changed"));
        ++providerCatalogRead;
        if (loadCatalog) void loadCatalog(controller); else void loadModels(dialog);
        if (!dirty) dialog.close();
      }
      controller.render();
    }});
    providerSelect?.addEventListener("change", () => {
      providerSelection = providerSelect.value;
      const current = workerState.current;
      if (!current) return;
      providerDirty = providerSelection !== (current.inherited ? "" : current.providerId);
      controller.render();
    });
    document.addEventListener("workspace-provider-operation-observed", () => {if (dialog.open) controller.render();});
    daybreakButton?.addEventListener("click", async () => {
      if (daybreakButton.disabled || daybreakButton.hidden || !daybreakState) return;
      const enable = daybreakState.daybreak !== "on", key = targetKey(), client = targetClient();
      saving = true; controller.render(); onBusy(true);
      status.textContent = "Saving Daybreak…";
      try {
        const saved = await client.settings(undefined, undefined, undefined, enable);
        if (targetKey() !== key || saved.daybreak !== (enable ? "on" : "off")) throw new Error("Could not confirm the Daybreak setting.");
        daybreakState = saved;
        onDaybreakSaved(saved.daybreak);
        notice = enable ? "Daybreak is on for new sends. Queued messages cannot select Daybreak." : "Daybreak is off.";
      } catch (error) {
        notice = error.message;
        if (targetKey() === key) await controller.readDaybreak(client);
      } finally { saving = false; controller.render(); onBusy(false); }
    });
    providerSave?.addEventListener("click", () => {void controller.applyProvider();});
    controller.refreshProvider = () => {if (dialog.open) void worker.refresh();};
    save.addEventListener("click", () => { void controller.apply(); });
    close.addEventListener("click", () => { if (!saving && !providerSaving) {controller.cancel(); dialog.close();} });
    dialog.addEventListener("cancel", event => { if (saving || providerSaving) event.preventDefault(); else controller.cancel(); });
    dialog.addEventListener("close", () => {worker.close(); ++providerCatalogRead; controller.cancel();});
    controller.render();
    return controller;
  }
  const editButton = document.getElementById("codex-settings-open");
  const renderCodexSettingsSummary = () => {
    const summary = document.getElementById("codex-settings-summary");
    const selected = portalDeliverySupported ? portalDeliveryBaseline?.settings : null;
    if (summary) summary.textContent = [selectedWorkerProviderLabel,selected?.model || currentModel,selected ? selected.reasoningEffort : currentEffort,selected?.collaborationMode].filter(Boolean).join(" · ") || "Settings unavailable";
    if (editButton) editButton.disabled = !document.getElementById("message-form") || liveSettingsSaving;
  };
  document.addEventListener("workspace-worker-provider-observed", renderCodexSettingsSummary);
  let piSettingsModels = [], piSettingsCatalogCurrent = false, piSettingsCatalogRead = 0;
  const piSettingsEditable = () => piSettingsCatalogCurrent && piSendReady() && canSubmitExplicitInput() &&
    !threadActive && !messageDispatchInFlight && !planImplementationInFlight &&
    !messageDispatcher?.entries.length && ![...pendingMessages.values()].some(entry =>
      !entry.dropped && !["accepted", "observed"].includes(entry.state));
  const loadPiSettingsModels = async controller => {
    const selectedClient = client, revision = ++piSettingsCatalogRead, catalogRevision = controller.catalogRevision();
    piSettingsCatalogCurrent = false; controller.render();
    try {
      const available = await selectedClient.models();
      if (!controller.catalogCurrent(catalogRevision) || revision !== piSettingsCatalogRead || selectedClient !== client || (piBackend && !piPageScope.current()) ||
          !(selectedClient.isCurrentConversation?.() ?? true)) return;
      piSettingsModels = available; piSettingsCatalogCurrent = true;
      const select = document.getElementById("codex-model");
      selectModelCatalogs.set(select, available);
      select.replaceChildren(...available.map(model => {
        const option = document.createElement("option"); option.value = model.model;
        option.textContent = model.displayName || model.model; return option;
      }));
      controller.render();
    } catch (_) {
      if (controller.catalogCurrent(catalogRevision) && revision === piSettingsCatalogRead) { piSettingsModels = []; controller.catalogFailed(); }
    }
  };
  const confirmWorkerDaybreak = (address, state) => {
    ++teamSettingsGeneration;
    showWorkerDaybreak(address, state);
    if (address === (selectedMember || "lead")) {
      recordSettingsWrite();
      daybreakThread = currentThreadId;
      currentDaybreak = state;
      updateMessageActions();
      scheduleRefresh(0);
    }
  };
  liveSettingsController = createSettingsPopup({prefix: "codex",
    onDaybreakSaved: state => confirmWorkerDaybreak(selectedMember || "lead", state),
    editable: () => Boolean(document.getElementById("message-form")) && (!piBackend || piSettingsEditable()), targetClient: () => client,
    catalog: () => piSettingsModels, loadCatalog: loadPiSettingsModels,
    onProviderConfirmed(selected) {
      selectedWorkerProviderLabel = selected.choices.find(choice => choice.id === selected.providerId)?.label || selected.providerId;
      renderCodexSettingsSummary();
    },
    onConfirm(model, effort) { currentModel = model; currentEffort = effort; renderCodexSettingsSummary(); },
    onSaved(saved) { recordSettingsWrite(); scheduleRefresh(0); if (piBackend) void rearmPortalDeliverySelection(saved); },
    onBusy(busy) { if (busy) invalidatePortalDeliveryConfirmation(); liveSettingsSaving = busy; renderCodexSettingsSummary(); updateMessageActions(); applyCurrentSettings(); if (!busy) void messageDispatcher?.drain(); },
  });
  editButton?.addEventListener("click", () => liveSettingsController.open());
  renderCodexSettingsSummary();

  const teamConversation = (address, control = document.querySelector(`[data-team-settings="${address}"]`), workerCondition = "") => {
    const scope = control?.dataset.conversationScope || "", generation = control?.dataset.generation || "";
    const headers = {};
    if (workerCondition) headers["X-Workspace-Worker-Condition"] = workerCondition;
    if (scope) {
      headers["X-Workspace-Conversation-Scope"] = scope;
      headers["X-Workspace-Pi-Generation"] = generation;
    }
    return conversationAssets.createConversationClient({
      id: address === "lead" ? slug : `${slug}~${address}`, basePath: "/codex",
      fetch: (path, options = {}) => globalThis.fetch(path, {...options, headers: {...options.headers, ...headers}}),
    });
  };
  const showTeamSettings = (address, model, effort) => {
    document.querySelectorAll("[data-team-settings-summary]").forEach(summary => {
      if (summary.dataset.teamSettingsSummary === address) summary.textContent = [model, effort].filter(Boolean).join(" · ") || "Settings unavailable";
    });
    document.querySelectorAll("[data-team-settings]").forEach(button => {
      if (button.dataset.teamSettings === address) { button.dataset.model = model; button.dataset.effort = effort; }
    });
  };
  const refreshTeamLeadSettings = async () => {
    if (teamLeadSettingsRead?.isCurrent() || !document.getElementById("team")?.classList.contains("active") || pageReads.paused || document.hidden) return;
    const read = pageReads.begin(), generation = teamSettingsGeneration;
    teamLeadSettingsRead = read;
    const controls = [...document.querySelectorAll("[data-team-settings]")].filter(button => !button.disabled);
    try {
      await Promise.all(controls.map(async button => {
        const address = button.dataset.teamSettings, target = teamConversation(address, button);
        const current = () => read.isCurrent() && !read.signal.aborted && generation === teamSettingsGeneration && button.isConnected;
        let providerLabel = "", daybreak;
        try {
          const selected = await target.workerProvider({signal:read.signal});
          if (!current()) return;
          const label = selected.choices.find(choice => choice.id === selected.providerId)?.label || selected.providerId;
          providerLabel = `${label}${selected.inherited ? " (session default)" : " (worker selection)"}`;
          daybreak = selected.daybreak;
          if (!button.hasAttribute("data-deferred-model")) showTeamSettings(address, selected.model, selected.reasoningEffort);
        } catch (error) {
          if (error.code === "worker_provider_unsupported" || error.status === 501) {
            try {
              const selected = await target.provider({signal:read.signal});
              providerLabel = selected.providerLabel || selected.providerId;
            } catch (_) { /* Keep the last confirmed provider on a failed read. */ }
          }
          try {
            const observed = await target.currentSettings({signal:read.signal});
            daybreak = observed.daybreak;
            // The member's roster supplies its saved pair even when a different
            // model is still applied to the native thread.
            if (current() && (piBackend || address === "lead" && !button.hasAttribute("data-deferred-model"))) {
              showTeamSettings(address, observed.model, observed.reasoningEffort);
            }
          } catch (_) { /* No confirmed settings for this row. */ }
        }
        if (current()) setDaybreakBadge(button.closest("tr")?.querySelector("[data-team-daybreak-badge]"), daybreak);
        if (current() && providerLabel) {
          const summary = button.closest("tr")?.querySelector("[data-team-provider-summary]");
          if (summary) summary.textContent = providerLabel;
        }
      }));
    } catch (_) { /* Retain confirmed values while refresh is unavailable. */ }
    finally {read.finish(); if (teamLeadSettingsRead === read && read.isCurrent()) teamLeadSettingsRead = null;}
  };
  const allDaybreak = document.getElementById("team-daybreak-actions");
  allDaybreak?.addEventListener("click", async event => {
    const action = event.target.closest("[data-team-daybreak]");
    if (!action || action.disabled) return;
    const choice = action.dataset.teamDaybreak, enabled = choice === "on";
    const controls = [...allDaybreak.querySelectorAll("button")];
    const observation = body.dataset.sessionObservation;
    const workers = [...document.querySelectorAll("[data-current-team] [data-team-settings]")].map(button => ({
      address: button.dataset.teamSettings, ready: !button.disabled, thread: button.closest("tr")?.dataset.monitorThread,
    }));
    if (!workers.length) return;
    controls.forEach(button => { button.disabled = true; });
    const result = document.getElementById("team-daybreak-result");
    result.hidden = false;
    const failures = [];
    let confirmed = 0;
    try {
      for (const {address, ready, thread} of workers) {
        result.textContent = `Updating Daybreak for ${address}…`;
        try {
          if (!ready) throw new Error("Worker is not ready.");
          if (!observation || !thread) throw new Error("Reload the session to verify this worker.");
          const target = teamConversation(address, null, `${observation}/${thread}`);
          const current = await target.currentSettings();
          if (!current.model || ![undefined, "on", "off"].includes(current.daybreak)) throw new Error("Worker settings are unavailable.");
          let saved = current;
          if ((current.daybreak === "on") !== enabled) {
            saved = await target.settings(undefined, undefined, undefined, enabled);
            if (saved.daybreak !== choice) throw new Error("The new setting could not be confirmed.");
          }
          const row = document.querySelector(`[data-current-team] [data-team-settings="${CSS.escape(address)}"]`)?.closest("tr");
          if (observation === body.dataset.sessionObservation && row?.dataset.monitorThread === thread) {
            confirmWorkerDaybreak(address, saved.daybreak);
          }
          ++confirmed;
        } catch (error) {
          failures.push(`${address}: ${[404, 412].includes(error.status) ? "Worker unavailable. Reload the session." : error.message}`);
        }
      }
      result.textContent = `Daybreak ${choice} for ${confirmed} of ${workers.length} workers.` +
        (failures.length ? " " + failures.join(" · ") : "");
    } finally {
      controls.forEach(button => { button.disabled = false; });
      void refreshTeamLeadSettings();
    }
  });
  let teamSettingsModels = [];
  const loadTeamSettingsModels = async controller => {
    const target = teamSettingsTarget, catalogRevision = controller.catalogRevision();
    teamSettingsModels = []; controller.render();
    try {
      const available = await target.client.models();
      if (target !== teamSettingsTarget || !controller.catalogCurrent(catalogRevision)) return;
      teamSettingsModels = available;
      const select = document.getElementById("team-model");
      selectModelCatalogs.set(select, available);
      select.replaceChildren(...available.map(model => {const option = document.createElement("option");option.value=model.model;option.textContent=model.displayName||model.model;return option;}));
      controller.render();
    } catch (_) {if(target===teamSettingsTarget && controller.catalogCurrent(catalogRevision))controller.catalogFailed();}
  };
  teamSettingsController = createSettingsPopup({prefix: "team",
    onDaybreakSaved: state => confirmWorkerDaybreak(teamSettingsTarget.address, state),
    editable: () => Boolean(teamSettingsTarget), targetClient: () => teamSettingsTarget?.client,
    catalog: () => teamSettingsModels, loadCatalog: loadTeamSettingsModels,
    targetKey: () => `${slug}~${teamSettingsTarget?.address || "lead"}`,
    onConfirm(model, effort) { showTeamSettings(teamSettingsTarget.address, model, effort); },
    onBusy(busy) { if (busy) ++teamSettingsReadGeneration; },
    onSaved(saved) {
      ++teamSettingsGeneration;
      if (teamSettingsTarget.address === (selectedMember || "lead")) {
        recordSettingsWrite();
        liveSettingsController?.confirm(saved.model, saved.reasoningEffort); scheduleRefresh(0);
      }
      void refreshSessionDetails();
    },
  });
  document.addEventListener("click", async event => {
    const button = event.target.closest("[data-team-settings]");
    if (!button || button.disabled || !teamSettingsController) return;
    const address = button.dataset.teamSettings;
    const target = teamSettingsTarget = {address, client: teamConversation(address, button)};
    const generation = ++teamSettingsReadGeneration;
    document.getElementById("team-settings-title").textContent = `${address} settings`;
    teamSettingsController.open(button.dataset.model || "", button.dataset.effort || "");
    try {
      const observed = await target.client.thread();
      if (generation === teamSettingsReadGeneration && teamSettingsTarget === target && document.getElementById("team-settings-dialog").open) {
        teamSettingsController.confirm(observed.model, observed.reasoningEffort);
      }
    } catch (_) { /* Retained roster values remain editable if the read fails. */ }
  });
  document.getElementById("team-settings-dialog")?.addEventListener("close", () => { ++teamSettingsReadGeneration; });

  const forkDialog = document.getElementById("fork-dialog");
  const forkForm = document.getElementById("fork-form");
  document.getElementById("fork-open")?.addEventListener("click", () => {
    if (forkForm.dataset.inheritsSettings !== "true") void refreshCreationProvider(forkForm);
    forkDialog.showModal();
  });
  forkDialog?.querySelector("[data-dialog-close]")?.addEventListener("click", () => forkDialog.close());
  if (forkForm && (interactive || forkForm.dataset.inheritsSettings === "true")) {
    forkForm.addEventListener("submit", async (event) => {
      event.preventDefault();
      forkForm.dataset.requestLocked = "true";
      const controls = Array.from(forkForm.querySelectorAll("button, input, select"));
      controls.forEach((control) => { control.disabled = true; });
      const progress = timedProgress(document.getElementById("fork-progress"), "Creating fork");
      try {
        const result = await client.fork(
          forkForm.elements.name.value,
          forkForm.elements.creationDate.value,
          forkForm.elements.model?.value,
          forkForm.elements.effort?.value,
          Boolean(forkForm.elements.sensitive?.checked),
          forkForm.elements.browserNotificationsEnabled?.checked !== false,
          forkForm.dataset.inheritsSettings === "true" ? "" : creationProviderValue(forkForm),
          automaticGoalsCreationFields(forkForm).automaticGoals,
        );
        progress.stop();
        location.assign(result.url);
      } catch (error) {
        forkForm.dataset.requestLocked = "false";
        progress.fail(error.message);
        controls.forEach((control) => { control.disabled = false; });
      }
    });
  }

  document.getElementById("clusters")?.addEventListener("click", async (event) => {
    const control = event.target.closest("[data-cluster-action]");
    if (control) {
      const kind = control.closest("[data-cluster]").dataset.cluster, action = control.dataset.clusterAction;
      if (!interactive || control.disabled || clusterControls.get(kind)?.pending) return;
      if (action === "release" && !confirm("Release this development cluster? This stops it and deletes its persistent disks and cluster state.")) return;
      clusterControls.set(kind, {pending: true, label: {start: "Starting", stop: "Stopping", release: "Releasing"}[action], startedAt: Date.now()});
      applyClusterControls();
      const progress = setInterval(applyClusterControls, 1000);
      try {
        await client.controlCluster(kind, action);
        clusterControls.delete(kind);
      } catch (error) {
        clusterControls.set(kind, {error: error.message + " Refresh cluster status before trying again."});
      } finally {
        clearInterval(progress);
        lastClustersHTML = "";
        applyClusterControls();
        void refreshSessionDetails();
      }
      return;
    }
    const tab = event.target.closest("[data-cluster-service-tab]");
    if (tab) {
      const card = tab.closest("[data-cluster]");
      card.querySelectorAll("[data-cluster-service-tab]").forEach(candidate => {
        const selected = candidate === tab;
        candidate.classList.toggle("active", selected);
        candidate.setAttribute("aria-selected", selected ? "true" : "false");
        candidate.tabIndex = selected ? 0 : -1;
      });
      card.querySelectorAll("[data-cluster-service-panel]").forEach(panel => panel.classList.toggle("active", panel.dataset.clusterServicePanel === tab.dataset.clusterServiceTab));
    }
    const reveal = event.target.closest("[data-reveal-secret]");
    if (reveal) {
      const input = reveal.closest(".copy-row").querySelector("[data-secret-field]");
      const visible = input.type === "password";
      input.type = visible ? "text" : "password";
      reveal.title = `${visible ? "Hide" : "Reveal"} ${reveal.dataset.secretLabel}`;
      reveal.setAttribute("aria-label", reveal.title);
      reveal.setAttribute("aria-pressed", String(visible));
      reveal.querySelectorAll("[data-secret-icon]").forEach(icon => { icon.toggleAttribute("hidden", icon.dataset.secretIcon !== (visible ? "hide" : "reveal")); });
    }
  });

  let lastSyncStatus = "";
  const readCodexGoal = goal => {
    goal.started = false;
    const read = pageReads.begin();
    const signal = AbortSignal.any([goal.abort.signal, read.signal]);
    return goalMounted.then(async validSnapshot => {
      if (!goalView || !goalIsCurrent() || goal.binding !== goalBinding() || signal.aborted) return null;
      const observedEpoch = goal.epoch = goalView.capture();
      goal.started = true;
      try {
        const snapshot = await client.goal({signal});
        return {snapshot, epoch: observedEpoch, valid: validSnapshot(snapshot)};
      } catch (error) {
        return {error: read.error(error), epoch: observedEpoch};
      }
    }).finally(read.finish);
  };
  const settleCodexGoal = async goal => {
    try {
      for (;;) {
        const observation = await goal.result;
        if (codexGoalRead !== goal || goal.abort.signal.aborted || pageReads.paused || document.hidden ||
            !goalIsCurrent() || goal.binding !== goalBinding() ||
            !observation || observation.epoch !== goalView.capture()) return;
        if (goal.refreshPending) {
          // A newer hint makes this observation ineligible for Goal actions.
          // Fold overlapping hints into one follow-up on the same binding.
          codexGoalReady = false;
          goalView.refreshAccess();
          updateMessageActions();
          goal.refreshPending = false;
          goal.result = readCodexGoal(goal);
          continue;
        }
        codexGoalReady = observation.valid === true && observation.snapshot?.threadId === currentThreadId;
        const goalIdle = goal.historyStatus === "idle" || threadStatusBadge.isVerifiedIdle(currentThreadId);
        goalView.apply(observation.snapshot?.threadId === currentThreadId || observation.error ? observation :
          {error: new Error("Goal identity changed.")}, {idle: goalIdle && !currentActivityDisplay().active});
        updateMessageActions();
        return;
      }
    } finally {
      if (codexGoalRead === goal) codexGoalRead = null;
    }
  };
  const observeCodexGoal = historySignal => {
    if (!goalMounted || !goalIsCurrent()) {
      if (codexGoalRead || codexGoalReady) pauseCodexGoal();
      return null;
    }
    const binding = goalBinding(), epoch = goalView?.capture();
    if (!codexGoalRead || codexGoalRead.binding !== binding || codexGoalRead.epoch !== epoch) {
      if (codexGoalRead?.binding === binding) codexGoalRead.abort.abort();
      else if (codexGoalRead) pauseCodexGoal();
      const goal = {abort: new AbortController(), binding, epoch};
      codexGoalRead = goal;
      goal.result = readCodexGoal(goal);
    } else if (codexGoalRead.started) codexGoalRead.refreshPending = true;
    const goal = codexGoalRead;
    goal.historySignal = historySignal;
    goal.historyApplied = false;
    historySignal.addEventListener("abort", () => {
      // Sync ends its signal even after applying successful History.
      if (codexGoalRead === goal && goal.historySignal === historySignal && !goal.historyApplied) pauseCodexGoal();
    }, {once: true});
    return goal;
  };
  const restartConversationSync = () => {
  sync?.destroy();
  messageDispatcher?.pauseDiscovery();
  pauseCodexGoal();
  sync = conversationAssets.createConversationSync({
    live: interactive && !executionHeld, eventsPath: interactive && !executionHeld ? (piBackend ? piPageScope.eventsPath(client.eventsPath()) : client.eventsPath()) : null,
    read: signal => {
      const settingsGeneration = settingsWriteGeneration, epoch = piPageScope.epoch, dispatchRevision = piDispatchRevision;
      const binding = activityDisplayBinding();
      transcriptActivityRead = {signal, binding};
      const reading = pagingHelpersAvailable ?
        conversationAssets.readTranscriptPage(client, {signal, legacy: pagingUnavailable}) : client.thread({signal});
      updateCodexWork();
      // Goal-only native events invalidate this same owner even when no
      // transcript item changed. Unsupported pages perform no goal reads.
      if (codexBackend) {
        const codexGoal = observeCodexGoal(signal);
        return reading.then(payload => ({...payload, settingsGeneration, codexGoal}), error => {
          if (!signal.aborted && error.code === "transcript_reset_required") {
            if (codexBackend) clearCodexChatModes();
            codexReadingPosition?.cancel();
          }
          throw error;
        });
      }
      const goalEpoch = goalView?.capture?.();
      const goalReading = goalView ? Promise.resolve().then(() => client.goal({signal})).then(
        snapshot => ({snapshot, epoch: goalEpoch}), error => ({error, epoch: goalEpoch}),
      ) : Promise.resolve(null);
      return Promise.all([reading, goalReading]).then(([payload, goalObservation]) => {
        if (piBackend && (!piPageScope.current() || epoch !== piPageScope.epoch)) throw new Error("Session identity changed. Reload the session.");
        return {...payload, settingsGeneration, goalObservation, ...(piBackend ? {piDispatchRevision: dispatchRevision} : {})};
      });
    },
    apply: (thread, {isCurrent}) => {
      if (!isCurrent() || !transcriptActivityRead || transcriptActivityRead.signal.aborted ||
          transcriptActivityRead.binding !== activityDisplayBinding()) return;
      const appliedRead = transcriptActivityRead;
      dispatchReadReady = false;
      if (piBackend) piIdleRevision = piDeliveryRevision = null;
      const wasActive = threadActive, previousStatus = latestThreadPayload?.status;
      renderThread(thread, isCurrent);
      if (!isCurrent()) return;
      const idle = () => thread.status === "idle" || threadStatusBadge.isVerifiedIdle(currentThreadId);
      if (codexBackend) {
        if (codexGoalReady && previousStatus !== thread.status && !idle()) {
          codexGoalReady = false;
          goalView?.refreshAccess();
        }
        const goal = thread.codexGoal;
        if (goal && codexGoalRead === goal) {
          goal.historyApplied = true;
          goal.historyStatus = thread.status;
          if (!goal.observing) {
            goal.observing = true;
            void settleCodexGoal(goal);
          }
        }
      } else {
        goalView?.apply(thread.goalObservation?.snapshot?.threadId === currentThreadId || thread.goalObservation?.error ?
          thread.goalObservation : {error: new Error("Goal identity changed.")}, {idle: idle()});
      }
      goalPolicyView?.setIdle(idle());
      updateMessageActions();
      transcriptActivityRead = null;
      transcriptReadFailed = false; updateCodexWork(true);
      refreshActivityForTranscript();
      dispatchReadReady = true;
      void piWorkflows?.refresh();
      void refreshPending();
      if (wasActive !== threadActive) void refreshQueue(true);
      scheduleHistoryRepair();
      if (piBackend) {
        piInputDeliverySupported = thread.inputDelivery === true && piPageScope.current() && isCurrent();
        piIdleRevision = thread.status === "idle" && thread.piDispatchRevision === piDispatchRevision &&
          !messageDispatchInFlight && piPageScope.current() && isCurrent() ? piDispatchRevision : null;
        piDeliveryRevision = ["active", "idle"].includes(thread.status) && thread.piDispatchRevision === piDispatchRevision &&
          !messageDispatchInFlight && piPageScope.current() && isCurrent() ? piDispatchRevision : null;
        updateMessageActions();
      }
      void messageDispatcher?.drain();
      checkCodexRecovery(appliedRead);
      if (piBackend) void reconcilePiPendingMessages();
    },
    onPendingInvalidation: () => { void refreshPending(true); },
    onStateChange: state => {
      if (transcriptActivityRead && transcriptActivityRead.binding !== activityDisplayBinding()) return;
      conversationAssets.renderConnectionStatus(
        document.getElementById("conversation-connection"), state, () => sync.retry(),
      );
      if (state.status === "connected" && lastSyncStatus !== "connected") {
        void piWorkflows?.refresh();
        void refreshPending(true);
        void refreshQueue(true);
        void refreshActivity(true);
      }
      if (state.error || state.httpStatus || state.status === "offline") { transcriptActivityRead = null; transcriptReadFailed = true; updateCodexWork(true); }
      if (state.error || state.httpStatus || state.status === "offline") dispatchReadReady = false;
      const streamRecovery = lastSyncStatus === "connected" && ["syncing", "reconnecting"].includes(state.status);
      if (codexBackend && (streamRecovery || state.error || state.httpStatus || state.status === "offline")) pauseCodexGoal();
      if (codexBackend && (state.error || state.httpStatus || ["offline", "reconnecting"].includes(state.status))) {
        dispatchReadReady = false;
        if ([401, 403, 404].includes(state.httpStatus)) {
          clearCodexChatModes();
          codexReadingProjection = "";
          codexReadingPosition?.cancel();
        }
        messageDispatcher?.pauseDiscovery([401, 403, 404].includes(state.httpStatus));
        resetCodexRecovery(state.httpStatus);
      }
      if (piBackend && (state.error || state.httpStatus)) { piIdleRevision = piDeliveryRevision = null; updateMessageActions(); }
      lastSyncStatus = state.status;
    },
  });
  void refreshPending();
  void refreshQueue();
  void refreshActivity(true);
  if (interactive) loadCollaborationModes();
  };
  setInterval(() => { void refreshPending(); }, refreshPolicy.pendingMs);
  setInterval(() => { void refreshQueue(); }, refreshPolicy.queueMs);
  const recoveryPanel = document.getElementById("session-recovery");
  const resumeButton = document.getElementById("session-resume");
  const continueButton = document.getElementById("session-continue");
  const dismissRecoveryButton = document.getElementById("session-recovery-dismiss");
  let recoveryNoticeID = "", dismissedRecoveryNoticeID = "";
  let continueRequestID = null;
  try { continueRequestID = sessionStorage.getItem(`workspace-portal.continue.${slug}`); } catch (_) {}
  applyRecoveryStatus = (recovery, runtimeInteractive, badgeRead) => {
    threadStatusBadge.recovery(badgeRead, recovery);
    if (!recoveryPanel || !recovery) return;
    const wasInteractive = interactive, wasHeld = executionHeld, previousRecoveryState = recoveryState;
    interactive = runtimeInteractive === true;
    const input = recoveryInputState(recovery, interactive);
    executionHeld = input.executionHeld;
    goalView?.refreshAccess();
    goalPolicyView?.setIdle(latestThreadPayload?.status === "idle" || threadStatusBadge.isVerifiedIdle(currentThreadId));
    recoveryState = input.state;
    inputBlockedReason = input.reason;
    const labels = {stopped: "This session is stopped. Resume it to restore portal access.",
      recovering: "Restoring session access…", waiting: recovery.workKind === "queue" ? "Queued messages are paused." :
        recovery.workKind === "goal" ? "A saved goal is paused." : "This session has unfinished work.",
      active: "Session is active.", idle: "Session is ready for input.", unavailable: "Could not check whether this session is ready for input.", failed: "Session recovery failed."};
    document.getElementById("session-recovery-message").textContent = recovery.error || labels[recovery.state] || "Checking session recovery…";
    recoveryNoticeID = recovery.noticeId || "";
    if (recovery.noticeDismissed) dismissedRecoveryNoticeID = recoveryNoticeID;
    const dismissed = recovery.state === "waiting" && !recovery.error && recoveryNoticeID &&
      (recovery.noticeDismissed || dismissedRecoveryNoticeID === recoveryNoticeID);
    recoveryPanel.hidden = ["active", "idle"].includes(recovery.state) || Boolean(dismissed);
    recoveryWorkPending = recovery.state === "waiting";
    if (dismissRecoveryButton) dismissRecoveryButton.hidden = recovery.state !== "waiting" || !recoveryNoticeID || Boolean(recovery.error);
    if (recovery.state === "active" && continueRequestID) {
      try { sessionStorage.removeItem(`workspace-portal.continue.${slug}`); } catch (_) {}
      continueRequestID = null;
    }
    resumeButton.hidden = !["stopped", "failed"].includes(recovery.state);
    resumeButton.textContent = recovery.state === "failed" ? "Retry recovery" : "Resume session";
    continueButton.hidden = recovery.state !== "waiting" || Boolean(body.dataset.selectedMember);
    document.getElementById("message-send")?.toggleAttribute("disabled", !interactive);
    document.getElementById("interrupt")?.toggleAttribute("disabled", !interactive || executionHeld);
    document.getElementById("codex-settings-open")?.toggleAttribute("disabled", !interactive);
    updateMessageActions();
    applyCurrentSettings();
    if (latestThreadPayload) void renderPlanActions({...latestThreadPayload, entries: transcriptEntries});
    liveSettingsController?.render();
    if (wasInteractive !== interactive || wasHeld !== executionHeld) {
      if (!interactive || executionHeld) messageDispatcher?.pauseDiscovery(true);
      restartConversationSync();
    }
    if (recoveryState === "idle" && previousRecoveryState !== "idle") void refreshActivity(true);
    if (wasHeld && !executionHeld) void messageDispatcher?.drain();
  };
  const recoveryAction = async (operation, button) => {
    button.disabled = true;
    const badgeRead = threadStatusBadge.capture();
    try {
      let payload = {};
      if (operation === "continue") {
        if (!continueRequestID) {
          continueRequestID = crypto.randomUUID();
          sessionStorage.setItem(`workspace-portal.continue.${slug}`, continueRequestID);
        }
        payload.requestId = continueRequestID;
      }
      const result = await request(apiPath(slug, operation), {method: "POST", body: JSON.stringify(payload)});
      applyRecoveryStatus(result, operation === "continue" || interactive, badgeRead);
      void refreshSessionDetails();
    } catch (error) {
      threadStatusBadge.recovery(badgeRead, null);
      document.getElementById("session-recovery-message").textContent = error.message;
    }
    finally { button.disabled = false; }
  };
  resumeButton?.addEventListener("click", () => void recoveryAction("resume", resumeButton));
  continueButton?.addEventListener("click", () => void recoveryAction("continue", continueButton));
  dismissRecoveryButton?.addEventListener("click", async () => {
    const noticeID = recoveryNoticeID;
    const badgeRead = threadStatusBadge.capture();
    dismissRecoveryButton.disabled = true;
    try {
      const result = await request(apiPath(slug, "dismiss-recovery"), {
        method: "POST", body: JSON.stringify({noticeId: noticeID, member: body.dataset.selectedMember || undefined}),
      });
      dismissedRecoveryNoticeID = result.noticeDismissed ? result.noticeId : "";
      if (recoveryNoticeID === noticeID) applyRecoveryStatus(result, interactive, badgeRead);
      void refreshSessionDetails();
    } catch (error) {
      threadStatusBadge.recovery(badgeRead, null);
      document.getElementById("session-recovery-message").textContent = error.message;
    } finally { dismissRecoveryButton.disabled = false; }
  });
  restartConversationSync();
  void refreshSessionDetails();
})();
