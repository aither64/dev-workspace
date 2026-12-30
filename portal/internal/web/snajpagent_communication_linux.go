//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

type snajpagentCommunication struct{ server *Server }

func (s *Server) bindSnajpagentCommunication(service *communication.Service) {
	if !s.snajpagentTeamPackageAvailable() {
		return
	}
	transport := snajpagentCommunication{s}
	service.Snajpagent = transport
	original := service.AuthorizeEndpoint
	service.AuthorizeEndpoint = func(ctx context.Context, endpoint communication.EndpointRecord) error {
		if endpoint.Snajpagent == nil {
			return original(ctx, endpoint)
		}
		op, err := transport.open(ctx, endpoint, false)
		if err != nil {
			return err
		}
		return errors.Join(op.Check(ctx), op.Close(ctx))
	}
}

// Communication already acquires its endpoint runtime locks in sorted order
// under the selected package's transition guard. The managed endpoint proof
// borrows that exact custody instead of reopening the same locks.
func (s *Server) borrowSnajpagentCommunicationLocks(service *communication.Service, invocation *piPackageInvocation, r *http.Request) {
	if service.Snajpagent == nil || invocation == nil || invocation.file == nil {
		return
	}
	held := map[string]*session.RuntimeLock{}
	service.Lock = func(ctx context.Context, slug string) (func(), error) {
		lock, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, slug)
		if err != nil {
			return nil, err
		}
		held[slug] = lock
		return func() {
			delete(held, slug)
			_ = lock.Close()
		}, nil
	}
	service.HoldReportEndpoint = func(ctx context.Context, endpoint communication.EndpointRecord) (communication.ReportCheck, func(), error) {
		check, release, _, err := s.holdReportEndpoint(ctx, endpoint, invocation.file, held, reportDispatch)
		return check, release, err
	}
	if r != nil {
		service.HoldReportRequest = func(ctx context.Context, caller, peer communication.EndpointRecord, request communication.Request) (communication.ReportCheck, func(), error) {
			return s.holdReportRequest(ctx, r, caller, peer, request, invocation.file, held)
		}
	}
	service.Contact = func(ctx context.Context, grant communication.PiGrantRecord, revoke bool) error {
		return s.updateSnajpagentContact(ctx, invocation.file, held, grant, revoke)
	}
	service.CheckContact = func(ctx context.Context, endpoint communication.EndpointRecord) error {
		op, err := OpenSnajpagentTeamScopeBorrowed(ctx, s.snajpagentTeamConfig(endpoint.Slug()), invocation.file, held[endpoint.Slug()])
		if err != nil {
			return err
		}
		defer op.Close(ctx)
		if err := verifySnajpagentCommunicationEndpoint(ctx, endpoint, op); err != nil {
			return err
		}
		return s.checkSnajpagentContactEndpoint(ctx, op)
	}
	original := service.AuthorizeEndpoint
	service.AuthorizeEndpoint = func(ctx context.Context, endpoint communication.EndpointRecord) error {
		if endpoint.Snajpagent == nil {
			return original(ctx, endpoint)
		}
		if endpoint.Validate() != nil {
			return teamruntime.ErrSnajpagentTeamPolicy
		}
		op, err := OpenSnajpagentTeamScopeBorrowed(ctx, s.snajpagentTeamConfig(endpoint.Slug()), invocation.file, held[endpoint.Slug()])
		if err != nil {
			return err
		}
		defer op.Close(ctx)
		if err := verifySnajpagentCommunicationEndpoint(ctx, endpoint, op); err != nil {
			return err
		}
		if r != nil && communicationLeadPeer(r.Context()) != nil {
			host, err := hostcontroller.New(op.config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
			if err != nil {
				return err
			}
			group, err := verifySnajpagentHistoryOwner(ctx, host, op.Custody)
			if err != nil {
				return err
			}
			owner := op.Custody.Owner
			return communicationLeadPeer(r.Context())(ctx, CommunicationLeadOrigin{PID: int(owner.PID), StartTicks: owner.StartTicks, BootID: owner.BootID, Cgroup: group})
		}
		return nil
	}
}

func (s *Server) holdSnajpagentCommunicationRead(ctx context.Context, endpoint communication.EndpointRecord) (func(), error) {
	op, err := (snajpagentCommunication{s}).open(ctx, endpoint, false)
	if err != nil {
		return nil, err
	}
	return func() { _ = op.Close(ctx) }, nil
}

func (c snajpagentCommunication) open(ctx context.Context, endpoint communication.EndpointRecord, write bool) (*SnajpagentTeamScope, error) {
	if endpoint.Snajpagent == nil || endpoint.Validate() != nil {
		return nil, teamruntime.ErrSnajpagentTeamPolicy
	}
	op, err := OpenSnajpagentTeamScope(ctx, c.server.snajpagentTeamConfig(endpoint.Slug()), write, false, "", nil)
	if err != nil {
		return nil, err
	}
	if err := verifySnajpagentCommunicationEndpoint(ctx, endpoint, op); err != nil {
		_ = op.Close(ctx)
		return nil, err
	}
	return op, nil
}

func verifySnajpagentCommunicationEndpoint(ctx context.Context, endpoint communication.EndpointRecord, op *SnajpagentTeamScope) error {
	lead := op.leadCaller()
	ref := endpoint.Conversation()
	if lead.Session != ref.Session || lead.Incarnation != ref.Incarnation || lead.Owner.SessionID != ref.NativeID {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return op.Check(ctx)
}

func (c snajpagentCommunication) Lookup(ctx context.Context, grant communication.PiGrantRecord, message communication.PiMessageRecord) (string, error) {
	if message.SnajpagentDelivery == nil {
		return "", inputdelivery.ErrConflict
	}
	return c.Deliver(ctx, grant, message, true, nil, nil)
}

func (c snajpagentCommunication) Deliver(ctx context.Context, grant communication.PiGrantRecord,
	message communication.PiMessageRecord, recoverOnly bool, persist func(communication.SnajpagentDelivery) error, issue func(func() error) error,
) (outcome string, resultErr error) {
	s := c.server
	op, err := c.open(ctx, message.To, !recoverOnly)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := op.Close(ctx); err != nil {
			outcome, resultErr = "unknown", errors.Join(resultErr, err)
		}
	}()
	ref := message.To.Conversation()
	store, err := op.Delivery(ctx)
	if err != nil {
		return "", err
	}
	lead := op.Custody
	unlock, err := op.teams.LockConversation(ctx, ref.Session.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
	if err != nil {
		return "", err
	}
	defer unlock()
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedCommunication, Session: ref.Session,
		Member: "lead", Conversation: ref.NativeID, ExternalID: message.ID}
	digest := inputdelivery.ManagedTextSHA256(message.Envelope)
	selection := communication.SnajpagentDeliverySelection(grant, message)
	row, err := store.Load(ctx, key)
	if err != nil && (recoverOnly || !errors.Is(err, inputdelivery.ErrNotFound)) {
		return "", err
	}
	if recoverOnly && err == nil && row.Claim != nil && row.Claim.InstanceID != lead.Owner.InstanceID {
		continuity, err := loadSnajpagentLeadWriterContinuity(ctx, op.config.Scope, lead, nil)
		if err != nil {
			return "unknown", err
		}
		interval, ok := continuity.ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
		if !ok || interval.Outgoing == nil || !communicationPreviousTerminal(row) ||
			row.Intent.BindingRevision < interval.FromRevision ||
			row.Intent.Frontier.Sequence != 0 && !interval.ContainsFrontier(sessionview.DirectWatermark(row.Intent.Frontier)) ||
			row.InputProof.Sequence != 0 && !interval.Contains(row.InputProof.Sequence, 0) ||
			row.Validate(ref.Session.Workspace) != nil {
			return "unknown", teamruntime.ErrSnajpagentTeamHeld
		}
		issuer := lead
		issuer.Owner, issuer.Binding = interval.Owner, op.Original
		original := communication.SnajpagentLifecycleInput{Record: message, Selection: selection, Envelope: message.Envelope}
		if message.SnajpagentDelivery == nil || !archiveCommunicationMatches(row, original, ref, issuer, interval.Binding.Revision) {
			return "unknown", teamruntime.ErrSnajpagentTeamHeld
		}
		indexed, err := store.Claimed(ctx, *row.Claim)
		if err != nil || !reflect.DeepEqual(indexed, row) {
			return "unknown", teamruntime.ErrSnajpagentTeamHeld
		}
		if !row.InputIssued {
			return "refused", op.Check(ctx)
		}
		return string(row.InputProof.State), op.Check(ctx)
	}
	found := err == nil
	runtime, err := hostcontroller.New(op.config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return "", err
	}
	group, err := verifySnajpagentHistoryOwner(ctx, runtime, lead)
	if err != nil {
		return "", err
	}
	dotdir, executable := op.leadCaller().Identity.Directory, filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	client, peer, err := ownerlaunch.ConnectView(ctx, dotdir, executable, lead.Owner, group)
	if err != nil {
		return "", err
	}
	defer client.Close()
	check := func(ctx context.Context) error { return errors.Join(op.Check(ctx), peer(ctx)) }
	save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) error {
		if err := check(ctx); err != nil {
			return err
		}
		won, err := store.CAS(ctx, prior, next, func(ctx context.Context, row inputdelivery.ManagedAttempt) error {
			if row.Key != key || row.Intent.Selection != selection {
				return teamruntime.ErrSnajpagentTeamConflict
			}
			return ctx.Err()
		})
		if err == nil && !won {
			return inputdelivery.ErrConflict
		}
		return err
	}
	var admit func(context.Context) error
	var selected sessionview.Controller
	mode := "steer"
	var directRevision string
	if !recoverOnly {
		if message.SnajpagentDelivery != nil || persist == nil || issue == nil {
			return "", teamruntime.ErrSnajpagentTeamConflict
		}
		if found {
			// A crash before publishing the Communication reference may
			// reuse only the exact existing unissued destination reservation.
			if row.InputIssued {
				return "unknown", teamruntime.ErrSnajpagentTeamHeld
			}
		} else {
			state, err := client.NextState(ctx)
			if err != nil {
				return "", err
			}
			var frontier sessionview.DirectWatermark
			if !state.Active {
				pin, err := openSnajpagentDirectPin(ctx, dotdir, executable, lead.Owner, group)
				if err != nil {
					return "", err
				}
				defer pin.close()
				state = pin.initial
				frontier = sessionview.DirectWatermark{Sequence: pin.snapshot.Sequence, End: pin.snapshot.End, SHA256: pin.snapshot.SHA256}
				if !snajpagentDirectIdle(state, frontier, client.Identity()) {
					return "", teamruntime.ErrSnajpagentTeamHeld
				}
				mode, directRevision = "direct", state.ProtectedDirectRevision
			}
			if !state.Active && mode != "direct" || state.Active && !snajpagentNativeID.MatchString(state.ActiveTurnID) {
				return "", teamruntime.ErrSnajpagentTeamHeld
			}
			if mode == "direct" && (!client.Supports(sessionview.DirectSubmitCapability) ||
				state.ManagedNewSelectV1 && directRevision == "") || mode == "steer" && !client.Supports(string(sessionview.TurnSteer)) {
				return "", teamruntime.ErrSnajpagentTeamHeld
			}
			id := inputdelivery.Digest([]string{"snajpagent-communication", selection, message.ID})[:32]
			if id == lead.Input.RequestID {
				return "", inputdelivery.ErrConflict
			}
			if !client.Supports("receipts") || !client.Supports("control") || !snajpagentStopExecution(lead, state) {
				return "", teamruntime.ErrSnajpagentTeamHeld
			}
			delivery := snajpagentDeliveryStore{managed: store, scope: inputdelivery.ManagedProvisionScope{
				WorkspaceName: op.config.Scope.WorkspaceName, Workspace: ref.Session.Workspace, StoreVersion: 2}}
			claimCheck, release, err := s.lockSnajpagentWriterClaims(ctx, delivery, unix.LOCK_SH)
			if err != nil {
				return "", err
			}
			defer release()
			target := stop.Target{Execution: agentbackend.ExecutionHandle{Conversation: ref, Generation: lead.Owner.InstanceID},
				OriginalRoot: lead.Owner.SessionID, BindingRevision: op.Original.Revision, Owner: lead.Owner}
			stops := stop.Store{Root: s.config.UserStateRoot}
			retained, err := openAdmittedSnajpagentReceipt(ctx, op.config.Scope, op.admit)
			if err != nil {
				return "", err
			}
			defer retained.directory.Close()
			if !matchesSnajpagentLeadCommitment(lead, retained.receipt) || stops.CheckRetiredNativeIDs(target, id) != nil || !s.snajpagentProtectedPaging() {
				return "", teamruntime.ErrSnajpagentTeamHeld
			}
			current := &snajpagentHistoryLead{custody: lead, binding: lead.Binding, originalBinding: op.Original, receipt: retained.receipt, teamHeld: true,
				audience: snajpagentHistoryAudience{receipt: op.config.Scope, handle: target.Execution, receiptSHA256: retained.facts.ReceiptSHA256, deletionEpoch: retained.facts.DeletionHistorySHA256}}
			s.bindSnajpagentInitialSelection(current)
			recipient, settled, prior, checkAction, err := s.admitSnajpagentLeadInput(ctx, current, target, group, state, check)
			if err != nil {
				return "", err
			}
			admit = func(ctx context.Context) error {
				if err := checkAction(ctx); err != nil {
					return err
				}
				worker := lead.Spec.Worker
				if mode == "direct" {
					if worker.NativeTeamFallback || worker.NativeDirect {
						_, err := s.snajpagentDirectEnrollment(ctx, state, snajpagentGatewayDeliveryAllowsExpiry(worker, retained.receipt, recipient), checkAction)
						return err
					}
					return nil
				}
				return recheckSnajpagentComposerEnrollment(ctx, s.config.SnajpagentNew, state, recipient, inputdelivery.ComposerSteer, checkAction, worker, retained.receipt)
			}
			if !communicationPastStop(state, settled) || prior.PauseID == id || prior.CancelID == id {
				return "", teamruntime.ErrSnajpagentTeamHeld
			}
			if err := admit(ctx); err != nil {
				return "", err
			}
			selected, err = client.AcquireController(ctx)
			if err != nil {
				return "", err
			}
			if err := s.requireSnajpagentManagedClaimMisses(ctx, delivery, ref, lead.Owner, id); err != nil {
				return "", err
			}
			if err := claimCheck(); err != nil {
				return "", err
			}
			row = inputdelivery.ManagedAttempt{Schema: 1, Key: key, Claim: &inputdelivery.ManagedClaim{
				SessionID: lead.Owner.SessionID, InstanceID: lead.Owner.InstanceID, RequestID: id},
				Intent: inputdelivery.ManagedIntent{Caller: message.From.Slug(), Target: ref.NativeID,
					Incarnation: ref.Incarnation, BindingRevision: lead.Binding.Revision, Selection: selection, Operation: message.ID,
					Mode: inputdelivery.ManagedCommunication, Wire: message.Envelope, TurnID: state.ActiveTurnID,
					Frontier: inputdelivery.ManagedFrontier(frontier), TextSHA256: digest}}
			if mode == "direct" {
				row.Intent.ControllerGeneration = selected.Generation
			}
			row.Intent.Detail = snajpagentCommunicationDetail(lead.Owner, directRevision)
			if err := save(nil, row); err != nil {
				return "", err
			}
		}
	}
	if row.Claim == nil || row.Retired && row.InputIssued || row.Claim.InstanceID != lead.Owner.InstanceID || row.Claim.SessionID != lead.Owner.SessionID ||
		row.Intent.Incarnation != ref.Incarnation || row.Intent.BindingRevision < op.Original.Revision ||
		row.Intent.BindingRevision > lead.Binding.Revision || !recoverOnly && row.Intent.BindingRevision != lead.Binding.Revision ||
		row.Intent.Wire != message.Envelope || row.Intent.TextSHA256 != digest || row.Intent.Selection != selection {
		return "unknown", teamruntime.ErrSnajpagentTeamHeld
	}
	var detail struct {
		Revision string `json:"revision"`
	}
	if json.Unmarshal(row.Intent.Detail, &detail) != nil ||
		string(row.Intent.Detail) != string(snajpagentCommunicationDetail(lead.Owner, detail.Revision)) {
		return "unknown", teamruntime.ErrSnajpagentTeamHeld
	}
	if row.Intent.TurnID == "" {
		mode = "direct"
	}
	reference := communication.SnajpagentDelivery{Instance: row.Claim.InstanceID, RequestID: row.Claim.RequestID,
		Mode: mode, WireSHA256: digest, Outcome: "unknown"}
	if recoverOnly {
		saved := message.SnajpagentDelivery
		if saved == nil || saved.Instance != reference.Instance || saved.RequestID != reference.RequestID ||
			saved.Mode != reference.Mode || saved.WireSHA256 != reference.WireSHA256 {
			return "unknown", teamruntime.ErrSnajpagentTeamHeld
		}
		if row.InputProof.State == inputdelivery.ManagedProofAccepted || row.InputProof.State == inputdelivery.ManagedProofRefused {
			return string(row.InputProof.State), check(ctx)
		}
	} else if err := persist(reference); err != nil {
		return "unknown", err
	}
	// A cold reservation no longer owns its original controller. Saving its
	// reference permits inspection and never reacquires control to issue it.
	if !row.InputIssued && (recoverOnly || selected.Generation == 0) {
		if !row.Retired {
			next := row
			next.Retired = true
			if err := save(&row, next); err != nil {
				return "unknown", err
			}
		}
		return "refused", nil
	}
	observe := func() (inputdelivery.ManagedInputProof, error) {
		input := inputdelivery.ManagedInputProof{RequestID: reference.RequestID, TurnID: row.Intent.TurnID, Detail: json.RawMessage(`{"schema":1}`)}
		var status sessionview.ReceiptStatus
		if mode == "direct" {
			var revisions []string
			if detail.Revision != "" {
				revisions = append(revisions, detail.Revision)
			}
			target, err := sessionview.NewDirectRequest(client.Identity(), reference.RequestID, row.Intent.ControllerGeneration,
				sessionview.DirectWatermark(row.Intent.Frontier), row.Intent.Wire, revisions...)
			if err != nil {
				return inputdelivery.ManagedInputProof{}, err
			}
			var receipt sessionview.DirectReceipt
			if recoverOnly {
				receipt, err = client.LookupDirectReceipt(ctx, target)
			} else {
				receipt, err = client.SubmitDirect(ctx, selected, target, row.Intent.Wire)
			}
			if err != nil || !receipt.ScopedFor(target) {
				return inputdelivery.ManagedInputProof{}, err
			}
			status, input.Event, input.Sequence = receipt.Status, receipt.Event, receipt.Sequence
		} else {
			target := sessionview.TurnRequest{Owner: client.Identity(), RequestID: reference.RequestID, TurnID: row.Intent.TurnID}
			var receipt sessionview.TurnReceipt
			var err error
			if recoverOnly {
				receipt, err = client.LookupTurnReceipt(ctx, target, sessionview.TurnSteer)
			} else {
				receipt, err = client.Steer(ctx, selected, target, row.Intent.Wire)
			}
			if err != nil || receipt.Request != target || receipt.Operation != sessionview.TurnSteer {
				return inputdelivery.ManagedInputProof{}, err
			}
			status, input.Event, input.Sequence = receipt.Status, receipt.Event, receipt.Sequence
		}
		switch status {
		case sessionview.Committed:
			input.State = inputdelivery.ManagedProofAccepted
		case sessionview.Pending:
			input.State = inputdelivery.ManagedProofPending
		case sessionview.Rejected:
			input.State = inputdelivery.ManagedProofRefused
		default:
			return inputdelivery.ManagedInputProof{}, nil
		}
		return input, nil
	}
	var proof inputdelivery.ManagedInputProof
	if recoverOnly {
		proof, err = observe()
	} else {
		err = issue(func() error {
			if err := admit(ctx); err != nil {
				return err
			}
			next := row
			next.InputIssued = true
			if err := save(&row, next); err != nil {
				return err
			}
			row = next
			if err := check(ctx); err != nil {
				return err
			}
			var err error
			proof, err = observe()
			return err
		})
	}
	if err != nil || proof.State == "" {
		return "unknown", err
	}
	if row.InputProof.State != proof.State {
		next := row
		next.InputProof = proof
		if err := save(&row, next); err != nil {
			return "unknown", err
		}
	}
	return string(proof.State), check(ctx)
}

func snajpagentCommunicationDetail(owner ownerlaunch.Owner, revision string) []byte {
	data, _ := json.Marshal(map[string]any{"boot": owner.BootID, "pid": owner.PID, "revision": revision,
		"schema": 1, "start": owner.StartTicks})
	return data
}

// A peer cannot restart a recipient that the operator just stopped.
func communicationPastStop(state sessionview.State, settled stop.Settled) bool {
	return settled.OperationID == "" || state.Sequence > settled.FinalIdle.Sequence && state.End > settled.FinalIdle.End
}

func communicationPreviousTerminal(row inputdelivery.ManagedAttempt) bool {
	if !row.InputIssued {
		return row.Retired
	}
	return !row.Retired && archiveTeamTerminal(row)
}
