package agentteams

import (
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
	if err != nil || selected != marker.Launch.PackageRoot {
		return errors.New("native goal tool launch package is no longer selected")
	}
	contract, err := os.ReadFile(filepath.Join(marker.Launch.PackageRoot, "share/workspace-portal/runtime-contract.json"))
	if err != nil {
		return err
	}
	capable, err := session.DecodeCodexAutomaticGoals(contract)
	if err != nil || !capable {
		return errors.New("native launch predates goal tool support")
	}
	plan, err := (RegistrationPlan{}).WithWorkspaceReporting(marker.Launch.PackageRoot, stateRoot, workspace, profile)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(plan.Argv, marker.Launch.Argv) {
		return errors.New("native goal tool requires the ordinary idle registration cutover")
	}
	return nil
}
