package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func installLifecycleGuardSupervisorDoubles(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	for _, name := range []string{"systemd-run", "systemctl", "journalctl"} {
		body := "#!/bin/sh\nif [ \"$1\" = --r2c-probe ]; then echo owner-guard-double; exit 0; fi\n"
		if name == "systemctl" {
			body += "printf 'LoadState=not-found\\n'\nexit 0\n"
		} else {
			body += ": > \"$0.called\"\nexit 97\n"
		}
		if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"systemd-run", "systemctl", "journalctl"} {
		path, err := exec.LookPath(name)
		if err != nil || path != filepath.Join(directory, name) {
			t.Fatal("supervisor double path", path, err)
		}
		body, err := exec.Command(path, "--r2c-probe").CombinedOutput()
		if err != nil || string(body) != "owner-guard-double\n" {
			t.Fatal("supervisor double probe", string(body), err)
		}
	}
	return directory
}

func lifecycleBoundCaptureFixture(t *testing.T) (*Server, *teamruntime.Store, *session.Summary, string) {
	t.Helper()
	installLifecycleGuardSupervisorDoubles(t)
	server, _, summary, store, statePath := boundRecoveryFixture(t)
	selected, err := filepath.EvalSymlinks(server.config.HostProfile)
	if err != nil {
		t.Fatal(err)
	}
	server.config.PackageRoot, server.config.WorkspaceName = selected, "registered"
	path := filepath.Join(selected, "share/workspace-portal/runtime-contract.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"codexProviderBindingStateSchema":3,"codexProviderForkTransitionPolicy":1,"codexRuntimeAuthoritySchema":3}`), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state codexproviders.State
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	op := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	binding := state.Bindings["example"]
	evidence := codexproviders.BindingEvidence{Schema: 1, OperationID: op, Workspace: state.Workspace, Root: state.Root, Socket: state.Socket,
		PreviousBindingRevision: 1, CommittedBindingRevision: 2, SnapshotDigest: strings.Repeat("e", 64)}
	for original, row := range binding.Conversations {
		evidence.Participants = append(evidence.Participants, codexproviders.BindingParticipant{Key: codexproviders.BindingKey{Workspace: state.Root, Slug: "example",
			RootThreadID: binding.RootThreadID, Incarnation: binding.Incarnation, Member: row.Member, OriginalThreadID: original}, OldThreadID: original,
			NewThreadID: row.ThreadID, OldProvider: "openai", NewProvider: "openai"})
	}
	data, _ = json.Marshal(evidence)
	sum := sha256.Sum256(data)
	if err := os.WriteFile(filepath.Join(filepath.Dir(statePath), op+".snapshot.json.evidence"), data, 0600); err != nil {
		t.Fatal(err)
	}
	for original, row := range binding.Conversations {
		row.EvidenceDigest = hex.EncodeToString(sum[:])
		binding.Conversations[original] = row
	}
	state.Bindings["example"] = binding
	data, _ = json.Marshal(state)
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	return server, store, summary, statePath
}

func TestLifecycleBrowserAcceptanceFreezesTargetsBeforeItsWorker(t *testing.T) {
	for _, fault := range []string{"none", "runtime-busy", "team-busy", "capability-off", "changed-seal", "body-capture"} {
		t.Run(fault, func(t *testing.T) {
			server, store, summary, statePath := lifecycleBoundCaptureFixture(t)
			var release func()
			switch fault {
			case "runtime-busy":
				lock, err := session.LockRuntimeExclusive(server.config.AuthorityDir, "example")
				if err != nil {
					t.Fatal(err)
				}
				release = func() { lock.Close() }
			case "team-busy":
				var err error
				release, err = store.TryLockOperation("example")
				if err != nil {
					t.Fatal(err)
				}
			case "capability-off":
				selected, _ := filepath.EvalSymlinks(server.config.HostProfile)
				if err := os.WriteFile(filepath.Join(selected, "share/workspace-portal/runtime-contract.json"), []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "changed-seal":
				path := filepath.Join(filepath.Dir(statePath), "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb.snapshot.json.evidence")
				if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if release != nil {
				defer release()
			}
			target, err := lifecycleTargetIdentity(summary)
			if err != nil {
				t.Fatal(err)
			}
			body := `{"mode":"complete","targetId":"` + target + `"}`
			if fault == "body-capture" {
				body = strings.TrimSuffix(body, "}") + `,"codex_targets":null}`
			}
			response := postCreation(t, server, "/api/sessions/example/archive", body, "application/json")
			if fault != "none" {
				if response.Code != http.StatusConflict && !(fault == "body-capture" && response.Code == http.StatusBadRequest) {
					t.Fatalf("unsafe capture response %d %s", response.Code, response.Body.String())
				}
				if _, exists, _ := server.captureLifecycleOperation("example"); exists {
					t.Fatal("refused capture published a receipt")
				}
				return
			}
			if response.Code != http.StatusAccepted {
				t.Fatalf("browser lifecycle acceptance %d %s", response.Code, response.Body.String())
			}
			var accepted lifecycleOperation
			if err := json.Unmarshal(response.Body.Bytes(), &accepted); err != nil {
				t.Fatal(err)
			}
			server.operationWG.Wait()
			stored, err := server.operationStore.loadReadOnly()
			if err != nil || !session.SameCodexTargets(stored["example"].Options.CodexTargets, accepted.Options.CodexTargets) {
				t.Fatal("accepted selection was not durable", err)
			}
			targets := accepted.Options.CodexTargets
			if targets == nil || targets.ThreadID != "root-child" || targets.Revision != 2 || len(targets.Members) != 1 ||
				*targets.Members[0].OriginalThreadID != "member-origin" || *targets.Members[0].ThreadID != "member-child" || accepted.Options.TargetID != target {
				t.Fatal("browser capture changed original/native identity", accepted)
			}
			// The ordinary worker remains dormant. Its original failure can be
			// saved by exact-receipt result admission without executing lifecycle.
			memory, _, _ := server.captureLifecycleOperation("example")
			if stored["example"].State != "failed" || memory.State != "failed" {
				t.Fatal("original worker failure was not persisted", stored["example"], memory)
			}
			roster, err := store.Load("example", "thread-1")
			if err != nil || roster.Members[0].Thread != "member-origin" {
				t.Fatal("capture rewrote the original roster", err)
			}
		})
	}
}

func TestLifecycleNullDeleteCaptureRequiresExplicitOriginalUnstartedEligibility(t *testing.T) {
	for _, fault := range []string{"none", "attempted-absent", "sent-absent", "attempted-true", "sent-true", "fork", "archived", "no-project"} {
		t.Run(fault, func(t *testing.T) {
			server, store, _, _ := lifecycleBoundCaptureFixture(t)
			path := filepath.Join(server.config.Workspace, "work", "example", session.ManifestName)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			text := strings.ReplaceAll(string(data), "binding_origin_schema: 1", "binding_origin_schema: 2")
			text = strings.ReplaceAll(text, "state: ready", "state: creating")
			text = strings.ReplaceAll(text, "initial_goal_sent: true", "initial_goal_sent: false\n  initial_goal_attempted: false")
			switch fault {
			case "attempted-absent":
				text = strings.ReplaceAll(text, "  initial_goal_attempted: false\n", "")
			case "sent-absent":
				text = strings.ReplaceAll(text, "  initial_goal_sent: false\n", "")
			case "attempted-true":
				text = strings.ReplaceAll(text, "initial_goal_attempted: false", "initial_goal_attempted: true")
			case "sent-true":
				// A ready/sent origin cannot grant the unstarted exception.
				text = string(data)
			case "fork":
				text += "forked_from: source\n"
			case "archived":
				text = string(data) + "archive_operation_id: " + strings.Repeat("c", 64) + "\nfinalized_at: \"2026-11-25T12:00:00Z\"\n"
				archived := filepath.Join(server.config.Workspace, "archive", "example")
				if err := os.MkdirAll(filepath.Dir(archived), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Dir(path), archived); err != nil {
					t.Fatal(err)
				}
				writeWebTrackingFiles(t, archived, "archived")
				path = filepath.Join(archived, session.ManifestName)
			}
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(context.Background(), "example", "thread-1", false, func(roster *teamruntime.Roster) error {
				member := &roster.Members[0]
				member.Thread, member.State, member.CreateAttempted = "", "creating", true
				member.ProjectID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
				if fault == "no-project" {
					member.ProjectID, member.CreateAttempted = "", false
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			summary, err := session.Find(server.config.Workspace, "example")
			if err != nil {
				t.Fatal(err)
			}
			targets, release, err := server.captureLifecycleTargets(summary, "delete")
			if fault != "none" {
				if err == nil {
					release()
					t.Fatal("ineligible null row accepted", targets)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(targets.Members) != 1 || targets.Members[0].ThreadID != nil || targets.Members[0].OriginalThreadID != nil {
				t.Fatal("unstarted row acquired a native target", targets)
			}
			for _, kind := range []string{"archive", "revive"} {
				if _, err := store.CaptureLifecycleTargets("example", "thread-1", kind); err == nil {
					t.Fatal("null row admitted outside deletion", kind)
				}
			}
			release()
			if _, present, _ := server.captureLifecycleOperation("example"); present {
				t.Fatal("eligibility lookup manufactured an accepted operation")
			}
		})
	}
}

func TestSavedLifecycleOutcomeAdmissionUsesDurableReceiptWithoutExecution(t *testing.T) {
	for _, fault := range []string{"none", "source-absent", "deep-equal", "generation", "capability", "fence", "receipt", "attempt", "capture", "present-owner"} {
		t.Run(fault, func(t *testing.T) {
			server, _, summary, statePath := lifecycleBoundCaptureFixture(t)
			targets, release, err := server.captureLifecycleTargets(summary, "archive")
			if err != nil {
				t.Fatal(err)
			}
			release()
			target, err := lifecycleTargetIdentity(summary)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			op := lifecycleOperation{Slug: "example", Kind: "archive", State: "running", Phase: "starting", StartedAt: now, UpdatedAt: now,
				ReceiptID: strings.Repeat("d", 64), Attempt: 1, TargetIdentityVersion: lifecycleTargetIdentityVersion, Redirect: "/",
				Options: lifecycleOperationOptions{Mode: "complete", TargetID: target, TargetLocation: "work", JournalID: strings.Repeat("e", 64), CodexTargets: targets}}
			server.operationMu.Lock()
			err = server.replaceLifecycleOperationLocked("example", op)
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			expected := op.clone()
			switch fault {
			case "source-absent":
				if err := os.RemoveAll(filepath.Join(server.config.Workspace, "work", "example")); err != nil {
					t.Fatal(err)
				}
			case "generation":
				server.config.PackageRoot = filepath.Join(t.TempDir(), "other-package")
			case "capability":
				selected, _ := filepath.EvalSymlinks(server.config.HostProfile)
				if err := os.WriteFile(filepath.Join(selected, "share/workspace-portal/runtime-contract.json"), []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "fence":
				data, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(data, &fields); err != nil {
					t.Fatal(err)
				}
				fields["operation"] = json.RawMessage(`{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","target":"openai","catalogDigest":"` + strings.Repeat("a", 64) + `","phase":"applying","blockers":[],"createdAt":"2026-11-25T12:00:00Z","updatedAt":"2026-11-25T12:00:00Z"}`)
				data, _ = json.Marshal(fields)
				if err := os.WriteFile(statePath, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "receipt":
				expected.ReceiptID = strings.Repeat("f", 64)
			case "attempt":
				expected.Attempt++
			case "capture":
				expected.Options.CodexTargets.ThreadID = "other-current"
			case "present-owner":
				path := filepath.Join(server.config.Workspace, "worktrees", ".locks", "example.archive.json")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				writeServiceHandoffJSON(t, path, map[string]any{"schema": 2, "workspace": server.config.Workspace, "slug": "example", "phase": "prepared", "mode": "complete",
					"operation_id": op.Options.JournalID, "retained_thread_id": "thread-1", "target_tracking_sha256": strings.Repeat("f", 64)})
			}
			before, err := os.ReadFile(server.operationStore.path)
			if err != nil {
				t.Fatal(err)
			}
			called := false
			err = server.withSavedLifecycleOutcome(expected, func() error { called = true; return nil })
			positive := fault == "none" || fault == "source-absent" || fault == "deep-equal"
			if positive && (err != nil || !called) || !positive && (err == nil || called) {
				t.Fatal("saved outcome admission result", fault, err, called)
			}
			if !positive {
				want := map[string]string{"generation": "package generation changed", "capability": "consumers are unavailable", "fence": "provider scope is fenced",
					"receipt": "receipt changed", "attempt": "receipt changed", "capture": "receipt changed", "present-owner": "owner changed"}[fault]
				if !strings.Contains(err.Error(), want) {
					t.Fatal("refusal did not prove its owning gate", fault, err)
				}
			}
			after, readErr := os.ReadFile(server.operationStore.path)
			if readErr != nil || string(before) != string(after) {
				t.Fatal("proof lookup modified durable receipt", readErr)
			}
			if positive {
				// The actual worker exits through the dormant ordinary source
				// gate. Its bounded failure is saved using this exact receipt.
				server.operationWG.Add(1)
				server.runLifecycleJob(op, []string{"archive", "example", "--as-is"})
				restarted, err := server.operationStore.loadReadOnly()
				if err != nil || restarted["example"].State != "failed" || !sameLifecycleRequest(restarted["example"], op) {
					t.Fatal("returned original failure did not survive restart", restarted["example"], err)
				}
				if fault != "source-absent" {
					reconciled, present, err := server.lifecycleOperationForSlug("example")
					if err != nil || !present || reconciled.State != "failed" || !sameLifecycleRequest(reconciled, op) {
						t.Fatal("saved result reconciliation changed receipt ownership", reconciled, err)
					}
				}
			}
		})
	}
}

func TestCapturedDeletionCompletionUsesExactRetainedTargetWithoutSource(t *testing.T) {
	for _, fault := range []string{"none", "root", "capture", "absent", "manifest-missing"} {
		t.Run(fault, func(t *testing.T) {
			server, _, summary, statePath := lifecycleBoundCaptureFixture(t)
			targets, release, err := server.captureLifecycleTargets(summary, "delete")
			if err != nil {
				t.Fatal(err)
			}
			release()
			target, err := lifecycleTargetIdentity(summary)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
			op := lifecycleOperation{Slug: "example", Kind: "delete", State: "failed", Phase: "thread_retiring", StartedAt: now, UpdatedAt: now,
				ReceiptID: strings.Repeat("d", 64), Attempt: 1, TargetIdentityVersion: lifecycleTargetIdentityVersion, Redirect: "/",
				Options: lifecycleOperationOptions{TargetID: target, TargetLocation: "work", JournalID: strings.Repeat("e", 64), JournalExpected: true,
					JournalEvidence: strings.Repeat("f", 64), DeletedThreadID: "thread-1", CodexTargets: targets}}
			server.operationMu.Lock()
			err = server.replaceLifecycleOperationLocked("example", op)
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			writeCompletedRemovalMarker(t, server, "example", op.Options.JournalID, time.Now().UTC())
			paths, err := filepath.Glob(filepath.Join(server.config.UserStateRoot, "removed", "*", "*", "recovery.json"))
			if err != nil || len(paths) != 1 {
				t.Fatal("missing retained candidate", paths, err)
			}
			directory := filepath.Dir(paths[0])
			if err := os.Remove(filepath.Join(directory, "work")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(server.config.Workspace, "work", "example"), filepath.Join(directory, "work")); err != nil {
				t.Fatal(err)
			}
			var marker map[string]json.RawMessage
			data, err := os.ReadFile(paths[0])
			if err != nil || json.Unmarshal(data, &marker) != nil {
				t.Fatal("read retained candidate", err)
			}
			saved := targets.Clone()
			if fault == "capture" {
				saved.ThreadID = "wrong-root-child"
			}
			if fault != "absent" {
				marker["codex_targets"], _ = json.Marshal(saved)
			}
			data, _ = json.Marshal(marker)
			if err := os.WriteFile(paths[0], data, 0600); err != nil {
				t.Fatal(err)
			}
			manifest := filepath.Join(directory, "work", session.ManifestName)
			if fault == "root" {
				data, err := os.ReadFile(manifest)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(manifest, []byte(strings.Replace(string(data), "thread-1", "other-original", 1)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "manifest-missing" {
				if err := os.Remove(manifest); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			reconciled, present, err := server.lifecycleOperationForSlug("example")
			if err != nil || !present || !sameLifecycleRequest(reconciled, op) || !reconciled.Options.JournalExpected {
				t.Fatal("saved deletion receipt changed", reconciled, err)
			}
			if (reconciled.State == "complete") != (fault == "none") {
				t.Fatal("deletion completion borrowed a different retained target", fault, reconciled.State)
			}
			after, err := os.ReadFile(statePath)
			if err != nil || string(before) != string(after) {
				t.Fatal("completion wrote provider state", err)
			}
		})
	}
}

func TestLifecycleCapturedTargetsReceiptRoundtripAndIsolation(t *testing.T) {
	server, operation, _, _ := serviceHandoffFixture(t)
	operation.Options.CodexTargets = lifecycleTargetsFixture()
	expected := operation.clone()
	if !sameLifecycleOperation(operation, expected) || operation.Options.CodexTargets == expected.Options.CodexTargets {
		t.Fatal("capture comparison uses allocation identity")
	}
	server.operationMu.Lock()
	err := server.replaceLifecycleOperationLocked(operation.Slug, operation)
	server.operationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	*operation.Options.CodexTargets.Members[0].ThreadID = "mutated-input"
	captured, exists, _ := server.captureLifecycleOperation(operation.Slug)
	if !exists || !sameLifecycleOperation(captured, expected) {
		t.Fatal("receipt shares its caller's capture")
	}
	*captured.Options.CodexTargets.Members[0].ThreadID = "mutated-result"
	captured, _, _ = server.captureLifecycleOperation(operation.Slug)
	if !sameLifecycleOperation(captured, expected) {
		t.Fatal("captured receipt aliases stored selection")
	}
	views, err := server.lifecycleOperations()
	if err != nil || len(views) != 1 {
		t.Fatal("missing display receipt", views, err)
	}
	views[0].Options.CodexTargets.Revision = 1
	views, err = server.lifecycleOperations()
	if err != nil || views[0].Options.CodexTargets.Revision != ^uint64(0) {
		t.Fatal("display aliases the receipt's capture", err)
	}
	loaded, err := server.operationStore.loadReadOnly()
	if err != nil || !sameLifecycleOperation(loaded[operation.Slug], expected) {
		t.Fatal("uint64 capture changed across private store roundtrip", err)
	}
	legacy := expected.clone()
	legacy.Options.CodexTargets = nil
	if sameLifecycleOperation(legacy, expected) {
		t.Fatal("accepted absence compares equal to capture")
	}
	for _, malformed := range []string{
		`null`, `{}`, `{"incarnation":"` + strings.Repeat("b", 64) + `","revision":1,"threadId":"root","members":null}`,
		`{"incarnation":"` + strings.Repeat("b", 64) + `","revision":1,"revision":2,"threadId":"root","members":[]}`,
		`{"incarnation":"` + strings.Repeat("b", 64) + `","revision":1.0,"threadId":"root","members":[]}`,
		`{"incarnation":"` + strings.Repeat("b", 64) + `","revision":1,"threadId":"root","members":[{"member":"implementer0","originalThreadId":"old"}]}`,
	} {
		t.Run(malformed, func(t *testing.T) {
			var options lifecycleOperationOptions
			if err := json.Unmarshal([]byte(`{"codex_targets":`+malformed+`}`), &options); err == nil {
				t.Fatal("malformed optional capture became accepted absence")
			}
		})
	}
}

func TestLifecycleOperationStoreIsPrivateVersionedAndSurvivesRestart(t *testing.T) {
	workspace := t.TempDir()
	directory := filepath.Join(t.TempDir(), "operations")
	store, err := newLifecycleOperationStore(workspace, directory)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(filepath.Dir(store.directory)) != directory {
		t.Fatalf("operation state directory = %s, want it below %s", store.directory, directory)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	operation := lifecycleOperation{
		Slug: "example", Kind: "archive", State: "running", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/",
		Options: lifecycleOperationOptions{Mode: "complete"},
	}
	if err := store.save(map[string]lifecycleOperation{"example": operation}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
		t.Fatalf("operation state mode = %s", info.Mode())
	}
	data, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	var payload lifecycleOperationStorePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Schema != lifecycleOperationStoreSchema || payload.Workspace != workspace {
		t.Fatalf("operation state identity = %#v", payload)
	}

	restarted, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	if restarted["example"].State != "paused" {
		t.Fatalf("restarted operation = %#v", restarted["example"])
	}
	if matches, err := filepath.Glob(filepath.Join(store.directory, ".lifecycle-operations-*.tmp")); err != nil || len(matches) != 0 {
		t.Fatalf("temporary operation states = %v, %v", matches, err)
	}
}

func TestLifecycleOperationStoreRejectsUnsafeOrForeignState(t *testing.T) {
	workspace := t.TempDir()
	directory := filepath.Join(t.TempDir(), "operations")
	store, err := newLifecycleOperationStore(workspace, directory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store.directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path, []byte(`{"schema":1,"workspace":"foreign","operations":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.load(); err == nil || !strings.Contains(err.Error(), "owner-only") {
		t.Fatalf("unsafe operation state error = %v", err)
	}
	if err := os.Chmod(store.path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.load(); err == nil || !strings.Contains(err.Error(), "wrong workspace") {
		t.Fatalf("foreign operation state error = %v", err)
	}
}

func TestLifecycleOperationStoreReservesSpaceForRunningFailures(t *testing.T) {
	store, err := newLifecycleOperationStore(t.TempDir(), filepath.Join(t.TempDir(), "operations"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	operations := make(map[string]lifecycleOperation)
	for index := 0; ; index++ {
		slug := fmt.Sprintf("history-%03d", index)
		operations[slug] = lifecycleOperation{
			Slug: slug, Kind: "archive", State: "failed", Phase: "starting",
			StartedAt: now, UpdatedAt: now,
			Error: strings.Repeat("x", maxLifecycleOperationErrorBytes), Redirect: "/",
			Options: lifecycleOperationOptions{Mode: "complete"},
		}
		started := lifecycleOperation{
			Slug: "new-operation", Kind: "delete", State: "running", Phase: "starting",
			StartedAt: now, UpdatedAt: now, Redirect: "/",
		}
		if _, encodeErr := store.encode(mapWithOperation(operations, started)); encodeErr != nil {
			delete(operations, slug)
			if reserveErr := store.canPersistTerminalOutcomes(
				operations, started.Slug, started,
			); reserveErr == nil {
				t.Fatal("terminal outcome was not reserved at the store-size boundary")
			}
			return
		}
		if index >= maxLifecycleOperationRecords {
			t.Fatal("unable to construct a terminal-capacity boundary")
		}
	}
}

func mapWithOperation(
	operations map[string]lifecycleOperation, operation lifecycleOperation,
) map[string]lifecycleOperation {
	result := make(map[string]lifecycleOperation, len(operations)+1)
	for slug, existing := range operations {
		result[slug] = existing
	}
	result[operation.Slug] = operation
	return result
}

func TestIndexLifecycleOperationsAreIndependentOfSessionCards(t *testing.T) {
	server := newTestServer(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	server.operationMu.Lock()
	err := server.replaceLifecycleOperationLocked("missing-session", lifecycleOperation{
		Slug: "missing-session", Kind: "archive", State: "failed", Phase: "prepared",
		StartedAt: now, UpdatedAt: now, Error: "merge proof failed", Redirect: "/",
		Options: lifecycleOperationOptions{Mode: "complete"},
	})
	server.operationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/index-status", nil))
	var payload struct {
		Sessions   []indexSessionStatus `json:"sessions"`
		Operations []lifecycleOperation `json:"operations"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || len(payload.Sessions) != 0 || len(payload.Operations) != 1 {
		t.Fatalf("index status = %d %#v", response.Code, payload)
	}
	if payload.Operations[0].Slug != "missing-session" || payload.Operations[0].State != "failed" {
		t.Fatalf("index operation = %#v", payload.Operations[0])
	}
}

func TestNewLifecycleAfterCompletedRecoveredArchive(t *testing.T) {
	for _, testCase := range []struct {
		state   string
		pending bool
		want    int
	}{
		{"complete", false, http.StatusAccepted},
		{"failed", false, http.StatusConflict},
		{"paused", false, http.StatusConflict},
		{"complete", true, http.StatusConflict},
	} {
		t.Run(fmt.Sprintf("%s/pending=%t", testCase.state, testCase.pending), func(t *testing.T) {
			server := newTestServer(t)
			directory := filepath.Join(server.config.Workspace, "archive", "example")
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte("schema: 1\nslug: example\nrepositories: []\nfinalized_at: \"2026-09-09T10:06:13Z\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, directory, "archived")
			helper := filepath.Join(t.TempDir(), "dev-session")
			if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
			journalID := strings.Repeat("a", 64)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			server.operationMu.Lock()
			err := server.replaceLifecycleOperationLocked("example", lifecycleOperation{
				Slug: "example", Kind: "archive", State: testCase.state, Phase: "complete", Redirect: "/",
				StartedAt: now, UpdatedAt: now, ReceiptID: strings.Repeat("b", 64), Attempt: 2, TargetIdentityVersion: 2,
				Options: lifecycleOperationOptions{Mode: "archived", JournalID: journalID, JournalExpected: true,
					TargetID: strings.Repeat("c", 64), TargetLocation: "work"},
			})
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if testCase.pending {
				root := filepath.Join(server.config.Workspace, "worktrees", ".locks")
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				journal := fmt.Sprintf(`{"schema":2,"slug":"example","workspace":%q,"phase":"clusters_released","mode":"complete","operation_id":%q}`, server.config.Workspace, journalID)
				if err := os.WriteFile(filepath.Join(root, "example.archive.json"), []byte(journal), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			response := httptest.NewRecorder()
			server.startLifecycleOperation(t.Context(), response, "example", "revive", "/example/", []string{"revive", "example"},
				lifecycleOperationOptions{TargetID: deletionTargetForTest(t, server, "example"), JournalID: strings.Repeat("d", 64)}, "")
			if response.Code != testCase.want {
				t.Fatalf("new revive after recovered archive: %d %s, want %d", response.Code, response.Body.String(), testCase.want)
			}
		})
	}
}

func TestLifecycleOperationReconcilesExternalSuccess(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		kind      string
		tracking  string
		lifecycle string
		manifest  string
	}{
		{
			name: "archive", kind: "archive", tracking: "archive", lifecycle: "complete",
			manifest: "schema: 1\nslug: example\nfinalized_at: \"2026-09-09T10:06:13Z\"\n",
		},
		{
			name: "revive", kind: "revive", tracking: "work", lifecycle: "active",
			manifest: "schema: 1\nslug: example\n",
		},
		{name: "delete", kind: "delete"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := newTestServer(t)
			if testCase.tracking != "" {
				directory := filepath.Join(server.config.Workspace, testCase.tracking, "example")
				if err := os.MkdirAll(directory, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(testCase.manifest), 0o644); err != nil {
					t.Fatal(err)
				}
				writeWebTrackingFiles(t, directory, testCase.lifecycle)
			}
			now := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
			operationID := strings.Repeat("a", 64)
			options := lifecycleOperationOptions{JournalID: operationID}
			if testCase.kind == "archive" {
				options.Mode = "complete"
			}
			if testCase.tracking != "" {
				// The receipt must bind the exact directory/root whose terminal
				// state is being reconciled, not just the requested mode.
				options.TargetID = deletionTargetForTest(t, server, "example")
				options.TargetLocation = testCase.tracking
			}
			version := 0
			if testCase.kind != "delete" {
				version = 2
			}
			server.operationMu.Lock()
			err := server.replaceLifecycleOperationLocked("example", lifecycleOperation{
				Slug: "example", Kind: testCase.kind, State: "failed", Phase: "prepared",
				StartedAt: now, UpdatedAt: now, Error: "old failure",
				Redirect: operationRedirect("example", testCase.kind), Options: options, TargetIdentityVersion: version,
			})
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if testCase.kind == "delete" {
				writeCompletedRemovalMarker(t, server, "example", operationID, time.Now().UTC())
			}
			stored := server.operations["example"]
			succeeded, successErr := server.lifecycleOperationSucceeded("example", stored)
			if successErr != nil || !succeeded {
				t.Fatalf("authoritative success = %t, %v", succeeded, successErr)
			}
			// Wait for the bounded background owner pass before reading its cache.
			refreshTestIndexStatus(t, server, httptest.NewRecorder())
			response := httptest.NewRecorder()
			server.lifecycleStatus(response, "example")
			var operation lifecycleOperation
			if err := json.Unmarshal(response.Body.Bytes(), &operation); err != nil {
				t.Fatal(err)
			}
			if operation.State != "complete" || operation.Phase != "complete" || operation.Error != "" {
				t.Fatalf("reconciled operation = %#v", operation)
			}
		})
	}
}

func TestNewDeleteJournalNeverInheritsBrowserReceiptIdentity(t *testing.T) {
	for _, trackingPresent := range []bool{true, false} {
		name := "tracking-moved"
		if trackingPresent {
			name = "tracking-present"
		}
		t.Run(name, func(t *testing.T) {
			server := newTestServer(t)
			tracking := filepath.Join(server.config.Workspace, "work", "example")
			if err := os.MkdirAll(tracking, 0o755); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, tracking, "active")
			if err := os.WriteFile(
				filepath.Join(tracking, "portal.yml"),
				[]byte("schema: 1\nslug: example\ncodex:\n  thread_id: current-thread\nrepositories: []\n"),
				0o644,
			); err != nil {
				t.Fatal(err)
			}
			if !trackingPresent {
				if err := os.RemoveAll(tracking); err != nil {
					t.Fatal(err)
				}
			}
			root := filepath.Join(server.config.Workspace, "worktrees", ".locks")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			journal := fmt.Sprintf(
				`{"schema":1,"slug":"example","workspace":%q,"phase":"validated","force":false,"operation_id":%q}`,
				server.config.Workspace, strings.Repeat("b", 64),
			)
			if err := os.WriteFile(
				filepath.Join(root, "example.removal.json"), []byte(journal), 0o600,
			); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			server.operationMu.Lock()
			if err := server.replaceLifecycleOperationLocked("example", lifecycleOperation{
				Slug: "example", Kind: "delete", State: "complete", Phase: "complete",
				StartedAt: now, UpdatedAt: now, Redirect: "/",
				Options: lifecycleOperationOptions{
					TargetID: strings.Repeat("a", 64), DeletedThreadID: "old-thread",
				},
			}); err != nil {
				server.operationMu.Unlock()
				t.Fatal(err)
			}
			server.operationMu.Unlock()

			operation, exists, err := server.lifecycleOperationForSlug("example")
			if err != nil || !exists || operation.State != "paused" {
				t.Fatalf("reconciled delete journal = %#v, %t, %v", operation, exists, err)
			}
			if operation.Options.TargetID != "" ||
				operation.Options.DeletedThreadID != "" {
				t.Fatalf("external deletion inherited browser identity = %#v", operation.Options)
			}
			if operation.Options.JournalID != strings.Repeat("b", 64) ||
				!operation.Options.JournalExpected {
				t.Fatalf("external deletion journal identity = %#v", operation.Options)
			}
		})
	}
}

func TestMatchingDeleteJournalPreservesTheAcceptedBrowserIdentity(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, tracking, "active")
	if err := os.WriteFile(
		filepath.Join(tracking, "portal.yml"),
		[]byte("schema: 1\nslug: example\ncodex:\n  thread_id: deleted-thread\nrepositories: []\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	targetID := deletionTargetForTest(t, server, "example")
	journalID := strings.Repeat("a", 64)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	server.operationMu.Lock()
	if err := server.replaceLifecycleOperationLocked("example", lifecycleOperation{
		Slug: "example", Kind: "delete", State: "complete", Phase: "complete",
		StartedAt: now, UpdatedAt: now, Redirect: "/",
		ReceiptID: strings.Repeat("b", 64), Attempt: 1,
		Options: lifecycleOperationOptions{
			TargetID: targetID, DeletedThreadID: "deleted-thread",
			JournalID: journalID,
		},
	}); err != nil {
		server.operationMu.Unlock()
		t.Fatal(err)
	}
	accepted := server.operations["example"]
	server.operationMu.Unlock()

	// Rewriting the manifest changes the tracking directory ctime. The accepted
	// page identity is a stale-request guard, not the durable operation identity.
	if err := os.WriteFile(filepath.Join(tracking, "portal.yml.tmp"), []byte("updated"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(server.config.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := fmt.Sprintf(
		`{"schema":1,"slug":"example","workspace":%q,"phase":"validated","force":false,"operation_id":%q}`,
		server.config.Workspace, journalID,
	)
	if err := os.WriteFile(filepath.Join(root, "example.removal.json"), []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}

	operation, exists, err := server.lifecycleOperationForSlug("example")
	if err != nil || !exists {
		t.Fatalf("matching journal reconciliation = %#v, %t, %v", operation, exists, err)
	}
	if operation.State != "paused" || operation.Phase != "validated" ||
		operation.ReceiptID != accepted.ReceiptID || operation.Attempt != accepted.Attempt ||
		operation.Options.Force != accepted.Options.Force || operation.StartedAt != accepted.StartedAt {
		t.Fatalf("complete receipt with a retained matching journal = %#v", operation)
	}
	if operation.Options.TargetID != targetID ||
		operation.Options.DeletedThreadID != "deleted-thread" ||
		operation.Options.JournalID != journalID ||
		!operation.Options.JournalExpected {
		t.Fatalf("accepted deletion receipt was not preserved = %#v", operation.Options)
	}
}

func TestLifecycleOperationDoesNotInferDeletionFromAMissingManifest(t *testing.T) {
	server := newTestServer(t)
	tracking := filepath.Join(server.config.Workspace, "work", "example")
	if err := os.MkdirAll(tracking, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	operation := lifecycleOperation{
		Slug: "example", Kind: "delete", State: "failed", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/",
		Options: lifecycleOperationOptions{JournalID: strings.Repeat("a", 64)},
	}
	succeeded, err := server.lifecycleOperationSucceeded("example", operation)
	if err != nil || succeeded {
		t.Fatalf("missing manifest deletion proof = %t, %v", succeeded, err)
	}
}

func TestLifecycleOperationArchiveSuccessMatchesRequestedMode(t *testing.T) {
	server := newTestServer(t)
	directory := filepath.Join(server.config.Workspace, "archive", "example")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(directory, "portal.yml"),
		[]byte("schema: 1\nslug: example\nfinalized_at: \"2026-09-09T10:06:13Z\"\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	writeWebTrackingFiles(t, directory, "abandoned")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	succeeded, err := server.lifecycleOperationSucceeded("example", lifecycleOperation{
		Slug: "example", Kind: "archive", State: "failed", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/",
		Options: lifecycleOperationOptions{Mode: "complete"},
	})
	if err != nil || succeeded {
		t.Fatalf("mismatched archive mode proof = %t, %v", succeeded, err)
	}
}

func writeCompletedRemovalMarker(
	t *testing.T, server *Server, slug, operationID string, removedAt time.Time,
) {
	t.Helper()
	digest := sha256.Sum256([]byte(server.config.Workspace))
	workspaceID := filepath.Base(server.config.Workspace) + "-" + hex.EncodeToString(digest[:8])
	root := filepath.Join(server.config.UserStateRoot, "removed", workspaceID)
	directory := filepath.Join(root, "20260909T100613.000000Z-"+slug+"-123")
	if err := os.MkdirAll(filepath.Join(directory, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"schema": 1, "slug": slug, "workspace": server.config.Workspace,
		"state": "removed", "phase": "removed", "tracking": "work",
		"recovery": directory, "operation_id": operationID,
		"removed_at": removedAt.Format(time.RFC3339Nano),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "recovery.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCompletedLifecycleOperationExpiresButFailuresPersist(t *testing.T) {
	server := newTestServer(t)
	old := time.Now().UTC().Add(-lifecycleOperationSuccessRetention - time.Minute).Format(time.RFC3339Nano)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	server.operationMu.Lock()
	for slug, operation := range map[string]lifecycleOperation{
		"old-success": {
			Slug: "old-success", Kind: "delete", State: "complete", Phase: "complete",
			StartedAt: old, UpdatedAt: old, Redirect: "/",
		},
		"old-failure": {
			Slug: "old-failure", Kind: "archive", State: "failed", Phase: "prepared",
			StartedAt: old, UpdatedAt: old, Error: "still useful", Redirect: "/",
			Options: lifecycleOperationOptions{Mode: "complete"},
		},
		"new-success": {
			Slug: "new-success", Kind: "delete", State: "complete", Phase: "complete",
			StartedAt: now, UpdatedAt: now, Redirect: "/",
		},
	} {
		if err := server.replaceLifecycleOperationLocked(slug, operation); err != nil {
			server.operationMu.Unlock()
			t.Fatal(err)
		}
	}
	server.operationMu.Unlock()
	if _, _, err := server.lifecycleOperationForSlug("old-success"); err != nil {
		t.Fatal(err)
	}
	operations, err := server.lifecycleOperations()
	if err != nil {
		t.Fatal(err)
	}
	states := make(map[string]string)
	for _, operation := range operations {
		states[operation.Slug] = operation.State
	}
	if _, exists := states["old-success"]; exists || states["old-failure"] != "failed" || states["new-success"] != "complete" {
		t.Fatalf("retained lifecycle operations = %#v", states)
	}
}

func TestLifecycleOperationDismissalRejectsRunningAndRemovesTerminalState(t *testing.T) {
	server := newTestServer(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	operation := lifecycleOperation{
		Slug: "example", Kind: "archive", State: "running", Phase: "starting",
		StartedAt: now, UpdatedAt: now, Redirect: "/", ReceiptID: strings.Repeat("a", 64),
		Options: lifecycleOperationOptions{Mode: "complete", JournalID: strings.Repeat("b", 64)},
	}
	server.operationMu.Lock()
	if err := server.replaceLifecycleOperationLocked("example", operation); err != nil {
		server.operationMu.Unlock()
		t.Fatal(err)
	}
	server.operationMu.Unlock()
	response := httptest.NewRecorder()
	server.dismissLifecycleOperation(response, httptest.NewRequest(
		http.MethodDelete, "/", strings.NewReader(fmt.Sprintf(
			`{"receiptId":%q}`, operation.ReceiptID,
		)),
	), "example")
	if response.Code != http.StatusConflict {
		t.Fatalf("running dismissal = %d %q", response.Code, response.Body.String())
	}
	server.operationMu.Lock()
	operation.State = "failed"
	operation.Error = "failed"
	if err := server.replaceLifecycleOperationLocked("example", operation); err != nil {
		server.operationMu.Unlock()
		t.Fatal(err)
	}
	server.operationMu.Unlock()
	response = httptest.NewRecorder()
	server.dismissLifecycleOperation(response, httptest.NewRequest(
		http.MethodDelete, "/", strings.NewReader(fmt.Sprintf(
			`{"receiptId":%q}`, operation.ReceiptID,
		)),
	), "example")
	if response.Code != http.StatusNoContent {
		t.Fatalf("failed dismissal = %d %q", response.Code, response.Body.String())
	}
	server.operationMu.Lock()
	_, exists := server.operations["example"]
	server.operationMu.Unlock()
	if exists {
		t.Fatal("dismissed operation remains in memory")
	}
	loaded, err := server.operationStore.load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 0 {
		t.Fatalf("dismissed operation remains persisted: %#v", loaded)
	}
}

func TestLifecycleOperationDismissalCannotRemoveAReplacementReceipt(t *testing.T) {
	server := newTestServer(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	operation := func(receipt string) lifecycleOperation {
		return lifecycleOperation{
			Slug: "example", Kind: "archive", State: "failed", Phase: "prepared",
			StartedAt: now, UpdatedAt: now, Redirect: "/", ReceiptID: receipt,
			Error: "failed",
			Options: lifecycleOperationOptions{
				Mode: "complete", JournalID: strings.Repeat("c", 64),
			},
		}
	}
	server.operationMu.Lock()
	if err := server.replaceLifecycleOperationLocked(
		"example", operation(strings.Repeat("b", 64)),
	); err != nil {
		server.operationMu.Unlock()
		t.Fatal(err)
	}
	server.operationMu.Unlock()

	response := httptest.NewRecorder()
	server.dismissLifecycleOperation(response, httptest.NewRequest(
		http.MethodDelete, "/", strings.NewReader(fmt.Sprintf(
			`{"receiptId":%q}`, strings.Repeat("a", 64),
		)),
	), "example")
	if response.Code != http.StatusConflict ||
		!strings.Contains(response.Body.String(), "operation changed") {
		t.Fatalf("stale dismissal = %d %q", response.Code, response.Body.String())
	}
	server.operationMu.Lock()
	current, exists := server.operations["example"]
	server.operationMu.Unlock()
	if !exists || current.ReceiptID != strings.Repeat("b", 64) {
		t.Fatalf("replacement operation was dismissed: %#v", current)
	}
}

func TestLifecycleOperationRetryUsesPersistedOptions(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		kind      string
		tracking  string
		lifecycle string
		manifest  string
		options   lifecycleOperationOptions
		expected  string
	}{
		{
			name: "abandoned archive", kind: "archive", tracking: "work", lifecycle: "active",
			manifest: "schema: 1\nslug: example\n",
			options: lifecycleOperationOptions{
				Mode: "abandoned", JournalID: strings.Repeat("a", 64),
			},
			expected: "archive\nexample\n--as-is\n--portal-authorized\n--abandoned\n" +
				"--portal-operation-id\n" + strings.Repeat("a", 64) + "\n",
		},
		{
			name: "forced delete", kind: "delete", tracking: "work", lifecycle: "active",
			manifest: "schema: 1\nslug: example\ncodex:\n  thread_id: deleted-thread\n",
			options: lifecycleOperationOptions{
				Force: true, DeletedThreadID: "deleted-thread",
				JournalID: strings.Repeat("a", 64),
			},
			expected: "delete\nexample\n--as-is\n--portal-authorized\n--force\n" +
				"--portal-operation-id\n" + strings.Repeat("a", 64) + "\n",
		},
		{
			name: "abandoned revive", kind: "revive", tracking: "archive", lifecycle: "abandoned",
			manifest: "schema: 1\nslug: example\nfinalized_at: \"2026-09-09T10:06:13Z\"\n",
			options: lifecycleOperationOptions{
				AllowAbandoned: true, JournalID: strings.Repeat("a", 64),
			},
			expected: "revive\nexample\n--as-is\n--portal-authorized\n--allow-abandoned\n" +
				"--portal-operation-id\n" + strings.Repeat("a", 64) + "\n",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := newTestServer(t)
			directory := filepath.Join(server.config.Workspace, testCase.tracking, "example")
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "portal.yml"), []byte(testCase.manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, directory, testCase.lifecycle)

			arguments := filepath.Join(t.TempDir(), "arguments")
			helper := filepath.Join(t.TempDir(), "dev-session")
			if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGUMENTS\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("ARGUMENTS", arguments)
			server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			options := testCase.options
			options.TargetID = deletionTargetForTest(t, server, "example")
			options.TargetLocation = testCase.tracking
			operation := lifecycleOperation{
				Slug: "example", Kind: testCase.kind, State: "failed", Phase: "prepared",
				StartedAt: now, UpdatedAt: now, Error: "retry me",
				Redirect:  operationRedirect("example", testCase.kind),
				ReceiptID: strings.Repeat("d", 64), Options: options, TargetIdentityVersion: 2,
			}
			server.operationMu.Lock()
			if err := server.replaceLifecycleOperationLocked("example", operation); err != nil {
				server.operationMu.Unlock()
				t.Fatal(err)
			}
			loaded, err := server.operationStore.load()
			if err == nil {
				server.operations = loaded
			}
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}

			response := httptest.NewRecorder()
			requestBody := fmt.Sprintf(
				`{"receiptId":%q,"journalId":%q}`,
				operation.ReceiptID, options.JournalID,
			)
			server.retryLifecycleOperation(response, httptest.NewRequest(
				http.MethodPost, "/", strings.NewReader(requestBody),
			), "example")
			if response.Code != http.StatusAccepted {
				t.Fatalf("retry response = %d %q", response.Code, response.Body.String())
			}
			if operation := waitLifecycleOperation(t, server, "example"); operation.State != "complete" {
				t.Fatalf("retry operation = %#v", operation)
			}
			data, err := os.ReadFile(arguments)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != testCase.expected {
				t.Fatalf("retry arguments = %q", data)
			}
		})
	}
}

func TestLifecycleOperationErrorsAreBoundedAndHideCommandInvocation(t *testing.T) {
	err := commandFailure(
		"archive session", "", "useful explanation\nerror: command failed: /nix/store/secret/bin/dev-session "+strings.Repeat("x", 8192),
		errors.New("exit status 1"),
	)
	if len(err.Error()) > maxLifecycleOperationErrorBytes || !strings.Contains(err.Error(), "useful explanation") ||
		strings.Contains(err.Error(), "/nix/store/secret") {
		t.Fatalf("lifecycle error = %q", err)
	}
}

func TestLifecycleOperationStoreMissingFileIsEmpty(t *testing.T) {
	store, err := newLifecycleOperationStore(t.TempDir(), filepath.Join(t.TempDir(), "missing"))
	if err != nil {
		t.Fatal(err)
	}
	operations, err := store.load()
	if err != nil || len(operations) != 0 {
		t.Fatalf("missing operation state = %#v, %v", operations, err)
	}
	if _, err := os.Stat(store.path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("operation store was created by a read: %v", err)
	}
}

func TestLifecycleSnapshotGETDoesNotWaitForGenerationOrReceiptMutex(t *testing.T) {
	server := newTestServer(t)
	path := filepath.Join(t.TempDir(), "transition.lock")
	owner, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	server.config.TransitionLock = path
	now := time.Now().UTC()
	operation := lifecycleOperation{Slug: "example", Kind: "archive", State: "running", Phase: "tracking_committed", ReceiptID: strings.Repeat("a", 64)}
	server.publishLifecycleSnapshot("example", operation, now)
	server.operationMu.Lock()
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/example/operation", nil))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		server.operationMu.Unlock()
		t.Fatal("snapshot GET waited for mutation or generation proof")
	}
	server.operationMu.Unlock()
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "tracking_committed") {
		t.Fatalf("snapshot = %d %s", response.Code, response.Body.String())
	}
}

func TestIndexProgressOnlyReadsPublishedSnapshots(t *testing.T) {
	server := newTestServer(t)
	now := time.Now().UTC()
	server.indexStatusCache = cachedIndexStatus{created: now, authoritative: true, statuses: []indexSessionStatus{{Slug: "example"}}}
	server.publishLifecycleSnapshot("example", lifecycleOperation{Slug: "example", Kind: "archive", State: "running"}, now)
	// These unavailable owner paths must be irrelevant to a cache-only read.
	if err := os.RemoveAll(server.config.Workspace); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(server.config.HostProfile); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/index-status?progress=1", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"authoritative":true`) || !strings.Contains(response.Body.String(), `"state":"running"`) {
		t.Fatalf("progress = %d %s", response.Code, response.Body.String())
	}
	server.displayRefreshMu.Lock()
	pending := server.displayRefreshPending || server.displayFullPending
	server.displayRefreshMu.Unlock()
	if pending {
		t.Fatal("progress-only GET scheduled a proof pass")
	}
}

func TestDisplayGenerationContentionKeepsReceiptUnchanged(t *testing.T) {
	server := newTestServer(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	operation := lifecycleOperation{Slug: "example", Kind: "archive", State: "paused", Phase: "prepared", StartedAt: now, UpdatedAt: now, Redirect: "/", Options: lifecycleOperationOptions{Mode: "complete"}}
	server.operationMu.Lock()
	err := server.replaceLifecycleOperationLocked("example", operation)
	server.operationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(server.operationStore.path)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "transition.lock")
	owner, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	server.config.TransitionLock = path
	started := time.Now()
	err = server.refreshDisplaySnapshots(context.Background(), true)
	if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("display contention = %v", err)
	}
	after, err := os.ReadFile(server.operationStore.path)
	if err != nil {
		t.Fatal(err)
	}
	current, _, _ := server.captureLifecycleOperation("example")
	if string(before) != string(after) || current != operation {
		t.Fatal("display contention changed the durable outcome")
	}
	if time.Since(started) > time.Second || server.indexStatusRetryAt.Before(started.Add(29*time.Second)) {
		t.Fatal("display contention did not return promptly with error backoff")
	}
}

func TestLifecycleReconciliationCannotOverwriteRetryOrResurrectDismissedReceipt(t *testing.T) {
	for _, change := range []string{"retry", "dismiss", "replace-after-dismiss"} {
		t.Run(change, func(t *testing.T) {
			server := newTestServer(t)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			original := lifecycleOperation{Slug: "example", Kind: "archive", State: "failed", Phase: "starting", StartedAt: now, UpdatedAt: now, Redirect: "/", ReceiptID: strings.Repeat("a", 64), Attempt: 1, Options: lifecycleOperationOptions{Mode: "complete"}}
			server.operationMu.Lock()
			err := server.replaceLifecycleOperationLocked("example", original)
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			captured, existed, revision := server.captureLifecycleOperation("example")
			// A slow pass has already proposed an outcome for its captured attempt.
			proposed := captured
			proposed.State = "complete"
			server.operationMu.Lock()
			switch change {
			case "retry":
				original.Attempt++
				original.State = "running"
				err = server.replaceLifecycleOperationLocked("example", original)
			default:
				err = server.removeLifecycleOperationLocked("example")
			}
			if err == nil && change == "replace-after-dismiss" {
				original.ReceiptID = strings.Repeat("b", 64)
				err = server.replaceLifecycleOperationLocked("example", original)
			}
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if accepted, err := server.acceptLifecycleReconciliation("example", captured, existed, revision, proposed, true, proposed); err != nil || accepted {
				t.Fatalf("stale reconciliation accepted = %t, error = %v", accepted, err)
			}
			current, exists, _ := server.captureLifecycleOperation("example")
			if change == "dismiss" {
				if exists {
					t.Fatal("dismissed receipt was resurrected")
				}
			} else if current != original {
				t.Fatalf("new receipt overwritten: %#v", current)
			}
		})
	}
}

// These store fixtures exercise fresh reconciliation without a background owner.
func freshLifecycleStoreServer(t *testing.T) *Server {
	t.Helper()
	workspace := t.TempDir()
	store, err := newLifecycleOperationStore(workspace, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		config: Config{Workspace: workspace}, operationStore: store,
		operations: make(map[string]lifecycleOperation), operationRevisions: make(map[string]uint64),
	}
}

func TestLifecycleFreshOwnerReconciliationRetriesProgressConflict(t *testing.T) {
	server := freshLifecycleStoreServer(t)
	journalRoot := filepath.Join(server.config.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(journalRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(journalRoot, "example.archive.json")
	writeJournal := func(mode, journalID string) {
		t.Helper()
		payload := fmt.Sprintf(
			`{"schema":2,"slug":"example","workspace":%q,"phase":"prepared","mode":%q,"operation_id":%q}`,
			server.config.Workspace, mode, journalID,
		)
		if err := os.WriteFile(journalPath+".tmp", []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(journalPath+".tmp", journalPath); err != nil {
			t.Fatal(err)
		}
	}
	journalA, journalB := strings.Repeat("a", 64), strings.Repeat("b", 64)
	writeJournal("complete", journalA)
	progressA, err := session.PendingLifecycleProgress(server.config.Workspace, "example")
	if err != nil || progressA == nil {
		t.Fatalf("journal A progress = %#v, %v", progressA, err)
	}
	original := operationFromProgress("example", *progressA)
	original.State, original.Phase = "running", "starting"
	server.operationMu.Lock()
	err = server.replaceLifecycleOperationLocked("example", original)
	server.operationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	captured, existed, revision := server.captureLifecycleOperation("example")
	preparedA, exists, err := server.proposeLifecycleOperation(t.Context(), "example", captured, existed, progressA, nil, time.Now().UTC())
	if err != nil || !exists || preparedA.Phase != "prepared" {
		t.Fatalf("A proposal = %#v, %t, %v", preparedA, exists, err)
	}
	// A worker accepts its already-computed A progress after B replaces the journal.
	writeJournal("abandoned", journalB)
	if applied, err := server.acceptLifecycleReconciliation("example", captured, existed, revision, preparedA, true, preparedA); err != nil || !applied {
		t.Fatalf("A progress acceptance = %t, %v", applied, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	operation, exists, err := server.reconcileLifecycleOperation(ctx, "example", captured, existed, revision)
	if err != nil || !exists || operation.State != "paused" || operation.Phase != "prepared" ||
		operation.Options.JournalID != journalB || operation.Options.Mode != "abandoned" ||
		operation.ReceiptID == original.ReceiptID {
		t.Fatalf("fresh replacement = %#v, %t, %v", operation, exists, err)
	}
	stored, present, _ := server.captureLifecycleOperation("example")
	if !present || stored != operation {
		t.Fatalf("accepted replacement = %#v, want %#v", stored, operation)
	}
	reloaded, err := server.operationStore.loadReadOnly()
	if err != nil || reloaded["example"] != operation {
		t.Fatalf("durable replacement = %#v, %v", reloaded, err)
	}
}

func TestLifecycleFreshOwnerReconciliationHonorsDeadline(t *testing.T) {
	for _, name := range []string{"canceled", "expired"} {
		t.Run(name, func(t *testing.T) {
			server := freshLifecycleStoreServer(t)
			now := time.Now().UTC().Format(time.RFC3339Nano)
			original := lifecycleOperation{Slug: "example", Kind: "archive", State: "running", Phase: "starting", StartedAt: now, UpdatedAt: now, Redirect: "/", ReceiptID: strings.Repeat("a", 64), Options: lifecycleOperationOptions{Mode: "complete"}}
			server.operationMu.Lock()
			err := server.replaceLifecycleOperationLocked("example", original)
			server.operationMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(server.operationStore.path)
			if err != nil {
				t.Fatal(err)
			}
			captured, existed, revision := server.captureLifecycleOperation("example")
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			wantErr := context.Canceled
			if name == "expired" {
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer cancel()
				wantErr = context.DeadlineExceeded
			}
			operation, exists, err := server.reconcileLifecycleOperation(ctx, "example", captured, existed, revision)
			if !errors.Is(err, wantErr) || !exists || operation != original {
				t.Fatalf("bounded result = %#v, %t, %v", operation, exists, err)
			}
			after, err := os.ReadFile(server.operationStore.path)
			if err != nil {
				t.Fatal(err)
			}
			stored, present, currentRevision := server.captureLifecycleOperation("example")
			if string(before) != string(after) || !present || stored != original || currentRevision != revision {
				t.Fatal("expired owner changed durable receipt authority")
			}
		})
	}
}

func TestLifecycleFreshOwnerReconciliationAcceptsNoopAndAbsence(t *testing.T) {
	server := freshLifecycleStoreServer(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	original := lifecycleOperation{Slug: "example", Kind: "archive", State: "running", Phase: "starting", StartedAt: now, UpdatedAt: now, Redirect: "/", ReceiptID: strings.Repeat("a", 64), Options: lifecycleOperationOptions{Mode: "complete"}}
	server.operationMu.Lock()
	err := server.replaceLifecycleOperationLocked("example", original)
	server.operationMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	captured, existed, revision := server.captureLifecycleOperation("example")
	if applied, err := server.acceptLifecycleReconciliation("example", captured, existed, revision, captured, true, captured); err != nil || !applied {
		t.Fatalf("matched no-op acceptance = %t, %v", applied, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	operation, exists, err := server.reconcileLifecycleOperation(ctx, "example", captured, existed, revision)
	if err != nil || !exists || operation != original {
		t.Fatalf("unchanged reconciliation = %#v, %t, %v", operation, exists, err)
	}
	missing, present, missingRevision := server.captureLifecycleOperation("missing")
	if applied, err := server.acceptLifecycleReconciliation("missing", missing, present, missingRevision, missing, false, missing); err != nil || !applied {
		t.Fatalf("matched absence acceptance = %t, %v", applied, err)
	}
	operation, exists, err = server.reconcileLifecycleOperation(ctx, "missing", missing, present, missingRevision)
	if err != nil || exists || operation != missing {
		t.Fatalf("absent reconciliation = %#v, %t, %v", operation, exists, err)
	}
}

func TestLifecycleOperationTimeoutIncludesPackageAndExecutorWaits(t *testing.T) {
	for _, gate := range []string{"generation", "executor"} {
		t.Run(gate, func(t *testing.T) {
			server := newTestServer(t)
			path := filepath.Join(t.TempDir(), "transition.lock")
			owner, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			server.config.TransitionLock = path
			if gate == "generation" {
				if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX); err != nil {
					t.Fatal(err)
				}
			} else {
				browserTargetFixture(t, server, "work", "active", "")
				helper := filepath.Join(t.TempDir(), "dev-session")
				if err := os.WriteFile(helper, []byte("#!/bin/sh\nexec sleep infinity\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				server.config.DevSession = fixtureDevSessionCommand(t, server.config.Workspace, helper)
			}

			options := lifecycleOperationOptions{}
			if gate == "executor" {
				summary, findErr := session.Find(server.config.Workspace, "example")
				if findErr != nil {
					t.Fatal(findErr)
				}
				options.TargetID, err = lifecycleTargetIdentity(summary)
				if err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now()
			err = server.executeLifecycleOperation(context.Background(), 25*time.Millisecond, "example", "archive", nil, options)
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > time.Second {
				t.Fatalf("%s wait = %v after %s", gate, err, time.Since(started))
			}
		})
	}
}

func TestFastLifecycleRefreshSkipsFailedAndCompletedReceiptsAndTargetReads(t *testing.T) {
	server := newTestServer(t)
	checked := time.Now().UTC().Add(-time.Hour)
	root := filepath.Join(server.config.Workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for slug, state := range map[string]string{"running": "running", "failed": "failed", "completed": "complete"} {
		operation := lifecycleOperation{Slug: slug, Kind: "archive", State: state, Phase: "starting", StartedAt: checked.Format(time.RFC3339Nano), UpdatedAt: checked.Format(time.RFC3339Nano), Redirect: "/", Options: lifecycleOperationOptions{Mode: "complete"}}
		server.operationMu.Lock()
		err := server.replaceLifecycleOperationLocked(slug, operation)
		server.operationMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		// Retain a positively sampled target. Fast progress must keep that view,
		// rather than replace it with a new filesystem-derived sample every second.
		operation.CurrentTarget = &lifecycleTargetSnapshot{Slug: slug, TargetID: strings.Repeat("a", 64), TargetIdentityVersion: 2}
		server.publishLifecycleSnapshot(slug, operation, checked)
		if state != "running" {
			if err := os.WriteFile(filepath.Join(root, slug+".archive.json"), []byte("invalid journal"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := server.refreshDisplaySnapshots(context.Background(), false); err != nil {
		t.Fatalf("fast pass inspected terminal receipt evidence: %v", err)
	}
	server.operationSnapshotMu.RLock()
	running := server.operationSnapshots["running"]
	failed, completed := server.operationSnapshots["failed"], server.operationSnapshots["completed"]
	server.operationSnapshotMu.RUnlock()
	if !running.checkedAt.After(checked) || running.operation.CurrentTarget == nil {
		t.Fatal("running progress lost its published target")
	}
	if failed.checkedAt != checked || completed.checkedAt != checked {
		t.Fatal("fast pass refreshed nonrunning rows")
	}
	if err := server.refreshDisplaySnapshots(context.Background(), true); err == nil {
		t.Fatal("ordinary full discovery ignored malformed journal evidence")
	}
}

func TestLifecycleCommandReceiptIsExpectedDataOnly(t *testing.T) {
	server, store, summary, _ := lifecycleBoundCaptureFixture(t)
	targets, err := store.CaptureLifecycleTargets("example", summary.Codex.ThreadID, "archive")
	if err != nil {
		t.Fatal(err)
	}
	target, err := lifecycleTargetIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	op := lifecycleOperation{Slug: "example", Kind: "archive", State: "running", Phase: "starting", StartedAt: now, UpdatedAt: now, ReceiptID: strings.Repeat("d", 64), Attempt: 1, TargetIdentityVersion: lifecycleTargetIdentityVersion, Redirect: "/", Options: lifecycleOperationOptions{Mode: "archived", TargetID: target, TargetLocation: "work", JournalID: strings.Repeat("e", 64), CodexTargets: targets}}
	if err := server.operationStore.save(map[string]lifecycleOperation{"example": op}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(server.operationStore.path)
	if err != nil {
		t.Fatal(err)
	}
	force := true
	base := LifecycleCommandExpectation{Kind: "archive", OperationID: op.Options.JournalID, OriginalRoot: summary.Codex.ThreadID, NativeCommand: "thread/retire", Force: &force, Targets: targets.Clone()}
	for _, fault := range []string{"equal", "absent", "capture", "id", "kind", "root", "command", "force"} {
		t.Run(fault, func(t *testing.T) {
			expected := base
			expected.Targets = targets.Clone()
			switch fault {
			case "absent":
				expected.Targets = nil
			case "capture":
				expected.Targets.Revision++
			case "id":
				expected.OperationID = strings.Repeat("f", 64)
			case "kind":
				expected.Kind = "delete"
			case "root":
				expected.OriginalRoot = targets.ThreadID
			case "command":
				expected.NativeCommand = "thread/create"
			case "force":
				f := false
				expected.Force = &f
			}
			found, err := ValidateLifecycleCommandReceipt(server.config.Workspace, server.config.UserStateRoot, "example", expected)
			if fault == "equal" {
				if err != nil || !found {
					t.Fatal(found, err)
				}
			} else if err == nil || found {
				t.Fatal("invalid receipt expectation admitted", found, err)
			}
			after, _ := os.ReadFile(server.operationStore.path)
			if string(after) != string(before) {
				t.Fatal("read-only proof changed receipt")
			}
		})
	}
	op.State, op.Phase, op.FinishedAt = "complete", "complete", now
	if err := server.operationStore.save(map[string]lifecycleOperation{"example": op}); err != nil {
		t.Fatal(err)
	}
	if found, err := ValidateLifecycleCommandReceipt(server.config.Workspace, server.config.UserStateRoot, "example", base); err == nil || found {
		t.Fatal("same completed operation became fresh", found, err)
	}
	base.OperationID = strings.Repeat("f", 64)
	if found, err := ValidateLifecycleCommandReceipt(server.config.Workspace, server.config.UserStateRoot, "example", base); err != nil || found {
		t.Fatal("unrelated terminal receipt became an active owner", found, err)
	}
}

func TestLifecycleCommandDiscoveredCLIArchiveKeepsJournalTarget(t *testing.T) {
	for _, fault := range []string{"equal", "missing-journal", "changed-journal", "missing-evidence", "changed-target", "missing-target", "browser-target"} {
		t.Run(fault, func(t *testing.T) {
			server, _, prelude, value := serviceHandoffFixture(t)
			journal := publishServiceOrdinaryJournal(t, server, value)
			if err := os.Remove(prelude); err != nil {
				t.Fatal(err)
			}
			progress, err := session.PendingLifecycleProgress(server.config.Workspace, "example")
			if err != nil {
				t.Fatal(err)
			}
			op := operationFromProgress("example", *progress)
			server.bindLifecycleJournalTarget(&op, *progress)
			if op.Options.TargetID != "" || op.Options.JournalTargetID == "" {
				t.Fatal("fixture did not discover a CLI-owned journal", op)
			}
			if err := os.MkdirAll(filepath.Join(server.config.Workspace, "archive"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(server.config.Workspace, "work", "example"), filepath.Join(server.config.Workspace, "archive", "example")); err != nil {
				t.Fatal(err)
			}
			writeWebTrackingFiles(t, filepath.Join(server.config.Workspace, "archive", "example"), "archived")
			manifest := filepath.Join(server.config.Workspace, "archive", "example", "portal.yml")
			data, err := os.ReadFile(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(manifest, append(data, []byte("finalized_at: '2026-12-02T22:37:13Z'\n")...), 0600); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "missing-journal":
				if err := os.Remove(journal); err != nil {
					t.Fatal(err)
				}
			case "changed-journal":
				op.Options.JournalEvidence = strings.Repeat("f", 64)
			case "missing-evidence":
				op.Options.JournalEvidence = ""
			case "changed-target":
				op.Options.JournalTargetID = strings.Repeat("f", 64)
			case "missing-target":
				op.Options.JournalTargetID, op.Options.JournalTargetLocation = "", ""
			case "browser-target":
				op.Options.TargetID, op.Options.TargetLocation = strings.Repeat("f", 64), "work"
				op.TargetIdentityVersion = lifecycleTargetIdentityVersion
			}
			if err := server.operationStore.save(map[string]lifecycleOperation{"example": op}); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(server.operationStore.path)
			if err != nil {
				t.Fatal(err)
			}
			found, err := ValidateLifecycleCommandReceipt(server.config.Workspace, server.config.UserStateRoot, "example", LifecycleCommandExpectation{
				Kind: "archive", OperationID: op.Options.JournalID, OriginalRoot: "thread-1", NativeCommand: "team/archive-explicit",
			})
			if fault == "equal" {
				if err != nil || !found {
					t.Fatal("discovered CLI archive could not retire its original root", found, err)
				}
			} else if err == nil || found {
				t.Fatal("changed lifecycle proof accepted", found, err)
			}
			after, _ := os.ReadFile(server.operationStore.path)
			if string(before) != string(after) {
				t.Fatal("validation changed the receipt")
			}
		})
	}
}

func TestLifecycleBrowserCannotCaptureOverAuxiliaryArchiveOwner(t *testing.T) {
	server, _, summary, statePath := lifecycleBoundCaptureFixture(t)
	target, err := lifecycleTargetIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(server.config.Workspace, "worktrees", ".locks", "example.archive-cleanup.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	// A present sidecar belongs to Ruby's strict restore path. Neither valid
	// nor malformed bytes may be reclassified as fresh browser acceptance.
	before := []byte(`{"operation_id":"` + strings.Repeat("e", 64) + `"}`)
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	stateBefore, _ := os.ReadFile(statePath)
	response := postCreation(t, server, "/api/sessions/example/archive", `{"mode":"complete","targetId":"`+target+`"}`, "application/json")
	server.operationWG.Wait()
	if response.Code != http.StatusConflict {
		t.Fatalf("accepted a second capture over sidecar owner: %d %s", response.Code, response.Body.String())
	}
	if _, exists, _ := server.captureLifecycleOperation("example"); exists {
		t.Fatal("auxiliary owner fabricated a new browser receipt")
	}
	after, _ := os.ReadFile(path)
	stateAfter, _ := os.ReadFile(statePath)
	if string(before) != string(after) || string(stateBefore) != string(stateAfter) {
		t.Fatal("refusal changed saved owner/state")
	}
}

type lifecyclePublicationResponse struct {
	*httptest.ResponseRecorder
	check func()
}

func (response *lifecyclePublicationResponse) WriteHeader(code int) {
	if code == http.StatusAccepted {
		response.check()
	}
	response.ResponseRecorder.WriteHeader(code)
}

func TestLifecycleAuxiliaryOwnersRefuseFreshAndFailedSupersession(t *testing.T) {
	for _, owner := range []string{"sidecar", "metadata-before-move", "metadata-wrong-owner", "metadata-ambiguous", "metadata-nonempty", "empty", "terminal"} {
		for _, supersede := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/supersede-%t", owner, supersede), func(t *testing.T) {
				server, store, summary, statePath := lifecycleBoundCaptureFixture(t)
				// Supervisor resolution/probes isolate every path before HTTP.
				// Cancellation occurs only after admission/publication proof.
				shadow, err := exec.LookPath("systemd-run")
				if err != nil {
					t.Fatal(err)
				}
				target, err := lifecycleTargetIdentity(summary)
				if err != nil {
					t.Fatal(err)
				}
				var prior []byte
				receiptID := ""
				if supersede {
					targets, release, err := server.captureLifecycleTargets(summary, "archive")
					if err != nil {
						t.Fatal(err)
					}
					release()
					now := time.Now().UTC().Format(time.RFC3339Nano)
					receiptID = strings.Repeat("d", 64)
					op := lifecycleOperation{Slug: "example", Kind: "archive", State: "failed", Phase: "starting", Error: "original fixture failure", StartedAt: now, UpdatedAt: now, FinishedAt: now, ReceiptID: receiptID, Attempt: 1, TargetIdentityVersion: lifecycleTargetIdentityVersion, Redirect: "/", Options: lifecycleOperationOptions{Mode: "complete", TargetID: target, TargetLocation: "work", JournalID: strings.Repeat("e", 64), CodexTargets: targets}}
					server.operationMu.Lock()
					err = server.replaceLifecycleOperationLocked("example", op)
					server.operationMu.Unlock()
					if err != nil {
						t.Fatal(err)
					}
					prior, err = os.ReadFile(server.operationStore.path)
					if err != nil {
						t.Fatal(err)
					}
				}
				var ownerPath string
				var ownerBytes []byte
				if owner == "sidecar" {
					ownerPath = filepath.Join(server.config.Workspace, "worktrees", ".locks", "example.archive-cleanup.json")
					if err := os.MkdirAll(filepath.Dir(ownerPath), 0700); err != nil {
						t.Fatal(err)
					}
					ownerBytes = []byte(`{"operation_id":"` + strings.Repeat("b", 64) + `"}`)
					if err := os.WriteFile(ownerPath, ownerBytes, 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					root := userstate.WorkspaceDirectory(server.config.UserStateRoot, "removed", server.config.Workspace)
					directory := filepath.Join(root, "one-example-candidate")
					if err := os.MkdirAll(directory, 0700); err != nil {
						t.Fatal(err)
					}
					if owner != "empty" {
						marker := map[string]any{"schema": 1, "slug": "example", "workspace": server.config.Workspace, "operation_id": strings.Repeat("b", 64), "state": "prepared", "phase": "prepared", "tracking": "work", "recovery": directory}
						if owner == "metadata-wrong-owner" {
							marker["workspace"] = server.config.Workspace + "-other"
						}
						if owner == "terminal" {
							marker["state"], marker["phase"], marker["removed_at"] = "removed", "removed", time.Now().UTC().Format(time.RFC3339Nano)
							if err := os.Mkdir(filepath.Join(directory, "work"), 0700); err != nil {
								t.Fatal(err)
							}
						}
						ownerPath = filepath.Join(directory, "recovery.json")
						if owner == "metadata-nonempty" {
							ownerPath = filepath.Join(directory, "unsealed")
						}
						ownerBytes, _ = json.Marshal(marker)
						if err := os.WriteFile(ownerPath, ownerBytes, 0600); err != nil {
							t.Fatal(err)
						}
						if owner == "metadata-ambiguous" {
							other := filepath.Join(root, "two-example-candidate")
							if err := os.Mkdir(other, 0700); err != nil {
								t.Fatal(err)
							}
							marker["recovery"] = other
							body, _ := json.Marshal(marker)
							if err := os.WriteFile(filepath.Join(other, "recovery.json"), body, 0600); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
				server.operationMu.Lock()
				revision := server.operationRevisions["example"]
				server.operationMu.Unlock()
				stateBefore, _ := os.ReadFile(statePath)
				checked := false
				response := &lifecyclePublicationResponse{ResponseRecorder: httptest.NewRecorder(), check: func() {
					checked = true
					if lock, err := session.LockRuntimeExclusive(server.config.AuthorityDir, "example"); err == nil {
						lock.Close()
						t.Fatal("runtime ownership ended before durable HTTP acceptance")
					}
					if release, err := store.TryLockOperation("example"); err == nil {
						release()
						t.Fatal("team ownership ended before durable HTTP acceptance")
					}
					stored, err := server.operationStore.loadReadOnly()
					if err != nil || stored["example"].Options.CodexTargets == nil || stored["example"].ReceiptID == "" {
						t.Fatal("acceptance did not persist under actual locks", stored, err)
					}
					server.cancelOperations()
				}}
				body := `{"mode":"complete","targetId":"` + target + `","receiptId":"` + receiptID + `"}`
				request := httptest.NewRequest(http.MethodPost, "/api/sessions/example/archive", strings.NewReader(body))
				request.Header.Set("Origin", server.config.BaseURL)
				request.Header.Set("Content-Type", "application/json")
				server.Handler().ServeHTTP(response, request)
				server.cancelOperations()
				server.operationWG.Wait()
				positive := owner == "empty" || owner == "terminal"
				if positive {
					if response.Code != http.StatusAccepted || !checked {
						t.Fatal("valid no-pending case refused", response.Code, response.Body.String())
					}
				} else {
					if response.Code != http.StatusConflict || checked {
						t.Fatal("pending owner accepted", response.Code, response.Body.String())
					}
					expectedError := map[string]string{"sidecar": "accepted archive cleanup", "metadata-before-move": "accepted removal", "metadata-wrong-owner": "different or malformed owner", "metadata-ambiguous": "accepted removal", "metadata-nonempty": "open removal recovery marker"}[owner]
					if !strings.Contains(response.Body.String(), expectedError) || strings.Contains(response.Body.String(), "context canceled") {
						t.Fatal("refusal did not prove auxiliary owner", expectedError, response.Body.String())
					}
					after, err := os.ReadFile(server.operationStore.path)
					if supersede {
						if err != nil || !bytes.Equal(after, prior) {
							t.Fatal("refusal rewrote durable failed receipt", err)
						}
					} else if !errors.Is(err, os.ErrNotExist) {
						t.Fatal("refusal created a receipt", err)
					}
					server.operationMu.Lock()
					afterRevision := server.operationRevisions["example"]
					server.operationMu.Unlock()
					if afterRevision != revision {
						t.Fatal("refusal advanced receipt CAS revision", revision, afterRevision)
					}
				}
				if _, err := os.Lstat(shadow + ".called"); !positive && !errors.Is(err, os.ErrNotExist) {
					t.Fatal("guard test launched an archive worker", err)
				}
				stateAfter, _ := os.ReadFile(statePath)
				if !bytes.Equal(stateBefore, stateAfter) {
					t.Fatal("guard changed provider state")
				}
				if ownerPath != "" {
					after, err := os.ReadFile(ownerPath)
					if err != nil || !bytes.Equal(after, ownerBytes) {
						t.Fatal("guard changed auxiliary owner", err)
					}
				}
			})
		}
	}
}

func TestLifecycleOperationManagedArchiveMove(t *testing.T) {
	s := newTestServer(t)
	const slug = "2026-12-29-example"
	work := filepath.Join(s.config.Workspace, "work", slug)
	archive := filepath.Join(s.config.Workspace, "archive", slug)
	id, incarnation := planDigest("operation"), planDigest("session")
	write := func(dir, identity, operation string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		state := "active"
		manifest := "schema: 8\nslug: " + slug + "\nbackend:\n  kind: snajpagent\n  contract: 1\n  session_incarnation: " + identity +
			"\ncreation:\n  state: ready\n  initial_goal_sent: true\n  goal_sha256: " + planDigest("goal") + "\nrepositories: []\nartifacts: []\n"
		if operation != "" {
			state = "archived"
			manifest += "archive_operation_id: " + operation + "\nfinalized_at: '2026-12-29T10:52:45Z'\n"
		}
		writeWebTrackingFiles(t, dir, state)
		if err := os.WriteFile(filepath.Join(dir, "portal.yml"), []byte(manifest), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(work, incarnation, "")
	source, err := s.findLifecycleTracking(slug, "archive")
	if err != nil {
		t.Fatal(err)
	}
	target, err := lifecycleTargetIdentityAt(source, "work")
	if err != nil {
		t.Fatal(err)
	}
	op := lifecycleOperation{Slug: slug, Kind: "archive", State: "failed", Options: lifecycleOperationOptions{
		Mode: "archived", JournalID: id, JournalEvidence: planDigest("journal"), JournalTargetID: target, JournalTargetLocation: "work"}}
	check := func(want bool) {
		t.Helper()
		if got, err := s.lifecycleOperationSucceeded(slug, op); err != nil || got != want {
			t.Fatalf("completion = %v, %v, want %v", got, err, want)
		}
	}
	check(false)
	if err := os.MkdirAll(filepath.Dir(archive), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(work, archive); err != nil {
		t.Fatal(err)
	}
	write(archive, incarnation, planDigest("different journal"))
	check(false)
	write(archive, planDigest("different session"), id)
	check(false)
	write(archive, incarnation, id)
	check(true)
	if err := os.Rename(archive, archive+".old"); err != nil {
		t.Fatal(err)
	}
	write(archive, incarnation, id)
	check(false)
}
