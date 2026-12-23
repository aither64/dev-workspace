const assert = require("node:assert/strict");
const { chromium, expect } = require("@playwright/test");
const [baseURL, review, olderReview] = process.argv.slice(2);

(async () => {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    const requests = [];
    page.on("request", request => {
      const url = new URL(request.url());
      if (url.pathname.startsWith("/api/sessions/example/repository-")) requests.push(url);
    });
    await page.goto(baseURL + "/example/?tab=repositories");
    const panel = page.locator("#repositories");
    const retained = panel.locator('[data-repository-section="retained"]');
    const card = panel.locator('[data-repository-name="project"]');
    const compare = card.locator("[data-review-branch]");
    await expect(retained.locator(":scope > summary")).toHaveText("Branches without a local checkout (1)");
    await expect(retained).not.toHaveAttribute("open");
    await expect(panel.locator(".repository-overview")).toBeVisible();
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.deepEqual(requests, [], "a collapsed retained card issued review requests");

    await retained.locator(":scope > summary").click();
    await expect(compare).toHaveAttribute("href", new RegExp("review=" + review));
    await expect(card.locator("[data-review-worktree]")).toHaveCount(0);
    await expect(card.locator("[data-review-refresh]")).toBeHidden();
    assert.equal(requests.filter(url => url.pathname.endsWith("/repository-history") &&
      url.searchParams.get("saved") === "1").length, 1);
    assert(!requests.some(url => url.pathname.endsWith("/repository-states")), "an absent checkout was polled");
    await compare.click();
    await expect(panel.locator(".repository-review-heading")).toBeVisible();
    assert.equal(new URL(page.url()).searchParams.get("review"), review);
    await page.evaluate(id => {
      const url = new URL(location.href);
      url.searchParams.set("review", id);
      history.replaceState(null, "", url);
      dispatchEvent(new PopStateEvent("popstate"));
    }, olderReview);
    await expect(panel.locator(".repository-comparison .empty")).toHaveText("No changed files between these revisions.");
    await expect(panel.locator(".repository-comparison-changed")).toBeHidden();
    await page.goBack();
    await expect(retained).toBeVisible();
    await page.evaluate(() => { window.retainedCard = document.querySelector("#repositories [data-repository-id]"); });

    const setCheckout = async present => {
      const details = page.waitForResponse(response => response.url().includes("/api/sessions/example/details"));
      const response = await page.request.post(baseURL + "/fixture/checkout?present=" + Number(present));
      assert.equal(response.status(), 204);
      await page.evaluate(() => dispatchEvent(new Event("focus")));
      assert((await details).ok());
    };
    await setCheckout(true);
    await expect(panel.locator('[data-repository-section="local"] > h3')).toHaveText("Local checkouts (1)");
    await expect(card.locator("[data-review-worktree]")).toHaveCount(2);
    await expect(card.locator("[data-review-refresh]")).toBeVisible();
    await setCheckout(false);
    await expect(retained).toHaveAttribute("open", "");
    await expect(compare).toHaveAttribute("href", new RegExp("review=" + review));
    await expect(card.locator("[data-review-worktree]")).toHaveCount(0);
    await expect(card.locator("[data-review-refresh]")).toBeHidden();
    assert(await card.evaluate(node => node === window.retainedCard), "a refresh move replaced the mounted card");
    const stateReads = requests.filter(url => url.pathname.endsWith("/repository-states")).length;
    await page.evaluate(async () => {
      document.dispatchEvent(new CustomEvent("session-section-change", {detail: "repositories"}));
      await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    });
    assert.equal(requests.filter(url => url.pathname.endsWith("/repository-states")).length, stateReads,
      "the returned retained card was polled");
    await expect(panel.locator(".section-heading span")).toHaveText("1");
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
