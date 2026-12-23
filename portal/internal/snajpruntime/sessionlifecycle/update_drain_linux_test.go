package sessionlifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type updateDrainHost struct {
	*fakeHost
	stops, liveStops, inspections, checks int
	stopResults, observations             []hostcontroller.HostObservation
	boundaries                            []hostcontroller.HostObservation
}

func (h *updateDrainHost) Stop(_ context.Context, ref hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	index := h.stops
	h.stops++
	if ref != h.invocation || index >= len(h.stopResults) {
		return hostcontroller.HostObservation{}, hostcontroller.ErrIdentity
	}
	result := h.stopResults[index]
	if result == (hostcontroller.HostObservation{}) {
		return result, hostcontroller.ErrUnavailable
	}
	return result, nil
}

func (h *updateDrainHost) StopChecked(admissionCtx, teardownCtx context.Context, ref hostcontroller.InvocationRef,
	admit func(context.Context, hostcontroller.HostObservation) error,
) (hostcontroller.HostObservation, error) {
	before := hostcontroller.HostObservation{InvocationRef: ref, Outcome: hostcontroller.Running, MainPID: 42}
	if h.inspections != 0 {
		before = h.observations[h.inspections-1]
	}
	if h.checks < len(h.boundaries) {
		before = h.boundaries[h.checks]
	}
	h.checks++
	if err := admit(admissionCtx, before); err != nil {
		return before, err
	}
	if before.Outcome == hostcontroller.Running {
		h.liveStops++
	}
	return h.Stop(teardownCtx, ref)
}

func (h *updateDrainHost) InspectCurrent(_ context.Context, ref hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	index := h.inspections
	h.inspections++
	if ref != h.invocation || index >= len(h.observations) {
		return hostcontroller.HostObservation{}, hostcontroller.ErrIdentity
	}
	result := h.observations[index]
	if result.Outcome == hostcontroller.Unknown || result.Outcome == hostcontroller.Rejected {
		return result, hostcontroller.ErrUnavailable
	}
	return result, nil
}

func TestUpdateDrainReconcilesOnlyExactStoppedGroup(t *testing.T) {
	current, issued, fixture := drainFixture(t)
	stopped := fixture.observed
	running := hostcontroller.HostObservation{InvocationRef: issued.Invocation, Outcome: hostcontroller.Running, MainPID: 42}
	pending := hostcontroller.HostObservation{
		InvocationRef: hostcontroller.InvocationRef{RequestRef: issued.Invocation.RequestRef},
		Outcome:       hostcontroller.Unknown, ErrorCode: "current_invocation_unproved",
	}
	replacement := stopped
	replacement.InvocationID = strings.Repeat("3", 32)
	superseded := pending
	superseded.Outcome, superseded.ErrorCode = hostcontroller.Rejected, "noncurrent_request"

	for _, tc := range []struct {
		name                          string
		reboot, reconcile             bool
		stop, inspect, boundaries     []hostcontroller.HostObservation
		checkErr, waitErr, stoppedErr error
		wantWait, wantChecked         int
		want                          bool
	}{
		{name: "lost reservation before Stop", checkErr: errors.New("reservation lost")},
		{name: "unresolved Room delivery at final proof", checkErr: sessionview.ErrSnapshotBusy},
		{name: "crossed invocation before publication", boundaries: []hostcontroller.HostObservation{replacement}},
		{name: "possibly issued and still running", reconcile: true, inspect: []hostcontroller.HostObservation{running}},
		{name: "unknown becomes running without new issue", reconcile: true,
			inspect: []hostcontroller.HostObservation{pending, running}, wantWait: 1},
		{name: "possible issue acknowledges exact terminal invocation", reconcile: true,
			stop: []hostcontroller.HostObservation{stopped}, inspect: []hostcontroller.HostObservation{stopped, stopped}, want: true, wantChecked: 2},
		{name: "terminal acknowledgement refuses changed state", reconcile: true,
			inspect: []hostcontroller.HostObservation{stopped}, boundaries: []hostcontroller.HostObservation{running}},
		{name: "fast group stop", stop: []hostcontroller.HostObservation{stopped},
			inspect: []hostcontroller.HostObservation{stopped}, wantChecked: 1, want: true},
		{name: "lost reply with surviving descendants until job completes",
			stop:    []hostcontroller.HostObservation{{}, stopped},
			inspect: []hostcontroller.HostObservation{pending, pending, stopped, stopped}, wantWait: 2, wantChecked: 2, want: true},
		{name: "lost reply while still running never issues twice",
			stop:    []hostcontroller.HostObservation{{}, stopped},
			inspect: []hostcontroller.HostObservation{running, pending, stopped, stopped}, wantWait: 2, wantChecked: 2, want: true},
		{name: "shutdown still unproved at deadline", stop: []hostcontroller.HostObservation{{}},
			inspect: []hostcontroller.HostObservation{pending}, waitErr: context.DeadlineExceeded, wantWait: 1},
		{name: "replaced invocation", stop: []hostcontroller.HostObservation{{}},
			inspect: []hostcontroller.HostObservation{replacement}},
		{name: "superseded request", stop: []hostcontroller.HostObservation{{}},
			inspect: []hostcontroller.HostObservation{superseded}},
		{name: "replacement after receipt replay", stop: []hostcontroller.HostObservation{{}, stopped},
			inspect: []hostcontroller.HostObservation{stopped, replacement}, wantChecked: 1},
		{name: "room changed before replay", stop: []hostcontroller.HostObservation{{}},
			inspect: []hostcontroller.HostObservation{stopped}, stoppedErr: errors.New("room changed"), wantChecked: 1},
		{name: "reboot with durable receipt", reboot: true, reconcile: true,
			inspect: []hostcontroller.HostObservation{stopped}, wantChecked: 1, want: true},
		{name: "reboot missing durable receipt", reboot: true, reconcile: true, inspect: []hostcontroller.HostObservation{pending}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &updateDrainHost{fakeHost: fixture, stopResults: tc.stop, observations: tc.inspect, boundaries: tc.boundaries}
			boot := issued.Invocation.BootID
			if tc.reboot {
				boot = "6a22cc47-70dd-4675-9320-31c073486aa1"
			}
			controller := Controller{Host: host}
			waits, checked := 0, 0
			admit := func(context.Context) error { return tc.checkErr }
			if tc.reconcile {
				admit = nil
			}
			admissionCtx := t.Context()
			if tc.reconcile {
				var cancel context.CancelFunc
				admissionCtx, cancel = context.WithCancel(admissionCtx)
				cancel()
			}
			proof, err := controller.drainUpdate(admissionCtx, t.Context(), current, issued, boot, admit,
				func(context.Context) error {
					checked++
					return tc.stoppedErr
				}, func(context.Context) error {
					waits++
					return tc.waitErr
				})
			if tc.want {
				if err != nil || proof.Target() != issued {
					t.Fatalf("drain = %+v, %v", proof, err)
				}
			} else if !errors.Is(err, ErrHeld) || proof != (DrainProof{}) {
				t.Fatalf("unproved drain = %+v, %v", proof, err)
			}
			wantLive := 0
			if !tc.reconcile && len(tc.stop) > 0 {
				wantLive = 1
			}
			if host.stops != len(tc.stop) || host.liveStops != wantLive || host.inspections != len(tc.inspect) ||
				waits != tc.wantWait || checked != tc.wantChecked {
				t.Fatalf("stop %d (live %d), inspect %d, wait %d, checked %d", host.stops, host.liveStops, host.inspections, waits, checked)
			}
		})
	}
}

func TestUpdateDrainRejectsSyntheticCurrentBootBeforeHostCall(t *testing.T) {
	current, issued, host := drainFixture(t)
	controller := Controller{Host: host}
	check := func(context.Context) error { t.Fatal("wrong boot reached admission"); return nil }
	_, err := controller.DrainUpdate(t.Context(), t.Context(), current, issued, "00000000-0000-0000-0000-000000000000", check, check)
	if !errors.Is(err, ErrHeld) {
		t.Fatalf("synthetic current boot = %v", err)
	}
	checkCalls(t, host)
}
