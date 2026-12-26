//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func (services *snajpagentProtectedHistoryServices) historyReadSteps(reader string) bool {
	return reader != "" && services.readStepReader != nil && services.readStepReader(reader)
}

func (s *Server) snajpagentLandingReadSteps(ctx context.Context, services *snajpagentProtectedHistoryServices,
	lead *snajpagentHistoryLead,
) bool {
	if services.readStepReader == nil || services.openReader == nil || !services.turns || !s.snajpagentProtectedPaging() {
		return false
	}
	executable := filepath.Join(lead.custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	reader, err := services.openReader(ctx, executable)
	return err == nil && services.historyReadSteps(reader)
}

// Begin a read step only after the caller has resolved the exact granted
// operation. Room uses the canonical body of its decoded irc-read action.
// A header on any other operation cannot enter the helper protocol.
func beginSnajpagentReadStep(ctx context.Context, grant *snajpagentHistoryGrant, handle, operation, selector string,
	qualified bool,
) (context.Context, *history.ReadStep, error) {
	if handle == "" {
		return ctx, nil, nil
	}
	if !qualified || grant == nil || grant.helpers == nil || grant.audience.archived || grant.ctx.Err() != nil {
		return ctx, nil, sessionlaunch.ErrHeld
	}
	scope, err := json.Marshal([2]string{operation, selector})
	if err != nil {
		return ctx, nil, err
	}
	step, err := grant.helpers.BeginReadStep(ctx, handle, sha256.Sum256(scope))
	if err != nil {
		return ctx, nil, err
	}
	return step.Context(ctx), step, nil
}

// bindReadProgress authorizes only the step result. The route keeps the
// fresh pin and publication fence through the existing transport's flush.
func (w *snajpagentHistoryTransport) bindReadProgress(ctx context.Context, progress *history.ReadProgress,
	check func(context.Context) error,
) error {
	if check == nil || w.stepProgress != nil || check(ctx) != nil || ctx.Err() != nil || w.boundJSON(ctx) != nil {
		progress.Discard()
		return sessionlaunch.ErrHeld
	}
	w.stepProgress = progress
	w.checkPublication = check
	return nil
}

func (w *snajpagentHistoryTransport) writeReadProgress() error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	return json.NewEncoder(w).Encode(struct {
		Continuation string `json:"continuation"`
	}{w.stepProgress.Continuation})
}
