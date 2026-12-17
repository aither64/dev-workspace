package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

func managedNameRequest(f *pairedNewSplitFixture, ctx context.Context) *http.Request {
	req := httptest.NewRequest(http.MethodPost, f.server.config.BaseURL+"/api/session-name", strings.NewReader(f.form.Encode())).WithContext(ctx)
	req.Header.Set("Origin", f.server.config.BaseURL)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return req
}

func newManagedNamingFixture(t *testing.T) *pairedNewSplitFixture {
	t.Helper()
	f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
	f.form.Set("name", "")
	f.server.config.SnajpagentNew.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	return f
}

func managedNamingResponse(f *pairedNewSplitFixture, ctx context.Context) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(response, managedNameRequest(f, ctx))
	return response
}

func TestManagedNewNamingThenExactNamedHandoff(t *testing.T) {
	for _, full := range []bool{false, true} {
		label := "solo"
		if full {
			label = "delegated_4"
		}
		t.Run(label, func(t *testing.T) {
			f := newManagedNamingFixture(t)
			s, ctx := f.server, t.Context()
			installed := s.config.SnajpagentNew
			enrollments := 0
			installed.CheckAttachmentUpload = func(ctx context.Context) error { return ctx.Err() }
			if full {
				preset := managedFullTeamFixture(4)
				lead := agentteams.Role{Model: f.form.Get("model"), Effort: f.form.Get("effort"), Purpose: "lead", Instructions: preset.LeadInstructions}
				roles := map[string]agentteams.Role{"team_lead": lead}
				for _, member := range preset.Members {
					roles[member.Role] = agentteams.Role{
						Model: lead.Model, Effort: lead.Effort, Behavior: member.Behavior, Purpose: member.Purpose,
						Instructions: member.Instructions, Access: member.Access,
					}
				}
				s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{
					SchemaVersion: 6, ExecutionAccess: "full_access", CatalogDigest: preset.CatalogDigest,
					Teams: map[string]agentteams.Team{preset.ID: {
						Description: preset.Description, TeamDigest: preset.TeamDigest, Mode: "development",
						MaxOpenAgents: len(preset.Members), Roles: roles, InitialMemberCounts: map[string]int{"implementer": 4},
						Lifecycle: agentteams.Lifecycle{Startup: "on_demand", Communication: "lead_mediated"},
					}},
				}}
				s.config.snajpagentWebNew.runtime.nativeTeamNew = true
				installed.CheckTeam, installed.CheckNativeTeam = installed.CheckOperator, installed.CheckOperator
				f.form.Set("team", preset.ID)
				f.form.Set("catalogDigest", preset.CatalogDigest)
			} else {
				config, err := s.installedSnajpagentSelection(snajpagentNewRequest{
					HostProvider: f.form.Get("provider"), Profile: providerconfig.Gateway,
					Model: f.form.Get("model"), Effort: f.form.Get("effort"),
				})
				if err != nil {
					t.Fatal(err)
				}
				menu := testSnajpagentSelectionMenu()
				menu.Initial = config.Primary
				gateway := &menu.Profiles[0]
				gateway.HostProvider, gateway.KeyFile = f.form.Get("provider"), config.GatewayKeyFile
				gateway.BaseURL, gateway.EndpointSHA256 = config.GatewayBaseURL, planDigest(config.GatewayBaseURL)
				gateway.Models = []providerconfig.LaunchModel{{ID: config.Primary.Model.ID, Efforts: []string{config.Primary.Model.Effort}}}
				installed.SelectionMenu, installed.CheckProviderMenu = &menu, installed.CheckOperator
				installed.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
					enrollments++
					return EnrollmentValid, ctx.Err()
				}
			}
			names := 0
			s.config.SessionNamer = func(ctx context.Context, prompt, gateway string) (string, error) {
				names++
				if prompt != f.form.Get("goal") || gateway != f.form.Get("provider") {
					t.Error("naming received something other than the original text and admitted gateway")
				}
				transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_EX|unix.LOCK_NB)
				if err != nil {
					t.Errorf("inference retained transition SH: %v", err)
					return "", err
				}
				if transition == nil {
					t.Error("missing original transition lock")
				}
				unlock()
				if !s.operationMu.TryLock() {
					t.Error("inference retained the preparation mutex")
				} else {
					s.operationMu.Unlock()
				}
				if err := s.uploadCreationMu.Lock(ctx); err != nil {
					return "", err
				}
				s.uploadCreationMu.Unlock()
				return `{"name":"fixture-naming"}`, nil
			}
			f.form.Set("sensitive", "true")
			f.form.Set("uploadScope", preparationTestID(2))
			f.form.Add("attachmentIds", preparationTestID(3))
			if full {
				wanted := f.form.Get("catalogDigest")
				f.form.Set("catalogDigest", strings.Repeat("c", 64))
				if status := managedNamingResponse(f, ctx).Code; status != http.StatusServiceUnavailable {
					t.Fatalf("stale Full selection returned %d", status)
				}
				f.form.Set("catalogDigest", wanted)
			} else {
				wanted := f.form.Get("effort")
				f.form.Set("effort", "high")
				if status := managedNamingResponse(f, ctx).Code; status != http.StatusServiceUnavailable {
					t.Fatalf("unavailable Solo initial pair returned %d", status)
				}
				f.form.Set("effort", wanted)
			}
			response := managedNamingResponse(f, ctx)
			var body map[string]string
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
				json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body) != 2 ||
				body["requestId"] != managedTestRequestID || body["name"] != "fixture-naming" {
				t.Fatalf("naming suggestion = %d %s", response.Code, response.Body.String())
			}
			if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) ||
				f.calls(t) != 0 || f.opens.Load() != 0 || f.roots.Load() != 0 || f.owners.Load() != 0 || enrollments != 0 {
				t.Fatalf("naming reserved or ran creation work: %v", err)
			}
			if status := f.request(ctx).Code; status != http.StatusBadRequest {
				t.Fatalf("blank name bypassed final creation admission: %d", status)
			}
			f.form.Del("attachmentIds")
			f.form.Set("uploadScope", "")
			f.form.Set("name", body["name"])
			f.file(t, "fail-2") // Stop the worker at its existing offline discovery seam.
			if response := f.request(ctx); response.Code != http.StatusAccepted {
				t.Fatalf("named handoff = %d %s", response.Code, response.Body.String())
			}
			s.operationWG.Wait()
			record, err := s.readManagedPreparation(managedTestRequestID)
			if err != nil || record.Base != body["name"] || record.NamingOutcome != "custom" ||
				record.Slug != f.form.Get("creation_date")+"-"+body["name"] || !record.Snapshot.Input.Sensitive ||
				(record.Snapshot.ManagedTeam != nil) != full {
				t.Fatalf("named handoff changed the accepted request: %v", err)
			}
			if full && len(record.Snapshot.ManagedTeam.Preset.Members) != 6 {
				t.Fatal("the Full preset lost a member")
			}
			if !full && enrollments == 0 {
				t.Fatal("named selectable Solo skipped its ordinary enrollment proof")
			}
			// The named Full worker reaches its second model query. Selectable
			// Solo stops before it because this fixture has no worker pin.
			discoveries := 1
			if full {
				discoveries++
			}
			if f.calls(t) != discoveries {
				t.Fatalf("named handoff model queries = %d, want %d", f.calls(t), discoveries)
			}
			receipt, err := os.ReadFile(s.creationPath(record.Slug))
			if err != nil {
				t.Fatal(err)
			}
			if status := f.request(ctx).Code; status != http.StatusAccepted {
				t.Fatalf("exact named replay = %d", status)
			}
			f.form.Set("goal", "a different request")
			if status := f.request(ctx).Code; status != http.StatusConflict {
				t.Fatalf("changed body replay = %d", status)
			}
			f.form.Set("name", "")
			if status := managedNamingResponse(f, ctx).Code; status == http.StatusOK {
				t.Fatal("an already accepted request obtained another suggestion")
			}
			assertManagedNewFile(t, s.creationPath(record.Slug), receipt)
			if names != 1 || f.calls(t) != discoveries || f.roots.Load() != 0 || f.owners.Load() != 0 {
				t.Fatalf("name=%d discovery=%d roots=%d owner=%d", names, f.calls(t), f.roots.Load(), f.owners.Load())
			}
		})
	}
}

func TestManagedNewNamingAdmissionAndCollisions(t *testing.T) {
	for _, test := range []struct {
		name  string
		edit  func(*testing.T, *pairedNewSplitFixture, string)
		want  int
		calls int
	}{
		{"missing name", func(t *testing.T, f *pairedNewSplitFixture, _ string) { f.form.Del("name") }, 400, 0},
		{"explicit name", func(t *testing.T, f *pairedNewSplitFixture, _ string) { f.form.Set("name", "Keep_This") }, 400, 0},
		{"files without text", func(t *testing.T, f *pairedNewSplitFixture, _ string) {
			f.form.Set("goal", "")
			f.form.Set("uploadScope", preparationTestID(2))
			f.form.Add("attachmentIds", preparationTestID(3))
		}, 400, 0},
		{"other gateway", func(t *testing.T, f *pairedNewSplitFixture, _ string) { f.form.Set("provider", "other") }, 503, 0},
		{"unavailable Full catalog", func(t *testing.T, f *pairedNewSplitFixture, _ string) {
			f.server.installedTeams = &agentteams.Installed{}
			f.form.Set("team", "delegated_4")
			f.form.Set("catalogDigest", strings.Repeat("a", 64))
		}, 503, 0},
		{"no operator", func(t *testing.T, f *pairedNewSplitFixture, _ string) {
			f.server.config.SnajpagentNew.CheckOperator = func(context.Context) error { return sessionlaunch.ErrHeld }
		}, 503, 0},
		{"read withdrawn", func(t *testing.T, f *pairedNewSplitFixture, _ string) { f.read.Store(false) }, 503, 0},
		{"switch exclusion", func(t *testing.T, f *pairedNewSplitFixture, _ string) {
			_, unlock, err := f.server.acquireTransitionContext(t.Context(), unix.LOCK_EX)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unlock)
		}, 503, 0},
		{"occupied and busy", func(t *testing.T, f *pairedNewSplitFixture, slug string) {
			if err := os.MkdirAll(filepath.Join(f.server.config.Workspace, "work", slug), 0700); err != nil {
				t.Fatal(err)
			}
			lock, err := session.LockRuntimeExclusive(f.server.config.AuthorityDir, slug)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
		}, 200, 1},
		{"busy without occupancy", func(t *testing.T, f *pairedNewSplitFixture, slug string) {
			lock, err := session.LockCreation(f.server.config.AuthorityDir, slug)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
		}, 503, 1},
		{"unreadable occupancy", func(t *testing.T, f *pairedNewSplitFixture, slug string) {
			path := f.server.creationPath(slug)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("damaged receipt"), 0600); err != nil {
				t.Fatal(err)
			}
		}, 503, 1},
		{"unavailable naming", nil, 503, 0},
		{"failed naming", nil, 503, 1},
		{"authority lost during naming", nil, 503, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newManagedNamingFixture(t)
			calls := 0
			if test.name != "unavailable naming" {
				f.server.config.SessionNamer = func(context.Context, string, string) (string, error) {
					calls++
					switch test.name {
					case "failed naming":
						return "", errors.New("private upstream error")
					case "authority lost during naming":
						f.read.Store(false)
					}
					return `{"name":"fixture-naming"}`, nil
				}
			}
			if test.edit != nil {
				test.edit(t, f, f.form.Get("creation_date")+"-fixture-naming")
			}
			response := managedNamingResponse(f, t.Context())
			if response.Code != test.want || calls != test.calls ||
				strings.Contains(response.Body.String(), "private upstream error") {
				t.Fatalf("response=%d naming operations=%d body=%s", response.Code, calls, response.Body.String())
			}
			if test.want == http.StatusOK && !strings.Contains(response.Body.String(), `"name":"fixture-naming-2"`) {
				t.Fatalf("positive occupancy did not advance to the next name: %s", response.Body.String())
			}
		})
	}
}

func TestManagedNewNamingCancellation(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		label := "request"
		if shutdown {
			label = "shutdown"
		}
		t.Run(label, func(t *testing.T) {
			f := newManagedNamingFixture(t)
			entered := make(chan struct{})
			f.server.config.SessionNamer = func(ctx context.Context, _, _ string) (string, error) {
				close(entered)
				<-ctx.Done()
				return "", ctx.Err()
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- managedNamingResponse(f, ctx) }()
			awaitPairedNewSplit(t, entered)
			if shutdown {
				closed := make(chan struct{}, 1)
				go func() { f.server.Close(); closed <- struct{}{} }()
				awaitPairedNewSplit(t, closed)
			} else {
				cancel()
			}
			if response := awaitPairedNewSplit(t, done); response.Code != http.StatusServiceUnavailable {
				t.Fatalf("canceled naming returned %d", response.Code)
			}
			if _, err := f.server.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("canceled naming retained a preparation: %v", err)
			}
		})
	}
}
