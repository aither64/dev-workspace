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
    page.on("request", request => routes.push(new URL(request.url()).pathname));
    await page.goto(`${process.argv[2]}/sidebar-fixture/`);
    const team = page.getByRole("tab", {name: "Team (2)", exact: true});
    await expect(team).toBeVisible();
    await expect(page.getByRole("tab", {name: "Repositories (?)", exact: true})).toBeVisible();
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
    await page.getByRole("tab", {name: "Repositories (?)", exact: true}).click();
    await expect(page.getByRole("tab", {name: "Repositories (3)", exact: true})).toBeVisible();
    assert.equal(routes.filter(path => path.endsWith("/details")).length, 1);
    assert.equal(routes.filter(path => path.endsWith("/team")).length, 1);
    await page.setExtraHTTPHeaders({"X-Fixture-Limits": "unavailable"});
    await page.reload();
    await expect(limits).toContainText("?");
    await limits.click();
    await expect(page.getByText("Limits unavailable.", {exact: true})).toBeVisible();
    assert.equal(routes.filter(path => path.startsWith("/api/codex-limits") || path.startsWith("/api/codex-providers")).length, 0);
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
