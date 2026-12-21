package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

const managedTestRequestID = "88888888-8888-4888-8888-888888888888"

func managedNewFixture(t *testing.T) (*Server, preparationInput, snajpagentNewRuntime) {
	t.Helper()
	s, _, _, _ := snajpagentCompositionFixture(t)
	return s, managedNewFixtureInput("managed"), managedNewFixtureRuntime(s.config.PackageRoot, filepath.Join(t.TempDir(), "runtime"))
}

func managedNewFixtureInput(name string) preparationInput {
	return preparationInput{
		Backend: snajpagentNewBackend, Provider: "fixture-gateway", Model: preparationValue{true, "fixture-model"},
		Effort: preparationValue{true, "low"}, RawPrompt: "  testing a private initial request  ",
		Date: "2026-12-11", CustomName: name, Attachments: []string{},
	}
}

func managedNewFixtureRuntime(app, state string) snajpagentNewRuntime {
	return snajpagentNewRuntime{
		AppStorePath: app, HostStateRoot: state,
		Provider: providerconfig.Config{GatewayBaseURL: "http://127.0.0.1:41234/v1", GatewayKeyFile: filepath.Join(state, "fixture-key"),
			Primary: providerconfig.Selection{Profile: providerconfig.Gateway, Model: providerconfig.Model{ID: "fixture-model", Effort: "low"}}},
		managedPolicy: func(context.Context, snajpagentCreationReceipt) error { return nil },
	}
}

func TestManagedNewFreezesFixedIRCConfig(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	request := snajpagentNewRequest{HostProvider: input.Provider, Profile: providerconfig.Gateway,
		Model: input.Model.Value, Effort: input.Effort.Value}
	installed, _, _ := installedWorkerFixture(t, s, request)
	installed.GatewayTurns, installed.ManagedSessionV1 = GatewayTurnsWrite, true
	installed.CheckTeam = func(ctx context.Context) error { return ctx.Err() }
	s.config.SnajpagentNew = installed
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	record := sessionPreparation{
		Schema: managedNewPreparationSchema, InputVersion: managedNewPreparationSchema, Workspace: s.config.Workspace,
		RequestID: managedTestRequestID, InputDigest: versionedPreparationDigest(input, managedNewPreparationSchema),
		Attempt: 1, State: "running", Phase: "reserving", StartedAt: now, UpdatedAt: now,
		Base: input.CustomName, NamingOutcome: "custom", Slug: input.Date + "-" + input.CustomName, Epoch: strings.Repeat("a", 64),
		Snapshot: &preparationSnapshot{Input: input, Goal: strings.TrimSpace(input.RawPrompt)},
		Managed:  &managedNewReservation{WorkspaceName: s.config.WorkspaceName, Package: runtime.AppStorePath, HostStateRoot: runtime.HostStateRoot},
	}
	config, err := s.freezeManagedPreparation(t.Context(), &record, runtime.Provider)
	if err != nil {
		t.Fatal(err)
	}
	receipt := record.managedReceipt()
	base, err := providerconfig.PrepareFixedGateway(config)
	if err != nil {
		t.Fatal(err)
	}
	want := snajpagentTeamIRCConfig(base, receipt.Snajpagent.LeadIncarnation)
	if receipt.Snajpagent.IRCControlVersion != 1 || receipt.Snajpagent.ConfigDigest != planDigest(string(want)) {
		t.Fatal("fresh fixed Team preparation did not commit the gateway and original lead IRC identities")
	}
	if got, err := snajpagentAcceptedProvider(config, receipt, nil); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("fresh fixed Team config did not reconstruct: %v", err)
	}
	legacy, err := providerconfig.Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	wantLegacy := snajpagentTeamIRCConfig(legacy.INI, receipt.Snajpagent.LeadIncarnation)
	receipt.Snajpagent.ConfigDigest = planDigest(string(wantLegacy))
	if got, err := snajpagentAcceptedProvider(config, receipt, nil); err != nil || !bytes.Equal(got, wantLegacy) {
		t.Fatalf("original two-profile Team config did not reconstruct: %v", err)
	}
	config.GatewayKeyFile += "-changed"
	if _, err := snajpagentAcceptedProvider(config, receipt, nil); !errors.Is(err, sessionlaunch.ErrConflict) {
		t.Fatalf("changed gateway reference passed the original commitment: %v", err)
	}
}

func TestManagedNewFreezesCompatibleIRCLeadPolicy(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	preset := managedFullTeamFixture(2)
	input.Model.Value, input.Effort.Value = preset.LeadModel, preset.LeadEffort
	request := snajpagentNewRequest{HostProvider: input.Provider, Profile: providerconfig.Gateway,
		Model: input.Model.Value, Effort: input.Effort.Value}
	installed, config, _ := installedWorkerFixture(t, s, request)
	installed.GatewayTurns, installed.ManagedSessionV1 = GatewayTurnsWrite, true
	installed.CheckTeam = func(ctx context.Context) error { return ctx.Err() }
	s.config.SnajpagentNew = installed
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	team, err := freezeSnajpagentNewTeam(preset, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime.installedWeb = true
	off, on := false, true
	digests := make(map[string]string)
	for _, tc := range []struct {
		name      string
		team      *snajpagentNewTeam
		automatic *bool
		irc       uint8
		goal      bool
		menu      func(*providerconfig.LaunchMenu)
		marker    bool
		goals     bool
		grant     bool
		mixed     bool
		held      bool
	}{
		{name: "paired solo", irc: 1, goal: true},
		{name: "paired solo explicit goals", automatic: &on, irc: 1, goal: true},
		{name: "Full team omitted", team: team, irc: 2},
		{name: "Full team off", team: team, automatic: &off, irc: 2},
		{name: "Full team on", team: team, automatic: &on},
		{name: "qualified Full omitted", team: team, irc: 2, goal: true, goals: true},
		{name: "qualified Full off", team: team, automatic: &off, irc: 2, goal: true, goals: true},
		{name: "qualified Full on", team: team, automatic: &on, irc: 2, goal: true, goals: true, grant: true},
		{name: "qualified Full missing grant", team: team, automatic: &on, goals: true},
		{name: "mixed Full", team: team, irc: 2, menu: func(*providerconfig.LaunchMenu) {}, marker: true, mixed: true},
		{name: "qualified mixed Full on", team: team, automatic: &on, irc: 2, goal: true, goals: true, grant: true,
			menu: func(*providerconfig.LaunchMenu) {}, marker: true, mixed: true},
		{name: "no fallback marker", team: team, menu: func(*providerconfig.LaunchMenu) {}, held: true},
		{name: "Daybreak off", team: team, menu: func(m *providerconfig.LaunchMenu) { m.Fallback.Daybreak = false }, marker: true, held: true},
		{name: "missing role effort", team: team, menu: func(m *providerconfig.LaunchMenu) { m.Profiles[0].Models[0].Efforts = []string{"high"} }, marker: true, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installed.SelectionMenu, installed.CheckNativeTeamFallback = nil, nil
			installed.CheckNativeTeamGoals, installed.CheckOperator, installed.CheckGoalPolicy = nil, nil, nil
			allow := func(ctx context.Context) error { return ctx.Err() }
			if tc.goals {
				installed.CheckNativeTeamGoals = allow
			}
			if tc.grant {
				installed.CheckOperator, installed.CheckGoalPolicy = allow, allow
			}
			if tc.menu != nil {
				menu := fullFallbackTestMenu(config, input.Provider)
				tc.menu(&menu)
				installed.SelectionMenu = &menu
				installed.CheckProviderMenu = func(ctx context.Context) error { return ctx.Err() }
			}
			if tc.marker {
				installed.CheckNativeTeamFallback = func(ctx context.Context) error { return ctx.Err() }
			}
			selected := input
			selected.AutomaticGoals = tc.automatic
			if tc.team != nil {
				selected.Team = preparationValue{true, preset.ID}
				selected.Catalog = preparationValue{true, preset.CatalogDigest}
			}
			version := managedNewInputVersion(selected)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			record := sessionPreparation{
				Schema: version, InputVersion: version, Workspace: s.config.Workspace,
				RequestID: managedTestRequestID, InputDigest: versionedPreparationDigest(selected, version),
				Attempt: 1, State: "running", Phase: "reserving", StartedAt: now, UpdatedAt: now,
				Base: selected.CustomName, NamingOutcome: "custom", Slug: selected.Date + "-" + selected.CustomName,
				Epoch:    strings.Repeat("a", 64),
				Snapshot: &preparationSnapshot{Input: selected, Goal: strings.TrimSpace(selected.RawPrompt), ManagedTeam: tc.team},
				Managed:  &managedNewReservation{WorkspaceName: s.config.WorkspaceName, Package: runtime.AppStorePath, HostStateRoot: runtime.HostStateRoot},
			}
			_, err := s.freezeManagedPreparation(t.Context(), &record, runtime.Provider)
			if tc.held {
				if !errors.Is(err, sessionlaunch.ErrHeld) || record.ReceiptID != "" || record.Managed.OperationID != "" {
					t.Fatalf("unsupported mixed Full acquired a creation identity: %v", err)
				}
				return
			}
			if tc.irc == 0 {
				if !errors.Is(err, sessionlaunch.ErrConflict) || record.ReceiptID != "" || record.Managed.OperationID != "" {
					t.Fatalf("unsupported goal request acquired a creation identity: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			receipt := record.managedReceipt()
			if receipt.Request.AutomaticGoal != (tc.automatic != nil && *tc.automatic) {
				t.Fatal("frozen goal consent changed")
			}
			runtime.SelectionMenu = installed.SelectionMenu
			worker := newSnajpagentLaunchSpec(receipt, runtime).Worker
			if worker.NativeTeamFallback != tc.mixed || receipt.Snajpagent.NativeTeamFallback != tc.mixed ||
				tc.team != nil && worker.AllowPrimarySelection || s.installedSnajpagentNeedsEnrollment(receipt) != tc.mixed {
				t.Fatalf("unexpected fixed Full fallback or enrollment: %+v", worker)
			}
			if receipt.Snajpagent.IRCControlVersion != tc.irc || worker.GoalPolicyV1 != tc.goal ||
				!worker.IRCControl || worker.ManagedNewV1 == "" || !matchesSnajpagentNewTeamWorker(worker, tc.team) {
				t.Fatalf("frozen lead launch has IRC version %d and goal policy %t, want %d and %t",
					receipt.Snajpagent.IRCControlVersion, worker.GoalPolicyV1, tc.irc, tc.goal)
			}
			data, err := receipt.encode()
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := decodeSnajpagentCreationReceipt(data, receipt.WorkspaceName, receipt.Workspace, record.Slug)
			if err != nil || newSnajpagentLaunchSpec(reopened, runtime).Worker != worker {
				t.Fatalf("exact retry changed the frozen launch: %v", err)
			}
			digests[tc.name] = receipt.Request.PreparationDigest
			if tc.mixed {
				for _, invalid := range []string{"false", "null", "1"} {
					changed := bytes.Replace(data, []byte(`"nativeTeamFallback":true`), []byte(`"nativeTeamFallback":`+invalid), 1)
					if _, err := decodeSnajpagentCreationReceipt(changed, receipt.WorkspaceName, receipt.Workspace, record.Slug); err == nil {
						t.Fatalf("accepted noncanonical mixed marker %s", invalid)
					}
				}
			}
			if tc.mixed && tc.goal {
				reservation, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				script := `load ARGV.fetch(0)
record = JSON.parse(STDIN.read)
runner = DevSession::Runner.new(workspace: record.fetch('workspace'),
  env: {'DEV_WORKSPACES_STATE' => ARGV.fetch(1)})
runner.send(:require_managed_new_reservation!, record)
`
				ruby := exec.CommandContext(t.Context(), "ruby", "-e", script, "../../../libexec/dev-session", s.config.UserStateRoot)
				ruby.Stdin = bytes.NewReader(reservation)
				if output, err := ruby.CombinedOutput(); err != nil {
					t.Fatalf("Ruby failed to recognize the exact Full New reservation: %v\n%s", err, output)
				}
			}
			if tc.team != nil && !tc.mixed {
				receipt.Snajpagent.GoalPolicyV1 = true
				previous, err := receipt.encode()
				if err != nil {
					t.Fatal(err)
				}
				retained, err := decodeSnajpagentCreationReceipt(previous, receipt.WorkspaceName, receipt.Workspace, record.Slug)
				if err != nil || !retained.sameRequest(receipt) {
					t.Fatalf("previous held Full receipt changed: %v", err)
				}
			}
		})
	}
	if digests["Full team omitted"] == digests["Full team off"] {
		t.Fatal("omitted and explicit off goal choices lost their distinct submission identities")
	}
}

func TestManagedNewPairedWriterIntakeAndRetention(t *testing.T) {
	server, input, runtime := managedNewFixture(t)
	ctx := t.Context()
	original := server.config.PackageRoot
	replacement := filepath.Join(t.TempDir(), "serving")
	intake, qualified := true, true
	server.config.SnajpagentNew = &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{
		PackageRoot: replacement,
		Check: func(context.Context) error {
			if !qualified {
				return sessionlaunch.ErrHeld
			}
			return nil
		},
		Fresh: func(context.Context) (func(), error) {
			if !intake {
				return nil, sessionlaunch.ErrHeld
			}
			return func() {}, nil
		},
	}}
	installed := server.config.SnajpagentNew
	previous := filepath.Join(t.TempDir(), "previous")
	saved := filepath.Join(t.TempDir(), "saved")
	installed.PreviousPrimaryWriter = &SnajpagentPairedWriter{
		PackageRoot: previous, Check: func(context.Context) error { return nil },
		Fresh: func(context.Context) (func(), error) { return func() {}, nil },
	}
	installed.SavedPrimaryWriter = &SnajpagentPairedWriter{
		PackageRoot: saved, Check: func(context.Context) error { return nil }, AllowsDirectReadmission: true,
	}
	if app, release, err := server.lockFreshSnajpagentWriter(ctx, input, runtime, original); err != nil || app != original || release != nil {
		t.Fatal("ordinary intake changed")
	}
	runtime.installedWeb = true
	app, release, err := server.lockFreshSnajpagentWriter(ctx, input, runtime, original)
	if err != nil || app != replacement || release == nil {
		t.Fatal("fresh paired intake did not choose and lock the serving writer")
	}
	release()
	fromPlan := input
	fromPlan.Plan = &snajpagentPlanRequest{}
	if app, release, err := server.lockFreshSnajpagentWriter(ctx, fromPlan, runtime, original); err != nil || app != original || release != nil {
		t.Fatal("Plan selected a paired writer")
	}
	intake = false
	if app, release, err := server.lockFreshSnajpagentWholeForkWriter(ctx, runtime, original); err != nil || app != previous || release == nil {
		t.Fatal("Whole Fork did not keep its original destination and independent intake")
	} else {
		release()
	}
	if server.requireSnajpagentWriter(ctx, saved) != nil || server.snajpagentPairedWriter(saved) != installed.SavedPrimaryWriter ||
		!installed.isPrimaryPairedWriter(saved) || !installed.allowsDirectReadmission(saved) || installed.allowsDirectReadmission(replacement) {
		t.Fatal("saved primary did not keep exact writer and native readmission authority")
	}
	if _, _, err := server.lockFreshSnajpagentWriter(ctx, input, runtime, original); err == nil {
		t.Fatal("closed paired intake fell back to the original root")
	}
	if server.requireSnajpagentWriter(ctx, replacement) != nil || server.requireSnajpagentWriter(ctx, original) != nil {
		t.Fatal("closing intake orphaned a retained writer")
	}
	if command, err := server.snajpagentArchiveCommand(ctx); err != nil || command != filepath.Join(replacement, "bin", "dev-session") {
		t.Fatal("archive dispatcher lost paired routing after intake closed")
	}
	if server.requireSnajpagentWriter(ctx, filepath.Join(t.TempDir(), "foreign")) == nil {
		t.Fatal("foreign package accepted")
	}
	qualified = false
	if server.requireSnajpagentWriter(ctx, replacement) == nil || server.requireSnajpagentWriter(ctx, original) != nil {
		t.Fatal("withdrawing the pair did not preserve the original writer alone")
	}
}

func TestManagedNewReservationAndPassiveAdoption(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	ctx := t.Context()
	for _, invalid := range []string{"policy", "automatic goals", "daybreak", "attachments", "slash", "provider", "registry"} {
		t.Run(invalid, func(t *testing.T) {
			rejected, candidate := input, runtime
			switch invalid {
			case "policy":
				candidate.managedPolicy = func(context.Context, snajpagentCreationReceipt) error { return errors.New("no positive policy") }
			case "automatic goals":
				value := true
				rejected.AutomaticGoals = &value
			case "daybreak":
				rejected.Daybreak = true
			case "attachments":
				rejected.Attachments = []string{"99999999-9999-4999-8999-999999999999"}
			case "slash":
				rejected.RawPrompt = "  /quit"
			case "provider":
				rejected.Effort.Value = "unsupported"
			case "registry":
				old := s.config.CheckWorkspaceRegistration
				s.config.CheckWorkspaceRegistration = func(context.Context, string, string) error { return errors.New("unregistered") }
				defer func() { s.config.CheckWorkspaceRegistration = old }()
			}
			if _, grant, err := s.handoffManagedNew(ctx, managedTestRequestID, rejected, candidate); err == nil || grant != nil {
				t.Fatalf("unsupported request admitted: %v, %v", grant, err)
			}
			if _, err := os.Stat(s.preparationDirectory(false)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unsupported input wrote a reservation: %v", err)
			}
		})
	}
	record, grant, err := s.handoffManagedNew(ctx, managedTestRequestID, input, runtime)
	if err != nil || grant == nil || record.State != "handed_off" {
		t.Fatalf("original handoff = %s, %v, %v", record.State, grant, err)
	}
	if _, ok := s.preparationStatus(record.RequestID); ok {
		t.Fatal("private preparation appeared in ordinary status")
	}
	if occupied, err := s.readCreationOccupancy(ctx, record.Slug, nil, s.admitOrdinaryCreation); err != nil || occupied.State != creationOccupied {
		t.Fatalf("schema-6 receipt did not fence the destination: %v, %v", occupied.State, err)
	}
	if _, err := os.Stat(runtime.HostStateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("handoff launched or provisioned before driver: %v", err)
	}
	receipt := record.managedReceipt()
	created, err := os.ReadFile(s.creationPath(record.Slug))
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the saved checkpoint immediately before the handoff advance.
	record.State, record.Phase = "running", "reserving"
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	config := s.config
	s.Close()
	s = reopenManagedNewServer(t, config)
	before, err := os.ReadFile(s.preparationPath(record.RequestID, false))
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.inspectManagedNew(ctx, record.RequestID, record.ReceiptID, runtime)
	if err != nil || status.State != "paused" {
		t.Fatalf("passive incomplete handoff = %+v, %v", status, err)
	}
	assertManagedNewFile(t, s.preparationPath(record.RequestID, false), before)
	adopted, newGrant, err := s.handoffManagedNew(ctx, record.RequestID, input, runtime)
	if err != nil || newGrant != nil || adopted.State != "handed_off" || !adopted.managedReceipt().sameRequest(receipt) {
		t.Fatalf("adoption = %s, %v, %v", adopted.State, newGrant, err)
	}
	assertManagedNewFile(t, s.creationPath(record.Slug), created)
	off := false
	input.AutomaticGoals = &off
	if _, _, err := s.handoffManagedNew(ctx, record.RequestID, input, runtime); !errors.Is(err, sessionlaunch.ErrConflict) {
		t.Fatalf("omitted and explicit off were conflated: %v", err)
	}
}

func TestManagedNewCanceledBehindOtherDestinationMetadata(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	other, err := session.LockCreation(s.config.AuthorityDir, "other")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	holder, err := openCreationDirectory(s.operationStore.directory)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	held := make(chan struct{})
	runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error {
		select {
		case <-held:
			return nil
		default:
		}
		if err := unix.Flock(int(holder.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return err
		}
		close(held)
		return nil
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := s.handoffManagedNew(ctx, managedTestRequestID, input, runtime)
		done <- err
	}()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("did not reach metadata contention: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("did not reach metadata contention")
	}
	// The outer handoff has no more waits before it attempts the held flock.
	time.Sleep(120 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled metadata wait: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		_ = unix.Flock(int(holder.Fd()), unix.LOCK_UN)
		<-done
		t.Error("canceled owner remained in metadata wait")
	}
	slug, err := creationDestination(input.CustomName, input.Date)
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{s.preparationPath(managedTestRequestID, false), s.creationPath(slug)} {
		if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("canceled acceptance wrote %s: %v", absent, err)
		}
	}
}

func TestManagedNewColdReservationWithoutReceiptStaysHeld(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	s.preparationSync = func(directory string) error {
		if directory == s.preparationDirectory(false) {
			return errors.New("fixture interruption confirming the first reservation link")
		}
		return syncPreparationDirectory(directory)
	}
	if _, grant, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime); grant != nil ||
		!errors.Is(err, errPreparationPersistenceUnconfirmed) {
		t.Fatalf("interrupted reservation link = %v, %v", grant, err)
	}
	record, err := s.readManagedPreparation(managedTestRequestID)
	if err != nil || record.State != "running" || record.Phase != "reserving" {
		t.Fatalf("interrupted original reservation = %+v, %v", record, err)
	}
	if _, err := os.Lstat(s.creationPath(record.Slug)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interruption published a schema-6 receipt: %v", err)
	}

	path := s.preparationPath(record.RequestID, false)
	expected, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	config := s.config
	s.Close()
	s = reopenManagedNewServer(t, config)
	if _, grant, err := s.handoffManagedNew(t.Context(), record.RequestID, input, runtime); grant != nil || !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("cold reserved-only replay = %v, %v", grant, err)
	}
	assertManagedNewFile(t, path, expected)
	for _, absent := range []string{s.creationPath(record.Slug), runtime.HostStateRoot} {
		if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("retry wrote %s: %v", absent, err)
		}
	}
	if _, err := s.installCreationLocked(creationRequest{Kind: "new", Slug: record.Slug}, "", "", false); err == nil ||
		!strings.Contains(err.Error(), "accepted request") {
		t.Fatalf("ordinary direct install bypassed same-process reservation: %v", err)
	}
	config.EnableInternalSnajpagentCreation = false
	if candidate, err := New(config); err == nil {
		candidate.Close()
		t.Fatal("disabled startup accepted managed schema 4")
	}
	assertManagedNewFile(t, path, expected)
}

func TestManagedNewColdDaybreakReservationStaysHeld(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	record, _, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
	if err != nil {
		t.Fatal(err)
	}
	path, receiptPath := s.preparationPath(record.RequestID, false), s.creationPath(record.Slug)
	original, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	config := s.config
	s.Close()

	// Model an unsupported record with internally consistent snapshot digests.
	record.Snapshot.Input.Daybreak = true
	record.InputDigest = versionedPreparationDigest(record.Snapshot.Input, record.InputVersion)
	record.SnapshotDigest = preparationDigest(record.Snapshot)
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if reopened, err := New(config); err == nil {
		reopened.Close()
		t.Fatal("cold startup admitted Daybreak for managed New")
	} else if !strings.Contains(err.Error(), "managed New preparation input changed") {
		t.Fatalf("unexpected cold refusal: %v", err)
	}
	assertManagedNewFile(t, path, raw)
	assertManagedNewFile(t, receiptPath, original)
	if _, err := os.Stat(runtime.HostStateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cold validation reached host state: %v", err)
	}
}

func reopenManagedNewServer(t *testing.T, config Config) *Server {
	t.Helper()
	s, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func assertManagedNewFile(t *testing.T, path string, expected []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, expected) {
		t.Fatalf("record changed at %s: %v", path, err)
	}
}

func TestManagedNewPrivateWorkerAndHistoricalReplay(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	worker := newSnajpagentCompositionPeer()
	runtime.host = worker
	ctx := t.Context()
	child := filepath.Join(s.config.PackageRoot, "libexec", "workspace-portal", "dev-session")
	if err := os.MkdirAll(filepath.Dir(child), 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("../../../libexec/dev-session")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SNAJPAGENT_MANAGED_TEST_RUBY", source)
	trackingLog := filepath.Join(t.TempDir(), "tracking-log")
	t.Setenv("SNAJPAGENT_MANAGED_TRACKING_LOG", trackingLog)
	if err := os.WriteFile(child, []byte("#!/bin/sh\nprintf 'tracking\\n' >> \"$SNAJPAGENT_MANAGED_TRACKING_LOG\"\nexec ruby \"$SNAJPAGENT_MANAGED_TEST_RUBY\" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	registrationCount := 0
	runtime.PackageRoot = func(_ context.Context, root, app string, register bool) error {
		if !register {
			return nil
		}
		registrationCount++
		return os.Symlink(app, root)
	}
	done := make(chan error, 1)
	var accepted snajpagentCreationReceipt
	runtime.verifyOwner = func(_ context.Context, dotdir, _ string, owner ownerlaunch.Owner) error {
		if owner != worker.owner {
			return sessionlaunch.ErrConflict
		}
		directory := filepath.Join(dotdir, "sessions", owner.SessionID)
		if _, err := os.Stat(directory); err == nil {
			return nil
		}
		if err := os.MkdirAll(directory, 0700); err != nil {
			return err
		}
		record, err := s.readManagedPreparation(managedTestRequestID)
		if err != nil {
			return err
		}
		accepted = record.managedReceipt()
		operation := accepted.Request.InitialInput.OperationID
		startSnajpagentNewRuntimePeer(t, directory, done, func(w *initialInputWirePeer, index int) error {
			if err := w.hello(owner.SessionID, owner.InstanceID); err != nil {
				return err
			}
			final := initialInputFrame{"type": "result", "id": operation, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0}
			switch index {
			case 0:
				if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
					return err
				}
				if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
					return err
				}
				return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": operation, "text": strings.TrimSpace(input.RawPrompt)}, final)
			case 1:
				return w.exchange(initialInputFrame{"type": "receipt", "id": operation}, initialInputFrame{"type": "result", "id": operation, "status": "unknown"})
			case 2:
				return w.exchange(initialInputFrame{"type": "receipt", "id": operation}, final)
			default:
				return fmt.Errorf("unexpected native connection %d", index)
			}
		})
		return nil
	}
	status, err := s.executeManagedNew(ctx, managedTestRequestID, input, runtime)
	if !errors.Is(err, sessionlaunch.ErrHeld) || status.State != "paused" || status.ReceiptID != accepted.ReceiptID {
		t.Fatalf("unproved original input = %+v, %v", status, err)
	}
	policyCalls := 0
	runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error {
		policyCalls++
		return sessionlaunch.ErrHeld
	}
	status, err = s.executeManagedNew(ctx, managedTestRequestID, input, runtime)
	if err != nil || status.State != "ready" || status.ReceiptID != accepted.ReceiptID ||
		worker.started != 1 || worker.workersStarted != 1 || registrationCount != 1 || policyCalls != 0 {
		t.Fatalf("private operation = %+v, %v; host=%d worker=%d registration=%d", status, err, worker.started, worker.workersStarted, registrationCount)
	}
	awaitInitialInputPeer(t, done)
	records := map[string][]byte{}
	for _, path := range []string{trackingLog, s.preparationPath(managedTestRequestID, false), s.creationPath(status.Slug)} {
		records[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := string(records[trackingLog]); got != "tracking\ntracking\n" {
		t.Fatalf("issued retry replayed tracking preparation: %q", got)
	}
	config := s.config
	s.Close()
	s = reopenManagedNewServer(t, config)
	runtime.verifyOwner = func(context.Context, string, string, ownerlaunch.Owner) error {
		t.Fatal("historical replay contacted the owner")
		return sessionlaunch.ErrHeld
	}
	runtime.PackageRoot = nil
	runtime.managedPolicy = nil
	if replay, err := s.executeManagedNew(ctx, managedTestRequestID, input, runtime); err != nil || replay != status {
		t.Fatalf("historical replay = %+v, %v", replay, err)
	}
	authorityCalls := 0
	s.config.SnajpagentNew = &SnajpagentNewServices{
		HostStateRoot: runtime.HostStateRoot,
		CheckAuthority: func(context.Context) error {
			authorityCalls++
			return nil
		},
	}
	if ready, err := s.inspectManagedNew(ctx, managedTestRequestID, status.ReceiptID, runtime); err != nil || ready.State != "ready" {
		t.Fatalf("authorized Ready status = %s, %v", ready.State, err)
	}
	for _, cut := range []int{1, 2} {
		authorityCalls = 0
		s.config.SnajpagentNew.CheckAuthority = func(context.Context) error {
			authorityCalls++
			if authorityCalls >= cut {
				return sessionlaunch.ErrHeld
			}
			return nil
		}
		if ready, err := s.inspectManagedNew(ctx, managedTestRequestID, status.ReceiptID, runtime); !errors.Is(err, sessionlaunch.ErrHeld) || ready.State == "ready" {
			t.Errorf("Ready survived authority loss at sample %d: %s, %v", cut, ready.State, err)
		}
	}
	maintenanceDir := filepath.Join(s.config.UserStateRoot, "maintenance")
	if err := os.Mkdir(maintenanceDir, 0700); err != nil {
		t.Fatal(err)
	}
	startup := filepath.Join(maintenanceDir, "startup.json")
	for _, cut := range []int{1, 2} {
		authorityCalls = 0
		s.config.SnajpagentNew.CheckAuthority = func(context.Context) error {
			authorityCalls++
			if authorityCalls == cut {
				return os.WriteFile(startup, []byte(`{}`), 0600)
			}
			return nil
		}
		if ready, err := s.inspectManagedNew(ctx, managedTestRequestID, status.ReceiptID, runtime); err == nil || ready.State == "ready" {
			t.Errorf("Ready survived maintenance hold at sample %d: %s, %v", cut, ready.State, err)
		}
		if err := os.Remove(startup); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range records {
		assertManagedNewFile(t, path, data)
	}
}

type managedNewProcessFixture struct {
	Workspace, Authority, Profile, UserState, Transition, App, Runtime, Name, Request string
	Registration, Socket, DevSession                                                  string
}

func TestManagedNewReservationAcrossProcesses(t *testing.T) {
	for _, race := range []string{"same request different slug", "different request same slug"} {
		t.Run(race, func(t *testing.T) {
			s, input, runtime := managedNewFixture(t)
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			fixture := managedNewProcessFixture{
				Workspace: s.config.Workspace, Authority: s.config.AuthorityDir, Profile: s.config.HostProfile,
				UserState: s.config.UserStateRoot, Transition: s.config.TransitionLock, App: runtime.AppStorePath,
				Runtime: runtime.HostStateRoot, Name: input.CustomName, Request: managedTestRequestID,
				Registration: s.config.RegistrationMarker, Socket: s.config.CodexSocket, DevSession: s.config.DevSession,
			}
			start := func(in managedNewProcessFixture) (*exec.Cmd, io.WriteCloser, *bufio.Scanner) {
				t.Helper()
				data, err := json.Marshal(in)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				t.Cleanup(cancel)
				cmd := exec.CommandContext(ctx, executable, "-test.run=^TestManagedNewReservationProcess$")
				cmd.Env = append(os.Environ(), "SNAJP_MANAGED_NEW_TEST_PROCESS="+string(data))
				cmd.Stderr = os.Stderr
				gate, err := cmd.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				out, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if cmd.ProcessState == nil {
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
					}
				})
				return cmd, gate, bufio.NewScanner(out)
			}
			read := func(scanner *bufio.Scanner, want string) {
				t.Helper()
				if !scanner.Scan() || scanner.Text() != want {
					t.Fatalf("child got %q, wanted %q", scanner.Text(), want)
				}
			}
			first, firstGate, firstOut := start(fixture)
			read(firstOut, "before publish")
			if race == "same request different slug" {
				fixture.Name = "other"
			} else {
				fixture.Request = "99999999-9999-4999-8999-999999999999"
			}
			second, secondGate, secondOut := start(fixture)
			if race == "same request different slug" {
				read(secondOut, "before publish")
			} else {
				read(secondOut, "held")
			}
			if err := firstGate.Close(); err != nil {
				t.Fatal(err)
			}
			read(firstOut, "won")
			if err := first.Wait(); err != nil {
				t.Fatal(err)
			}
			if race == "same request different slug" {
				if err := secondGate.Close(); err != nil {
					t.Fatal(err)
				}
				read(secondOut, "held")
			}
			if err := second.Wait(); err != nil {
				t.Fatal(err)
			}
			pending, err := os.ReadDir(s.preparationDirectory(false))
			if err != nil || len(pending) != 1 {
				t.Fatalf("exclusive publication yielded %d reservations: %v", len(pending), err)
			}
			receipts, err := os.ReadDir(s.creationDirectory())
			if err != nil || len(receipts) != 1 {
				t.Fatalf("exclusive publication yielded %d receipts: %v", len(receipts), err)
			}
		})
	}
}

func TestManagedNewReservationProcess(t *testing.T) {
	data := os.Getenv("SNAJP_MANAGED_NEW_TEST_PROCESS")
	if data == "" {
		t.Skip("subprocess fixture")
	}
	var f managedNewProcessFixture
	if err := json.Unmarshal([]byte(data), &f); err != nil {
		t.Fatal(err)
	}
	s := reopenManagedNewServer(t, Config{
		Workspace: f.Workspace, WorkspaceName: "example", BaseURL: "https://workspace.example.test",
		AuthorityDir: f.Authority, TransitionLock: f.Transition, UserStateRoot: f.UserState, PackageRoot: f.App, HostProfile: f.Profile,
		RegistrationMarker: f.Registration, CodexSocket: f.Socket, DevSession: f.DevSession,
		Logger: log.New(io.Discard, "", 0), EnableInternalSnajpagentCreation: true,
		CheckWorkspaceRegistration: func(context.Context, string, string) error { return nil },
	})
	runtime := managedNewFixtureRuntime(f.App, f.Runtime)
	waiting := true
	runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error {
		if !waiting {
			return nil
		}
		waiting = false
		fmt.Println("before publish")
		_, err := io.Copy(io.Discard, os.Stdin)
		return err
	}
	_, grant, err := s.handoffManagedNew(t.Context(), f.Request, managedNewFixtureInput(f.Name), runtime)
	if err != nil && grant == nil {
		fmt.Println("held")
		return
	}
	if err != nil || grant == nil {
		t.Fatalf("unexpected child result: %v, %v", grant, err)
	}
	fmt.Println("won")
}
