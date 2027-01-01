package web

import (
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestRoomAdditionReservesOneWorker(t *testing.T) {
	r := &teamruntime.SnajpagentRoster{Revision: 10}
	a := roomAddition{request: teamRequestBody{MessageID: "first"}, observedRevision: r.Revision}
	b := roomAddition{request: teamRequestBody{MessageID: "second"}, observedRevision: r.Revision}
	if !a.admits(r) || !b.admits(r) {
		t.Fatal("initial room denied")
	}
	r.Members = append(r.Members, teamruntime.SnajpagentRosterMember{AddID: "first"})
	for _, revision := range []uint64{11, 12} {
		r.Revision = revision
		if !a.admits(r) || b.admits(r) {
			t.Fatal("overlapping Add admitted after reservation or exact retry denied")
		}
	}
	b.observedRevision = 0
	if b.admits(r) {
		t.Fatal("missing room proof")
	}
	b.observedRevision = r.Revision
	if !b.admits(r) {
		t.Fatal("fresh room proof denied")
	}
}

func TestRoomAdditionRetriesOnlyAnAbsentWorker(t *testing.T) {
	l := snajpagentPeerLaunch{operation: supervisor.WorkerWireInspect, ref: supervisor.WorkerRequestRef{Member: "implementer2", RequestID: "exact"}}
	r := supervisor.WorkerWireReply{Request: supervisor.WorkerWireRequest{Worker: l.ref}, Outcome: supervisor.WorkerMissing}
	if !l.retryStart(r) {
		t.Fatal("lost start cannot recover")
	}
	r.Outcome = supervisor.WorkerFound
	r.Receipt = &supervisor.WorkerReceipt{RequestID: l.ref.RequestID, State: supervisor.WorkerRefused}
	if !l.retryStart(r) {
		t.Fatal("refusal cannot recover")
	}
	r.Receipt.State = supervisor.WorkerUnknown
	if l.retryStart(r) {
		t.Fatal("unknown attempt was relaunched")
	}
	r.Receipt = nil
	r.Outcome = supervisor.WorkerHeld
	if l.retryStart(r) {
		t.Fatal("retried an uncertain start")
	}
	r.Outcome = supervisor.WorkerMissing
	r.Request.Worker.RequestID = "other"
	if l.retryStart(r) {
		t.Fatal("accepted absence of a different worker")
	}
	r.Request.Worker = l.ref
	l.saved.Worker.RequestID = "exact"
	if l.retryStart(r) {
		t.Fatal("retried a recorded start")
	}
}
