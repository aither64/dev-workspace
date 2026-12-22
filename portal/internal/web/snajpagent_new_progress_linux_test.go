//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func TestManagedNewProgressUsesRetainedSelectionMode(t *testing.T) {
	for _, tc := range []struct {
		name       string
		selectable bool
	}{
		{name: "selectable menu withdrawn", selectable: true},
		{name: "fixed original with menu enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, input, runtime := managedNewFixture(t)
			ctx := t.Context()
			services, provider, _ := installedWorkerFixture(t, s, snajpagentNewRequest{
				HostProvider: input.Provider, Profile: providerconfig.Gateway, Model: input.Model.Value, Effort: input.Effort.Value,
			})
			menu := testSnajpagentSelectionMenu()
			menu.Initial = provider.Primary
			gateway := &menu.Profiles[0]
			gateway.HostProvider, gateway.BaseURL, gateway.KeyFile = input.Provider, provider.GatewayBaseURL, provider.GatewayKeyFile
			gateway.EndpointSHA256 = planDigest(gateway.BaseURL)
			gateway.Models = []providerconfig.LaunchModel{{ID: input.Model.Value, Efforts: []string{input.Effort.Value}}}
			services.GatewayTurns, services.ManagedSessionV1 = GatewayTurnsWrite, true
			services.CheckProviderMenu = func(context.Context) error { return nil }
			if tc.selectable {
				services.SelectionMenu = &menu
			}
			s.config.SnajpagentNew = services
			runtime.HostStateRoot, runtime.installedWeb = services.HostStateRoot, true
			record := seedManagedNewProgressReceipt(t, s, input, runtime, provider, nil)
			receipt := record.managedReceipt()
			execution := runtime
			execution.SelectionMenu = services.SelectionMenu
			spec := newSnajpagentLaunchSpec(receipt, execution)
			peer := &managedNewProgressPeer{snajpagentCompositionPeer: newSnajpagentCompositionPeer()}
			if err := os.MkdirAll(spec.Worker.WorkingDirectory, 0700); err != nil {
				t.Fatal(err)
			}
			fixture := pairedNewFixture{server: s, receipt: receipt, spec: spec, peer: peer.snajpagentCompositionPeer}
			fixture.prepareTracking(t)
			if err := os.MkdirAll(filepath.Dir(spec.PackageRoot), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(spec.Descriptor.AppStorePath, spec.PackageRoot); err != nil {
				t.Fatal(err)
			}
			launch := func() (sessionlaunch.Progress, error) {
				return s.withSnajpagentCreationController(ctx, receipt, spec, peer, peer,
					func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
						return controller.Continue(ctx, spec)
					})
			}
			if progress, err := launch(); progress.Phase != sessionlaunch.WorkerIssued || !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("fixture worker checkpoint = %s, %v", progress.Phase, err)
			}

			// Use the runtime supplied by the mounted status route. Passive reads
			// have no model discovery, enrollment sampling, or write policy.
			s.config.snajpagentWebNew = &snajpagentWebNew{runtime: runtime, gateway: input.Provider}
			services.readProviderCatalog = func() (codexproviders.Catalog, error) {
				t.Error("passive status read the provider catalog")
				return codexproviders.Catalog{}, sessionlaunch.ErrHeld
			}
			services.CheckProviderMenu = func(context.Context) error {
				t.Error("passive status checked a current launch menu")
				return sessionlaunch.ErrHeld
			}
			services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
				t.Error("passive status sampled enrollment")
				return EnrollmentUnknown, sessionlaunch.ErrHeld
			}
			checkStatus := func(phase sessionlaunch.Phase, retry bool) {
				t.Helper()
				transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				lock, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, record.Slug)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				runtime := s.snajpagentWebRuntime()
				status, err := s.inspectManagedNewLocked(ctx, transition, record.RequestID, record.ReceiptID, runtime)
				if err != nil {
					t.Fatal(err)
				}
				status, err = s.managedPreparationStatus(ctx, transition, record, status, runtime)
				if err != nil || status.State != "paused" || status.Detail != string(phase) ||
					status.ReceiptID != record.ReceiptID || status.CanRetry == nil || *status.CanRetry != retry {
					t.Fatalf("%s status = %+v, %v", phase, status, err)
				}
			}
			checkStatus(sessionlaunch.WorkerIssued, false)
			peer.ready = true
			progress, err := launch()
			if err != nil || progress.Phase != sessionlaunch.LeadProved || progress.Binding.Revision != 2 {
				t.Fatalf("fixture original r2 = %s, %v", progress.Phase, err)
			}
			services.GatewayTurns = GatewayTurnsRead
			services.SelectionMenu = nil
			if !tc.selectable {
				services.SelectionMenu = &menu
			}
			checkStatus(sessionlaunch.LeadProved, false)

			ref := snajpagentRetainedInitialInputRef(progress, receipt)
			initial := receipt.Request.InitialInput
			data, err := json.Marshal(snajpagentInitialInputIssuance{
				Schema: 1, ReceiptID: receipt.ReceiptID, Owner: ref.Owner, Wire: record.Snapshot.Goal,
				Observation: snajpagentInitialInputObservation{Target: snajpagentInitialInputTarget(ref), BrowserID: initial.BrowserID,
					OperationID: initial.OperationID, PayloadDigest: initial.PayloadDigest, WireSHA256: initial.WireSHA256},
			})
			if err != nil {
				t.Fatal(err)
			}
			path := s.snajpagentInitialInputPath(receipt)
			if err := publishSnajpagentPrivateFileWithSync(path, data, s.syncPreparationDirectory); err != nil {
				t.Fatal(err)
			}
			checkStatus(sessionlaunch.LeadProved, true)
			assertManagedNewFile(t, path, data)
			if peer.started != 1 || peer.workersStarted != 1 || peer.inspected != 1 {
				t.Fatalf("passive status contacted workers: host=%d start=%d inspect=%d", peer.started, peer.workersStarted, peer.inspected)
			}

			base := userstate.WorkspaceDirectory(s.config.UserStateRoot, "snajpagent", s.config.Workspace)
			continuation := filepath.Join(base, "creation", record.Slug+".json")
			original, err := os.ReadFile(continuation)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range []string{progress.Worker.Digest, receipt.ReceiptID} {
				crossed := bytes.Replace(original, []byte(value), []byte(planDigest("crossed "+value)), 1)
				if bytes.Equal(original, crossed) {
					t.Fatal("fixture did not contain the claimed identity")
				}
				if err := os.WriteFile(continuation, crossed, 0600); err != nil {
					t.Fatal(err)
				}
				if status, err := s.inspectManagedNew(ctx, record.RequestID, record.ReceiptID, s.snajpagentWebRuntime()); !errors.Is(err, sessionlaunch.ErrConflict) || status.State != "paused" {
					t.Fatalf("crossed retained evidence: %s, %v", status.State, err)
				}
			}
			if err := os.WriteFile(continuation, original, 0600); err != nil {
				t.Fatal(err)
			}
			progress, err = s.publishSnajpagentCreationReady(ctx, receipt, spec, peer, peer,
				func(_ context.Context, ref sessionlaunch.InitialInputRef) (snajpagentObservedInput, error) {
					return compositionInputObservation(ref, initial), nil
				})
			if err != nil || progress.Phase != sessionlaunch.Ready {
				t.Fatalf("fixture original r3 = %s, %v", progress.Phase, err)
			}
			checkStatus("", true)
			_, err = s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, peer, peer,
				func(ctx context.Context, _ *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
					return sessionlaunch.Progress{}, s.writeSnajpagentTracking(ctx, receipt, "ready", locks)
				})
			if err != nil {
				t.Fatal(err)
			}
			if status, err := s.inspectManagedNew(ctx, record.RequestID, record.ReceiptID, s.snajpagentWebRuntime()); err != nil || status.State != "ready" {
				t.Fatalf("tracked original r3 = %s, %v", status.State, err)
			}
			if err := os.Rename(path, path+".held"); err != nil {
				t.Fatal(err)
			}
			if status, err := s.inspectManagedNew(ctx, record.RequestID, record.ReceiptID, s.snajpagentWebRuntime()); !errors.Is(err, sessionlaunch.ErrHeld) || status.State != "paused" {
				t.Fatalf("r3 without original issuance = %s, %v", status.State, err)
			}
		})
	}
}

func TestManagedCreationDocumentDuringContention(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	preset := managedFullTeamFixture(2)
	team, err := freezeSnajpagentNewTeam(preset, nil)
	if err != nil {
		t.Fatal(err)
	}
	input.Team, input.Catalog = preparationValue{true, preset.ID}, preparationValue{true, preset.CatalogDigest}
	input.Model, input.Effort = preparationValue{true, preset.LeadModel}, preparationValue{true, preset.LeadEffort}
	services, provider, _ := installedWorkerFixture(t, s, snajpagentNewRequest{
		HostProvider: input.Provider, Profile: providerconfig.Gateway, Model: input.Model.Value, Effort: input.Effort.Value,
	})
	services.GatewayTurns, services.ManagedSessionV1 = GatewayTurnsRead, true
	services.CheckTeam = func(ctx context.Context) error { return ctx.Err() }
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	s.config.SnajpagentNew = services
	runtime.HostStateRoot = services.HostStateRoot
	s.config.snajpagentWebNew = &snajpagentWebNew{runtime: runtime, gateway: input.Provider}
	s.snajpagentHistory = &snajpagentHistoryRuntime{services: SnajpagentHistoryServices{protected: &snajpagentProtectedHistoryServices{
		checkPair: func(ctx context.Context) error { return ctx.Err() },
	}}}
	record := seedManagedNewProgressReceipt(t, s, input, runtime, provider, team)

	page := "/creations/" + record.RequestID + "/"
	api := "/api/session-creations/" + record.RequestID
	handler := s.Handler()
	get := func(ctx context.Context, path, receipt string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, s.config.BaseURL+path, nil).WithContext(ctx)
		if receipt != "" {
			req.Header.Set("X-Workspace-Preparation-Receipt", receipt)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	checkBusy := func(t *testing.T) {
		t.Helper()
		res := get(t.Context(), page, "")
		if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
			res.Header().Get("Location") != "" ||
			!bytes.Contains(res.Body.Bytes(), []byte(`data-receipt-id="`+record.ReceiptID+`"`)) ||
			!bytes.Contains(res.Body.Bytes(), []byte(`id="creation-retry" type="button" hidden`)) ||
			bytes.Contains(res.Body.Bytes(), []byte(record.Slug)) ||
			bytes.Contains(res.Body.Bytes(), []byte("testing a private initial request")) {
			t.Fatalf("creation document = %d %q: %s", res.Code, res.Header().Get("Content-Type"), res.Body)
		}

		res = get(t.Context(), api, record.ReceiptID)
		var failure map[string]string
		if err := json.Unmarshal(res.Body.Bytes(), &failure); err != nil ||
			res.Code != http.StatusServiceUnavailable || failure["requestId"] != record.RequestID ||
			failure["code"] != "preparation_status_busy" || len(failure) != 3 {
			t.Fatalf("bound API = %d %s, %v", res.Code, res.Body, err)
		}
		res = get(t.Context(), api, planDigest("wrong receipt"))
		if res.Code != http.StatusNotFound || bytes.Contains(res.Body.Bytes(), []byte(record.ReceiptID)) {
			t.Fatalf("wrong receipt = %d %s", res.Code, res.Body)
		}
	}

	checkRefusal := func(t *testing.T) {
		t.Helper()
		res := get(t.Context(), page, "")
		if res.Code != http.StatusServiceUnavailable ||
			res.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
			res.Body.String() != "The portal couldn’t load the session status. Reload this page to check again.\n" {
			t.Fatalf("creation refusal = %d %q: %s", res.Code, res.Header().Get("Content-Type"), res.Body)
		}
	}
	t.Run("missing runtime lock", checkRefusal)
	t.Run("destination busy", func(t *testing.T) {
		lock, err := session.LockRuntimeExclusive(s.config.AuthorityDir, record.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		checkBusy(t)
	})
	t.Run("local worker with operation mutex busy", func(t *testing.T) {
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		s.preparationWork[record.RequestID] = preparationWork{attempt: record.Attempt, dispatched: true}
		defer delete(s.preparationWork, record.RequestID)
		checkBusy(t)

		t.Run("missing saved receipt", func(t *testing.T) {
			path := s.creationPath(record.Slug)
			if err := os.Rename(path, path+".held"); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Rename(path+".held", path); err != nil {
					t.Error(err)
				}
			}()
			checkRefusal(t)
			res := get(t.Context(), api, record.ReceiptID)
			var failure map[string]string
			if err := json.Unmarshal(res.Body.Bytes(), &failure); err != nil ||
				res.Code != http.StatusServiceUnavailable || failure["code"] != "preparation_persistence_unconfirmed" {
				t.Fatalf("unproved API = %d %s, %v", res.Code, res.Body, err)
			}
		})
		for _, test := range []struct {
			name        string
			cancel, api bool
		}{
			{name: "late authority loss"},
			{name: "caller canceled before final proof", cancel: true},
			{name: "API late authority loss", api: true},
			{name: "API caller canceled before final proof", cancel: true, api: true},
		} {
			t.Run(test.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				check := s.config.CheckWorkspaceRegistration
				defer func() { s.config.CheckWorkspaceRegistration = check }()
				calls := 0
				s.config.CheckWorkspaceRegistration = func(ctx context.Context, name, workspace string) error {
					calls++
					if calls == 1 {
						return check(ctx, name, workspace)
					}
					if test.cancel {
						cancel()
						return ctx.Err()
					}
					return sessionlaunch.ErrHeld
				}
				path, receipt := page, ""
				if test.api {
					path, receipt = api, record.ReceiptID
				}
				res := get(ctx, path, receipt)
				if calls != 2 || res.Code != http.StatusNotFound ||
					bytes.Contains(res.Body.Bytes(), []byte(record.ReceiptID)) {
					t.Fatalf("final proof = %d checks, %d %s", calls, res.Code, res.Body)
				}
			})
		}
	})
	res := get(t.Context(), api, record.ReceiptID)
	var status preparationStatus
	if err := json.Unmarshal(res.Body.Bytes(), &status); err != nil || res.Code != http.StatusOK ||
		status.ReceiptID != record.ReceiptID || status.State != "paused" {
		t.Fatalf("status after release = %d %s, %v", res.Code, res.Body, err)
	}
}

func TestManagedNewStatusUsesTeamBudgetOnlyAfterTrackedFullHandoff(t *testing.T) {
	for _, test := range []struct {
		name, state                             string
		full, tracked, page, badReceipt, cancel bool
	}{
		{name: "settled Full API", state: "paused", full: true, tracked: true},
		{name: "settled Full page", state: "paused", full: true, tracked: true, page: true},
		{name: "Full before ready tracking", state: "paused", full: true},
		{name: "running Full", state: "running", full: true, tracked: true},
		{name: "solo with ready tracking", state: "paused", tracked: true},
		{name: "wrong receipt header", full: true, tracked: true, badReceipt: true},
		{name: "caller cancels settled proof", full: true, tracked: true, cancel: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, input, runtime := managedNewFixture(t)
			var team *snajpagentNewTeam
			if test.full {
				preset := managedFullTeamFixture(2)
				var err error
				team, err = freezeSnajpagentNewTeam(preset, nil)
				if err != nil {
					t.Fatal(err)
				}
				input.Team, input.Catalog = preparationValue{true, preset.ID}, preparationValue{true, preset.CatalogDigest}
				input.Model, input.Effort = preparationValue{true, preset.LeadModel}, preparationValue{true, preset.LeadEffort}
			}
			services, provider, _ := installedWorkerFixture(t, s, snajpagentNewRequest{
				HostProvider: input.Provider, Profile: providerconfig.Gateway, Model: input.Model.Value, Effort: input.Effort.Value,
			})
			services.GatewayTurns, services.ManagedSessionV1 = GatewayTurnsRead, true
			services.CheckTeam = func(ctx context.Context) error { return ctx.Err() }
			s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
			s.config.SnajpagentNew = services
			runtime.HostStateRoot = services.HostStateRoot
			s.config.snajpagentWebNew = &snajpagentWebNew{runtime: runtime, gateway: input.Provider}
			record := seedManagedNewProgressReceipt(t, s, input, runtime, provider, team)

			lock, err := session.LockRuntimeExclusive(s.config.AuthorityDir, record.Slug)
			if err != nil {
				t.Fatal(err)
			}
			if err := lock.Close(); err != nil {
				t.Fatal(err)
			}
			if test.tracked {
				dir := filepath.Join(record.Workspace, "work", record.Slug)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				receipt := record.managedReceipt()
				manifest := fmt.Sprintf("schema: 8\nslug: %s\nbackend:\n  kind: snajpagent\n  contract: 1\n  session_incarnation: %s\ncreation:\n  state: ready\n  goal_sha256: %s\n  initial_goal_sent: true\nrepositories: []\n",
					record.Slug, receipt.Snajpagent.SessionIncarnation, planDigest(receipt.Request.InitialInput.Text))
				for name, content := range map[string]string{
					session.ManifestName: manifest, "plan.md": "# Fixture\n", "state.md": "---\nlifecycle: active\n---\n# Fixture\n",
				} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
						t.Fatal(err)
					}
				}
				if summary, err := session.FindSnajpagentTracking(record.Workspace, record.Slug); err != nil || !matchesSnajpagentTracking(summary, receipt, "ready") {
					t.Fatalf("fixture ready tracking: %v, %v", summary, err)
				}
			}
			if test.state == "running" {
				s.preparationWork[record.RequestID] = preparationWork{dispatched: true}
			}

			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			route := "/api/sessions/preparations/"
			if test.page {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
				route = "/creations/"
			}
			s.snajpagentHistory = &snajpagentHistoryRuntime{services: SnajpagentHistoryServices{protected: &snajpagentProtectedHistoryServices{
				checkPair: func(ctx context.Context) error { return ctx.Err() },
			}}}
			var checks []time.Time
			s.config.CheckWorkspaceRegistration = func(proof context.Context, _, _ string) error {
				deadline, _ := proof.Deadline()
				checks = append(checks, deadline)
				if test.cancel && len(checks) == 2 {
					stop()
				}
				return proof.Err()
			}
			req := httptest.NewRequest(http.MethodGet, s.config.BaseURL+route+record.RequestID, nil).WithContext(ctx)
			if !test.page && !test.badReceipt {
				req.Header.Set("X-Workspace-Preparation-Receipt", record.ReceiptID)
			}
			start := time.Now()
			snapshot, handled, err := s.confirmManagedPreparationStatus(req, record.RequestID, test.page)
			if snapshot.release != nil {
				defer snapshot.release()
			}
			if !handled || len(checks) == 0 || !checks[0].After(start) || checks[0].After(start.Add(time.Second)) {
				t.Fatalf("cheap admission = handled %v, deadlines %v, error %v", handled, checks, err)
			}
			if test.cancel || test.badReceipt {
				wantChecks := 1
				var wantErr error
				if test.cancel {
					wantChecks, wantErr = 2, errPreparationPersistenceUnconfirmed
				}
				if !errors.Is(err, wantErr) || snapshot.managed != nil || len(checks) != wantChecks {
					t.Fatalf("held poll = %v, deadlines %v, error %v", snapshot.managed, checks, err)
				}
				return
			}
			wantChecks := 3 // Admission, status and final authority.
			if test.state == "running" {
				wantChecks = 2
			}
			if err != nil || snapshot.managed == nil || snapshot.managed.State != test.state || len(checks) != wantChecks {
				t.Fatalf("poll projection = %v, deadlines %v, error %v", snapshot.managed, checks, err)
			}
			want := checks[0]
			if test.full && test.tracked && test.state != "running" {
				want = checks[1]
				if snapshot.managed.Detail != "room-startup" || !want.After(checks[0]) {
					t.Fatalf("settled Full proof still uses cheap admission deadline: %v", checks)
				}
				if test.page {
					deadline, _ := ctx.Deadline()
					if !want.Equal(deadline) {
						t.Fatalf("caller deadline %v was replaced by %v", deadline, want)
					}
				} else if want.Before(start.Add(snajpagentTeamReadTimeout)) || want.After(time.Now().Add(snajpagentTeamReadTimeout)) {
					t.Fatalf("settled Full proof does not use the bounded Team read interval: %v", want.Sub(start))
				}
			}
			for _, deadline := range checks[1:] {
				if !deadline.Equal(want) {
					t.Fatalf("scope and final authority have different deadlines: %v", checks)
				}
			}
		})
	}
}

func TestManagedFullRoomRetryVeto(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	ctx := t.Context()
	preset := managedFullTeamFixture(2)
	team, err := freezeSnajpagentNewTeam(preset, nil)
	if err != nil {
		t.Fatal(err)
	}
	input.Team, input.Catalog = preparationValue{true, preset.ID}, preparationValue{true, preset.CatalogDigest}
	input.Model, input.Effort = preparationValue{true, preset.LeadModel}, preparationValue{true, preset.LeadEffort}
	services, provider, _ := installedWorkerFixture(t, s, snajpagentNewRequest{
		HostProvider: input.Provider, Profile: providerconfig.Gateway, Model: input.Model.Value, Effort: input.Effort.Value,
	})
	services.GatewayTurns, services.ManagedSessionV1 = GatewayTurnsWrite, true
	check := func(ctx context.Context) error { return ctx.Err() }
	services.CheckTeam, services.CheckOperator, services.CheckNativeTeam = check, check, check
	s.config.SnajpagentNew = services
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	runtime.HostStateRoot, runtime.nativeTeamNew = services.HostStateRoot, true
	runtime.openProvisionedDelivery = func(context.Context, inputdelivery.Gate) (snajpagentDeliveryStore, error) {
		t.Fatal("retry admission opened the worker delivery store")
		return snajpagentDeliveryStore{}, sessionlaunch.ErrHeld
	}
	s.config.snajpagentWebNew = &snajpagentWebNew{runtime: runtime, gateway: input.Provider}
	s.snajpagentHistory = &snajpagentHistoryRuntime{services: SnajpagentHistoryServices{
		HostStateRoot: services.HostStateRoot,
		protected:     &snajpagentProtectedHistoryServices{checkPair: check},
	}}
	record := seedManagedNewProgressReceipt(t, s, input, runtime, provider, team)
	receipt := record.managedReceipt()
	dir := filepath.Join(record.Workspace, "work", record.Slug)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("schema: 8\nslug: %s\nbackend:\n  kind: snajpagent\n  contract: 1\n  session_incarnation: %s\ncreation:\n  state: ready\n  goal_sha256: %s\n  initial_goal_sent: true\nrepositories: []\n",
		record.Slug, receipt.Snajpagent.SessionIncarnation, planDigest(receipt.Request.InitialInput.Text))
	for name, content := range map[string]string{
		session.ManifestName: manifest, "plan.md": "# Fixture\n", "state.md": "---\nlifecycle: active\n---\n# Fixture\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	roster := fullRoomRetryRoster(receipt, runtime.AppStorePath)
	rosterDir := userstate.WorkspaceDirectory(s.config.UserStateRoot, "codex-teams", record.Workspace)
	if err := os.MkdirAll(rosterDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, record.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := session.LockRuntimeExclusive(s.config.AuthorityDir, record.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for _, tc := range []struct {
		name   string
		change func(*teamruntime.SnajpagentRoster)
		hold   bool
	}{
		{name: "closing", change: func(r *teamruntime.SnajpagentRoster) { r.RoomIRC.State = "closing" }, hold: true},
		{name: "enabled"},
		{name: "closing with different receipt", change: func(r *teamruntime.SnajpagentRoster) {
			r.RoomIRC.State, r.RootCreationID = "closing", planDigest("other receipt")
		}},
		{name: "closing with different incarnation", change: func(r *teamruntime.SnajpagentRoster) {
			r.RoomIRC.State, r.SessionIncarnation = "closing", planDigest("other incarnation")
		}},
		{name: "room not published", change: func(r *teamruntime.SnajpagentRoster) { r.RoomIRC = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := roster
			room := *roster.RoomIRC
			current.RoomIRC = &room
			if tc.change != nil {
				tc.change(&current)
			}
			data, err := json.Marshal(current)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(rosterDir, record.Slug+".json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.LoadSnajpagent(record.Slug); err != nil {
				t.Fatalf("invalid fixture roster: %v", err)
			}
			runtime := s.snajpagentWebRuntime()
			status, err := s.inspectManagedNewLocked(ctx, transition, record.RequestID, record.ReceiptID, runtime)
			if err != nil {
				t.Fatal(err)
			}
			status, err = s.managedPreparationStatus(ctx, transition, record, status, runtime)
			if err != nil || status.State != "paused" || status.Detail != "room-startup" {
				t.Fatalf("room startup status = %s/%s, %v", status.State, status.Detail, err)
			}
			if status.CanRetry == nil || *status.CanRetry == tc.hold {
				t.Errorf("canRetry = %v, want %t", status.CanRetry != nil && *status.CanRetry, !tc.hold)
			}
			accepted := 0
			options := managedNewHandoffOptions{
				checkRead: func(ctx context.Context, _ *os.File) error { return ctx.Err() },
				retryID:   record.ReceiptID,
				accept: func(sessionPreparation, *snajpagentProvisionGrant) error {
					accepted++
					return nil
				},
			}
			_, _, err = s.handoffManagedNewLocked(ctx, transition, record.RequestID, input, runtime, options)
			if tc.hold {
				if !errors.Is(err, sessionlaunch.ErrConflict) || accepted != 0 {
					t.Errorf("closing Retry = %v, accepted %d times", err, accepted)
				}
			} else if err != nil || accepted != 1 {
				t.Errorf("eligible Retry = %v, accepted %d times", err, accepted)
			}
			options.confirm, options.retryID = true, ""
			options.accept = nil
			if _, _, err := s.handoffManagedNewLocked(ctx, transition, record.RequestID, input, runtime, options); err != nil {
				t.Errorf("original confirmation held: %v", err)
			}
		})
	}
}

func fullRoomRetryRoster(receipt snajpagentCreationReceipt, packageRoot string) teamruntime.SnajpagentRoster {
	binding := session.BackendBinding{
		Backend: snajpagentNewBackend, BackendContract: 1, Workspace: receipt.Workspace, Slug: receipt.Request.Slug,
		CreationReceiptID: receipt.ReceiptID, SessionIncarnation: receipt.Snajpagent.SessionIncarnation,
		Conversations: []session.BackendConversation{{Incarnation: receipt.Snajpagent.LeadIncarnation}},
	}
	roster := teamruntime.NewSnajpagentRoster(binding)
	team := receipt.Request.Team
	roster.Revision = 2 * uint64(len(team.Preset.Members))
	roster.RoomIRC = &teamruntime.SnajpagentIRCRoom{
		State: "enabled", RosterRevision: roster.Revision, Endpoint: snajpagentTeamIRCEndpoint(roster),
		Generation: planDigest("room")[:32], SupervisorSHA256: planDigest("supervisor"),
		Owners: []teamruntime.SnajpagentIRCRoomOwner{{Address: "lead", WorkerSHA256: planDigest("lead worker"),
			Session: planDigest("lead session")[:32], Instance: planDigest("lead instance")[:32]}},
	}
	indices := make(map[string]uint64)
	for i, selection := range team.Preset.Members {
		prior := 2 * uint64(i)
		contextSHA := planDigest(selection.Address + " context")
		ready := &teamruntime.SnajpagentRosterReady{
			RosterRevision: prior + 2, BindingRevision: prior + 5,
			SessionID: planDigest(selection.Address + " session")[:32], InstanceID: planDigest(selection.Address + " instance")[:32],
			Startup: &sessionview.StartupAnchor{Sequence: 1, End: 200, SHA256: planDigest(selection.Address + " cut"), ContextSHA256: contextSHA},
		}
		roster.Members = append(roster.Members, teamruntime.SnajpagentRosterMember{
			Selection: selection, Index: indices[selection.Role], AddID: team.AddIDs[i], AddedAt: time.Unix(1, 0).UTC(),
			Incarnation: planDigest(selection.Address + " incarnation"), PriorRosterRevision: prior, PriorBindingRevision: prior + 3,
			GrantDigest: planDigest(selection.Address + " grant"), CatalogDigest: team.Preset.CatalogDigest, PackageRoot: packageRoot,
			ExecutionAccess: "full_access", HostContextSHA256: contextSHA, ConfigDigest: planDigest(selection.Address + " config"), Ready: ready,
		})
		indices[selection.Role]++
		roster.RoomIRC.Owners = append(roster.RoomIRC.Owners, teamruntime.SnajpagentIRCRoomOwner{
			Address: selection.Address, WorkerSHA256: planDigest(selection.Address + " worker"), Session: ready.SessionID, Instance: ready.InstanceID,
		})
	}
	return roster
}

func seedManagedNewProgressReceipt(t *testing.T, s *Server, input preparationInput, runtime snajpagentNewRuntime, provider providerconfig.Config, team *snajpagentNewTeam) sessionPreparation {
	t.Helper()
	slug, err := creationDestination(input.CustomName, input.Date)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, slug, s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	wire, _ := managedNewInput(input)
	schema := managedNewInputVersion(input)
	record := sessionPreparation{
		Schema: schema, InputVersion: schema,
		Workspace: s.config.Workspace, RequestID: managedTestRequestID, Attempt: 1,
		State: "handed_off", Phase: "initializing", StartedAt: now, UpdatedAt: now,
		Base: input.CustomName, NamingOutcome: "custom", Slug: slug, Epoch: epoch,
		InputDigest: versionedPreparationDigest(input, schema), Snapshot: &preparationSnapshot{Input: input, Goal: wire, ManagedTeam: team},
		Managed: &managedNewReservation{WorkspaceName: s.config.WorkspaceName, Package: runtime.AppStorePath, HostStateRoot: runtime.HostStateRoot},
	}
	if _, err := s.freezeManagedPreparation(t.Context(), &record, provider); err != nil {
		t.Fatal(err)
	}
	if err := s.publishManagedPreparation(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	return record
}

type managedNewProgressPeer struct {
	*snajpagentCompositionPeer
	ready     bool
	inspected int
}

func (p *managedNewProgressPeer) ExchangeWorker(ctx context.Context, host hostcontroller.HostObservation, ready supervisor.Observation, uid uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error) {
	if op == supervisor.WorkerWireInspect {
		p.inspected++
	}
	reply, err := p.snajpagentCompositionPeer.ExchangeWorker(ctx, host, ready, uid, op, ref)
	if !p.ready {
		reply.Outcome, reply.Receipt = supervisor.WorkerHeld, nil
	}
	return reply, err
}
