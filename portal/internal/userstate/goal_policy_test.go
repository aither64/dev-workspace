package userstate

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoalPolicyAbsenceIsPassiveAndDefaultOff(t *testing.T) {
	root := filepath.Join(t.TempDir(), "absent")
	scope := GoalPolicyScope{Workspace: t.TempDir(), Slug: "example", Root: "original", Thread: "native"}
	store := GoalPolicyStore{Root: root, Workspace: scope.Workspace}
	policy, err := store.Load(scope)
	if err != nil || policy.Enabled || policy.Pending || policy.Scope != scope || policy.Schema != 0 {
		t.Fatalf("unexpected missing policy: %+v %v", policy, err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("passive read created private state")
	}
}

func TestGoalPolicyBindsExactLeadAndRejectsUnsupportedRecords(t *testing.T) {
	scope := GoalPolicyScope{Workspace: t.TempDir(), Slug: "example", Root: "original", Thread: "native"}
	store := GoalPolicyStore{Root: t.TempDir(), Workspace: scope.Workspace}
	policy := GoalPolicy{Schema: 1, Scope: scope, Enabled: true, Pending: true}
	if err := store.Save(policy); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(scope)
	if err != nil || loaded != policy {
		t.Fatalf("pending policy lost its exact request: %+v %v", loaded, err)
	}
	for _, changed := range []GoalPolicyScope{
		{Workspace: scope.Workspace, Slug: scope.Slug, Root: scope.Root, Thread: "replacement"},
		{Workspace: filepath.Join(scope.Workspace, "foreign"), Slug: scope.Slug, Root: scope.Root, Thread: scope.Thread},
	} {
		if _, err := store.Load(changed); !errors.Is(err, ErrGoalPolicyUnavailable) {
			t.Fatalf("changed identity inherited policy: %+v %v", changed, err)
		}
	}
	valid, _ := json.Marshal(policy)
	for name, data := range map[string]string{
		"future schema":       strings.Replace(string(valid), `"schema":1`, `"schema":2`, 1),
		"missing enabled":     strings.Replace(string(valid), `"enabled":true,`, "", 1),
		"missing pending":     strings.Replace(string(valid), `,"pending":true`, "", 1),
		"null enabled":        strings.Replace(string(valid), `"enabled":true`, `"enabled":null`, 1),
		"unknown field":       strings.Replace(string(valid), `"schema":1`, `"schema":1,"objective":"forbidden"`, 1),
		"retired scope field": strings.Replace(string(valid), `"thread":"native"`, `"thread":"native","incarnation":"obsolete"`, 1),
		"duplicate enabled":   strings.Replace(string(valid), `"enabled":true`, `"enabled":false,"enabled":true`, 1),
		"duplicate scope":     strings.Replace(string(valid), `"thread":"native"`, `"thread":"other","thread":"native"`, 1),
		"trailing":            string(valid) + "{}",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(store.path(scope), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Load(scope); !errors.Is(err, ErrGoalPolicyUnavailable) {
				t.Fatalf("invalid policy accepted: %v", err)
			}
		})
	}
}

func TestGoalPolicyCheckpointAndPrivatePermissions(t *testing.T) {
	scope := GoalPolicyScope{Workspace: t.TempDir(), Slug: "example", Root: "original", Thread: "native"}
	store := GoalPolicyStore{Root: t.TempDir(), Workspace: scope.Workspace}
	policy := GoalPolicy{Schema: 1, Scope: scope, Enabled: false, Pending: true}
	if err := store.Save(policy); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(store.path(scope))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("policy is not private: %v", err)
	}
	policy.Pending = false
	if err := store.Save(policy); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load(scope); err != nil || got != policy {
		t.Fatalf("final checkpoint changed: %+v %v", got, err)
	}
	if err := os.Chmod(store.path(scope), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(scope); !errors.Is(err, ErrGoalPolicyUnavailable) {
		t.Fatal("nonprivate policy accepted")
	}
	policy.Scope.Slug = "../escape"
	if err := store.Save(policy); !errors.Is(err, ErrGoalPolicyUnavailable) {
		t.Fatal("policy path escaped session namespace")
	}
}

func TestGoalPolicyNewRootIsolatedWithoutReplacingPriorInstance(t *testing.T) {
	scope := GoalPolicyScope{Workspace: t.TempDir(), Slug: "reused-name", Root: "old-root", Thread: "old-native"}
	store := GoalPolicyStore{Root: t.TempDir(), Workspace: scope.Workspace}
	original := GoalPolicy{Schema: 1, Scope: scope, Enabled: true}
	if err := store.Save(original); err != nil {
		t.Fatal(err)
	}
	oldBytes, err := os.ReadFile(store.path(scope))
	if err != nil {
		t.Fatal(err)
	}
	newScope := scope
	newScope.Root = "new-root"
	newScope.Thread = "new-native"
	if absent, err := store.Absent(scope.Slug, newScope.Root); err != nil || !absent {
		t.Fatal("new original root was not absent", err)
	}
	if p, err := store.Load(newScope); err != nil || p.Schema != 0 || p.Enabled || p.Pending {
		t.Fatal("new root inherited prior grant", p, err)
	}
	for _, choice := range []bool{false, true} {
		p := GoalPolicy{Schema: 1, Scope: newScope, Enabled: choice, Pending: true}
		if err := store.Save(p); err != nil {
			t.Fatal(err)
		}
		if got, err := store.Load(newScope); err != nil || got != p {
			t.Fatal("new immutable choice lost", got, err)
		}
		after, err := os.ReadFile(store.path(scope))
		if err != nil || !bytes.Equal(oldBytes, after) {
			t.Fatal("new root modified old instance policy", err)
		}
		if got, err := store.Load(scope); err != nil || got != original {
			t.Fatal("original instance no longer readable", got, err)
		}
	}
	if absent, err := store.Absent(scope.Slug, scope.Root); err != nil || absent {
		t.Fatal("original row disappeared", err)
	}
}
