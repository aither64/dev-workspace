package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSnajpagentInventoryRequiresTheInheritedFlock(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "transition.lock")
	owner, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	foreign, err := os.OpenFile(lock, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	for _, mode := range []struct {
		lock int
		kind string
	}{{unix.LOCK_SH, "shared"}, {unix.LOCK_EX, "exclusive"}} {
		if err := unix.Flock(int(owner.Fd()), mode.lock); err != nil {
			t.Fatal(err)
		}
		dup, err := unix.FcntlInt(owner.Fd(), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			t.Fatal(err)
		}
		got := retainedInventoryHasLock(dup, mode.kind)
		unix.Close(dup)
		if !got || retainedInventoryHasLock(int(foreign.Fd()), mode.kind) {
			t.Fatalf("did not distinguish the original %s open description", mode.kind)
		}
		if err := unix.Flock(int(owner.Fd()), unix.LOCK_UN); err != nil {
			t.Fatal(err)
		}
		if retainedInventoryHasLock(int(owner.Fd()), mode.kind) {
			t.Fatal("unlocked description still appeared to own exclusion")
		}
	}
}

func TestSnajpagentInventoryPrivateArguments(t *testing.T) {
	args := []string{
		"--workspace", "/work/example", "--workspace-name", "example", "--registry", "/state/registry.json",
		"--state-root", "/state", "--package-root", "/pkg", "--host-profile", "/state/profile",
		"--transition-lock", "/state/transition.lock", "--lock-mode", "exclusive", "--profile-identity", "null",
	}
	if _, err := parseRetainedInventory(args); err != nil {
		t.Fatal(err)
	}
	for i, value := range map[int]string{0: "--workspace-name", 1: "/work/../bad", 13: "/foreign/transition.lock", 15: "none", 17: "[]"} {
		bad := slices.Clone(args)
		bad[i] = value
		if _, err := parseRetainedInventory(bad); err != errSnajpagentInventory {
			t.Errorf("private arguments change at %d was not refused", i)
		}
	}
}
