//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func readSnajpagentArchivePair(options snajpagentArchiveOptions) (*snajpagentArchivePair, error) {
	pair, err := loadSnajpagentShutdownPair(options)
	if err != nil {
		return nil, err
	}
	return pair, pair.reconcile()
}

func TestSnajpagentArchivePairPersistsOnlyForwardReceiptTransitions(t *testing.T) {
	workspace := t.TempDir()
	locks := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(locks, 0o700); err != nil {
		t.Fatal(err)
	}
	options := snajpagentArchiveOptions{workspace: workspace, slug: "2026-12-11-example", operation: strings.Repeat("a", 64), kind: "archive"}
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("1", 32), InstanceID: strings.Repeat("2", 32),
		PID: 42, StartTicks: 7, BootID: "11111111-1111-4111-8111-111111111111"}
	watermark := sessionview.DirectWatermark{Sequence: 4, End: 4096, SHA256: strings.Repeat("3", 64)}
	target := sessionlifecycle.StopTarget{
		Session:         agentbackend.SessionRef{Workspace: workspace, Slug: options.slug, Incarnation: strings.Repeat("4", 64)},
		BindingRevision: 3, BindingDigest: strings.Repeat("5", 64),
		Invocation: hostcontroller.InvocationRef{RequestRef: hostcontroller.RequestRef{
			InstanceID: "22222222-2222-4222-8222-222222222222", RequestID: "33333333-3333-4333-8333-333333333333",
			Digest: strings.Repeat("6", 64)}, BootID: "44444444-4444-4444-8444-444444444444",
			InvocationID: strings.Repeat("7", 32), ControlGroup: "/system.slice/workspace-snajpagent-session@22222222-2222-4222-8222-222222222222.service"},
	}
	workerHost := supervisor.Observation{Version: 1, Descriptor: supervisor.Descriptor{
		Schema: 1, Workspace: workspace, Slug: options.slug, Incarnation: target.Session.Incarnation,
		BindingRevision: 1, InstanceID: target.Invocation.InstanceID, RequestID: target.Invocation.RequestID,
		AppStorePath: "/nix/store/" + strings.Repeat("a", 32) + "-snajpagent-app",
	}, Digest: target.Invocation.Digest, BootID: target.Invocation.BootID, InvocationID: target.Invocation.InvocationID,
		PID: os.Getpid(), PIDStart: "1", ControlGroup: target.Invocation.ControlGroup}
	worker := supervisor.ManagedResumePredecessor{Host: workerHost,
		Worker:            supervisor.WorkerRequestRef{Member: "lead", RequestID: "55555555-5555-4555-8555-555555555555", Digest: strings.Repeat("f", 64)},
		EnvironmentDigest: strings.Repeat("0", 64)}
	record := snajpagentArchiveRecord{Schema: 1, Phase: "sampled", OperationID: options.operation,
		Sample: portalweb.SnajpagentArchiveSample{Target: target, Owner: owner, LeadIncarnation: strings.Repeat("b", 64),
			ReadySHA256: strings.Repeat("c", 64), InitialRequestID: strings.Repeat("a", 32), InitialSequence: 1,
			ReceiptID: strings.Repeat("d", 64), ReceiptSHA256: strings.Repeat("e", 64), ControlGroup: target.Invocation.ControlGroup,
			Worker: worker, Journal: ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
				Dotdir: filepath.Join(workspace, "dot"), Executable: filepath.Join(workspace, "native"), Owner: owner,
				Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2}, Journal: ownerlaunch.JournalFileID{Device: 1, Inode: 3},
				Sequence: watermark.Sequence, End: watermark.End, SHA256: watermark.SHA256},
				Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 4}}},
		Request: sessionview.PrepareShutdownRequest{Owner: sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID},
			RequestID: strings.Repeat("8", 32), Watermark: watermark}}
	write := func(name string, schema int, value snajpagentArchiveRecord, completed ...bool) {
		t.Helper()
		document := map[string]any{"schema": schema, "workspace": workspace, "slug": options.slug,
			"operation_id": options.operation, "phase": "prepared", "mode": "archived",
			"finalized_at": "2026-12-13T00:00:00Z", "target_tracking_sha256": strings.Repeat("9", 64),
			"retained_thread_id": nil, "snajpagent": value}
		if schema == 5 {
			delete(document, "phase")
			document["sealed"], document["completed"] = true, false
			if len(completed) == 1 {
				document["completed"] = completed[0]
			}
		}
		data, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(locks, options.slug+name), append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".archive.json", 6, record)
	write(".archive-cleanup.json", 5, record)
	pair, err := readSnajpagentArchivePair(options)
	if err != nil {
		t.Fatal(err)
	}
	bound := record
	bound.Phase, bound.Request.Generation = "bound", 9
	if err := pair.persist(bound); err != nil {
		t.Fatal(err)
	}
	t.Run("archive without subscription coverage", func(t *testing.T) {
		refused := bound
		refused.Phase = "rejected"
		refused.Receipt = &sessionview.PrepareShutdownReceipt{Request: bound.Request, Status: sessionview.Rejected,
			Scoped: true, Detail: "subscription credential protection is unavailable"}
		drained := refused
		drained.Phase, drained.Drained = "drained", &refused.Sample.Target
		if !refused.CanDrainSolo("archive") || refused.CanDrainSolo("delete") || refused.CanDrainSolo("revive") ||
			!archiveRecordNext(refused, drained) || !drained.Valid(options.operation, workspace, options.slug) {
			t.Fatal("lost the archive-only refusal")
		}
		for _, change := range []func(*sessionview.PrepareShutdownReceipt){
			func(r *sessionview.PrepareShutdownReceipt) { r.Request.Generation++ },
			func(r *sessionview.PrepareShutdownReceipt) { r.Detail = "worker busy" },
			func(r *sessionview.PrepareShutdownReceipt) { r.Scoped = false },
		} {
			bad := *refused.Receipt
			change(&bad)
			before, after := refused, drained
			before.Receipt, after.Receipt = &bad, &bad
			if before.CanDrainSolo("archive") || archiveRecordNext(before, after) ||
				after.Valid(options.operation, workspace, options.slug) {
				t.Fatal("accepted a different or unscoped refusal")
			}
		}
	})
	prepared := bound
	prepared.Phase = "prepared"
	prepared.Receipt = &sessionview.PrepareShutdownReceipt{Request: prepared.Request, Status: sessionview.Prepared, Scoped: true,
		Proof: sessionview.PrepareShutdownProof{Watermark: watermark, DirectCovered: true, InitialSequence: 1,
			InitialRequestID: strings.Repeat("a", 32)}}
	t.Run("solo-prepare-recovery", func(t *testing.T) {
		write(".archive.json", 6, record)
		write(".archive-cleanup.json", 5, record)
		opened, err := readSnajpagentArchivePair(options)
		if err != nil {
			t.Fatal(err)
		}
		issued, lookups := 0, 0
		reply := sessionview.PrepareShutdownReceipt{Status: sessionview.Unknown}
		prepare := func(ctx context.Context, journal ownerlaunch.JournalSnapshot, group string, request sessionview.PrepareShutdownRequest,
			fresh bool, bind func(context.Context, sessionview.PrepareShutdownRequest) error,
		) (sessionview.PrepareShutdownRequest, sessionview.PrepareShutdownReceipt, error) {
			if journal != record.Sample.Journal.JournalSnapshot || group != record.Sample.ControlGroup ||
				fresh != (request.Generation == 0) || fresh != (bind != nil) {
				t.Fatal("solo prepare changed the writer or callback contract")
			}
			if fresh {
				if request != record.Request {
					t.Fatal("fresh prepare crossed the original request")
				}
				if err := bind(ctx, bound.Request); err != nil {
					t.Fatal(err)
				}
				synced, err := readSnajpagentArchivePair(options)
				if err != nil || synced.journal.record != bound || synced.sidecar.record != bound {
					t.Fatal("native issuance preceded durable bind", err)
				}
				issued++
				return bound.Request, reply, errors.New("lost acknowledgement")
			}
			lookups++
			if request != bound.Request {
				t.Fatal("passive lookup crossed the original request")
			}
			return request, reply, nil
		}
		check := func(ctx context.Context) error { return ctx.Err() }
		if err := prepareSnajpagentSolo(t.Context(), opened, check, prepare); err == nil {
			t.Fatal("lost solo acknowledgement advanced")
		}
		opened, err = readSnajpagentArchivePair(options)
		if err != nil || opened.journal.record != bound || opened.sidecar.record != bound {
			t.Fatal("lost acknowledgement changed the solo bind", err)
		}
		crossed := *prepared.Receipt
		crossed.Request.Generation++
		for _, refusal := range []sessionview.PrepareShutdownReceipt{
			{Status: sessionview.Unknown},
			{Status: sessionview.Pending, Request: bound.Request, Scoped: true},
			crossed,
		} {
			reply = refusal
			if err := prepareSnajpagentSolo(t.Context(), opened, check, prepare); err == nil ||
				opened.journal.record != bound || opened.sidecar.record != bound {
				t.Fatal("uncertain or crossed receipt advanced the solo bind", err)
			}
		}
		reply = *prepared.Receipt
		if err := prepareSnajpagentSolo(t.Context(), opened, check, prepare); err != nil {
			t.Fatal(err)
		}
		opened, err = readSnajpagentArchivePair(options)
		if err != nil || !reflect.DeepEqual(opened.journal.record, prepared) ||
			!reflect.DeepEqual(opened.sidecar.record, prepared) || issued != 1 || lookups != 4 {
			t.Fatalf("solo recovery failed, issues=%d lookups=%d: %v", issued, lookups, err)
		}
		t.Logf("solo issues=%d lookups=%d journal=%s sidecar=%s", issued, lookups, opened.journal.record.Phase, opened.sidecar.record.Phase)
	})
	t.Run("completed-sidecar-selects-only-terminal-proof", func(t *testing.T) {
		drained := prepared
		drained.Phase, drained.Drained = "drained", &target
		write(".archive-cleanup.json", 5, drained)
		if _, err := readSnajpagentCompletedArchiveSidecar(options); err == nil {
			t.Fatal("an incomplete sidecar selected terminal proof")
		}
		write(".archive-cleanup.json", 5, prepared, true)
		if _, err := readSnajpagentCompletedArchiveSidecar(options); err == nil {
			t.Fatal("a prepared record selected terminal proof")
		}
		write(".archive-cleanup.json", 5, drained, true)
		if sidecar, err := readSnajpagentCompletedArchiveSidecar(options); err != nil || !reflect.DeepEqual(sidecar.record, drained) {
			t.Fatalf("exact completed sidecar held: %v", err)
		}
	})
	t.Run("solo-pair-immutable-evidence", func(t *testing.T) {
		drained := prepared
		drained.Phase, drained.Drained = "drained", &target
		newGeneration, newReceipt := prepared, drained
		newGeneration.Request.Generation++
		receipt := *prepared.Receipt
		receipt.Request = newGeneration.Request
		newGeneration.Receipt = &receipt
		changed := *prepared.Receipt
		changed.Proof.DirectCovered = false
		newReceipt.Receipt = &changed
		for _, trial := range []struct{ prior, side snajpagentArchiveRecord }{
			{bound, newGeneration},
			{prepared, newReceipt},
		} {
			if !trial.side.Valid(options.operation, options.workspace, options.slug) {
				t.Fatal("negative control is not independently valid")
			}
			write(".archive.json", 6, trial.prior)
			write(".archive-cleanup.json", 5, trial.side)
			if _, err := readSnajpagentArchivePair(options); err == nil {
				t.Fatal("accepted a crossed generation or replaced a prepared receipt")
			}
		}
	})
	write(".archive.json", 6, bound)
	write(".archive-cleanup.json", 5, bound)
	pair, err = readSnajpagentArchivePair(options)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate interruption after the sidecar-first publication.
	if err := writeSnajpagentArchiveDocument(&pair.sidecar, prepared); err != nil {
		t.Fatal(err)
	}
	selected, err := loadSnajpagentShutdownPair(options)
	if err != nil || selected.journal.record.Phase != "bound" || selected.sidecar.record.Phase != "prepared" {
		t.Fatalf("read-only deadline selection reconciled the pair: %v", err)
	}
	stillBound, err := readSnajpagentArchiveDocument(selected.journal.path, 6, options)
	if err != nil || stillBound.record.Phase != "bound" {
		t.Fatalf("read-only deadline selection changed the journal: %v", err)
	}
	recovered, err := readSnajpagentArchivePair(options)
	if err != nil || recovered.journal.record.Phase != "prepared" || !reflect.DeepEqual(recovered.sidecar.record, recovered.journal.record) {
		t.Fatalf("recovered pair = %+v, %v", recovered, err)
	}
	if _, err := decodeUniqueArchiveJSON([]byte(`{"schema":6,"schema":6}`)); err == nil {
		t.Fatal("duplicate JSON key admitted")
	}

	// The newer communication cut must survive a lost quiescing publication,
	// and cannot go directly from a sample to native shutdown issuance.
	versioned := record
	versioned.Schema, versioned.Sample.CommunicationSHA256 = 2, strings.Repeat("d", 64)
	write(".archive.json", 6, versioned)
	quiescing := versioned
	quiescing.Phase = "quiescing"
	write(".archive-cleanup.json", 5, quiescing)
	cutPair, err := readSnajpagentArchivePair(options)
	if err != nil || cutPair.journal.record != quiescing || cutPair.sidecar.record != quiescing {
		t.Fatalf("lost quiescing publication did not recover: %v", err)
	}
	issued := quiescing
	issued.Phase, issued.Request.Generation = "bound", 11
	if archiveRecordNext(versioned, issued) || !archiveRecordNext(quiescing, issued) {
		t.Fatal("communication cut admitted an unquiesced native request")
	}
	issued.Sample.CommunicationSHA256 = strings.Repeat("e", 64)
	if err := cutPair.persist(issued); err == nil {
		t.Fatal("issuance replaced the frozen communication scope")
	}
	composer := record
	composer.Schema, composer.Sample.ComposerSHA256 = 3, strings.Repeat("d", 64)
	write(".archive.json", 6, composer)
	composerBound := composer
	composerBound.Phase, composerBound.Request.Generation = "bound", 10
	write(".archive-cleanup.json", 5, composerBound)
	composerPair, err := readSnajpagentArchivePair(options)
	if err != nil || composerPair.journal.record != composerBound || composerPair.sidecar.record != composerBound {
		t.Fatal("the frozen Composer cut did not survive an interrupted journal update", err)
	}
	combined := composer
	combined.Sample.CommunicationSHA256 = versioned.Sample.CommunicationSHA256
	combinedBound := composerBound
	combinedBound.Sample = combined.Sample
	if archiveRecordNext(combined, combinedBound) {
		t.Fatal("a Composer cut bypassed required Communication quiescing")
	}
	cohort := record
	cohort.Schema, cohort.Phase, cohort.Sample.Target.BindingRevision = 4, "quiescing", 5
	cohort.Sample.Socket = filepath.Join(workspace, "control.sock")
	cohort.Sample.Owner.BootID = workerHost.BootID
	cohort.Sample.Journal.Owner = cohort.Sample.Owner
	memberOwner := owner
	memberOwner.SessionID, memberOwner.InstanceID, memberOwner.BootID = strings.Repeat("d", 32), strings.Repeat("e", 32), workerHost.BootID
	memberOwner.PID++
	memberWorker := worker
	memberWorker.Worker = supervisor.WorkerRequestRef{Member: "implementer0", RequestID: "66666666-6666-4666-8666-666666666666",
		Digest: strings.Repeat("a", 64), AddID: "77777777-7777-4777-8777-777777777777", MemberIncarnation: strings.Repeat("1", 64)}
	memberJournal := record.Sample.Journal
	memberJournal.Owner, memberJournal.Dotdir = memberOwner, filepath.Join(workspace, "members", "implementer0", "dotdir")
	memberJournal.Directory.Inode, memberJournal.Journal.Inode, memberJournal.Lock.Inode = 5, 6, 7
	member := portalweb.SnajpagentArchiveMemberSeal{Worker: memberWorker, Sampled: memberJournal, ReadySHA256: strings.Repeat("2", 64),
		FirstInput: sessionview.Receipt{RequestID: strings.Repeat("b", 32), Status: sessionview.Committed, Event: "input_received", Sequence: 1},
		Request: sessionview.PrepareShutdownRequest{Owner: sessionview.Identity{SessionID: memberOwner.SessionID, InstanceID: memberOwner.InstanceID},
			RequestID: strings.Repeat("c", 32), Watermark: watermark}}
	cohort.Cohort = &portalweb.SnajpagentArchiveCohort{RosterSHA256: strings.Repeat("3", 64), AttemptsSHA256: strings.Repeat("d", 64), Members: []portalweb.SnajpagentArchiveMemberSeal{member},
		IRC: &teamruntime.SnajpagentIRCGrant{State: "closing", RosterRevision: 2, Generation: "99999999-9999-4999-8999-999999999999",
			Endpoint: "team/" + strings.Repeat("1", 32), Member: memberWorker.Worker.Member, AddID: memberWorker.Worker.AddID, MemberIncarnation: memberWorker.Worker.MemberIncarnation,
			LeadSession: owner.SessionID, LeadInstance: owner.InstanceID, MemberSession: memberOwner.SessionID, MemberInstance: memberOwner.InstanceID}}
	final := cohort
	finalState := *cohort.Cohort
	finalState.Members = append([]portalweb.SnajpagentArchiveMemberSeal(nil), finalState.Members...)
	final.Cohort = &finalState
	finalLead := cohort.Sample.Journal
	finalLead.Sequence, finalLead.End, finalLead.SHA256 = 5, 6144, strings.Repeat("4", 64)
	final.Cohort.Final = &portalweb.SnajpagentArchiveCohortCut{RosterSHA256: strings.Repeat("5", 64), ReleasedGeneration: cohort.Cohort.IRC.Generation,
		Lead: finalLead, Members: []ownerlaunch.StoppedJournalSnapshot{memberJournal}}
	final.Request.Watermark = sessionview.DirectWatermark{Sequence: finalLead.Sequence, End: finalLead.End, SHA256: finalLead.SHA256}
	write(".archive.json", 6, cohort)
	write(".archive-cleanup.json", 5, final)
	teamPair, err := readSnajpagentArchivePair(options)
	if err != nil || !reflect.DeepEqual(teamPair.journal.record, final) || teamPair.journal.record.LeadCut().Journal != finalLead ||
		teamPair.journal.record.Sample != cohort.Sample {
		t.Fatal("final member cut did not reconcile with the immutable sampled pair", err)
	}
	wrong := final
	changed := *wrong.Cohort
	wrong.Cohort = &changed
	cut := *wrong.Cohort.Final
	wrong.Cohort.Final = &cut
	cut.RosterSHA256 = strings.Repeat("6", 64)
	if archiveRecordNext(final, wrong) {
		t.Fatal("a final idle cut replaced the one already synced")
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	var issuedLead, issuedMember, lookedUpLead, lookedUpMember int
	prepare := func(ctx context.Context, journal ownerlaunch.JournalSnapshot, _ string, request sessionview.PrepareShutdownRequest,
		fresh bool, bind func(context.Context, sessionview.PrepareShutdownRequest) error,
	) (sessionview.PrepareShutdownRequest, sessionview.PrepareShutdownReceipt, error) {
		if fresh != (bind != nil) || fresh != (request.Generation == 0) {
			t.Fatal("cohort prepare changed the callback contract")
		}
		initial := cohort.Sample.InitialRequestID
		switch journal.Owner {
		case cohort.Sample.Owner:
			if journal != finalLead.JournalSnapshot {
				t.Fatal("lead preparation did not use the single final cut")
			}
			if fresh {
				issuedLead++
			} else {
				lookedUpLead++
			}
		case memberOwner:
			if journal != member.Sampled.JournalSnapshot {
				t.Fatal("member preparation changed its own cut")
			}
			initial = member.FirstInput.RequestID
			if fresh {
				issuedMember++
			} else {
				lookedUpMember++
			}
		default:
			t.Fatal("unexpected original owner")
		}
		if fresh {
			request.Generation = 17 + uint64(issuedMember)
			if err := bind(ctx, request); err != nil {
				return request, sessionview.PrepareShutdownReceipt{}, err
			}
			return request, sessionview.PrepareShutdownReceipt{}, errors.New("synthetic lost acknowledgement")
		}
		return request, sessionview.PrepareShutdownReceipt{Request: request, Scoped: true, Status: sessionview.Prepared,
			Proof: sessionview.PrepareShutdownProof{Watermark: request.Watermark, DirectCovered: true,
				InitialSequence: 1, InitialRequestID: initial}}, nil
	}
	if err := prepareSnajpagentCohort(t.Context(), teamPair, check, prepare, false); err == nil {
		t.Fatal("lost lead acknowledgement was reported prepared")
	}
	teamPair, err = readSnajpagentArchivePair(options)
	if err != nil || teamPair.journal.record.Phase != "bound" || teamPair.journal.record.Request.Generation == 0 ||
		teamPair.journal.record.Receipt != nil || teamPair.journal.record.Cohort.Members[0].Request.Generation != 0 ||
		issuedLead != 1 || issuedMember != 0 {
		t.Fatal("interrupted lead prepare touched an unissued member", err)
	}
	if err := prepareSnajpagentCohort(t.Context(), teamPair, check, prepare, false); err == nil {
		t.Fatal("lost member acknowledgement was reported prepared")
	}
	teamPair, err = readSnajpagentArchivePair(options)
	if err != nil || teamPair.journal.record.Phase != "bound" || teamPair.journal.record.Receipt == nil ||
		teamPair.journal.record.Cohort.Members[0].Request.Generation == 0 || teamPair.journal.record.Cohort.Members[0].Receipt != nil {
		t.Fatal("interrupted cohort did not retain the exact per-owner issue boundary", err)
	}
	if err := prepareSnajpagentCohort(t.Context(), teamPair, check, prepare, false); err != nil || issuedLead != 1 || issuedMember != 1 ||
		lookedUpLead != 1 || lookedUpMember != 1 || teamPair.journal.record.Phase != "prepared" ||
		!reflect.DeepEqual(teamPair.journal.record, teamPair.sidecar.record) {
		t.Fatal("cohort recovery did not use one exact passive member lookup", err)
	}
	t.Logf("cohort issues lead=%d member=%d lookups lead=%d member=%d journal=%s sidecar=%s",
		issuedLead, issuedMember, lookedUpLead, lookedUpMember, teamPair.journal.record.Phase, teamPair.sidecar.record.Phase)
	complete := teamPair.journal.record
	stopped := complete
	stopped.Phase, stopped.Drained = "drained", &stopped.Sample.Target
	if archiveRecordNext(complete, stopped) {
		t.Fatal("cohort allowed a host stop without syncing the one drain issue")
	}
	issuedStop := complete
	issuedStop.Phase = "draining"
	if err := writeSnajpagentArchiveDocument(&teamPair.sidecar, issuedStop); err != nil {
		t.Fatal(err)
	}
	teamPair, err = readSnajpagentArchivePair(options)
	if err != nil || !reflect.DeepEqual(teamPair.journal.record, issuedStop) || !archiveRecordNext(issuedStop, stopped) {
		t.Fatal("the lost cohort host-stop checkpoint did not recover", err)
	}
	// Once ordinary Archive has moved tracking, only an already-drained
	// record is eligible for passive verification.
	drained := prepared
	drained.Phase, drained.Drained = "drained", &target
	write(".archive.json", 6, drained)
	write(".archive-cleanup.json", 5, drained)
	finished, err := readSnajpagentArchivePair(options)
	if err != nil {
		t.Fatal(err)
	}
	finished.journal.value["phase"] = "tracking_archived"
	if err := writeSnajpagentArchiveDocument(&finished.journal, drained); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnajpagentArchivePair(options); err != nil {
		t.Fatal("late exact Archive proof could not be reopened", err)
	}
	if err := writeSnajpagentArchiveDocument(&finished.journal, prepared); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnajpagentArchivePair(options); err == nil {
		t.Fatal("late Archive phase admitted a new native drain")
	}

	t.Run("ruby-cleanup-reloads-drained-inventory", func(t *testing.T) {
		ruby, err := exec.LookPath("ruby")
		if err != nil {
			t.Skip("Ruby is needed to exercise the cleanup sidecar reader")
		}
		write(".archive.json", 6, prepared)
		write(".archive-cleanup.json", 5, prepared)
		path := filepath.Join(locks, options.slug+".archive-cleanup.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var sidecar map[string]json.RawMessage
		if err := json.Unmarshal(data, &sidecar); err != nil {
			t.Fatal(err)
		}
		// Containers have no checkout proof. Keep one to cover a nonempty
		// neighbor while exercising the empty checkout and proof inventories.
		immutable := []byte(`{"containers":[{"identity":{"dev":1,"ino":2},"path":""}],"proofs":[],"registered_heads":{},"source_sha256":"` +
			strings.Repeat("b", 64) + `","tracking_identity":{"dev":1,"ino":1},"worktrees":[]}`)
		inventory := strings.Replace(string(immutable), `"path":""`, `"path":"","removed":false`, 1)
		sidecar["inventory"] = json.RawMessage(inventory)
		sidecar["inventory_sha256"] = json.RawMessage(fmt.Sprintf(`"%x"`, sha256.Sum256(immutable)))
		data, err = json.Marshal(sidecar)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		loaded, err := readSnajpagentArchivePair(options)
		if err != nil {
			t.Fatal(err)
		}
		if err := loaded.persist(drained); err != nil {
			t.Fatal(err)
		}
		const script = `
load File.expand_path(ARGV.shift)
workspace, slug, operation, inventory = ARGV
runner = DevSession::Runner.allocate
runner.instance_variable_set(:@workspace, workspace)
cleanup = DevSession::ArchiveCleanup.new(runner, slug)
record = cleanup.load(operation_id: operation)
raise 'drained evidence missing' unless record.dig('snajpagent', 'phase') == 'drained'
raise 'inventory changed' unless record.fetch('inventory') == JSON.parse(inventory)
{ 'worktrees' => nil, 'containers' => {}, 'proofs' => nil }.each do |field, invalid|
  changed = record.merge('inventory' => record.fetch('inventory').merge(field => invalid))
  File.write(cleanup.path, JSON.generate(changed))
  begin
    cleanup.load(operation_id: operation)
  rescue DevSession::Error => error
    raise unless error.message == "invalid archive cleanup sidecar: #{cleanup.path}"
    next
  end
  raise "accepted invalid #{field} inventory"
end
`
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, ruby, "-e", script, "../../../libexec/dev-session", workspace, options.slug, options.operation, inventory)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("reload the Go-written cleanup sidecar in Ruby: %v\n%s", err, output)
		}
	})

	options.kind = "delete"
	removePath := filepath.Join(locks, options.slug+".removal.json")
	removal := map[string]any{"schema": 3, "workspace": workspace, "slug": options.slug, "operation_id": options.operation,
		"state": "prepared", "phase": "thread_retiring", "tracking": "work", "snajpagent": bound, "worktrees": []any{}}
	read := func() (snajpagentArchiveDocument, error) {
		t.Helper()
		wire, err := json.Marshal(removal)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(removePath, wire, 0600); err != nil {
			t.Fatal(err)
		}
		return readSnajpagentArchiveDocument(removePath, 3, options)
	}
	document, err := read()
	if err != nil || document.record.Phase != "bound" {
		t.Fatalf("same-operation deletion evidence: %v", err)
	}
	if err := writeSnajpagentArchiveDocument(&document, bound); err != nil {
		t.Fatal(err)
	}
	removalWire, err := os.ReadFile(removePath)
	if err != nil {
		t.Fatal(err)
	}
	var rewrittenRemoval map[string]json.RawMessage
	if err := json.Unmarshal(removalWire, &rewrittenRemoval); err != nil {
		t.Fatal(err)
	}
	if string(rewrittenRemoval["worktrees"]) != "[]" {
		t.Fatalf("Delete rewrite changed the empty worktree inventory: %s", rewrittenRemoval["worktrees"])
	}
	removal["operation_id"] = strings.Repeat("b", 64)
	if _, err := read(); err == nil {
		t.Fatal("foreign removal reused the bound record")
	}
	removal["operation_id"], removal["phase"] = options.operation, "thread_retired"
	if _, err := read(); err == nil {
		t.Fatal("bound record was treated as drained after retirement")
	}
}

func TestSnajpagentArchivePendingPrivacyRequiresExactDrainedPair(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		change      func(*snajpagentArchivePair, *snajpagentArchiveOptions)
		want        bool
	}{
		{name: "moved before phase", phase: "clusters_released", want: true},
		{name: "moved before save", phase: "tracking_archived", want: true},
		{name: "already saved", phase: "tracking_saved"},
		{name: "before move", phase: "prepared"},
		{name: "incomplete drain", phase: "tracking_archived", change: func(p *snajpagentArchivePair, _ *snajpagentArchiveOptions) {
			p.journal.record.Phase, p.sidecar.record.Phase = "draining", "draining"
		}},
		{name: "unequal pair", phase: "tracking_archived", change: func(p *snajpagentArchivePair, _ *snajpagentArchiveOptions) {
			p.sidecar.record.OperationID = strings.Repeat("c", 64)
		}},
		{name: "completed sidecar", phase: "tracking_archived", change: func(p *snajpagentArchivePair, _ *snajpagentArchiveOptions) {
			p.sidecar.value["completed"] = true
		}},
		{name: "named archived origin", phase: "tracking_archived", change: func(_ *snajpagentArchivePair, o *snajpagentArchiveOptions) {
			o.archivedFrom = o.operation
		}},
		{name: "Delete", phase: "tracking_archived", change: func(_ *snajpagentArchivePair, o *snajpagentArchiveOptions) {
			o.kind = "delete"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := snajpagentArchiveOptions{kind: "archive", continuation: true, operation: strings.Repeat("a", 64)}
			record := snajpagentArchiveRecord{Phase: "drained", OperationID: options.operation}
			pair := snajpagentArchivePair{
				journal: snajpagentArchiveDocument{record: record, value: map[string]any{"phase": tc.phase}},
				sidecar: snajpagentArchiveDocument{record: record, value: map[string]any{"completed": false}},
			}
			if tc.change != nil {
				tc.change(&pair, &options)
			}
			if got := pair.allowsPendingArchivePrivacy(options); got != tc.want {
				t.Fatalf("pending privacy = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestSnajpagentArchiveContinuationDeadline(t *testing.T) {
	const activeRoomWork = 112750*time.Millisecond + 6*8*time.Second + 2599*time.Millisecond
	const twoInspections = 2 * 2599 * time.Millisecond
	const drainedRoomWork = 6*8*time.Second + twoInspections
	const completedRoomWork = 8*8*time.Second + twoInspections
	type testCase struct {
		name, kind, from, phase string
		continuation, worktree  bool
		room                    bool
		members                 int
		want                    time.Duration
		work                    time.Duration
		completedSidecar        bool
		openingElapsed          time.Duration
		cancelOpening           bool
	}
	cases := []testCase{
		{name: "active Archive", kind: "archive", continuation: true, phase: "sampled", want: 90 * time.Second},
		{name: "active six-writer room", kind: "archive", continuation: true, phase: "sampled", room: true, members: 5, want: 180 * time.Second, work: activeRoomWork},
		{name: "six-writer room recovery", kind: "archive", continuation: true, phase: "draining", room: true, members: 5, want: 180 * time.Second, work: activeRoomWork},
		{name: "five writers", kind: "archive", continuation: true, phase: "bound", room: true, members: 4, want: 90 * time.Second},
		{name: "eleven writers", kind: "archive", continuation: true, phase: "bound", room: true, members: 10, want: 90 * time.Second},
		{name: "eleven writers passive reproof", kind: "archive", continuation: true, phase: "drained", room: true, members: 10, want: 30 * time.Second},
		{name: "six writers without a room", kind: "archive", continuation: true, phase: "quiescing", members: 5, want: 90 * time.Second},
		{name: "six-writer room Delete", kind: "delete", continuation: true, phase: "draining", room: true, members: 5, want: 90 * time.Second},
		{name: "six-writer room initial sample", kind: "archive", phase: "sampled", room: true, members: 5, want: 30 * time.Second},
		{name: "six-writer room passive reproof", kind: "archive", continuation: true, phase: "drained", room: true, members: 5, want: 60 * time.Second, work: drainedRoomWork},
		{name: "five writers passive reproof", kind: "archive", continuation: true, phase: "drained", room: true, members: 4, want: 30 * time.Second},
		{name: "six-writer room passive Delete", kind: "delete", continuation: true, phase: "drained", room: true, members: 5, want: 30 * time.Second},
		{name: "six-writer worktree", kind: "archive", continuation: true, worktree: true, phase: "drained", room: true, members: 5, want: 30 * time.Second},
		{name: "active Delete", kind: "delete", continuation: true, phase: "draining", want: 90 * time.Second},
		{name: "prepared recovery", kind: "archive", continuation: true, phase: "prepared", want: 90 * time.Second},
		{name: "initial sample", kind: "archive", phase: "sampled", want: 30 * time.Second},
		{name: "drained", kind: "archive", continuation: true, phase: "drained", want: 30 * time.Second},
		{name: "missing archive evidence", kind: "archive", continuation: true, want: 30 * time.Second},
		{name: "completed Solo sidecar", kind: "archive", continuation: true, phase: "drained", completedSidecar: true,
			openingElapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "completed eight-writer sidecar", kind: "archive", continuation: true, phase: "drained", room: true, members: 7,
			completedSidecar: true, openingElapsed: 28 * time.Second, want: 80 * time.Second, work: completedRoomWork},
		{name: "completed sidecar after expired opening", kind: "archive", continuation: true, phase: "drained", room: true, members: 7,
			completedSidecar: true, openingElapsed: 31 * time.Second, want: 30 * time.Second},
		{name: "completed sidecar after canceled opening", kind: "archive", continuation: true, phase: "drained", room: true, members: 7,
			completedSidecar: true, openingElapsed: 28 * time.Second, cancelOpening: true, want: 30 * time.Second},
		{name: "archived Delete", kind: "delete", from: "archive", continuation: true, phase: "drained", want: 30 * time.Second},
		{name: "rejected", kind: "archive", continuation: true, phase: "rejected", want: 30 * time.Second},
		{name: "Revive", kind: "revive", from: "archive", phase: "drained", want: 30 * time.Second},
		{name: "worktree", worktree: true, want: 30 * time.Second},
	}
	for writers := 7; writers <= 10; writers++ {
		cases = append(cases,
			testCase{name: fmt.Sprintf("%d writers draining", writers), kind: "archive", continuation: true,
				phase: "draining", room: true, members: writers - 1, want: time.Duration(30*writers) * time.Second,
				work: time.Duration(151+8*writers)*time.Second + 2599*time.Millisecond},
			testCase{name: fmt.Sprintf("%d writers drained", writers), kind: "archive", continuation: true,
				phase: "drained", room: true, members: writers - 1, want: time.Duration(10*writers) * time.Second,
				work: time.Duration(8*writers)*time.Second + twoInspections},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			options := snajpagentArchiveOptions{kind: tc.kind, archivedFrom: tc.from, continuation: tc.continuation, worktree: tc.worktree}
			var record *snajpagentArchiveRecord
			if tc.phase != "" {
				record = &snajpagentArchiveRecord{Phase: tc.phase}
				if tc.members != 0 {
					record.Cohort = &portalweb.SnajpagentArchiveCohort{Members: make([]portalweb.SnajpagentArchiveMemberSeal, tc.members)}
					if tc.room {
						record.Cohort.RoomIRC = &teamruntime.SnajpagentIRCRoom{
							Owners: make([]teamruntime.SnajpagentIRCRoomOwner, tc.members+1),
						}
					}
				}
			}
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				budget := snajpagentArchiveBudget(options, record)
				if tc.completedSidecar {
					budget = snajpagentArchiveBudget(options, nil)
				}
				ctx, cancel := context.WithDeadline(t.Context(), started.Add(budget))
				scope := snajpagentArchiveCommandScope{started: started, ctx: ctx, cancel: cancel}
				defer func() { scope.cancel() }()
				if tc.completedSidecar {
					time.Sleep(tc.openingElapsed)
					if tc.cancelOpening {
						cancel()
					}
					if budget := snajpagentArchiveBudget(options, record); budget > 30*time.Second {
						scope.extendDeadline(budget)
					}
				}
				ctx = scope.ctx
				deadline, ok := ctx.Deadline()
				if !ok || !deadline.Equal(started.Add(tc.want)) {
					t.Fatalf("deadline = %v from command start, want %v", deadline.Sub(started), tc.want)
				}
				if tc.cancelOpening {
					if !errors.Is(ctx.Err(), context.Canceled) {
						t.Fatalf("opening cancellation lost: %v", ctx.Err())
					}
					return
				}
				subtotal := tc.work
				if subtotal == 0 {
					subtotal = 3*23964*time.Millisecond + 7*1662*time.Millisecond + 6*2*time.Second
				}
				time.Sleep(time.Until(started.Add(subtotal)))
				wantExpired := tc.want <= subtotal
				if expired := errors.Is(ctx.Err(), context.DeadlineExceeded); expired != wantExpired {
					t.Fatalf("modeled continuation expired=%t, want %t", expired, wantExpired)
				}
				if !wantExpired {
					child, stop := context.WithCancel(ctx)
					stop()
					if !errors.Is(child.Err(), context.Canceled) || ctx.Err() != nil {
						t.Fatal("cancellation did not hold under the longer deadline")
					}
					time.Sleep(time.Until(deadline))
					<-ctx.Done()
					if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
						t.Fatal("active deadline did not expire from command entry")
					}
				}
			})
		})
	}
}

func snajpagentReadyLifecycleBinding(writers int) session.BackendBinding {
	binding := session.BackendBinding{Backend: "snajpagent", State: "ready", Revision: uint64(2*writers + 1)}
	for writer := 0; writer < writers; writer++ {
		address := "lead"
		if writer > 0 {
			address = fmt.Sprintf("implementer%d", writer)
		}
		binding.Conversations = append(binding.Conversations, session.BackendConversation{
			Address: address, State: "ready", NativeID: address,
		})
	}
	return binding
}

func TestSnajpagentArchiveSampleDeadline(t *testing.T) {
	type testCase struct {
		name     string
		options  snajpagentArchiveOptions
		binding  session.BackendBinding
		elapsed  time.Duration
		canceled bool
		want     time.Duration
	}
	archive := snajpagentArchiveOptions{kind: "archive"}
	ready := snajpagentReadyLifecycleBinding(10)
	incomplete := snajpagentReadyLifecycleBinding(10)
	incomplete.Conversations[9].State = "creating"
	wrongRevision := ready
	wrongRevision.Revision--
	wrongLead := snajpagentReadyLifecycleBinding(10)
	wrongLead.Conversations[0], wrongLead.Conversations[1] = wrongLead.Conversations[1], wrongLead.Conversations[0]
	wrongBackend := ready
	wrongBackend.Backend = agentbackend.Pi
	cases := []testCase{
		{name: "five writers", options: archive, binding: snajpagentReadyLifecycleBinding(5), elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "eleven writers", options: archive, binding: snajpagentReadyLifecycleBinding(11), elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "incomplete revision", options: archive, binding: wrongRevision, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "incomplete row", options: archive, binding: incomplete, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "wrong lead order", options: archive, binding: wrongLead, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "wrong backend", options: archive, binding: wrongBackend, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "Delete", options: snajpagentArchiveOptions{kind: "delete"}, binding: ready, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "worktree", options: snajpagentArchiveOptions{kind: "archive", worktree: true}, binding: ready, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "archived source", options: snajpagentArchiveOptions{kind: "archive", archivedFrom: "archive"}, binding: ready, elapsed: 28 * time.Second, want: 30 * time.Second},
		{name: "opening expired", options: archive, binding: ready, elapsed: 31 * time.Second, want: 30 * time.Second},
		{name: "opening canceled", options: archive, binding: ready, elapsed: time.Second, canceled: true, want: 30 * time.Second},
	}
	for writers := 6; writers <= 10; writers++ {
		cases = append(cases, testCase{name: fmt.Sprintf("ready %d writers", writers), options: archive,
			binding: snajpagentReadyLifecycleBinding(writers), elapsed: 28 * time.Second, want: 45 * time.Second})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				opening := snajpagentArchiveBudget(tc.options, nil)
				if opening != 30*time.Second {
					t.Fatalf("opening budget = %v", opening)
				}
				ctx, cancel := context.WithDeadline(t.Context(), started.Add(opening))
				scope := snajpagentArchiveCommandScope{ctx: ctx, cancel: cancel, started: started, options: tc.options}
				defer func() { scope.cancel() }()
				time.Sleep(tc.elapsed)
				if tc.canceled {
					cancel()
				}
				scope.extendArchiveSampleDeadline(tc.binding)
				if tc.canceled {
					if !errors.Is(scope.ctx.Err(), context.Canceled) {
						t.Fatalf("canceled opening reached sample: %v", scope.ctx.Err())
					}
					return
				}
				if remaining := 35*time.Second - tc.elapsed; tc.want > opening {
					time.Sleep(remaining)
					if scope.ctx.Err() != nil {
						t.Fatalf("sample expired after 35 seconds from entry: %v", scope.ctx.Err())
					}
				}
				deadline, _ := scope.ctx.Deadline()
				if got := deadline.Sub(started); got != tc.want {
					t.Fatalf("budget from entry = %v, want %v", got, tc.want)
				}
				time.Sleep(time.Until(deadline))
				<-scope.ctx.Done()
				if !errors.Is(scope.ctx.Err(), context.DeadlineExceeded) {
					t.Fatalf("sample deadline error = %v", scope.ctx.Err())
				}
			})
		})
	}
}
