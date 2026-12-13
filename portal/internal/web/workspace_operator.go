package web

import (
	"context"
	"errors"
)

type workspaceOperatorKey struct{}

var errWorkspaceOperator = errors.New("workspace operator admission is unavailable")

// WithWorkspaceOperator is called by the serving transport after proving
// its Unix peer. Neither request headers nor session identity supply it.
func WithWorkspaceOperator(ctx context.Context, verify func(context.Context) error) context.Context {
	return context.WithValue(ctx, workspaceOperatorKey{}, verify)
}

// RequireWorkspaceOperator revalidates the original transport proof at use.
func RequireWorkspaceOperator(ctx context.Context) error {
	verify, _ := ctx.Value(workspaceOperatorKey{}).(func(context.Context) error)
	if verify == nil || ctx.Err() != nil || verify(ctx) != nil {
		return errWorkspaceOperator
	}
	return ctx.Err()
}
