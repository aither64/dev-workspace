//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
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
			record := seedManagedNewProgressReceipt(t, s, input, runtime, provider)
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
				status, err := s.managedPreparationStatus(ctx, transition, record)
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

func seedManagedNewProgressReceipt(t *testing.T, s *Server, input preparationInput, runtime snajpagentNewRuntime, provider providerconfig.Config) sessionPreparation {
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
	record := sessionPreparation{
		Schema: managedNewPreparationSchema, InputVersion: managedNewPreparationSchema,
		Workspace: s.config.Workspace, RequestID: managedTestRequestID, Attempt: 1,
		State: "handed_off", Phase: "initializing", StartedAt: now, UpdatedAt: now,
		Base: input.CustomName, NamingOutcome: "custom", Slug: slug, Epoch: epoch,
		InputDigest: versionedPreparationDigest(input, managedNewPreparationSchema), Snapshot: &preparationSnapshot{Input: input, Goal: wire},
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
