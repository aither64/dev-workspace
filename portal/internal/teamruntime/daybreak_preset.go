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

	"github.com/aither64/codex-web/codex"
)

const DaybreakBluePreset = "blue-v2"

var daybreakPresetModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type DaybreakStartingPolicy struct {
	Schema      int    `json:"schema"`
	Model       string `json:"model,omitempty"`
	CodexPolicy string `json:"codexPolicy,omitempty"`
	OfferCodex  *bool  `json:"offerCodex,omitempty"`
}

func (p DaybreakStartingPolicy) OffersBlue() bool {
	return p.CodexPolicy == DaybreakBluePreset && p.OfferCodex != nil && *p.OfferCodex
}

// LoadDaybreakStartingPreset returns the legacy homogeneous model.
func LoadDaybreakStartingPreset(packageRoot string) (string, error) {
	policy, err := LoadDaybreakStartingPolicy(packageRoot)
	return policy.Model, err
}

// LoadDaybreakStartingPolicy reads the optional immutable package policy.
func LoadDaybreakStartingPolicy(packageRoot string) (DaybreakStartingPolicy, error) {
	var policy DaybreakStartingPolicy
	if packageRoot == "" {
		return policy, nil
	}
	file, err := os.Open(filepath.Join(packageRoot, "share/dev-workspace/daybreak-starting-preset.json"))
	if errors.Is(err, os.ErrNotExist) {
		return policy, nil
	}
	if err != nil {
		return policy, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 512))
	if err != nil {
		return policy, err
	}
	if json.Unmarshal(data, &policy) != nil {
		return DaybreakStartingPolicy{}, errors.New("invalid Daybreak starting preset policy")
	}
	legacy := policy.Schema == 1 && policy.Model != "" && policy.CodexPolicy == "" && policy.OfferCodex == nil
	blue := policy.Schema == 2 && policy.CodexPolicy == DaybreakBluePreset && policy.OfferCodex != nil
	canonical, _ := json.Marshal(policy)
	if (!legacy && !blue) ||
		policy.Model != "" && (!daybreakPresetModelPattern.MatchString(policy.Model) || policy.Model == DaybreakBluePreset) ||
		!bytes.Equal(data, append(canonical, '\n')) {
		return DaybreakStartingPolicy{}, errors.New("invalid Daybreak starting preset policy")
	}
	return policy, nil
}

// ProjectDaybreakPreset copies the source roster for a fresh Daybreak selection.
// The caller can replace the lead's pair after projection and before validation.
func ProjectDaybreakPreset(base Preset, model string) (Preset, error) {
	if model == DaybreakBluePreset {
		return projectDaybreakBluePreset(base)
	}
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

const (
	daybreakBlueAstra = "gpt-6-astra"
	daybreakBlueSol   = "gpt-6.1-sol"
)

func projectDaybreakBluePreset(base Preset) (Preset, error) {
	model := func(source string) (string, error) {
		switch source {
		case "gpt-6.3-astra":
			return daybreakBlueAstra, nil
		case "gpt-6.2-sol":
			return daybreakBlueSol, nil
		default:
			return "", errors.New("starting team has no Daybreak Blue projection")
		}
	}
	projected := base
	projected.Roles = slices.Clone(base.Roles)
	projected.Members = slices.Clone(base.Members)
	var err error
	projected.LeadModel, err = model(base.LeadModel)
	if err != nil {
		return Preset{}, err
	}
	for index := range projected.Members {
		member := &projected.Members[index]
		member.Model, err = model(member.Model)
		if err != nil {
			return Preset{}, err
		}
	}
	return projected, nil
}

// IsDaybreakBlueProjectedModel checks the saved policy's model vocabulary
// without consulting the current catalog. Explicit lead overrides are separate.
func IsDaybreakBlueProjectedModel(model string) bool {
	return model == daybreakBlueAstra || model == daybreakBlueSol
}

func advertisesDaybreakBlue(models []codex.Model, model string) bool {
	for _, entry := range models {
		if entry.Model == model {
			programs := entry.AvailableAccessPrograms
			return programs != nil && programs.DaybreakAvailability == "available" &&
				slices.Contains(programs.Cyber, "daybreakBlue")
		}
	}
	return false
}
