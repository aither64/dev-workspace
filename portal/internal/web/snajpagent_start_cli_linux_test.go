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
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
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

func TestManagedNewCLIConfirmsLostHandoff(t *testing.T) {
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
	var permit, withdrawOnSync atomic.Bool
	permit.Store(true)
	s.preparationSync = func(path string) error {
		err := syncPreparationDirectory(path)
		if withdrawOnSync.Load() && path == s.creationDirectory() {
			permit.Store(false)
		}
		return err
	}
	verify := func(ctx context.Context) error {
		if !permit.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	ctx := WithManagedNewCLI(t.Context(), app, verify)
	locked, resume := make(chan struct{}), make(chan struct{})
	runtime := &s.config.snajpagentWebNew.runtime
	open := runtime.openProvisionedDelivery
	var opens atomic.Int32
	runtime.openProvisionedDelivery = func(ctx context.Context, gate inputdelivery.Gate) (snajpagentDeliveryStore, error) {
		if opens.Add(1) == 2 {
			close(locked)
			select {
			case <-resume:
			case <-ctx.Done():
				return snajpagentDeliveryStore{}, ctx.Err()
			}
		}
		return open(ctx, gate)
	}
	f.file(t, "hold-2")
	defer f.release(t, 2)
	// Drop the first response and hold the original worker before effects.
	if got := f.request(ctx); got.Code != http.StatusAccepted {
		t.Fatalf("initial handoff = %d", got.Code)
	}
	record, err := s.readManagedPreparation(managedTestRequestID)
	if err != nil || record.State != "handed_off" {
		t.Fatalf("original handoff: %v", err)
	}
	const api = "/api/session-creations/" + managedTestRequestID
	poll := func(receipt string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, s.config.BaseURL+api, nil).WithContext(ctx)
		req.Header.Set("Origin", s.config.BaseURL)
		if receipt != "" {
			req.Header.Set("X-Workspace-Preparation-Receipt", receipt)
		}
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, req)
		return response
	}
	if got := poll(""); got.Code != http.StatusNotFound {
		t.Fatalf("receiptless status = %d", got.Code)
	}
	confirm := func(t *testing.T) {
		assertPreparationUnconfirmed(t, f.request(t.Context()), record.RequestID)
		response := f.request(ctx)
		var accepted preparationStatus
		if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &accepted) != nil ||
			accepted.RequestID != record.RequestID || accepted.ReceiptID != record.ReceiptID || accepted.Attempt != record.Attempt ||
			accepted.Backend != snajpagentNewBackend || accepted.State != "running" || accepted.URL != "/creations/"+record.RequestID+"/" ||
			accepted.Slug != "" || accepted.CanonicalURL != "" || strings.Contains(response.Body.String(), record.Snapshot.Input.RawPrompt) {
			t.Errorf("identical CLI confirmation = %d, want original handoff", response.Code)
		} else if got := poll(accepted.ReceiptID); got.Code != http.StatusOK {
			t.Errorf("receipt-bound status = %d", got.Code)
		}
	}
	t.Run("worker holds destination", func(t *testing.T) {
		defer close(resume)
		awaitPairedNewSplit(t, locked)
		confirm(t)
	})
	f.entered(t, 2)
	t.Run("worker discovers models", confirm)
	reject := func(name string, got *httptest.ResponseRecorder) {
		t.Helper()
		if got.Code == http.StatusAccepted || strings.Contains(got.Body.String(), record.ReceiptID) ||
			strings.Contains(got.Body.String(), record.Snapshot.Input.RawPrompt) {
			t.Errorf("%s disclosed the original request: status=%d", name, got.Code)
		}
	}
	for _, change := range []struct{ field, value string }{
		{"goal", "different fixture input"}, {"name", "other-destination"}, {"sensitive", "true"},
	} {
		old := f.form[change.field]
		f.form.Set(change.field, change.value)
		reject(change.field, f.request(ctx))
		if old == nil {
			f.form.Del(change.field)
		} else {
			f.form[change.field] = old
		}
	}
	const crossedID = "00000000-0000-4000-8000-000000000057"
	f.form.Set("clientRequestId", crossedID)
	reject("crossed UUID", f.request(ctx))
	f.form.Set("clientRequestId", record.RequestID)
	if _, err := s.readManagedPreparation(crossedID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("crossed UUID left a reservation: %v", err)
	}
	path := s.creationPath(record.Slug)
	if err := os.Rename(path, path+".hold"); err != nil {
		t.Fatal(err)
	}
	reject("missing original receipt", f.request(ctx))
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("confirmation recreated the receipt: %v", err)
	}
	if err := os.Rename(path+".hold", path); err != nil {
		t.Fatal(err)
	}
	reject("wrong package", f.request(WithManagedNewCLI(t.Context(), s.config.PackageRoot, verify)))
	permit.Store(false)
	reject("withdrawn peer", f.request(ctx))
	permit.Store(true)
	withdrawOnSync.Store(true)
	reject("peer withdrawn during confirmation", f.request(ctx))
	if permit.Load() {
		t.Error("confirmation did not reach the durable receipt check")
	}
	withdrawOnSync.Store(false)
	permit.Store(true)
	f.read.Store(false)
	reject("withdrawn read authority", f.request(ctx))
	if current, err := s.readManagedPreparation(record.RequestID); err != nil || preparationDigest(current) != preparationDigest(record) {
		t.Errorf("confirmation changed the saved handoff: %v", err)
	}
	if f.calls(t) != 2 || f.opens.Load() != 2 || f.roots.Load() != 0 || f.owners.Load() != 0 {
		t.Errorf("confirmation repeated work: discovery=%d stores=%d roots=%d owners=%d", f.calls(t), f.opens.Load(), f.roots.Load(), f.owners.Load())
	}
}
