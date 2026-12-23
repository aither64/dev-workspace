//go:build linux

package teamruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/inputadapter"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func managedTeamGate(ctx context.Context, run func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return run()
}

func openManagedTeamRecords(t *testing.T, root, workspace string, create bool, admit inputdelivery.ManagedAdmission) (*inputdelivery.ManagedStore, snajpagentTeamRecords) {
	t.Helper()
	var (
		store *inputdelivery.ManagedStore
		err   error
	)
	if create {
		store, err = inputdelivery.CreateManaged(t.Context(), root, workspace, managedTeamGate)
	} else {
		store, err = inputdelivery.OpenManaged(t.Context(), root, workspace, managedTeamGate)
	}
	if err != nil {
		t.Fatal(err)
	}
	return store, newSnajpagentManagedRecords(store, admit)
}

func allowManagedTeam(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }

func useManagedTeamRecords(f *snajpagentTeamFixture, records snajpagentTeamRecords) SnajpagentTeamDelivery {
	delivery := f.delivery()
	delivery.Records = records
	f.assignmentPlan.Ready = func(ctx context.Context, _ SnajpagentTeamAssignmentResult) error {
		f.readyCalls++
		return ctx.Err()
	}
	return delivery
}

func setManagedTeamMember(f *snajpagentTeamFixture, member string) {
	f.member.Member = member
	f.worker.Member = member
	f.memberControl.worker.Member = member
	f.memberCaller.Member = member
	f.assignment.To = member
	f.assignmentPlan.Member = f.member
	f.assignmentPlan.Worker = f.worker
	f.reportPlan.Member = f.memberCaller
}

func TestSnajpagentFreshMemberCommitsFirstAssignmentBeforeStage(t *testing.T) {
	var id, wire string
	prepared := make(chan struct{})
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{func(p snajpagentTeamPeer) {
		<-prepared
		p.hello("control", "submit", "receipts")
		p.bind()
		p.want(teamWire{"type": "submit", "generation": uint64(7), "id": id, "text": wire})
		p.reply(teamTerminal(id, "committed", "input_received", 12, ""))
		p.wantClose()
	}}, nil)
	id = snajpagentFirstAssignmentID(f.member, f.worker.AddID, f.assignment.MessageID)
	wire = teamAssignmentEnvelope("lead", f.assignment.To, f.assignment.Text)
	close(prepared)
	if alternative := snajpagentFirstAssignmentID(f.member, f.worker.AddID, strings.ReplaceAll(f.assignment.MessageID, "-", "")); alternative == id {
		t.Fatal("the native commitment conflated the external IDs")
	}
	root := t.TempDir()
	store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	delivery := useManagedTeamRecords(f, records)
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedAssignment, Session: f.lead.Session, Member: f.member.Member}
	stages := 0
	f.assignmentPlan.Stage = func(ctx context.Context, commitment string) (supervisor.WorkerRequestRef, error) {
		stages++
		attempt, err := store.Load(ctx, key)
		assignment, found, readErr := records.Assignment(ctx, f.member.Session, f.member.Member)
		if err != nil || readErr != nil || !found || attempt.WorkerIssued || attempt.InputIssued || attempt.Claim != nil ||
			assignment.FirstInputID != id || attempt.Intent.Wire != wire || f.memberControl.starts != 0 ||
			commitment != snajpagentFirstAssignmentCommitment(id, wire) {
			t.Fatalf("stage lacked the durable, unclaimed first assignment: %v, %v", err, readErr)
		}
		return f.worker, nil
	}
	delivery.newNativeID = func() (string, error) {
		t.Error("fresh member tried to allocate a replacement input ID")
		return "", ErrSnajpagentTeamConflict
	}
	result, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || !result.Ready || result.NativeID != id || result.Receipt == nil ||
		result.Receipt.Event != "input_received" || f.memberControl.starts != 1 {
		t.Fatalf("first assignment was not accepted: %+v, %v", result, err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
	defer store.Close(context.Background())
	delivery.Records = records
	replay, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || !reflect.DeepEqual(replay, result) || stages != 1 || f.memberControl.starts != 1 ||
		f.connects != 1 || f.readyCalls != 1 {
		t.Fatalf("cold replay repeated an effect: %+v, %v", replay, err)
	}
}

func TestSnajpagentManagedStoreFullEnvelopeColdReplay(t *testing.T) {
	member := "i" + strings.Repeat("m", 63)
	assignmentText := strings.Repeat("<", 20_000)
	reportText := strings.Repeat(">", 20_000)
	assignmentWire := teamAssignmentEnvelope("lead", member, assignmentText)
	reportWire := teamAssignmentEnvelope(member, "lead", reportText)
	if len(assignmentWire) != 20_237 || len(reportWire) != 20_096 {
		t.Fatalf("wire lengths = %d, %d", len(assignmentWire), len(reportWire))
	}
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{func(p snajpagentTeamPeer) {
			p.hello("control", "submit", "receipts")
			p.bind()
			p.want(teamWire{"type": "submit", "generation": uint64(7), "id": teamAssignmentNative, "text": assignmentWire})
			p.reply(teamTerminal(teamAssignmentNative, "committed", "input_received", 12, ""))
			p.wantClose()
		}},
		[]snajpagentTeamPeerHandler{func(p snajpagentTeamPeer) {
			p.hello("control", "steer", "receipts")
			p.bind()
			p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
				"turn_id": teamLeadTurn, "text": reportWire})
			p.reply(teamTerminal(teamReportNative, "committed", "steering_added", 19, teamLeadTurn))
			p.wantClose()
		}})
	setManagedTeamMember(f, member)
	f.assignment.Text, f.report.Text = assignmentText, reportText
	root := t.TempDir()
	store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	delivery := useManagedTeamRecords(f, records)

	assignment, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || assignment.State != SnajpagentTeamAccepted || !assignment.Ready || assignment.NativeID != teamAssignmentNative {
		t.Fatalf("assignment = %+v, error = %v", assignment, err)
	}
	report, err := delivery.Report(t.Context(), f.memberCaller, f.report)
	if err != nil || report.State != SnajpagentTeamAccepted || report.NativeID != teamReportNative {
		t.Fatalf("report = %+v, error = %v", report, err)
	}
	assignmentAttempt, err := store.Load(t.Context(), inputdelivery.ManagedKey{
		Kind: inputdelivery.ManagedAssignment, Session: f.lead.Session, Member: member})
	if err != nil || assignmentAttempt.Intent.Wire != assignmentWire || assignmentAttempt.Claim == nil ||
		assignmentAttempt.Claim.RequestID != teamAssignmentNative || assignmentAttempt.WorkerProof.State != inputdelivery.ManagedProofReady ||
		assignmentAttempt.InputProof.State != inputdelivery.ManagedProofAccepted || !assignmentAttempt.ReadyPublished {
		t.Fatalf("assignment attempt = %+v, error = %v", assignmentAttempt, err)
	}
	reportAttempt, err := store.Load(t.Context(), inputdelivery.ManagedKey{
		Kind: inputdelivery.ManagedReport, Session: f.lead.Session, Member: member, ExternalID: teamReportMessage})
	if err != nil || reportAttempt.Intent.Wire != reportWire || reportAttempt.Claim == nil ||
		reportAttempt.Claim.RequestID != teamReportNative || reportAttempt.InputProof.State != inputdelivery.ManagedProofAccepted ||
		reportAttempt.InputProof.Event != "steering_added" || reportAttempt.InputProof.Sequence != 19 {
		t.Fatalf("report attempt = %+v, error = %v", reportAttempt, err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
	defer store.Close(context.Background())
	delivery = useManagedTeamRecords(f, records)
	if replay, err := delivery.Assign(t.Context(), f.lead, f.assignment); err != nil || !reflect.DeepEqual(replay, assignment) {
		t.Fatalf("cold assignment = %+v, error = %v", replay, err)
	}
	if replay, err := delivery.Report(t.Context(), f.memberCaller, f.report); err != nil || !reflect.DeepEqual(replay, report) {
		t.Fatalf("cold report = %+v, error = %v", replay, err)
	}
	if f.memberControl.starts != 1 || f.connects != 2 || f.readyCalls != 1 {
		t.Fatalf("starts = %d, connections = %d, ready = %d", f.memberControl.starts, f.connects, f.readyCalls)
	}
}

func TestSnajpagentManagedStoreReservedAssignmentProjection(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, nil, nil)
	record := snajpagentTeamAssignmentRecord{Schema: 1, Session: f.member.Session, Lead: f.lead,
		AddID: f.worker.AddID, Member: f.member, WorkerHost: f.host, WorkerRef: f.worker,
		MessageID: f.assignment.MessageID, Wire: teamAssignmentEnvelope("lead", f.member.Member, f.assignment.Text),
		State: SnajpagentTeamReserved}
	attempt, err := snajpagentAssignmentToManaged(record)
	if err != nil {
		t.Fatalf("projection: %v", err)
	}
	if err := attempt.Validate(f.workspace); err != nil {
		t.Fatalf("validate: %v; attempt = %+v; detail bytes = %d", err, attempt, len(attempt.Intent.Detail))
	}
	store, err := inputdelivery.CreateManaged(t.Context(), t.TempDir(), f.workspace, managedTeamGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	if won, err := store.CAS(t.Context(), nil, attempt, allowManagedTeam); err != nil || !won {
		t.Fatalf("reserve = %t, %v", won, err)
	}
	prior := record
	record.State = SnajpagentTeamWorkerIssued
	before, after, err := snajpagentManagedAssignmentPair(prior, record)
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.CAS(t.Context(), &before, after, allowManagedTeam); err != nil || !won {
		t.Fatalf("worker issue = %t, %v", won, err)
	}
	prior = record
	reply := f.memberControl.reply(f.memberControl.request(supervisor.WorkerWireStart))
	record.Worker = reply.Receipt
	record.State = SnajpagentTeamWorkerProved
	before, after, err = snajpagentManagedAssignmentPair(prior, record)
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.CAS(t.Context(), &before, after, allowManagedTeam); err != nil || !won {
		t.Fatalf("worker proof = %t, %v", won, err)
	}
	prior = record
	record.NativeID, record.Owner = teamAssignmentNative, f.memberOwner
	record.Identity = teamIdentity(teamMemberSession, teamMemberOwner, f.member.Directory, f.member.ScopeKey)
	before, after, err = snajpagentManagedAssignmentPair(prior, record)
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.CAS(t.Context(), &before, after, allowManagedTeam); err != nil || !won {
		current, loadErr := store.Load(t.Context(), after.Key)
		t.Fatalf("bind = %t, %v; load = %+v, %v; before equal = %t", won, err, current, loadErr, reflect.DeepEqual(current, before))
	}
	prior = record
	record.State = SnajpagentTeamInputIssued
	before, after, err = snajpagentManagedAssignmentPair(prior, record)
	if err != nil {
		t.Fatal(err)
	}
	if won, err := store.CAS(t.Context(), &before, after, allowManagedTeam); err != nil || !won {
		current, loadErr := store.Load(t.Context(), after.Key)
		t.Fatalf("input issue = %t, %v; load = %+v, %v; before equal = %t", won, err, current, loadErr, reflect.DeepEqual(current, before))
	}
}

func TestSnajpagentManagedStoreRejectsNestedRequestIDMismatch(t *testing.T) {
	foreignID := repeatHex("9")

	t.Run("worker", func(t *testing.T) {
		f := newSnajpagentTeamFixtureWith(t, nil, nil)
		root := t.TempDir()
		store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
		reserved := reservedManagedTeamAssignment(f)
		if _, err := records.ReserveAssignment(t.Context(), reserved); err != nil {
			t.Fatal(err)
		}
		issued := reserved
		issued.State = SnajpagentTeamWorkerIssued
		if err := records.UpdateAssignment(t.Context(), reserved, issued); err != nil {
			t.Fatal(err)
		}
		valid := issued
		valid.State = SnajpagentTeamUnknown
		valid.Worker = &supervisor.WorkerReceipt{RequestID: f.worker.RequestID, State: supervisor.WorkerUnknown}
		mismatch := valid
		copy := *valid.Worker
		copy.RequestID = foreignID
		mismatch.Worker = &copy
		if err := records.UpdateAssignment(t.Context(), issued, mismatch); !errors.Is(err, ErrSnajpagentTeamConflict) {
			t.Fatalf("typed mismatch error = %v", err)
		}
		before, after, err := snajpagentManagedAssignmentPair(issued, valid)
		if err != nil {
			t.Fatal(err)
		}
		after.WorkerProof.Detail, err = snajpagentManagedDetail(snajpagentManagedWorkerDetail{Receipt: mismatch.Worker})
		if err != nil {
			t.Fatal(err)
		}
		if won, err := store.CAS(t.Context(), &before, after, allowManagedTeam); err != nil || !won {
			t.Fatalf("inject mismatch = %t, %v", won, err)
		}
		if err := store.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
		defer store.Close(context.Background())
		if record, found, err := records.Assignment(t.Context(), f.lead.Session, f.member.Member); !errors.Is(err, ErrSnajpagentTeamConflict) || found || record != (snajpagentTeamAssignmentRecord{}) {
			t.Fatalf("cold mismatch = %+v, found = %t, error = %v", record, found, err)
		}
	})

	t.Run("assignment", func(t *testing.T) {
		f := newSnajpagentTeamFixtureWith(t, nil, nil)
		root := t.TempDir()
		store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
		reserved := reservedManagedTeamAssignment(f)
		if _, err := records.ReserveAssignment(t.Context(), reserved); err != nil {
			t.Fatal(err)
		}
		issuedWorker := reserved
		issuedWorker.State = SnajpagentTeamWorkerIssued
		if err := records.UpdateAssignment(t.Context(), reserved, issuedWorker); err != nil {
			t.Fatal(err)
		}
		proved := issuedWorker
		proved.State = SnajpagentTeamWorkerProved
		proved.Worker = &supervisor.WorkerReceipt{RequestID: f.worker.RequestID,
			State: supervisor.WorkerReady, Owner: f.memberOwner}
		if err := records.UpdateAssignment(t.Context(), issuedWorker, proved); err != nil {
			t.Fatal(err)
		}
		bound := proved
		bound.NativeID, bound.Owner = teamAssignmentNative, f.memberOwner
		bound.Identity = teamIdentity(teamMemberSession, teamMemberOwner, f.member.Directory, f.member.ScopeKey)
		if _, err := records.BindAssignment(t.Context(), proved, bound); err != nil {
			t.Fatal(err)
		}
		issuedInput := bound
		issuedInput.State = SnajpagentTeamInputIssued
		if err := records.UpdateAssignment(t.Context(), bound, issuedInput); err != nil {
			t.Fatal(err)
		}
		valid := issuedInput
		valid.State = SnajpagentTeamUnknown
		valid.Receipt = &sessionview.Receipt{RequestID: teamAssignmentNative, Status: sessionview.Unknown}
		mismatch := valid
		copy := *valid.Receipt
		copy.RequestID = foreignID
		mismatch.Receipt = &copy
		if err := records.UpdateAssignment(t.Context(), issuedInput, mismatch); !errors.Is(err, ErrSnajpagentTeamConflict) {
			t.Fatalf("typed mismatch error = %v", err)
		}
		before, after, err := snajpagentManagedAssignmentPair(issuedInput, valid)
		if err != nil {
			t.Fatal(err)
		}
		after.InputProof.Detail, err = snajpagentManagedDetail(snajpagentManagedInputDetail{Receipt: mismatch.Receipt})
		if err != nil {
			t.Fatal(err)
		}
		if won, err := store.CAS(t.Context(), &before, after, allowManagedTeam); err != nil || !won {
			t.Fatalf("inject mismatch = %t, %v", won, err)
		}
		if err := store.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
		defer store.Close(context.Background())
		if record, found, err := records.Assignment(t.Context(), f.lead.Session, f.member.Member); !errors.Is(err, ErrSnajpagentTeamConflict) || found || record != (snajpagentTeamAssignmentRecord{}) {
			t.Fatalf("cold mismatch = %+v, found = %t, error = %v", record, found, err)
		}
	})

	t.Run("report", func(t *testing.T) {
		f := newSnajpagentTeamFixtureWith(t, nil, nil)
		root := t.TempDir()
		store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
		reserved := reservedManagedTeamReport(f)
		if _, err := records.ReserveReport(t.Context(), reserved); err != nil {
			t.Fatal(err)
		}
		issued := reserved
		issued.State = SnajpagentTeamInputIssued
		if err := records.UpdateReport(t.Context(), reserved, issued); err != nil {
			t.Fatal(err)
		}
		valid := issued
		valid.State = SnajpagentTeamUnknown
		valid.Receipt = &sessionview.TurnReceipt{
			Request:   sessionview.TurnRequest{Owner: f.lead.Owner, RequestID: teamReportNative, TurnID: teamLeadTurn},
			Operation: sessionview.TurnSteer,
			Receipt:   sessionview.Receipt{RequestID: teamReportNative, Status: sessionview.Unknown},
		}
		mismatch := valid
		copy := *valid.Receipt
		copy.Receipt.RequestID = foreignID
		mismatch.Receipt = &copy
		if err := records.UpdateReport(t.Context(), issued, mismatch); !errors.Is(err, ErrSnajpagentTeamConflict) {
			t.Fatalf("typed mismatch error = %v", err)
		}
		before, after, err := snajpagentManagedReportPair(issued, valid)
		if err != nil {
			t.Fatal(err)
		}
		after.InputProof.Detail, err = snajpagentManagedDetail(snajpagentManagedReportDetail{Receipt: mismatch.Receipt})
		if err != nil {
			t.Fatal(err)
		}
		if won, err := store.CAS(t.Context(), &before, after, allowManagedTeam); err != nil || !won {
			t.Fatalf("inject mismatch = %t, %v", won, err)
		}
		if err := store.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
		defer store.Close(context.Background())
		if record, found, err := records.Report(t.Context(), f.lead.Session, f.member.Member, f.report.MessageID); !errors.Is(err, ErrSnajpagentTeamConflict) || found || record != (snajpagentTeamReportRecord{}) {
			t.Fatalf("cold mismatch = %+v, found = %t, error = %v", record, found, err)
		}
	})
}

type lossyManagedTeamRecords struct {
	snajpagentTeamRecords
	bind, reserveReport, assignment, report bool
}

func (r *lossyManagedTeamRecords) BindAssignment(ctx context.Context, prior, next snajpagentTeamAssignmentRecord) (snajpagentTeamAssignmentRecord, error) {
	record, err := r.snajpagentTeamRecords.BindAssignment(ctx, prior, next)
	if err == nil && !r.bind {
		r.bind = true
		return snajpagentTeamAssignmentRecord{}, io.ErrUnexpectedEOF
	}
	return record, err
}

func (r *lossyManagedTeamRecords) ReserveReport(ctx context.Context, record snajpagentTeamReportRecord) (snajpagentTeamReportRecord, error) {
	reserved, err := r.snajpagentTeamRecords.ReserveReport(ctx, record)
	if err == nil && !r.reserveReport {
		r.reserveReport = true
		return snajpagentTeamReportRecord{}, io.ErrUnexpectedEOF
	}
	return reserved, err
}

func (r *lossyManagedTeamRecords) UpdateAssignment(ctx context.Context, prior, next snajpagentTeamAssignmentRecord) error {
	err := r.snajpagentTeamRecords.UpdateAssignment(ctx, prior, next)
	if err == nil && next.State == SnajpagentTeamAccepted && !r.assignment {
		r.assignment = true
		return io.ErrUnexpectedEOF
	}
	return err
}

func (r *lossyManagedTeamRecords) UpdateReport(ctx context.Context, prior, next snajpagentTeamReportRecord) error {
	err := r.snajpagentTeamRecords.UpdateReport(ctx, prior, next)
	if err == nil && next.State == SnajpagentTeamAccepted && !r.report {
		r.report = true
		return io.ErrUnexpectedEOF
	}
	return err
}

func TestSnajpagentManagedStoreLostAcknowledgementColdRecovery(t *testing.T) {
	f := newSnajpagentTeamFixture(t)
	root := t.TempDir()
	store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	lossy := &lossyManagedTeamRecords{snajpagentTeamRecords: records, bind: true, reserveReport: true}
	delivery := useManagedTeamRecords(f, lossy)

	firstAssignment, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if !errors.Is(err, io.ErrUnexpectedEOF) || firstAssignment.State != SnajpagentTeamInputIssued || !lossy.assignment {
		t.Fatalf("first assignment = %+v, error = %v", firstAssignment, err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
	delivery = useManagedTeamRecords(f, records)
	assignment, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || assignment.State != SnajpagentTeamAccepted || !assignment.Ready || f.memberControl.starts != 1 || f.connects != 1 {
		t.Fatalf("cold assignment = %+v, error = %v, starts = %d, connections = %d", assignment, err, f.memberControl.starts, f.connects)
	}

	lossy = &lossyManagedTeamRecords{snajpagentTeamRecords: records, bind: true, reserveReport: true}
	delivery = useManagedTeamRecords(f, lossy)
	firstReport, err := delivery.Report(t.Context(), f.memberCaller, f.report)
	if !errors.Is(err, io.ErrUnexpectedEOF) || firstReport.State != SnajpagentTeamInputIssued || !lossy.report {
		t.Fatalf("first report = %+v, error = %v", firstReport, err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
	defer store.Close(context.Background())
	delivery = useManagedTeamRecords(f, records)
	report, err := delivery.Report(t.Context(), f.memberCaller, f.report)
	if err != nil || report.State != SnajpagentTeamAccepted || f.connects != 2 {
		t.Fatalf("cold report = %+v, error = %v, connections = %d", report, err, f.connects)
	}
}

func TestSnajpagentManagedStoreLostIssueAcknowledgementReconcilesOriginal(t *testing.T) {
	f := newSnajpagentTeamFixture(t)
	store, records := openManagedTeamRecords(t, t.TempDir(), f.workspace, true, allowManagedTeam)
	defer store.Close(context.Background())
	lossy := &lossyManagedTeamRecords{snajpagentTeamRecords: records, assignment: true, report: true}
	delivery := useManagedTeamRecords(f, lossy)
	assignment, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || assignment.State != SnajpagentTeamAccepted || !assignment.Ready || !lossy.bind ||
		f.memberControl.starts != 1 || f.connects != 1 {
		t.Fatalf("assignment = %+v, error = %v, bind loss = %t, starts = %d, connections = %d",
			assignment, err, lossy.bind, f.memberControl.starts, f.connects)
	}
	report, err := delivery.Report(t.Context(), f.memberCaller, f.report)
	if err != nil || report.State != SnajpagentTeamAccepted || !lossy.reserveReport || f.connects != 2 {
		t.Fatalf("report = %+v, error = %v, reserve loss = %t, connections = %d",
			report, err, lossy.reserveReport, f.connects)
	}
	if replay, err := delivery.Assign(t.Context(), f.lead, f.assignment); err != nil || !reflect.DeepEqual(replay, assignment) {
		t.Fatalf("assignment replay = %+v, error = %v", replay, err)
	}
	if replay, err := delivery.Report(t.Context(), f.memberCaller, f.report); err != nil || !reflect.DeepEqual(replay, report) {
		t.Fatalf("report replay = %+v, error = %v", replay, err)
	}
	if f.memberControl.starts != 1 || f.connects != 2 {
		t.Fatalf("repeated effect: starts = %d, connections = %d", f.memberControl.starts, f.connects)
	}
}

func TestSnajpagentManagedStoreRetainsPendingAcrossColdMiss(t *testing.T) {
	unknown := teamWire{"type": "result", "id": teamReportNative, "status": "unknown"}
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
		[]snajpagentTeamPeerHandler{
			func(p snajpagentTeamPeer) {
				p.hello("control", "steer", "receipts")
				p.bind()
				p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
					"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", fReportText)})
				p.reply(teamWire{"type": "result", "id": teamReportNative, "status": "pending", "turn_id": teamLeadTurn})
			},
			func(p snajpagentTeamPeer) {
				p.hello("steer", "receipts")
				p.want(teamWire{"type": "receipt", "id": teamReportNative})
				p.reply(unknown)
				p.wantClose()
			},
		})
	root := t.TempDir()
	store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	delivery := useManagedTeamRecords(f, records)
	if assignment, err := delivery.Assign(t.Context(), f.lead, f.assignment); err != nil || !assignment.Ready {
		t.Fatalf("assignment = %+v, error = %v", assignment, err)
	}
	first, err := delivery.Report(t.Context(), f.memberCaller, f.report)
	if !errors.Is(err, io.EOF) || first.State != SnajpagentTeamPending || first.Receipt == nil {
		t.Fatalf("first report = %+v, error = %v", first, err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
	defer store.Close(context.Background())
	delivery = useManagedTeamRecords(f, records)
	second, err := delivery.Report(t.Context(), f.memberCaller, f.report)
	if err != nil || !reflect.DeepEqual(second, first) {
		t.Fatalf("cold passive miss = %+v, error = %v, want %+v", second, err, first)
	}
	attempt, err := store.Load(t.Context(), inputdelivery.ManagedKey{Kind: inputdelivery.ManagedReport,
		Session: f.lead.Session, Member: f.member.Member, ExternalID: teamReportMessage})
	if err != nil || attempt.InputProof.State != inputdelivery.ManagedProofPending || attempt.InputProof.Sequence != 0 {
		t.Fatalf("saved report = %+v, error = %v", attempt, err)
	}
}

func TestSnajpagentManagedStoreUnexpectedAssignmentEvidenceColdReplay(t *testing.T) {
	for _, test := range []struct {
		name    string
		event   string
		pending bool
	}{
		{"immediate queue", "future_turn_queued", false},
		{"pending then steer", "steering_added", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			unknown := teamWire{"type": "result", "id": teamAssignmentNative, "status": "unknown"}
			unexpected := teamTerminal(teamAssignmentNative, "committed", test.event, 13, "")
			f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
				func(p snajpagentTeamPeer) {
					p.hello("control", "submit", "receipts")
					p.bind()
					p.want(teamWire{"type": "submit", "generation": uint64(7), "id": teamAssignmentNative,
						"text": teamAssignmentEnvelope("lead", "implementer0", "Implement the exact package.")})
					if test.pending {
						p.reply(teamWire{"type": "result", "id": teamAssignmentNative, "status": "pending"})
					}
					p.reply(unexpected)
					p.wantClose()
				},
				func(p snajpagentTeamPeer) {
					p.hello("receipts")
					p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
					p.reply(unexpected)
					p.wantClose()
				},
				func(p snajpagentTeamPeer) {
					p.hello("receipts")
					p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
					p.reply(unknown)
					p.wantClose()
				},
				func(p snajpagentTeamPeer) {
					p.hello("receipts")
					p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
					p.reply(teamTerminal(teamAssignmentNative, "committed", "input_received", 14, ""))
					p.wantClose()
				},
			}, nil)
			root := t.TempDir()
			store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
			delivery := useManagedTeamRecords(f, records)

			first, err := delivery.Assign(t.Context(), f.lead, f.assignment)
			if !errors.Is(err, inputadapter.ErrUnexpectedAdmission) || first.State != SnajpagentTeamUnknown ||
				first.Receipt == nil || first.Receipt.RequestID != teamAssignmentNative ||
				first.Receipt.Status != sessionview.Committed || first.Receipt.Event != test.event || first.Receipt.Sequence != 13 {
				t.Fatalf("first = %+v, error = %v", first, err)
			}
			attempt, err := store.Load(t.Context(), inputdelivery.ManagedKey{
				Kind: inputdelivery.ManagedAssignment, Session: f.lead.Session, Member: f.member.Member})
			if err != nil || attempt.InputProof.State != inputdelivery.ManagedProofUnexpected ||
				attempt.InputProof.RequestID != teamAssignmentNative || attempt.InputProof.Event != test.event ||
				attempt.InputProof.Sequence != 13 {
				t.Fatalf("saved unexpected = %+v, error = %v", attempt, err)
			}
			if err := store.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
			defer store.Close(context.Background())
			observed := &countingManagedTeamRecords{snajpagentTeamRecords: records}
			delivery = useManagedTeamRecords(f, observed)
			second, err := delivery.Assign(t.Context(), f.lead, f.assignment)
			if !errors.Is(err, inputadapter.ErrUnexpectedAdmission) || !reflect.DeepEqual(second, first) || observed.assignments != 0 {
				t.Fatalf("cold unexpected = %+v, error = %v, writes = %d, want %+v",
					second, err, observed.assignments, first)
			}
			third, err := delivery.Assign(t.Context(), f.lead, f.assignment)
			if err != nil || !reflect.DeepEqual(third, first) || observed.assignments != 0 {
				t.Fatalf("cold miss = %+v, error = %v, writes = %d, want %+v",
					third, err, observed.assignments, first)
			}
			fourth, err := delivery.Assign(t.Context(), f.lead, f.assignment)
			if !errors.Is(err, ErrSnajpagentTeamConflict) || !reflect.DeepEqual(fourth, first) ||
				f.memberControl.starts != 1 || f.connects != 4 || observed.assignments != 0 {
				t.Fatalf("contradiction = %+v, error = %v, starts = %d, connects = %d, writes = %d, want %+v",
					fourth, err, f.memberControl.starts, f.connects, observed.assignments, first)
			}
		})
	}
}

type countingManagedTeamRecords struct {
	snajpagentTeamRecords
	assignments int
}

func (r *countingManagedTeamRecords) UpdateAssignment(ctx context.Context, prior, next snajpagentTeamAssignmentRecord) error {
	r.assignments++
	return r.snajpagentTeamRecords.UpdateAssignment(ctx, prior, next)
}

type managedTeamWorkerObservations struct {
	fixture          *snajpagentTeamFixture
	starts, inspects int
}

func (m *managedTeamWorkerObservations) Start(_ context.Context, request supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error) {
	m.starts++
	if request != m.fixture.memberControl.request(supervisor.WorkerWireStart) {
		return supervisor.WorkerWireReply{}, ErrSnajpagentTeamConflict
	}
	return supervisor.WorkerWireReply{Request: request, Outcome: supervisor.WorkerHeld}, nil
}

func (m *managedTeamWorkerObservations) Inspect(_ context.Context, request supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error) {
	m.inspects++
	if request != m.fixture.memberControl.request(supervisor.WorkerWireInspect) {
		return supervisor.WorkerWireReply{}, ErrSnajpagentTeamConflict
	}
	receipt := supervisor.WorkerReceipt{RequestID: m.fixture.worker.RequestID, State: supervisor.WorkerUnknown}
	return supervisor.WorkerWireReply{Request: request, Outcome: supervisor.WorkerFound, Receipt: &receipt}, nil
}

func TestSnajpagentManagedStoreReceiptlessWorkerObservationLeavesIssued(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, nil, nil)
	root := t.TempDir()
	store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	delivery := useManagedTeamRecords(f, records)
	members := &managedTeamWorkerObservations{fixture: f}
	delivery.Members = members
	first, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || first.State != SnajpagentTeamWorkerIssued || first.Worker != nil || members.starts != 1 {
		t.Fatalf("receipt-less first = %+v, error = %v, starts = %d", first, err, members.starts)
	}
	attempt, err := store.Load(t.Context(), inputdelivery.ManagedKey{
		Kind: inputdelivery.ManagedAssignment, Session: f.lead.Session, Member: f.member.Member})
	if err != nil || !reflect.DeepEqual(attempt.WorkerProof, inputdelivery.ManagedWorkerProof{}) {
		t.Fatalf("receipt-less attempt = %+v, error = %v", attempt, err)
	}
	second, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || second.State != SnajpagentTeamUnknown || second.Worker == nil ||
		second.Worker.State != supervisor.WorkerUnknown || members.starts != 1 || members.inspects != 1 {
		t.Fatalf("exact second = %+v, error = %v, starts = %d, inspects = %d",
			second, err, members.starts, members.inspects)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
	defer store.Close(context.Background())
	cold, found, err := records.Assignment(t.Context(), f.lead.Session, f.member.Member)
	if err != nil || !found || !reflect.DeepEqual(cold.assignmentResult(), second) {
		t.Fatalf("cold exact = %+v, found = %t, error = %v, want %+v", cold, found, err, second)
	}
}

func TestSnajpagentManagedStoreReceiptlessInputObservationLeavesIssued(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
		func(p snajpagentTeamPeer) {
			p.hello("control", "submit", "receipts")
			p.want(teamWire{"type": "reserve"})
			p.reply(teamWire{"type": "error", "message": "session already has a controller or reservation"})
			p.wantClose()
		},
		func(p snajpagentTeamPeer) {
			p.hello("receipts")
			p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
			p.reply(teamWire{"type": "result", "id": teamAssignmentNative, "status": "unknown"})
			p.wantClose()
		},
	}, nil)
	root := t.TempDir()
	store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	delivery := useManagedTeamRecords(f, records)
	first, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if !errors.Is(err, sessionview.ErrControllerBusy) || first.State != SnajpagentTeamInputIssued || first.Receipt != nil {
		t.Fatalf("receipt-less first = %+v, error = %v", first, err)
	}
	attempt, err := store.Load(t.Context(), inputdelivery.ManagedKey{
		Kind: inputdelivery.ManagedAssignment, Session: f.lead.Session, Member: f.member.Member})
	if err != nil || !reflect.DeepEqual(attempt.InputProof, inputdelivery.ManagedInputProof{}) {
		t.Fatalf("receipt-less attempt = %+v, error = %v", attempt, err)
	}
	second, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || second.State != SnajpagentTeamUnknown || second.Receipt == nil ||
		second.Receipt.RequestID != teamAssignmentNative || second.Receipt.Status != sessionview.Unknown ||
		f.memberControl.starts != 1 || f.connects != 2 {
		t.Fatalf("exact second = %+v, error = %v, starts = %d, connects = %d",
			second, err, f.memberControl.starts, f.connects)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
	defer store.Close(context.Background())
	cold, found, err := records.Assignment(t.Context(), f.lead.Session, f.member.Member)
	if err != nil || !found || !reflect.DeepEqual(cold.assignmentResult(), second) {
		t.Fatalf("cold exact = %+v, found = %t, error = %v, want %+v", cold, found, err, second)
	}
}

type pendingAssignmentRecords struct {
	snajpagentTeamRecords
	saved chan struct{}
	once  sync.Once
	saves int
}

func (r *pendingAssignmentRecords) UpdateAssignment(ctx context.Context, prior, next snajpagentTeamAssignmentRecord) error {
	err := r.snajpagentTeamRecords.UpdateAssignment(ctx, prior, next)
	if err == nil && next.State == SnajpagentTeamPending {
		r.saves++
		r.once.Do(func() { close(r.saved) })
	}
	return err
}

func TestSnajpagentManagedStoreAssignmentPendingPrecedesTerminalWait(t *testing.T) {
	pendingSent, release := make(chan struct{}), make(chan struct{})
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
		func(p snajpagentTeamPeer) {
			p.hello("control", "submit", "receipts")
			p.bind()
			p.want(teamWire{"type": "submit", "generation": uint64(7), "id": teamAssignmentNative,
				"text": teamAssignmentEnvelope("lead", "implementer0", "Implement the exact package.")})
			p.reply(teamWire{"type": "result", "id": teamAssignmentNative, "status": "pending"})
			close(pendingSent)
			<-release
		},
		func(p snajpagentTeamPeer) {
			p.hello("receipts")
			p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
			p.reply(teamWire{"type": "result", "id": teamAssignmentNative, "status": "unknown"})
			p.wantClose()
		},
	}, nil)
	root := t.TempDir()
	store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	observed := &pendingAssignmentRecords{snajpagentTeamRecords: records, saved: make(chan struct{})}
	delivery := useManagedTeamRecords(f, observed)
	type result struct {
		value SnajpagentTeamAssignmentResult
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := delivery.Assign(t.Context(), f.lead, f.assignment)
		done <- result{value: value, err: err}
	}()
	<-pendingSent
	savedBeforeWait := false
	select {
	case <-observed.saved:
		savedBeforeWait = true
	case <-time.After(2 * time.Second):
	}
	close(release)
	first := <-done
	if !savedBeforeWait {
		t.Fatal("Pending was not durable before the terminal wait")
	}
	if !errors.Is(first.err, io.EOF) || first.value.State != SnajpagentTeamPending ||
		first.value.Receipt == nil || first.value.Receipt.Status != sessionview.Pending || observed.saves != 1 {
		t.Fatalf("first = %+v, error = %v, saves = %d", first.value, first.err, observed.saves)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, records = openManagedTeamRecords(t, root, f.workspace, false, allowManagedTeam)
	defer store.Close(context.Background())
	second, err := useManagedTeamRecords(f, records).Assign(t.Context(), f.lead, f.assignment)
	if err != nil || !reflect.DeepEqual(second, first.value) || f.memberControl.starts != 1 || f.connects != 2 {
		t.Fatalf("cold miss = %+v, error = %v, starts = %d, connects = %d, want %+v",
			second, err, f.memberControl.starts, f.connects, first.value)
	}
}

func TestSnajpagentManagedStoreNativeCollisionRetriesUniqueClaim(t *testing.T) {
	uniqueID := "88888888888888888888888888888888"
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{func(p snajpagentTeamPeer) {
			p.hello("control", "submit", "receipts")
			p.bind()
			p.want(teamWire{"type": "submit", "generation": uint64(7), "id": uniqueID,
				"text": teamAssignmentEnvelope("lead", "implementer0", fAssignmentText)})
			p.reply(teamTerminal(uniqueID, "committed", "input_received", 12, ""))
			p.wantClose()
		}}, nil)
	f.ids = []string{teamAssignmentNative, uniqueID}
	root := t.TempDir()
	store, records := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	defer store.Close(context.Background())
	occupiedClaim := inputdelivery.ManagedClaim{SessionID: teamMemberSession, InstanceID: teamMemberOwner,
		RequestID: teamAssignmentNative}
	occupied := managedCollisionAttempt(f.workspace, occupiedClaim)
	if won, err := store.CAS(t.Context(), nil, occupied, allowManagedTeam); err != nil || !won {
		t.Fatalf("seed collision = %t, %v", won, err)
	}
	result, err := useManagedTeamRecords(f, records).Assign(t.Context(), f.lead, f.assignment)
	if err != nil || result.State != SnajpagentTeamAccepted || result.NativeID != uniqueID || f.memberControl.starts != 1 {
		t.Fatalf("assignment = %+v, error = %v, starts = %d", result, err, f.memberControl.starts)
	}
	if got, err := store.Claimed(t.Context(), occupiedClaim); err != nil || got.Key != occupied.Key {
		t.Fatalf("occupied claim = %+v, %v", got, err)
	}
	got, err := store.Claimed(t.Context(), inputdelivery.ManagedClaim{SessionID: teamMemberSession,
		InstanceID: teamMemberOwner, RequestID: uniqueID})
	if err != nil || got.Key.Kind != inputdelivery.ManagedAssignment || got.Key.Member != f.member.Member {
		t.Fatalf("assignment claim = %+v, %v", got, err)
	}
}

func TestSnajpagentManagedStoreAdmissionConflictIsNotCollisionRetry(t *testing.T) {
	uniqueID := "88888888888888888888888888888888"
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{func(p snajpagentTeamPeer) {
			p.hello("control", "submit", "receipts")
			p.wantClose()
		}}, nil)
	f.ids = []string{teamAssignmentNative, uniqueID}
	root := t.TempDir()
	store, _ := openManagedTeamRecords(t, root, f.workspace, true, allowManagedTeam)
	defer store.Close(context.Background())
	occupiedClaim := inputdelivery.ManagedClaim{SessionID: teamMemberSession, InstanceID: teamMemberOwner,
		RequestID: teamAssignmentNative}
	occupied := managedCollisionAttempt(f.workspace, occupiedClaim)
	if won, err := store.CAS(t.Context(), nil, occupied, allowManagedTeam); err != nil || !won {
		t.Fatalf("seed collision = %t, %v", won, err)
	}
	records := newSnajpagentManagedRecords(store, func(ctx context.Context, candidate inputdelivery.ManagedAttempt) error {
		if candidate.Claim != nil && candidate.Claim.RequestID == teamAssignmentNative {
			return inputdelivery.ErrConflict
		}
		return ctx.Err()
	})
	result, err := useManagedTeamRecords(f, records).Assign(t.Context(), f.lead, f.assignment)
	if !errors.Is(err, inputdelivery.ErrConflict) || errors.Is(err, errSnajpagentTeamIDCollision) ||
		result.State != SnajpagentTeamWorkerProved || result.NativeID != "" || f.memberControl.starts != 1 ||
		f.connects != 1 || len(f.ids) != 1 || f.ids[0] != uniqueID {
		t.Fatalf("assignment = %+v, error = %v, starts = %d, connections = %d, remaining IDs = %v",
			result, err, f.memberControl.starts, f.connects, f.ids)
	}
}

func TestSnajpagentManagedStoreAdmissionDenialAndRetirementHold(t *testing.T) {
	t.Run("admission denial", func(t *testing.T) {
		f := newSnajpagentTeamFixtureWith(t, nil, nil)
		denied := errors.New("managed Team admission withdrawn")
		store, records := openManagedTeamRecords(t, t.TempDir(), f.workspace, true,
			func(context.Context, inputdelivery.ManagedAttempt) error { return denied })
		defer store.Close(context.Background())
		result, err := useManagedTeamRecords(f, records).Assign(t.Context(), f.lead, f.assignment)
		if !errors.Is(err, denied) || result != (SnajpagentTeamAssignmentResult{}) ||
			f.memberControl.starts != 0 || f.connects != 0 {
			t.Fatalf("assignment = %+v, error = %v, starts = %d, connections = %d",
				result, err, f.memberControl.starts, f.connects)
		}
		_, err = store.Load(t.Context(), inputdelivery.ManagedKey{Kind: inputdelivery.ManagedAssignment,
			Session: f.lead.Session, Member: f.member.Member})
		if !errors.Is(err, inputdelivery.ErrNotFound) {
			t.Fatalf("denied row = %v", err)
		}
	})

	t.Run("retired attempt", func(t *testing.T) {
		f := newSnajpagentTeamFixtureWith(t, nil, nil)
		store, records := openManagedTeamRecords(t, t.TempDir(), f.workspace, true, allowManagedTeam)
		defer store.Close(context.Background())
		record := reservedManagedTeamAssignment(f)
		if _, err := records.ReserveAssignment(t.Context(), record); err != nil {
			t.Fatal(err)
		}
		attempt, err := store.Load(t.Context(), inputdelivery.ManagedKey{Kind: inputdelivery.ManagedAssignment,
			Session: f.lead.Session, Member: f.member.Member})
		if err != nil {
			t.Fatal(err)
		}
		retired := attempt
		retired.Retired = true
		if won, err := store.CAS(t.Context(), &attempt, retired, allowManagedTeam); err != nil || !won {
			t.Fatalf("retire = %t, %v", won, err)
		}
		result, err := useManagedTeamRecords(f, records).Assign(t.Context(), f.lead, f.assignment)
		if !errors.Is(err, ErrSnajpagentTeamHeld) || result != (SnajpagentTeamAssignmentResult{}) ||
			f.memberControl.starts != 0 || f.connects != 0 {
			t.Fatalf("assignment = %+v, error = %v, starts = %d, connections = %d",
				result, err, f.memberControl.starts, f.connects)
		}
	})
}

func TestSnajpagentManagedStoreExactExternalReportKeys(t *testing.T) {
	plainID := strings.ReplaceAll(teamReportMessage, "-", "")
	secondNative := "88888888888888888888888888888888"
	leadHandler := func(nativeID string) snajpagentTeamPeerHandler {
		return func(p snajpagentTeamPeer) {
			p.hello("control", "steer", "receipts")
			p.bind()
			p.want(teamWire{"type": "steer", "generation": uint64(7), "id": nativeID,
				"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", fReportText)})
			p.reply(teamTerminal(nativeID, "committed", "steering_added", 19, teamLeadTurn))
			p.wantClose()
		}
	}
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
		[]snajpagentTeamPeerHandler{leadHandler(teamReportNative), leadHandler(secondNative)})
	f.ids = []string{teamAssignmentNative, teamReportNative, secondNative}
	store, records := openManagedTeamRecords(t, t.TempDir(), f.workspace, true, allowManagedTeam)
	defer store.Close(context.Background())
	delivery := useManagedTeamRecords(f, records)
	if result, err := delivery.Assign(t.Context(), f.lead, f.assignment); err != nil || !result.Ready {
		t.Fatalf("assignment = %+v, error = %v", result, err)
	}
	first, err := delivery.Report(t.Context(), f.memberCaller, f.report)
	if err != nil || first.NativeID != teamReportNative {
		t.Fatalf("first report = %+v, error = %v", first, err)
	}
	secondRequest := f.report
	secondRequest.MessageID = plainID
	second, err := delivery.Report(t.Context(), f.memberCaller, secondRequest)
	if err != nil || second.NativeID != secondNative || first.MessageID == second.MessageID {
		t.Fatalf("second report = %+v, error = %v", second, err)
	}
	changed := f.report
	changed.Text = "A contradictory report."
	connections := f.connects
	conflict, err := delivery.Report(t.Context(), f.memberCaller, changed)
	if !errors.Is(err, ErrSnajpagentTeamConflict) || !reflect.DeepEqual(conflict, first) || f.connects != connections {
		t.Fatalf("conflict = %+v, error = %v, connections = %d, want %d", conflict, err, f.connects, connections)
	}
}

const (
	fAssignmentText = "Implement the exact package."
	fReportText     = "Implemented and verified."
)

func reservedManagedTeamAssignment(f *snajpagentTeamFixture) snajpagentTeamAssignmentRecord {
	return snajpagentTeamAssignmentRecord{Schema: 1, Session: f.member.Session, Lead: f.lead,
		AddID: f.worker.AddID, Member: f.member, WorkerHost: f.host, WorkerRef: f.worker,
		MessageID: f.assignment.MessageID, Wire: teamAssignmentEnvelope("lead", f.member.Member, f.assignment.Text),
		State: SnajpagentTeamReserved}
}

func reservedManagedTeamReport(f *snajpagentTeamFixture) snajpagentTeamReportRecord {
	return snajpagentTeamReportRecord{Schema: 1, Session: f.lead.Session, Member: f.memberCaller,
		Lead: f.lead, LeadOwner: f.leadOwner, LeadDotdir: f.reportPlan.LeadDotdir,
		LeadExecutable: f.reportPlan.LeadExecutable, LeadCgroup: f.reportPlan.LeadCgroup,
		TurnID: teamLeadTurn, MessageID: f.report.MessageID, NativeID: teamReportNative,
		AssignmentID: f.report.AssignmentID,
		Wire:         teamAssignmentEnvelope(f.member.Member, "lead", f.report.Text), State: SnajpagentTeamReserved}
}

func managedCollisionAttempt(workspace string, claim inputdelivery.ManagedClaim) inputdelivery.ManagedAttempt {
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect,
		Session: snajpagentManagedCollisionSession(workspace), Member: "lead", Conversation: "original-ready-lead",
		ExternalID: "99999999999999999999999999999999"}
	wire := "Existing direct input."
	return inputdelivery.ManagedAttempt{Schema: 1, Key: key,
		Intent: inputdelivery.ManagedIntent{Caller: "lead", Target: key.Conversation, Incarnation: repeatHex("f"),
			BindingRevision: 1, Selection: repeatHex("e"), Operation: key.ExternalID, Mode: key.Kind, Wire: wire,
			ControllerGeneration: 1, Frontier: inputdelivery.ManagedFrontier{Sequence: 1, End: 1, SHA256: repeatHex("d")},
			TextSHA256: inputdelivery.ManagedTextSHA256(wire), Detail: json.RawMessage(`{"version":1}`)},
		Claim: &claim}
}

func snajpagentManagedCollisionSession(workspace string) agentbackend.SessionRef {
	return agentbackend.SessionRef{Workspace: workspace, Slug: "2026-12-12-team-fixture", Incarnation: repeatHex("a")}
}
