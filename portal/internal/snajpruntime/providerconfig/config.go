// Package providerconfig renders native snajpagent provider settings from an
// already-authorized host profile.
package providerconfig

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ProfileID string

const (
	Subscription ProfileID = "codex"
	Gateway      ProfileID = "codex-lb"

	subscriptionBase = "https://chatgpt.com/backend-api/codex"
	// These byte limits come from upstream config.h and secret_source.h.
	maxModelBytes   = 255
	maxEffortBytes  = 63
	maxURLBytes     = 2047
	maxKeyPathBytes = 16384
	maxINIBytes     = 65536
)

type Model struct {
	ID     string
	Effort string
}

type Selection struct {
	Profile ProfileID
	Model   Model
}

// SubscriptionFallback selects an exact ordinary Codex model and effort.
// Daybreak requests the native fallback option for this subscription profile.
type SubscriptionFallback struct {
	Model    Model
	Daybreak bool
}

// Config carries host-authorized gateway settings and desired selections.
// The supervisor supplies the workspace enrollment directory at native launch.
type Config struct {
	GatewayBaseURL string
	GatewayKeyFile string
	// GatewayExactTokenCountOff opts the gateway profile out of native exact token counting.
	GatewayExactTokenCountOff bool
	Primary                   Selection
	Fallback                  *SubscriptionFallback
}

// ConfiguredProfile describes the rendered profile and its credential kind.
// It contains no endpoint, credential reference, or readiness claim.
type ConfiguredProfile struct {
	ID   ProfileID
	Auth string
}

// Prepared contains the private INI payload and redacted configuration status.
// Only Profiles is suitable for reporting profile configuration to a caller.
type Prepared struct {
	INI      []byte `json:"-"`
	Profiles [2]ConfiguredProfile
}

// Prepare validates and renders a deterministic INI snapshot without opening
// either credential source. The caller publishes the INI owner-private.
func Prepare(config Config) (Prepared, error) {
	ini, err := render(config, true)
	if err != nil {
		return Prepared{}, err
	}
	return Prepared{
		INI: ini,
		Profiles: [2]ConfiguredProfile{
			{ID: Subscription, Auth: "chatgpt"},
			{ID: Gateway, Auth: "api_key"},
		},
	}, nil
}

// PrepareFixedGateway renders a nonselectable gateway with retained key
// credentials only. The caller has already selected the fixed launch lane.
func PrepareFixedGateway(config Config) ([]byte, error) {
	if config.Primary.Profile != Gateway || config.Fallback != nil || !config.GatewayExactTokenCountOff {
		return nil, errors.New("fixed gateway requires a gateway primary without fallback and with exact token counting off")
	}
	return render(config, false)
}

func render(config Config, includeSubscription bool) ([]byte, error) {
	baseURL, err := gatewayBase(config.GatewayBaseURL)
	if err != nil {
		return nil, err
	}
	if path := config.GatewayKeyFile; !validINIValue(path, maxKeyPathBytes) ||
		!filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, errors.New("invalid gateway key-file reference")
	}
	if config.Primary.Profile != Subscription && config.Primary.Profile != Gateway {
		return nil, errors.New("primary names an unconfigured provider profile")
	}
	if err := validateModel("primary", config.Primary.Model); err != nil {
		return nil, err
	}
	if config.Fallback != nil {
		if err := validateModel("fallback", config.Fallback.Model); err != nil {
			return nil, err
		}
	}

	var ini strings.Builder
	fmt.Fprintf(&ini, "[agent]\nprovider = %s\nmodel = %s\nreasoning_effort = %s\n",
		config.Primary.Profile, config.Primary.Model.ID, config.Primary.Model.Effort)
	if config.Fallback != nil {
		// Native selectors allow slash and colon inside a quoted component.
		fmt.Fprintf(&ini, "fallback_model = %s/\"%s\"/\"%s\"\n",
			Subscription, config.Fallback.Model.ID, config.Fallback.Model.Effort)
	}
	if includeSubscription {
		fmt.Fprintf(&ini, "\n[provider %s]\nauth = chatgpt\nbase_url = %s\n", Subscription, subscriptionBase)
		if config.Fallback != nil && config.Fallback.Daybreak {
			ini.WriteString("fallback_daybreak = true\n")
		}
	}
	fmt.Fprintf(&ini, "\n[provider %s]\nauth = api_key\nbase_url = %s\napi_key = %s\n",
		Gateway, baseURL, config.GatewayKeyFile)
	if config.GatewayExactTokenCountOff {
		ini.WriteString("exact_token_count = false\n")
	}
	if ini.Len() > maxINIBytes {
		return nil, errors.New("provider INI exceeds the native file size limit")
	}
	return []byte(ini.String()), nil
}

// ManagedGatewayKeyPath projects the file reference from an already verified
// INI rendered by this package. It does not interpret other secret sources.
func ManagedGatewayKeyPath(ini []byte) (string, bool) {
	const section = "\n[provider " + string(Gateway) + "]\n"
	_, rest, found := strings.Cut(string(ini), section)
	if !found || strings.Contains(rest, section) {
		return "", false
	}
	block, _, _ := strings.Cut(rest, "\n[")
	lines := strings.Split(strings.TrimSuffix(block, "\n"), "\n")
	if len(lines) < 3 || len(lines) > 4 || lines[0] != "auth = api_key" ||
		!strings.HasPrefix(lines[1], "base_url = ") || len(lines) == 4 && lines[3] != "exact_token_count = false" {
		return "", false
	}
	path, found := strings.CutPrefix(lines[2], "api_key = ")
	if !found || !validINIValue(path, maxKeyPathBytes) ||
		!filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return "", false
	}
	return path, true
}

func validateModel(role string, model Model) error {
	if !validINIValue(model.ID, maxModelBytes) || strings.ContainsAny(model.ID, `"'`) ||
		model.ID == "default" || model.ID == "none" || strings.HasPrefix(model.ID, "gpt-daybreak-") {
		return fmt.Errorf("invalid %s model ID", role)
	}
	if !validINIValue(model.Effort, maxEffortBytes) || strings.ContainsAny(model.Effort, `"'`) ||
		model.Effort == "default" {
		return fmt.Errorf("invalid %s model effort", role)
	}
	return nil
}

func validINIValue(value string, maxBytes int) bool {
	return value != "" && len(value) <= maxBytes && utf8.ValidString(value) &&
		strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

func gatewayBase(value string) (string, error) {
	const invalid = "invalid gateway base URL: expected an HTTP(S) URL ending in /v1 without credentials, query, or fragment"
	if len(value) > maxURLBytes || strings.ContainsAny(value, `?#\`) ||
		strings.ContainsFunc(value, func(r rune) bool { return r < '!' || r > '~' }) {
		return "", errors.New(invalid)
	}
	base := strings.TrimRight(value, "/")
	parsed, err := url.ParseRequestURI(base)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil ||
		(!strings.HasPrefix(base, "https://") && !strings.HasPrefix(base, "http://")) ||
		!strings.HasSuffix(parsed.EscapedPath(), "/v1") {
		return "", errors.New(invalid)
	}
	return base, nil
}
