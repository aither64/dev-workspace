//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestSnajpagentMemberStagesAndRevivesOriginalIRCConfig(t *testing.T) {
	s, _, receipt, _ := snajpagentTextCompositionFixture(t)
	receipt.Request.Profile, receipt.Request.HostProvider = providerconfig.Gateway, "fixture-gateway"
	installed, config, _ := installedWorkerFixture(t, s, receipt.Request)
	installed.GatewayTurns = GatewayTurnsWrite
	s.config.SnajpagentNew = installed
	config.GatewayExactTokenCountOff = true
	role := agentteams.Role{Model: config.Primary.Model.ID, Effort: config.Primary.Model.Effort,
		Behavior: "implementer", Purpose: "implementation", Instructions: "Implement the fixture.", Access: "workspace_write"}
	catalog := &agentteams.Catalog{CatalogDigest: strings.Repeat("a", 64), DefaultTeam: "fixture",
		Teams: map[string]agentteams.Team{"fixture": {Roles: map[string]agentteams.Role{"implementer": role}}}}
	_, tool, err := supervisor.MemberReportTool(role.Instructions)
	if err != nil {
		t.Fatal(err)
	}
	scope := s.snajpagentHistoryScope(receipt.Request.Slug)
	member := teamruntime.SnajpagentRosterMember{
		Selection: teamruntime.MemberSpec{Address: "implementer0", Role: "implementer", Model: role.Model, Effort: role.Effort,
			Behavior: role.Behavior, Purpose: role.Purpose, Instructions: role.Instructions, Access: role.Access},
		AddID: "12345678-1234-4234-8234-123456789012", Incarnation: strings.Repeat("b", 64),
		CatalogDigest: catalog.CatalogDigest, PackageRoot: s.config.PackageRoot,
		ExecutionAccess: "full_access", ToolPolicyDigest: tool,
	}
	legacy, err := providerconfig.Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := providerconfig.PrepareFixedGateway(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		base, other []byte
	}{
		{"original two-profile projection", legacy.INI, fixed},
		{"gateway-only projection", fixed, legacy.INI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := member
			ini := snajpagentTeamIRCConfig(tc.base, member.Incarnation)
			member.ConfigDigest = planDigest(string(ini))
			launch := supervisor.WorkerLaunchProjection{
				Config: ini, Native: ownerlaunch.Request{ConfigDigest: member.ConfigDigest, AuthDirectory: installed.AuthDirectory},
				Request: supervisor.WorkerRequest{Member: member.Selection.Address, AddID: member.AddID, MemberIncarnation: member.Incarnation,
					WorkingDirectory: filepath.Join(scope.Workspace, "work", scope.Slug), ConfigDigest: member.ConfigDigest,
					IRCControl: true, ManagedNewV1: strings.Repeat("c", 64), HostToolSHA256: tool},
			}
			dir := filepath.Join(t.TempDir(), "member")
			path := filepath.Join(dir, "config.ini")
			if err := s.stageSnajpagentMemberConfig(t.Context(), dir, member); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, ini) {
				t.Fatalf("staging changed the committed member config: %v", err)
			}
			if err := s.checkSnajpagentResumeMemberLaunch(t.Context(), scope, catalog, s.config.PackageRoot, member, launch, snajpagentCreationReceipt{}); err != nil {
				t.Fatalf("exact original member config did not pass restoration proof: %v", err)
			}
			crossed := launch
			crossed.Config = snajpagentTeamIRCConfig(tc.other, member.Incarnation)
			if err := s.checkSnajpagentResumeMemberLaunch(t.Context(), scope, catalog, s.config.PackageRoot, member, crossed, snajpagentCreationReceipt{}); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("member restoration accepted the other valid projection: %v", err)
			}
			for _, retainedApp := range []string{t.TempDir(), t.TempDir()} {
				retained := member
				retained.PackageRoot = retainedApp
				if err := s.checkSnajpagentResumeMemberLaunch(t.Context(), scope, catalog, retainedApp, retained, launch, snajpagentCreationReceipt{}); err != nil {
					t.Fatalf("member on the retained writer under another profile: %v", err)
				}
				if err := s.checkSnajpagentResumeMemberLaunch(t.Context(), scope, catalog, retainedApp, member, launch, snajpagentCreationReceipt{}); !errors.Is(err, sessionlaunch.ErrHeld) {
					t.Fatalf("member on the profile instead of the retained writer: %v", err)
				}
			}
			changed := member
			changed.Incarnation = strings.Repeat("d", 64)
			if err := s.stageSnajpagentMemberConfig(t.Context(), dir, changed); !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) {
				t.Fatalf("member staging accepted another IRC identity under the frozen digest: %v", err)
			}
			if err := os.WriteFile(path, crossed.Config, 0600); err != nil {
				t.Fatal(err)
			}
			if err := s.stageSnajpagentMemberConfig(t.Context(), dir, member); err == nil {
				t.Fatal("member staging accepted a different existing config")
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, crossed.Config) {
				t.Fatalf("member staging rewrote a contradictory config: %v", err)
			}
		})
	}
}

func TestSnajpagentManagedResumeCommandAdmitsRetainedReceipt(t *testing.T) {
	app := "/nix/store/" + strings.Repeat("a", 32) + "-fixture"
	f, _ := newRetainedForkArchiveFixture(t, app)
	record, _, _ := writeTerminalSnajpagentArchiveFixture(t, f, true)
	digest, err := snajpagentArchiveDigest(record)
	if err != nil {
		t.Fatal(err)
	}
	f.lock(t)
	scope := f.audience.receipt
	operation := planDigest("confirmed revive")
	// Match the CLI boundary: Ruby has saved the archive-bound runtime
	// intent and hands Go the locks plus its configured admission checks.
	progress, err := json.Marshal(map[string]any{
		"schema": 7, "workspace": scope.Workspace, "slug": scope.Slug,
		"operation_id": operation, "phase": "runtime_starting", "lifecycle": "archived",
		"retained_thread_id": nil, "archive_operation_id": record.OperationID,
		"snajpagent_archive_sha256": digest, "snajpagent_tracking_local": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	locks := filepath.Join(scope.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(locks, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locks, scope.Slug+".revive.json"), progress, 0o600); err != nil {
		t.Fatal(err)
	}
	config := f.server.config
	config.SnajpagentNew = &SnajpagentNewServices{
		HostStateRoot: f.services.hostRoot, HostHelper: filepath.Join(app, "bin", "workspace-snajpagent-host"),
		ManagedSessionV1: true,
		CheckAuthority:   func(ctx context.Context) error { return ctx.Err() },
		CheckHistoryPair: func(ctx context.Context) error { return ctx.Err() },
	}
	path := f.server.creationPath(scope.Slug)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, present := range []bool{false, true} {
		if !present {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		checks := 0
		_, err := ResumeSnajpagentArchivedLead(t.Context(), SnajpagentManagedResumeOptions{
			Config: config, Slug: scope.Slug, ArchiveOperationID: record.OperationID, OperationID: operation,
			Transition: f.access.locks.transition, Creation: f.access.locks.creation, Runtime: f.access.locks.runtime,
			Check: func(context.Context) error {
				checks++
				if checks == 2 {
					return sessionlaunch.ErrHeld // Withdraw just after validating the receipt and removal epoch.
				}
				return nil
			},
		})
		wantChecks := 1
		if present {
			wantChecks = 2
		}
		if !errors.Is(err, sessionlaunch.ErrHeld) || checks != wantChecks {
			t.Fatalf("receipt present=%v: got %d checks and %v, want %d checks and a held command", present, checks, err, wantChecks)
		}
	}
}

func TestSnajpagentManagedResumeCutBindsPreparedCoverage(t *testing.T) {
	initial := strings.Repeat("1", 32)
	watermark := sessionview.DirectWatermark{Sequence: 42, End: 8192, SHA256: strings.Repeat("a", 64)}
	request := sessionview.PrepareShutdownRequest{Owner: sessionview.Identity{
		SessionID: strings.Repeat("2", 32), InstanceID: strings.Repeat("3", 32),
	}, RequestID: strings.Repeat("4", 32), Generation: 7, Watermark: watermark}
	record := SnajpagentArchiveRecord{Sample: SnajpagentArchiveSample{
		InitialRequestID: initial, InitialSequence: 1,
		Journal: ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2},
			Journal:   ownerlaunch.JournalFileID{Device: 5, Inode: 6},
			Sequence:  watermark.Sequence, End: watermark.End, SHA256: watermark.SHA256,
		}, Lock: ownerlaunch.JournalFileID{Device: 3, Inode: 4}},
	}, Request: request}
	proof := sessionview.PrepareShutdownProof{Watermark: watermark, DirectCovered: true,
		InitialSequence: 1, InitialRequestID: initial}
	record.Receipt = &sessionview.PrepareShutdownReceipt{Request: request, Status: sessionview.Prepared,
		Scoped: true, Proof: proof}
	want := "1:2:3:4:5:6:42:8192:" + strings.Repeat("a", 64) + ":1:" + initial
	cut, err := snajpagentManagedResumeCut(record, supervisor.WorkerRequest{})
	if err != nil || cut != want || !ownerlaunch.ValidResumeCut(cut) {
		t.Fatalf("gateway resume cut = %q, %v", cut, err)
	}

	record.Receipt.Proof.AuthRevision = strings.Repeat("b", 32) + ".7.8.9.10"
	if _, err := snajpagentManagedResumeCut(record, supervisor.WorkerRequest{}); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatal("the fixed lane accepted a selectable cut", err)
	}
	cut, err = snajpagentManagedResumeCut(record, supervisor.WorkerRequest{AllowPrimarySelection: true})
	if err != nil || cut != want+":"+record.Receipt.Proof.AuthRevision || !ownerlaunch.ValidResumeCut(cut) {
		t.Fatalf("mixed resume cut = %q, %v", cut, err)
	}
	for _, daybreak := range []bool{false, true} {
		direct := record
		direct.Sample.NativeDirect, direct.Sample.PrimaryDaybreak = true, daybreak
		worker := supervisor.WorkerRequest{NativeDirect: true, PrimaryDaybreak: daybreak}
		cut, err := snajpagentManagedResumeCut(direct, worker)
		if err != nil || cut != want+":"+record.Receipt.Proof.AuthRevision || !ownerlaunch.ValidResumeCut(cut) {
			t.Fatalf("fixed direct Resume cut (Daybreak %t) = %q, %v", daybreak, cut, err)
		}
		if _, err := snajpagentManagedResumeCut(direct, supervisor.WorkerRequest{NativeDirect: true, PrimaryDaybreak: !daybreak}); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatal("direct Resume accepted changed Daybreak consent", err)
		}
	}

	for _, change := range []func(*sessionview.PrepareShutdownProof){
		func(p *sessionview.PrepareShutdownProof) { p.DirectCovered = false },
		func(p *sessionview.PrepareShutdownProof) { p.InitialSequence++ },
		func(p *sessionview.PrepareShutdownProof) { p.InitialRequestID = strings.Repeat("9", 32) },
		func(p *sessionview.PrepareShutdownProof) { p.AuthRevision = "" },
		func(p *sessionview.PrepareShutdownProof) { p.Watermark.End++ },
	} {
		changed := record
		receipt := *record.Receipt
		changed.Receipt = &receipt
		change(&changed.Receipt.Proof)
		if _, err := snajpagentManagedResumeCut(changed, supervisor.WorkerRequest{AllowPrimarySelection: true}); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("invalid prepared proof accepted: %+v, %v", changed.Receipt.Proof, err)
		}
	}
}

func TestSnajpagentResumeBindsQualifiedLeadIRCToFrozenProviderMenu(t *testing.T) {
	for _, tc := range []struct {
		name                                  string
		fixedGateway, selectable, currentMenu bool
	}{
		{name: "original fixed gateway"},
		{name: "gateway-only IRC", fixedGateway: true},
		{name: "retained gateway with a new menu", currentMenu: true},
		{name: "selectable gateway and subscription", selectable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, _, receipt, _ := snajpagentTextCompositionFixture(t)
			receipt.Request.Profile, receipt.Request.HostProvider, receipt.Request.AutomaticGoal = providerconfig.Gateway, "fixture-gateway", false
			receipt.Snajpagent.IRCControlVersion = 1
			installed, config, _ := installedWorkerFixture(t, fixture, receipt.Request)
			installed.GatewayTurns = GatewayTurnsWrite
			installed.CheckHistoryPair = func(ctx context.Context) error { return ctx.Err() }
			installed.CheckTeam = installed.CheckHistoryPair
			config.GatewayExactTokenCountOff = true
			var base []byte
			if tc.selectable || tc.currentMenu {
				menu := testSnajpagentSelectionMenu()
				menu.Initial = config.Primary
				gateway := &menu.Profiles[0]
				gateway.HostProvider, gateway.KeyFile = installed.GatewayProvider, config.GatewayKeyFile
				gateway.BaseURL = strings.TrimRight(config.GatewayBaseURL, "/")
				gateway.EndpointSHA256 = planDigest(gateway.BaseURL)
				gateway.Models = []providerconfig.LaunchModel{{ID: config.Primary.Model.ID, Efforts: []string{config.Primary.Model.Effort}}}
				installed.SelectionMenu = &menu
				installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
					if !tc.selectable {
						t.Error("the original fixed launch sampled subscription enrollment")
						return EnrollmentExpired, nil
					}
					return EnrollmentValid, nil
				}
			}
			if tc.selectable {
				prepared, err := providerconfig.PrepareSelectable(config, *installed.SelectionMenu)
				if err != nil {
					t.Fatal(err)
				}
				base = prepared.INI
			} else if tc.fixedGateway {
				var err error
				base, err = providerconfig.PrepareFixedGateway(config)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				prepared, err := providerconfig.Prepare(config)
				if err != nil {
					t.Fatal(err)
				}
				base = prepared.INI
			}
			ini := snajpagentTeamIRCConfig(base, receipt.Snajpagent.LeadIncarnation)
			receipt.Snajpagent.ConfigDigest = planDigest(string(ini))
			raw, err := receipt.encode()
			if err != nil {
				t.Fatal(err)
			}
			path := fixture.creationPath(receipt.Request.Slug)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			webConfig := fixture.config
			webConfig.SnajpagentNew = installed
			server := Server{config: webConfig}
			scope := server.snajpagentHistoryScope(receipt.Request.Slug)
			sample := SnajpagentArchiveSample{ReceiptID: receipt.ReceiptID, ReceiptSHA256: planDigest(string(raw)), InitialRequestID: receipt.operationID()}
			commitment, err := receipt.managedCommitment()
			if err != nil {
				t.Fatal(err)
			}
			launch := supervisor.WorkerLaunchProjection{Config: ini, Request: supervisor.WorkerRequest{
				Member: "lead", ManagedNewV1: commitment, ConfigDigest: receipt.Snajpagent.ConfigDigest,
				IRCControl: true, AllowPrimarySelection: tc.selectable}}
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, launch); err != nil {
				t.Fatal("the qualified original lead launch was held", err)
			}
			changed := launch
			changed.Request.AllowPrimarySelection = !tc.selectable
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("a replacement switched its original proof lane", err)
			}
			changed = launch
			changed.Config = base
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("a replacement dropped the frozen IRC configuration", err)
			}
			changed = launch
			changed.Request.ManagedNewV1 = strings.Repeat("a", 64)
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("a replacement changed the original input commitment", err)
			}
			if tc.selectable {
				installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) { return EnrollmentExpired, nil }
				if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, launch); !errors.Is(err, sessionlaunch.ErrHeld) {
					t.Fatal("selectable replacement passed without current enrollment", err)
				}
			}
			installed.CheckTeam = nil
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, launch); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("an unqualified pair admitted the IRC descriptor", err)
			}
		})
	}
}

func TestSnajpagentColdFixedGatewayEnrollment(t *testing.T) {
	f, ini := retainedFullComposerFixtureWithConfig(t)
	s, scope := f.server, f.audience.receipt
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil {
		t.Fatal(err)
	}
	installed := s.config.SnajpagentNew
	config, err := s.installedSnajpagentSelection(receipt.Request)
	if err != nil {
		t.Fatal(err)
	}
	launch := supervisor.WorkerLaunchProjection{
		Config: ini, Request: newSnajpagentLaunchSpec(receipt, snajpagentNewRuntime{installedWeb: true}).Worker,
	}
	launch.Predecessor.Host.Descriptor.AppStorePath = installed.PairedWriter.PackageRoot
	sample := SnajpagentArchiveSample{ReceiptID: receipt.ReceiptID, ReceiptSHA256: planDigest(string(raw)), InitialRequestID: receipt.operationID()}
	for _, tc := range []struct {
		state        EnrollmentState
		cold, revive bool
	}{
		{EnrollmentValid, true, true},
		{EnrollmentRefreshDue, true, false},
		{EnrollmentExpired, true, false},
		{EnrollmentAbsent, false, false},
		{EnrollmentUnknown, false, false},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			installed.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
				return tc.state, ctx.Err()
			}
			var logs bytes.Buffer
			trace := snajpagentColdSourceTrace{stage: "lead_launch_admission"}
			err := s.checkSnajpagentRetainedLaunch(t.Context(), scope, sample, launch, false, true, &trace)
			if (err == nil) != tc.cold {
				t.Fatalf("changed-boot admission = %v", err)
			}
			trace.logFailure(log.New(&logs, "", 0), time.Second, err)
			want := ""
			if !tc.cold {
				want = "snajpagent_cold_source stage=lead_enrollment_verdict class=held elapsed_ms=1000\n"
			}
			if logs.String() != want {
				t.Fatal("native time verdict did not record the expected diagnostic")
			}
			if err := s.checkSnajpagentResumeLaunch(t.Context(), scope, sample, launch); (err == nil) != tc.revive {
				t.Fatalf("ordinary Revive admission = %v", err)
			}
		})
	}
	installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
		return EnrollmentUnknown, errors.New("private-canary")
	}
	trace := snajpagentColdSourceTrace{stage: "lead_launch_admission"}
	var logs bytes.Buffer
	err = s.checkSnajpagentRetainedLaunch(t.Context(), scope, sample, launch, false, true, &trace)
	trace.logFailure(log.New(&logs, "", 0), time.Second, err)
	if !errors.Is(err, sessionlaunch.ErrHeld) ||
		logs.String() != "snajpagent_cold_source stage=lead_enrollment_observation class=held elapsed_ms=1000\n" {
		t.Fatal("opaque native observation failure changed admission or its diagnostic")
	}
	t.Run("prepublication read deadline alone is retryable", func(t *testing.T) {
		ctx := t.Context()
		lead, err := s.openProtectedHistoryLead(ctx, scope)
		if err != nil {
			t.Fatal(err)
		}
		prior := lead.custody
		lead.release()
		writeProtectedHistoryWorkerLaunch(t, prior, installed.AuthDirectory, ini)
		a := &snajpagentColdAdmission{
			scope: scope, original: prior, receipt: receipt,
			proof: SnajpagentReceiptAdmission{ExpectedReceiptSHA256: sample.ReceiptSHA256},
		}
		host := hostcontroller.ColdObservation{Predecessor: prior.Running.InvocationRef, CurrentBootID: "dfc8da99-6c8c-47b6-9ed8-7a8a10b1a670"}
		check := func(ctx context.Context) error { return ctx.Err() }
		recovery := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "recovery")

		for _, tc := range []struct {
			name  string
			cause error
			state EnrollmentState
		}{
			{"child deadline", errors.Join(errors.New("private-canary"), context.DeadlineExceeded), EnrollmentUnknown},
			{"opaque refusal on fresh pass", errors.New("private-canary"), EnrollmentUnknown},
			{"canceled observation", context.Canceled, EnrollmentUnknown},
			{"absent enrollment", nil, EnrollmentAbsent},
		} {
			t.Run(tc.name, func(t *testing.T) {
				samples := 0
				installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
					samples++
					return tc.state, tc.cause
				}
				trace := snajpagentColdSourceTrace{}
				plan, err := s.proveSnajpagentColdPlan(ctx, a, prior, host, check, &trace)
				if plan != nil || !errors.Is(err, sessionlaunch.ErrHeld) || samples != 1 || ctx.Err() != nil {
					t.Fatalf("Cold proof escaped the passive enrollment gate: %v, samples=%d, stage=%s", err, samples, trace.stage)
				}
				wantDeadline := errors.Is(tc.cause, context.DeadlineExceeded)
				if errors.Is(err, context.DeadlineExceeded) != wantDeadline || strings.Contains(err.Error(), "private-canary") {
					t.Fatalf("Cold deadline classification: %v", err)
				}
				if _, err := os.Lstat(recovery); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("Cold failure published a recovery source")
				}
				if err := s.checkSnajpagentResumeLaunch(ctx, scope, sample, launch); !errors.Is(err, sessionlaunch.ErrHeld) ||
					errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Revive adopted Cold retry eligibility: %v", err)
				}
			})
		}
		t.Run("crossed receipt never samples enrollment", func(t *testing.T) {
			crossed := *a
			crossed.proof.ExpectedReceiptSHA256 = strings.Repeat("0", 64)
			installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
				t.Fatal("crossed receipt reached native enrollment")
				return EnrollmentUnknown, context.DeadlineExceeded
			}
			trace := snajpagentColdSourceTrace{}
			if plan, err := s.proveSnajpagentColdPlan(ctx, &crossed, prior, host, check, &trace); plan != nil ||
				!errors.Is(err, sessionlaunch.ErrHeld) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("crossed receipt acquired retry eligibility: %v", err)
			}
		})
	})
	installed.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
		return EnrollmentExpired, ctx.Err()
	}
	if err := os.Truncate(config.GatewayKeyFile, 0); err != nil {
		t.Fatal(err)
	}
	trace = snajpagentColdSourceTrace{stage: "lead_launch_admission"}
	if err := s.checkSnajpagentRetainedLaunch(t.Context(), scope, sample, launch, false, true, &trace); err == nil {
		t.Fatal("an unreadable gateway key qualified the expired team for discovery")
	}
	if trace.stage != "lead_gateway" {
		t.Fatal("gateway refusal was conflated with native enrollment")
	}
	if err := installed.checkFixedFallbackProvider(t.Context(), launch.Request, receipt); err == nil {
		t.Fatal("an unusable gateway key qualified the expired team for issue")
	}
}
