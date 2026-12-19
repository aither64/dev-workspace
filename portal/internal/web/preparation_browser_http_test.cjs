"use strict";
const assert = require("node:assert/strict");
const {runInNewContext} = require("node:vm");
const sessionPreparation = require("./static/preparation.js");
const {createRequestDraft, draftKey} = sessionPreparation;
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

async function managedNewHTTP(sensitive) {
  const origin = baseURL.replace(/^http:/, "https:");
  const get = (path, headers = {}) => fetch(baseURL + path, {headers});
  const sendManaged = (path, options = {}) => fetch(baseURL+path, {...options, headers: {Origin: origin, ...options.headers}});
  const expectResponse = async (response, status) => {
    const raw = await response.text();
    assert.equal(response.status, status, raw);
    assert.ok(!raw.includes("Sealed browser text"), "managed response disclosed the original request");
    return raw;
  };
  const page = await expectResponse(await get("/"), 200);
  assert.match(page, /value="codex"[^>]*selected/);
  assert.match(page, /value="snajpagent" data-fixed-provider="fixture-gateway"/);
  const shipped = await expectResponse(await get("/static/preparation.js?v=16"), 200);
  const context = {URLSearchParams, module: {exports: {}}};
  require("node:vm").runInNewContext(shipped, context);
  const {createRequestDraft, normalizeDraft} = context.module.exports;

  const requestId = id(1), saved = storage();
  const fields = {name:"managed", goal:"Sealed browser text", date:"2026-10-18", model:"fixture-model",
    effort:"low", sensitive:sensitive ? "true" : "", daybreak:"", team:"", catalogDigest:"", provider:"",
    browserNotificationsEnabled:false};
  const headers = {Accept:"application/json", "Content-Type":"application/x-www-form-urlencoded"};
  let accepted, frozenBody, calls = 0;
  const draftOptions = {storage:saved, randomUUID:()=>requestId, fields, fetch:async (path, options)=>{
    assert.equal(path, "/sessions", "managed recovery must confirm by exact POST");
    calls++;
    const response = await sendManaged(path, options);
    if (calls === 1) {
      frozenBody = options.body;
      accepted = JSON.parse(await expectResponse(response, 202));
      throw new Error("lost confirmation");
    }
    assert.equal(options.body, frozenBody);
    return response;
  }};
  const draft = createRequestDraft(draftOptions);
  draft.bindScope({id:id(78), url:`/uploads/d-${id(78)}`}); // empty ordinary scope survives editing
  assert.throws(() => draft.selectBackend("snajpagent", {provider:"fixture-gateway"}, 1));
  draft.selectBackend("snajpagent", {provider:"fixture-gateway", model:"fixture-model", effort:"low", automaticGoals:false});
  assert.equal(draft.draft.schema, 8);
  assert.equal(draft.draft.scope.id, id(78));
  await assert.rejects(draft.submit([id(79)],false));
  await assert.rejects(draft.submit([],false), /lost confirmation/);
  assert.equal(JSON.parse(saved.getItem(draftKey)).body, frozenBody);
  assert.equal(normalizeDraft(JSON.parse(saved.getItem(draftKey))).backend, "snajpagent");
  const parsed = new URLSearchParams(frozenBody);
  assert.equal(parsed.get("backend"), "snajpagent");
  assert.equal(parsed.get("provider"), "fixture-gateway");
  assert.equal(parsed.get("uploadScope"), "");
  assert.equal(parsed.get("automaticGoals"), "false");
  assert.equal(parsed.get("browserNotificationsEnabled"), "false");
  for (const field of ["piProviderDigest","team","catalogDigest","daybreak","attachmentIds"]) assert.ok(!parsed.has(field));
  assert.equal(accepted.backend,"snajpagent");
  assert.equal(accepted.requestId,requestId);
  assert.equal(accepted.url,`/creations/${requestId}/`);
  assert.equal(accepted.attempt,1);
  assert.equal(accepted.preparationAttempt,1);
  assert.equal(accepted.phase,"initializing");
  const assertDestinationAbsent = status => {
    assert.ok(!Object.hasOwn(status,"slug"));
    assert.ok(!Object.hasOwn(status,"canonicalUrl"));
  };
  assertDestinationAbsent(accepted);

  const endpoint = `/api/session-creations/${requestId}`;
  const proof = {"X-Workspace-Preparation-Receipt":accepted.receiptId};
  await expectResponse(await get(endpoint),404);
  await expectResponse(await get(endpoint,{"X-Workspace-Preparation-Receipt":"a".repeat(64)}),404);
  await expectResponse(await get(`/api/session-creations/${id(99)}`,proof),404);
  await expectResponse(await get(endpoint,{...proof, Origin:"https://another.invalid"}),404);
  for (const [field,value] of [["daybreak","true"],["piProviderDigest","a".repeat(64)],["team","solo"],
    ["attachmentIds",id(79)],["uploadScope",id(78)],["provider","openai"],["name",""]]) {
    const invalid = new URLSearchParams(frozenBody); invalid.set(field,value);
    await expectResponse(await sendManaged("/sessions",{method:"POST", headers, body:invalid}),400);
  }
  // An explicit goal opt-in is valid input but needs its own operator grant.
  // Use a fresh ID so this refusal cannot come from the original busy worker.
  const withGoals = new URLSearchParams(frozenBody);
  const goalRequestId = id(2);
  withGoals.set("clientRequestId", goalRequestId);
  withGoals.set("automaticGoals", "true");
  const goalRefusal = JSON.parse(await expectResponse(await sendManaged("/sessions",{method:"POST",headers,body:withGoals}),503));
  assert.equal(goalRefusal.code,"preparation_persistence_unconfirmed");
  assert.equal(goalRefusal.requestId,goalRequestId);
  await expectResponse(await sendManaged("/sessions",{method:"POST",headers:{...headers,Origin:"https://another.invalid"},body:frozenBody}),403);
  const rawPage = await expectResponse(await get(accepted.url),200);
  assert.match(rawPage,/data-preparation-backend="snajpagent"/);
  assert.ok(!rawPage.includes('id="creation-name-form"'));
  const readyState = async (state) => {
    for (let i=0; i<80; i++) {
      const result = await get(endpoint,proof);
      const raw = await result.text();
      assert.ok(!raw.includes("Sealed browser text"));
      if (result.ok) {
        const status = JSON.parse(raw);
        if (status.state !== "ready") assertDestinationAbsent(status);
        if (status.state === state) return status;
      }
      await new Promise(resolve => setTimeout(resolve,40));
    }
    assert.fail(`progress did not reach ${state}`);
  };
  await readyState("running");
  const counts = async () => (await get("/fixture/counts")).json();
  for (let i=0; i<80 && (await counts()).submits === 0; i++) {
    await new Promise(resolve => setTimeout(resolve,40));
  }
  const duringWork = await counts();
  assert.equal(duringWork.submits,1,"original worker did not acquire the destination");
  await readyState("running");
  const afterPoll = await counts();
  assert.equal(afterPoll.roots, duringWork.roots);
  assert.equal(afterPoll.lookups, duringWork.lookups);
  assert.ok(afterPoll.authority - duringWork.authority <= 3, "one running poll did unbounded authority work");
  const foreign = JSON.parse(await expectResponse(await get(endpoint,{...proof,"X-Fixture-Portal":"foreign"}),503));
  assert.deepEqual(foreign,{requestId:accepted.requestId,code:"preparation_status_busy",error:"Service Unavailable"});
  const whileBusy = await sendManaged("/sessions", {method:"POST", headers, body:frozenBody});
  const busy = JSON.parse(await expectResponse(whileBusy,503));
  assert.equal(busy.code, "preparation_persistence_unconfirmed");
  await expectResponse(await get("/fixture/release"),204);
  await readyState("paused");

  const secondTab = storage();
  secondTab.setItem(draftKey, saved.getItem(draftKey));
  const recovered = createRequestDraft({...draftOptions, storage:secondTab, randomUUID:()=>assert.fail("new ID on recovery")});
  assert.equal((await recovered.submit([],false)).receiptId,accepted.receiptId);
  assert.equal(recovered.clearAccepted(),accepted.url);
  const different = new URLSearchParams(frozenBody);
  different.set("goal","Changed browser text");
  await expectResponse(await sendManaged("/sessions",{method:"POST",headers,body:different}),409);
  const confirmation = await sendManaged("/sessions",{method:"POST",redirect:"manual",headers:{"Content-Type":headers["Content-Type"]},body:frozenBody});
  assert.equal(confirmation.status,303);
  assert.equal(confirmation.headers.get("location"),accepted.url);
  await expectResponse(await get("/fixture/disable"),204);
  assert.doesNotMatch(await expectResponse(await get("/"),200), /value="snajpagent"/);
  await expectResponse(await get("/fixture/codex-reserved"),204);
  if (sensitive) await expectResponse(await get("/fixture/codex-missing"),204);
  const paused = await readyState("paused");
  assert.equal(paused.canRetry,true,"issued retry remains passive when actions are off");
  const retry = body => sendManaged(endpoint+"/retry",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(body)});
  await expectResponse(await retry({receiptId:"a".repeat(64), attempt:1}),409);
  await expectResponse(await get("/fixture/hold-tracking"),204);
  assertDestinationAbsent(JSON.parse(await expectResponse(await retry({receiptId:accepted.receiptId, attempt:1}),202)));
  await readyState("paused");
  await expectResponse(await get("/fixture/verify-tracking-window"),204);
  await expectResponse(await get("/fixture/disable"),204);
  for (const [proof,readCode,retryCode] of [["tracking",200,409],["foreign",503,409],["issuance",503,503]]) {
    const custody = `/fixture/custody?proof=${proof}`;
    await expectResponse(await get(custody),204);
    const status = JSON.parse(await expectResponse(await get(endpoint,{"X-Workspace-Preparation-Receipt":accepted.receiptId}),readCode));
    assertDestinationAbsent(status);
    if (readCode === 200) assert.equal(status.canRetry,false);
    await expectResponse(await retry({receiptId:accepted.receiptId, attempt:1}),retryCode);
    await expectResponse(await get(custody+"&restore=true"),204);
  }
  const incomplete = await readyState("paused");
  assert.equal(incomplete.receiptId,accepted.receiptId);
  assert.equal(incomplete.attempt,1);
  assert.equal(incomplete.canRetry,true,"cold committed input can finish the original tracking");
  assertDestinationAbsent(JSON.parse(await expectResponse(await retry({receiptId:accepted.receiptId, attempt:1}),202)));
  const ready = await readyState("ready");
  assert.equal(ready.slug,"2026-10-18-managed");
  assert.equal(ready.canonicalUrl,"/2026-10-18-managed/");
  assert.equal(ready.requestId,accepted.requestId);
  assert.equal(ready.receiptId,accepted.receiptId);
  assert.equal(ready.attempt,accepted.attempt);
  assert.equal(ready.canRetry,false);

  const beforeProof = await counts();
  assert.deepEqual(JSON.parse(await expectResponse(await get(endpoint,proof),200)),ready);
  const finalCheck = (await counts()).authority - beforeProof.authority;
  assert.ok(finalCheck > 1, "Ready status must recheck the admitted authority");
  const script = /<script src="(\/static\/creation\.js\?v=\d+)"/.exec(rawPage)?.[1];
  assert.ok(script, "mounted progress document omitted creation.js");
  const progressScript = await expectResponse(await get(script),200);
  const reads = [], destinations = [], scheduled = [];
  const readDeadlines = new Set();
  const nextPoll = Promise.withResolvers();
  const elements = new Map();
  await runInNewContext(progressScript, {
    AbortController,
    sessionPreparation,
    document: {
      body: {dataset: {preparation: requestId, preparationBackend: "snajpagent",
        receiptId: accepted.receiptId, acceptedAt: accepted.startedAt}},
      getElementById(name) {
        if (name === "creation-name-form") return null;
        if (!elements.has(name)) elements.set(name,{addEventListener() {}, removeAttribute(name) { delete this[name]; }});
        return elements.get(name);
      },
    },
    window: {
      setTimeout(poll, delay) {
        if (delay === 10000) {
          readDeadlines.add(poll);
          return poll;
        }
        scheduled.push(delay);
        nextPoll.resolve(poll);
      },
      clearTimeout(deadline) { assert.ok(readDeadlines.delete(deadline)); },
      location: {replace: destination => destinations.push(destination)},
    },
    async fetch(path, options) {
      const request = {path, method: options.method ?? "GET", receipt: options.headers?.["X-Workspace-Preparation-Receipt"]};
      reads.push(request);
      const response = await fetch(baseURL + path, {...options, headers: {...options.headers,
        ...(reads.length === 1 ? {"X-Fixture-Progress-Deadline": String(finalCheck)} : {})}});
      request.status = response.status;
      request.body = await response.clone().text();
      return response;
    },
  });
  const poll = await nextPoll.promise;
  assert.equal(reads[0].status,503,"expired final proof must hold the status");
  assert.deepEqual(JSON.parse(reads[0].body),{error:"Service Unavailable"});
  assert.equal(elements.get("creation-retry").disabled,true);
  assert.deepEqual(destinations,[]);
  await poll();
  assert.deepEqual(reads.map(({path,method,receipt,status})=>[path,method,receipt,status]),[
    [endpoint,"GET",accepted.receiptId,503], [endpoint,"GET",accepted.receiptId,200],
  ]);
  assert.deepEqual(JSON.parse(reads[1].body),ready);
  assert.equal(readDeadlines.size,0);
  assert.deepEqual(scheduled,[1000]);
  assert.deepEqual(destinations,[ready.canonicalUrl]);

  await expectResponse(await retry({receiptId:accepted.receiptId, attempt:1}),409);
  const landing = await expectResponse(await get(ready.canonicalUrl),200);
  const scope = /data-conversation-scope="([0-9a-f]{64})"/.exec(landing)?.[1];
  assert.ok(scope,"existing protected landing issued a scope");
  await expectResponse(await get("/fixture/codex-clear"),204);
  await expectResponse(await get("/fixture/disable"),204);
  const stale = JSON.parse(await expectResponse(await get("/codex/conversations/2026-10-18-managed/thread/page",{"X-Workspace-Conversation-Scope":scope}),404));
  assert.equal(stale.code,"conversation_scope_retired");
  await expectResponse(await get("/fixture/revoke-read"),204);
  await expectResponse(await get(endpoint,proof),404);
  console.log("Managed shipped serializer, exact recovery, paused/cold progress, passive retry and protected landing passed");
}

(async () => {
  if (process.argv[3] === "snajpagent") {
    await managedNewHTTP(process.argv[4] === "true");
    return;
  }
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
