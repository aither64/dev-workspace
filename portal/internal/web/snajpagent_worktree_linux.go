package web

import (
	"context"
	"os"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

type repositoryCommandTrackingKey struct{}

// WithSnajpagentWorktree verifies an installed child command's exact ready
// lead. The caller owns and rechecks the inherited transition and runtime
// locks. This operation never opens a native connection or starts a worker.
func WithSnajpagentWorktree(ctx context.Context, config Config, runtime *os.File, slug string,
	check func(context.Context) error, operation func(context.Context) error,
) error {
	services := snajpagentHistoryServices(config)
	if runtime == nil || check == nil || services == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	teams, err := agentteams.LoadInstalled(config.PackageRoot)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	server := &Server{config: config, installedTeams: &teams,
		snajpagentHistory: &snajpagentHistoryRuntime{services: *services}}
	scope := server.snajpagentHistoryScope(slug)
	lead, err := server.openProtectedHistoryLeadFD(ctx, scope, runtime, check, nil, false, func() {})
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	defer lead.release()
	summary, err := readySnajpagentNavigationTracking(lead)
	if err != nil {
		return err
	}
	load := func(ctx context.Context, workspace, stateRoot, slug string) (*session.Summary, error) {
		if scope.Workspace != workspace || scope.UserStateRoot != stateRoot || scope.Slug != slug {
			return nil, sessionlaunch.ErrHeld
		}
		current, err := lead.reopen(ctx, scope)
		if err != nil || !reflect.DeepEqual(current, lead.custody) {
			return nil, sessionlaunch.ErrHeld
		}
		tracking, err := readySnajpagentNavigationTracking(lead)
		if err != nil || !reflect.DeepEqual(summary, tracking) {
			return nil, sessionlaunch.ErrHeld
		}
		return tracking, nil
	}
	if err := operation(context.WithValue(ctx, repositoryCommandTrackingKey{}, load)); err != nil {
		return err
	}
	_, err = load(ctx, scope.Workspace, scope.UserStateRoot, scope.Slug)
	return err
}

func loadRepositoryCommandTracking(ctx context.Context, workspace, stateRoot, slug string) (*session.Summary, error) {
	if load, ok := ctx.Value(repositoryCommandTrackingKey{}).(func(context.Context, string, string, string) (*session.Summary, error)); ok {
		return load(ctx, workspace, stateRoot, slug)
	}
	return session.Find(workspace, slug)
}
