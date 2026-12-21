//go:build linux

package web

import (
	"context"
	"errors"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestSnajpagentPlainSendStopPriority(t *testing.T) {
	handle := agentbackend.ExecutionHandle{
		Conversation: agentbackend.ConversationRef{Session: agentbackend.SessionRef{Slug: "same-lead"}, Member: "lead"},
		Generation:   "original",
	}
	ctx := t.Context()
	var priority snajpagentPlainSendPriority
	stop := priority.awaitStop(handle)
	issueCtx, pass := newSnajpagentPlainSendPass(ctx)
	defer pass.finish()
	if release, err := priority.register(handle, pass); !errors.Is(err, sessionlaunch.ErrHeld) || release != nil {
		t.Fatal("late worker entered while verified Stop waited", err)
	}
	other := handle
	other.Generation = "other"
	releaseOther, err := priority.register(other, pass)
	if err != nil || issueCtx.Err() != nil {
		t.Fatal("Stop priority crossed execution generation", err)
	}
	releaseOther()
	stop()

	release, err := priority.register(handle, pass)
	if err != nil {
		t.Fatal("released Stop continued to suppress the worker", err)
	}
	defer release()
	started, finishCommit := make(chan struct{}), make(chan struct{})
	committed := make(chan error, 1)
	go func() {
		committed <- pass.commit(issueCtx, func(ctx context.Context) error {
			close(started)
			<-finishCommit
			return ctx.Err()
		})
	}()
	<-started
	stop = priority.awaitStop(handle)
	defer stop()
	select {
	case <-issueCtx.Done():
		close(finishCommit)
		t.Fatal("Stop canceled an in-flight SQL commit")
	default:
	}
	close(finishCommit)
	if err := <-committed; err != nil {
		t.Fatal("yield changed the issuing commit acknowledgment", err)
	}
	if err := pass.enterFrame(issueCtx); !errors.Is(err, context.Canceled) {
		t.Fatal("a worker that yielded entered the frame after its commit", err)
	}
}
