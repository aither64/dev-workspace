package teamruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

var daybreakPresetModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// LoadDaybreakStartingPreset reads the optional immutable package policy.
func LoadDaybreakStartingPreset(packageRoot string) (string, error) {
	if packageRoot == "" {
		return "", nil
	}
	file, err := os.Open(filepath.Join(packageRoot, "share/dev-workspace/daybreak-starting-preset.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 512))
	if err != nil {
		return "", err
	}
	var policy struct {
		Schema int    `json:"schema"`
		Model  string `json:"model"`
	}
	if json.Unmarshal(data, &policy) != nil || policy.Schema != 1 || !daybreakPresetModelPattern.MatchString(policy.Model) {
		return "", errors.New("invalid Daybreak starting preset policy")
	}
	canonical, err := json.Marshal(policy)
	if err != nil || !bytes.Equal(data, append(canonical, '\n')) {
		return "", errors.New("invalid Daybreak starting preset policy")
	}
	return policy.Model, nil
}

// ProjectDaybreakPreset copies the source roster for a fresh Daybreak selection.
// The caller can replace the lead's pair after projection and before validation.
func ProjectDaybreakPreset(base Preset, model string) (Preset, error) {
	if !daybreakPresetModelPattern.MatchString(model) {
		return Preset{}, errors.New("invalid Daybreak starting model")
	}
	projected := base
	projected.Roles = slices.Clone(base.Roles)
	projected.Members = slices.Clone(base.Members)
	projected.LeadModel = model
	for index := range projected.Members {
		projected.Members[index].Model = model
	}
	return projected, nil
}
