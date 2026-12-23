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
	var objective snajpagentGoalFieldProof
	if change.Action == backend.GoalEdit {
		wait, cancel := context.WithTimeout(ctx, snajpagentSnapshotTimeout)
		objective, err = d.readGoalField(wait, read, change.ID, backend.GoalDirectoryObjective, nil, permit)
		cancel()
		if err != nil {
			return zero, err
		}
		defer objective.release()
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
	if objective.check != nil && objective.check(ctx) != nil {
		return zero, backend.ErrGoalUnavailable
	}
	if d.checkOriginalIdle && change.Action != backend.GoalPause {
		if err := read.checkMutationReady(ctx); err != nil {
			return zero, err
		}
	}
	if err := permit(ctx); err != nil {
		return zero, err
	}
	controller, err := read.client.AcquireController(ctx)
	if errors.Is(err, sessionview.ErrControllerBusy) {
		return zero, backend.ErrGoalEditBusy
	}
	if err != nil || permit(ctx) != nil || objective.check != nil && objective.check(ctx) != nil {
		return zero, backend.ErrGoalUnavailable
	}
	if change.Action == backend.GoalEdit {
		// Release the objective proof before the edit advances the goal revision,
		// then recheck the write and field permissions before dispatch.
		objective.release()
		if err := permit(ctx); err != nil {
			return zero, err
		}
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

// A failed idle retained B lead still looks idle in STATE. This passive check
// observes the native failure latch without taking a Send generation. Choose
// one request shape using the exact first accounting page at this revision.
func (read snajpagentGoalRead) checkMutationReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, snajpagentSnapshotTimeout)
	defer cancel()
	page, err := read.client.ReadGoalAccountingPage(ctx, read.native, nil)
	if err != nil {
		return snajpagentGoalReadError(err)
	}
	watermark := sessionview.DirectWatermark{Sequence: read.state.Sequence, End: read.state.End, SHA256: read.state.SHA256}
	if len(page.Goals) == 0 {
		if page.Next != nil || read.state.ActiveGoals.ActiveGoalCount != 0 {
			return backend.ErrGoalUnavailable
		}
		err = read.client.SnapshotReady(ctx, watermark)
	} else {
		err = read.client.GoalSnapshotReady(ctx, watermark, read.native.GoalSetRevision)
	}
	switch {
	case err == nil:
		return ctx.Err()
	case errors.Is(err, sessionview.ErrSnapshotBusy):
		return backend.ErrGoalEditBusy
	case errors.Is(err, sessionview.ErrSnapshotConflict):
		return backend.ErrGoalStale
	default:
		return backend.ErrGoalUnavailable
	}
}
