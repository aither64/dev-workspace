//go:build linux

package web

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestSnajpagentWholeForkRetriesOnlyBeforeIssue(t *testing.T) {
	for _, phase := range []sessionlaunch.Phase{"", sessionlaunch.HostIssued, sessionlaunch.HostRunning, sessionlaunch.HostReady} {
		name := string(phase)
		if name == "" {
			name = "solo"
		}
		t.Run(name, func(t *testing.T) { testSnajpagentWholeForkRetry(t, phase) })
	}
}

func testSnajpagentWholeForkRetry(t *testing.T, hostPhase sessionlaunch.Phase) {
	t.Helper()
	full := hostPhase != ""
	f := newPairedNewFixtureWithProviderMode(t, 2, false, full)
	s := f.server
	if full {
		s.config.SnajpagentNew.OpenSubscriptionEnrollment = func(context.Context) (*SnajpagentEnrollmentPin, error) {
			return &SnajpagentEnrollmentPin{
				Directory: sessionview.ManagedAuthDirectory{Device: 1, Inode: 1},
				Sample:    func(context.Context) (EnrollmentState, error) { return EnrollmentValid, nil },
				Recheck:   context.Context.Err,
				Close:     func() error { return nil },
			}, nil
		}
	}
	allowed := true
	permissionChecks := 0
	s.config.SnajpagentNew.CheckForkTransfer = func(ctx context.Context) error {
		permissionChecks++
		if !allowed {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	receipt := wholeForkReceiptFixture(t, full)
	receipt.WorkspaceName, receipt.Workspace = f.receipt.WorkspaceName, f.receipt.Workspace
	receipt.Request.HostProvider = f.receipt.Request.HostProvider
	receipt.Request.Model, receipt.Request.Effort = f.receipt.Request.Model, f.receipt.Request.Effort
	receipt.Snajpagent.ConfigDigest = f.receipt.Snajpagent.ConfigDigest
	receipt.Snajpagent.NativeTeamFallback = f.receipt.Snajpagent.NativeTeamFallback
	receipt.Request.WholeFork.DestinationApp = s.config.PackageRoot
	epoch, err := session.CompletedRemovalHistory(receipt.Workspace, receipt.Request.Slug, s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	receipt.DeletionHistorySHA256 = epoch
	if err := s.publishSnajpagentCreationReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	_, original, err := s.readSnajpagentCreationReceipt(receipt.Request.Slug)
	if err != nil {
		t.Fatal(err)
	}
	source, err := session.LockRuntimeExclusiveContext(t.Context(), s.config.AuthorityDir, receipt.Request.WholeFork.SourceSlug)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	lostReply := errors.New("fixture lost worker issue reply")
	peer := &wholeForkRetryPeer{snajpagentCompositionPeer: newSnajpagentCompositionPeer(), replyError: lostReply}
	runtime := f.runtime
	runtime.managedPolicy = func(ctx context.Context, got snajpagentCreationReceipt) error {
		if !got.sameRequest(receipt) {
			return sessionlaunch.ErrConflict
		}
		return ctx.Err()
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	dotdir := filepath.Join(spec.InstanceDirectory, "members", "lead", "dotdir")
	if err := os.MkdirAll(spec.Worker.WorkingDirectory, 0700); err != nil {
		t.Fatal(err)
	}

	sourceChecks := 0
	run := func(ctx context.Context, recheck func() error) (sessionlaunch.Progress, error) {
		provision := &snajpagentProvisionGrant{}
		runtime.provision = provision
		withLocks := func(ctx context.Context, transition *os.File, got snajpagentCreationReceipt,
			operation func(*session.RuntimeLock, *session.RuntimeLock) error,
		) error {
			return s.withSnajpagentWholeForkLaunchLocks(ctx, transition, got, runtime, operation,
				func(creation, source, destination *session.RuntimeLock) error {
					defer source.Close()
					sourceChecks++
					if err := recheck(); err != nil {
						return err
					}
					provision.server, provision.receiptSHA = s, planDigest(string(original))
					return operation(creation, destination)
				})
		}
		return s.withSnajpagentCreationControllerLocksUsing(ctx, receipt, spec, peer, peer, withLocks,
			func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
				return s.runSnajpagentWholeForkLocked(ctx, controller, receipt, spec, runtime, dotdir,
					snajpagentTrackingLocks{}, locks.receiptSHA256, locks.transition)
			})
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := run(ctx, func() error { cancel(); return ctx.Err() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted source reacquisition = %v", err)
	}
	if _, err := os.Stat(spec.InstanceDirectory); !errors.Is(err, os.ErrNotExist) || peer.started != 0 {
		t.Fatalf("interrupted retry provisioned its destination: %v", err)
	}
	if _, err := run(t.Context(), func() error { return sessionlaunch.ErrHeld }); !errors.Is(err, sessionlaunch.ErrHeld) ||
		len(peer.operations) != 0 {
		t.Fatalf("changed source reached the worker: %v, %v", peer.operations, err)
	}
	allowed = false
	if _, err := run(t.Context(), func() error {
		t.Fatal("withdrawn permission reopened the source")
		return nil
	}); !errors.Is(err, sessionlaunch.ErrHeld) || peer.started != 0 {
		t.Fatalf("withdrawn permission reached the host: %d, %v", peer.started, err)
	}
	allowed = true
	if full {
		// The installed controller test puts the timeout at final source
		// proof. This fixture leaves the same Accepted state and staged ref
		// while exercising the actual Web retry and lock path.
		peer.prepareError = context.DeadlineExceeded
		progress, err := run(t.Context(), func() error { return nil })
		if !errors.Is(err, context.DeadlineExceeded) || progress.Phase != sessionlaunch.Accepted ||
			progress.Binding.CreationReceiptID != receipt.ReceiptID || peer.started != 0 || peer.staged == (hostcontroller.RequestRef{}) {
			t.Fatalf("pre-dispatch timeout: phase %s, starts %d, err %v", progress.Phase, peer.started, err)
		}
		if _, err := run(t.Context(), func() error { return sessionlaunch.ErrConflict }); !errors.Is(err, sessionlaunch.ErrConflict) ||
			peer.prepared != 1 || peer.started != 0 {
			t.Fatalf("drift reached the saved stage: prepared %d, starts %d, err %v", peer.prepared, peer.started, err)
		}
		peer.prepareError = nil
		peer.interruptPhase = hostPhase
		progress, err = run(t.Context(), func() error { return nil })
		if !errors.Is(err, lostReply) || progress.Phase != hostPhase || peer.prepared != 2 || peer.started != 1 ||
			len(peer.operations) != 0 {
			t.Fatalf("original Full issuance: phase %s, prepared %d, starts %d, err %v", progress.Phase, peer.prepared, peer.started, err)
		}
		allowed = false
		peer.interruptPhase = ""
		observed, staged := peer.observedHosts, peer.stagedWorkers
		for _, outcome := range []string{"absent", "crossed", "running"} {
			peer.inspectOutcome = outcome
			before := len(peer.inspections)
			progress, err = run(t.Context(), func() error {
				t.Fatal("possibly issued host reopened its source")
				return nil
			})
			if !errors.Is(err, sessionlaunch.ErrHeld) || (outcome == "crossed" && !errors.Is(err, sessionlaunch.ErrConflict)) ||
				progress.Phase != hostPhase || peer.prepared != 2 || peer.started != 1 || len(peer.operations) != 0 ||
				peer.observedHosts != observed || peer.stagedWorkers != staged ||
				len(peer.inspections) != before+1 || peer.inspections[before] != peer.staged {
				t.Fatalf("%s host retry escaped passive inspection: phase %s, inspections %d, err %v", outcome, progress.Phase, len(peer.inspections), err)
			}
		}
		if _, current, err := s.readSnajpagentCreationReceipt(receipt.Request.Slug); err != nil ||
			!bytes.Equal(original, current) || sourceChecks != 5 || permissionChecks != 6 {
			t.Fatalf("Full retry changed receipt or checks: source %d, permission %d, %v", sourceChecks, permissionChecks, err)
		}
		return
	}
	if _, err := run(t.Context(), func() error { return nil }); !errors.Is(err, lostReply) || peer.started != 1 ||
		!reflect.DeepEqual(peer.operations, []supervisor.WorkerOperation{supervisor.WorkerWireStart}) {
		t.Fatalf("exact retry did not issue once: host starts %d, worker operations %v, %v", peer.started, peer.operations, err)
	}
	allowed = false
	if progress, err := run(t.Context(), func() error {
		t.Fatal("possibly issued retry tried to reopen the source")
		return nil
	}); !errors.Is(err, lostReply) || progress.Phase != sessionlaunch.WorkerIssued || peer.started != 1 ||
		!reflect.DeepEqual(peer.operations, []supervisor.WorkerOperation{supervisor.WorkerWireStart, supervisor.WorkerWireInspect}) {
		t.Fatalf("possibly issued retry did not inspect the original: %+v, %v, %v", progress, peer.operations, err)
	}
	if _, current, err := s.readSnajpagentCreationReceipt(receipt.Request.Slug); err != nil ||
		!bytes.Equal(original, current) || sourceChecks != 3 || permissionChecks != 4 {
		t.Fatalf("retry changed the saved receipt or check counts: source %d, permission %d, %v", sourceChecks, permissionChecks, err)
	}
}

func TestSnajpagentWholeForkReleasesUnusedSourceLock(t *testing.T) {
	for _, test := range []struct {
		name        string
		refuse      bool
		needsSource bool
		previous    bool
		wantProbes  int
		wantErr     error
	}{
		{name: "destination admission refused", refuse: true, wantProbes: 1, wantErr: sessionlaunch.ErrHeld},
		{name: "destination already advanced", wantProbes: 2},
		{name: "transfer to source", needsSource: true, wantProbes: 2},
		{name: "previous primary recapture", needsSource: true, previous: true, wantProbes: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newPairedNewFixture(t, 2)
			s := f.server
			s.config.SnajpagentNew.CheckForkTransfer = func(ctx context.Context) error { return ctx.Err() }
			receipt := f.receipt
			const sourceSlug = "2026-12-19-original-source"
			receipt.Request.WholeFork = &snajpagentWholeForkRequest{SourceSlug: sourceSlug, DestinationApp: s.config.PackageRoot}
			intakeHeld := false
			if test.previous {
				f.runtime.installedWeb = true
				s.config.SnajpagentNew.PairedWriter = &SnajpagentPairedWriter{
					PackageRoot: "/fresh",
					Fresh: func(context.Context) (func(), error) {
						t.Fatal("Fork tried to acquire fresh New intake")
						return nil, sessionlaunch.ErrHeld
					},
				}
				previous := &SnajpagentPairedWriter{
					PackageRoot:    "/previous",
					Check:          context.Context.Err,
					CheckWholeFork: context.Context.Err,
					Fresh: func(context.Context) (func(), error) {
						intakeHeld = true
						return func() { intakeHeld = false }, nil
					},
				}
				s.config.SnajpagentNew.PreviousPrimaryWriter = previous
				receipt.Request.WholeFork.DestinationApp = previous.PackageRoot
			}
			initial, err := session.LockRuntimeExclusive(s.config.AuthorityDir, sourceSlug)
			if err != nil {
				t.Fatal(err)
			}
			if err := initial.Close(); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			probes := 0
			check := s.config.SnajpagentNew.CheckAuthority
			s.config.SnajpagentNew.CheckAuthority = func(ctx context.Context) error {
				if test.refuse && probes != 0 {
					return sessionlaunch.ErrHeld
				}
				return check(ctx)
			}
			transferred := false
			err = s.withSnajpagentWholeForkLaunchLocks(ctx, transition, receipt, f.runtime,
				func(*session.RuntimeLock, *session.RuntimeLock) error {
					probes++
					if probes == 1 || test.needsSource {
						return errSnajpagentWholeForkSourceRequired
					}
					return nil
				},
				func(_, source, _ *session.RuntimeLock) error {
					defer source.Close()
					transferred = true
					if test.previous && !intakeHeld {
						t.Fatal("recapture failed to retain the previous primary intake")
					}
					if lock, err := session.LockRuntimeExclusive(s.config.AuthorityDir, sourceSlug); err == nil {
						lock.Close()
						t.Fatal("source lock released before ownership transfer")
					}
					return nil
				})
			if !errors.Is(err, test.wantErr) || probes != test.wantProbes || transferred != test.needsSource {
				t.Fatalf("unexpected lock path: probes %d, transfer %t, %v", probes, transferred, err)
			}
			if intakeHeld {
				t.Fatal("recapture kept the intake after returning")
			}
			exclusive, err := session.LockRuntimeExclusive(s.config.AuthorityDir, sourceSlug)
			if err != nil {
				t.Fatalf("source lock unavailable immediately after return: %v", err)
			}
			if err := exclusive.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type wholeForkRetryPeer struct {
	*snajpagentCompositionPeer
	operations     []supervisor.WorkerOperation
	replyError     error
	prepareError   error
	interruptPhase sessionlaunch.Phase
	inspectOutcome string
	staged         hostcontroller.RequestRef
	inspections    []hostcontroller.RequestRef
	observedHosts  int
	stagedWorkers  int
}

func (p *wholeForkRetryPeer) Prepare(d supervisor.Descriptor, root string) (hostcontroller.RequestRef, error) {
	ref, err := p.snajpagentCompositionPeer.Prepare(d, root)
	if err != nil {
		return ref, err
	}
	if p.staged != (hostcontroller.RequestRef{}) && p.staged != ref {
		return ref, sessionlaunch.ErrConflict
	}
	p.staged = ref
	return ref, p.prepareError
}

func (p *wholeForkRetryPeer) Start(ctx context.Context, d supervisor.Descriptor, ref hostcontroller.RequestRef, previous *hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	reply, err := p.snajpagentCompositionPeer.Start(ctx, d, ref, previous)
	if p.interruptPhase == sessionlaunch.HostIssued {
		return hostcontroller.HostObservation{}, p.replyError
	}
	return reply, err
}

func (p *wholeForkRetryPeer) Inspect(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	p.inspections = append(p.inspections, ref)
	reply, err := p.snajpagentCompositionPeer.Inspect(ctx, ref)
	switch p.inspectOutcome {
	case "absent":
		reply.Outcome = hostcontroller.Unknown
	case "crossed":
		reply.RequestRef.Digest = "crossed"
	}
	return reply, err
}

func (p *wholeForkRetryPeer) ObserveReady(ctx context.Context, d supervisor.Descriptor, host hostcontroller.HostObservation, path string, uid uint32) (supervisor.Observation, error) {
	p.observedHosts++
	if p.interruptPhase == sessionlaunch.HostRunning {
		return supervisor.Observation{}, p.replyError
	}
	return p.snajpagentCompositionPeer.ObserveReady(ctx, d, host, path, uid)
}

func (p *wholeForkRetryPeer) StageWorker(host supervisor.Observation, req supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error) {
	p.stagedWorkers++
	if p.interruptPhase == sessionlaunch.HostReady {
		return supervisor.WorkerRequestRef{}, p.replyError
	}
	return p.snajpagentCompositionPeer.StageWorker(host, req)
}

func (p *wholeForkRetryPeer) ExchangeWorker(_ context.Context, _ hostcontroller.HostObservation,
	_ supervisor.Observation, _ uint32, op supervisor.WorkerOperation, _ supervisor.WorkerRequestRef,
) (supervisor.WorkerWireReply, error) {
	p.operations = append(p.operations, op)
	return supervisor.WorkerWireReply{}, p.replyError
}
