//go:build linux

package sessionlaunch

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type firstUpdatePublicationPeer struct {
	updateResumePeer
	scenario string
	cancel   context.CancelFunc
	deadline time.Time
	started  bool
}

func (p *firstUpdatePublicationPeer) StartUpdate(ctx context.Context, d supervisor.Descriptor, ref hostcontroller.RequestRef,
	prior hostcontroller.InvocationRef,
) (hostcontroller.HostObservation, error) {
	p.deadline, _ = ctx.Deadline()
	running, err := p.updateResumePeer.StartUpdate(ctx, d, ref, prior)
	p.started = true
	if p.scenario == "running" {
		return running, err
	}
	return startingReply(p.peers, true), err
}

func (p *firstUpdatePublicationPeer) ObserveReady(ctx context.Context, d supervisor.Descriptor, host hostcontroller.HostObservation,
	path string, uid uint32,
) (supervisor.Observation, error) {
	_, _ = p.peers.ObserveReady(ctx, d, host, path, uid)
	return supervisor.Observation{}, os.ErrNotExist
}

func (p updateResumePeer) ObserveUpdateReady(ctx context.Context, d supervisor.Descriptor, host hostcontroller.HostObservation, path string, uid uint32) (supervisor.Observation, error) {
	return p.peers.ObserveNewReady(ctx, d, host, path, uid)
}

func (p *firstUpdatePublicationPeer) ObserveUpdateReady(ctx context.Context, d supervisor.Descriptor, host hostcontroller.HostObservation,
	path string, uid uint32,
) (supervisor.Observation, error) {
	if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(p.deadline) {
		p.t.Fatal("observation did not share the update start deadline")
	}
	got, err := p.updateResumePeer.ObserveUpdateReady(ctx, d, host, path, uid)
	switch p.scenario {
	case "wrong_peer":
		got.PID++
	case "timeout", "reentry":
		return supervisor.Observation{}, context.DeadlineExceeded
	case "cancel":
		p.cancel()
		return supervisor.Observation{}, ctx.Err()
	}
	return got, err
}

func TestFreshInstalledUpdateObservesInitialSupervisorOnce(t *testing.T) {
	for _, scenario := range []string{"starting", "running", "wrong_peer", "timeout", "cancel", "reentry", "uninstalled"} {
		t.Run(scenario, func(t *testing.T) {
			testManagedResumeChain(t, managedResumeChain{update: true, publication: scenario})
		})
	}
}

func testFreshInstalledUpdateSupervisor(t *testing.T, c *Controller, peer *peers, prior LeadCustody,
	request ManagedResumeSpec, scenario string,
) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	record, err := c.loadOriginalForCustody(prior)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := heldUpdateRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	source, err := c.resumeSource(ctx, record, prior.Binding, prior, nil, nil, request.Update, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.checkpoint(record, func(next *continuation) {
		next.Schema = staged.continuationSchema()
		next.Resume = &ManagedResumeRecord{Request: staged, Phase: Accepted}
	}); err != nil {
		t.Fatal(err)
	}
	// The production caller has already bound the installed controller
	// at this boundary. Script its transport while using the real checkpoints.
	c.RequireInstalledStartAdmission = scenario != "uninstalled"
	publication := &firstUpdatePublicationPeer{updateResumePeer: c.Host.(updateResumePeer), scenario: scenario, cancel: cancel}
	c.Host = publication

	admit := c.Admit
	if scenario == "running" {
		// A reply can consume the entire start budget. Neither checkpoint
		// may inherit that deadline after a successful host operation.
		c.Admit = func(check context.Context, ref agentbackend.SessionRef, id string) error {
			if publication.started && check != ctx {
				t.Fatal("checkpoint admission inherited the host start deadline")
			}
			return admit(check, ref, id)
		}
	}

	running, ready, err := c.continueManagedResumeHost(ctx, record, prior, source)
	c.Admit = admit
	calls := []string{"host-prepare", "host-start-update"}
	if scenario != "running" {
		calls = append(calls, "host-inspect")
	}
	switch scenario {
	case "starting", "running":
		if err != nil || record.Resume.Phase != HostReady {
			t.Fatalf("first observation held at %s: %v", record.Resume.Phase, err)
		}
		releases := 0
		owner, err := c.continueManagedResumeWorker(ctx, record, prior, running, ready, func() error {
			if record.Resume.Phase != WorkerIssued {
				t.Fatalf("released stopped pin at %s", record.Resume.Phase)
			}
			releases++
			return nil
		})
		if err != nil || owner != peer.owner || record.Resume.Phase != LeadProved || releases != 1 {
			t.Fatalf("exact successor at %s with %d releases: %v", record.Resume.Phase, releases, err)
		}
		checkCalls(t, peer, append(calls, "observe-new", "worker-stage", "worker-resume")...)
	default:
		if !errors.Is(err, ErrHeld) || record.Resume.Phase != HostRunning || record.Resume.Worker != nil {
			t.Fatalf("unproved supervisor advanced to %s: %v", record.Resume.Phase, err)
		}
		observer := "observe-new"
		if scenario == "uninstalled" {
			observer = "observe"
		}
		checkCalls(t, peer, append(calls, observer)...)
		if scenario == "reentry" {
			_, _, err := c.continueManagedResumeHost(ctx, record, prior, source)
			if !errors.Is(err, ErrHeld) || record.Resume.Phase != HostRunning || record.Resume.Worker != nil {
				t.Fatalf("re-entry advanced to %s: %v", record.Resume.Phase, err)
			}
			checkCalls(t, peer, "host-inspect", "observe")
		}
	}
}
