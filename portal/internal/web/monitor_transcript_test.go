package web

import (
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
)

func monitorTranscriptEnvelope(t *testing.T, source monitoroperation.Source, report monitoroperation.ReportRequest) string {
	t.Helper()
	op := monitoroperation.Operation{ID: strings.Repeat("a", 32), Source: source}
	if err := monitoroperation.AddEvent(&op, report, time.Now()); err != nil {
		t.Fatal(err)
	}
	return op.Events[0].Delivery.Envelope
}

func monitorTranscriptSources() (monitoroperation.Source, monitoroperation.Source) {
	return monitoroperation.Source{Kind: "ci", Provider: "github", Repository: "owner/project", WorkflowID: "12", RunID: "34", RunAttempt: 2, Commit: strings.Repeat("b", 40)},
		monitoroperation.Source{Kind: "local", Argv: []string{"/usr/bin/check", "--exact"}, Cwd: "/workspace", InputIdentity: "inputs", Revision: "head", InvocationID: strings.Repeat("a", 32)}
}

func TestMonitorTranscriptProjection(t *testing.T) {
	ci, local := monitorTranscriptSources()
	zero, one := 0, 1
	for _, test := range []struct {
		name, summary, contains string
		source                  monitoroperation.Source
		report                  monitoroperation.ReportRequest
		link                    bool
	}{
		{"ci", "GitHub Actions monitor", "owner/project · run 34 · attempt 2", ci, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", Conclusion: "success"}, true},
		{"local", "Local command monitor", "Reported duration: 1m 2s", local, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "failed", ExitStatus: &one, ElapsedMillis: 62000}, false},
		{"escalation", "Local command monitor", "Update\ncheck", local, monitoroperation.ReportRequest{Slot: "escalation", Outcome: "incomplete", Detail: "Source still pending\nFull second line", StillRunning: "session 42", Evidence: []string{"/private/log"}}, false},
		{"incomplete", "Local command monitor", "Report: Completion unknown", local, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "incomplete", Detail: "Completion unknown", StillRunning: "unknown process"}, false},
		{"legacy", "Local command monitor", "Exit status: 0", local, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := monitorTranscriptEnvelope(t, test.source, test.report)
			if test.name == "legacy" {
				// Retained reports predate the new-event stillRunning invariant.
				text = strings.Replace(text, `"elapsedMillis":0`, `"elapsedMillis":0,"stillRunning":"none","future":{"kept":true}`, 1)
			}
			view, ok := parseMonitorTranscript(text)
			if !ok || view.summary != test.summary || !strings.Contains(view.body, test.contains) || (view.url != "") != test.link {
				t.Fatalf("projection: %+v %v", view, ok)
			}
			if test.report.ElapsedMillis == 0 && strings.Contains(view.body, "duration") {
				t.Fatal("unreported/default zero duration presented as measured")
			}
			native := codex.TranscriptEntry{Kind: "userMessage", Text: text, TurnID: "turn", ItemID: "item", ClientUserMessageID: "input", ClientUserMessageDigest: "digest", Timestamp: "2026-11-30T12:00:00Z", Attachments: []codex.Attachment{{ID: "attachment"}}}
			neutral := backend.TranscriptEntry{Kind: "userMessage", Text: text, TurnID: "turn", ItemID: "item", ClientUserMessageID: "input", ClientUserMessageDigest: "digest", Timestamp: native.Timestamp, Attachments: []backend.Attachment{{ID: "attachment"}}}
			presentMonitorTranscriptEntry(&native)
			presentBackendMonitorTranscriptEntry(&neutral)
			if native.Activity == nil || neutral.Activity == nil || native.Activity.Action != "monitorOutcome" || neutral.Activity.Action != "monitorOutcome" {
				t.Fatal("monitor semantic action missing from native/Pi projection")
			}
			if native.Kind != "userMessage" || native.Text != text || native.ItemID != "item" || native.ClientUserMessageID != "input" || native.ClientUserMessageDigest != "digest" || native.TurnID != "turn" || native.Timestamp != neutral.Timestamp || len(native.Attachments) != 1 || len(neutral.Attachments) != 1 || native.Details != text || neutral.Details != text || native.DisplayText == nil || neutral.DisplayText == nil || *native.DisplayText != *neutral.DisplayText || native.Activity.Status != neutral.Activity.Status {
				t.Fatal("canonical identity or backend parity changed")
			}
			before, _ := json.Marshal([]any{native, neutral})
			presentMonitorTranscriptEntry(&native)
			presentBackendMonitorTranscriptEntry(&neutral)
			after, _ := json.Marshal([]any{native, neutral})
			if string(before) != string(after) {
				t.Fatal("repeat/history presentation changed")
			}
		})
	}
	ci.Provider = "other-ci"
	view, ok := parseMonitorTranscript(monitorTranscriptEnvelope(t, ci, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", Conclusion: "success"}))
	if !ok || view.summary != "CI monitor" || !strings.HasPrefix(view.body, "other-ci\n") || view.url != "" {
		t.Fatal("non-GitHub CI presentation or link", view)
	}
	ci.Provider, ci.Repository = "github", "../project"
	view, ok = parseMonitorTranscript(monitorTranscriptEnvelope(t, ci, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "failed", Conclusion: "failure"}))
	if !ok || view.url != "" {
		t.Fatal("unsafe GitHub identity acquired a link")
	}
}

func TestMonitorTranscriptFallback(t *testing.T) {
	ci, _ := monitorTranscriptSources()
	text := monitorTranscriptEnvelope(t, ci, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", Conclusion: "success"})
	for _, invalid := range []string{"Ordinary request", `{"operationId":"a"}`, "Discuss " + text, "```json\n" + text + "\n```", text + "\nMore prose", text + `{}`, text[:len(text)-1], strings.Replace(text, `"elapsedMillis":0`, `"elapsedMillis":"0"`, 1), strings.Replace(text, `"elapsedMillis":0`, `"elapsedMillis":null`, 1), strings.Replace(text, `"slot":"terminal"`, `"slot":"future"`, 1), strings.Replace(text, `"source":{`, `"source":null,"unknown":{`, 1), strings.Replace(text, `"kind":"ci"`, `"kind":"future"`, 1), strings.Replace(text, `"runAttempt":2`, `"runAttempt":"2"`, 1), strings.Repeat("x", 41*1024)} {
		if _, ok := parseMonitorTranscript(invalid); ok {
			t.Fatalf("recognized ordinary/malformed input: %.80s", invalid)
		}
	}
	display := "Existing display"
	for _, entry := range []codex.TranscriptEntry{{Communication: &codex.TranscriptCommunication{Kind: "team"}}, {Activity: &codex.TranscriptActivity{}}, {DisplayText: &display}, {Summary: "Existing"}, {Details: "Existing"}, {Kind: "agentMessage"}} {
		if entry.Kind == "" {
			entry.Kind = "userMessage"
		}
		entry.Text = text
		before := entry
		presentMonitorTranscriptEntry(&entry)
		if !reflect.DeepEqual(entry, before) {
			t.Fatal("recognized metadata overwritten")
		}
	}
}

func TestMonitorTranscriptSharedConsumer(t *testing.T) {
	s := newTestServer(t)
	ci, local := monitorTranscriptSources()
	otherCI := ci
	otherCI.Provider = "other-ci"
	zero := 0
	var entries []any
	for _, source := range []monitoroperation.Source{ci, otherCI, local} {
		for _, report := range []monitoroperation.ReportRequest{{Slot: "terminal", Outcome: "passed", ExitStatus: &zero, Conclusion: "success", ElapsedMillis: 62000}, {Slot: "escalation", Outcome: "incomplete", Detail: "Still <running>", StillRunning: "session 42", Evidence: []string{"javascript:alert(1)", "/tmp/full-log"}}} {
			text := monitorTranscriptEnvelope(t, source, report)
			native := codex.Transcript{Entries: []codex.TranscriptEntry{{Kind: "userMessage", Text: text, ItemID: "native", ClientUserMessageID: "original", ClientUserMessageDigest: "digest"}}}
			neutral := backend.Transcript{Entries: []backend.TranscriptEntry{{Kind: "userMessage", Text: text, ItemID: "pi", ClientUserMessageID: "original", ClientUserMessageDigest: "digest"}}}
			s.presentTranscript(&native)
			s.presentPiTranscript(&neutral)
			entries = append(entries, native.Entries[0], neutral.Entries[0])
		}
	}
	asset := httptest.NewRecorder()
	s.Handler().ServeHTTP(asset, httptest.NewRequest("GET", "/codex/assets/conversation.js", nil))
	appSource, _ := assets.ReadFile("static/app.js")
	css, _ := assets.ReadFile("static/style.css")
	input, _ := json.Marshal(map[string]any{"source": asset.Body.String(), "appSource": string(appSource), "css": string(css), "entries": entries})
	script := `const assert=require("node:assert/strict"),fs=require("node:fs");
const input=JSON.parse(fs.readFileSync(0,"utf8")),{source,appSource,entries}=input;
function consumer(source,appSource){
const start=source.indexOf("function createElement("),end=source.indexOf("// Copy source fields",start);
const copyStart=source.indexOf("export function transcriptEntryCopyText("),copyEnd=source.indexOf("export function createCopyButton(",copyStart);
const wrapStart=appSource.indexOf("  const wrapPlainMessageText ="),wrapEnd=appSource.indexOf("\n  const createProtectedLeadClient =",wrapStart);
const appendStart=appSource.indexOf("  const appendMessage = ("),appendEnd=appSource.indexOf("\n  const renderTranscriptEntries =",appendStart);
if(!(start>=0&&end>start&&copyStart>=0&&copyEnd>copyStart&&wrapStart>=0&&wrapEnd>wrapStart&&appendStart>=0&&appendEnd>appendStart))throw new Error("Actual consumer anchors missing");
const shared=new Function(source.slice(start,end).replaceAll("export ","")+source.slice(copyStart,copyEnd).replaceAll("export ","")+"return {transcriptEntryPresentation,transcriptEntryVisible,createTranscriptActivity,transcriptEntryCopyText}")();
const append=new Function("conversationAssets","transcriptEntryPresentation","transcriptDisplayKey","renderMessageMarkdown",
 appSource.slice(wrapStart,wrapEnd)+appSource.slice(appendStart,appendEnd)+";return appendMessage;")(shared,shared.transcriptEntryPresentation,()=>"fixture",(el,{text})=>{el.textContent=text;});
return {...shared,append:entry=>append(entry,0,[],new Map(),true)};
}
class Element {constructor(name){this.name=name;this.children=[];this.textContent="";this.attributes={};this.dataset={};this.nodeType=1;this.className="";this.classList={add:name=>{this.className+=" "+name;}};}get childNodes(){return this.children;}setAttribute(k,v){this.attributes[k]=v;}append(...nodes){this.children.push(...nodes);}all(){return [this,...this.children.flatMap(n=>n.all())];}matches(name){return this.name===name;}querySelectorAll(name){return this.all().slice(1).filter(n=>n.name===name);}querySelector(name){return this.querySelectorAll(name)[0]||null;}}
global.document={createElement:name=>new Element(name)};global.Node={TEXT_NODE:3};
const shared=consumer(source,appSource);
for(const entry of entries){
 assert.equal(entry.kind,"userMessage");assert.equal(entry.clientUserMessageId,"original");assert.equal(entry.clientUserMessageDigest,"digest");
 assert.equal(entry.activity.action,"monitorOutcome");
 for(const [filter,visible]of Object.entries({all:true,activity:true,messages:false,team:false}))assert.equal(shared.transcriptEntryVisible(entry,filter),visible);
 const body=shared.createTranscriptActivity(entry),nodes=body.all();
 assert(nodes.some(n=>n.textContent===entry.displayText));assert(!nodes.some(n=>n.name==="p"&&n.textContent===entry.text));
 assert.equal(nodes.filter(n=>n.name==="details").length,1);assert(nodes.some(n=>n.name==="pre"&&n.textContent===entry.text));
 assert.equal(shared.transcriptEntryCopyText(entry),entry.text);
 const links=nodes.filter(n=>n.name==="a");assert.equal(links.length,entry.summary==="GitHub Actions monitor"?1:0);
 for(const link of links){assert.match(link.attributes.href,/^https:\/\/github.com\/owner\/project\/actions\/runs\/34\/attempts\/2$/);assert.equal(link.attributes.rel,"noopener noreferrer");}
 if(entry.summary==="CI monitor")assert.match(entry.displayText,/^(?:Update\n)?other-ci\n/);
 assert.equal(entry.details,entry.text);
 const mounted=shared.append(entry);assert.equal(mounted.className,"message event monitor-outcome");
 assert(mounted.all().some(n=>n.name==="pre"&&n.textContent===entry.text));
}
const ordinary=[{kind:"userMessage",text:"Ordinary request"},{kind:"userMessage",text:'{"outcome":"passed"}'},
 {kind:"userMessage",text:"Monitoring operation outcome (runtime-owned):\n\n{}"},
 {kind:"toolResult",text:"Other activity",activity:{status:"completed"}}];
for(const entry of ordinary)assert(!shared.append(entry).className.includes("monitor-outcome"));
if(process.env.PORTAL_BROWSER_TEST==="1") (async()=>{
 const {chromium}=require("@playwright/test"),browser=await chromium.launch({headless:true,channel:"chromium"});
 try{
  const page=await browser.newPage({viewport:{width:1365,height:900}});
  await page.setContent("<style>"+input.css+"</style>");
  await page.evaluate(({factory,input,ordinary})=>{
   const api=new Function("return ("+factory+")")()(input.source,input.appSource);
   for(const entry of [...input.entries,...ordinary])document.body.append(api.append(entry));
   const asUser=document.querySelector(".monitor-outcome").cloneNode(true);asUser.classList.remove("event");asUser.classList.add("user");document.body.append(asUser);
  },{factory:consumer.toString(),input,ordinary});
  for(const width of [1365,390]){
   await page.setViewportSize({width,height:900});
   const colors=await page.evaluate(()=>[...document.querySelectorAll(".message")].map(e=>{
    const s=getComputedStyle(e);return {monitor:e.classList.contains("monitor-outcome"),user:e.classList.contains("user"),background:s.backgroundColor,color:s.color,border:s.borderTopColor,width:e.getBoundingClientRect().width};
   }));
   const luminance=color=>{const c=color.match(/[\d.]+/g).slice(0,3).map(v=>{v=Number(v)/255;return v<=.04045?v/12.92:((v+.055)/1.055)**2.4;});return c[0]*.2126+c[1]*.7152+c[2]*.0722;};
   for(const c of colors){
    if(c.monitor){assert.equal(c.background,"rgb(22, 43, 69)");assert.equal(c.border,"rgb(53, 95, 134)");assert(c.width<=width);assert((luminance(c.color)+.05)/(luminance(c.background)+.05)>=4.5);}
    else if(c.user)assert.equal(c.background,"rgb(24, 51, 40)");
    else assert.notEqual(c.background,"rgb(22, 43, 69)");
   }
   console.log("M4 rendered colors/contrast passed at "+width+"px for "+colors.length+" actual append results");
  }
 }finally{await browser.close();}
})().catch(error=>{console.error(error);process.exitCode=1;});`
	command := exec.Command("node", "-e", script)
	command.Stdin = strings.NewReader(string(input))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("shipped shared monitor consumer: %v\n%s", err, output)
	} else if len(output) != 0 {
		t.Log(string(output))
	}
}
