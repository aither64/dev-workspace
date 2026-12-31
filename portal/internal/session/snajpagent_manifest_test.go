package session

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func schema8Fixture(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "test", "fixtures", "schema8-snajpagent-tracking.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeSchema8Tracking(t *testing.T, workspace, root, slug, lifecycle, data string) string {
	t.Helper()
	directory := filepath.Join(workspace, root, slug)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTrackingFiles(t, directory, lifecycle)
	path := filepath.Join(directory, ManifestName)
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSnajpagentTrackingIsExplicitAndPassive(t *testing.T) {
	workspace := t.TempDir()
	data := schema8Fixture(t)
	path := writeSchema8Tracking(t, workspace, "work", fixtureSlug, "active", data)
	// An unrelated malformed manifest must not influence the exact lookup.
	writeSchema8Tracking(t, workspace, "work", "unrelated", "active", "malformed\n")
	summary, err := FindSnajpagentTracking(workspace, fixtureSlug)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Schema != 8 || summary.Backend == nil || summary.Backend.Kind != snajpagentBindingKind ||
		summary.Backend.Contract != 1 || summary.Backend.SessionIncarnation != strings.Repeat("a", 64) ||
		summary.Creation.State != "ready" || !summary.Creation.InitialGoalSent ||
		summary.Creation.GoalSHA256 != strings.Repeat("b", 64) || !summary.HasCreation() {
		t.Fatalf("tracking identity = %#v", summary)
	}
	if summary.Interactive || summary.RecoveryReady || summary.PersistedThread || !summary.ExecutionHeld ||
		summary.Codex != (Codex{}) || summary.Tmux != (Tmux{}) {
		t.Fatalf("passive tracking carries runtime authority: %#v", summary)
	}
	if len(summary.Repositories) != 1 || summary.Repositories[0].GitHub != "example-org/example" ||
		len(summary.Artifacts) != 1 || summary.Artifacts[0].Path != "evidence/report.md" {
		t.Fatalf("tracking metadata missing: %#v", summary)
	}
	if err := summary.Validate(fixtureSlug); err == nil {
		t.Fatal("ordinary manifest validator accepted schema 8")
	}
	if _, err := Find(workspace, fixtureSlug); err == nil {
		t.Fatal("ordinary lookup admitted schema 8")
	}
	if ordinary, err := List(workspace); err == nil || len(ordinary) != 0 {
		t.Fatalf("ordinary list projected schema 8: %v, %v", ordinary, err)
	}
	if _, err := FindSnajpagentTracking(workspace, "../example"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("invalid lookup = %v", err)
	}
	if readBack, err := os.ReadFile(path); err != nil || string(readBack) != data {
		t.Fatalf("tracking bytes changed: %v", err)
	}
}

func TestSnajpagentTrackingCreationVariants(t *testing.T) {
	data := schema8Fixture(t)
	archiveFields := "archive_operation_id: " + strings.Repeat("c", 64) + "\nfinalized_at: '2026-09-03T12:00:00Z'\n"
	for _, test := range []struct {
		name, root, lifecycle, data, state, source string
	}{
		{"creating", "work", "active", strings.NewReplacer("state: ready", "state: creating", "initial_goal_sent: true", "initial_goal_sent: false").Replace(data), "creating", ""},
		{"archived fork", "archive", "archived", strings.NewReplacer(
			"backend:\n", "forked_from: 2026-09-02-source\nbackend:\n",
			"  goal_sha256: "+strings.Repeat("b", 64)+"\n  initial_goal_sent: true\n", "",
		).Replace(data) + archiveFields, "ready", "2026-09-02-source"},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			writeSchema8Tracking(t, workspace, test.root, fixtureSlug, test.lifecycle, test.data)
			summary, err := FindSnajpagentTracking(workspace, fixtureSlug)
			if err != nil {
				t.Fatal(err)
			}
			if summary.Archived != (test.root == "archive") || summary.Creation.State != test.state ||
				summary.ForkedFrom != test.source || summary.Creation.InitialGoalSent {
				t.Fatalf("tracking projection = %#v", summary)
			}
		})
	}
}

func TestSnajpagentTrackingRefusesMalformedProjectionAndWrongScope(t *testing.T) {
	data := schema8Fixture(t)
	for _, test := range []struct{ name, before, after string }{
		{"wrong slug", fixtureSlug, "another-slug"},
		{"wrong kind", "kind: snajpagent", "kind: pi"},
		{"contract string", "contract: 1", "contract: '1'"},
		{"wrong incarnation", strings.Repeat("a", 64), strings.Repeat("A", 64)},
		{"missing backend", "backend:", "misspelled:"},
		{"null backend", "backend:\n  kind: snajpagent\n  contract: 1\n  session_incarnation: " + strings.Repeat("a", 64), "backend: null"},
		{"missing creation", "creation:", "misspelled:"},
		{"private native ID", "  contract: 1", "  contract: 1\n  native_id: private-id"},
		{"codex placeholder", "backend:\n", "codex: {}\nbackend:\n"},
		{"ready needs input", "initial_goal_sent: true", "initial_goal_sent: false"},
		{"creating already accepted", "state: ready", "state: creating"},
		{"missing input marker", "  initial_goal_sent: true\n", ""},
		{"YAML 1.1 input marker", "initial_goal_sent: true", "initial_goal_sent: yes"},
		{"fork must omit input", "backend:\n", "forked_from: 2026-09-02-source\nbackend:\n"},
		{"missing scope", "repositories:", "no_repositories:"},
		{"artifact outside tracking", "evidence/report.md", "../report.md"},
		{"built-in artifact path", "evidence/report.md", "plan.md"},
		{"missing archive operation", "artifacts:\n", "finalized_at: '2026-09-03T12:00:00Z'\nartifacts:\n"},
		{"second YAML document", "    path: evidence/report.md\n", "    path: evidence/report.md\n---\nschema: 8\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			writeSchema8Tracking(t, workspace, "work", fixtureSlug, "active", strings.Replace(data, test.before, test.after, 1))
			if summary, err := FindSnajpagentTracking(workspace, fixtureSlug); err == nil || summary != nil {
				t.Fatalf("malformed tracking was accepted: %#v, %v", summary, err)
			}
		})
	}
	t.Run("noncanonical manifest filename", func(t *testing.T) {
		workspace := t.TempDir()
		path := writeSchema8Tracking(t, workspace, "work", fixtureSlug, "active", data)
		if err := os.Rename(path, path+".backup"); err != nil {
			t.Fatal(err)
		}
		if _, err := FindSnajpagentTracking(workspace, fixtureSlug); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("backup lookup = %v", err)
		}
		if err := os.Symlink(path+".backup", path); err != nil {
			t.Fatal(err)
		}
		if _, err := FindSnajpagentTracking(workspace, fixtureSlug); err == nil {
			t.Fatal("symlinked manifest was accepted")
		}
	})
}

func TestContinueCompletedWork(t *testing.T) {
	workspace := t.TempDir()
	path := writeSchema8Tracking(t, workspace, "work", fixtureSlug, "complete", schema8Fixture(t))
	state := filepath.Join(filepath.Dir(path), "state.md")
	common := filepath.Join(t.TempDir(), "common")
	runGit(t, "init", "-q", "--separate-git-dir", common, workspace)
	original := "---\r\nlifecycle: complete\r\n---\r\nKeep this complete record.\n"
	if err := os.WriteFile(state, []byte(original), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, 0640); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		got, err := os.ReadFile(state)
		if err != nil || string(got) != want {
			t.Fatalf("unexpected state %q %v", got, err)
		}
		if info, err := os.Stat(state); err != nil || info.Mode().Perm() != 0640 {
			t.Fatal("state permissions changed")
		}
	}
	if err := ContinueCompletedWork(workspace, fixtureSlug, strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	check(original)
	for range 2 {
		if err := ContinueCompletedWork(workspace, fixtureSlug, strings.Repeat("a", 64)); err != nil {
			t.Fatal(err)
		}
		check(strings.Replace(original, "complete", "active", 1))
	}
	if _, err := os.Stat(filepath.Join(common, "dev-session-tracking.lock")); err != nil {
		t.Fatal(err)
	}
}
