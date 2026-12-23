//go:build linux

package web

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

func (s *Server) snajpagentRecoveryBoot() string {
	installed := s.config.SnajpagentNew
	if !s.config.EnableInternalSnajpagentCreation || installed == nil || !installed.ManagedSessionV1 ||
		installed.GatewayTurns != GatewayTurnsWrite || installed.deliveryStoreVersion() != 2 || installed.CheckHistoryPair == nil {
		return ""
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(boot))
}

func (s *Server) recoverSnajpagentRuntimeSession(ctx context.Context, slug, boot string, retryAt time.Time, slots chan struct{}) bool {
	if boot == "" || time.Now().Before(retryAt) || ctx.Err() != nil {
		return false
	}
	s.recoveryMu.Lock()
	previous, seen := s.recoveryOperations[slug]
	s.recoveryMu.Unlock()
	if seen && (previous.State != "failed" || !previous.Retry) {
		return false
	}
	if err := s.requireSnajpagentProviderAdmission(slug); err != nil {
		return false
	}
	select {
	case slots <- struct{}{}:
	default:
		return false
	}
	if s.launchRecovery(slug, func() {
		defer func() { <-slots }()
		err := s.recoverSnajpagentCold(ctx, slug, boot)
		status := recoveryStatus{State: "active"}
		if err != nil {
			status = recoveryStatus{State: "failed", ExecutionHeld: true,
				Retry: errors.Is(err, context.DeadlineExceeded) || errors.Is(err, unix.EWOULDBLOCK)}
		}
		s.setRecoveryStatus(slug, status)
	}) {
		return true
	}
	<-slots
	return false
}

func (s *Server) recoverSnajpagentCold(parent context.Context, slug, boot string) error {
	started := time.Now()
	ctx, cancel := context.WithDeadline(parent, started.Add(90*time.Second))
	defer cancel()
	scope := s.snajpagentHistoryScope(slug)
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, slug)
	if err != nil || tracking.Archived || tracking.Terminal {
		return sessionlaunch.ErrHeld
	}
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	receipt, _, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil {
		return err
	}
	installed := s.config.SnajpagentNew
	return s.withSnajpagentDestinationLocks(ctx, transition, receipt, func(creation, runtime *session.RuntimeLock) error {
		creationFD, err := creation.DuplicateForChild()
		if err != nil {
			return err
		}
		defer creationFD.Close()
		runtimeFD, err := runtime.DuplicateForChild()
		if err != nil {
			return err
		}
		defer runtimeFD.Close()
		check := func(ctx context.Context) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !s.archiveLocksCurrent(slug, snajpagentArchiveLocks{transition: transition, creation: creationFD, runtime: runtimeFD}) ||
				s.requireSnajpagentCreationAdmission(ctx, transition, receipt) != nil ||
				s.requireSnajpagentProviderAdmission(slug) != nil || installed.CheckHistoryPair(ctx) != nil ||
				(receipt.Request.Team != nil || receipt.Snajpagent.IRCControlVersion != 0) &&
					(installed.CheckTeam == nil || installed.CheckTeam(ctx) != nil) ||
				receipt.Snajpagent.NativeDirect && installed.checkDirectProvider(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
		a, err := openSnajpagentColdCommandAdmission(ctx, scope, check, installed.CheckReleasedRecovery)
		if err != nil {
			return err
		}
		a.boundaries = snajpagentCommandBoundaries(installed.RecoveryWriterBoundaries, scope, a.proof.ExpectedReceiptSHA256, a.check)
		app := a.original.Spec.Descriptor.AppStorePath
		if !a.receipt.sameRequest(receipt) || s.requireSnajpagentWriter(ctx, app) != nil {
			return sessionlaunch.ErrHeld
		}
		if a.roster != nil {
			release, err := a.teams.LockOperationShared(ctx, slug)
			if err != nil {
				return err
			}
			releaseTeam := release
			defer func() { releaseTeam() }()
			if err := ctx.Err(); err != nil {
				return err
			}
			full, cancelFull := snajpagentFullColdContext(parent, started, len(a.roster.Members))
			defer cancelFull()
			return s.continueSnajpagentCold(full, transition, a, boot, func() {
				releaseTeam()
				releaseTeam = func() {}
			})
		}
		return s.continueSnajpagentCold(ctx, transition, a, boot, func() {})
	})
}

func snajpagentFullColdContext(parent context.Context, started time.Time, peers int) (context.Context, context.CancelFunc) {
	// Use the original start for the Full Revive budget plus one serial
	// Room exchange per peer and one for RUN.
	budget := 3*time.Minute + time.Duration(peers+1)*supervisor.WorkerWireLaunchWait
	return context.WithDeadline(parent, started.Add(budget))
}

// snajpagentColdSourceTrace records only fixed stages of the original
// changed-boot source proof. Errors are used for classification, never logged.
type snajpagentColdSourceTrace struct {
	stage string
	cause error
}

func (t *snajpagentColdSourceTrace) set(stage string, cause error) {
	if t != nil {
		t.stage, t.cause = stage, cause
	}
}

func (t snajpagentColdSourceTrace) logFailure(logger *log.Logger, elapsed time.Duration, err error) {
	if logger == nil || t.stage == "" || err == nil {
		return
	}
	if t.cause != nil {
		err = t.cause
	}
	class := "held"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		class = "deadline"
	case errors.Is(err, context.Canceled):
		class = "canceled"
	case errors.Is(err, hostcontroller.ErrUnavailable):
		class = "unavailable"
	case errors.Is(err, sessionlaunch.ErrConflict), errors.Is(err, hostcontroller.ErrIdentity):
		class = "identity"
	}
	logger.Printf("snajpagent_cold_source stage=%s class=%s elapsed_ms=%d", t.stage, class, elapsed.Milliseconds())
}

func (s *Server) continueSnajpagentCold(ctx context.Context, transition *os.File, a *snajpagentColdAdmission, boot string, releaseTeam func()) (resultErr error) {
	installed := s.config.SnajpagentNew
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return err
	}
	a.controller.Host, a.controller.Worker, a.controller.RequireInstalledStartAdmission = host, host, true
	link, phase, found, err := a.controller.CurrentColdLink(ctx, a.original)
	if err != nil {
		return err
	}
	var source snajpagentColdSource
	var prior sessionlaunch.LeadCustody
	var progress sessionlaunch.ManagedResumeProgress
	if found {
		source, prior, err = a.openSource(ctx, link)
		if err != nil {
			return err
		}
		progress, found, err = a.controller.InspectManagedColdResume(ctx, prior, link)
		if err != nil || !found || progress.Phase != phase {
			return sessionlaunch.ErrHeld
		}
		if source.Source.Host.CurrentBootID != boot {
			// Only a fully published previous recovery can be the source of
			// another one. One interrupted issue cannot authorize a new ID.
			if phase != sessionlaunch.Ready && (source.Room != nil || phase != sessionlaunch.LeadProved) ||
				source.Room != nil && (a.roster == nil || a.roster.RoomIRC == nil ||
					source.Released == nil && a.roster.RoomIRC.State != "enabled" ||
					a.roster.RoomIRC.SupervisorSHA256 != inputdelivery.Digest(progress.Supervisor.WorkerHost())) {
				return sessionlaunch.ErrHeld
			}
			found = false
		}
	}
	var plan *snajpagentColdPlan
	request := progress.Request
	if !found {
		prior, err = a.openLead(ctx, a.original.Binding, false)
		if err != nil {
			return err
		}
		if prior.Running.BootID == boot {
			return nil
		}
		app := prior.Spec.Descriptor.AppStorePath
		if app != a.original.Spec.Descriptor.AppStorePath && prior.Spec.Worker.ManagedResume.UpdateOperationID == "" {
			packages, err := ReadSnajpagentRecoveryPackages(ctx, a.scope, prior, nil, a.admit, installed.CheckReleasedRecovery)
			if err != nil || len(packages.Recovery) == 0 || packages.OriginalApp != a.original.Spec.Descriptor.AppStorePath ||
				packages.CurrentApp != app || s.requireSnajpagentRecoveryCommandWriter(ctx, app) != nil {
				return sessionlaunch.ErrHeld
			}
		}
		if (app == a.original.Spec.Descriptor.AppStorePath || prior.Spec.Worker.ManagedResume.UpdateOperationID != "") && s.requireSnajpagentWriter(ctx, app) != nil ||
			host.ValidateRequest(prior.Spec.Descriptor, prior.Host) != nil || prior.Owner.BootID != prior.Running.BootID ||
			prior.Supervisor.BootID != prior.Running.BootID || prior.Supervisor.ControlGroup != prior.Running.ControlGroup {
			return sessionlaunch.ErrHeld
		}
		started := time.Now()
		trace := snajpagentColdSourceTrace{stage: "inspect_cold"}
		defer func() {
			trace.logFailure(s.config.Logger, time.Since(started), resultErr)
		}()
		observed, err := host.InspectCold(ctx, prior.Running.InvocationRef)
		if err != nil {
			trace.cause = err
			return sessionlaunch.ErrHeld
		}
		if observed.CurrentBootID != boot || observed.Predecessor != prior.Running.InvocationRef {
			trace.set("cold_predecessor", hostcontroller.ErrIdentity)
			return sessionlaunch.ErrHeld
		}
		plan, err = s.proveSnajpagentColdPlan(ctx, a, prior, observed, a.check, &trace)
		if err != nil {
			return err
		}
		defer plan.close()
		source = plan.source
		trace.set("publish_source", nil)
		if err := a.check(ctx); err != nil {
			return err
		}
		if plan.released != nil && plan.released.checkRoom(ctx, a, a.check) != nil {
			return sessionlaunch.ErrHeld
		}
		link, err = publishSnajpagentColdSource(ctx, a.scope, source)
		if err != nil {
			return err
		}
		trace.set("", nil)
		request = plan.request(prior, link)
		phase = sessionlaunch.Accepted
	}
	return s.finishSnajpagentTransfer(ctx, transition, a, boot, releaseTeam, source, prior, progress, phase, found, request, plan, link.SourceSHA256, nil)
}

func (s *Server) finishSnajpagentTransfer(ctx context.Context, transition *os.File, a *snajpagentColdAdmission, boot string,
	releaseTeam func(), source snajpagentColdSource, prior sessionlaunch.LeadCustody,
	progress sessionlaunch.ManagedResumeProgress, phase sessionlaunch.Phase, found bool, request sessionlaunch.ManagedResumeSpec,
	plan *snajpagentColdPlan, digest string, goal *snajpagentRestartGoal,
) error {
	installed := s.config.SnajpagentNew
	operation := source.operationID()
	cuts := source.cut()
	destination := prior.Spec.Descriptor.AppStorePath
	if source.Update != nil {
		destination = source.Update.TargetApp
	}
	// A Ready cohort can still be waiting for its first room publication.
	// Verify the lead cut on that path as well, including after a lost reply.
	roomPending := source.Room != nil && a.roster.RoomIRC.SupervisorSHA256 == source.Room.SupervisorSHA256
	verifyLead := source.Update != nil || phase != sessionlaunch.Ready && phase != sessionlaunch.LeadProved || roomPending
	var enrollment *SnajpagentEnrollmentPin
	worker := prior.Spec.Worker
	gatewayFallback := verifyLead && snajpagentFixedGatewayFallback(worker, a.receipt)
	if verifyLead && s.installedSnajpagentNeedsEnrollment(a.receipt) {
		var err error
		enrollment, err = s.openInstalledSnajpagentNewEnrollment(ctx, a.receipt)
		if err != nil || enrollment == nil {
			return sessionlaunch.ErrHeld
		}
		defer enrollment.Close()
		state, err := enrollment.Sample(ctx)
		if err != nil || !snajpagentEnrollmentAdmitsGateway(state, gatewayFallback) || enrollment.check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
	}
	files := &snajpagentArchiveFiles{epoch: a.proof.DeletionHistorySHA256, storeVersion: installed.deliveryStoreVersion()}
	if plan != nil {
		files = &plan.files
	}
	coldRoomPhase := phase == sessionlaunch.Ready
	var checkGoalPreference func(context.Context) error
	checkSource := func(ctx context.Context) error {
		current, err := readSnajpagentTransferSource(ctx, a.scope, operation, digest, source.Update != nil)
		app := prior.Spec.Descriptor.AppStorePath
		checkWriter := s.requireSnajpagentWriter
		if app != a.original.Spec.Descriptor.AppStorePath && prior.Spec.Worker.ManagedResume.UpdateOperationID == "" {
			// openLead or ColdLead proved the linked predecessor and all
			// historical recovery arms before selecting this Cold source.
			checkWriter = s.requireSnajpagentRecoveryCommandWriter
		}
		if source.Released != nil && !coldRoomPhase {
			aware, err := a.teams.LoadSnajpagentRoomRecovery(a.scope.Slug)
			if err != nil || aware.RoomIRC == nil || !reflect.DeepEqual(*aware.RoomIRC, source.frozenRoom()) {
				return sessionlaunch.ErrHeld
			}
		}
		if err != nil || !reflect.DeepEqual(current, source) || checkWriter(ctx, app) != nil ||
			source.Update != nil && (installed.CheckUpdate == nil || installed.CheckUpdate(ctx, source.Update.SourceApp, destination) != nil) ||
			enrollment != nil && enrollment.check(ctx) != nil ||
			checkGoalPreference != nil && checkGoalPreference(ctx) != nil ||
			gatewayFallback && installed.checkFixedFallbackProvider(ctx, worker, a.receipt) != nil || files.recheck(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return a.check(ctx)
	}
	if checkSource(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if found {
		var writers sessionlaunch.WriterContinuity
		if source.Released != nil {
			proof, err := releasedColdSeat(ctx, a, source, prior, "lead", checkSource)
			if err != nil {
				return err
			}
			writers = proof.Writers
		} else {
			var err error
			if source.Update != nil {
				writers, err = a.controller.ReadUpdateWriterContinuity(ctx, a.original, *request.Update)
			} else {
				writers, err = a.controller.ReadColdWriterContinuity(ctx, a.original, *request.Cold)
			}
			if err != nil {
				return err
			}
		}
		var available ownerlaunch.Owner
		if !roomPending && (phase == sessionlaunch.Ready || phase == sessionlaunch.LeadProved && request.Cohort == nil) {
			available = progress.Owner
		}
		if err := s.reopenSnajpagentColdFiles(ctx, a, prior, *cuts, writers, available, files, checkSource); err != nil {
			return err
		}
	}
	admit := a.controller.Admit
	a.controller.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
		if err := admit(ctx, ref, id); err != nil {
			return err
		}
		return checkSource(ctx)
	}
	pins := map[string]*ownerlaunch.StoppedJournalPin{}
	defer func() {
		for _, pin := range pins {
			pin.Close()
		}
	}()
	if plan != nil {
		pins["lead"] = plan.lead.pin
		for _, member := range plan.members {
			pins[member.seal.Worker.Worker.Member] = member.pin
		}
	} else {
		var reprove func(context.Context, sessionlaunch.SealedResumeWriter, *ownerlaunch.StoppedJournalPin) error
		if source.Released != nil {
			reprove = func(ctx context.Context, seal sessionlaunch.SealedResumeWriter, pin *ownerlaunch.StoppedJournalPin) error {
				return s.reproveSnajpagentReleasedColdPin(ctx, a, source, prior, request, seal, pin, checkSource)
			}
		}
		if err := reopenSnajpagentColdPins(ctx, source, phase, len(progress.Members), pins, checkSource, reprove); err != nil {
			return err
		}
	}
	if pins["lead"] != nil {
		launch, err := supervisor.ReadWorkerLaunch(prior.Spec.InstanceDirectory, prior.Supervisor, prior.Worker, prior.Owner,
			cuts.Lead.Journal.Executable, installed.AuthDirectory)
		if err != nil || launch.Request != prior.Spec.Worker || launch.Predecessor != cuts.Lead.Worker {
			return sessionlaunch.ErrHeld
		}
		runtime := snajpagentNewRuntime{AppStorePath: destination, HostStateRoot: installed.HostStateRoot,
			PackageRoot: newSnajpagentRootVerifier(installed.NixStore, installed.HostStateRoot, request.Spec.PackageRoot, destination)}
		if err := provisionSnajpagentNew(ctx, runtime, request.Spec, launch.Native.Dotdir, launch.Config, !found,
			func() error { return checkSource(ctx) }); err != nil {
			return err
		}
	}
	verifyWriter := func(ctx context.Context, seal sessionlaunch.SealedResumeWriter, owner ownerlaunch.Owner, group string,
		startup *sessionview.StartupAnchor, worker supervisor.WorkerRequest, savedGoal *bool,
	) error {
		var expected *sessionview.ContextRecovery
		if source.Released != nil {
			selected, err := releasedColdSeat(ctx, a, source, prior, worker.Member, checkSource)
			if err != nil {
				return err
			}
			ref, err := prior.Binding.Resolve(worker.Member)
			if err != nil {
				return err
			}
			interval, err := projectSnajpagentReleasedInterval(ref, selected, worker.ConfigDigest)
			if err != nil {
				return err
			}
			role := "lead"
			if startup != nil {
				role = "startup"
			}
			expected = &sessionview.ContextRecovery{Operation: interval.Operation, Predecessor: interval.Predecessor,
				ConfigSHA256: interval.ConfigSHA256, Role: role, Status: "held",
				Cut: sessionview.DirectWatermark(interval.Cut), Boundary: sessionview.DirectWatermark(interval.Boundary)}
		}
		return verifySnajpagentColdWriter(ctx, seal.Journal, owner, group, startup, worker, enrollment, expected, savedGoal, checkSource)
	}
	if request.Cohort != nil {
		a.controller.ResumeTeam.Check = func(ctx context.Context, frozen sessionlaunch.ManagedResumeSpec) error {
			if !reflect.DeepEqual(frozen, request) || frozen.Cohort.RosterSHA256 != source.RosterSHA256 {
				return sessionlaunch.ErrHeld
			}
			return checkSource(ctx)
		}
		a.controller.ResumeTeam.ReleaseStopped = func(ctx context.Context, member sessionlaunch.ManagedResumeMemberSpec) error {
			return releaseSnajpagentColdPin(ctx, pins[member.Request.Member])
		}
		a.controller.ResumeTeam.VerifyReady = func(ctx context.Context, member sessionlaunch.ManagedResumeMemberCustody) error {
			for _, seal := range cuts.Members {
				if seal.Worker.Worker.Member == member.Worker.Member && member.Ready.PreviousOwner == seal.Journal.Owner && member.Spec.Startup != nil {
					if source.Update != nil {
						seat := snajpagentUpdateSeat{seal: seal, owner: member.Ready.Owner, worker: member.Spec.Request, startup: member.Spec.Startup}
						status, err := s.visitSnajpagentUpdateSeat(ctx, a.receipt, source, seat, prior.Supervisor.ControlGroup, boot,
							snajpagentUpdateBeforeRoom, enrollment, checkSource, false, nil)
						if err != nil || status != sessionview.UpdateResumeHeld {
							return errors.Join(err, sessionlaunch.ErrHeld)
						}
						return nil
					}
					return verifyWriter(ctx, seal, member.Ready.Owner, prior.Supervisor.ControlGroup, member.Spec.Startup, member.Spec.Request, nil)
				}
			}
			return sessionlaunch.ErrHeld
		}
	}
	resume := a.controller.ResumeManagedCold
	if source.Update != nil {
		resume = a.controller.ResumeManagedUpdate
	}
	result, err := resume(ctx, prior, request, func() error {
		return releaseSnajpagentColdPin(ctx, pins["lead"])
	})
	if err != nil || result.Running.BootID != boot || checkSource(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	if verifyLead && source.Update == nil {
		var savedGoal *bool
		// Only a previously Ready released lead can have applied the saved
		// policy while its Room still selects the predecessor creator.
		if phase == sessionlaunch.Ready && roomPending && source.Released != nil {
			if !snajpagentFixedGatewayFallback(result.Spec.Worker, a.receipt) ||
				!matchesSnajpagentLeadCommitment(result, a.receipt) {
				return sessionlaunch.ErrHeld
			}
			saved, recheck, err := snajpagentReleasedColdGoalPreference(ctx, a, result.Owner.SessionID, installed.CheckGoalPolicy)
			if err != nil {
				return err
			}
			savedGoal, checkGoalPreference = &saved.Enabled, recheck
		}
		if err := verifyWriter(ctx, source.Source.Cut.Lead, result.Owner, result.Supervisor.ControlGroup, nil, result.Spec.Worker, savedGoal); err != nil {
			return err
		}
	}
	var seats, pending []snajpagentUpdateSeat
	updateRoomPhase := snajpagentUpdateBeforeRoom
	var goalRelease snajpagentUpdateGoalRelease
	defer func() {
		if goalRelease.client != nil {
			_ = goalRelease.client.Close()
		}
	}()
	visit := func(ctx context.Context, seat snajpagentUpdateSeat, release bool) (sessionview.UpdateResumeStatus, error) {
		var keep *snajpagentUpdateGoalRelease
		if goal != nil && release && seat.owner == result.Owner {
			keep = &goalRelease
		}
		return s.visitSnajpagentUpdateSeat(ctx, a.receipt, source, seat, result.Supervisor.ControlGroup, boot, updateRoomPhase, enrollment, checkSource, release, keep)
	}
	if source.Update != nil {
		seats, err = snajpagentUpdateCohort(source, result)
		if err != nil {
			return err
		}
		if source.Room != nil && !roomPending {
			room, _, err := proveSnajpagentTransferRoom(ctx, a, source, digest, result, nil, checkSource)
			if err != nil || !reflect.DeepEqual(a.roster.RoomIRC, &room) {
				return errors.Join(err, sessionlaunch.ErrHeld)
			}
			updateRoomPhase = snajpagentUpdateRoomPublished
		}
		pending, err = readSnajpagentUpdateReleases(ctx, seats, visit)
		if err != nil {
			return err
		}
	}
	if len(files.proofs) != 0 {
		// Bind the mount observation to the exact successor even when its
		// Ready checkpoint already exists and its journal can have grown.
		journal := cuts.Lead.Journal
		viewExecutable := journal.Executable
		if source.Update != nil {
			viewExecutable = filepath.Join(destination, "bin", "snajpagent")
		}
		client, ownerCheck, err := ownerlaunch.ConnectView(ctx, journal.Dotdir, viewExecutable, result.Owner, result.Supervisor.ControlGroup)
		if err != nil {
			return err
		}
		mountErr := files.verifyMount(ctx, result.Owner, func(ctx context.Context) error {
			return errors.Join(ownerCheck(ctx), checkSource(ctx))
		})
		if err := errors.Join(mountErr, client.Close()); err != nil {
			return err
		}
	}
	if updateRoomPhase == snajpagentUpdateBeforeRoom {
		for _, seat := range pending {
			if err := s.restoreSnajpagentUpdateGoalPolicy(ctx, a.receipt, source, seat, result.Supervisor.ControlGroup, checkSource); err != nil {
				return err
			}
		}
	}
	if source.Update == nil {
		if source.Room == nil {
			return checkSource(ctx)
		}
		coldRoomPhase = true
		releaseTeam()
		return s.finishSnajpagentTransferRoom(ctx, transition, a, source, digest, result, false, checkSource)
	}
	if source.Room != nil {
		releaseTeam()
		statusOnly := source.Update != nil && len(pending) < len(seats)
		if err := s.finishSnajpagentTransferRoom(ctx, transition, a, source, digest, result, statusOnly, checkSource); err != nil {
			return err
		}
		updateRoomPhase = snajpagentUpdateRoomRunning
	}
	if source.Update != nil {
		// Policy restoration and Room RUN precede the final check of every
		// seat. A failed proof on any seat prevents the first release.
		pending, err = readSnajpagentUpdateReleases(ctx, seats, visit)
		if err != nil {
			return err
		}
		if err := releaseSnajpagentUpdateSeats(ctx, pending, visit); err != nil {
			return err
		}
	}
	if err := checkSource(ctx); err != nil {
		return err
	}
	if goalRelease.client != nil {
		// A continuation-only failure leaves the proved restart intact.
		unreleased, err := readSnajpagentUpdateReleases(ctx, seats, visit)
		if err == nil && len(unreleased) == 0 && (source.Room == nil ||
			s.finishSnajpagentTransferRoom(ctx, transition, a, source, digest, result, true, checkSource) == nil) {
			executable := filepath.Join(destination, "bin", "snajpagent")
			goal.resumed = s.resumeSnajpagentUpdateGoal(ctx, a, seats[0], executable, result.Supervisor.ControlGroup, goal, &goalRelease, checkSource)
		}
	}
	return nil
}

func reopenSnajpagentColdPins(ctx context.Context, source snajpagentColdSource, phase sessionlaunch.Phase, issued int,
	pins map[string]*ownerlaunch.StoppedJournalPin, check func(context.Context) error,
	reprove func(context.Context, sessionlaunch.SealedResumeWriter, *ownerlaunch.StoppedJournalPin) error,
) error {
	if (source.Released != nil) != (reprove != nil) {
		return sessionlaunch.ErrHeld
	}
	cuts := source.cut()
	open := func(seal sessionlaunch.SealedResumeWriter) error {
		pin, err := ownerlaunch.OpenStoppedJournal(ctx, seal.Journal, func(ctx context.Context, _ ownerlaunch.StoppedJournalSnapshot) error {
			return check(ctx)
		})
		if err != nil {
			return err
		}
		if reprove != nil {
			err = reprove(ctx, seal, pin)
		} else {
			bound, _, readErr := readSnajpagentTransferEOF(ctx, seal.Journal, source.updateVerifier())
			if readErr != nil || bound != archiveShutdownWatermark(seal.Journal) {
				err = sessionlaunch.ErrHeld
			}
		}
		if err != nil || pin.Recheck(ctx) != nil {
			pin.Close()
			return sessionlaunch.ErrHeld
		}
		pins[seal.Worker.Worker.Member] = pin
		return nil
	}
	if phase != sessionlaunch.WorkerIssued && phase != sessionlaunch.LeadProved && phase != sessionlaunch.Ready {
		if err := open(cuts.Lead); err != nil {
			return err
		}
	}
	if issued < 0 || issued > len(cuts.Members) {
		return sessionlaunch.ErrHeld
	}
	for _, member := range cuts.Members[issued:] {
		if err := open(member); err != nil {
			return err
		}
	}
	return check(ctx)
}

func verifySnajpagentColdWriter(ctx context.Context, old ownerlaunch.StoppedJournalSnapshot, owner ownerlaunch.Owner, group string,
	startup *sessionview.StartupAnchor, worker supervisor.WorkerRequest, enrollment *SnajpagentEnrollmentPin,
	expected *sessionview.ContextRecovery, savedGoal *bool, check func(context.Context) error,
) error {
	if owner.SessionID != old.Owner.SessionID || owner.InstanceID == old.Owner.InstanceID ||
		owner.BootID == old.Owner.BootID || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	old.Owner = owner
	pin, state, err := ownerlaunch.PinJournalWithState(ctx, old.Dotdir, old.Executable, owner, group)
	if err != nil {
		return err
	}
	defer pin.Close()
	current, err := pin.Snapshot()
	if err != nil || current != old.JournalSnapshot ||
		!snajpagentColdWriterState(state, startup, worker, enrollment, expected, savedGoal) {
		return sessionlaunch.ErrHeld
	}
	stopped, err := ownerlaunch.SnapshotStoppedJournal(ctx, current, group)
	if err != nil || stopped != old || ownerlaunch.VerifyDetached(ctx, old.Dotdir, old.Executable, owner) != nil || pin.Recheck(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return check(ctx)
}

// The state has already been authenticated by the pinned successor owner.
func snajpagentColdWriterState(state sessionview.State, startup *sessionview.StartupAnchor,
	worker supervisor.WorkerRequest, enrollment *SnajpagentEnrollmentPin, expected *sessionview.ContextRecovery,
	savedGoal *bool,
) bool {
	if state.Active || state.ActiveTurnID != "" ||
		expected != nil && state.ContextRecovery != *expected ||
		startup != nil && (state.Startup != *startup || !state.ManagedNewOffV1 || state.ManagedNewSelectV1) ||
		(worker.NativeDirect || worker.NativeTeamFallback) && (enrollment == nil || !enrollment.matches(state)) ||
		!snajpagentGoalMarkerMatches(state, worker.GoalPolicyV1, worker.AllowPrimarySelection) {
		return false
	}
	initial := sessionview.ManagedGoalPolicy{Selectable: worker.AllowPrimarySelection, Phase: sessionview.GoalPolicyHeld}
	if !worker.GoalPolicyV1 || state.GoalPolicy == initial {
		return true
	}
	if savedGoal == nil || startup != nil || worker.Member != "lead" || !worker.FixedPrimarySelection ||
		expected == nil || expected.Role != "lead" || expected.Status != "held" ||
		state.ActiveGoals.ActiveGoalCount != 0 || state.GoalPolicy.Generation != 1 {
		return false
	}
	_, err := recoveryGoalPolicyActions(state.GoalPolicy, *savedGoal)
	return err == nil
}
