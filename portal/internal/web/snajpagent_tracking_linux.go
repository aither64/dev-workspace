package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentTrackingLocks struct {
	transition    *os.File
	creation      *session.RuntimeLock
	runtime       *session.RuntimeLock
	receiptSHA256 string
}

func (s *Server) finishSnajpagentNewTracking(ctx context.Context, controller *sessionlaunch.Controller, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, progress sessionlaunch.Progress, cause error, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
	if cause != nil || locks.transition == nil {
		return progress, cause
	}
	// Reopen the authoritative continuation and binding after publication.
	// Retained InputProved already includes the exact original native result.
	progress, err := controller.Inspect(spec)
	if err != nil {
		return progress, err
	}
	if err := s.proveSnajpagentReadyInput(receipt, progress); err != nil {
		return progress, err
	}
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	if err := controller.Admit(ctx, ref.Conversation.Session, receipt.ReceiptID); err != nil {
		return progress, err
	}
	if len(receipt.Request.InitialInput.AttachmentIDs) != 0 {
		record, err := s.readManagedPreparation(receipt.Request.PreparationID)
		if err != nil || !record.managedReceipt().sameRequest(receipt) || s.uploadStore == nil {
			return progress, errors.Join(sessionlaunch.ErrHeld, err)
		}
		if err := s.uploadStore.AdoptManagedPreparation(ctx, managedNewFileClaim(record), snajpagentUploadThread(ref.Conversation)); err != nil {
			return progress, err
		}
		if err := controller.Admit(ctx, ref.Conversation.Session, receipt.ReceiptID); err != nil {
			return progress, err
		}
	}
	summary, err := session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
	if err == nil && matchesSnajpagentTracking(summary, receipt, "ready") {
		return progress, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return progress, err
	}
	if err == nil && !matchesSnajpagentTracking(summary, receipt, "prepare") {
		return progress, sessionlaunch.ErrConflict
	}
	return progress, s.writeSnajpagentTracking(ctx, receipt, "ready", locks)
}

func (s *Server) finishSnajpagentForkTracking(ctx context.Context, controller *sessionlaunch.Controller,
	receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, progress sessionlaunch.Progress, cause error,
	locks snajpagentTrackingLocks,
) (sessionlaunch.Progress, error) {
	if cause != nil || locks.transition == nil {
		return progress, cause
	}
	progress, err := controller.Inspect(spec)
	if err != nil {
		return progress, err
	}
	var child string
	if request := receipt.Request.Fork; request != nil {
		child = request.Seed.Child
	} else if role := receipt.Request.WholeFork.role("lead"); role != nil {
		child = role.Ref.Child
	}
	if child == "" || progress.Phase != sessionlaunch.Ready || progress.Binding.Revision != 3 ||
		progress.Lead.SessionID != child || progress.Input != (sessionview.Receipt{}) {
		return progress, sessionlaunch.ErrHeld
	}
	ref := agentbackend.SessionRef{Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Incarnation: receipt.Snajpagent.SessionIncarnation}
	if err := controller.Admit(ctx, ref, receipt.ReceiptID); err != nil {
		return progress, err
	}
	summary, err := session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
	if err == nil && matchesSnajpagentTracking(summary, receipt, "ready") {
		return progress, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return progress, err
	}
	if err == nil && !matchesSnajpagentTracking(summary, receipt, "prepare") {
		return progress, sessionlaunch.ErrConflict
	}
	return progress, s.writeSnajpagentTracking(ctx, receipt, "ready", locks)
}

func (s *Server) proveSnajpagentReadyInput(receipt snajpagentCreationReceipt, progress sessionlaunch.Progress) error {
	issuance, err := s.readSnajpagentInitialInput(receipt)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	return proveSnajpagentReadyInput(receipt, progress, issuance)
}

func proveSnajpagentReadyInput(receipt snajpagentCreationReceipt, progress sessionlaunch.Progress, issuance snajpagentInitialInputIssuance) error {
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	if progress.Phase != sessionlaunch.Ready || progress.Binding.Revision != 3 ||
		!issuance.matches(receipt, progress.Binding, ref) || !snajpagentCommittedInput(progress.Input, ref.OperationID) {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func (s *Server) writeSnajpagentTracking(ctx context.Context, receipt snajpagentCreationReceipt, phase string, locks snajpagentTrackingLocks) error {
	creation, err := locks.creation.DuplicateForChild()
	if err != nil {
		return err
	}
	defer creation.Close()
	runtime, err := locks.runtime.DuplicateForChild()
	if err != nil {
		return err
	}
	defer runtime.Close()

	// The package-private writer is from the exact selected closure verified
	// under the shared transition lock. The public wrapper supplies no lock handoff for this verb.
	commandPackage := s.config.PackageRoot
	if fork := receipt.Request.WholeFork; fork != nil {
		if !s.qualifiedSnajpagentWholeForkWriter(ctx, fork.DestinationApp) {
			return sessionlaunch.ErrHeld
		}
		commandPackage = fork.DestinationApp
	}
	path := filepath.Join(commandPackage, "libexec", "workspace-portal", "dev-session")
	args := []string{"--workspace", receipt.Workspace, "--authority-dir", s.config.AuthorityDir,
		"--transition-lock", s.config.TransitionLock, "--host-profile", s.config.HostProfile,
		"--expected-host-generation", s.config.PackageRoot, "--", "_snajpagent-new-tracking", receipt.Request.Slug, phase}
	command := exec.Command(path, args...)
	command.ExtraFiles = []*os.File{locks.transition, creation, runtime}
	command.Env = append(os.Environ(), "DEV_WORKSPACES_STATE="+s.config.UserStateRoot, "DEV_WORKSPACE_NAME="+receipt.WorkspaceName)
	profile := s.hostProfile
	data, err := json.Marshal(struct {
		ReceiptSHA256 string `json:"receipt_sha256"`
		Profile       []any  `json:"profile"`
	}{locks.receiptSHA256, []any{profile.device, profile.inode, profile.ctimeSec, profile.ctimeNSec, profile.mtimeSec, profile.mtimeNSec, profile.target}})
	if err != nil {
		return err
	}
	command.Stdin = bytes.NewReader(data)
	commandCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stdout, stderr, err := runDevSessionCommand(commandCtx, command)
	if err != nil {
		// The child may have published before an interrupted return. An
		// explicit retry revalidates the same retained records under locks.
		return fmt.Errorf("%w: %w", sessionlaunch.ErrHeld, commandFailure("snajpagent tracking "+phase, stdout, stderr, err))
	}

	summary, err := session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
	if err != nil {
		return err
	}
	if !matchesSnajpagentTracking(summary, receipt, phase) {
		return sessionlaunch.ErrConflict
	}
	return nil
}

// Input has already been accepted. A tracking failure must never turn a
// successful delivery into a request to resubmit the same message.
func (s *Server) continueSnajpagentWork(ref agentbackend.SessionRef) {
	if err := session.ContinueCompletedWork(ref.Workspace, ref.Slug, ref.Incarnation); err != nil && s.config.Logger != nil {
		s.config.Logger.Printf("snajpagent: could not reopen completed work after message admission")
	}
}

func matchesSnajpagentTracking(summary *session.Summary, receipt snajpagentCreationReceipt, phase string) bool {
	return summary.Lifecycle == "active" && matchesSnajpagentCreation(summary, receipt, phase)
}

// Completing work leaves its existing conversation in work/ until archival.
// Existing ready workers can continue. Creation still requires active tracking.
func snajpagentLiveWork(summary *session.Summary) bool {
	return summary != nil && !summary.Archived && summary.Root == "work" &&
		summary.ArchiveOperationID == "" && summary.FinalizedAt == "" &&
		(summary.Lifecycle == "active" || summary.Lifecycle == "complete")
}

func matchesSnajpagentCreation(summary *session.Summary, receipt snajpagentCreationReceipt, phase string) bool {
	want := "creating"
	if phase == "ready" {
		want = "ready"
	}
	request := receipt.Request
	forkedFrom, goalSHA, initialSent := "", planDigest(request.InitialInput.Text), phase == "ready"
	if source := receipt.retainedForkSource(); source != "" {
		forkedFrom, goalSHA, initialSent = source, "", false
	}
	return !summary.Archived && summary.Root == "work" && summary.Workspace == receipt.Workspace &&
		summary.ForkedFrom == forkedFrom && summary.Sensitive == request.Sensitive && summary.Backend != nil &&
		summary.Backend.SessionIncarnation == receipt.Snajpagent.SessionIncarnation &&
		summary.Creation.State == want && summary.Creation.GoalSHA256 == goalSHA &&
		summary.Creation.InitialGoalSent == initialSent
}
