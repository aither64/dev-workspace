package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestManagedNewCLISplitAdmission(t *testing.T) {
	for _, name := range []string{"exact Solo", "exact Full", "wrong package", "withdraw during discovery"} {
		t.Run(name, func(t *testing.T) {
			f := newPairedNewSplitFixture(t, GatewayTurnsWrite, 2)
			s := f.server
			app := t.TempDir()
			s.config.SnajpagentNew.PairedWriter = &SnajpagentPairedWriter{
				PackageRoot: app,
				Check:       func(ctx context.Context) error { return ctx.Err() },
				Fresh:       func(context.Context) (func(), error) { return func() {}, nil },
			}
			s.config.SnajpagentNew.CheckOperator = RequireWorkspaceOperator
			f.form.Set("automaticGoals", "false")
			full := name == "exact Full"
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
				s.config.SnajpagentNew.CheckTeam = func(ctx context.Context) error { return ctx.Err() }
				s.config.SnajpagentNew.CheckNativeTeam = s.config.SnajpagentNew.CheckTeam
				f.form.Set("team", preset.ID)
				f.form.Set("catalogDigest", preset.CatalogDigest)
			}
			var permit atomic.Bool
			permit.Store(true)
			selected := app
			if name == "wrong package" {
				selected = s.config.PackageRoot
			}
			ctx := WithManagedNewCLI(t.Context(), selected, func(ctx context.Context) error {
				if !permit.Load() {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			})
			if RequireWorkspaceOperator(ctx) == nil {
				t.Fatal("CLI has ordinary operator access")
			}
			var response *httptest.ResponseRecorder
			if name == "withdraw during discovery" {
				f.file(t, "hold-1")
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- f.request(ctx) }()
				f.entered(t, 1)
				permit.Store(false)
				f.release(t, 1)
				response = awaitPairedNewSplit(t, done)
			} else {
				response = f.request(ctx)
			}
			if name == "wrong package" || name == "withdraw during discovery" {
				if response.Code == http.StatusAccepted {
					t.Fatal("a wrong or withdrawn peer reached handoff")
				}
				if _, err := s.readManagedPreparation(managedTestRequestID); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a wrong or withdrawn peer left a reservation: %v", err)
				}
				return
			}
			if response.Code != http.StatusAccepted || f.calls(t) != 1 {
				t.Fatalf("expected one discovery and handoff: status=%d discoveries=%d", response.Code, f.calls(t))
			}
			record, err := s.readManagedPreparation(managedTestRequestID)
			if err != nil || record.Managed.Package != app || record.Attempt != 1 || record.State != "handed_off" ||
				(record.Snapshot.ManagedTeam != nil) != full {
				t.Fatalf("managed handoff: %v", err)
			}

			const api = "/api/session-creations/" + managedTestRequestID
			request := func(ctx context.Context, method, path, receipt string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, s.config.BaseURL+path, nil).WithContext(ctx)
				req.Header.Set("Origin", s.config.BaseURL)
				req.Header.Set("X-Workspace-Preparation-Receipt", receipt)
				got := httptest.NewRecorder()
				s.Handler().ServeHTTP(got, req)
				return got
			}
			for _, rejected := range []*httptest.ResponseRecorder{
				request(ctx, http.MethodGet, api, strings.Repeat("f", 64)),
				request(ctx, http.MethodGet, "/creations/"+managedTestRequestID+"/", record.ReceiptID),
				request(ctx, http.MethodPost, api+"/retry", record.ReceiptID),
			} {
				if rejected.Code != http.StatusNotFound {
					t.Fatalf("CLI request escaped managed receipt status: %d", rejected.Code)
				}
			}
			// Give the synthetic status read the worker's existing running
			// witness, without relying on the fixture's owner refusal timing.
			s.operationWG.Wait()
			s.operationMu.Lock()
			s.preparationWork[managedTestRequestID] = preparationWork{attempt: record.Attempt, dispatched: true}
			s.operationMu.Unlock()
			poll := request(ctx, http.MethodGet, api, record.ReceiptID)
			var status preparationStatus
			if poll.Code != http.StatusOK || json.Unmarshal(poll.Body.Bytes(), &status) != nil ||
				status.Backend != snajpagentNewBackend || status.ReceiptID != record.ReceiptID || status.Attempt != record.Attempt {
				t.Fatalf("exact managed status = %d", poll.Code)
			}
			permit.Store(false)
			if got := request(ctx, http.MethodGet, api, record.ReceiptID); got.Code != http.StatusNotFound {
				t.Fatalf("withdrawn peer status = %d", got.Code)
			}
		})
	}
}
