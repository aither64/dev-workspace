package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRegisteredWorkspaceAdmissionRequiresFreshCheckUnderTransition(t *testing.T) {
	ctx := context.Background()
	if err := newTestServer(t).requireRegisteredWorkspace(ctx, nil); err == nil {
		t.Fatal("enabled registry admission in an unconfigured embedded portal")
	}
	s := &Server{config: Config{
		WorkspaceName: "example", Workspace: t.TempDir(), TransitionLock: filepath.Join(t.TempDir(), "transition.lock"),
	}}
	if err := os.WriteFile(s.config.TransitionLock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	competing, err := os.OpenFile(s.config.TransitionLock, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer competing.Close()
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	calls := 0
	var admissionErr error
	s.config.CheckWorkspaceRegistration = func(_ context.Context, name, root string) error {
		calls++
		if name != s.config.WorkspaceName || root != s.config.Workspace {
			t.Fatalf("checked wrong workspace %q at %q", name, root)
		}
		if err := unix.Flock(int(competing.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("registry check ran without transition exclusion: %v", err)
		}
		return admissionErr
	}
	if err := s.requireRegisteredWorkspace(ctx, nil); err == nil {
		t.Fatal("accepted missing transition descriptor")
	}
	other, err := os.CreateTemp(t.TempDir(), "wrong-lock-")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := s.requireRegisteredWorkspace(ctx, other); err == nil || calls != 0 {
		t.Fatalf("checked registration with the wrong transition descriptor: %v, %d calls", err, calls)
	}
	if err := s.requireRegisteredWorkspace(ctx, transition); err != nil || calls != 1 {
		t.Fatalf("registered workspace rejected: %v, %d calls", err, calls)
	}
	admissionErr = errors.New("registration removed")
	if err := s.requireRegisteredWorkspace(ctx, transition); !errors.Is(err, admissionErr) || calls != 2 {
		t.Fatalf("stale registration reused: %v, %d calls", err, calls)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.requireRegisteredWorkspace(canceled, transition); !errors.Is(err, context.Canceled) || calls != 2 {
		t.Fatalf("canceled check reached registry: %v, %d calls", err, calls)
	}
}
