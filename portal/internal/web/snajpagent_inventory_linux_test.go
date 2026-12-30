package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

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

func TestSnajpagentInventoryPairedWriterRelease(t *testing.T) {
	server, input, runtime := managedNewFixture(t)
	record, _, err := server.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
	if err != nil {
		t.Fatal(err)
	}
	scope := inventoryFixtureScope(server)
	scope.ReleaseApp = record.Managed.Package
	if got := ReadSnajpagentInventory(t.Context(), scope, allowInventory); got.Disposition != "retained" {
		t.Fatalf("release omitted an accepted reservation: %v", got)
	}
	scope.ReleaseApp = filepath.Join(t.TempDir(), "other")
	if got := ReadSnajpagentInventory(t.Context(), scope, allowInventory); got.Disposition != "absent" {
		t.Fatalf("release included an unrelated writer: %v", got)
	}
	scope.ReleaseApp = record.Managed.Package
	scope.ReleaseRecoveryApp = "/nix/store/" + strings.Repeat("a", 32) + "-recovery-companion"
	if got := ReadSnajpagentInventory(t.Context(), scope, allowInventory); got.Disposition != "unknown" {
		t.Fatalf("recovery release admitted without terminal verifier: %v", got)
	}
	scope.CheckReleasedRecovery = func(context.Context, SnajpagentReceiptScope, string,
		sessionlaunch.ManagedRecoveryResumeSource, sessionlaunch.ManagedResumeRecord) error {
		t.Fatal("an accepted reservation must not be interpreted as a terminal recovery")
		return sessionlaunch.ErrHeld
	}
	if got := ReadSnajpagentInventory(t.Context(), scope, allowInventory); got.Disposition != "retained" {
		t.Fatalf("companion selection hid the original accepted reservation: %v", got)
	}
}

func TestSnajpagentInventoryRestartUpdateReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, state, phase, want string
	}{
		{"accepted before host work", "running", "starting", "retained"},
		{"interrupted Stop", "paused", "stopping", "retained"},
		{"failed after Stop intent", "failed", "stopping", "retained"},
		{"completed", "complete", "complete", "absent"},
		{"refused before Stop", "failed", "not_started", "absent"},
		{"unrecognized phase", "complete", "other", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _, _, _ := snajpagentCompositionFixture(t)
			scope := inventoryFixtureScope(server)
			scope.ReleaseApp = filepath.Join(t.TempDir(), "earlier")
			dir := userstate.WorkspaceDirectory(scope.UserStateRoot, "portal", scope.Workspace)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			assertInventory(t, scope, "absent")
			receipt := lifecycleOperationStorePayload{
				Schema: lifecycleOperationStoreSchema, Workspace: scope.Workspace,
				Operations: []lifecycleOperation{{
					Slug: "inventory-canary", Kind: "restart-update", State: tc.state, Phase: tc.phase,
					ReceiptID: strings.Repeat("a", 64),
					Options:   lifecycleOperationOptions{TargetID: strings.Repeat("b", 64), JournalID: strings.Repeat("c", 64)},
				}},
			}
			raw, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "restart-update-operations.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.want == "retained" {
				assertInventory(t, scope, tc.want, "receipt-accepted")
			} else {
				assertInventory(t, scope, tc.want)
			}
		})
	}
}

func TestSnajpagentInventoryRetainedRestartUpdateSource(t *testing.T) {
	for _, tc := range []struct {
		name            string
		update, related bool
		wantDependency  bool
	}{
		{"current session update", true, true, true},
		{"plain Cold source", false, true, false},
		{"removed session update", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			scope := f.audience.receipt
			cut := sessionlaunch.ManagedResumeCutProof{
				BindingRevision: f.lead.Binding.Revision, BindingSHA256: inputdelivery.Digest(f.lead.Binding),
				OriginSequence: f.lead.Input.Sequence, OriginOperation: f.lead.Input.RequestID,
				Lead: sessionlaunch.SealedResumeWriter{Worker: f.worker, Journal: f.stopped, ReadySHA256: inputdelivery.Digest(f.lead)},
			}
			source := snajpagentColdSource{
				Schema: 1, Session: f.request.Creation.Session, ReceiptID: f.admitted.ExpectedReceiptID,
				ReceiptSHA256: f.admitted.ExpectedReceiptSHA256, DeliveriesSHA256: planDigest("fixture deliveries"),
				Source: sessionlaunch.ManagedColdResumeSource{Cut: cut, Host: hostcontroller.ColdObservation{
					Predecessor: f.lead.Running.InvocationRef, CurrentBootID: "55555555-4444-4333-8222-111111111111",
				}},
			}
			if tc.update {
				source.Schema, source.Source = 2, sessionlaunch.ManagedColdResumeSource{}
				source.UpdateOperationID, source.UpdateTargetID = planDigest("fixture update"), planDigest("fixture target")
				source.Update = &sessionlaunch.ManagedUpdateResumeSource{
					SourceApp: f.worker.Host.Descriptor.AppStorePath, TargetApp: "/nix/store/" + strings.Repeat("b", 32) + "-target",
					Predecessor: f.lead.Running.InvocationRef, Cut: cut,
				}
			}
			if _, err := publishSnajpagentColdSource(t.Context(), scope, source); err != nil {
				t.Fatal(err)
			}
			slug := scope.Slug
			if !tc.related {
				slug = "inventory-unrelated"
			}
			inv := retainedInventory{ctx: t.Context(), SnajpagentInventoryScope: inventoryFixtureScope(f.server),
				seal: make(map[string]inventoryStamp), facts: map[string]*retainedSession{
					slug: {binding: &f.lead.Binding},
				}}
			inv.portalTransit = inv.namespace("portal")
			if err := inv.inspectRestartUpdateDependencies(); err != nil || inv.updateDependent != tc.wantDependency {
				t.Fatalf("Update dependency = %t, want %t; error: %v", inv.updateDependent, tc.wantDependency, err)
			}
		})
	}
}

func TestSnajpagentInventoryPortalTransitActivity(t *testing.T) {
	for _, retained := range []bool{false, true} {
		t.Run(fmt.Sprintf("retained=%t", retained), func(t *testing.T) {
			s, prepared, receipt, _ := snajpagentCompositionFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			scope := inventoryFixtureScope(s)
			inv := retainedInventory{ctx: ctx, SnajpagentInventoryScope: scope,
				seal: map[string]inventoryStamp{}, facts: map[string]*retainedSession{}, phases: map[string]bool{}}
			portal := inv.namespace("portal")
			if err := os.MkdirAll(portal, 0700); err != nil {
				t.Fatal(err)
			}
			if retained {
				if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
					t.Fatal(err)
				}
				assertInventory(t, scope, "retained", "receipt-accepted")
			} else {
				assertInventory(t, scope, "absent")
			}
			if err := inv.inspectCreations(); err != nil {
				t.Fatal(err)
			}
			portalStamp := func() inventoryStamp {
				t.Helper()
				stamp, err := retainedStamp(portal)
				if err != nil {
					t.Fatal(err)
				}
				return stamp
			}
			before := portalStamp()
			if err := s.saveThreadRecord("activity-final", "synthetic-thread", struct{}{}); err != nil {
				t.Fatal(err)
			}
			if before.Changed == portalStamp().Changed {
				t.Fatal("activity rename did not change portal ctime")
			}
			if err := inv.inspect(); err != nil {
				t.Fatalf("inventory failed after an unrelated activity rename: %v", err)
			}
			before = portalStamp()
			store := notificationStore{path: filepath.Join(portal, "browser-notifications.json")}
			if err := store.save(notificationState{}); err != nil {
				t.Fatal(err)
			}
			if before.Changed == portalStamp().Changed {
				t.Fatal("notification rename did not change portal ctime")
			}
			if !inv.unchanged() {
				t.Fatal("inventory seal failed after an unrelated notification rename")
			}
			if retained != inv.phases["receipt-accepted"] || retained != (len(inv.phases) == 1) {
				t.Fatalf("unexpected phases: %v", inv.phases)
			}
		})
	}
}

func TestSnajpagentInventoryPortalTransitSeal(t *testing.T) {
	for _, stage := range []string{"repeat", "final"} {
		t.Run(stage, func(t *testing.T) {
			for _, change := range []string{"parent-replace", "parent-remove", "parent-symlink", "parent-mode",
				"creation-change", "preparation-add", "mapping-add", "provision-add", "scope-change"} {
				t.Run(change, func(t *testing.T) {
					s, prepared, receipt, _ := snajpagentCompositionFixture(t)
					scope := inventoryFixtureScope(s)
					inv := retainedInventory{ctx: t.Context(), SnajpagentInventoryScope: scope,
						seal: map[string]inventoryStamp{}, facts: map[string]*retainedSession{}, phases: map[string]bool{}}
					if _, err := s.acceptSnajpagentCreation(t.Context(), prepared, receipt); err != nil {
						t.Fatal(err)
					}
					if err := inv.inspect(); err != nil || !inv.unchanged() {
						t.Fatalf("initial seal: %v", err)
					}
					parent := inv.namespace("portal")
					var err error
					switch change {
					case "parent-replace", "parent-remove", "parent-symlink":
						displaced := filepath.Join(filepath.Dir(parent), "displaced")
						if err := os.Rename(parent, displaced); err != nil {
							t.Fatal(err)
						}
						switch change {
						case "parent-replace":
							err = os.Mkdir(parent, 0700)
						case "parent-symlink":
							err = os.Symlink(displaced, parent)
						}
					case "parent-mode":
						err = os.Chmod(parent, 0750)
					case "creation-change":
						err = os.WriteFile(s.creationPath(receipt.Request.Slug), []byte("{}"), 0600)
					case "preparation-add":
						err = os.Mkdir(filepath.Join(parent, "session-preparations"), 0700)
					case "mapping-add":
						err = os.Mkdir(filepath.Join(parent, "session-preparation-mappings"), 0700)
					case "provision-add":
						err = os.WriteFile(inputdelivery.ManagedProvisionPath(scope.UserStateRoot, scope.Workspace), nil, 0600)
					case "scope-change":
						err = os.WriteFile(filepath.Join(scope.UserStateRoot, "unrelated"), nil, 0600)
					}
					if err != nil {
						t.Fatal(err)
					}
					if stage == "repeat" {
						if err := inv.inspect(); err == nil {
							t.Fatal("repeat inspection accepted changed evidence")
						}
					} else if inv.unchanged() {
						t.Fatal("seal accepted changed evidence")
					}
				})
			}
		})
	}

	inv := retainedInventory{portalTransit: "/test/portal", teamDirectory: "/test/codex-teams"}
	before := inventoryStamp{Dev: 1, Ino: 2, Mode: unix.S_IFDIR | 0700, UID: 3, GID: 4, Size: 5}
	for _, change := range []struct {
		name         string
		edit         func(*inventoryStamp)
		portal, team bool
	}{
		{"size", func(s *inventoryStamp) { s.Size++ }, true, false},
		{"mtime", func(s *inventoryStamp) { s.Modified.Nsec++ }, true, false},
		{"ctime", func(s *inventoryStamp) { s.Changed.Nsec++ }, true, true},
		{"owner", func(s *inventoryStamp) { s.UID++ }, false, false},
		{"group", func(s *inventoryStamp) { s.GID++ }, false, false},
	} {
		t.Run(change.name, func(t *testing.T) {
			after := before
			change.edit(&after)
			if inv.sameStamp(inv.portalTransit, before, after) != change.portal ||
				inv.sameStamp(inv.teamDirectory, before, after) != change.team {
				t.Fatal("incorrect directory comparison")
			}
			if inv.sameStamp("/other/portal", before, after) {
				t.Fatal("a different path lost its full stamp")
			}
		})
	}
	if inv.sameStamp(inv.portalTransit, inventoryStamp{}, before) {
		t.Fatal("transit comparison accepted newly created parent")
	}
}

func TestSnajpagentInventoryTeamDirectorySeal(t *testing.T) {
	for _, change := range []string{"same-mode", "different-mode", "mtime", "replacement", "new-directory",
		"roster-add", "roster-remove", "roster-rename", "roster-replace", "roster-write", "roster-chmod"} {
		t.Run(change, func(t *testing.T) {
			s, _, _, _ := snajpagentCompositionFixture(t)
			scope := inventoryFixtureScope(s)
			inv := retainedInventory{ctx: t.Context(), SnajpagentInventoryScope: scope,
				seal: map[string]inventoryStamp{}, facts: map[string]*retainedSession{}, phases: map[string]bool{}}
			dir := inv.namespace("codex-teams")
			roster := filepath.Join(dir, "ordinary.json")
			data := []byte(fmt.Sprintf(`{"schema":1,"workspace":%q,"slug":"ordinary","rootThreadId":"root","revision":1,"members":[]}`, scope.Workspace))
			if change != "new-directory" {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(roster, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := inv.inspect(); err != nil || len(inv.phases) != 0 || !inv.unchanged() {
				t.Fatalf("initial roster scan: %v", err)
			}
			before := inv.seal[dir]
			var err error
			switch change {
			case "same-mode":
				err = os.Chmod(dir, 0700)
			case "different-mode":
				err = os.Chmod(dir, 0750)
			case "mtime":
				when := time.Unix(before.Modified.Sec+1, before.Modified.Nsec)
				err = os.Chtimes(dir, when, when)
			case "replacement":
				if err := os.Rename(dir, dir+"-old"); err != nil {
					t.Fatal(err)
				}
				err = os.Mkdir(dir, 0700)
			case "new-directory":
				err = os.MkdirAll(dir, 0700)
			case "roster-add":
				err = os.WriteFile(filepath.Join(dir, "added.json"), data, 0600)
			case "roster-remove":
				err = os.Remove(roster)
			case "roster-rename":
				err = os.Rename(roster, filepath.Join(dir, "renamed.json"))
			case "roster-replace":
				tmp := filepath.Join(dir, ".roster.tmp")
				if err := os.WriteFile(tmp, data, 0600); err != nil {
					t.Fatal(err)
				}
				err = os.Rename(tmp, roster)
			case "roster-write":
				err = os.WriteFile(roster, append(data, '\n'), 0600)
			case "roster-chmod":
				err = os.Chmod(roster, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			allowed := change == "same-mode"
			if allowed {
				after, err := retainedStamp(dir)
				if err != nil || after.Changed == before.Changed || after.Modified != before.Modified {
					t.Fatalf("expected ctime-only drift after same-mode chmod: %v", err)
				}
			}
			if err := inv.inspect(); (err == nil) != allowed {
				t.Fatalf("repeat roster scan: %v, want stable=%t", err, allowed)
			}
			if inv.unchanged() != allowed {
				t.Fatalf("final roster seal: want stable=%t", allowed)
			}
		})
	}
}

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
	scope.RequireForeignSoloArchive = true
	assertInventory(t, scope, "unknown")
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
		direct    bool
		crossedOK bool
	}{
		{name: "resumable solo", covered: true},
		{name: "resumable team", cohort: true, covered: true},
		{name: "cold team", cohort: true},
		{name: "cold solo", crossedOK: true},
		{name: "cold subscription Solo", direct: true},
		{name: "covered subscription Solo", direct: true, covered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := SnajpagentArchiveRecord{Receipt: &sessionview.PrepareShutdownReceipt{
				Proof: sessionview.PrepareShutdownProof{DirectCovered: tc.covered},
			}}
			if tc.cohort {
				record.Cohort = &SnajpagentArchiveCohort{}
			}
			record.Sample.NativeDirect = tc.direct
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

func TestSnajpagentInventoryRetiredForkUsesItsOwnReceipt(t *testing.T) {
	fixture, receipt := newRetainedForkArchiveFixture(t, "/nix/store/"+strings.Repeat("a", 32)+"-fixture")
	record, _, _ := writeTerminalSnajpagentArchiveFixture(t, fixture, true)
	scope := fixture.audience.receipt
	inv := retainedInventory{ctx: t.Context(), seal: make(map[string]inventoryStamp),
		SnajpagentInventoryScope: inventoryFixtureScope(fixture.server)}
	dir := filepath.Join(inv.namespace("removed"), record.OperationID)
	saved := filepath.Join(dir, "snajpagent-selectors")
	if err := os.MkdirAll(saved, 0700); err != nil {
		t.Fatal(err)
	}
	creationPath := fixture.server.creationPath(scope.Slug)
	continuationPath := filepath.Join(inv.namespace("snajpagent"), "creation", scope.Slug+".json")
	binding, err := json.Marshal(fixture.lead.Binding)
	if err != nil {
		t.Fatal(err)
	}
	creation, err := os.ReadFile(creationPath)
	if err != nil {
		t.Fatal(err)
	}
	continuation, err := os.ReadFile(continuationPath)
	if err != nil {
		t.Fatal(err)
	}
	selectors := make(map[string]string)
	for name, data := range map[string][]byte{"binding": binding, "creation": creation, "continuation": continuation} {
		if err := os.WriteFile(filepath.Join(saved, name+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		selectors[name] = planDigest(string(data))
	}
	if err := os.Remove(creationPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(continuationPath); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T) {
		t.Helper()
		if err := inv.readRetiredArchiveIssuers(dir, scope, record, nil, selectors); err != nil {
			t.Fatal(err)
		}
		issuer := inv.issuers[fixture.lead.Spec.Descriptor.InstanceID]
		if issuer.lead.Spec.ReceiptID != receipt.ReceiptID || issuer.proof.ForkOrigin.Child != receipt.Request.Fork.Seed.Child {
			t.Fatal("retired issuer lost original Fork custody")
		}
	}
	t.Run("removed", check)
	t.Run("reused slug", func(t *testing.T) {
		replacement := receipt
		replacement.ReceiptID = planDigest("unrelated creation")
		if err := fixture.server.publishSnajpagentCreationReceipt(replacement); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
	t.Run("crossed receipt digest", func(t *testing.T) {
		crossed := record
		crossed.Sample.ReceiptSHA256 = planDigest("unrelated receipt bytes")
		if err := inv.readRetiredArchiveIssuers(dir, scope, crossed, nil, selectors); !errors.Is(err, retainedInventoryUnsafe) {
			t.Fatalf("crossed receipt digest returned %v", err)
		}
	})
}

func TestSnajpagentInventoryForeignStoppedSoloNew(t *testing.T) {
	app := "/nix/store/" + strings.Repeat("a", 32) + "-original-app"
	native := "/nix/store/" + strings.Repeat("b", 32) + "-original-native/bin/snajpagent"
	for _, tc := range []struct {
		name       string
		alter      func(*snajpagentCreationReceipt, *SnajpagentArchiveRecord)
		readError  bool
		substitute bool
		want       bool
		reads      int
	}{
		{name: "cold coverage", want: true, reads: 1},
		{name: "scoped archive refusal", want: true, reads: 1, alter: func(_ *snajpagentCreationReceipt, r *SnajpagentArchiveRecord) {
			r.Receipt = &sessionview.PrepareShutdownReceipt{Status: sessionview.Rejected, Scoped: true,
				Detail: "subscription credential protection is unavailable"}
		}},
		{name: "unscoped refusal", alter: func(_ *snajpagentCreationReceipt, r *SnajpagentArchiveRecord) {
			r.Receipt = &sessionview.PrepareShutdownReceipt{Status: sessionview.Rejected,
				Detail: "subscription credential protection is unavailable"}
		}},
		{name: "direct coverage", want: true, reads: 1, alter: func(_ *snajpagentCreationReceipt, r *SnajpagentArchiveRecord) {
			r.Receipt.Proof.DirectCovered = true
		}},
		{name: "full team receipt without roster", alter: func(r *snajpagentCreationReceipt, _ *SnajpagentArchiveRecord) { r.Schema = 9 }},
		{name: "retained cohort", alter: func(_ *snajpagentCreationReceipt, r *SnajpagentArchiveRecord) { r.Cohort = &SnajpagentArchiveCohort{} }},
		{name: "replacement", alter: func(_ *snajpagentCreationReceipt, r *SnajpagentArchiveRecord) {
			r.CompletedResume = &sessionlaunch.ManagedResumeRecord{}
		}},
		{name: "unfinished", alter: func(_ *snajpagentCreationReceipt, r *SnajpagentArchiveRecord) { r.Phase = "prepared" }},
		{name: "wrong journal executable", alter: func(_ *snajpagentCreationReceipt, r *SnajpagentArchiveRecord) {
			r.Sample.Journal.Executable = native
		}},
		{name: "unqualified app", readError: true, reads: 1},
		{name: "substituted native", substitute: true, reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := snajpagentCreationReceipt{Schema: snajpagentNewReceiptSchema, Request: snajpagentNewRequest{Kind: "new"}}
			record := SnajpagentArchiveRecord{Phase: "drained", Receipt: &sessionview.PrepareShutdownReceipt{Status: sessionview.Prepared}}
			record.Sample.Journal.Executable = filepath.Join(app, "bin", "snajpagent")
			if tc.alter != nil {
				tc.alter(&receipt, &record)
			}
			reads := 0
			readNative := func(got string) (string, error) {
				reads++
				if got != app {
					t.Fatalf("read %q, want retained app %q", got, app)
				}
				if tc.readError {
					return "", os.ErrNotExist
				}
				if tc.substitute {
					return filepath.Join(app, "bin", "snajpagent"), nil
				}
				return native, nil
			}
			if got := readForeignStoppedSoloNew(app, native, receipt, record, readNative); got != tc.want || reads != tc.reads {
				t.Fatalf("admitted %t with %d qualified reads, want %t with %d", got, reads, tc.want, tc.reads)
			}
		})
	}
}

func TestSnajpagentArchiveForeignSoloDeleteOnly(t *testing.T) {
	app := "/nix/store/" + strings.Repeat("a", 32) + "-original-app"
	native := "/nix/store/" + strings.Repeat("b", 32) + "-original-native/bin/snajpagent"
	receipt := snajpagentCreationReceipt{Schema: snajpagentNewReceiptSchema, Request: snajpagentNewRequest{Kind: "new"}}
	record := SnajpagentArchiveRecord{Phase: "drained", Receipt: &sessionview.PrepareShutdownReceipt{Status: sessionview.Prepared}}
	record.Receipt.Proof.DirectCovered = true
	record.Sample.Journal.Executable = filepath.Join(app, "bin", "snajpagent")
	options := SnajpagentArchivePreflightOptions{Operation: "delete", ArchivedFrom: strings.Repeat("a", 64), ExpectedRecord: &record,
		ReadArchivedNative: func(string) (string, error) { return native, nil }}
	if !readForeignSoloDelete(options, app, native, receipt) {
		t.Fatal("foreign archived Delete held")
	}
	options.Operation = "revive"
	if readForeignSoloDelete(options, app, native, receipt) {
		t.Fatal("foreign archive granted Revive")
	}
	options.Operation, options.ArchivedFrom = "delete", ""
	if readForeignSoloDelete(options, app, native, receipt) {
		t.Fatal("foreign active Delete admitted")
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

func TestSnajpagentInventoryLegacyDebris(t *testing.T) {
	const (
		blankSlug  = "2026-12-11-blank"
		markerSlug = "2026-12-11-private"
		oldPlan    = "# " + blankSlug + "\n\n## Goal\n\n## Affected repositories\n\n## Approach\n\n## Compatibility and deployment\n\n## Testing plan\n"
		oldState   = "---\nlifecycle: active\n---\n\n# " + blankSlug + "\n\n## Repositories\n\n## Status\n\n## Commands run\n\n## Results\n\n## Open questions\n\n## Cleanup\n"
		newPlan    = "# " + blankSlug + "\n\n## Goal\n\n## Affected repositories\n\n## Approach\n\n## Decisions\n\n## Compatibility and deployment\n\n## Documentation\n\n## Testing plan\n"
		newState   = "---\nlifecycle: active\n---\n\n# " + blankSlug + "\n\n## Status\n\n## Next actions\n\n## Documentation\n\n## Repositories\n\n## Commands run\n\n## Results\n\n## Open questions\n\n## Cleanup\n"
	)
	for _, test := range []struct {
		name, variant string
	}{
		{"old templates", "old"}, {"new templates", "new"}, {"private only", "marker"}, {"both", "both"},
		{"mixed templates", "mixed"}, {"edited template", "edited"}, {"extra work file", "extra-work"},
		{"missing state", "missing"}, {"populated blank group", "populated"}, {"template symlink", "template-link"},
		{"archived marker", "archived"}, {"wrong marker scope", "wrong-scope"}, {"wrong marker slug", "wrong-slug"},
		{"wrong marker schema", "wrong-schema"}, {"duplicate marker field", "duplicate"},
		{"missing marker field", "missing-field"}, {"invalid marker", "malformed"},
		{"bare marker", "bare"}, {"empty private group", "empty-group"}, {"file in private group", "unexpected-child"},
		{"symlinked checkout", "checkout-link"}, {"private work exists", "private-work"},
		{"archive slot exists", "archive"}, {"pending lifecycle", "pending"},
		{"unrelated retained receipt", "retained"}, {"conflicting managed receipt", "conflict"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, prepared, receipt, _ := snajpagentCompositionFixture(t)
			scope := inventoryFixtureScope(s)
			work := func(slug string) string { return filepath.Join(scope.Workspace, "work", slug) }
			group := func(slug string) string { return filepath.Join(scope.Workspace, "worktrees", slug) }
			mkdir := func(path string) {
				t.Helper()
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			tracked := map[string]string{}
			write := func(path, body string) {
				t.Helper()
				mkdir(filepath.Dir(path))
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				tracked[path] = body
			}
			symlink := func(path string) {
				t.Helper()
				if err := os.Symlink(t.TempDir(), path); err != nil {
					t.Fatal(err)
				}
			}
			variant := test.variant
			if variant == "retained" || variant == "conflict" {
				if _, err := s.acceptSnajpagentCreation(t.Context(), prepared, receipt); err != nil {
					t.Fatal(err)
				}
			}
			switch variant {
			case "old", "new", "mixed", "edited", "extra-work", "missing", "populated", "template-link", "both", "retained":
				mkdir(group(blankSlug))
				plan, state := oldPlan, oldState
				switch variant {
				case "new":
					plan, state = newPlan, newState
				case "mixed":
					state = newState
				case "edited":
					plan += "edited\n"
				}
				write(filepath.Join(work(blankSlug), "plan.md"), plan)
				switch variant {
				case "template-link":
					symlink(filepath.Join(work(blankSlug), "state.md"))
				case "missing":
				default:
					write(filepath.Join(work(blankSlug), "state.md"), state)
				}
				if variant == "extra-work" {
					write(filepath.Join(work(blankSlug), "notes.md"), "")
				}
				if variant == "populated" {
					mkdir(filepath.Join(group(blankSlug), "project"))
				}
			}
			switch variant {
			case "old", "new", "mixed", "edited", "extra-work", "missing", "populated", "template-link":
			default:
				slug := markerSlug
				if variant == "conflict" {
					slug = receipt.Request.Slug
				}
				path := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "sensitive-sessions", scope.Workspace), slug+".json")
				body := fmt.Sprintf(`{"schema":1,"workspace":%q,"slug":%q,"archived":false}`, scope.Workspace, slug)
				switch variant {
				case "archived":
					body = strings.Replace(body, "false", "true", 1)
				case "wrong-scope":
					body = strings.Replace(body, scope.Workspace, "/foreign", 1)
				case "wrong-slug":
					body = strings.Replace(body, slug, "foreign", 1)
				case "wrong-schema":
					body = strings.Replace(body, "schema\":1", "schema\":2", 1)
				case "duplicate":
					body = strings.Replace(body, "}", `,"archived":false}`, 1)
				case "missing-field":
					body = strings.Replace(body, `,"archived":false`, "", 1)
				case "malformed":
					body = "{"
				}
				write(path, body)
				switch variant {
				case "bare":
				case "empty-group":
					mkdir(group(slug))
				case "unexpected-child":
					write(filepath.Join(group(slug), "project"), "")
				case "checkout-link":
					mkdir(group(slug))
					symlink(filepath.Join(group(slug), "project"))
				default:
					mkdir(filepath.Join(group(slug), "project"))
				}
				switch variant {
				case "private-work":
					mkdir(work(slug))
				case "archive":
					mkdir(filepath.Join(scope.Workspace, "archive", slug))
				case "pending":
					write(filepath.Join(scope.Workspace, "worktrees", ".locks", slug+".start.json"), "{}")
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			result := ReadSnajpagentInventory(ctx, scope, allowInventory)
			want := "unknown"
			switch variant {
			case "old", "new", "marker", "both":
				want = "absent"
			case "retained":
				want = "retained"
			}
			if ctx.Err() != nil || result.Disposition != want {
				t.Fatalf("inventory = %+v, want %s (context: %v)", result, want, ctx.Err())
			}
			if want == "retained" && !slices.Equal(result.Phases, []string{"receipt-accepted"}) {
				t.Fatalf("unexpected retained phases: %v", result.Phases)
			}
			for path, previous := range tracked {
				if body, err := os.ReadFile(path); err != nil || string(body) != previous {
					t.Fatal("inventory changed fixture evidence")
				}
			}
			if variant == "both" {
				inv := retainedInventory{ctx: ctx, SnajpagentInventoryScope: scope,
					seal: map[string]inventoryStamp{}, facts: map[string]*retainedSession{}, phases: map[string]bool{}}
				if err := inv.inspect(); err != nil || !inv.unchanged() {
					t.Fatalf("initial legacy seal: %v", err)
				}
				write(filepath.Join(work(blankSlug), "state.md"), oldState+"changed\n")
				if inv.unchanged() {
					t.Fatal("seal accepted changed legacy tracking")
				}
			}
		})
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

func TestSnajpagentInventoryLargePendingArchive(t *testing.T) {
	workspace := t.TempDir()
	const slug = "example"
	operation := strings.Repeat("a", 64)
	record := map[string]any{
		"schema": 4, "phase": "sampled", "operation_id": operation,
		"prepare": map[string]any{"Generation": 0},
		"sample": map[string]any{"target": map[string]any{
			"session": map[string]any{"Workspace": workspace, "Slug": slug},
		}},
		"cohort": map[string]any{"members": []map[string]any{
			{"prepare": map[string]any{"RequestID": strings.Repeat("b", 32), "Owner": map[string]any{}}},
		}},
	}
	journal := map[string]any{
		"schema": 6, "mode": "archived", "phase": "prepared", "operation_id": operation,
		"workspace": workspace, "slug": slug, "retained_thread_id": nil, "snajpagent": record,
	}
	data, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, bytes.Repeat([]byte(" "), (64<<10)-len(data))...)
	data = append(data, '\n')
	dir := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, slug+".archive.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	inv := retainedInventory{
		ctx: t.Context(), seal: make(map[string]inventoryStamp), facts: make(map[string]*retainedSession),
		SnajpagentInventoryScope: SnajpagentInventoryScope{Workspace: workspace},
	}
	if err := inv.inspectLifecycle(); err != nil {
		t.Fatalf("scan pending managed Archive: %v", err)
	}
	fact := inv.facts[slug]
	if fact == nil || !fact.archive || fact.otherLifecycle {
		t.Fatal("the managed Archive was not classified as pending")
	}
	if err := inv.join(slug, fact); !errors.Is(err, retainedInventoryUnsafe) {
		t.Fatalf("pending Archive without retained custody was not held: %v", err)
	}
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
	candidate.installedWeb = true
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
	t.Run("creating binding cannot reach lifecycle package admission", func(t *testing.T) {
		selected, err := ResolveSnajpagentLifecyclePackage(t.Context(), SnajpagentReceiptScope{
			WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, UserStateRoot: scope.UserStateRoot, Slug: receipt.Request.Slug,
		}, scope.HostStateRoot, scope.HostHelper, "/nix/store", allowInventory, func(context.Context, string) error {
			t.Error("creating binding reached package admission")
			return sessionlaunch.ErrHeld
		}, SnajpagentLifecyclePackageRoute{}, nil)
		if selected != "" || !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("creating binding selected a lifecycle package: %q, %v", selected, err)
		}
	})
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
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	t.Run("Archive and Attach after Update and Cold", func(t *testing.T) {
		testLifecycleWriterAfterUpdateAndCold(t, SnajpagentReceiptScope{
			WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, UserStateRoot: scope.UserStateRoot, Slug: receipt.Request.Slug,
		}, scope.HostStateRoot, scope.HostHelper, controller)
	})
}

func testLifecycleWriterAfterUpdateAndCold(t *testing.T, scope SnajpagentReceiptScope, hostRoot, hostHelper string, host *hostcontroller.Controller) {
	t.Helper()
	ctx := t.Context()
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		t.Fatal(err)
	}
	ruby, err = filepath.EvalSymlinks(ruby)
	if err != nil {
		t.Fatal(err)
	}
	targetApp := filepath.Dir(filepath.Dir(ruby))
	if !snajpagentUpdatePackageRoot(targetApp) {
		t.Skip("the staged descriptor fixture uses a second pinned Nix closure")
	}
	controller := snajpagentContinuityController(scope)
	original, err := sessionlaunch.InspectRetained(ctx, controller.Bindings, scope.Slug, nil)
	if err != nil {
		t.Fatal(err)
	}
	if targetApp == original.Spec.Descriptor.AppStorePath {
		t.Fatal("fixture Update did not change app")
	}
	receipt, rawReceipt, err := readSnajpagentLifecycleReceipt(scope)
	if err != nil {
		t.Fatal(err)
	}
	namespace := userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace)
	path := filepath.Join(namespace, "creation", scope.Slug+".json")
	launch, err := os.ReadFile(path)
	originalPrefix := bytes.TrimSuffix(launch, []byte("}\n"))
	if err != nil || len(originalPrefix) == len(launch) {
		t.Fatalf("read fixture creation continuation: %v", err)
	}
	prior := original
	var completed *sessionlaunch.ManagedResumeRecord
	var updatePath string
	for step := 1; step <= 2; step++ {
		// Freeze each prior cut with its actual writer app and stable journal.
		sequence, operation, err := prior.Origin()
		if err != nil {
			t.Fatal(err)
		}
		journal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Dotdir: filepath.Join(prior.Spec.InstanceDirectory, "members", "lead", "dotdir"), Owner: prior.Owner,
			Executable: filepath.Join(prior.Spec.Descriptor.AppStorePath, "bin", "snajpagent"),
			Directory:  ownerlaunch.JournalFileID{Device: 1, Inode: 2}, Journal: ownerlaunch.JournalFileID{Device: 1, Inode: 3},
			Sequence: sequence + uint64(step), End: uint64(4096 + step), SHA256: planDigest("fixture cut"),
		}, Lock: ownerlaunch.JournalFileID{Device: 1, Inode: 4}}
		cut, err := encodeSnajpagentResumeCut(journal, sequence, operation, sessionview.StartupAnchor{}, "")
		if err != nil {
			t.Fatal(err)
		}
		writer := snajpagentColdWriter{cut: cut, seal: sessionlaunch.SealedResumeWriter{
			Worker:  supervisor.ManagedResumePredecessor{Host: prior.Supervisor, Worker: prior.Worker, EnvironmentDigest: planDigest("fixture environment")},
			Journal: journal, ReadySHA256: inputdelivery.Digest(prior),
		}}
		proof := sessionlaunch.ManagedResumeCutProof{BindingRevision: prior.Binding.Revision, BindingSHA256: inputdelivery.Digest(prior.Binding),
			OriginSequence: sequence, OriginOperation: operation, Lead: writer.seal, Completed: completed}
		boot := "55555555-4444-4333-8222-111111111111"
		source := snajpagentColdSource{Schema: 1, Session: retainedSnajpagentCreationRef(receipt).Session,
			ReceiptID: receipt.ReceiptID, ReceiptSHA256: planDigest(string(rawReceipt)), DeliveriesSHA256: planDigest("fixture delivery"),
			Source: sessionlaunch.ManagedColdResumeSource{Cut: proof, Host: hostcontroller.ColdObservation{Predecessor: prior.Running.InvocationRef, CurrentBootID: boot}}}
		schema := `"schema":5`
		if step == 1 {
			boot, schema = prior.Running.BootID, `"schema":6`
			source.Schema, source.Source = 2, sessionlaunch.ManagedColdResumeSource{}
			source.UpdateOperationID, source.UpdateTargetID = planDigest("fixture Update"), planDigest("fixture target")
			source.Update = &sessionlaunch.ManagedUpdateResumeSource{Predecessor: prior.Running.InvocationRef, Cut: proof,
				SourceApp: prior.Spec.Descriptor.AppStorePath, TargetApp: targetApp}
			updatePath = filepath.Join(namespace, "recovery", source.UpdateOperationID+".json")
		}
		link, err := publishSnajpagentColdSource(ctx, scope, source)
		if err != nil {
			t.Fatal(err)
		}
		plan := snajpagentColdPlan{source: source, lead: writer}
		request := plan.request(prior, link)
		spec := request.Spec
		if err := os.MkdirAll(filepath.Dir(spec.PackageRoot), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(targetApp, spec.PackageRoot); err != nil {
			t.Fatal(err)
		}
		ref, err := host.Prepare(spec.Descriptor, spec.PackageRoot)
		if err != nil {
			t.Fatal(err)
		}
		running, observed, owner := prior.Running, prior.Supervisor, prior.Owner
		running.RequestRef, running.BootID, running.InvocationID = ref, boot, fmt.Sprintf("%032x", step)
		observed.Descriptor, observed.Digest, observed.BootID, observed.InvocationID = spec.Descriptor, ref.Digest, boot, running.InvocationID
		owner.BootID, owner.InstanceID = boot, fmt.Sprintf("%032x", 10+step)
		worker, err := supervisor.LeadStageRef(observed, spec.Worker)
		if err != nil {
			t.Fatalf("stage transfer %d: %v", step, err)
		}
		completed = &sessionlaunch.ManagedResumeRecord{Phase: sessionlaunch.LeadProved, Request: request, Host: &ref,
			Running: &running, Supervisor: &observed, Worker: &worker, Owner: &owner}
		record, err := json.Marshal(completed)
		if err != nil {
			t.Fatal(err)
		}
		data := bytes.Replace(originalPrefix, []byte(`"schema":1`), []byte(schema), 1)
		data = append(append(data, []byte(`,"resume":`)...), record...)
		if err := os.WriteFile(path, append(data, '}', '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		prior, err = controller.CurrentRetainedLead(ctx, original)
		if err != nil {
			t.Fatalf("reopen transfer %d: %v", step, err)
		}
	}
	if prior.Spec.Worker.ManagedResume.UpdateOperationID != "" || prior.Spec.Descriptor.AppStorePath != targetApp {
		t.Fatal("fixture did not publish an ordinary Cold on the adopted app")
	}
	originalApp := original.Spec.Descriptor.AppStorePath
	run := func(route SnajpagentLifecyclePackageRoute, refusePackage, refuseRoot bool) (string, error) {
		return resolveSnajpagentLifecycleWriter(ctx, scope, hostRoot, hostHelper, allowInventory, func(_ context.Context, app string) error {
			if app != originalApp && (app != targetApp || refusePackage) {
				return sessionlaunch.ErrHeld
			}
			return nil
		}, func(_ context.Context, root, app string) error {
			if app == originalApp && root == original.Spec.PackageRoot || app == targetApp && root == prior.Spec.PackageRoot && !refuseRoot {
				return nil
			}
			return sessionlaunch.ErrHeld
		}, route, nil)
	}
	for _, tc := range []struct {
		name  string
		route SnajpagentLifecyclePackageRoute
	}{{"Attach", SnajpagentLifecyclePackageRoute{}}, {"Archive", SnajpagentLifecyclePackageRoute{RequireOrdinaryWriter: true}}} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := run(tc.route, false, false); err != nil || got != targetApp {
				t.Fatalf("verified route selected %q: %v", got, err)
			}
			if got, err := run(tc.route, true, false); got != "" || !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("route admitted an unavailable target app: %q, %v", got, err)
			}
			if got, err := run(tc.route, false, true); got != "" || !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("route omitted the adopted package root check: %q, %v", got, err)
			}
		})
	}
	if err := os.Remove(updatePath); err != nil {
		t.Fatal(err)
	}
	if got, err := run(SnajpagentLifecyclePackageRoute{RequireOrdinaryWriter: true}, false, false); got != "" || !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("route admitted an unproved adopted writer: %q, %v", got, err)
	}
}
