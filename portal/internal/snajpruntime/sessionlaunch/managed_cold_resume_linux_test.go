package sessionlaunch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type coldResumePeer struct {
	*peers
	expected    hostcontroller.ColdObservation
	checkIssued func()
}

func (p coldResumePeer) StartCold(_ context.Context, descriptor supervisor.Descriptor, ref hostcontroller.RequestRef,
	cold hostcontroller.ColdObservation,
) (hostcontroller.HostObservation, error) {
	p.t.Helper()
	p.calls = append(p.calls, "host-start-cold")
	if cold != p.expected || descriptor != p.spec.Descriptor || ref != p.host.RequestRef {
		p.t.Fatal("cold start escaped the exact predecessor or successor")
	}
	p.checkIssued()
	if p.hostStart != nil {
		return *p.hostStart, p.hostStartErr
	}
	return p.host, p.hostStartErr
}

func TestManagedColdResumeReconcilesAndLinksAcrossBoots(t *testing.T) {
	t.Run("New", func(t *testing.T) { testManagedColdResumeChain(t, false) })
	t.Run("Fork", func(t *testing.T) { testManagedColdResumeChain(t, true) })
}

func testManagedColdResumeChain(t *testing.T, fork bool) {
	ctx := t.Context()
	c, originalSpec, peer := fixture(t)
	var err error
	originalSpec.Worker.ManagedNewV1 = strings.Repeat("7", 64)
	originalSpec.Worker.AllowPrimarySelection = !fork
	if fork {
		seed := ownerlaunch.ForkRoleSeed{Address: "lead", Child: peer.owner.SessionID, Source: strings.Repeat("d", 32),
			Watermark: ownerlaunch.ForkWatermark{Sequence: 4, End: 800, SHA256: strings.Repeat("6", 64)},
			Operation: originalSpec.InitialOperationID, Rows: []ownerlaunch.ForkRoleRow{{Role: "user", Text: "inherited fixture"}}}
		originalSpec.Worker.ForkRole, err = seed.Ref()
		if err != nil {
			t.Fatal(err)
		}
		originalSpec.Worker.ManagedNewV1 = originalSpec.Worker.ForkRole.SHA256
	}
	peer.spec = originalSpec
	peer.worker, err = supervisor.LeadStageRef(peer.supervisor, originalSpec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Continue(ctx, originalSpec); err != nil {
		t.Fatal(err)
	}
	var created Progress
	if fork {
		created, err = c.PublishForkReady(ctx, originalSpec, func(_ context.Context, ref ForkRef) error {
			if ref.ForkRole != originalSpec.Worker.ForkRole {
				t.Fatal("wrong original Fork role")
			}
			return nil
		})
	} else {
		created, err = c.PublishReady(ctx, originalSpec, func(context.Context, InitialInputRef) (sessionview.Receipt, error) {
			return sessionview.Receipt{RequestID: originalSpec.InitialOperationID, Sequence: 1,
				Status: sessionview.Committed, Event: "input_received"}, nil
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	original, err := c.OpenOriginalLead(ctx, originalSpec.creationRef(), created.Binding, permitCustodyRead)
	if err != nil {
		t.Fatal(err)
	}
	originSequence, originOperation, err := original.Origin()
	if err != nil {
		t.Fatal(err)
	}
	peer.calls = nil
	sources := map[ManagedColdResumeLink]ManagedColdResumeSource{}
	archives := map[ManagedResumeLink]ManagedResumeArchive{}
	sourceReads := 0
	c.ResumeCold = func(_ context.Context, link ManagedColdResumeLink) (ManagedColdResumeSource, error) {
		sourceReads++
		source, ok := sources[link]
		if !ok {
			return ManagedColdResumeSource{}, ErrHeld
		}
		return source, nil
	}
	c.ResumeArchive = func(_ context.Context, link ManagedResumeLink) (ManagedResumeArchive, error) {
		source, ok := archives[link]
		if !ok {
			return ManagedResumeArchive{}, ErrHeld
		}
		return source, nil
	}
	prior := original
	for transfer := 1; transfer <= 3; transfer++ {
		arm, err := c.CompletedResume(ctx, prior)
		if err != nil {
			t.Fatal(err)
		}
		cut := fmt.Sprintf("1:2:1:3:1:4:%d:%d:%s:%d:%s", 40+transfer, 8192+transfer,
			strings.Repeat("a", 64), originSequence, originOperation)
		boot := prior.Running.BootID
		if transfer != 2 {
			boot = fmt.Sprintf("11111111-2222-4333-8444-%012d", transfer)
		}
		request := ManagedResumeSpec{OperationID: fmt.Sprintf("%064x", transfer), Spec: prior.Spec}
		d := &request.Spec.Descriptor
		d.RequestID = fmt.Sprintf("22222222-2222-4222-8222-%012d", transfer)
		d.ReplacesRequestID = prior.Spec.Descriptor.RequestID
		request.Spec.PackageRoot = filepath.Join(prior.Spec.InstanceDirectory, "requests", d.RequestID, "package-root")
		w := &request.Spec.Worker
		w.ID = fmt.Sprintf("33333333-3333-4333-8333-%012d", transfer)
		w.PreviousRequestID, w.SessionID, w.Action, w.Name = prior.Worker.RequestID, prior.Owner.SessionID, supervisor.WorkerResume, ""
		w.ForkRole = ownerlaunch.ForkRoleRef{}
		w.ManagedResume = supervisor.ManagedResumeProjection{
			Predecessor: supervisor.ManagedResumePredecessor{Host: prior.Supervisor, Worker: prior.Worker,
				EnvironmentDigest: strings.Repeat("6", 64)},
			Owner: prior.Owner, ReadySHA256: digestValue(prior), Cut: cut,
		}
		sealed, err := managedCut(w.ManagedResume, originalSpec, originSequence, originOperation, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		proof := ManagedResumeCutProof{BindingRevision: prior.Binding.Revision, BindingSHA256: digestValue(prior.Binding),
			OriginSequence: originSequence, OriginOperation: originOperation,
			Lead:      SealedResumeWriter{Worker: w.ManagedResume.Predecessor, Journal: sealed, ReadySHA256: w.ManagedResume.ReadySHA256},
			Completed: arm}
		start := c.ResumeManaged
		if transfer == 2 {
			link := ManagedResumeLink{ArchiveOperation: strings.Repeat("b", 64), ArchiveSHA256: strings.Repeat("c", 64)}
			request.Archive, archives[link] = &link, ManagedResumeArchive(proof)
			c.Host = peer
			peer.expectedPredecessor = &prior.Running.InvocationRef
		} else {
			link := ManagedColdResumeLink{OperationID: request.OperationID, SourceSHA256: fmt.Sprintf("%064x", 10+transfer)}
			request.Cold = &link
			observed := hostcontroller.ColdObservation{Predecessor: prior.Running.InvocationRef, CurrentBootID: boot,
				InvocationRecorded: transfer == 3}
			source := ManagedColdResumeSource{Host: observed, Cut: proof}
			sources[link] = source
			start = c.ResumeManagedCold
			c.Host = coldResumePeer{peers: peer, expected: observed, checkIssued: func() {
				reads := sourceReads
				got, phase, found, err := c.CurrentColdLink(ctx, original)
				if err != nil || !found || phase != HostIssued || got != link || reads != sourceReads {
					t.Fatalf("host issue lacked passive durable checkpoint: %v %s %t %v", got, phase, found, err)
				}
				continuity, err := c.ReadColdWriterContinuity(ctx, original, link)
				interval, ok := continuity.Issuer(prior.Owner)
				if err != nil || !ok || continuity.Owner != prior.Owner || continuity.FirstInput != original.Input ||
					continuity.ForkOrigin.Role != originalSpec.Worker.ForkRole ||
					!reflect.DeepEqual(interval.Outgoing, &sealed) ||
					!interval.Contains(sealed.Sequence, sealed.Sequence+1) || interval.Contains(sealed.Sequence+1, sealed.Sequence+1) {
					t.Fatalf("pending successor lost its sealed predecessor claim proof: %v", err)
				}
				if transfer == 3 && (len(continuity.Intervals) != 3 || continuity.Intervals[0].Owner != original.Owner) {
					t.Fatal("cold claim proof lost prior mixed writer intervals")
				}
			}}
			if previous, err := c.ColdLead(ctx, original, link); err != nil || !reflect.DeepEqual(previous, prior) {
				t.Fatalf("cold source did not reopen its exact predecessor: %v", err)
			}
			if transfer == 1 {
				sameBoot := source
				sameBoot.Host.CurrentBootID = prior.Running.BootID
				sources[link] = sameBoot
				if _, err := start(ctx, prior, request, func() error { t.Fatal("same boot released a journal"); return nil }); !errors.Is(err, ErrConflict) {
					t.Fatalf("same boot admitted: %v", err)
				}
				wrongCut := source
				wrongCut.Cut.Lead.Journal.End++
				sources[link] = wrongCut
				if _, err := start(ctx, prior, request, func() error { t.Fatal("wrong cut released a journal"); return nil }); !errors.Is(err, ErrConflict) {
					t.Fatalf("substituted cut admitted: %v", err)
				}
				missingLock := source
				missingLock.Cut.Lead.Journal.Lock.Inode = 0
				sources[link] = missingLock
				if _, err := c.ReadColdWriterContinuity(ctx, original, link); !errors.Is(err, ErrConflict) {
					t.Fatalf("unsealed predecessor cut admitted for claim reproof: %v", err)
				}
				sources[link] = source
				if _, err := c.ResumeManaged(ctx, prior, request, func() error { t.Fatal("Archive used cold source"); return nil }); !errors.Is(err, ErrConflict) {
					t.Fatalf("ordinary Resume admitted a cold request: %v", err)
				}
				checkCalls(t, peer)
				if _, _, found, err := c.CurrentColdLink(ctx, original); err != nil || found {
					t.Fatalf("refused source wrote a continuation: %t %v", found, err)
				}
			}
		}

		peer.spec, peer.previousOwner = request.Spec, prior.Owner
		peer.host.RequestID, peer.host.BootID = d.RequestID, boot
		peer.host.InvocationID, peer.host.Digest = fmt.Sprintf("%032x", transfer), fmt.Sprintf("%064x", transfer)
		peer.supervisor = supervisor.Observation{Version: 1, Descriptor: *d, Digest: peer.host.Digest, BootID: boot,
			InvocationID: peer.host.InvocationID, ControlGroup: peer.host.ControlGroup, PID: peer.host.MainPID, PIDStart: "23456"}
		peer.owner.InstanceID, peer.owner.BootID = fmt.Sprintf("%032x", 10+transfer), boot
		peer.worker, err = supervisor.LeadStageRef(peer.supervisor, *w)
		if err != nil {
			t.Fatal(err)
		}
		releases := 0
		release := func() error {
			if request.Cold != nil {
				got, phase, found, err := c.CurrentColdLink(ctx, original)
				if err != nil || !found || phase != WorkerIssued || got != *request.Cold {
					t.Fatalf("cold journal released without the exact worker issue: %v %s %t %v", got, phase, found, err)
				}
			}
			releases++
			return nil
		}
		if transfer == 1 {
			peer.hostStartErr = errLost
			if _, err := start(ctx, prior, request, release); !errors.Is(err, ErrHeld) {
				t.Fatalf("lost host reply did not hold: %v", err)
			}
			checkCalls(t, peer, "host-prepare", "host-start-cold")
			peer.hostStartErr = nil

			wrongBoot := peer.host
			wrongBoot.BootID = prior.Running.BootID
			peer.hostInspect = &wrongBoot
			if _, err := start(ctx, prior, request, release); !errors.Is(err, ErrHeld) || releases != 0 {
				t.Fatalf("wrong boot reached worker admission: %d %v", releases, err)
			}
			checkCalls(t, peer, "host-inspect")
			peer.hostInspect = nil
			peer.observeErr = context.DeadlineExceeded
			if _, err := start(ctx, prior, request, release); !errors.Is(err, ErrHeld) ||
				!errors.Is(err, context.DeadlineExceeded) || releases != 0 {
				t.Fatalf("socket publication timeout lost its cause or issued worker: %d %v", releases, err)
			}
			checkCalls(t, peer, "host-inspect", "observe-initial")
			if _, phase, found, err := c.CurrentColdLink(ctx, original); err != nil || !found || phase != HostRunning {
				t.Fatalf("socket publication timeout lost the proved host: %s %t %v", phase, found, err)
			}
			peer.observeErr = nil
			peer.workerResumeErr = errLost
			if _, err := start(ctx, prior, request, release); !errors.Is(err, errLost) || releases != 1 {
				t.Fatalf("lost worker reply was not retained: %d %v", releases, err)
			}
			checkCalls(t, peer, "host-inspect", "observe-initial", "worker-stage", "worker-resume")
			progress, found, err := c.InspectManagedColdResume(ctx, prior, *request.Cold)
			if err != nil || !found || progress.Phase != WorkerIssued || progress.Worker != peer.worker {
				t.Fatalf("cold stage unavailable: %t %v %v", found, progress.Phase, err)
			}
			if _, err := c.OpenLead(ctx, originalSpec.creationRef(), created.Binding, permitCustodyRead); !errors.Is(err, ErrHeld) {
				t.Fatalf("partial cold arm escaped as current custody: %v", err)
			}
			checkCalls(t, peer)
			got, gotPhase, found, err := c.CurrentColdTarget(ctx, original, request.Spec.Descriptor)
			if err != nil || !found || got != *request.Cold || gotPhase != WorkerIssued {
				t.Fatalf("saved partial Cold target did not route to the exact issue: %v %v %v", got, gotPhase, err)
			}
			crossed := request.Spec.Descriptor
			crossed.ReplacesRequestID = original.Spec.Descriptor.RequestID
			if crossed == request.Spec.Descriptor {
				crossed.ReplacesRequestID = request.Spec.Descriptor.RequestID
			}
			if _, _, known, err := c.CurrentColdTarget(ctx, original, crossed); !known || !errors.Is(err, ErrConflict) {
				t.Fatalf("crossed immediate predecessor escaped the known Cold route: %t %v", known, err)
			}
			peer.workerResumeErr = nil
		}
		if transfer == 3 {
			starting := startingReply(peer, false)
			peer.hostStart = &starting
			published := startingReply(peer, true)
			peer.hostInspect = &published
			reads := 0
			peer.afterHostInspect = func() {
				reads++
				if reads == 2 {
					peer.hostInspect = nil
				}
			}
		}
		current, err := start(ctx, prior, request, release)
		if err != nil || current.Owner != peer.owner || current.Input != original.Input || releases != 1 {
			t.Fatalf("transfer %d: owner=%v releases=%d err=%v", transfer, current.Owner, releases, err)
		}
		switch transfer {
		case 1:
			checkCalls(t, peer, "host-inspect", "observe", "worker-inspect")
		case 2:
			checkCalls(t, peer, "host-prepare", "host-start", "observe", "worker-stage", "worker-resume")
		case 3:
			checkCalls(t, peer, "host-prepare", "host-start-cold", "host-inspect", "host-inspect", "observe-initial", "worker-stage", "worker-resume")
		}
		if request.Cold != nil {
			again, err := start(ctx, prior, request, release)
			if err != nil || !reflect.DeepEqual(again, current) || releases != 1 {
				t.Fatalf("terminal cold operation repeated an effect: %v", err)
			}
			checkCalls(t, peer)
		}
		prior = current
	}
	writer, err := c.ReadWriterContinuity(ctx, prior, nil)
	if err != nil || len(writer.Intervals) != 4 || writer.Intervals[0].Owner != original.Owner ||
		writer.Intervals[0].Outgoing.Sequence != 41 || writer.Intervals[1].Incoming.Sequence != 41 ||
		writer.Intervals[2].Outgoing.Sequence != 43 || writer.Owner != prior.Owner || writer.FirstInput != original.Input ||
		writer.ForkOrigin.Role != originalSpec.Worker.ForkRole {
		t.Fatalf("mixed writer continuity lost its intervals or input: %+v %v", writer, err)
	}
	// An ordinary chain remains ordinary after multiple distinct lifecycle
	// links, even when a terminal verifier is configured.
	if _, err := c.ReadReleasedRecovery(ctx, prior, nil,
		func(context.Context, ManagedRecoveryResumeSource, ManagedResumeRecord) ([]RecoveryWriterBoundary, error) {
			t.Fatal("terminal handback verifier called for an ordinary chain")
			return nil, nil
		}); !errors.Is(err, ErrHeld) {
		t.Fatalf("ordinary Cold/Revive admitted as released recovery: %v", err)
	}
	checkCalls(t, peer)
	last, phase, found, err := c.CurrentColdLink(ctx, original)
	if err != nil || !found || phase != LeadProved || last.OperationID != fmt.Sprintf("%064x", 3) {
		t.Fatalf("completed cold link missing: %v %s %t %v", last, phase, found, err)
	}
	finalArm, err := c.CompletedResume(ctx, prior)
	if err != nil {
		t.Fatal(err)
	}
	replaced := sources[last]
	replaced.Cut.Completed = finalArm
	sources[last] = replaced
	if _, err := c.OpenLead(ctx, originalSpec.creationRef(), created.Binding, permitCustodyRead); !errors.Is(err, ErrHeld) {
		t.Fatalf("cyclic cold source accepted: %v", err)
	}
	replaced.Cut.Completed = nil
	sources[last] = replaced
	if _, err := c.OpenLead(ctx, originalSpec.creationRef(), created.Binding, permitCustodyRead); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing prior arm accepted: %v", err)
	}
	checkCalls(t, peer)
}

func TestColdStartingHostWaitRemainsBoundToItsInvocation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*hostcontroller.HostObservation)
		cancel   bool
		want     error
		inspects int
	}{
		{name: "deadline", want: context.DeadlineExceeded, inspects: 2},
		{name: "canceled", cancel: true, want: context.Canceled},
		{name: "invocation disappeared", change: func(o *hostcontroller.HostObservation) {
			o.InvocationID, o.ControlGroup = "", ""
		}, want: ErrConflict, inspects: 1},
		{name: "invocation changed", change: func(o *hostcontroller.HostObservation) {
			o.InvocationID = strings.Repeat("3", 32)
		}, want: ErrConflict, inspects: 1},
		{name: "contradictory outcome", change: func(o *hostcontroller.HostObservation) {
			o.Outcome = hostcontroller.Unknown
		}, want: ErrHeld, inspects: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, spec, peer := fixture(t)
				record := &continuation{Spec: spec, Resume: &ManagedResumeRecord{
					Request: ManagedResumeSpec{Spec: spec}, Host: &peer.host.RequestRef,
				}}
				cold := hostcontroller.ColdObservation{CurrentBootID: peer.host.BootID,
					Predecessor: hostcontroller.InvocationRef{InvocationID: strings.Repeat("8", 32)}}
				starting := startingReply(peer, true)
				later := starting
				if tc.change != nil {
					tc.change(&later)
				}
				peer.hostInspect = &later
				ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
				defer cancel()
				if tc.cancel {
					cancel()
				}
				_, err := c.waitLinkedStartingHost(ctx, record, cold.CurrentBootID, cold.Predecessor.InvocationID, starting)
				if !errors.Is(err, tc.want) {
					t.Fatalf("cold startup returned %v, want %v", err, tc.want)
				}
				if got := peer.calls; len(got) != tc.inspects ||
					strings.Contains(strings.Join(got, ","), "start") {
					t.Fatalf("unexpected cold startup calls: %v", got)
				}
			})
		})
	}
}
