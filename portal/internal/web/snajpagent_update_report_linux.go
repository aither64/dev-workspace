//go:build linux

package web

import (
	"context"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// This check is used only under the existing runtime SH by Report. The
// approved Full→Codex report supplies authority separately. The final census
// and Stop each keep runtime EX.
type snajpagentUpdateReportGrace struct {
	receipt  lifecycleOperation
	started  time.Time
	deadline time.Time
}

func (g *snajpagentUpdateReportGrace) check(scope SnajpagentReceiptScope) error {
	current, exists, err := readSnajpagentUpdateReceipt(scope)
	if err != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if !exists || !restartUpdateUnresolved(current) {
		if g.receipt.ReceiptID != "" {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return nil
	}
	if current.State != "running" || current.Phase != "starting" ||
		current.Options.JournalExpected || current.Options.JournalEvidence != "" ||
		current.Error != "" || current.FinishedAt != "" || current.UpdateRetryable {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if current.Options.SessionTargetID != restartUpdateTrackingTarget(scope.Workspace, scope.Slug) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if g.receipt.ReceiptID == "" {
		now := time.Now()
		deadline, err := snajpagentRestartWaitUntil(current.StartedAt, now)
		if err != nil || !now.Before(deadline) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		g.receipt, g.deadline = current, deadline
		g.started = deadline.Add(-snajpagentRestartGrace)
	} else if !sameRunningSnajpagentRestart(current, g.receipt) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if !time.Now().Before(g.deadline) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return nil
}

func (s *Server) checkSnajpagentUpdateReportTarget(ctx context.Context, op *SnajpagentTeamScope) error {
	installed := s.config.SnajpagentNew
	if installed == nil || installed.UpdateWriter == nil || installed.CheckUpdate == nil ||
		!snajpagentUpdatePackageRoot(installed.UpdateWriter.PackageRoot) ||
		op.Roster == nil || op.Roster.RoomIRC == nil || op.Roster.RoomIRC.State != "enabled" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(op.config.Scope)
	lead, target := op.Custody, installed.UpdateWriter.PackageRoot
	if err != nil || !snajpagentRestartShape(receipt, lead, true) ||
		!matchesSnajpagentFullLifecycleRoster(receipt, *op.Roster) ||
		snajpagentUpdateTargetDigest(receipt.ReceiptID, planDigest(string(raw)), lead, op.Roster, target) != op.reportGrace.receipt.Options.TargetID {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return s.checkSnajpagentGracefulRestart(ctx, lead.Spec.Descriptor.AppStorePath, target)
}

// The serving portal must still own the running attempt. On startup and
// uncertain publication it can project a durable running receipt as paused.
func (g *snajpagentUpdateReportGrace) checkGrant(live lifecycleOperation, grantAt time.Time) error {
	if !sameRunningSnajpagentRestart(live, g.receipt) || live.Error != "" || live.FinishedAt != "" || live.UpdateRetryable ||
		grantAt.IsZero() || !grantAt.Before(g.started) || !time.Now().Before(g.deadline) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return nil
}
