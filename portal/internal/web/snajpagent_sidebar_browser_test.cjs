"use strict";

const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");

(async () => {
  const browser = await chromium.launch({channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 390, height: 844}});
    await page.addInitScript(() => {
      Object.defineProperty(navigator, "clipboard", {value: {writeText: async value => { window.fixtureCopied = value; }}});
    });
    const routes = [];
    page.on("request", request => {
      const url = new URL(request.url());
      routes.push(url.pathname + url.search);
    });
    await page.clock.install();
    const countPath = "/api/sessions/sidebar-fixture/details?section=repository-count";
    await page.route("**/sidebar-fixture/thread/page", route => route.fulfill({
      json: {threadId: "sidebar-thread", status: "idle", entries: [], hasOlder: false, olderCursor: null},
    }));
    await page.goto(`${process.argv[2]}/sidebar-fixture/`);
    const team = page.getByRole("tab", {name: "Team (2)", exact: true});
    await expect(team).toBeVisible();
    const repositories = page.locator("#session-tab-repositories");
    const count = repositories.locator(".rail-label");
    await expect(count).toHaveText("Repositories (3)");
    assert.equal(routes.filter(path => path === countPath).length, 1);
    const latestCount = async (state, expected, reads) => {
      await page.setExtraHTTPHeaders({"X-Fixture-Repository-Count": state});
      const response = page.waitForResponse(reply => new URL(reply.url()).pathname + new URL(reply.url()).search === countPath &&
        reply.request().headers()["x-fixture-repository-count"] === state);
      await page.clock.fastForward(65_000);
      await response;
      await expect(count).toHaveText(`Repositories (${expected})`);
      await expect(page.locator("#repositories")).toBeHidden();
      await expect(page.locator("#repositories")).toBeEmpty();
      assert.equal(routes.filter(path => path === countPath).length, reads);
      assert.equal(routes.filter(path => path.endsWith("/details?section=repositories")).length, 0);
    };
    await latestCount("added", "4", 2);
    await latestCount("removed", "2", 3);
    await latestCount("wrong-scope", "2~", 4);
    await latestCount("unavailable", "2~", 5);
    const limits = page.locator(".codex-limits-toggle");
    await expect(limits).toContainText("76%");
    assert.equal(routes.filter(path => path.endsWith("/provider-limits")).length, 1);
    await limits.click();
    await expect(page.locator("#codex-limits-panel")).toBeVisible();
    await expect(page.getByText("Fixture Gateway", {exact: true})).toBeVisible();
    await page.keyboard.press("Escape");
    await page.getByRole("tab", {name: "Handoff", exact: true}).click();
    await expect(page.locator("#handoff")).toBeVisible();
    await page.locator("#handoff").getByRole("button", {name: "Copy"}).click();
    await expect.poll(() => page.evaluate(() => window.fixtureCopied)).toBe("https://workspace.example/sidebar-fixture/");
    await team.click();
    await expect(page.getByRole("tab", {name: "Team (3)", exact: true})).toBeVisible();
    await repositories.click();
    await expect(page.getByRole("tab", {name: "Repositories (3)", exact: true})).toBeVisible();
    assert.equal(routes.filter(path => path.endsWith("/details?section=repositories")).length, 1);
    assert.equal(routes.filter(path => path.endsWith("/team")).length, 1);
    await page.setExtraHTTPHeaders({"X-Fixture-Limits": "unavailable"});
    await page.reload();
    await expect(limits).toContainText("?");
    await limits.click();
    await expect(page.getByText("Limits unavailable.", {exact: true})).toBeVisible();
    assert.equal(routes.filter(path => path.startsWith("/api/codex-limits") || path.startsWith("/api/codex-providers")).length, 0);
    await page.goto(`${process.argv[2]}/sidebar-codex-fixture/`);
    await expect(page.getByRole("tab", {name: "Repositories (2)", exact: true})).toBeVisible();
    await expect(page.locator("#repositories")).toBeHidden();
    assert.equal(routes.filter(path => path.includes("/sidebar-codex-fixture/details?section=repository-count")).length, 0);
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
