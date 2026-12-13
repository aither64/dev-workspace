package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const (
	snajpagentPlanSameHeader      = "X-Workspace-Plan-Same"
	snajpagentPlanTransferHeader  = "X-Workspace-Plan-Transfer"
	snajpagentPlanRowHeader       = "X-Workspace-Plan-Row"
	snajpagentPlanSelectionHeader = "X-Workspace-Plan-Selection"
)

type snajpagentFinalPageSource interface {
	history.Source
	ReadFinalPage(context.Context, history.PageRequest) (history.NativePage, *history.ProtectedFinalAnswer, error)
}

// A request negotiates the witness on its newest read only. The same decoded
// page still flows through the normal protected transcript and byte checks.
type snajpagentPlanPageSource struct {
	snajpagentFinalPageSource
	bound  history.Watermark
	allow  func(context.Context) bool
	answer *history.ProtectedFinalAnswer
}

func (s *snajpagentPlanPageSource) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	if req.Watermark != s.bound || req.Before != s.bound.Sequence+1 || !s.allow(ctx) {
		return s.snajpagentFinalPageSource.ReadHistoryPage(ctx, req)
	}
	page, answer, err := s.ReadFinalPage(ctx, req)
	if err == nil {
		s.answer = answer
	}
	return page, err
}

func (s *Server) checkSnajpagentPlan(ctx context.Context, action string) error {
	installed := s.config.SnajpagentNew
	if installed == nil || !installed.ManagedSessionV1 ||
		installed.CheckOperator == nil || installed.CheckOperator(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	if s.config.SnajpagentNew != installed {
		return sessionlaunch.ErrHeld
	}
	if action == "recover" {
		return ctx.Err()
	}
	if installed.GatewayTurns != GatewayTurnsWrite {
		return sessionlaunch.ErrHeld
	}
	var check func(context.Context) error
	switch action {
	case "same":
		if s.snajpagentProtectedDirect() && s.snajpagentHistory.services.protected.admitSend != nil {
			check = installed.CheckPlanSame
		}
	case "new":
		if s.snajpagentWebCapability() != nil {
			check = installed.CheckPlanTransfer
		}
	}
	if check == nil || check(ctx) != nil || s.config.SnajpagentNew != installed {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (s *Server) snajpagentPlanHistory(pinned snajpagentPinnedHistory) *snajpagentPlanPageSource {
	source, ok := pinned.source.(snajpagentFinalPageSource)
	if !ok || !s.snajpagentHistory.services.protected.turns {
		return nil
	}
	return &snajpagentPlanPageSource{snajpagentFinalPageSource: source, bound: pinned.bound, allow: func(ctx context.Context) bool {
		return s.checkSnajpagentPlan(ctx, "same") == nil || s.checkSnajpagentPlan(ctx, "new") == nil
	}}
}

type snajpagentPlanProposal struct {
	answer        history.ProtectedFinalAnswer
	bound         history.Watermark
	selection     snajpagentFrontierSelection
	revision      string
	stopOperation string
}

func (s *Server) snajpagentPlanProposalAt(ctx context.Context, lead *snajpagentHistoryLead, answer *history.ProtectedFinalAnswer,
	bound history.Watermark, state sessionview.State,
) (snajpagentPlanProposal, error) {
	if answer == nil || (history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) != bound ||
		!snajpagentStopExecution(lead.custody, state) {
		return snajpagentPlanProposal{}, sessionlaunch.ErrHeld
	}
	selection, err := s.snajpagentComposerSelection(ctx, lead, state)
	if err != nil {
		return snajpagentPlanProposal{}, err
	}
	return snajpagentPlanProposal{answer: *answer, bound: bound, selection: selection, revision: state.ProtectedDirectRevision}, nil
}

func (p snajpagentPlanProposal) seal(key [32]byte, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead, action string) string {
	ref := grant.audience.handle.Conversation
	exact, err := json.Marshal(struct {
		Action, Grant, Policy, Epoch, Receipt, ReceiptSHA string
		Scope                                             SnajpagentReceiptScope
		Session, Conversation                             string
		Owner                                             ownerlaunch.Owner
		BindingRevision                                   uint64
		Watermark                                         history.Watermark
		Selection                                         snajpagentFrontierSelection
		StopOperation                                     string
		Revision, Turn, Response, Item, Row, TextSHA      string
	}{
		Action: action, Grant: grant.scope, Policy: grant.policyRevision, Epoch: grant.audience.deletionEpoch,
		Receipt: lead.receipt.ReceiptID, ReceiptSHA: grant.audience.receiptSHA256, Scope: grant.audience.receipt,
		Session: ref.Session.Incarnation, Conversation: ref.Incarnation, Owner: lead.custody.Owner,
		BindingRevision: lead.binding.Revision, Watermark: p.bound, Selection: p.selection, Revision: p.revision,
		Turn: p.answer.TurnID, Response: p.answer.ResponseID, Item: p.answer.ItemID, Row: p.answer.RowID, TextSHA: planDigest(p.answer.Text), StopOperation: p.stopOperation,
	})
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("dev-workspace/snajpagent/plan-selection-v1\x00"))
	mac.Write(exact)
	return hex.EncodeToString(mac.Sum(nil))
}

func (p snajpagentPlanProposal) matches(key [32]byte, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	body implementPlanRequest, selector string,
) bool {
	return messageDigestPattern.MatchString(selector) && hmac.Equal([]byte(selector), []byte(p.seal(key, grant, lead, body.Action))) &&
		body.PlanTurnID == p.answer.TurnID && body.PlanSHA256 == planDigest(p.answer.Text)
}

func (p snajpagentPlanProposal) creationSource(grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead, selector string) snajpagentPlanRequest {
	ref := grant.audience.handle.Conversation
	return snajpagentPlanRequest{
		SourceSlug: ref.Session.Slug, SourceReceiptID: lead.receipt.ReceiptID, SourceReceiptSHA256: grant.audience.receiptSHA256,
		SourceDeletionHistorySHA256: grant.audience.deletionEpoch, SourceSessionIncarnation: ref.Session.Incarnation,
		SourceLeadIncarnation: ref.Incarnation, SourceOwner: lead.custody.Owner, SourceSelection: p.selection,
		SourceSensitive: grant.audience.sensitive, Selector: selector, Watermark: ownerlaunch.ForkWatermark(p.bound),
		TurnID: p.answer.TurnID, ResponseID: p.answer.ResponseID, ItemID: p.answer.ItemID, RowID: p.answer.RowID,
		Text: p.answer.Text, TextSHA256: planDigest(p.answer.Text),
	}
}
