"use strict";
const assert = require("node:assert/strict");
const {chromium, firefox, expect} = require("@playwright/test");
const [baseURL, scenario, engineName] = process.argv.slice(2);
assert(["accepted", "unknown"].includes(scenario), "expected an isolated accepted or unknown fixture");
assert(["chromium", "firefox"].includes(engineName), "expected a browser engine");
const originalID = "00000000-0000-4000-8000-000000000091";
const originalText = "say hi";
const messagePath = "/api/sessions/example/message";
const attemptKey = `workspace-portal.send-attempt.example.thread-1.${originalID}`;
const dispatchKey = "workspace-portal.message-dispatch.example.thread-1";

// Go supplies an older active/open TLS fixture and checks the real native
// protocol effects after this script. No browser route replaces HTTP admission.
(async () => {
  const engine = {chromium, firefox}[engineName];
  const browser = await engine.launch({headless: true, ...(engineName === "chromium" ? {channel: "chromium"} : {})});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    const errors = [], executionRequests = [];
    let activityReads = 0;
    page.on("pageerror", error => errors.push(error.message));
    page.on("request", request => {
      const path = new URL(request.url()).pathname;
      if (request.method() === "GET" && path === "/api/sessions/example/activity") activityReads++;
      if (request.method() === "POST" && [messagePath, "/codex/conversations/example/message",
        "/api/sessions/example/continue", "/api/sessions/example/queue",
        "/api/sessions/example/queue/start"].includes(path)) {
        executionRequests.push({path, body: request.postDataJSON()});
      }
    });
    const send = page.locator("#message-send");
    const receipt = page.locator("#message-receipts .message-receipt").filter({hasText: originalText});
    const savedAttempt = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), attemptKey);
    const savedDispatch = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), dispatchKey);
    const assertRequests = expected => assert.deepEqual(executionRequests, expected,
      "reload and History must not POST a retry, Continue or queue action");
    const assertPending = async retryEnabled => {
      await expect(receipt).toContainText("Outcome unknown.");
      await expect(receipt).toHaveAttribute("data-receipt-state", "unknown");
      const retry = receipt.getByRole("button", {name: "Retry original", exact: true});
      const copy = receipt.getByRole("button", {name: "Send another copy…", exact: true});
      await expect(retry).toBeVisible();
      if (retryEnabled) await expect(retry).toBeEnabled();
      else await expect(retry).toBeDisabled();
      await expect(copy).toBeVisible();
      await expect(copy).toBeDisabled(); // This fixture retains the execution hold.
      await expect(receipt.getByRole("button", {name: "Drop message", exact: true})).toBeEnabled();
    };
    await page.goto(`${baseURL}/example/#codex`, {waitUntil: "domcontentloaded"});
    await expect(page.locator("body")).toHaveAttribute("data-lifecycle", "active");
    await expect(send).toBeEnabled();
    await expect.poll(() => activityReads).toBeGreaterThan(0);
    await expect(page.locator("#codex-duration")).not.toHaveText("Timing unavailable");
    assertRequests([]); // Idle timing must not activate execution.
    const attachmentIds = [], originalRequests = [];
    if (scenario === "accepted") {
      await expect(page.locator("#message-upload-controls .codex-upload-toggle")).toBeEnabled();
      const uploadResponse = page.waitForResponse(response => response.request().method() === "POST" &&
        /^\/uploads\/s-example\/[^/]+$/.test(new URL(response.url()).pathname));
      await page.locator('#message-form input[type="file"]').setInputFiles({
        name: "recovery-original.txt", mimeType: "text/plain", buffer: Buffer.from("Saved original attachment"),
      });
      const upload = await uploadResponse;
      assert.equal(upload.status(), 200, await upload.text());
      attachmentIds.push((await upload.json()).id);
      assert.equal(typeof attachmentIds[0], "string");
      assert(attachmentIds[0], "a real completed upload must supply the saved attachment ID");
      await expect(page.locator("#message-uploads .codex-attachment-detail").last()).toContainText("Ready");
      const plan = page.locator('#codex-mode button[data-codex-mode="plan"]');
      await expect(plan).toBeVisible();
      const settingsResponse = page.waitForResponse(response => response.request().method() === "POST" &&
        new URL(response.url()).pathname === "/api/sessions/example/settings");
      await plan.click();
      const settings = await settingsResponse;
      assert.equal(settings.status(), 200, await settings.text());
      assert.equal(settings.request().postDataJSON().collaborationMode, "plan");
      await expect(plan).toHaveAttribute("aria-pressed", "true");
      await expect(send).toBeEnabled();

      // Submit the original once before restoring the older browser records.
      // Keep native History hidden until the fixture releases that evidence.
      const body = {message: originalText, clientUserMessageId: originalID, retry: false, attachmentIds};
      assertRequests([]);
      const response = await page.evaluate(async ({path, body}) => {
        const response = await fetch(path, {method: "POST", headers: {"Content-Type": "application/json"},
          body: JSON.stringify(body)});
        return {status: response.status, receipt: await response.json()};
      }, {path: messagePath, body});
      assert.equal(response.status, 202, JSON.stringify(response.receipt));
      assert.equal(response.receipt.clientUserMessageId, originalID);
      assert(response.receipt.turnId, "real admission must return an exact accepted receipt");
      originalRequests.push({path: messagePath, body});
    }
    assertRequests(originalRequests);
    const attempt = {id: originalID, message: originalText, action: "send", attachmentIds,
      context: "", state: "unknown"};
    await page.evaluate(({attempt, attemptKey, dispatchKey}) => {
      sessionStorage.setItem(attemptKey, JSON.stringify({message: attempt.message, context: "",
        ...(attempt.attachmentIds.length ? {attachmentIds: attempt.attachmentIds} : {})}));
      sessionStorage.setItem(dispatchKey, JSON.stringify({schema: 1, entries: [attempt]}));
    }, {attempt, attemptKey, dispatchKey});
    // The Go fixture creates a real exit75 failure, then runs the production
    // coordinator step on the second read. The last read releases accepted
    // native History when available. These GETs replace no HTTP response.
    const recoveryRead = async () => {
      const response = await page.request.get(`${baseURL}/api/sessions/example/recovery`);
      assert.equal(response.status(), 200);
      return response.json();
    };
    const failed = await recoveryRead();
    assert.equal(failed.state, "failed");
    assert.match(failed.error, /another dev-session command is changing example/);
    const readsBeforeFailureReload = activityReads;
    await page.reload({waitUntil: "domcontentloaded"});
    await assertPending(false);
    await expect(send).toBeDisabled();
    await expect(page.locator("#session-recovery")).toContainText(failed.error.trim());
    await expect(page.locator("#codex-duration")).toHaveText("Timing unavailable");
    assert.equal(activityReads, readsBeforeFailureReload, "unavailable recovery fetched activity");
    assertRequests(originalRequests);
    const recovered = await recoveryRead();
    assert.equal(recovered.state, "idle");
    assert.equal(recovered.executionHeld, true);
    // Ordinary page refresh discovers readiness without another reload or send.
    await expect(send).toBeEnabled({timeout: 20000});
    await expect(page.locator("#session-recovery")).toBeHidden();
    await expect.poll(() => activityReads).toBeGreaterThan(readsBeforeFailureReload);
    await expect(page.locator("#codex-duration")).not.toHaveText("Timing unavailable");
    await assertPending(true);
    assertRequests(originalRequests);

    if (scenario === "accepted") {
      const reveal = await recoveryRead();
      assert.equal(reveal.state, "idle");
      assert.equal(reveal.executionHeld, true);
    }
    await page.reload({waitUntil: "domcontentloaded"});
    await expect(send).toBeEnabled();
    if (scenario === "accepted") {
      const transcript = page.locator("#transcript");
      await expect(transcript).toContainText(originalText);
      await expect(transcript.getByText("recovery-original.txt", {exact: true})).toBeVisible();
      await expect.poll(async () => (await savedDispatch()).entries).toEqual([]);
      await expect(receipt).toHaveCount(0);
    } else {
      await expect(page.locator("#codex-duration")).not.toHaveText("Timing unavailable");
      await assertPending(true);
      const saved = await savedAttempt();
      assert.equal(saved.state, undefined, "the older receipt encodes uncertainty by omitting a delivery state");
      assert.equal(saved.codexObservation, undefined);
      assert.equal(saved.message, originalText);
      assert.deepEqual(saved.attachmentIds || [], []);
      assert.deepEqual((await savedDispatch()).entries, [attempt]);
      const draft = page.locator('#message-form textarea[name="message"]');
      await draft.fill("Keep the unsent draft");
      page.once("dialog", dialog => dialog.accept());
      await receipt.getByRole("button", {name: "Drop message", exact: true}).click();
      await expect(receipt).toHaveCount(0);
      await expect(draft).toHaveValue("Keep the unsent draft");
      await expect.poll(async () => (await savedDispatch()).entries).toEqual([]);
      assert.equal((await savedAttempt()).dropped, true);
    }
    assertRequests(originalRequests);
    assert.deepEqual(errors, []);
    console.log(`${engineName}/${scenario}: original identity retained through recovery and passive History`);
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
