//go:build linux

package sessionlifecycle

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type fakeHost struct {
	descriptor supervisor.Descriptor
	invocation hostcontroller.InvocationRef
	observed   hostcontroller.HostObservation
	failure    error
	validate   error
	calls      []string
	onValidate func()
}

func (h *fakeHost) ValidateRequest(d supervisor.Descriptor, ref hostcontroller.RequestRef) error {
	h.calls = append(h.calls, "validate")
	if d != h.descriptor || ref != h.invocation.RequestRef {
		return hostcontroller.ErrIdentity
	}
	if h.onValidate != nil {
		h.onValidate()
	}
	return h.validate
}

func (h *fakeHost) Inspect(_ context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	h.calls = append(h.calls, "inspect")
	if ref != h.invocation.RequestRef {
		return hostcontroller.HostObservation{}, hostcontroller.ErrIdentity
	}
	return h.observed, h.failure
}

func (h *fakeHost) Stop(_ context.Context, ref hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	h.calls = append(h.calls, "stop")
	if ref != h.invocation {
		return hostcontroller.HostObservation{}, hostcontroller.ErrIdentity
	}
	return h.observed, h.failure
}

func drainFixture(t *testing.T) (Retained, StopTarget, *fakeHost) {
	t.Helper()
	d := supervisor.Descriptor{
		Schema: 1, Workspace: "/workspace/example", Slug: "2026-12-11-retained", Incarnation: strings.Repeat("a", 64), BindingRevision: 1,
		InstanceID: "abf0a3bb-a39e-4ba9-8dcb-18711d3194fe", RequestID: "d00c2bbf-7814-4d84-b086-cf1e91e2ae71",
		AppStorePath: "/nix/store/" + strings.Repeat("b", 32) + "-workspace-fixture",
	}
	ref := hostcontroller.InvocationRef{
		RequestRef: hostcontroller.RequestRef{InstanceID: d.InstanceID, RequestID: d.RequestID, Digest: strings.Repeat("c", 64)},
		BootID:     "9a22cc47-70dd-4675-9320-31c073486aa1", InvocationID: strings.Repeat("d", 32),
		ControlGroup: "/system.slice/workspace-snajpagent-session@" + d.InstanceID + ".service",
	}
	current := Retained{Descriptor: d, Invocation: ref, Binding: session.BackendBinding{
		Schema: 1, Backend: "snajpagent", BackendContract: 1, Workspace: d.Workspace, Slug: d.Slug,
		SessionIncarnation: d.Incarnation, CreationReceiptID: strings.Repeat("e", 64), Revision: 3, State: "ready",
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: strings.Repeat("f", 64), State: "ready", NativeID: strings.Repeat("a", 32)}},
	}}
	issued, err := current.Target()
	if err != nil {
		t.Fatal(err)
	}
	return current, issued, &fakeHost{descriptor: d, invocation: ref, observed: hostcontroller.HostObservation{InvocationRef: ref, Outcome: hostcontroller.Stopped}}
}

func checkCalls(t *testing.T, h *fakeHost, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(h.calls, want) {
		t.Fatalf("host calls = %v, want %v", h.calls, want)
	}
}

func TestExactStopAndReplayBindDrainToIssuedTarget(t *testing.T) {
	current, issued, host := drainFixture(t)
	c := Controller{Host: host}
	if got, err := c.Observe(t.Context(), current, issued); err != nil || got != host.observed {
		t.Fatalf("passive stopped observation = %+v, %v", got, err)
	}
	checkCalls(t, host, "validate", "inspect")
	for range 2 {
		proof, err := c.Stop(t.Context(), current, issued)
		if err != nil || proof.Target() != issued || proof.Target().BindingRevision != 3 || proof.Target().Invocation != current.Invocation {
			t.Fatalf("drain proof = %+v, %v", proof, err)
		}
	}
	checkCalls(t, host, "validate", "inspect", "validate", "stop", "validate", "stop")
}

func TestOldStopHoldsBeforeHostCallWhenOwnershipChanges(t *testing.T) {
	for name, change := range map[string]func(*Retained){
		"successor with same retained binding": func(r *Retained) {
			r.Descriptor.ReplacesRequestID = r.Descriptor.RequestID
			r.Descriptor.RequestID = "0c665334-5e1e-4e15-ab71-81222be8e2a2"
			r.Invocation.RequestID = r.Descriptor.RequestID
			r.Invocation.Digest = strings.Repeat("6", 64)
			r.Invocation.InvocationID = strings.Repeat("7", 32)
		},
		"prior descriptor with newer invocation": func(r *Retained) {
			r.Invocation.RequestID = "0c665334-5e1e-4e15-ab71-81222be8e2a2"
		},
		"new invocation within same request": func(r *Retained) { r.Invocation.InvocationID = strings.Repeat("8", 32) },
		"new boot":                           func(r *Retained) { r.Invocation.BootID = "4a22cc47-70dd-4675-9320-31c073486aa1" },
		"missing cgroup":                     func(r *Retained) { r.Invocation.ControlGroup = "" },
		"new binding revision":               func(r *Retained) { r.Binding.Revision++ },
		"different creation receipt":         func(r *Retained) { r.Binding.CreationReceiptID = strings.Repeat("1", 64) },
		"different member at same revision":  func(r *Retained) { r.Binding.Conversations[0].NativeID = strings.Repeat("2", 32) },
		"foreign backend":                    func(r *Retained) { r.Binding.Backend = "pi" },
		"foreign workspace":                  func(r *Retained) { r.Binding.Workspace = "/workspace/another" },
		"foreign incarnation":                func(r *Retained) { r.Binding.SessionIncarnation = strings.Repeat("3", 64) },
		"future issuance revision":           func(r *Retained) { r.Descriptor.BindingRevision = r.Binding.Revision + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			current, issued, host := drainFixture(t)
			change(&current)
			// The fake still holds an exact stopped reply for the historical
			// request, like the real host ledger after a successor starts.
			c := Controller{Host: host}
			if proof, err := c.Stop(t.Context(), current, issued); !errors.Is(err, ErrHeld) || proof != (DrainProof{}) {
				t.Fatalf("stale stop = %+v, %v", proof, err)
			}
			if result, err := c.Observe(t.Context(), current, issued); !errors.Is(err, ErrHeld) || result != (hostcontroller.HostObservation{}) {
				t.Fatalf("stale observe = %+v, %v", result, err)
			}
			checkCalls(t, host)
		})
	}
}

func TestStopHoldsUnprovedDrain(t *testing.T) {
	for name, change := range map[string]func(*fakeHost){
		"still running":  func(h *fakeHost) { h.observed.Outcome, h.observed.MainPID = hostcontroller.Running, 42 },
		"job pending":    func(h *fakeHost) { h.observed.Outcome = hostcontroller.Starting },
		"effect unknown": func(h *fakeHost) { h.observed.Outcome = hostcontroller.Unknown },
		"missing request": func(h *fakeHost) {
			h.observed = hostcontroller.HostObservation{InvocationRef: hostcontroller.InvocationRef{RequestRef: h.invocation.RequestRef}, Outcome: hostcontroller.Rejected, ErrorCode: "unknown_request"}
		},
		"missing reference":  func(h *fakeHost) { h.observed.InvocationID = "" },
		"different digest":   func(h *fakeHost) { h.observed.Digest = strings.Repeat("0", 64) },
		"different boot":     func(h *fakeHost) { h.observed.BootID = "6a22cc47-70dd-4675-9320-31c073486aa1" },
		"different group":    func(h *fakeHost) { h.observed.ControlGroup = "/system.slice/another.service" },
		"remaining main PID": func(h *fakeHost) { h.observed.MainPID = 42 },
		"incomplete reply":   func(h *fakeHost) { h.observed.ErrorCode = "host_state_unavailable" },
		"transport failure":  func(h *fakeHost) { h.failure = hostcontroller.ErrUnavailable },
	} {
		t.Run(name, func(t *testing.T) {
			current, issued, host := drainFixture(t)
			change(host)
			c := Controller{Host: host}
			if proof, err := c.Stop(t.Context(), current, issued); !errors.Is(err, ErrHeld) || proof != (DrainProof{}) {
				t.Fatalf("unproved drain = %+v, %v", proof, err)
			}
			checkCalls(t, host, "validate", "stop")
		})
	}
}

func TestObserveNeverIssuesStopForRunningOrUnknownInvocation(t *testing.T) {
	current, issued, host := drainFixture(t)
	c := Controller{Host: host}
	host.observed.Outcome, host.observed.MainPID = hostcontroller.Running, 42
	if result, err := c.Observe(t.Context(), current, issued); err != nil || result != host.observed {
		t.Fatalf("running observation = %+v, %v", result, err)
	}
	host.observed.Outcome, host.observed.MainPID = hostcontroller.Unknown, 0
	if _, err := c.Observe(t.Context(), current, issued); !errors.Is(err, ErrHeld) {
		t.Fatalf("unknown observation = %v", err)
	}
	checkCalls(t, host, "validate", "inspect", "validate", "inspect")
}

func TestStopHoldsWhenFrozenSnapshotCannotBeReopened(t *testing.T) {
	current, issued, host := drainFixture(t)
	c := Controller{Host: host}
	host.validate = os.ErrNotExist
	if _, err := c.Stop(t.Context(), current, issued); !errors.Is(err, ErrHeld) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing frozen descriptor = %v", err)
	}
	host.validate = nil
	current.Descriptor.AppStorePath += "-different"
	if _, err := c.Stop(t.Context(), current, issued); !errors.Is(err, ErrHeld) || !errors.Is(err, hostcontroller.ErrIdentity) {
		t.Fatalf("mismatched frozen descriptor = %v", err)
	}
	checkCalls(t, host, "validate", "validate")
}

func TestStopDoesNotIssueAfterCancellationDuringVerification(t *testing.T) {
	current, issued, host := drainFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host.onValidate = cancel
	if proof, err := (Controller{Host: host}).Stop(ctx, current, issued); !errors.Is(err, ErrHeld) || !errors.Is(err, context.Canceled) || proof != (DrainProof{}) {
		t.Fatalf("canceled stop = %+v, %v", proof, err)
	}
	checkCalls(t, host, "validate")
}
