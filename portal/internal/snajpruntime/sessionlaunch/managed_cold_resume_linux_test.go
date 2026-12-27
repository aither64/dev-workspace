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

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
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

type updateResumePeer struct {
	*peers
	expected    hostcontroller.InvocationRef
	checkIssued func()
}

type updateRepairPeer struct {
	updateResumePeer
	repair func(context.Context) (hostcontroller.HostObservation, error)
}

func (p updateRepairPeer) RepairUpdate(ctx context.Context, descriptor supervisor.Descriptor, ref hostcontroller.RequestRef,
	prior hostcontroller.InvocationRef,
) (hostcontroller.HostObservation, error) {
	p.t.Helper()
	p.calls = append(p.calls, "host-repair-update")
	if prior != p.expected || descriptor != p.spec.Descriptor || ref != p.host.RequestRef {
		p.t.Fatal("repair escaped the persisted successor or exact predecessor")
	}
	p.checkIssued()
	return p.repair(ctx)
}

func (p updateResumePeer) StartUpdate(_ context.Context, descriptor supervisor.Descriptor, ref hostcontroller.RequestRef,
	prior hostcontroller.InvocationRef,
) (hostcontroller.HostObservation, error) {
	p.t.Helper()
	p.calls = append(p.calls, "host-start-update")
	if prior != p.expected || descriptor != p.spec.Descriptor || ref != p.host.RequestRef {
		p.t.Fatal("update start escaped its frozen invocation or package")
	}
	p.checkIssued()
	return p.host, p.hostStartErr
}

func TestHeldUpdateDerivesAllWorkerOperationsFromSavedLink(t *testing.T) {
	operation := strings.Repeat("a", 64)
	projection := supervisor.ManagedResumeProjection{Cut: "existing stopped cut"}
	request := ManagedResumeSpec{OperationID: operation,
		Update: &ManagedUpdateResumeLink{OperationID: operation, SourceSHA256: strings.Repeat("b", 64)},
		Spec:   Spec{Worker: supervisor.WorkerRequest{ManagedResume: projection}},
		Cohort: &ManagedResumeCohort{Members: []ManagedResumeMemberSpec{
			{Request: supervisor.WorkerRequest{ManagedResume: projection}},
		}},
	}
	staged, err := heldUpdateRequest(request)
	if err != nil || staged.Spec.Worker.ManagedResume.UpdateOperationID != operation ||
		staged.Cohort.Members[0].Request.ManagedResume.UpdateOperationID != operation ||
		request.Cohort.Members[0].Request.ManagedResume != projection {
		t.Fatalf("held update did not derive both stages without changing input: %v", err)
	}
	staged.Cohort.Members[0].Request.ManagedResume.UpdateOperationID = strings.Repeat("c", 64)
	if _, err := heldUpdateRequest(staged); !errors.Is(err, ErrConflict) {
		t.Fatalf("foreign worker operation escaped the frozen link: %v", err)
	}
	staged.Update = nil
	if _, err := heldUpdateRequest(staged); !errors.Is(err, ErrConflict) {
		t.Fatalf("unlinked held stage accepted: %v", err)
	}
}

func TestManagedUpdateResumePreservesOriginalAndAllowsLaterRecovery(t *testing.T) {
	t.Run("New", func(t *testing.T) { testManagedResumeChain(t, managedResumeChain{update: true}) })
	t.Run("Fork held", func(t *testing.T) { testManagedResumeChain(t, managedResumeChain{fork: true, update: true}) })
}

func TestManagedUpdateSnapshotRepair(t *testing.T) {
	for _, mode := range []string{"lost reply", "starting"} {
		t.Run(mode, func(t *testing.T) {
			testManagedResumeChain(t, managedResumeChain{update: true, repair: mode})
		})
	}
}

func TestManagedColdResumeReconcilesAndLinksAcrossBoots(t *testing.T) {
	t.Run("New", func(t *testing.T) { testManagedResumeChain(t, managedResumeChain{}) })
	t.Run("Fork", func(t *testing.T) { testManagedResumeChain(t, managedResumeChain{fork: true}) })
}

type managedResumeChain struct {
	fork, update       bool
	repair             string
	publication        string
	archivePublication string
}

func testManagedResumeChain(t *testing.T, scenario managedResumeChain) {
	ctx := t.Context()
	fork, update := scenario.fork, scenario.update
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
	updates := map[ManagedUpdateResumeLink]ManagedUpdateResumeSource{}
	c.ResumeUpdate = func(ctx context.Context, link ManagedUpdateResumeLink) (ManagedUpdateResumeSource, error) {
		source, ok := updates[link]
		if !ok {
			return ManagedUpdateResumeSource{}, ErrHeld
		}
		return source, ctx.Err()
	}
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
	archiveTransfer, lastTransfer := 2, 3
	if update && !fork && scenario.repair == "" {
		// Archive must route the adopted app after a same-app Cold.
		archiveTransfer, lastTransfer = 4, 5
	}
	var adoptedLink ManagedUpdateResumeLink
	for transfer := 1; transfer <= lastTransfer; transfer++ {
		arm, err := c.CompletedResume(ctx, prior)
		if err != nil {
			t.Fatal(err)
		}
		cut := fmt.Sprintf("1:2:1:3:1:4:%d:%d:%s:%d:%s", 40+transfer, 8192+transfer,
			strings.Repeat("a", 64), originSequence, originOperation)
		boot := prior.Running.BootID
		updating := update && (transfer == 1 || lastTransfer == 5 && transfer == 2)
		if transfer != archiveTransfer && !updating {
			boot = fmt.Sprintf("11111111-2222-4333-8444-%012d", transfer)
		}
		request := ManagedResumeSpec{OperationID: fmt.Sprintf("%064x", transfer), Spec: prior.Spec}
		d := &request.Spec.Descriptor
		d.RequestID = fmt.Sprintf("22222222-2222-4222-8222-%012d", transfer)
		d.ReplacesRequestID = prior.Spec.Descriptor.RequestID
		if updating {
			d.AppStorePath = filepath.Join(filepath.Dir(d.AppStorePath), strings.Repeat("8", 32)+fmt.Sprintf("-workspace-successor-%d", transfer))
		}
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
		if updating {
			link := ManagedUpdateResumeLink{OperationID: request.OperationID, SourceSHA256: strings.Repeat("e", 64)}
			request.Update = &link
			if fork {
				if err := c.CheckManagedUpdateCapacity(ctx, prior, request); !errors.Is(err, ErrConflict) {
					t.Fatalf("Fork update capacity granted: %v", err)
				}
				if _, err := c.ResumeManagedUpdate(ctx, prior, request, func() error {
					t.Fatal("Fork update released its journal")
					return nil
				}); !errors.Is(err, ErrConflict) {
					t.Fatalf("Fork update admitted: %v", err)
				}
				checkCalls(t, peer)
				return
			}
			source := ManagedUpdateResumeSource{Predecessor: prior.Running.InvocationRef, Cut: proof,
				SourceApp: prior.Spec.Descriptor.AppStorePath, TargetApp: d.AppStorePath}
			updates[link] = source
			adoptedLink = link
			start = c.ResumeManagedUpdate
			c.Host = updateResumePeer{peer, source.Predecessor, func() {
				got, phase, found, err := c.CurrentUpdateLink(ctx, original)
				if err != nil || !found || got != link || phase != HostIssued {
					t.Fatalf("update Start lacked exact durable issue: %v %v %v", got, phase, err)
				}
				staged, direct, err := c.UpdateSupervisorLink(ctx, original, *d, peer.host.Digest)
				if err != nil || staged != link || !direct {
					t.Fatalf("supervisor bootstrap before host Ready: %v %t %v", staged, direct, err)
				}
				continuity, err := c.ReadUpdateWriterContinuity(ctx, original, link)
				interval, ok := continuity.Issuer(prior.Owner)
				if err != nil || !ok || interval.Outgoing == nil || *interval.Outgoing != sealed {
					t.Fatalf("issued update lost its exact stopped claim proof: %v", err)
				}
			}}
			if err := c.CheckManagedUpdateCapacity(ctx, prior, request); err != nil {
				t.Fatalf("valid update capacity held: %v", err)
			}
			_, found, err := c.InspectManagedUpdateResume(ctx, prior, link)
			if err != nil || found {
				t.Fatalf("capacity check wrote an update arm: %v %v", found, err)
			}
			for _, change := range []func(*ManagedUpdateResumeSource){
				func(s *ManagedUpdateResumeSource) { s.TargetApp = s.SourceApp },
				func(s *ManagedUpdateResumeSource) { s.SourceApp = s.TargetApp },
				func(s *ManagedUpdateResumeSource) { s.Cut.Lead.Journal.End++ },
				func(s *ManagedUpdateResumeSource) { s.Predecessor.Digest = strings.Repeat("d", 64) },
			} {
				crossed := source
				change(&crossed)
				updates[link] = crossed
				if _, err := start(ctx, prior, request, func() error { t.Fatal("crossed source released journal"); return nil }); !errors.Is(err, ErrConflict) {
					t.Fatalf("crossed update source escaped: %v", err)
				}
			}
			updates[link] = source
			if _, err := c.ResumeManaged(ctx, prior, request, func() error { t.Fatal("Archive released update journal"); return nil }); !errors.Is(err, ErrConflict) {
				t.Fatalf("ordinary Resume admitted an update: %v", err)
			}
			checkCalls(t, peer)
		} else if transfer == archiveTransfer {
			link := ManagedResumeLink{ArchiveOperation: strings.Repeat("b", 64), ArchiveSHA256: strings.Repeat("c", 64)}
			request.Archive, archives[link] = &link, ManagedResumeArchive(proof)
			if update && lastTransfer == 5 {
				archived, err := c.ArchivedLead(ctx, original, archives[link])
				adopted, ok := archived.AdoptedUpdate()
				if err != nil || !ok || adopted.Link != adoptedLink || archived.Spec.Worker.ManagedResume.UpdateOperationID != "" ||
					!reflect.DeepEqual(archived, prior) {
					t.Fatalf("Archive after Cold lost the adopted writer: %v", err)
				}
			}
			c.Host = peer
			peer.expectedPredecessor = &prior.Running.InvocationRef
		} else {
			link := ManagedColdResumeLink{OperationID: request.OperationID, SourceSHA256: fmt.Sprintf("%064x", 10+transfer)}
			request.Cold = &link
			observed := hostcontroller.ColdObservation{Predecessor: prior.Running.InvocationRef, CurrentBootID: boot,
				InvocationRecorded: transfer == lastTransfer}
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
				if transfer == lastTransfer && (len(continuity.Intervals) != lastTransfer || continuity.Intervals[0].Owner != original.Owner) {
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
		if updating {
			peer.spec.Worker.ManagedResume.UpdateOperationID = request.OperationID
		}
		peer.host.RequestID, peer.host.BootID = d.RequestID, boot
		peer.host.InvocationID, peer.host.Digest = fmt.Sprintf("%032x", transfer), fmt.Sprintf("%064x", transfer)
		peer.supervisor = supervisor.Observation{Version: 1, Descriptor: *d, Digest: peer.host.Digest, BootID: boot,
			InvocationID: peer.host.InvocationID, ControlGroup: peer.host.ControlGroup, PID: peer.host.MainPID, PIDStart: "23456"}
		peer.owner.InstanceID, peer.owner.BootID = fmt.Sprintf("%032x", 10+transfer), boot
		peer.worker, err = supervisor.LeadStageRef(peer.supervisor, peer.spec.Worker)
		if err != nil {
			t.Fatal(err)
		}
		if scenario.publication != "" {
			testFreshInstalledUpdateSupervisor(t, c, peer, prior, request, scenario.publication)
			return
		}
		if scenario.archivePublication != "" && transfer == archiveTransfer {
			testFreshInstalledArchiveSupervisor(t, c, peer, prior, request, scenario.archivePublication)
			return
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
		if updating {
			peer.hostStartErr = errLost
			if _, err := start(ctx, prior, request, release); !errors.Is(err, ErrHeld) {
				t.Fatalf("lost update host reply did not hold: %v", err)
			}
			checkCalls(t, peer, "host-prepare", "host-start-update")
			peer.hostStartErr = nil
			if scenario.repair != "" {
				checkManagedUpdateSnapshotRepair(t, c, peer, prior, request, scenario.repair)
			}
			staleInvocation := peer.host
			staleInvocation.InvocationID = prior.Running.InvocationID
			peer.hostInspect = &staleInvocation
			if _, err := start(ctx, prior, request, release); !errors.Is(err, ErrHeld) || releases != 0 {
				t.Fatalf("old invocation reached journal release: %d %v", releases, err)
			}
			checkCalls(t, peer, "host-inspect")
			peer.hostInspect = nil
			peer.workerResumeErr = errLost
			if _, err := start(ctx, prior, request, release); !errors.Is(err, errLost) || releases != 1 {
				t.Fatalf("lost update worker reply did not hold: %d %v", releases, err)
			}
			checkCalls(t, peer, "host-inspect", "observe", "worker-stage", "worker-resume")
			progress, found, err := c.InspectManagedUpdateResume(ctx, prior, *request.Update)
			if err != nil || !found || progress.Phase != WorkerIssued || progress.Worker != peer.worker ||
				progress.Request.Spec.Worker.ManagedResume.UpdateOperationID != request.OperationID {
				t.Fatalf("lost exact update checkpoint: %v %v %v", progress.Phase, found, err)
			}
			if _, err := c.CurrentRetainedLead(ctx, original); !errors.Is(err, ErrHeld) {
				t.Fatalf("partial update routed as current: %v", err)
			}
			peer.workerResumeErr = nil
		} else if transfer == 1 {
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
		if transfer == lastTransfer {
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
		switch {
		case transfer == 1 || updating:
			checkCalls(t, peer, "host-inspect", "observe", "worker-inspect")
		case transfer == archiveTransfer:
			checkCalls(t, peer, "host-prepare", "host-start", "observe", "worker-stage", "worker-resume")
		case transfer == lastTransfer:
			checkCalls(t, peer, "host-prepare", "host-start-cold", "host-inspect", "host-inspect", "observe-initial", "worker-stage", "worker-resume")
		default:
			checkCalls(t, peer, "host-prepare", "host-start-cold", "observe-initial", "worker-stage", "worker-resume")
		}
		if updating {
			latest, err := c.CurrentRetainedLead(ctx, original)
			if err != nil || !reflect.DeepEqual(latest, current) || latest.OriginalApp() != originalSpec.Descriptor.AppStorePath ||
				latest.Running.BootID != prior.Running.BootID || latest.Running.InvocationID == prior.Running.InvocationID {
				t.Fatalf("update did not publish the exact active app: %v", err)
			}
			saved := updates[*request.Update]
			continuity, err := c.ReadWriterContinuity(ctx, current, nil)
			pin := saved.Cut.Lead.Journal.JournalSnapshot
			pin.Owner = current.Owner
			if err != nil || continuity.Through(pin) {
				t.Fatalf("update admitted the prior executable in the new interval: %v", err)
			}
			pin.Executable = filepath.Join(current.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
			if !continuity.Through(pin) || continuity.Intervals[0].Outgoing.Executable == pin.Executable {
				t.Fatal("update did not retain both executable identities")
			}
			pin.Journal.Inode++
			if continuity.Through(pin) {
				t.Fatal("update admitted a replaced journal")
			}
		}
		if request.Cold != nil || updating {
			again, err := start(ctx, prior, request, release)
			if err != nil || !reflect.DeepEqual(again, current) || releases != 1 {
				t.Fatalf("terminal operation repeated an effect: %v", err)
			}
			checkCalls(t, peer)
		}
		adopted, ok := current.AdoptedUpdate()
		if ok != update || update && (adopted.Link != adoptedLink || adopted.SourceApp != updates[adoptedLink].SourceApp || current.OriginalApp() != originalSpec.Descriptor.AppStorePath ||
			adopted.TargetApp != current.Spec.Descriptor.AppStorePath || !updating && current.Spec.Worker.ManagedResume.UpdateOperationID != "") {
			t.Fatalf("transfer %d has the wrong adopted Update projection: %+v", transfer, adopted)
		}
		if update {
			staged, direct, err := c.UpdateSupervisorLink(ctx, original, *d, peer.host.Digest)
			if err != nil || staged != adoptedLink || direct != updating {
				t.Fatalf("transfer %d lost the target supervisor's Update linkage: %v %t %v", transfer, staged, direct, err)
			}
			if _, _, err := c.UpdateSupervisorLink(ctx, original, *d, original.Host.Digest); !errors.Is(err, ErrHeld) {
				t.Fatalf("transfer %d admitted the original launch digest: %v", transfer, err)
			}
		}
		prior = current
	}
	writer, err := c.ReadWriterContinuity(ctx, prior, nil)
	if err != nil || len(writer.Intervals) != lastTransfer+1 || writer.Intervals[0].Owner != original.Owner ||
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
	if err != nil || !found || phase != LeadProved || last.OperationID != fmt.Sprintf("%064x", lastTransfer) {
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

func checkManagedUpdateSnapshotRepair(t *testing.T, c *Controller, peer *peers, prior LeadCustody, request ManagedResumeSpec, mode string) {
	t.Helper()
	ctx := t.Context()
	ref := peer.host.RequestRef
	missing := hostcontroller.HostObservation{
		InvocationRef: hostcontroller.InvocationRef{RequestRef: ref},
		Outcome:       hostcontroller.Rejected,
		ErrorCode:     "unknown_request",
	}
	held := func(phase Phase, want ...string) {
		t.Helper()
		if _, err := c.ResumeManagedUpdate(ctx, prior, request, func() error {
			t.Fatal("repair refusal released a stopped journal")
			return nil
		}); !errors.Is(err, ErrHeld) {
			t.Fatalf("unproved host crossed the repair boundary: %v", err)
		}
		checkCalls(t, peer, want...)
		progress, found, err := c.InspectManagedUpdateResume(ctx, prior, *request.Update)
		if err != nil || !found || progress.Phase != phase {
			t.Fatalf("repair refusal changed the durable phase: %v %t %v", progress.Phase, found, err)
		}
	}
	peer.hostInspect = &missing
	held(HostIssued, "host-inspect") // An older host has no repair route.
	host := updateRepairPeer{updateResumePeer: c.Host.(updateResumePeer),
		repair: func(context.Context) (hostcontroller.HostObservation, error) {
			t.Fatal("an unproved inspection reached repair")
			return hostcontroller.HostObservation{}, nil
		}}
	c.Host = host
	for _, edit := range []func(*hostcontroller.HostObservation){
		func(r *hostcontroller.HostObservation) { r.Outcome = hostcontroller.Unknown },
		func(r *hostcontroller.HostObservation) { r.RequestRef.Digest = strings.Repeat("a", 64) },
		func(r *hostcontroller.HostObservation) { r.ErrorCode = "request_digest_mismatch" },
		func(r *hostcontroller.HostObservation) { r.BootID = bootID },
	} {
		changed := missing
		edit(&changed)
		peer.hostInspect = &changed
		held(HostIssued, "host-inspect")
	}
	peer.hostInspect, peer.hostInspectErr = &missing, errLost
	held(HostIssued, "host-inspect")
	peer.hostInspectErr = nil

	admit := c.Admit
	c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
		if len(peer.calls) != 0 {
			return ErrHeld
		}
		return admit(ctx, ref, id)
	}
	held(HostIssued, "host-inspect")
	c.Admit = admit

	host.repair = func(context.Context) (hostcontroller.HostObservation, error) {
		refused := missing
		refused.ErrorCode = "update_launch_mismatch"
		return refused, nil
	}
	c.Host = host
	held(HostIssued, "host-inspect", "host-repair-update") // Bare absence proves no split.

	ambiguous := startingReply(peer, false)
	ambiguous.Outcome = hostcontroller.Unknown
	host.repair = func(repairCtx context.Context) (hostcontroller.HostObservation, error) {
		if _, bounded := repairCtx.Deadline(); !bounded {
			t.Fatal("repair escaped the bounded host exchange")
		}
		peer.hostInspect = &ambiguous
		if mode == "lost reply" {
			return hostcontroller.HostObservation{}, errLost
		}
		return startingReply(peer, false), nil
	}
	c.Host = host
	if mode == "lost reply" {
		held(HostIssued, "host-inspect", "host-repair-update")
	} else {
		held(HostIssued, "host-inspect", "host-repair-update", "host-inspect")
	}
	held(HostIssued, "host-inspect") // Already-issued but unavailable takes the read path.

	peer.hostInspect = nil
	peer.observeErr = errLost
	held(HostRunning, "host-inspect", "observe") // Running is durable before supervisor proof.
	peer.hostInspect = &missing
	held(HostRunning, "host-inspect") // Missing ledger cannot reopen an observed Start.
	peer.observeErr = nil
	peer.hostInspect = nil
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
