"use strict";

const assert = require("node:assert/strict");
const {chromium, expect, firefox} = require("@playwright/test");
const baseURL = process.argv[2];
const pendingRow = "#queue-list > li[data-receipt-state]";
const modeLabel = (row, mode) => row.getByText(mode, {exact: true}).and(row.locator(".message-mode"));
const chatMode = (row, mode) => row.locator(".message-footer").getByText(mode, {exact: true});
const item = number => ({
  turnId: "turn-1", itemId: `item-${number}`,
  kind: number === 200 ? "plan" : "agentMessage",
  text: number === 200 ? "A completed implementation plan" : `Message ${number}`,
  turnStatus: "completed",
});
const items = (first, last) => Array.from({length: last - first + 1}, (_, index) => item(first + index));
const driveReceiptChecks = async (page, count, expected) => {
  for (let elapsed = 0; count() < expected && elapsed < 12; elapsed++) await page.clock.runFor(500);
  await expect.poll(count).toBe(expected);
};

async function checkDirectComposer(browser, baseURL, slug) {
  const context = await browser.newContext({ignoreHTTPSErrors: true});
  await context.addInitScript(() => {
    const fetchPage = window.fetch;
    window.fixtureSends = [];
    window.fixtureFrontiers = [];
    window.fetch = async (input, options) => {
      const path = String(input);
      if (path.endsWith("/message")) {
        if (window.fixtureRealSend) {
          window.fixtureRealSend = false;
          return fetchPage(input, options);
        }
        return new Promise((resolve, reject) => {
          const headers = new Headers(options.headers);
          window.fixtureSends.push({body: JSON.parse(options.body), scope: headers.get("X-Workspace-Conversation-Scope"),
            selection: headers.get("X-Workspace-Send-Frontier"), resolve, reject});
        });
      }
      const response = await fetchPage(input, options);
      if (path.endsWith("/thread/page") && response.ok) window.fixtureFrontiers.push(response.headers.get("X-Workspace-Send-Frontier"));
      return response;
    };
  });
  const a = await context.newPage();
  const url = `${baseURL}/${slug}/`;
  await a.goto(baseURL + "/fixture/warm-shared-composer");
  await expect.poll(() => a.evaluate(() => window.fixtureWarmShared === true)).toBe(true);
  const assets = [];
  a.on("request", request => {
    if (new URL(request.url()).pathname === "/codex/assets/conversation.js") assets.push(new URL(request.url()).search);
  });
  await a.goto(url);
  const message = page => page.getByRole("textbox", {name: "Message", exact: true});
  const send = page => page.getByRole("button", {name: "Send", exact: true});
  const check = page => page.getByRole("button", {name: "Check delivery", exact: true});
  const notice = page => page.locator("#message-submission-status");
  const preview = page => page.locator(`${pendingRow}:not([data-receipt-state="accepted"]) span`);
  const sends = page => page.evaluate(() => window.fixtureSends.map(({body, scope, selection}) => ({body, scope, selection})));
  const count = (page, n) => expect.poll(async () => (await sends(page)).length).toBe(n);
  const answer = (page, position, status, result, headers = {}) => page.evaluate(({position, status, result, headers}) => {
    const original = window.fixtureSends[position];
    const inputEvent = status === 202 ? {"X-Workspace-Input-Event": `event/${160 + position}/input_received`} : {};
    original.resolve(Response.json({...result, clientUserMessageId: original.body.clientUserMessageId},
      {status, headers: {...inputEvent, ...headers}}));
  }, {position, status, result, headers});
  const committed = {turnId: "", steered: false};
  await expect(a.locator("#transcript .message")).toHaveCount(2);
  assert.deepEqual(assets, ["?v=46"], "the shell selected the current shared composer after warming its predecessor");
  await expect(a.locator("#message-queue, #interrupt, #message-uploads")).toHaveCount(0);
  const frontierA = await a.evaluate(() => window.fixtureFrontiers.at(-1));
  assert.match(frontierA, /^[0-9a-f]{64}$/);
  await message(a).fill("Original draft");
  await message(a).press("Enter");
  await count(a, 1);
  await expect(preview(a)).toHaveText("Original draft");
  const [original] = await sends(a);
  assert.equal(original.selection, frontierA);
  assert.deepEqual(original.body, {message: "Original draft", clientUserMessageId: original.body.clientUserMessageId, retry: false});
  await message(a).fill("Later draft");

  const change = await context.request.post(baseURL + "/fixture/direct-checkpoint");
  assert.equal(change.status(), 204);
  const b = await context.newPage();
  await b.goto(url);
  await expect(b.locator("#transcript .message")).toHaveCount(2);
  const frontierB = await b.evaluate(() => window.fixtureFrontiers.at(-1));
  assert.match(frontierB, /^[0-9a-f]{64}$/);
  assert.notEqual(frontierB, frontierA);
  await message(b).fill("Second tab");
  await send(b).click();
  await count(b, 1);
  const [other] = await sends(b);
  assert.equal(other.selection, frontierB);
  assert.notEqual(other.body.clientUserMessageId, original.body.clientUserMessageId);
  await answer(b, 0, 202, committed);
  await expect(notice(b)).toBeHidden();
  await expect(message(b)).toHaveValue("");
  await a.evaluate(() => window.fixtureSends[0].reject(new TypeError("Fixture lost the original response")));
  await count(a, 2);
  await expect(preview(a)).toHaveText("Original draft");
  const retry = (await sends(a))[1];
  assert.deepEqual(retry, {...original, body: {...original.body, retry: true}});
  await expect(check(a)).toBeHidden();
  await answer(a, 1, 409, {code: "message_pending", pending: true, delivery: ""});
  await expect(a.locator(pendingRow)).toContainText("Sending…");
  await expect(message(a)).toHaveValue("Later draft");
  await count(a, 2);
  await expect(check(a)).toBeHidden();
  await count(a, 3);
  assert.deepEqual((await sends(a))[2], retry);
  await answer(a, 2, 202, committed);
  await expect(notice(a)).toBeHidden();
  await expect(message(a)).toHaveValue("Later draft");

  await send(a).click();
  await count(a, 4);
  const changedScopeAttempt = (await sends(a))[3];
  await a.evaluate(() => { document.body.dataset.conversationScope = "e".repeat(64); });
  await answer(a, 3, 202, committed);
  await expect(preview(a)).toHaveCount(0);
  await expect(message(a)).toHaveValue("");
  await expect(check(a)).toBeHidden();
  await a.reload();
  await count(a, 1);
  await expect(preview(a)).toHaveText("Later draft");
  assert.deepEqual((await sends(a))[0], {...changedScopeAttempt, body: {...changedScopeAttempt.body, retry: true}});
  await answer(a, 0, 503, {code: "message_not_sent", notSent: true, retryable: false});
  await expect(a.locator(`${pendingRow}[data-receipt-state="failed"]`)).toContainText("Later draft");
  await expect(a.locator(`${pendingRow}[data-receipt-state="failed"]`)).toContainText("Not sent");
  await expect(notice(a)).toHaveText("The message was not sent. Try again.");
  await expect(message(a)).toHaveValue("");

  await message(a).fill("Later draft");
  await send(a).click();
  await count(a, 2);
  await answer(a, 1, 503, {code: "message_not_sent", notSent: true, retryable: false},
    {"X-Workspace-Controller-Busy": "1"});
  await expect(notice(a)).toHaveText("Another client has input control. Your draft is still here.");
  await expect(message(a)).toHaveValue("Later draft");
  await expect(check(a)).toBeHidden();
  await expect(send(a)).toBeEnabled();

  await a.clock.install();
  await send(a).click();
  await count(a, 3);
  await answer(a, 2, 503, {code: "message_not_sent", notSent: true, retryable: true});
  const renewal = a.locator(`${pendingRow}[data-receipt-state="waiting"]`).filter({hasText: "Later draft"});
  await expect(renewal).toBeVisible();
  await expect(notice(a)).toBeHidden();
  await expect(message(a)).toHaveValue("");
  await a.clock.fastForward(10_000);
  await count(a, 3);
  await renewal.getByRole("button", {name: "Drop message", exact: true}).click();
  await expect(renewal).toHaveCount(0);

  const d = await context.newPage();
  await d.goto(url);
  await expect(d.locator("#transcript .message")).toHaveCount(2);
  const command = "\u0085\t /retry";
  await message(d).fill(command);
  await expect(send(d)).toBeDisabled({timeout: 2000});
  await message(d).press("Enter");
  await d.locator("#message-form").evaluate(form => form.requestSubmit());
  assert.deepEqual(await sends(d), []);
  await expect(message(d)).toHaveValue(command);
  assert.equal(await d.evaluate(() => Object.keys(sessionStorage).filter(key => key.startsWith("workspace-portal.protected-direct.")).length), 0);

  await message(d).fill("CLI became active");
  await d.evaluate(() => { window.fixtureRealSend = true; });
  const activeReply = d.waitForResponse(response => response.url().endsWith("/message"));
  await send(d).click();
  assert.equal((await activeReply).status(), 503);
  await expect(notice(d)).toHaveText("The message was not sent. Try again.");
  await expect(message(d)).toHaveValue("CLI became active");
  await expect(check(d)).toBeHidden();

  await message(d).fill("\u0085\t //retry\u0085");
  await expect(send(d)).toBeEnabled();
  await d.clock.install();
  await send(d).click();
  await count(d, 1);
  const [stalled] = await sends(d);
  assert.equal(stalled.body.message, "//retry");
  await message(d).fill("Edited while sending");
  await d.clock.fastForward(36_000);
  await expect(d.locator(pendingRow)).toContainText("Sending…");
  await expect(check(d)).toBeHidden();
  await count(d, 2);
  assert.deepEqual((await sends(d))[1], {...stalled, body: {...stalled.body, retry: true}});
  await answer(d, 0, 404, {code: "conversation_scope_retired"});
  await expect(d.locator(pendingRow)).toContainText("Sending…");
  await answer(d, 1, 202, committed);
  await expect(notice(d)).toBeHidden();
  await expect(message(d)).toHaveValue("Edited while sending");
  await expect(check(d)).toBeHidden();
  await expect(d.locator("#transcript .message")).toHaveCount(2);

  await context.addInitScript(() => {
    const save = Storage.prototype.setItem;
    Storage.prototype.setItem = function(key, value) {
      if (key.startsWith("workspace-portal.protected-direct.")) throw new Error("test storage unavailable");
      return save.call(this, key, value);
    };
  });
  const c = await context.newPage();
  await c.goto(url);
  await expect(c.locator("#transcript .message")).toHaveCount(2);
  await message(c).fill("Keep this draft");
  await send(c).click();
  await expect(notice(c)).toHaveText("Browser storage is unavailable; messages cannot be submitted safely.");
  assert.deepEqual(await sends(c), []);
  await expect(message(c)).toHaveValue("Keep this draft");
  await context.close();
  console.log("Mounted protected Send verified warmed assets, two tabs, command refusal, active CLI, timeout recovery, stale replies and storage refusal");
}

async function checkProtectedDurableComposer(browser, baseURL, slug, scenario) {
  const foreground = scenario !== "durable-composer";
  const passiveActivity = scenario.endsWith("-passive-activity");
  const passiveRetry = scenario.endsWith("-passive-retry");
  const historyDenial = scenario.endsWith("-history-denial");
  const earlierHistory = scenario === "durable-composer-earlier-history";
  const recoveredSend = scenario === "durable-composer-recovered-send";
  const unresolvedID = "81000000-0000-4000-8000-000000000001";
  const url = `${baseURL}/${slug}/`;
  const scope = "e".repeat(64), inboxScope = "2".repeat(64), selection = "1".repeat(64);
  const threadId = "a".repeat(32), turnId = "b".repeat(32);
  const recoveredTurnId = "c".repeat(32);
  const recoveredStopFrontier = "d".repeat(32);
  const steerFrontier = "c".repeat(64), queueFrontier = "d".repeat(64);
  const message = "Equal input";
  const entries = [{itemId: "event/3/input_received", kind: "userMessage", text: message}];
  for (let index = 0; index < 23; index++) entries.push({
    itemId: `${turnId}/${index}`, kind: "agentMessage", text: `History row ${index}`,
  });
  if (recoveredSend) entries.forEach(row => Object.assign(row, {turnId, turnStatus: "completed"}));
  const committed = new Map(), posts = [], lookups = [], drops = [], legacy = [];
  const goalWrites = [];
  const recoveredGoalReads = [], recoveredRoomReads = [];
  let recoveredStops = 0;
  const lookupPages = [], postPages = [];
  const newestReads = [], observedSent = Promise.withResolvers();
  const collectionReads = [];
  const activityReads = [];
  let checkFailure = foreground, itemReads = 0, maxItemReads = 0, itemHold, revoked;
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  let history = Promise.withResolvers(), working = false, lost = false;
  let historyStatus = 200;
  let earlier = false;
  let canEnqueue = true, sendRights = true;
  let recoveredHoldOnRefresh = false, recoveredCollectionFailure = false;
  let reloadAdmissionHeld = true;
  let currentSelection = selection, selectionProbe = false, refusalVisible = false;
  const acceptedWinner = "Accepted before selector changed";
  let composerRace = "";
  const composerRaces = [];
  let unknownComposerID = "";
  const file = {id: "90000000-0000-4000-8000-000000000001", name: "held-fixture.txt", state: "ready", size: 12};
  const fileAttempts = [];
  const fileReply = Promise.withResolvers();
  let fileResult = "released", fileFixture = false, fileHead, durableEnabled = true;
  let ordinarySend = false;
  const mount = async configure => {
    const context = await browser.newContext({ignoreHTTPSErrors: true});
    if (historyDenial) await context.addInitScript(() => {
      const fetchPage = window.fetch;
      window.fetch = (input, options) => {
        const hold = window.fixtureHeldReceipt;
        if (!hold || hold.started || !String(input).endsWith(`/deliveries/${hold.id}`)) return fetchPage(input, options);
        hold.started = true;
        hold.signal = options.signal;
        // Model a transport that can still deliver a response after cancellation.
        return new Promise(resolve => { hold.release = resolve; });
      };
    });
    await context.route(target => target.origin === baseURL && target.pathname === `/${slug}/`, async route => {
      const response = await route.fetch();
      const body = await response.text();
      assert.match(body, /<meta name="protected-conversation-binding"[^>]+>/);
      const admission = canEnqueue ? ` data-delivery-selection="${currentSelection}"` : "";
      let document = durableEnabled ? body.replace(/<meta name="protected-conversation-binding"/,
        `<meta name="protected-conversation-binding" data-durable-delivery="2"${admission}`) : body;
      if (passiveActivity) document = document.replace('<meta name="protected-conversation-binding"',
        '<meta name="protected-conversation-binding" data-send-lookup-renewal');
      if (fileFixture && !document.includes('id="message-uploads"')) {
        document = document.replace(/<form[^>]+id="message-form"[^>]*>/, '$&<div id="message-uploads"></div>')
          .replace('<div class="composer-actions">', '$&<span id="message-upload-controls"></span>');
      }
      await route.fulfill({response, body: document});
    });
    const memberScope = "a".repeat(64);
    const selectedMember = route => {
      assert.equal(new URL(route.request().url()).searchParams.get("member"), "implementer0");
      assert.equal(route.request().headers()["x-workspace-conversation-scope"], memberScope);
    };
    await context.route("**/team-thread?**", route => {
      selectedMember(route);
      return route.fulfill({json: {member: "implementer0", transcript: {threadId: memberScope,
        entries: [{itemId: `${turnId}/1`, kind: "agentMessage", text: "Selected member fixture",
          turnId, turnStatus: "completed"}], status: "unknown", hasOlder: false, olderCursor: null}}});
    });
    await context.route("**/team-stats?member=*", route => {
      selectedMember(route);
      return route.fulfill({json: {members: [{address: "implementer0",
        snapshot: {threadId: memberScope, currentState: "idle", observedAtMs: Date.now()}}]}});
    });
    await context.route(earlierHistory ? "**/thread/page*" : "**/thread/page", async route => {
      if (foreground) newestReads.push(Date.now());
      const status = historyStatus;
      await history.promise;
      if (earlierHistory) {
        assert.equal(route.request().headers()["x-workspace-history-accept"], "earlier-v1");
      }
      if (status !== 200) return route.fulfill({status, headers: status === 503 ? {"X-Workspace-History-Retry": "1"} : {},
        json: {code: "fixture_history_unavailable"}});
      if (earlier) {
        const cursor = new URL(route.request().url()).searchParams.get("cursor");
        assert.ok(!cursor || cursor === "prefix-older");
        const seq = cursor ? 2 : 3, turn = (cursor ? "d" : "c").repeat(32);
        const rows = [
          {itemId: `event/${seq}/input_received`, kind: "userMessage", text: cursor ? "Past prompt [masked]" : "Earlier prompt [masked]"},
          {itemId: `${turn}/0`, kind: "agentMessage", text: cursor ? "Past answer [masked]" : "Earlier answer [masked]"},
        ].map(row => ({...row, turnId: turn, turnStatus: "completed"}));
        return route.fulfill({headers: {"X-Workspace-History-Projection": "earlier-v1",
          "X-Workspace-History-Earlier-Bound": "7".repeat(64)}, json: {threadId, entries: rows, status: "unknown",
          hasOlder: !cursor, olderCursor: cursor ? null : "prefix-older", metadataPending: false}});
      }
      if (passiveActivity && working) {
        // A strict open turn already shows the exact input, before sealing.
        return route.fulfill({headers: {"X-Workspace-History-Projection": "strict-v1"},
          json: {threadId, entries: [entries.at(-1)], status: "active", hasOlder: false}});
      }
      if (recoveredSend) {
        assert.equal(route.request().headers()["x-workspace-history-accept"], "interval-v1");
        assert.ok(route.request().headers()["x-workspace-read-step"]);
        return route.fulfill({headers: {"X-Workspace-History-Projection": "interval-v1"},
          json: {threadId, entries, status: "idle", hasOlder: false}});
      }
      return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1",
        ...(ordinarySend ? {"X-Workspace-Ordinary-Send": "1"} : {}),
        ...(!working ? {"X-Workspace-Send-Frontier": selection} : {})}, json: {
        threadId, entries, status: working ? "active" : "idle", hasOlder: false,
      }});
    });
    await context.route("**/activity", async route => {
      if (passiveActivity) activityReads.push(working);
      return route.fulfill({headers: working ? {"X-Workspace-Steer-Frontier": steerFrontier,
        "X-Workspace-Queue-Frontier": queueFrontier, ...(passiveActivity ? {"X-Workspace-Turn-Counts": "1"} : {}),
        ...(recoveredSend ? {"X-Workspace-Stop-Frontier": recoveredStopFrontier} : {})} : {}, json: {
        threadId, observedAtMs: Date.now(), currentState: working ? "working" : "idle", currentTurnId: working ? turnId : "",
        ...(passiveActivity ? {stateSinceMs: Date.now() - 100, messages: 0, toolCalls: 0} : {}),
      }});
    });
    await context.route("**/queue", route => route.fulfill({json: earlierHistory || passiveActivity && working ?
      [{id: "9".repeat(64), text: "Native queue fixture", editable: false}] : []}));
    if (earlierHistory || recoveredSend) await context.route("**/goal?*", route => {
      const request = route.request(), params = new URL(request.url()).searchParams;
      assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
      if (recoveredSend) {
        assert.equal(request.headers()["x-workspace-read-step"], undefined);
        assert.deepEqual([...params.keys()], params.has("field") ? ["view", "scope", "id", "field"] : ["view"]);
        recoveredGoalReads.push(params.get("field") || "directory");
      }
      if (request.method() !== "GET") {
        goalWrites.push(request.method());
        return route.fulfill({status: 403, json: {}});
      }
      if (params.has("field")) {
        const [scope, id, field] = ["scope", "id", "field"].map(key => params.get(key));
        if (!recoveredSend || id.endsWith("2") && field === "blocker") {
          return route.fulfill({status: 503, json: {code: "goal_unavailable"}});
        }
        return route.fulfill({json: {scope, id, field, value: field === "objective" ? `Fixture goal ${id.at(-1)}` : null}});
      }
      const goals = [1, 2].map(value => ({id: String(value).padStart(32, "0"), status: "blocked", revision: "1",
        locked: false, turns: "0", parent: null, replacedBy: null,
        ...(earlierHistory ? {accounting: {tokenBudget: null, tokensUsed: String(value), activeMs: "0"}} : {})}));
      return route.fulfill({json: {scope: "fixture-goals", goals, next: null}});
    });
    if (recoveredSend) {
      await context.route(`**/api/sessions/${slug}/team`, route => {
        const request = route.request(), input = request.postDataJSON();
        assert.equal(request.headers()["x-workspace-team-scope"], "b".repeat(64));
        assert.equal(request.headers()["x-workspace-read-step"], undefined);
        assert.ok(["irc-status", "irc-read"].includes(input.action));
        recoveredRoomReads.push(input.action);
        return route.continue({headers: {...request.headers(), "X-Fixture-IRC-Sequence": "40"}});
      });
      await context.route("**/goal-policy", route => {
        assert.equal(route.request().method(), "GET");
        assert.equal(route.request().headers()["x-workspace-conversation-scope"], scope);
        return route.fulfill({json: {enabled: false, idle: true, pending: false}});
      });
      await context.route("**/interrupt", route => {
        const request = route.request();
        assert.equal(request.method(), "POST");
        assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
        assert.equal(request.headers()["x-workspace-stop-frontier"], recoveredStopFrontier);
        recoveredStops++;
        working = false;
        return route.fulfill({status: 202, json: {goalPaused: true, interrupted: true, idle: true}});
      });
    }
    await context.route(`**/uploads/s-${slug}`, route => {
      assert.equal(route.request().method(), "GET");
      assert.equal(route.request().headers()["x-workspace-conversation-scope"], scope);
      return route.fulfill({json: {files: [file], limits: {chunkBytes: 16, fileBytes: 64, promptBytes: 128, files: 2}}});
    });
    await context.route("**/deliveries", async route => {
      const request = route.request();
      assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
      if (request.method() === "GET") {
        if (foreground) collectionReads.push(Date.now());
        if (recoveredCollectionFailure) return route.fulfill({status: 503, json: {code: "delivery_unavailable"}});
        const enqueues = canEnqueue && !recoveredHoldOnRefresh;
        return route.fulfill({json: {version: 2, scope: inboxScope, canEnqueue: enqueues, ...(enqueues ? {selection: currentSelection} : {}),
          modes: sendRights ? ["send"] : [],
          entries: [...committed.values()].filter(row => row.clientUserMessageId !== acceptedWinnerID &&
            (refusalVisible || row.clientUserMessageId !== selectionProbe?.id))}});
      }
      assert.equal(request.method(), "POST");
      const body = request.postDataJSON();
      const id = body.clientUserMessageId;
      assert.match(id, /^[0-9a-f-]{36}$/);
      assert.deepEqual(body, {version: 2, clientUserMessageId: id, message: body.message,
        selection: body.message === "Lost at old selection" ? selection : currentSelection, mode: "send"});
      posts.push(body);
      postPages.push(request.frame().page());
      if (body.message === "Lost before commit" && !lost) { lost = true; return route.abort(); }
      if (body.message === "Reload opener-backed draft" && reloadAdmissionHeld) return route.abort();
      const row = {version: 2, scope: inboxScope, clientUserMessageId: id, sequence: committed.size + 1, mode: "send", state: "queued"};
      if (body.message === "Lost at old selection") {
        if (!selectionProbe) {
          selectionProbe = {id, posts: 1};
          return route.abort();
        }
        assert.equal(id, selectionProbe.id);
        assert.notEqual(body.selection, currentSelection);
        selectionProbe.posts++;
        if (selectionProbe.posts === 2) {
          return route.fulfill({status: 409, json: {code: "delivery_selection_changed"}});
        }
        committed.set(id, {...row, state: "not_sent"});
        return route.abort(); // Commit the refusal and lose its HTTP response.
      }
      committed.set(id, row);
      if (body.message === acceptedWinner) {
        acceptedWinnerID = id;
        return route.abort();
      }
      if (posts.length === 1) await first.promise;
      if (posts.length === 2) await second.promise;
      if (body.message === "Browser closed") return route.abort();
      return route.fulfill({status: 202, json: row});
    });
    await context.route("**/deliveries/*", async route => {
      const request = route.request(), id = new URL(request.url()).pathname.split("/").at(-1);
      assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
      const row = committed.get(id);
      if (request.method() === "DELETE") {
        assert.ok(sendRights, "withdrawal must use the authenticated Send mode");
        drops.push(id);
        const withdrawn = {...row, state: "withdrawn"};
        committed.set(id, withdrawn);
        // The withdrawal commits even when its response is lost.
        return id === posts[1]?.clientUserMessageId ? route.abort() : route.fulfill({json: withdrawn});
      }
      assert.equal(request.method(), "GET");
      lookups.push(id);
      lookupPages.push(request.frame().page());
      if (foreground) {
        maxItemReads = Math.max(maxItemReads, ++itemReads);
        try {
          if (checkFailure) {
            checkFailure = false;
            return await route.fulfill({status: 503, json: {code: "delivery_unavailable"}});
          }
          if (id === revoked) return await route.fulfill({status: 403, json: {code: "delivery_forbidden"}});
          if (itemHold && row?.state === "queued" && bodyMessage(id) === itemHold.message) {
            const hold = itemHold;
            itemHold = null;
            hold.id = id;
            await hold.release.promise;
            // The browser may have already aborted this guarded read.
            return await route.fulfill({json: row}).catch(() => {});
          }
          if (row?.state === "sent") observedSent.resolve(Date.now());
          return await (row ? route.fulfill({json: row}) :
            route.fulfill({status: 404, json: {code: "delivery_not_found"}}));
        } finally { itemReads--; }
      }
      if (id === selectionProbe?.id && row && !refusalVisible) {
        return route.fulfill({status: 503, json: {code: "delivery_unavailable"}});
      }
      if (!row && reloadAdmissionHeld && posts.some(body => body.message === "Reload opener-backed draft" &&
          body.clientUserMessageId === id)) return route.fulfill({status: 503, json: {code: "delivery_unavailable"}});
      return row ? route.fulfill({json: row}) : route.fulfill({status: 404, json: {code: "delivery_not_found"}});
    });
    await context.route("**/message", async route => {
      const request = route.request(), body = request.postDataJSON();
      assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
      if (foreground) legacy.push({body, ordinary: request.headers()["x-workspace-ordinary-send"]});
      if (earlierHistory && body.clientUserMessageId === unresolvedID) {
        assert.equal(body.retry, true);
        return route.fulfill({status: 409, json: {code: "message_delivery_unknown", notSent: false}});
      }
      if (body.attachmentIds?.length) {
        assert.deepEqual(body.attachmentIds, [file.id]);
        assert.equal(request.headers()["x-workspace-send-renewal"], undefined);
        fileAttempts.push(body);
        if (body.retry && fileResult !== "lookup-rejected") {
          return route.fulfill({status: 409, json: {code: "message_delivery_unknown", notSent: false}});
        }
        if (fileAttempts.length === 1) {
          committed.set(fileHead.clientUserMessageId, fileHead);
          await fileReply.promise;
        }
        return route.fulfill({status: 503, headers: fileResult === "released" ? {"X-Workspace-Send-Attachments": "released"} : {},
          json: {code: "message_not_sent", notSent: true, retryable: false}});
      }
      if (body.message === "Unknown legacy attempt") {
        if (body.retry) assert.equal(body.clientUserMessageId, unknownComposerID);
        else {
          assert.equal(unknownComposerID, "");
          unknownComposerID = body.clientUserMessageId;
        }
        return route.fulfill({status: 409, json: {code: "message_delivery_unknown", notSent: false}});
      }
      assert.ok(!composerRaces.some(held => held.id === body.clientUserMessageId),
        "a definite pre-issue refusal must not renew or replay its original attempt");
      if (!body.retry && body.message === composerRace) {
        assert.equal(request.headers()["x-workspace-send-renewal"], undefined);
        composerRaces.push({id: body.clientUserMessageId, delivery: body.delivery});
        const head = `10000000-0000-4000-8000-${String(composerRaces.length).padStart(12, "0")}`;
        committed.set(head, {version: 2, scope: inboxScope, clientUserMessageId: head, sequence: committed.size + 1,
          mode: "send", state: "queued"});
        return route.fulfill({status: 503, json: {code: "message_not_sent", notSent: true, retryable: false}});
      }
      if (!body.retry && !foreground) legacy.push({body, frontier: request.headers()["x-workspace-send-frontier"]});
      return route.fulfill({status: 202, headers: passiveActivity ? {"X-Workspace-Input-Event": "event/60/steering_added"} :
        ordinarySend ? {"X-Workspace-Ordinary-Event": "input_received", "X-Workspace-Input-Event": "event/60/input_received"} : {},
        json: {clientUserMessageId: body.clientUserMessageId,
        turnId: body.delivery === "steer" ? turnId : "", steered: body.delivery === "steer"}});
    });
    await configure?.(context);
    const page = await context.newPage();
    page.on("pageerror", error => console.error("durable composer page error", error));
    await page.goto(url);
    const binding = page.locator('meta[name="protected-conversation-binding"]');
    if (durableEnabled) await expect(binding).toHaveAttribute("data-durable-delivery", "2");
    else await expect(binding).not.toHaveAttribute("data-durable-delivery", "2");
    return {context, ...controls(page)};
  };
  const controls = page => ({page, draft: page.locator("#message-form textarea"), send: page.locator("#message-send"),
    queue: page.locator("#message-queue"), receipts: page.locator("#queue-list [data-portal-delivery]")});
  const returnToConversation = async page => {
    await page.locator('[data-session-tab="settings"]').click();
    await page.locator('[data-session-tab="codex"]').click();
  };
  let acceptedWinnerID = "";
  if (recoveredSend) {
    first.resolve(); second.resolve(); history.resolve();
    checkFailure = canEnqueue = false;
    const target = await mount();
    try {
      const {page, draft, send, receipts} = target;
      const legacyKey = `workspace-portal.protected-direct.${"d".repeat(64)}`;
      const savedPrevious = "held previous tab record";
      await page.evaluate(({legacyKey, savedPrevious}) => sessionStorage.setItem(legacyKey, savedPrevious), {legacyKey, savedPrevious});
      await expect(page.locator("body")).not.toHaveAttribute("data-protected-direct-key");
      await expect(page.locator("#message-queue, #message-uploads")).toHaveCount(0);
      await expect(page.locator("#transcript").getByText(message, {exact: true})).toHaveCount(1);
      await expect(page.locator('meta[name="protected-conversation-binding"]')).not.toHaveAttribute("data-delivery-selection");
      await draft.fill("Hold the draft at landing");
      await expect(send).toBeDisabled();
      await send.dispatchEvent("click");
      assert.deepEqual(posts, []);
      canEnqueue = true;
      await returnToConversation(page);
      await expect(send).toBeEnabled();
      await expect(draft).toHaveValue("Hold the draft at landing");
      await page.getByRole("tab", {name: "Team", exact: true}).click();
      await expect.poll(() => recoveredRoomReads.includes("irc-read")).toBe(true);
      await expect(page.locator("#transcript .message").filter({hasText: "Shared content 40"})).toHaveCount(1);
      await page.getByRole("tab", {name: "Messages", exact: true}).click();
      await page.getByRole("button", {name: "Goals", exact: true}).click();
      const goals = page.getByRole("dialog", {name: "Goals"});
      await expect(goals.getByText("Fixture goal 1", {exact: true})).toBeVisible();
      await expect(goals.getByText("Couldn’t load the blocker.")).toBeVisible();
      await expect(goals.getByText("Blocked", {exact: true})).toHaveCount(2);
      await goals.getByRole("button", {name: "Close", exact: true}).click();
      assert.equal(recoveredGoalReads[0], "directory");
      assert.ok(recoveredGoalReads.includes("objective") && recoveredGoalReads.includes("blocker"));
      assert.deepEqual(goalWrites, []);
      await page.locator('[data-session-tab="settings"]').click();
      await page.locator("#settings-tab-automation").click();
      await expect(page.locator("#goal-policy-enabled")).toBeEnabled();
      await expect(page.locator("#goal-policy-enabled")).not.toBeChecked();
      await page.locator('[data-session-tab="codex"]').click();
      await draft.fill("/help");
      await expect(send).toBeDisabled();
      await draft.fill(acceptedWinner);
      await expect(send).toBeEnabled();
      await send.click();
      await expect.poll(() => posts.length).toBe(1);
      const accepted = posts[0].clientUserMessageId;
      await draft.fill("Keep the next recovered draft");
      await page.locator('[data-session-tab="team"]').click();
      await page.locator('[data-session-tab="codex"]').click();
      await expect(draft).toHaveValue("Keep the next recovered draft");
      await page.reload();
      await expect.poll(() => lookups.includes(accepted)).toBe(true);
      await expect(receipts.filter({hasText: acceptedWinner})).toHaveAttribute("data-receipt-state", "queued");
      await expect(draft).toHaveValue("Keep the next recovered draft");
      assert.deepEqual(posts.map(post => post.clientUserMessageId), [accepted]);
      // The landing still carries its approved selection. A previous head
      // crossing the next collection must disable capture but keep exact reads.
      for (const failed of [false, true]) {
        const count = lookups.length;
        recoveredHoldOnRefresh = !failed;
        recoveredCollectionFailure = failed;
        const collection = page.waitForResponse(response => response.url().endsWith("/deliveries") &&
          response.request().method() === "GET" && response.status() === (failed ? 503 : 200));
        await returnToConversation(page);
        await collection;
        await expect.poll(() => lookups.slice(count).includes(accepted)).toBe(true);
        await expect(send).toBeDisabled();
        await send.dispatchEvent("click");
        await expect(draft).toHaveValue("Keep the next recovered draft");
        assert.deepEqual(posts.map(post => post.clientUserMessageId), [accepted]);
        recoveredHoldOnRefresh = recoveredCollectionFailure = false;
        await returnToConversation(page);
        await expect(send).toBeEnabled();
      }
      committed.set(accepted, {...committed.get(accepted), state: "sent",
        receipt: {eventKind: "input_received", eventSequence: 60, turnId: recoveredTurnId}});
      entries.push({itemId: "event/60/input_received", kind: "userMessage", text: acceptedWinner, turnId: recoveredTurnId, turnStatus: "completed"},
        {itemId: `${recoveredTurnId}/60`, kind: "agentMessage", text: "Recovered answer", turnId: recoveredTurnId, turnStatus: "completed"});
      await returnToConversation(page);
      await expect(page.locator("#transcript").getByText("Recovered answer", {exact: true})).toHaveCount(1);
      await expect(page.locator("#transcript").getByText(acceptedWinner, {exact: true})).toHaveCount(1);

      await draft.fill("Lost before commit");
      await expect(send).toBeEnabled();
      await send.click();
      await expect.poll(() => posts.length).toBe(2);
      const unknown = posts[1].clientUserMessageId;
      await page.reload();
      await expect.poll(() => lookups.includes(unknown)).toBe(true);
      await expect(receipts.filter({hasText: "Lost before commit"})).toHaveAttribute("data-receipt-state", "unconfirmed");
      const deliveryChecks = lookups.length;
      await returnToConversation(page);
      await expect.poll(() => lookups.length).toBeGreaterThan(deliveryChecks);
      assert.equal(posts.filter(post => post.clientUserMessageId === unknown).length, 1, "an ambiguous miss never reposts");
      assert.deepEqual(legacy, [], "the recovered composer cannot enter legacy Send");
      assert.equal(await page.evaluate(key => sessionStorage.getItem(key), legacyKey), savedPrevious);
      working = true;
      await page.reload();
      const stop = page.locator("#interrupt");
      await expect(stop).toBeEnabled();
      await stop.click();
      await expect(page.locator("#message-stop-status")).toHaveText("Stop confirmed.");
      assert.equal(recoveredStops, 1);
      await page.close();
      acceptedWinnerID = "";
      const reopened = await target.context.newPage();
      const reopenedInbox = reopened.waitForResponse(response => response.url().endsWith("/deliveries") &&
        response.request().method() === "GET" && response.ok());
      await reopened.goto(url);
      await expect(reopened.locator("#transcript").getByText("Recovered answer", {exact: true})).toHaveCount(1);
      const {entries: reopenedRows} = await (await reopenedInbox).json();
      assert.deepEqual(reopenedRows.map(row => [row.clientUserMessageId, row.state]), [[accepted, "sent"]]);
      assert.deepEqual(posts.map(post => post.clientUserMessageId), [accepted, unknown]);
    } finally { await target.context.close(); }
    return;
  }
  if (earlierHistory) {
    first.resolve(); second.resolve(); history.resolve();
    checkFailure = false;
    const target = await mount();
    try {
      const {page, draft, send, receipts} = target;
      const users = page.locator("#transcript .message.user .message-text");
      const banner = page.getByRole("status").filter({hasText: "Only earlier messages are shown."});
      await expect(users).toHaveText([message]);
      await draft.fill("Existing independent delivery");
      await expect(send).toBeEnabled();
      await send.click();
      await expect(receipts.filter({hasText: "Existing independent delivery"})).toHaveAttribute("data-receipt-state", "queued");
      await expect.poll(() => posts.length).toBe(1);
      const id = posts[0].clientUserMessageId;
      await draft.fill("Keep the next draft");
      earlier = true;
      await returnToConversation(page);
      await expect(users).toHaveText(["Earlier prompt [masked]"]);
      await expect(banner).toHaveText("Only earlier messages are shown. The portal couldn’t verify the newer messages.");
      await expect(send).toBeDisabled();
      await page.getByRole("button", {name: "Goals", exact: true}).click();
      const goals = page.getByRole("dialog", {name: "Goals"});
      await expect(goals.locator(".codex-goal-entry")).toHaveCount(2);
      await expect(goals.locator("#goal-handoff-hint")).toBeVisible();
      await page.locator("#protected-history-handoff button").dispatchEvent("click");
      await expect(goals).toBeVisible();
      await expect(page.locator("#session-tab-handoff")).toHaveAttribute("aria-selected", "false");
      for (const row of await goals.locator(".codex-goal-entry").all()) {
        await expect(row.getByRole("button", {name: "Resume"})).toBeEnabled();
      }
      await expect(goals.getByText("Blocked", {exact: true})).toHaveCount(2);
      await goals.getByRole("button", {name: "Close", exact: true}).click();
      assert.deepEqual(goalWrites, []);
      const delivery = receipts.filter({hasText: "Existing independent delivery"});
      await expect(delivery.getByRole("button", {name: "Drop message"})).toBeDisabled();
      await send.dispatchEvent("click");
      await delivery.getByRole("button", {name: "Drop message"}).dispatchEvent("click");
      await page.getByRole("button", {name: "Load older"}).click();
      await expect(users).toHaveText(["Past prompt [masked]", "Earlier prompt [masked]"]);
      await expect(banner).toBeVisible();
      await expect(draft).toHaveValue("Keep the next draft");
      const receipt = committed.get(id);
      committed.set(id, {...receipt, state: "sent", receipt: {eventKind: "input_received", eventSequence: 60, turnId}});
      await expect.poll(() => lookups.includes(id)).toBe(true);
      await expect(delivery).toContainText("Accepted");
      assert.equal(posts.length, 1);
      assert.deepEqual(drops, []);
      assert.deepEqual(legacy, []);

      // Reverse the receipt/History order on a real reload. A legacy Direct
      // already issued by this tab is independent of the V2 receipt and Queue.
      const unresolved = {id: unresolvedID, message: "Earlier unresolved Direct",
        selection, owner: "b".repeat(64)};
      const savedKey = await page.evaluate(original => {
        const key = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}.unresolved.${original.id}`;
        sessionStorage.setItem(key, JSON.stringify(original));
        return key;
      }, unresolved);
      history = Promise.withResolvers();
      const listOnReload = page.waitForResponse(response => response.url().endsWith("/deliveries") &&
        response.request().method() === "GET" && response.ok());
      await page.reload();
      assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0].type), "reload");
      const received = await (await listOnReload).json();
      assert.equal(received.entries.find(row => row.clientUserMessageId === id)?.state, "sent");
      // The reload can still start a lookup before Earlier arrives. Give the
      // old grant a definite unresolved response before releasing History.
      await expect.poll(() => legacy.length).toBe(1);
      history.resolve();
      await expect(users).toHaveText(["Earlier prompt [masked]"]);
      const unresolvedRow = page.locator(pendingRow).filter({hasText: unresolved.message});
      await expect(unresolvedRow).toHaveAttribute("data-receipt-state", "unknown");
      await expect(unresolvedRow).toContainText("Message delivery could not be confirmed.");
      await expect(unresolvedRow.getByRole("button", {name: "Drop message"})).toBeDisabled();
      await expect(page.getByText("Native queue fixture", {exact: true})).toBeVisible();
      await expect(delivery).toHaveCount(0, {timeout: 5000});
      await expect(draft).toHaveValue("Keep the next draft");
      await page.getByRole("button", {name: "Load older"}).click();
      await expect(users).toHaveText(["Past prompt [masked]", "Earlier prompt [masked]"]);
      await expect(unresolvedRow).toHaveAttribute("data-receipt-state", "unknown");
      assert.deepEqual(JSON.parse(await page.evaluate(key => sessionStorage.getItem(key), savedKey)), unresolved);
      assert.equal(legacy.length, 1, "Earlier must not dispatch another lookup");

      // The authorized recovery can make the original lookup, never a new issue.
      await page.route("**/message", async route => {
        const request = route.request(), body = request.postDataJSON();
        assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
        assert.equal(body.clientUserMessageId, unresolved.id);
        assert.equal(body.retry, true);
        legacy.push({body});
        return route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": "event/61/input_received"},
          json: {clientUserMessageId: unresolved.id, turnId: "", steered: false}});
      });
      await page.locator('[data-session-tab="settings"]').click();
      history = Promise.withResolvers();
      await page.locator('[data-session-tab="codex"]').click();
      await expect(users).toHaveCount(0);
      await expect(banner).toBeHidden();
      await expect(send).toBeDisabled();
      earlier = false;
      history.resolve();
      await expect(users).toHaveText([message]);
      await expect(send).toBeEnabled();
      await expect(draft).toHaveValue("Keep the next draft");
      await send.click();
      await expect.poll(() => posts.length).toBe(2);
      assert.equal(posts[1].message, "Keep the next draft");
      assert.notEqual(posts[1].clientUserMessageId, id);
      assert.deepEqual(drops, []);
      await expect.poll(() => legacy.length).toBe(2);
      assert.deepEqual(legacy.map(request => request.body.clientUserMessageId), [unresolved.id, unresolved.id]);
      console.log("Mounted Earlier preserves independent Queue, receipts and draft, with exact Direct lookup after recovery");
    } finally { await target.context.close(); }
    return;
  }
  const bodyMessage = id => posts.find(body => body.clientUserMessageId === id)?.message;
  const clearComposerRace = async (target, delivery) => {
    await expect.poll(() => composerRaces.at(-1)?.delivery).toBe(delivery);
    await expect(target.draft).toHaveValue(composerRace);
    await returnToConversation(target.page);
    await expect(target.receipts.and(target.page.locator('[data-receipt-state="queued"]'))).toHaveCount(1);
    await expect(target.send).toBeDisabled();
    await expect(target.queue).toBeDisabled();
    for (const [id, row] of committed) {
      if (row.state === "queued") committed.set(id, {...row, state: "not_sent"});
    }
    await returnToConversation(target.page);
    await expect(target.send).toBeEnabled({timeout: 12_000});
    await expect(target.queue).toBeEnabled();
    composerRace = "";
  };
  const open = async parent => {
    const opened = parent.waitForEvent("popup");
    await parent.evaluate(url => { window.open(url, "_blank"); }, url);
    const child = await opened;
    await child.waitForLoadState("domcontentloaded");
    assert.equal(await child.evaluate(() => Boolean(window.opener)), true);
    return controls(child);
  };
  if (scenario === "durable-composer-owner-order") {
    first.resolve(); second.resolve(); history.resolve();
    checkFailure = false;
    const savedOrderKey = `workspace-portal.protected-direct.${"d".repeat(64)}.delivery-v2`;
    for (const [mode, damage] of [["direct", "both"], ["ordinary", "both"], ["durable", "order"], ["durable", "refusal"]]) {
      durableEnabled = mode === "durable";
      ordinarySend = mode === "ordinary";
      const damagedKeys = (damage === "order" ? [savedOrderKey] : damage === "refusal" ? [savedOrderKey + ".refused"] :
        [savedOrderKey, savedOrderKey + ".refused"]);
      const target = await mount(context => context.addInitScript(keys => {
        for (const key of keys) sessionStorage.setItem(key, "{");
        const getItem = Storage.prototype.getItem;
        window.damagedInboxReads = 0;
        Storage.prototype.getItem = function(key) {
          if (this === sessionStorage && keys.includes(key)) window.damagedInboxReads++;
          return getItem.call(this, key);
        };
      }, damagedKeys));
      try {
        const {page, draft, send} = target;
        const collections = collectionReads.length;
        await expect(page.locator("#transcript")).toContainText(message);
        await draft.fill("Use the authorized Send");
        if (durableEnabled) {
          await expect(page.locator("#message-submission-status")).toContainText("Browser storage is unavailable");
          await expect(send).toBeDisabled();
          await expect(draft).toHaveValue("Use the authorized Send");
          assert.ok(await page.evaluate(() => window.damagedInboxReads > 0));
          assert.deepEqual(legacy, []);
        } else {
          await expect(send).toBeEnabled({timeout: 3000});
          assert.equal(await page.evaluate(() => window.damagedInboxReads), 0);
          await send.click();
          await expect.poll(() => legacy.length).toBe(1);
          assert.equal(legacy[0].body.retry, false);
          assert.equal(legacy[0].body.message, "Use the authorized Send");
          assert.equal(legacy[0].ordinary, ordinarySend ? "1" : undefined);
          assert.equal(collectionReads.length, collections);
        }
        assert.deepEqual(posts, []);
        assert.deepEqual(lookups, []);
        assert.deepEqual(drops, []);
        assert.deepEqual(await page.evaluate(keys => keys.map(key => sessionStorage[key]), damagedKeys), damagedKeys.map(() => "{"));
      } finally { await target.context.close(); }
      legacy.length = 0;
    }
    durableEnabled = true;
    ordinarySend = false;
    const newID = index => `88888888-0000-4000-8000-${String(index).padStart(12, "0")}`;
    const waiting = (id, message, dropRequested) => ({id, message, selection, generation: 1,
      action: "send", attachmentIds: [], state: "waiting", ...(dropRequested && {dropRequested})});
    const row = id => ({version: 2, scope: inboxScope, clientUserMessageId: id, sequence: 1, mode: "send", state: "queued"});
    for (const mixed of [false, true]) {
      committed.clear(); posts.length = lookups.length = drops.length = 0;
      const current = "b".repeat(64), foreign = "a".repeat(64);
      const foreignRows = Array.from({length: mixed ? 18 : 20}, (_, index) => waiting(newID(index), "Foreign delivery", index === 0));
      const original = waiting(newID(21), "Old current delivery");
      const refused = waiting(newID(22), "Retained refusal draft");
      const foreignOwners = Object.fromEntries(foreignRows.map(entry => [entry.id, foreign]));
      const inert = {schema: 1, entries: foreignRows, waitingOwners: foreignOwners};
      const order = mixed ? {...inert, entries: [foreignRows[0], original, ...foreignRows.slice(1), refused],
        waitingOwners: {...foreignOwners, [original.id]: current, [refused.id]: current}} : inert;
      const owner = mixed ? current : foreign;
      const legacyKey = `workspace-portal.protected-direct.${"d".repeat(64)}.delivery-v2`;
      const raw = JSON.stringify(order), savedRefusal = JSON.stringify({
        entries: [{id: refused.id, owner, message: refused.message}], draft: {owner, text: refused.message},
      });
      committed.set(foreignRows[0].id, row(foreignRows[0].id));
      if (mixed) committed.set(original.id, row(original.id));
      acceptedWinnerID = original.id; // This original requires its exact item lookup.
      const target = await mount(context => context.addInitScript(({legacyKey, raw, savedRefusal}) => {
        sessionStorage.setItem(legacyKey, raw);
        sessionStorage.setItem(legacyKey + ".refused", savedRefusal);
      }, {legacyKey, raw, savedRefusal}));
      try {
        const {page, draft, send} = target;
        const queue = page.locator("#queue-list");
        const waitingStatus = queue.locator('[data-portal-delivery][data-receipt-state="queued"]').first();
        await expect(waitingStatus.getByText("Waiting for delivery", {exact:true})).toBeVisible();
        await expect(modeLabel(waitingStatus, "Send")).toBeVisible();
        if (mixed) {
          await expect.poll(() => lookups).toEqual([original.id]);
          const oldRefusal = queue.locator('[data-portal-delivery][data-receipt-state="not_sent"]')
            .filter({hasText:refused.message});
          await expect(oldRefusal.getByText("Mode unknown", {exact:true})).toBeVisible();
        } else {
          await expect(queue.getByRole("button", {name: "Drop message"})).toHaveCount(0);
        }
        await expect(queue).not.toContainText("Foreign delivery");
        await expect(draft).toHaveValue(mixed ? refused.message : "");
        await draft.fill("New owner delivery");
        await expect(send).toBeEnabled();
        await send.click();
        await expect.poll(() => posts.map(post => post.message)).toEqual(["New owner delivery"]);
        const ownReceipt = queue.locator("[data-portal-delivery]").filter({hasText: "New owner delivery"});
        await ownReceipt.getByRole("button", {name: "Drop message"}).click();
        await expect.poll(() => drops).toEqual([posts[0].clientUserMessageId]);
        const stored = await page.evaluate(key => [sessionStorage.getItem(key), sessionStorage.getItem(key + ".refused")], legacyKey);
        if (mixed) assert.deepEqual(JSON.parse(stored[0]), inert);
        else assert.equal(stored[0], raw);
        assert.equal(stored[1], savedRefusal);
        assert.deepEqual(lookups.filter(id => id !== posts[0].clientUserMessageId), mixed ? [original.id] : []);
        assert.deepEqual(legacy, []);
      } finally { await target.context.close(); }
    }
    return;
  }
  await checkProtectedCompletedDeliveryReturn(mount, {scope, inboxScope, selection, threadId, turnId, entries});
  let initial, returned;
  try {
    if (foreground) {
      first.resolve(); second.resolve(); history.resolve();
      initial = await mount();
      const {page, draft, send, receipts} = initial;
      const transcript = page.locator("#transcript .message.user");
      const local = message => receipts.filter({hasText: message});
      const sendOnce = async message => {
        const before = posts.length;
        await draft.fill(message);
        await expect(send).toBeEnabled();
        await send.click();
        await expect(local(message)).toHaveAttribute("data-receipt-state", "queued");
        assert.equal(posts.length, before + 1);
        return posts.at(-1).clientUserMessageId;
      };
      const markSent = (id, message, sequence) => {
        committed.set(id, {...committed.get(id), state: "sent", receipt: {eventKind: "input_received", eventSequence: sequence, turnId}});
        entries.push({itemId: `event/${sequence}/input_received`, kind: "userMessage", text: message});
      };
      const holdItem = message => {
        const hold = {message, release: Promise.withResolvers()};
        itemHold = hold;
        return hold;
      };
      const itemCount = id => lookups.filter(value => value === id).length;
      const hide = hidden => page.evaluate(hidden => {
        Object.defineProperty(document, "hidden", {configurable: true, value: hidden});
        document.dispatchEvent(new Event("visibilitychange"));
      }, hidden);
      await expect(transcript).toHaveCount(1);
      if (passiveActivity) {
        const waiting = {id: "12345678-1234-4234-8234-123456789abc", message: "Earlier saved Steer",
          action: "send", delivery: "steer", turn: turnId, attachmentIds: [], state: "waiting"};
        await page.evaluate(waiting => {
          const key = document.body.dataset.protectedDirectKey;
          const owner = document.querySelector('meta[name="protected-conversation-binding"]').content;
          sessionStorage.setItem(`workspace-portal.protected-direct.${key}.order`,
            JSON.stringify({schema: 1, entries: [waiting], waitingOwners: {[waiting.id]: owner}}));
        }, waiting);
        await page.reload();
        await expect(transcript).toHaveCount(1);
        await expect(page.locator("#queue-list")).toContainText(waiting.message);
        const activityBefore = activityReads.filter(Boolean).length;
        // Wait outside the active throttle, ahead of the next ordinary idle poll.
        await new Promise(resolve => setTimeout(resolve, 5_100));
        const id = await sendOnce("Receipt before Activity");
        working = true;
        const activity = page.waitForResponse(async response => response.url().endsWith("/activity") && response.ok() &&
          (await response.json()).currentState === "working", {timeout: 8_000});
        markSent(id, "Receipt before Activity", 50);
        await expect(transcript.getByText("Receipt before Activity", {exact: true})).toHaveCount(1);
        assert.equal(await local("Receipt before Activity").count(), 0, "the open input replaces its accepted preview");
        assert.equal(await (await activity).finished(), null);
        await expect(page.locator("#message-send")).toHaveText("Steer now");
        await expect(page.locator("#queue-list")).toContainText("Native queue fixture");
        await new Promise(resolve => setTimeout(resolve, 250));
        assert.deepEqual(legacy, [], "receipt-triggered Activity drained unrelated saved work");
        assert.equal(activityReads.filter(Boolean).length, activityBefore + 1);
        await expect.poll(() => legacy.map(({body}) => body.clientUserMessageId), {timeout: 7_000}).toEqual([waiting.id]);
        assert.deepEqual([posts.length, drops.length], [1, 0]);
        return;
      }
      if (passiveRetry) {
        const id = await sendOnce("Receipt before History retry");
        await draft.fill("Lost before commit");
        await send.click();
        await expect(local("Lost before commit")).toHaveAttribute("data-receipt-state", "unconfirmed");
        const unresolved = posts.at(-1).clientUserMessageId;
        assert.equal(itemCount(unresolved), 0);
        const before = newestReads.length;
        historyStatus = 503;
        history = Promise.withResolvers();
        markSent(id, "Receipt before History retry", 50);
        await expect.poll(() => newestReads.length).toBe(before + 1);
        historyStatus = 200;
        const retryList = page.waitForResponse(response => response.url().endsWith("/deliveries") &&
          response.request().method() === "GET" && newestReads.length > before + 1);
        history.resolve();
        await expect.poll(() => newestReads.length).toBe(before + 2);
        assert.equal(await (await retryList).finished(), null);
        await expect(transcript.getByText("Receipt before History retry", {exact: true})).toHaveCount(1);
        // Give the retry collection's continuation a chance to enter drain.
        await new Promise(resolve => setTimeout(resolve, 250));
        assert.equal(itemCount(unresolved), 0, "automatic History retry drained unresolved inbox work");
        assert.deepEqual([posts.length, drops.length, legacy.length], [2, 0, 0]);
        await returnToConversation(page);
        await expect.poll(() => posts.filter(body => body.clientUserMessageId === unresolved).length).toBe(2);
        await expect(local("Lost before commit")).toHaveAttribute("data-receipt-state", "queued");
        assert.equal(itemCount(unresolved), 1);
        assert.deepEqual([posts.length, drops.length, legacy.length], [3, 0, 0]);
        return;
      }
      if (historyDenial) {
        for (const lateStatus of [200, 403]) {
          const message = `Receipt across History denial ${lateStatus}`;
          const id = await sendOnce(message);
          await page.evaluate(id => { window.fixtureHeldReceipt = {id}; }, id);
          const before = newestReads.length, lists = collectionReads.length;
          historyStatus = 403;
          history = Promise.withResolvers();
          await returnToConversation(page);
          await expect.poll(() => newestReads.length).toBe(before + 1);
          await expect.poll(() => collectionReads.length).toBe(lists + 1);
          await expect.poll(() => page.evaluate(() => window.fixtureHeldReceipt.started)).toBe(true);
          historyStatus = 200;
          history.resolve();
          await expect(page.locator("#conversation-connection")).toBeVisible();
          assert.equal(await page.evaluate(() => window.fixtureHeldReceipt.signal.aborted), true,
            "History denial left the in-flight receipt request alive");
          await expect.poll(() => newestReads.length).toBe(before + 2);
          await expect(transcript).toHaveCount(1);
          await expect(local(message)).toHaveAttribute("data-receipt-state", "queued");
          const row = {...committed.get(id), state: "sent", receipt: {eventKind: "input_received", eventSequence: 60, turnId}};
          await page.evaluate(async ({row, lateStatus}) => {
            window.fixtureHeldReceipt.release(Response.json(lateStatus === 200 ? row : {code: "delivery_forbidden"}, {status: lateStatus}));
            // Wait for the app's fetch, decoder and promise continuation.
            await new Promise(resolve => setTimeout(resolve, 0));
          }, {row, lateStatus});
          await expect(local(message)).toHaveAttribute("data-receipt-state", "queued");
          assert.equal(newestReads.length, before + 2, "stale item reply woke Newest");
          assert.deepEqual([posts.length, drops.length, legacy.length], [lateStatus === 200 ? 1 : 2, 0, 0]);
          committed.set(id, {...committed.get(id), state: "not_sent"});
          await returnToConversation(page);
          await expect(local(message)).toHaveAttribute("data-receipt-state", "not_sent");
        }
        return;
      }
      const newestBefore = newestReads.length;
      const id = await sendOnce("Foreground durable input");
      const queuedAt = Date.now();
      await new Promise(resolve => setTimeout(resolve, 11_000));
      assert.equal(newestReads.length, newestBefore, "the queued receipt alone does not wake Newest");
      assert.equal(posts.length, 1);
      markSent(id, "Foreground durable input", 50);
      await expect.poll(() => newestReads.length, {timeout: 8_000, message: "sent item wakes Newest ahead of the watchdog"})
        .toBe(newestBefore + 1);
      const seen = await observedSent.promise;
      await expect(transcript.getByText("Foreground durable input", {exact: true})).toHaveCount(1);
      await expect(receipts).toHaveCount(0);
      assert(lookups.length >= 2 && lookups.every(value => value === id));
      assert.equal(maxItemReads, 1);
      assert.deepEqual([posts.length, drops.length, legacy.length], [1, 0, 0]);
      console.log(JSON.stringify({queuedToSentObservationMs: seen - queuedAt,
        sentObservationToNewestMs: newestReads.at(-1) - seen, lookups: lookups.length, maxItemReads, posts: posts.length}));

      const settledChecks = itemCount(id);
      const old = holdItem("Older local Send");
      const older = await sendOnce(old.message);
      try {
        await expect.poll(() => old.id).toBe(older);
        const follower = await sendOnce("Waiting follower");
        assert.equal(lookups.at(-1), older, "only the oldest acknowledged Send is checked");
        assert.equal(itemCount(follower), 0);
        const waiting = holdItem("Waiting follower");
        try {
          await local(old.message).getByRole("button", {name: "Drop message", exact: true}).click();
          await expect.poll(() => drops).toEqual([older]);
          // The retained fixture loses the second POST's Drop response.
          // A normal collection is the authority for the committed withdrawal.
          old.release.resolve();
          await returnToConversation(page);
          await expect(local(old.message)).toHaveAttribute("data-receipt-state", "withdrawn");
          await expect.poll(() => waiting.id).toBe(follower);

          await hide(true);
          const stoppedChecks = itemCount(follower);
          await new Promise(resolve => setTimeout(resolve, 1_200));
          assert.equal(itemCount(follower), stoppedChecks, "background receipt check survived leaving the conversation");
          markSent(follower, waiting.message, 51);
          const before = newestReads.length, lists = collectionReads.length;
          history = Promise.withResolvers();
          await hide(false);
          await expect.poll(() => newestReads.length).toBe(before + 1);
          await expect.poll(() => collectionReads.length).toBe(lists + 1);
          await expect(local(waiting.message)).toHaveAttribute("data-receipt-state", "sent");
          waiting.release.resolve(); // Return the older queued reply after the newer list.
          assert.equal(newestReads.length, before + 1, "the sent hint did not interrupt the held Newest");
          await expect(local(waiting.message)).toHaveAttribute("data-receipt-state", "sent");
          history.resolve();
          await expect(transcript.getByText(waiting.message, {exact: true})).toHaveCount(1);
          await expect(local(waiting.message)).toHaveCount(0);
          await expect.poll(() => newestReads.length).toBe(before + 2);
          assert.equal(itemCount(follower), stoppedChecks);
        } finally { waiting.release.resolve(); }
      } finally { old.release.resolve(); }

      revoked = await sendOnce("Revoked foreground check");
      const beforeRevoke = newestReads.length;
      await expect(local("Revoked foreground check")).toHaveCount(0);
      assert.equal(itemCount(revoked), 1);
      await new Promise(resolve => setTimeout(resolve, 1_200));
      assert.equal(itemCount(revoked), 1);
      assert.equal(itemCount(id), settledChecks, "a settled Send was polled again");
      assert.equal(newestReads.length, beforeRevoke, "a denial does not wake Newest");
      assert.deepEqual([posts.length, drops.length, legacy.length], [4, 1, 0]);
      return;
    }
    initial = await mount();
    await initial.draft.fill(message);
    await expect(initial.send).toBeEnabled();
    await initial.send.click();
    await expect.poll(() => posts.length).toBe(1);
    await expect(initial.receipts).toHaveCount(1);
    await expect(initial.receipts.first().locator("span")).toHaveText(message);
    await expect(initial.page.locator("#transcript .message")).toHaveCount(0);
    await initial.draft.fill(message);
    await initial.send.click();
    await initial.draft.fill("Later draft");
    await expect(initial.receipts).toHaveCount(2);
    assert.equal(posts.length, 1, "the second admission waits for the first HTTP receipt");
    first.resolve();
    await expect.poll(() => posts.length).toBe(2);
    assert.notEqual(posts[0].clientUserMessageId, posts[1].clientUserMessageId);
    await initial.receipts.nth(1).getByRole("button", {name: "Drop message", exact: true}).click();
    await expect.poll(() => drops).toEqual([posts[1].clientUserMessageId]);
    second.resolve();
    await initial.page.evaluate(() => window.dispatchEvent(new Event("online")));
    await expect(initial.receipts.nth(1)).toHaveAttribute("data-receipt-state", "withdrawn");
    await expect(initial.draft).toHaveValue("Later draft");
    await initial.draft.fill("Browser closed");
    await initial.send.click();
    await expect.poll(() => posts.length).toBe(3);
    await initial.context.close();
    initial = null;
    const sent = committed.get(posts[0].clientUserMessageId);
    committed.set(sent.clientUserMessageId, {...sent, state: "sent", receipt: {eventKind: "input_received", eventSequence: 50,
      turnId}});
    entries.push({...entries[0], itemId: "event/50/input_received"});

    returned = await mount();
    await expect(returned.receipts).toHaveCount(2);
    await expect(returned.receipts.and(returned.page.locator('[data-receipt-state="queued"]'))).toHaveCount(1);
    await expect(returned.receipts.and(returned.page.locator('[data-receipt-state="withdrawn"]'))).toHaveCount(1);
    await expect(returned.receipts.getByText(message, {exact: true})).toHaveCount(0);
    await expect(returned.receipts.getByText("Browser closed", {exact: true})).toHaveCount(0);
    assert.equal(posts.length, 3, "a new browser observes committed statuses without reissuing");
    history.resolve();
    await expect(returned.page.locator("#transcript .message.user")).toHaveCount(2);
    await expect(returned.receipts.filter({hasText: "Accepted"})).toHaveCount(0);
    const atBottom = () => returned.page.locator("#transcript").evaluate(node =>
      node.scrollHeight > node.clientHeight && node.scrollHeight - node.clientHeight - node.scrollTop <= 2);
    await expect.poll(atBottom).toBe(true);

    await returned.draft.fill("Lost before commit");
    await returned.send.click();
    await expect.poll(() => posts.length).toBe(4);
    await returned.page.evaluate(() => window.dispatchEvent(new Event("online")));
    await expect.poll(() => posts.length, {timeout: 12_000}).toBe(5);
    assert.deepEqual(posts[4], posts[3], "automatic recovery uses the identical private request and UUID");
    assert.deepEqual(lookups.filter((_, index) => lookupPages[index] === returned.page), [posts[3].clientUserMessageId]);
    assert.equal(legacy.length, 0);
    await expect.poll(atBottom).toBe(true);

    working = true;
    await returned.page.evaluate(() => window.dispatchEvent(new Event("online")));
    await returned.draft.fill("Pinned steer");
    await expect(returned.send).toHaveText("Steer now", {timeout: 12_000});
    await expect(returned.send).toBeDisabled();
    await expect(returned.queue).toBeDisabled();
    await returned.queue.dispatchEvent("click");
    await returned.draft.press("Enter");
    await expect(returned.draft).toHaveValue("Pinned steer");
    assert.equal(legacy.length, 0);
    for (const [id, row] of committed) {
      if (row.state === "queued") committed.set(id, {...row, state: "not_sent"});
    }
    await returned.page.evaluate(() => window.dispatchEvent(new Event("online")));
    await expect(returned.send).toBeEnabled();
    await expect(returned.queue).toBeEnabled();
    composerRace = "Pinned steer";
    await returned.send.click();
    await clearComposerRace(returned, "steer");
    await expect(returned.draft).toHaveValue("Pinned steer");
    await returned.send.click();
    await expect.poll(() => legacy.length).toBe(1);
    assert.equal(legacy[0].frontier, steerFrontier);
    assert.equal(legacy[0].body.delivery, "steer");
    await returned.draft.fill("Explicit next");
    await expect(returned.queue).toBeEnabled();
    composerRace = "Explicit next";
    await returned.queue.click();
    await clearComposerRace(returned, "followUp");
    await expect(returned.draft).toHaveValue("Explicit next");
    await returned.queue.click();
    await expect.poll(() => legacy.length).toBe(2);
    assert.equal(legacy[1].frontier, queueFrontier);
    assert.equal(legacy[1].body.delivery, "followUp");
    assert.equal(posts.length, 5);
    await expect(returned.page.getByRole("button", {name: "Resume sending", exact: true})).toHaveCount(0);
    await returned.draft.fill("Unknown legacy attempt");
    await returned.queue.click();
    await expect.poll(() => Boolean(unknownComposerID)).toBe(true);
    await expect(returned.draft).toHaveValue("");
    await expect.poll(() => returned.page.evaluate(id => Object.keys(sessionStorage).some(
      key => key.endsWith(`.unresolved.${id}`)), unknownComposerID)).toBe(true);
    await returned.draft.fill("Draft after grant loss");
    await returned.page.evaluate(() => { document.body.dataset.conversationScope = "f".repeat(64); });
    await expect(returned.receipts).toHaveCount(0);
    await expect(returned.send).toBeDisabled();
    await expect(returned.draft).toHaveValue("Draft after grant loss");
    assert.equal(posts.length, 5);

    await returned.context.close();
    returned = null;
    working = false;
    // Keep an outstanding row so the no-selector Drop still exercises DELETE.
    const waiting = committed.get(posts[2].clientUserMessageId);
    committed.set(waiting.clientUserMessageId, {...waiting, state: "queued"});
    canEnqueue = false;
    sendRights = false;
    returned = await mount();
    const queued = returned.receipts.and(returned.page.locator('[data-receipt-state="queued"]'));
    await expect(queued).toHaveCount(1);
    const drop = queued.first().getByRole("button", {name: "Drop message", exact: true});
    await expect(drop).toBeDisabled();
    await drop.dispatchEvent("click");
    assert.deepEqual(drops, [posts[1].clientUserMessageId], "empty modes grant no DELETE");
    sendRights = true;
    await returned.page.evaluate(() => window.dispatchEvent(new Event("online")));
    await expect(drop).toBeEnabled({timeout: 12_000});
    await returned.draft.fill("Retained while fresh Send is held");
    await expect(returned.send).toBeDisabled();
    await drop.click();
    await expect.poll(() => drops).toEqual([posts[1].clientUserMessageId, posts[2].clientUserMessageId]);
    await expect(queued).toHaveCount(0);
    await expect(returned.draft).toHaveValue("Retained while fresh Send is held");
    assert.equal(posts.length, 5);

    canEnqueue = true;
    const popup = await open(returned.page);
    const reloadText = "Reload opener-backed draft";
    await popup.draft.fill(reloadText);
    await popup.send.click();
    await expect.poll(() => posts.length).toBe(6);
    const saved = posts[5];
    await expect(popup.receipts.getByText("Portal acceptance could not be confirmed.", {exact: true})).toBeVisible();
    const clone = await open(popup.page);
    await clone.draft.fill("Unrelated draft");
    await expect(clone.send).toBeEnabled();
    await expect(clone.receipts.getByText(reloadText, {exact: true})).toHaveCount(0);
    assert.ok(!lookupPages.includes(clone.page) && !postPages.includes(clone.page));
    await clone.page.close();

    reloadAdmissionHeld = false;
    await popup.page.reload();
    await expect.poll(() => posts.length, {timeout: 12_000}).toBe(7);
    assert.deepEqual(posts[6], saved);
    assert.equal(postPages[6], popup.page);
    assert.ok(lookups.includes(saved.clientUserMessageId));
    assert.ok(committed.has(saved.clientUserMessageId));
    await expect(popup.receipts.and(popup.page.locator('[data-receipt-state="queued"]'))).toHaveCount(1);
    history = Promise.withResolvers();
    committed.set(saved.clientUserMessageId, {...committed.get(saved.clientUserMessageId), state: "sent",
      receipt: {eventKind: "input_received", eventSequence: 51}});
    await popup.page.evaluate(() => window.dispatchEvent(new Event("online")));
    await expect(popup.receipts.and(popup.page.locator('[data-receipt-state="sent"]'))).toContainText(reloadText);
    entries.push({itemId: "event/51/input_received", kind: "userMessage", text: reloadText});
    history.resolve();
    await expect(popup.page.locator("#transcript .message.user").getByText(reloadText, {exact: true})).toHaveCount(1);
    await expect(popup.receipts.getByText(reloadText, {exact: true})).toHaveCount(0);

    await popup.draft.fill("Lost at old selection");
    await popup.send.click();
    await expect.poll(() => selectionProbe?.posts).toBe(1);
    currentSelection = "8".repeat(64);
    canEnqueue = false;
    await popup.page.reload();
    await expect.poll(() => lookups.includes(selectionProbe.id)).toBe(true);
    await popup.draft.fill("Successor at new selection");
    await expect(popup.send).toBeDisabled();
    assert.equal(selectionProbe.posts, 1, "a scoped miss without a current selector cannot reissue the head");
    // Regrant the same owner. The head must keep its old selector.
    canEnqueue = true;
    await returnToConversation(popup.page);
    await expect.poll(() => selectionProbe.posts, {timeout: 12_000}).toBeGreaterThanOrEqual(2);
    await popup.send.click();
    await popup.draft.fill("Later draft after changed selection");
    // A prior simulated 409 is insufficient to drain the FIFO. An ordinary
    // return runs the existing recovery before the successor can advance.
    await returnToConversation(popup.page);
    await expect.poll(() => committed.get(selectionProbe.id)?.state, {timeout: 18_000}).toBe("not_sent");
    assert.ok(!posts.some(body => body.message === "Successor at new selection"));
    refusalVisible = true;
    await returnToConversation(popup.page);
    await expect.poll(() => posts.filter(body => body.message === "Successor at new selection").length,
      {timeout: 12_000}).toBe(1);
    const refused = popup.receipts.and(popup.page.locator('[data-receipt-state="not_sent"]'))
      .filter({hasText: "Lost at old selection"});
    await expect(refused).toHaveCount(1);
    await expect(popup.draft).toHaveValue("Later draft after changed selection");
    assert.equal(drops.length, 2);
    assert.equal(legacy.length, 2);

    // The terminal row can roll out of the recent list. Leave the lead before
    // reload, then recover the refusal and the lead's last edited draft.
    const settledPosts = posts.length;
    const oldLookups = lookups.filter(id => id === selectionProbe.id).length;
    await popup.draft.fill("Edited later draft");
    refusalVisible = false;
    const member = popup.page.locator("#codex-member");
    await member.selectOption("implementer0");
    await expect(popup.page.locator("#transcript")).toContainText("Selected member fixture");
    await expect(refused).toHaveCount(0);
    await popup.page.reload();
    await expect(member).toHaveValue("implementer0");
    await expect(popup.page.locator("#transcript")).toContainText("Selected member fixture");
    await expect(refused).toHaveCount(0);
    await member.selectOption("lead");
    await expect(refused).toHaveCount(1);
    await expect(popup.draft).toHaveValue("Edited later draft");
    await returnToConversation(popup.page);
    assert.equal(posts.length, settledPosts);
    assert.equal(lookups.filter(id => id === selectionProbe.id).length, oldLookups);

    await popup.draft.fill(acceptedWinner);
    await popup.send.click();
    await expect.poll(() => Boolean(acceptedWinnerID)).toBe(true);
    currentSelection = "9".repeat(64);
    await popup.page.reload();
    await expect.poll(() => lookups.includes(acceptedWinnerID), {timeout: 12_000}).toBe(true);
    await expect(popup.receipts.getByText(acceptedWinner, {exact: true})).toBeVisible();
    assert.equal(posts.filter(body => body.message === acceptedWinner).length, 1);
    assert.equal(committed.get(acceptedWinnerID).state, "queued");
    assert.equal(drops.length, 2);
    await popup.page.close();

    // Test a visible durable head and a second head that wins during the
    // file request. Old deployments omit the positive release header.
    for (const [id, {receipt, ...row}] of committed) committed.set(id, {...row, state: "not_sent"});
    const fileHeadID = posts[0].clientUserMessageId;
    fileHead = {...committed.get(fileHeadID), state: "queued"};
    committed.set(fileHeadID, fileHead);
    fileFixture = true;
    const mountAttached = async () => {
      const target = await mount();
      // Seed the draft on navigation, after the outgoing page's upload
      // refresh can no longer overwrite it.
      const key = await target.page.locator("body").getAttribute("data-protected-direct-key");
      await target.page.addInitScript(({key, record}) => {
        if (sessionStorage.fixtureAttachmentSeeded) return;
        sessionStorage.fixtureAttachmentSeeded = "1";
        localStorage.setItem(`workspace-portal.protected-uploads.${key}`,
          JSON.stringify([{...record, clientId: record.id, creation: "created"}]));
      }, {key, record:file});
      await target.page.reload();
      await expect(target.page.locator("#message-uploads .codex-attachment")).toContainText("Ready");
      return target;
    };
    const readAttempt = (target, id) => target.page.evaluate(id => {
      const key = document.body.dataset.protectedDirectKey;
      return JSON.parse(sessionStorage.getItem(`workspace-portal.protected-direct.${key}.unresolved.${id}`));
    }, id);
    const attached = await mountAttached();
    try {
      const card = attached.page.locator("#message-uploads .codex-attachment");
      const pending = attached.page.locator(pendingRow);
      await expect(card).toContainText(file.name);
      await expect(card).toContainText("Ready");
      await expect(attached.receipts.and(attached.page.locator('[data-receipt-state="queued"]'))).toHaveCount(1);
      await attached.draft.fill("Editable attached draft");
      await expect(attached.send).toBeDisabled();
      await attached.draft.press("Enter");
      await expect(attached.draft).toHaveValue("Editable attached draft");
      assert.equal(fileAttempts.length, 0);

      committed.set(fileHeadID, {...fileHead, state: "not_sent"});
      await returnToConversation(attached.page);
      await attached.send.click();
      await expect.poll(() => fileAttempts.length).toBe(1);
      await attached.draft.fill("Edit while release is pending");
      fileReply.resolve();
      await expect(attached.page.locator("#message-submission-status")).toBeVisible();
      await expect(card).toContainText("Ready");
      await expect(attached.draft).toHaveValue("Edit while release is pending");
      assert.equal(fileAttempts[0].message, "Editable attached draft");
      await returnToConversation(attached.page);
      await expect(attached.send).toBeDisabled();
      committed.set(fileHeadID, {...fileHead, state: "not_sent"});
      await returnToConversation(attached.page);
      await expect(attached.send).toBeEnabled();
      assert.equal(fileAttempts.length, 1, "a proved release must require a new explicit click");

      await attached.send.click();
      await expect.poll(() => fileAttempts.length).toBe(2);
      await expect(attached.draft).toHaveValue("Edit while release is pending");
      await expect(card).toContainText(file.name);
      const restored = fileAttempts[1];
      assert.notEqual(restored.clientUserMessageId, fileAttempts[0].clientUserMessageId);

      // Old replies can prove no message was sent without proving whether
      // those file references are reusable for a new attempt.
      fileResult = "unproved";
      await attached.send.click();
      await expect.poll(() => fileAttempts.length).toBe(3);
      await expect(card).toHaveCount(0);
      const unproved = fileAttempts[2];
      assert.equal(unproved.message, "Edit while release is pending");
      assert.notEqual(unproved.clientUserMessageId, restored.clientUserMessageId);
      await expect(pending.filter({hasText: unproved.message})).toContainText("1 file");
      assert.equal(await readAttempt(attached, restored.clientUserMessageId), null);
      assert.deepEqual((await readAttempt(attached, unproved.clientUserMessageId)).attachmentIds, [file.id]);
      await attached.draft.fill("Keep draft after terminal file lookup");
      await returnToConversation(attached.page);
      assert.equal(fileAttempts.filter(body => !body.retry).length, 3);
      fileResult = "lookup-rejected";
      await expect(pending.filter({hasText: unproved.message})).toHaveAttribute("data-receipt-state", "failed", {timeout: 12_000});
      assert.equal(await readAttempt(attached, unproved.clientUserMessageId), null);
      await expect(card).toHaveCount(0);
      await expect(attached.draft).toHaveValue("Keep draft after terminal file lookup");
      assert.ok(fileAttempts.some(body => body.retry));
      for (const request of fileAttempts.filter(body => body.retry)) {
        assert.deepEqual(request, {...unproved, retry: true}, "lookup may only reconcile the unresolved file attempt");
      }
      assert.equal(fileAttempts.filter(body => !body.retry).length, 3);
    } finally { await attached.context.close(); }

    durableEnabled = false;
    fileResult = "legacy";
    const withoutDurable = await mountAttached();
    try {
      await withoutDurable.draft.fill("Legacy attached refusal");
      await withoutDurable.send.click();
      await expect.poll(() => fileAttempts.filter(body => !body.retry).length).toBe(4);
      const legacyFile = fileAttempts.filter(body => !body.retry).at(-1);
      await expect(withoutDurable.page.locator(pendingRow).filter({hasText: legacyFile.message}))
        .toHaveAttribute("data-receipt-state", "failed");
      assert.equal(await readAttempt(withoutDurable, legacyFile.clientUserMessageId), null);
      await expect(withoutDurable.page.locator("#message-uploads .codex-attachment")).toHaveCount(0);
      assert.equal(fileAttempts.filter(body => !body.retry).length, 4);
    } finally { await withoutDurable.context.close(); }
  } finally {
    first.resolve(); second.resolve(); history.resolve(); fileReply.resolve();
    await initial?.context.close();
    await returned?.context.close();
  }
}


async function checkProtectedCompletedDeliveryReturn(mount, {scope, inboxScope, selection, threadId, turnId, entries}) {
  const receipt = (ordinal, state, mode = "send") => ({version: 2, scope: inboxScope, mode, sequence: ordinal,
    clientUserMessageId: `40000000-0000-4000-8000-${String(ordinal).padStart(12, "0")}`, state,
    ...(state === "sent" ? {receipt: {
      eventKind: {send: "input_received", steer: "steering_added", queue: "future_turn_queued"}[mode],
      eventSequence: 10 + ordinal, ...(mode !== "queue" ? {turnId} : {}),
    }} : {})});
  const completed = ["send", "queue", "steer", "queue", "steer"].map((mode, index) => receipt(index + 1, "sent", mode));
  const newest = [{...entries[0], itemId: "event/60/input_received"}, ...entries.slice(1)];
  const native = {id: "f".repeat(64), text: "Waiting in the native queue", editable: true};
  const reads = {deliveries: 0, history: 0}, writes = [];
  let holds, mixed = false;
  const gates = [];
  const hold = () => {
    const pair = {deliveries: Promise.withResolvers(), history: Promise.withResolvers()};
    gates.push(pair);
    holds = pair;
    return pair;
  };
  const initial = hold();
  const answer = async (name, route, response) => {
    assert.equal(route.request().method(), "GET");
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], scope);
    reads[name]++;
    const outcome = await holds?.[name].promise;
    // Leaving the selected seat can cancel an already dispatched read.
    return route.fulfill(outcome || response).catch(() => {});
  };
  const {context, page, draft, receipts} = await mount(async context => {
    context.on("request", request => {
      if (!["GET", "HEAD", "OPTIONS"].includes(request.method())) writes.push(request.method());
    });
    await context.addInitScript(() => {
      const probe = window.fixtureCompletedReturn = {first: null, bare: 0};
      probe.sample = () => {
        const panel = document.querySelector("#queue-panel");
        if (document.hidden || !document.querySelector("#codex")?.classList.contains("active") || !panel) return null;
        return {visible: !panel.hidden, bare: panel.hidden ? 0 : [...panel.querySelectorAll(
          'li[data-portal-delivery][data-receipt-state="sent"]')].length};
      };
      const sample = () => {
        const frame = probe.sample();
        if (frame) {
          probe.first ??= frame;
          probe.bare = Math.max(probe.bare, frame.bare);
        }
        requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    });
    await context.route("**/queue", route => route.fulfill({json: mixed ? [native] : []}));
    await context.route("**/deliveries", route => answer("deliveries", route, {json: {version: 2, scope: inboxScope,
      selection, canEnqueue: true, modes: ["send"], entries: mixed ? [...completed,
        receipt(6, "queued"), receipt(7, "not_sent"), receipt(8, "unknown")] : completed}}));
    await context.route("**/thread/page", route => answer("history", route, {
      headers: {"X-Workspace-History-Projection": "public-v1", "X-Workspace-Send-Frontier": selection},
      json: {threadId, entries: newest, status: "idle", hasOlder: true, olderCursor: "older-receipt-page"},
    }));
  });
  const panel = page.locator("#queue-panel"), picker = page.locator("#codex-member");
  const settings = page.getByRole("tab", {name: "Settings", exact: true});
  const messages = page.locator('[data-session-tab="codex"]');
  const transcript = page.locator("#transcript");
  const cleanFrame = {visible: false, bare: 0};
  const painted = () => page.evaluate(() => new Promise(resolve =>
    requestAnimationFrame(() => requestAnimationFrame(() => resolve(window.fixtureCompletedReturn.sample())))));
  const started = (name, before) => expect.poll(() => reads[name]).toBe(before[name] + 1);
  const release = async (wave, name, response) => {
    const path = name === "history" ? "/thread/page" : "/deliveries";
    const pending = page.waitForResponse(item => item.url().endsWith(path));
    wave[name].resolve(response);
    await (await pending).finished();
    return painted();
  };
  const view = hidden => page.evaluate(hidden => {
    if (hidden) Object.defineProperty(document, "hidden", {configurable: true, value: true});
    else delete document.hidden;
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
  const arm = () => page.evaluate(() => { window.fixtureCompletedReturn.first = null; });
  const firstFrame = () => page.evaluate(() => window.fixtureCompletedReturn.first);
  try {
    await started("deliveries", {deliveries: 0});
    await started("history", {history: 0});
    const listFirst = await release(initial, "deliveries");
    await release(initial, "history");
    await expect(transcript.locator(".message.user").first()).toHaveText(/Equal input/);
    await expect(page.locator("#load-older")).toBeVisible();
    await draft.fill("Retained draft while reading the conversation");

    await settings.click();
    let before = {...reads};
    const section = hold();
    await arm();
    await messages.click();
    await started("deliveries", before);
    await started("history", before);
    await expect.poll(firstFrame).toEqual(cleanFrame);
    assert.deepEqual(listFirst, cleanFrame, "a list of five completions without their History must not open Queue");
    // A readable older page still lacks the acceptance events. The failed
    // list must not revive the five completed rows on the next paint.
    assert.deepEqual(await release(section, "history"), cleanFrame);
    assert.deepEqual(await release(section, "deliveries", {status: 503, json: {code: "delivery_unavailable"}}), cleanFrame);
    assert.deepEqual(reads, {deliveries: before.deliveries + 1, history: before.history + 1});

    await view(true);
    before = {...reads};
    const returned = hold();
    await arm();
    await view(false);
    await started("deliveries", before);
    await started("history", before);
    await expect.poll(firstFrame).toEqual(cleanFrame);
    assert.deepEqual(await release(returned, "deliveries"), cleanFrame);
    assert.deepEqual(await release(returned, "history", {status: 503,
      headers: {"X-Workspace-History-Retry": "1"}, json: {}}), cleanFrame);
    assert.deepEqual(reads, {deliveries: before.deliveries + 1, history: before.history + 1});

    await settings.click();
    mixed = true;
    holds = null;
    await messages.click();
    await expect(panel.locator("li").first()).toContainText(native.text);
    await expect(receipts).toHaveCount(3);
    for (const state of ["queued", "not_sent", "unknown"]) {
      await expect(receipts.and(page.locator(`[data-receipt-state="${state}"]`))).toHaveCount(1);
    }
    await expect(receipts.getByRole("button", {name: "Drop message", exact: true}).first()).toBeEnabled();
    await expect(draft).toHaveValue("Retained draft while reading the conversation");
    const nativeRow = panel.getByRole("listitem").filter({hasText: native.text});
    await nativeRow.getByRole("button", {name: "Edit", exact: true}).click();
    const editor = nativeRow.getByRole("textbox", {name: "Message", exact: true});
    await editor.fill("Unsaved queue edit");
    const refreshed = page.waitForResponse(item => item.url().endsWith("/deliveries"));
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    await (await refreshed).finished();
    await painted();
    await expect(editor).toBeFocused();
    await expect(editor).toHaveValue("Unsaved queue edit");
    await nativeRow.getByRole("button", {name: "Cancel", exact: true}).click();
    await settings.click();
    before = {...reads};
    const late = hold();
    await messages.click();
    await started("deliveries", before);
    await started("history", before);
    await picker.selectOption("implementer0");
    await expect(transcript).toContainText("Selected member fixture");
    late.deliveries.resolve();
    late.history.resolve();
    assert.deepEqual(await painted(), cleanFrame);
    await expect(panel).toBeHidden();
    holds = null;
    await picker.selectOption("lead");
    await expect(receipts).toHaveCount(3);
    await page.evaluate(() => { document.body.dataset.conversationScope = "f".repeat(64); });
    await expect(panel).toBeHidden();
    await expect(draft).toHaveValue("Retained draft while reading the conversation");
    assert.equal(await page.evaluate(() => window.fixtureCompletedReturn.bare), 0);
    assert.deepEqual(writes, [], "return and repaint must not issue, renew or withdraw a message");
    console.log("Mounted completed delivery return preserved queue, draft and scope without bare receipt rows or writes");
  } finally {
    for (const wave of gates) {
      wave.deliveries.resolve();
      wave.history.resolve();
    }
    await context.close();
  }
}

async function checkProtectedDurableActiveComposer(page, baseURL, slug) {
  page.setDefaultTimeout(7500);
  await page.clock.install();
  let elapsed = 0;
  const forward = async milliseconds => {
    elapsed += milliseconds;
    await page.clock.fastForward(milliseconds);
  };
  const threadId = "1".repeat(32), turn = "2".repeat(32);
  const scope = "e".repeat(64), inboxScope = "3".repeat(64);
  const steerSelection = "4".repeat(64), queueSelection = "5".repeat(64), plainSelection = "6".repeat(64);
  let plain;
  const target = `${baseURL}/${slug}/`, posts = [], lookups = [], drops = [], legacy = [], rows = new Map();
  const lost = Promise.withResolvers(), lookup = Promise.withResolvers();
  const lateAdmission = Promise.withResolvers();
  const omitted = new Set();
  const deferredIDs = new Set();
  let olderPlainRead, interruptedDrop, waitingAdmission, freshRefusal;
  let active = false, enabled = true, listed = 0, queueReads = 0, origins, endBeforePost = false;
  let issueWins = false, denyCollection = false, denyDrop = false;
  let nativeQueue = [], history = [];
  const repeated = "Identical queued input";
  const user = (seq, event, text) => ({itemId: `event/${seq}/${event}`, kind: "userMessage",
    text, turnId: turn, turnStatus: "completed"});
  const json = (route, value, headers = {}) => route.fulfill({json: value, headers});
  await page.route(url => url.href === target, async route => {
    const response = await route.fetch();
    const body = await response.text();
    return route.fulfill({response, body: body.replace(/<meta name="protected-conversation-binding"/,
      '<meta name="protected-conversation-binding" data-durable-delivery="2"')});
  });
  const checkScope = route => assert.equal(route.request().headers()["x-workspace-conversation-scope"], scope);
  const initialRead = Promise.withResolvers();
  await page.route("**/thread/page", async route => {
    checkScope(route);
    await initialRead.promise;
    return json(route, {threadId, entries: history, status: active ? "active" : "idle", hasOlder: false},
      origins ? {"X-Workspace-History-Queue-Origins": origins} : {});
  });
  await page.route("**/activity", async route => {
    checkScope(route);
    await initialRead.promise;
    return json(route, {threadId, observedAtMs: Date.now() + elapsed, currentState: active ? "working" : "idle",
      currentTurnId: active ? turn : ""}, active ? {
      "X-Workspace-Steer-Frontier": steerSelection, "X-Workspace-Queue-Frontier": queueSelection,
    } : {});
  });
  await page.route("**/queue", route => {
    checkScope(route);
    queueReads++;
    return json(route, nativeQueue.map(({sequence, ...row}) => row),
      nativeQueue.length ? {"X-Workspace-Queue-Sequences": nativeQueue.map(row => row.sequence).join(",")} : {});
  });
  await page.route("**/queue/mutate", route => {
    checkScope(route);
    throw new Error("The browser must not mutate native Queue from a delivery receipt");
  });
  await page.route("**/message", route => {
    checkScope(route);
    const body = route.request().postDataJSON();
    legacy.push(body);
    return route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": "event/57/future_turn_queued"},
      json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered: false}});
  });
  await page.route(url => url.pathname.endsWith("/deliveries") && url.search === "?resolve=missing", route => {
    checkScope(route);
    assert.equal(route.request().method(), "POST");
    const original = posts[4];
    assert.deepEqual(route.request().postDataJSON(), original);
    const row = {version:2, scope:inboxScope, mode:original.mode, clientUserMessageId:original.clientUserMessageId,
      state:"not_sent", sequence:6};
    rows.set(row.clientUserMessageId, row);
    return json(route, row);
  });
  await page.route("**/deliveries{,/**}", async route => {
    checkScope(route);
    const req = route.request(), path = new URL(req.url()).pathname;
    const id = /\/deliveries\/([^/]+)$/.exec(path)?.[1];
    if (req.method() === "GET" && !id) {
      listed++;
      if (denyCollection) return route.fulfill({status:403, json:{code:"delivery_forbidden"}});
      return json(route, {version:2, scope: inboxScope, modes: enabled ? ["send", "steer", "queue"] : ["send"],
        canEnqueue:!active, ...(!active ? {selection: plainSelection} : {}),
        entries:[...(plain ? [plain] : []), ...[...rows.values()].filter(row =>
          !omitted.has(row.clientUserMessageId) &&
          (row.clientUserMessageId !== waitingAdmission?.id || waitingAdmission.reopened) &&
          (row.clientUserMessageId !== posts[0]?.clientUserMessageId || lookup.seen))]});
    }
    if (req.method() === "GET") {
      if (id === plain?.clientUserMessageId) {
        const reply = plain;
        const held = olderPlainRead;
        if (!held || held.started) return json(route, reply);
        held.started = true;
        try {
          await held.release.promise;
          await json(route, reply);
        } catch (error) {
          if (!held.released) throw error;
          // A fresh collection can cancel the superseded exact lookup.
        } finally { held.finished.resolve(); }
        return;
      }
      lookups.push(id);
      if (id === posts[0]?.clientUserMessageId) {
        await lookup.promise;
        lookup.seen = true;
      }
      const row = rows.get(id);
      if (row) return json(route, row);
      assert.ok(deferredIDs.has(id) || id === posts[4]?.clientUserMessageId, "lookup targets only the original saved UUIDs");
      return route.fulfill({status:404, json:{code:"delivery_not_found"}});
    }
    if (req.method() === "DELETE") {
      drops.push(id);
      if (denyDrop) return route.fulfill({status:403, json:{code:"delivery_forbidden"}});
      if (interruptedDrop?.id === id) {
        const held = interruptedDrop;
        if (++held.requests === 1) {
          await held.release.promise;
          return route.abort();
        }
        assert.equal(held.requests, 2, "resume only the original explicit withdrawal");
        assert.equal(rows.get(id).state, "queued", "the first DELETE did not commit");
        await held.commit.promise;
        held.effects++;
      }
      const row = {version:2, scope:inboxScope, clientUserMessageId:id, sequence:posts.length + 1,
        ...rows.get(id), ...(issueWins ? {state:"sent", receipt:{eventKind:"future_turn_queued", eventSequence:34}} :
          {state:"withdrawn"})};
      rows.set(id, row);
      if (interruptedDrop?.id === id && interruptedDrop.denial) {
        await interruptedDrop.denial.promise;
        return route.fulfill({status:403, json:{code:"delivery_forbidden"}});
      }
      return json(route, row);
    }
    assert.equal(req.method(), "POST");
    const body = req.postDataJSON();
    if (body.mode === "send") {
      assert.equal(plain, undefined);
      assert.equal(body.selection, plainSelection);
      assert.equal(body.turnId, undefined);
      assert.equal(body.message, "Earlier plain Send");
      plain = {version:2, scope:inboxScope, mode:"send", clientUserMessageId:body.clientUserMessageId,
        state:"queued", sequence:1};
      return route.fulfill({status:202, json:plain});
    }
    assert.deepEqual(body, {version:2, clientUserMessageId: body.clientUserMessageId, message: body.message,
      selection: body.mode === "steer" ? steerSelection : queueSelection, mode: body.mode,
      ...(body.mode === "steer" ? {turnId:turn} : {})});
    assert.ok(!rows.has(body.clientUserMessageId), "the lost acknowledged admission must only be reconciled");
    posts.push(body);
    if (endBeforePost) return route.fulfill({status:409, json:{code:"delivery_selection_changed"}});
    if (body.message === freshRefusal?.text) {
      await freshRefusal.release.promise;
      return route.fulfill({status:400, json:{code:"delivery_invalid"}});
    }
    const row = {version:2, scope:inboxScope, mode:body.mode, clientUserMessageId:body.clientUserMessageId,
      state:"queued", sequence: posts.length + 1};
    rows.set(row.clientUserMessageId, row);
    if (posts.length === 1) { await lost.promise; return route.abort(); }
    if (body.message === waitingAdmission?.text) {
      waitingAdmission.id = body.clientUserMessageId;
      await waitingAdmission.release.promise;
      return route.abort();
    }
    if (body.message === "Admission reply after denial") await lateAdmission.promise;
    return route.fulfill({status:202, json:row});
  });
  const status = (index, state, receipt) => {
    const id = posts[index].clientUserMessageId;
    rows.set(id, {...rows.get(id), state, ...(receipt ? {receipt} : {})});
  };
  const draft = page.locator("#message-form textarea"), queue = page.locator("#queue-list");
  const pending = queue.locator("[data-portal-delivery]");
  const savedInboxIDs = () => page.evaluate(() => {
    const prefix = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}.`;
    const key = Object.keys(sessionStorage).find(key => key.startsWith(prefix) && key.endsWith(".delivery-v2"));
    return JSON.parse(sessionStorage.getItem(key))?.entries.map(entry => entry.id) || [];
  });
  const steer = page.getByRole("button", {name:"Steer now", exact:true});
  const enqueue = page.getByRole("button", {name:"Queue next", exact:true});
  const refresh = async () => {
    const current = listed;
    await forward(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    await expect.poll(() => listed).toBeGreaterThan(current);
  };
  const click = async (control, value) => {
    await draft.fill(value);
    await control.click();
    await expect(draft).toHaveValue("");
  };
  const checkPlainRequeue = async plainCard => {
    const drop = plainCard.getByRole("button", {name:"Drop message", exact:true});
    const original = plain;
    const show = async state => {
      await expect(plainCard).toHaveAttribute("data-receipt-state", state);
      if (state === "queued") await expect(drop).toBeEnabled();
      else await expect(drop).toHaveCount(0);
    };
    await draft.fill("Keep the draft during plain Send recovery");
    plain = {...original, state:"dispatching"};
    await refresh();
    await show("dispatching");
    for (const state of ["queued", "dispatching"]) {
      olderPlainRead = {release:Promise.withResolvers(), finished:Promise.withResolvers()};
      for (let i = 0; i < 4 && !olderPlainRead.started; i++) await forward(1_100);
      await expect.poll(() => olderPlainRead.started).toBe(true);
      // RetryIntake can restore queued custody after proving nonissue.
      // The collection retains the same admitted ID and sequence.
      plain = {...original, state};
      await refresh();
      await show(state);
      olderPlainRead.released = true;
      olderPlainRead.release.resolve();
      await olderPlainRead.finished.promise;
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      await show(state);
    }
    plain = original;
    await refresh();
    await show("queued");
    await expect(draft).toHaveValue("Keep the draft during plain Send recovery");
    assert.deepEqual(drops, []);
  };
  const checkResumedDrop = async (control, mode, waiting = false) => {
    const text = `${waiting ? "Waiting" : "Acknowledged"} ${mode} withdrawal`;
    const before = posts.length, beforeDrops = drops.length;
    if (waiting) waitingAdmission = {text, release:Promise.withResolvers()};
    await click(control, text);
    await expect.poll(() => posts.length).toBe(before + 1);
    const {clientUserMessageId:id} = posts.at(-1);
    assert.equal(posts.at(-1).mode, mode);
    const card = pending.filter({hasText:text});
    await expect(card).toHaveAttribute("data-receipt-state", waiting ? "submitting" : "queued");
    if (waiting) await expect.poll(savedInboxIDs).toContain(id);
    else await expect.poll(savedInboxIDs).not.toContain(id);
    const laterDraft = `Keep the separate draft after ${text}`;
    await draft.fill(laterDraft);
    const lateDenial = waiting && mode === "steer";
    interruptedDrop = {id, requests:0, effects:0, release:Promise.withResolvers(), commit:Promise.withResolvers(),
      ...(lateDenial && {denial:Promise.withResolvers()})};
    const drop = card.getByRole("button", {name:"Drop message", exact:true});
    await drop.click();
    await expect.poll(() => interruptedDrop.requests).toBe(1);
    assert.equal(rows.get(id).state, "queued");
    assert.equal(interruptedDrop.effects, 0);

    const reloaded = page.reload();
    if (waiting) waitingAdmission.reopened = true;
    await reloaded;
    waitingAdmission?.release.resolve();
    interruptedDrop.release.resolve();
    await forward(1_100);
    await expect.poll(() => interruptedDrop.requests).toBe(2);
    if (waiting) {
      await expect.poll(savedInboxIDs).toContain(id);
      // Even a click event sent directly to the disabled control must
      // respect the request owner of the resumed waiting withdrawal.
      const disabled = await drop.isDisabled();
      await drop.dispatchEvent("click");
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      assert.deepEqual(drops.slice(beforeDrops), [id, id], "the resumed request and same-ID click must not overlap");
      assert.equal(disabled, true);
    } else {
      assert.ok(!(await savedInboxIDs()).includes(id), "acknowledged Drop does not reinsert the posting row");
    }
    assert.equal(posts.length, before + 1, "reload cannot replay the target");
    interruptedDrop.commit.resolve();
    await expect.poll(() => rows.get(id).state).toBe("withdrawn");
    if (lateDenial) await refresh();
    await expect(card.and(queue.locator("[data-receipt-state=queued]"))).toHaveCount(0);
    await expect.poll(savedInboxIDs).not.toContain(id);
    await expect(draft).toHaveValue(laterDraft);
    assert.equal(interruptedDrop.effects, 1);
    assert.equal(posts.length, before + 1, "reload cannot replay the target");
    if (lateDenial) {
      // The collection already settled the marked head. A later denial
      // at DELETE publication must still fence this document.
      await click(enqueue, "Follower after withdrawals");
      await expect.poll(() => posts.length).toBe(before + 2);
      const follower = pending.filter({hasText:"Follower after withdrawals"});
      await expect(follower).toHaveAttribute("data-receipt-state", "queued");
      await draft.fill(laterDraft);
      const rejected = page.waitForResponse(response => response.request().method() === "DELETE" &&
        response.url().endsWith(`/deliveries/${id}`) && response.status() === 403);
      interruptedDrop.denial.resolve();
      await (await rejected).finished();
      await expect(follower).toHaveCount(0);
      await expect(draft).toHaveValue(laterDraft);
      assert.deepEqual(drops.slice(beforeDrops), [id, id], "the late denial is the one resumed DELETE reply");
      assert.equal(posts.length, before + 2);
    }
    interruptedDrop = null;
    waitingAdmission = null;
  };
  const checkFreshRefusal = async (control, mode) => {
    const text = `Definite fresh ${mode} refusal`, newer = `A newer ${mode} draft`;
    const before = posts.length, beforeDrops = drops.length;
    freshRefusal = {text, release:Promise.withResolvers()};
    await click(control, text);
    await expect.poll(() => posts.length).toBe(before + 1);
    const {clientUserMessageId:id} = posts.at(-1);
    assert.equal(posts.at(-1).mode, mode);
    await expect.poll(savedInboxIDs).toContain(id);
    await draft.fill(newer);
    freshRefusal.release.resolve();
    const card = pending.filter({hasText:text});
    await expect(card).toHaveAttribute("data-receipt-state", "not_sent");
    await expect.poll(savedInboxIDs).not.toContain(id);
    await expect(draft).toHaveValue(newer);
    await page.reload();
    await expect(card).toHaveCount(1);
    await expect(card).toHaveAttribute("data-receipt-state", "not_sent");
    await expect(draft).toHaveValue(newer);
    const dismiss = card.getByRole("button", {name: "Dismiss message"});
    await expect(dismiss).toHaveText("×");
    await dismiss.click();
    await expect(card).toHaveCount(0);
    await expect(draft).toHaveValue(newer);
    assert.equal(posts.length, before + 1, "a definite refusal cannot replay");
    assert.equal(drops.length, beforeDrops);
    assert.ok(!lookups.includes(id));
    freshRefusal = null;
  };
  try {
    await page.goto(target);
    await expect.poll(() => listed).toBeGreaterThan(0);
    await draft.fill("Earlier plain Send");
    await expect(page.locator("#message-send")).toBeDisabled();
    await draft.press("Enter");
    await expect(draft).toHaveValue("Earlier plain Send");
    assert.equal(plain, undefined);
    initialRead.resolve();
    await expect(page.locator("#message-send")).toBeEnabled();
    await draft.press("Enter");
    const plainCard = pending.filter({hasText:"Earlier plain Send"});
    await expect(plainCard).toHaveAttribute("data-receipt-state", "queued");
    await expect(modeLabel(plainCard, "Send")).toBeVisible();
    await expect(plainCard.getByText("Waiting for delivery", {exact:true})).toBeVisible();
    await expect(plainCard.getByText("Queue next", {exact:true})).toHaveCount(0);
    await expect(page.locator("#queue-panel").getByRole("heading", {name:"Message delivery", exact:true})).toBeVisible();
    await checkPlainRequeue(plainCard);
    active = true;
    // The added idle observations can leave Activity on its idle cadence.
    await forward(31_000);
    await refresh();
    await expect(steer).toBeVisible();
    await expect.poll(() => queueReads).toBeGreaterThan(0);
    const before = {listed, queueReads};
    await page.evaluate(text => {
      const sample = () => {
        const row = [...document.querySelectorAll("#queue-list > li[data-portal-delivery]")]
          .find(item => item.getClientRects().length && item.innerText.includes(text));
        if (row) window.fixtureFirstQueueFrame = row.innerText;
        else requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    }, repeated);
    await click(enqueue, repeated);
    await expect.poll(() => posts.length).toBe(1);
    // The first admission reply is still held here.
    await expect.poll(() => page.evaluate(() => window.fixtureFirstQueueFrame)).toMatch(/(?:^|\n)Queue next(?:\n|$)/);
    await click(enqueue, repeated);
    await draft.fill("Steer for the original turn");
    await draft.press("Enter");
    await expect(draft).toHaveValue("");
    const expectMixedModes = async () => {
      await expect(pending).toHaveCount(4);
      for (const [index, [mode, body]] of [
        ["Send", "Earlier plain Send"], ["Queue next", repeated], ["Queue next", repeated],
        ["Steer now", "Steer for the original turn"],
      ].entries()) {
        await expect(modeLabel(pending.nth(index), mode)).toBeVisible();
        const text = pending.nth(index).getByText(body, {exact:true});
        await expect(text).toBeVisible();
      }
    };
    await expectMixedModes();
    await expect(pending.filter({hasText:"Steer for the original turn"})).toHaveAttribute("data-receipt-state", "waiting");
    const saved = await page.evaluate(() => {
      const prefix = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}.`;
      const key = Object.keys(sessionStorage).find(key => key.startsWith(prefix) && key.endsWith(".delivery-v2"));
      return JSON.parse(sessionStorage.getItem(key)).entries;
    });
    assert.deepEqual(saved.map(({mode, offer, turn: targetTurn, selection}) => [mode, offer, targetTurn, selection]),
      [["queue", queueSelection, undefined, undefined], ["queue", queueSelection, undefined, undefined],
       ["steer", steerSelection, turn, undefined]]);
    for (const {id} of saved.slice(1)) deferredIDs.add(id);
    assert.deepEqual({listed, queueReads}, before, "capture uses only the existing refresh cadence");
    assert.equal(posts.length, 1, "one admission at a time");
    lost.resolve();
    await expect(pending.filter({hasText:repeated}).first()).toHaveAttribute("data-receipt-state", "unconfirmed");
    await draft.fill("Later draft before the first acknowledgement");
    await page.reload();
    await expect(draft).toHaveValue("Later draft before the first acknowledgement");
    await expect(pending.filter({hasText:repeated})).toHaveCount(2);
    await expectMixedModes();
    await expect(plainCard).toContainText("Waiting for the current turn to finish");
    await expect.poll(() => lookups).toEqual([posts[0].clientUserMessageId]);
    assert.equal(posts.length, 1, "the FIFO waits for exact-ID recovery");
    lookup.resolve();
    await expect.poll(() => posts.map(row => row.mode)).toEqual(["queue", "queue", "steer"]);
    assert.equal(new Set(posts.map(row => row.clientUserMessageId)).size, 3);
    assert.deepEqual(lookups, saved.map(row => row.id), "lookup precedes first issue for each restored capture");
    assert.deepEqual([plain, ...rows.values()].map(({mode, sequence}) => [mode, sequence]),
      [["send", 1], ["queue", 2], ["queue", 3], ["steer", 4]]);
    assert.equal(plain.state, "queued", "all three new admissions precede release of the plain head");
    plain = {...plain, state:"sent", receipt:{eventKind:"input_received", eventSequence:19, turnId:turn}};

    // One queued input was edited before its first Queue read. The other
    // has already been consumed and appears through its original sequence.
    const queued = sequence => ({eventKind:"future_turn_queued", eventSequence:sequence});
    status(0, "sent", queued(20));
    status(1, "sent", queued(24));
    await draft.fill("Keep the later draft through settlement");
    await refresh();
    await expect(pending.filter({hasText:repeated})).toHaveCount(2);
    nativeQueue = [{id:"8".repeat(64), text:repeated, sequence:"18", editable:true},
      {id:"9".repeat(64), text:"Edited before first Queue read", sequence:"20", editable:true}];
    active = false;
    await forward(5_100);
    const nativeEdit = queue.locator("li:not([data-receipt-state])").filter({hasText:"Edited before first Queue read"});
    await expect(nativeEdit.getByText("Queue next", {exact:true})).toBeVisible();
    await expect(nativeEdit.getByRole("button", {name:"Edit", exact:true})).toBeEnabled();
    await expect(pending.filter({hasText:repeated})).toHaveCount(1);
    assert.equal(await queue.getByRole("button", {name:"Edit", exact:true}).count(), 2);
    history = [user(29, "future_turn_edited", "Consumed edited input")];
    origins = "29:24";
    await refresh();
    const chat = page.locator("#transcript .message.user");
    await expect(chat.getByText("Consumed edited input", {exact:true})).toHaveCount(1);
    await expect(chatMode(chat, "Queued")).toBeVisible();
    await expect(pending.filter({hasText:repeated})).toHaveCount(0);
    const originalSteer = pending.filter({hasText:"Steer for the original turn"});
    await expect(originalSteer).toHaveAttribute("data-receipt-state", "queued");
    const originalID = posts[2].clientUserMessageId;
    assert.ok(!(await savedInboxIDs()).includes(originalID), "the retained text is outside the posting FIFO");
    await page.reload();
    await expect(originalSteer).toHaveAttribute("data-receipt-state", "queued");
    await expect(draft).toHaveValue("Keep the later draft through settlement");
    const queuedSteer = rows.get(originalID);
    rows.set(originalID, {...queuedSteer, sequence:40, state:"not_sent"});
    const crossed = page.waitForResponse(response => response.url().endsWith("/deliveries") && response.status() === 200);
    await refresh();
    await (await crossed).finished();
    await expect(originalSteer).not.toHaveAttribute("data-receipt-state", "not_sent");
    // Omit the acknowledgement from the bounded list and return only the
    // original sequence from the scoped exact lookup on a fresh document.
    omitted.add(originalID);
    rows.set(originalID, {...queuedSteer, state:"not_sent"});
    await page.reload();
    await forward(1_100);
    await expect.poll(() => lookups).toContain(originalID);
    await expect(originalSteer).toHaveAttribute("data-receipt-state", "not_sent");
    await expect(originalSteer).toContainText("Use Send to try again.");
    await expect(draft).toHaveValue("Keep the later draft through settlement");
    await draft.fill("");
    const settledLookups = lookups.filter(id => id === originalID).length;
    await page.reload();
    await expect(originalSteer).toHaveCount(1);
    await expect(originalSteer).toHaveAttribute("data-receipt-state", "not_sent");
    await expect(draft).toHaveValue("");
    assert.equal(lookups.filter(id => id === originalID).length, settledLookups, "settled text is restored without reading it again");
    assert.equal(posts.length, 3, "the ended turn never reissues or retargets");

    // The local echo stays handed off even after disappearance from Queue.
    nativeQueue = nativeQueue.slice(0,1);
    await forward(31_000);
    await refresh();
    await expect(pending.filter({hasText:repeated})).toHaveCount(0);
    await expect(queue.getByText(repeated, {exact:true})).toHaveCount(1);

    active = true;
    await forward(31_000);
    await click(enqueue, "Exact Drop target");
    await expect.poll(() => posts.length).toBe(4);
    const card = pending.filter({hasText:"Exact Drop target"});
    await expect(card).toHaveAttribute("data-receipt-state","queued");
    active = false;
    await forward(5_100);
    await refresh();
    issueWins = true;
    await card.getByRole("button", {name:"Drop message", exact:true}).click();
    await expect(card).toHaveAttribute("data-receipt-state","sent");
    await expect(card.getByRole("button", {name:"Drop message", exact:true})).toHaveCount(0);
    issueWins = false;
    assert.deepEqual(drops,[posts[3].clientUserMessageId]);
    assert.deepEqual(legacy,[]);

    // A server-side refusal after authority moves never uses the legacy endpoint.
    active = true;
    await forward(31_000);
    endBeforePost = true;
    await click(steer, "Offer already stale");
    await expect.poll(() => posts.length).toBe(5);
    await refresh();
    await expect.poll(() => lookups).toContain(posts[4].clientUserMessageId);
    assert.equal(posts.length, 5, "a missing receipt cannot replay even while the captured offer is still displayed");
    active = false;
    await forward(5_100);
    await refresh();
    await expect.poll(() => lookups).toContain(posts[4].clientUserMessageId);
    assert.equal(posts.length, 5, "a missing receipt and an ended offer do not replay");
    await draft.fill("Keep editing after the stale offer");
    const stale = pending.filter({hasText:"Offer already stale"});
    await expect(stale).toHaveAttribute("data-receipt-state","not_sent");
    await stale.getByRole("button", {name:"Dismiss message", exact:true}).click();
    await refresh();
    await expect(stale).toHaveCount(0);
    await expect(draft).toHaveValue("Keep editing after the stale offer");
    assert.deepEqual(drops,[posts[3].clientUserMessageId]);
    assert.deepEqual(legacy,[]);

    active = true;
    endBeforePost = false;
    await forward(31_000);
    await click(steer, "Steer in the same turn");
    await expect.poll(() => posts.length).toBe(6);
    const sameTurnSteer = pending.filter({hasText:"Steer in the same turn"});
    await expect(sameTurnSteer).toHaveAttribute("data-receipt-state", "queued");
    const sameTurnID = posts[5].clientUserMessageId;
    await expect.poll(savedInboxIDs).not.toContain(sameTurnID);
    status(5, "sent", {eventKind:"steering_added", eventSequence:30, turnId:"b".repeat(32)});
    await refresh();
    await expect(sameTurnSteer).toHaveAttribute("data-receipt-state", "queued");
    status(5, "sent", {eventKind:"steering_added", eventSequence:30, turnId:turn});
    await refresh();
    await expect(sameTurnSteer).toHaveAttribute("data-receipt-state", "sent");
    history.push(user(30, "steering_added", "Consumed edited input"), user(31, "input_received", "Consumed edited input"));
    await refresh();
    await expect(chat).toHaveCount(3);
    await expect(chat.getByText("Consumed edited input", {exact:true})).toHaveCount(3);
    await expect(chatMode(chat.nth(0), "Queued")).toBeVisible();
    await expect(chatMode(chat.nth(1), "Steer")).toBeVisible();
    await expect(chatMode(chat.nth(2), "Queued").or(chatMode(chat.nth(2), "Steer"))).toHaveCount(0);
    await expect(sameTurnSteer).toHaveCount(0);
    await page.evaluate(() => {
      Object.defineProperty(navigator.clipboard, "writeText", {
        value: async text => { window.fixtureCopiedMessage = text; },
      });
    });
    const copy = chat.nth(1).getByRole("button", {name:"Copy message", exact:true});
    await copy.focus();
    await expect(copy).toBeFocused();
    await copy.press("Enter");
    await expect.poll(() => page.evaluate(() => window.fixtureCopiedMessage)).toBe("Consumed edited input");
    assert.equal(posts.length, 6, "History and Copy cannot reissue an admission");
    await page.reload();
    await expect(sameTurnSteer).toHaveCount(0);

    await click(enqueue, "Queued original before refusal");
    await expect.poll(() => posts.length).toBe(7);
    const queuedText = pending.filter({hasText:"Queued original before refusal"});
    await expect(queuedText).toHaveAttribute("data-receipt-state", "queued");
    await expect.poll(savedInboxIDs).not.toContain(posts[6].clientUserMessageId);
    await draft.fill("Independent Queue draft");
    await page.reload();
    await expect(queuedText).toHaveAttribute("data-receipt-state", "queued");
    status(6, "not_sent");
    await refresh();
    await expect(queuedText).toHaveAttribute("data-receipt-state", "not_sent");
    omitted.add(posts[6].clientUserMessageId);
    await page.reload();
    await expect(queuedText).toHaveCount(1);
    await expect(queuedText).toHaveAttribute("data-receipt-state", "not_sent");
    await expect(modeLabel(queuedText, "Queue next")).toBeVisible();
    await expect(draft).toHaveValue("Independent Queue draft");

    await click(steer, "Admission reply after denial");
    await expect.poll(() => posts.length).toBe(8);
    const lateID = posts[7].clientUserMessageId;
    await draft.fill("Keep the draft after denied delivery access");
    denyCollection = true;
    const denied = page.waitForResponse(response => response.url().endsWith("/deliveries") && response.status() === 403);
    await refresh();
    await (await denied).finished();
    const late = pending.filter({hasText:"Admission reply after denial"});
    await expect(late).toHaveCount(0);
    const acknowledged = page.waitForResponse(response => response.request().method() === "POST" &&
      response.url().endsWith("/deliveries") && response.status() === 202);
    lateAdmission.resolve();
    await (await acknowledged).finished();
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.ok((await savedInboxIDs()).includes(lateID), "the retired callback cannot remove the original waiting entry");
    await expect(late).toHaveCount(0);
    await expect(modeLabel(pending, "Steer now")).toHaveCount(0);
    await expect(draft).toHaveValue("Keep the draft after denied delivery access");
    assert.equal(posts.length, 8);

    denyCollection = false;
    await page.reload();
    await expect(late).toHaveAttribute("data-receipt-state", "queued");
    await expect(draft).toHaveValue("Keep the draft after denied delivery access");
    denyDrop = true;
    const refusedDrop = page.waitForResponse(response => response.request().method() === "DELETE" &&
      response.url().endsWith(`/deliveries/${lateID}`) && response.status() === 403);
    await late.getByRole("button", {name:"Drop message", exact:true}).click();
    await (await refusedDrop).finished();
    await expect(late).toHaveCount(0);
    assert.equal(rows.get(lateID).state, "queued");
    assert.equal(drops.at(-1), lateID);
    assert.equal(posts.length, 8);
    denyDrop = false;
    status(7, "sent", {eventKind:"steering_added", eventSequence:38, turnId:turn});
    await refresh();
    await checkResumedDrop(enqueue, "queue");
    await checkResumedDrop(steer, "steer");
    await checkResumedDrop(enqueue, "queue", true);
    await checkResumedDrop(steer, "steer", true);
    status(12, "sent", {eventKind:"future_turn_queued", eventSequence:45});
    await refresh();
    await checkFreshRefusal(enqueue, "queue");
    await checkFreshRefusal(steer, "steer");
  } finally {
    lost.resolve();
    lookup.resolve();
    lateAdmission.resolve();
    olderPlainRead?.release.resolve();
    interruptedDrop?.release.resolve();
    interruptedDrop?.commit.resolve();
    interruptedDrop?.denial?.resolve();
    waitingAdmission?.release.resolve();
    freshRefusal?.release.resolve();
  }

  enabled = false;
  active = true;
  await page.reload();
  await click(enqueue, "Existing legacy control");
  await expect.poll(() => legacy.length).toBe(1);
  assert.equal(legacy[0].delivery, "followUp");
  assert.equal(legacy[0].retry, false);
  assert.equal(posts.length, 15);
}

async function checkComposerDiscoveryOrder(page, baseURL, slug, outcome) {
  page.setDefaultTimeout(7500);
  const ended = outcome === "ended", reload = outcome === "reload", steerLegacy = ended || reload;
  const idleEnded = outcome === "deferred-idle", postedEnded = outcome === "posted-ended";
  const deferredEnded = outcome === "deferred-ended" || idleEnded;
  const deferredSteer = deferredEnded || postedEnded;
  if (!reload) await page.clock.install();
  let elapsed = 0;
  const forward = async milliseconds => {
    elapsed += milliseconds;
    await page.clock.fastForward(milliseconds);
  };
  const threadId = "1".repeat(32);
  let turn = "2".repeat(32), steerSelection = "4".repeat(64), staleActivity = false, idle = false;
  const scope = "e".repeat(64), inboxScope = "3".repeat(64), selection = "5".repeat(64);
  const target = `${baseURL}/${slug}/`;
  const collection = Promise.withResolvers(), first = Promise.withResolvers(), second = Promise.withResolvers();
  let collectionReads = 0, activityReads = 0, composerEnabled = true, readOnly = false;
  const plainSelection = "8".repeat(64), lastDrop = Promise.withResolvers();
  let earlierId, deferredId, steerId, queuedReply, conflictingReply;
  const releaseLatePost = Promise.withResolvers();
  let latePost, tombstone, reopenedDrop = false, withdrawalEffects = 0;
  const requests = [], drops = [], lookups = [];
  const checked = route => assert.equal(route.request().headers()["x-workspace-conversation-scope"], scope);
  await page.route(url => url.href === target, async route => {
    const response = await route.fetch();
    const body = await response.text();
    return route.fulfill({response, body: body.replace(/<meta name="protected-conversation-binding"/,
      '<meta name="protected-conversation-binding" data-durable-delivery="2"' +
      (reload ? ' data-send-lookup-renewal' : ''))});
  });
  await page.route("**/thread/page", route => {
    checked(route);
    return route.fulfill({headers:idle ? {"X-Workspace-Send-Frontier":plainSelection} : {},
      json:{threadId, entries:[], status:idle ? "idle" : "active", hasOlder:false}});
  });
  await page.route("**/activity", route => {
    checked(route);
    activityReads++;
    return route.fulfill({headers:idle ? {} : {"X-Workspace-Steer-Frontier":steerSelection, "X-Workspace-Queue-Frontier":selection},
      json:{threadId, observedAtMs:Date.now() + elapsed - (staleActivity ? 60_000 : 0),
        currentState:idle ? "idle" : "working", currentTurnId:idle ? "" : turn}});
  });
  await page.route("**/queue", route => route.fulfill({json:[]}));
  // If resolution is temporarily unavailable, explicit withdrawal can
  // still settle the lost submission.
  await page.route(url => url.pathname.endsWith("/deliveries") && url.search === "?resolve=missing", route => {
    checked(route);
    assert.ok(postedEnded);
    assert.equal(route.request().postDataJSON().clientUserMessageId, steerId);
    return route.fulfill({status:503, json:{code:"delivery_unavailable"}});
  });
  await page.route("**/deliveries{,/**}", async route => {
    checked(route);
    const request = route.request(), id = /\/deliveries\/([^/]+)$/.exec(new URL(request.url()).pathname)?.[1];
    const representation = route.request().headers()["x-workspace-delivery-receipts"];
    if (request.method() === "GET" && !id) {
      assert.equal(representation, "queue-sequence");
      collectionReads++;
      await collection.promise;
      return route.fulfill({json:{version:2, scope:inboxScope,
        modes:readOnly ? [] : composerEnabled ? ["send","queue","steer"] : ["send"], canEnqueue:idle && !readOnly,
        ...(idle && !readOnly ? {selection:plainSelection} : {}),
        entries:[conflictingReply, queuedReply].filter(Boolean)}});
    }
    assert.equal(representation, undefined);
    if (request.method() === "GET") {
      lookups.push(id);
      if (reopenedDrop && tombstone?.clientUserMessageId === id) return route.fulfill({json:tombstone});
      if (postedEnded && queuedReply?.mode === "send" && queuedReply.clientUserMessageId === id) {
        return route.fulfill({json:queuedReply});
      }
      return route.fulfill({status:404, json:{code:"delivery_not_found"}});
    }
    if (request.method() === "DELETE") {
      drops.push(id);
      if (postedEnded && id === steerId) {
        if (tombstone) return route.fulfill({json:tombstone});
        tombstone = {version:2, scope:inboxScope, state:"withdrawn", clientUserMessageId:id, sequence:1};
        withdrawalEffects++;
        return route.abort();
      }
      if (postedEnded && id === deferredId) await lastDrop.promise;
      return route.fulfill({json:{version:2, scope:inboxScope, state:"withdrawn", clientUserMessageId:id, sequence:1}});
    }
    assert.equal(request.method(), "POST");
    const body = route.request().postDataJSON();
    requests.push(["inbox", body.message]);
    if (postedEnded && body.mode === "send") {
      assert.equal(body.selection, plainSelection);
      assert.notEqual(body.clientUserMessageId, steerId);
      assert.notEqual(body.clientUserMessageId, deferredId);
      queuedReply = {version:2, scope:inboxScope, mode:"send", state:"queued", clientUserMessageId:body.clientUserMessageId, sequence:3};
      return route.fulfill({status:202, json:queuedReply});
    }
    if (postedEnded && body.clientUserMessageId === steerId) {
      assert.deepEqual(body, {version:2, clientUserMessageId:steerId, message:"Deferred old turn", selection:steerSelection, mode:"steer", turnId:turn});
      assert.equal(latePost, undefined, "the original admission is never posted again");
      latePost = releaseLatePost.promise.then(() => tombstone?.clientUserMessageId === body.clientUserMessageId ? tombstone :
        {version:2, scope:inboxScope, mode:body.mode, state:"queued", clientUserMessageId:body.clientUserMessageId, sequence:1});
      return route.abort();
    }
    assert.equal(body.clientUserMessageId, deferredId);
    assert.deepEqual(body, {version:2, clientUserMessageId:body.clientUserMessageId,
      message:"Later click", selection, mode:"queue"});
    queuedReply = {version:2, scope:inboxScope, mode:"queue", state:"queued", clientUserMessageId:body.clientUserMessageId, sequence:2};
    return route.fulfill({status:202, json:queuedReply});
  });
  await page.route("**/message", async route => {
    checked(route);
    const body = route.request().postDataJSON();
    requests.push([body.retry ? "lookup" : "legacy", body.message]);
    assert.equal(body.delivery, steerLegacy ? "steer" : "followUp");
    assert.equal(route.request().headers()["x-workspace-send-frontier"], steerLegacy ? "4".repeat(64) : selection);
    if (body.message === "Earlier issue") {
      if (body.retry) assert.equal(body.clientUserMessageId, earlierId);
      else earlierId = body.clientUserMessageId;
    }
    const [barrier, sequence] = body.message === "Earlier issue" && !body.retry ? [first, 20] : [second, 24];
    await barrier.promise;
    if (reload && !body.retry) return route.abort();
    if (ended) return route.fulfill({status:503, json:{code:"message_not_sent", notSent:true, retryable:false}});
    const kind = steerLegacy ? "steering_added" : "future_turn_queued";
    return route.fulfill({status:202, headers:{"X-Workspace-Input-Event":`event/${sequence}/${kind}`},
      json:{clientUserMessageId:body.clientUserMessageId, turnId:steerLegacy ? turn : "", steered:steerLegacy}});
  });
  const draft = page.locator("#message-form textarea"), queue = page.getByRole("button",{name:"Queue next",exact:true});
  const steer = page.getByRole("button",{name:"Steer now",exact:true});
  const earlier = steerLegacy ? steer : queue;
  const capture = async (control, text) => { await draft.fill(text); await control.click(); await expect(draft).toHaveValue(""); };
  const savedInbox = () => page.evaluate(() => {
    const prefix = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}.`;
    const key = Object.keys(sessionStorage).find(key => key.startsWith(prefix) && key.endsWith(".delivery-v2"));
    return JSON.parse(sessionStorage.getItem(key)).entries;
  });
  const earlierRows = page.locator("#queue-list");
  const updateActivity = async () => {
    const refreshed = page.waitForResponse(response => response.url().endsWith("/activity"));
    await forward(5_100);
    assert.equal((await refreshed).status(), 200);
  };
  try {
    await page.goto(target);
    await expect.poll(() => collectionReads).toBe(1);
    await capture(earlier, "Earlier issue");
    await expect.poll(() => requests).toEqual([["legacy","Earlier issue"]]);
    if (!reload) {
      await capture(earlier, "Earlier wait");
      await expect(earlierRows).toContainText("Earlier wait");
    }
    const disclosed = page.waitForResponse(response => response.url().endsWith("/deliveries"));
    collection.resolve();
    await (await disclosed).finished();
    const beforeActivity = activityReads;
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await expect.poll(() => activityReads).toBeGreaterThan(beforeActivity);
    if (ended) await capture(queue, "Drop before admission");
    if (deferredSteer) await capture(steer, "Deferred old turn");
    await capture(queue, "Later click");
    const later = earlierRows.locator("[data-portal-delivery]").filter({hasText:"Later click"});
    await expect(later).toHaveCount(1);
    const saved = await savedInbox();
    deferredId = saved.at(-1).id;
    const expired = deferredSteer ? saved[0] : null;
    if (expired) {
      assert.equal(expired.message, "Deferred old turn");
      assert.equal(expired.mode, "steer");
      assert.equal(expired.turn, turn);
      steerId = expired.id;
    }
    assert.ok(saved.every(entry => entry.deferred === true && (entry === expired || entry.mode === "queue" && entry.offer === selection)));
    if (deferredEnded) {
      await draft.fill("Preserved later draft");
      steerSelection = "7".repeat(64);
      await updateActivity();
    }
    assert.deepEqual(requests,[["legacy","Earlier issue"]]);
    if (ended) {
      const drop = earlierRows.locator("[data-portal-delivery]").filter({hasText:"Drop before admission"});
      await drop.getByRole("button",{name:"Drop message",exact:true}).click();
      await expect(drop).toHaveAttribute("data-receipt-state", "withdrawn");
      assert.deepEqual(drops,[saved[0].id]);
      turn = "6".repeat(32);
      await forward(5_100);
      await expect(earlierRows).toContainText("The original turn is no longer active.");
    }
    if (reload) {
      const previous = collectionReads;
      const reopened = page.reload();
      await page.waitForEvent("framenavigated");
      first.resolve();
      await reopened;
      assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0]?.type), "reload");
      await expect.poll(() => collectionReads).toBeGreaterThan(previous);
      await expect.poll(() => requests).toEqual([["legacy","Earlier issue"],["lookup","Earlier issue"]]);
      assert.deepEqual(lookups,[]);
      assert.equal((await savedInbox())[0].id, deferredId);
      second.resolve();
      await expect.poll(() => requests).toEqual([["legacy","Earlier issue"],["lookup","Earlier issue"],["inbox","Later click"]]);
      assert.deepEqual(lookups,[deferredId]);
      await expect(later).toHaveAttribute("data-receipt-state", "queued");
      return;
    }
    first.resolve();
    if (ended) {
      await expect.poll(() => requests).toEqual([["legacy","Earlier issue"],["inbox","Later click"]]);
      await expect(later).toHaveAttribute("data-receipt-state", "queued");
      assert.deepEqual(lookups,[]);
      return;
    }
    await expect(earlierRows.locator("[data-receipt-state=accepted]")).toContainText("Earlier issue");
    await forward(5_100);
    await expect.poll(() => requests).toEqual([["legacy","Earlier issue"],["legacy","Earlier wait"]]);
    assert.equal(requests.length, 2, "the newer inbox capture waits through legacy promotion");
    second.resolve();
    const old = earlierRows.locator("[data-portal-delivery]").filter({hasText:"Deferred old turn"});
    if (postedEnded) {
      await expect.poll(() => requests).toEqual([["legacy","Earlier issue"],["legacy","Earlier wait"],["inbox","Deferred old turn"]]);
      await expect(old).toHaveAttribute("data-receipt-state", "unconfirmed");
      assert.equal((await savedInbox())[0].deferred, undefined);
      turn = "6".repeat(32);
      const before = lookups.length;
      await updateActivity();
      await expect.poll(() => lookups.length).toBeGreaterThan(before);
      await expect(old).toHaveAttribute("data-receipt-state", "unconfirmed");
      assert.ok(lookups.every(id => id === steerId));
      assert.equal(requests.length, 3);
      assert.deepEqual(drops, []);

      // The aware viewer still recognizes the original local UUIDs when
      // Composer is disabled and the active offer has been withdrawn.
      composerEnabled = false;
      readOnly = true;
      idle = true;
      await page.reload();
      const dropOld = old.getByRole("button", {name:"Drop message", exact:true});
      const dropLater = later.getByRole("button", {name:"Drop message", exact:true});
      const dropControls = earlierRows.getByRole("button", {name:"Drop message", exact:true});
      await expect(dropControls).toHaveCount(2);
      await expect(dropControls.first()).toBeDisabled();
      await expect(dropControls.last()).toBeDisabled();
      readOnly = false;
      conflictingReply = {version:2, scope:inboxScope, mode:"queue", state:"queued", clientUserMessageId:steerId, sequence:1};
      await page.reload();
      await expect(dropLater).toBeEnabled();
      await expect(dropOld).toBeDisabled();
      assert.deepEqual(drops, []);
      conflictingReply = undefined;
      await page.reload();
      await expect(dropOld).toBeEnabled();
      await expect(old).toHaveAttribute("data-receipt-state", "unconfirmed");
      await expect(later).toHaveAttribute("data-receipt-state", "waiting");
      await capture(page.getByRole("button", {name:"Send", exact:true}), "Plain Send after withdrawal");
      await draft.fill("Keep a separate draft after mode withdrawal");
      assert.deepEqual((await savedInbox()).slice(0, 2).map(row => row.id), [steerId, deferredId]);
      assert.equal(requests.length, 3);

      await dropOld.click();
      await expect.poll(() => drops).toEqual([steerId]);
      await expect(old).toHaveAttribute("data-receipt-state", "withdrawal_unconfirmed");
      const dropIntent = (await savedInbox()).find(entry => entry.id === steerId);
      assert.equal(dropIntent?.dropRequested, true);
      assert.equal(requests.length, 3, "the lost DELETE cannot release the follower");
      const recovered = page.reload();
      // The original POST reached the wire before the DELETE. Model its
      // deferred server admission against the already committed tombstone.
      reopenedDrop = true;
      await recovered;
      releaseLatePost.resolve();
      assert.deepEqual(await latePost, {version:2, scope:inboxScope, state:"withdrawn", clientUserMessageId:steerId, sequence:1});
      await expect.poll(async () => (await savedInbox()).map(row => row.id)).not.toContain(steerId);
      await expect(draft).toHaveValue("Keep a separate draft after mode withdrawal");
      assert.equal(withdrawalEffects, 1);
      assert.equal(requests.length, 3, "the later Send still waits behind the deferred Queue");
      await dropLater.click();
      await expect.poll(() => drops).toEqual([steerId, deferredId]);
      assert.equal(requests.length, 3, "a held withdrawal reply does not release the FIFO");
      lastDrop.resolve();
      await expect.poll(() => requests).toEqual([
        ["legacy","Earlier issue"], ["legacy","Earlier wait"], ["inbox","Deferred old turn"],
        ["inbox","Plain Send after withdrawal"],
      ]);
      await expect(earlierRows.locator("[data-receipt-state=queued]")).toContainText("Plain Send after withdrawal");
      await expect(draft).toHaveValue("Keep a separate draft after mode withdrawal");
      assert.ok(lookups.every(id => id === steerId || id === deferredId || id === queuedReply.clientUserMessageId));
      assert.deepEqual(drops, [steerId, deferredId]);
      return;
    }
    if (deferredEnded) {
      await expect(earlierRows.locator("[data-receipt-state=accepted]").filter({hasText:"Earlier wait"})).toHaveCount(1);
      await expect(old).toHaveAttribute("data-receipt-state", "waiting");
      turn = "6".repeat(32);
      staleActivity = true;
      await updateActivity();
      await expect(old).toHaveAttribute("data-receipt-state", "waiting");
      assert.equal(requests.length, 2);
      staleActivity = false;
      idle = idleEnded;
      if (idle) {
        const newest = page.waitForResponse(response => response.url().endsWith("/thread/page"));
        await page.evaluate(() => window.dispatchEvent(new Event("online")));
        assert.equal((await newest).status(), 200);
      } else {
        await updateActivity();
      }
      await expect(old).toHaveAttribute("data-receipt-state", "not_sent");
      if (idle) {
        assert.equal(requests.length, 2);
        idle = false;
        await updateActivity();
        // Queue continues through its existing scoped collection refresh.
        for (let n = 0; n < 3 && requests.length === 2; n++) await forward(5_100);
      }
      assert.ok((await savedInbox()).every(entry => entry.id !== steerId));
    }
    await expect.poll(() => requests).toEqual([["legacy","Earlier issue"],["legacy","Earlier wait"],["inbox","Later click"]]);
    await expect(later).toHaveAttribute("data-receipt-state", "queued");
    if (deferredEnded) {
      await expect(draft).toHaveValue("Preserved later draft");
      await page.reload();
      await expect(old).toHaveAttribute("data-receipt-state", "not_sent");
      await expect(old).toContainText("Deferred old turn");
      await expect(draft).toHaveValue("Preserved later draft");
      assert.equal(requests.length, 3);
      assert.deepEqual(lookups, []);
      assert.deepEqual(drops, []);
    }
  } finally { collection.resolve(); first.resolve(); second.resolve(); lastDrop.resolve(); releaseLatePost.resolve(); }
}

async function checkProtectedPendingLead(page, baseURL, slug) {
  const threadId = "a".repeat(32);
  let turnId = "b".repeat(32);
  const text = "Repeat <em>the message</em>";
  const incoming = (sequence, message, kind = "input_received") => ({
    itemId: `event/${sequence}/${kind}`, kind: "userMessage", text: message, turnId, turnStatus: "completed",
  });
  const entries = [incoming(3, text)];
  const calls = [];
  let working = false, scope, releasePost, releaseHistory, releaseQueue, nativeQueue = [];
  const burst = new Map();
  await page.clock.install();
  await page.route("**/thread/page", async route => {
    scope = route.request().headers()["x-workspace-conversation-scope"];
    assert.match(scope, /^[0-9a-f]{64}$/);
    if (releaseHistory) await releaseHistory.promise;
    await route.fulfill({json: {threadId, entries, status: working ? "active" : "idle", hasOlder: false, olderCursor: null},
      headers: working ? {} : {"X-Workspace-Send-Frontier": "f".repeat(64)}});
  });
  await page.route("**/activity", async route => {
    const observedAtMs = await page.evaluate(() => Date.now());
    await route.fulfill({json: {threadId, observedAtMs, currentState: working ? "working" : "idle",
      currentTurnId: working ? turnId : ""}, headers: working ? {"X-Workspace-Steer-Frontier": "c".repeat(64),
        "X-Workspace-Queue-Frontier": "d".repeat(64)} : {}});
  });
  await page.route("**/queue", async route => {
    if (releaseQueue) await releaseQueue.promise;
    await route.fulfill({json: nativeQueue.map(({sequence, ...row}) => row),
      headers: nativeQueue.length ? {"X-Workspace-Queue-Sequences": nativeQueue.map(row => row.sequence).join(",")} : {}});
  });
  await page.route("**/message", async route => {
    const request = route.request(), body = request.postDataJSON();
    assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
    const sequence = 8 + 4 * calls.length;
    const issuedTurn = turnId;
    calls.push(body);
    if (working) {
      const gate = Promise.withResolvers();
      burst.set(body.message, gate);
      await gate.promise;
    } else await releasePost.promise;
    const kind = body.delivery === "steer" ? "steering_added" :
      body.delivery === "followUp" ? "future_turn_queued" : "input_received";
    await route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": `event/${sequence}/${kind}`}, json: {clientUserMessageId: body.clientUserMessageId,
      turnId: body.delivery === "steer" ? issuedTurn : "", steered: body.delivery === "steer"}});
  });
  const refreshNewest = async () => {
    const response = page.waitForResponse(reply => reply.url().endsWith("/thread/page"));
    void response.catch(() => {});
    await page.clock.fastForward(250);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    assert.equal((await response).status(), 200);
  };
  await page.goto(`${baseURL}/${slug}/`);
  const draft = page.locator("#message-form textarea"), rows = page.locator("#transcript .message.user");
  const receipt = page.locator(pendingRow), preview = receipt.locator("span");
  const check = page.getByRole("button", {name: "Check delivery", exact: true});
  const send = async (value, label = "Send") => {
    releasePost = Promise.withResolvers();
    await draft.fill(value);
    await page.getByRole("button", {name: label, exact: true}).click();
    await expect(preview).toHaveText(value);
    await expect(receipt.locator(".muted")).toHaveText("Sending…");
    await expect(check).toBeHidden();
  };
  await expect(rows).toHaveText([text]);
  await send(text);
  await page.evaluate(selector => { window.fixturePendingRow = document.querySelector(selector); }, pendingRow);
  await expect(page.locator("#queue-panel")).toBeVisible();
  await expect(page.locator("#message-receipts")).toHaveCount(0);
  await page.clock.fastForward(8000);
  await expect(preview).toHaveText(text);
  await expect(receipt.locator("em")).toHaveCount(0);
  assert.equal(calls.length, 1);
  await refreshNewest();
  await expect(preview).toHaveText(text);
  releaseHistory = Promise.withResolvers();
  releasePost.resolve();
  await expect(receipt).toHaveAttribute("data-receipt-state", "accepted");
  await expect(preview).toHaveText(text);
  assert.equal(await receipt.evaluate(node => node === window.fixturePendingRow), true);
  await expect(draft).toHaveValue("");
  await expect(rows).toHaveText([text]);
  entries.push(incoming(8, text));
  releaseHistory.resolve();
  // The forced refresh after the receipt may have arrived before the gate.
  await refreshNewest();
  await expect(rows).toHaveText([text, text]);
  await expect(preview).toHaveCount(0);

  await send(text);
  await refreshNewest();
  await expect(preview).toHaveText(text);
  entries.push(incoming(12, text));
  await refreshNewest();
  await expect(rows).toHaveText([text, text, text]);
  await expect(preview).toHaveText(text);
  await expect(check).toBeHidden();
  await draft.fill("A later draft");
  releasePost.resolve();
  await expect(receipt).toHaveCount(0);
  await expect(draft).toHaveValue("A later draft");

  working = true;
  const activeOffer = page.waitForResponse(response => response.url().endsWith("/activity") &&
    response.headers()["x-workspace-steer-frontier"] === "c".repeat(64));
  await page.clock.fastForward(30_100);
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await activeOffer;
  await refreshNewest();
  await expect(page.getByRole("button", {name: "Steer now", exact: true})).toBeVisible();
  const raw = "Keep fixture-secret private", nextSteer = "Another steer", firstQueued = "First queued", nextQueued = "Next queued";
  await send(raw, "Steer now");
  const capture = async (value, label) => {
    await draft.fill(value);
    await page.getByRole("button", {name: label, exact: true}).click();
    await expect(draft).toHaveValue("");
  };
  await capture(nextSteer, "Steer now");
  await capture(firstQueued, "Queue next");
  await capture("Drop this queued draft", "Queue next");
  await capture(nextQueued, "Queue next");
  await receipt.filter({hasText: "Drop this queued draft"}).getByRole("button", {name: "Drop message", exact: true}).click();
  await expect(preview).toHaveText([raw, nextSteer, firstQueued, nextQueued]);
  assert.equal(calls.length, 3);
  const release = async (message, count) => {
    await expect.poll(() => burst.has(message)).toBe(true);
    burst.get(message).resolve();
    if (count) {
      await page.clock.fastForward(5_500);
      await expect.poll(() => calls.length).toBe(count);
    }
  };
  entries.push(incoming(16, "Keep <redacted:secret> private", "steering_added"));
  await release(raw, 4);
  // The next dispatch can cancel the receipt's Newest request. Refresh
  // after that dispatch is held so the transcript assertions see the reply.
  await refreshNewest();
  await expect(rows.last()).toContainText("redacted:secret");
  await expect(receipt.filter({hasText: raw})).toHaveCount(0);
  entries.push(incoming(20, nextSteer, "steering_added"));
  await release(nextSteer, 5);
  await refreshNewest();
  await expect(rows.last().locator(".message-text")).toHaveText(nextSteer);
  await expect(receipt.filter({hasText: nextSteer})).toHaveCount(0);

  releaseQueue = Promise.withResolvers();
  await release(firstQueued, 6);
  await expect(receipt.filter({hasText: firstQueued}).locator("span")).toHaveText(firstQueued);
  nativeQueue = [{id: "e".repeat(64), sequence: "24", text: firstQueued, editable: true},
    {id: "f".repeat(64), sequence: "28", text: nextQueued, editable: true}];
  const queue = page.locator("#queue-list");
  const earlyQueue = page.waitForResponse(response => response.url().endsWith("/queue") &&
    response.headers()["x-workspace-queue-sequences"] === "24,28");
  releaseQueue.resolve();
  await earlyQueue;
  // The native row can arrive while its receipt is still held. Only the
  // exact event anchor can retire the local row, even when the text matches.
  await expect(queue.locator("li:not([data-receipt-state]) > div:first-child > span")).toHaveText([firstQueued, nextQueued]);
  await expect(receipt.filter({hasText: nextQueued})).toHaveAttribute("data-receipt-state", "sending");
  await release(nextQueued);
  await expect(receipt).toHaveCount(0);
  await expect(queue.locator("li > div:first-child > span")).toHaveText([firstQueued, nextQueued]);
  await expect(queue.getByRole("button", {name: "Remove", exact: true})).toHaveCount(2);
  await expect(page.locator("body")).not.toContainText("fixture-secret");
  assert.deepEqual(calls.map(body => [body.message, body.delivery, body.retry]), [[text, undefined, false],
    [text, undefined, false], [raw, "steer", false], [nextSteer, "steer", false],
    [firstQueued, "followUp", false], [nextQueued, "followUp", false]]);
  assert.equal(new Set(calls.map(body => body.clientUserMessageId)).size, 6);

  const beforeTurnChange = "Steer already in flight", repeated = "//Same pinned text in a later turn";
  await capture(beforeTurnChange, "Steer now");
  await expect.poll(() => burst.has(beforeTurnChange)).toBe(true);
  await capture(repeated, "Steer now");
  const waitingID = await page.evaluate(() => {
    const target = document.body.dataset.protectedDirectKey;
    return JSON.parse(sessionStorage.getItem(`workspace-portal.protected-direct.${target}.order`)).entries[0].id;
  });
  const stranding = receipt.filter({hasText: "The original turn is no longer active."});
  entries.push(incoming(32, beforeTurnChange, "steering_added"));
  turnId = "e".repeat(32);
  await release(beforeTurnChange);
  await page.clock.fastForward(5_500);
  await expect(stranding).toContainText(repeated);
  assert.equal(calls.length, 7, "the waiting Steer was never issued against another turn");

  await capture(repeated, "Steer now");
  await expect.poll(() => calls.length).toBe(8);
  assert.equal(calls[7].delivery, "steer");
  assert.equal(calls[7].retry, false);
  assert.notEqual(calls[7].clientUserMessageId, waitingID);
  await draft.fill("Preserve an independent draft");
  const unsent = page.locator(`${pendingRow}[data-receipt-state="waiting"]`).filter({hasText: repeated});
  await unsent.getByRole("button", {name: "Drop message", exact: true}).click();
  await expect(unsent).toHaveCount(0);
  await expect(draft).toHaveValue("Preserve an independent draft");
  entries.push(incoming(36, repeated, "steering_added"));
  await release(repeated);
  await expect(receipt).toHaveCount(0);
  assert.equal(calls.length, 8);
}

async function checkProtectedComposer(page, baseURL, slug) {
  const calls = [];
  const pageErrors = [];
  page.on("pageerror", error => pageErrors.push(error.message));
  page.setDefaultTimeout(5000);
  let activityReads = 0;
  let queueReads = 0;
  let queueFailure = 0;
  const timelyQueue = Promise.withResolvers();
  let queued = [{id: "e".repeat(64), text: "literal <em>queued</em>", editable:true}];
  const turn = "d".repeat(32), threadId = "a".repeat(32);
  const firstPage = Promise.withResolvers();
  let idle = false, measured = false, bound = false, stopped = false, retained = false;
  const toolRows = [
    {itemId: "event/15/tool_started", kind: "tool", text: "Tool started", turnId: turn, summary: "Tool", activity: {}},
    {itemId: "event/16/tool_finished", kind: "tool", text: "Tool finished", turnId: turn, summary: "Tool", activity: {}},
  ];
  const stops = [], finishStop = Promise.withResolvers();
  await page.setViewportSize({width: 390, height: 844});
  await page.clock.install();
  await page.route("**/thread/page", async route => {
    await firstPage.promise;
    return route.fulfill({json: {threadId, status: idle ? "idle" : "active", hasOlder: false, olderCursor: null,
      entries: idle ? [
        {itemId: "event/12/input_received", kind: "userMessage", text: "Protected first message", turnId: turn, turnStatus: "completed"},
        ...toolRows.map(tool => ({...tool, turnStatus: "completed"})),
        {itemId: `${turn}/0`, kind: "agentMessage", text: "Completed response", turnId: turn, turnStatus: "completed"},
      ] : [{itemId: "event/12/input_received", kind: "userMessage", text: "First message"}, ...toolRows]}});
  });
  await page.route("**/activity", async route => {
    activityReads++;
    bound ||= /^[0-9a-f]{64}$/.test(route.request().headers()["x-workspace-conversation-scope"]);
    const observedAtMs = await page.evaluate(() => Date.now());
    const timing = measured ? {startedAtMs: observedAtMs - 12_000, stateSinceMs: observedAtMs - 6_000,
      coverageStartMs: observedAtMs - 20_000, coverageComplete: true, workingMs: 12_000,
      idleMs: 6000, messages: 1, toolCalls: 2} : {};
    return route.fulfill({json: {threadId, currentState: idle ? "idle" : "working", observedAtMs,
      currentTurnId: idle ? "" : turn, ...timing}, headers: idle ? {} : {
      ...(retained ? {} : {"X-Workspace-Queue-Frontier": "b".repeat(64)}),
      ...(measured ? {"X-Workspace-Turn-Counts": "1"} : {}),
      "X-Workspace-Steer-Frontier": "c".repeat(64),
      ...(stopped ? {} : {"X-Workspace-Stop-Frontier": "d".repeat(32)}),
    }});
  });
  await page.route("**/interrupt", async route => {
    const request = route.request();
    stops.push({body: request.postDataJSON(), frontier: request.headers()["x-workspace-stop-frontier"]});
    await finishStop.promise;
    stopped = true;
    return route.fulfill({json: {goalPaused: true, interrupted: true}});
  });
  await page.route("**/queue", async route => {
    switch (++queueReads) {
      case 1:
        return route.fulfill({status: 503, json: {error: "Queue unavailable"}});
      case 2:
        await timelyQueue.promise;
        break;
    }
    if (queueFailure) return route.fulfill({status: queueFailure, json: {error: "Queue unavailable"}});
    const sequences = queued.map(({id}) => id[0] === "e" ? "13" : id[0] === "9" ? "17" : "19");
    return route.fulfill({json: queued, headers: {"X-Workspace-Queue-Sequences": sequences.join(",")}});
  });
  const reply = (route, operation) => {
    const req = route.request(), body = req.postDataJSON();
    assert.equal(req.headers()["x-workspace-send-renewal"], undefined);
    const scope = req.headers()["x-workspace-conversation-scope"];
    assert.match(scope, /^[0-9a-f]{64}$/);
    calls.push({operation, body, frontier:req.headers()["x-workspace-send-frontier"], scope});
    if (retained && body.delivery === "followUp" && !body.retry) {
      return route.fulfill({status: 503, json: {code: "message_not_sent", notSent: true, retryable: false}});
    }
    if (body.retry || body.action === "withdraw" || body.delivery === "steer") {
      if (body.action === "withdraw") queued = [];
      if (body.delivery === "followUp") queued.push({id: "9".repeat(64), text: body.message, editable: false});
      const accepted = body.delivery === "followUp" ? "event/17/future_turn_queued" :
        body.delivery === "steer" ? "event/18/steering_added" : "";
      return route.fulfill({status: 202, headers: accepted ? {"X-Workspace-Input-Event": accepted} : {},
        json: {clientUserMessageId: body.clientUserMessageId,
        turnId: body.delivery === "steer" ? turn : "", steered: body.delivery === "steer"}});
    }
    return route.fulfill({status: 409, json:{code:"message_pending", pending:true,
      clientUserMessageId:body.clientUserMessageId, delivery:body.delivery || ""}});
  };
  await page.route("**/message", route => reply(route, "message"));
  await page.route("**/queue/mutate", route => reply(route, "edit queue"));
  const firstQueue = page.waitForResponse(response => response.url().endsWith("/queue") && response.status() === 503);
  await page.goto(`${baseURL}/${slug}/`);
  const message = page.locator("#message-form textarea");
  const check = page.getByRole("button", {name: "Check delivery", exact:true});
  const ordinary = await page.request.get(`${baseURL}/fixture/ordinary-composer`);
  assert.equal(ordinary.status(), 200);
  const controls = await page.evaluate(html => {
    const formShape = doc => {
      const form = doc.querySelector("#message-form");
      const textarea = form.elements.message;
      const queue = doc.getElementById("queue-panel");
      return {
        queue: [queue.tagName, queue.className, queue.parentElement.className,
          queue.querySelector("#queue-list").tagName,
          Boolean(queue.compareDocumentPosition(form) & Node.DOCUMENT_POSITION_FOLLOWING)],
        label: textarea.getAttribute("aria-label"), placeholder: textarea.placeholder, rows: textarea.rows,
        actions: [...form.querySelectorAll(".chat-actions button")].filter(button =>
          ["message-send", "message-queue", "interrupt"].includes(button.id)).map(button => ({
          id: button.id, type: button.type, style: button.className, parent: button.parentElement.className,
        })),
        statusSlots: ["message-submission-status", "message-stop-status"].map(id =>
          doc.getElementById(id)?.getAttribute("role")),
      };
    };
    return [formShape(document), formShape(new DOMParser().parseFromString(html, "text/html"))];
  }, await ordinary.text());
  assert.deepEqual(controls[0], controls[1]);
  await expect(message).toHaveAccessibleName("Message");
  await message.fill("Keep editing");
  await message.press("Shift+Enter");
  await expect(message).toHaveValue("Keep editing\n");
  assert.equal(await message.evaluate(node => node.dispatchEvent(new KeyboardEvent("keydown", {
    key: "Enter", bubbles: true, cancelable: true, isComposing: true,
  }))), true);
  assert.equal(calls.length, 0, "Shift+Enter and IME confirmation did not submit");
  await expect(page.locator("body")).toHaveAttribute("data-protected-composer", "true");
  await expect(page.locator("#codex-status")).toHaveText("Working");
  await expect(page.locator("#codex-work-label")).toHaveText("Working");
  await expect(page.locator("#codex-work-counts")).toBeEmpty();
  await expect(page.locator("#codex-duration")).toBeHidden();
  await expect(page.locator("#transcript .message")).toHaveCount(0);
  assert.equal(bound, true);

  const panel = page.locator("#queue-panel");
  const queueRetry = page.locator("#queue-retry");
  await firstQueue;
  await expect.poll(() => queueReads).toBe(1);
  await expect(queueRetry).toBeHidden();
  await expect(panel).toBeHidden();
  await page.clock.fastForward(5_100);
  await expect.poll(() => queueReads).toBe(2);
  timelyQueue.resolve();
  await expect(panel.getByRole("heading", {name: "Message delivery", exact:true})).toBeVisible();
  await expect(panel.locator("#queue-wait")).toContainText("Waiting for this turn to finish");
  await expect(panel.locator("li")).toContainText("literal <em>queued</em>");
  await expect(panel.locator("em")).toHaveCount(0);
  await expect(panel.getByRole("button", {name: "Start next"})).toHaveCount(0);
  firstPage.resolve();
  await expect(page.locator("#transcript .message.user")).toHaveText("First message");
  await expect(page.locator("#transcript .message.event")).toHaveCount(0);
  await page.getByRole("tab", {name: "Activity", exact: true}).click();
  await expect(page.locator("#transcript .message")).toHaveText(["Tool started", "Tool finished"]);
  await page.getByRole("tab", {name: "All", exact: true}).click();
  await expect(page.locator("#transcript .message")).toHaveCount(3);
  await page.getByRole("tab", {name: "Messages", exact: true}).click();

  queueFailure = 404;
  const staleQueue = page.waitForResponse(response => response.url().endsWith("/queue") && response.status() === 404);
  await page.clock.fastForward(5_100);
  await staleQueue;
  await expect(panel.locator("li")).toContainText("literal <em>queued</em>");
  await expect(queueRetry).toBeHidden();
  await page.clock.fastForward(30_100);
  await expect(queueRetry).toBeVisible();
  await expect(page.locator("#queue-status span")).toHaveText(
    "Queued messages could not be refreshed. The last result may be out of date.");
  await expect(panel.locator("li")).toContainText("literal <em>queued</em>");
  queueFailure = 0;
  await queueRetry.click();
  await expect(queueRetry).toBeHidden();
  await expect(panel.locator("li")).toContainText("literal <em>queued</em>");

  await message.fill("queue work");
  try {
    await page.getByRole("button", {name:"Queue next", exact:true}).click();
  } catch (error) {
    throw new Error(`queue offer unavailable after ${activityReads} activity reads: ${pageErrors.join("; ")}; ${await page.locator("#conversation-connection").textContent()}`,
      {cause: error});
  }
  await expect.poll(() => calls.length).toBeGreaterThanOrEqual(1);
  assert.equal(calls[0].body.delivery, "followUp");
  assert.equal(calls[0].frontier, "b".repeat(64));
  await message.fill("keep this separate draft");
  await driveReceiptChecks(page, () => calls.length, 2);
  await expect(check).toBeHidden();
  await expect(panel.getByText("queue work", {exact: true})).toHaveCount(1);
  await expect(page.locator(pendingRow)).toHaveCount(0);
  assert.deepEqual(calls[1], {...calls[0], body:{...calls[0].body, retry:true}});
  await expect(message).toHaveValue("keep this separate draft");

  await panel.getByRole("button", {name:"Edit", exact:true}).click();
  const edit = panel.getByRole("textbox", {name:"Message", exact:true});
  await expect(edit).toHaveValue("literal <em>queued</em>");
  const editingRow = panel.locator("li").filter({has:edit});
  await expect(editingRow.getByText("Queue next", {exact:true})).toBeVisible();
  await edit.fill("Keep the queue edit through refresh");
  const reread = page.waitForResponse(response => response.url().endsWith("/queue"));
  queued.push({id: "f".repeat(64), text: "Another queued message", editable: false});
  await page.clock.fastForward(5_100);
  await reread;
  await expect(edit).toHaveValue("Keep the queue edit through refresh");
  await expect(edit).toBeFocused();
  await expect(editingRow.getByText("Queue next", {exact:true})).toBeVisible();
  await expect(panel.getByText("Another queued message", {exact: true})).toHaveCount(1);
  queued.pop();
  const restored = page.waitForResponse(response => response.url().endsWith("/queue"));
  await page.clock.fastForward(5_100);
  await restored;
  await expect(panel.getByText("Another queued message", {exact: true})).toHaveCount(0);
  await edit.fill("/retry");
  await panel.getByRole("button", {name:"Save", exact:true}).click();
  assert.equal(calls.length, 2, "command-like queue text entered the protected transport");
  await edit.fill("replace the queued message");
  await panel.getByRole("button", {name:"Save", exact:true}).click();
  await driveReceiptChecks(page, () => calls.length, 4);
  await expect(check).toBeHidden();
  assert.deepEqual(calls[3], {...calls[2], body:{...calls[2].body, retry:true}});
  assert.equal(calls[2].body.queuedSubmissionId, "e".repeat(64));
  assert.equal(calls[2].body.message, "replace the queued message");
  assert.notEqual(calls[2].body.clientUserMessageId, calls[0].body.clientUserMessageId);
  await expect(message).toHaveValue("keep this separate draft");

  await panel.locator("li").filter({hasText: "literal <em>queued</em>"})
    .getByRole("button", {name:"Remove", exact:true}).click();
  await expect(panel.getByText("literal <em>queued</em>", {exact: true})).toHaveCount(0);
  assert.equal(calls[4].body.action, "withdraw");
  assert.equal(Object.hasOwn(calls[4].body, "message"), false);
  await expect(page.getByRole("button", {name:"Steer now", exact:true})).toBeEnabled();
  await message.press("Enter");
  await expect(message).toHaveValue("");
  assert.equal(calls.length, 6, "Enter issued exactly one Steer");
  assert.equal(calls[5].frontier, "c".repeat(64));
  assert.equal(calls[5].body.delivery, "steer");

  measured = true;
  await page.clock.fastForward(5_100);
  await expect(page.locator("#codex-work-counts")).toHaveText("1 message · 2 tool calls");
  await expect(page.locator("#codex-work-elapsed")).toContainText("this turn");

  const queueNext = page.getByRole("button", {name: "Queue next", exact: true});
  await message.fill("Keep the refused queue draft");
  await expect(queueNext).toBeEnabled();
  retained = true;
  await queueNext.click();
  await expect(page.locator("#message-submission-status")).toBeVisible();
  await expect(message).toHaveValue("Keep the refused queue draft");
  await expect(check).toBeHidden();
  assert.equal(calls.at(-1).body.delivery, "followUp");
  assert.equal(calls.at(-1).frontier, "b".repeat(64));
  await page.clock.fastForward(5_100);
  await expect(queueNext).toBeHidden();
  await expect(page.getByRole("button", {name: "Steer now", exact: true})).toBeEnabled();

  const stop = page.locator("#interrupt");
  await expect(stop).toBeEnabled();
  await stop.click();
  await expect(stop).toHaveText("Stopping…");
  await expect(stop).toBeDisabled();
  idle = true;
  finishStop.resolve();
  await expect(stop).toHaveText("Stop");
  await expect(page.locator("#message-stop-status")).toHaveText("Stop confirmed.");
  assert.deepEqual(stops, [{body: {}, frontier: "d".repeat(32)}]);
  await page.clock.fastForward(5_100);
  await expect(page.locator("#codex-status")).toHaveText("Idle");
  await expect(page.locator("#codex-work-elapsed")).toContainText("idle");
  await expect(page.locator("#codex-work-counts")).toBeEmpty();
  await expect(page.getByRole("button", {name:"Send", exact:true})).toBeDisabled();
  await expect(page.locator("#transcript .message.user")).toHaveText("Protected first message");
  await expect(page.locator("#transcript .message.agent")).toHaveText("Completed response");
  await page.getByRole("tab", {name:"Activity", exact:true}).click();
  await expect(page.locator("#transcript .message")).toHaveText(["Tool started", "Tool finished"]);
  await page.getByRole("tab", {name:"All", exact:true}).click();
  await expect(page.locator("#transcript .message")).toHaveCount(4);

  const imageURL = "/fixture/composer-preview.png";
  await page.route(`**${imageURL}`, route => route.fulfill({contentType: "image/png", body: Buffer.from(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRuoAAAAASUVORK5CYII=", "base64")}));
  await page.evaluate(source => {
    const row = document.querySelector("#transcript .message.agent");
    row.classList.add("markdown");
    const trigger = document.createElement("button");
    trigger.className = "message-image-trigger";
    trigger.type = "button";
    trigger.setAttribute("aria-label", "Expand fixture image");
    const image = document.createElement("img");
    image.src = source;
    image.alt = "Fixture image";
    trigger.append(image);
    row.append(trigger);
  }, imageURL);
  const trigger = page.getByRole("button", {name: "Expand fixture image"});
  await trigger.click();
  const viewer = page.getByRole("dialog", {name: "Expand image"});
  await expect(viewer).toBeVisible();
  await expect(viewer.getByAltText("Fixture image")).toHaveAttribute("src", imageURL);
  await page.keyboard.press("Escape");
  await expect(viewer).toBeHidden();
  await expect(trigger).toBeFocused();
  assert.deepEqual(pageErrors, []);
}

async function checkOrdinaryRecoverySend(page, baseURL, slug, outcome, nextInput = false, edited = false) {
  const threadId = "a".repeat(32), base = `${baseURL}/${slug}/`;
  const send = page.locator("#message-send"), draft = page.locator("#message-form textarea");
  const receipts = page.locator(pendingRow), status = page.locator("#message-submission-status");
  const expectAcceptedRow = async () => {
    const confirmed = outcome === "steering_added" ? "Steer now" :
      outcome === "future_turn_queued" ? "Queue next" : "";
    await expect(receipts).toHaveCount(1);
    await expect(receipts.getByText(message, {exact:true})).toBeVisible();
    await expect(receipts.locator(".message-mode")).toHaveText(
      confirmed ? ["Requested · Send", `Confirmed · ${confirmed}`] : ["Send"]);
  };
  const checkDelivery = page.getByRole("button", {name: "Check delivery", exact: true});
  const older = page.getByRole("button", {name: "Load older", exact: true});
  const retryHistory = page.getByRole("button", {name: "Retry history", exact: true});
  const message = "Synthetic recovery message";
  const rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier prompt"}];
  if (!nextInput && !edited) rows.push({itemId: "event/13/input_received", kind: "userMessage", text: message});
  const editTurn = "b".repeat(32);
  const sealed = (entry, turnId = editTurn) => ({...entry, turnId, turnStatus: "completed"});
  let afterEdit = false;
  const editedRow = sealed({itemId: "event/18/future_turn_edited", kind: "userMessage", text: "Edited by another client"});
  const retained = page.locator("#transcript .message.user").filter({hasText: "Earlier prompt"});
  const fileNames = ["earlier-first.txt", "earlier-second.txt"];
  const files = scope => fileNames.map((name, index) => {
    const id = String(index + 1).repeat(36);
    return {id, name, size: 12, state: "ready",
      downloadUrl: `/uploads/s-${slug}/${id}/content?conversationScope=${scope}`};
  });
  const first = Promise.withResolvers(), release = Promise.withResolvers(), requests = [], errors = [];
  const releaseReloadLookup = Promise.withResolvers();
  let frontier = "c".repeat(64), ordinary = "1", offer = false, historyHeld = false;
  const joined = outcome === "steering_added", reloadLookup = outcome === "input_received" && !nextInput;
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(5000);
  if (!reloadLookup) await page.clock.install();
  let queueReply = {json: []};
  await page.route("**/queue", route => route.fulfill(queueReply));
  await page.route("**/activity", route => route.fulfill({json: {
    threadId, currentState: "idle", observedAtMs: Date.now(),
  }}));
  await page.route("**/thread/page**", route => {
    const request = route.request(), scope = request.headers()["x-workspace-conversation-scope"];
    const cursor = new URL(request.url()).searchParams.get("cursor");
    const projection = {"X-Workspace-History-Projection": "public-v1"};
    if (historyHeld && (!cursor || joined)) {
      return route.fulfill({status: 503, headers: {"X-Workspace-History-Retry": "1"}, json: {}});
    }
    if (cursor) {
      if (edited) {
        assert.equal(cursor, "ordinary-prefix");
        return route.fulfill({headers: {"X-Workspace-History-Queue-Origins": "18:13"},
          json: {threadId, status: "idle", entries: [editedRow], hasOlder: false, olderCursor: null}});
      }
      assert(["ordinary-prefix", "ordinary-older-prefix"].includes(cursor));
      const firstOlder = cursor === "ordinary-prefix";
      return route.fulfill({headers: projection, json: {threadId, status: "idle",
        entries: [firstOlder ? {itemId: "event/8/input_received", kind: "userMessage", text: "Previously loaded prompt"} :
          {itemId: "event/4/input_received", kind: "userMessage", text: "Frozen older prompt"}],
        hasOlder: firstOlder, olderCursor: firstOlder ? "ordinary-older-prefix" : null}});
    }
    if (edited) {
      const currentTurn = "d".repeat(32);
      const input = afterEdit ? {itemId: "event/25/input_received", kind: "userMessage", text: "Later unrelated prompt"} :
        {...rows[0], attachments: files(scope)};
      return route.fulfill({headers: {"X-Workspace-History-Projection": "strict-v1",
        "X-Workspace-History-Queue-Origins": "18:13", ...(offer ? {"X-Workspace-Send-Frontier": frontier, "X-Workspace-Ordinary-Send": ordinary} : {})},
        json: {threadId, status: "idle", entries: [sealed(input, currentTurn),
          sealed({itemId: `${currentTurn}/0`, kind: "agentMessage", text: "Another reply"}, currentTurn)],
        hasOlder: true, olderCursor: "ordinary-prefix"}});
    }
    return route.fulfill({
      headers: {...projection, ...(offer ? {"X-Workspace-Send-Frontier": frontier, "X-Workspace-Ordinary-Send": ordinary} : {})},
      json: {threadId, status: "idle", entries: [{...rows[0], attachments: files(scope)}, ...rows.slice(1)],
        hasOlder: true, olderCursor: "ordinary-prefix"},
    });
  });
  await page.route("**/message", async route => {
    const request = route.request(), body = request.postDataJSON();
    assert.equal(request.headers()["x-workspace-send-renewal"], undefined);
    requests.push({body, mode: request.headers()["x-workspace-ordinary-send"],
      selection: request.headers()["x-workspace-send-frontier"], scope: request.headers()["x-workspace-conversation-scope"]});
    offer = false;
    if (!body.retry) {
      first.resolve();
      await release.promise;
      // Here receipt settlement is still unresolved when the HTTP response is lost.
      if (reloadLookup) return route.abort();
    }
    if (reloadLookup) await releaseReloadLookup.promise;
    // A settled race leaves Newest on the verified prefix without a new offer.
    historyHeld = false;
    const event = joined && !body.retry ? "input_received" : outcome;
    return route.fulfill({
      status: 202,
      headers: {"X-Workspace-Ordinary-Event": event, "X-Workspace-Input-Event": `event/${nextInput ? 14 : 13}/${event}`},
      json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered: joined},
    });
  });
  const refresh = async (status = 200) => {
    const read = page.waitForResponse(response => response.url().endsWith("/thread/page"));
    if (reloadLookup) await new Promise(resolve => setTimeout(resolve, 350));
    else await page.clock.fastForward(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    assert.equal((await read).status(), status);
  };
  const expectRetainedFiles = async () => {
    const scope = await page.locator("body").getAttribute("data-conversation-scope");
    await expect(retained).toHaveCount(1);
    await expect(retained.getByRole("link")).toHaveText(fileNames);
    for (const [i, file] of files(scope).entries()) {
      await expect(retained.getByRole("link").nth(i)).toHaveAttribute("href", file.downloadUrl);
    }
  };
  await page.goto(base);
  await expectRetainedFiles();
  const cachedOlder = page.getByText("Previously loaded prompt", {exact: true});
  if (!nextInput && !reloadLookup && !edited) {
    await older.click();
    await expect(cachedOlder).toBeVisible();
  }
  await draft.fill(message);
  await expect(send).toBeDisabled();
  offer = true;
  if (nextInput) {
    ordinary = "1, 1";
    await refresh();
    await expect(send).toBeDisabled();
    ordinary = "1";
  }
  await refresh();
  await expect(send).toBeEnabled();
  if (nextInput) {
    await draft.fill("//unavailable");
    await expect(send).toBeDisabled();
    await draft.fill(message);
    frontier = "d".repeat(64);
    await refresh();
    await expect(send).toBeEnabled();
    assert.equal(requests.length, 0, "A refreshed offer cannot send the draft");
  }
  await expect(page.locator("#ordinary-send-dialog")).toHaveCount(0);
  if (nextInput) await draft.press("Enter");
  else await send.click();
  await first.promise;
  await expect(receipts).toContainText(message);
  await expect(modeLabel(receipts, "Send")).toBeVisible();
  await expect(draft).toHaveValue("");
  assert.equal(requests.length, 1);
  assert.equal(requests[0].mode, "1");
  assert.equal(requests[0].selection, frontier);
  assert.match(requests[0].scope, /^[0-9a-f]{64}$/);
  assert.deepEqual(requests[0].body, {message, clientUserMessageId: requests[0].body.clientUserMessageId, retry: false});
  if (edited) {
    afterEdit = true;
    await refresh();
    const earlier = page.waitForResponse(response => response.url().includes("?cursor=ordinary-prefix"));
    await older.click();
    assert.equal((await earlier).status(), 200);
    const renderedEdit = page.locator("#transcript .message.user").filter({hasText: editedRow.text});
    await expect(renderedEdit).toHaveCount(1);
    await expect(renderedEdit).toHaveAttribute("data-transcript-entry-key", JSON.stringify([editedRow.turnId, editedRow.itemId]));
    await expect(receipts).toHaveAttribute("data-receipt-state", "sending");
    const accepted = page.waitForResponse(response => response.url().endsWith("/message"));
    release.resolve();
    assert.equal((await accepted).status(), 202);
    await expect(receipts).toBeHidden();
    await expect(status).toBeHidden();
    await expectRetainedFiles();
    assert.equal(requests.length, 1, "History handoff neither looks up nor sends again");
    return;
  }
  historyHeld = true;
  await refresh(503);
  await expectRetainedFiles();
  if (!nextInput && !reloadLookup) await expect(cachedOlder).toBeVisible();
  await expect(older).toBeEnabled();
  if (joined) {
    await older.click();
    await expect(retryHistory).toBeVisible();
    await expectRetainedFiles();
    await expect(cachedOlder).toBeVisible();
  }
  if (nextInput) {
    historyHeld = false;
    rows.push({itemId: "event/14/input_received", kind: "userMessage", text: message},
      {itemId: `${"e".repeat(32)}/0`, kind: "agentMessage", text: "Synthetic recovery reply"});
    await refresh();
    await expect(receipts).toContainText(message);
  }
  if (joined || reloadLookup) {
    if (reloadLookup) {
      const held = page.waitForResponse(response => response.url().endsWith("/thread/page"));
      await page.reload();
      release.resolve();
      assert.equal((await held).status(), 503);
      await expect(retained).toHaveCount(0);
      await expect(draft).toHaveValue("");
      releaseReloadLookup.resolve();
    } else release.resolve();
    if (reloadLookup) await expect.poll(() => requests.length).toBe(2);
    else await driveReceiptChecks(page, () => requests.length, 2);
    assert.equal(requests.filter(({body}) => !body.retry).length, 1);
    assert.deepEqual(requests[1], {...requests[0], body: {...requests[0].body, retry: true}});
    if (!reloadLookup) await expectAcceptedRow();
  } else release.resolve();
  await expect(checkDelivery).toBeHidden();
  await expect(draft).toHaveValue("");
  await expect(status).toBeHidden();
  await expect(status).toHaveText("");
  if (nextInput) {
    await expect(receipts).toBeHidden();
    await expect(receipts).toHaveCount(0);
    await expect(page.locator("#transcript .message.user").filter({hasText: message})).toHaveCount(1);
    await expect(page.locator("#transcript .message.agent")).toHaveText("Synthetic recovery reply");
  } else {
    await refresh();
    if (reloadLookup) await expect(receipts).toBeHidden();
    else {
      await expectAcceptedRow();
      await expect(receipts).toContainText(message);
    }
    await expect(page.locator("#transcript .message.user").filter({hasText: message})).toHaveCount(1);
    await expect(page.locator('[data-transcript-entry-key="event/13/input_received"]')).toHaveText(message);
    await expectRetainedFiles();
    if (reloadLookup) {
      await older.click();
      await expect(cachedOlder).toBeVisible();
    }
    await older.click();
    await expect(page.locator("#transcript .message.user").filter({hasText: "Frozen older prompt"})).toHaveCount(1);
    await expectRetainedFiles();
    await expect(cachedOlder).toBeVisible();
    await draft.fill("Keep this draft while the suffix is held");
    await expect(send).toBeDisabled();
  }
  if (outcome === "future_turn_queued") {
    const matchingQueue = [{id: "f".repeat(64), text: "Edited queued input", editable: true}];
    const nextQueue = async sequence => {
      queueReply = {json: matchingQueue, headers: {"X-Workspace-Queue-Sequences": sequence}};
      const response = page.waitForResponse(reply => reply.url().endsWith("/queue"));
      await page.clock.fastForward(5_500);
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      assert.equal((await response).status(), 200);
    };
    await nextQueue("12");
    const queueList = page.locator("#queue-list");
    await expect(queueList.locator("li")).toHaveCount(2);
    await expect(queueList.locator("li").first()).toContainText("Edited queued input");
    await expectAcceptedRow();
    await nextQueue("13");
    await expect(receipts).toHaveCount(0);
    await expect(queueList.locator("li")).toHaveCount(1);
    await expect(queueList.getByRole("button", {name: "Remove", exact: true})).toBeVisible();
  }
  assert.equal(requests.length, joined || reloadLookup ? 2 : 1);
  assert.deepEqual(errors, []);
}

async function checkProtectedFIFO(page, baseURL, slug) {
  const threadId = "a".repeat(32);
  const rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  const calls = [], original = Promise.withResolvers(), release = Promise.withResolvers();
  let frontier = "c".repeat(64);
  const oldText = "Original uncertain input", newText = "Independent pending input";
  const legacy = {id: "e0b335be-55b4-4d12-8d27-44c95847f80a", selection: "a".repeat(64),
    message: "Legacy input with files", attachmentIds: ["903abb39-5c30-46a1-9c38-1436b03adaf1", "95777506-233f-46a2-a3d2-40649e5026c8"]};
  page.setDefaultTimeout(5000);
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", route => route.fulfill({json: {threadId, currentState: "idle", observedAtMs: Date.now()}}));
  await page.route("**/thread/page**", route => route.fulfill({
    headers: {"X-Workspace-History-Projection": "public-v1", "X-Workspace-Send-Frontier": frontier, "X-Workspace-Ordinary-Send": "1"},
    json: {threadId, status: "idle", entries: rows, hasOlder: false},
  }));
  await page.route("**/message", async route => {
    const request = route.request(), body = request.postDataJSON();
    calls.push({body, selection: request.headers()["x-workspace-send-frontier"]});
    if (!body.retry && body.message === oldText) {
      original.resolve();
      await release.promise;
      return route.abort().catch(() => {});
    }
    if (body.retry) return route.fulfill({status: 409, json: {code: "message_pending", pending: true,
      clientUserMessageId: body.clientUserMessageId, delivery: ""}});
    return route.fulfill({status: 202, headers: {"X-Workspace-Ordinary-Event": "input_received",
      "X-Workspace-Input-Event": "event/15/input_received"},
      json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered: false}});
  });
  const base = `${baseURL}/${slug}/`;
  const draft = page.locator("#message-form textarea");
  const send = page.getByRole("button", {name: "Send", exact: true});
  const receipts = page.locator(pendingRow);
  const card = text => receipts.filter({hasText: text});
  const fresh = () => calls.filter(({body}) => !body.retry);
  const checksFor = id => calls.filter(({body}) => body.retry && body.clientUserMessageId === id);
  const capture = async text => { await draft.fill(text); await send.click(); await expect(draft).toHaveValue(""); };
  await page.goto(base);
  await expect(page.locator("#transcript .message.user")).toHaveCount(1);
  const legacyKeys = await page.evaluate(attempt => {
    const target = document.body.dataset.protectedDirectKey;
    const key = `workspace-portal.protected-direct.${target}`;
    const uploads = `workspace-portal.protected-uploads.${target}`;
    sessionStorage.setItem(key, JSON.stringify(attempt));
    localStorage.setItem(uploads, JSON.stringify(attempt.attachmentIds.map(id => ({id, name: "synthetic.txt", state: "ready", size: 3}))));
    return {key, uploads};
  }, legacy);
  await page.reload();
  await expect(card(legacy.message)).toContainText("2 files");
  await expect(draft).toHaveValue("");
  assert.equal(await page.evaluate(key => localStorage.getItem(key), legacyKeys.uploads), "[]");
  await expect.poll(() => checksFor(legacy.id).length).toBeGreaterThanOrEqual(1);
  assert.equal(fresh().length, 0, "reload cannot issue an original saved attachment attempt");
  await capture(oldText);
  await expect.poll(() => fresh().length).toBe(1);
  await original.promise;
  await capture("Drop this waiting input");
  await card("Drop this waiting input").getByRole("button", {name: "Drop message", exact: true}).click();
  await expect(card("Drop this waiting input")).toHaveCount(0);
  await capture(newText);
  await expect(card(newText)).toHaveAttribute("data-receipt-state", "waiting");
  await expect(card(newText).locator("span")).toHaveText(newText);
  assert.equal(fresh().length, 1);

  const first = fresh()[0];
  frontier = "d".repeat(64);
  rows.push({itemId: "event/14/input_received", kind: "userMessage", text: newText});
  await page.reload();
  release.resolve();
  await expect(card(oldText)).toBeVisible();
  await expect(draft).toHaveValue("");
  await expect(page.locator("#transcript .message.user")).toHaveCount(2);
  const olderID = first.body.clientUserMessageId;
  await expect.poll(() => checksFor(olderID).length).toBeGreaterThanOrEqual(1);
  assert.equal(fresh().length, 1, "passive recovery cannot activate the unissued waiting capture");
  await card(newText).getByRole("button", {name: "Resume sending", exact: true}).click();
  await expect.poll(() => fresh().length).toBe(2);
  await expect(card(newText)).toHaveAttribute("data-receipt-state", "accepted");
  const successor = fresh()[1];
  assert.notEqual(successor.body.clientUserMessageId, olderID);
  assert.deepEqual(successor, {body: {message: newText, clientUserMessageId: successor.body.clientUserMessageId, retry: false}, selection: frontier});

  for (const call of calls.filter(({body}) => body.retry)) {
    if (call.body.clientUserMessageId === olderID) {
      assert.deepEqual(call, {...first, body: {...first.body, retry: true}});
    } else assert.deepEqual(call, {selection: legacy.selection, body: {message: legacy.message,
      attachmentIds: legacy.attachmentIds, clientUserMessageId: legacy.id, retry: true}});
  }
  await expect(page.getByRole("button", {name: "Check delivery", exact: true})).toBeHidden();
  await draft.fill("Preserve an independent draft");
  assert.equal(await page.evaluate(key => sessionStorage.getItem(key), legacyKeys.key), JSON.stringify(legacy));
  await expect(draft).toHaveValue("Preserve an independent draft");
  rows.push({itemId: "event/15/input_received", kind: "userMessage", text: newText});
  const newest = page.waitForResponse(response => response.url().endsWith("/thread/page"));
  await new Promise(resolve => setTimeout(resolve, 350));
  await page.evaluate(() => window.dispatchEvent(new Event("online")));
  assert.equal((await newest).status(), 200);
  await expect(page.locator('[data-transcript-entry-key="event/15/input_received"]')).toBeVisible();
  await expect(card(newText)).toHaveCount(0);
  await expect(card(oldText)).toBeVisible();
  assert.equal(fresh().length, 2);
  assert.equal(checksFor(successor.body.clientUserMessageId).length, 0, "an anchored acceptance needs no receipt polling");
}

async function checkProtectedRenewableSend(page, baseURL, slug) {
  const threadId = "a".repeat(32), timerTurn = "b".repeat(32);
  const firstSelector = "c".repeat(64), nextSelector = "d".repeat(64);
  const oldRead = Promise.withResolvers(), releaseOld = Promise.withResolvers();
  const submitted = Promise.withResolvers(), refuse = Promise.withResolvers();
  const calls = [], projection = {"X-Workspace-History-Projection": "public-v1"};
  let frontier = firstSelector, holdRead = false, working = false, steerAvailable = true;
  const rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  page.setDefaultTimeout(5000);
  await page.clock.install();
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", async route => {
    const observedAtMs = await page.evaluate(() => Date.now());
    return route.fulfill({json: {threadId, observedAtMs, currentState: working ? "working" : "idle",
      currentTurnId: working ? timerTurn : "", ...(working ? {startedAtMs: observedAtMs - 1000} : {})}, headers: working ? {
        ...(steerAvailable ? {"X-Workspace-Steer-Frontier": "a".repeat(64)} : {}), "X-Workspace-Queue-Frontier": "e".repeat(64),
      } : {}});
  });
  await page.route("**/thread/page**", async route => {
    if (holdRead) {
      holdRead = false;
      oldRead.resolve();
      await releaseOld.promise;
      // A different but pre-refusal selector would be mistaken for a fresh
      // offer if the in-flight Newest result were allowed to apply.
      return route.fulfill({headers: {...projection, "X-Workspace-Send-Frontier": "f".repeat(64)},
        json: {threadId, status: "idle", entries: rows, hasOlder: false}}).catch(() => {});
    }
    return route.fulfill({headers: {...projection, ...(!working && frontier ? {"X-Workspace-Send-Frontier": frontier} : {})},
      json: {threadId, status: working ? "active" : "idle", entries: rows, hasOlder: false}});
  });
  await page.route("**/message", async route => {
    const request = route.request(), body = request.postDataJSON();
    calls.push({body, selection: request.headers()["x-workspace-send-frontier"]});
    if (calls.length === 1) {
      submitted.resolve();
      await refuse.promise;
      return route.fulfill({status: 503, json: {code: "message_not_sent", notSent: true, retryable: true}});
    }
    working = true;
    steerAvailable = false;
    return route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": "event/15/input_received"},
      json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered: false}});
  });
  const draft = page.locator("#message-form textarea"), send = page.locator("#message-send");
  const receipts = page.locator(pendingRow);
  const capture = async text => { await draft.fill(text); await send.click(); await expect(draft).toHaveValue(""); };
  const newest = () => page.evaluate(() => dispatchEvent(new Event("online")));
  await page.goto(`${baseURL}/${slug}/`);
  await capture("Renew this input");
  await submitted.promise;
  await capture("Renew this input");
  await capture("Later waiting input");
  await draft.fill("Independent editing draft");
  holdRead = true;
  await page.clock.fastForward(500);
  await newest();
  await oldRead.promise;
  refuse.resolve();
  await expect(receipts.filter({hasText: "Renew this input"}).first()).toHaveAttribute("data-receipt-state", "waiting");
  await expect(receipts.first().getByRole("button", {name: "Drop message", exact: true})).toBeEnabled();
  await expect(page.locator("#message-submission-status")).toBeHidden();
  releaseOld.resolve();
  await page.clock.fastForward(500);
  await newest();
  await expect(receipts).toHaveCount(3);
  assert.equal(calls.length, 1, "old and unchanged offers cannot renew the head");

  frontier = "";
  const heldIdle = page.waitForResponse(response => response.url().endsWith("/thread/page") &&
    !response.headers()["x-workspace-send-frontier"]);
  await page.clock.fastForward(500);
  await newest();
  await heldIdle;
  await capture("Drop while Direct is held");
  await expect(receipts).toHaveCount(4);
  await receipts.filter({hasText: "Drop while Direct is held"}).getByRole("button", {name: "Drop message", exact: true}).click();
  await draft.fill("Independent editing draft");
  await expect(receipts).toHaveCount(3);
  assert.equal(calls.length, 1);

  working = true;
  steerAvailable = false;
  const timerStarted = page.waitForResponse(response => response.url().endsWith("/activity") &&
    response.headers()["x-workspace-queue-frontier"] === "e".repeat(64) &&
    !response.headers()["x-workspace-steer-frontier"]);
  await page.clock.fastForward(30_100);
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  await timerStarted;
  await newest();
  await expect(page.locator("#codex-status")).toHaveText("Working");
  await expect(page.getByRole("button", {name: "Queue next", exact: true})).toBeVisible();
  await expect(receipts.first()).toHaveAttribute("data-receipt-state", "waiting");
  await receipts.filter({hasText: "Renew this input"}).nth(1).getByRole("button", {name: "Drop message", exact: true}).click();
  await expect(receipts).toHaveCount(2);
  assert.equal(calls.length, 1, "a Queue offer cannot steer or queue a waiting Send");

  working = false;
  frontier = nextSelector;
  await page.clock.fastForward(1500);
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  await newest();
  await expect(receipts.first()).toHaveAttribute("data-receipt-state", "accepted");
  assert.deepEqual(calls, [{body: calls[0].body, selection: firstSelector}, {body: calls[0].body, selection: nextSelector}]);
  assert.equal(calls[0].body.retry, false);
  await expect(receipts.filter({hasText: "Later waiting input"})).toHaveAttribute("data-receipt-state", "waiting");
  await expect(draft).toHaveValue("Independent editing draft");
  console.log("Mounted renewable FIFO keeps Direct waiting and droppable through timer work, then sends on a fresh idle offer");
}

async function checkProtectedAutomaticSend(page, baseURL, slug, scenario) {
  const url = `${baseURL}/${slug}/`, threadId = "a".repeat(32), owner = "b".repeat(64);
  const retained = scenario === "retained-steer", turn = "7".repeat(32);
  const receiptDrop = scenario === "receipt-drop";
  const reservation = scenario.startsWith("reservation");
  const reservationRace = scenario === "reservation-race";
  const oldReservationAsset = reservation && process.env.PORTAL_TEST_OLD_RESERVATION_ASSET === "1";
  const memberLead = scenario.startsWith("member-lead"), resumedCapability = scenario === "denied-capability";
  const denied = /^denied-(401|403|404|owner)$/.exec(scenario);
  const firstText = "Original synthetic automatic input", secondText = "Later synthetic waiting input";
  const rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  const calls = [];
  const legacyAttempts = Array.from({length: scenario === "manual-first" ? 1 : scenario === "receipt-fairness" ? 18 : 0}, (_, index) => ({
    id: `${String(index + 1).padStart(8, "0")}-0000-4000-8000-000000000001`, selection: "2".repeat(64),
    message: `Older attachment attempt ${index + 1}`, attachmentIds: ["903abb39-5c30-46a1-9c38-1436b03adaf1"],
  }));
  const legacyByID = new Map(legacyAttempts.map(attempt => [attempt.id, attempt]));
  const legacyChecks = [];
  const legacyTimes = [];
  let historyReads = 0;
  const initialOffer = "c".repeat(64), renewedOffer = "d".repeat(64);
  let offer = initialOffer, currentOwner = owner, landingDenied = false, landingGate = null, landingRenewal = true;
  const reservationScope = "e".repeat(64), wakeOffer = "f".repeat(64);
  let reservationReload = false, reservationWorking = false;
  const landingCalls = [];
  let rejoinHTML = "";
  const realNavigation = reservation || ["legacy", "owner", "late-winner"].includes(scenario) || legacyAttempts.length > 0;
  page.setDefaultTimeout(7500);
  // Use real navigation timing for the original-D compatibility witness.
  if (!realNavigation) await page.clock.install();
  if (memberLead) await page.addInitScript(path => {
    const fetchOriginal = window.fetch;
    window.fixtureLeadLandings = [];
    window.fetch = (input, options) => {
      if (String(input) !== path) return fetchOriginal(input, options);
      window.fixtureLeadLandings.push(options.signal);
      // Deliver the held reply despite abort so the test exercises the stale
      // application callback fence as well as transport cancellation.
      return fetchOriginal(input, {...options, signal: undefined});
    };
  }, `/${slug}/`);
  if (scenario === "drop" || receiptDrop) await page.addInitScript(() => {
    const fetchOriginal = window.fetch;
    window.fetch = (input, options) => {
      if (String(input).endsWith("/message") && JSON.parse(options.body).retry) {
        window.fixtureLookupAbort = options.signal;
        return fetchOriginal(input, {...options, signal: undefined});
      }
      return fetchOriginal(input, options);
    };
  });
  await page.route(url, async route => {
    if (!route.request().isNavigationRequest()) {
      const requestOwner = currentOwner;
      const hasRenewal = landingRenewal;
      landingCalls.push({denied: landingDenied, owner: requestOwner, renewal: hasRenewal});
      if (landingDenied) return route.fulfill({status: 403}).catch(() => {});
      if (memberLead) {
        const gate = landingGate;
        const response = await route.fetch({ignoreHTTPSErrors: true});
        const body = await response.text();
        if (gate) await gate.promise;
        return route.fulfill({response, body}).catch(() => {});
      }
      if (landingGate) await landingGate.promise;
      let body = rejoinHTML.replace(`content="${owner}" data-scope=`, `content="${requestOwner}" data-scope=`);
      if (!hasRenewal) body = body.replace(" data-send-lookup-renewal", "");
      return route.fulfill({contentType: "text/html", body}).catch(() => {});
    }
    const response = await route.fetch({ignoreHTTPSErrors: true});
    const source = await response.text();
    const mountedScope = /<body\b[^>]*\bdata-conversation-scope="([0-9a-f]{64})"/.exec(source)?.[1];
    assert(mountedScope, "the fixture serves an admitted conversation scope");
    const scope = reservationReload ? reservationScope : mountedScope;
    const renewal = retained || receiptDrop || !landingRenewal ? "" : " data-send-lookup-renewal";
    const originalD = scenario === "legacy" ? " data-original-previous-primary" : "";
    let html = source.replace(`data-conversation-scope="${mountedScope}"`, `data-conversation-scope="${scope}"`)
      .replace(/<meta name="protected-conversation-binding"[^>]*>/, "")
      .replace("</head>", `<meta name="protected-conversation-binding" content="${currentOwner}" data-scope="${scope}"${renewal}${originalD}></head>`);
    if (scenario === "late-winner" && !landingRenewal) {
      const delivery = /<button id="message-check-delivery"[^>]*>[^<]*<\/button>/.exec(html)?.[0];
      assert(delivery);
      html = html.replace(/<form id="message-form"[^>]*>[\s\S]*?<\/form>/, delivery);
    }
    rejoinHTML = html;
    await route.fulfill({response, body: html});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  if (reservation) {
    // The restarted viewer's navigation reads carry the new fixture grant as well.
    await page.route(`**/api/sessions/${slug}/details?section=repository-count`, route => route.fulfill({json: {
      conversationScope: route.request().headers()["x-workspace-conversation-scope"],
      repositoryCountSnapshot: {known: true, value: 0},
    }}));
    await page.route(`**/api/sessions/${slug}/provider-limits`, route => route.fulfill({status: 503, json: {}}));
  }
  if (memberLead) {
    await page.route("**/team-thread?**", route => route.fulfill({
      headers: {"X-Workspace-History-Projection": "public-v1"},
      json: {member: "implementer0", transcript: {threadId: "a".repeat(64), status: "unknown", hasOlder: false,
        entries: [{itemId: `${turn}/0`, kind: "agentMessage", text: "Selected member history"}]}},
    }));
    await page.route("**/team-stats?member=implementer0", route => route.fulfill({json: {members: [{address: "implementer0",
      snapshot: {threadId: "a".repeat(64), currentState: "idle", observedAtMs: Date.now()}}]}}));
  }
  await page.route("**/activity", async route => {
    const working = retained || reservationWorking;
    const now = await page.evaluate(() => Date.now());
    return route.fulfill({json: {threadId, observedAtMs: now,
      currentState: working ? "working" : "idle", ...(working ? {currentTurnId: turn, startedAtMs: now - 100} : {})},
      headers: working ? {"X-Workspace-Steer-Frontier": retained ? initialOffer : wakeOffer} : {}});
  });
  await page.route("**/thread/page**", route => {
    historyReads++;
    return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1",
      ...(offer && !retained && !reservationWorking ? {"X-Workspace-Send-Frontier": offer} : {})},
      json: {threadId, status: retained || reservationWorking ? "active" : "idle", entries: rows, hasOlder: false}});
  });
  await page.route("**/message", async route => {
    const request = route.request(), body = request.postDataJSON(), headers = request.headers();
    const saved = legacyByID.get(body.clientUserMessageId);
    if (saved) {
      assert.deepEqual(body, {clientUserMessageId: saved.id, message: saved.message, attachmentIds: saved.attachmentIds, retry: true});
      assert.equal(headers["x-workspace-send-frontier"], saved.selection);
      assert.equal(headers["x-workspace-send-renewal"], undefined);
      legacyChecks.push(saved.id);
      legacyTimes.push(Date.now());
      return route.fulfill({status: 409, json: {code: "message_pending", pending: true,
        clientUserMessageId: body.clientUserMessageId, delivery: ""}}).catch(() => {});
    }
    const reply = Promise.withResolvers();
    calls.push({body, selection: headers["x-workspace-send-frontier"], scope: headers["x-workspace-conversation-scope"],
      renewal: headers["x-workspace-send-renewal"], reply: reply.resolve});
    const response = await reply.promise;
    if (response) await route.fulfill(response).catch(() => {});
    else await route.abort().catch(() => {});
  });
  const draft = page.locator("#message-form textarea"), send = page.locator("#message-send");
  const pending = page.locator(pendingRow), card = text => pending.filter({hasText: text});
  const capture = async text => { await draft.fill(text); await send.click(); await expect(draft).toHaveValue(""); };
  const next = async position => {
    if (!realNavigation) {
      for (let elapsed = 0; calls.length <= position && elapsed < 9; elapsed++) await page.clock.fastForward(1000);
    }
    await expect.poll(() => calls.length).toBe(position + 1);
    return calls[position];
  };
  const noManualCheck = () => expect(page.getByRole("button", {name: "Check delivery", exact: true})).toHaveCount(0);
  const lookup = (call, original) => {
    assert.deepEqual(call.body, {...original.body, retry: true});
    assert.equal(call.selection, original.selection);
    assert.equal(call.scope, original.scope);
    assert.equal(call.renewal, "1");
  };
  const pendingReply = call => call.reply({status: 409, json: {code: "message_pending", pending: true,
    delivery: call.body.delivery || "", clientUserMessageId: call.body.clientUserMessageId}});
  const acceptReply = (call, sequence) => call.reply({status: 202, headers: {"X-Workspace-Input-Event": `event/${sequence}/input_received`},
    json: {clientUserMessageId: call.body.clientUserMessageId, turnId: "", steered: false}});
  const publishRow = (text, sequence) => rows.push({itemId: `event/${sequence}/input_received`, kind: "userMessage", text});
  const refresh = async () => {
    if (realNavigation) await new Promise(resolve => setTimeout(resolve, 350));
    await page.evaluate(() => dispatchEvent(new Event("online")));
    if (!realNavigation) await page.clock.fastForward(500);
  };

  if (memberLead) {
    await page.goto(`${url}?member=implementer0`);
    const picker = page.locator("#codex-member"), binding = page.locator('meta[name="protected-conversation-binding"]');
    const transcript = page.locator("#transcript .message");
    await expect(picker).toHaveValue("implementer0");
    await expect(transcript).toHaveText("Selected member history");
    assert.equal(await binding.getAttribute("data-send-lookup-renewal"), null);
    await page.evaluate(() => { window.fixtureSameDocument = true; });
    landingGate = Promise.withResolvers();
    await picker.selectOption("lead");
    // Let the first Lead check arrive only after another seat is selected.
    await expect.poll(() => landingCalls.length).toBe(1);
    await picker.selectOption("implementer0");
    await page.clock.runFor(250);
    await expect(transcript).toHaveText("Selected member history");
    assert.equal(await page.evaluate(() => window.fixtureLeadLandings[0]?.aborted), true);
    const staleLanding = page.waitForResponse(reply => reply.url() === url && !reply.request().isNavigationRequest());
    landingGate.resolve();
    landingGate = null;
    assert.equal(await (await staleLanding).finished(), null);
    await page.clock.runFor(250);
    await expect(picker).toHaveValue("implementer0");
    await expect(transcript).toHaveText("Selected member history");
    assert.equal(calls.length, 0);
    landingGate = Promise.withResolvers();
    await picker.selectOption("lead");
    await expect.poll(() => landingCalls.length).toBe(2);
    await draft.fill(firstText);
    await expect(send).toBeDisabled();
    assert.equal(calls.length, 0);
    landingGate.resolve();
    landingGate = null;
    await expect(transcript).toHaveText("Earlier input");
    assert.equal(await page.evaluate(() => window.fixtureSameDocument), true);
  } else await page.goto(url);
  await expect(page.locator("#transcript .message.user")).toHaveCount(1);
  const olderRows = pending.filter({hasText: "Older attachment attempt"});
  if (legacyAttempts.length) {
    await page.evaluate(attempts => {
      const target = document.body.dataset.protectedDirectKey;
      for (const attempt of attempts) {
        sessionStorage.setItem(`workspace-portal.protected-direct.${target}.unresolved.${attempt.id}`, JSON.stringify(attempt));
      }
    }, legacyAttempts);
    await page.reload();
    assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0].type), "reload");
    await expect(olderRows).toHaveCount(legacyAttempts.length);
    await expect.poll(() => legacyChecks.length).toBeGreaterThanOrEqual(1);
  }
  await capture(firstText);
  const original = await next(0);
  assert.equal(original.body.retry, false);
  if (reservation) {
    offer = "";
    if (!reservationRace) {
      reservationReload = reservationWorking = true;
      await page.reload();
      assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0]?.type), "reload");
      await expect(page.locator("body")).toHaveAttribute("data-conversation-scope", reservationScope);
      assert.notEqual(original.scope, reservationScope);
    }
    original.reply(null);
    await expect(page.locator('meta[name="protected-conversation-binding"]')).toHaveAttribute("content", owner);
    await expect(card(firstText)).toBeVisible();
    const status = page.locator("#codex-status");
    await expect(status).toHaveText(reservationRace ? "Idle" : "Working");

    const currentScope = reservationReload ? reservationScope : original.scope;
    const passive = (call, expected) => lookup(call, {...expected, scope: currentScope});
    const stored = () => page.evaluate(id => {
      const key = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}`;
      return JSON.parse(sessionStorage.getItem(`${key}.unresolved.${id}`));
    }, original.body.clientUserMessageId);
    const savedOriginal = await stored();
    assert.equal(savedOriginal.selection, original.selection);
    const held = {status: 409, json: {code: "message_delivery_unknown", notSent: false}};
    const proof = {status: 503, headers: {"X-Workspace-Send-Renewal": "direct"},
      json: {code: "message_not_sent", notSent: true, retryable: true}};
    const firstLookup = await next(1);
    passive(firstLookup, original);
    const proved = page.waitForResponse(reply => reply.url().endsWith("/message") && reply.status() === 503);
    firstLookup.reply(proof);
    assert.equal(await (await proved).finished(), null);
    if (reservationRace) {
      reservationWorking = true;
      await refresh();
    }
    await expect(status).toHaveText("Working", {timeout: 10_000});
    await expect(send).toHaveText("Steer now");
    const whileWorking = await next(2);
    passive(whileWorking, original);
    await expect(card(firstText).getByRole("button", {name: "Drop message", exact: true})).toBeEnabled();
    assert.deepEqual(await stored(), savedOriginal, "the exact unresolved Direct stays in place during work");
    assert.deepEqual(calls.filter(call => !call.body.retry), [original], "active work cannot renew a Direct reservation as Steer");

    reservationWorking = false;
    whileWorking.reply(proof);
    await refresh();
    const unissued = await next(3);
    passive(unissued, original);
    await expect(status).toHaveText("Idle", {timeout: 10_000});
    const idleProof = page.waitForResponse(reply => reply.url().endsWith("/message") && reply.status() === 503);
    unissued.reply(proof);
    assert.equal(await (await idleProof).finished(), null);
    await draft.fill("Keep the later draft");
    const drop = card(firstText).getByRole("button", {name: "Drop message", exact: true});
    await expect(drop).toBeEnabled();
    assert.deepEqual(calls.filter(call => !call.body.retry), [original], "a proof needs a current Direct offer");
    if (scenario === "reservation-drop") {
      await drop.click();
      await expect(card(firstText)).toHaveCount(0);
      offer = renewedOffer;
      await refresh();
      await expect(draft).toHaveValue("Keep the later draft");
      await page.reload();
      await expect(page.locator("#transcript .message.user")).toHaveText("Earlier input");
      await expect(pending).toHaveCount(0);
      assert.equal(calls.length, 4, "Drop leaves no recovery input to submit or look up");
      return;
    }

    offer = renewedOffer;
    await refresh();
    const issued = await next(4);
    if (oldReservationAsset) {
      passive(issued, original);
      issued.reply(proof);
      assert.deepEqual(calls.filter(call => !call.body.retry), [original], "old assets ignore the new proof even on idle");
      return;
    }
    assert.deepEqual(issued.body, original.body);
    assert.equal(issued.selection, renewedOffer);
    assert.equal(issued.scope, currentScope);
    assert.equal(issued.renewal, undefined);
    assert.deepEqual(await stored(), {...savedOriginal, selection: renewedOffer, previousOffers: [{selection: original.selection}]});
    offer = "9".repeat(64);
    issued.reply(null);
    await refresh();
    const uncertain = await next(5);
    passive(uncertain, issued);
    pendingReply(uncertain);
    await expect.poll(() => calls.length, {timeout: 8_000}).toBe(7);
    const older = await next(6);
    passive(older, original);
    older.reply(held);
    await expect.poll(() => calls.length, {timeout: 8_000}).toBe(8);
    const receipt = await next(7);
    passive(receipt, issued);
    publishRow(firstText, 15);
    acceptReply(receipt, 15);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText]);
    await expect(pending).toHaveCount(0);
    await expect(draft).toHaveValue("Keep the later draft");
    assert.deepEqual(calls.filter(call => !call.body.retry), [original, issued], "issued recovery may only look up a receipt");
    await page.reload();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText]);
    await expect(pending).toHaveCount(0);
    assert.equal(calls.length, 8);
    return;
  }
  if (memberLead) {
    const retainedLead = scenario.endsWith("retained");
    if (!retainedLead) offer = "";
    original.reply(null);
    const checked = await next(1);
    let delivery = checked;
    if (retainedLead) {
      assert.deepEqual(checked.body, {...original.body, retry: true});
      assert.equal(checked.selection, original.selection);
      assert.equal(checked.scope, original.scope);
      assert.equal(checked.renewal, undefined);
    } else {
      lookup(checked, original);
      await noManualCheck();
      const absence = page.waitForResponse(reply => reply.url().endsWith("/message") && reply.status() === 503);
      checked.reply({status: 503, headers: {"X-Workspace-Send-Renewal": "1"},
        json: {code: "message_not_sent", notSent: true, retryable: true}});
      assert.equal(await (await absence).finished(), null);
      await page.clock.runFor(350);
      assert.equal(calls.length, 2, "the lost initial POST needs a current offer after proved absence");
      offer = renewedOffer;
      await refresh();
      delivery = await next(2);
      assert.deepEqual(delivery.body, original.body);
      assert.equal(delivery.selection, renewedOffer);
      assert.equal(delivery.scope, original.scope);
      assert.equal(delivery.renewal, undefined);
    }
    publishRow(firstText, 15);
    acceptReply(delivery, 15);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText]);
    await expect(pending).toHaveCount(0);
    await noManualCheck();
    assert.equal(calls.length, retainedLead ? 2 : 3);
    return;
  }
  if (receiptDrop) {
    pendingReply(original);
    const firstCheck = await next(1);
    const passive = check => {
      assert.deepEqual(check.body, {...original.body, retry: true});
      assert.equal(check.selection, original.selection);
      assert.equal(check.scope, original.scope);
      assert.equal(check.renewal, undefined);
    };
    passive(firstCheck);
    const hide = hidden => page.evaluate(hidden => {
      Object.defineProperty(document, "hidden", {configurable: true, value: hidden});
      document.dispatchEvent(new Event("visibilitychange"));
    }, hidden);
    await hide(true);
    assert.equal(await page.evaluate(() => window.fixtureLookupAbort.aborted), true);
    pendingReply(firstCheck);
    await page.clock.fastForward(10_000);
    assert.equal(calls.length, 2, "hidden tabs do not check receipts");
    await hide(false);
    const resumed = await next(2);
    passive(resumed);
    await noManualCheck();
    await draft.fill("Keep this independent draft");
    await card(firstText).getByRole("button", {name: "Drop message", exact: true}).click();
    assert.equal(await page.evaluate(() => window.fixtureLookupAbort.aborted), true);
    acceptReply(resumed, 15);
    await expect(pending).toHaveCount(0);
    publishRow(firstText, 15);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText]);
    await expect(draft).toHaveValue("Keep this independent draft");
    await page.clock.fastForward(10_000);
    assert.equal(calls.length, 3, "Drop removes only the local receipt retry");
    return;
  }
  if (legacyAttempts.length) {
    assert(original.body.clientUserMessageId > legacyAttempts[0].id, "an older attachment UUID sorts before the qualified one");
    await capture(secondText);
    offer = "";
    original.reply(null);
    const absence = await next(1);
    lookup(absence, original);
    await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
    await expect(card(firstText)).toContainText("Sending…");
    await expect(olderRows).toHaveCount(legacyAttempts.length);
    const absenceReply = page.waitForResponse(response => response.url().endsWith("/message") && response.status() === 503);
    absence.reply({status: 503, headers: {"X-Workspace-Send-Renewal": "1"},
      json: {code: "message_not_sent", notSent: true, retryable: true}});
    assert.equal(await (await absenceReply).finished(), null);
    await expect(card(firstText)).toContainText("Sending…");
    assert.equal(calls.length, 2, "absence alone cannot issue when no offer is available");
    offer = renewedOffer;
    const newest = page.waitForResponse(response => response.url().endsWith("/thread/page") &&
      response.headers()["x-workspace-send-frontier"] === renewedOffer);
    await refresh();
    assert.equal(await (await newest).finished(), null);
    const renewed = await next(2);
    assert.deepEqual(renewed.body, original.body);
    assert.equal(renewed.selection, renewedOffer);
    offer = "e".repeat(64);
    publishRow(firstText, 15);
    acceptReply(renewed, 15);
    const successor = await next(3);
    assert.equal(successor.body.message, secondText);
    assert.equal(successor.body.retry, false);
    assert.notEqual(successor.body.clientUserMessageId, original.body.clientUserMessageId);
    publishRow(secondText, 16);
    acceptReply(successor, 16);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText, secondText]);
    await expect(pending).toHaveCount(legacyAttempts.length);
    assert.equal(calls.length, 4, "pending receipt checks did not block the qualified head or its successor");
    await expect.poll(() => [...new Set(legacyChecks)].sort(), {timeout: 24_000,
      message: "all eligible older receipts receive a turn"}).toEqual([...legacyByID.keys()]);
    assert(legacyTimes.every((time, index) => !index || time - legacyTimes[index - 1] >= 800),
      "the mixed queue must use the shared paced lookup lane");
    assert.equal(calls.length, 4, "settled IDs do not return to the scheduler");
    await noManualCheck();
    return;
  }
  if (retained) {
    await expect(page.locator('meta[name="protected-conversation-binding"]')).toHaveAttribute("content", owner);
    assert.equal(original.body.delivery, "steer");
    assert.equal(original.renewal, undefined);
    pendingReply(original);
    const check = await next(1);
    assert.deepEqual(check.body, {...original.body, retry: true});
    assert.equal(check.selection, original.selection);
    assert.equal(check.renewal, undefined);
    await noManualCheck();
    const steered = {clientUserMessageId: original.body.clientUserMessageId, turnId: turn, steered: true};
    check.reply({status: 202, json: steered});
    await expect(card(firstText)).toHaveAttribute("data-receipt-state", "accepted");
    await page.clock.runFor(250);
    assert.equal(calls.length, 2, "acceptance without an anchor must not reset the lookup timer");
    const unchanged = await next(2);
    assert.deepEqual(unchanged.body, check.body);
    const readsBeforeUnchanged = historyReads;
    unchanged.reply({status: 202, json: steered});
    await page.clock.runFor(750);
    assert.equal(historyReads, readsBeforeUnchanged, "an unchanged acceptance does not refresh History");
    assert.equal(calls.length, 3, "an unchanged acceptance keeps the same backoff");
    const anchored = await next(3);
    assert.deepEqual(anchored.body, check.body);
    assert.equal(anchored.scope, check.scope);
    assert.equal(anchored.selection, check.selection);
    assert.equal(anchored.renewal, undefined);
    await expect(card(firstText)).toHaveAttribute("data-receipt-state", "accepted");
    anchored.reply({status: 202, headers: {"X-Workspace-Input-Event": "event/15/steering_added"}, json: steered});
    await page.clock.fastForward(10_000);
    assert.equal(calls.length, 4);
    assert.equal(calls.filter(({body}) => !body.retry).length, 1);
    return;
  }
  if (denied || resumedCapability) {
    const savedAttempt = () => page.evaluate(id => {
      const target = document.body.dataset.protectedDirectKey;
      return JSON.parse(sessionStorage.getItem(`workspace-portal.protected-direct.${target}.unresolved.${id}`));
    }, original.body.clientUserMessageId);
    const deny = async (call, status) => {
      const response = page.waitForResponse(reply => reply.url().endsWith("/message") && reply.status() === status);
      call.reply({status, json: {error: "Authorization must be rechecked"}});
      assert.equal(await (await response).finished(), null);
      await page.clock.runFor(250);
      assert.equal((await savedAttempt())?.message, firstText);
    };
    pendingReply(original);
    const firstCheck = await next(1);
    lookup(firstCheck, original);
    const scope = original.scope, changed = denied?.[1] === "owner";
    const status = changed || resumedCapability ? 403 : Number(denied[1]);
    if (resumedCapability) await capture(secondText);
    landingDenied = true;
    await deny(firstCheck, status);
    await page.clock.fastForward(1_500);
    await refresh();
    await expect.poll(() => landingCalls.some(call => call.denied)).toBe(true);
    await page.clock.fastForward(500);
    assert.equal(calls.length, 2, "a timer or denied landing cannot release the paused lookup");
    landingDenied = false;
    landingRenewal = !resumedCapability;
    landingGate = Promise.withResolvers();
    if (changed) currentOwner = "f".repeat(64);
    await refresh();
    await expect.poll(() => landingCalls.some(call => !call.denied && call.owner === currentOwner)).toBe(true);
    assert.equal(calls.length, 2, "a new landing still in flight cannot resume the lookup");
    const authorized = page.waitForResponse(reply => reply.url() === url && !reply.request().isNavigationRequest() && reply.status() === 200);
    landingGate.resolve();
    landingGate = null;
    assert.equal(await (await authorized).finished(), null);
    if (changed) {
      await page.clock.fastForward(8_000);
      assert.equal(calls.length, 2, "a fresh landing for a different owner cannot resume the lookup");
      return;
    }
    if (resumedCapability) {
      offer = renewedOffer;
      await refresh();
      await page.clock.fastForward(3_000);
      await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
      await expect(card(firstText).getByRole("button", {name: "Drop message", exact: true})).toBeEnabled();
      await noManualCheck();
      assert.equal(calls.length, 2, "the absent capability cannot issue the younger Send or check the held head");
      assert.equal((await savedAttempt())?.message, firstText);
      landingRenewal = true;
      // Reproof without a renewal marker backs off before the next landing.
      await page.clock.fastForward(5_500);
      await refresh();
      await expect.poll(() => landingCalls.some(call => !call.denied && call.renewal)).toBe(true);
      const resumed = await next(2);
      lookup(resumed, original);
      await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
      publishRow(firstText, 15);
      acceptReply(resumed, 15);
      const successor = await next(3);
      assert.equal(successor.body.message, secondText);
      assert.equal(successor.body.retry, false);
      assert.notEqual(successor.body.clientUserMessageId, original.body.clientUserMessageId);
      await draft.fill("Preserve an independent draft");
      publishRow(secondText, 16);
      acceptReply(successor, 16);
      await refresh();
      await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText, secondText]);
      await expect(pending).toHaveCount(0);
      await expect(draft).toHaveValue("Preserve an independent draft");
      assert.deepEqual(calls.filter(call => !call.body.retry), [original, successor]);
      return;
    }
    const resumed = await next(2);
    lookup(resumed, original);
    assert.equal(resumed.scope, scope);
    assert(landingCalls.some(call => !call.denied && call.owner === owner), "new authorization preceded the resumed lookup");
    if (status === 403) {
      const previousDenials = landingCalls.filter(call => call.denied).length;
      landingDenied = true;
      await deny(resumed, status);
      await page.clock.fastForward(2_500);
      await refresh();
      await expect.poll(() => landingCalls.filter(call => call.denied).length).toBeGreaterThan(previousDenials);
      assert.equal(calls.length, 3, "repeated denial requires another fresh authorized landing");
      landingDenied = false;
      await refresh();
    }
    const accepted = status === 403 ? await next(3) : resumed;
    lookup(accepted, original);
    await draft.fill("Preserve an independent draft");
    publishRow(firstText, 15);
    acceptReply(accepted, 15);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText]);
    await expect(pending).toHaveCount(0);
    await expect(draft).toHaveValue("Preserve an independent draft");
    assert.deepEqual(calls.filter(call => !call.body.retry), [original]);
    return;
  }
  if (scenario === "legacy") {
    await capture(secondText);
    await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
    const waitingId = await page.evaluate(({id, owner, firstText, secondText, initialOffer}) => {
      const prefix = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}`;
      const key = `${prefix}.unresolved.${id}`;
      if (sessionStorage.getItem(key) === null) throw new Error("Missing durable first attempt");
      const order = JSON.parse(sessionStorage.getItem(`${prefix}.order`));
      const waiting = order.entries.find(row => row.message === secondText);
      // Reload the v171 form of the exact attempt while its original POST is lost.
      sessionStorage.setItem(key, JSON.stringify({id, message: firstText, selection: initialOffer}));
      sessionStorage.setItem(`${prefix}.order`, JSON.stringify({schema: 1,
        entries: [{id: waiting.id, message: secondText, action: "send", attachmentIds: [], state: "waiting"}],
        waitingOwners: {[waiting.id]: owner}}));
      return waiting.id;
    }, {id: original.body.clientUserMessageId, owner, firstText, secondText, initialOffer});
    offer = "";
    await page.reload();
    original.reply(null);
    assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0].type), "reload");
    const firstCheck = await next(1);
    lookup(firstCheck, original);
    await expect(card(firstText)).toContainText("Sending…");
    await noManualCheck();
    firstCheck.reply({status: 409, json: {error: "Message delivery could not be confirmed.",
      code: "message_delivery_unknown", notSent: false}});
    const failedCheck = await next(2);
    lookup(failedCheck, original);
    failedCheck.reply(null);
    const absence = await next(3);
    lookup(absence, original);
    assert.equal(calls.filter(call => !call.body.retry).length, 1);
    await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
    absence.reply({status: 503, headers: {"X-Workspace-Send-Renewal": "1"},
      json: {code: "message_not_sent", notSent: true, retryable: true}});
    await expect(card(firstText)).toBeVisible();
    assert.equal(calls.length, 4, "absence proof without a current offer must not issue");
    offer = renewedOffer;
    await refresh();
    const renewed = await next(4);
    assert.deepEqual(renewed.body, original.body);
    assert.equal(renewed.selection, renewedOffer);
    assert.equal(renewed.renewal, undefined);
    offer = "e".repeat(64);
    publishRow(firstText, 15);
    acceptReply(renewed, 15);
    const successor = await next(5);
    assert.deepEqual(successor.body, {message: secondText, clientUserMessageId: waitingId, retry: false});
    publishRow(secondText, 16);
    acceptReply(successor, 16);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText, secondText]);
    await expect(pending).toHaveCount(0);
    assert.equal(calls.length, 6);
    await noManualCheck();
    return;
  }

  if (["drop", "storage"].includes(scenario)) await capture(secondText);
  if (["drop", "late-winner"].includes(scenario)) {
    original.reply(null);
  } else {
    pendingReply(original);
  }
  const firstCheck = await next(1);
  lookup(firstCheck, original);
  await expect(card(firstText)).toContainText("Sending…");
  await noManualCheck();
  if (scenario === "refused") {
    await draft.fill("Independent later draft");
    firstCheck.reply({status: 503, json: {error: "The message was not sent.",
      code: "message_not_sent", notSent: true, retryable: false}});
    await expect(page.locator("#message-submission-status")).toHaveText("The message was not sent. Try again.");
    await expect(card(firstText)).toContainText("Not sent");
    await expect(draft).toHaveValue("Independent later draft");
    await page.clock.fastForward(10_000);
    assert.equal(calls.length, 2, "an exact terminal refusal settles automatic delivery");
    await noManualCheck();
    return;
  }
  if (scenario === "late-winner") {
    offer = "";
    const absence = page.waitForResponse(response => response.url().endsWith("/message") && response.status() === 503);
    firstCheck.reply({status: 503, headers: {"X-Workspace-Send-Renewal": "1"},
      json: {code: "message_not_sent", notSent: true, retryable: true}});
    const response = await absence;
    assert.equal(await response.finished(), null);
    await refresh();
    offer = renewedOffer;
    const newest = page.waitForResponse(response => response.url().endsWith("/thread/page") &&
      response.headers()["x-workspace-send-frontier"] === renewedOffer);
    await refresh();
    assert.equal(await (await newest).finished(), null);
    const renewed = await next(2);
    assert.deepEqual(renewed.body, original.body);
    assert.equal(renewed.selection, renewedOffer);
    landingRenewal = false;
    offer = "";
    const savedOffer = id => page.evaluate(id => {
      const key = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}.unresolved.${id}`;
      return JSON.parse(sessionStorage.getItem(key));
    }, id);
    const beforeReload = await savedOffer(original.body.clientUserMessageId);
    assert.deepEqual(beforeReload?.previousOffers, [{selection: original.selection}]);
    await page.reload();
    renewed.reply(null);
    assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0]?.type), "reload");
    assert.deepEqual(await savedOffer(original.body.clientUserMessageId), beforeReload);
    const binding = page.locator('meta[name="protected-conversation-binding"]');
    await expect(binding).toHaveAttribute("content", owner);
    assert.equal(await binding.getAttribute("data-send-lookup-renewal"), null);
    await expect(send).toHaveCount(0);

    const passiveLookup = (call, expected) => {
      assert.deepEqual(call.body, {...expected.body, retry: true});
      assert.equal(call.selection, expected.selection);
      assert.equal(call.scope, expected.scope);
      assert.equal(call.renewal, undefined);
    };
    const miss = {status: 409, json: {error: "Receipt has original selection"}};
    const latest = await next(3);
    passiveLookup(latest, renewed);
    latest.reply(miss);
    const deniedOld = await next(4);
    passiveLookup(deniedOld, original);
    landingDenied = true;
    const refusal = page.waitForResponse(reply => reply.url().endsWith("/message") && reply.status() === 403);
    deniedOld.reply({status: 403, json: {error: "Authorization must be rechecked"}});
    assert.equal(await (await refusal).finished(), null);
    await expect.poll(async () => {
      await refresh();
      return landingCalls.some(call => call.denied);
    }).toBe(true);
    assert.equal(calls.length, 5, "a denied lookup cannot advance to another selector without fresh admission");
    await expect(pending).toHaveCount(1);
    await expect(page.locator("#transcript .message.user")).toHaveText("Earlier input");

    landingDenied = false;
    await expect.poll(async () => {
      await refresh();
      return calls.length;
    }, {timeout: 10_000}).toBe(6);
    const resumed = await next(5);
    passiveLookup(resumed, renewed);
    resumed.reply(miss);
    const winner = await next(6);
    passiveLookup(winner, original);
    winner.reply({status: 202, json: {clientUserMessageId: original.body.clientUserMessageId, turnId: "", steered: false}});
    await expect(card(firstText)).toHaveAttribute("data-receipt-state", "accepted");
    // The accepted receipt may wait for the full passive backoff before it gains an anchor.
    await expect.poll(() => calls.length, {timeout: 10_000}).toBe(8);
    const anchored = await next(7);
    passiveLookup(anchored, original);
    publishRow(firstText, 15);
    acceptReply(anchored, 15);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText]);
    await expect(pending).toHaveCount(0);
    assert.deepEqual(calls.filter(call => !call.body.retry), [original, renewed]);
    return;
  }
  if (scenario === "owner") {
    currentOwner = "f".repeat(64);
    await page.reload();
    const binding = page.locator('meta[name="protected-conversation-binding"]');
    await expect(binding).toHaveAttribute("content", currentOwner);
    assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0].type), "reload");
    acceptReply(firstCheck, 15);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText("Earlier input");
    assert.equal(calls.length, 2, "a different owner cannot adopt the issued attempt");
    return;
  }
  if (scenario === "storage") {
    await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
    const id = original.body.clientUserMessageId;
    const replaceIssue = id => {
      const key = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}.unresolved.${id}`;
      if (sessionStorage.getItem(key) === null) throw new Error("Missing durable first attempt");
      const issue = JSON.parse(sessionStorage.getItem(key));
      issue.message = "Different saved input";
      sessionStorage.setItem(key, JSON.stringify(issue));
      return key;
    };
    const key = await page.evaluate(replaceIssue, id);
    acceptReply(firstCheck, 15);
    await expect(page.locator("#message-submission-status")).toContainText("Browser storage is unavailable");
    assert.equal(await page.evaluate(key => JSON.parse(sessionStorage.getItem(key)).message, key), "Different saved input");
    await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
    assert.equal(calls.length, 2, "a changed saved attempt cannot settle or release its successor");
    return;
  }
  if (scenario === "drop") {
    await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
    const drop = card(firstText).getByRole("button", {name: "Drop message", exact: true});
    await expect(drop).toHaveAttribute("title", /may still arrive if it was already submitted/);
    await drop.click();
    await expect(card(firstText)).toHaveCount(0);
    assert.equal(await page.evaluate(() => window.fixtureLookupAbort.aborted), true);
    offer = renewedOffer;
    await refresh();
    const successor = await next(2);
    assert.equal(successor.body.message, secondText);
    assert.equal(successor.body.retry, false);
    assert.notEqual(successor.body.clientUserMessageId, original.body.clientUserMessageId);
    // The local Drop must fence this late reply without hiding committed History.
    acceptReply(firstCheck, 15);
    await expect(card(firstText)).toHaveCount(0);
    publishRow(firstText, 15);
    publishRow(secondText, 16);
    acceptReply(successor, 16);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText, secondText]);
    await expect(pending).toHaveCount(0);
    assert.equal(calls.length, 3);
  } else {
    firstCheck.reply(null);
    const lateCheck = await next(2);
    lookup(lateCheck, original);
    publishRow(firstText, 15);
    acceptReply(lateCheck, 15);
    await refresh();
    await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", firstText]);
    await expect(pending).toHaveCount(0);
    assert.equal(calls.length, 3);
  }
  await noManualCheck();
}

async function checkProtectedNormalReturn(page, baseURL, slug, mode) {
  const home = baseURL + "/", url = home + slug + "/", originalD = mode === "back";
  const owner = "b".repeat(64), threadId = "a".repeat(32);
  const oldOffer = "c".repeat(64), newOffer = "d".repeat(64), successorOffer = "e".repeat(64);
  const firstText = "Resume the saved Direct after leaving", secondText = "Keep the later Send behind it";
  const calls = [], rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  let offer = oldOffer, historyGate;
  page.setDefaultTimeout(7500);
  if (mode === "copy") await page.addInitScript(() => {
    const fetch = window.fetch;
    window.fetch = (input, options) => {
      if (!String(input).endsWith("/message") || !JSON.parse(options.body).retry) return fetch(input, options);
      window.fixtureDropSignal = options.signal;
      return fetch(input, {...options, signal: undefined});
    };
  });
  await page.route(home, route => route.fulfill({contentType: "text/html",
    body: `<!doctype html><title>Fixture sessions</title><a href="/${slug}/">Return to session</a>`}));
  await page.route(url, async route => {
    const response = await route.fetch({ignoreHTTPSErrors: true});
    const source = await response.text();
    const scope = /<body\b[^>]*\bdata-conversation-scope="([0-9a-f]{64})"/.exec(source)?.[1];
    assert(scope, "the landing carries an authorized fixture scope");
    const marker = originalD ? " data-original-previous-primary" : "";
    const binding = `<meta name="protected-conversation-binding" content="${owner}" data-scope="${scope}" data-send-lookup-renewal${marker}>`;
    await route.fulfill({response, body: source.replace(/<meta name="protected-conversation-binding"[^>]*>/, "")
      .replace("</head>", binding + "</head>")});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", route => route.fulfill({json: {threadId, observedAtMs: Date.now(), currentState: "idle"}}));
  await page.route("**/thread/page**", async route => {
    if (historyGate) {
      historyGate.requested.resolve();
      await historyGate.promise;
    }
    await route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1", "X-Workspace-Send-Frontier": offer},
      json: {threadId, status: "idle", entries: rows, hasOlder: false}}).catch(() => {});
  });
  await page.route("**/message", async route => {
    const request = route.request(), headers = request.headers();
    const reply = Promise.withResolvers();
    calls.push({body: request.postDataJSON(), selection: headers["x-workspace-send-frontier"],
      scope: headers["x-workspace-conversation-scope"], renewal: headers["x-workspace-send-renewal"], reply: reply.resolve});
    const response = await reply.promise;
    if (response) await route.fulfill(response).catch(() => {});
    else await route.abort().catch(() => {});
  });
  const draft = page.locator("#message-form textarea"), send = page.locator("#message-send");
  const pending = page.locator(pendingRow), transcript = page.locator("#transcript .message.user");
  const next = count => expect.poll(() => calls.length, {timeout: 7500}).toBe(count);
  const capture = async text => { await draft.fill(text); await send.click(); await expect(draft).toHaveValue(""); };
  const lookup = (call, original) => {
    assert.deepEqual(call.body, {...original.body, retry: true});
    assert.equal(call.selection, original.selection);
    assert.equal(call.scope, original.scope);
    assert.equal(call.renewal, "1");
  };
  const notSent = value => ({status: 503, headers: {"X-Workspace-Send-Renewal": value},
    json: {code: "message_not_sent", notSent: true, retryable: true}});
  const accept = (call, sequence) => {
    const itemId = `event/${sequence}/input_received`;
    rows.push({itemId, kind: "userMessage", text: call.body.message});
    call.reply({status: 202, headers: {"X-Workspace-Input-Event": itemId},
      json: {clientUserMessageId: call.body.clientUserMessageId, turnId: "", steered: false}});
  };
  const stored = clientId => page.evaluate(clientId => {
    const prefix = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}`;
    return {attempt: JSON.parse(sessionStorage.getItem(`${prefix}.unresolved.${clientId}`)),
      waiting: JSON.parse(sessionStorage.getItem(`${prefix}.order`))?.entries ?? []};
  }, clientId);

  await page.goto(url);
  await expect(transcript).toHaveText("Earlier input");
  if (mode === "copy") {
    const key = await page.locator("body").getAttribute("data-protected-direct-key");
    const scope = await page.locator("body").getAttribute("data-conversation-scope");
    const id = "b3f53722-1a7d-4626-83d9-5501a08398ca";
    await page.locator("a.sidebar-home").click();
    await expect(page).toHaveURL(home);
    // Import a byte-identical saved attempt into this tab, without an opener
    // or an original Send. Only a server-backed reservation could advance it.
    await page.evaluate(({key, id, owner, firstText, oldOffer}) => {
      sessionStorage.setItem(`workspace-portal.protected-direct.${key}.unresolved.${id}`,
        JSON.stringify({id, owner, message: firstText, selection: oldOffer}));
    }, {key, id, owner, firstText, oldOffer});
    offer = newOffer;
    await page.getByRole("link", {name: "Return to session", exact: true}).click();
    assert.equal(await page.evaluate(() => Boolean(window.opener)), false);
    await next(1);
    const copied = {body: {clientUserMessageId: id, message: firstText, retry: false}, selection: oldOffer, scope};
    lookup(calls[0], copied);
    calls[0].reply(notSent("1"));
    await next(2);
    lookup(calls[1], copied);
    await pending.getByRole("button", {name: "Drop message", exact: true}).click();
    assert.equal(await page.evaluate(() => window.fixtureDropSignal.aborted), true);
    const lateProof = page.waitForResponse(response => response.url().endsWith("/message") &&
      response.headers()["x-workspace-send-renewal"] === "direct");
    calls[1].reply(notSent("direct"));
    assert.equal(await (await lateProof).finished(), null);
    assert.deepEqual((await stored(id)).attempt, null);
    await expect(transcript).toHaveText("Earlier input");
    await expect(pending).toHaveCount(0);
    assert.equal(calls.length, 2, "Drop fences the later proof and this copied attempt never issues");
    console.log("Mounted copied return: generic miss stays passive, Drop fences the pending Direct proof");
    return;
  }
  await capture(firstText);
  await next(1);
  const [original] = calls;
  const id = original.body.clientUserMessageId;
  assert.equal(original.selection, oldOffer);
  assert.equal(original.body.retry, false);
  assert.equal(original.renewal, undefined);
  const {attempt} = await stored(id);
  assert.deepEqual(attempt, {id, owner, message: firstText, selection: oldOffer});
  await page.evaluate(({id, originalD}) => {
    window.fixtureOriginalDocument = true;
    if (!originalD) return;
    // Simulate the original D attempt written before rows carried owners.
    const key = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}.unresolved.${id}`;
    const {owner, ...legacy} = JSON.parse(sessionStorage.getItem(key));
    sessionStorage.setItem(key, JSON.stringify(legacy));
  }, {id, originalD});
  await page.locator("a.sidebar-home").click();
  await expect(page).toHaveURL(home);
  original.reply(null);
  offer = newOffer;
  historyGate = {...Promise.withResolvers(), requested: Promise.withResolvers()};
  if (originalD) await page.goBack();
  else await page.getByRole("link", {name: "Return to session", exact: true}).click();
  await expect(page).toHaveURL(url);
  await expect.poll(() => page.evaluate(() => ({
    originalDocument: window.fixtureOriginalDocument === true, type: performance.getEntriesByType("navigation")[0]?.type,
    opener: Boolean(window.opener),
  }))).toEqual({originalDocument: false, type: originalD ? "back_forward" : "navigate", opener: false});
  await historyGate.requested.promise;
  await page.waitForTimeout(1_250);
  assert.equal(calls.length, 1, "the returning document must wait for current History");
  historyGate.resolve();
  historyGate = null;
  await next(2);
  lookup(calls[1], original);

  await capture(secondText);
  await expect(pending).toHaveCount(2);
  await expect(pending.nth(0)).toContainText(firstText);
  await expect(pending.nth(1)).toContainText(secondText);
  await expect(pending.nth(1)).toHaveAttribute("data-receipt-state", "waiting");
  const waiting = (await stored(id)).waiting;
  assert.equal(waiting.length, 1);
  assert.equal(waiting[0].message, secondText);
  assert.notEqual(waiting[0].id, id);
  await draft.fill("Keep the independent draft");

  calls[1].reply(notSent("1"));
  await next(3);
  lookup(calls[2], original);
  assert.deepEqual((await stored(id)).waiting, waiting, "a generic miss preserves the younger queue position");
  assert.deepEqual(calls.filter(call => !call.body.retry), [original]);

  calls[2].reply(notSent("direct"));
  await next(4);
  const renewed = calls[3];
  assert.deepEqual(renewed.body, original.body);
  assert.equal(renewed.selection, newOffer);
  assert.equal(renewed.scope, original.scope);
  assert.equal(renewed.renewal, undefined);
  await expect(pending.nth(1)).toHaveAttribute("data-receipt-state", "waiting");

  offer = successorOffer;
  accept(renewed, 15);
  await next(5);
  const successor = calls[4];
  assert.deepEqual(successor.body, {clientUserMessageId: waiting[0].id, message: secondText, retry: false});
  assert.equal(successor.selection, successorOffer);
  assert.equal(successor.scope, original.scope);
  assert.equal(successor.renewal, undefined);
  accept(successor, 16);
  await expect(transcript).toHaveText(["Earlier input", firstText, secondText]);
  await expect(pending).toHaveCount(0);
  await expect(draft).toHaveValue("Keep the independent draft");
  assert.deepEqual(calls.filter(call => !call.body.retry), [original, renewed, successor]);
  console.log(`Mounted ${mode} return: one same-ID Direct on reserved proof, generic miss passive, exact FIFO handoff`);
}

async function checkProtectedLoadingAndRegrant(page, baseURL, slug, sameRoster) {
  const url = `${baseURL}/${slug}/`, oldScope = "e".repeat(64), newScope = "f".repeat(64);
  const historyReads = [], landings = [];
  let teamStats = 0;
  const first = Promise.withResolvers(), warm = Promise.withResolvers(), landing = Promise.withResolvers();
  let phase = "cold";
  page.setDefaultTimeout(5000);
  await page.clock.install();
  await page.route("**/team-stats?**", route => {
    const query = new URL(route.request().url()).searchParams;
    if (!query.has("peers")) teamStats++;
    return route.fulfill({json: {teamScope: "b".repeat(64), roster: "6", focused: query.get("peers"), members: []}});
  });
  await page.route(url, async route => {
    if (route.request().isNavigationRequest()) return route.continue();
    landings.push(phase);
    if (phase === "denied") return route.fulfill({status: 403});
    assert.equal(phase, "renewed");
    const response = await route.fetch({ignoreHTTPSErrors: true});
    let html = await response.text();
    assert(html.includes(`data-scope="${oldScope}"`));
    if (!sameRoster) html = html.replace('data-protected-roster="6"', 'data-protected-roster="7"');
    await landing.promise;
    return route.fulfill({response, body: html.replace(`data-scope="${oldScope}"`, `data-scope="${newScope}"`)});
  });
  await page.route("**/activity", route => route.fulfill({json: {currentState: "idle", observedAtMs: Date.now()}}));
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/thread/page", async route => {
    const scope = route.request().headers()["x-workspace-conversation-scope"];
    const stage = phase;
    historyReads.push([stage, scope]);
    if (stage === "retired" || stage === "denied") {
      if (stage === "retired") phase = "renewed";
      return route.fulfill({status: 404, json: {code: "conversation_scope_retired"}});
    }
    if (stage === "cold") await first.promise;
    if (stage === "warm") await warm.promise;
    const text = stage === "renewed" ? "Conversation after regrant" : "Last verified conversation";
    return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1"}, json: {
      threadId: "a".repeat(32), status: "idle", hasOlder: false,
      entries: [{itemId: "event/12/input_received", kind: "userMessage", text}],
    }});
  });
  const refresh = async () => {
    await page.clock.fastForward(300);
    await page.evaluate(() => dispatchEvent(new Event("online")));
  };
  const transcript = page.locator("#transcript"), rows = transcript.locator(".message");
  const team = page.locator("#session-tab-team"), notice = page.locator("#conversation-connection");
  const draft = page.locator("#message-form textarea");
  const teamLabel = async text => {
    await expect(team).toHaveAccessibleName(text);
    await expect(team).toHaveAttribute("title", text);
    await expect(team.locator(".rail-label")).toHaveText(text);
    await expect(team).toHaveAttribute("aria-selected", "false");
  };
  await page.goto(url);
  await expect.poll(() => historyReads.length).toBe(1);
  await expect(transcript).toContainText("Loading conversation…");
  await expect(notice).toBeHidden();
  await teamLabel("Team (4)");
  first.resolve();
  await expect(rows).toHaveText("Last verified conversation");
  await draft.fill("Retained independent draft");
  phase = "warm";
  await refresh();
  await expect.poll(() => historyReads.length).toBe(2);
  await expect(rows).toHaveText("Last verified conversation");
  await expect(notice).toBeHidden();
  await teamLabel("Team (4)");
  const warmReply = page.waitForResponse(response => response.url().endsWith("/thread/page"));
  warm.resolve();
  assert.equal(await (await warmReply).finished(), null);
  await page.clock.fastForward(300);

  phase = "retired";
  // The retired request was made under the old scope. Let its exact
  // replacement landing start, then hold the landing before it is applied.
  const retiredReply = page.waitForResponse(response => response.url().endsWith("/thread/page") && response.status() === 404);
  await refresh();
  await retiredReply;
  await page.clock.fastForward(300);
  await expect.poll(() => landings.length).toBe(1);
  await expect(rows).toHaveText("Last verified conversation");
  await expect(page.locator("#transcript-entries")).toHaveAttribute("inert", "");
  await teamLabel("Team (?)");
  landing.resolve();
  await expect.poll(() => page.locator("body").getAttribute("data-conversation-scope")).toBe(newScope);
  // The navigation count is restored from all four retained seats in the
  // authorized landing, including an unready one, before opening Team.
  await teamLabel(sameRoster ? "Team (4)" : "Team (?)");
  await page.clock.fastForward(400);
  await expect(rows).toHaveText("Conversation after regrant");
  assert.deepEqual(historyReads, [["cold", oldScope], ["warm", oldScope], ["retired", oldScope], ["renewed", newScope]]);
  assert.deepEqual(landings, ["renewed"]);
  await expect(draft).toHaveValue("Retained independent draft");

  phase = "denied";
  await refresh();
  await page.clock.fastForward(400);
  await expect.poll(() => landings).toEqual(["renewed", "denied"]);
  await expect(rows).toHaveCount(0);
  await teamLabel("Team (?)");
  await expect(notice).toContainText("Couldn’t load the conversation.");
  await expect(draft).toHaveValue("Retained independent draft");
  assert.equal(teamStats, 0, "restoring the rail never issues a Team inventory read");
}

async function checkProtectedQueueWait(page, baseURL, slug) {
  const activity = Promise.withResolvers(), queue = Promise.withResolvers();
  let activityReads = 0, queueReads = 0, failing = false;
  await page.clock.install();
  await page.route("**/thread/page", route => route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1"}, json: {
    threadId: "a".repeat(32), status: "idle", entries: [], hasOlder: false,
  }}));
  await page.route("**/activity", async route => {
    activityReads++;
    await activity.promise;
    if (failing) return route.fulfill({status: 503, json: {}});
    const observedAtMs = await page.evaluate(() => Date.now());
    return route.fulfill({json: {currentState: "idle", observedAtMs, stateSinceMs: observedAtMs - 1000}});
  });
  await page.route("**/queue", async route => {
    queueReads++;
    await queue.promise;
    if (failing) return route.fulfill({status: 503, json: {}});
    return route.fulfill({json: [{id: "b".repeat(64), text: "Verified native queue row", editable: true}]});
  });
  await page.goto(`${baseURL}/${slug}/`);
  const panel = page.locator("#queue-panel"), wait = page.locator("#queue-wait");
  const notice = page.locator("#queue-status"), activityBadge = page.locator("#codex-status");
  await expect.poll(() => [activityReads, queueReads]).toEqual([1, 1]);
  await expect(panel).toBeHidden();
  await expect(notice).toBeHidden();
  await expect(activityBadge).toBeHidden();
  queue.resolve();
  await expect(panel.locator("li")).toHaveText(/Verified native queue row/);
  await expect(wait).toHaveText(/^In this queue for at least \ds$/);
  await expect(notice).toBeHidden();
  await page.clock.runFor(5_100);
  activity.resolve();
  await expect(activityBadge).toHaveText("Idle");
  await expect(wait).toHaveText(/^Waiting for the next turn · In this queue for at least [5-6]s$/);
  assert.deepEqual([activityReads, queueReads], [1, 2]);

  failing = true;
  await page.clock.runFor(35_100);
  await expect(wait).toHaveText(/^In this queue for at least /);
  await expect(panel.locator("li")).toHaveCount(1);
  failing = false;
  await page.clock.runFor(6_000);
  await expect(wait).toHaveText(/^Waiting for the next turn · /);

  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", {configurable: true, value: true});
    document.dispatchEvent(new Event("visibilitychange"));
  });
  failing = true;
  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", {configurable: true, value: false});
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect(wait).toHaveText(/^In this queue for at least /);
  await expect(panel.locator("li")).toHaveCount(1);
}

async function checkProtectedComposerOfferOrder(browser, baseURL, slug) {
  const threadId = "a".repeat(32), turn = "b".repeat(32), token = "c".repeat(64);
  const first = {itemId: "event/4/input_received", kind: "userMessage", text: "Initial input"};
  const newest = {itemId: "event/8/input_received", kind: "userMessage", text: "Settled snapshot"};
  for (const order of ["older-first", "older-last", "newer-first"]) {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    const activity = Promise.withResolvers(), history = Promise.withResolvers();
    let activityReads = 0, historyReads = 0, writes = 0;
    try {
      await page.clock.install();
      await page.route("**/activity", async route => {
        const index = ++activityReads;
        if (index > 1) await activity.promise;
        const observedAtMs = await page.evaluate(() => Date.now());
        return route.fulfill({headers: {"X-Workspace-Steer-Frontier": token,
          "X-Workspace-Queue-Frontier": token, "X-Workspace-Turn-Counts": "1"}, json: {
          threadId, currentState: "working", currentTurnId: index > 1 && order === "newer-first" ? "d".repeat(32) : turn,
          observedAtMs, stateSinceMs: observedAtMs - 100, messages: 1, toolCalls: 0,
        }});
      });
      await page.route("**/queue", route => route.fulfill({json: []}));
      await page.route("**/thread/page", async route => {
        const initial = ++historyReads === 1;
        if (!initial) await history.promise;
        return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1",
          ...(!initial ? {"X-Workspace-Send-Frontier": token} : {})}, json: {
          threadId, status: initial ? "active" : "idle", entries: initial ? [first] : [first, newest], hasOlder: false,
        }});
      });
      await page.route("**/message", route => { writes++; return route.fulfill({status: 409, json: {}}); });
      await page.goto(`${baseURL}/${slug}/`);
      const send = page.locator("#message-send"), queue = page.locator("#message-queue");
      const draft = page.locator("#message-form textarea");
      await expect(page.getByText(first.text, {exact: true})).toBeVisible();
      await draft.fill("Retained draft after a turn transition");
      await expect(queue).toBeEnabled();
      await expect(send).toHaveText("Steer now");
      const startActivity = async () => {
        await page.clock.runFor(5100);
        await expect.poll(() => activityReads).toBe(2);
      };
      if (order !== "newer-first") await startActivity();
      await page.evaluate(() => window.dispatchEvent(new Event("online")));
      await expect.poll(() => historyReads).toBe(2);
      if (order === "newer-first") await startActivity();
      const releaseActivity = async () => {
        const reply = page.waitForResponse(response => response.url().endsWith("/activity"));
        activity.resolve();
        await (await reply).finished();
        await page.clock.runFor(32);
      };
      if (order !== "older-last") await releaseActivity();
      history.resolve();
      await expect(page.getByText(newest.text, {exact: true})).toBeVisible();
      if (order === "older-last") await releaseActivity();
      await expect(send).toHaveText(order === "newer-first" ? "Steer now" : "Send");
      if (order === "newer-first") {
        await expect(queue).toBeEnabled();
      } else {
        await expect(queue).toBeHidden();
        await queue.dispatchEvent("click");
      }
      await expect(send).toBeEnabled();
      await expect(draft).toHaveValue("Retained draft after a turn transition");
      assert.equal(writes, 0);
    } finally { await page.close(); }
  }
}

async function checkProtectedBrowserReturn(baseURL, slug, executablePath, workingWidth = 0) {
  const browser = await firefox.launch({channel: "moz-firefox", executablePath, headless: true,
    firefoxUserPrefs: {"focusmanager.testmode": false, "browser.link.open_newwindow": 3, "browser.link.open_newwindow.restriction": 0}});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true,
      ...(workingWidth ? {viewport: {width: workingWidth, height: 844}} : {})});
    const url = `${baseURL}/${slug}/`, threadId = "a".repeat(32), offer = "c".repeat(64);
    const status = workingWidth ? "Working" : "Idle", turn = "d".repeat(32);
    const rows = Array.from({length: 24}, (_, index) => ({
      itemId: `event/${index + 12}/input_received`, kind: "userMessage", text: `Protected row ${index + 1}`.repeat(4),
    }));
    const originalQueue = {id: "b".repeat(64), text: "Last verified native queue row", editable: true};
    const extraQueue = {id: "d".repeat(64), text: "Second native queue row", editable: true};
    const reads = {history: 0, activity: 0, queue: 0};
    const writes = [];
    let pending = null, navigations = 0, landings = 0, queueOffered = true;
    page.setDefaultTimeout(7500);
    await page.clock.install();
    page.on("request", request => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations++;
      if (!["GET", "HEAD", "OPTIONS"].includes(request.method())) writes.push(request.method());
      if (request.url() === url) landings++;
    });
    const read = async (name, route, response) => {
      reads[name]++;
      if (pending) await pending[name].promise;
      return route.fulfill(await response());
    };
    await page.route("**/queue", route => read("queue", route, () => ({json: pending?.queueRows || [originalQueue]})));
    await page.route("**/activity", route => read("activity", route, async () => {
      const observedAtMs = await page.evaluate(() => Date.now());
      return {headers: {"X-Workspace-Controller-Attached": "0", ...(workingWidth ? {
        "X-Workspace-Steer-Frontier": offer,
        ...(queueOffered ? {"X-Workspace-Queue-Frontier": "e".repeat(64)} : {}),
      } : {})}, json: {threadId, currentState: workingWidth ? "working" : "idle", currentTurnId: workingWidth ? turn : "",
        observedAtMs, stateSinceMs: observedAtMs - 1000}};
    }));
    await page.route("**/thread/page", route => read("history", route, () => ({
      headers: {"X-Workspace-History-Projection": "public-v1", ...(!workingWidth ? {"X-Workspace-Send-Frontier": offer} : {})},
      json: {threadId, status: workingWidth ? "active" : "idle", hasOlder: false, entries: rows},
    })));
    await page.route("**/message", route => route.fulfill({status: 409, json: {}}));
    await page.goto(url);
    const transcript = page.locator("#transcript"), draft = page.locator("#message-form textarea");
    const send = page.locator("#message-send"), notice = page.locator("#conversation-connection");
    const queue = page.locator("#queue-panel"), queueRows = queue.locator("li"), queueNotice = page.locator("#queue-status");
    const activityBadge = page.locator("#codex-status"), filter = page.getByRole("tab", {name: "All", exact: true});
    const messages = transcript.locator(".message.user"), newOutput = page.locator("#new-output");
    const unsent = "Keep the unsent draft across a browser tab return";
    const controller = "No other client had input control at the last check.";
    const gap = () => transcript.evaluate(node => Math.abs(node.scrollHeight - node.clientHeight - node.scrollTop));
    const atBottom = () => expect.poll(gap).toBeLessThanOrEqual(2);
    const anchor = () => transcript.evaluate(node => {
      const top = node.getBoundingClientRect().top;
      const row = [...node.querySelectorAll("[data-transcript-entry-key]")].find(candidate => candidate.getBoundingClientRect().bottom > top);
      return {id: row?.dataset.transcriptEntryKey, offset: row?.getBoundingClientRect().top - top};
    });
    const anchored = async keeper => {
      await expect.poll(async () => (await anchor()).id).toBe(keeper.id);
      await expect.poll(async () => Math.abs((await anchor()).offset - keeper.offset)).toBeLessThanOrEqual(2);
    };
    const wheelEarlier = async () => {
      const before = await anchor();
      await transcript.hover();
      await page.mouse.wheel(0, -360);
      await expect.poll(async () => (await anchor()).id).not.toBe(before.id);
      await expect.poll(gap).toBeGreaterThan(150);
      // Let the wheel's final scroll event establish the new visible anchor.
      await page.clock.runFor(250);
      return anchor();
    };
    await expect(messages).toHaveCount(rows.length);
    await expect(queueRows).toHaveText([new RegExp(originalQueue.text)]);
    await expect(activityBadge).toHaveAttribute("title", controller);
    await filter.click();
    await draft.fill(unsent);
    await expect(send).toBeEnabled();
    if (workingWidth) {
      await expect(send).toHaveText("Steer now");
      await expect(page.locator("#message-queue")).toBeEnabled();
    }
    await atBottom();
    let keeper = await wheelEarlier();
    const heldFrames = [];

    await page.evaluate(({status, workingWidth}) => {
      const visibility = [], lost = new Set();
      const frames = {count: 0, modes: new Set(), top: new Set(), bottom: new Set(), rowY: new Set()};
      window.fixtureBrowserReturn = {visibility, lost, frames, capture: false};
      document.addEventListener("visibilitychange", () => visibility.push(document.visibilityState));
      const link = document.createElement("a");
      link.href = "about:blank"; link.target = "_blank"; link.id = "fixture-other-tab";
      document.body.append(link);
      const sample = () => {
        if (!document.hidden && document.querySelector("#codex").classList.contains("active")) {
          if (!document.querySelector("#transcript .message.user")) lost.add("History");
          const queue = document.querySelector("#queue-panel");
          if (queue.hidden || !queue.querySelector("li")?.textContent.includes("Last verified native queue row")) lost.add("Queue");
          if (!document.querySelector("#conversation-connection").hidden) lost.add("History warning");
          if (!document.querySelector("#queue-status").hidden) lost.add("Queue warning");
          if (document.querySelector("#codex-status").textContent !== status) lost.add("Activity");
          const probe = window.fixtureBrowserReturn;
          if (workingWidth && probe.capture) {
            const transcript = document.querySelector("#transcript"), box = transcript.getBoundingClientRect();
            const row = [...transcript.querySelectorAll("[data-transcript-entry-key]")]
              .find(node => node.dataset.transcriptEntryKey === probe.anchor);
            const send = document.querySelector("#message-send"), queueAction = document.querySelector("#message-queue");
            frames.count++;
            frames.modes.add([send.textContent.trim(), queueAction.hidden].join("/"));
            frames.top.add(box.top);
            frames.bottom.add(box.bottom);
            if (row) frames.rowY.add(row.getBoundingClientRect().top);
          }
        }
        requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    }, {status, workingWidth});
    const openOther = async () => {
      const opened = page.waitForEvent("popup");
      await page.locator("#fixture-other-tab").evaluate(link => link.click());
      return opened;
    };
    let other = workingWidth ? null : await openOther();
    const assertFrame = async (count, expectedQueue) => {
      await expect(messages).toHaveCount(count);
      await expect(queueRows).toHaveText(expectedQueue.map(row => new RegExp(row.text)));
      await expect(queue).toBeVisible();
      await expect(notice).toBeHidden();
      await expect(queueNotice).toBeHidden();
      await expect(activityBadge).toHaveText(status);
      await expect(filter).toHaveAttribute("aria-selected", "true");
      await expect(draft).toHaveValue(unsent);
      if (keeper) await anchored(keeper);
      else await atBottom();
      assert.equal(navigations, 1, "the original document remains mounted");
      assert.equal(landings, 1, "a same-scope refresh did not request a new landing");
      assert.deepEqual(writes, [], "foreground refresh issued no writes");
    };
    const release = async (name, suffix) => {
      const reply = page.waitForResponse(item => item.url().endsWith(suffix) && item.ok());
      pending[name].resolve();
      assert.equal(await (await reply).finished(), null);
      await page.clock.runFor(50);
    };
    let shownQueue = [originalQueue];
    for (const [index, followBottom] of (workingWidth ? [false, true, true] : [false, true]).entries()) {
      const sectionReturn = index === 2;
      if (sectionReturn) {
        await page.locator('[data-session-tab="settings"]').click();
        await expect(transcript).toBeHidden();
      }
      const measured = workingWidth && index === 0;
      const frameBaseline = measured ? await page.evaluate(key => {
        const transcript = document.querySelector("#transcript"), box = transcript.getBoundingClientRect();
        const row = [...transcript.querySelectorAll("[data-transcript-entry-key]")]
          .find(node => node.dataset.transcriptEntryKey === key);
        return {top: box.top, bottom: box.bottom, rowY: row.getBoundingClientRect().top};
      }, keeper.id) : null;
      if (!sectionReturn) {
        other ||= await openOther();
        // The first popup may already be selected before the explicit switch.
        await other.bringToFront();
        await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("hidden");
      }
      const hiddenAt = await page.evaluate(() => Date.now()), before = {...reads};
      await page.clock.fastForward(60_000);
      assert.ok(await page.evaluate(() => Date.now()) - hiddenAt >= 60_000);
      assert.deepEqual(reads, before, "the hidden document did not refresh");
      if (!sectionReturn) assert.equal(await queue.evaluate(el => el.hidden), false, "pausing the file picker leaves queue space intact");
      const next = Object.fromEntries(Object.entries(before).map(([name, count]) => [name, count + 1]));
      const queueRowsAfter = followBottom ? [originalQueue] : [originalQueue, extraQueue];
      pending = {history: Promise.withResolvers(), activity: Promise.withResolvers(), queue: Promise.withResolvers(),
        queueRows: queueRowsAfter};

      await page.evaluate(({capture, key}) => {
        const fixture = window.fixtureBrowserReturn;
        Object.assign(fixture, {capture, anchor: key});
        Object.values(fixture.frames).forEach(value => { if (value instanceof Set) value.clear(); });
        fixture.frames.count = 0;
      }, {capture: Boolean(measured || sectionReturn), key: keeper?.id});
      if (sectionReturn) await page.locator('[data-session-tab="codex"]').click();
      else await page.bringToFront();
      await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("visible");
      assert.deepEqual(await page.evaluate(() => window.fixtureBrowserReturn.visibility),
        Array.from({length: Math.min(2, index + 1)}, () => ["hidden", "visible"]).flat());
      await expect.poll(() => ({...reads})).toEqual(next);
      await assertFrame(rows.length, shownQueue);
      await expect(send).toBeDisabled();
      if (workingWidth) await expect(page.locator("#message-queue")).toBeDisabled();
      if (measured || sectionReturn) {
        const samples = await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => {
          const probe = window.fixtureBrowserReturn;
          probe.capture = false;
          const {count, modes, top, bottom, rowY} = probe.frames;
          resolve({count, modes: [...modes], top: [...top], bottom: [...bottom], rowY: [...rowY]});
        })));
        assert.ok(samples.count > 0, "observed visible frames with the three reads still held");
        console.log("Working tab return held frames", {width: workingWidth, frameBaseline, samples});
        heldFrames.push({modes: samples.modes, stable: !measured || ["top", "bottom", "rowY"].every(field =>
          samples[field].length > 0 && samples[field].every(value => Math.abs(value - frameBaseline[field]) <= 2))});
      }
      await expect(queueRows.first()).toHaveAttribute("inert", "");
      await expect(activityBadge).not.toHaveAttribute("title", controller);
      if (!followBottom) {
        keeper = await wheelEarlier();
        await assertFrame(rows.length, shownQueue);
      }

      const height = await transcript.evaluate(node => node.clientHeight);
      await release("queue", "/queue");
      await assertFrame(rows.length, queueRowsAfter);
      if (!sectionReturn) {
        assert.notEqual(await transcript.evaluate(node => node.clientHeight), height, "the native Queue update resized the transcript");
      }
      await expect(queueRows.first()).not.toHaveAttribute("inert", "");
      await expect(send).toBeDisabled();

      if (sectionReturn) queueOffered = false;
      await release("activity", "/activity");
      await expect(activityBadge).toHaveAttribute("title", controller);
      await assertFrame(rows.length, queueRowsAfter);
      if (!workingWidth) await expect(send).toBeDisabled();

      const fresh = {itemId: `event/${40 + index}/input_received`, kind: "userMessage", text: `Fresh row after return ${index + 1}`};
      rows.push(fresh);
      await release("history", "/thread/page");
      await expect(transcript.getByText(fresh.text, {exact: true})).toHaveCount(1);
      await assertFrame(rows.length, queueRowsAfter);
      await expect(send).toBeEnabled();
      if (sectionReturn) {
        await expect(send).toHaveText("Steer now");
        await expect(page.locator("#message-queue")).toBeHidden();
      }
      assert.deepEqual(reads, next, "one Queue, Activity and Newest read per return");
      assert.deepEqual(await page.evaluate(() => [...window.fixtureBrowserReturn.lost]), []);

      shownQueue = queueRowsAfter;
      pending = null;
      if (!followBottom) {
        await expect(newOutput).toBeVisible();
        await newOutput.click();
        await atBottom();
        keeper = null;
      } else {
        await expect(newOutput).toBeHidden();
      }
    }
    if (workingWidth) assert.deepEqual(heldFrames, Array.from({length: 2}, () => ({
      modes: ["Steer now/false"], stable: true,
    })),
      "unproved working actions keep their labels and measured footprint with all reads held");
    await other.close();
    console.log("Mounted native Firefox returned twice after 60s hidden with independently held Queue, Activity and Newest, a retained draft and filter, reading anchors, bottom follow and no writes");
  } finally { await browser.close(); }
}


async function checkProtectedTranscriptStability(page, baseURL, slug, size) {
  const threadId = "a".repeat(32), turnId = "d".repeat(32);
  const timestamp = "2026-01-02T03:04:05Z";
  const tool = {itemId: "event/40/tool_finished", kind: "tool", text: "Tool finished", timestamp,
    summary: "exec_command", activity: {status: "succeeded"},
    details: JSON.stringify({startSeq: 39, status: "succeeded", durationMs: 42, exitCode: 0})};
  const rows = Array.from({length: size}, (_, i) => ({
    itemId: "event/" + (50 + i) + "/input_received", kind: "userMessage",
    text: ("Conversation row " + (i + 1) + " ").repeat(4).trim(), timestamp,
  }));
  rows.splice(size - 5, 0, tool);
  const answer = {itemId: turnId + "/0", kind: "agentMessage", text: "New answer below the disclosure", timestamp};
  let historyReads = 0;
  const writes = [];
  page.on("request", request => {
    if (!["GET", "HEAD", "OPTIONS"].includes(request.method())) writes.push(request.method());
  });
  await page.clock.install();
  await page.route("**/codex/assets/conversation.js?*", async route => {
    const response = await route.fetch();
    const source = await response.text();
    const presenter = "export function formatTranscriptTimestamp(entry, options) {";
    assert.equal(source.split(presenter).length, 2, "the selected shared timestamp presenter is mounted");
    const count = "window.fixtureTimestampCalls = (window.fixtureTimestampCalls || 0) + 1;";
    await route.fulfill({response, body: source.replace(presenter, presenter + "\n  " + count)});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", async route => {
    const observedAtMs = await page.evaluate(() => Date.now());
    return route.fulfill({headers: {"X-Workspace-Turn-Counts": "1"}, json: {
      threadId, currentState: "working", currentTurnId: turnId, observedAtMs, stateSinceMs: observedAtMs - 1000,
      startedAtMs: observedAtMs - 1000, coverageComplete: true, messages: 1, toolCalls: 1,
    }});
  });
  await page.route("**/thread/page", route => {
    historyReads++;
    return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1"},
      json: {threadId, status: "active", entries: rows, hasOlder: false}});
  });
  await page.goto(baseURL + "/" + slug + "/");
  const log = page.locator("#transcript-entries");
  await expect(log.locator(".message.user")).toHaveCount(size);
  await page.getByRole("tab", {name: "All", exact: true}).click();
  const disclosure = log.locator("details.codex-activity-details");
  const summary = disclosure.locator("summary");
  await expect(log.locator(".message")).toHaveCount(size + 1);
  await expect(page.locator("#codex-work-counts")).toHaveText("1 message · 1 tool call");
  const transcript = page.locator("#transcript");
  await transcript.hover();
  await page.mouse.wheel(0, -300);
  await expect.poll(() => transcript.evaluate(node => node.scrollHeight - node.clientHeight - node.scrollTop))
    .toBeGreaterThan(150);
  await page.clock.runFor(200);
  await summary.click();
  // Firefox and Chromium differ in whether a pointer click focuses summary.
  await summary.focus();
  await expect(summary).toBeFocused();
  await expect(disclosure).toHaveJSProperty("open", true);
  await page.evaluate(() => {
    const log = document.querySelector("#transcript-entries"), summary = log.querySelector("details summary");
    const survivors = new Set(log.children);
    const status = ["#codex-status", "#codex-work-label", "#codex-work-counts"].map(id => document.querySelector(id));
    const observe = (targets, options, report) => {
      const observer = new MutationObserver(report);
      for (const target of targets) observer.observe(target, options);
      return observer;
    };
    const fixture = window.fixtureTranscript = {row: summary, disconnected: new Set(), statusWrites: 0, focusLost: 0};
    const sampleFrame = () => {
      if (document.activeElement !== summary) fixture.focusLost++;
      requestAnimationFrame(sampleFrame);
    };
    requestAnimationFrame(sampleFrame);
    observe([log], {childList: true}, records => {
      for (const record of records) for (const node of record.removedNodes) {
        if (survivors.has(node)) fixture.disconnected.add(node);
      }
    });
    observe(status, {childList: true, characterData: true, subtree: true, attributes: true,
      attributeFilter: ["title", "aria-label"]}, records => { fixture.statusWrites += records.length; });
  });
  const sample = () => page.evaluate(() => {
    const {row, disconnected, statusWrites, focusLost} = window.fixtureTranscript;
    const transcript = document.querySelector("#transcript");
    return {formats: window.fixtureTimestampCalls, disconnections: disconnected.size, statusWrites, focusLost,
      focused: document.activeElement === row, rowY: row.getBoundingClientRect().top,
      top: transcript.getBoundingClientRect().top, bottom: transcript.getBoundingClientRect().bottom};
  });
  const refresh = async () => {
    const before = historyReads;
    const reply = page.waitForResponse(item => item.url().endsWith("/thread/page") && item.ok());
    await page.clock.fastForward(350);
    await page.evaluate(() => dispatchEvent(new Event("online")));
    assert.equal(await (await reply).finished(), null);
    await page.clock.runFor(50);
    assert.equal(historyReads, before + 1, "one Newest per explicit refresh");
  };
  const initial = await sample();
  assert.ok(initial.formats >= size, "the instrumented presenter formats the initial conversation");
  assert.ok(initial.rowY >= initial.top && initial.rowY < initial.bottom, "the disclosure is in the reading viewport");
  await page.clock.runFor(1200);
  const ticked = await sample();
  await refresh();
  const unchanged = await sample();

  rows.push(answer);
  await refresh();
  await expect(log.getByText(answer.text, {exact: true})).toHaveCount(1);
  const appended = await sample();
  await expect(page.locator("#new-output")).toBeVisible();
  await expect(disclosure).toHaveJSProperty("open", true);
  console.log("Mounted transcript stability", {size, initial, ticked, unchanged, appended});

  const nextTimestamp = "2026-01-03T03:04:05Z";
  rows[rows.indexOf(answer)] = {...answer, timestamp: nextTimestamp};
  await refresh();
  await expect(log.locator(".message.agent time")).toHaveAttribute("datetime", new Date(nextTimestamp).toISOString());
  await expect(log.locator("[data-transcript-date-key]")).toHaveCount(2);
  const revised = await sample();
  rows.pop();
  await refresh();
  await expect(log.getByText(answer.text, {exact: true})).toHaveCount(0);
  await expect(log.locator("[data-transcript-date-key]")).toHaveCount(1);
  const final = await sample();
  assert.deepEqual(writes, [], "read refresh never submits input");
  assert.deepEqual({
    statusWrites: ticked.statusWrites - initial.statusWrites,
    unchangedFormats: unchanged.formats - ticked.formats,
    unchangedDisconnections: unchanged.disconnections,
    appendedFormats: appended.formats - unchanged.formats,
    appendedDisconnections: appended.disconnections,
    focused: appended.focused,
    unchangedBounds: ["top", "bottom"].every(key => Math.abs(unchanged[key] - initial[key]) <= 2),
    // The New output control may make the transcript shorter. The reading row
    // must keep its screen position as the new control takes up space.
    stableReadingPosition: Math.abs(appended.rowY - initial.rowY) <= 2,
    revisedFormats: revised.formats - appended.formats,
    withdrawnFormats: final.formats - revised.formats,
    focusAfterControls: final.focused, unfocusedFrames: final.focusLost,
  }, {
    statusWrites: 0, unchangedFormats: 0, unchangedDisconnections: 0,
    appendedFormats: 1, appendedDisconnections: 0, focused: true,
    unchangedBounds: true, stableReadingPosition: true,
    revisedFormats: 1, withdrawnFormats: 0, focusAfterControls: true, unfocusedFrames: 0,
  }, "an unchanged poll and one appended row preserve the mounted conversation");
}

async function checkProtectedLocalQueueReturn(page, baseURL, slug) {
  const url = `${baseURL}/${slug}/`, threadId = "a".repeat(32);
  const owner = "b".repeat(64), memberScope = "a".repeat(64);
  const message = "Accepted local queue row", crossed = "Saved for a different owner";
  const rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  const itemId = "event/15/input_received";
  const writes = [], reads = {history: 0, activity: 0, queue: 0};
  let gate, rejectedLanding, historyStatus = 200;
  page.setDefaultTimeout(7500);
  await page.clock.install();
  await page.addInitScript(({key, owner, message, crossed, itemId}) => {
    const prefix = `workspace-portal.protected-direct.${key}`;
    if (!sessionStorage.getItem(`${prefix}.fixture-seeded`)) {
      const id = "12345678-1234-4234-8234-123456789abc";
      sessionStorage.setItem(`${prefix}.accepted.${id}`, JSON.stringify({
        id, original: {id, owner, message, selection: "c".repeat(64)},
        kind: "input_received", anchor: {id: itemId},
      }));
      sessionStorage.setItem(`${prefix}.fixture-seeded`, "1");
    }
    // Sample every painted frame, including initial mount on a direct member URL.
    window.fixtureQueueLeaks = [];
    window.fixtureQueueFrame = () => {
      const queue = document.getElementById("queue-panel");
      const rows = queue.hidden ? [] : [...queue.querySelectorAll("li[data-receipt-state]")];
      return {rows: rows.map(row => row.textContent), inert: rows.length > 0 && rows.every(row => row.inert)};
    };
    const sameOwner = () => document.querySelector('meta[name="protected-conversation-binding"]')?.content === owner;
    const sample = () => {
      const panel = document.querySelector("#codex"), queue = document.querySelector("#queue-panel");
      if (panel?.classList.contains("active") && queue) {
        const text = queue.textContent;
        const lead = !new URLSearchParams(location.search).has("member");
        if (window.fixtureCaptureQueueReturn && lead) {
          window.fixtureCaptureQueueReturn = false;
          window.fixtureFirstQueueFrame = window.fixtureQueueFrame();
        }
        if (!queue.hidden && (text.includes(crossed) || text.includes(message) && (!sameOwner() || !lead))) {
          window.fixtureQueueLeaks.push(text);
        }
      }
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  }, {key: "d".repeat(64), owner, message, crossed, itemId});
  page.on("request", request => {
    if (!["GET", "HEAD", "OPTIONS"].includes(request.method())) writes.push(request.method());
  });
  await page.route(url, async route => {
    if (!rejectedLanding || route.request().resourceType() !== "fetch") return route.continue();
    await rejectedLanding.promise;
    return route.fulfill({status: 403});
  });
  const read = async (name, route, send) => {
    const pending = gate;
    reads[name]++;
    if (pending) await pending[name].promise;
    return route.fulfill(await send()).catch(() => {});
  };
  await page.route("**/queue", route => read("queue", route, () => ({json: []})));
  await page.route("**/activity", route => read("activity", route, async () => ({json: {
    threadId, currentState: "idle", observedAtMs: await page.evaluate(() => Date.now()),
  }})));
  await page.route("**/thread/page", route => read("history", route, () => historyStatus !== 200 ?
    {status: historyStatus, headers: historyStatus === 503 ? {"X-Workspace-History-Retry": "1"} : {}, json: {}} : {
      headers: {"X-Workspace-History-Projection": "public-v1", "X-Workspace-Send-Frontier": "c".repeat(64)},
      json: {threadId, status: "idle", entries: rows, hasOlder: false},
    }));
  await page.route("**/team-thread?member=implementer0", route => route.fulfill({json: {
    member: "implementer0", transcript: {threadId: memberScope, status: "unknown", entries: [], hasOlder: false},
  }}));
  await page.route("**/message", route => route.fulfill({status: 409, json: {}}));
  const queue = page.locator("#queue-panel"), saved = queue.locator(pendingRow).filter({hasText: message});
  const transcript = page.locator("#transcript .message.user"), picker = page.locator("#codex-member");
  const send = page.locator("#message-send"), draft = page.locator("#message-form textarea");
  const frame = () => page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => resolve(window.fixtureQueueFrame()))));
  const assertPrivate = async () => {
    assert.deepEqual((await frame()).rows, []);
    assert.deepEqual(await page.evaluate(() => window.fixtureQueueLeaks), []);
  };
  await page.goto(url + "?changed=1");
  await expect(transcript).toHaveText("Earlier input");
  await assertPrivate();
  await page.goto(url + "?member=implementer0");
  await expect(picker).toHaveValue("implementer0");
  await assertPrivate();
  await page.goto(url);
  await expect(transcript).toHaveText("Earlier input");
  await expect(saved).toHaveCount(1);
  await draft.fill("Keep the next draft independent");
  await page.getByRole("tab", {name: "Settings", exact: true}).click();
  const hold = () => { gate = Object.fromEntries(Object.keys(reads).map(name => [name, Promise.withResolvers()])); };
  const back = async () => {
    const before = {...reads};
    hold();
    await page.evaluate(() => {
      window.fixtureFirstQueueFrame = null;
      window.fixtureCaptureQueueReturn = true;
    });
    await page.goBack();
    await expect(picker).toHaveValue("lead");
    await expect.poll(() => page.evaluate(() => window.fixtureFirstQueueFrame)).toEqual({rows: [message], inert: true});
    await expect(send).toBeDisabled();
    await expect(draft).toHaveValue("Keep the next draft independent");
    await expect.poll(() => Object.keys(reads).every(name => reads[name] > before[name])).toBe(true);
    assert.deepEqual(writes, []);
  };
  await back();
  historyStatus = 503;
  const failed = page.waitForResponse(item => item.url().endsWith("/thread/page") && item.status() === 503);
  gate.history.resolve();
  assert.equal(await (await failed).finished(), null);
  assert.deepEqual(await frame(), {rows: [message], inert: true});
  gate.queue.resolve(); gate.activity.resolve();
  gate = null;
  await picker.selectOption("implementer0");
  await assertPrivate();
  historyStatus = 200;
  await back();
  rows.push({itemId, kind: "userMessage", text: message});
  gate.history.resolve(); gate.queue.resolve(); gate.activity.resolve();
  await expect(transcript).toHaveText(["Earlier input", message]);
  await expect(saved).toHaveCount(0);
  assert.deepEqual(await page.evaluate(() => window.fixtureQueueLeaks), []);
  await page.evaluate(crossed => {
    const key = document.body.dataset.protectedDirectKey, id = "12345678-1234-4234-8234-123456789abd";
    sessionStorage.setItem(`workspace-portal.protected-direct.${key}.order`, JSON.stringify({
      schema: 1, waitingOwners: {[id]: "9".repeat(64)},
      entries: [{id, message: crossed, action: "send", state: "waiting", attachmentIds: []}],
    }));
  }, crossed);
  gate = null;
  await page.reload();
  await expect(transcript).toHaveText(["Earlier input", message]);
  await assertPrivate();

  const deniedMessage = "Pending until History denies access";
  await page.evaluate(({deniedMessage, owner}) => {
    const key = document.body.dataset.protectedDirectKey, id = "12345678-1234-4234-8234-123456789abe";
    sessionStorage.setItem(`workspace-portal.protected-direct.${key}.accepted.${id}`, JSON.stringify({
      id, original: {id, owner, message: deniedMessage, selection: "c".repeat(64)},
      kind: "input_received", anchor: {id: "event/16/input_received"},
    }));
  }, {deniedMessage, owner});
  await page.reload();
  await expect(queue.locator(pendingRow).locator("span")).toHaveText(deniedMessage);
  await picker.selectOption("implementer0");
  await assertPrivate();
  hold();
  rejectedLanding = Promise.withResolvers();
  await page.goBack();
  await expect.poll(frame).toEqual({rows: [deniedMessage], inert: true});
  rejectedLanding.resolve();
  await expect(queue).toBeHidden();
  historyStatus = 403;
  const denied = page.waitForResponse(item => item.url().endsWith("/thread/page") && item.status() === 403);
  gate.history.resolve();
  assert.equal(await (await denied).finished(), null);
  await expect(queue).toBeHidden();
  await assertPrivate();
  gate.activity.resolve(); gate.queue.resolve();
  assert.deepEqual(writes, [], "painting and exact History handoff issue no writes");
}

async function checkProtectedQueueLayout(page, baseURL, slug, historyFirst) {
  const url = `${baseURL}/${slug}/`, threadId = "a".repeat(32), offer = "c".repeat(64);
  const input = (seq, text) => ({itemId: `event/${seq}/input_received`, kind: "userMessage", text});
  const earlier = input(11, "Earlier page, above the reading position");
  const rows = Array.from({length: 24}, (_, i) => input(i + 12, `Retained conversation row ${i + 1}`.repeat(3)));
  const message = "Long queued text ".repeat(42).trim(), waiting = "Drop this unsent waiting message";
  const independent = "Keep this later draft";
  const sent = Promise.withResolvers(), reply = Promise.withResolvers(), calls = [];
  let olderReads = 0;
  page.setDefaultTimeout(5000);
  await page.clock.install();
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", route => route.fulfill({json: {threadId, currentState: "idle", observedAtMs: Date.now()}}));
  await page.route("**/thread/page**", route => {
    const cursor = new URL(route.request().url()).searchParams.get("cursor");
    if (cursor) {
      assert.equal(cursor, "fixture-layout-older");
      olderReads++;
    }
    return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1", "X-Workspace-Send-Frontier": offer}, json: {
      threadId, status: "idle", entries: cursor ? [earlier] : rows,
      hasOlder: !cursor, olderCursor: cursor ? null : "fixture-layout-older",
    }});
  });
  await page.route("**/message", async route => {
    const request = route.request(), body = request.postDataJSON();
    assert.equal(request.headers()["x-workspace-send-frontier"], offer);
    calls.push(body);
    sent.resolve(body);
    await reply.promise;
    return route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": "event/40/input_received"}, json: {
      clientUserMessageId: body.clientUserMessageId, turnId: "", steered: false,
    }});
  });
  const transcript = page.locator("#transcript"), draft = page.locator("#message-form textarea");
  const send = page.locator("#message-send"), pending = page.locator(pendingRow);
  const head = pending.filter({hasText: message}), later = pending.filter({hasText: waiting});
  const output = page.locator("#new-output");
  const gap = () => transcript.evaluate(node => Math.abs(node.scrollHeight - node.clientHeight - node.scrollTop));
  const atBottom = () => expect.poll(gap).toBeLessThanOrEqual(2);
  const readPosition = () => transcript.evaluate(node => {
    const top = node.getBoundingClientRect().top;
    const row = [...node.querySelectorAll("[data-transcript-entry-key]")].find(candidate => candidate.getBoundingClientRect().bottom > top);
    return {key: row?.dataset.transcriptEntryKey, offset: row?.getBoundingClientRect().top - top};
  });
  const anchored = async keeper => {
    await expect.poll(async () => (await readPosition()).key).toBe(keeper.key);
    await expect.poll(async () => Math.abs((await readPosition()).offset - keeper.offset)).toBeLessThanOrEqual(2);
  };
  const capture = async value => {
    await draft.fill(value);
    await send.click();
    await expect(draft).toHaveValue("");
  };
  const newest = async () => {
    const response = page.waitForResponse(item => item.url().endsWith("/thread/page") && item.ok());
    await page.clock.fastForward(350);
    await page.evaluate(() => dispatchEvent(new Event("online")));
    assert.equal(await (await response).finished(), null);
  };
  const publish = () => rows.push(input(39, message), input(40, message));
  await page.goto(url);
  await expect(page.locator('meta[name="protected-conversation-binding"]')).toHaveAttribute("data-send-lookup-renewal", "");
  await expect(transcript.locator(".message.user")).toHaveCount(24);
  await atBottom();
  const originalHeight = await transcript.evaluate(node => node.clientHeight);
  await capture(message);
  const original = await sent.promise;
  assert.equal(original.message, message);
  assert.equal(original.retry, false);
  await expect(head).toHaveAttribute("data-receipt-state", "sending");
  await expect(head.getByText("Sending…", {exact:true})).toBeVisible();
  await expect(modeLabel(head, "Send")).toBeVisible();
  await expect.poll(() => transcript.evaluate(node => node.clientHeight)).toBeLessThan(originalHeight);
  await atBottom();

  const previous = await readPosition();
  await transcript.hover();
  await page.mouse.wheel(0, -420);
  await expect.poll(async () => (await readPosition()).key).not.toBe(previous.key);
  const keeper = await readPosition();
  await expect.poll(gap).toBeGreaterThan(150);

  await capture(waiting);
  await expect(later).toHaveAttribute("data-receipt-state", "waiting");
  const drop = later.getByRole("button", {name: "Drop message", exact: true});
  await expect(drop).toHaveClass(/quiet/);
  await expect(modeLabel(later, "Send")).toBeVisible();
  await expect(later.getByText("Queue next", {exact:true})).toHaveCount(0);
  await expect(later.locator(":scope > button")).toHaveCount(1);
  await drop.focus();
  await expect(drop).toBeFocused();
  assert.equal(await later.evaluate(row => row.scrollWidth <= row.clientWidth), true);
  await draft.fill(independent);
  await anchored(keeper);
  await drop.press("Enter");
  await expect(later).toHaveCount(0);
  await expect(draft).toHaveValue(independent);
  await expect(head).toHaveAttribute("data-receipt-state", "sending");
  await anchored(keeper);
  assert.deepEqual(calls, [original], "the dropped waiting row never issued");

  const committed = transcript.locator('[data-transcript-entry-key="event/40/input_received"]');
  await draft.focus();
  await draft.evaluate(node => node.setSelectionRange(5, 9));
  await page.evaluate(({text, key}) => {
    const draft = document.querySelector("#message-form textarea");
    const anchor = [...document.querySelectorAll("#transcript [data-transcript-entry-key]")]
      .find(node => node.dataset.transcriptEntryKey === key);
    const y = anchor.getBoundingClientRect().top;
    const probe = window.fixtureReceiptHandoff = {frames: 0, missing: 0, moved: 0, editing: 0, active: true};
    const sample = () => {
      if (!probe.active) return;
      const row = document.querySelector('[data-transcript-entry-key="event/40/input_received"]');
      const queue = document.querySelector("#queue-panel");
      probe.frames++;
      if (Math.abs(anchor.getBoundingClientRect().top - y) > 2) probe.moved++;
      if (document.activeElement !== draft || draft.selectionStart !== 5 || draft.selectionEnd !== 9) probe.editing++;
      if (!row?.textContent.trim().startsWith(text) &&
          (queue.hidden || ![...queue.querySelectorAll("li[data-receipt-state]")].some(item => item.textContent.includes(text)))) {
        probe.missing++;
      }
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
  }, {text: message, key: keeper.key});
  if (historyFirst) {
    publish();
    await newest();
    await expect(committed).toHaveText(message);
    await expect(head).toHaveAttribute("data-receipt-state", "sending");
    await anchored(keeper);
    reply.resolve();
  } else {
    const receipt = page.waitForResponse(item => item.url().endsWith("/message") && item.status() === 202);
    reply.resolve();
    assert.equal(await (await receipt).finished(), null);
    await expect(head).toHaveAttribute("data-receipt-state", "accepted");
    await expect(committed).toHaveCount(0);
    await anchored(keeper);
    publish();
    await newest();
  }
  await expect(committed).toHaveCount(1);
  const unrelated = transcript.locator('[data-transcript-entry-key="event/39/input_received"]');
  await expect(unrelated).toHaveText(message);
  await expect(head).toHaveCount(0);
  const frames = await page.evaluate(() => new Promise(resolve =>
    requestAnimationFrame(() => {
      window.fixtureReceiptHandoff.active = false;
      resolve(window.fixtureReceiptHandoff);
    })));
  assert.ok(frames.frames > 0, "observed visible receipt handoff frames");
  assert.deepEqual({missing: frames.missing, moved: frames.moved, editing: frames.editing},
    {missing: 0, moved: 0, editing: 0}, "receipt and History preserve the reading row and active draft in every frame");
  await anchored(keeper);
  await expect(output).toBeVisible();
  const older = page.getByRole("button", {name: "Load older", exact: true});
  await older.click();
  await expect(transcript.getByText(earlier.text, {exact: true})).toHaveCount(1);
  await anchored(keeper);
  await expect(output).toBeVisible();
  assert.equal(olderReads, 1);
  await output.click();
  await atBottom();
  await expect(output).toBeHidden();
  await expect(draft).toHaveValue(independent);
  assert.deepEqual(calls, [original], "receipt, History, Older and Drop never replay the original");
}

async function checkProtectedSendRace(page, baseURL, slug, {firstActive, nextActive, sameOffer = false, rearm = false}) {
  const threadId = "a".repeat(32), turn = "b".repeat(32);
  const first = "c".repeat(64), next = sameOffer ? first : "d".repeat(64), idleOffer = "e".repeat(64);
  const message = "Finish this gesture once", laterDraft = "Independent later draft";
  const refuse = Promise.withResolvers(), refuseSteer = Promise.withResolvers();
  const calls = [];
  const rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  let active = firstActive, selection = first;
  await page.clock.install();
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", route => route.fulfill({json: {threadId, observedAtMs: Date.now(),
    currentState: active ? "working" : "idle", currentTurnId: active ? turn : ""},
    headers: active && selection ? {"X-Workspace-Steer-Frontier": selection} : {}}));
  await page.route("**/thread/page**", route => route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1",
    ...(!active && selection ? {"X-Workspace-Send-Frontier": selection} : {})},
    json: {threadId, status: active ? "active" : "idle", entries: rows, hasOlder: false}}));
  await page.route("**/message", async route => {
    const request = route.request(), body = request.postDataJSON();
    calls.push({body, selection: request.headers()["x-workspace-send-frontier"]});
    const refusal = calls.length === 1 ? refuse : rearm && calls.length === 2 ? refuseSteer : null;
    if (refusal) {
      await refusal.promise;
      return route.fulfill({status: 503, headers: {"X-Workspace-Send-Renewal": "1",
        ...(sameOffer ? {"X-Workspace-Controller-Busy": "1"} : {})},
      json: {code: "message_not_sent", notSent: true, retryable: true}});
    }
    const event = active ? "steering_added" : "input_received";
    return route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": `event/15/${event}`},
      json: {clientUserMessageId: body.clientUserMessageId, turnId: active ? turn : "", steered: active}});
  });
  await page.goto(`${baseURL}/${slug}/`);
  const draft = page.locator("#message-form textarea"), send = page.locator("#message-send");
  const row = page.locator(pendingRow).filter({hasText: message});
  const drop = row.getByRole("button", {name: "Drop message", exact: true});
  const assertCalls = (...offers) => {
    const id = calls[0].body.clientUserMessageId;
    assert.deepEqual(calls, offers.map(([selection, steer]) => ({selection,
      body: {message, clientUserMessageId: id, retry: false, ...(steer ? {delivery: "steer"} : {})}})));
  };
  const showOffer = async offer => {
    selection = offer;
    await page.clock.fastForward(30_100);
    await page.evaluate(() => dispatchEvent(new Event("online")));
  };
  await draft.fill(message);
  await expect(send).toHaveText(firstActive ? "Steer now" : "Send");
  await send.click();
  await expect.poll(() => calls.length).toBe(1);
  await draft.fill(laterDraft);
  active = nextActive;
  selection = "";
  refuse.resolve();
  await expect(row).toHaveAttribute("data-receipt-state", "waiting");
  await expect(drop).toBeEnabled();
  assertCalls([first, firstActive]);
  await showOffer(next);
  if (firstActive && !nextActive) {
    await expect(send).toHaveText("Send");
    await expect(send).toBeEnabled();
    await expect(row).toContainText("The original turn is no longer active.");
    await expect(drop).toBeEnabled();
    assertCalls([first, true]);
    await expect(draft).toHaveValue(laterDraft);
    return;
  }
  const offers = [[first, firstActive], [next, nextActive]];
  if (rearm) {
    // The original idle Send borrowed a Steer offer. A definite refusal
    // restores its unbound intent, so it can still take a later idle offer.
    await expect.poll(() => calls.length).toBe(2);
    assertCalls(...offers);
    active = false;
    selection = "";
    refuseSteer.resolve();
    await expect(row).toHaveAttribute("data-receipt-state", "waiting");
    await expect(drop).toBeEnabled();
    assertCalls(...offers);
    await showOffer(idleOffer);
    offers.push([idleOffer, false]);
  }
  await expect(row).toHaveAttribute("data-receipt-state", "accepted");
  assertCalls(...offers);
  await expect(draft).toHaveValue(laterDraft);
}

async function checkProtectedTimerWaiting(page, baseURL, slug) {
  const threadId = "a".repeat(32), firstOwner = "b".repeat(64);
  const waitOffer = "c".repeat(64), finalOffer = "d".repeat(64);
  const url = `${baseURL}/${slug}/`, calls = [];
  const pending = page.locator(pendingRow);
  const draft = page.locator("#message-form textarea");
  const send = page.locator("#message-send");
  const rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  let owner = firstOwner, selection = waitOffer;
  // Keep the browser's real navigation entry. Playwright's fake Performance
  // implementation returns no entries, including on an actual reload.
  await page.addInitScript(() => {
    const now = Date.now;
    window.fixtureTimeOffset = 0;
    Date.now = () => now() + window.fixtureTimeOffset;
  });
  await page.route(url, async route => {
    const response = await route.fetch();
    const body = await response.text();
    const binding = /(<meta name="protected-conversation-binding" content=")[a-f0-9]{64}("[^>]*>)/;
    const original = body.match(binding)?.[0];
    assert.match(original ?? "", / data-send-lookup-renewal/);
    assert.match(original ?? "", / data-original-previous-primary/);
    const html = body.replace(binding, (_match, prefix, suffix) => `${prefix}${owner}${suffix}`);
    await route.fulfill({response, body: html});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", route => route.fulfill({json: {threadId, observedAtMs: Date.now(), currentState: "idle"}}));
  await page.route("**/thread/page**", route => route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1",
    ...(selection ? {"X-Workspace-Send-Frontier": selection} : {})},
    json: {threadId, status: "idle", entries: rows, hasOlder: false}}));
  await page.route("**/message", route => {
    const request = route.request(), body = request.postDataJSON();
    const offer = request.headers()["x-workspace-send-frontier"];
    calls.push({body, offer});
    selection = "";
    if (offer !== finalOffer) return route.fulfill({status: 503, headers: {"X-Workspace-Send-Renewal": "1"},
      json: {code: "message_not_sent", notSent: true, retryable: true}});
    rows.push({itemId: "event/15/input_received", kind: "userMessage", text: body.message});
    return route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": "event/15/input_received"},
      json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered: false}});
  });
  const applyNewest = async () => {
    const reply = page.waitForResponse(response => response.url().endsWith("/thread/page") && response.ok());
    await page.evaluate(() => {
      window.fixtureTimeOffset += 30_100;
      dispatchEvent(new Event("online"));
    });
    await reply;
  };
  await page.goto(url);
  await draft.fill("Wait through timer replacement");
  await send.click();
  await expect(pending).toHaveAttribute("data-receipt-state", "waiting");
  assert.equal(calls.length, 1);
  await page.getByRole("tab", {name: "Handoff", exact: true}).click();
  await page.evaluate(() => { window.fixtureTimeOffset += 10 * 60_000; });
  assert.equal(calls.length, 1);
  await page.getByRole("tab", {name: "Conversation", exact: true}).click();
  await expect(pending).toBeVisible();
  await expect(pending.getByRole("button", {name: "Resume sending", exact: true})).toHaveCount(0);

  selection = "e".repeat(64);
  await applyNewest();
  await expect.poll(() => calls.length).toBe(2);
  await expect(pending).toHaveAttribute("data-receipt-state", "waiting");
  await page.reload();
  await expect(pending).toBeVisible();
  await expect(pending.getByRole("button", {name: "Resume sending", exact: true})).toHaveCount(0);
  await expect(pending.getByRole("button", {name: "Drop message", exact: true})).toBeEnabled();
  assert.equal(calls.length, 2);

  owner = "f".repeat(64);
  selection = finalOffer;
  await page.reload();
  await expect(page.locator("#transcript .message.user")).toHaveCount(1);
  await expect(pending).toHaveCount(0);
  assert.equal(calls.length, 2, "crossed native owner cannot resume the saved wait");

  owner = firstOwner;
  await page.reload();
  assert.deepEqual(await page.evaluate(expected => {
    const binding = document.querySelector('meta[name="protected-conversation-binding"]');
    const key = document.body.dataset.protectedDirectKey;
    const order = JSON.parse(sessionStorage.getItem(`workspace-portal.protected-direct.${key}.order`));
    return {owner: binding?.content === expected, waiting: Object.values(order?.waitingOwners || {}).includes(expected),
      reload: performance.getEntriesByType("navigation")[0]?.type === "reload", opener: Boolean(window.opener)};
  }, firstOwner), {owner: true, waiting: true, reload: true, opener: false});
  await applyNewest();
  await expect.poll(() => calls.length).toBe(3);
  await applyNewest();
  await expect(page.locator("#transcript .message.user")).toHaveText(["Earlier input", "Wait through timer replacement"]);
  await expect(pending).toHaveCount(0);
  const original = calls[0].body;
  assert.deepEqual(calls, [waitOffer, "e".repeat(64), finalOffer].map(offer => ({body: original, offer})));
  assert.equal(original.retry, false);
  assert.equal(original.delivery, undefined);
  await page.reload();
  await expect(pending).toHaveCount(0);
  assert.equal(calls.length, 3);
}

async function checkProtectedSendDeparture(page, baseURL, slug, scenario) {
  const url = `${baseURL}/${slug}/`, away = `${baseURL}/departure-fixture`;
  const threadId = "a".repeat(32), frontier = "b".repeat(64), steer = "c".repeat(64), turn = "d".repeat(32);
  const firstText = "Keep the admitted Send", secondText = "Keep the queued Send", draftText = "Keep the later draft";
  const calls = [], rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  const activeSteer = scenario.startsWith("send-departure-pinned");
  const visibility = scenario.endsWith("-hidden");
  const navigate = scenario === "send-departure-navigate";
  let offer = frontier, steerOffer = activeSteer ? steer : "", reads = 0;
  let holdReturn;
  await page.addInitScript(() => {
    window.fixtureSendFetches = [];
    const fetch = window.fetch;
    window.fetch = (input, options) => {
      if (!String(input).endsWith("/message") || options?.method !== "POST") return fetch(input, options);
      const call = {body: JSON.parse(options.body), signal: options.signal, done: false};
      window.fixtureSendFetches.push(call);
      return fetch(input, options).finally(() => { call.done = true; });
    };
  });
  await page.route(away, route => route.fulfill({contentType: "text/html", body: "<p>Outside Conversation</p>"}));
  const respond = async (route, response) => {
    reads++;
    if (holdReturn) await holdReturn.promise;
    return route.fulfill(response).catch(() => {});
  };
  await page.route("**/queue", route => respond(route, {json: []}));
  await page.route("**/activity", route => respond(route, {
    headers: steerOffer ? {"X-Workspace-Steer-Frontier": steerOffer} : {}, json: {
      threadId, currentState: activeSteer ? "working" : "idle", currentTurnId: activeSteer ? turn : "", observedAtMs: Date.now(),
    },
  }));
  await page.route("**/thread/page**", route => respond(route, {
    headers: {"X-Workspace-History-Projection": "public-v1",
      ...(offer && !activeSteer ? {"X-Workspace-Send-Frontier": offer} : {})},
    json: {threadId, status: activeSteer ? "active" : "idle", entries: rows, hasOlder: false},
  }));
  await page.route("**/message", async route => {
    const request = route.request(), headers = request.headers();
    const body = request.postDataJSON() ?? await page.evaluate(() => window.fixtureSendFetches.at(-1).body);
    const reply = Promise.withResolvers();
    calls.push({body, selection: headers["x-workspace-send-frontier"], renewal: headers["x-workspace-send-renewal"], reply: reply.resolve});
    const response = await reply.promise;
    await route.fulfill(response).catch(() => {});
  });
  const draft = page.locator("#message-form textarea"), send = page.locator("#message-send");
  const card = text => page.locator(pendingRow).filter({hasText: text});
  const transcript = page.locator("#transcript .message.user");
  const order = () => page.evaluate(() => JSON.parse(sessionStorage.getItem(
    `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}.order`)));
  const aborts = () => page.evaluate(() => window.fixtureSendFetches.map(call => call.signal.aborted));
  const capture = async text => { await draft.fill(text); await send.click(); await expect(draft).toHaveValue(""); };
  const next = async position => { await expect.poll(() => calls.length).toBe(position + 1); return calls[position]; };
  const acceptReply = (call, itemId) => call.reply({status: 202, headers: {"X-Workspace-Input-Event": itemId},
    json: {clientUserMessageId: call.body.clientUserMessageId, turnId: activeSteer ? turn : "", steered: activeSteer}});

  await page.goto(url);
  await expect(page.locator('meta[name="protected-conversation-binding"]')).toHaveAttribute("data-send-lookup-renewal", "");
  await expect(transcript).toHaveText("Earlier input");
  await expect(send).toHaveText(activeSteer ? "Steer now" : "Send");
  await capture(firstText);
  const first = await next(0);
  offer = "";
  await capture(secondText);
  steerOffer = "";
  await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
  const waiting = await order();
  assert.equal(waiting.entries[0].message, secondText);
  await draft.fill(draftText);
  let other;
  if (visibility) {
    const opened = page.waitForEvent("popup");
    await page.evaluate(() => {
      const link = document.createElement("a");
      link.href = "about:blank";
      link.target = "_blank";
      document.body.append(link);
      link.click();
    });
    other = await opened;
    await other.bringToFront();
    await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("hidden");
  } else {
    await page.getByRole("tab", {name: "Handoff", exact: true}).click();
  }
  assert.deepEqual(await aborts(), [false], "the eligible fresh transport survives leaving Conversation");
  const readCount = reads;
  await page.evaluate(() => dispatchEvent(new Event("online")));
  assert.equal(reads, readCount, "inactive Conversation cannot start new reads");
  assert.deepEqual(await order(), waiting, "departure preserves the queued original UUID and bytes");

  if (navigate) {
    await page.evaluate(() => addEventListener("pagehide", () => {
      sessionStorage.setItem("fixture-departure-aborted", String(window.fixtureSendFetches[0].signal.aborted));
    }, {once: true}));
    await page.goto(away);
    assert.equal(await page.evaluate(() => sessionStorage.getItem("fixture-departure-aborted")), "true");
    first.reply({status: 409, json: {code: "message_delivery_unknown", notSent: false}});
    const renewedFrontier = "e".repeat(64);
    offer = renewedFrontier;
    const held = holdReturn = Promise.withResolvers();
    try {
      await page.goto(url);
      await expect(card(secondText)).toBeVisible();
      await expect(card(secondText)).toHaveCount(1);
      await expect(modeLabel(card(secondText), "Send")).toBeVisible();
      assert.equal(await card(secondText).evaluate(row => row.inert), true);
      await expect(send).toBeDisabled();
      assert.equal(calls.length, 1, "visible local rows do not start a write or lookup while reads are held");
    } finally {
      holdReturn = null;
      held.resolve();
    }
    await expect(transcript).toHaveText("Earlier input");
    assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0].type), "navigate");
    await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
    assert.equal(await card(secondText).evaluate(row => row.inert), false);
    const renewalReply = (lookup, proof) => {
      assert.deepEqual(lookup.body, {...first.body, retry: true});
      assert.equal(lookup.selection, first.selection);
      assert.equal(lookup.renewal, "1");
      lookup.reply({status: 503, headers: {"X-Workspace-Send-Renewal": proof},
        json: {code: "message_not_sent", notSent: true, retryable: true}});
    };
    renewalReply(await next(1), "1");
    renewalReply(await next(2), "direct");
    const claimed = await next(3);
    assert.deepEqual(claimed.body, first.body);
    assert.equal(claimed.selection, renewedFrontier);
    assert.equal(claimed.renewal, undefined);
    const itemId = "event/15/input_received";
    rows.push({itemId, kind: "userMessage", text: firstText});
    acceptReply(claimed, itemId);
    await expect(transcript).toHaveText(["Earlier input", firstText]);
    await expect(card(firstText)).toHaveCount(0);
    await expect(card(secondText)).toHaveCount(1);
    assert.equal(calls.length, 4, "only the saved Direct with exact proof can issue on return");
    assert.deepEqual(await order(), waiting);
    return;
  }

  const itemId = activeSteer ? "event/15/steering_added" : "event/15/input_received";
  if (visibility || activeSteer) {
    acceptReply(first, itemId);
    await expect.poll(() => page.evaluate(() => window.fixtureSendFetches[0].done)).toBe(true);
    assert.equal(calls.length, 1, "inactive Conversation cannot issue, check, or advance the queue");
    assert.equal(reads, readCount, "completing a hidden POST did not trigger a conversation refresh");
  }
  if (visibility) {
    await page.bringToFront();
    await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("visible");
    await other.close();
  } else {
    const newest = page.waitForResponse(response => response.url().endsWith("/thread/page") && response.ok());
    await page.getByRole("tab", {name: "Conversation", exact: true}).click();
    assert.equal(await (await newest).finished(), null);
  }
  if (!visibility && !activeSteer) {
    // Let the new observation apply before the old POST response arrives.
    await expect(draft).toHaveValue(draftText);
    await expect.poll(() => page.locator("#transcript-entries").evaluate(node => node.inert)).toBe(false);
    first.reply({status: 404, json: {code: "conversation_scope_retired"}});
  }
  const lookup = await next(1);
  assert.deepEqual(lookup.body, {...first.body, retry: true});
  assert.equal(lookup.selection, first.selection);
  assert.equal(lookup.renewal, "1");
  await expect(card(firstText)).toHaveAttribute("data-receipt-state", "sending");
  await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
  await expect(transcript).toHaveText("Earlier input");
  await expect(draft).toHaveValue(draftText);
  if (activeSteer) {
    assert.equal(first.body.delivery, "steer");
    assert.equal(first.selection, steer);
    acceptReply(lookup, itemId);
    await expect(card(firstText)).toHaveAttribute("data-receipt-state", "accepted");
    assert.equal(calls.filter(call => !call.body.retry).length, 1);
    return;
  }
  rows.push({itemId, kind: "userMessage", text: firstText});
  acceptReply(lookup, itemId);
  await expect(transcript).toHaveText(["Earlier input", firstText]);
  assert.equal(calls.filter(call => !call.body.retry).length, 1);
}

async function checkProtectedWakeSend(page, baseURL, slug, scenario) {
  const url = `${baseURL}/${slug}/`, threadId = "a".repeat(32), firstOwner = "b".repeat(64);
  const direct = "c".repeat(64), staleSteer = "d".repeat(64), newSteer = "e".repeat(64), laterDirect = "f".repeat(64);
  const staleTurn = "1".repeat(32), newTurn = "2".repeat(32), pinned = scenario === "timer-wake-pinned";
  const firstText = "Send after the next authorized wake", secondText = "Keep FIFO after that send";
  const calls = [], rows = [{itemId: "event/12/input_received", kind: "userMessage", text: "Earlier input"}];
  let owner = firstOwner, history = {idle: !pinned, offer: pinned ? "" : direct};
  let activity = {turn: pinned ? staleTurn : "", offer: pinned ? staleSteer : ""};
  let gates;
  await page.addInitScript(() => {
    const now = Date.now;
    window.fixtureNowOffset = 0;
    Date.now = () => now() + window.fixtureNowOffset;
    const fetch = window.fetch;
    window.fixtureWakePosts = [];
    window.fetch = (input, options) => {
      if (String(input).endsWith("/message") && options?.method === "POST") {
        window.fixtureWakePosts.push(JSON.parse(options.body));
      }
      return fetch(input, options);
    };
  });
  await page.route(url, async route => {
    const response = await route.fetch({ignoreHTTPSErrors: true});
    const html = await response.text();
    const binding = /(<meta name="protected-conversation-binding" content=")[a-f0-9]{64}("[^>]*>)/;
    assert.match(html.match(binding)?.[0] ?? "", / data-send-lookup-renewal/);
    assert.match(html.match(binding)?.[0] ?? "", / data-original-previous-primary/);
    return route.fulfill({response, body: html.replace(binding, (_match, prefix, suffix) => `${prefix}${owner}${suffix}`)});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", async route => {
    const snapshot = activity, gate = gates?.activity;
    if (gate) { gate.started = true; await gate.release.promise; }
    const now = await page.evaluate(() => Date.now());
    return route.fulfill({headers: snapshot.offer ? {"X-Workspace-Steer-Frontier": snapshot.offer} : {}, json: {
      threadId, currentState: snapshot.turn ? "working" : "idle", currentTurnId: snapshot.turn,
      observedAtMs: now, ...(snapshot.turn ? {startedAtMs: now - 100, messages: 0, toolCalls: 0} : {stateSinceMs: now - 100}),
    }}).catch(() => {});
  });
  await page.route("**/thread/page**", async route => {
    const snapshot = history, gate = gates?.history;
    if (gate) { gate.started = true; await gate.release.promise; }
    return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1",
      ...(snapshot.offer ? {"X-Workspace-Send-Frontier": snapshot.offer} : {})},
    json: {threadId, status: snapshot.idle ? "idle" : "active", entries: rows, hasOlder: false}}).catch(() => {});
  });
  await page.route("**/message", async route => {
    const request = route.request(), headers = request.headers();
    assert.equal(request.method(), "POST");
    // The pinned Firefox build can omit intercepted request bodies. Keep
    // the browser's serialized payload as an exact fallback for this fixture.
    const body = request.postDataJSON() ?? await page.evaluate(() => window.fixtureWakePosts.at(-1));
    const reply = Promise.withResolvers();
    calls.push({body, scope: headers["x-workspace-conversation-scope"],
      offer: headers["x-workspace-send-frontier"], renewal: headers["x-workspace-send-renewal"], reply: reply.resolve});
    const response = await reply.promise;
    return (response ? route.fulfill(response) : route.abort()).catch(() => {});
  });
  const draft = page.locator("#message-form textarea"), send = page.locator("#message-send");
  const pending = page.locator(pendingRow), card = text => pending.filter({hasText: text});
  const transcript = page.locator("#transcript .message.user");
  const eventKeys = () => transcript.evaluateAll(nodes => nodes.map(node => {
    const key = node.dataset.transcriptEntryKey;
    return key.startsWith("[") ? JSON.parse(key)[1] : key;
  }));
  const readOrder = () => page.evaluate(() => {
    const key = document.body.dataset.protectedDirectKey;
    return JSON.parse(sessionStorage.getItem(`workspace-portal.protected-direct.${key}.order`));
  });
  const capture = async text => { await draft.fill(text); await send.click(); await expect(draft).toHaveValue(""); };
  const next = async position => { await expect.poll(() => calls.length).toBe(position + 1); return calls[position]; };
  const noIssue = call => call.reply({status: 503, headers: {"X-Workspace-Send-Renewal": "1"},
    json: {code: "message_not_sent", notSent: true, retryable: true}});
  const settle = (call, itemId, turnId = "") => call.reply({status: 202, headers: {"X-Workspace-Input-Event": itemId},
    json: {clientUserMessageId: call.body.clientUserMessageId, turnId, steered: Boolean(turnId)}});
  const assertCall = (call, id, message, offer, delivery, retry = false) => {
    assert.deepEqual(call.body, {clientUserMessageId: id, message, retry, ...(delivery ? {delivery} : {})});
    assert.equal(call.offer, offer);
    assert.equal(call.renewal, retry ? "1" : undefined);
  };
  const advance = () => page.evaluate(() => { window.fixtureNowOffset += 30_100; });
  const requestNewest = async () => {
    const reply = page.waitForResponse(item => item.url().endsWith("/thread/page") && item.ok());
    await advance();
    await page.evaluate(() => dispatchEvent(new Event("online")));
    assert.equal(await (await reply).finished(), null);
  };
  const wake = (turn, offer) => { history = {idle: false, offer: ""}; activity = {turn, offer}; };
  const idleHeld = () => { history = {idle: true, offer: ""}; activity = {turn: "", offer: ""}; };
  const reload = async () => {
    await page.reload();
    assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0].type), "reload");
  };
  const gatedWake = async (count, order, open = reload) => {
    const slot = () => ({started: false, release: Promise.withResolvers()});
    const wanted = gates = {activity: slot(), history: slot()};
    const apply = async lane => {
      const suffix = lane === "activity" ? "/activity" : "/thread/page";
      const reply = page.waitForResponse(item => item.url().endsWith(suffix) && item.ok());
      wanted[lane].release.resolve();
      assert.equal(await (await reply).finished(), null);
    };
    try {
      await open();
      await expect.poll(() => Object.values(wanted).every(gate => gate.started)).toBe(true);
      await apply(order);
      if (order === "activity") await expect(page.locator("#codex-status")).toHaveText("Working");
      else await expect(transcript).toHaveText("Earlier input");
      assert.equal(calls.length, count, "one observation cannot issue a waiting Send");
      await apply(order === "activity" ? "history" : "activity");
    } finally {
      for (const gate of Object.values(wanted)) gate.release.resolve();
      gates = null;
    }
  };
  await page.goto(url);
  await expect(transcript).toHaveText("Earlier input");
  await capture(firstText);
  const first = await next(0), id = first.body.clientUserMessageId;
  assertCall(first, id, firstText, pinned ? staleSteer : direct, pinned ? "steer" : undefined);
  if (scenario === "timer-wake-send") await capture(secondText);
  idleHeld();
  noIssue(first);
  await expect(card(firstText)).toHaveAttribute("data-receipt-state", "waiting");
  await expect(card(firstText).getByRole("button", {name: "Resume sending", exact: true})).toHaveCount(0);

  if (pinned) {
    const mountedAt = await page.evaluate(() => performance.timeOrigin);
    wake(newTurn, newSteer);
    await gatedWake(1, "history", async () => {
      await advance();
      await page.evaluate(() => {
        dispatchEvent(new Event("online"));
        dispatchEvent(new Event("focus"));
      });
    });
    assert.equal(await page.evaluate(() => performance.timeOrigin), mountedAt, "renewal stayed in the original document");
    await expect(page.locator("#codex-status")).toHaveText("Working");
    await expect(card(firstText)).toContainText("The original turn is no longer active.");
    await expect(card(firstText).getByRole("button", {name: "Drop message", exact: true})).toBeEnabled();
    assert.equal(calls.length, 1, "a pinned Steer cannot follow a new timer turn in the same tab");

    await gatedWake(1, "history");
    await expect(page.locator("#codex-status")).toHaveText("Working");
    await expect(card(firstText)).toContainText("The original turn is no longer active.");
    assert.equal(calls.length, 1, "a pinned Steer cannot follow a new timer turn after reload");
    return;
  }
  if (scenario === "timer-wake-send-drop") {
    await card(firstText).getByRole("button", {name: "Drop message", exact: true}).click();
    await expect(card(firstText)).toHaveCount(0);
    wake(newTurn, newSteer);
    await gatedWake(1, "history");
    await expect(page.locator("#codex-status")).toHaveText("Working");
    await expect(pending).toHaveCount(0);
    assert.equal(calls.length, 1, "a dropped no-issue capture cannot wake after reload");
    return;
  }

  const opened = page.waitForEvent("popup");
  await page.evaluate(() => {
    const link = document.createElement("a");
    link.href = "about:blank";
    link.target = "_blank";
    document.body.append(link);
    link.click();
  });
  const other = await opened;
  await other.bringToFront();
  await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("hidden");
  // The timer woke and rearmed while no current signed turn was observable.
  wake("3".repeat(32), "");
  await advance();
  idleHeld();
  await advance();
  assert.equal(calls.length, 1);
  await page.bringToFront();
  await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("visible");
  await requestNewest();
  await expect(card(firstText)).toHaveAttribute("data-receipt-state", "waiting");
  assert.equal(calls.length, 1, "clock progression and an idle page with no frontier cannot submit");

  await other.bringToFront();
  await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("hidden");
  wake(staleTurn, staleSteer);
  await gatedWake(1, "activity", async () => {
    await page.bringToFront();
    await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("visible");
  });
  await other.close();
  const stale = await next(1);
  assertCall(stale, id, firstText, staleSteer, "steer");
  idleHeld();
  noIssue(stale);
  await expect(card(firstText)).toHaveAttribute("data-receipt-state", "waiting");
  const waiting = await readOrder();
  assert.deepEqual(waiting.entries.map(({id, message, delivery, turn}) => ({id, message, delivery, turn})), [
    {id, message: firstText, delivery: undefined, turn: undefined},
    {id: waiting.entries[1]?.id, message: secondText, delivery: undefined, turn: undefined},
  ]);
  const successorID = waiting.entries[1].id;
  assert.notEqual(successorID, id);
  assert.equal(waiting.waitingOwners[id], firstOwner);
  assert.equal(calls.length, 2);

  wake(newTurn, newSteer);
  owner = "9".repeat(64);
  await gatedWake(2, "history");
  await expect(page.locator("#codex-status")).toHaveText("Working");
  assert.equal(calls.length, 2, "a changed owner cannot reuse the previous saved wait");
  owner = firstOwner;
  await gatedWake(2, "history");
  const accepted = await next(2);
  assertCall(accepted, id, firstText, newSteer, "steer");
  assert.equal(accepted.scope, first.scope);

  const event = "event/15/steering_added";
  await page.evaluate(({id, waiting, newTurn}) => {
    const key = document.body.dataset.protectedDirectKey;
    const prefix = `workspace-portal.protected-direct.${key}`;
    const issued = JSON.parse(sessionStorage.getItem(`${prefix}.unresolved.${id}`));
    if (!issued.unbound || issued.turn !== newTurn || issued.delivery !== "steer" || issued.previousOffers) {
      throw new Error("The exact unbound Steer must exclude proved no-issue selectors");
    }
    // Reproduce the overlap with the original waiting entry still present.
    sessionStorage.setItem(`${prefix}.order`, JSON.stringify(waiting));
  }, {id, waiting, newTurn});
  await reload();
  accepted.reply(null);
  const recovered = await next(3);
  assertCall(recovered, id, firstText, newSteer, "steer", true);
  assert.equal(recovered.scope, accepted.scope);
  await expect(card(secondText)).toHaveAttribute("data-receipt-state", "waiting");
  idleHeld();
  // Settle both observations of the rearm before releasing the held receipt.
  // A test-side state change alone does not withdraw the last signed offer.
  await requestNewest();
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  await expect(page.locator("#codex-status")).toHaveText("Idle");
  assert.equal(calls.length, 4);
  rows.push({itemId: event, kind: "userMessage", text: firstText});
  settle(recovered, event, newTurn);
  await requestNewest();
  await expect(transcript.locator(".message-text")).toHaveText(["Earlier input", firstText]);
  assert.deepEqual(await eventKeys(), ["event/12/input_received", event]);
  await expect(card(firstText)).toHaveCount(0);
  assert.equal(calls.length, 4, "committed head supplies no offer for the successor");

  history = {idle: true, offer: laterDirect};
  await requestNewest();
  const successor = await next(4);
  assertCall(successor, successorID, secondText, laterDirect);
  await draft.fill("Preserve an independent later draft");
  const successorEvent = "event/20/input_received";
  rows.push({itemId: successorEvent, kind: "userMessage", text: secondText});
  settle(successor, successorEvent);
  await requestNewest();
  await expect(transcript.locator(".message-text")).toHaveText(["Earlier input", firstText, secondText]);
  assert.deepEqual(await eventKeys(), ["event/12/input_received", event, successorEvent]);
  await expect(pending).toHaveCount(0);
  await expect(draft).toHaveValue("Preserve an independent later draft");
  assert.deepEqual(calls.map(({offer}) => offer), [direct, staleSteer, newSteer, newSteer, laterDirect]);
}

async function checkProtectedToolDisclosures(page, baseURL, slug, withMember = false) {
  const threadId = "a".repeat(32), turnId = "d".repeat(32);
  const timestamp = "2026-01-02T03:04:05Z";
  const command = "sed -n p /dev/null && printf '%s' '<fixture>'; exit 7";
  const nested = "./fixture-dir/file name.txt", patchTarget = "fixture-dir/patch target.txt";
  const tool = (seq, phase, summary, startSeq, status, extra = {}, operation = undefined) => ({
    itemId: `event/${seq}/tool_${phase}`, kind: "tool",
    text: phase === "started" ? "Tool started" : "Tool finished", timestamp,
    summary, activity: {status}, details: JSON.stringify({startSeq, ...(
      phase === "finished" ? {status, durationMs: 42, ...extra} : {}), operation}),
  });
  const launched = tool(15, "started", "exec_command", 15, "started", {}, {timeoutMs: 1500});
  const waiting = tool(16, "started", "write_stdin", 16, "started", {}, {stdinAction: "poll"});
  const other = tool(17, "started", "exec_command", 17, "started");
  const success = tool(18, "finished", "exec_command", 15, "succeeded", {exitCode: 0}, {timeoutMs: 1500});
  const running = tool(19, "finished", "write_stdin", 16, "running", {}, {stdinAction: "poll"});
  const failed = tool(20, "finished", "exec_command", 17, "failed", {exitCode: 7});
  const reading = tool(21, "started", "read_file", 21, "started", {}, {startLine: 3, endLine: 9});
  const read = tool(22, "finished", "read_file", 21, "io_failed", {}, {startLine: 3, endLine: 9});
  const patch = tool(11, "finished", "apply_patch", 10, "succeeded", {exitCode: 0},
    {paths: [patchTarget], addedFiles: 1, updatedFiles: 0, deletedFiles: 0});
  const pagedRead = tool(22, "finished", "read_file", 21, "io_failed", {}, {paths: [nested]});
  const tools = [launched, waiting, other, success, running, failed, reading, read];
  const publicTool = (entry, fields) => {
    const details = JSON.parse(entry.details);
    return {...entry, details: JSON.stringify({...details, operation: {...details.operation, ...fields}})};
  };
  const olderStarted = Promise.withResolvers(), releaseOlder = Promise.withResolvers();
  let projected = false, closed = false, showSuccess = true;
  const prior = {itemId: "event/12/input_received", kind: "userMessage", text: "Protected prompt"};
  const connection = page.locator("#conversation-connection");
  await page.clock.install();
  page.setDefaultTimeout(5000);
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/activity", async route => {
    const now = await page.evaluate(() => Date.now());
    return route.fulfill({headers: {"X-Workspace-Turn-Counts": "1"}, json: {threadId,
      currentState: closed ? "idle" : "working", currentTurnId: closed ? "" : turnId,
      observedAtMs: now, stateSinceMs: now - 1_000, startedAtMs: now - 1_000,
      coverageComplete: true, messages: 1, toolCalls: 4}});
  });
  await page.route("**/thread/page**", async route => {
    const older = new URL(route.request().url()).searchParams.has("cursor");
    const headers = {"X-Workspace-History-Projection": projected ? "public-v1" : "strict-v1"};
    const status = closed ? "idle" : "active";
    if (older) {
      olderStarted.resolve();
      await releaseOlder.promise;
      return route.fulfill({headers, json: {threadId, status, hasOlder: false, olderCursor: null,
        entries: [patch, publicTool(success, {command}), pagedRead]}}).catch(() => {});
    }
    const rows = tools.map(entry => {
      if (entry === success && !showSuccess) return {itemId: entry.itemId, kind: entry.kind, text: entry.text, timestamp,
        summary: "Tool", activity: {}};
      if (projected && (entry === launched || entry === success)) return publicTool(entry, {command, commandPrefix: "sed"});
      if (projected && (entry === reading || entry === read)) return publicTool(entry, {paths: [nested]});
      if (projected && entry === other) return publicTool(entry, {commandPrefix: "git status"});
      return entry;
    });
    const entries = projected ? [prior, ...rows] : [
      closed ? {...prior, turnId, turnStatus: "completed"} : prior,
      ...rows.map(entry => ({...entry, turnId, ...(closed ? {turnStatus: "completed"} : {})})),
    ];
    return route.fulfill({headers, json: {threadId, status, entries,
      hasOlder: projected, olderCursor: projected ? "tool-older" : null}});
  });
  if (withMember) {
    const memberScope = "a".repeat(64);
    await page.route("**/team-thread?**", route => {
      assert.equal(route.request().headers()["x-workspace-conversation-scope"], memberScope);
      assert.equal(new URL(route.request().url()).searchParams.get("member"), "implementer0");
      return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1"}, json: {
        member: "implementer0", transcript: {threadId: memberScope, status: "unknown",
          hasOlder: false, olderCursor: null, entries: [patch, publicTool(launched, {command}), publicTool(read, {paths: [nested]})]},
      }});
    });
    await page.route("**/team-stats?**", route => route.fulfill({json: {members: []}}));
  }
  const refresh = async () => {
    const pending = page.waitForResponse(response => response.url().endsWith("/thread/page"));
    await page.clock.fastForward(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    assert.equal((await pending).status(), 200);
  };
  const tab = name => page.getByRole("tab", {name, exact: true});
  const events = page.locator("#transcript .message.event");
  const disclosure = index => events.nth(index).locator("details.codex-activity-details");
  const eventDisclosure = entry => events.and(page.locator(`[data-transcript-entry-key*="${entry.itemId}"]`))
    .locator("details.codex-activity-details");
  await page.goto(`${baseURL}/${slug}/`);
  await tab("Messages").click();
  await expect(page.locator("#transcript .message.user")).toHaveText(prior.text);
  await expect(events).toHaveCount(0);
  await expect(page.locator("#codex-work-counts")).toHaveText("1 message · 4 tool calls");
  await tab("Activity").click();
  await expect(events).toHaveCount(8);
  await expect(events.nth(0).locator(".codex-activity-summary")).toHaveText("Run command");
  await expect(events.nth(3).locator(".codex-activity-status")).toHaveText("Succeeded");
  await expect(events.nth(4).locator(".codex-activity-status")).toHaveText("Running");
  await expect(events.nth(5).locator(".codex-activity-status")).toHaveText("Failed");
  await expect(events.nth(7).locator(".codex-activity-status")).toHaveText("I/O failed");
  await expect(events.nth(5).locator("time")).toHaveAttribute("datetime", /2026-01-02T03:04:05/);
  await disclosure(5).locator("summary").click();
  await expect(disclosure(5)).toHaveJSProperty("open", true);
  await expect(disclosure(5).locator("pre")).toHaveText("Duration · 42 ms\nExit code · 7");
  await disclosure(6).locator("summary").click();
  await expect(disclosure(6).locator("pre")).toHaveText("Requested start line · 3\nRequested end line · 9");
  await page.evaluate(() => {
    Object.defineProperty(navigator.clipboard, "writeText", {
      value: async text => { window.fixtureToolCopy = text; },
    });
  });
  await events.nth(5).getByRole("button", {name: "Copy activity"}).click();
  assert.equal(await page.evaluate(() => window.fixtureToolCopy), "Run command\n\nFailed\n\nDuration · 42 ms\nExit code · 7");
  await tab("All").click();
  await expect(disclosure(5)).toHaveJSProperty("open", true);
  await tab("Activity").click();

  closed = true;
  await refresh();
  await expect(events).toHaveCount(8);
  await expect(disclosure(5)).toHaveJSProperty("open", true);
  projected = true;
  await refresh();
  await expect(disclosure(5)).toHaveJSProperty("open", true);
  await expect(disclosure(6)).toHaveJSProperty("open", true);
  await expect(disclosure(6).locator("pre")).toContainText(`Path · ${nested}`);
  await disclosure(0).locator("summary").click();
  await expect(disclosure(0).locator("pre")).toHaveText(`Command · ${command}\nRequested timeout · 1500 ms`);
  await expect(disclosure(0).locator("pre fixture")).toHaveCount(0);
  await events.nth(0).getByRole("button", {name: "Copy activity"}).click();
  assert.equal(await page.evaluate(() => window.fixtureToolCopy),
    `Run command\n\nStarted\n\nCommand · ${command}\nRequested timeout · 1500 ms`);
  await disclosure(2).locator("summary").click();
  await expect(disclosure(2).locator("pre")).toHaveText("Requested command prefix · git status");
  await tab("All").click();
  await expect(disclosure(0).locator("pre")).toContainText(command);
  await expect(disclosure(6).locator("pre")).toContainText(nested);
  await tab("Activity").click();
  projected = false;
  await refresh();
  await expect(disclosure(0)).toHaveJSProperty("open", true);
  await expect(disclosure(0).locator("pre")).toHaveText("Requested timeout · 1500 ms");
  await expect(disclosure(6).locator("pre")).toHaveText("Requested start line · 3\nRequested end line · 9");
  projected = true;
  await refresh();
  await page.getByRole("button", {name: "Load older", exact: true}).click();
  await olderStarted.promise;
  showSuccess = false;
  await refresh();
  await expect(events.nth(3)).toContainText("Tool finished");
  await expect(disclosure(3)).toHaveCount(0);
  releaseOlder.resolve();
  await expect(page.getByRole("button", {name: "Load older", exact: true})).toBeHidden();
  await expect(events).toHaveCount(9);
  await expect(eventDisclosure(success)).toHaveCount(0);
  await expect(eventDisclosure(failed)).toHaveJSProperty("open", true);
  await expect(connection).toBeHidden();
  await eventDisclosure(patch).locator("summary").click();
  await expect(eventDisclosure(patch).locator("pre")).toContainText(`Path · ${patchTarget}`);
  await expect(eventDisclosure(patch).locator("pre")).toContainText("Exit code · 0");
  const reloadActivity = async () => {
    await page.reload();
    await expect(page.locator("#transcript .message.user")).toHaveText(prior.text);
    await tab("Activity").click();
    await expect(events).toHaveCount(8);
  };
  await reloadActivity();
  await expect(disclosure(0)).toHaveJSProperty("open", true);
  await expect(disclosure(5)).toHaveJSProperty("open", true);
  await expect(disclosure(6)).toHaveJSProperty("open", true);
  await disclosure(6).locator("summary").click();
  await expect(disclosure(6)).toHaveJSProperty("open", false);
  await reloadActivity();
  await expect(disclosure(6)).toHaveJSProperty("open", false);
  if (withMember) {
    await page.locator("#codex-member").selectOption("implementer0");
    await tab("Activity").click();
    await expect(events).toHaveCount(3);
    for (const [index, literal] of [patchTarget, command, nested].entries()) {
      await disclosure(index).locator("summary").click();
      await expect(disclosure(index).locator("pre")).toContainText(literal);
    }
    await tab("All").click();
    for (const [index, literal] of [patchTarget, command, nested].entries()) {
      await expect(disclosure(index).locator("pre")).toContainText(literal);
    }
  }
}

async function checkPublicHistory(page, baseURL, slug) {
  const threadId = "a".repeat(32), turn = "b".repeat(32), sendFrontier = "c".repeat(64);
  const projection = "X-Workspace-History-Projection";
  const input = {itemId: "event/12/input_received", kind: "userMessage", text: "Original prompt"};
  const olderInput = {itemId: "event/7/input_received", kind: "userMessage", text: "Older prompt"};
  const assistant = {itemId: `${turn}/0`, kind: "agentMessage"};
  const tool = {itemId: "event/15/tool_finished", kind: "tool", text: "Tool finished", summary: "Tool", activity: {}};
  const sends = [], errors = [];
  const olderStarted = Promise.withResolvers(), releaseOlder = Promise.withResolvers();
  const strictStarted = Promise.withResolvers(), releaseStrict = Promise.withResolvers();
  const closed = row => ({...row, turnId: turn, turnStatus: "completed"});
  let working = false, httpStage = "", failOlder = true;
  const stageHeader = "X-Fixture-Public-Stage";
  const historyReply = (entries, {status = "active", cursor = null, marker = "public-v1", headers = {}, httpStatus = 200} = {}) => ({
    status: httpStatus,
    headers: {...(marker === null ? {} : {[projection]: marker}), ...headers},
    json: {threadId, status, hasOlder: cursor !== null, olderCursor: cursor, entries},
  });
  let newest = historyReply([closed(input), closed({...assistant, text: "Strict answer"})],
    {status: "idle", marker: null, cursor: "strict-older"});
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(5000);
  await page.clock.install();
  await page.route("**/thread/page**", async route => {
    const headers = route.request().headers();
    assert.match(headers["x-workspace-conversation-scope"], /^[0-9a-f]{64}$/);
    if (httpStage) return route.continue({headers: {...headers, [stageHeader]: httpStage}});
    switch (new URL(route.request().url()).searchParams.get("cursor")) {
      case null: return route.fulfill(newest);
      case "strict-older": return route.fulfill(historyReply([
        closed({...olderInput, text: "Strict older prompt"}),
      ], {status: "idle", marker: null, cursor: "stale-strict"}));
      case "stale-strict":
        strictStarted.resolve();
        await releaseStrict.promise;
        await route.fulfill(historyReply([closed({...olderInput, text: "Stale strict prompt"})], {marker: null})).catch(() => {});
        return;
      case "public-older":
        if (failOlder) return route.fulfill(historyReply([], {
          httpStatus: 503, marker: null, headers: {"X-Workspace-History-Retry": "1"},
        }));
        olderStarted.resolve();
        await releaseOlder.promise;
        return route.fulfill(historyReply([olderInput, {...assistant, text: "Earlier snapshot"}]));
      default: throw new Error("Unexpected history cursor");
    }
  });
  await page.route("**/activity", route => route.fulfill({json: {threadId,
    currentState: working ? "working" : "idle", observedAtMs: Date.now(), currentTurnId: working ? turn : ""}}));
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/message", route => {
    const request = route.request(), body = request.postDataJSON();
    sends.push({body, selection: request.headers()["x-workspace-send-frontier"]});
    working = true;
    if (httpStage) httpStage = "sent";
    newest = historyReply([olderInput, input, tool, {...assistant, text: "Completed answer"},
      {itemId: "event/25/input_received", kind: "userMessage", text: "Follow up"},
      {itemId: `${"e".repeat(32)}/0`, kind: "agentMessage", text: "Next reply"}]);
    return route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": "event/25/input_received"},
      json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered: false}});
  });
  const refresh = async reply => {
    if (reply) newest = reply;
    const read = page.waitForResponse(response => response.url().endsWith("/thread/page"));
    await page.clock.fastForward(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    const response = await read;
    assert.equal(response.status(), reply?.status ?? 200);
    return response;
  };
  await page.goto(`${baseURL}/${slug}/`);
  const send = page.getByRole("button", {name: "Send", exact: true});
  const assistantRow = page.locator("#transcript .message.agent");
  const original = page.getByText(input.text, {exact: true});
  const older = page.getByRole("button", {name: "Load older", exact: true});
  await expect(original).toBeVisible();
  const originalKey = await original.evaluate(node => node.closest(".message").dataset.transcriptEntryKey);
  const draft = page.locator("#message-form textarea");
  await draft.fill("Preserve this draft");
  await expect(send).toBeDisabled();
  await older.click();
  await expect(page.getByText("Strict older prompt", {exact: true})).toBeVisible();
  await older.click();
  await strictStarted.promise;

  working = true;
  await refresh(historyReply([input, tool, assistant], {cursor: "public-older"}));
  await expect(assistantRow).toHaveText("");
  await expect(older).toBeEnabled();
  releaseStrict.resolve();
  await expect(page.getByText(/strict (older )?prompt/i)).toHaveCount(0);
  await expect(draft).toHaveValue("Preserve this draft");
  assert.equal(await original.evaluate(node => node.closest(".message").dataset.transcriptEntryKey), originalKey);
  await older.click();
  const retryHistory = page.getByRole("button", {name: "Retry history", exact: true});
  await expect(retryHistory).toBeVisible();
  await expect(original).toBeVisible();
  await expect(draft).toHaveValue("Preserve this draft");
  failOlder = false;
  await retryHistory.click();
  await olderStarted.promise;
  await refresh(historyReply([input, tool, {...assistant, text: "Updated snapshot"}], {cursor: "public-older"}));
  await expect(assistantRow).toHaveText("Updated snapshot");
  releaseOlder.resolve();
  await expect(page.getByText(olderInput.text, {exact: true})).toBeVisible();
  await expect(assistantRow).toHaveText("Updated snapshot");
  await expect(older).toBeHidden();
  await page.getByRole("tab", {name: "Activity", exact: true}).click();
  await expect(page.locator("#transcript .message")).toHaveText("Tool finished");
  await page.getByRole("tab", {name: "Messages", exact: true}).click();

  const finalRows = [olderInput, input, tool, {...assistant, text: "Completed answer"}];
  working = false;
  await refresh(historyReply(finalRows, {status: "idle"}));
  await expect(assistantRow).toHaveText("Completed answer");
  await expect(send).toBeDisabled();
  await page.locator("#message-form textarea").fill("Follow up");
  await expect(send).toBeDisabled();
  await refresh(historyReply(finalRows, {status: "idle", headers: {"X-Workspace-Send-Frontier": sendFrontier}}));
  await expect(send).toBeEnabled();
  await send.click();
  await expect(page.locator("#message-submission-status")).toBeHidden();
  await refresh(newest);
  await expect(assistantRow).toHaveText(["Completed answer", "Next reply"]);
  await expect(page.getByText("Follow up", {exact: true})).toBeVisible();
  await expect(send).toBeDisabled();
  assert.equal(sends.length, 1);
  assert.equal(sends[0].selection, sendFrontier);
  assert.equal(sends[0].body.message, "Follow up");

  await draft.fill("Keep draft during History retry");
  await refresh(historyReply([], {httpStatus: 503, marker: null, headers: {"X-Workspace-History-Retry": "1"}}));
  await expect(assistantRow).toHaveText(["Completed answer", "Next reply"]);
  await expect(draft).toHaveValue("Keep draft during History retry");
  await expect(send).toBeDisabled();

  const fileID = "7".repeat(36);
  const scopeForLinks = await page.locator("body").getAttribute("data-conversation-scope");
  const file = {id: fileID, name: "fixture.txt", size: 12, state: "ready",
    downloadUrl: `/uploads/s-${slug}/${fileID}/content?conversationScope=${scopeForLinks}`};
  const toolFinish = (proof, activity = {status: "failed"}, summary = "exec_command") => ({
    ...tool, summary, activity,
    details: JSON.stringify({startSeq: 13, status: "failed", durationMs: 42, exitCode: 7, ...proof}),
  });
  for (const [label, rows, marker, httpStatus] of [
    ["missing header", finalRows, null, 200],
    ["untagged strict fallback", finalRows.map(closed), null, 200],
    ["unknown header", finalRows, "public-v2", 200],
    ["empty header", finalRows, "", 200],
    ["duplicate header", finalRows, "public-v1, public-v1", 200],
    ["turn claim", [{...assistant, turnId: turn, text: "Forged turn"}], "public-v1", 200],
    ["empty attachments", [{...input, attachments: []}], "public-v1", 200],
    ["empty input without files", [{...input, text: ""}], "public-v1", 200],
    ["crossed file scope", [{...input, attachments: [{...file, downloadUrl: "/uploads/wrong/content"}]}], "public-v1", 200],
    ["duplicate files", [{...input, attachments: [file, file]}], "public-v1", 200],
    ["unexpected file fields", [{...input, attachments: [{...file, path: "/fixture/private"}]}], "public-v1", 200],
    ["assistant files", [{...assistant, attachments: [file]}], "public-v1", 200],
    ["noncanonical ID", [{...assistant, itemId: `${turn}/01`}], "public-v1", 200],
    ["forged tool", [{...tool, text: "Forged tool"}], "public-v1", 200],
    ["forged summary", [{...tool, summary: "Unexpected details"}], "public-v1", 200],
    ["structured tool activity", [{...tool, activity: {action: "Unexpected action"}}], "public-v1", 200],
    ["crossed tool start", [toolFinish({startSeq: 15})], "public-v1", 200],
    ["crossed tool status", [toolFinish({status: "succeeded"})], "public-v1", 200],
    ["unexpected tool exit code", [toolFinish({status: "running"}, {status: "running"})], "public-v1", 200],
    ["unbounded tool duration", [toolFinish({durationMs: Number.MAX_SAFE_INTEGER + 1})], "public-v1", 200],
    ["unexpected tool details", [toolFinish({path: "/fixture/private"})], "public-v1", 200],
    ["unexpected tool activity", [toolFinish({}, {status: "failed", links: [{url: "https://example.com/"}]})], "public-v1", 200],
    ["unapproved command prefix", [toolFinish({operation: {commandPrefix: "git status --short"}})], "public-v1", 200],
    ["private filename", [toolFinish({operation: {fileName: "private/README.md"}}, undefined, "read_file")], "public-v1", 200],
    ["crossed file range", [toolFinish({operation: {startLine: 9, endLine: 3}}, undefined, "read_file")], "public-v1", 200],
    ["excess patch count", [toolFinish({operation: {addedFiles: 256, updatedFiles: 1, deletedFiles: 0}}, undefined, "apply_patch")], "public-v1", 200],
    ["tool metadata on message", [{...input, summary: tool.summary, activity: tool.activity}], "public-v1", 200],
    ["unproved unavailable response", finalRows, null, 503],
    ["denied response", finalRows, "public-v1", 403],
  ]) {
    const landing = url => url.pathname === `/${slug}/`;
    const denyLanding = route => route.request().isNavigationRequest() ? route.fallback() : route.fulfill({status: 403});
    if (httpStatus === 503) await page.route(landing, denyLanding);
    await refresh(historyReply(rows, {marker, httpStatus, status: "idle", headers: {"X-Workspace-Send-Frontier": sendFrontier}}));
    await expect(page.locator("#transcript .message"), label).toHaveCount(0);
    await expect(send, label).toBeDisabled();
    if (httpStatus === 503) await page.unroute(landing, denyLanding);
    await refresh(historyReply(finalRows, {status: "idle"}));
    await expect(assistantRow).toHaveText("Completed answer");
  }
  // Repeat with the actual Go projection and cursor codec over local HTTP.
  working = true;
  httpStage = "working";
  const imageRequests = [];
  page.on("request", request => {
    if (new URL(request.url()).pathname === "/markdown-unrequested.png") imageRequests.push(request.url());
  });
  await page.reload();
  await expect(page.locator("#transcript .message.user strong")).toHaveText("Original prompt");
  await expect(assistantRow.locator("strong")).toHaveText("Working preview");
  await expect(assistantRow).toContainText("[source unavailable]");
  await expect(assistantRow).not.toContainText("\ue200cite");
  await expect(assistantRow.locator("code")).toHaveText("inline code");
  await expect(assistantRow.getByRole("link", {name: "docs"})).toHaveAttribute("href", "https://example.com/docs");
  await expect(assistantRow).toContainText("image label");
  await expect(assistantRow.locator("img, #markdown-raw")).toHaveCount(0);
  const scope = await page.locator("body").getAttribute("data-conversation-scope");
  const workingPage = await page.request.get(`${baseURL}/codex/conversations/${slug}/thread/page`, {
    headers: {"X-Workspace-Conversation-Scope": scope, [stageHeader]: httpStage},
  });
  assert.equal(workingPage.status(), 200);
  assert.equal(workingPage.headers()[projection.toLowerCase()], "public-v1");
  const workingText = (await workingPage.json()).entries.find(entry => entry.kind === "agentMessage").text;
  assert.match(workingText, /^\*\*Working preview\*\* \[source unavailable\]/);
  await page.evaluate(() => {
    Object.defineProperty(navigator.clipboard, "writeText", {
      value: async text => { window.fixtureCopiedMessage = text; },
    });
  });
  await assistantRow.getByRole("button", {name: "Copy message", exact: true}).click();
  assert.equal(await page.evaluate(() => window.fixtureCopiedMessage), workingText);
  const assertOlder = async (response, status) => {
    assert.equal(response.status(), 200);
    assert.equal(response.headers()[projection.toLowerCase()], "public-v1");
    assert.equal(response.headers()["x-workspace-send-frontier"], undefined);
    const body = await response.json();
    assert.equal(body.status, status);
    return body;
  };
  const mountOlder = async status => {
    const pending = page.waitForResponse(response =>
      new URL(response.url()).searchParams.has("cursor") && response.url().includes("/thread/page?"));
    await older.click();
    const response = await pending;
    assert.equal(await response.request().headerValue("X-Workspace-Conversation-Scope"), scope);
    return {url: response.url(), body: await assertOlder(response, status)};
  };
  const activeOlder = await mountOlder("active");
  assert.deepEqual(activeOlder.body.entries.find(entry => entry.kind === "tool"), {
    itemId: "event/27/tool_finished", kind: "tool", summary: "Tool", text: "Tool finished", activity: {},
  });
  const earlier = page.getByText("Earlier answer [masked]", {exact: true});
  await expect(earlier).toHaveCount(1);
  const rereadOlder = async status => {
    const response = await page.request.get(activeOlder.url, {
      headers: {"X-Workspace-Conversation-Scope": scope, [stageHeader]: httpStage},
    });
    assert.deepEqual(await assertOlder(response, status), {...activeOlder.body, status});
  };
  await expect(send).toBeDisabled();

  working = false;
  httpStage = "closed";
  assert.equal((await refresh()).headers()[projection.toLowerCase()], "public-v1");
  await expect(assistantRow).toHaveText(["Earlier answer [masked]", "Completed answer [masked]"]);
  await rereadOlder("idle");
  await mountOlder("idle");
  await expect(page.getByText("Another older prompt", {exact: true})).toBeVisible();

  await draft.fill("Follow up");
  await expect(send).toBeEnabled();
  await send.click();
  await expect(page.locator("#message-submission-status")).toBeHidden();
  assert.equal(sends.length, 2);
  assert.equal(sends[1].selection, sendFrontier);
  await refresh();
  await expect(assistantRow).toHaveText(["Earlier answer [masked]", "Completed answer [masked]", "Next reply"]);
  await expect(page.getByText("Steered [masked]", {exact: true})).toHaveCount(1);
  await rereadOlder("active");
  await mountOlder("active");
  await expect(page.getByText("Oldest prompt", {exact: true})).toBeVisible();
  await expect(earlier).toHaveCount(1);
  await expect(older).toBeHidden();
  await expect(send).toBeDisabled();
  await draft.fill("Preserve this after switching readers");
  working = false;
  httpStage = "strict";
  const strict = await refresh();
  assert.equal(strict.headers()[projection.toLowerCase()], "strict-v1");
  await expect(assistantRow).toHaveText(["Completed answer [masked]", "Strict answer after queued input"]);
  await expect(page.locator("#transcript .message.user strong")).toHaveText("Original prompt");
  await expect(assistantRow.last().locator("strong")).toHaveText("Strict answer");
  await expect(assistantRow.last().locator("code")).toHaveText("queued");
  assert.deepEqual(imageRequests, []);
  await expect(page.getByText("Queued input", {exact: true})).toHaveCount(1);
  await expect(earlier).toHaveCount(0);
  await expect(draft).toHaveValue("Preserve this after switching readers");
  const staleCursor = await page.request.get(activeOlder.url, {
    headers: {"X-Workspace-Conversation-Scope": scope, [stageHeader]: httpStage},
  });
  assert.equal(staleCursor.status(), 409);
  assert.equal((await staleCursor.json()).code, "transcript_cursor_invalid");
  await older.click();
  await expect(page.getByText("Strict older row", {exact: true})).toHaveCount(1);
  await expect(older).toBeHidden();
  assert.deepEqual(errors, []);
  console.log("Mounted public History verified a strict Newest transition with fresh cursors and the retained draft");
}

async function checkProtectedRoomClock(page, baseURL, slug, mode, stepped) {
  const calls = [], errors = [];
  const scope = "e".repeat(64), teamScope = "b".repeat(64);
  const gates = {status: Promise.withResolvers(), read: Promise.withResolvers()};
  const released = {status: Promise.withResolvers(), read: Promise.withResolvers()};
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(5000);
  await page.clock.install();
  await page.addInitScript(() => {
    const fetch = window.fetch;
    window.roomAborts = [];
    window.fetch = (url, options) => {
      if (!new URL(url, location.href).pathname.endsWith("/team") || options?.method !== "POST") {
        return fetch(url, options);
      }
      const {action} = JSON.parse(options.body);
      const start = Date.now(), signal = options.signal;
      const recordAbort = () => {
        window.roomAborts.push({action, reason: signal.reason.name, elapsed: Date.now() - start});
      };
      signal.addEventListener("abort", recordAbort, {once: true});
      return fetch(url, options).finally(() => signal.removeEventListener("abort", recordAbort));
    };
  });
  if (stepped) await page.route(url => url.pathname === `/${slug}/`, async route => {
    const response = await route.fetch();
    const source = await response.text();
    const binding = '<meta name="protected-conversation-binding"';
    assert.ok(source.includes(binding));
    return route.fulfill({response, body: source.replace(binding, binding + ' data-protected-read-steps="1"')});
  });
  await page.route("**/thread/page", route => route.fulfill({
    headers: {"X-Workspace-History-Projection": "public-v1", "X-Workspace-Send-Frontier": "f".repeat(64)},
    json: {threadId: scope, status: "idle", hasOlder: false, olderCursor: null,
      entries: [{itemId: "1".repeat(32) + "/0", kind: "agentMessage", text: "Room clock fixture"}]},
  }));
  await page.route("**/activity", route => route.fulfill({json: {threadId: scope, currentState: "idle", observedAtMs: Date.now()}}));
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/team", async route => {
    const request = route.request(), input = request.postDataJSON();
    assert.equal(request.method(), "POST");
    assert.equal(request.headers()["x-workspace-team-scope"], teamScope);
    assert.equal(input.address, "lead");
    assert.equal(input.irc.generation, "c".repeat(32));
    const action = input.action;
    assert.ok(action === "irc-status" || action === "irc-read");
    const hop = action === "irc-status" ? "status" : "read";
    assert.equal(request.headers()["x-workspace-read-step"], stepped && hop === "read" ? "1" : undefined);
    if (hop === "read") assert.equal(input.irc.before, 0);
    // The existing Go handler issues and verifies the signed route and boundary.
    const response = await route.fetch({headers: {...request.headers(), "X-Fixture-IRC-Sequence": "40"}});
    assert.equal(response.status(), 200);
    calls.push(action);
    await gates[hop].promise;
    try {
      await route.fulfill({response});
    } catch (error) {
      // Playwright may already have torn down the intercepted request on abort.
      const aborted = await page.evaluate(action => window.roomAborts.some(record => record.action === action), action);
      if (!aborted) throw error;
    } finally { released[hop].resolve(); }
  });

  await page.goto(`${baseURL}/${slug}/#codex`);
  await expect(page.getByText("Room clock fixture", {exact: true})).toBeVisible();
  const rows = page.locator('[data-transcript-entry-key^="team-irc:"]');
  const notice = page.locator("#protected-transcript-source");
  const aborts = () => page.evaluate(() => window.roomAborts);
  if (stepped) await expect.poll(() => calls.slice()).toEqual(["irc-status"]);
  await page.locator('[data-transcript-filter="team"]').click();
  await expect.poll(() => calls.slice()).toEqual(["irc-status"]);
  if (mode === "combined") await page.clock.fastForward(4_000);
  if (mode === "status-timeout") await page.clock.fastForward(8_100);
  gates.status.resolve();
  await released.status.promise;
  if (mode === "status-timeout") {
    await expect(notice).toHaveText("The team room is unavailable.");
    const records = await aborts();
    assert.deepEqual(records.map(({action, reason}) => [action, reason]), [["irc-status", "TimeoutError"]]);
    console.log("Room clock", mode, JSON.stringify(records));
    await expect(rows).toHaveCount(0);
    assert.deepEqual(calls, ["irc-status"]);
    assert.deepEqual(errors, []);
    return;
  }
  await expect.poll(() => calls.slice()).toEqual(["irc-status", "irc-read"]);
  if (mode === "combined") await page.clock.fastForward(5_000);
  if (mode === "read-timeout") await page.clock.fastForward(8_100);
  if (mode === "view") await page.locator('[data-transcript-filter="messages"]').click();
  if (mode === "pause") await page.locator("#session-tab-team").click();
  if (mode === "authority") await page.locator("#team").evaluate(node => { node.dataset.protectedTeam = "a".repeat(64); });
  if (mode === "view" && stepped) {
    await expect(rows).toHaveCount(0);
    await page.locator('[data-transcript-filter="team"]').click();
  } else if (["view", "pause", "authority"].includes(mode)) {
    await expect.poll(aborts).toHaveLength(1);
  }
  gates.read.resolve();
  await released.read.promise;
  if (mode === "combined" || mode === "fast" || mode === "view" && stepped) {
    await expect.poll(async () => await rows.count() > 0 || (await aborts()).length > 0).toBe(true);
    console.log("Room clock", mode, stepped ? "stepped" : "one-shot",
      JSON.stringify({rows: await rows.count(), aborts: await aborts()}));
    assert.deepEqual(await aborts(), [], "the first read has its own budget");
    await expect(rows.last()).toContainText("Shared content 40");
  } else {
    await page.evaluate(() => new Promise(requestAnimationFrame));
    const records = await aborts();
    assert.deepEqual(records.map(({action, reason}) => [action, reason]),
      [["irc-read", mode === "read-timeout" ? "TimeoutError" : "AbortError"]]);
    await expect(rows).toHaveCount(0);
    console.log("Room clock", mode, JSON.stringify(records));
  }
  assert.deepEqual(calls, ["irc-status", "irc-read"]);
  assert.deepEqual(errors, []);
}

async function checkProtectedReadSteps(page, baseURL, slug) {
  const scope = "e".repeat(64), memberScope = "a".repeat(64), teamScope = "b".repeat(64);
  const stepHeader = "x-workspace-read-step";
  const newestStep = "1".repeat(64), olderStep = "2".repeat(64);
  const memberStep = "3".repeat(64), roomStep = "4".repeat(64), pausedRoomStep = "5".repeat(64);
  const path = `/${slug}/`;
  const traces = {newest: [], older: [], member: [], room: []};
  const roomStatus = [];
  const firstNewest = Promise.withResolvers(), finalNewest = Promise.withResolvers();
  const firstRoom = Promise.withResolvers(), finalRoom = Promise.withResolvers(), dropPausedRoom = Promise.withResolvers();
  const errors = [];
  let qualified = false, holdLead = false, roomMode = "warm", leadLandings = 0;
  const warm = [];
  let working = false, activityUpdates = 0;
  const pageReply = (threadId, text, turn, cursor = null, status = "idle") => ({
    threadId, status, hasOlder: cursor !== null, olderCursor: cursor,
    entries: [{itemId: `${turn}/0`, kind: "agentMessage", text}],
  });
  const progress = (route, continuation) => route.fulfill({
    status: 202, headers: {"Cache-Control": "no-store"}, json: {continuation},
  });
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(5000);
  await page.clock.install();
  await page.route(url => url.pathname === path, async route => {
    const response = await route.fetch();
    const source = await response.text();
    assert.match(source, /<meta name="protected-conversation-binding"[^>]+>/);
    if (!route.request().isNavigationRequest()) leadLandings++;
    await route.fulfill({response, body: qualified ?
      source.replace('<meta name="protected-conversation-binding"', '<meta name="protected-conversation-binding" data-protected-read-steps="1"') : source});
  });
  await page.route("**/thread/page**", async route => {
    const request = route.request(), cursor = new URL(request.url()).searchParams.get("cursor");
    const calls = cursor ? traces.older : traces.newest;
    const step = request.headers()[stepHeader];
    assert.equal(request.method(), "GET");
    assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
    calls.push({step, cursor});
    if (step === "1") {
      if (!cursor && calls.length === 1) await firstNewest.promise;
      return progress(route, cursor ? olderStep : newestStep);
    }
    if (step === newestStep && calls.length === 2) {
      await finalNewest.promise;
    }
    if (!cursor && holdLead) return route.fulfill({status: 503, json: {error: "Unavailable"}});
    return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1", "X-Workspace-Send-Frontier": "f".repeat(64)},
      json: cursor ? pageReply(scope, "Earlier lead row", "7".repeat(32)) :
        pageReply(scope, "Final lead row", "8".repeat(32), "fixture-older")});
  });
  await page.route("**/team-thread?**", route => {
    const request = route.request();
    const step = request.headers()[stepHeader];
    assert.equal(request.method(), "GET");
    assert.equal(request.headers()["x-workspace-conversation-scope"], memberScope);
    assert.equal(new URL(request.url()).searchParams.get("member"), "implementer0");
    traces.member.push(step);
    if (step === "1") return progress(route, memberStep);
    return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1"},
      json: {member: "implementer0", transcript: pageReply(memberScope, "Final member row", "9".repeat(32), null, "unknown")}});
  });
  await page.route("**/activity", route => {
    if (working) activityUpdates++;
    return route.fulfill({json: {threadId: scope, currentState: working ? "working" : "idle",
      currentTurnId: working ? "b".repeat(32) : "", observedAtMs: Date.now()}});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/team-stats?**", route => route.fulfill({json: {member: "implementer0", currentState: "idle"}}));
  await page.route("**/team", async route => {
    const request = route.request(), input = request.postDataJSON();
    const step = request.headers()[stepHeader];
    assert.equal(request.method(), "POST");
    assert.equal(request.headers()["x-workspace-team-scope"], teamScope);
    const headers = {...request.headers(), "X-Fixture-IRC-Sequence": "45"};
    if (roomMode === "warm") {
      warm.push([input.action, step]);
      return route.continue({headers: {...headers, "X-Fixture-IRC-Sequence": "40"}});
    }
    if (input.action === "irc-status") {
      roomStatus.push(step);
      return route.continue({headers});
    }
    assert.equal(input.action, "irc-read");
    assert.equal(input.irc.before, 0);
    traces.room.push({step, body: request.postData()});
    if (roomMode === "drop") return route.abort("failed");
    if (roomMode === "pause") {
      if (step === "1") return progress(route, pausedRoomStep);
      assert.equal(step, pausedRoomStep);
      await dropPausedRoom.promise;
      return route.abort("failed").catch(() => {});
    }
    if (step === "1") {
      await firstRoom.promise;
      return progress(route, roomStep);
    }
    if (step === roomStep) await finalRoom.promise;
    return route.continue({headers}).catch(() => {});
  });

  await page.goto(baseURL + path + "#codex");
  await expect(page.getByText("Final lead row", {exact: true})).toBeVisible();
  assert.deepEqual(traces.newest, [{step: undefined, cursor: null}], "old mount uses one ordinary read");
  traces.newest.length = 0;
  qualified = true;
  await page.reload();
  await expect.poll(() => traces.newest[0]?.step, {message: "qualified lead mount opts into read steps"}).toBe("1");
  await expect.poll(() => warm.slice()).toEqual([["irc-status", undefined], ["irc-read", "1"]]);
  await page.clock.fastForward(18_000);
  firstNewest.resolve();
  await expect.poll(() => traces.newest[1]?.step).toBe(newestStep);
  working = true;
  try {
    await page.clock.fastForward(18_000);
    await expect.poll(() => activityUpdates).toBeGreaterThan(0);
    await expect(page.getByText("Final lead row", {exact: true})).toHaveCount(0);
    await expect(page.locator("#conversation-connection")).not.toContainText("Couldn’t load the conversation.");
  } finally { finalNewest.resolve(); }
  await expect(page.getByText("Final lead row", {exact: true})).toBeVisible();
  assert.deepEqual(traces.newest, [{step: "1", cursor: null}, {step: newestStep, cursor: null}]);
  const draft = page.locator("#message-form textarea");
  await draft.fill("Keep the typed draft while reading");
  await expect(page.locator("#message-send")).toBeDisabled();
  working = false;
  await page.locator("#load-older").click();
  await expect(page.getByText("Earlier lead row", {exact: true})).toBeVisible();
  assert.deepEqual(traces.older, [{step: "1", cursor: "fixture-older"}, {step: olderStep, cursor: "fixture-older"}]);
  await expect(draft).toHaveValue("Keep the typed draft while reading");

  const team = page.locator('[data-transcript-filter="team"]');
  const messages = page.locator('[data-transcript-filter="messages"]');
  const roomRows = page.locator('[data-transcript-entry-key^="team-irc:"]');
  assert.equal(warm.filter(([action]) => action === "irc-read").length, 1, "same signed window needs no rescan");
  roomMode = "long";
  await team.click();
  await expect(roomRows.last()).toContainText("Shared content 40");
  await expect.poll(() => traces.room[0]?.step).toBe("1");
  await page.clock.fastForward(5_000);
  firstRoom.resolve();
  await expect.poll(() => traces.room[1]?.step).toBe(roomStep);
  try {
    await page.clock.fastForward(5_000);
    await expect(roomRows.last()).toContainText("Shared content 40");
  } finally { finalRoom.resolve(); }
  await expect(roomRows.last()).toContainText("Shared content 45");
  assert.deepEqual(roomStatus, [undefined], "continuation does not repeat Room status");
  assert.deepEqual(traces.room.map(({step}) => step), ["1", roomStep]);
  assert.equal(traces.room[0].body, traces.room[1].body);
  await expect(draft).toHaveValue("Keep the typed draft while reading");

  await messages.click();
  roomMode = "pause";
  await team.click();
  await expect.poll(() => traces.room[3]?.step).toBe(pausedRoomStep);
  await messages.click();
  dropPausedRoom.resolve();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.deepEqual(traces.room.map(({step}) => step), ["1", roomStep, "1", pausedRoomStep]);
  assert.deepEqual(roomStatus, [undefined, undefined]);

  roomMode = "drop";
  await team.click();
  await expect(page.locator("#protected-transcript-source")).toHaveText("The team room is unavailable.");
  assert.deepEqual(traces.room.map(({step}) => step), ["1", roomStep, "1", pausedRoomStep, "1"]);
  assert.deepEqual(roomStatus, [undefined, undefined, undefined], "a dropped opted-in read does not restart with status");
  await expect(roomRows.last()).toContainText("Shared content 45");
  await messages.click();

  const picker = page.locator("#codex-member");
  await picker.selectOption("implementer0");
  await expect(page.getByText("Final member row", {exact: true})).toBeVisible();
  assert.deepEqual(traces.member, ["1", memberStep]);

  roomMode = "long";
  await team.click();
  await expect(roomRows.last()).toContainText("Shared content 45");
  const before = {newest: traces.newest.length, room: traces.room.length, landings: leadLandings, status: roomStatus.length};
  holdLead = true;
  await picker.selectOption("lead");
  await expect(page.locator("#conversation-connection")).toContainText("Couldn’t load the conversation.");
  await expect(roomRows.last()).toContainText("Shared content 45");
  await expect(page.locator("#message-send")).toBeDisabled();
  assert.equal(leadLandings, before.landings + 1);
  assert.deepEqual(traces.newest.slice(before.newest).map(({step}) => step), ["1", newestStep]);
  assert.deepEqual(traces.room.slice(before.room).map(({step}) => step), ["1", roomStep]);
  assert.deepEqual(roomStatus.slice(before.status), [undefined]);

  assert.deepEqual(errors, []);
}

async function checkProtectedRoomReconnect(page, baseURL, slug) {
  const scope = "e".repeat(64), teamScope = "b".repeat(64), identity = "b".repeat(64);
  const generation = n => ["", "c", "d", "e", "f"][n].repeat(32);
  const stream = n => `[data-transcript-entry-key^="team-irc:${String(n).repeat(32)}:"]`;
  const ownerKey = "d".repeat(64), fileKey = `workspace-portal.protected-uploads.${ownerKey}`;
  const originalKey = `workspace-portal.protected-direct.${ownerKey}`;
  const original = JSON.stringify({id: "903abb39-5c30-46a1-9c38-1436b03adaf1", message: "Original unknown", selection: "a".repeat(64), attachmentIds: []});
  const fixture = (epoch, phase) => ({epoch, phase, continuity: "7".repeat(64), generation: generation(epoch),
    previous: epoch > 1 ? generation(epoch - 1) : ""});
  const signedReads = [], messagePosts = [], errors = [], uploads = new Map(), writes = [];
  const localFile = Promise.withResolvers();
  const heldLanding = Promise.withResolvers(), heldNewest = Promise.withResolvers();
  let waitForLanding = false, waitForNewest = false, newestHeld = false;
  let landing = fixture(1, "ready"), live = 1, sequence = 130, landings = 0, historyStatus = 200;
  let failRoom = false, landingStatus = 200, heldUploadArrived = false;
  await page.addInitScript(({originalKey, original}) => {
    sessionStorage.setItem(originalKey, original);
    // Hold a real signed response at the browser fetch boundary. Deliver it
    // even if the request was canceled and Chromium is now offline.
    const fetch = window.fetch.bind(window);
    window.fetch = async (path, options) => {
      if (window.deliverLateRoom && String(path).endsWith("/team") &&
          JSON.parse(options?.body || "{}").action === "irc-read") {
        window.deliverLateRoom = false;
        const response = await fetch(path, {...options, signal: undefined});
        if (!response.ok) throw new Error("Expected the old signed Room page");
        const body = await response.json();
        response.json = async () => body;
        await new Promise(resolve => { window.releaseLateRoom = resolve; });
        return response;
      }
      return fetch(path, options);
    };
  }, {originalKey, original});
  await page.clock.install();
  page.setDefaultTimeout(5000);
  page.on("pageerror", error => errors.push(error.message));
  await page.route(url => url.pathname === `/${slug}/`, async route => {
    const current = landing;
    if (!route.request().isNavigationRequest()) {
      landings++;
      if (waitForLanding) await heldLanding.promise;
    }
    if (landingStatus !== 200) return route.fulfill({status: landingStatus, json: {}});
    const response = await route.fetch();
    let body = await response.text();
    assert.ok(body.includes(`content="${identity}" data-scope="${scope}"`));
    const capability = ` data-room-continuity="${current.continuity}" data-room-epoch="${current.epoch}"` +
      ` data-room-generation="${current.generation}" data-room-phase="${current.phase}"` +
      (current.previous ? ` data-room-previous-generation="${current.previous}"` : "");
    body = body.replace('id="team"', `id="team"${capability}`)
      .replace(/ data-team-irc="[0-9a-f]{32}" data-team-irc-automatic/, current.phase === "ready" ?
        ` data-team-irc="${current.generation}" data-team-irc-automatic` : "");
    if (current.epoch !== 1 || current.phase !== "ready") {
      body = body.replace(`content="${identity}" data-scope="${scope}"`, `content="${"8".repeat(64)}" data-scope="${scope}"`);
    }
    await route.fulfill({response, body}).catch(() => {});
  });
  const turn = "1".repeat(32);
  const history = {threadId: "2".repeat(32), status: "idle", entries: [
    {itemId: `${turn}/0`, kind: "agentMessage", text: "Independent conversation", turnId: turn, turnStatus: "completed"},
  ], hasOlder: false, olderCursor: null};
  await page.route("**/thread/page", route => {
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], scope);
    return route.fulfill(historyStatus !== 200 ? {status: historyStatus, json: {}} :
      {json: history, headers: {"X-Workspace-Send-Frontier": "f".repeat(64)}});
  });
  await page.route("**/team-thread?member=implementer0**", route => route.fulfill({json: {
    member: "implementer0", transcript: {...history, threadId: "a".repeat(64), status: "unknown", entries: [
      {...history.entries[0], text: "Independent Member conversation"},
    ]},
  }}));
  await page.route("**/team-stats?member=implementer0", route => route.fulfill({json: {
    threadId: "a".repeat(64), currentState: "idle", observedAtMs: Date.now(),
  }}));
  await page.route("**/activity", route => route.fulfill({json: {threadId: history.threadId, currentState: "idle", observedAtMs: Date.now()}}));
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/communication", route => route.fulfill({json: {candidates: [], grants: [], messages: []}}));
  await page.route("**/message", route => {
    messagePosts.push(route.request().postDataJSON());
    return route.fulfill({status: 503, json: {error: "Unconfirmed"}});
  });
  await page.route(url => url.pathname.startsWith(`/uploads/s-${slug}`), async route => {
    const request = route.request(), method = request.method(), name = new URL(request.url()).pathname.split("/").at(-1);
    assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
    if (method === "GET") {
      return route.fulfill({json: uploads.get(name) || {files: [...uploads.values()], limits: {
        chunkBytes: 1024, fileBytes: 1024, promptBytes: 4096, files: 4,
      }}});
    }
    writes.push(method);
    if (method === "POST" && !uploads.has(name)) {
      const {name, size, clientId} = request.postDataJSON();
      const id = `00000000-0000-4000-8000-00000000000${uploads.size + 1}`;
      const record = {id, name, size, clientId, offset: 0, state: "uploading"};
      uploads.set(id, record);
      return route.fulfill({status: 201, json: record});
    }
    const record = uploads.get(name);
    assert.ok(record);
    if (method === "PATCH") {
      if (record.name === "local.txt") {
        heldUploadArrived = true;
        await localFile.promise;
      }
      record.offset = record.size;
    } else {
      assert.equal(method, "POST");
      record.state = "ready";
    }
    return route.fulfill({json: record}).catch(() => {});
  });
  await page.route("**/team", async route => {
    const request = route.request(), input = request.postDataJSON();
    assert.equal(request.headers()["x-workspace-team-scope"], teamScope);
    assert.equal(input.address, "lead");
    assert.ok(["irc-read", "irc-status"].includes(input.action));
    const epoch = [1, 2, 3].find(value => generation(value) === input.irc.generation);
    signedReads.push({epoch, ...input});
    if (epoch !== live || failRoom) return route.fulfill({status: 409, json: {}});
    const headers = {...request.headers(), "X-Fixture-IRC-Sequence": String(sequence), "X-Fixture-IRC-Epoch": String(epoch)};
    if (epoch === 2 && input.action === "irc-read" && waitForNewest) {
      const response = await route.fetch({headers});
      assert.equal(response.status(), 200);
      newestHeld = true;
      await heldNewest.promise;
      return route.fulfill({response}).catch(() => {});
    }
    return route.continue({headers});
  });
  const event = name => page.evaluate(name => window.dispatchEvent(new Event(name)), name);
  const refresh = async () => { await page.clock.fastForward(350); await event("online"); };
  const returnToTab = async () => { await event("pagehide"); await event("pageshow"); };
  const gap = page.locator("#protected-transcript-source");
  const draft = page.locator("#message-form textarea");
  const files = page.locator("#message-uploads .codex-attachment");
  const filter = name => page.locator("#transcript-filters").getByRole("tab", {name, exact: true});
  const readEpoch = epoch => signedReads.filter(read => read.epoch === epoch && read.action === "irc-read");
  const older = page.locator("#load-older"), transcript = page.locator("#transcript");
  const oldRows = page.locator(stream(1));
  // Match the exact sequence. Row 14 followed by a clock starting with
  // zero can also contain "Shared content 140" in its combined text.
  const lateRow = page.locator(`[data-transcript-entry-key="team-irc:${"1".repeat(32)}:140:1"]`);
  const anchorState = () => page.evaluate(() => {
    const node = document.getElementById("transcript"), row = window.oldRoomAnchor;
    const top = node.getBoundingClientRect().top;
    const first = [...node.querySelectorAll(".message")].find(candidate => candidate.getBoundingClientRect().bottom > top);
    return {connected: row.isConnected, key: row.dataset.transcriptEntryKey, first: first === row,
      offset: Math.round(row.getBoundingClientRect().top - top)};
  });
  try {
    await page.goto(`${baseURL}/${slug}/#codex`);
    await expect(page.getByText("Independent conversation", {exact: true})).toBeVisible();
    await filter("All").click();
    await expect(page.locator(stream(1))).toHaveCount(10);
    // Existing sync can read signed Room on its regular idle pass without
    // adding an independent landing poll.
    await refresh();
    await expect.poll(() => readEpoch(1).length).toBeGreaterThanOrEqual(2);
    assert.equal(landings, 0);

    const input = page.locator('#message-form input[type="file"]');
    const file = name => ({name, mimeType: "text/plain", buffer: Buffer.from("Local fixture bytes")});
    await expect(page.getByRole("button", {name: "Add attachments"})).toBeEnabled();
    await input.setInputFiles(file("ready.txt"));
    await expect(files.filter({hasText: "ready.txt"})).toContainText("Ready");
    await input.setInputFiles(file("local.txt"));
    await expect.poll(() => heldUploadArrived).toBe(true);
    await expect(files.filter({hasText: "local.txt"})).toHaveCount(1);
    await draft.fill("Keep the original draft and files");
    const storage = () => page.evaluate(({originalKey, fileKey}) => [sessionStorage.getItem(originalKey), localStorage.getItem(fileKey)],
      {originalKey, fileKey});
    const before = await storage(), writesBefore = writes.slice();
    assert.equal(before[0], original);
    assert.match(before[1], /ready\.txt.*local\.txt/);
    await page.evaluate(() => {
      const write = Storage.prototype.setItem;
      Storage.prototype.setItem = function(key, value) {
        if (window.failDraftStorage && key.startsWith("workspace-portal.protected-uploads.")) {
          throw new DOMException("fixture quota", "QuotaExceededError");
        }
        return write.call(this, key, value);
      };
      window.failDraftStorage = true;
    });

    await filter("Team").click();
    await expect(oldRows).toHaveCount(10);
    for (let count = 20; count <= 120; count += 10) {
      await older.click();
      await expect(oldRows).toHaveCount(count);
    }
    console.log("Room retention fixture loaded 120 signed rows");
    const row = oldRows.nth(6); // The former 100-row limit removed this row.
    const scroll = await row.evaluate(node => {
      window.oldRoomAnchor = node;
      const transcript = document.getElementById("transcript");
      return Math.round(node.getBoundingClientRect().top - transcript.getBoundingClientRect().top + 8);
    });
    await transcript.hover({position: {x: 24, y: 30}});
    await page.mouse.wheel(0, scroll);
    await expect.poll(async () => (await anchorState()).offset).toBe(-8);
    const anchor = await anchorState();
    assert.equal(anchor.first, true);
    console.log("Room retention fixture established its first visible row with a wheel gesture");
    const assertParked = async () => {
      assert.deepEqual(await anchorState(), anchor);
      await expect(oldRows).toHaveCount(120);
      await expect(row).toHaveAttribute("inert", "");
      assert.equal(await row.locator("button").evaluate(button => {
        button.focus({preventScroll: true});
        return document.activeElement === button;
      }), false);
      await expect(older).toBeHidden();
      const count = signedReads.length;
      await older.evaluate(button => button.click());
      assert.equal(signedReads.length, count);
    };

    // Stay on the same visible tab through a real browser offline event.
    // The previously signed page settles before any fresh proof is possible.
    await page.evaluate(() => { window.deliverLateRoom = true; });
    sequence = 140;
    await refresh();
    await expect.poll(() => page.evaluate(() => Boolean(window.releaseLateRoom))).toBe(true);
    console.log("Room retention fixture held the old signed callback before going offline");
    const beforeOffline = {landings, reads: signedReads.length};
    await page.context().setOffline(true);
    assert.equal(await page.evaluate(() => navigator.onLine), false);
    await page.evaluate(() => new Promise(resolve => {
      window.releaseLateRoom();
      const {port1, port2} = new MessageChannel();
      port1.onmessage = () => { port1.close(); port2.close(); resolve(); };
      port2.postMessage(null);
    }));
    await expect(lateRow).toHaveCount(0);
    await assertParked();
    assert.deepEqual({landings, reads: signedReads.length}, beforeOffline);

    // The ordinary online cycle must get an independent landing first.
    historyStatus = 503;
    landing = fixture(2, "joining");
    live = 2;
    sequence = 40;
    waitForLanding = true;
    const beforeReturn = landings;
    await page.context().setOffline(false);
    await expect(gap).toHaveText("The team room is unavailable.");
    await expect.poll(() => landings).toBeGreaterThan(beforeReturn);
    await assertParked();
    assert.equal(readEpoch(2).length, 0);
    waitForLanding = false;
    heldLanding.resolve();
    landing = fixture(2, "ready");
    waitForNewest = true;
    await refresh();
    await expect.poll(() => newestHeld).toBe(true);
    await assertParked();
    await expect(lateRow).toHaveCount(0);
    waitForNewest = false;
    heldNewest.resolve();
    await expect(page.locator(stream(2))).toHaveCount(10);
    await expect(oldRows).toHaveCount(120);
    assert.deepEqual(await anchorState(), anchor);
    await expect(row).toHaveAttribute("inert", "");
    await expect(gap).toContainText("missing between connections");
    assert.equal(readEpoch(2)[0].irc.before, 0);
    assert.notEqual(readEpoch(2)[0].irc.route, readEpoch(1)[0].irc.route);
    assert.match(anchor.key, /:1$/);
    await expect(page.locator(stream(2)).first()).toHaveAttribute("data-transcript-entry-key", /:2$/);
    historyStatus = 200;
    await refresh();
    await expect(older).toBeEnabled();
    const oldReads = readEpoch(1).length;
    await older.click();
    await expect(page.locator(stream(2))).toHaveCount(20);
    assert.equal(readEpoch(2).at(-1).irc.before, 31);
    assert.equal(readEpoch(1).length, oldReads);
    assert.deepEqual(await anchorState(), anchor);
    await filter("All").click();
    await expect(draft).toHaveValue("Keep the original draft and files");
    assert.deepEqual(await storage(), before);
    assert.deepEqual(writes, writesBefore);
    assert.equal(messagePosts.filter(body => !body.retry).length, 0);
    await expect(page.locator('meta[name="protected-conversation-binding"]')).toHaveAttribute("content", identity);
    await expect(page.locator("#team")).toHaveAttribute("data-room-epoch", "1");

    // A second loss drives existing sync without waiting for visibility.
    failRoom = true;
    landing = fixture(2, "closing");
    await refresh();
    await expect(gap).toHaveText("The team room is unavailable.");
    await expect(oldRows).toHaveCount(120);
    await expect(page.locator(stream(2)).first()).toHaveAttribute("inert", "");
    landing = fixture(3, "ready");
    live = 3;
    failRoom = false;
    await refresh();
    await expect(page.locator(stream(3))).toHaveCount(10);
    assert.equal(readEpoch(3)[0].irc.before, 0);
    await expect(page.locator(stream(2))).toHaveCount(20);
    await expect(oldRows).toHaveCount(120);
    await expect(draft).toHaveValue("Keep the original draft and files");
    const healthy = landings;
    await refresh();
    assert.equal(landings, healthy);
    assert.deepEqual(await storage(), before);

    const allRoomRows = page.locator('[data-transcript-entry-key^="team-irc:"]');
    // History transport loss checks the shared landing without a Room return.
    // A transient landing holds History while Room keeps its current cursor.
    await filter("Team").click();
    assert.deepEqual(await anchorState(), anchor);
    historyStatus = 502;
    landingStatus = 503;
    const beforeTransient = landings;
    await refresh();
    await expect.poll(() => landings).toBeGreaterThan(beforeTransient);
    await expect(oldRows).toHaveCount(120);
    await expect(older).toBeVisible();
    await expect(older).toBeDisabled();
    assert.deepEqual(await anchorState(), anchor);

    // The same shared landing now expressly denies access. Neither an
    // independent Room reproof nor a visibility event preceded that denial.
    landingStatus = 403;
    const beforeDenial = landings;
    await refresh();
    await expect.poll(() => landings).toBeGreaterThan(beforeDenial);
    await expect(allRoomRows).toHaveCount(0);
    await expect(older).toBeHidden();
    assert.equal((await anchorState()).connected, false);
    await expect(draft).toHaveValue("Keep the original draft and files");
    console.log("Shared landing denial dropped both Room windows after a transient History transport hold");
    historyStatus = landingStatus = 200;
    await filter("All").click();
    await refresh();
    await expect(page.locator(stream(3))).toHaveCount(10);

    // A denial on the independent Room proof leaves authorized History.
    landingStatus = 403;
    await returnToTab();
    await expect(allRoomRows).toHaveCount(0);
    await expect(page.getByText("Independent conversation", {exact: true})).toBeVisible();
    await expect(draft).toHaveValue("Keep the original draft and files");
    landingStatus = 200;
    await refresh();
    await expect(page.locator(stream(3))).toHaveCount(10);

    // A crossed predecessor or a skipped epoch never opens a signed read.
    for (const invalid of [{...fixture(4, "ready"), previous: generation(1)},
      {...fixture(4, "ready"), epoch: 5, previous: generation(3)}]) {
      landing = invalid;
      const readCount = signedReads.length;
      await returnToTab();
      await expect(allRoomRows).toHaveCount(0);
      assert.equal(signedReads.length, readCount);
      landing = fixture(3, "ready");
      await refresh();
      await expect(page.locator(stream(3))).toHaveCount(10);
    }

    // Proof is seat-local, while the original editor is still the same DOM.
    const picker = page.locator("#codex-member");
    await picker.selectOption("implementer0");
    await expect(page.getByText("Independent Member conversation", {exact: true})).toBeVisible();
    await expect(page.locator(stream(3))).toHaveCount(10);
    await picker.selectOption("lead");
    await expect(draft).toHaveValue("Keep the original draft and files");
    await refresh();
    await expect(page.locator(stream(3))).toHaveCount(10);

    assert.equal(messagePosts.filter(body => !body.retry).length, 0);
    assert.deepEqual(errors, []);
  } finally {
    await page.evaluate(() => window.releaseLateRoom?.());
    await page.context().setOffline(false);
    localFile.resolve();
    heldLanding.resolve();
    heldNewest.resolve();
  }
  // In a fresh synthetic document the capable epoch is present even though
  // the original active Room attributes are absent.
  landing = fixture(2, "closing");
  await page.reload();
  const mounted = page.locator("#team");
  await expect(mounted).toHaveAttribute("data-room-phase", "closing");
  await expect(mounted).not.toHaveAttribute("data-team-irc-automatic", "");
  await expect(page.getByText("Independent conversation", {exact: true})).toBeVisible();
  const readsBeforeClosed = signedReads.length;
  await filter("All").click();
  await expect(gap).toHaveText("The team room is unavailable.");
  assert.equal(signedReads.length, readsBeforeClosed);
  landing = fixture(3, "ready");
  await refresh();
  await expect(page.locator(stream(3))).toHaveCount(10);
  assert.equal(signedReads.slice(readsBeforeClosed).find(read => read.action === "irc-read").irc.before, 0);
  landing = fixture(3, "withdrawn");
  const beforeWithdrawal = landings;
  await returnToTab();
  await expect.poll(() => landings).toBeGreaterThan(beforeWithdrawal);
  await expect(page.locator(stream(3))).toHaveCount(0);
  const withdrawals = landings;
  await refresh();
  assert.equal(landings, withdrawals);
  assert.deepEqual(errors, []);
  console.log("Mounted P43 Room reconnect preserved draft and original unknown through two signed epochs");
}

async function checkProtectedTabRetention(page, baseURL, slug, scenario) {
  const memberReturn = scenario === "tabs-member-return-hold";
  const coldHistoryHold = scenario === "tabs-history-hold" || memberReturn;
  const seatReturn = scenario === "tabs-seat-return";
  const earlierHold = scenario === "tabs-earlier-history-hold";
  let earlier = false;
  const turn = "1".repeat(32), threadId = "2".repeat(32), frontier = "f".repeat(64);
  const scope = "e".repeat(64), teamScope = "b".repeat(64), generation = "c".repeat(32);
  const entries = Array.from({length: 55}, (_, index) => ({
    itemId: `${turn}/${index}`, kind: "agentMessage", text: `Synthetic message ${index}`,
    turnId: turn, turnStatus: "completed",
  }));
  const history = {threadId, entries, status: "idle", hasOlder: false, olderCursor: null};
  const errors = [], irc = [];
  const arrivals = [];
  if (seatReturn) page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (path.endsWith("/thread/page")) arrivals.push("history");
    if (path.endsWith("/activity") || path.endsWith("/queue")) arrivals.push("enrichment");
  });
  let reads = 0, sessionReads = 0, roomSequence = 40, roomMode = "", deny = false, sessionMode = "rows", pending;
  let historyHeld = coldHistoryHold;
  let roomRaces = 0, genericRoomRefusals = 0, authorizationLost = false, wrongRoomBoundary = false;
  let afterRoomRace, holdRoomRead;
  let leadLanding = "", landingReads = 0, memberReads = 0, pendingMember, pendingQueue;
  const memberOlder = [];
  let memberCursor = null, memberAppend = false, memberTail = false;
  let navigationDenied = false, heldLeadLanding;
  if (earlierHold) await page.route("**/details?section=repository-count", async route => {
    if (!navigationDenied) return route.continue();
    if (heldLeadLanding) await heldLeadLanding.ready.promise;
    return route.fulfill({status: 403, json: {error: "Denied"}});
  });
  page.setDefaultTimeout(5000);
  await page.clock.install();
  page.on("pageerror", error => errors.push(error.message));
  await page.route(earlierHold ? "**/thread/page*" : "**/thread/page", async route => {
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], scope);
    ++reads;
    if (earlierHold) {
      assert.equal(route.request().headers()["x-workspace-history-accept"], "earlier-v1");
      const cursor = new URL(route.request().url()).searchParams.get("cursor");
      if (cursor) {
        assert.equal(cursor, "earlier-room-control");
        earlier = false;
        historyHeld = true;
      }
    }
    const held = pending;
    if (held) await held.promise;
    await route.fulfill(deny === "retired" ? {status: 404, json: {code: "conversation_scope_retired"}} :
      deny ? {status: 403, json: {error: "Denied"}} :
      historyHeld ? {status: 503, json: {error: "Unavailable"}} :
      earlier ? {json: {...history, entries: [{...entries[0], text: "Earlier masked message"}], status: "unknown", hasOlder: true,
        olderCursor: "earlier-room-control"}, headers: {"X-Workspace-History-Projection": "earlier-v1",
        "X-Workspace-History-Earlier-Bound": "7".repeat(64)}} :
      {json: history, headers: {"X-Workspace-Send-Frontier": frontier,
        ...(earlierHold ? {"X-Workspace-History-Projection": "strict-v1"} : {})}}).catch(() => {});
  });
  await page.route("**/activity", route => route.fulfill({json: {threadId, currentState: "idle", observedAtMs: Date.now()}}));
  await page.route("**/queue", async route => {
    if (pendingQueue) await pendingQueue.promise;
    return route.fulfill({json: seatReturn ?
      [{id: "c".repeat(64), text: "Lead queue item", editable: true}] : []}).catch(() => {});
  });
  if (memberReturn || seatReturn || earlierHold) {
    const memberScope = "a".repeat(64), owner = "b".repeat(64);
    await page.route(url => url.pathname === `/${slug}/`, async route => {
      if (route.request().isNavigationRequest()) return route.continue();
      assert.equal(route.request().method(), "GET");
      const search = new URL(route.request().url()).search;
      if (seatReturn && search === "?member=implementer0") return route.continue();
      assert.equal(search, "");
      landingReads++;
      if (leadLanding === "denied") return route.fulfill({status: 404, json: {}});
      const response = await route.fetch();
      const source = await response.text();
      const binding = `name="protected-conversation-binding" content="${owner}" data-scope="${scope}"`;
      assert.ok(source.includes(binding), "fresh landing has the actual continuity and current lead scope");
      const held = heldLeadLanding;
      if (held) {
        assert.match(source, /data-protected-lead-attach/);
        held.ready.resolve();
        await held.release.promise;
      }
      await route.fulfill({response, body: leadLanding === "crossed" ?
        source.replace(binding, binding.replace(owner, "9".repeat(64))) :
        leadLanding === "roster" ? source.replace(/data-protected-roster="[^"]+"/, 'data-protected-roster="changed"') :
        leadLanding === "closing" ? source.replace('<section id="team"', '<section id="team" data-team-irc-closing') : source});
    });
    await page.route("**/team-thread?member=implementer0**", async route => {
      assert.equal(route.request().headers()["x-workspace-conversation-scope"], memberScope);
      const cursor = new URL(route.request().url()).searchParams.get("cursor");
      if (cursor) {
        assert.equal(cursor, memberCursor);
        memberOlder.push(cursor);
        if (cursor === "reading-expired") {
          memberCursor = null;
          return route.fulfill({status: 409, json: {code: "transcript_cursor_expired"}});
        }
        return route.fulfill({response: await route.fetch({url: `${baseURL}/fixture/seat-reading?cursor=${cursor}`})});
      }
      const request = pendingMember;
      memberReads++;
      const status = await request?.promise;
      if (status) return route.fulfill({status, json: {}}).catch(() => {});
      if (memberTail) return route.fulfill({response: await route.fetch({url: `${baseURL}/fixture/seat-reading?cursor=reading-over`})});
      const selected = seatReturn ? entries.map((entry, index) => ({...entry, text: `Member message ${index}`})) :
        entries.slice(0, 1);
      if (memberAppend) selected.push({...selected.at(-1), itemId: `${turn}/55`, text: "Fresh member append"});
      return route.fulfill({json: {member: "implementer0", transcript: {
          ...history, threadId: memberScope, status: "unknown", entries: selected,
          hasOlder: memberCursor !== null, olderCursor: memberCursor,
      }}}).catch(() => {});
    });
    await page.route("**/team-stats?member=implementer0", route => route.fulfill({json: {
      threadId: memberScope, currentState: "idle", observedAtMs: Date.now(),
    }}));
  }
  await page.route("**/team", async route => {
    const request = route.request();
    const input = request.postDataJSON();
    assert.equal(request.headers()["x-workspace-team-scope"], teamScope);
    assert.equal(input.address, "lead");
    assert.equal(input.irc.generation, generation);
    assert.notEqual(input.irc.route, "private");
    irc.push(input);
    if (input.action === "irc-read" && authorizationLost) {
      return route.fulfill({status: 403, json: {error: "Denied"}});
    }
    if (input.action === "irc-read" && genericRoomRefusals > 0) {
      genericRoomRefusals--;
      return route.continue({headers: {...request.headers(), "X-Fixture-IRC-Sequence": String(roomSequence),
        "X-Fixture-IRC-Mode": "denied"}});
    }
    const mode = roomMode;
    if (input.action === "irc-read" && roomRaces > 0) {
      roomRaces--;
      roomSequence++;
      if (afterRoomRace) { roomMode = afterRoomRace; afterRoomRace = null; }
    }
    const headers = {...request.headers(), "X-Fixture-IRC-Sequence": String(roomSequence), "X-Fixture-IRC-Mode": mode};
    if (input.action === "irc-read" && wrongRoomBoundary) {
      const response = await route.fetch({headers});
      return route.fulfill({response, json: {...await response.json(), boundary: "0".repeat(64)}});
    }
    if (input.action === "irc-read" && mode === "journal") {
      const response = await route.fetch({headers});
      if (!response.ok()) return route.fulfill({response});
      const result = await response.json();
      const rows = result.rows.map(row => row.seq <= 35 ? row :
        {...row, stream: "7".repeat(32), sequence: row.seq - 35});
      if (input.irc.before === 21) rows[0] = {kind: "history_ready", seq: rows[0].seq, gap: true};
      return route.fulfill({response, json: {...result, rows, journalOrder: true, streamReset: !input.irc.before}});
    }
    if (input.action === "irc-read" && holdRoomRead) {
      const held = holdRoomRead;
      holdRoomRead = null;
      const response = await route.fetch({headers});
      held.ready.resolve(await response.json());
      await held.release.promise;
      await route.fulfill({response}).catch(() => {});
      return;
    }
    return route.continue({headers});
  });
  await page.route("**/communication", route => {
    assert.equal(route.request().method(), "GET");
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], "fixture-contact-scope");
    ++sessionReads;
    if (sessionMode === "refused") return route.fulfill({status: 403, json: {error: "Denied"}});
    if (sessionMode === "transient") return route.fulfill({status: 503, json: {error: "Unavailable"}});
    return route.fulfill({json: {candidates: [], grants: [], messages: sessionMode === "rows" ? [{
      id: "fixture-session-message", from: {backend: "snajpagent", session: {slug}}, to: {slug: "synthetic-peer"},
      status: "delivered", text: "Retained session message",
    }] : []}});
  });
  await page.goto(`${baseURL}/${slug}/#codex`);
  await page.evaluate(() => {
    window.sessionUpdates = 0;
    document.addEventListener("session-communication-updated", () => { window.sessionUpdates++; });
  });
  const filters = page.locator("#transcript-filters [role=tab]");
  await expect(filters).toHaveText(["All", "Messages", "Team", "Sessions", "Activity"]);
  const filter = name => filters.filter({hasText: new RegExp(`^${name}$`)});
  const rows = page.locator("#transcript-entries .message");
  const sourceNotice = page.locator("#protected-transcript-source");
  const draft = page.locator("#message-form textarea");
  const send = page.locator("#message-send");
  const roomMessages = rows.and(page.locator('[data-transcript-entry-key^="team-irc:"]'));
  const roomResponse = async (before, status, trigger) => {
    const response = page.waitForResponse(response => response.url().endsWith("/team") && response.status() === status &&
      response.request().postDataJSON().action === "irc-read" && response.request().postDataJSON().irc.before === before);
    await trigger();
    return response;
  };
  const roomRead = async (before, trigger) => {
    const received = await roomResponse(before, 200, trigger);
    const input = received.request().postDataJSON().irc;
    assert.match(input.route, /^[0-9a-f]{64}$/);
    assert.match(input.boundary, /^[0-9a-f]{64}$/);
    assert.equal((await received.json()).boundary, input.boundary);
    return input;
  };
  const refreshRoom = async () => {
    await page.clock.fastForward(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
  };
  if (seatReturn) {
    const picker = page.locator("#codex-member"), log = page.locator("#transcript-entries");
    const transcript = page.locator("#transcript");
    const queued = page.getByText("Lead queue item", {exact: true});
    const lead = page.getByText("Synthetic message 4", {exact: true});
    const peer = page.getByText("Member message 4", {exact: true});
    const readCount = () => ({lead: reads, member: memberReads, landing: landingReads});
    const sends = [];
    page.on("request", request => {
      if (request.method() === "POST" && request.url().endsWith("/message")) sends.push(request);
    });
    await expect(lead).toBeVisible();
    await expect(queued).toBeVisible();
    await filter("All").click();
    await expect(lead).toBeVisible();
    const anchor = () => transcript.evaluate(element => {
      const top = element.getBoundingClientRect().top;
      const row = [...element.querySelectorAll(".message")].find(node => node.getBoundingClientRect().bottom > top);
      return row && {key: row.dataset.transcriptEntryKey, offset: Math.round(row.getBoundingClientRect().top - top)};
    });
    await transcript.evaluate(element => {
      element.dispatchEvent(new WheelEvent("wheel", {deltaY: -120, bubbles: true}));
      element.scrollTop = 90;
      element.dispatchEvent(new Event("scroll"));
    });
    const leadAnchor = await anchor();
    assert(leadAnchor?.key);
    await draft.fill("Keep the lead draft across the seat switch");
    pendingMember = Promise.withResolvers();
    const before = readCount();
    await picker.selectOption("implementer0");
    await expect.poll(() => memberReads).toBe(before.member + 1);
    await expect(rows).toHaveCount(0);
    pendingMember.resolve();
    await expect(peer).toBeVisible();
    await expect(lead).toHaveCount(0);
    await expect(queued).toHaveCount(0);

    pending = Promise.withResolvers();
    pendingQueue = Promise.withResolvers();
    await page.evaluate(anchorKey => {
      window.fixtureFirstSeatFrame = new Promise(resolve => {
        const sample = () => {
          if (new URLSearchParams(location.search).has("member")) return requestAnimationFrame(sample);
          const log = document.getElementById("transcript-entries");
          const anchor = log.querySelector(`[data-transcript-entry-key="${CSS.escape(anchorKey)}"]`);
          resolve({hasAnchor: Boolean(anchor), text: log.textContent, inert: log.inert});
        };
        requestAnimationFrame(sample);
      });
    }, leadAnchor.key);
    await picker.selectOption("lead");
    const firstSeatFrame = await page.evaluate(() => window.fixtureFirstSeatFrame);
    assert.equal(firstSeatFrame.hasAnchor, true, "the first lead frame includes its retained reading row");
    assert.doesNotMatch(firstSeatFrame.text, /Member message|Loading conversation/);
    assert.equal(firstSeatFrame.inert, true);
    await expect.poll(readCount).toEqual({lead: before.lead + 1, member: before.member + 1,
      landing: before.landing + 1});
    await expect(lead).toBeVisible();
    await expect(peer).toHaveCount(0);
    await expect(log).toHaveAttribute("inert", "");
    await expect(queued).toBeVisible();
    await expect(queued.locator("xpath=ancestor::li")).toHaveAttribute("inert", "");
    await expect(filter("All")).toHaveAttribute("aria-selected", "true");
    await expect.poll(anchor).toEqual(leadAnchor);
    await expect(draft).toHaveValue("Keep the lead draft across the seat switch");
    await expect(send).toBeDisabled();

    pendingMember = Promise.withResolvers();
    await picker.selectOption("implementer0");
    await expect.poll(() => memberReads).toBe(before.member + 2);
    await expect(peer).toBeVisible();
    await expect(lead).toHaveCount(0);
    await expect(log).toHaveAttribute("inert", "");
    pending.resolve();
    pendingQueue.resolve();
    await page.evaluate(() => new Promise(requestAnimationFrame));
    await expect(peer).toBeVisible();
    await expect(lead).toHaveCount(0);
    pendingMember.resolve(403);
    await expect(rows).toHaveCount(0);

    await picker.selectOption("lead");
    await expect(lead).toBeVisible();
    pendingMember = Promise.withResolvers();
    await picker.selectOption("implementer0");
    await expect.poll(() => memberReads).toBe(before.member + 3);
    await expect(rows).toHaveCount(0);
    pendingMember.resolve();
    await expect(peer).toBeVisible();
    leadLanding = "roster";
    pending = Promise.withResolvers();
    const beforeRoster = readCount();
    await picker.selectOption("lead");
    await expect.poll(readCount).toEqual({lead: beforeRoster.lead + 1, member: beforeRoster.member,
      landing: beforeRoster.landing + 1});
    await expect(lead).toHaveCount(0);
    pending.resolve();
    await expect(lead).toBeVisible();
    await expect(filter("All")).toHaveAttribute("aria-selected", "true");

    leadLanding = "same";
    await picker.selectOption("implementer0");
    await expect(peer).toBeVisible();
    roomSequence += 5;
    historyHeld = true;
    const roomStart = irc.length;
    const landingStart = landingReads;
    await roomRead(0, () => picker.selectOption("lead"));
    await expect(roomMessages.last()).toContainText(`Shared content ${roomSequence}`);
    await expect(lead).toBeVisible();
    await expect(log).toHaveAttribute("inert", "");
    await expect(send).toBeDisabled();
    assert.equal(landingReads, landingStart + 1);
    assert.deepEqual(irc.slice(roomStart).slice(-2).map(input => input.action), ["irc-status", "irc-read"]);

    leadLanding = "roster";
    historyHeld = false;
    const changedRoomStart = irc.length;
    const refreshed = page.waitForResponse(item => item.url().endsWith("/thread/page") && item.ok());
    await refreshRoom();
    await refreshed;
    await expect(log).not.toHaveAttribute("inert", "");
    await expect(lead).toBeVisible();
    await expect(roomMessages).toHaveCount(0);
    assert.equal(irc.length, changedRoomStart, "changed roster must not reread against the old Room binding");

    await picker.selectOption("implementer0");
    await expect(peer).toBeVisible();
    leadLanding = "same";
    historyHeld = true;
    const heldRoom = holdRoomRead = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
    const sameRoomStart = irc.length;
    const roomReply = roomRead(0, () => picker.selectOption("lead"));
    await heldRoom.ready.promise;
    const retry = page.waitForResponse(item => item.url().endsWith("/thread/page") && item.status() === 503);
    await refreshRoom();
    await retry;
    await expect(log).toHaveAttribute("inert", "");
    heldRoom.release.resolve();
    await roomReply;
    await expect(roomMessages.last()).toContainText(`Shared content ${roomSequence}`);
    assert.deepEqual(irc.slice(sameRoomStart).map(input => input.action), ["irc-status", "irc-read"]);

    await picker.selectOption("implementer0");
    await expect(peer).toBeVisible();
    authorizationLost = true;
    await roomResponse(0, 403, () => picker.selectOption("lead"));
    await expect(roomMessages).toHaveCount(0);
    await expect(sourceNotice).toHaveText("The team room is unavailable.");
    await expect(lead).toBeVisible();
    await expect(log).toHaveAttribute("inert", "");
    await expect(send).toBeDisabled();
    assert.equal(arrivals[0], "history");

    historyHeld = authorizationLost = false;
    pendingMember = undefined;
    const older = page.locator("#load-older");
    const earlierRows = log.locator(`[data-transcript-entry-key*="${"6".repeat(32)}/"]`);
    const moveReadingRow = async row => {
      const target = await row.evaluate(element => {
        const row = element.closest("[data-transcript-entry-key]");
        const viewport = document.getElementById("transcript");
        viewport.dispatchEvent(new WheelEvent("wheel", {bubbles: true, deltaY: -120}));
        viewport.scrollTop += row.getBoundingClientRect().top - viewport.getBoundingClientRect().top + 17;
        viewport.dispatchEvent(new Event("scroll"));
        return row.dataset.transcriptEntryKey;
      });
      await expect.poll(async () => (await anchor())?.key).toBe(target);
      return anchor();
    };
    for (const [variant, count] of [["crowd", 11], ["under", 1], ["over", 1], ["neighbor", 2]]) {
      memberCursor = `reading-${variant}`;
      await picker.selectOption("implementer0");
      await expect(peer).toBeVisible();
      await filter("Messages").click();
      await older.click();
      await expect(earlierRows).toHaveCount(count);
      const rendered = await earlierRows.evaluateAll(rows => rows.reduce(({elements, markup}, row) =>
        ({elements: elements + 1 + row.querySelectorAll("*").length, markup: markup + row.outerHTML.length}),
      {elements: 0, markup: 0}));
      assert.equal(rendered.elements > 4096, variant !== "under");
      assert(rendered.markup < 512 * 1024);
      const reading = await moveReadingRow(variant === "neighbor" ? earlierRows.first() : earlierRows.last());
      const originalReading = await earlierRows.last().elementHandle();
      await picker.selectOption("lead");
      await expect(lead).toBeVisible();
      pendingMember = Promise.withResolvers();
      const beforeReturn = memberReads, beforeOlder = memberOlder.length;
      await page.evaluate(() => {
        window.fixtureMemberFirstFrame = new Promise(resolve => {
          const sample = () => {
            if (!new URLSearchParams(location.search).has("member")) return requestAnimationFrame(sample);
            const viewport = document.getElementById("transcript");
            const top = viewport.getBoundingClientRect().top;
            const row = [...viewport.querySelectorAll(".message")].find(node => node.getBoundingClientRect().bottom > top);
            resolve(row ? {key: row.dataset.transcriptEntryKey, offset: Math.round(row.getBoundingClientRect().top - top)} : null);
          };
          requestAnimationFrame(sample);
        });
      });
      await picker.selectOption("implementer0");
      const firstFrame = await page.evaluate(() => window.fixtureMemberFirstFrame);
      await expect.poll(() => memberReads).toBe(beforeReturn + 1);
      assert.deepEqual(firstFrame, reading, "the first retained member frame keeps its reading row and offset");
      await expect.poll(anchor).toEqual(reading);
      assert(await originalReading.evaluate(row => row.isConnected));
      await expect(log).toHaveAttribute("inert", "");
      await expect(lead).toHaveCount(0);
      await expect(queued).toHaveCount(0);
      await expect(send).toBeDisabled();
      assert.equal(memberOlder.length, beforeOlder);
      const parked = await log.evaluate(list => ({
        nodes: list.children.length, elements: list.querySelectorAll("*").length,
        markup: [...list.children].reduce((size, node) => size + node.outerHTML.length, 0),
      }));
      if (variant === "over" || variant === "neighbor") assert.deepEqual(parked, {nodes: count, ...rendered});
      else assert(parked.nodes <= 100 && parked.elements <= 4096 && parked.markup <= 512 * 1024);
      console.log("Mounted member Older reading placement", {variant, rendered, parked, offset: firstFrame?.offset ?? null});
      if (variant === "crowd") {
        const unavailable = page.waitForResponse(item => item.url().includes("/team-thread?") && item.status() === 503);
        pendingMember.resolve(503);
        await unavailable;
        await expect.poll(anchor).toEqual(reading);
        pendingMember = undefined;
        memberAppend = true;
        await refreshRoom();
        await expect(page.getByText("Fresh member append", {exact: true})).toHaveCount(1);
        await expect(earlierRows).toHaveCount(0);
        assert.equal(memberOlder.length, beforeOlder);
      } else if (variant !== "over") {
        pendingMember.resolve();
        await expect(peer).toBeVisible();
        await expect(earlierRows).toHaveCount(0);
      } else {
        await picker.selectOption("lead");
        await expect(lead).toBeVisible();
        await expect(draft).toHaveValue("Keep the lead draft across the seat switch");
        pendingMember.resolve();
        pendingMember = Promise.withResolvers();
        const beforeRepark = memberReads;
        await picker.selectOption("implementer0");
        await expect.poll(() => memberReads).toBe(beforeRepark + 1);
        await expect.poll(anchor).toEqual(reading);
        await expect(rows).toHaveCount(1);
        assert(await originalReading.evaluate(row => row.isConnected));
        await expect(log).toHaveAttribute("inert", "");
        assert.equal(memberOlder.length, beforeOlder);
        pendingMember.resolve(403);
        await expect(rows).toHaveCount(0);
      }
      await originalReading.dispose();
      pendingMember = undefined;
      await picker.selectOption("lead");
      await expect(lead).toBeVisible();
    }
    memberCursor = "reading-expired";
    await picker.selectOption("implementer0");
    await expect(peer).toBeVisible();
    // Warm rows can be visible before the live page restores its position.
    await expect(log).not.toHaveAttribute("inert", "");
    await expect(older).toBeVisible();
    await expect(older).toBeEnabled();
    const beforeExpiry = await moveReadingRow(peer);
    const expiry = page.waitForResponse(item => item.url().includes("cursor=reading-expired") && item.status() === 409);
    await older.click();
    await expiry;
    await expect(older).toBeHidden();
    await expect(peer).toBeVisible();
    await expect.poll(anchor).toEqual(beforeExpiry);
    assert.deepEqual(memberOlder, ["reading-crowd", "reading-under", "reading-over", "reading-neighbor", "reading-expired"]);
    memberTail = true;
    await refreshRoom();
    await expect(earlierRows).toHaveCount(1);
    const tail = await earlierRows.first().elementHandle();
    await transcript.evaluate(element => {
      element.dispatchEvent(new WheelEvent("wheel", {bubbles: true, deltaY: -120}));
      element.scrollTop = 0;
      element.dispatchEvent(new Event("scroll"));
      element.dispatchEvent(new WheelEvent("wheel", {bubbles: true, deltaY: 120}));
      element.scrollTop = element.scrollHeight;
      element.dispatchEvent(new Event("scroll"));
    });
    await picker.selectOption("lead");
    await expect(lead).toBeVisible();
    pendingMember = Promise.withResolvers();
    const beforeTailRead = memberReads;
    await picker.selectOption("implementer0");
    await expect.poll(() => memberReads).toBe(beforeTailRead + 1);
    await expect(rows).toHaveCount(1);
    assert(await tail.evaluate(row => row.isConnected));
    await expect.poll(() => transcript.evaluate(element =>
      Math.round(element.scrollHeight - element.scrollTop - element.clientHeight))).toBe(0);
    await expect(log).toHaveAttribute("inert", "");
    await expect(send).toBeDisabled();
    pendingMember.resolve(403);
    await expect(rows).toHaveCount(0);
    await tail.dispose();

    // A crossed lead landing invalidates the shared mount even though the
    // next addressed member read can still establish its own authority.
    memberTail = false;
    pendingMember = undefined;
    await picker.selectOption("lead");
    await expect(lead).toBeVisible();
    await expect(draft).toHaveValue("Keep the lead draft across the seat switch");
    await picker.selectOption("implementer0");
    await expect(peer).toBeVisible();
    leadLanding = "crossed";
    pending = Promise.withResolvers();
    const beforeCrossed = readCount();
    await picker.selectOption("lead");
    await expect.poll(readCount).toEqual({lead: beforeCrossed.lead + 1, member: beforeCrossed.member,
      landing: beforeCrossed.landing + 1});
    await expect(rows).toHaveCount(0);
    pendingMember = Promise.withResolvers();
    await picker.selectOption("implementer0");
    const crossedFrame = await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() =>
      resolve(document.querySelectorAll("#transcript-entries .message").length))));
    assert.equal(crossedFrame, 0, "a rejected shared landing must evict the other seat's parked rows");
    await expect.poll(() => memberReads).toBe(beforeCrossed.member + 1);
    await expect(rows).toHaveCount(0);
    await expect(send).toBeDisabled();
    pending.resolve();
    pendingMember.resolve();
    await expect(peer).toBeVisible();
    assert.deepEqual(memberOlder, ["reading-crowd", "reading-under", "reading-over", "reading-neighbor", "reading-expired"]);
    assert.deepEqual(sends, []);
    assert.deepEqual(errors, []);
    console.log("Mounted one-read seat return, crossed late History and denial eviction passed");
    return;
  }
  if (earlierHold) {
    const picker = page.locator("#codex-member");
    const transcript = page.locator("#transcript");
    const position = () => page.evaluate(() => history.state?.conversationReadingPosition ?? null);
    const older = page.locator("#load-older");
    const prefix = rows.filter({hasText: "Earlier masked message"});
    const handoff = page.getByRole("button", {name: "Open Handoff"});
    const closing = page.locator("#protected-room-closing");
    const failure = "Couldn’t load the latest messages. Messages you don’t see here may already have been delivered.";
    const closingText = "The team room is closing.";
    const sends = [];
    await page.evaluate(() => {
      window.copies = 0;
      Object.defineProperty(navigator, "clipboard", {value: {writeText() { window.copies++; }}});
    });
    page.on("request", request => {
      if (request.method() === "POST" && request.url().endsWith("/message")) sends.push(request);
    });
    await expect(rows).toHaveCount(entries.length);
    await filter("Messages").click();
    await transcript.evaluate(node => {
      node.dispatchEvent(new WheelEvent("wheel", {bubbles: true, deltaY: -120}));
      node.scrollTop = 90;
      node.dispatchEvent(new Event("scroll"));
    });
    await page.clock.fastForward(250);
    await expect.poll(position).toMatchObject({projection: "strict-v1"});
    await draft.fill("Keep the draft after losing the earlier proof");

    earlier = true;
    await refreshRoom();
    await expect(sourceNotice).toContainText("Only earlier messages are shown.");
    await expect(handoff).toBeVisible();
    await expect(closing).toBeHidden();
    await expect(rows).toHaveCount(1);
    await expect(prefix).toBeVisible();
    await expect(send).toBeDisabled();
    assert.equal(await position(), null);
    await page.clock.fastForward(200);
    assert.equal(await position(), null, "Earlier must not write a current reading-position checkpoint");
    const beforeHandoff = {reads, landingReads, rooms: irc.length};
    await handoff.click();
    await expect(page).toHaveURL(/#handoff$/);
    await expect(page.locator("#session-tab-handoff")).toBeFocused();
    await expect(page.locator("#handoff [data-protected-lead-attach]")).toContainText("Attach to the lead");
    await expect(prefix).toHaveCount(0);
    assert.deepEqual({reads, landingReads, rooms: irc.length}, beforeHandoff);
    assert.equal(await page.evaluate(() => window.copies), 0);
    await page.goBack();
    await expect(prefix).toBeVisible();
    await expect(draft).toHaveValue("Keep the draft after losing the earlier proof");

    await picker.selectOption("implementer0");
    await expect(handoff).toBeHidden();
    await expect(rows).toHaveText(["Synthetic message 0"]);
    pending = Promise.withResolvers();
    const beforeReturn = reads;
    await picker.selectOption("lead");
    await expect.poll(() => reads).toBe(beforeReturn + 1);
    await expect(rows).toHaveCount(0);
    await expect(older).toBeHidden();
    await expect(send).toBeDisabled();
    await expect(draft).toHaveValue("Keep the draft after losing the earlier proof");
    pending.resolve();
    pending = undefined;
    await expect(prefix).toBeVisible();
    await expect(older).toBeEnabled();

    const refused = page.waitForResponse(response => response.url().includes("cursor=earlier-room-control") &&
      response.status() === 503);
    await page.locator("#load-older").click();
    await refused;
    await expect(rows).toHaveCount(0);
    await expect(page.locator("#load-older")).toBeHidden();
    await expect.poll(() => landingReads).toBeGreaterThan(0);
    await roomRead(0, () => filter("Team").click());
    await expect(roomMessages).toHaveCount(10);
    await expect(page.locator("#transcript-entries")).not.toHaveAttribute("inert", "");
    await expect(send).toBeDisabled();
    await expect(draft).toHaveValue("Keep the draft after losing the earlier proof");

    authorizationLost = true;
    await roomResponse(0, 403, refreshRoom);
    await expect(roomMessages).toHaveCount(0);
    await expect(sourceNotice).toHaveText("The team room is unavailable.");
    await filter("Messages").click();
    await expect(rows).toHaveCount(0);
    await expect(handoff).toBeVisible();
    await expect(sourceNotice).toHaveText(failure);
    await expect(page.locator("#protected-history-handoff [role=status]")).toBeHidden();
    historyHeld = false;
    await refreshRoom();
    await expect(rows).toHaveCount(entries.length);
    await expect(sourceNotice).toBeHidden();
    await expect(send).toBeEnabled();
    await expect(handoff).toBeHidden();
    await expect(draft).toHaveValue("Keep the draft after losing the earlier proof");

    earlier = true;
    await page.goto(`${baseURL}/${slug}/?room=closing#codex`);
    await expect(prefix).toBeVisible();
    await filter("All").click();
    await expect(closing).toBeVisible();
    await expect(handoff).toBeVisible();
    await expect(sourceNotice).toContainText("Only earlier messages are shown.");
    await filter("Team").click();
    await expect(handoff).toBeHidden();
    await expect(closing).toBeVisible();
    const beforeMessages = {reads, rooms: irc.length};
    await closing.getByRole("button", {name: "Show Messages"}).click();
    await expect(filter("Messages")).toBeFocused();
    await expect(closing).toBeHidden();
    await expect(sourceNotice).toContainText("Only earlier messages are shown.");
    await expect(sourceNotice).toContainText(closingText);
    assert.deepEqual({reads, rooms: irc.length}, beforeMessages);
    await picker.selectOption("implementer0");
    await expect(sourceNotice).toBeHidden();
    await expect(rows).toHaveText(["Synthetic message 0"]);
    await filter("All").click();
    await expect(closing).toBeVisible();
    await closing.getByRole("button", {name: "Show Messages"}).click();
    await expect(picker).toHaveValue("implementer0");
    earlier = false;
    await picker.selectOption("lead");
    await expect(rows).toHaveCount(entries.length);
    await filter("Team").click();
    await expect(closing).toBeHidden();

    await filter("Messages").click();
    deny = true;
    await refreshRoom();
    await expect(rows).toHaveCount(0);
    await expect(handoff).toBeHidden();
    deny = false;
    historyHeld = true;
    await page.goto(`${baseURL}/${slug}/?no-attach=1#codex`);
    await expect(page.locator("#conversation-connection")).toContainText("Couldn’t load the conversation.");
    await expect(sourceNotice).toHaveText(failure);
    await expect(handoff).toBeHidden();
    await page.goto(`${baseURL}/${slug}/?no-attach=1&room=closing#codex`);
    await expect(rows).toHaveCount(0);
    await expect(sourceNotice).toHaveText(`${failure} ${closingText}`);
    await expect(closing).toBeHidden();
    await expect(handoff).toBeHidden();
    const deniedHistory = page.waitForResponse(response => response.url().endsWith("/thread/page") && response.status() === 403);
    deny = true;
    await refreshRoom();
    await deniedHistory;
    await expect(sourceNotice).not.toContainText(closingText);
    deny = false;

    // Navigation has its own admission. A denied navigation read withdraws the
    // affordance even when the Earlier History read still verifies.
    historyHeld = false;
    earlier = navigationDenied = true;
    const navRefusal = page.waitForResponse(response => response.url().endsWith("/details?section=repository-count") &&
      response.status() === 403);
    await page.goto(`${baseURL}/${slug}/#codex`);
    await navRefusal;
    await expect(prefix).toBeVisible();
    await expect(handoff).toBeHidden();

    navigationDenied = false;
    await page.reload();
    await expect(handoff).toBeVisible();

    // Capture a same-scope lead landing, then deny navigation before
    // delivering those bytes. The independent Earlier read may still paint.
    const repositories = page.locator("#session-tab-repositories .rail-label");
    await expect(repositories).toHaveText("Repositories (0)");
    await picker.selectOption("implementer0");
    await expect(rows).toHaveText(["Synthetic message 0"]);
    await page.clock.setSystemTime(await page.evaluate(() => Date.now() + 16_000));
    const held = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
    heldLeadLanding = held;
    leadLanding = "closing";
    navigationDenied = true;
    try {
      await picker.selectOption("lead");
      await expect(repositories).toHaveText("Repositories (0~)");
      await expect(handoff).toBeHidden();
    } finally {
      heldLeadLanding = null;
      held.release.resolve();
    }
    await expect(prefix).toBeVisible();
    await expect(handoff).toBeHidden();
    await expect(sourceNotice).not.toContainText(closingText);

    // A landing started after the refusal may offer Handoff again.
    navigationDenied = false;
    await picker.selectOption("implementer0");
    await expect(rows).toHaveText(["Synthetic message 0"]);
    await picker.selectOption("lead");
    await expect(prefix).toBeVisible();
    await expect(handoff).toBeVisible();
    await expect(sourceNotice).toContainText(closingText);
    deny = "retired";
    leadLanding = "denied";
    await refreshRoom();
    await expect(page.locator("#handoff [data-protected-lead-attach]")).toHaveCount(0);
    await expect(handoff).toBeHidden();
    await expect(prefix).toHaveCount(0);
    await expect(sourceNotice).toBeHidden();
    assert.equal(sends.length, 0);
    assert.deepEqual(errors, []);
    return;
  }
  if (coldHistoryHold) {
    const notice = page.locator("#conversation-connection");
    const heldHistory = () => page.waitForResponse(response => response.url().endsWith("/thread/page") && response.status() === 503);
    const assertHeldMessages = async () => {
      await expect(filter("Messages")).toHaveAttribute("aria-selected", "true");
      await expect(notice).toContainText("Couldn’t load the conversation.");
      await expect(rows).toHaveCount(0);
      await expect(send).toBeDisabled();
    };
    await assertHeldMessages();
    await roomRead(0, () => filter("Team").click());
    await expect(roomMessages).toHaveCount(10);
    await filter("Messages").click();
    await expect(rows).toHaveCount(0);
    const reloadedHold = heldHistory();
    assert.equal((await page.reload()).status(), 200);
    await reloadedHold;
    await assertHeldMessages();
    await draft.fill("Keep the typed draft during the History hold");
    await expect(send).toBeDisabled();
    await roomRead(0, () => filter("Team").click());
    await expect(roomMessages.last()).toContainText(`Shared content ${roomSequence}`);

    if (memberReturn) {
      const picker = page.locator("#codex-member");
      const pane = page.locator("#codex");
      const binding = page.locator('meta[name="protected-conversation-binding"]');
      await expect(binding).toHaveAttribute("content", "b".repeat(64));
      await expect(binding).toHaveAttribute("data-scope", scope);
      for (const proof of ["denied", "crossed", "same"]) {
        const memberPage = page.waitForResponse(response => response.url().endsWith("team-thread?member=implementer0") &&
          response.status() === 200);
        await roomRead(0, () => picker.selectOption("implementer0"));
        await memberPage;
        await expect(pane).toHaveAttribute("data-protected-member", "");
        await expect(filter("Team")).toHaveAttribute("aria-selected", "true");
        leadLanding = proof;
        const beforeLanding = landingReads, beforeRoom = irc.length;
        roomSequence += 5;
        const held = heldHistory();
        await picker.selectOption("lead");
        await held;
        await expect(pane).not.toHaveAttribute("data-protected-member", "");
        await expect(notice).toContainText("Couldn’t load the conversation.");
        await expect(send).toBeDisabled();
        assert.equal(landingReads, beforeLanding + 1);
        if (proof === "same") {
          await expect.poll(() => irc.slice(beforeRoom).map(input => input.action)).toEqual(["irc-status", "irc-read"]);
          await expect(roomMessages.last()).toContainText(`Shared content ${roomSequence}`);
        } else {
          await expect(rows).toHaveCount(0);
          assert.equal(irc.length, beforeRoom, "unproved fresh lead landing cannot refresh Room after a bare 503");
        }
      }
    }

    // The existing refresh can obtain a fresh Room page even while Newest is held.
    roomSequence = Math.max(45, roomSequence + 1);
    const refreshStart = irc.length;
    const repeatedHold = heldHistory();
    await refreshRoom();
    await repeatedHold;
    await expect.poll(() => irc.slice(refreshStart).map(input => input.action)).toEqual(["irc-status", "irc-read"]);
    await expect(roomMessages.last()).toContainText(`Shared content ${roomSequence}`);
    await expect(notice).toContainText("Couldn’t load the conversation.");
    await expect(send).toBeDisabled();

    authorizationLost = true;
    await roomResponse(0, 403, refreshRoom);
    await expect(rows).toHaveCount(0);
    await expect(sourceNotice).toHaveText("The team room is unavailable.");
    authorizationLost = false;
    await roomRead(0, refreshRoom);
    await expect(roomMessages).toHaveCount(10);

    const lateRoom = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
    holdRoomRead = lateRoom;
    await refreshRoom();
    try {
      assert.equal((await lateRoom.ready.promise).rows.length, 10);
      await page.locator("#team").evaluate(node => { node.dataset.protectedTeam = "a".repeat(64); });
      await expect(rows).toHaveCount(0);
    } finally { lateRoom.release.resolve(); }
    await page.evaluate(() => new Promise(requestAnimationFrame));
    await expect(rows).toHaveCount(0);
    await filter("Messages").click();
    const hiddenRoom = irc.length;
    const hiddenHold = heldHistory();
    await refreshRoom();
    await hiddenHold;
    await assertHeldMessages();
    assert.equal(irc.length, hiddenRoom);
    historyHeld = false;
    await refreshRoom();
    await expect(rows).toHaveCount(entries.length);
    await expect(notice).toBeHidden();
    await expect(draft).toHaveValue("Keep the typed draft during the History hold");
    await expect(send).toBeEnabled();
    assert.deepEqual(errors, []);
    return;
  }
  await expect(rows).toHaveCount(entries.length);
  await draft.fill("Keep the typed draft");
  await expect(send).toBeEnabled();

  const top = await page.evaluate(async () => {
    const transcript = document.getElementById("transcript");
    window.retainedRow = transcript.querySelector(".message");
    // Layout changes can set scrollTop too. Mark this as user scrolling.
    transcript.dispatchEvent(new WheelEvent("wheel", {deltaY: -1}));
    transcript.scrollTop = 90;
    await new Promise(requestAnimationFrame);
    return transcript.scrollTop;
  });
  assert(top > 0);
  const before = reads;
  pending = Promise.withResolvers();
  await page.locator("#session-tab-settings").click();
  await expect(send).toBeDisabled();
  await expect(rows).toHaveCount(entries.length);
  assert.equal(reads, before);
  await page.locator("#session-tab-codex").click();
  await expect.poll(() => reads).toBe(before + 1);
  assert.equal(await page.evaluate(() => window.retainedRow.isConnected), true);
  assert.equal(await page.locator("#transcript").evaluate(node => node.scrollTop), top);
  await expect(draft).toHaveValue("Keep the typed draft");
  await expect(send).toBeDisabled();

  const hide = hidden => page.evaluate(hidden => {
    Object.defineProperty(document, "hidden", {configurable: true, value: hidden});
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
  await hide(true);
  await expect(rows).toHaveCount(entries.length);
  const old = pending;
  pending = Promise.withResolvers();
  await hide(false);
  await expect.poll(() => reads).toBe(before + 2);
  old.resolve();
  await expect(send).toBeDisabled();
  await expect(rows).toHaveCount(entries.length);
  const newest = pending;
  pending = null;
  newest.resolve();
  await expect(send).toBeEnabled();
  assert.equal(await page.evaluate(() => window.retainedRow.isConnected), true);

  const older = page.locator("#load-older");
  const staleRoom = {code: "irc_boundary_stale", error: "Team roster is unavailable."};
  const captureAnchor = async index => roomMessages.nth(index).evaluate(async node => {
    const transcript = document.getElementById("transcript");
    transcript.dispatchEvent(new WheelEvent("wheel", {deltaY: -1}));
    transcript.scrollTop += node.getBoundingClientRect().top - transcript.getBoundingClientRect().top - 12;
    await new Promise(requestAnimationFrame);
    window.roomAnchor = node;
    return node.getBoundingClientRect().top - transcript.getBoundingClientRect().top;
  });
  const assertAnchor = async offset => {
    assert.equal(await page.evaluate(() => window.roomAnchor.isConnected), true);
    const current = await page.evaluate(() => window.roomAnchor.getBoundingClientRect().top -
      document.getElementById("transcript").getBoundingClientRect().top);
    // Chromium rounds the applied scroll offset to CSS pixels.
    assert(Math.abs(current - offset) <= 1, `Room anchor moved from ${offset} to ${current}`);
  };
  const assertRoomLoading = async () => {
    await expect(sourceNotice).toHaveText("Loading room messages…");
    await expect(sourceNotice).not.toHaveClass(/warning/);
    await expect(rows).toHaveCount(0);
  };
  const firstRoom = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
  holdRoomRead = firstRoom;
  const firstRoomRead = roomRead(0, () => filter("Team").click());
  try {
    assert.equal((await firstRoom.ready.promise).rows.length, 10);
    await assertRoomLoading();
  } finally { firstRoom.release.resolve(); }
  const atStart = await firstRoomRead;
  await expect(rows).toHaveCount(10);
  await expect(sourceNotice).toBeHidden();
  await roomRead(31, () => older.click());
  await expect(rows).toHaveCount(20);
  await expect(rows.first()).toContainText("Shared content 21");
  await expect(rows.first().locator("time.message-time")).toHaveAttribute("datetime", new Date(21_000).toISOString());
  const teamOffset = await captureAnchor(3);

  // A non-IRC journal append changes the signed boundary for the same route.
  roomSequence = 41;
  const rotated = await roomRead(0, refreshRoom);
  assert.equal(rotated.route, atStart.route);
  assert.notEqual(rotated.boundary, atStart.boundary);
  await expect(older).toBeEnabled();
  await expect(rows).toHaveCount(20);
  await assertAnchor(teamOffset);
  roomRaces = 1;
  const oneRace = irc.length;
  const staleOlder = page.waitForResponse(response => response.url().endsWith("/team") && response.status() === 409);
  // Load older scrolls with the transcript. A pointer click would first
  // move the viewport away from the anchor under test.
  const loadAtAnchor = () => older.evaluate(button => button.click());
  const olderBound = await roomRead(21, loadAtAnchor);
  assert.deepEqual(await (await staleOlder).json(), staleRoom);
  assert.equal(olderBound.route, rotated.route);
  assert.notEqual(olderBound.boundary, rotated.boundary);
  assert.deepEqual(irc.slice(oneRace).map(input => input.action), ["irc-status", "irc-read", "irc-status", "irc-read"]);
  assert.deepEqual(irc.slice(oneRace).filter(input => input.action === "irc-read").map(input => input.irc.before), [21, 21]);
  await expect(rows).toHaveCount(30);
  await expect(rows.first()).toContainText("Shared content 11");
  await assertAnchor(teamOffset);

  roomRaces = 2;
  const repeatedRace = irc.length;
  assert.deepEqual(await (await roomResponse(11, 409, loadAtAnchor)).json(), staleRoom);
  await expect(older).toBeEnabled();
  assert.deepEqual(irc.slice(repeatedRace).map(input => input.action), ["irc-status", "irc-read", "irc-status", "irc-read"]);
  assert.deepEqual(irc.slice(repeatedRace).filter(input => input.action === "irc-read").map(input => input.irc.before), [11, 11]);
  await expect(rows).toHaveCount(30);
  await assertAnchor(teamOffset);
  await roomRead(11, loadAtAnchor);
  await expect(rows).toHaveCount(40);
  await assertAnchor(teamOffset);

  await roomRead(0, () => filter("All").click());
  await expect(roomMessages).toHaveCount(40);
  const allOffset = await captureAnchor(2);
  roomSequence = 45;
  roomRaces = 1;
  const appended = await roomRead(0, refreshRoom);
  assert.equal(appended.route, atStart.route);
  assert.notEqual(appended.boundary, olderBound.boundary);
  await expect(roomMessages).toHaveCount(46);
  await expect(roomMessages.last()).toContainText("Shared content 46");
  await expect(roomMessages.last().locator("time.message-time")).toHaveAttribute("datetime", new Date(46_000).toISOString());
  await assertAnchor(allOffset);
  roomSequence = 58;
  await roomRead(0, refreshRoom);
  await expect(roomMessages).toHaveCount(56);
  await expect(sourceNotice).toHaveText("Message or tool history is incomplete.");
  await assertAnchor(allOffset);
  // All shares the retained room rows. Team uses the fresh cutoff to fill
  // the missing 47–48 from the actual Older response without duplicates.
  await roomRead(0, () => filter("Team").click());
  await roomRead(49, () => older.click());
  await expect(rows).toHaveCount(58);
  await expect(rows.filter({hasText: "Shared content 47"})).toHaveCount(1);
  await expect(sourceNotice).toBeHidden();
  assert(irc.every(input => input.action === "irc-status" || input.irc.route === atStart.route));
  await filter("Sessions").click();
  await expect(rows).toHaveText(/Retained session message/);
  await expect(sourceNotice).toBeHidden();
  const refreshSessions = async mode => {
    await filter("Messages").click();
    sessionMode = mode;
    const before = sessionReads;
    const updates = await page.evaluate(() => window.sessionUpdates);
    await filter("Sessions").click();
    await expect.poll(() => sessionReads).toBe(before + 1);
    await expect.poll(() => page.evaluate(() => window.sessionUpdates)).toBe(updates + 1);
  };
  await refreshSessions("transient");
  await expect(rows).toHaveText(/Retained session message/);
  await expect(sourceNotice).toBeHidden();
  await refreshSessions("refused");
  await expect(rows).toHaveCount(0);
  await expect(sourceNotice).toHaveText("Couldn’t load session messages.");
  await refreshSessions("transient");
  await expect(sourceNotice).toHaveText("Couldn’t load session messages.");
  await refreshSessions("empty");
  await expect(rows).toHaveCount(0);
  await expect(sourceNotice).toHaveText("No session messages.");
  await refreshSessions("transient");
  await expect(sourceNotice).toHaveText("Couldn’t load session messages.");
  await filter("Messages").click();
  roomMode = "closed";
  await filter("Team").click();
  await expect(sourceNotice).toHaveText("The team room is unavailable.");
  await expect(rows).toHaveCount(0);
  roomMode = "";
  await filter("Messages").click();
  await filter("Team").click();
  await expect(rows).toHaveCount(10);
  await roomRead(49, () => older.click());
  await expect(rows).toHaveCount(20);
  roomMode = "stream-change";
  roomSequence = 59;
  await roomRead(0, refreshRoom);
  await expect(rows).toHaveCount(10);
  await expect(sourceNotice).toHaveText("Message or tool history is incomplete.");
  await roomRead(50, () => older.click());
  await expect(rows).toHaveCount(20);
  roomMode = "reset";
  roomSequence = 60;
  await roomRead(0, refreshRoom);
  await expect(rows).toHaveCount(10);
  await expect(sourceNotice).toHaveText("Message or tool history is incomplete.");
  roomMode = "replacement";
  const replacement = await roomRead(0, () => older.click());
  assert.notEqual(replacement.route, atStart.route);
  await expect(rows).toHaveCount(10);
  await expect(sourceNotice).toBeHidden();
  await roomRead(51, () => older.click());
  await expect(rows).toHaveCount(20);
  const recoveryOffset = await captureAnchor(13);
  // Reproduce joined status followed by the installed generic 409. Hold
  // the fresh signed Newest after a refused Older to check the intermediate UI.
  genericRoomRefusals = 1;
  const recovering = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
  holdRoomRead = recovering;
  const recoveryStart = irc.length;
  const recoveredRead = roomRead(0, loadAtAnchor);
  try {
    assert.equal((await recovering.ready.promise).rows.length, 10);
    assert.deepEqual(irc.slice(recoveryStart).map(input => input.action), ["irc-status", "irc-read", "irc-status", "irc-read"]);
    assert.equal(irc[recoveryStart + 1].irc.route, irc[recoveryStart + 3].irc.route);
    assert.deepEqual(irc.slice(recoveryStart).filter(input => input.action === "irc-read").map(input => input.irc.before), [41, 0]);
    await expect(sourceNotice).toBeHidden();
    await expect(roomMessages).toHaveCount(20);
    await expect(roomMessages.first()).toHaveAttribute("inert", "");
    await expect(older).toBeVisible();
    await expect(older).toBeDisabled();
    await assertAnchor(recoveryOffset);
  } finally { recovering.release.resolve(); }
  await recoveredRead;
  await expect(rows).toHaveCount(10);
  await expect(roomMessages.first()).not.toHaveAttribute("inert", "");
  await expect(older).toBeEnabled();
  await expect(sourceNotice).toBeHidden();

  roomMode = "denied";
  const deniedRead = irc.length;
  const generic = await roomResponse(0, 409, refreshRoom);
  assert.deepEqual(await generic.json(), {error: "Team roster is unavailable."});
  await expect(rows).toHaveCount(0);
  await expect(sourceNotice).toHaveText("The team room is unavailable.");
  assert.deepEqual(irc.slice(deniedRead).map(input => input.action), ["irc-status", "irc-read", "irc-status", "irc-read"]);
  roomMode = "";
  await roomRead(0, refreshRoom);
  await expect(rows).toHaveCount(10);

  authorizationLost = true;
  const lostRead = irc.length;
  await roomResponse(0, 403, refreshRoom);
  await expect(rows).toHaveCount(0);
  await expect(sourceNotice).toHaveText("The team room is unavailable.");
  assert.deepEqual(irc.slice(lostRead).map(input => input.action), ["irc-status", "irc-read"]);
  authorizationLost = false;
  await roomRead(0, refreshRoom);
  await expect(rows).toHaveCount(10);

  wrongRoomBoundary = true;
  const crossedRead = irc.length;
  await roomResponse(0, 200, refreshRoom);
  await expect(rows).toHaveCount(0);
  await expect(sourceNotice).toHaveText("The team room is unavailable.");
  assert.deepEqual(irc.slice(crossedRead).map(input => input.action), ["irc-status", "irc-read"]);
  wrongRoomBoundary = false;
  await roomRead(0, refreshRoom);
  await expect(rows).toHaveCount(10);

  roomRaces = 1;
  afterRoomRace = "replacement";
  const changedRoute = irc.length;
  assert.deepEqual(await (await roomResponse(51, 409, () => older.click())).json(), staleRoom);
  await expect(rows).toHaveCount(0);
  assert.deepEqual(irc.slice(changedRoute).map(input => input.action), ["irc-status", "irc-read", "irc-status"]);
  roomMode = "";
  await roomRead(0, refreshRoom);
  await expect(rows).toHaveCount(10);

  roomRaces = 1;
  const held = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
  holdRoomRead = held;
  const retiredRead = irc.length;
  await older.click();
  try {
    assert.deepEqual(await held.ready.promise, staleRoom);
    await page.locator("#team").evaluate(node => { node.dataset.protectedTeam = "a".repeat(64); });
    await expect(rows).toHaveCount(0);
  } finally { held.release.resolve(); }
  await page.clock.fastForward(300);
  assert.deepEqual(irc.slice(retiredRead).map(input => input.action), ["irc-status", "irc-read"]);
  await expect(rows).toHaveCount(0);
  await expect(sourceNotice).toHaveText("The team room is unavailable.");

  await filter("Messages").click();
  await expect(rows).toHaveCount(entries.length);
  await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent("pagehide", {persisted: true})));
  await expect(rows).toHaveCount(entries.length);
  await expect(send).toBeDisabled();
  deny = true;
  await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent("pageshow", {persisted: true})));
  await expect(rows).toHaveCount(0);
  await expect(send).toBeDisabled();

  // Use a fresh document for the cold two-race case and let the existing
  // visible refresh schedule fetch the signed page without another action.
  deny = false;
  roomSequence = 40;
  await page.reload();
  await expect(page.locator("#team")).toHaveAttribute("data-protected-team", teamScope);
  await expect(rows).toHaveCount(entries.length);
  await sourceNotice.evaluate(node => {
    window.roomWarnings = 0;
    new MutationObserver(() => {
      if (!node.hidden && node.classList.contains("warning")) window.roomWarnings++;
    }).observe(node, {attributes: true, childList: true});
  });
  const coldStart = irc.length;
  roomRaces = 2;
  const firstColdRoom = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
  const secondRoom = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
  holdRoomRead = firstColdRoom;
  const staleColdReads = [];
  const recordColdRead = response => {
    if (response.url().endsWith("/team") && response.status() === 409) staleColdReads.push(response);
  };
  page.on("response", recordColdRead);
  try {
    await filter("Team").click();
    await expect.poll(() => irc.length).toBe(coldStart + 2);
    assert.deepEqual(await firstColdRoom.ready.promise, staleRoom);
    await assertRoomLoading();
    holdRoomRead = secondRoom;
    firstColdRoom.release.resolve();
    await expect.poll(() => irc.length).toBe(coldStart + 4);
    assert.deepEqual(await secondRoom.ready.promise, staleRoom);
    await assertRoomLoading();
    secondRoom.release.resolve();
    await expect.poll(() => staleColdReads.length).toBe(2);
    await staleColdReads[1].finished();
    await page.evaluate(() => new Promise(requestAnimationFrame));
    await assertRoomLoading();
  } finally {
    firstColdRoom.release.resolve();
    secondRoom.release.resolve();
    page.off("response", recordColdRead);
  }
  assert.deepEqual(irc.slice(coldStart).map(input => input.action), ["irc-status", "irc-read", "irc-status", "irc-read"]);
  const ordinaryRoom = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
  holdRoomRead = ordinaryRoom;
  const resumed = roomRead(0, () => {});
  try {
    await page.clock.runFor(65_000);
    await expect.poll(() => irc.length).toBe(coldStart + 6);
    assert.equal((await ordinaryRoom.ready.promise).rows.length, 10);
    await assertRoomLoading();
  } finally { ordinaryRoom.release.resolve(); }
  const resumedRoom = await resumed;
  assert.deepEqual(irc.slice(coldStart).map(input => input.action),
    ["irc-status", "irc-read", "irc-status", "irc-read", "irc-status", "irc-read"]);
  assert.deepEqual(irc.slice(coldStart).filter(input => input.action === "irc-read")
    .map(input => [input.irc.route, input.irc.before]), Array.from({length: 3}, () => [resumedRoom.route, 0]));
  await expect(rows).toHaveCount(10);
  await expect(sourceNotice).toBeHidden();
  assert.equal(await roomMessages.evaluateAll(nodes => new Set(nodes.map(node => node.dataset.transcriptEntryKey)).size), 10);
  assert.equal(await page.evaluate(() => window.roomWarnings), 0);

  // The new connection and the prior one share a single journal.
  // Load an older page, refresh across the join, then meet an actual gap.
  roomMode = "journal";
  await page.reload();
  await expect(rows).toHaveCount(entries.length);
  const journalStart = irc.length;
  await roomRead(0, () => filter("Team").click());
  await expect(rows).toHaveCount(10);
  await expect(sourceNotice).toBeHidden();
  roomRaces = 1;
  await roomRead(31, () => older.click());
  await expect(rows).toHaveCount(20);
  await roomRead(0, refreshRoom);
  await expect(rows).toHaveCount(20);
  await expect(sourceNotice).toBeHidden();
  await roomRead(21, () => older.click());
  await expect(rows).toHaveCount(0);
  await expect(sourceNotice).toHaveText("Message or tool history is incomplete.");
  assert.deepEqual(irc.slice(journalStart).map(input => input.action), Array(5).fill(["irc-status", "irc-read"]).flat());
  assert.deepEqual(irc.slice(journalStart).filter(input => input.action === "irc-read").map(input => input.irc.before),
    [0, 31, 31, 0, 21]);
  assert.deepEqual(errors, []);
  console.log("Mounted section/BFCache/visibility retention and scoped transcript filters passed");
}

async function checkProtectedPeerStatus(page, baseURL, slug) {
  const teamScope = "b".repeat(64), memberScope = "a".repeat(64), turn = "1".repeat(32);
  const leadThread = "2".repeat(32);
  let savesActive = false;
  const errors = [];
  const idleSinceByThread = new Map();
  let leadState = "idle", peerState = "working", heldLead = null, heldActivity = null, peerReads = 0;
  let workerSettings = {provider: "codex-lb", model: "gpt-6.2-sol", reasoningEffort: "xhigh", settingsRevision: "f".repeat(64)};
  let activityReads = 0, failActivity = false, releaseLeadHistory = null;
  page.on("pageerror", error => errors.push(error.message));
  await page.clock.install();
  const state = async (threadId, currentState) => {
    const now = await page.evaluate(() => Date.now());
    if (!idleSinceByThread.has(threadId)) idleSinceByThread.set(threadId, now - 1000);
    return {threadId, currentState, currentTurnId: currentState === "idle" ? "" : turn,
      ...(currentState === "waiting" ? {waitReason: "subagents"} : {}),
      observedAtMs: now, stateSinceMs: currentState === "idle" ? idleSinceByThread.get(threadId) : now - 1000,
      startedAtMs: currentState === "working" ? now - 1000 : 0};
  };
  await page.route("**/thread/page**", async route => {
    await releaseLeadHistory?.promise;
    return route.fulfill({json: {
      threadId: leadThread, status: leadState === "idle" ? "idle" : "active", entries: [], hasOlder: false,
    }});
  });
  await page.route("**/team-thread?**", route => route.fulfill({json: {
    member: "implementer0", transcript: {threadId: memberScope, status: "idle", entries: [], hasOlder: false},
  }}));
  await page.route("**/activity", async route => {
    activityReads++;
    const held = heldActivity;
    if (held) {
      heldActivity = null;
      held.started.resolve();
      await held.release.promise;
    }
    if (failActivity) return route.fulfill({status: 503});
    await route.fulfill({json: await state(leadThread, leadState),
      headers: leadState === "working" ? {"X-Workspace-Stop-Frontier": turn} : {}});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/team-stats?**", async route => {
    const params = new URL(route.request().url()).searchParams;
    if (params.get("member")) {
      assert.equal(params.get("member"), "implementer0");
      assert.equal(route.request().headers()["x-workspace-session-timing"], "1");
      assert.equal(route.request().headers()["x-workspace-conversation-scope"], memberScope);
      return route.fulfill({json: {members: [{address: "implementer0", settings: workerSettings, snapshot: await state(memberScope, savesActive ? "working" : "idle")}]}});
    }
    assert.equal(route.request().headers()["x-workspace-session-timing"], undefined);
    const focused = params.get("peers");
    assert.equal(params.get("roster"), "6");
    assert.equal(route.request().method(), "GET");
    assert.equal(route.request().headers()["x-workspace-team-scope"], teamScope);
    if (focused === null) {
      assert.deepEqual([...params.keys()], ["roster"]);
      assert.equal(route.request().headers()["x-workspace-conversation-scope"], undefined);
      return route.fulfill({json: {teamScope, roster: "6", members: [
        {address: "lead", state: "ready"}, {address: "implementer0", state: "ready", settings: workerSettings}, {address: "implementer1", state: "ready"},
      ]}});
    }
    assert.ok(["lead", "implementer0"].includes(focused));
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], focused === "lead" ? undefined : memberScope);
    const observed = await page.evaluate(() => Date.now());
    const row = (address, state = "working", observedAtMs = observed) =>
      ({address, state: "ready", snapshot: {currentState: state, observedAtMs}});
    const members = focused === "lead" ? peerState === "partial" ?
      [row("implementer0", "idle"), row("implementer1", "working", observed - 45_000)] :
      [row("implementer0", peerState), row("implementer1", peerState)] :
      [row("lead"), row("implementer1"), row("implementer0"), row("unlisted")];
    peerReads++;
    const held = focused === "lead" ? heldLead : null;
    if (held) {
      heldLead = null;
      held.started.resolve();
      await held.release.promise;
    }
    try {
      if (focused === "lead" && peerState === "denied") await route.fulfill({status: 404});
      else await route.fulfill({json: {teamScope, roster: "6", focused, members}});
    } catch (error) {
      if (!held) throw error;
    } finally {
      held?.finished.resolve();
    }
  });
  const label = page.locator("#codex-work-label"), badge = page.locator("#codex-status");
  const selector = page.locator("#codex-member"), stop = page.locator("#interrupt");
  const elapsed = page.locator("#codex-work-elapsed");
  const visibleSeconds = async () => {
    const match = /^(?:(\d+)m )?(\d+)s idle$/.exec(await elapsed.textContent());
    return match ? 60 * Number(match[1] || 0) + Number(match[2]) : -1;
  };
  const expectClockAdvanced = async seconds => {
    const previous = await visibleSeconds();
    assert.ok(previous >= 0);
    await page.clock.runFor(seconds * 1000);
    await expect.poll(visibleSeconds).toBeGreaterThanOrEqual(previous + seconds - 1);
  };
  const holdNextLead = () => {
    heldLead = {started: Promise.withResolvers(), release: Promise.withResolvers(), finished: Promise.withResolvers()};
    return heldLead;
  };
  await page.goto(`${baseURL}/${slug}/`);
  await expect(label).toHaveText("implementer0 working; implementer1 working");
  await expect(badge).toHaveText("Idle");
  assert.equal(peerReads, 1, "one aggregate on first mount");

  const warm = holdNextLead();
  await page.locator("#session-tab-team").click();
  await page.locator("#session-tab-codex").click();
  await warm.started.promise;
  await expect(label).toHaveText("implementer0 working; implementer1 working");
  await expect(badge).toHaveText("Idle");
  warm.release.resolve();
  await warm.finished.promise;
  await expectClockAdvanced(18);

  const old = holdNextLead();
  await page.clock.fastForward(5200);
  await old.started.promise;
  await selector.selectOption("implementer0");
  await expect(label).toHaveText("lead working; implementer1 working");
  await expect(badge).toHaveText("Idle");
  old.release.resolve();
  await old.finished.promise;
  await expect(label).toHaveText("lead working; implementer1 working");

  peerState = "partial";
  await selector.selectOption("lead");
  await expect(label).toHaveText("Idle");
  await expect(badge).toHaveText("Idle");
  peerState = "idle";
  await page.clock.fastForward(5200);
  await expect(label).toHaveText("Idle");

  const nextActivity = () => page.waitForResponse(response => response.url().endsWith("/activity"));
  for (let poll = 0; poll < 2; poll++) {
    const beforePoll = await visibleSeconds(), response = nextActivity();
    await page.clock.fastForward(30_300);
    assert.equal((await response).status(), 200);
    await expect.poll(visibleSeconds).toBeGreaterThanOrEqual(beforePoll + 29);
    await expectClockAdvanced(2);
  }

  const setHidden = hidden => page.evaluate(hidden => {
    Object.defineProperty(document, "hidden", {configurable: true, value: hidden});
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
  const beforeHidden = await visibleSeconds();
  await setHidden(true);
  const hiddenReads = peerReads, hiddenActivityReads = activityReads;
  await page.clock.fastForward(10 * 60_000);
  assert.equal(peerReads, hiddenReads, "hidden Conversation does not poll peers");
  assert.equal(activityReads, hiddenActivityReads, "hidden Conversation does not poll Activity");
  const resumed = {started: Promise.withResolvers(), release: Promise.withResolvers()};
  // Keep the independent Newest refresh from racing the selected read.
  releaseLeadHistory = Promise.withResolvers();
  heldActivity = resumed;
  await setHidden(false);
  await resumed.started.promise;
  // The pending read keeps the last paint without counting hidden time.
  await expect(badge).toHaveText("Idle");
  const resumedActivityReads = activityReads;
  await page.clock.fastForward(4000);
  assert.equal(await visibleSeconds(), beforeHidden);
  assert.equal(activityReads, resumedActivityReads, "clock ticks do not add Activity requests");
  failActivity = true;
  const genuineFailure = nextActivity();
  resumed.release.resolve();
  assert.equal((await genuineFailure).status(), 503);
  releaseLeadHistory.resolve();
  await expect(badge).toHaveText("Idle");
  await expect(elapsed).not.toBeEmpty();
  failActivity = false;
  peerState = "working";
  leadState = "waiting";
  await page.clock.fastForward(5200);
  await expect(label).toHaveText("Waiting for team (auto) · implementer0 working; implementer1 working");
  await expect(stop).toBeDisabled();

  peerState = "partial";
  await page.clock.fastForward(5200);
  await expect(label).toHaveText("Waiting for team (auto) · implementer1 is working");
  await page.clock.fastForward(10_200);
  await expect(label).toHaveText("Waiting for team (auto)");
  peerState = "working";
  await page.clock.fastForward(5200);
  await expect(label).toHaveText("Waiting for team (auto) · implementer0 working; implementer1 working");
  peerState = "denied";
  await page.clock.fastForward(5200);
  await expect(label).toHaveText("Waiting for team (auto)");

  peerState = "idle";
  const slow = holdNextLead();
  await page.clock.fastForward(5200);
  await slow.started.promise;
  leadState = "working";
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  await page.clock.fastForward(5000);
  await expect(badge).toHaveText("Working");
  await expect(label).toHaveText("Working");
  await expect(stop).toBeEnabled();
  slow.release.resolve();
  await slow.finished.promise;
  const dialog = page.locator("#team-settings-dialog");
  let saves = 0;
  await page.route("**/team", route => {
    const body = route.request().postDataJSON();
    if (body.action !== "configure") return route.fallback();
    assert.equal(route.request().headers()["x-workspace-team-scope"], teamScope);
    assert.deepEqual(body, {action: "configure", address: "implementer0", memberScope,
      model: saves ? "gpt-6.2-sol" : "gpt-6.1-sol", reasoningEffort: "xhigh", settingsRevision: workerSettings.settingsRevision});
    workerSettings = {...workerSettings, model: body.model, settingsRevision: (saves ? "d" : "e").repeat(64)};
    if (++saves === 2) return route.abort();
    return route.fulfill({json: {address: body.address, settings: workerSettings}});
  });
  await page.locator("#session-tab-team").click();
  const summary = page.locator('[data-team-settings-summary="implementer0"]');
  await expect(summary).toHaveText("gpt-6.2-sol · xhigh");
  await page.locator('[data-team-settings="implementer0"]').click();
  await expect(dialog).toBeVisible();
  await expect(page.locator("#team-model")).toBeEnabled();
  await expect(page.locator("#team-settings-save")).toBeDisabled();
  await page.locator("#team-model").selectOption("gpt-6.1-sol");
  await expect(page.locator("#team-effort option")).toHaveText(["low", "xhigh"]);
  await page.locator("#team-settings-save").click();
  await expect(dialog).not.toBeVisible();
  await expect(summary).toHaveText("gpt-6.1-sol · xhigh");
  // Lost reply after commit. Reconcile from the actual worker without a second write.
  await page.locator('[data-team-settings="implementer0"]').click();
  await expect(page.locator("#team-model")).toBeEnabled();
  await page.locator("#team-model").selectOption("gpt-6.2-sol");
  await page.locator("#team-settings-save").click();
  await expect(dialog).not.toBeVisible();
  await expect(summary).toHaveText("gpt-6.2-sol · xhigh");
  assert.equal(saves, 2);
  savesActive = true;
  await page.locator("#session-tab-codex").click();
  await selector.selectOption("implementer0");
  await expect(page.locator("#member-settings-summary")).toHaveText("gpt-6.2-sol · xhigh");
  await page.locator("#member-settings-open").click();
  await expect(page.locator("#team-settings-title")).toHaveText("implementer0 settings");
  await expect(page.locator("#team-model")).toBeEnabled();
  await page.locator("#team-model").selectOption("gpt-6.1-sol");
  await page.route("**/team", route => {
    const body = route.request().postDataJSON();
    assert.deepEqual(body, {action:"configure", address:"implementer0", memberScope,
      model:"gpt-6.1-sol", reasoningEffort:"xhigh", settingsRevision:workerSettings.settingsRevision});
    workerSettings.pending = {model:body.model, reasoningEffort:body.reasoningEffort};
    return route.fulfill({json:{address:body.address, settings:workerSettings}});
  });
  await page.locator("#team-settings-save").click();
  await expect(dialog).toBeHidden();
  await expect(page.locator("#member-settings-summary")).toHaveText("gpt-6.1-sol · xhigh · Pending");
  const returning = page.waitForResponse(response => new URL(response.url()).searchParams.get("peers") === "lead");
  await selector.selectOption("lead");
  await expect(page.locator("#member-settings-open")).toBeHidden();
  await returning;
  await expect(badge).toHaveText("Working");
  assert.deepEqual(errors, []);
}

async function checkProtectedActivityHistory(page, baseURL, slug) {
  const turn = "1".repeat(32), leadThread = "2".repeat(32), peerScope = "a".repeat(64);
  const releaseLeadHistory = Promise.withResolvers();
  const firstPeerActivity = Promise.withResolvers(), releasePeerActivity = Promise.withResolvers();
  let leadPages = 0, peerObservations = 0, activeTurn = turn, toolCalls = 0;
  let leadIdle = true, leadObservations = 0, leadProof = "1", leadMessages = 1;
  let peerWorking = false, peerPages = 0;
  const history = (threadId, text, status, ordinal) => ({
    threadId, status, hasOlder: false, olderCursor: null,
    entries: [{itemId: `${turn}/${ordinal}`, kind: "agentMessage", text}],
  });
  const projection = {"X-Workspace-History-Projection": "public-v1"};
  const pageNow = () => page.evaluate(() => Date.now());
  await page.clock.install();
  await page.route("**/thread/page", async route => {
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], "e".repeat(64));
    await releaseLeadHistory.promise;
    leadPages++;
    return route.fulfill({json: history(leadThread, "Lead transcript", leadIdle ? "idle" : "active", 0), headers: projection});
  });
  await page.route("**/activity", async route => {
    const first = ++leadObservations === 1;
    const observedAtMs = await pageNow();
    if (leadIdle) return route.fulfill({json: {threadId: leadThread, currentState: "idle", observedAtMs,
      ...(first ? {} : {stateSinceMs: observedAtMs - 7000})}});
    return route.fulfill({json: {threadId: leadThread, currentState: "working", currentTurnId: activeTurn,
      observedAtMs, startedAtMs: observedAtMs - 2000, messages: leadMessages, toolCalls},
    headers: toolCalls === null ? {} : {"X-Workspace-Turn-Counts": leadProof}});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  const scopedPeer = route => {
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], peerScope);
    assert.equal(new URL(route.request().url()).searchParams.get("member"), "implementer0");
  };
  await page.route("**/team-thread?**", async route => {
    scopedPeer(route);
    await firstPeerActivity.promise;
    peerPages++;
    await route.fulfill({json: {member: "implementer0", transcript: history(peerScope, "Peer transcript", "unknown", 0)}, headers: projection});
  });
  await page.route("**/team-stats?**", async route => {
    scopedPeer(route);
    const first = ++peerObservations === 1;
    if (first) { firstPeerActivity.resolve(); await releasePeerActivity.promise; }
    const observedAtMs = await pageNow();
    if (peerWorking) {
      const count = peerPages - 1;
      return route.fulfill({json: {members: [{address: "implementer0", snapshot: {
        threadId: peerScope, currentState: "working", currentTurnId: turn, observedAtMs,
        startedAtMs: observedAtMs - 2000, messages: count, toolCalls: 2 * count,
      }}]}, headers: {"X-Workspace-Turn-Counts": "sampled"}});
    }
    const snapshot = {threadId: peerScope, currentState: "idle", currentTurnId: "", observedAtMs,
      ...(first ? {} : {stateSinceMs: observedAtMs - 7000})};
    await route.fulfill({json: {members: [{address: "implementer0", snapshot}]}});
  });
  const tickActivity = async (suffix, delay = 5000) => {
    const response = page.waitForResponse(r => new URL(r.url()).pathname.endsWith(suffix), {timeout: 5000});
    void response.catch(() => {});
    // Advance ordinary polling without simulating a sleeping tab. Jumps
    // over ten seconds also trigger the independent wake-up history read.
    while (delay > 5000) {
      await page.clock.fastForward(5000);
      delay -= 5000;
    }
    await page.clock.fastForward(delay);
    await response;
  };
  await page.goto(`${baseURL}/${slug}/`);
  const counts = page.locator("#codex-work-counts"), elapsed = page.locator("#codex-work-elapsed");
  await expect(page.locator("#codex-status")).toHaveText("Idle");
  await expect(elapsed).toBeEmpty();
  await expect(counts).toBeEmpty();
  releaseLeadHistory.resolve();
  await expect(page.locator("#transcript")).toContainText("Lead transcript");
  await tickActivity("/activity");
  await expect(elapsed).toContainText("idle");
  await expect(counts).toBeEmpty();
  await page.clock.fastForward(5000);
  assert.equal(leadObservations, 2, "unchanged lead Idle must keep its ordinary cadence");
  leadIdle = false;
  await tickActivity("/activity", 30_000);
  await expect(counts).toHaveText("1 message · 0 tool calls");
  await expect.poll(() => leadPages).toBe(1);
  toolCalls = null;
  await tickActivity("/activity");
  await expect(counts).toBeEmpty();
  await expect.poll(() => leadPages).toBe(2);
  await tickActivity("/activity");
  await page.clock.fastForward(250);
  assert.equal(leadPages, 2, "consecutive unproved samples must not loop over Newest");
  activeTurn = "3".repeat(32);
  await tickActivity("/activity");
  await expect.poll(() => leadPages).toBe(3);
  toolCalls = 2;
  await tickActivity("/activity");
  await expect(counts).toHaveText("1 message · 2 tool calls");
  leadProof = "sampled";
  leadMessages = 2;
  toolCalls = 4;
  await tickActivity("/activity");
  await expect(counts).toHaveText("2 messages · 4 tool calls");
  await expect(counts).toHaveAttribute("title", "Counts from the latest conversation update.");
  await expect.poll(() => leadPages).toBe(4);
  leadMessages = 3;
  toolCalls = 5;
  await tickActivity("/activity");
  await expect(counts).toHaveText("3 messages · 5 tool calls");
  assert.equal(leadPages, 4, "sampled counts must use the paced Newest interval");
  await tickActivity("/activity");
  await expect.poll(() => leadPages).toBe(5);

  await page.locator("#codex-member").selectOption("implementer0");
  await expect(page.locator("#transcript")).toContainText("Peer transcript");
  await expect(counts).toBeEmpty();
  assert.equal(peerObservations, 1, "the initial Activity request is still in flight");
  releasePeerActivity.resolve();
  await expect(page.locator("#codex-status")).toHaveText("Idle");
  await expect(elapsed).toBeEmpty();
  await expect(counts).toBeEmpty();
  await tickActivity("/team-stats");
  await expect(elapsed).toContainText("idle");
  await expect(counts).toBeEmpty();
  await page.clock.fastForward(5000);
  assert.equal(peerObservations, 2);
  peerWorking = true;
  await tickActivity("/team-stats", 30_000);
  await expect(counts).toHaveText("0 messages · 0 tool calls");
  await expect.poll(() => peerPages).toBe(2);
  await tickActivity("/team-stats");
  await expect(counts).toHaveText("1 message · 2 tool calls");
  assert.equal(peerPages, 2);
  await tickActivity("/team-stats");
  await expect.poll(() => peerPages).toBe(3);
  await tickActivity("/team-stats");
  await expect(counts).toHaveText("2 messages · 4 tool calls");
  assert.equal(peerPages, 3);
}

async function checkProtectedMember(page, baseURL, slug) {
  const scopes = {implementer0: "a".repeat(64), implementer1: "b".repeat(64)};
  const turn = "1".repeat(32), leadThread = "2".repeat(32);
  const held = Promise.withResolvers(), release = Promise.withResolvers();
  const heldTiming = Promise.withResolvers(), releaseTiming = Promise.withResolvers(), finishedTiming = Promise.withResolvers();
  let firstMemberTiming = true, leadGoalsActive = false;
  const errors = [], reads = [];
  const entry = (ordinal, text) => ({itemId: `${turn}/${ordinal}`, kind: "agentMessage", text, turnId: turn, turnStatus: "completed"});
  const history = (threadId, entries, status, cursor = null) => ({threadId, status, entries, hasOlder: cursor !== null, olderCursor: cursor});
  const activity = async (threadId, currentState, workingMs, scope = "thread") => {
    const observedAtMs = await page.evaluate(() => Date.now());
    const openIdleMs = currentState === "goals_active" ? 4_000 : 0;
    return {threadId, currentState, observedAtMs, currentTurnId: currentState === "working" ? turn : "",
      coverageStartMs: observedAtMs - workingMs - 10_000 - openIdleMs, coverageComplete: false,
      timingApproximate: openIdleMs === 0, scope, coverageReason: "Some turn time was not observed.",
      workingMs, waitingMs: 0, openWaitingMs: openIdleMs, idleMs: 7_000 + openIdleMs, betweenTurnsMs: 7_000, unclassifiedMs: 3_000,
      ...(openIdleMs ? {stateSinceMs: observedAtMs - openIdleMs} : {})};
  };
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(5000);
  await page.clock.install();
  await page.route("**/thread/page**", route => {
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], "e".repeat(64));
    reads.push("lead");
    return route.fulfill({json: history(leadThread, [entry(0, "Lead answer")], "idle"),
      headers: {"X-Workspace-Send-Frontier": "f".repeat(64)}});
  });
  await page.route("**/activity", async route => {
    assert.equal(route.request().headers()["x-workspace-session-timing"], "1");
    return route.fulfill({json: await activity(leadThread, leadGoalsActive ? "goals_active" : "idle", 5_000)});
  });
  await page.route("**/queue", route => route.fulfill({json: []}));
  let policyReads = 0;
  await page.route("**/goal-policy", route => {
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], "e".repeat(64));
    assert.equal(route.request().method(), "GET");
    policyReads++;
    return route.fulfill({json: {enabled: false, idle: true, pending: false}});
  });
  const selection = request => {
    const params = new URL(request.url()).searchParams;
    const address = params.get("member"), scope = scopes[address];
    assert.ok(scope);
    assert.equal(request.headers()["x-workspace-conversation-scope"], scope);
    return {address, scope, cursor: params.get("cursor")};
  };
  let wrongScope = false, olderNeedsNewest = false, newestFailure, olderFailure;
  let publicMember = false, injectedUser = false;
  const peerCursors = [];
  await page.route("**/team-thread?**", async route => {
    const {address, scope, cursor} = selection(route.request());
    reads.push(address);
    if (address === "implementer1") peerCursors.push(cursor);
    if (address === "implementer0") { held.resolve(); await release.promise; }
    const failure = cursor ? olderFailure : newestFailure;
    if (failure) {
      if (cursor) olderNeedsNewest = true;
      return route.fulfill(failure);
    }
    if (address === "implementer1") {
      if (!cursor) olderNeedsNewest = false;
      if (olderNeedsNewest) return route.fulfill({status: 404, json: {}});
    }
    if (publicMember && address === "implementer1") {
      if (cursor && cursor !== "public-older") return route.fulfill({status: 404, json: {}});
      const row = injectedUser ? {itemId: "event/3/input_received", kind: "userMessage", text: "Private channel input"} :
        {itemId: `${turn}/${cursor ? 5 : 6}`, kind: "agentMessage", text: cursor ? "Projected older reply" : "Projected peer reply"};
      return route.fulfill({json: {member: address, transcript: history(scope, [row], "unknown", cursor ? null : "public-older")},
        headers: {"X-Workspace-History-Projection": "public-v1"}});
    }
    const row = entry(cursor ? 3 : 1, cursor ? "Older peer reply" : `${address} reply`);
    row.html = address === "implementer1" ? `<strong>${row.text}</strong>` : "<strong>Unmarked HTML</strong>";
    const json = {member: address, transcript: history(wrongScope ? leadThread : scope,
      [row], "unknown", cursor ? null : "older")};
    const headers = address === "implementer1" ? {"X-Workspace-History-Markdown": "1"} : {};
    await route.fulfill({json, headers}).catch(error => { if (address !== "implementer0") throw error; });
  });
  await page.route("**/team-stats?member=*", async route => {
    const {address, scope} = selection(route.request());
    assert.equal(route.request().headers()["x-workspace-session-timing"], "1");
    const heldRead = address === "implementer0" && firstMemberTiming;
    if (heldRead) {
      firstMemberTiming = false;
      heldTiming.resolve();
      await releaseTiming.promise;
    }
    const selected = address === "implementer1";
    const snapshot = {...await activity(scope, "working", selected ? 9_000 : 47_000, selected ? "sinceFork" : "thread"),
      messages: 0, toolCalls: 1};
    if (selected) snapshot.startedAtMs = snapshot.observedAtMs - 12_000;
    try {
      await route.fulfill({json: {members: [{address, snapshot}]}, headers: selected ? {"X-Workspace-Turn-Counts": "1"} : {}});
    } catch (error) {
      if (!heldRead) throw error;
    } finally {
      if (heldRead) finishedTiming.resolve();
    }
  });
  const url = `${baseURL}/${slug}/`;
  await page.goto(url);
  const members = page.locator("#codex-member"), transcript = page.locator("#transcript");
  const editor = page.locator("#message-form textarea");
  const send = page.getByRole("button", {name: "Send", exact: true}), stop = page.locator("#interrupt");
  const status = page.locator("#codex-status"), counts = page.locator("#codex-work-counts");
  const elapsed = page.locator("#codex-work-elapsed"), duration = page.locator("#codex-duration");
  const leadDuration = "Working 5s · Waiting 0s · Idle 7s · 3s unclassified";
  const memberDuration = "Since fork · Working 9s · Waiting 0s · Idle 7s · 3s unclassified";
  await expect(members).toBeVisible();
  await expect(members.locator("option")).toHaveText(["lead", "implementer0", "implementer1"]);
  await expect(transcript).toContainText("Lead answer");
  await expect(status).toHaveText("Idle");
  await expect(duration).toHaveText(leadDuration);
  await editor.fill("Lead draft");
  await expect(send).toBeEnabled();
  await members.selectOption("implementer0");
  await Promise.all([held.promise, heldTiming.promise]);
  await expect(duration).toBeHidden();
  await expect(page.locator("#codex-work")).toBeHidden();
  await expect(transcript).not.toContainText("Lead answer");
  await expect(editor).toBeHidden();
  await expect(stop).toBeHidden();
  await expect(page.locator("#codex-settings-open")).toBeHidden();
  await members.selectOption("implementer1");
  await expect(transcript.locator("strong")).toHaveText("implementer1 reply");
  await expect(status).toHaveText("Working");
  await expect(counts).toHaveText("0 messages · 1 tool call");
  await expect(elapsed).toContainText("this turn");
  await expect(duration).toHaveText(memberDuration);
  const clipped = await duration.evaluate(node => node.scrollWidth > node.clientWidth ||
    node.getBoundingClientRect().right > document.documentElement.clientWidth);
  assert.equal(clipped, false, "the duration fits the selected conversation at this width");
  release.resolve();
  releaseTiming.resolve();
  await finishedTiming.promise;
  await expect(duration).toHaveText(memberDuration);
  const retryResponse = {status: 503, headers: {"X-Workspace-History-Retry": "1"}, json: {}};
  olderFailure = retryResponse;
  await page.getByRole("button", {name: "Load older", exact: true}).click();
  const retryHistory = page.getByRole("button", {name: "Retry history", exact: true});
  await expect(retryHistory).toBeVisible();
  await expect(transcript).toContainText("implementer1 reply");
  olderFailure = undefined;
  await retryHistory.click();
  await expect(transcript).toContainText("Older peer reply");
  await expect(transcript).not.toContainText("implementer0 reply");
  const refreshMember = async response => {
    newestFailure = response;
    const refreshed = page.waitForResponse(reply => reply.url().includes("/team-thread?member=implementer1") &&
      !new URL(reply.url()).searchParams.has("cursor") && reply.status() === (response?.status ?? 200));
    await page.clock.fastForward(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    const reply = await refreshed;
    assert.equal(await reply.finished(), null);
  };
  await refreshMember(retryResponse);
  await expect(transcript.locator(".message")).toHaveCount(2);
  const landing = url => url.pathname === `/${slug}/`;
  const denyLanding = route => route.request().isNavigationRequest() ? route.fallback() : route.fulfill({status: 403});
  await page.route(landing, denyLanding);
  await refreshMember({status: 503, json: {}});
  await expect(transcript.locator(".message")).toHaveCount(0);
  await page.unroute(landing, denyLanding);
  await refreshMember();
  await expect(transcript).toContainText("implementer1 reply");
  await refreshMember({status: 404, json: {}});
  await expect(transcript.locator(".message")).toHaveCount(0);
  await refreshMember();
  await expect(transcript).toContainText("implementer1 reply");
  olderFailure = retryResponse;
  await page.getByRole("button", {name: "Load older", exact: true}).click();
  await expect(retryHistory).toBeVisible();
  await expect(transcript).toContainText("implementer1 reply");
  olderFailure = undefined;
  publicMember = true;
  const beforeRetry = peerCursors.length;
  await retryHistory.click();
  await expect(transcript.locator(".message")).toHaveText("Projected peer reply");
  assert.deepEqual(peerCursors.slice(beforeRetry), [null], "Retry must retire the strict cursor on a public Newest");
  await page.getByRole("button", {name: "Load older", exact: true}).click();
  await expect(transcript).toContainText("Projected older reply");
  assert.deepEqual(peerCursors.slice(beforeRetry), [null, "public-older"]);
  injectedUser = true;
  await refreshMember();
  await expect(transcript.locator(".message")).toHaveCount(0);
  publicMember = injectedUser = false;
  newestFailure = undefined;
  await page.goBack();
  await expect(members).toHaveValue("implementer0");
  await expect(transcript).toContainText("implementer0 reply");
  await expect(status).toHaveText("Working");
  await expect(counts).toBeEmpty();
  await expect(transcript.locator("strong")).toHaveCount(0);
  await expect(elapsed).toBeEmpty();
  await members.selectOption("lead");
  await expect(transcript).toContainText("Lead answer");
  await expect(status).toHaveText("Idle");
  await expect(counts).toBeEmpty();
  await expect(elapsed).toBeEmpty();
  await expect(editor).toHaveValue("Lead draft");
  await expect(duration).toHaveText(leadDuration);
  await expect(send).toBeEnabled();
  await expect(page.locator("#codex-settings-open")).toBeEnabled();

  await page.locator("#session-tab-team").click();
  const teamPage = page.locator("#team");
  await expect(teamPage.getByRole("columnheader", {name: "Actions"})).toHaveCount(0);
  await expect(teamPage.getByRole("button", {name: "Conversation"})).toHaveCount(0);
  const form = teamPage.locator('[data-action="add"]');
  const role = form.locator('[name=role]'), model = form.locator('[name=model]'), effort = form.locator('[name=effort]');
  await expect(model).toHaveValue("gpt-6.2-sol");
  await role.selectOption("reviewer");
  await expect(effort).toHaveValue("low");
  await role.selectOption("implementer");
  await model.selectOption("gpt-6.1-sol");
  await expect(effort).toHaveValue("xhigh");
  let attempt;
  await page.route("**/team", async route => {
    const body = route.request().postDataJSON();
    if (body.action !== "add") return route.fallback();
    assert.equal(route.request().headers()["x-workspace-team-scope"], "b".repeat(64));
    if (attempt) {
      assert.deepEqual(body, attempt);
      return route.fulfill({json: {ok: true}});
    }
    attempt = body;
    assert.match(body.messageId, /^[0-9a-f-]{36}$/);
    assert.deepEqual(body, {action:"add", role:"implementer", model:"gpt-6.1-sol", reasoningEffort:"xhigh", messageId:body.messageId});
    return route.fulfill({status:409, json:{error:"Could not confirm."}});
  });
  await form.getByRole("button").click();
  await expect(form.getByRole("status")).toContainText("Retry");
  // The pending request reserved the final slot. Only its original
  // browser can restore the operation after a reload.
  await page.route(page.url().split("#")[0], async route => {
    const response = await route.fetch();
    const html = await response.text();
    await route.fulfill({response, body: html.replace('data-action="add"', 'data-action="add" hidden')});
  }, {times: 1});
  await page.reload();
  await expect(form).toBeVisible();
  await expect(model).toBeDisabled();
  await Promise.all([page.waitForEvent("domcontentloaded"), form.getByRole("button", {name:"Retry adding member"}).click()]);
  await expect(model).toBeEnabled();
  await expect(model).toHaveValue("gpt-6.1-sol");
  await expect(effort).toHaveValue("xhigh");
  const peerLink = teamPage.getByRole("link", {name: "implementer1", exact: true});
  await expect(peerLink).toHaveAttribute("href", "?member=implementer1#codex");
  await peerLink.click();
  await expect(members).toHaveValue("implementer1");
  await expect(transcript).toContainText("implementer1 reply");
  await page.reload();
  await expect(members).toHaveValue("implementer1");
  await expect(transcript).toContainText("implementer1 reply");
  await expect(editor).toBeHidden();
  await page.evaluate(async () => { await import("/static/goal-ui.js?v=5"); });
  assert.equal(policyReads, 0);
  await members.selectOption("lead");
  await expect(page.locator("#codex-settings-open")).toBeEnabled();
  await page.locator("#session-tab-settings").click();
  await page.locator("#settings-tab-automation").click();
  await expect(page.locator("#goal-policy-enabled")).toBeEnabled();

  wrongScope = true;
  await page.goto(`${url}?member=implementer1#codex`);
  await expect(page.locator("#conversation-connection")).toContainText("Couldn’t load the conversation.");
  await expect(transcript.locator(".message")).toHaveCount(0);
  await expect(status).toHaveText("Working");
  await page.goto(`${url}?member=reviewer0#codex`);
  await expect(page.locator("#conversation-connection")).toContainText("Couldn’t load the conversation.");
  await expect(transcript.locator(".message")).toHaveCount(0);
  await expect(editor).toBeHidden();
  assert.ok(reads.includes("lead") && reads.includes("implementer0") && reads.includes("implementer1"));

  leadGoalsActive = true;
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1_000));
  await page.goto(url);
  await expect.poll(async () => { await page.clock.runFor(50); return status.textContent(); }).toBe("Goals active");
  await expect(duration).toHaveText("Working 5s · Waiting 0s · Idle 11s · 3s unclassified");
  await expect(duration).toHaveAttribute("title", "Some turn time was not observed.");
  await page.clock.runFor(1_000);
  await expect(status).toHaveText("Goals active");
  await expect(duration).toHaveText("Working 5s · Waiting 0s · Idle 12s · 3s unclassified");
  assert.deepEqual(errors, []);
}

async function checkProtectedIRCLookup(page, baseURL, slug) {
  const teamScope = "b".repeat(64), threadId = "2".repeat(32);
  const key = `workspace-portal.protected-irc.${teamScope}`;
  const original = {id: "12345678-4321-4321-8321-123456789abc", address: "lead", generation: "c".repeat(32)};
  const legacy = {id: "aaaaaaaa-4321-4321-8321-123456789abc", address: "implementer0",
    generation: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"};
  const pending = [], lookup = page.getByRole("button", {name: "Check IRC delivery"});
  const panel = page.locator("#protected-irc-lookup");
  let seat = original, hold, answer = "unknown";
  await page.addInitScript(({key, original, legacy}) => {
    const seed = new URL(location.href).searchParams.get("seed");
    if (seed === "lead") sessionStorage.setItem(key, JSON.stringify(original));
    if (seed === "member") sessionStorage.setItem(key, JSON.stringify(legacy));
    if (seed === "wrong") sessionStorage.setItem(key, JSON.stringify({...original, generation: "1".repeat(32)}));
  }, {key, original, legacy});
  const saved = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), key);
  await page.route("**/thread/page", route => route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1"},
    json: {threadId, entries: [], status: "idle", hasOlder: false, olderCursor: null}}));
  await page.route("**/team-thread?**", route => {
    const address = new URL(route.request().url()).searchParams.get("member");
    return route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1"},
      json: {member: address, transcript: {threadId: "a".repeat(64), status: "unknown",
        entries: [], hasOlder: false, olderCursor: null}}});
  });
  await page.route("**/activity", route => route.fulfill({json: {threadId, currentState: "idle", observedAtMs: Date.now()}}));
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/team", async route => {
    const request = route.request(), input = request.postDataJSON();
    assert.equal(request.headers()["x-workspace-team-scope"], teamScope);
    assert.deepEqual(input, {action: "irc-lookup", address: seat.address, irc: {generation: seat.generation},
      messageId: seat.id.replaceAll("-", "")});
    pending.push(input);
    if (hold) {
      const current = hold;
      hold = null;
      current.ready.resolve();
      await current.release.promise;
    }
    if (answer === "denied") return route.fulfill({status: 403, json: {error: "Denied"}});
    await route.fulfill({json: {state: answer}}).catch(() => {});
  });
  const root = `${baseURL}/${slug}/`;
  await page.goto(root + "?seed=lead#team");
  await expect(page.locator("#team #protected-irc-lookup")).toHaveCount(0);
  await expect(lookup).toBeHidden();
  assert.equal(pending.length, 0);
  await page.locator("#session-tab-codex").click();
  await expect(lookup).toBeVisible();
  const first = page.waitForResponse(response => response.url().endsWith("/team"));
  await lookup.click();
  await first;
  await expect(lookup).toBeEnabled();
  assert.deepEqual(await saved(), original);

  const delayed = {ready: Promise.withResolvers(), release: Promise.withResolvers()};
  hold = delayed;
  answer = "accepted";
  await lookup.click();
  try {
    await delayed.ready.promise;
    await page.locator("#session-tab-team").click();
    await expect(lookup).toBeHidden();
  } finally { delayed.release.resolve(); }
  await page.locator("#session-tab-codex").click();
  await expect(lookup).toBeVisible();
  assert.deepEqual(await saved(), original);
  await lookup.click();
  await expect(panel.getByRole("status")).toHaveText("Accepted locally.");
  await expect(lookup).toBeHidden();
  assert.equal(await saved(), null);
  assert.equal(pending.length, 3);

  await page.goto(root + "?seed=wrong#codex");
  await expect(lookup).toBeHidden();
  assert.equal((await saved()).generation, "1".repeat(32));
  assert.equal(pending.length, 3);

  seat = legacy;
  answer = "denied";
  await page.goto(root + "?legacy=1&seed=member#codex");
  await expect(lookup).toBeHidden();
  await page.locator("#codex-member").selectOption("implementer0");
  await expect(lookup).toBeVisible();
  await lookup.click();
  await expect(lookup).toBeHidden();
  assert.deepEqual(await saved(), legacy);
  assert.equal(pending.length, 4);
  console.log("Mounted original IRC delivery lookup stayed in Conversation and never sent or replayed a message");
}

async function checkProtectedMemberIRC(page, baseURL, slug) {
  const scopes = {implementer0: "a".repeat(64), implementer1: "b".repeat(64)};
  const stream = "1".repeat(32), routeLog = [];
  const participant = sequence => ({kind: "teamMessage", itemId: `team-irc:${stream}:${sequence}`,
    text: `Shared content ${sequence}`, communication: {kind: "team", from: "fixture-operator"}});
  const selected = request => {
    const url = new URL(request.url()), member = url.searchParams.get("member");
    assert.ok(scopes[member]);
    assert.equal(request.headers()["x-workspace-conversation-scope"], scopes[member]);
    return {member, cursor: url.searchParams.get("cursor")};
  };
  let olderReads = 0, projection = "public-v1";
  await page.route("**/team-thread?**", route => {
    const {member, cursor} = selected(route.request());
    const involved = member === "implementer0";
    if (cursor) {
      assert.equal(involved, true);
      olderReads++;
      if (cursor === "older-participant-2") {
        return route.fulfill({status: 503, headers: {"X-Workspace-History-Retry": "1"}, json: {}});
      }
      assert.equal(cursor, "older-participant");
    }
    const reading = involved ? projection : "public-v1";
    const strict = reading === "strict-v1";
    const turnId = "2".repeat(32);
    const entries = strict ? [
      {kind: "userMessage", itemId: "event/101/input_received", text: "Fixture Direct input", turnId, turnStatus: "completed"},
      {kind: "agentMessage", itemId: `${"3".repeat(32)}/0`, text: "Fixture Direct reply", turnId, turnStatus: "completed"},
    ] : involved ? cursor ? [participant(29)] : [participant(38), participant(40)] : [];
    const hasOlder = involved && !strict;
    return route.fulfill({headers: reading ? {"X-Workspace-History-Projection": reading} : {},
      json: {member, transcript: {threadId: scopes[member], status: "unknown", entries, hasOlder,
        olderCursor: hasOlder ? cursor ? "older-participant-2" : "older-participant" : null}}});
  });
  await page.route("**/team-stats?**", route => {
    const {member} = selected(route.request());
    return route.fulfill({json: {members: [{address: member, snapshot: {threadId: scopes[member],
      currentState: "idle", currentTurnId: "", observedAtMs: Date.now()}}]}});
  });
  let forbiddenSessionReads = 0;
  await page.route("**/communication", route => {
    forbiddenSessionReads++;
    return route.fulfill({status: 403, json: {}});
  });
  await page.route("**/team", route => {
    const request = route.request(), input = request.postDataJSON();
    assert.equal(request.headers()["x-workspace-team-scope"], "b".repeat(64));
    assert.equal(input.address, "lead");
    assert.equal(input.irc.generation, "c".repeat(32));
    assert.notEqual(input.irc.route, "private");
    routeLog.push(input);
    return route.continue({headers: {...request.headers(), "X-Fixture-IRC-Sequence": "40"}});
  });
  await page.goto(`${baseURL}/${slug}/?member=implementer0#codex`);
  const picker = page.locator("#codex-member"), rows = page.locator("#transcript .message");
  const filter = name => page.getByRole("tab", {name, exact: true});
  const older = page.getByRole("button", {name: "Load older"});
  await expect(picker).toHaveValue("implementer0");
  await expect(rows).toHaveText(["Team · fixture-operatorShared content 38", "Team · fixture-operatorShared content 40"]);
  await older.click();
  await expect(rows).toHaveCount(3);
  await expect(rows.first()).toContainText("Shared content 29");
  assert.equal(olderReads, 1);
  await filter("Team").click();
  await expect(rows).toHaveCount(10);
  await expect(rows.filter({hasText: "Shared content 39"})).toHaveCount(1);
  await filter("All").click();
  await expect(rows).toHaveCount(11);
  await expect(rows.filter({hasText: "Shared content 38"})).toHaveCount(1);
  await expect(rows.filter({hasText: "Shared content 40"})).toHaveCount(1);
  await expect(rows.filter({hasText: "Shared content 39"})).toHaveCount(1);
  assert.ok(routeLog.some(input => input.action === "irc-read" && input.irc.route));

  await filter("Messages").click();
  await older.click();
  const retryHistory = page.locator("#repair-history");
  await expect(retryHistory).toBeVisible();
  projection = "strict-v1";
  await retryHistory.click();
  await expect(rows).toHaveText(["Fixture Direct input", "Fixture Direct reply"]);
  await expect(older).toBeHidden();
  assert.equal(olderReads, 2);
  await filter("Team").click();
  await expect(rows).toHaveCount(10);

  await picker.selectOption("implementer1");
  await filter("Messages").click();
  await expect(rows).toHaveCount(0);
  await expect(older).toBeHidden();
  await filter("Team").click();
  await expect(rows).toHaveCount(10);
  await expect(rows.filter({hasText: "Shared content 29"})).toHaveCount(0);
  assert.equal(forbiddenSessionReads, 0);
  projection = "";
  await page.goto(`${baseURL}/${slug}/?member=implementer0#codex`);
  await expect(page.locator("#conversation-connection")).toContainText("Couldn’t load the conversation.");
  await expect(rows).toHaveCount(0);
  console.log("Mounted member Messages and signed Team history retained their scopes and shared event identity");
}

async function checkProtectedMemberCaption(page, baseURL, slug) {
  const member = "implementer0";
  const scopes = {implementer0: "a".repeat(64), implementer1: "b".repeat(64)};
  const turn = "d".repeat(32), prior = "e".repeat(32);
  const settled = {kind: "agentMessage", itemId: `${prior}/0`, turnId: prior, turnStatus: "completed", text: "Closed peer reply"};
  const older = {...settled, itemId: `${prior}/1`, text: "Earlier peer reply"};
  const caption = {kind: "userMessage", itemId: "event/9/input_received", text: "Masked peer input"};
  const tool = {kind: "tool", itemId: "event/10/tool_started", turnId: turn, text: "Tool started", summary: "Tool", activity: {}};
  let stage = "active";
  await page.clock.install();
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/team-stats?**", route => {
    const address = new URL(route.request().url()).searchParams.get("member");
    const snapshot = {threadId: scopes[address], currentState: "working", currentTurnId: turn, observedAtMs: Date.now()};
    return route.fulfill({json: {members: [{address, snapshot}]}});
  });
  await page.route("**/team-thread?**", route => {
    const query = new URL(route.request().url()).searchParams;
    const address = query.get("member"), threadId = scopes[address];
    assert.ok(threadId);
    assert.equal(route.request().headers()["x-workspace-conversation-scope"], threadId);
    const earlier = query.has("cursor");
    if (address === member && !earlier && stage === "retry") {
      return route.fulfill({status: 503, headers: {"X-Workspace-History-Retry": "1"}, json: {}});
    }
    const hasOlder = address === member && !earlier;
    const entries = address !== member ? [{...settled, text: "Other peer reply"}] : earlier ? [older] :
      stage === "sealed" ? [settled, {...caption, turnId: turn, turnStatus: "completed"}, {...tool, turnStatus: "completed"}] :
        [settled, caption, tool];
    return route.fulfill({json: {member: address, transcript: {threadId, entries, status: "unknown", hasOlder,
      olderCursor: hasOlder ? "fixture-older" : null}}});
  });
  const refresh = async (next, status) => {
    stage = next;
    const reply = page.waitForResponse(response => response.url().includes(`/team-thread?member=${member}`) &&
      !new URL(response.url()).searchParams.has("cursor") && response.status() === status);
    await page.clock.fastForward(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    assert.equal(await (await reply).finished(), null);
  };
  await page.goto(`${baseURL}/${slug}/?member=${member}#codex`);
  const picker = page.locator("#codex-member");
  const rows = page.locator("#transcript .message"), input = page.locator('[data-transcript-entry-key="event/9/input_received"]');
  await expect(picker).toHaveValue(member);
  await page.getByRole("tab", {name: "All", exact: true}).click();
  await expect(rows).toHaveText(["Closed peer reply", "Masked peer input", "Tool started"]);
  await page.getByRole("tab", {name: "Messages", exact: true}).click();
  await expect(rows).toHaveText(["Closed peer reply", "Masked peer input"]);
  await page.getByRole("button", {name: "Load older", exact: true}).click();
  await expect(rows).toHaveText(["Earlier peer reply", "Closed peer reply", "Masked peer input"]);
  await picker.selectOption("implementer1");
  await expect(rows).toHaveText(["Other peer reply"]);
  await expect(input).toHaveCount(0);
  await picker.selectOption(member);
  await expect(input).toHaveCount(1);
  await refresh("retry", 503);
  await expect(input).toHaveCount(0);
  await expect(rows).toContainText(["Closed peer reply"]);
  await refresh("active", 200);
  await expect(input).toHaveCount(1);
  await refresh("sealed", 200);
  await page.getByRole("tab", {name: "All", exact: true}).click();
  await expect(rows).toHaveText(["Closed peer reply", "Masked peer input", "Tool started"]);
  await expect(input).toHaveCount(1);
}

async function checkProtectedWholeFork(page, baseURL, slug) {
  page.setDefaultTimeout(5000);
  const calls = [];
  const scope = "a".repeat(64), rootScope = "e".repeat(64), lead = "3".repeat(32);
  const history = (threadId, status) => ({threadId, status, entries: [], hasOlder: false, olderCursor: null});
  const activity = threadId => ({threadId, currentState: "idle", currentTurnId: "", observedAtMs: Date.now()});
  await page.route("**/thread/page**", route => route.fulfill({json: history(lead, "idle")}));
  await page.route("**/activity", route => route.fulfill({json: activity(lead)}));
  await page.route("**/queue", route => route.fulfill({json: []}));
  await page.route("**/team-thread?**", route => route.fulfill({json: {
    member: "implementer0", transcript: history(scope, "unknown"),
  }}));
  await page.route("**/team-stats?**", route => route.fulfill({json: {
    members: [{address: "implementer0", snapshot: activity(scope)}],
  }}));
  await page.route("**/api/sessions/*/fork", route => {
    const request = route.request();
    calls.push({url: request.url(), scope: request.headers()["x-workspace-conversation-scope"], body: request.postDataJSON()});
    if (calls.length === 2) return route.fulfill({status: 202, json: {state: "held", url: "/fork-fixture/"}});
    return route.fulfill({status: 409, json: {error: "Session fork is unavailable."}});
  });
  await page.goto(`${baseURL}/${slug}/`);
  const picker = page.locator("#codex-member"), fork = page.locator("#fork-open"), dialog = page.locator("#fork-dialog");
  const submit = dialog.getByRole("button", {name: "Create fork"}), privacy = dialog.getByLabel("Sensitive session");
  for (const address of ["lead", "implementer0"]) {
    await picker.selectOption(address);
    await page.locator("#session-actions-toggle").click();
    await fork.click();
    await expect(dialog.getByRole("heading", {name: "Fork session", exact: true})).toBeVisible();
    await expect(dialog).toContainText("Each keeps their own verified conversation and settings.");
    await expect(privacy).toBeChecked();
    await expect(privacy).toBeDisabled();
    await dialog.getByLabel("Short name").fill("fork-fixture");
    await submit.click();
    await expect(dialog.locator("#fork-progress")).toContainText(address === "lead" ?
      "Session fork is unavailable." : "Submit the same destination again");
    await expect(privacy).toBeDisabled();
    await dialog.getByRole("button", {name: "Cancel"}).click();
  }
  assert.deepEqual(calls, Array(2).fill({url: `${baseURL}/api/sessions/${slug}/fork`, scope: rootScope,
    body: {name: "fork-fixture", creationDate: "2026-12-18", browserNotificationsEnabled: true, sensitive: true, wholeSession: true}}));
  await page.goto(`${baseURL}/${slug}/?member=reviewer0#codex`);
  await expect(fork).toBeHidden();
}

async function checkProtectedMemberDirect(page, baseURL, slug) {
  const scopes = {implementer0: "a".repeat(64), implementer1: "b".repeat(64)};
  const offers = {implementer0: "1".repeat(64), implementer1: "2".repeat(64)};
  const lead = "3".repeat(32);
  const calls = [];
  const refusedMessage = "Original member draft with a lost refusal";
  const refusedCalls = [], publishRefusal = Promise.withResolvers();
  await page.clock.install();
  let firstHistoryDenied = false, secondHistory = "initial", earlierPages = 0, deliveredPages = 0;
  const firstSecondHistory = Promise.withResolvers(), deliveredSecondHistory = Promise.withResolvers();
  const earlierReply = Promise.withResolvers(), secondReceipt = Promise.withResolvers();
  const maskedSecondMessage = "Only <redacted:secret> member";
  const memberDelivery = () => ({
    sent: Promise.withResolvers(), delayed: Promise.withResolvers(), receipt: Promise.withResolvers(),
  });
  let firstMemberDelivery = memberDelivery();
  const history = (threadId, status) => ({threadId, status, entries: [], hasOlder: false, olderCursor: null});
  const activity = threadId => ({threadId, currentState: "idle", currentTurnId: "", observedAtMs: Date.now()});
  await page.route("**/thread/page**", route => route.fulfill({json: history(lead, "idle"),
    headers: {"X-Workspace-Send-Frontier": "f".repeat(64)}}));
  await page.route("**/activity", route => route.fulfill({json: activity(lead)}));
  await page.route("**/queue", route => route.fulfill({json: []}));
  const member = request => new URL(request.url()).searchParams.get("member");
  await page.route("**/team-thread?**", async route => {
    const address = member(route.request());
    const transcript = history(scopes[address], "unknown");
    if (address === "implementer0" && firstHistoryDenied) return route.fulfill({status: 404, json: {}});
    if (address === "implementer1") {
      const priorTurn = "3".repeat(32), turnId = "4".repeat(32), turnStatus = "completed";
      const stage = secondHistory;
      if (stage === "retry") {
        return route.fulfill({status: 503, headers: {"X-Workspace-History-Retry": "1"}, json: {}});
      }
      transcript.entries = [
        {itemId: "event/3/input_received", kind: "userMessage", text: "Only second member", turnId: priorTurn, turnStatus},
        {itemId: priorTurn + "/0", kind: "agentMessage", text: "Prior second member reply", turnId: priorTurn, turnStatus},
      ];
      if (stage !== "initial") {
        const earlierTurn = "5".repeat(32);
        transcript.entries.push(
          {itemId: "event/5/input_received", kind: "userMessage", text: maskedSecondMessage, turnId: earlierTurn, turnStatus},
          {itemId: earlierTurn + "/0", kind: "agentMessage", text: "Reply to earlier equal input", turnId: earlierTurn, turnStatus},
        );
      }
      const input = {itemId: "event/9/input_received", kind: "userMessage", text: maskedSecondMessage};
      if (stage === "caption") {
        deliveredPages++;
        transcript.entries.push(input);
        await deliveredSecondHistory.promise;
      } else if (stage === "sealed") {
        transcript.entries.push(
          {...input, turnId, turnStatus},
          {itemId: turnId + "/0", kind: "agentMessage", text: "Reply from second member", turnId, turnStatus},
        );
      } else if (stage === "earlier") {
        earlierPages++;
        await earlierReply.promise;
      } else {
        await firstSecondHistory.promise;
      }
    }
    return route.fulfill({json: {member: address, transcript}});
  });
  await page.route("**/team-stats?**", route => {
    const address = member(route.request());
    return route.fulfill({json: {members: [{address, snapshot: activity(scopes[address])}]},
      headers: {"X-Workspace-Send-Frontier": offers[address]}});
  });
  await page.route("**/message", async route => {
    const request = route.request(), address = new URL(request.url()).pathname.split("~")[1]?.split("/")[0];
    assert.ok(address in scopes);
    assert.equal(request.headers()["x-workspace-conversation-scope"], scopes[address]);
    assert.equal(request.headers()["x-workspace-send-frontier"], offers[address]);
    assert.equal(request.headers()["x-workspace-send-renewal"], undefined);
    const body = request.postDataJSON();
    calls.push({address, body});
    if (body.message === refusedMessage) {
      assert.equal(address, "implementer0");
      refusedCalls.push(body);
      if (!body.retry) return route.abort("connectionreset");
      const attempt = refusedCalls.length;
      if (attempt === 4) await publishRefusal.promise;
      const marker = attempt === 2 ? {} : {"X-Workspace-Member-Refusal": attempt === 3 ? "1, 1" : "1"};
      return route.fulfill({status: 503, headers: marker,
        json: {code: "message_not_sent", notSent: true, retryable: false}});
    }
    if (address === "implementer0") {
      if (body.retry) await firstMemberDelivery.receipt.promise;
      else {
        firstMemberDelivery.sent.resolve();
        await firstMemberDelivery.delayed.promise;
      }
    }
    if (address === "implementer1") await secondReceipt.promise;
    const anchor = address === "implementer1" ? 9 : body.retry ? 17 : 15;
    await route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": `event/${anchor}/input_received`},
      json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered: false}})
      .catch(error => { if (address !== "implementer0") throw error; });
  });
  await page.goto(`${baseURL}/${slug}/`);
  const picker = page.locator("#codex-member"), editor = page.locator("#message-form textarea");
  const send = page.getByRole("button", {name: "Send", exact: true});
  const check = page.locator(`${pendingRow}:not([data-receipt-state="accepted"])`)
    .getByRole("button", {name: "Check delivery", exact: true});
  const preview = page.locator(`${pendingRow} span`);
  const secondInput = page.locator('[data-transcript-entry-key="event/9/input_received"]');
  const selectFilter = name => page.locator(`#transcript-filters [data-transcript-filter="${name}"]`).evaluate(button => button.click());
  const recover = async stage => {
    secondHistory = stage;
    await page.clock.runFor(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    await page.clock.runFor(1);
  };
  await editor.fill("Lead draft");
  await picker.selectOption("implementer0");
  await expect(editor).toHaveValue("");
  await expect(page.locator("#interrupt")).toBeHidden();
  await expect(page.locator("#message-queue")).toBeHidden();
  await expect(page.locator("#codex-settings-open")).toBeHidden();
  await editor.fill("Only first member");
  await expect(send).toBeEnabled();
  await send.click();
  await firstMemberDelivery.sent.promise;
  await expect(preview).toHaveText("Only first member");
  // Keep the immediate receipt inside the shared selection recovery debounce.
  await page.clock.pauseAt(new Date(await page.evaluate(() => Date.now() + 50)));
  await picker.evaluate(select => {
    select.value = "implementer1";
    select.dispatchEvent(new Event("change", {bubbles: true}));
  });
  await page.clock.runFor(1);
  await expect(editor).toHaveValue("");
  await expect(page.locator("#codex-status")).toHaveText("Idle");
  await expect(preview).toHaveCount(0);
  await expect(check).toBeHidden();
  await editor.fill("Only second member");
  await expect(send).toBeDisabled();
  await editor.evaluate(input => input.form.requestSubmit());
  await expect(editor).toHaveValue("Only second member");
  await expect(check).toBeHidden();
  assert.equal(calls.length, 1, "Activity alone cannot submit before the first scoped Newest");
  firstSecondHistory.resolve();
  await expect(page.getByText("Prior second member reply", {exact: true})).toBeVisible();
  firstMemberDelivery.delayed.resolve();
  await recover("earlier");
  await expect.poll(() => earlierPages).toBe(1);
  await expect(send).toBeEnabled();
  await send.evaluate(button => button.click());
  await expect.poll(() => calls.filter(({address}) => address === "implementer1").length).toBe(1);
  await expect(preview).toHaveText("Only second member");
  earlierReply.resolve();
  await expect(page.getByText("Reply to earlier equal input", {exact: true})).toBeVisible();
  await expect(preview).toHaveText("Only second member");
  await expect(editor).toHaveValue("");
  await selectFilter("team");
  secondHistory = "caption";
  secondReceipt.resolve();
  await expect(editor).toHaveValue("");
  await expect(preview).toHaveText("Only second member");
  await page.clock.runFor(1);
  await expect.poll(() => deliveredPages).toBe(1);
  await expect(preview).toHaveText("Only second member");
  deliveredSecondHistory.resolve();
  await expect(preview).toHaveText(maskedSecondMessage);
  await expect(page.getByText("Reply from second member", {exact: true})).toHaveCount(0);
  await selectFilter("sessions");
  await expect(preview).toHaveText(maskedSecondMessage);
  await expect(page.getByText("Reply from second member", {exact: true})).toHaveCount(0);
  await selectFilter("messages");
  await expect(secondInput).toHaveText(maskedSecondMessage);
  await expect(preview).toHaveCount(0);
  assert.equal(deliveredPages, 1, "the receipt coalesces one Newest");
  await recover("retry");
  await expect(secondInput).toHaveCount(0);
  await expect(preview).toHaveText(maskedSecondMessage);
  await expect(editor).toHaveValue("");
  await recover("caption");
  await expect(secondInput).toHaveText(maskedSecondMessage);
  await expect(preview).toHaveCount(0);
  await recover("sealed");
  await expect(page.getByText("Reply from second member", {exact: true})).toBeVisible();
  await expect(page.locator("#transcript .message.user")).toHaveText(["Only second member", maskedSecondMessage, maskedSecondMessage]);
  await expect(preview).toHaveCount(0);
  await selectFilter("team");
  await expect(preview).toHaveCount(0);
  await selectFilter("messages");
  await page.clock.resume();
  await picker.selectOption("lead");
  await expect(editor).toHaveValue("Lead draft");
  await expect(check).toBeHidden();
  assert.equal(calls.length, 2, "the Lead view cannot look up a member's receipt");
  await picker.selectOption("implementer0");
  await driveReceiptChecks(page, () => calls.filter(({body}) => body.retry).length, 1);
  await expect(preview).toHaveText("Only first member");
  await expect(editor).toHaveValue("");
  await expect(check).toBeHidden();
  await expect(send).toBeDisabled();
  firstMemberDelivery.receipt.resolve();
  await expect(editor).toHaveValue("");
  await expect(check).toBeHidden();
  assert.deepEqual(calls.map(({address, body}) => [address, body.message, body.retry]), [
    ["implementer0", "Only first member", false],
    ["implementer1", "Only second member", false],
    ["implementer0", "Only first member", true],
  ]);
  assert.equal(calls[0].body.clientUserMessageId, calls[2].body.clientUserMessageId);
  assert.notEqual(calls[0].body.clientUserMessageId, calls[1].body.clientUserMessageId);
  await expect(preview).toHaveText("Only first member");
  firstHistoryDenied = true;
  await page.clock.fastForward(300);
  await page.evaluate(() => window.dispatchEvent(new Event("online")));
  await expect(page.locator("#conversation-connection")).toContainText("Couldn’t load the conversation.");
  await expect(preview).toHaveCount(0);
  firstHistoryDenied = false;
  await page.clock.fastForward(300);
  await page.evaluate(() => window.dispatchEvent(new Event("online")));

  firstMemberDelivery = memberDelivery();
  const edited = "Second attempt for first member";
  await editor.fill(edited);
  await expect(send).toBeEnabled();
  await send.click();
  await firstMemberDelivery.sent.promise;
  await editor.fill("Changed draft");
  await editor.fill(edited);
  await picker.selectOption("lead");
  await expect(editor).toHaveValue("Lead draft");
  firstMemberDelivery.delayed.resolve();
  await picker.selectOption("implementer0");
  await driveReceiptChecks(page, () => calls.filter(({body}) => body.retry).length, 2);
  const cancelled = calls.at(-1);
  const held = firstMemberDelivery.receipt;
  await picker.selectOption("lead");
  await expect(editor).toHaveValue("Lead draft");
  held.resolve();
  await page.clock.runFor(250);
  assert.equal(calls.filter(({body}) => body.retry).length, 2);
  firstMemberDelivery.receipt = Promise.withResolvers();
  await picker.selectOption("implementer0");
  await driveReceiptChecks(page, () => calls.filter(({body}) => body.retry).length, 3);
  assert.deepEqual(calls.at(-1), cancelled);
  firstMemberDelivery.receipt.resolve();
  await expect(check).toBeHidden();
  await expect(editor).toHaveValue(edited);
  assert.deepEqual(calls.filter(({body}) => !body.retry).map(({address, body}) => [address, body.message]), [
    ["implementer0", "Only first member"], ["implementer1", "Only second member"], ["implementer0", edited],
  ]);
  assert.equal(calls.at(-1).body.clientUserMessageId, calls.find(({body}) => !body.retry && body.message === edited).body.clientUserMessageId);
  assert.notEqual(calls.at(-1).body.clientUserMessageId, calls[0].body.clientUserMessageId);

  await editor.fill(refusedMessage);
  await expect(send).toBeEnabled();
  await send.click();
  await expect.poll(() => refusedCalls.length).toBe(1);
  await editor.fill("A newer member draft");
  await driveReceiptChecks(page, () => refusedCalls.length, 4);
  const refusedRow = page.locator(pendingRow).filter({hasText: refusedMessage});
  await expect(refusedRow).toHaveAttribute("data-receipt-state", "sending");
  await expect(refusedRow).toContainText("Sending…");
  publishRefusal.resolve();
  await expect(refusedRow).toHaveAttribute("data-receipt-state", "failed");
  await expect(refusedRow).toContainText("Not sent");
  await expect(editor).toHaveValue("A newer member draft");
  await page.clock.runFor(6000);
  assert.deepEqual(refusedCalls, [refusedCalls[0], ...Array(3).fill({...refusedCalls[0], retry: true})]);
  assert.equal(refusedCalls[0].retry, false);

  const sendsBeforeSeatReturn = calls.length;
  await picker.selectOption("lead");
  await expect(editor).toHaveValue("Lead draft");
  await picker.selectOption("implementer0");
  await expect(editor).toHaveValue("A newer member draft");
  assert.equal(calls.length, sendsBeforeSeatReturn);

  await page.goto(`${baseURL}/${slug}/?member-send-only=1`);
  await expect(editor).toBeHidden();
  await expect(page.locator("#interrupt")).toBeVisible();
  await picker.selectOption("implementer1");
  await expect(editor).toBeVisible();
  await expect(page.locator("#interrupt")).toBeHidden();
}

async function checkPostSendStop(page, baseURL, slug, order) {
  const turn = "a".repeat(32), sendFrontier = "b".repeat(64), stopFrontier = "c".repeat(32);
  const sends = [], stops = [];
  const historyReply = Promise.withResolvers(), activityReply = Promise.withResolvers();
  const delayed = ["delayed-headers", "delayed-body", "expired"].includes(order);
  const landingReply = Promise.withResolvers();
  let historyReads = 0, activityReads = 0, landingReads = 0;
  const noStop = () => {
    assert.equal(sends.length, 1);
    assert.deepEqual(stops, []);
  };
  const readOnly = {status: "idle", threadId: "fixture-thread", hasOlder: false, olderCursor: null,
    entries: [{turnId: turn, itemId: `${turn}/0`, kind: "agentMessage", text: "Last settled answer", turnStatus: "completed"}]};
  const activity = {currentState: "working", currentTurnId: turn};
  const stopOffer = {json: activity, headers: {"X-Workspace-Stop-Frontier": stopFrontier}};
  const withdrawOffer = order === "failed-activity" || order === "missing-offer";
  // A retry marked by the History endpoint retains the current read grant.
  // Unqualified failure and retirement exercise separate denial paths.
  const historyHold = {status: 503, json: {}, headers: {"X-Workspace-History-Retry": "1"}};
  const refusal = order === "retired" ? {status: 404, json: {code: "conversation_scope_retired"}} :
    order === "denied" ? {status: 404} : order === "unproved-history" ? {status: 503} : null;
  const heldStop = ["stop-json", "stop-expired", "stop-superseded"].includes(order);
  if (withdrawOffer) await page.clock.install();
  await page.addInitScript(({trackBody, holdOffer, trackStopTimeout, heldStop, supersedeStop}) => {
    const fetch = window.fetch;
    if (trackStopTimeout) {
      const timeout = AbortSignal.timeout;
      window.fixtureTimeouts = [];
      AbortSignal.timeout = milliseconds => {
        window.fixtureTimeouts.push(milliseconds);
        if (!heldStop || (milliseconds !== 35000 && milliseconds !== 65000)) return timeout(milliseconds);
        // Advance only the Stop deadline. Other browser polling runs on its
        // normal clock while the actual mounted click awaits JSON.
        const controller = new AbortController();
        let elapsed = 0;
        window.advanceStopDeadline = delta => {
          elapsed += delta;
          if (elapsed >= milliseconds) controller.abort(new DOMException("Stop deadline", "TimeoutError"));
        };
        return controller.signal;
      };
    }
    const bodyGate = holdOffer && Promise.withResolvers();
    if (bodyGate) window.releaseActivityBody = bodyGate.resolve;
    window.fetch = async (input, options) => {
      if (heldStop && String(input).endsWith("/interrupt")) {
        window.fixtureStopSignal = options.signal;
        const response = await fetch(input, options);
        const json = response.json.bind(response);
        response.json = async () => {
          const gate = Promise.withResolvers();
          const abort = () => gate.reject(options.signal.reason);
          window.releaseStopJSON = gate.resolve;
          if (!supersedeStop) options.signal.addEventListener("abort", abort, {once: true});
          try {
            await gate.promise;
            return await json();
          } finally {
            options.signal.removeEventListener("abort", abort);
            window.fixtureStopJSONFinished = true;
          }
        };
        return response;
      }
      if (!String(input).endsWith("/activity")) return fetch(input, options);
      window.fixtureActivitySignal = options.signal;
      const read = window.fixtureActivityRead = {};
      const response = await fetch(input, options);
      if (trackBody) {
        read.status = response.status;
        const json = response.json.bind(response);
        response.json = async () => {
          read.reading = true;
          try {
            const value = await json();
            read.complete = true;
            if (bodyGate && response.headers.has("X-Workspace-Stop-Frontier")) {
              await bodyGate.promise;
              read.released = true;
            }
            return value;
          } catch (error) {
            read.error = error.name;
            throw error;
          }
        };
      }
      return response;
    };
  }, {trackBody: delayed || order === "scope-change-pending", holdOffer: order === "scope-change-pending",
    trackStopTimeout: order === "click" || heldStop, heldStop, supersedeStop: order === "stop-superseded"});
  if (order === "unproved-history") {
    await page.route(`**/${slug}/`, async route => {
      if (!sends.length) return route.continue();
      landingReads++;
      await landingReply.promise;
      return route.fulfill({status: 503});
    });
  }
  await page.route(`**/codex/conversations/${slug}/thread/page`, async route => {
    if (!sends.length) return route.fulfill({json: readOnly, headers: {"X-Workspace-Send-Frontier": sendFrontier}});
    if (++historyReads > 1) return route.fulfill(withdrawOffer ? {json: readOnly} : refusal || historyHold);
    return route.fulfill(await historyReply.promise);
  });
  await page.route(`**/codex/conversations/${slug}/activity`, async route => {
    if (!sends.length && !heldStop) return route.fulfill({json: {currentState: "idle", currentTurnId: ""}});
    const headers = route.request().headers();
    assert.equal(headers["x-workspace-conversation-scope"], scope);
    if (++activityReads > 1) {
      if (order === "superseded") {
        return route.fulfill({...stopOffer, headers: {"X-Workspace-Stop-Frontier": "d".repeat(32)}});
      }
      return route.fulfill(order === "failed-activity" ? {status: 503} : {json: activity});
    }
    if (delayed) {
      return route.continue({headers: {...headers, "x-fixture-activity-delay": order}});
    }
    return route.fulfill(await activityReply.promise);
  });
  await page.route(`**/codex/conversations/${slug}/queue`, route => route.fulfill({json: [
    {id: "f".repeat(64), text: "Pending follow-up", editable: true},
  ]}));
  await page.route(`**/codex/conversations/${slug}/message`, route => {
    const request = route.request(), body = request.postDataJSON();
    const headers = request.headers();
    sends.push({body, scope: headers["x-workspace-conversation-scope"], frontier: headers["x-workspace-send-frontier"]});
    return route.fulfill({status: 202, json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered: false}});
  });
  await page.route(`**/codex/conversations/${slug}/interrupt`, route => {
    const request = route.request(), headers = request.headers();
    stops.push({method: request.method(), body: request.postDataJSON(), scope: headers["x-workspace-conversation-scope"],
      frontier: headers["x-workspace-stop-frontier"]});
    return route.fulfill({status: 202, json: {goalPaused: true, interrupted: true, idle: true}});
  });

  await page.goto(`${baseURL}/${slug}/`);
  const body = page.locator("body"), rows = page.locator("#transcript .message"), queue = page.locator("#queue-list li");
  const send = page.locator("#message-send"), stop = page.locator("#interrupt");
  const queueNext = page.locator("#message-queue");
  const draft = page.locator("#message-form textarea");
  const scope = await body.getAttribute("data-conversation-scope");
  await expect(body).toHaveAttribute("data-protected-composer", "true");
  await expect(rows).toHaveText("Last settled answer");
  await expect(stop).toBeDisabled();
  await expect(queue).toContainText("Pending follow-up");
  if (heldStop) {
    const status = page.locator("#message-stop-status");
    activityReply.resolve(stopOffer);
    await expect(stop).toBeEnabled();
    await stop.click();
    await expect.poll(() => page.evaluate(() => typeof window.releaseStopJSON)).toBe("function");
    await page.evaluate(() => window.advanceStopDeadline(36_000));
    assert.equal(await page.evaluate(() => window.fixtureStopSignal.aborted), false);
    await expect(status).toHaveText("Stopping…");
    if (order === "stop-expired") {
      await page.evaluate(() => window.advanceStopDeadline(28_999));
      assert.equal(await page.evaluate(() => window.fixtureStopSignal.aborted), false);
      await page.evaluate(() => window.advanceStopDeadline(1));
      await expect.poll(() => page.evaluate(() => window.fixtureStopSignal.reason?.name)).toBe("TimeoutError");
      await expect.poll(() => page.evaluate(() => window.fixtureStopJSONFinished)).toBe(true);
    } else {
      if (order === "stop-superseded") {
        await page.evaluate(() => { document.body.dataset.conversationScope = "0".repeat(64); });
        await expect.poll(() => page.evaluate(() => window.fixtureStopSignal.aborted)).toBe(true);
      }
      await page.evaluate(() => window.releaseStopJSON());
      await expect.poll(() => page.evaluate(() => window.fixtureStopJSONFinished)).toBe(true);
    }
    if (order === "stop-expired" || order === "stop-superseded") {
      await expect(status).not.toHaveText("Stop confirmed.");
    } else {
      await expect(status).toHaveText("Stop confirmed.");
    }
    await expect(stop).toBeDisabled();
    assert.deepEqual(stops, [{method: "POST", body: {}, scope, frontier: stopFrontier}]);
    assert.deepEqual(sends, []);
    console.log(`Mounted selected Stop: ${order} sent one exact scoped interrupt`);
    return;
  }
  await draft.fill("Start a turn");
  await send.click();
  await expect(page.locator("#message-submission-status")).toBeHidden();
  assert.equal(sends.length, 1);
  assert.equal(sends[0].scope, scope);
  assert.equal(sends[0].frontier, sendFrontier);
  assert.equal(sends[0].body.delivery, undefined);
  await expect.poll(() => historyReads > 0 && activityReads > 0).toBe(true);
  const observed = await page.evaluateHandle(() => window.fixtureActivitySignal);

  if (["activity-first", "click", "pause", "scope-change"].includes(order) || withdrawOffer) {
    activityReply.resolve(stopOffer);
    await expect(stop).toBeEnabled();
  }
  if (withdrawOffer) {
    historyReply.resolve({json: readOnly});
    await page.clock.fastForward(5_100);
    await expect.poll(() => activityReads).toBe(2);
    await expect(stop).toBeDisabled();
    noStop();
    console.log(`Mounted post-Send Stop: ${order} cleared the action`);
    return;
  }
  if (order === "pause") {
    await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent("pagehide")));
  } else if (order === "scope-change") {
    await page.evaluate(() => { document.body.dataset.conversationScope = "0".repeat(64); });
  } else if (order !== "click") {
    historyReply.resolve(refusal || historyHold);
  }

  if (order === "unproved-history") {
    try {
      await expect.poll(() => landingReads).toBe(1);
      await expect(page.locator("#transcript-entries[inert]")).toHaveCount(1);
      await expect(rows).toHaveText("Last settled answer");
      await expect.poll(() => observed.evaluate(signal => signal.reason?.name)).toBe("AbortError");
      activityReply.resolve(stopOffer);
      await expect(stop).toBeDisabled();
      noStop();
      console.log("Mounted post-Send Stop: unproved History fenced the action before rechecking the landing");
    } finally {
      landingReply.resolve();
    }
    return;
  }
  if (["retired", "denied", "scope-change"].includes(order)) {
    await expect(rows).toHaveCount(0);
    await expect(queue).toHaveCount(0);
  } else if (order !== "click") {
    if (order !== "pause") {
      // Wait until the browser has handled the retry before releasing Activity.
      await expect(page.locator("#conversation-connection")).toBeVisible();
      await expect(page.locator("#transcript-entries[inert]")).toHaveCount(0);
    }
    await expect(rows).toHaveText("Last settled answer");
    await expect(draft).toHaveValue("");
  }
  if (delayed || order === "superseded") {
    await expect.poll(() => historyReads).toBeGreaterThan(1);
    assert.equal(activityReads, 1, "history retry started another Activity");
  }
  const aborted = await observed.evaluate(signal => signal.aborted);
  if (order === "superseded" || delayed) {
    assert.equal(aborted, false, "history retry aborted the pending Activity");
  }
  const read = () => page.evaluate(() => window.fixtureActivityRead);
  if (order === "expired") {
    await expect.poll(() => observed.evaluate(signal => signal.reason?.name), {timeout: 7500}).toBe("TimeoutError");
    await expect.poll(read).toEqual({status: 200, reading: true, error: "AbortError"});
    await expect(stop).toBeDisabled();
    assert.equal(activityReads, 1);
    noStop();
    console.log("Mounted post-Send Stop: expired body never enabled Stop");
    return;
  }
  if (delayed) {
    await expect.poll(async () => (await read()).complete, {timeout: 6500}).toBe(true);
  } else if (order === "superseded") {
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    assert.equal(await observed.evaluate(signal => signal.aborted), false);
    assert.equal(activityReads, 1, "focus joins the outstanding activity read");
    activityReply.resolve(stopOffer);
    await expect(stop).toBeEnabled();
  } else if (order === "scope-change-pending") {
    activityReply.resolve(stopOffer);
    await expect.poll(async () => (await read()).complete).toBe(true);
    assert.equal(await observed.evaluate(signal => signal.aborted), false);
    await expect(stop).toBeDisabled();
    await page.evaluate(() => { document.body.dataset.conversationScope = "0".repeat(64); });
    await expect.poll(() => observed.evaluate(signal => signal.reason?.name)).toBe("AbortError");
    await page.evaluate(() => window.releaseActivityBody());
    await expect.poll(async () => (await read()).released).toBe(true);
    await expect(stop).toBeDisabled();
    noStop();
    console.log("Mounted post-Send Stop: completed old-scope offer did not enable Stop");
    return;
  }
  if (["history-first", "retired", "denied"].includes(order)) activityReply.resolve(stopOffer);
  if (["retired", "denied", "pause", "scope-change"].includes(order)) {
    if (order === "retired" || order === "denied") assert.equal(aborted, true);
    await expect(stop).toBeDisabled();
    noStop();
    console.log(`Mounted post-Send Stop: ${order} cleared the action`);
    return;
  }

  if (order !== "click") {
    assert.equal(aborted, false, `${order}: held history aborted the independent Activity request`);
    await expect(stop).toBeEnabled();
    await draft.fill("Keep this separate draft");
    await expect(send).toBeDisabled();
    await expect(queueNext).toBeDisabled();
  }
  const priorTimeouts = order === "click" ? await page.evaluate(() => window.fixtureTimeouts.length) : 0;
  await stop.click();
  await expect(page.locator("#message-stop-status")).toHaveText("Stop confirmed.");
  await expect(stop).toBeDisabled();
  if (order === "click") {
    assert((await page.evaluate(prior => window.fixtureTimeouts.slice(prior), priorTimeouts)).includes(65000));
  }
  assert.deepEqual(stops, [{method: "POST", body: {}, scope, frontier: stopFrontier}]);
  assert.equal(sends.length, 1);
  console.log(`Mounted post-Send Stop: ${order} sent one exact scoped interrupt`);
}

async function checkProtectedPlan(page, baseURL, slug) {
  const calls = [];
  const errors = [], newest = [];
  page.on("pageerror", error => errors.push(error.message));
  page.on("response", response => {
    if (response.url().endsWith("/thread/page")) newest.push(response.status());
  });
  let models = 0;
  await page.route("**/activity", route => route.fulfill({json: {currentState: "idle"}}));
  await page.route("**/api/models?provider=fixture-gateway", route => {
    models++;
    return route.fulfill({json: [{model: "fixture-model", isDefault: true, defaultReasoningEffort: "low",
      supportedReasoningEfforts: [{reasoningEffort: "low"}]}]});
  });
  await page.route("**/implement-plan", route => {
    const req = route.request(), body = req.postDataJSON();
    assert.equal(req.headers()["x-workspace-send-renewal"], undefined);
    calls.push({body, selection: req.headers()["x-workspace-plan-selection"]});
    if (body.action === "same") return route.fulfill({status: 409, json:{code:"message_pending", pending:true,
      clientUserMessageId:body.clientUserMessageId, delivery:""}});
    if (body.action === "recover" && !body.name) return route.fulfill({status: 202, json: {clientUserMessageId: body.clientUserMessageId, turnId: "", steered:false}});
    if (body.action === "new") return route.abort();
    return route.fulfill({status: 202, json:{requestId: body.clientUserMessageId, url: `/creations/${body.clientUserMessageId}/`}});
  });
  await page.route("**/creations/*/", route => route.fulfill({body:"Original creation status", contentType:"text/plain"}));
  await page.goto(`${baseURL}/${slug}/`);
  const select = page.getByRole("button", {name:"Use latest answer as plan", exact:true});
  const same = page.getByRole("button", {name:"Implement here", exact:true});
  const create = page.getByRole("button", {name:"New session…", exact:true});
  const check = page.getByRole("button", {name:"Check delivery", exact:true});
  try {
    await expect(page.getByText("Keep the exact answer.", {exact:true})).toBeVisible();
  } catch (error) {
    throw new Error(`Protected page responses: ${newest.join(", ")}. Browser errors: ${errors.join(", ")}.`, {cause: error});
  }
  const message = page.locator("#message-form textarea");
  await message.fill("Keep this independent draft");
  await expect(same).toBeHidden();
  await select.click();
  await expect(same).toBeFocused();
  await expect(message).toBeHidden();
  assert.equal(calls.length, 0, "selection dispatched implementation");
  await same.click();
  await expect.poll(() => calls.length).toBe(2);
  await expect(check).toBeHidden();
  assert.equal(calls.length, 2);
  assert.match(calls[0].selection, /^[0-9a-f]{64}$/);
  assert.deepEqual(calls[1], {...calls[0], body:{...calls[0].body, action:"recover"}});
  await expect(message).toHaveValue("Keep this independent draft");
  await select.click();
  await create.click();
  const dialog = page.locator("#plan-session-dialog");
  await expect(dialog.locator("#plan-session-source")).toHaveText("Keep the exact answer.");
  await dialog.getByLabel("Short name").fill("transfer");
  await expect(dialog.getByLabel("Lead model")).toHaveValue("fixture-model");
  assert.equal(models, 1);
  assert.equal(calls.length, 2, "opening the Plan dialog accepted a destination");
  const saved = await page.evaluate(() => JSON.stringify({...sessionStorage}));
  assert.equal(saved.includes("Keep the exact answer."), false);
  await dialog.getByRole("button", {name:"Create session", exact:true}).click();
  await expect(dialog.getByRole("button", {name:"Check delivery", exact:true})).toBeEnabled();
  assert.equal((await page.evaluate(() => JSON.stringify({...sessionStorage}))).includes("Keep the exact answer."), false);
  await dialog.getByRole("button", {name:"Check delivery", exact:true}).click();
  await expect(page.locator("body")).toContainText("Original creation status");
  assert.equal(calls[2].body.action, "new");
  assert.equal(calls[2].body.name, "transfer");
  assert.equal(calls[2].body.provider, "fixture-gateway");
  assert.equal(calls[2].body.model, "fixture-model");
  assert.equal(calls[2].body.reasoningEffort, "low");
  assert.equal(Object.hasOwn(calls[2].body, "planText"), false);
  assert.notEqual(calls[2].selection, calls[0].selection);
  assert.deepEqual(calls[3], {...calls[2], body:{...calls[2].body, action:"recover"}});
  assert.equal(models, 1);
}

async function checkWorkingFileHistory(page, baseURL, slug, historyFirst) {
  const workingInput = "event/15/input_received";
  const threadId = "a".repeat(32), turnId = "b".repeat(32), frontier = "c".repeat(64);
  const caption = historyFirst ? "" : "Compare the two fixture files";
  const fileNames = ["first-fixture.txt", "second-fixture.txt"];
  const projection = "X-Workspace-History-Projection";
  const oldInput = {itemId: "event/4/input_received", kind: "userMessage", text: caption || "Older prompt"};
  const oldAnswers = [0, 1].map(n => ({itemId: `${turnId}/${n}`, kind: "agentMessage", text: `Older answer ${n}`}));
  const workingTool = {itemId: "event/17/tool_started", kind: "tool", text: "Tool started", summary: "Tool", activity: {}};
  const submitted = Promise.withResolvers(), releaseReceipt = Promise.withResolvers();
  let requests = 0, stage = "idle", requestBody;
  const scopedFiles = scope => requestBody.attachmentIds.map((id, index) => ({
    id, name: fileNames[index], size: 12, state: "ready",
    downloadUrl: `/uploads/s-${slug}/${id}/content?conversationScope=${scope}`,
  }));

  page.setDefaultTimeout(5000);
  await page.clock.install();
  await page.route("**/activity", route => route.fulfill({json: {threadId,
    currentState: stage === "idle" || stage === "sealed" ? "idle" : "working",
    currentTurnId: stage === "idle" || stage === "sealed" ? "" : turnId, observedAtMs: Date.now()}}));
  await page.route("**/message", async route => {
    requests++;
    requestBody = route.request().postDataJSON();
    assert.equal(route.request().headers()["x-workspace-send-frontier"], frontier);
    assert.equal(requestBody.message, caption);
    assert.equal(requestBody.retry, false);
    assert.equal(new Set(requestBody.attachmentIds).size, 2);
    submitted.resolve();
    await releaseReceipt.promise;
    await route.fulfill({status: 202, headers: {"X-Workspace-Input-Event": workingInput},
      json: {clientUserMessageId: requestBody.clientUserMessageId, turnId: "", steered: false}});
  });
  await page.route("**/thread/page**", route => {
    const request = route.request(), scope = request.headers()["x-workspace-conversation-scope"];
    const earlier = new URL(request.url()).searchParams.has("cursor");
    const strict = stage === "held";
    const closed = row => ({...row, turnId, turnStatus: "completed"});
    let entries = earlier ? [oldInput] : oldAnswers;
    if (strict) entries = entries.map(closed);
    if (!earlier && (stage === "public" || stage === "sealed")) {
      entries = [...entries, {itemId: workingInput, kind: "userMessage",
        ...(caption ? {text: caption} : {}), attachments: scopedFiles(scope)}, workingTool];
    }
    const status = stage === "idle" || stage === "sealed" ? "idle" : "active";
    return route.fulfill({headers: {[projection]: strict ? "strict-v1" : "public-v1",
      ...(status === "idle" && !earlier ? {"X-Workspace-Send-Frontier": frontier} : {})},
    json: {threadId, status, entries, hasOlder: !earlier, olderCursor: earlier ? null : "older-files"}});
  });

  const row = page.locator(`#transcript-entries .message.user[data-transcript-entry-key="${workingInput}"]`);
  const preview = page.locator(pendingRow);
  const messagesTab = page.getByRole("tab", {name: "Messages", exact: true});
  const refresh = async () => {
    const pending = page.waitForResponse(response => response.url().endsWith("/thread/page"));
    await page.clock.fastForward(300);
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    assert.equal((await pending).status(), 200);
  };
  const expectFiles = async () => {
    const scope = await page.locator("body").getAttribute("data-conversation-scope");
    await expect(row).toHaveCount(1);
    await expect(row.getByRole("link")).toHaveText(fileNames);
    for (const [index, file] of scopedFiles(scope).entries()) {
      await expect(row.getByRole("link").nth(index)).toHaveAttribute("href", file.downloadUrl);
    }
    if (caption) await expect(row).toContainText(caption);
  };

  await page.goto(`${baseURL}/${slug}/`);
  await messagesTab.click();
  const send = page.getByRole("button", {name: "Send", exact: true});
  await page.getByRole("textbox", {name: "Message"}).fill(caption);
  // Selecting the hidden input directly bypasses the picker readiness gate.
  await expect(page.getByRole("button", {name: "Add attachments", exact: true})).toBeEnabled();
  await page.locator('#message-form input[type="file"]').setInputFiles(fileNames.map(name => ({
    name, mimeType: "text/plain", buffer: Buffer.from("Fixture data"),
  })));
  await expect(send).toBeEnabled();
  await send.click();
  await submitted.promise;
  await expect(preview.locator("span")).toHaveText(caption ? `${caption}\n2 files` : "2 files");
  await expect(modeLabel(preview, "Send")).toBeVisible();
  await expect(row).toHaveCount(0);
  const acceptance = page.waitForResponse(response => response.url().endsWith("/message"));
  if (!historyFirst) {
    stage = "held";
    releaseReceipt.resolve();
    assert.equal((await acceptance).status(), 202);
    await refresh();
    await expect(preview).toHaveAttribute("data-receipt-state", "accepted");
    await expect(page.locator("#transcript-entries .message.agent")).toHaveText(oldAnswers.map(entry => entry.text));
    await expect(row).toHaveCount(0);
    await page.reload();
    await expect(preview).toHaveAttribute("data-receipt-state", "accepted");
    await expect(preview.locator("span")).toHaveText(`${caption}\n2 files`);
    await expect(page.getByRole("textbox", {name: "Message"})).toHaveValue("");
    await expect(page.locator("#message-uploads .codex-attachment")).toHaveCount(0);
    const saved = await page.evaluate(id => {
      const target = document.body.dataset.protectedDirectKey;
      return JSON.parse(sessionStorage.getItem(`workspace-portal.protected-direct.${target}.accepted.${id}`));
    }, requestBody.clientUserMessageId);
    assert.deepEqual(saved.original.attachmentIds, requestBody.attachmentIds);
    const original = await page.evaluate(id => {
      const target = document.body.dataset.protectedDirectKey;
      return JSON.parse(sessionStorage.getItem(`workspace-portal.protected-direct.${target}.unresolved.${id}`));
    }, requestBody.clientUserMessageId);
    assert.deepEqual(original, saved.original);
    assert.equal(saved.anchor.id, workingInput);
    assert.equal(requests, 1, "reload neither issues nor looks up a saved accepted message");
  }
  await page.getByRole("tab", {name: "Activity", exact: true}).click();
  stage = "public";
  await refresh();
  await expect(page.locator("#transcript-entries .message")).toHaveText("Tool started");
  await expect(row).toHaveCount(0);
  await expect(preview).toHaveCount(1);
  await messagesTab.click();
  await expectFiles();
  if (historyFirst) {
    await expect(preview).toHaveAttribute("data-receipt-state", "sending");
    releaseReceipt.resolve();
    assert.equal((await acceptance).status(), 202);
    await expect(page.locator("#message-uploads .codex-attachment")).toHaveCount(0);
  }
  await expect(preview).toHaveCount(0);
  await page.getByRole("button", {name: "Load older"}).click();
  await expect(page.locator(`[data-transcript-entry-key="${oldInput.itemId}"]`)).toHaveCount(1);
  await expectFiles();
  await page.reload();
  await expectFiles();
  stage = "sealed";
  await refresh();
  await expectFiles();
  await expect(preview).toHaveCount(0);
  await expect.poll(() => page.evaluate(id => {
    const target = document.body.dataset.protectedDirectKey;
    return sessionStorage.getItem(`workspace-portal.protected-direct.${target}.accepted.${id}`);
  }, requestBody.clientUserMessageId)).toBeNull();
  assert.equal(await page.evaluate(id => {
    const target = document.body.dataset.protectedDirectKey;
    return sessionStorage.getItem(`workspace-portal.protected-direct.${target}.unresolved.${id}`);
  }, requestBody.clientUserMessageId), null);
  assert.equal(requests, 1);
}

async function checkFileDelivery(page, baseURL, slug) {
  const requests = [], uploads = [];
  const permitLookup = Promise.withResolvers();
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (path === `/codex/conversations/${slug}/message`) requests.push(request);
    if (path.startsWith(`/uploads/s-${slug}`) && request.method() !== "GET") uploads.push(request.method());
  });
  await page.route("**/message", async route => {
    if (route.request().postDataJSON().retry) await permitLookup.promise;
    return route.continue();
  });
  const replyToMessage = () => page.waitForResponse(response => response.url().endsWith("/message"));
  const send = page.getByRole("button", {name: "Send", exact: true});
  const check = page.getByRole("button", {name: "Check delivery", exact: true});
  // Keep the native fixture's two scripted contacts specific to Send and
  // passive delivery lookup while the mounted status uses its own lane.
  await page.route("**/activity", route => route.fulfill({json: {currentState: "idle", observedAtMs: Date.now()}}));
  await page.clock.install();
  let collectionReads = 0;
  const collectionPath = `/uploads/s-${slug}`;
  await page.route(url => url.pathname === collectionPath, route => {
    if (route.request().method() === "GET" && ++collectionReads === 1) {
      return route.fulfill({status: 423, json: {error: "File is unavailable"}});
    }
    return route.continue();
  });
  const locked = page.waitForResponse(response => new URL(response.url()).pathname === collectionPath && response.status() === 423);
  await page.goto(`${baseURL}/${slug}/`);
  await locked;
  const attachments = page.getByRole("button", {name: "Add attachments"});
  const message = page.getByRole("textbox", {name: "Message"});
  await expect(attachments).toHaveAttribute("aria-busy", "true");
  await expect(attachments).toBeDisabled();
  await expect(page.locator("#message-uploads")).toBeHidden();
  await expect(page.locator("#message-uploads .codex-attachment")).toHaveCount(0);
  await message.fill("Plain text stays available");
  await expect(send).toBeEnabled();
  assert.equal(requests.length, 0);
  await message.fill("");
  await page.clock.fastForward(2000);
  await expect(attachments).toBeEnabled();
  assert.equal(collectionReads, 2);
  await page.locator('#message-form input[type="file"]').setInputFiles({
    name: "fixture.txt", mimeType: "text/plain", buffer: Buffer.from("The original bytes"),
  });
  await expect(send).toBeEnabled();
  await expect(page.locator("#message-uploads .codex-attachment")).toContainText("fixture.txt");
  await expect(page.locator("#message-uploads .codex-attachment")).toContainText("Ready");
  await expect(page.getByRole("textbox", {name: "Message"})).toHaveValue("");
  const first = replyToMessage();
  await send.click();
  assert.equal((await first).status(), 409);
  const preview = page.locator(`${pendingRow} span`);
  await expect(preview).toHaveText("1 file");
  await expect(check).toBeHidden();
  const original = requests[0].postDataJSON();
  assert.equal(original.message, "");
  assert.equal(original.retry, false);
  assert.equal(original.attachmentIds.length, 1);
  assert.match(original.attachmentIds[0], /^[a-f0-9-]{36}$/);

  await message.fill("Keep this newer draft");
  const originalUploadOperations = [...uploads];
  const second = replyToMessage();
  await driveReceiptChecks(page, () => requests.length, 2);
  permitLookup.resolve();
  assert.equal((await second).status(), 202);
  await expect(page.locator("#message-submission-status")).toBeHidden();
  await expect(check).toBeHidden();
  await expect(page.getByRole("textbox", {name: "Message"})).toHaveValue("Keep this newer draft");
  assert.equal(requests.length, 2);
  assert.deepEqual(requests[1].postDataJSON(), {...original, retry: true});
  assert.equal(requests[1].headers()["x-workspace-send-frontier"], requests[0].headers()["x-workspace-send-frontier"]);
  assert.equal(requests[1].headers()["x-workspace-conversation-scope"], requests[0].headers()["x-workspace-conversation-scope"]);
  assert.equal(requests[1].headers()["x-workspace-send-renewal"], undefined);
  assert.deepEqual(uploads, originalUploadOperations, "passive receipt lookup did not prepare or upload files again");
  const fileLink = page.locator("#transcript").getByRole("link", {name: "fixture.txt", exact: true});
  await expect(fileLink).toHaveAttribute("href", new RegExp(
    `^/uploads/s-${slug}/${original.attachmentIds[0]}/content\\?conversationScope=[0-9a-f]{64}$`));
  await expect(preview).toHaveCount(0);
  await expect(page.locator("#transcript")).not.toContainText("Attached local files");
  console.log("Mounted file-only Send recovered its original attempt and rendered its scoped file link");
}

async function checkReadOnlyDelivery(page, baseURL, slug, attempt) {
  const url = `${baseURL}/${slug}/`;
  const messages = [];
  page.on("request", request => {
    if (new URL(request.url()).pathname === `/codex/conversations/${slug}/message`) messages.push(request);
  });
  const check = page.getByRole("button", {name: "Check delivery", exact: true});
  await page.goto(url);
  await expect(page.locator("#transcript .message")).toHaveCount(2);
  await expect(page.locator("#message-form, #message-send")).toHaveCount(0);
  await expect(page.locator("#codex-status")).toHaveText("Idle");
  await expect(check).toBeHidden();
  // Seed the durable attempt saved by the write-mode tab before the lost reply.
  await page.evaluate(async attempt => {
    const {createDurableAttemptStore} = await import("/codex/assets/conversation.js?v=46");
    const key = `workspace-portal.protected-direct.${document.body.dataset.protectedDirectKey}`;
    if (!createDurableAttemptStore({storage: sessionStorage, key, decode: (_id, value) => value}).store(attempt)) {
      throw new Error("could not save the fixture's original attempt");
    }
  }, attempt);
  const other = await page.context().newPage();
  await other.goto(url);
  await expect(other.locator("#transcript .message")).toHaveCount(2);
  await expect(other.getByRole("button", {name: "Check delivery", exact: true})).toBeHidden();
  await expect(other.locator(pendingRow)).toHaveCount(0);

  const reply = page.waitForResponse(response => response.url().endsWith("/message"));
  await page.reload();
  await expect(page.locator("#transcript .message")).toHaveCount(2);
  await expect(page.locator("#message-form, #message-send")).toHaveCount(0);
  assert.equal((await reply).status(), 202);
  await expect(page.locator("#message-submission-status")).toBeHidden();
  await expect(check).toBeHidden();
  assert.equal(messages.length, 1);
  assert.deepEqual(messages[0].postDataJSON(), {message: attempt.message, clientUserMessageId: attempt.id, retry: true});
  assert.equal(messages[0].headers()["x-workspace-send-frontier"], attempt.selection);
  assert.equal(messages[0].headers()["x-workspace-conversation-scope"], await page.locator("body").getAttribute("data-conversation-scope"));
  assert.equal(messages[0].headers()["x-workspace-send-renewal"], undefined);
  await page.reload();
  await expect(page.locator("#transcript .message")).toHaveCount(2);
  await expect(check).toBeHidden();
  assert.equal(messages.length, 1);
  console.log("Mounted read-only reload checked the exact issued attempt via HTTP and kept the other tab independent");
}

(async () => {
  const protectedSlug = process.argv[3];
  if (protectedSlug && /^layout-browser-return(?:-working-(narrow|wide))?$/.test(process.argv[4])) {
    const width = {"layout-browser-return-working-narrow": 300, "layout-browser-return-working-wide": 1100}[process.argv[4]];
    await checkProtectedBrowserReturn(baseURL, protectedSlug, process.env.FIREFOX_BINARY, width);
    return;
  }
  const nativeVisibility = ["timer-wake-send", "send-departure-hidden", "send-departure-pinned-hidden"].includes(process.argv[4]);
  const browser = nativeVisibility ? await firefox.launch({headless: true,
    ...(process.env.FIREFOX_BINARY ? {channel: "moz-firefox", executablePath: process.env.FIREFOX_BINARY} : {}),
    firefoxUserPrefs: {"focusmanager.testmode": false, "browser.link.open_newwindow": 3, "browser.link.open_newwindow.restriction": 0},
  }) : await chromium.launch({headless: true, channel: "chromium", ignoreDefaultArgs: ["--hide-scrollbars"]});
  try {
    if (protectedSlug && process.argv[4] === "layout-composer-offer-order") {
      await checkProtectedComposerOfferOrder(browser, baseURL, protectedSlug);
      return;
    }
    if (protectedSlug && process.argv[4]?.startsWith("send-departure-")) {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedSendDeparture(page, baseURL, protectedSlug, process.argv[4]);
      return;
    }
    if (protectedSlug && process.argv[4]?.startsWith("timer-wake-")) {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedWakeSend(page, baseURL, protectedSlug, process.argv[4]);
      return;
    }
    if (protectedSlug && process.argv[4] === "turns") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await page.goto(`${baseURL}/${protectedSlug}/`);
      const older = page.getByRole("button", {name: "Load older"});
      await expect(older).toBeEnabled();
      await expect(page.locator("#transcript .message")).toHaveCount(0);
      await older.click();
      await expect(page.locator("#transcript .message")).toHaveCount(3);
      await expect(page.getByText("Protected final", {exact: true})).toBeVisible();
      await expect(page.getByText("Failed request [masked]", {exact: true})).toBeVisible();
      await expect(page.locator("#transcript .message.agent")).toHaveCount(1);
      await page.getByRole("tab", {name: "All", exact: true}).click();
      await expect(page.locator("#transcript .message")).toHaveCount(5);
      await expect(page.getByText("Tool started", {exact: true})).toBeVisible();
      await expect(page.getByText("Tool finished", {exact: true})).toBeVisible();
      await expect(older).toBeHidden();
      console.log("Mounted coding-turn pager advanced from an empty group to completed and failed protected turns");
      return;
    }
    if (protectedSlug && process.argv[4] === "plan") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedPlan(page, baseURL, protectedSlug);
      return;
    }
    if (protectedSlug && process.argv[4] === "peer-status") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedPeerStatus(page, baseURL, protectedSlug);
      console.log("Mounted peer status preserves selected Activity and keeps Stop independent");
      return;
    }
    if (protectedSlug && process.argv[4] === "member-landing") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      const path = `${baseURL}/api/sessions/${protectedSlug}/team-thread?member=implementer0`;
      const scoped = [];
      await page.route(path, route => {
        const scope = route.request().headers()["x-workspace-conversation-scope"];
        scoped.push(scope);
        return route.fulfill({json: {member: "implementer0", transcript: {threadId: scope,
          status: "unknown", entries: [], hasOlder: false, olderCursor: null}}});
      });
      const sessionURL = `${baseURL}/${protectedSlug}/`;
      const target = `${sessionURL}?member=implementer0#codex`;
      const picker = page.locator("#codex-member");
      const checkMember = async pending => {
        await expect(picker).toHaveValue("implementer0");
        const optionScope = await picker.locator('option[value="implementer0"]').getAttribute("data-member-scope");
        assert.match(optionScope, /^[a-f0-9]{64}$/);
        const request = await pending;
        assert.ok(request, "Expected selected member History request");
        assert.equal(request.method(), "GET");
        assert.equal(request.headers()["x-workspace-conversation-scope"], optionScope);
        assert.notEqual(optionScope, await page.locator("body").getAttribute("data-conversation-scope"));
      };
      assert.equal((await page.goto(`${sessionURL}?tab=files`)).status(), 200);
      await expect(page.locator('[data-session-tab="files"]')).toHaveAttribute("aria-selected", "true");
      await page.locator('[data-session-tab="codex"]').click();
      await expect(page).toHaveURL(`${sessionURL}?tab=files#codex`);
      await Promise.all([
        checkMember(page.waitForRequest(path)),
        picker.selectOption("implementer0"),
      ]);
      const pickedURL = page.url();
      const reloadRequest = page.waitForRequest(path).catch(() => null);
      const reloaded = await page.reload();
      assert.equal(reloaded.status(), 200, `Reloading picker URL ${pickedURL}`);
      assert.equal(pickedURL, target);
      await checkMember(reloadRequest);
      await picker.selectOption("lead");
      await expect(page).toHaveURL(`${sessionURL}#codex`);
      assert.ok(scoped.length >= 2);
      return;
    }
    if (protectedSlug && process.argv[4] === "member") {
      for (const viewport of [{width: 1280, height: 720}, {width: 360, height: 844}]) {
        const page = await browser.newPage({ignoreHTTPSErrors: true, viewport});
        try { await checkProtectedMember(page, baseURL, protectedSlug); }
        finally { await page.close(); }
      }
      console.log("Mounted Member selector verified scoped History and Activity, stale replies, non-ready refusal and retained lead draft at both widths");
      const activityPage = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedActivityHistory(activityPage, baseURL, protectedSlug); }
      finally { await activityPage.close(); }
      console.log("Mounted Activity recovered Working counts and first peer Idle timing through scoped Newest");
      return;
    }
    if (protectedSlug && process.argv[4] === "member-irc") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedMemberIRC(page, baseURL, protectedSlug);
      return;
    }
    if (protectedSlug && process.argv[4] === "irc-lookup") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedIRCLookup(page, baseURL, protectedSlug);
      return;
    }
    if (protectedSlug && process.argv[4] === "member-direct") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedMemberDirect(page, baseURL, protectedSlug);
      console.log("Mounted member Send and receipt lookup stayed on the selected conversation");
      return;
    }
    if (protectedSlug && process.argv[4] === "member-caption") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedMemberCaption(page, baseURL, protectedSlug);
      console.log("Mounted member caption used one stable row across open, retry and seal");
      return;
    }
    if (protectedSlug && process.argv[4] === "whole-fork") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedWholeFork(page, baseURL, protectedSlug);
      console.log("Mounted lead and member use the same whole-session dialog and root grant");
      return;
    }
    if (protectedSlug && process.argv[4] === "public-v1") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkPublicHistory(page, baseURL, protectedSlug); }
      finally { await page.close(); }
      const tools = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedToolDisclosures(tools, baseURL, protectedSlug); }
      finally { await tools.close(); }
      return;
    }
    if (protectedSlug && process.argv[4] === "tool-details") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedToolDisclosures(page, baseURL, protectedSlug, true); }
      finally { await page.close(); }
      return;
    }
    if (protectedSlug && process.argv[4] === "renewable-fifo") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedRenewableSend(page, baseURL, protectedSlug); }
      finally { await page.close(); }
      for (const options of [
        {firstActive: true, nextActive: false}, // A pinned Steer cannot become a Direct.
        {firstActive: true, nextActive: true}, // A fresh offer for the same turn can renew it.
        {firstActive: false, nextActive: true},
        {firstActive: false, nextActive: true, rearm: true},
        {firstActive: false, nextActive: false, sameOffer: true},
      ]) {
        const race = await browser.newPage({ignoreHTTPSErrors: true});
        try { await checkProtectedSendRace(race, baseURL, protectedSlug, options); }
        finally { await race.close(); }
      }
      const timer = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedTimerWaiting(timer, baseURL, protectedSlug); }
      finally { await timer.close(); }
      return;
    }
    if (protectedSlug && process.argv[4] === "automatic-send") {
      for (const scenario of ["legacy", "pending", "drop", "late-winner", "owner", "storage", "refused"]) {
        const page = await browser.newPage({ignoreHTTPSErrors: true});
        try {
          await checkProtectedAutomaticSend(page, baseURL, protectedSlug, scenario);
          console.log(`Mounted automatic Send ${scenario} passed`);
        }
        finally { await page.close(); }
      }
      console.log("Mounted automatic Send recovery, FIFO, Drop, owner and storage checks passed");
      return;
    }
    if (protectedSlug && process.argv[4]?.startsWith("normal-return-")) {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedNormalReturn(page, baseURL, protectedSlug, process.argv[4].slice("normal-return-".length)); }
      finally { await page.close(); }
      return;
    }
    if (protectedSlug && process.argv[4]?.startsWith("automatic-send-")) {
      const scenario = process.argv[4].slice("automatic-send-".length);
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedAutomaticSend(page, baseURL, protectedSlug, scenario); }
      finally { await page.close(); }
      return;
    }
    if (protectedSlug && process.argv[4]?.startsWith("steady-transcript-")) {
      const size = process.argv[4] === "steady-transcript-short" ? 16 : 80;
      const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 1050, height: 844}});
      try { await checkProtectedTranscriptStability(page, baseURL, protectedSlug, size); }
      finally { await page.close(); }
      return;
    }
    if (protectedSlug && process.argv[4]?.startsWith("layout-")) {
      const scenario = process.argv[4];
      if (scenario === "layout-loading") {
        for (const sameRoster of [true, false]) {
          const page = await browser.newPage({ignoreHTTPSErrors: true});
          try { await checkProtectedLoadingAndRegrant(page, baseURL, protectedSlug, sameRoster); }
          finally { await page.close(); }
        }
        console.log("Mounted loading and same/changed-roster regrant passed");
        return;
      }
      const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 390, height: 844}});
      try {
        if (scenario === "layout-queue-wait") await checkProtectedQueueWait(page, baseURL, protectedSlug);
        else if (scenario === "layout-queue-return") await checkProtectedLocalQueueReturn(page, baseURL, protectedSlug);
        else {
          assert.ok(["layout-queue-receipt-first", "layout-queue-history-first"].includes(scenario));
          await checkProtectedQueueLayout(page, baseURL, protectedSlug, scenario === "layout-queue-history-first");
        }
        console.log(`Mounted ${scenario} passed`);
      } finally { await page.close(); }
      return;
    }
    if (protectedSlug && process.argv[4] === "ordinary-recovery") {
      for (const [outcome, nextInput, edited] of [["input_received", true], ["steering_added"],
        ["future_turn_queued"], ["input_received", false], ["future_turn_queued", false, true]]) {
        const page = await browser.newPage({ignoreHTTPSErrors: true});
        try { await checkOrdinaryRecoverySend(page, baseURL, protectedSlug, outcome, nextInput, edited); }
        finally { await page.close(); }
      }
      const fifo = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedFIFO(fifo, baseURL, protectedSlug); }
      finally { await fifo.close(); }
      console.log("Ordinary Send, original-ID recovery and independent FIFO handoff passed");
      return;
    }
    if (protectedSlug && process.argv[4] === "tabs-room-clock") {
      const failures = [];
      for (const [mode, stepped] of [
        ["fast", false], ["status-timeout", false], ["read-timeout", true],
        ["view", false], ["pause", true], ["authority", true], ["combined", false], ["combined", true],
      ]) {
        const page = await browser.newPage({ignoreHTTPSErrors: true});
        try { await checkProtectedRoomClock(page, baseURL, protectedSlug, mode, stepped); }
        catch (error) { failures.push({mode, stepped}); console.error(error); }
        finally { await page.close(); }
      }
      assert.deepEqual(failures, [], "mounted Room clock controls failed");
      return;
    }
    if (protectedSlug && process.argv[4] === "read-steps") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedReadSteps(page, baseURL, protectedSlug);
      return;
    }
    if (protectedSlug && process.argv[4] === "tabs-room-reconnect") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedRoomReconnect(page, baseURL, protectedSlug); }
      finally { await page.unrouteAll({behavior: "ignoreErrors"}); await page.close(); }
      return;
    }
    if (protectedSlug && ["tabs", "tabs-history-hold", "tabs-member-return-hold", "tabs-earlier-history-hold", "tabs-seat-return"].includes(process.argv[4])) {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedTabRetention(page, baseURL, protectedSlug, process.argv[4]);
      return;
    }
    if (protectedSlug && process.argv[4]?.startsWith("durable-composer-discovery-")) {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkComposerDiscoveryOrder(page, baseURL, protectedSlug, process.argv[4].slice("durable-composer-discovery-".length)); }
      finally { await page.unrouteAll({behavior: "wait"}); await page.close(); }
      console.log("Mounted legacy Composer waits kept their original route and order");
      return;
    }
    if (protectedSlug && process.argv[4] === "durable-composer-active") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedDurableActiveComposer(page, baseURL, protectedSlug); }
      finally { await page.unrouteAll({behavior: "wait"}); await page.close(); }
      console.log("Mounted gated Composer FIFO, exact Queue handoff and legacy fallback passed");
      return;
    }
    if (protectedSlug && process.argv[4]?.startsWith("durable-composer")) {
      await checkProtectedDurableComposer(browser, baseURL, protectedSlug, process.argv[4]);
      return;
    }
    if (protectedSlug && process.argv[4] === "selected-stop") {
      for (const order of ["stop-json", "stop-expired", "stop-superseded"]) {
        const page = await browser.newPage({ignoreHTTPSErrors: true});
        try { await checkPostSendStop(page, baseURL, protectedSlug, order); }
        finally { await page.close(); }
      }
      return;
    }
    if (protectedSlug && process.argv[4] === "composer") {
      const previews = await browser.newPage({ignoreHTTPSErrors: true});
      try { await checkProtectedPendingLead(previews, baseURL, protectedSlug); }
      finally { await previews.close(); }
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      await checkProtectedComposer(page, baseURL, protectedSlug);
      await page.close();
      const failures = [];
      for (const order of ["click", "history-first", "activity-first", "retired", "denied", "unproved-history",
        "scope-change", "pause", "failed-activity", "missing-offer", "delayed-headers", "delayed-body", "expired", "superseded", "scope-change-pending"]) {
        const page = await browser.newPage({ignoreHTTPSErrors: true});
        try { await checkPostSendStop(page, baseURL, protectedSlug, order); }
        catch (error) { failures.push(order); console.error(order, error); }
        finally { await page.close(); }
      }
      assert.deepEqual(failures, [], "mounted post-Send Stop controls failed");
      return;
    }
    if (protectedSlug && process.argv[4] === "direct-files") {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      for (const historyFirst of [false, true]) {
        const workingPage = await browser.newPage({ignoreHTTPSErrors: true});
        try { await checkWorkingFileHistory(workingPage, baseURL, protectedSlug, historyFirst); }
        finally { await workingPage.close(); }
      }
      await checkFileDelivery(page, baseURL, protectedSlug);
      return;
    }
    if (protectedSlug && process.argv[4] === "direct-read") {
      const [id, message, selection] = process.argv.slice(5);
      const context = await browser.newContext({ignoreHTTPSErrors: true});
      await checkReadOnlyDelivery(await context.newPage(), baseURL, protectedSlug, {id, message, selection});
      return;
    }
    if (protectedSlug && process.argv[4] === "direct") {
      await checkDirectComposer(browser, baseURL, protectedSlug);
      return;
    }
    const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 1280, height: 720}});
    if (protectedSlug) {
      const path = `/codex/conversations/${protectedSlug}/thread/page`;
      const observePage = older => page.waitForResponse(response => {
        const url = new URL(response.url());
        return url.pathname === path && url.searchParams.has("cursor") === older;
      });
      const newest = observePage(false);
      await page.goto(`${baseURL}/${protectedSlug}/`);
      assert.equal((await newest).status(), 200);
      assert.match((await newest).headers()["x-workspace-send-frontier"], /^[0-9a-f]{64}$/);
      await expect(page.locator("#transcript .message")).toHaveCount(2);
      await expect(page.locator("#transcript .message").last()).toContainText("Latest answer [masked]");
      await expect(page.locator("#message-form")).toHaveCount(0);
      const older = observePage(true);
      await page.getByRole("button", {name: "Load older"}).click();
      assert.equal((await older).status(), 200);
      assert.equal((await older).headers()["x-workspace-send-frontier"], undefined);
      await expect(page.locator("#transcript .message")).toHaveCount(4);
      await expect(page.locator("#transcript .message").nth(1)).toContainText("Original answer [masked]");
      await expect(page.getByRole("button", {name: "Load older"})).toBeHidden();
      // Continue through the mounted shell and pinned client with pages tall
      // enough that prepending rows moves a visible anchor without correction.
      const nativeThread = (await (await newest).json()).threadId;
      const pairRange = (first, last) => Array.from({length: last - first + 1}, (_, index) => {
        const n = first + index;
        return [
          {itemId: `event/${n * 3}/input_received`, kind: "userMessage", text: `Prompt ${n}`},
          {itemId: n.toString(16).padStart(32, "0") + "/0", kind: "agentMessage", text: `Answer ${n}`},
        ];
      }).flat();
      let repairing = false, expired = false;
      await page.route(url => url.pathname === path, route => {
        const cursor = new URL(route.request().url()).searchParams.get("cursor");
        const olderCursor = cursor ? null : expired ? "repair" : "older";
        if (cursor === "older" && repairing) {
          expired = true;
          return route.fulfill({status: 409, json: {code: "transcript_cursor_expired"}});
        }
        const entries = cursor === "older" ? pairRange(1, 15) : cursor === "repair" ? pairRange(1, 32) :
          expired ? pairRange(33, 50) : pairRange(16, 32);
        return route.fulfill({json: {threadId: nativeThread, status: "idle", entries, hasOlder: olderCursor !== null, olderCursor}});
      });
      const log = page.locator("#transcript");
      const messages = log.locator(".message");
      const load = page.getByRole("button", {name: "Load older"});
      const repair = page.getByRole("button", {name: "Retry history"});
      const openTall = async () => {
        await page.reload();
        await expect(messages).toHaveCount(34);
      };
      const rememberAnchor = async top => log.evaluate((node, scrollTop) => {
        node.scrollTop = scrollTop;
        const origin = node.getBoundingClientRect().top;
        const row = [...node.querySelectorAll(".message")].find(entry => entry.getBoundingClientRect().bottom > origin);
        assertAnchor(row);
        window.fixtureAnchor = {row, offset: row.getBoundingClientRect().top - origin};
        function assertAnchor(row) { if (!row || node.scrollTop <= 0) throw new Error("Protected transcript must scroll"); }
      }, top);
      const verifyAnchor = async () => {
        const {retained, shift} = await log.evaluate(node => {
          const {row, offset} = window.fixtureAnchor;
          return {retained: row.isConnected, shift: row.getBoundingClientRect().top - node.getBoundingClientRect().top - offset};
        });
        assert.equal(retained, true, "protected paging replaced the visible row");
        assert(Math.abs(shift) < 8, `protected paging shifted the visible row by ${shift}px`);
      };
      await openTall();
      await expect(load).not.toBeInViewport();
      await rememberAnchor(520);
      await expect(load).not.toBeInViewport();
      // A late prepend must also preserve the reader's mid-page position.
      await load.dispatchEvent("click");
      await expect(messages).toHaveCount(64);
      await verifyAnchor();

      repairing = true;
      await openTall();
      await log.evaluate(node => { node.scrollTop = 0; });
      await expect(load).toBeInViewport();
      await load.click();
      await expect(repair).toBeVisible();
      await expect(messages).toHaveCount(70);
      await rememberAnchor(await messages.nth(38).evaluate(node => node.offsetTop));
      await repair.click();
      await expect(messages).toHaveCount(100);
      await verifyAnchor();
      console.log("Mounted protected paging retained the exact server pages and anchored tall Older and repair updates");
      return;
    }
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    let newest = items(201, 300), mode = "", metadataPending = true, pageReads = 0;
    let olderReads = 0, failSecond = true, smallPage = false, holdFirstOlder = true;
    let repairScenario = false, failRepair = true, repairReads = 0, concurrentGap = false;
    let releaseQueue, releaseFirstOlder, releaseSecondError, holdQueue = true;
    await page.route("**/api/sessions/example/**", async route => {
      const path = new URL(route.request().url());
      const operation = path.pathname.split("/").at(-1);
      const json = (value, status = 200) => route.fulfill({status, contentType: "application/json", body: JSON.stringify(value)});
      if (path.pathname.endsWith("/thread/page")) {
        pageReads++;
        const cursor = path.searchParams.get("cursor");
        if (cursor === "repair-one") {
          repairReads++;
          if (failRepair) {
            failRepair = false;
            return json({error: "Repair read failed"}, 503);
          }
          return json({threadId: "thread-1", status: "idle", latestTurnId: "turn-1",
            entries: concurrentGap ? items(300, 399) : items(301, 400),
            hasOlder: true, olderCursor: "repair-two",
            collaborationMode: mode, metadataPending});
        }
        if (cursor) olderReads++;
        if (cursor === "older-one" && holdFirstOlder) {
          await new Promise(resolve => { releaseFirstOlder = resolve; });
        }
        if (cursor === "older-one" && concurrentGap) return json({error: "Older read failed"}, 503);
        if (cursor === "older-two" && failSecond) {
          await new Promise(resolve => { releaseSecondError = resolve; });
          failSecond = false;
          return json({error: "History read failed"}, 503);
        }
        const entries = cursor === "older-one" ? items(101, 200) : cursor === "older-two" ? items(1, 100) :
          smallPage ? items(201, 201) : newest;
        assert(entries.length <= 100, "fixture pages must respect the shipped reader's 100-entry limit");
        return json({threadId: "thread-1", status: "idle", latestTurnId: "turn-1", entries,
          hasOlder: cursor !== "older-two", olderCursor: cursor === "older-one" ? "older-two" :
            cursor === "older-two" ? null : repairScenario ? "repair-one" : "older-one",
          collaborationMode: mode, metadataPending});
      }
      if (operation === "thread") return json({error: "Unexpected full transcript read"}, 503);
      if (operation === "reconcile") {
        if (holdQueue) {
          await new Promise(resolve => { releaseQueue = resolve; });
          holdQueue = false;
        }
        return json({ok: true});
      }
      if (operation === "queue") return json([]);
      if (operation === "pending") return json({error: "Pending read unavailable"}, 503);
      if (operation === "activity") return json({currentState: "idle", workingMs: 0, waitingMs: 0, coverageComplete: true});
      return route.continue();
    });
    await page.goto(baseURL + "/example/#codex");
    await expect(page.locator("#transcript .message")).toHaveCount(100);
    await expect(page.locator("#codex-status")).toHaveText("idle");
    await expect(page.locator("#codex-mode-status")).toHaveText("Checking mode…");
    await expect(page.locator("#plan-actions")).toBeHidden();
    await expect(page.locator("#pending-status")).toContainText("Requests could not be refreshed");
    await expect.poll(() => Boolean(releaseQueue)).toBe(true);
    releaseQueue();
    assert.equal(await page.locator("#load-older").count(), 0);
    assert.equal(olderReads, 0);
    await page.evaluate(() => {
      const log = document.getElementById("transcript");
      log.scrollTop = 150;
    });
    await page.waitForTimeout(150);
    assert.equal(olderReads, 0, "programmatic scroll must not load history");
    await page.locator('[data-transcript-filter="all"]').click();
    await page.locator('[data-transcript-filter="messages"]').click();
    await page.setViewportSize({width: 1270, height: 710});
    await page.waitForTimeout(50);
    await page.locator("#transcript").hover();
    await page.evaluate(() => {
      const log = document.getElementById("transcript");
      log.scrollTop = 260;
    });
    await page.waitForTimeout(50);
    assert.equal(olderReads, 0, "filter and resize restoration must not load history");
    const wheelStart = await page.locator("#transcript").evaluate(node => ({
      top: node.scrollTop, height: node.clientHeight, content: node.scrollHeight,
    }));
    assert(wheelStart.content > wheelStart.height, "wheel fixture must be scrollable");
    assert.equal(wheelStart.top, 260, "wheel fixture must start above the top threshold");
    await page.mouse.wheel(0, -120);
    await expect.poll(() => olderReads).toBe(1);
    assert((await page.locator("#transcript").evaluate(node => node.scrollTop)) <= 200,
      "native wheel scrolling must cross the top threshold");
    await expect(page.locator("#history-status")).toHaveText("Loading earlier messages…");
    assert.equal(await page.locator("#history-controls").evaluate(node => getComputedStyle(node).justifyContent), "center");
    const historyLayout = await page.evaluate(() => {
      const notice = document.getElementById("history-controls"), log = document.getElementById("transcript");
      const noticeBox = notice.getBoundingClientRect(), logBox = log.getBoundingClientRect();
      return {position: getComputedStyle(notice).position, noticeHeight: noticeBox.height,
        noticeBottom: noticeBox.bottom, transcriptTop: logBox.top, transcriptHeight: logBox.height};
    });
    assert.equal(historyLayout.position, "static", JSON.stringify(historyLayout));
    assert(historyLayout.noticeHeight > 0 && historyLayout.transcriptHeight > 0, JSON.stringify(historyLayout));
    assert(historyLayout.noticeBottom <= historyLayout.transcriptTop + 1,
      "history loading must occupy normal layout space above, without covering the transcript: " + JSON.stringify(historyLayout));
    await page.mouse.wheel(0, -120);
    assert.equal(olderReads, 1, "one in-flight older read is allowed");
    await page.locator("#transcript").evaluate(node => new Promise(resolve => {
      let quiet;
      const settled = () => { node.removeEventListener("scroll", onScroll); resolve(); };
      const onScroll = () => { clearTimeout(quiet); quiet = setTimeout(settled, 150); };
      node.addEventListener("scroll", onScroll, {passive: true});
      quiet = setTimeout(settled, 150);
    }));
    assert.equal(olderReads, 1, "settling the held scroll must not queue another read");
    await page.evaluate(() => {
      const log = document.getElementById("transcript");
      const anchor = [...log.querySelectorAll(".message")].find(node =>
        node.getBoundingClientRect().bottom > log.getBoundingClientRect().top);
      window.pagingAnchor = {node: anchor,
        offset: anchor.getBoundingClientRect().top - log.getBoundingClientRect().top};
    });
    await page.waitForTimeout(50);
    assert.equal(await page.evaluate(() => window.pagingAnchor.node.getBoundingClientRect().top -
      document.getElementById("transcript").getBoundingClientRect().top),
      await page.evaluate(() => window.pagingAnchor.offset), "held loading must preserve the within-transcript anchor");
    releaseFirstOlder();
    holdFirstOlder = false;
    await expect(page.locator("#transcript .message")).toHaveCount(200);
    const anchorShift = await page.evaluate(() => ({
      same: [...document.querySelectorAll("#transcript .message")].some(node => node === window.pagingAnchor.node),
      shift: Math.abs(window.pagingAnchor.node.getBoundingClientRect().top -
        document.getElementById("transcript").getBoundingClientRect().top - window.pagingAnchor.offset),
    }));
    assert.equal(anchorShift.same, true);
    assert(anchorShift.shift < 8, `older page moved the scroll anchor by ${anchorShift.shift}px`);
    await page.waitForTimeout(150);
    assert.equal(olderReads, 1, "prepending must not start another read");
    await page.evaluate(() => { document.getElementById("transcript").scrollTop = 0; });
    await page.waitForTimeout(150);
    assert.equal(olderReads, 1, "programmatic return to top must not load history");
    await page.mouse.wheel(0, -120);
    await expect.poll(() => olderReads).toBe(2);
    await expect(page.locator("#history-status")).toHaveText("Loading earlier messages…");
    await page.evaluate(() => {
      const log = document.getElementById("transcript");
      const anchor = [...log.querySelectorAll(".message")].find(node =>
        node.getBoundingClientRect().bottom > log.getBoundingClientRect().top);
      window.retryAnchor = {node: anchor,
        offset: anchor.getBoundingClientRect().top - log.getBoundingClientRect().top};
    });
    releaseSecondError();
    await expect(page.locator("#history-status")).toContainText("Earlier messages could not be loaded");
    assert(await page.evaluate(() => window.retryAnchor.node.isConnected), "error must retain the same message node");
    assert((await page.evaluate(() => Math.abs(window.retryAnchor.node.getBoundingClientRect().top -
      document.getElementById("transcript").getBoundingClientRect().top - window.retryAnchor.offset))) < 8,
      "error status moved the within-transcript scroll anchor");
    await expect(page.locator("#repair-history")).toBeVisible();
    await page.mouse.wheel(0, -120);
    assert.equal(olderReads, 2, "failure must pause automatic reads");
    newest = items(202, 301); mode = "plan"; metadataPending = false;
    await page.evaluate(() => fetch("/fixture/refresh"));
    await expect(page.locator("#transcript .message")).toHaveCount(201);
    await expect(page.locator("#codex-mode-status")).toBeHidden();
    await expect(page.locator("#repair-history")).toBeVisible();
    assert.equal(olderReads, 2, "newest refresh must not retry a failed older page");
    await page.locator("#repair-history").click();
    await expect(page.locator("#transcript .message")).toHaveCount(301);
    assert.equal(olderReads, 3, "Retry must repeat the failed older cursor");
    assert(await page.evaluate(() => window.retryAnchor.node.isConnected), "retry must retain the same message node");
    assert((await page.evaluate(() => Math.abs(window.retryAnchor.node.getBoundingClientRect().top -
      document.getElementById("transcript").getBoundingClientRect().top - window.retryAnchor.offset))) < 8,
      "retry prepend moved the within-transcript scroll anchor");
    await expect(page.locator("#repair-history")).toBeHidden();
    await page.evaluate(() => { document.getElementById("transcript").scrollTop = 0; });
    await page.mouse.wheel(0, -120);
    assert.equal(olderReads, 3, "exhausted history must not request another page");
    assert.equal(await page.evaluate(() => [...document.querySelectorAll("#transcript .message")]
      .some(node => node === window.pagingAnchor.node)), true);
    repairScenario = true; newest = items(401, 500);
    await page.evaluate(() => fetch("/fixture/refresh"));
    await expect.poll(() => repairReads).toBe(1);
    await expect(page.locator("#repair-history")).toBeHidden();
    await page.evaluate(() => {
      Object.defineProperty(document, "hidden", {configurable: true, value: true});
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await page.waitForTimeout(2500);
    assert.equal(repairReads, 1, "background tabs must pause failed automatic repair");
    await page.evaluate(() => {
      Object.defineProperty(document, "hidden", {configurable: true, value: false});
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await expect.poll(() => repairReads).toBe(2);
    await expect(page.locator("#repair-history")).toBeHidden();
    await expect(page.locator("#transcript .message")).toHaveCount(500);
    repairScenario = false;
    smallPage = true;
    await page.reload();
    await expect(page.locator("#transcript .message")).toHaveCount(1);
    assert.equal(await page.locator("#transcript").evaluate(node => node.scrollHeight <= node.clientHeight), true);
    const beforeKeyboard = olderReads;
    await page.locator("#transcript").focus();
    await page.keyboard.press("ArrowUp");
    await expect(page.locator("#transcript .message")).toHaveCount(101);
    assert.equal(olderReads, beforeKeyboard + 1, "upward key at a non-scrollable top loads history");
    await page.reload();
    await expect(page.locator("#transcript .message")).toHaveCount(1);
    const beforeTouch = olderReads;
    const touchBox = await page.locator("#transcript").boundingBox();
    const cdp = await page.context().newCDPSession(page);
    const touchX = Math.round(touchBox.x + touchBox.width / 2);
    const touchY = Math.round(touchBox.y + touchBox.height / 2);
    await cdp.send("Input.dispatchTouchEvent", {type: "touchStart", touchPoints: [{x: touchX, y: touchY, id: 1}]});
    await cdp.send("Input.dispatchTouchEvent", {type: "touchMove", touchPoints: [{x: touchX, y: touchY + 60, id: 1}]});
    await cdp.send("Input.dispatchTouchEvent", {type: "touchEnd", touchPoints: []});
    await expect(page.locator("#transcript .message")).toHaveCount(101);
    assert.equal(olderReads, beforeTouch + 1, "upward touch movement loads one page");
    await cdp.detach();
    smallPage = false; holdFirstOlder = true;
    await page.reload();
    await expect(page.locator("#transcript .message")).toHaveCount(100);
    const beforeScrollbar = olderReads;
    const scrollbar = await page.locator("#transcript").evaluate(node => {
      node.scrollTop = 400;
      const box = node.getBoundingClientRect();
      const thumbHeight = Math.max(20, node.clientHeight * node.clientHeight / node.scrollHeight);
      const fraction = node.scrollTop / (node.scrollHeight - node.clientHeight);
      return {x: box.right - 2, y: box.top + fraction * (node.clientHeight - thumbHeight) + thumbHeight / 2,
        top: box.top, gutter: node.offsetWidth - node.clientWidth};
    });
    assert(scrollbar.gutter > 0, "native scrollbar must be visible for the drag test");
    await page.mouse.move(scrollbar.x, scrollbar.y);
    await page.mouse.down();
    await page.mouse.move(scrollbar.x, scrollbar.top + 2, {steps: 8});
    await page.mouse.up();
    await expect.poll(() => page.locator("#transcript").evaluate(node => node.scrollTop)).toBeLessThanOrEqual(200);
    await expect.poll(() => olderReads).toBe(beforeScrollbar + 1);
    releaseFirstOlder();
    holdFirstOlder = false;
    await expect(page.locator("#transcript .message")).toHaveCount(200);
    concurrentGap = true; repairScenario = false; newest = items(201, 300); holdFirstOlder = true;
    await page.reload();
    await expect(page.locator("#transcript .message")).toHaveCount(100);
    const beforeGapOlder = olderReads, beforeGapRepair = repairReads;
    await page.locator("#transcript").hover();
    await page.waitForTimeout(50);
    await page.evaluate(() => { document.getElementById("transcript").scrollTop = 0; });
    await page.waitForTimeout(50);
    const gapStart = await page.locator("#transcript").evaluate(node => ({
      top: node.scrollTop, height: node.clientHeight, content: node.scrollHeight,
    }));
    assert(gapStart.height > 0 && gapStart.content > gapStart.height,
      "concurrent-gap fixture needs a visible, scrollable transcript");
    assert.equal(gapStart.top, 0, "concurrent-gap wheel must start at the settled transcript top");
    await page.mouse.wheel(0, -120);
    await expect.poll(() => olderReads).toBe(beforeGapOlder + 1);
    repairScenario = true; newest = items(400, 499);
    await page.evaluate(() => fetch("/fixture/refresh"));
    await expect(page.locator("#transcript .message")).toHaveCount(200);
    releaseFirstOlder();
    await expect(page.locator("#history-status")).toContainText("Earlier messages could not be loaded");
    await page.waitForTimeout(250);
    assert.equal(repairReads, beforeGapRepair, "queued repair must stop after the older read fails");
    assert.equal(olderReads, beforeGapOlder + 1, "failed older read must not restart automatically");
    await expect(page.locator("#repair-history")).toBeVisible();
    await page.locator("#repair-history").click();
    await expect.poll(() => repairReads).toBe(beforeGapRepair + 1);
    await expect(page.locator("#transcript .message")).toHaveCount(299);
    // Keep the reader paused while changes arrive in different projections.
    concurrentGap = false; repairScenario = false; newest = items(201, 300);
    await page.reload(); await expect(page.locator("#transcript .message")).toHaveCount(100);
    const fresh = async () => {
      await Promise.all([page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/thread/page")),
        page.evaluate(() => fetch("/fixture/refresh"))]);
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    };
    const pause = async () => page.locator("#transcript").evaluate(log => {
      log.scrollTop = 400;
      log.dispatchEvent(new WheelEvent("wheel", {deltaY: -1}));
    });
    const badge = page.locator("#new-output");
    await pause();
    const tool = {turnId: "turn-1", itemId: "unread-tool", kind: "commandExecution", text: "$ check", details: "closed old output"};
    const team = {turnId: "turn-1", itemId: "unread-team", kind: "agentMessage", text: "Hidden team report",
      communication: {kind: "team", from: "implementer0", to: "lead"}};
    newest = [...newest.slice(2), tool, team]; await fresh(); await expect(badge).toBeHidden();
    newest = newest.map(entry => entry.itemId === "item-300" ? {...entry, text: "Visible streaming output"} : entry);
    await fresh(); await expect(page.locator("#transcript-entries")).toContainText("Visible streaming output");
    await expect(badge).toBeVisible();
    newest = newest.map(entry => entry.itemId === tool.itemId ? {...entry, details: "another hidden body"} : entry);
    await fresh(); await expect(badge).toBeVisible();
    await page.locator('[data-transcript-filter="activity"]').click(); await expect(badge).toBeHidden();
    await page.locator('[data-transcript-filter="messages"]').click(); await expect(badge).toBeVisible();
    await badge.click(); await expect(badge).toBeHidden(); await pause();
    newest = newest.map(entry => entry.itemId === "item-300" ? {...entry, timestamp: "2026-10-24T12:34:00Z",
      clientUserMessageDigest: "a".repeat(64), internalMetadata: "not displayed"} : entry);
    await fresh(); await expect(badge).toBeHidden();
    await page.locator('[data-transcript-filter="all"]').click(); await pause();
    newest = newest.map(entry => entry.itemId === tool.itemId ? {...entry, details: "closed details changed"} : entry);
    await fresh(); await expect(badge).toBeHidden();
    newest = newest.map(entry => entry.itemId === tool.itemId ? {...entry, text: "$ visible summary changed"} : entry);
    await fresh(); await expect(badge).toBeVisible();
    await badge.click();
    const disclosure = page.locator('.message').filter({hasText: "$ visible summary changed"}).locator("details");
    await disclosure.locator("summary").click(); await pause();
    newest = newest.map(entry => entry.itemId === tool.itemId ? {...entry, details: "open details changed"} : entry);
    await fresh(); await expect(badge).toBeVisible();
    await badge.click(); await pause();
    await page.getByRole("tab", {name: "Settings", exact: true}).click();
    await expect(page.locator("#codex")).not.toHaveClass(/active/);
    newest = newest.map(entry => entry.itemId === "item-300" ? {...entry, text: "Output while section hidden"} : entry);
    await fresh();
    await expect(page.locator("#transcript-entries")).toContainText("Output while section hidden");
    await expect(badge).not.toHaveAttribute("hidden");
    await page.locator("#session-tab-codex").click();
    await expect(page.locator("#transcript-entries")).toContainText("Output while section hidden");
    await expect(badge).toBeVisible();
    await badge.click(); await expect(badge).toBeHidden();
    assert(pageReads >= 5);
    assert.deepEqual(errors, []);
    console.log("automatic paging, retry, anchor, exhaustion, keyboard and independent lanes passed");
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
