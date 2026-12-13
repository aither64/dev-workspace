//go:build linux

package teamruntime

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/inputadapter"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

const (
	teamLeadSession       = "11111111111111111111111111111111"
	teamLeadOwner         = "22222222222222222222222222222222"
	teamMemberSession     = "33333333333333333333333333333333"
	teamMemberOwner       = "44444444444444444444444444444444"
	teamAssignmentNative  = "55555555555555555555555555555555"
	teamReportNative      = "66666666666666666666666666666666"
	teamLeadTurn          = "77777777777777777777777777777777"
	teamAssignmentMessage = "12345678-1234-4234-8234-123456789abc"
	teamReportMessage     = "87654321-4321-4321-8321-cba987654321"
	teamTestMessageLimit  = 6*20_237 + 16<<10
)

type snajpagentTeamFixture struct {
	t              *testing.T
	workspace      string
	lead           SnajpagentTeamCaller
	member         SnajpagentTeamMemberRoute
	memberCaller   SnajpagentTeamCaller
	memberOwner    ownerlaunch.Owner
	leadOwner      ownerlaunch.Owner
	memberSocket   string
	leadSocket     string
	host           supervisor.WorkerHostRef
	worker         supervisor.WorkerRequestRef
	memberControl  *snajpagentMemberFixture
	records        *snajpagentTeamFixtureRecords
	assignment     SnajpagentTeamAssignment
	report         SnajpagentTeamReport
	assignmentPlan SnajpagentTeamAssignmentAdmission
	reportPlan     SnajpagentTeamReportAdmission
	ids            []string
	idMu           sync.Mutex
	checks         int
	releases       int
	readyCalls     int
	ircCalls       int
	providerCalls  int
	backendCalls   int
	assignErr      error
	reportErr      error
	checkErr       error
	peerErr        error
	peerFailAt     int
	connects       int
	peerChecks     int
	readyErrAfter  error
	readyErrUsed   bool
}

func newSnajpagentTeamFixture(t *testing.T) *snajpagentTeamFixture {
	return newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamLead})
}

type snajpagentTeamPeerHandler func(snajpagentTeamPeer)

func defaultSnajpagentTeamMember(p snajpagentTeamPeer) {
	p.hello("control", "submit", "receipts")
	p.bind()
	p.want(teamWire{"type": "submit", "generation": uint64(7), "id": teamAssignmentNative,
		"text": teamAssignmentEnvelope("lead", "implementer0", "Implement the exact package.")})
	p.reply(teamTerminal(teamAssignmentNative, "committed", "input_received", 12, ""))
	p.wantClose()
}

func defaultSnajpagentTeamLead(p snajpagentTeamPeer) {
	p.hello("control", "steer", "receipts")
	p.bind()
	p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
		"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", "Implemented and verified.")})
	p.reply(teamTerminal(teamReportNative, "committed", "steering_added", 19, teamLeadTurn))
	p.wantClose()
}

func newSnajpagentTeamFixtureWith(t *testing.T, memberHandlers, leadHandlers []snajpagentTeamPeerHandler) *snajpagentTeamFixture {
	t.Helper()
	workspace := t.TempDir()
	sessionRef := agentbackend.SessionRef{Workspace: workspace, Slug: "2026-12-12-team-fixture",
		Incarnation: repeatHex("a")}
	lead := SnajpagentTeamCaller{Session: sessionRef, Member: "lead", Incarnation: repeatHex("b"),
		Identity: teamIdentity(teamLeadSession, teamLeadOwner, filepath.Join(workspace, "lead"), "lead-scope"),
		Owner:    sessionview.Identity{SessionID: teamLeadSession, InstanceID: teamLeadOwner}}
	memberSocket := startSnajpagentTeamOwners(t, teamMemberSession, teamMemberOwner, memberHandlers)
	leadSocket := startSnajpagentTeamOwners(t, teamLeadSession, teamLeadOwner, leadHandlers)
	member := SnajpagentTeamMemberRoute{Session: sessionRef, Member: "implementer0",
		Incarnation: repeatHex("c"), ScopeKey: "member-scope", Directory: filepath.Join(workspace, "member"),
		Executable: filepath.Join(workspace, "bin", "snajpagent"), Cgroup: "/fixture.slice/member.scope"}
	host := supervisor.WorkerHostRef{InstanceID: "11111111-1111-4111-8111-111111111111",
		RequestID: "22222222-2222-4222-8222-222222222222", Digest: repeatHex("d"),
		BootID: "33333333-3333-4333-8333-333333333333", InvocationID: "88888888888888888888888888888888",
		PID: 1234, PIDStart: "5678"}
	worker := supervisor.WorkerRequestRef{Member: member.Member,
		RequestID: "44444444-4444-4444-8444-444444444444", Digest: repeatHex("e"),
		AddID: "55555555-5555-4555-8555-555555555555", MemberIncarnation: member.Incarnation}
	owner := ownerlaunch.Owner{SessionID: teamMemberSession, InstanceID: teamMemberOwner,
		PID: 2345, StartTicks: 6789, BootID: host.BootID}
	leadOwner := ownerlaunch.Owner{SessionID: teamLeadSession, InstanceID: teamLeadOwner,
		PID: 3456, StartTicks: 7890, BootID: host.BootID}
	fixture := &snajpagentTeamFixture{t: t, workspace: workspace, lead: lead, member: member,
		host: host, worker: worker, ids: []string{teamAssignmentNative, teamReportNative}, memberOwner: owner,
		leadOwner: leadOwner, memberSocket: memberSocket, leadSocket: leadSocket,
		memberControl: &snajpagentMemberFixture{host: host, worker: worker, owner: owner},
		records:       newSnajpagentTeamFixtureRecords(t),
		assignment: SnajpagentTeamAssignment{MessageID: teamAssignmentMessage, To: member.Member,
			Text: "Implement the exact package."},
		report: SnajpagentTeamReport{MessageID: teamReportMessage, AssignmentID: teamAssignmentMessage,
			Text: "Implemented and verified."}}
	fixture.memberCaller = SnajpagentTeamCaller{Session: sessionRef, Member: member.Member,
		Incarnation: member.Incarnation,
		Identity:    teamIdentity(teamMemberSession, teamMemberOwner, member.Directory, member.ScopeKey),
		Owner:       sessionview.Identity{SessionID: teamMemberSession, InstanceID: teamMemberOwner}}
	lease := SnajpagentTeamLease{Check: func(ctx context.Context) error {
		fixture.checks++
		if fixture.checkErr != nil {
			return fixture.checkErr
		}
		return ctx.Err()
	}, Release: func() { fixture.releases++ }}
	fixture.assignmentPlan = SnajpagentTeamAssignmentAdmission{SnajpagentTeamLease: lease,
		Lead: lead, AddID: worker.AddID, Member: member, WorkerHost: host, Worker: worker,
		Ready: func(ctx context.Context, result SnajpagentTeamAssignmentResult) error {
			fixture.readyCalls++
			if err := fixture.records.publishReady(ctx, result); err != nil {
				return err
			}
			if fixture.readyErrAfter != nil && !fixture.readyErrUsed {
				fixture.readyErrUsed = true
				return fixture.readyErrAfter
			}
			return nil
		}}
	fixture.reportPlan = SnajpagentTeamReportAdmission{SnajpagentTeamLease: lease, Member: fixture.memberCaller,
		Lead: lead, LeadOwner: leadOwner, LeadDotdir: lead.Identity.Directory,
		LeadExecutable: filepath.Join(workspace, "bin", "snajpagent"), LeadCgroup: "/fixture.slice/lead.scope",
		TurnID: teamLeadTurn}
	return fixture
}

func (f *snajpagentTeamFixture) delivery() SnajpagentTeamDelivery {
	return SnajpagentTeamDelivery{Admission: snajpagentTeamAdmissionFixture{fixture: f},
		Members: f.memberControl, Records: f.records.reopen(), connectView: f.connectView, newNativeID: func() (string, error) {
			f.idMu.Lock()
			defer f.idMu.Unlock()
			if len(f.ids) == 0 {
				return "", errors.New("fixture native ID exhausted")
			}
			id := f.ids[0]
			f.ids = f.ids[1:]
			return id, nil
		}}
}

func (f *snajpagentTeamFixture) connectView(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, cgroup string) (*sessionview.Client, func(context.Context) error, error) {
	f.connects++
	var socket string
	switch owner {
	case f.memberOwner:
		if dotdir != f.member.Directory || executable != f.member.Executable || cgroup != f.member.Cgroup {
			return nil, nil, sessionview.ErrIdentity
		}
		socket = f.memberSocket
	case f.leadOwner:
		if dotdir != f.reportPlan.LeadDotdir || executable != f.reportPlan.LeadExecutable || cgroup != f.reportPlan.LeadCgroup {
			return nil, nil, sessionview.ErrIdentity
		}
		socket = f.leadSocket
	default:
		return nil, nil, sessionview.ErrIdentity
	}
	client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
	if err != nil {
		return nil, nil, err
	}
	return client, func(ctx context.Context) error {
		f.peerChecks++
		if f.peerErr != nil && (f.peerFailAt == 0 || f.peerChecks >= f.peerFailAt) {
			return f.peerErr
		}
		return ctx.Err()
	}, nil
}

type snajpagentTeamAdmissionFixture struct{ fixture *snajpagentTeamFixture }

func (a snajpagentTeamAdmissionFixture) Assign(_ context.Context, caller SnajpagentTeamCaller, request SnajpagentTeamAssignment) (SnajpagentTeamAssignmentAdmission, error) {
	if a.fixture.assignErr != nil {
		return SnajpagentTeamAssignmentAdmission{}, a.fixture.assignErr
	}
	if caller != a.fixture.lead || request.To != a.fixture.member.Member {
		return SnajpagentTeamAssignmentAdmission{}, ErrSnajpagentTeamPolicy
	}
	return a.fixture.assignmentPlan, nil
}

func (a snajpagentTeamAdmissionFixture) Report(_ context.Context, caller SnajpagentTeamCaller, request SnajpagentTeamReport) (SnajpagentTeamReportAdmission, error) {
	if a.fixture.reportErr != nil {
		return SnajpagentTeamReportAdmission{}, a.fixture.reportErr
	}
	if caller != a.fixture.memberCaller || request.AssignmentID != a.fixture.assignment.MessageID {
		return SnajpagentTeamReportAdmission{}, ErrSnajpagentTeamPolicy
	}
	return a.fixture.reportPlan, nil
}

func TestSnajpagentTeamFirstAssignmentAndAuthenticatedReport(t *testing.T) {
	f := newSnajpagentTeamFixture(t)
	assignment, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || assignment.State != SnajpagentTeamAccepted || !assignment.Ready ||
		assignment.MessageID != teamAssignmentMessage || assignment.NativeID != teamAssignmentNative ||
		assignment.Receipt == nil || assignment.Receipt.Event != "input_received" || assignment.Receipt.Sequence != 12 ||
		assignment.Worker == nil || assignment.Worker.Owner.InstanceID != teamMemberOwner {
		t.Fatalf("assignment = %+v, error = %v", assignment, err)
	}
	report, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || report.State != SnajpagentTeamAccepted || report.MessageID != teamReportMessage ||
		report.AssignmentID != teamAssignmentMessage || report.NativeID != teamReportNative ||
		report.Receipt == nil || report.Receipt.Event != "steering_added" || report.Receipt.Sequence != 19 ||
		report.Receipt.Request.TurnID != teamLeadTurn {
		t.Fatalf("report = %+v, error = %v", report, err)
	}
	if replay, err := f.delivery().Assign(t.Context(), f.lead, f.assignment); err != nil || !reflect.DeepEqual(replay, assignment) {
		t.Fatalf("assignment replay = %+v, error = %v", replay, err)
	}
	if replay, err := f.delivery().Report(t.Context(), f.memberCaller, f.report); err != nil || !reflect.DeepEqual(replay, report) {
		t.Fatalf("report replay = %+v, error = %v", replay, err)
	}
	connections := f.connects
	f.reportPlan.TurnID = ""
	f.peerErr = ErrSnajpagentTeamHeld
	if replay, err := f.delivery().Report(t.Context(), f.memberCaller, f.report); err != nil || !reflect.DeepEqual(replay, report) || f.connects != connections {
		t.Fatalf("historical report replay = %+v, error = %v, connections = %d, want %d", replay, err, f.connects, connections)
	}
	state, err := f.records.load()
	if err != nil || state.ProjectedMessage != teamAssignmentMessage || state.ProjectedMember != f.member.Member ||
		f.memberControl.starts != 1 || f.memberControl.inspects != 0 || f.readyCalls != 1 || f.releases != 5 ||
		assignment.MessageID == assignment.NativeID || report.MessageID == report.NativeID ||
		assignment.NativeID == report.NativeID || f.ircCalls != 0 || f.providerCalls != 0 || f.backendCalls != 0 {
		t.Fatalf("state = %+v, error = %v, starts = %d, inspects = %d, ready = %d, releases = %d",
			state, err, f.memberControl.starts, f.memberControl.inspects, f.readyCalls, f.releases)
	}
}

func TestSnajpagentTeamSuccessorCanReadOnlyTheExactPredecessorReport(t *testing.T) {
	f := newSnajpagentTeamFixture(t)
	if result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment); err != nil || !result.Ready {
		t.Fatal("original assignment did not reach Ready", err)
	}
	saved, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || saved.State != SnajpagentTeamAccepted {
		t.Fatal("original report did not commit", err)
	}
	predecessors := SnajpagentReportPredecessors{Lead: f.leadOwner, Member: f.memberOwner}
	f.reportPlan.Predecessors = &predecessors
	f.reportPlan.TurnID = ""
	f.reportPlan.LeadOwner.InstanceID, f.reportPlan.LeadOwner.PID = strings.Repeat("d", 32), f.leadOwner.PID+1
	f.reportPlan.Lead.Owner.InstanceID = f.reportPlan.LeadOwner.InstanceID
	f.reportPlan.Lead.Identity.Generation = f.reportPlan.LeadOwner.InstanceID
	f.memberCaller.Owner.InstanceID = strings.Repeat("e", 32)
	f.memberCaller.Identity.Generation = f.memberCaller.Owner.InstanceID
	f.reportPlan.Member = f.memberCaller
	connections := f.connects
	if replay, err := f.delivery().Report(t.Context(), f.memberCaller, f.report); err != nil || !reflect.DeepEqual(replay, saved) {
		t.Fatal("the exact terminal predecessor receipt was not available", err)
	}
	changed := f.report
	changed.Text = "Another report."
	if _, err := f.delivery().Report(t.Context(), f.memberCaller, changed); !errors.Is(err, ErrSnajpagentTeamConflict) {
		t.Fatal("a replacement body recovered the original report", err)
	}
	predecessors.Member.InstanceID = strings.Repeat("f", 32)
	if _, err := f.delivery().Report(t.Context(), f.memberCaller, f.report); !errors.Is(err, ErrSnajpagentTeamHeld) {
		t.Fatal("a different predecessor passed the original assignment proof", err)
	}
	if f.connects != connections {
		t.Fatal("terminal report recovery contacted a native owner")
	}
}

func TestSnajpagentTeamReportPendingSurvivesPassiveLossAndConflict(t *testing.T) {
	unknown := teamWire{"type": "result", "id": teamReportNative, "status": "unknown"}
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
		[]snajpagentTeamPeerHandler{
			func(p snajpagentTeamPeer) {
				p.hello("control", "steer", "receipts")
				p.bind()
				p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
					"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", "Implemented and verified.")})
				p.reply(teamWire{"type": "result", "id": teamReportNative, "status": "pending", "turn_id": teamLeadTurn})
			},
			func(p snajpagentTeamPeer) {
				p.hello("steer", "receipts")
				p.want(teamWire{"type": "receipt", "id": teamReportNative})
				p.reply(unknown)
				p.wantClose()
			},
			func(p snajpagentTeamPeer) {
				p.hello("steer", "receipts")
				p.want(teamWire{"type": "receipt", "id": teamReportNative})
				p.reply(teamTerminal(teamReportNative, "committed", "steering_added", 20,
					"88888888888888888888888888888888"))
				p.wantClose()
			},
			func(p snajpagentTeamPeer) {
				p.hello("steer", "receipts")
				p.want(teamWire{"type": "receipt", "id": teamReportNative})
				p.reply(unknown)
				p.wantClose()
			},
		})
	if result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment); err != nil || !result.Ready {
		t.Fatalf("assignment = %+v, error = %v", result, err)
	}
	first, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if !errors.Is(err, io.EOF) || first.State != SnajpagentTeamPending || first.Receipt == nil ||
		first.Receipt.Status != sessionview.Pending || first.Receipt.RequestID != teamReportNative {
		t.Fatalf("first = %+v, error = %v", first, err)
	}
	second, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || !reflect.DeepEqual(second, first) {
		t.Fatalf("miss = %+v, error = %v, want %+v", second, err, first)
	}
	third, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if !errors.Is(err, sessionview.ErrProtocol) || !reflect.DeepEqual(third, first) {
		t.Fatalf("conflict = %+v, error = %v, want %+v", third, err, first)
	}
	fourth, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || !reflect.DeepEqual(fourth, first) || f.connects != 5 || f.memberControl.starts != 1 {
		t.Fatalf("reopen = %+v, error = %v, connects = %d, starts = %d, want %+v",
			fourth, err, f.connects, f.memberControl.starts, first)
	}
}

type snajpagentTeamPendingReportRecords struct {
	snajpagentTeamRecords
	err     error
	persist bool
	after   func()
	used    bool
}

func (r *snajpagentTeamPendingReportRecords) UpdateReport(ctx context.Context, prior, next snajpagentTeamReportRecord) error {
	if next.State != SnajpagentTeamPending || r.used {
		return r.snajpagentTeamRecords.UpdateReport(ctx, prior, next)
	}
	r.used = true
	if r.persist {
		if err := r.snajpagentTeamRecords.UpdateReport(ctx, prior, next); err != nil {
			return err
		}
	}
	if r.after != nil {
		r.after()
	}
	return r.err
}

func TestSnajpagentTeamPendingReportIsDurableBeforeTerminalWait(t *testing.T) {
	unknown := teamWire{"type": "result", "id": teamReportNative, "status": "unknown"}
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
		[]snajpagentTeamPeerHandler{
			func(p snajpagentTeamPeer) {
				p.hello("control", "steer", "receipts")
				p.bind()
				p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
					"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", "Implemented and verified.")})
				p.reply(teamWire{"type": "result", "id": teamReportNative, "status": "pending", "turn_id": teamLeadTurn})
				p.wantClose()
			},
			func(p snajpagentTeamPeer) {
				p.hello("steer", "receipts")
				p.want(teamWire{"type": "receipt", "id": teamReportNative})
				p.reply(unknown)
				p.wantClose()
			},
		})
	if result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment); err != nil || !result.Ready {
		t.Fatalf("assignment = %+v, error = %v", result, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	delivery := f.delivery()
	delivery.Records = &snajpagentTeamPendingReportRecords{snajpagentTeamRecords: delivery.Records, persist: true,
		after: func() { time.AfterFunc(25*time.Millisecond, cancel) }}
	first, err := delivery.Report(ctx, f.memberCaller, f.report)
	if !errors.Is(err, context.Canceled) || first != (SnajpagentTeamReportResult{}) {
		t.Fatalf("interrupted wait = %+v, error = %v", first, err)
	}
	state, loadErr := f.records.load()
	saved := state.Reports[teamReportKey(f.member.Member, f.report.MessageID)]
	if loadErr != nil || saved.State != SnajpagentTeamPending || saved.Receipt == nil ||
		saved.Receipt.Status != sessionview.Pending || saved.Receipt.RequestID != teamReportNative {
		t.Fatalf("saved = %+v, load error = %v", saved, loadErr)
	}
	second, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || second.State != SnajpagentTeamPending || second.Receipt == nil ||
		!reflect.DeepEqual(*second.Receipt, *saved.Receipt) || f.connects != 3 || f.memberControl.starts != 1 {
		t.Fatalf("reopen = %+v, error = %v, connects = %d, starts = %d, saved = %+v",
			second, err, f.connects, f.memberControl.starts, saved)
	}
}

func TestSnajpagentTeamPendingReportDoesNotWaitAfterSaveFailureOrLeaseLoss(t *testing.T) {
	for _, test := range []struct {
		name         string
		persist      bool
		revoke       bool
		wantReopened SnajpagentTeamState
	}{
		{"save failed before persistence", false, false, SnajpagentTeamUnknown},
		{"save failed after persistence", true, false, SnajpagentTeamPending},
		{"lease lost after persistence", true, true, SnajpagentTeamPending},
	} {
		t.Run(test.name, func(t *testing.T) {
			unknown := teamWire{"type": "result", "id": teamReportNative, "status": "unknown"}
			f := newSnajpagentTeamFixtureWith(t,
				[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
				[]snajpagentTeamPeerHandler{
					func(p snajpagentTeamPeer) {
						p.hello("control", "steer", "receipts")
						p.bind()
						p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
							"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", "Implemented and verified.")})
						p.reply(teamWire{"type": "result", "id": teamReportNative, "status": "pending", "turn_id": teamLeadTurn})
						p.wantClose()
					},
					func(p snajpagentTeamPeer) {
						p.hello("steer", "receipts")
						p.want(teamWire{"type": "receipt", "id": teamReportNative})
						p.reply(unknown)
						p.wantClose()
					},
				})
			if result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment); err != nil || !result.Ready {
				t.Fatalf("assignment = %+v, error = %v", result, err)
			}
			interrupted := errors.New("fixture pending receipt save interrupted")
			delivery := f.delivery()
			if test.revoke {
				f.peerChecks = 0
				f.peerErr = ErrSnajpagentTeamHeld
				f.peerFailAt = 5
			} else {
				delivery.Records = &snajpagentTeamPendingReportRecords{
					snajpagentTeamRecords: delivery.Records, persist: test.persist, err: interrupted}
			}
			first, err := delivery.Report(t.Context(), f.memberCaller, f.report)
			if test.revoke {
				if !errors.Is(err, ErrSnajpagentTeamHeld) || first != (SnajpagentTeamReportResult{}) {
					t.Fatalf("lease loss = %+v, error = %v, peer checks = %d", first, err, f.peerChecks)
				}
				f.peerErr = nil
			} else if !errors.Is(err, interrupted) || first.State != SnajpagentTeamInputIssued {
				t.Fatalf("save failure = %+v, error = %v", first, err)
			}
			second, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
			if err != nil || second.State != test.wantReopened || f.connects != 3 || f.memberControl.starts != 1 {
				t.Fatalf("reopen = %+v, error = %v, connects = %d, starts = %d, want state %s",
					second, err, f.connects, f.memberControl.starts, test.wantReopened)
			}
			if test.wantReopened == SnajpagentTeamPending && (second.Receipt == nil || second.Receipt.Status != sessionview.Pending) {
				t.Fatalf("reopen lost pending receipt: %+v", second)
			}
		})
	}
}

func TestSnajpagentTeamPendingAssignmentDoesNotWaitAfterSaveFailureOrLeaseLoss(t *testing.T) {
	for _, test := range []struct {
		name         string
		persist      bool
		revoke       bool
		wantReopened SnajpagentTeamState
	}{
		{"save failed before persistence", false, false, SnajpagentTeamUnknown},
		{"save failed after persistence", true, false, SnajpagentTeamPending},
		{"lease lost after persistence", true, true, SnajpagentTeamPending},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
				func(p snajpagentTeamPeer) {
					p.hello("control", "submit", "receipts")
					p.bind()
					p.want(teamWire{"type": "submit", "generation": uint64(7), "id": teamAssignmentNative,
						"text": teamAssignmentEnvelope("lead", "implementer0", "Implement the exact package.")})
					p.reply(teamWire{"type": "result", "id": teamAssignmentNative, "status": "pending"})
					p.wantClose()
				},
				func(p snajpagentTeamPeer) {
					p.hello("receipts")
					p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
					p.reply(teamWire{"type": "result", "id": teamAssignmentNative, "status": "unknown"})
					p.wantClose()
				},
			}, nil)
			interrupted := errors.New("fixture pending assignment save interrupted")
			if test.revoke {
				f.peerErr = ErrSnajpagentTeamHeld
				f.peerFailAt = 8
			} else {
				f.records.failAssignmentUpdate(SnajpagentTeamPending, test.persist, interrupted)
			}
			first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
			if test.revoke {
				if !errors.Is(err, ErrSnajpagentTeamHeld) || first.State != SnajpagentTeamInputIssued {
					t.Fatalf("lease loss = %+v, error = %v, peer checks = %d", first, err, f.peerChecks)
				}
				f.peerErr = nil
			} else if !errors.Is(err, interrupted) || first.State != SnajpagentTeamInputIssued {
				t.Fatalf("save failure = %+v, error = %v", first, err)
			}
			second, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
			if err != nil || second.State != test.wantReopened || f.connects != 2 || f.memberControl.starts != 1 {
				t.Fatalf("reopen = %+v, error = %v, connects = %d, starts = %d, want state %s",
					second, err, f.connects, f.memberControl.starts, test.wantReopened)
			}
			if test.wantReopened == SnajpagentTeamPending &&
				(second.Receipt == nil || second.Receipt.Status != sessionview.Pending) {
				t.Fatalf("reopen lost pending receipt: %+v", second)
			}
		})
	}
}

func TestSnajpagentTeamAssignmentStrongestReceiptSurvivesReconciliation(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		unknown := teamWire{"type": "result", "id": teamAssignmentNative, "status": "unknown"}
		f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
			func(p snajpagentTeamPeer) {
				p.hello("control", "submit", "receipts")
				p.bind()
				p.want(teamWire{"type": "submit", "generation": uint64(7), "id": teamAssignmentNative,
					"text": teamAssignmentEnvelope("lead", "implementer0", "Implement the exact package.")})
				p.reply(teamWire{"type": "result", "id": teamAssignmentNative, "status": "pending"})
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
				p.reply(teamTerminal(teamAssignmentNative, "committed", "future_turn_queued", 13, ""))
				p.wantClose()
			},
			func(p snajpagentTeamPeer) {
				p.hello("receipts")
				p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
				p.reply(unknown)
				p.wantClose()
			},
		}, nil)
		first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if !errors.Is(err, io.EOF) || first.State != SnajpagentTeamPending || first.Receipt == nil ||
			first.Receipt.Status != sessionview.Pending {
			t.Fatalf("first = %+v, error = %v", first, err)
		}
		second, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !reflect.DeepEqual(second, first) {
			t.Fatalf("miss = %+v, error = %v, want %+v", second, err, first)
		}
		third, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if !errors.Is(err, inputadapter.ErrUnexpectedAdmission) || third.State != SnajpagentTeamUnknown ||
			third.Receipt == nil || third.Receipt.Status != sessionview.Committed ||
			third.Receipt.Event != "future_turn_queued" || third.Receipt.Sequence != 13 {
			t.Fatalf("unexpected = %+v, error = %v", third, err)
		}
		fourth, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !reflect.DeepEqual(fourth, third) || f.connects != 4 || f.memberControl.starts != 1 {
			t.Fatalf("reopen = %+v, error = %v, connects = %d, starts = %d, want %+v",
				fourth, err, f.connects, f.memberControl.starts, third)
		}
	})

	t.Run("unexpected committed effect", func(t *testing.T) {
		unknown := teamWire{"type": "result", "id": teamAssignmentNative, "status": "unknown"}
		f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
			func(p snajpagentTeamPeer) {
				p.hello("control", "submit", "receipts")
				p.bind()
				p.want(teamWire{"type": "submit", "generation": uint64(7), "id": teamAssignmentNative,
					"text": teamAssignmentEnvelope("lead", "implementer0", "Implement the exact package.")})
				p.reply(teamTerminal(teamAssignmentNative, "committed", "future_turn_queued", 13, ""))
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
			func(p snajpagentTeamPeer) {
				p.hello("receipts")
				p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
				p.reply(unknown)
				p.wantClose()
			},
		}, nil)
		first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if !errors.Is(err, inputadapter.ErrUnexpectedAdmission) || first.State != SnajpagentTeamUnknown || first.Receipt == nil ||
			first.Receipt.Status != sessionview.Committed || first.Receipt.Event != "future_turn_queued" || first.Receipt.Sequence != 13 {
			t.Fatalf("first = %+v, error = %v", first, err)
		}
		second, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !reflect.DeepEqual(second, first) {
			t.Fatalf("miss = %+v, error = %v, want %+v", second, err, first)
		}
		third, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if !errors.Is(err, ErrSnajpagentTeamConflict) || !reflect.DeepEqual(third, first) {
			t.Fatalf("conflict = %+v, error = %v, want %+v", third, err, first)
		}
		fourth, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !reflect.DeepEqual(fourth, first) || f.connects != 4 || f.memberControl.starts != 1 {
			t.Fatalf("reopen = %+v, error = %v, connects = %d, starts = %d, want %+v",
				fourth, err, f.connects, f.memberControl.starts, first)
		}
	})
}

type snajpagentTeamReadLeaseRecords struct {
	snajpagentTeamRecords
	afterAssignment func()
	afterReport     func()
}

func (r snajpagentTeamReadLeaseRecords) Assignment(ctx context.Context, session agentbackend.SessionRef, member string) (snajpagentTeamAssignmentRecord, bool, error) {
	record, found, err := r.snajpagentTeamRecords.Assignment(ctx, session, member)
	if r.afterAssignment != nil {
		r.afterAssignment()
	}
	return record, found, err
}

func (r snajpagentTeamReadLeaseRecords) Report(ctx context.Context, session agentbackend.SessionRef, member, id string) (snajpagentTeamReportRecord, bool, error) {
	record, found, err := r.snajpagentTeamRecords.Report(ctx, session, member, id)
	if r.afterReport != nil {
		r.afterReport()
	}
	return record, found, err
}

func TestSnajpagentTeamSavedTerminalRequiresCurrentReadLease(t *testing.T) {
	t.Run("ready assignment", func(t *testing.T) {
		f := newSnajpagentTeamFixture(t)
		want, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !want.Ready {
			t.Fatalf("assignment = %+v, error = %v", want, err)
		}
		connections, starts, ready := f.connects, f.memberControl.starts, f.readyCalls
		delivery := f.delivery()
		delivery.Records = snajpagentTeamReadLeaseRecords{snajpagentTeamRecords: delivery.Records,
			afterAssignment: func() { f.checkErr = ErrSnajpagentTeamHeld }}
		got, err := delivery.Assign(t.Context(), f.lead, f.assignment)
		if !errors.Is(err, ErrSnajpagentTeamHeld) || got != (SnajpagentTeamAssignmentResult{}) ||
			f.connects != connections || f.memberControl.starts != starts || f.readyCalls != ready {
			t.Fatalf("revoked replay = %+v, error = %v, connects = %d, starts = %d, ready = %d",
				got, err, f.connects, f.memberControl.starts, f.readyCalls)
		}
		f.checkErr = nil
		if got, err := f.delivery().Assign(t.Context(), f.lead, f.assignment); err != nil || !reflect.DeepEqual(got, want) || f.connects != connections {
			t.Fatalf("restored replay = %+v, error = %v, connects = %d, want %+v", got, err, f.connects, want)
		}
	})

	for _, test := range []struct {
		name    string
		handler snajpagentTeamPeerHandler
		state   SnajpagentTeamState
	}{
		{"accepted report", defaultSnajpagentTeamLead, SnajpagentTeamAccepted},
		{"refused report", func(p snajpagentTeamPeer) {
			p.hello("control", "steer", "receipts")
			p.bind()
			p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
				"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", "Implemented and verified.")})
			p.reply(teamTerminal(teamReportNative, "rejected", "", 0, teamLeadTurn))
			p.wantClose()
		}, SnajpagentTeamRefused},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newSnajpagentTeamFixtureWith(t,
				[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
				[]snajpagentTeamPeerHandler{test.handler})
			if result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment); err != nil || !result.Ready {
				t.Fatalf("assignment = %+v, error = %v", result, err)
			}
			want, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
			if err != nil || want.State != test.state {
				t.Fatalf("report = %+v, error = %v", want, err)
			}
			connections := f.connects
			f.reportPlan.TurnID = ""
			delivery := f.delivery()
			delivery.Records = snajpagentTeamReadLeaseRecords{snajpagentTeamRecords: delivery.Records,
				afterReport: func() { f.checkErr = ErrSnajpagentTeamHeld }}
			got, err := delivery.Report(t.Context(), f.memberCaller, f.report)
			if !errors.Is(err, ErrSnajpagentTeamHeld) || got != (SnajpagentTeamReportResult{}) || f.connects != connections {
				t.Fatalf("revoked replay = %+v, error = %v, connects = %d, want %d", got, err, f.connects, connections)
			}
			f.checkErr = nil
			if got, err := f.delivery().Report(t.Context(), f.memberCaller, f.report); err != nil ||
				!reflect.DeepEqual(got, want) || f.connects != connections {
				t.Fatalf("restored replay = %+v, error = %v, connects = %d, want %+v", got, err, f.connects, want)
			}
		})
	}
}

func TestSnajpagentTeamNativeIDClaimsAreDestinationWide(t *testing.T) {
	const secondNative = "88888888888888888888888888888888"
	const originalLeadInput = "99999999999999999999999999999999"
	second := SnajpagentTeamReport{MessageID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		AssignmentID: teamAssignmentMessage, Text: "Second exact report."}
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamLead, func(p snajpagentTeamPeer) {
			p.hello("control", "steer", "receipts")
			p.bind()
			p.want(teamWire{"type": "steer", "generation": uint64(7), "id": secondNative,
				"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", second.Text)})
			p.reply(teamTerminal(secondNative, "committed", "steering_added", 20, teamLeadTurn))
			p.wantClose()
		}})
	if err := f.records.seedNativeClaim(f.leadOwner, originalLeadInput, "original-lead-input"); err != nil {
		t.Fatal(err)
	}
	f.ids = []string{teamAssignmentNative, teamReportNative, teamReportNative, originalLeadInput, secondNative}
	if result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment); err != nil || !result.Ready {
		t.Fatalf("assignment = %+v, error = %v", result, err)
	}
	if result, err := f.delivery().Report(t.Context(), f.memberCaller, f.report); err != nil || result.NativeID != teamReportNative {
		t.Fatalf("first report = %+v, error = %v", result, err)
	}
	result, err := f.delivery().Report(t.Context(), f.memberCaller, second)
	state, loadErr := f.records.load()
	if err != nil || result.State != SnajpagentTeamAccepted || result.NativeID != secondNative ||
		loadErr != nil || len(state.NativeClaims) != 4 {
		t.Fatalf("second report = %+v, error = %v, state = %+v, load error = %v", result, err, state, loadErr)
	}
}

func TestSnajpagentTeamLostReadyPublicationIsIdempotent(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{defaultSnajpagentTeamMember}, nil)
	interrupted := errors.New("fixture lost ready reply")
	f.readyErrAfter = interrupted
	first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if !errors.Is(err, interrupted) || first.State != SnajpagentTeamAccepted || first.Ready || f.readyCalls != 1 {
		t.Fatalf("first = %+v, error = %v, ready calls = %d", first, err, f.readyCalls)
	}
	second, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || second.State != SnajpagentTeamAccepted || !second.Ready ||
		f.readyCalls != 2 || f.memberControl.starts != 1 {
		t.Fatalf("second = %+v, error = %v, ready calls = %d, starts = %d", second, err, f.readyCalls, f.memberControl.starts)
	}
}

func TestSnajpagentTeamPeerWithdrawalAfterControllerIsLookupOnly(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
		func(p snajpagentTeamPeer) {
			p.hello("control", "submit", "receipts")
			p.bind()
			p.wantClose()
		},
		func(p snajpagentTeamPeer) {
			p.hello("receipts")
			p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
			p.reply(teamWire{"type": "result", "id": teamAssignmentNative, "status": "unknown"})
			p.wantClose()
		},
	}, nil)
	f.peerErr = ErrSnajpagentTeamHeld
	f.peerFailAt = 5
	first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if !errors.Is(err, ErrSnajpagentTeamHeld) || first.State != SnajpagentTeamInputIssued || first.Receipt != nil {
		t.Fatalf("first = %+v, error = %v, peer checks = %d", first, err, f.peerChecks)
	}
	f.peerErr = nil
	second, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || second.State != SnajpagentTeamUnknown || second.NativeID != first.NativeID || f.memberControl.starts != 1 {
		t.Fatalf("second = %+v, error = %v, starts = %d", second, err, f.memberControl.starts)
	}
}

func TestSnajpagentTeamSubstitutedViewPeerIsHeld(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, nil, []snajpagentTeamPeerHandler{func(p snajpagentTeamPeer) {
		p.hello("receipts")
		p.wantClose()
	}})
	f.memberSocket = f.leadSocket
	result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	state, loadErr := f.records.load()
	if !errors.Is(err, sessionview.ErrIdentity) || result.State != SnajpagentTeamWorkerProved ||
		loadErr != nil || state.Assignment == nil || state.Assignment.NativeID != "" {
		t.Fatalf("result = %+v, error = %v, state = %+v, load error = %v", result, err, state, loadErr)
	}
}

func TestSnajpagentTeamWorkerRefusalRequiresWitness(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, nil, nil)
	record := snajpagentTeamAssignmentRecord{WorkerRef: f.worker, WorkerHost: f.host, State: SnajpagentTeamWorkerIssued}
	request := f.memberControl.request(supervisor.WorkerWireInspect)
	bare := supervisor.WorkerWireReply{Request: request, Outcome: supervisor.WorkerRejected}
	if result, err := applyWorkerReply(record, bare, request); err != nil || result.State != SnajpagentTeamWorkerIssued {
		t.Fatalf("bare refusal = %+v, error = %v", result, err)
	}
	pending := supervisor.WorkerReceipt{RequestID: f.worker.RequestID, State: supervisor.WorkerPending}
	record.Worker, record.State = &pending, SnajpagentTeamPending
	if result, err := applyWorkerReply(record, bare, request); err != nil || result.State != SnajpagentTeamPending || result.Worker.State != supervisor.WorkerPending {
		t.Fatalf("bare refusal after pending = %+v, error = %v", result, err)
	}
	receipt := supervisor.WorkerReceipt{RequestID: f.worker.RequestID, State: supervisor.WorkerRefused}
	witnessed := supervisor.WorkerWireReply{Request: request, Outcome: supervisor.WorkerHeld, Receipt: &receipt}
	if result, err := applyWorkerReply(record, witnessed, request); err != nil || result.State != SnajpagentTeamRefused || result.Worker == nil {
		t.Fatalf("witnessed refusal = %+v, error = %v", result, err)
	}
}

func TestSnajpagentTeamIDsDifferingOnlyInHyphenationAreDistinct(t *testing.T) {
	f := newSnajpagentTeamFixture(t)
	assignment, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || assignment.NativeID != teamAssignmentNative {
		t.Fatalf("assignment = %+v, error = %v", assignment, err)
	}
	report, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || report.NativeID != teamReportNative {
		t.Fatalf("report = %+v, error = %v", report, err)
	}

	f = newSnajpagentTeamFixture(t)
	assignment, err = f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || !assignment.Ready {
		t.Fatalf("assignment = %+v, error = %v", assignment, err)
	}
	request := f.report
	request.MessageID = strings.ReplaceAll(f.assignment.MessageID, "-", "")
	result, err := f.delivery().Report(t.Context(), f.memberCaller, request)
	state, loadErr := f.records.load()
	if err != nil || result.State != SnajpagentTeamAccepted || result.NativeID != teamReportNative ||
		loadErr != nil || len(state.Reports) != 1 {
		t.Fatalf("result = %+v, error = %v, state = %+v, load error = %v", result, err, state, loadErr)
	}
}

func TestSnajpagentTeamLostWorkerStartUsesInspectOnly(t *testing.T) {
	f := newSnajpagentTeamFixture(t)
	f.memberControl.lostStart = true
	first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if !errors.Is(err, io.EOF) || first.State != SnajpagentTeamWorkerIssued || first.NativeID != "" ||
		f.memberControl.starts != 1 || f.memberControl.inspects != 0 {
		t.Fatalf("first = %+v, error = %v, starts = %d, inspects = %d",
			first, err, f.memberControl.starts, f.memberControl.inspects)
	}
	second, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || second.State != SnajpagentTeamAccepted || !second.Ready || second.Worker == nil ||
		second.Worker.Owner.SessionID != teamMemberSession ||
		f.memberControl.starts != 1 || f.memberControl.inspects != 1 {
		t.Fatalf("second = %+v, error = %v, starts = %d, inspects = %d",
			second, err, f.memberControl.starts, f.memberControl.inspects)
	}
}

func TestSnajpagentTeamLostInputReplyUsesOriginalLookupOnly(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
		func(p snajpagentTeamPeer) {
			p.hello("control", "submit", "receipts")
			p.bind()
			p.want(teamWire{"type": "submit", "generation": uint64(7), "id": teamAssignmentNative,
				"text": teamAssignmentEnvelope("lead", "implementer0", "Implement the exact package.")})
			// The owner committed the input, but its connection drops before reply.
		},
		func(p snajpagentTeamPeer) {
			p.hello("receipts")
			p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
			p.reply(teamTerminal(teamAssignmentNative, "committed", "input_received", 12, ""))
			p.wantClose()
		},
	}, nil)
	first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if !errors.Is(err, io.EOF) || first.State != SnajpagentTeamUnknown || first.Receipt == nil ||
		first.Receipt.Status != sessionview.Unknown || f.memberControl.starts != 1 {
		t.Fatalf("first = %+v, error = %v", first, err)
	}
	second, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || second.State != SnajpagentTeamAccepted || !second.Ready ||
		second.NativeID != first.NativeID || f.memberControl.starts != 1 || f.memberControl.inspects != 0 {
		t.Fatalf("second = %+v, error = %v", second, err)
	}
}

func TestSnajpagentTeamLostReportReplyUsesExactTurnLookupOnly(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
		[]snajpagentTeamPeerHandler{
			func(p snajpagentTeamPeer) {
				p.hello("control", "steer", "receipts")
				p.bind()
				p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
					"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", "Implemented and verified.")})
			},
			func(p snajpagentTeamPeer) {
				p.hello("steer", "receipts")
				p.want(teamWire{"type": "receipt", "id": teamReportNative})
				p.reply(teamTerminal(teamReportNative, "committed", "steering_added", 19, teamLeadTurn))
				p.wantClose()
			},
		})
	assignment, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || !assignment.Ready {
		t.Fatal(assignment, err)
	}
	first, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if !errors.Is(err, io.EOF) || first.State != SnajpagentTeamUnknown || first.Receipt == nil ||
		first.Receipt.Status != sessionview.Unknown || first.Receipt.Request.TurnID != teamLeadTurn {
		t.Fatalf("first = %+v, error = %v", first, err)
	}
	f.reportPlan.TurnID = "88888888888888888888888888888888"
	second, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || second.State != SnajpagentTeamAccepted || second.NativeID != first.NativeID ||
		second.Receipt == nil || second.Receipt.Event != "steering_added" || second.Receipt.Request.TurnID != teamLeadTurn {
		t.Fatalf("second = %+v, error = %v", second, err)
	}
}

func TestSnajpagentTeamAcceptedInputSurvivesRecordWriteInterruption(t *testing.T) {
	for _, test := range []struct {
		name     string
		after    bool
		handlers []snajpagentTeamPeerHandler
	}{
		{"before persistence", false, []snajpagentTeamPeerHandler{
			defaultSnajpagentTeamMember,
			func(p snajpagentTeamPeer) {
				p.hello("receipts")
				p.want(teamWire{"type": "receipt", "id": teamAssignmentNative})
				p.reply(teamTerminal(teamAssignmentNative, "committed", "input_received", 12, ""))
				p.wantClose()
			},
		}},
		{"after persistence", true, []snajpagentTeamPeerHandler{defaultSnajpagentTeamMember}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newSnajpagentTeamFixtureWith(t, test.handlers, nil)
			interrupted := errors.New("fixture assignment record publication interrupted")
			f.records.failAssignmentUpdate(SnajpagentTeamAccepted, test.after, interrupted)
			first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
			if !errors.Is(err, interrupted) || first.State != SnajpagentTeamInputIssued || first.Ready {
				t.Fatalf("first = %+v, error = %v", first, err)
			}
			second, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
			if err != nil || second.State != SnajpagentTeamAccepted || !second.Ready ||
				f.memberControl.starts != 1 || f.memberControl.inspects != 0 {
				t.Fatalf("second = %+v, error = %v, starts = %d, inspects = %d",
					second, err, f.memberControl.starts, f.memberControl.inspects)
			}
		})
	}
}

func TestSnajpagentTeamCompetingFirstAssignmentHasOneWinner(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{
		func(p snajpagentTeamPeer) {
			p.hello("control", "submit", "receipts")
			p.bind()
			request := p.read()
			id, idOK := request["id"].(string)
			text, textOK := request["text"].(string)
			validID := id == teamAssignmentNative || id == teamReportNative
			validText := text == teamAssignmentEnvelope("lead", "implementer0", "Implement the exact package.") ||
				text == teamAssignmentEnvelope("lead", "implementer0", "Implement the competing package.")
			if request["type"] != "submit" || request["generation"] != float64(7) || !idOK || !textOK || !validID || !validText {
				p.abort("unexpected competing request: %+v", request)
			}
			p.reply(teamTerminal(id, "committed", "input_received", 12, ""))
			p.wantClose()
		},
	}, nil)
	// This test races only the durable reservation. Avoid sharing diagnostic
	// counters between the two callers; one winner still owns every effect.
	f.assignmentPlan.SnajpagentTeamLease = SnajpagentTeamLease{
		Check:   func(ctx context.Context) error { return ctx.Err() },
		Release: func() {},
	}
	requests := []SnajpagentTeamAssignment{
		f.assignment,
		{MessageID: teamReportMessage, To: f.member.Member, Text: "Implement the competing package."},
	}
	results := make([]SnajpagentTeamAssignmentResult, len(requests))
	errs := make([]error, len(requests))
	start := make(chan struct{})
	var callers sync.WaitGroup
	for i := range requests {
		callers.Add(1)
		go func() {
			defer callers.Done()
			<-start
			results[i], errs[i] = f.delivery().Assign(t.Context(), f.lead, requests[i])
		}()
	}
	close(start)
	callers.Wait()
	winners, conflicts := 0, 0
	for i := range results {
		switch {
		case errs[i] == nil && results[i].State == SnajpagentTeamAccepted && results[i].Ready &&
			results[i].MessageID == requests[i].MessageID:
			winners++
		case errors.Is(errs[i], ErrSnajpagentTeamConflict):
			conflicts++
		default:
			t.Fatalf("result[%d] = %+v, error = %v", i, results[i], errs[i])
		}
	}
	if winners != 1 || conflicts != 1 || f.memberControl.starts != 1 || f.readyCalls != 1 {
		t.Fatalf("winners = %d, conflicts = %d, starts = %d, ready = %d, results = %+v, errors = %v",
			winners, conflicts, f.memberControl.starts, f.readyCalls, results, errs)
	}
}

func TestSnajpagentTeamReceiptlessWorkerRemainsIssuedAndInspectOnly(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, nil, nil)
	f.memberControl.lostStart = true
	f.memberControl.inspectMissing = true
	first, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if !errors.Is(err, io.EOF) || first.State != SnajpagentTeamWorkerIssued {
		t.Fatalf("first = %+v, error = %v", first, err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || result.State != SnajpagentTeamWorkerIssued || result.Worker != nil {
			t.Fatalf("inspect %d = %+v, error = %v", attempt, result, err)
		}
	}
	if f.memberControl.starts != 1 || f.memberControl.inspects != 2 {
		t.Fatalf("starts = %d, inspects = %d", f.memberControl.starts, f.memberControl.inspects)
	}
}

func TestSnajpagentTeamStaleLeadTurnIsRefusedWithoutReplacement(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t,
		[]snajpagentTeamPeerHandler{defaultSnajpagentTeamMember},
		[]snajpagentTeamPeerHandler{func(p snajpagentTeamPeer) {
			p.hello("control", "steer", "receipts")
			p.bind()
			p.want(teamWire{"type": "steer", "generation": uint64(7), "id": teamReportNative,
				"turn_id": teamLeadTurn, "text": teamAssignmentEnvelope("implementer0", "lead", "Implemented and verified.")})
			p.reply(teamTerminal(teamReportNative, "rejected", "", 0, teamLeadTurn))
			p.wantClose()
		}})
	assignment, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
	if err != nil || !assignment.Ready {
		t.Fatalf("assignment = %+v, error = %v", assignment, err)
	}
	first, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || first.State != SnajpagentTeamRefused || first.Receipt == nil ||
		first.Receipt.Status != sessionview.Rejected || first.Receipt.Request.TurnID != teamLeadTurn {
		t.Fatalf("first = %+v, error = %v", first, err)
	}
	second, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if err != nil || !reflect.DeepEqual(second, first) {
		t.Fatalf("second = %+v, error = %v, want %+v", second, err, first)
	}
}

func TestSnajpagentTeamChangedTurnBeforeReportDispatchIsHeld(t *testing.T) {
	f := newSnajpagentTeamFixtureWith(t, []snajpagentTeamPeerHandler{defaultSnajpagentTeamMember}, nil)
	delivery := f.delivery()
	assignmentResult, err := delivery.Assign(t.Context(), f.lead, f.assignment)
	if err != nil || !assignmentResult.Ready {
		t.Fatalf("assignment = %+v, error = %v", assignmentResult, err)
	}
	assignment, found, err := f.records.Assignment(t.Context(), f.lead.Session, f.member.Member)
	if err != nil || !found {
		t.Fatal(assignment, found, err)
	}
	reserved, err := delivery.reserveReport(t.Context(), f.reportPlan, f.memberCaller, f.report, assignment)
	if err != nil || reserved.State != SnajpagentTeamReserved {
		t.Fatalf("reserve = %+v, error = %v", reserved, err)
	}
	f.reportPlan.TurnID = "88888888888888888888888888888888"
	connections := f.connects
	result, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
	if !errors.Is(err, ErrSnajpagentTeamHeld) || result.State != SnajpagentTeamReserved ||
		result.NativeID != reserved.NativeID || f.connects != connections {
		t.Fatalf("result = %+v, error = %v, connections = %d, want %d", result, err, f.connects, connections)
	}
}

func TestSnajpagentTeamSurrogatesReplacementsAndArchiveAreHeld(t *testing.T) {
	t.Run("surrogate lead caller", func(t *testing.T) {
		f := newSnajpagentTeamFixtureWith(t, nil, nil)
		surrogate := f.lead
		surrogate.Identity.Generation = "99999999999999999999999999999999"
		surrogate.Owner.InstanceID = surrogate.Identity.Generation
		result, err := f.delivery().Assign(t.Context(), surrogate, f.assignment)
		state, loadErr := f.records.load()
		if !errors.Is(err, ErrSnajpagentTeamPolicy) || result != (SnajpagentTeamAssignmentResult{}) ||
			loadErr != nil || state.Assignment != nil || f.memberControl.starts != 0 {
			t.Fatalf("result = %+v, error = %v, state = %+v, load error = %v, starts = %d",
				result, err, state, loadErr, f.memberControl.starts)
		}
	})

	t.Run("conflicting same external ID", func(t *testing.T) {
		f := newSnajpagentTeamFixture(t)
		accepted, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !accepted.Ready {
			t.Fatalf("accepted = %+v, error = %v", accepted, err)
		}
		conflict := f.assignment
		conflict.Text = "Implement a different package."
		result, err := f.delivery().Assign(t.Context(), f.lead, conflict)
		if !errors.Is(err, ErrSnajpagentTeamConflict) || result.MessageID != accepted.MessageID ||
			result.NativeID != accepted.NativeID || f.memberControl.starts != 1 || f.readyCalls != 1 {
			t.Fatalf("result = %+v, error = %v, starts = %d, ready = %d",
				result, err, f.memberControl.starts, f.readyCalls)
		}
	})

	t.Run("archived before assignment", func(t *testing.T) {
		f := newSnajpagentTeamFixtureWith(t, nil, nil)
		f.checkErr = ErrSnajpagentTeamHeld
		result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		state, loadErr := f.records.load()
		if !errors.Is(err, ErrSnajpagentTeamHeld) || result != (SnajpagentTeamAssignmentResult{}) ||
			loadErr != nil || state.Assignment != nil || f.memberControl.starts != 0 {
			t.Fatalf("result = %+v, error = %v, state = %+v, load error = %v, starts = %d",
				result, err, state, loadErr, f.memberControl.starts)
		}
	})

	t.Run("member replacement cannot replay first assignment", func(t *testing.T) {
		f := newSnajpagentTeamFixture(t)
		accepted, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !accepted.Ready {
			t.Fatalf("accepted = %+v, error = %v", accepted, err)
		}
		f.assignmentPlan.Member.Incarnation = repeatHex("f")
		f.assignmentPlan.Worker.MemberIncarnation = f.assignmentPlan.Member.Incarnation
		result, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if !errors.Is(err, ErrSnajpagentTeamConflict) || result.MessageID != accepted.MessageID ||
			result.NativeID != accepted.NativeID || f.memberControl.starts != 1 || f.readyCalls != 1 {
			t.Fatalf("result = %+v, error = %v, starts = %d, ready = %d",
				result, err, f.memberControl.starts, f.readyCalls)
		}
	})

	t.Run("member owner replacement cannot report", func(t *testing.T) {
		f := newSnajpagentTeamFixture(t)
		accepted, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !accepted.Ready {
			t.Fatalf("accepted = %+v, error = %v", accepted, err)
		}
		replacement := f.memberCaller
		replacement.Identity.Generation = "99999999999999999999999999999999"
		replacement.Owner.InstanceID = replacement.Identity.Generation
		result, err := f.delivery().Report(t.Context(), replacement, f.report)
		state, loadErr := f.records.load()
		if !errors.Is(err, ErrSnajpagentTeamPolicy) || result != (SnajpagentTeamReportResult{}) ||
			loadErr != nil || len(state.Reports) != 0 {
			t.Fatalf("result = %+v, error = %v, state = %+v, load error = %v",
				result, err, state, loadErr)
		}
	})

	t.Run("lead owner replacement cannot receive report", func(t *testing.T) {
		f := newSnajpagentTeamFixture(t)
		accepted, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !accepted.Ready {
			t.Fatalf("accepted = %+v, error = %v", accepted, err)
		}
		f.reportPlan.Lead.Identity.Generation = "99999999999999999999999999999999"
		f.reportPlan.Lead.Owner.InstanceID = f.reportPlan.Lead.Identity.Generation
		f.reportPlan.LeadOwner.InstanceID = f.reportPlan.Lead.Identity.Generation
		result, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
		state, loadErr := f.records.load()
		if !errors.Is(err, ErrSnajpagentTeamHeld) || result != (SnajpagentTeamReportResult{}) ||
			loadErr != nil || len(state.Reports) != 0 {
			t.Fatalf("result = %+v, error = %v, state = %+v, load error = %v",
				result, err, state, loadErr)
		}
	})

	t.Run("revoked role blocks report before reservation", func(t *testing.T) {
		f := newSnajpagentTeamFixture(t)
		accepted, err := f.delivery().Assign(t.Context(), f.lead, f.assignment)
		if err != nil || !accepted.Ready {
			t.Fatalf("accepted = %+v, error = %v", accepted, err)
		}
		f.reportErr = ErrSnajpagentTeamHeld
		result, err := f.delivery().Report(t.Context(), f.memberCaller, f.report)
		state, loadErr := f.records.load()
		if !errors.Is(err, ErrSnajpagentTeamHeld) || result != (SnajpagentTeamReportResult{}) ||
			loadErr != nil || len(state.Reports) != 0 {
			t.Fatalf("result = %+v, error = %v, state = %+v, load error = %v",
				result, err, state, loadErr)
		}
	})
}

type snajpagentMemberFixture struct {
	host               supervisor.WorkerHostRef
	worker             supervisor.WorkerRequestRef
	owner              ownerlaunch.Owner
	starts, inspects   int
	lostStart, started bool
	inspectMissing     bool
}

func (f *snajpagentMemberFixture) Start(_ context.Context, request supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error) {
	f.starts++
	if request != f.request(supervisor.WorkerWireStart) || f.started {
		return supervisor.WorkerWireReply{}, ErrSnajpagentTeamConflict
	}
	f.started = true
	if f.lostStart {
		return supervisor.WorkerWireReply{}, io.EOF
	}
	return f.reply(request), nil
}

func (f *snajpagentMemberFixture) Inspect(_ context.Context, request supervisor.WorkerWireRequest) (supervisor.WorkerWireReply, error) {
	f.inspects++
	if request != f.request(supervisor.WorkerWireInspect) {
		return supervisor.WorkerWireReply{}, ErrSnajpagentTeamConflict
	}
	if !f.started || f.inspectMissing {
		return supervisor.WorkerWireReply{Request: request, Outcome: supervisor.WorkerMissing}, nil
	}
	return f.reply(request), nil
}

func (f *snajpagentMemberFixture) request(operation supervisor.WorkerOperation) supervisor.WorkerWireRequest {
	return supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion,
		Operation: operation, Host: f.host, Worker: f.worker}
}

func (f *snajpagentMemberFixture) reply(request supervisor.WorkerWireRequest) supervisor.WorkerWireReply {
	receipt := supervisor.WorkerReceipt{RequestID: f.worker.RequestID, State: supervisor.WorkerReady, Owner: f.owner}
	return supervisor.WorkerWireReply{Request: request, Outcome: supervisor.WorkerFound, Receipt: &receipt}
}

type snajpagentTeamFixtureState struct {
	Assignment       *snajpagentTeamAssignmentRecord
	Reports          map[string]snajpagentTeamReportRecord
	NativeClaims     map[string]string
	ProjectedMember  string
	ProjectedMessage string
}

type snajpagentTeamFixtureRecords struct {
	t      *testing.T
	path   string
	mu     *sync.Mutex
	faults *snajpagentTeamFixtureFaults
}

type snajpagentTeamFixtureFaults struct {
	assignmentState SnajpagentTeamState
	after, used     bool
	err             error
}

func newSnajpagentTeamFixtureRecords(t *testing.T) *snajpagentTeamFixtureRecords {
	return &snajpagentTeamFixtureRecords{t: t, path: filepath.Join(t.TempDir(), "team-delivery.json"),
		mu: &sync.Mutex{}, faults: &snajpagentTeamFixtureFaults{}}
}

func (s *snajpagentTeamFixtureRecords) reopen() *snajpagentTeamFixtureRecords {
	return &snajpagentTeamFixtureRecords{t: s.t, path: s.path, mu: s.mu, faults: s.faults}
}

func (s *snajpagentTeamFixtureRecords) seedNativeClaim(owner ownerlaunch.Owner, id, operation string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil {
		return err
	}
	state.NativeClaims[nativeTeamClaim(owner, id)] = operation
	return s.saveUnlocked(state)
}

func (s *snajpagentTeamFixtureRecords) failAssignmentUpdate(state SnajpagentTeamState, after bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults.assignmentState, s.faults.after, s.faults.err, s.faults.used = state, after, err, false
}

func (s *snajpagentTeamFixtureRecords) Assignment(_ context.Context, session agentbackend.SessionRef, member string) (snajpagentTeamAssignmentRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil || state.Assignment == nil {
		return snajpagentTeamAssignmentRecord{}, false, err
	}
	if state.Assignment.Session != session || state.Assignment.Member.Member != member {
		return snajpagentTeamAssignmentRecord{}, false, ErrSnajpagentTeamConflict
	}
	return *state.Assignment, true, nil
}

func (s *snajpagentTeamFixtureRecords) ReserveAssignment(_ context.Context, record snajpagentTeamAssignmentRecord) (snajpagentTeamAssignmentRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil {
		return snajpagentTeamAssignmentRecord{}, err
	}
	if state.Assignment != nil {
		return *state.Assignment, nil
	}
	state.Assignment = &record
	return record, s.saveUnlocked(state)
}

func nativeTeamClaim(owner ownerlaunch.Owner, id string) string {
	return owner.SessionID + "\x00" + owner.InstanceID + "\x00" + id
}

func (s *snajpagentTeamFixtureRecords) BindAssignment(_ context.Context, prior, next snajpagentTeamAssignmentRecord) (snajpagentTeamAssignmentRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil {
		return snajpagentTeamAssignmentRecord{}, err
	}
	if state.Assignment == nil || !reflect.DeepEqual(*state.Assignment, prior) {
		return snajpagentTeamAssignmentRecord{}, ErrSnajpagentTeamConflict
	}
	claim := nativeTeamClaim(next.Owner, next.NativeID)
	operation := "assignment\x00" + next.MessageID
	if current, found := state.NativeClaims[claim]; found && current != operation {
		return snajpagentTeamAssignmentRecord{}, errSnajpagentTeamIDCollision
	}
	state.NativeClaims[claim] = operation
	state.Assignment = &next
	return next, s.saveUnlocked(state)
}

func (s *snajpagentTeamFixtureRecords) UpdateAssignment(_ context.Context, prior, next snajpagentTeamAssignmentRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil {
		return err
	}
	if state.Assignment == nil || !reflect.DeepEqual(*state.Assignment, prior) {
		return ErrSnajpagentTeamConflict
	}
	fault := s.faults.assignmentState == next.State && !s.faults.used && s.faults.err != nil
	if fault && !s.faults.after {
		s.faults.used = true
		return s.faults.err
	}
	state.Assignment = &next
	if err := s.saveUnlocked(state); err != nil {
		return err
	}
	if fault {
		s.faults.used = true
		return s.faults.err
	}
	return nil
}

func teamReportKey(member, id string) string { return member + "\x00" + id }

func (s *snajpagentTeamFixtureRecords) Report(_ context.Context, session agentbackend.SessionRef, member, id string) (snajpagentTeamReportRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil {
		return snajpagentTeamReportRecord{}, false, err
	}
	record, found := state.Reports[teamReportKey(member, id)]
	if found && record.Session != session {
		return snajpagentTeamReportRecord{}, false, ErrSnajpagentTeamConflict
	}
	return record, found, nil
}

func (s *snajpagentTeamFixtureRecords) ReserveReport(_ context.Context, record snajpagentTeamReportRecord) (snajpagentTeamReportRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil {
		return snajpagentTeamReportRecord{}, err
	}
	key := teamReportKey(record.Member.Member, record.MessageID)
	if current, found := state.Reports[key]; found {
		return current, nil
	}
	claim := nativeTeamClaim(record.LeadOwner, record.NativeID)
	operation := "report\x00" + record.Member.Member + "\x00" + record.MessageID
	if current, found := state.NativeClaims[claim]; found && current != operation {
		return snajpagentTeamReportRecord{}, errSnajpagentTeamIDCollision
	}
	state.NativeClaims[claim] = operation
	state.Reports[key] = record
	return record, s.saveUnlocked(state)
}

func (s *snajpagentTeamFixtureRecords) UpdateReport(_ context.Context, prior, next snajpagentTeamReportRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil {
		return err
	}
	key := teamReportKey(prior.Member.Member, prior.MessageID)
	if current, found := state.Reports[key]; !found || !reflect.DeepEqual(current, prior) {
		return ErrSnajpagentTeamConflict
	}
	state.Reports[key] = next
	return s.saveUnlocked(state)
}

func (s *snajpagentTeamFixtureRecords) publishReady(_ context.Context, result SnajpagentTeamAssignmentResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadUnlocked()
	if err != nil || state.Assignment == nil || state.Assignment.State != SnajpagentTeamAccepted ||
		state.Assignment.MessageID != result.MessageID || state.Assignment.NativeID != result.NativeID {
		if err != nil {
			return err
		}
		return ErrSnajpagentTeamConflict
	}
	state.ProjectedMember = state.Assignment.Member.Member
	state.ProjectedMessage = state.Assignment.MessageID
	return s.saveUnlocked(state)
}

func (s *snajpagentTeamFixtureRecords) load() (snajpagentTeamFixtureState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadUnlocked()
}

func (s *snajpagentTeamFixtureRecords) loadUnlocked() (snajpagentTeamFixtureState, error) {
	state := snajpagentTeamFixtureState{Reports: make(map[string]snajpagentTeamReportRecord), NativeClaims: make(map[string]string)}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil || state.Reports == nil {
		return snajpagentTeamFixtureState{}, ErrSnajpagentTeamConflict
	}
	if state.NativeClaims == nil {
		state.NativeClaims = make(map[string]string)
	}
	return state, nil
}

func (s *snajpagentTeamFixtureRecords) saveUnlocked(state snajpagentTeamFixtureState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	directory := filepath.Dir(s.path)
	file, err := os.CreateTemp(directory, ".team-delivery-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err = file.Chmod(0o600); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, s.path)
	}
	if err != nil {
		return err
	}
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	err = dir.Sync()
	if closeErr := dir.Close(); err == nil {
		err = closeErr
	}
	return err
}

type teamWire map[string]any

type snajpagentTeamPeer struct {
	*testing.T
	conn                  *net.UnixConn
	sessionID, instanceID string
}

func startSnajpagentTeamOwners(t *testing.T, sessionID, instanceID string, handlers []snajpagentTeamPeerHandler) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "owner")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = directory.Close() })
	listenerPath := fmt.Sprintf("/proc/self/fd/%d/view.sock", directory.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: listenerPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(listenerPath, 0o600); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	go func() {
		defer close(done)
		for _, run := range handlers {
			conn, err := listener.AcceptUnix()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			run(snajpagentTeamPeer{T: t, conn: conn, sessionID: sessionID, instanceID: instanceID})
			_ = conn.Close()
		}
	}()
	return filepath.Join(root, "view.sock")
}

func (p snajpagentTeamPeer) abort(format string, args ...any) {
	p.Helper()
	p.Errorf(format, args...)
	runtime.Goexit()
}

func (p snajpagentTeamPeer) hello(features ...string) {
	p.want(teamWire{"type": "hello", "version": float64(1)})
	p.reply(teamWire{"type": "capabilities", "version": 1, "session": p.sessionID,
		"instance": p.instanceID, "features": append([]string{"observe"}, features...)})
}

func (p snajpagentTeamPeer) bind() {
	p.want(teamWire{"type": "reserve"})
	p.reply(teamWire{"type": "reserved", "generation": 7})
	p.want(teamWire{"type": "commit", "generation": float64(7)})
	p.reply(teamWire{"type": "bound", "generation": 7, "unrouted_drafts": true})
}

func (p snajpagentTeamPeer) want(expected teamWire) {
	p.Helper()
	received := p.read()
	got, _ := json.Marshal(received)
	want, _ := json.Marshal(expected)
	if !bytes.Equal(got, want) {
		p.abort("request = %s, want %s", got, want)
	}
}

func (p snajpagentTeamPeer) read() teamWire {
	p.Helper()
	var body []byte
	var pinnedTotal uint64
	for {
		var header [24]byte
		if _, err := io.ReadFull(p.conn, header[:]); err != nil {
			p.abort("read request: %v", err)
		}
		frameBytes := binary.LittleEndian.Uint32(header[4:8])
		offset := binary.LittleEndian.Uint64(header[8:16])
		total := binary.LittleEndian.Uint64(header[16:])
		if pinnedTotal == 0 {
			pinnedTotal = total
		}
		if string(header[:4]) != "SV\x01\x01" || frameBytes <= 16 || frameBytes > 16384 ||
			offset != uint64(len(body)) || total < offset+uint64(frameBytes-16) || total > teamTestMessageLimit {
			p.abort("invalid frame header %x", header)
		}
		if total != pinnedTotal {
			p.abort("changed frame total %d, want %d", total, pinnedTotal)
		}
		fragment := make([]byte, frameBytes-16)
		if _, err := io.ReadFull(p.conn, fragment); err != nil {
			p.abort("read request body: %v", err)
		}
		body = append(body, fragment...)
		if uint64(len(body)) == total {
			break
		}
	}
	var received teamWire
	if err := json.Unmarshal(body, &received); err != nil {
		p.abort("decode request: %v", err)
	}
	return received
}

func (p snajpagentTeamPeer) reply(value teamWire) {
	p.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		p.abort("encode reply: %v", err)
	}
	frame := make([]byte, 24+len(data))
	copy(frame, "SV\x01\x01")
	binary.LittleEndian.PutUint32(frame[4:8], uint32(16+len(data)))
	binary.LittleEndian.PutUint64(frame[16:24], uint64(len(data)))
	copy(frame[24:], data)
	if _, err := p.conn.Write(frame); err != nil {
		p.abort("write reply: %v", err)
	}
}

func (p snajpagentTeamPeer) wantClose() {
	p.Helper()
	var next [1]byte
	if _, err := p.conn.Read(next[:]); err != io.EOF {
		p.Errorf("expected close without another request, got %v", err)
	}
}

func teamTerminal(id, status, event string, sequence uint64, turn string) teamWire {
	reply := teamWire{"type": "result", "id": id, "status": status, "event": event,
		"seq": sequence, "draft_cleared": 0}
	if turn != "" {
		reply["turn_id"] = turn
	}
	return reply
}

func teamIdentity(sessionID, ownerID, directory, scope string) backend.Identity {
	return backend.Identity{BackendID: "snajpagent", ScopeKey: scope,
		ConversationID: sessionID, Directory: directory, Generation: ownerID}
}

func repeatHex(value string) string { return strings.Repeat(value, 64) }
