//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// CheckSnajpagentUpdateSupervisor routes the authenticated launch credential
// before Ready. Worker admission still owns the locks and stage checks.
func CheckSnajpagentUpdateSupervisor(ctx context.Context, scope SnajpagentReceiptScope, current supervisor.Descriptor,
	digest string, sources []string, check func(context.Context) error,
) (string, error) {
	if !scope.valid() || check == nil || check(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	receipt, raw, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil || receipt.Request.Kind != "new" || !receipt.hasInitialInput() ||
		receipt.Request.Fork != nil || receipt.Request.WholeFork != nil {
		return "", sessionlaunch.ErrHeld
	}
	proof := SnajpagentReceiptAdmission{ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: planDigest(string(raw)),
		DeletionHistorySHA256: receipt.DeletionHistorySHA256}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || check(ctx) != nil || session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil || epoch != proof.DeletionHistorySHA256 {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return proof, ctx.Err()
	}
	c := snajpagentContinuityController(scope)
	binding, err := c.Bindings.LoadRetained(scope.Slug)
	if err != nil {
		return "", err
	}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return "", err
	}
	var verifyTeam sessionlaunch.TeamBindingRead
	if receipt.Request.Team != nil {
		verifyTeam = func(ctx context.Context, original, current session.BackendBinding) error {
			roster, err := teams.LoadSnajpagent(scope.Slug)
			if err != nil || !matchesSnajpagentFullLifecycleRoster(receipt, roster) || roster.VerifyBinding(original, current) != nil {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
		c.ResumeTeam = &sessionlaunch.ManagedResumeTeamAdmission{Binding: verifyTeam}
	} else if _, err := teams.LoadSnajpagent(scope.Slug); !errors.Is(err, os.ErrNotExist) {
		return "", sessionlaunch.ErrHeld
	}
	lead, err := openSnajpagentLeadCustody(ctx, scope, binding, admit, true, verifyTeam, snajpagentCreationReceipt.hasInitialInput)
	sourceApp := lead.Spec.Descriptor.AppStorePath
	if err != nil || !slices.Contains(sources, sourceApp) || !snajpagentRestartShape(receipt, lead, verifyTeam != nil) {
		return "", sessionlaunch.ErrHeld
	}
	creation := retainedSnajpagentCreationRef(receipt)
	c.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
		if ref != creation.Session || id != creation.ReceiptID {
			return sessionlaunch.ErrHeld
		}
		_, err := admit(ctx, scope)
		return err
	}
	link, direct, err := c.UpdateSupervisorLink(ctx, lead, current, digest)
	if err != nil {
		return "", err
	}
	saved, err := readSnajpagentTransferSource(ctx, scope, link.OperationID, link.SourceSHA256, true)
	if err != nil || saved.ReceiptID != proof.ExpectedReceiptID || saved.ReceiptSHA256 != proof.ExpectedReceiptSHA256 ||
		saved.Update == nil || !slices.Contains(sources, saved.Update.SourceApp) || saved.Update.TargetApp != current.AppStorePath {
		return "", sessionlaunch.ErrHeld
	}
	if direct {
		op, found, err := readSnajpagentUpdateReceipt(scope)
		if err != nil || !found || op.Options.JournalID != link.OperationID || op.Options.TargetID != saved.UpdateTargetID ||
			!op.Options.JournalExpected || op.Options.JournalEvidence != snajpagentUpdateSourceAdmissionSHA256(saved) ||
			op.Phase != "stopping" && op.State != "complete" {
			return "", sessionlaunch.ErrHeld
		}
	}
	if err := c.Admit(ctx, creation.Session, creation.ReceiptID); err != nil {
		return "", err
	}
	return saved.Update.SourceApp, nil
}
