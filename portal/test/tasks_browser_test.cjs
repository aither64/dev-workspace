"use strict";

// Run with the portal Playwright check environment. The HTTP tests own
// admission and persistence. Here the actual dialog drives the request bodies.
const {chromium} = require("@playwright/test");
const fs = require("node:fs");
const path = require("node:path");
const assert = require("node:assert/strict");
const web = path.resolve(__dirname, "../internal/web");
const read = file => fs.readFileSync(path.join(web, file), "utf8");

(async () => {
  const browser = await chromium.launch(process.env.CHROMIUM ? {executablePath: process.env.CHROMIUM} : {channel: "chromium"});
  try {
    const page = await browser.newPage({viewport: {width: 390, height: 900}});
    page.setDefaultTimeout(5000);
    page.on("pageerror", error => { throw error; });
    const panel = read("templates/tasks.html").split('{{define "tasks-panel"}}')[1].split("{{end}}")[0];
    await page.setContent('<body data-session="sample">' + panel + "</body>");
    await page.addStyleTag({content: read("static/style.css") + read("static/tasks.css")});
    await page.evaluate(() => {
      const items = [];
      window.calls = [];
      window.fetch = async (path, options) => {
        let response = {owners: ["lead", "worker"], items, scope: "scope", readOnly: false, notifyVia: "send"};
        if (options.body) {
          const body = JSON.parse(options.body);
          window.calls.push({body, scope: options.headers["X-Task-Scope"]});
          const saved = {...body, id: 1, version: 1 + (body.version || 0)};
          if (body.action === "send") saved.delivery = "sent";
          items[0] = saved;
        }
        return JSON.parse(JSON.stringify(response));
      };
    });
    await page.addScriptTag({content: read("static/tasks.js")});
    await page.evaluate(() => {
      window.mountSessionTasks(window.fetch);
      document.getElementById("tasks").classList.add("active");
      document.dispatchEvent(new CustomEvent("session-section-change", {detail: "tasks"}));
    });
    await page.locator("#tasks-new").click();
    await page.locator('[name="title"]').fill("<strong>Handle the bug</strong>");
    await page.locator('[name="priority"]').selectOption("high");
    await page.locator('[name="owner"]').selectOption("worker");
    assert.equal(await page.locator('button[value="send"]').isVisible(), false);
    await page.locator('[name="title"]').press("Enter");
    const row = page.locator("#tasks-list button");
    await row.waitFor();
    assert.match(await row.textContent(), /<strong>Handle the bug<\/strong>.*High priority/);
    await page.locator("#tasks-priority").selectOption("low");
    assert.equal(await row.count(), 0);
    await page.locator("#tasks-priority").selectOption("high");
    await row.click();
    await page.locator('button[value="send"]').click();
    await page.getByText("Assignment sent.").waitFor();
    const calls = await page.evaluate(() => window.calls);
    assert.deepEqual(calls.map(c => c.body.action), ["create", "send"]);
    assert.ok(calls.every(c => c.scope === "scope" && c.body.owner === "worker" && c.body.priority === "high"));
    assert.equal(calls[1].body.version, 1);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    if (process.argv[2]) {
      const managed = await browser.newPage({ignoreHTTPSErrors: true});
      managed.setDefaultTimeout(7500);
      managed.on("pageerror", error => { throw error; });
      const url = process.argv[2] + "/" + process.argv[3] + "/";
      await managed.goto(url + "?tab=tasks");
      await managed.locator("#tasks-new").click();
      await managed.locator('#task-form [name="title"]').fill("Managed task");
      await managed.locator('#task-form button[value="save"]').click();
      await managed.locator("#tasks-list button").click();
      await managed.route("**/tasks", route => route.fulfill({status: 404,
        json: {code: "conversation_scope_retired", error: "Session navigation is unavailable."}}));
      await managed.locator('#task-form button[value="save"]').click();
      await managed.locator("#task-detail").waitFor({state: "hidden"});
      assert.equal(await managed.locator("#tasks-list button").count(), 0);
      assert.equal(await managed.locator('#task-form [name="title"]').inputValue(), "");
    }
  } finally { await browser.close(); }
})().catch(err => { console.error(err); process.exitCode = 1; });
