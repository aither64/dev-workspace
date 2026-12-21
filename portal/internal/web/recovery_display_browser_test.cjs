"use strict";
const assert = require("node:assert/strict");
const {createHash} = require("node:crypto");
const {chromium, firefox, expect} = require("@playwright/test");
const baseURL = process.argv[2];

(async () => {
  for (const engine of [chromium, firefox]) {
    const browser = await engine.launch({headless: true, ...(engine === chromium ? {channel: "chromium"} : {})});
    try {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      const errors = [], sends = [], conditions = [];
      let reads = 0, threadId = "thread-1", metadataPending = true;
      let failSend = true, observedEntry = null;
      let finishLookup;
      let entry = {turnId: "turn-1", itemId: "message-1", kind: "agentMessage", text: "Timestamp fixture",
        timestamp: "2026-10-18T11:00:00Z", timestampApproximate: true};
      page.on("pageerror", error => { errors.push(error.message); console.error("Page error:", error.message); });
      page.on("dialog", dialog => dialog.dismiss());
      await page.addInitScript(() => {
        window.indexSnapshotReads = 0;
        window.timestampReadsSettled = 0;
        const readJSON = Response.prototype.json;
        Response.prototype.json = async function(...args) {
          const value = await readJSON.apply(this, args);
          if (/\/api\/sessions\/example\/thread(?:\/page)?(?:\?|$)/.test(this.url)) {
            // The real synchronous apply runs in the intervening microtasks.
            setTimeout(() => { window.timestampReadsSettled++; }, 0);
          }
          return value;
        };
        document.addEventListener("session-list-updated", () => { window.indexSnapshotReads++; });
        window.EventSource = class {
          constructor() { window.recoveryDisplayEvents = this; queueMicrotask(() => this.onopen?.()); }
          addEventListener() {}
          close() {}
        };
      });
      const serve = async route => {
        const operation = new URL(route.request().url()).pathname.split("/").at(-1);
        if (operation === "thread" || operation === "page") {
          reads++;
          return route.fulfill({json: {threadId, metadataPending, status: "idle", latestTurnId: "turn-1",
            collaborationMode: "default", model: "model-1", reasoningEffort: "medium", entries: observedEntry ? [entry, observedEntry] : [entry], hasOlder: false}});
        }
        if (operation === "message") {
          const body = route.request().postDataJSON();
          const condition = route.request().headers()["x-workspace-worker-condition"];
          sends.push(body);
          conditions.push(condition);
          if (failSend) { failSend = false; return route.abort("failed"); }
          if (condition) {
            await new Promise(resolve => { finishLookup = resolve; });
            return route.fulfill({status: 409, json: {code: "message_delivery_unknown"}});
          }
          return route.fulfill({status: 202, json: {clientUserMessageId: body.clientUserMessageId, turnId: "turn-2"}});
        }
        if (operation === "pending" || operation === "queue") return route.fulfill({json: []});
        if (operation === "reconcile") return route.fulfill({json: {ok: true}});
        if (operation === "activity") return route.fulfill({json: {currentState: "idle", workingMs: 0, waitingMs: 0, coverageComplete: true}});
        if (operation === "details") return route.fulfill({json: {repositoriesHTML: "", artifactsHTML: ""}});
        return route.continue();
      };
      await page.route("**/api/sessions/example/**", serve);
      await page.route("**/codex/conversations/example/message", serve);
      const time = new Date("2026-10-18T12:00:00Z");
      await page.clock.install({time});
      await page.clock.pauseAt(new Date(time.getTime() + 1000));
      const flushStartup = async (count, previous = 0) => {
        await expect.poll(async () => {
          await page.clock.runFor(0);
          return count();
        }).toBeGreaterThan(previous);
      };
      await page.goto(baseURL + "/example/#codex");
      await flushStartup(() => reads);
      const message = page.locator('#message-form textarea[name="message"]');
      const receipt = text => page.locator(".message-receipt").filter({has: page.locator("span", {hasText: text})});
      const timestamp = page.locator('#transcript [data-transcript-entry-key] .message-time').first();
      await expect(page.locator("#transcript")).toContainText("Timestamp fixture");
      await expect(timestamp).toBeEmpty();
      await page.locator('#transcript [data-transcript-entry-key]').first().evaluate(node => {
        window.timestampNode = node;
        window.timestampTextNode = node.firstChild;
        const range = document.createRange();
        range.selectNodeContents(node.firstChild);
        getSelection().removeAllRanges();
        getSelection().addRange(range);
      });
      await page.clock.runFor(15_000);
      await expect(timestamp).toBeEmpty();
      await page.clock.runFor(15_000);
      await expect(timestamp).toHaveText(/^~/);
      assert.equal(await page.evaluate(() => window.timestampNode.isConnected &&
        window.timestampNode.firstChild === window.timestampTextNode && getSelection().toString() === "Timestamp fixture"), true);
      const settledReads = () => page.evaluate(() => window.timestampReadsSettled);
      const waitForRead = async before => {
        await expect.poll(async () => { await page.clock.runFor(0); return settledReads(); }).toBeGreaterThan(before);
      };
      const refresh = async () => {
        const before = await settledReads();
        await page.evaluate(() => window.recoveryDisplayEvents.onmessage());
        await page.clock.runFor(300);
        await waitForRead(before);
      };
      await expect(page.locator("#transcript .transcript-date")).toHaveCount(1);
      await page.evaluate(() => {
        window.timestampSeparator = document.querySelector("#transcript .transcript-date");
        window.timestampGeometry = window.timestampNode.getBoundingClientRect().toJSON();
        window.timestampDateRemovals = 0; window.timestampDateInsertions = 0;
        const ancestors = new Set();
        for (let node = window.timestampSeparator; node; node = node.parentNode) ancestors.add(node);
        const includesDate = node => node === window.timestampSeparator || node.matches?.(".transcript-date") ||
          node.querySelector?.(".transcript-date");
        window.timestampObserver = new MutationObserver(records => {
          for (const record of records) {
            for (const node of record.removedNodes) if (ancestors.has(node) || includesDate(node)) window.timestampDateRemovals++;
            for (const node of record.addedNodes) if (includesDate(node)) window.timestampDateInsertions++;
          }
        });
        window.timestampObserver.observe(document.querySelector("#transcript"), {childList: true, subtree: true});
      });
      const sameDate = async () => {
        assert.deepEqual(await page.evaluate(() => {
          const rect = window.timestampNode.getBoundingClientRect();
          return {
            connected: window.timestampSeparator.isConnected,
            same: document.querySelector("#transcript .transcript-date") === window.timestampSeparator,
            count: document.querySelectorAll("#transcript .transcript-date").length,
            removed: window.timestampDateRemovals, inserted: window.timestampDateInsertions,
            stableGeometry: ["top", "left", "width", "height"].every(key => Math.abs(rect[key] - window.timestampGeometry[key]) < 0.5),
          };
        }), {connected: true, same: true, count: 1, removed: 0, inserted: 0, stableGeometry: true});
      };
      for (const pending of [false, true, false, true]) {
        metadataPending = pending;
        await refresh();
        await expect(timestamp).toHaveText(/^~/);
        await sameDate();
      }
      await page.evaluate(() => {
        Object.defineProperty(document, "hidden", {configurable: true, value: true});
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await page.clock.runFor(60_000);
      await sameDate();
      const beforeWake = await settledReads();
      await page.evaluate(() => {
        Object.defineProperty(document, "hidden", {configurable: true, value: false});
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await page.clock.runFor(300);
      await waitForRead(beforeWake);
      await expect(timestamp).toHaveText(/^~/);
      await sameDate();
      metadataPending = false;
      entry = {...entry, timestamp: "2026-10-18T11:04:00Z", timestampApproximate: false};
      await refresh();
      await expect(timestamp).not.toHaveText(/^~/);
      assert.equal(await page.evaluate(() => window.timestampNode.isConnected &&
        window.timestampNode.firstChild === window.timestampTextNode && getSelection().toString() === "Timestamp fixture"), true);
      const exactText = await timestamp.textContent();
      metadataPending = true;
      entry = {...entry, timestamp: "2026-10-18T11:00:00Z", timestampApproximate: true};
      await refresh();
      await expect(timestamp).toHaveText(exactText);
      await sameDate();
      await page.evaluate(() => window.timestampObserver.disconnect());
      const oldDate = await page.locator("#transcript .transcript-date").textContent();
      metadataPending = false;
      entry = {...entry, timestamp: "2026-10-20T11:04:00Z", timestampApproximate: false};
      await refresh();
      await expect(timestamp).toHaveAttribute("datetime", "2026-10-20T11:04:00.000Z");
      await expect(page.locator("#transcript .transcript-date")).toHaveCount(1);
      await expect(page.locator("#transcript .transcript-date")).not.toHaveText(oldDate);
      assert.equal(await page.evaluate(() => !window.timestampSeparator.isConnected && window.timestampNode.isConnected &&
        window.timestampNode.firstChild === window.timestampTextNode && getSelection().toString() === "Timestamp fixture"), true);
      metadataPending = true;
      entry = {...entry, timestamp: "2026-10-18T11:00:00Z", timestampApproximate: true};

      const owner = await page.locator("body").getAttribute("data-session-observation");
      assert.match(owner, /^[0-9a-f]{64}$/);
      await message.fill("Original request");
      await page.locator("#message-send").click();
      const original = receipt("Original request");
      await expect(original).toContainText("Checking delivery…");
      await expect(original).toHaveAttribute("data-receipt-state", "unknown");
      await expect(original.getByRole("button", {name: "Retry original", exact: true})).toHaveCount(0);
      await expect(message).toBeEmpty();
      await message.fill("Revised request");
      await page.locator("#message-send").click();
      await expect(message).toBeEmpty();
      await expect(receipt("Revised request")).toContainText("Waiting to send");
      await message.fill("Keep this revised draft");
      assert.equal(sends.length, 1);
      const first = sends[0];
      assert.equal(first.retry, false);
      assert.equal(conditions[0], undefined);
      await refresh();
      await expect.poll(async () => { await page.clock.runFor(0); return sends.length; }).toBe(2);
      assert.equal(sends.length, 2);
      assert.deepEqual(sends[1], {...first, retry: true});
      assert.equal(conditions[1], owner + "/thread-1");
      await expect(original).toContainText("Checking delivery…");
      await expect(original.getByRole("button", {name: "Retry original", exact: true})).toHaveCount(0);
      finishLookup();
      await expect(original).toContainText("Checking delivery…");
      await expect(original.getByRole("button", {name: "Retry original", exact: true})).toHaveCount(0);
      await expect(receipt("Revised request")).toContainText("Waiting to send");

      observedEntry = {
        turnId: "turn-2", itemId: "observed-original", kind: "userMessage", text: first.message,
        clientUserMessageId: first.clientUserMessageId,
        clientUserMessageDigest: createHash("sha256").update(first.message).digest("hex"),
      };
      await refresh();
      await expect(page.locator("#transcript")).toContainText("Original request");
      await expect.poll(() => sends.length).toBe(3);
      assert.equal(sends[2].message, "Revised request");
      assert.notEqual(sends[2].clientUserMessageId, first.clientUserMessageId);
      assert.equal(sends[2].retry, false);
      assert.equal(conditions[2], undefined);
      await expect(receipt("Revised request")).toContainText("Sent to Codex");
      await expect(message).toHaveValue("Keep this revised draft");
      observedEntry = null;

      const savedID = "00000000-0000-4000-8000-000000000099";
      const attachmentID = "00000000-0000-4000-8000-000000000098";
      await page.evaluate(({savedID, attachmentID}) => sessionStorage.setItem(
        `workspace-portal.send-attempt.example.thread-1.${savedID}`,
        JSON.stringify({message: "Attachment retry", attachmentIds: [attachmentID], context: ""}),
      ), {savedID, attachmentID});
      const beforeAttachmentReload = reads;
      await page.reload();
      await flushStartup(() => reads, beforeAttachmentReload);
      await receipt("Attachment retry").getByRole("button", {name: "Retry original"}).click();
      await expect(receipt("Attachment retry")).toContainText("Sent to Codex");
      assert.equal(sends.at(-1).clientUserMessageId, savedID);
      assert.deepEqual(sends.at(-1).attachmentIds, [attachmentID]);
      await page.evaluate(() => {
        window.restoreStorage = Storage.prototype.setItem;
        Storage.prototype.setItem = () => { throw new Error("Storage unavailable"); };
      });
      await receipt("Attachment retry").getByRole("button", {name: "Dismiss message", exact: true}).click();
      await expect(receipt("Attachment retry")).toBeVisible();
      await page.evaluate(() => { Storage.prototype.setItem = window.restoreStorage; });
      await receipt("Attachment retry").getByRole("button", {name: "Dismiss message", exact: true}).click();
      await expect(receipt("Attachment retry")).toHaveCount(0);
      assert.equal(await page.evaluate(savedID => JSON.parse(sessionStorage.getItem(
        `workspace-portal.send-attempt.example.thread-1.${savedID}`,
      )).dismissed, savedID), true);
      const beforeDismissedReload = reads;
      await page.reload();
      await flushStartup(() => reads, beforeDismissedReload);
      await expect(page.locator("#transcript")).toContainText("Timestamp fixture");
      await expect(receipt("Attachment retry")).toHaveCount(0);

      threadId = "thread-2";
      await refresh();
      await expect(timestamp).toBeEmpty();
      metadataPending = false;
      await refresh();
      await expect(timestamp).toHaveText(/^~/);

      let indexReads = 0, warning = "Session status is temporarily unavailable; showing the last known state.";
      let loading = false, statusCode = 200;
      await page.route("**/api/index-status", route => {
        indexReads++;
        return route.fulfill({status: statusCode, json: {sessions: [], operations: [], authoritative: false,
          generatedAt: "2099-01-01T00:00:00Z", warning, loading, error: "Access denied"}});
      });
      await page.goto(baseURL + "/");
      await flushStartup(() => indexReads);
      const indexWarning = page.locator("#index-status-warning");
      const indexSnapshotReads = () => page.evaluate(() => window.indexSnapshotReads);
      await expect.poll(indexSnapshotReads).toBeGreaterThan(0);
      const advanceIndexRefresh = async (milliseconds) => {
        const before = await indexSnapshotReads();
        await page.clock.runFor(milliseconds);
        await expect.poll(indexSnapshotReads).toBeGreaterThan(before);
      };
      await expect.poll(() => indexReads).toBeGreaterThan(0);
      await expect(indexWarning).toBeHidden();
      await advanceIndexRefresh(15_000);
      await page.clock.runFor(14_999);
      await expect(indexWarning).toBeHidden();
      await advanceIndexRefresh(1);
      await expect(indexWarning).toHaveText(warning);
      warning = "";
      await advanceIndexRefresh(15_000);
      await expect(indexWarning).toBeHidden();
      loading = true; warning = "Session status is loading.";
      indexReads = 0;
      await page.reload();
      await flushStartup(() => indexReads);
      await expect.poll(indexSnapshotReads).toBeGreaterThan(0);
      await expect.poll(() => indexReads).toBeGreaterThan(0);
      await page.clock.runFor(749); await expect(indexWarning).toBeHidden();
      await page.clock.runFor(1); await expect(indexWarning).toHaveText("");
      await expect(indexWarning).toBeHidden();
      loading = false; statusCode = 403;
      await page.clock.runFor(15_000);
      await expect(indexWarning).toHaveText("Access denied");
      assert.deepEqual(errors, []);
    } finally { await browser.close(); }
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
