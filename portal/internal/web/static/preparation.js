// New session's tab-local request record. Plan and fork drafts use their
// existing stores. Once a POST might have reached the server, only this exact
// serialized body may be sent again, including after a status lookup says 404.
// An explicit pre-acceptance rejection unlocks the draft for editing.
(() => {
  "use strict";
  const draftKey = "workspace-portal.creation-draft";
  const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
  const preparationURL = (id) => uuid.test(id) ? `/creations/${id}/` : "";
  const uploadScope = (scope) => Boolean(scope && typeof scope.id === "string" && uuid.test(scope.id) && scope.url === `/uploads/d-${scope.id}`);
  const acceptedStatus = (status, id, receiptId = "", backend = "") => Boolean(
    (status?.backend || "") === backend &&
    status && status.requestId === id && preparationURL(id) && status.url === preparationURL(id) &&
    /^[0-9a-f]{64}$/.test(status.receiptId) && (!receiptId || status.receiptId === receiptId) &&
    Number.isSafeInteger(status.attempt) && status.attempt > 0,
  );
  const sessionURL = (status) => {
    if (status?.state !== "ready" || typeof status.slug !== "string" ||
        !/^\d{4}-\d{2}-\d{2}-[A-Za-z0-9][A-Za-z0-9_-]{0,47}$/.test(status.slug)) return "";
    return status.canonicalUrl === `/${status.slug}/` ? status.canonicalUrl : "";
  };
  const storageError = () => new Error("Unable to verify browser storage. Keep this tab open and retry recovery after enabling storage.");
  const verifyWrite = (storage, key, value) => {
    try {
      if (!storage) throw storageError();
      storage.setItem(key, value);
      if (storage.getItem(key) !== value) throw storageError();
    } catch (_) { throw storageError(); }
  };
  const verifyRemove = (storage, key) => {
    try {
      if (!storage) throw storageError();
      storage.removeItem(key);
      if (storage.getItem(key) !== null) throw storageError();
    } catch (_) { throw storageError(); }
  };
  const fieldNames = ["name", "goal", "date", "model", "effort", "team", "catalogDigest", "sensitive", "daybreak", "provider"];
  const piDraft = value => [4, 5].includes(value?.schema) || value?.schema === 10 && value.backend === "pi";
  const snajpagentDraft = value => [8, 9].includes(value?.schema) || value?.schema === 10 && value.backend === "snajpagent";
  // Older portal assets must refuse to edit or recover Full-team requests.
  const snajpagentTeamDraft = value => value?.schema === 9 || value?.schema === 10 && Boolean(value.team);
  const draftBackend = value => snajpagentDraft(value) ? "snajpagent" : piDraft(value) ? "pi" : "";
  const providerID = /^(?:[a-z0-9][a-z0-9_-]{0,62})?$/;
  const validProviderChoices = (choices) => {
    if (!choices || typeof choices !== "object" || Array.isArray(choices)) return false;
    return Object.entries(choices).every(([backend, saved]) =>
      ["codex", "pi", "snajpagent"].includes(backend) && saved &&
      typeof saved.provider === "string" && providerID.test(saved.provider) &&
      saved.pairs && typeof saved.pairs === "object" && !Array.isArray(saved.pairs) &&
      Object.entries(saved.pairs).every(([provider, pair]) =>
        providerID.test(provider) && pair &&
        typeof pair.model === "string" && typeof pair.effort === "string" &&
        ["", "true"].includes(pair.daybreak) && validDaybreakDraft(pair) &&
        (pair.piProviderDigest === undefined || backend === "pi" && /^[0-9a-f]{64}$/.test(pair.piProviderDigest))));
  };
  const rememberProviderChoice = (draft, next) => {
    const backend = draftBackend(draft) || "codex";
    const {provider, model, effort, daybreak, daybreakPreset, leadEdited, piProviderDigest} = draft;
    const choices = draft.providerChoices || {};
    const pairs = choices[backend]?.pairs || {};
    const selection = {model, effort, daybreak, ...(daybreakPreset ? {daybreakPreset} : {}),
      ...(leadEdited ? {leadEdited} : {}), ...(piProviderDigest ? {piProviderDigest} : {})};
    next.providerChoices = {...choices, [backend]: {provider, pairs: {...pairs, [provider]: selection}}};
    return next;
  };
  const shortName = /^[A-Za-z0-9][A-Za-z0-9_-]{0,47}$/;
  const validDaybreakDraft = value =>
    (value.daybreakPreset === undefined || value.daybreak === "true" && typeof value.daybreakPreset === "string" &&
      /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(value.daybreakPreset)) &&
    (value.leadEdited === undefined || value.leadEdited === true);
  const setDaybreakDraft = (draft, fields) => {
    if (fields.daybreakPreset) draft.daybreakPreset = fields.daybreakPreset;
    else delete draft.daybreakPreset;
    if (fields.leadEdited) draft.leadEdited = true;
    else delete draft.leadEdited;
  };
  const managedRequest = (value, fileCount) => (value.goal.trim() || fileCount > 0) &&
    !value.goal.trim().startsWith("/") && value.model && value.effort && value.provider;
  const validFields = (value) => fieldNames.every((key) => typeof value[key] === "string") &&
    ["", "true"].includes(value.sensitive) && ["", "true"].includes(value.daybreak) && providerID.test(value.provider) && /^\d{4}-\d{2}-\d{2}$/.test(value.date);
  const normalizeDraft = (value) => {
    if (value?.schema === 2 && value.provider === undefined) value = {...value, provider: ""};
    if (value && value.daybreak === undefined) value = {...value, daybreak: ""};
    if (value && value.sensitive === undefined) value = {...value, sensitive: ""};
    if (value && value.browserNotificationsEnabled === undefined) value = {...value, browserNotificationsEnabled: true};
    if (!value || ![2, 3, 4, 5, 6, 7, 8, 9, 10].includes(value.schema) || typeof value.requestId !== "string" || !uuid.test(value.requestId) || !validFields(value) || typeof value.browserNotificationsEnabled !== "boolean" ||
        (Object.hasOwn(value, "automaticGoals") ? ![6, 7, 8, 9, 10].includes(value.schema) || typeof value.automaticGoals !== "boolean" : value.schema === 6 && !value.daybreak) ||
        (value.migratedUploads !== undefined && typeof value.migratedUploads !== "boolean") ||
        (value.daybreakError !== undefined && (typeof value.daybreakError !== "string" || value.daybreakError.length > 4096)) ||
        (value.catalogRejected !== undefined && typeof value.catalogRejected !== "boolean") ||
        !validDaybreakDraft(value) || (value.providerChoices !== undefined && !validProviderChoices(value.providerChoices)) ||
        (value.scope !== null && !uploadScope(value.scope)) ||
        !Array.isArray(value.attachmentIds) || value.attachmentIds.length > 50 ||
        value.attachmentIds.some((id) => typeof id !== "string" || !uuid.test(id)) ||
        new Set(value.attachmentIds).size !== value.attachmentIds.length ||
        (value.body !== null && typeof value.body !== "string") ||
        (value.accepted !== null && !acceptedStatus(value.accepted, value.requestId, "", draftBackend(value)))) return null;
    const pi = piDraft(value);
    const legacyPi = value.schema === 4, managed = snajpagentDraft(value);
    if (pi ? (value.backend !== "pi" || !/^[0-9a-f]{64}$/.test(value.piProviderDigest) || !value.model || !value.effort ||
          !["", "codex-lb", "openai"].includes(value.provider) || value.daybreak && value.provider !== "openai" ||
          legacyPi && (value.provider || value.scope !== null || value.attachmentIds.length)) :
        (Object.hasOwn(value, "piProviderDigest") || (managed ?
          value.backend !== "snajpagent" || !value.provider || value.daybreak && value.provider !== "openai" ||
          (snajpagentTeamDraft(value) ? !value.team || value.team === "solo" || !/^[0-9a-f]{64}$/.test(value.catalogDigest) :
            value.team !== "" || value.catalogDigest !== "") :
          Object.hasOwn(value, "backend")))) return null;
    if (value.body !== null) {
      if (legacyPi && (!/^[A-Za-z0-9][A-Za-z0-9_-]{0,47}$/.test(value.name) || !value.goal.trim() || value.team !== "solo")) return null;
      if (managed && (!shortName.test(value.name) || !managedRequest(value, value.attachmentIds.length))) return null;
      if (value.attachmentIds.length && !value.scope) return null;
      const fields = new URLSearchParams(value.body);
      const scalars = ["clientRequestId", "name", "goal", "creation_date", "model", "effort", ...(Object.hasOwn(value, "automaticGoals") ? ["automaticGoals"] : []), ...(pi ? ["backend", "piProviderDigest", ...(legacyPi ? [] : ["uploadScope"])] : managed ? ["uploadScope", "backend", "provider"] : ["uploadScope"])];
      const optional = ["team", "catalogDigest", "sensitive", "daybreak", "daybreakPreset", "browserNotificationsEnabled", "provider"];
      const hasTeamFields = fields.has("team") || fields.has("catalogDigest");
      if (scalars.some((key) => fields.getAll(key).length !== 1) ||
          optional.some((key) => fields.getAll(key).length > 1) ||
          (fields.has("daybreak") && fields.get("daybreak") !== "true") ||
          (managed && (fields.get("backend") !== "snajpagent" || hasTeamFields !== snajpagentTeamDraft(value))) ||
          [...fields.keys()].some((key) => ![...scalars, ...optional, "attachmentIds"].includes(key)) ||
          fields.get("clientRequestId") !== value.requestId ||
          fields.get("daybreakPreset") !== (value.daybreakPreset || null) ||
          (fields.has("browserNotificationsEnabled") && fields.get("browserNotificationsEnabled") !== String(value.browserNotificationsEnabled)) ||
          (Object.hasOwn(value, "automaticGoals") && fields.get("automaticGoals") !== String(value.automaticGoals)) ||
          ((!pi || !legacyPi) && fields.get("uploadScope") !== ((!managed || value.attachmentIds.length) && value.scope?.id || "")) ||
          (pi && (fields.get("backend") !== "pi" || fields.get("piProviderDigest") !== value.piProviderDigest ||
            fields.has("provider") !== Boolean(value.provider))) ||
          fieldNames.some((key) => (fields.get(key === "date" ? "creation_date" : key) || "") !== value[key]) ||
          JSON.stringify(fields.getAll("attachmentIds")) !== JSON.stringify(value.attachmentIds)) return null;
    } else if (value.accepted || value.attachmentIds.length) return null;
    // Older readers must reject provider-aware editable records too. Upgrade
    // only the envelope; retain attempted request IDs and body bytes.
    // Envelope 7 preserves Daybreak alongside the optional goal preference.
    // A prior browser must hold marked drafts instead of dropping the preset.
    const schema = value.daybreakPreset ? 10 :
      pi ? (legacyPi ? 4 : 5) : managed ? (snajpagentTeamDraft(value) ? 9 : 8) :
      value.daybreak ? 7 : Object.hasOwn(value, "automaticGoals") ? 6 : 3;
    return {...value, schema};
  };
  const createRequestDraft = ({storage, fields, legacyStorage, randomUUID = () => globalThis.crypto.randomUUID(), fetch: fetchRequest}) => {
    let saved, savedBytes;
    try {
      if (!storage) throw storageError();
      savedBytes = storage.getItem(draftKey);
      saved = JSON.parse(savedBytes || "null");
    } catch (_) { throw storageError(); }
    let draft = normalizeDraft(saved);
    if (saved && !draft && (saved.schema !== undefined || !validFields({...saved,
      daybreak: saved.daybreak || "", provider: saved.provider || "", sensitive: saved.sensitive || "", model: saved.model || "", effort: saved.effort || "", team: saved.team || "", catalogDigest: saved.catalogDigest || ""}))) {
      throw new Error("The saved session request is unreadable. Keep this tab's storage for recovery; no request was sent.");
    }
    if (!draft) {
      if (!saved && Object.hasOwn(fields, "automaticGoals") && (typeof fields.automaticGoals !== "boolean" || fields.backend === "pi")) throw new Error("Unable to allocate a valid session request identity.");
      let migratedUploads = false;
      // Only an actual older text/settings draft may inspect the ambiguous
      // shared selection. This is a notice, never proof of upload ownership.
      if (saved && legacyStorage) {
        try {
          const oldStorage = legacyStorage();
          const oldScope = JSON.parse(oldStorage.getItem("workspace-portal.creation-upload-scope") || "null");
          if (uploadScope(oldScope)) {
            const selected = JSON.parse(oldStorage.getItem(`workspace-portal.upload-draft.${oldScope.id}`) || "null");
            migratedUploads = Array.isArray(selected) && selected.length > 0 && selected.length <= 100 &&
              selected.every((entry) => entry && typeof entry.name === "string" && entry.name.length > 0);
          }
        } catch (_) { /* Unreadable legacy storage cannot block this tab's draft. */ }
      }
      const original = saved ? {...fields, ...saved, provider: saved.provider || ""} : fields;
      draft = {schema: 3, requestId: randomUUID(), ...Object.fromEntries(fieldNames.map((key) => [key, original[key] || ""])),
        browserNotificationsEnabled: original.browserNotificationsEnabled !== false, scope: null, attachmentIds: [], body: null, accepted: null, migratedUploads};
      // Only a genuinely new supported request adopts the visible default.
      // Imported predecessor drafts keep absence until an explicit choice.
      if (!saved && typeof fields.automaticGoals === "boolean" && fields.backend !== "pi") draft = {...draft, schema: 6, automaticGoals: fields.automaticGoals};
      if (!saved && fields.backend === "pi") draft = {...draft, schema: 5, backend: "pi", piProviderDigest: fields.piProviderDigest};
      draft = normalizeDraft(draft);
      if (!draft) throw new Error("Unable to allocate a valid session request identity.");
    }
    const originalEncoding = snajpagentDraft(saved) ? JSON.stringify(draft) : null;
    const persist = (next = draft) => {
      const encoded = JSON.stringify(next);
      verifyWrite(storage, draftKey, encoded === originalEncoding ? savedBytes : encoded);
    };
    try { persist(); } catch (error) { error.requestId = draft.requestId; throw error; }
    let busy = null;
    const receive = async (response, decoded, allowCatalogRejection = false) => {
      const status = decoded ?? await response.json().catch(() => ({}));
      if (allowCatalogRejection && response.status === 409 && !draft.accepted && draft.body !== null && status.requestId === draft.requestId) {
        const staleCatalog = status.code === "preparation_catalog_stale" && status.catalogDigest === draft.catalogDigest;
        const stalePiSettings = piDraft(draft) && status.code === "preparation_pi_settings_stale" &&
          status.piProviderDigest === draft.piProviderDigest;
        const daybreakRejected = status.code === "preparation_daybreak_rejected" && draft.daybreak === "true";
        const providerRejected = status.code === "preparation_provider_rejected" && (draft.provider === "openai" || snajpagentDraft(draft));
        if (staleCatalog || stalePiSettings || daybreakRejected || providerRejected) {
          const message = staleCatalog ? "The starting team catalog changed. Reload the form to review your selection." :
            stalePiSettings ? "Pi provider settings have changed. Review your selection." :
            providerRejected ? "Check the model and reasoning effort for each starting worker." : "Check the selected workers' Daybreak access.";
          const error = new Error(typeof status.error === "string" && status.error ? status.error.slice(0, 4096) : message);
          const next = {...draft, body: null, attachmentIds: [], ...(staleCatalog ? {catalogRejected: true} : {daybreakError: error.message})};
          verifyWrite(storage, draftKey, JSON.stringify(next));
          draft = next;
          error.catalogRejected = staleCatalog;
          error.piSettingsStale = stalePiSettings;
          error.daybreakRejected = daybreakRejected;
          error.providerRejected = providerRejected;
          throw error;
        }
      }
      if (!response.ok) throw new Error(status.error || `Unable to confirm session request (${response.status}).`);
      if (!acceptedStatus(status, draft.requestId, draft.accepted?.receiptId, draftBackend(draft))) {
        throw new Error("Unable to confirm the saved session request identity. Retry recovery.");
      }
      draft.accepted = status;
      persist();
      return status;
    };
    const recover = async () => {
      persist(); // Readback must succeed again before any recovery request.
      if (draft.accepted) return draft.accepted;
      // A UUID lookup does not confirm the managed request's frozen body.
      if (!snajpagentDraft(draft)) {
        const response = await fetchRequest(`/api/session-creations/${draft.requestId}`, {credentials: "same-origin", cache: "no-store"});
        if (response.status === 503) {
          const failure = await response.json().catch(() => ({}));
          if (failure?.requestId !== draft.requestId || failure?.code !== "preparation_persistence_unconfirmed") {
            return receive(response, failure);
          }
        } else if (response.status !== 404) return receive(response);
      }
      return receive(await fetchRequest("/sessions", {
        method: "POST", credentials: "same-origin",
        headers: {Accept: "application/json", "Content-Type": "application/x-www-form-urlencoded"}, body: draft.body,
      }), undefined, true);
    };
    return {
      get draft() { return JSON.parse(JSON.stringify(draft)); },
      update(fields) {
        if (draft.body !== null) throw new Error("Recover the saved request before starting another session.");
        const next = {...draft, browserNotificationsEnabled: fields.browserNotificationsEnabled ?? draft.browserNotificationsEnabled, ...Object.fromEntries(fieldNames.map((key) => [key, fields[key] ?? draft[key]]))};
        if (next.provider !== draft.provider) rememberProviderChoice(draft, next);
        setDaybreakDraft(next, {...draft, ...fields});
        if (piDraft(draft) && Object.hasOwn(fields, "piProviderDigest")) next.piProviderDigest = fields.piProviderDigest;
        if (draft.schema === 4 && next.provider) next.schema = 5;
        if (Object.hasOwn(fields, "automaticGoals")) {
          if (piDraft(draft) || typeof fields.automaticGoals !== "boolean") throw new Error("The session draft is invalid.");
          if (!snajpagentDraft(draft)) next.schema = 6;
          next.automaticGoals = fields.automaticGoals;
        }
        if (snajpagentDraft(draft)) {
          next.schema = next.team ? 9 : 8;
          if (fields.catalogRejected === false) delete next.catalogRejected;
        }
        const normalized = normalizeDraft(next);
        if (!normalized) throw new Error("The session draft is invalid.");
        draft = normalized; persist();
      },
      selectBackend(backend, fields, attachmentCount = 0, managedFiles = false) {
        if (draft.body !== null) throw new Error("Recover the saved request before starting another session.");
        if (!["codex", "pi", "snajpagent"].includes(backend)) throw new Error("Pi is unavailable for this workspace.");
        const next = {...draft, scope: draft.scope, schema: backend === "pi" ? 5 : 3};
        delete next.backend; delete next.piProviderDigest; delete next.automaticGoals;
        if (backend === "snajpagent" || snajpagentDraft(draft)) {
          delete next.catalogRejected;
          if (fields.catalogRejected) next.catalogRejected = true;
        }
        if (fields.team !== undefined) Object.assign(next, {team: fields.team, catalogDigest: fields.catalogDigest});
        if (backend === "pi") {
          Object.assign(next, {backend, daybreak: fields.daybreak || "", piProviderDigest: fields.piProviderDigest,
            provider: fields.provider || "", model: fields.model, effort: fields.effort});
        } else if (backend === "snajpagent") {
          if (attachmentCount !== 0 && !managedFiles) throw new Error("The session draft is invalid.");
          Object.assign(next, {schema: fields.team ? 9 : 8, backend, team: fields.team || "", catalogDigest: fields.catalogDigest || "",
            daybreak: fields.daybreak || "", provider: fields.provider, model: fields.model, effort: fields.effort});
          if (Object.hasOwn(fields, "automaticGoals")) {
            if (typeof fields.automaticGoals !== "boolean") throw new Error("The session draft is invalid.");
            next.automaticGoals = fields.automaticGoals;
          }
        } else {
          Object.assign(next, {model: fields.model, effort: fields.effort,
            provider: fields.provider || "", daybreak: fields.daybreak || ""});
          if (Object.hasOwn(fields, "automaticGoals")) {
            if (typeof fields.automaticGoals !== "boolean") throw new Error("The session draft is invalid.");
            next.schema = 6; next.automaticGoals = fields.automaticGoals;
          }
        }
        setDaybreakDraft(next, fields);
        const normalized = normalizeDraft(rememberProviderChoice(draft, next));
        if (!normalized) throw new Error("Pi is unavailable for this workspace.");
        verifyWrite(storage, draftKey, JSON.stringify(normalized)); draft = normalized;
      },
      bindScope(scope) {
        if (draft.body !== null || !uploadScope(scope)) throw new Error("Unable to bind files to this session draft.");
        draft.scope = {id: scope.id, url: scope.url}; persist();
      },
      submit(attachmentIds, includeTeam, managedFiles = false) {
        if (busy) return busy;
        busy = (async () => {
          if (draft.body === null) {
            if (Boolean(draft.model) !== Boolean(draft.effort)) throw new Error("Choose both a model and reasoning effort, or use the team defaults.");
            const pi = piDraft(draft), managed = snajpagentDraft(draft);
            if (managed && (!managedRequest(draft, managedFiles ? attachmentIds.length : 0) || attachmentIds.length && !managedFiles)) throw new Error("Enter an initial request and check the session settings.");
            if (managed && draft.name && !shortName.test(draft.name)) throw new Error("Check the custom short name in Options.");
            if (managed && !draft.name && !draft.goal.trim()) throw new Error("Enter a custom short name in Options when starting with files only.");
            if (managed && Boolean(includeTeam) !== snajpagentTeamDraft(draft)) throw new Error("Check the selected starting team before creating the session.");
            if (pi && ((!draft.goal.trim() && !attachmentIds.length) || !draft.team || !includeTeam)) throw new Error("For Pi, select a starting team, then enter an initial message or attach files.");
            if (draft.schema === 4) draft = {...draft,schema:5};
            const body = new URLSearchParams({clientRequestId: draft.requestId, name: draft.name, goal: draft.goal,
              creation_date: draft.date, model: draft.model, effort: draft.effort, uploadScope: (!managed || attachmentIds.length) && draft.scope?.id || "", ...(pi ? {backend: "pi", piProviderDigest: draft.piProviderDigest} : managed ? {backend: "snajpagent"} : {})});
            body.set("browserNotificationsEnabled", String(draft.browserNotificationsEnabled));
            if (Object.hasOwn(draft, "automaticGoals")) body.set("automaticGoals", String(draft.automaticGoals));
            if (includeTeam) { body.set("team", draft.team); body.set("catalogDigest", draft.catalogDigest); }
            if (draft.provider) body.set("provider", draft.provider);
            if (draft.daybreak === "true") body.set("daybreak", "true");
            if (draft.daybreakPreset) body.set("daybreakPreset", draft.daybreakPreset);
            if (draft.sensitive === "true") body.set("sensitive", "true");
            for (const id of attachmentIds) body.append("attachmentIds", id);
            const needsName = managed && !draft.name;
            if (needsName) {
              const original = draft;
              const failure = "Unable to name the session. Try again or enter a custom short name in Options.";
              let suggestion;
              try {
                const response = await fetchRequest("/api/session-name", {
                  method: "POST", credentials: "same-origin",
                  headers: {Accept: "application/json", "Content-Type": "application/x-www-form-urlencoded"}, body: body.toString(),
                });
                if (response.status === 200) suggestion = await response.json();
              } catch (_) { throw new Error(failure); }
              if (draft !== original || suggestion?.requestId !== original.requestId ||
                  typeof suggestion.name !== "string" || !shortName.test(suggestion.name)) throw new Error(failure);
              body.set("name", suggestion.name);
            }
            const next = {...draft, name: body.get("name"), attachmentIds: [...attachmentIds], body: body.toString()};
            delete next.daybreakError;
            if (!needsName) draft = next;
            if (!normalizeDraft(next)) throw new Error("The session request snapshot is invalid.");
            persist(next); // Lock and save the exact bytes before the creation POST.
            draft = next;
            return receive(await fetchRequest("/sessions", {
              method: "POST", credentials: "same-origin",
              headers: {Accept: "application/json", "Content-Type": "application/x-www-form-urlencoded"}, body: draft.body,
            }), undefined, true);
          }
          return recover();
        })().finally(() => { busy = null; });
        return busy;
      },
      clearAccepted() {
        if (!draft.accepted || !acceptedStatus(draft.accepted, draft.requestId, "", draftBackend(draft))) throw new Error("The session request has not been confirmed.");
        persist();
        try {
          if (draft.scope) verifyRemove(storage, `workspace-portal.upload-draft.${draft.scope.id}`);
          verifyRemove(storage, draftKey);
        } catch (error) {
          // A failed removal/readback must not erase the only recoverable ID.
          try { persist(); } catch (_) {}
          throw error;
        }
        return preparationURL(draft.requestId);
      },
    };
  };
  const api = {draftKey, draftBackend, preparationURL, sessionURL, uploadScope, acceptedStatus, normalizeDraft, createRequestDraft};
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else globalThis.sessionPreparation = api;
})();
