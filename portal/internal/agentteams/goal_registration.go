package agentteams

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

// RequireAutomaticGoalRegistration reads existing immutable native-launch
// evidence. A capable selected package alone cannot add an MCP tool to a warm
// native connection. The host's existing argv cutover owns that operation.
func RequireAutomaticGoalRegistration(markerPath, stateRoot, workspaceName, workspace, profile string) error {
	data, err := os.ReadFile(markerPath)
	if err != nil {
		return err
	}
	if len(data) > 1<<20 {
		return errors.New("native launch marker exceeds bound")
	}
	var marker struct {
		Schema    int `json:"schema"`
		Workspace struct {
			Name string `json:"name"`
			Root string `json:"root"`
		} `json:"workspace"`
		Launch struct {
			CodexPath   string   `json:"codex_path"`
			PackageRoot string   `json:"package_root"`
			Policy      int      `json:"policy"`
			Digest      string   `json:"digest"`
			Argv        []string `json:"argv"`
			Storage     any      `json:"storage"`
			Capacity    int      `json:"required_native_child_threads"`
		} `json:"launch"`
	}
	if session.DecodePiCreationJSON(data, &marker, 1<<20) != nil || marker.Schema != session.AgentTeamRegistration().MarkerSchema || marker.Workspace.Name != workspaceName || marker.Workspace.Root != workspace || marker.Launch.Policy != RegistrationPolicyVersion || marker.Launch.Capacity != 0 || len(marker.Launch.Digest) != 64 || !filepath.IsAbs(marker.Launch.CodexPath) {
		return errors.New("native goal tool launch identity is unavailable")
	}
	selected, err := filepath.EvalSymlinks(profile)
	if err != nil {
		return err
	}
	launch := marker.Launch.PackageRoot
	if err := requireGoalHelper(launch, selected != launch); err != nil {
		return err
	}
	if selected != launch {
		if err := requireGoalHelper(selected, true); err != nil {
			return err
		}
	}
	// Reconstruct the actual launch. The command in a retained marker must
	// still name the original helper, even when it dispatches to a newer one.
	plan, err := (RegistrationPlan{}).WithWorkspaceReporting(marker.Launch.PackageRoot, stateRoot, workspace, profile)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(plan.Argv, marker.Launch.Argv) {
		return errors.New("native goal tool requires the ordinary idle registration cutover")
	}
	return nil
}

// Policy 5 keeps the original discovery schema and delegates the invocation.
// Same-package callers also support goal-capable launches before that change.
func requireGoalHelper(root string, retained bool) error {
	data, err := os.ReadFile(filepath.Join(root, "share/workspace-portal/runtime-contract.json"))
	if err != nil {
		return err
	}
	if capable, err := session.DecodeCodexAutomaticGoals(data); err != nil || !capable {
		return errors.New("native launch lacks compatible goal tool support")
	}
	if retained {
		var policy struct {
			Live int `json:"livePackageSwitchPolicy"`
		}
		if json.Unmarshal(data, &policy) != nil || policy.Live != 5 {
			return errors.New("native goal tool requires a compatible selected-profile dispatcher")
		}
	}
	return nil
}
