//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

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
	cut, err := snajpagentManagedResumeCut(record, false)
	if err != nil || cut != want || !ownerlaunch.ValidResumeCut(cut) {
		t.Fatalf("gateway resume cut = %q, %v", cut, err)
	}

	record.Receipt.Proof.AuthRevision = strings.Repeat("b", 32) + ".7.8.9.10"
	if _, err := snajpagentManagedResumeCut(record, false); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatal("the fixed lane accepted a selectable cut", err)
	}
	cut, err = snajpagentManagedResumeCut(record, true)
	if err != nil || cut != want+":"+record.Receipt.Proof.AuthRevision || !ownerlaunch.ValidResumeCut(cut) {
		t.Fatalf("mixed resume cut = %q, %v", cut, err)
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
		if _, err := snajpagentManagedResumeCut(changed, true); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("invalid prepared proof accepted: %+v, %v", changed.Receipt.Proof, err)
		}
	}
}

func TestSnajpagentResumeBindsQualifiedLeadIRCToFrozenProviderMenu(t *testing.T) {
	for _, selectable := range []bool{false, true} {
		name := "fixed gateway"
		if selectable {
			name = "selectable gateway and subscription"
		}
		t.Run(name, func(t *testing.T) {
			fixture, _, receipt, _ := snajpagentTextCompositionFixture(t)
			receipt.Request.Profile, receipt.Request.HostProvider, receipt.Request.AutomaticGoal = providerconfig.Gateway, "fixture-gateway", false
			receipt.Snajpagent.IRCControlVersion = 1
			installed, config, _ := installedWorkerFixture(t, fixture, receipt.Request)
			installed.GatewayTurns = GatewayTurnsWrite
			installed.CheckHistoryPair = func(ctx context.Context) error { return ctx.Err() }
			installed.CheckTeam = installed.CheckHistoryPair
			config.GatewayExactTokenCountOff = true
			var prepared providerconfig.Prepared
			var err error
			if selectable {
				menu := testSnajpagentSelectionMenu()
				menu.Initial = config.Primary
				gateway := &menu.Profiles[0]
				gateway.HostProvider, gateway.KeyFile = installed.GatewayProvider, config.GatewayKeyFile
				gateway.BaseURL = strings.TrimRight(config.GatewayBaseURL, "/")
				gateway.EndpointSHA256 = planDigest(gateway.BaseURL)
				gateway.Models = []providerconfig.LaunchModel{{ID: config.Primary.Model.ID, Efforts: []string{config.Primary.Model.Effort}}}
				installed.SelectionMenu = &menu
				installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) { return EnrollmentValid, nil }
				prepared, err = providerconfig.PrepareSelectable(config, menu)
			} else {
				prepared, err = providerconfig.Prepare(config)
			}
			if err != nil {
				t.Fatal(err)
			}
			ini := snajpagentTeamIRCConfig(prepared.INI, receipt.Snajpagent.LeadIncarnation)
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
				IRCControl: true, AllowPrimarySelection: selectable}}
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, launch); err != nil {
				t.Fatal("the qualified original lead launch was held", err)
			}
			changed := launch
			changed.Request.AllowPrimarySelection = !selectable
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("a replacement switched its original proof lane", err)
			}
			changed = launch
			changed.Config = prepared.INI
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("a replacement dropped the frozen IRC configuration", err)
			}
			changed = launch
			changed.Request.ManagedNewV1 = strings.Repeat("a", 64)
			if err := server.checkSnajpagentResumeLaunch(t.Context(), scope, sample, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("a replacement changed the original input commitment", err)
			}
			if selectable {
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
