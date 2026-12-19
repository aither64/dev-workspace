//go:build linux

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func wholeForkReceiptFixture(t *testing.T, full bool) snajpagentCreationReceipt {
	t.Helper()
	receipt := snajpagentForkFixture()
	legacy := receipt.Request.Fork
	seed := ownerlaunch.ForkRoleSeed{Address: "lead", Child: legacy.Seed.Child, Source: legacy.Seed.Source,
		Watermark: legacy.Seed.Watermark, Operation: legacy.Seed.Operation,
		Rows: []ownerlaunch.ForkRoleRow{{Role: "user", Text: "Synthetic prompt"}, {Role: "assistant", Text: "Synthetic response"}}}
	ref, err := seed.Ref()
	if err != nil {
		t.Fatal(err)
	}
	receipt.Schema = snajpagentWholeForkReceiptSchema
	receipt.Request.Fork = nil
	whole := &snajpagentWholeForkRequest{
		SourceSlug: legacy.SourceSlug, SourceReceiptID: legacy.SourceReceiptID, SourceReceiptSHA256: strings.Repeat("a", 64),
		SourceDeletionHistorySHA256: legacy.SourceDeletionHistorySHA256, SourceSessionIncarnation: legacy.SourceSessionIncarnation,
		SourceBindingRevision: 3, SourceBindingSHA256: strings.Repeat("b", 64), SourceApp: "/nix/store/source",
		SourceSensitive: true, DestinationApp: "/nix/store/destination",
		Roles: []snajpagentWholeForkRole{{SourceOwner: legacy.SourceOwner, SourceIncarnation: legacy.SourceLeadIncarnation,
			SourceWorkerSHA256: strings.Repeat("c", 64), SourceSettingsSHA256: strings.Repeat("d", 64),
			SourceInitialSequence: 2, SourceInitialRequest: strings.Repeat("e", 32), Ref: ref, Seed: seed}},
	}
	receipt.Request.WholeFork = whole
	if !full {
		return receipt
	}
	team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(1), nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Request.Team = team
	receipt.Snajpagent.IRCControlVersion = 2
	whole.SourceBindingRevision = uint64(3 + 2*len(team.Preset.Members))
	whole.SourceRosterSHA256 = strings.Repeat("f", 64)
	for i, m := range team.Preset.Members {
		startup := &sessionview.StartupAnchor{Sequence: 1, End: 128, SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
		seed := ownerlaunch.ForkRoleSeed{Address: m.Address, Child: fmt.Sprintf("%032x", 100+i), Source: fmt.Sprintf("%032x", 110+i),
			Watermark: ownerlaunch.ForkWatermark{Sequence: startup.Sequence, End: startup.End, SHA256: startup.SHA256},
			Operation: whole.Roles[0].Ref.Operation, Rows: []ownerlaunch.ForkRoleRow{}}
		ref, err := seed.Ref()
		if err != nil {
			t.Fatal(err)
		}
		owner := whole.Roles[0].SourceOwner
		owner.SessionID, owner.InstanceID, owner.PID = ref.Source, fmt.Sprintf("%032x", 120+i), owner.PID+int32(i+1)
		whole.Roles = append(whole.Roles, snajpagentWholeForkRole{SourceOwner: owner,
			SourceIncarnation: fmt.Sprintf("%064x", i+1), SourceWorkerSHA256: strings.Repeat("e", 64), SourceSettingsSHA256: strings.Repeat("f", 64),
			SourceStartup: startup, Ref: ref, Seed: seed})
	}
	return receipt
}

func TestSnajpagentWholeForkReceiptBindsEveryRole(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%t", full), func(t *testing.T) {
			receipt := wholeForkReceiptFixture(t, full)
			data, err := receipt.encode()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeSnajpagentCreationReceipt(data, receipt.WorkspaceName, receipt.Workspace, receipt.Request.Slug)
			if err != nil || !reflect.DeepEqual(decoded, receipt) || decoded.hasInitialInput() {
				t.Fatal("whole-session receipt did not rejoin the exact frozen source and destination", err)
			}
			spec := newSnajpagentLaunchSpec(decoded, snajpagentNewRuntime{AppStorePath: decoded.Request.WholeFork.DestinationApp})
			if !matchesSnajpagentSpec(decoded, spec) || spec.Worker.ManagedNewV1 != decoded.Request.WholeFork.Roles[0].Ref.SHA256 {
				t.Fatal("lead spec did not retain the accepted role commitment")
			}
			spec.Descriptor.AppStorePath = decoded.Request.WholeFork.SourceApp
			if matchesSnajpagentSpec(decoded, spec) {
				t.Fatal("whole-session Fork accepted the source instead of its chosen destination app")
			}
			receipt.Request.Sensitive = false
			if _, err := receipt.encode(); err == nil {
				t.Fatal("whole-session receipt weakened source privacy")
			}
			if !full {
				return
			}
			receipt.Request.Sensitive = true
			roles := receipt.Request.WholeFork.Roles
			roles[1].Seed.Rows = append([]ownerlaunch.ForkRoleRow(nil), roles[0].Seed.Rows...)
			if _, err := receipt.encode(); err == nil {
				t.Fatal("whole-session receipt admitted text crossing into another role's signed seed")
			}
		})
	}
}

func TestLoadCreationsRecognizesWholeFork(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%t", full), func(t *testing.T) {
			s := newTestServer(t)
			receipt := wholeForkReceiptFixture(t, full)
			s.config.WorkspaceName = receipt.WorkspaceName
			s.config.EnableInternalSnajpagentCreation = true
			receipt.Workspace = s.config.Workspace
			slug := receipt.Request.Slug
			epoch, err := session.CompletedRemovalHistory(receipt.Workspace, slug, s.config.UserStateRoot)
			if err != nil {
				t.Fatal(err)
			}
			receipt.DeletionHistorySHA256 = epoch
			data, err := receipt.encode()
			if err != nil {
				t.Fatal(err)
			}
			path := s.creationPath(slug)
			writeOccupancyFixture(t, path, data)
			if err := s.loadCreations(); err != nil {
				t.Fatal(err)
			}
			if len(s.creations) != 0 {
				t.Fatal("Whole Fork entered the ordinary creation map")
			}
			slot, err := s.readCreationSlot(slug)
			if err != nil || slot.ordinary != nil || !reflect.DeepEqual(slot.managed, &receipt) || !bytes.Equal(slot.raw, data) {
				t.Fatalf("Whole Fork slot did not preserve the accepted receipt: %v", err)
			}
			got := assertOccupancy(t, s, slug, nil, creationOccupied)
			if got.Reserved || got.OrdinaryReceipt != nil || !reflect.DeepEqual(got.ManagedReceipt, &receipt) {
				t.Fatal("Whole Fork did not retain the occupied managed destination")
			}
			assertManagedNewFile(t, path, data)

			s.config.EnableInternalSnajpagentCreation = false
			if err := s.loadCreations(); err == nil || !strings.Contains(err.Error(), "compatible portal") {
				t.Fatalf("disabled portal did not refuse Whole Fork: %v", err)
			}
			s.config.EnableInternalSnajpagentCreation = true
			for _, invalid := range [][]byte{
				bytes.Replace(data, []byte(`"role":"assistant"`), []byte(`"role":"system"`), 1),
				bytes.Replace(data, []byte(`"slug":"`+slug+`"`), []byte(`"slug":"2026-12-11-crossed"`), 1),
			} {
				if bytes.Equal(invalid, data) {
					t.Fatal("receipt mutation did not change the persisted bytes")
				}
				writeOccupancyFixture(t, path, invalid)
				if err := s.loadCreations(); err == nil {
					t.Fatal("portal loaded a malformed or crossed Whole Fork receipt")
				}
			}
		})
	}
}

func TestSnajpagentWholeForkRetryRequiresAcceptedGoalChoice(t *testing.T) {
	receipt := wholeForkReceiptFixture(t, true)
	source := receipt.Request.WholeFork
	grant := &snajpagentHistoryGrant{}
	grant.audience.receipt.Slug = source.SourceSlug
	grant.audience.receiptSHA256 = source.SourceReceiptSHA256
	grant.audience.handle.Conversation.Session.Incarnation = source.SourceSessionIncarnation
	form := snajpagentForkForm{Sensitive: receipt.Request.Sensitive}
	if !sameSnajpagentWholeForkSubmission(receipt, grant, form) {
		t.Fatal("omission refused the default-off receipt")
	}
	receipt.Request.AutomaticGoal = true
	if sameSnajpagentWholeForkSubmission(receipt, grant, form) {
		t.Fatal("omission admitted an enabled child")
	}
	enabled := true
	form.AutomaticGoals = &enabled
	if !sameSnajpagentWholeForkSubmission(receipt, grant, form) {
		t.Fatal("the same explicit child choice was refused")
	}
}

func TestSnajpagentWholeForkReceiptChecksEscapedAggregateSize(t *testing.T) {
	receipt := wholeForkReceiptFixture(t, true)
	role := &receipt.Request.WholeFork.Roles[0]
	for i := 0; i < 3; i++ {
		role.Seed.Rows = append(role.Seed.Rows, ownerlaunch.ForkRoleRow{Role: "assistant", Text: strings.Repeat("<", 15_000)})
	}
	ref, err := role.Seed.Ref()
	if err != nil {
		t.Fatal("fixture must fit the native per-role limit", err)
	}
	role.Ref = ref
	raw, err := json.Marshal(receipt)
	if err != nil || len(raw) <= maxCreationReceiptBytes {
		t.Fatal("fixture did not exceed the aggregate receipt bound after escaping", err)
	}
	if data, err := receipt.encode(); err == nil || data != nil {
		t.Fatal("oversized whole-session receipt was encoded")
	}
}
