package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func inventoryFixtureScope(s *Server) SnajpagentInventoryScope {
	return SnajpagentInventoryScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace, UserStateRoot: s.config.UserStateRoot,
	}
}

func allowInventory(context.Context) error { return nil }

func TestSnajpagentManagedDeliveryColdAbsenceIsFixedAndStable(t *testing.T) {
	makeScope := func(t *testing.T) SnajpagentInventoryScope {
		t.Helper()
		root := t.TempDir()
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		return SnajpagentInventoryScope{WorkspaceName: "fixture", Workspace: filepath.Join(root, "workspace"), UserStateRoot: root}
	}
	t.Run("clean", func(t *testing.T) {
		scope := makeScope(t)
		checks := 0
		if err := CheckSnajpagentManagedDeliveryAbsent(t.Context(), scope, func(context.Context) error {
			checks++
			return nil
		}); err != nil || checks != 2 {
			t.Fatalf("clean managed delivery absence = %v, checks %d", err, checks)
		}
	})
	for name, candidate := range map[string]func(SnajpagentInventoryScope) string{
		"provisioning record": func(scope SnajpagentInventoryScope) string {
			return inputdelivery.ManagedProvisionPath(scope.UserStateRoot, scope.Workspace)
		},
		"database": func(scope SnajpagentInventoryScope) string {
			return inputdelivery.ManagedPath(scope.UserStateRoot, scope.Workspace)
		},
		"wal": func(scope SnajpagentInventoryScope) string {
			return inputdelivery.ManagedPath(scope.UserStateRoot, scope.Workspace) + "-wal"
		},
		"shm": func(scope SnajpagentInventoryScope) string {
			return inputdelivery.ManagedPath(scope.UserStateRoot, scope.Workspace) + "-shm"
		},
		"journal": func(scope SnajpagentInventoryScope) string {
			return inputdelivery.ManagedPath(scope.UserStateRoot, scope.Workspace) + "-journal"
		},
	} {
		t.Run(name, func(t *testing.T) {
			scope := makeScope(t)
			path := candidate(scope)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("retained"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := CheckSnajpagentManagedDeliveryAbsent(t.Context(), scope, allowInventory); !errors.Is(err, retainedInventoryUnsafe) {
				t.Fatalf("retained %s did not hold cold admission: %v", name, err)
			}
		})
	}
	t.Run("withdrawn", func(t *testing.T) {
		scope := makeScope(t)
		checks := 0
		err := CheckSnajpagentManagedDeliveryAbsent(t.Context(), scope, func(context.Context) error {
			checks++
			if checks == 2 {
				return errors.New("withdrawn")
			}
			return nil
		})
		if !errors.Is(err, retainedInventoryUnsafe) || checks != 2 {
			t.Fatalf("withdrawn cold absence = %v, checks %d", err, checks)
		}
	})
}

func assertInventory(t *testing.T, scope SnajpagentInventoryScope, disposition string, phases ...string) {
	t.Helper()
	got := ReadSnajpagentInventory(t.Context(), scope, allowInventory)
	if got.Version != 1 || got.Disposition != disposition || !reflect.DeepEqual(got.Phases, append([]string{}, phases...)) {
		t.Fatalf("inventory = %+v, want %s %v", got, disposition, phases)
	}
	data, err := json.Marshal(got)
	if err != nil || strings.Contains(string(data), scope.Workspace) || strings.Contains(string(data), "inventory-canary") {
		t.Fatalf("unsafe private reply: %s (%v)", data, err)
	}
}

func TestSnajpagentInventoryEmptyAndOrdinary(t *testing.T) {
	s, _, _, _ := snajpagentCompositionFixture(t)
	scope := inventoryFixtureScope(s)
	assertInventory(t, scope, "absent")
	ordinary := filepath.Join(scope.Workspace, "work", "ordinary")
	if err := os.MkdirAll(ordinary, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "schema: 1\nslug: ordinary\nrepositories: []\nartifacts: []\n"
	if err := os.WriteFile(filepath.Join(ordinary, session.ManifestName), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"plan.md":  "# Ordinary fixture\n",
		"state.md": "---\nlifecycle: active\n---\n",
	} {
		if err := os.WriteFile(filepath.Join(ordinary, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	assertInventory(t, scope, "absent")
	after, err := os.ReadFile(filepath.Join(ordinary, session.ManifestName))
	if err != nil || string(after) != manifest {
		t.Fatal("ordinary tracking changed")
	}

	// Navigation tolerates a plan rewrite, but transition inventory requires the file.
	plan := filepath.Join(ordinary, "plan.md")
	if err := os.Remove(plan); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Find(scope.Workspace, "ordinary"); err != nil {
		t.Fatalf("ordinary lookup lost the session during plan replacement: %v", err)
	}
	assertInventory(t, scope, "unknown")
	if err := os.WriteFile(plan, []byte("# Ordinary fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "absent")

	if err := provisionSnajpagentArchiveFixture(t.Context(), s, 2); err != nil {
		t.Fatal(err)
	}
	scope.HostStateRoot = t.TempDir()
	scope.ManagedSessionV1 = true
	scope.IncludeRetired = true
	assertInventory(t, scope, "absent")

	scope.IncludeRetired = false
	scope.RecoveryNative = "/nix/store/" + strings.Repeat("a", 32) + "-native/bin/snajpagent"
	assertInventory(t, scope, "unknown")
	scope.RecoveryApp = "/nix/store/" + strings.Repeat("b", 32) + "-app"
	assertInventory(t, scope, "recovery", "archive-drained")
}

func TestSnajpagentInventoryArchivedApp(t *testing.T) {
	original := "/nix/store/" + strings.Repeat("a", 32) + "-app"
	candidate := "/nix/store/" + strings.Repeat("b", 32) + "-app"

	// Exercise the package policy at the terminal join. Native and root
	// qualification are separate prerequisites before this policy is applied.
	for _, tc := range []struct {
		name      string
		cohort    bool
		covered   bool
		crossedOK bool
	}{
		{name: "resumable solo", covered: true},
		{name: "resumable team", cohort: true, covered: true},
		{name: "cold team", cohort: true},
		{name: "cold solo", crossedOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := SnajpagentArchiveRecord{Receipt: &sessionview.PrepareShutdownReceipt{
				Proof: sessionview.PrepareShutdownProof{DirectCovered: tc.covered},
			}}
			if tc.cohort {
				record.Cohort = &SnajpagentArchiveCohort{}
			}
			inv := retainedInventory{SnajpagentInventoryScope: SnajpagentInventoryScope{RecoveryApp: original}}
			if !inv.canRecoverArchivedApp(original, record) {
				t.Fatal("original app reader held")
			}
			inv.RecoveryApp = candidate
			if got := inv.canRecoverArchivedApp(original, record); got != tc.crossedOK {
				t.Fatalf("crossed app reader admitted = %t, want %t", got, tc.crossedOK)
			}
		})
	}
}

func TestSnajpagentInventoryOrdinaryGoalTemporary(t *testing.T) {
	s, _, _, _ := snajpagentCompositionFixture(t)
	scope := inventoryFixtureScope(s)
	directory := s.creationDirectory()
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(directory, ".goal-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	receipt := progressReceipt(s)
	receipt.DeletionHistorySHA256 = strings.Repeat("b", 64)
	receipt.Goal = "Private ordinary goal fixture."
	if err := s.saveCreation(receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(receipt.Goal); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "absent")
	assertManagedNewFile(t, file.Name(), []byte(receipt.Goal))
	link := filepath.Join(t.TempDir(), "extra-link")
	if err := os.Link(file.Name(), link); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file.Name(), []byte{0}, 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	if err := os.Remove(file.Name()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".goal-01.txt", ".goal-4294967296.txt", ".goal-unknown.txt"} {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(receipt.Goal), 0600); err != nil {
			t.Fatal(err)
		}
		assertInventory(t, scope, "unknown")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	assertInventory(t, scope, "absent")
}

func TestSnajpagentInventoryManifestlessWorktreePairHolds(t *testing.T) {
	s, _, _, _ := snajpagentCompositionFixture(t)
	scope := inventoryFixtureScope(s)
	const slug = "2026-12-11-manifestless"
	work := filepath.Join(scope.Workspace, "work", slug)
	group := filepath.Join(scope.Workspace, "worktrees", slug)
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "absent")
	if err := os.MkdirAll(group, 0700); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	for name, body := range map[string]string{
		"plan.md":  "# Restored tracking\n",
		"state.md": "---\nlifecycle: active\n---\n",
	} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	assertInventory(t, scope, "unknown")
	receipt := progressReceipt(s)
	receipt.Request.Slug = slug
	receipt.DeletionHistorySHA256 = strings.Repeat("b", 64)
	if err := s.saveCreation(receipt); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "absent")
	if _, err := os.Stat(filepath.Join(work, session.ManifestName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inventory wrote tracking: %v", err)
	}
}

func TestSnajpagentInventorySealsEitherPartialTrackingPathWithReceipt(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	scope := inventoryFixtureScope(s)
	record, _, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
	if err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{"work", "worktrees"} {
		path := filepath.Join(scope.Workspace, base, record.Slug)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		assertInventory(t, scope, "unknown")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	assertInventory(t, scope, "retained", "preparation-initializing", "receipt-accepted")
}

func TestSnajpagentInventoryColdPreparationAndReceipt(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	scope := inventoryFixtureScope(s)
	record, _, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
	if err != nil {
		t.Fatal(err)
	}
	path := s.creationPath(record.Slug)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "retained", "preparation-initializing", "receipt-accepted")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	record.State, record.Phase = "running", "reserving"
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	preparation := s.preparationPath(record.RequestID, false)
	s.Close()
	assertInventory(t, scope, "retained", "preparation-reserving")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read published a receipt: %v", err)
	}
	if _, err := os.Stat(runtime.HostStateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read provisioned a host: %v", err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "retained", "preparation-reserving", "receipt-accepted")
	if err := os.Remove(preparation); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "retained", "receipt-accepted")
	delivery := userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace)
	if err := os.MkdirAll(delivery, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(delivery, "delivery.sqlite-wal"), []byte("inventory-canary"), 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	if after, err := os.ReadFile(path); err != nil || !reflect.DeepEqual(after, raw) {
		t.Fatalf("mixed inventory changed the existing receipt: %v", err)
	}
}

func TestSnajpagentInventoryManagedDeliveryOrphans(t *testing.T) {
	for _, name := range []string{"delivery.sqlite", "delivery.sqlite-wal", "delivery.sqlite-shm", "delivery.sqlite-journal"} {
		t.Run(name, func(t *testing.T) {
			s, _, _, _ := snajpagentCompositionFixture(t)
			scope := inventoryFixtureScope(s)
			assertInventory(t, scope, "absent")
			dir := userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("inventory-canary"), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := retainedStamp(path)
			if err != nil {
				t.Fatal(err)
			}
			assertInventory(t, scope, "unknown")
			if after, err := retainedStamp(path); err != nil || before != after {
				t.Fatalf("inventory changed retained delivery evidence: %v", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 || entries[0].Name() != name {
				t.Fatalf("inventory changed the orphan namespace: %v (%v)", entries, err)
			}
		})
	}
}

func TestSnajpagentInventoryManagedProvisionPresenceHoldsWithoutOpeningState(t *testing.T) {
	s, _, _, _ := snajpagentCompositionFixture(t)
	scope := inventoryFixtureScope(s)
	assertInventory(t, scope, "absent")
	path := inputdelivery.ManagedProvisionPath(scope.UserStateRoot, scope.Workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("inventory-canary"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := retainedStamp(path)
	if err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	if after, err := retainedStamp(path); err != nil || after != before {
		t.Fatalf("inventory changed provisioning evidence: %v", err)
	}
	if _, err := os.Stat(inputdelivery.ManagedPath(scope.UserStateRoot, scope.Workspace)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("presence inventory opened or created managed state: %v", err)
	}
}

func TestSnajpagentInventorySealsDormantManagedDelivery(t *testing.T) {
	s, _, _, _ := snajpagentCompositionFixture(t)
	scope := inventoryFixtureScope(s)
	scope.ManagedSessionV1 = true
	scope.HostStateRoot = t.TempDir()
	if err := provisionSnajpagentArchiveFixture(t.Context(), s, 2); err != nil {
		t.Fatal(err)
	}
	_, release, err := s.acquireTransitionContext(t.Context(), unix.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	database := inputdelivery.ManagedPath(scope.UserStateRoot, scope.Workspace)
	original, err := os.ReadFile(database)
	if err != nil {
		t.Fatal(err)
	}
	requireDormant := func(t *testing.T) {
		t.Helper()
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Lstat(database + suffix); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected SQLite companion %s: %v", suffix, err)
			}
		}
	}
	for _, invalidCut := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalid_cut=%t", invalidCut), func(t *testing.T) {
			requireDormant(t)
			inv := retainedInventory{ctx: t.Context(), SnajpagentInventoryScope: scope,
				seal: map[string]inventoryStamp{}, facts: map[string]*retainedSession{}, phases: map[string]bool{},
				drains: map[string]SnajpagentArchiveSample{}, retired: map[string]SnajpagentArchiveSample{}}
			// Start at the delivery proof with two archives and two completed
			// removals. Host observations themselves are tested separately.
			for i, slug := range []string{"covered-parent", "cold-attachment", "live-sibling", "resumed-fork"} {
				if err := os.MkdirAll(filepath.Join(scope.HostStateRoot, "instances", slug), 0700); err != nil {
					t.Fatal(err)
				}
				sample := SnajpagentArchiveSample{
					Target: sessionlifecycle.StopTarget{
						Session: agentbackend.SessionRef{Workspace: scope.Workspace, Slug: "2026-12-15-" + slug,
							Incarnation: fmt.Sprintf("%064x", i+1)},
						BindingRevision: 3,
					},
					LeadIncarnation: fmt.Sprintf("%064x", i+10),
					Owner:           ownerlaunch.Owner{SessionID: fmt.Sprintf("%032x", i+100)},
					Journal:         ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{Sequence: 10}},
				}
				if invalidCut && slug == "resumed-fork" {
					sample.CommunicationSHA256 = planDigest("foreign communication cut")
				}
				if i < 2 {
					inv.drains[slug] = sample
				} else {
					inv.retired[slug] = sample
				}
			}
			err := inv.inspectSealed()
			if invalidCut && !errors.Is(err, retainedInventoryUnsafe) || !invalidCut && err != nil {
				t.Fatalf("seal with invalid cut=%t: %v", invalidCut, err)
			}
			if _, sealed := inv.seal[filepath.Dir(database)]; !sealed {
				t.Fatal("delivery directory was not sealed")
			}
			requireDormant(t)
			if after, err := os.ReadFile(database); err != nil || !bytes.Equal(after, original) {
				t.Fatalf("inventory changed the provisioned delivery database: %v", err)
			}
		})
	}
}

func TestSnajpagentInventoryManagedDeliveryAbsenceIsBounded(t *testing.T) {
	s, _, _, _ := snajpagentCompositionFixture(t)
	scope := inventoryFixtureScope(s)
	dir := userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace)
	other := userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", t.TempDir())
	ordinary := userstate.WorkspaceDirectory(scope.UserStateRoot, "portal", scope.Workspace)
	for _, path := range []string{dir, other, ordinary} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(other, "delivery.sqlite"), filepath.Join(ordinary, "input-delivery.sqlite")} {
		if err := os.WriteFile(path, []byte("unrelated inventory fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	inspect := func() *retainedInventory {
		t.Helper()
		inv := &retainedInventory{ctx: t.Context(), SnajpagentInventoryScope: scope,
			seal: map[string]inventoryStamp{}, facts: map[string]*retainedSession{}, phases: map[string]bool{}}
		if err := inv.inspect(); err != nil || !inv.unchanged() || len(inv.phases) != 0 {
			t.Fatalf("unrelated data prevented a verified empty inventory: %v", err)
		}
		return inv
	}
	before := inspect()
	for i := 0; i < 128; i++ {
		path := filepath.Join(dir, fmt.Sprintf("unrelated-%d", i))
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	after := inspect()
	if before.entries != after.entries || len(before.seal) != len(after.seal) {
		t.Fatal("unrelated entries increased inventory work")
	}
	for _, name := range []string{"delivery.sqlite", "delivery.sqlite-wal", "delivery.sqlite-shm", "delivery.sqlite-journal"} {
		stamp, checked := after.seal[filepath.Join(dir, name)]
		if !checked || stamp != (inventoryStamp{}) {
			t.Fatalf("empty inventory did not seal absence of %s", name)
		}
	}
	provision := inputdelivery.ManagedProvisionPath(scope.UserStateRoot, scope.Workspace)
	if stamp, checked := after.seal[provision]; !checked || stamp != (inventoryStamp{}) {
		t.Fatal("empty inventory did not seal absence of managed provisioning")
	}
	if err := os.WriteFile(filepath.Join(dir, "delivery.sqlite-shm"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if after.unchanged() {
		t.Fatal("inventory accepted a stale seal after a sidecar appeared")
	}
	assertInventory(t, scope, "unknown")
}

func TestSnajpagentInventoryIndependentOrphanNamespaces(t *testing.T) {
	for _, kind := range []string{"provider", "continuation", "stop", "manifest", "drain", "archive cleanup", "marker", "issuance", "unsafe", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _, _ := snajpagentCompositionFixture(t)
			scope := inventoryFixtureScope(s)
			name := "orphan.json"
			root := scope.UserStateRoot
			layout := func(namespace string) string { return userstate.WorkspaceDirectory(root, namespace, scope.Workspace) }
			var path string
			switch kind {
			case "provider":
				path = filepath.Join((primaryselection.Store{Root: root}).RetainedDirectory(scope.Workspace), managedTestRequestID+".json")
			case "continuation":
				path = filepath.Join(layout("snajpagent"), "creation", name)
			case "stop":
				path = filepath.Join(layout("snajpagent-stop"), "orphan", strings.Repeat("a", 64)+".json")
			case "manifest":
				path = filepath.Join(scope.Workspace, "archive", "orphan", session.ManifestName)
			case "drain":
				path = filepath.Join(scope.Workspace, "worktrees", ".locks", "orphan.archive.json")
			case "archive cleanup":
				path = filepath.Join(scope.Workspace, "worktrees", ".locks", "orphan.archive-cleanup.json")
			case "marker":
				path = filepath.Join(layout("sensitive-sessions"), name)
			case "issuance":
				path = filepath.Join(layout("portal"), "creations", "orphan."+strings.Repeat("b", 64)+".initial-input.json")
			case "unsafe", "fifo":
				path = filepath.Join(layout("portal"), "creations", name)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "unsafe":
				if err := os.Symlink(filepath.Join(t.TempDir(), "absent"), path); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := unix.Mkfifo(path, 0600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(path, []byte(`{"schema":6,"unknown":"inventory-canary"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := retainedStamp(path)
			if err != nil {
				t.Fatal(err)
			}
			assertInventory(t, scope, "unknown")
			if after, err := retainedStamp(path); err != nil || before != after {
				t.Fatal("held reader changed retained evidence")
			}
		})
	}
}

func TestSnajpagentInventoryRechecksAdmission(t *testing.T) {
	s, _, _, _ := snajpagentCompositionFixture(t)
	scope := inventoryFixtureScope(s)
	calls := 0
	got := ReadSnajpagentInventory(t.Context(), scope, func(context.Context) error {
		calls++
		if calls == 2 {
			return errors.New("inventory-canary")
		}
		return nil
	})
	if got.Disposition != "unknown" || got.Reason != "unverified" || calls != 2 {
		t.Fatalf("revoked inventory = %+v after %d admissions", got, calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got = ReadSnajpagentInventory(ctx, scope, func(context.Context) error {
		t.Fatal("expired inventory consulted authority")
		return nil
	})
	if got.Disposition != "unknown" {
		t.Fatalf("expired inventory = %+v", got)
	}
}

type inventoryStagedHost struct {
	*snajpagentCompositionPeer
	controller *hostcontroller.Controller
}

func (h inventoryStagedHost) Prepare(d supervisor.Descriptor, root string) (hostcontroller.RequestRef, error) {
	return h.controller.Prepare(d, root)
}

func (h inventoryStagedHost) ValidateRequest(d supervisor.Descriptor, ref hostcontroller.RequestRef) error {
	return h.controller.ValidateRequest(d, ref)
}

func TestSnajpagentInventoryReadyAndArchiveDrain(t *testing.T) {
	// Use a known existing local store closure for the staged descriptor test.
	// This fixture neither registers a root nor invokes the host executable.
	storePath, err := filepath.Rel("/nix/store", runtime.GOROOT())
	if err != nil || strings.HasPrefix(storePath, "../") {
		t.Skip("the retained descriptor fixture uses the pinned Nix Go toolchain")
	}
	app := filepath.Join("/nix/store", strings.SplitN(storePath, "/", 2)[0])
	s, receipt, candidate, peer := snajpagentTrackingFixture(t, true)
	scope := inventoryFixtureScope(s)
	if _, err := s.runTrackedSnajpagentNew(t.Context(), receipt, candidate); !errors.Is(err, sessionlaunch.ErrHeld) || peer.started != 0 {
		t.Fatalf("fixture tracking checkpoint: %v", err)
	}
	assertInventory(t, scope, "retained", "receipt-accepted", "tracking-creating")
	candidate.AppStorePath = app
	spec := newSnajpagentLaunchSpec(receipt, candidate)
	if err := os.Remove(spec.PackageRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(app, spec.PackageRoot); err != nil {
		t.Fatal(err)
	}
	scope.HostStateRoot = candidate.HostStateRoot
	scope.HostHelper = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-fixture/bin/workspace-snajpagent-host"
	controller, err := hostcontroller.New(scope.HostStateRoot, scope.HostHelper)
	if err != nil {
		t.Fatal(err)
	}
	host := inventoryStagedHost{peer, controller}
	creating, err := s.continueSnajpagentCreation(t.Context(), receipt, spec, host, peer)
	if err != nil || creating.Binding.Revision != 2 {
		t.Fatalf("fixture creating checkpoint: %v", err)
	}
	assertInventory(t, scope, "retained", "binding-lead", "lead-proved", "receipt-accepted", "tracking-creating")
	wire, err := candidate.Render(t.Context(), receipt)
	if err != nil {
		t.Fatal(err)
	}
	ref := snajpagentRetainedInitialInputRef(creating, receipt)
	stopStore := stop.Store{Root: scope.UserStateRoot}
	stopDir, err := stopStore.RetainedDirectory(ref.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stopDir, 0700); err != nil {
		t.Fatal(err)
	}
	stopPath := writeDeliveryClaimStop(t, deliveryClaimFixture{server: s, stopDir: stopDir,
		claim: snajpagentDeliveryClaim{Recipient: ref.Conversation, Owner: ref.Owner}}, true)
	savedStop, err := stopStore.Load(ref.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	checkStop := func(t *testing.T, intent stop.Intent, disposition string, phases ...string) {
		t.Helper()
		data, err := json.Marshal(intent)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stopPath, data, 0600); err != nil {
			t.Fatal(err)
		}
		loaded, err := stopStore.Load(ref.Conversation)
		if err != nil || loaded != intent {
			t.Fatalf("inventory fixture did not contain a valid Stop: %v", err)
		}
		before, err := retainedStamp(stopPath)
		if err != nil {
			t.Fatal(err)
		}
		assertInventory(t, scope, disposition, phases...)
		after, err := retainedStamp(stopPath)
		if err != nil || after != before {
			t.Fatalf("inventory changed the retained Stop: %v", err)
		}
		assertManagedNewFile(t, stopPath, data)
	}
	t.Run("stop-before-ready-binding", func(t *testing.T) {
		checkStop(t, savedStop, "unknown")
	})
	if err := os.Remove(stopPath); err != nil {
		t.Fatal(err)
	}
	observed := compositionInputObservation(ref, receipt.Request.InitialInput)
	issuance := snajpagentInitialInputIssuance{Schema: 1, ReceiptID: receipt.ReceiptID, Observation: observed.Observation, Owner: ref.Owner, Wire: wire}
	encoded, err := json.Marshal(issuance)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishSnajpagentPrivateFile(s.snajpagentInitialInputPath(receipt), encoded); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "retained", "binding-lead", "input-issued", "lead-proved", "receipt-accepted", "tracking-creating")
	ready, err := s.publishSnajpagentCreationReady(t.Context(), receipt, spec, host, peer, func(context.Context, sessionlaunch.InitialInputRef) (snajpagentObservedInput, error) {
		return observed, nil
	})
	if err != nil || ready.Binding.Revision != 3 {
		t.Fatalf("fixture ready checkpoint: %v", err)
	}
	assertInventory(t, scope, "retained", "binding-ready", "input-issued", "input-proved", "receipt-accepted", "tracking-creating")
	tracking := filepath.Join(scope.Workspace, "work", receipt.Request.Slug, session.ManifestName)
	raw, err := os.ReadFile(tracking)
	if err != nil {
		t.Fatal(err)
	}
	manifest := strings.Replace(string(raw), "state: creating", "state: ready", 1)
	manifest = strings.Replace(manifest, "initial_goal_sent: false", "initial_goal_sent: true", 1)
	if err := os.WriteFile(tracking, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "retained", "binding-ready", "input-issued", "input-proved", "receipt-accepted", "tracking-ready")
	t.Run("original-stop", func(t *testing.T) {
		checkStop(t, savedStop, "retained", "binding-ready", "input-issued", "input-proved", "receipt-accepted", "stop-retained", "tracking-ready")
	})
	t.Run("different-native-root", func(t *testing.T) {
		foreign := savedStop
		foreign.Target.OriginalRoot = strings.Repeat("f", 32)
		checkStop(t, foreign, "unknown")
	})
	t.Run("different-owner", func(t *testing.T) {
		foreign := savedStop
		foreign.Target.Owner.StartTicks++
		checkStop(t, foreign, "unknown")
	})
	if err := os.Remove(stopPath); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(filepath.Dir(tracking), "state.md")
	active, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	inactive := strings.Replace(string(active), "lifecycle: active", "lifecycle: complete", 1)
	if err := os.WriteFile(statePath, []byte(inactive), 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	if err := os.WriteFile(statePath, active, 0600); err != nil {
		t.Fatal(err)
	}

	hostSeen, err := host.Inspect(t.Context(), ready.Host)
	if err != nil {
		t.Fatal(err)
	}
	target, err := (sessionlifecycle.Retained{Binding: ready.Binding, Descriptor: spec.Descriptor, Invocation: hostSeen.InvocationRef}).Target()
	if err != nil {
		t.Fatal(err)
	}
	targetBytes, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	lockDir := filepath.Join(scope.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(lockDir, 0700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(lockDir, receipt.Request.Slug+".archive.json")
	body := fmt.Sprintf(`{"schema":6,"workspace":%q,"slug":%q,"operation_id":%q,"phase":"prepared","mode":"archived","snajpagent_stop_target":%s`,
		scope.Workspace, receipt.Request.Slug, strings.Repeat("a", 64), targetBytes)
	if err := os.WriteFile(journal, []byte(body+"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "retained", "archive-prepared", "binding-ready", "input-issued", "input-proved", "receipt-accepted", "tracking-ready")
	ack := body + `,"snajpagent_drained":` + string(targetBytes) + "}\n"
	if err := os.WriteFile(journal, []byte(ack), 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "retained", "archive-drained", "archive-prepared", "binding-ready", "input-issued", "input-proved", "receipt-accepted", "tracking-ready")
	if err := os.WriteFile(journal, []byte(strings.Replace(ack, `"binding_revision":3`, `"binding_revision":2`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	assertInventory(t, scope, "unknown")
	if peer.started != 1 || peer.workersStarted != 1 {
		t.Fatal("inventory advanced the original host or worker")
	}
}
