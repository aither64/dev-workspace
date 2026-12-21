"use strict";
const assert = require("node:assert/strict");
const {chromium, firefox, expect} = require("@playwright/test");
const baseURL = process.argv[2];

(async () => {
  for (const engine of [chromium, firefox]) {
    const browser = await engine.launch({headless:true, ...(engine===chromium ? {channel:"chromium"} : {})});
    try {
      const page = await browser.newPage({ignoreHTTPSErrors:true});
      if (process.env.PI_MESSAGE_ONLY === "1") {
        const scope = "pi-workflow-v1:" + "a".repeat(64), slug = "2026-11-14-transcript-fixture";
        const base = `/api/sessions/${slug}`, conversation = `/codex/conversations/${slug}`;
        const sends = [], errors = [], unexpected = [];
        let durableTranscriptEntries = null, durableOlderEntries = [], durableOlderReads = 0, omitSuccessfulDeliveries = false;
        const file = {clientId: "11111111-1111-4111-8111-111111111111", id: "22222222-2222-4222-8222-222222222222", name: "generic.txt", size: 4, state: "ready"};
        const draftKey = `workspace-portal.upload-draft.${slug}.pi-thread`;
        let model = "gpt-6.1-sol", expandedCatalog = false, effort = "high", settingsFailure = false, modelReads = 0;
        const settingsWrites = [], teamWrites = [];
        let providerReads = 0, quotaUnavailable = false, nextProvider = null;
        let activityThreadId = "pi-thread", activityTurnId = "turn-1", transcriptTurnId = "turn-1", completionTime = null;
        let activityError = 404, activityState = "working", activityReads = 0, activityWorkingMs = 30000, nextActivity = null;
        let status = "idle", nextRead = null, nextSend = null, rejectMessage = false, failReads = false, reads = 0, inputDelivery = false;
        const nativeInputs = new Map(), enquiries = [], consumed = new Set();
        const durable = process.env.PI_DURABLE_ONLY === "1", savedDeliveries = new Map(), refusedDeliveries = new Map(), durableRequests = [];
        if (durable) model = "gpt-6.2-sol";
        let deliverySelection = "a".repeat(64), loseDeliveryReply = false, rejectDelivery = false, changeSelectionAtRead = false;
        const hold = () => {let release; const promise = new Promise(resolve => {release = resolve;}); return {promise, release, started: false, finished: false};};
        page.on("pageerror", error => errors.push(error.message));
        await page.addInitScript(({draftKey, file}) => {
          if (!sessionStorage.getItem("pi-fixture-seeded")) {localStorage.setItem(draftKey, JSON.stringify([file])); sessionStorage.setItem("pi-fixture-seeded", "1");}
          window.fixtureEvents = [];
          window.fixtureStreamUnavailable = !sessionStorage.getItem("pi-fixture-stream-tested");
          window.EventSource = class {constructor() {window.fixtureEvents.push(this); queueMicrotask(() => {if (!window.fixtureStreamUnavailable) this.onopen?.(); else if (window.fixtureEvents.length === 1) this.onerror?.();});} addEventListener() {} close() {}};
        }, {draftKey, file});
        const refresh = () => page.evaluate(() => {for (const source of window.fixtureEvents) source.onmessage?.({data: "{}"});});
        await page.route("**/*", async route => {
          const request = route.request(), path = new URL(request.url()).pathname;
          const fulfill = json => route.fulfill({json, headers: {"X-Workspace-Conversation-Scope": scope}});
          const operation = path.startsWith(conversation + "/") ? path.slice(conversation.length + 1) : null;
          const sessionRead = path.startsWith(base + "/") ? path.slice(base.length + 1) : null;
          if (operation || ["details", "pi-questions", "pi-plan"].includes(sessionRead) || path.startsWith("/uploads/")) assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
          if (["thread", "thread/page"].includes(operation)) {
            const observed = status, observedTurn = transcriptTurnId;
            reads++;
            if (failReads || durable && durableTranscriptEntries === null) return route.fulfill({status: 503, json: {error: "Fixture transcript unavailable"}});
            const wait = nextRead; nextRead = null;
            if (wait) {wait.started = true; await wait.promise;}
            const older = new URL(request.url()).searchParams.has("cursor");
            if (older) durableOlderReads++;
            await fulfill({threadId: "pi-thread", status: observed, inputDelivery, latestTurnId: observedTurn, model, reasoningEffort: effort, entries: older ? durableOlderEntries : durableTranscriptEntries || [], hasOlder: !older && durableOlderEntries.length > 0, olderCursor: !older && durableOlderEntries.length ? "saved-older-page" : null}).catch(() => {});
            if (wait) wait.finished = true;
            return;
          }
          if (operation === "settings" && route.request().method() === "GET") return fulfill({model,reasoningEffort:effort});
          if (operation === "settings") {
            const body = request.postDataJSON(); settingsWrites.push(body);
            assert.deepEqual(Object.keys(body).sort(), ["model", "reasoningEffort"]);
            if (settingsFailure !== "reject") { model = body.model; effort = body.reasoningEffort; }
            if (settingsFailure) return route.fulfill({status: 503, json: {error: "Fixture settings response unavailable"}});
            return fulfill({model, reasoningEffort: effort});
          }
          if (operation === "models") {
            modelReads++;
            const levels = ["low", "medium", "high", "xhigh", "max"];
            return fulfill(["gpt-6.1-sol", "gpt-6.2-sol", "gpt-6.2-astra"].map(id => ({id, model: id,
              supportedReasoningEfforts: (id === "gpt-6.1-sol" && !expandedCatalog ? ["high"] : levels).map(reasoningEffort => ({reasoningEffort})), defaultReasoningEffort: "high"})));
          }
          if (operation === "message") {
            const body = request.postDataJSON(); sends.push(body);
            if (body.delivery) {
              assert.ok(["steer", "followUp"].includes(body.delivery));
              const id = body.clientUserMessageId;
              if (body.retry) {
                enquiries.push(body);
                assert.ok(nativeInputs.has(id), "enquiry must refer to the original native input");
                const original = nativeInputs.get(id);
                assert.equal(body.delivery, original.delivery); assert.equal(body.message, original.message);
                assert.deepEqual(body.attachmentIds, original.attachmentIds);
              } else {assert.equal(nativeInputs.has(id), false, "one native enqueue per original ID"); nativeInputs.set(id, body);}
              if (consumed.has(id)) return route.fulfill({status: 202, json: {clientUserMessageId: id, turnId: "native-" + id, steered: body.delivery === "steer"}});
              return route.fulfill({status: 409, json: {error: "Message is queued for native delivery.", code: "message_pending", pending: true, clientUserMessageId: id, delivery: body.delivery}});
            }
            const wait = nextSend; nextSend = null;
            if (wait) {wait.started = true; await wait.promise;}
            if (rejectMessage) return route.fulfill({status: 503, headers: {"X-Workspace-Conversation-Scope": scope},
              json: {code: "message_not_sent", notSent: true, ...(rejectMessage === "missing" ? {} : {retryable: false}), error: "The message was not sent."}});
            status = "active";
            return route.fulfill({status: 202, headers: {"X-Workspace-Conversation-Scope": scope}, json: {clientUserMessageId: body.clientUserMessageId, turnId: "accepted"}});
          }
          if (operation === "deliveries" && durable) {
            if (request.method() === "GET") {
              if (changeSelectionAtRead) {deliverySelection = "b".repeat(64); changeSelectionAtRead = false;}
              return fulfill({version:1,scope,canEnqueue:true,selection:deliverySelection,deliveryModes:["steer","followUp"],settings:{model,reasoningEffort:effort,collaborationMode:"default"},entries:[...savedDeliveries.values()].filter(value=>!omitSuccessfulDeliveries||value.state!=="sent")});
            }
            const input = request.postDataJSON(); durableRequests.push(input);
            const previous = savedDeliveries.get(input.clientUserMessageId);
            if (previous) {assert.equal(previous.message,input.message);assert.equal(previous.selection,input.selection);return route.fulfill({status:202,json:previous});}
            if (rejectDelivery || refusedDeliveries.has(input.clientUserMessageId)) {
              rejectDelivery = false; refusedDeliveries.set(input.clientUserMessageId,input);
              return route.fulfill({status:409,json:{error:"Selection changed",code:"delivery_selection_changed",notQueued:true,proof:{version:1,scope,request:input}}});
            }
            const value = {...input,scope,state:"queued",sequence:savedDeliveries.size+1,createdAtMs:Date.now(),updatedAtMs:Date.now()};
            savedDeliveries.set(input.clientUserMessageId,value);
            if (loseDeliveryReply) {loseDeliveryReply=false;return route.abort("failed");}
            return route.fulfill({status:202,json:value});
          }
          if (operation === "deliveries") return route.fulfill({status:501,json:{code:"durable_delivery_unavailable",error:"Durable delivery is unavailable."}});
          if (operation === "queue/reconcile") {assert.equal(request.postData(), "{}"); return fulfill({ok: true});}
          if (sessionRead === "team" && request.method() === "POST") {
            assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
            teamWrites.push(request.postDataJSON());
            return fulfill({disposition: "attempted", outcome: teamWrites.length === 1 ? "pending" : "accepted"});
          }
          if (request.method() !== "GET") {unexpected.push(`${request.method()} ${path}`); return route.fulfill({status: 405, json: {error: "unexpected fixture mutation"}});}
          if (sessionRead === "details") return fulfill({repositoriesHTML: "", artifactsHTML: "", sessionBackend: "pi", conversationScope: scope, conversationInteractive: true, conversationHeld: false, readyMembers: []});
          if (operation === "provider") {
            providerReads++;
            const wait = nextProvider; nextProvider = null;
            if (wait) {wait.started = true; await wait.promise;}
            await fulfill({threadId:"pi-thread",generation:"fixture-generation",providerId:"member-route",providerLabel:"Member route",nativeProviderId:"openai",accountRef:"member-account",observedAt:new Date().toISOString(),
              usage:quotaUnavailable ? {state:"unavailable",reason:"usage_unavailable"} : {state:"available",observedAt:new Date().toISOString(),metrics:{requests:0,keyQuotas:[{limit_type:"tokens",limit_window:"1d",remaining_value:0}]}}}).catch(()=>{});
            if (wait) wait.finished = true;
            return;
          }
          if (operation === "activity") {
            activityReads++;
            const error = activityError, wait = nextActivity; nextActivity = null;
            const snapshot = {threadId: activityThreadId, currentTurnId: activityTurnId, currentState: activityState,
              latestTurnStatus: activityState === "working" ? "inProgress" : "completed",
              workingMs: activityWorkingMs, waitingMs: 10000, idleMs: 20000,
              stateSinceMs: Date.now(), observedAtMs: Date.now(), startedAtMs: Date.now() - 30000,
              ...(activityState === "idle" ? {completedAtMs: completionTime ?? Date.now()} : {}), coverageComplete: true};
            if (wait) {wait.started = true; await wait.promise;}
            if (error) await route.fulfill({status: error, json: {error: "Fixture timing unavailable"}}).catch(() => {});
            else await fulfill(snapshot).catch(() => {});
            if (wait) wait.finished = true;
            return;
          }
          if (operation === "retry/activity") return fulfill({serverNowMs: Date.now(), activity: null});
          if (["pending", "queue"].includes(operation)) return fulfill([]);
          if (sessionRead === "pi-questions") return fulfill({revision: 0, questions: []});
          if (sessionRead === "pi-plan") return fulfill({revision: 0, proposals: [], acceptances: []});
          if (sessionRead === "operation") return fulfill({state: "idle", options: {}});
          if (path === `/uploads/s-${slug}`) return fulfill({files: [file], limits: {chunkBytes: 4194304, fileBytes: 1073741824, promptBytes: 2147483648, files: 50}});
          if (operation === "models" || ["/api/models", "/codex/models"].includes(path)) return fulfill([{id: "gpt-6.2-sol", model: "gpt-6.2-sol", supportedReasoningEfforts: [{reasoningEffort: "high"}], defaultReasoningEffort: "high"}]);
          if (operation === "collaboration-modes" || path === "/api/collaboration-modes") return fulfill([{mode: "default", name: "Default"}]);
          if (sessionRead === "retry-policy") return fulfill({revision: "fixture", capacity: false, cybersecurity: false});
          if (sessionRead === "auto-archive") return fulfill({enabled: false, hold: true, blockers: []});
          if (sessionRead === "progress") return fulfill({available: false});
          if (sessionRead === "attention") return fulfill({version: 1, identity: await page.locator("body").getAttribute("data-session-observation"), rootThread: "", enabled: false, revision: 0, event: null, fresh: true});
          if (sessionRead === "coordination") return fulfill({workspaces: [], reservationHolders: [], jobs: []});
          if (sessionRead === "communication") return fulfill({candidates: [], grants: [], messages: []});
          if (path === "/api/browser-notifications") return fulfill({version: 1, deliveryEpoch: 1, publicKey: "", registered: false, available: false});
          if (path === "/api/codex-limits") {unexpected.push("global limits fallback"); return fulfill({windows: [], canReset: false});}
          if (path === "/api/codex-providers") {unexpected.push("global provider fallback"); return fulfill({providers: [], inherited: true});}
          if (path.startsWith("/static/") || path.startsWith("/codex/assets/") || path === "/fixture/pi-transcript") return route.continue();
          if (path === "/favicon.ico") return route.fulfill({status: 204});
          unexpected.push(path); return route.fulfill({status: 404, json: {error: "unaccounted fixture read"}});
        });
        await page.clock.install();
        await page.goto(baseURL + "/fixture/pi-transcript", {waitUntil: "domcontentloaded"});
        const input = page.locator('#message-form textarea[name="message"]'), send = page.locator("#message-send");
        const receipt = text => page.locator(".message-receipt").filter({has: page.locator("span", {hasText: text})});
        const notice = page.locator("#message-input-status");
        const duration = page.locator("#codex-duration");
        const refreshTiming = () => page.evaluate(() => dispatchEvent(new Event("focus")));
        await expect(send).toBeEnabled(); await expect(send).toHaveText("Send");
        if (process.env.PI_ACTIVITY_ONLY === "1") {
          await page.evaluate(() => {window.fixtureStreamUnavailable=false;for(const source of window.fixtureEvents)source.onopen?.();});
          await page.clock.fastForward(250);
          const label=page.locator("#codex-work-label"), elapsed=page.locator("#codex-work-elapsed"), bar=page.locator("#codex-work");
          const unavailable=async()=>{await expect(label).toHaveText("Activity unavailable");await expect(elapsed).toHaveText("Timing update unavailable");await expect(bar).not.toHaveClass(/waiting/);await expect(page.locator("#codex-work-counts")).toHaveText("");await expect(page.locator("#session-tab-codex")).toHaveAttribute("aria-label",/Activity update unavailable/);};
          const readThread=async()=>{const n=reads;await refresh();await page.clock.fastForward(250);await expect.poll(()=>reads).toBeGreaterThan(n);};
          const readActivity=async()=>{const n=activityReads;await refreshTiming();await expect.poll(()=>activityReads).toBeGreaterThan(n);};
          activityError=0;status="active";await readThread();await readActivity();await expect(label).toHaveText("Working");
          const gateBefore=await send.isEnabled();
          // Completion arrives first: conflict stays unavailable, one dirty read.
          const waitingPage=nextRead=hold();activityState="idle";completionTime=Date.now();await readActivity();await page.clock.fastForward(1);
          await unavailable();await expect.poll(()=>waitingPage.started).toBe(true);const once=reads;
          for(let i=0;i<2;i++){await readActivity();await page.clock.fastForward(250);}
          assert.equal(reads,once,"same completion must not schedule a repeated transcript read");assert.equal(await send.isEnabled(),gateBefore,"display cannot alter send readiness");
          waitingPage.release();await expect.poll(()=>waitingPage.finished).toBe(true);await unavailable();
          status="idle";await readThread();await expect(label).toHaveText("Idle");await expect(elapsed).toContainText("idle");await expect(bar).not.toHaveClass(/waiting/);
          // Transcript completes before an old activity reply: neither arrival wins.
          status="active";activityState="working";await readThread();await readActivity();await expect(label).toHaveText("Working");
          const oldActivity=nextActivity=hold();await readActivity();await expect.poll(()=>oldActivity.started).toBe(true);
          status="idle";await readThread();oldActivity.release();await expect.poll(()=>oldActivity.finished).toBe(true);await unavailable();
          activityState="idle";await readActivity();await expect(label).toHaveText("Idle");
          // A different/new turn cannot be hidden by an old completion.
          status="active";transcriptTurnId="turn-2";await readThread();await unavailable();const mismatchReads=reads;await readActivity();await page.clock.fastForward(250);assert.equal(reads,mismatchReads);
          activityState="working";activityTurnId="turn-2";await readActivity();await expect(label).toHaveText("Working");
          // Exact ID does not prove completion won over a still-busy transcript.
          activityState="idle";completionTime=Date.now();await readActivity();await unavailable();
          status="idle";await readThread();await expect(label).toHaveText("Idle");
          // Freshness includes time spent waiting for this response.
          const expired=nextActivity=hold();await readActivity();await expect.poll(()=>expired.started).toBe(true);await page.clock.fastForward(10001);expired.release();await expect.poll(()=>expired.finished).toBe(true);await unavailable();
          await readActivity();await expect(label).toHaveText("Idle");
          activityError=503;await readActivity();await unavailable();activityError=0;await readActivity();await expect(label).toHaveText("Idle");
          failReads=true;await readThread();await unavailable();await readActivity();await unavailable();failReads=false;await page.clock.fastForward(1100);await readThread();await expect(label).toHaveText("Idle");
          activityThreadId="foreign-thread";await readActivity();await unavailable();activityThreadId="pi-thread";await readActivity();await expect(label).toHaveText("Idle");
          activityTurnId="";transcriptTurnId="";await readThread();await readActivity();await expect(label).toHaveText("Idle");
          // Hidden time and a held replacement read never extend the last display.
          const retained=await page.evaluate(()=>{
            const values=["codex-work-label","codex-work-counts","codex-work-elapsed","codex-duration"].map(id=>document.getElementById(id).textContent);
            Object.defineProperty(document,"hidden",{configurable:true,value:true});document.dispatchEvent(new Event("visibilitychange"));return values;
          });
          const sameDisplay=async()=>assert.deepEqual(await page.evaluate(()=>["codex-work-label","codex-work-counts","codex-work-elapsed","codex-duration"].map(id=>document.getElementById(id).textContent)),retained);
          const resumedActivity=nextActivity=hold();await page.evaluate(()=>{Object.defineProperty(document,"hidden",{configurable:true,value:false});document.dispatchEvent(new Event("visibilitychange"));});await expect.poll(()=>resumedActivity.started).toBe(true);await sameDisplay();
          await expect(bar).toHaveAttribute("aria-busy","true");await expect(label).toHaveAttribute("title","Refreshing activity…");
          await page.clock.fastForward(1500);await sameDisplay();
          resumedActivity.release();await expect.poll(()=>resumedActivity.finished).toBe(true);await expect(label).toHaveText("Idle");
          activityError=503;await readActivity();await unavailable();activityError=0;
          const failedRetry=nextActivity=hold();await readActivity();await expect.poll(()=>failedRetry.started).toBe(true);await unavailable();
          failedRetry.release();await expect.poll(()=>failedRetry.finished).toBe(true);await expect(label).toHaveText("Idle");
          assert.deepEqual(sends,[]);assert.deepEqual(settingsWrites,[]);assert.deepEqual(teamWrites,[]);assert.deepEqual(errors,[]);assert.deepEqual(unexpected,[]);
          console.log("Independent activity/transcript order, retained refresh display, failures, freshness and execution-guard browser checks passed");
          continue;
        }
        if (durable) {
          // Actual app/shared modules bind from local scope even while native
          // transcript proof is unavailable. Only this HTTP boundary is faked.
          await input.fill("saved without a transcript"); await send.click();
          await expect(input).toHaveValue(""); assert.equal(durableRequests.length,1); assert.equal(sends.length,0);
          const original = durableRequests[0]; assert.equal(original.delivery,"steer");
          const deliveryPanel=page.locator('[aria-label="Saved message delivery"]');
          const originalRow=deliveryPanel.locator(`[data-client-user-message-id="${original.clientUserMessageId}"]`);
          await expect(originalRow).toHaveAttribute("data-delivery-state","queued");
          await expect(originalRow.locator(".codex-delivery-state")).toHaveText("Queued");
          await expect(page.locator("#message-submission-status")).toBeHidden();
          await expect(page.locator("#message-submission-status")).toHaveText("");
          const queued=savedDeliveries.get(original.clientUserMessageId);
          savedDeliveries.set(original.clientUserMessageId,{...queued,state:"sent",updatedAtMs:Date.now(),receipt:{clientUserMessageId:original.clientUserMessageId,turnId:"accepted-"+original.clientUserMessageId}});
          await page.clock.fastForward(2100);
          await expect(originalRow).toHaveCount(0);
          await expect(page.locator("#message-submission-status")).toBeHidden();
          await expect(page.locator("#message-submission-status")).toHaveText("");
          // Both successes predate the newest page. An older server still
          // includes them, so the shared client must hide them on a fresh mount.
          const secondID="33333333-3333-4333-8333-333333333333";
          savedDeliveries.set(secondID,{...savedDeliveries.get(original.clientUserMessageId),clientUserMessageId:secondID,sequence:2,receipt:{clientUserMessageId:secondID,turnId:"accepted-"+secondID}});
          durableOlderEntries=[original.clientUserMessageId,secondID].map(id=>({kind:"userMessage",itemId:"accepted-"+id,turnId:"accepted-"+id,clientUserMessageId:id,text:original.message}));
          durableTranscriptEntries=[{kind:"agentMessage",itemId:"recent",turnId:"recent",text:"A newer transcript page"}];
          const secondRow=deliveryPanel.locator(`[data-client-user-message-id="${secondID}"]`);
          for(const currentServer of [false,true]){
            omitSuccessfulDeliveries=currentServer;
            const beforeOlder=durableOlderReads;
            await page.reload({waitUntil:"domcontentloaded"});await expect(send).toBeEnabled();
            await expect(page.locator("#transcript")).toContainText("A newer transcript page");
            await expect(originalRow).toHaveCount(0);await expect(secondRow).toHaveCount(0);assert.equal(durableOlderReads,beforeOlder,"fresh mount cannot fetch old history to hide successes");
            await page.locator("#transcript").evaluate(element=>{element.scrollTop=0;element.dispatchEvent(new WheelEvent("wheel",{deltaY:-100,bubbles:true}));});
            await expect.poll(()=>durableOlderReads).toBe(beforeOlder+1);
            await expect(page.locator("#transcript")).toContainText(original.message);
            await expect(originalRow).toHaveCount(0);await expect(secondRow).toHaveCount(0);assert.equal(durableRequests.length,1);
          }
          await input.fill("keep this draft"); changeSelectionAtRead=true; await send.click();
          await expect(input).toHaveValue("keep this draft"); await expect(page.locator("#message-submission-status")).toContainText("changed"); assert.equal(durableRequests.length,1);
          // An explicit page reset confirms the new selection; retain this
          // fixture draft explicitly while checking the fresh mounted baseline.
          await page.reload({waitUntil:"domcontentloaded"}); await expect(send).toBeEnabled(); await input.fill("keep this draft");
          rejectDelivery=true; await send.click(); await expect(input).toHaveValue("keep this draft"); assert.equal(durableRequests.length,2);
          const rejectedID=durableRequests[1].clientUserMessageId;
          await send.click(); await expect(input).toHaveValue(""); assert.equal(durableRequests.length,3); assert.notEqual(durableRequests[2].clientUserMessageId,rejectedID);
          loseDeliveryReply=true; await input.fill("lost response keeps original"); await send.click();
          await expect(input).toHaveValue("lost response keeps original"); await expect.poll(()=>durableRequests.length).toBe(4);
          await send.click(); await expect(input).toHaveValue(""); assert.equal(durableRequests.length,5); assert.deepEqual(durableRequests[3],durableRequests[4]);
          const uncertainID=durableRequests[2].clientUserMessageId;
          savedDeliveries.set(uncertainID,{...savedDeliveries.get(uncertainID),state:"unknown",updatedAtMs:Date.now()}); await page.clock.fastForward(2100);
          const uncertainRow=deliveryPanel.locator(`[data-client-user-message-id="${uncertainID}"]`);
          await expect(uncertainRow).toHaveAttribute("data-delivery-state","unknown");
          await expect(uncertainRow.locator(".codex-delivery-state")).toHaveText("Unconfirmed");
          await expect(originalRow).toHaveCount(0);await expect(secondRow).toHaveCount(0);
          failReads = false; await refresh(); await page.clock.fastForward(31000);
          await expect(originalRow).toHaveCount(0);
          await expect(uncertainRow).toHaveAttribute("data-delivery-state","unknown");
          await expect(send).toBeEnabled(); assert.equal(savedDeliveries.get(original.clientUserMessageId).state,"sent");
          await page.reload({waitUntil:"domcontentloaded"}); await expect(send).toBeEnabled();
          await expect(originalRow).toHaveCount(0); await expect(uncertainRow.locator(".codex-delivery-state")).toHaveText("Unconfirmed");
          assert.equal(durableRequests.length,5); assert.equal(sends.length,0); assert.deepEqual(errors,[]); assert.deepEqual(unexpected,[]);
          console.log("Durable composer original recovery, old-history successful statuses absent on reload/scroll and unknown controls preserved");
          continue;
        }
        // The real sync publishes reconnecting AFTER applying these idle reads.
        await expect.poll(() => reads).toBeGreaterThan(1);
        await expect(send).toHaveText("Send"); await expect(notice).toBeHidden();
        await expect(page.locator(".message-receipt")).toHaveCount(0);
        if (process.env.PI_MODELS_ONLY !== "1") {
        const limitsPanel = page.locator("#codex-limits-panel");
        await expect(limitsPanel.locator("[data-limits-provider]")).toHaveText("Member route");
        await expect(limitsPanel).toContainText("Account: member-account");
        await limitsPanel.locator("[data-limits-details]").click();
        await expect(page.locator("#codex-limits-dialog [data-account-limits]")).toContainText("0 of Not reported remaining");
        await expect(page.locator("#codex-limits-dialog [data-provider-controls]")).toBeHidden();
        await expect(page.locator("#codex-limits-dialog [data-account-limits]")).toContainText("Reported requests: 0");
        await page.locator("[data-limits-close]").click();
        quotaUnavailable = true;
        const beforeQuota = providerReads; await page.clock.fastForward(61000);
        await expect.poll(() => providerReads).toBeGreaterThan(beforeQuota);
        await expect(limitsPanel).toContainText("Usage is unavailable for this account.");
        await expect(limitsPanel).toContainText("Account: member-account");
        const delayedProvider = nextProvider = hold();
        await page.clock.fastForward(61000); await expect.poll(() => delayedProvider.started).toBe(true);
        await page.clock.fastForward(10001);
        await expect(limitsPanel.locator("[data-limits-provider]")).toHaveText("Member route");
        delayedProvider.release(); await expect.poll(() => delayedProvider.finished).toBe(true);
        assert.deepEqual(unexpected, []); assert.deepEqual(errors, []);
        if (process.env.PI_PROVIDER_ONLY === "1") continue;
        const timingElapsed = page.locator("#codex-work-elapsed");
        await expect(duration).toHaveText("Timing unavailable");
        activityError = 503;
        const beforeTimingError = activityReads; await refreshTiming();
        await expect.poll(() => activityReads).toBeGreaterThan(beforeTimingError);
        await expect(duration).toHaveText("Timing unavailable");
        activityError = 0;
        const deadlineRead = nextActivity = hold(); await refreshTiming();
        await expect.poll(() => deadlineRead.started).toBe(true);
        activityError = 503;
        await page.clock.fastForward(10001);
        await expect(duration).toHaveText("Timing unavailable");
        deadlineRead.release(); await expect.poll(() => deadlineRead.finished).toBe(true);
        await expect(duration).toHaveText("Timing unavailable");
        activityError = 0; status = "active";
        await refresh(); await refreshTiming();
        await expect(duration).toContainText("Working 30s · Waiting 10s · Idle 20s");
        await expect(page.locator("#codex-work-label")).toHaveAttribute("aria-label", "Pi is working");
        await expect(page.locator("#session-tab-codex")).toHaveAttribute("aria-label", "Pi is working");
        const advancingRead = nextActivity = hold(); await refreshTiming();
        await expect.poll(() => advancingRead.started).toBe(true);
        await page.clock.fastForward(5000);
        await expect(duration).toContainText("Working 35s");
        advancingRead.release(); await expect.poll(() => advancingRead.finished).toBe(true);
        status = "idle"; activityState = "idle"; await refresh(); await refreshTiming();
        await expect(duration).toContainText("Working 30s · Waiting 10s · Idle 20s");
        await expect(page.locator("#codex-work-label")).toHaveText("Idle");
        const idleRead = nextActivity = hold(); await refreshTiming();
        await expect.poll(() => idleRead.started).toBe(true);
        await page.clock.fastForward(3000);
        await expect(duration).toContainText("Idle 23s");
        idleRead.release(); await expect.poll(() => idleRead.finished).toBe(true);
        activityError = 503; await refreshTiming();
        await expect(duration).toContainText("Update unavailable");
        await expect(timingElapsed).toHaveText("Timing update unavailable");
        activityError = 0; await refreshTiming();
        await expect(duration).not.toContainText("Update unavailable");
        }
        const summary = page.locator("#codex-settings-summary"), settings = page.locator("#codex-settings-dialog");
        const openSettings = () => page.getByRole("button", {name: "Edit Pi settings", exact: true}).click();
        const settingsSave = page.locator("#codex-settings-save");
        await expect(summary).toHaveText("gpt-6.1-sol · high");
        const beforeInitialSettings = modelReads;
        await openSettings(); await expect(settings).toBeVisible();
        // The Add form may independently preload the same scoped catalog.
        await expect.poll(() => modelReads).toBeGreaterThan(beforeInitialSettings);
        await expect(page.locator("#codex-model")).toHaveValue("gpt-6.1-sol");
        await expect(page.locator("#codex-effort")).toHaveValue("high");
        await expect(page.locator("#codex-model option")).toHaveCount(3);
        await expect(page.locator("#codex-effort option")).toHaveCount(1);
        await expect(settingsSave).toBeDisabled();
        for (const id of ["gpt-6.2-sol", "gpt-6.2-astra"]) {
          await page.locator("#codex-model").selectOption(id);
          assert.deepEqual(await page.locator("#codex-effort option").evaluateAll(options => options.map(option => option.value)), ["low", "medium", "high", "xhigh", "max"]);
          await expect(page.locator('#codex-effort option[value="ultra"]')).toHaveCount(0);
        }
        await page.locator("#codex-model").selectOption("gpt-6.2-astra");
        await expect(page.locator("#codex-effort")).toHaveValue("high");
        for (const level of ["low", "medium", "high", "xhigh", "max"]) {
          await page.locator("#codex-effort").selectOption(level);
          await expect(page.locator("#codex-effort")).toHaveValue(level);
        }
        await page.locator("#codex-effort").selectOption("medium");
        await expect(page.locator("#codex-effort")).toHaveValue("medium");
        assert.equal(settingsWrites.length, 0, "opening and editing a draft never configures");
        await page.locator("#codex-settings-close").click();
        await expect(summary).toHaveText("gpt-6.1-sol · high");
        const beforeReopenSettings = modelReads;
        await openSettings(); await expect.poll(() => modelReads).toBeGreaterThan(beforeReopenSettings);
        await expect(page.locator("#codex-model")).toHaveValue("gpt-6.1-sol");
        await page.locator("#codex-model").selectOption("gpt-6.2-astra");
        await page.locator("#codex-effort").selectOption("medium");
        await expect(settingsSave).toBeEnabled(); await settingsSave.click();
        await expect(settings).not.toBeVisible(); await expect(summary).toHaveText("gpt-6.2-astra · medium");
        assert.deepEqual(settingsWrites, [{model: "gpt-6.2-astra", reasoningEffort: "medium"}]);
        await page.reload(); await expect(send).toBeEnabled(); await expect(summary).toHaveText("gpt-6.2-astra · medium");
        assert.equal(settingsWrites.length, 1, "reload only observes actual settings");
        settingsFailure = "reject";
        await openSettings(); await page.locator("#codex-model").selectOption("gpt-6.2-sol");
        await expect(settingsSave).toBeEnabled(); await settingsSave.click();
        await expect(page.locator("#codex-settings-status")).toContainText("could not be confirmed");
        await expect(settings).toBeVisible(); await expect(summary).toHaveText("gpt-6.2-astra · medium");
        await expect(page.locator("#codex-model")).toHaveValue("gpt-6.2-sol");
        await page.locator("#codex-settings-close").click();
        settingsFailure = "lost";
        await openSettings(); await page.locator("#codex-model").selectOption("gpt-6.2-sol");
        await page.locator("#codex-effort").selectOption("high");
        await expect(settingsSave).toBeEnabled(); await settingsSave.click();
        await expect(settings).not.toBeVisible(); await expect(summary).toHaveText("gpt-6.2-sol · high");
        assert.equal(settingsWrites.length, 3, "lost success uses a read, no Configure retry");
        model = "retained-unsupported-model"; effort = "retained-unsupported-effort"; await refresh();
        await expect(summary).toHaveText("retained-unsupported-model · retained-unsupported-effort");
        await openSettings(); await expect(settingsSave).toBeDisabled();
        await expect(page.locator("#codex-model")).toHaveValue(model);
        await expect(page.locator("#codex-effort")).toHaveValue(effort);
        await page.locator("#codex-settings-close").click();
        assert.equal(settingsWrites.length, 3, "unsupported actual settings never become catalog defaults");
        model = "gpt-6.2-sol"; effort = "high"; await refresh();
        settingsFailure = false; status = "active"; await refresh();
        await openSettings(); await expect(settingsSave).toBeDisabled();
        await expect(summary).toHaveText("gpt-6.2-sol · high"); await page.locator("#codex-settings-close").click();
        expandedCatalog = true; status = "idle"; await refresh();
        await openSettings();
        await page.locator("#codex-model").selectOption("gpt-6.1-sol");
        assert.deepEqual(await page.locator("#codex-effort option").evaluateAll(options => options.map(option => option.value)), ["low", "medium", "high", "xhigh", "max"]);
        await expect(page.locator('#codex-effort option[value="ultra"]')).toHaveCount(0);
        const writesBeforeExpandedDraft = settingsWrites.length;
        await page.locator("#codex-effort").selectOption("max");
        await page.locator("#codex-settings-close").click();
        assert.equal(settingsWrites.length, writesBeforeExpandedDraft, "expanded catalog never saves a draft");
        await expect(summary).toHaveText("gpt-6.2-sol · high");
        assert.deepEqual(unexpected, []); assert.deepEqual(errors, []);
        if (process.env.PI_MODELS_ONLY === "1") continue;

        status = "idle"; await refresh(); await expect(send).toBeEnabled();
        // A real picker change rerenders the existing ready file via onChange.
        await page.locator('#message-upload-controls input[type="file"]').setInputFiles([]);
        await expect(send).toHaveText("Send"); await expect(notice).toBeHidden();
        status = "active";
        await page.evaluate(() => {window.fixtureStreamUnavailable = false; sessionStorage.setItem("pi-fixture-stream-tested", "1"); window.dispatchEvent(new Event("online"));});
        await expect(send).toBeEnabled(); await expect(send).toHaveText("Send");
        await expect(page.locator("#message-queue")).toBeHidden();
        await expect.poll(() => reads).toBeGreaterThan(2);
        await input.fill("first Pi FIFO"); await send.click();
        await input.fill("second Pi FIFO"); await send.click();
        assert.equal(await input.inputValue(), "", JSON.stringify({errors, unexpected, notice: await page.locator("#message-submission-status").textContent()}));
        await expect(receipt("first Pi FIFO")).toContainText("Waiting to send");
        assert.equal(sends.length, 0);
        const storedOrder = await page.evaluate(() => {
          const key = Object.keys(sessionStorage).find(key => key.startsWith("workspace-portal.message-dispatch."));
          return JSON.parse(sessionStorage.getItem(key)).entries;
        });
        assert.equal(storedOrder.length, 2);
        assert.deepEqual(storedOrder[0].attachmentIds, [file.id]);
        assert.deepEqual(storedOrder[1].attachmentIds, []);
        status = "idle";
        await page.reload();
        await expect(receipt("first Pi FIFO")).toContainText("Waiting to send");
        await expect(send).toHaveText("Send");
        assert.equal(sends.length, 0, "restored FIFO remains paused at idle");
        const resumeFirst = receipt("first Pi FIFO").getByRole("button", {name: "Resume sending", exact: true});
        failReads = true; await refresh(); await expect(resumeFirst).toBeDisabled(); await expect(notice).toBeHidden();
        failReads = false; await refresh(); await expect(resumeFirst).toBeEnabled();
        const beforeSendRead = nextRead = hold(), firstSend = nextSend = hold();
        await refresh(); await expect.poll(() => beforeSendRead.started).toBe(true);
        await receipt("first Pi FIFO").getByRole("button", {name: "Resume sending", exact: true}).click();
        await expect.poll(() => sends.length).toBe(1);
        assert.equal(sends[0].clientUserMessageId, storedOrder[0].id);
        assert.deepEqual(sends[0].attachmentIds, [file.id]);
        beforeSendRead.release(); await expect.poll(() => beforeSendRead.finished).toBe(true);
        await expect(send).toHaveText("Send");
        const inFlightRead = nextRead = hold();
        await refresh(); await expect.poll(() => inFlightRead.started).toBe(true);
        firstSend.release(); await expect(receipt("first Pi FIFO")).toContainText("Sent");
        const settledReads = reads;
        inFlightRead.release();
        await expect.poll(() => reads).toBeGreaterThan(settledReads);
        await expect(receipt("second Pi FIFO")).toContainText("Waiting to send");
        await expect(send).toHaveText("Send");
        assert.equal(sends.length, 1, "settlement cannot dispatch second FIFO using first idle");
        status = "idle"; await refresh();
        await expect.poll(() => sends.length).toBe(2);
        assert.equal(sends[1].clientUserMessageId, storedOrder[1].id);
        status = "idle"; rejectMessage = true;
        // A synthetic Ready draft exercises the ordinary file capture, without live uploads.
        await page.evaluate(({draftKey, file}) => localStorage.setItem(draftKey, JSON.stringify([file])), {draftKey, file});
        await page.reload();
        await expect(send).toHaveText("Send");
        await input.fill("Pi terminal refusal"); await send.click();
        await expect(receipt("Pi terminal refusal")).toContainText("Pi did not accept this message");
        const terminalID = sends.at(-1).clientUserMessageId;
        const terminalKey = `workspace-portal.send-attempt.${slug}.pi.${encodeURIComponent(scope)}.pi-thread.${terminalID}`;
        const terminalRecord = await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), terminalKey);
        assert.deepEqual(sends.at(-1).attachmentIds, [file.id]);
        await expect(receipt("Pi terminal refusal").getByRole("button", {name: "Retry original", exact: true})).toHaveCount(0);
        await page.reload();
        await expect(receipt("Pi terminal refusal")).toContainText("Pi did not accept this message");
        assert.equal(sends.length, 3, "terminal reload has no automatic retry");
        await page.evaluate(({draftKey, file}) => localStorage.setItem(draftKey, JSON.stringify([file])), {draftKey, file});
        await page.reload(); await expect(send).toHaveText("Send");
        await input.fill("Pi terminal refusal"); await send.click();
        assert.equal(sends.length, 3, "ordinary matching draft cannot replace terminal identity");
        rejectMessage = false;
        await receipt("Pi terminal refusal").getByRole("button", {name: "Send as new message", exact: true}).click();
        await expect.poll(() => sends.length).toBe(4);
        assert.notEqual(sends[3].clientUserMessageId, terminalID); assert.equal(sends[3].message, "Pi terminal refusal");
        assert.deepEqual(sends[3].attachmentIds, [file.id]);
        status = "idle"; rejectMessage = "missing"; await refresh();
        await expect(send).toHaveText("Send");
        await input.fill("Pi missing refusal metadata"); await send.click();
        await expect(receipt("Pi missing refusal metadata")).toContainText("Not sent.");
        await expect(receipt("Pi missing refusal metadata").getByRole("button", {name: "Retry original", exact: true})).toBeVisible();
        await expect(receipt("Pi missing refusal metadata").getByRole("button", {name: "Send as new message", exact: true})).toHaveCount(0);
        const historicalID = sends.at(-1).clientUserMessageId;
        await page.evaluate(({slug, scope, historicalID}) => {
          const key = `workspace-portal.send-attempt.${slug}.pi.${encodeURIComponent(scope)}.pi-thread.${historicalID}`;
          const saved = JSON.parse(sessionStorage.getItem(key));
          sessionStorage.setItem(key, JSON.stringify({...saved, retryable: false}));
          // Retained receipts can predate the FIFO. Keep the original identity.
          const order = Object.keys(sessionStorage).find(key => key.startsWith("workspace-portal.message-dispatch."));
          sessionStorage.setItem(order, JSON.stringify({schema: 1, entries: []}));
        }, {slug, scope, historicalID});
        await page.reload(); await expect(send).toHaveText("Send");
        await expect(receipt("Pi missing refusal metadata").getByRole("button", {name: "Retry original", exact: true})).toBeEnabled();
        assert.equal(sends.length, 5, "historical unmarked false never automatically reconciles");
        rejectMessage = true;
        await receipt("Pi missing refusal metadata").getByRole("button", {name: "Retry original", exact: true}).click();
        await expect(receipt("Pi missing refusal metadata")).toContainText("Pi did not accept this message");
        assert.equal(sends.length, 6); assert.equal(sends[5].clientUserMessageId, historicalID);
        // Restore the explicit-false legacy scoped receipt, without a FIFO record.
        status = "idle";
        await page.evaluate(({terminalKey, terminalRecord}) => {
          sessionStorage.setItem(terminalKey, JSON.stringify({...terminalRecord, state: "unsent", retryable: false}));
        }, {terminalKey, terminalRecord});
        await page.reload();
        await expect(receipt("Pi terminal refusal").filter({has: page.getByRole("button", {name: "Send as new message", exact: true})})).toHaveCount(1);
        assert.equal(sends.length, 6, "marked reload never automatically retries");
        // Native Pending releases only the HTTP barrier; a steer passes followUp.
        inputDelivery = true; status = "active"; rejectMessage = false;
        await page.evaluate(() => {sessionStorage.clear(); localStorage.clear();});
        await page.reload();
        await expect(send).toHaveText("Steer now");
        const queue = page.locator("#message-queue"); await expect(queue).toHaveText("Queue next"); await expect(queue).toBeVisible();
        await input.fill("Identical native input"); await queue.click();
        await expect.poll(() => nativeInputs.size).toBe(1);
        const followUp = [...nativeInputs.values()][0];
        assert.equal(followUp.delivery, "followUp"); assert.deepEqual(followUp.attachmentIds, [file.id]);
        const nativeCard = receipt("Identical native input");
        await openSettings(); await expect(settingsSave).toBeDisabled(); await page.locator("#codex-settings-close").click();
        await expect(nativeCard).toContainText("Follow-up queued"); await expect(nativeCard).not.toContainText("Sent");
        await expect(nativeCard.getByRole("button", {name: "Check delivery", exact: true})).toHaveCount(0);
        await expect(nativeCard.getByRole("button", {name: "Drop message", exact: true})).toHaveCount(0);
        await expect(nativeCard.locator("textarea")).toHaveCount(0);
        await expect(notice).toBeHidden();
        await page.evaluate(({draftKey, file}) => localStorage.setItem(draftKey, JSON.stringify([file])), {draftKey, file});
        await page.reload(); await expect(send).toHaveText("Steer now");
        assert.equal(nativeInputs.size, 1, "reload never enqueues a saved Pending again");
        await input.fill("Identical native input"); await send.click();
        await expect.poll(() => nativeInputs.size).toBe(2);
        const steer = [...nativeInputs.values()][1];
        assert.equal(steer.delivery, "steer"); assert.notEqual(steer.clientUserMessageId, followUp.clientUserMessageId);
        assert.deepEqual(steer.attachmentIds, [file.id]);
        // Queued cards show status only; background checks consume steer first.
        const cards = page.locator('.message-receipt[data-receipt-state="pending"]');
        await expect(cards).toHaveCount(2);
        await expect(cards.getByRole("button", {name: "Check delivery", exact: true})).toHaveCount(0);
        assert.equal(nativeInputs.size, 2, "displaying Pending never enqueues another input");
        consumed.add(steer.clientUserMessageId); await refresh();
        await expect(page.locator('.message-receipt[data-receipt-state="accepted"]')).toHaveCount(1, {timeout: 10000});
        await expect(page.locator('.message-receipt[data-receipt-state="pending"]')).toHaveCount(1);
        assert.ok(enquiries.some(body => body.clientUserMessageId === steer.clientUserMessageId));
        consumed.add(followUp.clientUserMessageId); await refresh();
        await expect(page.locator('.message-receipt[data-receipt-state="accepted"]')).toHaveCount(2, {timeout: 10000});
        await page.reload(); await expect(send).toHaveText("Steer now");
        assert.equal(nativeInputs.size, 2); await expect(notice).toBeHidden();
        await page.locator('[data-session-tab="team"]').click();
        const teamForm = page.locator('[data-direct-team-form][data-action="assign"]');
        await expect(teamForm).toHaveCount(0);
        assert.equal(teamWrites.length, 0, "Team navigation never sends an assignment");
        await page.locator('[data-session-tab="codex"]').click();
        // A response from the old page cannot authorize a changed scope.
        const oldPageRead = nextRead = hold(); await refresh(); await expect.poll(() => oldPageRead.started).toBe(true);
        activityWorkingMs = 999000;
        const oldActivity = nextActivity = hold(); await refreshTiming(); await expect.poll(() => oldActivity.started).toBe(true);
        await page.evaluate(() => {document.body.dataset.conversationScope = "pi-workflow-v1:" + "b".repeat(64);});
        oldPageRead.release(); await expect(notice).toBeHidden();
        oldActivity.release(); await expect.poll(() => oldActivity.finished).toBe(true);
        await expect(duration).not.toContainText("16m 39s");
        assert.equal(nativeInputs.size, 2, "stale-scope idle cannot dispatch");
        assert.deepEqual(errors, []);
        assert.deepEqual(unexpected, []);
        continue;
      }
      const sends=[], lookups=[], errors=[];
      let releaseAssets;
      await page.route("**/codex/assets/conversation.js*", async route=>{
        await new Promise(resolve=>{releaseAssets=resolve;});
        return route.continue();
      });
      let originalID,releaseSafe;
      const safeIDs=[];
      const unknownReply = {error:"Message delivery could not be confirmed.",code:"message_delivery_unknown",notSent:false};
      const readyRow = {kind:"agentMessage",itemId:"ready",text:"History fixture ready"};
      const lookupPath = "/codex/conversations/example/message";
      const replyToMessage=async route=>{
        const request=route.request(), body=request.postDataJSON();
        assert.equal(request.method(),"POST");
        const condition=request.headers()["x-workspace-worker-condition"];
        if (new URL(request.url()).pathname===lookupPath) {
          const owner=await page.locator("body").getAttribute("data-session-observation");
          assert.match(owner,/^[a-f0-9]{64}$/);
          assert.equal(condition,owner+"/thread-1");
          assert.deepEqual(body,{...sends.find(send=>send.clientUserMessageId===body.clientUserMessageId),retry:true});
          lookups.push(body);
          return route.fulfill({status:409,json:unknownReply});
        }
        assert.equal(condition,undefined);
        sends.push(body);
        if (body.message==="Retry known unsent") {
          safeIDs.push(body.clientUserMessageId);
          if (safeIDs.length===1) return route.fulfill({status:503,json:{
            code:"message_not_sent",notSent:true,retryable:true,error:"The message was not sent."
          }});
          await new Promise(resolve=>{releaseSafe=resolve;});
          return route.fulfill({status:202,json:{clientUserMessageId:body.clientUserMessageId,turnId:"accepted"}}).catch(()=>{});
        }
        if (body.message==="Terminal known unsent") return route.fulfill({status:503,json:{
          code:"message_not_sent",notSent:true,retryable:false,error:"The message was not sent."
        }});
        if (!originalID) originalID=body.clientUserMessageId;
        if (body.clientUserMessageId===originalID) return route.fulfill({status:409,json:unknownReply});
        return route.fulfill({status:202,json:{clientUserMessageId:body.clientUserMessageId,turnId:"accepted"}});
      };
      await page.route(url=>url.pathname===lookupPath,replyToMessage);
      page.on("pageerror", error=>errors.push(error.message));
      await page.addInitScript(()=>{
        window.EventSource=class {constructor() {queueMicrotask(()=>this.onopen?.());} addEventListener() {} close() {}};
      });
      await page.route("**/api/sessions/example/**", async route=>{
        const operation=new URL(route.request().url()).pathname.split("/").at(-1);
        if (["thread","page"].includes(operation)) return route.fulfill({json:{threadId:"thread-1",status:"idle",latestTurnId:"turn-1",model:"model-1",reasoningEffort:"low",collaborationMode:"default",entries:[readyRow],hasOlder:false}});
        if (["pending","queue"].includes(operation)) return route.fulfill({json:[]});
        if (operation==="message") return replyToMessage(route);
        if (operation==="reconcile") return route.fulfill({json:{ok:true}});
        if (operation==="details") return route.fulfill({json:{readyMembers:[],interactive:true,recovery:{state:"active"},repositoriesHTML:"",teamHTML:""}});
        if (operation==="activity") return route.fulfill({json:{currentState:"idle",workingMs:0,waitingMs:0,coverageComplete:true}});
        return route.continue();
      });
      await page.goto(baseURL+"/example/#codex",{waitUntil:"domcontentloaded"});
      await expect.poll(()=>Boolean(releaseAssets)).toBe(true);
      await expect(page.locator("#message-send")).toBeDisabled();
      releaseAssets();
      await page.unroute("**/codex/assets/conversation.js*");
      await expect(page.locator("#message-send")).toBeEnabled();
      const input=page.locator('#message-form textarea[name="message"]');
      const banner=page.locator("#message-submission-status");
      const receipt=text=>page.locator(".message-receipt").filter({has:page.locator("span",{hasText:text})});
      const original=receipt("Unconfirmed original");
      const copy=original.getByRole("button",{name:"Send another copy…",exact:true});
      await expect(page.locator("#transcript")).toContainText(readyRow.text);
      await input.fill("Unconfirmed original");
      await page.locator("#message-send").click();
      await expect.poll(()=>lookups.length).toBe(1);
      await expect(original).toHaveAttribute("data-receipt-state","unknown");
      await expect(original).toContainText("Outcome unknown.");
      await expect(copy).toBeEnabled();
      await expect(banner).toBeHidden();
      assert.equal(sends.length,1,"a guarded miss must not issue another Send");
      await input.fill("Reworded successful message");
      await page.locator("#message-send").click();
      await expect(receipt("Reworded successful message")).toContainText("Waiting to send");
      await expect(banner).toBeHidden();
      assert.equal(sends.length,1,"reworded intent waits behind the unknown head");
      assert.equal(lookups.length,1,"ordinary refresh must not repeat the lookup");
      await expect(original).toContainText("Outcome unknown.");

      await input.fill("Keep this newer draft");
      page.once("dialog", dialog=>{
        assert(dialog.message().includes("original message may still arrive"));
        void dialog.accept();
      });
      await copy.click();
      await expect.poll(()=>sends.length).toBe(4);
      assert.deepEqual(sends[1],{...sends[0],retry:true});
      assert.equal(sends[2].retry,false);
      assert.equal(sends[3].retry,false);
      assert.notEqual(sends[2].clientUserMessageId,originalID);
      assert.equal(sends[2].message,"Unconfirmed original");
      await expect(banner).toBeHidden();
      await expect(input).toHaveValue("Keep this newer draft");
      const replacementID=sends[2].clientUserMessageId;
      assert.equal(sends[3].message,"Reworded successful message");
      assert.equal(await page.evaluate(id=>JSON.parse(sessionStorage.getItem(`workspace-portal.send-attempt.example.thread-1.${id}`)).replacementId,originalID),replacementID);
      await page.reload();
      await expect(page.locator("#transcript")).toContainText(readyRow.text);
      await expect(page.getByRole("button",{name:"Send another copy…",exact:true})).toHaveCount(0);
      await expect(page.locator("#message-receipts")).toContainText("Another copy requested");
      assert.equal(sends.length,4,"reload must not send another copy");

      await input.fill("Retry known unsent");
      await page.locator("#message-send").click();
      const unsent=receipt("Retry known unsent");
      await expect.poll(()=>lookups.filter(body=>body.message==="Retry known unsent").length).toBe(1);
      await expect(unsent).toContainText("Not sent.");
      await expect(unsent.getByRole("button",{name:"Retry original",exact:true})).toBeEnabled();
      assert.equal(safeIDs.length,1,"known unsent recovery must remain lookup-only");
      await input.fill("Retry known unsent");
      await page.locator("#message-send").click();
      await expect.poll(()=>Boolean(releaseSafe)).toBe(true);
      assert.equal(safeIDs[0],safeIDs[1]);
      assert.equal(sends.at(-1).retry,true);
      await expect(unsent).toContainText("Sending…");
      await page.reload();
      await expect(page.locator("#transcript")).toContainText(readyRow.text);
      await expect.poll(()=>lookups.filter(body=>body.message==="Retry known unsent").length).toBe(2);
      await expect(unsent).toContainText("Outcome unknown.");
      releaseSafe();
      assert.equal(sends.length,6,"reload cannot issue the held request again");

      // Resolve the local FIFO hold explicitly before the terminal control.
      page.once("dialog", dialog=>{assert.match(dialog.message(),/may already have received/); void dialog.accept();});
      await unsent.getByRole("button",{name:"Drop message",exact:true}).click();
      await expect(unsent).toHaveCount(0);
      assert.equal(sends.length,6,"dropping the local wait must not resend its original");
      await input.fill("Terminal known unsent");
      await page.locator("#message-send").click();
      const terminal=receipt("Terminal known unsent");
      await expect(terminal).toHaveAttribute("data-receipt-state","unsent");
      await expect(terminal).toContainText("Not sent.");
      await expect(terminal.getByRole("button",{name:"Retry original",exact:true})).toHaveCount(0);
      await expect(terminal.getByRole("button",{name:"Send another copy…",exact:true})).toHaveCount(0);
      assert.equal(lookups.filter(body=>body.message==="Terminal known unsent").length,0);
      assert.equal(sends.length,7);
      assert.deepEqual(errors,[]);
      console.log(engine.name()+": guarded Unknown and known unsent, explicit copy and retry, FIFO and draft, no replay");
    } finally { await browser.close(); }
  }
})().catch(error=>{console.error(error);process.exitCode=1;});
