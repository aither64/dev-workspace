"use strict";

const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");
const baseURL = process.argv[2];
const timestamp = "2026-01-15T12:00:00Z";
const item = (kind, itemId, text) => ({kind, itemId, text, timestamp, turnId: "long-turn", turnStatus: "completed"});
const tool = id => ({...item("commandExecution", id, "Synthetic command"), details: "Synthetic output\n".repeat(12)});
const entries = [item("userMessage", "initial", "Synthetic prompt")];
for (let index = 0; index < 1700; index++) {
  entries.push(tool(`tool-${index}`));
  if (index % 20 === 0) entries.push(item("agentMessage", `reply-${index}`, "Synthetic reply"));
}

(async () => {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 1536, height: 980}});
    await page.route("**/api/sessions/example/thread/page*", route =>
      route.fulfill({status: 501, json: {error: "Fixture uses the complete transcript", code: "transcript_paging_unavailable"}}));
    await page.route("**/api/sessions/example/thread", route => route.fulfill({json: {
      threadId: "thread-1", latestTurnId: "long-turn", status: "idle", collaborationMode: "default", entries,
    }}));
    await page.goto(`${baseURL}/example/`);
    const history = page.locator("#transcript");
    const rows = history.locator("#transcript-entries > .message");
    const select = filter => page.locator(`[data-transcript-filter="${filter}"]`).click();
    const verify = async filter => {
      const ids = entries.filter(entry => filter === "all" ||
        ((entry.kind === "commandExecution") === (filter === "activity"))).map(entry => entry.itemId);
      await expect(rows).toHaveCount(ids.length);
      const result = await history.evaluate((scroll, expected) => {
        scroll.scrollTop = scroll.scrollHeight;
        const entries = [...scroll.querySelectorAll("#transcript-entries > .message")];
        const boxes = entries.map(entry => entry.getBoundingClientRect());
        const viewport = scroll.getBoundingClientRect();
        return {
          ordered: entries.every((entry, index) => JSON.parse(entry.dataset.transcriptEntryKey)[1] === expected[index]),
          firstOverlap: boxes.findIndex((box, index) => index > 0 && box.top < boxes[index - 1].bottom - .5),
          tailVisible: boxes.at(-1).top < viewport.bottom && boxes.at(-1).bottom <= viewport.bottom + 1,
          scrollable: scroll.scrollHeight > scroll.clientHeight,
        };
      }, ids);
      assert.deepEqual(result, {ordered: true, firstOverlap: -1, tailVisible: true, scrollable: true}, filter);
    };
    await verify("messages");
    await select("all");
    await verify("all");
    const detail = history.locator('[data-transcript-entry-key*="tool-1699"] details');
    await detail.locator("summary").click();
    await expect(detail).toHaveJSProperty("open", true);
    await verify("all");
    await detail.locator("summary").click();
    await expect(detail).toHaveJSProperty("open", false);
    await select("activity");
    await verify("activity");
    await select("messages");
    await verify("messages");
    await select("all");
    entries.push(tool("appended-tool"), item("agentMessage", "appended-reply", "Appended synthetic reply"));
    assert.equal((await page.request.post(`${baseURL}/fixture/refresh`)).status(), 204);
    await verify("all");
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
