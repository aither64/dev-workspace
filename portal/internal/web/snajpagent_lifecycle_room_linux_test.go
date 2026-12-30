//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestArchiveRoomBindsEveryOrderedWriter(t *testing.T) {
	for _, size := range []int{5, 9} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			f := newArchiveFixture(t)
			room := &teamruntime.SnajpagentIRCRoom{State: "enabled", RosterRevision: uint64(2 * size),
				Generation: strings.Repeat("a", 32), Endpoint: "team/" + strings.Repeat("b", 32),
				SupervisorSHA256: inputdelivery.Digest(f.worker.Host.WorkerHost())}
			cohort := &SnajpagentArchiveCohort{RoomIRC: room}
			record := SnajpagentArchiveRecord{Cohort: cohort, Sample: SnajpagentArchiveSample{Worker: f.worker, Owner: f.lead.Owner}}
			record.Sample.Target.BindingRevision = 3 + room.RosterRevision
			add := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner) {
				room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: ref.Member,
					WorkerSHA256: inputdelivery.Digest(ref), Session: owner.SessionID, Instance: owner.InstanceID})
			}
			add(f.worker.Worker, f.lead.Owner)
			for i := 1; i <= size; i++ {
				member := SnajpagentArchiveMemberSeal{Worker: f.worker, Sampled: f.stopped}
				member.Worker.Worker.Member = fmt.Sprintf("implementer%d", i)
				member.Sampled.Owner.SessionID = fmt.Sprintf("%032x", i)
				member.Sampled.Owner.InstanceID = fmt.Sprintf("%032x", i+size)
				cohort.Members = append(cohort.Members, member)
				add(member.Worker.Worker, member.Sampled.Owner)
			}
			if !cohort.matchesRoom(record) || cohort.ReleaseGeneration() != room.Generation {
				t.Fatal("exact room held")
			}
			room.Owners[1], room.Owners[size] = room.Owners[size], room.Owners[1]
			if cohort.matchesRoom(record) {
				t.Fatal("crossed owners admitted")
			}
			room.Owners[1], room.Owners[size] = room.Owners[size], room.Owners[1]
			room.Owners = room.Owners[:size]
			if cohort.matchesRoom(record) {
				t.Fatal("partial room admitted")
			}
		})
	}
}

func TestArchivePeerStartupAtJournalOrigin(t *testing.T) {
	a := sessionview.StartupAnchor{Sequence: 1, End: 200, SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
	seal := SnajpagentArchiveMemberSeal{Startup: a, Sampled: ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Sequence: a.Sequence, End: a.End, SHA256: a.SHA256,
	}}}
	proof := sessionview.PrepareShutdownProof{Watermark: archiveShutdownWatermark(seal.Sampled), DirectCovered: true, Startup: a}
	if !seal.validOrigin(true) || seal.validOrigin(false) || !seal.matchesProof(proof, false) {
		t.Fatal("wrong origin decision for an idle peer")
	}
	journal := ownerlaunch.StoppedJournalSnapshot{
		JournalSnapshot: ownerlaunch.JournalSnapshot{Sequence: a.Sequence, End: a.End, SHA256: a.SHA256,
			Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2}, Journal: ownerlaunch.JournalFileID{Device: 1, Inode: 3}},
		Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 4},
	}
	cut, err := snajpagentResumeJournalCut(journal, proof)
	if err != nil || !ownerlaunch.IsPeerResumeCut(cut) {
		t.Fatalf("idle peer cut = %q, %v", cut, err)
	}
	proof.AuthRevision = strings.Repeat("d", 32) + ".7.8.9.10"
	mixed, err := snajpagentResumeJournalCut(journal, proof)
	if err != nil || mixed != cut+":"+proof.AuthRevision {
		t.Fatalf("idle mixed peer cut = %q, %v", mixed, err)
	}
	proof.AuthRevision = ""
	proof.Startup.ContextSHA256 = strings.Repeat("c", 64)
	if seal.matchesProof(proof, false) {
		t.Fatal("substituted context accepted")
	}
}

func TestArchiveMixedRoomRetiresColdButRevivesOnlyWithOneCoveredRevision(t *testing.T) {
	f := newArchiveFixture(t)
	record, _, _ := writeDrainedMixedRoomFixture(t, f)
	lead, idle := &record.Receipt.Proof, &record.Cohort.Members[0].Receipt.Proof
	revision, other := strings.Repeat("c", 32)+".7.8.9.10", strings.Repeat("d", 32)+".7.8.9.11"
	for _, tc := range []struct {
		name, lead, peer                           string
		mixed, direct, daybreak, archived, revived bool
	}{
		{name: "both covered", lead: revision, peer: revision, mixed: true, archived: true, revived: true},
		{name: "unused peer cold after renewal", lead: revision, mixed: true, archived: true},
		{name: "lead cold after renewal", peer: revision, mixed: true, archived: true},
		{name: "both cold", mixed: true, archived: true},
		{name: "independent revisions", lead: revision, peer: other, mixed: true, archived: true},
		{name: "cold peer from old launch", lead: revision},
		{name: "plain direct", lead: revision, peer: revision, direct: true, archived: true, revived: true},
		{name: "direct Daybreak", lead: revision, peer: revision, direct: true, daybreak: true, archived: true, revived: true},
		{name: "direct cold peer", lead: revision, direct: true, archived: true},
		{name: "direct crossed revisions", lead: revision, peer: other, direct: true, daybreak: true, archived: true},
		{name: "direct with mixed flag", lead: revision, peer: revision, mixed: true, direct: true},
		{name: "Daybreak without direct", lead: revision, peer: revision, mixed: true, daybreak: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record.Cohort.NativeTeamFallback = tc.mixed
			record.Cohort.NativeDirect, record.Cohort.PrimaryDaybreak = tc.direct, tc.daybreak
			lead.AuthRevision, lead.DirectCovered = tc.lead, tc.lead != ""
			idle.AuthRevision, idle.DirectCovered = tc.peer, tc.peer != ""
			scope := record.Sample.Target.Session
			if got := record.Valid(record.OperationID, scope.Workspace, scope.Slug); got != tc.archived {
				t.Fatalf("terminal archive validity = %v, want %v", got, tc.archived)
			}
			if !tc.archived {
				return
			}
			worker := supervisor.WorkerRequest{NativeTeamFallback: tc.mixed, NativeDirect: tc.direct, PrimaryDaybreak: tc.daybreak}
			cut, err := snajpagentManagedResumeCut(record, worker)
			if (err == nil) != tc.revived || tc.revived && !strings.HasSuffix(cut, ":"+revision) {
				t.Fatalf("whole-room Resume cut = %q, %v, want admissible=%v", cut, err, tc.revived)
			}
			worker.PrimaryDaybreak = !worker.PrimaryDaybreak
			if _, err := snajpagentManagedResumeCut(record, worker); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("covered Resume accepted changed Daybreak consent", err)
			}
		})
	}
	record.Cohort.NativeTeamFallback = true
	record.Cohort.NativeDirect, record.Cohort.PrimaryDaybreak = false, false
	idle.AuthRevision, idle.DirectCovered = "", false
	lead.AuthRevision, lead.DirectCovered = revision, true
	record.Phase, record.Drained = "bound", nil
	previous := record
	before := *record.Cohort
	before.Members = append([]SnajpagentArchiveMemberSeal(nil), before.Members...)
	before.Members[0].Receipt = nil
	previous.Cohort = &before
	if !record.AdvancesCohort(previous) {
		t.Fatal("the bound idle peer could not record its cold receipt on recovery")
	}
	lead.AuthRevision, lead.DirectCovered = "", false
	before.NativeTeamFallback = false
	if record.AdvancesCohort(previous) {
		t.Fatal("a paired record changed the original launch mode")
	}
	before.NativeTeamFallback = true
	idle.DirectCovered = true
	if record.AdvancesCohort(previous) {
		t.Fatal("a mixed covered peer advanced without a credential revision")
	}
}

func TestArchiveDirectProviderFlagsAreOptionalTrueOnly(t *testing.T) {
	for _, scope := range []string{"sample", "cohort"} {
		for _, field := range []string{"native_direct", "primary_daybreak"} {
			for _, value := range []string{"true", "false", "null", "1", `"true"`} {
				var record SnajpagentArchiveRecord
				input := fmt.Sprintf(`{"%s":{"%s":%s}}`, scope, field, value)
				if err := json.Unmarshal([]byte(input), &record); (err == nil) != (value == "true") {
					t.Fatalf("decode %s: %v", input, err)
				}
			}
			var record SnajpagentArchiveRecord
			input := fmt.Sprintf(`{"%s":{"%s":true}}`, scope, strings.ToUpper(field))
			if err := json.Unmarshal([]byte(input), &record); err == nil {
				t.Fatalf("accepted noncanonical provider flag %s", input)
			}
		}
	}
	legacy, err := json.Marshal(SnajpagentArchiveRecord{Cohort: &SnajpagentArchiveCohort{}})
	if err != nil || strings.Contains(string(legacy), "native_direct") || strings.Contains(string(legacy), "primary_daybreak") {
		t.Fatal("legacy Archive bytes acquired new fields", err)
	}
}

func TestArchiveRoomHoldsUnmatchedWriterDirectory(t *testing.T) {
	instance := t.TempDir()
	members := []string{"lead", "designer0"}
	mkdir := func(name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(instance, "members", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, member := range members {
		mkdir(member)
	}
	if err := verifySnajpagentCohortDirectories(instance, members); err != nil {
		t.Fatalf("complete directory set held: %v", err)
	}
	mkdir("implementer0")
	if err := verifySnajpagentCohortDirectories(instance, members); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("orphan directory accepted: %v", err)
	}
}

func TestArchiveCohortSensitiveTrackingAfterThreadRetirement(t *testing.T) {
	f := newArchiveFixtureForHistory(t, newProtectedHistoryFixtureWithPeer(t, true, false, true,
		newSnajpagentCompositionPeer(), "fixture-gateway"), 1)
	record, recoveryPath, _ := writeDrainedMixedRoomFixture(t, f)
	lead, idle := &record.Receipt.Proof, &record.Cohort.Members[0].Receipt.Proof
	lead.AuthRevision = strings.Repeat("c", 32) + ".7.8.9.10"
	idle.AuthRevision, idle.DirectCovered = lead.AuthRevision, true
	scope := f.audience.receipt
	receipt, _, err := f.server.readSnajpagentCreationReceipt(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
	if err != nil || !tracking.Archived || !tracking.Sensitive {
		t.Fatalf("moved sensitive tracking not selected: %v", err)
	}
	if err := os.Rename(recoveryPath, recoveryPath+".held"); err != nil {
		t.Fatal(err)
	}
	options := SnajpagentArchivePreflightOptions{Operation: "archive", OperationID: record.OperationID,
		InProgressFinalizedAt: tracking.FinalizedAt}
	if err := verifySnajpagentArchivedCohortTracking(scope, options, record, tracking, receipt, false, true); err == nil {
		t.Fatal("live privacy marker admitted for archived tracking")
	}
	options.AllowPendingPrivacy = true
	if err := verifySnajpagentArchivedCohortTracking(scope, options, record, tracking, receipt, false, true); err != nil {
		t.Fatalf("exact pending live marker held: %v", err)
	}
	if matchesSnajpagentMovedArchivePrivacy(scope, options, true, false) {
		t.Fatal("active drain admitted a pending live marker")
	}
	cold := options
	cold.ArchivedFrom = record.OperationID
	if matchesSnajpagentMovedArchivePrivacy(scope, cold, true, true) {
		t.Fatal("archived-origin read admitted a pending live marker")
	}
	if err := os.Remove(f.marker); err != nil {
		t.Fatal(err)
	}
	if matchesSnajpagentMovedArchivePrivacy(scope, options, true, true) {
		t.Fatal("pending privacy admitted a missing marker")
	}
	for _, marker := range []string{
		`{"schema":1,"workspace":"/wrong","slug":"wrong","archived":false}`,
		`{"schema":1,"archived":false}`,
	} {
		if err := os.WriteFile(f.marker, []byte(marker), 0o600); err != nil {
			t.Fatal(err)
		}
		if matchesSnajpagentMovedArchivePrivacy(scope, options, true, true) {
			t.Fatal("pending privacy admitted an invalid marker")
		}
	}
	data, err := json.Marshal(map[string]any{"schema": 1, "workspace": scope.Workspace, "slug": scope.Slug, "archived": true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.marker, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifySnajpagentArchivedCohortTracking(scope, options, record, tracking, receipt, false, true); err != nil {
		t.Fatalf("exact archived privacy marker held: %v", err)
	}
}

func TestArchiveCohortTrackingAfterThreadRetirement(t *testing.T) {
	f := newArchiveFixture(t)
	record, recoveryPath, archivedJSON := writeDrainedMixedRoomFixture(t, f)
	lead, idle := &record.Receipt.Proof, &record.Cohort.Members[0].Receipt.Proof

	lead.AuthRevision = strings.Repeat("c", 32) + ".7.8.9.10"
	idle.AuthRevision, idle.DirectCovered = lead.AuthRevision, true
	scope := f.audience.receipt
	creation, _, err := f.server.readSnajpagentCreationReceipt(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
	if err != nil || !tracking.Archived || !tracking.Terminal || tracking.ArchiveOperationID != record.OperationID {
		t.Fatalf("moved archive tracking not selected: %v", err)
	}
	if !record.Valid(record.OperationID, scope.Workspace, scope.Slug) {
		t.Fatal("invalid drained cohort")
	}
	var document map[string]any
	if err := json.Unmarshal(archivedJSON, &document); err != nil {
		t.Fatal(err)
	}
	document["snajpagent"] = record
	options := SnajpagentArchivePreflightOptions{Config: f.config, Slug: scope.Slug,
		Operation: "archive", OperationID: record.OperationID, InProgressFinalizedAt: tracking.FinalizedAt}
	journal := filepath.Join(scope.Workspace, "worktrees", ".locks", scope.Slug+".archive.json")
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, phase string) {
		t.Helper()
		document["phase"] = phase
		data, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(journal, "thread_retired")
	if err := matchingArchiveCohortOperation(options, record); err != nil {
		t.Fatalf("drained operation guard failed: %v", err)
	}
	changed := record
	changedCohort := *record.Cohort
	changedCohort.AttemptsSHA256 = strings.Repeat("7", 64)
	changed.Cohort = &changedCohort
	if err := matchingArchiveCohortOperation(options, changed); err == nil {
		t.Fatal("changed drained record reused the existing operation")
	}
	if err := os.Rename(recoveryPath, recoveryPath+".held"); err != nil {
		t.Fatal(err)
	}
	t.Run("paired continuation before terminal publication", func(t *testing.T) {
		if err := verifySnajpagentArchivedCohortTracking(scope, options, record, tracking, creation, false, false); err != nil {
			t.Fatalf("exact drained continuation did not admit moved tracking: %v", err)
		}
	})
	for _, name := range []string{"wrong finalized time", "missing finalized time", "wrong operation id", "missing operation id", "Delete", "active", "cold", "cold with timestamp", "privacy contradiction", "wrong receipt"} {
		t.Run(name, func(t *testing.T) {
			test := options
			active, sensitive := false, false
			receipt := creation
			switch name {
			case "wrong finalized time":
				test.InProgressFinalizedAt = "2026-12-13T12:01:00Z"
			case "missing finalized time":
				test.InProgressFinalizedAt = ""
			case "wrong operation id":
				test.OperationID = strings.Repeat("f", 64)
			case "missing operation id":
				test.OperationID = ""
			case "Delete":
				test.Operation = "delete"
			case "active":
				active = true
			case "cold":
				test.Operation, test.ArchivedFrom, test.InProgressFinalizedAt = "", record.OperationID, ""
			case "cold with timestamp":
				test.ArchivedFrom = record.OperationID
			case "privacy contradiction":
				sensitive = true
			case "wrong receipt":
				receipt.Snajpagent.SessionIncarnation = strings.Repeat("3", 64)
			}
			if err := verifySnajpagentArchivedCohortTracking(scope, test, record, tracking, receipt, active, sensitive); err == nil {
				t.Fatal("accepted moved tracking without its required witness")
			}
		})
	}
	t.Run("cold rejects nonterminal publication", func(t *testing.T) {
		write(recoveryPath, "thread_retired")
		cold := SnajpagentArchivePreflightOptions{ArchivedFrom: record.OperationID}
		if err := verifySnajpagentArchivedCohortTracking(scope, cold, record, tracking, creation, false, false); err == nil {
			t.Fatal("cold reader accepted a nonterminal recovery file")
		}
	})
	t.Run("cold with terminal publication", func(t *testing.T) {
		write(recoveryPath, "archived")
		cold := SnajpagentArchivePreflightOptions{ArchivedFrom: record.OperationID, InProgressFinalizedAt: "2026-12-13T12:01:00Z"}
		if err := verifySnajpagentArchivedCohortTracking(scope, cold, record, tracking, creation, false, false); err != nil {
			t.Fatalf("valid published terminal proof held: %v", err)
		}
		document["finalized_at"] = cold.InProgressFinalizedAt
		write(recoveryPath, "archived")
		if err := verifySnajpagentArchivedCohortTracking(scope, cold, record, tracking, creation, false, false); err == nil {
			t.Fatal("cold reader accepted terminal time different from archived tracking")
		}
	})
}

func writeDrainedMixedRoomFixture(t *testing.T, f *archiveFixture) (SnajpagentArchiveRecord, string, []byte) {
	t.Helper()
	record, path, data := writeTerminalSnajpagentArchiveFixture(t, f, true)
	record.Schema, record.Sample.Target.BindingRevision = 4, 5
	record.Drained = &record.Sample.Target

	peer := record.Sample.Journal
	peer.Owner.SessionID, peer.Owner.InstanceID = strings.Repeat("a", 32), strings.Repeat("b", 32)
	peer.Directory, peer.Journal, peer.Lock = ownerlaunch.JournalFileID{Inode: 31}, ownerlaunch.JournalFileID{Inode: 32}, ownerlaunch.JournalFileID{Inode: 33}
	ref := supervisor.WorkerRequestRef{Member: "implementer0", RequestID: "66666666-6666-4666-8666-666666666666",
		Digest: strings.Repeat("a", 64), AddID: "77777777-7777-4777-8777-777777777777", MemberIncarnation: strings.Repeat("1", 64)}
	peer.Dotdir = filepath.Join(filepath.Dir(record.Sample.Socket), "members", ref.Member, "dotdir")
	anchor := sessionview.StartupAnchor{Sequence: 1, End: 200, SHA256: strings.Repeat("e", 64), ContextSHA256: strings.Repeat("f", 64)}
	peer.Sequence, peer.End, peer.SHA256 = anchor.Sequence, anchor.End, anchor.SHA256
	memberRequest := sessionview.PrepareShutdownRequest{
		Owner:     sessionview.Identity{SessionID: peer.Owner.SessionID, InstanceID: peer.Owner.InstanceID},
		RequestID: strings.Repeat("9", 32), Generation: 7, Watermark: archiveShutdownWatermark(peer),
	}
	memberReceipt := sessionview.PrepareShutdownReceipt{Request: memberRequest, Scoped: true, Status: sessionview.Prepared,
		Proof: sessionview.PrepareShutdownProof{Watermark: memberRequest.Watermark, Startup: anchor}}
	roomOwner := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner) teamruntime.SnajpagentIRCRoomOwner {
		return teamruntime.SnajpagentIRCRoomOwner{Address: ref.Member, WorkerSHA256: inputdelivery.Digest(ref),
			Session: owner.SessionID, Instance: owner.InstanceID}
	}
	memberWorker := record.Sample.Worker
	memberWorker.Worker = ref
	record.Cohort = &SnajpagentArchiveCohort{NativeTeamFallback: true,
		RosterSHA256: strings.Repeat("3", 64), AttemptsSHA256: strings.Repeat("4", 64),
		RoomIRC: &teamruntime.SnajpagentIRCRoom{State: "revoked", RosterRevision: 2,
			Generation: strings.Repeat("a", 32), Endpoint: "team/" + strings.Repeat("b", 32),
			SupervisorSHA256: inputdelivery.Digest(record.Sample.Worker.Host.WorkerHost()),
			Owners:           []teamruntime.SnajpagentIRCRoomOwner{roomOwner(record.Sample.Worker.Worker, record.Sample.Owner), roomOwner(ref, peer.Owner)}},
		Members: []SnajpagentArchiveMemberSeal{{Worker: memberWorker, Sampled: peer, ReadySHA256: strings.Repeat("2", 64),
			Startup: anchor, Request: memberRequest, Receipt: &memberReceipt}}}
	return record, path, data
}

func TestArchiveAdoptsAutomaticallyRetiredRoom(t *testing.T) {
	for _, samplePhase := range []string{"revoked", "closing"} {
		t.Run(samplePhase, func(t *testing.T) {
			ctx := t.Context()
			f := newArchiveFixture(t)
			record, _, _ := writeDrainedMixedRoomFixture(t, f)
			record.Phase, record.Receipt, record.Drained = "quiescing", nil, nil
			record.Request.Generation = 0
			record.Cohort.Members[0].Receipt, record.Cohort.Members[0].Request.Generation = nil, 0
			target := record.Sample.Target
			config := f.server.config
			config.SnajpagentNew = &SnajpagentNewServices{CheckTeam: context.Context.Err}
			options := SnajpagentArchivePreflightOptions{
				Config: config, Slug: target.Session.Slug, OperationID: record.OperationID,
				Operation: "archive", Check: context.Context.Err,
			}
			store, err := teamruntime.NewStore(config.UserStateRoot, config.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			grant := *record.Cohort.RoomIRC
			grant.State = "enabled"
			receiptID := record.Sample.ReceiptID
			member := record.Cohort.Members[0]
			roster := teamruntime.SnajpagentRoster{
				Schema: 6, Backend: "snajpagent", BackendContract: 1, Workspace: config.Workspace, Slug: options.Slug,
				RootCreationID: receiptID, SessionIncarnation: target.Session.Incarnation, LeadIncarnation: record.Sample.LeadIncarnation,
				Revision: 2, Members: []teamruntime.SnajpagentRosterMember{{
					Selection: teamruntime.MemberSpec{Address: "implementer0", Role: "implementer", Model: "model",
						Effort: "high", Behavior: "implementer", Access: "workspace_write"},
					AddID: member.Worker.Worker.AddID, Incarnation: member.Worker.Worker.MemberIncarnation,
					AddedAt: time.Unix(1, 0).UTC(), PriorBindingRevision: 3, GrantDigest: planDigest("grant"),
					CatalogDigest: planDigest("catalog"), PackageRoot: "/nix/store/fixture", ExecutionAccess: "full_access",
					HostContextSHA256: member.Startup.ContextSHA256, ConfigDigest: planDigest("config"),
					Ready: &teamruntime.SnajpagentRosterReady{RosterRevision: 2, BindingRevision: 5,
						SessionID: member.Sampled.Owner.SessionID, InstanceID: member.Sampled.Owner.InstanceID, Startup: &member.Startup},
				}},
			}
			dir := userstate.WorkspaceDirectory(config.UserStateRoot, "codex-teams", config.Workspace)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			save := func(path string, value any) {
				t.Helper()
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			save(filepath.Join(dir, roster.Slug+".json"), roster)
			unlock, err := store.LockOperation(ctx, roster.Slug)
			if err != nil {
				t.Fatal(err)
			}
			current, err := store.WriteInitialSnajpagentIRCRoomRecovery(ctx, roster, grant, options.Check)
			if err != nil {
				unlock()
				t.Fatal(err)
			}
			for _, phase := range []string{"closing", "revoked"} {
				next := *current.RoomIRC
				next.State = phase
				current, err = store.WriteSnajpagentIRCRoomRecovery(ctx, current, next, options.Check)
				if err != nil {
					unlock()
					t.Fatal(err)
				}
			}
			unlock()
			sampled, room := current, *current.RoomIRC
			room.State, room.Recovery = samplePhase, nil
			sampled.RoomIRC = &room
			record.Cohort.RoomIRC = &room
			record.Cohort.RosterSHA256 = inputdelivery.Digest(sampled)
			if !record.Valid(record.OperationID, config.Workspace, roster.Slug) {
				t.Fatal("invalid lifecycle fixture")
			}
			path := filepath.Join(config.Workspace, "worktrees", ".locks", roster.Slug+".archive.json")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			saveRecord := func(saved SnajpagentArchiveRecord) {
				t.Helper()
				save(path, map[string]any{"schema": 6, "workspace": config.Workspace, "slug": roster.Slug,
					"operation_id": record.OperationID, "mode": "archived", "phase": "prepared", "snajpagent": saved})
			}
			crossed, crossedCohort, crossedRoom := record, *record.Cohort, room
			crossedRoom.Generation = teamruntime.SnajpagentIRCRoomEpochGeneration(receiptID, room.SupervisorSHA256, 2)
			sampled.RoomIRC, crossedCohort.RoomIRC = &crossedRoom, &crossedRoom
			crossedCohort.RosterSHA256 = inputdelivery.Digest(sampled)
			crossed.Cohort = &crossedCohort
			if !crossed.Valid(record.OperationID, config.Workspace, roster.Slug) {
				t.Fatal("invalid crossed generation fixture")
			}
			saveRecord(crossed)
			if _, err := revokeSnajpagentArchiveIRC(ctx, options, crossed); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("crossed sampled epoch authorized withdrawal: %v", err)
			}
			saveRecord(record)
			denied := options
			denied.Config.SnajpagentNew = &SnajpagentNewServices{CheckTeam: func(context.Context) error { return sessionlaunch.ErrHeld }}
			if _, err := revokeSnajpagentArchiveIRC(ctx, denied, record); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("missing Team authority authorized withdrawal: %v", err)
			}
			before, err := store.LoadSnajpagentRoomRecovery(roster.Slug)
			if err != nil || before.RoomIRC.Recovery.Desired != teamruntime.SnajpagentRoomDesired {
				t.Fatalf("refused lifecycle operation changed current desire: %v", err)
			}

			// A matching roster and journal alone cannot authorize continuation.
			if _, err := RecheckSnajpagentArchiveCohort(ctx, options, record); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("incomplete custody authorized archive continuation: %v", err)
			}
			after, err := store.LoadSnajpagentRoomRecovery(roster.Slug)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("held continuation changed the retired roster: %v", err)
			}
			// Keep the isolated ordinary retirement primitive control. It has
			// no host helper and must reconcile the already revoked epoch.
			if _, err := revokeSnajpagentArchiveIRC(ctx, options, record); err != nil {
				t.Fatalf("ordinary retirement primitive refused: %v", err)
			}
			withdrawn, err := store.LoadSnajpagentRoomRecovery(roster.Slug)
			if err != nil || withdrawn.RoomIRC.Recovery.Desired != teamruntime.SnajpagentRoomWithdrawn ||
				inputdelivery.Digest(withdrawn) != inputdelivery.Digest(current) {
				t.Fatalf("lifecycle left the retired epoch rearmable: %v", err)
			}
			if _, err := teamruntime.NextSnajpagentIRCRoomEpoch(withdrawn, grant); err == nil {
				t.Fatal("automatic Next revived a withdrawn epoch")
			}
			if _, err := revokeSnajpagentArchiveIRC(ctx, options, record); err != nil {
				t.Fatalf("exact replay required host exchange: %v", err)
			}
		})
	}
}

func TestArchiveRoomReleaseRetainsRequestAcrossHeldReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wire := supervisor.IRCWireRequest{Operation: supervisor.IRCRoomRelease, Generation: "generation"}
		calls := 0
		got, err := releaseArchiveIRC(t.Context(), wire, func() (supervisor.IRCWireReply, error) {
			calls++
			outcome := "held"
			if calls == 5 {
				outcome = "released"
			}
			return supervisor.IRCWireReply{Request: wire, Outcome: outcome}, nil
		})
		if err != nil || calls != 5 || got.Outcome != "released" {
			t.Fatal(calls, got.Outcome, err)
		}
		calls = 0
		_, err = releaseArchiveIRC(t.Context(), wire, func() (supervisor.IRCWireReply, error) {
			calls++
			return supervisor.IRCWireReply{Request: wire, Outcome: "held"}, context.DeadlineExceeded
		})
		if calls != 1 || err == nil {
			t.Fatal("retried uncertain response", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		calls = 0
		_, err = releaseArchiveIRC(ctx, wire, func() (supervisor.IRCWireReply, error) {
			calls++
			return supervisor.IRCWireReply{Request: wire, Outcome: "held"}, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || calls != 3 {
			t.Fatal("release exceeded the original deadline", calls, err)
		}
		for _, request := range []supervisor.IRCWireRequest{wire, {Operation: "irc-release"}} {
			calls = 0
			_, err = releaseArchiveIRC(t.Context(), request, func() (supervisor.IRCWireReply, error) {
				calls++
				reply := request
				if request == wire {
					reply.Generation = "other"
				}
				return supervisor.IRCWireReply{Request: reply, Outcome: "held"}, nil
			})
			if calls != 1 || err != nil {
				t.Fatal("retried crossed room or legacy pair", calls, err)
			}
		}
	})
}

func TestStoppedTeamWriterUsesPairedAuthorityOnlyForHistory(t *testing.T) {
	f := newArchiveFixture(t)
	s := f.server
	s.config.PackageRoot = "/profile"
	pair := &SnajpagentPairedWriter{PackageRoot: "/writer", Check: context.Context.Err}
	s.config.SnajpagentNew = &SnajpagentNewServices{PairedWriter: pair}
	for _, cold := range []bool{false, true} {
		if s.checkStoppedTeamWriter(t.Context(), "/profile", cold) != nil ||
			s.checkStoppedTeamWriter(t.Context(), "/unknown", cold) == nil ||
			(s.checkStoppedTeamWriter(t.Context(), "/writer", cold) == nil) != cold {
			t.Fatal("unexpected stopped Team reader", cold)
		}
	}
	pair.Check = func(context.Context) error { return sessionlaunch.ErrHeld }
	if s.checkStoppedTeamWriter(t.Context(), "/writer", true) == nil {
		t.Fatal("withdrawn paired writer still admitted")
	}
}

func TestArchiveRoomProjectionRefusalPreservesNativeEvidence(t *testing.T) {
	f := newArchiveFixture(t)
	record, _, _ := writeDrainedMixedRoomFixture(t, f)
	scope := record.Sample.Target.Session
	refuse := func(req sessionview.PrepareShutdownRequest) *sessionview.PrepareShutdownReceipt {
		return &sessionview.PrepareShutdownReceipt{Request: req, Scoped: true, Status: sessionview.Rejected, Detail: "protected Team history is unavailable"}
	}
	record.Receipt = refuse(record.Request)
	member := &record.Cohort.Members[0]
	member.Receipt = refuse(member.Request)
	if !record.Valid(record.OperationID, scope.Workspace, scope.Slug) || !record.NeedsArchiveVerifier() {
		t.Fatal("missing terminal proof")
	}
	if _, err := snajpagentManagedResumeCut(record, supervisor.WorkerRequest{NativeTeamFallback: true}); err == nil {
		t.Fatal("refusal was treated as direct coverage")
	}
	member.Receipt.Detail = "worker is busy"
	if record.Valid(record.OperationID, scope.Workspace, scope.Slug) {
		t.Fatal("unrelated refusal admitted")
	}
	member.Request.Generation = 0
	member.Receipt = nil
	record.Phase, record.Drained = "rejected", nil
	bound := record
	bound.Phase = "bound"
	if !bound.AdvancesCohort(record) {
		t.Fatal("could not resume original rejected lead")
	}
	bound.Receipt = refuse(record.Request)
	bound.Receipt.Request.RequestID = strings.Repeat("7", 32)
	if bound.AdvancesCohort(record) {
		t.Fatal("crossed receipt")
	}
	record.Receipt.Detail = "active turn"
	if record.NeedsArchiveVerifier() {
		t.Fatal("accepted active turn")
	}
}

func TestArchiveRoomLaterRefusalIsTerminal(t *testing.T) {
	f := newArchiveFixture(t)
	record, _, _ := writeDrainedMixedRoomFixture(t, f)
	record.Phase, record.Drained = "bound", nil
	record.Receipt.Proof.DirectCovered = false
	record.Sample.Target.BindingRevision += 2
	cohort := record.Cohort
	first := &cohort.Members[0]
	first.Receipt = &sessionview.PrepareShutdownReceipt{Request: first.Request, Scoped: true, Status: sessionview.Rejected, Detail: "protected Team history is unavailable"}
	second := *first
	ref, owner := &second.Worker.Worker, &second.Sampled.Owner
	ref.Member, ref.AddID, ref.MemberIncarnation = "implementer1", "88888888-8888-4888-8888-888888888888", strings.Repeat("5", 64)
	owner.SessionID, owner.InstanceID = strings.Repeat("ab", 16), strings.Repeat("cd", 16)
	second.Sampled.Dotdir = filepath.Join(filepath.Dir(record.Sample.Socket), "members", ref.Member, "dotdir")
	second.Sampled.Directory.Inode, second.Sampled.Journal.Inode, second.Sampled.Lock.Inode = 41, 42, 43
	second.Request.Owner = sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
	second.Request.RequestID, second.Receipt = strings.Repeat("ef", 16), nil
	cohort.RoomIRC.RosterRevision += 2
	cohort.RoomIRC.Owners = append(cohort.RoomIRC.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: ref.Member,
		WorkerSHA256: inputdelivery.Digest(*ref), Session: owner.SessionID, Instance: owner.InstanceID})
	cohort.Members = append(cohort.Members, second)
	rejected := record
	next := *cohort
	next.Members = append([]SnajpagentArchiveMemberSeal(nil), cohort.Members...)
	next.Members[1].Receipt = &sessionview.PrepareShutdownReceipt{Request: second.Request, Scoped: true, Status: sessionview.Rejected, Detail: "worker is busy"}
	rejected.Phase, rejected.Cohort = "rejected", &next
	if !rejected.AdvancesCohort(record) || rejected.NeedsArchiveVerifier() {
		t.Fatal("later refusal was lost or allowed to continue")
	}
	retry := rejected
	retry.Phase = "bound"
	if retry.AdvancesCohort(rejected) {
		t.Fatal("retried a hard refusal")
	}
	next.Members[1].Receipt.Detail = "protected Team history is unavailable"
	if !rejected.AdvancesCohort(record) || !retry.AdvancesCohort(rejected) {
		t.Fatal("legacy projection refusal could not resume")
	}
}
