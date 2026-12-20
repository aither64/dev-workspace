package workspacecodex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/coder/websocket"
)

func TestGoalPolicyPreservesRoleAndAccessAndRevokesPriorAutomaticPermission(t *testing.T) {
	base := codex.ThreadPolicy{DeveloperInstructions: "Frozen role", Sandbox: "danger-full-access", ApprovalPolicy: "never"}
	for _, enabled := range []bool{false, true} {
		policy := goalThreadPolicy(base, enabled)
		if !strings.HasPrefix(policy.DeveloperInstructions, base.DeveloperInstructions+"\n\n") || policy.Sandbox != base.Sandbox || policy.ApprovalPolicy != base.ApprovalPolicy || policy.MCPServer != base.MCPServer {
			t.Fatal("goal preference changed role or execution access")
		}
		if !enabled && !strings.Contains(policy.DeveloperInstructions, "earlier developer authorization to create or maintain goals automatically is revoked") {
			t.Fatal("disabled policy only removed the tool instead of revoking built-in creation permission")
		}
		if enabled {
			for _, required := range []string{"clear actionable request", "Informational questions", "maintain_goal", "genuine new task after completion", "Never automatically reactivate", "use Resume", "does not authorize any session lifecycle action", "FULL reconciledObjective", "successor_proposal", "completed results", "status or other informational messages require no goal write", "Never mark unfinished work complete", "Never copy a previous budget silently", "expectedCreatedAt"} {
				if !strings.Contains(policy.DeveloperInstructions, required) {
					t.Errorf("missing goal policy constraint %q", required)
				}
			}
		}
	}
}

func TestGoalPolicyFollowUpGuidanceUsesOnlyTheRetainedItem(t *testing.T) {
	scope := userstate.GoalPolicyScope{Workspace: "/workspace", Slug: "example", Root: "lead", Thread: "lead"}
	enabled := GoalPolicyInstructions(scope, true)
	disabled := GoalPolicyInstructions(scope, false)
	bound := goalThreadPolicy(LeadThreadPolicy(scope.Slug, scope.Workspace, "Frozen role"), true)
	for _, rule := range []string{
		"when the user changes scope", "recovery leaves the current goal uncertain", "resolve a write conflict",
		"Team and peer reports, monitor events, queue notices, tool results and routine progress alone require no goal read or write",
		GoalObjectiveOverflowGuidance,
	} {
		if !strings.Contains(enabled, rule) || strings.Contains(disabled, rule) || strings.Contains(bound.DeveloperInstructions, rule) {
			t.Errorf("follow-up rule must apply only to the enabled retained item: %q", rule)
		}
	}
}

func TestPendingGoalPreferenceNeverAuthorizesMaintenance(t *testing.T) {
	for _, p := range []userstate.GoalPolicy{{Enabled: false}, {Enabled: false, Pending: true}, {Enabled: true, Pending: true}} {
		if requireAutomaticGoalPolicy(p) == nil {
			t.Fatalf("inactive preference authorized tool: %+v", p)
		}
	}
	if err := requireAutomaticGoalPolicy(userstate.GoalPolicy{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// An invalid retained identity must fail before checking a refresh marker.
	_, err := LeadThreadPolicyWithGoals(context.Background(), t.TempDir(), t.TempDir(), "missing", "root", "thread", "role")
	if !errors.Is(err, userstate.ErrGoalPolicyUnavailable) {
		t.Fatalf("invalid retained session admitted: %v", err)
	}
}

func TestGoalPolicyRetainedRootSurvivesTrackingAndRuntimeReplacement(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	stateRoot := filepath.Join(root, "state")
	cwd := filepath.Join(workspace, "work", "session")
	socket := filepath.Join(root, "registered", "app-server.sock")
	files := map[string]string{"portal.yml": fmt.Sprintf("schema: 6\nslug: session\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: original\n  socket_path: %s\n  client_version: 0.174.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", socket), "state.md": "---\nlifecycle: active\n---\n", "plan.md": "Durable goal policy fixture\n"}
	writeTracking := func() {
		t.Helper()
		if err := os.MkdirAll(cwd, 0700); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(cwd, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeTracking()
	catalog := filepath.Join(root, "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	state := codexproviders.State{Schema: 3, Workspace: "registered", Root: workspace, Socket: socket, Active: "openai", BindingRevision: 1, Bindings: map[string]codexproviders.SessionBinding{"session": {RootThreadID: "original", Incarnation: strings.Repeat("a", 64), Revision: 1, Conversations: map[string]codexproviders.ConversationBinding{"original": {Member: "lead", ThreadID: "original", Provider: "openai"}}}}}
	path, err := codexproviders.StatePath(stateRoot, "registered")
	if err != nil {
		t.Fatal(err)
	}
	writeBinding := func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(state)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeBinding()
	scope, err := GoalPolicyScope(workspace, "session", "original", "original", stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	store := userstate.GoalPolicyStore{Root: stateRoot, Workspace: workspace}
	if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	before, err := session.ObservationIdentity(workspace, "session", cwd, "original")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(cwd, filepath.Join(root, "retained-tracking")); err != nil {
		t.Fatal(err)
	}
	writeTracking()
	after, err := session.ObservationIdentity(workspace, "session", cwd, "original")
	if err != nil || before == after {
		t.Fatal("fixture did not replace tracking inode", err)
	}
	restored, err := GoalPolicyScope(workspace, "session", "original", "original", stateRoot)
	if err != nil || restored != scope {
		t.Fatal("retained policy bound to transient tracking inode", restored, err)
	}
	if p, err := store.Load(restored); err != nil || !p.Enabled {
		t.Fatal("retained setting lost", p, err)
	}
	if _, err := GoalPolicyScope(workspace, "session", "recreated-root", "recreated-root", stateRoot); err == nil {
		t.Fatal("new root reused prior scope")
	}
	binding := state.Bindings["session"]
	binding.Incarnation = strings.Repeat("b", 64)
	state.Bindings["session"] = binding
	writeBinding()
	replaced, err := GoalPolicyScope(workspace, "session", "original", "original", stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := store.Load(replaced); err != nil || !p.Enabled {
		t.Fatal("terminal replacement lost the retained setting", p, err)
	}
	if _, err := GoalPolicyScope(workspace, "session", "original", "original"); err == nil {
		t.Fatal("scope guessed ambient state root")
	}
}

func TestGoalPolicyAbsentPredecessorNeedsNoProviderCatalog(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	cwd := filepath.Join(workspace, "work", "legacy")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"portal.yml": "schema: 6\nslug: legacy\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: original\n  socket_path: /run/registered/app-server.sock\n  client_version: 0.174.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", "state.md": "---\nlifecycle: active\n---\n", "plan.md": "Legacy absent policy fixture\n"} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(root, "absent-catalog.json"))
	policy, err := CurrentLeadThreadPolicy(context.Background(), filepath.Join(root, "state"), workspace, "legacy", "original", "frozen-role")
	if err != nil || policy != LeadThreadPolicy("legacy", workspace, "frozen-role") {
		t.Fatal("absent setting added provider lookup dependency", policy, err)
	}
	if _, err := os.Stat(filepath.Join(root, "state")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("absent read wrote private state", err)
	}
}

func TestGoalPolicyUnmarkedReadyProofRetainsRuntimeChecks(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit-%t", explicit), func(t *testing.T) {
			workspace, stateRoot := t.TempDir(), t.TempDir()
			cwd := filepath.Join(workspace, "work", "ordinary")
			socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
				if err := handshake(conn); err != nil {
					return err
				}
				for {
					req, err := readObject(conn)
					if err != nil {
						return nil
					}
					if req["id"] == nil {
						continue
					}
					if req["method"] != "thread/read" {
						return fmt.Errorf("unexpected native effect %v", req["method"])
					}
					thread := map[string]any{"id": "root", "cwd": cwd, "source": "vscode", "ephemeral": false, "status": map[string]any{"type": "idle"}}
					if err := writeObject(conn, map[string]any{"id": req["id"], "result": map[string]any{"thread": thread}}); err != nil {
						return nil
					}
				}
			})
			name := filepath.Base(filepath.Dir(socket))
			if err := os.MkdirAll(cwd, 0700); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf("schema: 1\nslug: ordinary\nrepositories: []\ncodex:\n  thread_id: root\n  socket_path: %s\n  client_version: 0.174.0\ncreation:\n  state: ready\n", socket)
			for name, text := range map[string]string{"portal.yml": manifest, "plan.md": "Fixture\n", "state.md": "---\nlifecycle: active\n---\n"} {
				if err := os.WriteFile(filepath.Join(cwd, name), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			catalog := filepath.Join(workspace, "catalog.json")
			if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
			path, err := codexproviders.StatePath(stateRoot, name)
			if err != nil {
				t.Fatal(err)
			}
			if explicit {
				state := codexproviders.State{Schema: 2, Workspace: name, Root: workspace, Socket: socket, Active: "openai", Sessions: map[string]codexproviders.Selection{"ordinary": {RootThreadID: "root", CreationID: strings.Repeat("a", 64), Provider: "openai"}}}
				data, _ := json.Marshal(state)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			authority := session.RuntimeAuthority{Schema: 1, State: "ready", Slug: "ordinary", Workspace: workspace, TmuxSocket: filepath.Join(workspace, "tmux.sock"), TmuxSessionID: "$1", TmuxIdentity: strings.Repeat("a", 64), CodexThreadID: "root", CodexSocketPath: socket, CodexClientVersion: "0.174.0"}
			authorityPath := filepath.Join(filepath.Dir(socket), "authority", "ordinary.json")
			writeAuthority := func() {
				t.Helper()
				data, _ := json.Marshal(authority)
				if err := os.MkdirAll(filepath.Dir(authorityPath), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(authorityPath, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeAuthority()
			scope, err := GoalPolicyScope(workspace, "ordinary", "root", "root", stateRoot)
			if err != nil {
				t.Fatal(err)
			}
			store := userstate.GoalPolicyStore{Root: stateRoot, Workspace: workspace}
			if err := store.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: true}); err != nil {
				t.Fatal(err)
			}
			before, err := ResolveGoalPolicyLead(stateRoot, workspace, "ordinary", "root", socket)
			if err != nil || before.Key.Incarnation != authority.TmuxIdentity {
				t.Fatal(before, err)
			}
			pkg := t.TempDir()
			profile := filepath.Join(stateRoot, "profile")
			if err := os.Symlink(pkg, profile); err != nil {
				t.Fatal(err)
			}
			contract := filepath.Join(pkg, "share/workspace-portal/runtime-contract.json")
			if err := os.MkdirAll(filepath.Dir(contract), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(contract, []byte(`{"codexProviderBindingStateSchema":4,"codexProviderForkTransitionPolicy":2,"codexRuntimeAuthoritySchema":4}`), 0600); err != nil {
				t.Fatal(err)
			}
			client := NewWithOptions(socket, workspace, codex.ClientOptions{})
			defer client.Close()
			client.RecoveryRoot = stateRoot
			client.HostProfile = profile
			client.PackageRoot = pkg
			client.RetryPolicyResolver = func(ctx context.Context, id string) (codex.ThreadPolicy, error) {
				return LeadThreadPolicyWithGoals(ctx, stateRoot, workspace, "ordinary", "root", id, "")
			}
			proof := currentLeadInstructions{Current: before, Package: pkg, Policy: goalThreadPolicy(LeadThreadPolicy("ordinary", workspace, ""), true)}
			if err := client.validateCurrentLeadInstructions(context.Background(), proof); err == nil {
				t.Fatal("generic instruction purpose admitted unmarked lead")
			}
			refresh := context.WithValue(context.Background(), goalPolicyRefreshKey{}, scope)
			if err := client.validateCurrentLeadInstructions(refresh, proof); err != nil {
				t.Fatal("goal-only ready proof refused", err)
			}
			authority.TmuxIdentity = strings.Repeat("b", 64)
			writeAuthority()
			after, err := ResolveGoalPolicyLead(stateRoot, workspace, "ordinary", "root", socket)
			if err != nil || before == after || after.Key.Incarnation != authority.TmuxIdentity {
				t.Fatal("runtime replacement did not change admission proof", before, after, err)
			}
			if err := client.validateCurrentLeadInstructions(refresh, proof); err == nil {
				t.Fatal("old runtime proof inherited new terminal admission")
			}
			if saved, err := store.Load(scope); err != nil || !saved.Enabled {
				t.Fatal("runtime replacement lost setting", saved, err)
			}
			authority.State = "creating"
			writeAuthority()
			if _, err := ResolveGoalPolicyLead(stateRoot, workspace, "ordinary", "root", socket); err == nil {
				t.Fatal("creating runtime admitted a setting mutation")
			}
			authority.State = "ready"
			authority.Schema = 3
			authority.CodexActiveThreadID = "root"
			authority.CodexBindingRevision = 1
			writeAuthority()
			if _, err := ResolveGoalPolicyLead(stateRoot, workspace, "ordinary", "root", socket); err == nil {
				t.Fatal("mixed runtime projection admitted")
			}
			marked := strings.Replace(manifest, "schema: 1", "schema: 6", 1)
			marked = strings.Replace(marked, "creation:", "  binding_schema: 3\n  binding_origin_schema: 1\ncreation:", 1)
			if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(marked), 0600); err != nil {
				t.Fatal(err)
			}
			if explicit {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := ResolveGoalPolicyLead(stateRoot, workspace, "ordinary", "root", socket); err == nil {
				t.Fatal("marked identity fell back to absent legacy state")
			}
		})
	}
}
