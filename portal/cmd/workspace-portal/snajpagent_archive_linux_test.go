//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
)

func TestSnajpagentArchiveTeamCatalogQualification(t *testing.T) {
	catalogDenied := errors.New("catalog unavailable")
	authorityChanged := errors.New("Team paths changed")
	exclusionLost := errors.New("Archive exclusion lost")
	var loads, admissions, currentChecks int
	var catalogErr, authorityErr, admissionErr error
	command := func() func(context.Context) error {
		return newSnajpagentArchiveTeamCheck(func(ctx context.Context) error {
			admissions++
			return errors.Join(admissionErr, ctx.Err())
		}, func(ctx context.Context) error {
			currentChecks++
			return errors.Join(authorityErr, ctx.Err())
		}, func() error {
			loads++
			return catalogErr
		})
	}
	ctx := t.Context()
	check := command()
	if loads != 0 {
		t.Fatal("catalog loaded before Team use")
	}
	for range 3 {
		if err := check(ctx); err != nil {
			t.Fatalf("valid Team check: %v", err)
		}
	}
	authorityErr = authorityChanged
	if err := check(ctx); !errors.Is(err, authorityChanged) {
		t.Fatalf("changed Team authority: %v", err)
	}
	authorityErr, admissionErr = nil, exclusionLost
	if err := check(ctx); !errors.Is(err, exclusionLost) {
		t.Fatalf("lost Archive exclusion: %v", err)
	}
	admissionErr = nil
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := check(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Team check: %v", err)
	}

	// A new command has to qualify even if the previous Archive had
	// already proved the catalog and left a drained receipt.
	catalogErr = catalogDenied
	reentry := command()
	if err := reentry(ctx); !errors.Is(err, catalogDenied) {
		t.Fatalf("fresh command bypassed missing catalog: %v", err)
	}
	catalogErr = nil
	if err := reentry(ctx); !errors.Is(err, catalogDenied) {
		t.Errorf("failed qualification was not retained: %v", err)
	}
	if err := command()(ctx); err != nil {
		t.Fatalf("further fresh command could not qualify: %v", err)
	}
	if loads != 3 || admissions != 9 || currentChecks != 9 {
		t.Errorf("catalog loads=%d, Archive checks=%d, current checks=%d, want 3, 9, 9", loads, admissions, currentChecks)
	}
}

func TestParseSnajpagentArchiveRequiresExactBorrowedScope(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	args := []string{
		"--workspace", filepath.Join(root, "workspace"),
		"--workspace-name", "work",
		"--registry", filepath.Join(root, "registry.json"),
		"--state-root", state,
		"--package-root", filepath.Join(root, "package"),
		"--host-profile", filepath.Join(root, "profile"),
		"--transition-lock", filepath.Join(state, "transition.lock"),
		"--authority-dir", filepath.Join(root, "authority"),
		"--slug", "2026-12-11-example",
		"--operation-id", strings.Repeat("a", 64),
		"--transition-fd", "7",
		"--creation-fd", "8",
		"--runtime-fd", "9",
	}
	got, err := parseSnajpagentArchive(args)
	if err != nil || got.transitionFD != 7 || got.creationFD != 8 || got.runtimeFD != 9 || got.operation != strings.Repeat("a", 64) {
		t.Fatalf("valid archive scope = %+v, %v", got, err)
	}
	for _, change := range []func([]string){
		func(v []string) { v[0] = "--slug" },
		func(v []string) { v[1] = "/" },
		func(v []string) { v[19] = strings.Repeat("A", 64) },
		func(v []string) { v[21] = "8" },
		func(v []string) { v[23] = "7" },
		func(v []string) { v[13] = filepath.Join(root, "other.lock") },
	} {
		bad := append([]string(nil), args...)
		change(bad)
		if _, err := parseSnajpagentArchive(bad); !errors.Is(err, errSnajpagentArchive) {
			t.Fatalf("invalid archive scope admitted: %q, %v", bad, err)
		}
	}
	worktree := append(append([]string(nil), args[:18]...), "--transition-fd", "7", "--runtime-fd", "9")
	got, err = parseSnajpagentRuntimeLocks(worktree, true)
	if err != nil || !got.worktree || got.transitionFD != 7 || got.runtimeFD != 9 || got.creationFD != 0 {
		t.Fatalf("valid worktree scope = %+v, %v", got, err)
	}
	if _, err := parseSnajpagentRuntimeLocks(args, true); !errors.Is(err, errSnajpagentArchive) {
		t.Fatal("worktree command accepted an archive lifecycle scope")
	}
	worktree[len(worktree)-1] = "7"
	if _, err := parseSnajpagentRuntimeLocks(worktree, true); !errors.Is(err, errSnajpagentArchive) {
		t.Fatal("worktree command accepted identical runtime and transition descriptors")
	}
}

func TestSnajpagentArchiveSampleReportsProtectedHistoryHold(t *testing.T) {
	for _, tc := range []struct {
		name                                             string
		kind                                             string
		err                                              error
		continuation, stopped, pending, denied, canceled bool
		want                                             string
	}{
		{name: "fresh unsupported", kind: "archive", err: history.ErrProtectedUnsupported,
			want: "Could not verify the protected session history. The session remains open."},
		{name: "generic unavailable", kind: "archive", err: history.ErrHelperUnavailable},
		{name: "native limit", kind: "archive", err: history.ErrHelperLimit},
		{name: "native contradiction", kind: "archive", err: history.ErrProtectedCoverage},
		{name: "continue", kind: "archive", err: history.ErrProtectedUnsupported, continuation: true},
		{name: "stopped", kind: "archive", err: history.ErrProtectedUnsupported, stopped: true},
		{name: "delete", kind: "delete", err: history.ErrProtectedUnsupported},
		{name: "durable journal", kind: "archive", err: history.ErrProtectedUnsupported, pending: true},
		{name: "authority changed", kind: "archive", err: history.ErrProtectedUnsupported, denied: true},
		{name: "canceled", kind: "archive", err: history.ErrProtectedUnsupported, canceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			options := snajpagentArchiveOptions{workspace: t.TempDir(), slug: "example",
				kind: tc.kind, continuation: tc.continuation}
			if tc.stopped {
				options.archivedFrom = strings.Repeat("a", 64)
			}
			if tc.pending {
				dir := filepath.Join(options.workspace, "worktrees", ".locks")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				journal := fmt.Sprintf(`{"schema":2,"slug":"example","workspace":%q,"phase":"clusters_released","mode":"complete","operation_id":%q}`,
					options.workspace, strings.Repeat("a", 64))
				if err := os.WriteFile(filepath.Join(dir, "example.archive.json"), []byte(journal), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.canceled {
				cancel()
			}
			scope := snajpagentArchiveCommandScope{ctx: ctx, options: options, check: func(ctx context.Context) error {
				if tc.denied {
					return errSnajpagentArchive
				}
				return ctx.Err()
			}}
			err := scope.archiveSampleError(errors.Join(tc.err, errors.New("fixture detail")), errSnajpagentArchive)
			want := tc.want
			if want == "" {
				want = errSnajpagentArchive.Error()
			}
			if err == nil || err.Error() != want {
				t.Fatalf("archive sample error = %v, want %q", err, want)
			}
		})
	}
}
