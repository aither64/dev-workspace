package piruntime

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const installedModelsPath = "share/dev-workspace/pi-models.json"
const installedModelsLimit = 64 << 10

// ReadInitialProviderSelectionVersion reads the existing private package
// marker without opening an auth store or contacting the provider.
func ReadInitialProviderSelectionVersion(app string) (int, error) {
	file := filepath.Join(app, "share/dev-workspace/pi-initial-provider-selection.json")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 256 {
		return 0, ErrScope
	}
	stream, err := os.Open(file)
	if err != nil {
		return 0, err
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, 257))
	var marker map[string]int
	if err != nil || strictDecode(data, &marker, 256) != nil || len(marker) != 2 || marker["schema"] != 1 {
		return 0, ErrScope
	}
	if version := marker["pi_initial_provider_selection"]; version == 1 || version == 2 {
		return version, nil
	}
	return 0, ErrScope
}

var installedModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)

// InstalledModelConfiguration is optional immutable package input, not member
// settings or credential configuration. Production supplies the admitted app root.
type InstalledModelConfiguration struct {
	Path        string
	BaseURL     string
	Model       string
	OverrideIDs []string
	Models      []InstalledPhysicalModel
}

type InstalledPhysicalModel struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	ContextWindow  int      `json:"contextWindow"`
	Reasoning      bool     `json:"reasoning"`
	Input          []string `json:"input"`
	SamplingParams struct {
		ParallelToolCalls *bool `json:"parallel_tool_calls"`
	} `json:"samplingParams"`
	ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
}

// LoadInstalledModelConfiguration never writes or consults a moving profile.
// Absence preserves the legacy private models file; every other error refuses.
func LoadInstalledModelConfiguration(app string) (InstalledModelConfiguration, error) {
	path, data, err := readInstalledModels(app, installedModelsPath)
	if err != nil || path == "" {
		return InstalledModelConfiguration{}, err
	}
	var config struct {
		Providers struct {
			OpenAI struct {
				BaseURL        string                   `json:"baseUrl"`
				API            string                   `json:"api"`
				ModelOverrides json.RawMessage          `json:"modelOverrides,omitempty"`
				Models         []InstalledPhysicalModel `json:"models,omitempty"`
			} `json:"openai"`
		} `json:"providers"`
	}
	if err != nil || strictDecode(data, &config, installedModelsLimit) != nil || config.Providers.OpenAI.API != "openai-responses" {
		return InstalledModelConfiguration{}, ErrScope
	}
	model := ""
	var overrideIDs []string
	seen := map[string]bool{}
	if raw := config.Providers.OpenAI.ModelOverrides; len(raw) != 0 {
		var overrides map[string]struct {
			SamplingParams struct {
				ParallelToolCalls *bool `json:"parallel_tool_calls"`
			} `json:"samplingParams"`
		}
		if strictDecode(raw, &overrides, installedModelsLimit) != nil || len(overrides) < 1 || len(overrides) > 16 {
			return InstalledModelConfiguration{}, ErrScope
		}
		for name, override := range overrides {
			if !installedModelID.MatchString(name) || override.SamplingParams.ParallelToolCalls == nil {
				return InstalledModelConfiguration{}, ErrScope
			}
			overrideIDs = append(overrideIDs, name)
			seen[name] = true
		}
		slices.Sort(overrideIDs)
		// Retain the legacy singleton projection; multi-model consumers use IDs.
		if len(overrideIDs) == 1 {
			model = overrideIDs[0]
		}
	}
	if config.Providers.OpenAI.Models != nil {
		if len(config.Providers.OpenAI.Models) == 0 || len(config.Providers.OpenAI.Models) > 16 {
			return InstalledModelConfiguration{}, ErrScope
		}
		for _, physical := range config.Providers.OpenAI.Models {
			if seen[physical.ID] || !validInstalledPhysicalModel(physical) {
				return InstalledModelConfiguration{}, ErrScope
			}
			seen[physical.ID] = true
		}
	}
	endpoint := config.Providers.OpenAI.BaseURL
	u, err := url.Parse(endpoint)
	if err != nil || !validString(endpoint) || !validString(u.Path) ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Opaque != "" || u.User != nil ||
		strings.ContainsAny(endpoint, "?#$`{}\\ \t\r\n") {
		return InstalledModelConfiguration{}, ErrScope
	}
	return InstalledModelConfiguration{Path: path, BaseURL: endpoint, Model: model, OverrideIDs: overrideIDs, Models: config.Providers.OpenAI.Models}, nil
}

const InstalledDirectModelsPath = "share/dev-workspace/pi-direct-models.json"
const DirectModelBaseURL = "https://chatgpt.com/backend-api"
const DirectModelAPI = "openai-codex-responses"

func LoadInstalledDirectModelConfiguration(app string) (string, []InstalledPhysicalModel, error) {
	path, data, err := readInstalledModels(app, InstalledDirectModelsPath)
	if err != nil || path == "" {
		return "", nil, err
	}
	var config struct {
		Providers struct {
			Direct struct {
				BaseURL string                   `json:"baseUrl"`
				API     string                   `json:"api"`
				Models  []InstalledPhysicalModel `json:"models"`
			} `json:"openai-codex"`
		} `json:"providers"`
	}
	if strictDecode(data, &config, installedModelsLimit) != nil {
		return "", nil, ErrScope
	}
	direct := config.Providers.Direct
	if direct.BaseURL != DirectModelBaseURL || direct.API != DirectModelAPI || len(direct.Models) < 1 || len(direct.Models) > 16 {
		return "", nil, ErrScope
	}
	seen := map[string]bool{}
	for _, model := range direct.Models {
		if seen[model.ID] || !validInstalledPhysicalModel(model) {
			return "", nil, ErrScope
		}
		seen[model.ID] = true
	}
	return path, direct.Models, nil
}

func readInstalledModels(app, relative string) (string, []byte, error) {
	if !validString(app) || !filepath.IsAbs(app) || filepath.Clean(app) != app {
		return "", nil, ErrScope
	}
	path := filepath.Join(app, relative)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > installedModelsLimit {
		return "", nil, ErrScope
	}
	f, err := os.Open(path)
	if err != nil {
		return "", nil, ErrScope
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, installedModelsLimit+1))
	return path, data, err
}

func validInstalledPhysicalModel(physical InstalledPhysicalModel) bool {
	if !installedModelID.MatchString(physical.ID) || !validString(physical.Name) ||
		physical.ContextWindow <= 0 || physical.ContextWindow > 2000000 || !physical.Reasoning ||
		len(physical.Input) != 2 || physical.Input[0] != "text" || physical.Input[1] != "image" ||
		physical.SamplingParams.ParallelToolCalls == nil || *physical.SamplingParams.ParallelToolCalls ||
		len(physical.ThinkingLevelMap) != 7 {
		return false
	}
	for _, level := range []string{"low", "medium", "high", "xhigh", "max"} {
		value := physical.ThinkingLevelMap[level]
		if value == nil || *value != level {
			return false
		}
	}
	for _, level := range []string{"off", "minimal"} {
		value, exists := physical.ThinkingLevelMap[level]
		if !exists || value != nil {
			return false
		}
	}
	return true
}
