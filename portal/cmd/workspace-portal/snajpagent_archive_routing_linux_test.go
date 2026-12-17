package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnajpagentLifecycleProfileProof(t *testing.T) {
	for _, worktree := range []bool{false, true} {
		args := []string{"--workspace", "/fixture/workspace", "--workspace-name", "fixture",
			"--registry", "/fixture/registry", "--state-root", "/fixture/state", "--package-root", "/fixture/app",
			"--host-profile", "/fixture/profile", "--transition-lock", "/fixture/state/transition.lock",
			"--authority-dir", "/fixture/authority", "--slug", "fixture", "--transition-fd", "3", "--runtime-fd", "4"}
		if !worktree {
			args = append(args, "--creation-fd", "5", "--operation-id", strings.Repeat("a", 64))
		}
		if old, err := parseSnajpagentRuntimeLocks(args, worktree); err != nil || old.hasProfileIdentity {
			t.Fatalf("ordinary profile proof = %+v, %v", old, err)
		}
		args = append(args, "--expected-profile-identity", `[1,42,3,4,5,6,"/fixture/app"]`)
		if paired, err := parseSnajpagentRuntimeLocks(args, worktree); err != nil ||
			!paired.hasProfileIdentity || paired.profileIdentity.inode != 42 || paired.packageRoot != "/fixture/app" {
			t.Fatalf("paired profile proof = %+v, %v", paired, err)
		}
		args[len(args)-1] = `[1,42,3,4,5,6]`
		if _, err := parseSnajpagentRuntimeLocks(args, worktree); err == nil {
			t.Fatal("accepted a partial profile identity")
		}
	}
}

func TestSnajpagentLifecycleUsesOrdinaryHelperWithoutPair(t *testing.T) {
	app := t.TempDir()
	executable := filepath.Join(app, "bin", "workspace-portal")
	if err := os.Mkdir(filepath.Dir(executable), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, nil, 0755); err != nil {
		t.Fatal(err)
	}
	selection, err := selectSnajpagentLifecycleCommand(serveOptions{packageRoot: app}, executable)
	if err != nil || selection != nil {
		t.Fatalf("ordinary command selected a pair: %v, %v", selection, err)
	}
}
