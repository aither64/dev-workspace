package teamruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestCurrentRouteReadFreshAndExplicitOriginal(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	statePath, authorityPath := boundReportingFixture(t, store)
	for _, fault := range []string{"none", "retiring", "removed", "original", "thread", "provider", "incarnation", "revision", "authority", "catalog", "missing-roster", "malformed-roster"} {
		t.Run(fault, func(t *testing.T) {
			paths := []string{statePath, authorityPath, store.path("bound"), os.Getenv("DEV_WORKSPACES_CODEX_PROVIDERS")}
			saved := map[string][]byte{}
			for _, p := range paths {
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				saved[p] = data
				defer os.WriteFile(p, data, 0600)
			}
			if got, err := store.ResolveReadyConversation("bound", "origin-root", "implementer0"); err != nil || got.ThreadID != "current-member" {
				t.Fatal(got, err)
			}
			switch fault {
			case "retiring", "removed", "original":
				_, err = store.Update(context.Background(), "bound", "origin-root", false, func(r *Roster) error {
					switch fault {
					case "retiring":
						r.Members[0].RetireIntent = "remove"
					case "removed":
						r.Members[0].State = "removed"
					case "original":
						r.Members[0].Thread = "replacement-origin"
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			case "thread", "provider", "incarnation", "revision":
				var state codexproviders.State
				json.Unmarshal(saved[statePath], &state)
				b := state.Bindings["bound"]
				m := b.Conversations["origin-member"]
				switch fault {
				case "thread":
					m.ThreadID = "changed-child"
				case "provider":
					m.Provider = "missing"
				case "incarnation":
					b.Incarnation = strings.Repeat("d", 64)
				case "revision":
					b.Revision = 1
				}
				b.Conversations["origin-member"] = m
				state.Bindings["bound"] = b
				data, _ := json.Marshal(state)
				os.WriteFile(statePath, data, 0600)
			case "authority":
				os.WriteFile(authorityPath, []byte(`{}`), 0600)
			case "catalog":
				os.WriteFile(paths[3], []byte(`{}`), 0600)
			case "missing-roster":
				os.Remove(store.path("bound"))
			case "malformed-roster":
				os.WriteFile(store.path("bound"), []byte(`{`), 0600)
			}
			got, err := store.ResolveReadyConversation("bound", "origin-root", "implementer0")
			if fault == "none" {
				if err != nil || got.ThreadID != "current-member" {
					t.Fatal(got, err)
				}
			} else if fault == "thread" {
				if err != nil || got.ThreadID != "changed-child" {
					t.Fatal("new call reused previous route", got, err)
				}
			} else if err == nil {
				t.Fatalf("changed %s accepted: %+v", fault, got)
			}
			if fault == "original" {
				if _, err := store.ResolveConversation("bound", "origin-root", "implementer0", "origin-member"); err == nil {
					t.Fatal("explicit old origin accepted replacement")
				}
			}
		})
	}
}

func TestCurrentRouteReadOrderedLazyCandidates(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	statePath, _ := boundReportingFixture(t, store)
	if err := os.Rename(store.path("bound"), store.path("bound")+".saved"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ResolveCurrentThread("bound", "origin-root", "current-root"); err != nil || got.ThreadID != "current-root" {
		t.Fatal("lead required roster", got, err)
	}
	if _, err := store.ResolveCurrentThread("bound", "origin-root", "current-member"); err == nil {
		t.Fatal("missing member roster accepted")
	}
	os.Rename(store.path("bound")+".saved", store.path("bound"))
	var state codexproviders.State
	data, _ := os.ReadFile(statePath)
	json.Unmarshal(data, &state)
	// A valid ready roster candidate whose binding is absent must fail in order,
	// but must not be resolved after an already matching earlier member.
	_, err = store.Update(context.Background(), "bound", "origin-root", false, func(r *Roster) error {
		later := r.Members[0]
		later.Address = "implementer1"
		later.Index = 1
		later.Thread = "missing-binding"
		r.Members = append(r.Members, later)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveCurrentThread("bound", "origin-root", "current-member"); err != nil {
		t.Fatal("later invalid candidate blocked match", err)
	}
	_, err = store.Update(context.Background(), "bound", "origin-root", false, func(r *Roster) error { r.Members[0], r.Members[1] = r.Members[1], r.Members[0]; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveCurrentThread("bound", "origin-root", "current-member"); err == nil {
		t.Fatal("earlier candidate error skipped")
	}
	if _, err := store.ResolveCurrentThread("bound", "origin-root", "unknown"); err == nil {
		t.Fatal("unknown target accepted")
	}
}

func TestCurrentRouteReadLegacyDoesNotRequireProviderInputs(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reportingFixture(t, store, "legacy", "root", "member")
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(t.TempDir(), "absent"))
	if got, err := store.ResolveReadyConversation("legacy", "root", "implementer0"); err != nil || got.ThreadID != "member" {
		t.Fatal(got, err)
	}
	if got, err := store.ResolveCurrentThread("legacy", "root", "member"); err != nil || got.ThreadID != "root" {
		t.Fatal(got, err)
	}
	if _, err := store.ResolveConversation("legacy", "root", "implementer0", "wrong"); err == nil {
		t.Fatal("legacy explicit origin changed")
	}
}

func TestCurrentProviderMemberCounts(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	statePath, _ := boundReportingFixture(t, store)
	catalogPath := os.Getenv("DEV_WORKSPACES_CODEX_PROVIDERS")
	if err := os.WriteFile(catalogPath, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"},{"id":"other","label":"Other","kind":"codex-lb","baseURL":"https://example.test/v1","tokenFile":"/run/other-token"}]}`), 0600); err != nil {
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
	binding := state.Bindings["bound"]
	member := binding.Conversations["origin-member"]
	member.Provider = "other"
	binding.Conversations["origin-member"] = member
	state.Bindings["bound"] = binding
	state.Schema = 4
	key := codexproviders.BindingKey{Workspace: store.workspace, Slug: "bound", Incarnation: binding.Incarnation, RootThreadID: "origin-root", Member: "implementer0", OriginalThreadID: "origin-member"}
	state.Workers = map[string]codexproviders.WorkerSelection{codexproviders.WorkerSelectionID(key): {Key: key, Provider: "other"}}
	data, _ = json.Marshal(state)
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(context.Background(), "bound", "origin-root", false, func(roster *Roster) error {
		archived := roster.Members[0]
		archived.Address, archived.Thread, archived.Index, archived.State = "implementer1", "archived-origin", 1, "archived"
		retiring := roster.Members[0]
		retiring.Address, retiring.Thread, retiring.Index, retiring.RetireIntent = "implementer2", "retiring-origin", 2, "remove"
		roster.Members = append(roster.Members, archived, retiring)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.CurrentProviderMemberCounts("bound", "origin-root")
	if err != nil || got.Counts["openai"] != 1 || got.Counts["other"] != 1 || len(got.Counts) != 2 || got.RosterRevision == 0 || got.BindingRevision != 2 || got.Incarnation == "" {
		t.Fatalf("member counts = %#v, %v", got, err)
	}
	if err := store.ValidateCurrentProviderMemberCounts("bound", "origin-root", got); err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(context.Background(), "bound", "origin-root", false, func(*Roster) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ValidateCurrentProviderMemberCounts("bound", "origin-root", got); err == nil {
		t.Fatal("changed roster revision retained a captured count")
	}

	_, err = store.Update(context.Background(), "bound", "origin-root", false, func(roster *Roster) error {
		duplicate := roster.Members[0]
		duplicate.Index = 3
		roster.Members = append(roster.Members, duplicate)
		return nil
	})
	if err == nil {
		t.Fatal("roster validator accepted duplicate logical member")
	}

	if err := os.Remove(store.path("bound")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CurrentProviderMemberCounts("bound", "origin-root"); err == nil {
		t.Fatal("missing roster with retained member binding was counted as solo")
	}
	delete(binding.Conversations, "origin-member")
	state.Schema, state.Workers = 3, nil
	state.Bindings["bound"] = binding
	data, _ = json.Marshal(state)
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	got, err = store.CurrentProviderMemberCounts("bound", "origin-root")
	if err != nil || got.Counts["openai"] != 1 || got.RosterRevision != 0 {
		t.Fatalf("solo count = %#v, %v", got, err)
	}
}

func legacyProviderCountsFixture(t *testing.T, store *Store, members int) (string, string) {
	t.Helper()
	statePath, authorityPath := boundReportingFixture(t, store)
	catalogPath := os.Getenv("DEV_WORKSPACES_CODEX_PROVIDERS")
	if err := os.WriteFile(catalogPath, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"},{"id":"other","label":"Other","kind":"codex-lb","baseURL":"https://example.test/v1","tokenFile":"/run/other-token"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var authority session.RuntimeAuthority
	data, err := os.ReadFile(authorityPath)
	if err != nil || json.Unmarshal(data, &authority) != nil {
		t.Fatal("read authority", err)
	}
	authority.Schema, authority.CodexActiveThreadID, authority.CodexBindingRevision = 1, "", 0
	data, err = json.Marshal(authority)
	if err != nil {
		t.Fatal("write authority", err)
	}
	if err := os.WriteFile(authorityPath, data, 0600); err != nil {
		t.Fatal("write authority", err)
	}
	manifest := fmt.Sprintf("schema: 1\nslug: bound\nrepositories: []\ncreation:\n  state: ready\n  initial_goal_sent: true\ncodex:\n  thread_id: origin-root\n  socket_path: %s\n  client_version: 0.172.0\n", authority.CodexSocketPath)
	if err := os.WriteFile(filepath.Join(store.workspace, "work", "bound", "portal.yml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	var state codexproviders.State
	data, err = os.ReadFile(statePath)
	if err != nil || json.Unmarshal(data, &state) != nil {
		t.Fatal("read state", err)
	}
	otherBinding := state.Bindings["bound"]
	state.Schema = 4
	state.Active = "openai"
	state.Bindings = map[string]codexproviders.SessionBinding{"other-session": otherBinding}
	state.Workers = map[string]codexproviders.WorkerSelection{}
	state.Sessions = map[string]codexproviders.Selection{"bound": {Provider: "other", RootThreadID: "origin-root"}}
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatal("write state", err)
	}
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal("write state", err)
	}
	if members < 1 {
		members = 1
	}
	_, err = store.Update(context.Background(), "bound", "origin-root", false, func(roster *Roster) error {
		for i := 1; i < members; i++ {
			roster.Members = append(roster.Members, Member{
				Address: fmt.Sprintf("implementer%d", i), Role: "implementer", Thread: fmt.Sprintf("origin-member-%d", i),
				State: "ready", AddedAt: roster.Members[0].AddedAt, Behavior: "implementer", Access: "workspace_write",
				ProjectID: fmt.Sprintf("%08d-1111-4111-8111-111111111111", i+1), Index: uint64(i),
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return statePath, authorityPath
}

func TestCurrentProviderMemberCountsLegacyUnbound(t *testing.T) {
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	statePath, authorityPath := legacyProviderCountsFixture(t, store, 8)
	got, err := store.CurrentProviderMemberCounts("bound", "origin-root")
	if err != nil || got.Counts["other"] != 9 || got.Counts["openai"] != 0 || len(got.Counts) != 1 || got.RosterRevision == 0 || got.BindingRevision != 0 || got.Incarnation == "" || got.legacyToken == "" {
		t.Fatalf("legacy member counts = %#v, %v", got, err)
	}
	if err := store.ValidateCurrentProviderMemberCounts("bound", "origin-root", got); err != nil {
		t.Fatal(err)
	}
	authorityData, err := os.ReadFile(authorityPath)
	if err != nil {
		t.Fatal(err)
	}
	var authority session.RuntimeAuthority
	if err := json.Unmarshal(authorityData, &authority); err != nil {
		t.Fatal(err)
	}
	authority.TmuxIdentity = strings.Repeat("d", 64)
	changedAuthority, _ := json.Marshal(authority)
	if err := os.WriteFile(authorityPath, changedAuthority, 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.ValidateCurrentProviderMemberCounts("bound", "origin-root", got); err == nil {
		t.Fatal("legacy authority change retained captured aggregate")
	}
	if err := os.WriteFile(authorityPath, authorityData, 0600); err != nil {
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
	explicit := state
	explicit.Sessions["bound"] = codexproviders.Selection{Provider: "openai", RootThreadID: "origin-root"}
	data, _ = json.Marshal(explicit)
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.ValidateCurrentProviderMemberCounts("bound", "origin-root", got); err == nil {
		t.Fatal("same-revision provider change retained legacy aggregate")
	}
	delete(explicit.Sessions, "bound")
	data, _ = json.Marshal(explicit)
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	inherited, err := store.CurrentProviderMemberCounts("bound", "origin-root")
	if err != nil || inherited.Counts["openai"] != 9 || inherited.BindingRevision != 0 || inherited.legacyToken == got.legacyToken {
		t.Fatalf("inherited legacy counts = %#v, %v", inherited, err)
	}

	_, err = store.Update(context.Background(), "bound", "origin-root", false, func(roster *Roster) error {
		roster.Members = []Member{}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	solo, err := store.CurrentProviderMemberCounts("bound", "origin-root")
	if err != nil || solo.Counts["openai"] != 1 || solo.RosterRevision == 0 {
		t.Fatalf("explicit empty legacy roster = %#v, %v", solo, err)
	}
	emptyRoster, err := os.ReadFile(store.path("bound"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.path("bound")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CurrentProviderMemberCounts("bound", "origin-root"); err == nil {
		t.Fatal("missing legacy roster accepted as an empty team")
	}

	if err := os.WriteFile(store.path("bound"), emptyRoster, 0600); err != nil {
		t.Fatal(err)
	}
	partial := explicit
	delete(partial.Sessions, "bound")
	partial.Bindings = map[string]codexproviders.SessionBinding{"bound": state.Bindings["other-session"]}
	data, _ = json.Marshal(partial)
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CurrentProviderMemberCounts("bound", "origin-root"); err == nil {
		t.Fatal("partial legacy binding projection was accepted")
	}
}

func TestCurrentProviderMemberCountsLegacyUnboundRefusals(t *testing.T) {
	for _, fault := range []string{"missing-state", "malformed-state", "state-root", "state-socket", "authority-origin", "catalog", "partial-binding"} {
		t.Run(fault, func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			statePath, authorityPath := legacyProviderCountsFixture(t, store, 2)
			switch fault {
			case "missing-state":
				err = os.Remove(statePath)
			case "malformed-state":
				err = os.WriteFile(statePath, []byte("{"), 0600)
			case "state-root", "state-socket", "partial-binding":
				data, readErr := os.ReadFile(statePath)
				if readErr != nil {
					t.Fatal(readErr)
				}
				var state codexproviders.State
				if err := json.Unmarshal(data, &state); err != nil {
					t.Fatal(err)
				}
				switch fault {
				case "state-root":
					state.Root += "-other"
				case "state-socket":
					state.Socket = "/run/other/app-server.sock"
				case "partial-binding":
					state.Bindings = map[string]codexproviders.SessionBinding{"bound": state.Bindings["other-session"]}
				}
				data, err = json.Marshal(state)
				if err == nil {
					err = os.WriteFile(statePath, data, 0600)
				}
			case "authority-origin":
				data, readErr := os.ReadFile(authorityPath)
				if readErr != nil {
					t.Fatal(readErr)
				}
				var authority session.RuntimeAuthority
				if err := json.Unmarshal(data, &authority); err != nil {
					t.Fatal(err)
				}
				authority.CodexThreadID = "other-root"
				data, err = json.Marshal(authority)
				if err == nil {
					err = os.WriteFile(authorityPath, data, 0600)
				}
			case "catalog":
				err = os.WriteFile(os.Getenv("DEV_WORKSPACES_CODEX_PROVIDERS"), []byte("{}"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := store.CurrentProviderMemberCounts("bound", "origin-root"); err == nil {
				t.Fatalf("%s accepted legacy aggregate: %#v", fault, got)
			}
		})
	}
}
