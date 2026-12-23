//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// A persisted Room projection precedes RUN. Observe the actual joined
// supervisor before treating a lost executor reply as a completed restart.
func (s *Server) readSnajpagentUpdateComplete(parent context.Context, scope SnajpagentReceiptScope, operationID, targetID string) (bool, error) {
	if !scope.valid() || !messageDigestPattern.MatchString(operationID) || !messageDigestPattern.MatchString(targetID) {
		return false, sessionlaunch.ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	installed := s.config.SnajpagentNew
	if installed == nil || installed.CheckUpdate == nil || s.config.CheckSnajpagentColdAdmission == nil {
		return false, sessionlaunch.ErrHeld
	}
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		return false, err
	}
	defer unlock()
	runtime, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, scope.Slug)
	if err != nil {
		return false, err
	}
	defer runtime.Close()
	if transition == nil || s.config.CheckSnajpagentColdAdmission(ctx, transition) != nil {
		return false, sessionlaunch.ErrHeld
	}
	check := func(ctx context.Context) error {
		if !sameSnajpagentHistoryLock(transition, s.config.TransitionLock) ||
			s.requireSnajpagentRetainedAuthority(ctx, transition) != nil || installed.CheckHistoryPair == nil ||
			installed.CheckHistoryPair(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		operation, target, err := readSnajpagentUpdatePending(scope)
		if err != nil || operation != operationID || target != targetID {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	a, err := openSnajpagentTransferAdmission(ctx, scope, operationID, check)
	if err != nil {
		return false, err
	}
	link, phase, found, err := a.controller.CurrentUpdateLink(ctx, a.original)
	if err != nil || !found || link.OperationID != operationID {
		return false, err
	}
	if phase != sessionlaunch.Ready && (phase != sessionlaunch.LeadProved || a.roster != nil) {
		return false, nil
	}
	source, prior, err := a.openUpdateSource(ctx, link)
	if err != nil || source.UpdateTargetID != targetID ||
		s.checkSnajpagentGracefulRestart(ctx, source.Update.SourceApp, source.Update.TargetApp) != nil {
		return false, errors.Join(err, sessionlaunch.ErrHeld)
	}
	successor, err := a.openLead(ctx, a.original.Binding, false)
	boot := s.snajpagentRecoveryBoot()
	if err != nil || successor.Spec.Descriptor.AppStorePath != source.Update.TargetApp ||
		successor.Running.BootID != boot {
		return false, errors.Join(err, sessionlaunch.ErrHeld)
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return false, err
	}
	observed, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, successor)
	if err != nil {
		return false, err
	}
	checkReady := func(ctx context.Context) error {
		if installed.CheckUpdate(ctx, source.Update.SourceApp, source.Update.TargetApp) != nil {
			return sessionlaunch.ErrHeld
		}
		return a.check(ctx)
	}
	var enrollment *SnajpagentEnrollmentPin
	if s.installedSnajpagentNeedsEnrollment(a.receipt) {
		enrollment, err = s.openInstalledSnajpagentNewEnrollment(ctx, a.receipt)
		if err != nil || enrollment == nil {
			return false, sessionlaunch.ErrHeld
		}
		defer enrollment.Close()
	}
	checkWriter := func(ctx context.Context) error {
		if enrollment != nil && enrollment.check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return checkReady(ctx)
	}
	seats, err := snajpagentUpdateCohort(source, successor)
	if err != nil {
		return false, err
	}
	roomPhase := snajpagentUpdateBeforeRoom
	if source.Room != nil {
		release, err := a.teams.LockOperationShared(ctx, scope.Slug)
		if err != nil {
			return false, err
		}
		room, _, err := proveSnajpagentTransferRoom(ctx, a, source, link.SourceSHA256, successor, nil, a.check)
		release()
		if err != nil || !reflect.DeepEqual(a.roster.RoomIRC, &room) {
			return false, err
		}
		if err := exchangeObservedSnajpagentIRCRoom(ctx, host, successor, observed, ready, room, true); err != nil {
			return false, checkReady(ctx)
		}
		roomPhase = snajpagentUpdateRoomRunning
	}
	pending, err := readSnajpagentUpdateReleases(ctx, seats,
		func(ctx context.Context, seat snajpagentUpdateSeat, release bool) (sessionview.UpdateResumeStatus, error) {
			return s.visitSnajpagentUpdateSeat(ctx, a.receipt, source, seat, successor.Supervisor.ControlGroup, boot, roomPhase, enrollment, checkWriter, release, nil)
		})
	if err != nil || len(pending) != 0 {
		return false, err
	}
	writers, err := a.controller.ReadUpdateWriterContinuity(ctx, a.original, link)
	if err != nil {
		return false, err
	}
	files := &snajpagentArchiveFiles{epoch: a.proof.DeletionHistorySHA256, storeVersion: installed.deliveryStoreVersion()}
	if err := s.reopenSnajpagentColdFiles(ctx, a, prior, *source.cut(), writers, successor.Owner, files, checkWriter); err != nil {
		return false, err
	}
	if len(files.proofs) != 0 {
		client, peer, err := ownerlaunch.ConnectView(ctx, source.cut().Lead.Journal.Dotdir,
			filepath.Join(source.Update.TargetApp, "bin", "snajpagent"), successor.Owner, successor.Supervisor.ControlGroup)
		if err != nil {
			return false, err
		}
		mount := files.verifyMount(ctx, successor.Owner, func(ctx context.Context) error {
			return errors.Join(peer(ctx), checkWriter(ctx))
		})
		if err := errors.Join(mount, client.Close()); err != nil {
			return false, err
		}
	}
	return true, checkWriter(ctx)
}
