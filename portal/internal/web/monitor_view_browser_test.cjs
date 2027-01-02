"use strict";
const assert = require("node:assert/strict");
const baseURL = process.argv[2];
const monitor = (id, extra = {}) => ({id, label: `Check ${id}`, createdAt: new Date().toISOString(),
  owner: {member: "lead", threadId: "thread-1"}, recipient: {member: "lead", threadId: "thread-1", current: true},
  executionOwner: "runtime-ci", source: {kind: "ci", provider: "github", repository: "example/project", runId: "123", runAttempt: 1,
    url: "https://github.com/example/project/actions/runs/123/attempts/1"},
  phase: "observing", effective: true, health: {state: "current", supported: true, observedAt: new Date().toISOString()},
  notification: {state: "none"}, ...extra});
(async () => {
  // Also exercise the exact count/URL consumer without a DOM.
  const {monitorSummary, monitorState, monitorSourceURL} = await import("./static/monitors.mjs");
  const target = {member: "lead", threadId: "thread-1"};
  assert.equal(monitorSummary([monitor("one")], target).monitoring, 1);
  assert.equal(monitorSummary([monitor("one")], {...target, threadId: "thread-2"}).monitoring, 0);
  assert.equal(monitorSummary([monitor("one", {recipient: {...target, current: false}})], target).monitoring, 0);
  assert.equal(monitorSummary([monitor("one")], target, true).monitoring, 0);
  for (const item of [monitor("one", {phase: "detached"}), monitor("one", {notification: {state: "canceled"}}),
    monitor("one", {health: {state: "unknown", supported: false}}), monitor("one", {health: {state: "stale", supported: true}})]) {
    assert.equal(monitorSummary([item], target).monitoring, 0);
  }
  for (const state of ["pending", "held", "submitting", "accepted", "canceled"]) {
    const summary = monitorSummary([monitor("one", {result: {outcome: "incomplete"}, notification: {state}})], target);
    assert.equal(summary.monitoring, 0); assert.equal(summary.ready, ["pending", "held", "submitting"].includes(state) ? 1 : 0);
  }
  assert.equal(monitorSummary([monitor("one", {result: {outcome: "failed"}, notification: {state: "pending"}})], target).monitoring, 0);
  assert.equal(monitorState(monitor("one", {result: {outcome: "failed"}})), "Failed");
  for (const value of ["javascript:alert(1)", "https://evil.test/example/project/actions/runs/123", "https://github.com/a/b/actions/runs/1?x=1"]) assert.equal(monitorSourceURL(value), null);
  if (!baseURL) { console.log("Monitor identity, count, terminal, health and URL contracts passed"); return; }
  const {chromium, firefox, expect} = require("@playwright/test");
  if (process.argv[3] === "pi") {
    for (const engine of [chromium, firefox]) {
      const browser = await engine.launch({headless: true, ...(engine === chromium ? {channel: "chromium"} : {})});
      try {
        for (const member of ["lead", "reviewer0"]) {
          const page = await browser.newPage({ignoreHTTPSErrors: true});
          const errors = [], reads = [];
          let hold = false, release, held = 0, settled = 0;
          page.on("pageerror", error => errors.push(error.message));
          await page.route("**/api/sessions/**", async route => {
            if (new URL(route.request().url()).pathname.endsWith("/monitors")) {
              const entry = {headers: route.request().headers(), method: route.request().method()}; reads.push(entry);
              // Forward the actual mounted request to the production admission
              // handler. The fixture supplies no browser authentication headers.
              const response = await route.fetch(), payload = await response.json();
              entry.availability = payload.availability;
              if (hold) {
                hold = false; held++;
                const target = await page.locator(`[data-team-settings="${member}"]`).evaluate(element => ({
                  member: element.dataset.teamSettings, threadId: element.closest("tr").dataset.monitorThread, current: true}));
                await new Promise(resolve => { release = resolve; });
                payload.items = [monitor("obsolete-pi-result", {recipient: target, result: {outcome: "passed"}, notification: {state: "pending"}})];
              }
              await route.fulfill({response, json: payload}).catch(() => {}); settled++;
              return;
            }
            if (route.request().url().includes("/details")) {
              const scope = route.request().headers()["x-workspace-conversation-scope"];
              return route.fulfill({json: {sessionBackend: "pi", conversationScope: scope, conversationInteractive: false, conversationHeld: false}});
            }
            return route.fulfill({json: {}});
          });
          await page.route("**/codex/conversations/**", route => route.fulfill({status: 503, json: {error: "Transcript unavailable in monitor fixture"}}));
          await page.goto(`${baseURL}/fixture/pi-monitors?member=${member}#monitors`);
          await expect.poll(() => reads.length).toBeGreaterThan(0);
          const selected = page.locator(`[data-team-settings="${member}"]`);
          const generation = await selected.getAttribute("data-generation");
          const scope = await page.locator("body").getAttribute("data-conversation-scope");
          const observation = await page.locator("body").getAttribute("data-session-observation");
          assert.equal(reads[0].headers["x-workspace-pi-generation"], generation, "mounted Pi request must include selected generation");
          assert.equal(reads[0].headers["x-workspace-conversation-scope"], scope);
          assert.equal(reads[0].headers["x-session-observation"], observation);
          await expect(page.locator("[data-monitor-status]")).toHaveText("No registered monitors.");
          const refresh = async ({pending = false} = {}) => {
            if (!pending) await expect.poll(() => settled).toBe(reads.length);
            const before = reads.length; await page.evaluate(() => dispatchEvent(new Event("focus")));
            await expect.poll(() => reads.length).toBeGreaterThan(before);
          };
          for (const wrong of ["", "f".repeat(64)]) {
            await selected.evaluate((element, value) => { element.dataset.generation = value; }, wrong);
            await refresh();
            await expect.poll(() => reads.at(-1).availability).toBe("unavailable");
            await expect(page.locator("[data-monitor-status]")).not.toContainText("unavailable");
          }
          await selected.evaluate((element, value) => { element.dataset.generation = value; }, generation);
          await refresh(); await expect.poll(() => reads.at(-1).availability).toBe("available");
          hold = true; await refresh(); await expect.poll(() => held).toBe(1);
          await selected.evaluate(element => { element.dataset.generation = "f".repeat(64); });
          await refresh({pending: true}); await expect.poll(() => reads.at(-1).availability).toBe("unavailable");
          const beforeRelease = settled; release(); await expect.poll(() => settled).toBeGreaterThan(beforeRelease);
          await expect(page.locator('[data-monitor-id="obsolete-pi-result"]')).toHaveCount(0);
          await selected.evaluate((element, value) => { element.dataset.generation = value; }, generation);
          await refresh(); await expect.poll(() => reads.at(-1).availability).toBe("available");
          hold = true; await refresh(); await expect.poll(() => held).toBe(2);
          await page.locator("body").evaluate(element => { element.dataset.conversationScope = `pi-workflow-v1:${"f".repeat(64)}`; });
          const beforeScopeChange = reads.length;
          await page.evaluate(() => dispatchEvent(new Event("focus")));
          const beforeScopeRelease = settled; release(); await expect.poll(() => settled).toBeGreaterThan(beforeScopeRelease);
          await expect(page.locator('[data-monitor-id="obsolete-pi-result"]')).toHaveCount(0);
          assert.equal(reads.length, beforeScopeChange, "invalid scope must not start another monitor read");
          assert(reads.every(read => read.method === "GET")); assert.deepEqual(errors, []);
          await page.close();
          console.log(`${engine.name()} ${member}: mounted Pi admission, generation refusal and late replies passed`);
        }
      } finally { await browser.close(); }
    }
    return;
  }
  for (const engine of [chromium, firefox]) {
    const browser = await engine.launch({headless: true, ...(engine === chromium ? {channel: "chromium"} : {})});
    try {
      const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 1280, height: 800}});
      await page.clock.install();
      const errors = [], writes = [];
      let items = [], availability = "unavailable", fail = false, wrongObservation = false, requests = 0, threadId = "thread-1";
      let hold = true, release = null, held = 0;
      const transcriptReads = [];
      page.on("pageerror", error => errors.push(error.message));
      await page.addInitScript(() => {
        window.monitorFixtureEvents = [];
        window.EventSource = class { constructor() { window.monitorFixtureEvents.push(this); queueMicrotask(() => this.onopen?.()); } addEventListener() {} close() {} };
      });
      await page.route("**/api/sessions/example/**", async route => {
        const operation = new URL(route.request().url()).pathname.split("/").at(-1);
        if (route.request().method() !== "GET") writes.push(operation);
        if (operation === "monitors") {
          requests++;
          assert.equal(route.request().headers()["x-session-observation"], "fixture-observation");
          const payload = {availability, observation: wrongObservation ? "another-session" : "fixture-observation", observedAt: new Date().toISOString(), items};
          if (hold) { hold = false; held++; await new Promise(resolve => { release = resolve; }); }
          if (fail) return route.fulfill({status: fail, json: {error: "Unsafe raw path must not be displayed"}}).catch(() => {});
          return route.fulfill({json: payload}).catch(() => {});
        }
        if (["thread", "page"].includes(operation)) {
          transcriptReads.push(threadId);
          return route.fulfill({json: {threadId, status: "idle", latestTurnId: "turn-1", hasOlder: false,
            collaborationMode: "default", model: "model-1", reasoningEffort: "medium", entries: []}});
        }
        if (operation === "activity") return route.fulfill({json: {threadId, currentState: "idle", currentTurnId: "turn-1", latestTurnStatus: "completed",
          observedAtMs: Date.now(), stateSinceMs: Date.now(), workingMs: 12000, waitingMs: 3000, coverageComplete: true}});
        if (operation === "team-stats") return route.fulfill({json: {members: ["lead", "implementer0"].map((address, index) => ({address, state: "ready", snapshot: {
          threadId: `thread-${index + 1}`, currentState: "idle", observedAtMs: Date.now(), coverageComplete: true}}))}});
        if (operation === "details") return route.fulfill({json: {readyMembers: [], observationIdentity: "fixture-observation"}});
        if (["pending", "queue"].includes(operation)) return route.fulfill({json: []});
        return route.fulfill({json: {}});
      });
      await page.route("**/api/collaboration-modes", route => route.fulfill({json: [{mode: "default", name: "Default"}]}));
      await page.goto(`${baseURL}/fixture/monitors#monitors`);
      const status = page.locator("[data-monitor-status]"), warning = page.locator("[data-monitor-warning]");
      await expect.poll(() => held).toBe(1);
      await expect(status).toHaveText("");
      await expect(status).toBeHidden();
      release();
      await expect(status).toBeHidden();
      await expect(warning).toBeHidden();
      held = 0; availability = "available";
      const initialUnavailable = requests;
      await page.evaluate(() => dispatchEvent(new Event("focus")));
      await expect.poll(() => requests).toBeGreaterThan(initialUnavailable);
      await expect(status).toHaveText("No registered monitors.");
      const refresh = async () => {
        const before = requests; await page.evaluate(() => dispatchEvent(new Event("focus")));
        await expect.poll(() => requests).toBeGreaterThan(before);
      };
      items = [monitor("one"), monitor("two", {source: {...monitor("two").source, runAttempt: 2}}),
        monitor("old", {recipient: {member: "lead", threadId: "old-thread", current: false}})];
      await refresh();
      await expect(page.locator('[data-monitor-current] tbody tr')).toHaveCount(3);
      await page.locator("#session-tab-codex").click();
      const conversation = page.locator("#codex-work [data-monitor-indicator]");
      await expect(conversation).toHaveText(" · Monitoring 2");
      await expect(page.locator("#codex-work-label")).toHaveText("Idle");
      await page.getByRole("tab", {name: /^Team \(/}).click();
      await expect(page.locator('[data-team-stats="lead"] [data-monitor-indicator]')).toHaveText(" · Monitoring 2");
      await expect(page.locator('[data-team-stats="implementer0"] [data-monitor-indicator]')).toBeHidden();
      await expect(page.locator('[data-team-stats="lead"] [data-team-metric="activity"]')).toHaveText("Idle");
      await page.locator('[data-team-stats="lead"] [data-monitor-indicator] a').click();
      await expect(page.locator("#resources")).toHaveClass(/active/);
      await expect(page.locator("#monitors")).toBeVisible();
      const summary = page.locator('[data-monitor-id="one"] summary');
      await summary.focus(); await page.keyboard.press("Enter");
      await expect(page.locator('[data-monitor-id="one"] details')).toHaveAttribute("open", "");
      await refresh(); await expect(summary).toBeFocused();
      await expect(page.locator('[data-monitor-id="one"] details')).toHaveAttribute("open", "");
      await expect(page.locator('[data-monitor-id="one"] a')).toHaveAttribute("rel", "noopener noreferrer");
      items = [monitor("one", {result: {outcome: "failed", conclusion: "failure"}, notification: {state: "held", reason: "Session stopped"}}),
        monitor("two", {phase: "terminal", result: {outcome: "passed"}, notification: {state: "accepted"}}),
        monitor("unknown", {executionOwner: "native", health: {state: "unknown", supported: false}, effective: false})];
      await refresh();
      await expect(page.locator('[data-monitor-current] tbody tr')).toHaveCount(2);
      await expect(page.locator('[data-monitor-id="one"]')).toContainText("Failed");
      await expect(page.locator('[data-monitor-id="one"]')).toContainText("Notification held");
      await expect(conversation).toHaveText(" · Result ready");
      await expect(conversation).not.toContainText("Monitoring");
      await expect(page.locator('[data-monitor-history]')).not.toHaveAttribute("open", "");
      await expect(page.locator('[data-monitor-history-label]')).toHaveText("Completed monitors (1)");
      // Acceptance moves the focused row to history without closing its details
      // or dropping keyboard focus when the DOM node changes table parents.
      const focusedLink = page.locator('[data-monitor-id="one"] a');
      await focusedLink.focus();
      items = items.map(item => item.id === "one" ? {...item, notification: {state: "accepted"}} : item);
      await refresh();
      await expect(page.locator('[data-monitor-history]')).toHaveAttribute("open", "");
      await expect(page.locator('[data-monitor-completed] [data-monitor-id="one"] a')).toBeFocused();
      await expect(page.locator('[data-monitor-id="one"] details')).toHaveAttribute("open", "");
      items = [monitor("<unsafe>", {label: "<img src=x onerror=alert(1)>", source: {kind: "local", url: "javascript:alert(1)"}})];
      await refresh();
      await expect(page.locator("[data-monitor-current] img")).toHaveCount(0);
      await expect(page.locator("[data-monitor-current] summary")).toHaveText("<img src=x onerror=alert(1)>");
      fail = 503; await refresh();
      await page.clock.runFor(31_000);
      await expect(warning).toBeVisible();
      await expect(conversation).toBeHidden();
      await expect(conversation).not.toContainText("Monitoring");
      await expect(page.locator("[data-monitor-current] tbody tr")).toHaveCount(1);
      assert(!(await page.locator("body").textContent()).includes("Unsafe raw path"));
      fail = false; wrongObservation = true; items = []; await refresh();
      await expect(page.locator("[data-monitor-current] tbody tr")).toHaveCount(1);
      wrongObservation = false; fail = 404; await refresh();
      await expect(status).toContainText("not supported");
      fail = false; items = [monitor("fresh")]; await refresh();
      await expect(conversation).toHaveText(" · Monitoring 1");
      hold = true; await refresh(); await expect.poll(() => held).toBe(1);
      await page.evaluate(() => dispatchEvent(new Event("pagehide")));
      const pausedRequests = requests;
      await page.clock.runFor(31_000);
      assert.equal(requests, pausedRequests, "paused page must not poll");
      await expect(conversation).toBeHidden();
      await expect(page.locator('[data-team-stats="lead"] [data-monitor-indicator]')).toBeHidden();
      items = []; release(); hold = true;
      await page.evaluate(() => dispatchEvent(new Event("pageshow")));
      await expect.poll(() => held).toBe(2);
      await expect(conversation).toBeHidden();
      await expect(warning).toBeHidden();
      release();
      await expect(status).toHaveText("No registered monitors.");
      await expect(conversation).toBeHidden();
      await page.evaluate(() => dispatchEvent(new Event("pagehide")));
      await expect(status).toContainText("Last updated");
      items = [monitor("done", {phase: "terminal", result: {outcome: "failed"}, notification: {state: "pending"}})];
      await page.evaluate(() => dispatchEvent(new Event("pageshow")));
      await expect(conversation).toHaveText(" · Result ready");
      await page.evaluate(() => dispatchEvent(new Event("pagehide")));
      await expect(status).toContainText("Last updated");
      await expect(conversation).toHaveText(" · Result ready");
      items = [];
      await page.evaluate(() => dispatchEvent(new Event("pageshow")));
      await expect(status).toHaveText("No registered monitors.");
      // Resource tabs keep the existing arrow-key and focus behavior.
      await page.locator("#resource-tab-services").focus(); await page.keyboard.press("ArrowRight");
      await expect(page.locator("#resource-tab-monitors")).toBeFocused();
      await expect(page.locator("#monitors")).toBeVisible();
      await page.setViewportSize({width: 390, height: 780});
      items = [monitor("mobile")]; await refresh();
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "monitor panel must fit mobile viewport");
      assert(await page.locator("[data-monitor-current]").evaluate(element => element.scrollWidth > element.clientWidth), "wide monitor table scrolls locally");
      // Changing the actual rendered conversation retires an older pending
      // monitor read, even when its transport eventually supplies a reply.
      hold = true; await refresh(); await expect.poll(() => held).toBe(3);
      threadId = "thread-2";
      items = [monitor("new-recipient", {recipient: {member: "lead", threadId, current: true}})];
      await page.locator("#session-tab-codex").click();
      await page.evaluate(() => { for (const source of window.monitorFixtureEvents) source.onmessage?.({data: "{}"}); });
      // A real HTTP reply may settle after a fake-clock advance. Keep advancing
      // through the sync's bounded debounce until the rendered selection retires
      // the old monitor read, rather than leaving its follow-up timer frozen.
      await expect.poll(async () => {
        await page.clock.runFor(250);
        return {threadRead: transcriptReads.includes("thread-2"), count: await page.locator('[data-monitor-id="new-recipient"]').count()};
      }).toEqual({threadRead: true, count: 1});
      release();
      await expect(page.locator('[data-monitor-id="mobile"]')).toHaveCount(0);
      await expect(conversation).toHaveText(" · Monitoring 1");
      await expect(page.locator('[data-team-stats="lead"] [data-monitor-indicator]')).toBeHidden();
      assert.deepEqual(writes, []); assert.deepEqual(errors, []);
      // Mount a protected lead read independently of the Codex fixture.
      // Keep its response pending across a tab return and a seat change.
      const labels = await page.evaluate(async item => {
        const {mountMonitors} = await import("/static/monitors.mjs");
        const fixture = document.implementation.createHTMLDocument();
        Object.defineProperty(fixture, "hidden", {value: false});
        const panel = document.querySelector("#codex").cloneNode(true);
        fixture.body.append(panel, document.querySelector("#monitors").cloneNode(true));
        const count = panel.querySelector("#codex-work [data-monitor-indicator]");
        const held = Promise.withResolvers();
        let reply = async () => ({availability: "available", observation: "scope", items: [item]});
        const view = mountMonitors({document: fixture, slug: "example", visible: () => true,
          request: () => reply(), selection: () => ({current: true, observation: "scope", threadId: "thread-1"}),
          reads: {begin: () => ({signal: new AbortController().signal, isCurrent: () => true, finish() {}})},
          createNotice: () => ({begin() {}, success() {}, failure() {}, cancel() {}})});
        await view.refresh();
        const paints = [count.textContent];
        const originalLink = count.querySelector("a");
        view.suspend(true);
        reply = () => held.promise;
        view.resume();
        paints.push(count.textContent);
        if (count.querySelector("a") !== originalLink) throw new Error("monitor link replaced during refresh");
        panel.toggleAttribute("data-protected-member", true);
        fixture.dispatchEvent(new Event("session-transcript-filter-change"));
        paints.push(count.textContent);
        held.resolve({availability: "available", observation: "scope", items: [item]});
        await view.refresh();
        paints.push(count.textContent);
        panel.toggleAttribute("data-protected-member", false);
        view.suspend(true);
        reply = async () => { throw {status: 503}; };
        view.resume();
        await view.refresh();
        await view.refresh();
        paints.push(count.textContent);
        reply = async () => { throw {status: 404}; };
        await view.refresh();
        paints.push(count.textContent);
        view.suspend();
        return paints;
      }, monitor("lead"));
      assert.deepEqual(labels, [" · Monitoring 1", " · Monitoring 1", "", "", " · Monitoring 1", ""]);
      console.log(`${engine.name()}: monitor composition, refresh, keyboard and mobile passed`);
    } finally { await browser.close(); }
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
