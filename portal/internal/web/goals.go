package web

import (
	"context"
	"errors"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

// scopedGoalClient is independent of the transcript/queue wrapper chain. The
// resolver retains normal runtime/team/mutation ownership through its call.
type scopedGoalClient struct {
	server  *Server
	scope   userstate.GoalPolicyScope
	reader  conversation.GoalReader
	writer  conversation.GoalWriter
	stopper conversation.GoalStopper
	turns   conversation.GoalTurnReader
}

func (c scopedGoalClient) check(thread string, newWork bool) error {
	if thread != c.scope.Thread {
		return backend.ErrGoalUnavailable
	}
	summary, err := session.Find(c.scope.Workspace, c.scope.Slug)
	if err != nil {
		return backend.ErrGoalUnavailable
	}
	scope, err := workspacecodex.GoalPolicyScope(c.scope.Workspace, c.scope.Slug, c.scope.Root, thread, c.server.config.UserStateRoot)
	if err != nil || scope != c.scope {
		return backend.ErrGoalUnavailable
	}
	if summary.Codex.BindingSchema >= 3 {
		store, err := teamruntime.NewStore(c.server.config.UserStateRoot, c.scope.Workspace)
		if err != nil {
			return err
		}
		current, err := store.ResolveHistoryConversation(c.scope.Slug, c.scope.Root, "lead", c.scope.Root)
		if err != nil || current.ThreadID != thread {
			return backend.ErrGoalUnavailable
		}
	} else if c.scope.Root != thread {
		return backend.ErrGoalUnavailable
	}
	if newWork {
		policy, err := (userstate.GoalPolicyStore{Root: c.server.config.UserStateRoot, Workspace: c.scope.Workspace}).Load(c.scope)
		if err != nil {
			return err
		}
		if policy.Pending {
			return userstate.ErrGoalPolicyPending
		}
	}
	return nil
}

func (c scopedGoalClient) GetGoal(ctx context.Context, thread string) (*codex.Goal, error) {
	if err := c.check(thread, false); err != nil {
		return nil, err
	}
	return c.reader.GetGoal(ctx, thread)
}
func (c scopedGoalClient) SetGoal(ctx context.Context, thread string, p codex.GoalSetParams) (codex.Goal, error) {
	newWork := p.Objective != nil || p.TokenBudget.Present || p.Status != nil && *p.Status == codex.GoalActive
	if err := c.check(thread, newWork); err != nil {
		return codex.Goal{}, err
	}
	if p.Origin != codex.GoalOriginUser {
		return codex.Goal{}, errors.New("browser goal provenance is fixed to user")
	}
	return c.writer.SetGoal(ctx, thread, p)
}
func (c scopedGoalClient) ClearGoal(ctx context.Context, thread string, origin codex.GoalMutationOrigin) (bool, error) {
	if err := c.check(thread, false); err != nil {
		return false, err
	}
	if origin != codex.GoalOriginUser {
		return false, errors.New("browser goal provenance is fixed to user")
	}
	return c.writer.ClearGoal(ctx, thread, origin)
}
func (c scopedGoalClient) StopGoal(ctx context.Context, thread string) (codex.GoalStopResult, error) {
	if err := c.check(thread, false); err != nil {
		return codex.GoalStopResult{}, err
	}
	return c.stopper.StopGoal(ctx, thread)
}
func (c scopedGoalClient) ActiveTurnID(ctx context.Context, thread string) (string, error) {
	if err := c.check(thread, false); err != nil {
		return "", err
	}
	if c.turns == nil {
		return "", backend.ErrGoalUnavailable
	}
	return c.turns.ActiveTurnID(ctx, thread)
}

func (s *Server) codexGoalOperations(slug, root, thread string, write, stop bool) backend.Operations {
	scope, err := workspacecodex.GoalPolicyScope(s.config.Workspace, slug, root, thread, s.config.UserStateRoot)
	if err != nil {
		return backend.Operations{}
	}
	reader, _ := s.config.Codex.(conversation.GoalReader)
	writer, _ := s.config.Codex.(conversation.GoalWriter)
	stopper, _ := s.config.Codex.(conversation.GoalStopper)
	turns, _ := s.config.Codex.(conversation.GoalTurnReader)
	c := scopedGoalClient{server: s, scope: scope, reader: reader, writer: writer, stopper: stopper, turns: turns}
	var readPort conversation.GoalReader
	var writePort conversation.GoalWriter
	var stopPort conversation.GoalStopper
	if reader != nil {
		readPort = c
	}
	if write && reader != nil && writer != nil {
		writePort = c
	}
	if stop && stopper != nil {
		stopPort = c
	}
	return conversation.CodexGoalOperations(readPort, writePort, stopPort, c)
}
