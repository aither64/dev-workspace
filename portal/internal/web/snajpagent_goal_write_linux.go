package web

import (
	"context"
	"crypto/hmac"
	"errors"
	"net/http"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentWebGoalWriteKey struct{}

func (s *Server) stageSnajpagentGoalWrite(w http.ResponseWriter, req *http.Request) bool {
	origins := req.Header.Values("Origin")
	transport := newSnajpagentHistoryTransport(w)
	if !s.snajpagentCanonicalHost(req) || len(origins) != 1 || origins[0] != s.config.BaseURL ||
		!snajpagentPrivateHTTP1(req) || len(req.TransferEncoding) != 0 || req.Body == nil ||
		req.ContentLength <= 0 || transport == nil || s.verifySnajpagentGoalOperator(req.Context()) != nil {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return false
	}
	_, status := stageSnajpagentHTTPBody(req.Context(), req, transport)
	if status != 0 {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, http.StatusText(status), status)
		})
		return false
	}
	*req = *req.WithContext(context.WithValue(req.Context(), snajpagentWebGoalWriteKey{}, true))
	return true
}

func (d snajpagentGoalDirectory) MutateGoalDirectory(ctx context.Context, id backend.Identity,
	change backend.GoalDirectoryMutation,
) (backend.GoalDirectoryMutationResult, error) {
	var zero backend.GoalDirectoryMutationResult
	if !d.managed || d.write == nil {
		return zero, backend.ErrGoalUnavailable
	}
	read, err := d.open(ctx, id)
	if err != nil {
		return zero, err
	}
	defer read.client.Close()
	if !hmac.Equal([]byte(change.Scope), []byte(read.scope)) {
		return zero, backend.ErrGoalStale
	}
	permit := func(ctx context.Context) error {
		if read.check(ctx) != nil || d.write(ctx, id, read.state, change.Action) != nil ||
			read.check(ctx) != nil {
			return backend.ErrGoalUnavailable
		}
		if change.Action == backend.GoalEdit && (d.field == nil ||
			d.field(ctx, id, read.scope, change.ID, backend.GoalDirectoryObjective) != nil) {
			return backend.ErrGoalUnavailable
		}
		return nil
	}
	if err := permit(ctx); err != nil {
		return zero, err
	}
	if read.state.Active && change.Action != backend.GoalPause {
		return zero, backend.ErrGoalEditBusy
	}
	if change.Action == backend.GoalEdit {
		before, err := read.client.ReadGoalField(ctx, read.native, change.ID, sessionview.GoalObjective)
		if err != nil {
			return zero, snajpagentGoalReadError(err)
		}
		if !backend.GoalDirectoryObjective.Valid(before) || permit(ctx) != nil {
			return zero, backend.ErrGoalUnavailable
		}
	}
	requestID, err := snajpagentGoalRequestID()
	if err != nil {
		return zero, backend.ErrGoalUnavailable
	}
	request := sessionview.GoalRequest{Owner: d.owner, RequestID: requestID, Action: sessionview.GoalAction(change.Action),
		GoalID: change.ID, GoalSetRevision: read.native.GoalSetRevision, PolicyGeneration: read.state.GoalPolicy.Generation}
	if change.Objective != nil {
		request.Objective = *change.Objective
	}
	if change.TokenBudget.Present {
		request.Budget = sessionview.GoalBudget{Present: true, Unlimited: change.TokenBudget.Value == nil}
		if change.TokenBudget.Value != nil {
			if *change.TokenBudget.Value <= 0 {
				return zero, backend.ErrGoalUnavailable
			}
			request.Budget.Tokens = uint64(*change.TokenBudget.Value)
		}
	}
	controller, err := read.client.AcquireController(ctx)
	if errors.Is(err, sessionview.ErrControllerBusy) {
		return zero, backend.ErrGoalEditBusy
	}
	if err != nil || permit(ctx) != nil {
		return zero, backend.ErrGoalUnavailable
	}
	receipt, err := issueSnajpagentGoal(ctx, read.client, controller, request, d.connect, read.check)
	if err != nil {
		if errors.Is(err, sessionview.ErrInvalidInput) || errors.Is(err, sessionview.ErrUnsupported) {
			return zero, backend.ErrGoalUnavailable
		}
		return zero, backend.ErrGoalOutcomeUnknown
	}
	if err := permit(ctx); err != nil {
		return zero, backend.ErrGoalOutcomeUnknown
	}
	if receipt.Status == sessionview.Rejected {
		switch receipt.Event {
		case "conflict":
			return zero, backend.ErrGoalStale
		case "missing":
			return zero, backend.ErrGoalMissing
		case "busy":
			return zero, backend.ErrGoalEditBusy
		default:
			return zero, backend.ErrGoalUnavailable
		}
	}
	if receipt.Status != sessionview.Committed && receipt.Status != sessionview.Noop ||
		d.publish(ctx, id) != nil {
		return zero, backend.ErrGoalOutcomeUnknown
	}
	return backend.GoalDirectoryMutationResult{ID: receipt.GoalID,
		Scope: d.observationAt(receipt.GoalSetRevision, read.state.GoalPolicy)}, nil
}
