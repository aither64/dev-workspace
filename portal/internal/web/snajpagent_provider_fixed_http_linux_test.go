package web

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

type fixedProviderProjectionFixture struct {
	backend.WorkerProviderClient
	state backend.WorkerProviderState
}

func (p fixedProviderProjectionFixture) Verify(ctx context.Context, _ backend.Identity) error {
	return ctx.Err()
}

func (p fixedProviderProjectionFixture) ReadWorkerProvider(ctx context.Context, _ backend.Identity) (backend.WorkerProviderState, error) {
	return p.state, ctx.Err()
}

func TestSnajpagentFixedProviderProjectsOriginalEffortThroughHandler(t *testing.T) {
	menu := testSnajpagentSelectionMenu()
	menu.FallbackOriginalEffort = true
	menu.Fallback = &providerconfig.SubscriptionFallback{
		Model: providerconfig.Model{ID: "subscription-model"}, Daybreak: true,
	}
	installed := &SnajpagentNewServices{OriginalEffortFallbackMenu: &menu}
	receipt := snajpagentCreationReceipt{
		Request:    snajpagentNewRequest{Profile: menu.Initial.Profile, Model: menu.Initial.Model.ID, Effort: "high"},
		Snajpagent: snajpagentCreationIdentity{NativeTeamFallback: true, OriginalEffortFallback: true, FixedPrimarySelection: true, IRCControlVersion: 2},
	}
	raw := installed.providerMenu(receipt.Snajpagent).Clone()
	launch := raw.Clone()
	launch.Initial.Model.Effort = receipt.Request.Effort
	config := selectableProviderConfig(launch)
	ini, err := prepareSnajpagentLeadConfig(config, receipt.Snajpagent, &launch)
	if err != nil || !bytes.Contains(ini, []byte(`fallback_model = codex/"subscription-model"/"high"`)) {
		t.Fatalf("original worker INI did not bind the lead effort: %v", err)
	}

	turn, response := strings.Repeat("a", 32), strings.Repeat("b", 32)
	state := sessionview.State{
		Provider: string(providerconfig.Gateway), Model: menu.Initial.Model.ID, Effort: "low",
		LastCompleted: sessionview.CompletedResponseRoute{Turn: turn, Response: response, Fallback: true,
			Provider: string(providerconfig.Subscription), Model: "subscription-model", Effort: "high"},
		FallbackDaybreak: sessionview.FallbackDaybreakObservation{Turn: turn, Response: response, Status: "accepted", Program: "daybreak_blue"},
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	for _, tc := range []struct {
		name      string
		menu      providerconfig.LaunchMenu
		original  string
		fallback  string
		completed bool
	}{
		{"original-worker-effort", raw, receipt.Request.Effort, "high", true},
		{"legacy-explicit-effort", explicitFallbackProjection(raw, "low"), "high", "low", false},
		{"fixed-direct", directProviderProjection(raw), "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observations, err := snajpagentProviderObservations(t.Context(), installed, tc.menu, tc.original, state, check)
			if err != nil || observations == nil || (observations.Fallback == nil) != (tc.fallback == "") ||
				(observations.Fallback != nil && observations.Fallback.ReasoningEffort != tc.fallback) ||
				(observations.LastCompleted != nil) != tc.completed || (observations.FallbackStatus != nil) != tc.completed {
				t.Fatalf("fallback mapping failed: %v", err)
			}

			primary := snajpagentFixedProfileMenu(tc.menu).Profiles[0]
			current := tc.menu.Initial.Model
			if tc.menu.Initial.Profile == providerconfig.Gateway {
				current = providerconfig.Model{ID: state.Model, Effort: state.Effort}
			}
			projected := fixedProviderProjectionFixture{state: backend.WorkerProviderState{
				Revision: strings.Repeat("c", 64), ProviderID: primary.HostProvider,
				Model: current.ID, ReasoningEffort: current.Effort,
				Choices:      []backend.ProviderChoice{{ID: primary.HostProvider, Label: primary.Label}},
				Observations: observations,
			}}
			var logged bytes.Buffer
			handler, err := conversation.NewBackendHandler(conversation.BackendOptions{
				AllowedOrigins: []string{"https://portal.test"}, Logger: log.New(&logged, "", 0),
				Resolver: conversation.BackendResolverFunc(func(context.Context, conversation.ResolveRequest) (conversation.BackendTarget, error) {
					return conversation.BackendTarget{
						Identity:     backend.Identity{BackendID: "snajpagent", ScopeKey: "disposable", ConversationID: "fixture", Directory: "/disposable", Generation: "fixture"},
						Operations:   backend.Operations{Verify: projected, WorkerProvider: projected},
						Capabilities: conversation.Capabilities{WorkerProvider: true},
					}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			res := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "https://portal.test/codex/conversations/synthetic/worker-provider", nil)
			request.Header.Set("Origin", "https://portal.test")
			handler.ServeHTTP(res, request)
			if res.Code != http.StatusOK {
				t.Fatalf("provider read status = %d, want 200", res.Code)
			}
		})
	}
	if raw.Fallback.Model.Effort != "" || menu.Fallback.Model.Effort != "" {
		t.Fatal("projection changed the template fallback effort")
	}
	if _, err := snajpagentProviderObservations(t.Context(), installed, raw, "", state, check); err == nil {
		t.Fatal("missing original launch effort was admitted")
	}
}

func explicitFallbackProjection(menu providerconfig.LaunchMenu, effort string) providerconfig.LaunchMenu {
	menu = menu.Clone()
	menu.FallbackOriginalEffort = false
	menu.Fallback.Model.Effort = effort
	return menu
}

func directProviderProjection(menu providerconfig.LaunchMenu) providerconfig.LaunchMenu {
	menu = menu.Clone()
	menu.Profiles[0].Models = append(menu.Profiles[0].Models, providerconfig.LaunchModel{
		ID: "subscription-model", Efforts: []string{"high"},
	})
	menu.Initial = providerconfig.Selection{
		Profile: providerconfig.Subscription, Model: providerconfig.Model{ID: "subscription-model", Effort: "high"},
	}
	menu.FallbackOriginalEffort = false
	menu.Fallback = nil
	return menu
}

func TestSnajpagentFullProviderAdmissionPreservesRoomAndGoalReads(t *testing.T) {
	ctx := t.Context()
	allow := func(ctx context.Context) error { return ctx.Err() }
	peer := newSnajpagentCompositionPeer()
	pairedApp := t.TempDir()
	peer.launchAppStorePath = pairedApp
	f := newProtectedHistoryFixtureWithPeer(t, false, false, true, peer)
	f.openMounted(t, allow, allow)
	s, scope := f.server, f.audience.receipt
	menu := testSnajpagentSelectionMenu()
	s.config.SnajpagentNew = &SnajpagentNewServices{
		GatewayTurns: GatewayTurnsWrite, ManagedSessionV1: true,
		CheckOperator: allow, CheckProviderMenu: allow, CheckTeam: allow, SelectionMenu: &menu,
		PairedWriter: &SnajpagentPairedWriter{PackageRoot: pairedApp, Check: allow},
	}
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	runtime := s.snajpagentHistory
	services := runtime.services.protected
	services.gatewayTurns = GatewayTurnsWrite
	services.selectionMenu = &menu

	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	team := &archiveFixture{protectedHistoryFixture: f, lead: lead.custody}
	lead.release()
	team.retainTeam(t)
	if err := provisionSnajpagentArchiveFixture(ctx, s, 2); err != nil {
		t.Fatal(err)
	}

	landing := f.mountedRequest(t, "/"+scope.Slug+"/", "", nil)
	grant, _ := runtime.observedHistoryGrant(scope)
	if landing.Code != http.StatusOK || grant == nil {
		t.Fatalf("mounted Full landing returned %d", landing.Code)
	}
	lead, err = s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	custody := lead.custody
	original := lead.originalBinding
	providerIdentity := lead.receipt.Snajpagent
	lead.release()
	if custody.Binding.Revision <= original.Revision || len(custody.Binding.Conversations) != 2 ||
		custody.Spec.Descriptor.AppStorePath != pairedApp || original.Revision != 3 {
		t.Fatal("fixture did not reopen an expanded paired Full lead")
	}
	ref := grant.audience.handle.Conversation
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: custody.Spec.Worker.WorkingDirectory, Generation: grant.audience.handle.Generation}
	// The separate shared-handler test exercises the real provider socket and
	// receipt. Here we retain the actual Web admission while Goals reads it.
	request := &snajpagentProviderRequest{
		server: s, runtime: runtime, grant: grant, custody: custody, providerIdentity: providerIdentity,
		identity: id, operation: "worker-provider", method: http.MethodGet, ctx: ctx,
	}
	const revision = 7
	owner := sessionview.Identity{SessionID: peer.owner.SessionID, InstanceID: peer.owner.InstanceID}
	var goalDone <-chan error
	services.direct = &snajpagentDirectNative{connect: func(ctx context.Context, _, executable string, got ownerlaunch.Owner, _ string) (
		*sessionview.Client, func(context.Context) error, error,
	) {
		if got != peer.owner || executable != filepath.Join(pairedApp, "bin", "snajpagent") {
			return nil, nil, sessionlaunch.ErrHeld
		}
		directory := snajpagentGoalDirectory{owner: owner}
		goalDone = installSnajpagentGoalPeer(t, &directory, sessionview.GoalReadCapability, revision, func(w *initialInputWirePeer) error {
			read := snajpagentGoalWire(owner, "goal_read", revision)
			read["after"] = nil
			reply := snajpagentGoalWire(owner, "goal_page", revision)
			reply["status"], reply["next"], reply["goals"] = "ok", nil, []initialInputFrame{}
			return w.exchange(read, reply)
		})
		return directory.connect(ctx)
	}}
	for _, access := range []primaryselection.Access{primaryselection.ReadSelection, primaryselection.ReadModels} {
		admission, err := request.admit(ctx, id, access)
		if err != nil {
			t.Fatal(err)
		}
		if lock, err := session.LockRuntimeExclusive(s.config.AuthorityDir, scope.Slug); !errors.Is(err, unix.EWOULDBLOCK) {
			if lock != nil {
				lock.Close()
			}
			admission.Release()
			t.Fatalf("passive Settings did not keep its runtime lock: %v", err)
		}
		goalDone = nil
		goal := f.mountedRequest(t, "/codex/conversations/"+scope.Slug+"/goal?view=directory", grant.scope, nil)
		admission.Release()
		if goalDone == nil {
			t.Fatalf("mounted Goal read did not enter native observation under %s, HTTP %d", access, goal.Code)
		}
		awaitInitialInputPeer(t, goalDone)
		if goal.Code != http.StatusOK {
			t.Fatalf("mounted Goal read under %s returned %d", access, goal.Code)
		}
	}
	request.operation = "worker-provider/operation"
	lookup, err := request.admit(ctx, id, primaryselection.ReadOperation)
	if err != nil {
		t.Fatal(err)
	}
	if lock, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, scope.Slug); !errors.Is(err, unix.EWOULDBLOCK) {
		if lock != nil {
			lock.Close()
		}
		lookup.Release()
		t.Fatalf("operation recovery allowed a concurrent runtime reader: %v", err)
	}
	lookup.Release()
	request.operation = "worker-provider"
	// Independently held shared transition locks model both admitted rooms.
	// Keep them through first Change preflight and checked store close.
	for range 2 {
		_, releaseRoom, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(releaseRoom)
	}
	saving, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	request.method = http.MethodPost
	storeScope := inputdelivery.ManagedProvisionScope{WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: 2}
	store, err := inputdelivery.OpenProvisionedManaged(saving, scope.UserStateRoot, storeScope,
		func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	origin := primaryselection.Origin{Package: pairedApp, Invocation: custody.Running.InvocationRef, MainPID: custody.Running.MainPID,
		Supervisor: custody.Supervisor.WorkerHost(), Worker: custody.Worker, Owner: custody.Owner}
	guard := snajpagentDeliveryStore{managed: store, scope: storeScope}
	assertFirstClaimWaits := func() {
		t.Helper()
		// The publication guard is workspace-wide, regardless of which slug a file-backed writer holds.
		_, releaseFileClaim, err := s.lockSnajpagentWriterClaims(saving, guard, unix.LOCK_SH)
		if err != nil {
			t.Fatal(err)
		}
		defer releaseFileClaim()
		admission, err := request.admit(saving, id, primaryselection.Change)
		if err != nil {
			t.Fatal(err)
		}
		defer admission.Release()
		wait, cancelWait := context.WithTimeout(saving, 30*time.Millisecond)
		defer cancelWait()
		if err := admission.Preflight(wait, admission.Scope, origin, strings.Repeat("3", 32), store); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("provider preflight crossed a file-backed claim: %v", err)
		}
	}
	assertFirstClaimWaits()

	admission, err := request.admit(saving, id, primaryselection.Change)
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	if lock, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, scope.Slug); !errors.Is(err, unix.EWOULDBLOCK) {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("Save allowed a concurrent runtime reader: %v", err)
	}
	if err := admission.Preflight(saving, admission.Scope, origin, strings.Repeat("3", 32), store); err != nil {
		t.Fatal(err)
	}
	competing, stopWait := context.WithTimeout(saving, 30*time.Millisecond)
	defer stopWait()
	if _, release, err := s.lockSnajpagentWriterClaims(competing, guard, unix.LOCK_SH); !errors.Is(err, context.DeadlineExceeded) {
		if release != nil {
			release()
		}
		t.Fatalf("file-backed claim crossed first Save admission: %v", err)
	}
	if err := store.Close(context.WithoutCancel(ctx)); err != nil {
		t.Fatal(err)
	}
	if err := admission.Check(saving); err != nil {
		t.Fatalf("directory proof did not survive checked database close: %v", err)
	}
}
