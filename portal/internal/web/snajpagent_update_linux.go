//go:build linux

package web

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const snajpagentRestartOperation = "restart-update"

type snajpagentUpdateOffer struct {
	TargetID, SourceVersion, TargetVersion, Code string
	InterruptAvailable, GoalResumeAvailable      bool
}

func (s *Server) updateScope(slug string) SnajpagentReceiptScope {
	return s.snajpagentHistoryScope(slug)
}

func (s *Server) snajpagentUpdatePending(slug string) (string, string, error) {
	return readSnajpagentUpdatePending(s.updateScope(slug))
}

func readSnajpagentUpdatePending(scope SnajpagentReceiptScope) (operationID, targetID string, err error) {
	op, exists, err := readSnajpagentUpdateReceipt(scope)
	if err != nil || !exists || !restartUpdateUnresolved(op) {
		return "", "", err
	}
	return op.Options.JournalID, op.Options.TargetID, nil
}

func snajpagentUpdateVersion(app string) string {
	executable, err := filepath.EvalSymlinks(filepath.Join(app, "bin", "snajpagent"))
	if err != nil || filepath.Base(executable) != "snajpagent" {
		return ""
	}
	_, version, _ := strings.Cut(filepath.Base(filepath.Dir(filepath.Dir(executable))), "-snajpagent-")
	return version
}

// The installed pair check owns authority and exact source/destination
// qualification. Its older schema-1 payload only qualified settled restart.
// Require the graceful generation on the same immutable target manifest
// before making an offer or admitting any Stop.
func (s *Server) checkSnajpagentGracefulRestart(ctx context.Context, source, target string) error {
	installed := s.config.SnajpagentNew
	if !installed.ordinaryUpdateSelection(source, target) {
		return sessionlaunch.ErrHeld
	}
	marker, err := supervisor.ReadGracefulUpdateMarker(target)
	if err != nil || !slices.Contains(marker.Sources, source) {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	return installed.CheckUpdate(ctx, source, target)
}

func (installed *SnajpagentNewServices) adoptedTeamReplay(update sessionlaunch.UpdateLaunchPackages) bool {
	if installed.ordinaryUpdateSelection(update.SourceApp, update.TargetApp) {
		return true
	}
	// A retained detached target remains readable until it is upgraded.
	if !slices.Contains(installed.UpdateSources, update.TargetApp) || installed.primaryPairedWriter(update.TargetApp) == nil {
		return false
	}
	marker, err := supervisor.ReadGracefulUpdateMarker(update.TargetApp)
	return err == nil && marker.Primary != "" && slices.Contains(marker.Sources, update.SourceApp)
}

// Legacy pairs admit N only. Current targets name specific ordinary predecessors.
// Selection cannot reuse an established writer role as its target.
func (installed *SnajpagentNewServices) ordinaryUpdateSelection(source, target string) bool {
	if installed == nil || installed.UpdateWriter == nil || installed.CheckUpdate == nil ||
		!snajpagentUpdatePackageRoot(source) || !snajpagentUpdatePackageRoot(target) ||
		source == target || installed.UpdateWriter.PackageRoot != target {
		return false
	}
	if len(installed.UpdateSources) == 0 {
		if installed.SavedNWriter == nil || installed.SavedNWriter.PackageRoot != source {
			return false
		}
	} else if !slices.Contains(installed.UpdateSources, source) || !slices.ContainsFunc(installed.SavedOrdinaryWriters, func(w *SnajpagentPairedWriter) bool { return w != nil && w.PackageRoot == source }) {
		return false
	}
	for _, writer := range []*SnajpagentPairedWriter{installed.PairedWriter, installed.SavedRWriter, installed.SavedNWriter,
		installed.SavedPrimaryWriter, installed.PreviousPrimaryWriter, installed.RetainedPairedWriter} {
		if writer != nil && writer.PackageRoot == target {
			return false
		}
	}
	return !slices.ContainsFunc(installed.SavedOrdinaryWriters, func(writer *SnajpagentPairedWriter) bool {
		return writer != nil && writer.PackageRoot == target
	})
}

func snajpagentUpdateTargetID(a *snajpagentColdAdmission, lead sessionlaunch.LeadCustody,
	roster *teamruntime.SnajpagentRoster, target string,
) string {
	return snajpagentUpdateTargetDigest(a.receipt.ReceiptID, a.proof.ExpectedReceiptSHA256, lead, roster, target)
}

func snajpagentUpdateTargetDigest(receiptID, receiptSHA256 string, lead sessionlaunch.LeadCustody,
	roster *teamruntime.SnajpagentRoster, target string,
) string {
	return inputdelivery.Digest([]any{"snajpagent-selected-restart-v2", receiptID, receiptSHA256,
		lead.Binding, lead.Running.InvocationRef, lead.Owner, roster, lead.Spec.Descriptor.AppStorePath, target})
}

func (s *Server) snajpagentUpdateOffer(ctx context.Context, slug string) (snajpagentUpdateOffer, error) {
	var offer snajpagentUpdateOffer
	err := s.withSnajpagentUpdateRead(ctx, slug, func(a *snajpagentColdAdmission, host *hostcontroller.Controller, target string) error {
		lead, err := a.openLead(ctx, a.original.Binding, false)
		if err != nil {
			return err
		}
		app := lead.Spec.Descriptor.AppStorePath
		offer.SourceVersion, offer.TargetVersion = snajpagentUpdateVersion(app), snajpagentUpdateVersion(target)
		if offer.SourceVersion == "" || offer.TargetVersion == "" {
			return sessionlaunch.ErrHeld
		}
		if app == target {
			offer.Code = "already_current"
			return nil
		}
		if s.checkSnajpagentGracefulRestart(ctx, app, target) != nil {
			offer.Code = "unsupported"
			return sessionlaunch.ErrHeld
		}
		if a.roster != nil {
			if _, err := s.openSnajpagentUpdateRoomVerifier(ctx, app, target); err != nil {
				offer.Code = "unsupported"
				return err
			}
		}
		if err := s.checkSnajpagentUpdateIntake(ctx, a, lead); err != nil {
			offer.Code = "held"
			return err
		}
		if err := proveSnajpagentRestartLive(ctx, a, lead, host); err != nil {
			offer.Code = "held"
			return err
		}
		seats, err := readSnajpagentRestartSeats(ctx, a, lead, s.config.SnajpagentNew.deliveryStoreVersion())
		if err == nil {
			var checkState snajpagentRestartStateCheck
			var closeEnrollment func()
			checkState, closeEnrollment, err = s.openSnajpagentRestartStateCheck(ctx, a, lead, seats)
			if err == nil {
				defer closeEnrollment()
				var goalPause bool
				offer.InterruptAvailable, goalPause, err = s.observeSnajpagentRestartSeats(ctx, lead, seats, false, checkState, nil)
				offer.GoalResumeAvailable = err == nil && goalPause && s.restartUpdateOperator(ctx) &&
					s.checkSnajpagentUpdateGoalAuthority(ctx, a, lead.Spec.Worker) == nil
			}
		}
		if err != nil {
			offer.Code = "held"
			if errors.Is(err, errSnajpagentRestartUnsupportedSeat) && a.check(ctx) == nil {
				offer.Code = "unsupported"
			}
			return err
		}
		offer.TargetID = snajpagentUpdateTargetID(a, lead, a.roster, target)
		return a.check(ctx)
	})
	return offer, err
}

func (s *Server) runSnajpagentUpdate(ctx context.Context, op lifecycleOperation, allowInterrupt bool, goal *snajpagentRestartGoal) (result error) {
	slug, targetID, operationID := op.Slug, op.Options.TargetID, op.Options.JournalID
	if !messageDigestPattern.MatchString(targetID) || !messageDigestPattern.MatchString(operationID) ||
		op.State != "running" || !validRestartUpdatePhase(op) ||
		op.Phase == "stopping" && !messageDigestPattern.MatchString(op.Options.JournalEvidence) {
		return sessionlaunch.ErrHeld
	}
	admission := ctx
	var deadline time.Time
	var cohort snajpagentRestartCohort
	var interruption snajpagentRestartInterruption
	defer cohort.close()
	defer func() {
		if result != nil && interruption.possible {
			result = errors.Join(errSnajpagentRestartInterrupted, result)
		}
	}()
	if op.Phase == "starting" {
		var err error
		deadline, err = snajpagentRestartWaitUntil(op.StartedAt, time.Now())
		if err != nil {
			return err
		}
		var cancel context.CancelFunc
		admission, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
		if err := admission.Err(); err != nil {
			return err
		}
		if snajpagentRestartMayHaveInterrupted(op) {
			return errSnajpagentRestartInterrupted
		}
		if allowInterrupt && op.Attempt == 1 {
			interruption.cutoff = deadline.Add(-snajpagentRestartInterruptBudget)
			interruption.goal = goal
		}
	}
	for {
		if err := admission.Err(); err != nil {
			return err
		}
		if op.Phase == "starting" {
			if err := s.waitSnajpagentRestartGrace(admission, op, deadline, &cohort, &interruption); err != nil {
				return err
			}
		}
		err := s.withSnajpagentUpdate(admission, slug, operationID, targetID, func(a *snajpagentColdAdmission,
			options SnajpagentArchivePreflightOptions, host *hostcontroller.Controller, target string, releaseTeam func(),
		) error {
			return s.continueSnajpagentUpdate(admission, ctx, a, options, host, target, op, deadline, &cohort, releaseTeam, interruption.goal)
		})
		if !errors.Is(err, errSnajpagentRestartLateWork) {
			return err
		}
		// Exclusive admission found new work. Yield the locks before resampling.
		if remaining := time.Until(interruption.waitDeadline(deadline)); remaining > 0 {
			if err := waitSnajpagentRestartTick(admission, min(5*time.Second, remaining)); err != nil {
				return err
			}
		}
	}
}

func (s *Server) withSnajpagentUpdate(ctx context.Context, slug, operation, targetID string,
	run func(*snajpagentColdAdmission, SnajpagentArchivePreflightOptions, *hostcontroller.Controller, string, func()) error,
) error {
	installed := s.config.SnajpagentNew
	scope := s.updateScope(slug)
	if !scope.valid() || ctx.Done() == nil || installed == nil || installed.UpdateWriter == nil ||
		!snajpagentUpdatePackageRoot(installed.UpdateWriter.PackageRoot) || installed.CheckUpdate == nil ||
		installed.CheckHistoryPair == nil || s.config.CheckSnajpagentColdAdmission == nil || s.snajpagentRecoveryBoot() == "" {
		return sessionlaunch.ErrHeld
	}
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if transition == nil {
		return sessionlaunch.ErrHeld
	}
	receipt, _, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil {
		return err
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return err
	}
	host, err = host.WithUpdateHelper(installed.UpdateHostHelper)
	if err != nil {
		return err
	}
	return s.withSnajpagentDestinationLocks(ctx, transition, receipt, func(creation, runtime *session.RuntimeLock) error {
		if err := s.config.CheckSnajpagentColdAdmission(ctx, transition); err != nil {
			return err
		}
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
		locks := snajpagentArchiveLocks{transition: transition, creation: creationFD, runtime: runtimeFD}
		check := func(ctx context.Context) error {
			if !s.archiveLocksCurrent(slug, locks) || s.requireSnajpagentCreationAdmission(ctx, transition, receipt) != nil ||
				s.requireSnajpagentProviderAdmission(slug) != nil || installed.CheckHistoryPair(ctx) != nil ||
				(receipt.Request.Team != nil || receipt.Snajpagent.IRCControlVersion != 0) &&
					(installed.CheckTeam == nil || installed.CheckTeam(ctx) != nil) ||
				receipt.Snajpagent.NativeDirect && installed.checkSelectionMenu(ctx, receipt.Snajpagent) != nil {
				return sessionlaunch.ErrHeld
			}
			if operation != "" {
				op, exists, err := readSnajpagentUpdateReceipt(scope)
				if err != nil || !exists || op.State != "running" || op.Options.JournalID != operation ||
					op.Options.TargetID != targetID {
					return sessionlaunch.ErrHeld
				}
			}
			return ctx.Err()
		}
		a, err := openSnajpagentTransferAdmission(ctx, scope, operation, check)
		if err != nil || !a.receipt.sameRequest(receipt) {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		options := SnajpagentArchivePreflightOptions{Config: s.config, Slug: slug, Operation: snajpagentRestartOperation,
			OperationID: operation, Transition: transition, Creation: creationFD, Runtime: runtimeFD,
			GatewayProvider: installed.GatewayProvider, Check: a.check, restartInitialFiles: s.proveSnajpagentColdInitialFiles}
		release := func() {}
		if a.roster != nil {
			release, err = a.teams.LockOperationShared(ctx, slug)
			if err != nil {
				return err
			}
		}
		once := func() {
			release()
			release = func() {}
		}
		defer once()
		return run(a, options, host, installed.UpdateWriter.PackageRoot, once)
	})
}

func (s *Server) continueSnajpagentUpdate(ctx, teardown context.Context, a *snajpagentColdAdmission, options SnajpagentArchivePreflightOptions,
	host *hostcontroller.Controller, target string, expected lifecycleOperation, deadline time.Time,
	cohort *snajpagentRestartCohort, releaseTeam func(), goal *snajpagentRestartGoal,
) error {
	op, exists, err := readSnajpagentUpdateReceipt(a.scope)
	if err != nil || !exists || !sameRunningSnajpagentRestart(op, expected) || a.check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	targetID := op.Options.TargetID
	stopping := op.Phase == "stopping" && op.Options.JournalExpected
	cutSHA256 := op.Options.JournalEvidence
	if stopping && !messageDigestPattern.MatchString(cutSHA256) {
		return sessionlaunch.ErrHeld
	}
	boot := s.snajpagentRecoveryBoot()
	if boot == "" {
		return sessionlaunch.ErrHeld
	}
	a.controller.Host, a.controller.Worker, a.controller.RequireInstalledStartAdmission = host, host, true
	link, phase, linked, err := a.controller.CurrentUpdateLink(ctx, a.original)
	if err != nil {
		return err
	}
	if linked && link.OperationID == options.OperationID {
		if !stopping {
			return sessionlaunch.ErrHeld
		}
		source, prior, err := a.openUpdateSource(ctx, link)
		if err != nil || source.UpdateTargetID != targetID || source.Update.TargetApp != target ||
			s.checkSnajpagentGracefulRestart(ctx, source.Update.SourceApp, target) != nil {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		progress, found, err := a.controller.InspectManagedUpdateResume(ctx, prior, link)
		if err != nil || !found || progress.Phase != phase {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
		if phase == sessionlaunch.Accepted {
			old := sessionlifecycle.Retained{Binding: prior.Binding, Descriptor: prior.Spec.Descriptor, Invocation: source.Update.Predecessor}
			predecessor, err := old.Target()
			if err != nil {
				return err
			}
			if _, err := observeSnajpagentArchiveStopped(ctx, host, predecessor, a.check); err != nil {
				return err
			}
		}
		return s.finishSnajpagentTransfer(ctx, options.Transition, a, boot, releaseTeam,
			source, prior, progress, phase, true, progress.Request, nil, link.SourceSHA256, nil)
	}
	prior, err := a.openLead(ctx, a.original.Binding, false)
	if err != nil {
		return err
	}
	sourceApp := prior.Spec.Descriptor.AppStorePath
	if sourceApp == target || s.checkSnajpagentGracefulRestart(ctx, sourceApp, target) != nil {
		return sessionlaunch.ErrHeld
	}
	retained := sessionlifecycle.Retained{Binding: prior.Binding, Descriptor: prior.Spec.Descriptor, Invocation: prior.Running.InvocationRef}
	stopTarget, err := retained.Target()
	if err != nil {
		return err
	}
	observed, inspectErr := host.InspectCurrent(ctx, prior.Running.InvocationRef)
	running, err := snajpagentRestartCurrent(observed, inspectErr, stopTarget, stopping, boot)
	if err != nil {
		return err
	}
	// Bind the selection to the observed grant. An enabled Room can
	// become closing during Stop. The transfer always uses the original
	// enabled projection and retires the actual grant under the Team lock.
	roster, err := snajpagentUpdateEnabledRoster(a.roster)
	if err != nil || snajpagentUpdateTargetID(a, prior, a.roster, target) != targetID &&
		!(stopping && !running && snajpagentUpdateTargetID(a, prior, roster, target) == targetID) {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	var admitStop func(context.Context) error
	var goalCut bool
	if running {
		if stopping {
			return sessionlaunch.ErrHeld // Recorded intent permits terminal reconciliation only.
		}
		if err := s.checkSnajpagentUpdateIntake(ctx, a, prior); err != nil {
			return err
		}
		seats, err := readSnajpagentRestartSeats(ctx, a, prior, s.config.SnajpagentNew.deliveryStoreVersion())
		if err != nil || !cohort.matches(prior, seats) {
			return errors.Join(sessionlaunch.ErrHeld, err)
		}
		checkState, closeEnrollment, err := s.openSnajpagentRestartStateCheck(ctx, a, prior, seats)
		if err != nil {
			return err
		}
		defer closeEnrollment()
		checkCurrent := func(ctx context.Context) error {
			current, found, err := readSnajpagentUpdateReceipt(a.scope)
			if err != nil || !found || !sameRunningSnajpagentRestart(current, op) {
				return errors.Join(err, sessionlaunch.ErrHeld)
			}
			return a.check(ctx)
		}
		checkGrace := func(failure error) error {
			return recheckSnajpagentRestartGrace(ctx, deadline, time.Now, func(ctx context.Context) error {
				_, _, err := s.observeSnajpagentRestartSeats(ctx, prior, seats, true, checkState, cohort.relay)
				return err
			}, checkCurrent, failure)
		}
		if err := checkGrace(nil); err != nil {
			return err
		}
		options.restartRelay = cohort.relay
		admitted, err := s.preflightSnajpagentUpdate(ctx, a, options, host, prior, target)
		if err != nil {
			return checkGrace(err)
		}
		if !cohort.matchesCuts(admitted) {
			return sessionlaunch.ErrHeld
		}
		if err := host.CheckUpdateHelper(ctx); err != nil {
			return err
		}
		cut := snajpagentUpdateAdmissionSHA256(targetID, options.OperationID, prior.Running.InvocationRef, admitted)
		cutSHA256 = cut
		var record snajpagentUpdateAdmissionRecord
		var proved snajpagentRestartRelay
		if roster != nil {
			proved, err = s.proveSnajpagentRoomRelay(ctx, cohort.relay, admitted, sourceApp, target, roster.RoomIRC.Endpoint)
			if err != nil {
				return err
			}
			record = snajpagentUpdateAdmissionRecord{Cuts: admitted, Routes: make([]stop.RoomCloseRoute, len(admitted))}
		}
		admitStop = func(ctx context.Context) error {
			if err := s.recheckSnajpagentUpdateAdmission(ctx, admitted, prior.Supervisor.ControlGroup, checkCurrent, checkState, record.Routes, proved); err != nil {
				return checkGrace(err)
			}
			if record.Routes != nil {
				if _, err := s.openSnajpagentUpdateRoomVerifier(ctx, sourceApp, target); err != nil {
					return err
				}
				if !record.valid(cutSHA256, targetID, options.OperationID, prior.Running.InvocationRef, roster.RoomIRC.Endpoint) {
					return sessionlaunch.ErrHeld
				}
				raw, err := record.encode()
				if err != nil {
					return err
				}
				if _, err := publishSnajpagentRecoveryRecord(ctx, a.scope, cutSHA256+".admitted", raw); err != nil {
					return err
				}
				saved, err := readSnajpagentUpdateAdmission(ctx, a.scope, cutSHA256)
				if err != nil || !slices.Equal(saved.Cuts, record.Cuts) || !slices.Equal(saved.Routes, record.Routes) {
					return errors.Join(err, sessionlaunch.ErrHeld)
				}
			}
			if err := cohort.checkDrain(ctx); err != nil {
				return err
			}
			if err := s.checkSnajpagentGracefulRestart(ctx, sourceApp, target); err != nil {
				return err
			}
			if s.restartUpdateSessionTarget(a.scope.Slug) != op.Options.SessionTargetID {
				return sessionlaunch.ErrHeld
			}
			if err := checkCurrent(ctx); err != nil {
				return err
			}
			if err := s.checkSnajpagentUpdateIntake(ctx, a, prior); err != nil {
				return err
			}
			goalCut = ctx.Err() == nil && goal != nil &&
				goal.matchesCut(op, prior, admitted[0]) && goal.reservation == cohort.drain[0].reservation &&
				s.snajpagentUpdateGoalStopUnchanged(a, prior, goal.stop)
			if err := s.commitSnajpagentUpdateStop(ctx, a.scope.Slug, targetID, options.OperationID, cutSHA256); err != nil {
				return err
			}
			return ctx.Err()
		}
	}
	authority := func(ctx context.Context) error {
		op, exists, err := readSnajpagentUpdateReceipt(a.scope)
		if err != nil || !exists || op.Phase != "stopping" || !op.Options.JournalExpected ||
			op.Options.JournalEvidence != cutSHA256 || !sameLifecycleRequest(op, expected) ||
			s.config.SnajpagentNew.CheckUpdate(ctx, sourceApp, target) != nil {
			return sessionlaunch.ErrHeld
		}
		return a.check(ctx)
	}
	checkStopped := func(ctx context.Context) error {
		// The outgoing Room may narrow to closing during shutdown.
		if a.roster != nil {
			current, err := a.teams.LoadSnajpagent(a.scope.Slug)
			if err != nil {
				return err
			}
			enabled, err := snajpagentUpdateEnabledRoster(&current)
			if err != nil || !reflect.DeepEqual(enabled, roster) {
				return sessionlaunch.ErrHeld
			}
			*a.roster = current
		}
		return authority(ctx)
	}
	drain, err := (sessionlifecycle.Controller{Host: host}).DrainUpdate(ctx, teardown, retained, stopTarget, boot, admitStop, checkStopped)
	if err != nil || drain.Target() != stopTarget {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	cohort.close()
	ctx = teardown
	source := snajpagentColdSource{Schema: 2, UpdateOperationID: options.OperationID, UpdateTargetID: targetID,
		Update: &sessionlaunch.ManagedUpdateResumeSource{Predecessor: prior.Running.InvocationRef, SourceApp: sourceApp, TargetApp: target}}
	trace := snajpagentColdSourceTrace{stage: "update_stopped_plan"}
	started := time.Now()
	plan, err := s.proveSnajpagentStoppedPlan(ctx, a, prior, source, authority, &trace, roster)
	if err != nil {
		trace.logFailure(s.config.Logger, time.Since(started), err)
		return err
	}
	defer plan.close()
	published, err := s.publishSnajpagentUpdateStoppedPlan(ctx, a.scope, plan, expected, cutSHA256, stopping, checkStopped)
	if err != nil {
		return err
	}
	cutSHA256 = snajpagentUpdateSourceAdmissionSHA256(plan.source)
	if err := checkStopped(ctx); err != nil {
		return err
	}
	request := plan.request(prior, published)
	return s.finishSnajpagentTransfer(ctx, options.Transition, a, boot, releaseTeam,
		plan.source, prior, sessionlaunch.ManagedResumeProgress{}, sessionlaunch.Accepted, false, request, plan, published.SourceSHA256, snajpagentRestartGoalForTransfer(goal, goalCut, op, prior, plan.source))
}

func snajpagentUpdateEnabledRoster(roster *teamruntime.SnajpagentRoster) (*teamruntime.SnajpagentRoster, error) {
	if roster == nil {
		return nil, nil
	}
	if roster.RoomIRC == nil || roster.RoomIRC.State != "enabled" && roster.RoomIRC.State != "closing" {
		return nil, sessionlaunch.ErrHeld
	}
	frozen, room := *roster, *roster.RoomIRC
	room.State, frozen.RoomIRC = "enabled", &room
	return &frozen, nil
}

func snajpagentRestartCurrent(got hostcontroller.HostObservation, err error, target sessionlifecycle.StopTarget,
	stopping bool, boot string,
) (running bool, _ error) {
	sameBoot := boot != "" && boot == target.Invocation.BootID
	if sameBoot && err == nil && got.InvocationRef == target.Invocation && got.ErrorCode == "" &&
		got.Outcome == hostcontroller.Running && got.MainPID > 0 {
		return true, nil
	}
	if stopping && boot != "" && err == nil && snajpagentArchiveHostStopped(got, target) {
		return false, nil
	}
	if stopping && sameBoot && got.RequestRef == target.Invocation.RequestRef && got.Outcome == hostcontroller.Unknown &&
		(got.ErrorCode == "current_invocation_unproved" || got.ErrorCode == "instance_busy") {
		// The recorded Stop can still be deactivating. DrainUpdate rechecks
		// the exact root receipt and never treats this outcome as stopped.
		return false, nil
	}
	return false, errors.Join(err, sessionlaunch.ErrHeld)
}

func (a *snajpagentColdAdmission) openUpdateSource(ctx context.Context, link sessionlaunch.ManagedUpdateResumeLink) (
	snajpagentColdSource, sessionlaunch.LeadCustody, error,
) {
	var zero sessionlaunch.LeadCustody
	source, err := readSnajpagentTransferSource(ctx, a.scope, link.OperationID, link.SourceSHA256, true)
	if err != nil || source.ReceiptID != a.receipt.ReceiptID || source.ReceiptSHA256 != a.proof.ExpectedReceiptSHA256 ||
		source.cut().BindingSHA256 != inputdelivery.Digest(a.original.Binding) || !source.matchesRoster(a.roster) {
		return snajpagentColdSource{}, zero, sessionlaunch.ErrHeld
	}
	op, found, err := readSnajpagentUpdateReceipt(a.scope)
	if err != nil || !found || op.Options.JournalID != link.OperationID || op.Options.TargetID != source.UpdateTargetID ||
		op.Phase != "stopping" || !op.Options.JournalExpected ||
		op.Options.JournalEvidence != snajpagentUpdateSourceAdmissionSHA256(source) {
		return snajpagentColdSource{}, zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	prior, err := a.controller.UpdateLead(ctx, a.original, link)
	if err != nil || a.check(ctx) != nil {
		return snajpagentColdSource{}, zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	return source, prior, nil
}

// Check replay coverage for every seat before draining any owner.
func (services snajpagentArchiveServices) checkUpdateModels(launch supervisor.WorkerLaunchProjection) error {
	if services.restartVerifier == "" {
		return nil
	}
	rows, err := supervisor.ReadTeamModels(filepath.Dir(filepath.Dir(services.restartVerifier)))
	if err != nil {
		return err
	}
	if rows == nil && launch.Native.ConfigDigest != launch.Request.ConfigDigest {
		return sessionlaunch.ErrHeld
	}
	_, err = rows.Expand(launch.NativeConfig)
	return err
}

// The budget pass uses the live, authenticated file identities and reserves
// space for every eventual stopped writer and full continuation.
func (s *Server) preflightSnajpagentUpdate(ctx context.Context, a *snajpagentColdAdmission,
	options SnajpagentArchivePreflightOptions, host *hostcontroller.Controller, lead sessionlaunch.LeadCustody, target string,
) ([]ownerlaunch.StoppedJournalSnapshot, error) {
	app := lead.Spec.Descriptor.AppStorePath
	if s.requireSnajpagentWriter(ctx, app) != nil || s.config.SnajpagentNew.CheckUpdate(ctx, app, target) != nil ||
		a.check(ctx) != nil || lead.Running.BootID != s.snajpagentRecoveryBoot() {
		return nil, sessionlaunch.ErrHeld
	}
	var team *snajpagentArchiveCohortPreflight
	if a.roster != nil {
		current, err := snajpagentUpdateRoomBinding(a.teams, *a.roster)
		if err != nil || current.RoomIRC.State != "enabled" && (current.RoomIRC.State != "closing" || current.RoomIRC.Recovery != nil) {
			return nil, errors.Join(err, sessionlaunch.ErrHeld)
		}
		team = &snajpagentArchiveCohortPreflight{}
	}
	sample, err := preflightSnajpagentArchiveCommand(ctx, options, team, nil)
	if snajpagentRestartPreflightRace(err) && a.check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	if err != nil || sample.Owner != lead.Owner || sample.Target.Invocation != lead.Running.InvocationRef {
		return nil, errors.Join(err, sessionlaunch.ErrHeld)
	}
	cuts := []ownerlaunch.StoppedJournalSnapshot{sample.Journal}
	if team != nil && (team.cohort.RoomIRC == nil || !reflect.DeepEqual(team.cohort.RoomIRC, a.roster.RoomIRC) ||
		team.cohort.RosterSHA256 != inputdelivery.Digest(a.roster) || !team.cohort.matchesRoom(SnajpagentArchiveRecord{Sample: sample})) {
		return nil, sessionlaunch.ErrHeld
	}
	if team != nil {
		for _, member := range team.cohort.Members {
			cuts = append(cuts, member.Sampled)
		}
	}
	current, err := host.InspectCurrent(ctx, lead.Running.InvocationRef)
	if err != nil {
		return nil, errors.Join(err, sessionlaunch.ErrHeld)
	}
	if _, _, err := observeSnajpagentRunningOwner(ctx, host, lead, current); err != nil {
		return nil, err
	}
	if err := s.checkSnajpagentUpdateCapacity(ctx, a, lead, sample, team, target, options.OperationID); err != nil {
		return nil, err
	}
	return cuts, ctx.Err()
}

func snajpagentUpdateAdmissionSHA256(target, operation string, predecessor hostcontroller.InvocationRef,
	cuts []ownerlaunch.StoppedJournalSnapshot,
) string {
	// The admitted Queue at this frontier is always empty and disarmed.
	// The journal hash binds earlier enqueue, edit and cancellation records.
	return inputdelivery.Digest([]any{"snajpagent-restart-stop-cut-v1", target, operation, predecessor, cuts, false})
}

func snajpagentUpdateSourceAdmissionSHA256(source snajpagentColdSource) string {
	cut := source.cut()
	cuts := []ownerlaunch.StoppedJournalSnapshot{cut.Lead.Journal}
	for _, member := range cut.Members {
		cuts = append(cuts, member.Journal)
	}
	return snajpagentUpdateAdmissionSHA256(source.UpdateTargetID, source.operationID(), source.Update.Predecessor, cuts)
}

// Recheck the same owner and exact replayed cut at final admission.
func verifySnajpagentRestartBoundary(ctx context.Context, snapshot ownerlaunch.JournalSnapshot, group string,
	check func(context.Context) error, teamReplay bool, relay snajpagentRestartRelay,
) error {
	return verifySnajpagentRestartOwnerCut(ctx, snapshot, group, check, teamReplay, relay, nil)
}

func verifySnajpagentRestartOwnerCut(ctx context.Context, snapshot ownerlaunch.JournalSnapshot, group string,
	check func(context.Context) error, teamReplay bool, relay snajpagentRestartRelay, checkState func(*sessionview.Client, sessionview.State) error,
) (result error) {
	client, peer, err := ownerlaunch.ConnectView(ctx, snapshot.Dotdir, snapshot.Executable, snapshot.Owner, group)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, client.Close()) }()
	state, err := client.NextState(ctx)
	want := sessionview.DirectWatermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256}
	if err := errors.Join(peer(ctx), check(ctx), err); err != nil {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	if !client.Supports(sessionview.SnapshotReadyCapability) || !client.Supports(sessionview.UpdateDrainCapability) {
		return errSnajpagentRestartUnsupportedSeat
	}
	if state.Active && state.ActiveTurnID != "" {
		return sessionview.ErrSnapshotBusy
	}
	if state.Sequence > want.Sequence && state.End > want.End {
		return ownerlaunch.ErrJournalBoundaryChanged
	}
	if sessionview.DirectWatermark(snajpagentStopBound(state)) != want || state.Active || state.ActiveTurnID != "" || state.ActiveGoals.ActiveGoalCount != 0 {
		return sessionlaunch.ErrHeld
	}
	if checkState != nil {
		if err := checkState(client, state); err != nil {
			return err
		}
	}
	if err := verifySnajpagentRestartQueue(ctx, client, want); err != nil {
		return err
	}
	proofErr := proveSnajpagentRestartQuiescence(ctx, client, state)
	if err := errors.Join(peer(ctx), check(ctx)); err != nil {
		return err
	}
	return relay[snapshot.Owner].observe(snajpagentRestartSnapshotResult(proofErr, teamReplay), state)
}

func snajpagentRestartPreflightRace(err error) bool {
	return snajpagentRestartWorkChanged(err) || errors.Is(err, ownerlaunch.ErrJournalBoundaryChanged)
}

func (s *Server) recheckSnajpagentUpdateAdmission(ctx context.Context, cuts []ownerlaunch.StoppedJournalSnapshot, group string,
	check func(context.Context) error, checkState snajpagentRestartStateCheck, routes []stop.RoomCloseRoute, relay snajpagentRestartRelay,
) error {
	if len(cuts) == 0 || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	for i, cut := range cuts {
		observed, state, err := ownerlaunch.SnapshotLiveTransferJournal(ctx, cut.Dotdir, cut.Executable, cut.Owner, group)
		if err != nil || observed.Directory != cut.Directory || observed.Journal != cut.Journal || observed.Lock != cut.Lock ||
			check(ctx) != nil || ownerlaunch.VerifyDetached(ctx, cut.Dotdir, cut.Executable, cut.Owner) != nil {
			return sessionlaunch.ErrHeld
		}
		if state.Active {
			return sessionview.ErrSnapshotBusy
		}
		if observed != cut {
			if observed.Sequence > cut.Sequence && observed.End > cut.End {
				return ownerlaunch.ErrJournalBoundaryChanged
			}
			return sessionlaunch.ErrHeld
		}
		if err := verifySnajpagentRestartOwnerCut(ctx, cut.JournalSnapshot, group, check, routes != nil && len(s.config.SnajpagentNew.UpdateSources) != 0, relay, func(client *sessionview.Client, state sessionview.State) error {
			var route *stop.RoomCloseRoute
			if routes != nil {
				route = &routes[i]
			}
			return checkState(ctx, i, client, state, route)
		}); err != nil {
			return err
		}
	}
	return check(ctx)
}

func (s *Server) checkSnajpagentUpdateCapacity(ctx context.Context, a *snajpagentColdAdmission, lead sessionlaunch.LeadCustody,
	sample SnajpagentArchiveSample, team *snajpagentArchiveCohortPreflight, target, operation string,
) error {
	const longestRevision = ".18446744073709551615.18446744073709551615.18446744073709551615.999999999"
	auth := ""
	if lead.Spec.Worker.NativeDirect || lead.Spec.Worker.NativeTeamFallback || lead.Spec.Worker.AllowPrimarySelection {
		auth = strings.Repeat("a", 32) + longestRevision
	}
	cut, err := encodeSnajpagentResumeCut(sample.Journal, sample.InitialSequence, sample.InitialRequestID, sessionview.StartupAnchor{}, auth)
	if err != nil {
		return err
	}
	plan := snajpagentColdPlan{source: snajpagentColdSource{Update: &sessionlaunch.ManagedUpdateResumeSource{TargetApp: target}},
		lead: snajpagentColdWriter{cut: cut, seal: sessionlaunch.SealedResumeWriter{
			Worker: sample.Worker, Journal: sample.Journal, ReadySHA256: sample.ReadySHA256,
		}}}
	if team != nil {
		plan.cohort = &sessionlaunch.ManagedResumeCohort{BindingSHA256: sample.Target.BindingDigest, RosterSHA256: team.cohort.RosterSHA256}
		for _, member := range team.cohort.Members {
			seal := sessionlaunch.SealedResumeWriter{Worker: member.Worker, Journal: member.Sampled, ReadySHA256: member.ReadySHA256}
			launch, err := supervisor.ReadWorkerLaunch(lead.Spec.InstanceDirectory, lead.Supervisor, member.Worker.Worker,
				member.Sampled.Owner, member.Sampled.Executable, s.config.SnajpagentNew.AuthDirectory)
			if err != nil || launch.Predecessor != member.Worker {
				return sessionlaunch.ErrHeld
			}
			cut, err := encodeSnajpagentResumeCut(member.Sampled, member.FirstInput.Sequence, member.FirstInput.RequestID, member.Startup, auth)
			if err != nil {
				return err
			}
			startup := member.Startup
			plan.cohort.Members = append(plan.cohort.Members, sessionlaunch.ManagedResumeMemberSpec{
				Request:    coldWorkerRequest(launch.Request, snajpagentColdWriter{cut: cut, seal: seal}, coldRequestID(operation, launch.Request.Member)),
				FirstInput: member.FirstInput, Startup: &startup,
			})
		}
	}
	link := sessionlaunch.ManagedColdResumeLink{OperationID: operation, SourceSHA256: strings.Repeat("a", 64)}
	if err := a.controller.CheckManagedUpdateCapacity(ctx, lead, plan.request(lead, link)); err != nil {
		return fmt.Errorf("%w: restart continuation capacity: %v", sessionlaunch.ErrHeld, err)
	}
	return ctx.Err()
}
