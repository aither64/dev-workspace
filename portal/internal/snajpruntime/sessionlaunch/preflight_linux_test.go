package sessionlaunch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func managedPreflightFixture(t *testing.T) (*Controller, Spec, *peers) {
	t.Helper()
	c, spec, p := fixture(t)
	spec.Worker.ManagedNewV1 = strings.Repeat("a", 64)
	p.spec = spec
	if err := os.MkdirAll(filepath.Join(spec.InstanceDirectory, "members", "lead", "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	var err error
	p.worker, err = supervisor.StageWorker(spec.InstanceDirectory, p.supervisor, spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	return c, spec, p
}

func preflightReader(t *testing.T, c *Controller) *Controller {
	t.Helper()
	reader := cold(c)
	reader.RequireInstalledStartAdmission = true
	reader.Admit = func(context.Context, agentbackend.SessionRef, string) error {
		t.Error("passive preflight used effect admission")
		return ErrHeld
	}
	return reader
}

func TestPreflightOriginalWorkerBeforeIssue(t *testing.T) {
	for _, phase := range []Phase{"", Accepted, HostIssued, HostRunning, HostReady} {
		t.Run("phase "+string(phase), func(t *testing.T) {
			c, spec, p := fixture(t)
			switch phase {
			case "":
			case Accepted:
				if _, err := c.begin(spec); err != nil {
					t.Fatal(err)
				}
			default:
				admit := c.Admit
				c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
					if got, err := c.Inspect(spec); err == nil && got.Phase == phase {
						return errLost
					}
					return admit(ctx, ref, id)
				}
				if got, err := c.Continue(t.Context(), spec); !errors.Is(err, errLost) || got.Phase != phase {
					t.Fatalf("pre-worker checkpoint = %+v, %v", got, err)
				}
				p.calls = nil
				defer observeCustodyFiles(t, c, spec)()
			}
			reader := preflightReader(t, c)
			want := OriginalWorkerPreflight{Phase: phase}
			if got, err := reader.PreflightOriginalWorker(t.Context(), spec, permitCustodyRead); err != nil || got != want {
				t.Fatalf("pre-worker proof = %+v, %v", got, err)
			}
			checkCalls(t, p)
			if phase == "" {
				if _, err := c.Inspect(spec); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing preflight created a continuation: %v", err)
				}
			}
			if phase == "" || phase == Accepted {
				if _, err := c.Bindings.LoadRetained(spec.Descriptor.Slug); !errors.Is(err, agentbackend.ErrNotBound) {
					t.Fatalf("preflight reserved a binding: %v", err)
				}
			}
		})
	}
}

func TestPreflightOriginalWorkerHoldsBindingHoleAndUncertainAbsence(t *testing.T) {
	for _, mode := range []string{"binding without continuation", "dangling continuation parent", "dangling binding namespace", "withdrawn empty read"} {
		t.Run(mode, func(t *testing.T) {
			c, spec, p := fixture(t)
			admit := permitCustodyRead
			switch mode {
			case "binding without continuation":
				if _, err := c.Bindings.ReserveSnajpagent(t.Context(), spec.reservation(), c.Admit); err != nil {
					t.Fatal(err)
				}
			case "dangling continuation parent":
				path, err := c.continuationPath(spec)
				if err != nil {
					t.Fatal(err)
				}
				namespace := filepath.Join(c.Bindings.Root, "snajpagent")
				if err := os.Symlink(filepath.Join(c.Bindings.Root, "missing"), namespace); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fixture is not a dangling ancestor: %v", err)
				}
			case "dangling binding namespace":
				namespace := filepath.Join(c.Bindings.Root, "session-backends")
				if err := os.Symlink(filepath.Join(c.Bindings.Root, "relocated-backends"), namespace); err != nil {
					t.Fatal(err)
				}
			case "withdrawn empty read":
				checks := 0
				admit = func(context.Context, CreationRef) error {
					checks++
					if checks > 1 {
						return errLost
					}
					return nil
				}
			}
			got, err := preflightReader(t, c).PreflightOriginalWorker(t.Context(), spec, admit)
			if !errors.Is(err, ErrHeld) || got != (OriginalWorkerPreflight{}) {
				t.Fatalf("uncertain absence returned %+v, %v", got, err)
			}
			checkCalls(t, p)
		})
	}
}

func TestPreflightOriginalWorkerKeepsOriginalProof(t *testing.T) {
	for _, mode := range []string{"lost Start reply", "unbound proved lead", "bound proved lead"} {
		t.Run(mode, func(t *testing.T) {
			c, spec, p := managedPreflightFixture(t)
			switch mode {
			case "lost Start reply":
				p.workerStartErr = errLost
			case "unbound proved lead":
				admit := c.Admit
				c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
					if record, err := c.load(spec); err == nil && record.Phase == LeadProved {
						return errLost
					}
					return admit(ctx, ref, id)
				}
			}
			progress, err := c.Continue(t.Context(), spec)
			wantPhase, wantRevision := LeadProved, uint64(2)
			if mode != "bound proved lead" {
				wantRevision = 1
				if !errors.Is(err, errLost) {
					t.Fatalf("retained interruption was not reached: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if mode == "lost Start reply" {
				wantPhase = WorkerIssued
			}
			if progress.Phase != wantPhase || progress.Binding.Revision != wantRevision {
				t.Fatalf("wrong retained phase: %+v", progress)
			}
			checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start")
			defer observeCustodyFiles(t, c, spec)()
			admissions := 0
			got, err := preflightReader(t, c).PreflightOriginalWorker(t.Context(), spec, func(_ context.Context, accepted CreationRef) error {
				admissions++
				if accepted != spec.creationRef() {
					return ErrConflict
				}
				return nil
			})
			want := OriginalWorkerPreflight{Phase: wantPhase, Running: p.host, Supervisor: p.supervisor, Worker: p.worker, Owner: p.owner}
			if err != nil || got != want || admissions != 5 {
				t.Fatalf("prior worker = %+v, admissions=%d, %v", got, admissions, err)
			}
			checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
			if retained, err := c.Inspect(spec); err != nil || !reflect.DeepEqual(retained, progress) {
				t.Fatalf("passive preflight advanced original evidence: %+v, %v", retained, err)
			}
		})
	}
}

func TestPreflightOriginalWorkerHoldsUnprovedOwner(t *testing.T) {
	allReads := []string{"host-inspect", "observe", "worker-inspect"}
	for _, tc := range []struct {
		name   string
		change func(*peers)
		calls  []string
	}{
		{"host unavailable", func(p *peers) { p.hostInspectErr = os.ErrNotExist }, allReads[:1]},
		{"host unknown", func(p *peers) { p.host.Outcome = hostcontroller.Unknown }, allReads[:1]},
		{"successor invocation", func(p *peers) { p.host.InvocationID = strings.Repeat("5", 32) }, allReads[:1]},
		{"missing supervisor", func(p *peers) { p.observeErr = os.ErrNotExist }, allReads[:2]},
		{"changed supervisor birth", func(p *peers) { p.supervisor.PIDStart = "12346" }, allReads[:2]},
		{"missing worker", func(p *peers) { p.workerOutcome = supervisor.WorkerMissing }, allReads},
		{"unsynced worker held", func(p *peers) { p.workerOutcome = supervisor.WorkerHeld }, allReads},
		{"pending worker", func(p *peers) { p.workerState = supervisor.WorkerPending }, allReads},
		{"uncertain worker", func(p *peers) { p.workerState = supervisor.WorkerUnknown }, allReads},
		{"refused worker", func(p *peers) { p.workerState = supervisor.WorkerRefused }, allReads},
		{"worker socket missing", func(p *peers) { p.workerInspectErr = os.ErrNotExist }, allReads},
		{"changed worker ref", func(p *peers) { p.changeReply = true }, allReads},
		{"changed worker owner", func(p *peers) { p.owner.StartTicks++ }, allReads},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, spec, p := managedPreflightFixture(t)
			if _, err := c.Continue(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			p.calls = nil
			tc.change(p)
			defer observeCustodyFiles(t, c, spec)()
			got, err := preflightReader(t, c).PreflightOriginalWorker(t.Context(), spec, permitCustodyRead)
			if got != (OriginalWorkerPreflight{}) || (!errors.Is(err, ErrHeld) && !errors.Is(err, ErrConflict)) {
				t.Fatalf("unproved original worker returned %+v, %v", got, err)
			}
			checkCalls(t, p, tc.calls...)
		})
	}
}

func TestPreflightOriginalWorkerRechecksAcrossWaits(t *testing.T) {
	order := []string{"host-inspect", "observe", "worker-inspect"}
	for index, operation := range order {
		t.Run(operation, func(t *testing.T) {
			c, spec, p := managedPreflightFixture(t)
			if _, err := c.Continue(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			p.calls = nil
			defer observeCustodyFiles(t, c, spec)()
			got, err := preflightReader(t, c).PreflightOriginalWorker(t.Context(), spec, func(context.Context, CreationRef) error {
				if count := len(p.calls); count > 0 && p.calls[count-1] == operation {
					return errLost
				}
				return nil
			})
			if !errors.Is(err, errLost) || got != (OriginalWorkerPreflight{}) {
				t.Fatalf("withdrawn read admitted %+v, %v", got, err)
			}
			checkCalls(t, p, order[:index+1]...)
		})
	}
}

func TestPreflightOriginalWorkerHoldsNonmatchingRetainedRecords(t *testing.T) {
	for _, mode := range []string{"omitted managed mode", "InputProved", "changed frozen spec", "changed stage digest", "missing binding"} {
		t.Run(mode, func(t *testing.T) {
			c, spec, p := fixture(t)
			if mode != "omitted managed mode" {
				c, spec, p = managedPreflightFixture(t)
			}
			if _, err := c.Continue(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			if mode == "InputProved" {
				fixtureReady(t, c, spec)
			}
			if mode == "changed frozen spec" {
				spec.Worker.ManagedNewV1 = strings.Repeat("e", 64)
			}
			if mode == "changed stage digest" {
				record, err := c.load(spec)
				if err != nil {
					t.Fatal(err)
				}
				path, err := c.continuationPath(spec)
				if err != nil {
					t.Fatal(err)
				}
				record.Worker.Digest = strings.Repeat("5", 64)
				if err := publish(path, *record, false); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "missing binding" {
				directories, err := filepath.Glob(filepath.Join(c.Bindings.Root, "session-backends", "*", spec.Descriptor.Slug+".json"))
				if err != nil || len(directories) != 1 {
					t.Fatalf("fixture binding: %v, %v", directories, err)
				}
				if err := os.Remove(directories[0]); err != nil {
					t.Fatal(err)
				}
			} else {
				defer observeCustodyFiles(t, c, spec)()
			}
			p.calls = nil
			if got, err := preflightReader(t, c).PreflightOriginalWorker(t.Context(), spec, permitCustodyRead); got != (OriginalWorkerPreflight{}) ||
				(!errors.Is(err, ErrHeld) && !errors.Is(err, ErrConflict)) {
				t.Fatalf("nonmatching retained record returned %+v, %v", got, err)
			}
			checkCalls(t, p)
		})
	}
}
