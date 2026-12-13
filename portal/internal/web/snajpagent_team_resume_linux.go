//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// checkSnajpagentLeadResumeIRC admits the inert descriptor on the already
// issued lead replacement. Its original lifecycle caller owns runtime EX.
func checkSnajpagentLeadResumeIRC(ctx context.Context, config SnajpagentTeamConfig, transition *os.File,
	host supervisor.Observation, request supervisor.WorkerRequest,
) error {
	scope := config.Scope
	scope.Slug = host.Descriptor.Slug
	if !scope.valid() || config.Check == nil || request.Member != "lead" || request.ManagedResume.IsZero() || !request.IRCControl ||
		host.Descriptor.ReplacesRequestID == "" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	journal, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
	if err != nil || journal == nil || journal.Operation != "revive" || journal.Phase != "runtime_starting" || journal.ManagedRevive == nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	runtimePath := filepath.Join(config.AuthorityDir, scope.Slug+".lock")
	runtime, err := os.OpenFile(runtimePath, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	defer runtime.Close()
	roster := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace), scope.Slug+".json")
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || !sameSnajpagentHistoryLock(runtime, runtimePath) ||
			!errors.Is(unix.Flock(int(runtime.Fd()), unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) ||
			config.Check(ctx, transition, true) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		current, err := session.PendingLifecycleProgress(scope.Workspace, scope.Slug)
		if err != nil || current == nil || current.JournalID != journal.JournalID || current.Evidence != journal.Evidence ||
			current.Operation != journal.Operation || current.Phase != journal.Phase ||
			session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if _, err := os.Lstat(roster); !errors.Is(err, os.ErrNotExist) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return ctx.Err()
	}
	if check(ctx) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	archive, _, err := readSnajpagentArchivedRecord(scope, journal.ManagedRevive.ArchiveOperation)
	if err != nil || archive.Phase != "drained" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	digest, err := snajpagentArchiveDigest(archive)
	cut, cutErr := snajpagentManagedResumeCut(archive, request.AllowPrimarySelection)
	if err != nil || cutErr != nil || digest != journal.ManagedRevive.ArchiveSHA256 || request.ManagedResume.Cut != cut ||
		archive.Sample.Owner != request.ManagedResume.Owner || archive.Sample.Worker != request.ManagedResume.Predecessor {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	sample := archive.Sample
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil {
			return SnajpagentReceiptAdmission{}, teamruntime.ErrSnajpagentTeamHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: epoch,
			ExpectedReceiptID: sample.ReceiptID, ExpectedReceiptSHA256: sample.ReceiptSHA256}, err
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	predecessor, err := openSnajpagentReadyLead(ctx, scope, binding, admit, true)
	if err != nil || !predecessor.Spec.Worker.IRCControl || predecessor.Owner != sample.Owner ||
		predecessor.Worker != sample.Worker.Worker || predecessor.Input.RequestID != sample.InitialRequestID ||
		predecessor.Input.Sequence != sample.InitialSequence {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	controller := sessionlaunch.Controller{Bindings: bindings,
		Admit: func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
			if ref != sample.Target.Session || id != sample.ReceiptID {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			return check(ctx)
		}}
	progress, found, err := controller.InspectManagedResume(ctx, predecessor, journal.JournalID)
	ref, refErr := supervisor.LeadStageRef(host, request)
	if err != nil || refErr != nil || !found || progress.Phase != sessionlaunch.WorkerIssued || progress.Supervisor != host ||
		progress.Worker != ref || progress.Request.Spec.Worker != request || progress.Request.Spec.Descriptor != host.Descriptor {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return check(ctx)
}
