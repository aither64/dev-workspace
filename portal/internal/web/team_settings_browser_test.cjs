"use strict";
const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");
const baseURL = process.argv[2];

(async () => {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    const errors = [];
    const saved = [];
    const savedSettings = [];
    let modelCatalogReads = 0;
    const providerRequests = [], workerProviders = new Map(), providerOperations = new Map();
    let completeProviderSwitch = false;
    const providerState = address => ({revision:`${address}-${JSON.stringify(address === "lead" ? serverPair : memberPair)}`,
      providerId:workerProviders.get(address) || "pool", inherited:!workerProviders.has(address), defaultProviderId:"pool",
      daybreak:address === "lead" ? manualDaybreak : memberDaybreak.get(address), ...(address === "lead" ? serverPair : memberPair), choices:[{id:"pool",label:"Pool"},{id:"openai",label:"Subscription"}]});
    let serverPair = {model: "model-1", reasoningEffort: "medium"};
    let memberPair = {model: "model-1", reasoningEffort: "medium"};
    let appliedArchitectPair, deferredLeadPair;
    let rejectDaybreakWrite = false;
    let fixtureTeamHTML = "";
    let threadStatus = "idle";
    let stopped = false;
    let detailsVersion = 0;
    let detailsReads = 0;
    let threadReads = 0;
    let holdStalePoll = false, releaseStalePoll = () => {};
    let stalePollStarted = false, stalePollFinished = false;
    let failSettingsWrite = false, failSettingsRead = false;
    let holdSettingsWrite = false, releaseSettingsWrite = () => {};
    const writeFailure = "Fixture write failure: " + "diagnostic-".repeat(80);
    let manualDaybreak = "off";
    const memberDaybreak = new Map([["architect0", "on"], ["reviewerwithalongeraddress0", "off"]]);
    let busyReviewer = true, bulkAction = false;
    const daybreakWrites = [];
    const workerDaybreakSettings = (route, address, pair) => {
      const current = address === "lead" ? manualDaybreak : memberDaybreak.get(address);
      if (bulkAction && route.request().method() === "POST") {
        const original = {lead:"thread-1", architect0:"01a10c52-451d-78b2-a8f9-63da636e13fd", reviewerwithalongeraddress0:"01a12617-e2db-7a50-8e60-9ba7687670d3"};
        const condition = route.request().headers()["x-workspace-worker-condition"];
        assert.match(condition || "", /^[a-f0-9]{64}\//);
        assert.equal(condition.split("/")[1], original[address]);
      }
      if (route.request().method() === "GET") return route.fulfill({json: {...pair, daybreak:current}});
      const update = route.request().postDataJSON();
      assert.deepEqual(Object.keys(update), ["daybreakEnabled"]);
      daybreakWrites.push(address);
      if (rejectDaybreakWrite && address === "architect0") return route.fulfill({status:409, json:{error:"Worker is busy"}});
      if (busyReviewer && address === "reviewerwithalongeraddress0") return route.fulfill({status:409, json:{error:"Worker is busy"}});
      const choice = update.daybreakEnabled ? "on" : "off";
      if (address === "lead") manualDaybreak = choice;
      else memberDaybreak.set(address, choice);
      return route.fulfill({json:{...pair, daybreak:choice}});
    };
    const fixtureModels = [
      {model: "model-1", displayName: "gpt-6.1-sol", isDefault: true, availableAccessPrograms:{cyber:["standard","daybreakBlue"],daybreakAvailability:"available"},
        defaultReasoningEffort: "medium", supportedReasoningEfforts: [{reasoningEffort: "medium"}, {reasoningEffort: "high"}]},
      {model: "model-2", displayName: "gpt-6-astra", defaultReasoningEffort: "medium",
        supportedReasoningEfforts: [{reasoningEffort: "medium"}, {reasoningEffort: "high"}]},
    ];
    page.on("pageerror", error => errors.push(error.message));
    await page.route(url => /\/(?:api\/sessions\/example|codex\/conversations\/example(?:~[a-z0-9]+)?)\/worker-provider(?:\/(?:models|operation))?$/.test(url.pathname), async route => {
      const url = new URL(route.request().url()), address = /example~([a-z0-9]+)/.exec(url.pathname)?.[1] || "lead";
      if (url.pathname.endsWith("/models")) return route.fulfill({json:fixtureModels});
      if (route.request().method() === "POST") {
        const requested = route.request().postDataJSON(); providerRequests.push({address,requested});
        const operation = {operationId:requested.operationId,state:"waiting",requested};
        providerOperations.set(requested.operationId,{address,operation});
        return route.fulfill({status:202,json:operation});
      }
      if (url.pathname.endsWith("/operation")) {
        const record = providerOperations.get(url.searchParams.get("operationId"));
        if (!record || record.address !== address) return route.fulfill({status:404,json:{error:"Unknown operation"}});
        if (completeProviderSwitch) {
          if (record.operation.requested.inherit) workerProviders.delete(address);
          else workerProviders.set(address,record.operation.requested.providerId);
          return route.fulfill({json:{...record.operation,state:"completed",applied:providerState(address)}});
        }
        return route.fulfill({json:record.operation});
      }
      if (address === "architect0" && appliedArchitectPair) return route.fulfill({status:409, json:{error:"Worker settings projection is incomplete"}});
      return route.fulfill({json:providerState(address)});
    });
    await page.route(url => url.pathname === "/api/models" && url.searchParams.get("session") === "example" &&
      url.searchParams.size === 1, route => {
      modelCatalogReads++;
      return route.fulfill({json: fixtureModels});
    });
    await page.route(url => /^\/codex\/conversations\/example(?:~architect0)?\/models$/.test(url.pathname),
      route => route.fulfill({json: fixtureModels}));
    await page.route("**/api/collaboration-modes", route => route.fulfill({json: [
      {mode: "default", name: "Default"}, {mode: "plan", name: "Plan"},
    ]}));
    await page.route("**/api/sessions/example/**", async route => {
      if (new URL(route.request().url()).pathname.includes("/worker-provider")) return route.fallback();
      const operation = new URL(route.request().url()).pathname.split("/").at(-1);
      if (operation === "models") {modelCatalogReads++; return route.fulfill({json:fixtureModels});}
      if (operation === "thread" || operation === "page") {
        threadReads++;
        if (holdStalePoll) {
          holdStalePoll = false;
          stalePollStarted = true;
          const oldPair = {...serverPair};
          await new Promise(resolve => { releaseStalePoll = resolve; });
          await route.fulfill({json: {threadId: "thread-1", status: threadStatus, collaborationMode: "default", ...oldPair, entries: [], hasOlder: false}});
          stalePollFinished = true;
          return;
        }
        if (failSettingsRead) return route.fulfill({status: 503, json: {error: "Fixture read failure"}});
        return route.fulfill({json: {threadId: "thread-1", status: threadStatus, daybreak:manualDaybreak, collaborationMode: "default", ...serverPair, entries: [], hasOlder: false}});
      }
      if (operation === "settings" && route.request().method() === "GET") return route.fulfill({json:{...serverPair,daybreak:manualDaybreak}});
      if (operation === "settings" && route.request().method() === "POST") {
        const selection = route.request().postDataJSON();
        if (typeof selection.daybreakEnabled === "boolean") {
          assert.deepEqual(Object.keys(selection), ["daybreakEnabled"]);
          manualDaybreak = selection.daybreakEnabled ? "on" : "off";
          return route.fulfill({json:{...serverPair,daybreak:manualDaybreak}});
        }
        const pair = route.request().postDataJSON();
        savedSettings.push(pair);
        if (holdSettingsWrite) {
          holdSettingsWrite = false;
          await new Promise(resolve => { releaseSettingsWrite = resolve; });
        }
        if (failSettingsWrite) return route.fulfill({status: 503, json: {error: writeFailure}});
        serverPair = pair;
        return route.fulfill({json: pair});
      }
      if (operation === "team-stats") return route.fulfill({json:{members:[{address:"architect0",state:"ready",snapshot:{threadId:"01a10c52-451d-78b2-a8f9-63da636e13fd",currentState:"working",sentMessages:37,receivedMessages:12,totalToolCalls:81,workingMs:9000,idleMs:3000,waitingMs:1000,coverageComplete:false,unclassifiedMs:5000}}, {address:"reviewerwithalongeraddress0", state:"ready", snapshot:{threadId:"01a12617-e2db-7a50-8e60-9ba7687670d3",currentState:"idle",sentMessages:654321,receivedMessages:456789,totalToolCalls:987654,workingMs:360000000,waitingMs:36000000,idleMs:360000000}}, {address:"lead",state:"ready",snapshot:{threadId:"thread-1",currentState:"waiting",waitReason:"subagents",sentMessages:12,receivedMessages:2,totalToolCalls:20}}]}});
      if (operation === "details") {
        detailsReads++;
        if (!fixtureTeamHTML) fixtureTeamHTML = await (await page.request.get(baseURL + "/fixture/team")).text();
        const roster = deferredLeadPair ? fixtureTeamHTML.replace('data-team-settings="lead" data-model="" data-effort=""',
          `data-team-settings="lead" data-deferred-model data-model="${deferredLeadPair.model}" data-effort="${deferredLeadPair.reasoningEffort}"`) : fixtureTeamHTML;
        const teamHTML = roster + `<span data-version="${detailsVersion}"></span>`;
        return route.fulfill({json: {repositoriesHTML: "", artifactsHTML: "", teamHTML, ...(stopped ? {interactive:false, recovery:{state:"stopped"}} : {})}});
      }
      if (operation === "team" && route.request().method() === "POST") {
        saved.push(route.request().postDataJSON());
        return route.fulfill(saved.length < 3 ? {status: 503, json: {error: "Fixture save failure"}} : {json: {ok: true}});
      }
      if (operation === "pending") return route.fulfill({json: []});
      if (operation === "queue") return route.fulfill({json: []});
      return route.continue();
    });
    await page.route("**/codex/conversations/example~architect0/settings", async route => {
      if (route.request().method() === "GET" || "daybreakEnabled" in route.request().postDataJSON()) return workerDaybreakSettings(route, "architect0", appliedArchitectPair || memberPair);
      saved.push(route.request().postDataJSON());
      if (saved.length < 3) return route.fulfill({status: 409, json: {error: "Fixture save failure"}});
      memberPair = route.request().postDataJSON();
      return route.fulfill({json: memberPair});
    });
    await page.route("**/codex/conversations/example~architect0/thread", route => route.fulfill({json: {threadId: "01a10c52-451d-78b2-a8f9-63da636e13fd", status: "active", ...memberPair, entries: []}}));
    await page.route("**/codex/conversations/example/thread", route => route.fulfill({json: {threadId: "thread-1", status: threadStatus, ...(deferredLeadPair || serverPair), entries: []}}));
    await page.route("**/codex/conversations/example/settings", route => {
      if (route.request().method() === "GET" || "daybreakEnabled" in route.request().postDataJSON()) return workerDaybreakSettings(route, "lead", serverPair);
      serverPair = route.request().postDataJSON(); savedSettings.push(serverPair);
      return route.fulfill({json: serverPair});
    });
    await page.route("**/codex/conversations/example~reviewerwithalongeraddress0/settings", route => workerDaybreakSettings(route, "reviewerwithalongeraddress0", memberPair));
    const liveModel = page.locator("#codex-model"), liveEffort = page.locator("#codex-effort");
    const edit = page.locator("#codex-settings-open"), save = page.locator("#codex-settings-save");
    const close = page.locator("#codex-settings-close"), dialog = page.locator("#codex-settings-dialog");
    const summary = page.locator("#codex-settings-summary"), feedback = page.locator("#codex-settings-status");
    const assertLayout = async () => {
      const layout = await page.evaluate(() => {
        const bounds = element => {
          const box = element.getBoundingClientRect();
          return {x: box.x, y: box.y, right: box.right, bottom: box.bottom, width: box.width, height: box.height};
        };
        const actions = document.querySelector("#message-form .chat-actions");
        const popup = document.getElementById("codex-settings-dialog");
        return {form: bounds(document.getElementById("message-form")), popup: popup.open ? bounds(popup) : null,
          summary: bounds(document.getElementById("codex-settings-summary")),
          edit: bounds(document.getElementById("codex-settings-open")),
          mode: bounds(document.getElementById("codex-mode")),
          modeBesideSend: document.getElementById("codex-mode").parentElement === document.getElementById("message-send").parentElement,
          controls: [...actions.querySelectorAll("button, select")].filter(el => el.getBoundingClientRect().width > 0)
            .map(el => ({id: el.id, ...bounds(el)})), width: innerWidth, height: innerHeight,
          documentWidth: document.documentElement.scrollWidth};
      });
      await expect(page.locator("#codex-mode")).toBeVisible();
      const diagnostic = JSON.stringify(layout);
      assert(layout.documentWidth <= layout.width, diagnostic);
      assert(layout.modeBesideSend, diagnostic);
      assert(Math.abs(layout.summary.y + layout.summary.height / 2 - layout.edit.y - layout.edit.height / 2) <= 1, diagnostic);
      if (layout.width >= 981) assert(layout.mode.right <= layout.summary.x, diagnostic);
      for (const control of layout.controls) {
        assert(control.x >= layout.form.x - 1 && control.right <= layout.form.right + 1, diagnostic);
        assert(control.width >= 28 && control.height >= 28, diagnostic);
      }
      for (const id of ["codex-settings-open", "message-send", "interrupt"]) {
        assert(layout.controls.some(control => control.id === id), "missing visible control: " + id);
      }
      assert(!layout.controls.some(control => ["codex-model", "codex-effort"].includes(control.id)));
      if (layout.popup) {
        assert(layout.popup.x >= 0 && layout.popup.right <= layout.width + 1, diagnostic);
        assert(layout.popup.y >= 0 && layout.popup.bottom <= layout.height + 1, diagnostic);
      }
    };
    for (const width of [981, 1024, 1100, 1200, 1280, 1440, 390]) {
      await page.setViewportSize({width, height: width >= 981 ? 900 : 844});
      serverPair = {model: "model-1", reasoningEffort: "medium"}; savedSettings.length = 0;
      stalePollStarted = false; stalePollFinished = false;
      await page.goto(baseURL + "/example/");
      await expect(summary).toContainText("medium");
      await expect(page.getByRole("button", {name: "Edit Codex settings", exact: true})).toHaveText("");
      assert.equal(await edit.locator("svg").count(), 1);
      await expect(edit).toBeEnabled(); await expect(dialog).toBeHidden();
      await assertLayout();
      await edit.click();
      const daybreak = page.locator("#codex-daybreak");
      await expect(daybreak).toHaveText("Enable Daybreak");
      await daybreak.click();
      await expect(daybreak).toHaveText("Disable Daybreak");
      await expect(page.locator("#worker-daybreak-badge")).toBeAttached();
      await expect(page.locator("#worker-daybreak-badge")).not.toHaveAttribute("hidden", "");
      await daybreak.click();
      await expect(page.locator("#worker-daybreak-badge")).toHaveAttribute("hidden", "");
      await expect(daybreak).toHaveText("Enable Daybreak"); await expect(liveModel).toHaveValue("model-1");
      await expect.poll(() => modelCatalogReads).toBeGreaterThan(0);
      await expect(liveModel.locator('option[value="model-2"]')).toHaveText("gpt-6-astra");
      await expect(save).toBeDisabled();
      await liveModel.selectOption("model-2"); await liveEffort.selectOption("high");
      await expect(save).toBeEnabled(); await assertLayout();
      await page.evaluate(() => dispatchEvent(new Event("focus")));
      await expect(liveModel).toHaveValue("model-2"); await expect(liveEffort).toHaveValue("high");
      await page.keyboard.press("Escape"); await expect(dialog).toBeHidden();
      assert.equal(savedSettings.length, 0);
      await edit.click(); await expect(liveModel).toHaveValue("model-1");
      await expect(liveEffort).toHaveValue("medium");
      await liveModel.selectOption("model-2"); await close.click(); await edit.click();
      await expect(liveModel).toHaveValue("model-1");
      await liveModel.selectOption("model-2"); await liveEffort.selectOption("high");
      await page.reload(); await expect(dialog).toBeHidden(); await edit.click();
      await expect(liveModel).toHaveValue("model-1"); await expect(liveEffort).toHaveValue("medium");
      await liveModel.selectOption("model-2"); await liveEffort.selectOption("high");
      threadStatus = "active"; await page.request.post(baseURL + "/fixture/refresh");
      await expect(save).toBeEnabled(); await expect(close).toBeEnabled();
      await expect(liveModel).toHaveValue("model-2");
      for (const state of ["systemError", "notLoaded", "idle"]) {
         threadStatus = state; await page.request.post(baseURL + "/fixture/refresh");
        await expect(save).toBeEnabled();
      }
      await expect(save).toBeEnabled();
      holdStalePoll = true; await page.request.post(baseURL + "/fixture/refresh");
      await expect.poll(() => stalePollStarted).toBe(true);
      holdSettingsWrite = true; await save.click();
      await expect.poll(() => savedSettings.length).toBe(1);
      assert.deepEqual(savedSettings[0], {model: "model-2", reasoningEffort: "high"});
      await expect(feedback).toHaveText("Saving settings…");
      await expect(close).toBeDisabled(); await expect(save).toBeDisabled();
      await page.keyboard.press("Escape"); await expect(dialog).toBeVisible();
      releaseSettingsWrite(); await expect(dialog).toBeHidden();
      releaseStalePoll(); await expect.poll(() => stalePollFinished).toBe(true);
      await expect(summary).toContainText("high");
      await page.reload(); await expect(summary).toContainText("high"); await edit.click();
      await expect(liveModel).toHaveValue("model-2"); await expect(liveEffort).toHaveValue("high");
      await liveModel.selectOption("model-1"); await liveEffort.selectOption("medium");
      failSettingsWrite = true; failSettingsRead = true; await save.click();
      await expect.poll(() => savedSettings.length).toBe(2);
      await expect(feedback).toHaveText("The settings update could not be confirmed: " + writeFailure);
      await expect(dialog).toBeVisible(); await expect(close).toBeEnabled(); await assertLayout();
      failSettingsWrite = false; failSettingsRead = false;
      await close.click(); await page.reload(); await edit.click();
      await expect(liveModel).toHaveValue("model-2"); await expect(liveEffort).toHaveValue("high");
      await expect(save).toBeDisabled(); await close.click(); await assertLayout();
    }
    await page.setViewportSize({width: 1280, height: 720});
    await page.getByRole("tablist", {name: "Session sections", exact: true})
      .locator('[data-session-tab="team"]').click();
    const row = page.locator('[data-team-stats="architect0"]');
    await expect(row.locator('[data-team-metric="sent"]')).toHaveText("37");
    await expect(row.locator('[data-team-metric="received"]')).toHaveText("12");
    await expect(row.locator('[data-team-metric="tools"]')).toHaveText("81");
    const badge = address => page.locator(`[data-current-team] [data-team-daybreak-badge="${address}"]`);
    const allOn = page.getByRole("button", {name:"Enable Daybreak for all workers"});
    const allOff = page.getByRole("button", {name:"Disable Daybreak for all workers"});
    const result = page.locator("#team-daybreak-result");
    await expect(page.locator("#team-member-status + #team-daybreak-actions")).toBeVisible();
    await expect(badge("architect0")).toBeVisible();
    await expect(badge("lead")).toBeHidden();
    bulkAction = true;
    await allOn.click();
    await expect(result).toContainText("Daybreak on for 2 of 3 workers.");
    await expect(result).toContainText("reviewerwithalongeraddress0: Worker is busy");
    await expect(badge("lead")).toBeVisible();
    await expect(badge("reviewerwithalongeraddress0")).toBeHidden();
    busyReviewer = false;
    await allOn.click();
    await expect(result).toHaveText("Daybreak on for 3 of 3 workers.");
    await expect(badge("reviewerwithalongeraddress0")).toBeVisible();
    // Model a worker that never opted in and one already explicitly off.
    manualDaybreak = undefined;
    memberDaybreak.set("reviewerwithalongeraddress0", "off");
    await allOff.click();
    await expect(result).toHaveText("Daybreak off for 3 of 3 workers.");
    await expect(badge("architect0")).toBeHidden();
    assert.deepEqual(daybreakWrites, ["lead", "reviewerwithalongeraddress0", "reviewerwithalongeraddress0", "architect0"]);
    assert.equal(manualDaybreak, undefined);
    bulkAction = false;
    // A retained member can have a different model saved for its next turn.
    appliedArchitectPair = {model:"model-2", reasoningEffort:"high"};
    memberDaybreak.set("architect0", "off");
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    await expect(badge("architect0")).toBeHidden();
    await expect(row.locator("[data-team-settings-summary]")).toHaveText("model-1 · medium");
    await allOn.click();
    await expect(result).toHaveText("Daybreak on for 3 of 3 workers.");
    await expect(badge("architect0")).toBeVisible();
    await row.getByRole("button", {name:"Edit architect0 settings"}).click();
    const memberToggle = page.locator("#team-daybreak");
    await expect(page.locator("#team-model")).toHaveValue("model-1");
    await expect(page.locator("#team-daybreak-help")).toHaveText("The saved model and Daybreak setting apply to the next direct message.");
    await expect(memberToggle).toHaveText("Disable Daybreak");
    rejectDaybreakWrite = true;
    await memberToggle.click();
    await expect(page.locator("#team-settings-status")).toContainText("Worker is busy");
    await expect(memberToggle).toBeEnabled();
    rejectDaybreakWrite = false;
    await memberToggle.click();
    await expect(memberToggle).toHaveText("Enable Daybreak");
    await expect(memberToggle).toBeEnabled();
    await expect(badge("architect0")).toBeHidden();
    await memberToggle.click();
    await expect(badge("architect0")).toBeVisible();
    await page.locator("#team-settings-close").click();
    appliedArchitectPair = undefined;
    deferredLeadPair = {model:serverPair.model === "model-1" ? "model-2" : "model-1", reasoningEffort:"high"};
    manualDaybreak = "off";
    detailsVersion++;
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    const leadEdit = page.getByRole("button", {name:"Edit lead settings", exact:true});
    await expect(leadEdit).toHaveAttribute("data-model", deferredLeadPair.model);
    assert.equal(deferredLeadPair.model, "model-1");
    await leadEdit.click();
    await expect(page.locator("#team-model")).toHaveValue(deferredLeadPair.model);
    await expect(page.locator("#team-daybreak-help")).toHaveText("The saved model and Daybreak setting apply to the next direct message.");
    await expect(memberToggle).toHaveText("Enable Daybreak");
    await memberToggle.click();
    await expect(memberToggle).toHaveText("Disable Daybreak");
    await expect(badge("lead")).toBeVisible();
    assert.equal(serverPair.model, "model-2");
    await page.locator("#team-settings-close").click();
    await allOff.click();
    await expect(result).toHaveText("Daybreak off for 3 of 3 workers.");
    deferredLeadPair = undefined;
    detailsVersion++;
    const checkTeamLayout = async () => {
      const layout = await page.evaluate(() => {
        const table = document.querySelector("#team .team-table");
        const scroll = table.parentElement;
        const fields = [...document.querySelectorAll(".team-add-fields label")].map(el => el.getBoundingClientRect());
        const form = document.querySelector('[data-action="add"]');
        return {documentWidth: document.documentElement.scrollWidth, viewport: innerWidth,
          sidebar: document.querySelector(".workspace-sidebar").getBoundingClientRect().width,
          tableWidth: table.scrollWidth, available: scroll.clientWidth,
          cells: [...table.querySelectorAll("th, td")].map(el => ({width:el.clientWidth, content:el.scrollWidth})),
          fieldY: fields.map(box => box.y), buttonWidth: form.querySelector("button").getBoundingClientRect().width,
          formWidth: form.getBoundingClientRect().width};
      });
      assert(layout.sidebar > 200, JSON.stringify(layout));
      assert(layout.documentWidth <= layout.viewport, JSON.stringify(layout));
      assert(layout.tableWidth <= layout.available, JSON.stringify(layout));
      assert(layout.cells.every(cell => cell.content <= cell.width + 1), JSON.stringify(layout));
      assert.equal(new Set(layout.fieldY).size, 1);
      assert(layout.buttonWidth < layout.formWidth / 2);
    };
    await checkTeamLayout();
    await expect(page.locator('[data-team-thread], #team-transcript')).toHaveCount(0);
    const fullID = "01a10c52-451d-78b2-a8f9-63da636e13fd";
    await expect(row.locator(".team-thread code")).toHaveText("01a10c52…13fd");
    await expect(row.locator(".team-thread code")).toHaveAttribute("title", fullID);
    await page.evaluate(() => { window.copiedText = ""; Object.defineProperty(navigator, "clipboard", {value: {writeText: async text => {window.copiedText = text;}}}); });
    await row.getByRole("button", {name: "Copy thread ID"}).click();
    assert.equal(await page.evaluate(() => window.copiedText), fullID);
    await expect(row.locator(".team-thread svg")).toBeVisible();
    const model = page.locator("#team-model"), effort = page.locator("#team-effort");
    const teamSave = page.locator("#team-settings-save"), teamFeedback = page.locator("#team-settings-status");
    await page.getByRole("button", {name: "Edit architect0 settings"}).click();
    await expect(model).toHaveValue("model-1");
    await model.selectOption("model-2"); await effort.selectOption("high");
    await teamSave.click();
    await expect.poll(() => saved.length).toBe(1);
    await expect(teamFeedback).toContainText("Fixture save failure");
    assert.deepEqual(saved[0], {model: "model-2", reasoningEffort: "high"});
    const rootWritesBefore = savedSettings.length;
    detailsVersion++;
    const editingReads = detailsReads;
    await model.focus();
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    await expect.poll(() => detailsReads).toBeGreaterThan(editingReads);
    await expect(model).toBeFocused(); await expect(model).toHaveValue("model-2"); await expect(effort).toHaveValue("high");
    await expect(teamFeedback).toContainText("Fixture save failure");
    await teamSave.click();
    await expect.poll(() => saved.length).toBe(2);
    await expect(teamFeedback).toContainText("Fixture save failure");
    stopped = true;
    const stoppedReads = detailsReads;
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    await expect.poll(() => detailsReads).toBeGreaterThan(stoppedReads);
    await expect(page.locator("#message-send")).toBeDisabled();
    await expect(edit).toBeEnabled(); await expect(teamSave).toBeEnabled();
    await teamSave.click(); await expect.poll(() => saved.length).toBe(3);
    await expect(page.locator("#team-settings-dialog")).not.toBeVisible();
    assert.equal(savedSettings.length, rootWritesBefore, "member edits must not write the lead settings");
    assert.deepEqual(saved[2], saved[0]);
    await page.getByRole("button", {name: "Edit lead settings"}).click();
    await expect(model).toHaveValue(serverPair.model);
    await model.selectOption("model-1"); await effort.selectOption("medium");
    await teamSave.click(); await expect.poll(() => savedSettings.length).toBe(rootWritesBefore + 1);
    await expect(page.locator("#team-settings-dialog")).not.toBeVisible();
    await page.locator(".removed-members summary").click();
    await checkTeamLayout();
    await page.getByRole("button", {name: "Edit architect0 settings"}).click();
    await expect(page.locator("#team-daybreak")).toBeDisabled();
    await expect(page.locator("#team-daybreak-help")).toHaveText("Daybreak is unavailable for this provider and model.");
    const workerProvider = page.locator("#team-provider");
    await expect(workerProvider).toBeEnabled(); await expect(workerProvider).toHaveValue("");
    await expect(page.locator("#team-provider-confirmed")).toContainText("Pool (session default)");
    await workerProvider.selectOption("openai");
    const providerSave=page.locator("#team-provider-save");
    await expect(teamSave).toBeDisabled(); await expect(providerSave).toBeEnabled();
    // Both drafts can be edited; a model submit has no provider side effects.
    const settingsBeforeProvider=saved.length;
    await model.selectOption(memberPair.model === "model-1" ? "model-2" : "model-1");
    await teamSave.click();
    await expect.poll(()=>saved.length).toBe(settingsBeforeProvider+1);
    assert.equal(providerRequests.length,0);await expect(page.locator("#team-settings-dialog")).toBeVisible();
    await expect(providerSave).toBeEnabled();
    const pairAtProviderSubmit={...memberPair};
    await model.selectOption(memberPair.model === "model-1" ? "model-2" : "model-1");
    await providerSave.click();
    await expect.poll(() => providerRequests.length).toBe(1);
    assert.equal(providerRequests[0].address,"architect0");
    assert.equal(providerRequests[0].requested.providerId,"openai");
    assert(!Object.hasOwn(providerRequests[0].requested,"model"));
    assert(!Object.hasOwn(providerRequests[0].requested,"reasoningEffort"));
    await expect(page.locator("#team-provider-status")).toContainText("Waiting to switch");
    await expect(page.locator("#team-provider-confirmed")).toContainText("Pool");
    await expect(teamFeedback).not.toContainText("Waiting");
    await expect(teamSave).toBeDisabled();
    await page.locator("#team-settings-close").click();
    await page.getByRole("button", {name: "Edit architect0 settings"}).click();
    await expect(page.locator("#team-provider-status")).toContainText("Waiting to switch");
    completeProviderSwitch = true;
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    await expect(page.locator("#team-settings-dialog")).toBeHidden();
    assert.deepEqual(memberPair,pairAtProviderSubmit);
    assert.equal(workerProviders.get("architect0"),"openai"); assert(!workerProviders.has("lead"));
    stopped = false;
    manualDaybreak = "on";
    threadStatus = "active";
    await page.locator('[data-session-tab="codex"]').click();
    await page.reload();
    const queue = page.locator("#message-queue");
    await expect(queue).toBeVisible();
    await expect(queue).toBeDisabled();
    await expect(queue).toHaveAttribute("title", "Daybreak requires a direct send.");
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
