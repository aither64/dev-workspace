"use strict";

const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");
const [origin, slug, mode] = process.argv.slice(2);
const landing = `${origin}/${slug}/`;
const memberPath = `${origin}/api/sessions/${slug}/team-thread?member=implementer0`;

async function main() {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    if (mode === "update") return await checkWorkerUpdate(page);
    const member = mode === "member";
    let staleMemberScope, memberUnavailable = false, memberRows = 35, holdMemberNewest = false;
    const releaseOlder = Promise.withResolvers();
    const releaseNewest = Promise.withResolvers();
    const seenMemberScopes = [];
    if (member) {
      await page.route(url => url.href.startsWith(memberPath), async route => {
        const scope = route.request().headers()["x-workspace-conversation-scope"];
        if (new URL(route.request().url()).searchParams.has("cursor")) {
          await releaseOlder.promise;
          await route.fulfill({json: {member: "implementer0", transcript: {threadId: scope,
            status: "unknown", entries: [{itemId: "late", kind: "agentMessage", text: "Late retired history"}],
            hasOlder: false, olderCursor: null}}}).catch(() => {});
          return;
        }
        seenMemberScopes.push(scope);
        if (memberUnavailable) return route.fulfill({status: 503, json: {}});
        if (scope === staleMemberScope) return route.fulfill({status: 404, json: {}});
        if (holdMemberNewest) await releaseNewest.promise;
        const entries = Array.from({length: memberRows}, (_, index) => ({
          itemId: `fixture-${index}`, kind: "agentMessage", text: `Selected member row ${index}`,
        }));
        return route.fulfill({json: {member: "implementer0", transcript: {threadId: scope,
          status: "unknown", entries, hasOlder: true, olderCursor: "fixture-older"}}});
      });
    }

    await page.clock.install();
    const target = member ? `${landing}?member=implementer0#codex` : `${landing}#codex`;
    assert.equal((await page.goto(target)).status(), 200);
    await expect(page.locator("#transcript .message").first()).toBeVisible();
    const initialScope = await page.locator("body").getAttribute("data-conversation-scope");
    const bindings = page.locator('meta[name="protected-conversation-binding"]');
    const owner = await bindings.getAttribute("content");
    assert.match(owner, /^[a-f0-9]{64}$/);
    await page.evaluate(() => { window.fixtureOriginalDocument = true; });

    const connectionMessage = page.locator("#conversation-connection span").first();
    const connectionNotice = page.locator("#conversation-connection");
    const draft = page.locator("#message-form textarea");
    const picker = page.locator("#codex-member");
    const transcript = page.locator("#transcript");
    const readPosition = () => transcript.evaluate(node => node.scrollTop);
    const readAnchor = () => transcript.evaluate(node => {
      const top = node.getBoundingClientRect().top;
      const row = [...node.querySelectorAll("[data-transcript-entry-key]")]
        .find(entry => entry.getBoundingClientRect().bottom > top);
      return {key: row?.dataset.transcriptEntryKey, offset: row?.getBoundingClientRect().top - top};
    });
    const scrollEarlier = async () => {
      await transcript.hover();
      await page.mouse.wheel(0, 180 - await readPosition());
      await expect.poll(readPosition).toBe(180);
    };
    if (member) {
      await expect(picker).toHaveValue("implementer0");
      await scrollEarlier();
      memberUnavailable = true;
      const failedPage = page.waitForResponse(response => response.url().startsWith(memberPath) && response.status() === 503, {timeout: 7000});
      await page.clock.runFor(300);
      await page.evaluate(() => dispatchEvent(new Event("online")));
      await page.clock.runFor(300);
      await failedPage;
      await expect(page.locator("#transcript-entries")).toHaveJSProperty("inert", true);
      await expect(connectionNotice).toBeHidden();
      await page.locator('[data-session-tab="files"]').click();
      await page.locator('[data-session-tab="codex"]').click();
      await expect(page.locator("#transcript")).toContainText("Selected member row 0");
      assert.equal(await page.locator("#transcript").evaluate(node => node.scrollTop), 180);
      memberUnavailable = false;
      memberRows++;
      await page.clock.runFor(300);
      await page.evaluate(() => dispatchEvent(new Event("online")));
      await page.clock.runFor(300);
      await expect(page.locator("#transcript")).toContainText("Selected member row 35");
      await expect(page.locator("#transcript-entries")).toHaveJSProperty("inert", false);
      const olderStarted = page.waitForRequest(request => request.url().startsWith(memberPath) &&
        new URL(request.url()).searchParams.has("cursor"), {timeout: 7000});
      await page.getByRole("button", {name: "Load older"}).click();
      await olderStarted;
      await scrollEarlier();
      staleMemberScope = seenMemberScopes.at(-1);
    } else {
      await draft.fill("Unsent draft across portal restart");
      const upload = page.getByRole("button", {name: "Add attachments"});
      await expect(upload).toBeEnabled();
      await page.locator("#message-form input[type=file]").setInputFiles({
        name: "unsent.txt", mimeType: "text/plain", buffer: Buffer.from("disposable fixture"),
      });
      await expect(page.getByRole("button", {name: "Remove unsent.txt"})).toBeEnabled();
      await expect(page.locator("#message-uploads")).toContainText("Ready");
      await page.locator('[data-session-tab="files"]').click();
      await expect(page.locator('[data-session-tab="files"]')).toHaveAttribute("aria-selected", "true");
      await page.evaluate(() => {
        const save = Storage.prototype.setItem;
        Storage.prototype.setItem = function(key, value) {
          if (this === sessionStorage) throw new Error("Fixture session storage unavailable");
          return save.call(this, key, value);
        };
      });
    }

    const rebinds = [], writes = [];
    page.on("request", request => {
      const url = new URL(request.url());
      if (url.pathname === `/${slug}/`) rebinds.push({method: request.method(), query: url.search});
      if (request.method() !== "GET") writes.push(url.pathname);
    });
    const oldURL = page.url();
    const landingStarted = page.waitForRequest(request => new URL(request.url()).pathname === `/${slug}/`, {timeout: 7000});
    const releaseLanding = Promise.withResolvers();
    await page.route(url => url.pathname === `/${slug}/`, async route => {
      await releaseLanding.promise;
      await route.continue().catch(() => {});
    }, {times: 1});
    const setHidden = hidden => page.evaluate(hidden => {
      Object.defineProperty(document, "hidden", {configurable: true, value: hidden});
      document.dispatchEvent(new Event("visibilitychange"));
    }, hidden);
    if (member) await setHidden(true);
    assert.equal((await page.request.post(origin + "/fixture/restart")).status(), 204);
    if (member) {
      const hiddenReads = seenMemberScopes.length;
      await page.clock.fastForward(120_000);
      assert.equal(seenMemberScopes.length, hiddenReads);
      holdMemberNewest = true;
      await setHidden(false);
    } else await page.clock.fastForward(61_000);
    await landingStarted;
    await expect(page.locator("#transcript .message").first()).toBeAttached();
    await expect(page.locator("#transcript-entries")).toHaveJSProperty("inert", true);
    await expect(connectionNotice).toBeHidden();
    if (member) assert.equal(await page.locator("#transcript").evaluate(node => node.scrollTop), 180);
    releaseLanding.resolve();
    await expect(page.locator("body")).not.toHaveAttribute("data-conversation-scope", initialScope);
    await expect(page).toHaveURL(oldURL);
    assert.equal(await page.evaluate(() => window.fixtureOriginalDocument), true);
    assert.equal(await bindings.getAttribute("content"), owner);
    assert.equal(await bindings.getAttribute("data-scope"), await page.locator("body").getAttribute("data-conversation-scope"));
    assert.deepEqual(rebinds, [{method: "GET", query: member ? "?member=implementer0" : ""}]);
    if (member) {
      await expect(picker).toHaveValue("implementer0");
      await expect(page.locator("#transcript")).toContainText("Selected member row 0");
      const newMemberScope = await picker.locator('option[value="implementer0"]').getAttribute("data-member-scope");
      assert.notEqual(newMemberScope, staleMemberScope);
      let heldAnchor;
      try {
        await expect.poll(() => seenMemberScopes.at(-1)).toBe(newMemberScope);
        releaseOlder.resolve();
        await expect(transcript).not.toContainText("Late retired history");
        await expect(page.locator("#transcript-entries")).toHaveJSProperty("inert", true);
        await expect(connectionNotice).toBeHidden();
        assert.equal(await readPosition(), 180);
        await expect(page.getByRole("button", {name: "Load older"})).toBeDisabled();
        const earlierAnchor = await readAnchor();
        await transcript.hover();
        await page.mouse.wheel(0, 170);
        await expect.poll(async () => (await readAnchor()).key).not.toBe(earlierAnchor.key);
        heldAnchor = await readAnchor();
        assert.ok(heldAnchor.key);
      } finally {
        holdMemberNewest = false;
        releaseNewest.resolve();
      }
      await expect(page.locator("#transcript-entries")).toHaveJSProperty("inert", false);
      await expect.poll(async () => (await readAnchor()).key).toBe(heldAnchor.key);
      await expect.poll(async () => Math.abs((await readAnchor()).offset - heldAnchor.offset)).toBeLessThanOrEqual(2);
      await expect(page.locator("#transcript")).not.toContainText("Late retired history");
      staleMemberScope = newMemberScope;
    } else {
      await expect(page.locator('[data-session-tab="files"]')).toHaveAttribute("aria-selected", "true");
      await page.locator('[data-session-tab="codex"]').click();
      await expect(draft).toHaveValue("Unsent draft across portal restart");
      await expect(page.locator("#message-uploads")).toContainText("Ready");
    }
    assert.deepEqual(writes, [], "automatic recovery must not issue, look up or reupload");

    const recoveredScope = await page.locator("body").getAttribute("data-conversation-scope");
    if (member) {
      // A replacement owner with the same URL and member cannot reuse the view.
      await page.route(url => url.pathname === `/${slug}/`, async route => {
        const response = await route.fetch();
        const html = (await response.text()).replace(owner, "f".repeat(64));
        await route.fulfill({response, body: html});
      }, {times: 1});
    }
    assert.equal((await page.request.post(origin + (member ? "/fixture/restart" : "/fixture/deny"))).status(), 204);
    await page.clock.fastForward(61_000);
    await expect(connectionMessage).toHaveText("Couldn’t load the conversation.");
    await expect(page.locator("body")).toHaveAttribute("data-conversation-scope", recoveredScope);
    await expect(page.locator("#transcript .message")).toHaveCount(0);
    if (!member) await expect(draft).toHaveValue("Unsent draft across portal restart");
    assert.deepEqual(rebinds, Array(2).fill({method: "GET", query: member ? "?member=implementer0" : ""}));
    assert.deepEqual(writes, []);
  } finally {
    await browser.close();
  }
}

async function checkWorkerUpdate(page) {
  const session = "3".repeat(64), next = "4".repeat(64);
  let navigations = 0, reads = 0, writes = 0, changedSession = false;
  page.on("request", r => { if (r.method() !== "GET") writes++; });
  await page.route(landing, async route => {
    const navigation = route.request().isNavigationRequest();
    if (navigation) navigations++;
    else if (++reads === 1) return route.fulfill({status: 409});
    const response = await route.fetch();
    const target = changedSession ? "5".repeat(64) : session;
    const owner = changedSession ? "6".repeat(64) : next;
    let html = (await response.text())
      .replace(/data-lifecycle-target-id="[^"]*"/, 'data-protected-lifecycle data-lifecycle-target-id="' + target + '"')
      .replace(/ data-session-target="[^"]*"/, "")
      .replace('name="protected-conversation-binding"', 'name="protected-conversation-binding" data-session-target="' + target + '"');
    if (reads) html = html.replace(/(name="protected-conversation-binding"[^>]* content=")[a-f0-9]+/, "$1" + owner);
    await route.fulfill({response, body: html});
  });
  const draft = page.locator("#message-form textarea");
  const rows = page.locator("#transcript .message").first();
  const hide = hidden => page.evaluate(hidden => {
    Object.defineProperty(document, "hidden", {configurable: true, value: hidden});
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
  const restart = async () => {
    await hide(true);
    assert.equal((await page.request.post(origin + "/fixture/restart")).status(), 204);
    await hide(false);
  };
  await page.goto(landing);
  await expect(rows).toBeVisible();
  // Fits the editor but exceeds the send limit in UTF-8 bytes.
  const text = "ě".repeat(await draft.evaluate(input => input.maxLength));
  await draft.fill(text);
  await restart();
  await expect.poll(() => navigations, {timeout: 15000}).toBe(2);
  await expect(rows).toBeVisible();
  await expect(page.locator('meta[name="protected-conversation-binding"]')).toHaveAttribute("content", next);
  await expect(draft).toHaveValue(text);
  await expect(page.locator("#conversation-connection")).toBeHidden();
  assert.equal(reads, 2);
  changedSession = true;
  await restart();
  await expect(page.locator("#conversation-connection")).toContainText("Couldn’t load the conversation.");
  await expect(rows).toHaveCount(0);
  assert.equal(navigations, 2);
  assert.equal(writes, 0);
}

main().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
