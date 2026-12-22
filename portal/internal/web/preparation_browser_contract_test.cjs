"use strict";
const assert = require("node:assert/strict");
const helpers = require("./static/preparation.js");
const {preparationProgress, ignorePreparationStatus, createNameSelection} = require("./static/creation.js");
const {creationCLICommand, planSessionDraftKey, storeCreationDraft, loadCreationDraft, automaticGoalsCreationFields, restoreAutomaticGoalsCreation, createSessionClient} = require("./static/app.js");
const id = "00000000-0000-4000-8000-000000000001";
const otherID = "00000000-0000-4000-8000-000000000002";
const scope = {id: otherID, url: `/uploads/d-${otherID}`};
const attachment = "00000000-0000-4000-8000-000000000003";
const fields = {name: "", goal: "  Literal <script>request</script>\n", date: "2026-10-03", team: "delegated",
  catalogDigest: "a".repeat(64), model: "", effort: ""};
const status = {requestId: id, receiptId: "f".repeat(64), attempt: 1, url: `/creations/${id}/`,
  state: "running", phase: "naming", initialRequest: fields.goal, startedAt: "2026-10-03T10:00:00Z"};
const storage = () => {
  const values = new Map();
  return {values, getItem: key => values.get(key) ?? null, setItem: (key, value) => values.set(key, value), removeItem: key => values.delete(key)};
};
const response = (value, code = 200) => ({ok: code >= 200 && code < 300, status: code, json: async () => value});
module.exports = async () => {
  let cases = 0;
  const test = async (name, fn) => { await fn(); cases++; };
  await test("provider edits survive draft restoration, frozen submission and recovery", async () => {
    const saved=storage(), bodies=[];
    const options={storage:saved,fields:{...fields,provider:""},randomUUID:()=>id,
      fetch:async (_,request)=>{if(request.method!=="POST")return response({},404);bodies.push(request.body);if(bodies.length===1)throw new Error("lost reply");return response(status,202);}};
    const draft=helpers.createRequestDraft(options);
    draft.update({provider:"pool"});
    assert.equal(draft.draft.provider,"pool");
    const restored=helpers.createRequestDraft({...options,fields:{...fields,provider:"openai"},randomUUID:()=>assert.fail("changed identity")});
    assert.equal(restored.draft.provider,"pool");
    await assert.rejects(restored.submit([],true),/lost reply/);
    assert.equal(new URLSearchParams(bodies[0]).get("provider"),"pool");
    const locked=helpers.createRequestDraft({...options,fields:{...fields,provider:"openai"},randomUUID:()=>assert.fail("changed identity")});
    await locked.submit([],true);
    assert.equal(locked.draft.provider,"pool");assert.equal(bodies[0],bodies[1]);
    const inherited=helpers.createRequestDraft({...options,storage:storage()});
    inherited.update({provider:"openai"});inherited.update({provider:""});
    assert.equal(inherited.draft.provider,"");
    assert.equal(helpers.normalizeDraft({...inherited.draft,schema:2,provider:undefined}).provider,"");
    assert.equal(helpers.normalizeDraft({...inherited.draft,provider:"../foreign"}),null);
  });
  await test("provider-aware envelopes upgrade old drafts without changing frozen bytes", async () => {
    const saved=storage();
    const draft=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>id,fetch:async()=>{throw Error("lost");}});
    assert.equal(draft.draft.schema,3);
    const legacy={...draft.draft,schema:2}; delete legacy.provider;
    saved.setItem(helpers.draftKey,JSON.stringify(legacy));
    const restored=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>assert.fail("new identity"),fetch:async()=>{throw Error("lost");}});
    assert.equal(restored.draft.schema,3); assert.equal(restored.draft.provider,"");
    await assert.rejects(restored.submit([],true),/lost/);
    const frozen={...restored.draft,schema:2}; delete frozen.provider;
    saved.setItem(helpers.draftKey,JSON.stringify(frozen));
    const recovered=helpers.createRequestDraft({storage:saved,fields,fetch:async()=>assert.fail("network during restore")});
    assert.equal(recovered.draft.schema,3); assert.equal(recovered.draft.body,frozen.body);
    assert.equal(recovered.draft.requestId,frozen.requestId);
    assert.equal(helpers.normalizeDraft({...draft.draft,schema:3,provider:undefined}),null);
    assert.equal(helpers.normalizeDraft({...draft.draft,schema:4}),null);
  });
  await test("sensitive request retries keep the exact private choice", async () => {
    const saved = storage(); const bodies = [];
    const options = {storage: saved, fields: {...fields, sensitive: "true"}, randomUUID: () => id,
      fetch: async (_url, request) => { if (request.method !== "POST") return response({}, 404); bodies.push(request.body); if (bodies.length === 1) throw new Error("lost response"); return response(status, 202); }};
    await assert.rejects(helpers.createRequestDraft(options).submit([], true), /lost response/);
    const recovered = helpers.createRequestDraft({...options, fields: {...fields, sensitive: ""}});
    await recovered.submit([], true);
    assert.equal(bodies.length, 2); assert.equal(bodies[0], bodies[1]);
    assert.equal(new URLSearchParams(bodies[1]).get("sensitive"), "true");
  });
  await test("exact catalog rejection restores editable text/settings/uploads across reload", async () => {
    const saved = storage(), initial = {...fields, name:"retained-name", model:"exact-model", effort:"xhigh", sensitive:"true", browserNotificationsEnabled:false};
    const rejection = {code:"preparation_catalog_stale",requestId:id,catalogDigest:fields.catalogDigest,error:"Catalog changed"};
    let firstBody;
    const first = helpers.createRequestDraft({storage:saved,fields:initial,randomUUID:()=>id,fetch:async (_,options)=>{
      firstBody=options.body;return response(rejection,409);
    }});
    first.bindScope(scope);saved.setItem(`workspace-portal.upload-draft.${scope.id}`,"retained-file-selection");
    await assert.rejects(first.submit([attachment],true),error=>error.catalogRejected===true);
    assert.equal(first.draft.body,null);assert(first.draft.catalogRejected);
    for (const [key,value] of Object.entries(initial)) assert.equal(first.draft[key],value,key);
    assert.deepEqual(first.draft.scope,scope);assert.equal(first.draft.requestId,id);
    const next = helpers.createRequestDraft({storage:saved,fields:{...fields,catalogDigest:"b".repeat(64)},randomUUID:()=>assert.fail("new ID"),fetch:async (_,options)=>{
      const body=new URLSearchParams(options.body);assert.equal(body.get("catalogDigest"),"b".repeat(64));
      assert.equal(body.get("goal"),initial.goal);assert.equal(body.get("model"),initial.model);
      assert.deepEqual(body.getAll("attachmentIds"),[attachment]);return response(status,202);
    }});
    // The existing form confirmation updates only the reviewed catalog identity.
    next.update({catalogDigest:"b".repeat(64)});await next.submit([attachment],true);
    assert.equal(saved.getItem(`workspace-portal.upload-draft.${scope.id}`),"retained-file-selection");
    assert.notEqual(next.draft.body,firstBody);assert.equal(next.draft.requestId,id);
  });
  await test("an old frozen rejection unlocks only after GET 404 and exact POST rejection", async () => {
    const saved=storage();let body;
    const first=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>id,fetch:async (_,options)=>{body=options.body;throw Error("lost");}});
    await assert.rejects(first.submit([],true));const calls=[];
    const next=helpers.createRequestDraft({storage:saved,fields:{...fields,catalogDigest:"b".repeat(64)},fetch:async (url,options)=>{
      calls.push(url);if(url!=="/sessions")return response({},404);
      assert.equal(options.body,body);return response({code:"preparation_catalog_stale",requestId:id,catalogDigest:fields.catalogDigest},409);
    }});
    await assert.rejects(next.submit(),error=>error.catalogRejected===true);
    assert.deepEqual(calls,[`/api/session-creations/${id}`,"/sessions"]);assert.equal(next.draft.body,null);
  });
  await test("generic or mismatched catalog errors never unlock an uncertain request", async () => {
    for(const rejection of [{error:"catalog digest is stale; reload the form"},{code:"preparation_catalog_stale",requestId:otherID,catalogDigest:fields.catalogDigest},
      {code:"preparation_catalog_stale",requestId:id,catalogDigest:"b".repeat(64)}]) {
      const request=helpers.createRequestDraft({storage:storage(),fields,randomUUID:()=>id,fetch:async()=>response(rejection,409)});
      await assert.rejects(request.submit([],true));assert.notEqual(request.draft.body,null);assert(!request.draft.catalogRejected);
    }
    const saved=storage();const request=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>id,fetch:async()=>{
      saved.setItem=()=>{};return response({code:"preparation_catalog_stale",requestId:id,catalogDigest:fields.catalogDigest},409);
    }});
    await assert.rejects(request.submit([],true),/storage/);assert.notEqual(request.draft.body,null);
    assert.notEqual(JSON.parse(saved.getItem(helpers.draftKey)).body,null);
  });
  await test("only the unaccepted matching Pi digest rejection reopens the original draft", async () => {
    const oldDigest = "b".repeat(64), currentDigest = "c".repeat(64);
    for (const [provider, changes, httpStatus] of [
      ["", {}, 409], ["codex-lb", {}, 409], ["openai", {}, 409],
      ["openai", {requestId: otherID}, 409], ["openai", {piProviderDigest: currentDigest}, 409],
      ["openai", {piProviderDigest: undefined}, 409], ["openai", {}, 503],
    ]) {
      const saved = storage(), bodies = [];
      const options = {storage: saved, randomUUID: () => id,
        fields: {...fields, backend: "pi", provider, piProviderDigest: oldDigest, model: "fixture", effort: "high"},
        fetch: async (_url, request) => {
          if (request.method !== "POST") return response({}, 404);
          bodies.push(request.body);
          if (bodies.length === 1) return response({requestId: id, code: "preparation_pi_settings_stale",
            piProviderDigest: oldDigest, ...changes}, httpStatus);
          return response({...status, backend: "pi"}, 202);
        }};
      const original = helpers.createRequestDraft(options);
      original.bindScope(scope);
      if (provider === "openai") original.update({daybreak: "true"});
      const exact = httpStatus === 409 && Object.keys(changes).length === 0;
      await assert.rejects(original.submit([attachment], true), error => Boolean(error.piSettingsStale) === exact);
      const reopened = helpers.createRequestDraft({...options, randomUUID: () => assert.fail("changed identity")});
      assert.equal(reopened.draft.body, exact ? null : bodies[0]);
      assert.equal(reopened.draft.piProviderDigest, oldDigest);
      assert.deepEqual(reopened.draft.scope, scope);
      if (exact) {
        reopened.update({piProviderDigest: currentDigest});
        await reopened.submit([attachment], true);
        const expected = new URLSearchParams(bodies[0]);
        expected.set("piProviderDigest", currentDigest);
        assert.equal(bodies[1], expected.toString());
      } else {
        assert.throws(() => reopened.update({piProviderDigest: currentDigest}), /Recover the saved request/);
        await reopened.submit();
        assert.equal(bodies[1], bodies[0]);
      }
    }
  });
  for (const provider of ["openai", "fixture-gateway"]) {
    await test(`Snajpagent enrollment refusal for ${provider} is editable only on a matching 409`, async () => {
      const message = provider === "openai" ? "Sign in to Codex for Snajpagent, or choose the gateway." :
        "Sign in to Codex for Snajpagent to start this session.";
      for (const [requestId, code] of [[id, 409], [otherID, 409], [id, 503]]) {
        const draft = helpers.createRequestDraft({storage: storage(), fields: {...fields, name: "fixture"},
          randomUUID: () => id, fetch: async () => response({requestId, code: "preparation_provider_rejected",
            error: message}, code)});
        draft.selectBackend("snajpagent", {provider, model: "fixture", effort: "high"});
        draft.bindScope(scope);
        const exact = requestId === id && code === 409;
        await assert.rejects(draft.submit([attachment], false, true), error =>
          error.message === message && Boolean(error.providerRejected) === exact);
        assert.equal(draft.draft.body === null, exact);
        assert.equal(draft.draft.requestId, id);
        assert.equal(draft.draft.provider, provider);
        assert.equal(draft.draft.goal, fields.goal);
        assert.deepEqual(draft.draft.scope, scope);
      }
    });
  }
  await test("blank and custom names freeze before nonblocking POST", async () => {
    for (const name of ["", "Custom_name"]) {
      const saved = storage(); let posted;
      const request = helpers.createRequestDraft({storage: saved, fields: {...fields, name}, randomUUID: () => id,
        fetch: async (url, options) => {
          posted = options.body;
          assert.equal(url, "/sessions");
          assert.equal(JSON.parse(saved.getItem(helpers.draftKey)).body, posted);
          return response(status, 202);
        }});
      await request.submit([], true);
      const body = new URLSearchParams(posted);
      assert.equal(body.get("name"), name); assert.equal(body.get("goal"), fields.goal);
      assert.deepEqual(body.getAll("model"), [""]); assert.deepEqual(body.getAll("effort"), [""]);
      assert.equal(request.clearAccepted(), status.url); assert.equal(saved.getItem(helpers.draftKey), null);
    }
  });
  await test("missing storage, denied reads, no-op writes and readback failures fail closed", async () => {
    for (const saved of [undefined, {...storage(), getItem() { throw Error("denied"); }},
      {...storage(), setItem() {}}, {...storage(), setItem() {}, getItem() { return null; }}]) {
      assert.throws(() => helpers.createRequestDraft({storage: saved, fields, randomUUID: () => id, fetch: () => assert.fail("POST")}), /storage/);
    }
    const saved = storage(); let calls = 0;
    const request = helpers.createRequestDraft({storage: saved, fields, randomUUID: () => id, fetch: () => {calls++;}});
    saved.setItem = () => {};
    await assert.rejects(request.submit([], true), /storage/); assert.equal(calls, 0);
    assert.notEqual(request.draft.body, null);
  });
  await test("lost response reload recovers before catalog or uploads", async () => {
    const saved = storage(), calls = [];
    let originalBody;
    const first = helpers.createRequestDraft({storage: saved, fields: {...fields, model:"exact-model", effort:"xhigh"}, randomUUID: () => id,
      fetch: async (url, options) => { originalBody = options.body; throw Error("response lost"); }});
    first.bindScope(scope);
    await assert.rejects(first.submit([attachment], true), /response lost/);
    const second = helpers.createRequestDraft({storage: saved, fields: {...fields, goal:"edited", catalogDigest:"b".repeat(64)}, randomUUID: () => assert.fail("new ID"),
      legacyStorage: () => assert.fail("attempted recovery consulted shared uploads"),
      fetch: async (url, options) => { calls.push([url, options]); return response(status); }});
    assert.equal(second.draft.body, originalBody);
    assert.throws(() => second.update({goal:"different"}), /Recover/);
    assert.throws(() => second.bindScope(scope), /bind/);
    await second.submit([otherID], true);
    assert.deepEqual(calls.map(([url]) => url), [`/api/session-creations/${id}`]);
    assert.equal(second.draft.goal, fields.goal); assert.equal(second.draft.model, "exact-model");
    assert.equal(second.draft.catalogDigest, "a".repeat(64));
    assert.deepEqual(second.draft.attachmentIds, [attachment]);
  });
  await test("404 retries exact serialized body and never unlocks attempted ID", async () => {
    const saved = storage(); let firstBody;
    let request = helpers.createRequestDraft({storage: saved, fields, randomUUID: () => id,
      fetch: async (_, options) => { firstBody = options.body; throw Error("lost"); }});
    await assert.rejects(request.submit([], true), /lost/);
    const calls = [];
    request = helpers.createRequestDraft({storage: saved, fields: {...fields, team:"different"}, randomUUID: () => otherID,
      fetch: async (url, options) => {
        calls.push([url, options]);
        return url === "/sessions" ? response({error:"still unavailable"}, 503) : response({}, 404);
      }});
    await assert.rejects(request.submit(), /still unavailable/);
    assert.deepEqual(calls.map(([url]) => url), [`/api/session-creations/${id}`, "/sessions"]);
    assert.equal(calls[1][1].body, firstBody); assert.equal(request.draft.requestId, id);
    assert.throws(() => request.update({name:"new"}), /Recover/);
  });
  await test("50-file attempted draft survives reload and 404 recovery with exact body and cleanup", async () => {
    const ids = Array.from({length:50}, (_,i) => `00000000-0000-4000-8000-${String(i+100).padStart(12,"0")}`);
    const saved = storage(); let firstBody;
    const original = helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>id,
      fetch:async (_,options)=>{firstBody=options.body;throw Error("lost response");}});
    original.bindScope(scope);
    saved.setItem(`workspace-portal.upload-draft.${scope.id}`,JSON.stringify(ids.map(id=>({id,state:"ready"}))));
    await assert.rejects(original.submit(ids,true),/lost response/);
    assert.deepEqual(new URLSearchParams(firstBody).getAll("attachmentIds"),ids);
    const calls=[];
    const restored=helpers.createRequestDraft({storage:saved,fields:{...fields,goal:"changed"},randomUUID:()=>assert.fail("new identity"),
      fetch:async (url,options)=>{calls.push([url,options]);return url==="/sessions" ? response(status,202) : response({},404);}});
    assert.deepEqual(restored.draft.attachmentIds,ids);assert.equal(restored.draft.body,firstBody);
    await restored.submit();
    assert.deepEqual(calls.map(([url])=>url),[`/api/session-creations/${id}`,"/sessions"]);
    assert.equal(calls[1][1].body,firstBody);assert.equal(restored.draft.requestId,id);
    assert.equal(restored.draft.accepted.receiptId,status.receiptId);
    assert.equal(restored.clearAccepted(),status.url);
    assert.equal(saved.getItem(helpers.draftKey),null);assert.equal(saved.getItem(`workspace-portal.upload-draft.${scope.id}`),null);
  });
  await test("51-file, duplicate, malformed and body-mismatched drafts are rejected", async () => {
    const ids=Array.from({length:51},(_,i)=>`00000000-0000-4000-8000-${String(i+100).padStart(12,"0")}`);
    for(const invalid of [ids,[ids[0],ids[0]],["invalid"]]) {
      const request=helpers.createRequestDraft({storage:storage(),fields,randomUUID:()=>id,fetch:()=>assert.fail("invalid POST")});
      request.bindScope(scope);await assert.rejects(request.submit(invalid,true),/snapshot is invalid/);
      assert.equal(helpers.normalizeDraft(request.draft),null);
    }
    const saved=storage();
    const request=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>id,fetch:async()=>{throw Error("lost");}});
    request.bindScope(scope);await assert.rejects(request.submit(ids.slice(0,50),true),/lost/);
    const mismatched=request.draft;
    mismatched.attachmentIds.reverse();
    saved.setItem(helpers.draftKey,JSON.stringify(mismatched));
    assert.equal(helpers.normalizeDraft(mismatched),null);
    assert.throws(()=>helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>assert.fail("replacement")}),/unreadable/);
  });
  await test("only an exact request-bound persistence 503 permits frozen POST repair", async () => {
    for (const failure of [
      {requestId:otherID,code:"preparation_persistence_unconfirmed"},
      {requestId:id,code:"different"}, {code:"preparation_persistence_unconfirmed"},
      {requestId:id,code:"preparation_persistence_unconfirmed",http:409},
    ]) {
      const saved=storage();let calls=[];
      const request=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>id,
        fetch:async(url,options)=>{calls.push([url,options]);if(url==="/sessions")throw Error("lost");return response(failure,failure.http||503);}});
      await assert.rejects(request.submit([],true),/lost/);calls=[];
      const old=saved.getItem(helpers.draftKey);
      await assert.rejects(request.submit());
      assert.deepEqual(calls.map(([url])=>url),[`/api/session-creations/${id}`]);
      assert.equal(saved.getItem(helpers.draftKey),old);assert.throws(()=>request.update({goal:"new"}),/Recover/);
    }
    const saved=storage();let calls=[],healthy=false;
    const pending={requestId:id,code:"preparation_persistence_unconfirmed",error:"not yet confirmed"};
    const request=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>id,fetch:async(url,options)=>{
      calls.push([url,options]);return healthy ? response(status,202) : response(pending,503);
    }});
    request.bindScope(scope);await assert.rejects(request.submit([attachment],true),/not yet/);
    const frozen=request.draft.body;
    await assert.rejects(request.submit(),/not yet/);
    assert.deepEqual(calls.map(([url])=>url),["/sessions",`/api/session-creations/${id}`,"/sessions"]);
    assert.equal(calls[2][1].body,frozen);assert.deepEqual(request.draft.attachmentIds,[attachment]);
    healthy=true;await request.submit();assert.equal(request.draft.accepted.receiptId,status.receiptId);
  });
  await test("stale 409 and missing status preserve the original envelope and selection", async () => {
    const saved=storage(),calls=[];
    saved.setItem(`workspace-portal.upload-draft.${scope.id}`,JSON.stringify([{id:attachment,name:"original.txt",state:"ready"}]));
    const request=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>id,fetch:async(url,options)=>{
      calls.push([url,options]);return url==="/sessions" ? response({error:"catalog digest is stale; reload the form"},409) : response({},404);
    }});
    request.bindScope(scope);await assert.rejects(request.submit([attachment],true),/catalog/);
    const bytes=[...saved.values.entries()],frozen=request.draft.body;
    await assert.rejects(request.submit(),/catalog/);
    assert.deepEqual([...saved.values.entries()],bytes);
    assert.equal(calls.at(-1)[1].body,frozen);assert.equal(request.draft.requestId,id);
    assert.throws(()=>request.update({catalogDigest:"b".repeat(64)}),/Recover/);
    assert.throws(()=>request.bindScope({id:attachment,url:`/uploads/d-${attachment}`}),/bind/);
  });
  await test("a separate tab uses current fields and new scope without adopting old bytes", async () => {
    const oldStorage=storage(),newStorage=storage();let complete=false;
    oldStorage.setItem(`workspace-portal.upload-draft.${scope.id}`,"original file selection");
    const original=helpers.createRequestDraft({storage:oldStorage,fields,randomUUID:()=>id,
      fetch:async(url)=>{if(complete)return response(status);throw Error("unknown outcome");}});
    original.bindScope(scope);await assert.rejects(original.submit([attachment],true),/unknown/);
    const oldBytes=[...oldStorage.values.entries()],oldBody=original.draft.body;
    const fresh=helpers.createRequestDraft({storage:newStorage,fields:{...fields,goal:"",catalogDigest:"b".repeat(64)},randomUUID:()=>otherID,
      legacyStorage:()=>assert.fail("separate tab read old uploads"),fetch:()=>assert.fail("separate draft auto submitted")});
    fresh.bindScope({id:attachment,url:`/uploads/d-${attachment}`});
    assert.notEqual(fresh.draft.requestId,original.draft.requestId);assert.notEqual(fresh.draft.scope.id,original.draft.scope.id);
    assert.equal(fresh.draft.catalogDigest,"b".repeat(64));assert.equal(fresh.draft.goal,"");assert.equal(fresh.draft.body,null);
    assert.deepEqual(fresh.draft.attachmentIds,[]);assert.deepEqual([...oldStorage.values.entries()],oldBytes);
    const freshBytes=[...newStorage.values.entries()];complete=true;await original.submit();
    assert.deepEqual([...newStorage.values.entries()],freshBytes);assert.equal(original.draft.body,oldBody);
    assert.equal(oldStorage.getItem(`workspace-portal.upload-draft.${scope.id}`),"original file selection");
  });
  await test("a restored attempted draft is preserved rather than forced into a new identity", async () => {
    const saved=storage();const original=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>otherID,fetch:async()=>{throw Error("lost");}});
    await assert.rejects(original.submit([],true),/lost/);const bytes=saved.getItem(helpers.draftKey);
    const restored=helpers.createRequestDraft({storage:saved,fields:{...fields,catalogDigest:"b".repeat(64)},randomUUID:()=>assert.fail("forced UUID"),fetch:()=>assert.fail("auto submission")});
    assert.equal(restored.draft.requestId,otherID);assert.equal(saved.getItem(helpers.draftKey),bytes);
  });
  await test("double-click shares one request and acceptance", async () => {
    const saved = storage(); let complete, count = 0;
    const request = helpers.createRequestDraft({storage: saved, fields, randomUUID: () => id,
      fetch: async () => { count++; return new Promise(resolve => {complete = resolve;}); }});
    const a = request.submit([], true), b = request.submit([], true);
    assert.equal(a, b); assert.equal(count, 1);
    complete(response(status, 202)); await a; await b;
  });
  await test("legacy unsubmitted drafts migrate and separate tabs own scopes", async () => {
    const a = storage(), b = storage(), old = storage();
    old.setItem("workspace-portal.creation-upload-scope",JSON.stringify(scope));
    old.setItem(`workspace-portal.upload-draft.${scope.id}`,JSON.stringify([{name:"previous.txt"}]));
    const oldBytes = [...old.values.entries()];
    a.setItem(helpers.draftKey, JSON.stringify({...fields, name:"saved", model:"retained", effort:"high"}));
    const first = helpers.createRequestDraft({storage:a, fields, randomUUID:()=>id,legacyStorage:()=>old});
    const second = helpers.createRequestDraft({storage:b, fields, randomUUID:()=>otherID,
      legacyStorage:()=>assert.fail("fresh draft consulted shared uploads")});
    assert(first.draft.migratedUploads); assert(!first.draft.scope);
    assert(!second.draft.migratedUploads);
    assert.deepEqual([...old.values.entries()],oldBytes);
    const reloaded = helpers.createRequestDraft({storage:a,fields,legacyStorage:()=>assert.fail("migrated draft consulted shared uploads")});
    assert(reloaded.draft.migratedUploads);
    const empty = storage();empty.setItem(helpers.draftKey,JSON.stringify(fields));
    assert(!helpers.createRequestDraft({storage:empty,fields,randomUUID:()=>id,legacyStorage:()=>storage()}).draft.migratedUploads);
    first.bindScope({id:attachment, url:`/uploads/d-${attachment}`}); second.bindScope({id, url:`/uploads/d-${id}`});
    assert.equal(first.draft.name,"saved"); assert.equal(first.draft.model,"retained");
    assert.notEqual(first.draft.requestId,second.draft.requestId);
    assert.notEqual(first.draft.scope.id,second.draft.scope.id);
    assert.notEqual(first.draft.scope.id,scope.id); assert.notEqual(second.draft.scope.id,scope.id);
    assert(!a.values.has("workspace-portal.creation-upload-scope"));
  });
  await test("attachment-only body keeps ordered IDs and per-request scope", async () => {
    const saved = storage(); let body;
    const request = helpers.createRequestDraft({storage:saved, fields:{...fields, goal:""}, randomUUID:()=>id,
      fetch:async (_, options)=>{body = new URLSearchParams(options.body); return response(status,202);}});
    request.bindScope(scope); await request.submit([attachment,id],true);
    assert.equal(body.get("goal"),""); assert.equal(body.get("uploadScope"),scope.id);
    assert.deepEqual(body.getAll("attachmentIds"),[attachment,id]);
    assert.equal(JSON.parse(saved.getItem(helpers.draftKey)).scope.id,scope.id);
  });
  await test("acceptance and storage cleanup must both be verified", async () => {
    const saved = storage(); let count = 0;
    const request = helpers.createRequestDraft({storage:saved, fields, randomUUID:()=>id,
      fetch:async()=>{count++;return response(status,202);}});
    assert.throws(()=>request.clearAccepted(),/not been confirmed/);
    request.bindScope(scope);
    saved.setItem(`workspace-portal.upload-draft.${scope.id}`,"selected files");
    await request.submit([attachment],true);
    const remove = saved.removeItem; saved.removeItem = () => {};
    assert.throws(()=>request.clearAccepted(),/storage/);
    assert.equal(request.draft.requestId,id); assert.equal(request.draft.accepted.receiptId,status.receiptId);
    assert(saved.getItem(helpers.draftKey)); assert(saved.getItem(`workspace-portal.upload-draft.${scope.id}`));
    saved.removeItem = remove; await request.submit(); assert.equal(count,1);
    assert.equal(request.clearAccepted(),status.url);
    assert.equal(saved.getItem(`workspace-portal.upload-draft.${scope.id}`),null);
  });
  await test("removal readback failure retains recoverable identity", async () => {
    const saved = storage();
    const request = helpers.createRequestDraft({storage:saved, fields, randomUUID:()=>id, fetch:async()=>response(status,202)});
    await request.submit([],true);
    const get = saved.getItem; let removed = false;
    saved.removeItem = key => {saved.values.delete(key);removed=true;};
    saved.getItem = key => {if(removed) throw Error("blocked"); return get(key);};
    assert.throws(()=>request.clearAccepted(),/storage/);
    assert.equal(request.draft.requestId,id);
    assert.equal(JSON.parse(saved.values.get(helpers.draftKey)).requestId,id);
  });
  await test("wrong receipts and unsafe preparation URLs cannot be accepted", async () => {
    for (const changes of [{requestId:otherID},{receiptId:"wrong"},{attempt:0},
      ...["https://evil.test/",`//evil.test/creations/${id}/`,`/creations/${otherID}/`,`/creations/${id}/?next=evil`,`/creations/%30${id.slice(1)}/`,`javascript:alert(1)`].map(url=>({url}))]) {
      const saved = storage();
      const request = helpers.createRequestDraft({storage:saved, fields, randomUUID:()=>id, fetch:async()=>response({...status,...changes},202)});
      await assert.rejects(request.submit([],true),/identity/);
      assert.equal(request.draft.accepted,null); assert(saved.getItem(helpers.draftKey));
    }
  });
  await test("malformed attempted draft is never replaced or resubmitted", async () => {
    const saved = storage();
    const request = helpers.createRequestDraft({storage:saved, fields, randomUUID:()=>id,fetch:async()=>{throw Error("lost");}});
    await assert.rejects(request.submit([],true));
    const bad = request.draft; bad.body += "&goal=second";
    saved.setItem(helpers.draftKey,JSON.stringify(bad));
    assert.throws(()=>helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>otherID}),/unreadable/);
    assert.equal(JSON.parse(saved.getItem(helpers.draftKey)).requestId,id);
  });
  await test("explicit settings remain exact and half-pairs fail before POST", async () => {
    const saved = storage(); let called = false;
    const request = helpers.createRequestDraft({storage:saved,fields:{...fields,model:"exact",effort:""},randomUUID:()=>id,
      fetch:()=>{called=true;}});
    await assert.rejects(request.submit([],true),/both/); assert(!called); assert.equal(request.draft.body,null);
    request.update({effort:"low"});
    assert.equal(request.draft.model,"exact");
  });
  await test("progress phases, attempts, raw text and accepted time", async () => {
    const identity = {requestId:id,receiptId:status.receiptId,startedAt:status.startedAt};
    for (const [phase,label] of [["naming","Choosing"],["reserving","Reserving"],["initializing","Initializing"]]) {
      assert(preparationProgress({...status,phase},identity,helpers).phase.startsWith(label));
    }
    for (const state of ["failed","paused"]) assert(preparationProgress({...status,state,attempt:2},identity,helpers).retry);
    for (const state of ["gone","conflict","cancelled"]) {
      const view = preparationProgress({...status,state,canonicalUrl:"/2026-10-03-unrelated/",slug:"2026-10-03-unrelated"},identity,helpers);
      assert(view.stopped); assert(!view.destination); assert(!view.retry);
    }
    assert.throws(()=>preparationProgress({...status,startedAt:"later"},identity,helpers),/identity/);
    assert.throws(()=>preparationProgress({...status,receiptId:"0".repeat(64)},identity,helpers),/identity/);
    const hostile = '<img src=x onerror="alert(1)">';
    assert.equal(preparationProgress({...status,phase:"initializing",detail:hostile},identity,helpers).phase,hostile);
  });
  await test("canonical navigation requires ready exact receipt and exact dated path", async () => {
    const identity = {requestId:id,receiptId:status.receiptId,startedAt:status.startedAt};
    const ready = {...status,state:"ready",slug:"2026-10-03-example",canonicalUrl:"/2026-10-03-example/"};
    assert.equal(preparationProgress(ready,identity,helpers).destination,ready.canonicalUrl);
    const custom = {...ready,slug:"2026-10-03-My_custom-Work",canonicalUrl:"/2026-10-03-My_custom-Work/"};
    assert.equal(preparationProgress(custom,identity,helpers).destination,custom.canonicalUrl);
    assert(!helpers.sessionURL({...ready,slug:`2026-10-03-${"A".repeat(49)}`,canonicalUrl:`/2026-10-03-${"A".repeat(49)}/`}));
    for (const canonicalUrl of ["https://evil.test/","//evil.test/","/api/","/2026-10-03-example/?x=1","/2026-10-03-other/","/2026-10-03-example/../evil/"]) {
      assert.throws(()=>preparationProgress({...ready,canonicalUrl},identity,helpers),/destination/);
    }
    assert(!helpers.sessionURL({...ready,state:"running"}));
  });
  await test("plan drafts and explicit CLI naming retain their contracts", async () => {
    const saved = storage(), plan = {...fields,name:"plan"};
    const key = planSessionDraftKey("source",{planTurnId:"turn",planSha256:"digest"});
    assert(storeCreationDraft(saved,key,plan,"plan"));
    assert.equal(loadCreationDraft(saved,key,"plan").name,"plan");
    assert(!saved.getItem(helpers.draftKey));
    assert.equal(creationCLICommand({...fields,name:""}),"");
    assert(creationCLICommand({...fields,name:"explicit",model:"exact",effort:"high"}).startsWith("dev-session start 'explicit'"));
  });
  await test("custom name recovery resends the exact saved choice after a lost response and reload", async () => {
    const saved = storage(), identity = {requestId: id, receiptId: status.receiptId, startedAt: status.startedAt};
    let posted;
    const first = createNameSelection({storage: saved, identity, helpers, fetch: async (url, options) => {
      assert.equal(url, `/api/session-creations/${id}/name`);
      posted = options.body;
      assert.equal(saved.getItem(`workspace-portal.creation-name.${id}`), posted);
      throw new Error("lost response");
    }});
    await assert.rejects(first.submit(1, "workspace-notifications"), /lost response/);
    assert.equal(first.pending.name, "workspace-notifications");
    const reloaded = createNameSelection({storage: saved, identity, helpers, fetch: async (_url, options) => {
      assert.equal(options.body, posted);
      return response({...status, attempt: 1, preparationAttempt: 2, phase: "initializing"});
    }});
    await reloaded.submit(99, "different-name");
    assert.equal(reloaded.pending, null);
    assert.equal(saved.getItem(`workspace-portal.creation-name.${id}`), null);
  });
  await test("name selection cannot send without verified storage or clear an uncertain response", async () => {
    const identity = {requestId: id, receiptId: status.receiptId, startedAt: status.startedAt};
    const denied = storage(); denied.setItem = () => {};
    const choice = createNameSelection({storage: denied, identity, helpers, fetch: () => assert.fail("POST")});
    await assert.rejects(choice.submit(1, "manual-name"), /storage/);
    for (const result of [response({...status, requestId: otherID, attempt: 1, preparationAttempt: 2}), response({error: "unconfirmed"}, 503)]) {
      const saved = storage();
      const uncertain = createNameSelection({storage: saved, identity, helpers, fetch: async () => result});
      await assert.rejects(uncertain.submit(1, "manual-name"));
      assert(uncertain.pending);
      assert(saved.getItem(`workspace-portal.creation-name.${id}`));
    }
    const rejected = createNameSelection({storage: storage(), identity, helpers, fetch: async () => response({error: "stale"}, 409)});
    await assert.rejects(rejected.submit(1, "manual-name"), /stale/);
    assert.equal(rejected.pending, null);
    assert(preparationProgress({...status, state: "failed", canSetName: true}, identity, helpers).canSetName);
    assert(!preparationProgress({...status, canSetName: true}, identity, helpers).canSetName);
  });
  await test("Pi draft5 freezes backend, generic files and exact settings across loss", async () => {
    const saved=storage(), bodies=[], piFields={...fields,name:"pi-solo",goal:"literal Pi goal",team:"solo",model:"gpt-4o-mini",effort:"off",provider:""};
    const options={storage:saved,fields:piFields,randomUUID:()=>id,fetch:async (url,request={})=>{
      if(url!=="/sessions")return response({},404);bodies.push(request.body);if(bodies.length===1)throw Error("lost Pi reply");return response({...status,backend:"pi"},202);
    }};
    const draft=helpers.createRequestDraft(options);
    draft.selectBackend("pi",{piProviderDigest:"b".repeat(64),model:"gpt-4o-mini",effort:"off"});
    assert.equal(draft.draft.schema,5);assert.equal(draft.draft.scope,null);
    draft.bindScope(scope);
    await assert.rejects(draft.submit([],true),/lost Pi reply/);
    const body=new URLSearchParams(bodies[0]);
    assert.deepEqual(body.getAll("backend"),["pi"]);assert.equal(body.get("piProviderDigest"),"b".repeat(64));
    assert.equal(body.get("uploadScope"),scope.id);assert.equal(body.has("provider"),false);
    assert.throws(()=>draft.selectBackend("codex",{}),/Recover/);
    const restored=helpers.createRequestDraft({...options,fields:{...fields,provider:"pool"},randomUUID:()=>assert.fail("replacement identity")});
    await restored.submit();assert.equal(bodies[0],bodies[1]);assert.equal(restored.draft.backend,"pi");
    const wrong=restored.draft;wrong.accepted={...wrong.accepted,backend:undefined};assert.equal(helpers.normalizeDraft(wrong),null);
    for(const change of [{schema:3},{backend:"codex"},{piProviderDigest:"bad"},{scope:{...scope,id:attachment}},{provider:"openai"}])assert.equal(helpers.normalizeDraft({...restored.draft,...change}),null);
    const identity={requestId:id,receiptId:status.receiptId,startedAt:status.startedAt,backend:"pi"};
    assert.throws(()=>preparationProgress(status,identity,helpers),/identity changed/);
    assert(preparationProgress({...status,backend:"pi"},identity,helpers));
  });
  await test("Pi switching preserves generic selected files and leaves attempted Codex bodies unchanged", async () => {
    const draft=helpers.createRequestDraft({storage:storage(),fields,randomUUID:()=>id,fetch:async()=>{throw Error("stop");}});
    draft.bindScope(scope);
    draft.selectBackend("pi",{piProviderDigest:"b".repeat(64),model:"gpt-4o-mini",effort:"off"},0);
    assert.deepEqual(draft.draft.scope,scope);
    assert.equal(draft.draft.schema,5);
    // A supported non-Solo preset still requires explicit team submission.
    await assert.rejects(draft.submit([],false),/For Pi/);
    assert.equal(draft.draft.body,null);
    draft.selectBackend("codex",{model:"",effort:"",provider:"pool"});
    await assert.rejects(draft.submit([],true),/stop/);
    assert.equal(new URLSearchParams(draft.draft.body).has("backend"),false);
  });
  await test("legacy attempted Pi draft4 keeps exact body, ID and manual-name semantics", async () => {
    const saved=storage(),piFields={...fields,name:"old-pi",goal:"legacy input",team:"solo",model:"gpt-4o-mini",effort:"off",provider:"",backend:"pi",piProviderDigest:"b".repeat(64)};
    const old=helpers.createRequestDraft({storage:saved,fields:piFields,randomUUID:()=>id,fetch:async()=>{throw Error("lost");}});
    await assert.rejects(old.submit([],true),/lost/);
    const legacy=old.draft;legacy.schema=4;const body=new URLSearchParams(legacy.body);body.delete("uploadScope");legacy.body=body.toString();saved.setItem(helpers.draftKey,JSON.stringify(legacy));
    assert(helpers.normalizeDraft(legacy));let sent;
    const restored=helpers.createRequestDraft({storage:saved,fields,randomUUID:()=>assert.fail("new ID"),fetch:async(url,options)=>{
      if(url!=="/sessions")return response({},404);sent=options.body;return response({...status,backend:"pi"},202);
    }});
    await restored.submit();assert.equal(sent,legacy.body);assert.equal(restored.draft.schema,4);assert.equal(restored.draft.requestId,id);
  });
  for (const automaticGoals of [true, false]) await test(`schema6 freezes explicit automatic goal choice ${automaticGoals} through reload/retry`, async () => {
    const saved = storage(), bodies = [];
    const options = {storage: saved, fields: {...fields, automaticGoals}, randomUUID: () => id,
      fetch: async (_url, request) => {
        if (request.method !== "POST") return response({}, 404);
        bodies.push(request.body); if (bodies.length === 1) throw Error("lost reply"); return response(status, 202);
      }};
    const draft = helpers.createRequestDraft(options); assert.equal(draft.draft.schema, 6);
    await assert.rejects(draft.submit([], true), /lost reply/);
    const frozen = draft.draft;
    assert.deepEqual(new URLSearchParams(frozen.body).getAll("automaticGoals"), [String(automaticGoals)]);
    const restored = helpers.createRequestDraft({...options, fields, randomUUID: () => assert.fail("replacement identity")});
    assert.equal(restored.draft.automaticGoals, automaticGoals);
    assert.throws(() => restored.update({automaticGoals: !automaticGoals}), /Recover the saved request/);
    await restored.submit(); assert.equal(bodies[1], bodies[0]); assert.equal(restored.draft.requestId, frozen.requestId);
  });
  for (const automaticGoals of [undefined, false, true]) await test(`Daybreak draft preserves goal preference ${automaticGoals} and exact retry`, async () => {
    const saved = storage(), bodies = [];
    const options = {storage: saved, fields: {...fields, daybreak:"true", ...(automaticGoals === undefined ? {} : {automaticGoals})}, randomUUID: () => id,
      fetch: async (_url, request) => {
        if (request.method !== "POST") return response({}, 404);
        bodies.push(request.body); if (bodies.length === 1) throw Error("lost reply"); return response(status, 202);
      }};
    const draft = helpers.createRequestDraft(options); assert.equal(draft.draft.schema, 7);
    await assert.rejects(draft.submit([], true), /lost reply/);
    const wire = new URLSearchParams(bodies[0]);
    assert.deepEqual(wire.getAll("daybreak"), ["true"]);
    assert.deepEqual(wire.getAll("automaticGoals"), automaticGoals === undefined ? [] : [String(automaticGoals)]);
    if (automaticGoals === undefined) saved.setItem(helpers.draftKey, JSON.stringify({...draft.draft, schema:6}));
    const restored = helpers.createRequestDraft(options);
    assert.equal(restored.draft.schema, 7); assert.equal(restored.draft.automaticGoals, automaticGoals);
    await restored.submit(); assert.deepEqual(bodies, [bodies[0], bodies[0]]);
  });
  for (const backend of ["pi", "snajpagent"]) for (const daybreak of ["", "true"]) {
    await test(`${backend} keeps direct selection and explicit Daybreak through retry`, async () => {
      const saved = storage(), bodies = [], piProviderDigest = "b".repeat(64);
      const options = {storage: saved, fields: {...fields, name: "direct", provider: "codex-lb"},
        randomUUID: () => id, fetch: async (_url, request) => {
          if (request.method !== "POST") return response({}, 404);
          bodies.push(request.body);
          if (bodies.length === 1) throw Error("lost reply");
          return response({...status, backend}, 202);
        }};
      const draft = helpers.createRequestDraft(options);
      draft.selectBackend(backend, {provider: "codex-lb", model: "fixture", effort: "high",
        team: fields.team, catalogDigest: fields.catalogDigest, piProviderDigest});
      assert.throws(() => draft.update({daybreak: "true"}), /draft is invalid/);
      const directDigest = "c".repeat(64);
      draft.update({provider: "openai", model: "fixture-subscription", effort: "low", daybreak,
        ...(backend === "pi" ? {piProviderDigest: directDigest} : {})});
      draft.bindScope(scope);
      await assert.rejects(draft.submit([attachment], true, true), /lost reply/);
      const body = new URLSearchParams(bodies[0]);
      assert.deepEqual(body.getAll("provider"), ["openai"]);
      assert.deepEqual(body.getAll("daybreak"), daybreak ? ["true"] : []);
      assert.equal(body.get("piProviderDigest"), backend === "pi" ? directDigest : null);
      assert.deepEqual(body.getAll("attachmentIds"), [attachment]);
      const restored = helpers.createRequestDraft({...options, randomUUID: () => assert.fail("changed identity")});
      assert.throws(() => restored.update({daybreak: ""}), /Recover the saved request/);
      await restored.submit();
      assert.deepEqual(bodies, [bodies[0], bodies[0]]);
    });
  }
  await test("new default stays separate from saved inheritance and unsent provider settings", () => {
    const saved = storage(), options = {storage: saved, fields: {...fields, provider: "codex-lb"}, randomUUID: () => id};
    assert.equal(helpers.createRequestDraft(options).draft.provider, "codex-lb");
    const legacy = {...fields};
    saved.setItem(helpers.draftKey, JSON.stringify(legacy));
    const inherited = helpers.createRequestDraft(options);
    assert.equal(inherited.draft.provider, "");
    inherited.update({provider: "openai", daybreak: "true", model: "fixture-direct", effort: "low"});
    inherited.selectBackend("pi", {provider: "codex-lb", piProviderDigest: "b".repeat(64), model: "fixture-pi", effort: "high"});
    const reopened = helpers.createRequestDraft({...options, randomUUID: () => assert.fail("changed identity")});
    assert.equal(reopened.draft.daybreak, "");
    const {codex} = reopened.draft.providerChoices;
    assert.equal(codex.provider, "openai");
    assert.deepEqual(codex.pairs.openai, {daybreak: "true", model: "fixture-direct", effort: "low"});
    reopened.selectBackend("codex", {provider: codex.provider, ...codex.pairs[codex.provider]});
    assert.equal(reopened.draft.daybreak, "true");
    assert.equal(reopened.draft.model, "fixture-direct");
  });
  await test("only a matching unaccepted direct refusal unlocks the selected provider draft", async () => {
    for (const requestId of [id, otherID]) {
      const saved = storage(), provider = "openai";
      const draft = helpers.createRequestDraft({storage: saved, fields: {...fields, provider},
        randomUUID: () => id, fetch: async () => response({
          requestId, code: "preparation_provider_rejected", error: "reviewer0: Codex model is unavailable",
        }, 409)});
      draft.bindScope(scope);
      await assert.rejects(draft.submit([attachment], true), error =>
        Boolean(error.providerRejected) === (requestId === id));
      assert.equal(draft.draft.provider, provider);
      assert.equal(draft.draft.requestId, id);
      assert.deepEqual(draft.draft.scope, scope);
      if (requestId === id) assert.equal(draft.draft.body, null);
      else assert.deepEqual(new URLSearchParams(draft.draft.body).getAll("attachmentIds"), [attachment]);
    }
  });
  await test("old absent choice stays off and preserves exact frozen bytes and ID", async () => {
    const saved = storage();
    const old = helpers.createRequestDraft({storage: saved, fields, randomUUID: () => id, fetch: async () => {throw Error("lost");}});
    await assert.rejects(old.submit([], true), /lost/);
    const frozen = old.draft;
    const restored = helpers.createRequestDraft({storage: saved, fields: {...fields, automaticGoals: true}, randomUUID: () => assert.fail("new ID"), fetch: async () => assert.fail("restore network")});
    assert.equal(restored.draft.schema, 3); assert.equal(Object.hasOwn(restored.draft, "automaticGoals"), false);
    assert.equal(restored.draft.body, frozen.body); assert.equal(restored.draft.requestId, frozen.requestId);
    const legacy = storage(); legacy.setItem(helpers.draftKey, JSON.stringify(fields));
    const imported = helpers.createRequestDraft({storage: legacy, fields: {...fields, automaticGoals: true}, randomUUID: () => id});
    assert.equal(imported.draft.schema, 3); assert.equal(Object.hasOwn(imported.draft, "automaticGoals"), false);
  });
  await test("mixed automatic goal envelopes refuse recovery without overwriting storage", async () => {
    const draft = helpers.createRequestDraft({storage: storage(), fields: {...fields, automaticGoals: false}, randomUUID: () => id, fetch: async () => {throw Error("lost");}});
    await assert.rejects(draft.submit([], true), /lost/);
    const valid = draft.draft;
    const missing = {...valid}; delete missing.automaticGoals;
    const missingBody = new URLSearchParams(valid.body); missingBody.delete("automaticGoals");
    for (const invalid of [{...valid, schema: 3}, missing, {...valid, automaticGoals: "false"},
      {...valid, schema: 5}, {...valid, body: missingBody.toString()},
      {...valid, body: valid.body + "&automaticGoals=false"}, {...valid, body: valid.body.replace("automaticGoals=false", "automaticGoals=true")}]) {
      assert.equal(helpers.normalizeDraft(invalid), null);
      const saved = storage(), bytes = JSON.stringify(invalid); saved.setItem(helpers.draftKey, bytes);
      assert.throws(() => helpers.createRequestDraft({storage: saved, fields, randomUUID: () => assert.fail("new ID"), fetch: async () => assert.fail("network")}), /unreadable/);
      assert.equal(saved.getItem(helpers.draftKey), bytes);
    }
  });
  await test("backend switch omits unsupported goal choice and restores only an explicit native choice", async () => {
    const draft = helpers.createRequestDraft({storage: storage(), fields: {...fields, automaticGoals: true}, randomUUID: () => id});
    draft.selectBackend("pi", {piProviderDigest: "b".repeat(64), model: "mini", effort: "off"});
    assert.equal(draft.draft.schema, 5); assert.equal(Object.hasOwn(draft.draft, "automaticGoals"), false);
    assert.throws(() => draft.update({automaticGoals: true}), /draft is invalid/);
    draft.selectBackend("codex", {model: "", effort: "", provider: ""});
    assert.equal(draft.draft.schema, 3); assert.equal(Object.hasOwn(draft.draft, "automaticGoals"), false);
    draft.update({automaticGoals: false}); assert.equal(draft.draft.schema, 6); assert.equal(draft.draft.automaticGoals, false);
  });
  await test("creation controls preserve absent recovery consent and unsupported omission", async () => {
    const row = {hidden: false}, field = {checked: true, defaultChecked: true, dataset: {}, closest: () => row}, form = {elements: {automaticGoals: field}};
    restoreAutomaticGoalsCreation(form, null); assert.deepEqual(automaticGoalsCreationFields(form), {automaticGoals: true});
    restoreAutomaticGoalsCreation(form, {}); assert.equal(field.checked, false); assert.deepEqual(automaticGoalsCreationFields(form), {});
    restoreAutomaticGoalsCreation(form, {automaticGoals: false}); assert.deepEqual(automaticGoalsCreationFields(form), {automaticGoals: false});
    row.hidden = true; assert.deepEqual(automaticGoalsCreationFields(form), {});
    assert.deepEqual(automaticGoalsCreationFields({elements: {}}), {});
  });
  const newManagedDraft = ({saved, fullTeam = false, fetch, goal = fields.goal}) => {
    const draft = helpers.createRequestDraft({storage: saved, fields: {...fields, goal}, randomUUID: () => id, fetch});
    draft.selectBackend("snajpagent", {provider: "codex-lb", model: "fixture-model", effort: "low",
      ...(fullTeam ? {team: "delegated_4", catalogDigest: fields.catalogDigest} : {})});
    return draft;
  };
  await test("managed Solo and Full name once, then recover the exact named body after a lost reply", async () => {
    for (const fullTeam of [false, true]) {
      const saved = storage(), calls = [];
      const fetch = async (url, options) => {
        calls.push([url, options.body]);
        if (url === "/api/session-name") return response({requestId: id, name: "Generated_Name"});
        const frozen = JSON.parse(saved.getItem(helpers.draftKey));
        assert.equal(frozen.body, options.body);
        assert.equal(frozen.name, "Generated_Name");
        if (calls.length === 2) throw Error("lost named reply");
        return response({...status, backend: "snajpagent"}, 202);
      };
      const request = newManagedDraft({saved, fullTeam, fetch});
      request.bindScope(scope);
      await assert.rejects(request.submit([attachment], fullTeam, true), /lost named reply/);
      const suggestion = new URLSearchParams(calls[0][1]);
      assert.deepEqual(suggestion.getAll("name"), [""]);
      assert.deepEqual(suggestion.getAll("attachmentIds"), [attachment]);
      assert.equal(suggestion.get("uploadScope"), scope.id);
      assert.equal(suggestion.get("clientRequestId"), id);
      assert.equal(suggestion.get("goal"), fields.goal);
      assert.equal(suggestion.get("team"), fullTeam ? "delegated_4" : null);
      suggestion.set("name", "Generated_Name");
      assert.equal(calls[1][1], suggestion.toString());
      const restored = helpers.createRequestDraft({storage: saved, fields,
        randomUUID: () => assert.fail("changed identity"), fetch});
      assert.equal(restored.draft.schema, fullTeam ? 9 : 8);
      await restored.submit();
      assert.deepEqual(calls.map(([url]) => url), ["/api/session-name", "/sessions", "/sessions"]);
      assert.equal(calls[1][1], calls[2][1]);
    }
  });
  await test("unconfirmed suggestions keep managed New editable and send no creation", async () => {
    for (const reply of [response({requestId: otherID, name: "plausible"}), response({requestId: id, name: "../invalid"}),
      response({requestId: id, name: "plausible"}, 202), response({}, 503)]) {
      const saved = storage();
      const request = newManagedDraft({saved, fetch: async url => { assert.equal(url, "/api/session-name"); return reply; }});
      const before = saved.getItem(helpers.draftKey);
      await assert.rejects(request.submit([], false), /Unable to name/);
      assert.equal(saved.getItem(helpers.draftKey), before);
      assert.equal(request.draft.body, null);
    }
    let release;
    const pending = new Promise(resolve => { release = resolve; });
    const changed = newManagedDraft({saved: storage(), fetch: async url => { assert.equal(url, "/api/session-name"); return pending; }});
    const attempt = changed.submit([], false);
    assert.equal(changed.submit([], false), attempt);
    changed.update({goal: "Changed request"});
    release(response({requestId: id, name: "stale"}));
    await assert.rejects(attempt, /Unable to name/);
    assert.equal(changed.draft.goal, "Changed request");
    assert.equal(changed.draft.body, null);
  });
  await test("managed names require verified storage and files-only drafts require an explicit name", async () => {
    const saved = storage(), write = saved.setItem, calls = [];
    const request = newManagedDraft({saved, fetch: async url => {
      calls.push(url);
      return response({requestId: id, name: "valid-name"});
    }});
    saved.setItem = (key, value) => {
      if (JSON.parse(value).body !== null) throw Error("blocked freeze");
      write(key, value);
    };
    await assert.rejects(request.submit([], false), /verify browser storage/);
    assert.deepEqual(calls, ["/api/session-name"]);
    assert.equal(request.draft.body, null);
    const files = newManagedDraft({saved: storage(), goal: "", fetch: async () => assert.fail("files-only request sent")});
    files.bindScope(scope);
    await assert.rejects(files.submit([attachment], false, true), /custom short name/);
    assert.equal(files.draft.body, null);
  });
  await test("managed goal opt-in is frozen only when explicitly selected", async () => {
    const saved = storage();
    const draft = helpers.createRequestDraft({storage: saved, fields: {...fields, name: "managed-goals", automaticGoals: true},
      randomUUID: () => id, fetch: async () => {throw Error("lost");}});
    draft.selectBackend("snajpagent", {provider: "fixture-gateway", model: "fixture-model", effort: "low"});
    assert.equal(Object.hasOwn(draft.draft, "automaticGoals"), false);
    draft.update({automaticGoals: true});
    await assert.rejects(draft.submit([], false), /lost/);
    const frozen = draft.draft;
    assert.equal(frozen.schema, 8);
    assert.equal(new URLSearchParams(frozen.body).get("automaticGoals"), "true");
    const reopened = helpers.createRequestDraft({storage: saved, fields,
      randomUUID: () => assert.fail("new ID"), fetch: async () => assert.fail("restore network")});
    assert.equal(reopened.draft.body, frozen.body);
    assert.equal(reopened.draft.automaticGoals, true);
  });
  await test("form reset preserves absent goal consent and clears editable starting presets", async () => {
    const source = require("node:fs").readFileSync("static/app.js", "utf8"), vm = require("node:vm");
    const settingsStart = source.indexOf("  const isPiCreation = ");
    const settingsEnd = source.indexOf("  const startingModelRows = ", settingsStart);
    const begin = source.indexOf('      form.addEventListener("reset", event => {'), end = source.indexOf("      void initCreationUploads();", begin);
    assert(settingsStart > 0 && settingsEnd > settingsStart && begin > settingsEnd && end > begin);
    const settings = source.slice(settingsStart, settingsEnd);
    for (const draft of [{schema: 3, body: null}, {schema: 6, automaticGoals: false, body: null}, {schema: 5, body: null}, {schema: 8, body: null}, {schema: 9, body: null}, {schema: 6, automaticGoals: true, body: "frozen"},
      {schema: 10, daybreakPreset: "blue-v2", body: null}, {schema: 10, daybreakPreset: "blue-v2", body: "frozen"}]) {
      const field = {checked: false, defaultChecked: true, dataset: {}, closest: () => ({hidden: false})}, tasks = [], saved = [];
      const blue = draft.daybreakPreset === "blue-v2";
      const daybreak = {value: blue ? "true" : "", dataset: {preset: draft.daybreakPreset || ""}};
      const model = {dataset: {userEdited: String(blue)}};
      const effort = {dataset: {userEdited: String(blue)}};
      const team = {};
      let handler, prevented = false, resetLead = 0;
      const form = {id: "new-session-form", dataset: {codexDaybreakPolicy: blue ? "blue-v2" : ""},
        elements: {automaticGoals: field, daybreak, model, effort, team}, addEventListener(_type, value) {handler = value;}};
      restoreAutomaticGoalsCreation(form, draft);
      vm.runInNewContext(settings + source.slice(begin, end), {form, sessionPreparation: helpers, savedRequest: {draft},
        queueMicrotask: task => tasks.push(task), restoreAutomaticGoalsCreation,
        applyTeamLeadSettings(select, reset) {assert.equal(select, team); assert.equal(reset, true); resetLead++;},
        saveCreationDraft: () => saved.push(automaticGoalsCreationFields(form))});
      handler({preventDefault() {prevented = true;}});
      assert.equal(prevented, [5, 8, 9].includes(draft.schema) || draft.body !== null);
      if (!prevented) {field.checked = true; tasks.forEach(task => task());}
      if (draft.schema === 3) {assert.equal(field.checked, false); assert.deepEqual(saved, [{}]);}
      if (draft.schema === 6 && draft.body === null) assert.deepEqual(saved, [{automaticGoals: true}]);
      if (blue) {
        assert.equal(resetLead, prevented ? 0 : 1);
        assert.equal(daybreak.value, prevented ? "true" : "");
        assert.equal(daybreak.dataset.preset, prevented ? "blue-v2" : "");
        assert.equal(model.dataset.userEdited, String(prevented));
        assert.equal(effort.dataset.userEdited, String(prevented));
      }
    }
  });
  await test("destination choice survives plan drafts and member-source fork serialization", async () => {
    const saved = storage(), snapshot = {planTurnId: "turn", planSha256: "a".repeat(64)};
    const key = planSessionDraftKey("source", snapshot);
    assert(storeCreationDraft(saved, key, {...fields, automaticGoals: false}, "plan"));
    assert.equal(loadCreationDraft(saved, key, "plan").automaticGoals, false);
    const writes = [], client = createSessionClient("source", async (path, options) => {writes.push({path, body: JSON.parse(options.body)}); return {};}, null, "implementer0");
    await client.fork("fork", "2026-12-10", undefined, undefined, false, true, "", false);
    assert.match(writes[0].path, /member=implementer0/); assert.equal(writes[0].body.automaticGoals, false);
    await client.fork("fork", "2026-12-10");
    assert.equal(Object.hasOwn(writes[1].body, "automaticGoals"), false);
  });
  console.log(`Preparation browser contracts passed: ${cases} cases`);
};
if (require.main === module) module.exports().catch(error => {console.error(error);process.exitCode=1;});
