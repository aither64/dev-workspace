//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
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
		return verifySnajpagentCommunicationEndpoint(ctx, endpoint, op)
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

func (c snajpagentCommunication) Lookup(ctx context.Context, grant communication.PiGrantRecord,
	message communication.PiMessageRecord,
) (outcome string, resultErr error) {
	s := c.server
	if message.SnajpagentDelivery == nil {
		return "", inputdelivery.ErrConflict
	}
	op, err := c.open(ctx, message.To, false)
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
	if err != nil {
		return "", err
	}
	if row.Claim != nil && row.Claim.InstanceID != lead.Owner.InstanceID {
		continuity, err := loadSnajpagentLeadWriterContinuity(ctx, op.config.Scope, lead, nil)
		if err != nil {
			return "unknown", err
		}
		interval, ok := continuity.ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
		if !ok || interval.Outgoing == nil || !row.InputIssued || row.Retired || !archiveTeamTerminal(row) ||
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
		return string(row.InputProof.State), op.Check(ctx)
	}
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
	mode := "steer"
	if row.Claim == nil || row.Retired || row.Claim.InstanceID != lead.Owner.InstanceID || row.Claim.SessionID != lead.Owner.SessionID ||
		row.Intent.Incarnation != ref.Incarnation || row.Intent.BindingRevision < op.Original.Revision ||
		row.Intent.BindingRevision > lead.Binding.Revision ||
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
	saved := message.SnajpagentDelivery
	if saved.Instance != reference.Instance || saved.RequestID != reference.RequestID ||
		saved.Mode != reference.Mode || saved.WireSHA256 != reference.WireSHA256 || !row.InputIssued {
		return "unknown", teamruntime.ErrSnajpagentTeamHeld
	}
	if row.InputProof.State == inputdelivery.ManagedProofAccepted || row.InputProof.State == inputdelivery.ManagedProofRefused {
		return string(row.InputProof.State), check(ctx)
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
			receipt, err := client.LookupDirectReceipt(ctx, target)
			if err != nil || !receipt.ScopedFor(target) {
				return inputdelivery.ManagedInputProof{}, err
			}
			status, input.Event, input.Sequence = receipt.Status, receipt.Event, receipt.Sequence
		} else {
			target := sessionview.TurnRequest{Owner: client.Identity(), RequestID: reference.RequestID, TurnID: row.Intent.TurnID}
			receipt, err := client.LookupTurnReceipt(ctx, target, sessionview.TurnSteer)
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
	proof, err := observe()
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
