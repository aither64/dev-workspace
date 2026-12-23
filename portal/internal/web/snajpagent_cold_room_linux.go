package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

// finishSnajpagentColdRoom retains the caller's creation and runtime fences.
// check revalidates the frozen source and admitted roster. Hold the Team lock
// for the CAS and drop it so the supervisor can independently admit its effects.
func (s *Server) finishSnajpagentColdRoom(ctx context.Context, transition *os.File, a *snajpagentColdAdmission,
	source snajpagentColdSource, link sessionlaunch.ManagedColdResumeLink, successor sessionlaunch.LeadCustody,
	check func(context.Context) error,
) error {
	installed := s.config.SnajpagentNew
	if a == nil || a.roster == nil || source.Room == nil || check == nil || transition == nil ||
		!s.snajpagentTeamPackageAvailable() || installed.GatewayTurns != GatewayTurnsWrite ||
		a.receipt.Request.Team == nil || a.receipt.Request.Team.Preset.CatalogDigest != s.installedTeams.Catalog.CatalogDigest {
		return sessionlaunch.ErrHeld
	}
	authority := func(ctx context.Context) error {
		if !sameSnajpagentHistoryLock(transition, filepath.Join(a.scope.UserStateRoot, "transition.lock")) {
			return sessionlaunch.ErrHeld
		}
		if err := check(ctx); err != nil {
			return err
		}
		return installed.CheckTeam(ctx)
	}
	if err := authority(ctx); err != nil {
		return err
	}
	room, err := func() (teamruntime.SnajpagentIRCRoom, error) {
		var zero teamruntime.SnajpagentIRCRoom
		unlock, err := a.teams.LockOperation(ctx, a.scope.Slug)
		if err != nil {
			return zero, err
		}
		defer unlock()
		saved, _, err := a.openSource(ctx, link)
		if err != nil || !reflect.DeepEqual(saved, source) || authority(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		next, grant, err := proveSnajpagentColdRoom(ctx, a, source, link, successor, nil, authority)
		if err != nil {
			return zero, err
		}
		if source.Released != nil {
			check := authority
			if a.roster.RoomIRC != nil && a.roster.RoomIRC.SupervisorSHA256 == source.Room.SupervisorSHA256 {
				check = func(ctx context.Context) error {
					if err := authority(ctx); err != nil {
						return err
					}
					return CheckSnajpagentRoomRecoveryCohort(ctx, successor, grant, installed.AuthDirectory)
				}
				if err := check(ctx); err != nil {
					return zero, err
				}
				beforePolicy := func(ctx context.Context) error {
					if err := check(ctx); err != nil {
						return err
					}
					aware, err := a.teams.LoadSnajpagentRoomRecovery(a.scope.Slug)
					if err != nil || aware.RoomIRC == nil || inputdelivery.Digest(aware) != inputdelivery.Digest(*a.roster) {
						return sessionlaunch.ErrHeld
					}
					if _, ok := releasedColdRoomRetirement(aware.RootCreationID, source.frozenRoom(), *aware.RoomIRC); !ok {
						return sessionlaunch.ErrHeld
					}
					return ctx.Err()
				}
				if err := restoreSnajpagentReleasedColdGoalPolicy(ctx, a, source, link, successor, beforePolicy, installed.CheckGoalPolicy); err != nil {
					return zero, err
				}
			}
			return publishSnajpagentReleasedColdRoom(ctx, a, source, next, check)
		}
		return next, publishSnajpagentColdRoom(ctx, a.teams, a.roster, *source.Room, next, authority)
	}()
	if err != nil {
		return err
	}
	config := SnajpagentTeamConfig{Scope: a.scope, HostStateRoot: installed.HostStateRoot}
	return reconcileSnajpagentColdRoom(ctx, authority, func(statusOnly bool) error {
		return exchangeSnajpagentIRCRoom(ctx, config, installed.HostHelper, successor, room, statusOnly)
	})
}

func publishSnajpagentColdRoom(ctx context.Context, store *teamruntime.Store, roster *teamruntime.SnajpagentRoster,
	old, next teamruntime.SnajpagentIRCRoom, check func(context.Context) error,
) error {
	steps, ok := snajpagentColdRoomSteps(old, *roster.RoomIRC, next)
	if !ok {
		return sessionlaunch.ErrHeld
	}
	for _, room := range steps {
		current, err := store.WriteSnajpagentIRCRoom(ctx, *roster, room, check)
		if err != nil {
			return err
		}
		*roster = current
	}
	return check(ctx)
}

func snajpagentColdRoomSteps(old, current, next teamruntime.SnajpagentIRCRoom) ([]teamruntime.SnajpagentIRCRoom, bool) {
	if old.State != "enabled" || next.State != "enabled" || next.Endpoint != old.Endpoint ||
		next.Generation == old.Generation || next.SupervisorSHA256 == old.SupervisorSHA256 {
		return nil, false
	}
	if reflect.DeepEqual(current, next) {
		return nil, true
	}
	closing, revoked := old, old
	closing.State, revoked.State = "closing", "revoked"
	switch {
	case reflect.DeepEqual(current, old):
		return []teamruntime.SnajpagentIRCRoom{closing, revoked, next}, true
	case reflect.DeepEqual(current, closing):
		return []teamruntime.SnajpagentIRCRoom{revoked, next}, true
	case reflect.DeepEqual(current, revoked):
		return []teamruntime.SnajpagentIRCRoom{next}, true
	default:
		return nil, false
	}
}

func reconcileSnajpagentColdRoom(ctx context.Context, check func(context.Context) error, exchange func(statusOnly bool) error) error {
	if err := check(ctx); err != nil {
		return err
	}
	if err := exchange(true); err == nil {
		return check(ctx)
	}
	if err := check(ctx); err != nil {
		return err
	}
	issueErr := exchange(false)
	if issueErr == nil {
		return check(ctx)
	}
	if err := check(ctx); err != nil {
		return errors.Join(issueErr, err)
	}
	// The same supervisor records each command before issue. A lost RUN
	// reply can be confirmed by Status without issuing another command.
	if err := exchange(true); err != nil {
		return errors.Join(issueErr, err)
	}
	return check(ctx)
}

func proveSnajpagentColdRoom(ctx context.Context, a *snajpagentColdAdmission, source snajpagentColdSource,
	link sessionlaunch.ManagedColdResumeLink, successor sessionlaunch.LeadCustody, resume *sessionlaunch.ManagedResumeRecord, check func(context.Context) error,
) (teamruntime.SnajpagentIRCRoom, supervisor.IRCRoomGrant, error) {
	var zero teamruntime.SnajpagentIRCRoom
	var empty supervisor.IRCRoomGrant
	if a.roster == nil || source.Room == nil || !source.matchesRoster(a.roster) ||
		!snajpagentFixedIRCWorker(successor.Spec.Worker) || successor.Supervisor.BootID != source.Source.Host.CurrentBootID ||
		successor.Running.BootID != source.Source.Host.CurrentBootID ||
		successor.Supervisor.Descriptor.ReplacesRequestID != source.Source.Host.Predecessor.RequestID ||
		source.Source.Host.Predecessor.BootID == source.Source.Host.CurrentBootID || check(ctx) != nil {
		return zero, empty, sessionlaunch.ErrHeld
	}
	if resume == nil {
		var err error
		resume, err = a.controller.CompletedResume(ctx, successor)
		if err != nil {
			return zero, empty, sessionlaunch.ErrHeld
		}
	}
	if resume == nil || resume.Phase != sessionlaunch.Ready || resume.Request.Cold == nil ||
		*resume.Request.Cold != link || resume.Request.Cohort == nil ||
		resume.Request.Cohort.RosterSHA256 != source.RosterSHA256 ||
		resume.Request.Cohort.BindingSHA256 != source.Source.Cut.BindingSHA256 {
		return zero, empty, sessionlaunch.ErrHeld
	}
	var grant supervisor.IRCRoomGrant
	var err error
	if source.Released != nil {
		grant, err = snajpagentReleasedColdRoomOwners(ctx, a, source, successor, check)
	} else {
		grant, err = snajpagentLifecycleRoomOwners(ctx, a.scope, successor, *a.roster, check, nil)
	}
	if err != nil {
		return zero, empty, err
	}
	room, err := newSnajpagentIRCRoom(*a.roster, successor.Supervisor, grant)
	return room, grant, err
}

// trySnajpagentColdRoom borrows only the existing cold recovery exclusions.
// After a cold arm is found, any failed proof holds that request.
func trySnajpagentColdRoom(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, issue func(supervisor.IRCRoomGrant) error,
) (bool, error) {
	if issue == nil || config.Catalog == nil || !config.Catalog.FullExecutionAccess() ||
		wire.Operation != supervisor.IRCRoomAttach && wire.Operation != supervisor.IRCRoomRun && wire.Operation != supervisor.IRCRoomStatus {
		return false, nil
	}
	found := false
	err := withSnajpagentColdRoomFence(ctx, config, host, wire, func(scope SnajpagentReceiptScope, check func(context.Context) error) error {
		store, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
		if err != nil {
			return err
		}
		unlock, err := store.LockOperationShared(ctx, scope.Slug)
		if err != nil {
			return err
		}
		defer unlock()
		a, err := openSnajpagentColdCommandAdmission(ctx, scope, check, config.CheckReleasedRecovery)
		if err != nil {
			return err
		}
		link, phase, present, err := a.controller.CurrentColdLink(ctx, a.original)
		found = present
		if err != nil || !found || phase != sessionlaunch.Ready ||
			a.receipt.Request.Team == nil || a.receipt.Request.Team.Preset.CatalogDigest != config.Catalog.CatalogDigest {
			return sessionlaunch.ErrHeld
		}
		a.boundaries = snajpagentCommandBoundaries(config.RecoveryWriterBoundaries, scope, a.proof.ExpectedReceiptSHA256, a.check)
		source, _, err := a.openSource(ctx, link)
		if err != nil {
			return err
		}
		successor, completed, err := openSnajpagentLeadCustodyWithResume(ctx, scope, a.original.Binding, a.admit, false,
			a.verifyTeam, snajpagentColdReceiptSupported, snajpagentForkPeerStartup{}, a.recovery)
		if err != nil || completed == nil || successor.Supervisor != host {
			return sessionlaunch.ErrHeld
		}
		// The arm is from this custody open under the same fences. Subsequent
		// packet admissions reopen it independently.
		room, grant, err := proveSnajpagentColdRoom(ctx, a, source, link, successor, completed, a.check)
		if err != nil {
			return sessionlaunch.ErrHeld
		}
		if source.Released != nil {
			aware, err := a.teams.LoadSnajpagentRoomRecovery(scope.Slug)
			if err != nil || config.checkRoomRecovery == nil || aware.RoomIRC == nil ||
				aware.RoomIRC.State != "enabled" || aware.RoomIRC.Recovery == nil ||
				aware.RoomIRC.Recovery.Epoch != 1 || !releasedRoomDesired(aware.RootCreationID, *aware.RoomIRC) ||
				!bindSnajpagentRoomEpoch(aware, host, &grant) {
				return sessionlaunch.ErrHeld
			}
			room = *aware.RoomIRC
		} else if !reflect.DeepEqual(a.roster.RoomIRC, &room) {
			return sessionlaunch.ErrHeld
		}
		if !matchesSnajpagentColdRoomWire(room, wire) {
			return sessionlaunch.ErrHeld
		}
		if wire.Operation == supervisor.IRCRoomRun && successor.Spec.Worker.NativeDirect &&
			(config.CheckDirectProviderMenu == nil || config.CheckDirectProviderMenu(ctx) != nil) {
			return sessionlaunch.ErrHeld
		}
		if err := a.check(ctx); err != nil {
			return err
		}
		return issue(grant)
	})
	return found, err
}

func withSnajpagentColdRoomFence(ctx context.Context, config SnajpagentTeamConfig, host supervisor.Observation,
	wire supervisor.IRCWireRequest, run func(SnajpagentReceiptScope, func(context.Context) error) error,
) error {
	return withSnajpagentLifecycleRoom(ctx, config, host, wire, true, true, func(scope SnajpagentReceiptScope, runtimeCheck func(context.Context) error) error {
		path := filepath.Join(config.AuthorityDir, scope.Slug+".creation.lock")
		creation, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		defer creation.Close()
		check := func(ctx context.Context) error {
			if !sameSnajpagentHistoryLock(creation, path) ||
				!errors.Is(unix.Flock(int(creation.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) {
				return sessionlaunch.ErrHeld
			}
			return runtimeCheck(ctx)
		}
		if err := check(ctx); err != nil {
			return err
		}
		return run(scope, check)
	})
}

func matchesSnajpagentColdRoomWire(room teamruntime.SnajpagentIRCRoom, wire supervisor.IRCWireRequest) bool {
	if room.State != "enabled" || room.Generation != wire.Generation {
		return false
	}
	switch wire.Operation {
	case supervisor.IRCRoomRun, supervisor.IRCRoomStatus:
		return wire.Member == ""
	case supervisor.IRCRoomAttach:
		for _, owner := range room.Owners {
			if owner.Address != "lead" && owner.Address == wire.Member {
				return true
			}
		}
	}
	return false
}
