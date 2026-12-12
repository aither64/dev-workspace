package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestInstalledSnajpagentProviderProjection(t *testing.T) {
	auth := filepath.Join(t.TempDir(), "auth")
	key := filepath.Join(t.TempDir(), "fixture-key")
	gateway := codexproviders.Provider{ID: "test-gateway", Kind: "codex-lb", BaseURL: "http://127.0.0.1:41234/v1", TokenFile: key}
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{
		{ID: "openai", Kind: "subscription"}, gateway,
		{ID: "other-gateway", Kind: "codex-lb", BaseURL: gateway.BaseURL, TokenFile: key},
	}}
	for _, test := range []struct {
		host    string
		profile providerconfig.ProfileID
		want    error
	}{
		{"openai", providerconfig.Subscription, nil},
		{"test-gateway", providerconfig.Gateway, nil},
		{"openai", providerconfig.Gateway, sessionlaunch.ErrConflict},
		{"other-gateway", providerconfig.Gateway, sessionlaunch.ErrHeld},
		{"", providerconfig.Subscription, sessionlaunch.ErrHeld},
	} {
		request := snajpagentNewRequest{HostProvider: test.host, Profile: test.profile, Model: "fixture-model", Effort: "low"}
		config, err := projectSnajpagentProvider(catalog, gateway.ID, request)
		if !errors.Is(err, test.want) {
			t.Fatalf("project %q to %q = %v, want %v", test.host, test.profile, err, test.want)
		}
		if test.want != nil {
			continue
		}
		if config.Primary != (providerconfig.Selection{Profile: test.profile, Model: providerconfig.Model{ID: "fixture-model", Effort: "low"}}) ||
			config.GatewayBaseURL != gateway.BaseURL || config.GatewayKeyFile != key || config.Fallback != nil {
			t.Fatalf("projection = %+v", config)
		}
		ini, err := providerconfig.Prepare(config)
		if err != nil {
			t.Fatal(err)
		}
		receipt := snajpagentCreationReceipt{Request: request, Snajpagent: snajpagentCreationIdentity{ConfigDigest: planDigest(string(ini.INI))}}
		if _, err := snajpagentAcceptedProvider(config, receipt); err != nil {
			t.Fatal(err)
		}
		config.GatewayBaseURL = "http://127.0.0.1:41235/v1"
		if _, err := snajpagentAcceptedProvider(config, receipt); !errors.Is(err, sessionlaunch.ErrConflict) {
			t.Fatalf("changed effective configuration = %v", err)
		}
	}
	if _, err := projectSnajpagentProvider(catalog, "openai", snajpagentNewRequest{}); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("accepted subscription as the host gateway: %v", err)
	}
	request := snajpagentNewRequest{HostProvider: gateway.ID, Profile: providerconfig.Gateway, Model: "fixture-model", Effort: "low"}
	config, err := projectSnajpagentProvider(catalog, gateway.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	services := &SnajpagentNewServices{AuthDirectory: auth}
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("missing workspace auth = %v", err)
	}
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("missing gateway credential file = %v", err)
	}
	if err := os.WriteFile(key, []byte("offline fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
		t.Fatal("gateway-only or unsupported fallback queried enrollment")
		return EnrollmentUnknown, nil
	}
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); err != nil {
		t.Fatal(err)
	}
	config.Fallback = &providerconfig.SubscriptionFallback{}
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("fallback without approved enrollment = %v", err)
	}
	config.Fallback = nil
	config.Primary.Profile = providerconfig.Subscription
	services.CheckSubscriptionEnrollment = nil
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("subscription without approved enrollment = %v", err)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		state EnrollmentState
		err   error
	}{
		{EnrollmentValid, nil},
		{EnrollmentAbsent, nil},
		{EnrollmentExpired, nil},
		{EnrollmentRefreshDue, nil},
		{EnrollmentUnknown, nil},
		{"private-fixture-canary", nil},
		{EnrollmentValid, errors.New("private-fixture-canary")},
	} {
		calls := 0
		services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
			calls++
			return tt.state, tt.err
		}
		err := checkInstalledSnajpagentEnrollment(t.Context(), config, services)
		wantValid := tt.state == EnrollmentValid && tt.err == nil
		if calls != 1 || (err == nil) != wantValid || (err != nil && (!errors.Is(err, sessionlaunch.ErrHeld) || strings.Contains(err.Error(), "private-fixture-canary"))) {
			t.Fatalf("subscription observation: %v, %d calls", err, calls)
		}
	}
}

func TestInstalledSnajpagentEnrollmentFencesNewAndPreservesColdIssuance(t *testing.T) {
	ctx := t.Context()
	s, prepared, receipt, spec := snajpagentCompositionFixture(t)
	spec.Descriptor.AppStorePath = s.config.PackageRoot
	request := &receipt.Request
	request.HostProvider, request.Profile = "openai", providerconfig.Subscription
	snapshot := prepared.Preparation.Snapshot
	snapshot.Input.Provider = request.HostProvider
	prepared.Preparation.InputDigest = versionedPreparationDigest(snapshot.Input, prepared.Preparation.InputVersion)
	prepared.Preparation.SnapshotDigest = preparationDigest(snapshot)
	request.PreparationDigest = prepared.Preparation.SnapshotDigest
	const gateway = "fixture-gateway"
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{
		{ID: "openai", Kind: "subscription"},
		{ID: gateway, Kind: "codex-lb", BaseURL: "http://127.0.0.1:41234/v1", TokenFile: filepath.Join(t.TempDir(), "unused-gateway-key")},
	}}
	projected, err := projectSnajpagentProvider(catalog, gateway, *request)
	if err != nil {
		t.Fatal(err)
	}
	ini, err := providerconfig.Prepare(projected)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(ini.INI))
	spec.Worker.ConfigDigest = receipt.Snajpagent.ConfigDigest
	modelCmd := filepath.Join(s.config.PackageRoot, "bin", "workspace-host")
	if err := os.MkdirAll(filepath.Dir(modelCmd), 0700); err != nil {
		t.Fatal(err)
	}
	modelCalls := filepath.Join(t.TempDir(), "models-called")
	t.Setenv("SNAJPAGENT_FIXTURE_MODEL_CALLS", modelCalls)
	t.Setenv("SNAJPAGENT_FIXTURE_MODELS", fmt.Sprintf(`[{"model":%q,"supportedReasoningEfforts":[{"reasoningEffort":%q}]}]`, request.Model, request.Effort))
	if err := os.WriteFile(modelCmd, []byte(`#!/bin/sh
[ "$#" -eq 4 ] && [ "$1 $2 $3 $4" = "provider models example openai" ] || exit 2
printf 'model\n' >> "$SNAJPAGENT_FIXTURE_MODEL_CALLS"
printf '%s\n' "$SNAJPAGENT_FIXTURE_MODELS"
`), 0700); err != nil {
		t.Fatal(err)
	}

	state, reads := EnrollmentExpired, 0
	expireAfterQuery := false
	catalogReads := 0
	var withdrawn atomic.Bool
	installed := &SnajpagentNewServices{
		GatewayProvider: gateway,
		CheckAuthority: func(context.Context) error {
			if withdrawn.Load() {
				return sessionlaunch.ErrHeld
			}
			return nil
		},
		readProviderCatalog: func() (codexproviders.Catalog, error) {
			catalogReads++
			return catalog, nil
		},
		CheckSubscriptionEnrollment: func(context.Context) (EnrollmentState, error) {
			reads++
			if expireAfterQuery {
				if _, err := os.Stat(modelCalls); err == nil {
					return EnrollmentRefreshDue, nil
				}
			}
			return state, nil
		},
	}
	s.config.SnajpagentNew = installed
	assertHeldBeforeAcceptance := func() {
		t.Helper()
		if _, grant, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt); grant != nil || !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("unproved enrollment accepted = %v, %v", grant, err)
		}
		if _, err := os.Stat(s.creationPath(request.Slug)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("held enrollment wrote an accepted receipt: %v", err)
		}
	}
	assertHeldBeforeAcceptance()
	if reads != 1 {
		t.Fatalf("pre-effect hold used %d enrollment observations", reads)
	}
	if _, err := os.Stat(modelCalls); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unproved enrollment queried models: %v", err)
	}
	state, expireAfterQuery = EnrollmentValid, true
	assertHeldBeforeAcceptance()
	if _, err := os.Stat(modelCalls); err != nil {
		t.Fatalf("fixture did not exercise the post-model recheck: %v", err)
	}
	expireAfterQuery = false
	foreign := receipt
	foreign.Snajpagent.ConfigDigest = planDigest("foreign config")
	before := reads
	if _, err := s.authorizeInstalledSnajpagentProvider(ctx, foreign, func(ctx context.Context) error { return ctx.Err() }); !errors.Is(err, sessionlaunch.ErrConflict) || reads != before {
		t.Fatalf("stale config could sample enrollment: %v, probes=%d", err, reads-before)
	}

	peer := newSnajpagentCompositionPeer()
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); err != nil {
		t.Fatal(err)
	}
	socket, finished := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
			return err
		}
		return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": request.InitialInput.OperationID, "text": prepared.Wire},
			initialInputFrame{"type": "result", "id": request.InitialInput.OperationID, "status": "pending"})
	})
	// Exercise an issuance retained from before the installed worker guard.
	s.config.SnajpagentNew = nil
	err = s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire, initialInputFixtureEndpoint(t, receipt, peer, socket))
	s.config.SnajpagentNew = installed
	if !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("pending input = %v", err)
	}
	awaitInitialInputPeer(t, finished)
	paths := []string{s.creationPath(request.Slug), s.snajpagentInitialInputPath(receipt), modelCalls}
	original := make([][]byte, len(paths))
	for i, path := range paths {
		original[i], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	config := s.config
	s.Close()
	state = EnrollmentRefreshDue
	before = reads
	s = reopenManagedNewServer(t, config)
	if reads != before {
		t.Fatal("startup sampled enrollment")
	}
	// Exercise the real Codex profile admission, not only the installed
	// enrollment adapter. The unrelated retained provider state is valid.
	statePath, err := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0700); err != nil {
		t.Fatal(err)
	}
	rawState := fmt.Sprintf(`{"schema":1,"workspace":%q,"root":%q,"socket":%q,"active":"openai"}`,
		s.config.WorkspaceName, s.config.Workspace, s.config.CodexSocket)
	if err := os.WriteFile(statePath, []byte(rawState), 0600); err != nil {
		t.Fatal(err)
	}
	catalog.InitialProvider = "openai"
	if _, err := codexproviders.ReadState(s.config.UserStateRoot, s.config.WorkspaceName, s.config.Workspace, s.config.CodexSocket, catalog); err != nil {
		t.Fatalf("invalid unrelated Codex provider fixture: %v", err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(t.TempDir(), "missing-catalog"))
	if err := s.requireCurrentHostProfile(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary profile gate did not hold on missing catalog: %v", err)
	}
	ownerChecks := 0
	noOwner := func(context.Context, sessionlaunch.InitialInputRef, string) (*sessionview.Client, func(context.Context) error, error) {
		ownerChecks++
		return nil, nil, sessionlaunch.ErrHeld
	}
	if _, err := s.reconcileSnajpagentInitialInput(ctx, receipt, spec, peer, peer, noOwner); !errors.Is(err, sessionlaunch.ErrHeld) || reads != before || ownerChecks != 1 {
		t.Fatalf("cold issued lookup = %v, probes=%d, original owner checks=%d", err, reads-before, ownerChecks)
	}
	for i, path := range paths {
		assertManagedNewFile(t, path, original[i])
	}
	// Exercise the tracked driver's same locked entry before touching
	// rendering, action policy or provider state. The original owner is
	// only allowed to answer a passive receipt request.
	runtime := snajpagentNewRuntime{AppStorePath: s.config.PackageRoot}
	runtime.PackageRoot = func(_ context.Context, root, app string, register bool) error {
		if root != spec.PackageRoot || app != s.config.PackageRoot || register {
			t.Fatal("issued replay attempted provisioning")
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(spec.PackageRoot), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.config.PackageRoot, spec.PackageRoot); err != nil {
		t.Fatal(err)
	}
	renders, policyChecks := 0, 0
	runtime.Render = func(context.Context, snajpagentCreationReceipt) (string, error) {
		renders++
		return "", sessionlaunch.ErrHeld
	}
	runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error {
		policyChecks++
		return sessionlaunch.ErrHeld
	}
	run := func(endpoint snajpagentInitialInputEndpoint) (sessionlaunch.Progress, error) {
		return s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, peer, peer,
			func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
				return s.runSnajpagentNewLocked(ctx, controller, receipt, spec, runtime, "", endpoint, snajpagentTrackingLocks{}, locks.receiptSHA256)
			})
	}
	beforeCatalog := catalogReads
	withdrawn.Store(true)
	if _, err := run(noOwner); !errors.Is(err, sessionlaunch.ErrHeld) || ownerChecks != 1 {
		t.Fatalf("withdrawn read authority reached the original owner: %v, checks=%d", err, ownerChecks)
	}
	withdrawn.Store(false)
	issuePath := s.snajpagentInitialInputPath(receipt)
	if err := os.WriteFile(issuePath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(noOwner); !errors.Is(err, sessionlaunch.ErrHeld) || ownerChecks != 1 {
		t.Fatalf("ambiguous issuance reached the original owner: %v, checks=%d", err, ownerChecks)
	}
	if err := os.WriteFile(issuePath, original[1], 0600); err != nil {
		t.Fatal(err)
	}

	sample := installed.CheckSubscriptionEnrollment
	for _, mode := range []string{"valid", "missing", "unavailable", "late authority loss", "changed"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "unavailable" {
				t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", t.TempDir())
				if err := s.requireCurrentHostProfile(); err == nil || errors.Is(err, os.ErrNotExist) {
					t.Fatalf("ordinary profile gate accepted an unreadable catalog: %v", err)
				}
			}
			installed.CheckSubscriptionEnrollment = sample
			switch mode {
			case "valid":
				state = EnrollmentValid
			case "missing":
				state = EnrollmentAbsent
			case "unavailable":
				installed.CheckSubscriptionEnrollment = nil
			case "changed":
				state = EnrollmentRefreshDue
			}
			socket, finished := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
					return err
				}
				id := request.InitialInput.OperationID
				reply := initialInputFrame{"type": "result", "id": id, "status": "pending"}
				if mode == "late authority loss" || mode == "changed" {
					reply = initialInputFrame{"type": "result", "id": id, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0}
				}
				if err := w.expect(initialInputFrame{"type": "receipt", "id": id}); err != nil {
					return err
				}
				if mode == "late authority loss" {
					withdrawn.Store(true)
				}
				if err := w.reply(reply); err != nil {
					return err
				}
				return w.closed()
			})
			progress, err := run(initialInputFixtureEndpoint(t, receipt, peer, socket))
			if mode == "changed" {
				if err != nil || progress.Phase != sessionlaunch.Ready || progress.Input.Sequence != 25 {
					t.Fatalf("original issued passive proof = %s, %v", progress.Phase, err)
				}
			} else if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved {
				t.Fatalf("pending receipt no longer held: %s, %v", progress.Phase, err)
			}
			awaitInitialInputPeer(t, finished)
			withdrawn.Store(false)
			for i, path := range paths {
				assertManagedNewFile(t, path, original[i])
			}
		})
	}
	if reads != before || catalogReads != beforeCatalog || renders != 0 || policyChecks != 0 {
		t.Fatalf("issued replay used action authority: enrollment=%d catalog=%d render=%d policy=%d",
			reads-before, catalogReads-beforeCatalog, renders, policyChecks)
	}
	if peer.started != 1 || peer.workersStarted != 1 {
		t.Fatal("issued replay advanced host or worker")
	}
}

func TestManagedNewLateEnrollmentWithdrawal(t *testing.T) {
	for _, cut := range []int{1, 2} {
		t.Run(fmt.Sprintf("sample-%d", cut), func(t *testing.T) {
			s, input, runtime := managedNewFixture(t)
			input.Provider = "openai"
			request := snajpagentNewRequest{HostProvider: input.Provider, Profile: providerconfig.Subscription, Model: input.Model.Value, Effort: input.Effort.Value}
			installed, _, _ := installedWorkerFixture(t, s, request)
			installed.HostStateRoot = runtime.HostStateRoot
			s.config.SnajpagentNew = installed
			models := filepath.Join(t.TempDir(), "models-called")
			modelCmd := filepath.Join(s.config.PackageRoot, "bin", "workspace-host")
			body, err := os.ReadFile(modelCmd)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("SNAJPAGENT_FIXTURE_MODEL_CALLS", models)
			body = []byte(strings.Replace(string(body), "#!/bin/sh\n", "#!/bin/sh\nprintf 'models\\n' >> \"$SNAJPAGENT_FIXTURE_MODEL_CALLS\"\n", 1))
			if err := os.WriteFile(modelCmd, body, 0700); err != nil {
				t.Fatal(err)
			}
			probes := 0
			installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
				probes++
				return EnrollmentValid, nil
			}
			runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error {
				if probes >= cut {
					return sessionlaunch.ErrHeld
				}
				return nil
			}
			_, grant, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
			if !errors.Is(err, sessionlaunch.ErrHeld) || grant != nil || probes != cut {
				t.Errorf("late withdrawal: probes=%d grant=%v err=%v", probes, grant, err)
			}
			for _, absent := range []string{models, s.preparationPath(managedTestRequestID, false), runtime.HostStateRoot} {
				if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("withdrawn attempt reached %s: %v", absent, err)
				}
			}
		})
	}
}

func TestInstalledSnajpagentExactIndirectRoot(t *testing.T) {
	app := "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-test-app"
	for _, mode := range []string{"fresh", "adopted", "missing", "unregistered", "foreign", "substituted", "ambiguous", "replaced during query"} {
		t.Run(mode, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "runtime")
			request := filepath.Join(state, "instances", "11111111-1111-4111-8111-111111111111",
				"requests", "22222222-2222-4222-8222-222222222222")
			if err := os.MkdirAll(request, 0700); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(request, "package-root")
			target := app
			if mode == "substituted" {
				target += "-foreign"
			}
			if mode != "missing" && mode != "fresh" {
				if err := os.Symlink(target, root); err != nil {
					t.Fatal(err)
				}
			}
			queries, writes := 0, 0
			store := snajpagentRootStore{stateRoot: state, root: root, app: app}
			store.run = func(_ context.Context, args ...string) ([]byte, error) {
				if slices.Equal(args, []string{"--query", "--roots", app}) {
					queries++
					exact := fmt.Sprintf("%s -> %s\n", root, app)
					switch mode {
					case "fresh":
						if writes == 0 {
							return nil, nil
						}
					case "unregistered":
						return nil, nil
					case "foreign":
						return []byte(fmt.Sprintf("%s/other-root -> %s\n", request, app)), nil
					case "ambiguous":
						return []byte(exact + exact), nil
					case "replaced during query":
						if err := os.Remove(root); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(app+"-foreign", root); err != nil {
							t.Fatal(err)
						}
					}
					return []byte(exact), nil
				}
				if !slices.Equal(args, []string{"--option", "substituters", "", "--option", "builders", "", "--option", "max-jobs", "0",
					"--realise", app, "--add-root", root, "--indirect"}) {
					t.Fatalf("unexpected store call %q", args)
				}
				writes++
				return nil, os.Symlink(app, root)
			}
			err := store.verify(t.Context(), root, app, mode == "fresh" || mode == "unregistered")
			if mode == "fresh" || mode == "adopted" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("inexact root accepted")
			}
			if mode == "fresh" {
				if writes != 1 || queries != 2 {
					t.Fatalf("fresh store calls: %d writes, %d queries", writes, queries)
				}
			} else if writes != 0 {
				t.Fatalf("retained or invalid root caused %d writes", writes)
			}
			if (mode == "missing" || mode == "substituted") && queries != 0 {
				t.Fatalf("rejected local root reached store: %d queries", queries)
			}
		})
	}
}

type installedEnrollmentPeer struct {
	*snajpagentCompositionPeer
	authDirectory string
	opened        *os.File
	startError    error
	inspections   int
}

func (p *installedEnrollmentPeer) Inspect(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	p.inspections++
	return p.snajpagentCompositionPeer.Inspect(ctx, ref)
}

func (p *installedEnrollmentPeer) ExchangeWorker(ctx context.Context, host hostcontroller.HostObservation, ready supervisor.Observation, uid uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error) {
	if op == supervisor.WorkerWireStart {
		var err error
		p.opened, err = os.Open(p.authDirectory)
		if err != nil {
			return supervisor.WorkerWireReply{}, err
		}
	}
	reply, err := p.snajpagentCompositionPeer.ExchangeWorker(ctx, host, ready, uid, op, ref)
	if err == nil && op == supervisor.WorkerWireStart {
		err = p.startError
	}
	return reply, err
}

func TestInstalledSnajpagentHoldsUnissuedWorkerWithoutDirectoryProof(t *testing.T) {
	for _, mode := range []string{"replacement", "unchanged", "uncertain start", "missing binding", "cold before worker", "fresh launch", "gateway"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, prepared, receipt, _ := snajpagentCompositionFixture(t)
			if mode == "gateway" {
				receipt.Request.HostProvider = "fixture-gateway"
			} else {
				receipt.Request.HostProvider, receipt.Request.Profile = "openai", providerconfig.Subscription
			}
			snapshot := prepared.Preparation.Snapshot
			snapshot.Input.Provider = receipt.Request.HostProvider
			prepared.Preparation.InputDigest = versionedPreparationDigest(snapshot.Input, prepared.Preparation.InputVersion)
			prepared.Preparation.SnapshotDigest = preparationDigest(snapshot)
			receipt.Request.PreparationDigest = prepared.Preparation.SnapshotDigest
			services, provider, ini := installedWorkerFixture(t, s, receipt.Request)
			receipt.Snajpagent.ConfigDigest = planDigest(string(ini))
			s.config.SnajpagentNew = services
			probes := 0
			expired := false
			services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
				probes++
				if expired {
					return EnrollmentExpired, nil
				}
				if _, err := os.Stat(services.AuthDirectory); err != nil {
					return EnrollmentUnknown, err
				}
				return EnrollmentValid, nil
			}
			runtime := snajpagentNewRuntime{AppStorePath: s.config.PackageRoot, HostStateRoot: services.HostStateRoot, Provider: provider}
			spec := newSnajpagentLaunchSpec(receipt, runtime)
			peer := &installedEnrollmentPeer{snajpagentCompositionPeer: newSnajpagentCompositionPeer(), authDirectory: services.AuthDirectory}
			t.Cleanup(func() {
				if peer.opened != nil {
					peer.opened.Close()
				}
			})
			rootCalls, renders := 0, 0
			runtime.PackageRoot = func(_ context.Context, root, app string, register bool) error {
				rootCalls++
				if register {
					return os.Symlink(app, root)
				}
				return nil
			}
			runtime.Render = func(context.Context, snajpagentCreationReceipt) (string, error) {
				renders++
				return prepared.Wire, nil
			}
			_, grant, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt)
			if err != nil || grant == nil {
				t.Fatalf("fixture acceptance: %v, %v", grant, err)
			}
			runtime.provision = grant
			work := spec.Worker.WorkingDirectory
			if err := os.MkdirAll(work, 0700); err != nil {
				t.Fatal(err)
			}
			dotdir := filepath.Join(spec.InstanceDirectory, "members/lead/dotdir")
			run := func(endpoint snajpagentInitialInputEndpoint) (sessionlaunch.Progress, error) {
				return s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, peer, peer,
					func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
						return s.runSnajpagentNewLocked(ctx, controller, receipt, spec, runtime, dotdir, endpoint, snajpagentTrackingLocks{}, locks.receiptSHA256)
					})
			}
			contacted := 0
			endpoint := func(context.Context, sessionlaunch.InitialInputRef, string) (*sessionview.Client, func(context.Context) error, error) {
				contacted++
				return nil, nil, errors.New("fixture endpoint must not be resolved")
			}
			path := s.snajpagentInitialInputPath(receipt)
			if mode == "gateway" {
				socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
						return err
					}
					if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
						return err
					}
					if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
						return err
					}
					id := receipt.Request.InitialInput.OperationID
					return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": prepared.Wire}, initialInputFrame{"type": "result", "id": id, "status": "pending"})
				})
				_, err := run(initialInputFixtureEndpoint(t, receipt, peer.snajpagentCompositionPeer, socket))
				if !errors.Is(err, sessionlaunch.ErrHeld) || probes != 0 {
					t.Fatalf("ordinary gateway = %v, %d enrollment probes", err, probes)
				}
				awaitInitialInputPeer(t, done)
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("gateway did not issue the original input: %v", err)
				}
				return
			}
			if mode == "cold before worker" {
				config := s.config
				s.Close()
				s = reopenManagedNewServer(t, config)
				runtime.provision = nil
				expired = true
				before := probes
				progress, err := run(endpoint)
				if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != "" || probes != before+1 ||
					renders != 0 || rootCalls != 0 || contacted != 0 || peer.started != 0 {
					t.Fatalf("unproved cold pre-worker path: phase=%s err=%v probe=%d render=%d root=%d owner=%d",
						progress.Phase, err, probes-before, renders, rootCalls, contacted)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("held pre-worker path wrote issuance: %v", err)
				}
				return
			}
			if mode == "fresh launch" {
				progress, err := run(endpoint)
				if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved ||
					peer.started != 1 || peer.workersStarted != 1 || renders != 1 || rootCalls != 1 || contacted != 0 {
					t.Fatalf("fresh launch crossed unproved input fence: phase=%s err=%v host=%d worker=%d render=%d root=%d owner=%d",
						progress.Phase, err, peer.started, peer.workersStarted, renders, rootCalls, contacted)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fresh worker has new issuance: %v", err)
				}
				return
			}

			if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, ini, true, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			want := sessionlaunch.LeadProved
			if mode == "uncertain start" {
				peer.startError = errors.New("lost worker reply")
				want = sessionlaunch.WorkerIssued
			}
			progress, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
			if progress.Phase != want || (err != nil) != (mode == "uncertain start") {
				t.Fatalf("fixture worker: phase=%s, %v", progress.Phase, err)
			}
			retainedDirectory, err := peer.opened.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if mode == "replacement" {
				if err := os.Rename(services.AuthDirectory, services.AuthDirectory+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(services.AuthDirectory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			canonical, err := os.Stat(services.AuthDirectory)
			if err != nil || os.SameFile(retainedDirectory, canonical) == (mode == "replacement") {
				t.Fatalf("fixture retained the wrong directory: %v", err)
			}
			stateRoot := s.config.UserStateRoot
			continuation := filepath.Join(userstate.WorkspaceDirectory(stateRoot, "snajpagent", receipt.Workspace), "creation", receipt.Request.Slug+".json")
			binding := filepath.Join(stateRoot, "session-backends", fmt.Sprintf("%x", sha256.Sum256([]byte(receipt.Workspace))), receipt.Request.Slug+".json")
			retained := []string{s.creationPath(receipt.Request.Slug), continuation, filepath.Join(filepath.Dir(dotdir), "config.ini")}
			if mode == "missing binding" {
				if err := os.Remove(binding); err != nil {
					t.Fatal(err)
				}
			} else {
				retained = append(retained, binding)
			}
			before := make(map[string][]byte, len(retained))
			for _, name := range retained {
				before[name], err = os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
			}
			config := s.config
			s.Close()
			s = reopenManagedNewServer(t, config)
			beforeReads, beforeInspect, beforeRoots := probes, peer.inspections, rootCalls
			_, err = run(endpoint)
			if !errors.Is(err, sessionlaunch.ErrHeld) || renders != 0 || rootCalls != beforeRoots ||
				contacted != 0 || peer.inspections != beforeInspect || peer.started != 1 || peer.workersStarted != 1 {
				t.Fatalf("cold worker crossed unproved input fence: err=%v render=%d root=%d host-inspects=%d owner=%d",
					err, renders, rootCalls-beforeRoots, peer.inspections-beforeInspect, contacted)
			}
			if probes != beforeReads {
				t.Fatal("retained worker or ambiguous binding reached enrollment")
			}
			if mode == "replacement" {
				if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); !errors.Is(err, sessionlaunch.ErrHeld) || peer.inspections != beforeInspect {
					t.Fatalf("standalone continuation reopened the retained worker: %v", err)
				}
				if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire, endpoint); !errors.Is(err, sessionlaunch.ErrHeld) || contacted != 0 {
					t.Fatalf("standalone dispatch reached the retained worker: %v", err)
				}
			}
			for name, raw := range before {
				assertManagedNewFile(t, name, raw)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("cold worker has new issuance: %v", err)
			}
		})
	}
}

func TestInstalledSnajpagentHoldsContradictoryHandoffBeforeRewrite(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	ctx := t.Context()
	input.Provider = "openai"
	request := snajpagentNewRequest{
		HostProvider: input.Provider, Profile: providerconfig.Subscription, Model: input.Model.Value, Effort: input.Effort.Value,
	}
	services, _, _ := installedWorkerFixture(t, s, request)
	services.HostStateRoot = runtime.HostStateRoot
	services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) { return EnrollmentValid, nil }
	s.config.SnajpagentNew = services
	record, grant, err := s.handoffManagedNew(ctx, managedTestRequestID, input, runtime)
	if err != nil || grant == nil || record.State != "handed_off" {
		t.Fatalf("fixture handoff: %s %v", record.State, err)
	}
	receipt := record.managedReceipt()
	reserving := record
	reserving.State, reserving.Phase = "running", "reserving"
	if err := s.savePreparation(reserving); err != nil {
		t.Fatal(err)
	}
	if replay, grant, err := s.handoffManagedNew(ctx, managedTestRequestID, input, runtime); err != nil || grant != nil || replay.State != "handed_off" {
		t.Fatalf("valid exact handoff did not complete: %s %v %v", replay.State, grant, err)
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	peer := newSnajpagentCompositionPeer()
	if progress, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); err != nil || progress.Phase != sessionlaunch.LeadProved {
		t.Fatalf("fixture worker: %s, %v", progress.Phase, err)
	}
	record.State, record.Phase = "running", "reserving"
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	path := s.preparationPath(record.RequestID, false)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	config := s.config
	s.Close()
	s = reopenManagedNewServer(t, config)
	got, grant, err := s.handoffManagedNew(ctx, managedTestRequestID, input, runtime)
	if !errors.Is(err, sessionlaunch.ErrHeld) || grant != nil || got.State != "running" {
		t.Fatalf("contradictory worker advanced handoff: %s %v %v", got.State, grant, err)
	}
	assertManagedNewFile(t, path, before)
}

func installedWorkerFixture(t *testing.T, s *Server, request snajpagentNewRequest) (*SnajpagentNewServices, providerconfig.Config, []byte) {
	t.Helper()
	root := t.TempDir()
	auth, key := filepath.Join(root, "auth"), filepath.Join(root, "gateway-key")
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("offline fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	gateway := codexproviders.Provider{ID: "fixture-gateway", Kind: "codex-lb", BaseURL: "http://127.0.0.1:41234/v1", TokenFile: key}
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{{ID: "openai", Kind: "subscription"}, gateway}}
	config, err := projectSnajpagentProvider(catalog, gateway.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := providerconfig.Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	modelCmd := filepath.Join(s.config.PackageRoot, "bin", "workspace-host")
	if err := os.MkdirAll(filepath.Dir(modelCmd), 0700); err != nil {
		t.Fatal(err)
	}
	result := fmt.Sprintf(`[{"model":%q,"supportedReasoningEfforts":[{"reasoningEffort":%q}]}]`, request.Model, request.Effort)
	model := "#!/bin/sh\n[ \"$1 $2 $3 $4\" = 'provider models example " + request.HostProvider + "' ] || exit 2\nprintf '%s\n' '" + result + "'\n"
	if err := os.WriteFile(modelCmd, []byte(model), 0700); err != nil {
		t.Fatal(err)
	}
	return &SnajpagentNewServices{
		HostStateRoot: filepath.Join(root, "runtime"), AuthDirectory: auth, GatewayProvider: gateway.ID,
		CheckAuthority:      func(context.Context) error { return nil },
		readProviderCatalog: func() (codexproviders.Catalog, error) { return catalog, nil },
	}, config, prepared.INI
}
