package session

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestInspectRemovedPreparationRequiresOriginalOwner(t *testing.T) {
	for _, variant := range []string{"pending", "changed-target", "changed-epoch", "changed-manifest", "live-successor", "residual-journal", "completed",
		"neighboring-terminal", "neighboring-malformed", "neighboring-conflicting", "neighboring-prepared",
		"before-rename", "before-rename-marker-ahead", "before-rename-missing-journal", "before-rename-changed-inode",
		"before-rename-moved-phase", "before-rename-removed-claim", "before-rename-duplicate-tracking", "before-rename-malformed",
		"first-marker", "first-marker-empty", "first-marker-advanced", "first-marker-changed-target", "first-marker-conflicting",
		"first-marker-case-state", "first-marker-case-schema", "first-marker-case-targets", "first-marker-extra"} {
		t.Run(variant, func(t *testing.T) {
			workspace, stateRoot, slug := t.TempDir(), t.TempDir(), "example"
			neighboring := strings.HasPrefix(variant, "neighboring-")
			first := strings.HasPrefix(variant, "first-marker")
			live := first || strings.HasPrefix(variant, "before-rename")
			if neighboring {
				slug = "topic"
			}
			locks := filepath.Join(workspace, "worktrees", ".locks")
			root := userstate.WorkspaceDirectory(stateRoot, "removed", workspace)
			directory := filepath.Join(root, "20261212T154501.123456Z-"+slug+"-177")
			tracking := filepath.Join(directory, "work")
			if live {
				tracking = filepath.Join(workspace, "work", slug)
			}
			for _, path := range []string{locks, directory, tracking} {
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			var stat syscall.Stat_t
			if err := syscall.Stat(tracking, &stat); err != nil {
				t.Fatal(err)
			}
			original := RemovedPreparationIdentity{ThreadID: "origin-root", GoalSHA256: strings.Repeat("d", 64),
				TrackingDevice: stat.Dev, TrackingInode: stat.Ino, Epoch: fmt.Sprintf("%x", sha256.Sum256(nil))}
			if live {
				original.LiveTracking = "work"
			}
			manifest := "schema: 6\nslug: " + slug + "\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: origin-root\n  socket_path: /run/registered/app-server.sock\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\ncreation:\n  state: ready\n  initial_goal_sent: true\n  goal_sha256: " + original.GoalSHA256 + "\n"
			if variant == "changed-manifest" {
				manifest = strings.Replace(manifest, "origin-root", "different-root", 1)
			}
			if err := os.WriteFile(filepath.Join(tracking, ManifestName), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			targets := &CodexTargets{Incarnation: strings.Repeat("b", 64), Revision: 5, ThreadID: "current-root", Members: []CodexTargetMember{}}
			if first {
				original.CheckPreparedTargets = func(candidate *CodexTargets) error {
					if !SameCodexTargets(candidate, targets) {
						return errors.New("test capture changed")
					}
					return nil
				}
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			marker := map[string]any{"schema": 1, "slug": slug, "workspace": workspace, "operation_id": strings.Repeat("c", 64),
				"state": "prepared", "phase": "tracking_committed", "tracking": "work", "recovery": directory,
				"created_at": now, "force": true, "codex_targets": targets}
			if live {
				marker["phase"] = "runtime_retired"
				if variant == "before-rename-marker-ahead" {
					marker["phase"] = "worktrees_removed"
				}
			}
			if first {
				marker["phase"] = "prepared"
			}
			if variant != "completed" && !neighboring && !first && variant != "before-rename-missing-journal" {
				if variant == "changed-target" {
					marker["codex_targets"] = &CodexTargets{Incarnation: targets.Incarnation, Revision: 5, ThreadID: "different-current-root", Members: []CodexTargetMember{}}
				}
				data, _ := json.Marshal(marker)
				if err := os.WriteFile(filepath.Join(locks, slug+".removal.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
				marker["codex_targets"] = targets
			}
			if variant == "completed" || variant == "residual-journal" || neighboring {
				marker["state"], marker["phase"], marker["removed_at"] = "removed", "removed", now
			}
			if variant == "changed-epoch" {
				original.Epoch = strings.Repeat("e", 64)
			}
			if variant == "live-successor" {
				if err := os.MkdirAll(filepath.Join(workspace, "work", slug), 0700); err != nil {
					t.Fatal(err)
				}
			}
			switch variant {
			case "before-rename-marker-ahead":
				marker["phase"] = "runtime_retired"
			case "before-rename-changed-inode":
				original.TrackingInode++
			case "before-rename-moved-phase":
				marker["phase"] = "tracking_preserved"
			case "before-rename-duplicate-tracking":
				if err := os.Mkdir(filepath.Join(directory, "work"), 0700); err != nil {
					t.Fatal(err)
				}
			case "before-rename-malformed":
				marker["force"] = "true"
			case "first-marker-advanced":
				marker["phase"] = "validated"
			case "first-marker-changed-target":
				changed := targets.Clone()
				changed.Revision++
				marker["codex_targets"] = changed
			case "first-marker-case-state":
				marker["State"] = marker["state"]
				delete(marker, "state")
			case "first-marker-case-schema":
				marker["Schema"] = marker["schema"]
				delete(marker, "schema")
			case "first-marker-case-targets":
				marker["Codex_Targets"] = marker["codex_targets"]
				delete(marker, "codex_targets")
			case "first-marker-extra":
				marker["worktrees_sealed"] = true
			}
			data, _ := json.Marshal(marker)
			if variant != "first-marker-empty" {
				if err := os.WriteFile(filepath.Join(directory, "recovery.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if variant == "first-marker-conflicting" {
				other := filepath.Join(root, "20261212T154501.123457Z-"+slug+"-178")
				if err := os.Mkdir(other, 0700); err != nil {
					t.Fatal(err)
				}
				marker["recovery"], marker["operation_id"] = other, strings.Repeat("e", 64)
				data, _ := json.Marshal(marker)
				if err := os.WriteFile(filepath.Join(other, "recovery.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if neighboring {
				neighbor := filepath.Join(root, "20261212T154501.123457Z-topic-extra-178")
				if err := os.MkdirAll(filepath.Join(neighbor, "work"), 0700); err != nil {
					t.Fatal(err)
				}
				marker["slug"], marker["operation_id"], marker["recovery"] = "topic-extra", strings.Repeat("d", 64), neighbor
				if variant == "neighboring-malformed" {
					delete(marker, "removed_at")
				}
				if variant == "neighboring-conflicting" {
					marker["operation_id"] = strings.Repeat("c", 64)
				}
				if variant == "neighboring-prepared" {
					marker["state"], marker["phase"] = "prepared", "runtime_retired"
					delete(marker, "removed_at")
				}
				data, _ := json.Marshal(marker)
				if err := os.WriteFile(filepath.Join(neighbor, "recovery.json"), data, 0600); err != nil {
					t.Fatal(err)
				}
				if err := RequireNoPendingRemoval(workspace, slug, stateRoot); (err == nil) != (variant == "neighboring-terminal") {
					t.Fatalf("removal absence proof: %v", err)
				}
			}
			complete, err := InspectRemovedPreparation(t.Context(), workspace, slug, stateRoot, original, variant == "before-rename-removed-claim")
			wantComplete := variant == "completed" || variant == "neighboring-terminal"
			positive := variant == "pending" || variant == "residual-journal" || wantComplete || variant == "before-rename" || variant == "before-rename-marker-ahead" ||
				variant == "first-marker" || variant == "first-marker-empty"
			if (err == nil) != positive || complete != wantComplete {
				t.Fatalf("removal proof: complete=%t, err=%v", complete, err)
			}
		})
	}
}

func TestPendingRemovalPhasesRequireTheCorrespondingClaim(t *testing.T) {
	for _, example := range []struct {
		journal, marker string
		intact, removed bool
	}{
		{"runtime_retired", "runtime_retired", true, false},
		{"runtime_retired", "tracking_preserved", true, false},
		{"tracking_preserved", "runtime_retired", true, false},
		{"tracking_preserved", "tracking_preserved", true, false},
		{"tracking_preserved", "tracking_committed", true, false},
		{"tracking_committed", "tracking_committed", true, true},
		{"tracking_committed", "removed", true, true},
		{"runtime_retired", "tracking_committed", false, false},
		{"tracking_preserved", "removed", false, false},
		{"tracking_committed", "tracking_preserved", false, false},
		{"thread_retired", "runtime_retired", false, false},
	} {
		if got := pendingRemovalPhasesMatch(example.journal, example.marker, false); got != example.intact {
			t.Errorf("intact claim at %s/%s: %t", example.journal, example.marker, got)
		}
		if got := pendingRemovalPhasesMatch(example.journal, example.marker, true); got != example.removed {
			t.Errorf("removed claim at %s/%s: %t", example.journal, example.marker, got)
		}
	}
}

func TestCompletedRemovalForTargetUsesOneExactRetainedCandidate(t *testing.T) {
	for _, fault := range []string{"none", "unstarted-null", "legacy-absent", "wrong-root", "wrong-capture", "expected-absent", "capture-absent", "capture-null", "capture-malformed", "mixed-pi", "phase", "time", "operation", "manifest-missing", "manifest-root", "duplicate", "split-candidates", "unrelated-incomplete"} {
		t.Run(fault, func(t *testing.T) {
			workspace, stateRoot, slug := t.TempDir(), t.TempDir(), "example"
			operation := strings.Repeat("a", 64)
			notBefore := time.Now().UTC()
			root := userstate.WorkspaceDirectory(stateRoot, "removed", workspace)
			directory := filepath.Join(root, "one-example-candidate")
			if err := os.MkdirAll(filepath.Join(directory, "work"), 0700); err != nil {
				t.Fatal(err)
			}
			original, native := "origin-member", "current-member"
			targets := &CodexTargets{Incarnation: strings.Repeat("b", 64), Revision: ^uint64(0), ThreadID: "current-root",
				Members: []CodexTargetMember{{Member: "implementer0", OriginalThreadID: &original, ThreadID: &native}}}
			expected, originalRoot := targets.Clone(), "origin-root"
			marker := map[string]any{"schema": 1, "slug": slug, "workspace": workspace, "operation_id": operation, "state": "removed", "phase": "removed",
				"tracking": "work", "recovery": directory, "removed_at": notBefore.Add(time.Second).Format(time.RFC3339Nano), "codex_targets": targets}
			manifest := "schema: 6\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: origin-root\n  socket_path: /run/registered/app-server.sock\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\ncreation:\n  state: ready\n  initial_goal_sent: true\n"
			switch fault {
			case "unstarted-null":
				targets.Members[0].OriginalThreadID, targets.Members[0].ThreadID = nil, nil
				expected = targets.Clone()
			case "legacy-absent":
				delete(marker, "codex_targets")
				expected = nil
			case "wrong-root":
				originalRoot = "other-root"
			case "wrong-capture":
				expected.Revision--
			case "expected-absent":
				expected = nil
			case "capture-absent":
				delete(marker, "codex_targets")
			case "capture-null":
				marker["codex_targets"] = nil
			case "capture-malformed":
				marker["codex_targets"] = map[string]any{"revision": 1}
			case "mixed-pi":
				marker["pi"] = map[string]any{}
			case "phase":
				marker["phase"] = "tracking_preserved"
			case "time":
				marker["removed_at"] = notBefore.Add(-time.Second).Format(time.RFC3339Nano)
			case "operation":
				marker["operation_id"] = strings.Repeat("c", 64)
			case "manifest-root":
				manifest = strings.Replace(manifest, "origin-root", "other-root", 1)
			}
			manifestPath := filepath.Join(directory, "work", ManifestName)
			if fault != "manifest-missing" && fault != "split-candidates" {
				if err := os.WriteFile(manifestPath, []byte(manifest), 0600); err != nil {
					t.Fatal(err)
				}
			}
			data, err := json.Marshal(marker)
			if err != nil {
				t.Fatal(err)
			}
			if fault == "duplicate" {
				data = []byte(strings.Replace(string(data), `"codex_targets":`, `"codex_targets":null,"codex_targets":`, 1))
			}
			path := filepath.Join(directory, "recovery.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if fault == "split-candidates" || fault == "unrelated-incomplete" {
				other := filepath.Join(root, "two-example-candidate")
				if err := os.MkdirAll(other, 0700); err != nil {
					t.Fatal(err)
				}
				marker["recovery"] = other
				if fault == "split-candidates" {
					delete(marker, "codex_targets")
					if err := os.Mkdir(filepath.Join(other, "work"), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(other, "work", ManifestName), []byte(manifest), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					marker["operation_id"], marker["codex_targets"] = strings.Repeat("c", 64), nil
				}
				otherData, _ := json.Marshal(marker)
				if err := os.WriteFile(filepath.Join(other, "recovery.json"), otherData, 0600); err != nil {
					t.Fatal(err)
				}
			}
			completed, err := CompletedRemovalForTarget(workspace, slug, stateRoot, operation, notBefore, originalRoot, expected)
			positive := fault == "none" || fault == "unstarted-null" || fault == "legacy-absent" || fault == "unrelated-incomplete"
			if positive && (err != nil || !completed) || !positive && completed {
				t.Fatal("retained target proof result", fault, completed, err)
			}
			if after, err := os.ReadFile(path); err != nil || string(data) != string(after) {
				t.Fatal("completion proof modified its candidate", err)
			}
			if positive {
				compatible, err := CompletedRemoval(workspace, slug, stateRoot, operation, notBefore)
				if err != nil || !compatible {
					t.Fatal("legacy completion API changed", compatible, err)
				}
				if fault != "unrelated-incomplete" {
					if err := RequireNoPendingRemoval(workspace, slug, stateRoot); err != nil {
						t.Fatal("valid completed candidate remained pending", err)
					}
				}
				if fault == "unstarted-null" {
					marker["state"], marker["phase"] = "prepared", "prepared"
					pending, _ := json.Marshal(marker)
					if err := os.WriteFile(path, pending, 0600); err != nil {
						t.Fatal(err)
					}
					if err := RequireNoPendingRemoval(workspace, slug, stateRoot); err == nil || !strings.Contains(err.Error(), "accepted removal reserves") {
						t.Fatal("null pending owner was not decoded and refused precisely", err)
					}
					if after, err := os.ReadFile(path); err != nil || string(after) != string(pending) {
						t.Fatal("pending null owner was mutated", err)
					}
				}
			}
		})
	}
}

func TestCompletedRemovalConsumesDevSessionMarker(t *testing.T) {
	workspaceRoot := filepath.Clean(filepath.Join("..", "..", ".."))
	devSession := filepath.Join(workspaceRoot, "libexec", "dev-session")
	if _, err := os.Stat(devSession); err != nil {
		t.Fatalf("locate dev-session producer: %v", err)
	}

	workspace := filepath.Join(t.TempDir(), "workspace")
	stateHome := filepath.Join(t.TempDir(), "state")
	stateRoot := filepath.Join(stateHome, "previous-workspaces")
	if err := os.MkdirAll(filepath.Join(workspace, "work", "example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "worktrees", ".locks"), 0o700); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Now().UTC()
	operationID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	script := `
load ARGV.fetch(0)
workspace = ARGV.fetch(1)
state_home = ARGV.fetch(2)
slug = ARGV.fetch(3)
env = ENV.to_h.merge(
  'XDG_STATE_HOME' => state_home,
  'DEV_WORKSPACES_NAMESPACE' => 'previous-workspaces'
)
env['PATH'] = File.dirname(env.fetch('SHELL'))
runner = DevSession::Runner.new(workspace: workspace, env: env)
operation_id = ARGV.fetch(4)
removal = runner.send(:prepare_removal!, slug, force: false, operation_id: operation_id)
%w[
  validated thread_retiring thread_retired clusters_released
  worktrees_removed runtime_retired
].each { |phase| runner.send(:advance_removal!, slug, removal, phase) }
runner.send(:preserve_removed_state!, slug, removal, nil)
runner.send(:advance_removal!, slug, removal, 'tracking_preserved')
runner.send(:advance_removal!, slug, removal, 'tracking_committed')
runner.send(:finalize_removal!, slug, removal)
`
	command := exec.Command(
		"ruby", "-e", script, devSession, workspace, stateHome, "example", operationID,
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("produce terminal removal marker: %v\n%s", err, output)
	}

	completed, err := CompletedRemoval(workspace, "example", stateRoot, operationID, startedAt)
	if err != nil {
		t.Fatalf("consume terminal removal marker: %v", err)
	}
	if !completed {
		t.Fatal("Ruby-produced terminal removal marker was not recognized")
	}
	paths, err := filepath.Glob(filepath.Join(stateRoot, "removed", "*", "*", "recovery.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("recovery marker paths: %v, %v", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var marker map[string]any
	if err := json.Unmarshal(data, &marker); err != nil {
		t.Fatal(err)
	}
	expected := fmt.Sprintf("%x", sha256.Sum256([]byte(operationID)))
	for _, clock := range []string{"2000-01-01T00:00:00Z", "2099-01-01T00:00:00Z"} {
		marker["removed_at"] = clock
		encoded, _ := json.Marshal(marker)
		if err := os.WriteFile(paths[0], encoded, 0600); err != nil {
			t.Fatal(err)
		}
		history, err := CompletedRemovalHistory(workspace, "example", stateRoot)
		if err != nil || history != expected {
			t.Fatalf("history depends on clock: %q, %v", history, err)
		}
	}
	// Duplicate markers for one operation do not grow the identity set.
	for _, id := range []string{operationID, strings.Repeat("b", 64)} {
		directory := filepath.Join(filepath.Dir(filepath.Dir(paths[0])), id+"-example-copy")
		if err := os.MkdirAll(filepath.Join(directory, "work"), 0700); err != nil {
			t.Fatal(err)
		}
		marker["recovery"], marker["operation_id"] = directory, id
		encoded, _ := json.Marshal(marker)
		if err := os.WriteFile(filepath.Join(directory, "recovery.json"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
	}
	expected = fmt.Sprintf("%x", sha256.Sum256([]byte(operationID+"\n"+strings.Repeat("b", 64))))
	history, err := CompletedRemovalHistory(workspace, "example", stateRoot)
	if err != nil || history != expected {
		t.Fatalf("sorted operation history = %q, %v", history, err)
	}
	rubyHistory := `load ARGV.fetch(0); runner = DevSession::Runner.new(workspace: ARGV.fetch(1), env: ENV.to_h.merge('DEV_WORKSPACES_STATE' => ARGV.fetch(2))); print runner.send(:completed_removal_history, 'example')`
	if output, err := exec.Command("ruby", "-e", rubyHistory, devSession, workspace, stateRoot).CombinedOutput(); err != nil || string(output) != expected {
		t.Fatalf("Ruby and Go history differ: %q, %v", output, err)
	}
	mismatched, err := CompletedRemoval(
		workspace, "example", stateRoot,
		"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		startedAt,
	)
	if err != nil {
		t.Fatalf("check a mismatched removal identity: %v", err)
	}
	if mismatched {
		t.Fatal("terminal removal marker matched a different operation identity")
	}
	// A different old operation must not broaden the exact confirmation API's
	// tracking requirements, while the full history still fails closed.
	oldDirectory := filepath.Join(filepath.Dir(filepath.Dir(paths[0])), "000-example-old")
	if err := os.Mkdir(oldDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	marker["recovery"], marker["operation_id"] = oldDirectory, strings.Repeat("d", 64)
	encoded, _ := json.Marshal(marker)
	if err := os.WriteFile(filepath.Join(oldDirectory, "recovery.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	completed, err = CompletedRemoval(workspace, "example", stateRoot, operationID, startedAt)
	if err != nil || !completed {
		t.Fatalf("unrelated missing tracking prevented exact confirmation: %v, %v", completed, err)
	}
	if _, err := CompletedRemovalHistory(workspace, "example", stateRoot); err == nil {
		t.Fatal("history accepted completed removal without preserved tracking")
	}
}

func piLifecycleCaptureFixture(t *testing.T, workspace string) PiLifecycleCapture {
	t.Helper()
	b := backendBindingFixture()
	b.Workspace = workspace
	a := backendAuthorityFixture()
	a.Workspace = workspace
	p := PiLifecycleCapture{Kind: "pi", Contract: 1, Binding: b, Authority: a, Runtime: piruntime.RuntimeRef{Session: agentbackend.SessionRef{Workspace: workspace, Slug: b.Slug, Incarnation: b.SessionIncarnation}, InstanceID: "11111111-1111-4111-8111-111111111111", RequestID: "22222222-2222-4222-8222-222222222222", Digest: strings.Repeat("e", 64), Generation: a.Generation}, Members: []piruntime.LifecycleMember{}, Selectors: []PiLifecycleSelector{}}
	for _, name := range []string{"binding", "creation", "completion", "companion", "authority"} {
		p.Selectors = append(p.Selectors, PiLifecycleSelector{Name: name, Path: filepath.Join(workspace, name), SHA256: strings.Repeat("f", 64)})
	}
	settings := piruntime.EffectiveSettings{Provider: "provider", AccountRef: "account", Model: "model", Thinking: "high", PolicyRevision: strings.Repeat("f", 64), Revision: 1}
	for _, bound := range b.Conversations {
		ref := agentbackend.ConversationRef{Session: p.Ref(), Backend: agentbackend.Pi, Member: bound.Address, Incarnation: bound.Incarnation, NativeID: bound.NativeID}
		p.Members = append(p.Members, piruntime.LifecycleMember{Generation: p.Runtime.Generation, Slot: piruntime.LifecycleSlot{State: bound.State, Member: bound.Address, Incarnation: bound.Incarnation, CreationID: b.CreationReceiptID, NativeID: bound.NativeID, InitialSettings: settings}, Conversation: &ref, Settings: &settings, HistoryRef: strings.Repeat("1", 64)})
	}
	if err := p.Validate(workspace, b.Slug); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPiLifecycleMissingCompletionRequiresCreatingRootAndReceipt(t *testing.T) {
	for _, kind := range []string{"creating", "ready", "ready-root", "missing-receipt", "revive"} {
		t.Run(kind, func(t *testing.T) {
			p := piLifecycleCaptureFixture(t, t.TempDir())
			p.Binding.State = "creating"
			p.Authority.State = "starting"
			for index := range p.Binding.Conversations {
				p.Binding.Conversations[index].State = "creating"
				p.Binding.Conversations[index].NativeID = ""
				p.Members[index].Slot.State = "creating"
				p.Members[index].Slot.NativeID = ""
			}
			selectors := []PiLifecycleSelector{}
			for _, selector := range p.Selectors {
				if selector.Name != "completion" {
					selectors = append(selectors, selector)
				}
			}
			p.Selectors = append(selectors, PiLifecycleSelector{Name: "receipt", Path: filepath.Join(p.Binding.Workspace, "receipt"), SHA256: strings.Repeat("f", 64)})
			switch kind {
			case "ready":
				p.Binding.State = "ready"
			case "ready-root":
				p.Binding.Conversations[0].State = "ready"
				p.Binding.Conversations[0].NativeID = p.Members[0].Conversation.NativeID
				p.Members[0].Slot.State = "ready"
				p.Members[0].Slot.NativeID = p.Binding.Conversations[0].NativeID
			case "missing-receipt":
				p.Selectors = p.Selectors[:len(p.Selectors)-1]
			case "revive":
				p.Successor = &piruntime.StartRequest{}
			}
			_, err := DecodePiLifecycleCapture(backendJSON(t, p), p.Binding.Workspace, p.Binding.Slug)
			if (err == nil) != (kind == "creating") {
				t.Fatal(kind, err)
			}
		})
	}
}

func TestPiLifecycleRetainedScopesAndRemovalEpoch(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	p := piLifecycleCaptureFixture(t, workspace)
	operation := strings.Repeat("a", 64)
	journal := map[string]any{"schema": 5, "workspace": workspace, "slug": p.Binding.Slug, "operation_id": operation, "phase": "prepared", "retained_thread_id": nil, "pi": p}
	active := filepath.Join(workspace, "worktrees", ".locks", p.Binding.Slug+".archive.json")
	backendWrite(t, active, backendJSON(t, journal))
	captures, err := InspectRetainedPiLifecycles(context.Background(), root, workspace, nil)
	if err != nil || len(captures) != 1 {
		t.Fatal("active capture", captures, err)
	}
	p.Terminal = &piruntime.HostObservation{LaunchRequest: piruntime.LaunchRequest{InstanceID: p.Runtime.InstanceID, RequestID: p.Runtime.RequestID, Generation: p.Runtime.Generation}, Digest: p.Runtime.Digest, Phase: "terminal", Outcome: "stopped", DrainProof: map[string]any{"empty": true}}
	journal["pi"] = p
	journal["phase"] = "archived"
	archived := filepath.Join(userstate.WorkspaceDirectory(root, "archived-worktrees", workspace), p.Binding.Slug, operation, "lifecycle.json")
	backendWrite(t, archived, backendJSON(t, journal))
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	captures, err = InspectRetainedPiLifecycles(context.Background(), root, workspace, nil)
	if err != nil || len(captures) != 1 || captures[0].Terminal == nil {
		t.Fatal("archived capture", captures, err)
	}
	recovery := filepath.Join(userstate.WorkspaceDirectory(root, "removed", workspace), "20261122-"+p.Binding.Slug+"-123")
	if err := os.MkdirAll(filepath.Join(recovery, "work"), 0700); err != nil {
		t.Fatal(err)
	}
	marker := map[string]any{"schema": 2, "workspace": workspace, "slug": p.Binding.Slug, "operation_id": strings.Repeat("b", 64), "phase": "removed", "state": "removed", "tracking": "work", "recovery": recovery, "removed_at": "2026-11-22T09:00:00Z", "pi": p}
	path := filepath.Join(recovery, "recovery.json")
	backendWrite(t, path, backendJSON(t, marker))
	epoch, err := CompletedRemovalHistory(workspace, p.Binding.Slug, root)
	if err != nil || epoch == fmt.Sprintf("%x", sha256.Sum256(nil)) {
		t.Fatal("Pi deletion epoch missing", epoch, err)
	}
	current := p.Binding
	current.Conversations = append([]BackendConversation{}, p.Binding.Conversations...)
	current.SessionIncarnation = strings.Repeat("9", 64)
	for i := range current.Conversations {
		current.Conversations[i].NativeID = "new-" + current.Conversations[i].NativeID
	}
	selector := filepath.Join(root, "session-backends", fmt.Sprintf("%x", sha256.Sum256([]byte(workspace))), p.Binding.Slug+".json")
	backendWrite(t, selector, backendJSON(t, current))
	captures, err = InspectRetainedPiLifecycles(context.Background(), root, workspace, nil)
	if err != nil || len(captures) != 2 {
		t.Fatal("retired scopes", captures, err)
	}
	for _, capture := range captures {
		if capture.Ref() != p.Ref() || capture.Binding.Conversations[0].NativeID != p.Binding.Conversations[0].NativeID {
			t.Fatal("fresh same slug replaced old audit", capture)
		}
	}
	p.Terminal.DrainProof["empty"] = false
	marker["pi"] = p
	backendWrite(t, path, backendJSON(t, marker))
	if _, err := CompletedRemovalHistory(workspace, p.Binding.Slug, root); err == nil {
		t.Fatal("nonempty Pi removal drain accepted")
	}
}

func TestRequireNoPendingRemovalUsesExistingPrivateCandidateOwner(t *testing.T) {
	for _, fault := range []string{"absent", "empty", "terminal", "captured-terminal", "pending-before-move", "malformed", "wrong-workspace", "wrong-slug", "wrong-recovery", "nonempty-no-marker", "unsafe-root", "unsafe-candidate", "duplicate", "ambiguous", "terminal-missing-tracking", "terminal-time", "capture-null", "capture-malformed"} {
		t.Run(fault, func(t *testing.T) {
			workspace, stateRoot := t.TempDir(), t.TempDir()
			slug := "example"
			root := userstate.WorkspaceDirectory(stateRoot, "removed", workspace)
			directory := filepath.Join(root, "one-example-candidate")
			if fault == "absent" {
				if err := RequireNoPendingRemoval(workspace, slug, stateRoot); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
			if fault == "empty" {
				if err := RequireNoPendingRemoval(workspace, slug, stateRoot); err != nil {
					t.Fatal(err)
				}
				return
			}
			marker := map[string]any{"schema": 1, "slug": slug, "workspace": workspace, "operation_id": strings.Repeat("a", 64), "state": "prepared", "phase": "prepared", "tracking": "work", "recovery": directory}
			if strings.Contains(fault, "terminal") {
				marker["state"], marker["phase"], marker["removed_at"] = "removed", "removed", time.Now().UTC().Format(time.RFC3339Nano)
				if fault != "terminal-missing-tracking" {
					if err := os.Mkdir(filepath.Join(directory, "work"), 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			switch fault {
			case "wrong-workspace":
				marker["workspace"] = workspace + "-other"
			case "wrong-slug":
				marker["slug"] = "foreign"
			case "wrong-recovery":
				marker["recovery"] = directory + "-other"
			case "terminal-time":
				marker["removed_at"] = "invalid"
			case "capture-null":
				marker["codex_targets"] = nil
			case "capture-malformed":
				marker["codex_targets"] = map[string]any{}
			case "captured-terminal":
				marker["codex_targets"] = &CodexTargets{Incarnation: strings.Repeat("b", 64), Revision: 1, ThreadID: "native-root", Members: []CodexTargetMember{}}
			}
			data, _ := json.Marshal(marker)
			if fault == "malformed" {
				data = []byte("{")
			}
			if fault == "duplicate" {
				data = []byte(strings.Replace(string(data), `"schema":1`, `"schema":1,"schema":1`, 1))
			}
			path := filepath.Join(directory, "recovery.json")
			if fault == "nonempty-no-marker" {
				path = filepath.Join(directory, "unsealed-file")
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if fault == "unsafe-root" {
				if err := os.Chmod(root, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "unsafe-candidate" {
				if err := os.Chmod(directory, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "ambiguous" {
				other := filepath.Join(root, "two-example-candidate")
				if err := os.Mkdir(other, 0700); err != nil {
					t.Fatal(err)
				}
				marker["recovery"] = other
				otherData, _ := json.Marshal(marker)
				if err := os.WriteFile(filepath.Join(other, "recovery.json"), otherData, 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := RequireNoPendingRemoval(workspace, slug, stateRoot)
			positive := fault == "terminal" || fault == "captured-terminal"
			if positive && err != nil || !positive && err == nil {
				t.Fatal("pending removal guard", fault, err)
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil || string(after) != string(data) {
				t.Fatal("read-only guard changed candidate", readErr)
			}
			if positive {
				completed, err := CompletedRemoval(workspace, slug, stateRoot, strings.Repeat("a", 64), time.Time{})
				if err != nil || !completed {
					t.Fatal("compatibility reader changed", completed, err)
				}
			}
		})
	}
}

func TestCompletedSnajpagentRemovalBindsOriginalCreation(t *testing.T) {
	for _, tc := range []struct {
		name, kind, change string
		schema             int
		archived, cold     bool
	}{
		{"New legacy archive", "new", "", 1, true, false},
		{"Plan live removal", "plan", "", 3, false, false},
		{"Fork seed-only archive", "fork", "", 3, true, false},
		{"Fork after repeated Resume", "fork", "", 5, false, false},
		{"New missing issuance", "new", "missing-input", 1, false, false},
		{"Fork stray issuance", "fork", "stray-input", 5, false, false},
		{"Fork crossed origin", "fork", "crossed-origin", 3, true, false},
		{"New changed creation digest", "new", "changed-creation", 1, false, false},
		{"Fork crossed successor", "fork", "crossed-successor", 5, true, false},
		{"New after Cold", "new", "", 5, false, true},
		{"Archived Fork after Cold", "fork", "", 5, true, true},
		{"Whole Fork live Solo", "whole", "", 3, false, false},
		{"Whole Fork archived Solo", "whole", "", 3, true, false},
		{"Whole Fork archived Full", "whole-team", "", 4, true, false},
		{"Whole Fork linked Full", "whole-team", "", 5, false, false},
		{"Whole Fork cold Full", "whole-team", "", 5, false, true},
		{"Whole Fork crossed lead role", "whole", "crossed-role", 3, false, false},
		{"Whole Fork crossed peer", "whole-team", "crossed-seat", 4, false, false},
		{"Whole Fork missing roster", "whole-team", "missing-roster", 4, false, false},
		{"Whole Fork lost Startup", "whole-team", "missing-startup", 4, false, false},
		{"Whole Fork stranger digest", "whole-team", "crossed-binding", 4, false, false},
		{"Whole Fork stray issuance", "whole", "stray-input", 3, false, false},
		{"Whole Fork replayed seed", "whole-team", "replayed-seed", 5, false, true},
		{"Whole Fork crossed resumed peer", "whole-team", "crossed-peer-ready", 5, false, true},
		{"Whole Fork crossed cold link", "whole-team", "changed-source", 5, false, true},
		{"Cold in older schema", "new", "old-schema", 5, false, true},
		{"Cold without matching completion", "new", "missing-completion", 5, false, true},
		{"Cold with changed source", "new", "changed-source", 5, false, true},
		{"Cold with crossed operation", "new", "crossed-operation", 5, false, true},
		{"Cold with wrong digest", "new", "wrong-digest", 5, false, true},
		{"Cold with extra key", "new", "extra-key", 5, false, true},
		{"Cold with Archive link", "new", "both-links", 5, false, true},
		{"Cold with null Archive link", "new", "null-archive-link", 5, false, true},
		{"Archive in Cold schema", "new", "cold-schema", 5, false, false},
		{"Older selector with unmatched Cold", "new", "older-stray-cold", 5, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := func(value string) string { return strings.Repeat(value, 64) }
			marker := removalRecoveryMarker{Workspace: t.TempDir(), Slug: "child", Tracking: "work", Recovery: t.TempDir(), OperationID: id("a")}
			var archive string
			if tc.archived {
				marker.Tracking, archive = "archive", id("b")
			}
			stateRoot := t.TempDir()
			marker.Recovery = filepath.Join(userstate.WorkspaceDirectory(stateRoot, "removed", marker.Workspace), "20261220T121101Z-child-9")
			if err := os.MkdirAll(marker.Recovery, 0700); err != nil {
				t.Fatal(err)
			}
			selectorDir := filepath.Join(marker.Recovery, "snajpagent-selectors")
			trackingDir := filepath.Join(marker.Recovery, marker.Tracking)
			for _, dir := range []string{selectorDir, trackingDir} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path string, value any) string {
				t.Helper()
				data, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("%x", sha256.Sum256(data))
			}
			manifest := write(filepath.Join(trackingDir, ManifestName), map[string]any{"slug": marker.Slug})
			info, err := os.Lstat(trackingDir)
			if err != nil {
				t.Fatal(err)
			}
			stat := info.Sys().(*syscall.Stat_t)
			whole := strings.HasPrefix(tc.kind, "whole")
			full := tc.kind == "whole-team"
			fork := tc.kind == "fork" || whole
			origin, seq := strings.Repeat("c", 32), 7
			owner := map[string]any{"SessionID": strings.Repeat("d", 32), "InstanceID": strings.Repeat("a", 32)}
			request := map[string]any{"backend": "snajpagent", "kind": tc.kind, "slug": marker.Slug}
			worker := map[string]any{}
			continuation := map[string]any{"schema": 1, "owner": owner, "spec": map[string]any{
				"receipt_id": id("e"), "lead_incarnation": id("f"), "initial_operation_id": origin, "worker": worker,
			}}
			receiptSchema := 6
			identity := map[string]any{"sessionIncarnation": id("d"), "leadIncarnation": id("f")}
			app := "/nix/store/" + strings.Repeat("s", 32) + "-fork"
			descriptor := removedForkDescriptor{Workspace: marker.Workspace, Slug: marker.Slug, Incarnation: id("d"), App: app}
			binding := BackendBinding{Schema: 1, Backend: snajpagentBindingKind, BackendContract: 1, Workspace: marker.Workspace, Slug: marker.Slug,
				SessionIncarnation: id("d"), CreationReceiptID: id("e"), Revision: 3, State: "ready",
				Conversations: []BackendConversation{{Address: "lead", Incarnation: id("f"), State: "ready", NativeID: strings.Repeat("d", 32)}}}
			startup := sessionview.StartupAnchor{Sequence: 1, End: 100, SHA256: id("1"), ContextSHA256: id("2")}
			var leadRole, peerRole ownerlaunch.ForkRoleRef
			peerRef := removedForkWorkerRef{Member: "peer0", MemberIncarnation: id("7"), AddID: "peer-add",
				RequestID: "peer-worker", Digest: id("6")}
			var peerOwner ownerlaunch.Owner
			if whole {
				seq, receiptSchema = 2, 10
				request["kind"] = "fork"
				identity["backendContract"] = 1
				makeRole := func(address, child, source string, rows []ownerlaunch.ForkRoleRow) (ownerlaunch.ForkRoleRef, map[string]any) {
					t.Helper()
					seed := ownerlaunch.ForkRoleSeed{Address: address, Child: child, Source: source, Operation: origin, Rows: rows,
						Watermark: ownerlaunch.ForkWatermark{Sequence: 3, End: 128, SHA256: id("3")}}
					ref, err := seed.Ref()
					if err != nil {
						t.Fatal(err)
					}
					return ref, map[string]any{"ref": ref, "seed": seed}
				}
				var leadPayload map[string]any
				leadRole, leadPayload = makeRole("lead", strings.Repeat("d", 32), strings.Repeat("9", 32),
					[]ownerlaunch.ForkRoleRow{{Role: "assistant", Text: "inherited α <&>"}})
				roles := []map[string]any{leadPayload}
				wholeRequest := map[string]any{"sourceSlug": "parent", "destinationApp": app}
				start := removedForkWorker{Member: "lead", Action: "start", ManagedNew: leadRole.SHA256}
				if full {
					var peerPayload map[string]any
					peerRole, peerPayload = makeRole("peer0", strings.Repeat("1", 32), strings.Repeat("8", 32), []ownerlaunch.ForkRoleRow{})
					peerOwner = ownerlaunch.Owner{SessionID: peerRole.Child, InstanceID: strings.Repeat("5", 32), PID: 50, StartTicks: 99, BootID: "test-boot"}
					roles = append(roles, peerPayload)
					wholeRequest["sourceRosterSha256"] = id("9")
					request["team"] = map[string]any{"addIds": []string{"peer-add"}, "preset": map[string]any{
						"members": []map[string]any{{"address": "peer0"}}}}
					identity["ircControlVersion"] = 2
					start.IRC, start.HostContextSHA = true, id("2")
					binding.Revision = 5
					binding.Conversations = append(binding.Conversations, BackendConversation{Address: "peer0", Incarnation: id("7"), State: "ready", NativeID: peerRole.Child})
				}
				ref := leadRole
				if tc.change == "crossed-role" {
					ref.Child = strings.Repeat("7", 32)
				}
				start.ForkRole, _ = json.Marshal(ref)
				request["wholeFork"], wholeRequest["roles"] = wholeRequest, roles
				continuation["phase"] = "fork-proved"
				continuation["spec"].(map[string]any)["descriptor"] = descriptor
				continuation["spec"].(map[string]any)["worker"] = start
			} else if fork {
				seq, receiptSchema = 2, 7
				seed := map[string]any{"operation": origin, "child": owner["SessionID"]}
				request["fork"] = map[string]any{"sourceSlug": "parent", "seed": seed}
				worker["fork"], continuation["phase"] = seed, "fork-proved"
			} else {
				request["initialInput"] = map[string]any{"operationId": origin, "text": "original goal"}
				continuation["phase"] = "input-proved"
				continuation["input"] = map[string]any{"RequestID": origin, "Status": "committed", "Event": "input_received", "Sequence": seq}
				if tc.kind == "plan" {
					request["plan"], receiptSchema = map[string]any{}, 8
				}
			}
			epoch := removalHistoryDigest(nil, "")
			creation := map[string]any{"schema": receiptSchema, "workspace": marker.Workspace, "receiptId": id("e"),
				"deletionHistorySha256": epoch,
				"snajpagent":            identity, "request": request}
			selector := func(name string, value any) string { return write(filepath.Join(selectorDir, name+".json"), value) }
			selectors := map[string]string{"creation": selector("creation", creation), "binding": selector("binding", map[string]any{})}
			if !fork && tc.change != "missing-input" {
				selectors["input"] = selector("input", map[string]any{})
			}
			if tc.change == "stray-input" {
				selector("input", map[string]any{})
			}
			if tc.change == "changed-creation" {
				selector("creation", map[string]any{"changed": true})
			}
			if tc.change == "crossed-origin" {
				seq++
			}
			if tc.archived {
				selectors["archive"] = selector("archive", map[string]any{})
			}
			operation := marker.OperationID
			if archive != "" {
				operation = archive
			}
			host := map[string]any{"version": 1}
			workerRef := map[string]any{"member": "lead"}
			sample := map[string]any{"receipt_id": id("e"), "lead_incarnation": id("f"), "receipt_sha256": selectors["creation"],
				"initial_request_id": origin, "initial_seq": seq, "owner": owner,
				"worker": map[string]any{"host": host, "worker": workerRef},
				"target": map[string]any{"session": map[string]any{"workspace": marker.Workspace, "slug": marker.Slug, "incarnation": id("d")}}}
			record := map[string]any{"schema": tc.schema, "phase": "drained", "operation_id": operation, "sample": sample}
			if whole {
				selectors["binding"] = selector("binding", binding)
				target := sample["target"].(map[string]any)
				target["binding_revision"], target["binding_digest"] = binding.Revision, selectors["binding"]
				if tc.change == "crossed-binding" {
					target["binding_digest"] = id("0")
				}
			}
			if full {
				sampledPeer := peerOwner
				if tc.change == "crossed-seat" {
					sampledPeer.SessionID = strings.Repeat("7", 32)
				}
				anchor := startup
				if tc.change == "missing-startup" {
					anchor = sessionview.StartupAnchor{}
				}
				room := map[string]string{"state": "revoked", "generation": strings.Repeat("9", 32)}
				roster := map[string]any{"schema": 6, "backend": "snajpagent", "backendContract": 1,
					"workspace": marker.Workspace, "slug": marker.Slug, "rootCreationId": id("e"), "sessionIncarnation": id("d"),
					"leadIncarnation": id("f"), "roomIrc": room, "members": []map[string]any{{
						"selection": map[string]string{"address": "peer0"}, "addId": "peer-add", "incarnation": id("7"),
						"packageRoot": app, "hostContextSha256": startup.ContextSHA256,
						"ready": map[string]any{"sessionId": peerRole.Child, "startup": startup, "bindingRevision": binding.Revision},
					}}}
				raw, err := json.Marshal(roster)
				if err != nil {
					t.Fatal(err)
				}
				rosterDigest := fmt.Sprintf("%x", sha256.Sum256(raw))
				if tc.change != "missing-roster" {
					if err := os.WriteFile(filepath.Join(selectorDir, "roster.json"), append(raw, '\n'), 0600); err != nil {
						t.Fatal(err)
					}
					selectors["roster"] = rosterDigest
				}
				record["cohort"] = map[string]any{"roster_sha256": rosterDigest, "room_irc": room, "members": []map[string]any{{
					"worker":  map[string]any{"worker": peerRef},
					"startup": anchor, "first_input": sessionview.Receipt{},
					"sampled": ownerlaunch.JournalSnapshot{Owner: sampledPeer, Sequence: 3, End: 128, SHA256: id("4")},
				}}}
			}
			if tc.schema == 5 {
				resumeRequest := map[string]any{"operation_id": id("1"), "spec": map[string]any{},
					"archive": map[string]any{"archive_operation": id("2"), "archive_sha256": id("3")}}
				completed := map[string]any{"phase": "lead-proved", "owner": owner, "host": host, "running": host,
					"supervisor": host, "worker": workerRef, "request": resumeRequest}
				if whole {
					successor := removedForkWorker{Member: "lead", SessionID: leadRole.Child, Action: "resume", ManagedNew: leadRole.SHA256}
					successor.IRC = full
					if tc.change == "replayed-seed" {
						successor.ForkRole, _ = json.Marshal(leadRole)
					}
					resumeRequest["spec"] = map[string]any{"descriptor": descriptor, "worker": successor,
						"receipt_id": id("e"), "lead_incarnation": id("f"), "initial_operation_id": origin}
				}
				if full {
					peer := removedForkWorker{Member: peerRole.Address, SessionID: peerRole.Child, Action: "resume", IRC: true, Peer: true}
					resumeRequest["cohort"] = map[string]any{"members": []map[string]any{{
						"request": peer, "startup": startup, "first_input": sessionview.Receipt{},
					}}}
					ready := removedForkWorkerReady{RequestID: peerRef.RequestID, Owner: peerOwner, State: "ready"}
					if tc.change == "crossed-peer-ready" {
						ready.Owner.InstanceID = strings.Repeat("6", 32)
					}
					completed["phase"], completed["members"] = "ready", []map[string]any{{"worker": peerRef, "ready": ready}}
				}
				continuation["schema"], continuation["resume"] = 4, completed
				if tc.cold {
					delete(resumeRequest, "archive")
					cold := map[string]any{"operation_id": id("1"), "source_sha256": id("5")}
					resumeRequest["cold"] = cold
					continuation["schema"] = 5
					switch tc.change {
					case "old-schema":
						continuation["schema"] = 4
					case "missing-completion":
						delete(continuation, "resume")
					case "changed-source":
						selectorResume := maps.Clone(completed)
						selectorRequest := maps.Clone(resumeRequest)
						selectorRequest["cold"] = map[string]any{"operation_id": id("1"), "source_sha256": id("6")}
						selectorResume["request"], continuation["resume"] = selectorRequest, selectorResume
					case "crossed-operation":
						cold["operation_id"] = id("6")
					case "wrong-digest":
						cold["source_sha256"] = id("A")
					case "extra-key":
						cold["extra"] = id("6")
					case "both-links":
						resumeRequest["archive"] = map[string]any{"archive_operation": id("2"), "archive_sha256": id("3")}
					case "null-archive-link":
						resumeRequest["archive"] = nil
					}
				}
				if tc.change == "crossed-successor" {
					completed["owner"] = map[string]any{"SessionID": strings.Repeat("1", 32)}
				}
				if tc.change == "cold-schema" {
					continuation["schema"] = 5
				}
				if tc.change == "older-stray-cold" {
					selectorResume := maps.Clone(completed)
					selectorRequest := maps.Clone(resumeRequest)
					delete(selectorRequest, "archive")
					selectorRequest["cold"] = map[string]any{"operation_id": id("1"), "source_sha256": id("5")}
					selectorResume["request"], continuation["resume"] = selectorRequest, selectorResume
				}
				record["completed_resume"] = completed
			}
			selectors["continuation"] = selector("continuation", continuation)
			data, err := json.Marshal(map[string]any{"snajpagent": record, "snajpagent_selectors": selectors,
				"snajpagent_archive_operation": archive, "snajpagent_tracking": map[string]any{
					"device": stat.Dev, "inode": stat.Ino, "manifest_sha256": manifest}})
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyRemovedSnajpagentTracking(marker, data, info, "", nil, noRemovalSource); (err != nil) != (tc.change != "") {
				t.Fatalf("completed removal verify = %v", err)
			}
			if tc.change != "" {
				return
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			fields["schema"], fields["workspace"], fields["slug"] = 3, marker.Workspace, marker.Slug
			fields["tracking"], fields["operation_id"], fields["recovery"] = marker.Tracking, marker.OperationID, marker.Recovery
			fields["state"], fields["phase"], fields["removed_at"] = "removed", "removed", "2026-12-20T12:11:01Z"
			proofPath := filepath.Join(marker.Recovery, "recovery.json")
			write(proofPath, fields)
			want := SnajpagentRemovalTarget{
				Session:         agentbackend.SessionRef{Workspace: marker.Workspace, Slug: marker.Slug, Incarnation: id("d")},
				LeadIncarnation: id("f"), ReceiptID: id("e"), ReceiptSHA256: selectors["creation"], DeletionEpoch: epoch,
				NativeSession: strings.Repeat("d", 32), OwnerInstance: strings.Repeat("a", 32),
			}
			if ok, err := CompletedSnajpagentRemoval(stateRoot, want); err != nil || !ok {
				t.Fatalf("exact terminal removal was held: %v", err)
			}
			crossed := want
			crossed.OwnerInstance = strings.Repeat("9", 32)
			if ok, err := CompletedSnajpagentRemoval(stateRoot, crossed); err != nil || ok {
				t.Fatalf("crossed owner disposition = %t, %v", ok, err)
			}
			if full {
				ref := agentbackend.ConversationRef{Session: want.Session, Backend: snajpagentBindingKind, Member: "peer0",
					Incarnation: id("7"), NativeID: peerRole.Child}
				match := func(ref agentbackend.ConversationRef, owner, epoch string) bool {
					ok, err := CompletedSnajpagentMemberRemoval(stateRoot, ref, owner, want.ReceiptID, want.ReceiptSHA256, epoch, binding.Revision)
					if err != nil {
						t.Fatal(err)
					}
					return ok
				}
				if !match(ref, peerOwner.InstanceID, want.DeletionEpoch) || match(ref, crossed.OwnerInstance, want.DeletionEpoch) ||
					match(ref, peerOwner.InstanceID, id("2")) {
					t.Fatal("terminal member removal lost original owner or epoch isolation")
				}
				if tc.schema == 5 {
					// The projected original writer differs from the Ready
					// owner sealed by Delete. Only the exact moved source
					// can prove the prior writer for subsequent settlement.
					source, err := FindCompletedSnajpagentMemberRemoval(stateRoot, ref, crossed.OwnerInstance,
						want.ReceiptID, want.ReceiptSHA256, want.DeletionEpoch, binding.Revision)
					if err != nil || source == nil || source.FinalOwner != peerOwner.InstanceID || source.Directory != marker.Recovery ||
						source.OperationID != marker.OperationID || source.Selectors["continuation"] != selectors["continuation"] || len(source.Record) == 0 {
						t.Fatalf("replacement Delete lost the original seat recovery source: %v", err)
					}
				}
				ref.Incarnation = id("3")
				if match(ref, peerOwner.InstanceID, want.DeletionEpoch) {
					t.Fatal("terminal member removal accepted a replacement seat")
				}
			}
			fields["phase"] = "prepared"
			write(proofPath, fields)
			if ok, err := CompletedSnajpagentRemoval(stateRoot, want); err != nil || ok {
				t.Fatalf("interrupted removal disposition = %t, %v", ok, err)
			}
			if full {
				ref := agentbackend.ConversationRef{Session: want.Session, Backend: snajpagentBindingKind, Member: "peer0",
					Incarnation: id("7"), NativeID: peerRole.Child}
				source, err := FindCompletedSnajpagentMemberRemoval(stateRoot, ref, crossed.OwnerInstance,
					want.ReceiptID, want.ReceiptSHA256, want.DeletionEpoch, binding.Revision)
				if err != nil || source != nil {
					t.Fatalf("pending removal supplied a prior writer source: %v", err)
				}
			}
		})
	}
}
