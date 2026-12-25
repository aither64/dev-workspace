"use strict";
const assert = require("node:assert/strict"), fs = require("node:fs"), path = require("node:path");
const {createHash} = require("node:crypto");
const {chromium, expect} = require("@playwright/test");
const baseURL = process.argv[2], capture = process.env.PORTAL_RETRY_SCREENSHOTS;
const modesOnly = process.env.PORTAL_CODEX_MESSAGE_MODES_ONLY === "1";
const discoveryOnly = process.env.PORTAL_CODEX_MESSAGE_DISCOVERY_ONLY === "1";
const freshSendOnly = process.env.PORTAL_CODEX_FRESH_SEND_ONLY === "1";
const previewChatWords = process.env.PORTAL_CODEX_PREVIEW_CHAT_WORDS === "1";
const digest = text => createHash("sha256").update(text).digest("hex");
(async () => {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    for (const member of [false, true]) {
      const context = await browser.newContext({ignoreHTTPSErrors: true,
        viewport: member ? {width: 390, height: 844} : {width: 1440, height: 1000}});
      const page = await context.newPage(), sends = [], queuedBodies = [], errors = [], held = [], readHolds = [], discovery = [];
      const discoveryCursors = [], fixtureCursor = "a".repeat(48), reconnectedCursor = "b".repeat(48);
      const allocations = [], messageRequestTimes = [];
      let allocationRequests = 0;
      const threadId = member ? "member-thread" : "thread-1", label = member ? "mobile" : "desktop";
      let entries = [], holdReads = false, holdAck = true, ackCount = 0, interruptCount = 0, queueCount = 0;
      let discoveryReply, lost = false, validationRefusal = null, phase = "startup", transientRefusals = 0;
      let threadReads = 0, threadResponses = 0, streamHints = 0, lastTranscript = null;
      const acknowledged = new Map(), failedAcknowledgements = new Map();
      let lateLookupReply = false;
      let threadStatus = freshSendOnly && !member ? "idle" : "active", denyHistory = false, latestTurnId = "turn-1";
      const nativeQueue = [];
      const transcriptTimeline = [];
      const uploadTimeline = [];
      const traceUpload = (event, detail = {}) => {
        uploadTimeline.push({sequence: (uploadTimeline.at(-1)?.sequence || 0) + 1, event, phase, ...detail});
        if (uploadTimeline.length > 100) uploadTimeline.shift();
      };
      const trace = (event, detail = {}) => {
        transcriptTimeline.push({event, phase, ...detail});
        if (transcriptTimeline.length > 100) transcriptTimeline.shift();
      };
      page.on("pageerror", error => errors.push(error.message));
      page.on("request", request => {
        const pathname = new URL(request.url()).pathname;
        if (pathname.startsWith("/uploads/")) traceUpload("request", {path: pathname, method: request.method()});
      });
      page.on("response", response => {
        const pathname = new URL(response.url()).pathname;
        if (pathname.startsWith("/uploads/")) traceUpload("response", {path: pathname, status: response.status()});
      });
      page.on("requestfailed", request => {
        const pathname = new URL(request.url()).pathname;
        if (pathname.startsWith("/uploads/")) traceUpload("request-failed", {path: pathname, error: request.failure()?.errorText});
      });
      await page.addInitScript(freshSend => {
        if (freshSend) {
          window.fixtureAllocations = 0;
          window.fixtureAllocationFailures = 0;
          window.fixtureAllocationAborts = 0;
          const fetch = window.fetch;
          window.fetch = async (path, options) => {
            const allocation = options?.headers?.["X-Workspace-Message-Discovery"] === "fresh";
            if (allocation) options.signal.addEventListener("abort", () => { window.fixtureAllocationAborts++; }, {once: true});
            const response = await fetch(path, options);
            if (allocation && !response.ok) setTimeout(() => { window.fixtureAllocationFailures++; }, 0);
            if (allocation) {
              const read = response.json.bind(response);
              response.json = async () => {
                const value = await read();
                // Observe completion after the caller has processed the JSON.
                setTimeout(() => { window.fixtureAllocations++; }, 0);
                return value;
              };
            }
            return response;
          };
        }
        window.EventSource = class {
          constructor() {window.composerFixtureEvents = this; queueMicrotask(() => this.onopen?.());}
          addEventListener() {} close() {}
        };
        const set = Storage.prototype.setItem, get = Storage.prototype.getItem;
        Storage.prototype.setItem = function(key, value) {
          const fault = window.composerFault;
          if (fault === "write" && key.startsWith("workspace-portal.send-attempt.")) throw new Error("Fixture write failure");
          if (fault === "detach" && key.startsWith("workspace-portal.upload-draft.") && value === "[]") throw new Error("Fixture detach failure");
          set.call(this, key, value);
          if (fault === "readback" && key.startsWith("workspace-portal.send-attempt.")) window.composerFaultKey = key;
        };
        Storage.prototype.getItem = function(key) {
          if (window.composerFault === "readback" && key === window.composerFaultKey) return null;
          return get.call(this, key);
        };
      }, freshSendOnly);
      const serve = async route => {
        const operation = new URL(route.request().url()).pathname.split("/").at(-1);
        const json = (data, status = 200) => route.fulfill({status, json: data});
        if (operation === "thread" || operation === "page") {
          const read = ++threadReads;
          trace("request", {read, held: holdReads});
          if (holdReads) await new Promise(resolve => readHolds.push(resolve));
          if (denyHistory) return json({error: "Fixture History access denied"}, 403);
          const payload = {threadId, latestTurnId, status: threadStatus, collaborationMode: "default",
            model: "model-1", reasoningEffort: "medium", entries, hasOlder: false};
          lastTranscript = {read, response: ++threadResponses, identities: entries.filter(entry => entry.clientUserMessageId)
            .map(entry => ({id: entry.clientUserMessageId, digest: entry.clientUserMessageDigest}))};
          trace("fulfill", lastTranscript);
          return json(payload);
        }
        if (operation === "pending") return json([]);
        if (operation === "discovery") {
          assert.equal(route.request().method(), "GET");
          assert.equal(route.request().postData(), null);
          assert.match(route.request().headers()["x-workspace-worker-condition"], new RegExp(`^[a-f0-9]{64}/${threadId}$`));
          const discoveryHeader = route.request().headers()["x-workspace-message-discovery"];
          if (discoveryHeader === "fresh") {
            allocationRequests++;
            await new Promise(resolve => allocations.push(async (ids, status = 200) => {
              try { await json({clientUserMessageIds: ids}, status); }
              finally { resolve(); }
            }));
            return;
          }
          discoveryCursors.push(discoveryHeader);
          await new Promise(resolve => discovery.push(async (result = {complete: true}, status = 200, next = fixtureCursor) => {
            try {
              if (!status) await route.abort("failed");
              else if (result?.complete === false) {
                await route.fulfill({status, json: result, headers: {"X-Workspace-Message-Discovery": next}});
              } else await json(result, status);
            } catch (_) { /* A retired delivery read can lose its response. */ }
            resolve();
          }));
          return;
        }
        if (operation === "queue" && route.request().method() === "GET") return json(nativeQueue);
        if (operation === "queue") {
          queueCount++; queuedBodies.push(route.request().postDataJSON());
          if (validationRefusal) {const error = validationRefusal; validationRefusal = null; return json(error, 400);}
          if (modesOnly) {
            const body = queuedBodies.at(-1), id = "queued-" + body.clientUserMessageId;
            await new Promise(resolve => held.push(resolve));
            nativeQueue.push({id, text: body.message});
            return json(nativeQueue.at(-1), 202);
          }
          return json({queued: true});
        }
        if (operation === "message-ack") {
          ackCount++;
          const attempts = route.request().postDataJSON().acknowledgements;
          if (holdAck) {
            for (const {clientUserMessageId, digest} of attempts) failedAcknowledgements.set(clientUserMessageId, digest);
            return json({error: "Fixture acknowledgment unavailable"}, 503);
          }
          for (const {clientUserMessageId, digest} of attempts) acknowledged.set(clientUserMessageId, digest);
          return json({acknowledgedClientUserMessageIds: attempts.map(row => row.clientUserMessageId)});
        }
        if (operation === "message") {
          if (freshSendOnly) messageRequestTimes.push(performance.now());
          const body = route.request().postDataJSON(); sends.push({body, url: route.request().url(), condition: route.request().headers()["x-workspace-worker-condition"],
            discovery: route.request().headers()["x-workspace-message-discovery"]});
          if (validationRefusal) {const error = validationRefusal; validationRefusal = null; return json(error, 400);}
          if (!freshSendOnly || !body.message.startsWith("Consume hint ")) {
            await new Promise(resolve => held.push(resolve));
          }
          if (discoveryReply) {
            const progress = discoveryReply;
            discoveryReply = null;
            return route.fulfill({status: 409, json: {code: "message_delivery_unknown", notSent: false},
              headers: {"X-Workspace-Message-Discovery": progress}});
          }
          if (body.message === "Transient ordered retry" && transientRefusals > 0) {
            transientRefusals--;
            return json({code: "message_not_sent", notSent: true, retryable: true, error: "Connection was unavailable"}, 503);
          }
          if (body.message === "Accepted while the response was unavailable") {
            if (!route.request().headers()["x-workspace-worker-condition"]) return json({error: "Service unavailable"}, 503);
            // The browser may already have canceled this response after History won.
            await json({turnId: "turn-1", clientUserMessageId: body.clientUserMessageId}, 202).catch(() => {});
            lateLookupReply = true;
            return;
          }
          if (modesOnly && body.message === "Restore this pending input") {
            if (route.request().headers()["x-workspace-worker-condition"]) {
              return json({error: "Fixture has no confirmed receipt"}, 503).catch(() => {});
            }
            return json({code: "message_delivery_unknown", error: "Delivery could not be confirmed."}, 409).catch(() => {});
          }
          if (modesOnly && body.message === "Plain waiting input") {
            return json({turnId: "turn-1", clientUserMessageId: body.clientUserMessageId, steered: false}, 202);
          }
          if (modesOnly && body.message === "Queued by the confirmed receipt") {
            return json({queuedSubmissionId: "accepted-" + body.clientUserMessageId,
              turnId: "", clientUserMessageId: body.clientUserMessageId, steered: !previewChatWords}, 202);
          }
          if (lost) {lost = false; return route.abort("failed");}
          return json({turnId: "turn-1", clientUserMessageId: body.clientUserMessageId,
            steered: !freshSendOnly || threadStatus === "active"}, 202);
        }
        if (operation === "interrupt") {interruptCount++; return json({ok: true});}
        if (operation === "reconcile") return json({ok: true});
        if (operation === "activity") return json({currentState: "working", coverageComplete: true});
        if (operation === "details") return json({repositoriesHTML: "", artifactsHTML: "", interactive: true,
          readyMembers: ["implementer0"], recovery: {state: "active"}});
        return route.continue();
      };
      await page.route("**/api/sessions/example/**", serve);
      await page.route("**/codex/conversations/**", serve);
      if (discoveryOnly || freshSendOnly) await page.route("**/example/**", async route => {
        if (new URL(route.request().url()).pathname !== "/example/") return route.fallback();
        const response = await route.fetch({ignoreHTTPSErrors: true});
        await route.fulfill({response, body: (await response.text()).replace('<body class="session-body"',
          `<body data-codex-message-discovery="true"${freshSendOnly ? ' data-codex-fresh-send="true"' : ""} class="session-body"`)});
      });
      const prompt = page.locator("#message-form textarea[name=message]"), send = page.locator("#message-send");
      const rows = page.locator("#message-receipts .message-receipt");
      const row = text => rows.filter({has: page.locator("span", {hasText: text})});
      const draftKey = `workspace-portal.upload-draft.example.${threadId}`;
      const stored = () => page.evaluate(thread => Object.keys(sessionStorage)
        .filter(key => key.startsWith(`workspace-portal.send-attempt.example.${thread}.`))
        .map(key => ({...JSON.parse(sessionStorage.getItem(key)), id: key.split(".").at(-1)})), threadId);
      const release = () => {assert(held.length, "message request reached barrier"); held.shift()();};
      const refresh = async (identity = null) => {
        const before = threadResponses;
        trace("stream-hint", {hint: ++streamHints});
        await page.evaluate(() => window.composerFixtureEvents.onmessage());
        await expect.poll(() => threadResponses).toBeGreaterThan(before);
        if (identity) await expect.poll(() => lastTranscript?.identities.some(value =>
          value.id === identity.id && value.digest === identity.digest)).toBe(true);
      };
      const load = async () => {
        phase = "load";
        await page.goto(baseURL + `/example/${member ? "?member=implementer0" : ""}#codex`);
        await expect.poll(() => page.evaluate(() => Boolean(window.composerFixtureEvents))).toBe(true);
        await expect(page.locator(".codex-upload-toggle")).toBeEnabled();
        await expect(send).toBeEnabled();
      };
      const attach = async name => {
        traceUpload("attach-wait", {name, control: await page.evaluate(() => {
          const toggle = document.querySelector("#message-upload-controls .codex-upload-toggle");
          return {mounted: Boolean(toggle), disabled: toggle?.disabled};
        })});
        // Direct picker injection bypasses the disabled attachment menu. Match
        // its real admission boundary, including after a document reload.
        await expect(page.locator("#message-upload-controls .codex-upload-toggle")).toBeEnabled();
        traceUpload("attach-ready", {name});
        await page.locator('#message-form input[type=file]').setInputFiles({name, mimeType: "text/plain", buffer: Buffer.from(name)});
        traceUpload("picker-selected", {name});
        await expect(page.locator("#message-uploads")).toContainText(name);
        await expect(page.locator("#message-uploads .codex-attachment-detail").last()).toContainText("Ready");
        return page.evaluate(key => JSON.parse(localStorage.getItem(key)).map(file => file.id), draftKey);
      };
      try {
        if (freshSendOnly) {
          phase = "allocate before transcript readiness";
          holdReads = true;
          await page.goto(baseURL + `/example/${member ? "?member=implementer0" : ""}#codex`);
          await expect.poll(() => allocations.length).toBe(1);
          await expect.poll(() => readHolds.length).toBeGreaterThan(0);
          assert.equal(threadResponses, 0, "allocation does not await History");
          await allocations.shift()([], 503);
          await expect.poll(() => page.evaluate(() => window.fixtureAllocationFailures)).toBe(1);
          assert.equal(allocationRequests, 1, "a failed initial offer does not retry by itself");
          phase = "first connected retries the failed initial offer";
          holdReads = false;
          for (const resume of readHolds.splice(0)) resume();
          await expect.poll(() => allocations.length).toBe(1);
          assert.equal(allocationRequests, 2);
          await expect(send).toBeEnabled();
        } else await load();
        if (discoveryOnly || freshSendOnly) {
          const order = () => page.evaluate(thread => JSON.parse(sessionStorage.getItem(
            `workspace-portal.message-dispatch.example.${thread}`) || '{"entries":[]}').entries, threadId);
          const captureInput = async text => {await prompt.fill(text); await send.click();};
          const waiting = async text => {
            await expect(row(text)).toContainText("Waiting to send");
            assert.equal((await order()).find(entry => entry.message === text)?.state, "waiting");
          };
          const checking = async text => {
            await expect(row(text)).toContainText("Checking history before sending…");
            await expect(row(text).getByRole("button", {name: "Resume sending", exact: true})).toHaveCount(0);
            await expect(row(text).getByRole("button", {name: "Drop message", exact: true})).toBeEnabled();
            assert.equal((await order()).find(entry => entry.message === text)?.state, "waiting");
          };
          const read = async (result, status, next) => {
            await expect.poll(() => discovery.length).toBeGreaterThan(0);
            await discovery.shift()(result, status, next);
          };
          const drop = async text => {
            await row(text).getByRole("button", {name: "Drop message", exact: true}).click();
            await expect(row(text)).toHaveCount(0);
          };
          if (freshSendOnly) {
            const ids = start => Array.from({length: 20}, (_, i) =>
              `00000000-0000-4000-8000-${String(start + i).padStart(12, "0")}`);
            const batch = ids(1);
            const post = async (index, id, text) => {
              await expect.poll(() => sends.length).toBe(index + 1);
              const {body, condition, discovery: mode} = sends[index];
              assert.equal(body.clientUserMessageId, id);
              assert.equal(body.message, text);
              assert.equal(body.retry, false);
              assert.match(condition, new RegExp(`^[a-f0-9]{64}/${threadId}$`));
              assert.equal(mode, "send");
            };
            const settleOrder = () => expect.poll(async () => (await order()).length).toBe(0);

            phase = "allocation does not block Send";
            await captureInput("Allocation pending");
            await checking("Allocation pending");
            await read();
            const fallbackID = (await order())[0].id;
            assert.ok(!batch.includes(fallbackID));
            await post(0, fallbackID, "Allocation pending");
            release();
            await settleOrder();

            phase = "aborted allocation gets one replacement on return";
            const setHidden = hidden => page.evaluate(value => {
              Object.defineProperty(document, "hidden", {value, configurable: true});
              document.dispatchEvent(new Event("visibilitychange"));
            }, hidden);
            await setHidden(true);
            await expect.poll(() => page.evaluate(() => window.fixtureAllocationAborts)).toBe(1);
            await allocations.shift()(ids(101)).catch(() => {});
            assert.equal(allocationRequests, 2, "an abort does not retry in the hidden tab");
            await setHidden(false);
            await expect.poll(() => allocations.length).toBe(1);
            assert.equal(allocationRequests, 3);
            await allocations.shift()(batch);
            await expect.poll(() => page.evaluate(() => window.fixtureAllocations)).toBe(1);
            await expect(send).toBeEnabled();

            phase = "first and consecutive fresh sends";
            const files = await attach("fast-file.txt");
            await prompt.fill("First fresh input");
            const started = performance.now();
            await send.click();
            await post(1, batch[0], "First fresh input");
            const dispatchMs = messageRequestTimes[1] - started;
            await expect(row("First fresh input")).toContainText("Sending…");
            assert.deepEqual(sends[1].body.attachmentIds, files);
            assert.equal(discoveryCursors.length, 1, "fresh dispatch skips the history GET");
            await captureInput("Second fresh input");
            await waiting("Second fresh input");
            assert.equal(sends.length, 2);
            release();
            await post(2, batch[1], "Second fresh input");
            assert.equal(discoveryCursors.length, 1);
            release();
            await settleOrder();

            phase = "fresh POST marked for pre-submission continuation";
            await captureInput("Fresh read continuation");
            await post(3, batch[2], "Fresh read continuation");
            discoveryReply = "continue/" + batch[2];
            release();
            await checking("Fresh read continuation");
            await read();
            await post(4, batch[2], "Fresh read continuation");
            assert.deepEqual(sends[4], sends[3], "continuation keeps the same original intent");
            release();
            await settleOrder();

            phase = "lost response after fresh dispatch";
            await captureInput("Fresh input with lost reply");
            await post(5, batch[3], "Fresh input with lost reply");
            lost = true;
            release();
            await refresh();
            await expect.poll(() => sends.length).toBe(7);
            assert.equal(sends[6].body.clientUserMessageId, batch[3]);
            assert.equal(sends[6].body.retry, true);
            assert.equal(sends[6].discovery, undefined);
            assert.equal(discoveryCursors.length, 2, "lost POST only looks up the original receipt");
            release();
            await settleOrder();

            phase = "refill keeps the captured last sibling";
            for (let i = 4; i < 18; i++) {
              const text = `Consume hint ${i}`;
              await captureInput(text);
              await post(i + 3, batch[i], text);
              await settleOrder();
            }
            await captureInput("Penultimate allocated input");
            await post(21, batch[18], "Penultimate allocated input");
            await captureInput("Last allocated input");
            await waiting("Last allocated input");
            await page.evaluate(() => window.dispatchEvent(new Event("online")));
            assert.equal(allocationRequests, 3);
            release();
            await post(22, batch[19], "Last allocated input");
            assert.equal(allocationRequests, 3, "refill cannot supersede the last dispatched sibling");
            release();
            await settleOrder();
            await expect.poll(() => allocations.length).toBe(1);
            const nextBatch = ids(21);
            await allocations.shift()(nextBatch);
            await expect.poll(() => page.evaluate(() => window.fixtureAllocations)).toBe(2);
            await captureInput("Refilled input");
            await post(23, nextBatch[0], "Refilled input");
            release();
            await settleOrder();

            phase = "refresh unused IDs on a stream-only reconnect";
            await page.evaluate(() => window.composerFixtureEvents.onerror());
            await expect.poll(() => allocations.length).toBe(1);
            assert.equal(allocationRequests, 5);
            const renewed = ids(41);
            await allocations.shift()(renewed);
            await expect.poll(() => page.evaluate(() => window.fixtureAllocations)).toBe(3);
            await captureInput("Input after reconnect");
            await post(24, renewed[0], "Input after reconnect");
            release();
            await settleOrder();
            assert.equal(discoveryCursors.length, 2);
            assert.deepEqual(errors, []);
            console.log(`P34 ${label}: click to first mocked fresh POST ${dispatchMs.toFixed(1)} ms; FIFO, files, no discovery, continuation, guarded loss, allocation abort and reconnect passed.`);
            continue;
          }

          const files = await attach("first-discovery.txt");
          files.push((await attach("second-discovery.txt")).at(-1));
          await captureInput("Discover before sending");
          await checking("Discover before sending");
          const original = (await order())[0], kept = (await stored()).find(value => value.id === original.id);
          assert.deepEqual(original.attachmentIds, files);
          assert.deepEqual(kept.attachmentIds, files);
          assert.equal(original.codexObservation, kept.codexObservation);
          await captureInput("FIFO successor");
          await waiting("FIFO successor");
          await prompt.fill("Independent draft");
          assert.equal(sends.length, 0);
          await read({complete: false});
          await read(null, 0);
          await expect.poll(() => discovery.length).toBe(1);
          assert.deepEqual(discoveryCursors, [undefined, fixtureCursor, fixtureCursor],
            "a lost reply repeats the last confirmed continuation only");
          await read({error: "Service Unavailable"}, 503);
          await expect.poll(() => discovery.length).toBe(1);
          assert.equal(discoveryCursors.at(-1), fixtureCursor, "a disconnected native reader leaves the head waiting");
          await read({complete: false}, 200, reconnectedCursor);
          await expect.poll(() => discovery.length).toBe(1);
          assert.equal(discoveryCursors.at(-1), reconnectedCursor,
            "a newly validated sweep replaces the old continuation before dispatch");
          assert.equal(sends.length, 0);
          await checking(original.message);
          await expect(prompt).toHaveValue("Independent draft");
          await read();
          await expect.poll(() => sends.length).toBe(1);
          assert.deepEqual(sends[0].body.attachmentIds, files);
          assert.equal(sends[0].body.message, original.message);
          assert.equal(sends[0].body.clientUserMessageId, original.id);
          assert.equal(sends[0].body.retry, false);
          assert.equal(sends[0].condition, original.codexObservation + "/" + threadId);
          assert.equal(sends[0].discovery, "send");
          assert.equal((await order())[0].state, "unknown");
          await expect(row(original.message)).toContainText("Sending…");
          release();
          await read();
          assert.equal(discoveryCursors.at(-1), undefined, "the successor starts without the original cursor");
          await expect.poll(() => sends.length).toBe(2);
          assert.equal(sends[1].body.message, "FIFO successor");
          assert.notEqual(sends[1].body.clientUserMessageId, original.id);
          release();
          await expect.poll(async () => (await order()).length).toBe(0);
          await expect(prompt).toHaveValue("Independent draft");

          await captureInput("Drop in discovery");
          await expect.poll(() => discovery.length).toBe(1);
          await drop("Drop in discovery");
          await read();
          assert.equal(sends.length, 2);

          for (const [result, status] of [[{complete: true}, 403], [{complete: true, extra: true}, 200], [{}, 412]]) {
            const text = `Refused discovery ${status}`;
            await captureInput(text);
            if (status === 412) {
              await read({complete: false});
              await read({error: "Service Unavailable"}, 503);
            }
            await read(result, status);
            await expect(page.locator("#message-submission-status")).toContainText(status === 412 ?
              "The selected worker changed. Reload the session." : "Conversation backend is unavailable.");
            await refresh();
            await waiting(text);
            await expect(row(text).getByRole("button", {name: "Resume sending", exact: true})).toBeVisible();
            await captureInput("Follower cannot resume the refused head");
            await waiting("Follower cannot resume the refused head");
            assert.equal(sends.length, 2);
            assert.equal(discovery.length, 0);
            await drop("Follower cannot resume the refused head");
            await drop(text);
          }

          await captureInput("Turn changed during discovery");
          await expect.poll(() => discovery.length).toBe(1);
          latestTurnId = "turn-2";
          await refresh();
          await read();
          await waiting("Turn changed during discovery");
          assert.equal(sends.length, 2);
          assert.equal(discovery.length, 0);
          await row("Turn changed during discovery").getByRole("button", {name: "Resume sending", exact: true}).click();
          await expect.poll(() => discovery.length).toBe(1);
          await checking("Turn changed during discovery");
          await drop("Turn changed during discovery");
          await read();
          assert.equal(sends.length, 2);

          await captureInput("Offline during discovery");
          await expect.poll(() => discovery.length).toBe(1);
          await page.evaluate(() => {
            Object.defineProperty(navigator, "onLine", {value: false, configurable: true});
            window.dispatchEvent(new Event("offline"));
          });
          await read();
          await waiting("Offline during discovery");
          assert.equal(sends.length, 2);
          await page.evaluate(() => {
            delete navigator.onLine;
            window.dispatchEvent(new Event("online"));
          });
          await expect.poll(() => discovery.length).toBe(1);
          await drop("Offline during discovery");
          await read();
          assert.equal(sends.length, 2);

          await captureInput("Receipt changed during discovery");
          await expect.poll(() => discovery.length).toBe(1);
          const changed = (await order())[0];
          await page.evaluate(({threadId, id}) => {
            const key = `workspace-portal.send-attempt.example.${threadId}.${id}`;
            const value = JSON.parse(sessionStorage.getItem(key));
            sessionStorage.setItem(key, JSON.stringify({...value, message: "Other saved text"}));
          }, {threadId, id: changed.id});
          await read();
          await refresh();
          assert.equal(sends.length, 2);
          assert.equal(discovery.length, 0);
          await page.evaluate(() => {window.confirm = () => true;});
          await drop(changed.message);

          await prompt.fill("Explicit queue during paired discovery support");
          await page.locator("#message-queue").click();
          await expect.poll(() => queuedBodies.length).toBe(1);
          await expect.poll(async () => (await order()).length).toBe(0);
          assert.equal(discovery.length, 0);

          await captureInput("Lost after actual dispatch");
          await read();
          await expect.poll(() => sends.length).toBe(3);
          lost = true;
          release();
          await refresh();
          await expect.poll(() => sends.length).toBe(4);
          assert.ok(sends[3].condition, "only the guarded check can follow the lost POST");
          assert.equal(sends[3].body.clientUserMessageId, sends[2].body.clientUserMessageId);
          assert.equal(sends[3].body.retry, true);
          assert.equal(sends[3].discovery, undefined);
          assert.equal(discovery.length, 0);
          release();
          await expect.poll(async () => (await order()).length).toBe(0);

          phase = "deadline before native submission";
          const attached = await attach("first.txt");
          attached.push((await attach("second.txt")).at(-1));
          await captureInput("Resume unfinished discovery");
          await captureInput("After the timeout");
          await prompt.fill("Independent draft");
          await read();
          await expect.poll(() => sends.length).toBe(5);
          const first = sends[4];
          assert.deepEqual(first.body.attachmentIds, attached);
          discoveryReply = "continue/" + first.body.clientUserMessageId;
          release();
          await expect.poll(() => discovery.length).toBe(1);
          await checking(first.body.message);
          assert.equal((await order())[0].id, first.body.clientUserMessageId);
          assert.equal(discoveryCursors.at(-1), undefined);
          await read();
          await expect.poll(() => sends.length).toBe(6);
          assert.deepEqual(sends[5], first, "only the same scoped input can continue");
          release();
          await read();
          await expect.poll(() => sends.length).toBe(7);
          assert.equal(sends[6].body.message, "After the timeout");
          release();
          await expect.poll(async () => (await order()).length).toBe(0);
          await expect(prompt).toHaveValue("Independent draft");

          phase = "unrelated deadline and saved drop";
          await captureInput("Ambiguous input");
          await captureInput("Send after drop");
          await read();
          await expect.poll(() => sends.length).toBe(8);
          discoveryReply = "continue/" + first.body.clientUserMessageId;
          release();
          await refresh();
          await expect.poll(() => sends.length).toBe(9);
          assert.equal(sends[8].body.retry, true);
          assert.equal(sends[8].discovery, undefined);
          assert.equal(sends[8].body.clientUserMessageId, sends[7].body.clientUserMessageId);
          assert.equal(discovery.length, 0);
          discoveryReply = "continue/" + sends[7].body.clientUserMessageId;
          release();
          await expect(row("Ambiguous input")).toContainText("Later messages will wait");
          await drop("Ambiguous input");
          await read();
          await expect.poll(() => sends.length).toBe(10);
          assert.equal(sends[9].body.message, "Send after drop");
          release();
          await expect.poll(async () => (await order()).length).toBe(0);
          assert.deepEqual(errors, []);
          console.log(`P34 ${label}: read loss resumes, exact FIFO/files/draft, Drop/denial/malformed/turn/receipt conflicts, offline pause, explicit Queue, guarded lost POST`);
          continue;
        }
        if (modesOnly) {
          phase = "mode-overlap-first-paint";
          const queue = page.locator("#message-queue");
          const identical = "Identical outgoing input";
          const expectModes = async (receipt, values) => {
            const labels = receipt.locator(".message-mode");
            await expect(labels, phase).toHaveText(values);
            for (let index = 0; index < values.length; index++) await expect(labels.nth(index)).toBeVisible();
          };
          const submit = async (button, value) => {
            await prompt.fill(value);
            await button.click();
            await expect(prompt).toBeEmpty();
          };
          const requestSnapshot = () => [
            ...sends.filter(({condition}) => !condition).map(({body}) => ["message", body.clientUserMessageId, body.message]),
            ...queuedBodies.map(body => ["queue", body.clientUserMessageId, body.message]),
          ];
          await expect(send).toHaveText("Steer now");
          await expect(queue).toHaveText("Queue next");
          const first = member ? queue : send, second = member ? send : queue;
          await submit(first, identical);
          await expect.poll(() => held.length).toBe(1);
          await submit(second, identical);
          const sameText = row(identical);
          await expect(sameText).toHaveCount(2);
          const dispatch = await page.evaluate(thread => JSON.parse(sessionStorage.getItem(
            `workspace-portal.message-dispatch.example.${thread}`)).entries, threadId);
          assert.deepEqual(dispatch.map(({action, message}) => [action, message]),
            (member ? ["queue", "send"] : ["send", "queue"]).map(action => [action, identical]));
          assert.equal(dispatch.find(({action}) => action === "queue").steered, true,
            "explicit queue was captured when the turn was active");
          assert.notEqual(dispatch[0].id, dispatch[1].id);
          assert.equal(requestSnapshot().length, 1, "only the head may reach the backend");
          await expect(sameText.filter({hasText: "Waiting to send"})).toHaveCount(1);
          await expectModes(sameText.first(), [member ? "Queue next" : "Steer now"]);
          await expectModes(sameText.last(), [member ? "Steer now" : "Queue next"]);
          if (member) {
            assert.ok(await sameText.evaluateAll(receipts => receipts.every(receipt => {
              const mode = receipt.querySelector(".message-mode"), box = mode.getBoundingClientRect();
              return box.width > 0 && box.left >= 0 && box.right <= innerWidth && mode.tabIndex === -1;
            })), "mode labels fit the narrow viewport and do not enter the tab order");
          }
          phase = "mode-exact-queue-handoff";
          release();
          await expect.poll(() => requestSnapshot().length).toBe(2);
          await expect.poll(() => held.length).toBe(1);
          release();
          const nativeRow = page.locator("#queue-list li").filter({hasText: identical});
          await expect(nativeRow).toHaveCount(1);
          await expectModes(nativeRow, ["Queue next"]);
          await expectModes(sameText, ["Steer now"]);
          assert.deepEqual(requestSnapshot().map(([, id]) => id).sort(), dispatch.map(({id}) => id).sort());
          assert.equal(nativeQueue.length, 1);

          phase = "mode-plain-wait-and-differing-confirmation";
          threadStatus = "idle";
          await refresh();
          await expect(send).toHaveText("Send");
          await submit(send, "Idle capture with a later active turn");
          await expect.poll(() => held.length).toBe(1);
          await submit(send, "Plain waiting input");
          const plain = row("Plain waiting input"), different = row("Idle capture with a later active turn");
          await expect(plain).toContainText("Waiting to send");
          await expectModes(different, ["Send"]);
          await expectModes(plain, ["Send"]);
          assert.equal(requestSnapshot().length, 3);
          release();
          await expectModes(different, ["Requested · Send", "Confirmed · Steer now"]);
          await expect.poll(() => held.length).toBe(1);
          release();
          await expect(plain).toContainText("Sent to Codex");
          await expectModes(plain, ["Send"]);

          phase = "mode-confirmed-chat";
          const queuedMessage = "Queued by the confirmed receipt";
          await submit(send, queuedMessage);
          await expect.poll(() => held.length).toBe(1);
          const queuedID = sends.at(-1).body.clientUserMessageId;
          const queuedReceipt = row(queuedMessage);
          await expectModes(queuedReceipt, ["Send"]);
          const chat = page.locator("#transcript-entries > [data-transcript-entry-key]");
          const identity = (id, text) => ({turnId: "turn-1", itemId: "chat-" + id, kind: "userMessage", text,
            clientUserMessageId: id, clientUserMessageDigest: digest(text)});
          const steerID = dispatch.find(value => value.action === "send").id;
          const otherID = dispatch.find(value => value.action === "queue").id;
          const sameChat = chat.filter({hasText: identical});
          entries = [identity(steerID, identical), identity(otherID, identical)];
          release();
          await expectModes(queuedReceipt, ["Requested · Send", "Confirmed · Queue next"]);
          await expect(queuedReceipt).toContainText("Accepted");
          await refresh();
          await expect(sameChat).toHaveCount(2);
          await expectModes(sameChat.first(), [previewChatWords ? "Steer now" : "Steer"]);
          await expect(sameChat.last().locator(".message-mode")).toHaveCount(0);
          entries.push(identity(queuedID, queuedMessage));
          await refresh({id: queuedID, digest: digest(queuedMessage)});
          const queuedChat = chat.filter({hasText: queuedMessage});
          await expectModes(queuedChat, ["Requested · Send", previewChatWords ? "Confirmed · Queue next" : "Confirmed · Queued"]);
          await expect(queuedReceipt).toHaveCount(0);

          phase = "mode-observed-no-accepted-on-tab-return";
          const watchAccepted = message => {
            window.fixtureAcceptedReturn = [];
            const selector = '#message-receipts .message-receipt[data-receipt-state="accepted"]';
            const remember = row => {
              if (row.textContent.includes(message)) window.fixtureAcceptedReturn.push(row.textContent);
            };
            const observer = new MutationObserver(records => records.forEach(record =>
              record.addedNodes.forEach(node => {
                if (node.nodeType !== 1) return;
                if (node.matches(selector)) remember(node);
                node.querySelectorAll(selector).forEach(remember);
              })));
            observer.observe(document, {childList: true, subtree: true});
            document.querySelectorAll(selector).forEach(remember);
          };
          await page.evaluate(watchAccepted, queuedMessage);
          await page.addInitScript(watchAccepted, queuedMessage);
          holdReads = true;
          await page.locator("#session-tab-team").click();
          await expect(page.locator("#session-tab-team")).toHaveAttribute("aria-selected", "true");
          await page.locator("#session-tab-codex").click();
          await expect(page.locator("#session-tab-codex")).toHaveAttribute("aria-selected", "true");
          await expect(queuedReceipt).toHaveCount(0);
          await expect(queuedChat).toBeVisible();
          holdReads = false;
          for (const resume of readHolds.splice(0)) resume();
          await refresh();
          assert.deepEqual(await page.evaluate(() => window.fixtureAcceptedReturn), []);
          await expect(queuedReceipt).toHaveCount(0);

          phase = "mode-pending-document-return";
          await submit(send, "Restore this pending input");
          await expect.poll(() => held.length).toBe(1);
          const original = sends.at(-1).body;
          await submit(send, "Plain follower after navigation");
          const follower = row("Plain follower after navigation");
          await expectModes(follower, ["Send"]);
          release();
          await expect(row(original.message)).toContainText("Checking delivery…");
          await expect.poll(() => held.length).toBe(1);
          assert.equal(sends.at(-1).body.clientUserMessageId, original.clientUserMessageId);
          assert.ok(sends.at(-1).condition);
          const beforeNavigation = requestSnapshot();
          const lookupsBeforeNavigation = sends.filter(request => request.condition).length;
          const obsolete = held.shift();
          await page.goto(baseURL + "/");
          await load();
          obsolete();
          await expectModes(row(original.message), ["Send"]);
          await expectModes(different, ["Requested · Send", "Confirmed · Steer now"]);
          await expectModes(follower, ["Send"]);
          await expect(follower).toContainText("Waiting to send");
          await expectModes(nativeRow, ["Queue next"]);
          await expect.poll(() => sends.filter(request => request.condition).length).toBeGreaterThan(lookupsBeforeNavigation);
          await expect.poll(() => held.length).toBe(1);
          release();
          await expect(row(original.message)).not.toContainText(/Accepted|Sent to Codex|Confirmed/);
          await expect(queuedReceipt).toHaveCount(0);
          assert.deepEqual(await page.evaluate(() => window.fixtureAcceptedReturn), [],
            "the restored document never paints an Accepted row for observed History");
          await expectModes(sameChat.first(), [previewChatWords ? "Steer now" : "Steer"]);
          assert.deepEqual(requestSnapshot(), beforeNavigation, "restored pending rows and identical text never replay");
          assert.equal(beforeNavigation.length, 6);
          assert.equal(new Set(beforeNavigation.map(([, id]) => id)).size, 6);
          for (const {body, condition} of sends.filter(request => request.condition)) {
            assert.equal(body.clientUserMessageId, original.clientUserMessageId);
            assert.equal(body.retry, true);
            assert.ok(condition.endsWith("/" + threadId));
          }
          phase = "mode-equivalent-newest-after-ack";
          const modeWords = [previewChatWords ? "Steer now" : "Steer",
            previewChatWords ? "Confirmed · Queue next" : "Confirmed · Queued"];
          await expectModes(sameChat.first(), [modeWords[0]]);
          await expectModes(queuedChat, ["Requested · Send", modeWords[1]]);
          const watchModes = async () => {
            await page.evaluate(keys => {
              const rows = new Set(keys);
              window.fixtureModeRemovals = [];
              const observer = new MutationObserver(records => records.forEach(record => {
                const row = record.target.closest?.("[data-transcript-entry-key]");
                if (rows.has(row?.dataset.transcriptEntryKey) &&
                    [...record.removedNodes].some(node => node.matches?.(".message-mode, .message-mode-labels"))) {
                  window.fixtureModeRemovals.push(row.dataset.transcriptEntryKey);
                }
              }));
              observer.observe(document.getElementById("transcript-entries"), {childList: true, subtree: true});
            }, [await sameChat.first().getAttribute("data-transcript-entry-key"),
              await queuedChat.getAttribute("data-transcript-entry-key")]);
          };
          const refreshWithMarker = async sequence => {
            const marker = `Verified fresh Newest ${sequence}`;
            entries = [...entries.filter(entry => entry.itemId !== "ack-refresh-marker"),
              {turnId: "turn-1", itemId: "ack-refresh-marker", kind: "agentMessage", text: marker}];
            await refresh();
            await expect(chat.getByText(marker, {exact: true})).toBeVisible();
          };
          await watchModes();
          await refreshWithMarker(0);
          await expectModes(sameChat.first(), [modeWords[0]]);
          await expectModes(queuedChat, ["Requested · Send", modeWords[1]]);
          assert.deepEqual(await page.evaluate(() => window.fixtureModeRemovals), [], "equivalent Newest does not flash before acknowledgment");
          await expect.poll(() => [failedAcknowledgements.get(steerID), failedAcknowledgements.get(queuedID)])
            .toEqual([digest(identical), digest(queuedMessage)]);
          await expect.poll(async () => (await stored()).filter(attempt => [steerID, queuedID].includes(attempt.id)).length)
            .toBe(2);
          holdAck = false;
          await refreshWithMarker(1);
          await expect.poll(() => [acknowledged.get(steerID), acknowledged.get(queuedID)])
            .toEqual([digest(identical), digest(queuedMessage)]);
          await expect.poll(async () => (await stored()).some(attempt => [steerID, queuedID].includes(attempt.id))).toBe(false);
          await refreshWithMarker(2);
          await expectModes(sameChat.first(), [modeWords[0]]);
          await expectModes(queuedChat, ["Requested · Send", modeWords[1]]);
          assert.deepEqual(await page.evaluate(() => window.fixtureModeRemovals), [], "equivalent Newest preserves the painted labels");

          if (member) {
            phase = "mode-chat-denial";
            denyHistory = true;
            const denied = page.waitForResponse(response => /\/thread(?:\/page)?$/.test(new URL(response.url()).pathname) &&
              response.status() === 403);
            await page.evaluate(() => window.composerFixtureEvents.onmessage());
            await denied;
            await expect(queuedChat.locator(".message-mode")).toHaveCount(0);
            denyHistory = false;
            await refreshWithMarker(3);
          } else {
            phase = "mode-crossed-and-evicted-chat";
            const provedEntries = entries;
            entries = entries.filter(entry => entry.clientUserMessageId !== steerID).map(entry =>
              entry.clientUserMessageId === queuedID ? {...entry, clientUserMessageDigest: digest("different message")} : entry);
            await refreshWithMarker(3);
            await expect(sameChat).toHaveCount(1);
            await expect(queuedChat.locator(".message-mode")).toHaveCount(0);
            entries = provedEntries;
            await refreshWithMarker(4);
          }
          await expect(sameChat).toHaveCount(2);
          await expect(sameChat.locator(".message-mode")).toHaveCount(0);
          await expect(queuedChat.locator(".message-mode")).toHaveCount(0);
          assert.deepEqual(requestSnapshot(), beforeNavigation, "refresh and proof discard add no submissions");
          assert.deepEqual(errors, []);
          console.log(`P42 Codex ${label}: ${member ? "Queue → Steer" : "Steer → Queue"}, exact Chat match, no Accepted flash, proof retained across ack and equivalent Newest, six unique submissions and no replay`);
          continue;
        }
        for (const kind of ["text", "attachments", "both"]) {
          phase = kind;
          const text = kind === "attachments" ? "" : `Explicit ${kind} message`;
          const ids = kind === "text" ? [] : await attach(`${kind}.txt`);
          await prompt.fill(text); const before = sends.length;
          const acceptedBefore = await page.locator('#message-receipts [data-receipt-state="accepted"]').count();
          await send.click(); await expect.poll(() => sends.length).toBe(before + 1);
          await expect(page.locator('#message-receipts [data-receipt-state="accepted"]')).toHaveCount(acceptedBefore);
          await expect(prompt).toBeEmpty(); await expect(prompt).toBeEditable();
          await expect(rows.filter({hasText: "Sending…"})).toHaveCount(1);
          assert.deepEqual(sends.at(-1).body.attachmentIds || [], ids);
          assert.deepEqual((await stored()).find(value => value.id === sends.at(-1).body.clientUserMessageId).attachmentIds || [], ids);
          await expect(page.locator("#message-uploads .codex-attachment")).toHaveCount(0);
          await expect(send).toBeEnabled(); await expect(page.locator("#message-queue")).toBeEnabled();
          await expect(page.locator("#interrupt")).toBeEnabled();
          const nextText = text || "Next attachment draft";
          await prompt.fill(nextText);
          const nextIDs = await attach(`next-${kind}.txt`);
          await prompt.press("Enter"); await page.locator("#message-form").evaluate(form => {form.requestSubmit(); form.requestSubmit();});
          await expect(prompt).toBeEmpty(); await expect(rows.filter({hasText: "Waiting to send"})).toHaveCount(1);
          const queuesBefore = queueCount;
          await prompt.fill(`Queue after ${kind}`); await page.locator("#message-queue").click();
          await expect(prompt).toBeEmpty(); await expect(rows.filter({hasText: "Waiting to send"})).toHaveCount(2);
          assert.equal(sends.length, before + 1); assert.equal(queueCount, queuesBefore);
          if (kind === "both" && capture) {
            fs.mkdirSync(capture, {recursive: true});
            await page.screenshot({path: path.join(capture, `sending-next-draft-${label}.png`), animations: "disabled"});
          }
          await prompt.fill("Latest draft survives dispatch");
          holdReads = true;
          const firstID = sends.at(-1).body.clientUserMessageId;
          release(); await expect.poll(() => sends.length).toBe(before + 2);
          assert.deepEqual(sends.at(-1).body.attachmentIds || [], nextIDs);
          assert.equal(queueCount, queuesBefore, "queue intent must wait behind the second Send");
          release(); await expect.poll(() => queueCount).toBe(queuesBefore + 1);
          assert.equal(queuedBodies.at(-1).message, `Queue after ${kind}`);
          await expect(rows.filter({hasText: "Sending…"})).toHaveCount(0);
          await expect(rows.filter({hasText: "Waiting to send"})).toHaveCount(0);
          await expect(prompt).toHaveValue("Latest draft survives dispatch");
          holdReads = false; for (const resume of readHolds.splice(0)) resume();
          await prompt.fill(text || "Fresh attachment-only follow-up");
          await send.click(); await expect.poll(() => sends.length).toBe(before + 3);
          assert.notEqual(sends.at(-1).body.clientUserMessageId, firstID);
          assert.equal(sends.at(-1).body.retry, false);
          release(); await expect(rows.filter({hasText: "Sending…"})).toHaveCount(0);

        }
        phase = "transient-ordered-retry";
        transientRefusals = 1;
        const retryFiles = await attach("transient-original.txt"), retryBefore = sends.length, queueBeforeRetry = queueCount;
        await prompt.fill("Transient ordered retry"); await send.click();
        await expect.poll(() => held.length).toBe(1);
        const retryOriginal = sends.at(-1).body;
        await prompt.fill("Queue behind transient retry"); await page.locator("#message-queue").click();
        await expect(rows.filter({hasText: "Waiting to send"})).toHaveCount(1);
        await prompt.fill("Draft survives automatic retry");
        const currentFiles = await attach("transient-new-draft.txt");
        release();
        await expect.poll(() => sends.length).toBe(retryBefore + 2);
        await expect.poll(() => held.length).toBe(1);
        assert.equal(sends.at(-1).body.clientUserMessageId, retryOriginal.clientUserMessageId);
        assert.equal(sends.at(-1).body.retry, true); assert.deepEqual(sends.at(-1).body.attachmentIds, retryFiles);
        assert.equal(queueCount, queueBeforeRetry, "automatic retry does not let the queued successor overtake");
        release(); await expect.poll(() => queueCount).toBe(queueBeforeRetry + 1);
        await expect(rows.filter({hasText: "Sending…"})).toHaveCount(0);
        await expect(rows.filter({hasText: "Waiting to send"})).toHaveCount(0);
        await expect(prompt).toHaveValue("Draft survives automatic retry");
        assert.deepEqual(await page.evaluate(key => JSON.parse(localStorage.getItem(key)).map(file => file.id), draftKey), currentFiles);

        phase = "unknown-reload";
        await prompt.fill("Lost original"); await send.click();
        await expect.poll(() => held.length).toBe(1);
        const original = sends.at(-1).body;
        const sendsBeforeUncertainty = sends.length;
        await prompt.fill("Unrelated next draft"); lost = true; release();
        await expect(row("Lost original")).toContainText("Checking delivery…");
        await expect(row("Lost original").getByRole("button", {name: "Retry original"})).toHaveCount(0);
        await expect(prompt).toHaveValue("Unrelated next draft");
        await expect.poll(() => held.length).toBe(1);
        assert.equal(sends.length, sendsBeforeUncertainty + 1);
        assert(sends.at(-1).condition, "the original can only be checked");
        await page.reload(); await expect(send).toBeEnabled();
        release(); // Release the obsolete document's read-only check.
        await expect.poll(() => held.length).toBe(1);
        assert.equal(sends.at(-1).body.clientUserMessageId, original.clientUserMessageId);
        assert.equal(sends.at(-1).body.retry, true);
        assert(sends.at(-1).condition);
        await prompt.fill("Lost original"); // Equal content is a separately owned new draft.
        release(); await expect(send).toBeEnabled(); await expect(prompt).toHaveValue("Lost original");

        phase = "observed-before-reply";
        await send.click(); await expect.poll(() => held.length).toBe(1);
        const observed = sends.at(-1).body;
        assert.notEqual(observed.clientUserMessageId, original.clientUserMessageId, "same accepted text is fresh explicit intent");
        await prompt.fill(observed.message);
        entries = [{turnId: "turn-1", itemId: "observed", kind: "userMessage", text: observed.message,
          clientUserMessageId: observed.clientUserMessageId, clientUserMessageDigest: digest(observed.message)}];
        await refresh({id: observed.clientUserMessageId, digest: digest(observed.message)});
        await expect(page.locator("#transcript-entries")).toContainText(observed.message);
        await expect.poll(async () => (await stored()).some(value => value.id === observed.clientUserMessageId &&
          value.state === "observed" && value.transcriptDigest === digest(observed.message))).toBe(true);
        assert.equal(held.length, 1, "transcript proof arrived while the original reply remained held");
        assert.equal(ackCount, 0, "an in-flight original cannot be acknowledged yet");
        lost = true; release(); await expect(send).toBeEnabled();
        await expect(prompt).toHaveValue(observed.message);
        await expect.poll(() => ackCount).toBeGreaterThan(0);
        holdAck = false; await refresh();
        await expect.poll(async () => (await stored()).some(value => value.id === observed.clientUserMessageId)).toBe(false);
        await expect(prompt).toHaveValue(observed.message);

        phase = "transient-unknown-convergence";
        await prompt.fill("Accepted while the response was unavailable"); await send.click();
        await expect.poll(() => held.length).toBe(1);
        const ambiguous = sends.at(-1).body, sendsBeforeProof = sends.filter(send => !send.condition).length;
        await prompt.fill("Next message waits for confirmation"); await send.click();
        await expect(row("Next message waits for confirmation")).toContainText("Waiting to send");
        await prompt.fill("New draft survives receipt convergence");
        const historyRow = {turnId: "turn-1", itemId: "ambiguous", kind: "userMessage", text: ambiguous.message,
          clientUserMessageId: ambiguous.clientUserMessageId};
        entries = [{...historyRow, clientUserMessageDigest: digest("Different input")},
          {...historyRow, itemId: "equal-text", clientUserMessageId: observed.clientUserMessageId, clientUserMessageDigest: digest(ambiguous.message)}];
        release();
        await expect(row(ambiguous.message)).toContainText("Checking delivery…", {timeout: 2000});
        await expect(row(ambiguous.message).getByRole("button", {name: "Retry original"})).toHaveCount(0);
        await expect(row(ambiguous.message).getByRole("button", {name: "Send another copy…"})).toHaveCount(0);
        await expect(page.locator("#message-submission-status")).toBeHidden();
        await expect(page.locator("#transcript-entries").getByText(ambiguous.message, {exact: true})).toHaveCount(2);
        assert.equal(sends.filter(send => !send.condition).length, sendsBeforeProof,
          "a different ID or digest cannot release the FIFO");
        await expect.poll(() => held.length).toBe(1);
        assert.equal(sends.at(-1).body.clientUserMessageId, ambiguous.clientUserMessageId);
        assert(sends.at(-1).condition);
        const finishLookup = held.shift();
        const canceledLookup = page.waitForEvent("requestfailed", request => Boolean(request.headers()["x-workspace-worker-condition"]) &&
          request.postDataJSON()?.clientUserMessageId === ambiguous.clientUserMessageId);
        entries = [{...historyRow, clientUserMessageDigest: digest(ambiguous.message)}];
        await refresh();
        const successorRequests = () => sends.filter(send => send.body.message === "Next message waits for confirmation");
        await expect.poll(() => successorRequests().length, {message: "exact History releases the follower before the lookup reply"}).toBe(1);
        assert.equal(lateLookupReply, false);
        assert.equal((await canceledLookup).failure()?.errorText, "net::ERR_ABORTED");
        await expect(row(ambiguous.message)).toHaveCount(0);
        assert.equal(sends.at(-1).body.message, "Next message waits for confirmation");
        assert.equal(sends.at(-1).body.retry, false);
        assert.notEqual(sends.at(-1).body.clientUserMessageId, ambiguous.clientUserMessageId);
        assert.equal(sends.filter(send => send.body.clientUserMessageId === ambiguous.clientUserMessageId && !send.condition).length, 1);
        await expect.poll(() => held.length).toBe(1);
        finishLookup();
        await expect.poll(() => lateLookupReply).toBe(true);
        await expect(row("Next message waits for confirmation")).toContainText("Sending…");
        assert.equal(successorRequests().length, 1);
        release();
        await expect(rows.filter({hasText: "Sending…"})).toHaveCount(0);
        await expect(prompt).toHaveValue("New draft survives receipt convergence");
        await expect(page.locator("#message-submission-status")).toBeHidden();
        entries = [];

        for (const fault of ["write", "readback", "detach"]) {
          phase = fault;
          await attach(`preserve-${fault}.txt`); await prompt.fill(`Preserve ${fault}`);
          const before = sends.length;
          await page.evaluate(value => {window.composerFault = value;}, fault);
          await send.click();
          await expect(page.locator("#message-submission-status")).toBeVisible();
          await expect(prompt).toHaveValue(`Preserve ${fault}`);
          await expect(page.locator("#message-uploads")).toContainText(`preserve-${fault}.txt`);
          assert.equal(sends.length, before);
          // Reset only this disposable fixture's selection between fault cases;
          // retain every original attempt and its immutable attachment IDs.
          await page.evaluate(key => {window.composerFault = null; localStorage.setItem(key, "[]");}, draftKey);
          await page.reload(); await expect(send).toBeEnabled();
          await expect(page.locator("#message-uploads .codex-attachment")).toHaveCount(0);
          if (fault === "readback") {
            await expect(row(`Preserve ${fault}`)).toHaveCount(0);
          }
          if (fault === "detach") {
            await row(`Preserve ${fault}`).getByRole("button", {name: "Drop message"}).click();
            await expect(row(`Preserve ${fault}`)).toHaveCount(0);
          }
        }
        for (const action of ["send", "queue"]) {
          phase = `attachment-refusal-${action}`;
          const oldName = `rejected-${action}.txt`, oldText = `Rejected ${action} attachment`, laterText = `Later FIFO ${action}`;
          const oldFiles = await attach(oldName); await prompt.fill(oldText);
          validationRefusal = {error: "An attachment is unavailable, incomplete or repeated"};
          await (action === "send" ? send : page.locator("#message-queue")).click();
          await expect(row(oldText)).toContainText("Not sent");
          let failedID = await page.evaluate(thread => JSON.parse(sessionStorage.getItem(
            `workspace-portal.message-dispatch.example.${thread}`)).entries[0].id, threadId);
          validationRefusal = {error: "An attachment is unavailable, incomplete or repeated"};
          await row(oldText).getByRole("button", {name: "Retry unsent"}).click();
          await expect(row(oldText)).toContainText("Not sent");
          const retriedID = await page.evaluate(thread => JSON.parse(sessionStorage.getItem(
            `workspace-portal.message-dispatch.example.${thread}`)).entries[0].id, threadId);
          assert.notEqual(retriedID, failedID, "definitely unsent retry must use a fresh ID"); failedID = retriedID;
          await expect(row(oldText).getByRole("button", {name: "Replace unsent with draft"})).toBeEnabled();
          await expect(row(oldText).getByRole("button", {name: action === "queue" ? "Discard unsent" : "Drop message"})).toBeEnabled();
          await prompt.fill(laterText); await send.click();
          await expect(row(laterText)).toContainText("Waiting to send");
          await page.reload(); await expect(row(oldText)).toContainText("Not sent");
          await prompt.fill("Newer draft to keep");
          const replacementFiles = await attach(`replacement-${action}.txt`);
          const beforeMessages = sends.length, beforeQueue = queueCount;
          await page.evaluate(() => {window.composerFault = "detach";});
          await row(oldText).getByRole("button", {name: "Replace unsent with draft"}).click();
          await expect(prompt).toHaveValue("Newer draft to keep");
          await expect(page.locator("#message-uploads")).toContainText(`replacement-${action}.txt`);
          await expect(row(oldText)).toContainText("Not sent");
          assert.equal(sends.length, beforeMessages); assert.equal(queueCount, beforeQueue);
          await page.evaluate(() => {window.composerFault = null;});
          // Use the existing uploader to remove a draft file, then replace with
          // text only. No old rejected attachment can leak into the new input.
          await page.getByRole("button", {name: `Remove replacement-${action}.txt`, exact: true}).click();
          await expect(page.locator("#message-uploads .codex-attachment")).toHaveCount(0);
          await row(oldText).getByRole("button", {name: "Replace unsent with draft"}).click();
          await expect(prompt).toBeEmpty();
          if (action === "send") {
            await expect.poll(() => sends.length).toBe(beforeMessages + 1);
            assert.deepEqual(sends.at(-1).body.attachmentIds || [], []);
            assert.notEqual(sends.at(-1).body.clientUserMessageId, failedID);
            assert.equal(sends.at(-1).body.message, "Newer draft to keep");
            release();
          } else {
            await expect.poll(() => queueCount).toBe(beforeQueue + 1);
            assert.deepEqual(queuedBodies.at(-1).attachmentIds || [], []);
            assert.notEqual(queuedBodies.at(-1).clientUserMessageId, failedID);
          }
          await expect.poll(() => held.length).toBe(1); // Later FIFO entry follows acceptance.
          assert.equal(sends.at(-1).body.message, laterText);
          release(); await expect(row(laterText)).toContainText("Sent to Codex");
          assert(!replacementFiles.some(id => oldFiles.includes(id)));
          await expect(row(oldText)).toHaveCount(0);
          // Attachment-only replacement uses the same composer and action.
          validationRefusal = {error: "An attachment is unavailable, incomplete or repeated"};
          await prompt.fill(`File only ${action}`); await (action === "send" ? send : page.locator("#message-queue")).click();
          await expect(row(`File only ${action}`)).toContainText("Not sent");
          await prompt.fill(""); const onlyFiles = await attach(`only-${action}.txt`);
          await row(`File only ${action}`).getByRole("button", {name: "Replace unsent with draft"}).click();
          if (action === "send") {
            await expect.poll(() => held.length).toBe(1); assert.equal(sends.at(-1).body.message, "");
            assert.deepEqual(sends.at(-1).body.attachmentIds, onlyFiles); release();
          } else await expect.poll(() => queuedBodies.at(-1)?.attachmentIds?.[0]).toBe(onlyFiles[0]);
          await expect(row(`File only ${action}`)).toHaveCount(0);
          validationRefusal = {error: "An attachment is unavailable, incomplete or repeated"};
          await prompt.fill(`Discard ${action}`); await (action === "send" ? send : page.locator("#message-queue")).click();
          await expect(row(`Discard ${action}`)).toContainText("Not sent");
          await row(`Discard ${action}`).getByRole("button", {name: action === "queue" ? "Discard unsent" : "Drop message"}).click();
          await expect(row(`Discard ${action}`)).toHaveCount(0);
        }
        phase = "interrupt-while-sending";
        await prompt.fill("Interrupt boundary"); await send.click(); await expect.poll(() => held.length).toBe(1);
        await page.locator("#interrupt").click(); await expect.poll(() => interruptCount).toBe(1);
        await prompt.fill("Keep next selection"); release(); await expect(send).toBeEnabled();
        await expect(prompt).toHaveValue("Keep next selection");
        assert.deepEqual(errors, []);
      } catch (error) {
        const uploadState = await page.evaluate(() => ({
          hidden: document.getElementById("message-uploads")?.hidden,
          toggleDisabled: document.querySelector("#message-upload-controls .codex-upload-toggle")?.disabled,
          noticeHidden: document.querySelector("#message-uploads .codex-upload-notice")?.hidden,
          notice: document.querySelector("#message-uploads .codex-upload-notice")?.textContent?.slice(0, 1024),
          retryHidden: document.querySelector("#message-uploads button")?.hidden,
        })).catch(() => null);
        console.error(JSON.stringify({fixture: "composer-handoff", member, phase, pageErrors: errors,
          messageRequests: sends.length, held: held.length, ackCount, interruptCount, queueCount,
          allocationRequests, discoveryRequests: discoveryCursors.length,
          threadReads, threadResponses, streamHints, holdReads, readHolds: readHolds.length, lastTranscript, transcriptTimeline,
          uploadState, uploadTimeline}));
        throw error;
      } finally {
        for (const resume of [...held.splice(0), ...readHolds.splice(0)]) resume();
        for (const respond of allocations.splice(0)) await respond([]).catch(() => {});
        await context.close();
      }
    }
    if (!modesOnly) console.log("Real template composer: durable handoff, editable next draft, receipts, reload, storage failures and one in-flight dispatch passed.");
  } finally {await browser.close();}
})().catch(error => {console.error(error); process.exitCode = 1;});
