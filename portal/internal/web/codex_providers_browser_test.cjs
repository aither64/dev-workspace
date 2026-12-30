"use strict";
const assert = require("node:assert/strict");
const {test} = require("node:test");
const {pathToFileURL} = require("node:url");
const {readFileSync} = require("node:fs");
const vm = require("node:vm");
const {randomUUID} = require("node:crypto");
const moduleURL = pathToFileURL(__dirname + "/static/codex-providers.js");
const catalog = {active:"openai",providers:[{id:"openai",label:"Subscription"},{id:"pool",label:"Pool"}]};
const tick = () => new Promise(resolve => setImmediate(resolve));

const workerSelection = (providerId = "pool", revision = "revision-one") => ({revision, providerId,
  inherited:true, defaultProviderId:"pool", model:"source-model", reasoningEffort:"xhigh",
  choices:[{id:"openai",label:"Subscription"},{id:"pool",label:"Pool"}]});

test("explicit Settings retains the exact request across reload and keeps a later CLI selection", async () => {
  const {createExplicitWorkerProviderSettings} = await import(moduleURL);
  const settings = revision => ({...workerSelection("pool", revision), inherited:false, defaultProviderId:""});
  const id = "11111111-1111-4111-8111-111111111111";
  let stored = null, broken = false, calls = [], view, observed = settings("first"), recovery;
  const client = {
    workerProvider: async () => {calls.push("state"); return observed;},
    changeWorkerProvider: async intent => {calls.push(["write", structuredClone(intent)]); throw Error("lost");},
    workerProviderOperation: async operationId => {calls.push(["receipt", operationId]); return recovery();},
  };
  const make = () => createExplicitWorkerProviderSettings({client, currentScope: () => true, randomUUID: () => id,
    createAttemptStore: ({decode}) => ({
      load: () => stored ? [decode(stored.id, JSON.parse(JSON.stringify(stored)))] : [],
      store: value => {if (broken) return false; stored = structuredClone(value); return true;},
      remove: () => {stored = null; return true;},
    }), onChange: state => {view = state;}});
  let dialog = make();
  await dialog.open();
  await dialog.change("openai", {model:"new-model"});
  assert(view.pending);
  const original = structuredClone(stored.intent);
  assert(!Object.hasOwn(original, "reasoningEffort"));
  dialog.close();

  dialog = make(); calls = [];
  recovery = () => {throw Object.assign(Error("miss"), {code:"operation_not_found"});};
  await dialog.open();
  await dialog.change("pool", {});
  assert.deepEqual(calls, [["receipt", id]]);
  assert.deepEqual(stored.intent, original);
  recovery = () => ({operationId:id, state:"completed", requested:{...original, reasoningEffort:"xhigh"},
    applied:{...settings("second"), providerId:"openai", model:"new-model"}});
  await dialog.refresh();
  assert(view.pending);
  assert.deepEqual(stored.intent, original);
  observed = settings("cli-newest");
  recovery = () => ({operationId:id, state:"completed", requested:original,
    applied:{...settings("second"), providerId:"openai", model:"new-model"}});
  await dialog.refresh();
  assert.equal(view.current.revision, "cli-newest");
  assert.equal(view.receipt.applied.revision, "second");
  assert.equal(stored, null);
  assert.equal(view.message, "Settings change confirmed.");
  assert.deepEqual(calls, [["receipt", id], ["receipt", id], ["receipt", id], "state"]);
  broken = true;
  await dialog.change("openai", {model:"different"});
  assert.equal(calls.length, 4);
});

test("waiting Settings survive reload and confirm automatically without another write", async t => {
  t.mock.timers.enable({apis:["setTimeout"]});
  const {createExplicitWorkerProviderSettings} = await import(moduleURL);
  let writes = 0, reads = 0, view, stored, completed = false;
  const make = () => createExplicitWorkerProviderSettings({
    client: {
      workerProvider: async () => ({...workerSelection(), inherited:false, defaultProviderId:"",
        model:completed ? "new-model" : "source-model"}),
      changeWorkerProvider: async requested => {
        ++writes;
        return {requested, operationId:requested.operationId, state:"waiting", reason:"worker_busy"};
      },
      workerProviderOperation: async operationId => {
        ++reads;
        return {requested:stored.intent, operationId, state:completed ? "completed" : "waiting",
          applied:completed ? {providerId:"pool", model:"new-model"} : undefined};
      },
    },
    currentScope: () => true, randomUUID,
    createAttemptStore: () => ({load: () => stored ? [stored] : [], store: value => Boolean(stored=value),
      remove: () => { stored=null; return true; }}),
    onChange: state => {view = state;},
  });
  const first = make();
  await first.open();
  await first.change("pool", {model:"new-model"});
  assert.match(view.message, /Settings saved/);
  assert.equal(view.current.model, "source-model");
  assert(view.pending);
  first.close();
  const next = make();
  await next.resumePending();
  assert(view.pending);
  completed = true;
  t.mock.timers.tick(2000);
  await tick();
  assert.equal(view.current.model, "new-model");
  assert.equal(view.pending, false);
  assert.equal(writes, 1);
  assert.equal(reads, 2);
  next.close();
});

test("worker settings retire late reads/models for a different dialog worker", async () => {
  const {createWorkerProviderSettings} = await import(moduleURL);
  for (const fail of [false,true]) {
    let resolve, reject, models;
    const first = {workerProvider:() => new Promise((ok,no) => {resolve=ok;reject=no;}),
      workerProviderModels:() => new Promise(ok => {models=ok;})};
    const second = {workerProvider:async () => workerSelection("openai","second")};
    const control = createWorkerProviderSettings({onChange(){}});
    const old = control.open(first,"one");
    await control.open(second,"two");
    if (fail) reject(Error("old worker")); else resolve(workerSelection());
    await old; assert.equal(control.state().current.revision,"second"); assert.equal(control.state().error,"");
    await control.open({...first,workerProvider:async()=>workerSelection()},"one");
    const oldModels = control.models("pool"); await control.open(second,"two");
    models([{model:"wrong-worker"}]); assert.equal(await oldModels,null);
  }
});

test("worker refresh waits for submission before reading the operation ID", async () => {
  const {createWorkerProviderSettings,workerProviderOperationText} = await import(moduleURL);
  for (const lostReply of [false,true]) {
    const reads = [], sent = [];
    let settle, accepted = false;
    const control = createWorkerProviderSettings({onChange(){}, randomUUID:()=>"stable-id"});
    const client = {workerProvider:async()=>workerSelection("openai"),
      changeWorkerProvider:request=>new Promise((resolve,reject)=>{
        sent.push(request);
        settle = () => {
          accepted = true;
          if (lostReply) reject(Error("lost reply"));
          else resolve({operationId:request.operationId,state:"waiting",requested:request});
        };
      }),
      workerProviderOperation:async operationId=>{
        reads.push(operationId);
        if (!accepted) throw Error("worker provider operation is unavailable");
        return {operationId,state:"completed",applied:workerSelection("pool","applied")};
      }};
    await control.open(client,"member");
    const submit = control.change("pool");
    await control.refresh();
    assert.deepEqual(reads,[]);
    assert.equal(control.state().error,"");
    settle();
    if (lostReply) await assert.rejects(submit,/lost reply/);
    else {
      await submit;
      assert.equal(control.state().error,"");
      assert.match(workerProviderOperationText(control.state().operation),/Waiting/);
    }
    assert(control.state().pending);
    assert.equal(control.state().current.providerId,"openai");
    await control.refresh();
    await control.refresh();
    assert.deepEqual(reads,["stable-id"]);
    assert.equal(sent.length,1);
    assert.equal(control.state().error,"");
    assert.equal(control.state().current.providerId,"pool");
    assert.equal(control.state().pending,false);
  }
});

test("worker switch keeps confirmed selection and exact ID after uncertain acceptance", async () => {
  const {createWorkerProviderSettings} = await import(moduleURL);
  const sent = [], original = workerSelection(); let rejectRead;
  const client = {workerProvider:async()=>original,
    changeWorkerProvider:async request => {sent.push(request); if(sent.length===1) throw Error("lost reply");
      return {operationId:request.operationId,state:"waiting",requested:request};},
    workerProviderOperation:async operationId => {
      if (sent.length === 1) return new Promise((_,reject)=>{rejectRead=reject;});
      return {operationId,state:"completed",requested:sent[0],applied:{...workerSelection("openai","applied"),inherited:false}};
    }};
  const control = createWorkerProviderSettings({onChange(){},randomUUID:()=>"stable-id"});
  await control.open(client,"member");
  await assert.rejects(control.change("openai"),/lost reply/);
  assert(control.state().pending); assert.equal(control.state().current.providerId,"pool");
  const oldRead = control.refresh();
  await control.change("openai"); assert.deepEqual(sent[0],sent[1]);
  rejectRead(Error("missing receipt"));
  await oldRead;
  assert.equal(control.state().error,"");
  assert.equal(control.state().operation.state,"waiting");
  assert.deepEqual(sent[0],{operationId:"stable-id",expectedRevision:"revision-one",providerId:"openai"});
  assert.equal(control.state().current.reasoningEffort,"xhigh");
  await assert.rejects(control.change("pool"),/previous provider request/);
  await control.refresh();
  assert.equal(control.state().current.providerId,"openai"); assert.equal(control.state().pending,false);
});

test("busy worker switch gives feedback without polling an unaccepted ID", async () => {
  const {createWorkerProviderSettings,workerProviderOperationText} = await import(moduleURL);
  let reads = 0, requests = 0;
  const control = createWorkerProviderSettings({onChange(){}, randomUUID:()=>String(++requests)});
  const client = {workerProvider:async()=>workerSelection(),
    changeWorkerProvider:async requested=>({operationId:requested.operationId,requested,state:"failed",reason:"switch_in_progress"}),
    workerProviderOperation:async()=>{reads++; throw Error("missing receipt");}};
  await control.open(client,"member");
  await control.change("openai");
  await control.refresh();
  assert.equal(reads,0);
  assert.equal(control.state().pending,false);
  assert.equal(control.state().current.providerId,"pool");
  assert.match(workerProviderOperationText(control.state().operation),/Another provider switch.*reopen settings and try again/);
  await control.change("openai");
  assert.equal(requests,2);
});

test("worker inheritance request includes only explicit settings and unsupported stays explicit", async () => {
  const {createWorkerProviderSettings} = await import(moduleURL); let sent;
  const control = createWorkerProviderSettings({onChange(){},randomUUID:()=>"id"});
  await control.open({workerProvider:async()=>workerSelection(),changeWorkerProvider:async change=>{
    sent=change;return {operationId:change.operationId,state:"waiting",requested:change};}},"one");
  await control.change("",{model:"chosen-model"});
  assert.deepEqual(sent,{operationId:"id",expectedRevision:"revision-one",inherit:true,model:"chosen-model"});
  control.close();
  await control.open({workerProvider:async()=>{throw Object.assign(Error("unsupported"),{status:501,code:"worker_provider_unsupported"});}},"pi");
  assert.equal(control.state().unsupported,true); assert.equal(control.state().current,null);
  assert.match(control.state().error,/unavailable for this worker/);
});

test("worker feedback names all-worker and exact-worker scope and never implies rollback", async () => {
  const {workerProviderOperationText,providerOperationText} = await import(moduleURL);
  assert.match(providerOperationText({phase:"waiting",target:"openai",session:"one",worker:"implementer0"},catalog.providers),/implementer0 in session one/);
  assert.match(workerProviderOperationText({state:"recovery_required"}),/recovery.*accepted switch/);
  assert.match(workerProviderOperationText({state:"failed",reason:"operation_superseded"}),/later provider request.*current selection/);
  const held = providerOperationText({phase:"waiting",stage:"draining",target:"pool",blockers:["Source readiness could not be verified. The provider switch is held."]},catalog.providers);
  assert.match(held,/Waiting for source readiness/);
  assert.match(held,/switch is held/);
  assert.doesNotMatch(held,/Request accepted|now uses/);
});

test("the shipped settings popup submits provider and model drafts independently", async (t) => {
  const helpers = await import(moduleURL);
  const source = readFileSync(__dirname+"/static/app.js","utf8");
  const start = source.indexOf("  function createSettingsPopup("), end = source.indexOf("  const editButton = ",start);
  for (const submit of ["provider", "model", "model-error"]) await t.test(submit, async () => {
    const element = () => ({value:"",options:[],disabled:false,hidden:false,ownText:"",children:[],parentElement:{hidden:false},listeners:{},
      get textContent(){return this.ownText+this.children.map(child=>child.textContent||"").join("");},
      set textContent(value){this.ownText=value;this.children=[];},
      append(...children){this.children.push(...children);},setAttribute(){},
      replaceChildren(...options){this.options=options;this.children=options;this.ownText="";},addEventListener(type,fn){this.listeners[type]=fn;},
      emit(type){return this.listeners[type]?.({preventDefault(){}});}});
    const nodes = new Map(["settings-dialog","model","effort","settings-status","settings-save","settings-close","worker-provider","provider","provider-confirmed","provider-status","provider-save"].map(name=>[`test-${name}`,element()]));
    const dialog=nodes.get("test-settings-dialog");
    dialog.showModal=()=>{dialog.open=true;};dialog.close=()=>{dialog.open=false;dialog.emit("close");};
    const sent=[],settings=[],saves=[],events={};let completed=false;
    const selected={...workerSelection(),model:"hidden-source",reasoningEffort:"xhigh"};
    const available=[{model:"draft-model",supportedReasoningEfforts:[{reasoningEffort:"xhigh"}],defaultReasoningEffort:"xhigh"}];
    const client={workerProvider:async()=>selected,workerProviderModels:async()=>{throw Error("provider draft must not load a model catalog");},
      settings:async(model,reasoningEffort)=>{settings.push({model,reasoningEffort});if(submit==="model-error")throw Error("ordinary model failure");return {model,reasoningEffort};},
      thread:async()=>selected,
      changeWorkerProvider:async change=>{sent.push(change);return {operationId:change.operationId,state:"waiting",requested:change};},
      workerProviderOperation:async operationId=>({operationId,state:completed?"completed":"waiting",requested:sent[0],
        ...(completed?{applied:{...selected,inherited:false,providerId:"openai",revision:"applied"}}:{})})};
    const context={...helpers,createWorkerProviderSettings:options=>helpers.createWorkerProviderSettings({...options,randomUUID:()=>"stable-id"}),crypto:{randomUUID:()=>"stable-id"},models:available,conversationID:"one",providerCatalogSnapshot:null,piBackend:false,executionHeld:false,interactive:true,
      document:{getElementById:id=>nodes.get(id),createElement:element,dispatchEvent(){},addEventListener:(name,fn)=>{events[name]=fn;}},CustomEvent:class{},
      selectModelCatalogs:new Map(),restoreDraftSelect(){},populateEfforts(){}};
    const make=vm.runInNewContext(source.slice(start,end)+'\ncreateSettingsPopup',context);
    const controller=make({prefix:"test",editable:()=>true,targetClient:()=>client,onConfirm(){},onSaved:value=>saves.push(value),loadCatalog(){}});
    controller.open("hidden-source","xhigh");await tick();
    nodes.get("test-provider").value="openai";await nodes.get("test-provider").emit("change");
    assert.equal(nodes.get("test-model").value,"hidden-source");assert.equal(nodes.get("test-effort").value,"xhigh");
    assert.equal(nodes.get("test-settings-save").disabled,true);assert.equal(nodes.get("test-provider-save").disabled,false);
    nodes.get("test-model").value="draft-model";controller.modelChanged();
    assert.equal(nodes.get("test-settings-save").disabled,false);
    assert.equal(sent.length,0);assert.equal(settings.length,0);
    if(submit!=="provider") {
      await controller.apply();
      assert.deepEqual(settings,[{model:"draft-model",reasoningEffort:"xhigh"}]);assert.equal(sent.length,0);
      assert.equal(dialog.open,true,"independent provider draft remains available");
      if(submit==="model-error")assert.match(nodes.get("test-settings-status").textContent,/ordinary model failure/);
      assert.equal(nodes.get("test-provider-save").disabled,false);
    }
    await controller.applyProvider();
    assert.deepEqual(JSON.parse(JSON.stringify(sent)),[{operationId:"stable-id",expectedRevision:"revision-one",providerId:"openai"}]);
    assert.equal(settings.length,submit==="provider"?0:1,"provider submit must never write settings");
    assert.equal(dialog.open,true);assert.match(nodes.get("test-provider-confirmed").textContent,/Pool.*session default/);
    assert.equal(nodes.get("test-settings-save").disabled,true,"pending route serializes model writes");
    await controller.apply();assert.equal(settings.length,submit==="provider"?0:1);
    assert.match(nodes.get("test-provider-status").textContent,/Waiting/);
    assert.doesNotMatch(nodes.get("test-settings-status").textContent,/Waiting/);
    context.providerCatalogSnapshot={providers:catalog.providers,operation:{id:"sibling",session:"one",worker:"lead",phase:"waiting",target:"openai",stage:"draining",blockers:["unrelated"]}};
    events["workspace-provider-operation-observed"]();assert.doesNotMatch(nodes.get("test-provider-status").textContent,/unrelated/);
    context.providerCatalogSnapshot.operation={...context.providerCatalogSnapshot.operation,id:"stable-id",worker:"other",blockers:["wrong worker"]};
    events["workspace-provider-operation-observed"]();assert.doesNotMatch(nodes.get("test-provider-status").textContent,/wrong worker/);
    context.providerCatalogSnapshot.operation={...context.providerCatalogSnapshot.operation,worker:"lead",blockers:["exact worker"]};
    events["workspace-provider-operation-observed"]();assert.match(nodes.get("test-provider-status").textContent,/exact worker/);
    completed=true;controller.refreshProvider();await tick();
    assert.equal(settings.length,submit==="provider"?0:1);assert.equal(saves.at(-1).reasoningEffort,"xhigh");
    if(submit!=="model") {assert.equal(dialog.open,true);assert.equal(nodes.get("test-model").value,"draft-model","provider completion retains explicit model draft");}
    else assert.equal(dialog.open,false);
  });
});

test("protected Settings opens the provider once for the current dialog", async t => {
  const helpers = await import(moduleURL);
  const source = readFileSync(__dirname + "/static/app.js", "utf8");
  const start = source.indexOf("  function mountProtectedSettings(");
  const end = source.indexOf("  const bindTeamForms = ", start);
  const moduleImport = 'import("/static/codex-providers.js?v=17")';
  const block = source.slice(start, end);
  assert(block.includes(moduleImport));

  for (const scenario of ["warm", "reopen while loading", "scope withdrawn", "read only",
    "summary", "provider changed", "resume", "new scope"]) await t.test(scenario, async () => {
    const element = () => ({
      listeners: new Map(),
      addEventListener(type, listener) {
        const listeners = this.listeners.get(type) || [];
        listeners.push(listener);
        this.listeners.set(type, listeners);
      },
      async emit(type) {
        for (const listener of this.listeners.get(type) || []) {
          listener();
          // A trusted event may run microtasks between its listeners.
          await tick();
        }
      },
      replaceChildren(...options) { this.value = options[0]?.value || ""; this.options = options; },
      append() {},
    });
    const nodes = new Map([
      "settings-open", "settings-dialog", "settings-provider", "settings-close", "settings-save",
      "settings-check", "settings-status", "provider", "model", "effort", "provider-observations",
    ].map(name => [`codex-${name}`, element()]));
    const node = name => nodes.get(`codex-${name}`);
    const dialog = node("settings-dialog");
    const resume = scenario === "resume" || scenario === "new scope";
    const hasSummary = resume || scenario === "summary" || scenario === "provider changed";
    if (hasSummary) nodes.set("codex-settings-summary", element());
    const verify = Promise.withResolvers(), choices = Promise.withResolvers();
    const providers = [];
    const selected = id => ({...workerSelection(id), inherited: false, defaultProviderId: ""});
    const writable = scenario !== "read only";
    dialog.dataset = {providerSettings: "exact-worker", providerWrite: String(writable)};
    if (!writable) nodes.delete("codex-settings-save");
    dialog.showModal = () => { dialog.open = true; };
    dialog.close = () => { dialog.open = false; return dialog.emit("close"); };
    const setup = Promise.withResolvers();
    const make = vm.runInNewContext(block.replace(moduleImport, "loadProviderSettings()") + "\nmountProtectedSettings", {
      loadProviderSettings: () => setup.promise, AbortController,
    });
    let current = true, reads = 0, modelReads = 0;
    let scope = "exact-scope";
    const settings = make({
      page: {getElementById: id => nodes.get(id), createElement: element, querySelector: () => null},
      browser: {}, current: () => current, slug: "example", getScope: () => scope,
      assets: {
        createConversationClient: () => ({
          workerProvider: async () => {
            if (hasSummary && !dialog.open) return selected("pool");
            assert(dialog.open && current);
            reads++;
            return hasSummary ? verify.promise : selected("pool");
          },
          workerProviderModels: async id => {
            modelReads++;
            providers.push(id);
            if (!hasSummary) return [];
            if (scenario === "provider changed" && id === "pool") return [];
            return choices.promise;
          },
        }),
        createDurableAttemptStore: () => ({load: () => []}),
      },
    });

    if (scenario === "warm" || !writable || hasSummary) {
      setup.resolve(helpers);
      await tick();
    }
    if (resume) {
      settings.suspend();
      if (scenario === "new scope") scope = "replacement";
      settings.resume();
      // Open immediately, before the resumed summary can resolve.
    }
    await node("settings-open").emit("click");
    assert(dialog.open);
    if (scenario === "reopen while loading") {
      await dialog.close();
      await node("settings-open").emit("click");
    }
    if (scenario === "scope withdrawn") current = false;
    setup.resolve(helpers);
    await tick();
    if (hasSummary) {
      const model = node("model"), effort = node("effort"), save = node("settings-save");
      if (scenario === "new scope") {
        assert.deepEqual([node("provider").value, model.value, effort.value], ["", "", ""]);
        assert.deepEqual([model.options[0].textContent, effort.options[0].textContent], ["Loading models…", "Loading efforts…"]);
        assert(model.disabled && effort.disabled && save.disabled);
        assert.deepEqual(providers, []);
        return;
      }
      assert.deepEqual([node("provider").value, model.value, effort.value], ["pool", "source-model", "xhigh"]);
      assert(model.disabled && effort.disabled && save.disabled);
      assert.deepEqual(providers, ["pool"], "catalog must start before settings resolve");
      const changed = scenario === "provider changed";
      verify.resolve({...selected(changed ? "openai" : "pool"), model: "confirmed"});
      await tick();
      assert.equal(model.value, "confirmed");
      assert.equal(effort.value, "xhigh");
      assert(model.disabled && save.disabled);
      assert.deepEqual(providers, changed ? ["pool", "openai"] : ["pool"]);
      choices.resolve(["confirmed", "compatible", "limited"].map(model => ({
        model, supportedReasoningEfforts: (model === "limited" ? ["low"] : ["xhigh", "high"]).map(reasoningEffort => ({reasoningEffort})),
      })));
      await tick();
      assert(!model.disabled && save.disabled);
      model.value = "compatible";
      await model.emit("change");
      assert.equal(effort.value, "xhigh");
      assert(!save.disabled);
      effort.value = "high";
      await effort.emit("change");
      model.value = "confirmed";
      await model.emit("change");
      assert.equal(effort.value, "high");
      model.value = "limited";
      await model.emit("change");
      assert.equal(effort.value, "");
      assert(save.disabled);
      return;
    }
    const expected = scenario === "scope withdrawn" ? 0 : 1;
    assert.equal(reads, expected);
    assert.equal(modelReads, writable ? expected : 0);
    if (!writable) assert(node("provider").disabled);
    if (expected) assert.equal(node("settings-status").textContent, "");
    await node("settings-open").emit("click");
    await tick();
    assert.equal(reads, expected, "an already open dialog must not read again");
  });
});

function creationSelectionHelpers() {
  const source=readFileSync(__dirname+"/static/app.js","utf8");
  const anchors=["  const isPiCreation = ","  const selectedCreationOption = ","  const textOnlyCreation = ",
    "  const managedCreationAttachments = ","  const creationUploadsHeld = ",
    "  const fixedCreationProvider = ","  const creationProviderProjections = ","  const creationProviderOptions = ",
    "  const creationProviderProfile = ","  const piCreationDigest = ","  const creationProviderAllowed = ",
    "  const creationDaybreakSupported = ","  const creationDaybreakEnabled = ","  const creationUsesSubscription = ",
    "  const daybreakBluePreset = ","  const roleDaybreakPreset = ","  const installedCreationDaybreakPreset = ",
    "  const creationDaybreakPreset = ","  const creationLeadEdited = ","  const creationPresetLead = ",
    "  const applyCreationPresetDraft = ","  const startingModelRows = ","  const renderCreationStartingPreset = ",
    "  const fixedTeamOptions = ","  const defaultCreationTeam = ",
    "  const creationTeamVisible = ","  const fixedPairAvailable = ","  const fixedTeamOption = ",
    "  const fixedCreationLead = ",
    "  const creationPresetModelOptions = ",
    "  const supportsCreationPreview = ","  const applyFixedCreationProvider = ",
    "  const renderCreationProviders = ","  const updateAutomaticGoalsCreation = ","  const creationSelectionEpochs = ",
    "  const creationSelectionEpoch = ","  const invalidateCreationSelection = ","  const piCreationModels = "];
  const offsets=anchors.map(anchor=>{
    const start=source.indexOf(anchor);
    assert(start>=0 && source.indexOf(anchor,start+anchor.length)===-1);
    return start;
  });
  assert(offsets.every((offset,index)=>index===0 || offset>offsets[index-1]));
  const block=source.slice(offsets[0],offsets.at(-1));
  assert.equal(block.match(/^  const /gm).length,anchors.length-1);
  const providerValue=source.indexOf("  const creationProviderValue = ");
  const providerHelp=source.indexOf("  const updateCreationProviderHelp = ",providerValue);
  assert(providerValue>0 && providerHelp>providerValue);
  return vm.runInNewContext(block+source.slice(providerValue,providerHelp)+
    '\n({isPiCreation,textOnlyCreation,fixedCreationProvider,fixedTeamOption,fixedCreationLead,creationProviderOptions,creationProviderProfile,creationProviderAllowed,installedCreationDaybreakPreset,creationPresetLead,startingModelRows,applyCreationPresetDraft,updateAutomaticGoalsCreation,creationSelectionEpoch,invalidateCreationSelection})');
}

test("one Daybreak choice previews per-role models with a lead-only edit", () => {
  const ui = creationSelectionHelpers();
  const marker = "roles1_sol_next_astra_other";
  const member = JSON.stringify([{role:"designer",model:"other",effort:"xhigh"}]);
  const team = {value:"delegated",dataset:{leadModel:"sol",leadEffort:"high",
    daybreakBlueLeadModel:"next",daybreakBlueMembers:member,
    directDaybreakLeadModel:"next",directDaybreakMembers:member}};
  for (const direct of [false,true]) {
    const option = {dataset:{},hasAttribute:key=>direct && key==="data-text-only"};
    const form = {id:"new-session-form",dataset:{codexDaybreakPolicy:marker,directDaybreakPolicy:marker,
      daybreakStartingModel:"legacy"},elements:{team:{selectedOptions:[team]},
      backend:{value:direct?"snajpagent":"codex",selectedOptions:[option]},
      daybreak:{value:"true",dataset:{preset:marker}},model:{value:"override"},effort:{value:"xhigh"}}};
    assert.equal(ui.installedCreationDaybreakPreset(form),marker);
    assert.equal(ui.creationPresetLead(form).model,"next");
    assert.equal(ui.creationPresetLead(form).effort,"high");
    assert.equal(JSON.stringify(ui.startingModelRows(form)),JSON.stringify([
      {role:"lead",model:"override",effort:"xhigh"},{role:"designer",model:"other",effort:"xhigh"}]));
  }
});

test("20 one-second ticks coalesce catalog reads; pause retires old success/error/finally", async () => {
  const {createProviderPreview}=await import(moduleURL);
  for(const failOld of [false,true]) {
    const reads=[];const preview=createProviderPreview({onChange:()=>{},request:(url,options)=>new Promise((resolve,reject)=>reads.push({url,signal:options.signal,resolve,reject}))});
    const old=preview.refresh();for(let i=0;i<20;i++)void preview.refresh();assert.equal(reads.length,1);
    preview.pause();assert(reads[0].signal.aborted);await preview.refresh();assert.equal(reads.length,1);
    const fresh=preview.resume();assert.equal(reads.length,2);
    if(failOld)reads[0].reject(Error("old"));else reads[0].resolve({...catalog,active:"pool"});await old;
    assert.equal(preview.refresh(),fresh);assert.equal(preview.state().catalog,null);
    reads[1].resolve(catalog);await tick();assert.equal(reads.length,3);
    reads[2].resolve({provider:{id:"openai"},windows:[]});await fresh;
    assert.equal(preview.state().catalog.active,"openai");assert.equal(preview.state().failed,false);preview.stop();
  }
});

test("member-count recovery releases the catalog gate while provider limits remain pending", async () => {
  const {createProviderPreview}=await import(moduleURL);
  const identity="a".repeat(64),generation="b".repeat(64),calls=[];
  let time=0,catalogReads=0,releaseSlow;
  const preview=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,includeCards:true,now:()=>time,onChange:()=>{},request:url=>{
    calls.push(url);
    if(url.startsWith("/api/codex-providers")) {
      catalogReads++;
      return Promise.resolve({...catalog,memberCounts:catalogReads===1?
        {session:"one",identity,state:"unavailable",reason:"busy"}:
        {session:"one",identity,state:"known",counts:{openai:1,pool:1},rosterRevision:"7",bindingRevision:"9",generation}});
    }
    const id=new URL(url,"http://fixture").searchParams.get("provider");
    if(id==="openai") return new Promise(resolve=>{releaseSlow=resolve;});
    return Promise.resolve({provider:{id},windows:[]});
  }});
  const initial=preview.refresh();await tick();
  assert.equal(catalogReads,1);assert.equal(preview.state().memberCountsState,"unavailable");
  assert.equal(preview.retryIfDue(),null);time=1999;assert.equal(preview.retryIfDue(),null);
  time=2000;const recovery=preview.retryIfDue();assert(recovery);await tick();
  assert.equal(preview.retryIfDue(),null,"a due tick launched a duplicate catalog read");
  assert.equal(catalogReads,2,"pending provider limits kept the catalog gate occupied");
  assert.equal(preview.state().memberCountsState,"known");
  assert.equal(calls.filter(url=>url.includes("provider=openai")).length,1,"recovery duplicated the pending provider read");
  assert.equal(calls.filter(url=>url.includes("provider=pool")).length,1,"recovery bypassed the fresh provider cache");
  time=60000;assert.equal(preview.retryIfDue(),null,"known counts retained recovery polling");
  releaseSlow({provider:{id:"openai"},windows:[]});await Promise.all([initial,recovery]);preview.stop();
});

test("member-count recovery applies bounded backoff and excludes hard refusals", async () => {
  const {createProviderPreview}=await import(moduleURL);
  const identity="a".repeat(64),generation="b".repeat(64);
  let time=0,reads=0,known=false;
  const preview=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,now:()=>time,onChange:()=>{},request:async url=>{
    if(url.startsWith("/api/codex-providers")) {
      reads++;
      return {...catalog,memberCounts:known?
        {session:"one",identity,state:"known",counts:{openai:1,pool:0},rosterRevision:"7",bindingRevision:"9",generation}:
        {session:"one",identity,state:"unavailable",reason:"busy"}};
    }
    return {provider:{id:new URL(url,"http://fixture").searchParams.get("provider")},windows:[]};
  }});
  await preview.refresh();
  for(const due of [2000,6000,14000,30000,60000,90000]) {
    time=due-1;assert.equal(preview.retryIfDue(),null);
    time=due;await preview.retryIfDue();
  }
  assert.equal(reads,7);known=true;time=120000;await preview.retryIfDue();
  assert.equal(preview.state().memberCountsState,"known");time=999999;assert.equal(preview.retryIfDue(),null);
  preview.stop();
  for(const memberCounts of [
    {session:"one",identity,state:"unsupported",reason:"unsupported_scope"},
    {session:"one",identity,state:"unavailable",reason:"identity_changed"},
    {session:"one",identity,state:"unavailable",reason:"generation_changed"},
  ]) {
    let clock=0;
    const hard=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,now:()=>clock,onChange:()=>{},request:async url=>
      url.startsWith("/api/codex-providers")?{...catalog,memberCounts}:{provider:{id:"openai"},windows:[]}});
    await hard.refresh();clock=60000;assert.equal(hard.retryIfDue(),null);hard.stop();
  }
  let clock=0;
  const auth=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,now:()=>clock,onChange:()=>{},request:async url=>{
    if(url.startsWith("/api/codex-providers")) throw Object.assign(Error("refused"),{status:403});
    return {provider:{id:"openai"},windows:[]};
  }});
  await auth.refresh();clock=60000;assert.equal(auth.retryIfDue(),null);auth.stop();
  clock=0;let transientReads=0;
  const transient=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,now:()=>clock,onChange:()=>{},request:async url=>{
    if(url.startsWith("/api/codex-providers") && transientReads++===0) throw new DOMException("deadline","TimeoutError");
    if(url.startsWith("/api/codex-providers")) return {...catalog,memberCounts:{session:"one",identity,state:"known",counts:{openai:1,pool:0},rosterRevision:"7",bindingRevision:"9",generation}};
    return {provider:{id:"openai"},windows:[]};
  }});
  await transient.refresh();transient.pause();clock=2000;assert.equal(transient.retryIfDue(),null,"paused preview retained due work");
  await transient.resume();assert.equal(transientReads,2);assert.equal(transient.state().memberCountsState,"known");transient.stop();
});

test("cold transient catalog failures retain the bounded member-count retry", async () => {
  const {createProviderPreview}=await import(moduleURL);
  const identity="a".repeat(64),generation="b".repeat(64);
  for(const [name,failure] of [
    ["timeout",()=>new DOMException("deadline","TimeoutError")],
    ["server",()=>Object.assign(Error("temporary"),{status:503})],
  ]) {
    let time=0,reads=0;
    const preview=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,now:()=>time,onChange:()=>{},request:async url=>{
      if(url.startsWith("/api/codex-providers")&&reads++===0)throw failure();
      if(url.startsWith("/api/codex-providers"))return {...catalog,memberCounts:{session:"one",identity,state:"known",counts:{openai:1,pool:0},rosterRevision:"7",bindingRevision:"9",generation}};
      return {provider:{id:"openai"},windows:[]};
    }});
    await preview.refresh();
    assert.equal(preview.state().confirmedMemberCounts,null,`${name} fabricated a cold display`);
    assert.equal(preview.state().memberCountsState,"unavailable");
    time=1999;assert.equal(preview.retryIfDue(),null,`${name} retried before the existing due time`);
    time=2000;await preview.retryIfDue();
    assert.equal(reads,2,`${name} did not use the bounded recovery tick`);
    assert.equal(preview.state().memberCountsState,"known");
    preview.stop();
  }
});

test("member-count invalidation fences a delayed catalog response and starts a fresh read", async () => {
  const {createProviderPreview}=await import(moduleURL);
  const identity="a".repeat(64),generation="b".repeat(64),pending=[];
  let catalogReads=0;
  const known=counts=>({...catalog,memberCounts:{session:"one",identity,state:"known",counts,rosterRevision:"7",bindingRevision:"9",generation}});
  const preview=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,onChange:()=>{},request:(url,options)=>{
    if(url.startsWith("/api/codex-providers")) {
      catalogReads++;
      if(catalogReads===1)return Promise.resolve(known({openai:1,pool:0}));
      return new Promise(resolve=>pending.push({resolve,signal:options.signal}));
    }
    return Promise.resolve({provider:{id:"openai"},windows:[]});
  }});
  await preview.refresh();
  const delayed=preview.refresh();await tick();assert.equal(catalogReads,2);
  preview.invalidateMemberCounts();assert.equal(pending[0].signal.aborted,true);
  const fresh=preview.refresh();await tick();assert.equal(catalogReads,3,"invalidation coalesced with the retired catalog read");
  pending[0].resolve(known({openai:0,pool:1}));await delayed;
  assert.equal(preview.state().memberCounts,null,"late pre-invalidation counts were installed");
  assert.equal(preview.retryIfDue(),null,"late pre-invalidation counts rearmed recovery");
  pending[1].resolve(known({openai:1,pool:0}));await fresh;
  assert.equal(preview.state().memberCountsState,"known");assert.deepEqual(preview.state().memberCounts.counts,{openai:1,pool:0});
  preview.stop();
});

test("hard scoped catalog refusal stays latched through transient failure until a valid catalog", async t => {
  const helpers=await import(moduleURL),{createResetCreditAction}=await import(pathToFileURL(__dirname+"/static/reset-credits.js"));
  const source=readFileSync(__dirname+"/static/app.js","utf8"),start=source.indexOf("    const resetDetailContext = "),end=source.indexOf("    const content = ",start);
  assert(start>0&&end>start);
  for(const [name,transient] of [
    ["timeout",()=>new DOMException("deadline","TimeoutError")],
    ["server",()=>Object.assign(Error("temporary"),{status:503})],
  ])await t.test(name,async()=>{
    const identity="a".repeat(64),generation="b".repeat(64),providerCatalog={...catalog,default:"openai"};
    const known={session:"one",identity,state:"known",counts:{openai:1,pool:0},rosterRevision:"7",bindingRevision:"9",generation};
    const raw={provider:{id:"openai"},canReset:true,accountScope:"a".repeat(64),updatedAt:Date.now(),windows:[],rateLimitResetCredits:{availableCount:1,credits:[{id:"raw-credit",status:"available",resetType:"codexRateLimits",expiresAt:null}]}};
    let catalogReads=0,limitReads=0,finishLimit;
    const preview=helpers.createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,onChange:()=>{},request:url=>{
      if(url.startsWith("/api/codex-providers")) {
        catalogReads++;
        if(catalogReads===1||catalogReads===4)return Promise.resolve({...providerCatalog,memberCounts:known});
        if(catalogReads===2)return Promise.reject(Object.assign(Error("refused"),{status:403}));
        return Promise.reject(transient());
      }
      if(limitReads++===0)return Promise.resolve(raw);
      return new Promise(resolve=>{finishLimit=resolve;});
    }});
    await preview.refresh();assert.equal(preview.state().failed,false);
    const lateLimit=preview.refreshProvider("openai",true);await tick();
    await preview.refresh();assert.equal(preview.state().failed,true);
    await preview.refresh();assert.equal(preview.state().failed,true,`${name} cleared the hard catalog refusal`);
    finishLimit({...raw,updatedAt:Date.now()+1});await lateLimit;
    assert.equal(preview.state().failed,true,`${name} allowed late raw success to clear the hard refusal`);

    const node=()=>({children:[],textContent:"",listeners:{},append(...children){this.children.push(...children);},replaceChildren(...children){this.children=children;},addEventListener(type,fn){this.listeners[type]=fn;}});
    const details=node(),posts=[],saved=[],prompts=[],records=new Map(),context={...helpers,details,dialog:{open:true},limitsPanel:{dataset:{nativeControls:"true"}},client:{isCurrentConversation:()=>true},conversationID:"one",currentThreadId:"thread-1",body:{dataset:{conversationScope:"original-worker",piGeneration:""}},limitsSnapshot:null,providers:preview,resetStatus:node(),resetFeedback(){},document:{createElement:node},renderLimitWindows(){},formatCreditBalance:()=>null,creditFormatter:new Intl.NumberFormat()};
    const api=vm.runInNewContext(source.slice(start,end)+'\n({render:renderAccountDetails})',context);
    context.resetAction=createResetCreditAction({request:async(path,options)=>{posts.push({path,body:JSON.parse(options.body)});return {outcome:"reset"};},store:{load:()=>[...records.values()],available:()=>true,store:value=>{saved.push(value);records.set(value.id,value);return true;},remove:id=>records.delete(id)},withLock:operation=>operation(),refresh:async()=>{},onChange:()=>api.render(),confirm:prompt=>{prompts.push(prompt);return true;},randomUUID:()=>"exact-attempt"});
    api.render();const button=details.children.flatMap(child=>child.children||[]).concat(details.children).find(child=>child.textContent==="Use reset…");
    assert(button);assert.equal(button.disabled,true);await button.listeners.click();await tick();
    assert.deepEqual([prompts.length,saved.length,posts.length],[0,0,0],`${name} hard refusal admitted a reset`);
    await preview.refresh();assert.equal(preview.state().failed,false,`${name} did not recover after a fresh valid catalog`);
    api.render();const recovered=details.children.flatMap(child=>child.children||[]).concat(details.children).find(child=>child.textContent==="Use reset…");
    assert(recovered);assert.equal(recovered.disabled,false);
    preview.stop();
  });
});

test("preview selection makes only reads and ignores an earlier provider response", async () => {
  const {createProviderPreview} = await import(moduleURL);
  const reads = new Map(), calls = [];
  const preview = createProviderPreview({request: url => {
    calls.push(url);
    if (url === "/api/codex-providers") return Promise.resolve(catalog);
    return new Promise(resolve => reads.set(url, resolve));
  },onChange:()=>{}});
  const initial = preview.refresh(); await tick();
  preview.select("pool"); await tick();
  reads.get("/api/codex-limits?provider=pool")({provider:{id:"pool"},windows:[]}); await tick();
  reads.get("/api/codex-limits?provider=openai")({provider:{id:"openai"},windows:[]}); await initial;
  assert.equal(preview.state().selected,"pool");
  assert.equal(preview.state().snapshot.provider.id,"pool");
  assert.equal(preview.state().catalog.active,"openai");
  assert(calls.every(url => !url.includes("switch") && !url.includes("cancel")));
});

test("preview coalesces reads and retains a stale snapshot on failure", async () => {
  const {createProviderPreview} = await import(moduleURL);
  let time = 0, count = 0, fail = false;
  const preview = createProviderPreview({now:()=>time,request: async url => {
    if (url === "/api/codex-providers") return catalog;
    count++; await tick(); if (fail) throw new Error("Unavailable");
    return {provider:{id:"openai"},windows:[],updatedAt:"2026-01-01T00:00:00Z"};
  },onChange:()=>{}});
  await preview.refresh(); assert.equal(count,1);
  await Promise.all([preview.refreshPreview(),preview.refreshPreview()]); assert.equal(count,1);
  time=31000;fail=true;
  await Promise.all([preview.refreshPreview(),preview.refreshPreview()]); assert.equal(count,2);
  assert.equal(preview.state().failed,true);assert.equal(preview.state().snapshot.provider.id,"openai");
});

test("session scope changes ignore an outstanding catalog for the old scope", async () => {
  const {createProviderPreview}=await import(moduleURL);
  let release;
  const preview=createProviderPreview({session:"one",onChange:()=>{},request:async url=>{
    if(url==="/api/codex-providers?session=one") return new Promise(resolve=>{release=resolve;});
    if(url==="/api/codex-providers?session=two") return {...catalog,session:"two",active:"pool"};
    return {provider:{id:new URL(url,"http://fixture").searchParams.get("provider")},windows:[]};
  }});
  const old=preview.refresh();await tick();await preview.setSession("two");
  release({...catalog,session:"one"});await old;
  assert.equal(preview.state().catalog.session,"two");assert.equal(preview.state().selected,"pool");
});

test("member counts keep their fixed scope and refuse stale or incomplete revisions", async () => {
  const {createProviderPreview}=await import(moduleURL);
  const identity="a".repeat(64), generation="b".repeat(64), calls=[];
  let failure=null,answer={...catalog,memberCounts:{session:"one",identity,state:"unavailable",reason:"busy"}};
  const preview=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,onChange:()=>{},request:async url=>{
    calls.push(url);
    if(url.startsWith("/api/codex-providers")){if(failure)throw failure;return answer;}
    return {provider:{id:new URL(url,"http://fixture").searchParams.get("provider")},windows:[]};
  }});
  await preview.refresh();
  assert.match(calls[0],/session=one/);assert.match(calls[0],/memberSession=one/);assert.match(calls[0],new RegExp(`memberIdentity=${identity}`));
  assert.equal(preview.state().memberCounts,null);assert.equal(preview.state().memberCountsState,"unavailable");
  answer={...catalog,memberCounts:{session:"one",identity,state:"known",counts:{openai:1,pool:2},rosterRevision:"7",bindingRevision:"9",generation}};
  await preview.refresh();
  assert.deepEqual(preview.state().memberCounts.counts,{openai:1,pool:2});assert.equal(preview.state().memberCountsState,"known");
  answer={...catalog,memberCounts:{session:"one",identity,state:"unavailable",reason:"busy"}};
  await preview.refresh();assert.equal(preview.state().memberCounts.counts.pool,2);assert.equal(preview.state().confirmedMemberCounts.counts.pool,2);assert.equal(preview.state().memberCountsState,"unavailable");assert.equal(preview.state().memberCountsFailed,true);
  failure=new DOMException("deadline","TimeoutError");await preview.refresh();assert.equal(preview.state().confirmedMemberCounts.counts.pool,2,"deadline discarded last confirmed counts");
  failure=Object.assign(Error("temporary"),{status:503});await preview.refresh();assert.equal(preview.state().confirmedMemberCounts.counts.pool,2,"5xx discarded last confirmed counts");
  failure=new SyntaxError("malformed");await preview.refresh();assert.equal(preview.state().confirmedMemberCounts,null,"malformed response retained last confirmed counts");
  failure=null;answer={...catalog,memberCounts:{session:"one",identity,state:"unavailable",reason:"busy"}};
  await preview.refresh();assert.equal(preview.state().confirmedMemberCounts,null,"busy response revived malformed-invalidated counts");
  answer={...catalog,memberCounts:{session:"one",identity,state:"known",counts:{openai:1,pool:2},rosterRevision:"8",bindingRevision:"9",generation}};
  await preview.refresh();assert.equal(preview.state().memberCountsState,"known");
  answer={...catalog,memberCounts:{session:"one",identity:"c".repeat(64),state:"known",counts:{openai:1,pool:2},rosterRevision:"8",bindingRevision:"9",generation}};
  await preview.refresh();assert.equal(preview.state().memberCounts,null);assert.equal(preview.state().confirmedMemberCounts,null);assert.equal(preview.state().memberCountsState,"unavailable");
  answer={...catalog,memberCounts:{session:"one",identity,state:"unavailable",reason:"busy"}};
  await preview.refresh();assert.equal(preview.state().confirmedMemberCounts,null,"busy response revived hard-invalidated counts");
  answer={...catalog,memberCounts:{session:"one",identity,state:"known",counts:{openai:1},rosterRevision:"8",bindingRevision:"9",generation}};
  await preview.refresh();assert.equal(preview.state().memberCounts,null);assert.equal(preview.state().memberCountsState,"unavailable");
  answer={...catalog,memberCounts:{session:"one",identity,state:"known",counts:{openai:1,pool:2},rosterRevision:"8",bindingRevision:"9",generation}};
  await preview.refresh();assert.equal(preview.state().memberCountsState,"known");
  answer={...catalog,memberCounts:{session:"one",identity,state:"known",counts:{openai:2,pool:1},rosterRevision:"6",bindingRevision:"9",generation}};
  await preview.refresh();assert.equal(preview.state().memberCounts,null,"regressed revision retained an invalid confirmed count");assert.equal(preview.state().confirmedMemberCounts,null);
  answer={...catalog,memberCounts:{session:"one",identity,state:"known",counts:{openai:3,pool:0},rosterRevision:"1",bindingRevision:"1",generation:"c".repeat(64)}};
  await preview.refresh();assert.deepEqual(preview.state().memberCounts.counts,{openai:3,pool:0},"new admitted generation did not replace its prior snapshot");
  const before=calls.length;await preview.setSession("");
  const fixed=calls.slice(before).find(call=>call.startsWith("/api/codex-providers"));
  assert.match(fixed,/memberSession=one/);assert.doesNotMatch(fixed,/[?&]session=/);
});

test("validated page seed renders immediately and starts each raw provider read once", async () => {
  const {createProviderPreview}=await import(moduleURL);
  const identity="a".repeat(64),generation="b".repeat(64),calls=[];
  const initial={...catalog,session:"one",memberCounts:{session:"one",identity,state:"known",counts:{openai:1,pool:1},rosterRevision:"7",bindingRevision:"9",generation,observedAt:"2026-12-06T00:00:00Z"}};
  let releaseCatalog;
  const preview=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,initial,includeCards:true,onChange:()=>{},request:url=>{
    calls.push(url);
    if(url.startsWith("/api/codex-providers"))return new Promise(resolve=>{releaseCatalog=resolve;});
    return Promise.resolve({provider:{id:new URL(url,"http://fixture").searchParams.get("provider")},windows:[]});
  }});
  assert.equal(preview.state().memberCountsState,"known");assert.deepEqual(preview.state().confirmedMemberCounts.counts,{openai:1,pool:1});
  await preview.start();
  assert.equal(calls.filter(url=>url.includes("/api/codex-limits")).length,2,"seed duplicated or omitted raw provider reads");
  const refresh=preview.refresh();await tick();
  assert.equal(preview.state().memberCountsState,"known","pending normal refresh hid the seeded subset");
  releaseCatalog({...catalog,session:"one",memberCounts:{session:"one",identity,state:"unavailable",reason:"busy"}});await refresh;
  assert.equal(preview.state().memberCountsState,"unavailable");assert.deepEqual(preview.state().confirmedMemberCounts.counts,{openai:1,pool:1});
  assert.equal(calls.filter(url=>url.includes("/api/codex-limits")).length,2,"normal refresh duplicated seeded raw provider reads");
  preview.stop();
});

test("validated pre-fork member counts retain binding revision zero", async () => {
  const {createProviderPreview}=await import(moduleURL);
  const identity="a".repeat(64),generation="b".repeat(64);
  const counts={session:"one",identity,state:"known",counts:{openai:0,pool:3},rosterRevision:"7",bindingRevision:"0",generation};
  let answer={...catalog,session:"one",memberCounts:counts};
  const preview=createProviderPreview({session:"one",memberSession:"one",memberIdentity:identity,
    initial:answer,includeCards:true,onChange:()=>{},request:async url=>url.startsWith("/api/codex-providers")?
      answer:{provider:{id:new URL(url,"http://fixture").searchParams.get("provider")},windows:[]}});
  assert.equal(preview.state().memberCountsState,"known");
  assert.deepEqual(preview.state().confirmedMemberCounts.counts,{openai:0,pool:3});
  await preview.start();await preview.refresh();
  assert.equal(preview.state().confirmedMemberCounts.bindingRevision,"0");
  answer={...catalog,session:"one",memberCounts:{session:"one",identity,state:"unsupported",reason:"unsupported_scope"}};
  await preview.refresh();
  assert.equal(preview.state().memberCounts,null);assert.equal(preview.state().confirmedMemberCounts,null);
  assert.equal(preview.state().memberCountsState,"unsupported");preview.stop();
});

test("provider summaries omit unknown values and retain exact reset qualifications", async () => {
  const {providerUsageSummary,providerResetSummary}=await import(moduleURL);
  assert.deepEqual(providerUsageSummary({windows:[]}),{known:false,text:"",label:"",urgency:""});
  const usage=providerUsageSummary({windows:[{windowDurationMins:300,usedPercent:35,resetsAt:1900000000},{windowDurationMins:10080,usedPercent:81,resetsAt:2000000000}]});
  assert.equal(usage.remaining,19);assert.equal(usage.window,"Weekly");assert.equal(usage.resetsAt,2000000000);assert.equal(usage.urgency,"warning");
  const invalidReset=providerUsageSummary({windows:[{windowDurationMins:300,usedPercent:35,resetsAt:Number.MAX_VALUE}]});
  assert.equal(invalidReset.remaining,65);assert.equal(invalidReset.resetsAt,null);
  assert.equal(providerResetSummary(null).text,"");
  const reset=providerResetSummary({availableCount:2,credits:[{status:"available",resetType:"codexRateLimits",expiresAt:9*86400}]},0);
  assert.equal(reset.text,"2 resets (9d)");assert.match(reset.label,/Earliest reported expiry/);assert.match(reset.label,/incomplete/);
});

test("operation status distinguishes waiting, applying and recovery", async () => {
  const {providerOperationText} = await import(moduleURL);
  assert.match(providerOperationText({phase:"waiting",target:"pool",blockers:["Session creation."]},catalog.providers),/switching to Pool.*Session creation/);
  assert.match(providerOperationText({phase:"applying",target:"pool",session:"one",stage:"closing",completed:1,total:2},catalog.providers),/All workers in session one.*Closing threads \(1\/2\)/);
  assert.equal(providerOperationText({phase:"recovery-required",target:"pool",message:"Recover this workspace."},catalog.providers),"Recover this workspace.");
  assert.equal(providerOperationText({phase:"failed",target:"pool",message:"Target unavailable."},catalog.providers),"Target unavailable.");
  assert.equal(providerOperationText({phase:"applied",target:"pool",message:"Some terminal clients need dev-session sync."},catalog.providers),"Some terminal clients need dev-session sync.");
});

test("cancellation feedback requires the exact local operation identity", async () => {
  const {providerOperationText} = await import(moduleURL);
  const canceled = {id:"old-operation",target:"pool",phase:"canceled"};
  assert.equal(providerOperationText(canceled,catalog.providers),"");
  assert.equal(providerOperationText(canceled,catalog.providers,"other-operation"),"");
  assert.equal(providerOperationText(canceled,catalog.providers,"old-operation"),"Provider switch canceled.");
});

// Execute the shipped provider event wiring with synthetic DOM controls and API
// responses; these tests never submit a switch to a running workspace.
async function popup(backend) {
  const helpers = await import(moduleURL);
  const control = () => {
    const listeners = new Map();
    return {options:[],children:[],value:"",ownText:"",hidden:false,disabled:false,dataset:{},
      get textContent(){return this.ownText+this.children.map(child=>child.textContent).join("");},
      set textContent(value){this.ownText=value;this.children=[];},
      append(...children){this.children.push(...children);},setAttribute(){},removeAttribute(){},matches(){return false;},querySelector(){return {disabled:false};},
      addEventListener(type,fn) {listeners.set(type,fn);},
      emit(type) {listeners.get(type)?.();},
      replaceChildren(...options) {this.ownText="";this.options=options;this.children=options;}};
  };
  const controls = new Map(["controls","select","scope","switch","inherit","cancel","recover","dismiss","action-error","status","active"].map(name => [name,control()]));
  const dialog = control(); dialog.open=backend.dialogOpen??true;
  dialog.querySelector = selector => controls.get(selector.match(/\[data-provider-(.*)\]/)[1]);
  dialog.close = () => {dialog.open=false;dialog.emit("close");};
  const limitsPanel=control();limitsPanel.querySelector=()=>null;limitsPanel.id="codex-limits-panel";
  let poll;
  const context = {dialog,...helpers,createProviderPreview:options=>helpers.createProviderPreview({...options,now:()=>backend.now??Date.now()}),
    slug:backend.slug||"",body:{dataset:{sessionObservation:backend.memberIdentity||""},classList:{contains:()=>false}},refreshPolicy:{retryInitialMs:2000,retryMaxMs:30000},providers:null,providerBusy:false,providerAttempt:null,observedActiveProvider:"",
    applySelectedMemberProvider:()=>true,
    client:{},providerCatalogSnapshot:null,limitsPanel,toggle:control(),updateLimitsOverviewMode(){},limitsSnapshot:null,limitsLeaving:false,limits:{invalidate(){},refresh:async()=>{}},renderAccountDetails(){},
    crypto:{randomUUID},document:{addEventListener(){},hidden:false,createElement:control,dispatchEvent(){},querySelector:()=>null,getElementById:control},CustomEvent:class {},
    setInterval:fn => {poll=fn;return 1;},clearInterval(){},addEventListener(){},
    request:async (url,options) => {
      if (url === "/api/codex-providers" || url.startsWith("/api/codex-providers?")) {
        backend.catalogCalls=(backend.catalogCalls||0)+1;
        return backend.catalog ? backend.catalog(url) : {...catalog,operation:backend.operation ? {...backend.operation} : null};
      }
      if (url.startsWith("/api/codex-limits?")) {
        const id=new URL(url,"http://fixture").searchParams.get("provider");
        backend.limitCalls??={};backend.limitCalls[id]=(backend.limitCalls[id]||0)+1;
        return backend.limit ? backend.limit(id) : {provider:{id},windows:[]};
      }
      const body=JSON.parse(options.body);
      if (url.endsWith("/switch")) backend.operation={id:body.idempotencyKey,target:body.providerId,phase:"waiting"};
      else if(url.endsWith("/dismiss")) backend.operation={...backend.operation,dismissed:true};
      else {
        assert.equal(url,"/api/codex-providers/cancel");
        assert.equal(body.operationId,backend.operation.id);
        if (backend.beforeCancel) await backend.beforeCancel();
        backend.operation={...backend.operation,phase:"canceled"};
      }
      return {...catalog,operation:backend.operation};
    }};
  const source=readFileSync(__dirname+"/static/app.js","utf8");
  const start=source.indexOf('    const providerControls = dialog.querySelector("[data-provider-controls]");');
  const end=source.indexOf('    globalThis.addEventListener("storage"',start);
  assert(start>=0 && end>start);
  const api=vm.runInNewContext(source.slice(start,end)+'\n({refresh:()=>providers.refresh(),state:()=>providers.state()})',context);
  await tick();
  return {dialog,...Object.fromEntries(controls),refresh:api.refresh,state:api.state,poll:async()=>{poll();await tick();},
    selectProvider:async id=>{controls.get("select").value=id;controls.get("select").emit("change");await tick();}};
}

test("closed sidebar recovers member counts on the existing poll while one provider limit stays pending", async () => {
  const identity="a".repeat(64),generation="b".repeat(64);let releaseSlow;
  const backend={dialogOpen:false,slug:"one",memberIdentity:identity,now:0,
    catalog(){return {...catalog,session:"one",memberCounts:this.catalogCalls===1?
      {session:"one",identity,state:"unavailable",reason:"busy"}:
      {session:"one",identity,state:"known",counts:{openai:1,pool:1},rosterRevision:"7",bindingRevision:"9",generation}};},
    limit(id){return id==="openai"?new Promise(resolve=>{releaseSlow=resolve;}):Promise.resolve({provider:{id},windows:[]});}};
  const view=await popup(backend);
  assert.equal(backend.catalogCalls,1);assert.equal(view.state().memberCountsState,"unavailable");
  backend.now=1000;await view.poll();assert.equal(backend.catalogCalls,1);
  backend.now=2000;await view.poll();assert.equal(backend.catalogCalls,2);
  assert.equal(view.state().memberCountsState,"known");assert.deepEqual(view.state().memberCounts.counts,{openai:1,pool:1});
  assert.deepEqual(backend.limitCalls,{openai:1,pool:1});
  releaseSlow({provider:{id:"openai"},windows:[]});await tick();
});

test("historical and other-tab cancellations stay hidden on load and polling", async () => {
  const backend={operation:{id:"verification",target:"pool",phase:"canceled"}};
  const first=await popup(backend);
  assert.equal(first.status.textContent,"");
  await first.poll();assert.equal(first.status.textContent,"");
  backend.operation={id:"other-tab",target:"pool",phase:"waiting"};
  await first.refresh();assert.match(first.status.textContent,/Switching to/);
  const second=await popup(backend);
  second.cancel.emit("click");await tick();
  assert.match(second.status.textContent,/Provider switch canceled\./);
  await first.poll();assert.equal(first.status.textContent,"");
  const reloaded=await popup(backend);
  assert.equal(reloaded.status.textContent,"");
});

test("accepted switch retains local feedback until close or preview change", async () => {
  const backend={operation:null};
  const ui=await popup(backend);
  await ui.selectProvider("pool");
  ui.switch.emit("click");await tick();
  assert.match(ui.status.textContent,/Switching to/);
  backend.operation={...backend.operation,phase:"canceled"};
  await ui.poll();assert.match(ui.status.textContent,/Provider switch canceled\./);
  ui.dialog.close();assert.equal(ui.status.textContent,"");
  ui.dialog.open=true;
  await ui.poll();assert.equal(ui.status.textContent,"");
  backend.operation={id:"next",target:"pool",phase:"waiting"};
  await ui.refresh();ui.cancel.emit("click");await tick();
  assert.match(ui.status.textContent,/Provider switch canceled\./);
  await ui.selectProvider("openai");assert.equal(ui.status.textContent,"");
  await ui.poll();assert.equal(ui.status.textContent,"");
});

test("closing a popup during cancellation prevents late feedback", async () => {
  let release;
  const backend={operation:{id:"waiting",target:"pool",phase:"waiting"},
    beforeCancel:()=>new Promise(resolve=>{release=resolve;})};
  const ui=await popup(backend);
  ui.cancel.emit("click");await tick();
  ui.dialog.close();release();await tick();
  ui.dialog.open=true;
  await ui.poll();assert.equal(ui.status.textContent,"");
  assert.equal(backend.operation.phase,"canceled");
});

test("sidebar follows its session after a default switch while the dialog previews workspace scope", async () => {
  const {createCodexLimitsReader} = require("./static/app.js");
  const calls = [], events = [];
  const context = {createCodexLimitsReader,slug:"page-session",observedActiveProvider:"openai",
    limits:null,limitsSnapshot:null,notice:{failure(){},success(){},begin(){}},
    applySelectedMemberProvider:()=>true,
    refreshPolicy:{limitsMs:0,limitsDeadlineMs:1000,retryInitialMs:0},
    document:{addEventListener(){},hidden:false,dispatchEvent:event=>events.push(event.type)},CustomEvent:class {constructor(type){this.type=type;}},
    // The preview is deliberately a different scope and must not supply the
    // page-session identity when its effective provider changes.
    providers:{refresh:()=>{throw new Error("workspace preview was used for the page session");}},
    request:async url=>{calls.push(url);return url.includes("codex-providers") ? {active:"pool",session:"page-session"} : {provider:{id:"pool"},windows:[]};}};
  const source=readFileSync(__dirname+"/static/app.js","utf8");
  const start=source.indexOf("    limits = createCodexLimitsReader(request,");
  const end=source.indexOf('\n    }\n    document.addEventListener("workspace-provider-changed"',start);
  assert(start>=0 && end>start);
  const api=vm.runInNewContext(source.slice(start,end)+'\n({refresh:()=>limits.refresh(true)})',context);
  await api.refresh();await tick();
  assert.equal(context.observedActiveProvider,"pool");
  assert.equal(context.limitsSnapshot.provider.id,"pool");
  assert(calls.includes("/api/codex-providers?session=page-session"));
  assert(calls.filter(url=>url.includes("codex-limits")).every(url=>url==="/api/codex-limits?session=page-session"));
  assert(events.includes("workspace-provider-changed"));
});

test("plan and fork creation load destination catalogs independently of the source session", async () => {
  const makeSelect = form => ({value:"",required:true,dataset:{},options:[],closest:()=>form,
    replaceChildren(){this.options=[];this.value="";},append(option){this.options.push(option);if(!this.value)this.value=option.value;}});
  const plan={id:"plan-session-form",dataset:{},elements:{provider:{value:"openai"}}};
  const source={id:"conversation",dataset:{},elements:{}};
  const fork={id:"fork-form",dataset:{},elements:{}};
  const planModel=makeSelect(plan),sourceModel=makeSelect(source),forkModel=makeSelect(fork),calls=[];
  const context={...creationSelectionHelpers(),piBackend:false,creationProviderValue:form=>form?.elements.provider?.dataset?.providerIntent??form?.elements.provider?.value??"",slug:"source",models:[],currentModel:"source-model",modelCatalogs:new Map(),selectModelCatalogs:new WeakMap(),selectModelReads:new WeakMap(),
    document:{addEventListener(){},querySelectorAll:()=>[sourceModel,planModel,forkModel],createElement:()=>({})},
    request:async url=>{calls.push(url);return [{model:url.includes("provider=openai")?"daybreak":url.includes("session=source")?"source-model":"default-model",displayName:"Fixture",isDefault:true}];},
    selectCreationSetting:(select,value)=>{select.value=value;},populateEfforts(){},pairedEffortSelect(){},applyCurrentSettings(){},applyMemberDefaults(){},restoreManagedCreationDrafts(){}};
  const text=readFileSync(__dirname+"/static/app.js","utf8");
  const start=text.indexOf("  const loadModels = async "),end=text.indexOf("\n  const bindModelSelects",start);
  const additionStart=text.indexOf("  const restorePiAdditionSelection = "),additionEnd=text.indexOf("\n  const applyCurrentSettings = ",additionStart);
  assert(start>=0&&end>start);
  assert(additionStart>=0&&additionEnd>additionStart);
  const api=vm.runInNewContext(text.slice(additionStart,additionEnd)+text.slice(start,end)+'\n({loadModels})',context);
  await api.loadModels();
  assert.equal(planModel.options[0].value,"daybreak");
  assert.equal(sourceModel.options[0].value,"source-model");
  assert.equal(forkModel.options[0].value,"default-model");
  fork.elements.provider={value:"openai",dataset:{providerIntent:"openai"}};
  await api.loadModels({querySelectorAll:()=>[forkModel]});
  assert.equal(forkModel.options[0].value,"daybreak");
  assert.equal(context.models[0].model,"source-model");
  assert(calls.includes("/api/models?provider=openai"));
  plan.elements.provider.value="pool";
  plan.elements.provider.dataset={providerIntent:""};
  planModel.value="";
  await api.loadModels({querySelectorAll:()=>[planModel]});
  assert.equal(planModel.options[0].value,"default-model");
  assert.equal(sourceModel.options[0].value,"source-model");
});


test("restoring a plan provider reloads its catalog and discards the outstanding default", async () => {
  const model={value:"",required:true,dataset:{},options:[],replaceChildren(){this.options=[];this.value="";},append(option){this.options.push(option);if(!this.value)this.value=option.value;}};
  const label={hidden:true};
  const form={id:"plan-session-form",dataset:{},elements:{provider:{value:"",dataset:{}},model},querySelectorAll:()=>[model],querySelector:()=>label};
  model.closest=()=>form;
  let releaseDefault;
  const calls=[];
  const context={...creationSelectionHelpers(),piBackend:false,creationProviderValue:form=>form?.elements.provider?.dataset?.providerIntent??form?.elements.provider?.value??"",slug:"source",models:[],currentModel:"",modelCatalogs:new Map(),selectModelCatalogs:new WeakMap(),selectModelReads:new WeakMap(),
    sessionPreparation:require("./static/preparation.js"),
    document:{addEventListener(){},querySelectorAll:()=>[model],createElement:()=>({})},
    request:url=>{calls.push(url);return url==="/api/models"?new Promise(resolve=>{releaseDefault=resolve;}):Promise.resolve([{model:"daybreak",isDefault:true}]);},
    selectCreationSetting:(select,value)=>{select.value=value;},populateEfforts(){},pairedEffortSelect(){},applyCurrentSettings(){},applyMemberDefaults(){},restoreManagedCreationDrafts(){},
    restoreDraftSelect:(select,value)=>{if(select)select.value=value;},restoreManagedCatalogRecovery:()=>null,updateCreationProviderHelp(){}};
  const source=readFileSync(__dirname+"/static/app.js","utf8");
  const start=source.indexOf("  const loadModels = async "),end=source.indexOf("\n  const bindModelSelects",start);
  const additionStart=source.indexOf("  const restorePiAdditionSelection = "),additionEnd=source.indexOf("\n  const applyCurrentSettings = ",additionStart);
  const restoreStart=source.indexOf("  const restoreManagedCreationDraft = "),restoreEnd=source.indexOf("\n  const restoreManagedCreationDrafts = ",restoreStart);
  assert(additionStart>=0&&additionEnd>additionStart);
  const api=vm.runInNewContext(source.slice(additionStart,additionEnd)+source.slice(start,end)+source.slice(restoreStart,restoreEnd)+'\n({loadModels,restoreManagedCreationDraft})',context);
  const old=api.loadModels(form);
  api.restoreManagedCreationDraft(form,{provider:"openai",model:"daybreak",effort:"high"});
  await tick();
  assert.equal(form.elements.provider.value,"openai");assert.equal(label.hidden,false);
  assert(calls.includes("/api/models?provider=openai"));
  assert.equal(model.options[0].value,"daybreak");
  releaseDefault([{model:"default-only",isDefault:true}]);await old;
  assert.equal(model.options[0].value,"daybreak");
  // An inherited draft must also replace the last explicit choice.
  api.restoreManagedCreationDraft(form,{model:"default-only",effort:"high"});await tick();
  assert.equal(form.elements.provider.value,"");assert.equal(model.options[0].value,"default-only");
});


test("failed duration is frozen and structured separately from the member and reason", async t => {
  const {providerOperationView}=await import(moduleURL);
  const operation={phase:"failed",target:"pool",stage:"capturing-settings",thread:"private-id",threadLabel:"architect0",completed:1,total:5,createdAt:"2026-10-18T17:16:58Z",updatedAt:"2026-10-18T17:17:04Z",finishedAt:"2026-10-18T17:17:04Z",reason:"cold_permissions_unsupported"};
  t.mock.method(Date,"now",()=>Date.parse("2026-10-18T18:00:00Z"));
  const first=providerOperationView(operation,catalog.providers);
  assert.equal(first.elapsed,"6s");assert.equal(first.count,"1 of 5");assert.equal(first.threadLabel,"architect0");
  Date.now=()=>Date.parse("2026-10-19T18:00:00Z");
  assert.equal(providerOperationView(operation,catalog.providers).elapsed,"6s");
  assert.match(first.reason,/permissions/);
});

test("failed results are dismissible and canceled preparation retains feedback", async () => {
  const backend={operation:{id:"failed-attempt",phase:"failed",target:"pool",message:"Preparation failed.",canCancel:false}};
  const ui=await popup(backend);
  assert.equal(ui.cancel.hidden,true);assert.equal(ui.dismiss.hidden,false);
  ui.dismiss.emit("click");await tick();
  assert.equal(backend.operation.phase,"failed");assert.equal(backend.operation.dismissed,true);assert.equal(ui.status.textContent,"");
  backend.operation={id:"preparing",phase:"applying",stage:"capturing-settings",canCancel:true,target:"pool"};
  await ui.refresh();assert.equal(ui.cancel.hidden,false);
  backend.operation.cancelRequested=true;backend.operation.canCancel=false;
  await ui.refresh();assert.match(ui.status.textContent,/Canceling provider switch/);assert.equal(ui.cancel.hidden,true);
});


// Exercise the creation initialization and event handlers from the shipped app.
async function creationProviders({locked=false, fail=false, blue=false}={}) {
  const source=readFileSync(__dirname+"/static/app.js","utf8");
  const selection=creationSelectionHelpers();
  const listeners=new Map(),help={textContent:""};
  const select={value:"",dataset:{},disabled:true,options:[],
    addEventListener:(name,fn)=>listeners.set("select-"+name,fn),closest:()=>form,
    replaceChildren(...options){this.options=options;this.value=options.find(x=>x.defaultSelected)?.value||"";}};
  const form={id:blue?"new-session-form":"",elements:{provider:select,model:{}},
    dataset:{requestLocked:locked?"true":"false",codexDaybreakPolicy:blue?"blue-v2":""},
    querySelector:()=>help,addEventListener:(name,fn)=>listeners.set(name,fn)};
  let resolve,reject;const reads=new Promise((yes,no)=>{resolve=yes;reject=no;});
  const reloads=[],cliRefreshes=[];
  let nextCatalog={...catalog,default:"openai"},readCount=0;
  const context={...selection,document:{addEventListener(){},querySelectorAll:()=>[form],createElement:()=>({})},request:()=>readCount++?Promise.resolve(nextCatalog):reads,
    queueMicrotask,loadModels:async f=>reloads.push(f),modelCatalogs:{clear(){}},
    selectModelCatalogs:new WeakMap(),renderCreationBackend(){},updateManagedFormSubmitEligibility(){},
    updateCreationCLI:()=>cliRefreshes.push(select.dataset.providerDefault),
    restoreDraftSelect:(target,value)=>{target.value=value;}};
  const start=source.indexOf("  const creationProviderValue = "),end=source.indexOf('  if (body.hasAttribute("data-index"))',start);
  const api=vm.runInNewContext(source.slice(start,end)+'\n({value:()=>creationProviderValue(form),refresh:()=>refreshCreationProvider(form)})',{...context,form});
  const changeStart=source.indexOf('  document.querySelectorAll("[data-creation-provider]").forEach'),changeEnd=source.indexOf("  let collaborationModes",changeStart);
  vm.runInNewContext(source.slice(start,source.indexOf("  for (const form",start))+source.slice(changeStart,changeEnd),{...context,document:{addEventListener(){},querySelectorAll:()=>[select]}});
  if(fail)reject(new Error("offline"));else resolve({...catalog,default:"openai"});
  await tick();
  return {select,form,help,reloads,cliRefreshes,value:api.value,changeDefault:async id=>{nextCatalog={...catalog,default:id,active:id};await api.refresh();},change:value=>{select.value=value;listeners.get("select-change")();},reset:async()=>{listeners.get("reset")();await tick();}};
}

test("creation separates workspace inheritance from every explicit provider",async()=>{
  const ui=await creationProviders();
  assert.equal(ui.select.disabled,false);assert.equal(ui.select.value,"");assert.equal(ui.value(),"");
  assert.deepEqual(ui.select.options.map(x=>x.value),["","openai","pool"]);
  assert.equal(ui.select.options[0].textContent,"Workspace default (Subscription)");assert.match(ui.help.textContent,/follows future default/);
  ui.change("pool");assert.equal(ui.value(),"pool");assert.match(ui.help.textContent,/keeps the selected provider/);
  ui.change("openai");assert.equal(ui.value(),"openai");
  ui.change("");assert.equal(ui.value(),"");
  ui.change("pool");await ui.reset();assert.equal(ui.select.value,"");assert.equal(ui.value(),"");
  assert.equal(ui.reloads.at(-1),ui.form);
});

test("creation provider loading respects a locked request and reports unavailable catalogs",async()=>{
  const locked=await creationProviders({locked:true});assert.equal(locked.select.disabled,true);assert.equal(locked.value(),"");
  const offline=await creationProviders({fail:true});assert.equal(offline.select.disabled,true);assert.equal(offline.value(),"");
  assert.match(offline.help.textContent,/Provider list unavailable/);
});


test("creation refreshes the workspace-default label while preserving explicit drafts and locked intent",async()=>{
  const inherited=await creationProviders();await inherited.changeDefault("pool");
  assert.equal(inherited.select.value,"");assert.equal(inherited.value(),"");
  assert.equal(inherited.select.options.find(x=>x.value==="").textContent,"Workspace default (Pool)");
  inherited.change("openai");assert.equal(inherited.value(),"openai");
  // A previously explicit choice stays explicit even if it becomes the default.
  await inherited.changeDefault("openai");assert.equal(inherited.select.value,"openai");assert.equal(inherited.value(),"openai");
  const locked=await creationProviders({locked:true});locked.select.dataset.providerIntent="openai";
  await locked.changeDefault("pool");assert.equal(locked.select.disabled,true);assert.equal(locked.select.value,"openai");assert.equal(locked.value(),"openai");
});

test("Blue New refreshes its CLI preview when the inherited provider changes",async()=>{
  const ui=await creationProviders({blue:true});
  await ui.changeDefault("pool");
  assert.equal(ui.value(),"");
  assert.deepEqual(ui.cliRefreshes,["openai","pool"]);
  assert.deepEqual(ui.reloads,[ui.form]);
});

test("structured waiting progress retains the concrete blocker",async()=>{
  const ui=await popup({operation:{id:"waiting",phase:"waiting",stage:"waiting-creation",target:"pool",blockers:["example: initial conversation creation is still running"]}});
  assert.match(ui.status.textContent,/example: initial conversation creation is still running/);
});


test("opening a fork refreshes the default independently of the pinned source", async () => {
  const ui=await creationProviders();
  ui.form.id="fork-form";
  const source=readFileSync(__dirname+"/static/app.js","utf8");
  const start=source.indexOf('  document.getElementById("fork-open")?.addEventListener');
  const end=source.indexOf('  forkDialog?.querySelector',start);
  let open,shown=false,refreshed=false;
  vm.runInNewContext(source.slice(start,end),{
    document:{addEventListener(){},getElementById:()=>({addEventListener:(_,handler)=>{open=handler;}})},
    forkForm:ui.form,forkDialog:{showModal(){shown=true;}},
    refreshCreationProvider:form=>{assert.equal(form,ui.form);refreshed=true;return ui.changeDefault("pool");},
  });
  open();await tick();
  assert(shown&&refreshed);
  assert.equal(ui.select.options[0].textContent,"Workspace default (Pool)");
  assert.equal(ui.value(),"");assert.equal(ui.reloads.at(-1),ui.form);
  ui.change("openai");const reloads=ui.reloads.length;
  await ui.changeDefault("openai");
  assert.equal(ui.value(),"openai");assert.equal(ui.reloads.length,reloads);
  const locked=await creationProviders({locked:true});
  await locked.changeDefault("pool");
  assert.equal(locked.reloads.length,0);assert(locked.select.disabled);
});

test("scoped provider reads use the common optional client and retain identity without usage", async () => {
  const {createSessionClient,createScopedProviderReader} = require("./static/app.js");
  let calls=0, available=true;
  const conversation={provider:async ({signal})=>{assert(signal instanceof AbortSignal);calls++;return {
    threadId:"member",generation:"generation-1",providerId:"member-route",providerLabel:"Member route",accountRef:"member-account",
    observedAt:"2026-11-18T00:00:00Z",usage:available ? {state:"available",metrics:{requests:0}} : {state:"unavailable",reason:"usage_unavailable"}};}};
  const client=createSessionClient("fixture",()=>{throw Error("global route fallback");},conversation);
  let shown;
  const reader=createScopedProviderReader(client,(snapshot,failed)=>{shown={snapshot,failed};},{threadId:"member",isCurrent:()=>true});
  await reader.refresh(); assert.equal(calls,1); assert.equal(shown.snapshot.metrics.requests,0);assert.equal(shown.snapshot.metrics.tokens,undefined);
  available=false;await reader.refresh(true);assert.equal(calls,2);assert.equal(shown.failed,false);
  assert.equal(shown.snapshot.provider.label,"Member route");assert.equal(shown.snapshot.providerInfo.accountRef,"member-account");
  assert.equal(shown.snapshot.providerInfo.usage.state,"unavailable");reader.pause();
});

test("scoped credits reach both real renderers without losing zero or availability", async () => {
  const {createScopedProviderReader}=require("./static/app.js");
  const source=readFileSync(__dirname+"/static/app.js","utf8");
  const {providerResetSummary}=await import(moduleURL);
  const slice=(from,to)=>{
    const a=source.indexOf(from),b=source.indexOf(to,a);
    assert(a>=0&&b>a,`missing renderer bounds ${from.trim()} and ${to.trim()}`);
    return source.slice(a,b);
  };
  const renderers=[
    slice("\n  const formatLimitDate = ","\n  const mountProtectedLimits = "),
    slice("\n    const creditFormatter = ","\n    const detailsButton = "),
    slice("\n    const renderAccountDetails = ","\n    const content = limitsPanel.querySelector"),
    slice("\n    const renderLimits = ","\n    const notice = "),
  ].join("\n");
  const control=()=>({ownText:"",children:[],dataset:{},setAttribute(){},addEventListener(){},
    get textContent(){return this.ownText+this.children.map(c=>c.textContent??String(c)).join("");},
    set textContent(v){this.ownText=v;this.children=[];},append(...c){this.children.push(...c);},replaceChildren(...c){this.ownText="";this.children=c;}});
  const mount=nativeControls=>{
    const details=control(),content=control(),provider=control(),toggle=control();toggle.hidden=false;
    const compactLabel=control(),compactValue=control();
    toggle.querySelector=selector=>({"[data-limits-compact-label]":compactLabel,"[data-limits-compact-value]":compactValue})[selector];
    const limitsPanel={dataset:{nativeControls:String(nativeControls)},
      querySelector:selector=>({"[data-limits-content]":content,"[data-limits-provider]":provider})[selector]};
    const context={providerResetSummary,details,toggle,limitsPanel,slug:"fixture",providers:null,limits:null,resetAction:null,limitsSnapshot:null,
      document:{createElement:control},resetDetailContext:()=>"fixture-context"};
    if(nativeControls)context.providers={state:()=>({catalog,snapshot:context.limitsSnapshot,selected:"route"})};
    const render=vm.runInNewContext(renderers+"\n(s=>{limitsSnapshot=s;renderLimits(s,false);renderAccountDetails();})",context);
    return {render,details,content,provider,toggle};
  };
  for(const [credits,detail,compact] of [
    [{hasCredits:true,unlimited:false,balance:"17.25"},"Credits: 17","17 credits"],
    [{hasCredits:false,unlimited:false,balance:"0"},"Credits: 0","0 credits"],
    [{hasCredits:false,unlimited:true,balance:"0"},"Unlimited credits","Unlimited credits"],
    [{hasCredits:true,unlimited:false,balance:null},"Credits: Available","Credits available"],
    [{hasCredits:false,unlimited:false,balance:null},"No credits",null],
    [undefined,null,null],
  ]) {
    const {render,details,content,toggle}=mount(true);
    let info={threadId:"member",generation:"g1",providerId:"route",usage:{state:"available",metrics:{windows:[],...(credits?{credits}:{})}}};
    let snapshot;
    const reader=createScopedProviderReader({provider:async()=>info},value=>{snapshot=value;render(value);},{threadId:"member",isCurrent:()=>true});
    await reader.refresh(); assert.deepEqual(snapshot.credits,credits);
    assert.equal(toggle.hidden,false,"catalog limits render hid the compact overview opener");
    assert.equal(content.hidden,true,"session raw limits fallback remained visible beside the confirmed overview");
    if(detail)assert(details.textContent.includes(detail));else assert(!/credit/i.test(details.textContent));
    if(compact)assert(content.textContent.includes(compact));else assert(!/credits/i.test(content.textContent));
    info={...info,usage:{state:"unavailable",reason:"usage_unavailable"}};
    await reader.refresh(true);assert.equal(snapshot.credits,undefined);assert.match(details.textContent,/Usage is unavailable/);assert(!/credit/i.test(details.textContent));
    assert(!content.textContent.includes("0 credits"));reader.pause();
  }
  {
    const {render,provider,content}=mount(false);
    render({provider:{id:"pi",label:"Pi provider"},providerInfo:{providerLabel:"Pi provider",usage:{state:"unavailable"}},windows:[]});
    assert.equal(provider.hidden,false,"Pi provider label was hidden without a native provider overview");
    assert.equal(content.hidden,false,"Pi provider usage was hidden without a native provider overview");
    assert.equal(provider.textContent,"Pi provider");assert.match(content.textContent,/Usage is unavailable/);
  }
});

test("scoped provider reader discards changed scope and changed generation", async () => {
  const {createScopedProviderReader}=require("./static/app.js");
  let resolve,current=true,generation="g1",shown;
  const info=()=>({threadId:"member",generation,providerId:"route",providerLabel:"Route",observedAt:"2026-11-18T00:00:00Z",usage:{state:"unavailable"}});
  const client={provider:()=>new Promise(done=>{resolve=done;})};
  const reader=createScopedProviderReader(client,(snapshot,failed)=>{shown={snapshot,failed};},{threadId:"member",isCurrent:()=>current});
  let pending=reader.refresh();resolve(info());await pending;assert.equal(shown.snapshot.provider.id,"route");
  pending=reader.refresh(true);current=false;resolve(info());await pending;assert.equal(shown.snapshot,null);
  current=true;pending=reader.refresh(true);generation="g2";resolve(info());await pending;assert.equal(shown.snapshot,null);reader.pause();
});

test("provider cancellation retires a late original read", async () => {
  const {createScopedProviderReader}=require("./static/app.js");
  const reads=[],rendered=[];
  const reader=createScopedProviderReader({provider:({signal})=>new Promise(resolve=>reads.push({signal,resolve}))},
    snapshot=>rendered.push(snapshot),{threadId:"member",isCurrent:()=>true});
  const original=reader.refresh();reader.pause();assert(reads[0].signal.aborted);
  reads[0].resolve({threadId:"member",generation:"g1",providerId:"old",usage:{state:"available"}});await original;
  assert.deepEqual(rendered,[]);
});

test("configured card reads deduplicate provider IDs and retain exact out-of-order details", async () => {
  const {createProviderPreview}=await import(moduleURL);
  const calls=[],pending=new Map();let catalogFailure=false;
  const control=createProviderPreview({includeCards:true,onChange(){},request:async(path,options)=>{
    calls.push(path);assert(!options.method || options.method==="GET");
    if(path.startsWith("/api/codex-providers")){if(catalogFailure)throw Error("catalog unavailable");return {...catalog,providers:[...catalog.providers,catalog.providers[0]]};}
    return new Promise(resolve=>pending.set(new URL(path,"https://fixture").searchParams.get("provider"),resolve));
  }});
  const reading=control.refresh();await tick();
  assert.equal(control.state().cards.length,2);
  assert.equal(calls.filter(path=>path.includes("provider=openai")).length,1);
  assert.equal(calls.filter(path=>path.includes("provider=pool")).length,1);
  control.select("pool");await tick();
  pending.get("openai")({provider:{id:"openai"},credits:{balance:"99"}});await tick();
  assert.equal(control.state().snapshot,null,"another provider cannot fill selected details");
  pending.get("pool")({provider:{id:"pool"},credits:{balance:"7"}});await reading;
  assert.equal(control.state().snapshot.provider.id,"pool");
  assert.equal(control.state().cards.find(card=>card.provider.id==="openai").snapshot.credits.balance,"99");
  await control.refresh();assert.equal(calls.filter(path=>path.includes("/api/codex-limits")).length,2,"warm keyed reads are shared");
  catalogFailure=true;await control.refresh();assert(control.state().cards.every(card=>card.failed && card.snapshot),"catalog failure keeps cached cards explicitly stale");
  control.pause();control.stop();
});

test("usage and reset summaries preserve unavailable, quantities and exact threshold semantics", async () => {
  const {providerUsageSummary:usage,providerResetSummary:reset}=await import(moduleURL);
  for(const [remaining,urgency] of [[21,""],[20,"warning"],[11,"warning"],[10,"critical"],[0,"critical"]]) {
    const result=usage({windows:[{usedPercent:0,windowDurationMins:10080},{usedPercent:100-remaining,windowDurationMins:300}]});
    assert.equal(result.text,`${remaining}%`);assert.equal(result.urgency,urgency);assert.match(result.label,/5h/);
  }
  assert.equal(usage({windows:[{usedPercent:null},{usedPercent:NaN}]}).text,"");
  const units=usage({metrics:{keyQuotas:[{remaining_value:250,limit_type:"tokens",limit_window:"day"}]}});
  assert.equal(units.text,"250 tokens");assert.equal(units.urgency,"");
  assert.equal(reset(null).text,"");
  assert.equal(reset({availableCount:0,credits:null}).text,"0 resets");
  assert.equal(reset({availableCount:8,credits:null}).text,"8 resets");
  const now=1700000000000,day=86400000;
  const credit=expiresAt=>({status:"available",resetType:"codexRateLimits",expiresAt});
  assert.equal(reset({availableCount:3,credits:[credit(null)]},now).text,"3 resets");
  for(const [delta,urgency] of [[7*day+1000,""],[7*day,"warning"],[day+1000,"warning"],[day,"critical"],[-1,"critical"]]) {
    const result=reset({availableCount:3,credits:[credit((now+delta)/1000)]},now);
    assert.equal(result.urgency,urgency);assert.match(result.label,/Earliest reported expiry/);assert.match(result.label,/incomplete/);
    if(delta<0)assert.match(result.text,/expired/);
  }
  const partial=reset({availableCount:5,credits:[credit((now+4*day)/1000),{...credit(1),status:"redeemed"}]},now);
  assert.equal(partial.text,"5 resets (4d)");
  assert.equal(reset({availableCount:1,credits:[{...credit(1),resetType:"unknown"}]},now).text,"1 reset");
});

test("actual configured provider overview stays stable and keeps selected-member authority", async () => {
  const helpers=await import(moduleURL), source=readFileSync(__dirname+"/static/app.js","utf8");
  const stateStart=source.indexOf("  let selectedMemberProviderID = "),stateEnd=source.indexOf("  let providerCatalogSnapshot = ",stateStart);
  const start=source.indexOf("    const cardNodes = "),end=source.indexOf("    providers = createProviderPreview",start);
  assert(stateStart>0&&stateEnd>stateStart&&start>0&&end>start);
  const node=()=>({dataset:{},children:[],textContent:"",listeners:{},hidden:false,
    append(...children){for(const child of children)if(child&&typeof child==="object")child.parentNode=this;this.children.push(...children);},
    replaceChildren(...children){for(const child of children)if(child&&typeof child==="object")child.parentNode=this;this.children=children;this.textContent="";},
    insertBefore(child,before){child.parentNode=this;this.children=this.children.filter(value=>value!==child);const at=before?this.children.indexOf(before):-1;if(at<0)this.children.push(child);else this.children.splice(at,0,child);},
    addEventListener(name,fn){this.listeners[name]=fn;},setAttribute(name,value){this[name]=value;},removeAttribute(name){delete this[name];},
    remove(){if(this.parentNode)this.parentNode.children=this.parentNode.children.filter(value=>value!==this);this.parentNode=null;this.removed=true;}});
  const container=node(),document={createElement:node};
  const identity="a".repeat(64),context={...helpers,document,cardContainer:container,body:{dataset:{sessionObservation:identity},classList:{contains:name=>name==="compact-sidebar"}},content:node(),toggle:node(),
    providerCatalogSnapshot:{session:"one",active:"pool"},slug:"",selectedMember:"",currentThreadId:"",limitsSnapshot:{provider:{id:"openai"}},
    providers:{select(){throw Error("overview must not select a provider");}},formatCreditBalance:value=>value??null};
  const api=vm.runInNewContext(source.slice(stateStart,stateEnd)+source.slice(start,end)+
    '\n({render:renderProviderCards,apply:applySelectedMemberProvider,marker:()=>selectedMemberProviderID})',context);
  const state={catalog:{session:"one",active:"pool",providers:catalog.providers},selected:"openai",memberCountsState:"unavailable",memberCounts:null,confirmedMemberCounts:null,memberCountsFailed:true,memberCountsLoading:false,cards:[
    {provider:{id:"openai",label:"Subscription"},snapshot:{provider:{id:"openai"},windows:[{usedPercent:91,windowDurationMins:300,resetsAt:1700003600}],credits:{balance:"0"},rateLimitResetCredits:{availableCount:2,credits:[{status:"available",resetType:"codexRateLimits",expiresAt:1700345600}]}}},
    {provider:{id:"pool",label:"Pool"},snapshot:{provider:{id:"pool"},metrics:{keyQuotas:[{remaining_value:5,limit_type:"requests",limit_window:"day"}]},credits:{}}},
  ]};
  assert.equal(api.apply({provider:{id:"pool"}},false),true,"global limits snapshot was rejected rather than retained without member authority");
  api.render(state);assert.equal(api.marker(),"");assert.deepEqual(container.children.map(group=>group["aria-label"]),["Subscription","Pool"]);
  assert.equal(context.toggle.hidden,false,"configured provider render hid the compact overview opener");
  assert(container.children.every(group=>group.children[1].children[0].textContent===""),"workspace overview fabricated session counts");
  context.slug="one";context.currentThreadId="thread-1";
  state.memberCountsState="loading";state.memberCountsFailed=false;api.render(state);
  assert.equal(container.children.length,0);assert.equal(container.hidden,true);assert.equal(context.content.hidden,true);assert.equal(context.toggle.hidden,false);
  assert.equal(api.apply({providerInfo:{threadId:"thread-1"},provider:{id:"pool"}},false),true);
  const known=counts=>{state.memberCountsState="known";state.memberCountsFailed=false;state.memberCountsLoading=false;state.memberCounts={session:"one",identity,counts,rosterRevision:"7",bindingRevision:"9",generation:"b".repeat(64)};state.confirmedMemberCounts=state.memberCounts;};
  known({openai:0,pool:3});api.render(state);
  assert.equal(container.hidden,false);assert.equal(container.children.length,1);assert.equal(container.children[0]["aria-label"],"Pool");
  assert.equal(container.children[0].children[1].children[0].textContent,"3 members");
  let selectedDot=container.children[0].children[0].children[1];assert.equal(selectedDot.dataset.selected,"true");assert.equal(selectedDot.title,"Selected member's provider");
  const retainedPool=container.children[0];state.memberCountsLoading=true;api.render(state);assert.deepEqual(container.children,[retainedPool]);
  known({openai:1,pool:2});api.render(state);assert.deepEqual(container.children.map(group=>group["aria-label"]),["Subscription","Pool"]);assert.equal(container.children[1],retainedPool);
  assert.equal(container.children[0].children[1].children[0].textContent,"1 member");assert.equal(container.children[1].children[1].children[0].textContent,"2 members");
  assert.equal(container.children[0].children[2].children[0].children[1].textContent,"9% remaining");assert.equal(container.children[0].children[2].children[1].value,9);
  assert.match(container.children[0].children[4].children[1].title,/Earliest reported expiry.*incomplete/);
  assert.equal(container.children.flatMap(group=>group.children).some(child=>child.textContent==="Provider details"),false);
  assert.equal(api.apply({providerInfo:{threadId:"thread-1"},provider:{id:"openai"}},false),true);api.render(state);
  selectedDot=container.children[0].children[0].children[1];assert.equal(selectedDot.dataset.selected,"true");
  known({openai:0,pool:3});api.render(state);assert.equal(container.children.length,0,"route/count contradiction exposed a partial subset");
  assert.equal(api.apply(null,true),true);api.render(state);assert.equal(api.marker(),"");assert.equal(container.children.length,0,"same rejected count returned after route proof cleared");
  known({openai:0,pool:3});api.render(state);assert.equal(container.children.length,1);assert.equal(container.children[0]["aria-label"],"Pool");
  assert.equal(container.children[0].children[0].children[1].dataset.selected,"false");
  known({openai:2,pool:1});api.render(state);assert.deepEqual(container.children.map(group=>group["aria-label"]),["Subscription","Pool"]);
  const retainedCounts=state.memberCounts;state.memberCountsState="unavailable";state.memberCountsFailed=true;state.memberCountsLoading=false;api.render(state);
  assert.equal(state.memberCounts,retainedCounts);assert.equal(container.children.length,2,"last confirmed counts disappeared during a soft refresh failure");
  assert.match(container.children[0].children[1].children[0].title,/Last confirmed session membership/);
  known({openai:2,pool:1});api.render(state);assert.deepEqual(container.children.map(group=>group["aria-label"]),["Subscription","Pool"]);
  state.memberCounts={...retainedCounts,identity:"c".repeat(64)};state.confirmedMemberCounts=null;api.render(state);assert.equal(container.children.length,0,"wrong-scope counts were rendered");
  known({openai:0,pool:0});api.render(state);assert.equal(container.children.length,0,"all-zero counts became an in-use claim");
  known({openai:0,pool:3});state.cards[1].failed=true;state.cards[1].snapshot=null;api.render(state);
  assert.equal(container.children.length,1);assert.equal(container.children[0].children[5].textContent,"Limits couldn't be loaded.");
  context.selectedMember="implementer1";context.currentThreadId="thread-2";
  assert.equal(api.apply({providerInfo:{threadId:"thread-2"},provider:{id:"pool"}},false),true);api.render(state);assert.equal(container.children[0].children[0].children[1].dataset.selected,"true");
  assert.equal(api.apply({providerInfo:{threadId:"thread-1"},provider:{id:"openai"}},false),false,"late old member response was accepted");
  assert.equal(api.apply({providerInfo:{threadId:"thread-1"},provider:{id:"openai"}},true),false,"late old member failure was accepted");
});

test("terminal provider errors retain explicit manual switching without releasing uncertain intents", async () => {
  const {createWorkerProviderSettings}=await import(moduleURL);
  for(const reason of ["usage_exhausted","cyber_policy","unclassified_provider_error"]) {
    const sent=[];let serial=0;
    const client={workerProvider:async()=>workerSelection(),changeWorkerProvider:async requested=>{
      sent.push(requested);return {operationId:requested.operationId,state:"failed",reason,requested};}};
    const control=createWorkerProviderSettings({onChange(){},randomUUID:()=>`intent-${++serial}`});
    await control.open(client,"worker");await control.change("openai");
    assert.equal(control.state().pending,false);
    await control.change("pool");assert.equal(sent.length,2);assert.notEqual(sent[0].operationId,sent[1].operationId);
    assert.equal(control.state().current.providerId,"pool");control.close();
  }
});

test("real detail handlers use the guarded raw scope and reject retired contexts before an attempt", async (t) => {
  const helpers=await import(moduleURL),{createResetCreditAction}=await import(pathToFileURL(__dirname+"/static/reset-credits.js"));
  const source=readFileSync(__dirname+"/static/app.js","utf8"),start=source.indexOf("    const resetDetailContext = "),end=source.indexOf("    const content = ",start);
  assert(start>0&&end>start);
  for(const mode of ["named","next","matching-default","legacy","missing-default","default-mismatch","cannot-reset","applying","recovery-required","hard-catalog-named","hard-catalog-next","stale-handler","different-provider","worker","generation","failed-read","expired","frozen-input","restored-pending","restored-hard-catalog","restored-other-account","restored-stale","restored-provider"])await t.test(mode,async()=>{
    const node=()=>({children:[],textContent:"",listeners:{},append(...children){this.children.push(...children);},replaceChildren(...children){this.children=children;},
      addEventListener(name,fn){this.listeners[name]=fn;}});
    const details=node(),posts=[],saved=[],prompts=[],refreshes=[],records=new Map();let release;
    const raw={provider:{id:"openai"},canReset:mode!=="cannot-reset",accountScope:"a".repeat(64),updatedAt:Date.now(),
      rateLimitResetCredits:{availableCount:2,credits:["next","hard-catalog-next"].includes(mode)?null:[{id:"raw-credit",title:"Raw reset",status:"available",resetType:"codexRateLimits",expiresAt:null}]}};
    const catalog={active:mode==="matching-default"?"openai":"pool",default:"openai"};
    if(mode==="missing-default")delete catalog.default;
    if(mode==="default-mismatch")catalog.default="pool";
    if(["applying","recovery-required"].includes(mode))catalog.operation={phase:mode};
    const preview={catalog,selected:"openai",snapshot:raw,failed:false},legacy=mode==="legacy";
    if(mode.includes("hard-catalog"))preview.failed=true;
    const restored=mode.startsWith("restored-");
    const original={id:"original-attempt",creditId:"original-credit",accountScope:"a".repeat(64)};
    if(restored){records.set(original.id,{...original});preview.snapshot=null;}
    if(mode==="restored-other-account")raw.accountScope="b".repeat(64);
    const common={providerInfo:{threadId:"thread-1",generation:"g1",usage:{state:"available"}}};
    assert(!Object.hasOwn(common,"accountScope"));
    const context={...helpers,details,dialog:{open:true},limitsPanel:{dataset:{nativeControls:"true"}},client:{isCurrentConversation:()=>true},
      conversationID:"one",currentThreadId:"thread-1",body:{dataset:{conversationScope:"original-worker",piGeneration:""}},
      limitsSnapshot:legacy?raw:common,providers:legacy?null:{state:()=>preview,refreshProvider:async id=>refreshes.push(id)},resetStatus:node(),resetFeedback(){},
      document:{createElement:node},renderLimitWindows(){},formatCreditBalance:()=>null,creditFormatter:new Intl.NumberFormat()};
    const api=vm.runInNewContext(source.slice(start,end)+'\n({render:renderAccountDetails})',context);
    const locked=mode==="frozen-input"?new Promise(resolve=>{release=resolve;}):Promise.resolve();
    context.resetAction=createResetCreditAction({request:async(path,options)=>{posts.push({path,body:JSON.parse(options.body)});return {outcome:"reset"};},
      store:{load:()=>[...records.values()],available:()=>true,store:attempt=>{saved.push({...attempt});records.set(attempt.id,attempt);return true;},remove:id=>records.delete(id)},
      withLock:async operation=>{await locked;return operation();},refresh:async()=>{},onChange:()=>api.render(),confirm:prompt=>{prompts.push(prompt);return true;},randomUUID:()=>"exact-attempt"});
    api.render();
    if(restored){
      assert.equal(details.children.filter(child=>child.textContent==="Retry saved attempt").length,0,"no raw account snapshot yet");
      assert.deepEqual(context.resetAction.state().pending,original,"raw read availability never clears the saved attempt");
      preview.snapshot=raw;api.render();
      const retry=details.children.find(child=>child.textContent==="Retry saved attempt");
      assert(retry,"restored pending attempt is rendered after its raw account snapshot arrives");
      assert.equal(retry.disabled,["restored-hard-catalog","restored-other-account"].includes(mode));
      if(mode==="restored-stale")common.providerInfo.generation="replacement";
      if(mode==="restored-provider"){preview.selected="pool";preview.snapshot={...raw,provider:{id:"pool"},accountScope:"b".repeat(64)};}
      await retry.listeners.click();await tick();
      assert.equal(saved.length,0,"retry never creates another attempt");assert.equal(prompts.length,0,"saved retry keeps original confirmation");
      if(mode==="restored-pending"){
        assert.deepEqual(posts,[{path:"/api/codex-limits/reset",body:{idempotencyKey:original.id,creditId:original.creditId,accountScope:original.accountScope}}]);
        assert.equal(records.size,0);assert.deepEqual(refreshes,["openai"]);
      }else{
        assert.equal(posts.length,0);assert.deepEqual([...records.values()],[original],"different account/context cannot clear or rebind pending input");
      }
      return;
    }
    const buttons=()=>details.children.flatMap(child=>child.children||[]).concat(details.children).filter(child=>child.textContent===(mode.includes("next")?"Use next available reset…":"Use reset…"));
    const button=buttons()[0],initiallyRefused=["missing-default","default-mismatch","cannot-reset","applying","recovery-required","hard-catalog-named","hard-catalog-next"].includes(mode);
    assert(button);assert.equal(button.disabled,initiallyRefused);
    if(mode==="stale-handler")api.render();
    if(mode==="different-provider"){preview.selected="pool";preview.snapshot={...raw,provider:{id:"pool"},accountScope:"b".repeat(64)};}
    if(mode==="worker")context.currentThreadId="replacement-worker";
    if(mode==="generation")common.providerInfo.generation="g2";
    if(mode==="failed-read")preview.failed=true;
    if(mode==="expired")raw.rateLimitResetCredits.credits[0].expiresAt=1;
    button.listeners.click();await tick();
    if(mode==="frozen-input"){
      preview.selected="pool";preview.snapshot={...raw,provider:{id:"pool"},accountScope:"b".repeat(64)};
      release();await tick();
    }
    if(["named","next","matching-default","legacy","frozen-input"].includes(mode)){
      assert.equal(saved.length,1);assert.equal(posts.length,1);assert.equal(prompts.length,1);
      assert.deepEqual(posts[0],{path:"/api/codex-limits/reset",body:{idempotencyKey:"exact-attempt",creditId:mode==="next"?"":"raw-credit",accountScope:"a".repeat(64)}});
      assert.deepEqual(refreshes,legacy?[]:["openai"],"confirmed reset refreshes its original provider key");
    }else{assert.equal(saved.length,0);assert.equal(posts.length,0);assert.equal(prompts.length,0);}
  });
});

test("explicit Settings refresh a journal-only revision and recover a lost Save response", async t => {
  t.mock.timers.enable({apis:["setTimeout"]});
  const {createExplicitWorkerProviderSettings} = await import(moduleURL);
  for (const drift of [false, true]) {
    const writes = [];
    let stored, view, reads = 0, lookups = 0;
    const observed = {...workerSelection(), inherited:false, defaultProviderId:""};
    const controller = createExplicitWorkerProviderSettings({
      currentScope: () => true, randomUUID, onChange: state => {view = state;},
      createAttemptStore: () => ({load: () => [], store: value => Boolean(stored=structuredClone(value)),
        remove: () => { stored=null; return true; }}),
      client: {
        workerProvider: async () => {
          if (++reads === 1) return observed;
          if (!drift && reads > 3) throw Error("offline");
          return {...observed, revision:"fresh" + reads, model:drift ? "edited" : observed.model};
        },
        changeWorkerProvider: async value => {
          writes.push(structuredClone(value));
          if (writes.length <= 2) throw Object.assign(Error("changed"), {code:"stale_revision"});
          throw Error("lost reply");
        },
        workerProviderOperation: async operationId => {
          if (++lookups === 1) throw Error("offline");
          return {operationId, requested:stored.intent, state:"completed",
            applied:{...observed, revision:"confirmed", model:"new-model"}};
        },
      },
    });
    await controller.open();
    await controller.change("pool", {model:"new-model"});
    if (drift) {
      assert.equal(writes.length, 1);
      assert.equal(view.current.model, "edited");
    } else {
      assert.deepEqual(writes[1], {...writes[0], expectedRevision:"fresh2"});
      assert.deepEqual(writes[2], {...writes[0], expectedRevision:"fresh3"});
      assert.deepEqual(stored.intent, writes[2]);
      for (let i=0; i<2; ++i) {t.mock.timers.tick(2000); await tick();}
      assert.equal(view.current.model, "new-model");
      assert.equal(writes.length, 3);
    }
    assert.equal(view.pending, false);
    controller.close();
  }
});
