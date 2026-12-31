"use strict";
const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");
const {draftKey} = require("./static/preparation.js");
const baseURL = process.argv[2];

function holdReply() {
  let release, arrived;
  const ready = new Promise(resolve => { arrived = resolve; });
  const wait = new Promise(resolve => { release = resolve; });
  return {ready, release, wait: () => { arrived(); return wait; }};
}

async function managedNewControls(page, mode) {
  const form = page.locator("#new-session-form");
  const backend = form.locator("[name=backend]");
  const model = form.locator("[name=model]");
  const submit = form.getByRole("button", {name: "Create session", exact: true});
  const readDraft = () => page.evaluate(key => sessionStorage.getItem(key), draftKey);
  const scopeID = "11111111-1111-4111-8111-111111111111";
  const requestId = "00000000-0000-4000-8000-000000000001";
  const errors = [];
  let starts = 0;
  page.on("pageerror", error => errors.push(error.message));
  await page.route("**/sessions", route => {
    starts++;
    return route.fulfill({status: 409, json: {error: "Unexpected fixture submit"}});
  });
  await page.route("**/api/codex-providers*", route => route.fulfill({json: {
    default: "openai", providers: [{id: "openai", label: "Codex fixture"}],
  }}));
  let modelMode = mode === "models" ? "failed" : "ready";
  let releaseModel, noteModel;
  const modelHeld = new Promise(resolve => { noteModel = resolve; });
  const modelGate = new Promise(resolve => { releaseModel = resolve; });
  const oldCatalog = holdReply();
  let gatewayReads = 0, catalogVersion = "";
  let releaseCodexModels;
  const codexModelGate = new Promise(resolve => { releaseCodexModels = resolve; });
  await page.route("**/api/models*", async route => {
    const gateway = new URL(route.request().url()).searchParams.get("provider") === "fixture-gateway";
    if (!gateway && mode === "uploads") await codexModelGate;
    if (gateway) gatewayReads++;
    const version = catalogVersion;
    if (gateway && version === "older") {
      await oldCatalog.wait();
      if (mode === "catalog-old-failure") return route.fulfill({status: 503, headers: {"X-Fixture-Late-Model": "true"}, json: {}});
    }
    if (gateway && modelMode === "failed") return route.fulfill({status: 503, json: {}});
    if (gateway && modelMode === "held") {
      noteModel();
      await modelGate;
    }
    const value = gateway ? "gateway-model" : "codex-model";
    const models = [{model: value, displayName: value, isDefault: true, defaultReasoningEffort: "low",
      supportedReasoningEfforts: [{reasoningEffort: "low"}]}];
    if (gateway && mode === "draft-pair") models.push({model: "gateway-alternate", defaultReasoningEffort: "low",
      supportedReasoningEfforts: [{reasoningEffort: "low"}, {reasoningEffort: "high"}]});
    if (gateway && version) models.push({model: `gateway-${version}`, supportedReasoningEfforts: [{reasoningEffort: "low"}]});
    const headers = gateway && version === "older" ? {"X-Fixture-Late-Model": "true"} : {};
    return route.fulfill({headers, json: models});
  });
  const limits = {chunkBytes: 4194304, fileBytes: 1073741824, promptBytes: 2147483648, files: 50};
  let file = null, releaseUpload, noteUpload;
  const uploadGate = new Promise(resolve => { releaseUpload = resolve; });
  const uploadStarted = new Promise(resolve => { noteUpload = resolve; });
  await page.route("**/api/upload-drafts", route => route.fulfill({status: 201, json: {id: scopeID, url: "/uploads/d-" + scopeID}}));
  await page.route(url => url.pathname.startsWith("/uploads/d-"), async route => {
    const request = route.request(), path = new URL(request.url()).pathname.split("/");
    if (request.method() === "DELETE") { file = null; return route.fulfill({json: {}}); }
    if (request.method() === "POST" && path.length === 3) {
      const input = request.postDataJSON();
      file = {id: "22222222-2222-4222-8222-222222222222", name: input.name, size: input.size, offset: 0, checksums: [], state: "uploading"};
    } else if (request.method() === "PATCH") {
      if (mode === "uploads") {
        noteUpload();
        await uploadGate;
      }
      file.offset = file.size;
    } else if (request.method() === "POST" && path.length === 4) file.state = "ready";
    return route.fulfill({status: request.method() === "POST" && path.length === 3 ? 201 : 200,
      json: path.length === 3 && request.method() === "GET" ? {files: file ? [file] : [], limits} : file});
  });

  try {
    if (["progress", "progress-retry", "progress-room", "progress-transients"].includes(mode)) {
      const room = mode === "progress-room";
      const transients = mode === "progress-transients";
      let response = room ? "room-unavailable" : transients ? "running" : "paused";
      let heldPoll, retries = 0, destinations = 0;
      const destinationPath = "/2026-10-18-new-session/";
      await page.route("**" + destinationPath, route => {
        destinations++;
        return route.fulfill({body: "Fixture destination"});
      });
      const progressURL = "/api/session-creations/" + requestId;
      const status = (kind, state = "paused") => ({backend: "snajpagent", requestId, url: "/creations/"+requestId+"/",
        receiptId: (kind === "wrong-receipt" ? "0" : "f").repeat(64), attempt: 1,
        preparationAttempt: kind === "stale" ? 1 : 2,
        startedAt: "2026-10-18T10:00:00Z", state, phase: "initializing", canRetry: kind !== "room-unavailable",
        ...(state === "paused" && {detail: room ? "room-startup" : "worker-issued",
          error: "The original managed session initialization is held."}),
        ...(state === "ready" && {slug: "2026-10-18-new-session", canonicalUrl: destinationPath})});
      await page.route("**" + progressURL, async route => {
        assert.equal(route.request().headers()["x-workspace-preparation-receipt"], "f".repeat(64));
        const kind = response, held = heldPoll;
        heldPoll = null;
        if (held) await held.wait();
        if (kind === "offline") return route.abort("failed");
        if (kind === "busy" || kind === "wrong-busy") return route.fulfill({status: 503, json: {
          requestId: kind === "busy" ? requestId : scopeID,
          code: "preparation_status_busy", error: "Service Unavailable",
        }});
        if (kind === "redirect") return route.fulfill({status: 302, headers: {location: destinationPath}});
        if (kind === "bad-shape") return route.fulfill({json: {...status(kind), detail: {phase: "unexpected"}}});
        if (kind === "running" || kind === "ready") return route.fulfill({json: status(kind, kind)});
        if (kind === "html") return route.fulfill({status: 503, contentType: "text/html", body: "<h1>Restricted fixture</h1>"});
        if (kind === "denied") return route.fulfill({status: 403, json: {error: "Restricted fixture"}});
        if (kind === "unavailable") return route.fulfill({status: 503, json: {error: "Service Unavailable"}});
        if (kind === "unconfirmed" || kind === "wrong-request") return route.fulfill({status: 503, json: {
          requestId: kind === "unconfirmed" ? requestId : scopeID, code: "preparation_persistence_unconfirmed",
          error: "The portal could not confirm the saved request. Try again.",
        }});
        return route.fulfill({json: status(kind)});
      });
      await page.route("**" + progressURL + "/retry", route => {
        assert.deepEqual(route.request().postDataJSON(), {receiptId: "f".repeat(64), attempt: 1});
        retries++;
        return route.fulfill({status: 202, json: status("paused", "running")});
      });
      if (transients) await page.clock.install();
      await page.goto(baseURL + "/fixture/progress");
      const retry = page.locator("#creation-retry");
      const notice = "At the last check, the portal had saved your prompt but hadn’t sent it. The lead hadn’t confirmed it was ready.";
      const phase = page.locator("#creation-phase");
      const statusError = page.locator("#creation-error");
      if (transients) {
        const running = "Initializing the session…";
        const retrying = "Can’t refresh session progress. Retrying…";
        await expect(phase).toHaveText(running);
        response = "busy";
        const missed = heldPoll = holdReply();
        await missed.ready;
        const recovery = heldPoll = holdReply();
        response = "running";
        missed.release();
        try {
          await recovery.ready;
          await expect(phase).toHaveText(running);
          await expect(phase).toHaveAttribute("title", "Last confirmed progress");
          await expect(statusError).toBeHidden();
          await expect(retry).toBeDisabled();
        } finally { recovery.release(); }
        await expect(phase).not.toHaveAttribute("title");
        // Startup can keep the receipt busy across many polls. A transient
        // network failure after that must not inherit the entire wait.
        response = "busy";
        let pending = heldPoll = holdReply();
        await pending.ready;
        for (const kind of ["busy", "offline", "offline"]) {
          const next = heldPoll = holdReply();
          await page.clock.setSystemTime(new Date(await page.evaluate(() => Date.now()) + (response === "busy" ? 65000 : 5500)));
          response = kind;
          pending.release();
          pending = next;
          await next.ready;
          await expect(phase).toHaveAttribute("title", "Last confirmed progress");
          await expect(statusError).toBeHidden();
          await expect(retry).toBeDisabled();
        }
        await page.clock.setSystemTime(new Date(await page.evaluate(() => Date.now()) + 65000));
        pending.release();
        await expect(statusError).toHaveText(retrying, {timeout: 8000});
        await expect(phase).toHaveText(running);
        await expect(retry).toBeDisabled();

        // The captured GET never answers. Move the browser clock past its
        // deadline and prove one continuing read can recover to the saved URL.
        const hung = heldPoll = holdReply();
        response = "running";
        await page.clock.runFor(4500);
        await hung.ready;
        try {
          response = "ready";
          await page.clock.fastForward(11000);
          await page.clock.runFor(4500);
          await expect(page).toHaveURL(baseURL + destinationPath);
          assert.equal(destinations, 1);
          assert.equal(starts + retries, 0);
        } finally { hung.release(); }
        return;
      }
      if (room) {
        const roomNotice = "The team’s IRC room is unavailable.";
        await expect(phase).toHaveText(roomNotice + " If the conversation is in your session list, you can still open it there.");
        await expect(page.locator("#creation-title")).toHaveText("Session request needs attention");
        await expect(page.locator("#creation-leave-note")).toBeHidden();
        await expect(statusError).toBeHidden();
        await expect(retry).toBeHidden();
        assert.equal(retries, 0);

        response = "paused";
        await expect(phase).toHaveText(roomNotice);
        await expect(retry).toBeVisible();
        await expect(retry).toBeEnabled();
        response = "unavailable";
        const first = heldPoll = holdReply();
        await first.ready;
        const next = heldPoll = holdReply();
        response = "paused";
        first.release();
        try {
          await expect(phase).toHaveText(roomNotice);
          await expect(statusError).toBeHidden();
          await expect(retry).toBeHidden();
          await expect(retry).toBeDisabled();
        } finally { next.release(); }
        await expect(retry).toBeVisible();
        await expect(retry).toBeEnabled();
        await retry.click();
        await expect(page.locator("#creation-title")).toHaveText("Creating session");
        await expect(phase).toHaveText("Initializing the session…");
        await expect(statusError).toBeHidden();
        assert.equal(retries, 1);
        assert.equal(page.url(), baseURL + "/fixture/progress");
        return;
      }
      if (mode === "progress-retry") {
        for (const obsolete of ["paused", "html"]) {
          await expect(retry).toBeVisible();
          await expect(retry).toBeEnabled();
          const old = heldPoll = holdReply();
          response = obsolete;
          await old.ready;
          await retry.click();
          await expect(page.locator("#creation-title")).toHaveText("Creating session");
          const fresh = heldPoll = holdReply();
          response = "paused";
          old.release();
          try {
            await fresh.ready;
            await expect(page.locator("#creation-title")).toHaveText("Creating session");
            await expect(phase).toHaveText("Initializing the session…");
            await expect(page.locator("#creation-error")).toBeHidden();
            await expect(retry).toBeHidden();
          } finally { fresh.release(); }
          await expect(retry).toBeVisible();
          await expect(phase).toHaveText(notice);
        }
        assert.equal(retries, 2);
        return;
      }
      await expect(retry).toBeVisible();
      await expect(phase).toHaveText(notice);
      await expect(statusError).toBeHidden();

      for (const transient of ["unavailable", "unconfirmed"]) {
        response = transient;
        const first = heldPoll = holdReply();
        await first.ready;
        const next = heldPoll = holdReply();
        if (transient === "unavailable") response = "paused";
        first.release();
        try {
          await expect(retry).toBeHidden({timeout: 3000});
          await expect(retry).toBeDisabled();
          await expect(page.locator("#creation-title")).toHaveText("Initialization stopped");
          await expect(phase).toHaveText(notice);
          await expect(statusError).toBeHidden();
        } finally { next.release(); }
        response = "paused";
        await expect(retry).toBeVisible();
        await expect(retry).toBeEnabled();
        await expect(phase).toHaveText(notice);
        await expect(statusError).toBeHidden();
      }

      for (const invalid of ["stale", "wrong-receipt", "html", "denied", "wrong-request", "wrong-busy", "redirect", "bad-shape"]) {
        await expect(retry).toBeVisible();
        response = invalid;
        await expect(retry).toBeHidden({timeout: 3000});
        await expect(retry).toBeDisabled();
        const message = invalid === "denied" ? "Restricted fixture" : invalid === "wrong-receipt" ?
          "The saved session request identity changed. Keep this page for recovery." : "Unable to read initialization status.";
        await expect(statusError).toHaveText(message);
        await expect(phase).toBeEmpty();
        response = "paused";
      }
      await expect(retry).toBeVisible();
      await expect(phase).toHaveText(notice);
      assert.equal(starts + retries + destinations, 0);
      return;
    }

    if (mode.startsWith("catalog-old-")) {
      // Observe completion of the old response's JSON handling before
      // checking that it had no UI or cache effect.
      await page.addInitScript(() => {
        const json = Response.prototype.json;
        Response.prototype.json = function() {
          const result = json.call(this);
          if (!this.headers.has("X-Fixture-Late-Model")) return result;
          return result.finally(() => setTimeout(() => { document.documentElement.dataset.fixtureLateModel = "true"; }, 0));
        };
      });
    }
    await page.goto(baseURL);
    await expect(backend).toBeEnabled();
    if (mode !== "uploads") await expect(model).toHaveValue("codex-model");
    await expect(form.getByRole("button", {name:"Add attachments", exact:true})).toBeEnabled();
    if (mode === "unavailable") {
      const text = "Keep this unsubmitted managed draft";
      await backend.selectOption("snajpagent");
      await expect(model).toHaveValue("gateway-model");
      await form.locator("[name=goal]").fill(text);
      const frozen = await page.evaluate(key => {
        const value = JSON.stringify(JSON.parse(sessionStorage.getItem(key)), null, 2);
        sessionStorage.setItem(key, value);
        return value;
      }, draftKey);
      assert.equal(JSON.parse(frozen).schema, 8);
      for (const gateway of ["missing", "renamed"]) {
        await page.setExtraHTTPHeaders({"X-Fixture-Gateway": gateway});
        await page.reload();
        await expect(backend).toHaveValue("snajpagent");
        await expect(backend).toBeDisabled();
        await expect(submit).toBeDisabled();
        await expect(page.getByText("The saved provider is unavailable. Copy your text to start a separate request, or reload this tab when the provider is available.")).toBeVisible();
        await expect(form.locator("[data-saved-request-text]")).toHaveValue(text);
        const copy = form.getByRole("button", {name: "Copy saved text"});
        await expect(copy).toBeVisible();
        if (gateway === "missing") {
          await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
          await copy.click();
          assert.equal(await page.evaluate(() => navigator.clipboard.readText()), text);
        }
        await expect(form.getByRole("link", {name: "Start a separate request"})).toBeVisible();
        assert.equal(await readDraft(), frozen);
      }
      await page.setExtraHTTPHeaders({});
      await page.reload();
      await expect(backend).toBeEnabled();
      await expect(backend).toHaveValue("snajpagent");
      assert.equal(await readDraft(), frozen);
    } else if (mode === "models") {
      const ordinarySchema = JSON.parse(await readDraft()).schema;
      const name = form.locator("[name=name]");
      await form.getByText("Options", {exact: true}).click();
      await expect(name).toHaveAccessibleName("Custom short name (optional)");
      await expect(name).not.toHaveAttribute("required", "");
      await backend.selectOption("snajpagent");
      await expect(name).not.toHaveAttribute("required", "");
      await expect(name).toHaveAccessibleName("Custom short name (optional)");
      const help = form.getByText("Leave the name blank to generate a dated session name from your request.", {exact: true});
      await expect(help).toBeVisible();
      await expect(model.locator("option")).toHaveText("Model catalog unavailable");
      await expect(submit).toBeDisabled();
      await expect(backend).toBeEnabled();
      await backend.selectOption("codex", {timeout: 5000});
      await expect(name).toHaveAccessibleName("Custom short name (optional)");
      await expect(name).not.toHaveAttribute("required", "");
      await expect(help).toBeVisible();
      await expect(model).toHaveValue("codex-model");
      modelMode = "held";
      await backend.selectOption("snajpagent");
      await modelHeld;
      await backend.selectOption("codex", {timeout: 5000});
      await expect(model).toHaveValue("codex-model");
      const late = page.waitForResponse(response => response.url().includes("provider=fixture-gateway"));
      releaseModel();
      await (await late).finished();
      await expect(model).toHaveValue("codex-model");
      await expect(backend).toHaveValue("codex");
      assert.equal(JSON.parse(await readDraft()).schema, ordinarySchema);
    } else if (mode === "draft-pair") {
      const name = form.locator("[name=name]"), effort = form.locator("[name=effort]"), text = form.locator("[name=goal]");
      await form.getByText("Options", {exact: true}).click();
      await backend.selectOption("snajpagent");
      await model.selectOption("gateway-alternate");
      await effort.selectOption("high");
      await name.fill("preserve-model");
      const original = JSON.parse(await readDraft());
      assert.deepEqual([original.model, original.effort], ["gateway-alternate", "high"]);
      const checkPair = async goal => {
        const current = JSON.parse(await readDraft());
        assert.deepEqual([current.requestId, current.model, current.effort, current.goal],
          [original.requestId, "gateway-alternate", "high", goal]);
      };
      modelMode = "failed";
      await page.reload();
      await expect(model.locator('option[value=""]')).toHaveText("Model catalog unavailable");
      await text.fill("Edit while models are unavailable");
      await checkPair("Edit while models are unavailable");
      await expect(submit).toBeDisabled();
      modelMode = "held";
      await page.reload();
      await modelHeld;
      await expect(text).toHaveValue("Edit while models are unavailable");
      await text.fill("Edit while models are pending");
      await checkPair("Edit while models are pending");
      await expect(submit).toBeDisabled();
      releaseModel();
      await expect(model).toHaveValue("gateway-alternate");
      await expect(effort).toHaveValue("high");
      await expect(submit).toBeEnabled();
      await checkPair("Edit while models are pending");
    } else if (mode.startsWith("catalog-old-")) {
      const invalidate = () => page.evaluate(() => document.dispatchEvent(new CustomEvent("workspace-provider-changed")));
      await backend.selectOption("snajpagent");
      await expect(model).toHaveValue("gateway-model");
      catalogVersion = "older";
      await invalidate();
      await oldCatalog.ready;
      catalogVersion = "current";
      await invalidate();
      const current = model.locator('option[value="gateway-current"]');
      await expect(current).toHaveCount(1);
      oldCatalog.release();
      await expect(page.locator("html")).toHaveAttribute("data-fixture-late-model", "true");
      await expect(current).toHaveCount(1);
      await expect(model.locator('option[value="gateway-older"]')).toHaveCount(0);
      await expect(model).toBeEnabled();
      const reads = gatewayReads;
      await backend.selectOption("codex");
      await expect(model).toHaveValue("codex-model");
      await backend.selectOption("snajpagent");
      await expect(current).toHaveCount(1);
      assert.equal(gatewayReads, reads, "obsolete failure must not evict the current catalog");
    } else {
      await form.locator("#creation-upload-controls input[type=file]").setInputFiles({
        name: "fixture.txt", mimeType: "text/plain", buffer: Buffer.from("Fixture file"),
      });
      await uploadStarted;
      const before = await readDraft();
      await backend.selectOption("snajpagent");
      await expect(backend).toHaveValue("codex");
      await expect(form.getByText("Wait for uploads to finish before switching backends.")).toBeVisible();
      assert.equal(await readDraft(), before);
      releaseCodexModels();
      await expect(model).toHaveValue("codex-model");
      releaseUpload();
      await expect(form.locator("#creation-uploads .codex-attachment")).toContainText("Ready");
      await backend.selectOption("snajpagent");
      await expect(backend).toHaveValue("codex");
      await expect(form.getByText("Remove attachments before switching to this backend.")).toBeVisible();
      await form.getByRole("button", {name: "Remove fixture.txt", exact: true}).click();
      await expect(form.locator("#creation-uploads .codex-attachment")).toHaveCount(0);
      await backend.selectOption("snajpagent");
      await expect(backend).toHaveValue("snajpagent");
      await expect(model).toHaveValue("gateway-model");
      assert.equal(JSON.parse(await readDraft()).scope.id, scopeID);
      await backend.selectOption("codex", {timeout: 5000});
      await expect(form.locator("[name=uploadScope]")).toHaveValue(scopeID);
    }
    assert.equal(starts, 0);
    assert.deepEqual(errors, []);
  } finally {
    oldCatalog.release();
    releaseModel();
    releaseCodexModels();
    releaseUpload();
  }
}

async function managedNewCatalog(page, mode) {
  const withTeam = mode !== "without-catalog";
  const form = page.locator("#new-session-form");
  const backend = form.locator("[name=backend]"), team = form.locator("[name=team]");
  const provider = form.locator("[name=provider]"), model = form.locator("[name=model]");
  const effort = form.locator("[name=effort]"), text = form.locator("[name=goal]");
  const submit = form.getByRole("button", {name: "Create session", exact: true});
  const readDraft = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), draftKey);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(baseURL);
  await expect(backend).toBeEnabled();
  const requestId = (await readDraft()).requestId;
  await expect(form.getByRole("button", {name: "Add attachments", exact: true})).toBeEnabled();
  let ordinary;
  if (withTeam) {
    await expect(team).toHaveValue("delegated");
    await team.selectOption("solo");
    if (mode === "fixed") await form.locator("[name=daybreak]").check();
    await text.fill("Lead-only creation with a managed catalog.");
    ordinary = await readDraft();
    assert.equal(ordinary.team, "solo");
    assert.ok(ordinary.model && ordinary.effort && ordinary.catalogDigest);
    await page.reload();
    await expect(team).toHaveValue("solo");
    await expect(model).toHaveValue(ordinary.model);
    await expect(effort).toHaveValue(ordinary.effort);
    if (mode === "selectable") {
      await page.evaluate(key => {
        const draft = JSON.parse(sessionStorage.getItem(key));
        draft.catalogDigest = "0".repeat(64);
        draft.catalogRejected = true;
        sessionStorage.setItem(key, JSON.stringify(draft));
      }, draftKey);
      await page.reload();
      await expect(form.locator("[data-team-catalog-acknowledgement]")).toBeVisible();
      await expect(submit).toBeDisabled();
    }
  } else {
    await expect(team).toHaveCount(0);
  }
  const chooseManaged = async () => {
    await expect(backend).toBeEnabled();
    await expect(form.getByRole("button", {name: "Add attachments", exact: true})).toBeEnabled();
    await backend.selectOption("snajpagent");
    await expect(model).toHaveValue("fixture-model");
    await expect(effort).toHaveValue("low");
    await expect(provider).toHaveValue("fixture-gateway");
    await expect(submit).toBeEnabled();
    if (withTeam) {
      await expect(team).toBeHidden();
      await expect(team).toBeDisabled();
      await expect(form.locator("[name=catalogDigest]")).toBeDisabled();
      await expect(form.locator("[data-team-description]")).toBeHidden();
      await expect(form.locator("[data-team-catalog-acknowledgement]")).toBeHidden();
    }
  };
  await chooseManaged();
  if (withTeam) {
    await backend.selectOption("codex");
    await expect(team).toBeVisible();
    await expect(team).toBeEnabled();
    await expect(team).toHaveAttribute("required", "");
    await expect(team).toHaveValue("solo");
    await expect(model).toHaveValue(ordinary.model);
    await expect(effort).toHaveValue(ordinary.effort);
    if (mode === "selectable") {
      await expect(form.locator("[data-team-catalog-acknowledgement]")).toBeVisible();
      await expect(submit).toBeDisabled();
    } else {
      await expect(form.locator("[name=daybreak]")).toBeChecked();
    }
    await chooseManaged();
  }
  await form.getByText("Options", {exact: true}).click();
  await expect(model).toHaveAccessibleName("Model");
  await expect(effort).toHaveAccessibleName("Reasoning effort");
  await form.locator("[name=name]").fill("catalog-lead");
  await text.fill("Start with only the lead.");
  if (mode === "selectable") await form.getByRole("checkbox", {name: "Manage goals automatically"}).uncheck();
  const draft = await readDraft();
  assert.deepEqual([draft.requestId, draft.schema, draft.team, draft.catalogDigest, draft.provider, draft.model, draft.effort, draft.goal],
    [requestId, 8, "", "", "fixture-gateway", "fixture-model", "low", "Start with only the lead."]);
  const accepted = page.waitForResponse(response => new URL(response.url()).pathname === "/sessions" && response.request().method() === "POST");
  await submit.click();
  const response = await accepted;
  assert.equal(response.status(), 202);
  const sent = new URLSearchParams(response.request().postData());
  assert.equal(sent.has("team"), false);
  assert.equal(sent.has("catalogDigest"), false);
  assert.deepEqual([sent.get("backend"), sent.get("provider"), sent.get("model"), sent.get("effort"), sent.get("clientRequestId")],
    ["snajpagent", "fixture-gateway", "fixture-model", "low", requestId]);
  await expect(page).toHaveURL(baseURL + "/creations/" + requestId + "/");
  console.log(requestId);
  assert.deepEqual(errors, []);
}

async function snajpagentNewNaming(page, policy, variant) {
  const form = page.locator("#new-session-form"), backend = form.locator("[name=backend]");
  const team = form.locator("[name=team]"), name = form.locator("[name=name]");
  const goal = form.locator("[name=goal]"), options = form.locator("details");
  const submit = form.getByRole("button", {name: "Create session", exact: true});
  const readDraft = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), draftKey);
  const naming = holdReply(), names = [], creates = [];
  const manual = variant === "manual", direct = variant === "direct";
  const selectedTeam = manual || direct ? "delegated_4" : variant;
  await page.setExtraHTTPHeaders(direct ? {"X-Fixture-New-Naming": "direct", "X-Fixture-Goals": "full"} : {"X-Fixture-New-Naming": "enabled"});
  await page.route("**/api/models*", route => {
    const models = new Map([["fixture-solo", new Set(["low"])]]);
    for (const [model, effort] of Object.values(policy.presets)) {
      if (!models.has(model)) models.set(model, new Set());
      models.get(model).add(effort);
    }
    return route.fulfill({json: [...models].map(([model, efforts]) => ({
      model, displayName: model, isDefault: model === "fixture-solo", defaultReasoningEffort: [...efforts][0],
      supportedReasoningEfforts: [...efforts].map(reasoningEffort => ({reasoningEffort})),
    }))});
  });
  await page.route("**/api/session-name", async route => {
    const body = new URLSearchParams(route.request().postData());
    names.push(body);
    await naming.wait();
    if (manual) return route.fulfill({status: 503, json: {error: "Synthetic naming refusal"}});
    return route.fulfill({json: {requestId: body.get("clientRequestId"), name: "Dated-request"}});
  });
  await page.route("**/sessions", async route => {
    const body = route.request().postData(), fields = new URLSearchParams(body);
    creates.push({body, draft: await readDraft()});
    if (direct && creates.length === 1) return route.abort("connectionreset");
    const requestId = fields.get("clientRequestId"), url = `/creations/${requestId}/`;
    await page.route(url => url.pathname === `/creations/${requestId}/`, destination => destination.fulfill({body: "Fixture accepted"}));
    return route.fulfill({status: 202, json: {backend: "snajpagent", requestId, url, attempt: 1, receiptId: "f".repeat(64)}});
  });
  await page.goto(baseURL + "/fixture/full-team");
  await expect(backend).toBeEnabled();
  await expect(form.locator("[name=uploadScope]")).not.toHaveValue("");
  await expect(submit).toBeEnabled();
  await backend.selectOption("snajpagent");
  await team.selectOption(selectedTeam);
  const provider = form.locator("[name=provider]");
  await expect(provider).toHaveValue("codex-lb");
  if (direct) {
    const daybreak = form.locator("[name=daybreak]"), goals = form.locator("[name=automaticGoals]");
    await expect(daybreak).toBeHidden();
    await expect(goals).not.toBeChecked();
    await provider.selectOption("openai");
    await expect(daybreak).toBeVisible();
    await expect(daybreak).not.toBeChecked();
    await daybreak.check();
    await goals.check();
    await backend.selectOption("codex");
    await expect(daybreak).not.toBeChecked();
    await backend.selectOption("snajpagent");
    await expect(team).toHaveValue(selectedTeam);
    await expect(provider).toHaveValue("openai");
    await expect(daybreak).toBeChecked();
    await expect(goals).toBeChecked();
    if (policy.default !== selectedTeam) {
      await team.selectOption(policy.default);
      await expect(provider).toHaveValue("openai");
      await expect(form.locator("[data-creation-provider-help]")).toContainText("unavailable for the selected starting team");
      await expect(submit).toBeDisabled();
      await team.selectOption(selectedTeam);
      await expect(daybreak).toBeChecked();
      await expect(goals).toBeChecked();
      await expect(submit).toBeEnabled();
    }
  }
  if (manual) {
    await backend.selectOption("codex");
    await backend.selectOption("snajpagent");
    await expect(team).toHaveValue(selectedTeam);
    await options.locator("summary").click();
    await expect(name).toHaveAccessibleName("Custom short name (optional)");
    await name.fill("invalid name");
    await options.locator("summary").click();
  }
  await goal.fill("Synthetic request for New naming.");
  await expect(form.locator("[name=browserNotificationsEnabled]")).toBeChecked();
  await expect(options).toHaveJSProperty("open", false);
  await expect(submit).toBeEnabled();
  if (manual) {
    await submit.click();
    await expect(options).toHaveJSProperty("open", true);
    await expect(name).toBeFocused();
    assert.deepEqual([names.length, creates.length], [0, 0]);
    await name.fill("");
    await options.locator("summary").click();
  }
  const original = await readDraft();
  await submit.click();
  await expect.poll(() => names.length).toBe(1);
  await expect(submit).toBeDisabled();
  await expect(goal).toBeDisabled();
  await expect(team).toBeDisabled();
  await expect(backend).toBeDisabled();
  assert.deepEqual(await readDraft(), original);
  await form.evaluate(node => node.requestSubmit());
  assert.deepEqual([names.length, creates.length], [1, 0]);
  const nameBody = names[0];
  assert.deepEqual(nameBody.getAll("name"), [""]);
  assert.equal(nameBody.get("clientRequestId"), original.requestId);
  assert.equal(nameBody.get("creation_date"), original.date);
  assert.equal(nameBody.get("goal"), original.goal);
  assert.equal(nameBody.get("browserNotificationsEnabled"), "true");
  assert.equal(nameBody.get("provider"), direct ? "openai" : "codex-lb");
  assert.equal(nameBody.get("daybreak"), direct ? "true" : null);
  assert.equal(nameBody.get("automaticGoals"), direct ? "true" : null);
  if (selectedTeam === "solo") {
    assert.equal(nameBody.has("team"), false);
    assert.deepEqual([nameBody.get("model"), nameBody.get("effort")], ["fixture-solo", "low"]);
  } else {
    assert.deepEqual([nameBody.get("team"), nameBody.get("catalogDigest"), nameBody.get("model"), nameBody.get("effort")],
      [selectedTeam, policy.digest, ...policy.presets[selectedTeam]]);
  }
  naming.release();
  if (manual) {
    await expect(form.getByText("Unable to name the session. Try again or enter a custom short name in Options.")).toBeVisible();
    await expect(submit).toBeEnabled();
    await expect(goal).toBeEnabled();
    assert.deepEqual(await readDraft(), original);
    assert.equal(creates.length, 0);
    await options.locator("summary").click();
    await name.fill("Explicit_Name");
    await options.locator("summary").click();
    await submit.click();
  }
  if (direct) {
    await expect(form.getByRole("button", {name: "Recover saved request"})).toBeVisible();
    assert.deepEqual([names.length, creates.length], [1, 1]);
    await page.reload();
  }
  await expect(page).toHaveURL(baseURL + `/creations/${original.requestId}/`);
  assert.deepEqual([names.length, creates.length], [1, direct ? 2 : 1]);
  if (direct) assert.equal(creates[1].body, creates[0].body);
  nameBody.set("name", manual ? "Explicit_Name" : "Dated-request");
  assert.equal(creates[0].body, nameBody.toString());
  assert.equal(creates[0].draft.body, creates[0].body);
  assert.equal(creates[0].draft.name, nameBody.get("name"));
  assert.equal(creates[0].draft.requestId, original.requestId);
}

async function snajpagentFullTeam(page, policy) {
  const form = page.locator("#new-session-form");
  const backend = form.locator("[name=backend]"), team = form.locator("[name=team]");
  const model = form.locator("[name=model]"), effort = form.locator("[name=effort]");
  const gateway = form.locator("[name=provider]");
  const description = form.locator("[data-team-description]");
  const automaticGoals = form.getByRole("checkbox", {name: "Manage goals automatically"});
  const goalConflict = form.getByText("Turn off automatic goals to start a Full team.", {exact: true});
  const submit = form.getByRole("button", {name: "Create session", exact: true});
  const readDraft = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), draftKey);
  const errors = [], sent = [];
  let soloOnly = false, rejectCatalog = true;
  page.on("pageerror", error => errors.push(error.message));
  await page.route("**/api/models*", route => {
    const models = new Map([["fixture-solo", new Set(["low"])]]);
    if (!soloOnly) {
      for (const [id, thinking] of Object.values(policy.presets)) {
        if (!models.has(id)) models.set(id, new Set());
        models.get(id).add(thinking);
      }
    }
    return route.fulfill({json: [...models].map(([id, settings]) => ({
      model: id, isDefault: id === "fixture-solo", defaultReasoningEffort: [...settings][0],
      supportedReasoningEfforts: [...settings].map(reasoningEffort => ({reasoningEffort})),
    }))});
  });
  await page.route("**/sessions", async route => {
    const body = route.request().postData();
    sent.push(body);
    if (!rejectCatalog) return route.abort("connectionreset");
    rejectCatalog = false;
    const fields = new URLSearchParams(body);
    return route.fulfill({status: 409, json: {
      code: "preparation_catalog_stale", requestId: fields.get("clientRequestId"),
      catalogDigest: fields.get("catalogDigest"),
    }});
  });
  await page.goto(baseURL + "/fixture/full-team");
  await expect(backend).toBeEnabled();
  await expect(automaticGoals).not.toBeChecked();
  await expect(form.locator("[name=uploadScope]")).not.toHaveValue("");
  await team.selectOption("lead_reviewed");
  await backend.selectOption("snajpagent");
  await expect(team).toHaveValue(policy.default);
  await expect(gateway).toHaveValue("fixture-gateway");
  await expect(gateway).toBeDisabled();
  await expect(team.locator('option[value="lead_reviewed"]')).toHaveAttribute("disabled", "");
  await form.getByText("Options", {exact: true}).click();
  await expect(model).toHaveValue(policy.presets[policy.default][0]);
  await expect(effort).toHaveValue(policy.presets[policy.default][1]);
  await expect(model).toBeDisabled();
  await expect(effort).toBeDisabled();
  await expect(description).toContainText("Roles:");
  await expect(description).toContainText("The lead hosts an IRC room. All team members join automatically. Follow their conversation in the Team tab.");
  await form.locator("[name=name]").fill("full-team");
  await form.locator("[name=goal]").fill("Start a full team.");
  await expect(submit).toBeEnabled();
  const first = await readDraft();
  await expect(automaticGoals).toBeHidden();
  assert.equal(Object.hasOwn(first, "automaticGoals"), false);
  assert.deepEqual([first.team, first.catalogDigest, first.model, first.effort],
    [policy.default, policy.digest, ...policy.presets[policy.default]]);
  await backend.selectOption("codex");
  await expect(team).toHaveValue("lead_reviewed");
  await backend.selectOption("snajpagent");
  await expect(team).toHaveValue(policy.default);
  await team.selectOption("solo");
  await expect(description).not.toContainText("hosts an IRC room");
  await expect(model).toHaveValue("fixture-solo");
  await expect(model).toBeEnabled();
  const solo = await readDraft();
  assert.deepEqual([solo.schema, solo.team, solo.catalogDigest], [8, "", ""]);
  await page.reload();
  await expect(backend).toHaveValue("snajpagent");
  await expect(team).toHaveValue("solo");
  await expect(submit).toBeEnabled();

  const variant = Object.hasOwn(policy.presets, "delegated_4") ? "delegated_4" : "delegated_6";
  await page.setExtraHTTPHeaders({"X-Fixture-Goals": "enabled"});
  await page.reload();
  await expect(backend).toBeEnabled();
  await expect(backend).toHaveValue("snajpagent");
  await expect(automaticGoals).not.toBeChecked();
  await automaticGoals.check();
  assert.equal((await readDraft()).automaticGoals, true);
  await team.selectOption(variant);
  await expect(goalConflict).toBeVisible();
  await expect(submit).toBeDisabled();
  assert.equal((await readDraft()).automaticGoals, true);
  await backend.selectOption("codex");
  await backend.selectOption("snajpagent");
  await expect(goalConflict).toBeVisible();
  assert.equal((await readDraft()).automaticGoals, true);
  await page.setExtraHTTPHeaders({});
  await page.reload();
  await expect(goalConflict).toBeVisible();
  await expect(automaticGoals).toBeChecked();
  await expect(submit).toBeDisabled();
  await automaticGoals.uncheck();
  await expect(goalConflict).toBeHidden();
  await expect(automaticGoals).toBeHidden();
  await expect(submit).toBeEnabled();
  assert.equal((await readDraft()).automaticGoals, false);
  await page.setExtraHTTPHeaders({"X-Fixture-Goals": "full"});
  await page.reload();
  await expect(backend).toBeEnabled();
  await expect(automaticGoals).toBeVisible();
  await expect(automaticGoals).not.toBeChecked();
  await automaticGoals.check();
  await expect(goalConflict).toBeHidden();
  await expect(submit).toBeEnabled();
  assert.equal((await readDraft()).automaticGoals, true);
  soloOnly = true;
  await page.reload();
  await expect(team).toHaveValue(variant);
  await expect(description).toContainText("does not support this team's lead settings");
  await expect(submit).toBeDisabled();
  soloOnly = false;
  await page.reload();
  await expect(submit).toBeEnabled();
  await submit.click();
  const acknowledge = form.locator("[data-team-catalog-acknowledge]");
  await expect(acknowledge).toBeVisible();
  await expect(submit).toBeDisabled();
  await expect(team).toHaveValue(variant);
  await acknowledge.check();
  await expect(submit).toBeEnabled();
  await submit.click();
  await expect(page.locator("#new-session-recovery")).toBeVisible();
  await expect(team).toBeDisabled();
  const frozen = await readDraft();
  assert.equal(frozen.requestId, first.requestId);
  assert.equal(frozen.body, sent[1]);
  const fields = new URLSearchParams(frozen.body);
  assert.equal(fields.get("automaticGoals"), "true");
  assert.deepEqual(["team", "catalogDigest", "model", "effort", "provider", "backend"].map(key => fields.get(key)),
    [variant, policy.digest, ...policy.presets[variant], "fixture-gateway", "snajpagent"]);
  await page.setExtraHTTPHeaders({"X-Fixture-Team": "unavailable"});
  await page.reload();
  await expect.poll(() => sent.length).toBe(3);
  assert.equal(sent[2], frozen.body);
  assert.deepEqual(await readDraft(), frozen);
  assert.deepEqual(errors, []);
  console.log(`Rendered ${policy.default} and ${variant}; preserved Solo and exact Full team recovery.`);
}

async function protectedTeamStatistics(page) {
  page.setDefaultTimeout(5000);
  page.setDefaultNavigationTimeout(5000);
  const panel = page.locator("#team");
  const calls = [];
  const firstResult = Promise.withResolvers(), secondResult = Promise.withResolvers();
  let roomReads = 0;
  await page.clock.install();
  await page.route("**/api/sessions/fixture/team", route => {
    roomReads++;
    return route.fulfill({status: 404, json: {}});
  });
  await page.route("**/api/sessions/fixture/team-stats?roster=3", async route => {
    const scope = route.request().headers()["x-workspace-team-scope"];
    assert.equal(scope, "b".repeat(64));
    const poll = calls.push(route.request().method());
    if (poll === 3) return route.abort("connectionreset");
    if (poll >= 5 && poll <= 8) return route.fulfill({status: 503, json: {}});
    if (poll >= 10) return route.fulfill({status: 403, json: {}});
    const now = await page.evaluate(() => Date.now());
    const observed = currentState => ({currentState, observedAtMs: now});
    const counts = (address, sent, tools) => ({address, state: "ready", observed: {
      ...observed("idle"), sent, tools, turn: "last",
    }});
    if (poll === 2) {
      await secondResult.promise;
      return route.fulfill({json: {teamScope: scope, roster: "3", members: [
        {address: "lead", state: "ready", observed: {
          ...observed("working"), sent: 0, tools: 3, turn: "current", startedAtMs: now - 18000, sampled: true,
        }},
        counts("implementer0", 2, 0),
        counts("implementer1", 0, 0),
        counts("implementer2", 1, 0),
        counts("architect0", 1, 0),
        counts("implementer3", 0, 1),
        {address: "observer0", state: "ready", observed: {
          currentState: "working", observedAtMs: now - 8000, startedAtMs: now - 10000,
          sent: 0, tools: 1, turn: "current",
        }},
        counts("reviewer0", 0, 1),
      ]}});
    }
    if (poll === 4 || poll === 9) {
      return route.fulfill({json: {teamScope: scope, roster: "3", members: [
        {address: "lead", state: "ready", observed: observed("idle")},
        {address: "implementer0", state: "ready", observed: {
          currentState: "idle", observedAtMs: now - 17000, sent: 2, tools: 0, turn: "last", idleMs: 12000,
        }},
        {address: "observer0", state: "ready", observed: {
          currentState: "working", observedAtMs: now - 2000, sent: 0, tools: 1, turn: "current", startedAtMs: now - 6000,
        }},
      ]}});
    }
    await firstResult.promise;
    return route.fulfill({json: {teamScope: scope, roster: "3", members: [
      {address: "lead", state: "ready", observed: {
        ...observed("working"), sent: 0, tools: 3, turn: "current", startedAtMs: now - 12000,
      }},
      {address: "implementer0", state: "ready", observed: {...observed("idle"), sent: 2, tools: 0, turn: "last", idleMs: 12000}},
      {address: "implementer1", state: "ready"},
      {address: "implementer2", state: "ready", snapshot: {stale: true, currentState: "working", sentMessages: 2,
        workingMs: 4000, waitingMs: 0, idleMs: 0}},
      {address: "architect0", state: "ready", observed: {...observed("working"), sent: 1, tools: 0}},
      {address: "implementer3", state: "ready", observed: {...observed("idle"), idleMs: 5000}},
      {address: "observer0", state: "ready", observed: {
        ...observed("working"), startedAtMs: now + 1000, sent: 0, turn: "current", sampled: true,
      }},
      {address: "reviewer0", state: "ready", observed: observed("idle")},
    ]}});
  });
  await page.goto(baseURL + "/fixture/team-room");
  assert.deepEqual(calls, []);
  await page.locator("#session-tab-team").click();
  await expect(panel).toHaveAttribute("data-team-irc", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa");
  await expect(panel).toHaveAttribute("data-team-irc-automatic", "");
  await expect(panel.getByRole("heading", {name: "Team IRC"})).toHaveCount(0);
  await expect(panel.locator('[data-action^="irc-"]')).toHaveCount(0);

  const lead = panel.locator('[data-team-stats="lead"]');
  const peer = panel.locator('[data-team-stats="implementer0"]');
  const missing = panel.locator('[data-team-stats="implementer1"]');
  const stale = panel.locator('[data-team-stats="implementer2"]');
  const cell = (row, metric) => row.locator(`[data-team-metric="${metric}"]`);
  const coverage = address => panel.locator(`[data-team-stats="${address}"] .team-coverage`);
  await expect(cell(lead, "activity")).toHaveText("Loading…");
  await expect(cell(lead, "sent")).toHaveText("-");
  firstResult.resolve();
  await expect(cell(lead, "activity")).toHaveText("Active");
  await expect(cell(lead, "sent")).toHaveText("0");
  await expect(cell(lead, "received")).toHaveText("-");
  await expect(cell(lead, "tools")).toHaveText("3");
  await expect(coverage("lead")).toHaveText("Partial · 12s this turn");
  await expect(coverage("lead")).toHaveAttribute("title", "Sent and tools cover the current turn. 12s this turn");
  await expect(cell(lead, "working")).toHaveText("-");
  await expect(cell(peer, "activity")).toHaveText("Idle");
  await expect(cell(peer, "idle")).not.toHaveText("-");
  await expect(cell(peer, "sent")).toHaveText("2");
  await expect(cell(peer, "tools")).toHaveText("0");
  await expect(coverage("implementer0")).toHaveText("Partial · Last turn");
  await expect(coverage("implementer0")).toHaveAttribute("title",
    "Sent and tools cover the last turn. Idle shows time since the last turn.");
  await expect(coverage("architect0")).toHaveText("Partial");
  await expect(coverage("architect0")).toHaveAttribute("title",
    "Sent and tools cover the current turn. Idle shows time since the last turn.");
  await expect(coverage("implementer3")).toHaveAttribute("title", "Idle shows time since the last turn.");
  await expect(coverage("observer0")).toHaveText("Partial");
  await expect(coverage("observer0")).toHaveAttribute("title", "Partial statistics");
  await expect(cell(missing, "activity")).toHaveText("-");
  await expect(cell(missing, "activity")).toHaveAttribute("title", "");
  await expect(cell(stale, "activity")).toHaveText("-");
  await expect(cell(stale, "sent")).toHaveText("2");
  await expect(cell(stale, "working")).toHaveText("4s");
  await expect(panel.locator("[data-team-stats]")).toHaveCount(8);
  await expect(cell(panel.locator('[data-team-stats="reviewer0"]'), "activity")).toHaveText("Idle");
  await page.clock.fastForward(5100);
  await expect.poll(() => calls.length).toBe(2);
  await expect(cell(lead, "activity")).toHaveText("Active");
  await expect(cell(lead, "sent")).toHaveText("0");
  secondResult.resolve();
  await expect(coverage("lead")).toHaveText("Partial · 18s this turn · Last sample");
  await expect(cell(lead, "sent")).toHaveText("0");
  await expect(cell(lead, "working")).toHaveText("-");
  await expect(cell(lead, "waiting")).toHaveText("-");
  for (const [address, sent] of Object.entries({
    lead: 0, architect0: 1, implementer0: 2, implementer1: 0, implementer2: 1, implementer3: 0, observer0: 0, reviewer0: 0,
  })) {
    await expect(cell(panel.locator(`[data-team-stats="${address}"]`), "sent")).toHaveText(String(sent));
  }
  await page.clock.fastForward(5100);
  await expect.poll(() => calls.length).toBe(3);
  await expect(cell(lead, "sent")).toHaveText("-");
  await expect(cell(lead, "activity")).toHaveText("Active");
  await expect(coverage("lead")).toHaveText("Partial · 18s this turn");
  await expect(cell(peer, "sent")).toHaveText("2");
  const observer = panel.locator('[data-team-stats="observer0"]');
  await expect(cell(observer, "activity")).toHaveText("Active");
  await page.clock.fastForward(2100);
  await expect(cell(observer, "activity")).toHaveText("-");
  await expect(cell(peer, "sent")).toHaveText("2");
  await page.clock.fastForward(3100);
  await expect(cell(lead, "activity")).toHaveText("Idle");
  await expect(coverage("lead")).toHaveText("Partial");
  await expect(cell(lead, "sent")).toHaveText("-");
  await page.clock.fastForward(5100);
  await expect(cell(lead, "activity")).toHaveText("Couldn’t load activity");
  await expect(cell(peer, "sent")).toHaveText("2");
  await expect(cell(peer, "idle")).toHaveText("12s");
  await expect(cell(observer, "sent")).toHaveText("0");
  await expect(coverage("observer0")).toHaveText("Partial · 4s this turn");
  await page.clock.fastForward(5100);
  await expect.poll(() => calls.length).toBe(6);
  await page.clock.fastForward(3100);
  await expect(cell(observer, "sent")).toHaveText("-");
  await expect(coverage("observer0")).toBeHidden();
  await expect(cell(observer, "activity")).toHaveText("Couldn’t load activity");
  await expect(cell(peer, "sent")).toHaveText("2");
  assert.equal(calls.length, 6);
  await page.clock.fastForward(2000);
  await expect.poll(() => calls.length).toBe(7);
  await page.clock.fastForward(3100);
  await expect(cell(peer, "idle")).toHaveText("-");
  await expect(cell(peer, "sent")).toHaveText("-");
  await expect(cell(peer, "activity")).toHaveText("Couldn’t load activity");
  assert.equal(calls.length, 7);
  await page.clock.fastForward(2100);
  await expect.poll(() => calls.length).toBe(8);
  await expect(cell(peer, "sent")).toHaveText("-");
  await page.clock.fastForward(5100);
  await expect(cell(peer, "sent")).toHaveText("2");
  await expect(cell(peer, "activity")).toHaveText("Idle");
  await page.clock.fastForward(5100);
  await expect(cell(peer, "activity")).toHaveText("Couldn’t load activity");
  await expect(cell(peer, "sent")).toHaveText("-");
  await expect(coverage("lead")).toHaveText("Partial");
  await expect(coverage("lead")).toBeHidden();
  await page.setViewportSize({width: 390, height: 844});
  const conversation = peer.getByRole("button", {name: "Conversation"});
  assert.equal(await conversation.evaluate(button => getComputedStyle(button).whiteSpace), "nowrap");
  await conversation.click();
  await expect(page).toHaveURL(/[?]member=implementer0#codex$/);
  assert.deepEqual(calls, Array(10).fill("GET"));
  assert.equal(roomReads, 0);

  await page.goto(baseURL + "/fixture/team-room?legacy=1");
  await page.locator("#session-tab-team").click();
  await expect(panel.locator('[data-action^="irc-"]')).toHaveCount(0);
  assert.equal(await panel.getAttribute("data-team-irc"), null);
  assert.equal(roomReads, 0);
  console.log("Protected Team metrics, Conversation action, and absence of Team Room requests passed.");
}

async function protectedScheduledWake(page) {
  page.setDefaultTimeout(5000);
  const start = Date.parse("2026-12-31T23:59:54Z");
  const leadScope = "a".repeat(64), teamScope = "b".repeat(64), memberScope = "c".repeat(64);
  const threadId = "1".repeat(32), frontier = "e".repeat(64), member = "implementer0";
  const dayEnd = start + 4_000, nextDay = start + 7_000;
  const counters = {lead: 0, selected: 0, team: 0, peers: 0};
  const sends = [];
  let leadWake = nextDay, memberWake = dayEnd, working = false;
  await page.clock.install({time: start});
  await page.clock.pauseAt(start + 500);
  const observation = (observedAtMs, waitUntilMs, currentState = "idle") => ({observedAtMs, currentState, waitUntilMs});
  const now = () => page.evaluate(() => Date.now());
  const history = (id, status) => ({threadId: id, status, entries: [], hasOlder: false, olderCursor: null});
  await page.route("**/codex/conversations/fixture/thread/page", route =>
    route.fulfill({json: history(threadId, "idle")}));
  await page.route("**/api/sessions/fixture/team-thread?**", route => {
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], memberScope);
    const transcript = history(memberScope, "unknown");
    transcript.entries.push({itemId: `${threadId}/0`, kind: "agentMessage", text: "Fixture member ready"});
    return route.fulfill({json: {member, transcript}});
  });
  await page.route("**/codex/conversations/fixture/activity", async route => {
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], leadScope);
    counters.lead++;
    const observed = await now();
    return route.fulfill({json: {...observation(observed, leadWake, working ? "working" : "idle"),
      threadId, stateSinceMs: observed - 2_000, startedAtMs: working ? observed - 1_000 : undefined}});
  });
  await page.route("**/api/sessions/fixture/team-stats?**", async route => {
    const params = new URL(route.request().url()).searchParams;
    const observed = await now();
    const worker = observation(observed, memberWake), lead = observation(observed, leadWake, working ? "working" : "idle");
    const row = (address, snapshot) => ({address, state: "ready", snapshot});
    if (params.get("member") === member) {
      assert.equal(route.request().headers()["x-workspace-conversation-scope"], memberScope);
      counters.selected++;
      return route.fulfill({headers: {"X-Workspace-Send-Frontier": frontier}, json: {
        members: [row(member, {...worker, threadId: memberScope, stateSinceMs: observed - 1_000})],
      }});
    }
    assert.equal(route.request().headers()["x-workspace-team-scope"], teamScope);
    const focused = params.get("peers");
    if (focused) {
      counters.peers++;
      return route.fulfill({json: {teamScope, roster: "3", focused, members: focused === "lead" ?
        [row(member, worker)] : [row("lead", lead)]}});
    }
    counters.team++;
    return route.fulfill({json: {teamScope, roster: "3", members: [
      {address: "lead", state: "ready", observed: lead},
      {address: member, state: "ready", observed: {...worker, idleMs: 12000, turn: "last", sent: 0, tools: 1}},
    ]}});
  });
  await page.route("**/codex/conversations/fixture~implementer0/message", route => {
    const request = route.request(), body = request.postDataJSON();
    assert.equal(request.headers()["x-workspace-conversation-scope"], memberScope);
    assert.equal(request.headers()["x-workspace-send-frontier"], frontier);
    sends.push(body);
    return route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": "event/17/input_received"}, json: {
      clientUserMessageId: body.clientUserMessageId, turnId: "2".repeat(32), steered: false,
    }});
  });

  const url = baseURL + "/fixture/team-wake";
  const badge = page.locator("#codex-status"), label = page.locator("#codex-work-label");
  const time = page.locator("#codex-work-elapsed");
  const teamCell = (address, metric = "activity") =>
    page.locator(`[data-team-stats="${address}"] [data-team-metric="${metric}"]`);
  const sameDay = "Wakes at 11:59:58 PM", tomorrow = /Wakes at Jan 1, 2027.*12:00:01 AM/;
  await page.goto(url);
  await expect(badge).toHaveText("Sleeping");
  await expect(time).toBeVisible();
  await expect(time).toHaveText(tomorrow);
  assert.match(await time.ariaSnapshot(), tomorrow);
  await expect(label).toHaveText(`Sleeping · ${member} sleeping · ${sameDay}`);
  const originalReads = {...counters};
  await page.clock.runFor(3_600);
  await expect(label).toHaveText("Sleeping");
  assert.deepEqual(counters, originalReads, "peer wake expiration performs no read");

  await page.locator("#session-tab-team").click();
  await expect(teamCell("lead")).toHaveText(tomorrow);
  await expect(teamCell(member)).toHaveText("Idle");
  await expect(teamCell(member, "idle")).toHaveText("12s");
  const originalTeamReads = counters.team;
  await page.clock.runFor(3_000);
  await expect(teamCell("lead")).toHaveText("Idle");
  assert.equal(counters.team, originalTeamReads, "Team wake expiration performs no read");

  leadWake = start + 20_000;
  memberWake = start + 17_000;
  await page.clock.fastForward(5_100);
  await expect(teamCell(member)).toContainText("Sleeping · Wakes at");
  await expect(teamCell(member, "sent")).toHaveText("0");
  await page.locator(`[data-team-stats="${member}"]`).getByRole("button", {name: "Conversation"}).click();
  await page.clock.runFor(300);
  await expect(badge).toHaveText("Sleeping");
  await expect(time).toHaveText(/Wakes at 12:00:11 AM/);
  await expect(page.locator("#transcript")).toContainText("Fixture member ready");
  const draft = page.getByRole("textbox", {name: "Message", exact: true}), send = page.locator("#message-send");
  await draft.fill("One fixture message");
  await expect(send).toBeEnabled();
  await expect(send).toHaveText("Send");
  await send.click();
  await expect(draft).toHaveValue("");
  assert.equal(sends.length, 1);
  assert.match(sends[0].clientUserMessageId, /^[0-9a-f-]{36}$/);
  assert.equal(sends[0].message, "One fixture message");
  assert.equal(sends[0].retry, false);

  // Reload can finish before the conversation module schedules its first
  // activity read. Advance the paused clock while that read starts.
  const reloadWithActivity = async expected => {
    await page.reload();
    await expect.poll(async () => {
      await page.clock.runFor(100);
      return badge.textContent();
    }).toBe(expected);
  };
  await reloadWithActivity("Sleeping");
  memberWake = undefined;
  await reloadWithActivity("Idle");
  await expect(time).toContainText("idle");
  leadWake = await now() + 2_000;
  await page.locator("#codex-member").selectOption("lead");
  await page.clock.runFor(300);
  await expect(badge).toHaveText("Sleeping");
  const leadReads = counters.lead;
  await page.clock.runFor(1_800);
  await expect(badge).toHaveText("Idle");
  assert.equal(counters.lead, leadReads, "selected wake expiration performs no read");
  leadWake = await now() + 20_000;
  working = true;
  await reloadWithActivity("Working");
  await expect(time).toContainText("this turn");
  await expect(page.locator("#codex-work")).not.toContainText("Wakes at");
  assert.equal(sends.length, 1, "expiry, refresh and reload never repeat Send");
  assert.ok(counters.selected > 0 && counters.lead > 0 && counters.team > 0 && counters.peers > 0);
  console.log("Mounted selected, Team and peer wake expiry and one unchanged member Send passed.");
}

(async () => {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const wakeFixture = process.argv[3] === "snajpagent-scheduled-wake";
    const page = await browser.newPage({ignoreHTTPSErrors: true, ...(wakeFixture ? {locale: "en-US", timezoneId: "UTC"} : {})});
    if (process.argv[3] === "codex-blue-preset") {
      const form = page.locator("#new-session-form");
      const field = name => form.locator(`[name=${name}]`);
      const preview = form.locator("[data-creation-starting-models]");
      const conflict = form.locator("[data-creation-daybreak-conflict]");
      const submit = form.getByRole("button", {name: "Create session", exact: true});
      const command = form.locator("[data-cli-command]");
      const copy = form.locator(".cli-preview [data-copy]");
      const blueCommand = "'/nix/store/fixture-viewer/bin/dev-session' --workspace 'fixture' start 'fixture-blue' --daybreak --team 'lead_reviewed' --model 'fixture-override' --effort 'medium'";
      const draft = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), draftKey);
      const attempts = [], errors = [];
      page.on("pageerror", error => errors.push(error.message));
      await page.route("**/sessions", async route => {
        attempts.push(route.request().postData());
        const reply = await route.fetch();
        assert.equal(reply.status(), 202);
        if (attempts.length === 1) await route.abort("failed");
        else await route.fulfill({response: reply});
      });
      await page.goto(baseURL);
      await expect(field("provider").locator("option:checked")).toHaveText("Workspace default (Subscription)");
      await expect(preview).toContainText("Lead · gpt-6.2-sol / xhigh");
      await field("daybreak").selectOption("true");
      await expect(preview).toContainText("Lead · gpt-6.1-sol / xhigh");
      await expect(preview).toContainText("Reviewer · gpt-6-astra / xhigh");
      await field("team").selectOption("solo");
      await expect(preview).toContainText("Lead · gpt-6.1-sol / high");
      await expect(preview).not.toContainText("Reviewer");
      await field("team").selectOption("lead_reviewed");
      await field("daybreak").selectOption("");
      await expect(preview).toContainText("Lead · gpt-6.2-sol / xhigh");
      await form.locator("summary").click();
      await field("name").fill("fixture-standard");
      await expect(command).toHaveValue(/^'\/nix\/store\/fixture-viewer\/bin\/dev-session' --workspace 'fixture' start 'fixture-standard' --team 'lead_reviewed'/);
      await field("daybreak").selectOption("true");
      await field("model").selectOption("gpt-6-sol");
      await expect(conflict).toContainText("lead's model");
      await expect(submit).toBeDisabled();
      await field("model").selectOption("fixture-override");
      await expect(preview).toContainText("Lead · fixture-override / medium");
      await expect(preview).toContainText("Reviewer · gpt-6-astra / xhigh");
      await expect(conflict).toBeHidden();
      await field("goal").fill("Synthetic Blue browser request");
      await field("name").fill("fixture-blue");
      await expect(command).toHaveValue(blueCommand);
      await expect(copy).toBeEnabled();
      await page.evaluate(() => {
        Object.defineProperty(navigator, "clipboard", {value: {
          writeText: async text => { globalThis.copiedFixtureCommand = text; },
        }});
      });
      await copy.click();
      assert.equal(await page.evaluate(() => globalThis.copiedFixtureCommand), blueCommand);
      await form.evaluate(node => {
        delete node.dataset.codexDaybreakCli;
        node.elements.name.dispatchEvent(new Event("input", {bubbles: true}));
      });
      await expect(command).toHaveValue("");
      await expect(copy).toBeDisabled();
      const original = await draft();
      for (const oldMarker of ["gpt-6-sol", null]) {
        await page.evaluate(({key, oldMarker}) => {
          const stored = JSON.parse(sessionStorage.getItem(key));
          if (oldMarker) stored.daybreakPreset = oldMarker;
          else {
            stored.schema = 7;
            delete stored.daybreakPreset;
          }
          sessionStorage.setItem(key, JSON.stringify(stored));
        }, {key: draftKey, oldMarker});
        await page.reload();
        await expect(conflict).toContainText("Use the current Daybreak preset or switch to Standard.");
        await expect(submit).toBeDisabled();
        await expect(field("name")).toHaveValue("fixture-blue");
        await expect(preview).toContainText("Lead · fixture-override / medium");
        await expect(command).toHaveValue("");
        await expect(copy).toBeDisabled();
        await form.getByRole("button", {name: "Use Daybreak settings"}).click();
        await expect(preview).toContainText("Lead · fixture-override / medium");
        await expect(preview).toContainText("Reviewer · gpt-6-astra / xhigh");
        await expect(submit).toBeEnabled();
        await expect(command).toHaveValue(blueCommand);
        await expect(copy).toBeEnabled();
        assert.equal((await draft()).requestId, original.requestId);
        assert.equal((await draft()).daybreakPreset, "blue-v2");
      }
      await form.locator("summary").click();
      await field("name").fill("");
      await expect(field("uploadScope")).not.toHaveValue("");
      await form.locator("#creation-upload-controls input[type=file]").setInputFiles({
        name: "fixture.txt", mimeType: "text/plain", buffer: Buffer.from("Synthetic Blue attachment"),
      });
      await expect(form.locator("#creation-uploads .codex-attachment")).toContainText("Ready");
      await expect(submit).toBeEnabled();
      await submit.click();
      await expect.poll(() => attempts.length).toBe(1);
      await expect(form.getByRole("button", {name: "Recover saved request", exact: true})).toBeEnabled();
      const posted = new URLSearchParams(attempts[0]);
      assert.equal(posted.get("clientRequestId"), original.requestId);
      assert.equal(posted.get("daybreakPreset"), "blue-v2");
      assert.equal(posted.get("model"), "fixture-override");
      assert.equal(posted.has("provider"), false);
      assert.equal(posted.getAll("attachmentIds").length, 1);
      assert.equal((await draft()).body, attempts[0]);
      const recovered = page.waitForResponse(response => response.request().method() === "GET" &&
        new URL(response.url()).pathname === `/api/session-creations/${original.requestId}`);
      await page.reload({waitUntil: "domcontentloaded"});
      assert.equal((await recovered).status(), 200);
      await page.waitForURL(`**/creations/${original.requestId}/`);
      assert.equal(attempts.length, 1);
      assert.deepEqual(errors, []);
      return;
    }
    if (process.argv[3] === "starting-preset") {
      page.setDefaultTimeout(7500);
      const url = baseURL + "/fixture/starting-preset";
      const form = page.locator("#new-session-form");
      const field = name => form.locator(`[name=${name}]`);
      const preview = form.locator("[data-creation-starting-models]");
      const submit = form.getByRole("button", {name: "Create session", exact: true});
      const draft = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), draftKey);
      const errors = [], suggestions = [], attempts = [];
      let memberEffort = true;
      page.on("pageerror", error => errors.push(error.message));
      await page.route("**/api/codex-providers", route => route.fulfill({json: {default: "openai", providers: [
        {id: "codex-lb", label: "Gateway"}, {id: "openai", label: "Codex subscription"},
      ]}}));
      await page.route("**/api/models*", route => {
        const model = (name, efforts, daybreak = false) => ({model: name, defaultReasoningEffort: efforts[0],
          supportedReasoningEfforts: efforts.map(reasoningEffort => ({reasoningEffort})),
          ...(daybreak ? {availableAccessPrograms: {cyber: ["daybreakBlue"], daybreakAvailability: "available"}} : {})});
        return route.fulfill({json: [model("model-solo", ["high"]), model("model-lead", ["high"]),
          model("gpt-6-sol", memberEffort ? ["high", "xhigh"] : ["high"], true), model("model-override", ["low"], true)]});
      });
      await page.route("**/api/session-name", route => {
        const body = new URLSearchParams(route.request().postData());
        suggestions.push(body);
        return route.fulfill({json: {requestId: body.get("clientRequestId"), name: "fixture-preset"}});
      });
      await page.route("**/sessions", route => {
        attempts.push(route.request().postData());
        return route.abort("failed");
      });
      await page.goto(url);
      await expect(field("backend")).toBeEnabled();
      await expect(field("daybreak")).toHaveValue("");
      await expect(preview).toContainText("model-lead / high");
      await field("provider").selectOption("");
      await expect(field("provider").locator("option:checked")).toHaveText("Workspace default (Codex subscription)");
      await field("daybreak").selectOption("true");
      await expect(preview).toContainText("Lead · gpt-6-sol / high");
      await expect(preview).toContainText("Architect · gpt-6-sol / xhigh");
      assert.equal((await draft()).provider, "");
      assert.equal((await draft()).daybreakPreset, "gpt-6-sol");
      await form.locator("summary").click();
      await field("model").selectOption("model-override");
      await expect(preview).toContainText("Architect · gpt-6-sol / xhigh");
      await expect(preview).toContainText("Lead · model-override / low");
      await page.reload();
      await expect(field("backend")).toBeEnabled();
      await expect(preview).toContainText("Lead · model-override / low");
      await field("daybreak").selectOption("");
      await expect(preview).toContainText("Lead · model-override / low");
      await expect(preview).toContainText("Architect · model-architect / xhigh");

      for (const backend of ["pi", "snajpagent"]) {
        await field("backend").selectOption(backend);
        await field("provider").selectOption("openai");
        for (const [team, implementers] of [["solo", 0], ["delegated", 2], ["delegated_4", 4], ["delegated_6", 6]]) {
          await field("team").selectOption(team);
          await field("daybreak").selectOption("true");
          await expect(preview).toContainText("Lead · gpt-6-sol / high");
          if (team === "solo") await expect(preview).not.toContainText("Architect");
          else {
            await expect(preview).toContainText("Architect · gpt-6-sol / xhigh");
            await expect(preview).toContainText(`${implementers} × Implementer · gpt-6-sol / high`);
          }
          await field("daybreak").selectOption("");
        }
      }
      await field("daybreak").selectOption("true");
      await form.locator("summary").click();
      await field("effort").selectOption("xhigh");
      await expect(preview).toContainText("Lead · gpt-6-sol / xhigh");
      await expect(preview).toContainText("6 × Implementer · gpt-6-sol / high");
      await field("goal").fill("Synthetic Daybreak preset start");
      await expect(submit).toBeEnabled();
      await submit.click();
      await expect.poll(() => attempts.length).toBe(1);
      const named = new URLSearchParams(attempts[0]);
      assert.equal(named.get("daybreak"), "true");
      assert.equal(named.get("daybreakPreset"), "gpt-6-sol");
      assert.equal(named.get("model"), "gpt-6-sol");
      assert.equal(named.get("effort"), "xhigh");
      assert.equal(named.get("team"), "delegated_6");
      assert.equal(suggestions.length, 1);
      suggestions[0].set("name", named.get("name"));
      assert.equal(suggestions[0].toString(), attempts[0]);
      await page.reload();
      await expect.poll(() => attempts.length).toBe(2);
      assert.equal(attempts[1], attempts[0]);
      await expect(form.getByRole("button", {name: "Recover saved request", exact: true})).toBeEnabled();
      assert.equal(suggestions.length, 1);
      await page.evaluate(key => sessionStorage.removeItem(key), draftKey);
      memberEffort = false;
      await page.goto(url);
      await field("provider").selectOption("openai");
      await expect(field("model")).toHaveValue("model-lead");
      await field("daybreak").selectOption("true");
      await expect(form.locator("[data-creation-daybreak-conflict]")).toContainText("architect setting (gpt-6-sol / xhigh)");
      await expect(submit).toBeDisabled();
      await field("team").selectOption("solo");
      await expect(form.locator("[data-creation-daybreak-conflict]")).toBeHidden();
      await expect(submit).toBeEnabled();
      await form.locator("summary").click();
      await field("model").selectOption("model-solo");
      await expect(form.locator("[data-creation-daybreak-conflict]")).toContainText("lead's model");
      await expect(submit).toBeDisabled();
      await field("model").selectOption("model-override");
      await expect(form.locator("[data-creation-daybreak-conflict]")).toBeHidden();
      await page.evaluate(key => {
        const stored = JSON.parse(sessionStorage.getItem(key));
        stored.schema = 7;
        delete stored.daybreakPreset;
        sessionStorage.setItem(key, JSON.stringify(stored));
      }, draftKey);
      await page.reload();
      await expect(submit).toBeDisabled();
      await expect(preview).toContainText("Lead · model-override / low");
      await form.getByRole("button", {name: "Use Daybreak settings"}).click();
      await expect(submit).toBeEnabled();
      await expect(preview).toContainText("Lead · model-override / low");
      assert.equal((await draft()).daybreakPreset, "gpt-6-sol");

      await page.evaluate(key => sessionStorage.removeItem(key), draftKey);
      await page.goto(url);
      await expect(field("uploadScope")).not.toHaveValue("");
      await field("backend").selectOption("snajpagent");
      await expect(field("backend")).toHaveValue("snajpagent");
      await field("team").selectOption("solo");
      await field("provider").selectOption("openai");
      await expect(field("model")).toHaveValue("model-solo");
      const description = form.locator("[data-team-description]");
      const conflict = "This team can’t use the selected lead model and reasoning effort. Open Options to choose a supported combination.";
      await form.locator("summary").click();
      await field("model").selectOption("model-override");
      await expect(field("effort")).toHaveValue("low");
      await form.locator("summary").click();
      await expect(field("model")).toBeHidden();
      await field("team").selectOption("delegated_4");
      await expect(field("daybreak")).toHaveValue("");
      await expect(preview).toContainText("Lead · model-override / low");
      await expect(description).toBeVisible();
      await expect(description).toContainText(conflict);
      await expect(submit).toBeDisabled();
      await form.locator("summary").click();
      await expect(field("model")).toBeEnabled();
      assert.deepEqual(await field("model").evaluate(select =>
        Array.from(select.options).filter(option => !option.dataset.savedDraftValue).map(option => option.value)),
        ["model-lead", "model-architect", "gpt-6-sol"]);
      await field("model").selectOption("gpt-6-sol");
      await expect(field("effort")).toHaveValue("xhigh");
      await expect(description).not.toContainText(conflict);
      await expect(field("effort").locator('option[value="high"]')).toHaveCount(0);
      await expect(preview).toContainText("Lead · gpt-6-sol / xhigh");
      await expect(preview).toContainText("Architect · model-architect / xhigh");
      await expect(preview).toContainText("4 × Implementer · model-lead / high");
      await expect(submit).toBeEnabled();
      await page.reload();
      await expect(preview).toContainText("Lead · gpt-6-sol / xhigh");
      await expect(submit).toBeEnabled();

      await page.evaluate(key => {
        const stored = JSON.parse(sessionStorage.getItem(key));
        stored.daybreak = "true";
        delete stored.daybreakPreset;
        sessionStorage.setItem(key, JSON.stringify(stored));
      }, draftKey);
      await page.reload();
      await form.locator("summary").click();
      await expect(field("model")).toBeDisabled();
      await expect(field("effort")).toBeDisabled();
      await expect(submit).toBeDisabled();
      await field("daybreak").selectOption("");
      await field("model").selectOption("gpt-6-sol");
      await expect(field("effort")).toHaveValue("xhigh");
      await field("goal").fill("Synthetic Standard direct start");
      await expect(submit).toBeEnabled();
      await submit.click();
      await expect.poll(() => attempts.length).toBe(3);
      const standard = new URLSearchParams(attempts[2]);
      assert.equal(standard.get("provider"), "openai");
      assert.equal(standard.get("team"), "delegated_4");
      assert.equal(standard.get("model"), "gpt-6-sol");
      assert.equal(standard.get("effort"), "xhigh");
      assert.equal(standard.has("daybreak"), false);
      assert.equal(standard.has("daybreakPreset"), false);
      assert.deepEqual(errors, []);
      return;
    }
    if (process.argv[3] === "snajpagent-full-team") {
      const policy = JSON.parse(process.argv[4]);
      await snajpagentFullTeam(page, policy);
      for (const variant of ["delegated_4", "solo", "manual", "direct"]) {
        const namingPage = await browser.newPage({ignoreHTTPSErrors: true});
        await snajpagentNewNaming(namingPage, policy, variant);
        await namingPage.close();
      }
      return;
    }
    if (process.argv[3] === "snajpagent-team-statistics") {
      await protectedTeamStatistics(page);
      return;
    }
    if (wakeFixture) {
      await protectedScheduledWake(page);
      return;
    }
    if (process.argv[3] === "snajpagent-catalog") {
      await managedNewCatalog(page, process.argv[4]);
      return;
    }
    if (process.argv[3] === "snajpagent-controls") {
      await managedNewControls(page, process.argv[4]);
      return;
    }
    if (process.argv[3] === "pi-direct") {
      const form = page.locator("#new-session-form");
      const backend = form.locator("[name=backend]"), provider = form.locator("[name=provider]");
      const team = form.locator("[name=team]"), thinking = form.locator("[name=effort]");
      const daybreak = form.getByLabel("Enable Daybreak for the lead and starting team");
      const submit = form.getByRole("button", {name: "Create session", exact: true});
      const review = form.getByRole("button", {name: "Use current provider settings"});
      const draft = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), draftKey);
      const bodies = [];
      await page.route("**/api/index-status*", route => route.fulfill({json: {sessions: [], operations: [], authoritative: true}}));
      await page.route("**/api/codex-providers*", route => route.fulfill({json: {
        default: "codex-lb", providers: [{id: "codex-lb", label: "codex-lb"}],
      }}));
      await page.route("**/api/models*", route => route.fulfill({json: []}));
      await page.route("**/api/upload-drafts", route => route.fulfill({status: 503, json: {error: "Fixture has no files"}}));
      await page.route("**/sessions", route => {
        const fields = new URLSearchParams(route.request().postData());
        bodies.push(fields);
        if (bodies.length > 1) return route.fulfill({status: 503, json: {error: "Fixture keeps the exact request"}});
        return route.fulfill({status: 409, json: {requestId: fields.get("clientRequestId"),
          code: "preparation_pi_settings_stale", piProviderDigest: fields.get("piProviderDigest"),
          error: "Pi provider settings have changed. Review your selection."}});
      });
      await page.goto(baseURL + "/fixture/pi-form?previous=1");
      await backend.selectOption("pi");
      await expect(provider).toHaveValue("codex-lb");
      await expect(daybreak).toBeHidden();
      await provider.selectOption("openai");
      await expect(daybreak).toBeVisible();
      await expect(daybreak).not.toBeChecked();
      await expect(team).toHaveValue("lead_reviewed");
      await daybreak.check();
      await form.locator("[name=goal]").fill("Review the Pi team's settings");
      await page.reload({waitUntil: "domcontentloaded"});
      await expect(provider).toHaveValue("openai");
      await expect(team).toHaveValue("lead_reviewed");
      await expect(daybreak).toBeChecked();
      await expect(thinking).toHaveValue("xhigh");
      const reloaded = page.waitForEvent("framenavigated", frame => frame === page.mainFrame());
      await submit.click();
      await reloaded;
      await expect.poll(() => bodies.length).toBe(1);
      await expect(backend).toBeEnabled();
      await expect.poll(async () => (await draft()).body).toBeNull();
      const originalID = (await draft()).requestId;
      assert.equal(bodies[0].get("piProviderDigest"), "d".repeat(64));
      assert.equal(bodies[0].get("daybreak"), "true");

      await page.goto(baseURL + "/fixture/pi-form");
      await expect(review).toBeVisible();
      await expect(review).toBeDisabled();
      await expect(submit).toBeDisabled();
      await provider.selectOption("codex-lb");
      await expect(daybreak).toBeHidden();
      await provider.selectOption("openai");
      await expect(daybreak).toBeChecked();
      await expect(review).toBeVisible();
      await form.locator("summary").click();
      await thinking.selectOption("high");
      await expect(review).toBeEnabled();
      await expect(submit).toBeDisabled();
      assert.equal((await draft()).piProviderDigest, "d".repeat(64));
      await review.click();
      await expect(review).toBeHidden();
      await expect(submit).toBeEnabled();
      assert.equal((await draft()).requestId, originalID);
      assert.equal((await draft()).piProviderDigest, "c".repeat(64));
      assert.equal(bodies.length, 1);
      await expect(provider).toHaveValue("openai");
      await expect(daybreak).toBeChecked();
      await submit.click();
      await expect.poll(() => bodies.length).toBe(2);
      const expected = new URLSearchParams(bodies[0]);
      expected.set("effort", "high");
      expected.set("piProviderDigest", "c".repeat(64));
      assert.equal(bodies[1].toString(), expected.toString());
      console.log("Pi direct default, opt-in and reload, exact stale refusal and explicit settings review passed.");
      return;
    }
    if (process.argv[3] === "attachment-controls") {
      const errors = [], bodies = [];
      page.on("pageerror", error => errors.push(error.message));
      await page.route("**/api/index-status*", route => route.fulfill({json: {sessions: [], operations: [], authoritative: true, generatedAt: new Date().toISOString()}}));
      await page.route("**/api/codex-providers*", route => route.fulfill({json: {default: "openai", providers: [{id: "openai", label: "Codex fixture"}]}}));
      await page.route("**/api/models*", route => route.fulfill({json: [{model: "model-lead", displayName: "Lead model", isDefault: true, defaultReasoningEffort: "high", supportedReasoningEfforts: [{reasoningEffort: "high"}]}]}));
      await page.route("**/api/session-creations/*", route => route.fulfill({status: 404, json: {error: "No fixture creation"}}));
      await page.route("**/sessions", route => {
        bodies.push(new URLSearchParams(route.request().postData()));
        return route.fulfill({status: 503, json: {error: "Fixture retains the original request"}});
      });
      const scopeID = "11111111-1111-4111-8111-111111111111", fileID = "22222222-2222-4222-8222-222222222222";
      const limits = {chunkBytes: 4194304, fileBytes: 1073741824, promptBytes: 2147483648, files: 50};
      let file = null, uploadCreates = 0;
      // All mutations are intercepted: use the actual shared uploader and
      // form serializer without a live upload or session-creation effect.
      await page.route("**/api/upload-drafts", route => route.fulfill({status: 201, json: {id: scopeID, url: "/uploads/d-" + scopeID}}));
      await page.route(url => url.pathname.startsWith("/uploads/d-"), async route => {
        const request = route.request(), path = new URL(request.url()).pathname.split("/");
        if (request.method() === "DELETE") { file = null; return route.fulfill({json: {}}); }
        if (request.method() === "POST" && path.length === 3) {
          const input = request.postDataJSON(); uploadCreates++;
          file = {id: fileID, name: input.name, size: input.size, offset: 0, checksums: [], state: "uploading"};
        } else if (request.method() === "PATCH") file.offset = file.size;
        else if (request.method() === "POST" && path.length === 4) file.state = "ready";
        return route.fulfill({status: request.method() === "POST" && path.length === 3 ? 201 : 200,
          json: path.length === 3 && request.method() === "GET" ? {files: file ? [file] : [], limits} : file});
      });
      const form = page.locator("#new-session-form"), backend = form.locator("[name=backend]");
      const toggle = form.getByRole("button", {name: "Add attachments", exact: true});
      const cards = form.locator("#creation-uploads .codex-attachment");
      const retainPicker = () => page.evaluate(() => { window.creationPicker = document.querySelector("#creation-upload-controls input[type=file]"); });
      const switchBackend = async value => {
        await backend.selectOption(value);
        await expect.poll(() => page.evaluate(() => JSON.parse(sessionStorage.getItem("workspace-portal.creation-draft")).schema)).toBe(value === "pi" ? 5 : 3);
        await expect(toggle).toHaveCount(1);
        await expect(form.locator("#creation-upload-controls input[type=file]")).toHaveCount(1);
        assert.equal(await page.evaluate(() => window.creationPicker === document.querySelector("#creation-upload-controls input[type=file]")), true);
      };
      const attachFile = async () => {
        await toggle.click();
        const choosing = page.waitForEvent("filechooser");
        await form.getByRole("menuitem", {name: "Attach files", exact: true}).click();
        await (await choosing).setFiles({name: "attachment-control.txt", mimeType: "text/plain", buffer: Buffer.from("public fixture attachment")});
        await expect(cards).toHaveCount(1); await expect(cards).toContainText("Ready");
      };
      for (const schema of [5, 4]) {
        await page.goto(baseURL + "/fixture/pi-form", {waitUntil: "domcontentloaded"});
        await expect(toggle).toBeEnabled(); await retainPicker();
        await switchBackend("pi");
        if (schema === 4) {
          // Legacy editable Pi drafts have no attachment scope before mount.
          await page.evaluate(() => {
            const draft = JSON.parse(sessionStorage.getItem("workspace-portal.creation-draft"));
            draft.schema = 4; draft.scope = null;
            sessionStorage.setItem("workspace-portal.creation-draft", JSON.stringify(draft));
          });
          await page.reload({waitUntil: "domcontentloaded"});
          await expect(backend).toHaveValue("pi"); await expect(toggle).toBeEnabled(); await retainPicker();
        }
        const initialScope = await form.locator("[name=uploadScope]").inputValue();
        assert.equal(initialScope, scopeID);
        await attachFile();
        await form.getByRole("button", {name: "Remove attachment-control.txt", exact: true}).click();
        await expect(cards).toHaveCount(0);
        await attachFile(); // This selected file must survive every transition.
        for (const value of ["codex", "pi", "codex", "pi"]) {
          await switchBackend(value);
          await expect(cards).toHaveCount(1); await expect(cards).toContainText("attachment-control.txt");
          assert.equal(await form.locator("[name=uploadScope]").inputValue(), initialScope);
        }
        await page.reload({waitUntil: "domcontentloaded"});
        await expect(backend).toHaveValue("pi"); await expect(toggle).toHaveCount(1); await expect(toggle).toBeEnabled();
        await expect(cards).toHaveCount(1); await expect(cards).toContainText("Ready");
        await form.locator("[name=team]").selectOption("solo");
        await form.locator("[name=goal]").fill("Keep the selected fixture file");
        await form.getByRole("button", {name: "Create session", exact: true}).click();
        await expect.poll(() => bodies.length).toBe(schema === 5 ? 1 : 2);
        const body = bodies.at(-1);
        assert.deepEqual(body.getAll("attachmentIds"), [fileID]);
        assert.equal(body.get("uploadScope"), initialScope); assert.equal(body.get("backend"), "pi");
        const saved = await page.evaluate(() => JSON.parse(sessionStorage.getItem("workspace-portal.creation-draft")));
        assert.equal(saved.body, body.toString()); assert.deepEqual(saved.attachmentIds, [fileID]);
        assert.equal(saved.requestId, body.get("clientRequestId"));
        await page.evaluate(() => sessionStorage.clear()); file = null;
      }
      assert.equal(uploadCreates, 4); assert.deepEqual(errors, []);
      console.log("Current Pi5 and retained Pi4 keep one picker, scope/files/removal/reload and exact submitted attachment IDs");
      return;
    }
    if (process.argv[3] === "pi-only") {
      let uploadCalls=0, postBodies=[], statusMode="missing", releaseModels;
      let releaseConversation, conversationHeld=false, firstConversation=true;
      const conversationReady=new Promise(resolve=>{releaseConversation=resolve;});
      await page.route("**/codex/assets/conversation.js*",async route=>{
        if(firstConversation){firstConversation=false;conversationHeld=true;await conversationReady;}
        await route.continue();
      });
      try {
      const errors=[];page.on("pageerror",error=>errors.push(error.message));
      await page.route("**/api/index-status*", route=>route.fulfill({json:{sessions:[],operations:[],authoritative:true,generatedAt:new Date().toISOString()}}));
      await page.route("**/api/codex-providers*",route=>route.fulfill({json:{default:"openai",providers:[{id:"openai",label:"Codex fixture"}]}}));
      await page.route("**/api/models*",async route=>{
        await new Promise(resolve=>{releaseModels=resolve;});
        await route.fulfill({json:[{model:"late-codex",displayName:"Late Codex",isDefault:true,defaultReasoningEffort:"high",supportedReasoningEfforts:[{reasoningEffort:"high"}]}]});
      });
      await page.route("**/api/upload-drafts",route=>{uploadCalls++;return route.fulfill({status:503,json:{error:"Fixture has no files"}});});
      await page.route("**/api/session-creations/*",route=>route.fulfill({status:statusMode==="missing"?404:503,json:{error:"fixture retains original request"}}));
      await page.route("**/sessions",route=>{postBodies.push(route.request().postData());return route.abort("failed");});
      await page.goto(baseURL+"/fixture/pi-form",{waitUntil:"domcontentloaded"});
      const form=page.locator("#new-session-form"), backend=form.locator("[name=backend]");
      await expect.poll(()=>conversationHeld).toBe(true);
      await expect(backend.locator('option[value="pi"]')).toHaveCount(1);
      await expect(backend,"backend must stay disabled while the real conversation import is held").toBeDisabled();
      const daybreak = form.locator("[name=daybreak]");
      await daybreak.check();
      const selectPi=backend.selectOption("pi");
      releaseConversation();
      await selectPi;
      await expect(backend).toHaveValue("pi");
      await expect.poll(()=>page.evaluate(()=>Boolean(sessionStorage.getItem("workspace-portal.creation-draft")))).toBe(true);
      await expect.poll(()=>typeof releaseModels).toBe("function");
      await expect(form.locator("[data-pi-creation-help]")).toBeVisible();
      await expect(form.locator("[data-pi-provider]")).toBeVisible();
      await expect(form.locator("[name=daybreak]")).toBeHidden();
      await expect(form.locator("[name=daybreak]")).not.toBeChecked();
      await expect(form.locator("[data-creation-provider]")).toBeHidden();
      await expect(form.locator(".cli-preview")).toBeHidden();
      await expect(form.locator("[name=team]")).toHaveValue("lead_reviewed");
      await expect(form.locator("button[type=submit]")).toBeEnabled();
      await expect(form.locator("[name=model]")).toHaveValue("model-lead");
      await expect(form.locator("[name=effort]")).toHaveValue("xhigh");
      if(releaseModels)releaseModels();
      await page.evaluate(()=>document.dispatchEvent(new CustomEvent("workspace-provider-changed")));
      await form.evaluate(node=>node.reset());
      await expect(backend).toHaveValue("pi");
      await expect(form.locator("[name=model]")).toHaveValue("model-lead");
      await expect(form.locator(".cli-preview")).toBeHidden();
      const allocations=uploadCalls;
      await form.locator("[name=team]").selectOption("lead_reviewed");
      await form.locator("[name=goal]").fill("literal public Pi browser goal");
      await form.locator("summary").click();
      await form.locator("[name=name]").fill("pi-team");
      await form.locator("button[type=submit]").click();
      await expect.poll(()=>postBodies.length).toBe(1);
      await expect(backend).toBeDisabled();
      const saved=await page.evaluate(()=>JSON.parse(sessionStorage.getItem("workspace-portal.creation-draft")));
      assert.equal(saved.schema,5);assert.equal(saved.backend,"pi");assert.equal(saved.body,postBodies[0]);
      const sent=new URLSearchParams(saved.body);
      assert.deepEqual(sent.getAll("backend"),["pi"]);assert.equal(sent.get("team"),"lead_reviewed");assert.equal(sent.get("uploadScope"),"");assert.equal(sent.has("provider"),false);
      statusMode="unavailable";
      await page.goto(baseURL+"/fixture/pi-form?unavailable=1",{waitUntil:"domcontentloaded"});
      await expect(backend).toHaveValue("pi");await expect(backend).toBeDisabled();
      const retained=await page.evaluate(()=>JSON.parse(sessionStorage.getItem("workspace-portal.creation-draft")));
      assert.equal(retained.body,saved.body);assert.equal(retained.requestId,saved.requestId);assert.equal(retained.schema,5);
      assert.equal(uploadCalls,allocations);assert.equal(postBodies.length,1);
      assert.deepEqual(errors,[]);
      console.log("Pi browser backend, epoch, upload absence and original recovery passed");return;
      } finally {
        releaseConversation();
        if(releaseModels)releaseModels();
        await page.unrouteAll({behavior:"wait"});
      }
    }
    const errors = [];
    let releaseModels, failModels = false, holdModels = true, modelReads = 0;
    page.on("pageerror", error => errors.push(error.message));
    await page.route("**/api/codex-providers*", route => route.fulfill({json: {default:"openai",active:"openai",providers:[
      {id:"openai",label:"Subscription",kind:"subscription"},{id:"pool",label:"Pool",kind:"codex-lb"}]}}));
    await page.route("**/api/models*", async route => {
      modelReads++;
      if (holdModels) await new Promise(resolve => { releaseModels = resolve; });
      if (failModels) return route.fulfill({status: 503, json: {error: "Models unavailable"}});
      return route.fulfill({json: [
        {model: "model-lead", displayName: "Lead model", isDefault: false, defaultReasoningEffort: "high",
          supportedReasoningEfforts: [{reasoningEffort: "high"}, {reasoningEffort: "xhigh"}]},
        {model: "model-solo", displayName: "Solo model", isDefault: true, defaultReasoningEffort: "medium",
          supportedReasoningEfforts: [{reasoningEffort: "medium"}, {reasoningEffort: "high"}]},
        ...(new URL(route.request().url()).searchParams.get("provider")==="pool" ? [{model:"pool-marker",displayName:"Pool marker",defaultReasoningEffort:"high",supportedReasoningEfforts:[{reasoningEffort:"high"}]}] : []),
      ]});
    });
    await page.route("**/api/upload-drafts", route => route.fulfill({status: 503, json: {error: "Fixture has no files"}}));
    const sessions = [false, true].flatMap(archived => [false, true].map(sensitive => ({
      slug: `${archived ? "archived" : "active"}-${sensitive ? "sensitive" : "ordinary"}`,
      archived, sensitive, updatedAt: new Date().toISOString(), repositoryCount: 0, runningClusters: 0,
    })));
    await page.route("**/api/index-status*", route => route.fulfill({json: {
      sessions, operations: [], authoritative: true, generatedAt: new Date(Date.now() + 60000).toISOString(),
    }}));
    const form = page.locator("#new-session-form");
    const model = form.locator("[name=model]"), effort = form.locator("[name=effort]");
    const team = form.locator("[name=team]");
    const pair = async (m, e) => { await expect(model).toHaveValue(m); await expect(effort).toHaveValue(e); };
    const open = async () => {
      await page.goto(baseURL, {waitUntil: "domcontentloaded"});
      await form.locator("summary").click();
    };
    await open();
    await page.locator(".archive-list > summary").click();
    const daybreak = form.locator("[name=daybreak]");
    await expect(daybreak).not.toBeChecked();
    const sensitive = form.getByRole("checkbox", {name: "Sensitive session (records stay local)", exact: true});
    for (const width of [1280, 375]) {
      await page.setViewportSize({width, height: 900});
      const geometry = await sensitive.evaluate(input => {
        const label = input.closest("label"), range = document.createRange();
        range.selectNodeContents(label.lastChild);
        const box = input.getBoundingClientRect(), text = range.getBoundingClientRect();
        return {width: box.width, centerDelta: Math.abs(box.y + box.height / 2 - text.y - text.height / 2),
          afterTeam: Boolean(document.querySelector("[name=team]").compareDocumentPosition(input) & Node.DOCUMENT_POSITION_FOLLOWING),
          beforeOptions: Boolean(label.nextElementSibling?.querySelector("[name=daybreak]")) && Boolean(label.nextElementSibling?.nextElementSibling?.querySelector("[name=browserNotificationsEnabled]"))};
      });
      assert.ok(geometry.width < 24 && geometry.centerDelta < 2, JSON.stringify(geometry));
      assert.ok(geometry.afterTeam && geometry.beforeOptions, JSON.stringify(geometry));
      for (const item of sessions) {
        const card = page.locator(`[data-session-list='${item.archived ? "archived" : "active"}'] [data-session-slug='${item.slug}']`);
        const badge = card.locator("[data-session-sensitive]");
        if (item.sensitive) {
          await expect(badge).toBeVisible();
          const sizing = await badge.evaluate(element => {
            const style = getComputedStyle(element), range = document.createRange();
            range.selectNodeContents(element);
            const decoration = [style.paddingLeft, style.paddingRight, style.borderLeftWidth, style.borderRightWidth]
              .reduce((total, value) => total + parseFloat(value), 0);
            return {actual: element.getBoundingClientRect().width, intrinsic: range.getBoundingClientRect().width + decoration};
          });
          assert.ok(Math.abs(sizing.actual - sizing.intrinsic) < 2, JSON.stringify(sizing));
        } else await expect(badge).toBeHidden();
      }
    }
    await daybreak.check();
    await sensitive.locator("..").click();
    await expect(sensitive).toBeChecked();
    await sensitive.focus();
    await page.keyboard.press("Space");
    await expect(sensitive).not.toBeChecked();
    await page.keyboard.press("Space");
    await expect(sensitive).toBeChecked();
    await expect.poll(() => Boolean(releaseModels)).toBe(true);
    await expect(team).toHaveValue("lead_reviewed");
    await pair("model-lead", "xhigh");
    await team.selectOption("solo");
    await pair("model-solo", "high");
    holdModels = false; releaseModels();
    await expect(model.locator("option")).toHaveCount(2);
    await pair("model-solo", "high");
    // The actual provider store must retain edits when async model loading and
    // draft restoration run, including across reload and equal-default pins.
    const provider=form.locator("[name=provider]");
    await expect(provider.locator("option[value='']")).toHaveText("Workspace default (Subscription)");
    await provider.selectOption("pool");
    await expect(model.locator("option[value=pool-marker]")).toHaveCount(1);
    await expect(provider).toHaveValue("pool");
    await expect(daybreak).not.toBeChecked();
    await daybreak.check();
    await expect.poll(()=>page.evaluate(key=>JSON.parse(sessionStorage.getItem(key)).provider,draftKey)).toBe("pool");
    await page.evaluate(()=>document.dispatchEvent(new CustomEvent("workspace-provider-changed")));
    await expect(model.locator("option[value=pool-marker]")).toHaveCount(1);
    await expect(provider).toHaveValue("pool");
    await page.reload({waitUntil:"domcontentloaded"});
    await form.locator("summary").click();
    await expect(daybreak).toBeChecked();
    await expect(provider).toHaveValue("pool");
    await expect(model.locator("option[value=pool-marker]")).toHaveCount(1);
    await provider.selectOption("openai");
    await expect.poll(()=>page.evaluate(key=>JSON.parse(sessionStorage.getItem(key)).provider,draftKey)).toBe("openai");
    await expect(model.locator("option[value=pool-marker]")).toHaveCount(0);
    await expect(provider).toHaveValue("openai");
    await expect(daybreak).not.toBeChecked();
    await provider.selectOption("");
    await expect.poll(()=>page.evaluate(key=>JSON.parse(sessionStorage.getItem(key)).provider,draftKey)).toBe("");
    await expect(daybreak).toBeChecked();
    await model.selectOption("model-lead");
    await pair("model-lead", "high");
    await effort.selectOption("xhigh");
    await pair("model-lead", "xhigh");
    await page.reload({waitUntil: "domcontentloaded"});
    await form.locator("summary").click();
    await expect(sensitive).toBeChecked();
    await pair("model-lead", "xhigh");
    await expect(team).toHaveValue("solo");
    await team.selectOption("lead_reviewed");
    await pair("model-lead", "xhigh");
    await team.selectOption("solo");
    await pair("model-solo", "high");
    assert.equal(await model.locator("option[value='']").count(), 0);
    assert.equal(await effort.locator("option[value='']").count(), 0);

    // An unsent predecessor draft used an empty pair to mean the team's defaults.
    await page.evaluate(key => {
      const draft = JSON.parse(sessionStorage.getItem(key));
      draft.model = ""; draft.effort = ""; draft.daybreak = "true"; draft.schema = 6; delete draft.automaticGoals;
      sessionStorage.setItem(key, JSON.stringify(draft));
    }, draftKey);
    failModels = true;
    const readsBefore = modelReads;
    await page.reload({waitUntil: "domcontentloaded"});
    await form.locator("summary").click();
    await expect.poll(() => modelReads).toBeGreaterThan(readsBefore);
    await pair("model-solo", "high");
    await team.selectOption("lead_reviewed");
    await pair("model-lead", "xhigh");

    // A catalog change still needs acknowledgement before an unsent request.
    await page.evaluate(key => {
      const draft = JSON.parse(sessionStorage.getItem(key));
      draft.catalogDigest = "b".repeat(64);
      sessionStorage.setItem(key, JSON.stringify(draft));
    }, draftKey);
    await page.reload({waitUntil: "domcontentloaded"});
    await expect(form.locator("[data-team-catalog-changed]")).toBeVisible();
    await pair("model-lead", "xhigh");
    await expect(form.locator("[type=submit]")).toBeDisabled();
    await form.locator("[data-team-catalog-acknowledge]").check();

    // Submitted requests retain their exact body, even with empty legacy settings.
    let retryBody;
    await page.route("**/api/session-creations/*", route => route.fulfill({status: 404, json: {error: "Not found"}}));
    await page.route("**/sessions", route => {
      retryBody = route.request().postData();
      return route.fulfill({status: 503, json: {error: "Fixture retry remains pending"}});
    });
    const frozenBody = await page.evaluate(key => {
      const draft = JSON.parse(sessionStorage.getItem(key));
      draft.model = ""; draft.effort = ""; draft.daybreak = "true"; draft.schema = 6; delete draft.automaticGoals;
      draft.body = new URLSearchParams({clientRequestId: draft.requestId, name: draft.name,
        goal: draft.goal, creation_date: draft.date, team: draft.team, catalogDigest: draft.catalogDigest,
        model: "", effort: "", daybreak: "true", uploadScope: draft.scope?.id || "",
        ...(draft.sensitive === "true" ? {sensitive: "true"} : {})}).toString();
      sessionStorage.setItem(key, JSON.stringify(draft));
      return draft.body;
    }, draftKey);
    await page.reload({waitUntil: "domcontentloaded"});
    await expect.poll(() => retryBody).toBe(frozenBody);
    await expect(team).toBeDisabled();
    await expect(daybreak).toBeChecked();
    await expect(daybreak).toBeDisabled();
    assert.equal(await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)).body, draftKey), frozenBody);
    // A retained, rejected stale-catalog attempt becomes editable only after
    // the exact POST rejection, then preserves choices for explicit review.
    const catalogBodies = [];
    await page.route("**/sessions", route => {
      const body = route.request().postData(); catalogBodies.push(body);
      const fields = new URLSearchParams(body);
      if (catalogBodies.length === 1) return route.fulfill({status:409,json:{code:"preparation_catalog_stale",
        requestId:fields.get("clientRequestId"),catalogDigest:fields.get("catalogDigest"),error:"Catalog changed"}});
      return route.fulfill({status:503,json:{error:"Fixture keeps fresh request recoverable"}});
    });
    await page.evaluate(key => {
      const draft=JSON.parse(sessionStorage.getItem(key));
      Object.assign(draft,{name:"retained-choice",goal:" literal saved request ",team:"solo",model:"model-lead",effort:"xhigh",
        catalogDigest:"b".repeat(64),sensitive:"true",browserNotificationsEnabled:false,provider:"pool"});
      draft.body=new URLSearchParams({clientRequestId:draft.requestId,name:draft.name,goal:draft.goal,creation_date:draft.date,
        team:draft.team,catalogDigest:draft.catalogDigest,model:draft.model,effort:draft.effort,sensitive:"true",daybreak:"true",
        browserNotificationsEnabled:"false",provider:draft.provider,uploadScope:draft.scope?.id || ""}).toString();
      sessionStorage.setItem(key,JSON.stringify(draft));
    },draftKey);
    await page.reload({waitUntil:"domcontentloaded"});
    await expect.poll(()=>catalogBodies.length).toBe(1);
    await expect(form.locator("[data-team-catalog-changed]")).toBeVisible();
    await expect(team).toBeEnabled();await expect(team).toHaveValue("solo");
    await pair("model-lead","xhigh");await expect(sensitive).toBeChecked();
    await expect(form.locator("[name=browserNotificationsEnabled]")).not.toBeChecked();
    await expect(form.locator("[name=goal]")).toHaveValue(" literal saved request ");
    await expect(form.locator("[name=name]")).toHaveValue("retained-choice");
    const rejected=await page.evaluate(key=>JSON.parse(sessionStorage.getItem(key)),draftKey);
    assert.equal(rejected.body,null);assert.equal(rejected.catalogDigest,"b".repeat(64));
    await expect(form.locator("[type=submit]")).toBeDisabled();
    await form.locator("[data-team-catalog-acknowledge]").check();
    await form.locator("[type=submit]").click();
    await expect.poll(()=>catalogBodies.length).toBe(2);
    const retried=new URLSearchParams(catalogBodies[1]);
    assert.notEqual(retried.get("catalogDigest"),"b".repeat(64));
    assert.equal(retried.get("clientRequestId"),rejected.requestId);
    assert.equal(retried.get("provider"),"pool");
    await expect(provider).toHaveValue("pool");
    assert.equal(retried.get("team"),"solo");assert.equal(retried.get("model"),"model-lead");
    assert.equal(retried.get("effort"),"xhigh");assert.equal(retried.get("goal"),rejected.goal);
    // A removed saved team/model stays visible, but confirming new policy
    // cannot freeze invalid choices. The user must choose a supported team.
    catalogBodies.length=0;
    await page.evaluate(key=>{
      const draft=JSON.parse(sessionStorage.getItem(key));
      const fields=new URLSearchParams(draft.body);
      draft.catalogDigest="b".repeat(64);draft.team="removed-team";draft.model="removed-model";
      fields.set("catalogDigest",draft.catalogDigest);fields.set("team",draft.team);fields.set("model",draft.model);
      draft.body=fields.toString();sessionStorage.setItem(key,JSON.stringify(draft));
    },draftKey);
    await page.reload({waitUntil:"domcontentloaded"});
    await expect.poll(()=>catalogBodies.length).toBe(1);
    await expect(form.locator("[data-team-catalog-changed]")).toBeVisible();
    await expect(team).toHaveValue("removed-team");await expect(model).toHaveValue("removed-model");
    await form.locator("[data-team-catalog-acknowledge]").check();
    await expect(form.locator("[type=submit]")).toBeDisabled();
    assert.equal(catalogBodies.length,1);
    assert.equal(await page.evaluate(key=>JSON.parse(sessionStorage.getItem(key)).body,draftKey),null);
    await team.selectOption("solo");await pair("model-solo","high");
    await expect(form.locator("[type=submit]")).toBeEnabled();
    await form.locator("[type=submit]").click();
    await expect.poll(()=>catalogBodies.length).toBe(2);
    assert.equal(new URLSearchParams(catalogBodies[1]).get("team"),"solo");
    // Missing live discovery does not invalidate an exact saved override.
    catalogBodies.length=0;failModels=true;
    await page.evaluate(key=>{
      const draft=JSON.parse(sessionStorage.getItem(key));const fields=new URLSearchParams(draft.body);
      draft.catalogDigest="b".repeat(64);draft.team="solo";draft.model="exact-custom-model";draft.effort="xhigh";
      fields.set("catalogDigest",draft.catalogDigest);fields.set("team",draft.team);fields.set("model",draft.model);fields.set("effort",draft.effort);
      draft.body=fields.toString();sessionStorage.setItem(key,JSON.stringify(draft));
    },draftKey);
    await page.reload({waitUntil:"domcontentloaded"});
    await expect.poll(()=>catalogBodies.length).toBe(1);
    await expect(form.locator("[data-team-catalog-changed]")).toBeVisible();
    await pair("exact-custom-model","xhigh");await expect(team).toHaveValue("solo");
    await form.locator("[data-team-catalog-acknowledge]").check();
    await expect(form.locator("[type=submit]")).toBeEnabled();await form.locator("[type=submit]").click();
    await expect.poll(()=>catalogBodies.length).toBe(2);
    assert.equal(new URLSearchParams(catalogBodies[1]).get("model"),"exact-custom-model");
    assert.equal(new URLSearchParams(catalogBodies[1]).get("effort"),"xhigh");
    for (const width of [1280, 375]) {
      await page.setViewportSize({width, height: 900});
      for (const item of sessions) {
        await page.goto(`${baseURL}/fixture/session?sensitive=${item.sensitive}&archived=${item.archived}#settings`);
        await expect(page.locator("[data-session-sensitivity]")).toBeVisible();
        await expect(page.locator("[data-session-sensitivity]")).toHaveText(item.sensitive ? "Yes" : "No");
        assert.equal(await page.locator("#settings [name=sensitive]").count(), 0);
      }
    }
    // These pages have no /sessions route interception: submit the real form
    // through the production parser, validation and durable admission handler.
    for (const value of ["", "pool", "openai"]) {
      const actual=await browser.newPage({ignoreHTTPSErrors:true});
      actual.on("pageerror",error=>errors.push(error.message));
      await actual.route("**/api/models*",route=>route.fulfill({json:[{model:"model-solo",displayName:"Solo model",
        defaultReasoningEffort:"high",supportedReasoningEfforts:[{reasoningEffort:"high"}]}]}));
      await actual.goto(baseURL,{waitUntil:"domcontentloaded"});
      const realForm=actual.locator("#new-session-form");
      await expect(realForm.locator("[name=backend]")).toBeEnabled();
      await realForm.locator("[name=team]").selectOption("solo");
      const realProvider=realForm.locator("[name=provider]");
      await expect(realProvider.locator("option[value=pool]")).toHaveCount(1);
      await realProvider.selectOption(value);
      await realForm.locator("summary").click();
      await realForm.locator("[name=model]").selectOption("model-solo");
      await expect(realForm.locator("[name=effort]")).toHaveValue("high");
      if (value === "pool") await realForm.locator("[name=daybreak]").check();
      await realForm.locator("[name=goal]").fill(`Unmocked provider admission: ${value || "inherited"}`);
      await expect(realForm.locator("[type=submit]")).toBeEnabled();
      if (value === "openai") {
        const originalID = await actual.evaluate(key => JSON.parse(sessionStorage.getItem(key)).requestId, draftKey);
        await realForm.locator("[name=daybreak]").check();
        const reopened = actual.waitForEvent("load");
        await realForm.locator("[type=submit]").click();
        await reopened;
        await expect(actual.locator("#new-session-progress")).toContainText("lead");
        await expect(realForm.locator("[name=daybreak]")).toBeEnabled();
        await expect(realForm.locator("[name=provider]")).toHaveValue(value);
        await expect(realForm.locator("[name=goal]")).toHaveValue("Unmocked provider admission: openai");
        assert.equal((await actual.request.get(baseURL + "/api/session-creations/" + originalID)).status(), 404);
        await realForm.locator("[name=daybreak]").uncheck();
      }
      const submitted=actual.waitForResponse(response=>new URL(response.url()).pathname==="/sessions" && response.request().method()==="POST");
      await realForm.locator("[type=submit]").click();
      const response=await submitted;
      if (response.status() !== 202) throw new Error("creation " + value + " failed: " + await response.text());
      // Navigation can retire Chromium's POST response body before CDP reads
      // it. Recover the authoritative receipt using the actual submitted ID.
      const requestID=new URLSearchParams(response.request().postData()).get("clientRequestId");
      const persisted=await actual.request.get(`${baseURL}/api/session-creations/${requestID}`);
      assert.equal(persisted.status(),200);
      const status=await persisted.json();
      assert.equal(status.requestId,requestID);
      assert.equal(new URLSearchParams(response.request().postData()).get("provider"),value || null);
      await expect(actual).toHaveURL(`${baseURL}/creations/${status.requestId}/`);
      await actual.reload({waitUntil:"domcontentloaded"});
      await expect(actual.locator("body")).not.toContainText("unknown session request field");
      // Exercise the shipped renderer while real browser text is selected.
      // Identical status polls must preserve the selected text node.
      const failure="initialize session: error: direct team creation request is no longer current; start a new request";
      let polls=0;
      await actual.route(`**/api/session-creations/${status.requestId}`,route=>{
        polls++;
        return route.fulfill({json:{...status,state:"failed",phase:"initializing",error:failure}});
      });
      await actual.reload({waitUntil:"domcontentloaded"});
      await expect(actual.locator("#creation-error")).toHaveText(failure);
      await actual.evaluate(()=>{
        const node=document.getElementById("creation-error").firstChild;
        window.selectedErrorNode=node;
        const range=document.createRange();range.selectNodeContents(node);
        const selection=window.getSelection();selection.removeAllRanges();selection.addRange(range);
      });
      const initialPolls=polls;
      await expect.poll(()=>polls).toBeGreaterThanOrEqual(initialPolls+2);
      assert.equal(await actual.evaluate(()=>window.getSelection().toString()),failure);
      assert.equal(await actual.evaluate(()=>window.selectedErrorNode===document.getElementById("creation-error").firstChild),true);
      await actual.context().grantPermissions(["clipboard-read","clipboard-write"]);
      await actual.getByRole("button",{name:"Copy error",exact:true}).click();
      assert.equal(await actual.evaluate(()=>navigator.clipboard.readText()),failure);
      await actual.close();
    }
    assert.deepEqual(errors, []);
    console.log("Concrete creation settings, drafts and recovery passed");
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
