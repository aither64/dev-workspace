package sessionlaunch

import (
	"context"
	"crypto/sha256"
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

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

const (
	instanceID = "11111111-2222-4333-8444-555555555555"
	hostID     = "11111111-2222-4333-8444-aaaaaaaaaaaa"
	workerID   = "11111111-2222-4333-8444-bbbbbbbbbbbb"
	bootID     = "11111111-2222-4333-8444-cccccccccccc"
)

var errLost = errors.New("fixture reply lost")

var (
	_ Host   = (*hostcontroller.Controller)(nil)
	_ Worker = (*hostcontroller.Controller)(nil)
)

type peers struct {
	t                   *testing.T
	spec                Spec
	host                hostcontroller.HostObservation
	supervisor          supervisor.Observation
	worker              supervisor.WorkerRequestRef
	owner               ownerlaunch.Owner
	workerOutcome       supervisor.WorkerOutcome
	workerState         supervisor.WorkerState
	hostStartErr        error
	hostInspectErr      error
	validateErr         error
	observeErr          error
	workerStartErr      error
	workerResumeErr     error
	workerInspectErr    error
	hostStart           *hostcontroller.HostObservation
	hostInspect         *hostcontroller.HostObservation
	afterHostStart      func()
	afterHostInspect    func()
	startDeadline       time.Time
	inspectDeadline     time.Time
	changeReply         bool
	expectedPredecessor *hostcontroller.InvocationRef
	previousOwner       ownerlaunch.Owner
	calls               []string
}

func fixture(t *testing.T) (*Controller, Spec, *peers) {
	t.Helper()
	root, workspace := t.TempDir(), t.TempDir()
	instance := filepath.Join(root, "instances", instanceID)
	spec := Spec{
		Descriptor: supervisor.Descriptor{Schema: 1, Workspace: workspace, Slug: "2026-12-11-launch",
			Incarnation: strings.Repeat("a", 64), BindingRevision: 1, InstanceID: instanceID,
			RequestID: hostID, AppStorePath: "/nix/store/" + strings.Repeat("b", 32) + "-fixture"},
		Worker: supervisor.WorkerRequest{ID: workerID, Member: "lead", Action: supervisor.WorkerStart,
			Name: "Lead", ConfigDigest: strings.Repeat("c", 64), WorkingDirectory: workspace},
		ReceiptID: strings.Repeat("d", 64), LeadIncarnation: strings.Repeat("e", 64),
		InitialOperationID: strings.Repeat("f", 32), InstanceDirectory: instance,
		PackageRoot: filepath.Join(instance, "requests", hostID, "package-root"), WorkspaceUID: 1000,
	}
	host := hostcontroller.HostObservation{InvocationRef: hostcontroller.InvocationRef{
		RequestRef: hostcontroller.RequestRef{InstanceID: instanceID, RequestID: hostID, Digest: strings.Repeat("8", 64)},
		BootID:     bootID, InvocationID: strings.Repeat("9", 32),
		ControlGroup: "/system.slice/workspace-snajpagent-session@" + instanceID + ".service",
	}, Outcome: hostcontroller.Running, MainPID: 123}
	p := &peers{
		t: t, spec: spec, host: host, workerOutcome: supervisor.WorkerFound,
		supervisor: supervisor.Observation{Version: 1, Descriptor: spec.Descriptor, Digest: host.Digest, BootID: host.BootID,
			InvocationID: host.InvocationID, ControlGroup: host.ControlGroup, PID: host.MainPID, PIDStart: "12345"},
		owner: ownerlaunch.Owner{SessionID: strings.Repeat("3", 32), InstanceID: strings.Repeat("4", 32),
			PID: 456, StartTicks: 23456, BootID: bootID},
	}
	var err error
	p.worker, err = supervisor.LeadStageRef(p.supervisor, spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	c := &Controller{
		Bindings: session.BackendBindingStore{Root: root, Workspace: workspace}, Host: p, Worker: p,
		Admit: func(_ context.Context, ref agentbackend.SessionRef, receipt string) error {
			if ref != spec.sessionRef() || receipt != spec.ReceiptID {
				t.Fatalf("admission addressed wrong receipt: %+v %q", ref, receipt)
			}
			return nil
		},
	}
	return c, spec, p
}

func (p *peers) Prepare(d supervisor.Descriptor, packageRoot string) (hostcontroller.RequestRef, error) {
	p.t.Helper()
	p.calls = append(p.calls, "host-prepare")
	if d != p.spec.Descriptor || packageRoot != p.spec.PackageRoot {
		p.t.Fatal("host prepare escaped accepted scope")
	}
	return p.host.RequestRef, nil
}

func (p *peers) ValidateRequest(d supervisor.Descriptor, ref hostcontroller.RequestRef) error {
	p.t.Helper()
	if d != p.spec.Descriptor || ref != p.host.RequestRef {
		p.t.Fatal("host validation escaped accepted scope")
	}
	return p.validateErr
}

func (p *peers) Start(ctx context.Context, d supervisor.Descriptor, ref hostcontroller.RequestRef, predecessor *hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	p.t.Helper()
	p.calls = append(p.calls, "host-start")
	if d != p.spec.Descriptor || ref != p.host.RequestRef || !reflect.DeepEqual(predecessor, p.expectedPredecessor) {
		p.t.Fatal("host start escaped accepted scope")
	}
	p.startDeadline, _ = ctx.Deadline()
	if p.afterHostStart != nil {
		p.afterHostStart()
	}
	if p.hostStart != nil {
		return *p.hostStart, p.hostStartErr
	}
	return p.host, p.hostStartErr
}

func (p *peers) Inspect(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	p.t.Helper()
	p.calls = append(p.calls, "host-inspect")
	if ref != p.host.RequestRef {
		p.t.Fatal("host inspect escaped accepted scope")
	}
	p.inspectDeadline, _ = ctx.Deadline()
	if p.afterHostInspect != nil {
		p.afterHostInspect()
	}
	if p.hostInspect != nil {
		return *p.hostInspect, p.hostInspectErr
	}
	return p.host, p.hostInspectErr
}

func (p *peers) ObserveReady(_ context.Context, d supervisor.Descriptor, fresh hostcontroller.HostObservation, path string, uid uint32) (supervisor.Observation, error) {
	return p.observe("observe", d, fresh, path, uid)
}

func (p *peers) ObserveInitialReady(_ context.Context, d supervisor.Descriptor, fresh hostcontroller.HostObservation, path string, uid uint32) (supervisor.Observation, error) {
	return p.observe("observe-initial", d, fresh, path, uid)
}

func (p *peers) ObserveNewReady(_ context.Context, d supervisor.Descriptor, fresh hostcontroller.HostObservation, path string, uid uint32) (supervisor.Observation, error) {
	return p.observe("observe-new", d, fresh, path, uid)
}

func (p *peers) observe(call string, d supervisor.Descriptor, fresh hostcontroller.HostObservation, path string, uid uint32) (supervisor.Observation, error) {
	p.t.Helper()
	p.calls = append(p.calls, call)
	if d != p.spec.Descriptor || fresh != p.host || path != filepath.Join(p.spec.InstanceDirectory, "control.sock") || uid != p.spec.WorkspaceUID {
		p.t.Fatal("observe escaped accepted scope")
	}
	return p.supervisor, p.observeErr
}

func (p *peers) StageWorker(ready supervisor.Observation, req supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error) {
	p.t.Helper()
	p.calls = append(p.calls, "worker-stage")
	if ready != p.supervisor || req != p.spec.Worker {
		p.t.Fatal("worker staging escaped accepted scope")
	}
	return p.worker, nil
}

func (p *peers) ExchangeWorker(_ context.Context, fresh hostcontroller.HostObservation, ready supervisor.Observation, uid uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error) {
	p.t.Helper()
	p.calls = append(p.calls, string(op))
	if fresh != p.host || ready != p.supervisor || uid != p.spec.WorkspaceUID || ref != p.worker {
		p.t.Fatal("worker exchange escaped accepted scope")
	}
	if op == supervisor.WorkerWireStart && p.workerStartErr != nil {
		return supervisor.WorkerWireReply{}, p.workerStartErr
	}
	if op == supervisor.WorkerWireResume && p.workerResumeErr != nil {
		return supervisor.WorkerWireReply{}, p.workerResumeErr
	}
	if op == supervisor.WorkerWireInspect && p.workerInspectErr != nil {
		return supervisor.WorkerWireReply{}, p.workerInspectErr
	}
	reply := supervisor.WorkerWireReply{Request: supervisor.WorkerWireRequest{
		Version: supervisor.WorkerWireVersion, Operation: op, Host: ready.WorkerHost(), Worker: ref,
	}, Outcome: p.workerOutcome}
	if p.changeReply {
		reply.Request.Worker.Digest = strings.Repeat("5", 64)
	}
	if p.workerOutcome == supervisor.WorkerFound {
		state := p.workerState
		if state == "" {
			state = supervisor.WorkerReady
		}
		reply.Receipt = &supervisor.WorkerReceipt{RequestID: ref.RequestID, State: state, Owner: p.owner,
			PreviousOwner: p.previousOwner}
	}
	return reply, nil
}

func checkCalls(t *testing.T, p *peers, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(p.calls, want) {
		t.Fatalf("calls = %v, want %v", p.calls, want)
	}
	p.calls = nil
}

func installedStartingFixture(t *testing.T) (*Controller, Spec, *peers, *continuation) {
	t.Helper()
	c, spec, p := fixture(t)
	spec.Worker.ManagedNewV1 = strings.Repeat("7", 64)
	p.spec = spec
	var err error
	p.worker, err = supervisor.LeadStageRef(p.supervisor, spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	c.RequireInstalledStartAdmission = true
	record, err := c.begin(spec)
	if err != nil {
		t.Fatal(err)
	}
	return c, spec, p, record
}

func startingReply(p *peers, invocation bool) hostcontroller.HostObservation {
	reply := p.host
	reply.Outcome = hostcontroller.Starting
	reply.MainPID = 0
	if !invocation {
		reply.InvocationID = ""
		reply.ControlGroup = ""
	}
	return reply
}

func TestFreshInstalledRunningObservesInitialSupervisorOnce(t *testing.T) {
	for _, tc := range []struct {
		name          string
		starting      bool
		invocation    bool
		earlierBudget bool
	}{
		{name: "direct running"},
		{name: "pending job", starting: true},
		{name: "activating invocation", starting: true, invocation: true, earlierBudget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, p, record := installedStartingFixture(t)
			calls := []string{"host-prepare", "host-start"}
			if tc.starting {
				starting := startingReply(p, tc.invocation)
				p.hostStart = &starting
				calls = append(calls, "host-inspect")
			}

			ctx := t.Context()
			var cancel context.CancelFunc
			var earlier time.Time
			if tc.earlierBudget {
				ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				earlier, _ = ctx.Deadline()
			}
			before := time.Now()
			fresh, ready, err := c.continueHost(ctx, record)
			if err != nil || fresh != p.host || ready != p.supervisor || record.Phase != HostReady {
				t.Fatalf("starting host continuation = %+v %+v phase=%s, %v", fresh, ready, record.Phase, err)
			}
			owner, err := c.continueLead(ctx, record, fresh, ready)
			if err != nil || owner != p.owner || record.Phase != LeadProved {
				t.Fatalf("starting lead continuation = %+v phase=%s, %v", owner, record.Phase, err)
			}
			checkCalls(t, p, append(calls, "observe-new", "worker-stage", "worker-start")...)
			if p.startDeadline.IsZero() || tc.starting && p.startDeadline != p.inspectDeadline {
				t.Fatalf("start and inspect did not share one deadline: %v %v", p.startDeadline, p.inspectDeadline)
			}
			if tc.earlierBudget {
				if p.startDeadline != earlier {
					t.Fatalf("earlier caller deadline renewed: got %v want %v", p.startDeadline, earlier)
				}
			} else if !p.startDeadline.After(before) || p.startDeadline.After(before.Add(hostcontroller.HelperTimeout+time.Second)) {
				t.Fatalf("helper deadline outside one budget: start=%v deadline=%v", before, p.startDeadline)
			}
		})
	}
}

func TestFreshInstalledForkKeepsInitialSupervisorObservation(t *testing.T) {
	for _, whole := range []bool{false, true} {
		t.Run(fmt.Sprintf("whole=%t", whole), func(t *testing.T) {
			c, spec, p := fixture(t)
			watermark := ownerlaunch.ForkWatermark{Sequence: 4, End: 800, SHA256: strings.Repeat("6", 64)}
			var err error
			if whole {
				role := ownerlaunch.ForkRoleSeed{Address: "lead", Child: p.owner.SessionID, Source: strings.Repeat("d", 32),
					Watermark: watermark, Operation: spec.InitialOperationID, Rows: []ownerlaunch.ForkRoleRow{{Role: "user", Text: "inherited"}}}
				spec.Worker.ForkRole, err = role.Ref()
				spec.Worker.ManagedNewV1 = spec.Worker.ForkRole.SHA256
			} else {
				spec.Worker.Fork = ownerlaunch.ForkSeed{Child: p.owner.SessionID, Source: strings.Repeat("d", 32),
					Watermark: watermark, Operation: spec.InitialOperationID, User: "inherited user", Assistant: "inherited assistant"}
				spec.Worker.ManagedNewV1, err = spec.Worker.Fork.SHA256()
			}
			if err != nil {
				t.Fatal(err)
			}
			p.spec = spec
			c.RequireInstalledStartAdmission = true
			record, err := c.begin(spec)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := c.continueHost(t.Context(), record); err != nil || record.Phase != HostReady {
				t.Fatalf("fork observation: phase=%s err=%v", record.Phase, err)
			}
			checkCalls(t, p, "host-prepare", "host-start", "observe-initial")
		})
	}
}

func TestFreshInstalledNewLostWorkerStartOnlyInspects(t *testing.T) {
	c, spec, p, record := installedStartingFixture(t)
	ctx := t.Context()
	fresh, ready, err := c.continueHost(ctx, record)
	if err != nil {
		t.Fatal(err)
	}
	p.workerStartErr = errLost
	if _, err := c.continueLead(ctx, record, fresh, ready); !errors.Is(err, errLost) || record.Phase != WorkerIssued {
		t.Fatalf("uncertain worker start: phase=%s err=%v", record.Phase, err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe-new", "worker-stage", "worker-start")

	record, err = c.load(spec)
	if err != nil {
		t.Fatal(err)
	}
	fresh, ready, err = c.continueHost(ctx, record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.continueLead(ctx, record, fresh, ready); err != nil || record.Phase != LeadProved {
		t.Fatalf("worker lookup: phase=%s err=%v", record.Phase, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
}

func TestStartingInspectionRequiresFreshInstalledManagedNew(t *testing.T) {
	for _, mode := range []string{"ordinary launch", "installed flag off"} {
		t.Run(mode, func(t *testing.T) {
			var c *Controller
			var p *peers
			var record *continuation
			if mode == "ordinary launch" {
				var spec Spec
				c, spec, p = fixture(t)
				c.RequireInstalledStartAdmission = true
				var err error
				record, err = c.begin(spec)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				c, _, p, record = installedStartingFixture(t)
				c.RequireInstalledStartAdmission = false
			}
			starting := startingReply(p, false)
			p.hostStart = &starting
			if _, _, err := c.continueHost(t.Context(), record); !errors.Is(err, ErrHeld) || record.Phase != HostIssued {
				t.Fatalf("ineligible Starting advanced: phase=%s err=%v", record.Phase, err)
			}
			checkCalls(t, p, "host-prepare", "host-start")
		})
	}
}

func TestFreshInstalledStartingRejectsInitialNonCandidates(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*peers, *hostcontroller.HostObservation)
		want error
	}{
		{name: "unknown", edit: func(_ *peers, reply *hostcontroller.HostObservation) {
			reply.Outcome = hostcontroller.Unknown
		}, want: ErrHeld},
		{name: "rejected", edit: func(_ *peers, reply *hostcontroller.HostObservation) {
			reply.Outcome, reply.BootID, reply.InvocationID, reply.ControlGroup, reply.ErrorCode = hostcontroller.Rejected, "", "", "", "busy"
		}, want: ErrHeld},
		{name: "stopped", edit: func(p *peers, reply *hostcontroller.HostObservation) {
			*reply = p.host
			reply.Outcome = hostcontroller.Stopped
			reply.MainPID = 0
		}, want: ErrHeld},
		{name: "lost reply", edit: func(p *peers, _ *hostcontroller.HostObservation) {
			p.hostStartErr = errLost
		}, want: errLost},
		{name: "positive pid", edit: func(_ *peers, reply *hostcontroller.HostObservation) {
			reply.MainPID = 1
		}, want: ErrHeld},
		{name: "partial invocation", edit: func(_ *peers, reply *hostcontroller.HostObservation) {
			reply.InvocationID = strings.Repeat("1", 32)
		}, want: ErrHeld},
		{name: "foreign request", edit: func(_ *peers, reply *hostcontroller.HostObservation) {
			reply.RequestID = "11111111-2222-4333-8444-dddddddddddd"
		}, want: ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, p, record := installedStartingFixture(t)
			reply := startingReply(p, false)
			tc.edit(p, &reply)
			p.hostStart = &reply
			if _, _, err := c.continueHost(t.Context(), record); !errors.Is(err, tc.want) || record.Phase != HostIssued {
				t.Fatalf("initial noncandidate advanced: phase=%s err=%v", record.Phase, err)
			}
			checkCalls(t, p, "host-prepare", "host-start")
		})
	}
}

func TestFreshInstalledStartingHoldsAfterPassiveFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*Controller, *peers, *hostcontroller.HostObservation, context.CancelFunc)
		want      error
		calls     []string
	}{
		{name: "repeated Starting", configure: func(_ *Controller, p *peers, starting *hostcontroller.HostObservation, _ context.CancelFunc) {
			p.hostInspect = starting
		}, want: ErrHeld, calls: []string{"host-prepare", "host-start", "host-inspect"}},
		{name: "changed boot", configure: func(_ *Controller, p *peers, _ *hostcontroller.HostObservation, _ context.CancelFunc) {
			changed := p.host
			changed.BootID = "11111111-2222-4333-8444-dddddddddddd"
			p.hostInspect = &changed
		}, want: ErrConflict, calls: []string{"host-prepare", "host-start", "host-inspect"}},
		{name: "changed invocation", configure: func(_ *Controller, p *peers, starting *hostcontroller.HostObservation, _ context.CancelFunc) {
			*starting = startingReply(p, true)
			changed := p.host
			changed.InvocationID = strings.Repeat("1", 32)
			p.hostInspect = &changed
		}, want: ErrConflict, calls: []string{"host-prepare", "host-start", "host-inspect"}},
		{name: "failed validation", configure: func(_ *Controller, p *peers, _ *hostcontroller.HostObservation, _ context.CancelFunc) {
			p.validateErr = errLost
		}, want: errLost, calls: []string{"host-prepare", "host-start"}},
		{name: "admission lost before inspect", configure: func(c *Controller, p *peers, _ *hostcontroller.HostObservation, _ context.CancelFunc) {
			admit := c.Admit
			c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
				if len(p.calls) > 0 && p.calls[len(p.calls)-1] == "host-start" {
					return errLost
				}
				return admit(ctx, ref, receipt)
			}
		}, want: errLost, calls: []string{"host-prepare", "host-start"}},
		{name: "admission lost before checkpoint", configure: func(c *Controller, p *peers, _ *hostcontroller.HostObservation, _ context.CancelFunc) {
			admit := c.Admit
			c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
				if len(p.calls) > 0 && p.calls[len(p.calls)-1] == "host-inspect" {
					return errLost
				}
				return admit(ctx, ref, receipt)
			}
		}, want: errLost, calls: []string{"host-prepare", "host-start", "host-inspect"}},
		{name: "canceled after start", configure: func(_ *Controller, p *peers, _ *hostcontroller.HostObservation, cancel context.CancelFunc) {
			p.afterHostStart = cancel
		}, want: context.Canceled, calls: []string{"host-prepare", "host-start"}},
		{name: "canceled after inspect", configure: func(_ *Controller, p *peers, _ *hostcontroller.HostObservation, cancel context.CancelFunc) {
			p.afterHostInspect = cancel
		}, want: context.Canceled, calls: []string{"host-prepare", "host-start", "host-inspect"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, spec, p, record := installedStartingFixture(t)
			starting := startingReply(p, false)
			p.hostStart = &starting
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tc.configure(c, p, &starting, cancel)
			if _, _, err := c.continueHost(ctx, record); !errors.Is(err, tc.want) || record.Phase != HostIssued {
				t.Fatalf("failed passive observation advanced: phase=%s err=%v", record.Phase, err)
			}
			stored, err := c.load(spec)
			if err != nil || stored.Phase != HostIssued || stored.Running != nil {
				t.Fatalf("failed passive observation changed checkpoint: %+v %v", stored, err)
			}
			checkCalls(t, p, tc.calls...)
		})
	}
}

func TestFreshInstalledStartingCheckpointFailureKeepsIssued(t *testing.T) {
	c, spec, p, record := installedStartingFixture(t)
	starting := startingReply(p, false)
	p.hostStart = &starting
	path, err := c.continuationPath(spec)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	admit := c.Admit
	c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if len(p.calls) > 0 && p.calls[len(p.calls)-1] == "host-inspect" {
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
		}
		return admit(ctx, ref, receipt)
	}
	defer func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}()
	if _, _, err := c.continueHost(t.Context(), record); err == nil || record.Phase != HostIssued {
		t.Fatalf("failed HostRunning checkpoint advanced: phase=%s err=%v", record.Phase, err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "host-inspect")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stored, err := c.load(spec)
	if err != nil || stored.Phase != HostIssued || stored.Running != nil {
		t.Fatalf("failed HostRunning checkpoint changed stored evidence: %+v %v", stored, err)
	}
}

func TestFreshInstalledObservationHoldsBeforeWorker(t *testing.T) {
	denied := errors.New("fixture admission withdrawn after observation")
	for _, tc := range []struct {
		name      string
		want      error
		failAfter string
	}{
		{name: "observation failed", want: errLost},
		{name: "admission withdrawn", want: denied, failAfter: "observe-new"},
		{name: "canceled during admission", want: context.Canceled, failAfter: "observe-new"},
		{name: "HostReady save failed", want: os.ErrExist, failAfter: "observe-new"},
		{name: "WorkerIssued save failed", want: os.ErrExist, failAfter: "worker-stage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, spec, p, record := installedStartingFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path, err := c.continuationPath(spec)
			if err != nil {
				t.Fatal(err)
			}
			var saved string
			restore := func() {
				t.Helper()
				if saved == "" {
					return
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(saved, path); err != nil {
					t.Fatal(err)
				}
				saved = ""
			}
			defer restore()
			admit := c.Admit
			c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
				if n := len(p.calls); tc.failAfter != "" && n != 0 && p.calls[n-1] == tc.failAfter {
					switch tc.want {
					case denied:
						return denied
					case context.Canceled:
						cancel()
					case os.ErrExist:
						saved = path + ".saved"
						if err := os.Rename(path, saved); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(path, 0o700); err != nil {
							t.Fatal(err)
						}
					}
				}
				return admit(ctx, ref, receipt)
			}
			if tc.want == errLost {
				p.observeErr = errLost
			}
			fresh, ready, err := c.continueHost(ctx, record)
			if err == nil {
				_, err = c.continueLead(ctx, record, fresh, ready)
			}
			calls := []string{"host-prepare", "host-start", "observe-new"}
			phase := HostRunning
			if tc.failAfter == "worker-stage" {
				calls = append(calls, "worker-stage")
				phase = HostReady
			}
			if !errors.Is(err, tc.want) || record.Phase != phase {
				t.Fatalf("failed continuation advanced: phase=%s err=%v", record.Phase, err)
			}
			if tc.want == os.ErrExist {
				var saveErr *os.LinkError
				if !errors.As(err, &saveErr) || saveErr.Op != "rename" || saveErr.New != path {
					t.Fatalf("expected failure publishing checkpoint: %v", err)
				}
			}
			checkCalls(t, p, calls...)

			restore()
			stored, err := c.load(spec)
			if err != nil || !reflect.DeepEqual(stored, record) || stored.Worker != nil {
				t.Fatalf("reopened checkpoint: %+v, %v", stored, err)
			}
			c.Admit, p.observeErr = admit, nil
			fresh, ready, err = c.continueHost(t.Context(), stored)
			if err != nil || stored.Phase != HostReady {
				t.Fatalf("original host could not continue: phase=%s err=%v", stored.Phase, err)
			}
			checkCalls(t, p, "host-inspect", "observe")
		})
	}
}

func cold(c *Controller) *Controller {
	reopened := *c
	return &reopened
}

func TestCreationEndsInExactBindingAndNeedsSeparateInputProof(t *testing.T) {
	c, spec, p := fixture(t)
	got, err := c.Continue(t.Context(), spec)
	if err != nil || got.Phase != LeadProved || got.Lead != p.owner ||
		!reflect.DeepEqual(got.Binding, boundLead(spec, p.owner)) {
		t.Fatalf("creation = %+v, %v", got, err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start")
	for _, controller := range []*Controller{c, cold(c)} {
		replay, err := controller.Continue(t.Context(), spec)
		if err != nil || !reflect.DeepEqual(replay, got) {
			t.Fatalf("creation replay = %+v, %v", replay, err)
		}
		checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	}
	c = cold(c)
	if _, err := c.PublishReady(t.Context(), spec, nil); !errors.Is(err, ErrHeld) {
		t.Fatalf("missing input proof did not hold: %v", err)
	}

	verified := 0
	proof := sessionview.Receipt{RequestID: spec.InitialOperationID, Status: sessionview.Committed, Sequence: 5, Event: "input_received"}
	verify := func(_ context.Context, ref InitialInputRef) (sessionview.Receipt, error) {
		verified++
		if ref.OperationID != spec.InitialOperationID || ref.Owner != p.owner ||
			ref.Conversation != (agentbackend.ConversationRef{
				Session: spec.sessionRef(), Backend: "snajpagent", Member: "lead",
				Incarnation: spec.LeadIncarnation, NativeID: p.owner.SessionID,
			}) {
			t.Fatalf("wrong initial input proof request: %+v", ref)
		}
		switch verified {
		case 1:
			return sessionview.Receipt{}, errLost
		case 2:
			other := proof
			other.RequestID = strings.Repeat("6", 32)
			return other, nil
		}
		return proof, nil
	}
	if got, err := c.PublishReady(t.Context(), spec, verify); got.Phase != LeadProved || !errors.Is(err, errLost) {
		t.Fatalf("unknown initial input published readiness: %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	if got, err := c.PublishReady(t.Context(), spec, verify); got.Phase != LeadProved || !errors.Is(err, ErrHeld) {
		t.Fatalf("committed receipt for another operation published readiness: %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	got, err = c.PublishReady(t.Context(), spec, verify)
	if err != nil || got.Phase != Ready || got.Input != proof || !reflect.DeepEqual(got.Binding, readyBinding(spec, p.owner)) {
		t.Fatalf("readiness with exact proof = %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	record, err := cold(c).Inspect(spec)
	if err != nil || !reflect.DeepEqual(got, record) {
		t.Fatalf("passive read after restart = %+v %v", record, err)
	}
	checkCalls(t, p)
	if _, err := cold(c).PublishReady(t.Context(), spec, verify); err != nil || verified != 3 {
		t.Fatalf("ready replay reran the input verifier: %d %v", verified, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
}

func TestForkCreationPublishesOnlyAfterExactInheritedProof(t *testing.T) {
	c, spec, p := fixture(t)
	spec.Worker.Fork = ownerlaunch.ForkSeed{
		Child: strings.Repeat("6", 32), Source: strings.Repeat("7", 32),
		Watermark: ownerlaunch.ForkWatermark{Sequence: 42, End: 8192, SHA256: strings.Repeat("a", 64)},
		Operation: spec.InitialOperationID, User: "inherited user", Assistant: "inherited assistant",
	}
	var err error
	spec.Worker.ManagedNewV1, err = spec.Worker.Fork.SHA256()
	if err != nil {
		t.Fatal(err)
	}
	p.spec = spec
	p.worker, err = supervisor.LeadStageRef(p.supervisor, spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	created, err := c.Continue(t.Context(), spec)
	if err != nil || created.Phase != LeadProved || created.Lead != p.owner {
		t.Fatalf("Fork creation = %+v, %v", created, err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start")
	if _, err := c.PublishReady(t.Context(), spec, func(context.Context, InitialInputRef) (sessionview.Receipt, error) {
		return sessionview.Receipt{}, nil
	}); !errors.Is(err, ErrHeld) {
		t.Fatalf("Fork accepted ordinary input proof: %v", err)
	}

	verified := 0
	verify := func(_ context.Context, ref ForkRef) error {
		verified++
		if ref.OperationID != spec.InitialOperationID || ref.Owner != p.owner || ref.Seed != spec.Worker.Fork ||
			ref.Conversation != (agentbackend.ConversationRef{
				Session: spec.sessionRef(), Backend: "snajpagent", Member: "lead",
				Incarnation: spec.LeadIncarnation, NativeID: p.owner.SessionID,
			}) {
			t.Fatalf("wrong inherited Fork proof request: %+v", ref)
		}
		if verified == 1 {
			return errLost
		}
		return nil
	}
	if got, err := c.PublishForkReady(t.Context(), spec, verify); got.Phase != LeadProved || !errors.Is(err, errLost) {
		t.Fatalf("unknown inherited proof published readiness: %+v, %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	got, err := cold(c).PublishForkReady(t.Context(), spec, verify)
	if err != nil || got.Phase != Ready || got.Input != (sessionview.Receipt{}) ||
		!reflect.DeepEqual(got.Binding, readyBinding(spec, p.owner)) {
		t.Fatalf("Fork readiness = %+v, %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	if _, err := cold(c).PublishForkReady(t.Context(), spec, verify); err != nil || verified != 2 {
		t.Fatalf("Fork readiness replay reran verifier: %d, %v", verified, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")

	changed := spec
	changed.Worker.Fork.Assistant = "changed"
	if _, err := cold(c).Continue(t.Context(), changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed inherited seed reopened creation: %v", err)
	}
}

func TestUnknownHostStartIsObservedAndNeverReissued(t *testing.T) {
	c, spec, p := fixture(t)
	p.hostStartErr = errLost
	if got, err := c.Continue(t.Context(), spec); got.Phase != HostIssued || !errors.Is(err, errLost) {
		t.Fatalf("unknown host start = %+v %v", got, err)
	}
	checkCalls(t, p, "host-prepare", "host-start")
	p.host.Outcome = hostcontroller.Unknown
	if got, err := cold(c).Continue(t.Context(), spec); got.Phase != HostIssued || !errors.Is(err, ErrHeld) {
		t.Fatalf("host uncertainty cleared: %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect")
	p.host.Outcome = hostcontroller.Running
	if got, err := cold(c).Continue(t.Context(), spec); got.Phase != LeadProved || err != nil {
		t.Fatalf("exact positive host inspection did not continue: %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-stage", "worker-start")
}

func TestRunningHostProofSurvivesUnavailableSupervisor(t *testing.T) {
	c, spec, p := fixture(t)
	p.observeErr = errLost
	if got, err := c.Continue(t.Context(), spec); got.Phase != HostRunning || !errors.Is(err, errLost) {
		t.Fatalf("unavailable supervisor = %+v %v", got, err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe")
	p.observeErr = nil
	p.host.InvocationID = strings.Repeat("1", 32)
	p.supervisor.InvocationID = p.host.InvocationID
	if got, err := cold(c).Continue(t.Context(), spec); got.Phase != HostRunning || !errors.Is(err, ErrConflict) {
		t.Fatalf("different invocation continued old request = %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect")
}

func TestUnknownWorkerStartHoldsOnMissingAndAdvancesOnlyOnExactReceipt(t *testing.T) {
	c, spec, p := fixture(t)
	p.workerStartErr = errLost
	if got, err := c.Continue(t.Context(), spec); got.Phase != WorkerIssued || !errors.Is(err, errLost) {
		t.Fatalf("unknown worker start = %+v %v", got, err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start")
	p.workerOutcome = supervisor.WorkerMissing
	if got, err := cold(c).Continue(t.Context(), spec); got.Phase != WorkerIssued || !errors.Is(err, ErrHeld) {
		t.Fatalf("missing receipt made continuation unsafe = %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	p.workerOutcome, p.changeReply = supervisor.WorkerFound, true
	if got, err := cold(c).Continue(t.Context(), spec); got.Phase != WorkerIssued || !errors.Is(err, ErrConflict) {
		t.Fatalf("inexact receipt = %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	p.changeReply = false
	if got, err := cold(c).Continue(t.Context(), spec); got.Phase != LeadProved || err != nil {
		t.Fatalf("exact ready receipt = %+v %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
}

func TestRegistryDenialAndChangedSpecHaveNoEffects(t *testing.T) {
	c, spec, p := fixture(t)
	admit := c.Admit
	denied := errors.New("workspace is no longer registered")
	c.Admit = func(context.Context, agentbackend.SessionRef, string) error { return denied }
	if _, err := c.Continue(t.Context(), spec); !errors.Is(err, denied) {
		t.Fatalf("initial registry denial: %v", err)
	}
	if _, err := c.Inspect(spec); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registry denial wrote a continuation: %v", err)
	}
	if _, err := c.Bindings.LoadRetained(spec.Descriptor.Slug); !errors.Is(err, agentbackend.ErrNotBound) {
		t.Fatalf("registry denial reserved a binding: %v", err)
	}
	checkCalls(t, p)
	c.Admit = admit
	p.host.Outcome = hostcontroller.Starting
	if got, err := c.Continue(t.Context(), spec); got.Phase != HostIssued || !errors.Is(err, ErrHeld) {
		t.Fatalf("starting host should remain pending: %+v %v", got, err)
	}
	checkCalls(t, p, "host-prepare", "host-start")

	changed := spec
	changed.Worker.ConfigDigest = strings.Repeat("1", 64)
	if _, err := cold(c).Continue(t.Context(), changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed accepted spec: %v", err)
	}
	changed = spec
	changed.Descriptor.InstanceID = "11111111-2222-4333-8444-dddddddddddd"
	changed.InstanceDirectory = filepath.Join(filepath.Dir(spec.InstanceDirectory), changed.Descriptor.InstanceID)
	changed.PackageRoot = filepath.Join(changed.InstanceDirectory, "requests", changed.Descriptor.RequestID, "package-root")
	if _, err := cold(c).Continue(t.Context(), changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed instance relocated the original attempt: %v", err)
	}
	c.Admit = func(context.Context, agentbackend.SessionRef, string) error { return denied }
	if _, err := cold(c).Continue(t.Context(), spec); !errors.Is(err, denied) {
		t.Fatalf("cold registry denial: %v", err)
	}
	checkCalls(t, p)
}

func TestMissingContinuationCannotAdoptExistingBinding(t *testing.T) {
	c, spec, p := fixture(t)
	if _, err := c.Bindings.ReserveSnajpagent(t.Context(), spec.reservation(), c.Admit); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Continue(t.Context(), spec); !errors.Is(err, ErrHeld) {
		t.Fatalf("adopted reservation without launch evidence: %v", err)
	}
	checkCalls(t, p)
}

func TestColdReadyPublicationUsesOriginalPersistedInputProof(t *testing.T) {
	c, spec, p := fixture(t)
	if _, err := c.Continue(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start")
	admit := c.Admit
	blocked := errors.New("publication admission unavailable")
	verified := 0
	c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if verified > 0 {
			return blocked
		}
		return admit(ctx, ref, receipt)
	}
	proof := sessionview.Receipt{RequestID: spec.InitialOperationID, Status: sessionview.Committed, Sequence: 5, Event: "input_received"}
	verify := func(_ context.Context, ref InitialInputRef) (sessionview.Receipt, error) {
		verified++
		if ref.OperationID != spec.InitialOperationID || ref.Owner != p.owner {
			t.Fatalf("unexpected admission proof target: %+v", ref)
		}
		return proof, nil
	}
	if got, err := c.PublishReady(t.Context(), spec, verify); !errors.Is(err, blocked) ||
		got.Phase != InputProved || got.Input != proof || got.Binding.State != "creating" {
		t.Fatalf("interrupted publication = %+v, %v", got, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	restarted := cold(c)
	restarted.Admit = admit
	if got, err := restarted.PublishReady(t.Context(), spec, verify); err != nil || got.Phase != Ready || verified != 1 {
		t.Fatalf("publication replay = %+v, %v, verifications=%d", got, err, verified)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
}

func TestInitialInputProofRequiresOrdinarySubmissionEvent(t *testing.T) {
	id := strings.Repeat("a", 32)
	proof := sessionview.Receipt{RequestID: id, Status: sessionview.Committed, Sequence: 5}
	for _, event := range []string{"future_turn_queued", "steering_added", "input_edited", ""} {
		proof.Event = event
		if inputMatches(proof, id) {
			t.Fatalf("accepted noninitial event %q", event)
		}
	}
	proof.Event = "input_received"
	if !inputMatches(proof, id) {
		t.Fatal("ordinary initial submission proof refused")
	}
}

func TestManagedNewControllerBindsExactStagedCommitment(t *testing.T) {
	for _, mode := range []string{"exact", "malformed", "different-stage", "different-config", "held-inspect"} {
		t.Run(mode, func(t *testing.T) {
			c, spec, p := fixture(t)
			spec.Worker.ManagedNewV1 = strings.Repeat("a", 64)
			if mode == "malformed" {
				spec.Worker.ManagedNewV1 = "not-a-commitment"
				if _, err := c.Continue(t.Context(), spec); !errors.Is(err, ErrConflict) || len(p.calls) != 0 {
					t.Fatalf("malformed commitment entered continuation: %v, %v", err, p.calls)
				}
				return
			}
			member := filepath.Join(spec.InstanceDirectory, "members", "lead")
			if err := os.MkdirAll(filepath.Join(member, "requests"), 0o700); err != nil {
				t.Fatal(err)
			}
			if mode == "different-config" {
				spec.Worker.ConfigDigest = fmt.Sprintf("%x", sha256.Sum256([]byte("[agent]\nmodel = original\n")))
			}
			p.spec = spec
			staged := spec.Worker
			switch mode {
			case "different-stage":
				staged.ManagedNewV1 = strings.Repeat("b", 64)
			case "different-config":
				changed := []byte("[agent]\nmodel = replacement\n")
				staged.ConfigDigest = fmt.Sprintf("%x", sha256.Sum256(changed))
				if err := os.WriteFile(filepath.Join(member, "config.ini"), changed, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			p.worker, err = supervisor.StageWorker(spec.InstanceDirectory, p.supervisor, staged)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "held-inspect" {
				p.workerStartErr = errLost
				if got, err := c.Continue(t.Context(), spec); !errors.Is(err, errLost) || got.Phase != WorkerIssued {
					t.Fatalf("lost managed start = %+v, %v", got, err)
				}
				checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start")
				p.workerOutcome = supervisor.WorkerHeld
				restarted := cold(c)
				got, err := restarted.Continue(t.Context(), spec)
				if !errors.Is(err, ErrHeld) || got.Phase != WorkerIssued || !reflect.DeepEqual(got.Binding, spec.reservation()) {
					t.Fatalf("held managed inspection = %+v, %v", got, err)
				}
				checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
				_, err = restarted.PublishReady(t.Context(), spec, func(context.Context, InitialInputRef) (sessionview.Receipt, error) {
					t.Fatal("held managed inspection reached input verification")
					return sessionview.Receipt{}, nil
				})
				if !errors.Is(err, ErrHeld) {
					t.Fatalf("unproved managed lead accepted for publication: %v", err)
				}
				checkCalls(t, p)
				p.workerOutcome = supervisor.WorkerFound
			}
			got, err := c.Continue(t.Context(), spec)
			if mode == "different-stage" || mode == "different-config" {
				if !errors.Is(err, ErrConflict) || got.Phase != HostReady || !reflect.DeepEqual(got.Binding, spec.reservation()) {
					t.Fatalf("foreign stage = %+v, %v", got, err)
				}
				checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage")
				retained, err := c.load(spec)
				if err != nil || retained.Phase != HostReady || retained.Worker != nil {
					t.Fatalf("foreign stage changed the durable checkpoint: %+v, %v", retained, err)
				}
				return
			}
			if err != nil || got.Phase != LeadProved || got.Lead != p.owner {
				t.Fatalf("exact managed lead = %+v, %v", got, err)
			}
			if mode == "held-inspect" {
				checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
			} else {
				checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start")
			}
			custody, err := cold(c).OpenLead(t.Context(), spec.creationRef(), got.Binding, permitCustodyRead)
			if err != nil || custody.Spec != spec || custody.Worker != p.worker || custody.Owner != p.owner {
				t.Fatalf("cold original custody = %+v, %v", custody, err)
			}
			if len(p.calls) != 0 {
				t.Fatalf("passive custody performed an effect: %v", p.calls)
			}
		})
	}
}

func TestManagedResumePersistsSuccessorWithoutChangingOriginalInput(t *testing.T) {
	testManagedResume(t, false, false, false)
}

func TestManagedTeamResumePublishesOnlyAfterPassiveMemberRecovery(t *testing.T) {
	testManagedResume(t, true, false, false)
}

func TestManagedForkResealsAndResumesWithoutInitialInput(t *testing.T) {
	testManagedResume(t, false, true, false)
}

func TestManagedColdTeamDeadlineBeforeCheckpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { testManagedResume(t, true, false, true) })
}

func checkColdTeamIssueDeadline(t *testing.T, c *Controller, team *resumeTeamPeer, prior LeadCustody,
	request ManagedResumeSpec, memberReleases *int,
) {
	t.Helper()
	sequence, operation, err := prior.Origin()
	if err != nil {
		t.Fatal(err)
	}
	lead := request.Spec.Worker.ManagedResume
	member := team.member.Request.ManagedResume
	sealLead, err := managedCut(lead, prior.Spec, sequence, operation, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	first := team.member.FirstInput
	sealMember, err := managedCut(member, prior.Spec, first.Sequence, first.RequestID, nil, lead.Cut)
	if err != nil {
		t.Fatal(err)
	}
	observed := hostcontroller.ColdObservation{Predecessor: prior.Running.InvocationRef, CurrentBootID: team.host.BootID}
	proof := ManagedResumeCutProof{BindingRevision: prior.Binding.Revision, BindingSHA256: digestValue(prior.Binding),
		OriginSequence: sequence, OriginOperation: operation,
		Lead:    SealedResumeWriter{Worker: lead.Predecessor, Journal: sealLead, ReadySHA256: lead.ReadySHA256},
		Members: []SealedResumeWriter{{Worker: member.Predecessor, Journal: sealMember, ReadySHA256: member.ReadySHA256}}}
	sourceReads, drift := 0, false
	c.ResumeCold = func(_ context.Context, selected ManagedColdResumeLink) (ManagedColdResumeSource, error) {
		if selected != *request.Cold {
			t.Fatal("requested a different cold source")
		}
		sourceReads++
		cut := proof
		if drift {
			cut.Members = append([]SealedResumeWriter(nil), proof.Members...)
			cut.Members[0].ReadySHA256 = strings.Repeat("e", 64)
		}
		return ManagedColdResumeSource{Host: observed, Cut: cut}, nil
	}
	hostStarts, leadReleases := 0, 0
	c.Host = coldResumePeer{peers: team.peers, expected: observed, checkIssued: func() { hostStarts++ }}
	resume := func(allowance time.Duration) (LeadCustody, error) {
		ctx, cancel := context.WithTimeout(t.Context(), allowance)
		defer cancel()
		return c.ResumeManagedCold(ctx, prior, request, func() error { leadReleases++; return nil })
	}
	for _, attempt := range []struct {
		allowance time.Duration
		stageTime time.Duration
		stages    int
	}{
		{18 * time.Second, 0, 0},
		{24 * time.Second, 2 * time.Second, 1},
	} {
		team.stageTime = attempt.stageTime
		if _, err := resume(attempt.allowance); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("short cold allowance reached member issue: %v", err)
		}
		saved, found, err := c.InspectManagedColdResume(t.Context(), prior, *request.Cold)
		if err != nil || !found || saved.Phase != LeadProved || len(saved.Members) != 0 ||
			team.stages != attempt.stages || *memberReleases != 0 || len(team.exchange) != 0 {
			t.Fatalf("short cold allowance changed issue custody: found=%t phase=%s stages=%d releases=%d exchanges=%v error=%v",
				found, saved.Phase, team.stages, *memberReleases, team.exchange, err)
		}
	}
	team.stageTime = 0
	if _, err := resume(time.Minute); !errors.Is(err, errLost) {
		t.Fatalf("first member issue did not retain the lost response: %v", err)
	}
	team.inspectMissing = true
	if _, err := resume(18 * time.Second); !errors.Is(err, ErrHeld) {
		t.Fatalf("missing saved member was not held: %v", err)
	}
	team.inspectMissing = false
	current, err := resume(18 * time.Second)
	if err != nil || len(current.Members) != 1 || current.Members[0].Ready != team.ready ||
		hostStarts != 1 || leadReleases != 1 || *memberReleases != 1 || team.stages != 2 ||
		!reflect.DeepEqual(team.exchange, []supervisor.WorkerOperation{supervisor.WorkerWireResume,
			supervisor.WorkerWireInspect, supervisor.WorkerWireInspect}) {
		t.Fatalf("saved cold worker was not recovered by exact Inspect: starts=%d releases=%d/%d exchanges=%v error=%v",
			hostStarts, leadReleases, *memberReleases, team.exchange, err)
	}
	// Prove current custody and its exact completed arm with one source
	// read. A later request must read again and reject member-cut drift.
	sourceReads = 0
	leadProof, completed, err := c.OpenTeamLeadWithResume(t.Context(), prior.Spec.creationRef(), current.Binding, permitCustodyRead, c.ResumeTeam.Binding)
	if err != nil || completed == nil || completed.Phase != Ready || !reflect.DeepEqual(completed.Request, request) ||
		!reflect.DeepEqual(leadProof, current) || sourceReads != 1 {
		t.Fatalf("current Team open lost its exact completed arm: reads=%d err=%v", sourceReads, err)
	}
	drift = true
	_, completed, err = c.OpenTeamLeadWithResume(t.Context(), prior.Spec.creationRef(), current.Binding, permitCustodyRead, c.ResumeTeam.Binding)
	if err == nil || completed != nil || sourceReads != 2 {
		t.Fatalf("later Team open reused the arm after a changed member cut: reads=%d err=%v", sourceReads, err)
	}

}

type resumeTeamPeer struct {
	*peers
	member         ManagedResumeMemberSpec
	ready          supervisor.WorkerReceipt
	exchange       []supervisor.WorkerOperation
	extra          *resumeTeamPeer
	stages         int
	stageTime      time.Duration
	inspectMissing bool
}

func (p *resumeTeamPeer) StageMember(host supervisor.Observation, request supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error) {
	if p.extra != nil && request.Member == p.extra.member.Request.Member {
		return p.extra.StageMember(host, request)
	}
	if host != p.supervisor || request != p.member.Request {
		p.t.Fatal("staged a different retained member")
	}
	p.stages++
	time.Sleep(p.stageTime)
	return supervisor.MemberStageRef(host, request)
}

func (p *resumeTeamPeer) ExchangeMember(ctx context.Context, fresh hostcontroller.HostObservation, host supervisor.Observation,
	uid uint32, op supervisor.WorkerOperation, worker supervisor.WorkerRequestRef, previous ...ownerlaunch.Owner,
) (supervisor.WorkerWireReply, error) {
	if p.extra != nil && worker.Member == p.extra.member.Request.Member {
		return p.extra.ExchangeMember(ctx, fresh, host, uid, op, worker, previous...)
	}
	ref, err := supervisor.MemberStageRef(host, p.member.Request)
	if err != nil || fresh != p.host || host != p.supervisor || uid != p.spec.WorkspaceUID ||
		worker != ref || len(previous) != 1 || previous[0] != p.ready.PreviousOwner {
		p.t.Fatal("member exchange escaped the frozen replacement")
	}
	p.exchange = append(p.exchange, op)
	if op == supervisor.WorkerWireResume {
		return supervisor.WorkerWireReply{}, errLost
	}
	reply := supervisor.WorkerWireReply{Request: supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion,
		Operation: op, Host: host.WorkerHost(), Worker: worker}, Outcome: supervisor.WorkerFound, Receipt: &p.ready}
	if p.inspectMissing {
		reply.Outcome, reply.Receipt = supervisor.WorkerMissing, nil
	}
	return reply, nil
}

func testManagedResume(t *testing.T, cohort, fork, coldDeadline bool, archivePublication ...string) {
	t.Helper()
	c, spec, p := fixture(t)
	spec.Worker.ManagedNewV1 = strings.Repeat("7", 64)
	spec.Worker.AllowPrimarySelection = true
	sequence := uint64(1)
	if fork {
		sequence = 2
		spec.Worker.AllowPrimarySelection = false
		spec.Worker.Fork = ownerlaunch.ForkSeed{Child: p.owner.SessionID, Source: strings.Repeat("7", 32),
			Watermark: ownerlaunch.ForkWatermark{Sequence: 10, End: 1000, SHA256: strings.Repeat("8", 64)},
			Operation: spec.InitialOperationID, User: "inherited user", Assistant: "inherited assistant"}
		var err error
		spec.Worker.ManagedNewV1, err = spec.Worker.Fork.SHA256()
		if err != nil {
			t.Fatal(err)
		}
	}
	p.spec = spec
	var err error
	p.worker, err = supervisor.LeadStageRef(p.supervisor, spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	created, err := c.Continue(t.Context(), spec)
	if err != nil || created.Phase != LeadProved {
		t.Fatalf("original managed owner = %+v, %v", created, err)
	}
	var ready Progress
	if fork {
		ready, err = c.PublishForkReady(t.Context(), spec, func(context.Context, ForkRef) error { return nil })
	} else {
		ready, err = c.PublishReady(t.Context(), spec, func(context.Context, InitialInputRef) (sessionview.Receipt, error) {
			return sessionview.Receipt{RequestID: spec.InitialOperationID, Sequence: sequence,
				Status: sessionview.Committed, Event: "input_received"}, nil
		})
	}
	if err != nil || ready.Phase != Ready {
		t.Fatalf("original ready = %+v, %v", ready, err)
	}
	binding := ready.Binding
	memberOwner := p.owner
	slot := session.BackendConversation{Address: "implementer0", Incarnation: strings.Repeat("d", 64), State: "creating"}
	if cohort {
		memberOwner.SessionID, memberOwner.InstanceID = strings.Repeat("c", 32), strings.Repeat("d", 32)
		memberOwner.PID++
		snapshot, err := c.Bindings.LoadSnajpagentBindingSnapshot(spec.Descriptor.Slug)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err = c.Bindings.AppendSnajpagentMember(t.Context(), snapshot, slot, c.Admit)
		if err != nil {
			t.Fatal(err)
		}
		binding = snapshot.Binding()
		binding.Revision++
		slot.State, slot.NativeID = "ready", memberOwner.SessionID
		binding.Conversations[1] = slot
		if _, err := c.Bindings.CompareAndSwapSnajpagent(t.Context(), snapshot, binding, c.Admit); err != nil {
			t.Fatal(err)
		}
	}
	verifyTeam := func(_ context.Context, original, current session.BackendBinding) error {
		if !reflect.DeepEqual(original, ready.Binding) || !reflect.DeepEqual(current, binding) {
			return ErrConflict
		}
		return nil
	}
	open := func(controller *Controller) (LeadCustody, error) {
		if fork {
			return controller.OpenLead(t.Context(), spec.creationRef(), binding, permitCustodyRead)
		}
		return controller.OpenTeamLead(t.Context(), spec.creationRef(), binding, permitCustodyRead, verifyTeam)
	}
	predecessor, err := open(c)
	if err != nil {
		t.Fatal(err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-start",
		"host-inspect", "observe", "worker-inspect")

	encoded, err := json.Marshal(predecessor)
	if err != nil {
		t.Fatal(err)
	}
	next := spec
	next.Descriptor.RequestID = "22222222-2222-4222-8222-aaaaaaaaaaaa"
	next.Descriptor.ReplacesRequestID = spec.Descriptor.RequestID
	next.PackageRoot = filepath.Join(next.InstanceDirectory, "requests", next.Descriptor.RequestID, "package-root")
	cut := fmt.Sprintf("1:2:1:3:1:4:42:8192:%s:%d:%s", strings.Repeat("a", 64), sequence, spec.InitialOperationID)
	next.Worker = supervisor.WorkerRequest{
		ID: "22222222-2222-4222-8222-bbbbbbbbbbbb", Member: "lead", Action: supervisor.WorkerResume,
		WorkingDirectory: spec.Worker.WorkingDirectory, ConfigDigest: spec.Worker.ConfigDigest,
		SessionID: predecessor.Owner.SessionID, PreviousRequestID: spec.Worker.ID,
		ManagedNewV1: spec.Worker.ManagedNewV1, AllowPrimarySelection: spec.Worker.AllowPrimarySelection,
		ManagedResume: supervisor.ManagedResumeProjection{
			Predecessor: supervisor.ManagedResumePredecessor{Host: predecessor.Supervisor, Worker: predecessor.Worker,
				EnvironmentDigest: strings.Repeat("6", 64)},
			Owner: predecessor.Owner, ReadySHA256: fmt.Sprintf("%x", sha256.Sum256(encoded)), Cut: cut,
		},
	}
	request := ManagedResumeSpec{OperationID: strings.Repeat("5", 64), Spec: next}
	var firstLink []ManagedResumeLink
	var firstArchive ManagedResumeArchive
	if fork {
		link := ManagedResumeLink{ArchiveOperation: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64)}
		request.Archive, firstLink = &link, []ManagedResumeLink{link}
		projection := next.Worker.ManagedResume
		seal, err := managedCut(projection, spec, sequence, spec.InitialOperationID, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		firstArchive = ManagedResumeArchive{BindingRevision: binding.Revision, BindingSHA256: digestValue(binding),
			OriginSequence: sequence, OriginOperation: spec.InitialOperationID,
			Lead: SealedResumeWriter{Worker: projection.Predecessor, Journal: seal, ReadySHA256: projection.ReadySHA256}}
		c.ResumeArchive = func(_ context.Context, selected ManagedResumeLink) (ManagedResumeArchive, error) {
			if selected != link {
				return ManagedResumeArchive{}, ErrConflict
			}
			return firstArchive, nil
		}
		crossed := request
		crossed.Spec.Worker.Fork = spec.Worker.Fork
		if _, err := c.ResumeManaged(t.Context(), predecessor, crossed, func() error {
			t.Fatal("replacement with startup seed reached stopped writer")
			return nil
		}); !errors.Is(err, ErrConflict) || len(p.calls) != 0 {
			t.Fatalf("replacement with startup seed admitted: %v", err)
		}
	}
	var team *resumeTeamPeer
	memberReleases := 0
	if cohort {
		prior := supervisor.WorkerRequest{ID: "22222222-2222-4222-8222-cccccccccccc",
			Member: slot.Address, Action: supervisor.WorkerStart, WorkingDirectory: spec.Worker.WorkingDirectory,
			ConfigDigest: spec.Worker.ConfigDigest, Name: "fixture/implementer0", ManagedNewV1: strings.Repeat("c", 64),
			HostToolSHA256: strings.Repeat("d", 64), MemberIncarnation: slot.Incarnation, AddID: "22222222-2222-4222-8222-dddddddddddd"}
		priorRef, err := supervisor.MemberStageRef(predecessor.Supervisor, prior)
		if err != nil {
			t.Fatal(err)
		}
		first := sessionview.Receipt{RequestID: strings.Repeat("e", 32), Sequence: 2, Status: sessionview.Committed, Event: "input_received"}
		worker := prior
		worker.ID, worker.Action, worker.Name, worker.SessionID, worker.PreviousRequestID =
			"22222222-2222-4222-8222-eeeeeeeeeeee", supervisor.WorkerResume, "", memberOwner.SessionID, prior.ID
		worker.ManagedResume = supervisor.ManagedResumeProjection{Predecessor: supervisor.ManagedResumePredecessor{
			Host: predecessor.Supervisor, Worker: priorRef, EnvironmentDigest: strings.Repeat("6", 64)}, Owner: memberOwner,
			ReadySHA256: strings.Repeat("7", 64), Cut: "1:5:1:6:1:7:41:8192:" + strings.Repeat("a", 64) + ":2:" + first.RequestID}
		member := ManagedResumeMemberSpec{Request: worker, FirstInput: first}
		bound, err := json.Marshal(binding)
		if err != nil {
			t.Fatal(err)
		}
		request.Cohort = &ManagedResumeCohort{BindingSHA256: fmt.Sprintf("%x", sha256.Sum256(bound)),
			RosterSHA256: strings.Repeat("a", 64), Members: []ManagedResumeMemberSpec{member}}
		successor := memberOwner
		successor.InstanceID, successor.PID = strings.Repeat("f", 32), memberOwner.PID+1
		team = &resumeTeamPeer{peers: p, member: member, ready: supervisor.WorkerReceipt{
			RequestID: worker.ID, State: supervisor.WorkerReady, Owner: successor, PreviousOwner: memberOwner}}
		c.Worker = team
		c.ResumeTeam = &ManagedResumeTeamAdmission{Binding: verifyTeam,
			Check: func(_ context.Context, got ManagedResumeSpec) error {
				if !reflect.DeepEqual(got, request) {
					return ErrConflict
				}
				return nil
			}, ReleaseStopped: func(_ context.Context, got ManagedResumeMemberSpec) error {
				if got != member {
					return ErrConflict
				}
				memberReleases++
				return nil
			}, VerifyReady: func(_ context.Context, got ManagedResumeMemberCustody) error {
				if got.Spec != member || got.Ready != team.ready {
					return ErrConflict
				}
				return nil
			}}
	}
	p.spec = next
	p.expectedPredecessor = &predecessor.Running.InvocationRef
	p.previousOwner = predecessor.Owner
	p.host.RequestID = next.Descriptor.RequestID
	p.host.Digest = strings.Repeat("4", 64)
	p.host.InvocationID = strings.Repeat("2", 32)
	if coldDeadline {
		p.host.BootID = "11111111-2222-4333-8444-999999999999"
		p.owner.BootID, team.ready.Owner.BootID = p.host.BootID, p.host.BootID
		request.Cold = &ManagedColdResumeLink{OperationID: request.OperationID, SourceSHA256: strings.Repeat("b", 64)}
	}
	p.supervisor = supervisor.Observation{Version: 1, Descriptor: next.Descriptor, Digest: p.host.Digest,
		BootID: p.host.BootID, InvocationID: p.host.InvocationID, ControlGroup: p.host.ControlGroup,
		PID: p.host.MainPID, PIDStart: "23456"}
	p.owner.InstanceID = strings.Repeat("8", 32)
	p.worker, err = supervisor.LeadStageRef(p.supervisor, next.Worker)
	if err != nil {
		t.Fatal(err)
	}
	if coldDeadline {
		checkColdTeamIssueDeadline(t, c, team, predecessor, request, &memberReleases)
		return
	}
	releases := 0
	p.workerResumeErr = errLost
	if _, err := c.ResumeManaged(t.Context(), predecessor, request, func() error {
		releases++
		return nil
	}); !errors.Is(err, errLost) || releases != 1 {
		t.Fatalf("lost managed successor reply releases=%d, %v", releases, err)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-resume")
	stored, found, err := cold(c).InspectManagedResume(t.Context(), predecessor, request.OperationID, firstLink...)
	if err != nil || !found || !reflect.DeepEqual(stored.Request, request) || stored.Phase != WorkerIssued {
		t.Fatalf("stored managed successor = %+v, found=%v, %v", stored, found, err)
	}
	p.workerResumeErr = nil
	resume := func() (LeadCustody, error) {
		return cold(c).ResumeManaged(t.Context(), predecessor, request, func() error {
			t.Fatal("issued managed successor recovery released the stopped cut again")
			return errors.New("unreachable")
		})
	}
	if cohort {
		if _, err := resume(); !errors.Is(err, errLost) || memberReleases != 1 {
			t.Fatal("did not retain the exact lost member Resume", err)
		}
		checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
		if _, err := open(cold(c)); !errors.Is(err, ErrHeld) {
			t.Fatal("a successor lead escaped before the entire cohort was proved", err)
		}
	}
	current, err := resume()
	if err != nil || current.Spec != next || current.Owner != p.owner || current.Input != predecessor.Input || releases != 1 {
		t.Fatalf("managed successor = %+v, releases=%d, %v", current, releases, err)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	if cohort && (!reflect.DeepEqual(team.exchange, []supervisor.WorkerOperation{supervisor.WorkerWireResume, supervisor.WorkerWireInspect}) ||
		memberReleases != 1 || len(current.Members) != 1 || current.Members[0].Ready != team.ready) {
		t.Fatal("successor cohort was not published from the exact passive receipt")
	}
	reopened, err := open(cold(c))
	if err != nil || !reflect.DeepEqual(reopened, current) {
		t.Fatalf("cold successor custody = %+v, %v", reopened, err)
	}
	single, err := cold(c).OpenLead(t.Context(), spec.creationRef(), binding, permitCustodyRead)
	if cohort {
		if !errors.Is(err, ErrConflict) {
			t.Fatal("the conventional lead reader admitted a member suffix", err)
		}
	} else if err != nil || !reflect.DeepEqual(single, current) {
		t.Fatal("the conventional lead reader lost sole-lead successor custody", err)
	}
	var original LeadCustody
	if fork {
		original, err = cold(c).OpenOriginalLead(t.Context(), spec.creationRef(), binding, permitCustodyRead)
	} else {
		original, err = cold(c).OpenOriginalTeamLead(t.Context(), spec.creationRef(), binding, permitCustodyRead, verifyTeam)
	}
	if err != nil || !reflect.DeepEqual(original, predecessor) {
		t.Fatalf("cold predecessor custody = %+v, %v", original, err)
	}
	again, err := cold(c).ResumeManaged(t.Context(), predecessor, request, func() error {
		t.Fatal("terminal managed resume released the stopped cut again")
		return nil
	})
	if err != nil || !reflect.DeepEqual(again, current) || len(p.calls) != 0 {
		t.Fatalf("terminal managed retry = %+v calls=%v, %v", again, p.calls, err)
	}
	// Add a new member to the published successor before taking the next
	// archive cut. The old transfer must still resolve on its frozen prefix.
	if cohort {
		add := session.BackendConversation{Address: "implementer1", Incarnation: strings.Repeat("3", 64), State: "creating"}
		snapshot, err := c.Bindings.LoadSnajpagentBindingSnapshot(spec.Descriptor.Slug)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err = c.Bindings.AppendSnajpagentMember(t.Context(), snapshot, add, c.Admit)
		if err != nil {
			t.Fatal(err)
		}
		binding = snapshot.Binding()
		withCreating, err := open(c)
		if err != nil || withCreating.Owner != current.Owner || len(withCreating.Members) != 1 {
			t.Fatal("proved Add suffix changed the restored cohort", err)
		}
		add.State, add.NativeID = "ready", strings.Repeat("7", 32)
		binding = snapshot.Binding()
		binding.Revision++
		binding.Conversations[len(binding.Conversations)-1] = add
		if _, err := c.Bindings.CompareAndSwapSnajpagent(t.Context(), snapshot, binding, c.Admit); err != nil {
			t.Fatal(err)
		}
		current, err = open(c)
		if err != nil || len(current.Members) != 1 {
			t.Fatal("proved Ready suffix changed the saved transfer", err)
		}
		original.Binding = binding
	}
	// Freeze only the completed arm on the terminal archive. Its cut belongs
	// to the current writer and advances on the same files after Resume.
	saved, err := c.CompletedResume(t.Context(), current)
	if err != nil || saved == nil || !saved.Complete() {
		t.Fatal("terminal Resume arm missing", err)
	}
	link := ManagedResumeLink{ArchiveOperation: strings.Repeat("3", 64), ArchiveSHA256: strings.Repeat("4", 64)}
	replacement := current.Spec
	replacement.Descriptor.RequestID = "44444444-4444-4444-8444-aaaaaaaaaaaa"
	replacement.Descriptor.ReplacesRequestID = current.Spec.Descriptor.RequestID
	replacement.PackageRoot = filepath.Join(replacement.InstanceDirectory, "requests", replacement.Descriptor.RequestID, "package-root")
	replacement.Worker.ID, replacement.Worker.PreviousRequestID = "44444444-4444-4444-8444-bbbbbbbbbbbb", current.Worker.RequestID
	projection := supervisor.ManagedResumeProjection{
		Predecessor: supervisor.ManagedResumePredecessor{Host: current.Supervisor, Worker: current.Worker,
			EnvironmentDigest: strings.Repeat("6", 64)},
		Owner: current.Owner, ReadySHA256: digestValue(current),
		Cut: fmt.Sprintf("1:2:1:3:1:4:51:9220:%s:%d:%s", strings.Repeat("b", 64), sequence, spec.InitialOperationID),
	}
	replacement.Worker.ManagedResume = projection
	nextCut, err := managedCut(projection, spec, sequence, spec.InitialOperationID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	source := ManagedResumeArchive{BindingRevision: binding.Revision, BindingSHA256: digestValue(binding),
		OriginSequence: sequence, OriginOperation: spec.InitialOperationID,
		Lead:      SealedResumeWriter{Worker: projection.Predecessor, Journal: nextCut, ReadySHA256: projection.ReadySHA256},
		Completed: saved}
	againRequest := ManagedResumeSpec{OperationID: strings.Repeat("6", 64), Spec: replacement, Archive: &link}
	if cohort {
		m := current.Members[0]
		worker := m.Spec.Request
		worker.ID, worker.PreviousRequestID = "44444444-4444-4444-8444-cccccccccccc", m.Worker.RequestID
		prior := supervisor.ManagedResumeProjection{
			Predecessor: supervisor.ManagedResumePredecessor{Host: current.Supervisor, Worker: m.Worker,
				EnvironmentDigest: strings.Repeat("6", 64)},
			Owner: m.Ready.Owner, ReadySHA256: strings.Repeat("8", 64),
			Cut: "1:5:1:6:1:7:41:8192:" + strings.Repeat("a", 64) + ":2:" + m.Spec.FirstInput.RequestID,
		}
		worker.ManagedResume = prior
		memberCut, err := managedCut(prior, spec, m.Spec.FirstInput.Sequence, m.Spec.FirstInput.RequestID, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		source.Members = []SealedResumeWriter{{Worker: prior.Predecessor, Journal: memberCut, ReadySHA256: prior.ReadySHA256}}
		team.member = ManagedResumeMemberSpec{Request: worker, FirstInput: m.Spec.FirstInput}
		team.ready.RequestID, team.ready.PreviousOwner = worker.ID, m.Ready.Owner
		team.ready.Owner.InstanceID, team.ready.Owner.PID = strings.Repeat("9", 32), m.Ready.Owner.PID+1
		slot := binding.Conversations[2]
		newOwner := current.Owner
		newOwner.SessionID, newOwner.InstanceID, newOwner.PID = slot.NativeID, strings.Repeat("4", 32), current.Owner.PID+8
		start := supervisor.WorkerRequest{ID: "44444444-4444-4444-8444-eeeeeeeeeeee",
			Member: slot.Address, Action: supervisor.WorkerStart, WorkingDirectory: worker.WorkingDirectory,
			ConfigDigest: worker.ConfigDigest, Name: "fixture/implementer1", ManagedNewV1: worker.ManagedNewV1,
			HostToolSHA256: worker.HostToolSHA256, AddID: "44444444-4444-4444-8444-eeeeeeeeeeee", MemberIncarnation: slot.Incarnation}
		newRef, err := supervisor.MemberStageRef(current.Supervisor, start)
		if err != nil {
			t.Fatal(err)
		}
		first := sessionview.Receipt{RequestID: strings.Repeat("c", 32), Event: "input_received", Status: sessionview.Committed, Sequence: 2}
		newResume := start
		newResume.ID, newResume.PreviousRequestID, newResume.Action =
			"44444444-4444-4444-8444-ffffffffffff", start.ID, supervisor.WorkerResume
		newResume.Name, newResume.SessionID = "", newOwner.SessionID
		newResume.ManagedResume = supervisor.ManagedResumeProjection{
			Predecessor: supervisor.ManagedResumePredecessor{Host: current.Supervisor, Worker: newRef,
				EnvironmentDigest: strings.Repeat("6", 64)},
			Owner: newOwner, ReadySHA256: strings.Repeat("e", 64),
			Cut: "1:8:1:9:1:10:17:2048:" + strings.Repeat("d", 64) + ":2:" + first.RequestID,
		}
		newCut, err := managedCut(newResume.ManagedResume, spec, first.Sequence, first.RequestID, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		currentOwner := newOwner
		currentOwner.InstanceID, currentOwner.PID = strings.Repeat("5", 32), newOwner.PID+1
		team.extra = &resumeTeamPeer{peers: p, member: ManagedResumeMemberSpec{Request: newResume, FirstInput: first},
			ready: supervisor.WorkerReceipt{RequestID: newResume.ID, State: supervisor.WorkerReady, Owner: currentOwner, PreviousOwner: newOwner}}
		source.Members = append(source.Members, SealedResumeWriter{Worker: newResume.ManagedResume.Predecessor,
			Journal: newCut, ReadySHA256: newResume.ManagedResume.ReadySHA256})
		againRequest.Cohort = &ManagedResumeCohort{BindingSHA256: digestValue(binding), RosterSHA256: request.Cohort.RosterSHA256,
			Members: []ManagedResumeMemberSpec{team.member, team.extra.member}}
		memberReleases = 0
		c.ResumeTeam.Check = func(_ context.Context, next ManagedResumeSpec) error {
			if !reflect.DeepEqual(next, againRequest) {
				return ErrConflict
			}
			return nil
		}
		c.ResumeTeam.ReleaseStopped = func(_ context.Context, next ManagedResumeMemberSpec) error {
			if next != team.member && next != team.extra.member {
				return ErrConflict
			}
			memberReleases++
			return nil
		}
		c.ResumeTeam.VerifyReady = func(_ context.Context, ready ManagedResumeMemberCustody) error {
			if (ready.Spec != team.member || ready.Ready != team.ready) && (ready.Spec != team.extra.member || ready.Ready != team.extra.ready) {
				return ErrConflict
			}
			return nil
		}
	}
	archiveReads := 0
	c.ResumeArchive = func(_ context.Context, got ManagedResumeLink) (ManagedResumeArchive, error) {
		archiveReads++
		if fork && got == firstLink[0] {
			return firstArchive, nil
		}
		if got != link {
			return ManagedResumeArchive{}, ErrConflict
		}
		return source, nil
	}
	if _, found, err := c.InspectManagedResume(t.Context(), current, againRequest.OperationID, link); err != nil || found {
		t.Fatal("completed arm was not recognized before reservation", err)
	}
	badArm := *saved
	badArm.Request.OperationID = strings.Repeat("b", 64)
	source.Completed = &badArm
	if _, err := c.ResumeManaged(t.Context(), current, againRequest, func() error { return nil }); !errors.Is(err, ErrConflict) || len(p.calls) != 0 {
		t.Fatal("replacement escaped a conflicting completed arm", err)
	}
	source.Completed = saved
	p.spec, p.expectedPredecessor, p.previousOwner = replacement, &current.Running.InvocationRef, current.Owner
	p.host.RequestID, p.host.InvocationID, p.host.Digest = replacement.Descriptor.RequestID, strings.Repeat("3", 32), strings.Repeat("5", 64)
	p.supervisor.Descriptor, p.supervisor.InvocationID, p.supervisor.Digest = replacement.Descriptor, p.host.InvocationID, p.host.Digest
	p.owner.InstanceID = strings.Repeat("1", 32)
	p.worker, err = supervisor.LeadStageRef(p.supervisor, replacement.Worker)
	if err != nil {
		t.Fatal(err)
	}
	if len(archivePublication) > 0 {
		testFreshInstalledArchiveSupervisor(t, c, p, current, againRequest, archivePublication[0])
		return
	}
	p.workerResumeErr = errLost
	second := func() (LeadCustody, error) {
		return cold(c).ResumeManaged(t.Context(), current, againRequest, func() error {
			releases++
			return nil
		})
	}
	if _, err := second(); !errors.Is(err, errLost) || releases != 2 {
		t.Fatal("second Resume did not retain the lost launch", err, releases)
	}
	checkCalls(t, p, "host-prepare", "host-start", "observe", "worker-stage", "worker-resume")
	if _, err := open(cold(c)); !errors.Is(err, ErrHeld) {
		t.Fatal("partial publication escaped", err)
	}
	if stillArchived, err := c.ArchivedLead(t.Context(), original, source); err != nil || !reflect.DeepEqual(stillArchived, current) {
		t.Fatal("passive recovery lost the sealed predecessor", err)
	}
	p.workerResumeErr = nil
	if cohort {
		if _, err := second(); !errors.Is(err, errLost) || memberReleases != 1 {
			t.Fatal("second member Resume did not retain its issue", err, memberReleases)
		}
		checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	}
	if cohort {
		if _, err := second(); !errors.Is(err, errLost) || memberReleases != 2 {
			t.Fatal("new Add was not issued only on the next transfer", err, memberReleases)
		}
		checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
		if _, err := open(cold(c)); !errors.Is(err, ErrHeld) {
			t.Fatal("cohort visible before added member Ready", err)
		}
	}
	final, err := second()
	if err != nil || final.Owner != p.owner || final.Input != original.Input || releases != 2 {
		t.Fatal("second Resume did not passively publish the successor", err, releases)
	}
	checkCalls(t, p, "host-inspect", "observe", "worker-inspect")
	archiveReads = 0
	proof, err := c.ReadWriterContinuity(t.Context(), final, nil)
	wantReads := 1 + len(firstLink)
	if err != nil || archiveReads != wantReads || proof.Owner != final.Owner || proof.FirstOwner != original.Owner ||
		proof.FirstInput != original.Input || len(proof.Intervals) != 3 || proof.Incoming == nil || *proof.Incoming != nextCut ||
		!proof.Intervals[0].Contains(42, 0) || proof.Intervals[1].Contains(42, 0) ||
		!proof.Intervals[1].Contains(51, 0) || proof.Intervals[2].Contains(51, 51) {
		t.Fatal("wrong issuer intervals or archive lookup count", proof, archiveReads, err)
	}
	stale := source
	stale.Lead.Journal.End++
	source = stale
	if _, err := c.ReadWriterContinuity(t.Context(), final, nil); !errors.Is(err, ErrHeld) {
		t.Fatal("changed archived seal survived the exact cut join", err)
	}
	if fork {
		gotSequence, operation, err := final.Origin()
		if err != nil || gotSequence != 2 || operation != spec.InitialOperationID || !final.Spec.Worker.Fork.IsZero() ||
			final.Phase != ForkProved || final.Input != (sessionview.Receipt{}) || proof.FirstInput != (sessionview.Receipt{}) ||
			proof.ForkOrigin != (ForkWriterOrigin{Child: original.Owner.SessionID, Operation: operation, SeedSHA256: spec.Worker.ManagedNewV1}) {
			t.Fatal("replacement changed the inherited Fork origin", err)
		}
		return
	}

	source.Lead.Journal.End--
	// Publish a later Add against the current host. The frozen Resume prefix
	// still hashes at the old binding revision and cannot claim this writer.
	late := session.BackendConversation{Address: "implementer2", Incarnation: strings.Repeat("2", 64), State: "creating"}
	snapshot, err := c.Bindings.LoadSnajpagentBindingSnapshot(spec.Descriptor.Slug)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = c.Bindings.AppendSnajpagentMember(t.Context(), snapshot, late, c.Admit)
	if err != nil {
		t.Fatal(err)
	}
	binding = snapshot.Binding()
	creating, err := open(c)
	if err != nil || creating.Owner != final.Owner || len(creating.Members) != len(final.Members) {
		t.Fatal("proved Add suffix changed the restored cohort", err)
	}
	late.State, late.NativeID = "ready", strings.Repeat("2", 32)
	binding = snapshot.Binding()
	binding.Revision++
	binding.Conversations[len(binding.Conversations)-1] = late
	if _, err := c.Bindings.CompareAndSwapSnajpagent(t.Context(), snapshot, binding, c.Admit); err != nil {
		t.Fatal(err)
	}
	withAdd, err := open(c)
	if err != nil || len(withAdd.Members) != len(final.Members) || withAdd.Binding.Revision != final.Binding.Revision+2 {
		t.Fatal("Ready suffix changed the frozen transfer", err)
	}
	lateOwner := final.Owner
	lateOwner.SessionID, lateOwner.InstanceID, lateOwner.PID = late.NativeID, strings.Repeat("6", 32), lateOwner.PID+8
	ref := supervisor.WorkerRequestRef{Member: late.Address, MemberIncarnation: late.Incarnation,
		RequestID: "44444444-4444-4444-8444-dddddddddddd", AddID: "44444444-4444-4444-8444-dddddddddddd",
		Digest: strings.Repeat("c", 64)}
	writerReady := supervisor.WorkerReceipt{RequestID: ref.RequestID, State: supervisor.WorkerReady, Owner: lateOwner}
	input := sessionview.Receipt{RequestID: strings.Repeat("5", 32), Event: "input_received", Status: sessionview.Committed, Sequence: 2}
	memberProof, err := c.ReadMemberWriterContinuity(t.Context(), withAdd, nil, ref, writerReady, writerReady, ref, input,
		binding.Revision, func(supervisor.WorkerRequestRef, supervisor.WorkerReceipt) string { return "" }, nil)
	if err != nil || memberProof.Owner != lateOwner || memberProof.Incoming != nil || len(memberProof.Intervals) != 1 ||
		memberProof.Intervals[0].Supervisor != final.Supervisor || memberProof.Intervals[0].FromRevision != binding.Revision {
		t.Fatal("new Add inherited an older writer", memberProof, err)
	}
	writerReady.PreviousOwner = final.Owner
	if _, err := c.ReadMemberWriterContinuity(t.Context(), withAdd, nil, ref, writerReady, writerReady, ref, input,
		binding.Revision, func(supervisor.WorkerRequestRef, supervisor.WorkerReceipt) string { return "" }, nil); !errors.Is(err, ErrHeld) {
		t.Fatal("new Add used an invented predecessor", err)
	}

}

func TestContinueInstalledStartRequiresSharedController(t *testing.T) {
	for _, mode := range []string{"fixture", "split", "typed nil", "exact"} {
		t.Run(mode, func(t *testing.T) {
			c, spec, peers := fixture(t)
			c.RequireInstalledStartAdmission = true
			if mode != "fixture" {
				host, err := hostcontroller.New(filepath.Dir(filepath.Dir(spec.InstanceDirectory)),
					"/nix/store/"+strings.Repeat("a", 32)+"-fixture/bin/workspace-snajpagent-host")
				if err != nil {
					t.Fatal(err)
				}
				c.Host, c.Worker = host, host
				switch mode {
				case "split":
					other := *host
					c.Worker = &other
				case "typed nil":
					var missing *hostcontroller.Controller
					c.Host, c.Worker = missing, missing
				}
			}
			bound, err := c.bindInstalledStartAdmission(spec)
			if mode == "exact" {
				if err != nil || bound == c || bound.Host == c.Host || bound.Worker == c.Worker ||
					bound.Host.(*hostcontroller.Controller) != bound.Worker.(*hostcontroller.Controller) {
					t.Fatalf("ports did not share an attempt-local copy: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrHeld) || bound != nil {
				t.Fatalf("missing shared binding: %v", err)
			}
			if _, err := c.Continue(t.Context(), spec); !errors.Is(err, ErrHeld) {
				t.Fatalf("required binding was bypassed: %v", err)
			}
			if _, err := c.Inspect(spec); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied startup wrote a checkpoint: %v", err)
			}
			if _, err := c.Bindings.LoadRetained(spec.Descriptor.Slug); !errors.Is(err, agentbackend.ErrNotBound) {
				t.Fatalf("denied startup wrote a binding: %v", err)
			}
			checkCalls(t, peers)
		})
	}
}

func TestContinueIssuedCheckpointDenialIsInspectOnly(t *testing.T) {
	for _, phase := range []Phase{HostIssued, WorkerIssued} {
		t.Run(string(phase), func(t *testing.T) {
			c, spec, peers := fixture(t)
			admit := c.Admit
			denied := errors.New("fixture admission withdrawn after issue")
			c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
				progress, err := c.Inspect(spec)
				if err == nil && progress.Phase == phase {
					return denied
				}
				return admit(ctx, ref, id)
			}
			got, err := c.Continue(t.Context(), spec)
			if !errors.Is(err, denied) || got.Phase != phase || !reflect.DeepEqual(got.Binding, spec.reservation()) {
				t.Fatalf("post-checkpoint denial = %+v, %v", got, err)
			}
			retained, err := c.Inspect(spec)
			if err != nil || !reflect.DeepEqual(retained, got) {
				t.Fatalf("issued checkpoint was not retained: %+v, %v", retained, err)
			}

			c.Admit = admit
			if phase == HostIssued {
				checkCalls(t, peers, "host-prepare")
				peers.host.Outcome = hostcontroller.Unknown
			} else {
				checkCalls(t, peers, "host-prepare", "host-start", "observe", "worker-stage")
				peers.workerOutcome = supervisor.WorkerMissing
			}
			defer observeCustodyFiles(t, c, spec)()
			reopened, err := cold(c).Continue(t.Context(), spec)
			if !errors.Is(err, ErrHeld) || !reflect.DeepEqual(reopened, retained) {
				t.Fatalf("inspection changed the issued attempt: %+v, %v", reopened, err)
			}
			if phase == HostIssued {
				checkCalls(t, peers, "host-inspect")
			} else {
				checkCalls(t, peers, "host-inspect", "observe", "worker-inspect")
			}
		})
	}
}

func TestContinueRechecksAfterObservedProgress(t *testing.T) {
	for _, tc := range []struct {
		operation string
		phase     Phase
		calls     []string
	}{
		{"host-start", HostIssued, []string{"host-prepare", "host-start"}},
		{"observe", HostRunning, []string{"host-prepare", "host-start", "observe"}},
		{"worker-start", WorkerIssued, []string{"host-prepare", "host-start", "observe", "worker-stage", "worker-start"}},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			c, spec, peers := fixture(t)
			admit := c.Admit
			denied := errors.New("fixture admission withdrawn while waiting for " + tc.operation)
			c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
				if count := len(peers.calls); count > 0 && peers.calls[count-1] == tc.operation {
					return denied
				}
				return admit(ctx, ref, id)
			}
			got, err := c.Continue(t.Context(), spec)
			if !errors.Is(err, denied) || got.Phase != tc.phase || !reflect.DeepEqual(got.Binding, spec.reservation()) {
				t.Fatalf("withdrawn observation advanced = %+v, %v", got, err)
			}
			checkCalls(t, peers, tc.calls...)
			// A later admitted continuation can use exact passive evidence.
			c.Admit = admit
			if got, err := cold(c).Continue(t.Context(), spec); err != nil || got.Phase != LeadProved {
				t.Fatalf("exact admitted continuation = %+v, %v", got, err)
			}
			if tc.phase == WorkerIssued {
				checkCalls(t, peers, "host-inspect", "observe", "worker-inspect")
			} else {
				checkCalls(t, peers, "host-inspect", "observe", "worker-stage", "worker-start")
			}
		})
	}
}
