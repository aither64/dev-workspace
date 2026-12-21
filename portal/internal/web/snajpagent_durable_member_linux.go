//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// The Team scope and admitted creation receipt stay open through publication
// or worker execution. Only the HTTP openers accept a member token.
type snajpagentDurableMember struct {
	server      *Server
	team        *SnajpagentTeamScope
	member      teamruntime.SnajpagentRosterMember
	proof       teamruntime.SnajpagentReadyMember
	retained    admittedSnajpagentReceipt
	store       *inputdelivery.ManagedStore
	destination inputdelivery.ManagedIntakeDestination
}

func (s *Server) openSnajpagentDurableMemberRead(ctx context.Context, r *http.Request, slug, address, token string) (*snajpagentDurableMember, error) {
	return s.openSnajpagentDurableMemberRequest(ctx, r, slug, address, token, false)
}

func (s *Server) openSnajpagentDurableMemberWrite(ctx context.Context, r *http.Request, slug, address, token string) (*snajpagentDurableMember, error) {
	return s.openSnajpagentDurableMemberRequest(ctx, r, slug, address, token, true)
}

func (s *Server) openSnajpagentDurableMemberRequest(ctx context.Context, r *http.Request, slug, address, token string,
	write bool,
) (*snajpagentDurableMember, error) {
	if r == nil || !messageDigestPattern.MatchString(token) || !s.snajpagentDurableSendReady() {
		return nil, sessionlaunch.ErrHeld
	}
	return s.openSnajpagentDurableMember(ctx, s.snajpagentTeamRequestConfig(r, slug), address, write, func(team *SnajpagentTeamScope,
		member teamruntime.SnajpagentRosterMember,
	) error {
		if token != s.snajpagentTeamMemberScope(team.Roster, member, team.Custody.Owner.InstanceID) {
			return sessionlaunch.ErrHeld
		}
		return nil
	})
}

func (s *Server) openSnajpagentDurableMember(ctx context.Context, config SnajpagentTeamConfig, address string,
	write bool, authorize func(*SnajpagentTeamScope, teamruntime.SnajpagentRosterMember) error,
) (_ *snajpagentDurableMember, resultErr error) {
	installed := s.config.SnajpagentNew
	if address == "" || address == "lead" || installed == nil || !installed.DurableSend ||
		!s.snajpagentProtectedDirect() || s.snajpagentHistory.services.protected.storeVersion != 2 {
		return nil, sessionlaunch.ErrHeld
	}
	team, err := OpenSnajpagentTeamScope(ctx, config, write, false, "", nil)
	if err != nil {
		return nil, err
	}
	op := &snajpagentDurableMember{server: s, team: team}
	defer func() {
		if resultErr != nil {
			_ = op.close(ctx)
		}
	}()
	member, exists := team.member(address)
	if !exists || member.Ready == nil {
		return nil, sessionlaunch.ErrHeld
	}
	if authorize != nil {
		if err := authorize(team, member); err != nil {
			return nil, err
		}
	}
	proof, err := team.currentReadyMember(ctx, address)
	if err != nil {
		return nil, err
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, config.Scope, team.admit)
	if err != nil {
		return nil, err
	}
	retained.admission.ExpectedReceiptSHA256 = retained.facts.ReceiptSHA256
	op.member, op.proof, op.retained = member, proof, retained
	op.store, err = team.Delivery(ctx)
	if err != nil {
		return nil, err
	}
	room := snajpagentMemberDirectRoom(team, proof)
	op.destination, err = snajpagentDurableMemberDestination(team, member, proof, retained.admission, room)
	if err != nil {
		return nil, err
	}
	if write {
		err = op.checkWrite(ctx)
	} else {
		err = op.check(ctx)
	}
	if err != nil {
		return nil, err
	}
	return op, nil
}

func snajpagentDurableMemberDestination(team *SnajpagentTeamScope, member teamruntime.SnajpagentRosterMember,
	proof teamruntime.SnajpagentReadyMember, admission SnajpagentReceiptAdmission, room *teamruntime.SnajpagentIRCRoom,
) (inputdelivery.ManagedIntakeDestination, error) {
	var zero inputdelivery.ManagedIntakeDestination
	ref, owner := snajpagentMemberDirectRef(proof), proof.Worker.Owner
	if team.Roster == nil || member.Ready == nil || member.Ready.BindingRevision == 0 ||
		team.Custody.Binding.Revision < member.Ready.BindingRevision || proof.Startup == nil || !proof.Startup.Valid() ||
		ref.Member == "" || ref.Member == "lead" || ref.Member != member.Selection.Address || ref.Incarnation != member.Incarnation ||
		ref.Session != team.Roster.Scope() || owner.SessionID != member.Ready.SessionID || owner.InstanceID == "" ||
		proof.Caller.Owner != (sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}) {
		return zero, sessionlaunch.ErrHeld
	}
	if room == nil || room.SupervisorSHA256 != inputdelivery.Digest(team.Custody.Supervisor.WorkerHost()) {
		return zero, sessionlaunch.ErrHeld
	}
	return inputdelivery.ManagedIntakeDestination{
		Handle:    agentbackend.ExecutionHandle{Conversation: ref, Generation: owner.InstanceID},
		ReceiptID: admission.ExpectedReceiptID, ReceiptSHA256: admission.ExpectedReceiptSHA256,
		// Native member Direct and its writer continuity use the current
		// Team binding. The member's original Ready revision stays in policy.
		BindingRevision: team.Custody.Binding.Revision,
		DeletionEpoch:   admission.DeletionHistorySHA256, OwnerInstance: owner.InstanceID,
		SettingsSHA256: inputdelivery.Digest([]any{"snajpagent-durable-member-settings-v2", member.Selection, member.ConfigDigest,
			member.PackageRoot, member.HostContextSHA256, proof.Startup}),
		PolicySHA256: inputdelivery.Digest([]any{"snajpagent-durable-member-policy-v2", member.AddID, member.Ready,
			member.ExecutionAccess, member.ToolPolicyDigest, ref, proof.WorkerRef, owner, team.Roster.Revision, room.Generation,
			room.SupervisorSHA256}),
	}, nil
}

func (op *snajpagentDurableMember) check(ctx context.Context) error {
	current, err := readAdmittedSnajpagentReceipt(ctx, op.team.config.Scope, op.team.admit, op.retained.admission, op.retained.directory)
	if err != nil || current.facts != op.retained.facts {
		return errors.Join(sessionlaunch.ErrHeld, err)
	}
	return op.team.Check(ctx)
}

func (op *snajpagentDurableMember) qualifiedWriter() bool {
	return op.server.config.SnajpagentNew.qualifiedDurableMemberWriter(op.team.Custody.Spec.Descriptor.AppStorePath)
}

func (installed *SnajpagentNewServices) qualifiedDurableMemberWriter(app string) bool {
	if installed == nil || installed.isRetainedPairedWriter(app) {
		return false
	}
	if installed.isOriginalDDirectWriter(app) {
		return installed.DurableMemberSendD
	}
	writer := installed.durableMemberWriter
	return writer != nil && writer.PackageRoot == app && writer.OriginalH && writer.AllowsDirectReadmission
}

func (op *snajpagentDurableMember) originalDWriter() bool {
	return op.server.config.SnajpagentNew.isOriginalDDirectWriter(op.team.config.PackageRoot)
}

func (installed *SnajpagentNewServices) isOriginalDDirectWriter(app string) bool {
	if installed == nil || app == "" {
		return false
	}
	// This flag identifies the exact D executable for the selected pair.
	for _, writer := range []*SnajpagentPairedWriter{installed.PairedWriter, installed.PreviousPrimaryWriter} {
		if writer != nil && writer.PackageRoot == app && writer.DurableDirectSnapshotReady {
			return true
		}
	}
	return false
}

func (op *snajpagentDurableMember) checkWrite(ctx context.Context) error {
	if err := op.check(ctx); err != nil {
		return err
	}
	if !op.qualifiedWriter() || (!op.team.write && op.team.config.Check(ctx, op.team.transition, true) != nil) ||
		!op.server.snajpagentNewTeamRouteAvailable(ctx, op.retained.receipt.Snajpagent) {
		return snajpagentDirectActionDenied{sessionlaunch.ErrHeld}
	}
	return nil
}

func (op *snajpagentDurableMember) close(ctx context.Context) error {
	var err error
	if op.retained.directory != nil {
		err = op.retained.directory.Close()
	}
	return errors.Join(err, op.team.Close(ctx))
}

// The scheduler calls this before its lead path. There is one destination
// lock and one original Ready member for both dispatch and receipt recovery.
func (s *Server) dispatchSnajpagentDurableHead(ctx context.Context, due inputdelivery.ManagedIntake) error {
	installed := s.config.SnajpagentNew
	if due.State == inputdelivery.ManagedIntakeQueued && (installed == nil || !installed.DurableMemberSend) {
		return sessionlaunch.ErrHeld
	}
	err := s.processSnajpagentDurableMember(ctx, due)
	if ctx.Err() != nil || !errors.Is(err, errSnajpagentDurableSendCustody) {
		return err
	}
	var settled bool
	var settleErr error
	switch due.State {
	case inputdelivery.ManagedIntakeQueued:
		settled, settleErr = s.settleRetiredSnajpagentMemberIntake(ctx, due)
	case inputdelivery.ManagedIntakeDispatching:
		settled, settleErr = s.reconcileRetainedSnajpagentDurableSend(ctx, due)
	}
	if settled && settleErr == nil {
		return nil
	}
	return errors.Join(err, settleErr)
}

func (s *Server) processSnajpagentDurableMember(ctx context.Context, due inputdelivery.ManagedIntake) error {
	ref := due.Destination.Handle.Conversation
	if due.Key.Member != ref.Member || due.Key.Session != ref.Session || due.Key.Conversation != ref.Incarnation {
		return sessionlaunch.ErrHeld
	}
	config := s.snajpagentDurableMemberTeamConfig(ref.Session.Slug)
	op, err := s.openSnajpagentDurableMember(ctx, config, ref.Member, false, nil)
	if err != nil {
		return errors.Join(errSnajpagentDurableSendCustody, err)
	}
	defer op.close(ctx)
	if op.destination.Handle != due.Destination.Handle {
		return errSnajpagentDurableSendCustody
	}
	wait, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	unlock, err := s.lockSnajpagentDeliveryConversation(wait, ref, true)
	cancel()
	if err != nil {
		return err
	}
	defer unlock()
	row, err := op.store.LoadIntake(ctx, due.Key)
	if err != nil {
		return err
	}
	if !row.Head || !reflect.DeepEqual(row, due) {
		return nil
	}
	return op.advance(ctx, row)
}

func (s *Server) snajpagentDurableMemberTeamConfig(slug string) SnajpagentTeamConfig {
	installed, config := s.config.SnajpagentNew, s.snajpagentTeamConfig(slug)
	check := config.Check
	if installed == nil || installed.CheckAuthority == nil || check == nil {
		return SnajpagentTeamConfig{}
	}
	config.Check = func(ctx context.Context, transition *os.File, write bool) error {
		if err := installed.CheckAuthority(ctx); err != nil {
			return err
		}
		return check(ctx, transition, write)
	}
	return config
}

func (op *snajpagentDurableMember) advance(ctx context.Context, row inputdelivery.ManagedIntake) error {
	frozen := row.Destination
	frozen.SettingsSHA256, frozen.PolicySHA256 = op.destination.SettingsSHA256, op.destination.PolicySHA256
	if frozen != op.destination {
		return errSnajpagentDurableSendCustody
	}
	if !snajpagentDurablePlainMemberHead(row) {
		return sessionlaunch.ErrHeld
	}
	switch row.State {
	case inputdelivery.ManagedIntakeDispatching:
		return op.reconcile(ctx, row, true)
	case inputdelivery.ManagedIntakeQueued:
		if !op.qualifiedWriter() {
			return sessionlaunch.ErrHeld
		}
		if row.Destination != op.destination {
			if err := op.check(ctx); err != nil {
				return err
			}
			_, err := op.store.RefuseIntake(ctx, row, context.Context.Err)
			return err
		}
	default:
		return sessionlaunch.ErrHeld
	}

	issueErr := op.issue(ctx, row)
	current, err := op.store.LoadIntake(ctx, row.Key)
	if err != nil {
		return errors.Join(issueErr, err)
	}
	if current.State == inputdelivery.ManagedIntakeDispatching {
		// A lost frame has no receipt yet. Leave its exact link for the
		// next due pass without another exchange in this dispatch.
		return op.reconcile(ctx, current, false)
	}
	if current.State == inputdelivery.ManagedIntakeQueued && current.Attempt != row.Attempt {
		return nil
	}
	return errors.Join(sessionlaunch.ErrHeld, issueErr)
}

func (op *snajpagentDurableMember) delivery(row inputdelivery.ManagedIntake, key inputdelivery.ManagedKey) snajpagentDirectDelivery {
	return snajpagentDirectDelivery{
		intent: snajpagentDirectIntent{Recipient: op.destination.Handle.Conversation, BrowserID: key.ExternalID,
			Text: row.Request.Message, Selection: row.Request.SelectionSHA256},
		key: key, access: snajpagentDirectAccess{Owner: op.proof.Worker.Owner},
		admission: op.retained.admission, store: op.store, checkRead: op.check,
		bindingRevision: op.destination.BindingRevision,
	}
}

func (op *snajpagentDurableMember) observe(ctx context.Context) (*snajpagentMemberDirect, snajpagentMemberDirectHost, error) {
	host, ok := op.server.snajpagentHistory.services.protected.host.(snajpagentMemberDirectHost)
	if !ok {
		return nil, nil, sessionlaunch.ErrHeld
	}
	running, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, op.team.Custody)
	if err != nil {
		return nil, nil, err
	}
	proof, err := op.team.inspectReadyMember(ctx, host, running, ready, op.proof)
	if err != nil {
		return nil, nil, err
	}
	return &snajpagentMemberDirect{server: op.server, team: op.team, proof: proof, member: op.member, running: running, ready: ready}, host, nil
}

func (op *snajpagentDurableMember) issue(ctx context.Context, row inputdelivery.ManagedIntake) error {
	if err := op.checkWrite(ctx); err != nil {
		return err
	}
	member, host, err := op.observe(ctx)
	if err != nil {
		return err
	}
	room := snajpagentMemberDirectRoom(op.team, member.proof)
	if room == nil || member.ready != op.team.Custody.Supervisor {
		return sessionlaunch.ErrHeld
	}
	if err := exchangeObservedSnajpagentIRCRoom(ctx, host, op.team.Custody, member.running, member.ready, *room, true); err != nil {
		return err
	}
	ref := op.destination.Handle.Conversation
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
		Member: ref.Member, Conversation: ref.Incarnation, ExternalID: inputdelivery.ManagedIntakeAttemptID(row)}
	delivery := op.delivery(row, key)
	dotdir, binary, group := member.path()
	openPin := op.server.snajpagentHistory.services.protected.direct.pin
	if openPin == nil {
		openPin = openSnajpagentDirectPin
	}
	pin, err := openPin(ctx, dotdir, binary, delivery.access.Owner, group)
	if err != nil {
		return err
	}
	defer pin.close()
	delivery.intent.Frontier = sessionview.DirectWatermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
	id := op.proof.Caller.Owner
	idle := func(state sessionview.State, frontier sessionview.DirectWatermark, owner sessionview.Identity) bool {
		return snajpagentMemberDirectIdle(op.proof, op.member.Selection, state, frontier, owner)
	}
	if pin.snapshot.Owner != delivery.access.Owner || !idle(pin.initial, delivery.intent.Frontier, id) {
		return sessionlaunch.ErrHeld
	}
	allowExpiry, err := op.server.proveSnajpagentMemberDirectGateway(op.team.Custody.Spec.Worker, op.retained.receipt, op.member, pin.initial)
	if err != nil {
		return err
	}
	enrollment, err := op.server.admitSnajpagentMemberDirectEnrollment(ctx, op.retained.receipt, pin.initial, allowExpiry)
	if err != nil {
		return err
	}
	var checkEnrollment func(context.Context) error
	if enrollment != nil {
		defer enrollment.Close()
		checkEnrollment = enrollment.check
	}
	requestID, err := snajpagentGoalRequestID()
	if err != nil {
		return err
	}
	provision := inputdelivery.ManagedProvisionScope{
		WorkspaceName: op.team.config.Scope.WorkspaceName, Workspace: ref.Session.Workspace, StoreVersion: 2,
	}
	guard := snajpagentDeliveryStore{managed: op.store, scope: provision}
	if err := op.server.requireSnajpagentManagedClaimMisses(ctx, guard, ref, delivery.access.Owner, requestID); err != nil {
		return err
	}
	client, peer, err := member.connect(ctx)
	if err != nil {
		return err
	}
	defer client.Close()
	checkAction := func(ctx context.Context) error { return errors.Join(op.checkWrite(ctx), peer(ctx)) }
	if client.Identity() != id || !client.Supports(sessionview.DirectSubmitCapability) || !client.Supports("receipts") {
		return sessionlaunch.ErrHeld
	}
	if err := checkAction(ctx); err != nil {
		return err
	}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		return err
	}
	delivery.access.Client = client
	delivery.recheck = func(ctx context.Context) error { return errors.Join(op.check(ctx), peer(ctx)) }
	live := snajpagentDirectLive{client: client, controller: controller, pin: pin, idle: idle,
		ready: op.team.Check, recheck: delivery.recheck, checkEnrollment: checkEnrollment, checkAction: checkAction}
	_, err = delivery.issue(ctx, snajpagentDirectIssue{RequestID: requestID, onUnwritten: func(issued inputdelivery.ManagedAttempt,
		checkRead func(context.Context) error,
	) error {
		// Both callback sites follow a positively acknowledged link and a
		// veto in this pass. Custody still has to hold to keep the job queued.
		return op.server.requeueSnajpagentIssuedNonissue(op.store, row, issued, checkRead)
	}, commitIssue: func(ctx context.Context,
		prior *inputdelivery.ManagedAttempt, issued inputdelivery.ManagedAttempt,
	) error {
		if prior != nil {
			return sessionlaunch.ErrHeld
		}
		won, err := op.store.IssueIntake(ctx, row, issued, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error {
			return ctx.Err()
		})
		if err == nil && !won {
			return inputdelivery.ErrConflict
		}
		return err
	}}, live, nil)
	return err
}

// Only the linked member claim can settle a dispatching job. In particular,
// the lead's H-only issued-empty reissue proof cannot authorize this worker.
func (op *snajpagentDurableMember) reconcile(ctx context.Context, row inputdelivery.ManagedIntake, lookup bool) error {
	attempt, err := op.store.LoadIntakeAttempt(ctx, row)
	if err != nil {
		return err
	}
	delivery := op.delivery(row, row.AttemptKey())
	if !attempt.InputIssued || attempt.Retired || snajpagentMemberDirectIssuer(attempt) != op.proof.Worker.Owner ||
		attempt.Intent.BindingRevision != delivery.bindingRevision || attempt.Intent.Selection != delivery.intent.Selection {
		return sessionlaunch.ErrHeld
	}
	evidence, err := snajpagentDurableSavedMember(ctx, op.store, row, attempt)
	if err != nil {
		return err
	}
	receipt := evidence.receipt
	if lookup && !evidence.noFrame && receipt.Status != sessionview.Committed && receipt.Status != sessionview.Rejected {
		member, _, err := op.observe(ctx)
		if err != nil {
			return err
		}
		if _, err := member.lookup(ctx, delivery, attempt); err != nil {
			return err
		}
		return op.reconcile(ctx, row, false)
	}
	if err := op.check(ctx); err != nil {
		return err
	}
	delay := time.Second
	if op.qualifiedWriter() && row.Destination == op.destination && receipt.Scoped && receipt.Status == sessionview.Rejected &&
		receipt.Sequence == 0 && receipt.Event == "" &&
		(receipt.Detail == "owner is busy" || receipt.Detail == "stale direct input frontier") {
		if receipt.Detail == "owner is busy" && op.originalDWriter() {
			// A recurring timer can refuse the same head indefinitely.
			// Use its durable ordinal so a restart retains the backoff.
			delay = snajpagentDurableMemberDBackoff(row.Attempt)
		}
		_, err = op.store.RetryIntake(ctx, row, time.Now().Add(delay).UnixMilli(), func(ctx context.Context, current inputdelivery.ManagedAttempt) error {
			if !reflect.DeepEqual(current, attempt) {
				return inputdelivery.ErrConflict
			}
			return ctx.Err()
		})
		return err
	}
	_, err = op.store.ReconcileIntake(ctx, row, time.Now().Add(delay).UnixMilli())
	return err
}

func snajpagentDurablePlainMemberHead(row inputdelivery.ManagedIntake) bool {
	ref := row.Destination.Handle.Conversation
	return row.Head && ref.Backend == snajpagentNewBackend && ref.Session == row.Key.Session &&
		ref.Member != "" && ref.Member != "lead" && ref.Member == row.Key.Member && ref.Incarnation == row.Key.Conversation &&
		row.Destination.Handle.Generation == row.Destination.OwnerInstance && row.Destination.StopOperationID == "" &&
		row.Request != nil && row.Request.Mode == inputdelivery.ManagedIntakeSend && len(row.Request.AttachmentIDs) == 0 &&
		validSnajpagentOrdinaryText(row.Request.Message) && row.Request.SelectionSHA256 == snajpagentDurableSendSelection(row.Destination)
}

func snajpagentDurableSavedMember(ctx context.Context, store *inputdelivery.ManagedStore, row inputdelivery.ManagedIntake,
	attempt inputdelivery.ManagedAttempt,
) (snajpagentMemberDirectEvidence, error) {
	var zero snajpagentMemberDirectEvidence
	if !snajpagentDurablePlainMemberHead(row) {
		return zero, sessionlaunch.ErrHeld
	}
	request, err := snajpagentDurableSavedDirectRequest(ctx, store, row, attempt)
	if err != nil {
		return zero, err
	}
	return decodeSnajpagentMemberDirect(attempt, request)
}

func snajpagentDurableMemberDBackoff(attempt int64) time.Duration {
	return min(time.Second<<min(attempt, 6), time.Minute)
}
