const assert = require("node:assert/strict");
const { chromium, expect } = require("@playwright/test");

const origin = new URL(process.argv[2]);
const modulePaths = [
  "/codex/assets/conversation.js",
  "/static/codex-providers.js",
  "/static/reset-credits.js",
];

(async () => {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  const app = Promise.withResolvers();
  const warm = Promise.withResolvers();
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    const requests = [];
    let historyReads = 0, returning = false, appRequested = false;
    page.on("request", request => {
      const url = new URL(request.url());
      if (modulePaths.includes(url.pathname)) requests.push(url.pathname);
      if (url.pathname.endsWith("/thread/page")) historyReads++;
    });
    await page.route(url => url.origin !== origin.origin, route => route.abort());
    await page.route(url => url.pathname === "/static/app.js", async route => {
      appRequested = true;
      await app.promise;
      await route.continue();
    });

    const row = "Synthetic preload control";
    await page.route("**/thread/page**", async route => {
      if (returning) await warm.promise;
      await route.fulfill({json: {
        threadId: "thread-1", status: "idle", hasOlder: false,
        entries: [{itemId: "preload-row", kind: "userMessage", text: row}],
      }});
    });
    await page.route("**/activity", route => route.fulfill({json: {
      threadId: "thread-1", currentState: "idle", observedAtMs: Date.now(),
    }}));
    await page.route("**/queue", route => route.fulfill({json: []}));

    await page.goto(new URL("/example/#codex", origin).href, {waitUntil: "commit"});
    // The real head must start all three requests while the app is held.
    await expect.poll(() => requests.length).toBe(3);
    await expect.poll(() => appRequested).toBe(true);
    assert.deepEqual([...requests].sort(), [...modulePaths].sort());
    assert.equal(historyReads, 0);

    app.resolve();
    const log = page.locator("#transcript-entries");
    await expect(log).toContainText(row);
    const coldReads = historyReads;
    returning = true;
    await page.locator('[data-session-tab="settings"]').click();
    await page.locator('[data-session-tab="codex"]').click();
    await expect.poll(() => historyReads).toBeGreaterThan(coldReads);
    await expect(log).toContainText(row);
    await expect(log).not.toContainText("Loading conversation");
    assert.deepEqual([...requests].sort(), [...modulePaths].sort());
    console.log(JSON.stringify({moduleRequests: requests, historyBeforeReturn: coldReads, historyDuringReturn: historyReads - coldReads}));
  } finally {
    app.resolve();
    warm.resolve();
    await browser.close();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
