package web

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

type snajpagentPlanRequestKey struct{}

const snajpagentImplementPlanText = "Implement the plan."

func (s *Server) snajpagentImplementPlan(w http.ResponseWriter, req *http.Request, slug string) bool {
	scope := s.snajpagentHistoryScope(slug)
	selectors := req.Header.Values(snajpagentPlanSelectionHeader)
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(slug)
	managed := err == nil && binding.Backend == snajpagentNewBackend
	if !managed && len(selectors) == 0 {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	runtime, transport := s.snajpagentHistoryIssuer(), newSnajpagentHistoryTransport(w)
	scopeValues := req.Header.Values(snajpagentConversationScopeHeader)
	if !managed || runtime == nil || transport == nil || !s.snajpagentWebIngress(req) ||
		req.URL.Path != "/api/sessions/"+slug+"/implement-plan" || !snajpagentPrivateHTTP1(req) ||
		len(scopeValues) != 1 || len(selectors) != 1 || !messageDigestPattern.MatchString(selectors[0]) ||
		len(req.TransferEncoding) != 0 || req.Body == nil || req.ContentLength <= 0 {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return true
	}
	grant, _ := runtime.observedHistoryGrant(scope)
	if grant == nil || grant.scope != scopeValues[0] || grant.audience.archived || s.checkSnajpagentPlan(req.Context(), "recover") != nil {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return true
	}
	if _, status := stageSnajpagentHTTPBody(req.Context(), req, transport); status != 0 {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, http.StatusText(status), status)
		})
		return true
	}
	transport.refusal = req.Context()
	body, ok := s.decodeImplementPlanRequest(transport, req)
	if !ok {
		transport.finish()
		return true
	}
	transport.refusal = nil
	if body.PlanContextVersion != 2 || !snajpagentNativeID.MatchString(body.PlanTurnID) ||
		!messageDigestPattern.MatchString(body.PlanSHA256) || body.PlanText != "" ||
		!queueClientMessageIDPattern.MatchString(body.ClientUserMessageID) {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		})
		return true
	}
	ctx, cancel := context.WithTimeout(req.Context(), 20*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, snajpagentHistoryGrantKey{}, grant)
	ctx = context.WithValue(ctx, snajpagentHistoryWriteKey{}, transport)
	if body.Action == "new" || body.Action == "recover" && (body.Name != "" || body.CreationDate != "" || body.Provider != "") {
		s.serveSnajpagentPlanTransfer(w, req.WithContext(ctx), transport, grant, selectors[0], body)
		return true
	}
	if (body.Action != "same" && body.Action != "recover") || body.Name != "" || body.CreationDate != "" || body.Provider != "" ||
		body.Sensitive || body.Team != nil || body.CatalogDigest != nil || body.Model != nil || body.ReasoningEffort != nil ||
		body.BrowserNotificationsEnabled != nil || body.AutomaticGoals != nil {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		})
		return true
	}
	ctx = context.WithValue(ctx, snajpagentWebDirectKey{}, selectors[0])
	ctx = context.WithValue(ctx, snajpagentWebDirectRetryKey{}, body.Action == "recover")
	ctx = context.WithValue(ctx, snajpagentPlanRequestKey{}, body)
	s.serveSnajpagentPlanSame(w, req.WithContext(ctx), slug, body)
	return true
}

func (s *Server) serveSnajpagentPlanSame(w http.ResponseWriter, req *http.Request, slug string, body implementPlanRequest) {
	ctx := req.Context()
	unknown := &codex.UnknownSendOutcomeError{Err: sessionlaunch.ErrHeld}
	withhold := func() {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) { s.writeMessageDeliveryError(w, unknown) })
	}
	target, err := s.resolveSnajpagentWebDirect(ctx, slug)
	if err != nil {
		withhold()
		return
	}
	defer target.Release()
	op, ok := target.Operations.Send.(*snajpagentWebDirect)
	if !ok || body.Action == "same" && !target.Capabilities.Send || op.Lock(ctx) != nil {
		withhold()
		return
	}
	defer op.Unlock()
	result, err := op.Send(ctx, op.identity, backend.SendRequest{
		Message: snajpagentImplementPlanText, ClientUserMessageID: body.ClientUserMessageID,
		Retry: body.Action == "recover", ActionContext: "plan:" + body.PlanTurnID + ":" + body.PlanSHA256,
	})
	if err != nil || !op.publishing {
		withhold()
		return
	}
	switch result.Outcome {
	case backend.Accepted:
		if result.Receipt.ClientUserMessageID != body.ClientUserMessageID {
			s.writeMessageDeliveryError(op.transport, unknown)
			return
		}
		s.writeJSON(op.transport, http.StatusAccepted, result.Receipt)
	case backend.Pending:
		s.writeJSON(op.transport, http.StatusConflict, map[string]any{
			"error": "Message delivery is pending.", "code": "message_pending", "pending": true,
			"clientUserMessageId": body.ClientUserMessageID, "delivery": "",
		})
	case backend.NotSubmitted:
		s.writeMessageDeliveryError(op.transport, unsentRecovery(errors.New("the displayed plan is stale; review the latest plan before implementing it")))
	default:
		s.writeMessageDeliveryError(op.transport, unknown)
	}
}

// Capture on the held original source. Opening its journal is a passive effect.
func (s *Server) captureSnajpagentPlan(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead) (snajpagentPlanProposal, error) {
	var zero snajpagentPlanProposal
	services := s.snajpagentHistory.services.protected
	if lead.audience != grant.audience || !services.turns || !s.snajpagentProtectedPaging() {
		return zero, sessionlaunch.ErrHeld
	}
	custody := lead.custody
	group, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
	if err != nil {
		return zero, err
	}
	_, continuity, err := lead.historyWriterContinuity(ctx, group)
	if err != nil {
		return zero, err
	}
	pin, err := services.open(ctx, grant.helpers, snajpagentProtectedSourceRequest{
		dotdir: filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir"), executable: filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent"),
		cgroup: group, owner: custody.Owner, ref: grant.audience.handle.Conversation, policyRevision: grant.policyRevision,
		initialID: custody.Input.RequestID, initialSequence: custody.Input.Sequence, paging: true, turns: true,
		fork: lead.fork, continuity: continuity,
	})
	if err != nil || pin.close == nil {
		return zero, sessionlaunch.ErrHeld
	}
	defer pin.close()
	source, ok := pin.source.(snajpagentFinalPageSource)
	if !ok || pin.observe == nil {
		return zero, sessionlaunch.ErrHeld
	}
	_, answer, err := source.ReadFinalPage(ctx, history.PageRequest{
		Target: grant.audience.handle.Conversation, Watermark: pin.bound, Before: pin.bound.Sequence + 1,
	})
	if err != nil || answer == nil {
		return zero, sessionlaunch.ErrHeld
	}
	state, err := pin.observe(ctx)
	if err != nil || state.Active {
		return zero, sessionlaunch.ErrHeld
	}
	return s.snajpagentPlanProposalAt(ctx, lead, answer, pin.bound, state)
}
