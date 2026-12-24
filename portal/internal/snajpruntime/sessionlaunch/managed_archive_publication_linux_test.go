//go:build linux

package sessionlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type firstArchivePublicationPeer struct {
	*peers
	observer *hostcontroller.Controller
	scenario string
	cancel   context.CancelFunc
}

func (p firstArchivePublicationPeer) ObserveReady(ctx context.Context, d supervisor.Descriptor,
	host hostcontroller.HostObservation, path string, uid uint32,
) (supervisor.Observation, error) {
	_, _ = p.peers.ObserveReady(ctx, d, host, path, uid)
	return p.observer.ObserveReady(ctx, d, host, path, uint32(os.Geteuid()))
}

func (p firstArchivePublicationPeer) ObserveNewReady(ctx context.Context, d supervisor.Descriptor,
	host hostcontroller.HostObservation, path string, uid uint32,
) (supervisor.Observation, error) {
	_, _ = p.peers.ObserveNewReady(ctx, d, host, path, uid)
	observe := func() (supervisor.Observation, error) {
		return p.observer.ObserveNewReady(ctx, d, host, path, uint32(os.Geteuid()))
	}
	switch p.scenario {
	case "cancel":
		stop := time.AfterFunc(20*time.Millisecond, p.cancel)
		defer stop.Stop()
		return observe()
	case "timeout", "reentry":
		return observe()
	}

	// Leave control.sock absent during the first observation. The legacy
	// observer returns at that point. The first observer waits for publication.
	type result struct {
		ready supervisor.Observation
		err   error
	}
	done := make(chan result, 1)
	go func() {
		ready, err := observe()
		done <- result{ready, err}
	}()
	time.Sleep(50 * time.Millisecond)
	select {
	case early := <-done:
		p.t.Fatalf("the first observer returned before socket publication: %v", early.err)
	default:
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		p.t.Fatal(err)
	}
	defer dir.Close()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{
		Name: fmt.Sprintf("/proc/self/fd/%d/.control.sock", dir.Fd()), Net: "unix",
	})
	if err != nil {
		p.t.Fatal(err)
	}
	defer listener.Close()
	published := listener.Addr().String()
	if err := os.Chmod(published, 0600); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Rename(published, path); err != nil {
		p.t.Fatal(err)
	}
	if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		p.t.Fatal(err)
	}
	conn, err := listener.AcceptUnix()
	if err != nil {
		p.t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		p.t.Fatal(err)
	}
	const request = "{\"version\":1,\"operation\":\"observe\"}\n"
	var wire [len(request)]byte
	n, err := io.ReadFull(conn, wire[:])
	if p.scenario == "wrong_peer" {
		if n != 0 || !errors.Is(err, io.EOF) {
			p.t.Fatalf("crossed peer received an Observe request: %d bytes, %v", n, err)
		}
	} else if err != nil || string(wire[:]) != request {
		p.t.Fatal("the authenticated socket did not receive exactly one Observe request")
	} else if err := json.NewEncoder(conn).Encode(p.supervisor); err != nil {
		p.t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil && p.scenario != "wrong_peer" {
		p.t.Fatal(err)
	}
	got := <-done
	return got.ready, got.err
}

func TestFreshInstalledArchiveObservesInitialSupervisorOnce(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("supervisor protocol requires a non-root workspace UID")
	}
	for _, scenario := range []string{"running", "starting", "wrong_peer", "timeout", "cancel", "reentry", "uninstalled"} {
		t.Run(scenario, func(t *testing.T) {
			testManagedResume(t, false, false, false, scenario)
		})
	}
}

func testFreshInstalledArchiveSupervisor(t *testing.T, c *Controller, peer *peers, prior LeadCustody,
	request ManagedResumeSpec, scenario string,
) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	record, err := c.loadOriginalForCustody(prior)
	if err != nil {
		t.Fatal(err)
	}
	if request.Archive == nil || request.continuationSchema() != 4 {
		t.Fatal("expected the linked Archive request")
	}
	source, err := c.resumeSource(ctx, record, prior.Binding, prior, request.Archive, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkResumeRequest(request, record.Spec, prior, source); err != nil {
		t.Fatal(err)
	}
	if err := c.checkpoint(record, func(next *continuation) {
		next.Schema = request.continuationSchema()
		next.Resume = &ManagedResumeRecord{Request: request, Phase: Accepted}
	}); err != nil {
		t.Fatal(err)
	}
	bindArchivePublicationSocket(t, peer, scenario == "wrong_peer")
	observer, err := hostcontroller.New(filepath.Dir(filepath.Dir(request.Spec.InstanceDirectory)),
		"/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture/bin/workspace-snajpagent-host")
	if err != nil {
		t.Fatal(err)
	}
	c.RequireInstalledStartAdmission = scenario != "uninstalled"
	c.Host = firstArchivePublicationPeer{peers: peer, observer: observer, scenario: scenario, cancel: cancel}
	calls := []string{"host-prepare", "host-start"}
	if scenario == "starting" {
		starting := startingReply(peer, true)
		peer.hostStart = &starting
		calls = append(calls, "host-inspect")
	}

	running, ready, err := c.continueManagedResumeHost(ctx, record, prior, source)
	if scenario == "running" || scenario == "starting" {
		if err != nil || record.Resume.Phase != HostReady || ready != peer.supervisor {
			t.Fatalf("delayed valid socket held at %s: %v", record.Resume.Phase, err)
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
		return
	}
	if !errors.Is(err, ErrHeld) || record.Resume.Phase != HostRunning || record.Resume.Worker != nil {
		t.Fatalf("unproved supervisor advanced to %s: %v", record.Resume.Phase, err)
	}
	observe := "observe-new"
	if scenario == "uninstalled" {
		observe = "observe"
	}
	checkCalls(t, peer, append(calls, observe)...)
	if scenario == "reentry" {
		saved, err := c.loadOriginalForCustody(prior)
		if err != nil || saved.Resume == nil || !reflect.DeepEqual(saved.Resume, record.Resume) {
			t.Fatalf("exact HostRunning checkpoint was not saved: %v", err)
		}
		_, _, err = c.continueManagedResumeHost(ctx, saved, prior, source)
		if !errors.Is(err, ErrHeld) || saved.Resume.Phase != HostRunning || saved.Resume.Worker != nil {
			t.Fatalf("re-entry advanced to %s: %v", saved.Resume.Phase, err)
		}
		checkCalls(t, peer, "host-inspect", "observe")
	}
}

func bindArchivePublicationSocket(t *testing.T, peer *peers, wrongPeer bool) {
	t.Helper()
	if err := os.MkdirAll(peer.spec.InstanceDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(peer.spec.Descriptor)
	if err != nil {
		t.Fatal(err)
	}
	peer.host.Digest = fmt.Sprintf("%x", sha256.Sum256(append(data, '\n')))
	peer.host.MainPID = os.Getpid()
	if wrongPeer {
		peer.host.MainPID++
	}
	peer.supervisor.Digest, peer.supervisor.PID = peer.host.Digest, peer.host.MainPID
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	_, fields, ok := strings.Cut(string(stat), ") ")
	if !ok {
		t.Fatal("invalid fixture process stat")
	}
	peer.supervisor.PIDStart = strings.Fields(fields)[19]
	peer.worker, err = supervisor.LeadStageRef(peer.supervisor, peer.spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
}
