
"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const {chromium, expect} = require("@playwright/test");
const baseURL = process.argv[2];
const rollback = process.env.PORTAL_ACK_ROLLBACK_APP;
const red = process.env.PORTAL_ACK_ROLLBACK_RED === "1";
const prior = process.env.PORTAL_ACK_PRIOR_APP;

(async () => {
  const browser = await chromium.launch({channel: "chromium"});
  try {
    for (const phase of red ? ["unsent"] : ["unknown", "unsent", "terminal", "omitted", "acknowledged"]) {
      const checkable = ["unknown", "unsent", "acknowledged"].includes(phase);
      const unsent = phase !== "unknown" && phase !== "acknowledged";
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      const errors = [], posts = [];
      let reads = 0, rollbackMounted = false, oldScripts = 0, lookupStatus = 409;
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
      await page.route(url => url.pathname.endsWith("/message"), async route => {
        const data = route.request().postDataJSON();
        const condition = route.request().headers()["x-workspace-worker-condition"];
        posts.push({data, condition});
        if (condition) return route.fulfill({status: lookupStatus, json: lookupStatus === 202 ?
          {clientUserMessageId: data.clientUserMessageId, turnId: "turn-2"} : {code: "message_delivery_unknown"}});
        if (posts.length > 1) return route.fulfill({status: 202, json: {clientUserMessageId: data.clientUserMessageId, turnId: "turn-2"}});
        if (!unsent) return route.abort("failed");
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
      if (phase === "terminal" || phase === "omitted") {
        await expect(original.getByRole("button", {name: "Retry original"})).toHaveCount(phase === "terminal" ? 0 : 1);
      }
      if (phase === "unknown") {
        transcript.entries.push({kind: "userMessage", itemId: "original", turnId: "turn-2", text: first.message,
          clientUserMessageId: first.clientUserMessageId,
          clientUserMessageDigest: require("node:crypto").createHash("sha256").update(first.message).digest("hex")});
        await history();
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
      const total = beforeRollback + (phase === "acknowledged" ? 3 : checkable ? 2 : 1);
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
