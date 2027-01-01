"use strict";

const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");

async function foregroundHistory(browser, origin) {
  const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 390, height: 844}});
  const started = [], newest = [];
  const entry = n => ({kind: "agentMessage", itemId: `${n.toString(16).padStart(32, "0")}/0`,
    text: `Fixture message ${n}\n${"Text on a separate line.\n".repeat(15)}`});
  const initial = [2, 3, 4].map(entry), latest = [...initial, entry(5)];
  const thread = (entries, threadId = "fixture-owner", older = true) => ({
    threadId, status: "idle", entries, hasOlder: older, olderCursor: older ? "earlier" : null,
  });
  const historyReply = (route, json) => route.fulfill({headers: {"X-Workspace-History-Projection": "public-v1"}, json});
  const changeVisibility = hidden => page.evaluate(value => {
    Object.defineProperty(document, "hidden", {configurable: true, value});
    if (!value) window.fixtureHistoryTiming.foreground = {trigger: performance.now()};
    document.dispatchEvent(new Event("visibilitychange"));
    if (!value) {
      window.dispatchEvent(new Event("focus"));
      window.dispatchEvent(new Event("pageshow"));
    }
  }, hidden);
  const expectOrder = async (offset = 0) => {
    await expect.poll(() => started.length - offset).toBe(3);
    const [first, ...optional] = started.slice(offset);
    assert.equal(first, "newest", "Newest must dispatch before optional reads");
    assert.deepEqual(optional.sort(), ["peers", "repositories"]);
  };
  const observeFirstFrame = (phase, count) => page.evaluate(({phase, count}) => {
    const timing = window.fixtureHistoryTiming[phase];
    const entries = document.getElementById("transcript-entries");
    const observer = new MutationObserver(() => {
      if (entries.querySelectorAll(".message").length !== count) return;
      observer.disconnect();
      requestAnimationFrame(() => { timing.frame = performance.now(); });
    });
    observer.observe(entries, {childList: true});
  }, {phase, count});
  try {
    await page.clock.install();
    await page.addInitScript(() => {
      const readTiming = window.fixtureHistoryTiming = {entry: {trigger: performance.now()}};
      const fetchPage = window.fetch;
      window.fetch = async (path, options) => {
        const url = new URL(path, location.href);
        if (!url.pathname.endsWith("/thread/page") || url.search) return fetchPage(path, options);
        const timing = readTiming.foreground || readTiming.entry;
        if (timing.start !== undefined) return fetchPage(path, options);
        timing.start = performance.now();
        const response = await fetchPage(path, options);
        timing.headers = performance.now();
        const json = response.json.bind(response);
        response.json = async () => {
          const value = await json();
          timing.decoded = performance.now();
          return value;
        };
        return response;
      };
    });
    await page.route("**/sidebar-fixture/thread/page*", async route => {
      if (new URL(route.request().url()).searchParams.has("cursor")) return historyReply(route, thread([entry(1)], "fixture-owner", false));
      started.push("newest");
      newest.push(route);
    });
    await page.route("**/sidebar-fixture/details?section=repository-count", route => {
      started.push("repositories");
    });
    await page.route("**/sidebar-fixture/team-stats?peers=*", route => {
      started.push("peers");
    });
    let queueReads = 0;
    await page.route("**/sidebar-fixture/queue", () => { queueReads++; });
    let active = true;
    await page.route("**/sidebar-fixture/activity", async route => route.fulfill({
      headers: {"X-Workspace-Turn-Counts": "1"},
      json: {currentState: active ? "working" : "idle", currentTurnId: active ? "e".repeat(32) : "",
        observedAtMs: await page.evaluate(() => Date.now()), messages: 1, toolCalls: 0},
    }));
    await page.goto(`${origin}/sidebar-fixture/?fixture=foreground#codex`);
    await expectOrder();
    await expect.poll(() => queueReads).toBe(1);
    await observeFirstFrame("entry", 3);
    await historyReply(newest[0], thread(initial));
    const rows = page.locator("#transcript-entries .message");
    await expect(rows).toHaveCount(3);
    await page.locator("#load-older").click();
    await expect(rows).toHaveCount(4);
    const older = await rows.first().elementHandle();
    const transcript = page.locator("#transcript");
    const bottom = () => transcript.evaluate(node => node.scrollHeight - node.clientHeight - node.scrollTop <= 2);
    await transcript.hover();
    // Load Older suspends following. Leaving and returning to the bottom
    // records fresh scroll intent even if Older left us physically at the end.
    await page.mouse.wheel(0, -10_000);
    await expect.poll(bottom).toBe(false);
    await page.mouse.wheel(0, 10_000);
    await expect.poll(bottom).toBe(true);
    const failed = page.waitForEvent("requestfailed", request => request === newest[1]?.request());

    await page.clock.fastForward(65_000);
    await expect.poll(() => newest.length).toBe(2);
    await changeVisibility(true);
    await failed;
    await page.clock.fastForward(16_000);
    const returnStart = started.length;
    const queuedAtReturn = queueReads;
    await changeVisibility(false);
    await expectOrder(returnStart);
    await expect.poll(() => queueReads).toBe(queuedAtReturn + 1);
    await expect(rows).toHaveCount(4);
    assert.equal(newest.length, 3);

    // Let the independent Activity read see a real transition while Newest is held.
    await expect(page.locator("#codex-status")).toHaveText("Working");
    active = false;
    await page.clock.runFor(5_500);
    await expect(page.locator("#codex-status")).not.toHaveText("Working");
    assert.equal(newest.length, 3);
    await observeFirstFrame("foreground", 5);
    await historyReply(newest[2], thread(latest));
    await expect(rows).toHaveCount(5);
    await page.clock.runFor(32);
    await expect.poll(() => page.evaluate(() => window.fixtureHistoryTiming.foreground.frame !== undefined)).toBe(true);
    assert(await older.evaluate(node => node === document.querySelector("#transcript-entries .message")));
    await expect.poll(bottom).toBe(true);
    const timing = await page.evaluate(() => Object.fromEntries(Object.entries(window.fixtureHistoryTiming)
      .map(([phase, {trigger, start, headers, decoded, frame}]) => [phase, {startMs: start - trigger,
        headersToFrameMs: frame - headers, decodedToFrameMs: frame - decoded}])));
    assert(Object.values(timing).every(phase => Object.values(phase).every(elapsed => elapsed >= 0)));
    console.log(JSON.stringify({timing, entryBytes: Buffer.byteLength(JSON.stringify(thread(initial))),
      returnBytes: Buffer.byteLength(JSON.stringify(thread(latest))), mountedRows: 5, bottomAfterReturn: true}));
    await expect.poll(() => newest.length).toBe(4);
    await historyReply(newest[3], thread(latest, "changed-owner"));
    await expect(rows).toHaveCount(0);
    assert.equal(newest.length, 4);
  } finally {
    await page.close();
  }
}

(async () => {
  const browser = await chromium.launch({channel: "chromium"});
  try {
    await foregroundHistory(browser, process.argv[2]);
    const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 390, height: 844}});
    await page.addInitScript(() => {
      Object.defineProperty(navigator, "clipboard", {value: {writeText: async value => { window.fixtureCopied = value; }}});
    });
    const routes = [];
    page.on("request", request => {
      const url = new URL(request.url());
      routes.push(url.pathname + url.search);
    });
    await page.clock.install();
    const countPath = "/api/sessions/sidebar-fixture/details?section=repository-count";
    await page.route("**/sidebar-fixture/thread/page", route => route.fulfill({
      json: {threadId: "sidebar-thread", status: "idle", entries: [], hasOlder: false, olderCursor: null},
    }));
    const listPath = "/api/sessions/sidebar-fixture/details?section=repositories";
    const readCount = path => routes.filter(seen => seen === path).length;
    const instantCards = async (slug, detailsPath, compareOrdinary) => {
      let releaseReview, releaseDetails;
      const reviewGate = new Promise(resolve => { releaseReview = resolve; });
      const detailsGate = new Promise(resolve => { releaseDetails = resolve; });
      const reviewModule = "**/static/repository-review.js?*";
      const ordinaryDetails = `**${detailsPath}`;
      const holdReview = async route => {
        await reviewGate;
        await route.continue();
      };
      const holdDetails = async route => {
        await detailsGate;
        await route.continue();
      };
      await page.route(reviewModule, holdReview);
      await page.route(ordinaryDetails, holdDetails);
      const repositories = page.locator("#session-tab-repositories");
      const card = page.locator("#repositories [data-repository-name=fixture-app]");
      await expect(card).toBeHidden();
      const reads = readCount(detailsPath);
      try {
        try {
          await Promise.all([page.waitForRequest(reviewModule), repositories.click()]);
          // The card is visible while the module and any ordinary details refresh are held.
          assert(await card.isVisible(), `${slug} waited before painting its first list`);
        } finally {
          releaseReview();
          await page.unroute(reviewModule, holdReview);
        }
        await expect(page.locator("#repositories .repository-overview")).toBeVisible();
        if (!compareOrdinary) {
          const refreshed = page.waitForResponse(reply => new URL(reply.url()).pathname + new URL(reply.url()).search === detailsPath);
          releaseDetails();
          await refreshed;
          await expect(card.locator(".badge")).toHaveText("Pushed");
        }
        const firstCard = await card.elementHandle();
        await page.getByRole("tab", {name: "Handoff", exact: true}).click();
        await expect(card).toBeHidden();
        await repositories.click();
        assert(await card.isVisible(), `${slug} waited before painting its warm list`);
        assert(await firstCard.evaluate(node => node === document.querySelector("#repositories [data-repository-name=fixture-app]")));
        if (!compareOrdinary) assert.equal(readCount(detailsPath), reads + 1, `${slug} repeated the scoped list read`);
      } finally {
        releaseDetails();
        await page.unroute(ordinaryDetails, holdDetails);
      }
    };
    const initialCount = page.waitForResponse(reply => new URL(reply.url()).pathname + new URL(reply.url()).search === countPath);
    await page.goto(`${process.argv[2]}/sidebar-fixture/`);
    await initialCount;
    const team = page.getByRole("tab", {name: "Team (2)", exact: true});
    await expect(team).toBeVisible();
    const repositories = page.locator("#session-tab-repositories");
    const count = repositories.locator(".rail-label");
    await expect(count).toHaveText("Repositories (3)");
    assert.equal(readCount(countPath), 1);
    assert.equal(readCount(listPath), 0);
    await instantCards("Snajpagent", listPath);
    await page.getByRole("tab", {name: "Handoff", exact: true}).click();
    const latestCount = async (state, expected, reads) => {
      await page.setExtraHTTPHeaders({"X-Fixture-Repository-Count": state});
      const response = page.waitForResponse(reply => new URL(reply.url()).pathname + new URL(reply.url()).search === countPath &&
        reply.request().headers()["x-fixture-repository-count"] === state);
      await page.clock.fastForward(65_000);
      await response;
      await expect(count).toHaveText(`Repositories (${expected})`);
      await expect(page.locator("#repositories")).toBeHidden();
      await expect(page.locator("#repositories [data-repository-name=fixture-app]")).toBeHidden();
      assert.equal(readCount(countPath), reads);
      assert.equal(readCount(listPath), 1);
    };
    await latestCount("added", "4", 2);
    await latestCount("removed", "2", 3);
    await latestCount("partial", "2~", 4);
    await latestCount("wrong-scope", "2~", 5);
    await latestCount("unavailable", "2~", 6);
    const limits = page.locator(".codex-limits-toggle");
    await expect(limits).toContainText("76%");
    assert.equal(routes.filter(path => path.endsWith("/provider-limits")).length, 1);
    await limits.click();
    await expect(page.locator("#codex-limits-panel")).toBeVisible();
    await expect(page.getByText("Fixture Gateway", {exact: true})).toBeVisible();
    await page.keyboard.press("Escape");
    await page.getByRole("tab", {name: "Handoff", exact: true}).click();
    await expect(page.locator("#handoff")).toBeVisible();
    await page.locator("#handoff").getByRole("button", {name: "Copy"}).click();
    await expect.poll(() => page.evaluate(() => window.fixtureCopied)).toBe("https://workspace.example/sidebar-fixture/");
    await team.click();
    await expect(page.getByRole("tab", {name: "Team (3)", exact: true})).toBeVisible();
    await page.setExtraHTTPHeaders({"X-Fixture-Repository-List": "changed"});
    await repositories.click();
    await expect(page.locator("#repositories [data-repository-name=fixture-successor]")).toBeVisible();
    await expect(page.locator("#repositories [data-repository-name=fixture-app]")).toHaveCount(0);
    await expect(page.getByRole("tab", {name: "Repositories (3)", exact: true})).toBeVisible();
    assert.equal(readCount(listPath), 2);
    assert.equal(readCount("/api/sessions/sidebar-fixture/team-stats?roster=1"), 1);
    assert.equal(readCount("/api/sessions/sidebar-fixture/team"), 0);
    const hiddenReads = readCount(countPath);
    const successor = page.locator("#repositories [data-repository-name=fixture-successor]");
    await page.setExtraHTTPHeaders({"X-Fixture-Repository-List": "removed"});
    await page.clock.fastForward(65_000);
    await expect(count).toHaveText("Repositories (2)", {timeout: 2_000});
    await expect(successor).toHaveCount(0);
    await expect(page.locator("#repositories [data-repository-name=fixture-tools]")).toBeVisible();
    assert.equal(readCount(listPath), 3);

    await page.setExtraHTTPHeaders({"X-Fixture-Repository-List": "unavailable"});
    await page.clock.fastForward(65_000);
    const listError = page.locator("[data-repository-load-error]");
    const retainedCard = page.locator("#repositories [data-repository-name=fixture-tools]");
    await expect(listError).toBeVisible({timeout: 2_000});
    await expect(count).toHaveText("Repositories (2~)");
    await expect(retainedCard).toBeVisible();
    await page.evaluate(() => document.dispatchEvent(new CustomEvent("session-section-change", {detail: "repositories"})));
    assert(await retainedCard.evaluate(card => Boolean(card.closest("[inert]"))), "a sync reactivated retained repository controls after a failed list refresh");
    assert(await listError.evaluate(notice => !notice.closest("[inert]")), "the repository warning must remain accessible");
    assert.equal(readCount(listPath), 4);

    await page.setExtraHTTPHeaders({"X-Fixture-Repository-List": "changed"});
    await page.clock.fastForward(65_000);
    await expect(successor).toBeVisible({timeout: 2_000});
    await expect(listError).toHaveCount(0);
    assert(await successor.evaluate(card => !card.closest("[inert]")), "a verified list refresh did not restore repository controls");
    await expect(count).toHaveText("Repositories (3)");
    assert.equal(readCount(listPath), 5);
    assert.equal(readCount(countPath), hiddenReads);

    let releaseList, finishList;
    const listGate = new Promise(resolve => { releaseList = resolve; });
    const listFinished = new Promise(resolve => { finishList = resolve; });
    const isList = request => {
      const {pathname, search} = new URL(request.url());
      return pathname + search === listPath;
    };
    await page.route(`**${listPath}`, async route => {
      try {
        const reply = await route.fetch();
        await listGate;
        await route.fulfill({response: reply});
      } finally { finishList(); }
    }, {times: 1});
    await page.setExtraHTTPHeaders({"X-Fixture-Repository-List": "removed"});
    const pendingList = page.waitForRequest(isList);
    await page.clock.fastForward(65_000);
    await pendingList;
    const canceledList = page.waitForEvent("requestfailed", {predicate: isList});
    try {
      await page.getByRole("tab", {name: "Handoff", exact: true}).click();
      await canceledList;
    } finally { releaseList(); }
    await listFinished;
    await page.clock.fastForward(65_000);
    await expect(page.locator("#repositories")).toBeHidden();
    await expect.poll(() => readCount(countPath)).toBeGreaterThan(hiddenReads);
    await expect(count).toHaveText("Repositories (3)");
    assert.equal(readCount(listPath), 6);
    await page.setExtraHTTPHeaders({"X-Fixture-Limits": "unavailable"});
    await page.reload();
    await expect(limits).toContainText("?");
    await limits.click();
    await expect(page.getByText("Limits unavailable.", {exact: true})).toBeVisible();
    assert.equal(routes.filter(path => path.startsWith("/api/codex-limits") || path.startsWith("/api/codex-providers")).length, 0);
    await page.goto(`${process.argv[2]}/sidebar-codex-fixture/`);
    await expect(page.getByRole("tab", {name: "Repositories (2)", exact: true})).toBeVisible();
    await expect(page.locator("#repositories")).toBeHidden();
    assert.equal(readCount("/api/sessions/sidebar-codex-fixture/details?section=repository-count"), 0);
    await instantCards("Codex", "/api/sessions/sidebar-codex-fixture/details", true);
    console.log("Both backends painted real cards without waiting for details or the review module. One scoped refresh populated the initial Snajpagent cards.");

    const repositoryPanel = page.locator("#repositories");
    const card = repositoryPanel.locator("[data-repository-name=fixture-app]");
    const comparison = repositoryPanel.locator(".repository-comparison");
    const oldGrant = "a".repeat(64), newGrant = "c".repeat(64);
    const head = "b".repeat(40);
    const pair = {base: head, head, baseLabel: "Fixture base"};
    const posts = [], reads = [], snapshots = new Map();
    const historyGate = Promise.withResolvers(), summaryGate = Promise.withResolvers();
    let captureGate = Promise.withResolvers();
    let heldRepository = null, retireCapture = false, renewed = false;
    await page.route("**/static/review-editor.js", route => route.fulfill({contentType: "text/javascript", body: `
      export function createReviewEditor({parent, before, after}) {
        const preview = document.createElement("pre");
        preview.textContent = before + " → " + after;
        parent.append(preview);
        return {ready: Promise.resolve(), destroy() { preview.remove(); }};
      }
    `}));
    await page.route("**/sidebar-fixture/repository-history?*", async route => {
      await historyGate.promise;
      await route.fulfill({json: {pair, snapshot: "f".repeat(32), review: "e".repeat(32), summaryDeferred: true,
        history: {page: 0, hasMore: false, commits: [{id: "first", sha: head, subject: "Fixture commit"}]}}}).catch(() => {});
    });
    await page.route("**/sidebar-fixture/repository-summary?*", async route => {
      await summaryGate.promise;
      await route.fulfill({json: {commitCount: 1, stats: {files: 1, additions: 1, deletions: 1}}}).catch(() => {});
    });
    await page.route("**/sidebar-fixture/repository-comparison?*", async route => {
      const request = route.request(), params = new URL(request.url()).searchParams;
      const grant = request.headers()["x-workspace-conversation-scope"];
      assert.equal(grant, renewed ? newGrant : oldGrant);
      if (request.method() === "GET") {
        const snapshot = params.get("snapshot");
        reads.push(snapshot);
        assert(snapshots.has(snapshot));
        return route.fulfill({json: snapshots.get(snapshot)});
      }
      assert.equal(request.method(), "POST");
      const {kind} = request.postDataJSON();
      const repository = params.get("repository");
      assert.deepEqual(request.postDataJSON(), {kind});
      assert(["staged", "unstaged"].includes(kind));
      posts.push({kind, grant, repository});
      if (retireCapture) {
        return route.fulfill({status: 404, json: {code: "conversation_scope_retired", error: "Session navigation is unavailable."}});
      }
      const snapshot = posts.length.toString(16).padStart(32, "0");
      const file = {id: "fixture-file", path: kind + ".txt", status: "M", oldMode: "100644", newMode: "100644",
        additions: 1, deletions: 1};
      const before = kind === "staged" ? "HEAD fixture" : "index fixture";
      const after = kind === "staged" ? "index fixture" : "worktree fixture";
      const reply = {snapshot, kind, ephemeral: true, review: "", pair, sourceHead: head, capturedAt: "2026-09-30T12:00:00Z",
        stats: {files: 1, additions: 1, deletions: 1}, files: [file], preview: {file: file.id, content: {
          before: {kind: "file", text: before}, after: {kind: "file", text: after}, diff: {changes: []},
        }}};
      snapshots.set(snapshot, reply);
      if (repository === heldRepository) await captureGate.promise;
      await route.fulfill({json: reply});
    });
    const clickCapture = kind => card.locator(`[data-review-worktree="${kind}"]`).click();
    const mountedTitle = kind => comparison.getByRole("heading", {name: `fixture-app · ${kind === "staged" ? "Staged" : "Unstaged"} changes`, exact: true});
    const comparisonRequest = request => new URL(request.url()).pathname === "/api/sessions/sidebar-fixture/repository-comparison";
    try {
      const historyStarted = page.waitForRequest("**/sidebar-fixture/repository-history?*");
      await page.goto(`${process.argv[2]}/sidebar-fixture/?tab=repositories&layout=unified#repositories`);
      await historyStarted;
      await expect(card).toBeVisible();
      const repository = await card.getAttribute("data-repository-id");
      await clickCapture("staged");
      await expect(mountedTitle("staged")).toBeVisible();
      await expect(comparison.locator(".repository-file-path")).toHaveText("staged.txt");
      await expect(comparison.locator(".repository-editor pre")).toHaveText("HEAD fixture → index fixture");
      assert.equal(reads.length, 0, "a current POST response already contains the comparison");
      await page.goBack();
      await expect(card).toBeVisible();
      const summaryStarted = page.waitForRequest("**/sidebar-fixture/repository-summary?*");
      historyGate.resolve();
      await summaryStarted;
      await clickCapture("unstaged");
      await expect(mountedTitle("unstaged")).toBeVisible();
      await expect(comparison.locator(".repository-file-path")).toHaveText("unstaged.txt");
      await expect(comparison.locator(".repository-editor pre")).toHaveText("index fixture → worktree fixture");
      assert.equal(reads.length, 0);
      await comparison.getByRole("button", {name: "Split", exact: true}).click();
      await expect(page).toHaveURL(/[?&]layout=split/);
      assert.equal(reads.length, 0);
      assert.deepEqual(posts, [{kind: "staged", grant: oldGrant, repository}, {kind: "unstaged", grant: oldGrant, repository}]);
      await page.reload();
      await expect(mountedTitle("unstaged")).toBeVisible();
      assert.deepEqual(reads, ["2".padStart(32, "0")]);
      assert.equal(posts.length, 2, "reloading an authorized snapshot must not recapture it");
      await comparison.getByRole("button", {name: "← Repositories", exact: true}).click();

      heldRepository = repository;
      const started = page.waitForRequest(request => comparisonRequest(request) && request.method() === "POST");
      await clickCapture("staged");
      await started;
      const lateReply = page.waitForResponse(reply => comparisonRequest(reply.request()) && reply.request().method() === "POST");
      await page.evaluate(() => {
        history.pushState(null, "", "?tab=repositories&layout=unified#repositories");
        dispatchEvent(new PopStateEvent("popstate"));
      });
      captureGate.resolve();
      assert.equal((await lateReply).status(), 200);
      await expect(card.getByRole("button", {name: "Staged changes", exact: true})).toBeEnabled();
      await expect(card).toBeVisible();
      await expect(comparison).toBeHidden();
      assert.equal(new URL(page.url()).searchParams.has("snapshot"), false);
      await expect(repositoryPanel.locator("[data-worktree-capture-error]")).toHaveCount(0);

      captureGate = Promise.withResolvers();
      const otherCard = repositoryPanel.locator("[data-repository-name=fixture-tools]");
      const otherRepository = await otherCard.getAttribute("data-repository-id");
      const previousCapture = request => comparisonRequest(request) && request.method() === "POST" &&
        new URL(request.url()).searchParams.get("repository") === repository;
      const previousStarted = page.waitForRequest(previousCapture);
      await clickCapture("staged");
      await previousStarted;
      await expect(card.getByRole("button", {name: "Staged changes", exact: true})).toBeDisabled();
      await otherCard.getByRole("button", {name: "Unstaged changes", exact: true}).click();
      const otherTitle = comparison.getByRole("heading", {name: "fixture-tools · Unstaged changes", exact: true});
      await expect(otherTitle).toBeVisible({timeout: 2_000});
      const otherURL = page.url();
      const delayedReply = page.waitForResponse(reply => previousCapture(reply.request()));
      captureGate.resolve();
      assert.equal((await delayedReply).status(), 200);
      await expect(card.getByRole("button", {name: "Staged changes", exact: true, includeHidden: true})).toBeEnabled();
      await expect(otherTitle).toBeVisible();
      await expect(page).toHaveURL(otherURL);
      assert.deepEqual(posts.slice(2), [
        {kind: "staged", grant: oldGrant, repository},
        {kind: "staged", grant: oldGrant, repository},
        {kind: "unstaged", grant: oldGrant, repository: otherRepository},
      ]);
      heldRepository = null;
      await comparison.getByRole("button", {name: "← Repositories", exact: true}).click();

      retireCapture = true;
      await page.evaluate(() => {
        window.fixtureBeforeRepositoryRegrant = true;
        const label = document.querySelector("#session-tab-repositories .rail-label");
        window.counts = [label.textContent];
        new MutationObserver(() => window.counts.push(label.textContent)).observe(label, {childList:true});
      });
      await page.setExtraHTTPHeaders({"X-Fixture-Repository-Grant": "renewed"});
      await clickCapture("unstaged");
      await expect(page.locator("body")).toHaveAttribute("data-conversation-scope", newGrant);
      renewed = true;
      retireCapture = false;
      assert.equal(await page.evaluate(() => window.fixtureBeforeRepositoryRegrant), true);
      await expect(card).toBeVisible();
      const counts = await page.evaluate(() => window.counts);
      assert.match(counts[0], /^Repositories \(\d+\)$/);
      assert(counts.every(value => value === counts[0]), JSON.stringify(counts));
      assert.deepEqual(posts.slice(5), [{kind: "unstaged", grant: oldGrant, repository}]);
      await clickCapture("unstaged");
      await expect(mountedTitle("unstaged")).toBeVisible();
      assert.deepEqual(posts.at(-1), {kind: "unstaged", grant: newGrant, repository});
      assert.equal(posts.length, 7);
      assert.equal(reads.length, 1, "only reopening should fetch an already-selected snapshot");
      await comparison.getByRole("button", {name: "← Repositories", exact: true}).click();
      await page.route(/\/sidebar-fixture\/(?:\?.*)?$/, route => route.fulfill({status:403,body:"denied"}));
      retireCapture = true;
      await clickCapture("staged");
      await expect(count).toHaveText("Repositories", {timeout: 10000});
    } finally {
      historyGate.resolve(); summaryGate.resolve(); captureGate.resolve();
    }
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
