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
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func snajpagentTrackingFixture(t *testing.T, sensitive bool) (*Server, snajpagentCreationReceipt, snajpagentNewRuntime, *snajpagentCompositionPeer) {
	t.Helper()
	s, prepared, receipt, _ := snajpagentCompositionFixture(t)
	receipt.Request.Sensitive = sensitive
	prepared.Preparation.Snapshot.Input.Sensitive = sensitive
	const text = "tracked initial input"
	receipt.Request.InitialInput.Text = text
	receipt.Request.InitialInput.AttachmentIDs = []string{}
	receipt.Request.InitialInput.WireSHA256 = planDigest(text)
	receipt.Request.InitialInput.PayloadDigest = receipt.Request.InitialInput.digest()
	prepared.Wire = text
	prepared.Preparation.Snapshot.Goal = text
	prepared.Preparation.Snapshot.Input.RawPrompt = text
	prepared.Preparation.Snapshot.Input.Attachments = []string{}
	prepared.Preparation.Snapshot.Input.UploadScope = ""
	prepared.Preparation.InputDigest = versionedPreparationDigest(prepared.Preparation.Snapshot.Input, prepared.Preparation.InputVersion)
	prepared.Preparation.SnapshotDigest = preparationDigest(prepared.Preparation.Snapshot)
	receipt.Request.PreparationDigest = prepared.Preparation.SnapshotDigest
	provider := providerconfig.Config{
		GatewayBaseURL: "http://127.0.0.1:41234/v1",
		GatewayKeyFile: filepath.Join(t.TempDir(), "fixture-key"),
		Primary: providerconfig.Selection{
			Profile: receipt.Request.Profile,
			Model:   providerconfig.Model{ID: receipt.Request.Model, Effort: receipt.Request.Effort},
		},
	}
	config, err := providerconfig.Prepare(provider)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(config.INI))
	child := filepath.Join(s.config.PackageRoot, "libexec", "workspace-portal", "dev-session")
	if err := os.MkdirAll(filepath.Dir(child), 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("../../../libexec/dev-session")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SNAJPAGENT_TRACKING_TEST_RUBY", source)
	if err := os.WriteFile(child, []byte("#!/bin/sh\nexec ruby \"$SNAJPAGENT_TRACKING_TEST_RUBY\" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if sensitive {
		runWebGit(t, "-C", receipt.Workspace, "init", "-q")
	}
	_, fresh, err := s.acceptSnajpagentCreationWithProvision(t.Context(), prepared, receipt)
	if err != nil || fresh == nil {
		t.Fatal(err)
	}
	peer := newSnajpagentCompositionPeer()
	runtime := snajpagentNewRuntime{
		AppStorePath: s.config.PackageRoot, HostStateRoot: filepath.Join(t.TempDir(), "runtime"),
		Provider: provider, host: peer, provision: fresh,
		Render: func(context.Context, snajpagentCreationReceipt) (string, error) { return prepared.Wire, nil },
		PackageRoot: func(_ context.Context, root, app string, register bool) error {
			if !register {
				t.Fatal("fresh tracking fixture expected one registration")
			}
			if err := os.Symlink(app, root); err != nil {
				return err
			}
			return errors.New("paused before host issuance")
		},
	}
	return s, receipt, runtime, peer
}

func TestSnajpagentTrackingPublishesAfterOriginalInputAndReadyReplay(t *testing.T) {
	s, receipt, runtime, peer := snajpagentTrackingFixture(t, true)
	ctx := t.Context()
	progress, err := s.runTrackedSnajpagentNew(ctx, receipt, runtime)
	if !errors.Is(err, sessionlaunch.ErrHeld) || peer.started != 0 || !strings.Contains(err.Error(), "paused before host issuance") {
		t.Fatalf("prepare did not reach the pre-host checkpoint: %+v, %v", progress, err)
	}
	root := filepath.Join(receipt.Workspace, "work", receipt.Request.Slug)
	tracking, err := session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
	if err != nil || tracking.Creation.State != "creating" || !tracking.Sensitive || tracking.Creation.InitialGoalSent || tracking.Creation.GoalSHA256 != planDigest(receipt.Request.InitialInput.Text) {
		t.Fatalf("prepare projection = %+v, %v", tracking, err)
	}
	for _, name := range []string{"portal.yml", "plan.md", "state.md"} {
		runWebGit(t, "-C", receipt.Workspace, "check-ignore", "--quiet", filepath.Join(root, name))
	}
	if err := os.WriteFile(filepath.Join(root, "fixture.txt"), []byte("retained artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "portal.yml")
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest = bytes.Replace(manifest, []byte("artifacts: []"), []byte("artifacts:\n- label: Fixture\n  path: fixture.txt"), 1)
	manifest = bytes.Replace(manifest, []byte("repositories: []"), []byte("repositories:\n- name: fixture\n  project: fixture"), 1)
	if err := os.WriteFile(manifestPath, manifest, 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := os.ReadFile(filepath.Join(root, "plan.md"))
	if err != nil {
		t.Fatal(err)
	}

	runtime.PackageRoot = func(_ context.Context, _, _ string, register bool) error {
		if register {
			t.Fatal("adopted tracking attempted another registration")
		}
		return nil
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	progress, err = s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
	if err != nil || progress.Phase != sessionlaunch.LeadProved {
		t.Fatalf("synthetic original lead = %+v, %v", progress, err)
	}
	// A paused binding must not authorize the ready writer even with the
	// parent's exact files and locks.
	_, err = s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, peer, peer, func(ctx context.Context, _ *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
		return progress, s.writeSnajpagentTracking(ctx, receipt, "ready", locks)
	})
	if !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("ready without committed input = %v", err)
	}

	wire, err := runtime.Render(ctx, receipt)
	if err != nil {
		t.Fatal(err)
	}
	id := receipt.Request.InitialInput.OperationID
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
		return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": wire},
			initialInputFrame{"type": "result", "id": id, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0})
	})
	if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, wire, initialInputFixtureEndpoint(t, receipt, peer, socket)); err != nil {
		t.Fatal(err)
	}
	awaitInitialInputPeer(t, done)

	foreign := bytes.Replace(manifest, []byte(planDigest(receipt.Request.InitialInput.Text)), []byte(planDigest("other owner")), 1)
	if err := os.WriteFile(manifestPath, foreign, 0600); err != nil {
		t.Fatal(err)
	}
	runtime.verifyOwner = func(context.Context, string, string, ownerlaunch.Owner) error {
		t.Fatal("foreign tracking reached an owner lookup")
		return sessionlaunch.ErrHeld
	}
	progress, err = s.runTrackedSnajpagentNew(ctx, receipt, runtime)
	if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Binding.Revision != 2 {
		t.Fatalf("changed tracking advanced input proof: %+v, %v", progress, err)
	}
	if err := os.WriteFile(manifestPath, manifest, 0600); err != nil {
		t.Fatal(err)
	}

	socket, done = startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": id},
			initialInputFrame{"type": "result", "id": id, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0}); err != nil {
			return err
		}
		return w.closed()
	})
	if progress, err := s.reconcileSnajpagentInitialInput(ctx, receipt, spec, peer, peer, initialInputFixtureEndpoint(t, receipt, peer, socket)); err != nil || progress.Phase != sessionlaunch.Ready {
		t.Fatalf("original proof = %+v, %v", progress, err)
	}
	awaitInitialInputPeer(t, done)
	// Model an interruption after the binding CAS. A fresh portal finishes
	// only the tracking publication, without a renderer or socket operation.
	config := s.config
	s.Close()
	s, err = New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	runtime.Render = nil
	runtime.PackageRoot = nil
	runtime.verifyOwner = func(context.Context, string, string, ownerlaunch.Owner) error {
		t.Fatal("proved input depended on a live owner")
		return sessionlaunch.ErrHeld
	}
	for range 2 {
		progress, err := s.runTrackedSnajpagentNew(ctx, receipt, runtime)
		if err != nil || progress.Phase != sessionlaunch.Ready || progress.Input.Sequence != 25 || peer.started != 1 || peer.workersStarted != 1 {
			t.Fatalf("cold tracking publication = %+v, %v", progress, err)
		}
	}
	tracking, err = session.FindSnajpagentTracking(receipt.Workspace, receipt.Request.Slug)
	if err != nil || tracking.Creation.State != "ready" || !tracking.Creation.InitialGoalSent || len(tracking.Artifacts) != 1 ||
		tracking.Artifacts[0].Path != "fixture.txt" || len(tracking.Repositories) != 1 || tracking.Repositories[0].Project != "fixture" || !tracking.Sensitive {
		t.Fatalf("ready manifest = %+v, %v", tracking, err)
	}
	after, err := os.ReadFile(filepath.Join(root, "plan.md"))
	if err != nil || !bytes.Equal(plan, after) {
		t.Fatalf("plan changed during ready publication: %v", err)
	}
	if _, err := session.Find(receipt.Workspace, receipt.Request.Slug); err == nil {
		t.Fatal("ordinary reader accepted schema 8")
	}
}

func TestSnajpagentTrackingRejectsUnprovedScope(t *testing.T) {
	for _, reason := range []string{"foreign", "bare-marker", "unheld-runtime", "wrong-runtime"} {
		t.Run(reason, func(t *testing.T) {
			s, receipt, runtime, peer := snajpagentTrackingFixture(t, reason == "bare-marker")
			ctx := t.Context()
			root := filepath.Join(receipt.Workspace, "work", receipt.Request.Slug)
			if reason == "foreign" {
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if reason == "bare-marker" {
				workspace := filepath.Base(receipt.Workspace) + "-" + planDigest(receipt.Workspace)[:16]
				path := filepath.Join(s.config.UserStateRoot, "sensitive-sessions", workspace, receipt.Request.Slug+".json")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				data := fmt.Sprintf(`{"schema":1,"workspace":%q,"slug":%q,"archived":false}`, receipt.Workspace, receipt.Request.Slug)
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if reason == "foreign" || reason == "bare-marker" {
				if _, err := s.runTrackedSnajpagentNew(ctx, receipt, runtime); !errors.Is(err, sessionlaunch.ErrHeld) {
					t.Fatalf("unattributed tracking = %v", err)
				}
			} else {
				spec := newSnajpagentLaunchSpec(receipt, runtime)
				_, err := s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, peer, peer, func(ctx context.Context, _ *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
					creation, err := locks.creation.DuplicateForChild()
					if err != nil {
						return sessionlaunch.Progress{}, err
					}
					defer creation.Close()
					path := filepath.Join(s.config.AuthorityDir, receipt.Request.Slug+".lock")
					if reason == "wrong-runtime" {
						path += ".wrong"
					}
					unheld, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
					if err != nil {
						return sessionlaunch.Progress{}, err
					}
					defer unheld.Close()
					child := filepath.Join(s.config.PackageRoot, "libexec", "workspace-portal", "dev-session")
					command := exec.CommandContext(ctx, child, "--workspace", receipt.Workspace, "--authority-dir", s.config.AuthorityDir,
						"--transition-lock", s.config.TransitionLock, "--host-profile", s.config.HostProfile,
						"--expected-host-generation", s.config.PackageRoot, "--", "_snajpagent-new-tracking", receipt.Request.Slug, "prepare")
					command.Env = append(os.Environ(), "DEV_WORKSPACES_STATE="+s.config.UserStateRoot, "DEV_WORKSPACE_NAME="+receipt.WorkspaceName)
					command.ExtraFiles = []*os.File{locks.transition, creation, unheld}
					profile := s.hostProfile
					data, err := json.Marshal(map[string]any{"profile": []any{profile.device, profile.inode, profile.ctimeSec, profile.ctimeNSec, profile.mtimeSec, profile.mtimeNSec, profile.target},
						"receipt_sha256": locks.receiptSHA256})
					if err != nil {
						return sessionlaunch.Progress{}, err
					}
					command.Stdin = bytes.NewReader(data)
					output, err := command.CombinedOutput()
					if err == nil || !bytes.Contains(output, []byte("exact inherited exclusive locks")) {
						t.Fatalf("descriptor rejection = %q, %v", output, err)
					}
					return sessionlaunch.Progress{}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat(filepath.Join(root, "portal.yml")); !errors.Is(err, os.ErrNotExist) || peer.started != 0 {
				t.Fatalf("held attempt wrote manifest or started host: %v", err)
			}
		})
	}
}
