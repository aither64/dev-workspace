package web

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	mo "github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func (s *Server) managedMonitors() mo.ManagedStore {
	return mo.ManagedStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
}

func (s *Server) runManagedMonitors(ctx context.Context, cursor *int) error {
	if !s.snajpagentDurableSendConfigured() {
		return nil
	}
	store := s.managedMonitors()
	keys, err := store.Active()
	if err != nil || len(keys) == 0 {
		return err
	}
	batch, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var failure error
	for n := 0; n < min(len(keys), 16) && batch.Err() == nil; n++ {
		k := keys[*cursor%len(keys)]
		*cursor++
		item, done := context.WithTimeout(batch, 6*time.Second)
		if err := s.advanceManagedMonitor(item, store, k); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, sessionlaunch.ErrHeld) {
			failure = err
		}
		done()
	}
	return failure
}

func (s *Server) advanceManagedMonitor(ctx context.Context, store mo.ManagedStore, k mo.ManagedKey) error {
	var launch, retire *mo.Managed
	err := store.Update(ctx, k, false, func(m *mo.Managed) error {
		now := time.Now().UTC()
		if m.Retire {
			retire = m
		}
		if m.Done() || now.Before(m.Next) {
			return nil
		}
		if m.Result == nil && !m.Launch.IsZero() {
			last := m.Observed
			if last.IsZero() {
				last = m.Launch
			}
			if now.Sub(last) > 2*time.Minute {
				return m.Complete(mo.ReportRequest{Slot: "terminal", Outcome: "incomplete", Detail: "The registered service stopped reporting. Check its unit and log before retrying.", Evidence: []string{m.ID("service"), store.Log(k)}}, now)
			}
			return nil
		}
		if s.requireCurrentHostProfileIdentity() != nil || s.requireMaintenanceAdmission() != nil || s.requireSnajpagentProviderAdmission(k.Slug) != nil {
			return sessionlaunch.ErrHeld
		}
		if m.Result != nil {
			return s.notifyManagedMonitor(ctx, m, store.BeginHandoff)
		}
		if m.Request.Source.Kind == "ci" {
			return s.withMonitorGeneration(ctx, func() error { return s.pollManagedMonitor(ctx, m, now) })
		}
		// Commit launch intent and release the lock before the CLI acquires
		// lifecycle authority. Only the service wrapper can start the source.
		m.Launch = now
		launch = m
		return nil
	})
	if retire != nil && ctx.Err() == nil {
		// Only the wrapper sets Retire, after its child exits. Never kill a
		// live command on cancel or on missing heartbeat evidence.
		if stopErr := s.managedMonitorService(ctx, "stop", k, retire); stopErr != nil {
			return errors.Join(err, stopErr)
		}
		return errors.Join(err, store.Update(ctx, k, false, func(m *mo.Managed) error { m.Retire = false; return nil }))
	}
	if err != nil || launch == nil {
		return err
	}
	return s.managedMonitorService(ctx, "run", k, launch)
}

func (s *Server) managedMonitorService(ctx context.Context, action string, k mo.ManagedKey, launch *mo.Managed) error {
	store := s.managedMonitors()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	id := launch.ID("service")
	args := []string{"--workspace", s.config.WorkspaceName, "service", action, k.Slug, "--as-is", "--json", "--id", id}
	if action == "run" {
		args = append(args, "--name", "Monitor "+k.ID, "--cwd", launch.Request.Source.Cwd, "--", executable, "managed-monitor-source", store.Root, store.Workspace, k.Slug, k.ID, id)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(executable), "dev-session"), args...)
	cmd.Dir = store.Workspace
	if err := cmd.Run(); err != nil {
		return errors.New("managed monitor service " + action + " unconfirmed")
	}
	return nil
}

func (s *Server) pollManagedMonitor(ctx context.Context, m *mo.Managed, now time.Time) error {
	controller, err := s.ciController()
	if err != nil {
		return err
	}
	src := m.Request.Source
	claim := mo.ObserverRecord{ID: m.ID("ci"), Source: src, SourceDigest: mo.SourceDigest(src), Poll: &mo.PollReceipt{State: "intent", ID: uuid.NewString(), OwnerEpoch: s.monitorCIEpoch, StartedAt: now}}
	// Only the result of a joined, read-only request matters after a restart.
	observer := ciPollObserver{controller: controller, claim: claim, executable: s.config.GH, publish: func(mo.PollReceipt) error { return ctx.Err() }, admit: func() error { return s.requireMaintenanceAdmission() }}
	snapshot, receipt, err := observer.Poll(ctx, src)
	m.LastPoll = time.Now().UTC()
	m.Next = m.LastPoll.Add(15 * time.Second)
	if errors.Is(err, errCISourceChanged) && receipt.State == "joined" {
		m.Next = time.Time{}
		return m.Complete(mo.ReportRequest{Slot: "terminal", Outcome: "incomplete", Detail: "GitHub returned a different repository, workflow, run, attempt or commit.", ElapsedMillis: max(0, m.LastPoll.Sub(m.Created).Milliseconds())}, m.LastPoll)
	}
	if err != nil || receipt.State != "joined" {
		m.CIFailures++
		m.CIError = "Could not read the GitHub run attempt. Check the run ID, attempt and repository access."
		if receipt.State != "joined" {
			m.CIError = "The previous GitHub read has not confirmed shutdown."
		}
		return nil
	}
	m.CIFailures, m.CIError = 0, ""
	m.Observed = snapshot.ObservedAt
	if snapshot.Status != "completed" {
		return nil
	}
	m.Next = time.Time{}
	outcome := "failed"
	if snapshot.Conclusion == "success" {
		outcome = "passed"
	}
	return m.Complete(mo.ReportRequest{Slot: "terminal", Outcome: outcome, Conclusion: snapshot.Conclusion, Evidence: []string{snapshot.URL}, ElapsedMillis: max(0, snapshot.ObservedAt.Sub(m.Created).Milliseconds())}, snapshot.ObservedAt)
}

func (s *Server) notifyManagedMonitor(ctx context.Context, m *mo.Managed, begin func(*mo.Managed) error) error {
	ref := m.Recipient
	scope := s.snajpagentHistoryScope(ref.Session.Slug)
	lead, err := s.openProtectedHistoryLeadWithRoom(ctx, scope, nil, s.config.SnajpagentNew.CheckRecoveredDurableSend != nil)
	if err != nil {
		return err
	}
	defer lead.release()
	if lead.audience.handle.Conversation != ref {
		m.Notification = "held"
		return nil
	}
	unlock, err := lead.lockDeliveryDestination(ctx, s, ref)
	if err != nil {
		return err
	}
	defer unlock()
	store, err := s.openSnajpagentDurableStore(ctx, func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		return err
	}
	defer store.Close(context.WithoutCancel(ctx))
	key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: "lead", Conversation: ref.Incarnation, ID: m.MessageID()}
	message, err := m.Envelope()
	if err != nil {
		return err
	}
	row, err := store.LoadIntake(ctx, key)
	if err == nil {
		return reconcileMonitorDelivery(m, message, row)
	}
	if !errors.Is(err, inputdelivery.ErrNotFound) {
		return err
	}
	if busy, err := store.HasRecipientIntakeWork(ctx, key); err != nil || busy {
		return err
	}
	if !validSnajpagentOrdinaryText(message) || s.checkSnajpagentLeadSend(ctx, scope, lead) != nil {
		return sessionlaunch.ErrHeld
	}
	var recovered *snajpagentRecoveredSend
	if lead.recovered {
		recovered, err = s.openSnajpagentRecoveredSend(ctx, lead)
		if err != nil {
			return err
		}
	}
	client, peer, _, err := s.connectSnajpagentProtectedOwner(ctx, lead.custody)
	if err != nil {
		return err
	}
	defer client.Close()
	state, err := client.NextState(ctx)
	if err != nil || peer(ctx) != nil || !client.Supports("receipts") || !client.Supports("control") || !snajpagentStopExecution(lead.custody, state) || s.checkSnajpagentEffectiveGoalPolicy(ctx, lead, state) != nil {
		return sessionlaunch.ErrHeld
	}
	request := inputdelivery.ManagedIntakeRequest{Message: message, Mode: inputdelivery.ManagedIntakeSend}
	if state.Active {
		// Do not occupy the intake head with a steer the worker cannot issue.
		// After a refused steer, wait for idle even if another turn started.
		op := snajpagentDurableSendRequest{server: s, lead: lead, recoveredSend: recovered}
		if m.Attempt != 0 || !op.composerAllowed(backend.DeliverySteer) ||
			!client.Supports(string(sessionview.TurnSteer)) || !snajpagentNativeID.MatchString(state.ActiveTurnID) {
			return nil
		}
		request.Mode = inputdelivery.ManagedIntakeSteer
		request.TurnID = state.ActiveTurnID
	} else if recovered == nil && s.snajpagentDurableDirectWriter(lead) == nil {
		return sessionlaunch.ErrHeld
	}
	if recovered != nil && recovered.checkRoom(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	delivery := snajpagentDeliveryStore{managed: store, scope: inputdelivery.ManagedProvisionScope{WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: 2}}
	wait, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	check, release, err := s.lockSnajpagentWriterClaimsWithWait(ctx, wait, delivery, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer release()
	a := lead.audience
	dest := inputdelivery.ManagedIntakeDestination{Handle: a.handle, ReceiptID: lead.binding.CreationReceiptID, ReceiptSHA256: a.receiptSHA256, BindingRevision: lead.originalBinding.Revision, DeletionEpoch: a.deletionEpoch, OwnerInstance: lead.custody.Owner.InstanceID}
	dest, err = s.selectManagedDestination(ctx, lead, store, dest, recovered)
	if err != nil {
		return err
	}
	// A Stop after registration takes precedence over automatic resumption.
	if dest.StopOperationID != m.StopID && !state.Active {
		return nil
	}
	request.SelectionSHA256 = snajpagentDurableSendSelection(dest)
	if busy, err := store.HasRecipientIntakeWork(ctx, key); err != nil || busy {
		return err
	}
	if s.config.SnajpagentNew.CheckAuthority(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := begin(m); err != nil {
		return err
	}
	row, err = store.AdmitIntake(ctx, key, dest, request, func(ctx context.Context) error { return errors.Join(ctx.Err(), check()) })
	if err != nil {
		return err
	}
	s.wakeSnajpagentDurableSend()
	return reconcileMonitorDelivery(m, message, row)
}

func reconcileMonitorDelivery(m *mo.Managed, message string, row inputdelivery.ManagedIntake) error {
	if row.Destination.Handle.Conversation != m.Recipient || row.Key.ID != m.MessageID() || row.Request == nil || row.Request.Message != message {
		return inputdelivery.ErrConflict
	}
	switch row.State {
	case inputdelivery.ManagedIntakeSent:
		m.Notification = "accepted"
	case inputdelivery.ManagedIntakeDropped:
		m.Notification = "canceled"
	case inputdelivery.ManagedIntakeNotSent:
		// A refused steer is positive non-delivery. A missing reply or an
		// unresolved native claim must keep its original intake ID.
		if row.Request.Mode == inputdelivery.ManagedIntakeSteer && m.Attempt == 0 {
			m.Attempt++
			m.Notification = "pending"
		} else {
			m.Notification = "held"
		}
	default:
		m.Notification = "submitting"
	}
	return nil
}
