package monitoroperation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
)

func PolicyFromCatalog(packageRoot string, retained, selected *agentteams.Catalog) (UtilityPolicy, error) {
	if retained == nil || selected == nil {
		return UtilityPolicy{}, errors.New("monitoring requires a managed utility policy")
	}
	if err := retained.Validate(); err != nil {
		return UtilityPolicy{}, err
	}
	if err := selected.Validate(); err != nil {
		return UtilityPolicy{}, err
	}
	instructions, err := agentteams.VerificationWatcherInstructions(packageRoot, *retained)
	if err != nil {
		return UtilityPolicy{}, err
	}
	watcher := retained.Utilities.VerificationWatcher
	sandbox := "read-only"
	if watcher.Access == "workspace_write" {
		sandbox = "workspace-write"
	}
	if selected.FullExecutionAccess() {
		sandbox = "danger-full-access"
	}
	return UtilityPolicy{PackageRoot: packageRoot, CatalogDigest: retained.CatalogDigest, NativeName: retained.NativeAgentConfigs.Utilities[0].Name, Model: watcher.Model, Effort: watcher.Effort, Instructions: instructions, Sandbox: sandbox, ApprovalPolicy: "never", MaxConcurrent: watcher.MaxConcurrent}, nil
}

func utilitySettings(op Operation) codex.ThreadSettings {
	p := op.UtilityPolicy
	return codex.ThreadSettings{Model: p.Model, ReasoningEffort: p.Effort, ModelProvider: op.Owner.Provider, ProjectID: op.Launch.ProjectID, Policy: codex.ThreadPolicy{DeveloperInstructions: p.Instructions, Sandbox: p.Sandbox, ApprovalPolicy: p.ApprovalPolicy}}
}

func initialLaunch(op Operation, command string) Launch {
	source, _ := json.Marshal(op.Source)
	task := `Observe the exact existing CI run in Source. Never start or rerun CI.`
	if op.Source.Kind == "local" && command != "" {
		task = sourceInstruction + command + `

Run Source.argv exactly once in Source.cwd through the launcher above. Use your command tool and observe that same tool session. Registration starts your utility turn but it does not start the source command for you. Never invoke the source directly or repeat the launcher. Report a nonzero exit from the source, including a shell syntax error, as failed once all work ends. If the launcher refuses or launch is uncertain, report incomplete with the evidence. Do not poll monitor_operation status for progress.`
	} else if op.Source.Kind == "local" {
		task = `Run Source.argv exactly once in Source.cwd with your command tool. Preserve empty arguments and shell metacharacters. Registration starts your utility turn but it does not start the source command for you.

For a POSIX shell string, quote each argument mechanically. In JavaScript use Source.argv.map(a => "'" + a.replaceAll("'", "'\\''") + "'").join(" "). A nonzero exit from the command attempt means failed once all owned work has ended. Report its actual exitStatus even if a shell syntax error or launcher failure prevented the tests from starting. Explain what did not run in detail. If any effects remain uncertain, use incomplete and identify them in stillRunning.

Do not poll monitor_operation status for command progress. The initialization marker is bookkeeping. Observe the same attempt until it ends. Never repeat it. Report uncertain launch as incomplete.`
	}
	envelope := fmt.Sprintf(`%s

Operation ID: %s
Source: %s
Cancellation scope: %s

Lead brief:
%s

Retain evidence and authoritative exit status or CI conclusion. Report through monitor_operation with action report, slot terminal and outcome passed, failed, or incomplete. Reports must omit id, operationId, threadId and recipient: your native caller identifies the operation. Example for a command that exited 0: {"action":"report","slot":"terminal","outcome":"passed","exitStatus":0,"elapsedMillis":123,"evidence":["exact command tool result"],"detail":"Command finished; all owned work joined"}. Use the actual result and elapsed time. For escalation use slot escalation, outcome incomplete, detail and stillRunning identity.

Before reporting terminal passed or failed, account for every operation-owned cell and tool session and join all other work. An idle turn or command exit alone is insufficient. Omit stillRunning or leave it empty (do not write "none" in stillRunning). Put completed work in detail and evidence. A canceled command or CI run with an authoritative result can report failed once all effects are accounted for.

For unfinished or uncertain work, including any unjoined yielded cell or tool session, report incomplete with exact known cell, session and run IDs and unknown effects in stillRunning. Include supporting evidence. Await the report and finish the reporting cell before ending your turn. A turn without a durable report is incomplete.

After escalation, keep observing the same run within the original authority until you have a terminal result. Do not wait for a reply. If observation cannot continue, report terminal incomplete with outstanding or unknown effects.

For cancellation checks or uncertain report acknowledgements use {"action":"status"} without selectors. canceledAt revokes continuation. If you have not attempted the command, leave it unlaunched, report terminal incomplete with detail that it was canceled before command launch, account for all owned cells and tool sessions in evidence and omit exitStatus. Finish the reporting cell and end your turn. Otherwise observe the original attempt and report. Never wait for launch.state to change while your utility turn is running.

Do not call report_to_lead, repeat commands, diagnose, edit, deploy or spawn agents. Cancellation grants no permission to interrupt commands.`, task, op.ID, source, op.CancellationScope, op.Brief)
	settings := utilitySettings(op)
	return Launch{State: "reserved", MessageID: derivedID(op.ID, "launch"), Envelope: envelope, Options: codex.TurnOptions{Model: settings.Model, ReasoningEffort: settings.ReasoningEffort, ThreadPolicy: settings.Policy}}
}

func (s *Service) launch(ctx context.Context, tx *Transaction, current Owner) error {
	op := tx.Operation
	if op.CanceledAt != nil || op.Disposition != "" {
		return s.reconcileLaunch(ctx, tx)
	}
	if op.Launch.Receipt != nil {
		return nil
	}
	if op.Owner.RuntimeSchema >= 3 && (s.StartUtility == nil || s.SendUtility == nil) {
		return launchFailure(tx, "Native utility access for this operation is unavailable", errors.New("monitor native utility adapter is unavailable"))
	}
	if !SameLeadOwner(op.Owner, current) || current.SocketEpoch != op.Owner.SocketEpoch ||
		op.Owner.RuntimeSchema >= 3 && (current.Provider != op.Owner.Provider || current.RuntimeSchema != op.Owner.RuntimeSchema) {
		return launchFailure(tx, "The owner, provider or native epoch changed", errors.New("monitor launch authority changed"))
	}
	// Recover an older send before granting execution or sending again.
	if op.Launch.State == "submitting" {
		if err := s.reconcileLaunch(ctx, tx); err != nil {
			return launchFailure(tx, "Assignment is unconfirmed. Check the original message receipt before retrying.", err)
		}
		if op.Launch.Receipt != nil {
			return nil
		}
	}
	cwd := filepath.Join(s.Store.workspace, "work", op.Owner.Slug)
	projectName := "monitor " + op.ID
	if op.Launch.ProjectID == "" {
		project, err := s.Client.CreateProject(ctx, projectName, derivedID(op.ID, "project"))
		if err != nil {
			return launchFailure(tx, "Project creation is unconfirmed. Recover it with the original request.", err)
		}
		if !validID(project.ID) || project.Name != projectName {
			return launchFailure(tx, "Project creation returned a conflicting identity", errors.New("monitor project returned another identity"))
		}
		op.Launch.ProjectID = project.ID
		if err := tx.Save(); err != nil {
			return err
		}
	}
	project, err := s.Client.ReadProject(ctx, op.Launch.ProjectID)
	if err != nil || project.ID != op.Launch.ProjectID || project.Name != projectName {
		return launchFailure(tx, "Project identity is unconfirmed. Verify the original project before retrying.", errors.Join(err, errors.New("monitor project identity changed")))
	}
	if op.Launch.ThreadID == "" {
		if !op.Launch.CreateAttempted {
			op.Launch.CreateAttempted = true
			op.Launch.State = "creating"
			if err := tx.Save(); err != nil {
				return err
			}
			environment := map[string]string{"DEV_SESSION_SLUG": op.Owner.Slug, "DEV_SESSION_WORKSPACE": s.Store.workspace, "DEV_SESSION_WORK_DIR": cwd}
			var thread string
			var startErr error
			if op.Owner.RuntimeSchema >= 3 {
				thread, startErr = s.StartUtility(ctx, *op, environment, utilitySettings(*op))
			} else {
				thread, startErr = s.Client.StartThreadWithSettings(ctx, cwd, environment, utilitySettings(*op))
			}
			if startErr == nil && thread != "" {
				op.Launch.ThreadID = thread
			}
		}
		if op.Launch.ThreadID == "" {
			thread, err := findUtility(ctx, s.Client, *op, cwd)
			if err != nil {
				return launchFailure(tx, "Utility creation is unconfirmed. Recovery requires the original thread.", err)
			}
			op.Launch.ThreadID = thread
		}
		op.Launch.BootstrapMarker = bootstrapMarker(*op)
		if err := tx.Save(); err != nil {
			return err
		}
	}
	metadata, err := s.Client.ReadThreadMetadata(ctx, op.Launch.ThreadID, false)
	// Native may omit project metadata before the fresh rollout exists.
	if err != nil || !matchesLaunchThread(*op, metadata, cwd) || metadata.ProjectID != nil && *metadata.ProjectID != op.Launch.ProjectID {
		return launchFailure(tx, "Utility identity is unconfirmed. Recovery requires the original thread.", errors.Join(err, errors.New("monitor native utility identity changed")))
	}
	if !op.Launch.BootstrapAttempted {
		op.Launch.BootstrapAttempted = true
		op.Launch.State = "bootstrapping"
		if err := tx.Save(); err != nil {
			return err
		}
		if err := s.Client.BootstrapHeadlessThread(ctx, op.Launch.ThreadID, cwd, op.Launch.ProjectID, op.Launch.BootstrapMarker); err != nil {
			return launchFailure(tx, "Bootstrap is unconfirmed. Verify the original marker before retrying.", err)
		}
	} else if err := s.Client.VerifyHeadlessBootstrap(ctx, op.Launch.ThreadID, cwd, op.Launch.ProjectID, op.Launch.BootstrapMarker); err != nil {
		return launchFailure(tx, "Bootstrap is unconfirmed. Verify the original marker before retrying.", err)
	}
	if err := s.Activate(ctx, op.Owner, op.Launch.ThreadID); err != nil {
		return errors.Join(err, markLaunchUnsubmitted(tx, "unsubmitted", "Utility activation was refused. Restore authority to retry the original ID, or cancel it."))
	}
	op.Launch.ActivatedEpoch = op.Owner.SocketEpoch
	op.Launch.State, op.Launch.Detail = "submitting", ""
	if err := tx.Save(); err != nil {
		return err
	}
	var receipt codex.SendReceipt
	if op.Owner.RuntimeSchema >= 3 {
		receipt, err = s.SendUtility(ctx, *op)
	} else {
		receipt, err = s.Client.SendWithOptions(ctx, op.Launch.ThreadID, op.Launch.Envelope, op.Launch.MessageID, "monitor-launch:"+op.ID, op.Launch.Options)
	}
	if err == nil {
		if err := saveLaunchReceipt(tx, receipt); err != nil {
			return launchFailure(tx, "Assignment acknowledgement is unconfirmed. Check the original message receipt.", err)
		}
		return nil
	}
	// Keep the durable intent on unknown outcomes. The SDK's keyed ledger is
	// the only negative submission proof; an idle thread is insufficient.
	var unwritten *codex.MessageNotSentError
	if errors.As(err, &unwritten) {
		return errors.Join(err, markLaunchUnsubmitted(tx, "unsubmitted", "Assignment was refused before submission. Review utility authority to retry the original ID, or cancel it."))
	}
	if proofErr := s.reconcileLaunch(ctx, tx); proofErr != nil {
		return launchFailure(tx, "Assignment is unconfirmed. Check the original message receipt before retrying.", errors.Join(err, proofErr))
	}
	if op.Launch.Receipt != nil {
		return nil
	}
	return err
}

func launchFailure(tx *Transaction, detail string, cause error) error {
	// Failed writes do not authorize a retry from speculative state.
	*tx.Operation = cloneOperation(tx.before)
	if tx.Operation.Launch.Detail == detail {
		return cause
	}
	tx.Operation.Launch.Detail = detail
	return errors.Join(cause, tx.Save())
}

func bootstrapMarker(op Operation) string {
	return utilityBootstrapMarker(op.ID, op.Launch.ThreadID)
}

func utilityBootstrapMarker(operationID, thread string) string {
	return fmt.Sprintf("Internal monitor operation initialization %s for exact utility %s. Bootstrap bookkeeping only. The following verification assignment defines the work to execute.", operationID, thread)
}

func matchesLaunchThread(op Operation, metadata codex.ThreadMetadata, cwd string) bool {
	return matchesUtilityIdentity(metadata, op.Launch.ThreadID, cwd) &&
		(op.Owner.RuntimeSchema < 3 || metadata.ModelProvider == op.Owner.Provider)
}

func saveLaunchReceipt(tx *Transaction, receipt codex.SendReceipt) error {
	op := tx.Operation
	if receipt.ClientUserMessageID != op.Launch.MessageID || receipt.TurnID == "" || receipt.Steered || receipt.QueuedSubmissionID != "" {
		return errors.New("monitor launch receipt is not an exact started turn")
	}
	op.Launch.Receipt = &receipt
	op.Launch.State, op.Launch.Detail = "running", ""
	return tx.Save()
}

// reconcileLaunch recovers only existing evidence. It never creates a native
// project/thread, injects bootstrap history, loads a thread or submits input.
func (s *Service) reconcileLaunch(ctx context.Context, tx *Transaction) error {
	op := tx.Operation
	if op.Launch.Receipt != nil || op.Launch.TerminatedAt != nil {
		return nil
	}
	if s.LaunchSocket != "" && s.LaunchSocket != op.Owner.Socket && op.Launch.CreateAttempted &&
		op.Launch.State != "unsubmitted" && op.Launch.State != "canceled-unsent" {
		return errors.New("monitor launch receipt namespace changed")
	}
	client := s.Client
	unsentState := "unsubmitted"
	if op.CanceledAt != nil || op.Disposition != "" {
		unsentState = "canceled-unsent"
	}
	if op.Launch.State == "submitting" {
		return reconcileLaunchAssignment(ctx, tx, client, true)
	}
	if !op.Launch.CreateAttempted {
		if op.CanceledAt != nil {
			now := s.now()
			op.Launch.TerminatedAt = &now
			op.Launch.Termination = "not_started"
			op.Launch.State = "canceled-unsent"
			return tx.Save()
		}
		return nil
	}
	if op.Launch.State == "canceled-unsent" || op.Launch.State == "unsubmitted" {
		if op.Launch.ThreadID == "" {
			return errors.New("unsubmitted monitor preparation has no accounted utility")
		}
		return markLaunchUnsubmitted(tx, unsentState, "")
	}
	if client == nil {
		return errors.New("monitor launch reconciliation client is unavailable")
	}
	project, err := client.ReadProject(ctx, op.Launch.ProjectID)
	if err != nil || project.ID != op.Launch.ProjectID || project.Name != "monitor "+op.ID {
		return errors.Join(err, errors.New("monitor launch project identity is unconfirmed"))
	}
	cwd := filepath.Join(tx.store.workspace, "work", op.Owner.Slug)
	retainedThread := op.Launch.ThreadID != ""
	if !retainedThread {
		thread, err := findUtility(ctx, client, *op, cwd)
		if err != nil {
			return err
		}
		op.Launch.ThreadID = thread
		op.Launch.BootstrapMarker = bootstrapMarker(*op)
		if err := tx.Save(); err != nil {
			return err
		}
	}
	metadata, err := client.ReadThreadMetadata(ctx, op.Launch.ThreadID, true)
	if err != nil {
		return errors.Join(err, errors.New("monitor creation thread identity is unconfirmed"))
	}
	strictIdentity := matchesLaunchThread(*op, metadata, cwd)
	if !strictIdentity {
		// The predecessor could bootstrap this utility under the session
		// provider. Verify it only to dispose of a revoked preparation that
		// never reached the durable submission boundary.
		if tx.before.CanceledAt == nil || op.Pi != nil || op.Owner.RuntimeSchema != 4 ||
			op.Launch.State != "bootstrapping" || !retainedThread || !op.Launch.BootstrapAttempted ||
			op.Launch.ActivatedEpoch != "" || op.Launch.Termination != "" || op.Resolution != nil || len(op.Events) != 0 ||
			op.Launch.ThreadID == op.Owner.RootThreadID || op.Launch.ThreadID == op.Owner.LeadTarget() ||
			op.Owner.Provider == "" || metadata.ModelProvider == "" ||
			!matchesUtilityIdentity(metadata, op.Launch.ThreadID, cwd) {
			return errors.New("monitor creation thread identity is unconfirmed")
		}
	}
	if metadata.ProjectID == nil {
		fresh, ok := client.(interface {
			HeadlessThreadMaterialized(context.Context, string, string, string) (bool, error)
		})
		if op.Launch.BootstrapAttempted || !ok {
			return errors.New("monitor creation project membership is unconfirmed")
		}
		materialized, err := fresh.HeadlessThreadMaterialized(ctx, op.Launch.ThreadID, cwd, op.Launch.ProjectID)
		if err != nil || materialized {
			return errors.Join(err, errors.New("monitor utility is not proven fresh and unmaterialized"))
		}
	} else if *metadata.ProjectID != op.Launch.ProjectID {
		return errors.New("monitor creation project identity changed")
	}
	if !strictIdentity {
		state, err := tx.store.sourceState(*op)
		if err != nil || op.Source.Kind == "local" && state != "not_launched" {
			return errors.Join(err, errors.New("revoked monitor bootstrap has unresolved source effects"))
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if op.Launch.BootstrapAttempted {
		if op.Launch.BootstrapMarker != bootstrapMarker(*op) {
			return errors.New("monitor bootstrap marker identity changed")
		}
		if err := client.VerifyHeadlessBootstrap(ctx, op.Launch.ThreadID, cwd, op.Launch.ProjectID, op.Launch.BootstrapMarker); err != nil {
			return err
		}
	}
	if !strictIdentity {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return markLaunchUnsubmitted(tx, unsentState, "")
}

func markLaunchUnsubmitted(tx *Transaction, state, detail string) error {
	launch := &tx.Operation.Launch
	if launch.State == state && (detail == "" || launch.Detail == detail) {
		return nil
	}
	if detail == "" {
		detail = "Assignment was not submitted. The owner can retry the same preparation or cancel it."
		if state == "canceled-unsent" {
			detail = "Owner canceled the unsubmitted assignment"
		}
	}
	launch.State, launch.Detail = state, detail
	return tx.Save()
}

func findUtility(ctx context.Context, client LaunchClient, op Operation, cwd string) (string, error) {
	var found string
	cursor := ""
	seen := map[string]bool{}
	for {
		threads, next, err := client.ListThreads(ctx, codex.ThreadListOptions{Cwd: cwd, ProjectID: op.Launch.ProjectID, ModelProviders: []string{}, Cursor: cursor, Limit: 100})
		if err != nil {
			return "", err
		}
		for _, thread := range threads {
			if thread.Cwd != cwd || thread.ProjectID == nil || *thread.ProjectID != op.Launch.ProjectID || thread.ForkedFromID != "" || thread.ID == "" || op.Owner.RuntimeSchema >= 3 && thread.ModelProvider != op.Owner.Provider {
				return "", errors.New("monitor project contains a different thread identity")
			}
			if found != "" && found != thread.ID {
				return "", errors.New("monitor project has ambiguous threads")
			}
			found = thread.ID
		}
		if next == nil || *next == "" {
			break
		}
		if seen[*next] {
			return "", errors.New("monitor project listing repeats a cursor")
		}
		seen[*next] = true
		cursor = *next
	}
	if found == "" {
		return "", errors.New("no exact monitor thread is visible; no second launch is allowed")
	}
	return found, nil
}
