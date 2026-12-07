// Real packaged browser/native acceptance. Only the external model is synthetic.
"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const {randomUUID} = require("node:crypto");
const [action, name, optionsJSON = "{}"] = process.argv.slice(2);
const options = JSON.parse(optionsJSON);
const origin = "https://fixture.workspace.example.test";
const filename = `/tmp/creation-${name}.json`;
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
const settingsProjection = (stage, values) => {
  const known = (value, allowed) => value == null ? null : allowed.includes(value) ? value : "other";
  return {stage, provider: known(values.provider, ["", "primary", "alternate"]),
    model: known(values.model, ["", "gpt-5.5", "gpt-6-luna"]),
    reasoningEffort: known(values.reasoningEffort, ["", "none", "minimal", "low", "medium", "high", "xhigh"])};
};

// The ready receipt and document identity precede browser transcript hydration.
function creationRemaining(deadline) {
  const remaining = deadline - Date.now();
  assert(remaining > 0, "creation ready/hydration deadline expired");
  return remaining;
}

function creationTarget(slug, currentTarget) {
  assert(currentTarget, "ready target missing");
  assert.equal(currentTarget.slug, slug);
  assert.equal(currentTarget.location, "work");
  assert.equal(currentTarget.archived, false);
  assert(typeof currentTarget.threadId === "string" && currentTarget.threadId &&
    typeof currentTarget.targetId === "string" && currentTarget.targetId, "ready target identity missing");
  return currentTarget;
}

function creationHydration(origin) {
  const reads = [];
  let closed = false;
  return {
    observe(request, failure) {
      if (closed || failure || request.method() !== "GET") return;
      const url = new URL(request.url());
      const match = /^\/api\/sessions\/([^/]+)\/thread(?:\/page)?$/.exec(url.pathname);
      if (url.origin !== origin || !match || url.search) return;
      const read = {slug: match[1]};
      reads.push(read);
      void (async () => {
        try {
          const response = await request.response();
          assert.equal(response.status(), 200, "hydration snapshot HTTP status");
          const payload = await response.json();
          if (!closed) { read.payload = payload; read.done = true; }
        } catch (error) { if (!closed) read.error = error; }
      })();
    },
    async wait(page, record, deadline) {
      try {
        for (;;) {
          creationRemaining(deadline);
          const candidates = reads.filter(read => read.slug === record.slug);
          for (const read of candidates) {
            if (read.error) throw read.error;
            if (!read.done) continue;
            assert(read.payload && typeof read.payload === "object", "hydration snapshot body");
            assert.equal(read.payload.threadId, record.threadId, "hydration snapshot root");
            assert(Array.isArray(read.payload.entries), "hydration snapshot entries");
            const marker = [record.marker, "CREATION_REPLY_" + (record.options.provider || "primary")]
              .find(value => value && read.payload.entries.some(entry => entry.text?.includes(value)));
            if (!marker) continue;
            await page.waitForFunction(({destination, threadId, marker}) =>
              location.href === destination && document.body?.dataset.threadId === threadId &&
              [...document.querySelectorAll("#transcript-entries [data-transcript-entry-key]")].some(row => {
                const box = row.getBoundingClientRect();
                return row.textContent.includes(marker) && box.width > 0 && box.height > 0 &&
                  getComputedStyle(row).visibility === "visible";
              }), {destination: origin + `/${record.slug}/`, threadId: record.threadId, marker},
            {timeout: creationRemaining(deadline)});
            creationRemaining(deadline);
            return;
          }
          await pause(Math.min(50, creationRemaining(deadline)));
        }
      } finally { this.close(); }
    },
    close() { closed = true; reads.length = 0; },
  };
}
async function creationGet(request, path, {headers = {}, timeout = 30000} = {}) {
  const response = await request.get(origin + path, {headers, timeout});
  assert(response.ok(), `${path}: ${response.status()} ${await response.text()}`);
  return response.json();
}

module.exports = {creationGet, creationHydration, creationRemaining, creationTarget};

if (require.main === module) (async () => {
  const {chromium} = require(process.env.PLAYWRIGHT_MODULE);
  const browser = await chromium.launch({executablePath: process.env.CHROMIUM_EXECUTABLE,
    headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"]});
  const context = await browser.newContext({ignoreHTTPSErrors: true,
    permissions: ["clipboard-read", "clipboard-write"],
    httpCredentials: {username: "developer", password: fs.readFileSync(
      "/var/lib/dev-workspaces/password/password", "utf8").trim()}});
  const page = await context.newPage(), errors = [], consoleErrors = [], requests = [];
  const pending = new Map(), snapshots = new Set();
  const hydration = creationHydration(origin);
  let record, phase = action, failed = false, omittedRequests = 0;
  const stamp = () => new Date().toISOString();
  const bounded = async (promise, milliseconds) => {
    let timer;
    try {
      return await Promise.race([promise, new Promise((_, reject) => {
        timer = setTimeout(() => reject(Error("diagnostic deadline")), milliseconds);
      })]);
    } finally { clearTimeout(timer); }
  };
  page.on("pageerror", error => { if (errors.length < 20) errors.push(error.message.slice(0, 500)); });
  page.on("console", message => {
    if (["error", "warning"].includes(message.type()) && consoleErrors.length < 20) {
      consoleErrors.push({at: stamp(), type: message.type(), text: message.text().slice(0, 500)});
    }
  });
  page.on("request", request => {
    const url = new URL(request.url());
    if (url.origin !== origin) return;
    if (pending.size >= 64) { omittedRequests++; return; }
    pending.set(request, {path: url.pathname, method: request.method(),
      resourceType: request.resourceType(), startedAt: stamp()});
  });
  page.on("response", response => {
    const entry = pending.get(response.request());
    if (!entry) return;
    const headers = response.headers();
    Object.assign(entry, {responseAt: stamp(), status: response.status(), headers: {
      "Server-Timing": headers["server-timing"]?.slice(0, 2000),
      "X-Portal-Read": headers["x-portal-read"]?.slice(0, 200),
    }});
  });
  async function finishRequest(request, failure) {
    hydration.observe(request, failure);
    const entry = pending.get(request);
    if (!entry) return;
    pending.delete(request);
    Object.assign(entry, {[failure ? "failedAt" : "finishedAt"]: stamp(), timing: request.timing(),
      outcome: failure ? "failed" : "finished", failure: failure?.slice(0, 500)});
    requests.push(entry);
    if (requests.length > 80) requests.shift();
    // The page can hydrate before the receipt poll learns its final slug.
    const conversation = /^\/api\/sessions\/([^/]+)\/thread(?:\/page)?$/.exec(entry.path);
    if (!failure && conversation) {
      try {
        const payload = await bounded(request.response().then(response => response.json()), 500);
        const entries = Array.isArray(payload.entries) ? payload.entries : [];
        entry.snapshot = {parsed: true, observedSlug: conversation[1], threadId: payload.threadId, status: payload.status,
          latestTurnId: payload.latestTurnId, entryCount: entries.length,
          initialCount: entries.filter(item => item.kind === "userMessage" && record?.marker &&
            item.text?.includes(record.marker)).length,
          replyCount: entries.filter(item => item.kind === "agentMessage" &&
            item.text === "CREATION_REPLY_" + (record?.options?.provider || "primary")).length,
          entries: entries.slice(-24).map(item => ({kind: item.kind, itemId: item.itemId,
            turnId: item.turnId, turnStatus: item.turnStatus}))};
      } catch (error) { entry.snapshot = {parsed: false, error: error.message.slice(0, 500)}; }
    }
  }
  for (const event of ["requestfinished", "requestfailed"]) page.on(event, request => {
    const work = finishRequest(request, event === "requestfailed" ?
      request.failure()?.errorText || "request failed" : null);
    snapshots.add(work);
    work.catch(() => {}).finally(() => snapshots.delete(work));
  });
  const get = (path, options) => creationGet(context.request, path, options);
  const statusPath = () => record.requestId ? `/api/session-creations/${record.requestId}` :
    `/api/sessions/${record.slug}/creation`;
  const save = () => fs.writeFileSync(filename, JSON.stringify(record, null, 2));
  const settingsEvidence = [];
  const retainSettings = (stage, values) => {
    const projection = settingsProjection(stage, values);
    settingsEvidence.push(projection);
    fs.writeFileSync(`/tmp/creation-evidence/settings-${name}-${action}.json`,
      JSON.stringify(settingsEvidence, null, 2));
    return projection;
  };
  async function openConversation(destination, slug) {
    // Include cold document/module loading and the browser's bounded read retry
    // in the VM allowance; neither phase establishes a fork or plan result.
    const [hydrated] = await Promise.all([
      page.waitForResponse(response => response.request().method() === "GET" &&
        [`/api/sessions/${slug}/thread`, `/api/sessions/${slug}/thread/page`]
          .includes(new URL(response.url()).pathname), {timeout: 90000}),
      page.goto(origin + destination, {timeout: 90000}),
    ]);
    assert(hydrated.ok());
  }
  async function terminal(wanted = "ready", deadline = Date.now() + 180000) {
    phase = "wait for " + wanted;
    while (Date.now() < deadline) {
      const status = await get(statusPath(), {timeout: creationRemaining(deadline)});
      creationRemaining(deadline);
      assert.equal(status.receiptId, record.receiptId);
      if (["ready", "failed", "paused", "conflict", "gone", "cancelled"].includes(status.state)) {
        assert([wanted].flat().includes(status.state), JSON.stringify(status));
        Object.assign(record, status); save(); return status;
      }
      await pause(Math.min(250, creationRemaining(deadline)));
    }
    throw Error("creation did not reach a terminal result: " + JSON.stringify(record));
  }
  async function settings(form) {
    await form.locator("[name=provider]:not([disabled])").waitFor();
    await form.locator("[name=provider]").selectOption(options.provider || "");
    if (await form.locator("[name=team]").count()) {
      await form.locator("[name=team]").selectOption(options.team || "solo");
    }
    await form.locator("[name=model]:not([disabled])").waitFor();
    await form.locator("[name=model]").selectOption("gpt-5.5");
    await form.locator("[name=effort]").selectOption("high");
    if (options.sensitive) await form.locator("[name=sensitive]").check();
    await form.locator("[name=browserNotificationsEnabled]").setChecked(options.notifications !== false);
    retainSettings("selected-form", await form.evaluate(element => ({
      provider: element.elements.provider?.value, model: element.elements.model?.value,
      reasoningEffort: element.elements.effort?.value,
    })));
  }
  async function followup(marker) {
    phase = "follow-up exchange";
    const before = await get(`/api/sessions/${record.slug}/thread`);
    retainSettings("before-followup", before);
    assert(!before.entries.some(entry => entry.kind === "userMessage" && entry.text === marker),
      "follow-up marker already exists before send");
    await page.locator("#message-form textarea[name=message]").fill(marker);
    await page.locator("#message-send:not([disabled])").waitFor();
    await page.locator("#message-send").click();
    const deadline = Date.now() + 45000;
    while (Date.now() < deadline) {
      const thread = await get(`/api/sessions/${record.slug}/thread`);
      const entries = thread.entries || [];
      const users = entries.filter(entry => entry.kind === "userMessage" && entry.text === marker);
      assert(users.length <= 1, "follow-up user turn was duplicated");
      if (users.length === 1 && entries.some(entry => entry.kind === "agentMessage" &&
          entry.turnId === users[0].turnId && entry.turnStatus === "completed" &&
          entry.text === "CREATION_REPLY_" + (record.options.provider || "primary"))) return thread;
      await pause(200);
    }
    throw Error("follow-up exchange did not finish");
  }
  async function usable() {
    const deadline = Date.now() + 180000;
    const retainedThreadId = record.threadId;
    await terminal("ready", deadline);
    phase = "ready target identity";
    const {currentTarget} = await get(`/api/sessions/${record.slug}/details`, {timeout: creationRemaining(deadline)});
    creationRemaining(deadline);
    creationTarget(record.slug, currentTarget);
    record.threadId = currentTarget.threadId;
    record.targetId = currentTarget.targetId;
    phase = "canonical redirect and transcript";
    const destination = record.requestId ? record.canonicalUrl : record.url;
    assert.equal(destination, `/${record.slug}/`);
    record.destination = destination;
    // The shipped status page may already be redirecting after ready. Do not
    // race that navigation by opening the status page again.
    if (![origin + record.url, origin + destination].includes(page.url())) {
      await page.goto(origin + record.url, {waitUntil: "commit", timeout: creationRemaining(deadline)});
    }
    await page.waitForURL(origin + destination, {timeout: creationRemaining(deadline)});
    // Slug-based fork/plan status pages already have the final URL. Wait for
    // their shipped ready replacement to render the conversation document.
    await page.locator("body[data-thread-id]:not([data-thread-id=''])").waitFor({timeout: creationRemaining(deadline)});
    assert.equal(await page.locator("body").getAttribute("data-thread-id"), record.threadId);
    phase = "browser transcript hydration";
    await hydration.wait(page, record, deadline);
    await page.locator("#transcript").getByText("CREATION_REPLY_", {exact: false}).first().waitFor();
    if (options.keepPlanning) {
      assert.equal(action, "finish");
      assert.equal(record.threadId, retainedThreadId);
      const savedOptions = JSON.stringify(record.options);
      assert.equal(record.options.provider, "primary");
      const before = await get(`/api/sessions/${record.slug}/thread`);
      assert.equal(before.threadId, retainedThreadId);
      assert.equal(before.collaborationMode, "plan");
      assert.equal(before.model, "gpt-5.5");
      assert.equal(before.reasoningEffort, "high");
      const provider = await get(`/api/codex-providers?session=${encodeURIComponent(record.slug)}`);
      assert.equal(provider.session, record.slug);
      assert.equal(provider.active, "primary");
      const plans = before.entries.filter(entry => entry.kind === "plan");
      assert(plans.some(entry => entry.turnId === before.latestTurnId && entry.turnStatus === "completed"));
      await page.locator("#plan-actions").waitFor({state: "visible"});
      await page.locator("#plan-keep-planning").waitFor({state: "visible"});
      await page.locator("#plan-keep-planning").click();
      await page.locator("#plan-actions").waitFor({state: "hidden"});
      await page.locator("#message-form textarea[name=message]").waitFor({state: "visible"});
      const after = await get(`/api/sessions/${record.slug}/thread`);
      assert.equal(after.threadId, retainedThreadId);
      assert.equal(after.collaborationMode, "plan");
      assert.equal(after.model, before.model);
      assert.equal(after.reasoningEffort, before.reasoningEffort);
      assert.equal(after.latestTurnId, before.latestTurnId);
      assert.deepEqual(after.entries.filter(entry => entry.kind === "plan"), plans);
      const afterProvider = await get(`/api/codex-providers?session=${encodeURIComponent(record.slug)}`);
      assert.equal(afterProvider.session, record.slug);
      assert.equal(afterProvider.active, provider.active);
      assert.equal(JSON.stringify(record.options), savedOptions);
      retainSettings("kept-source-plan", {...after, provider: afterProvider.active});
    }
    record.followupMarker = `CREATION_FOLLOWUP_${record.slug}_${randomUUID()}`;
    save();
    const thread = await followup(record.followupMarker);
    retainSettings("completed-thread", thread);
    const initial = thread.entries.filter(entry => entry.kind === "userMessage" &&
      entry.text?.includes(record.marker));
    if (record.kind !== "fork") assert.equal(initial.length, 1, JSON.stringify(thread));
    assert.equal(thread.model, "gpt-5.5");
    assert.equal(thread.reasoningEffort, "high");
    const attention = await get(`/api/sessions/${record.slug}/attention`);
    assert.equal(attention.enabled, record.options.notifications !== false);
    record.transcript = thread; save();
    // Ready proof survives a full portal read and browser reload.
    await page.reload();
    assert.equal(await page.locator("body").getAttribute("data-thread-id"), record.threadId);
    await terminal();
  }
  async function piExchange(marker) {
    phase = "Pi visible conversation and follow-up";
    await page.locator('body[data-session-backend="pi"][data-interactive="true"]').waitFor();
    const nativeId = await page.locator("body").getAttribute("data-thread-id");
    assert.match(nativeId, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
    assert.equal(await page.locator("body").getAttribute("data-root-thread-id"), "");
    const scope = await page.locator("body").getAttribute("data-conversation-scope");
    assert(scope); if (record.conversationScope) assert.equal(scope, record.conversationScope);
    record.conversationScope = scope;
    await page.locator("#transcript").getByText(record.marker, {exact:true}).first().waitFor();
    await page.locator("#transcript").getByText("CREATION_REPLY_pi", {exact:true}).first().waitFor();
    await page.locator("#message-form textarea[name=message]").fill(marker);
    await page.locator("#message-send:not([disabled])").waitFor();
    await page.locator("#message-send").click();
    const deadline=Date.now()+45000;
    while(Date.now()<deadline) {
      // The alias keeps the original page scope; never adopt a replacement.
      const thread=await get(`/api/sessions/${record.slug}/thread`, {headers: {"X-Workspace-Conversation-Scope": scope}});
      assert.equal(thread.threadId, nativeId, "Pi page identity differs from its admitted scoped snapshot");
      const original=thread.entries.filter(entry=>entry.kind==="userMessage"&&entry.text===record.marker);
      const sent=thread.entries.filter(entry=>entry.kind==="userMessage"&&entry.text===marker);
      assert.equal(original.length,1);assert(sent.length<=1);
      if(sent.length===1&&thread.status==="idle"&&thread.entries.some(entry=>entry.kind==="agentMessage"&&entry.turnId===sent[0].turnId&&entry.text==="CREATION_REPLY_pi")) {
        assert.equal(thread.model,"gpt-4o-mini");assert.equal(thread.reasoningEffort,"off");
        record.piTranscript=thread;save();return;
      }
      await pause(200);
    }
    throw Error("Pi follow-up exchange did not finish");
  }
  try {
    if (["pi-create", "pi-reconnect"].includes(action)) {
      if(action==="pi-create") {
        await page.goto(origin);
        const form=page.locator("#new-session-form");
        await form.locator('[name=backend] option[value=pi]').waitFor({state:"attached"});
        await form.locator("[name=backend]").selectOption("pi");
        await form.locator("[name=team]").selectOption("solo");
        await form.locator("details summary").click();
        await form.locator("[name=model]").selectOption("gpt-4o-mini");
        await form.locator("[name=effort]").selectOption("off");
        const marker="CREATION_PI_ORIGINAL_"+name;
        await form.locator("[name=goal]").fill(marker);await form.locator("[name=name]").fill(name);
        await form.locator("button[type=submit]:not([disabled])").waitFor();
        const uploadScope=await form.locator("[name=uploadScope]").inputValue();
        assert.match(uploadScope,/^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})?$/);
        const [accepted]=await Promise.all([page.waitForResponse(r=>new URL(r.url()).pathname==="/sessions"&&r.request().method()==="POST"),form.locator("button[type=submit]:not([disabled])").click()]);
        assert.equal(accepted.status(),202);
        const sent=new URLSearchParams(accepted.request().postData());
        // Current Pi drafts retain the shared upload scope even without files.
        assert.deepEqual(sent.getAll("backend"),["pi"]);assert.equal(sent.get("uploadScope"),uploadScope);
        assert.deepEqual(sent.getAll("attachmentIds"),[]);assert.equal(sent.has("provider"),false);
        const requestId=sent.get("clientRequestId");
        record={...await get(`/api/session-creations/${requestId}`),marker,options,kind:"pi",requestBody:sent.toString()};
        assert.equal(record.backend,"pi");assert.equal(record.requestId,requestId);save();
        await terminal();assert.equal(record.backend,"pi");
        await page.waitForURL(origin+record.canonicalUrl,{timeout:30000});
      } else {
        record=JSON.parse(fs.readFileSync(filename));
        const originalReceipt=record.receiptId;await terminal();assert.equal(record.receiptId,originalReceipt);assert.equal(record.backend,"pi");
        await page.goto(origin+record.canonicalUrl);
      }
      await piExchange("CREATION_PI_FOLLOWUP_"+action+"_"+randomUUID());
      await page.reload();
      await page.locator('body[data-session-backend="pi"]').waitFor();
      assert.equal(await page.locator("body").getAttribute("data-conversation-scope"),record.conversationScope);
      await terminal();assert.equal(record.backend,"pi");save();
    } else if (["create", "admit"].includes(action)) {
      await page.goto(origin);
      const form = page.locator("#new-session-form");
      await form.locator("details summary").click();
      await settings(form);
      const marker = "CREATION_INITIAL_" + name;
      await form.locator("[name=goal]").fill(marker);
      if (!options.auto) await form.locator("[name=name]").fill(name);
      if (options.attachment) {
        await form.locator("#creation-upload-controls button[aria-label='Add attachments']:not([disabled])").waitFor();
        const rejectedUpload = page.waitForResponse(r => r.status() >= 400 &&
          new URL(r.url()).pathname.startsWith("/uploads/")).then(async response => {
          throw Error(`upload rejected (${response.status()}): ${await response.text()}`);
        });
        await form.locator("input[type=file]").setInputFiles({name: "creation-evidence.txt",
          mimeType: "text/plain", buffer: Buffer.from("CREATION_ATTACHMENT_CONTENT")});
        await Promise.race([rejectedUpload,
          form.locator("#creation-uploads").getByText("Ready", {exact: false}).first().waitFor()]);
      }
      // Exercise the shipped draft serializer before actual admission.
      phase = "draft restoration after reload";
      await page.reload();
      await form.locator("[name=provider]:not([disabled])").waitFor();
      assert.equal(await form.locator("[name=goal]").inputValue(), marker);
      assert.equal(await form.locator("[name=provider]").inputValue(), options.provider || "");
      assert.equal(await form.locator("[name=sensitive]").isChecked(), Boolean(options.sensitive));
      assert.equal(await form.locator("[name=browserNotificationsEnabled]").isChecked(), options.notifications !== false);
      phase = "admit creation";
      const [accepted] = await Promise.all([
        page.waitForResponse(r => new URL(r.url()).pathname === "/sessions" && r.request().method() === "POST"),
        form.locator("button[type=submit]:not([disabled])").click(),
      ]);
      assert.equal(accepted.status(), 202);
      // Chromium can retire the previous document's POST body on navigation.
      // Read the real durable receipt by the actual serialized request ID.
      const requestId = new URLSearchParams(accepted.request().postData()).get("clientRequestId");
      record = {...await get(`/api/session-creations/${requestId}`), marker, options, kind: "new"}; save();
      assert.equal(record.requestId, requestId);
      assert(record.requestId && record.receiptId);
      await page.waitForURL(origin + `/creations/${record.requestId}/`);
      if (action === "create") await usable();
    } else {
      record = JSON.parse(fs.readFileSync(filename));
      if (action === "change-effort") {
        await openConversation(record.canonicalUrl || record.url, record.slug);
        await page.locator("#codex-settings-open:not([disabled])").click();
        await page.locator("#codex-effort:not([disabled])").waitFor();
        await page.locator("#codex-effort").selectOption("xhigh");
        const [saved] = await Promise.all([
          page.waitForResponse(response => response.request().method() === "POST" &&
            new URL(response.url()).pathname === `/api/sessions/${record.slug}/settings`),
          page.locator("#codex-settings-save:not([disabled])").click(),
        ]);
        assert(saved.ok(), `save effort: ${saved.status()} ${await saved.text()}`);
        await page.locator("#codex-settings-dialog").waitFor({state: "hidden"});
        const deadline = Date.now() + 30000;
        while ((await get(`/api/sessions/${record.slug}/thread`)).reasoningEffort !== "xhigh") {
          assert(Date.now() < deadline, "reasoning change did not become effective");
          await pause(100);
        }
      } else if (action === "failed") await terminal("failed");
      else if (action === "name") {
        await terminal("failed");
        assert.equal(record.canSetName, true);
        assert(!record.slug && !record.canonicalUrl);
        const previous = {...record};
        await page.goto(origin + record.url);
        await page.locator("#creation-name-form").waitFor({state: "visible"});
        assert.equal(await page.locator("#creation-retry").textContent(), "Retry naming");
        await page.locator("#creation-name").fill(options.customName);
        const [selected] = await Promise.all([
          page.waitForResponse(r => r.request().method() === "POST" &&
            new URL(r.url()).pathname === statusPath() + "/name"),
          page.locator("#creation-name-submit").click(),
        ]);
        assert.equal(selected.status(), 202);
        await usable();
        assert.equal(record.receiptId, previous.receiptId);
        assert.equal(record.requestId, previous.requestId);
        assert.equal(record.initialRequest, previous.initialRequest);
        assert.equal(record.preparationAttempt, previous.preparationAttempt + 1);
        assert(record.slug.endsWith("-" + options.customName));
      }
      else if (action === "finish") await usable();
      else if (action === "retry") {
        await terminal(["failed", "paused"]);
        const previous = {...record};
        await page.goto(origin + record.url);
        const error = page.locator("#creation-error");
        if (options.error) {
        await error.waitFor({state: "visible"});
        const displayed = await error.textContent();
        assert(displayed);
        await error.evaluate(element => {
          const range = document.createRange(); range.selectNodeContents(element);
          const selection = getSelection(); selection.removeAllRanges(); selection.addRange(range);
        });
        await pause(1600);
        assert.equal(await page.evaluate(() => getSelection().toString()), displayed);
        await page.getByRole("button", {name: "Copy error", exact: true}).click();
        assert.equal(await page.evaluate(() => navigator.clipboard.readText()), displayed);
        }
        const [retried] = await Promise.all([
          page.waitForResponse(r => r.request().method() === "POST" &&
            new URL(r.url()).pathname === statusPath() + "/retry"),
          page.locator("#creation-retry").click(),
        ]);
        assert.equal(retried.status(), 202);
        await usable();
        assert.equal(record.receiptId, previous.receiptId);
        if (previous.slug) assert.equal(record.slug, previous.slug);
        // Completion compacts the preparation mapping back to its own attempt.
        // Read the initializer's durable receipt for a handed-off retry.
        const counter = previous.slug ? "attempt" : "preparationAttempt";
        const completed = previous.slug ? await get(`/api/sessions/${record.slug}/creation`) : record;
        assert.equal(completed.receiptId, previous.receiptId);
        assert(completed[counter] > previous[counter]);
      } else if (["fork", "plan"].includes(action)) {
        const source = {...record};
        await openConversation(source.destination, source.slug);
        if (action === "plan") {
          await page.locator("#codex-mode").getByRole("button", {name: "Plan", exact: true}).click();
          await page.locator("#message-form textarea").fill("CREATION_PLAN_REQUEST");
          await page.locator("#message-send").click();
          await page.locator("#plan-implement-new").waitFor({state: "visible", timeout: 45000});
          await page.locator("#plan-implement-new").click();
        } else {
          await page.locator("#session-actions-toggle").click();
          await page.locator("#fork-open:not([disabled])").click();
        }
        const form = page.locator(action === "fork" ? "#fork-form" : "#plan-session-form");
        await settings(form);
        await form.locator("[name=name]").fill(name + "-" + action);
        const [accepted] = await Promise.all([
          page.waitForResponse(r => r.request().method() === "POST" &&
            new URL(r.url()).pathname === `/api/sessions/${source.slug}/${action === "fork" ? "fork" : "implement-plan"}`),
          form.locator("button[type=submit]").click(),
        ]);
        const submitted = JSON.parse(accepted.request().postData());
        const submittedSettings = retainSettings("submitted-post", submitted);
        assert.equal(accepted.status(), 202);
        if (action === "fork") assert.deepEqual(submittedSettings,
          {stage: "submitted-post", provider: options.provider || null, model: "gpt-5.5", reasoningEffort: "high"});
        const slug = `${submitted.creationDate}-${submitted.name}`;
        record = {...await get(`/api/sessions/${slug}/creation`), marker: action === "plan" ? "CREATION_PLAN_DONE" : source.marker,
          kind: action, options, source: {slug: source.slug, threadId: source.threadId}};
        await usable();
        assert.notEqual(record.threadId, source.threadId);
        const response = await context.request.get(origin + source.destination);
        assert(response.ok());
        fs.writeFileSync(`/tmp/creation-${name}-${action}.json`, JSON.stringify(record, null, 2));
        // Keep the source checkpoint for independent fork and plan runs.
        fs.writeFileSync(filename, JSON.stringify(source, null, 2));
      } else if (action === "delete-stale") {
        await openConversation(record.destination, record.slug);
        await page.locator("#session-actions-toggle").click();
        await page.locator("#delete-session-open").click();
        const [accepted] = await Promise.all([
          page.waitForResponse(response => response.request().method() === "POST" &&
            new URL(response.url()).pathname === `/api/sessions/${record.slug}/delete`),
          page.locator("#delete-session-form button[type=submit]").click(),
        ]);
        assert.equal(accepted.status(), 202, await accepted.text());
        const deletion = await accepted.json();
        assert.equal(deletion.kind, "delete");
        assert.equal(deletion.slug, record.slug);
        assert(deletion.receiptId, "deletion receipt missing");
        const deadline = Date.now() + 60000;
        let removed = false;
        while (Date.now() < deadline) {
          const operation = await get(`/api/sessions/${record.slug}/operation`);
          if (operation.receiptId !== deletion.receiptId) { await pause(250); continue; }
          assert.equal(operation.kind, "delete");
          assert(!["failed", "paused"].includes(operation.state), JSON.stringify(operation));
          // A creation status can change before asynchronous deletion finishes.
          if (operation.state !== "complete") { await pause(250); continue; }
          const response = await context.request.get(origin + statusPath());
          const status = await response.json();
          if (["gone", "conflict"].includes(status.state)) { removed = true; break; }
          await pause(250);
        }
        assert(removed, "fixture deletion did not finish");
        const stale = await context.request.post(origin + statusPath() + "/retry", {
          headers: {Origin: origin}, data: {receiptId: record.receiptId, attempt: record.attempt}});
        assert.equal(stale.status(), 409, await stale.text());
        assert.equal((await context.request.get(origin + record.destination)).status(), 404);
      } else throw Error("unknown action " + action);
    }
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({action, name, requestId: record.requestId, receiptId: record.receiptId,
      slug: record.slug, threadId: record.threadId, state: record.state}));
  } catch (error) {
    failed = true;
    const diagnostic = {at: stamp(), action, name, phase, error: String(error).slice(0, 2000),
      record: record && {requestId: record.requestId, receiptId: record.receiptId, slug: record.slug,
        canonicalUrl: record.canonicalUrl || record.url, threadId: record.threadId,
        state: record.state, attempt: record.attempt, preparationAttempt: record.preparationAttempt,
        provider: record.options?.provider || "primary"},
      errors, consoleErrors, settingsEvidence};
    try {
      await bounded(Promise.allSettled([...snapshots]), 600).catch(() => {});
      diagnostic.document = await bounded(page.evaluate(() => {
        const transcript = document.querySelector("#transcript"), box = transcript?.getBoundingClientRect();
        return {path: location.pathname, visibility: document.visibilityState, readyState: document.readyState,
          threadId: document.body?.dataset.threadId, body: document.body?.innerText.slice(0, 3000),
          transcript: {present: Boolean(transcript), visible: Boolean(box?.width && box?.height &&
            getComputedStyle(transcript).visibility !== "hidden"),
          replyPresent: transcript?.textContent.includes("CREATION_REPLY_")}};
      }), 1000).catch(captureError => ({error: captureError.message.slice(0, 500)}));
      Object.assign(diagnostic, {capturedAt: stamp(), requests: requests.map(entry => ({...entry,
        snapshot: entry.snapshot && {...entry.snapshot, matchesFailedIdentity: Boolean(entry.snapshot.parsed &&
          record?.slug && record?.threadId && entry.snapshot.observedSlug === record.slug &&
          entry.snapshot.threadId === record.threadId &&
          (record.canonicalUrl || record.url) === `/${record.slug}/`)}})),
        pending: [...pending].map(([request, entry]) => ({...entry, timing: request.timing()})), omittedRequests});
      fs.mkdirSync("/tmp/creation-evidence", {recursive: true});
      fs.writeFileSync("/tmp/creation-evidence/browser-failure.json", JSON.stringify(diagnostic, null, 2));
      console.error(JSON.stringify(diagnostic));
    } catch (captureError) { console.error("browser diagnostic failed: " + captureError.message); }
    throw error;
  } finally {
    hydration.close();
    await browser.close().catch(error => { if (!failed) throw error; });
  }
})().catch(error => {console.error(error); process.exitCode = 1;});
