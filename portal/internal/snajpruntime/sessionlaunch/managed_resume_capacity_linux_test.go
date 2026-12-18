//go:build linux

package sessionlaunch

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestManagedResumeCapacityReservesOnlyReplacementEvidence(t *testing.T) {
	_, spec, peer := fixture(t)
	record := continuation{
		Schema: 1, Spec: spec, Phase: InputProved, Host: &peer.host.RequestRef,
		Running: &peer.host, Supervisor: &peer.supervisor, Worker: &peer.worker, Owner: &peer.owner,
	}
	request := ManagedResumeSpec{Spec: spec, OperationID: strings.Repeat("a", 64),
		Archive: &ManagedResumeLink{ArchiveOperation: strings.Repeat("b", 64), ArchiveSHA256: strings.Repeat("c", 64)},
		Cohort:  &ManagedResumeCohort{Members: make([]ManagedResumeMemberSpec, 5)},
	}
	request.Spec.Descriptor.ReplacesRequestID = record.Spec.Descriptor.RequestID
	request.Spec.Worker.HostContext = "x"
	for i := range request.Cohort.Members {
		request.Cohort.Members[i].Request.HostContext = strings.Repeat("x", 2400)
	}

	futureSupervisor := *record.Supervisor
	futureSupervisor.Descriptor = request.Spec.Descriptor
	shape := record
	shape.Resume = &ManagedResumeRecord{
		Request: request, Phase: Ready, Host: record.Host, Running: record.Running,
		Supervisor: &futureSupervisor, Worker: record.Worker, Owner: record.Owner,
	}
	before, err := encode(shape)
	if err != nil {
		t.Fatal(err)
	}
	const allowance = 4096 + 5*2048
	padding := continuationLimit - len(before) - allowance
	request.Spec.Worker.HostContext += strings.Repeat("x", padding)
	shape.Resume.Request = request

	// Complete both owners per member and allow maximum numeric widths.
	running, owner := *record.Running, *record.Owner
	running.MainPID = math.MaxInt32
	futureSupervisor.PID, futureSupervisor.PIDStart = math.MaxInt32, strconv.FormatUint(math.MaxUint64, 10)
	owner.PID, owner.StartTicks = math.MaxInt32, math.MaxUint64
	shape.Resume.Running, shape.Resume.Owner = &running, &owner
	for i := range request.Cohort.Members {
		worker := supervisor.WorkerRequestRef{Member: "implementer" + strconv.Itoa(i),
			RequestID: record.Worker.RequestID, Digest: strings.Repeat("d", 64),
			AddID: record.Worker.RequestID, MemberIncarnation: strings.Repeat("e", 64)}
		ready := supervisor.WorkerReceipt{RequestID: worker.RequestID, State: supervisor.WorkerReady,
			Owner: owner, PreviousOwner: owner}
		shape.Resume.Members = append(shape.Resume.Members, ManagedResumeMemberProgress{Worker: worker, Ready: &ready})
	}
	if _, err := encode(shape); err != nil {
		t.Fatalf("completed cohort exceeds reserved capacity: %v", err)
	}

	for transfer := 1; transfer <= 2; transfer++ {
		saved := record
		if err := reserveResumeCapacity(&record, request); err != nil {
			t.Fatalf("transfer %d refused an exact-fit reservation: %v", transfer, err)
		}
		oversized := request
		oversized.Spec.Worker.HostContext += "x"
		if err := reserveResumeCapacity(&record, oversized); !errors.Is(err, ErrHeld) {
			t.Fatalf("transfer %d admitted an oversized reservation: %v", transfer, err)
		}
		if !reflect.DeepEqual(record, saved) {
			t.Fatalf("transfer %d changed the retained continuation while sizing", transfer)
		}
		record.Resume = shape.Resume
		record.Schema = 4
	}
}

func TestFixedPrimaryFullContinuationSize(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "continuation.json")
	_, spec, _ := fixture(t)
	spec.Worker.FixedPrimarySelection = true
	spec.Worker.HostContext = "x"
	record := continuation{Schema: 4, Spec: spec, Phase: InputProved, Resume: &ManagedResumeRecord{
		Phase: Accepted, Request: ManagedResumeSpec{Spec: spec,
			Archive: &ManagedResumeLink{ArchiveOperation: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64)},
			Cohort:  &ManagedResumeCohort{Members: make([]ManagedResumeMemberSpec, 9)},
		},
	}}
	raw, err := encode(record)
	if err != nil {
		t.Fatal(err)
	}
	record.Spec.Worker.HostContext += strings.Repeat("x", ContinuationReadLimit-len(raw))
	if err := publish(path, record, true); err != nil {
		t.Fatal("exact 128 KiB write refused:", err)
	}
	if got, err := readContinuation(path); err != nil || !reflect.DeepEqual(got, &record) {
		t.Fatal("exact 128 KiB read refused:", err)
	}
	for _, test := range []struct {
		name   string
		change func(*continuation)
	}{
		{"one byte over", func(r *continuation) { r.Spec.Worker.HostContext += "x" }},
		{"original creation", func(r *continuation) { r.Schema, r.Resume = 1, nil }},
		{"legacy schema", func(r *continuation) { r.Schema = 3 }},
		{"original compatible with A", func(r *continuation) { r.Spec.Worker.FixedPrimarySelection = false }},
		{"replacement compatible with A", func(r *continuation) { r.Resume.Request.Spec.Worker.FixedPrimarySelection = false }},
		{"unlinked", func(r *continuation) { r.Resume.Request.Archive = nil }},
		{"invalid archive link", func(r *continuation) { r.Resume.Request.Archive = &ManagedResumeLink{} }},
		{"solo", func(r *continuation) { r.Resume.Request.Cohort = nil }},
		{"smaller cohort", func(r *continuation) {
			r.Resume.Request.Cohort = &ManagedResumeCohort{Members: make([]ManagedResumeMemberSpec, 4)}
		}},
		{"larger cohort", func(r *continuation) {
			r.Resume.Request.Cohort = &ManagedResumeCohort{Members: make([]ManagedResumeMemberSpec, 10)}
		}},
		{"foreign replacement", func(r *continuation) { r.Resume.Request.Spec.Descriptor.AppStorePath += "-other" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			next := record
			resume := *record.Resume
			next.Resume = &resume
			test.change(&next)
			if err := publish(path, next, false); !errors.Is(err, ErrConflict) {
				t.Fatal("oversized publication was not held:", err)
			}
			data, err := json.Marshal(next)
			if err != nil || len(data) < continuationLimit {
				t.Fatal("fixture does not exceed the old cap")
			}
			if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := readContinuation(path); !errors.Is(err, ErrConflict) {
				t.Fatal("oversized canonical read was not held:", err)
			}
		})
	}
}
