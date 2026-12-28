"use strict";

// Run with the portal Playwright check environment. The HTTP tests own
// admission and persistence. Here the task page drives the request bodies.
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
    await page.route("https://example.test/**", route => route.fulfill({contentType: "text/html",
      body: '<body data-session="sample">' + panel + "</body>"}));
    await page.goto("https://example.test/sample/?tab=tasks");
    await page.addStyleTag({content: read("static/style.css") + read("static/tasks.css")});
    await page.evaluate(() => {
      const items = window.items = [];
      window.reads = [];
      const later = window.setTimeout;
      window.setTimeout = (fn, delay, ...args) => {
        if (delay !== 19577) return later(fn, delay, ...args);
        window.tick = fn;
        return later(fn, delay);
      };
      window.calls = [];
      window.fetch = async (path, options) => {
        let response = {owners: ["lead", "worker"], items, scope: "scope", readOnly: false, notifyVia: "send"};
        if (!options.body) window.reads.push(path);
        if (path.endsWith("?count=1")) return {known: true, value: 7};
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
      const onSection = () => document.dispatchEvent(new CustomEvent("session-section-change", {detail: "tasks"}));
      window.addEventListener("popstate", onSection);
      window.tasks = window.mountSessionTasks((...args) => window.fetch(...args),
        (_, section, name, snapshot) => { window.count = snapshot?.value; }, {detailsDeadlineMs: 10000, detailsMs: 19577, warningMs: 30000});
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
    const row = page.locator("#tasks-list a");
    await row.waitFor();
    assert.match(await row.textContent(), /<strong>Handle the bug<\/strong>/);
    assert.equal(await row.locator(".task-priority").textContent(), "High");
    assert.deepEqual(await page.locator("#tasks-priority option").allTextContents(),
      ["All priorities", "Highest", "High", "Normal", "Low", "Lowest"]);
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
    assert.equal(await page.locator("#tasks-refresh, dialog").count(), 0);
    await row.hover();
    assert.equal(await row.evaluate(el => getComputedStyle(el.parentElement).backgroundColor), "rgb(23, 30, 41)");
    await page.evaluate(async () => {
      const row = document.querySelector(".task-row");
      window.reads = [];
      await window.tick();
      window.sameNode = row === document.querySelector(".task-row");
      window.items[0].title = "Updated";
      await window.tick();
    });
    assert.equal(await page.evaluate(() => window.sameNode), true);
    assert.deepEqual(await page.evaluate(() => window.reads), Array(2).fill("/api/sessions/sample/tasks"));
    assert.match(await row.textContent(), /Updated/);
    assert.deepEqual(await page.evaluate(async () => {
      const row = document.querySelector(".task-row"), result = document.getElementById("tasks-result");
      const fetch = window.fetch, now = Date.now;
      let clock = now();
      Date.now = () => clock;
      const states = [];
      const poll = async failure => {
        window.fetch = failure ? async () => { throw failure; } : fetch;
        await window.tick();
        states.push([result.hidden, window.count, row === document.querySelector(".task-row")]);
        clock += 16000;
      };
      await poll(new DOMException("timeout", "TimeoutError"));
      await poll(new TypeError("disconnected"));
      await poll();
      const busy = Object.assign(new Error("Busy"), {status: 503});
      await poll(busy);
      await poll(busy);
      await poll(busy);
      await poll();
      await poll(Object.assign(new Error("Access denied"), {status: 403}));
      await poll();
      Date.now = now;
      return states;
    }), [
      [true, 1, true], [true, 1, true], [true, 1, true],
      [true, 1, true], [true, 1, true], [false, undefined, true], [true, 1, true],
      [false, undefined, true], [true, 1, true],
    ]);
    await row.click();
    await page.locator("#task-form").waitFor();
    assert.equal(new URL(page.url()).hash, "#tasks/tree/1");
    assert.equal(await page.locator("#task-board").isVisible(), false);
    await page.locator('[name="note"]').fill("Unsaved work");
    await page.evaluate(async () => {
      window.reads = [];
      document.dispatchEvent(new Event("visibilitychange"));
      await window.tick();
    });
    assert.deepEqual(await page.evaluate(() => window.reads), []);
    assert.equal(await page.locator('[name="note"]').inputValue(), "Unsaved work");
    await page.goBack();
    await row.waitFor();
    assert.equal(await page.locator("#tasks-search").inputValue(), "DEV-" + 1);
    await page.goForward();
    await page.locator("#task-form").waitFor();
    await page.locator("#task-back").click();
    await row.waitFor();
    await page.evaluate(async () => {
      window.reads = [];
      document.getElementById("tasks").classList.remove("active");
      document.dispatchEvent(new CustomEvent("session-section-change", {detail: "team"}));
    });
    assert.deepEqual(await page.evaluate(() => window.reads), ["/api/sessions/sample/tasks?count=1"]);
    await page.evaluate(async () => {
      const fetch = window.fetch;
      window.fetch = async () => { throw new TypeError("disconnected"); };
      await window.tick();
      window.fetch = fetch;
    });
    assert.equal(await page.evaluate(() => window.count), 7);
    await page.evaluate(() => {
      document.getElementById("tasks").classList.add("active");
      document.dispatchEvent(new CustomEvent("session-section-change", {detail: "tasks"}));
    });
    // Retired scope must invalidate even a response past the transport's abort.
    for (const detail of [false, true]) {
      await page.evaluate(async detail => {
        const fetch = window.fetch;
        let release;
        const gate = new Promise(resolve => { release = resolve; });
        window.fetch = async (...args) => {
          const data = await fetch(...args);
          await gate;
          return data;
        };
        if (detail) document.querySelector(".task-row").click();
        else window.tick();
        window.tasks.clear();
        release();
        await new Promise(resolve => setTimeout(resolve, 0));
        window.fetch = fetch;
      }, detail);
      assert.equal(await row.count(), 0);
      assert.equal(await page.locator("#task-detail").isVisible(), false);
      assert.equal(await page.locator("#tasks-result").textContent(), "");
      assert.equal(await page.evaluate(() => window.count), undefined);
      if (!detail) {
        await page.evaluate(() => document.dispatchEvent(new CustomEvent("session-section-change", {detail: "tasks"})));
        await row.waitFor();
      }
    }
    // A tracking-only session can acquire a conversation between polls.
    await page.evaluate(() => {
      history.replaceState(null, "", "?tab=tasks");
      document.dispatchEvent(new CustomEvent("session-section-change"));
    });
    await row.waitFor();
    await page.evaluate(async () => {
      window.reads = [];
      window.fetch = async path => {
        window.reads.push(path);
        throw Object.assign(new Error("Session identity changed. Reload the session."), {code: "task_scope_changed"});
      };
      await window.tick();
      document.dispatchEvent(new Event("visibilitychange"));
      await window.tick();
    });
    assert.equal(await row.count(), 0);
    assert.equal(await page.locator("#tasks-new").isVisible(), false);
    assert.match(await page.locator("#tasks-result").textContent(), /Reload the session/);
    assert.deepEqual(await page.evaluate(() => window.reads), ["/api/sessions/sample/tasks"]);
    if (process.argv[2]) {
      const tracking = await browser.newPage({ignoreHTTPSErrors: true});
      const errors = [];
      tracking.on("pageerror", error => errors.push(error.message));
      await tracking.goto(process.argv[2] + "/tracking-only/?tab=tasks");
      await tracking.locator("#tasks-new").waitFor();
      assert.equal(await tracking.locator("#transcript").count(), 0);
      await tracking.reload();
      await tracking.locator("#tasks-new").waitFor();
      assert.deepEqual(errors, []);
      await tracking.close();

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
      await managed.locator("#tasks-list a").nth(1).waitFor();
      await managed.getByText("Tasks (1)", {exact: true}).waitFor();
      await managed.locator("#tasks-priority-order").click();
      assert.match(await managed.locator("#tasks-list a").first().textContent(), /Check layout/);
      await managed.locator("#tasks-tree").click();
      const child = managed.locator("#tasks-list ul ul a");
      await child.waitFor();
      assert.match(await child.textContent(), /Waiting on a screen recording/);
      assert.match(await managed.locator("#tasks-list a").first().textContent(), /0\/1 subtasks/);
      await managed.locator("#tasks-new").click();
      await managed.locator('#task-form [name="kind"]').selectOption("milestone");
      await managed.locator('#task-form [name="title"]').fill("Another milestone");
      await managed.locator('#task-form button[value="save"]').click();
      await managed.locator("#tasks-list a").nth(2).waitFor();
      const collapse = managed.locator("#tasks-list [aria-expanded]");
      await collapse.click();
      assert.equal(await child.isVisible(), false);
      await collapse.click();
      await managed.locator("#tasks-milestones").click();
      await managed.locator(".task-overview").getByText("Another milestone").click();
      await managed.locator("#task-form").waitFor();
      await managed.reload();
      await managed.locator("#task-form").waitFor();
      assert.equal(await managed.locator('#task-form [name="title"]').inputValue(), "Another milestone");
      await managed.locator("#task-back").click();
      await managed.locator(".task-overview").waitFor();
      await managed.locator("#tasks-new").click();
      const editor = managed.locator("#task-form");
      await editor.locator('[name="title"]').fill("Child milestone");
      await editor.getByLabel("Parent milestone").selectOption("3");
      await editor.locator('[name="priority"]').selectOption("lowest");
      await editor.locator('[value="save"]').click();
      const nested = managed.locator("#tasks-list ul ul .task-overview");
      await nested.waitFor();
      assert.equal(await nested.locator(".task-priority").textContent(), "Lowest");
      await managed.locator("#tasks-new").click();
      assert.deepEqual(await editor.getByLabel("Parent milestone").locator("option").evaluateAll(rows => rows.map(o => o.value)), ["0","3"]);
      await editor.locator('[name="kind"]').selectOption("task");
      await editor.locator('[name="title"]').fill("Child work");
      await editor.locator('[name="milestone"]').selectOption("4");
      await editor.locator('[name="kind"]').selectOption("feature");
      assert.equal(await editor.locator('[name="milestone"]').inputValue(), "4");
      await editor.locator('[name="priority"]').selectOption("highest");
      await editor.locator('[name="status"]').selectOption("blocked");
      await editor.locator('[value="save"]').click();
      const root = managed.locator(".task-overview").filter({hasText: "Another milestone"});
      await root.getByText("0 of 1 done · 1 blocked").waitFor();
      await nested.getByText("0 of 1 done · 1 blocked").waitFor();
      await managed.getByText("Tasks (2)", {exact: true}).waitFor();
      await root.locator("a").click();
      await editor.waitFor();
      assert.ok(await editor.getByLabel("Parent milestone").isDisabled());
      await managed.locator("#task-back").click();
      await root.getByRole("button", {name: "View tasks"}).click();
      assert.equal(await managed.locator("#tasks-milestone").inputValue(), "3");
      assert.equal(await managed.locator("#tasks-list ul ul ul a .task-priority").textContent(), "Highest");
      assert.equal(await managed.locator("#tasks-list a").count(), 3);
      await managed.locator("#tasks-milestone").selectOption("4");
      assert.equal(await managed.locator("#tasks-list a").count(), 2);
      await managed.locator("#tasks-milestone").selectOption("");
      await managed.locator("#tasks-label").selectOption("mobile");
      const only = managed.locator("#tasks-list a");
      assert.equal(await only.count(), 1);
      await only.click();
      await managed.locator("#task-form").waitFor();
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
      assert.equal(await managed.locator("#task-form").isVisible(), false);
      await managed.locator("#task-back").click();
      await only.click();
      await managed.locator("#task-form").waitFor();
      await managed.route("**/tasks", route => route.fulfill({status: 404,
        json: {code: "conversation_scope_retired", error: "Session navigation is unavailable."}}));
      await managed.locator('#task-form button[value="save"]').click();
      await managed.locator("#task-detail").waitFor({state: "hidden"});
      assert.equal(await managed.locator("#tasks-list a").count(), 0);
      assert.equal(await managed.locator('#task-form [name="title"]').inputValue(), "");
    }
  } finally { await browser.close(); }
})().catch(err => { console.error(err); process.exitCode = 1; });
