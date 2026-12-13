//go:build linux

package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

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
