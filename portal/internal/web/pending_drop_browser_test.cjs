"use strict";
const assert = require("node:assert/strict");
const {chromium, firefox, expect} = require("@playwright/test");
(async () => {
  for (const [engine, held] of [[chromium, false], [chromium, true], [firefox, false], [firefox, true]]) {
    const browser = await engine.launch({headless: true, ...(engine === chromium ? {channel: "chromium"} : {})});
    try {
      const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 390, height: 844}});
      const sends = [], errors = [];
      const original = "653332e7-a404-46cf-a8d3-743730a3dd61", later = "653332e7-a404-46cf-a8d3-743730a3dd62";
      page.on("pageerror", error => errors.push(error.message));
      await page.addInitScript(({original, later}) => {
        if (sessionStorage.getItem("drop-fixture")) return;
        const entries = [
          {id: original, message: "Unknown original", action: "send", state: "unknown", attachmentIds: []},
          {id: later, message: "Later message", action: "send", state: "waiting", attachmentIds: []},
        ];
        for (const entry of entries) sessionStorage.setItem(`workspace-portal.send-attempt.example.thread-1.${entry.id}`, JSON.stringify(entry));
        sessionStorage.setItem("workspace-portal.message-dispatch.example.thread-1", JSON.stringify({schema: 1, entries}));
        sessionStorage.setItem("drop-fixture", "1");
      }, {original, later});
      if (held) await page.route(url => url.pathname === "/example/", async route => {
        const response = await route.fetch();
        const html = await response.text();
        assert.match(html, /data-execution-held="false"/);
        await route.fulfill({response, body: html.replace('data-execution-held="false"', 'data-execution-held="true"')});
      });
      await page.route("**/api/sessions/example/details", route => route.fulfill({json: {
        interactive: true, readyMembers: [], repositoriesHTML: "", artifactsHTML: "",
        recovery: {state: held ? "idle" : "active", executionHeld: held},
      }}));
      await page.route(/\/(?:api\/sessions|codex\/conversations)\/example\/(?:thread(?:\/page)?|message)(?:\?.*)?$/, async route => {
        if (route.request().method() === "POST") {
          const body = route.request().postDataJSON();
          sends.push({body, condition: route.request().headers()["x-workspace-worker-condition"]});
          await route.fulfill({json: {clientUserMessageId: body.clientUserMessageId, turnId: "fixture-turn"}});
        } else await route.fulfill({json: {threadId: "thread-1", status: "idle", collaborationMode: "default",
          entries: [{kind: "agentMessage", itemId: "ready", text: "History fixture ready"}], hasOlder: false}});
      });
      await page.goto(process.argv[2] + "/example/");
      await expect(page.locator("#transcript")).toContainText("History fixture ready");
      const receipts = page.locator("#message-receipts");
      const unknown = receipts.locator(".message-receipt").filter({hasText: "Unknown original"});
      await expect(unknown).toContainText("Outcome unknown");
      const copy = unknown.getByRole("button", {name: "Send another copy…", exact: true});
      if (held) await expect(copy).toBeDisabled();
      else await expect(copy).toBeEnabled();
      const prompt = page.locator('#message-form textarea[name="message"]');
      await prompt.fill("Keep my draft");
      page.once("dialog", dialog => {assert.match(dialog.message(), /may already have received/); void dialog.dismiss();});
      await unknown.getByRole("button", {name: "Drop message"}).click();
      await expect(unknown).toBeVisible();
      assert.deepEqual(sends, [], "Canceling Drop must keep the original FIFO barrier.");
      page.once("dialog", dialog => void dialog.accept());
      await unknown.getByRole("button", {name: "Drop message"}).click();
      await expect(unknown).toHaveCount(0);
      await expect(prompt).toHaveValue("Keep my draft");
      if (held) {
        await expect(receipts).toContainText("Waiting to send");
        assert.deepEqual(sends, [], "Drop must keep the successor held until explicit resume.");
        await page.reload();
        await expect(unknown).toHaveCount(0);
        await expect(receipts).toContainText("Later message");
        await expect(page.locator("#session-recovery-message")).toHaveText("Session is ready for input.");
        assert.deepEqual(sends, [], "Reload must keep the successor held.");
        await receipts.getByRole("button", {name: "Resume sending"}).click();
      }
      const successor = {body: {clientUserMessageId: later, message: "Later message", retry: false}, condition: undefined};
      await expect.poll(() => sends).toEqual([successor]);
      await expect(receipts).toContainText("Sent to Codex");
      await page.reload();
      await expect(unknown).toHaveCount(0);
      await expect(page.locator("#transcript")).toContainText("History fixture ready");
      assert.deepEqual(sends, [successor], "Reload must not reissue the original or the accepted successor.");
      assert.deepEqual(errors, []);
      console.log(`${engine.name()}/${held ? "held" : "ready"}: original untouched, successor accepted once after ${held ? "explicit Resume" : "confirmed Drop"}`);
    } finally {await browser.close();}
  }
})().catch(error => {console.error(error); process.exitCode = 1;});
