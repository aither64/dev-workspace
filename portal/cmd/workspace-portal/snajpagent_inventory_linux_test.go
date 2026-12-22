package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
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

func TestSnajpagentInventoryRecoveryBudget(t *testing.T) {
	lock, err := os.OpenFile(filepath.Join(t.TempDir(), "transition.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name        string
		recovery    bool
		parentLimit time.Duration
		wantProofs  int
	}{
		{name: "four stopped proofs", recovery: true, wantProofs: 4},
		{name: "ordinary deadline", wantProofs: 2},
		{name: "earlier caller deadline", recovery: true, parentLimit: 4 * time.Second, wantProofs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent := t.Context()
				if tc.parentLimit != 0 {
					var cancel context.CancelFunc
					parent, cancel = context.WithTimeout(parent, tc.parentLimit)
					defer cancel()
				}
				ctx, cancel := retainedInventoryReadContext(parent, tc.recovery)
				defer cancel()
				proofs := 0
				for _, record := range []string{"covered archive", "cold archive", "resumed removal", "live removal"} {
					if !retainedInventoryHasLock(int(lock.Fd()), "exclusive") {
						t.Fatalf("lost transition exclusion before %s", record)
					}
					// Observed guest host inspections took about 2.5 seconds each.
					select {
					case <-time.After(2750 * time.Millisecond):
						proofs++
					case <-ctx.Done():
					}
					if ctx.Err() != nil {
						break
					}
				}
				if proofs != tc.wantProofs {
					t.Fatalf("completed %d exact host proof windows, want %d", proofs, tc.wantProofs)
				}
			})
		})
	}
}

func TestSnajpagentInventoryChecksUnpinnedDeclarationBeforeAbsence(t *testing.T) {
	for _, tc := range []struct {
		name           string
		initial, final string
		denyAdmission  int
		want           string
		loads, admits  int
	}{
		{name: "absent stays absent", want: "absent", loads: 2, admits: 3},
		{name: "unrelated stays unrelated", initial: "unrelated", want: "absent", loads: 2, admits: 3},
		{name: "absent becomes paired", final: "paired", want: "hold", loads: 2, admits: 3},
		{name: "unrelated becomes paired", initial: "unrelated", final: "paired", want: "hold", loads: 2, admits: 3},
		{name: "absent becomes malformed", final: "malformed", want: "hold", loads: 2, admits: 3},
		{name: "unrelated becomes malformed", initial: "unrelated", final: "malformed", want: "hold", loads: 2, admits: 3},
		{name: "unrelated becomes matching legacy", initial: "unrelated", final: "legacy", want: "hold", loads: 2, admits: 3},
		{name: "absent becomes unreadable", final: "unusable", want: "hold", loads: 2, admits: 3},
		{name: "stable matching legacy", initial: "legacy", want: "absent", loads: 3, admits: 3},
		{name: "pinned legacy owner changes", initial: "legacy", final: "wrong owner", want: "unknown", loads: 3, admits: 3},
		{name: "pinned legacy layout changes", initial: "legacy", final: "changed layout", want: "unknown", loads: 3, admits: 3},
		{name: "initial paired refusal", initial: "paired", want: "hold", loads: 1, admits: 1},
		{name: "initial malformed refusal", initial: "malformed", want: "hold", loads: 1, admits: 1},
		{name: "initial admission refusal", denyAdmission: 1, want: "hold", admits: 1},
		{name: "pre-scan admission refusal", denyAdmission: 2, want: "unknown", loads: 1, admits: 2},
		{name: "post-scan admission refusal", denyAdmission: 3, want: "unknown", loads: 1, admits: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			scope := portalweb.SnajpagentInventoryScope{
				WorkspaceName: "fixture", Workspace: filepath.Join(root, "workspace"),
				UserStateRoot: filepath.Join(root, "state"),
			}
			for _, dir := range []string{scope.Workspace, scope.UserStateRoot} {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			legacy := snajpagentNewAuthority{
				Schema: 1, WorkspaceName: scope.WorkspaceName, WorkspaceRoot: scope.Workspace,
				OwnerUID: os.Geteuid(), OwnerHome: root, StateRoot: filepath.Join(root, "native"),
				GatewayProvider: "test-gateway", HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore,
			}
			path := filepath.Join(root, "authority.json")
			replace := func(mode string) {
				t.Helper()
				if mode == "" {
					return
				}
				next := path + ".next"
				if mode == "unusable" {
					if err := os.Mkdir(next, 0700); err != nil {
						t.Fatal(err)
					}
				} else {
					authority := legacy
					switch mode {
					case "unrelated":
						authority.WorkspaceName = "other"
					case "paired":
						authority.Schema, authority.GatewayTurns = 3, "read"
					case "malformed":
						authority.Schema = 3 // Missing gateway_turns.
					case "wrong owner":
						authority.OwnerUID++
					case "changed layout":
						authority.StateRoot += "-other"
					}
					data, err := json.Marshal(authority)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(next, data, 0444); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Rename(next, path); err != nil {
					t.Fatal(err)
				}
			}
			replace(tc.initial)
			loads, admits := 0, 0
			load := func() (snajpagentNewAuthority, error) {
				loads++
				data, err := readSnajpagentAuthorityFile(path, uint32(os.Geteuid()))
				if err != nil {
					return snajpagentNewAuthority{}, err
				}
				return decodeSnajpagentNewAuthority(data)
			}
			admit := func(context.Context) error {
				admits++
				if admits == tc.denyAdmission {
					return errSnajpagentInventory
				}
				if admits == 3 {
					// The empty workspace scan has sealed its paths. The
					// installed declaration lives outside those paths.
					replace(tc.final)
				}
				return nil
			}
			answer, err := readRetainedSnajpagentInventory(t.Context(), scope, admit, load)
			disposition := answer.Disposition
			if err == errSnajpagentInventory && answer.Version == 0 {
				disposition = "hold"
			}
			if disposition != tc.want || loads != tc.loads || admits != tc.admits {
				t.Fatalf("inventory = %+v, %v, loads %d, admissions %d; want %s, %d, %d",
					answer, err, loads, admits, tc.want, tc.loads, tc.admits)
			}
		})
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

func TestSnajpagentInventoryDeclarationReopen(t *testing.T) {
	legacy := snajpagentNewAuthority{
		Schema: 1, WorkspaceName: "fixture", WorkspaceRoot: "/work/fixture", OwnerUID: 1000,
		OwnerHome: "/home/fixture", StateRoot: "/state/native", GatewayProvider: "test-gateway",
		HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore,
	}
	enabled := legacy
	enabled.Schema, enabled.GatewayTextV1 = 2, true
	for _, want := range []snajpagentNewAuthority{legacy, enabled} {
		pinned, err := decodeFixtureSnajpagentAuthority(t, want)
		if err != nil || pinned != want {
			t.Fatalf("inventory could not pin schema %d: %v", want.Schema, err)
		}
		for _, next := range []snajpagentNewAuthority{legacy, enabled} {
			current, err := decodeFixtureSnajpagentAuthority(t, next)
			if err != nil || current.StateRoot != pinned.StateRoot || current.HostHelper != pinned.HostHelper ||
				(current == pinned) != (next.Schema == want.Schema) {
				t.Fatalf("inventory schema %d reopened schema %d as %+v, %v", want.Schema, next.Schema, current, err)
			}
		}
	}
}
