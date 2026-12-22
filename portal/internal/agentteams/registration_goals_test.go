package agentteams

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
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

func TestRetainedGoalRegistrationUsesActualLaunchAndCompatibleProfile(t *testing.T) {
	root := t.TempDir()
	launch, target, profile := filepath.Join(root, "launch"), filepath.Join(root, "target"), filepath.Join(root, "profile")
	contract := func(pkg, policy string) {
		t.Helper()
		path := filepath.Join(pkg, "share/workspace-portal/runtime-contract.json")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"workspaceReportingPolicy":4,"codexAutomaticGoals":1,"livePackageSwitchPolicy":%s}`, policy)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	contract(launch, "5")
	contract(target, "5")
	if err := os.Symlink(target, profile); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "registration.json")
	writeMarker := func(commandPackage string) {
		t.Helper()
		plan, err := (RegistrationPlan{}).WithWorkspaceReporting(commandPackage, root, root, profile)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]any{"schema": session.AgentTeamRegistration().MarkerSchema,
			"workspace": map[string]string{"root": root, "name": "work"},
			"launch":    map[string]any{"codex_path": "/native/codex", "policy": RegistrationPolicyVersion, "package_root": launch, "digest": plan.Digest, "argv": plan.Argv, "required_native_child_threads": 0, "storage": map[string]string{"home": root, "sqlite": root, "logs": root}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	verify := func() error { return RequireAutomaticGoalRegistration(marker, root, "work", root, profile) }
	writeMarker(launch)
	if err := verify(); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{launch, target} {
		for _, policy := range []string{"4", "5.0", "null", "6"} {
			contract(pkg, policy)
			if verify() == nil {
				t.Fatalf("accepted incompatible %s policy %s", pkg, policy)
			}
		}
		contract(pkg, "5")
	}
	writeMarker(target)
	if verify() == nil {
		t.Fatal("accepted rewritten launch command")
	}
}

func TestSessionTasksRegistration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "share/workspace-portal/runtime-contract.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"workspaceReportingPolicy":4,"sessionTasks":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := (RegistrationPlan{}).WithWorkspaceReporting(root, "/state", "/workspace", "/profile")
	argv := strings.Join(next.Argv, " ")
	if err != nil || !strings.Contains(argv, `"monitor_operation","session_tasks"]`) || !strings.Contains(argv, `tools.session_tasks.approval_mode="approve"`) {
		t.Fatal(argv, err)
	}
	for _, bad := range []string{`null`, `0`, `1.0`, `true`, `"1"`, `2`} {
		if err := os.WriteFile(path, []byte(`{"workspaceReportingPolicy":4,"sessionTasks":`+bad+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := (RegistrationPlan{}).WithWorkspaceReporting(root, "/state", "/workspace", "/profile"); err == nil {
			t.Fatalf("accepted sessionTasks %s", bad)
		}
	}
}
