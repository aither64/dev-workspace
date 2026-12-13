//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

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
	write := func(name string, schema int, value snajpagentArchiveRecord) {
		t.Helper()
		document := map[string]any{"schema": schema, "workspace": workspace, "slug": options.slug,
			"operation_id": options.operation, "phase": "prepared", "mode": "archived",
			"finalized_at": "2026-12-13T00:00:00Z", "target_tracking_sha256": strings.Repeat("9", 64),
			"retained_thread_id": nil, "snajpagent": value}
		if schema == 5 {
			delete(document, "phase")
			document["sealed"], document["completed"] = true, false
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
	prepared := bound
	prepared.Phase = "prepared"
	prepared.Receipt = &sessionview.PrepareShutdownReceipt{Request: prepared.Request, Status: sessionview.Prepared, Scoped: true,
		Proof: sessionview.PrepareShutdownProof{Watermark: watermark, DirectCovered: true, InitialSequence: 1,
			InitialRequestID: strings.Repeat("a", 32)}}
	// Simulate interruption after the sidecar-first publication.
	if err := writeSnajpagentArchiveDocument(&pair.sidecar, prepared); err != nil {
		t.Fatal(err)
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

	options.kind = "delete"
	removePath := filepath.Join(locks, options.slug+".removal.json")
	removal := map[string]any{"schema": 3, "workspace": workspace, "slug": options.slug, "operation_id": options.operation,
		"state": "prepared", "phase": "thread_retiring", "tracking": "work", "snajpagent": bound}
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
	if document, err := read(); err != nil || document.record.Phase != "bound" {
		t.Fatalf("same-operation deletion evidence: %v", err)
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
