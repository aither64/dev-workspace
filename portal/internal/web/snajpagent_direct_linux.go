package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/inputadapter"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

var errSnajpagentDirectReserved = fmt.Errorf("%w: original direct reservation is unissued", sessionlaunch.ErrHeld)

type snajpagentDirectIntent struct {
	Recipient                  agentbackend.ConversationRef
	BrowserID, Text, Selection string
	Frontier                   sessionview.DirectWatermark
}

// The caller owns transition SH. Client and Recheck are supplied only for
// passive recovery. Fresh work acquires its own single attested controller.
type snajpagentDirectAccess struct {
	Transition *os.File
	Provision  inputdelivery.ManagedProvisionScope
	Read       SnajpagentReceiptAdmit
	Client     *sessionview.Client
	Owner      ownerlaunch.Owner
	Recheck    func(context.Context) error
	closeStore func(context.Context, *inputdelivery.ManagedStore) error
}

type snajpagentDirectIssue struct {
	RequestID string
	host      snajpagentHistoryHost
	action    func(context.Context, snajpagentDirectIntent) error
	selection func(context.Context, snajpagentDirectIntent, ownerlaunch.JournalSnapshot, sessionview.State) error
	native    snajpagentDirectNative
}

// deliverSnajpagentDirect operates on the existing managed store. Opening the
// existing store borrows the caller's transition lock only for this call.
func (s *Server) deliverSnajpagentDirect(ctx context.Context, intent snajpagentDirectIntent,
	access snajpagentDirectAccess, issue *snajpagentDirectIssue,
) (result backend.SendResult, err error) {
	result.Outcome = backend.Unknown
	ref := intent.Recipient
	scope := SnajpagentReceiptScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace,
		UserStateRoot: s.config.UserStateRoot, Slug: ref.Session.Slug,
	}
	if !scope.valid() || ref.Session.Workspace != scope.Workspace || ref.Backend != snajpagentNewBackend ||
		ref.Member != "lead" || !messageDigestPattern.MatchString(ref.Incarnation) ||
		!snajpagentNativeID.MatchString(ref.NativeID) || s.requireRegisteredWorkspace(ctx, access.Transition) != nil {
		return result, sessionlaunch.ErrHeld
	}
	admission, err := checkSnajpagentReceiptAdmission(ctx, scope, access.Read)
	if err != nil || admission.ExpectedReceiptID == "" || admission.ExpectedReceiptSHA256 == "" {
		return result, sessionlaunch.ErrHeld
	}
	read := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || s.requireRegisteredWorkspace(ctx, access.Transition) != nil ||
			recheckSnajpagentReceiptAdmission(ctx, scope, access.Read, admission) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return admission, nil
	}
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
		Member: ref.Member, Conversation: ref.Incarnation, ExternalID: intent.BrowserID}
	if access.Provision.WorkspaceName != scope.WorkspaceName || access.Provision.Workspace != scope.Workspace ||
		access.Provision.StoreVersion < 0 || access.Provision.StoreVersion > 2 {
		return result, sessionlaunch.ErrHeld
	}
	provision := inputdelivery.ManagedProvisionScope{
		WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: access.Provision.StoreVersion,
	}
	gate := func(_ context.Context, run func() error) error { return run() }
	store, err := inputdelivery.OpenProvisionedManaged(ctx, scope.UserStateRoot, provision, gate)
	if err != nil {
		return result, err
	}
	defer func() {
		closeStore := func(ctx context.Context, store *inputdelivery.ManagedStore) error { return store.Close(ctx) }
		if access.closeStore != nil {
			closeStore = access.closeStore
		}
		closeErr := closeStore(context.WithoutCancel(ctx), store)
		_, readErr := read(ctx, scope)
		if closeErr != nil || readErr != nil {
			result = backend.SendResult{Outcome: backend.Unknown}
			err = errors.Join(err, closeErr, readErr)
		}
	}()

	// Resolve the logical attempt before inspecting candidate native IDs or
	// entering the fresh claim path.
	row, err := store.Load(ctx, key)
	if err != nil && !errors.Is(err, inputdelivery.ErrNotFound) {
		return result, err
	}
	missing := errors.Is(err, inputdelivery.ErrNotFound)
	if access.Owner.SessionID != ref.NativeID || !snajpagentNativeID.MatchString(access.Owner.InstanceID) ||
		access.Owner.PID <= 0 || access.Owner.StartTicks == 0 || access.Owner.BootID == "" {
		return result, sessionlaunch.ErrHeld
	}
	delivery := snajpagentDirectDelivery{intent: intent, key: key, access: access, admission: admission, store: store}
	if !missing {
		if issue == nil {
			native := sessionview.Identity{SessionID: access.Owner.SessionID, InstanceID: access.Owner.InstanceID}
			if access.Client == nil || access.Recheck == nil || access.Client.Identity() != native {
				return result, sessionlaunch.ErrHeld
			}
			delivery.recheck = func(ctx context.Context) error {
				if err := access.Recheck(ctx); err != nil {
					return err
				}
				_, err := read(ctx, scope)
				return err
			}
		}
		return s.recoverSnajpagentDirect(ctx, scope, read, delivery, row, issue)
	}
	if issue == nil || issue.host == nil || issue.action == nil || issue.selection == nil ||
		access.Client != nil || access.Recheck != nil {
		return result, sessionlaunch.ErrHeld
	}
	claim := snajpagentDeliveryClaim{Recipient: ref, Owner: access.Owner, RequestID: issue.RequestID}
	guard := snajpagentDeliveryStore{managed: store, scope: access.Provision}
	lateKey := func() error {
		if _, err := store.Load(ctx, key); err == nil {
			return inputdelivery.ErrConflict
		} else if !errors.Is(err, inputdelivery.ErrNotFound) {
			return err
		}
		return nil
	}
	err = s.withSnajpagentDeliveryClaim(ctx, access.Transition, guard, claim, read, lateKey, func(proved snajpagentDeliveryClaim) error {
		if proved != claim {
			return sessionlaunch.ErrHeld
		}
		checkRead := func(ctx context.Context) error {
			_, err := read(ctx, scope)
			return err
		}
		openLead := func(ctx context.Context) (sessionlaunch.LeadCustody, error) {
			return delivery.readyLead(ctx, scope, read)
		}
		live, err := openSnajpagentDirectLive(ctx, intent, *issue, checkRead, openLead)
		if err != nil {
			return err
		}
		defer live.close()
		delivery.access.Client = live.client
		delivery.recheck = live.recheck
		result, err = delivery.issue(ctx, *issue, live)
		return err
	})
	return result, err
}

type snajpagentDirectDelivery struct {
	intent    snajpagentDirectIntent
	key       inputdelivery.ManagedKey
	access    snajpagentDirectAccess
	admission SnajpagentReceiptAdmission
	store     *inputdelivery.ManagedStore
	recheck   func(context.Context) error
}

func (d snajpagentDirectDelivery) reservation(id string, generation uint64) inputdelivery.ManagedAttempt {
	owner := d.access.Owner
	// Flat canonical detail extends the indexed native identity with the
	// process and exact accepted receipt that qualified it.
	detail, _ := json.Marshal(map[string]any{
		"boot": owner.BootID, "pid": owner.PID, "receipt_id": d.admission.ExpectedReceiptID,
		"receipt_sha256": d.admission.ExpectedReceiptSHA256, "schema": 1, "start": owner.StartTicks,
	})
	return inputdelivery.ManagedAttempt{
		Schema: 1, Key: d.key,
		Intent: inputdelivery.ManagedIntent{
			Caller: d.key.Member, Target: d.key.Conversation, Incarnation: d.intent.Recipient.Incarnation,
			BindingRevision: 3, Selection: d.intent.Selection, Operation: d.intent.BrowserID,
			Mode: inputdelivery.ManagedDirect, Wire: d.intent.Text, ControllerGeneration: generation,
			Frontier: inputdelivery.ManagedFrontier(d.intent.Frontier), TextSHA256: inputdelivery.ManagedTextSHA256(d.intent.Text), Detail: detail,
		},
		Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: id},
	}
}

func (d snajpagentDirectDelivery) bind(row inputdelivery.ManagedAttempt) (*inputadapter.DirectAdapter, backend.Identity, sessionview.DirectRequest, error) {
	identity := backend.Identity{BackendID: string(d.intent.Recipient.Backend), ConversationID: row.Claim.SessionID,
		ScopeKey: row.Key.Conversation, Directory: row.Key.Session.Workspace, Generation: row.Claim.InstanceID}
	target := inputadapter.Target{Identity: identity, OwnerInstance: row.Claim.InstanceID}
	attempt := inputadapter.Attempt{Identity: identity, OwnerInstance: row.Claim.InstanceID,
		Request: backend.SendRequest{ClientUserMessageID: row.Claim.RequestID, Message: row.Intent.Wire}}
	generation, frontier := row.Intent.ControllerGeneration, sessionview.DirectWatermark(row.Intent.Frontier)
	request, err := sessionview.NewDirectRequest(d.access.Client.Identity(), row.Claim.RequestID, generation, frontier, row.Intent.Wire)
	if err != nil {
		return nil, identity, request, err
	}
	adapter, err := inputadapter.BindDirect(target, attempt, generation, frontier)
	return adapter, identity, request, err
}

func (d snajpagentDirectDelivery) issue(ctx context.Context, issue snajpagentDirectIssue,
	live snajpagentDirectLive,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	row := d.reservation(issue.RequestID, live.controller.Generation)
	adapter, identity, request, err := d.bind(row)
	if err != nil {
		return held, err
	}
	admit := func() error { return live.admit(ctx, request) }
	if err := admit(); err != nil {
		return held, err
	}
	if err := d.save(ctx, nil, row); err != nil {
		return held, err
	}
	if err := admit(); err != nil {
		return held, err
	}
	issued := row
	issued.InputIssued = true
	if err := d.save(ctx, &row, issued); err != nil {
		return held, err
	}
	if err := admit(); err != nil {
		return held, err
	}
	observation, err := adapter.DispatchClient(ctx, identity, d.access.Client, live.controller, live.checkAction)
	if err != nil {
		var actionDenied snajpagentDirectActionDenied
		receipt := observation.Native
		if errors.As(err, &actionDenied) && receipt.ScopedFor(request) && receipt.Status != sessionview.Unknown {
			// Send authorization was withdrawn after the frame. Retain the
			// witness only under renewed read, peer and original Ready proof.
			// The caller still receives the uncertain outcome and we do not wait.
			if readErr := live.recheck(ctx); readErr != nil {
				return held, errors.Join(err, readErr)
			}
			if custodyErr := live.ready(ctx); custodyErr != nil {
				return held, errors.Join(err, custodyErr)
			}
			_, saveErr := d.retain(ctx, &issued, request, sessionview.DirectReceipt{}, observation)
			return held, errors.Join(err, saveErr)
		}
		return held, err
	}
	settled, err := d.retain(ctx, &issued, request, sessionview.DirectReceipt{}, observation)
	if err != nil || settled.Outcome != backend.Pending {
		return settled, err
	}
	// The Pending CAS completed before reading settlement on the same client.
	observation, err = adapter.AwaitClient(ctx, identity, d.access.Client, observation.Native, d.recheck)
	if err != nil {
		return held, err
	}
	pending, err := snajpagentSavedDirectReceipt(issued.InputProof, request)
	if err != nil {
		return held, err
	}
	return d.retain(ctx, &issued, request, pending, observation)
}

func (s *Server) recoverSnajpagentDirect(ctx context.Context, scope SnajpagentReceiptScope, read SnajpagentReceiptAdmit,
	d snajpagentDirectDelivery, row inputdelivery.ManagedAttempt, issue *snajpagentDirectIssue,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	// A store wait may outlive the read admission, even for an unissued row.
	if _, err := read(ctx, scope); err != nil {
		return held, err
	}
	original := d.reservation(row.Claim.RequestID, row.Intent.ControllerGeneration)
	if row.Retired || !reflect.DeepEqual(row.Intent, original.Intent) || *row.Claim != *original.Claim ||
		(issue != nil && issue.RequestID != row.Claim.RequestID) {
		return held, agentbackend.ErrBindingConflict
	}
	if !row.InputIssued {
		return held, errSnajpagentDirectReserved
	}
	if issue != nil {
		return held, sessionlaunch.ErrHeld
	}
	// Recovery uses the separate retained read admission with the original
	// runtime frozen against replacement. No fresh-work claim or controller.
	runtime, err := session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
	if err != nil {
		return held, err
	}
	defer runtime.Close()
	if err := d.recheck(ctx); err != nil {
		return held, err
	}
	if _, err := d.readyLead(ctx, scope, read); err != nil {
		return held, err
	}
	adapter, identity, request, err := d.bind(row)
	if err != nil {
		return held, err
	}
	saved, err := snajpagentSavedDirectReceipt(row.InputProof, request)
	if err != nil {
		return held, err
	}
	observation, err := adapter.LookupClient(ctx, identity, d.access.Client, saved, d.recheck)
	if err != nil {
		return held, err
	}
	return d.retain(ctx, &row, request, saved, observation)
}

func (d snajpagentDirectDelivery) readyLead(ctx context.Context, scope SnajpagentReceiptScope, read SnajpagentReceiptAdmit) (sessionlaunch.LeadCustody, error) {
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	ref := d.intent.Recipient
	if err != nil || binding.Backend != ref.Backend || binding.SessionIncarnation != ref.Session.Incarnation ||
		binding.Revision != 3 || len(binding.Conversations) != 1 ||
		binding.Conversations[0] != (session.BackendConversation{Address: "lead", Incarnation: ref.Incarnation, State: "ready", NativeID: ref.NativeID}) {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	lead, err := OpenSnajpagentReadyLead(ctx, scope, binding, read)
	if err != nil || lead.Spec.Worker.ManagedNewV1 == "" || lead.Owner != d.access.Owner {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	return lead, nil
}

func (d snajpagentDirectDelivery) save(ctx context.Context, prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) error {
	won, err := d.store.CAS(ctx, prior, next, func(ctx context.Context, candidate inputdelivery.ManagedAttempt) error {
		if !reflect.DeepEqual(candidate, next) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	})
	if err != nil {
		// An uncertain commit never grants permission to send. Read only the
		// original key; the next caller must still enter the passive path.
		_, readErr := d.store.Load(ctx, d.key)
		if errors.Is(readErr, inputdelivery.ErrNotFound) {
			readErr = nil
		}
		return errors.Join(err, readErr)
	}
	if !won {
		return inputdelivery.ErrConflict
	}
	return nil
}

func (d snajpagentDirectDelivery) retain(ctx context.Context, row *inputdelivery.ManagedAttempt, request sessionview.DirectRequest,
	saved sessionview.DirectReceipt, observed inputadapter.DirectResult,
) (backend.SendResult, error) {
	held := backend.SendResult{Outcome: backend.Unknown}
	if err := d.recheck(ctx); err != nil {
		return held, err
	}
	receipt := observed.Native
	// The store orders Pending above uncertainty. The adapter may return a
	// newer scoped Unknown while the durable row still retains Pending.
	if receipt != saved && receipt.Scoped && !(saved.Status == sessionview.Pending && receipt.Status == sessionview.Unknown) {
		proof, err := snajpagentDirectProof(receipt, request)
		if err != nil {
			return held, err
		}
		next := *row
		next.InputProof = proof
		if err := d.save(ctx, row, next); err != nil {
			return held, err
		}
		*row = next
	}
	if err := d.recheck(ctx); err != nil {
		return held, err
	}
	result := observed.SendResult
	if result.Outcome == backend.Accepted {
		result.Receipt.ClientUserMessageID = d.intent.BrowserID
	}
	return result, nil
}

// The claim and intent already carry the full original request. Detail encodes
// the only remaining receipt field, its bounded diagnostic, in a closed shape.
type snajpagentDirectProofDetail struct {
	Diagnostic string `json:"diagnostic"`
	Schema     int    `json:"schema"`
}

func snajpagentDirectProof(receipt sessionview.DirectReceipt, request sessionview.DirectRequest) (inputdelivery.ManagedInputProof, error) {
	if !receipt.ScopedFor(request) {
		return inputdelivery.ManagedInputProof{}, inputdelivery.ErrInvalid
	}
	state := inputdelivery.ManagedProofUnknown
	switch receipt.Status {
	case sessionview.Pending:
		state = inputdelivery.ManagedProofPending
	case sessionview.Committed:
		state = inputdelivery.ManagedProofAccepted
	case sessionview.Rejected:
		state = inputdelivery.ManagedProofRefused
	}
	detail, err := json.Marshal(snajpagentDirectProofDetail{Diagnostic: receipt.Detail, Schema: 1})
	return inputdelivery.ManagedInputProof{State: state, RequestID: request.RequestID,
		Event: receipt.Event, Sequence: receipt.Sequence, Detail: detail}, err
}

func snajpagentSavedDirectReceipt(proof inputdelivery.ManagedInputProof, request sessionview.DirectRequest) (sessionview.DirectReceipt, error) {
	if proof.State == "" {
		return sessionview.DirectReceipt{}, nil
	}
	var detail snajpagentDirectProofDetail
	if json.Unmarshal(proof.Detail, &detail) != nil || detail.Schema != 1 {
		return sessionview.DirectReceipt{}, inputdelivery.ErrInvalid
	}
	status := sessionview.Unknown
	switch proof.State {
	case inputdelivery.ManagedProofPending:
		status = sessionview.Pending
	case inputdelivery.ManagedProofAccepted:
		status = sessionview.Committed
	case inputdelivery.ManagedProofRefused:
		status = sessionview.Rejected
	}
	receipt := sessionview.DirectReceipt{Request: request, Status: status, Scoped: true,
		Sequence: proof.Sequence, Event: proof.Event, Detail: detail.Diagnostic}
	expected, err := snajpagentDirectProof(receipt, request)
	if err != nil || expected.State != proof.State || expected.RequestID != proof.RequestID ||
		proof.TurnID != "" || !bytes.Equal(expected.Detail, proof.Detail) {
		return sessionview.DirectReceipt{}, inputdelivery.ErrInvalid
	}
	return receipt, nil
}
