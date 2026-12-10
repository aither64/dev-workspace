package agentteams

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoalToolRegistrationPreservesPredecessorAndChangesLaunchDigest(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "share/workspace-portal/runtime-contract.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	base := RegistrationPlan{Digest: "base"}
	if err := os.WriteFile(path, []byte(`{"workspaceReportingPolicy":4}`), 0600); err != nil {
		t.Fatal(err)
	}
	old, err := base.WithWorkspaceReporting(root, "/state", "/workspace", "/profile")
	if err != nil {
		t.Fatal(err)
	}
	if len(old.Argv) != 14 || strings.Contains(strings.Join(old.Argv, "\n"), "maintain_goal") {
		t.Fatal("absent marker changed predecessor argv")
	}
	if err := os.WriteFile(path, []byte(`{"workspaceReportingPolicy":4,"codexAutomaticGoals":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := base.WithWorkspaceReporting(root, "/state", "/workspace", "/profile")
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Argv) != 16 || next.Digest == old.Digest || !strings.Contains(strings.Join(next.Argv, "\n"), `tools.maintain_goal.approval_mode="approve"`) {
		t.Fatal("goal tool/approval missing from new launch contract", next.Argv)
	}
	for _, bad := range []string{`null`, `true`, `1.0`, `2`, `"1"`} {
		if err := os.WriteFile(path, []byte(`{"workspaceReportingPolicy":4,"codexAutomaticGoals":`+bad+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := base.WithWorkspaceReporting(root, "/state", "/workspace", "/profile"); err == nil {
			t.Fatalf("unsupported goal marker %s accepted", bad)
		}
	}
}
