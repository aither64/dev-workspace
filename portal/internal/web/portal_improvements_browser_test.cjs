"use strict";
const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");
const {createHash} = require("node:crypto");
const baseURL = process.argv[2];
const fs = require("node:fs/promises");
(async () => {
  // Chromium's download manager also needs to trust the disposable TLS server.
  const browser = await chromium.launch({headless: true, channel: "chromium", args: ["--ignore-certificate-errors"]});
  try {
    const context = await browser.newContext({ignoreHTTPSErrors: true, permissions: ["clipboard-read", "clipboard-write"], viewport: {width: 1440, height: 850}});
    const page = await context.newPage(), errors = [], dialogs = [], sends = [], additions = [];
    page.on("pageerror", error => errors.push(error.message));
    page.on("dialog", dialog => { dialogs.push(dialog.message()); void dialog.dismiss(); });
    const directoryReads = [];
    let fileReads = 0, failFiles = false, missingFile = "", holdFile = false, releaseFile, oldFileDelivered = false, releaseAdd, turns = 0;
    let loseResponse = true, showReceipt = false, observedEntry = null, releaseObserved = null;
    const attachmentRecovery = [];
    const transcript = await (await context.request.get(baseURL + "/fixture/presentation")).json();
    const teamHTML = (await (await context.request.get(baseURL + "/fixture/team")).text()).replace('<div id="team-role-defaults" hidden>', '<div id="team-role-defaults" hidden><span data-role="implementer" data-model="model-1" data-effort="high"></span>');
    await page.route("**/api/models**", route => route.fulfill({json: [{model: "model-1", displayName: "Fixture model", isDefault: true, defaultReasoningEffort: "low", supportedReasoningEfforts: [{reasoningEffort: "low"}, {reasoningEffort: "high"}]}]}));
    await page.route("**/api/collaboration-modes", route => route.fulfill({json: [{mode:"default", name:"Default"}]}));
    const serve = async route => {
      const url = new URL(route.request().url()), operation = url.pathname.split("/").at(-1);
      if (["thread", "page"].includes(operation)) return route.fulfill({json: {...transcript, ...(showReceipt ? {entries: [...transcript.entries, observedEntry]} : {})}});
      if (operation === "details") return route.fulfill({json: {repositoriesHTML:"", teamHTML}});
      if (operation === "directory" || operation === "files") {
        const path = url.searchParams.get("path"), cursor = url.searchParams.get("cursor");
        directoryReads.push({path, cursor});
        if (operation === "files") return route.continue();
        if (failFiles) return route.fulfill({status:503, json:{error:"Session files could not be listed. Refresh to try again."}});
        if (missingFile && path === "") {
          const response=await route.fetch(), payload=await response.json();
          return route.fulfill({response, json:{...payload, entries:payload.entries.filter(entry=>entry.path!==missingFile)}});
        }
        return route.continue();
      }
      if (operation === "file") {
        fileReads++;
        const artifact = url.searchParams.get("artifact");
        if (missingFile && artifact === missingFile) return route.fulfill({status:404, json:{error:"File not found."}});
        if (holdFile && artifact === "reports/deep/001.md") {
          holdFile=false;
          const response=await route.fetch();
          await new Promise(resolve=>{releaseFile=resolve;});
          await route.fulfill({response}).catch(()=>{}); oldFileDelivered=true;
          return;
        }
        return route.continue();
      }
      if (operation === "team" && route.request().method() === "POST") {
        additions.push(route.request().postDataJSON());
        if (additions.length === 1) await new Promise(resolve => {releaseAdd = resolve;});
        return route.fulfill({json:{ok:true}});
      }
      if (operation === "message") {
        const body = route.request().postDataJSON(); sends.push(body);
        if (body.message === "Recover original attachment") {
          attachmentRecovery.push({body, condition: route.request().headers()["x-workspace-worker-condition"]});
          if (!body.retry) return route.fulfill({status:502, body:"fixture lost original reply"});
          if (attachmentRecovery.length === 2) {
            return route.fulfill({status:500, json:{error:"file operation failed; retry shortly"}});
          }
          return route.fulfill({status:503, json:{code:"message_not_sent", notSent:true, retryable:false}});
        }
        if (body.message === "Unconfirmed gateway error" && !body.retry) return route.fulfill({status:502, body:"fixture unconfirmed gateway error"});
        if (body.message === "Observed before failure") {
          const digest = await require("node:crypto").webcrypto.subtle.digest("SHA-256", new TextEncoder().encode(body.message));
          observedEntry = {kind:"userMessage", itemId:"observed-before-failure", text:body.message, clientUserMessageId:body.clientUserMessageId, clientUserMessageDigest:Buffer.from(digest).toString("hex")};
          showReceipt = true;
          await new Promise(resolve => {releaseObserved = resolve;});
          return route.fulfill({status:502, body:"fixture response lost after transcript confirmation"});
        }
        if (!sends.slice(0, -1).some(previous => previous.clientUserMessageId === body.clientUserMessageId)) turns++;
        if (loseResponse) { loseResponse = false; return route.fulfill({status:502, body:"upstream unavailable"}); }
        return route.fulfill({json:{turnId:"turn-once", clientUserMessageId:body.clientUserMessageId}});
      }
      if (["queue", "pending"].includes(operation)) return route.fulfill({json:[]});
      if (operation === "team-stats") return route.fulfill({json:{members:[]}});
      return route.continue();
    };
    await page.route("**/api/sessions/example/**", serve);
    await page.route("**/codex/conversations/example/message", serve);
    await page.goto(baseURL + "/example/");
    await expect(page.locator("#transcript h1")).toHaveText("User heading");
    await expect(page.locator("#transcript")).toContainText("fixture.txt");
    await expect(page.locator("#transcript")).not.toContainText("Generated attachment envelope");
    await expect(page.locator("#transcript")).not.toContainText("Internal work.");
    const citation = page.locator('#transcript a[href="https://example.test/source"]');
    await expect(citation).toHaveText("[1]");
    await expect(citation).toHaveAttribute("title", 'Český "title"');
    await expect(page.locator("#transcript code")).toContainText("\ue200cite\ue202ref\ue201");
    await citation.locator('xpath=ancestor::*[contains(concat(" ", normalize-space(@class), " "), " message ")][1]').getByRole("button", {name: "Copy message", exact: true}).click();
    assert((await page.evaluate(() => navigator.clipboard.readText())).includes("https://example.test/source"));
    await page.locator('[data-transcript-filter="team"]').click();
    await expect(page.locator("#transcript .message.team")).toContainText("lead → implementer0");
    await expect(page.locator("#transcript")).toContainText("Internal work.");
    await page.locator('[data-transcript-filter="messages"]').click();
    const link = page.locator('#transcript a').filter({hasText:"Plan"});
    await expect(link).toHaveAttribute("target", "_blank");
    await expect(link).toHaveAttribute("rel", /noopener/);
    const [popup] = await Promise.all([context.waitForEvent("page"), link.click({button:"middle"})]);
    await popup.waitForLoadState();
    await expect(popup.locator("#source-file-copy-content")).toBeEnabled();
    await popup.locator("#source-file-copy-content").click();
    const source = await (await context.request.get(baseURL + "/api/sessions/example/file?artifact=plan.md")).json();
    assert.equal(await popup.evaluate(() => navigator.clipboard.readText()), source.content.text);
    const [download] = await Promise.all([popup.waitForEvent("download"), popup.locator("#source-file-download").click()]);
    assert.equal(download.suggestedFilename(), "plan.md");
    assert.equal(await fs.readFile(await download.path(), "utf8"), source.content.text);
    await popup.close(); await page.bringToFront();

    const input = page.locator('#message-form textarea');
    const savedAttempt = async id => {
      const saved = await page.evaluate(id => {
        const key = Object.keys(sessionStorage).find(key => key.startsWith("workspace-portal.send-attempt.") && key.endsWith(`.${id}`));
        return key ? {key, value: JSON.parse(sessionStorage.getItem(key))} : null;
      }, id);
      assert(saved, `The original receipt ${id} must remain saved`);
      return saved;
    };
    await input.fill("Keep this exact input"); await page.locator("#message-send").click();
    await expect(input).toHaveValue("");
    await expect(page.locator("#message-receipts")).toContainText("Keep this exact input");
    await expect(page.locator("#message-receipts")).toContainText("Checking delivery…");
    const original = await savedAttempt(sends[0].clientUserMessageId);
    assert.equal(original.value.message, "Keep this exact input");
    await page.reload();
    assert.equal((await savedAttempt(sends[0].clientUserMessageId)).key, original.key);
    await input.fill("New draft while retrying");
    await expect.poll(() => sends.length).toBe(2);
    assert.equal(sends[0].clientUserMessageId, sends[1].clientUserMessageId); assert.equal(turns, 1);
    assert.equal(sends[1].message, "Keep this exact input");
    await expect(page.locator("#message-submission-status")).toBeHidden();
    await expect(input).toHaveValue("New draft while retrying");
    await expect(page.getByRole("button", {name:"Dismiss message", exact:true})).toHaveText("×");
    await expect(page.getByRole("button", {name:"Dismiss message", exact:true})).toHaveAttribute("title", "Dismiss message");
    await page.getByRole("button", {name:"Dismiss message", exact:true}).click();
    // Dismissal changes presentation while the exact retry identity stays saved.
    assert.equal((await savedAttempt(sends[0].clientUserMessageId)).value.dismissed, true);
    await input.fill("Unconfirmed gateway error"); await page.locator("#message-send").click();
    // The untyped 502 remains uncertain after durable capture.
    await expect(input).toHaveValue("");
    await expect(page.locator("#message-receipts")).toContainText("Checking delivery…");
    assert.equal((await savedAttempt(sends[2].clientUserMessageId)).value.message, "Unconfirmed gateway error");
    await input.fill("New draft after gateway error");
    await expect.poll(() => sends.length).toBe(4);
    assert.equal(sends[2].clientUserMessageId,sends[3].clientUserMessageId);
    assert.equal(sends[3].message, "Unconfirmed gateway error");
    await expect(page.locator("#message-submission-status")).toBeHidden();
    await expect(input).toHaveValue("New draft after gateway error");
    await page.getByRole("button", {name:"Dismiss message", exact:true}).click();
    await input.fill("Observed before failure"); await page.locator("#message-send").click();
    await expect.poll(() => Boolean(releaseObserved)).toBe(true);
    await page.request.post(baseURL + "/fixture/refresh");
    await expect(page.locator("#transcript")).toContainText("Observed before failure");
    releaseObserved(); await expect(page.locator("#message-send")).toBeEnabled();
    await expect(page.locator("#message-receipts")).not.toContainText("Checking delivery…");
    await expect(page.locator("#message-submission-status")).toBeHidden();

    await expect(page.locator("#message-upload-controls .codex-upload-toggle")).toBeEnabled();
    await page.locator('#message-form input[type=file]').setInputFiles([
      {name:"first.txt", mimeType:"text/plain", buffer:Buffer.from("first")},
      {name:"second.txt", mimeType:"text/plain", buffer:Buffer.from("second")},
    ]);
    await expect(page.locator("#message-uploads .codex-attachment-detail").filter({hasText:"Ready"})).toHaveCount(2);
    const preparationFailed = page.waitForResponse(response => response.url().endsWith("/message") && response.status() === 500);
    await input.fill("Recover original attachment"); await page.locator("#message-send").click();
    await expect(page.locator("#message-receipts")).toContainText("Checking delivery…");
    const head = attachmentRecovery[0];
    assert.equal(head.body.attachmentIds.length, 2);
    assert.equal(head.condition, undefined);
    await input.fill("Send behind attachment recovery"); await page.locator("#message-send").click();
    await expect(page.locator("#message-receipts")).toContainText("Waiting to send");
    await input.fill("Draft survives attachment recovery");
    await preparationFailed;
    const refused = await page.waitForResponse(response => response.url().endsWith("/message") && response.status() === 503,
      {timeout:9000});
    assert.equal((await refused.json()).retryable, false);
    const owner = await page.locator("body").getAttribute("data-session-observation");
    assert.match(owner, /^[0-9a-f]{64}$/);
    for (const recovery of attachmentRecovery.slice(1)) {
      assert.deepEqual(recovery.body, {...head.body, retry:true});
      assert.equal(recovery.condition, `${owner}/${transcript.threadId}`);
    }
    // Cover the next backoff interval with the refused head still in place.
    await assert.rejects(page.waitForRequest(request => request.url().endsWith("/message"), {timeout:9000}), {name:"TimeoutError"});
    assert.equal(attachmentRecovery.length, 3);
    // The receipt format omits state for an unresolved attempt.
    assert.equal((await savedAttempt(head.body.clientUserMessageId)).value.state, undefined);
    await expect(page.locator("#message-receipts")).toContainText("Checking delivery…");
    await expect(page.locator("#message-receipts")).toContainText("Waiting to send");
    const successor = page.waitForRequest(request => request.url().endsWith("/message"));
    const text = head.body.message + "\n\nFixture attachment envelope";
    observedEntry = {kind:"userMessage", itemId:"attachment-recovery-observed", text, displayText:head.body.message,
      attachments:head.body.attachmentIds.map((id, index) => ({id, name:`file-${index}.txt`, state:"ready"})),
      clientUserMessageId:head.body.clientUserMessageId, clientUserMessageDigest:createHash("sha256").update(text).digest("hex")};
    await page.request.post(baseURL + "/fixture/refresh");
    const next = (await successor).postDataJSON();
    assert.equal(next.message, "Send behind attachment recovery");
    assert.equal(next.retry, false);
    assert.notEqual(next.clientUserMessageId, head.body.clientUserMessageId);
    await expect(page.locator("#message-receipts")).not.toContainText("Checking delivery…");
    await expect(input).toHaveValue("Draft survives attachment recovery");

    assert.equal(directoryReads.length, 0, "Unopened Files tab must not enumerate files");
    await input.fill("Draft retained while browsing files");
    const rootResponse = page.waitForResponse(response => response.url() === baseURL + "/api/sessions/example/directory?path=");
    await page.evaluate(() => {location.hash = "artifacts";});
    await expect(page.locator("#files")).toBeVisible();
    const root = await (await rootResponse).json();
    const tree = page.locator("#session-files"), rows = tree.locator(".session-file");
    await expect(rows).toHaveCount(root.entries.filter(entry => entry.kind === "file").length);
    const reports = tree.locator('[data-file-directory="reports"]');
    const directory = tree.locator('[data-file-directory="reports/deep"]');
    assert.deepEqual(directoryReads, [{path:"", cursor:null}], "First open must read only the root");
    await expect(reports).not.toHaveAttribute("open");
    await expect(directory).toHaveCount(0);
    await reports.locator("summary").click();
    await expect(directory).not.toHaveAttribute("open");
    assert.deepEqual(directoryReads.map(read=>read.path), ["", "reports"], "Opening reports must leave deep unloaded");
    await directory.locator("summary").click();
    const deepRows = directory.locator(".session-file");
    const top = directory.locator('[data-file-path="reports/deep/001.md"]');
    const loadMore = directory.getByRole("button", {name:"Load more", exact:true});
    const bottom=page.locator('.session-file a[href$="reports%2Fdeep%2F499.md"]');
    await expect(top).toBeVisible();
    await expect(bottom).toHaveCount(0);
    const firstPageCount = await deepRows.count();
    assert.deepEqual(directoryReads[2], {path:"reports/deep", cursor:null});
    while (await bottom.count() === 0 && await deepRows.count() < 500) {
      const count = await deepRows.count();
      await loadMore.click();
      await expect.poll(() => deepRows.count()).toBeGreaterThan(count);
    }
    const reportPaths = await deepRows.locator("a").evaluateAll(links => links.map(link => link.dataset.filePath));
    assert.equal(new Set(reportPaths).size, 500, "Paging must reach every report");
    assert.equal(reportPaths.length, 500, "Paging must not duplicate rows");
    assert(directoryReads.slice(3).every(read=>read.path === "reports/deep" && read.cursor));
    assert.equal(fileReads,0,"Listing must not read content before selection");
    await expect(bottom).toHaveText("499.md");
    assert.equal(await bottom.getAttribute("target"),null);
    await expect(bottom.locator("..")).not.toContainText("Registered");
    await expect(bottom.locator("..")).not.toContainText("Report 499");
    const pagesBefore=context.pages().length;
    await bottom.click();
    await expect(page.locator("#files-title")).toHaveText("reports/deep/499.md");
    await expect(page.locator("#files-content h1")).toHaveText("Original artifact bytes");
    assert.equal(context.pages().length,pagesBefore,"A plain file click must select inline");
    await expect(page.locator("#files-mode")).toHaveAttribute("aria-label","Show raw");
    const fetchedBeforeToggle=fileReads;
    await page.locator("#files-mode").click();
    await expect(page.locator("#files-content .cm-editor")).toBeVisible();
    await expect(page.locator("#files-mode")).toHaveAttribute("aria-label","Show preview");
    await page.locator("#files-copy").click();
    assert.equal(await page.evaluate(()=>navigator.clipboard.readText()),"# Original artifact bytes\r\n");
    assert.equal(fileReads,fetchedBeforeToggle,"Raw/Preview must reuse fetched bytes");
    const [artifactDownload]=await Promise.all([page.waitForEvent("download"),page.locator("#files-download").click()]);
    assert.equal(artifactDownload.url(),baseURL+"/api/sessions/example/file/download?artifact=reports%2Fdeep%2F499.md");
    assert.equal(artifactDownload.suggestedFilename(),"499.md");
    assert.equal(await fs.readFile(await artifactDownload.path(),"utf8"),"# Original artifact bytes\r\n");
    const [fileViewer]=await Promise.all([context.waitForEvent("page"),bottom.click({button:"middle"})]);
    await fileViewer.waitForLoadState();
    await expect(fileViewer.locator("#source-file-copy-content")).toBeEnabled();
    await fileViewer.close();await page.bringToFront();
    await expect(input).toHaveValue("Draft retained while browsing files");

    await page.locator('.session-file a[href$="preview.png"]').click();
    await expect(page.locator("#files-content img")).toBeVisible();
    await expect.poll(()=>page.locator("#files-content img").evaluate(image=>image.complete&&image.naturalWidth===1)).toBe(true);
    await expect(page.locator("#files-copy")).toBeDisabled();
    await page.locator('.session-file a[href$="passive.svg"]').click();
    await expect(page.locator("#files-content .cm-editor")).toBeVisible();
    await expect(page.locator("#files-mode")).toBeHidden();
    await expect(page.locator("#files-content svg")).toHaveCount(0);
    assert.equal(await page.evaluate(()=>window.passiveFileExecuted),undefined);

    holdFile=true;
    await top.click();
    await expect.poll(()=>Boolean(releaseFile)).toBe(true);
    await bottom.click();await expect(page.locator("#files-title")).toHaveText("reports/deep/499.md");
    await expect(page.locator("#files-content h1")).toHaveText("Original artifact bytes");
    releaseFile();await expect.poll(()=>oldFileDelivered).toBe(true);
    await expect(page.locator('#session-files a[aria-current]')).toHaveText("499.md");
    await expect(page.locator("#files-download")).toHaveAttribute("href",/499.md$/);

    await page.locator('.session-file a[href$="long.md"]').click();
    await expect(page.locator("#files-content h2")).toHaveCount(100);
    await directory.evaluate(node=>{node.open=false;});await directory.evaluate(node=>{node.open=true;});
    // Keep the scroll offset within the first page that Refresh loads.
    await tree.evaluate(node=>{node.scrollTop=200;});
    await page.locator(".files-view").evaluate(node=>{node.scrollTop=200;});
    const scrollBefore=await page.locator("#session-files").evaluate(node=>node.scrollTop);
    const contentScrollBefore=await page.locator(".files-view").evaluate(node=>node.scrollTop);
    assert(scrollBefore>0&&contentScrollBefore>0,"Both panes must scroll independently");
    const directoriesBefore=await page.locator("[data-file-directory]").evaluateAll(nodes=>nodes.map(node=>[node.dataset.fileDirectory,node.open]));
    const selectionBefore=await page.locator("#files-content h2").first().evaluate(node=>{
      window.retainedFileBody=node.closest(".source-file-body");
      const range=document.createRange();range.selectNodeContents(node);
      const selection=getSelection();selection.removeAllRanges();selection.addRange(range);return selection.toString();
    });
    const readsBeforeRefresh = directoryReads.length;
    await page.locator("#files-refresh").evaluate(node=>node.click());
    await expect.poll(()=>directoryReads.length).toBe(readsBeforeRefresh+3);
    assert.deepEqual(directoryReads.slice(readsBeforeRefresh).map(read=>read.path), ["", "reports", "reports/deep"]);
    assert(directoryReads.slice(readsBeforeRefresh).every(read=>read.cursor===null));
    await expect(page.locator("#files-status")).toBeHidden();
    await expect(loadMore).toBeVisible();
    await expect(deepRows).toHaveCount(firstPageCount);
    await expect(page.locator("#files-content-status")).toBeHidden();
    assert.equal(await page.locator("#session-files").evaluate(node=>node.scrollTop),scrollBefore);
    assert.equal(await page.locator(".files-view").evaluate(node=>node.scrollTop),contentScrollBefore);
    assert.equal(await page.evaluate(()=>getSelection().toString()),selectionBefore);
    assert(await page.evaluate(()=>document.querySelector("#files-content .source-file-body")===window.retainedFileBody));
    await expect(page.locator('#session-files a[aria-current]')).toHaveText("long.md");
    assert.deepEqual(await page.locator("[data-file-directory]").evaluateAll(nodes=>nodes.map(node=>[node.dataset.fileDirectory,node.open])),directoriesBefore);
    const rowsBeforeFailure = await rows.count();
    failFiles=true;await page.locator("#files-refresh").evaluate(node=>node.click());
    await expect(page.locator("#files-status")).toContainText("Session files could not be listed");
    await expect(directory.getByRole("button", {name:"Retry", exact:true})).toBeVisible();
    await expect(rows).toHaveCount(rowsBeforeFailure);
    await expect(page.locator("#files-title")).toHaveText("long.md");
    failFiles=false;await page.locator("#files-refresh").evaluate(node=>node.click());
    await expect(page.locator("#files-status")).toBeHidden();
    await page.setViewportSize({width:390,height:844});
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
    const treeBox=await page.locator("#session-files").boundingBox(),viewBox=await page.locator(".files-view").boundingBox();
    assert(viewBox.y>=treeBox.y+treeBox.height,"Narrow Files panes must stack");
    await page.setViewportSize({width:1440,height:850});
    missingFile="long.md";await page.locator("#files-refresh").evaluate(node=>node.click());
    await expect(tree.locator('[data-file-path="long.md"]')).toHaveCount(0);
    await expect(page.locator("#files-content-status")).toHaveText("File not found.");
    await expect(page.locator("#files-copy")).toBeDisabled();await expect(page.locator("#files-download")).toBeHidden();
    await expect(page.locator("#files-content")).toBeEmpty();
    await expect(input).toHaveValue("Draft retained while browsing files");

    await page.locator('[data-session-tab="team"]').click();
    const form = page.locator('[data-direct-team-form][data-action="add"]');
    await form.locator('[name="role"]').selectOption("implementer");
    await expect(form.locator('[name="effort"]')).toHaveValue("high");
    await form.evaluate(form => {form.requestSubmit(); form.requestSubmit();});
    await expect.poll(() => additions.length).toBe(1);
    await expect(form.getByRole("button", {name:"Add member"})).toBeDisabled();
    assert.deepEqual(additions[0], {action:"add", role:"implementer", model:"model-1", reasoningEffort:"high"});
    releaseAdd();
    await expect(form.getByRole("button", {name:"Add member"})).toBeEnabled();
    await expect(form.locator('[name="effort"]')).toHaveValue("high");
    await form.getByRole("button", {name:"Add member"}).click();
    await expect.poll(() => additions.length).toBe(2); assert.deepEqual(additions[1], additions[0]);
    await expect(form.locator('[name="effort"]')).toHaveValue("high");
    assert.deepEqual(dialogs, []); assert.deepEqual(errors, []);
  } finally { await browser.close(); }
})().catch(error => {console.error(error); process.exitCode = 1;});
