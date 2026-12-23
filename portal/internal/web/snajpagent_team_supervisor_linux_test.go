//go:build linux

package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

func TestSnajpagentSupervisorMemberRoutesChangedBootInspect(t *testing.T) {
	tests := []struct {
		name        string
		runtime     int
		creation    bool
		lifecycle   bool
		foreignHost bool
		operation   supervisor.WorkerOperation
		wantChecks  []bool
	}{
		{name: "published reader", runtime: unix.LOCK_SH, wantChecks: []bool{false}},
		{name: "no other reader", wantChecks: []bool{false}},
		{name: "cold reconciliation", runtime: unix.LOCK_EX, creation: true, wantChecks: []bool{true}},
		{name: "runtime exclusion alone", runtime: unix.LOCK_EX},
		{name: "creation exclusion alone", creation: true, wantChecks: []bool{false}},
		{name: "missing runtime", runtime: -1},
		{name: "pending lifecycle", runtime: unix.LOCK_SH, lifecycle: true},
		{name: "foreign host", runtime: unix.LOCK_SH, foreignHost: true},
		{name: "resume cannot enter live read", runtime: unix.LOCK_SH, operation: supervisor.WorkerWireResume},
	}
	errBoundary := errors.New("stop at the selected authority check")
	const slug = "2026-12-19-member-fixture"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspace, state, authority := t.TempDir(), t.TempDir(), t.TempDir()
			if err := os.Chmod(authority, 0700); err != nil {
				t.Fatal(err)
			}
			transitionPath := filepath.Join(state, "transition.lock")
			write := func(path, contents string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(transitionPath, "")
			write(filepath.Join(authority, slug+".creation.lock"), "")
			if tt.runtime != -1 {
				write(filepath.Join(authority, slug+".lock"), "")
			}
			var runtime *session.RuntimeLock
			var err error
			switch tt.runtime {
			case unix.LOCK_SH:
				runtime, err = session.TryLockExistingRuntimeShared(authority, slug)
			case unix.LOCK_EX:
				runtime, err = session.LockRuntimeExclusive(authority, slug)
			}
			if err != nil {
				t.Fatal(err)
			}
			if tt.creation {
				creation, err := session.LockCreation(authority, slug)
				if err != nil {
					t.Fatal(err)
				}
				defer creation.Close()
			}
			if tt.lifecycle {
				dir := filepath.Join(workspace, "worktrees", ".locks")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(dir, slug+".archive.json"), `{"schema":2,"slug":"`+slug+
					`","workspace":"`+workspace+`","phase":"clusters_released","mode":"complete","operation_id":"`+
					strings.Repeat("a", 64)+`"}`)
			}

			var checks []bool
			config := SnajpagentTeamConfig{
				Scope:       SnajpagentReceiptScope{Workspace: workspace, UserStateRoot: state, WorkspaceName: "fixture"},
				PackageRoot: "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture", HostStateRoot: state, AuthorityDir: authority,
				Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"},
				Check: func(_ context.Context, lock *os.File, write bool) error {
					checks = append(checks, write)
					if !sameSnajpagentHistoryLock(lock, transitionPath) {
						t.Error("authority check did not hold the exact transition lock")
					}
					return errBoundary
				},
			}
			host := supervisor.Observation{BootID: "current-boot", Descriptor: supervisor.Descriptor{
				Workspace: workspace, Slug: slug, AppStorePath: config.PackageRoot, ReplacesRequestID: "previous-host",
			}}
			if tt.foreignHost {
				host.Descriptor.AppStorePath += "-other"
			}
			operation := tt.operation
			if operation == "" {
				operation = supervisor.WorkerWireInspect
			}
			stage := supervisor.WorkerRequest{Action: supervisor.WorkerResume, IRCControl: true,
				ManagedResume: supervisor.ManagedResumeProjection{Owner: ownerlaunch.Owner{BootID: "previous-boot"}}}
			proof, err := SnajpagentSupervisorTeam(config, "").Member(t.Context(), host,
				supervisor.WorkerWireRequest{Operation: operation, Host: host.WorkerHost()}, stage)
			if err == nil || proof.Release != nil || !slices.Equal(checks, tt.wantChecks) {
				t.Fatalf("callback checks (write): got %v, want %v; error: %v", checks, tt.wantChecks, err)
			}
			if slices.Equal(tt.wantChecks, []bool{false}) && !errors.Is(err, errBoundary) {
				t.Fatalf("ordinary scope refusal was replaced: %v", err)
			}
			if tt.runtime == -1 && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing runtime was treated as contention: %v", err)
			}
			if runtime != nil {
				if err := runtime.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if tt.runtime != -1 {
				lock, err := session.LockRuntimeExclusive(authority, slug)
				if err != nil {
					t.Fatalf("callback retained the runtime lock after refusal: %v", err)
				}
				defer lock.Close()
			}
			transition, err := os.Open(transitionPath)
			if err != nil {
				t.Fatal(err)
			}
			defer transition.Close()
			if err := unix.Flock(int(transition.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				t.Fatalf("callback retained the transition lock after refusal: %v", err)
			}
		})
	}
}
