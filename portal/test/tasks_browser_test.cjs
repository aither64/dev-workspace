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
      window.tasks = window.mountSessionTasks((...args) => window.fetch(...args));
      document.getElementById("tasks").classList.add("active");
      document.dispatchEvent(new CustomEvent("session-section-change", {detail: "tasks"}));
    });
    await page.locator("#tasks-new").click();
    await page.locator('[name="title"]').fill("<strong>Handle the bug</strong>");
    await page.locator('[name="priority"]').selectOption("high");
    await page.locator('[name="labels"]').fill("ui, needs review");
    await page.locator('[name="depends"]').fill("DEV-" + 2 + ", 3");
    await page.locator('[name="owner"]').selectOption("worker");
    assert.equal(await page.locator('button[value="send"]').isVisible(), false);
    await page.locator('[name="title"]').press("Enter");
    const row = page.locator("#tasks-list button");
    await row.waitFor();
    assert.match(await row.textContent(), /<strong>Handle the bug<\/strong>.*High priority/);
    assert.match(await row.textContent(), /needs review/);
    await page.locator("#tasks-label").selectOption("ui");
    await page.locator("#tasks-search").fill("DEV-" + 1);
    assert.equal(await row.count(), 1);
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
    assert.deepEqual(calls[1].body.labels, ["ui", "needs review"]);
    assert.deepEqual(calls[1].body.depends, [2, 3]);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    // Clearing protected navigation must invalidate a completed fetch even
    // when the transport could no longer cancel its response.
    for (const selector of ["#tasks-list button", "#tasks-refresh"]) {
      await page.evaluate(async selector => {
        const fetch = window.fetch;
        let release;
        const gate = new Promise(resolve => { release = resolve; });
        window.fetch = async (...args) => {
          const data = await fetch(...args);
          await gate;
          return data;
        };
        document.querySelector(selector).click();
        window.tasks.clear();
        release();
        await new Promise(resolve => setTimeout(resolve, 0));
        window.fetch = fetch;
      }, selector);
      assert.equal(await row.count(), 0);
      assert.equal(await page.locator("#task-detail").isVisible(), false);
      assert.equal(await page.locator("#tasks-result").textContent(), "");
      await page.locator("#tasks-refresh").click();
      await row.waitFor();
    }
    if (process.argv[2]) {
      const managed = await browser.newPage({ignoreHTTPSErrors: true});
      managed.setDefaultTimeout(7500);
      managed.on("pageerror", error => { throw error; });
      const url = process.argv[2] + "/" + process.argv[3] + "/";
      await managed.goto(url + "?tab=tasks");
      await managed.locator("#tasks-new").click();
      await managed.locator('#task-form [name="title"]').fill("Managed task");
      await managed.locator('#task-form [name="status"]').selectOption("done");
      await managed.locator('#task-form button[value="save"]').click();
      await managed.locator("#tasks-new").click();
      await managed.locator('#task-form [name="title"]').fill("Check layout");
      await managed.locator('#task-form [name="parent"]').selectOption("1");
      assert.ok(await managed.locator('#task-form [name="milestone"]').isDisabled());
      await managed.locator('#task-form [name="labels"]').fill("Mobile, mobile, Review");
      await managed.locator('#task-form [name="priority"]').selectOption("high");
      await managed.locator('#task-form [name="note"]').fill("Waiting on a screen recording");
      await managed.locator('#task-form button[value="save"]').click();
      await managed.locator("#tasks-list button").nth(1).waitFor();
      assert.match(await managed.locator("#tasks-list button").first().textContent(), /Check layout/);
      await managed.locator("#tasks-view").selectOption("group");
      const child = managed.locator("#tasks-list .subtask");
      await child.waitFor();
      assert.match(await child.textContent(), /Waiting on a screen recording/);
      assert.match(await managed.locator("#tasks-list button").first().textContent(), /0 of 1 subtask done/);
      await managed.locator("#tasks-new").click();
      await managed.locator('#task-form [name="kind"]').selectOption("milestone");
      await managed.locator('#task-form [name="title"]').fill("Another milestone");
      await managed.locator('#task-form button[value="save"]').click();
      await managed.locator("#tasks-list button").nth(2).waitFor();
      await managed.locator("#tasks-label").selectOption("mobile");
      const only = managed.locator("#tasks-list button");
      assert.equal(await only.count(), 1);
      await only.click();
      await managed.locator("#task-detail").waitFor();
      assert.equal(await managed.locator('#task-form [name="labels"]').inputValue(), "mobile, review");
      assert.equal(await managed.locator('#task-form [name="parent"]').inputValue(), "1");
      await managed.locator('#task-form [name="status"]').selectOption("blocked");
      await managed.locator('#task-form [name="note"]').fill("Needs approval");
      await managed.locator('#task-form button[value="save"]').click();
      await only.getByText("Needs approval", {exact: false}).waitFor();
      assert.match(await only.textContent(), /Blocked/);
      // A newer detail can refer to an existing milestone that the parent
      // did not belong to when this page last read the list.
      await managed.route("**/tasks?id=2", async route => {
        const response = await route.fetch();
        const json = await response.json();
        json.items[0].milestone = 3;
        await route.fulfill({response, json});
      }, {times: 1});
      await only.click();
      await managed.getByText("The parent or milestone changed.", {exact: false}).waitFor();
      assert.equal(await managed.locator("#task-detail").isVisible(), false);
      await only.click();
      await managed.locator("#task-detail").waitFor();
      await managed.route("**/tasks", route => route.fulfill({status: 404,
        json: {code: "conversation_scope_retired", error: "Session navigation is unavailable."}}));
      await managed.locator('#task-form button[value="save"]').click();
      await managed.locator("#task-detail").waitFor({state: "hidden"});
      assert.equal(await managed.locator("#tasks-list button").count(), 0);
      assert.equal(await managed.locator('#task-form [name="title"]').inputValue(), "");
    }
  } finally { await browser.close(); }
})().catch(err => { console.error(err); process.exitCode = 1; });
