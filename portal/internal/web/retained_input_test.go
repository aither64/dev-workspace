package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

const retainedInputID = "00000000-0000-4000-8000-000000000091"

func (f *planDeliveryFixture) messageRequest(retry bool) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"message": "manual message", "clientUserMessageId": retainedInputID, "retry": retry})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r := httptest.NewRequest(http.MethodPost, "/api/sessions/example/message", strings.NewReader(string(body))).WithContext(ctx)
	r.Header.Set("Origin", f.s.config.BaseURL)
	r.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(out, r)
	return out
}

func prepareOpenHeldInput(t *testing.T, f *planDeliveryFixture, lifecycle string) {
	t.Helper()
	writeWebTrackingFiles(t, f.wire.cwd, lifecycle)
	f.s.config.RecoverSessions = true
	ctx := context.Background()
	if err := f.s.recoveryStore().Set(ctx, "example", "thread-1", f.socket, false, false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.recoveryStore().Set(ctx, "example", "thread-1", f.socket, true, false); err != nil {
		t.Fatal(err)
	}
}

// Reconciliation advances terminal authority independently of the historical
// manifest and selected App Server versions. Admission must not repair either.
func olderInputProvenance(t *testing.T, f *planDeliveryFixture, creationReady bool) func() {
	t.Helper()
	manifest := filepath.Join(f.wire.cwd, "portal.yml")
	authority := filepath.Join(f.s.config.AuthorityDir, "example.json")
	for _, file := range []struct{ path, version string }{{manifest, "0.154.0"}, {authority, "0.159.2"}, {f.s.config.Tmux, "0.159.2"}} {
		data, err := os.ReadFile(file.path)
		if err != nil || !bytes.Contains(data, []byte("0.152.1")) {
			t.Fatal("fixture version missing", file.path, err)
		}
		data = bytes.ReplaceAll(data, []byte("0.152.1"), []byte(file.version))
		if file.path == manifest && creationReady {
			data = append(data, []byte("creation:\n  state: ready\n  initial_goal_sent: true\n")...)
		}
		if err := os.WriteFile(file.path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.s.config.CodexVersion = "0.164.0"
	snapshots := map[string][]byte{}
	for _, path := range []string{manifest, authority} {
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		snapshots[path] = before
	}
	return func() {
		for path, before := range snapshots {
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Error("admission changed retained provenance", path, err)
			}
		}
	}
}

func TestRetainedOpenInputHTTPKeepsExactOriginal(t *testing.T) {
	for _, lifecycle := range []string{"active", "complete", "abandoned"} {
		for _, stage := range []string{"fresh", "prepared", "accepted", "unknown"} {
			t.Run(lifecycle+"/"+stage, func(t *testing.T) {
				f := newPlanDeliveryFixture(t)
				ctx := context.Background()
				if stage == "prepared" {
					if err := f.client.PrepareSend("thread-1", "manual message", retainedInputID, "", false); err != nil {
						t.Fatal(err)
					}
				}
				var original codex.SendReceipt
				if stage == "accepted" || stage == "unknown" {
					f.wire.mu.Lock()
					f.wire.lost = stage == "unknown"
					f.wire.mu.Unlock()
					var err error
					original, err = f.client.Client.Send(ctx, "thread-1", "manual message", retainedInputID, "")
					if (err != nil) != (stage == "unknown") {
						t.Fatal(original, err)
					}
				}
				prepareOpenHeldInput(t, f, lifecycle)
				if lifecycle == "active" {
					t.Cleanup(olderInputProvenance(t, f, true))
				}
				if lifecycle == "active" {
					before, err := f.s.recoveryStore().Load("example")
					if err != nil {
						t.Fatal(err)
					}
					failRecoveryHelper(t, f.s, "75")
					summary, err := session.Find(f.s.config.Workspace, "example")
					if err != nil {
						t.Fatal(err)
					}
					f.s.recoverRuntimeSession(ctx, *summary, time.Now().Add(time.Hour), make(chan struct{}, 2))
					after, err := f.s.recoveryStore().Load("example")
					if err != nil || !reflect.DeepEqual(before, after) || f.s.recoveryOperations["example"].State != "" {
						t.Fatal("recovery reconciliation changed original permission", before, after, err)
					}
				}
				// Staging a mode is local. The first explicit input must apply it before native dispatch.
				if stage == "fresh" || stage == "prepared" {
					mode := "default"
					c := recoveryConversationClient{Client: f.client, server: f.s, slug: "example", root: "thread-1", thread: "thread-1"}
					if _, err := c.UpdateThreadSettings(ctx, "thread-1", codex.ThreadSettingsUpdate{CollaborationMode: &mode}); err != nil {
						t.Fatal(err)
					}
					f.wire.mu.Lock()
					f.wire.requireMode = mode
					f.wire.mu.Unlock()
				}
				f.wire.mu.Lock()
				beforeResumes, beforeUpdates := f.wire.resumes, f.wire.updates
				f.wire.mu.Unlock()
				// A saved unknown browser entry may have no native attempt because
				// the old resolver refused before decoding it. Retry keeps its ID.
				out := f.messageRequest(stage != "fresh" || lifecycle == "active")
				if stage == "unknown" {
					if out.Code != http.StatusConflict || !strings.Contains(out.Body.String(), `"code":"message_delivery_unknown"`) || strings.Contains(out.Body.String(), `"notSent":true`) {
						t.Fatal("unknown original relabeled or dispatched", out.Code, out.Body.String())
					}
				} else {
					if out.Code != http.StatusAccepted {
						t.Fatal(out.Code, out.Body.String())
					}
					var receipt codex.SendReceipt
					if err := json.Unmarshal(out.Body.Bytes(), &receipt); err != nil || receipt.ClientUserMessageID != retainedInputID {
						t.Fatal(receipt, err)
					}
					if stage == "accepted" && receipt != original {
						t.Fatal("original receipt changed", receipt, original)
					}
					if again := f.messageRequest(true); again.Code != http.StatusAccepted {
						t.Fatal(again.Code, again.Body.String())
					}
				}
				f.wire.mu.Lock()
				starts, queues, resumes, updates := f.wire.starts, f.wire.queues, f.wire.resumes, f.wire.updates
				id, message := f.wire.messageID, f.wire.message
				f.wire.mu.Unlock()
				if starts != 1 || queues != 0 || id != retainedInputID || !strings.Contains(message, "manual message") {
					t.Fatal("original input replayed or queued", starts, queues)
				}
				if (stage == "accepted" || stage == "unknown") && (resumes != beforeResumes || updates != beforeUpdates || !f.s.recoveryHeld("example", "thread-1")) {
					t.Fatal("historical receipt activated a held thread", resumes, updates)
				}
				summary, err := session.Find(f.s.config.Workspace, "example")
				if err != nil || summary.Lifecycle != lifecycle || summary.Archived {
					t.Fatal("input changed lifecycle", summary, err)
				}
			})
		}
	}
}

// A held-lock proof still uses the real native admission, including exact
// prepared-input exclusion. Unknown observation must not grant Send permission.
type retainedInputUnknownProofClient struct {
	*planDeliveryClient
	proofs int
}

func (c *retainedInputUnknownProofClient) ObserveThreadIdentityExceptPreparedSend(context.Context, string, string, string, workspacecodex.ArchiveState, workspacecodex.PreparedSend) (workspacecodex.ThreadObservation, error) {
	c.proofs++
	return workspacecodex.ThreadObservation{}, errors.New("synthetic retained proof unavailable")
}

func TestRetainedOpenInputHeldTeamProofStillRefusesUnknown(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	prepareOpenHeldInput(t, f, "complete")
	client := &retainedInputUnknownProofClient{planDeliveryClient: f.client}
	f.s.config.Codex = client
	for range 2 {
		out := f.messageRequest(true)
		if out.Code != http.StatusServiceUnavailable || !strings.Contains(out.Body.String(), `"code":"message_not_sent"`) {
			t.Fatal("unknown retained proof allowed input", out.Code, out.Body.String())
		}
	}
	f.wire.mu.Lock()
	defer f.wire.mu.Unlock()
	if client.proofs != 2 || f.wire.starts != 0 || f.wire.queues != 0 || f.wire.resumes != 0 || !f.s.recoveryHeld("example", "thread-1") {
		t.Fatal("failed proof changed original input or released execution", client.proofs, f.wire.starts, f.wire.queues, f.wire.resumes)
	}
}

func TestRetainedOlderInputOrdinaryHTTP(t *testing.T) {
	f := newPlanDeliveryFixture(t)
	t.Cleanup(olderInputProvenance(t, f, false))
	out := f.messageRequest(true)
	if out.Code != http.StatusAccepted {
		t.Fatal(out.Code, out.Body.String())
	}
	f.wire.mu.Lock()
	defer f.wire.mu.Unlock()
	if f.wire.starts != 1 || f.wire.queues != 0 || f.wire.messageID != retainedInputID {
		t.Fatal("ordinary input changed identity or replayed", f.wire.starts, f.wire.messageID)
	}
}

func TestRetainedOpenInputHTTPRejectsChangedAuthorityAndArchive(t *testing.T) {
	for _, change := range []string{"authority", "socket", "version", "archive"} {
		t.Run(change, func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			prepareOpenHeldInput(t, f, "complete")
			olderInputProvenance(t, f, false)
			if change == "archive" {
				path := filepath.Join(f.wire.cwd, "portal.yml")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(data, []byte("finalized_at: \"2026-10-27T00:00:00Z\"\n")...), 0600); err != nil {
					t.Fatal(err)
				}
				parent := filepath.Join(f.s.config.Workspace, "archive")
				if err := os.MkdirAll(parent, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(f.wire.cwd, filepath.Join(parent, "example")); err != nil {
					t.Fatal(err)
				}
			} else {
				authority, err := session.LoadRuntimeAuthority(f.s.config.AuthorityDir, "example", f.s.config.Workspace)
				if err != nil {
					t.Fatal(err)
				}
				if change == "authority" {
					authority.CodexThreadID = "different-root"
				} else if change == "socket" {
					authority.CodexSocketPath = "/run/another.sock"
				} else {
					authority.CodexClientVersion = "0.160.0"
				}
				data, _ := json.Marshal(authority)
				if err := os.WriteFile(filepath.Join(f.s.config.AuthorityDir, "example.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			out := f.messageRequest(true)
			if out.Code < 400 {
				t.Fatal(out.Code, out.Body.String())
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			if f.wire.starts != 0 || f.wire.queues != 0 || f.wire.resumes != 0 {
				t.Fatal("invalid identity dispatched", f.wire.starts, f.wire.queues, f.wire.resumes)
			}
		})
	}
}

func TestRetainedOpenPlanPolicyRemainsActiveOnly(t *testing.T) {
	for _, lifecycle := range []string{"complete", "abandoned"} {
		t.Run(lifecycle, func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			prepareOpenHeldInput(t, f, lifecycle)
			out := f.request(context.Background(), planDeliveryID, "plan-turn", "same")
			if out.Code < 400 {
				t.Fatal(fmt.Sprint("plan admitted from ", lifecycle), out.Code)
			}
			f.wire.mu.Lock()
			defer f.wire.mu.Unlock()
			if f.wire.starts != 0 || f.wire.updates != 0 || f.wire.resumes != 0 {
				t.Fatal("plan policy changed", f.wire.starts, f.wire.updates, f.wire.resumes)
			}
		})
	}
}

// Uses the same production HTTP handler and pinned client as the Go route
// regressions above. Each browser/scenario has independent disposable state.
func TestRetainedOpenInputBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 with Nix Playwright")
	}
	for _, engine := range []string{"chromium", "firefox"} {
		for _, scenario := range []string{"accepted", "unknown"} {
			t.Run(engine+"/"+scenario, func(t *testing.T) {
				f := newPlanDeliveryFixture(t)
				ctx := context.Background()
				f.wire.mu.Lock()
				f.wire.expectedInput = "say hi"
				f.wire.latest = "prior-turn"
				f.wire.mode = "default" // The browser selects Plan; require a real native mode change before Send.
				f.wire.writeMode()
				f.wire.hide = true // Keep browser receipt confirmation separate from later transcript observation.
				f.wire.mu.Unlock()
				if scenario == "unknown" {
					f.wire.mu.Lock()
					f.wire.lost = true
					f.wire.mu.Unlock()
					_, err := f.client.Client.Send(ctx, "thread-1", "say hi", retainedInputID, "")
					var unknown *codex.UnknownSendOutcomeError
					if !errors.As(err, &unknown) {
						t.Fatal("fixture must retain a real uncertain attempt", err)
					}
					f.wire.mu.Lock()
					f.wire.status = "completed"
					f.wire.mu.Unlock() // Execution settled, but its submission receipt is still unproven.
				}
				prepareOpenHeldInput(t, f, "active")
				t.Cleanup(olderInputProvenance(t, f, true))
				f.wire.mu.Lock()
				f.wire.checkHeld = true
				f.wire.holdUntilReceipt = true
				f.wire.calls = nil
				if scenario == "accepted" {
					f.wire.requireMode = "plan"
				}
				f.wire.mu.Unlock()
				f.s.uploadStore.MinFreeBytes = 0
				httpServer := httptest.NewUnstartedServer(nil)
				f.s.config.BaseURL = "https://" + httpServer.Listener.Addr().String()
				f.s.trustedOrigins = []string{f.s.config.BaseURL}
				handler, err := conversation.NewHandler(conversation.Options{AllowedOrigins: f.s.trustedOrigins, BasePath: "/codex", Shutdown: f.s.stopping, Resolver: conversation.ResolverFunc(f.s.resolveConversation)})
				if err != nil {
					t.Fatal(err)
				}
				f.s.conversation = handler
				f.s.uploadHandler, err = conversation.NewUploadHandler(conversation.UploadOptions{BasePath: "/uploads", AllowedOrigins: f.s.trustedOrigins, Resolve: f.s.resolveUploads})
				if err != nil {
					t.Fatal(err)
				}
				helperCalls := installRecoveryFailureHelper(t, f.s, "75")
				recoveryChecks := 0
				var originalCalls []string
				root := f.s.Handler()
				var requestMu sync.Mutex
				var requests []struct {
					Message     string   `json:"message"`
					ID          string   `json:"clientUserMessageId"`
					Retry       bool     `json:"retry"`
					Attachments []string `json:"attachmentIds"`
				}
				httpServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					// Ordinary reads synchronize the synthetic failure, verified
					// coordinator step and delayed History visibility.
					if r.Method == http.MethodGet && r.URL.Path == "/api/sessions/example/recovery" {
						requestMu.Lock()
						recoveryChecks++
						check := recoveryChecks
						requestMu.Unlock()
						switch check {
						case 1:
							if scenario == "accepted" {
								// The initial Send activated the thread. Simulate a later
								// recovery hold on the same recorded conversation.
								f.wire.mu.Lock()
								originalCalls = slices.Clone(f.wire.calls)
								f.wire.status = "completed"
								f.wire.mu.Unlock()
								if f.s.recoveryHeld("example", "thread-1") {
									t.Error("original accepted input did not activate")
								}
								if err := f.s.recoveryStore().Set(r.Context(), "example", "thread-1", f.socket, false, false); err != nil {
									t.Error(err)
									return
								}
								if err := f.s.recoveryStore().Set(r.Context(), "example", "thread-1", f.socket, true, false); err != nil {
									t.Error(err)
									return
								}
							}
							f.s.restoreRuntime(r.Context(), "example")
						case 2:
							summary, err := session.Find(f.s.config.Workspace, "example")
							if err != nil {
								t.Error(err)
								return
							}
							before, err := f.s.recoveryStore().Load("example")
							if err != nil {
								t.Error(err)
								return
							}
							f.s.recoverRuntimeSession(r.Context(), *summary, time.Now().Add(time.Hour), make(chan struct{}, 2))
							after, err := f.s.recoveryStore().Load("example")
							if err != nil || !reflect.DeepEqual(before, after) {
								t.Error("coordinator changed hold or continuation", err)
							}
						case 3:
							if scenario != "accepted" {
								t.Error("unproved original requested an unexpected third recovery read")
								return
							}
							f.wire.mu.Lock()
							f.wire.hide = false
							f.wire.mu.Unlock()
						}
					}
					if r.Method == http.MethodPost && r.URL.Path == "/codex/conversations/example/message" {
						t.Error("underbound FIFO head sent a conditional recovery request")
					}
					if r.Method == http.MethodPost && r.URL.Path == "/api/sessions/example/message" {
						f.wire.mu.Lock()
						if len(f.wire.calls) != 0 || !f.s.recoveryHeld("example", "thread-1") {
							t.Error("idle timing reads activated native execution", f.wire.calls)
						}
						f.wire.mu.Unlock()
						body, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
							return
						}
						r.Body = io.NopCloser(bytes.NewReader(body))
						var request struct {
							Message     string   `json:"message"`
							ID          string   `json:"clientUserMessageId"`
							Retry       bool     `json:"retry"`
							Attachments []string `json:"attachmentIds"`
						}
						if err := json.Unmarshal(body, &request); err != nil {
							t.Error(err)
						}
						requestMu.Lock()
						requests = append(requests, request)
						requestMu.Unlock()
					}
					root.ServeHTTP(w, r)
				})
				httpServer.StartTLS()
				defer httpServer.Close()
				command := exec.Command("node", "recovery_input_browser_test.cjs", httpServer.URL, scenario, engine)
				output, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("%s: %v\n%s", scenario, err, output)
				}
				t.Log(string(output))
				requestMu.Lock()
				defer requestMu.Unlock()
				wantRecoveryChecks := 2
				if scenario == "accepted" {
					wantRecoveryChecks++
				}
				if data, err := os.ReadFile(helperCalls); err != nil || string(data) != "resume example --as-is\n" || recoveryChecks != wantRecoveryChecks {
					t.Fatal("coordinator repeated helper or missed real failure", string(data), recoveryChecks, err)
				}
				f.wire.mu.Lock()
				defer f.wire.mu.Unlock()
				if f.wire.starts != 1 || f.wire.queues != 0 || f.wire.messageID != retainedInputID {
					t.Fatal("native replay or identity changed", f.wire.starts, f.wire.queues, f.wire.messageID)
				}
				if !f.s.recoveryHeld("example", "thread-1") || !slices.Equal(f.wire.calls, originalCalls) {
					t.Fatal("recovery observation released the hold or changed native execution", f.wire.calls)
				}
				if scenario == "accepted" {
					if len(requests) != 1 || requests[0].Retry || requests[0].ID != retainedInputID ||
						requests[0].Message != "say hi" || len(requests[0].Attachments) != 1 || !f.wire.holdUntilReceipt {
						t.Fatal("original admission changed action, identity, attachment or ordering", requests, f.wire.calls)
					}
					mode, send := slices.Index(f.wire.calls, "mode"), slices.Index(f.wire.calls, "send")
					if mode < 0 || send <= mode {
						t.Fatal("mode did not precede exact send", f.wire.calls)
					}
					if !strings.Contains(f.wire.message, requests[0].Attachments[0]) {
						t.Fatal("original attachment is missing from native input", requests[0].Attachments)
					}
				} else if len(requests) != 0 {
					t.Fatal("unknown original activated", requests)
				}
			})
		}
	}
}
