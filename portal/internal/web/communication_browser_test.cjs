"use strict";
const assert = require("node:assert/strict");
const {chromium, firefox, expect} = require("@playwright/test");
(async () => {
  for (const engine of [chromium, firefox]) {
    const browser = await engine.launch({headless: true, ...(engine === chromium ? {channel: "chromium"} : {})});
    try {
      const page = await browser.newPage({ignoreHTTPSErrors: true});
      const mutations = [], errors = [];
      let grants = [], reportSettings = false, lostReportApproval = false;
      const reportPairs = [];
      const beforeReplacement = "a".repeat(64), afterReplacement = "b".repeat(64);
      let reportPair = beforeReplacement;
      page.on("pageerror", error => errors.push(error.message));
      await page.route("**/api/sessions/example/communication", async route => {
        const request = route.request();
        if (request.method() === "POST") {
          const body = request.postDataJSON(); mutations.push(body);
          if (body.action === "allow" && reportSettings) {
            assert.equal(body.peer, "full-report");
            assert.match(body.messageId, /^[0-9a-f-]{36}$/);
            const shown = request.headers()["x-workspace-communication-report-pair"];
            reportPairs.push(shown);
            if (shown !== reportPair) {
              await route.fulfill({status: 409, json: {code: "report_selection_changed",
                error: "The selected sessions changed. Select the other session again."}});
              return;
            }
            if (!lostReportApproval) {
              lostReportApproval = true;
              await route.abort("connectionreset");
              return;
            }
            grants.push({id: "report-grant", a: {slug: "example"}, b: {backend: "snajpagent", session: {slug: "full-report"}},
              approvedBy: "example", approval: `settings/${body.messageId}: User approved this pair in the portal from example`,
              reportDirection: "receive"});
          } else if (body.action === "allow") {
            assert.equal(request.headers()["x-workspace-communication-report-pair"], undefined);
            grants = [{id: "grant", a: {slug: "example"}, b: {slug: "peer"}, approvedBy: "example", approval: "User approved this pair in the portal"}];
          } else {
            const grant = grants.find(grant => grant.id === body.grantId);
            assert(grant, "withdrawal must name the selected grant");
            grant.revokedAt = "2026-10-28T12:00:00Z";
            grant.reason = "Revoked by user";
            delete grant.disconnectPending;
          }
        }
        await route.fulfill({json: {
          candidates: reportSettings ? ["peer", "full-report"] : ["peer"],
          reportCandidates: reportSettings ? ["full-report"] : [],
          reportSelections: reportSettings ? {"full-report": {scope: reportPair, direction: "receive"}} : {}, grants, messages: [
          {id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", from: {slug: "peer", thread: "peer-thread"}, to: {slug: "example", thread: "thread-1"}, status: "delivered", createdAt: "2026-10-28T12:00:00Z", text: 'Shared session result <img src=x onerror="window.peerExecuted=true">', html: '<p>Shared <strong>session</strong> result &lt;img src=x&gt;</p>'},
          {id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", from: {slug: "example", thread: "thread-1"}, to: {slug: "peer", thread: "peer-thread"}, status: "delivered", createdAt: "2026-10-28T12:01:00Z", text: "Outbound CLI message", html: "<p><strong>Outbound</strong> CLI message</p>"},
        ]}});
      });
      await page.route(/\/api\/sessions\/example\/thread(?:\/page)?(?:\?.*)?$/, route => route.fulfill({json: {
        threadId: "thread-1", status: "idle", latestTurnId: "turn-1", collaborationMode: "default", hasOlder: false,
        entries: [
          {kind: "userMessage", itemId: "ordinary", text: "Ordinary request"},
          {kind: "userMessage", itemId: "peer-message", clientUserMessageId: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", text: "Shared session result", communication: {kind: "session", from: "peer", to: "example"}},
          {kind: "mcpToolCall", itemId: "peer-send", summary: "Send to peer", communication: {kind: "session"}},
          {kind: "userMessage", itemId: "team-message", text: "Internal team result", communication: {kind: "team", from: "lead", to: "implementer0"}},
        ],
      }}));
      await page.goto(process.argv[2] + "/example/");
      const transcript = page.locator("#transcript");
      await expect(transcript).toContainText("Ordinary request");
      await expect(transcript).not.toContainText("Shared session result");
      await page.locator('[data-transcript-filter="sessions"]').click();
      await expect(transcript).toContainText("Shared session result");
      await expect(transcript).not.toContainText("Send to peer");
      await expect(transcript).not.toContainText("Ordinary request");
      await expect(transcript).not.toContainText("Internal team result");
      await expect(transcript.locator(".message.session")).toHaveCount(2);
      await expect(transcript).toContainText("Outbound CLI message");
      await expect(transcript.locator(".message.session strong")).toHaveText(["session", "Outbound"]);
      await expect(transcript.locator(".message-session-delivery")).toHaveText(["Delivery: delivered", "Delivery: delivered"]);
      await expect(transcript.locator(".message.session").filter({hasText: "Shared session result"})).toHaveCount(1);
      await expect(transcript.locator("img")).toHaveCount(0);
      await expect(transcript.locator(".message-session-label")).toContainText(["Session · peer → example", "Session · example → peer"]);
      const sessionColor = await transcript.locator(".message.session").first().evaluate(node => getComputedStyle(node).backgroundColor);
      await page.locator('[data-transcript-filter="all"]').click();
      await expect(transcript).toContainText("Ordinary request");
      const teamColor = await transcript.locator(".message.team").evaluate(node => getComputedStyle(node).backgroundColor);
      assert.notEqual(sessionColor, teamColor);
      await page.locator('[data-transcript-filter="team"]').click();
      await expect(transcript).toContainText("Internal team result");
      await expect(transcript).not.toContainText("Shared session result");
      await expect(page.locator('[data-session-tab="communication"]')).toHaveCount(0);
      await page.locator('[data-session-tab="settings"]').click();
      await expect(page.locator("#settings-general")).toBeVisible();
      await page.locator('[data-settings-tab="general"]').click();
      await page.locator('[data-settings-tab="automation"]').click();
      await expect(page.locator("#auto-archive-panel")).toBeVisible();
      await expect(page.locator("#settings-general")).toBeHidden();
      const settingsCategories = page.getByRole("tablist", {name: "Settings categories", exact: true});
      await expect(settingsCategories).toBeInViewport({ratio: 1});
      await page.goBack();
      await expect(page.locator("#settings-general")).toBeVisible();
      await page.goForward();
      await expect(page.locator("#settings-automation")).toBeVisible();
      await expect(settingsCategories).toBeInViewport({ratio: 1});
      await page.locator('[data-settings-tab="automation"]').press("ArrowRight");
      await expect(page.locator('[data-settings-tab="notifications"]')).toBeFocused();
      await expect(page.locator("#session-notifications-enabled")).toBeVisible();
      await page.locator('[data-settings-tab="communication"]').click();
      const panel = page.locator("#communication");
      await expect(panel).toContainText("No sessions have permission");
      await panel.locator("select").selectOption("peer");
      await expect(panel.locator("[data-communication-default-route]")).toBeVisible();
      await expect(panel.locator("[data-communication-report-route]")).toBeHidden();
      await panel.locator("[data-communication-allow]").click();
      await expect(panel).toContainText("Communication allowed in both directions");
      await panel.getByRole("button", {name: "Revoke access"}).click();
      await expect(panel).toContainText("Closed:");
      assert.deepEqual(mutations, [{action: "allow", peer: "peer"}, {action: "revoke", peer: "peer", grantId: "grant"}]);
      await expect(panel.locator("[data-communication-counts]")).toHaveText("1 sent · 1 received");
      await expect(panel).not.toContainText("Outbound CLI message");
      await expect(panel).not.toContainText("Shared session result");
      assert.equal(await page.evaluate(() => window.peerExecuted), undefined);
      const gap = await panel.locator(".communication-form").evaluate(node => parseFloat(getComputedStyle(node).gap));
      assert(gap >= 12, "selector and submit need visible spacing");
      await page.locator('[data-session-tab="codex"]').click();
      await page.evaluate(() => {location.hash = "communication";});
      await expect(panel).toBeVisible();
      await expect(page.locator('[data-session-tab="settings"]')).toHaveAttribute("aria-selected", "true");
      grants = [
        {...grants[0], disconnectPending: true, reason: "Revoked by user. IRC disconnect pending."},
        {...grants[0], id: "replacement", approval: "New approval", revokedAt: undefined, reason: undefined},
      ];
      await page.reload();
      await expect(panel).toContainText("Access revoked. IRC disconnect pending.");
      await expect(panel.getByRole("button", {name: "Revoke access"})).toHaveCount(1);
      await panel.getByRole("button", {name: "Retry disconnect"}).click();
      await expect(panel.getByRole("button", {name: "Retry disconnect"})).toHaveCount(0);
      await expect(panel.getByRole("button", {name: "Revoke access"})).toHaveCount(1);
      assert.deepEqual(mutations.at(-1), {action: "revoke", peer: "peer", grantId: "grant"});
      reportSettings = true;
      grants = [{id: "historic", a: {slug: "example"}, b: {backend: "snajpagent", session: {slug: "full-report"}},
        approvedBy: "example", approval: "Earlier fixture approval", reportDirection: "historical"}];
      await page.reload();
      await expect(panel).toContainText("This approval remains in history. Reports require a current approval.");
      const selector = panel.locator("select");
      await selector.selectOption("full-report");
      const allow = panel.locator("[data-communication-allow]");
      const route = panel.locator("[data-communication-report-route]");
      await expect(route).toHaveText("The Snajpagent Full lead in full-report can send reports to the Codex lead in example. The Codex lead can’t reply.");
      await expect(panel.locator("[data-communication-default-route]")).toBeHidden();
      // The session changed after showing the pair but before the user's click.
      reportPair = afterReplacement;
      await allow.click();
      await expect(panel.locator("[data-communication-warning]")).toHaveText("The selected sessions changed. Select the other session again.");
      await expect(selector).toHaveValue("");
      await expect(route).toBeHidden();
      assert.deepEqual(reportPairs, [beforeReplacement]);
      assert.equal(grants.length, 1, "replacement must not inherit the click");
      await selector.selectOption("full-report");
      await expect(route).toBeVisible();
      await allow.click();
      await expect.poll(() => reportPairs.length).toBe(2);
      await expect(panel.locator("[data-communication-warning]")).not.toHaveText("The selected sessions changed. Select the other session again.");
      await expect(panel.locator("[data-communication-warning]")).toBeVisible();
      await allow.click();
      await expect(panel).toContainText("This lead can receive reports from the Snajpagent lead. Replies are unavailable.");
      await expect(panel).not.toContainText("Both leads joined the IRC contact.");
      assert.deepEqual(mutations.at(-1), mutations.at(-2), "retry must keep the original click ID");
      assert.deepEqual(reportPairs, [beforeReplacement, afterReplacement, afterReplacement]);
      assert.notEqual(mutations.at(-1).messageId, mutations.at(-3).messageId, "a new selection needs a new click ID");
      const report = panel.locator(".panel").filter({hasText: "This lead can receive reports"});
      await report.getByRole("button", {name: "Revoke access"}).click();
      await expect(report).toHaveCount(0);
      assert.deepEqual(mutations.at(-1), {action: "revoke", peer: "full-report", grantId: "report-grant"});
      const full = await browser.newPage({ignoreHTTPSErrors: true});
      let fullWrites = 0, fullScope = beforeReplacement, fullDirection = "send", lastWrite;
      full.on("pageerror", error => errors.push(error.message));
      await full.route("**/codex/conversations/report-full/thread/page", mocked => mocked.fulfill({json: {
        threadId: "2".repeat(32), status: "idle", entries: [], hasOlder: false,
      }}));
      await full.route("**/api/sessions/report-full/communication", async mocked => {
        if (mocked.request().method() === "POST") {
          fullWrites++;
          lastWrite = mocked.request().postDataJSON();
        }
        await mocked.fulfill({json: {candidates: ["example"], grants: [], messages: [],
          reportCandidates: ["example"], reportSelections: {example: {scope: fullScope, direction: fullDirection}}}});
      });
      await full.goto(process.argv[2] + "/report-full/");
      await full.locator('[data-session-tab="settings"]').click();
      await full.locator('[data-settings-tab="communication"]').click();
      const fullPanel = full.locator("#communication");
      const fullSelector = fullPanel.locator("select");
      const fullRoute = fullPanel.locator("[data-communication-report-route]");
      await expect(fullPanel).toBeVisible();
      await fullSelector.selectOption("example");
      await expect(fullRoute).toHaveText("The Snajpagent Full lead in report-full can send reports to the Codex lead in example. The Codex lead can’t reply.");
      await expect(fullPanel.locator("[data-communication-default-route]")).toBeHidden();
      // A fresh Settings read may replace the same slug while it is selected.
      fullScope = afterReplacement;
      await full.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
      await expect(fullSelector).toHaveValue("");
      await expect(fullRoute).toBeHidden();
      await expect(fullPanel.locator("[data-communication-warning]")).toHaveText("The selected sessions changed. Select the other session again.");
      assert.equal(fullWrites, 0, "selection and refresh are read-only");
      fullDirection = "exchange";
      await full.reload();
      await fullSelector.selectOption("example");
      await expect(fullRoute).toContainText("Both leads can send messages and replies");
      await fullPanel.locator("[data-communication-allow]").click();
      await expect.poll(() => fullWrites).toBe(1);
      assert.equal(lastWrite.exchangePair, afterReplacement);
      assert.equal(lastWrite.action, "allow");
      assert.equal(lastWrite.peer, "example");
      assert.match(lastWrite.messageId, /^[0-9a-f-]{36}$/);
      await full.close();
      assert.deepEqual(errors, []);
    } finally { await browser.close(); }
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
