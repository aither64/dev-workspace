package web

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// requireRegisteredWorkspace runs inside the creation controller's existing
// transition SH admission, after any destination lock waits. The controller
// retains the lock through its effects and calls again on cold retry. The
// descriptor identifies the configured lock file. The caller owns its flock.
func (s *Server) requireRegisteredWorkspace(ctx context.Context, transition *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.config.CheckWorkspaceRegistration == nil || s.config.WorkspaceName == "" || s.config.Workspace == "" {
		return errors.New("workspace registry admission is unavailable")
	}
	if transition == nil || s.config.TransitionLock == "" {
		return errors.New("workspace registry admission requires the transition lock")
	}
	held, err := transition.Stat()
	if err != nil || !held.Mode().IsRegular() {
		return errors.New("workspace registry admission requires the current transition lock")
	}
	current, err := os.Lstat(s.config.TransitionLock)
	if err != nil || !os.SameFile(held, current) {
		return errors.New("workspace registry admission requires the current transition lock")
	}
	if err := s.config.CheckWorkspaceRegistration(ctx, s.config.WorkspaceName, s.config.Workspace); err != nil {
		return fmt.Errorf("verify workspace registration: %w", err)
	}
	return ctx.Err()
}
