
"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const {chromium, expect} = require("@playwright/test");
const baseURL = process.argv[2];
const rollback = process.env.PORTAL_ACK_ROLLBACK_APP;
const red = process.env.PORTAL_ACK_ROLLBACK_RED === "1";
const prior = process.env.PORTAL_ACK_PRIOR_APP;


async function continuingRecovery(browser) {
  const page = await browser.newPage({ignoreHTTPSErrors: true});
  const posts = [], errors = [];
  let reads = 0, releaseLookup, readsAtFinalCheck, accepted;
  await page.addInitScript(() => {
    window.EventSource = class {
      constructor() { window.receiptEvents = this; queueMicrotask(() => this.onopen?.()); }
      addEventListener() {}
      close() {}
    };
  });
  page.on("pageerror", error => errors.push(error.message));
  try {
    await page.route("**/api/sessions/example/**", route => {
      const op = new URL(route.request().url()).pathname.split("/").at(-1);
      if (op === "thread" || op === "page") {
        reads++;
        return route.fulfill({json: {threadId: "thread-1", status: "idle", collaborationMode: "default",
          model: "model-1", reasoningEffort: "medium", latestTurnId: "turn-1", metadataPending: false, hasOlder: false,
          entries: [{kind: "agentMessage", itemId: "ready", text: "Ready fixture"}]}});
      }
      if (op === "pending" || op === "queue") return route.fulfill({json: []});
      if (op === "reconcile") return route.fulfill({json: {ok: true}});
      if (op === "activity") return route.fulfill({json: {currentState: "idle", coverageComplete: true}});
      if (op === "details") return route.fulfill({json: {readyMembers: [], interactive: true,
        recovery: {state: "active"}, repositoriesHTML: "", artifactsHTML: ""}});
      return route.continue();
    });
    await page.route(url => url.pathname.endsWith("/message"), async route => {
      const request = route.request();
      const data = request.postDataJSON();
      const condition = request.headers()["x-workspace-worker-condition"];
      const guarded = new URL(request.url()).pathname === "/codex/conversations/example/message";
      assert.equal(request.method(), "POST");
      assert.equal(guarded, condition !== undefined, "only the guarded route can check delivery");
      posts.push({data, condition});
      if (posts.length === 1) {
        const response = await route.fetch();
        assert.equal(response.status(), 202, await response.text());
        accepted = await response.json();
        assert.equal(accepted.clientUserMessageId, data.clientUserMessageId);
        assert(accepted.turnId);
        return route.abort("failed");
      }
      if (posts.length === 2) return route.fulfill({status: 503, json: {error: "Codex service is unavailable"}});
      if (posts.length === 3) {
        await new Promise(resolve => { releaseLookup = resolve; });
        return route.fulfill({status: 409, json: {code: "message_delivery_unknown"}});
      }
      if (!condition) return route.continue();
      readsAtFinalCheck = reads;
      return route.fulfill({status: 202, json: accepted});
    });
    const time = new Date("2026-10-18T12:00:00Z");
    await page.clock.install({time});
    await page.clock.pauseAt(new Date(time.getTime() + 1000));
    await page.goto(baseURL + "/example/#codex");
    const until = async (count, advance = 300) => expect.poll(async () => {
      await page.clock.runFor(advance);
      return posts.length;
    }).toBe(count);
    await expect.poll(async () => { await page.clock.runFor(0); return reads; }).toBeGreaterThan(0);
    await expect.poll(async () => {
      await page.clock.runFor(250);
      return page.locator("#transcript").textContent();
    }).toContain("Ready fixture");
    const input = page.locator('#message-form textarea[name="message"]');
    const send = page.locator("#message-send");
    const owner = await page.locator("body").getAttribute("data-session-observation");
    assert.match(owner, /^[a-f0-9]{64}$/);
    await expect(page.locator("#message-upload-controls .codex-upload-toggle")).toBeEnabled();
    await page.locator('#message-form input[type="file"]').setInputFiles(["one.txt", "two.txt"].map(name =>
      ({name, mimeType: "text/plain", buffer: Buffer.from(name)})));
    const ready = page.locator("#message-uploads .codex-attachment-detail").filter({hasText: "Ready"});
    await expect(ready).toHaveCount(2);
    const files = await page.evaluate(() => JSON.parse(localStorage.getItem("workspace-portal.upload-draft.example.thread-1")).map(file => file.id));
    await send.click(); // File-only is an ordinary Send.
    await until(1, 250);
    const first = posts[0].data;
    assert.equal(first.message, "");
    assert.deepEqual(first.attachmentIds, files);
    const original = page.locator('#message-receipts [data-receipt-state="unknown"]');
    await expect(original).toContainText("Checking delivery");
    await expect(original.getByRole("button", {name: /Retry original|another copy|Check delivery/i})).toHaveCount(0);
    await input.fill("Waiting follower");
    await send.click();
    await input.fill("Keep draft");
    await until(2);
    assert.deepEqual(posts[1], {data: {...first, retry: true}, condition: owner + "/thread-1"});
    await until(3, 500);
    await page.clock.runFor(5000);
    assert.equal(posts.length, 3, "a slow receipt check cannot overlap itself");
    const applied = reads;
    const miss = page.waitForResponse(response => response.status() === 409 && response.url().endsWith("/message"));
    releaseLookup();
    await miss;
    await page.clock.runFor(4500);
    await until(5, 1000);
    assert.equal(readsAtFinalCheck, applied, "a lookup miss must not force a History read before the next check");
    assert.deepEqual(posts.slice(2, 4), [posts[1], posts[1]]);
    assert.equal(posts[4].data.message, "Waiting follower");
    assert.equal(posts[4].condition, undefined);
    await expect(original).toHaveCount(0);
    await expect(input).toHaveValue("Keep draft");
    await page.clock.runFor(60_000);
    assert.equal(posts.length, 5, "settled receipt checks must stop");
    assert.deepEqual(errors, []);
  } finally { await page.close(); }
}

(async () => {
  const browser = await chromium.launch({channel: "chromium"});
  try {
    if (!red) await continuingRecovery(browser);
    if (process.env.PORTAL_ACK_P34_ONLY === "1") return;
    for (const phase of red ? ["unsent"] : ["fifo-write", "unknown", "quota", "unsent", "terminal", "omitted", "acknowledged"]) {
      const checkable = ["fifo-write", "unknown", "quota", "unsent", "acknowledged"].includes(phase);
      const unsent = !["fifo-write", "unknown", "quota", "acknowledged"].includes(phase);
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      const errors = [], posts = [];
      let reads = 0, rollbackMounted = false, oldScripts = 0, lookupStatus = 409, acknowledgements = 0;
      const transcript = {threadId: "thread-1", status: "idle", latestTurnId: "turn-1",
        collaborationMode: "default", model: "model-1", reasoningEffort: "medium", metadataPending: false, hasOlder: false, entries: [{kind: "agentMessage", itemId: "ready", text: "Ready fixture"}]};
      await page.addInitScript(() => {
        window.EventSource = class {
          constructor() { window.ackEvents = this; queueMicrotask(() => this.onopen?.()); }
          addEventListener() {}
          close() {}
        };
      });
      page.on("pageerror", error => { errors.push(error.message); console.error(error.message); });
      page.on("dialog", dialog => dialog.accept());
      const api = async route => {
        const op = new URL(route.request().url()).pathname.split("/").at(-1);
        if (op === "page" || op === "thread") { reads++; return route.fulfill({json: transcript}); }
        if (op === "pending" || op === "queue") return route.fulfill({json: []});
        if (op === "details") return route.fulfill({json: {readyMembers: [], interactive: true, recovery: {state: "active"}, repositoriesHTML: "", artifactsHTML: ""}});
        if (op === "reconcile") return route.fulfill({json: {ok: true}});
        if (op === "activity") return route.fulfill({json: {currentState: "idle", coverageComplete: true}});
        return route.continue();
      };
      await page.route("**/api/sessions/example/**", api);
      if (phase === "quota") await page.route(url => url.pathname.endsWith("/message-ack"), route => {
        acknowledgements++;
        return route.fulfill({status: 503, json: {error: "Acknowledgement unavailable"}});
      });
      if (phase === "fifo-write") await page.route(url => url.pathname.endsWith("/message-ack"), route => {
        acknowledgements++;
        const ids = route.request().postDataJSON().acknowledgements.map(row => row.clientUserMessageId);
        return route.fulfill({json: {acknowledgedClientUserMessageIds: ids}});
      });
      await page.route(url => url.pathname.endsWith("/message"), async route => {
        const data = route.request().postDataJSON();
        const condition = route.request().headers()["x-workspace-worker-condition"];
        posts.push({data, condition});
        if (condition) return route.fulfill({status: lookupStatus, json: lookupStatus === 202 ?
          {clientUserMessageId: data.clientUserMessageId, turnId: "turn-2"} : {code: "message_delivery_unknown"}});
        if (posts.length > 1) return route.fulfill({status: 202, json: {clientUserMessageId: data.clientUserMessageId, turnId: "turn-2"}});
        if (!unsent) {
          if (phase === "quota") {
            const response = await route.fetch();
            assert.equal(response.status(), 202, await response.text());
            assert.equal((await response.json()).clientUserMessageId, data.clientUserMessageId);
          }
          return route.abort("failed");
        }
        return route.fulfill({status: 503, json: {code: "message_not_sent", notSent: true,
          ...(phase === "omitted" ? {} : {retryable: phase === "unsent"})}});
      });
      if (rollback) await page.route(url => url.pathname === "/static/app.js", route => {
        const path = rollbackMounted ? rollback : prior;
        if (rollbackMounted) oldScripts++;
        return path ? route.fulfill({contentType: "application/javascript", body: fs.readFileSync(path)}) : route.continue();
      });
      const time = new Date("2026-10-18T12:00:00Z");
      await page.clock.install({time});
      await page.clock.pauseAt(new Date(time.getTime() + 1000));
      const readAfter = async (previous, advance = 300) => {
        await expect.poll(async () => { await page.clock.runFor(advance); return reads; }).toBeGreaterThan(previous);
        await expect.poll(async () => {
          await page.clock.runFor(0);
          return page.locator("#transcript").textContent();
        }).toContain("Ready fixture");
      };
      const history = async () => {
        const previous = reads;
        await page.evaluate(() => window.ackEvents.onmessage());
        await readAfter(previous);
      };
      await page.goto(baseURL + "/example/#codex");
      await readAfter(0);
      const owner = await page.locator("body").getAttribute("data-session-observation");
      assert.match(owner, /^[a-f0-9]{64}$/);
      const input = page.locator('#message-form textarea[name="message"]');
      const receipt = text => page.locator(".message-receipt").filter({hasText: text});
      await input.fill("Original recovery message");
      await page.locator("#message-send").click();
      const original = receipt("Original recovery message");
      await expect(original).toHaveAttribute("data-receipt-state", unsent ? "unsent" : "unknown");
      const first = posts[0].data;
      await input.fill("Waiting successor");
      await page.locator("#message-send").click();
      await expect(receipt("Waiting successor")).toContainText("Waiting to send");
      await input.fill("Keep the draft");
      if (!red) await history();
      if (!red && checkable) {
        await expect.poll(async () => { await page.clock.runFor(0); return posts.length; }).toBe(2);
        assert.deepEqual(posts[1], {data: {...first, retry: true}, condition: owner + "/thread-1"});
        // Routine History refreshes while still connected do not poll receipts.
        for (let i = 0; i < 2; i++) await history();
      } else {
        assert.equal(posts.length, 1, phase);
      }
      const records = () => page.evaluate(id => ({
        receipt: JSON.parse(sessionStorage.getItem("workspace-portal.send-attempt.example.thread-1." + id)),
        order: JSON.parse(sessionStorage.getItem("workspace-portal.message-dispatch.example.thread-1")).entries[0],
      }), first.clientUserMessageId);
      const saved = await records();
      if (red) {
        assert.equal(saved.order.retryable, true);
        assert.equal(saved.receipt.retryable, true);
      } else {
        for (const part of [saved.order, saved.receipt]) {
          assert.equal(part.message, first.message);
          assert.equal(part.codexObservation, owner);
          assert.equal(part.codexLookupOnly, phase === "unsent" ? true : undefined);
          if (phase === "terminal") assert.equal(part.retryable, false);
          else if (unsent || part === saved.receipt) assert.equal(part.retryable, undefined);
        }
      }
      await expect(input).toHaveValue("Keep the draft");
      const beforeRollback = posts.length;
      assert.equal(beforeRollback, !red && checkable ? 2 : 1);
      if (rollback && (phase === "unknown" || phase === "unsent")) {
        rollbackMounted = true;
        const previous = reads;
        await page.reload();
        // Keep the 250 ms legacy auto-retry timer paused until the mounted
        // old page has actually applied its initial transcript.
        await readAfter(previous, 0);
        assert.equal(oldScripts, 1, "the rollback asset did not mount");
        await expect(input).toBeEnabled();
        await history();
        for (let tick = 0; tick < 10; tick++) {
          await page.clock.runFor(2500);
          // Let replies from the triggered refreshes reach the mounted app.
          await page.evaluate(() => Promise.resolve());
        }
        if (red) {
          await expect.poll(async () => { await page.clock.runFor(3000); return posts.length; }).toBeGreaterThan(beforeRollback);
          assert.equal(posts[beforeRollback].condition, undefined);
          assert.deepEqual(posts[beforeRollback].data, {...first, retry: true});
          console.log("Prior writer reproduced unconditioned same-ID issue after actual rollback.");
          continue;
        }
        assert.equal(posts.length, beforeRollback, "rollback issued an ordinary Send");
        await expect(original).toHaveAttribute("data-receipt-state", phase);
        rollbackMounted = false;
      }
      const previous = reads;
      lookupStatus = 412; // The actual predecessor handler is checked in Go.
      await page.reload();
      await readAfter(previous);
      await input.fill("Keep the draft");
      if (checkable) {
        await expect.poll(async () => { await page.clock.runFor(0); return posts.length; }).toBe(beforeRollback + 1);
        assert.deepEqual(posts.at(-1), {data: {...first, retry: true}, condition: owner + "/thread-1"});
      }
      await history();
      assert.equal(posts.length, checkable ? beforeRollback + 1 : beforeRollback);
      assert.deepEqual(await records(), saved);
      await expect(original).toHaveAttribute("data-receipt-state", unsent ? "unsent" : "unknown");
      await expect(input).toHaveValue("Keep the draft");
      if (checkable) {
        await expect(original).toContainText("Delivery couldn’t be verified.");
        await expect(original.getByRole("button", {name: /Retry original|another copy|Check delivery/i})).toHaveCount(0);
      }
      if (phase === "terminal" || phase === "omitted") {
        await expect(original.getByRole("button", {name: "Retry original"})).toHaveCount(phase === "terminal" ? 0 : 1);
      }
      if (phase === "unknown" || phase === "quota" || phase === "fifo-write") {
        const observed = {kind: "userMessage", itemId: "original", turnId: "turn-2", text: first.message,
          clientUserMessageId: first.clientUserMessageId,
          clientUserMessageDigest: require("node:crypto").createHash("sha256").update(first.message).digest("hex")};
        if (phase === "quota") {
          await page.evaluate(id => {
            const key = "workspace-portal.send-attempt.example.thread-1." + id;
            const setItem = Storage.prototype.setItem;
            window.rejectedObservations = 0;
            Storage.prototype.setItem = function(name, value) {
              if (this === sessionStorage && name === key && JSON.parse(value).state === "observed") {
                window.rejectedObservations++;
                throw new DOMException("Receipt exceeds quota", "QuotaExceededError");
              }
              return setItem.call(this, name, value);
            };
          }, first.clientUserMessageId);
          transcript.entries.push(observed);
          await history();
          await expect.poll(() => page.evaluate(() => window.rejectedObservations)).toBeGreaterThan(0);
          const afterQuota = await records();
          const acksAfterQuota = acknowledgements;

          // The next mount has working storage but its first page omits the
          // delivered row. Only the retained order can fence its old receipt.
          transcript.entries.pop();
          const beforeReload = reads;
          await page.reload();
          await readAfter(beforeReload);
          await expect(original).toHaveAttribute("data-receipt-state", "unknown");
          const unsafeActions = original.getByRole("button", {name: /Retry original|another copy|Check delivery/i});
          assert.equal(await unsafeActions.count(), 0, "a rejected observation exposed resend actions after reload");
          assert.deepEqual(afterQuota, saved, "the failed receipt write retired the order despite writable FIFO storage");
          assert.equal(acksAfterQuota, 0, "an undurable observation cannot acknowledge delivery");
          assert.deepEqual(await records(), saved);
          await expect.poll(async () => { await page.clock.runFor(250); return posts.length; }).toBe(beforeRollback + 2);
          assert.deepEqual(posts.at(-1), {data: {...first, retry: true}, condition: owner + "/thread-1"});
          assert.equal(posts.filter(post => !post.condition).length, 1, "the follower must wait for durable observation");
          await input.fill("Keep the draft");
        }
        if (phase === "fifo-write") {
          await page.evaluate(id => {
            const key = "workspace-portal.message-dispatch.example.thread-1";
            const setItem = Storage.prototype.setItem;
            window.rejectedFIFORemovals = 0;
            Storage.prototype.setItem = function(name, value) {
              if (this === sessionStorage && name === key && JSON.parse(this.getItem(key)).entries[0]?.id === id &&
                  !JSON.parse(value).entries.some(entry => entry.id === id)) {
                window.rejectedFIFORemovals++;
                throw new DOMException("FIFO write unavailable", "QuotaExceededError");
              }
              return setItem.call(this, name, value);
            };
          }, first.clientUserMessageId);
          transcript.entries.push(observed);
          await history();
          await expect.poll(() => page.evaluate(() => window.rejectedFIFORemovals)).toBeGreaterThan(0);
          // Let the acknowledgement scheduler and response finish while only
          // writes which remove this FIFO head are refused.
          await history();
          const held = await records();
          assert.deepEqual(held.order, saved.order);
          assert.deepEqual(held.receipt, {...saved.receipt, state: "observed", transcriptDigest: observed.clientUserMessageDigest},
            "an observed receipt must survive a failed FIFO write");
          assert.equal(acknowledgements, 0, "the queued receipt must remain unacknowledged");
          assert.equal(posts.length, beforeRollback + 1, "the follower must wait for the FIFO write");

          // The delivered row is absent on reload. Working storage and the
          // exact preserved observation alone release the waiting follower.
          transcript.entries.pop();
          const beforeReload = reads;
          await page.reload();
          await readAfter(beforeReload);
          await input.fill("Keep the draft");
          await expect.poll(() => posts.length).toBe(beforeRollback + 2);
          assert.equal(posts.findLast(post => !post.condition).data.message, "Waiting successor");
          assert.deepEqual((await records()).receipt, held.receipt);
          assert.equal(acknowledgements, 0);
          assert.equal(posts.filter(post => post.data.clientUserMessageId === first.clientUserMessageId).length, beforeRollback + 1);
        }
        transcript.entries.push(observed);
        await history();
        if (phase === "fifo-write") {
          await expect.poll(() => acknowledgements).toBe(1);
          await expect.poll(async () => (await records()).receipt).toBe(null);
        }
        if (phase === "quota") {
          await expect.poll(async () => (await records()).receipt?.state).toBe("observed");
          await expect(original).toHaveCount(0);
          console.log("Quota rejection retained the original FIFO through reload; durable History released one successor.");
        }
      } else if (phase === "acknowledged") {
        lookupStatus = 202;
        const beforeReconnect = reads;
        await page.reload();
        await readAfter(beforeReconnect);
        await input.fill("Keep the draft");
        await expect(original).toContainText("Sent to Codex");
        assert.deepEqual(posts[beforeRollback + 1], {data: {...first, retry: true}, condition: owner + "/thread-1"});
      } else {
        await original.getByRole("button", {name: "Drop message"}).click();
      }
      const total = beforeRollback + (["acknowledged", "quota"].includes(phase) ? 3 : checkable ? 2 : 1);
      await expect.poll(() => posts.length).toBe(total);
      assert.equal(posts.at(-1).data.message, "Waiting successor");
      assert.equal(posts.at(-1).data.retry, false);
      assert.equal(posts.at(-1).condition, undefined);
      await history();
      assert.equal(posts.length, total);
      await expect(input).toHaveValue("Keep the draft");
      assert.deepEqual(errors, []);
      console.log(phase + ": preserved refusal and draft, one FIFO successor");
      await page.close();
    }
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
