"use strict";
const assert = require("node:assert/strict");
const {createRequestDraft, draftKey} = require("./static/preparation.js");
const baseURL = process.argv[2];
const id = number => `00000000-0000-4000-8000-${String(number).padStart(12,"0")}`;
const storage = () => { const values = new Map(); return {
  getItem: key => values.get(key) ?? null, setItem: (key,value) => values.set(key,value), removeItem: key => values.delete(key),
}; };
const send = (path, options) => fetch(baseURL+path, {...options, headers: {...options.headers, Origin:baseURL}});
async function mountedWriterRecovery(mode) {
  const {chromium, expect} = require("@playwright/test");
  const browser = await chromium.launch({headless: true, channel: "chromium"});
  try {
    const page = await browser.newPage({ignoreHTTPSErrors: true});
    let stage = "first";
    const seen = [];
    await page.route(url => url.pathname === "/sessions" ||
      url.pathname.startsWith("/api/session-creations/") || url.pathname.startsWith("/creations/"), async route => {
      const request = route.request();
      const path = new URL(request.url()).pathname;
      const isDraftPost = path === "/sessions";
      const isPoll = path.startsWith("/api/session-creations/") && request.method() === "GET";
      let portal = "";
      if (stage === "observer" || stage === "progress") portal = "observer";
      if (stage === "recovery") {
        portal = isDraftPost || mode === "owner-only" ? "owner-recovery" : "observer";
        if (path.startsWith("/creations/") || request.headers()["x-workspace-preparation-receipt"]) portal = "observer";
      }
      const response = await route.fetch({ignoreHTTPSErrors: true, headers: {...request.headers(), "X-Fixture-Portal": portal}});
      if (isDraftPost || isPoll) {
        seen.push({stage, portal, path, body: request.postData(), status: response.status(),
          receipt: request.headers()["x-workspace-preparation-receipt"], json: await response.json()});
      }
      if (stage === "first" && isDraftPost) return route.abort("failed");
      return route.fulfill({response});
    });

    await page.goto(baseURL, {waitUntil: "domcontentloaded"});
    const form = page.locator("#new-session-form");
    await form.locator("[name=team]").selectOption("solo");
    await form.locator("[name=goal]").fill("Original mounted browser request");
    const attach = form.getByRole("button", {name: "Add attachments", exact: true});
    await expect(attach).toBeEnabled();
    await attach.click();
    const chooser = page.waitForEvent("filechooser");
    await form.getByRole("menuitem", {name: "Attach files", exact: true}).click();
    await (await chooser).setFiles({name: "writer-recovery.txt", mimeType: "text/plain", buffer: Buffer.from("actual writer recovery bytes")});
    await expect(form.locator("#creation-uploads .codex-attachment")).toContainText("Ready");
    await form.getByRole("button", {name: "Create session", exact: true}).click();
    const recover = page.locator("#new-session-recover");
    await expect(recover).toBeVisible();
    await expect.poll(() => seen.length).toBe(1);
    assert.equal(seen[0].status, 503);
    assert.equal(seen[0].json.code, "preparation_persistence_unconfirmed");
    const saved = () => page.evaluate(key => JSON.parse(sessionStorage.getItem(key)), draftKey);
    const original = await saved();
    assert.equal(original.body, seen[0].body);
    assert.equal(original.attachmentIds.length, 1);
    assert.equal(new URLSearchParams(original.body).get("uploadScope"), original.scope.id);
    assert.equal(seen[0].json.requestId, original.requestId);

    if (mode !== "owner-only") {
      stage = "observer";
      await recover.click();
      await expect.poll(() => seen.filter(entry => entry.stage === "observer").length).toBe(2);
      await expect(recover).toBeEnabled();
      const responses = seen.filter(entry => entry.stage === "observer");
      assert.deepEqual(responses.map(entry => entry.status), [503, 503]);
      assert(responses.every(entry => entry.json.code === "preparation_persistence_unconfirmed"));
      assert.deepEqual(await saved(), original);
      assert.equal(responses[1].body, original.body);
      await expect(form.locator("[name=goal]")).toBeDisabled();
      if (mode === "owner-loss") {
        assert.equal((await page.request.post(baseURL + "/fixture/cold")).status(), 204);
      }
    }

    stage = "recovery";
    await recover.evaluate(button => {
      button.click();
      button.dispatchEvent(new Event("click"));
    });
    await page.waitForURL(`**/creations/${original.requestId}/`);
    assert.equal(await saved(), null);
    const recovery = seen.filter(entry => entry.stage === "recovery" && !entry.receipt);
    if (mode === "owner-loss") {
      assert.equal(recovery[0].status, 200);
      assert.equal(recovery[0].json.state, "paused");
      assert.equal(recovery[0].json.attempt, 1);
      assert.equal(recovery.length, 1);
      const retry = page.locator("#creation-retry");
      await expect(retry).toBeVisible();
      await retry.click();
      await expect(page.locator("#creation-title")).toHaveText("Creating session");
    } else {
      assert.deepEqual(recovery.map(entry => entry.status), [503, 202]);
      assert.equal(recovery[1].body, original.body);
      const receipt = recovery[1].json.receiptId;
      await expect.poll(() => seen.some(entry => entry.portal === "observer" && entry.receipt === receipt &&
        entry.status === 200 && entry.json.state === "running")).toBe(true);
      await expect(page.locator("#creation-title")).toHaveText("Creating session");
    }
  } finally {
    await browser.close();
  }
}

(async () => {
  if (["observer-to-owner", "owner-only", "owner-loss"].includes(process.argv[3])) {
    await mountedWriterRecovery(process.argv[3]);
    return;
  }
  let number=0; const managed=process.argv[3]==="true";
  for (const provider of ["openai", "pool", ""]) {
      const automaticGoals = provider === "openai" ? undefined : provider === "pool";
      const requestID=id(++number), saved=storage(); let body;
      const options={storage:saved,randomUUID:()=>requestID,fields:{name:"",goal:"Browser admission request",date:"2026-10-18",
        provider,model:"model-solo",effort:"high",team:managed?"solo":"",catalogDigest:managed?"a".repeat(64):"",sensitive:"true",browserNotificationsEnabled:false,
        ...(automaticGoals === undefined ? {} : {automaticGoals})},
        fetch:async (path,options)=>{ if(options.method==="POST")body=options.body; return send(path,options); }};
      const draft=createRequestDraft(options);
      const accepted=await draft.submit([],managed);
      assert.equal(accepted.requestId,requestID); assert.equal(accepted.state,"running");
      assert.equal(new URLSearchParams(body).get("provider"),provider || null);
      assert.equal(new URLSearchParams(body).get("automaticGoals"),automaticGoals === undefined ? null : String(automaticGoals));
      const replay=await send("/sessions",{method:"POST",headers:{Accept:"application/json","Content-Type":"application/x-www-form-urlencoded"},body});
      assert.equal(replay.status,202,await replay.text());
      const recovered=createRequestDraft({...options,randomUUID:()=>assert.fail("replacement identity")});
      assert.equal((await recovered.submit([],managed)).receiptId,accepted.receiptId);
      const post=async values=>{
        const response=await send("/sessions",{method:"POST",headers:{Accept:"application/json","Content-Type":"application/x-www-form-urlencoded"},body:values.toString()});
        return [response.status,await response.text()];
      };
      const changed=new URLSearchParams(body);changed.set("provider",provider==="openai"?"pool":"openai");
      assert.equal((await post(changed))[0],409,"changed provider must conflict with saved request");
      const changedGoal=new URLSearchParams(body);changedGoal.set("automaticGoals",String(automaticGoals !== true));
      assert.equal((await post(changedGoal))[0],409,"changed goal consent must conflict with saved request");
      const duplicate=new URLSearchParams(body);duplicate.set("provider","openai");duplicate.append("provider","pool");
      assert.deepEqual((await post(duplicate)).map((v,i)=>i?v.includes("duplicate session request field"):v),[400,true]);
      const unknown=new URLSearchParams(body);unknown.set("unexpectedBrowserField","true");
      assert.deepEqual((await post(unknown)).map((v,i)=>i?v.includes("unknown session request field"):v),[400,true]);
      const invalid=new URLSearchParams(body);invalid.set("provider","missing-provider");
      assert.equal((await post(invalid))[0],400,"unconfigured providers must stay rejected");
  }
  console.log("Shipped browser serializer -> real HTTP admission/replay: 3 provider and absent/true/false goal-choice cases passed");
})().catch(error=>{console.error(error);process.exitCode=1;});
