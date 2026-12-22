package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/cluster"
	"github.com/aither64/dev-workspace/portal/internal/piplan"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// This is a controlled display-authority port, like the question fixture below.
// Real storage and HTTP projection remain in use; no worker/provider is started.
type browserPlanStore struct{ *piplan.FileStore }

func (s browserPlanStore) Snapshot(ctx context.Context, ref agentbackend.ConversationRef) (piplan.Snapshot, error) {
	v, err := s.FileStore.Snapshot(ctx, ref)
	v.Mode = "plan" // Controlled display proof; no native policy operation.
	if len(v.Proposals) > 0 {
		last := &v.Proposals[len(v.Proposals)-1]
		last.CanAccept = true
		for _, acceptance := range v.Acceptances {
			if acceptance.PlanID == last.PlanID {
				last.CanAccept = false
			}
		}
	}
	return v, err
}

type browserPlanCase struct {
	store  browserPlanStore
	caller piplan.Caller
	scope  string
}

func browserPlanText() string {
	return "# Retained plan é\r\n\r\n- **Exact proposal** with a [safe link](https://example.test).\r\n\r\n" +
		"```sh\r\nprintf '<original>'\r\n```\r\n\r\n| Step | Detail |\r\n| --- | --- |\r\n| 1 | " + strings.Repeat("wide-cell-", 25) + " |\r\n\r\n" +
		strings.Repeat("## Readable section\r\n\r\nKeep this complete paragraph available after the decision.\r\n\r\n", 35) +
		"<script>window.planExecuted = true</script>\r\n<img src=x onerror='window.planExecuted=true'>\r\n[unsafe](javascript:alert(1))\r\n  "
}

// The controlled page fixture owns these two synthetic conversations. Preserve
// the shared contract fake's strict single-thread verification in other tests.
type questionBrowserCodex struct {
	browserContractCodex
	// The real member resolver requires the team interface. Its unused lifecycle
	// methods remain unavailable: an unexpected call hits this nil tripwire.
	teamruntime.Client
}

var _ conversation.Client = (*questionBrowserCodex)(nil)
var _ teamruntime.Client = (*questionBrowserCodex)(nil)

func (client *questionBrowserCodex) ListQueue(ctx context.Context, thread string) ([]codex.QueueEntry, error) {
	return client.browserContractCodex.ListQueue(ctx, thread)
}

func (client *questionBrowserCodex) VerifyThread(ctx context.Context, threadID, cwd string) error {
	if threadID == "member-thread" {
		return nil
	}
	return client.browserContractCodex.VerifyThread(ctx, threadID, cwd)
}

func (client *questionBrowserCodex) ReadThread(ctx context.Context, threadID string) (codex.Transcript, error) {
	if err := client.VerifyThread(ctx, threadID, ""); err != nil {
		return codex.Transcript{}, err
	}
	transcript, err := client.browserContractCodex.ReadThread(ctx, threadID)
	transcript.ThreadID = threadID
	return transcript, err
}

func (client *questionBrowserCodex) Interrupt(ctx context.Context, threadID string) error {
	return client.browserContractCodex.Interrupt(ctx, threadID)
}

func TestQuestionBrowserUploadScopes(t *testing.T) {
	server := newTestServer(t)
	prepareInteractiveConversation(t, server, "example")
	client := &questionBrowserCodex{browserContractCodex: browserContractCodex{emptyPrompts: true}}
	server.config.Codex = client
	server.uploadStore.MinFreeBytes = 0
	store, err := teamruntime.NewStore(server.config.UserStateRoot, server.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "example", "thread-1", true, func(roster *teamruntime.Roster) error {
		roster.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: "member-thread", Model: "gpt-6.1-sol", Effort: "xhigh", Behavior: "implementer", Access: "workspace_write", State: "ready", AddedAt: time.Now().UTC()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	call := func(method, path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Origin", server.config.BaseURL)
		request.Header.Set("Upload-Offset", "0")
		checksum := sha256.Sum256([]byte(body))
		request.Header.Set("Upload-Checksum", hex.EncodeToString(checksum[:]))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, scope := range []string{"s-example", "s-example~implementer0"} {
		t.Run(scope, func(t *testing.T) {
			path := "/uploads/" + scope
			response := call("GET", path, "")
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"limits"`) {
				t.Fatalf("upload readiness: %d %s", response.Code, response.Body.String())
			}
			response = call("POST", path, `{"clientId":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","name":"fixture.txt","size":7}`)
			if response.Code != http.StatusCreated {
				t.Fatalf("create: %d %s", response.Code, response.Body.String())
			}
			var file conversation.Upload
			if err := json.Unmarshal(response.Body.Bytes(), &file); err != nil {
				t.Fatal(err)
			}
			path += "/" + file.ID
			for _, step := range []struct{ method, path, body string }{{"PATCH", path, "content"}, {"POST", path, ""}, {"GET", path + "/content", ""}} {
				response = call(step.method, step.path, step.body)
				if response.Code != http.StatusOK {
					t.Fatalf("%s %s: %d %s", step.method, step.path, response.Code, response.Body.String())
				}
			}
			if response.Body.String() != "content" {
				t.Fatal("upload readback changed", response.Body.String())
			}
			other := "s-example~implementer0"
			if scope == other {
				other = "s-example"
			}
			if response := call("GET", "/uploads/"+other+"/"+file.ID+"/content", ""); response.Code != http.StatusNotFound {
				t.Fatalf("file crossed conversation scope: %d", response.Code)
			}
		})
	}
	if client.sendCount != 0 || client.interrupt {
		t.Fatal("upload fixture dispatched conversation input")
	}
}

// Run with PORTAL_BROWSER_TEST=1 and Nix-provided Node, Playwright modules and
// PLAYWRIGHT_BROWSERS_PATH. The browser controls API responses, while the actual
// server supplies the session template, CSP, scripts, styles and upload service.
func TestQuestionBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the Playwright question regression")
	}
	server := newTestServer(t)
	defer server.Close()
	directory := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: example\ncodex:\n" +
		"  thread_id: thread-1\n  socket_path: /run/dev-workspace-codex/app-server.sock\n" +
		"  client_version: 0.152.1\ncreation:\n  state: ready\n  initial_goal_sent: true\n" +
		"artifacts:\n  - path: reports/deep/499.md\n    label: Report 499\n"
	if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "active")
	runWebGit(t, "init", "--initial-branch=master", server.config.Workspace)
	for i := 0; i < 500; i++ {
		path := filepath.Join(directory, "reports", "deep", fmt.Sprintf("%03d.md", i))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# Original artifact bytes\r\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	previewPNG, imageErr := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+ip1sAAAAASUVORK5CYII=")
	if imageErr != nil {
		t.Fatal(imageErr)
	}
	for name, data := range map[string][]byte{
		"preview.png": previewPNG,
		"passive.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="window.passiveFileExecuted=true"></svg>`),
		"long.md":     []byte(strings.Repeat("## Scrollable preview\n\nOriginal long file bytes.\n\n", 100)),
	} {
		if err := os.WriteFile(filepath.Join(directory, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	for name, bounds := range map[string]image.Rectangle{
		"wide.png":  image.Rect(0, 0, 3200, 900),
		"tall.png":  image.Rect(0, 0, 600, 3600),
		"small.png": image.Rect(0, 0, 24, 16),
	} {
		file, err := os.Create(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		raster := image.NewRGBA(bounds)
		draw.Draw(raster, bounds, image.NewUniform(color.RGBA{R: 72, G: 130, B: 190, A: 255}), image.Point{}, draw.Src)
		encodeErr := png.Encode(file, raster)
		closeErr := file.Close()
		if encodeErr != nil || closeErr != nil {
			t.Fatalf("synthetic image: encode %v, close %v", encodeErr, closeErr)
		}
	}
	writeWebRuntimeAuthority(t, server, "example")
	events := make(chan struct{}, 1)
	server.config.Codex = &questionBrowserCodex{browserContractCodex: browserContractCodex{emptyPrompts: true, events: events, transcript: codex.Transcript{
		ThreadID: "thread-1", Status: "active", CollaborationMode: "plan",
	}}}
	planCases := map[string]browserPlanCase{}
	if os.Getenv("PLAN_PRESENTATION_ONLY") == "1" {
		server.config.Codex.(*questionBrowserCodex).transcript = codex.Transcript{ThreadID: "thread-1", Status: "idle", CollaborationMode: "plan", LatestTurnID: "turn-plan",
			Entries: []codex.TranscriptEntry{{TurnID: "turn-plan", TurnStatus: "completed", Kind: "plan", Text: browserPlanText()}}}
		server.config.Codex.(*questionBrowserCodex).settings.CollaborationMode = "plan"
		for _, key := range []string{"desktop", "mobile"} {
			q, caller, _ := workflowFixture(t)
			caller.Handle.Conversation.Session.Slug = "2026-11-19-plan-" + key
			store := browserPlanStore{&piplan.FileStore{Root: q.Root, Validate: q.Validate, Policy: func(context.Context, agentbackend.ConversationRef, piplan.Caller) (piplan.Policy, error) {
				return piplan.Policy{OriginalMode: "plan", Revision: "fixture", Idle: true, Eligible: true, Enforced: true}, nil
			}}}
			if _, err := store.PublishProposal(context.Background(), caller, browserPlanText(), piplan.NativeOrigin{EntryID: "proposal-a", Complete: true}); err != nil {
				t.Fatal(err)
			}
			planCases[key] = browserPlanCase{store: store, caller: caller, scope: piWorkflowNamespace(caller.Handle.Conversation)}
		}
	}
	httpServer := httptest.NewUnstartedServer(nil)
	server.config.BaseURL = "https://" + httpServer.Listener.Addr().String()
	server.trustedOrigins = []string{server.config.BaseURL}
	var err error
	server.conversation, err = conversation.NewHandler(conversation.Options{
		AllowedOrigins: []string{server.config.BaseURL}, BasePath: "/codex",
		Shutdown: server.stopping, Resolver: conversation.ResolverFunc(server.resolveConversation),
	})
	if err != nil {
		t.Fatal(err)
	}
	server.uploadHandler, err = conversation.NewUploadHandler(conversation.UploadOptions{
		BasePath: "/uploads", AllowedOrigins: []string{server.config.BaseURL}, Resolve: server.resolveUploads,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	httpServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/pi-plan" {
			fixture, ok := planCases[r.URL.Query().Get("case")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			ref := fixture.caller.Handle.Conversation
			descriptor, _ := json.Marshal(map[string]string{"backend": "pi", "basePath": "/api/sessions/" + ref.Session.Slug, "member": ref.Member, "namespace": fixture.scope})
			data := pageData{SessionBackend: "pi", ConversationScope: fixture.scope, PiTeamScope: fixture.scope, SelectedThreadID: "plan-thread", SelectedMember: "lead",
				ConversationID: ref.Session.Slug, HasConversation: true, ConversationReady: true, ConversationInteractive: true, MaxMessageBytes: session.MaxMessageBytes, PiWorkflow: string(descriptor),
				Session: &session.Summary{Manifest: session.Manifest{Slug: ref.Session.Slug}, Lifecycle: "active", ObservationIdentity: strings.Repeat("b", 64)}}
			server.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { server.render(w, "session", data) })).ServeHTTP(w, r)
			return
		}
		for _, fixture := range planCases {
			ref := fixture.caller.Handle.Conversation
			base := "/api/sessions/" + ref.Session.Slug + "/pi-plan"
			if r.URL.Path == base || strings.HasPrefix(r.URL.Path, base+"/") {
				(PiPlanHandler{Origin: server.config.BaseURL, Store: fixture.store, RenderTextMarkdown: server.renderTextMarkdown,
					Resolve: func(context.Context, *http.Request, string) (agentbackend.ConversationRef, error) {
						if r.Header.Get("X-Workspace-Conversation-Scope") != fixture.scope || r.URL.Query().Get("member") != "lead" {
							return ref, fmt.Errorf("wrong fixture scope")
						}
						return ref, nil
					}}).ServeHTTP(w, r)
				return
			}
		}
		if r.URL.Path == "/fixture/pi-transcript" {
			scope := "pi-workflow-v1:" + strings.Repeat("a", 64)
			data := pageData{SessionBackend: "pi", ConversationScope: scope, PiTeamScope: scope,
				PiTeam: &teamruntime.PiRoster{LeadModel: "gpt-6.2-sol", LeadEffort: "high", Members: []teamruntime.PiRosterMember{{Address: "reviewer0", State: "creating", Model: "gpt-6.2-astra", Effort: "xhigh", Access: "read_only"}}}, SelectedThreadID: "pi-thread",
				ConversationID: "2026-11-14-transcript-fixture", SelectedMember: "lead",
				HasConversation: true, ConversationReady: true, ConversationInteractive: true, MaxMessageBytes: session.MaxMessageBytes,
				PiWorkflow: `{"backend":"pi","basePath":"/api/sessions/2026-11-14-transcript-fixture","member":"lead","namespace":"` + scope + `"}`,
				Session:    &session.Summary{Manifest: session.Manifest{Slug: "2026-11-14-transcript-fixture"}, Lifecycle: "active", ObservationIdentity: strings.Repeat("b", 64)},
			}
			if r.URL.Query().Get("initialThread") == "empty" {
				data.SelectedThreadID = ""
			}
			server.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				server.render(w, "session", data)
			})).ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/fixture/clusters" {
			state := r.URL.Query().Get("state")
			status := cluster.Status{Kind: "alpha", Label: "Alpha", State: state, Ready: state == "running", Topology: "dual", Network: "bridge",
				Services: []cluster.Service{
					{Label: "Web UI", Accounts: []cluster.Account{{Label: "Administrator", Fields: []cluster.Field{{Label: "Login", Value: "test-user"}, {Label: "Password", Value: "fixture-secret", Secret: true}}}}},
					{Label: "Database", Accounts: []cluster.Account{{Label: "Database", Fields: []cluster.Field{{Label: "Login", Value: "database-user"}}}}},
				}, Commands: []cluster.Command{{Label: "services", Value: "alpha-devcluster ssh example services"}}}
			if r.URL.Query().Get("legacy") != "1" {
				status.Actions = []string{"start", "release"}
				if state == "running" {
					status.Actions = []string{"stop", "release"}
				}
			}
			if r.URL.Query().Get("busy") == "1" {
				status.Notice = "Cluster is changing. Status will update when the operation finishes."
			}
			data := pageData{Session: &session.Summary{Interactive: true}, Clusters: []cluster.Status{status}}
			if state == "absent" {
				data.Clusters = nil
			}
			if err := server.templates.ExecuteTemplate(w, "clusters", data); err != nil {
				t.Error(err)
			}
			return
		}
		if r.URL.Path == "/fixture/team" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			data := pageData{
				Session:   &session.Summary{Manifest: session.Manifest{Slug: "example", Codex: session.Codex{ThreadID: "thread-1"}}, Interactive: true},
				TeamRoles: teamRoles(teamruntime.Presets()),
				DirectTeam: &teamruntime.Roster{Members: []teamruntime.Member{
					{Address: "architect0", State: "ready", Access: "workspace_write", Model: "model-1", Effort: "medium", Thread: "01a10c52-451d-78b2-a8f9-63da636e13fd"},
					{Address: "reviewerwithalongeraddress0", State: "ready", Access: "read_only", Model: "gpt-6.1-sol-with-a-long-model-name", Effort: "xhigh", Thread: "01a12617-e2db-7a50-8e60-9ba7687670d3"},
				}},
				RemovedMembers: []teamruntime.Member{{Address: "removed0", State: "removed", Model: "model-1", Effort: "medium", Thread: "01a1265c-f81e-7100-8915-dda1ef347a0e"}},
			}
			if err := server.templates.ExecuteTemplate(w, "member-status", data); err != nil {
				t.Error(err)
			}
			return
		}

		if r.URL.Path == "/report-full/" {
			server.render(w, "session", pageData{
				Session:        &session.Summary{Manifest: session.Manifest{Slug: "report-full"}, Lifecycle: "active"},
				SessionBackend: "snajpagent", ProtectedLead: true, ProtectedPaging: true, ProtectedNavigation: true,
				ConversationScope: strings.Repeat("e", 64), ProtectedContinuity: strings.Repeat("d", 64),
				CommunicationScope: "fixture-report-source", ProtectedSettingsModel: "fixture-model",
			})
			return
		}

		if r.URL.Path == "/fixture/presentation" {
			transcript := codex.Transcript{ThreadID: "thread-1", Status: "idle", CollaborationMode: "default", Entries: []codex.TranscriptEntry{
				{Kind: "userMessage", ItemID: "user", Text: "# User heading\n\n- item\n\n[Plan](" + filepath.Join(server.config.Workspace, "work", "example", "plan.md") + ":1)"},
				{Kind: "userMessage", ItemID: "team", Text: "Team assignment from lead to implementer0:\n\nInternal work."},
				{Kind: "agentMessage", ItemID: "agent", Text: "A reply."},
			}}
			token, prefix := "\ue200cite\ue202ref\ue201", "Příliš 🐈 **answer** "
			transcript.Entries[2].Text = prefix + token + "\n\n`" + token + "`"
			transcript.Entries[2].Citations = []codex.CitationSpan{{Start: len(prefix), End: len(prefix) + len(token), Sources: []codex.CitationSource{{URL: "https://example.test/source", Title: `Český "title"`, Number: 1}}}}
			display := transcript.Entries[0].Text
			transcript.Entries[0].Text += "\n\nGenerated attachment envelope"
			transcript.Entries[0].DisplayText = &display
			transcript.Entries[0].Attachments = []codex.Attachment{{ID: "fixture-attachment", Name: "fixture.txt", Size: 17, State: "ready", DownloadURL: "/fixture/download"}}
			server.presentTranscript(&transcript)
			s := codex.TranscriptPage{Transcript: transcript}
			server.writeJSON(w, http.StatusOK, s)
			return
		}
		if r.URL.Path == "/fixture/download" {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Disposition", `attachment; filename="fixture.txt"`)
			_, _ = w.Write([]byte("Artifact fixture\n"))
			return
		}
		if r.URL.Path == "/fixture/refresh" {
			if key := r.URL.Query().Get("planCase"); key != "" {
				fixture, ok := planCases[key]
				if !ok || r.Method != http.MethodPost {
					http.Error(w, "invalid plan fixture control", 400)
					return
				}
				ref := fixture.caller.Handle.Conversation
				if r.URL.Query().Has("amend") {
					caller := fixture.caller
					caller.NativeToolCallID = "amendment"
					if _, err := fixture.store.PublishProposal(r.Context(), caller, browserPlanText(), piplan.NativeOrigin{EntryID: "proposal-b", Complete: true}); err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
				}
				if phase := r.URL.Query().Get("settle"); phase != "" {
					if phase != "accepted" && phase != "held" {
						http.Error(w, "invalid fixture phase", 400)
						return
					}
					v, err := fixture.store.Snapshot(r.Context(), ref)
					if err != nil || len(v.Acceptances) != 1 {
						http.Error(w, "missing original fixture acceptance", 500)
						return
					}
					outcome := "Accepted"
					if phase == "held" {
						outcome = "Unknown"
					}
					service := piplan.Service{Store: fixture.store.FileStore, Ports: piplan.Ports{
						Admit: func(ctx context.Context, _ agentbackend.ConversationRef, run func(context.Context) error) error {
							return run(ctx)
						},
						Current:        func(_ context.Context, caller piplan.Caller) (piplan.Caller, error) { return caller, nil },
						VerifyOrigin:   func(context.Context, piplan.Caller, piplan.Proposal) error { return nil },
						ApplyDefault:   func(context.Context, piplan.Caller, string) (bool, error) { return true, nil },
						ObserveDefault: func(context.Context, piplan.Caller, string) (bool, error) { return true, nil },
						Prepare:        func(context.Context, piplan.Caller, piplan.Acceptance) (string, error) { return "fixture-receipt", nil },
						Send:           func(context.Context, piplan.Caller, piplan.Acceptance) (string, error) { return outcome, nil },
						Lookup:         func(context.Context, piplan.Caller, piplan.Acceptance) (string, error) { return outcome, nil },
					}}
					_ = service.Advance(r.Context(), ref, v.Acceptances[0].AcceptanceID)
					v, err = fixture.store.Snapshot(r.Context(), ref)
					if err != nil || v.Acceptances[0].Phase != phase {
						http.Error(w, "fixture settlement failed", 500)
						return
					}
				}
			}
			select {
			case events <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		handler.ServeHTTP(w, r)
	})
	httpServer.StartTLS()
	defer httpServer.Close()
	for _, script := range []string{"chat_images_browser_test.cjs", "fork_settings_browser_test.cjs", "transcript_exact_visibility_browser_test.cjs", "long_transcript_browser_test.cjs", "communication_browser_test.cjs", "pending_drop_browser_test.cjs", "message_delivery_browser_test.cjs", "portal_delivery_browser_test.cjs", "portal_improvements_browser_test.cjs", "question_browser_test.cjs", "optional_questions_browser_test.cjs", "page_lifecycle_browser_test.cjs", "presentation_browser_test.cjs", "team_settings_browser_test.cjs", "team_activity_browser_test.cjs", "usability_browser_test.cjs", "repository_review_live_browser_test.cjs", "paging_browser_live_test.cjs", "mode_refresh_browser_test.cjs", "cluster_controls_browser_test.cjs", "recovery_display_browser_test.cjs", "receipt_rollback_browser_test.cjs", "retry_activity_browser_test.cjs", "composer_handoff_browser_test.cjs", "required_question_keyboard_browser_test.cjs", "codex_control_preload_browser_test.cjs"} {
		t.Run(script, func(t *testing.T) {
			if script == "chat_images_browser_test.cjs" || script == "retry_activity_browser_test.cjs" || script == "composer_handoff_browser_test.cjs" {
				store, err := teamruntime.NewStore(server.config.UserStateRoot, server.config.Workspace)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.Update(context.Background(), "example", "thread-1", true, func(roster *teamruntime.Roster) error {
					roster.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: "member-thread", Model: "gpt-6.1-sol", Effort: "xhigh", Behavior: "implementer", Access: "workspace_write", State: "ready", AddedAt: time.Now().UTC()}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			command := exec.Command("node", script, httpServer.URL)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", script, err, output)
			} else {
				t.Log(string(output))
			}
		})
	}
}
