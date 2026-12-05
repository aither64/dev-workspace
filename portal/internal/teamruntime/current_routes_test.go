package teamruntime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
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
