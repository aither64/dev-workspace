"use strict";
const assert = require("node:assert/strict");
const {chromium, expect} = require("@playwright/test");
const baseURL = process.argv[2];

(async () => {
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const context = await browser.newContext({ignoreHTTPSErrors: true,
      permissions: ["clipboard-read", "clipboard-write"]});
    const page = await context.newPage(), errors = [], attempts = [];
    page.on("pageerror", error => errors.push(error.message));
    const accountScope = "a".repeat(64);
    let count = 3, consumed = false, resetCreditsVisible = true;
    let credits = {hasCredits: true, unlimited: false, balance: "12.5"};
    const snapshot = () => ({windows: [{windowDurationMins: 10080, usedPercent: 20, resetsAt: 1900000000},
      {windowDurationMins: 300, usedPercent: 35, resetsAt: 1900000300}],
      updatedAt: Date.now(), credits,
      accountScope, canReset: true, ...(resetCreditsVisible ? {rateLimitResetCredits: {availableCount: count, credits: [
        {id: "reset-1", title: "Available fixture reset", resetType: "codexRateLimits", status: consumed ? "redeemed" : "available", expiresAt: Math.floor(Date.now() / 1000) + 86400},
        {id: "reset-2", title: "Expired fixture reset", resetType: "codexRateLimits", status: "available", expiresAt: 1},
        {id: "reset-3", title: "Unknown fixture reset", resetType: "unknown", status: "available", expiresAt: null},
      ]}} : {})});
    // Every account read and mutation is intercepted. This fixture never uses a live reset.
    let mockedScopedLimits = false, mockedProviderLimits = false, rawSessionReads = 0, releaseInitialCatalog, holdInitialCatalog = true;
    await context.route(url=>url.pathname==="/api/codex-providers",async route=>{const query=new URL(route.request().url()).searchParams;
      if(query.get("memberSession")&&holdInitialCatalog){holdInitialCatalog=false;await new Promise(resolve=>{releaseInitialCatalog=resolve;});}
      return route.fulfill({json:{
      providers:[{id:"openai",label:"Subscription"},{id:"pool",label:"Pool"}],active:"pool",default:"openai",inherited:false,
      session:query.get("session")||"",...(query.get("memberSession")?{memberCounts:{session:query.get("memberSession"),identity:query.get("memberIdentity"),state:"known",counts:{openai:2,pool:0},rosterRevision:"4",bindingRevision:"7",generation:"b".repeat(64)}}:{})}});});
    await context.route(url=>["/api/sessions/example/provider","/codex/conversations/example/provider"].includes(url.pathname),route=>{
      mockedScopedLimits=true;
      const common={threadId:"thread-1",generation:"fixture-generation",providerId:"openai",providerLabel:"Subscription",observedAt:new Date().toISOString(),
        usage:{state:"available",metrics:{windows:snapshot().windows,credits}}};
      assert(!Object.hasOwn(common,"accountScope"));
      return route.fulfill({json:common});
    });
    await context.route(url => url.pathname === "/api/codex-limits", async route => {
      const url=new URL(route.request().url()),id=url.searchParams.get("provider")||"openai";
      if(url.searchParams.has("session"))rawSessionReads++;
      if(id==="openai")mockedProviderLimits=true;
      await route.fulfill({json:{...snapshot(),provider:{id,label:id==="openai"?"Subscription":"Pool"},
        ...(id==="pool"?{canReset:false,accountScope:"b".repeat(64),rateLimitResetCredits:null}:{})}});
    });
    await context.route("**/api/codex-limits/reset", route => {
      attempts.push(route.request().postDataJSON());
      if (!consumed) {
        consumed = true; count--;
        return route.fulfill({status: 503, json: {error: "Fixture lost acknowledgement"}});
      }
      return route.fulfill({json: {outcome: "alreadyRedeemed"}});
    });
    await page.goto(baseURL + "/example/");
    await expect.poll(()=>typeof releaseInitialCatalog).toBe("function");
    await expect(page.locator("[data-provider-card]")).toHaveCount(0);
    await expect(page.locator("#codex-limits-panel").getByRole("heading",{name:"Provider and limits",exact:true})).toBeVisible();
    await expect(page.getByRole("button",{name:"Account details",exact:true})).toBeVisible();
    await expect(page.locator(".codex-limits-toggle")).not.toHaveAttribute("hidden","");
    releaseInitialCatalog();
    await expect.poll(() => mockedScopedLimits && mockedProviderLimits).toBe(true);
    assert.equal(rawSessionReads,0,"session uses the common provider read and native provider-ID details");
    const archiveAction=page.getByRole("button",{name:"Archive session",exact:true}),sessionActions=page.getByRole("button",{name:"More session actions",exact:true}),sessionActionPopover=page.locator("#session-actions");
    await expect(archiveAction).toBeVisible();
    await sessionActions.click();await expect(sessionActionPopover).toBeVisible();
    await expect(sessionActionPopover.getByRole("button",{name:"Fork session",exact:true})).toBeVisible();
    await expect(sessionActionPopover.getByRole("button",{name:"Delete session",exact:true})).toBeVisible();
    await page.keyboard.press("Escape");await expect(sessionActions).toBeFocused();
    await archiveAction.click();
    await expect(page.locator("#archive-session-dialog")).toBeVisible();
    await page.locator("#archive-session-dialog").getByRole("button",{name:"Cancel",exact:true}).click();await expect(archiveAction).toBeFocused();
    const primaryCard=page.locator('[data-provider-card="openai"]'),primaryPanel=primaryCard;
    await expect(page.locator("[data-provider-card]")).toHaveCount(1);await expect(page.locator('[data-provider-card="pool"]')).toHaveCount(0);
    await expect(primaryCard).toContainText("2 members");await expect(primaryCard).not.toContainText("Selected member");
    await expect(primaryCard.locator(".provider-route-dot")).toHaveAttribute("title","Selected member's provider");
    await expect(primaryPanel).toContainText("13 credits");
    await expect(primaryPanel).toContainText("3 resets");
    const summaryLayout = await primaryPanel.evaluate(panel => {
      const account=panel.querySelector(".provider-card-account"),credits=panel.querySelector(".provider-card-credits"),resets=panel.querySelector(".provider-card-resets"),usage=panel.querySelector(".provider-card-limits"),next=panel.nextElementSibling;
      const accountStyle=getComputedStyle(account),panelStyle=getComputedStyle(panel),usageReset=usage.querySelector(".limits-reset");
      return {tag:panel.tagName,creditsTop:credits.getBoundingClientRect().top,usageBottom:usage.getBoundingClientRect().bottom,
        resetsTop:resets.getBoundingClientRect().top,weight:getComputedStyle(credits).fontWeight,
        accountDisplay:accountStyle.display,accountWrap:accountStyle.flexWrap,accountFits:account.scrollWidth<=account.clientWidth,
        separator:getComputedStyle(resets,"::before").content,hasNext:Boolean(next),panelMarginTop:panelStyle.marginTop,
        panelPaddingTop:panelStyle.paddingTop,panelBorderTop:panelStyle.borderTopWidth,usageResetInWindow:usageReset?.parentElement===usage};
    });
    assert.equal(summaryLayout.tag,"SECTION");assert.equal(summaryLayout.weight,"400");
    assert(summaryLayout.creditsTop>=summaryLayout.usageBottom,JSON.stringify(summaryLayout));
    assert(Math.abs(summaryLayout.resetsTop-summaryLayout.creditsTop)<=1,JSON.stringify(summaryLayout));
    assert.equal(summaryLayout.accountDisplay,"flex");assert.equal(summaryLayout.accountWrap,"wrap");assert.equal(summaryLayout.accountFits,true);
    assert.match(summaryLayout.separator,/·/);assert.equal(summaryLayout.hasNext,false);assert.equal(summaryLayout.panelMarginTop,"0px");assert.equal(summaryLayout.panelPaddingTop,"0px");assert.equal(summaryLayout.panelBorderTop,"0px");
    assert.equal(summaryLayout.usageResetInWindow,true);
    const accountState = () => primaryPanel.locator(".provider-card-account").evaluate(account => {
      const credits=account.querySelector(".provider-card-credits"),resets=account.querySelector(".provider-card-resets");
      return {hidden:account.hidden,creditsHidden:credits.hidden,resetsHidden:resets.hidden,separator:getComputedStyle(resets,"::before").content};
    });
    const originalCredits=credits;
    credits=undefined;await page.reload();await expect(primaryPanel).toContainText("3 resets");
    let isolated=await accountState();assert.equal(isolated.creditsHidden,true);assert.equal(isolated.resetsHidden,false);assert.doesNotMatch(isolated.separator,/·/);
    credits=originalCredits;resetCreditsVisible=false;await page.reload();await expect(primaryPanel).toContainText("13 credits");
    isolated=await accountState();assert.equal(isolated.creditsHidden,false);assert.equal(isolated.resetsHidden,true);assert.doesNotMatch(isolated.separator,/·/);
    credits=undefined;await page.reload();isolated=await accountState();assert.equal(isolated.hidden,true);assert.doesNotMatch(isolated.separator,/·/);
    credits=originalCredits;resetCreditsVisible=true;await page.reload();await expect(primaryPanel).toContainText("13 credits");await expect(primaryPanel).toContainText("3 resets");
    const detailsButton = page.getByRole("button", {name: "Account details", exact: true});
    await expect(detailsButton).toHaveText("");
    assert.equal(await detailsButton.locator("svg").count(), 1);
    await page.getByRole("button", {name: "Account details", exact: true}).click();
    const dialog = page.locator("#codex-limits-dialog");
    await expect(dialog).toBeVisible();
    await expect(dialog.locator("[data-provider-select] option")).toHaveCount(2);
    await expect(dialog.locator('[data-provider-select] option[value="pool"]')).toHaveText("Pool");
    await dialog.locator("[data-provider-select]").selectOption("openai");
    await expect(dialog).toContainText("Credits: 13");
    await expect(dialog).toContainText("Expires");
    await dialog.getByRole("button", {name: "Close", exact: true}).click();
    for (const [balance, expected] of [["1234.567890123456", "1,235"], [null, "Available"]]) {
      credits = {hasCredits: true, unlimited: false, balance};
      await page.reload();
      await expect(primaryPanel).toContainText(balance == null ? "Credits available" : `${expected} credits`);
      await detailsButton.click(); await dialog.locator("[data-provider-select]").selectOption("openai"); await expect(dialog).toContainText(`Credits: ${expected}`);
      await dialog.getByRole("button", {name: "Close", exact: true}).click();
    }
    credits = {hasCredits: true, unlimited: true};
    await page.reload(); await expect(primaryPanel).toContainText("Unlimited credits");
    await detailsButton.click(); await dialog.locator("[data-provider-select]").selectOption("openai"); await expect(dialog).toContainText("Unlimited credits");
    await page.setViewportSize({width:390, height:844});
    await expect(dialog.locator('[data-limit-duration="300"]')).toContainText('65% left');
    await expect(dialog.locator('[data-limit-duration="10080"]')).toContainText('80% left');
    await expect(dialog.locator('time')).toHaveCount(2);
    await dialog.getByRole("button", {name:"Close", exact:true}).click();
    await page.locator(".codex-limits-toggle").click();await expect(page.locator("#codex-limits-panel")).toBeVisible();
    assert.equal(await primaryPanel.locator(".provider-card-account").evaluate(account=>account.scrollWidth<=account.clientWidth),true);
    await detailsButton.click();
    await dialog.locator("[data-provider-select]").selectOption("openai");
    await expect(dialog.locator('[data-limit-duration="300"]')).toBeVisible();
    await page.setViewportSize({width:1280, height:900});
    await expect(dialog.getByRole("button", {name: "Use reset…"}).nth(0)).toBeDisabled();
    const available = dialog.locator(".reset-credit").filter({hasText: "Available fixture reset"}).getByRole("button");
    let staleConfirmations=0;
    const rejectStale=prompt=>{staleConfirmations++;void prompt.dismiss();};
    page.on("dialog",rejectStale);
    await available.evaluate(button=>{window.staleResetButton=button;});
    await dialog.locator("[data-provider-select]").selectOption("openai");
    await page.evaluate(()=>window.staleResetButton.click());
    assert.equal(attempts.length,0);assert.equal(staleConfirmations,0);
    await available.evaluate(button=>{window.staleResetButton=button;});
    await dialog.locator("[data-provider-select]").selectOption("pool");
    await page.evaluate(()=>window.staleResetButton.click());
    assert.equal(attempts.length,0);assert.equal(staleConfirmations,0);
    await dialog.locator("[data-provider-select]").selectOption("openai");
    page.off("dialog",rejectStale);
    // Two already-open pages share the native lock and durable pending record.
    const peer = await context.newPage();
    await peer.goto(baseURL + "/example/");
    await expect(peer.locator('[data-provider-card="openai"]')).toContainText("3 resets");
    await peer.evaluate(() => new Promise(resolve => {
      navigator.locks.request(`workspace-portal.reset-attempt.${location.origin}`, async () => {
        resolve(); await new Promise(release => {window.releaseResetLock = release;});
      });
    }));
    await page.bringToFront();
    await available.click();
    await expect(page.locator("[data-reset-status]")).toHaveText("A reset attempt is already running in another tab.");
    assert.equal(attempts.length,0);
    await peer.evaluate(() => window.releaseResetLock());
    await Promise.all([page.waitForEvent("dialog").then(prompt => prompt.dismiss()), available.click()]);
    await expect(available).toBeEnabled(); assert.equal(attempts.length, 0);
    await Promise.all([page.waitForEvent("dialog").then(prompt => prompt.accept()), available.click()]);
    await expect(page.locator("[data-reset-status]")).toHaveText("Fixture lost acknowledgement");
    assert.equal(attempts.length, 1);
    await peer.bringToFront();
    await peer.getByRole("button", {name:"Account details", exact:true}).click();
    await peer.locator("#codex-limits-dialog [data-provider-select]").selectOption("openai");
    await expect(peer.getByRole("button", {name:"Retry saved attempt", exact:true})).toBeEnabled();
    for (const button of await peer.locator("#codex-limits-dialog").getByRole("button", {name:"Use reset…"}).all()) await expect(button).toBeDisabled();
    const savedReset=await page.evaluate(()=>JSON.parse(localStorage.getItem(`workspace-portal.reset-attempt.${location.origin}`)));
    assert.deepEqual(savedReset,{id:attempts[0].idempotencyKey,creditId:attempts[0].creditId,accountScope:attempts[0].accountScope});
    await peer.close(); await page.bringToFront();
    await page.reload();
    // The provider overview exists only after the async app has mounted and its raw read completed.
    await expect(primaryPanel).toContainText("2 resets");
    assert.deepEqual(await page.evaluate(()=>JSON.parse(localStorage.getItem(`workspace-portal.reset-attempt.${location.origin}`))),savedReset);
    await detailsButton.click();await expect(dialog).toBeVisible();await dialog.locator("[data-provider-select]").selectOption("openai");
    await expect(dialog.getByRole("button", {name: "Retry saved attempt"})).toBeEnabled();
    await dialog.getByRole("button", {name: "Retry saved attempt"}).click();
    await expect(page.locator("[data-reset-status]")).toHaveText("This reset attempt already completed.");
    assert.equal(attempts.length, 2); assert.deepEqual(attempts[1], attempts[0]);
    assert.equal(attempts[0].creditId, "reset-1");
    assert.equal(attempts[0].accountScope,accountScope,"only guarded raw account scope reaches the reset POST");
    await expect(primaryPanel).toContainText("2 resets");
    await dialog.getByRole("button", {name: "Close", exact: true}).click();

    const input = page.locator("#message-form textarea");
    await input.fill("Existing text ");
    await page.evaluate(() => navigator.clipboard.writeText("native clipboard text"));
    await input.focus(); await page.keyboard.press("Control+End"); await page.keyboard.press("Control+V");
    await expect(input).toHaveValue("Existing text native clipboard text");
    assert.equal(await page.evaluate(() => {
      const data = new DataTransfer();
      data.items.add(new File([new Uint8Array([137, 80, 78, 71])], "image.png", {type: "image/png"}));
      return document.querySelector("#message-form textarea").dispatchEvent(new ClipboardEvent("paste", {clipboardData: data, bubbles: true, cancelable: true}));
    }), false, "binary paste is handled as files");
    await expect(page.locator("#message-uploads")).toContainText("image-1.png");
    await expect(page.locator("#message-uploads")).toContainText("1 file");
    await expect(input).toHaveValue("Existing text native clipboard text");
    const pasteImage = (field, bytes) => field.evaluate((field, bytes) => {
      const data = new DataTransfer(); data.items.add(new File([new Uint8Array(bytes)], "image.png", {type: "image/png"}));
      return field.dispatchEvent(new ClipboardEvent("paste", {clipboardData: data, bubbles: true, cancelable: true}));
    }, bytes);
    assert.equal(await pasteImage(input, [137, 80, 78, 71, 2]), false);
    await expect(page.locator("#message-uploads")).toContainText("image-2.png");
    await expect(page.locator("#message-uploads .codex-attachment")).toHaveCount(2);
    assert.equal(await page.evaluate(() => {
      const data = new DataTransfer(); data.setData("text/plain", "mixed native text");
      data.items.add(new File(["binary file"], "clipboard.bin", {type: "application/octet-stream"}));
      return document.querySelector("#message-form textarea").dispatchEvent(new ClipboardEvent("paste", {clipboardData: data, bubbles: true, cancelable: true}));
    }), true, "mixed paste leaves native text handling enabled");
    await expect(page.locator("#message-uploads")).toContainText("clipboard-1.bin");
    await expect(page.locator("#message-uploads")).toContainText("3 files");

    // The index uses the same upload handler before a session exists. Uploads
    // reach only the disposable server; every session creation POST is mocked.
    let creationBody, releaseChunk;
    const draftWrites = [];
    context.on("request", request => {
      if (new URL(request.url()).pathname.startsWith("/uploads/d-") && request.method() !== "GET") {
        draftWrites.push(request.method());
      }
    });
    await page.route("**/sessions", route => {
      creationBody = route.request().postData();
      return route.fulfill({status: 503, json: {error: "Fixture creation remains pending"}});
    });
    await page.route("**/api/session-creations/*", route => route.fulfill({status: 404, json: {error: "Not found"}}));
    await page.route("**/uploads/d-*/**", async route => {
      if (route.request().method() === "PATCH" && !releaseChunk) {
        await new Promise(resolve => { releaseChunk = resolve; });
      }
      await route.continue();
    });
    await page.goto(baseURL + "/");
    const creationForm = page.locator("#new-session-form");
    const goal = creationForm.locator("[name=goal]");
    const createButton = creationForm.getByRole("button", {name: "Create session", exact: true});
    const creationFiles = page.locator("#creation-uploads");
    await expect(creationForm.getByRole("button", {name: "Add attachments"})).toBeEnabled();
    await goal.fill("Existing text ");
    await page.evaluate(() => navigator.clipboard.writeText("initial clipboard text"));
    await goal.focus(); await page.keyboard.press("Control+End"); await page.keyboard.press("Control+V");
    await expect(goal).toHaveValue("Existing text initial clipboard text");
    await page.keyboard.press("Control+Z");
    await expect(goal).toHaveValue("Existing text ");
    assert.equal(await goal.evaluate(field => {
      const data = new DataTransfer();
      data.items.add(new File([new Uint8Array([137, 80, 78, 71])], "image.png", {type: "image/png"}));
      return field.dispatchEvent(new ClipboardEvent("paste", {clipboardData: data, bubbles: true, cancelable: true}));
    }), false, "initial binary paste is handled as files");
    await expect(creationFiles.locator(".codex-attachment")).toHaveCount(1);
    await expect(creationFiles).toContainText("image-1.png");
    await expect.poll(() => Boolean(releaseChunk)).toBe(true);
    await expect(createButton).toBeDisabled();
    await expect(goal).toHaveValue("Existing text ");
    releaseChunk();
    await expect(creationFiles).toContainText("Ready");
    assert.equal(await pasteImage(goal, [137, 80, 78, 71, 2]), false);
    await expect(creationFiles).toContainText("image-2.png");
    assert.equal(await goal.evaluate(field => {
      const data = new DataTransfer(); data.setData("text/plain", "mixed initial text");
      data.items.add(new File(["initial binary file"], "initial.bin", {type: "application/octet-stream"}));
      return field.dispatchEvent(new ClipboardEvent("paste", {clipboardData: data, bubbles: true, cancelable: true}));
    }), true, "initial mixed paste preserves native text handling");
    await expect(creationFiles.locator(".codex-attachment")).toHaveCount(3);
    await expect(creationFiles.locator(".codex-attachment-detail")).toHaveText([/Ready/, /Ready/, /Ready/]);
    await goal.fill("");
    assert.equal(await goal.getAttribute("required"), null, "file-only initial requests are valid");
    await expect(createButton).toBeEnabled();
    const scope = await creationForm.locator("[name=uploadScope]").inputValue();
    const selectedIDs = await page.evaluate(scope => JSON.parse(
      sessionStorage.getItem(`workspace-portal.upload-draft.${scope}`)).map(file => file.id), scope);
    assert.equal(selectedIDs.length, 3); assert.equal(new Set(selectedIDs).size, 3);
    await page.reload();
    await expect(creationFiles.locator(".codex-attachment")).toHaveCount(3);
    await expect(creationFiles.locator(".codex-attachment-detail")).toHaveText([/Ready/, /Ready/, /Ready/]);
    await expect(goal).toHaveValue("");
    await expect(createButton).toBeEnabled();
    await expect(creationForm.locator("[name=uploadScope]")).toHaveValue(scope);
    assert.equal(await pasteImage(goal, [137, 80, 78, 71, 3]), false);
    await expect(creationFiles).toContainText("image-3.png");
    await expect(creationFiles.locator(".codex-attachment-detail")).toHaveText([/Ready/, /Ready/, /Ready/, /Ready/]);
    const restored = await page.evaluate(scope => JSON.parse(sessionStorage.getItem(`workspace-portal.upload-draft.${scope}`)), scope);
    assert.deepEqual(restored.map(file => file.name), ["image-1.png", "image-2.png", "initial-1.bin", "image-3.png"]);
    assert.deepEqual(restored.slice(0, 3).map(file => file.id), selectedIDs);
    for (const [index, file] of restored.filter(file => file.sourceName === "image.png").entries()) {
      const response = await page.request.get(baseURL + file.downloadUrl);
      assert.equal(response.status(), 200);
      assert.deepEqual([...await response.body()], index === 0 ? [137, 80, 78, 71] : [137, 80, 78, 71, index + 1]);
    }
    await createButton.click();
    await expect.poll(() => Boolean(creationBody)).toBe(true);
    const frozenCreationBody = creationBody;
    const submitted = new URLSearchParams(frozenCreationBody);
    assert.equal(submitted.get("goal"), ""); assert.equal(submitted.get("uploadScope"), scope);
    assert.deepEqual(submitted.getAll("attachmentIds"), restored.map(file => file.id));
    await expect(page.locator("#new-session-progress")).toHaveText("Fixture creation remains pending");
    await expect(goal).toBeDisabled(); await expect(createButton).toBeDisabled();
    const writesBeforeLockedPaste = draftWrites.length;
    await goal.evaluate(field => {
      const data = new DataTransfer(); data.items.add(new File(["locked"], "locked.bin"));
      field.dispatchEvent(new ClipboardEvent("paste", {clipboardData: data, bubbles: true, cancelable: true}));
    });
    await expect(creationFiles.locator(".codex-attachment")).toHaveCount(4);
    await page.reload();
    await expect(page.locator("#new-session-recovery")).toBeVisible();
    await expect(goal).toBeDisabled(); await expect(createButton).toBeDisabled();
    assert.equal(await page.evaluate(() => JSON.parse(sessionStorage.getItem(
      "workspace-portal.creation-draft")).body), frozenCreationBody);
    assert.equal(creationBody, frozenCreationBody, "recovery reuses the exact submitted body");
    assert.equal(draftWrites.length, writesBeforeLockedPaste, "locked recovery cannot upload more files");
    // Configured provider cards reuse the same details dialog and never mutate routes.
    const cardEffects=[];
    page.on("request",request=>{if(request.method()==="POST" && /\/(?:codex-providers|settings|worker-provider)/.test(new URL(request.url()).pathname))cardEffects.push(request.url());});
    const configured=[{id:"openai",label:"Subscription"},{id:"pool",label:"Pool"}];
    await context.route(url=>url.pathname==="/api/codex-providers",route=>{const query=new URL(route.request().url()).searchParams;return route.fulfill({json:{providers:[...configured,configured[0]],active:"pool",default:"pool",inherited:true,session:query.get("session")||"",workerOverrides:true,
      ...(query.get("memberSession")?{memberCounts:{session:query.get("memberSession"),identity:query.get("memberIdentity"),state:"known",counts:{openai:1,pool:2},rosterRevision:"5",bindingRevision:"8",generation:"c".repeat(64)}}:{})}});});
    await context.route(url=>url.pathname==="/api/codex-limits" && url.searchParams.has("provider"),route=>{
      const id=new URL(route.request().url()).searchParams.get("provider");
      return route.fulfill({json:{provider:{id,label:configured.find(provider=>provider.id===id).label},updatedAt:Date.now(),
        ...(id==="openai"?{windows:[{windowDurationMins:300,usedPercent:90}],credits:{hasCredits:true,balance:"0"},
          rateLimitResetCredits:{availableCount:3,credits:[{status:"available",resetType:"codexRateLimits",expiresAt:Math.floor(Date.now()/1000)+4*86400}]}}:
          {metrics:{keyQuotas:[{remaining_value:250,limit_type:"tokens",limit_window:"day"}]}})}});
    });
    await page.goto(baseURL+"/example/");
    const subscriptionCard=page.locator('[data-provider-card="openai"]'),poolCard=page.locator('[data-provider-card="pool"]');
    const subscriptionPanel=subscriptionCard,poolPanel=poolCard;
    await expect(page.locator("[data-provider-card]")).toHaveCount(2);
    await expect(subscriptionCard).toContainText("10% remaining");await expect(subscriptionCard).toContainText("1 member");await expect(subscriptionCard).not.toContainText("Selected member");
    await expect(subscriptionCard.locator(".provider-route-dot")).toHaveAttribute("aria-label","Selected member's provider");
    await expect(subscriptionPanel).toContainText("0 credits");await expect(subscriptionPanel).toContainText("3 resets (4d)");
    await expect(subscriptionPanel.locator("meter")).toHaveAttribute("data-urgency","critical");
    await expect(subscriptionPanel.locator(".provider-card-resets")).toHaveAttribute("data-urgency","warning");
    await expect(subscriptionPanel.locator(".provider-card-resets")).toHaveAttribute("title",/Earliest reported expiry.*incomplete/);
    await expect(poolPanel).toContainText("250 tokens");await expect(poolPanel).not.toContainText("unavailable");
    for(const width of [1280,390]) {
      await page.setViewportSize({width,height:844});
      if(width===390){await page.locator(".codex-limits-toggle").click();await expect(page.locator("#codex-limits-panel")).toBeVisible();}
      await expect(subscriptionCard).toBeVisible();await expect(poolCard).toBeVisible();
      await page.getByRole("button",{name:"Account details",exact:true}).click();
      await dialog.locator("[data-provider-select]").selectOption("openai");
      await expect(dialog).toBeVisible();await expect(dialog.locator("#codex-limits-title")).toContainText("Subscription");
      await expect(dialog).toContainText("Credits: 0");await expect(dialog).toContainText("Earliest reported expiry");
      await dialog.getByRole("button",{name:"Close",exact:true}).click();
      if(width===390){await page.locator(".codex-limits-toggle").click();await expect(page.locator("#codex-limits-panel")).toBeVisible();}
      await page.getByRole("button",{name:"Account details",exact:true}).click();await dialog.locator("[data-provider-select]").selectOption("pool");await expect(dialog.locator("#codex-limits-title")).toContainText("Pool");
      await expect(dialog).toContainText("250 of Not reported remaining");
      await expect(dialog).not.toContainText("Reset information is unavailable");
      await dialog.getByRole("button",{name:"Close",exact:true}).click();
      assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
    }
    assert.deepEqual(cardEffects,[]);assert.equal(attempts.length,2,"card views never redeem resets");
    assert.deepEqual(errors, []);
  } finally { await browser.close(); }
})().catch(error => {console.error(error); process.exitCode = 1;});
