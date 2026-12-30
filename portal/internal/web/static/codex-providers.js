// Provider reads share the existing catalog/visibility refresh owner.
export function createProviderPreview({request, onChange, session = "", memberSession = "", memberIdentity = "", initial = null, now = Date.now, freshnessMs = 30000, deadlineMs = 10000, retryInitialMs = 2000, retryMaxMs = 30000, includeCards = false}) {
  let catalog = null, selected = "", snapshot = null, failed = false, loading = false;
  let stopped = false, paused = false, generation = 0, catalogRead = null, catalogFailed = false;
  let memberCounts = null, confirmedMemberCounts = null, memberCountsState = memberSession ? "loading" : "unsupported", memberCountsFailed = false, memberCountsLoading = Boolean(memberSession);
  let memberRetryAt = 0, memberRetryDelay = retryInitialMs, memberCountsEpoch = 0;
  const cache = new Map(), reads = new Map(), failures = new Set();
  const hardMemberReasons = new Set(["identity_changed", "generation_changed", "route_changed", "route_unavailable", "provider_changed", "validation_failed", "unsupported_scope"]);
  const softCatalogFailure = error => error?.status >= 500 || ["AbortError", "TimeoutError", "TypeError"].includes(error?.name);
  const catalogIDs = value => {
    if (!Array.isArray(value?.providers) || typeof value.active !== "string" ||
        value.providers.some(provider => typeof provider?.id !== "string" || !provider.id) ||
        !value.providers.some(provider => provider.id === value.active)) return null;
    const ids = new Set(value.providers.map(provider => provider.id));
    return !ids.has("") ? ids : null;
  };
  const knownMemberCounts = (value, owner, ids) => {
    const revisions = value && /^\d+$/.test(value.rosterRevision || "") && /^\d+$/.test(value.bindingRevision || "");
    return value?.state === "known" && value.session === memberSession && value.identity === memberIdentity &&
      /^[0-9a-f]{64}$/.test(value.generation || "") && revisions && value.counts && typeof value.counts === "object" && !Array.isArray(value.counts) &&
      Object.keys(value.counts).length === ids.size && [...ids].every(id => Number.isInteger(value.counts[id]) && value.counts[id] >= 0) && owner;
  };
  const clearConfirmedMemberCounts = () => {memberCounts = null; confirmedMemberCounts = null;};
  const acceptKnownMemberCounts = value => {
    const sameGeneration = confirmedMemberCounts?.generation === value.generation;
    if (sameGeneration && (BigInt(value.rosterRevision) < BigInt(confirmedMemberCounts.rosterRevision) || BigInt(value.bindingRevision) < BigInt(confirmedMemberCounts.bindingRevision))) return false;
    memberCounts = value; confirmedMemberCounts = value; memberCountsState = "known"; memberCountsFailed = false; clearMemberRetry();
    return true;
  };
  const configured = () => [...new Map((catalog?.providers || []).map(provider => [provider.id, provider])).values()];
  const state = () => ({catalog, selected, snapshot, failed:failed || catalogFailed, loading, memberCounts, confirmedMemberCounts, memberCountsState, memberCountsFailed, memberCountsLoading, cards: configured().map(provider =>
    ({provider, snapshot:cache.get(provider.id)?.value || null, failed:catalogFailed || failures.has(provider.id), loading:reads.has(provider.id)}))});
  const changed = () => { if (!stopped && !paused) onChange(state()); };
  const begin = () => {
    const abort = new AbortController(), ticket = generation;
    const timer = setTimeout(() => abort.abort(), deadlineMs);
    return {signal: abort.signal, cancel: () => {clearTimeout(timer); abort.abort();},
      current: () => !stopped && !paused && ticket === generation,
      finish: () => clearTimeout(timer), promise: null};
  };
  const clearMemberRetry = () => {memberRetryAt = 0; memberRetryDelay = retryInitialMs;};
  const consumeMemberRetry = () => {memberRetryAt = 0;};
  const scheduleMemberRetry = () => {
    if (!memberSession || stopped || paused) return;
    memberRetryAt = now() + memberRetryDelay;
    memberRetryDelay = Math.min(retryMaxMs, memberRetryDelay * 2);
  };
  const retireReads = () => {for (const read of reads.values()) read.cancel(); reads.clear();};
  const retire = () => {
    ++generation; catalogRead?.cancel(); catalogRead = null; retireReads(); loading = false; memberCountsLoading = false; clearMemberRetry();
  };
  const initialIDs = catalogIDs(initial);
  if (memberSession && initialIDs && knownMemberCounts(initial.memberCounts, true, initialIDs)) {
    catalog = initial; selected = initial.active; acceptKnownMemberCounts(initial.memberCounts); memberCountsLoading = false;
  }
  const readProvider = (id, force = false) => {
    if (!id || stopped || paused) return Promise.resolve();
    const saved = cache.get(id);
    if (!force && saved && now() - saved.at < freshnessMs) {
      if (selected === id) {snapshot = saved.value; failed = failures.has(id); loading = false;}
      changed(); return Promise.resolve();
    }
    if (reads.get(id)?.current()) return reads.get(id).promise;
    const read = begin(); reads.set(id, read);
    if (selected === id) loading = true;
    changed();
    read.promise = (async () => {
      try {
        const value = await request(`/api/codex-limits?provider=${encodeURIComponent(id)}`, {signal: read.signal});
        if (!read.current() || read.signal.aborted || reads.get(id) !== read) return;
        if (value.provider?.id !== id) throw new Error("Provider limits identity changed.");
        cache.set(id, {at: now(), value}); failures.delete(id);
        if (selected === id) {snapshot = value; failed = false;}
      } catch (_) {
        if (read.current() && reads.get(id) === read) {
          failures.add(id);
          if (selected === id) {snapshot = saved?.value || null; failed = true;}
        }
      } finally {
        read.finish();
        if (reads.get(id) === read && read.current()) {
          reads.delete(id); if (selected === id) loading = false; changed();
        }
      }
    })();
    return read.promise;
  };
  const refreshPreview = (force = false) => readProvider(selected, force);
  const select = id => {
    if (!catalog?.providers.some(provider => provider.id === id)) return;
    if (!includeCards) {reads.get(selected)?.cancel(); reads.delete(selected);}
    selected = id; snapshot = cache.get(id)?.value || null; failed = failures.has(id); loading = reads.has(id);
    changed(); void refreshPreview();
  };
  const refresh = () => {
    if (stopped || paused) return Promise.resolve();
    if (catalogRead?.current()) return catalogRead.promise;
    const read = begin(), scope = session, countScope = memberSession, countIdentity = memberIdentity, countEpoch = memberCountsEpoch; catalogRead = read;
    consumeMemberRetry();
    if (countScope) memberCountsLoading = true;
    changed();
    const releaseCatalogRead = () => {
      read.finish();
      if (catalogRead === read && read.current()) {
        catalogRead = null;
        memberCountsLoading = false;
        changed();
      }
    };
    read.promise = (async () => {
      try {
        const query = new URLSearchParams();
        if (scope) query.set("session", scope);
        if (countScope && countIdentity) {query.set("memberSession", countScope); query.set("memberIdentity", countIdentity);}
        const encoded = query.toString();
        const next = await request(`/api/codex-providers${encoded ? `?${encoded}` : ""}`, {signal: read.signal});
        if (!read.current() || read.signal.aborted || countEpoch !== memberCountsEpoch || scope !== session || countScope !== memberSession || countIdentity !== memberIdentity) return;
        const providerIDs = catalogIDs(next);
        if (!providerIDs) throw new Error("Invalid provider catalog");
        const wasActive = catalog?.active;
        catalog = next; catalogFailed = false;
        if (countScope) {
          const value = next.memberCounts;
          const retainedCoverage = !confirmedMemberCounts || Object.keys(confirmedMemberCounts.counts || {}).length === providerIDs.size && [...providerIDs].every(id => Object.hasOwn(confirmedMemberCounts.counts, id));
          if (!retainedCoverage) clearConfirmedMemberCounts();
          const known = knownMemberCounts(value, countScope === memberSession && countIdentity === memberIdentity, providerIDs);
          if (known) {
            if (!acceptKnownMemberCounts(value)) {
              clearConfirmedMemberCounts(); memberCountsFailed = true; memberCountsState = "unavailable";
              scheduleMemberRetry();
            }
          } else if (value?.session === countScope && value.identity === countIdentity && ["unavailable", "unsupported"].includes(value.state)) {
            memberCountsState = value.state; memberCountsFailed = value.state === "unavailable";
            const hard = value.state === "unsupported" || hardMemberReasons.has(value.reason) || !retainedCoverage;
            if (hard) clearConfirmedMemberCounts();
            if (value.state === "unavailable" && !hard) scheduleMemberRetry();
            else clearMemberRetry();
          } else if (value == null) {
            clearConfirmedMemberCounts(); memberCountsState = "unsupported"; memberCountsFailed = false; clearMemberRetry();
          } else {
            clearConfirmedMemberCounts(); memberCountsState = "unavailable"; memberCountsFailed = true; scheduleMemberRetry();
          }
        }
        if (wasActive && wasActive !== catalog.active) {cache.clear(); failures.clear(); retireReads(); snapshot = null;}
        const ids = new Set(configured().map(provider => provider.id));
        for (const id of cache.keys()) if (!ids.has(id)) cache.delete(id);
        for (const [id, pending] of reads) if (!ids.has(id)) {pending.cancel(); reads.delete(id);}
        if (!ids.has(selected)) select(catalog.active); else changed();
        releaseCatalogRead();
        await Promise.all((includeCards ? configured().map(provider => provider.id) : [selected]).map(id => readProvider(id)));
      } catch (error) {if (read.current() && countEpoch === memberCountsEpoch) {
        const retryable = Boolean(countScope && softCatalogFailure(error));
        const retainConfirmed = Boolean(retryable && confirmedMemberCounts);
        if (!retryable) catalogFailed = true;
        if (!countScope) failed = true;
        if (countScope) {
          memberCountsState = "unavailable"; memberCountsFailed = true;
          if (retryable) {
            if (!retainConfirmed) clearConfirmedMemberCounts();
            scheduleMemberRetry();
          } else {clearConfirmedMemberCounts(); clearMemberRetry();}
        }
        changed();
      }}
      finally {releaseCatalogRead();}
    })();
    return read.promise;
  };
  return {state, select, refresh, refreshPreview,
    start() {changed(); return Promise.all((includeCards ? configured().map(provider => provider.id) : [selected]).map(id => readProvider(id)));},
    retryIfDue() {return !stopped && !paused && memberRetryAt > 0 && now() >= memberRetryAt ? refresh() : null;},
    refreshProvider: (id, force = false) => configured().some(provider => provider.id === id) ? readProvider(id, force) : Promise.resolve(),
    async setSession(value) {if (session === value) return refresh(); retire(); session=value; catalog=null; selected=""; snapshot=null; failed=false; catalogFailed=false; cache.clear(); failures.clear(); changed(); return refresh();},
    async setMemberScope(scope, identity) {if (memberSession === scope && memberIdentity === identity) return refresh(); retire(); memberSession=scope; memberIdentity=identity; clearConfirmedMemberCounts(); memberCountsState=scope ? "loading" : "unsupported"; memberCountsFailed=false; memberCountsLoading=Boolean(scope); changed(); return refresh();},
    invalidateMemberCounts() {
      ++memberCountsEpoch;
      catalogRead?.cancel(); catalogRead=null; memberCountsLoading=false;
      clearConfirmedMemberCounts(); memberCountsState=memberSession ? "unavailable" : "unsupported"; memberCountsFailed=Boolean(memberSession); clearMemberRetry(); changed();
    },
    pause() {paused=true; retire();}, resume() {paused=false; return refresh();},
    stop() {stopped=true; retire();},
  };
}

const windowLabel = minutes => minutes === 10080 ? "Weekly" : minutes === 300 ? "5h" : `${minutes}m`;
const representableEpochSeconds = value => typeof value === "number" && Number.isFinite(value) &&
  Number.isFinite(new Date(value * 1000).getTime());
export function providerUsageSummary(snapshot) {
  const windows = (snapshot?.windows || []).filter(window => typeof window.usedPercent === "number" && Number.isFinite(window.usedPercent));
  if (windows.length) {
    const window = windows.reduce((lowest, value) => value.usedPercent > lowest.usedPercent ? value : lowest);
    const remaining = Math.max(0, Math.min(100, 100 - window.usedPercent));
    return {known:true, text:`${remaining}%`, label:`${windowLabel(window.windowDurationMins)}: ${remaining}% remaining`, remaining,
      window:windowLabel(window.windowDurationMins), resetsAt:representableEpochSeconds(window.resetsAt) ? window.resetsAt : null,
      urgency:remaining <= 10 ? "critical" : remaining <= 20 ? "warning" : ""};
  }
  const quota = (snapshot?.metrics?.keyQuotas || []).find(row => typeof row.remaining_value === "number" && Number.isFinite(row.remaining_value));
  if (quota) {
    const text = `${new Intl.NumberFormat(undefined, {maximumFractionDigits:2}).format(quota.remaining_value)} ${quota.limit_type}`;
    return {known:false, text, quantity:text, label:`${text} remaining · ${quota.limit_window}${quota.model_filter ? ` · ${quota.model_filter}` : ""}`, urgency:""};
  }
  return {known:false, text:"", label:"", urgency:""};
}

export function providerResetSummary(resets, now = Date.now()) {
  if (!resets || !Number.isInteger(resets.availableCount) || resets.availableCount < 0) return {known:false, text:"", label:"", urgency:""};
  const count = `${resets.availableCount} ${resets.availableCount === 1 ? "reset" : "resets"}`;
  const finite = (resets.credits || []).filter(credit => credit.status === "available" && credit.resetType === "codexRateLimits" &&
    typeof credit.expiresAt === "number" && Number.isFinite(credit.expiresAt));
  if (!finite.length) return {known:true, text:count, label:`${count}. Expiry details may be incomplete.`, urgency:""};
  const expiry = Math.min(...finite.map(credit => credit.expiresAt)) * 1000, remaining = expiry - now;
  const duration = remaining <= 0 ? "expired" : remaining < 86400000 ? `${Math.ceil(remaining / 3600000)}h` : `${Math.ceil(remaining / 86400000)}d`;
  return {known:true, text:`${count} (${duration})`, label:`${count}. Earliest reported expiry: ${new Date(expiry).toLocaleString()}. Details may be incomplete.`,
    urgency:remaining <= 86400000 ? "critical" : remaining <= 7 * 86400000 ? "warning" : "", expiry};
}

const stages = {accepted:"Request accepted",draining:"Waiting for source readiness",preparing:"Preparing the switch","waiting-package":"Waiting for the workspace package update","waiting-creation":"Waiting for session creation","starting-provider-check":"Starting the provider check","checking-provider":"Checking provider authentication and models","locking-sessions":"Waiting for session access","capturing-settings":"Saving thread settings",quiescing:"Pausing terminal clients",pausing:"Pausing work",closing:"Closing threads",reopening:"Applying the provider",resuming:"Restoring work","resuming-work":"Resuming work","restoring-terminals":"Restoring terminal clients",complete:"Threads restored"};

const reasons = {session_identity_changed:"The retained session conversation changed",session_runtime_busy:"Another operation still holds this session",session_lifecycle_unfinished:"An earlier session operation needs recovery",target_model_catalog_unavailable:"The target model catalog could not be reached",target_model_unavailable:"A retained model is unavailable on the target provider",target_model_or_effort_unavailable:"A retained model or reasoning effort is unavailable",subscription_authentication_unavailable:"The subscription account could not be verified",cold_permissions_unsupported:"Saved permissions cannot be restored safely",named_permission_profile_unsupported:"This named permission profile is not supported for switching",retained_policy_mismatch:"Effective permissions differ from the saved team policy",native_metadata_unavailable:"Native thread metadata could not be read",thread_identity_unproved:"Thread ownership could not be verified",native_settings_resume_failed:"Native thread settings could not be loaded"};

export function providerOperationText(operation, providers, feedbackOperationId = "") {
  if (!operation || operation.dismissed) return "";
  const target = providers.find(provider => provider.id === operation.target)?.label || operation.target;
  const scope = operation.worker ? `${operation.worker} in session ${operation.session}` : operation.session ? `All workers in session ${operation.session}` : "Sessions using the workspace default";
  const progress = `${stages[operation.stage] || operation.stage || "Starting"}${operation.total > 0 ? ` (${operation.completed}/${operation.total})` : ""}${operation.thread ? ` · ${operation.thread}` : ""}`;
  const running = ["waiting", "applying"].includes(operation.phase);
  const end = running ? Date.now() : Date.parse(operation.finishedAt || operation.updatedAt || "");
  const seconds = Math.max(0, Math.floor((end - Date.parse(operation.createdAt || "")) / 1000));
  const elapsed = Number.isFinite(seconds) ? ` · ${seconds}s elapsed` : "";
  if (operation.cancelRequested && running) return `Canceling provider switch. Restoring paused terminal clients${elapsed}.`;
  const reason = operation.reason ? ` · ${reasons[operation.reason] || operation.reason.replaceAll("_", " ")}` : "";
  if (operation.phase === "waiting") return `${scope}: switching to ${target}. ${progress}${elapsed}.${operation.blockers?.length ? ` ${operation.blockers.join(" ")}` : ""}`;
  if (operation.phase === "applying") return `${scope}: switching to ${target}. ${progress}${elapsed}${reason}`;
  if (operation.phase === "applied") return operation.message || `${scope} now ${operation.session ? "uses" : "use"} ${target}.`;
  // Terminal cancellation receipts outlive the popup that initiated the action.
  if (operation.phase === "canceled") return feedbackOperationId && operation.id === feedbackOperationId ? "Provider switch canceled." : "";
  return `${operation.message || "Provider switch failed. Retry after checking its progress."}${operation.stage ? ` ${progress}${elapsed}${reason}` : ""}`;
}

export function providerOperationView(operation, providers, feedbackOperationId = "") {
  const summary = providerOperationText(operation, providers, feedbackOperationId);
  if (!summary) return null;
  const running = ["waiting", "applying"].includes(operation.phase);
  const finish = running ? Date.now() : Date.parse(operation.finishedAt || operation.updatedAt || "");
  const seconds = Math.max(0, Math.floor((finish - Date.parse(operation.createdAt || "")) / 1000));
  const elapsed = Number.isFinite(seconds) ? (seconds < 60 ? `${seconds}s` : `${Math.floor(seconds / 60)}m ${seconds % 60}s`) : "";
  const target = providers.find(provider => provider.id === operation.target)?.label || operation.target;
  const title = operation.cancelRequested && running ? "Canceling provider switch" :
    ({failed:"Provider switch failed", "recovery-required":"Provider switch paused", applied:"Provider changed", canceled:"Provider switch canceled."}[operation.phase] || `Switching to ${target}`);
  return {
    title, target, scope: operation.worker ? `${operation.worker} in session ${operation.session}` : operation.session ? `All workers in session ${operation.session}` : "Sessions using the workspace default",
    message: operation.message || "", stage: stages[operation.stage] || operation.stage || "",
    count: operation.total > 0 ? `${operation.completed || 0} of ${operation.total}` : "",
    thread: operation.thread || "", threadLabel: operation.threadLabel || "",
    reason: reasons[operation.reason] || operation.reason?.replaceAll("_", " ") || "",
    blockers: operation.blockers || [], elapsed, phase: operation.phase,
  };
}

export function renderProviderOperation(container, operation, providers, feedbackOperationId, createElement) {
  const view = providerOperationView(operation, providers, feedbackOperationId);
  const key = JSON.stringify(view && {...view, elapsed: ""});
  container.hidden = !view;
  if (container.providerViewKey === key) {
    if (container.providerElapsed) container.providerElapsed.textContent = view.elapsed;
    return;
  }
  container.providerViewKey = key;
  container.providerElapsed = null;
  container.replaceChildren();
  if (!view) return;
  container.className = `provider-operation ${["failed", "recovery-required"].includes(view.phase) ? "error" : ""}`;
  const node = (tag, text) => { const element = createElement(tag); element.textContent = text; return element; };
  container.append(node("strong", view.title));
  if (view.message && view.message !== view.title) container.append(node("p", view.message));
  const facts = createElement("dl");
  const fact = (label, value) => {
    if (!value) return null;
    const definition = node("dd", value);
    facts.append(node("dt", label), definition);
    return definition;
  };
  fact("Applies to", view.scope);
  fact("Provider", view.target);
  fact("Step", view.stage);
  fact("Threads completed", view.count);
  fact("Current thread", view.threadLabel || (view.thread ? "Retained thread" : ""));
  container.providerElapsed = fact("Elapsed", view.elapsed);
  if (container.providerElapsed) container.providerElapsed.setAttribute("aria-live", "off");
  container.append(facts);
  if (view.reason) container.append(node("p", view.reason));
  if (view.blockers.length) {
    const blockers = createElement("ul");
    for (const blocker of view.blockers) blockers.append(node("li", blocker));
    container.append(blockers);
  }
  if (view.thread) {
    const details = createElement("details");
    details.append(node("summary", "Technical details"), node("code", view.thread));
    container.append(details);
  }
}

export function workerProviderOperationText(operation) {
  if (!operation) return "";
  if (operation.reason === "switch_in_progress") return "Another provider switch is in progress. Check Provider and limits. When the switch finishes, reopen settings and try again.";
  if (operation.reason === "operation_superseded") return "A later provider request replaced this result. Reload settings to see the current selection.";
  if (operation.reason === "operation_result_unavailable") return "This result could not be confirmed. Reload settings to see the current selection.";
  return ({pending:"Provider request accepted. The confirmed provider is shown until the switch finishes.",
    waiting:"Waiting to switch this worker. The confirmed provider is shown until the switch finishes.",
    running:"Switching this worker. The confirmed provider is shown until the switch finishes.",
    completed:"Provider changed.", failed:"The provider switch failed. Check Provider and limits for details.",
    recovery_required:"The provider switch needs recovery. Open Provider and limits to retry the accepted switch.",
    cancelled:"Provider switch canceled."})[operation.state] || "Provider switch status is unavailable.";
}

// Shares the settings dialog's refresh cycle; it starts no polling or background
// tasks. A pending/uncertain request keeps its original ID and exact intent.
export function createWorkerProviderSettings({onChange, randomUUID = () => crypto.randomUUID()}) {
  let generation = 0, selectedClient = null, scope = "", current = null, operation = null;
  let loading = false, unsupported = false, error = "";
  const attempts = new Map();
  const state = () => ({current, operation, loading, unsupported, error, requested:attempts.get(scope),
    pending: Boolean(attempts.get(scope) && !["completed", "failed", "cancelled"].includes(operation?.state))});
  const changed = () => onChange(state());
  const active = (ticket, client) => ticket === generation && client === selectedClient;
  const observeOperation = async (ticket, client) => {
    const attempt = attempts.get(scope);
    if (!attempt) return;
    const value = await client.workerProviderOperation(attempt.operationId);
    if (!active(ticket, client)) return;
    operation = value;
    if (value.state === "completed" && value.applied) current = value.applied;
    if (["completed", "failed", "cancelled"].includes(value.state)) attempts.delete(scope);
  };
  const controller = {
    state,
    async open(client, key) {
      const ticket = ++generation;
      selectedClient = client; scope = key; current = operation = null;
      loading = true; unsupported = false; error = ""; changed();
      try {
        const value = await client.workerProvider();
        if (!active(ticket, client)) return;
        current = value;
        await observeOperation(ticket, client);
      } catch (failure) {
        if (!active(ticket, client)) return;
        unsupported = failure.code === "worker_provider_unsupported" || failure.status === 501;
        error = unsupported ? "Provider changes are unavailable for this worker." : failure.message;
      } finally {
        if (active(ticket, client)) {loading = false; changed();}
      }
    },
    async models(providerId) {
      const ticket = generation, client = selectedClient;
      const available = await client.workerProviderModels(providerId);
      return active(ticket, client) ? available : null;
    },
    async change(selection, settings = {}) {
      const client = selectedClient, key = scope;
      if (!current || !client) throw new Error("Reload the worker settings before switching provider.");
      const intent = {expectedRevision: current.revision,
        ...(selection ? {providerId:selection} : {inherit:true}), ...settings};
      let attempt = attempts.get(key);
      if (attempt) {
        const {operationId, ...accepted} = attempt;
        if (JSON.stringify(accepted) !== JSON.stringify(intent)) throw new Error("Confirm the previous provider request before changing its target.");
      } else {
        attempt = {operationId:randomUUID(), ...intent}; attempts.set(key, attempt);
      }
      // Retire any older status read on retry. The details refresh must not
      // look up this ID until the host has had a chance to save the request.
      const ticket = ++generation;
      loading = true; operation = null; error = ""; changed();
      try {
        const value = await client.changeWorkerProvider(attempt);
        if (!active(ticket, client)) return null;
        operation = value;
        if (value.state === "completed" && value.applied) current = value.applied;
        if (["completed", "failed", "cancelled"].includes(value.state)) attempts.delete(key);
        return value;
      } catch (failure) {
        if (!active(ticket, client)) return null;
        // These explicit pre-admission rejections prove that no intent was saved.
        if (["stale_revision", "invalid_target", "operation_conflict"].includes(failure.code)) attempts.delete(key);
        error = failure.message; throw failure;
      } finally {
        if (active(ticket, client)) {loading = false; changed();}
      }
    },
    async refresh() {
      const ticket = generation, client = selectedClient;
      if (!client || loading || !attempts.has(scope)) return;
      loading = true;
      try {await observeOperation(ticket, client); if (active(ticket, client)) error = "";}
      catch (failure) {if (active(ticket, client)) error = failure.message;}
      finally {if (active(ticket, client)) {loading = false; changed();}}
    },
    close() {++generation; selectedClient = null;},
  };
  return controller;
}

const providerAttemptID = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
const providerFields = ["operationId", "expectedRevision", "providerId", "model", "reasoningEffort"];
const validProviderIntent = (id, value) => Boolean(value && providerAttemptID.test(id) && value.operationId === id &&
  ["expectedRevision", "providerId"].every(key => Object.hasOwn(value, key)) &&
  Object.keys(value).every(key => providerFields.includes(key) && typeof value[key] === "string" &&
    value[key] !== "" && value[key].length <= 256 && value[key].trim() === value[key]));
const sameProviderIntent = (expected, actual) => validProviderIntent(expected.operationId, actual) &&
  Object.keys(expected).length === Object.keys(actual).length &&
  providerFields.every(key => expected[key] === actual[key]);
const terminalProviderOperation = new Set(["completed", "failed", "cancelled"]);
const uncertainProviderChange = "Could not confirm the settings change. Check its status before saving again.";

// Explicit-only owners use the same provider methods and the shared durable
// attempt store. A saved intent can only be observed, never submitted again.
export function createExplicitWorkerProviderSettings({client, currentScope, createAttemptStore, onChange,
  randomUUID = () => crypto.randomUUID()}) {
  const store = createAttemptStore({
    encode: value => value,
    decode: (id, value) => value?.id === id && validProviderIntent(id, value.intent) ? value : null,
  });
  let ticket = null, attempt = null, current = null, receipt = null;
  let busy = false, usable = false, message = "", poll = null, misses = 0;
  const active = selected => ticket === selected && !selected.signal.aborted && currentScope();
  const changed = () => {
    clearTimeout(poll);
    if (!busy && usable && attempt && (receipt?.state === "waiting" || misses < 6)) {
      poll = setTimeout(() => void controller.refresh(), Math.min(30000, 2000 * 2 ** Math.max(0, misses - 1)));
    }
    onChange({current, receipt, pending: Boolean(attempt), busy, usable, message});
  };

  async function readCurrent(selected) {
    try {
      const state = await client.workerProvider({signal: selected.signal});
      if (!active(selected)) return;
      if (!state || state.defaultProviderId !== "" || state.inherited !== false || !state.revision ||
          !state.providerId || !state.model || !state.reasoningEffort || !Array.isArray(state.choices)) {
        throw new Error("invalid worker state");
      }
      current = state;
    } catch (_) {
      if (active(selected)) {
        current = null;
        if (!message) message = "The worker’s settings are unavailable.";
      }
    }
  }

  async function accept(selected, value, original) {
    if (!active(selected) || attempt !== original) return;
    if (value?.operationId !== original.id || !sameProviderIntent(original.intent, value.requested) ||
        !["pending", "waiting", "running", "recovery_required", ...terminalProviderOperation].includes(value.state)) {
      throw new Error("unproved operation");
    }
    if (value.state === "completed" &&
        (!value.applied || value.applied.providerId !== original.intent.providerId ||
         ["model", "reasoningEffort"].some(key => original.intent[key] !== undefined && value.applied[key] !== original.intent[key]))) {
      throw new Error("unproved result");
    }
    receipt = value;
    misses = 0;
    if (value.state === "waiting") {
      message = "Settings saved. They’ll apply as soon as the worker is ready.";
      if (!current) await readCurrent(selected);
      return;
    }
    if (value.state === "recovery_required") {
      await readCurrent(selected);
      if (!active(selected)) return;
      if (current && store.remove(original.id)) attempt = null;
      message = "Couldn’t confirm the change. Check the current selection before saving again.";
      return;
    }
    if (!terminalProviderOperation.has(value.state) || !store.remove(original.id)) {
      message = uncertainProviderChange;
      return;
    }
    attempt = null;
    message = value.state === "completed" ? "Settings change confirmed." :
      value.state === "failed" ? "The worker declined the change. The previous settings still apply." : "Settings change canceled.";
    await readCurrent(selected);
    if (active(selected) && !current && value.state === "completed" &&
        value.applied.revision && value.applied.reasoningEffort && Array.isArray(value.applied.choices)) {
      current = value.applied;
    }
  }

  async function recover(selected) {
    const original = attempt;
    try {
      await accept(selected, await client.workerProviderOperation(original.id, {signal: selected.signal}), original);
    } catch (_) {
      if (active(selected)) { ++misses; message = uncertainProviderChange; }
    }
  }

  const controller = {
    resumePending() {
      if (store.load()?.length === 1) return controller.open();
    },
    async open() {
      ticket?.abort();
      const selected = ticket = new AbortController();
      current = receipt = null;
      misses = 0;
      busy = true;
      message = "";
      const attempts = store.load();
      usable = attempts !== null && attempts.length <= 1;
      if (usable) attempt = attempts[0] || null;
      else message = "Settings changes are unavailable while this tab cannot read its saved change.";
      changed();
      try {
        if (usable && attempt) await recover(selected);
        else await readCurrent(selected);
      } finally {
        if (active(selected)) {busy = false; changed();}
      }
    },
    async models(providerId) {
      const selected = ticket;
      if (!selected || !active(selected) || attempt) return null;
      const models = await client.workerProviderModels(providerId, {signal: selected.signal});
      return active(selected) ? models : null;
    },
    async change(providerId, changes) {
      const selected = ticket;
      if (!selected || !active(selected) || busy || !usable || attempt || !current) return;
      const id = randomUUID();
      const intent = {operationId: id, expectedRevision: current.revision, providerId, ...changes};
      const original = {id, intent};
      if (!validProviderIntent(id, intent) || !store.store(original)) {
        usable = false;
        message = "Settings changes are unavailable while this tab cannot save the change.";
        changed();
        return;
      }
      attempt = original;
      busy = true;
      receipt = null;
      message = "Saving settings…";
      changed();
      try {
        let result;
        const before = current;
        for (let retries = 0; ; ++retries) {
          try {
            result = await client.changeWorkerProvider(original.intent, {signal: selected.signal});
            break;
          } catch (error) {
            // Older owners advance the revision on every journal append.
            // Only definite refusals before admission permit another POST.
            if (!active(selected) || error.code !== "stale_revision") throw error;
            if (retries >= 2) await new Promise(resolve => setTimeout(resolve, 1000));
            if (!active(selected)) return;
            await readCurrent(selected);
            if (!active(selected) || !current || current.revision === original.intent.expectedRevision ||
                ["providerId", "model", "reasoningEffort"].some(key => before[key] !== current[key]) ||
                JSON.stringify(before.choices) !== JSON.stringify(current.choices)) throw error;
            original.intent = {...intent, expectedRevision: current.revision};
            if (!store.store(original)) throw error;
          }
        }
        await accept(selected, result, original);
      } catch (error) {
        if (!active(selected)) return;
        if (["stale_revision", "invalid_target", "operation_conflict"].includes(error.code) && store.remove(id)) {
          attempt = null;
          message = error.message;
          await readCurrent(selected);
        } else message = uncertainProviderChange;
      } finally {
        if (active(selected)) {busy = false; changed();}
      }
    },
    async refresh() {
      const selected = ticket;
      if (!selected || !active(selected) || busy || !attempt || !usable) return;
      busy = true; changed();
      try { await recover(selected); }
      finally { if (active(selected)) { busy = false; changed(); } }
    },
    close() {clearTimeout(poll); ticket?.abort(); ticket = null;},
  };
  return controller;
}
