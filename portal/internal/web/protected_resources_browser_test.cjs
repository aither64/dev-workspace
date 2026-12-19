"use strict";

const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");
const url = process.argv[2];

async function main() {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    const errors = [];
    let reads = 0, fileReads = 0, repositoryReads = 0, monitorReads = 0;
    page.on("pageerror", error => errors.push(error.message));
    page.on("request", request => {
      const path = new URL(request.url());
      if (path.pathname.endsWith("/directory") || path.search === "?section=repositories") {
        assert.match(request.headers()["x-workspace-conversation-scope"], /^[0-9a-f]{64}$/);
        if (path.pathname.endsWith("/directory")) fileReads++;
        else repositoryReads++;
      }
      if (path.pathname.endsWith("/monitors")) {
        assert.match(request.headers()["x-session-observation"], /^[0-9a-f]{64}$/);
        monitorReads++;
      }
      if (!request.url().endsWith("/details?section=resources")) return;
      assert.match(request.headers()["x-workspace-conversation-scope"], /^[0-9a-f]{64}$/);
      reads++;
    });
    await page.addInitScript(() => {
      const fetchPage = window.fetch;
      window.fixtureResources = null;
      window.fixtureInventory = {clusters: [], reservations: []};
      window.fetch = (input, options) => {
        const path = new URL(input, location.href);
        const section = path.searchParams.get("section");
        const fixture = path.pathname.endsWith("/details") &&
          (section === "resources" ? window.fixtureResources : window.fixtureInventory[section]);
        if (!fixture) return fetchPage(input, options);
        // Model a cached/late response that arrives despite an abort.
        return new Promise(resolve => fixture.push({options, resolve}));
      };
    });
    await page.goto(url);
    const conversation = page.getByRole("tab", {name: "Conversation"});
    const resources = page.locator("#session-tab-resources");
    const clusters = page.locator("#resource-tab-clusters");
    const reservations = page.locator("#resource-tab-reservations");
    const monitors = page.getByRole("tab", {name: "Monitors"});
    const clusterCount = clusters.locator("[data-count-text]");
    const reservationCount = reservations.locator("[data-count-text]");
    const clusterView = page.locator("#clusters [data-resource-inventory]");
    const reservationView = page.locator("#reservations [data-resource-inventory]");
    const inventory = kind => page.evaluate(kind => window.fixtureInventory[kind].length, kind);
    const settle = (kind, position, html, count, {status = 200, scope, section = kind, code} = {}) => page.evaluate(args => {
      const {options, resolve} = window.fixtureInventory[args.kind][args.position];
      const header = new Headers(options.headers).get("X-Workspace-Conversation-Scope");
      if (!/^[0-9a-f]{64}$/.test(header)) throw new Error("Missing inventory scope");
      resolve(Response.json(args.status === 200 ? {
        sessionBackend: "snajpagent", conversationScope: args.scope ?? header, section: args.section,
        count: args.count, resourcesHTML: args.html,
      } : {code: args.code}, {status: args.status}));
    }, {kind, position, html, count, status, scope, section, code});
    const aborted = (kind, position) => page.evaluate(({kind, position}) =>
      window.fixtureInventory[kind][position].options.signal.aborted, {kind, position});
    const refresh = page.locator("#resources").getByRole("button", {name: "Refresh", exact: true});
    const sample = page.locator("#session-resource-sample");
    const notice = page.locator("#session-resources-status");
    await expect(page.locator("#transcript .message")).toHaveCount(2);
    assert.equal(reads + monitorReads, 0, "conversation did not sample");
    assert.equal(await inventory("clusters") + await inventory("reservations"), 0, "conversation did not read inventory");
    {
      assert.equal(fileReads + repositoryReads, 0, "conversation did not load hidden panels");
      await page.getByRole("tab", {name: "Files", exact: true}).click();
      await expect.poll(() => fileReads).toBe(1);
      const renderedRepositories = await page.locator("#repositories h2").count() > 0;
      await page.getByRole("tab", {name: /^Repositories(?: |$)/}).click({timeout: 3000});
      await expect(page.getByRole("heading", {name: "Repositories", exact: true})).toBeVisible();
      assert.equal(repositoryReads, renderedRepositories ? 0 : 1);
      await page.goBack();
      await expect(page.getByRole("tab", {name: "Files", exact: true})).toHaveAttribute("aria-selected", "true");
      await page.goBack();
      await expect(conversation).toHaveAttribute("aria-selected", "true");
    }
    const beforeResources = page.locator('[aria-label="Session sections"] > a[data-session-tab]:has(+ a[data-session-tab="resources"])');
    await beforeResources.focus();
    await beforeResources.press("ArrowDown");
    await expect(resources).toBeFocused();
    await expect(page).toHaveURL(url + "#resources");
    await expect(sample).toContainText("8 PiB");
    await expect(sample.locator('[title="9007199254740993 bytes"]')).toHaveText("8 PiB");
    await expect(sample).toContainText("8 B (Partial)");
    await expect(refresh).toHaveCount(0);
    assert.equal(reads, 1, "one entry sample");
    assert.equal(monitorReads, 0, "Clusters must not read Monitors");
    await expect(clusters).toHaveAttribute("aria-selected", "true");
    await expect(page.locator("#resources #monitors")).toHaveCount(1);
    await expect(page.locator("#resource-tab-services")).toHaveCount(0);
    await expect.poll(() => inventory("clusters")).toBe(1);
    assert.equal(await inventory("reservations"), 0, "unselected child did not read");
    await expect(clusterCount).toHaveText("?");
    await settle("clusters", 0, "<p>Current clusters</p>", {known: true, value: 2});
    await expect(clusterCount).toHaveText("2");
    await expect(clusterView).toHaveText("Current clusters");

    await page.clock.install();
    await clusters.focus();
    await clusters.press("ArrowRight");
    await expect(reservations).toBeFocused();
    await expect(page).toHaveURL(url + "#reservations");
    await expect.poll(() => inventory("reservations")).toBe(1);
    await page.clock.fastForward(5_000);
    assert.equal(await inventory("reservations"), 1, "read in flight suppresses the refresh timer");
    await settle("reservations", 0, "<p>No held machines</p>", {known: true, value: 0});
    await expect(reservationCount).toHaveText("0");
    await expect(resources.locator('[data-resource-count="reservations"]')).toBeHidden();
    await expect(reservationView).toHaveText("No held machines");
    await page.clock.fastForward(5_000);
    await expect.poll(() => inventory("reservations")).toBe(2);
    await settle("reservations", 1, "", undefined, {status: 503});
    await expect(reservationCount).toHaveText("0~");
    await expect(reservationCount.locator("..")).toHaveAttribute("aria-label", /last known count/);
    await expect(reservationView).toBeEmpty();
    assert.equal(await inventory("clusters"), 1, "hidden Clusters did not refresh");

    await page.clock.fastForward(5_000);
    await expect.poll(() => inventory("reservations")).toBe(3);
    await reservations.press("End");
    await expect(monitors).toBeFocused();
    await expect(page).toHaveURL(url + "#monitors");
    await expect.poll(() => aborted("reservations", 2)).toBe(true);
    await settle("reservations", 2, "<p>Expired reservations</p>", {known: true, value: 5});
    await expect(reservationCount).toHaveText("0~");
    await expect(page.locator("[data-monitor-status]")).toHaveText("Monitor visibility is not supported by this server.");
    await page.evaluate(() => document.dispatchEvent(new CustomEvent("session-section-change", {detail: "resources"})));
    assert.equal(monitorReads, 1, "one demand-only read for the visible entry");
    await expect(sample).toContainText("8 PiB");
    await page.goBack();
    await expect(reservations).toHaveAttribute("aria-selected", "true");
    await expect.poll(() => inventory("reservations")).toBe(4);
    await page.goForward();
    await expect(monitors).toHaveAttribute("aria-selected", "true");
    await expect.poll(() => monitorReads).toBe(2);
    await monitors.press("Home");
    await expect(clusters).toBeFocused();
    await expect(page).toHaveURL(url + "#clusters");
    await expect.poll(() => inventory("clusters")).toBe(2);
    await settle("clusters", 1, "<p>Wrong section</p>", {known: true, value: 9}, {section: "reservations"});
    await expect(clusterCount).toHaveText("2~");
    await expect(clusterView).toBeEmpty();
    await page.clock.fastForward(30_000);
    await expect.poll(() => inventory("clusters")).toBe(3);
    await settle("clusters", 2, "<p>Recovered clusters</p>", {known: true, value: 3});
    await expect(clusterCount).toHaveText("3");
    await expect(clusterView).toHaveText("Recovered clusters");
    assert.equal(await inventory("reservations"), 4, "Clusters did not read Reservations");

    await conversation.click();
    // Deliver held replies in reverse order across rail and visibility changes.
    await page.evaluate(() => { window.fixtureResources = []; });
    const waiting = () => page.evaluate(() => window.fixtureResources.length);
    const answer = (position, html, status = 200, code) => page.evaluate(({position, html, status, code}) => {
      const {options, resolve} = window.fixtureResources[position];
      const scope = new Headers(options.headers).get("X-Workspace-Conversation-Scope");
      const payload = code ? {code} : {sessionBackend: "snajpagent", conversationScope: scope, resourcesHTML: html};
      resolve(Response.json(payload, {status}));
    }, {position, html, status, code});
    await resources.click();
    await expect.poll(waiting).toBe(1);
    await page.evaluate(() => {
      document.dispatchEvent(new CustomEvent("session-section-change", {detail: "resources"}));
      document.dispatchEvent(new Event("visibilitychange"));
    });
    assert.equal(await waiting(), 1, "duplicate activation did not start a parallel read");
    await conversation.click();
    await resources.click();
    await expect.poll(waiting).toBe(2);
    await answer(1, "<p>Current sample</p>");
    await expect(sample).toHaveText("Current sample");
    await answer(0, "<p>Expired sample</p>");
    await expect(sample).toHaveText("Current sample");

    await page.evaluate(() => {
      Object.defineProperty(document, "hidden", {configurable: true, value: true});
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await expect(sample).toBeEmpty();
    await page.clock.fastForward(30_000);
    assert.equal(await waiting(), 2, "hidden panel must not read");
    await page.evaluate(() => {
      delete document.hidden;
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await expect.poll(waiting).toBe(3);
    await conversation.click();
    await resources.click();
    await expect.poll(waiting).toBe(4);
    await answer(3, "<p>Recovered sample</p>");
    await expect(sample).toHaveText("Recovered sample");
    await answer(2, "", 404, "conversation_scope_retired");
    await expect(sample).toHaveText("Recovered sample");
    await expect(notice).toBeHidden();

    await page.clock.fastForward(30_000);
    await expect.poll(waiting).toBe(5);
    await answer(4, "", 404, "conversation_scope_retired");
    await expect(sample).toBeEmpty();
    await expect(notice).toHaveText("Resources are unavailable.");
    await page.clock.fastForward(30_000);
    assert.equal(await waiting(), 5, "retired scope must not read");
    await expect(refresh).toHaveCount(0);
    await expect(page.locator("#transcript .message")).toHaveCount(0);
    await expect(clusterCount).toHaveText("?");
    await expect(reservationCount).toHaveText("?");
    await expect(clusterView).toBeEmpty();
    await expect(reservationView).toBeEmpty();

    const queryLanding = await page.goto(url + "?tab=reservations");
    assert.equal(queryLanding.status(), 200);
    await expect(reservations).toHaveAttribute("aria-selected", "true");
    await expect.poll(() => inventory("reservations")).toBe(1);
    assert.equal(await inventory("clusters"), 0, "query opened only the selected child");
    await settle("reservations", 0, "<p>Wrong scope</p>", {known: true, value: 7}, {scope: "wrong"});
    await expect(page.locator("#reservations [data-resource-status]")).toHaveText("Reservation status is unavailable.");
    await expect(reservationCount).toHaveText("?");
    await expect(reservationView).toBeEmpty();
    assert.deepEqual(errors, []);
    console.log("Mounted Resources panel verified");
  } finally {
    await browser.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
