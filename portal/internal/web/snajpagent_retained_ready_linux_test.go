package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func TestSnajpagentRetainedReadyLeadJoinsOriginalEvidence(t *testing.T) {
	s, receipt, runtime, peer := snajpagentTrackingFixture(t, true)
	ctx := t.Context()
	scope := SnajpagentReceiptScope{
		WorkspaceName: receipt.WorkspaceName, Workspace: receipt.Workspace,
		UserStateRoot: s.config.UserStateRoot, Slug: receipt.Request.Slug,
	}
	receiptPath := s.creationPath(scope.Slug)
	receiptBytes, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	admission := SnajpagentReceiptAdmission{DeletionHistorySHA256: receipt.DeletionHistorySHA256,
		ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: planDigest(string(receiptBytes))}
	permit := func(_ context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope {
			t.Fatalf("admission scope = %+v", selected)
		}
		return admission, nil
	}
	read := func(binding session.BackendBinding, admit SnajpagentReceiptAdmit) (sessionlaunch.LeadCustody, error) {
		t.Helper()
		_, release, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		lock, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		return OpenSnajpagentReadyLead(ctx, scope, binding, admit)
	}
	requireHeld := func(t *testing.T, binding session.BackendBinding, admit SnajpagentReceiptAdmit) {
		t.Helper()
		custody, err := read(binding, admit)
		if !reflect.DeepEqual(custody, sessionlaunch.LeadCustody{}) || !errors.Is(err, sessionlaunch.ErrHeld) ||
			strings.Contains(err.Error(), retainedReceiptCanary) {
			t.Fatalf("ready hold = %+v, %v", custody, err)
		}
	}
	requireHeld(t, session.BackendBinding{}, permit)
	if _, err := s.runTrackedSnajpagentNew(ctx, receipt, runtime); !errors.Is(err, sessionlaunch.ErrHeld) || peer.started != 0 {
		t.Fatalf("prepare = %v, host starts = %d", err, peer.started)
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	creating, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
	if err != nil || creating.Binding.Revision != 2 {
		t.Fatalf("creating = %+v, %v", creating, err)
	}
	requireHeld(t, creating.Binding, permit)

	wire, err := runtime.Render(ctx, receipt)
	if err != nil {
		t.Fatal(err)
	}
	operation := receipt.Request.InitialInput.OperationID
	committed := initialInputFrame{"type": "result", "id": operation, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0}
	socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
			return err
		}
		return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": operation, "text": wire}, committed)
	})
	if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, wire, initialInputFixtureEndpoint(t, receipt, peer, socket)); err != nil {
		t.Fatal(err)
	}
	awaitInitialInputPeer(t, done)
	requireHeld(t, creating.Binding, permit)

	socket, done = startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": operation}, committed); err != nil {
			return err
		}
		return w.closed()
	})
	ready, err := s.reconcileSnajpagentInitialInput(ctx, receipt, spec, peer, peer, initialInputFixtureEndpoint(t, receipt, peer, socket))
	if err != nil || ready.Phase != sessionlaunch.Ready || ready.Binding.Revision != 3 {
		t.Fatalf("native proof = %+v, %v", ready, err)
	}
	awaitInitialInputPeer(t, done)
	requireHeld(t, ready.Binding, permit) // The binding CAS alone cannot publish tracking.

	// Reopen the same tracking through the real cold ready publisher first.
	config := s.config
	s.Close()
	s, err = New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	runtime.Render, runtime.PackageRoot = nil, nil
	runtime.verifyOwner = nil
	if _, err := s.runTrackedSnajpagentNew(ctx, receipt, runtime); err != nil {
		t.Fatal(err)
	}
	s.Close()
	manifestPath := filepath.Join(scope.Workspace, "work", scope.Slug, session.ManifestName)
	markerPath := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "sensitive-sessions", scope.Workspace), scope.Slug+".json")
	continuationPath := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "creation", scope.Slug+".json")
	issuancePath := s.snajpagentInitialInputPath(receipt)
	roots := []string{scope.UserStateRoot, filepath.Join(scope.Workspace, "work"), s.config.AuthorityDir,
		filepath.Join(scope.Workspace, ".git", "info", "exclude")}
	before := snapshotRetainedReadyFiles(t, roots)
	admissions := 0
	custody, err := read(ready.Binding, func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		admissions++
		return permit(ctx, selected)
	})
	if err != nil || custody.Phase != sessionlaunch.InputProved || !reflect.DeepEqual(custody.Binding, ready.Binding) ||
		custody.Spec != spec || custody.Owner != peer.owner || custody.Input != ready.Input || admissions != 3 {
		t.Fatalf("original custody = %+v, admissions = %d, error = %v", custody, admissions, err)
	}
	projected, err := json.Marshal(custody)
	if err != nil || (wire != "" && bytes.Contains(projected, []byte(wire))) ||
		bytes.Contains(projected, []byte(receipt.Request.InitialInput.BrowserID)) {
		t.Fatalf("ready custody disclosed the private request: %v", err)
	}
	if after := snapshotRetainedReadyFiles(t, roots); !reflect.DeepEqual(after, before) {
		t.Fatal("successful read modified fixture state")
	}

	requireNoRetainedReadyOpens(t, []string{receiptPath, manifestPath, markerPath, continuationPath, issuancePath}, func() {
		requireHeld(t, ready.Binding, nil)
	})
	for _, step := range []int{1, 2, 3} {
		admissions = 0
		requireHeld(t, ready.Binding, func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
			admissions++
			if admissions == step {
				return SnajpagentReceiptAdmission{}, errors.New(retainedReceiptCanary)
			}
			return permit(ctx, selected)
		})
		if admissions != step {
			t.Fatalf("read progressed beyond revoked admission at step %d", step)
		}
	}
	requireHeld(t, ready.Binding, func(context.Context, SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		changed := admission
		changed.DeletionHistorySHA256 = planDigest("foreign deletion history")
		return changed, nil
	})
	foreign := ready.Binding
	foreign.Conversations = append([]session.BackendConversation(nil), foreign.Conversations...)
	foreign.Conversations[0].NativeID = strings.Repeat("a", 32)
	requireHeld(t, foreign, permit)
	if after := snapshotRetainedReadyFiles(t, roots); !reflect.DeepEqual(after, before) {
		t.Fatal("admission or binding refusal modified fixture state")
	}

	for _, variant := range []struct {
		name, path, old, updated string
		remove                   bool
	}{
		{name: "missing issuance", path: issuancePath, remove: true},
		{name: "foreign browser input", path: issuancePath, old: receipt.Request.InitialInput.BrowserID, updated: "99999999-9999-4999-8999-999999999999"},
		{name: "foreign native input", path: issuancePath, old: operation, updated: strings.Repeat("b", 32)},
		{name: "foreign native generation", path: issuancePath, old: peer.owner.InstanceID, updated: strings.Repeat("a", 32)},
		{name: "wrong wire digest", path: issuancePath, old: receipt.Request.InitialInput.WireSHA256, updated: planDigest(retainedReceiptCanary)},
		{name: "wrong committed event", path: continuationPath, old: "input_received", updated: "steering_added"},
		{name: "foreign worker name", path: continuationPath, old: `"name":"` + scope.Slug + `"`, updated: `"name":"foreign"`},
		{name: "wrong goal", path: manifestPath, old: "goal_sha256: " + planDigest(receipt.Request.InitialInput.Text), updated: "goal_sha256: " + planDigest(retainedReceiptCanary)},
		{name: "legacy Pi tracking", path: manifestPath, old: "schema: 8", updated: "schema: 4"},
		{name: "missing privacy marker", path: markerPath, remove: true},
		{name: "archived privacy marker", path: markerPath, old: `"archived":false`, updated: `"archived":true`},
		{name: "changed original bytes", path: receiptPath, old: "{", updated: "{ "},
	} {
		t.Run(variant.name, func(t *testing.T) {
			original := before[variant.path]
			t.Cleanup(func() {
				if err := os.WriteFile(variant.path, []byte(original.data), original.mode.Perm()); err != nil {
					t.Error(err)
				}
			})
			if variant.remove {
				if err := os.Remove(variant.path); err != nil {
					t.Fatal(err)
				}
			} else {
				edited := strings.ReplaceAll(original.data, variant.old, variant.updated)
				if edited == original.data {
					t.Fatal("fixture did not exercise the requested mismatch")
				}
				if variant.name == "legacy Pi tracking" {
					edited = strings.Replace(edited, "kind: snajpagent", "kind: pi", 1)
				}
				if err := os.WriteFile(variant.path, []byte(edited), original.mode.Perm()); err != nil {
					t.Fatal(err)
				}
			}
			if variant.name == "legacy Pi tracking" {
				if _, err := session.Find(scope.Workspace, scope.Slug); err != nil {
					t.Fatalf("ordinary Pi tracking fixture was invalid: %v", err)
				}
			}
			beforeRead := snapshotRetainedReadyFiles(t, roots)
			requireHeld(t, ready.Binding, permit)
			if variant.name == "missing issuance" {
				if facts, err := ReadSnajpagentReceipt(ctx, scope, permit); err != nil || facts.Creation.ReceiptID != receipt.ReceiptID {
					t.Fatalf("missing issuance hid original receipt: %+v, %v", facts, err)
				}
			}
			if after := snapshotRetainedReadyFiles(t, roots); !reflect.DeepEqual(after, beforeRead) {
				t.Fatal("held read modified fixture state")
			}
		})
	}
	// The package currently exposes no installation grant. Exercise the
	// retained read with the committed shape the managed launcher will write.
	t.Run("managed commitment custody", func(t *testing.T) {
		original := before[continuationPath]
		t.Cleanup(func() {
			if err := os.WriteFile(continuationPath, []byte(original.data), original.mode.Perm()); err != nil {
				t.Error(err)
			}
		})
		encode := func(value any) []byte {
			t.Helper()
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			return encoded
		}
		stageDir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "requests")
		if err := os.MkdirAll(stageDir, 0o700); err != nil {
			t.Fatal(err)
		}
		// Isolate each test stage because the actual stager refuses overwrites.
		stage := func(request supervisor.WorkerRequest) supervisor.WorkerRequestRef {
			t.Helper()
			path := filepath.Join(stageDir, request.ID+".json")
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			ref, err := supervisor.StageWorker(custody.Spec.InstanceDirectory, custody.Supervisor, request)
			if err != nil {
				t.Fatal(err)
			}
			return ref
		}
		initial := receipt.Request.InitialInput
		exact := custody.Spec.Worker
		exact.ManagedNewV1 = planDigest(initial.OperationID + initial.WireSHA256)
		exactRef := stage(exact)
		readHistory := func(t *testing.T) (sessionlaunch.LeadCustody, error) {
			t.Helper()
			transition, release, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			lock, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			store := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
			return s.openSnajpagentHistoryLead(ctx, transition, store, ready.Binding)
		}
		for _, mode := range []string{"exact", "dropped-mode", "changed-commitment", "recomputed-commitment", "changed-stage", "changed-host"} {
			t.Run(mode, func(t *testing.T) {
				worker, ref, host := exact, exactRef, custody.Supervisor
				switch mode {
				case "dropped-mode":
					worker.ManagedNewV1 = ""
				case "changed-commitment", "recomputed-commitment":
					worker.ManagedNewV1 = planDigest(initial.OperationID + planDigest("another wire"))
					if mode == "recomputed-commitment" {
						ref = stage(worker)
					}
				case "changed-stage":
					ref.Digest = strings.Repeat("f", 64)
				case "changed-host":
					host.PIDStart = "12346"
				}
				raw := bytes.Replace([]byte(original.data), encode(custody.Spec.Worker), encode(worker), 1)
				raw = bytes.Replace(raw, encode(custody.Worker), encode(ref), 1)
				raw = bytes.Replace(raw, encode(custody.Supervisor), encode(host), 1)
				if err := os.WriteFile(continuationPath, raw, original.mode.Perm()); err != nil {
					t.Fatal(err)
				}
				beforeRead := snapshotRetainedReadyFiles(t, roots)
				fromHistory, historyErr := readHistory(t)
				if mode == "exact" {
					got, err := read(ready.Binding, permit)
					if err != nil || got.Spec.Worker != exact || got.Worker != exactRef || got.Owner != custody.Owner || got.Input != custody.Input {
						t.Fatalf("managed ready read = %+v, %v", got, err)
					}
					if historyErr != nil || !reflect.DeepEqual(fromHistory, got) {
						t.Fatalf("managed history custody = %+v, %v", fromHistory, historyErr)
					}
				} else {
					requireHeld(t, ready.Binding, permit)
					wantErr := sessionlaunch.ErrConflict
					if mode == "recomputed-commitment" {
						wantErr = sessionlaunch.ErrHeld
					}
					if !errors.Is(historyErr, wantErr) || !reflect.DeepEqual(fromHistory, sessionlaunch.LeadCustody{}) {
						t.Fatalf("managed history custody accepted changed evidence: %v", historyErr)
					}
				}
				if got := snapshotRetainedReadyFiles(t, roots); !reflect.DeepEqual(got, beforeRead) {
					t.Fatal("managed custody read wrote private state")
				}
			})
		}
	})
	if peer.prepared != 1 || peer.started != 1 || peer.workersStarted != 1 {
		t.Fatalf("retained reads advanced host or worker: %d / %d / %d", peer.prepared, peer.started, peer.workersStarted)
	}
}

func requireNoRetainedReadyOpens(t *testing.T, paths []string, read func()) {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	for _, path := range paths {
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if n, err := unix.Read(fd, make([]byte, 4096)); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("denied admission opened private evidence: %d, %v", n, err)
	}
}

type retainedReadyFile struct {
	mode    fs.FileMode
	modTime time.Time
	data    string
}

func snapshotRetainedReadyFiles(t *testing.T, roots []string) map[string]retainedReadyFile {
	t.Helper()
	files := make(map[string]retainedReadyFile)
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			var data []byte
			if info.Mode().IsRegular() {
				data, err = os.ReadFile(path)
			}
			files[path] = retainedReadyFile{mode: info.Mode(), modTime: info.ModTime(), data: string(data)}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func TestSnajpagentRetainedReadyTrackingRefusesFIFO(t *testing.T) {
	s, receipt, runtime, _ := snajpagentTrackingFixture(t, false)
	if _, err := s.runTrackedSnajpagentNew(t.Context(), receipt, runtime); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("prepare = %v", err)
	}
	root := filepath.Join(receipt.Workspace, "work", receipt.Request.Slug)
	for _, name := range []string{session.ManifestName, "state.md", "plan.md"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(root, name)
			if err := os.Rename(path, path+".regular"); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Rename(path+".regular", path); err != nil {
					t.Error(err)
				}
			})
			done := make(chan error, 1)
			go func() {
				_, err := session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "not a regular") {
					t.Fatalf("FIFO tracking = %v", err)
				}
			case <-time.After(2 * time.Second):
				// Unblock an accidentally blocking open without extending the deadline.
				fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
				if err == nil {
					defer unix.Close(fd)
					select {
					case <-done:
					case <-time.After(time.Second):
					}
				}
				t.Fatal("private tracking blocked on a FIFO")
			}
		})
	}
}
