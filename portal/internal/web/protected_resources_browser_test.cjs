"use strict";

const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");
const url = process.argv[2];

async function main() {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    const errors = [];
    let reads = 0, fileReads = 0, repositoryReads = 0, monitorReads = 0;
    page.on("pageerror", error => errors.push(error.message));
    page.on("request", request => {
      const path = new URL(request.url());
      if (path.pathname.endsWith("/directory") || path.search === "?section=repositories") {
        assert.match(request.headers()["x-workspace-conversation-scope"], /^[0-9a-f]{64}$/);
        if (path.pathname.endsWith("/directory")) fileReads++;
        else repositoryReads++;
      }
      if (path.pathname.endsWith("/monitors")) {
        assert.match(request.headers()["x-session-observation"], /^[0-9a-f]{64}$/);
        monitorReads++;
      }
      if (!request.url().endsWith("/details?section=resources")) return;
      assert.match(request.headers()["x-workspace-conversation-scope"], /^[0-9a-f]{64}$/);
      reads++;
    });
    await page.addInitScript(() => {
      const fetchPage = window.fetch;
      window.fixtureResources = null;
      window.fetch = (input, options) => {
        if (!window.fixtureResources || !String(input).endsWith("/details?section=resources")) return fetchPage(input, options);
        // Model a cached/late response that arrives despite an abort.
        return new Promise(resolve => window.fixtureResources.push({options, resolve}));
      };
    });
    await page.goto(url);
    const conversation = page.getByRole("tab", {name: "Conversation"});
    const resources = page.getByRole("tab", {name: "Resources"});
    const monitors = page.getByRole("tab", {name: "Monitors"});
    const refresh = page.locator("#resources").getByRole("button", {name: "Refresh", exact: true});
    const sample = page.locator("#session-resource-sample");
    const notice = page.locator("#session-resources-status");
    await expect(page.locator("#transcript .message")).toHaveCount(2);
    assert.equal(reads + monitorReads, 0, "conversation did not sample");
    {
      assert.equal(fileReads + repositoryReads, 0, "conversation did not load hidden panels");
      await page.getByRole("tab", {name: "Files", exact: true}).click();
      await expect.poll(() => fileReads).toBe(1);
      await page.getByRole("tab", {name: /^Repositories(?: |$)/}).click({timeout: 3000});
      await expect(page.getByRole("heading", {name: "Repositories", exact: true})).toBeVisible();
      assert.equal(repositoryReads, 1);
      await page.goBack();
      await expect(page.getByRole("tab", {name: "Files", exact: true})).toHaveAttribute("aria-selected", "true");
      await page.goBack();
      await expect(conversation).toHaveAttribute("aria-selected", "true");
    }
    const beforeResources = page.locator('[aria-label="Session sections"] > a[data-session-tab]:has(+ a[data-session-tab="resources"])');
    await beforeResources.focus();
    await beforeResources.press("ArrowDown");
    await expect(resources).toBeFocused();
    await expect(page).toHaveURL(url + "#resources");
    await expect(sample).toContainText("8 PiB");
    await expect(sample.locator('[title="9007199254740993 bytes"]')).toHaveText("8 PiB");
    await expect(sample).toContainText("8 B (Partial)");
    await expect(refresh).toHaveCount(0);
    assert.equal(reads, 1, "one entry sample");
    assert.equal(monitorReads, 0, "Resources must not read Monitors");
    await resources.press("ArrowDown");
    await expect(monitors).toBeFocused();
    await expect(page).toHaveURL(url + "#monitors");
    await expect(page.locator("[data-monitor-status]")).toHaveText("Monitor visibility is not supported by this server.");
    assert.equal(monitorReads, 1, "one demand-only monitor read");
    assert.equal(reads, 1, "Monitors must not read Resources");
    await expect(sample).toBeEmpty();
    await conversation.click();

    // Deliver held replies in reverse order across rail and visibility changes.
    await page.clock.install();
    await page.evaluate(() => { window.fixtureResources = []; });
    const waiting = () => page.evaluate(() => window.fixtureResources.length);
    const answer = (position, html, status = 200, code) => page.evaluate(({position, html, status, code}) => {
      const {options, resolve} = window.fixtureResources[position];
      const scope = new Headers(options.headers).get("X-Workspace-Conversation-Scope");
      const payload = code ? {code} : {sessionBackend: "snajpagent", conversationScope: scope, resourcesHTML: html};
      resolve(Response.json(payload, {status}));
    }, {position, html, status, code});
    await resources.click();
    await expect.poll(waiting).toBe(1);
    await page.evaluate(() => {
      document.dispatchEvent(new CustomEvent("session-section-change", {detail: "resources"}));
      document.dispatchEvent(new Event("visibilitychange"));
    });
    assert.equal(await waiting(), 1, "duplicate activation did not start a parallel read");
    await conversation.click();
    await resources.click();
    await expect.poll(waiting).toBe(2);
    await answer(1, "<p>Current sample</p>");
    await expect(sample).toHaveText("Current sample");
    await answer(0, "<p>Expired sample</p>");
    await expect(sample).toHaveText("Current sample");

    await page.evaluate(() => {
      Object.defineProperty(document, "hidden", {configurable: true, value: true});
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await expect(sample).toBeEmpty();
    await page.clock.fastForward(30_000);
    assert.equal(await waiting(), 2, "hidden panel must not read");
    await page.evaluate(() => {
      delete document.hidden;
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await expect.poll(waiting).toBe(3);
    await conversation.click();
    await resources.click();
    await expect.poll(waiting).toBe(4);
    await answer(3, "<p>Recovered sample</p>");
    await expect(sample).toHaveText("Recovered sample");
    await answer(2, "", 404, "conversation_scope_retired");
    await expect(sample).toHaveText("Recovered sample");
    await expect(notice).toBeHidden();

    await page.clock.fastForward(30_000);
    await expect.poll(waiting).toBe(5);
    await answer(4, "", 404, "conversation_scope_retired");
    await expect(sample).toBeEmpty();
    await expect(notice).toHaveText("Resources are unavailable.");
    await page.clock.fastForward(30_000);
    assert.equal(await waiting(), 5, "retired scope must not read");
    await expect(refresh).toHaveCount(0);
    await expect(page.locator("#transcript .message")).toHaveCount(0);
    assert.deepEqual(errors, []);
    console.log("Mounted Resources panel verified");
  } finally {
    await browser.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
