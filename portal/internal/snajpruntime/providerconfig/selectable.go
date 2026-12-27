package providerconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	ProtocolResponses = "responses"
	ProtocolCodex     = "codex"
)

var (
	hostProviderID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	nativeModelID  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)
	hexDigest      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// LaunchModel is one finite model row authorized before a managed owner is
// staged. Efforts retain their declared order.
type LaunchModel struct {
	ID      string
	Efforts []string
}

// LaunchProfile joins a root-managed provider identity to its native profile
// and exact private source. KeyFile is a reference, never credential content.
type LaunchProfile struct {
	HostProvider, Label, BaseURL, KeyFile string
	Native                                ProfileID
	EndpointSHA256, Protocol              string
	Models                                []LaunchModel
}

// LaunchMenu is the finite selectable menu committed into one worker config.
// AuthorityRevision covers the root declaration and installed provider catalog.
type LaunchMenu struct {
	AuthorityRevision string
	Initial           Selection
	Profiles          []LaunchProfile
	Fallback          *SubscriptionFallback
	// FallbackOriginalEffort binds fallback to this worker's initial primary.
	FallbackOriginalEffort bool
}

func (m LaunchMenu) Clone() LaunchMenu {
	copy := m
	copy.Profiles = slices.Clone(m.Profiles)
	for i := range copy.Profiles {
		copy.Profiles[i].Models = slices.Clone(copy.Profiles[i].Models)
		for j := range copy.Profiles[i].Models {
			copy.Profiles[i].Models[j].Efforts = slices.Clone(copy.Profiles[i].Models[j].Efforts)
		}
	}
	if m.Fallback != nil {
		fallback := *m.Fallback
		copy.Fallback = &fallback
	}
	return copy
}

// WithModels applies workspace choices without replacing a provider source,
// the initial selection or the original fallback policy.
func WithModels(original, offers *LaunchMenu) *LaunchMenu {
	if original == nil || offers == nil {
		return original
	}
	if original.Validate() != nil || offers.Validate() != nil {
		return nil
	}
	menu := original.Clone()
	for i, source := range menu.Profiles {
		next := offers.Profiles[i]
		if source.HostProvider != next.HostProvider || source.Native != next.Native || source.BaseURL != next.BaseURL || source.KeyFile != next.KeyFile {
			return nil
		}
		menu.Profiles[i].Models = next.Models
	}
	menu.AuthorityRevision = offers.AuthorityRevision
	if menu.Validate() != nil {
		return nil
	}
	return &menu
}

func (m LaunchMenu) Validate() error {
	if !hexDigest.MatchString(m.AuthorityRevision) || len(m.Profiles) != 2 ||
		m.Profiles[0].Native != Gateway || m.Profiles[1].Native != Subscription {
		return errors.New("invalid selectable provider menu")
	}
	seenProfiles := make(map[string]bool, len(m.Profiles))
	for _, profile := range m.Profiles {
		if !hostProviderID.MatchString(profile.HostProvider) || seenProfiles[profile.HostProvider] ||
			!validINIValue(profile.Label, 128) {
			return errors.New("invalid selectable provider profile")
		}
		seenProfiles[profile.HostProvider] = true
		if !hexDigest.MatchString(profile.EndpointSHA256) || profile.EndpointSHA256 != digestText(profile.BaseURL) {
			return errors.New("invalid selectable provider source")
		}
		switch profile.Native {
		case Gateway:
			base, err := gatewayBase(profile.BaseURL)
			if err != nil || base != profile.BaseURL || profile.Protocol != ProtocolResponses || !filepath.IsAbs(profile.KeyFile) ||
				filepath.Clean(profile.KeyFile) != profile.KeyFile || !validINIValue(profile.KeyFile, maxKeyPathBytes) {
				return errors.New("invalid selectable gateway source")
			}
		case Subscription:
			if profile.Protocol != ProtocolCodex || profile.BaseURL != subscriptionBase || profile.KeyFile != "" ||
				profile.HostProvider != "openai" {
				return errors.New("invalid selectable subscription source")
			}
		default:
			return errors.New("invalid selectable native profile")
		}
		if err := validateModels(profile.Models); err != nil {
			return err
		}
	}
	if m.FallbackOriginalEffort && (m.Fallback == nil || m.Fallback.Model.Effort != "" ||
		m.Initial.Profile != Gateway || !m.Fallback.Daybreak) {
		return errors.New("invalid original-effort fallback policy")
	}
	if !m.permits(m.Initial) || m.Fallback != nil && !m.permits(Selection{
		Profile: Subscription, Model: Model{ID: m.Fallback.Model.ID, Effort: m.fallbackEffort()},
	}) {
		return errors.New("invalid selectable initial or fallback selection")
	}
	return nil
}

func validateModels(models []LaunchModel) error {
	if len(models) == 0 || len(models) > 32 {
		return errors.New("invalid model count")
	}
	seenModels := make(map[string]bool, len(models))
	for _, model := range models {
		if !nativeModelID.MatchString(model.ID) || seenModels[model.ID] || len(model.Efforts) < 1 || len(model.Efforts) > 32 {
			return errors.New("invalid selectable model row")
		}
		seenModels[model.ID] = true
		for i, effort := range model.Efforts {
			if !validINIValue(effort, maxEffortBytes) || strings.Contains(effort, "/") || slices.Contains(model.Efforts[:i], effort) {
				return errors.New("invalid selectable effort row")
			}
		}
	}
	return nil
}

func (m LaunchMenu) fallbackEffort() string {
	if m.FallbackOriginalEffort {
		return m.Initial.Model.Effort
	}
	return m.Fallback.Model.Effort
}

func (m LaunchMenu) permits(selection Selection) bool {
	for _, profile := range m.Profiles {
		if profile.Native != selection.Profile {
			continue
		}
		for _, model := range profile.Models {
			if model.ID == selection.Model.ID && slices.Contains(model.Efforts, selection.Model.Effort) {
				return true
			}
		}
	}
	return false
}

type selectionPrologue struct {
	Schema            int                        `json:"schema"`
	AuthorityRevision string                     `json:"authority_revision"`
	Profiles          []selectionPrologueProfile `json:"profiles"`
}

type selectionPrologueProfile struct {
	HostProvider, Label, Native, EndpointSHA256, Protocol string
}

// PrepareSelectable renders the complete finite menu into the same immutable
// worker config as the initial selection. It performs no discovery or I/O.
func PrepareSelectable(config Config, menu LaunchMenu) (Prepared, error) {
	return prepareSelectable(config, menu, false)
}

// PrepareDirect commits a fixed subscription primary and independent consent.
func PrepareDirect(config Config, menu LaunchMenu, daybreak bool) (Prepared, error) {
	if menu.Fallback != nil || config.Primary.Profile != Subscription {
		return Prepared{}, errors.New("invalid direct provider configuration")
	}
	menu = menu.Clone()
	menu.Initial = config.Primary
	return prepareSelectable(config, menu, daybreak)
}

func prepareSelectable(config Config, menu LaunchMenu, primaryDaybreak bool) (Prepared, error) {
	if err := menu.Validate(); err != nil || config.Primary != menu.Initial || config.Fallback != nil ||
		!config.GatewayExactTokenCountOff {
		return Prepared{}, errors.New("invalid selectable provider configuration")
	}
	gateway := menu.Profiles[0]
	if gateway.BaseURL != strings.TrimRight(config.GatewayBaseURL, "/") || gateway.KeyFile != config.GatewayKeyFile {
		return Prepared{}, errors.New("selectable gateway differs from initial configuration")
	}

	prologue := selectionPrologue{Schema: 1, AuthorityRevision: menu.AuthorityRevision,
		Profiles: make([]selectionPrologueProfile, 0, len(menu.Profiles))}
	for _, profile := range menu.Profiles {
		prologue.Profiles = append(prologue.Profiles, selectionPrologueProfile{
			HostProvider: profile.HostProvider, Label: profile.Label, Native: string(profile.Native),
			EndpointSHA256: profile.EndpointSHA256, Protocol: profile.Protocol,
		})
	}
	metadata, err := json.Marshal(prologue)
	if err != nil {
		return Prepared{}, err
	}

	var ini strings.Builder
	fmt.Fprintf(&ini, "# dev-workspace-selection-v1 %s\n", hex.EncodeToString(metadata))
	fmt.Fprintf(&ini, "[agent]\nprovider = %s\nmodel = %s\nreasoning_effort = %s\n",
		menu.Initial.Profile, menu.Initial.Model.ID, menu.Initial.Model.Effort)
	if menu.Fallback != nil {
		fmt.Fprintf(&ini, "fallback_model = %s/\"%s\"/\"%s\"\n",
			Subscription, menu.Fallback.Model.ID, menu.fallbackEffort())
	}
	for _, profile := range menu.Profiles {
		fmt.Fprintf(&ini, "\n[provider %s]\n", profile.Native)
		switch profile.Native {
		case Gateway:
			fmt.Fprintf(&ini, "auth = api_key\nbase_url = %s\napi_key = %s\n", profile.BaseURL, profile.KeyFile)
		case Subscription:
			fmt.Fprintf(&ini, "auth = chatgpt\nbase_url = %s\n", profile.BaseURL)
			if primaryDaybreak {
				ini.WriteString("primary_daybreak = true\n")
			}
			if menu.Fallback != nil && menu.Fallback.Daybreak {
				ini.WriteString("fallback_daybreak = true\n")
			}
		}
		ini.WriteString("exact_token_count = false\n")
		writeLimits(&ini, profile.Native, profile.Models)
	}
	if ini.Len() > maxINIBytes {
		return Prepared{}, errors.New("provider INI exceeds the native file size limit")
	}
	var profiles [2]ConfiguredProfile
	for i, profile := range menu.Profiles {
		auth := "api_key"
		if profile.Native == Subscription {
			auth = "chatgpt"
		}
		profiles[i] = ConfiguredProfile{ID: profile.Native, Auth: auth}
	}
	return Prepared{INI: []byte(ini.String()), Profiles: profiles}, nil
}

// LaunchPermits checks a historical choice against a verified worker INI.
// It never consults the current host menu or authorizes a new selection.
func LaunchPermits(ini []byte, profile ProfileID, model, effort string) bool {
	if !nativeModelID.MatchString(model) || (profile != Gateway && profile != Subscription) {
		return false
	}
	_, tail, ok := strings.Cut(string(ini), "\n[model-limit "+string(profile)+"/"+model+"]\nreasoning_efforts = ")
	line, _, _ := strings.Cut(tail, "\n")
	var efforts []string
	return ok && json.Unmarshal([]byte(line), &efforts) == nil && slices.Contains(efforts, effort)
}

// DirectLaunchChoices recovers the choices from a verified worker snapshot.
// The current declaration supplies the provider endpoints and credentials.
// Callers must render the result and verify the original receipt before use.
func DirectLaunchChoices(ini []byte, current LaunchMenu, initial Selection) (LaunchMenu, error) {
	invalid := errors.New("invalid direct launch choices")
	if len(ini) > maxINIBytes || current.Validate() != nil || current.Fallback != nil || initial.Profile != Subscription {
		return LaunchMenu{}, invalid
	}
	header, body, _ := strings.Cut(string(ini), "\n")
	encoded, ok := strings.CutPrefix(header, "# dev-workspace-selection-v1 ")
	raw, err := hex.DecodeString(encoded)
	var meta selectionPrologue
	if !ok || err != nil || json.Unmarshal(raw, &meta) != nil || meta.Schema != 1 {
		return LaunchMenu{}, invalid
	}
	menu := current.Clone()
	menu.Initial, menu.AuthorityRevision = initial, meta.AuthorityRevision
	for i := range menu.Profiles {
		profile := &menu.Profiles[i]
		profile.Models = nil
		prefix := "[model-limit " + string(profile.Native) + "/"
		for rest := body; ; {
			_, row, found := strings.Cut(rest, prefix)
			if !found {
				break
			}
			id, values, ok := strings.Cut(row, "]\nreasoning_efforts = ")
			line, tail, _ := strings.Cut(values, "\n")
			model := LaunchModel{ID: id}
			if !ok || json.Unmarshal([]byte(line), &model.Efforts) != nil {
				return LaunchMenu{}, invalid
			}
			profile.Models = append(profile.Models, model)
			rest = tail
		}
	}
	return menu, menu.Validate()
}

func digestText(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func writeLimits(ini *strings.Builder, native ProfileID, models []LaunchModel) {
	for _, model := range models {
		encoded, _ := json.Marshal(model.Efforts)
		fmt.Fprintf(ini, "\n[model-limit %s/%s]\nreasoning_efforts = %s\n", native, model.ID, encoded)
	}
}
