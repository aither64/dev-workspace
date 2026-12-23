package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

// snajpagentReleasedResumePredecessor derives the private native argument
// from the exact selected issue. The caller retains independent authority
// over progress, the stopped pin proof, and the current installed app.
func snajpagentReleasedResumePredecessor(ctx context.Context, selected sessionlaunch.ReleasedRecovery,
	progress sessionlaunch.ManagedResumeProgress, host supervisor.Observation, request supervisor.WorkerRequest,
	seal sessionlaunch.SealedResumeWriter, authRevision string, check func(context.Context) error,
) (string, error) {
	arm := progress.Request
	writers := selected.Writers
	app := selected.Source.TargetApp
	if check == nil || check(ctx) != nil || selected.Arm.Request.Recovery == nil || app == "" ||
		arm.Recovery != nil || (arm.Cold == nil) == (arm.Archive == nil) || arm.Cohort == nil ||
		progress.Supervisor != host || arm.Spec.Descriptor != host.Descriptor || host.Descriptor.AppStorePath != app ||
		host.Descriptor.ReplacesRequestID != seal.Worker.Host.Descriptor.RequestID ||
		seal.Worker.Host.Descriptor.AppStorePath != app || host.BootID == "" || host.InvocationID == seal.Worker.Host.InvocationID ||
		(arm.Cold != nil && host.BootID == seal.Journal.Owner.BootID) {
		return "", sessionlaunch.ErrHeld
	}
	if request.Action != supervisor.WorkerResume || request.NativeDirect || !request.NativeTeamFallback ||
		request.ManagedResume.RecoveryOperation != "" || !request.IRCControl || request.HostContextSHA256 == "" ||
		request.ManagedResume.Predecessor != seal.Worker || request.ManagedResume.Owner != seal.Journal.Owner ||
		request.ManagedResume.ReadySHA256 != seal.ReadySHA256 || writers.Owner != seal.Journal.Owner {
		return "", sessionlaunch.ErrHeld
	}
	intervals, err := writers.ReleasedIntervals()
	if err != nil {
		return "", err
	}
	last := intervals[len(intervals)-1]
	if last.Outgoing == nil || *last.Outgoing != seal.Journal || last.Worker != seal.Worker.Worker ||
		last.Supervisor != seal.Worker.Host {
		return "", sessionlaunch.ErrHeld
	}
	var startup sessionview.StartupAnchor
	if request.Member == "lead" {
		ref, err := supervisor.LeadStageRef(host, request)
		if err != nil || progress.Phase != sessionlaunch.WorkerIssued || progress.Worker != ref ||
			arm.Spec.Worker != request || request.IRCStartupPeer || !request.FixedPrimarySelection || writers.Startup != nil {
			return "", sessionlaunch.ErrHeld
		}
	} else {
		// Exactly the last reserved member is eligible. A previously Ready
		// member is only an Inspect target even if its old cut still exists.
		index := len(progress.MemberReady)
		ref, err := supervisor.MemberStageRef(host, request)
		if err != nil || progress.Phase != sessionlaunch.LeadProved || !request.IRCStartupPeer ||
			len(progress.Members) != index+1 || index >= len(arm.Cohort.Members) ||
			progress.Members[index] != ref || arm.Cohort.Members[index].Request != request ||
			writers.Startup == nil || arm.Cohort.Members[index].Startup == nil ||
			*arm.Cohort.Members[index].Startup != *writers.Startup {
			return "", sessionlaunch.ErrHeld
		}
		startup = *writers.Startup
	}
	cut, err := encodeSnajpagentResumeCut(seal.Journal, writers.FirstInput.Sequence, writers.FirstInput.RequestID, startup, authRevision)
	if err != nil || request.ManagedResume.Cut != cut || check(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	return seal.Journal.Owner.InstanceID, ctx.Err()
}

func snajpagentReleasedColdLeadAdmission(config SnajpagentTeamConfig,
) func(context.Context, supervisor.Observation, supervisor.WorkerRequest) (supervisor.MemberLaunchAdmission, error) {
	if !config.ReleasedColdSupervisor {
		return nil
	}
	return func(ctx context.Context, host supervisor.Observation, request supervisor.WorkerRequest) (supervisor.MemberLaunchAdmission, error) {
		lock, err := os.OpenFile(filepath.Join(config.Scope.UserStateRoot, "transition.lock"),
			os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return supervisor.MemberLaunchAdmission{}, err
		}
		if err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
			lock.Close()
			return supervisor.MemberLaunchAdmission{}, err
		}
		proof, err := admitSnajpagentColdWorker(ctx, config, lock, host, request, nil)
		if err != nil || proof.Release == nil || proof.Check == nil {
			lock.Close()
			return supervisor.MemberLaunchAdmission{}, errors.Join(err, sessionlaunch.ErrHeld)
		}
		release := proof.Release
		proof.Release = func() { release(); _ = lock.Close() }
		return proof, nil
	}
}

// releasedColdSeat reopens the exact sealed predecessor and its historical
// handback. The parent still owns the issued stopped cut and its file checks.
func releasedColdSeat(ctx context.Context, a *snajpagentColdAdmission, source snajpagentColdSource, prior sessionlaunch.LeadCustody,
	address string, check func(context.Context) error,
) (sessionlaunch.ReleasedRecovery, error) {
	var zero sessionlaunch.ReleasedRecovery
	if a.roster == nil || source.Released == nil || a.boundaries == nil || a.recovery == nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	archive := sessionlaunch.ManagedResumeArchive(source.Source.Cut)
	proof, err := a.controller.ReadReleasedRecovery(ctx, prior, &archive, a.boundaries)
	if err != nil || proof.Arm.Request.Recovery == nil || *proof.Arm.Request.Recovery != *source.Released ||
		proof.Source.SourceApp != a.original.Spec.Descriptor.AppStorePath ||
		proof.Source.TargetApp != prior.Spec.Descriptor.AppStorePath {
		return zero, sessionlaunch.ErrHeld
	}
	if address != "lead" {
		store, err := openSnajpagentArchiveDelivery(ctx, a.scope, 2, check)
		if err != nil {
			return zero, err
		}
		defer store.Close(context.WithoutCancel(ctx))
		found := false
		for _, member := range a.roster.Members {
			if member.Selection.Address != address {
				continue
			}
			_, _, proof.Writers, err = readSnajpagentCommandMember(ctx, &a.controller, store, *a.roster, prior,
				member, &archive, a.receipt.Request.WholeFork, a.boundaries)
			if err != nil {
				return zero, err
			}
			found = true
			break
		}
		if !found {
			return zero, sessionlaunch.ErrHeld
		}
	}
	return proof, check(ctx)
}

func releasedColdAuthRevision(cut string) string {
	if !ownerlaunch.ResumeCutHasAuthRevision(cut) {
		return ""
	}
	return cut[strings.LastIndexByte(cut, ':')+1:]
}
